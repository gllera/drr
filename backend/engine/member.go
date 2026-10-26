package engine

import (
	"bytes"
	"compress/gzip"
	"fmt"
	"io"

	"drr/internal/jsonx"
)

// ArticleData is one article's full record: the JSON object an article's
// body (its gzip member) holds and `drr art` prints (srr's db_pack.go
// ArticleData, verbatim). The short keys are the member's wire format.
type ArticleData struct {
	FeedID    int    `json:"f"`
	FetchedAt int64  `json:"a"`
	Published int64  `json:"p,omitzero"`
	Title     string `json:"t,omitempty"`
	Link      string `json:"l,omitempty"`
	Content   string `json:"c"`
	// Lang is the article's ISO 639-1 code from the fetch pipeline, omitted
	// when detection came up empty: absent always means "unknown".
	Lang string `json:"g,omitempty"`
	// Summary is the summary card's sanitized HTML (D156); absent
	// means the article has no summary.
	Summary string `json:"s,omitempty"`
	// DigestWindow is a #digest edition's window (D167): the ids of
	// every article its batch was sent with, in the window's order, which
	// the reader marks read in one action. Absent on every other article,
	// and on an edition stored before it was recorded.
	DigestWindow []int64 `json:"dw,omitempty"`
	// PageError is the reason #readability could not use the article's page
	// and kept the feed's text (D172); absent says nothing about the
	// page. The key is "pe", not "x": the CLI's art printer embeds this
	// struct beside its own "x".
	PageError string `json:"pe,omitempty"`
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
	if err := jsonx.Encode(&buf, ad); err != nil {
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
	// Watch is the watch rules' pre-match (D77): the verdicts a fetch reached
	// against a Watchlist before the write session, set by the caller.
	// InsertArticles takes a verdict for a live rule with the same name and
	// spec, and matches every other live rule itself; nil (a Prepare outside
	// the fetch path) matches every rule there.
	Watch []WatchMatch
}

// Prepare encodes and compresses one article. It is pure (CPU only), so the
// fetch path runs it in parallel before BEGIN (decision D51). gz is Reset onto
// a fresh buffer — pass a pooled default-level writer (gzip.NewWriter: equal
// records give equal bytes only at one level), or nil for a new one.
func Prepare(ad ArticleData, gz *gzip.Writer) (*Prepared, error) {
	return prepare(ad, gz, AssetKeys(ad.Content))
}

// prepare is Prepare with the asset keys already known: Append's D1
// re-encode changes only fetched_at, so it reuses the Prepared's Keys rather
// than parse the content again.
func prepare(ad ArticleData, gz *gzip.Writer, keys []string) (*Prepared, error) {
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
	return &Prepared{Article: ad, Member: buf.Bytes(), ISize: int64(len(raw)), Keys: keys}, nil
}

// SummarizedMember is member with its "s" set to summary, encoded and
// compressed as Prepare does: CPU only, run before BEGIN (D158).
// oldISize and newISize are the inflated sizes of member and out, the cb units.
func SummarizedMember(member []byte, summary string) (out []byte, oldISize, newISize int64, err error) {
	ad, oldISize, err := decodeMember(member)
	if err != nil {
		return nil, 0, 0, err
	}
	ad.Summary = summary
	p, err := prepare(ad, nil, nil)
	if err != nil {
		return nil, 0, 0, err
	}
	return p.Member, oldISize, p.ISize, nil
}

// MemberJSON inflates exactly one member into its raw JSON bytes, with no
// re-encode: /api/article's answer to a client that does not accept gzip.
// Bytes after the member are an error, as in decodeMember.
func MemberJSON(m []byte) ([]byte, error) { return inflateMember(m) }

// inflateMember decompresses exactly one member. Bytes after the member are
// an error: a body is exactly one member. (bytes.Reader is an io.ByteReader,
// so the gzip reader consumes exactly the member's bytes.)
func inflateMember(m []byte) ([]byte, error) {
	br := bytes.NewReader(m)
	zr, err := gzip.NewReader(br)
	if err != nil {
		return nil, err
	}
	zr.Multistream(false)
	raw, err := io.ReadAll(zr)
	if err != nil {
		return nil, err
	}
	if br.Len() != 0 {
		return nil, fmt.Errorf("%d bytes after the member", br.Len())
	}
	return raw, nil
}

// decodeMember decompresses and decodes exactly one member, returning the
// record and its uncompressed length (ISIZE).
func decodeMember(m []byte) (ArticleData, int64, error) {
	raw, err := inflateMember(m)
	if err != nil {
		return ArticleData{}, 0, err
	}
	var ad ArticleData
	if err := jsonx.Unmarshal(raw, &ad); err != nil {
		return ArticleData{}, 0, err
	}
	return ad, int64(len(raw)), nil
}
