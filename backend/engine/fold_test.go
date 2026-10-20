package engine

import (
	"os"
	"testing"

	"drr/internal/jsonx"
)

// Fold is a contract shared with the reader's fold() (search.ts); these are
// srr's TestFoldSearchText vectors, moved with the function.
func TestFold(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"", ""},
		{"Hello, World!", "hello world"},
		{"  --foo__bar  42  ", "foo bar 42"},
		{"don't", "don t"},
		{"Café Éclair", "cafe eclair"},
		{"e\U00000301clair", "eclair"}, // pre-decomposed combining mark
		{"İstanbul", "istanbul"},       // NFD defuses the JS full-case divergence
		{"STRAẞE", "straße"},           // U+1E9E lowers to ß on both sides
		{"ΓΛΩΣΣΑΣ", "γλωσσασ"},         // Σ lowers context-free…
		{"γλώσσας", "γλωσσασ"},         // …and literal final sigma maps ς→σ
		{"日本語のニュース", "日本語のニュース"},
		{"...a...", "a"},
		{"ﬁle", "ﬁle"},           // NFD (not NFKD) leaves the ﬁ ligature intact
		{"foo😀bar", "foo bar"},   // emoji is neither letter nor number → separator
		{"\U00000301abc", "abc"}, // an orphan combining mark (Mn) is stripped
		{"٤٢", "٤٢"},             // Arabic-Indic digits are numbers, kept as a word
	} {
		if got := Fold(tc.in); got != tc.want {
			t.Errorf("Fold(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

// foldVector is one row of testdata/fold-vectors.json, the table the reader's
// fold() is tested against too (frontend/src/js/fold.vectors.test.ts): the
// FTS index, the query and the highlighting share one folding only if both
// languages agree on every row.
type foldVector struct {
	In   string `json:"in"`
	Want string `json:"want"`
}

func TestFoldVectors(t *testing.T) {
	raw, err := os.ReadFile("testdata/fold-vectors.json")
	if err != nil {
		t.Fatal(err)
	}
	var vs []foldVector
	if err := jsonx.Unmarshal(raw, &vs); err != nil {
		t.Fatal(err)
	}
	if len(vs) < 16 {
		t.Fatalf("fold-vectors.json holds %d vectors, want at least srr's 16", len(vs))
	}
	for _, v := range vs {
		if got := Fold(v.In); got != v.Want {
			t.Errorf("Fold(%q) = %q, want %q", v.In, got, v.Want)
		}
	}
}

// benchFoldCorpus is the folding contract's real input mix. Plain ASCII is the
// cheap case and would flatter the measurement: Fold's cost is dominated by
// norm.NFD decomposing precomposed accents and by the per-rune path once
// anything is multi-byte.
var benchFoldCorpus = []string{
	"The Cobalt Tribune reports on quarterly earnings",
	"Ελληνικά νέα: η τελική σίγμα δοκιμή ΣΙΓΜΑΣ",
	"Präsident kündigt Maßnahmen an — Straße gesperrt",
	"Ñandú, jalapeño y açaí: guía de pronunciación",
	"日本語のタイトル、スペースなしの長い連続",
	"Ünïcödé   punctuation!!  (parenthesised) [bracketed] 12345",
	"İstanbul'da ŞEHİR içi ulaşım — ğüşıöç",
	"plain ascii headline with nothing interesting in it at all",
}

// BenchmarkFold measures the folding contract alone: every inserted title, the
// FTS rebuild of `store check --repair` and every `drr art -q` row pay it.
func BenchmarkFold(b *testing.B) {
	var chars int64
	for _, s := range benchFoldCorpus {
		chars += int64(len(s))
	}
	b.SetBytes(chars)
	b.ReportAllocs()
	for b.Loop() {
		for _, s := range benchFoldCorpus {
			if Fold(s) == "" {
				b.Fatal("empty fold")
			}
		}
	}
}
