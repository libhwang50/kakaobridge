// SPDX-License-Identifier: AGPL-3.0-or-later

package loco

import (
	"encoding/json"
	"fmt"
	"time"
	"unicode/utf16"
	"unicode/utf8"
)

// The Android reply composer keeps a short source preview beside the reply. The 100 UTF-16-unit
// limit is the protocol contract used by the other Kakao client implementations; the field names and
// WRITE envelope were measured in docs/protocol-notes.md.
const maxReplyPreviewUTF16 = 100

// ReplyWriteExtra serializes the source attachment of a type-26 WRITE. The order is the one sent by
// the Android composer; JSON object order is not semantic, but keeping it stable makes wire tests useful.
func ReplyWriteExtra(target ChatLog) (string, error) {
	if target.LogID <= 0 || target.AuthorID <= 0 || target.Type <= 0 {
		return "", fmt.Errorf("loco: reply target needs a log id, author id, and message type")
	}
	if !utf8.ValidString(target.Text) {
		return "", fmt.Errorf("loco: reply target text is not valid UTF-8")
	}
	doc := struct {
		LogID    int64  `json:"src_logId"`
		UserID   int64  `json:"src_userId"`
		Message  string `json:"src_message"`
		Type     int32  `json:"src_type"`
		Spoilers []any  `json:"src_spoilers"`
	}{
		LogID: target.LogID, UserID: target.AuthorID,
		Message: truncateReplyPreview(target.Text), Type: target.Type,
		Spoilers: make([]any, 0),
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		return "", fmt.Errorf("loco: encoding reply source: %w", err)
	}
	return string(raw), nil
}

// truncateReplyPreview limits the quoted preview without splitting a UTF-16 surrogate pair.
func truncateReplyPreview(message string) string {
	units := utf16.Encode([]rune(message))
	if len(units) <= maxReplyPreviewUTF16 {
		return message
	}
	units = units[:maxReplyPreviewUTF16]
	if last := units[len(units)-1]; last >= 0xd800 && last <= 0xdbff {
		units = units[:len(units)-1]
	}
	return string(utf16.Decode(units))
}

// WriteReply sends one type-26 message. A reply is a mutation, not a retryable read: the caller must
// not repeat it after an ambiguous transport result.
func (s *Session) WriteReply(chatID int64, msg string, target ChatLog, msgID int64) (Frame, error) {
	if chatID <= 0 || msg == "" || !utf8.ValidString(msg) {
		return Frame{}, fmt.Errorf("loco: invalid reply chat id or message")
	}
	extra, err := ReplyWriteExtra(target)
	if err != nil {
		return Frame{}, err
	}
	// This is the Android composer's measured field order and envelope. In particular, noSeen is
	// present alongside scope and silence; it is not interchangeable with the ordinary WRITE shape.
	body := EncodeDoc([]Elem{
		{Key: "chatId", Type: tInt64, Val: chatID},
		{Key: "msgId", Type: tInt64, Val: msgID},
		{Key: "msg", Type: tString, Val: msg},
		{Key: "type", Type: tInt32, Val: MsgReply},
		{Key: "noSeen", Type: tBool, Val: false},
		{Key: "extra", Type: tString, Val: extra},
		{Key: "scope", Type: tInt32, Val: 1},
		{Key: "silence", Type: tBool, Val: false},
	})
	return s.Request("WRITE", body, 8*time.Second)
}
