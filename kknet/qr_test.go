// SPDX-License-Identifier: AGPL-3.0-or-later

package kknet

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/rs/zerolog"

	"maunium.net/go/mautrix/bridgev2"

	"github.com/libhwang50/kakaobridge/kakao"
)

func qrTestConnector() *Connector {
	return &Connector{
		cfg: Config{
			Agent: "android", AppVer: "26.9.2", Language: "en",
			Device: DeviceConfig{Name: "bridge", Model: "linux", OSVersion: "17"},
		},
		bridge: &bridgev2.Bridge{Log: zerolog.Nop()},
	}
}

func TestQRLoginIsRegisteredAlongsidePasscode(t *testing.T) {
	conn := &Connector{}
	flows := conn.GetLoginFlows()
	if len(flows) != 2 || flows[0].ID != FlowPasscode || flows[1].ID != FlowQR {
		t.Fatalf("login flows = %+v", flows)
	}
	process, err := conn.CreateLogin(context.Background(), &bridgev2.User{}, FlowQR)
	if err != nil {
		t.Fatal(err)
	}
	qrProcess, ok := process.(*QRLogin)
	if !ok {
		t.Fatalf("QR flow returned %T", process)
	}
	if !qrProcess.qr {
		t.Fatal("QR login did not mark its token pair as QR-issued")
	}
	if _, err := conn.CreateLogin(context.Background(), &bridgev2.User{}, "not-a-flow"); err == nil {
		t.Fatal("unknown flow was accepted")
	}
}

func TestQRLoginNeedsNoCredentialsAndPreservesRelativePayload(t *testing.T) {
	const payload = "/talk/account/qrCodeLogin/info.json?id=synthetic+id%3D"
	var generateBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/android/account/qrCodeLogin/generate" {
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		_ = json.NewDecoder(r.Body).Decode(&generateBody)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"status":0,"url":"/talk/account/qrCodeLogin/info.json?id=synthetic+id%3D","remainingSeconds":58}`)
	}))
	defer srv.Close()
	conn := qrTestConnector()
	conn.authBaseURL = srv.URL
	conn.cfg.AskForCredentials = true
	conn.cfg.Account = "821012345678"
	conn.cfg.Password = "hunter2" // a placeholder must not become the QR credential
	q := newQRLogin(conn, &bridgev2.User{})
	step, err := q.Start(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if step == nil || step.StepID != StepIDQR || step.DisplayAndWaitParams == nil ||
		step.DisplayAndWaitParams.Type != bridgev2.LoginDisplayTypeQR ||
		step.DisplayAndWaitParams.Data != payload || !step.DisplayAndWaitParams.CanCancel {
		t.Fatalf("QR step = %+v", step)
	}
	if q.auth.Account != "" || q.auth.Password != "" {
		t.Fatalf("QR must not inherit account/password: %q / %q", q.auth.Account, q.auth.Password)
	}
	if generateBody["previousId"] != nil {
		t.Errorf("unexpected previousId = %v", generateBody["previousId"])
	}
	if device, _ := generateBody["device"].(map[string]any); device["name"] != "bridge" || device["osVersion"] != "17" {
		t.Errorf("generate device = %v", device)
	}
}

func TestQRLoginReloginUsesStoredCredential(t *testing.T) {
	var generateBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&generateBody)
		_, _ = io.WriteString(w, `{"status":0,"url":"/talk/account/qrCodeLogin/info.json?id=stored-relogin","remainingSeconds":58}`)
	}))
	defer srv.Close()
	conn := qrTestConnector()
	conn.authBaseURL = srv.URL
	conn.cfg.AskForCredentials = true
	q := newQRLogin(conn, &bridgev2.User{})
	meta := &LoginMeta{
		Agent: "android", Account: "821012345678", Password: "stored-password",
		AppVer: "26.9.2", Language: "en", DeviceUUID: "old-device",
		DeviceName: "stored-name", DeviceModel: "stored-model", DeviceOS: "17",
	}
	_, err := q.StartWithParams(context.Background(), bridgev2.LoginStartParams{
		Override: loginForDedupeTest("old-login", meta),
	})
	if err != nil {
		t.Fatal(err)
	}
	if q.auth.Account != "01012345678" || q.auth.Password != "stored-password" ||
		q.auth.Device.Name != "stored-name" || q.auth.Device.UUID == "old-device" {
		t.Fatalf("relogin auth = %+v", q.auth)
	}
	if generateBody["previousId"] != nil {
		t.Errorf("previousId = %v", generateBody["previousId"])
	}
}

func TestQRLoginReloginDoesNotPromptForMissingPassword(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"status":0,"url":"/talk/account/qrCodeLogin/info.json?id=no-password","remainingSeconds":58}`)
	}))
	defer srv.Close()
	conn := qrTestConnector()
	conn.authBaseURL = srv.URL
	conn.cfg.AskForCredentials = true
	conn.cfg.Password = "hunter2"
	q := newQRLogin(conn, &bridgev2.User{})
	meta := &LoginMeta{Agent: "android", Account: "821012345678", AppVer: "26.9.2", Language: "en"}
	step, err := q.StartWithParams(context.Background(), bridgev2.LoginStartParams{
		Override: loginForDedupeTest("token-only", meta),
	})
	if err != nil {
		t.Fatal(err)
	}
	if step == nil || step.StepID != StepIDQR || q.auth.Password != "" {
		t.Fatalf("token-only QR re-login prompted or inherited a password: %+v / %q", step, q.auth.Password)
	}
}

func TestQRLoginRenewalRequiresAuthorizationWithoutPassword(t *testing.T) {
	c := &Client{meta: &LoginMeta{QR: true}}
	if err := c.renewCredential(context.Background()); !errors.Is(err, errQRLoginRequired) {
		t.Fatalf("renewal error = %v, want errQRLoginRequired", err)
	}
}

func TestQRLoginPasscodeStageIsNotRepeated(t *testing.T) {
	polls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/android/account/qrCodeLogin/cancel" {
			_, _ = io.WriteString(w, `{"status":0}`)
			return
		}
		polls++
		switch polls {
		case 1:
			_, _ = io.WriteString(w, `{"status":-150,"nextRequestIntervalInSeconds":0.001,"remainingSeconds":50}`)
		case 2, 3:
			_, _ = io.WriteString(w, `{"status":-100,"passcode":"0606","nextRequestIntervalInSeconds":0.001,"remainingSeconds":30}`)
		default:
			_, _ = io.WriteString(w, `{"status":0,"accessToken":"access","refreshToken":"refresh","tokenType":"bearer","recipe":"recipe","user":{"userId":123456,"accountId":654321,"displayAccountId":"+82 10-1234-5678"}}`)
		}
	}))
	defer srv.Close()

	q := newQRLogin(qrTestConnector(), &bridgev2.User{})
	q.auth = &kakao.DeviceAuth{BaseURL: srv.URL, Agent: "android", Device: kakao.Device{UUID: "device-id"}}
	q.challengeID = "synthetic-challenge"
	q.deadline = time.Now().Add(time.Minute)
	q.interval = time.Millisecond
	var received *kakao.TokenPair
	q.completeLogin = func(_ context.Context, tok *kakao.TokenPair) (*bridgev2.LoginStep, error) {
		received = tok
		return &bridgev2.LoginStep{Type: bridgev2.LoginStepTypeComplete}, nil
	}

	step, err := q.Wait(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if step == nil || step.StepID != StepIDQRPasscode || step.DisplayAndWaitParams == nil ||
		step.DisplayAndWaitParams.Type != bridgev2.LoginDisplayTypeCode || step.DisplayAndWaitParams.Data != "0606" {
		t.Fatalf("passcode step = %+v", step)
	}
	// The next Wait sees the same -100 code again. It must keep polling rather
	// than returning another code step, then finish with the token response.
	step, err = q.Wait(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if step == nil || step.Type != bridgev2.LoginStepTypeComplete {
		t.Fatalf("completion step = %+v", step)
	}
	if polls != 4 || received == nil || received.AccessToken != "access" || received.UserID != 123456 {
		t.Fatalf("polls=%d token=%+v", polls, received)
	}
}

func TestQRLoginCancelCallsRemoteCancel(t *testing.T) {
	var cancelBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&cancelBody)
		_, _ = io.WriteString(w, `{"status":0}`)
	}))
	defer srv.Close()
	q := newQRLogin(qrTestConnector(), &bridgev2.User{})
	q.auth = &kakao.DeviceAuth{BaseURL: srv.URL, Agent: "android", Device: kakao.Device{UUID: "device-id"}}
	q.challengeID = "synthetic-challenge"
	q.Cancel()
	if cancelBody["id"] != "synthetic-challenge" {
		t.Fatalf("cancel body = %v", cancelBody)
	}
	q.mu.Lock()
	finished := q.finished
	q.mu.Unlock()
	if !finished {
		t.Fatal("Cancel did not finish the login")
	}
	if _, err := q.CancelStep(context.Background()); !errors.Is(err, bridgev2.ErrLoginStepCancelled) {
		t.Fatalf("CancelStep error = %v", err)
	}
}
