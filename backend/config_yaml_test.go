package main

import (
	"errors"
	"strings"
	"testing"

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

func TestConfigYAMLRoundTripScalars(t *testing.T) {
	for _, s := range []string{
		"yes", "no", "on", "off", "null", "~", "true", "1.0", "0x10", "1e3", "12", "-3", "2001-01-01",
		"#feed", "- x", "key: value", "a: b\nc: d", "", "  leading", "trailing  ", "\ttab", "a\tb",
		"line\r\nbreak", "no final newline\nlast", "two\nlines\n", "trailing space \nline", "\n", "\n\n x",
		"  lead\nsecond\n", "ünïcödé ✓ 日本", "'quoted'", "\"dq\"", "* star", "& amp", "! bang", "@at", "`tick",
		"a #b", ": x", "?", "[a]", "{a}", "%x", "|", ">", "line\n  indented\n", "x\u00a0y", "\u0085", "\x01",
	} {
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
