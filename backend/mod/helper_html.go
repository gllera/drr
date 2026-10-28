package mod

import (
	"iter"
	"strings"
	"unicode/utf8"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// descend yields n and every node beneath it, in document order. It is the
// recursion eight built-ins each wrote out by hand, where only the per-node
// body ever differed. Callers that must skip a SUBTREE rather than stop
// (extractTextNode's script/style cut) still need their own walk: break here
// ends the whole traversal, not one branch.
func descend(n *html.Node) iter.Seq[*html.Node] {
	return func(yield func(*html.Node) bool) {
		var walk func(*html.Node) bool
		walk = func(n *html.Node) bool {
			if !yield(n) {
				return false
			}
			for c := n.FirstChild; c != nil; c = c.NextSibling {
				if !walk(c) {
					return false
				}
			}
			return true
		}
		walk(n)
	}
}

// ParseBodyHTML parses an article-content fragment into one synthetic <body>
// node so callers can walk, remove, and reparent top-level nodes uniformly.
// Returns nil when the fragment does not parse — the HTML-walking modules
// treat that as "pass the content through untouched", doctor's coverage as
// no blocks.
func ParseBodyHTML(content string) *html.Node {
	// ParseBodyFragment's parse (parseFragment) owns the fragment CONTEXT
	// node, and it decides how a top-level <td>/<li>/<tr> in feed content
	// parses — so the session's DOM and the asset walks must not spell it
	// twice and drift.
	return bodyOf(ParseBodyFragment(content))
}

// bodyOf moves a parsed fragment's nodes under one synthetic <body>: nil when
// the parse failed (err), ParseBodyHTML's and a checked session's shape.
func bodyOf(nodes []*html.Node, err error) *html.Node {
	if err != nil {
		return nil
	}
	body := newElem(atom.Body)
	for _, n := range nodes {
		if n.Parent != nil {
			n.Parent.RemoveChild(n)
		}
		body.AppendChild(n)
	}
	return body
}

// newElem builds a detached element node. Data is derived from the atom, so
// the two can never disagree the way a hand-written literal lets them.
func newElem(a atom.Atom, attrs ...html.Attribute) *html.Node {
	return &html.Node{Type: html.ElementNode, Data: a.String(), DataAtom: a, Attr: attrs}
}

// renderBodyHTML renders body's children back to an HTML string. ok=false on
// a render failure — callers return their original content then.
func renderBodyHTML(body *html.Node) (string, bool) {
	var b strings.Builder
	for c := body.FirstChild; c != nil; c = c.NextSibling {
		if err := html.Render(&b, c); err != nil {
			return "", false
		}
	}
	return b.String(), true
}

// setNodeAttr sets (or appends) an attribute on an element node.
func setNodeAttr(n *html.Node, key, val string) {
	for i := range n.Attr {
		if n.Attr[i].Key == key {
			n.Attr[i].Val = val
			return
		}
	}
	n.Attr = append(n.Attr, html.Attribute{Key: key, Val: val})
}

// extractTextNode returns the plain text of title + the parsed content body
// for language detection: only the body's text nodes contribute (script/style
// subtrees excluded — a mod may run before #sanitize), all whitespace
// collapsed to single spaces. The result is a HARD max bytes: a single
// oversized token is truncated (on a rune boundary) rather than written
// whole, so the per-article cost stays bounded even on content with no
// whitespace at all — scripts like Japanese or Chinese are one
// strings.Fields token per paragraph, so truncating rather than dropping is
// what keeps them detectable. The body is the content session's, so the
// language stamp shares the pipeline's one parse. A nil body (unparseable
// content) contributes nothing but the title.
func extractTextNode(title string, body *html.Node, max int) string {
	var b strings.Builder
	appendWords := func(s string) bool {
		// The iterator form: the extract stops at max bytes, so materializing
		// every word of a large text node first would be wasted garbage.
		for f := range strings.FieldsSeq(s) {
			room := max - b.Len()
			if b.Len() > 0 {
				room-- // the separating space
			}
			if room <= 0 {
				return false
			}
			if b.Len() > 0 {
				b.WriteByte(' ')
			}
			if len(f) > room {
				b.WriteString(TruncBytes(f, room))
				return false
			}
			b.WriteString(f)
		}
		return b.Len() < max
	}
	if !appendWords(title) {
		return b.String()
	}
	// The WHOLE document is parsed, deliberately. Truncating the raw HTML first
	// would bound the parse cost, but a byte cut on markup is not a cut on
	// text: text-sparse markup (a big inline data: URI, a JSON-LD blob, a run
	// of empty tags) pushes the article's real text past any byte budget, and
	// then the extract either comes back empty or — worse — contains only a
	// short foreign boilerplate line that survived the cut and gets classified
	// confidently. A wrong-but-confident stamp is the one outcome this design
	// must not produce: `#filter keep_lang` would drop the article, and its
	// GUID is already in the dedup boundary, so it is gone for good. Parsing
	// is linear and the per-article cost is bounded by the article itself.
	if body == nil {
		return b.String()
	}
	var walk func(*html.Node) bool
	walk = func(n *html.Node) bool {
		if n.Type == html.ElementNode && (n.DataAtom == atom.Script || n.DataAtom == atom.Style) {
			return true // skip subtree, keep walking siblings
		}
		if n.Type == html.TextNode && !appendWords(n.Data) {
			return false
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			if !walk(c) {
				return false
			}
		}
		return true
	}
	walk(body)
	return b.String()
}

// TruncBytes returns the longest prefix of s that fits in n bytes without
// splitting a rune — a partial UTF-8 sequence would be garbage to the
// language detector, to a stderr line's reader (tailBuffer.LastLine), and in
// a recorded Content-Type or an MCP text. A non-positive n yields an empty
// prefix rather than panicking: the callers pass n > 0, but a helper that
// slices its argument must not be a landmine for the next one.
func TruncBytes[T string | []byte](s T, n int) T {
	if n <= 0 {
		return s[:0]
	}
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// Ellipsize is s cut to n runes, the last an ellipsis, when it has more than
// n (n > 0); s itself otherwise.
func Ellipsize(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n-1]) + "…"
}
