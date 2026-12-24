// SPDX-License-Identifier: AGPL-3.0-or-later

package kknet

// The LOCO side of the bridge: a live session, the chat list it reports, and the messages.
//
// What the server tells us, and what we do with it (all measured on the bridge's own registered
// mobile device; see docs/protocol-notes.md §5 and §4):
//
//	LOGINLIST      on login: chats with recent traffic (chatId, type, lastLogId, preview), plus the
//	             push cursor lastTokenId. It is a delta, not a room list - a chat nobody touched is
//	             not named here.
//	CHATINFO       per chat: type, member counts, last message, display members with nicknames and
//	             profile image URLs. This is what a Matrix room is created from.
//	GETMEM         per chat: full member list with profiles. Ghost display names come from here.
//	MCHATLOGS      history for DirectChat/MemoChat (returns everything after the given logId, with
//	             eof). For a PlusChat room it serves nothing from logId 0, and one message when asked
//	             from just below that room's newest id - which worked for two of one account's
//	             fourteen plus rooms. CHATINFO carries a last message for only some rooms too, and
//             answers -401 for a room this account is not in.
//	MSG/WRITE/...  pushes: the same chatLog documents, live.
//	SYNCMODMSG     a message was edited: the push carries the whole new log, with the same logId and a
//	             revision that counted the edits (loco.ParseModifiedChatLog).
//
// So a room appears in Matrix when the bridge sees it in LOGINLIST, or when a chat resync/message
// event arrives for it. Nothing here pretends to know chats the server has not named; that gap is
// documented in docs/bridgev2-notes.md rather than papered over.

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	stdliblog "log"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/rs/zerolog"

	"maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/bridgev2/database"
	"maunium.net/go/mautrix/bridgev2/networkid"
	"maunium.net/go/mautrix/bridgev2/simplevent"
	"maunium.net/go/mautrix/bridgev2/status"
	"maunium.net/go/mautrix/event"

	"github.com/libhwang50/kakaobridge/kakao"
	"github.com/libhwang50/kakaobridge/loco"
)

// locoWriter adapts the LOCO package's stdlib logger to the bridge's zerolog logger, so connection
// details from the remote side land in the same log as everything else.
type locoWriter struct{ log zerolog.Logger }

func (w *locoWriter) Write(p []byte) (int, error) {
	msg := strings.TrimSpace(string(p))
	if msg != "" {
		w.log.Debug().Str("component", "kakao-loco").Msg(msg)
	}
	return len(p), nil
}

// roomData is what the room verbs said about one chat, cached so that GetChatInfo and the ghost
// lookups do not re-ask the server for every event.
type roomData struct {
	summary *loco.ChatSummary
	members []loco.Member
	seenAt  time.Time
}

// startSession opens a LOCO session with the credential this login holds, then brings the chat list
// into Matrix. It returns the number of chats the server named.
func (c *Client) startSession(ctx context.Context) (int, error) {
	a := c.meta.LocoAuth(&c.conn.cfg)
	lg := c.login.Log
	sess, err := loco.Dial(loco.Config{Auth: a}, stdliblog.New(&locoWriter{log: lg}, "", 0))
	if err != nil {
		return 0, fmt.Errorf("kknet: opening a LOCO session: %w", err)
	}
	c.mu.Lock()
	c.sess = sess
	c.stopped = false
	c.mu.Unlock()

	state, err := loco.ParseLoginlistResponse(sess.LastLoginlist)
	if err != nil {
		return 0, fmt.Errorf("kknet: reading the chat list from LOGINLIST: %w", err)
	}
	c.mu.Lock()
	for _, r := range state.Rooms {
		c.seenChats[r.ChatID] = chatTypeOf(r.Type)
	}
	c.mu.Unlock()

	if len(state.Deleted) > 0 {
		// Kakao names the chats that are gone since the cursor this session resumed from, and
		// ingestChatList below turns that into a ChatDelete for the framework. The names are logged first
		// because this array is not the whole story: a Team Chat the account deleted was absent from the
		// chat list and absent from here, and only asking CHATINFO about it showed it was gone for this
		// account (inner -401).
		lg.Info().Interface("chat_ids", state.Deleted).
			Msg("Kakao says these chats are no longer in this account's list")
	}

	lg.Info().Int("chats", len(state.Rooms)).Int64("push_cursor", state.LastTokenID).
		Msg("LOCO session online with a chat list")

	pumpCtx, cancel := context.WithCancel(c.conn.bridge.BackgroundCtx)
	c.mu.Lock()
	c.pumpStop = cancel
	c.mu.Unlock()
	go c.pump(pumpCtx, sess)
	go c.ensureInfoTalkOnSubDevice(pumpCtx)

	c.ingestChatList(ctx, state)
	// A QR-created login reaches this point without the password-based
	// renewal that used to mark the client logged in. A live LOCO session is
	// sufficient for every login method, so record that state here as well.
	c.mu.Lock()
	c.loggedIn = true
	c.lastErr = ""
	c.mu.Unlock()
	return len(state.Rooms), nil
}

func (c *Client) stopSession() {
	c.mu.Lock()
	sess, stop := c.sess, c.pumpStop
	c.sess, c.pumpStop = nil, nil
	c.mu.Unlock()
	if stop != nil {
		stop()
	}
	if sess != nil {
		_ = sess.Close()
	}
}

// portalKeyFor picks the Matrix portal for a chat. Kakao's 1:1 rooms (a friend, a plus friend, the
// self-memo chat) are per-account, so they carry this login as the receiver; anything with more
// members is a shared room and does not.
func (c *Client) portalKeyFor(chatID int64, chatType string) networkid.PortalKey {
	key := networkid.PortalKey{ID: networkid.PortalID(strconv.FormatInt(chatID, 10))}
	if isDirect(chatType) {
		key.Receiver = c.login.ID
	}
	return key
}

// isDirect reports whether a Kakao chat type is a 1:1 conversation. DirectChat is a friend chat,
// PlusChat is a plus-friend chat (the server itself reports activeMembersCount 2 for it), and
// MemoChat is the account's own note-to-self chat.
func isDirect(chatType string) bool {
	switch chatType {
	case "DirectChat", "PlusChat", "MemoChat":
		return true
	default:
		return false
	}
}

func chatTypeOf(t string) string { return strings.TrimSpace(t) }

// chatTypeFor answers whether a chat is 1:1 or shared, asking Kakao when the chat list has not named it
// yet. A push can arrive for a chat created after the last LOGINLIST - a new friend chat, a group someone
// just made - and the type decides the portal key: a 1:1 room belongs to this login (it carries the login
// as receiver), a group does not. Assuming "group" for an unknown chat is what once left a second,
// receiver-less Matrix room for a friend chat that was bridged correctly a moment later, so the type is
// looked up and remembered rather than guessed.
//
// An empty answer means the lookup failed (no session, or the chat is gone). The caller still gets the
// message - dropping a message is worse than a room that may need to be merged - but it is logged.
func (c *Client) chatTypeFor(ctx context.Context, chatID int64) string {
	c.mu.Lock()
	known := c.seenChats[chatID]
	c.mu.Unlock()
	if known != "" {
		return known
	}
	rd, err := c.room(ctx, chatID)
	if err != nil {
		c.login.Log.Warn().Err(err).Int64("chat_id", chatID).
			Msg("Kakao referenced a chat the bridge could not identify; its room may be keyed wrong")
		return ""
	}
	typ := chatTypeOf(rd.summary.Type)
	c.mu.Lock()
	c.seenChats[chatID] = typ
	c.mu.Unlock()
	return typ
}

// ingestChatList turns the chats LOGINLIST named into Matrix rooms.
func (c *Client) ingestChatList(ctx context.Context, state *loco.RoomState) {
	log := c.login.Log
	created, msgs := 0, 0
	listed := make(map[int64]bool, len(state.Rooms))
	for _, r := range state.Rooms {
		listed[r.ChatID] = true
		if err := c.queueChatResync(ctx, r.ChatID, r.Type); err != nil {
			log.Warn().Err(err).Int64("chat_id", r.ChatID).Str("chat_type", r.Type).
				Msg("Failed to create or update the room for a Kakao chat")
			continue
		}
		created++
		// History: the history verb for plus chats is empty, so seed those with the one message
		// CHATINFO carries. For a friend chat MCHATLOGS gives everything the server has.
		n, err := c.backfillChat(ctx, r.ChatID, r.Type)
		if err != nil {
			log.Warn().Err(err).Int64("chat_id", r.ChatID).
				Msg("Failed to load the messages Kakao offers for a chat")
		}
		msgs += n
	}
	for _, gone := range state.Deleted {
		c.queueChatDelete(ctx, gone)
	}
	// The list is a delta, so a chat can be absent for a boring reason (nobody spoke) or because this
	// account is no longer in it. The second kind is what markChatsTheAccountLeft looks for; one CHATINFO
	// round trip per room the list did not name is the cost of asking rather than guessing.
	asked, left := c.markChatsTheAccountLeft(ctx, listed)
	log.Info().Int("rooms", created).Int("messages", msgs).
		Int("asked", asked).Int("left", left).
		Msg("Chat list bridged: rooms created/updated and messages loaded")
}

// queueChatResync asks bridgev2 to create or update one room. GetChatInfoFunc defers the CHATINFO /
// GETMEM calls to the framework, which only asks when it actually needs the info.
func (c *Client) queueChatResync(ctx context.Context, chatID int64, chatType string) error {
	key := c.portalKeyFor(chatID, chatType)
	res := c.login.Bridge.QueueRemoteEvent(c.login, &simplevent.ChatResync{
		EventMeta: simplevent.EventMeta{
			Type:         bridgev2.RemoteEventChatResync,
			PortalKey:    key,
			CreatePortal: true,
			StreamOrder:  0,
			LogContext: func(cc zerolog.Context) zerolog.Context {
				return cc.Int64("chat_id", chatID)
			},
		},
		GetChatInfoFunc: func(ctx context.Context, portal *bridgev2.Portal) (*bridgev2.ChatInfo, error) {
			return c.chatInfoFor(ctx, chatID)
		},
	})
	return res.Error
}

func (c *Client) queueChatDelete(ctx context.Context, chatID int64) {
	key, ok := c.knownPortalKey(ctx, chatID)
	if !ok {
		// There is no room to take away. Queueing it anyway makes the framework create a portal row for a
		// chat it never bridged, which then sits in the database as a room that never had one - and gets
		// reported again at the next login, because Kakao keeps naming the chat.
		c.login.Log.Debug().Int64("chat_id", chatID).
			Msg("Kakao says a chat the bridge never made a room for is gone")
		return
	}
	c.forgetChat(chatID)
	c.queueChatDeleteForKey(ctx, key)
}

// knownPortalKey returns the portal key this bridge really holds for a Kakao chat, if it holds one. The
// receiver matters: a one-to-one chat's portal is keyed to the login that bridged it, so this asks the
// database rather than rebuilding the key from what the chat's class happens to have been.
func (c *Client) knownPortalKey(ctx context.Context, chatID int64) (networkid.PortalKey, bool) {
	id := networkid.PortalID(strconv.FormatInt(chatID, 10))
	key, err := c.login.Bridge.DB.Portal.FindReceiver(ctx, id, c.login.ID)
	if err != nil {
		c.login.Log.Debug().Err(err).Int64("chat_id", chatID).Msg("Looking up a bridged chat failed")
		return networkid.PortalKey{}, false
	}
	if key.ID == "" {
		return networkid.PortalKey{}, false
	}
	return key, true
}

// forgetChat drops what this session remembers about a chat and returns the portal key it was bridged
// under. It is not permanent: a message that arrives for that chat later makes the room again, which is
// what a person who rejoins expects.
func (c *Client) forgetChat(chatID int64) networkid.PortalKey {
	c.mu.Lock()
	chatType := c.seenChats[chatID]
	delete(c.seenChats, chatID)
	delete(c.rooms, chatID)
	c.mu.Unlock()
	return c.portalKeyFor(chatID, chatType)
}

// queueChatDeleteForKey tells the framework a chat is gone. The key comes from wherever the caller knows
// it, because a one-to-one chat's portal is keyed to the login that bridged it and guessing the chat's
// class would look up a portal that does not exist.
func (c *Client) queueChatDeleteForKey(ctx context.Context, key networkid.PortalKey) {
	c.login.Bridge.QueueRemoteEvent(c.login, &simplevent.ChatDelete{
		EventMeta: simplevent.EventMeta{
			Type:      bridgev2.RemoteEventChatDelete,
			PortalKey: key,
		},
		// Every Kakao signal for a chat being gone is about this account: delChatIds arrives on this
		// device's delta, and -401 is "not in it for you". So the framework should drop this account and
		// keep the room if another bridged account is still in it, rather than take the room away from
		// someone who is. With a single account the effect is the same as a delete.
		OnlyForMe: true,
	})
}

// chatIsGoneForUs reports whether a CHATINFO answer was Kakao saying this account is not in that chat:
// inner status -401, read as a whole chat that was deleted and as a chat the account left. Anything else
// - a socket that went away, a status we have not measured - is not a no.
func chatIsGoneForUs(err error) bool {
	var inner *loco.InnerError
	return errors.As(err, &inner) && inner.Verb == "CHATINFO" && inner.Status == -401
}

// chatsNoLongerListed picks the rooms to ask Kakao about: this login has a portal for them, and the list
// it just received did not name them. A list that named nothing is not treated as a complete answer - one
// empty snapshot would otherwise put every room in the account at risk.
func chatsNoLongerListed(portalIDs []int64, listed map[int64]bool) []int64 {
	if len(listed) == 0 {
		return nil
	}
	out := make([]int64, 0, len(portalIDs))
	for _, id := range portalIDs {
		if !listed[id] {
			out = append(out, id)
		}
	}
	return out
}

// markChatsTheAccountLeft asks CHATINFO about the rooms this login bridges that the chat list did not
// name, and reports the ones Kakao refuses with -401 (docs/protocol-notes.md §6). Absence from the list
// is only the reason to ask; the refusal is the evidence. The framework then drops this account from the
// room, or removes the room when no other bridged account is in it.
func (c *Client) markChatsTheAccountLeft(ctx context.Context, listed map[int64]bool) (asked, left int) {
	lg := c.login.Log
	if c.session() == nil {
		return 0, 0
	}
	rows, err := c.login.Bridge.DB.UserPortal.GetAllForLogin(ctx, c.login.UserLogin)
	if err != nil {
		lg.Err(err).Msg("Asking which rooms this login bridges failed")
		return 0, 0
	}
	ids := make([]int64, 0, len(rows))
	keys := make(map[int64]networkid.PortalKey, len(rows))
	for _, row := range rows {
		id, err := strconv.ParseInt(string(row.Portal.ID), 10, 64)
		if err != nil {
			continue // a portal this bridge did not name after a Kakao chat
		}
		ids = append(ids, id)
		keys[id] = row.Portal
	}
	for _, id := range chatsNoLongerListed(ids, listed) {
		asked++
		cf, err := c.session().ChatInfo(id)
		if err == nil {
			_, err = loco.ParseChatInfoResponse(cf.Body)
		}
		if chatIsGoneForUs(err) {
			left++
			lg.Info().Int64("chat_id", id).Msg("Kakao says this account is no longer in that chat")
			c.forgetChat(id)
			c.queueChatDeleteForKey(ctx, keys[id])
		} else if err != nil {
			lg.Debug().Err(err).Int64("chat_id", id).
				Msg("Kakao did not answer whether this account is still in that chat")
		}
	}
	return asked, left
}

// chatInfoFor builds the room metadata bridgev2 needs: room type, members (with ghost profiles), and
// no name for a 1:1 room - Matrix names those after the other member's ghost, whose name we fill in
// from GETMEM. The one chat with no other member is the account's own memo chat, so that one is named
// here instead (see memoChatMeta).
func (c *Client) chatInfoFor(ctx context.Context, chatID int64) (*bridgev2.ChatInfo, error) {
	rd, err := c.room(ctx, chatID)
	if err != nil {
		return nil, err
	}
	info := &bridgev2.ChatInfo{}
	chatType := rd.summary.Type
	if isDirect(chatType) {
		roomType := database.RoomTypeDM
		info.Type = &roomType
	} else {
		// A group chat: name and picture come from the chat's own metas (docs/protocol-notes.md §7a).
		name, avatarURL := groupMeta(rd.summary, rd.members, c.meta.UserID)
		if name != "" {
			info.Name = &name
		}
		if avatarURL != "" {
			info.Avatar = c.avatarForURL(ctx, avatarRoom, chatID, avatarURL)
		}
		// A Team Chat's intro is not on the LOCO socket at all, so a room that says it has a host is
		// asked about separately (see kakao.TeamChat).
		if _, isTeam := rd.summary.TeamHost(); isTeam {
			team, err := c.rest().TeamChat(ctx, chatID)
			if err != nil {
				if !errors.Is(err, kakao.ErrNotTeamChat) {
					c.login.Log.Warn().Err(err).Int64("chat_id", chatID).
						Msg("Kakao's team service did not describe this room")
				}
			} else {
				applyTeamInfo(info, team)
			}
		}
	}
	// An Open Chat room is described by its Open Link, never by the chat: CHATINFO for one names a link
	// and a member count, and the name, intro and picture live on that link (see loco.OpenLink).
	if chatType == "OM" && rd.summary.LinkID != 0 {
		if link, err := c.openLink(ctx, rd.summary.LinkID, chatID); err != nil {
			c.login.Log.Warn().Err(err).Int64("chat_id", chatID).Int64("link_id", rd.summary.LinkID).
				Msg("Kakao did not describe this open chat room")
		} else {
			applyOpenLink(info, link)
			if info.Avatar != nil {
				info.Avatar = c.avatarForURL(ctx, avatarRoom, chatID, link.ImageURL)
			}
		}
	}
	if chatType == "OM" {
		// A public Open Chat room has a member count, not a member list. Asked about a room whose own count
		// says 1,976, GETMEM answers with exactly 1,000 entries and does not include the account asking at
		// all. Passing that off as the whole list made the homeserver remove members that are still in the
		// chat - including us, which is how a bridged room vanishes from the client. Kakao shows these rooms
		// a number, so the bridge names only the account (it knows it is in this chat) and lets a ghost
		// appear when a member speaks.
		info.Members = selfMemberList(c.meta.UserID, c.senderOf)
		return info, nil
	}
	members := bridgev2.ChatMemberMap{}
	for _, m := range rd.members {
		if m.UserID == 0 {
			continue
		}
		members.Set(bridgev2.ChatMember{
			EventSender: c.senderOf(m.UserID),
			Membership:  event.MembershipJoin,
			UserInfo:    c.userInfoOf(ctx, m),
		})
	}
	if len(members) > 0 {
		// IsFull tells the homeserver it may remove anyone missing. That is only safe when the list covers
		// the count the chat itself reports (see memberListIsFull).
		info.Members = &bridgev2.ChatMemberList{
			IsFull:    memberListIsFull(len(members), rd.summary.ActiveMember),
			MemberMap: members,
		}
	}
	if chatType == "MemoChat" {
		name, avatarURL := memoChatMeta(rd.members, c.meta.UserID)
		if name != "" {
			info.Name = &name
		}
		if avatarURL != "" {
			info.Avatar = c.avatarForURL(ctx, avatarRoom, chatID, avatarURL)
		}
	}
	return info, nil
}

// applyTeamInfo fills in what only the team service knows about a Team Chat: the intro the client
// calls "About team", which Matrix shows as the room topic, and a name for the case where the chat
// itself carried no title meta. The chatMeta title wins when both exist, because that is the name the
// chat list and every other client show.
func applyTeamInfo(info *bridgev2.ChatInfo, team *kakao.TeamChat) {
	if team == nil {
		return
	}
	if info.Name == nil && team.Name != "" {
		name := team.Name
		info.Name = &name
	}
	if team.Description != "" {
		topic := team.Description
		info.Topic = &topic
	}
}

// groupMeta names a group room and gives it a picture.
//
// Kakao keeps a group's name (chatMeta type 3) and, for a Team Chat, its picture (type 4) on the chat
// itself, so those are the client's own answers and are used as-is. A group created without a name has
// no type-3 meta: the phone then titles it from the members, so the bridge composes a name the same way
// rather than leaving the room blank. That composed string is the bridge's label, not a Kakao string -
// the client's own wording is local to it and locale-dependent.
func groupMeta(summary *loco.ChatSummary, members []loco.Member, selfUserID int64) (name, avatarURL string) {
	name = summary.Title()
	if name == "" {
		name = otherMemberNames(members, selfUserID)
	}
	full, thumb := summary.RoomImage()
	return name, firstNonEmpty(full, thumb)
}

// otherMemberNames lists the members besides the bridge's own account, in the order the server gave.
// Kakao's own title for an unnamed group is the member list; past a few names it shortens it, and the
// exact cut is a client detail, so this keeps every name and marks the rest with a count.
func otherMemberNames(members []loco.Member, selfUserID int64) string {
	var names []string
	for _, m := range members {
		if m.UserID == selfUserID || m.UserID == 0 || m.Nickname == "" {
			continue
		}
		names = append(names, m.Nickname)
	}
	if len(names) == 0 {
		return ""
	}
	if len(names) > 3 {
		rest := len(names) - 3
		return strings.Join(names[:3], ", ") + fmt.Sprintf(" (+%d)", rest)
	}
	return strings.Join(names, ", ")
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

// memoChatMeta says what a MemoChat room is called and what it looks like: the account's own nickname
// and profile picture, which GETMEM carries for the chat's single member.
//
// A MemoChat is the account's note to itself. bridgev2 titles a direct room after its other member and
// this one has none, so left alone the Matrix room has no name at all; KakaoTalk titles it with the
// account nickname. Naming it here is not overriding something the user owns: Kakao does not let you
// rename your own memo chat, its title follows the account nickname, so re-applying it on each resync
// is the same answer the phone shows.
func memoChatMeta(members []loco.Member, selfUserID int64) (name, avatarURL string) {
	for _, m := range members {
		if m.UserID != selfUserID {
			continue
		}
		return m.Nickname, m.FullProfileImageURL
	}
	// Kakao listed the chat differently than expected; the only member is still the best answer.
	for _, m := range members {
		if m.Nickname != "" || m.FullProfileImageURL != "" {
			return m.Nickname, m.FullProfileImageURL
		}
	}
	return "", ""
}

// senderOf marks our own remote user id as "from me", which is what lets double puppeting (and
// correct display of the bridge user's own messages) work later.
func (c *Client) senderOf(userID int64) bridgev2.EventSender {
	sid := networkid.UserID(strconv.FormatInt(userID, 10))
	if userID == c.meta.UserID {
		return bridgev2.EventSender{IsFromMe: true, SenderLogin: c.login.ID, Sender: sid}
	}
	return bridgev2.EventSender{Sender: sid}
}

// room returns (and caches) what CHATINFO and GETMEM say about a chat. Both are asked together
// because neither is useful alone: CHATINFO has the type and last message, GETMEM the members.
func (c *Client) room(ctx context.Context, chatID int64) (*roomData, error) {
	c.mu.Lock()
	rd, ok := c.rooms[chatID]
	sess := c.sess
	c.mu.Unlock()
	if ok && rd.summary != nil && time.Since(rd.seenAt) < 10*time.Minute {
		return rd, nil
	}
	if sess == nil {
		return nil, fmt.Errorf("kknet: no LOCO session for chat %d", chatID)
	}
	cf, err := sess.ChatInfo(chatID)
	if err != nil {
		return nil, fmt.Errorf("kknet: CHATINFO(%d): %w", chatID, err)
	}
	summary, err := loco.ParseChatInfoResponse(cf.Body)
	if err != nil {
		return nil, err
	}
	mf, err := sess.GetMem(chatID)
	if err != nil {
		return nil, fmt.Errorf("kknet: GETMEM(%d): %w", chatID, err)
	}
	members, err := loco.ParseGetMemResponse(mf.Body)
	if err != nil {
		return nil, err
	}
	if len(members) == 0 && len(summary.DisplayMembers) > 0 {
		// Some chats (plus friends) answer GETMEM with no usable entries; displayMembers carries the
		// same names, so the room still gets a member list.
		members = summary.DisplayMembers
	}
	rd = &roomData{summary: summary, members: members, seenAt: time.Now()}
	c.mu.Lock()
	c.rooms[chatID] = rd
	for _, m := range members {
		c.users[m.UserID] = m
	}
	c.mu.Unlock()
	return rd, nil
}

// backfillChat loads what Kakao offers as history for one chat and queues it oldest-first.
//
// There is no paging loop beyond "keep going while the server keeps answering and eof is false":
// MCHATLOGS returns everything after the logId given, and eof is authoritative. prevId is a chain
// link, not proof that older messages are still stored, so it is not used as a cursor.
func (c *Client) backfillChat(ctx context.Context, chatID int64, chatType string) (int, error) {
	sess := c.session()
	if sess == nil {
		return 0, fmt.Errorf("kknet: no LOCO session")
	}
	const maxPages = 20
	var (
		since int64
		count int
	)
	for page := 0; page < maxPages; page++ {
		f, err := sess.MChatLogs([]int64{chatID}, []int64{since})
		if err != nil {
			return count, fmt.Errorf("kknet: MCHATLOGS(%d): %w", chatID, err)
		}
		logs, eof, err := loco.ParseChatLogs(f.Body)
		if err != nil {
			return count, err
		}
		if len(logs) == 0 {
			break
		}
		for _, cl := range logs {
			if err := c.queueChatLog(ctx, cl); err != nil {
				c.login.Log.Warn().Err(err).Int64("chat_id", chatID).Int64("log_id", cl.LogID).
					Msg("Failed to bridge a Kakao message")
			} else {
				count++
			}
		}
		// Reactions belong to messages, and this is the one point where a page of them is known, so one
		// range covers the whole page. It is deliberately after the messages are queued: a reaction has
		// to arrive at Matrix after the event it reacts to.
		c.lookForReactions(ctx, c.login.Log, kakao.RxMetaPage{
			ChatID:   chatID,
			MinLogID: logs[0].LogID,
			MaxLogID: logs[len(logs)-1].LogID,
			// The gateway needs a limit and will not answer without one; the page itself is the
			// sensible bound here.
			Limit: len(logs),
		})
		last := logs[len(logs)-1].LogID
		if eof || last <= since {
			break
		}
		since = last
	}
	// Plus chats: no history is served. CHATINFO carries a last message for some rooms, and that one
	// message is the only thing the server offers, so seeding it beats leaving the room empty.
	if count == 0 && strings.EqualFold(chatType, "PlusChat") {
		if rd, err := c.room(ctx, chatID); err == nil && rd.summary.LastChatLog != nil {
			if err := c.queueChatLog(ctx, *rd.summary.LastChatLog); err == nil {
				count++
			}
		}
	}
	return count, nil
}

// pump consumes server-initiated frames until the session dies, then takes over reconnecting. The
// session dies on its own often enough (a network change, an idle keepalive miss, or Kakao's own
// churn) that reconnecting has to be part of holding the connection, not something the operator
// triggers.
func (c *Client) pump(ctx context.Context, sess *loco.Session) {
	log := c.login.Log
	defer func() {
		if c.sessionStoppedOrReplaced(sess) {
			return
		}
		go c.reconnect(ctx)
	}()
	for {
		select {
		case <-ctx.Done():
			return
		case f, ok := <-sess.Events:
			if !ok {
				log.Info().Msg("LOCO push stream closed")
				return
			}
			c.handlePush(ctx, log, f)
		}
	}
}

// sessionStoppedOrReplaced is the guard that keeps a deliberate Disconnect, or a session that was
// already replaced by a newer one, from starting a reconnect.
func (c *Client) sessionStoppedOrReplaced(sess *loco.Session) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.stopped || (c.sess != nil && c.sess != sess)
}

// reconnect rebuilds the LOCO session with backoff. Kakao has no "resume" for a dropped session:
// a new CHECKIN assigns a chat host and LOGINLIST starts from the last cursor we have, which is why
// the resume cursor is kept in the credential rather than in the session.
//
// A session that is refused with "LOGINLIST inner status -950" is not a dropped link: that is what Kakao
// answers when the session token it was given is no longer accepted (docs/protocol-notes.md §4), and the
// only thing that helps is a new pair from login.json. So a refusal renews the credential and tries once
// more with it; if even the new token is refused, or Kakao refuses the device itself, the bridge says so
// and stops, because what is needed is a person running login again. Before this, that state retried
// every couple of minutes for thirteen hours on a live bridge without ever asking for a new token.
func (c *Client) reconnect(ctx context.Context) {
	log := c.login.Log
	delay := 5 * time.Second
	renewed := false
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
		c.mu.Lock()
		stopped := c.stopped
		c.mu.Unlock()
		if stopped || ctx.Err() != nil {
			return
		}
		log.Info().Dur("retry_in", delay).Msg("Reopening the Kakao message connection")
		c.login.BridgeState.Send(status.BridgeState{
			StateEvent: status.StateTransientDisconnect,
			Message:    fmt.Sprintf("Reconnecting to KakaoTalk (retry in %s).", delay),
		})
		if _, err := c.startSession(ctx); err != nil {
			log.Warn().Err(err).Msg("Reopening the Kakao connection failed")
			if sessionTokenRefused(err) {
				if renewed {
					log.Warn().Msg("Kakao refuses this device's session token even after a renewal")
					c.login.BridgeState.Send(status.BridgeState{
						StateEvent: status.StateBadCredentials,
						Message: "Kakao would not accept this device's session token, and asking for a new one " +
							"did not help. Run login again to verify the device on your phone.",
					})
					return
				}
				if rerr := c.renewCredential(ctx); rerr != nil {
					renewed = true
					if errors.Is(rerr, errQRLoginRequired) {
						c.login.BridgeState.Send(status.BridgeState{
							StateEvent: status.StateBadCredentials,
							Message:    "This QR login has no stored account password. Run login qr again to authorize a fresh credential.",
						})
						return
					}
					if credentialIsDead(rerr) {
						c.login.BridgeState.Send(status.BridgeState{
							StateEvent: status.StateBadCredentials,
							Message: "Kakao no longer accepts this device (it was deregistered, or its session " +
								"ended and it was never registered). Run login again to verify it on your phone.",
						})
						return
					}
					log.Warn().Err(rerr).Msg("Kakao would not renew this credential")
				} else {
					renewed = true
					log.Info().Msg("Renewed the Kakao credential; the next attempt uses a new token")
				}
			}
			delay = min(delay*2, 2*time.Minute)
			continue
		}
		c.login.BridgeState.Send(status.BridgeState{
			StateEvent: status.StateConnected,
			Message:    "Reconnected to KakaoTalk.",
		})
		return
	}
}

// memberListIsFull says whether a member list can be claimed to be the whole list. GETMEM is capped: for
// a room whose own count says 1,976 it answered with 1,000 entries. A truncated list claimed as complete
// makes the homeserver remove members who are still in the chat, so a list that does not reach the count
// the chat reports is partial - and a count of zero means we do not know, which is also not a claim.
func memberListIsFull(got, reportedTotal int) bool {
	return reportedTotal > 0 && got >= reportedTotal
}

// selfMemberList is the member list for a room whose full membership Kakao does not give: the account
// itself, which the bridge knows is in the chat. Nothing is claimed about anyone else.
func selfMemberList(selfID int64, senderOf func(int64) bridgev2.EventSender) *bridgev2.ChatMemberList {
	list := bridgev2.ChatMemberMap{}
	list.Set(bridgev2.ChatMember{
		EventSender: senderOf(selfID),
		Membership:  event.MembershipJoin,
	})
	return &bridgev2.ChatMemberList{MemberMap: list}
}

// openLink reads the Open Link a chat points at, and remembers which chat points at it so that a later
// SYNCLINKUP push can find the room.
func (c *Client) openLink(ctx context.Context, linkID, chatID int64) (*loco.OpenLink, error) {
	c.mu.Lock()
	sess := c.sess
	if c.links == nil {
		c.links = map[int64]int64{}
	}
	c.links[linkID] = chatID
	c.mu.Unlock()
	if sess == nil {
		return nil, fmt.Errorf("kknet: no Kakao session to read link %d from", linkID)
	}
	f, err := sess.SyncLink()
	if err != nil {
		return nil, fmt.Errorf("kknet: asking Kakao for its links: %w", err)
	}
	return loco.ParseSyncLinkResponse(f.Body, linkID)
}

// applyOpenLink puts what a link says about itself into the room: its name, its intro (Matrix keeps a
// room's description as the topic) and its picture.
func applyOpenLink(info *bridgev2.ChatInfo, link *loco.OpenLink) {
	if link == nil {
		return
	}
	if link.Name != "" {
		name := link.Name
		info.Name = &name
	}
	if link.Description != "" {
		desc := link.Description
		info.Topic = &desc
	}
	if link.ImageURL != "" {
		url := link.ImageURL
		info.Avatar = &bridgev2.Avatar{
			ID: networkid.AvatarID(url),
			Get: func(ctx context.Context) ([]byte, error) {
				return fetchURL(ctx, url)
			},
		}
	}
}

func (c *Client) handlePush(ctx context.Context, log zerolog.Logger, f loco.Frame) {
	switch f.Cmd {
	case "MSG", "WRITE", "WRITEMEDIA", "SYNCMSG":
		logs, _, err := loco.ParseChatLogs(f.Body)
		if err != nil {
			log.Debug().Err(err).Str("cmd", f.Cmd).Msg("Could not parse a pushed chat log")
			return
		}
		for _, cl := range logs {
			if err := c.queueChatLog(ctx, cl); err != nil {
				log.Warn().Err(err).Int64("chat_id", cl.ChatID).Int64("log_id", cl.LogID).
					Msg("Failed to bridge a pushed Kakao message")
				continue
			}
			// A room that is busy is a room whose reactions may be changing. Kakao does not push those,
			// so activity in the room is the only sign the bridge has; the interval inside keeps this to
			// one look per room per while, and the look runs on its own so the room's queue does not wait
			// on a gateway call.
			c.lookForReactionsSoon(cl.ChatID)
		}
	case "DECUNREAD":
		c.handleReadMarker(ctx, log, f)
	case "NEWMEM", "DELMEM":
		// A member arrived or left. Measured: membership changes are pushed under their own verbs rather
		// than as MSG, so they never reach the message path on their own.
		c.handleMembershipPush(ctx, log, f)
	case "SYNCLINKUP":
		// The name, intro or picture of an Open Chat room changed. The push carries the whole link.
		c.handleLinkUpdate(ctx, log, f)
	case "SYNCMODMSG":
		// Someone edited a message. The push carries the whole edited log, so nothing has to be read again.
		c.handleEditedMessage(ctx, log, f)
	case "KICKOUT":
		// Another connection used this device id - typically one of our own probe tools sharing a
		// credential. The pump ends and reconnects; the other side is not a Kakao user we can do
		// anything about.
		log.Warn().Msg("Kakao closed this session: another connection took the same device id")
	case "LEFT":
		// A chat has just gone out of this account's list: the live form of the delChatIds a login gets.
		c.handleChatLeft(ctx, log, f)
	default:
		log.Debug().Str("cmd", f.Cmd).Int("body_len", len(f.Body)).
			Str("body_hex", hex.EncodeToString(f.Body)).
			Msg("Ignoring a LOCO push")
	}
}

// handleChatLeft acts on a LEFT push. The push says only that the chat is no longer in this account's
// list - deleting a Team Chat sends one at once, and a group chat the account left sends one when it
// stops being there - so the bridge reports it as it reports delChatIds and lets the framework decide what
// the room does. A chat that comes back is bridged again by its next message.
func (c *Client) handleChatLeft(ctx context.Context, log zerolog.Logger, f loco.Frame) {
	left, err := loco.ParseLeftPush(f.Body)
	if err != nil {
		log.Debug().Err(err).Msg("Could not parse a Kakao chat-left push")
		return
	}
	log.Info().Int64("chat_id", left.ChatID).Int64("token_id", left.LastTokenID).
		Msg("Kakao has taken this chat out of the account's list")
	c.queueChatDelete(ctx, left.ChatID)
}

// handleLinkUpdate routes a changed Open Link to the room it describes. Only rooms whose CHATINFO has
// been read are known; a room the bridge has never opened has no link id to match, and it reads the
// profile when it is first resolved.
func (c *Client) handleLinkUpdate(ctx context.Context, log zerolog.Logger, f loco.Frame) {
	link, err := loco.ParseLinkUpdate(f.Body)
	if err != nil {
		log.Debug().Err(err).Str("cmd", f.Cmd).Msg("Could not parse Kakao's link update")
		return
	}
	c.mu.Lock()
	chatID, known := c.links[link.LinkID]
	c.mu.Unlock()
	if !known {
		log.Debug().Int64("link_id", link.LinkID).Msg("A Kakao link changed; none of our rooms uses it")
		return
	}
	log.Info().Int64("chat_id", chatID).Int64("link_id", link.LinkID).
		Msg("Kakao re-described a room; reading it again")
	c.mu.Lock()
	delete(c.rooms, chatID) // the re-read must answer from the link as it is now
	c.mu.Unlock()
	if err := c.queueChatResync(ctx, chatID, c.chatTypeFor(ctx, chatID)); err != nil {
		log.Warn().Err(err).Int64("chat_id", chatID).Msg("Could not refresh a room after a link update")
	}
}

// reportSessionClosed is only interesting if it happens on its own: Connect owns the session, and a
// closed push stream with Connect still alive means the connection went away.
func (c *Client) reportSessionClosed() {
	c.mu.Lock()
	dead := c.sess == nil
	c.mu.Unlock()
	if dead {
		return
	}
	c.login.BridgeState.Send(status.BridgeState{
		StateEvent: status.StateTransientDisconnect,
		Message:    "The Kakao message connection closed. The bridge will reopen it on the next reconnect.",
	})
}

// feedIsNews says whether a room notice describes something happening now rather than something being
// replayed from history.
func feedIsNews(sentAt int64, now time.Time) bool {
	return now.Unix()-sentAt <= 300
}

// roomEvent acts on a type-0 chat log: an event about the room rather than something someone typed.
//
// Kakao's feed text is a sentence in the reader's language, and the server sends no separate membership
// event to convert, so there is nothing to translate here. What did change is the room's state, and the
// bridge can follow that: re-reading the chat gives the current members, and bridgev2 turns the
// difference into joins and leaves because the list is marked full (ChatMemberList.IsFull). A renamed
// room or a new room picture follows the same path, which is why this does not care which feedType it
// was. The feed itself is logged with its type - an unidentified one should be recognisable later - and
// never bridged as a message.
func (c *Client) roomEvent(ctx context.Context, cl loco.ChatLog) {
	feed, ok := loco.FeedMetaOf(cl)
	if ok && !feedIsNews(cl.SendAt, time.Now()) {
		// History being replayed, not a change happening now. The chat-list import already reads the
		// room, so a round trip per year-old notice is just load.
		log := c.login.Log.Debug().Int64("chat_id", cl.ChatID).Int64("log_id", cl.LogID).
			Int("feed_type", feed.FeedType)
		log.Msg("A Kakao room notice from the past; the room is read by the import anyway")
		return
	}
	log := c.login.Log.Debug().Int64("chat_id", cl.ChatID).Int64("log_id", cl.LogID)
	if feed != nil {
		log = log.Int("feed_type", feed.FeedType)
		if feed.Inviter != nil {
			log = log.Int64("inviter_id", feed.Inviter.UserID)
		}
		if named := feed.Named(); len(named) > 0 {
			ids := make([]int64, 0, len(named))
			for _, u := range named {
				ids = append(ids, u.UserID)
			}
			log = log.Any("member_ids", ids)
		}
	}
	if !ok {
		log.Str("text", preview(cl.Text, 120)).
			Msg("Kakao sent a room event the bridge could not read")
		return
	}
	switch feed.FeedType {
	case 14:
		// A message was deleted. Nothing about the room changed, so there is no reason to read it again,
		// and the message itself arrives in the same history with its delete bit set - that is the path
		// which redacts it (see queueChatLog).
		log.Msg("Kakao says a message was deleted; the message itself carries that")
		return
	case 25:
		// A message was edited. This notice only announces it; the new text arrives with the SYNCMODMSG
		// push, or in the history this notice comes from.
		log.Msg("Kakao says a message was edited; the new text comes by itself")
		return
	}
	// A zerolog Event is written once: this path decides what to say and then says it, because emitting a
	// second time on the same Event panics the process (that is how a room notice took the bridge down).
	msg := "Kakao reports a change to a room; refreshing it instead of bridging the notice"
	refresh := true
	if c.chatTypeFor(ctx, cl.ChatID) == "OM" {
		// An Open Chat room's members come and go constantly, and the bridge carries no member list for
		// those rooms (docs/protocol-notes.md §7b): each notice would cost a read of a room holding two
		// thousand members to change nothing.
		msg = "A Kakao room notice for an open chat room; its members are not bridged"
		refresh = false
	}
	log.Msg(msg)
	if !refresh {
		return
	}
	c.mu.Lock()
	delete(c.rooms, cl.ChatID) // the re-read must not answer from the state this event just changed
	c.mu.Unlock()
	if err := c.queueChatResync(ctx, cl.ChatID, c.chatTypeFor(ctx, cl.ChatID)); err != nil {
		c.login.Log.Warn().Err(err).Int64("chat_id", cl.ChatID).
			Msg("Could not refresh a room after Kakao reported a change to it")
	}
}

// queueChatLog converts one Kakao message into one Matrix message. Kakao's logId is the message id:
// it is assigned by the server, stable, and increasing, so re-delivery is recognised rather than
// duplicated.
func (c *Client) queueChatLog(ctx context.Context, cl loco.ChatLog) error {
	if cl.ChatID == 0 || cl.LogID == 0 {
		return nil
	}
	if cl.Deleted {
		// Kakao kept this log and marked it deleted (see loco.MsgDeletedBit): redact the Matrix message
		// rather than leaving one that Kakao no longer shows. A listening session sees no push for a delete
		// (measured), so reading the history again is how the bridge learns about one.
		return c.queueChatRedaction(ctx, cl.ChatID, cl.LogID, cl.AuthorID)
	}
	if cl.Type == loco.MsgFeed {
		// An event about the room, not something typed in it: follow the change instead of inventing a
		// sentence for it.
		c.roomEvent(ctx, cl)
		return nil
	}
	c.mu.Lock()
	chatType := c.seenChats[cl.ChatID]
	c.mu.Unlock()
	if chatType == "" {
		chatType = c.chatTypeFor(ctx, cl.ChatID)
	}
	// Where a message came from is where that person's profile should be asked for, because Kakao answers
	// a member lookup about a room.
	c.noteSeen(cl.ChatID, cl.AuthorID)

	// Any type that is not text, not media and not a known channel card is recorded rather than silently
	// turned into a placeholder: that is how the type table gets completed instead of guessed.
	if cl.Type != loco.MsgText && cl.Type != loco.MsgReply &&
		!loco.IsMediaMessageType(cl.Type) && !loco.IsChannelMessageType(cl.Type) {
		c.login.Log.Debug().Int64("chat_id", cl.ChatID).Int64("log_id", cl.LogID).
			Int64("kakao_type", int64(cl.Type)).Str("kakao_type_name", loco.MessageTypeName(cl.Type)).
			Str("text", preview(cl.Text, 80)).Str("attachment", preview(fmt.Sprintf("%v", cl.Attachment), 400)).
			Msg("Kakao sent a message type the bridge does not know")
	}

	// simplevent.Message with a ConvertMessageFunc, rather than a pre-converted message: conversion
	// needs the Matrix room and an intent (media is uploaded through the intent), and those only exist
	// when the framework is handling the event.
	res := c.login.Bridge.QueueRemoteEvent(c.login, &simplevent.Message[loco.ChatLog]{
		EventMeta: simplevent.EventMeta{
			Type:      bridgev2.RemoteEventMessage,
			PortalKey: c.portalKeyFor(cl.ChatID, chatType),
			Sender:    c.senderOf(cl.AuthorID),
			// Kakao's sendAt is in seconds.
			Timestamp:    time.Unix(cl.SendAt, 0),
			StreamOrder:  cl.LogID,
			CreatePortal: true,
			LogContext: func(cc zerolog.Context) zerolog.Context {
				return cc.Int64("chat_id", cl.ChatID).Int64("log_id", cl.LogID)
			},
		},
		ID:   networkid.MessageID(strconv.FormatInt(cl.LogID, 10)),
		Data: cl,
		ConvertMessageFunc: func(ctx context.Context, portal *bridgev2.Portal, intent bridgev2.MatrixAPI, data loco.ChatLog) (*bridgev2.ConvertedMessage, error) {
			return c.convertChatLog(ctx, portal, intent, data)
		},
	})
	if res.Error == nil {
		c.rememberBridged(cl.ChatID, cl.LogID)
	}
	return res.Error
}

// noteSeen records a chat where a person's message appeared, so a later profile lookup can ask about them
// in that room. A profile is answered per room on purpose: an Open Chat room shows an open profile, and a
// group chat shows the real one.
func (c *Client) noteSeen(chatID, userID int64) {
	if userID == 0 || userID == c.meta.UserID {
		return
	}
	c.mu.Lock()
	if c.seenIn == nil {
		c.seenIn = map[int64]int64{}
	}
	c.seenIn[userID] = chatID
	c.mu.Unlock()
}

// handleEditedMessage bridges Kakao's edit push. The push carries the whole edited log, so nothing has to
// be read again: the edited message has the same logId the bridge already used as its Matrix message id,
// and bridgev2 turns the new text into an edit of that message. An edit of something this bridge never
// bridged is left alone - there is nothing to edit, and sending the text now would put an old message in
// the timeline out of order.
func (c *Client) handleEditedMessage(ctx context.Context, log zerolog.Logger, f loco.Frame) {
	edited, _, err := loco.ParseModifiedChatLog(f.Body)
	if err != nil {
		log.Debug().Err(err).Str("cmd", f.Cmd).Msg("Could not parse Kakao's edit")
		return
	}
	if edited.ChatID == 0 || edited.LogID == 0 {
		return
	}
	id := networkid.MessageID(strconv.FormatInt(edited.LogID, 10))
	res := c.login.Bridge.QueueRemoteEvent(c.login, &simplevent.Message[loco.ChatLog]{
		EventMeta: simplevent.EventMeta{
			Type:        bridgev2.RemoteEventEdit,
			PortalKey:   c.portalKeyFor(edited.ChatID, c.chatTypeFor(ctx, edited.ChatID)),
			Sender:      c.senderOf(edited.AuthorID),
			Timestamp:   time.Unix(edited.SendAt, 0),
			StreamOrder: edited.LogID,
			LogContext: func(cc zerolog.Context) zerolog.Context {
				return cc.Int64("chat_id", edited.ChatID).Int64("log_id", edited.LogID).
					Int("revision", int(edited.Revision))
			},
		},
		ID:            id,
		TargetMessage: id,
		Data:          edited,
		ConvertEditFunc: func(ctx context.Context, portal *bridgev2.Portal, intent bridgev2.MatrixAPI,
			existing []*database.Message, data loco.ChatLog) (*bridgev2.ConvertedEdit, error) {
			if len(existing) == 0 {
				return nil, bridgev2.ErrIgnoringRemoteEvent
			}
			return &bridgev2.ConvertedEdit{ModifiedParts: []*bridgev2.ConvertedEditPart{{
				Part:    existing[0],
				Type:    event.EventMessage,
				Content: convertedContentOf(data),
			}}}, nil
		},
	})
	if res.Error != nil {
		log.Debug().Err(res.Error).Int64("chat_id", edited.ChatID).Int64("log_id", edited.LogID).
			Msg("Could not bridge a Kakao edit")
	}
}

// queueChatRedaction takes a Matrix message out because Kakao deleted its Kakao one. Kakao does not say
// who deleted it - the log keeps its original authorId and the room notice names no person - so the
// redaction is sent as the person who wrote the message, which is what deleting your own message is.
func (c *Client) queueChatRedaction(ctx context.Context, chatID, logID, authorID int64) error {
	c.mu.Lock()
	chatType := c.seenChats[chatID]
	c.mu.Unlock()
	if chatType == "" {
		chatType = c.chatTypeFor(ctx, chatID)
	}
	res := c.login.Bridge.QueueRemoteEvent(c.login, &simplevent.MessageRemove{
		EventMeta: simplevent.EventMeta{
			Type:      bridgev2.RemoteEventMessageRemove,
			PortalKey: c.portalKeyFor(chatID, chatType),
			Sender:    c.senderOf(authorID),
			LogContext: func(cc zerolog.Context) zerolog.Context {
				return cc.Int64("chat_id", chatID).Int64("log_id", logID)
			},
		},
		TargetMessage: networkid.MessageID(strconv.FormatInt(logID, 10)),
		// Kakao leaves nothing in the room where the message was - only the chat-list preview says it was
		// deleted - so the bridge should not leave a note in Matrix either.
		HidePlaceholder: true,
	})
	if res.Error == nil {
		// A redacted message cannot carry a read receipt, and bridgev2 has dropped its own row for it, so
		// stop offering it as a receipt target.
		c.forgetBridged(chatID, logID)
	}
	return res.Error
}

// maxTrackedLogIDs bounds what the read-marker index keeps per chat. Read markers only ever name a
// recent message in practice; the bound keeps a chat with years of history from growing the process.
const maxTrackedLogIDs = 20000

// rememberBridged records that a Kakao message is now in Matrix. Log ids increase, so the common case
// is an append; anything out of order is inserted in place, and the oldest entries are dropped past the
// bound.
func (c *Client) rememberBridged(chatID, logID int64) {
	if chatID == 0 || logID == 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	list := c.bridged[chatID]
	if len(list) == 0 || list[len(list)-1] < logID {
		list = append(list, logID)
		if len(list) > maxTrackedLogIDs {
			// Keep the newest. Read markers name recent messages in practice; a marker older than the
			// window is ignored rather than guessed at, and the bridge re-bridges history on restart.
			trimmed := make([]int64, len(list)-maxTrackedLogIDs)
			copy(trimmed, list[len(list)-maxTrackedLogIDs:])
			list = trimmed
		}
		c.bridged[chatID] = list
		return
	}
	if i := sort.Search(len(list), func(i int) bool { return list[i] >= logID }); i >= len(list) || list[i] != logID {
		fresh := make([]int64, 0, len(list)+1)
		fresh = append(fresh, list[:i]...)
		fresh = append(fresh, logID)
		c.bridged[chatID] = append(fresh, list[i:]...)
	}
}

// forgetBridged drops a message from the read-marker index, which is what a redaction asks for: a message
// that is gone cannot be read up to.
func (c *Client) forgetBridged(chatID, logID int64) {
	c.mu.Lock()
	defer c.mu.Unlock()
	list := c.bridged[chatID]
	i := sort.Search(len(list), func(i int) bool { return list[i] >= logID })
	if i < len(list) && list[i] == logID {
		c.bridged[chatID] = append(list[:i], list[i+1:]...)
	}
}

// readReceiptTarget picks which message a Kakao read marker belongs on: the exact message if the bridge
// put it in Matrix, otherwise the newest bridged message before it. It gives up only when the marker is
// older than anything bridged, where guessing would claim the member had read messages they had not.
func readReceiptTarget(bridged []int64, watermark int64) (int64, bool) {
	i := sort.Search(len(bridged), func(i int) bool { return bridged[i] >= watermark })
	if i < len(bridged) && bridged[i] == watermark {
		return watermark, true
	}
	if i == 0 {
		return 0, false
	}
	return bridged[i-1], true
}

// handleReadMarker turns Kakao's read marker into a Matrix read receipt. Kakao says "this member has
// read up to this log id"; the log id is the same identifier the bridge already uses as the Matrix-side
// message id, so the receipt lands on the message the member actually stopped at, and the framework
// writes it as that member's ghost (or as the bridge user, for a marker about our own account).
// handleMembershipPush reacts to a NEWMEM/DELMEM push: a member arrived or left. Kakao's own wording of
// that is a sentence for the client, and the reliable thing to act on is the room's state: re-reading it
// gives the current members, and because the list is marked full, bridgev2 turns the difference into
// Matrix joins and leaves.
func (c *Client) handleMembershipPush(ctx context.Context, log zerolog.Logger, f loco.Frame) {
	// Both verbs measured so far carry an ordinary chat log of the room-event kind, naming the member and
	// saying what happened in the feedType field. Sending it down the same path as any other type-0
	// message means one place decides what a room notice does: re-read the room.
	if logs, _, err := loco.ParseChatLogs(f.Body); err == nil {
		for _, cl := range logs {
			if err := c.queueChatLog(ctx, cl); err != nil {
				log.Warn().Err(err).Int64("chat_id", cl.ChatID).Int64("log_id", cl.LogID).
					Msg("Failed to follow a Kakao membership change")
			}
		}
		return
	}
	chatID, ok := loco.ChatIDOfPush(f.Body)
	if !ok {
		log.Debug().Str("cmd", f.Cmd).Str("body_hex", hex.EncodeToString(f.Body)).
			Msg("A Kakao membership push named no chat; the next chat list read will see the change")
		return
	}
	if c.chatTypeFor(ctx, chatID) == "OM" {
		log.Debug().Int64("chat_id", chatID).Msg("An open chat room's members changed; that list is not bridged")
		return
	}
	log.Info().Int64("chat_id", chatID).Msg("Kakao reports a membership change; refreshing the room")
	c.mu.Lock()
	delete(c.rooms, chatID)
	c.mu.Unlock()
	if err := c.queueChatResync(ctx, chatID, c.chatTypeFor(ctx, chatID)); err != nil {
		log.Warn().Err(err).Int64("chat_id", chatID).
			Msg("Could not refresh a room after a membership change")
	}
}

func (c *Client) handleReadMarker(ctx context.Context, log zerolog.Logger, f loco.Frame) {
	du, err := loco.ParseDecUnread(f.Body)
	if err != nil {
		log.Debug().Err(err).Str("cmd", f.Cmd).Msg("Could not parse a Kakao read marker")
		return
	}
	c.mu.Lock()
	chatType := c.seenChats[du.ChatID]
	bridged := append([]int64(nil), c.bridged[du.ChatID]...)
	c.mu.Unlock()
	if chatType == "" {
		chatType = c.chatTypeFor(ctx, du.ChatID)
	}

	target, ok := readReceiptTarget(bridged, du.Watermark)
	if !ok {
		log.Debug().Int64("chat_id", du.ChatID).Int64("user_id", du.UserID).Int64("watermark", du.Watermark).
			Msg("Ignoring a Kakao read marker: no bridged message at or before it")
		return
	}
	res := c.login.Bridge.QueueRemoteEvent(c.login, &simplevent.Receipt{
		EventMeta: simplevent.EventMeta{
			Type:        bridgev2.RemoteEventReadReceipt,
			PortalKey:   c.portalKeyFor(du.ChatID, chatType),
			Sender:      c.senderOf(du.UserID),
			StreamOrder: du.Watermark,
			LogContext: func(cc zerolog.Context) zerolog.Context {
				return cc.Int64("chat_id", du.ChatID).Int64("user_id", du.UserID).Int64("watermark", du.Watermark)
			},
		},
		LastTarget:          networkid.MessageID(strconv.FormatInt(target, 10)),
		ReadUpToStreamOrder: target,
	})
	if res.Error != nil {
		log.Warn().Err(res.Error).Int64("chat_id", du.ChatID).Int64("target_log_id", target).
			Msg("Bridging a Kakao read marker failed")
	}
}

// convertedContentOf builds plain-text content for a Kakao message. It is what remains when there is
// no media to carry: text maps straight across, and any other type becomes a notice that says what the
// message was instead of pretending to be text. Media itself is handled in media.go.
func convertedContentOf(cl loco.ChatLog) *event.MessageEventContent {
	if content, ok := richContentOf(cl); ok {
		return content
	}
	if loco.IsChannelMessageType(cl.Type) {
		content, _ := channelContentOf(cl) // this path has no place for the card's own extra
		return content
	}
	content := &event.MessageEventContent{MsgType: event.MsgText, Body: cl.Text}
	if cl.Type == loco.MsgText || cl.Type == loco.MsgReply {
		// Kakao keeps a styled message's text plain and puts the styles beside it as ranges; Matrix wants
		// one HTML body, so the two are combined here. A message without styles stays plain text.
		if rt, ok := loco.RichTextOf(cl); ok {
			if html := styledHTML(cl.Text, rt); html != "" {
				content.Format = "org.matrix.custom.html"
				content.FormattedBody = html
			}
			// The body is the fallback for a client that ignores HTML. A spoiler is the one style whose
			// words that fallback would give away, so it is marked there too (spoilerBody).
			if body := spoilerBody(cl.Text, rt); body != "" {
				content.Body = body
			}
		}
		return content
	}
	content.MsgType = event.MsgNotice
	label := fmt.Sprintf("(%s message, not bridged)", mediaNameOf(cl.Type))
	if content.Body == "" {
		content.Body = label
	} else {
		content.Body = content.Body + "\n" + label
	}
	return content
}

// mediaNameOf names a Kakao media type in the notice we send when we cannot carry it. The names live in
// the protocol package so the log, the notice and cmd/kkdump all say the same thing.
// preview shortens a string for a log line without splitting a UTF-8 sequence.
func preview(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + "…"
}

func mediaNameOf(t int32) string {
	return loco.MessageTypeName(t)
}

// userInfoOf turns a Kakao profile into ghost metadata. The avatar is fetched by the bridge (the
// profile URLs are on Kakao's CDN, and Matrix wants the bytes uploaded to the homeserver).
func userInfoOf(m loco.Member) *bridgev2.UserInfo {
	if m.UserID == 0 {
		return nil
	}
	info := &bridgev2.UserInfo{}
	if m.Nickname != "" {
		name := m.Nickname
		info.Name = &name
	}
	if m.ProfileImageURL != "" {
		url := m.ProfileImageURL
		info.Avatar = &bridgev2.Avatar{
			ID: networkid.AvatarID(url),
			Get: func(ctx context.Context) ([]byte, error) {
				return fetchURL(ctx, url)
			},
		}
	}
	return info
}

var avatarHTTP = &http.Client{Timeout: 20 * time.Second}

func fetchURL(ctx context.Context, url string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	res, err := avatarHTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("kknet: fetching %s: status %d", url, res.StatusCode)
	}
	return io.ReadAll(io.LimitReader(res.Body, 8<<20))
}
