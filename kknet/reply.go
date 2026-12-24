// SPDX-License-Identifier: AGPL-3.0-or-later

package kknet

import "maunium.net/go/mautrix/id"

// standardReplyEventID reads the rel_type/event_id reply relation used by Matrix clients. The
// mautrix version used by this bridge parses only the nested m.in_reply_to representation; the
// connector resolves this form from the raw event before asking for the Kakao source log.
func standardReplyEventID(raw map[string]any) id.EventID {
	relates, ok := raw["m.relates_to"].(map[string]any)
	if !ok || relates["rel_type"] != "m.in_reply_to" {
		return ""
	}
	eventID, _ := relates["event_id"].(string)
	return id.EventID(eventID)
}
