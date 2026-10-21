package mod

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"slices"
	"strings"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// The HTML parser's amplification guard (D110, extending D94 to the write
// path).
//
// x/net/html keeps the formatting elements (a, b, big, code, em, font, i,
// nobr, s, small, strike, strong, tt, u) a block closed in its list of active
// formatting elements, and clones every one of them, attributes and all,
// before the next text or inline element: content that leaves many distinct
// ones open makes the tree grow as their number times the content's length.
// 500 distinct <b id> elements followed by <p> blocks allocate 1.2 GB from
// 64 KiB; a <font color> per CMS edit, 437 MB from 32 KiB; one <b> carrying
// 2,000 attributes, 1.3 GB from 64 KiB. The parser's own limits do not help:
// it keeps three identical elements (its Noah's Ark clause) but any number of
// distinct ones, and its 512 open elements bound one reconstruction, not
// their count.
//
// Amplifies is a linear token pass that refuses such content before any tree
// is built: ParseBodyFragment returns ErrAmplifies for it, and the fetch
// pipeline defuses an item it flags before its first step (Defuse).
// #readability refuses a page it flags.
//
// Both limits sit five times above the most TestHTMLAmplifyProbe measured over
// 76 public feeds (2026-10-21): at most 6 elements active and 0.35 clone units
// a byte over 2,633 item contents as the feeds sent them, 4 and 0.10 over 578
// of their article pages, 3 and 0.14 over the 2,533 bodies they stored.
const (
	// maxActiveFormatting is the most formatting elements the parser may hold
	// active at once.
	maxActiveFormatting = 32
	// cloneBudgetPerByte and cloneBudgetBase bound what all the
	// reconstructions and adoption-agency runs of a body may clone, counting
	// an element one plus its attributes, the parser's copies of it: the cap
	// alone leaves 16 distinct <b> elements over 1 MiB of <p> blocks
	// allocating 743 MB, and one <b> carrying many attributes under it.
	cloneBudgetPerByte = 2
	cloneBudgetBase    = 64 << 10
	// noahsArk is how many identical formatting elements the parser keeps
	// active; a fourth drops the earliest.
	noahsArk = 3
	// adoptionRounds is the adoption agency's outer loop limit: one run
	// clones each active formatting element at most once a round.
	adoptionRounds = 8
)

// ErrAmplifies is ParseBodyFragment's refusal of content Amplifies flags. Its
// callers leave such content untouched, as they do content that does not
// parse.
var ErrAmplifies = errors.New("content could amplify the HTML parser's tree")

// Amplifies reports whether html.Parse's tree of content could grow out of
// proportion to content: it could hold more than maxActiveFormatting
// formatting elements active, or everything its reconstructions and
// adoption-agency runs could clone exceeds the clone budget, or content
// holds markup the parser could read where a plain tokenizer reads text (see
// scanTree). It errs on the side of flagging: ordinary feed content stays
// far below both limits.
func Amplifies(content string) bool {
	return scanTree(strings.NewReader(content), len(content)).reason != ""
}

// treeScan is scanTree's verdict. reason is empty when the content passed;
// active is the most formatting elements it counted active at once and
// clones the clone units it spent, both up to the token that decided.
type treeScan struct {
	reason         string
	active, clones int64
}

// scanTree tokenizes n bytes of HTML from r once and models what x/net/html's
// tree construction could do with its formatting elements, rounding every
// unknown towards flagging:
//
//   - A formatting start tag, self-closing or not, opens an element of its
//     family: its name and its sorted attributes, the parser's identity for
//     the Noah's Ark clause. A family counts at most noahsArk elements.
//   - Only a clean close takes one away: an end tag that names the element
//     on top of the scan's stack. The scan pushes every element but the void
//     ones and pops on clean closes alone, so its stack holds at least
//     everything the parser's does above a formatting element. A stray end
//     tag is the parser's adoption agency, which can leave the element active
//     (an end tag inside a table cell cannot reach a b opened outside it, and
//     the agency gives up after adoptionRounds nested blocks), and is charged
//     adoptionRounds times the active weight: the active elements' clone
//     units, one plus its attributes each.
//   - An a start tag closes the a before it unless a cell, caption,
//     template, object, applet or marquee opened after that a is still open,
//     whose marker hides it from the parser, or an svg or math element may
//     still be open: there the parser may read the tag as that element's own
//     a, which closes nothing and leaves the link before it active.
//   - Every token is charged the active weight: the most one reconstruction
//     before it could clone.
//
// Inside svg and math the parser reads the raw-text elements (script, style,
// title, textarea and the rest) as markup and CDATA sections as text, which
// a tokenizer cannot see. While an svg or math element may still be open,
// raw text holding anything markup could start with ('<' and a letter, '/',
// '!' or '?', outside a closed CDATA section) and a CDATA section the
// tokenizer's comment ends early are refused outright. A frame closes on its
// end tag only while nothing could have opened an HTML element inside it: no
// start tag inside one of its integration points (foreignObject, desc, title,
// mi, mo, mn, ms, mtext, annotation-xml), where the parser reads HTML.
func scanTree(r io.Reader, n int) treeScan {
	return scanTreeWithin(r, maxActiveFormatting, cloneBudgetPerByte*int64(n)+cloneBudgetBase)
}

// scanTreeWithin is scanTree with the cap and the clone budget given.
func scanTreeWithin(r io.Reader, maxActive, budget int64) treeScan {
	s := &treeScanner{
		z:         html.NewTokenizer(r),
		names:     map[string]uint32{},
		fams:      map[string]int32{},
		maxActive: maxActive,
		limit:     budget,
	}
	return s.run()
}

type treeScanner struct {
	z      *html.Tokenizer
	stack  []openElem
	names  map[string]uint32 // the tag names without an atom, numbered
	fams   map[string]int32  // family key → index into famN and famW
	famN   []int64           // elements of the family still open
	famW   []int64           // 1 + the family's attributes
	active int64             // the formatting elements counted active
	weight int64             // their clone units
	max    int64             // the most active at once
	clones int64
	// maxActive and limit are the cap and the clone budget.
	maxActive, limit int64
	// markers counts the open elements that put a marker on the parser's
	// list; liveA holds the stack indices of the a elements still counted.
	markers int32
	liveA   []int
	frames  []foreignFrame
	rawNext bool // the next text token is a raw-text element's body
	key     []byte
	attrs   []tagAttr
}

// openElem is one element on the scan's stack, small: content can leave one
// open per three bytes.
type openElem struct {
	tag  uint32 // its atom, or its number in names with unknownTag set
	fam  int32  // the formatting family, -1 for any other element
	mark int32  // the open markers when an a was pushed
	live bool   // still counted in its family
}

// unknownTag marks an openElem tag that numbers a name without an atom; an
// atom never has its top bit set.
const unknownTag = 1 << 31

// tag returns the tag openElem stores for the current tag, numbering a new
// name when add is set; ok is false for a name without an atom never added.
func (s *treeScanner) tag(a atom.Atom, name []byte, add bool) (tag uint32, ok bool) {
	if a != 0 {
		return uint32(a), true
	}
	if tag, ok = s.names[string(name)]; ok || !add {
		return tag, ok
	}
	tag = uint32(len(s.names)) | unknownTag
	s.names[string(name)] = tag
	return tag, true
}

// foreignFrame is an svg or math element the parser may still have open.
type foreignFrame struct {
	root  atom.Atom
	ips   []atom.Atom // its integration points open, innermost last
	dirty bool        // a start tag came inside one of them
}

type tagAttr struct{ k, v []byte }

func (s *treeScanner) run() treeScan {
	for {
		tt := s.z.Next()
		rawBody := s.rawNext
		s.rawNext = false
		switch tt {
		case html.ErrorToken:
			return s.verdict("")
		case html.TextToken:
			if rawBody && len(s.frames) > 0 && markupInRawText(s.z.Raw()) {
				return s.verdict("raw text inside svg or math holds markup")
			}
		case html.CommentToken:
			if raw := s.z.Raw(); len(s.frames) > 0 && bytes.HasPrefix(raw, []byte("<![CDATA[")) && !bytes.HasSuffix(raw, []byte("]]>")) {
				return s.verdict("CDATA inside svg or math outruns its comment")
			}
		case html.StartTagToken, html.SelfClosingTagToken:
			s.start(tt == html.SelfClosingTagToken)
		case html.EndTagToken:
			s.end()
		}
		s.clones += s.weight
		s.max = max(s.max, s.active)
		if s.max > s.maxActive {
			return s.verdict("too many formatting elements open")
		}
		if s.clones > s.limit {
			return s.verdict("formatting elements reopened too often")
		}
	}
}

func (s *treeScanner) verdict(reason string) treeScan {
	return treeScan{reason: reason, active: s.max, clones: s.clones}
}

func (s *treeScanner) start(selfClosing bool) {
	name, hasAttr := s.z.TagName()
	a := atom.Lookup(name)
	if n := len(s.frames); n > 0 && len(s.frames[n-1].ips) > 0 {
		s.frames[n-1].dirty = true
	}
	s.rawNext = rawTextElement(a)

	e := openElem{fam: -1}
	e.tag, _ = s.tag(a, name, true)
	if formattingElement(a) {
		if a == atom.A || a == atom.Nobr {
			// Its start tag runs the adoption agency for the one before it.
			s.clones += adoptionRounds * s.weight
		}
		if a == atom.A && len(s.frames) == 0 {
			s.closePreviousA()
		}
		e.fam, e.live = s.family(name, hasAttr), true
		s.count(e.fam, 1)
	}
	if voidElement(a) {
		return
	}
	if markerElement(a) {
		s.markers++
	}
	if a == atom.A {
		e.mark = s.markers
		s.liveA = append(s.liveA, len(s.stack))
	}
	s.stack = append(s.stack, e)

	if selfClosing {
		return // the parser closes a self-closing svg, math or foreign element at once
	}
	switch {
	case a == atom.Svg || a == atom.Math:
		s.frames = append(s.frames, foreignFrame{root: a})
	case len(s.frames) > 0 && integrationPoint(a):
		f := &s.frames[len(s.frames)-1]
		f.ips = append(f.ips, a)
	}
}

func (s *treeScanner) end() {
	name, _ := s.z.TagName()
	a := atom.Lookup(name)
	if n := len(s.frames); n > 0 {
		f := &s.frames[n-1]
		switch {
		case len(f.ips) > 0:
			if a != 0 && f.ips[len(f.ips)-1] == a {
				f.ips = f.ips[:len(f.ips)-1]
			}
		case !f.dirty && a == f.root:
			s.frames = s.frames[:n-1]
		}
	}

	top := len(s.stack) - 1
	if tag, ok := s.tag(a, name, false); top < 0 || !ok || s.stack[top].tag != tag {
		if formattingElement(a) {
			s.clones += adoptionRounds * s.weight
		}
		return
	}
	e := s.stack[top]
	s.stack = s.stack[:top]
	if e.live {
		s.count(e.fam, -1)
	}
	if markerElement(a) {
		s.markers--
	}
	if n := len(s.liveA); n > 0 && s.liveA[n-1] == top {
		s.liveA = s.liveA[:n-1]
	}
}

// closePreviousA uncounts the innermost a still counted when no marker opened
// after it is still open: the parser closes it before it inserts the new one.
// start calls it only while no svg or math element may be open: only then is
// an a start tag sure to be an HTML one.
func (s *treeScanner) closePreviousA() {
	n := len(s.liveA)
	if n == 0 {
		return
	}
	e := &s.stack[s.liveA[n-1]]
	if e.mark != s.markers {
		return
	}
	e.live = false
	s.count(e.fam, -1)
	s.liveA = s.liveA[:n-1]
}

// family returns the index of the current start tag's formatting family,
// adding it on first sight: the tag name and its attributes, sorted, as the
// parser compares them.
func (s *treeScanner) family(name []byte, hasAttr bool) int32 {
	s.attrs = s.attrs[:0]
	for more := hasAttr; more; {
		var k, v []byte
		k, v, more = s.z.TagAttr()
		s.attrs = append(s.attrs, tagAttr{k, v})
	}
	// The tokenizer drops a repeated name, so the names alone order them.
	slices.SortFunc(s.attrs, func(x, y tagAttr) int { return bytes.Compare(x.k, y.k) })
	s.key = append(s.key[:0], name...)
	for _, at := range s.attrs {
		s.key = binary.AppendUvarint(s.key, uint64(len(at.k)))
		s.key = append(s.key, at.k...)
		s.key = binary.AppendUvarint(s.key, uint64(len(at.v)))
		s.key = append(s.key, at.v...)
	}
	if id, ok := s.fams[string(s.key)]; ok {
		return id
	}
	id := int32(len(s.famN))
	s.fams[string(s.key)] = id
	s.famN = append(s.famN, 0)
	s.famW = append(s.famW, 1+int64(len(s.attrs)))
	return id
}

// count moves a family's open elements by d and the active count and weight
// with them: past noahsArk an element adds nothing.
func (s *treeScanner) count(fam int32, d int64) {
	before := min(s.famN[fam], noahsArk)
	s.famN[fam] += d
	moved := min(s.famN[fam], noahsArk) - before
	s.active += moved
	s.weight += moved * s.famW[fam]
}

// markupInRawText reports whether a raw-text element's body holds anything a
// markup reading could take for a tag, a comment or a declaration: a '<'
// followed by a letter, '/', '!' or '?', outside a CDATA section closed
// inside the body. A '<' before anything else is text either way.
func markupInRawText(b []byte) bool {
	for {
		i := bytes.IndexByte(b, '<')
		if i < 0 || i+1 == len(b) {
			return false
		}
		switch c := b[i+1]; {
		case 'a' <= c && c <= 'z', 'A' <= c && c <= 'Z', c == '/', c == '?':
			return true
		case c == '!':
			rest, ok := bytes.CutPrefix(b[i:], []byte("<![CDATA["))
			if !ok {
				return true
			}
			j := bytes.Index(rest, []byte("]]>"))
			if j < 0 {
				return true
			}
			b = rest[j+3:]
		default:
			b = b[i+1:]
		}
	}
}

// formattingElement reports whether a is one of the formatting elements the
// parser keeps in its list of active formatting elements.
func formattingElement(a atom.Atom) bool {
	switch a {
	case atom.A, atom.B, atom.Big, atom.Code, atom.Em, atom.Font, atom.I, atom.Nobr,
		atom.S, atom.Small, atom.Strike, atom.Strong, atom.Tt, atom.U:
		return true
	}
	return false
}

// voidElement reports whether the parser closes an element named a as soon as
// it opens it in HTML content.
func voidElement(a atom.Atom) bool {
	switch a {
	case atom.Area, atom.Base, atom.Basefont, atom.Bgsound, atom.Br, atom.Col, atom.Embed,
		atom.Frame, atom.Hr, atom.Image, atom.Img, atom.Input, atom.Keygen, atom.Link,
		atom.Meta, atom.Param, atom.Source, atom.Track, atom.Wbr:
		return true
	}
	return false
}

// markerElement reports whether the parser puts a marker on its list of
// active formatting elements when it opens a, hiding what came before.
func markerElement(a atom.Atom) bool {
	switch a {
	case atom.Applet, atom.Caption, atom.Marquee, atom.Object, atom.Td, atom.Template, atom.Th:
		return true
	}
	return false
}

// rawTextElement reports whether the tokenizer reads a's content as raw text.
func rawTextElement(a atom.Atom) bool {
	switch a {
	case atom.Iframe, atom.Noembed, atom.Noframes, atom.Noscript, atom.Plaintext,
		atom.Script, atom.Style, atom.Textarea, atom.Title, atom.Xmp:
		return true
	}
	return false
}

// integrationPoint reports whether the parser reads HTML start tags inside a
// when a is an svg or math element.
func integrationPoint(a atom.Atom) bool {
	switch a {
	case atom.Foreignobject, atom.Desc, atom.Title, atom.Mi, atom.Mo, atom.Mn, atom.Ms,
		atom.Mtext, atom.AnnotationXml:
		return true
	}
	return false
}

// Defuse returns a copy of content Amplifies never flags, for an item the
// pipeline must not parse as it came (D110): the formatting tags other
// than a's go (their text stays), an a keeps only its first href, comments
// go and every '<' in text is escaped, so the parser sees no tag this pass
// did not. Should the links alone still flag the copy, a second copy drops
// them too. Every other tag stays as written.
func Defuse(content string) string {
	if out := defuse(content, true); !Amplifies(out) {
		return out
	}
	return defuse(content, false)
}

func defuse(src string, keepLinks bool) string {
	z := html.NewTokenizer(strings.NewReader(src))
	var b strings.Builder
	b.Grow(len(src))
	for {
		switch tt := z.Next(); tt {
		case html.ErrorToken:
			return b.String()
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
		case html.CommentToken:
		default:
			raw := z.Raw()
			name, more := z.TagName()
			switch a := atom.Lookup(name); {
			case !formattingElement(a):
				b.Write(raw)
			case a != atom.A || !keepLinks:
			case tt == html.EndTagToken:
				b.WriteString("</a>")
			default:
				writeDefusedLink(&b, z, more)
			}
		}
	}
}

// writeDefusedLink writes the current a start tag with its first href only,
// or as a bare <a> without one.
func writeDefusedLink(b *strings.Builder, z *html.Tokenizer, more bool) {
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
