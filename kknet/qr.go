// SPDX-License-Identifier: AGPL-3.0-or-later

package kknet

import (
	"context"
	"fmt"
	"sync"
	"time"
	"unicode/utf8"

	"maunium.net/go/mautrix/bridgev2"

	"github.com/libhwang50/kakaobridge/kakao"
)

// QRLogin drives the Android qrCodeLogin flow through bridgev2's native QR and
// code display steps. The account/password step is shared with PasscodeLogin:
// QR generation does not need it, but login.json renewal does.
type QRLogin struct {
	PasscodeLogin

	mu          sync.Mutex
	challengeID string
	deadline    time.Time
	interval    time.Duration
	passcode    string
	waiting     bool
	finished    bool
	cancelOnce  sync.Once

	// completeLogin is replaceable in tests; production uses the same
	// completeWithToken path as the passcode flow.
	completeLogin func(context.Context, *kakao.TokenPair) (*bridgev2.LoginStep, error)
	override      *LoginMeta
}

var (
	_ bridgev2.LoginProcess               = (*QRLogin)(nil)
	_ bridgev2.LoginProcessDisplayAndWait = (*QRLogin)(nil)
	_ bridgev2.LoginProcessUserInput      = (*QRLogin)(nil)
	_ bridgev2.LoginProcessStepCancel     = (*QRLogin)(nil)
	_ bridgev2.LoginProcessWithParams     = (*QRLogin)(nil)
)

func newQRLogin(conn *Connector, user *bridgev2.User) *QRLogin {
	return &QRLogin{PasscodeLogin: PasscodeLogin{conn: conn, user: user}}
}

func (q *QRLogin) StartWithParams(ctx context.Context, params bridgev2.LoginStartParams) (*bridgev2.LoginStep, error) {
	if params.Override == nil {
		return q.Start(ctx)
	}
	meta, ok := params.Override.Metadata.(*LoginMeta)
	if !ok || meta == nil {
		return nil, fmt.Errorf("kknet: QR re-login has no Kakao credential")
	}
	// A stored login already has the account secret needed for renewal. Do
	// not ask for it again just because the operator config asks for chat
	// credentials on a fresh login.
	q.override = meta
	q.account, q.password = meta.Account, meta.Password
	if meta.Password != "" || q.conn.cfg.Password != "" {
		return q.showQR(ctx)
	}
	// An imported token-only row still needs a password for a later renewal.
	// Ask through the embedded passcode process, but retain this override so
	// the subsequent QR generation keeps the row's own namespace and identity.
	return q.PasscodeLogin.Start(ctx)
}

func (q *QRLogin) Start(ctx context.Context) (*bridgev2.LoginStep, error) {
	q.mu.Lock()
	finished := q.finished
	q.mu.Unlock()
	if finished {
		return nil, context.Canceled
	}
	if q.override == nil && q.conn.cfg.needsCredentialInput() {
		// This is only the credential step. PasscodeLogin.Start does not issue
		// a passcode until SubmitUserInput calls showCode.
		return q.PasscodeLogin.Start(ctx)
	}
	return q.showQR(ctx)
}

func (q *QRLogin) SubmitUserInput(ctx context.Context, input map[string]string) (*bridgev2.LoginStep, error) {
	if err := q.setCredentials(input); err != nil {
		return nil, err
	}
	return q.showQR(ctx)
}

func (q *QRLogin) showQR(ctx context.Context) (*bridgev2.LoginStep, error) {
	var auth *kakao.DeviceAuth
	if q.override != nil {
		// Keep the login's own namespace and client identity, but rotate the
		// device id. completeWithToken will reuse the oldest matching account
		// row and disconnect its old session when the new pair arrives.
		auth = q.override.DeviceAuth(&q.conn.cfg)
		auth.Device.UUID = newDeviceUUID(auth.Agent)
		if q.account != "" {
			auth.Account = q.conn.cfg.formOfAgent(auth.Agent, q.account)
		}
		if q.password != "" {
			auth.Password = q.password
		}
	} else {
		auth = q.conn.newDeviceAuth()
		if q.account != "" {
			auth.Account = q.conn.cfg.formOf(q.account)
		}
		if q.password != "" {
			auth.Password = q.password
		}
	}
	auth.BaseURL = q.conn.authBaseURL
	q.mu.Lock()
	q.auth = auth
	finished := q.finished
	q.mu.Unlock()
	if finished {
		return nil, context.Canceled
	}

	challenge, err := auth.GenerateQR(ctx, "")
	if err != nil {
		return nil, q.fail(fmt.Errorf("kknet: asking Kakao for a QR login challenge: %w", err))
	}
	q.mu.Lock()
	q.challengeID = challenge.ID
	q.deadline = time.Now().Add(challenge.Remaining)
	q.interval = 3 * time.Second
	q.passcode = ""
	finished = q.finished
	q.mu.Unlock()
	if finished {
		q.cancelRemote()
		return nil, context.Canceled
	}
	q.conn.bridge.Log.Info().Str("kakao_device", auth.Device.UUID[:12]).
		Dur("valid_for", challenge.Remaining).
		Msg("Kakao QR challenge issued; waiting for it to be scanned on the main device")
	return &bridgev2.LoginStep{
		Type:   bridgev2.LoginStepTypeDisplayAndWait,
		StepID: StepIDQR,
		Instructions: "Scan this QR code with KakaoTalk on the device already signed in as the main device. " +
			"Open KakaoTalk's scanner from the search icon at the top right, or from More. " +
			"If the phone asks for a code, enter the code shown in this room.",
		DisplayAndWaitParams: &bridgev2.LoginDisplayAndWaitParams{
			Type:      bridgev2.LoginDisplayTypeQR,
			Data:      challenge.Payload,
			CanCancel: true,
		},
	}, nil
}

// Wait polls the challenge until it is approved. A -100 response is the
// main-device passcode stage: show a new code once, then keep polling in the
// next Wait call. Repeating the same code does not create duplicate UI steps.
func (q *QRLogin) Wait(ctx context.Context) (*bridgev2.LoginStep, error) {
	q.mu.Lock()
	if q.finished || q.auth == nil || q.challengeID == "" {
		q.mu.Unlock()
		return nil, fmt.Errorf("kknet: QR login is not active")
	}
	if q.waiting {
		q.mu.Unlock()
		return nil, fmt.Errorf("kknet: QR login wait is already active")
	}
	q.waiting = true
	q.mu.Unlock()
	defer func() {
		q.mu.Lock()
		q.waiting = false
		q.mu.Unlock()
	}()

	for {
		if ctx.Err() != nil {
			q.Cancel()
			return nil, bridgev2.ErrLoginStepCancelled
		}
		q.mu.Lock()
		if q.finished {
			q.mu.Unlock()
			return nil, context.Canceled
		}
		auth, id, deadline := q.auth, q.challengeID, q.deadline
		q.mu.Unlock()
		if time.Now().After(deadline) {
			return nil, q.expire()
		}

		pollCtx, cancelPoll := context.WithDeadline(ctx, deadline)
		res, err := auth.PollQRLogin(pollCtx, id)
		cancelPoll()
		if ctx.Err() != nil {
			q.Cancel()
			return nil, bridgev2.ErrLoginStepCancelled
		}
		if err != nil {
			return nil, q.fail(fmt.Errorf("kknet: waiting for QR approval: %w", err))
		}
		if res == nil {
			return nil, q.fail(fmt.Errorf("kknet: QR login returned an empty poll result"))
		}

		q.mu.Lock()
		if res.Interval > 0 {
			q.interval = res.Interval
		}
		if res.Remaining > 0 {
			candidate := time.Now().Add(res.Remaining)
			// The passcode stage can carry a fresh window. Later polls may
			// shorten it, but must never extend the window exposed to the user.
			if (res.Status == -100 && q.passcode == "") || candidate.Before(q.deadline) {
				q.deadline = candidate
			}
		}
		q.mu.Unlock()

		switch res.Status {
		case 0:
			if res.Token == nil {
				return nil, q.fail(fmt.Errorf("kknet: QR login succeeded without a token pair"))
			}
			q.mu.Lock()
			q.finished = true
			q.mu.Unlock()
			complete := q.completeLogin
			if complete == nil {
				complete = q.completeWithToken
			}
			return complete(ctx, res.Token)
		case -150:
			// The QR has been scanned or is still waiting for approval. Keep
			// polling; the QR image is already displayed by the framework.
		case -100:
			if !validQRPasscode(res.Passcode) {
				return nil, q.fail(fmt.Errorf("kknet: QR login returned an invalid device passcode"))
			}
			q.mu.Lock()
			previous := q.passcode
			q.passcode = res.Passcode
			q.mu.Unlock()
			if previous != res.Passcode {
				return qrPasscodeStep(res.Passcode), nil
			}
		default:
			return nil, q.fail(fmt.Errorf("kknet: QR login returned unexpected status %d", res.Status))
		}

		q.mu.Lock()
		interval := q.interval
		q.mu.Unlock()
		if interval <= 0 {
			interval = 3 * time.Second
		}
		timer := time.NewTimer(interval)
		select {
		case <-ctx.Done():
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			q.Cancel()
			return nil, bridgev2.ErrLoginStepCancelled
		case <-timer.C:
		}
	}
}

func validQRPasscode(code string) bool {
	return utf8.ValidString(code) && utf8.RuneCountInString(code) == 4
}

func qrPasscodeStep(code string) *bridgev2.LoginStep {
	return &bridgev2.LoginStep{
		Type:   bridgev2.LoginStepTypeDisplayAndWait,
		StepID: StepIDQRPasscode,
		Instructions: "Enter this code on the main KakaoTalk device to finish registering the bridge. " +
			"The challenge expires shortly; start the QR login again if it lapses.",
		DisplayAndWaitParams: &bridgev2.LoginDisplayAndWaitParams{
			Type:      bridgev2.LoginDisplayTypeCode,
			Data:      code,
			CanCancel: true,
		},
	}
}

func (q *QRLogin) expire() error {
	err := fmt.Errorf("kknet: the QR login challenge expired; start the login again")
	q.mu.Lock()
	q.finished = true
	q.mu.Unlock()
	q.cancelRemote()
	return err
}

func (q *QRLogin) fail(err error) error {
	q.mu.Lock()
	q.finished = true
	q.mu.Unlock()
	q.cancelRemote()
	return err
}

// Cancel abandons the remote challenge as well as stopping the local wait.
// The framework may call this while PollQRLogin is in flight, hence the mutex
// and the independent cancellation context.
func (q *QRLogin) Cancel() {
	q.mu.Lock()
	if q.finished {
		q.mu.Unlock()
		return
	}
	q.finished = true
	q.mu.Unlock()
	q.cancelRemote()
}

func (q *QRLogin) CancelStep(_ context.Context) (*bridgev2.LoginStep, error) {
	q.Cancel()
	return nil, bridgev2.ErrLoginStepCancelled
}

func (q *QRLogin) cancelRemote() {
	q.mu.Lock()
	id, auth := q.challengeID, q.auth
	q.mu.Unlock()
	if id == "" || auth == nil {
		return
	}
	q.cancelOnce.Do(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := auth.CancelQRLogin(ctx, id); err != nil {
			q.conn.bridge.Log.Warn().Err(err).Msg("Could not cancel the Kakao QR challenge")
		}
	})
}
