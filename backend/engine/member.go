package engine

import (
	"bytes"
	"encoding/json"
)

// ArticleData is one article's full record: the JSON object a pack member
// holds and `drr art` prints (srr's db_pack.go ArticleData, verbatim). The
// short keys are the member's wire format.
type ArticleData struct {
	FeedID    int    `json:"f"`
	FetchedAt int64  `json:"a"`
	Published int64  `json:"p,omitempty"`
	Title     string `json:"t,omitempty"`
	Link      string `json:"l,omitempty"`
	Content   string `json:"c"`
	// Lang is the article's ISO 639-1 code from the fetch pipeline, omitted
	// when detection came up empty: absent always means "unknown".
	Lang string `json:"g,omitempty"`
}

// DisplayTime is the display-timestamp rule (the list's `w`): Published,
// falling back to FetchedAt for dateless articles.
func (ad ArticleData) DisplayTime() int64 {
	if ad.Published != 0 {
		return ad.Published
	}
	return ad.FetchedAt
}

// EncodeMember is the member encoding (decision D2): JSON with HTML escaping
// off (srr's jsonEncode) and the encoder's trailing newline removed, so a
// member's gzip ISIZE — the feed's cb unit — is exactly the JSON's length.
func EncodeMember(ad ArticleData) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(ad); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte{'\n'}), nil
}
