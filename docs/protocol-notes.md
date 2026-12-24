# Protocol notes

Everything this bridge assumes about KakaoTalk, written down as measurements rather than as folklore.
Kakao's protocols are undocumented and change without notice, so each note says how it was established
and which code depends on it. Where a note says "the phone" or "the PC client", that is a shipped
KakaoTalk client of the build named in `network.app_version`.

How the measurements were taken:

* the account REST API — mitmproxy with the system CA installed, driven from the PC client (a Wine
  prefix) and from a rooted Android device;
* the LOCO socket — in-process hooks on the Android client's TLS reads/writes, and raw frames from the
  bridge's own registered device via `cmd/locoprobe`;
* anything marked "verified with the bridge's own credential" was reproduced with tokens the bridge
  itself holds, which is the only way to be sure a request shape is accepted rather than merely seen.

## 1. Two networks, not one

A KakaoTalk account talks to two services:

| | account REST | LOCO |
|---|---|---|
| transport | HTTPS, JSON | TLS socket, length-prefixed BSON frames |
| used for | registration, token renewal, friends, the chat "drawer", media upload tickets | the chat session: sending, history, presence, pushes |
| auth | `authorization: <access_token>-<device_uuid>` | token + device id inside the login frame |
| implemented by | `kakao/rest.go`, `kakao/auth.go`, `kakao/media.go` | `loco/` |

The API hosts are not one host: the media gateway answers under
`https://talk-pilsner.kakao.com/messaging/…` (`pilsnerBase`), and LOCO handshakes give a host and port
per session rather than a fixed one. Hard-coding either is a mistake waiting to happen.

## 2. Registration: passcode and QR flows

`kakao/auth.go`, `kakao/qr.go`, `kknet/login.go`, `kknet/qr.go`.

The passcode flow asks `passcodeLogin/generate` for a code, the user types that code into KakaoTalk on
a device already signed in, and the new device polls `passcodeLogin/registerDevice` until it is
approved; `account/login.json` then mints the token pair. Two details that are easy to get wrong:

* the poll response also tells the client **how long to wait** — honour it;
* the fields that identify the *requesting* device differ from those of the *approving* device; sending
  the approving device's identity is what makes the flow succeed.

The Android QR flow is implemented by `kakao/qr.go` and driven by `kknet/qr.go`:

* `POST /<agent>/account/qrCodeLogin/generate` sends the complete `device` object. Its response has
  `url:"/talk/account/qrCodeLogin/info.json?id=…"` and `remainingSeconds`. The QR renderer receives
  that relative payload **unchanged**; do not prepend a host or decode and rebuild the id. A literal
  `+` in the base64 id is data, not a query-string space.
* `POST /<agent>/account/qrCodeLogin/login` sends only `device.uuid` and the challenge `id`.
  `status:-150` is the pending state. `status:-100` is the main-device passcode stage and carries a
  four-digit `passcode`; display it once, then keep polling. `status:0` returns `accessToken`,
  `refreshToken`, `tokenType`, `recipe`, and a nested `user` object with `userId`, `accountId`, and the
  account display fields. The bridge stores that pair through the same completion and account-dedup
  path as the passcode flow.
* `POST /<agent>/account/qrCodeLogin/cancel` abandons an unapproved challenge when login is cancelled
  or expires. Polling intervals and remaining windows come from the response rather than a fixed
  timeout.

QR login does **not** request an account id or password, including on the first login. Its issued
token pair is used directly for the initial LOCO session. The login is marked as QR-created; if a
later renewal is needed and no password was stored, the bridge asks the user to run `login qr` again
instead of calling `login.json` with an unrelated config placeholder. Re-login can reuse an older
stored password when one exists, but never prompts for one.

The passcode flow still requests the account id and password when required: it uses them for device
registration and for the registered device's `login.json` renewal.

## 3. Namespaces: `android` and `win32` are different clients

`network.agent`, `kknet/kknet.go`, `loco/auth.go`.

Kakao distinguishes client classes, and the differences are not cosmetic:

| | `android` (mobile sub-device) | `win32` (PC client) |
|---|---|---|
| account id form accepted | local, `010…` | international, `8210…` |
| login frame fields | one field set (plus a radio code, `mccmnc`) | a different set |
| lifetime of the device | **registered and durable** — it can renew itself | a session that dies when it ends |
| visible on the account's device list | yes | yes |

`network.account_form` overrides the id form only if a client changes its mind; by default the namespace
chooses it, because the wrong form is simply not accepted.

`mccmnc` (a mobile country/carrier code) is required by an android LOCO session. The default in
`Config.Fill` is the Korean code recorded from the phone used during development; set it to your own if
you are not on a Korean carrier. `X-VC` is a client build constant, not a per-installation secret —
`passcodeLogin/generate` answers `-500` without it — and both shipped values are accepted in both
namespaces.

## 4. Tokens, renewal, and the answers that mean "no"

`kknet/client.go`, `kknet/login.go`, `kakao/auth.go`.

* A **registered** android device re-mints its token pair with `login.json` and the **account
  password**. That is why the passcode flow keeps the password it was given (in `LoginMeta` in the
  database): without it, a login cannot survive a session end. There is no refresh token in the OAuth
  sense. QR-created logins skip the initial `login.json` renewal and use their QR pair directly; if a
  later renewal is required without a stored password, they need a fresh QR authorization.
* **One mobile sub-device per account.** Approving a second mobile device replaces the first; the
  replaced device then answers `login.json` with **`-100`**. This is also why wiping the bridge's
  database and re-running the passcode flow fails — the slot is still held. `network.tokens_file`
  exists to carry the old identity into a new database.
* **`status 12`** — the account id or password was not accepted.
* **`LOGINLIST inner status -950`** — the session token handed to the LOCO handshake is not accepted.
  `CHECKIN` still answers ok, because it carries no token, so the connection looks fine up to the point
  the identity is used. Measured with a deliberately wrong access token; a wrong *device id* is answered
  with **`-1`** instead, which is how the two are told apart. Retrying the session with that token cannot
  recover: `login.json` is what mints one that works. A live bridge stayed in this state for thirteen
  hours, retrying every couple of minutes, because its reconnect path retried the session and never asked
  for a new token.
* **`KICKOUT`** (a LOCO push) — a second session started with the same device credential. One session
  per device; running `cmd/locoprobe` with the bridge's tokens will do this to the running bridge.
* The nonce seen in some login frames is a lead, not a requirement — the flows work without it.

## 5. LOCO frames

`loco/session.go` (frame encode/decode), `loco/bson.go` (the BSON reader).

A frame is a length prefix, a command name, a packet id, a status, and a BSON body. Two rules that
cost hours:

* **BSON types are checked.** Sending an array of the wrong BSON type is `status -300`, not a parse
  error. `cmd/locoprobe` therefore spells out types in its arguments (`chatId:i64=…`,
  `limitCount:i32=…`).
* **Field order is significant** for some verbs, which is why the request builders do not use maps.

The login frame carries the token and device id; `LOGINLIST` returns the chat list (§6); `PING` keeps
the session alive. The server pushes on the same socket: messages as `MSG`, read markers as `DECUNREAD`,
membership changes as `NEWMEM`/`DELMEM` (§7a), an Open Chat room's name, intro or picture changing as
`SYNCLINKUP` (§7b), and a chat leaving this account's list as `LEFT` (§6). A verb the bridge does not handle is logged with its body
in hex, so its name and shape can be read off a real event rather than guessed at.
`Session.LastLoginlist` is exposed because the chat list arrives during the handshake, before any call
could ask for it.

## 6. The chat list, and why the bridge needs REST as well

`loco/chatdata.go`, `cmd/kksessions`.

`LOGINLIST` answers with `chatDatas` (rooms with their last-message summaries), `lastTokenID` and a
`revision`. It is a snapshot of the drawer, not a subscription: to know which of the account's *other*
sessions hold which chats, the client calls the drawer REST API (`/{agent}/friends/diff.json`). The
bridge reads the LOCO list; `cmd/kksessions` prints both so a mismatch can be seen.

**What the list does and does not say about a chat that is gone.** `LOGINLIST` carries `delChatIds`: the
chats removed since the cursor this session resumed from. While a session is open the same fact arrives as
a **`LEFT`** push, `{chatId, lastTokenId, serviceId, status}` — no user id, because it is not about another
member. Two were read from one session on purpose: deleting a Team Chat sent a `LEFT` 90 ms after the room
notice that came with the deletion, and leaving a group chat sent one two minutes later. What made the
second one wait was not determined — the other member had left the chat first, so the server may have been
pruning a chat nobody was in. Worth knowing when reading that: a Regular chat has no roles or permissions,
and no member can delete one, so leaving is the only way out of it (confirmed by the operator of the test
account, not measured on the wire).

Neither form is complete. An unfollowed plus chat appeared in `delChatIds`; a Team Chat deleted long
enough before the cursor was absent from `chatDatas` *and* from `delChatIds`, and no push arrived for it
either. What does answer for that case is `CHATINFO`, which refuses such a chat with **inner `-401`** (a
17-byte body, `{"status":-401}`) — read for both the deleted Team Chat and the plus chat.

So the bridge acts on all three: the ids in `delChatIds` at login, `LEFT` as it happens, and at session
start one `CHATINFO` per room this login bridges that a non-empty chat list did not name, where a `-401`
becomes the same report. Absence from the list is never acted on by itself, because a group chat with no
recent traffic is absent from it for a boring reason. Every one of these signals says "gone for this
account" and nothing more — deleted and left look the same — so the report is marked as such: the framework
drops this account from the room and leaves the room standing when another bridged account is still in it;
with a single account it removes the portal and the room. A chat that comes back — rejoined, or a new
message — is bridged again, which is what a person who rejoins expects. All three are logged:

```text
INF Kakao has taken this chat out of the account's list chat_id=… token_id=…
INF Kakao says these chats are no longer in this account's list chat_ids=[…]
INF Kakao says this account is no longer in that chat chat_id=…
INF Chat list bridged: rooms created/updated and messages loaded rooms=6 … asked=3 left=1
```

Each entry's `t` names the chat class, and the classes differ in more than the label — measured values:

| `t` | what it is | what the entry carries |
|---|---|---|
| `DirectChat` | a friend chat | `i` member ids, `k` nicknames |
| `MemoChat` | the account's own notes | one member: the account |
| `PlusChat` | a channel / plus friend | `i`, `k` (the channel name) |
| `MultiChat` | a group chat — Regular or Team | `i`, `k`; name and picture live in `chatMetas` (§7a) |
| `OM` | an Open Chat room | **no** `i`/`k`, no title; carries `li`/`otk` — the name, intro and picture are on the Open Link, read with `SYNCLINK` (§7b) |

A group needs two or more people besides the account: inviting one friend gives a `DirectChat`, not a
group.

**A PlusChat room normally has no history to read.** One account's fourteen plus rooms were asked about in
one session. `CHATINFO` answered all fourteen, and carried a last message for two of them; one answered
inner `-401`, meaning the account is not in that room either (§6). `MCHATLOGS` from `sinces=0` returned
nothing for all fourteen, and from `sinces=<the room's newest message id - 1>` it served that one message
for two. So a plus room reliably offers what arrives while a session is open, and sometimes the one message
`CHATINFO` carries — but not a history. Treat plus history as absent rather than as a verb the client got
wrong, and note that a room the account has left answers `-401` here too.

## 7. Rooms, members, read markers

`loco/roominfo.go`, `kknet/pump.go`.

* `ChatOnRoom` (`c`/`a`/`l`), `CHATINFO` (`chatInfo`, `displayMembers`), `GETMEM` (`members`,
  `nickName`) — the bridge needs all three because each answers something the others don't, and a
  parser that reads the wrong key fails silently as "a room with no members".
* Members carry three profile image sizes, spelled two ways: `CHATINFO`'s `displayMembers` use
  `profileImageUrl` / `fullProfileImageUrl` / `originalProfileImageUrl`, a `GETMEM` member uses the
  shared key dictionary — `pi` / `fpi` / `opi`. A Matrix room avatar should use the full-size one.
* A **`DECUNREAD`** push names a `logId` and says how far a member has read. Kakao has no
  per-message receipt, so the bridge maps it onto the nearest older bridged message
  (`docs/bridgev2-notes.md`).

**`MEMBER` asks who specific people are in one chat**: `chatId` plus `memberIds`, answered with a
`members` list in no particular order. `GETMEM` lists a room; this names people, which is how the bridge
gives a name to someone a room's list did not carry — a large public Open Chat room sends only part of its
list (measured twice: 1000 of 1976, and a room of 1486 whose member list stopped at 1000 while its
`displayMembers` carried 1318) and the bridge refuses to pass a part off as the whole.

The answer is about the room rather than about the person, and that is the part worth knowing. In an
ordinary chat it spells the profile fields out (`nickName`, `profileImageUrl`, `fullProfileImageUrl`,
`originalProfileImageUrl`, `statusMessage`, `suspended`, `memorial`); in an Open Chat room the same user id
answers with the **open profile** that room shows:

```text
{"userId":…,"nickName":"an open name",
 "pi":"…/img_s.jpg","fpi":"…/img_l.jpg","opi":"…/img.jpg","mt":1,"ptp":16}
```

so asking about a room is the only way to get the profile that room shows. The bridge asks last — after
the room's own member list and after the friend list — so a real name still wins over what a room chose to
display, and it remembers which room a person's message came from so it knows what to ask. A person using
the default avatar answers with empty image fields, which is not a failed lookup.

The friend list sounds like a good fallback and is not one for this kind of device: `/{agent}/friends/diff.json`
answers `{"status":-500}` for the credential this bridge registers, under the `android` and the `win32`
agent alike. A mobile sub-device is apparently not granted contacts. So the bridge reads it once per
connection, remembers that there is nothing there, and relies on rooms — the member list and this request —
for names. Asking it again for every person a room mentions would only slow that room down: its events are
handled one after another.

Two details of that answer are worth knowing, both measured in a public Open Chat room with 1486 members:

* It answers for the **open-profile ids** such rooms use, not only for account ids. A message author there
  is named by an id like `4983893056747400519`, and asking about it in that room returned that person's
  open nickname and picture — while the same id is meaningless in another room.
* An id the room does not know is not skipped: it fails the whole request. The same author id asked alone
  was answered; asked together with an id belonging to a different chat, both were refused (`-203`), and
  that other id alone was refused as well. So the bridge asks about one person at a time.

The two kinds of id appear side by side in one big Open Chat room, which is worth knowing before writing any
of this off. A message the account itself sent in the 1486-member room arrived with `authorId` equal to that
account's real id, while the room's own bot arrived as `4983893056747400519`, an id that means nothing
outside that room. So the bridge has to recognise itself and ask the room about everyone else — which is
exactly the case that used to leave a nameless person in Matrix.

### 7a. Group chats (`MultiChat`)

Measured on a Regular Chat and a Team Chat created for the purpose (`cmd/locoprobe` with the bridge's
own credential). A group chat's identity is not in the chat-list entry; it is in `chatMetas` on the
`CHATINFO` answer — a list of room-level settings, each `{type, revision, authorId, content,
updatedAt}`, changed by a member and replayed to everyone:

| `type` | meaning | `content` |
|---|---|---|
| `3` | the room name the members chose | plain text |
| `4` | the room picture (Team Chats can have one) | `{"imageUrl":…₁₁₀, "fullImageUrl":…}` |
| `15` | team state — **its presence is what makes a `MultiChat` a Team Chat** | `{"warehouse":true, "hostId":"…", "revision":N}` |

So a Regular Chat and a Team Chat are the same wire type; only the type-15 meta tells them apart, and
the host is `hostId`. There is no separate role list per member in `GETMEM` — its members carry
`type`/`mt`/`ptp` numbers whose meaning is not established.

**The intro is not on the socket.** A Team Chat can carry a short description (the client calls it
"About team"), and it is nowhere in LOCO: `CHATINFO`, `ChatOnRoom` and `GETMEM` were read for a room
whose intro was set, and the text appeared in none of them (`mcMetas` is an empty array there). The
client asks a second service for it, which its own code names *alcatraz*:

```text
POST https://talk-pilsner.kakao.com/alcatraz/v1/chat/info   {"chatId":<int64>}
→ {"chatId":…, "name":…, "description":…, "hostId":…, "status":"ACTIVE", "revision":N,
   "createdAt":…, "permission":{"INVITE":"STAFF","WRITE":"MEMBER","BOT":"MEMBER"},
   "staff":[…], "restrictions":[…], "accessibleLogId":…, "warehouseBackupStatus":"OFF", …}
```

with the same `authorization: <access_token>-<device_uuid>` credential as the media APIs. An edit is
`POST /alcatraz/v1/chat/update` with `{"chatId":…, "description":…}`, and the client re-reads `chat/info`
immediately after writing it, which is how both halves were captured. A chat that is not a Team Chat — a
Regular Chat or an Open Chat room — answers `404` `{"status":404,"code":"90001"}`; that is the test the
bridge uses rather than guessing. The bridge maps `description` to the Matrix room topic and keeps the
`chatMetas` title as the room name, because that is the name the chat list shows.

A group created **without** a name has no type-3 meta: the phone titles that case from the member list,
locally and in the user's language. It is a client string, not a protocol fact, which is why the bridge
composes its own label rather than quoting one.

Group rooms also carry system messages: `type 0` (`MsgFeed`) whose `message` is a JSON object, not chat
text — `{"feedType":1,"inviter":…, "members":[…], "byLink":false}` for invitations,
`{"feedType":2,"member":…, "kicked":true}` for a departure (`kicked` says removed rather than left),
`{"feedType":4,"members":[…]}` for a member arriving, `{"feedType":18,"eventType":1,
"eventUser":…}` for a team-chat event. They are the client's centred notices, written in the reader's
language, so there is nothing to translate; the room's *state* is the useful part. The bridge treats any
of them as a reason to re-read the chat: the member list is marked full, so bridgev2 turns the difference
into Matrix joins and leaves, and a renamed room or new room picture follows the same path. Unidentified
`feedType` values are logged with the event so they can be recognised later.

A change does not have to wait for history: inviting a member pushes `NEWMEM`, removing one pushes
`DELMEM`, and both bodies are ordinary chat logs of this kind — not `MSG`, which is why membership would
otherwise never reach the bridge live. `loco.ChatIDOfPush` reads the chat from such a body even when the
verb abbreviates the key, and says no rather than guessing a room.

The Team Chat management screen offers roles the wire does not show the bridge: invite/remove members,
manage access, assign or remove an admin, reassign the host. The team service names the *room's* rules
(`permission` above) and its admin list (`staff`, empty on a test room with no admins), but it does not
say which member holds which role, and only `hostId` names a person — so the bridge has no basis for
Matrix power levels beyond the host.

### 7b. Open Chat rooms (`OM`)

An Open Chat room appears in the chat list, and `CHATINFO`/`GETMEM` answer for it — but LOCO gives no
title, no picture and no member ids on the chat itself: `chatInfo` has `activeMembersCount`, an empty
`displayMembers`, the `chatDatas` entry has null `i`/`k`. What it does carry, and only rooms of this
kind carry, are two ids that belong to another service: `li` (the **Open Link** id) and `otk` (its
token). `GETMEM` does list the participants.

The room's profile is kept on that link, and it is read over the same LOCO socket:

| verb | what it does |
|---|---|
| `SYNCLINK` | no arguments. Answers `ols`: every link this account has — rooms it created or joined, plus its own profile link. |
| `UPDATELINK` | writes a room's intro and category: `{li, desc, adid, categoryId}`. |
| `SYNCLINKUP` | push: `{ol: <the link as it now is>}` — how a rename or a new intro reaches every client. |

`INFOLINK`, `GETLINK`, `SYNCLINKPF` and `SYNCLINKDL` were each asked the same `li` and refused it (inner
`-203` or `-300`); `SYNCLINK` is the one that answers, and it does not filter by `li` — asking it with
and without an id returns the same list.

Inside a link object (`loco/openlink.go`):

| key | meaning |
|---|---|
| `li` | the link id — the number `CHATINFO` puts in `li` |
| `ln` | the room name members see → Matrix room name |
| `desc` | the room intro, multi-line (the client allows 200 characters) → Matrix room topic |
| `liu` | the room picture, full size → Matrix room avatar |
| `lu` | the public join URL (`open.kakao.com/o/…`) |
| `lt` | what the link is: `8` is a chatroom, `1` is a person's own open-profile link |
| `otk` | link token; it changes when the profile is written |
| `olu` | the link owner's **open profile** (`nn`, `pi`/`fpi`/`opi`, `pli`) |
| `ml`, `omt.tags`, `category{id,name{ko,en,ja},icon}` | member limit, tags, category |

Two things matter when using that answer:

* It mixes the account's own profile link in with its rooms — in one measured answer the first entry was
  the account's profile link, its `ln` equal to the account's nickname. An entry is only used when its
  `li` is the one the chat named.
* Open Chat participants appear under an **open profile**, not the account's main profile: `olu` is a
  separate nickname and image set, kept precisely because main profiles carry real names. The bridge reads
  participants from `GETMEM` (§7a), which reports those open profiles, and asks `MEMBER` about anyone that
  list did not carry — in that room, so the answer is the open profile this room shows.
* The ids a room uses for its participants belong **to that room**. Measured with one and the same room bot:
  it is `4983893056747400519` in one room and `7515847906077057080` in another, and `MEMBER` answered each
  only about the room it belongs to. So an open profile and a main profile are not one identity as far as the
  protocol is concerned, and the bridge keeps them apart by itself: each id becomes its own Matrix user
  carrying the name and picture that room gave it. What *is* shared is the account's own identity — its own
  messages arrive with its real account id even inside an Open Chat room, and are bridged as the bridged user.
* `SYNCLINK` is the read path for the account's own links — the rooms it created and the ones it joined.
  It was measured on a room this account created; whether a room merely joined appears in the same list
  was not measured. Either way the failure mode is safe: no matching entry means the bridge leaves the
  room as it is and logs `Kakao did not describe this open chat room`.

The earlier leads are closed: the WebView at `open.kakao.com/c/link/…` is server-rendered Nuxt whose HTML
contains no room data, `c/link/settings` only answers categories and join requirements, and the REST
paths guessed under `openchat/v1/chats/…` answer `500` — the gateway's answer for a route it does not
have. The feed endpoints in that family (`openchat-tab/v1/tab/now`) answer `601` for a young account
without identity verification, which does not affect any of the above. The bridge keys the Matrix portal
by the Kakao `chatId` and only uses `li` to look the profile up.

## 8. Chat logs and attachment JSON

`loco/roominfo.go` (`ParseChatLogs`), `loco/attach.go`.

`MCHATLOGS` (per chat, paged by `sinces`) and `CHATLOGS` return `chatLogs` plus an `eof` marker. An
attachment is a JSON blob whose keys are abbreviations (`rsc`, `hfac`, `cs`, `name`, `du`, `pl`…);
`AttachmentMetaOf` decodes them and explains which key means what. Two practical traps:

* the CDN URLs in old logs are **signed and expire**, and an attachment states two different windows:
  `expires` inside the URL (unix seconds — exactly three days after each history read in the two samples
  taken) and `expire` on the attachment (unix milliseconds — two weeks from the same read). So an old
  photo may be unfetchable even though the log entry is fine, and anything that passes Kakao's URL to a
  third party must cache it for the shorter of the two;
* the numeric `attachType` values are what the client uses to choose a renderer; `attach.go` maps the
  ones this bridge converts and refuses the rest rather than guessing.

**The signature is why a media address names the message, not the URL.** Reading a history page returns a
signature that is fresh *at that moment*, valid for three days; the same call a week later returns a
different signature for the same file. So anything that wants to point at a Kakao attachment
later has to name the chat and the log id and ask again, which is what direct media does
(`kknet/directmedia.go`, `docs/configuration.md`): the media proxy answers such a request by re-reading
the message and redirecting to the address Kakao just gave it, with a cache lifetime that ends before the
shorter of the two windows above does. Verified live: the redirect for a bridged photo came back as
`307` with a fresh `talk.kakaocdn.net` signature and a `max-age` a few minutes short of that signature's
own expiry. User and room avatars use the same proxy with bridge-owned `u<userId>.<revision>` and
`r<chatId>.<revision>` ids; the revision is the SHA-256 of the profile URL. The ghost or portal row
keeps that URL (prefixed with `direct:` for new rows), so a request can resolve it after a restart and
an old homeserver avatar is migrated on the next profile refresh. Item assets are the exception and
stay copied: their address does not expire (§11) but their bytes are not directly viewable.

### 8a. Editing, deleting, quoting and styling a message

All four were measured on the bridge's own device, with a second LOCO session listening while the change
was made in the app (a self-memo chat and an Open Chat room the bridge owns). The ids below are synthetic;
the shapes are not.

**An edit keeps the message.** The edited log keeps its `logId` and its `revision` counts the edits
(`0` → `1` for the first one). Afterwards `MCHATLOGS` serves the new text and nothing else: the message was
edited in place, not replaced. The live push is `SYNCMODMSG`:

| key | meaning |
|---|---|
| `chatId`, `logId` | the chat, and the id of the notice in `chatLog` |
| `chatLog` | a `type: 0` notice: `{"logId":<edited>,"targetRevision":1,"hidden":true,"feedType":25}` |
| `modifiedChatLog` | the whole edited log: same `logId`, the new `message`, `revision: 1` |
| `noSeen`, `status` | as elsewhere |

The push carries the new text, so nothing has to be read again: the bridge edits the Matrix message it
already sent (`kknet/pump.go`, `handleEditedMessage`). Editing *from* Matrix is not implemented — no verb
for it has been measured.

**A delete keeps the log and sets a bit.** "Delete for Everyone" leaves the chat log, its `logId` and its
text where they are, and sets `0x4000` on the type (measured: a text message, type `1`, came back as
`16385`). Its attachment gains `{"lastFeedId":<the notice>}` and the chat gains a `type: 0` notice saying
`{"feedType":14,"logId":<that log>,"hidden":true}`. A listening session saw **no push at all** for the
delete, which is why the bridge applies the redaction when it reads that chat's history again rather than
as it happens. No type this bridge has measured reaches `0x4000` (the largest is 101), so `chatLogOf` reads
the bit as a flag and strips it: a deleted photo is still described as a photo.

"Delete only for me" leaves no trace in the history at all — the log is served unchanged and hidden per
account. Nothing here can see that, so the bridge does not guess at it. (The self-memo chat offers only
that one delete, which is how this was found.)

**A reply is a message that points at another message** (`type: 26`, `MsgReply`). Its text holds only what
the person typed; the quoted message is entirely in the attachment, and the client draws the quoted bubble
from it:

```json
{"src_userId":100000001,"src_logId":3965989223323015169,"src_type":1,
 "src_message":"images and video can be sent","src_spoilers":[]}
```

`src_logId` is the same id the bridge already uses as a Matrix message id, so a Kakao reply becomes
`m.in_reply_to` with nothing invented. `src_type` is the type of the quoted message, which need not be
a text message.

The outbound Android composer was measured separately. It sends one `WRITE` with `type: 26`,
`noSeen: false`, `scope: 1`, and `silence: false`; its `extra` is the source object above, with
`src_logId`, `src_userId`, `src_message`, `src_type`, and an empty `src_spoilers` array. The bridge
reads the target through `chatLogByID` and calls `loco.WriteReply` once (`loco/reply.go`,
`kknet/client.go`). Both the nested `m.in_reply_to` relation and the standard `rel_type`/`event_id`
relation are accepted; the latter is resolved from the raw Matrix content because the mautrix parser
only exposes the nested form. The 100-UTF-16-unit source-preview limit is ported from mooo's MIT-licensed
protocol code (`https://github.com/frrad/mooo`, `internal/protocol/chat/reply.go`); the basic Android
request is measured, while a long Android preview remains a follow-up measurement. Media replies and
formatted replies are refused until their combined attachment shapes are measured.

**Styles are ranges beside the plain text.** A styled message still has plain `message` text; the styles
travel next to it, in the attachment:

```json
{"richText":{"bold":[[19,10]],"strike":[[43,15]]}}
{"spoilers":[{"loc":59,"len":8}]}
{"richText":{"italic":[[0,12]]}}
```

A range is `[start, length]`; the client's own model (`com.kakao.talk.chat.richtext.RichTextRange`) calls
the two numbers `loc` and `length`, and `RichText` carries exactly three lists of them — `bold`, `italic`,
`strike` — which is what the bridge reads. Spoilers are a separate list of `{loc, len}` objects. Other
style-shaped names appear in the app's strings (`underline`, `highlight`, `color`, `subText`, `linkText`) but
not in that model, so there is nothing further measured here. Sent with the text `Rich text testing. Bold
text. Italic text. Strikethrough.  Spoiler.`, those offsets select exactly `Bold text.`, `Strikethrough. `
(the client strikes the space after the period too) and `Spoiler.`.

The positions count characters, not bytes: `이미지 영상 전송 가능 확인` — fifteen characters,
thirty-seven bytes — came back with `{"richText":{"bold":[[13,2]]}}`, which is the word `확인` and
nothing else. The bridge reads and writes them with that indexing (`kknet/format.go`, `kknet/format_in.go`),
and a range that does not fit the text is dropped rather than moved. An astral character, which would tell
UTF-16 code units apart from characters, has not been measured; the client is a JVM app, so a range it
produced counts UTF-16.

**The same ranges go back out in `extra`.** A client that styles the message it is writing puts them in the
`extra` field of `WRITE`, and Kakao stores that as the message's attachment. Captured from the phone's own
connection: selecting a composed message and pressing Bold sent

```text
extra={"richText":{"bold":[[0,18]]}}
```

That is how a formatted Matrix message reaches Kakao with its formatting: the bridge reads the marks out of
the event's HTML — `<strong>`/`<b>`, `<em>`/`<i>`, `<del>`/`<s>`, and a spoiler span in either spelling
clients use — and sends the ranges; `matrixStyle` does it, and the four marks are what `GetCapabilities`
claims. What a Kakao bubble has no room for — underline, code, quotes, lists, link markup — is sent as its
words, which is what Kakao's own client does with the same text.

**A spoiler stays hidden in the fallback body too.** A Matrix message carries a plain-text body next to its
HTML, and a spoiler's whole point is that its words are not shown — so the bridge marks them there as
`||like this||`, which is the marker the client here writes in the fallback body of its own spoiler. The
other styles need no marker; they read the same either way.

**In the app, and what became of them.** In an Open Chat room the message menu also offers reactions and
"Reply in thread". Reactions were then captured on the wire and are read by the bridge (§12); they are
not sent to Kakao yet, because the write call there has not been measured. Threads have not been
captured at all, so they are not bridged.

### 8b. Interactive cards: a channel notice, an alimtalk, a search result

`loco/card.go`, `kknet/card.go`.

For the types named as channel messages in §8, the attachment is not media beside a message: the attachment
object *is* the card. Three kinds were read end to end — a hashtag (`#`) search result one friend forwarded
into a DirectChat (type 71, `SID:"sharp"`), a brand's purchase notification in a plus room (type 72,
`SID:"plusfriend_alimtalk"`), and Kakao's own account notice in a plus room (type 72, `SID:"capri_…"`) —
and all three have the same envelope:

```text
{"P": {…}, "C": {…}}
```

| field | what it is | measured |
|---|---|---|
| `P.TP` | the payload class | `basic`, `feed`, `Feed` |
| `P.ME` | the message line | what the sender typed, or the whole notice |
| `P.SID` | who produced it | `sharp`, `plusfriend_alimtalk`, `talkserver`, `capri_23161` |
| `P.RF` | which feature produced it | `sharp_search` |
| `P.DID` | where the card itself goes | `https://m.search.daum.net/…`, `https://accounts.kakao.com/…`, `http://bizmessage/3/…`, `http://katalk.…` — the last two are in-app screens, not web addresses (a host with no dot is how they differ) |
| `P.VA`/`VI`/`VM`/`VW` | minimum client version per platform | `9.5.0`, `9.5.0`, `2.6.9`, `3.0.8` |
| `P.A` | a template/asset handle | `{version: 3, code: "<base64>", createdAt: <ms>}` |
| `C.HD` | the header row: text, an icon, `TOP`, and a link | `{TD:{T, D}, L:{…}, ICO, TOP}` |
| `C.TI` | the title block | `{FT, TD:{T, D}}` |
| `C.IMT` | **the item the card is about**: a title and what kind of thing it is, with no link of its own | `{TD:{T:"Arcaea - 나무위키", D:"웹문서"}}` |
| `C.THL[]` | images, each with its own link | `{TH:{THU, W, H, LI}, L:{…}}` |
| `C.BUL[]` | **the buttons** | `{BU:{T label, SR, TP, HL}, L:{…}}` |

`TD.D` — the line written under a title — is three different things depending on the sender: a short label
for what the result is (`"웹문서"`, a web document), the prompt for an action (`"채널 추가하고 이 채널의 마케팅
메시지 등을 카카오톡으로 받기"` beside an add-channel button), and, on a welcome message whose title block had
no title at all, the whole body. It is carried as it came and read as nothing: in particular it is never a
source of the message text, because nothing in the card says which of the three a sender meant, and no
measured body ever appeared only there.

**A card can name two destinations, and where you tap decides which one is followed.** The payload's own
address is `P.L`/`P.DID`: the card body, its item (`C.IMT`, which carries no link itself) and its artwork
all go there. The header row and the buttons go wherever *they* were told to. Measured on a `#arcaea`
search card: the payload was `https://namu.wiki/w/Arcaea` while the header and the "검색 결과 더보기"
button both pointed at `https://m.search.daum.net/kakao?…q=arcaea…` — tapping the card opens the article,
tapping the button opens the search page that listed it. A bridge that reads only `C.HD`/`C.BUL` sends the
reader to the search page and loses the thing the card was about.

**A card can arrive with no content at all, and that is the message.** One alimtalk carried
`모바일에서 확인해주세요.` ("please check on mobile") in its `message`, in `P.ME` and in `C.TI.TD.T`, and the
body was nowhere in the payload. What was sent instead was a template's handles: `ka: "p.5.7"`, `P.SDID`
(a template id, with `{"templateCategory":"001003"}` inside it), `P.VENDOR` (`pfId`, `sendId`,
`longTermMessage: false`), and `P.ALMH: {"T":"알림톡 도착","BGC":"FEE500"}` — the yellow badge the app draws.
Another alimtalk, from the same sender class, carried 109 characters of real text, identically in all three
places. So whether a body arrives is the sender's choice and not something the reader got wrong: a bridge
should not pretend to expand a template it was not given, and should not treat the placeholder as its own
failure.

**The same words are repeated, and not always the same number of them.** `message`, `P.ME` and the title
block all held the same text in every card measured. Because copies can differ in length between senders, a
reader should take the fullest copy rather than trusting one field by name.

Every pressable part *with* a link carries the same link object, whose address fields are six:

```text
{LCA, LCI, LPC, LMO, LA, LI}      and sometimes LAT
```

`LPC`/`LMO` held a web address in every sample that had one, and the same address in both. `LCA`/`LCI`/
`LA`/`LI` name app screens: the `talkserver` card filled those and had no web address anywhere, which is
what "that card opens something in the app instead of the browser" looks like on the wire. `LAT` said
`"web"` beside the alimtalk card's URLs and was absent from the account card's same-shaped URLs, so a web
target is recognised by the fields and never by that hint. `BU.SR` was `both` and `receiver`, `BU.TP` was
`more`, and `BU.HL` marks the highlighted button. **A button may carry no link at all** — one of the two
search cards had exactly that, which is a label whose action no observer here can see. **A button may also
carry no label at all and only an action**: `{"BU":{"TP":"addch2","HL":true}}`, which is "add this channel"
and can only be done at Kakao; the words that go with it were on the title block, `TD.D`
("채널 추가하고 이 채널의 마케팅 메시지 등을 카카오톡으로 받기").

What the bridge does with this: the text (the fullest of the copies, for the reason above), then one Matrix
link per destination the card names — the item under the title the sender gave it, then the header, then
each button — because a button *is* a label pointed at an address. Never the same address twice, even where a
card points three parts at it. App-only targets and label-less action buttons are not turned into links,
since there is nothing for a client to open or follow, and the card's artwork is not fetched; all of them
stay in the event's `xyz.kakao.card` extra beside the sender's identity and the line under the title, and the
message says that something was left out. A card with nothing to tap says no such thing: a whole-card target
may be a reference the client looks up (`profile_id=…`) rather than an address anyone could open, so it is
the buttons, links and images that decide. Nothing in these cards needs a round trip back to Kakao for what
does cross, which is why a link is the honest representation and a bot-authored reaction affordance is not —
that one would need the write path, still unmeasured (§12).

## 8c. Info Talk approval on PC/secondary devices

A hidden alimtalk can carry a footer, **Check Info Talk on PC/Secondary Device**, on a secondary device.
Tapping it asks: “Allow Info Talk messages to appear on your PC/secondary device?” Approval is
account-wide and cannot be hidden again. The Android client's `PlusFriendMessageManager` calls the
following two endpoints; the path parameter is the **account user id**, not the chat room id.

```text
GET  /client/subDevice/<userId>
POST /client/subDevice/show/<userId>     # empty body
Host: bzm-capi.kakao.com
Authorization: <access_token>-<device_uuid>
A: android/<version>/<language>
User-Agent: KT/<version> An/<os-version> <language>
```

The startup read answers `{"code":"0000","subDeviceVisible":true}` when approval has already been
given. Approval answers `{"code":"0000"}`; these responses use `code`, not the usual `status` field.
`kakao.SubDeviceVisible` and `kakao.ShowInfoTalkOnSubDevice` implement the measured shapes.
`kknet.ensureInfoTalkOnSubDevice` runs after a successful LOCO login: it reads visibility first and
posts approval only when it is false. Success is remembered for that login; a failed call is logged
and retried on reconnect, without preventing message conversion.

### 8d. Shared profiles, locations, contacts, posts and polls

`loco/rich.go`, `loco/post.go`, `kknet/rich.go`, and `kknet/contact.go` implement the read-side
contracts below. The payload shapes come from owned Android 26.8.2 observations recorded by
[mooo](https://github.com/frrad/mooo) (MIT; see `THIRD_PARTY_NOTICES.md`); the fixtures in this
repository use synthetic names, identifiers, and resources. These are snapshots, not interactive
Matrix actions.

| type | attachment fields read | Matrix representation |
|---|---|---|
| 16, location | `lat`, `lng`, `a`, `t`, `c` | `m.location` with a `geo:lat,lng` URI and the title/address as its body |
| 17, profile | `userId`, `nickName`, `statusMessage` | readable `m.text` with the shared nickname and user id; no profile-opening action is invented |
| 4, contact | `k`, `name`, `url`, `expire` | the complete vCard uploaded as `contact.vcf`, `text/vcard`, with the contact name as its body |
| 24, post | `os`, especially `t:1`, `ct`, and the JSON-string `jct` | readable post text; photo and poll counts are summarized, and unrendered objects are named |
| 14, poll | `voteId`, `subtype:1`, `title`, and `os` poll items (`t:9`, `its[].tt`) | readable title and ordered options; Matrix cannot cast the Kakao vote |

Coordinates must be present, finite, and in geographic range. Contact expiry is milliseconds since
the Unix epoch, and the resource is limited to 1 MiB locally. The vCard must be one vCard 3.0 document;
LF and CRLF are accepted without changing the uploaded bytes. Post structured text takes precedence
over `ct`, and malformed structured content is not hidden by that fallback. Duplicate JSON keys,
missing required fields, and unverified lifecycle or object forms retain the ordinary notice fallback.
No profile permit, board URL, thumbnail, or navigation button is turned into a Matrix action.

### 8e. Carousel cards

`loco/carousel.go`, `kknet/carousel.go` read the Android carousel shape observed by mooo: `P.TP` is
`Carousel`, `C.CTP` is `Feed`, and `C.CIL` contains at most ten entries. Each entry has the same
`HD`/`TI` text blocks, `THL` artwork and `BUL` buttons as the ordinary card envelope. The renderer
keeps the summary, numbers the entries, and shows their headings, descriptions and web links in order.
Artwork and app-only actions remain in `xyz.kakao.card.items`; the mobile footer is emitted only when
something actually could not cross. No carousel image is fetched and no app action is invented.

## 12. Reactions

`kakao/reactions.go`, `kknet/reactions.go`.

A reaction is not part of the chat log and is not pushed over LOCO. It lives on the messaging gateway
next to the media API, keyed by the message's log id, and only two reads are measured:

```text
GET /emoticon/chat/rx/logmetas?chatId=&minLogId=&maxLogId=&order=asc&limit=100
GET /emoticon/chat/rx/log-details?chatId=[&linkId=]&logId=
GET /emoticon/chat/rx/views/reaction-picker?plusRevision=0&plusActive=false   # the set a chat may use
```

`logmetas` answers for a **range of messages** at once, which is what lets one call cover one page of
history:

```json
{"logmetas":[{"logId":"3965989416160335874","revision":"3967312924227117320",
  "content":"{\"rx\":[{\"k\":2,\"o\":\"1200509_029\",\"c\":1,\"a\":{\"ko\":\"사랑\"}}]}",
  "extra":"{\"myRx\":[{\"k\":2,\"o\":\"1200509_029\"}]}"}],
 "hasNext":false,"order":"ASC","status":0}
```

* `limit` is **not optional**: the same range without it answers `{"status":-500}`. 50, 100, 500 and 1000
  were each accepted and returned that many entries, so the number is a working bound rather than a
  server maximum — and a busy Open Chat room really does have a thousand messages with reactions in it.
* `content.rx` is that message's state: which item, and how many people chose it (`c`). An empty list is
  a real answer — the reactions that were there have gone.
* `extra.myRx` is what this account itself chose.
* `revision` moves with every reaction added or removed. It is the only cheap change signal, so the
  bridge compares it rather than re-asking who reacted.
* Every id in these answers is a JSON **string**, not a number.
* `log-details` names the people: `{"details":[{"k":2,"o":"1200509_029","a":{"ko":"…"},"u":["447137810"]}],
  "status":0}`. In an Open Chat room `u` holds that room's own participant ids — the same ids a message
  from that person is attributed to — and the call needs the room's `linkId`, which is CHATINFO's `li`.
  Without it the answer is `{"status":-400}`; `linkId=0` and an empty `linkId` are refused too. For an
  ordinary chat the parameter is left out entirely.
* The set itself is measured from the picker: it lists 114 built-in items as
  `{"k":2,"o":"1200509_NNN","a":{"ko":"…"}}`, with no text attached beyond a Korean name.
* What `k` means is in the client: the kinds are `-1` unknown, `1` reaction, `2` mini emoticon. Every
  reaction measured here is kind 2, so the reaction picker's built-in set **is** the mini-emoticon set —
  item pack `1200509`, whose items are pictures with a Korean name attached. Kind 1 has not been seen on
  the wire, and the item codes it would carry are unknown. A related enum in the same code, `ProductTier`,
  is `EMBEDDED`/`BASIC`/`PLUS`, which is what the picker's `plusRevision`/`plusActive` parameters are for;
  only the basic tier has been read here.
* The first six items in picker order are the row the message menu shows, and the client's own reaction
  sheet draws `1200509_029` as a heart and `1200509_021` as a thumbs up; those two, and four others seen
  in that row, are the only characters this bridge claims to know. For anything past what has been seen
  drawn, it shows the name Kakao gives rather than inventing a face.

**The picture is readable from the item code.** A reaction item is addressed the same way a message's
inline mini emoji is (`loco.MiniEmojiURL`, §11): `1200509_029` is served at
`https://item.kakaocdn.net/dw/1200509.emoji_029.png`. Measured across the whole built-in set: all 114
items answer `200 image/png`, 180×180, with no signature and no expiry, and the `.thum_` variant exists
too. A two-digit index 404s, so the three digits in the item code are the spelling. Looking at the
pictures is also how the characters in `kknet/reactions.go` were chosen — `_029` really is a heart, `_021`
a thumbs up, `_037` a check inside a filled circle (which no character spells exactly), and so on.

**What the bridge puts in Matrix.** The reaction's `m.relates_to.key` is the character, its `EmojiID` in
the bridge's own table is the Kakao item code, and the Matrix event carries

```json
{"cc.libhwang.kakaobridge.reaction":{"item":"1200509_029","kind":2,"name":"사랑",
 "image_url":"https://item.kakaocdn.net/dw/1200509.emoji_029.png"}}
```

so the item behind the stand-in character is stated rather than left to be guessed, and a client that can
draw a custom emoji has somewhere to get the real one from.

**Keying the reaction by its picture.** `network.reaction_images` chooses the display form, and both
keep the item code as the identity. Off, the key is the character. On, the item's PNG is fetched from the
item CDN, uploaded once per item, and the key is its `mxc://` URI — the way mautrix-discord keys a custom
emoji; behind its `custom_emoji_reactions: false` that bridge falls back to a text key `:shortcode:`,
which is the same reason this bridge falls back to the character. A client that cannot draw a custom
emoji shows the URI as a string, which is why the picture is not the default.

**Which reactions are which kind of purchasable.** The client has a second axis, `ProductTier`:
`EMBEDDED`, `BASIC`, `PLUS`, `UNKNOWN`, and the picker's `plusRevision`/`plusActive` parameters gate the
last. Reading of the account holder, consistent with that naming: the set the picker's *Basic* section
offers (the 114 items above) is `EMBEDDED` — shipped with the client, mostly mappable to Unicode emoji,
usable only as a reaction and not in the composer; `BASIC` is the free mini emoticon set an account may
use ("Kakao Friends Basic Mini Face 1" and the rest of what that account has); `PLUS` is what was bought
in the in-app store. Measured here: only the basic section of the picker, all of it kind 2. The other
tiers, and what their item codes look like on the wire, have not been read.

**Nothing is pushed.** Two reactions made from the phone produced no frame on this bridge's LOCO session,
and 45 minutes watching a public Open Chat room that has reactions in it produced no reaction frame
either. The pushes in that window were `DECUNREAD`, `MSG` and `SYNCACTION` — the last names a chat, a
member and a message, and is not a reaction: none of the log ids it named had one. So reactions are
read: once per page while a room's history is read, and again once a room has been live for a while.

**The write call is not bridged.** `chat/rx/do` is on the same gateway, but every body tried from the
read shape answered `HTTP 400 {"status":-500}`: with and without `chatId`, `reqId` and `revision`, with
`act`/`do` flags, with `k`/`o` as number or string, `logId` as number or string, and with and without
the `talk-agent`/`talk-language` headers the media API needs. The request body has not been captured, so
the bridge sends no reaction to Kakao, and a Matrix reaction is refused with mautrix's own "reactions
are not supported" rather than being half-implemented.

## 9. Sending: `WRITE` and `WRITEMEDIA`

`loco/session.go` and `loco/reply.go`.

`WRITE` is a text message or a type-26 reply. The fields the client puts on the wire for one are `chatId`, `msgId`, `msg`,
`type`, `noSeen`, `extra`, `scope`, `silence` — `extra` only when the message is styled (§8a). `msgId` is
chosen by the client (`ClientMsgID`). `WRITEMEDIA` is the
media commit and its body differs by kind — measured from the phone and re-verified with the bridge's
own credential (`loco/session_test.go` decodes what the session actually puts on the wire):

| kind | `type` | media subdoc |
|---|---|---|
| photo | `2` | `photo{resource, resourceType, hfac, width, height}` + `extra={"cmt":""}` |
| video | `3` | `video{resource, resourceType, hfac}` — nothing else; Kakao computes dimensions and duration |
| file | `18` | `file{resource, resourceType, hfac, checksum, name}` where `checksum` is the **SHA-1** of the bytes |

`msgId` is chosen by the client (`ClientMsgID`); `hfac` is the `uploadKey` from the upload ticket (§10).

**Kakao has no caption on a photo.** A non-empty `extra.cmt` on a photo commit is ignored: the stored
chat log shows placeholder text (`text: "사진"`, `alt: ""`). Any caption a Matrix user wrote therefore
has to arrive as its own `WRITE`.

## 10. The media upload contract

`kakao/media.go`.

Three steps, and none of them is `SHIP` (which answers with an empty ticket for these kinds):

1. **Ticket** — `POST https://talk-pilsner.kakao.com/messaging/files/v1/prepare`, with
   `authorization: <access_token>-<device_uuid>` (a bare token is rejected with 401). The answer gives
   a signed upload URL, `resource`, `resourceType`, `chunkSize`, `uploadKey`, and `needReady`.
2. **Upload** — `multipart/form-data` to the signed URL: a `file_1` part holding the bytes, an `offset`
   part, and `finalize=true` on the last chunk only. Chunks are sized by `chunkSize`; the same URL is
   reused for each chunk. The part's `Content-Type` must be the concrete media type.
3. **Commit** — the LOCO `WRITEMEDIA` above, with `hfac` = `uploadKey`.

`mediaType` and the extension are gated server-side: a file with an extension on Kakao's disallow list
comes back as `EXTENSION_NOT_ALLOWED` (an `.apk` does), and a wrong `mediaType` as
`INVALID_MEDIA_TYPE`. Quote the gateway's reason rather than inventing one.

When `prepare` answers `needReady: true` (video does), the commit right after the upload is answered
with **`-306`** and the *identical* body a few seconds later is accepted; the upload reply is just
`{"msg":"ok"}`, so retrying the commit is the readiness mechanism (`commitOnceReady`).

Video is re-encoded server-side: the stored log shows `talkv_high.mp4` with its own dimensions and
duration, regardless of what the sender sent — which is why webm/mkv/mov are bridged but marked
partially supported.

## 11. Sticker and emote assets

`loco/digitalitem.go`, `kknet/media.go`.

Kakao's animated emoticons are ordinary **animated WebP** files whose first 128 bytes are encrypted
with a fixed key embedded in the app (`DecryptItemAsset`). Decrypted, they are real animated images and
can be uploaded to Matrix as-is; the item metadata carries no dimensions, so the bridge reads the
canvas size out of the VP8X chunk.

## 13. Client constants

`network.*`, `Config.Fill`.

`app_version`, `language`, `mccmnc`, `os_version`, `X-VC` are the fields the shipped clients send, and
Kakao cross-checks them: `app_version` must match the build that minted the device's tokens, and calls
that look older than the account's client are rejected. They are defaults measured from one specific
device and app build, not universal constants — when something breaks with no protocol change, this is
the first thing to compare against a current client.

## 14. Verbs the client knows and this bridge does not use

The mobile client's route table lists more LOCO verbs than this bridge calls (`loco/client.go`
comments). The unimplemented ones are the right verbs, not guesses — they simply have no
implementation behind them yet. `cmd/locoprobe` exists to test a verb body by hand before anyone writes
Go for it.

## 15. Re-measuring anything here

```bash
go run ./cmd/locoprobe -tokens <tokens.json> -- 'MCHATLOGS chatIds:i64list=… sinces:i64list=…'
go run ./cmd/kkdump -hex "$(cat body.hex)" -full        # decode a captured body
go run ./cmd/bsondump body.bin                          # raw BSON walk of any response
go run ./cmd/kksessions                                 # LOCO chat list vs the drawer REST
go run ./cmd/kkrenew                                    # does this credential still renew itself?
```

The response bodies `loco/testdata` and `testdata` would normally hold are traffic from a personal
account, so they are not published; each `testdata/README.md` says how to record your own.
