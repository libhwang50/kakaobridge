// SPDX-License-Identifier: AGPL-3.0-or-later

package kknet

import "testing"

func TestStandardReplyEventID(t *testing.T) {
	raw := map[string]any{
		"m.relates_to": map[string]any{
			"rel_type": "m.in_reply_to",
			"event_id": "$source",
		},
	}
	if got := standardReplyEventID(raw); got != "$source" {
		t.Fatalf("standard reply relation resolved to %q, want $source", got)
	}
	for name, raw := range map[string]map[string]any{
		"missing relation": {},
		"wrong relation": {
			"m.relates_to": map[string]any{"rel_type": "m.replace", "event_id": "$other"},
		},
		"missing event id": {
			"m.relates_to": map[string]any{"rel_type": "m.in_reply_to"},
		},
		"nested relation is not this parser": {
			"m.relates_to": map[string]any{"m.in_reply_to": map[string]any{"event_id": "$source"}},
		},
	} {
		t.Run(name, func(t *testing.T) {
			if got := standardReplyEventID(raw); got != "" {
				t.Fatalf("unexpected reply id %q", got)
			}
		})
	}
}
