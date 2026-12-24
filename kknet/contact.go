// SPDX-License-Identifier: AGPL-3.0-or-later

package kknet

import (
	"context"
	"time"

	"maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/libhwang50/kakaobridge/loco"
)

// convertContact keeps the complete vCard rather than reducing a contact to its
// display name. The resource is copied because its bytes and expiry are part of
// the contact contract; direct media is for ordinary message attachments.
func (c *Client) convertContact(ctx context.Context, portal *bridgev2.Portal, intent bridgev2.MatrixAPI, cl loco.ChatLog) (*bridgev2.ConvertedMessage, error) {
	meta, ok := loco.ContactMetaOf(cl)
	if !ok {
		return &bridgev2.ConvertedMessage{Parts: []*bridgev2.ConvertedMessagePart{textPartOf(cl)}}, nil
	}
	if time.Now().UnixMilli() >= meta.Expire {
		c.login.Log.Warn().Int64("log_id", cl.LogID).Msg("Kakao contact resource has expired")
		return contactUnavailable(meta), nil
	}
	data, _, err := c.fetchBytesLimit(ctx, meta.URL, loco.MaxContactBytes)
	if err != nil || !loco.ValidContactVCard(data) {
		if err != nil {
			c.login.Log.Warn().Err(err).Int64("log_id", cl.LogID).Msg("Could not fetch a Kakao contact vCard")
		} else {
			c.login.Log.Warn().Int64("log_id", cl.LogID).Msg("Kakao contact resource is not a vCard 3.0")
		}
		return contactUnavailable(meta), nil
	}
	mxc, file, err := intent.UploadMedia(ctx, portal.MXID, data, "contact.vcf", "text/vcard")
	if err != nil {
		c.login.Log.Warn().Err(err).Int64("log_id", cl.LogID).Msg("Could not upload a Kakao contact vCard")
		return contactUnavailable(meta), nil
	}
	return &bridgev2.ConvertedMessage{Parts: []*bridgev2.ConvertedMessagePart{
		contactPart(meta, data, mxc, file),
	}}, nil
}

func contactPart(meta *loco.ContactMeta, data []byte, mxc id.ContentURIString, file *event.EncryptedFileInfo) *bridgev2.ConvertedMessagePart {
	return &bridgev2.ConvertedMessagePart{Type: event.EventMessage, Content: &event.MessageEventContent{
		MsgType:  event.MsgFile,
		Body:     "KakaoTalk contact: " + meta.Name,
		FileName: "contact.vcf",
		URL:      mxc,
		File:     file,
		Info: &event.FileInfo{
			MimeType: "text/vcard",
			Size:     len(data),
		},
	}}
}

func contactUnavailable(meta *loco.ContactMeta) *bridgev2.ConvertedMessage {
	body := "KakaoTalk contact"
	if meta != nil && meta.Name != "" {
		body += ": " + meta.Name
	}
	body += "\n(contact unavailable)"
	return &bridgev2.ConvertedMessage{Parts: []*bridgev2.ConvertedMessagePart{{
		Type: event.EventMessage,
		Content: &event.MessageEventContent{
			MsgType: event.MsgNotice,
			Body:    body,
		},
	}}}
}
