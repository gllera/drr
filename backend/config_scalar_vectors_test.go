package main

import (
	"bytes"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"drr/internal/jsonx"

	"gopkg.in/yaml.v3"
)

// The configuration editor's scalar vectors (D214): the ground truth of an opened value
// (`config-value-view.ts`), which reads one YAML scalar out of the editor's text, in any of the five styles, and
// writes a value back. Each corpus value is encoded by the real library (yaml.v3) in every style, at
// depth 0 (`k: v`), at depth 1 (`a:\n  b: v`) and as a list item (`p:\n  - v`), and docToYAML's own
// form of it is added. A form is kept only when yaml.v3 itself reads it back as exactly the value, in
// the style recorded: yaml.v3 silently changes the style of a value it cannot write in the one asked
// for, and that form is skipped, never recorded under the wrong style. `line` is 1-based and `column`
// 0-based in code points, the scalar's first character: the opening quote of a quoted scalar, the
// `|` or `>` of a block one.
//
// The emoji contexts put a character above U+FFFF before the scalar, so a column counted in UTF-16
// units instead of code points fails.
//
// Regenerate: go test -run TestConfigScalarVectors -update-scalar-vectors (from backend/).
var updateScalarVectors = flag.Bool("update-scalar-vectors", false, "rewrite "+scalarVectorsFile+" from yaml.v3")

const scalarVectorsFile = "testdata/config-scalar-vectors.json"

type scalarForm struct {
	Style  string `json:"style"`
	YAML   string `json:"yaml"`
	Line   int    `json:"line"`
	Column int    `json:"column"`
}

type scalarVector struct {
	Value string       `json:"value"`
	Forms []scalarForm `json:"forms"`
}

var scalarStyles = []struct {
	name  string
	style yaml.Style
}{
	{"plain", 0},
	{"single", yaml.SingleQuotedStyle},
	{"double", yaml.DoubleQuotedStyle},
	{"literal", yaml.LiteralStyle},
	{"folded", yaml.FoldedStyle},
}

// scalarStyleOf names the style a parsed scalar node came out in.
func scalarStyleOf(n *yaml.Node) string {
	switch {
	case n.Style&yaml.DoubleQuotedStyle != 0:
		return "double"
	case n.Style&yaml.SingleQuotedStyle != 0:
		return "single"
	case n.Style&yaml.LiteralStyle != 0:
		return "literal"
	case n.Style&yaml.FoldedStyle != 0:
		return "folded"
	}
	return "plain"
}

// scalarFormOf parses text and returns the scalar found at path (member names, "0" for the one list
// item) as a form, or false when it does not read back as exactly v or its position does not hold the
// scalar's first character.
func scalarFormOf(t *testing.T, text, v string, path ...string) (scalarForm, bool) {
	t.Helper()
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte(text), &doc); err != nil || len(doc.Content) != 1 {
		return scalarForm{}, false
	}
	n := doc.Content[0]
	for _, p := range path {
		switch n.Kind {
		case yaml.MappingNode:
			var next *yaml.Node
			for i := 0; i+1 < len(n.Content); i += 2 {
				if n.Content[i].Value == p {
					next = n.Content[i+1]
				}
			}
			if next == nil {
				return scalarForm{}, false
			}
			n = next
		case yaml.SequenceNode:
			if len(n.Content) != 1 {
				return scalarForm{}, false
			}
			n = n.Content[0]
		default:
			return scalarForm{}, false
		}
	}
	if n.Kind != yaml.ScalarNode || n.Tag != "!!str" || n.Value != v {
		return scalarForm{}, false
	}
	f := scalarForm{Style: scalarStyleOf(n), YAML: text, Line: n.Line, Column: n.Column - 1}
	lines := strings.Split(text, "\n")
	if f.Line < 1 || f.Line > len(lines) {
		return scalarForm{}, false
	}
	rs := []rune(lines[f.Line-1])
	if f.Column < 0 || f.Column >= len(rs) {
		return scalarForm{}, false
	}
	want := map[string]rune{"single": '\'', "double": '"', "literal": '|', "folded": '>'}[f.Style]
	if f.Style == "plain" {
		if v == "" {
			return scalarForm{}, false
		}
		want = []rune(v)[0]
	}
	if rs[f.Column] != want {
		return scalarForm{}, false
	}
	return f, true
}

func scalarStr(v string, style yaml.Style) *yaml.Node {
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: v, Style: style}
}

func scalarMap(k string, v *yaml.Node) *yaml.Node {
	return &yaml.Node{Kind: yaml.MappingNode, Content: []*yaml.Node{scalarStr(k, 0), v}}
}

// scalarCorpus is the values: the codec tests' tricky strings, emoji included, and the shapes an
// opened value (`config-value-view.ts`) meets.
func scalarCorpus() []string {
	words := strings.Fields(yamlProse(400))
	vals := append([]string(nil), yamlTrickyStrings...)
	vals = append(vals,
		strings.Join(words[:30], " "),
		strings.TrimSpace(strings.Join(words, " ")[:120]),
		"a\r\nb", "\r\n", "a\r\n", "\ufeffbom", "a\ufeffb",
		"it's", "'", `say "hi"`, `"`, `a\b`, `\`, `C:\dir\n`,
		"a\n", "a\n\n", "a\n\n\nb", "plain words", "a: b", "x # y",
	)
	var out []string
	seen := map[string]bool{}
	for _, v := range vals {
		if !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	return out
}

func buildScalarVectors(t *testing.T) []scalarVector {
	t.Helper()
	var out []scalarVector
	for _, v := range scalarCorpus() {
		vec := scalarVector{Value: v, Forms: []scalarForm{}}
		for _, st := range scalarStyles {
			// The key of the emoji contexts holds a placeholder, swapped for U+1F525 in the text
			// as docToYAML does (yaml.v3 writes such a rune only escaped), one the value lacks.
			ph := '\ue000'
			for strings.ContainsRune(v, ph) {
				ph++
			}
			ek := string(ph) + " k"
			places := []struct {
				root *yaml.Node
				path []string
				emo  bool
			}{
				{scalarMap("k", scalarStr(v, st.style)), []string{"k"}, false},
				{scalarMap("a", scalarMap("b", scalarStr(v, st.style))), []string{"a", "b"}, false},
				{scalarMap("p", &yaml.Node{Kind: yaml.SequenceNode, Content: []*yaml.Node{scalarStr(v, st.style)}}), []string{"p", "0"}, false},
				{scalarMap(ek, scalarStr(v, st.style)), []string{"\U0001f525 k"}, true},
				{scalarMap("a", scalarMap(string(ph)+" b", scalarStr(v, st.style))), []string{"a", "\U0001f525 b"}, true},
			}
			for _, pl := range places {
				var buf bytes.Buffer
				enc := yaml.NewEncoder(&buf)
				enc.SetIndent(2) // the document's indent (docToYAML)
				if err := enc.Encode(pl.root); err != nil || enc.Close() != nil {
					continue
				}
				text := buf.String()
				if pl.emo {
					text = strings.ReplaceAll(text, string(ph), "\U0001f525")
				}
				f, ok := scalarFormOf(t, text, v, pl.path...)
				if !ok || f.Style != st.name {
					continue // yaml.v3 wrote it in another style, or not as v: skipped
				}
				vec.Forms = append(vec.Forms, f)
			}
		}
		// docToYAML's own form: the value as a category's description, where D210's fold applies.
		doc := yamlCatDoc(t, v, "")
		if b, err := docToYAML(doc, nil, nil); err == nil {
			if f, ok := scalarFormOf(t, string(b), v, "categories", "0", "description"); ok {
				vec.Forms = append(vec.Forms, f)
			}
		}
		out = append(out, vec)
	}
	return out
}

func TestConfigScalarVectors(t *testing.T) {
	vecs := buildScalarVectors(t)
	seen := map[string]bool{}
	for _, v := range vecs {
		for _, f := range v.Forms {
			seen[f.Style] = true
		}
	}
	for _, st := range scalarStyles {
		if !seen[st.name] {
			t.Errorf("no value came out in the %s style", st.name)
		}
	}
	b, err := jsonx.MarshalIndent(vecs, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	b = append(b, '\n')
	if *updateScalarVectors {
		if err := os.MkdirAll(filepath.Dir(scalarVectorsFile), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(scalarVectorsFile, b, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	disk, err := os.ReadFile(scalarVectorsFile)
	if err != nil {
		t.Fatalf("%v (run: go test -run TestConfigScalarVectors -update-scalar-vectors)", err)
	}
	if !bytes.Equal(disk, b) {
		t.Fatalf("%s is stale against yaml.v3: run `go test -run TestConfigScalarVectors -update-scalar-vectors`, "+
			"then make the frontend's scalar codec (config-scalar.ts) read the new vectors", scalarVectorsFile)
	}
}
