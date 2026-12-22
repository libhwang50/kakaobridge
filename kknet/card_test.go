// SPDX-License-Identifier: AGPL-3.0-or-later

package kknet

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"maunium.net/go/mautrix/event"

	"github.com/libhwang50/kakaobridge/loco"
)

// The card fixtures are the measured shapes with the words and addresses replaced; the Go side of reading
// them is tested in loco/card_test.go, and this file is about what a Matrix event ends up looking like.

const searchCardJSON = `{"P":{"TP":"feed","ME":"#example 검색","SID":"sharp",` +
	`"DID":"https://m.search.example/kakao?w=tot","RF":"sharp_search",` +
	`"L":{"LPC":"https://m.search.example/kakao?q=example","LMO":"https://m.search.example/kakao?q=example"}},` +
	`"C":{"HD":{"TD":{"T":"example"},"L":{"LPC":"https://m.search.example/kakao?q=example"}},` +
	`"THL":[{"TH":{"THU":"https://cdn.example/thumb1.jpg","W":400,"H":400},` +
	`"L":{"LPC":"https://m.search.example/kakao?q=example&img=1"}}],` +
	`"BUL":[{"BU":{"T":"결과 더보기","SR":"both","TP":"more","HL":false}}]}}`

const noticeWithLinkJSON = `{"P":{"TP":"basic","ME":"배송이 완료되었습니다","SID":"plusfriend_alimtalk"},` +
	`"C":{"BUL":[{"BU":{"T":"확인하기","TP":"more"},"L":{"LPC":"https://shop.example/order"}}]}}`

const appActionCardJSON = `{"P":{"TP":"Feed","ME":"계정 확인","SID":"talkserver","DID":"http://katalk.account"},` +
	`"C":{"BUL":[{"BU":{"T":"확인하기"},"L":{"LCA":"kakaotalk://account"}}]}}`

const welcomeCardJSON = `{"P":{"TP":"Feed","ME":"채널을 추가해 주셔서 감사합니다.",` +
	`"SID":"plusfriend_welcome_message","DID":"profile_id=168415575"},` +
	`"C":{"TI":{"TD":{"T":"","D":"채널을 추가해 주셔서 감사합니다.\n앞으로 다양한 소식을 받으실 수 있습니다."}}}}`

// A measured notice: a body, a button that links out, and a button with no label whose action is to add
// the channel.
const addChannelCardJSON = `{"P":{"TP":"basic","ME":"개인정보 이용 내역 안내","SID":"plusfriend_alimtalk",` +
	`"DID":"http://bizmessage/15/2"},"C":{"TI":{"FT":true,"TD":{"T":"개인정보 이용 내역 안내",` +
	`"D":"채널 추가하고 이 채널의 마케팅 메시지 등을 카카오톡으로 받기"}},` +
	`"BUL":[{"BU":{"TP":"addch2","HL":true}},` +
	`{"BU":{"T":"자세히 보기","SR":"receiver"},` +
	`"L":{"LMO":"https://shop.example/privacy","LPC":"https://shop.example/privacy"}}]}}`

// A measured search card that names two places: the article it is about, and the search page its header
// and its button go to.
const twoDestinationsJSON = `{"P":{"TP":"feed","ME":"#arcaea 검색","SID":"sharp","RF":"sharp_search",` +
	`"DID":"https://wiki.example/w/Arcaea","L":{"LPC":"https://wiki.example/w/Arcaea"}},` +
	`"C":{"HD":{"TD":{"T":"arcaea"},"L":{"LPC":"https://search.example/kakao?q=arcaea"}},` +
	`"IMT":{"TD":{"T":"Arcaea - 위키","D":"웹문서"}},` +
	`"THL":[{"TH":{"THU":"https://cdn.example/a.jpg","W":160,"H":80},"L":{"LPC":"https://wiki.example/w/Arcaea"}}],` +
	`"BUL":[{"BU":{"T":"결과 더보기","SR":"both","TP":"more"},"L":{"LPC":"https://search.example/kakao?q=arcaea"}}]}}`

// cardMessage builds the log a card arrives in. Measured, the log's own text and the card's `P.ME` are the
// same string, so the helper reads its text from the fixture instead of inventing one.
func cardMessage(attachment string) loco.ChatLog {
	var doc struct {
		P struct {
			ME string `json:"ME"`
		} `json:"P"`
	}
	if err := json.Unmarshal([]byte(attachment), &doc); err != nil {
		panic(err)
	}
	return loco.ChatLog{Type: loco.MsgAlimtalk, Text: doc.P.ME, Attachment: attachment}
}

func TestACardCrossesAsItsTextAndItsLinks(t *testing.T) {
	content, extra := channelContentOf(cardMessage(searchCardJSON))
	if content.MsgType != event.MsgText {
		t.Errorf("a card is still a message: %s", content.MsgType)
	}
	if content.Format != event.FormatHTML {
		t.Fatalf("links mean HTML: %+v", content)
	}
	for want, what := range map[string]string{
		`<a href="https://m.search.example/kakao?q=example">example</a>`: "the header links, as the card does",
	} {
		if !strings.Contains(content.FormattedBody, want) {
			t.Errorf("%s: want %s, got %s", what, want, content.FormattedBody)
		}
	}
	if strings.Contains(content.FormattedBody, "thumb1.jpg") {
		t.Errorf("a card's artwork is not a link a person would press: %s", content.FormattedBody)
	}
	// A client that ignores HTML still gets every address, as words.
	for want := range map[string]string{
		"#example 검색": "the sender's own line comes first",
		"example: https://m.search.example/kakao?q=example": "the header's address is readable",
	} {
		if !strings.Contains(content.Body, want) {
			t.Errorf("plain body missing %q: %q", want, content.Body)
		}
	}
	// A button with no target and images we do not fetch: the message says something is missing.
	if !strings.Contains(content.Body, channelFooter) {
		t.Errorf("this card did not arrive whole, and must not claim it did: %q", content.Body)
	}
	if !strings.Contains(content.FormattedBody, channelFooter) {
		t.Error("the note belongs in the HTML too")
	}
	if extra == nil {
		t.Fatal("the card's own description must travel with it")
	}
}

func TestACardThatArrivesWholeDoesNotApologise(t *testing.T) {
	content, _ := channelContentOf(cardMessage(noticeWithLinkJSON))
	if strings.Contains(content.Body, channelFooter) {
		t.Errorf("every part of this card crossed, so the note would be false: %q", content.Body)
	}
	if !strings.Contains(content.FormattedBody, `<a href="https://shop.example/order">확인하기</a>`) {
		t.Errorf("the button's label points at the button's address: %s", content.FormattedBody)
	}
	if !strings.HasPrefix(content.Body, "배송이 완료되었습니다") {
		t.Errorf("the notice's text comes first: %q", content.Body)
	}
}

func TestAnActionOnlyKakaoTalkCanTakeIsNamedAndNotInvented(t *testing.T) {
	content, extra := channelContentOf(cardMessage(appActionCardJSON))
	if content.Format != "" {
		t.Errorf("there is no link to make, so there is no HTML: %+v", content)
	}
	if !strings.Contains(content.Body, "계정 확인") || !strings.Contains(content.Body, channelFooter) {
		t.Errorf("the text crosses and the message says the action is elsewhere: %q", content.Body)
	}
	if strings.Contains(content.Body, "kakaotalk://account") {
		t.Errorf("an app destination is not an address a client can open, so it does not go in the text: %q", content.Body)
	}
	card := extraOf(t, extra)
	buttons, ok := card["buttons"].([]any)
	if !ok || len(buttons) != 1 {
		t.Fatalf("the button must be described in the extra: %+v", card)
	}
	btn := buttons[0].(map[string]any)
	app, ok := btn["link"].(map[string]any)["app"].([]string)
	if !ok || len(app) != 1 || app[0] != "kakaotalk://account" {
		t.Errorf("its app destination is kept as it came: %+v", btn)
	}
	if card["target"] != "http://katalk.account" {
		t.Errorf("the card's own target is kept too: %+v", card)
	}
}

func TestTheCardSaysWhichCardItIs(t *testing.T) {
	_, extra := channelContentOf(cardMessage(searchCardJSON))
	card := extraOf(t, extra)
	if card["kind"] != "feed" || card["source"] != "sharp" || card["feature"] != "sharp_search" {
		t.Errorf("who sent a card is part of the message: %+v", card)
	}
	if card["target"] != "https://m.search.example/kakao?w=tot" {
		t.Errorf("the whole-card address is kept: %+v", card)
	}
	images, ok := card["images"].([]any)
	if !ok || len(images) != 1 {
		t.Fatalf("the artwork we did not fetch is at least named: %+v", card)
	}
	img, ok := images[0].(map[string]any)
	if !ok || img["url"] != "https://cdn.example/thumb1.jpg" {
		t.Errorf("named and addressed, since the text does not show it: %+v", img)
	}
	if img["size"] == nil {
		t.Errorf("its size came with the card, so it is kept: %+v", img)
	}
}

func TestTheThingACardIsAboutComesBeforeTheThingThatListedIt(t *testing.T) {
	content, extra := channelContentOf(cardMessage(twoDestinationsJSON))
	article := `<a href="https://wiki.example/w/Arcaea">Arcaea - 위키</a>`
	search := `<a href="https://search.example/kakao?q=arcaea">결과 더보기</a>`
	for _, want := range []string{article, search} {
		if !strings.Contains(content.FormattedBody, want) {
			t.Errorf("missing %s in %s", want, content.FormattedBody)
		}
		if !strings.Contains(content.Body, strings.SplitN(strings.SplitN(want, ">", 2)[1], "</a>", 2)[0]+": ") {
			t.Errorf("a client that ignores HTML must get it too: %q", content.Body)
		}
	}
	if strings.Index(content.FormattedBody, article) > strings.Index(content.FormattedBody, search) {
		t.Errorf("the card is about the article, so that link comes first: %s", content.FormattedBody)
	}
	// The artwork follows the same destination as the card body; it must not become a second link.
	if n := strings.Count(content.FormattedBody, "wiki.example"); n != 1 {
		t.Errorf("one link to the article, got %d: %s", n, content.FormattedBody)
	}
	card := extraOf(t, extra)
	if item, ok := card["item"].(map[string]any); !ok || item["text"] != "Arcaea - 위키" || item["note"] != "웹문서" {
		t.Errorf("what the card is about, and what the sender called it: %+v", card)
	}
	if header, ok := card["header"].(map[string]any); !ok || header["text"] != "arcaea" {
		t.Errorf("the header row is a separate thing with its own address: %+v", card)
	}
}

func TestTheFullestCopyOfTheWordsIsTheOneSent(t *testing.T) {
	// Measured: the same words sit in `message`, `P.ME` and the card's title block. They are not
	// guaranteed to be the same length, so the fullest one wins rather than a field chosen by name.
	full := "전체 본문입니다. 개인정보 보호법에 따라 연 1회 안내를 보내드립니다."
	teaser := "짧은 예고"
	cases := []struct{ name, logText, cardText string }{
		{"the body is only on the card", teaser, full},
		{"the body is only on the log", full, teaser},
	}
	for _, c := range cases {
		content, _ := channelContentOf(loco.ChatLog{Type: loco.MsgAlimtalk, Text: c.logText,
			Attachment: `{"P":{"TP":"basic","ME":"` + c.cardText + `","SID":"x"},"C":{}}`})
		if !strings.HasPrefix(content.Body, full) {
			t.Errorf("%s: want the whole body, got %q", c.name, content.Body)
		}
	}
}

func TestAnActionOnlyKakaoTalkCanTakeIsSaidToBeThere(t *testing.T) {
	content, extra := channelContentOf(cardMessage(addChannelCardJSON))
	if !strings.Contains(content.FormattedBody, `<a href="https://shop.example/privacy">자세히 보기</a>`) {
		t.Errorf("the button that does link out must still link: %s", content.FormattedBody)
	}
	if !strings.Contains(content.Body, channelFooter) {
		t.Errorf("an add-channel button cannot be followed from here: %q", content.Body)
	}
	card := extraOf(t, extra)
	btns, ok := card["buttons"].([]any)
	if !ok || len(btns) != 2 {
		t.Fatalf("both buttons are described: %+v", card)
	}
	first := btns[0].(map[string]any)
	if first["action"] != "addch2" || !eq(first["primary"], true) {
		t.Errorf("the one with no label is known by its action: %+v", first)
	}
	item, ok := card["item"].(map[string]any)
	if !ok || item["note"] == "" {
		t.Errorf("the card's own prompt for that action is kept: %+v", card)
	}
}

// A welcome message after a channel was added: text only, with a reference for a target. Nothing of it is
// left behind, so it must not apologise.
func TestACardWithNothingToTapSaysNothingWasLeftOut(t *testing.T) {
	content, extra := channelContentOf(loco.ChatLog{Type: loco.MsgPlus, Text: "채널을 추가해 주셔서 감사합니다.",
		Attachment: welcomeCardJSON})
	if strings.Contains(content.Body, channelFooter) {
		t.Errorf("there was no button, no link and no image: %q", content.Body)
	}
	if !strings.HasPrefix(content.Body, "채널을 추가해 주셔서 감사합니다.") {
		t.Errorf("the words cross: %q", content.Body)
	}
	card := extraOf(t, extra)
	if card["target"] != "profile_id=168415575" {
		t.Errorf("the reference is kept: %+v", card)
	}
	item, ok := card["item"].(map[string]any)
	if !ok || item["note"] == "" {
		t.Errorf("so are the words written under the missing title: %+v", card)
	}
}

func eq(a, b any) bool { return fmt.Sprint(a) == fmt.Sprint(b) }

func extraOf(t *testing.T, extra map[string]any) map[string]any {
	t.Helper()
	if extra == nil {
		t.Fatal("a card message carries its card's description")
	}
	card, ok := extra["xyz.kakao.card"].(map[string]any)
	if !ok {
		t.Fatalf("the card is under this bridge's own key: %+v", extra)
	}
	return card
}
