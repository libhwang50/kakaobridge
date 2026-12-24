// SPDX-License-Identifier: AGPL-3.0-or-later

package kknet

import (
	"strings"
	"testing"

	"maunium.net/go/mautrix/event"
)

const carouselJSON = `{"P":{"TP":"Carousel","ME":"Synthetic carousel summary","SID":"plusfriend_message",` +
	`"DID":"https://example.com/messages/1"},"C":{"CTP":"Feed","CIL":[` +
	`{"HD":{"TD":{"T":"Synthetic heading","D":"Synthetic label"},"L":{"LPC":"https://example.com/heading"}},` +
	`"TI":{"TD":{"T":"Synthetic description","D":"Synthetic note"}},` +
	`"THL":[{"TH":{"THU":"https://cdn.example/card-1.jpg","W":800,"H":600},"L":{"LPC":"https://example.com/card-1"}}],` +
	`"BUL":[{"BU":{"T":"Open synthetic card","SR":"both","HL":false},"L":{"LPC":"https://example.com/card-1"}}]},` +
	`{"HD":{"TD":{"T":"Synthetic second heading"}},"TI":{"TD":{"T":"Synthetic second description"}},` +
	`"BUL":[{"BU":{"T":"Share","SR":"both"},"L":{"LCI":"kakaoplus://plusfriend/share/synthetic"}}]}]}}`

func TestCarouselCrossesAsOrderedTextLinksAndMetadata(t *testing.T) {
	content, extra := channelContentOf(cardMessage(carouselJSON))
	if content.MsgType != event.MsgText || content.Format != event.FormatHTML {
		t.Fatalf("carousel did not become a rich message: %+v", content)
	}
	for _, want := range []string{
		"Synthetic carousel summary", "1/2 · Synthetic heading", "Synthetic description",
		"2/2 · Synthetic second heading", "Synthetic second description", channelFooter,
	} {
		if !strings.Contains(content.Body, want) {
			t.Errorf("plain carousel body missing %q: %s", want, content.Body)
		}
	}
	for _, want := range []string{
		"<strong>1/2 · Synthetic heading</strong>",
		`<a href="https://example.com/card-1">Open synthetic card</a>`,
		"<em>" + channelFooter + "</em>",
	} {
		if !strings.Contains(content.FormattedBody, want) {
			t.Errorf("HTML carousel body missing %q: %s", want, content.FormattedBody)
		}
	}
	card := extraOf(t, extra)
	items, ok := card["items"].([]any)
	if !ok || len(items) != 2 {
		t.Fatalf("carousel items were not retained: %+v", card)
	}
	first := items[0].(map[string]any)
	if first["header"].(map[string]any)["note"] != "Synthetic label" ||
		first["item"].(map[string]any)["note"] != "Synthetic note" {
		t.Errorf("carousel item text metadata changed: %+v", first)
	}
	if images := first["images"].([]any); len(images) != 1 || images[0].(map[string]any)["url"] != "https://cdn.example/card-1.jpg" {
		t.Errorf("carousel artwork metadata changed: %+v", first)
	}
	second := items[1].(map[string]any)
	button := second["buttons"].([]any)[0].(map[string]any)
	if app := button["link"].(map[string]any)["app"].([]string); len(app) != 1 || app[0] != "kakaoplus://plusfriend/share/synthetic" {
		t.Errorf("app-only carousel action changed: %+v", second)
	}
}

func TestCarouselWithOnlyWebActionsDoesNotApologise(t *testing.T) {
	content, _ := channelContentOf(cardMessage(`{"P":{"TP":"Carousel","ME":"Synthetic summary"},"C":{"CTP":"Feed","CIL":[` +
		`{"HD":{"TD":{"T":"Synthetic heading"}},"TI":{"TD":{"T":"Synthetic description"}},` +
		`"BUL":[{"BU":{"T":"Open","SR":"both"},"L":{"LPC":"https://example.com/open"}}]}]}}`))
	if strings.Contains(content.Body, channelFooter) {
		t.Errorf("a text-only carousel with a web button crossed completely: %s", content.Body)
	}
}

func TestUnreadableCarouselKeepsTheMobileFooter(t *testing.T) {
	content, _ := channelContentOf(cardMessage(`{"P":{"TP":"Carousel","ME":"Synthetic summary"},"C":{"CTP":"Feed","CIL":[]}}`))
	if !strings.Contains(content.Body, channelFooter) {
		t.Errorf("an unreadable carousel must not claim to cross completely: %s", content.Body)
	}
}
