// SPDX-License-Identifier: AGPL-3.0-or-later

package kknet

import (
	"context"
	"strings"
	"testing"

	"maunium.net/go/mautrix/event"

	"github.com/libhwang50/kakaobridge/loco"
)

func TestLocationContentUsesNativeGeoURI(t *testing.T) {
	cl := loco.ChatLog{Type: loco.MsgLocation, Attachment: `{"lat":40.74839971667198,"lng":-73.98569975048304,` +
		`"a":"Synthetic landmark","t":"","c":true}`}
	content, ok := richContentOf(cl)
	if !ok || content.MsgType != event.MsgLocation || content.Body != "Synthetic landmark" ||
		content.GeoURI != "geo:40.74839971667198,-73.98569975048304" {
		t.Fatalf("location conversion changed: %+v, %v", content, ok)
	}
	cl.Attachment = `{"lat":1.25,"lng":2.5,"a":"Synthetic address","t":"Synthetic title"}`
	content, ok = richContentOf(cl)
	if !ok || content.Body != "Synthetic title\nSynthetic address" {
		t.Fatalf("title/address body changed: %+v", content)
	}
}

func TestProfileContentNamesSharedIdentity(t *testing.T) {
	cl := loco.ChatLog{Type: loco.MsgProfile, Attachment: `{"userId":42,"nickName":"Synthetic Profile",` +
		`"statusMessage":"Synthetic status"}`}
	content, ok := richContentOf(cl)
	want := "KakaoTalk profile: Synthetic Profile\nKakaoTalk user ID: 42\nSynthetic status"
	if !ok || content.MsgType != event.MsgText || content.Body != want {
		t.Fatalf("profile conversion changed: %+v, %v", content, ok)
	}
}

func TestPostAndPollContentAreReadableSnapshots(t *testing.T) {
	post := loco.ChatLog{Type: loco.MsgPost, Attachment: `{"os":[` +
		`{"t":5,"th":[{"synthetic":true}]},` +
		`{"t":1,"jct":"[{\"type\":\"text\",\"text\":\"Synthetic post\"}]"},` +
		`{"t":9,"tt":"Synthetic poll"},{"t":7}]}`}
	content, ok := richContentOf(post)
	want := "KakaoTalk post:\nSynthetic post\n[1 photo]\nPoll: Synthetic poll\n" +
		"(1 post item(s) not shown; open KakaoTalk to view)"
	if !ok || content.Body != want {
		t.Fatalf("post conversion changed: %+v, %v", content, ok)
	}
	poll := loco.ChatLog{Type: loco.MsgVote, Attachment: `{"voteId":0,"subtype":1,"title":"Synthetic Poll","os":[` +
		`{"t":9,"st":1,"tt":"Synthetic Poll","its":[{"tt":"Alpha"},{"tt":"Beta"}]}]}`}
	content, ok = richContentOf(poll)
	if !ok || content.Body != "KakaoTalk poll: Synthetic Poll\n1. Alpha\n2. Beta" {
		t.Fatalf("poll conversion changed: %+v, %v", content, ok)
	}
}

func TestMalformedRichAttachmentKeepsNoticeFallback(t *testing.T) {
	cl := loco.ChatLog{Type: loco.MsgLocation, Text: "location", Attachment: `{"lat":91,"lng":0}`}
	if _, ok := richContentOf(cl); ok {
		t.Fatal("invalid location was converted")
	}
	content := convertedContentOf(cl)
	if content.MsgType != event.MsgNotice || !strings.Contains(content.Body, "not bridged") {
		t.Fatalf("invalid location lost its notice fallback: %+v", content)
	}
}

func TestConvertChatLogUsesRichConverters(t *testing.T) {
	client := &Client{}
	location := loco.ChatLog{Type: loco.MsgLocation, Attachment: `{"lat":1.25,"lng":2.5,"a":"Synthetic landmark"}`}
	converted, err := client.convertChatLog(context.Background(), nil, nil, location)
	if err != nil || len(converted.Parts) != 1 || converted.Parts[0].Content.MsgType != event.MsgLocation {
		t.Fatalf("location did not use the rich converter: %+v, %v", converted, err)
	}
	contact := loco.ChatLog{Type: loco.MsgContact, Text: "contact", Attachment: `{}`}
	converted, err = client.convertChatLog(context.Background(), nil, nil, contact)
	if err != nil || len(converted.Parts) != 1 || converted.Parts[0].Content.MsgType != event.MsgNotice {
		t.Fatalf("malformed contact did not keep its notice: %+v, %v", converted, err)
	}
}
