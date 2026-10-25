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
// reads "[image: alt]" or "[image]", script, style, noscript, template and
// title are dropped, whitespace collapses inside a line (pre keeps its own),
// at most one blank line separates blocks and leading and trailing blank
// lines are trimmed.
//
// limit is a byte budget (limit ≤ 0: none). The render stops at the first text
// that no longer fits in limit bytes stored, counting the lines with their
// line ends and the line in progress, so a body shaped to amplify costs at
// most the budget (the open link's copy of its text at most doubles it).
// stopped reports that stop, which left text out: a stopped render is the
// start of the whole one, its last line cut at a character boundary and
// trimmed as a line end would trim it.
//
// It renders from the tokenizer alone (tokens), never from html.Parse's tree,
// so its time and allocation are linear in src and no body can grow a tree it
// does not build (D111, which extends D94 R5's rule for excerpts to every
// render). The tags are read as they come rather than placed as a browser
// would: one link is open at a time, the list indent is clamped and a div
// inside an open p ends a line where a browser would end the paragraph.
func htmlText(src string, limit int) (text string, stopped bool) {
	return renderText(src, limit, false)
}

// htmlTextBare is htmlText with htmlExcerpt's bare rendering (D164):
// the same lines, but a link keeps only its text, whatever its href, and an
// image renders nothing, its alt included. A digest's previous edition is
// read this way: its source URLs and image alts tell the model nothing and
// would spend the window's budget (an old generator's edition links every
// story by absolute URL).
func htmlTextBare(src string, limit int) (text string, stopped bool) {
	return renderText(src, limit, true)
}

// renderText is htmlText's render, bare (htmlTextBare) or not.
func renderText(src string, limit int, bare bool) (text string, stopped bool) {
	if src == "" {
		return "", false
	}
	w := &textWriter{limit: limit, bare: bare}
	w.tokens(src)
	w.endLine()
	return w.out.String(), w.stop
}

// excerptSourceBytes is how much of a stored body htmlExcerpt reads.
const excerptSourceBytes = 32 << 10

// htmlExcerpt is a short one-line plain-text opening of an article (D94): the
// first excerptSourceBytes of src (cut at a character boundary) rendered like
// htmlText but bare (a link keeps its text only, an image renders nothing),
// every whitespace run collapsed to one space, then cut at maxChars
// characters with no space left at the end. truncated reports that the
// source cut, the render's byte budget or the character cut left text out.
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
	// droppedTags are the elements whose content is never text. A head is
	// not one: what it holds besides a title renders nothing, and a head left
	// open (no </head>) must not hide the body after it.
	droppedTags = map[string]bool{
		"script": true, "style": true, "noscript": true, "template": true, "title": true,
	}
)

// maxListIndent is the deepest list level that still indents: past it items
// keep that indent, so a hostile nest costs a bounded prefix per item.
const maxListIndent = 8

// textWriter is the small line builder: cur is the line in progress, out the
// finished lines joined by line ends (lines counts them; a blank line is an
// empty one), blank a pending separator, link the open link's text while
// inLink. With a positive limit, used counts the stored bytes outside cur
// (finished lines and their line ends) and stop ends the render at the first
// text that no longer fits. cur, scratch and link are reused.
type textWriter struct {
	out      strings.Builder
	lines    int
	cur      []byte
	prefixed int // bytes of cur that are list prefix, not text
	blank    bool
	pre      int
	depth    int // list nesting
	link     []byte
	inLink   bool
	scratch  []byte // text's collapsed run
	limit    int
	used     int
	stop     bool
	bare     bool // no image text and no link href (htmlExcerpt, htmlTextBare)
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

// put appends already-collapsed text to the line and, inside a link, to its
// text. Under a budget it writes what still fits, cut at a character
// boundary, and stops the render when that is not all of s.
func (w *textWriter) put[T string | []byte](s T) {
	if len(s) == 0 || w.stop {
		return
	}
	if room := w.limit - w.spent(); w.limit > 0 && len(s) > room {
		s = cutAt(s, room)
		w.stop = true
	}
	w.cur = append(w.cur, s...)
	if w.inLink {
		w.link = append(w.link, s...)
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

// tokens renders src from the tokenizer alone, with no tree and so no depth
// limit, and drops everything inside droppedTags. It reads a tag's name as
// its atom (every name it acts on is one) and only the attributes it renders,
// a's href and img's alt (and a font's, for foreignContent), so a tag costs
// the render no allocation of its own. A dropped element opens on a
// self-closing tag too (none of them is void, so a browser ignores the flag),
// except in foreign content, where the flag closes it (foreignContent); the
// skip counts its own tag's nesting: only a template can nest, since the
// tokenizer reads the others' content raw.
func (w *textWriter) tokens(src string) {
	z := html.NewTokenizer(strings.NewReader(src))
	skip := ""            // the dropped element whose end tag is awaited
	nested := 0           // skip's own start tags inside it, still open
	var href string       // the open link's href
	var fc foreignContent // the svg and math elements open
	for !w.stop {
		tt := z.Next()
		if tt == html.ErrorToken {
			// The end of src closes a link left open, as it closes every
			// element.
			w.endLink(href)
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
				switch {
				case tag != skip:
				case tt != html.EndTagToken:
					nested++
				case nested > 0:
					nested--
				default:
					skip = ""
				}
				continue
			}
			if tt == html.EndTagToken {
				fc.end(tag)
				w.tokenEnd(tag, href)
				continue
			}
			foreign := fc.start(z, tt, tag, hasAttr)
			switch {
			case droppedTags[tag]:
				// A script's skip stands even where the flag closes it.
				if tt == html.StartTagToken || !foreign || tag == "script" {
					skip = tag
				}
			case tag == "a":
				if tt == html.StartTagToken {
					// One link open at a time, as the HTML parser keeps it:
					// an <a> inside another closes it first.
					w.endLink(href)
					href = firstAttr(z, hasAttr, "href")
					w.inLink = true
					w.link = w.link[:0]
				}
			case tag == "br":
				w.br()
			case tag == "img":
				w.img(firstAttr(z, hasAttr, "alt"))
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

// firstAttr is the value of the current tag's first key attribute (a browser
// drops a duplicate), "" when it has none; more is TagName's report that
// attributes follow.
func firstAttr(z *html.Tokenizer, more bool, key string) string {
	for more {
		var k, v []byte
		k, v, more = z.TagAttr()
		if string(k) == key {
			return string(v)
		}
	}
	return ""
}

// foreignContent follows foreign content, the inside of an svg or a math
// element, as html.Parse places well-formed markup. There the parser honours
// a self-closing tag and lets no element read its text raw (NextIsNotRawText),
// so an svg's <title/> or <style/> closes at once and what follows is read as
// markup, not as one raw text awaiting an end tag that never comes. A script
// is the exception: it keeps its raw read and its skip wherever it stands, so
// a misread of where foreign content ends can cost the text after a <script/>
// but never render a script's own.
//
// Foreign content ends at an HTML element that breaks out of it (breakoutTags
// and a font with a color, face or size, as start tags, and breakoutTags as
// end tags, which close an element the svg is inside) and holds HTML again
// inside an integration point. Two counts stand in for the parser's stack, so
// the render keeps no state that grows with depth: the svg and math elements
// open and the integration points open inside them; content is foreign while
// the first exceeds the second. What the counts cannot order reads as foreign
// content (a foreignObject in an svg nested in an svg), where a self-closing
// title or style renders its text instead of dropping it.
type foreignContent struct {
	open, points int
}

var (
	// breakoutTags are the HTML elements that end foreign content: the
	// parser's list (x/net/html's breakout).
	breakoutTags = map[string]bool{
		"b": true, "big": true, "blockquote": true, "body": true, "br": true, "center": true,
		"code": true, "dd": true, "div": true, "dl": true, "dt": true, "em": true, "embed": true,
		"h1": true, "h2": true, "h3": true, "h4": true, "h5": true, "h6": true, "head": true,
		"hr": true, "i": true, "img": true, "li": true, "listing": true, "menu": true, "meta": true,
		"nobr": true, "ol": true, "p": true, "pre": true, "ruby": true, "s": true, "small": true,
		"span": true, "strong": true, "strike": true, "sub": true, "sup": true, "table": true,
		"tt": true, "u": true, "ul": true, "var": true,
	}
	// integrationPoints are the foreign elements whose content is HTML: svg's
	// foreignObject and desc, and MathML's text integration points. svg's
	// title is one too, but a title is dropped whole; annotation-xml is one
	// only with an HTML encoding, and is left foreign.
	integrationPoints = map[string]bool{
		"foreignobject": true, "desc": true, "mi": true, "mo": true, "mn": true, "ms": true, "mtext": true,
	}
)

// start notes a start or self-closing tag and reports whether it stands in
// foreign content.
func (f *foreignContent) start(z *html.Tokenizer, tt html.TokenType, tag string, hasAttr bool) bool {
	foreign := f.open > f.points
	if foreign && (breakoutTags[tag] || tag == "font" && fontBreaksOut(z, hasAttr)) {
		*f = foreignContent{}
		foreign = false
	}
	if foreign {
		if tag != "script" {
			z.NextIsNotRawText()
		}
		if tt == html.StartTagToken && integrationPoints[tag] {
			f.points++
		}
	}
	if tt == html.StartTagToken && (tag == "svg" || tag == "math") {
		f.open++
	}
	return foreign
}

// end notes an end tag.
func (f *foreignContent) end(tag string) {
	switch {
	case f.open > f.points && breakoutTags[tag]:
		*f = foreignContent{}
	case tag == "svg" || tag == "math":
		f.open = max(f.open-1, 0)
		f.points = min(f.points, f.open)
	case integrationPoints[tag]:
		f.points = max(f.points-1, 0)
	}
}

// fontBreaksOut reports a font tag with a color, face or size attribute, the
// font that ends foreign content; more is TagName's report that attributes
// follow.
func fontBreaksOut(z *html.Tokenizer, more bool) bool {
	for more {
		var k []byte
		k, _, more = z.TagAttr()
		switch string(k) {
		case "color", "face", "size":
			return true
		}
	}
	return false
}

// endLink ends the open link, if any: its href follows its text
// (putLinkHref).
func (w *textWriter) endLink(href string) {
	if w.inLink {
		w.inLink = false
		w.putLinkHref(bytes.TrimSpace(w.link), strings.TrimSpace(href))
	}
}

func (w *textWriter) tokenEnd(tag, href string) {
	switch {
	case tag == "a":
		w.endLink(href)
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
