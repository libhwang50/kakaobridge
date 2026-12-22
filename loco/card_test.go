// SPDX-License-Identifier: AGPL-3.0-or-later

package loco

import "testing"

// The shapes here are the ones measured on three kinds of card (docs/protocol-notes.md §8b), with the
// words and addresses replaced. What a card *can* look like is not a guess: a header link, an image link,
// a button with a label and no target, a web target with and without LAT, and an app-scheme card target.

const hashtagCard = `{"P":{"TP":"feed","ME":"#example 검색","SID":"sharp","DID":"https://m.search.example/kakao?w=tot",` +
	`"RF":"sharp_search","L":{"LCA":"","LCI":"","LPC":"https://m.search.example/kakao?q=example",` +
	`"LMO":"https://m.search.example/kakao?q=example","LA":"","LI":""}},` +
	`"C":{"HD":{"TD":{"T":"example"},"L":{"LPC":"https://m.search.example/kakao?q=example"},` +
	`"ICO":"https://cdn.example/ico.png","TOP":true},"TI":{"FT":false,"TD":{"T":"example"}},` +
	`"THL":[{"TH":{"THU":"https://cdn.example/thumb1.jpg","W":400,"H":400,"LI":false},` +
	`"L":{"LPC":"https://m.search.example/kakao?q=example&img=1"}}],` +
	`"BUL":[{"BU":{"T":"결과 더보기","SR":"both","TP":"more","HL":false}}]}}`

const alimtalkCard = `{"P":{"TP":"basic","ME":"주문이 도착했습니다","SID":"plusfriend_alimtalk",` +
	`"DID":"http://bizmessage/3/20260101-1"},"C":{"TI":{"FT":true,"TD":{"T":"주문이 도착했습니다","D":""}},` +
	`"BUL":[{"BU":{"T":"확인하기","SR":"receiver"},"L":{"LPC":"https://shop.example/order",` +
	`"LMO":"https://shop.example/order","LAT":"web"}}]}}`

const accountCard = `{"P":{"TP":"Feed","ME":"계정 알림","SID":"capri_1","DID":"https://accounts.example.com/web/account"},` +
	`"C":{"THL":[{"TH":{"THU":"https://cdn.example/a.png","W":100,"H":100}}],` +
	`"BUL":[{"BU":{"T":"이용 현황 확인","SR":"both","HL":true},` +
	`"L":{"LPC":"https://accounts.example.com/web/account","LMO":"https://accounts.example.com/web/account"}}]}}`

// A card of nothing but a line of text and one web button: every part of it crosses.
const wholeCard = `{"P":{"TP":"basic","ME":"배송이 완료되었습니다","SID":"plusfriend_alimtalk"},` +
	`"C":{"BUL":[{"BU":{"T":"확인하기","TP":"more"},"L":{"LPC":"https://shop.example/order"}}]}}`

func chatLogWith(attachment string) ChatLog {
	return ChatLog{Type: MsgAlimtalk, Text: "#example 검색", Attachment: attachment}
}

func TestACardIsReadAsHeaderImagesAndButtons(t *testing.T) {
	card, ok := CardOf(chatLogWith(hashtagCard))
	if !ok {
		t.Fatal("a hashtag-search card is a card")
	}
	if card.Kind != "feed" || card.Source != "sharp" || card.Feature != "sharp_search" {
		t.Errorf("who made the card is part of it: %+v", card)
	}
	if card.Title != "example" {
		t.Errorf("the header text is the title: %q", card.Title)
	}
	if card.Link.WebURL != "https://m.search.example/kakao?q=example" {
		t.Errorf("the header's own link is the card's link: %+v", card.Link)
	}
	if len(card.Images) != 1 || card.Images[0].Width != 400 || card.Images[0].Link.WebURL == "" {
		t.Errorf("a card image carries its own link: %+v", card.Images)
	}
	if len(card.Buttons) != 1 || card.Buttons[0].Label != "결과 더보기" || card.Buttons[0].Action != "more" {
		t.Fatalf("the button list is the button list: %+v", card.Buttons)
	}
	if !card.Buttons[0].Link.Empty() {
		t.Errorf("this card's button has no target, and that must not become an empty link: %+v", card.Buttons[0].Link)
	}
	// An image, and a button with no target at all: this card is not fully expressible in Matrix.
	if !CardHasUnbridged(card) {
		t.Error("the message must say something was left out")
	}
}

func TestAWebAddressIsKnownWithoutTheHintThatSaysItIsOne(t *testing.T) {
	// The alimtalk card names LAT:"web" beside its URLs; the account card carries the same kind of URL
	// with no LAT at all. Only the fields can be trusted.
	for name, fixture := range map[string]string{"with LAT": alimtalkCard, "without LAT": accountCard} {
		card, ok := CardOf(chatLogWith(fixture))
		if !ok {
			t.Fatalf("%s: that is a card", name)
		}
		if len(card.Buttons) != 1 || card.Buttons[0].Link.WebURL == "" {
			t.Errorf("%s: the button's address must be found: %+v", name, card.Buttons)
		}
	}
	if card, _ := CardOf(chatLogWith(alimtalkCard)); card.Buttons[0].Link.ActionKind != "web" {
		t.Error("the hint is still worth keeping")
	}
	if card, _ := CardOf(chatLogWith(alimtalkCard)); card.Buttons[0].ShowsTo != "receiver" {
		t.Errorf("which surface shows a button is measured, so keep it: %+v", card.Buttons[0])
	}
	if card, _ := CardOf(chatLogWith(accountCard)); !card.Buttons[0].Primary {
		t.Error("the highlighted button is the highlighted one")
	}
}

func TestACardThatOnlyKakaoTalkCanOpenSaysSo(t *testing.T) {
	card, ok := CardOf(chatLogWith(alimtalkCard))
	if !ok {
		t.Fatal("an alimtalk card is a card")
	}
	if card.Target != "http://bizmessage/3/20260101-1" {
		t.Errorf("the card's own target is kept as it came: %q", card.Target)
	}
	if !CardHasUnbridged(card) {
		t.Error("tapping the card opens an in-app screen, which Matrix cannot do")
	}
	if CardHasUnbridged(mustCard(t, wholeCard)) {
		t.Error("a card with text and one web button has nothing left out")
	}
}

func TestAppTargetsAreKeptApartFromWebAddresses(t *testing.T) {
	card, ok := CardOf(chatLogWith(`{"P":{"TP":"feed","SID":"talkserver","DID":"http://katalk.account",` +
		`"ME":"계정"},"C":{"BUL":[{"BU":{"T":"확인"},"L":{"LCA":"kakaotalk://account","LCI":"kakaotalk://account"}}]}}`))
	if !ok {
		t.Fatal("that is a card")
	}
	b := card.Buttons[0]
	if b.Link.WebURL != "" {
		t.Errorf("an app destination is not a web address: %q", b.Link.WebURL)
	}
	if len(b.Link.AppTargets) != 2 {
		t.Errorf("it is still information: %+v", b.Link)
	}
	if !CardHasUnbridged(card) {
		t.Error("the message has to say the action is elsewhere")
	}
}

func TestAMediaAttachmentIsNotReadAsACard(t *testing.T) {
	for _, fixture := range []string{
		`{}`,
		``,
		`{"w":100,"h":80,"url":"https://talk.kakaocdn.net/dna/a.jpg?credential=c&expires=1700000000","mt":"image/jpeg"}`,
		`not json`,
		`{"P":{"VA":"9.5.0"}}`, // a payload envelope with nothing in it that this package reads
	} {
		if card, ok := CardOf(chatLogWith(fixture)); ok {
			t.Errorf("%q is not a card, got %+v", fixture, card)
		}
	}
}

// One of the measured search cards, with the point of it kept: the card is about an article, and its
// header and its button both go to the search page that listed it.
const twoDestinationsCard = `{"P":{"TP":"feed","ME":"#arcaea 검색","SID":"sharp","RF":"sharp_search",` +
	`"DID":"https://wiki.example/w/Arcaea",` +
	`"L":{"LCA":"","LCI":"","LPC":"https://wiki.example/w/Arcaea","LMO":"https://wiki.example/w/Arcaea","LA":"","LI":""}},` +
	`"C":{"HD":{"TD":{"T":"arcaea","D":""},"L":{"LPC":"https://search.example/kakao?q=arcaea"}},` +
	`"IMT":{"TD":{"T":"Arcaea - 위키","D":"웹문서"}},` +
	`"THL":[{"TH":{"THU":"https://cdn.example/a.jpg","W":160,"H":80},` +
	`"L":{"LPC":"https://wiki.example/w/Arcaea"}}],` +
	`"BUL":[{"BU":{"T":"결과 더보기","SR":"both","TP":"more"},` +
	`"L":{"LPC":"https://search.example/kakao?q=arcaea"}}]}}`

func TestACardCanNameTwoDestinationsAndTheItemCarriesNoLink(t *testing.T) {
	card := mustCard(t, twoDestinationsCard)
	if card.Item.Text != "Arcaea - 위키" || card.Item.Note != "웹문서" {
		t.Errorf("the item block names what the card is about and what kind of thing it is: %+v", card.Item)
	}
	if !card.Item.Link.Empty() {
		t.Errorf("a search result has no link of its own; the card body is the link: %+v", card.Item.Link)
	}
	if card.Link.WebURL != "https://wiki.example/w/Arcaea" || card.Target != "https://wiki.example/w/Arcaea" {
		t.Errorf("the payload's own destination is the article: %+v", card.Link)
	}
	if card.Header.Text != "arcaea" || card.Header.Link.WebURL != "https://search.example/kakao?q=arcaea" {
		t.Errorf("the header goes to the search page, which is a different place: %+v", card.Header)
	}
	if card.Title != "Arcaea - 위키" {
		t.Errorf("what a person would call this card is the item, not the search term: %q", card.Title)
	}
	if card.Images[0].Link.WebURL != "https://wiki.example/w/Arcaea" {
		t.Error("the artwork follows the payload, and says so")
	}
}

// A measured alimtalk whose body was never sent: every place the words could be says only this, and the
// template is named instead (ka, P.SDID, P.VENDOR).
const placeholderCard = `{"ka":"p.5.7","P":{"TP":"basic","ME":"모바일에서 확인해주세요.",` +
	`"SID":"plusfriend_alimtalk","DID":"http://bizmessage/15/20261219-1","PC":true,"SE":true,"L":{},` +
	`"SDID":"V1_A_T2545101_0_0","ALMH":{"T":"알림톡 도착","BGC":"FEE500"}},` +
	`"C":{"TI":{"TD":{"T":"모바일에서 확인해주세요."}}}}`

// The same vendor's card when the body *is* sent, plus a button that has no label and an action of its own.
const bodyWithAddChannelCard = `{"P":{"TP":"basic","ME":"개인정보 이용 내역 안내","SID":"plusfriend_alimtalk",` +
	`"DID":"http://bizmessage/15/2"},"C":{"TI":{"FT":true,"TD":{"T":"개인정보 이용 내역 안내",` +
	`"D":"채널 추가하고 이 채널의 마케팅 메시지 등을 카카오톡으로 받기"}},` +
	`"BUL":[{"BU":{"TP":"addch2","HL":true}},` +
	`{"BU":{"T":"자세히 보기","SR":"receiver"},` +
	`"L":{"LMO":"https://shop.example/privacy","LPC":"https://shop.example/privacy"}}]}}`

func TestACardWithNoWordsOfItsOwnIsStillACard(t *testing.T) {
	card := mustCard(t, placeholderCard)
	if card.Text != "모바일에서 확인해주세요." {
		t.Errorf("the placeholder is what was sent, and it is the text: %q", card.Text)
	}
	if len(card.Buttons) != 0 || len(card.Images) != 0 || !card.Link.Empty() {
		t.Errorf("there is nothing else in it: %+v", card)
	}
	if !CardHasUnbridged(card) {
		t.Error("the card's own target is an in-app screen, so something is left out")
	}
}

func TestAButtonThatOnlyKakaoTalkCanTakeIsNotInvisible(t *testing.T) {
	card := mustCard(t, bodyWithAddChannelCard)
	if len(card.Buttons) != 2 {
		t.Fatalf("a label-less action button is a button: %+v", card.Buttons)
	}
	add := card.Buttons[0]
	if add.Label != "" || add.Action != "addch2" || !add.Primary {
		t.Errorf("its action is the only thing known about it: %+v", add)
	}
	if card.Item.Note != "채널 추가하고 이 채널의 마케팅 메시지 등을 카카오톡으로 받기" {
		t.Errorf("the prompt for that action is on the title block: %+v", card.Item)
	}
	if !CardHasUnbridged(card) {
		t.Error("even though its other button links out, this card is not whole")
	}
}

// A welcome message, as it arrived after a channel was added: the target is a reference the client looks
// up, the title block has no title, and the words sit under it.
const welcomeCard = `{"P":{"TP":"Feed","ME":"채널을 추가해 주셔서 감사합니다.",` +
	`"SID":"plusfriend_welcome_message","DID":"profile_id=168415575"},` +
	`"C":{"TI":{"TD":{"T":"","D":"채널을 추가해 주셔서 감사합니다.\n앞으로 다양한 소식을 받으실 수 있습니다."}}}}`

func TestAReferenceTargetIsNotAnActionSomeoneCouldHaveTaken(t *testing.T) {
	card := mustCard(t, welcomeCard)
	if card.Target != "profile_id=168415575" {
		t.Errorf("the reference is still recorded: %q", card.Target)
	}
	if card.Text != "채널을 추가해 주셔서 감사합니다." {
		t.Errorf("the message line crosses as text: %q", card.Text)
	}
	if card.Item.Text != "" || card.Item.Note == "" {
		t.Errorf("the words under an absent title are kept, not read as a title: %+v", card.Item)
	}
	if CardHasUnbridged(card) {
		t.Error("this card has nothing a person could tap, so nothing was left out")
	}
}

func mustCard(t *testing.T, fixture string) *Card {
	t.Helper()
	card, ok := CardOf(chatLogWith(fixture))
	if !ok {
		t.Fatalf("expected a card in %s", fixture)
	}
	return card
}
