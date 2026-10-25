package main

import (
	"os"
	"strings"
	"testing"

	"drr/aitx"
)

// digestExampleYAML is the YAML block under "The digest transform" in
// docs/SELF-HOSTING.md.
func digestExampleYAML(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile("../docs/SELF-HOSTING.md")
	if err != nil {
		t.Fatal(err)
	}
	doc := string(b)
	_, rest, ok := strings.Cut(doc, "**The digest transform.**")
	if !ok {
		t.Fatal(`SELF-HOSTING.md has no "The digest transform" paragraph`)
	}
	_, rest, ok = strings.Cut(rest, "```yaml\n")
	if !ok {
		t.Fatal("no yaml block under The digest transform")
	}
	spec, _, ok := strings.Cut(rest, "```")
	if !ok {
		t.Fatal("unterminated yaml block")
	}
	return spec
}

// TestSelfHostingDigestExampleParses (D159): the documented digest
// transform parses as use: digest and renders a sample answer.
func TestSelfHostingDigestExampleParses(t *testing.T) {
	tr, err := aitx.Parse("digest", []byte(digestExampleYAML(t)))
	if err != nil {
		t.Fatal(err)
	}
	w, err := aitx.ComposeWindow("Spanish", "2026-10-25", []aitx.WindowArticle{
		{ID: 0, Feed: "Feed Zero", Title: "Story zero", Link: "https://example.com/0", Text: "zero"},
		{ID: 41, Feed: "Feed One", Title: "Story one", Link: "https://example.com/41", Text: "one"},
		{ID: 1007, Feed: "Feed Two", Title: "Story two", Link: "https://example.com/1007", Text: "two"},
	}, 0)
	if err != nil {
		t.Fatal(err)
	}
	answer := `{"top_label":"Top","top":"Two things happened.",` +
		`"stories":[` +
		`{"section":"Tech","claim":"Claim one","text":"Text one.","ref":2},` +
		`{"section":"Tech","claim":"Claim two","text":"Text two.","ref":3},` +
		`{"section":"World","claim":"Claim zero","text":"Text zero.","ref":1}],` +
		`"also_label":"Also","also":[{"line":"A minor one","ref":2}]}`
	ed, err := tr.ApplyDigest(w, []byte(answer))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`<p><strong>Top:</strong> Two things happened.</p>`,
		`<a href="./#41">Claim one</a>`,
		`<a href="./#1007">Claim two</a>`,
		`<a href="./#0">Claim zero</a>`,
		`<small>(Feed Zero)</small>`,
		`<a href="./#41">A minor one</a> (Feed One)`,
	} {
		if !strings.Contains(ed.HTML, want) {
			t.Errorf("HTML lacks %q:\n%s", want, ed.HTML)
		}
	}
	// A section heading appears once per run of stories, not once per story.
	if n := strings.Count(ed.HTML, "<h3>Tech</h3>"); n != 1 {
		t.Errorf("<h3>Tech</h3> x%d:\n%s", n, ed.HTML)
	}
	if !strings.Contains(ed.HTML, "<h3>World</h3>") {
		t.Errorf("no World section:\n%s", ed.HTML)
	}
	if ed.Title != "Daily Digest — 2026-10-25 (3 articles)" {
		t.Errorf("Title = %q", ed.Title)
	}
}
