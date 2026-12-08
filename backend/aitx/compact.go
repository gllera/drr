// D140: compact.go turns article HTML into the compact text the model
// reads, with links and images as ids (the AI-transforms design §5.2), and code blocks with their
// lines for a summary (D156).
package aitx

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"unicode"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
	"golang.org/x/text/unicode/norm"
)

// ErrTooLarge reports a compact article over the caller's byte cap; the article
// is not sent (the AI-transforms design §5.2, never truncated silently).
var ErrTooLarge = errors.New("aitx: compact article over the size cap")

// Doc is an article in compact form. Text is what the model reads: the title,
// a blank line, then the body with one block per line (a kept <pre> block on
// its own lines). The ids it names are kept here to be resolved by Apply.
type Doc struct {
	Text   string
	links  []string // l1 is links[0]
	images []string // i1 is images[0]
	// norm is normalize(Text), what a verbatim value is checked against, made
	// on its first call: only a verbatim field reads it, so a summary never
	// pays for it.
	norm func() string
	// exact is exactForm(Text), what a code value is checked against, made
	// on its first call: only a summary declares a code field, so a rewrite
	// never pays for it.
	exact func() string
}

// normalize is the comparison form of verbatim text (D143): NFC, with
// no Unicode whitespace at all (U+00A0 and U+202F included) and every dash
// (Unicode Pd, and U+2212 MINUS SIGN) as an ASCII hyphen. The model writes
// "-47%" for an article's "−47%" and "72,99€" for its "72,99 €"; the check is
// that a value was copied, not how it was typeset.
func normalize(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case unicode.IsSpace(r):
			return -1
		case r == '\u2212' || unicode.Is(unicode.Pd, r):
			return '-'
		}
		return r
	}, norm.NFC.String(s))
}

// exactForm is the comparison form of code (D156): NFC, with every
// line ending read as \n, every no-break space as a space (noBreak), and its
// whitespace otherwise as it is. A command is checked as it would run:
// "rm -rf / tmp/x" is not "rm -rf /tmp/x".
func exactForm(s string) string { return noBreak.Replace(norm.NFC.String(lf(s))) }

// noBreak reads U+00A0 and U+202F as a space (D156): a page indents
// its code with &nbsp; and the model copies it as spaces, so a kept <pre>
// block shows them as spaces and the code check folds them on both sides.
// Every other whitespace character stays as it is.
var noBreak = strings.NewReplacer("\u00a0", " ", "\u202f", " ")

// lf reads \r\n and a lone \r as \n.
func lf(s string) string {
	if !strings.ContainsRune(s, '\r') {
		return s
	}
	return strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\r", "\n")
}

var (
	// lineTags end a line; headings and items also start one with a marker.
	lineTags = map[atom.Atom]bool{
		atom.P: true, atom.Div: true, atom.Section: true, atom.Article: true, atom.Li: true,
		atom.Ul: true, atom.Ol: true, atom.H1: true, atom.H2: true, atom.H3: true,
		atom.H4: true, atom.H5: true, atom.H6: true, atom.Blockquote: true, atom.Pre: true,
		atom.Table: true, atom.Tr: true, atom.Figure: true, atom.Br: true,
	}
	// dropTags are skipped with everything inside them. Input is void, so it
	// is simply ignored. The trade-off: an unclosed form, button or svg (or
	// any of these) drops the rest of the body with it.
	dropTags = map[atom.Atom]bool{
		atom.Script: true, atom.Style: true, atom.Noscript: true, atom.Template: true,
		atom.Iframe: true, atom.Svg: true, atom.Form: true, atom.Button: true,
		atom.Select: true, atom.Textarea: true,
	}
)

func isHeading(a atom.Atom) bool {
	return a == atom.H1 || a == atom.H2 || a == atom.H3 || a == atom.H4 || a == atom.H5 || a == atom.H6
}

func webURL(u string) bool {
	u = strings.TrimSpace(u)
	return len(u) > 7 && (strings.EqualFold(u[:7], "http://") || len(u) > 8 && strings.EqualFold(u[:8], "https://"))
}

// assetKey matches a self-hosted asset key as the store writes it into an
// article: engine.AssetKeyRe, copied so that aitx does not import the store,
// and held equal to it by TestAssetKeyIsTheEngines. A fetch summarizes after
// its uploads, so a self-hosting feed's pictures are keys by then, and when
// compacting for a summary an image with one is given an id like a web URL's,
// so a summary can show the article's own picture (D156). The id
// resolves only to a key of the article's content, so the member's asset
// accounting (AssetKeys of the content) still covers it. A rewrite (#ai)
// gives such an image no id: its compact text stays D140's, byte for byte
// (D156, a rewrite compacts as D140 did).
var assetKey = regexp.MustCompile(`^assets/[0-9a-f]{2}/[0-9a-f]{16}(\.[A-Za-z0-9]+)?$`)

// compactor is one walk. Like htmlText (D111) it reads the tokenizer alone, so
// time and memory are linear in the body.
type compactor struct {
	max      int
	summary  bool            // for a summary: <pre> keeps its lines, asset keys get ids (D156)
	pre      int             // open <pre> tags of the kept block in progress
	out      strings.Builder // finished lines, each ending in "\n"
	cur      strings.Builder // the line in progress
	prefix   string          // marker for the line in progress
	link     strings.Builder // text of the open link
	inLink   bool
	linkID   string
	links    []string
	images   []string
	linkIDs  map[string]string
	imageIDs map[string]string
}

// Compact renders title and contentHTML for the model. It returns ErrTooLarge
// when the text exceeds maxBytes bytes (maxBytes <= 0: no cap). For a summary
// (D156) a <pre> block keeps its lines and their indentation (endPre),
// with its links as their text and no image, and a self-hosted picture
// (assetKey) is given an image id; for a rewrite every line is collapsed and
// only web URLs are ids, as D140 has it.
func Compact(title, contentHTML string, maxBytes int, summary bool) (*Doc, error) {
	c := &compactor{max: maxBytes, summary: summary, linkIDs: map[string]string{}, imageIDs: map[string]string{}}
	head := oneLine(title)
	if err := c.walk(contentHTML, len(head)+2); err != nil {
		return nil, err
	}
	text := head + "\n\n" + strings.TrimSuffix(c.out.String(), "\n")
	if maxBytes > 0 && len(text) > maxBytes {
		return nil, ErrTooLarge
	}
	return &Doc{
		Text: text, links: c.links, images: c.images,
		norm:  sync.OnceValue(func() string { return normalize(text) }),
		exact: sync.OnceValue(func() string { return exactForm(text) }),
	}, nil
}

func (c *compactor) walk(src string, used int) error {
	z := html.NewTokenizer(strings.NewReader(src))
	z.AllowCDATA(false)
	skip, depth := atom.Atom(0), 0
	c.max -= used
	for {
		tt := z.Next()
		if tt == html.ErrorToken {
			break
		}
		switch tt {
		case html.TextToken:
			if skip == 0 {
				c.text(string(z.Text()))
			}
		case html.StartTagToken, html.SelfClosingTagToken:
			name, hasAttr := z.TagName()
			a := atom.Lookup(name)
			if skip != 0 {
				if a == skip && tt == html.StartTagToken {
					depth++
				}
				continue
			}
			switch {
			case dropTags[a]:
				if tt == html.StartTagToken {
					skip, depth = a, 1
				}
			case c.pre > 0 && (a == atom.A || a == atom.Img):
				// Inside a kept block a link is its text and an image
				// nothing (D156): the block is the article's code, as
				// the model reads it and the code check finds it, so a
				// linked identifier stays "Foo", never "[Foo](l1)".
			case a == atom.A:
				c.closeLink()
				if href := attr(z, hasAttr, "href"); webURL(href) {
					c.inLink, c.linkID = true, c.id(&c.links, c.linkIDs, "l", href)
					c.link.Reset()
				}
			case a == atom.Img:
				if src := attr(z, hasAttr, "src"); webURL(src) || c.summary && assetKey.MatchString(src) {
					alt := oneLine(attr(z, hasAttr, "alt"))
					c.text(fmt.Sprintf("[image %s: %s]", c.id(&c.images, c.imageIDs, "i", src), alt))
				}
			case c.pre > 0 && lineTags[a]:
				// Inside a kept block: a nested <pre> is one more to close.
				if a == atom.Pre {
					c.pre++
				}
				c.preBreak(a == atom.Br)
			case lineTags[a] && c.inLink:
				c.link.WriteString(" ")
			case a == atom.Pre && c.summary:
				if err := c.endLine(); err != nil {
					return err
				}
				c.pre = 1
			case lineTags[a]:
				if err := c.endLine(); err != nil {
					return err
				}
				switch {
				case isHeading(a):
					c.prefix = "## "
				case a == atom.Li:
					c.prefix = "- "
				}
			}
		case html.EndTagToken:
			name, _ := z.TagName()
			a := atom.Lookup(name)
			if skip != 0 {
				if a == skip {
					if depth--; depth == 0 {
						skip = 0
					}
				}
				continue
			}
			switch {
			case a == atom.A:
				c.closeLink()
			case c.pre > 0 && a == atom.Pre:
				if c.pre--; c.pre == 0 {
					if err := c.endPre(); err != nil {
						return err
					}
				} else {
					c.preBreak(false)
				}
			case c.pre > 0 && lineTags[a]:
				c.preBreak(false)
			case lineTags[a] && c.inLink:
				c.link.WriteString(" ")
			case lineTags[a]:
				if err := c.endLine(); err != nil {
					return err
				}
			}
		}
	}
	if c.pre > 0 { // a <pre> never closed ends with the body
		c.pre = 0
		return c.endPre()
	}
	c.closeLink()
	return c.endLine()
}

func attr(z *html.Tokenizer, has bool, key string) string {
	for has {
		var k, v []byte
		k, v, has = z.TagAttr()
		if string(k) == key {
			return string(v)
		}
	}
	return ""
}

// id returns the id of u, issuing the next one on its first sight.
func (c *compactor) id(list *[]string, ids map[string]string, kind, u string) string {
	u = strings.TrimSpace(u)
	if id, ok := ids[u]; ok {
		return id
	}
	*list = append(*list, u)
	id := fmt.Sprintf("%s%d", kind, len(*list))
	ids[u] = id
	return id
}

func (c *compactor) text(s string) {
	if c.inLink {
		c.link.WriteString(s)
	} else {
		c.cur.WriteString(s)
	}
}

func (c *compactor) closeLink() {
	if !c.inLink {
		return
	}
	c.inLink = false
	t := oneLine(c.link.String())
	if t == "" {
		t = "link"
	}
	c.cur.WriteString("[" + t + "](" + c.linkID + ")")
}

// preBreak is a block tag inside a kept block: it ends the line in progress,
// as a browser lays it out, and a <br> (always) adds one. No link is open
// there: a kept block opens none, and one opened before it keeps the block
// from being kept.
func (c *compactor) preBreak(always bool) {
	if s := c.cur.String(); always || s != "" && !strings.HasSuffix(s, "\n") {
		c.cur.WriteString("\n")
	}
}

// endPre closes a kept block (D156): its lines as they are, with
// line endings read as \n and no-break spaces as spaces (noBreak), each
// line's trailing whitespace and the blank lines around the block dropped,
// and the cap checked as endLine checks it.
func (c *compactor) endPre() error {
	lines := strings.Split(noBreak.Replace(lf(c.cur.String())), "\n")
	c.cur.Reset()
	for i, l := range lines {
		lines[i] = strings.TrimRightFunc(l, unicode.IsSpace)
	}
	for len(lines) > 0 && lines[0] == "" {
		lines = lines[1:]
	}
	for len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	if len(lines) == 0 {
		return nil
	}
	c.out.WriteString(strings.Join(lines, "\n") + "\n")
	if c.max > 0 && c.out.Len() > c.max+1 {
		return ErrTooLarge
	}
	return nil
}

// endLine closes the line in progress: whitespace collapsed, empty lines
// dropped, and the cap checked as the text grows.
func (c *compactor) endLine() error {
	c.closeLink()
	line := oneLine(c.cur.String())
	c.cur.Reset()
	prefix := c.prefix
	c.prefix = ""
	if line == "" {
		return nil
	}
	c.out.WriteString(prefix + line + "\n")
	if c.max > 0 && c.out.Len() > c.max+1 {
		return ErrTooLarge
	}
	return nil
}
