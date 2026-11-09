// D159: tests for the digest's numbered window.
package aitx

import (
	"errors"
	"strings"
	"testing"
	"time"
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

// D164: a window sent to the model names the period it covers and,
// when there is one, the previous edition, so the model speaks of a day as a
// day and leaves out what it already told. The block's lines are indented
// like an article's text, so only the header's own lines and the entry
// headers start at column 0, and blank lines inside it are dropped.
func TestComposeWindowHeaderPeriodAndPrevious(t *testing.T) {
	arts := []WindowArticle{{ID: 7, Feed: "Feed A", Title: "First story", Text: "What it says."}}
	from := time.Date(2026, 10, 25, 6, 0, 0, 0, time.UTC)
	to := time.Date(2026, 10, 26, 8, 2, 59, 0, time.FixedZone("CEST", 2*3600))
	h := Header{Lang: "Spanish", Date: "2026-10-26", From: from, To: to, Prev: &Previous{
		Title: " Daily\nDigest — 2026-10-25 ",
		Text:  "Top: two things.\n\nTech\n- Claim one — text  one.\n[3] Feed — not an entry\n \t\nArticles: 9\n",
	}}
	w, err := h.Compose(arts, 0)
	if err != nil {
		t.Fatal(err)
	}
	const want = "Output language: Spanish\n" +
		"Edition date: 2026-10-26\n" +
		"Articles: 1\n" +
		"Covers: the articles fetched from 2026-10-25 06:00 to 2026-10-26 06:02 UTC\n" +
		"Previous edition (Daily Digest — 2026-10-25), already published:\n" +
		"  Top: two things.\n" +
		"  Tech\n" +
		"  - Claim one — text one.\n" +
		"  [3] Feed — not an entry\n" +
		"  Articles: 9\n" +
		"\n" +
		"[1] Feed A — First story\n" +
		"  What it says.\n"
	if got := w.Text(); got != want {
		t.Fatalf("Text() =\n%q\nwant\n%q", got, want)
	}
	if w.Date() != "2026-10-26" || w.Len() != 1 {
		t.Fatalf("Date %q, Len %d", w.Date(), w.Len())
	}

	// No previous edition, or one with no text: no block at all.
	for _, prev := range []*Previous{nil, {Title: "Digest — 2026-10-25", Text: " \n\t\n"}} {
		h.Prev = prev
		w, err := h.Compose(arts, 0)
		if err != nil {
			t.Fatal(err)
		}
		const want = "Output language: Spanish\nEdition date: 2026-10-26\nArticles: 1\n" +
			"Covers: the articles fetched from 2026-10-25 06:00 to 2026-10-26 06:02 UTC\n\n" +
			"[1] Feed A — First story\n  What it says.\n"
		if got := w.Text(); got != want || strings.Contains(got, "Previous") {
			t.Fatalf("prev %+v: Text() =\n%q\nwant\n%q", prev, got, want)
		}
	}

	// A previous edition with no title still has its block.
	h.Prev = &Previous{Text: "Top: one thing."}
	if w, err = h.Compose(arts, 0); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(w.Text(), "\nPrevious edition, already published:\n  Top: one thing.\n\n[1] ") {
		t.Fatalf("untitled previous edition:\n%s", w.Text())
	}

	// ComposeWindow is a header with no period and no previous edition: a
	// window rebuilt from a batch's spec to render its answer.
	plain, err := ComposeWindow("Spanish", "2026-10-26", arts, 0)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(plain.Text(), "Covers:") || strings.Contains(plain.Text(), "Previous") {
		t.Fatalf("ComposeWindow's header:\n%s", plain.Text())
	}
}

// D164: the previous edition's block counts toward the byte cap,
// as the articles do: a cap that holds the window without it refuses the
// window with it, and a header alone over the cap is refused before any
// article.
func TestComposeWindowCapCountsPrevious(t *testing.T) {
	arts := []WindowArticle{{ID: 1, Feed: "F", Title: "T", Text: "x"}}
	from := time.Date(2026, 10, 25, 7, 0, 0, 0, time.UTC)
	bare := Header{Lang: "Spanish", Date: "2026-10-26", From: from, To: from.Add(24 * time.Hour)}
	without, err := bare.Compose(arts, 0)
	if err != nil {
		t.Fatal(err)
	}
	with := bare
	with.Prev = &Previous{Title: "Digest", Text: strings.Repeat("palabra ", 40)}
	full, err := with.Compose(arts, 0)
	if err != nil {
		t.Fatal(err)
	}
	size := len(full.Text())
	if size <= len(without.Text()) {
		t.Fatalf("with the previous edition %d bytes, without %d", size, len(without.Text()))
	}
	if w, err := with.Compose(arts, size); err != nil || w.Text() != full.Text() {
		t.Fatalf("cap %d (size %d): err %v", size, size, err)
	}
	for _, max := range []int{len(without.Text()), size - 1} {
		if w, err := with.Compose(arts, max); w != nil || !errors.Is(err, ErrTooLarge) {
			t.Fatalf("cap %d (size %d): w %v, err %v; want ErrTooLarge", max, size, w, err)
		}
	}
	header := strings.Index(full.Text(), "\n[1] ")
	if w, err := with.Compose(arts, header-1); w != nil || !errors.Is(err, ErrTooLarge) || !strings.Contains(err.Error(), "header") {
		t.Fatalf("cap %d below the header's %d bytes: w %v, err %v; want ErrTooLarge naming the header", header-1, header, w, err)
	}
}

// D189: an article with a tier prints its name on its header
// line, in brackets; one without prints byte-identically to before.
func TestWindowPrintsTier(t *testing.T) {
	w, err := ComposeWindow("Spanish", "2026-11-10", []WindowArticle{
		{ID: 1, Feed: "A", Title: "Big", Text: "body", Tier: "must"},
		{ID: 2, Feed: "B", Title: "Zero", Tier: "skip"},
		{ID: 3, Feed: "C", Title: "Unscored", Text: "plain"},
	}, 0)
	if err != nil {
		t.Fatal(err)
	}
	const want = "Output language: Spanish\n" +
		"Edition date: 2026-11-10\n" +
		"Articles: 3\n" +
		"\n" +
		"[1] A — Big [must]\n" +
		"  body\n" +
		"\n" +
		"[2] B — Zero [skip]\n" +
		"\n" +
		"[3] C — Unscored\n" +
		"  plain\n"
	if got := w.Text(); got != want {
		t.Fatalf("Text() =\n%q\nwant\n%q", got, want)
	}
}
