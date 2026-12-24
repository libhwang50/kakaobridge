// SPDX-License-Identifier: AGPL-3.0-or-later

package kknet

import (
	"fmt"
	"strconv"
	"strings"

	"maunium.net/go/mautrix/event"

	"github.com/libhwang50/kakaobridge/loco"
)

// richContentOf converts the inbound card types that have a native Matrix
// representation. Unknown or malformed attachments return false so the existing
// notice path can retain the message instead of inventing content.
func richContentOf(cl loco.ChatLog) (*event.MessageEventContent, bool) {
	switch cl.Type {
	case loco.MsgLocation:
		meta, ok := loco.LocationMetaOf(cl)
		if !ok {
			return nil, false
		}
		body := meta.Address
		if strings.TrimSpace(meta.Title) != "" {
			body = meta.Title
			if meta.Address != "" {
				body += "\n" + meta.Address
			}
		}
		if strings.TrimSpace(body) == "" {
			body = "KakaoTalk location"
		}
		geo := "geo:" + strconv.FormatFloat(meta.Latitude, 'f', -1, 64) + "," +
			strconv.FormatFloat(meta.Longitude, 'f', -1, 64)
		return &event.MessageEventContent{MsgType: event.MsgLocation, Body: body, GeoURI: geo}, true
	case loco.MsgProfile:
		meta, ok := loco.ProfileMetaOf(cl)
		if !ok {
			return nil, false
		}
		body := fmt.Sprintf("KakaoTalk profile: %s\nKakaoTalk user ID: %d", meta.NickName, meta.UserID)
		if meta.StatusMessage != "" {
			body += "\n" + meta.StatusMessage
		}
		return &event.MessageEventContent{MsgType: event.MsgText, Body: body}, true
	case loco.MsgPost:
		meta, ok := loco.PostMetaOf(cl)
		if !ok {
			return nil, false
		}
		lines := []string{"KakaoTalk post:"}
		if meta.Text != "" {
			lines = append(lines, meta.Text)
		}
		switch {
		case meta.Photos == 1:
			lines = append(lines, "[1 photo]")
		case meta.Photos > 1:
			lines = append(lines, fmt.Sprintf("[%d photos]", meta.Photos))
		}
		if meta.PollTitle != "" {
			lines = append(lines, "Poll: "+meta.PollTitle)
		}
		if meta.Unrendered > 0 {
			lines = append(lines, fmt.Sprintf("(%d post item(s) not shown; open KakaoTalk to view)", meta.Unrendered))
		}
		return &event.MessageEventContent{MsgType: event.MsgText, Body: strings.Join(lines, "\n")}, true
	case loco.MsgVote:
		meta, ok := loco.VoteMetaOf(cl)
		if !ok {
			return nil, false
		}
		var body strings.Builder
		body.WriteString("KakaoTalk poll: ")
		body.WriteString(meta.Title)
		for i, option := range meta.Options {
			fmt.Fprintf(&body, "\n%d. %s", i+1, option)
		}
		return &event.MessageEventContent{MsgType: event.MsgText, Body: body.String()}, true
	}
	return nil, false
}
