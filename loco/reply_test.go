// SPDX-License-Identifier: AGPL-3.0-or-later

package loco

import (
	"bufio"
	"strings"
	"testing"
)

func askReply(t *testing.T, s *Session, r *bufio.Reader, do func() (Frame, error)) []Elem {
	t.Helper()
	type result struct {
		frame Frame
		err   error
	}
	done := make(chan result, 1)
	go func() {
		frame, err := do()
		done <- result{frame, err}
	}()
	frame, err := readFrame(r)
	if err != nil {
		t.Fatalf("reading reply WRITE: %v", err)
	}
	if frame.Cmd != "WRITE" {
		t.Fatalf("expected WRITE, got %q", frame.Cmd)
	}
	elems, _, err := DecodeDoc(frame.Body, 0)
	if err != nil {
		t.Fatalf("decoding reply WRITE: %v", err)
	}
	s.mu.Lock()
	pending := s.pending[frame.PID]
	s.mu.Unlock()
	if pending != nil {
		pending <- Frame{PID: frame.PID, Cmd: frame.Cmd,
			Body: EncodeDoc([]Elem{{Key: "status", Type: tInt32, Val: int32(0)}})}
	}
	return elems
}

func TestReplySourceAttachment(t *testing.T) {
	target := ChatLog{LogID: 99, AuthorID: 7, Type: MsgText, Text: "source text"}
	extra, err := ReplyWriteExtra(target)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"src_logId":99,"src_userId":7,"src_message":"source text","src_type":1,"src_spoilers":[]}`
	if extra != want {
		t.Fatalf("extra = %s, want %s", extra, want)
	}
}

func TestReplyPreviewUsesUTF16UnitsWithoutSplittingEmoji(t *testing.T) {
	if got := truncateReplyPreview(strings.Repeat("a", 101)); len(got) != 100 {
		t.Fatalf("preview length = %d, want 100", len(got))
	}
	got := truncateReplyPreview(strings.Repeat("a", 99) + "😀" + "b")
	if got != strings.Repeat("a", 99) {
		t.Fatalf("preview split a surrogate pair: %q", got)
	}
}

func TestReplyWriteBodyMatchesAndroidComposer(t *testing.T) {
	s, r := pipeSession(t)
	target := ChatLog{LogID: 99, AuthorID: 7, Type: MsgText, Text: "source text"}
	elems := askReply(t, s, r, func() (Frame, error) {
		return s.WriteReply(42, "reply text", target, 7)
	})
	wantField(t, elems, "chatId", int64(42))
	wantField(t, elems, "msgId", int64(7))
	wantField(t, elems, "msg", "reply text")
	wantField(t, elems, "type", int32(MsgReply))
	wantField(t, elems, "noSeen", false)
	wantField(t, elems, "scope", int32(1))
	wantField(t, elems, "silence", false)
	wantField(t, elems, "extra", `{"src_logId":99,"src_userId":7,"src_message":"source text","src_type":1,"src_spoilers":[]}`)
	wantKeys := []string{"chatId", "msgId", "msg", "type", "noSeen", "extra", "scope", "silence"}
	gotKeys := keysOf(elems)
	if strings.Join(gotKeys, ",") != strings.Join(wantKeys, ",") {
		t.Fatalf("field order = %v, want %v", gotKeys, wantKeys)
	}
}

func TestReplyRejectsMissingSource(t *testing.T) {
	if _, err := ReplyWriteExtra(ChatLog{Text: "no source"}); err == nil {
		t.Fatal("a reply without a source id must not be sent")
	}
}
