package doctor

import (
	"fmt"
	"reflect"
	"strings"
	"testing"

	"drr/mod"
)

// Tests for D177.

const footer = "<p>Suscríbete a nuestro boletín semanal y recibe las noticias más importantes del día en tu correo electrónico cada mañana sin coste alguno</p>"

func newsPara(n, words int) string {
	var b strings.Builder
	for i := range words {
		fmt.Fprintf(&b, "noticia%dx%d ", n, i)
	}
	return "<p>" + strings.TrimSpace(b.String()) + "</p>"
}

func TestStripDriftFlagsAUniqueRemoval(t *testing.T) {
	s := make([]StripSample, 4)
	for i := range s {
		s[i] = StripSample{Article: int64(10 + i), Title: fmt.Sprint("story ", i), Stripped: []string{footer}}
	}
	para := newsPara(7, 33)
	s[2].Stripped = append(s[2].Stripped, para)
	fs := StripDrift(s)
	if len(fs) != 1 {
		t.Fatalf("findings = %+v", fs)
	}
	f := fs[0]
	if f.Check != "stripped" || f.Count != 1 || f.Of != 4 || f.Block != cut(strings.TrimSuffix(strings.TrimPrefix(para, "<p>"), "</p>"), 200) ||
		!reflect.DeepEqual(f.Samples, []int64{12}) ||
		f.Text != "#strip removed text found in no other article in 1 of 4 articles: likely story text." {
		t.Fatalf("finding = %+v", f)
	}
}

// StripDrift itself reads at most StripDriftMaxSample samples, the first ones
// (callers pass the newest first), so a replay's or a preview's kept items are
// bounded as the recorded read is (D177).
func TestStripDriftReadsAtMostMaxSample(t *testing.T) {
	s := make([]StripSample, StripDriftMaxSample+1)
	for i := range s {
		s[i] = StripSample{Article: int64(i), Title: fmt.Sprint("story ", i), Stripped: []string{footer}}
	}
	s[len(s)-1].Stripped = append(s[len(s)-1].Stripped, newsPara(7, 33))
	if fs := StripDrift(s); len(fs) != 0 {
		t.Fatalf("a unique removal past the cap was read: %+v", fs)
	}
	s[0].Stripped = append(s[0].Stripped, newsPara(8, 33))
	if fs := StripDrift(s); len(fs) != 1 || fs[0].Of != StripDriftMaxSample {
		t.Fatalf("findings = %+v, want one over %d samples", fs, StripDriftMaxSample)
	}
}

func TestStripDriftIgnoresShortAndLinkOnlyRemovals(t *testing.T) {
	var s []StripSample
	for i := range 6 {
		s = append(s, StripSample{Article: int64(i), Title: fmt.Sprint("story ", i), Stripped: []string{
			fmt.Sprintf("<p>Por Juan Pérez%d</p>", i),
			fmt.Sprintf(`<p><a href="https://news.example.com/t%d">etiqueta%d</a> <a href="https://news.example.com/u%d">otra%d</a></p>`, i, i, i, i),
			fmt.Sprintf(`<p>Related: <a href="https://news.example.com/r%d">%s</a> <a href="https://news.example.com/q%d">%s</a></p>`, i,
				strings.Repeat(fmt.Sprintf("uno%d ", i), 8), i, strings.Repeat(fmt.Sprintf("dos%d ", i), 8)),
		}})
	}
	if fs := StripDrift(s); fs != nil {
		t.Fatalf("findings = %+v", fs)
	}
}

func TestStripDriftNeedsASample(t *testing.T) {
	s := []StripSample{{Article: 1, Stripped: []string{newsPara(1, 20)}}, {Article: 2, Stripped: []string{newsPara(2, 20)}}}
	if fs := StripDrift(s); fs != nil {
		t.Fatalf("findings = %+v", fs)
	}
}

func TestStripDriftMalformedFragmentAndNoArticle(t *testing.T) {
	s := []StripSample{
		{Article: -1, Stripped: []string{"<div>" + strings.TrimSuffix(newsPara(3, 15), "</p>")}},
		{Article: 5, Stripped: []string{"<b>"}},
		{Article: 6},
	}
	fs := StripDrift(s)
	if len(fs) != 1 || fs[0].Count != 1 || len(fs[0].Samples) != 0 {
		t.Fatalf("findings = %+v", fs)
	}
}

func TestFallbacksSamples(t *testing.T) {
	id := func(n int64) *int64 { return &n }
	other := []mod.Note{{Kind: mod.NoteExcerpt, Reason: "timeout"}}
	n403 := []mod.Note{{Kind: mod.NoteExcerpt, Reason: "HTTP 403"}}
	notes := []NoteSample{
		{Article: id(1), Notes: other}, {Article: nil, Notes: n403}, {Article: id(0), Notes: n403},
		{Article: id(7), Notes: n403}, {Article: id(9), Notes: n403}, {Article: id(11), Notes: n403},
	}
	fs := Fallbacks(notes, 6)
	if len(fs) != 1 || !reflect.DeepEqual(fs[0].Samples, []int64{0, 7}) {
		t.Fatalf("findings = %+v", fs)
	}
	// An item counts under its first note of the kind: a later 403 does not
	// make a timeout-first item a sample of the 403 reason.
	both := []mod.Note{{Kind: mod.NoteExcerpt, Reason: "timeout"}, {Kind: mod.NoteExcerpt, Reason: "HTTP 403"}}
	notes = []NoteSample{{Article: id(1), Notes: both}, {Article: id(2), Notes: n403}, {Article: id(3), Notes: n403}, {Article: id(4), Notes: n403}}
	fs = Fallbacks(notes, 4)
	if len(fs) != 1 || fs[0].Reason != "HTTP 403" || !reflect.DeepEqual(fs[0].Samples, []int64{2, 3}) {
		t.Fatalf("findings = %+v", fs)
	}
}
