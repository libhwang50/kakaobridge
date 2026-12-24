// SPDX-License-Identifier: AGPL-3.0-or-later

package kknet

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/bridgev2/networkid"
	"maunium.net/go/mautrix/mediaproxy"

	"github.com/libhwang50/kakaobridge/loco"
)

// Avatar media ids name a profile revision, not a CDN address. The address can change without
// changing the user or room, while the revision in the id makes the Matrix avatar change too.
type avatarKind byte

const (
	avatarUser   avatarKind = 'u'
	avatarRoom   avatarKind = 'r'
	directPrefix            = "direct:"
)

func avatarURLRevision(url string) string {
	sum := sha256.Sum256([]byte(url))
	return hex.EncodeToString(sum[:])
}

func avatarMediaID(kind avatarKind, ident int64, url string) networkid.MediaID {
	return networkid.MediaID(fmt.Sprintf("%c%d.%s", kind, ident, avatarURLRevision(url)))
}

func avatarMediaHash(mediaID networkid.MediaID) [32]byte {
	return sha256.Sum256([]byte(mediaID))
}

func parseAvatarMediaID(mediaID string) (kind avatarKind, ident int64, revision string, err error) {
	if len(mediaID) < 3 || (mediaID[0] != byte(avatarUser) && mediaID[0] != byte(avatarRoom)) {
		return 0, 0, "", fmt.Errorf("kknet: %q is not a Kakao avatar media id", mediaID)
	}
	kind = avatarKind(mediaID[0])
	identText, revision, found := strings.Cut(mediaID[1:], ".")
	if !found || len(revision) != sha256.Size*2 {
		return 0, 0, "", fmt.Errorf("kknet: Kakao avatar media id %q has no revision", mediaID)
	}
	if ident, err = strconv.ParseInt(identText, 10, 64); err != nil || ident <= 0 {
		return 0, 0, "", fmt.Errorf("kknet: Kakao avatar media id %q names no profile", mediaID)
	}
	if _, err = hex.DecodeString(revision); err != nil {
		return 0, 0, "", fmt.Errorf("kknet: Kakao avatar media id %q has a bad revision: %w", mediaID, err)
	}
	return kind, ident, revision, nil
}

// avatarURLFromStoredID accepts both the old URL-only id and the direct-media id. The prefix is
// what makes an existing homeserver avatar migrate instead of being skipped as unchanged.
func avatarURLFromStoredID(stored networkid.AvatarID) string {
	return strings.TrimPrefix(string(stored), directPrefix)
}

func avatarURLForRevision(stored networkid.AvatarID, revision string) (string, bool) {
	url := avatarURLFromStoredID(stored)
	if url == "" || avatarURLRevision(url) != revision {
		return "", false
	}
	return url, true
}

// avatarForURL keeps the old byte-upload path when direct media is off. With direct media on it
// supplies MXC and a revision hash instead, so bridgev2 does not download the avatar just to hash it.
func (c *Client) avatarForURL(ctx context.Context, kind avatarKind, ident int64, url string) *bridgev2.Avatar {
	avatar := &bridgev2.Avatar{ID: networkid.AvatarID(url)}
	if c.conn.useDirectMedia() {
		mediaID := avatarMediaID(kind, ident, url)
		mxc, err := c.login.Bridge.Matrix.GenerateContentURI(ctx, mediaID)
		if err == nil {
			avatar.ID = networkid.AvatarID(directPrefix + url)
			avatar.MXC = mxc
			avatar.Hash = avatarMediaHash(mediaID)
			return avatar
		}
		if !errors.Is(err, bridgev2.ErrDirectMediaNotEnabled) && c.firstDirectMediaFailure() {
			c.login.Log.Warn().Err(err).Msg("Kakao avatar cannot be addressed directly; copying it to the homeserver instead")
		}
	}
	avatar.Get = func(ctx context.Context) ([]byte, error) {
		return fetchURL(ctx, url)
	}
	return avatar
}

// userInfoOf adds the direct-avatar path to the ordinary ghost conversion. Keeping the base
// conversion separate preserves the upload behavior and its tests when direct media is disabled.
func (c *Client) userInfoOf(ctx context.Context, m loco.Member) *bridgev2.UserInfo {
	info := userInfoOf(m)
	if info != nil && info.Avatar != nil {
		info.Avatar = c.avatarForURL(ctx, avatarUser, m.UserID, m.ProfileImageURL)
	}
	return info
}

// downloadAvatar resolves a profile revision through the same ghost/portal rows that hold the
// avatar id. This works after a restart; no in-memory URL map is needed.
func (c *Connector) downloadAvatar(ctx context.Context, mediaID networkid.MediaID) (mediaproxy.GetMediaResponse, error) {
	kind, ident, revision, err := parseAvatarMediaID(string(mediaID))
	if err != nil {
		return nil, err
	}
	var target string
	if kind == avatarUser {
		ghost, err := c.bridge.DB.Ghost.GetByID(ctx, networkid.UserID(strconv.FormatInt(ident, 10)))
		if err != nil {
			return nil, fmt.Errorf("kknet: cannot read avatar owner %d: %w", ident, err)
		}
		if ghost == nil {
			return nil, fmt.Errorf("kknet: avatar owner %d has no ghost row", ident)
		}
		target, _ = avatarURLForRevision(ghost.AvatarID, revision)
	} else {
		portals, err := c.bridge.DB.Portal.GetAll(ctx)
		if err != nil {
			return nil, fmt.Errorf("kknet: cannot read room avatars: %w", err)
		}
		chatID := strconv.FormatInt(ident, 10)
		for _, portal := range portals {
			if string(portal.PortalKey.ID) == chatID {
				if target, _ = avatarURLForRevision(portal.AvatarID, revision); target != "" {
					break
				}
			}
		}
	}
	if target == "" {
		return nil, fmt.Errorf("kknet: avatar revision %s is no longer stored for profile %d", revision, ident)
	}
	return &mediaproxy.GetMediaResponseURL{
		URL: target, ExpiresAt: mediaExpiry(&loco.AttachmentMeta{}, target),
	}, nil
}
