// SPDX-License-Identifier: AGPL-3.0-or-later

package loco

import (
	"encoding/json"
	"net/url"
	"strings"
)

// An interactive Kakao card is not a message with an attachment: the attachment object is the card. The
// kinds measured end to end (docs/protocol-notes.md §8b) are a hashtag-search card a friend forwards into
// a normal chat (type 71, `SID:"sharp"`), a brand's purchase notification in a plus room (type 72,
// `SID:"plusfriend_alimtalk"`), and Kakao's own account notice (type 72, `SID:"capri_23161"`). They all
// arrive as:
//
//	{"P": {…}, "C": {…}}
//
// `P` says how to deliver it and where the whole thing opens; `C` is the content — a header row (`HD`), a
// title block (`TI`), thumbnails (`THL`), and the buttons (`BUL`). What a person can press is a button, a
// header, or an image, and all three carry the same link object, which is why it is a type here:
//
//	{LCA, LCI, LPC, LMO, LA, LI}
//
// `LPC`/`LMO` hold a web address in every sample that had one; `LCA`/`LCI`/`LA`/`LI` name app screens and
// were filled instead of the web fields in the `talkserver` card. One card also carried `LAT:"web"` beside
// its URLs, and another carried URLs with no `LAT` at all, so a web target is recognised by the fields,
// not by that hint. A block may carry no link at all: the first of the two hashtag cards has a button with
// only a label.
type CardLink struct {
	// WebURL is the first of `LPC`/`LMO` that is an http(s) address. It is what Matrix can show as a link.
	WebURL string
	// AppTargets are `LCA`, `LCI`, `LA`, `LI`: destinations only KakaoTalk resolves. There is no Matrix
	// address for them, and inventing one would be a lie, so they are carried as they came.
	AppTargets []string
	// ActionKind is `LAT` where present ("web" measured). Kept as information, not used to decide
	// anything, because the samples disagree about whether to send it.
	ActionKind string
}

// Empty says the block carries nothing to follow.
func (l CardLink) Empty() bool {
	return l.WebURL == "" && len(l.AppTargets) == 0
}

// A button on a card.
type CardButton struct {
	Label   string // `BU.T`
	Action  string // `BU.TP`; "more" measured, which opens the link. Other values are unknown.
	ShowsTo string // `BU.SR`; "both" and "receiver" measured — "receiver" is only for the recipient
	Primary bool   // `BU.HL`, the highlighted one
	Link    CardLink
}

// An image on a card. These are never fetched by the bridge: they are the card's own artwork, not media
// the sender uploaded, and they carry a link of their own.
type CardImage struct {
	URL    string // `TH.THU`
	Width  int    // `TH.W`
	Height int    // `TH.H`
	Link   CardLink
}

// A block of the card that shows a thing and can be tapped: the item the card is about (`C.IMT`), or its
// header row (`C.HD`). `Note` is `TD.D`, the line written under the title: measured as a short label for
// what the result is ("웹문서", a web document), as the prompt for an action ("채널 추가하고…"), and as the
// whole body of a welcome message whose title block had no title. So it is kept as it came, and no
// meaning is read into it.
type CardItem struct {
	Text string
	Note string
	Link CardLink
}

// A card, as far as this package understands one. Fields the bridge has no use for are left out on
// purpose: `A` (a template handle), `VA`/`VI`/`VM`/`VW` (the minimum client version per platform), and
// `FW`/`BT`/`PC` (flags whose purpose was never established).
type Card struct {
	Kind    string // `P.TP`: "basic", "feed", "Feed" and "Carousel" measured
	Source  string // `P.SID`: who produced it
	Feature string // `P.RF`: which feature produced it ("sharp_search" measured)
	Target  string // `P.DID`: where the card itself goes — a web URL or an app scheme like http://bizmessage/

	// Text is `P.ME`, the message line. For a hashtag card it is what the sender typed; for a brand card
	// it is the whole notice, and the same words also sit in C.TI.TD.T.
	Text string
	// Item is what the card is about. It carries no link of its own: tapping it follows the payload's own
	// target, which is Link/Target. Measured on a search card whose item was a Namu wiki article while its
	// header and its "see more results" button both pointed at the search page - a card can name two
	// destinations, and the one the card body follows is the payload's.
	Item CardItem
	// Header is the card's title row, which has a destination of its own (on a search card, the results page).
	Header CardItem
	// Title is whichever of those two has words: what a person would call this card.
	Title string
	// Link is `P.L`, the payload's own destination - the one the card body and its artwork follow.
	Link CardLink

	Images  []CardImage
	Buttons []CardButton
	// Items are the C.CIL entries of a carousel. Each entry uses the same
	// header, title, image and button fields as the surrounding card.
	Items []Card
}

// CardOf decodes a chat log's attachment as a card. It returns (nil, false) when there is no card there,
// which is the ordinary case: a text message carries "{}", a photo carries media fields, and neither has a
// P or a C object.
func CardOf(cl ChatLog) (*Card, bool) {
	raw, ok := cl.Attachment.(string)
	if !ok || strings.TrimSpace(raw) == "" {
		return nil, false
	}
	var doc struct {
		P *struct {
			TP  string         `json:"TP"`
			ME  string         `json:"ME"`
			SID string         `json:"SID"`
			DID string         `json:"DID"`
			RF  string         `json:"RF"`
			L   map[string]any `json:"L"`
		} `json:"P"`
		C *struct {
			CTP string            `json:"CTP"`
			CIL []json.RawMessage `json:"CIL"`
			HD  *struct {
				TD struct {
					T string `json:"T"`
					D string `json:"D"`
				} `json:"TD"`
				L map[string]any `json:"L"`
			} `json:"HD"`
			TI *struct {
				TD struct {
					T string `json:"T"`
					D string `json:"D"`
				} `json:"TD"`
			} `json:"TI"`
			IMT *struct {
				TD struct {
					T string `json:"T"`
					D string `json:"D"`
				} `json:"TD"`
			} `json:"IMT"`
			THL []struct {
				TH struct {
					THU string `json:"THU"`
					W   int    `json:"W"`
					H   int    `json:"H"`
				} `json:"TH"`
				L map[string]any `json:"L"`
			} `json:"THL"`
			BUL []struct {
				BU struct {
					T  string          `json:"T"`
					SR string          `json:"SR"`
					TP string          `json:"TP"`
					HL json.RawMessage `json:"HL"`
				} `json:"BU"`
				L map[string]any `json:"L"`
			} `json:"BUL"`
		} `json:"C"`
	}
	if err := json.Unmarshal([]byte(raw), &doc); err != nil {
		return nil, false
	}
	card := &Card{}
	if doc.P != nil {
		card.Kind, card.Source, card.Feature, card.Target = doc.P.TP, doc.P.SID, doc.P.RF, doc.P.DID
		card.Text = doc.P.ME
		card.Link = linkOf(doc.P.L)
	}
	if doc.C != nil {
		if doc.C.HD != nil {
			card.Header = CardItem{Text: doc.C.HD.TD.T, Note: doc.C.HD.TD.D, Link: linkOf(doc.C.HD.L)}
		}
		if doc.C.IMT != nil {
			card.Item = CardItem{Text: doc.C.IMT.TD.T, Note: doc.C.IMT.TD.D}
		}
		if card.Item.Text == "" && doc.C.TI != nil {
			card.Item.Text, card.Item.Note = doc.C.TI.TD.T, doc.C.TI.TD.D
		}
		if card.Item.Text != "" {
			card.Title = card.Item.Text
		} else {
			card.Title = card.Header.Text
		}
		if card.Link.Empty() && !card.Header.Link.Empty() {
			// The payload normally names its own destination. If it does not and the header does, that is
			// still the only thing this card goes to.
			card.Link = card.Header.Link
		}
		for _, th := range doc.C.THL {
			if th.TH.THU == "" {
				continue
			}
			card.Images = append(card.Images, CardImage{URL: th.TH.THU, Width: th.TH.W, Height: th.TH.H, Link: linkOf(th.L)})
		}
		for _, b := range doc.C.BUL {
			if b.BU.T == "" && b.BU.TP == "" {
				continue // neither a label nor an action: nothing here to describe
			}
			card.Buttons = append(card.Buttons, CardButton{
				Label:   b.BU.T,
				Action:  b.BU.TP,
				ShowsTo: b.BU.SR,
				Primary: truthy(b.BU.HL),
				Link:    linkOf(b.L),
			})
		}
	}
	if doc.C != nil && strings.EqualFold(card.Kind, "carousel") && strings.EqualFold(doc.C.CTP, "Feed") {
		if items, ok := carouselItemsOf(doc.C.CIL); ok {
			card.Items = items
		}
	}
	if card.Text == "" && card.Title == "" && card.Header.Text == "" && len(card.Buttons) == 0 &&
		len(card.Images) == 0 && card.Kind == "" && card.Source == "" && card.Target == "" {
		return nil, false
	}
	return card, true
}

// linkOf reads the six-field link object. The fields are taken as strings because that is what every
// sample had; a value of another kind is skipped rather than failing the whole card.
func linkOf(m map[string]any) CardLink {
	var out CardLink
	if m == nil {
		return out
	}
	str := func(key string) string {
		if s, ok := m[key].(string); ok {
			return strings.TrimSpace(s)
		}
		return ""
	}
	// LPC is the desktop web address and LMO the mobile one; they are the same URL in every sample that
	// had either, so the first one present is enough.
	for _, key := range []string{"LPC", "LMO"} {
		if v := str(key); v != "" {
			if _, err := url.ParseRequestURI(v); err == nil {
				out.WebURL = v
				break
			}
		}
	}
	for _, key := range []string{"LCA", "LCI", "LA", "LI"} {
		if v := str(key); v != "" {
			out.AppTargets = append(out.AppTargets, v)
		}
	}
	out.ActionKind = str("LAT")
	return out
}

// truthy reads HL, which was a JSON false in one card and present in another whose value was never read.
func truthy(raw json.RawMessage) bool {
	switch strings.TrimSpace(string(raw)) {
	case "", "null", "false", `"false"`, "0":
		return false
	default:
		return len(raw) > 0
	}
}

// CardHasUnbridged reports whether a card has parts the bridge cannot carry: an image it does not fetch,
// or a target that is not a web address. That is what decides whether the message has to say something was
// left out.
func CardHasUnbridged(card *Card) bool {
	if strings.EqualFold(card.Kind, "carousel") {
		if len(card.Items) == 0 {
			return true
		}
		for _, item := range card.Items {
			if len(item.Images) > 0 {
				return true
			}
			for _, l := range []CardLink{item.Header.Link, item.Item.Link} {
				if !l.Empty() && l.WebURL == "" {
					return true
				}
			}
			for _, b := range item.Buttons {
				if b.Link.Empty() || b.Link.WebURL == "" {
					return true
				}
			}
		}
	}
	if len(card.Images) > 0 || isAppScheme(card.Target) {
		return true
	}
	for _, l := range []CardLink{card.Link, card.Header.Link, card.Item.Link} {
		if !l.Empty() && l.WebURL == "" {
			return true
		}
	}
	for _, b := range card.Buttons {
		// A button with no web address is an action only KakaoTalk can take, whatever its label says: one
		// measured card has a button with no label at all and `TP:"addch2"` - "add this channel".
		if b.Link.Empty() || b.Link.WebURL == "" {
			return true
		}
	}
	return false
}

// isAppScheme recognises the two whole-card targets that are not web addresses: `http://bizmessage/3/…`
// (an alimtalk screen) and `http://katalk.…` (an in-app screen). Both are absolute URLs naming a host with
// no dot, which is how they differ from every web `DID` measured here (m.search.daum.net,
// accounts.kakao.com). A target that is not an absolute URL is not something a person can tap: a welcome
// message carried `profile_id=168415575`, which the client looks up rather than opens, and saying something
// was left out over that would be wrong.
func isAppScheme(target string) bool {
	if target == "" {
		return false
	}
	u, err := url.Parse(target)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return false
	}
	return !strings.Contains(u.Host, ".")
}
