// D140: compact.go turns article HTML into the compact text the model
// reads, with links and images as ids (spec §5.2).
package aitx

import (
	"errors"
	"fmt"
	"strings"
	"unicode"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
	"golang.org/x/text/unicode/norm"
)

// ErrTooLarge reports a compact article over the caller's byte cap; the article
// is not sent (spec §5.2, never truncated silently).
var ErrTooLarge = errors.New("aitx: compact article over the size cap")

// Doc is an article in compact form. Text is what the model reads: the title,
// a blank line, then the body with one block per line. The ids it names are
// kept here to be resolved by Apply.
type Doc struct {
	Text   string
	links  []string // l1 is links[0]
	images []string // i1 is images[0]
	norm   string   // normalize(Text), what a verbatim value is checked against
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

// compactor is one walk. Like htmlText (D111) it reads the tokenizer alone, so
// time and memory are linear in the body.
type compactor struct {
	max      int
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
// when the text exceeds maxBytes bytes (maxBytes <= 0: no cap).
func Compact(title, contentHTML string, maxBytes int) (*Doc, error) {
	c := &compactor{max: maxBytes, linkIDs: map[string]string{}, imageIDs: map[string]string{}}
	head := strings.Join(strings.Fields(title), " ")
	if err := c.walk(contentHTML, len(head)+2); err != nil {
		return nil, err
	}
	text := head + "\n\n" + strings.TrimSuffix(c.out.String(), "\n")
	if maxBytes > 0 && len(text) > maxBytes {
		return nil, ErrTooLarge
	}
	return &Doc{Text: text, links: c.links, images: c.images, norm: normalize(text)}, nil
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
			case a == atom.A:
				c.closeLink()
				if href := attr(z, hasAttr, "href"); webURL(href) {
					c.inLink, c.linkID = true, c.id(&c.links, c.linkIDs, "l", href)
					c.link.Reset()
				}
			case a == atom.Img:
				if src := attr(z, hasAttr, "src"); webURL(src) {
					alt := strings.Join(strings.Fields(attr(z, hasAttr, "alt")), " ")
					c.text(fmt.Sprintf("[image %s: %s]", c.id(&c.images, c.imageIDs, "i", src), alt))
				}
			case lineTags[a] && c.inLink:
				c.link.WriteString(" ")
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
			case lineTags[a] && c.inLink:
				c.link.WriteString(" ")
			case lineTags[a]:
				if err := c.endLine(); err != nil {
					return err
				}
			}
		}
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
	t := strings.Join(strings.Fields(c.link.String()), " ")
	if t == "" {
		t = "link"
	}
	c.cur.WriteString("[" + t + "](" + c.linkID + ")")
}

// endLine closes the line in progress: whitespace collapsed, empty lines
// dropped, and the cap checked as the text grows.
func (c *compactor) endLine() error {
	c.closeLink()
	line := strings.Join(strings.Fields(c.cur.String()), " ")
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
