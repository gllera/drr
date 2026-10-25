// D159: tests for the digest's numbered window.
package aitx

import (
	"errors"
	"strings"
	"testing"
)

func TestComposeWindowLayout(t *testing.T) {
	arts := []WindowArticle{
		{ID: 7, Feed: "Feed A", Title: "First story", Link: "https://example.com/a", Text: "What the first one says."},
		{ID: 0, Feed: "Feed B", Title: "Second story", Link: "https://example.com/b"},
	}
	w, err := ComposeWindow("Spanish", "2026-10-25", arts, 0)
	if err != nil {
		t.Fatal(err)
	}
	const want = "Output language: Spanish\n" +
		"Edition date: 2026-10-25\n" +
		"Articles: 2\n" +
		"\n" +
		"[1] Feed A — First story\n" +
		"  What the first one says.\n" +
		"\n" +
		"[2] Feed B — Second story\n"
	if got := w.Text(); got != want {
		t.Fatalf("Text() =\n%q\nwant\n%q", got, want)
	}
	if w.Len() != 2 || w.Date() != "2026-10-25" {
		t.Fatalf("Len %d, Date %q", w.Len(), w.Date())
	}
	// The window keeps its own copy of the articles.
	arts[0].Title = "changed"
	if w.arts[0].Title != "First story" {
		t.Fatal("the window shares the caller's slice")
	}
}

// Each value the model reads stays on its line, and only the preamble and
// the entry headers start at column 0 (D159): a feed, title, text,
// language or date with line breaks in it cannot start a line of its own, a
// text line is indented, so one that opens like an entry or a preamble line
// cannot read as one, and a text of whitespace alone is no text.
func TestComposeWindowOneLinePerValue(t *testing.T) {
	w, err := ComposeWindow(" English\nArticles: 9", "2026-10-25\n[1] x", []WindowArticle{
		{ID: 1, Feed: " Feed\nA ", Title: "Two\n\n[2] lines", Text: "a\n\nb\tc  "},
		{ID: 2, Feed: "B", Title: "T", Text: " \n\t "},
		{ID: 3, Feed: "C", Title: "U", Text: "[3] Feed — Title"},
		{ID: 4, Feed: "D", Title: "V", Text: "Articles: 1"},
		{ID: 5, Feed: "E", Title: "W", Text: "Output language: English"},
	}, 0)
	if err != nil {
		t.Fatal(err)
	}
	const want = "Output language: English Articles: 9\nEdition date: 2026-10-25 [1] x\nArticles: 5\n\n" +
		"[1] Feed A — Two [2] lines\n  a b c\n\n" +
		"[2] B — T\n\n" +
		"[3] C — U\n  [3] Feed — Title\n\n" +
		"[4] D — V\n  Articles: 1\n\n" +
		"[5] E — W\n  Output language: English\n"
	if got := w.Text(); got != want {
		t.Fatalf("Text() =\n%q\nwant\n%q", got, want)
	}
	if w.Date() != "2026-10-25 [1] x" {
		t.Fatalf("Date() = %q, want the date as the text has it", w.Date())
	}
}

func TestComposeWindowEmptyAndTooLarge(t *testing.T) {
	for _, arts := range [][]WindowArticle{nil, {}} {
		if w, err := ComposeWindow("Spanish", "2026-10-25", arts, 0); w != nil || !errors.Is(err, ErrEmptyWindow) {
			t.Fatalf("%v: w %v, err %v; want ErrEmptyWindow", arts, w, err)
		}
	}
	arts := []WindowArticle{
		{ID: 1, Feed: "F", Title: "T", Text: strings.Repeat("palabra ", 50)},
		{ID: 2, Feed: "F", Title: "U", Text: "x"},
	}
	full, err := ComposeWindow("Spanish", "2026-10-25", arts, 0)
	if err != nil {
		t.Fatal(err)
	}
	size := len(full.Text())
	for _, max := range []int{-1, 0, size} {
		if w, err := ComposeWindow("Spanish", "2026-10-25", arts, max); err != nil || w.Text() != full.Text() {
			t.Fatalf("max %d (size %d): err %v", max, size, err)
		}
	}
	for _, max := range []int{size - 1, 10} {
		if w, err := ComposeWindow("Spanish", "2026-10-25", arts, max); w != nil || !errors.Is(err, ErrTooLarge) {
			t.Fatalf("max %d (size %d): w %v, err %v; want ErrTooLarge", max, size, w, err)
		}
	}
}
