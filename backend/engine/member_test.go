package engine

import (
	"bytes"
	"compress/gzip"
	"io"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestEncodeMember(t *testing.T) {
	ad := ArticleData{FeedID: 3, FetchedAt: 1700000000, Published: 1690000000,
		Title: "A <b>&</b> title", Link: "https://e.example/a?x=1&y=2", Content: "<p>body</p>", Lang: "en"}
	got, err := EncodeMember(ad)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"f":3,"a":1700000000,"p":1690000000,"t":"A <b>&</b> title","l":"https://e.example/a?x=1&y=2","c":"<p>body</p>","g":"en"}`
	if string(got) != want {
		t.Errorf("EncodeMember =\n%s\nwant\n%s", got, want)
	}
	if bytes.HasSuffix(got, []byte("\n")) {
		t.Error("member ends in a newline (D2: trimmed)")
	}

	// p/t/l/g are omitted when empty; c is always present, even empty.
	sparse, err := EncodeMember(ArticleData{FeedID: 0, FetchedAt: 5})
	if err != nil {
		t.Fatal(err)
	}
	if string(sparse) != `{"f":0,"a":5,"c":""}` {
		t.Errorf("sparse member = %s, want {\"f\":0,\"a\":5,\"c\":\"\"}", sparse)
	}
}

// The lang contract on the member: Lang is serialized under "g" and omitted
// entirely when detection came up empty (srr's TestArticleDataLangPacked).
func TestArticleDataLangPacked(t *testing.T) {
	ad := ArticleData{FeedID: 1, FetchedAt: 42, Title: "T", Content: "c", Lang: "en"}
	line, err := EncodeMember(ad)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(line), `"g":"en"`) {
		t.Errorf("member = %s, want a \"g\":\"en\" field", line)
	}
	ad.Lang = ""
	bare, err := EncodeMember(ad)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(bare), `"g"`) {
		t.Errorf("member = %s, want no g field for empty Lang", bare)
	}
}

func TestDisplayTime(t *testing.T) {
	if got := (ArticleData{FetchedAt: 10, Published: 7}).DisplayTime(); got != 7 {
		t.Errorf("DisplayTime with Published = %d, want 7", got)
	}
	if got := (ArticleData{FetchedAt: 10}).DisplayTime(); got != 10 {
		t.Errorf("DisplayTime of a dateless article = %d, want FetchedAt 10", got)
	}
}

// Prepare's member is deterministic (zero header) and its ISize is the
// encoding's length; decodeMember inverts it.
func TestPrepareIsDeterministicAndDecodes(t *testing.T) {
	ad := ArticleData{FeedID: 2, FetchedAt: 1000, Title: "Hello", Content: `<img src="assets/aa/0123456789abcdef.webp">`}
	a, err := Prepare(ad, nil)
	if err != nil {
		t.Fatal(err)
	}
	pooled := gzip.NewWriter(io.Discard)
	b, err := Prepare(ad, pooled)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(a.Member, b.Member) {
		t.Error("the same record gave different member bytes")
	}
	if a.Member[0] != 0x1f || a.Member[1] != 0x8b || !bytes.Equal(a.Member[4:8], []byte{0, 0, 0, 0}) || a.Member[9] != 255 {
		t.Errorf("member header % x, want gzip magic, zero mtime, OS 255", a.Member[:10])
	}
	raw, _ := EncodeMember(ad)
	if a.ISize != int64(len(raw)) {
		t.Errorf("ISize = %d, want %d", a.ISize, len(raw))
	}
	if !slices.Equal(a.Keys, []string{"assets/aa/0123456789abcdef.webp"}) {
		t.Errorf("Keys = %v", a.Keys)
	}
	got, isize, err := decodeMember(a.Member)
	if err != nil || !reflect.DeepEqual(got, ad) || isize != a.ISize {
		t.Errorf("decodeMember = %+v, %d, %v", got, isize, err)
	}
}

func TestDecodeMemberRefusesDamage(t *testing.T) {
	p, err := Prepare(ArticleData{FeedID: 1, FetchedAt: 1, Content: "x"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	two := append(slices.Clone(p.Member), p.Member...)
	flipped := slices.Clone(p.Member)
	flipped[len(flipped)/2] ^= 0xff
	notJSON := gzipped(t, "not json")
	for name, m := range map[string][]byte{
		"empty": nil, "truncated": p.Member[:len(p.Member)-3], "two members": two, "flipped": flipped, "not json": notJSON,
	} {
		if _, _, err := decodeMember(m); err == nil {
			t.Errorf("decodeMember(%s) succeeded", name)
		}
	}
}

func gzipped(t *testing.T, s string) []byte {
	t.Helper()
	var b bytes.Buffer
	zw := gzip.NewWriter(&b)
	if _, err := zw.Write([]byte(s)); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// TestMemberSummaryRoundTrip pins the "s" key (D156).
func TestMemberSummaryRoundTrip(t *testing.T) {
	sum := `<section data-drr="summary">y</section>`
	ad := ArticleData{FeedID: 1, FetchedAt: 2, Content: "<p>x</p>", Summary: sum}
	b, err := EncodeMember(ad)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"s":"<section data-drr=\"summary\">y</section>"`) {
		t.Errorf("member lacks the s key: %s", b)
	}
	p, err := Prepare(ad, nil)
	if err != nil {
		t.Fatal(err)
	}
	got, _, err := decodeMember(p.Member)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, ad) {
		t.Errorf("round trip = %+v, want %+v", got, ad)
	}
}

// TestMemberWithoutSummaryUnchanged pins that an unsummarized article encodes
// as before (D156).
func TestMemberWithoutSummaryUnchanged(t *testing.T) {
	b, err := EncodeMember(ArticleData{FeedID: 1, FetchedAt: 2, Content: "<p>x</p>"})
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"f":1,"a":2,"c":"<p>x</p>"}`; string(b) != want {
		t.Errorf("got %s, want %s", b, want)
	}
}

func TestSummarizedMember(t *testing.T) {
	ad := ArticleData{FeedID: 3, FetchedAt: 1700000000, Title: "T", Content: "<p>body</p>", Lang: "en"}
	base := prepT(t, ad)
	out, oldSize, newSize, err := SummarizedMember(base.Member, "<p>sum</p>")
	if err != nil {
		t.Fatal(err)
	}
	withSum := ad
	withSum.Summary = "<p>sum</p>"
	want := prepT(t, withSum)
	if !bytes.Equal(out, want.Member) {
		t.Error("output differs from Prepare of the record with its summary (D158)")
	}
	got, _, err := decodeMember(out)
	if err != nil || !reflect.DeepEqual(got, withSum) {
		t.Errorf("decoded = %+v, %v; want %+v", got, err, withSum)
	}
	raw, _ := EncodeMember(withSum)
	if oldSize != base.ISize || newSize != int64(len(raw)) {
		t.Errorf("sizes = %d, %d; want %d, %d", oldSize, newSize, base.ISize, len(raw))
	}
	if _, _, _, err := SummarizedMember([]byte("junk"), "x"); err == nil {
		t.Error("a corrupt member was accepted")
	}
}

// D167: a #digest edition's window rides its member as "dw", after
// every other key, and survives a decode and a summary's re-encode (D158's
// late write); an article without one encodes no key
// (TestMemberWithoutSummaryUnchanged pins those bytes).
func TestMemberDigestWindow(t *testing.T) {
	ad := ArticleData{FeedID: 4, FetchedAt: 2, Content: "<p>d</p>", DigestWindow: []int64{0, 7, 9}}
	b, err := EncodeMember(ad)
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"f":4,"a":2,"c":"<p>d</p>","dw":[0,7,9]}`; string(b) != want {
		t.Errorf("got %s, want %s", b, want)
	}
	p := prepT(t, ad)
	got, _, err := decodeMember(p.Member)
	if err != nil || !reflect.DeepEqual(got, ad) {
		t.Errorf("round trip = %+v, %v; want %+v", got, err, ad)
	}
	out, _, _, err := SummarizedMember(p.Member, "<p>s</p>")
	if err != nil {
		t.Fatal(err)
	}
	if got, _, err = decodeMember(out); err != nil || !slices.Equal(got.DigestWindow, ad.DigestWindow) {
		t.Errorf("after a summary's re-encode dw = %v, %v; want %v", got.DigestWindow, err, ad.DigestWindow)
	}
}

// D172: the page error rides its member as "pe", absent when empty, and
// survives a summary's re-encode.
func TestMemberPageError(t *testing.T) {
	b, err := EncodeMember(ArticleData{FeedID: 1, FetchedAt: 2, Content: "<p>x</p>"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), `"pe"`) {
		t.Errorf("member without a page error holds pe: %s", b)
	}
	b, err = EncodeMember(ArticleData{FeedID: 1, FetchedAt: 2, Content: "<p>x</p>", PageError: "HTTP 403"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"pe":"HTTP 403"`) {
		t.Errorf("member lacks pe: %s", b)
	}
}

func TestSummarizedMemberKeepsPageError(t *testing.T) {
	ad := ArticleData{FeedID: 3, FetchedAt: 1700000000, Content: "<p>body</p>", PageError: "HTTP 403"}
	out, _, _, err := SummarizedMember(prepT(t, ad).Member, "<p>sum</p>")
	if err != nil {
		t.Fatal(err)
	}
	got, _, err := decodeMember(out)
	if err != nil {
		t.Fatal(err)
	}
	if got.PageError != "HTTP 403" || got.Summary != "<p>sum</p>" {
		t.Errorf("decoded = %+v, want pe kept and the summary added", got)
	}
}
