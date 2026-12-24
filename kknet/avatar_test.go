// SPDX-License-Identifier: AGPL-3.0-or-later

package kknet

import (
	"testing"

	"maunium.net/go/mautrix/bridgev2/networkid"
)

func TestAvatarMediaIDRoundTripAndStoredIDMigration(t *testing.T) {
	const url = "https://cdn.example/avatar.jpg?size=640"
	for _, tc := range []struct {
		kind  avatarKind
		ident int64
	}{
		{avatarUser, 123456},
		{avatarRoom, 18484167895367455},
	} {
		mediaID := avatarMediaID(tc.kind, tc.ident, url)
		kind, ident, revision, err := parseAvatarMediaID(string(mediaID))
		if err != nil {
			t.Fatalf("parse %q: %v", mediaID, err)
		}
		if kind != tc.kind || ident != tc.ident {
			t.Errorf("parsed %q as kind %c id %d", mediaID, kind, ident)
		}
		stored := networkid.AvatarID(directPrefix + url)
		got, ok := avatarURLForRevision(stored, revision)
		if !ok || got != url {
			t.Errorf("direct stored id did not resolve: %q %v", got, ok)
		}
		// The old URL-only row must resolve too, which lets an old Matrix avatar be upgraded.
		got, ok = avatarURLForRevision(networkid.AvatarID(url), revision)
		if !ok || got != url {
			t.Errorf("old stored id did not resolve: %q %v", got, ok)
		}
	}
}

func TestAvatarMediaIDRejectsMalformedOrStaleRevisions(t *testing.T) {
	for _, bad := range []string{"", "m123.456", "u123", "u123.not-a-revision", "u0.0000"} {
		if _, _, _, err := parseAvatarMediaID(bad); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
	mediaID := avatarMediaID(avatarUser, 123, "https://cdn.example/one.jpg")
	_, _, revision, err := parseAvatarMediaID(string(mediaID))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := avatarURLForRevision(networkid.AvatarID("https://cdn.example/two.jpg"), revision); ok {
		t.Error("a different avatar URL matched the old revision")
	}
}
