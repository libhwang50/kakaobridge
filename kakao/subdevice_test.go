// SPDX-License-Identifier: AGPL-3.0-or-later

package kakao

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestSubDeviceVisibilityAndApprovalUseMeasuredCalls(t *testing.T) {
	var gotMethod, gotPath, gotBody, gotAuth, gotA, gotUA string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod, gotPath = r.Method, r.URL.Path
		gotAuth, gotA, gotUA = r.Header.Get("authorization"), r.Header.Get("A"), r.Header.Get("User-Agent")
		body, _ := io.ReadAll(r.Body)
		gotBody = string(body)
		switch r.Method {
		case http.MethodGet:
			fmt.Fprint(w, `{"code":"0000","subDeviceVisible":false}`)
		case http.MethodPost:
			fmt.Fprint(w, `{"code":"0000"}`)
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	defer srv.Close()
	old := subDeviceBase
	subDeviceBase = srv.URL + "/client/"
	defer func() { subDeviceBase = old }()

	c := New(Auth{Token: "tok", DeviceID: "dev", Agent: "android", Version: "26.9.2",
		OSVersion: "17", Platform: "An", Lang: "en"})
	visible, err := c.SubDeviceVisible(context.Background(), 447137810)
	if err != nil {
		t.Fatalf("SubDeviceVisible: %v", err)
	}
	if visible {
		t.Fatal("the measured response says false, not true")
	}
	if err := c.ShowInfoTalkOnSubDevice(context.Background(), 447137810); err != nil {
		t.Fatalf("ShowInfoTalkOnSubDevice: %v", err)
	}
	if gotMethod != http.MethodPost || gotPath != "/client/subDevice/show/447137810" {
		t.Errorf("approval used %s %s", gotMethod, gotPath)
	}
	if gotBody != "" {
		t.Errorf("approval body = %q, want empty", gotBody)
	}
	if gotAuth != "tok-dev" || gotA != "android/26.9.2/en" || gotUA != "KT/26.9.2 An/17 en" {
		t.Errorf("headers = auth %q, A %q, UA %q", gotAuth, gotA, gotUA)
	}
}

func TestSubDeviceApprovalRejectsAnUnsuccessfulCode(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"code":"0001"}`)
	}))
	defer srv.Close()
	old := subDeviceBase
	subDeviceBase = srv.URL + "/client/"
	defer func() { subDeviceBase = old }()
	c := New(Auth{Token: "tok", DeviceID: "dev", Agent: "android", Version: "26.9.2", OSVersion: "17"})
	if err := c.ShowInfoTalkOnSubDevice(context.Background(), 447137810); err == nil {
		t.Fatal("a non-zero approval code was accepted")
	}
}
