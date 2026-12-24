// SPDX-License-Identifier: AGPL-3.0-or-later

package kknet

import (
	"fmt"
	"strings"

	"maunium.net/go/mautrix/event"

	"github.com/libhwang50/kakaobridge/loco"
)

// carouselContentOf renders each C.CIL entry in order. Artwork and app-only
// actions stay in xyz.kakao.card; web buttons and headers become ordinary
// Matrix links, with a plain-text fallback for clients that ignore HTML.
func carouselContentOf(cl loco.ChatLog, card *loco.Card) (*event.MessageEventContent, map[string]any) {
	text := strings.TrimSpace(cl.Text)
	if full := strings.TrimSpace(card.Text); len(full) > len(text) {
		text = full
	}
	var plain, html []string
	addText := func(value string, strong bool) {
		value = strings.TrimSpace(value)
		if value == "" {
			return
		}
		plain = append(plain, value)
		escaped := strings.ReplaceAll(escapeHTML(value), "\n", "<br />")
		if strong {
			escaped = "<strong>" + escaped + "</strong>"
		}
		html = append(html, escaped)
	}
	seen := map[string]bool{}
	addLink := func(label, target string) {
		if target == "" {
			return
		}
		label = strings.TrimSpace(label)
		if label == "" {
			label = target
		}
		key := label + "\x00" + target
		if seen[key] {
			return
		}
		seen[key] = true
		plain = append(plain, fmt.Sprintf("%s: %s", label, target))
		html = append(html, fmt.Sprintf("<a href=\"%s\">%s</a>", escapeHTML(target), escapeHTML(label)))
	}
	addText(text, false)
	for i, item := range card.Items {
		heading := item.Header.Text
		description := item.Item.Text
		if heading == "" {
			heading, description = description, ""
		}
		title := fmt.Sprintf("%d/%d", i+1, len(card.Items))
		if heading != "" {
			title += " · " + heading
		}
		addText(title, true)
		addText(description, false)
		addLink(heading, item.Header.Link.WebURL)
		for _, button := range item.Buttons {
			addLink(button.Label, button.Link.WebURL)
		}
	}
	if loco.CardHasUnbridged(card) {
		addText(channelFooter, false)
		plain[len(plain)-1] = channelFooter
		html[len(html)-1] = "<em>" + escapeHTML(channelFooter) + "</em>"
	}
	content := &event.MessageEventContent{
		MsgType:       event.MsgText,
		Body:          strings.Join(plain, "\n"),
		Format:        event.FormatHTML,
		FormattedBody: strings.Join(html, "<br />"),
	}
	return content, cardExtra(card)
}
