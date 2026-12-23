// SPDX-License-Identifier: AGPL-3.0-or-later

package kknet

import (
	"testing"

	"maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/bridgev2/database"
	"maunium.net/go/mautrix/bridgev2/networkid"
)

func loginForDedupeTest(id string, meta *LoginMeta) *bridgev2.UserLogin {
	return &bridgev2.UserLogin{UserLogin: &database.UserLogin{
		ID: networkid.UserLoginID(id), Metadata: meta,
	}}
}

func TestReusableLoginIDMatchesKakaoAccountNumber(t *testing.T) {
	old := &LoginMeta{UserID: 123456789, AccountID: 987654321, Account: "821012345678", MintedAt: 100}
	newerDevice := &LoginMeta{UserID: 123456789, AccountID: 987654321, Account: "01012345678", DeviceUUID: "new-device", MintedAt: 200}
	other := &LoginMeta{UserID: 999, AccountID: 999, Account: "821099999999", MintedAt: 1}
	logins := []*bridgev2.UserLogin{
		loginForDedupeTest("other", other),
		loginForDedupeTest("new-row", newerDevice),
		loginForDedupeTest("old-row", old),
	}
	id, ok := reusableLoginID(logins, newerDevice)
	if !ok || id != "old-row" {
		t.Fatalf("reused %q, %v; want the original account row", id, ok)
	}
}

func TestReusableLoginIDUsesAccountIDAndCanonicalNumber(t *testing.T) {
	byAccountID := &LoginMeta{AccountID: 987654321, Account: "821012345678", MintedAt: 100}
	byNumber := &LoginMeta{Account: "01012345678", MintedAt: 200}
	id, ok := reusableLoginID([]*bridgev2.UserLogin{loginForDedupeTest("account-row", byAccountID)}, byNumber)
	if !ok || id != "account-row" {
		t.Fatalf("account id/number did not match: %q, %v", id, ok)
	}
	id, ok = reusableLoginID([]*bridgev2.UserLogin{loginForDedupeTest("number-row", byNumber)}, byAccountID)
	if !ok || id != "number-row" {
		t.Fatalf("canonical account number did not match: %q, %v", id, ok)
	}
}

func TestMatchingLoginsReturnsCanonicalAndDuplicates(t *testing.T) {
	old := &LoginMeta{UserID: 123456789, Account: "821012345678", MintedAt: 100}
	middle := &LoginMeta{UserID: 123456789, Account: "01012345678", MintedAt: 200}
	newest := &LoginMeta{UserID: 123456789, Account: "821012345678", MintedAt: 300}
	canonical, duplicates := matchingLogins([]*bridgev2.UserLogin{
		loginForDedupeTest("new", newest),
		loginForDedupeTest("old", old),
		loginForDedupeTest("middle", middle),
	}, newest)
	if canonical == nil || canonical.ID != "old" {
		t.Fatalf("canonical = %v; want old", canonical)
	}
	if len(duplicates) != 2 {
		t.Fatalf("got %d duplicates; want 2", len(duplicates))
	}
	seen := map[networkid.UserLoginID]bool{}
	for _, duplicate := range duplicates {
		seen[duplicate.ID] = true
	}
	if !seen["new"] || !seen["middle"] {
		t.Fatalf("duplicates = %v; want new and middle", seen)
	}
}

func TestReusableLoginIDDoesNotMatchMissingOrDifferentAccounts(t *testing.T) {
	meta := &LoginMeta{UserID: 123456789, Account: "821012345678"}
	for name, old := range map[string]*LoginMeta{
		"missing ids":    {Account: "821099999999"},
		"different user": {UserID: 999, AccountID: 999, Account: "821099999999"},
		"nil":            nil,
	} {
		if _, ok := reusableLoginID([]*bridgev2.UserLogin{loginForDedupeTest("row", old)}, meta); ok {
			t.Errorf("%s unexpectedly matched", name)
		}
	}
	if _, ok := reusableLoginID(nil, meta); ok {
		t.Error("an empty login list matched")
	}
}
