// SPDX-License-Identifier: AGPL-3.0-or-later

package loco

import (
	"bytes"
	"testing"
)

func TestLocationMetaOfReadsAndroidCoordinates(t *testing.T) {
	cl := ChatLog{Type: MsgLocation, Attachment: `{"lat":40.74839971667198,"lng":-73.98569975048304,` +
		`"a":"Synthetic landmark","t":"","c":true}`}
	meta, ok := LocationMetaOf(cl)
	if !ok {
		t.Fatal("the observed location shape was not accepted")
	}
	if meta.Latitude != 40.74839971667198 || meta.Longitude != -73.98569975048304 ||
		meta.Address != "Synthetic landmark" || !meta.Current {
		t.Fatalf("location fields changed: %+v", meta)
	}
}

func TestLocationMetaOfRejectsMissingOrInvalidCoordinates(t *testing.T) {
	for _, attachment := range []string{
		`{"lng":0}`,
		`{"lat":null,"lng":0}`,
		`{"lat":91,"lng":0}`,
		`{"lat":0,"lng":181}`,
		`{"lat":"1","lng":0}`,
		`{"lat":1e400,"lng":0}`,
		`{"lat":1,"lat":2,"lng":0}`,
	} {
		if _, ok := LocationMetaOf(ChatLog{Type: MsgLocation, Attachment: attachment}); ok {
			t.Errorf("invalid location accepted: %s", attachment)
		}
	}
}

func TestProfileMetaOfReadsSharedIdentity(t *testing.T) {
	cl := ChatLog{Type: MsgProfile, Attachment: `{"userId":42,"nickName":"Synthetic Profile",` +
		`"fullProfileImageUrl":"","profileImageUrl":"","statusMessage":"","accessPermit":"synthetic-permit"}`}
	meta, ok := ProfileMetaOf(cl)
	if !ok || meta.UserID != 42 || meta.NickName != "Synthetic Profile" || meta.StatusMessage != "" {
		t.Fatalf("profile fields changed: %+v, %v", meta, ok)
	}
	for _, attachment := range []string{
		`{"userId":0,"nickName":"Synthetic Profile"}`,
		`{"userId":42,"nickName":""}`,
		`{"userId":42,"nickName":"one","userId":43}`,
		`{"userId":42,"nickName":"one","statusMessage":7}`,
	} {
		if _, ok := ProfileMetaOf(ChatLog{Type: MsgProfile, Attachment: attachment}); ok {
			t.Errorf("invalid profile accepted: %s", attachment)
		}
	}
}

func TestContactMetaOfAndVCardFraming(t *testing.T) {
	cl := ChatLog{Type: MsgContact, Attachment: `{"k":"synthetic-contact-token.vcf",` +
		`"name":"Synthetic Contact","url":"https://talk.kakaocdn.net/synthetic/contact.vcf",` +
		`"expire":4102444800000,"rsc":"synthetic-resource","hfac":"synthetic-hfac"}`}
	meta, ok := ContactMetaOf(cl)
	if !ok || meta.Name != "Synthetic Contact" || meta.Expire != 4102444800000 {
		t.Fatalf("contact fields changed: %+v, %v", meta, ok)
	}
	vcard := []byte("BEGIN:VCARD\nVERSION:3.0\nFN:Synthetic Contact\n" +
		"N:Synthetic Contact\nTEL;TYPE=CELL:+1-202-555-0123\nEND:VCARD\n")
	if !ValidContactVCard(vcard) {
		t.Fatal("LF vCard was rejected")
	}
	crlf := bytes.ReplaceAll(vcard, []byte("\n"), []byte("\r\n"))
	if !ValidContactVCard(crlf) {
		t.Fatal("CRLF vCard was rejected")
	}
	for _, bad := range [][]byte{
		[]byte("not a vcard"),
		[]byte("BEGIN:VCARD\nVERSION:2.1\nEND:VCARD\n"),
		append(append([]byte{}, vcard...), vcard...),
		bytes.Repeat([]byte("x"), MaxContactBytes+1),
	} {
		if ValidContactVCard(bad) {
			t.Error("invalid contact resource accepted")
		}
	}
}

func TestContactMetaOfRejectsUnsafeOrMalformedMetadata(t *testing.T) {
	for _, attachment := range []string{
		`{"k":"token","name":"Synthetic Contact","url":"http://talk.kakaocdn.net/contact.vcf","expire":1}`,
		`{"k":"token","name":"bad\nname","url":"https://talk.kakaocdn.net/contact.vcf","expire":1}`,
		`{"k":"","name":"Synthetic Contact","url":"https://talk.kakaocdn.net/contact.vcf","expire":1}`,
		`{"k":"token","name":"Synthetic Contact","url":"https://example.com/contact.vcf","expire":1}`,
		`{"k":"token","name":"Synthetic Contact","url":"https://talk.kakaocdn.net/contact.vcf","expire":0}`,
		`{"k":"token","name":"one","name":"two","url":"https://talk.kakaocdn.net/contact.vcf","expire":1}`,
	} {
		if _, ok := ContactMetaOf(ChatLog{Type: MsgContact, Attachment: attachment}); ok {
			t.Errorf("invalid contact accepted: %s", attachment)
		}
	}
}

func TestRichAttachmentSurvivesLOCOChatLogDecoding(t *testing.T) {
	attachment := `{"lat":40.74839971667198,"lng":-73.98569975048304,"a":"Synthetic landmark","t":"","c":true}`
	body := EncodeDoc([]Elem{
		{Key: "status", Type: tInt32, Val: int32(0)},
		{Key: "chatLog", Type: tDoc, Val: []Elem{
			{Key: "logId", Type: tInt64, Val: int64(99)},
			{Key: "chatId", Type: tInt64, Val: int64(101)},
			{Key: "authorId", Type: tInt64, Val: int64(202)},
			{Key: "type", Type: tInt32, Val: MsgLocation},
			{Key: "message", Type: tString, Val: ""},
			{Key: "attachment", Type: tString, Val: attachment},
		}},
	})
	logs, _, err := ParseChatLogs(body)
	if err != nil || len(logs) != 1 {
		t.Fatalf("ParseChatLogs: %v, logs=%d", err, len(logs))
	}
	if _, ok := LocationMetaOf(logs[0]); !ok {
		t.Fatal("the location attachment did not survive BSON decoding")
	}
}
