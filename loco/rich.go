// SPDX-License-Identifier: AGPL-3.0-or-later

package loco

import (
	"bytes"
	"encoding/json"
	"io"
	"math"
	"net/url"
	"strings"
	"unicode"
	"unicode/utf8"
)

const maxRichAttachmentBytes = 64 << 10

// decodeRichJSON accepts one bounded JSON value and rejects duplicate object keys at every depth.
// The limits are local admission policy, not limits reported by Kakao.
func decodeRichJSON(raw string, out any) bool {
	if len(raw) == 0 || len(raw) > maxRichAttachmentBytes || !utf8.ValidString(raw) {
		return false
	}
	dec := json.NewDecoder(strings.NewReader(raw))
	dec.UseNumber()
	state := richJSONState{}
	if !state.value(dec, 0) {
		return false
	}
	if _, err := dec.Token(); err != io.EOF {
		return false
	}
	return json.Unmarshal([]byte(raw), out) == nil
}

type richJSONState struct{ values int }

func (s *richJSONState) value(dec *json.Decoder, depth int) bool {
	if depth > 16 || s.values >= 1024 {
		return false
	}
	tok, err := dec.Token()
	if err != nil {
		return false
	}
	s.values++
	delim, ok := tok.(json.Delim)
	if !ok {
		return true
	}
	switch delim {
	case '{':
		keys := make(map[string]struct{})
		for dec.More() {
			keyToken, err := dec.Token()
			if err != nil {
				return false
			}
			key, ok := keyToken.(string)
			if !ok {
				return false
			}
			if _, exists := keys[key]; exists {
				return false
			}
			keys[key] = struct{}{}
			if len(keys) > 64 || !s.value(dec, depth+1) {
				return false
			}
		}
		end, err := dec.Token()
		return err == nil && end == json.Delim('}')
	case '[':
		count := 0
		for dec.More() {
			count++
			if count > 128 || !s.value(dec, depth+1) {
				return false
			}
		}
		end, err := dec.Token()
		return err == nil && end == json.Delim(']')
	default:
		return false
	}
}

func richRaw(cl ChatLog, typ int32) (string, bool) {
	if cl.Type != typ {
		return "", false
	}
	raw, ok := cl.Attachment.(string)
	return raw, ok
}

func validRichString(value string, max int) bool {
	return len(value) <= max && utf8.ValidString(value) && !strings.ContainsRune(value, 0)
}

// LocationMeta is the single-location card carried by type 16. Current is the
// sender's current-location flag, not a subscription to later updates.
type LocationMeta struct {
	Latitude  float64
	Longitude float64
	Address   string
	Title     string
	Current   bool
}

// LocationMetaOf reads the Android location attachment. Both coordinates are
// required and finite; missing or malformed coordinates are not a location at
// the equator/prime meridian by default.
func LocationMetaOf(cl ChatLog) (*LocationMeta, bool) {
	raw, ok := richRaw(cl, MsgLocation)
	if !ok {
		return nil, false
	}
	var a struct {
		Latitude  *float64 `json:"lat"`
		Longitude *float64 `json:"lng"`
		Address   string   `json:"a"`
		Title     string   `json:"t"`
		Current   bool     `json:"c"`
	}
	if !decodeRichJSON(raw, &a) || a.Latitude == nil || a.Longitude == nil ||
		math.IsNaN(*a.Latitude) || math.IsInf(*a.Latitude, 0) || *a.Latitude < -90 || *a.Latitude > 90 ||
		math.IsNaN(*a.Longitude) || math.IsInf(*a.Longitude, 0) || *a.Longitude < -180 || *a.Longitude > 180 ||
		!validRichString(a.Address, 4096) || !validRichString(a.Title, 1024) {
		return nil, false
	}
	return &LocationMeta{
		Latitude: *a.Latitude, Longitude: *a.Longitude, Address: a.Address, Title: a.Title, Current: a.Current,
	}, true
}

// ProfileMeta is a shared Kakao profile. Profile opening and access-permit
// authorization are deliberately not inferred from this payload.
type ProfileMeta struct {
	UserID        int64
	NickName      string
	StatusMessage string
}

func ProfileMetaOf(cl ChatLog) (*ProfileMeta, bool) {
	raw, ok := richRaw(cl, MsgProfile)
	if !ok {
		return nil, false
	}
	var a struct {
		UserID        int64  `json:"userId"`
		NickName      string `json:"nickName"`
		StatusMessage string `json:"statusMessage"`
	}
	if !decodeRichJSON(raw, &a) || a.UserID <= 0 || strings.TrimSpace(a.NickName) == "" ||
		!validRichString(a.NickName, 1024) || !validRichString(a.StatusMessage, 16<<10) {
		return nil, false
	}
	return &ProfileMeta{UserID: a.UserID, NickName: a.NickName, StatusMessage: a.StatusMessage}, true
}

const MaxContactBytes = 1 << 20

// ContactMeta is the direct vCard resource of a type-4 contact share. Expire is
// milliseconds since the Unix epoch, unlike the duration fields on media.
type ContactMeta struct {
	Token  string
	Name   string
	URL    string
	Expire int64
}

func ContactMetaOf(cl ChatLog) (*ContactMeta, bool) {
	raw, ok := richRaw(cl, MsgContact)
	if !ok {
		return nil, false
	}
	var a struct {
		Token  string `json:"k"`
		Name   string `json:"name"`
		URL    string `json:"url"`
		Expire int64  `json:"expire"`
	}
	if !decodeRichJSON(raw, &a) || a.Token == "" || len(a.Token) > 512 ||
		a.Name == "" || len(a.Name) > 512 || strings.IndexFunc(a.Name, unicode.IsControl) >= 0 ||
		a.Expire <= 0 || !validContactURL(a.URL) {
		return nil, false
	}
	return &ContactMeta{Token: a.Token, Name: a.Name, URL: a.URL, Expire: a.Expire}, true
}

func validContactURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.User != nil || u.Port() != "" || u.Path == "" {
		return false
	}
	host := strings.ToLower(u.Hostname())
	return host == "talk.kakaocdn.net" || strings.HasSuffix(host, ".talk.kakao.com")
}

// ValidContactVCard checks the observed vCard 3.0 framing without rewriting
// the bytes. LF and CRLF are both accepted; the original resource is uploaded.
func ValidContactVCard(data []byte) bool {
	if len(data) == 0 || len(data) > MaxContactBytes {
		return false
	}
	framing := bytes.ReplaceAll(data, []byte("\r\n"), []byte("\n"))
	return bytes.HasPrefix(framing, []byte("BEGIN:VCARD\nVERSION:3.0\n")) &&
		bytes.HasSuffix(framing, []byte("\nEND:VCARD\n")) &&
		bytes.Count(framing, []byte("BEGIN:VCARD")) == 1 && bytes.Count(framing, []byte("END:VCARD")) == 1
}
