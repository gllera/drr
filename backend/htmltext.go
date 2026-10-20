package main

import (
	"bytes"
	"net/url"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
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
// trimmed as a line end would trim it.
//
// It walks html.Parse's tree, which places misnested and unclosed markup as a
// browser would, unless parseTree refuses the tree: a body longer than
// treeSourceBytes, one that could make the parser's tree amplify (D94 R6) or
// one nested past the parser's open-element limit is rendered from its tokens
// instead, which keep one link open at a time; the list indent is clamped on
// both paths. The token path is linear in src. The tree path is not: the
// parser's own text merging is quadratic in the body's length (see
// treeSourceBytes), and only the cap bounds it (D94 R9).
func htmlText(src string, limit int) (text string, stopped bool) {
	if src == "" {
		return "", false
	}
	w := &textWriter{limit: limit}
	if doc := parseTree(src); doc != nil {
		w.walk(doc)
	} else {
		// Never fall back to the raw source (it would carry markup and
		// script text): render from the token stream instead.
		w.tokens(src)
	}
	w.endLine()
	return w.out.String(), w.stop
}

// treeSourceBytes is the longest body htmlText renders from html.Parse's
// tree; a longer one is rendered from its tokens (D94 R6, R9). It is what
// bounds the tree path's cost: x/net/html appends each text run to the text
// node before it by string concatenation, so text split by markup the parser
// ignores (x</h1> repeated) allocates quadratically in the body's length:
// 62 MB at 64 KiB, 245 MB at 128 KiB, 1.0 GB at 255 KiB (measured; the live
// heap stays under 9 MB).
const treeSourceBytes = 64 << 10

// maxOpenFormatting is the most formatting elements a body htmlText renders
// from html.Parse's tree may hold open at once (D94 R6).
const maxOpenFormatting = 8

// parseTree is html.Parse's tree of src, or nil when htmlText must render src
// from its tokens (D94 R6). The parser keeps the formatting elements (a, b,
// i, ...; formattingIndex) of its list of active formatting elements open
// across blocks: it re-creates each one a block closed whenever text or an
// inline element follows, so a body that leaves many open makes the tree grow
// as their number times the body's length (the final review's 32 KiB body of
// 500 <b id> tags: 1.66M nodes, ~260 MB, quadratic in the body's size).
// src goes to the tokens when it is longer than treeSourceBytes, when it
// holds more than maxOpenFormatting formatting elements open at once (start
// tags minus end tags per name, each floored at 0, self-closing tags
// ignored), and when the parser refuses it past its 512 open elements.
// Otherwise the parser reads treeInput's copy of src, which keeps the tree's
// size proportional to the body's on every shape the count misses; the
// parser's time and allocation stay bounded only by treeSourceBytes.
func parseTree(src string) *html.Node {
	if len(src) > treeSourceBytes {
		return nil
	}
	in, ok := treeInput(src)
	if !ok {
		return nil
	}
	doc, err := html.Parse(strings.NewReader(in))
	if err != nil {
		return nil
	}
	return doc
}

// treeInput is parseTree's one token pass: it counts the formatting elements
// open at once, answering !ok past maxOpenFormatting, and copies src for the
// parser without its formatting tags other than a's, without any attribute
// but an a's first href (writeLinkStart) and html's and body's, and with
// every '<' in text escaped.
//
// The count alone is a heuristic: the parser keeps formatting elements open
// past the end tags the count subtracts and opens tags the count skips. A
// self-closing <b/> opens a b; an end tag inside a table cell cannot reach a b
// opened before the cell; the end tag of a b around nine nested blocks leaves
// a copy open past the adoption agency's eight rounds; and text this
// tokenizer reads as raw (a style inside svg) is markup to the parser. Each
// grows html.Parse's tree past a million nodes from 32-64 KiB, and the first
// three pass the default sanitizer (TestHTMLTextTreeInputDefusesFormatting).
//
// The copy closes all of them. The formatting elements other than a render as
// their children (walk passes through them), so dropping them changes no
// text, and the parser's list then holds no more than an a or so after its
// last marker (an a start tag closes the a before it). Escaping '<' leaves the
// parser no tag this pass did not see: in text and RCDATA it decodes back to
// '<', and only inside the raw-text elements does it stay "&lt;" (script,
// style and noscript are dropped; xmp, iframe, noembed, noframes and
// plaintext show it). Comments are dropped; the doctype is kept, since it
// sets the parser's quirks mode.
//
// The copy renders differently in a few more places, all in markup #sanitize
// strips: markup this tokenizer read as raw text inside svg, math or select
// is escaped, so it renders as visible text where the parser would have
// built elements; CDATA in foreign content, a comment to this tokenizer, is
// lost; and a dropped formatting tag before a leading <title> lets the
// parser move that title into head, where walk drops it.
func treeInput(src string) (in string, ok bool) {
	z := html.NewTokenizer(strings.NewReader(src))
	var b strings.Builder
	b.Grow(len(src))
	var open [formattingNames]int
	total := 0
	for {
		tt := z.Next()
		switch tt {
		case html.ErrorToken:
			return b.String(), true
		case html.TextToken:
			raw := z.Raw()
			for i := bytes.IndexByte(raw, '<'); i >= 0; i = bytes.IndexByte(raw, '<') {
				b.Write(raw[:i])
				b.WriteString("&lt;")
				raw = raw[i+1:]
			}
			b.Write(raw)
		case html.DoctypeToken:
			b.Write(z.Raw())
		case html.StartTagToken, html.EndTagToken, html.SelfClosingTagToken:
			raw := z.Raw()
			name, more := z.TagName() // lower-cases the name inside raw too
			i := formattingIndex(name)
			switch {
			case i < 0:
			case tt == html.StartTagToken:
				open[i]++
				if total++; total > maxOpenFormatting {
					return "", false
				}
			case tt == html.EndTagToken && open[i] > 0:
				open[i]--
				total--
			}
			switch {
			case i > 0: // a formatting tag other than a: dropped
			case tt == html.EndTagToken:
				b.Write(raw)
			case i == 0:
				writeLinkStart(&b, z, more)
			case string(name) == "html" || string(name) == "body":
				b.WriteByte('<')
				b.Write(name)
				b.WriteByte('>')
			default:
				b.Write(raw)
			}
		}
	}
}

// writeLinkStart writes the current a start tag for the parser with its first
// href only (the one walk reads), or as a bare <a> without one (D94 R8): the
// parser clones an a with all its attributes each time it re-creates it, so
// one a carrying 32 KiB of attributes cost 1.1 GB from 64 KiB.
func writeLinkStart(b *strings.Builder, z *html.Tokenizer, more bool) {
	for more {
		var k, v []byte
		k, v, more = z.TagAttr()
		if string(k) == "href" {
			b.WriteString(`<a href="`)
			b.WriteString(html.EscapeString(string(v)))
			b.WriteString(`">`)
			return
		}
	}
	b.WriteString("<a>")
}

// formattingNames is how many formatting elements HTML has.
const formattingNames = 14

// formattingIndex numbers HTML's formatting elements, the ones html.Parse
// keeps in its list of active formatting elements: 0 for a, 1 to 13 for the
// others, -1 for any other tag name (the tokenizer's, lower case).
func formattingIndex(name []byte) int {
	switch string(name) {
	case "a":
		return 0
	case "b":
		return 1
	case "big":
		return 2
	case "code":
		return 3
	case "em":
		return 4
	case "font":
		return 5
	case "i":
		return 6
	case "nobr":
		return 7
	case "s":
		return 8
	case "small":
		return 9
	case "strike":
		return 10
	case "strong":
		return 11
	case "tt":
		return 12
	case "u":
		return 13
	}
	return -1
}

// excerptSourceBytes is how much of a stored body htmlExcerpt reads.
const excerptSourceBytes = 32 << 10

// htmlExcerpt is a short one-line plain-text opening of an article (D94): the
// first excerptSourceBytes of src (cut at a character boundary) rendered like
// htmlText's token renderer but bare (a link keeps its text only, an image
// renders nothing), every whitespace run collapsed to one space, then cut at
// maxChars characters with no space left at the end. truncated reports that
// the source cut, the render's byte budget or the character cut left text
// out. It never builds html.Parse's tree, whose formatting elements a hostile
// body can make grow quadratically (D94 R5): an excerpt is one line, so the
// tree's placement of misnested blocks has nothing to add.
func htmlExcerpt(src string, maxChars int) (excerpt string, truncated bool) {
	if len(src) > excerptSourceBytes {
		n := excerptSourceBytes
		for n > 0 && !utf8.RuneStart(src[n]) {
			n--
		}
		src = src[:n]
		truncated = true
	}
	if src == "" {
		return "", truncated
	}
	w := &textWriter{limit: articleTextBudget(maxChars), bare: true}
	w.tokens(src)
	w.endLine()
	truncated = truncated || w.stop
	text := strings.Join(strings.Fields(w.out.String()), " ")
	text, cut := truncateRunes(text, maxChars)
	// A cut after a word leaves its space behind.
	return strings.TrimRight(text, " "), truncated || cut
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

// textWriter is the small line builder: cur is the line in progress, out the
// finished lines joined by line ends (lines counts them; a blank line is an
// empty one), blank a pending separator. With a positive limit, used counts
// the stored bytes outside cur (finished lines, their line ends, the extra
// link-capture copies) and stop ends the render at the first text that no
// longer fits. cur and scratch are reused from line to line.
type textWriter struct {
	out      strings.Builder
	lines    int
	cur      []byte
	prefixed int // bytes of cur that are list prefix, not text
	blank    bool
	pre      int
	depth    int // list nesting
	caps     []*[]byte
	scratch  []byte // text's collapsed run
	limit    int
	used     int
	stop     bool
	bare     bool // no image text and no link href (htmlExcerpt)
}

// spent is the budget's count: the stored bytes, the line in progress
// included, and the blank line a pending separator will store before it.
func (w *textWriter) spent() int {
	n := w.used + len(w.cur)
	if w.blank && w.lines > 0 {
		n++
	}
	return n
}

// commit appends a finished line, preceded by a blank one when blank.
func (w *textWriter) commit(line []byte, blank bool) {
	if w.stop {
		// The line the stop cut: it may have ended at endLine (trimming
		// spaces and tabs) or at preNewline (trimming carriage returns), so
		// trim all three to keep the render a prefix of the whole one.
		line = bytes.TrimRight(line, " \t\r")
	}
	if blank {
		w.addLine(nil)
		w.used++
	}
	w.addLine(line)
	w.used += len(line) + 1
}

// addLine writes one line to out, after a line end unless it is the first.
func (w *textWriter) addLine(line []byte) {
	if w.lines > 0 {
		w.out.WriteByte('\n')
	}
	w.out.Write(line)
	w.lines++
}

func (w *textWriter) hasText() bool { return len(w.cur) > w.prefixed }

// endLine finishes the line in progress, honouring a pending blank line.
func (w *textWriter) endLine() {
	if w.hasText() {
		w.commit(bytes.TrimRight(w.cur, " \t"), w.blank && w.lines > 0)
		w.blank = false
	}
	w.cur = w.cur[:0]
	w.prefixed = 0
}

// paragraphBreak ends the line and asks for one blank line before the next.
func (w *textWriter) paragraphBreak() {
	w.endLine()
	w.blank = true
}

func (w *textWriter) text(s string) {
	if w.pre > 0 {
		for i := 0; !w.stop; i++ {
			line, rest, more := strings.Cut(s, "\n")
			if i > 0 {
				w.preNewline()
			}
			w.put(line)
			if !more {
				return
			}
			s = rest
		}
		return
	}
	collapsed := false
	b := w.scratch[:0]
	for _, r := range s {
		if unicode.IsSpace(r) {
			collapsed = true
			continue
		}
		if collapsed && (w.hasText() || len(b) > 0) && !w.endsInSpace(b) {
			b = append(b, ' ')
		}
		collapsed = false
		b = utf8.AppendRune(b, r)
	}
	if collapsed && (w.hasText() || len(b) > 0) && !w.endsInSpace(b) {
		b = append(b, ' ')
	}
	w.scratch = b
	w.put(b)
}

func (w *textWriter) endsInSpace(b []byte) bool {
	if len(b) > 0 {
		return b[len(b)-1] == ' '
	}
	return len(w.cur) == 0 || w.cur[len(w.cur)-1] == ' '
}

// put appends already-collapsed text to the line and to every open link
// capture. Under a budget it writes what still fits, cut at a character
// boundary, and stops the render when that is not all of s.
func (w *textWriter) put[T string | []byte](s T) {
	if len(s) == 0 || w.stop {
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
	w.cur = append(w.cur, s...)
	for _, c := range w.caps {
		*c = append(*c, s...)
	}
}

// cutAt is s's longest prefix of at most n bytes that ends at a character
// boundary; n < len(s).
func cutAt[T string | []byte](s T, n int) T {
	if n <= 0 {
		return s[:0]
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// preNewline ends a line inside pre, keeping blank lines and indentation.
func (w *textWriter) preNewline() {
	line := bytes.TrimRight(w.cur, "\r")
	w.prefixed = 0
	if len(line) == 0 {
		w.cur = w.cur[:0]
		w.blank = w.lines > 0
		return
	}
	w.commit(line, w.blank && w.lines > 0)
	w.cur = w.cur[:0]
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
	for range min(max(w.depth-1, 0), maxListIndent) {
		w.cur = append(w.cur, "  "...)
	}
	w.cur = append(w.cur, "- "...)
	w.prefixed = len(w.cur)
}

func (w *textWriter) element(n *html.Node) {
	tag := n.Data
	switch {
	case droppedTags[tag]:
		return
	case tag == "br":
		w.br()
		return
	case tag == "img":
		w.img(attr(n, "alt"))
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

// br ends the line: inside pre as its line end, else as a line break that
// leaves a blank line when no text preceded it.
func (w *textWriter) br() {
	switch {
	case w.pre > 0:
		w.preNewline()
	case w.hasText():
		w.endLine()
	default:
		w.blank = w.lines > 0
	}
}

// img writes an image's alt text, or [image] without one; nothing when bare.
func (w *textWriter) img(alt string) {
	if w.bare {
		return
	}
	if alt = strings.Join(strings.Fields(alt), " "); alt != "" {
		w.put("[image: " + alt + "]")
	} else {
		w.put("[image]")
	}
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
	c := new([]byte)
	w.caps = append(w.caps, c)
	w.children(n)
	w.caps = w.caps[:len(w.caps)-1]
	w.putLinkHref(bytes.TrimSpace(*c), strings.TrimSpace(attr(n, "href")))
}

// putLinkHref appends a link's href after its already-written text, when the
// href is an absolute http(s) URL the text does not already show.
func (w *textWriter) putLinkHref(label []byte, href string) {
	if w.bare {
		return
	}
	u, err := url.Parse(href)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return
	}
	switch {
	case string(label) == href:
	case len(label) == 0:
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
// drops everything inside script, style, noscript, template and head. It
// reads a tag's name as its atom (every name it acts on is one) and only the
// attributes it renders, a's href and img's alt, so a tag costs no
// allocation.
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
			tag := atom.Lookup(name).String()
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
					href = lastAttr(z, hasAttr, "href")
					inLink = true
					w.caps = append(w.caps, new([]byte))
				}
			case tag == "br":
				w.br()
			case tag == "img":
				w.img(lastAttr(z, hasAttr, "alt"))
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

// lastAttr is the value of the current tag's last key attribute, "" when it
// has none; more is TagName's report that attributes follow.
func lastAttr(z *html.Tokenizer, more bool, key string) string {
	val := ""
	for more {
		var k, v []byte
		k, v, more = z.TagAttr()
		if string(k) == key {
			val = string(v)
		}
	}
	return val
}

func (w *textWriter) tokenEnd(tag string, inLink *bool, href string) {
	switch {
	case tag == "a":
		if *inLink && len(w.caps) > 0 {
			c := w.caps[len(w.caps)-1]
			w.caps = w.caps[:len(w.caps)-1]
			w.putLinkHref(bytes.TrimSpace(*c), strings.TrimSpace(href))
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
