// SPDX-License-Identifier: AGPL-3.0-or-later

package kknet

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"sync"
	"time"

	"maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/bridgev2/database"
	"maunium.net/go/mautrix/bridgev2/networkid"
	"maunium.net/go/mautrix/bridgev2/status"
	"maunium.net/go/mautrix/event"

	"github.com/libhwang50/kakaobridge/kakao"
	"github.com/libhwang50/kakaobridge/loco"
)

// Client is one KakaoTalk account session (bridgev2.NetworkAPI). It holds the credential the login
// flow produced and can renew it on its own: a *registered* device keeps the same token pair across
// session ends and re-mints it with login.json (docs/protocol-notes.md §4), so no human is
// needed to keep this alive. A win32 (PC) session has neither property, which is why the config
// defaults to the android namespace.
type Client struct {
	conn  *Connector
	login *bridgev2.UserLogin
	meta  *LoginMeta
	auth  *kakao.DeviceAuth

	mu       sync.Mutex
	loggedIn bool
	lastErr  string

	// The live LOCO session and what it has told us about. The caches are deliberately separate from
	// the credential state: they describe the connection, and they are dropped when it closes.
	stopped bool // the operator stopped this login; the pump must not reconnect
	// connecting says a Connect is in progress on this client. One device credential carries one LOCO
	// session, so a second Connect on the same client would get the first kicked out.
	connecting bool
	sess       *loco.Session
	pumpStop   context.CancelFunc
	rooms      map[int64]*roomData
	users      map[int64]loco.Member
	// seenIn remembers a chat where each person's message appeared. Kakao answers a profile request about
	// a room, so the room a person spoke in is the right place to ask about them.
	seenIn    map[int64]int64
	seenChats map[int64]string // chatId -> chat type, from LOGINLIST
	// friends is the account's contact list, read at most once per connection. A device of the kind this
	// bridge registers is not granted that list (measured: the endpoint answers {"status":-500}), so the
	// outcome — names, or the lack of any — is remembered instead of asked again for every person a room
	// mentions, which would slow down the room whose events are handled one after another.
	friendsMu   sync.Mutex
	friends     map[int64]loco.Member
	friendsRead bool
	// links maps an Open Link id to the chat that uses it. Only rooms whose CHATINFO has been read are
	// in here, which is what lets a SYNCLINKUP push find the room it describes.
	links map[int64]int64
	// bridged lists the Kakao log ids this client has put in Matrix, per chat, in increasing order.
	// A read marker names a log id, and it may name a message the bridge never bridged (a type it
	// skips, or history Kakao did not serve), so the bridge needs to know what it did bridge in order
	// to put the receipt on the nearest older message that is actually there.
	bridged map[int64][]int64
	// reactions remembers the reaction state last sent to Matrix per message, and reactionAt when a
	// room's reactions were last read. Kakao does not push reactions, so reading them is the bridge's
	// own schedule, and the remembered revision is what keeps that schedule from re-sending a state
	// Matrix already has.
	reactions  map[int64]reactionState
	reactionAt map[int64]time.Time
	// reactionImages holds the mxc:// URI of each Kakao reaction picture the bridge has uploaded, so a
	// room with the same reaction on a hundred messages costs one upload (see reactionImage).
	reactionImages map[string]string
	// directMediaWarned keeps a direct-media failure to one warning per session instead of one per media
	// message; every such message still bridges, by copying the media as before.
	directMediaWarned bool
	// Info Talk approval is account-wide. Check it once per login; a failed check is retried on the
	// next reconnect rather than on every message.
	infoTalkMu   sync.Mutex
	infoTalkDone bool
}

var (
	_ bridgev2.NetworkAPI           = (*Client)(nil)
	_ bridgev2.NetworkAPIWithUserID = (*Client)(nil)
)

func NewClient(c *Connector, login *bridgev2.UserLogin, meta *LoginMeta) *Client {
	return &Client{
		conn:       c,
		login:      login,
		meta:       meta,
		auth:       meta.DeviceAuth(&c.cfg),
		rooms:      map[int64]*roomData{},
		users:      map[int64]loco.Member{},
		seenIn:     map[int64]int64{},
		seenChats:  map[int64]string{},
		links:      map[int64]int64{},
		bridged:    map[int64][]int64{},
		reactions:  map[int64]reactionState{},
		reactionAt: map[int64]time.Time{},
	}
}

// Connect re-mints non-QR token pairs (the refresh path we verified; renew_token.json does not work -
// docs/protocol-notes.md §4). NetworkAPI.Connect must not return an error: connection problems are
// reported through BridgeState, which is what the management room and the user's status room show.
func (c *Client) Connect(ctx context.Context) {
	if !c.claimConnect() {
		c.login.Log.Debug().Msg("Connect called while this client is already connecting or connected; ignoring")
		return
	}
	defer c.endConnect()

	c.login.BridgeState.Send(status.BridgeState{StateEvent: status.StateConnecting})

	// A QR-issued pair is already a complete session credential. Do not call
	// login.json merely to open the first LOCO session: QR login deliberately
	// has no account id or password. Passcode and imported logins retain the
	// existing renewal behavior below.
	if !c.meta.QR {
		// Kakao renews a registered device with the account *password*. A login
		// that has none (one imported from a token file, on a bridge that does
		// not put it in the config) cannot renew itself, and the gateway's answer
		// is an unhelpful status 30 - say what is actually missing.
		if c.meta.Password == "" && c.conn.cfg.Password == "" {
			c.mu.Lock()
			c.loggedIn = false
			c.lastErr = "no account password stored for this login"
			c.mu.Unlock()
			c.login.BridgeState.Send(status.BridgeState{
				StateEvent: status.StateBadCredentials,
				Message: "This login has no stored account password, so Kakao cannot renew it. " +
					"Run login again (the password can be given in chat), or set network.password.",
			})
			return
		}

		if err := c.renewCredential(ctx); err != nil {
			var se *kakao.StatusError
			c.mu.Lock()
			c.loggedIn = false
			c.lastErr = err.Error()
			c.mu.Unlock()
			ev := status.StateUnknownError
			msg := fmt.Sprintf("Kakao login failed: %s", err)
			if ok := asStatus(err, &se); ok && se.Status == -100 {
				// -100 for a device that was registered before means the identity is no longer usable:
				// only a new passcode approval fixes it, so ask the user rather than retry forever.
				ev = status.StateBadCredentials
				msg = "Kakao no longer accepts this device (it was deregistered, or its session ended " +
					"and it was never registered). Run login again to verify it on your phone."
			}
			c.login.BridgeState.Send(status.BridgeState{StateEvent: ev, Message: msg})
			return
		}
	}

	// Branding before the session: the icon only needs the homeserver, and bridgev2 takes it from the
	// network descriptor when it creates a space, which the first chat list below can trigger.
	c.ensureBranding(ctx)

	// The credential proves who this is; the LOCO session is what carries conversations. Without it
	// nothing flows, so a failure here is reported as a connection problem rather than a happy state
	// with fine print.
	chats, err := c.startSession(ctx)
	if err != nil {
		if c.meta.QR && c.meta.Password == "" && sessionTokenRefused(err) {
			c.login.BridgeState.Send(status.BridgeState{
				StateEvent: status.StateBadCredentials,
				Message:    "This QR credential is no longer accepted. Run login qr again to authorize a fresh credential.",
			})
			return
		}
		c.mu.Lock()
		c.loggedIn = false
		c.lastErr = err.Error()
		c.mu.Unlock()
		c.login.BridgeState.Send(status.BridgeState{
			StateEvent: status.StateTransientDisconnect,
			Message:    err.Error(),
		})
		return
	}
	c.login.BridgeState.Send(status.BridgeState{
		StateEvent: status.StateConnected,
		// Say what actually works. It is the only capability summary the user gets without reading
		// code, so it has to stay in step with what the connector implements: name each direction
		// separately, because Kakao→Matrix and Matrix→Kakao support differ per feature.
		Message: fmt.Sprintf("Signed in to KakaoTalk with %d chats in view. "+
			"Messages, media and read receipts bridge from KakaoTalk; text, photos, videos and files bridge "+
			"back to KakaoTalk. Not bridged yet: voice notes, edits or read receipts sent from Matrix.", chats),
	})
}

// claimConnect reports whether this client may start a connection: it refuses one while another
// Connect is running or a session is live. It is the guard for the places that start a connection
// outside the framework's own paths (a login flow, see PasscodeLogin.complete).
func (c *Client) claimConnect() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.connecting || c.sess != nil {
		return false
	}
	c.connecting = true
	return true
}

// endConnect releases the claim. A session that came up keeps the client blocked for further
// Connects on its own, so this only clears the in-progress flag; the session flag is cleared by
// stopSession.
func (c *Client) endConnect() {
	c.mu.Lock()
	c.connecting = false
	c.mu.Unlock()
}

func asStatus(err error, target **kakao.StatusError) bool {
	if se, ok := err.(*kakao.StatusError); ok {
		*target = se
		return true
	}
	return false
}

// renewCredential asks Kakao for a new token pair with the account password, which is how a registered
// device keeps itself alive (docs/protocol-notes.md §4). Connect does this once per session; the
// reconnect loop has to do it too. A session token that Kakao has stopped accepting is answered with
// LOGINLIST inner status -950, and no number of retries with that same token opens a session: on a live
// bridge that state repeated for thirteen hours because the reconnect path only ever retried.
var errQRLoginRequired = errors.New("kknet: QR login must be authorized again")

func (c *Client) renewCredential(ctx context.Context) error {
	if c.meta.QR && c.meta.Password == "" {
		return errQRLoginRequired
	}
	tok, err := c.auth.Login(ctx)
	if err != nil {
		return err
	}
	c.mu.Lock()
	c.meta.AccessToken = tok.AccessToken
	c.meta.RefreshToken = tok.RefreshToken
	c.meta.Recipe = tok.Recipe
	c.meta.UserID = tok.UserID
	c.meta.AccountID = tok.AccountID
	if tok.DisplayAccountID != "" {
		c.meta.DisplayAccount = tok.DisplayAccountID
	}
	c.meta.MintedAt = time.Now().Unix()
	c.loggedIn = true
	c.lastErr = ""
	c.mu.Unlock()

	// The credential is what the login flow stored; keep the store in step with it. Kakao hands back
	// the same pair for a registered device today, but this is the place that would notice a rotation.
	if err := c.login.Save(ctx); err != nil {
		c.login.Log.Warn().Err(err).Msg("Failed to store the renewed Kakao credential")
	}
	return nil
}

// credentialIsDead says whether Kakao refused the device itself rather than this session. Only a new
// passcode approval fixes that, so the bridge asks a human instead of retrying.
func credentialIsDead(err error) bool {
	var se *kakao.StatusError
	return asStatus(err, &se) && se.Status == -100
}

// sessionTokenRefused says whether Kakao rejected the token the session was opened with, as opposed to
// some other trouble. It is the one failure a renewal can answer, so it is worth naming.
func sessionTokenRefused(err error) bool {
	var inner *loco.InnerError
	return errors.As(err, &inner) && inner.Verb == "LOGINLIST" && inner.Status == -950
}

// Disconnect closes the session. Nothing to close yet: Connect does not hold a LOCO connection.
// Disconnect closes the LOCO session and drops everything that described it. The credential stays:
// a registered Kakao device survives this, and reconnecting re-mints the same token pair.
func (c *Client) Disconnect() {
	c.mu.Lock()
	c.stopped = true
	c.mu.Unlock()
	c.stopSession()
	c.mu.Lock()
	c.loggedIn = false
	c.rooms = map[int64]*roomData{}
	c.users = map[int64]loco.Member{}
	c.seenIn = map[int64]int64{}
	c.friends = nil
	c.friendsRead = false
	c.seenChats = map[int64]string{}
	c.links = map[int64]int64{}
	c.mu.Unlock()
}

// session returns the live LOCO session, if any.
func (c *Client) session() *loco.Session {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.sess
}

func (c *Client) IsLoggedIn() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.loggedIn
}

// LogoutRemote asks Kakao to end this device's session. The sub-device endpoints come from the phone
// client's own route table; they are the right verbs but have not been
// exercised from the bridge yet, so failures are logged, not fatal.
func (c *Client) LogoutRemote(ctx context.Context) {
	c.Disconnect()
	c.mu.Lock()
	c.loggedIn = false
	c.mu.Unlock()
	if c.meta.Agent != "android" {
		return
	}
	rc := c.rest()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		kakao.BaseURL+"android/sub_device/settings/logout.json", nil)
	if err != nil {
		return
	}
	rc.SetAuth(req)
	resp, err := rc.HTTP.Do(req)
	if err != nil {
		c.login.Log.Warn().Err(err).Msg("Kakao sub-device logout failed")
		return
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
}

func (c *Client) rest() *kakao.Client {
	return kakao.New(kakao.Auth{
		Token:     c.meta.AccessToken,
		DeviceID:  c.meta.DeviceUUID,
		Agent:     pick(c.meta.Agent, c.conn.cfg.Agent),
		Version:   pick(c.meta.AppVer, c.conn.cfg.AppVer),
		OSVersion: pick(c.meta.DeviceOS, c.conn.cfg.Device.OSVersion),
		Platform:  platformOf(pick(c.meta.Agent, c.conn.cfg.Agent)),
		Lang:      c.meta.Language,
	})
}

func platformOf(agent string) string {
	if agent == "android" {
		return "An"
	}
	return "Wd"
}

// ensureInfoTalkOnSubDevice performs the two calls measured from the Android client: read the
// account's sub-device visibility, and approve it only when it is still hidden. The mutex makes
// concurrent reconnects share one attempt; success is remembered for the life of this login.
func (c *Client) ensureInfoTalkOnSubDevice(ctx context.Context) {
	agent := pick(c.meta.Agent, c.conn.cfg.Agent)
	if agent != "android" || c.meta.UserID == 0 {
		return
	}
	c.infoTalkMu.Lock()
	defer c.infoTalkMu.Unlock()
	if c.infoTalkDone {
		return
	}
	rest := c.rest()
	visible, err := rest.SubDeviceVisible(ctx, c.meta.UserID)
	if err != nil {
		c.login.Log.Warn().Err(err).Int64("user_id", c.meta.UserID).
			Msg("Could not read Kakao Info Talk sub-device visibility")
		return
	}
	if visible {
		c.infoTalkDone = true
		c.login.Log.Info().Int64("user_id", c.meta.UserID).
			Msg("Kakao Info Talk is already enabled on PC/secondary devices")
		return
	}
	if err := rest.ShowInfoTalkOnSubDevice(ctx, c.meta.UserID); err != nil {
		c.login.Log.Warn().Err(err).Int64("user_id", c.meta.UserID).
			Msg("Could not enable Kakao Info Talk on PC/secondary devices")
		return
	}
	c.infoTalkDone = true
	c.login.Log.Info().Int64("user_id", c.meta.UserID).
		Msg("Enabled Kakao Info Talk on PC/secondary devices")
}

// GetUserID is the remote id of this login; Kakao identities are numeric user ids.
func (c *Client) GetUserID() networkid.UserID {
	c.mu.Lock()
	defer c.mu.Unlock()
	return networkid.UserID(fmt.Sprintf("%d", c.meta.UserID))
}

func (c *Client) IsThisUser(_ context.Context, userID networkid.UserID) bool {
	return userID == c.GetUserID()
}

// GetChatInfo/GetUserInfo return empty info for now: the room and contact data lives in LOCO
// LOGINLIST + the friends endpoints, and both arrive with the event pump (milestone 2). Empty (not
// nil) means "nothing to change", so rooms keep whatever they have.
// GetChatInfo answers bridgev2's request for a room's metadata. It goes to the live session: the
// CHATINFO/GETMEM pair is the only place the server gives a room's type, members and names.
func (c *Client) GetChatInfo(ctx context.Context, portal *bridgev2.Portal) (*bridgev2.ChatInfo, error) {
	chatID, err := chatIDOf(portal.PortalKey)
	if err != nil {
		return nil, err
	}
	return c.chatInfoFor(ctx, chatID)
}

// chatIDOf reads the Kakao chat id back out of a portal key.
func chatIDOf(key networkid.PortalKey) (int64, error) {
	id, err := strconv.ParseInt(string(key.ID), 10, 64)
	if err != nil {
		return 0, fmt.Errorf("kknet: portal key %q is not a Kakao chat id", key.ID)
	}
	return id, nil
}

// GetUserInfo fills in a ghost's name and avatar. Names come from room member lists (Kakao sends
// profiles per room); the friend list is tried for a person who is not in any bridged room, and last the
// bridge asks Kakao about the person in a room where they have spoken (lookupStranger). For the device
// this bridge registers, the friend list is not granted at all, so the room lookup is what actually names
// people there.
func (c *Client) GetUserInfo(ctx context.Context, ghost *bridgev2.Ghost) (*bridgev2.UserInfo, error) {
	uid, err := strconv.ParseInt(string(ghost.ID), 10, 64)
	if err != nil {
		return nil, fmt.Errorf("kknet: ghost id %q is not a Kakao user id", ghost.ID)
	}
	c.mu.Lock()
	m, ok := c.users[uid]
	c.mu.Unlock()
	if ok {
		return c.userInfoOf(ctx, m), nil
	}
	if uid == c.meta.UserID {
		prof, err := c.rest().SelfProfile()
		if err != nil {
			return nil, err
		}
		return c.userInfoOf(ctx, loco.Member{UserID: uid, Nickname: prof.Nickname,
			ProfileImageURL: prof.Avatar, StatusMessage: prof.StatusMessage}), nil
	}
	if mm, ok := c.friendOf(uid); ok {
		c.mu.Lock()
		c.users[uid] = mm
		c.mu.Unlock()
		return c.userInfoOf(ctx, mm), nil
	}
	if m := c.lookupStranger(ctx, uid); m != nil {
		return c.userInfoOf(ctx, *m), nil
	}
	c.login.Log.Debug().Int64("user_id", uid).
		Msg("No room member list, no friend list and no member lookup named this person")
	return nil, fmt.Errorf("kknet: Kakao has no profile for user %d", uid)
}

// friendOf looks one person up in the account's friend list, reading that list once per connection
// instead of once per person. A busy public room has more people than the member list Kakao sends, and a
// room's events are handled one after another, so asking the gateway each time is work the room pays for.
//
// The answer is remembered whether or not it worked. Measured: this device credential is answered
// {"status":-500} for friends/diff.json under both the android and the win32 agent, so for a bridge that
// registers a mobile sub-device the friend list is simply not granted, and saying so once is enough. It is
// forgotten when the connection is, like everything else that described it.
func (c *Client) friendOf(uid int64) (loco.Member, bool) {
	c.friendsMu.Lock()
	defer c.friendsMu.Unlock()
	if !c.friendsRead {
		if fs, err := c.rest().Friends(); err != nil {
			// A friend list this account cannot give is not a reason to stop: the person may still be
			// answerable as a member of a room.
			c.login.Log.Debug().Err(err).
				Msg("The friend list is not available to this device; naming people relies on rooms")
		} else {
			c.friends = make(map[int64]loco.Member, len(fs))
			for _, f := range fs {
				c.friends[f.UserID] = loco.Member{UserID: f.UserID, AccountID: f.AccountID,
					Nickname: f.Nickname, ProfileImageURL: f.Avatar,
					StatusMessage: f.StatusMessage, Suspended: f.Suspended, Memorial: f.Memorial}
			}
		}
		c.friendsRead = true
	}
	m, ok := c.friends[uid]
	return m, ok
}

// lookupStranger asks Kakao who a person is in a chat this account is in. A member of a large public
// Open Chat room is neither a friend nor in the member list the bridge carries - Kakao sends only part of
// a list that big (measured: 1000 of 1976) and the bridge refuses to pass a part off as a whole - so
// without this the ghost stays anonymous and the timeline shows a bare id. The chat asked about is one
// where that person's message appeared, because Kakao answers about a room: in an Open Chat room the
// answer is the open profile that room shows, not the person's main profile.
//
// It is tried last, after the room's own member list and after the friend list, so a real name wins over
// whatever a room chose to display. The answer is kept for the session; it is dropped with the rest of the
// connection's caches, which is also how a renamed person is picked up again.
//
// One person per request, on purpose: an id the room does not know is not skipped but makes the whole
// request fail. Measured in a public Open Chat room - one author id alone was answered, that same id
// paired with an id from another chat was refused outright, and the other id alone was refused too.
func (c *Client) lookupStranger(ctx context.Context, userID int64) *loco.Member {
	c.mu.Lock()
	chatID := c.seenIn[userID]
	sess := c.sess
	c.mu.Unlock()
	if chatID == 0 || sess == nil || ctx.Err() != nil {
		return nil
	}
	f, err := sess.Member(chatID, []int64{userID})
	if err != nil {
		c.login.Log.Debug().Int64("chat_id", chatID).Int64("user_id", userID).
			Err(err).Msg("Asking Kakao about a member the room's list did not carry failed")
		return nil
	}
	members, err := loco.ParseMemberResponse(f.Body)
	if err != nil {
		c.login.Log.Debug().Int64("chat_id", chatID).Int64("user_id", userID).
			Err(err).Msg("Kakao answered a member lookup in a shape the bridge does not know")
		return nil
	}
	for _, m := range members {
		if m.UserID != userID {
			continue
		}
		c.login.Log.Debug().Int64("chat_id", chatID).Int64("user_id", userID).
			Str("name", preview(m.Nickname, 40)).Bool("has_avatar", m.ProfileImageURL != "").
			Msg("Named a member the room's member list did not carry")
		c.mu.Lock()
		c.users[userID] = m
		c.mu.Unlock()
		return &m
	}
	return nil
}

// GetCapabilities says what may be sent into a Kakao chat. It is static because Kakao does not vary
// this per chat. The mime list is the set the shipped clients use for a photo message; naming it lets
// bridgev2 reject an unsupported type with a reason the user can read, instead of the event reaching the
// bridge and dying there. No size limit is claimed: a 7.7 MB photo uploaded through the gateway in a
// probe, and the real ceiling has not been measured, so the bridge does not invent one. A caption is
// only partially supported: Kakao's composer has no caption for a photo and the server ignores
// extra.cmt, so the bridge sends it as a separate message (see sendCaptionAfter).
//
// Videos are claimed per container, because that is what the gateway's answer is keyed on: it hands out a
// ticket for mp4/webm/mkv/mov and then transcodes the file itself (the chat log serves a renamed
// `talkv_high.mp4`), so only mp4 is claimed as fully supported. A plain file is claimed for any mime type
// but at partial support, because the gateway keeps its own allow-list of extensions - it answers
// EXTENSION_NOT_ALLOWED for e.g. .apk - and the bridge passes that refusal through unchanged.
// Audio is not claimed: Kakao voice notes are their own format and have not been measured.
//
// The four formatting marks are what a Kakao bubble really has room for, and both directions of them are
// implemented: kakaoTextOf reads them out of a formatted Matrix message and sends them the way the client
// does, styledHTML renders the ones Kakao sends back. What is not claimed - underline, code, quotes, lists,
// link markup - is sent as its words, which is what Kakao's own client does with text it cannot mark up.
func (c *Client) GetCapabilities(_ context.Context, _ *bridgev2.Portal) *event.RoomFeatures {
	images := map[string]event.CapabilitySupportLevel{
		"image/jpeg": event.CapLevelFullySupported,
		"image/png":  event.CapLevelFullySupported,
		"image/gif":  event.CapLevelFullySupported,
		"image/webp": event.CapLevelFullySupported,
	}
	return &event.RoomFeatures{
		// Text replies are implemented with the measured type-26 WRITE. Media and formatted replies
		// still need their own Android measurements, so the room-level claim is deliberately partial.
		Reply: event.CapLevelPartialSupport,
		Formatting: event.FormattingFeatureMap{
			event.FmtBold:          event.CapLevelFullySupported,
			event.FmtItalic:        event.CapLevelFullySupported,
			event.FmtStrikethrough: event.CapLevelFullySupported,
			event.FmtSpoiler:       event.CapLevelFullySupported,
		},
		File: event.FileFeatureMap{
			event.MsgImage: &event.FileFeatures{
				MimeTypes: images,
				Caption:   event.CapLevelPartialSupport,
			},
			event.CapMsgSticker: &event.FileFeatures{
				MimeTypes: images,
				Caption:   event.CapLevelDropped,
			},
			event.MsgVideo: &event.FileFeatures{
				MimeTypes: map[string]event.CapabilitySupportLevel{
					"video/mp4":        event.CapLevelFullySupported,
					"video/webm":       event.CapLevelPartialSupport,
					"video/x-matroska": event.CapLevelPartialSupport,
					"video/quicktime":  event.CapLevelPartialSupport,
				},
				Caption: event.CapLevelPartialSupport,
			},
			event.MsgFile: &event.FileFeatures{
				MimeTypes: map[string]event.CapabilitySupportLevel{"*/*": event.CapLevelPartialSupport},
				Caption:   event.CapLevelPartialSupport,
			},
		},
	}
}

// HandleMatrixMessage is milestone 2: it needs the LOCO write path (KSEND/SENDMESSAGE with the auth
// handshake) plus our DNA media upload for attachments. Explicit rather than silently dropped.
// HandleMatrixMessage sends a Matrix message into a Kakao chat with LOCO WRITE. The server assigns the
// logId in its answer, so the bridge hands Matrix the real remote id rather than a placeholder; the
// echo of this message (if the server pushes one back) is then recognised as the same message.
func (c *Client) HandleMatrixMessage(ctx context.Context, msg *bridgev2.MatrixMessage) (*bridgev2.MatrixMessageResponse, error) {
	chatID, err := chatIDOf(msg.Portal.PortalKey)
	if err != nil {
		return nil, err
	}
	// mautrix's RelatesTo parser reads the nested m.in_reply_to object. Some Matrix clients send
	// the standard rel_type/event_id form instead, so resolve that form from the raw content here.
	if msg.ReplyTo == nil && msg.Event != nil {
		if replyID := standardReplyEventID(msg.Event.Content.Raw); replyID != "" {
			target, dbErr := msg.Portal.Bridge.DB.Message.GetPartByMXID(ctx, replyID)
			if dbErr != nil {
				return nil, fmt.Errorf("kknet: cannot resolve reply target %q: %w", replyID, dbErr)
			}
			if target == nil {
				return nil, fmt.Errorf("kknet: reply target %q was not found", replyID)
			}
			msg.ReplyTo = target
		}
	}
	hasReply := msg.ReplyTo != nil && msg.ReplyTo.ID != ""
	if hasReply && msg.Content.MsgType != event.MsgText && msg.Content.MsgType != event.MsgNotice {
		return nil, fmt.Errorf("kknet: only text replies are measured; this is %s", msg.Content.MsgType)
	}
	// A photo takes the upload path instead of a WRITE, and file/video/audio are named rather than
	// guessed at, so the user is told what the bridge can do instead of seeing a dropped event. A
	// Matrix sticker is sent as a photo: Kakao's own stickers come in as image attachments, so this is
	// the shape its clients expect.
	switch msg.Content.MsgType {
	case event.MsgImage, event.CapMsgSticker:
		return c.sendMatrixPhoto(ctx, msg, chatID)
	case event.MsgVideo:
		return c.sendMatrixVideo(ctx, msg, chatID)
	case event.MsgFile:
		return c.sendMatrixFile(ctx, msg, chatID)
	case event.MsgAudio:
		return nil, mediaRefusal(msg.Content.MsgType)
	}
	text, styles, err := kakaoTextOf(msg.Content)
	if err != nil {
		return nil, err
	}
	var replyTarget *loco.ChatLog
	if hasReply {
		logID, parseErr := strconv.ParseInt(string(msg.ReplyTo.ID), 10, 64)
		if parseErr != nil || logID <= 0 {
			return nil, fmt.Errorf("kknet: reply target %q is not a Kakao log id", msg.ReplyTo.ID)
		}
		target, readErr := c.chatLogByID(ctx, chatID, logID)
		if readErr != nil {
			return nil, fmt.Errorf("kknet: cannot resolve reply target %d: %w", logID, readErr)
		}
		replyTarget = &target
		if styles.Any() {
			return nil, fmt.Errorf("kknet: formatted replies need a measured combined extra field")
		}
	}
	sess := c.session()
	if sess == nil {
		return nil, fmt.Errorf("kknet: not connected to KakaoTalk right now; try again in a moment")
	}
	var f loco.Frame
	if replyTarget != nil {
		f, err = sess.WriteReply(chatID, text, *replyTarget, loco.ClientMsgID())
	} else {
		f, err = sess.WriteRaw(chatID, text, loco.WriteExtra(styles), loco.ClientMsgID())
	}
	if err != nil {
		return nil, fmt.Errorf("kknet: sending to Kakao: %w", err)
	}
	wr, err := loco.ParseWriteResponse(f.Body)
	if err != nil {
		return nil, err
	}
	c.login.Log.Info().Int64("chat_id", chatID).Int64("log_id", wr.LogID).
		Msg("Message sent to Kakao")
	c.rememberBridged(chatID, wr.LogID)
	return &bridgev2.MatrixMessageResponse{
		DB: &database.Message{
			ID:        networkid.MessageID(strconv.FormatInt(wr.LogID, 10)),
			Timestamp: time.Unix(wr.SendTime, 0),
		},
		StreamOrder: wr.LogID,
	}, nil
}

// kakaoTextOf decides what can actually be sent. Kakao's WRITE carries the text on its own and, when the
// message is formatted, the styles beside it in a separate field: matrixStyle reads them out of the HTML a
// Matrix client sends, and WriteExtra spells them the way the client does. A message with no HTML keeps its
// body, because that is all the sender had. Anything that needs a media pipeline is refused in words the
// user can act on rather than silently degraded.
func kakaoTextOf(content *event.MessageEventContent) (string, *loco.RichText, error) {
	switch content.MsgType {
	case event.MsgText, event.MsgNotice:
		if text, styles, ok := matrixStyle(content); ok {
			return text, styles, nil
		}
		if content.Body == "" {
			return "", nil, fmt.Errorf("kknet: empty message")
		}
		return content.Body, nil, nil
	case event.MsgEmote:
		return "* " + content.Body, nil, nil
	default:
		return "", nil, fmt.Errorf("kknet: only text and photos can be sent to KakaoTalk so far "+
			"(this one is %s)", content.MsgType)
	}
}
