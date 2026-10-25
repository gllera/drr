// D159: window.go lays out the numbered window of articles a
// digest reads (spec §5.3): the model answers with an article's number, and
// drr resolves it here, so ids and links never come from the model.
package aitx

import (
	"errors"
	"fmt"
	"slices"
	"strings"
)

// ErrEmptyWindow: a digest's window holds no article. It is an error, never
// an empty edition: no article at all means the fetch loop is broken (spec
// §5.5).
var ErrEmptyWindow = errors.New("aitx: the digest window has no article")

// WindowArticle is one article of a digest's window: its id, its feed's
// title, its own title and link, and the short text the model reads (the
// caller cuts it).
type WindowArticle struct {
	ID                      int64
	Feed, Title, Link, Text string
}

// Window is a digest's input: the articles numbered 1..N in their order,
// the text the model reads, and the edition's date.
type Window struct {
	date string
	text string
	arts []WindowArticle
}

// ComposeWindow numbers arts 1..N in the order given and lays out the text
// the model reads:
//
//	Output language: <lang>
//	Edition date: <date>
//	Articles: <N>
//
//	[1] <feed> — <title>
//	  <text>
//
//	[2] …
//
// An article with no text has no text line. Every value (lang, date, feed,
// title, text) is one line, its runs of whitespace one space, and a text
// line is indented by two spaces, so only the preamble's three lines and the
// entry headers start at column 0: no value, a text that opens with "[3] …"
// or "Articles: 1" included, can read as another article or a preamble line
// (D159). Date returns the date as the text has it. It returns
// ErrEmptyWindow for no article, and ErrTooLarge when the text is over
// maxBytes (no cap when maxBytes <= 0).
func ComposeWindow(lang, date string, arts []WindowArticle, maxBytes int) (*Window, error) {
	if len(arts) == 0 {
		return nil, ErrEmptyWindow
	}
	date = oneLine(date)
	var b strings.Builder
	fmt.Fprintf(&b, "Output language: %s\nEdition date: %s\nArticles: %d\n", oneLine(lang), date, len(arts))
	for i, a := range arts {
		fmt.Fprintf(&b, "\n[%d] %s — %s\n", i+1, oneLine(a.Feed), oneLine(a.Title))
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

// oneLine is s with every run of whitespace one space, trimmed.
func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

// Text is what the model reads, the request's user message.
func (w *Window) Text() string { return w.text }

// Len is the number of articles, N.
func (w *Window) Len() int { return len(w.arts) }

// Date is the edition's date, as the text has it.
func (w *Window) Date() string { return w.date }
