// SPDX-License-Identifier: AGPL-3.0-or-later

package loco

import "encoding/json"

// carouselItemsOf reads C.CIL entries into the same card model as an ordinary
// card. A carousel item's HD is its heading, TI is its description, and its
// THL/BUL entries retain their own artwork and actions.
func carouselItemsOf(rawItems []json.RawMessage) ([]Card, bool) {
	if len(rawItems) == 0 || len(rawItems) > 10 {
		return nil, false
	}
	items := make([]Card, 0, len(rawItems))
	for _, raw := range rawItems {
		var item struct {
			HD *struct {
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
		}
		if !decodeRichJSON(string(raw), &item) {
			return nil, false
		}
		card := Card{}
		if item.HD != nil {
			card.Header = CardItem{Text: item.HD.TD.T, Note: item.HD.TD.D, Link: linkOf(item.HD.L)}
		}
		if item.TI != nil {
			card.Item = CardItem{Text: item.TI.TD.T, Note: item.TI.TD.D}
		}
		if card.Item.Text != "" {
			card.Title = card.Item.Text
		} else {
			card.Title = card.Header.Text
		}
		for _, image := range item.THL {
			if image.TH.THU == "" {
				continue
			}
			card.Images = append(card.Images, CardImage{
				URL: image.TH.THU, Width: image.TH.W, Height: image.TH.H, Link: linkOf(image.L),
			})
		}
		for _, button := range item.BUL {
			if button.BU.T == "" && button.BU.TP == "" {
				continue
			}
			card.Buttons = append(card.Buttons, CardButton{
				Label: button.BU.T, Action: button.BU.TP, ShowsTo: button.BU.SR,
				Primary: truthy(button.BU.HL), Link: linkOf(button.L),
			})
		}
		items = append(items, card)
	}
	return items, true
}
