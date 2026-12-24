// SPDX-License-Identifier: AGPL-3.0-or-later

package loco

import (
	"encoding/json"
	"strings"
)

// PostMeta is a readable snapshot of a Boards post. Navigation URLs and board
// interaction are not part of the snapshot.
type PostMeta struct {
	Text       string
	Photos     int
	PollTitle  string
	Unrendered int
}

func PostMetaOf(cl ChatLog) (*PostMeta, bool) {
	raw, ok := richRaw(cl, MsgPost)
	if !ok {
		return nil, false
	}
	var a struct {
		Objects []json.RawMessage `json:"os"`
	}
	if !decodeRichJSON(raw, &a) || len(a.Objects) == 0 || len(a.Objects) > 16 {
		return nil, false
	}
	m := &PostMeta{}
	foundText := false
	for _, rawObject := range a.Objects {
		var object struct {
			Type       int               `json:"t"`
			Subtype    int               `json:"st"`
			Content    *string           `json:"ct"`
			Structured *string           `json:"jct"`
			Thumbnails []json.RawMessage `json:"th"`
			PollTitle  *string           `json:"tt"`
		}
		if !decodeRichJSON(string(rawObject), &object) {
			return nil, false
		}
		switch object.Type {
		case 1:
			if foundText || object.Structured == nil ||
				!richObjectFields(rawObject, "t", "ct", "jct") ||
				(object.Content != nil && !validRichString(*object.Content, 32<<10)) {
				return nil, false
			}
			var elements []json.RawMessage
			if !decodeRichJSON(*object.Structured, &elements) || len(elements) == 0 || len(elements) > 128 {
				return nil, false
			}
			var text strings.Builder
			for _, rawElement := range elements {
				if !richObjectFields(rawElement, "type", "text") {
					return nil, false
				}
				var element struct {
					Type string  `json:"type"`
					Text *string `json:"text"`
				}
				if !decodeRichJSON(string(rawElement), &element) || element.Type != "text" || element.Text == nil ||
					!validRichString(*element.Text, 16<<10) || text.Len()+len(*element.Text) > 32<<10 {
					return nil, false
				}
				text.WriteString(*element.Text)
			}
			if strings.TrimSpace(text.String()) == "" {
				return nil, false
			}
			m.Text = text.String()
			foundText = true
		case 2:
			if object.Subtype < 0 {
				return nil, false
			}
		case 3:
			// Announcement metadata has no rendered text of its own.
		case 5:
			if len(object.Thumbnails) == 0 || len(object.Thumbnails) > 64 || m.Photos+len(object.Thumbnails) > 64 {
				return nil, false
			}
			m.Photos += len(object.Thumbnails)
		case 9:
			if object.PollTitle == nil || strings.TrimSpace(*object.PollTitle) == "" ||
				!validRichString(*object.PollTitle, 4096) || m.PollTitle != "" {
				return nil, false
			}
			m.PollTitle = *object.PollTitle
		default:
			m.Unrendered++
		}
	}
	if foundText && strings.TrimSpace(m.Text) == "" {
		return nil, false
	}
	if !foundText && m.Photos == 0 && m.PollTitle == "" && m.Unrendered == 0 {
		return nil, false
	}
	return m, true
}

// VoteMeta is an inbound poll-creation snapshot, not a vote that Matrix can
// cast on Kakao's behalf.
type VoteMeta struct {
	Title   string
	Options []string
}

func VoteMetaOf(cl ChatLog) (*VoteMeta, bool) {
	raw, ok := richRaw(cl, MsgVote)
	if !ok {
		return nil, false
	}
	var a struct {
		VoteID  *int32            `json:"voteId"`
		PostID  *string           `json:"postId"`
		Subtype int               `json:"subtype"`
		Title   string            `json:"title"`
		Objects []json.RawMessage `json:"os"`
	}
	if !decodeRichJSON(raw, &a) || a.VoteID == nil || *a.VoteID < 0 || a.PostID != nil || a.Subtype != 1 ||
		strings.TrimSpace(a.Title) == "" || !validRichString(a.Title, 1024) ||
		len(a.Objects) == 0 || len(a.Objects) > 16 {
		return nil, false
	}
	m := &VoteMeta{Title: a.Title}
	foundPoll := false
	for _, rawObject := range a.Objects {
		var object struct {
			Type           int               `json:"t"`
			Subtype        int               `json:"st"`
			Title          string            `json:"tt"`
			ItemType       string            `json:"ittpe"`
			Items          []json.RawMessage `json:"its"`
			Unknown        bool              `json:"isUnknown"`
			ContentMessage string            `json:"contentMessage"`
		}
		if !decodeRichJSON(string(rawObject), &object) {
			return nil, false
		}
		switch object.Type {
		case 2:
			if object.Subtype != 4 {
				return nil, false
			}
		case 9:
			if foundPoll || object.Subtype != 1 || object.Title != a.Title ||
				(object.ItemType != "" && object.ItemType != "text") || object.Unknown ||
				object.ContentMessage != "" || len(object.Items) == 0 || len(object.Items) > 64 {
				return nil, false
			}
			for _, rawItem := range object.Items {
				if !richObjectFields(rawItem, "tt", "th") {
					return nil, false
				}
				var item struct {
					Title     string `json:"tt"`
					Thumbnail string `json:"th"`
				}
				if !decodeRichJSON(string(rawItem), &item) || strings.TrimSpace(item.Title) == "" ||
					!validRichString(item.Title, 4096) || item.Thumbnail != "" {
					return nil, false
				}
				m.Options = append(m.Options, item.Title)
			}
			foundPoll = true
		default:
			return nil, false
		}
	}
	if !foundPoll {
		return nil, false
	}
	return m, true
}

func richObjectFields(raw json.RawMessage, allowed ...string) bool {
	var fields map[string]json.RawMessage
	if !decodeRichJSON(string(raw), &fields) || fields == nil {
		return false
	}
	for key := range fields {
		found := false
		for _, want := range allowed {
			if key == want {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}
