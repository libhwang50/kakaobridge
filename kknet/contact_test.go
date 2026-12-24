// SPDX-License-Identifier: AGPL-3.0-or-later

package kknet

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"maunium.net/go/mautrix/event"

	"github.com/libhwang50/kakaobridge/loco"
)

func TestContactPartPreservesVCardMetadata(t *testing.T) {
	data := []byte("BEGIN:VCARD\nVERSION:3.0\nFN:Synthetic Contact\nEND:VCARD\n")
	part := contactPart(&loco.ContactMeta{Name: "Synthetic Contact"}, data, "mxc://example/contact", nil)
	content := part.Content
	if part.Type != event.EventMessage || content.MsgType != event.MsgFile ||
		content.Body != "KakaoTalk contact: Synthetic Contact" || content.FileName != "contact.vcf" ||
		content.URL != "mxc://example/contact" || content.Info == nil ||
		content.Info.MimeType != "text/vcard" || content.Info.Size != len(data) {
		t.Fatalf("contact metadata changed: %+v", content)
	}
}

func TestContactUnavailableStillNamesTheContact(t *testing.T) {
	message := contactUnavailable(&loco.ContactMeta{Name: "Synthetic Contact"})
	content := message.Parts[0].Content
	if content.MsgType != event.MsgNotice || !strings.Contains(content.Body, "Synthetic Contact") ||
		!strings.Contains(content.Body, "contact unavailable") {
		t.Fatalf("contact fallback changed: %+v", content)
	}
}

func TestContactFetchHasItsOwnByteLimit(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("12345"))
	}))
	defer server.Close()
	oldHTTP := mediaHTTP
	mediaHTTP = server.Client()
	defer func() { mediaHTTP = oldHTTP }()
	client := &Client{}
	if _, _, err := client.fetchBytesLimit(context.Background(), server.URL, 4); err == nil {
		t.Fatal("a contact resource beyond its limit was accepted")
	}
	data, _, err := client.fetchBytesLimit(context.Background(), server.URL, 5)
	if err != nil || string(data) != "12345" {
		t.Fatalf("bounded contact fetch failed: %q, %v", data, err)
	}
}
