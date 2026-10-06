package srrimport

import (
	"strings"
	"testing"
)

func TestLinesKeepContentAndFindTombstones(t *testing.T) {
	body := strings.Join([]string{
		`{"f":1,"a":10,"p":9,"t":"T","l":"L","c":"x","g":"en"}`,
		`{"f":1,"a":11,"p":9}`,
		`{"f":2,"a":12,"c":null}`,
		`{"f":2,"a":13,"c":""}`,
		`{"f":3,"a":14,"c":"<p>y</p>"}`,
	}, "\n") // no newline after the last line: srr's split still yields it
	raws, ls, err := Lines([]byte(body))
	if err != nil {
		t.Fatal(err)
	}
	want := []struct {
		content   string
		tombstone bool
	}{{"x", false}, {"", true}, {"", false}, {"", false}, {"<p>y</p>", false}}
	if len(ls) != len(want) || len(raws) != len(want) {
		t.Fatalf("%d lines, %d raw lines, want %d", len(ls), len(raws), len(want))
	}
	for i, w := range want {
		if ls[i].Content != w.content || ls[i].Tombstone != w.tombstone {
			t.Errorf("line %d = %q tombstone %v, want %q tombstone %v", i, ls[i].Content, ls[i].Tombstone, w.content, w.tombstone)
		}
	}
	if a := ls[0].ArticleData; a != (ArticleData{FeedID: 1, FetchedAt: 10, Published: 9, Title: "T", Link: "L", Content: "x", Lang: "en"}) {
		t.Errorf("line 0 = %+v", a)
	}
	// srr's splitDataPack shape: each raw line keeps its newline, and the
	// last line, which has none, is yielded as it is.
	if string(raws[1]) != "{\"f\":1,\"a\":11,\"p\":9}\n" || string(raws[4]) != `{"f":3,"a":14,"c":"<p>y</p>"}` {
		t.Errorf("raw lines 1 and 4 = %q, %q", raws[1], raws[4])
	}
	if raws, ls, err := Lines(nil); err != nil || len(ls) != 0 || len(raws) != 0 {
		t.Errorf("Lines(nil) = %q, %v, %v", raws, ls, err)
	}
	if _, _, err := Lines([]byte("{\"f\":1,\"c\":\"a\"}\n{\"f\":2,\"c\":\"b\"}\n{\"f\":\n")); err == nil || !strings.HasPrefix(err.Error(), "line 3: ") {
		t.Errorf("a broken third line: %v", err)
	}
}
