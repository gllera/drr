package mod

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"regexp"

	"github.com/andybalholm/cascadia"
	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// #strip removes boilerplate from an article by CSS selector and/or by a
// regex over a whole block's text (D174):
//
//	#strip select="div.share, a[href^='https://ads.example.com/']"
//	#strip block="/^the post .* first appeared on .*$/i"
//
// select= removes every element its selector group matches. block= removes an
// innermost block (Blocks) whose WHOLE text the regex matches: the leftmost
// match must span the text from its first to its last byte, so an unanchored
// pattern still never cuts a sentence or removes a paragraph that merely
// holds the phrase. Anchor the pattern anyway: an unanchored one whose
// leftmost match is a prefix (a|ab) does not span, and removes nothing. A
// block that is loose text inside a parent that has child blocks is skipped
// by block= (select= reaches it only through an element), and so is a block
// that is empty or holds media: block= never takes an image.
//
// A guard keeps the article whole, notes strip-held and logs a WARN when the
// removals would take more than max(25 % of the words, 40 words) or leave
// fewer than 20. Afterwards the ancestors a removal emptied go, and an <hr>
// left first or last. Compile refuses a second #strip in one pipe, so the
// guard sees all of an article's removals at once.
const (
	stripAllowance = 40 // words a removal may always take
	stripMinLeft   = 20 // words an article must keep
)

func init() {
	RegisterDOM("strip", func(p Params) (DOMProcessor, error) {
		if err := p.only("select", "block"); err != nil {
			return nil, err
		}
		var sel cascadia.SelectorGroup
		var re *regexp.Regexp
		if s, ok := p["select"]; ok {
			if s == "" {
				return nil, errors.New("parameter select must not be empty")
			}
			var err error
			if sel, err = cascadia.ParseGroup(s); err != nil {
				return nil, fmt.Errorf("parameter select=%q: %w", s, err)
			}
		}
		if b, ok := p["block"]; ok {
			var err error
			if re, err = parseRegexParam("block", b); err != nil {
				return nil, err
			}
		}
		if sel == nil && re == nil {
			return nil, errors.New("needs select= or block=")
		}
		return func(ctx context.Context, i *RawItem, body *html.Node) (bool, error) {
			return stripBody(ctx, i, body, sel, re), nil
		}, nil
	})
}

func stripBody(ctx context.Context, i *RawItem, body *html.Node, sel cascadia.SelectorGroup, re *regexp.Regexp) bool {
	if body == nil {
		return false
	}
	var matches []*html.Node
	if sel != nil {
		matches = append(matches, cascadia.QueryAll(body, sel)...)
	}
	if re != nil {
		for _, b := range Blocks(body) {
			if b.Node == body || ownsChildBlocks(b.Node) {
				continue // loose text inside a parent of blocks
			}
			if b.Text == "" || len(b.Images) > 0 || holdsMedia(b.Node) {
				continue // the guard counts words only: a block never takes media
			}
			if loc := re.FindStringIndex(b.Text); loc != nil && loc[0] == 0 && loc[1] == len(b.Text) {
				matches = append(matches, b.Node)
			}
		}
	}
	matches = outermost(matches)
	if len(matches) == 0 {
		return false
	}
	removed := 0
	for _, m := range matches {
		removed += Words(NodeText(m))
	}
	before := Words(NodeText(body))
	// A removal of no words (an ad image) is never held, however short the post.
	if removed > 0 && (removed > max(before/4, stripAllowance) || before-removed < stripMinLeft) {
		i.AddNote("#strip", NoteStripHeld, fmt.Sprintf("would remove %d of %d words", removed, before))
		slog.Warn("strip: held, article kept whole", "link", i.Link, "removed", removed, "words", before, "feed", logFeed(ctx))
		return false
	}
	var parents []*html.Node
	for _, m := range matches {
		if m.Parent != nil {
			parents = append(parents, m.Parent)
			m.Parent.RemoveChild(m)
		}
	}
	for _, p := range parents {
		pruneEmpty(body, p)
	}
	trimEdgeHr(body)
	return true
}

// outermost drops the nodes nested inside another node of the set, and
// duplicates, keeping document order.
func outermost(nodes []*html.Node) []*html.Node {
	set := make(map[*html.Node]bool, len(nodes))
	for _, n := range nodes {
		set[n] = true
	}
	seen := make(map[*html.Node]bool, len(nodes))
	var out []*html.Node
	for _, n := range nodes {
		if seen[n] {
			continue // a duplicate
		}
		seen[n] = true
		nested := false
		for a := n.Parent; a != nil; a = a.Parent {
			if set[a] {
				nested = true
				break
			}
		}
		if !nested {
			out = append(out, n)
		}
	}
	return out
}

// ownsChildBlocks reports whether n holds a block-level descendant with
// content: then a Block whose Node is n is the loose text between them.
func ownsChildBlocks(n *html.Node) bool {
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if c.Type != html.ElementNode || isSkippedAtom(c.DataAtom) {
			continue
		}
		if isBlockAtom(c.DataAtom) && (NodeText(c) != "" || holdsMedia(c)) {
			return true
		}
		if ownsChildBlocks(c) {
			return true
		}
	}
	return false
}

func isMediaAtom(a atom.Atom) bool {
	switch a {
	case atom.Img, atom.Picture, atom.Video, atom.Audio, atom.Iframe, atom.Embed, atom.Object, atom.Svg:
		return true
	}
	return false
}

// holdsMedia: n is or contains an image or other embedded media.
func holdsMedia(n *html.Node) bool {
	if n.Type == html.ElementNode && isMediaAtom(n.DataAtom) {
		return true
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if holdsMedia(c) {
			return true
		}
	}
	return false
}

// pruneEmpty removes n and then each ancestor, up to but not including body,
// that holds no text and no media.
func pruneEmpty(body, n *html.Node) {
	for n != nil && n != body && n.Parent != nil {
		if NodeText(n) != "" || holdsMedia(n) {
			return
		}
		p := n.Parent
		p.RemoveChild(n)
		n = p
	}
}

// trimEdgeHr removes an <hr> that is the body's first or last element child,
// repeatedly.
func trimEdgeHr(body *html.Node) {
	for {
		first, last := edgeElement(body, false), edgeElement(body, true)
		switch {
		case first != nil && first.DataAtom == atom.Hr:
			body.RemoveChild(first)
		case last != nil && last.DataAtom == atom.Hr:
			body.RemoveChild(last)
		default:
			return
		}
	}
}

func edgeElement(n *html.Node, fromEnd bool) *html.Node {
	c := n.FirstChild
	if fromEnd {
		c = n.LastChild
	}
	for c != nil {
		if c.Type == html.ElementNode {
			return c
		}
		if fromEnd {
			c = c.PrevSibling
		} else {
			c = c.NextSibling
		}
	}
	return nil
}
