// D159: window.go lays out the numbered window of articles a
// digest reads (the digest design §5.3): the model answers with an article's number, and
// drr resolves it here, so ids and links never come from the model.
package aitx

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

// ErrEmptyWindow: a digest's window holds no article. It is an error, never
// an empty edition: no article at all means the fetch loop is broken (spec
// §5.5).
var ErrEmptyWindow = errors.New("aitx: the digest window has no article")

// WindowArticle is one article of a digest's window: its id, its feed's
// title, its own title and link, and the short text the model reads (the
// caller cuts it). Tier is the article's relevance tier name ("skip",
// "maybe", "read", "must"), "" when it is unscored (D189).
type WindowArticle struct {
	ID                      int64
	Feed, Title, Link, Text string
	Tier                    string
}

// Window is a digest's input: the articles numbered 1..N in their order,
// the text the model reads, and the edition's date.
type Window struct {
	date string
	text string
	arts []WindowArticle
}

// Header is what a digest's window says above its articles: the output
// language and the edition's date, then, for a window sent to the model, the
// period it covers and the previous edition (D164). Measured on the
// operator's store, editions without them retold one story three days running
// from three sources and called a one-day window "the week"; the preamble's
// rule reads both.
type Header struct {
	Lang, Date string
	// From and To bound the period the window covers, printed in UTC to the
	// minute. With both zero the header names no period: a window rebuilt
	// from a batch's spec only to render its answer.
	From, To time.Time
	// Prev is the previous edition, nil with none.
	Prev *Previous
}

// Previous is a digest's previous edition as the next window shows it: its
// title and its plain text, which the caller cuts (D164).
type Previous struct{ Title, Text string }

// periodLayout is how the header prints the period's instants.
const periodLayout = "2006-01-02 15:04"

// ComposeWindow is Header{Lang: lang, Date: date}.Compose(arts, maxBytes): a
// window whose header names no period and no previous edition, as one rebuilt
// from a batch's spec to render its answer is.
func ComposeWindow(lang, date string, arts []WindowArticle, maxBytes int) (*Window, error) {
	return Header{Lang: lang, Date: date}.Compose(arts, maxBytes)
}

// Compose numbers arts 1..N in the order given and lays out the text the
// model reads:
//
//	Output language: <lang>
//	Edition date: <date>
//	Articles: <N>
//	Covers: the articles fetched from <from> to <to> UTC
//	Previous edition (<title>), already published:
//	  <a line of its text>
//	  …
//
//	[1] <feed> — <title> [<tier>]
//	  <text>
//
//	[2] …
//
// The tier is there when the article has one (D189). The Covers line is there when the header has a period, the previous block
// when it has a previous edition with text (D164); an article with no
// text has no text line. Every value (lang, date, the previous title, each
// line of the previous text, feed, title, text) is one line, its runs of
// whitespace one space, a blank line of the previous text is dropped, and the
// previous text's lines and an article's text line are indented by two
// spaces, so only the header's own lines and the entry headers start at
// column 0: no value, a text that opens with "[3] …" or "Articles: 1"
// included, can read as another article or a header line (D159). Date
// returns the date as the text has it. It returns ErrEmptyWindow for no
// article, and ErrTooLarge when the text, the header and its previous block
// included, is over maxBytes (no cap when maxBytes <= 0).
func (h Header) Compose(arts []WindowArticle, maxBytes int) (*Window, error) {
	if len(arts) == 0 {
		return nil, ErrEmptyWindow
	}
	date := oneLine(h.Date)
	var b strings.Builder
	fmt.Fprintf(&b, "Output language: %s\nEdition date: %s\nArticles: %d\n", oneLine(h.Lang), date, len(arts))
	if !h.From.IsZero() || !h.To.IsZero() {
		fmt.Fprintf(&b, "Covers: the articles fetched from %s to %s UTC\n",
			h.From.UTC().Format(periodLayout), h.To.UTC().Format(periodLayout))
	}
	h.Prev.write(&b)
	if maxBytes > 0 && b.Len() > maxBytes {
		return nil, fmt.Errorf("%w: the digest window's header passes %d bytes", ErrTooLarge, maxBytes)
	}
	for i, a := range arts {
		fmt.Fprintf(&b, "\n[%d] %s — %s", i+1, oneLine(a.Feed), oneLine(a.Title))
		if t := oneLine(a.Tier); t != "" {
			fmt.Fprintf(&b, " [%s]", t) // D189
		}
		b.WriteByte('\n')
		if s := oneLine(a.Text); s != "" {
			b.WriteString("  ")
			b.WriteString(s)
			b.WriteByte('\n')
		}
		if maxBytes > 0 && b.Len() > maxBytes {
			return nil, fmt.Errorf("%w: the digest window passes %d bytes at article %d of %d", ErrTooLarge, maxBytes, i+1, len(arts))
		}
	}
	return &Window{date: date, text: b.String(), arts: slices.Clone(arts)}, nil
}

// write lays out p's block of the header (Compose); nothing when p is nil or
// its text holds no line.
func (p *Previous) write(b *strings.Builder) {
	if p == nil {
		return
	}
	var lines []string
	for line := range strings.Lines(p.Text) {
		if s := oneLine(line); s != "" {
			lines = append(lines, s)
		}
	}
	if len(lines) == 0 {
		return
	}
	if title := oneLine(p.Title); title != "" {
		fmt.Fprintf(b, "Previous edition (%s), already published:\n", title)
	} else {
		b.WriteString("Previous edition, already published:\n")
	}
	for _, s := range lines {
		b.WriteString("  ")
		b.WriteString(s)
		b.WriteByte('\n')
	}
}

// oneLine is s with every run of whitespace one space, trimmed.
func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

// Text is what the model reads, the request's user message.
func (w *Window) Text() string { return w.text }

// Len is the number of articles, N.
func (w *Window) Len() int { return len(w.arts) }

// Date is the edition's date, as the text has it.
func (w *Window) Date() string { return w.date }
