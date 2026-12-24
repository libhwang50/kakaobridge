// SPDX-License-Identifier: AGPL-3.0-or-later

package loco

import "testing"

const syntheticCarousel = `{"P":{"TP":"Carousel","ME":"Synthetic carousel summary","SID":"plusfriend_message",` +
	`"DID":"https://example.com/messages/1"},"C":{"CTP":"Feed","CIL":[` +
	`{"HD":{"TD":{"T":"Synthetic heading","D":"Synthetic label"},"L":{"LPC":"https://example.com/heading"}},` +
	`"TI":{"TD":{"T":"Synthetic description","D":"Synthetic note"}},` +
	`"THL":[{"TH":{"THU":"https://cdn.example/card-1.jpg","W":800,"H":600},"L":{"LPC":"https://example.com/card-1"}}],` +
	`"BUL":[{"BU":{"T":"Open synthetic card","SR":"both","HL":false},"L":{"LPC":"https://example.com/card-1"}}]},` +
	`{"HD":{"TD":{"T":"Synthetic second heading"}},"TI":{"TD":{"T":"Synthetic second description"}},` +
	`"BUL":[{"BU":{"T":"Share","SR":"both"},"L":{"LCI":"kakaoplus://plusfriend/share/synthetic"}}]}]}}`

func TestCarouselItemsUseTheOrdinaryCardModel(t *testing.T) {
	card := mustCard(t, syntheticCarousel)
	if card.Kind != "Carousel" || len(card.Items) != 2 {
		t.Fatalf("carousel was not decoded: %+v", card)
	}
	first := card.Items[0]
	if first.Header.Text != "Synthetic heading" || first.Header.Note != "Synthetic label" ||
		first.Item.Text != "Synthetic description" || first.Item.Note != "Synthetic note" {
		t.Errorf("carousel text blocks changed: %+v", first)
	}
	if len(first.Images) != 1 || first.Images[0].Width != 800 || first.Images[0].Height != 600 ||
		first.Images[0].Link.WebURL != "https://example.com/card-1" {
		t.Errorf("carousel artwork changed: %+v", first.Images)
	}
	if len(first.Buttons) != 1 || first.Buttons[0].Label != "Open synthetic card" ||
		first.Buttons[0].Link.WebURL != "https://example.com/card-1" {
		t.Errorf("carousel buttons changed: %+v", first.Buttons)
	}
	if len(card.Items[1].Buttons) != 1 || len(card.Items[1].Buttons[0].Link.AppTargets) != 1 {
		t.Errorf("app-only carousel action was lost: %+v", card.Items[1].Buttons)
	}
	if !CardHasUnbridged(card) {
		t.Error("artwork and app-only actions must be named as omitted")
	}
}

func TestCarouselWithoutOmissionsDoesNotAskForMobile(t *testing.T) {
	card := mustCard(t, `{"P":{"TP":"Carousel","ME":"Synthetic summary"},"C":{"CTP":"Feed","CIL":[`+
		`{"HD":{"TD":{"T":"Synthetic heading"}},"TI":{"TD":{"T":"Synthetic description"}},`+
		`"BUL":[{"BU":{"T":"Open","SR":"both"},"L":{"LPC":"https://example.com/open"}}]}]}}`)
	if CardHasUnbridged(card) {
		t.Error("text and a web button cross completely")
	}
}

func TestCarouselRejectsUnverifiedShapes(t *testing.T) {
	for _, attachment := range []string{
		`{"P":{"TP":"Carousel"},"C":{"CTP":"Other","CIL":[{"HD":{"TD":{"T":"x"}}}]}}`,
		`{"P":{"TP":"Carousel"},"C":{"CTP":"Feed","CIL":[]}}`,
		`{"P":{"TP":"Carousel"},"C":{"CTP":"Feed","CIL":[{"HD":{"TD":{"T":"x","T":"y"}}}]}}`,
	} {
		card, ok := CardOf(chatLogWith(attachment))
		if !ok {
			t.Errorf("the surrounding card was lost: %s", attachment)
			continue
		}
		if len(card.Items) != 0 {
			t.Errorf("unverified carousel items were accepted: %s", attachment)
		}
		if !CardHasUnbridged(card) {
			t.Errorf("an unreadable carousel must not claim to cross completely: %s", attachment)
		}
	}
}
