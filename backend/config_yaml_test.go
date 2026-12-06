package main

import (
	"bytes"
	"encoding/json/jsontext"
	"errors"
	"strings"
	"testing"
	"unicode/utf8"

	"drr/internal/jsonx"
)

// Tests of the configuration editor's YAML codec (D204).

func yamlJSONEqual(t *testing.T, a, b []byte) {
	t.Helper()
	var x, y any
	if err := jsonx.Unmarshal(a, &x); err != nil {
		t.Fatalf("bad json %s: %v", a, err)
	}
	if err := jsonx.Unmarshal(b, &y); err != nil {
		t.Fatalf("bad json %s: %v", b, err)
	}
	xa, _ := jsonx.Marshal(x)
	ya, _ := jsonx.Marshal(y)
	if string(xa) != string(ya) {
		t.Fatalf("documents differ:\n got %s\nwant %s", b, a)
	}
}

// yamlTrickyStrings are values whose YAML form needs care: types a plain scalar would read as,
// indicators, edge spaces, line breaks and non-printing characters.
var yamlTrickyStrings = []string{
	"yes", "no", "on", "off", "null", "~", "true", "1.0", "0x10", "1e3", "12", "-3", "2001-01-01",
	"#feed", "- x", "key: value", "a: b\nc: d", "", "  leading", "trailing  ", "\ttab", "a\tb",
	"line\r\nbreak", "no final newline\nlast", "two\nlines\n", "trailing space \nline", "\n", "\n\n x",
	"  lead\nsecond\n", "ünïcödé ✓ 日本", "'quoted'", "\"dq\"", "* star", "& amp", "! bang", "@at", "`tick",
	"a #b", ": x", "?", "[a]", "{a}", "%x", "|", ">", "line\n  indented\n", "x\u00a0y", "\u0085", "\x01",
	// Characters above U+FFFF are written as themselves (D213).
	"\U0001f525", "\U0001f1ea\U0001f1f8 flag", "a \U0001f525\nb\n", "\x01\U0001f525", "\U0001f525: x",
	"#\U0001f525", "\ue000\U0001f525", "  \U0001f525 lead",
}

func TestConfigYAMLRoundTripScalars(t *testing.T) {
	for _, s := range yamlTrickyStrings {
		in, _ := jsonx.Marshal(map[string]any{"s": s})
		y, err := docToYAML(in, nil, nil)
		if err != nil {
			t.Fatalf("%q: %v", s, err)
		}
		out, err := docFromYAML(y)
		if err != nil {
			t.Fatalf("%q: %v\n%s", s, err, y)
		}
		var got struct{ S string }
		if err := jsonx.Unmarshal(out, &got); err != nil {
			t.Fatal(err)
		}
		if got.S != s {
			t.Errorf("%q came back as %q\n%s", s, got.S, y)
		}
	}
}

func TestConfigYAMLBlockScalars(t *testing.T) {
	y, err := docToYAML([]byte(`{"s":"line one\nline two\n"}`), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if want := "s: |\n  line one\n  line two\n"; string(y) != want {
		t.Fatalf("got %q want %q", y, want)
	}
}

func TestConfigYAMLStable(t *testing.T) {
	in := []byte(`{"z":1,"a":{"m":[1,2,{"q":"x\ny"}],"b":null},"k":"v"}`)
	a, err := docToYAML(in, []string{"h"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := docToYAML(in, []string{"h"}, nil)
	if string(a) != string(b) {
		t.Fatal("output is not byte-stable")
	}
	s := string(a)
	last := -1
	for _, k := range []string{"z:", "a:", "m:", "b:", "k:"} {
		at := strings.Index(s, k)
		if at <= last {
			t.Fatalf("member order lost at %s:\n%s", k, s)
		}
		last = at
	}
	out, err := docFromYAML(a)
	if err != nil {
		t.Fatal(err)
	}
	if string(out) != string(in) {
		t.Fatalf("got %s", out)
	}
}

func TestConfigYAMLNumbersAndBools(t *testing.T) {
	in := []byte(`{"a":0,"b":-1,"c":30,"d":true,"e":false,"f":null,"g":1.5}`)
	y, err := docToYAML(in, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	out, err := docFromYAML(y)
	if err != nil {
		t.Fatal(err)
	}
	if string(out) != string(in) {
		t.Fatalf("got %s\nfrom\n%s", out, y)
	}
}

func TestConfigYAMLComments(t *testing.T) {
	in := []byte(`{"feeds":[{"url":"https://example.com/a"},{"url":"https://example.com/b"}]}`)
	y, err := docToYAML(in, []string{"head one", "head two"}, map[string][]string{"/feeds/0/url": {"note a", "note b"}})
	if err != nil {
		t.Fatal(err)
	}
	s := string(y)
	if !strings.HasPrefix(s, "# head one\n# head two\n") {
		t.Fatalf("header misplaced:\n%s", s)
	}
	if !strings.Contains(s, "# note a\n") || strings.Index(s, "# note b") > strings.Index(s, "url: https://example.com/a") ||
		strings.Index(s, "# note a") > strings.Index(s, "# note b") {
		t.Fatalf("note misplaced:\n%s", s)
	}
	out, err := docFromYAML(y)
	if err != nil {
		t.Fatal(err)
	}
	yamlJSONEqual(t, in, out)
}

func TestConfigYAMLRefusesHostile(t *testing.T) {
	deep := strings.Repeat("a:\n", 0)
	for i := 0; i < 65; i++ {
		deep += strings.Repeat("  ", i) + "k:\n"
	}
	deep += strings.Repeat("  ", 65) + "v: 1\n"
	laughs := "a: &a [x, x, x, x, x, x, x, x, x]\n"
	prev := "a"
	for _, n := range []string{"b", "c", "d", "e", "f", "g", "h", "i"} {
		laughs += n + ": &" + n + " [*" + prev + ", *" + prev + ", *" + prev + ", *" + prev + ", *" + prev + ", *" + prev + ", *" + prev + ", *" + prev + ", *" + prev + "]\n"
		prev = n
	}
	for _, c := range []struct{ name, doc, msg string }{
		{"alias", "a: &x [1]\nb: *x\n", "anchors are not allowed"},
		{"anchor", "a: &x 1\n", "anchors are not allowed"},
		{"merge", "a: &a {x: 1}\nb:\n  <<: *a\n", "anchors are not allowed"},
		{"mergeonly", "b:\n  <<: {x: 1}\n", "merge keys"},
		{"intkey", "{1: x}\n", "keys must be strings"},
		{"dup", "a: 1\nb: 2\na: 3\n", "duplicate key"},
		{"second", "a: 1\n---\nb: 2\n", "only one document"},
		{"secondnull", "a: 1\n---\nnull\n", "only one document"},
		{"secondthird", "a: 1\n---\n---\nb: 2\n", "only one document"},
		{"deep", deep, "nesting deeper"},
		{"syntax", "a: [1\n", ""},
		{"laughs", laughs, "anchors are not allowed"},
	} {
		_, err := docFromYAML([]byte(c.doc))
		var ye *yamlError
		if !errors.As(err, &ye) {
			t.Errorf("%s: want *yamlError, got %v", c.name, err)
			continue
		}
		if ye.Line <= 0 {
			t.Errorf("%s: no line in %v", c.name, err)
		}
		if !strings.Contains(ye.Msg, c.msg) {
			t.Errorf("%s: message %q lacks %q", c.name, ye.Msg, c.msg)
		}
	}
	// A stray trailing document marker is an empty second document and is accepted.
	for _, d := range []string{"a: 1\n---\n", "a: 1\n...\n", "a: 1\n---\n# end\n", "a: 1\n---\n...\n"} {
		out, err := docFromYAML([]byte(d))
		if err != nil || string(out) != `{"a":1}` {
			t.Errorf("%q: got %s, %v", d, out, err)
		}
	}
	// 64 levels still pass.
	ok := ""
	for i := 0; i < 63; i++ {
		ok += strings.Repeat("  ", i) + "k:\n"
	}
	ok += strings.Repeat("  ", 63) + "v: 1\n"
	if _, err := docFromYAML([]byte(ok)); err != nil {
		t.Fatalf("64 levels refused: %v", err)
	}
}

func TestConfigYAMLLineOf(t *testing.T) {
	in := []byte(`{"feeds":[{"url":"https://example.com/a","t":"x"},{"url":"https://example.com/b"},{"id":1,"url":"https://example.com/c"}]}`)
	y, err := docToYAML(in, []string{"header"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(string(y), "\n")
	want := 0
	for i, l := range lines {
		if strings.Contains(l, "example.com/c") {
			want = i + 1
		}
	}
	if got := yamlLineOf(y, "/feeds/2/url"); got != want || got == 0 {
		t.Fatalf("got %d want %d\n%s", got, want, y)
	}
	if got := yamlLineOf(y, "/nope"); got != 0 {
		t.Fatalf("/nope = %d", got)
	}
	if got := yamlLineOf(y, "/feeds/9"); got != 0 {
		t.Fatalf("/feeds/9 = %d", got)
	}
}

func TestConfigYAMLCRLFAndBOM(t *testing.T) {
	lf := "a: 1\ns: |\n  one\n  two\nl:\n  - x\n  - \"y z\"\n"
	crlf := "\xef\xbb\xbf" + strings.ReplaceAll(lf, "\n", "\r\n")
	a, err := docFromYAML([]byte(lf))
	if err != nil {
		t.Fatal(err)
	}
	b, err := docFromYAML([]byte(crlf))
	if err != nil {
		t.Fatal(err)
	}
	if string(a) != string(b) {
		t.Fatalf("lf %s\ncrlf %s", a, b)
	}
}

// Long strings are written as folded blocks (D210): a one-line value whose line would run
// past yamlFoldWidth columns is written `>-`, wrapped at single spaces, and reads back unchanged.

// yamlProse is n code points or a little more of words, deterministic.
func yamlProse(n int) string {
	words := strings.Fields("the reader sorts each new article into one branch of the operator's tree " +
		"and scores it against a profile written in plain language so that a lane shows what matters first")
	var b strings.Builder
	for i := 0; utf8.RuneCountInString(b.String()) < n; i++ {
		if i > 0 {
			b.WriteByte(' ')
		}
		b.WriteString(words[i%len(words)])
	}
	return b.String()
}

func yamlQuote(t *testing.T, s string) string {
	t.Helper()
	b, err := jsonx.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// yamlRoundTrip writes in as YAML and reads it back, failing unless it is the same document.
func yamlRoundTrip(t *testing.T, in []byte, notes map[string][]string) string {
	t.Helper()
	y, err := docToYAML(in, nil, notes)
	if err != nil {
		t.Fatal(err)
	}
	out, err := docFromYAML(y)
	if err != nil {
		t.Fatalf("%v\n%s", err, y)
	}
	yamlJSONEqual(t, in, out)
	return string(y)
}

// yamlBlockLines are the content lines of the block whose header line is header.
func yamlBlockLines(t *testing.T, y, header string) []string {
	t.Helper()
	lines := strings.Split(y, "\n")
	for i, l := range lines {
		if l != header {
			continue
		}
		var out []string
		ind := len(l) - len(strings.TrimLeft(l, " "))
		for _, c := range lines[i+1:] {
			if c == "" || len(c)-len(strings.TrimLeft(c, " ")) <= ind {
				break
			}
			out = append(out, c)
		}
		return out
	}
	t.Fatalf("no line %q in:\n%s", header, y)
	return nil
}

// checkFolded checks a folded block's content lines: each at indent, within the width, no edge
// spaces, and greedy (the next line's first word would not have fit).
func checkFolded(t *testing.T, lines []string, indent int) {
	t.Helper()
	if len(lines) < 2 {
		t.Fatalf("not wrapped: %q", lines)
	}
	room := yamlFoldWidth - indent
	// Words as yamlWrap cuts them: at a single space between two non-spaces only.
	words := func(text string) []string { return yamlWrap(text, 1) }
	for i, l := range lines {
		text := l[min(indent, len(l)):]
		if strings.Repeat(" ", indent) != l[:indent] || strings.HasPrefix(text, " ") || strings.HasSuffix(text, " ") {
			t.Fatalf("line %d %q: not at indent %d or edge spaces", i, l, indent)
		}
		n := utf8.RuneCountInString(text)
		if n > room && len(words(text)) > 1 {
			t.Fatalf("line %d is %d columns, room %d: %q", i, n, room, l)
		}
		if i+1 < len(lines) {
			next := words(lines[i+1][indent:])[0]
			if n+1+utf8.RuneCountInString(next) <= room {
				t.Fatalf("line %d %q could have taken %q", i, l, next)
			}
		}
	}
}

// yamlCatDoc is a document whose one category's description is v, at the content indent 6, and
// whose profile is prof (none when empty).
func yamlCatDoc(t *testing.T, v, prof string) []byte {
	t.Helper()
	doc := `{"categories":[{"path":"p","description":` + yamlQuote(t, v) + `}]`
	if prof != "" {
		doc += `,"relevance_profile":` + yamlQuote(t, prof)
	}
	return []byte(doc + `}`)
}

func TestConfigYAMLFoldsLongStrings(t *testing.T) {
	desc, prof := yamlProse(400), yamlProse(1400)
	y := yamlRoundTrip(t, yamlCatDoc(t, desc, prof), nil)
	for i, l := range strings.Split(y, "\n") {
		if n := utf8.RuneCountInString(l); n > yamlFoldWidth {
			t.Fatalf("line %d is %d columns:\n%s", i+1, n, y)
		}
	}
	checkFolded(t, yamlBlockLines(t, y, "    description: >-"), 6)
	checkFolded(t, yamlBlockLines(t, y, "relevance_profile: >-"), 2)

	// Columns are code points: accented prose fills its lines as ASCII would.
	acc := strings.Repeat("ünïcödé árbol niño ", 20) + "fin"
	y = yamlRoundTrip(t, []byte(`{"relevance_profile":`+yamlQuote(t, acc)+`}`), nil)
	checkFolded(t, yamlBlockLines(t, y, "relevance_profile: >-"), 2)
}

// The prose alone is folded, by its place in the document: a long pipe step, selector, pattern, URL
// or title keeps its one line, since a break inside one reads as two things, and so does a watch
// rule or a transform named after a prose member.
func TestConfigYAMLFoldOnlyProse(t *testing.T) {
	long := yamlProse(200)
	step := `#readability selector="div.entry-content > p, div.entry-content > figure, div.entry-content > blockquote"`
	in := []byte(`{"feeds":[{"title":` + yamlQuote(t, long) + `,"url":` + yamlQuote(t, "https://example.com/?q="+long) +
		`,"ingest":` + yamlQuote(t, "srr-sitemap "+long) + `,"pipe":[` + yamlQuote(t, step) + `,` + yamlQuote(t, long) +
		`],"description":` + yamlQuote(t, long) + `}],"watch":{"w":` + yamlQuote(t, long) + `,"description":` +
		yamlQuote(t, long) + `},"transforms":{"relevance_profile":` + yamlQuote(t, long) + `},"categories":[{"path":` +
		yamlQuote(t, long) + `,"x":{"description":` + yamlQuote(t, long) + `}}],"description":` + yamlQuote(t, long) + `}`)
	y := yamlRoundTrip(t, in, nil)
	if strings.Contains(y, ">-") {
		t.Fatalf("a value that is not prose was folded:\n%s", y)
	}
	if !strings.Contains(y, "      - '"+step+"'\n") {
		t.Fatalf("the pipe step lost its line:\n%s", y)
	}
}

func TestConfigYAMLFoldKeepsShortAndUnbreakable(t *testing.T) {
	// "relevance_profile: " is 19 columns: 81 more is exactly the width, one more is past it.
	const room = yamlFoldWidth - len("relevance_profile: ")
	doc := func(v string) []byte { return []byte(`{"relevance_profile":` + yamlQuote(t, v) + `}`) }
	fits := strings.TrimRight(yamlProse(room)[:room], " ")
	fits += strings.Repeat("x", room-len(fits))
	if y := yamlRoundTrip(t, doc(fits), nil); y != "relevance_profile: "+fits+"\n" {
		t.Fatalf("a line of exactly %d columns was changed:\n%s", yamlFoldWidth, y)
	}
	if y := yamlRoundTrip(t, doc(fits+"x"), nil); !strings.HasPrefix(y, "relevance_profile: >-\n") {
		t.Fatalf("a line of %d columns was not folded:\n%s", yamlFoldWidth+1, y)
	}
	// Columns are code points: 81 of them in mostly two-byte runes still fit.
	wide := strings.Repeat("ñandú ", 13) + "xxx"
	if y := yamlRoundTrip(t, doc(wide), nil); y != "relevance_profile: "+wide+"\n" {
		t.Fatalf("a line of %d code points was changed:\n%s", yamlFoldWidth, y)
	}
	if y := yamlRoundTrip(t, doc(wide+"x"), nil); !strings.HasPrefix(y, "relevance_profile: >-\n") {
		t.Fatalf("a line of %d code points was not folded:\n%s", yamlFoldWidth+1, y)
	}
	for _, s := range []string{
		yamlProse(70),
		strings.Repeat("abcdefghij", 30),
		"https://example.com/" + strings.Repeat("a/", 60),
		strings.Repeat("ab  ", 40) + "ab", // only double spaces
	} {
		if y := yamlRoundTrip(t, yamlCatDoc(t, s, s), nil); strings.Contains(y, ">-") {
			t.Errorf("%q was folded:\n%s", s, y)
		}
	}
	// A value with line breaks keeps its literal block, its long line unwrapped.
	lit := yamlProse(300) + "\nsecond"
	if y := yamlRoundTrip(t, doc(lit), nil); !strings.HasPrefix(y, "relevance_profile: |-\n  "+yamlProse(300)+"\n") {
		t.Fatalf("literal block changed:\n%s", y)
	}
}

func TestConfigYAMLFoldEdgeCases(t *testing.T) {
	p := yamlProse(120)
	word := strings.Repeat("w", 150)
	for _, c := range []struct {
		s    string
		fold bool
	}{
		{p + " two  spaces " + p, true},
		{p + "  " + p, true},
		{p + " no\u00a0break " + p, true},
		{p + " #hash - dash key: value it's 'q' \"dq\" " + p, true},
		{p + " # - : > | ! & * ? ` @ % " + p, true},
		{p + " " + word + " " + p, true},
		{word + " " + p, true},
		{p + " " + word, true},
		{"- " + p, true},
		{"#" + p, true},
		{p + " -", true},
		{p + " 🔥 " + p, true},
		{p + "\t" + p, false},
		{" " + p, false},
		{p + " ", false},
		{p + " \ufeff " + p, false},
		{p + "\u2028" + p, false},
		{p + "\u0085" + p, false},
		{p + "\x7f" + p, false},
	} {
		// A value that cannot fold sits beside one that can, which still folds.
		y := yamlRoundTrip(t, yamlCatDoc(t, c.s, p), nil)
		if got := strings.Contains(y, "description: >-\n"); got != c.fold {
			t.Errorf("%q: folded %v, want %v:\n%s", c.s, got, c.fold, y)
			continue
		}
		if !strings.Contains(y, "relevance_profile: >-\n") {
			t.Errorf("%q: its neighbour was not folded:\n%s", c.s, y)
		}
		if !c.fold {
			continue
		}
		for _, l := range yamlBlockLines(t, y, "    description: >-") {
			if utf8.RuneCountInString(l) > yamlFoldWidth && strings.TrimSpace(l) != word {
				t.Errorf("%q: line %q is past the width", c.s, l)
			}
		}
	}
	// A double space where a line would end is not a place to cut: no content line has an edge
	// space, which an editor that trims lines would lose.
	for k := 75; k <= 100; k++ {
		y := yamlRoundTrip(t, yamlCatDoc(t, strings.Repeat("a", k)+"  b "+p, ""), nil)
		for _, l := range yamlBlockLines(t, y, "    description: >-") {
			if body := l[6:]; strings.TrimSpace(body) != body {
				t.Fatalf("k=%d: edge space in %q:\n%s", k, l, y)
			}
		}
	}
	// Each tricky value inside long prose, at its start, middle and end, reads back, and folds
	// exactly when it may: the fold is not left to the read-back's fallback.
	for _, s := range yamlTrickyStrings {
		for _, v := range []string{s + " " + p, p + " " + s + " " + p, p + " " + s} {
			y := yamlRoundTrip(t, yamlCatDoc(t, v, ""), nil)
			// docToYAML folds the text it has swapped: a rune above U+FFFF is a private-use one there.
			want := yamlFoldable(strings.Map(func(r rune) rune {
				if r > 0xffff {
					return 0xe000
				}
				return r
			}, v))
			if got := strings.Contains(y, "description: >-\n"); got != want {
				t.Errorf("%q: folded %v, foldable %v:\n%s", v, got, want, y)
			}
		}
	}
}

func TestConfigYAMLFoldKeepsComments(t *testing.T) {
	in := []byte(`{"categories":[{"path":"a","description":` + yamlQuote(t, yamlProse(180)) +
		`},{"path":"b","description":` + yamlQuote(t, yamlProse(250)) + `}]}`)
	notes := map[string][]string{"/categories/1/description": {"a note"}, "/categories/1": {"item note"}}
	y := yamlRoundTrip(t, in, notes)
	if !strings.Contains(y, "  # item note\n  - path: b\n    # a note\n    description: >-\n") {
		t.Fatalf("notes misplaced:\n%s", y)
	}
	checkFolded(t, yamlBlockLines(t, y, "    description: >-"), 6)
	// A line separator in a comment is a line to the parser: the lines after it still line up.
	y = yamlRoundTrip(t, in, map[string][]string{"/categories/0/path": {"odd\u2028note"}})
	if strings.Count(y, "description: >-\n") != 2 {
		t.Fatalf("a line separator in a note stopped the folding:\n%s", y)
	}
}

func TestConfigYAMLFoldStable(t *testing.T) {
	in := yamlCatDoc(t, yamlProse(500), yamlProse(300))
	y1, err := docToYAML(in, []string{"h"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	y2, _ := docToYAML(in, []string{"h"}, nil)
	if string(y1) != string(y2) {
		t.Fatal("output is not byte-stable")
	}
	back, err := docFromYAML(y1)
	if err != nil {
		t.Fatal(err)
	}
	y3, err := docToYAML(back, []string{"h"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if string(y3) != string(y1) {
		t.Fatalf("re-encoding the read-back changed the text:\n%s\n---\n%s", y1, y3)
	}
	if !strings.Contains(string(y1), "relevance_profile: >-\n") {
		t.Fatalf("not folded:\n%s", y1)
	}
}

// Characters above U+FFFF (emoji, flags) are written as themselves, not as \UXXXXXXXX escapes
// (D213).
func TestConfigYAMLEmojiAsThemselves(t *testing.T) {
	in := []byte(`{"feeds":[{"title":"MagistraThor 🇪🇸","pipe":["#strip block=\"/(?:👍|🛎|━|Abre\\suna\\scuenta|#[A-Za-z]).*/\" max=30"]}],"watch":{"🔥 deals":"x"}}`)
	y := yamlRoundTrip(t, in, nil)
	for _, want := range []string{
		"  - title: MagistraThor 🇪🇸\n",
		"      - '#strip block=\"/(?:👍|🛎|━|Abre\\suna\\scuenta|#[A-Za-z]).*/\" max=30'\n",
		"  🔥 deals: x\n",
	} {
		if !strings.Contains(y, want) {
			t.Errorf("missing %q:\n%s", want, y)
		}
	}
	if strings.Contains(y, `\U`) || strings.Contains(y, `\"`) {
		t.Errorf("escapes left:\n%s", y)
	}
}

func TestConfigYAMLEmojiBlocks(t *testing.T) {
	in := []byte(`{"transforms":{"t":` + yamlQuote(t, "prompt: |\n  Hola 👋\n  dos\n") + `}}`)
	y := yamlRoundTrip(t, in, nil)
	// A control character keeps its escape, the emoji beside it is itself.
	if c := yamlRoundTrip(t, []byte(`{"c":`+yamlQuote(t, "\x01\U0001F525")+`}`), nil); !strings.Contains(c, "c: \"\\x01🔥\"\n") {
		t.Errorf("control character form:\n%s", c)
	}
	if !strings.Contains(y, "  t: |\n    prompt: |\n") {
		t.Errorf("not a literal block:\n%s", y)
	}
	words := strings.Fields(yamlProse(300))[:30]
	desc := strings.Join(words[:15], " ") + " 🔥 " + strings.Join(words[15:], " ")
	y = yamlRoundTrip(t, yamlCatDoc(t, desc, ""), nil)
	if !strings.Contains(y, "description: >-\n") || !strings.Contains(y, "🔥") {
		t.Errorf("not folded:\n%s", y)
	}
	for i, l := range strings.Split(y, "\n") {
		if n := utf8.RuneCountInString(l); n > yamlFoldWidth {
			t.Errorf("line %d is %d columns:\n%s", i+1, n, y)
		}
	}
}

// A value that holds private-use runes already keeps them: a placeholder is never one of them.
func TestConfigYAMLEmojiKeepsPrivateUse(t *testing.T) {
	in := []byte(`{"a":` + yamlQuote(t, "\ue000 kept \U0001f525") + `,"b":` + yamlQuote(t, "\ue001") + `,"c":` + yamlQuote(t, "\ue000\U0001f525\ue001") + `}`)
	y := yamlRoundTrip(t, in, nil)
	if !strings.Contains(y, "🔥") || strings.Contains(y, `\U`) {
		t.Errorf("not written as itself:\n%s", y)
	}
}

// A private-use rune in a comment is kept too: the swap back must not turn it into an emoji.
func TestConfigYAMLEmojiKeepsPrivateUseComments(t *testing.T) {
	in := []byte(`{"a":` + yamlQuote(t, "\U0001f525") + `,"b":` + yamlQuote(t, "\ue000") + `}`)
	y, err := docToYAML(in, []string{"\ue000 head"}, map[string][]string{"/a": {"\ue000 note"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"# \ue000 head\n", "# \ue000 note\n", "a: \U0001f525\n"} {
		if !strings.Contains(string(y), want) {
			t.Errorf("missing %q:\n%s", want, y)
		}
	}
	out, err := docFromYAML(y)
	if err != nil {
		t.Fatal(err)
	}
	yamlJSONEqual(t, in, out)
}

// With no free placeholder left, the text is byte for byte what the encoding gave before the swap
// existed, folds included: the plain description still folds beside the emoji one.
func TestConfigYAMLEmojiFallback(t *testing.T) {
	var all strings.Builder
	for r := rune(0xE000); r <= 0xF8FF; r++ {
		all.WriteRune(r)
	}
	in := []byte(`{"a":` + yamlQuote(t, all.String()) + `,"b":"🔥","categories":[{"path":"p","description":` +
		yamlQuote(t, yamlProse(300)+" 🔥 "+yamlProse(100)) + `},{"path":"q","description":` + yamlQuote(t, yamlProse(300)) + `}]}`)
	y := yamlRoundTrip(t, in, nil)
	if !strings.Contains(y, "\nb: \"\\U0001F525\"\n") || strings.Count(y, "description: >-\n") != 1 {
		t.Errorf("not today's form:\n%s", y)
	}
	if want := yamlBeforeSwap(t, in); y != want {
		t.Errorf("differs from the pre-swap pipeline:\n%s\n---\n%s", y, want)
	}
}

// A string starting with U+FEFF is escaped whole by yaml.v3, placeholders included, so the swap
// back misses them and the read-back proof sends the document to today's text.
func TestConfigYAMLEmojiFallbackOnBOM(t *testing.T) {
	in := []byte(`{"a":` + yamlQuote(t, "\U0001F525") + `,"b":` + yamlQuote(t, "\ufeffx \U0001F525") + `}`)
	y := yamlRoundTrip(t, in, nil)
	if want := yamlBeforeSwap(t, in); y != want {
		t.Errorf("differs from the pre-swap pipeline:\n%s\n---\n%s", y, want)
	}
}

// yamlBeforeSwap is the text docToYAML gave before D213: a fresh build, encoded and folded.
func yamlBeforeSwap(t *testing.T, in []byte) string {
	t.Helper()
	root, err := yamlBuild(jsontext.NewDecoder(bytes.NewReader(in)), "", nil)
	if err != nil {
		t.Fatal(err)
	}
	plain, err := yamlEncode(root)
	if err != nil {
		t.Fatal(err)
	}
	return string(yamlFold(root, plain))
}

func TestConfigYAMLEmojiComments(t *testing.T) {
	in := []byte(`{"a":"🔥"}`)
	y, err := docToYAML(in, []string{"head 🔥"}, map[string][]string{"/a": {"note 👋"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"# head 🔥\n", "# note 👋\n", "a: 🔥\n"} {
		if !strings.Contains(string(y), want) {
			t.Errorf("missing %q:\n%s", want, y)
		}
	}
	out, err := docFromYAML(y)
	if err != nil {
		t.Fatal(err)
	}
	yamlJSONEqual(t, in, out)
}

// A document with nothing above U+FFFF is written exactly as before the swap existed.
func TestConfigYAMLNoEmojiUnchanged(t *testing.T) {
	docs := [][]byte{
		[]byte(`{"z":1,"a":{"m":[1,2,{"q":"x\ny"}],"b":null},"k":"v"}`),
		[]byte(`{"a":0,"b":-1,"c":30,"d":true,"e":false,"f":null,"g":1.5}`),
		[]byte(`{"feeds":[{"url":"https://example.com/a"},{"url":"https://example.com/b"}]}`),
		yamlCatDoc(t, yamlProse(500), yamlProse(300)),
	}
	for _, s := range yamlTrickyStrings {
		if !strings.ContainsFunc(s, func(r rune) bool { return r > 0xFFFF }) {
			docs = append(docs, []byte(`{"s":`+yamlQuote(t, s)+`}`), yamlCatDoc(t, s+" "+yamlProse(150), ""))
		}
	}
	for _, in := range docs {
		got, err := docToYAML(in, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		if want := yamlBeforeSwap(t, in); string(got) != want {
			t.Errorf("%s changed:\n%s\n---\n%s", in, got, want)
		}
	}
}
