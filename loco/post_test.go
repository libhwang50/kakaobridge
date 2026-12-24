// SPDX-License-Identifier: AGPL-3.0-or-later

package loco

import "testing"

func TestPostMetaOfReadsStructuredText(t *testing.T) {
	cl := ChatLog{Type: MsgPost, Attachment: `{"os":[` +
		`{"t":1,"ct":"Synthetic post","jct":"[{\"type\":\"text\",\"text\":\"Synthetic post\"}]"},` +
		`{"t":2,"st":1,"url":"kakaomoim://post?synthetic"}]}`}
	meta, ok := PostMetaOf(cl)
	if !ok || meta.Text != "Synthetic post" || meta.Photos != 0 || meta.Unrendered != 0 {
		t.Fatalf("post snapshot changed: %+v, %v", meta, ok)
	}
}

func TestPostMetaOfSummarizesPhotosPollsAndUnknownObjects(t *testing.T) {
	cl := ChatLog{Type: MsgPost, Attachment: `{"os":[` +
		`{"t":3,"st":1},{"t":5,"th":[{"synthetic":true}]},` +
		`{"t":1,"ct":"Synthetic rich post","jct":"[{\"type\":\"text\",\"text\":\"Synthetic rich post\"}]"},` +
		`{"t":9,"st":0,"tt":"Synthetic announcement poll"},` +
		`{"t":7,"st":1}]}`}
	meta, ok := PostMetaOf(cl)
	if !ok || meta.Text != "Synthetic rich post" || meta.Photos != 1 ||
		meta.PollTitle != "Synthetic announcement poll" || meta.Unrendered != 1 {
		t.Fatalf("rich post snapshot changed: %+v, %v", meta, ok)
	}
}

func TestPostMetaOfRejectsMalformedStructuredContent(t *testing.T) {
	for _, attachment := range []string{
		`{"os":[{"t":1,"jct":"not json"}]}`,
		`{"os":[{"t":1,"jct":"[{\"type\":\"mention\",\"text\":\"x\"}]"}]}`,
		`{"os":[{"t":1,"jct":"[]"}]}`,
		`{"os":[{"t":1,"jct":"[{\"type\":\"text\",\"text\":\"x\",\"text\":\"y\"}]"}]}`,
		`{"os":[{"t":1,"jct":"[{\"type\":\"text\",\"text\":\"x\"}]","extra":true}]}`,
	} {
		if _, ok := PostMetaOf(ChatLog{Type: MsgPost, Attachment: attachment}); ok {
			t.Errorf("invalid post accepted: %s", attachment)
		}
	}
}

func TestVoteMetaOfReadsCreationSnapshot(t *testing.T) {
	cl := ChatLog{Type: MsgVote, Attachment: `{"voteId":0,"subtype":1,"title":"Synthetic Poll","os":[` +
		`{"t":9,"st":1,"tt":"Synthetic Poll","its":[` +
		`{"tt":"Alpha"},{"tt":"Beta"},{"tt":"Gamma"}]},` +
		`{"t":2,"st":4,"url":"kakaomoim://post?synthetic"}]}`}
	meta, ok := VoteMetaOf(cl)
	if !ok || meta.Title != "Synthetic Poll" || len(meta.Options) != 3 ||
		meta.Options[0] != "Alpha" || meta.Options[1] != "Beta" || meta.Options[2] != "Gamma" {
		t.Fatalf("poll snapshot changed: %+v, %v", meta, ok)
	}
}

func TestVoteMetaOfRejectsUnverifiedLifecycleAndMalformedItems(t *testing.T) {
	for _, attachment := range []string{
		`{"voteId":0,"subtype":4,"title":"Synthetic Poll","os":[{"t":9,"st":4,"tt":"Synthetic Poll","its":[{"tt":"Alpha"}]}]}`,
		`{"subtype":1,"title":"Synthetic Poll","os":[{"t":9,"st":1,"tt":"Synthetic Poll","its":[{"tt":"Alpha"}]}]}`,
		`{"voteId":0,"subtype":1,"title":"Synthetic Poll","os":[{"t":9,"st":1,"tt":"Other","its":[{"tt":"Alpha"}]}]}`,
		`{"voteId":0,"subtype":1,"title":"Synthetic Poll","os":[{"t":9,"st":1,"tt":"Synthetic Poll","its":[{"tt":"Alpha","th":"image"}]}]}`,
		`{"voteId":0,"subtype":1,"title":"Synthetic Poll","os":[{"t":9,"st":1,"tt":"Synthetic Poll","its":[{"tt":"Alpha","tt":"Beta"}]}]}`,
	} {
		if _, ok := VoteMetaOf(ChatLog{Type: MsgVote, Attachment: attachment}); ok {
			t.Errorf("invalid poll accepted: %s", attachment)
		}
	}
}
