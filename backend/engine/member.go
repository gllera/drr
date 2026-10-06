package engine

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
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

// Prepared is one article ready to insert: its record (the row's values, the
// D1 re-encode's input, the watch rules' subject), its compressed member and
// what the write transaction needs from the member without decompressing it.
type Prepared struct {
	Article ArticleData
	// Member is the gzip member: stdlib default level, zero header (no name,
	// no mtime), so equal records give equal bytes.
	Member []byte
	// ISize is len(EncodeMember(Article)), the member's gzip ISIZE: the cb
	// unit.
	ISize int64
	// Keys is AssetKeys(Article.Content): sorted, unique, AssetKeyRe-valid.
	Keys []string
}

// Prepare encodes and compresses one article. It is pure (CPU only), so the
// fetch path runs it in parallel before BEGIN (decision D51). gz is Reset onto
// a fresh buffer — pass a pooled writer, or nil for a new one.
func Prepare(ad ArticleData, gz *gzip.Writer) (*Prepared, error) {
	raw, err := EncodeMember(ad)
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	if gz == nil {
		gz = gzip.NewWriter(&buf)
	} else {
		gz.Reset(&buf)
	}
	if _, err := gz.Write(raw); err != nil {
		return nil, err
	}
	if err := gz.Close(); err != nil {
		return nil, err
	}
	return &Prepared{Article: ad, Member: buf.Bytes(), ISize: int64(len(raw)), Keys: AssetKeys(ad.Content)}, nil
}

// decodeMember decompresses and decodes exactly one member, returning the
// record and its uncompressed length (ISIZE). Bytes after the member are an
// error: a row's (off, len) names one member exactly.
func decodeMember(m []byte) (ArticleData, int64, error) {
	br := bytes.NewReader(m)
	zr, err := gzip.NewReader(br)
	if err != nil {
		return ArticleData{}, 0, err
	}
	zr.Multistream(false)
	raw, err := io.ReadAll(zr)
	if err != nil {
		return ArticleData{}, 0, err
	}
	if br.Len() != 0 {
		return ArticleData{}, 0, fmt.Errorf("%d bytes after the member", br.Len())
	}
	var ad ArticleData
	if err := json.Unmarshal(raw, &ad); err != nil {
		return ArticleData{}, 0, err
	}
	return ad, int64(len(raw)), nil
}
