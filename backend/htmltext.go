package main

import (
	"net/url"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/net/html"
)

// htmlText renders stored article HTML as plain text for a reader that has no
// browser (D93): block elements end lines, li lines start "- " (nested lists
// indent two spaces a level, at most maxListIndent levels), an absolute
// http(s) link whose href differs from its text reads "text (href)", an image
// reads "[image: alt]" or "[image]", script, style, noscript and template are
// dropped, whitespace collapses inside a line (pre keeps its own), at most one
// blank line separates blocks and leading and trailing blank lines are
// trimmed.
//
// limit is a byte budget (limit ≤ 0: none). The render stops at the first text
// that no longer fits in limit bytes stored, counting the lines with their
// line ends, the line in progress and every extra copy of text into a link
// nested in another, so a body shaped to amplify costs at most the budget.
// stopped reports that stop, which left text out: a stopped render is the
// start of the whole one, its last line cut at a character boundary and
// trimmed as a line end would trim it. The render is linear in src either
// way: the list indent is clamped and the token fallback keeps one link open
// at a time.
func htmlText(src string, limit int) (text string, stopped bool) {
	if src == "" {
		return "", false
	}
	w := &textWriter{limit: limit}
	doc, err := html.Parse(strings.NewReader(src))
	if err != nil {
		// The parser refuses input nested past its open-element limit. Never
		// fall back to the raw source (it would carry markup and script
		// text): render from the token stream instead.
		w.tokens(src)
	} else {
		w.walk(doc)
	}
	w.endLine()
	return strings.Join(w.lines, "\n"), w.stop
}

// paragraphTags are the blocks followed by a blank line; lineTags only end the
// line.
var (
	paragraphTags = map[string]bool{
		"p": true, "h1": true, "h2": true, "h3": true, "h4": true, "h5": true, "h6": true,
		"blockquote": true, "pre": true, "ul": true, "ol": true, "table": true, "hr": true,
		"figure": true, "dl": true, "details": true, "form": true, "fieldset": true,
	}
	lineTags = map[string]bool{
		"div": true, "li": true, "tr": true, "section": true, "article": true, "header": true,
		"footer": true, "nav": true, "aside": true, "main": true, "figcaption": true,
		"dt": true, "dd": true, "address": true, "summary": true, "caption": true,
		"thead": true, "tbody": true, "tfoot": true, "body": true,
	}
	droppedTags = map[string]bool{
		"script": true, "style": true, "noscript": true, "template": true, "head": true,
	}
)

// maxListIndent is the deepest list level that still indents: past it items
// keep that indent, so a hostile nest costs a bounded prefix per item.
const maxListIndent = 8

// textWriter is the small line builder: cur is the line in progress, lines the
// finished ones (an empty string is a blank line), blank a pending separator.
// With a positive limit, used counts the stored bytes outside cur (finished
// lines, their line ends, the extra link-capture copies) and stop ends the
// render at the first text that no longer fits.
type textWriter struct {
	lines    []string
	cur      strings.Builder
	prefixed int // bytes of cur that are list prefix, not text
	blank    bool
	pre      int
	depth    int // list nesting
	caps     []*strings.Builder
	limit    int
	used     int
	stop     bool
}

// spent is the budget's count: the stored bytes, the line in progress
// included.
func (w *textWriter) spent() int { return w.used + w.cur.Len() }

// commit appends a finished line, preceded by a blank one when blank.
func (w *textWriter) commit(line string, blank bool) {
	if w.stop {
		// The line the stop cut: it may have ended at endLine (trimming
		// spaces and tabs) or at preNewline (trimming carriage returns), so
		// trim all three to keep the render a prefix of the whole one.
		line = strings.TrimRight(line, " \t\r")
	}
	if blank {
		w.lines = append(w.lines, "")
		w.used++
	}
	w.lines = append(w.lines, line)
	w.used += len(line) + 1
}

func (w *textWriter) hasText() bool { return w.cur.Len() > w.prefixed }

// endLine finishes the line in progress, honouring a pending blank line.
func (w *textWriter) endLine() {
	if !w.hasText() {
		w.cur.Reset()
		w.prefixed = 0
		return
	}
	line := w.cur.String()
	w.cur.Reset()
	w.prefixed = 0
	line = strings.TrimRight(line, " \t")
	w.commit(line, w.blank && len(w.lines) > 0)
	w.blank = false
}

// paragraphBreak ends the line and asks for one blank line before the next.
func (w *textWriter) paragraphBreak() {
	w.endLine()
	w.blank = true
}

func (w *textWriter) text(s string) {
	if w.pre > 0 {
		parts := strings.Split(s, "\n")
		for i, p := range parts {
			if w.stop {
				return
			}
			if i > 0 {
				w.preNewline()
			}
			w.put(p)
		}
		return
	}
	collapsed := false
	var b strings.Builder
	for _, r := range s {
		if unicode.IsSpace(r) {
			collapsed = true
			continue
		}
		if collapsed && (w.hasText() || b.Len() > 0) && !w.endsInSpace(&b) {
			b.WriteByte(' ')
		}
		collapsed = false
		b.WriteRune(r)
	}
	if collapsed && (w.hasText() || b.Len() > 0) && !w.endsInSpace(&b) {
		b.WriteByte(' ')
	}
	w.put(b.String())
}

func (w *textWriter) endsInSpace(b *strings.Builder) bool {
	if b.Len() > 0 {
		return b.String()[b.Len()-1] == ' '
	}
	s := w.cur.String()
	return s == "" || s[len(s)-1] == ' '
}

// put appends already-collapsed text to the line and to every open link
// capture. Under a budget it writes what still fits, cut at a character
// boundary, and stops the render when that is not all of s.
func (w *textWriter) put(s string) {
	if s == "" || w.stop {
		return
	}
	if w.limit > 0 {
		// The line holds s once and every capture past the first holds it
		// again (links nest only across table cells; the first capture's
		// copy is the line's own text).
		copies := max(len(w.caps), 1)
		if room := (w.limit - w.spent()) / copies; len(s) > room {
			s = cutAt(s, room)
			w.stop = true
		}
		w.used += len(s) * (copies - 1)
	}
	w.cur.WriteString(s)
	for _, c := range w.caps {
		c.WriteString(s)
	}
}

// cutAt is s's longest prefix of at most n bytes that ends at a character
// boundary; n < len(s).
func cutAt(s string, n int) string {
	if n <= 0 {
		return ""
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// preNewline ends a line inside pre, keeping blank lines and indentation.
func (w *textWriter) preNewline() {
	line := strings.TrimRight(w.cur.String(), "\r")
	w.cur.Reset()
	w.prefixed = 0
	if line == "" {
		w.blank = len(w.lines) > 0
		return
	}
	w.commit(line, w.blank && len(w.lines) > 0)
	w.blank = false
}

func (w *textWriter) walk(n *html.Node) {
	if w.stop {
		return
	}
	switch n.Type {
	case html.TextNode:
		w.text(n.Data)
		return
	case html.ElementNode:
		w.element(n)
		return
	}
	w.children(n)
}

func (w *textWriter) children(n *html.Node) {
	for c := n.FirstChild; c != nil && !w.stop; c = c.NextSibling {
		w.walk(c)
	}
}

// listItem starts an li line with its "- " prefix, indented two spaces a
// nesting level up to maxListIndent levels.
func (w *textWriter) listItem() {
	w.endLine()
	w.cur.WriteString(strings.Repeat("  ", min(max(w.depth-1, 0), maxListIndent)) + "- ")
	w.prefixed = w.cur.Len()
}

func (w *textWriter) element(n *html.Node) {
	tag := n.Data
	switch {
	case droppedTags[tag]:
		return
	case tag == "br":
		switch {
		case w.pre > 0:
			w.preNewline()
		case w.hasText():
			w.endLine()
		default:
			w.blank = len(w.lines) > 0
		}
		return
	case tag == "img":
		alt := strings.Join(strings.Fields(attr(n, "alt")), " ")
		if alt != "" {
			w.put("[image: " + alt + "]")
		} else {
			w.put("[image]")
		}
		return
	case tag == "a":
		w.link(n)
		return
	case tag == "li":
		w.listItem()
		w.children(n)
		w.endLine()
		return
	case tag == "ul" || tag == "ol":
		w.paragraphBreakNested()
		w.depth++
		w.children(n)
		w.depth--
		w.paragraphBreakNested()
		return
	case tag == "pre":
		w.paragraphBreak()
		w.pre++
		w.children(n)
		w.pre--
		w.preNewline()
		w.paragraphBreak()
		return
	case tag == "hr":
		w.paragraphBreak()
		return
	case paragraphTags[tag]:
		w.paragraphBreak()
		w.children(n)
		w.paragraphBreak()
		return
	case lineTags[tag]:
		w.endLine()
		w.children(n)
		w.endLine()
		return
	}
	w.children(n)
}

// paragraphBreakNested separates a top-level list from its neighbours with a
// blank line but keeps a nested list tight under its item.
func (w *textWriter) paragraphBreakNested() {
	if w.depth == 0 {
		w.paragraphBreak()
		return
	}
	w.endLine()
}

func (w *textWriter) link(n *html.Node) {
	c := &strings.Builder{}
	w.caps = append(w.caps, c)
	w.children(n)
	w.caps = w.caps[:len(w.caps)-1]
	w.putLinkHref(strings.TrimSpace(c.String()), strings.TrimSpace(attr(n, "href")))
}

// putLinkHref appends a link's href after its already-written text, when the
// href is an absolute http(s) URL the text does not already show.
func (w *textWriter) putLinkHref(label, href string) {
	u, err := url.Parse(href)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return
	}
	switch label {
	case href:
	case "":
		w.put(href)
	default:
		w.put(" (" + href + ")")
	}
}

func attr(n *html.Node, key string) string {
	for _, a := range n.Attr {
		if a.Key == key {
			return a.Val
		}
	}
	return ""
}

// tokens renders src from the tokenizer alone, with no tree and so no depth
// limit. It applies the same block, list, link and image rules as walk and
// drops everything inside script, style, noscript, template and head.
func (w *textWriter) tokens(src string) {
	z := html.NewTokenizer(strings.NewReader(src))
	skip := ""      // the dropped element whose end tag is awaited
	var href string // the open link's href, "" when not an absolute http(s) one
	inLink := false
	for !w.stop {
		tt := z.Next()
		if tt == html.ErrorToken {
			return
		}
		switch tt {
		case html.TextToken:
			if skip == "" {
				w.text(string(z.Text()))
			}
		case html.StartTagToken, html.SelfClosingTagToken, html.EndTagToken:
			name, hasAttr := z.TagName()
			tag := string(name)
			if skip != "" {
				if tt == html.EndTagToken && tag == skip {
					skip = ""
				}
				continue
			}
			if tt == html.EndTagToken {
				w.tokenEnd(tag, &inLink, href)
				continue
			}
			attrs := map[string]string{}
			for hasAttr {
				var k, v []byte
				k, v, hasAttr = z.TagAttr()
				attrs[string(k)] = string(v)
			}
			switch {
			case droppedTags[tag]:
				if tt == html.StartTagToken {
					skip = tag
				}
			case tag == "a":
				if tt == html.StartTagToken {
					// One link open at a time, as in the parser's tree: an
					// <a> inside another closes it first.
					w.tokenEnd("a", &inLink, href)
					href = attrs["href"]
					inLink = true
					w.caps = append(w.caps, &strings.Builder{})
				}
			case tag == "br" || tag == "img":
				w.element(&html.Node{Type: html.ElementNode, Data: tag, Attr: attrList(attrs)})
			case tag == "li":
				w.listItem()
			case tag == "ul" || tag == "ol":
				w.paragraphBreakNested()
				w.depth++
			case tag == "pre":
				w.paragraphBreak()
				if tt == html.StartTagToken {
					w.pre++
				}
			case paragraphTags[tag]:
				w.paragraphBreak()
			case lineTags[tag]:
				w.endLine()
			}
		}
	}
}

func (w *textWriter) tokenEnd(tag string, inLink *bool, href string) {
	switch {
	case tag == "a":
		if *inLink && len(w.caps) > 0 {
			c := w.caps[len(w.caps)-1]
			w.caps = w.caps[:len(w.caps)-1]
			w.putLinkHref(strings.TrimSpace(c.String()), strings.TrimSpace(href))
		}
		*inLink = false
	case tag == "ul" || tag == "ol":
		w.depth = max(w.depth-1, 0)
		w.paragraphBreakNested()
	case tag == "pre":
		if w.pre > 0 {
			w.pre--
			w.preNewline()
		}
		w.paragraphBreak()
	case tag == "li" || lineTags[tag]:
		w.endLine()
	case paragraphTags[tag]:
		w.paragraphBreak()
	}
}

func attrList(m map[string]string) []html.Attribute {
	out := make([]html.Attribute, 0, len(m))
	for k, v := range m {
		out = append(out, html.Attribute{Key: k, Val: v})
	}
	return out
}
