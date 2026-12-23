// SPDX-License-Identifier: AGPL-3.0-or-later

package kakao

// Info Talk can be hidden on a secondary device until its owner approves showing it on a PC or
// secondary device. The Android client's approval action is a POST with no body to this service;
// the account user id is the path parameter (measured on the emulator, not inferred from a chat id).
// The response uses `code` rather than the usual `status` field.

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
)

// subDeviceBase is the client API used by BizFriendsApi.subDevice/show. It is a variable so the
// request shape can be tested without changing the production gateway.
var subDeviceBase = "https://bzm-capi.kakao.com/client/"

func (c *Client) subDeviceRequest(ctx context.Context, method, path string) (*http.Request, error) {
	if c.A.Agent != "android" {
		return nil, fmt.Errorf("kakao: sub-device calls need android credentials, got %q", c.A.Agent)
	}
	if c.A.Version == "" || c.A.OSVersion == "" {
		return nil, fmt.Errorf("kakao: sub-device calls need the client version and OS version")
	}
	req, err := http.NewRequestWithContext(ctx, method, subDeviceBase+path, nil)
	if err != nil {
		return nil, fmt.Errorf("kakao: building sub-device call: %w", err)
	}
	c.setAuth(req)
	lang := c.A.Lang
	if lang == "" {
		lang = "ko"
	}
	req.Header.Set("A", fmt.Sprintf("android/%s/%s", c.A.Version, lang))
	platform := c.A.Platform
	if platform == "" {
		platform = "An"
	}
	req.Header.Set("User-Agent", fmt.Sprintf("KT/%s %s/%s %s", c.A.Version, platform, c.A.OSVersion, lang))
	return req, nil
}

// SubDeviceVisible reports whether Info Talk messages are visible on this account's PC/secondary
// devices. The client makes this GET during startup and uses the answer to decide whether approval
// is still needed.
func (c *Client) SubDeviceVisible(ctx context.Context, userID int64) (bool, error) {
	if userID <= 0 {
		return false, fmt.Errorf("kakao: sub-device visibility needs a positive user id")
	}
	req, err := c.subDeviceRequest(ctx, http.MethodGet, "subDevice/"+strconv.FormatInt(userID, 10))
	if err != nil {
		return false, err
	}
	out, err := c.round(req)
	if err != nil {
		return false, err
	}
	visible, ok := out["subDeviceVisible"].(bool)
	if !ok {
		return false, fmt.Errorf("kakao: sub-device visibility response has no boolean: %v", out)
	}
	return visible, nil
}

// ShowInfoTalkOnSubDevice approves Info Talk messages for this account's PC/secondary devices.
// Approval is account-wide and cannot be hidden again, so callers should make it once and only
// retry after a reconnect or a credential renewal.
func (c *Client) ShowInfoTalkOnSubDevice(ctx context.Context, userID int64) error {
	if userID <= 0 {
		return fmt.Errorf("kakao: sub-device approval needs a positive user id")
	}
	req, err := c.subDeviceRequest(ctx, http.MethodPost, "subDevice/show/"+strconv.FormatInt(userID, 10))
	if err != nil {
		return err
	}
	out, err := c.round(req)
	if err != nil {
		return err
	}
	if code := asString(out["code"]); code != "0000" {
		return fmt.Errorf("kakao: sub-device approval returned code %q (%v)", code, out)
	}
	return nil
}
