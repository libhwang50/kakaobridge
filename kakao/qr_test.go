// SPDX-License-Identifier: AGPL-3.0-or-later

package kakao

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestQRPresentationPreservesPayloadAndRawPlus(t *testing.T) {
	payload := "/talk/account/qrCodeLogin/info.json?id=abc+def%2Fghi%3D"
	id, err := parseQRPresentation(payload)
	if err != nil {
		t.Fatal(err)
	}
	if id != "abc+def/ghi=" {
		t.Fatalf("id = %q", id)
	}
	absolute := "https://katalk.kakao.com" + payload
	if got, err := parseQRPresentation(absolute); err != nil || got != id {
		t.Fatalf("absolute presentation: id=%q err=%v", got, err)
	}
	for _, bad := range []string{
		"/talk/account/qrCodeLogin/other.json?id=x",
		"/talk/account/qrCodeLogin/info.json?other=x",
		"/talk/account/qrCodeLogin/info.json?id=one&id=two",
		"http://katalk.kakao.com/talk/account/qrCodeLogin/info.json?id=x",
		"/talk/account/qrCodeLogin/info.json?id=%zz",
	} {
		if _, err := parseQRPresentation(bad); err == nil {
			t.Errorf("accepted invalid presentation %q", bad)
		}
	}
}

func TestQRGeneratePollAndCancel(t *testing.T) {
	var generateBody, pollBody, cancelBody map[string]any
	polls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/android/account/qrCodeLogin/generate":
			generateBody = body
			_, _ = io.WriteString(w, `{"status":0,"url":"/talk/account/qrCodeLogin/info.json?id=synthetic+id%3D","remainingSeconds":58}`)
		case "/android/account/qrCodeLogin/login":
			pollBody = body
			polls++
			switch polls {
			case 1:
				_, _ = io.WriteString(w, `{"status":-150,"nextRequestIntervalInSeconds":5,"remainingSeconds":40}`)
			case 2:
				_, _ = io.WriteString(w, `{"status":-100,"passcode":"0606","nextRequestIntervalInSeconds":3,"remainingSeconds":30}`)
			default:
				_, _ = io.WriteString(w, `{"status":0,"accessToken":"access","refreshToken":"refresh","tokenType":"bearer","recipe":"recipe","countryIso":"KR","user":{"userId":123456,"accountId":654321,"displayAccountId":"+82 10-1234-5678"}}`)
			}
		case "/android/account/qrCodeLogin/cancel":
			cancelBody = body
			_, _ = io.WriteString(w, `{"status":0}`)
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			_, _ = io.WriteString(w, `{"status":-1}`)
		}
	}))
	defer srv.Close()

	a := &DeviceAuth{BaseURL: srv.URL, Agent: "android", AppVer: "26.9.2", Lang: "en",
		Device: Device{UUID: "device-id", Name: "bridge", Model: "linux", OSVersion: "17"}}
	challenge, err := a.GenerateQR(context.Background(), "old-device")
	if err != nil {
		t.Fatal(err)
	}
	if challenge.ID != "synthetic+id=" || challenge.Payload != "/talk/account/qrCodeLogin/info.json?id=synthetic+id%3D" || challenge.Remaining != 58*time.Second {
		t.Fatalf("challenge = %+v", challenge)
	}
	if generateBody["previousId"] != "old-device" {
		t.Errorf("previousId = %v", generateBody["previousId"])
	}
	if device, _ := generateBody["device"].(map[string]any); device["uuid"] != "device-id" || device["osVersion"] != "17" {
		t.Errorf("generate device = %v", device)
	}

	pending, err := a.PollQRLogin(context.Background(), challenge.ID)
	if err != nil || pending.Status != -150 || pending.Interval != 5*time.Second || pending.Remaining != 40*time.Second {
		t.Fatalf("pending = %+v, %v", pending, err)
	}
	code, err := a.PollQRLogin(context.Background(), challenge.ID)
	if err != nil || code.Status != -100 || code.Passcode != "0606" || code.Remaining != 30*time.Second {
		t.Fatalf("passcode = %+v, %v", code, err)
	}
	if pollBody["id"] != challenge.ID {
		t.Errorf("poll id = %v", pollBody["id"])
	}
	if device, _ := pollBody["device"].(map[string]any); len(device) != 1 || device["uuid"] != "device-id" {
		t.Errorf("poll device = %v", device)
	}
	approved, err := a.PollQRLogin(context.Background(), challenge.ID)
	if err != nil {
		t.Fatal(err)
	}
	if approved.Status != 0 || approved.Token == nil || approved.Token.AccessToken != "access" ||
		approved.Token.RefreshToken != "refresh" || approved.Token.UserID != 123456 ||
		approved.Token.AccountID != 654321 || approved.Token.DisplayAccountID != "+82 10-1234-5678" ||
		approved.Token.DeviceUUID != "device-id" {
		t.Fatalf("approved = %+v", approved)
	}

	if err := a.CancelQRLogin(context.Background(), challenge.ID); err != nil {
		t.Fatal(err)
	}
	if cancelBody["id"] != challenge.ID {
		t.Errorf("cancel id = %v", cancelBody["id"])
	}
}

func TestQRLoginRejectsIncompleteSuccess(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"status":0,"accessToken":"only-access","user":{"userId":123}}`)
	}))
	defer srv.Close()
	a := &DeviceAuth{BaseURL: srv.URL, Agent: "android", Device: Device{UUID: "device"}}
	if _, err := a.PollQRLogin(context.Background(), "challenge"); err == nil {
		t.Fatal("accepted a success response without a refresh token")
	}
}
