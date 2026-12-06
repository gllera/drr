package main

import (
	"os"
	"testing"

	"drr/internal/jsonx"

	"gopkg.in/yaml.v3"
)

// The configuration editor's written scalars (D214): an opened value (`config-value-view.ts`) is
// written back as YAML with the frontend's writer (frontend/src/js/manage/config-scalar.ts, writeScalar), whose contract
// is that yaml.v3 reads its text back as exactly the value. config-scalar.test.ts writes each value of
// testdata/config-scalar-vectors.json at the block indents 2 and 4, prose on and off, into
// testdata/config-scalar-written.json, each in a document that holds it as the value of `k`, followed by
// a sibling `z: end` (inside a mapping `a` at indent 4). This test reads every document with the real
// library: `k` must be the string, `z` still "end", so the written text neither changes the value nor
// takes in the line after it. The entries with a `context` are each value written back by the editor's
// placeScalar over a document whose lines around `k`'s value a block could take in (a deeper comment,
// deeper blanks, a blank line) or that end one, or with a header comment glued to its block: the same
// two checks hold there, `z` coming after those lines. It also holds the file to the vectors, so a
// value added there and never written fails here.
//
// Regenerate (from frontend/): UPDATE_SCALAR_WRITTEN=1 npx vitest run src/js/manage/config-scalar.test.ts
const scalarWrittenFile = "testdata/config-scalar-written.json"

type scalarWritten struct {
	Value   string `json:"value"`
	Indent  int    `json:"indent"`
	Prose   bool   `json:"prose"`
	YAML    string `json:"yaml"`
	Context string `json:"context,omitempty"`
}

// scalarMember is the value of key in the mapping m, or nil.
func scalarMember(m *yaml.Node, key string) *yaml.Node {
	if m == nil || m.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return m.Content[i+1]
		}
	}
	return nil
}

func TestConfigScalarWritten(t *testing.T) {
	b, err := os.ReadFile(scalarWrittenFile)
	if err != nil {
		t.Fatal(err)
	}
	var written []scalarWritten
	if err := jsonx.Unmarshal(b, &written); err != nil {
		t.Fatal(err)
	}
	type key struct {
		value  string
		indent int
		prose  bool
	}
	have := map[key]bool{}
	for _, w := range written {
		if w.Context == "" {
			have[key{w.Value, w.Indent, w.Prose}] = true
		}
		var doc yaml.Node
		if err := yaml.Unmarshal([]byte(w.YAML), &doc); err != nil || len(doc.Content) != 1 {
			t.Errorf("%s %q does not parse: %v", w.Context, w.YAML, err)
			continue
		}
		m := doc.Content[0]
		if w.Indent > 2 {
			m = scalarMember(m, "a")
		}
		k, z := scalarMember(m, "k"), scalarMember(m, "z")
		switch {
		case k == nil || k.Kind != yaml.ScalarNode || k.Tag != "!!str":
			t.Errorf("%s %q: k is not a string", w.Context, w.YAML)
		case k.Value != w.Value:
			t.Errorf("%s %q: k reads %q, want %q", w.Context, w.YAML, k.Value, w.Value)
		case z == nil || z.Value != "end":
			t.Errorf("%s %q: the sibling after k is lost", w.Context, w.YAML)
		}
	}
	vb, err := os.ReadFile(scalarVectorsFile)
	if err != nil {
		t.Fatal(err)
	}
	var vecs []scalarVector
	if err := jsonx.Unmarshal(vb, &vecs); err != nil {
		t.Fatal(err)
	}
	for _, v := range vecs {
		for _, indent := range []int{2, 4} {
			for _, prose := range []bool{false, true} {
				if !have[key{v.Value, indent, prose}] {
					t.Errorf("%s has no form of %q at indent %d, prose %v: rewrite it (see the header)",
						scalarWrittenFile, v.Value, indent, prose)
				}
			}
		}
	}
}
