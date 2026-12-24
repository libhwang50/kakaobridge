// SPDX-License-Identifier: AGPL-3.0-or-later

package kakao

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/url"
	"strings"
	"time"
)

// QRChallenge is the server-issued presentation for a QR registration. Payload
// is deliberately kept verbatim: Android's scanner accepts the relative
// /talk/account/qrCodeLogin/info.json path, and changing it can invalidate the
// challenge even when the id is unchanged.
type QRChallenge struct {
	ID        string
	Payload   string
	Remaining time.Duration
}

// QRLoginResult is one qrCodeLogin/login poll. Status -150 means that the QR
// has not been approved yet. Status -100 means that the main device is asking
// for the four-digit passcode; Passcode is then the code to display. Status 0
// carries the token pair in Token.
type QRLoginResult struct {
	Status    int
	Passcode  string
	Remaining time.Duration
	Interval  time.Duration
	Token     *TokenPair
}

const qrInfoPath = "/talk/account/qrCodeLogin/info.json"

// parseQRPresentation validates the small account-info URL grammar used by the
// clients. In particular, PathUnescape is used instead of QueryUnescape: a
// literal '+' in a base64 challenge is data, not a space. The original payload
// is returned separately and never rebuilt.
func parseQRPresentation(payload string) (string, error) {
	u, err := url.Parse(payload)
	if err != nil {
		return "", fmt.Errorf("kakao: invalid QR presentation: %w", err)
	}
	validRelative := u.Scheme == "" && u.Host == ""
	validHTTPS := u.Scheme == "https" && u.Host == "katalk.kakao.com"
	if (!validRelative && !validHTTPS) || u.User != nil || u.Path != qrInfoPath || u.Fragment != "" {
		return "", fmt.Errorf("kakao: unexpected QR presentation")
	}
	parts := strings.Split(u.RawQuery, "&")
	if len(parts) != 1 || parts[0] == "" {
		return "", fmt.Errorf("kakao: QR presentation must have one id")
	}
	name, value, found := strings.Cut(parts[0], "=")
	name, nameErr := url.PathUnescape(name)
	value, valueErr := url.PathUnescape(value)
	if !found || nameErr != nil || valueErr != nil || name != "id" || value == "" {
		return "", fmt.Errorf("kakao: QR presentation has no usable id")
	}
	return value, nil
}

func qrSeconds(raw any) (time.Duration, error) {
	seconds, ok := raw.(float64)
	if !ok || math.IsNaN(seconds) || math.IsInf(seconds, 0) || seconds <= 0 ||
		seconds > float64((1<<63-1))/float64(time.Second) {
		return 0, fmt.Errorf("kakao: invalid QR duration")
	}
	return time.Duration(seconds * float64(time.Second)), nil
}

// qrField also accepts the nested response object used by the Mac client. The
// Android measurements use the top-level fields; retaining the nested form
// makes the decoder useful without changing the request contract.
func qrField(out map[string]any, key string) any {
	if value, ok := out[key]; ok {
		return value
	}
	if nested, ok := out["response"].(map[string]any); ok {
		return nested[key]
	}
	return nil
}

// GenerateQR asks for a QR challenge for the device in a.Device. Account and
// password are not part of this request. previousID is optional and is sent as
// previousId only when the caller has a device to replace.
func (a *DeviceAuth) GenerateQR(ctx context.Context, previousID string) (*QRChallenge, error) {
	body := map[string]any{"device": a.Device}
	if previousID != "" {
		body["previousId"] = previousID
	}
	var out map[string]any
	if err := a.postJSON(ctx, a.Agent+"/account/qrCodeLogin/generate", body, &out); err != nil {
		return nil, err
	}
	payload, _ := out["url"].(string)
	id, err := parseQRPresentation(payload)
	if err != nil {
		return nil, err
	}
	remaining, err := qrSeconds(out["remainingSeconds"])
	if err != nil {
		return nil, err
	}
	return &QRChallenge{ID: id, Payload: payload, Remaining: remaining}, nil
}

// PollQRLogin polls the challenge created for a.Device. Both pending statuses
// are normal results, not transport errors; other gateway statuses retain the
// usual StatusError.
func (a *DeviceAuth) PollQRLogin(ctx context.Context, challengeID string) (*QRLoginResult, error) {
	if challengeID == "" {
		return nil, fmt.Errorf("kakao: cannot poll an empty QR challenge")
	}
	var out map[string]any
	err := a.postJSON(ctx, a.Agent+"/account/qrCodeLogin/login", map[string]any{
		"device": map[string]any{"uuid": a.Device.UUID},
		"id":     challengeID,
	}, &out)
	res := &QRLoginResult{}
	if raw := qrField(out, "nextRequestIntervalInSeconds"); raw != nil {
		interval, durationErr := qrSeconds(raw)
		if durationErr != nil {
			return nil, durationErr
		}
		res.Interval = interval
	}
	if raw := qrField(out, "remainingSeconds"); raw != nil {
		remaining, durationErr := qrSeconds(raw)
		if durationErr != nil {
			return nil, durationErr
		}
		res.Remaining = remaining
	}
	res.Passcode, _ = qrField(out, "passcode").(string)
	if err != nil {
		statusErr, ok := err.(*StatusError)
		if !ok {
			return nil, err
		}
		res.Status = statusErr.Status
		if res.Status != -150 && res.Status != -100 {
			return nil, err
		}
		return res, nil
	}
	res.Status = 0
	tok, tokenErr := tokenPairFromQR(out, a.Device.UUID)
	if tokenErr != nil {
		return nil, tokenErr
	}
	res.Token = tok
	return res, nil
}

// CancelQRLogin abandons a pending challenge. It is best-effort during login
// cancellation; the caller may log the error without hiding the original
// cancellation result.
func (a *DeviceAuth) CancelQRLogin(ctx context.Context, id string) error {
	if id == "" {
		return fmt.Errorf("kakao: cannot cancel an empty QR challenge")
	}
	var out map[string]any
	return a.postJSON(ctx, a.Agent+"/account/qrCodeLogin/cancel", map[string]any{
		"device": map[string]any{"uuid": a.Device.UUID},
		"id":     id,
	}, &out)
}

type qrTokenUser struct {
	UserID             int64  `json:"userId"`
	AccountID          int64  `json:"accountId"`
	AutoLoginAccountID string `json:"autoLoginAccountId"`
	DisplayAccountID   string `json:"displayAccountId"`
	CountryISO         string `json:"countryIso"`
}

type qrTokenResponse struct {
	AccessToken        string      `json:"accessToken"`
	RefreshToken       string      `json:"refreshToken"`
	TokenType          string      `json:"tokenType"`
	Recipe             string      `json:"recipe"`
	CountryISO         string      `json:"countryIso"`
	AutoLoginAccountID string      `json:"autoLoginAccountId"`
	DisplayAccountID   string      `json:"displayAccountId"`
	MainDeviceAgent    string      `json:"mainDeviceAgentName"`
	MainDeviceVersion  string      `json:"mainDeviceAppVersion"`
	ServerTime         int64       `json:"serverTime"`
	User               qrTokenUser `json:"user"`

	// The registration tools normalize these names to snake_case. Accepting
	// them here as well costs nothing and keeps the decoder compatible with a
	// captured response that has already passed through that tool.
	AccessTokenSnake  string `json:"access_token"`
	RefreshTokenSnake string `json:"refresh_token"`
	TokenTypeSnake    string `json:"token_type"`
}

func tokenPairFromQR(out map[string]any, deviceUUID string) (*TokenPair, error) {
	buf, err := json.Marshal(out)
	if err != nil {
		return nil, err
	}
	var wire qrTokenResponse
	if err := json.Unmarshal(buf, &wire); err != nil {
		return nil, fmt.Errorf("kakao: decoding QR login reply: %w", err)
	}
	tok := &TokenPair{
		AccessToken:        wire.AccessToken,
		RefreshToken:       wire.RefreshToken,
		TokenType:          wire.TokenType,
		Recipe:             wire.Recipe,
		CountryIso:         wire.CountryISO,
		AutoLoginAccountID: wire.AutoLoginAccountID,
		DisplayAccountID:   wire.DisplayAccountID,
		MainDeviceAgent:    wire.MainDeviceAgent,
		MainDeviceVersion:  wire.MainDeviceVersion,
		ServerTime:         wire.ServerTime,
		UserID:             wire.User.UserID,
		AccountID:          wire.User.AccountID,
		DeviceUUID:         deviceUUID,
	}
	if tok.AccessToken == "" {
		tok.AccessToken = wire.AccessTokenSnake
	}
	if tok.RefreshToken == "" {
		tok.RefreshToken = wire.RefreshTokenSnake
	}
	if tok.TokenType == "" {
		tok.TokenType = wire.TokenTypeSnake
	}
	if tok.AutoLoginAccountID == "" {
		tok.AutoLoginAccountID = wire.User.AutoLoginAccountID
	}
	if tok.DisplayAccountID == "" {
		tok.DisplayAccountID = wire.User.DisplayAccountID
	}
	if tok.CountryIso == "" {
		tok.CountryIso = wire.User.CountryISO
	}
	if tok.AccessToken == "" || tok.RefreshToken == "" || tok.UserID == 0 {
		return nil, fmt.Errorf("kakao: QR login returned an incomplete token pair")
	}
	if tok.ServerTime == 0 {
		tok.ServerTime = time.Now().Unix()
	}
	return tok, nil
}
