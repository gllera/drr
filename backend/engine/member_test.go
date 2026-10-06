package engine

import (
	"bytes"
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
