package mod

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"strconv"
	"strings"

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
// select= removes every element its selector group matches. block= removes a
// block (Blocks) whose WHOLE text the pattern matches: it is compiled as
// ^(?:pattern)$, so an unanchored pattern still never cuts a sentence or
// removes a paragraph that merely holds the phrase, and "a|ab" or a lazy tail
// still spans. A block of loose text (between or after the blocks of its
// parent) is removed by its parts, text nodes and inline elements. A block
// that is empty or holds media is skipped by block=: it never takes an image.
//
// max=<N> (an integer percent, 1-100, default 25) is the feed's own allowance
// (D181): the guard's cap below takes N % where it takes 25 %.
//
// A guard keeps the article whole, notes strip-held and logs a WARN when the
// removals would take more than max(N % of the words, 40 words), leave fewer
// than 20 words and no media, or leave neither text nor media. An article that
// still holds media after the removal (an image, a video: the notion of media
// the "neither text nor media" rule uses) is not held by the 20-word floor, so
// a short caption under its picture or video can lose a footer. Afterwards the ancestors a removal
// emptied go (never a table part or a list item), and an <hr> left first or
// last, also inside wrappers. Compile refuses a second #strip in one pipe, so
// the guard sees all of an article's removals at once.
//
// What a strip removed is kept on the item as Stripped, which replay lists
// per article (D176): the StripKeepMax removals with the most words, each
// rendered without what a reader of the list does not need (keepRemoved).
const (
	stripAllowance  = 40 // words a removal may always take
	stripMinLeft    = 20 // words an article must keep, unless it keeps media
	stripDefaultPct = 25 // the cap's default share of the article's words

	StripKeepMax   = 8    // removals kept on an item (Stripped), the most-worded
	StripKeepBytes = 4000 // bytes kept of one removal
)

func init() {
	RegisterDOM("strip", func(p Params) (DOMProcessor, error) {
		if err := p.only("select", "block", "max"); err != nil {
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
			// The whole-text rule as a regex: leftmost-first matching alone
			// would let an alternation or a lazy tail fall short of the end.
			if re, err = regexp.Compile("^(?:" + re.String() + ")$"); err != nil {
				return nil, fmt.Errorf("parameter block=%q: %w", b, err)
			}
		}
		if sel == nil && re == nil {
			return nil, errors.New("needs select= or block=")
		}
		pct := stripDefaultPct
		if m, ok := p["max"]; ok {
			var err error
			if pct, err = strconv.Atoi(m); err != nil || pct < 1 || pct > 100 {
				return nil, fmt.Errorf("parameter max=%q: must be an integer percent from 1 to 100", m)
			}
		}
		return func(ctx context.Context, i *RawItem, body *html.Node) (bool, error) {
			return stripBody(ctx, i, body, sel, re, pct), nil
		}, nil
	})
}

func stripBody(ctx context.Context, i *RawItem, body *html.Node, sel cascadia.SelectorGroup, re *regexp.Regexp, pct int) bool {
	if body == nil {
		return false
	}
	var matches []*html.Node
	if sel != nil {
		matches = append(matches, cascadia.QueryAll(body, sel)...)
	}
	// A loose run goes by its parts; its words count once, as the block reads
	// them ("a<b>b</b>c" is one word), not once per part.
	runWords := map[*html.Node]int{} // a run's first part -> the run's words
	inRun := map[*html.Node]bool{}
	if re != nil {
		for _, b := range Blocks(body) {
			if b.Text == "" || len(b.Images) > 0 || blockHoldsMedia(b) {
				continue // the guard counts words only: a block never takes media
			}
			if !re.MatchString(b.Text) {
				continue
			}
			if !b.Loose {
				matches = append(matches, b.Node)
				continue
			}
			runWords[b.Parts[0]] = Words(b.Text)
			for _, p := range b.Parts {
				inRun[p] = true
				matches = append(matches, p)
			}
		}
	}
	matches = outermost(matches)
	if len(matches) == 0 {
		return false
	}
	matches = documentOrder(body, matches)
	removed := 0
	words := make([]int, len(matches))
	gone := make(map[*html.Node]bool, len(matches))
	for k, m := range matches {
		gone[m] = true
		if inRun[m] {
			words[k] = runWords[m] // zero but on a run's first part
		} else {
			words[k] = Words(subtreeText(m))
		}
		removed += words[k]
	}
	before := Words(subtreeText(body))
	switch {
	// A removal of no words (an ad image) is never held, however short the post;
	// the floor does not hold an article that keeps media (D181)...
	case removed > 0 && (removed > max(before*pct/100, stripAllowance) || before-removed < stripMinLeft && !hasMedia(body, gone)):
		i.AddNote("#strip", NoteStripHeld, fmt.Sprintf("would remove %d of %d words", removed, before))
		slog.Log(ctx, LogLevel(ctx), "strip: held, article kept whole", "link", i.Link, "removed", removed, "words", before, "feed", logFeed(ctx))
		return false
	// ...unless it would leave neither text nor media.
	case hasContent(body, nil) && !hasContent(body, gone):
		i.AddNote("#strip", NoteStripHeld, "would leave no text or media")
		slog.Log(ctx, LogLevel(ctx), "strip: held, would empty the article", "link", i.Link, "feed", logFeed(ctx))
		return false
	}
	i.Stripped = keepRemoved(matches, words, inRun)
	var parents []*html.Node
	seen := make(map[*html.Node]bool, len(matches))
	for _, m := range matches {
		if p := m.Parent; p != nil {
			if !seen[p] {
				seen[p] = true
				parents = append(parents, p)
			}
			p.RemoveChild(m)
		}
	}
	pr := pruner{body: body, full: map[*html.Node]bool{}}
	for _, p := range parents {
		pr.pruneEmpty(p)
	}
	pr.trimEdgeHr()
	return true
}

// keepRemoved renders, for Stripped, the StripKeepMax removals with the most
// words (ties in document order), in document order; a removal of no words is
// never kept, and a loose run (its parts, consecutive in matches) is one
// removal. It runs before the removal. The removal that holds story text is the
// one worth listing, so a run of short labels before it must not crowd it out
// (D177, final review I2).
func keepRemoved(matches []*html.Node, words []int, inRun map[*html.Node]bool) []string {
	type removal struct {
		nodes []*html.Node
		words int
	}
	var rs []removal
	open := false // the last removal is a run that a next part joins
	for k, m := range matches {
		switch {
		case inRun[m] && words[k] == 0 && open:
			rs[len(rs)-1].nodes = append(rs[len(rs)-1].nodes, m)
		case words[k] > 0: // a run's first part carries the run's words
			rs = append(rs, removal{nodes: []*html.Node{m}, words: words[k]})
			open = inRun[m]
		default:
			open = false
		}
	}
	keep := make([]int, len(rs))
	for i := range keep {
		keep[i] = i
	}
	slices.SortStableFunc(keep, func(a, b int) int { return rs[b].words - rs[a].words })
	keep = keep[:min(len(keep), StripKeepMax)]
	slices.Sort(keep)
	var out []string
	for _, i := range keep {
		w := &capWriter{max: StripKeepBytes}
		budget := StripKeepBytes
		for _, n := range rs[i].nodes {
			if c := keptCopy(n, &budget); c != nil && w.sb.Len() < StripKeepBytes {
				_ = html.Render(w, c)
			}
		}
		if s := truncRunes(w.sb.String(), StripKeepBytes); s != "" {
			out = append(out, s)
		}
	}
	return out
}

// keptCopy is n as Stripped keeps it, nil for a node it leaves out
// (D177, final review I2): without inline SVG, script, style,
// noscript, template and comments, which hold no story text and can
// fill StripKeepBytes before any (a container opening on a 5.6 KB SVG kept
// none), and without the attributes but an alt and an href: the replay lists
// what was removed, and an image's alt and a link's href show what a removed
// image or link was. It stops copying once
// the copy's names and text reach budget bytes: its render, which escaping
// only lengthens, would pass the cap there anyway.
func keptCopy(n *html.Node, budget *int) *html.Node {
	switch {
	case n.Type == html.CommentNode,
		n.Type == html.ElementNode && (n.DataAtom == atom.Svg || isSkippedAtom(n.DataAtom)):
		return nil
	}
	c := &html.Node{Type: n.Type, DataAtom: n.DataAtom, Data: n.Data, Namespace: n.Namespace}
	*budget -= len(n.Data) + 2
	for _, a := range n.Attr {
		if a.Namespace == "" && (a.Key == "href" || a.Key == "alt") {
			c.Attr = append(c.Attr, html.Attribute{Key: a.Key, Val: a.Val})
			*budget -= len(a.Key) + len(a.Val)
		}
	}
	for ch := n.FirstChild; ch != nil && *budget > 0; ch = ch.NextSibling {
		if cc := keptCopy(ch, budget); cc != nil {
			c.AppendChild(cc)
		}
	}
	return c
}

// capWriter collects a render and fails the write that passes max bytes, which
// stops html.Render: a huge removed node is never rendered whole to be cut.
type capWriter struct {
	sb  strings.Builder
	max int
}

func (w *capWriter) Write(p []byte) (int, error) {
	w.sb.Write(p)
	if w.sb.Len() >= w.max {
		return len(p), errors.New("render capped")
	}
	return len(p), nil
}

func (w *capWriter) WriteString(s string) (int, error) { return w.Write([]byte(s)) }

// documentOrder sorts nodes (all inside body) by their place in the document:
// the selector's matches and the blocks' come in separate lists. A loose run's
// parts are consecutive siblings, so they stay together.
func documentOrder(body *html.Node, nodes []*html.Node) []*html.Node {
	if len(nodes) < 2 {
		return nodes
	}
	pos := make(map[*html.Node]int, len(nodes))
	for _, n := range nodes {
		pos[n] = -1
	}
	k := 0
	var walk func(n *html.Node)
	walk = func(n *html.Node) {
		if _, ok := pos[n]; ok {
			pos[n] = k
		}
		k++
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(body)
	slices.SortStableFunc(nodes, func(a, b *html.Node) int { return pos[a] - pos[b] })
	return nodes
}

// outermost drops the nodes nested inside another node of the set, and
// duplicates, keeping the order of its input.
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

// blockHoldsMedia: a block's own nodes hold embedded media (a loose block's
// Node is its parent, so only its parts count).
func blockHoldsMedia(b Block) bool {
	if !b.Loose {
		return holdsMedia(b.Node)
	}
	return slices.ContainsFunc(b.Parts, holdsMedia)
}

// hasContent reports whether n holds non-blank text or media outside the nodes
// in skip, stopping at the first.
func hasContent(n *html.Node, skip map[*html.Node]bool) bool {
	if skip[n] {
		return false
	}
	switch n.Type {
	case html.TextNode:
		return strings.TrimSpace(n.Data) != ""
	case html.ElementNode:
		if isSkippedAtom(n.DataAtom) {
			return false
		}
		if isMediaAtom(n.DataAtom) {
			return true
		}
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if hasContent(c, skip) {
			return true
		}
	}
	return false
}

// hasMedia reports whether n holds media outside the nodes in skip: the media
// half of hasContent, with the same notion of media and of what to skip.
func hasMedia(n *html.Node, skip map[*html.Node]bool) bool {
	if skip[n] {
		return false
	}
	if n.Type == html.ElementNode {
		if isSkippedAtom(n.DataAtom) {
			return false
		}
		if isMediaAtom(n.DataAtom) {
			return true
		}
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if hasMedia(c, skip) {
			return true
		}
	}
	return false
}

// keepsWhenEmpty: table parts and list items keep their place when a removal
// empties them, so a row's columns never shift.
func keepsWhenEmpty(a atom.Atom) bool {
	switch a {
	case atom.Td, atom.Th, atom.Tr, atom.Thead, atom.Tbody, atom.Li:
		return true
	}
	return false
}

// pruner removes what a strip's removals left empty, in time linear in the
// article (D174, final review I1). full holds the nodes found to hold
// content: removing a node that holds none (an emptied wrapper, an <hr>)
// never changes an ancestor that does, so a climb stops at the first
// ancestor known to hold content, and no scan walks a subtree found full
// twice.
type pruner struct {
	body *html.Node
	full map[*html.Node]bool
}

// hasContent is hasContent(n, nil), memoized in full.
func (p *pruner) hasContent(n *html.Node) bool {
	if p.full[n] {
		return true
	}
	switch n.Type {
	case html.TextNode:
		return strings.TrimSpace(n.Data) != ""
	case html.ElementNode:
		if isSkippedAtom(n.DataAtom) {
			return false
		}
		if isMediaAtom(n.DataAtom) {
			return true
		}
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if p.hasContent(c) {
			p.full[n] = true
			return true
		}
	}
	return false
}

// pruneEmpty removes n and then each ancestor, up to but not including body,
// that holds no text and no media, never a table part or a list item.
func (p *pruner) pruneEmpty(n *html.Node) {
	for n != nil && n != p.body && n.Parent != nil {
		if (n.Type == html.ElementNode && keepsWhenEmpty(n.DataAtom)) || p.hasContent(n) {
			return
		}
		up := n.Parent
		up.RemoveChild(n)
		n = up
	}
}

// trimEdgeHr removes an <hr> that is the first or last content of body,
// repeatedly, also through wrappers that hold nothing else (readability's
// output is wrapped); non-blank text counts as content. It walks in from both
// edges once: the first and last content children of the node it stands on
// move inwards past each <hr> it removes, and it steps down into a node only
// when that is the one content child left, which a removal never undoes.
func (p *pruner) trimEdgeHr() {
	n := p.body
	first, last := edgeContent(n.FirstChild, false), edgeContent(n.LastChild, true)
	for first != nil {
		var hr *html.Node
		switch {
		case isHr(first):
			hr, first = first, edgeContent(first.NextSibling, false)
		case isHr(last):
			hr, last = last, edgeContent(last.PrevSibling, true)
		case first == last && first.Type == html.ElementNode:
			n = first // the only content: a wrapper, its own edges next
			first, last = edgeContent(n.FirstChild, false), edgeContent(n.LastChild, true)
			continue
		default:
			return // text, or a content element that is no <hr>, at both edges
		}
		n.RemoveChild(hr)
		if p.pruneEmpty(n); n != p.body && n.Parent == nil {
			// n held nothing but blanks and that <hr>, so the wrappers
			// above it went too: start again from the body.
			n = p.body
			first, last = edgeContent(n.FirstChild, false), edgeContent(n.LastChild, true)
		}
	}
}

func isHr(n *html.Node) bool { return n.Type == html.ElementNode && n.DataAtom == atom.Hr }

// edgeContent is the first node from c on, walking toward the far edge (to
// earlier siblings when backward), that is an element or non-blank text: nil
// when there is none.
func edgeContent(c *html.Node, backward bool) *html.Node {
	for c != nil {
		if c.Type == html.ElementNode || (c.Type == html.TextNode && strings.TrimSpace(c.Data) != "") {
			return c
		}
		if backward {
			c = c.PrevSibling
		} else {
			c = c.NextSibling
		}
	}
	return nil
}
