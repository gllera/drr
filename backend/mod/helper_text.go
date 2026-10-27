package mod

import (
	"net/url"
	"strings"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// The one notion of "block" and of "words" for #strip (its guard and its
// block= match) and for the content checks (D174, D173): two
// readers that counted differently would disagree on what a strip removed.

// Block is one innermost block-level run of an article body.
type Block struct {
	// Node is the block element, or the parent whose loose text this block is.
	Node *html.Node
	// Loose is true when Node is the parent whose loose text this block is,
	// false when Node is the block element itself (D176).
	Loose bool
	// Parts are the sibling nodes of a loose block (children of Node, in
	// order), so #strip can remove the run; nil for an element block.
	Parts []*html.Node
	// Text is the block's whole text, whitespace collapsed and trimmed.
	Text string
	// Images holds the alt of every <img> in the block (empty when it has none).
	Images []string
	// Hosts holds the hostnames of the block's absolute <a href>s: the
	// signature of a block with no text.
	Hosts []string
}

func isBlockAtom(a atom.Atom) bool {
	switch a {
	case atom.P, atom.Div, atom.Li, atom.Blockquote, atom.Figure, atom.Figcaption,
		atom.H1, atom.H2, atom.H3, atom.H4, atom.H5, atom.H6,
		atom.Section, atom.Aside, atom.Footer, atom.Header, atom.Article,
		atom.Pre, atom.Table, atom.Dd, atom.Dt:
		return true
	}
	return false
}

func isSkippedAtom(a atom.Atom) bool {
	return a == atom.Script || a == atom.Style || a == atom.Noscript || a == atom.Template
}

// Words counts whitespace-separated words, the count #filter min_words makes.
func Words(text string) int { return len(strings.Fields(text)) }

// isSeparatorAtom: elements that are not blocks for Blocks (a table stays one
// block) but still set their text apart visually, so a word never fuses
// across them: table parts, lists and <br>.
func isSeparatorAtom(a atom.Atom) bool {
	switch a {
	case atom.Br, atom.Tr, atom.Td, atom.Th, atom.Caption, atom.Thead, atom.Tbody,
		atom.Tfoot, atom.Ul, atom.Ol, atom.Dl:
		return true
	}
	return false
}

// NodeText is the collapsed text of n's subtree, without script, style,
// noscript and template. Block elements, <br>, table parts and lists
// separate words.
func NodeText(n *html.Node) string {
	var b strings.Builder
	writeText(&b, n)
	return strings.Join(strings.Fields(b.String()), " ")
}

func writeText(b *strings.Builder, n *html.Node) {
	if n == nil {
		return
	}
	switch n.Type {
	case html.TextNode:
		b.WriteString(n.Data)
		return
	case html.ElementNode:
		if isSkippedAtom(n.DataAtom) {
			return
		}
		sep := isBlockAtom(n.DataAtom) || isSeparatorAtom(n.DataAtom)
		if sep {
			b.WriteByte(' ')
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			writeText(b, c)
		}
		if sep {
			b.WriteByte(' ')
		}
		return
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		writeText(b, c)
	}
}

// shape is what flow needs to know of a node, computed once for the whole
// tree so Blocks is linear in the node count however deep the nesting.
type shape struct {
	content bool // text or an image outside the skipped subtrees
	inner   bool // a block-level descendant holds content
}

// annotate fills shapes bottom-up and returns n's own.
func annotate(n *html.Node, shapes map[*html.Node]shape) shape {
	var sh shape
	if n.Type == html.ElementNode {
		if isSkippedAtom(n.DataAtom) {
			shapes[n] = sh
			return sh
		}
		sh.content = n.DataAtom == atom.Img
	}
	if n.Type == html.TextNode && strings.TrimSpace(n.Data) != "" {
		sh.content = true
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		cs := annotate(c, shapes)
		sh.content = sh.content || cs.content
		if c.Type == html.ElementNode && (cs.inner || (isBlockAtom(c.DataAtom) && cs.content)) {
			sh.inner = true
		}
	}
	shapes[n] = sh
	return sh
}

// Blocks returns the innermost block-level elements of body in document
// order. An element whose block-level descendants hold the text is not a
// block itself; text outside any child block (before, between or after
// them) forms a block of its own, its Node the parent. An inline wrapper
// around blocks is transparent.
func Blocks(body *html.Node) []Block {
	if body == nil {
		return nil
	}
	var out []Block
	shapes := map[*html.Node]shape{}
	annotate(body, shapes)
	flow(body, shapes, &out)
	return out
}

// flow walks n's children, gathering loose inline runs into blocks.
func flow(parent *html.Node, shapes map[*html.Node]shape, out *[]Block) {
	var loose []*html.Node
	flush := func() {
		if len(loose) > 0 {
			if b, ok := makeBlock(parent, loose); ok {
				*out = append(*out, b)
			}
			loose = nil
		}
	}
	var walk func(n *html.Node)
	walk = func(n *html.Node) {
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			switch {
			case c.Type == html.TextNode:
				loose = append(loose, c)
			case c.Type != html.ElementNode || isSkippedAtom(c.DataAtom):
			case isBlockAtom(c.DataAtom):
				flush()
				if shapes[c].inner {
					flow(c, shapes, out)
				} else if b, ok := makeBlock(c, []*html.Node{c}); ok {
					*out = append(*out, b)
				}
			case shapes[c].inner:
				walk(c) // inline wrapper around blocks: transparent
			default:
				loose = append(loose, c)
			}
		}
	}
	walk(parent)
	flush()
}

func makeBlock(node *html.Node, parts []*html.Node) (Block, bool) {
	b := Block{Node: node, Loose: len(parts) != 1 || parts[0] != node}
	if b.Loose {
		b.Parts = parts
	}
	var sb strings.Builder
	for _, p := range parts {
		writeText(&sb, p) // one builder: "a<b>b</b>c" stays one word
		collectRefs(p, &b)
	}
	b.Text = strings.Join(strings.Fields(sb.String()), " ")
	if b.Text == "" && len(b.Images) == 0 {
		return b, false
	}
	return b, true
}

func collectRefs(n *html.Node, b *Block) {
	if n.Type == html.ElementNode {
		if isSkippedAtom(n.DataAtom) {
			return
		}
		switch n.DataAtom {
		case atom.Img:
			alt := ""
			for _, a := range n.Attr {
				if a.Key == "alt" {
					alt = strings.TrimSpace(a.Val)
				}
			}
			b.Images = append(b.Images, alt)
		case atom.A:
			for _, a := range n.Attr {
				if a.Key != "href" {
					continue
				}
				if u, err := url.Parse(strings.TrimSpace(a.Val)); err == nil && u.Host != "" && u.Hostname() != "" {
					b.Hosts = append(b.Hosts, u.Hostname())
				}
			}
		}
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		collectRefs(c, b)
	}
}
