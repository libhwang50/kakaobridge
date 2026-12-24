// SPDX-License-Identifier: AGPL-3.0-or-later

package kknet

import (
	"fmt"
	"strings"

	"maunium.net/go/mautrix/event"

	"github.com/libhwang50/kakaobridge/loco"
)

// channelFooter is what a card message says when it left something behind. Kakao's channels send
// interactive cards — buttons, image carousels, links — and there is no accepted Matrix proposal for
// interactive messages, so the bridge carries what a Matrix message can hold and names what it could not.
// KakaoTalk's own desktop client does the same thing with a "Please check on mobile." footer.
const channelFooter = "(this is a channel message, check on mobile client for interactions.)"

// channelContentOf turns a card message into Matrix content, and returns the card's own description of
// itself as extra content for the callers that can carry it.
//
// A card that is only text has nothing to add, so it keeps the old shape: the text plus the footer. Once
// the card has links, they go in as links — the label Kakao wrote, pointed at the address Kakao wrote —
// because that is what a card's button is, and every client can follow a link without a round trip to
// Kakao. A card whose targets are app screens, or whose button has no target at all, cannot be linked; it
// keeps the footer, which is the honest statement that something is missing, and its targets stay in the
// extra so a client that wants to act on them has them.
func channelContentOf(cl loco.ChatLog) (*event.MessageEventContent, map[string]any) {
	card, ok := loco.CardOf(cl)
	if !ok {
		return plainCardFallback(cl), nil
	}
	if strings.EqualFold(card.Kind, "carousel") && len(card.Items) > 0 {
		return carouselContentOf(cl, card)
	}

	type linkLine struct{ label, url string }
	var lines []linkLine
	seen := map[string]bool{}
	add := func(label, target string) {
		if target == "" {
			return
		}
		if label = strings.TrimSpace(label); label == "" {
			label = target
		}
		key := label + "\x00" + target
		if seen[key] {
			return
		}
		seen[key] = true
		lines = append(lines, linkLine{label, target})
	}
	// A card can name two destinations, and which one a tap follows depends on where you tap: the card's
	// body and its artwork follow the payload's own target (P.L / P.DID), while the header row and the
	// buttons go wherever they were told to. On a search-result card that is the difference between the
	// article the card is about and the search page that lists it - so both are linked, the card's own
	// destination first, and never twice.
	other := map[string]bool{}
	for _, l := range append([]loco.CardLink{card.Header.Link}, buttonLinks(card)...) {
		if l.WebURL != "" {
			other[l.WebURL] = true
		}
	}
	if card.Link.WebURL != "" && (card.Item.Text != "" || !other[card.Link.WebURL]) {
		add(card.Item.Text, card.Link.WebURL)
	}
	add(card.Header.Text, card.Header.Link.WebURL)
	// A card's images link too, but to the same place the card body does, and a bare image address as link
	// text is noise rather than a link a person would press. They stay in the card's description.
	for _, b := range card.Buttons {
		add(b.Label, b.Link.WebURL)
	}

	// Kakao repeats its words in several places on one card, and which place holds the whole of them is
	// not stable across senders: measured, `message`, `P.ME` and `C.TI.TD.T` carried the same 109-character
	// text for one notice and the same 13-character placeholder for another. So take the fullest of the
	// copies rather than trusting a field by name; a sender that puts a teaser in one place and the body in
	// another cannot then cut what the reader sees. The line under the title (`TD.D`) is deliberately not a
	// candidate: it is a label, an action's prompt, and - in one welcome message - the body, and nothing in
	// the card says which of those a given sender means. A body never arrives only there.
	text := strings.TrimSpace(cl.Text)
	if full := strings.TrimSpace(card.Text); len(full) > len(text) {
		text = full
	}
	footer := ""
	if loco.CardHasUnbridged(card) {
		footer = channelFooter
	}

	if len(lines) == 0 {
		// Nothing to link: text, plus the footer when the card had more than text in it.
		body := text
		if body == "" {
			if footer == "" {
				footer = channelFooter // a card with nothing in it at all still says what it was
			}
			return &event.MessageEventContent{MsgType: event.MsgNotice, Body: footer}, cardExtra(card)
		}
		if footer != "" {
			body += "\n\n" + footer
		}
		return &event.MessageEventContent{MsgType: event.MsgText, Body: body}, cardExtra(card)
	}

	// A client that ignores HTML still gets every link, as words.
	var plain []string
	if text != "" {
		plain = append(plain, text)
	}
	for _, l := range lines {
		plain = append(plain, fmt.Sprintf("%s: %s", l.label, l.url))
	}
	if footer != "" {
		plain = append(plain, footer)
	}
	var html []string
	if text != "" {
		html = append(html, strings.ReplaceAll(escapeHTML(text), "\n", "<br />"))
	}
	for _, l := range lines {
		html = append(html, fmt.Sprintf("<a href=\"%s\">%s</a>", escapeHTML(l.url), escapeHTML(l.label)))
	}
	if footer != "" {
		html = append(html, "<em>"+escapeHTML(footer)+"</em>")
	}
	content := &event.MessageEventContent{
		MsgType:       event.MsgText,
		Body:          strings.Join(plain, "\n"),
		Format:        event.FormatHTML,
		FormattedBody: strings.Join(html, "<br />"),
	}
	return content, cardExtra(card)
}

// buttonLinks is what a card's buttons point at, in order.
func buttonLinks(card *loco.Card) []loco.CardLink {
	var out []loco.CardLink
	for _, b := range card.Buttons {
		out = append(out, b.Link)
	}
	return out
}

// plainCardFallback is the old shape, for a channel-typed message whose attachment is not a card this
// package understands: keep the text, say what is missing.
func plainCardFallback(cl loco.ChatLog) *event.MessageEventContent {
	body := strings.TrimSpace(cl.Text)
	if body == "" {
		return &event.MessageEventContent{MsgType: event.MsgNotice, Body: channelFooter}
	}
	return &event.MessageEventContent{MsgType: event.MsgText, Body: body + "\n\n" + channelFooter}
}

// cardExtra keeps what a Kakao card actually is next to the message it became. A link is only part of a
// card: which system sent it, where the card itself goes (for Kakao's own notices that is an in-app screen
// with no web address), and which buttons exist with no web target behind them. A client that wants to do
// more with a card — or a future bridge that can send an action back — needs those, and nothing here is
// invented: it is the card's own fields under this bridge's key.
func cardExtra(card *loco.Card) map[string]any {
	out := map[string]any{}
	if card.Kind != "" {
		out["kind"] = card.Kind
	}
	if card.Source != "" {
		out["source"] = card.Source
	}
	if card.Feature != "" {
		out["feature"] = card.Feature
	}
	if card.Target != "" {
		out["target"] = card.Target
	}
	if !card.Link.Empty() {
		out["link"] = cardLinkExtra(card.Link)
	}
	for key, value := range cardDetailsExtra(card) {
		out[key] = value
	}
	if len(card.Items) > 0 {
		items := make([]any, 0, len(card.Items))
		for i := range card.Items {
			items = append(items, cardDetailsExtra(&card.Items[i]))
		}
		out["items"] = items
	}
	if len(out) == 0 {
		return nil
	}
	return map[string]any{"xyz.kakao.card": out}
}

// cardDetailsExtra describes the pressable and textual parts of one card or
// carousel item without inventing an action for an app-only target.
func cardDetailsExtra(card *loco.Card) map[string]any {
	out := map[string]any{}
	if m := cardItemExtra(card.Item); len(m) > 0 {
		out["item"] = m
	}
	if m := cardItemExtra(card.Header); len(m) > 0 {
		out["header"] = m
	}
	if buttons := cardButtonsExtra(card.Buttons); len(buttons) > 0 {
		out["buttons"] = buttons
	}
	if images := cardImagesExtra(card.Images); len(images) > 0 {
		out["images"] = images
	}
	return out
}

func cardLinkExtra(l loco.CardLink) map[string]any {
	m := map[string]any{}
	if l.WebURL != "" {
		m["url"] = l.WebURL
	}
	if len(l.AppTargets) > 0 {
		m["app"] = l.AppTargets
	}
	if l.ActionKind != "" {
		m["action_kind"] = l.ActionKind
	}
	return m
}

func cardItemExtra(i loco.CardItem) map[string]any {
	m := map[string]any{}
	if i.Text != "" {
		m["text"] = i.Text
	}
	if i.Note != "" {
		m["note"] = i.Note // `TD.D`: a label, action prompt, or body - kept as it came
	}
	if l := cardLinkExtra(i.Link); len(l) > 0 {
		m["link"] = l
	}
	return m
}

func cardButtonsExtra(buttons []loco.CardButton) []any {
	var out []any
	for _, b := range buttons {
		m := map[string]any{"label": b.Label}
		if b.Action != "" {
			m["action"] = b.Action
		}
		if b.ShowsTo != "" {
			m["shows_to"] = b.ShowsTo
		}
		if b.Primary {
			m["primary"] = true
		}
		if l := cardLinkExtra(b.Link); len(l) > 0 {
			m["link"] = l
		}
		out = append(out, m)
	}
	return out
}

func cardImagesExtra(images []loco.CardImage) []any {
	var out []any
	for _, i := range images {
		m := map[string]any{"url": i.URL}
		if i.Width > 0 && i.Height > 0 {
			m["size"] = []int{i.Width, i.Height}
		}
		out = append(out, m)
	}
	return out
}
