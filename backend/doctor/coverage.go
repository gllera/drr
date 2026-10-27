package doctor

import (
	"net/url"
	"slices"
	"strings"

	readability "github.com/go-shiori/go-readability"
	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"

	"drr/engine"
	"drr/mod"
)

// MinSentenceTokens is the fewest folded tokens a sentence has to be compared
// (D176): shorter ones ("Read more.") match anywhere.
const MinSentenceTokens = 4

// maxBlockRunes bounds a block quoted in a Coverage.
const maxBlockRunes = 200

// body parses content into a body element; nil when it cannot be parsed.
func body(content string) *html.Node {
	nodes, err := mod.ParseBodyFragment(content)
	if err != nil {
		return nil
	}
	b := &html.Node{Type: html.ElementNode, DataAtom: atom.Body, Data: "body"}
	for _, n := range nodes {
		b.AppendChild(n)
	}
	return b
}

// cut shortens s to n runes, ending in an ellipsis when it cut.
func cut(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}

// Coverage compares a stored article with the page it came from
// (D176, spec 9.4). SpanWords counts the words of the story span.
type Coverage struct {
	Share     float64  `json:"coverage"`
	Missing   []string `json:"missing,omitempty"`
	NotOnPage []string `json:"not_on_page,omitempty"`
	SpanWords int      `json:"span_words"`
}

// covBlock is one block with its folded sentences.
type covBlock struct {
	text      string
	sentences []string
}

// splitSentences cuts text after '.', '!', '?' or '…' followed by space, folds
// each piece and drops those under MinSentenceTokens tokens. The cut is made
// before folding, which erases the punctuation.
func splitSentences(text string) []string {
	var out []string
	add := func(s string) {
		if f := engine.Fold(s); len(strings.Fields(f)) >= MinSentenceTokens {
			out = append(out, f)
		}
	}
	rs := []rune(text)
	start := 0
	for i, r := range rs {
		if (r == '.' || r == '!' || r == '?' || r == '…') && i+1 < len(rs) && rs[i+1] == ' ' {
			add(string(rs[start : i+1]))
			start = i + 1
		}
	}
	add(string(rs[start:]))
	return out
}

func covBlocks(root *html.Node) []covBlock {
	var out []covBlock
	for _, b := range mod.Blocks(root) {
		out = append(out, covBlock{text: b.Text, sentences: splitSentences(b.Text)})
	}
	return out
}

// sentenceSet is the set of the blocks' sentences.
func sentenceSet(blocks []covBlock) map[string]struct{} {
	set := map[string]struct{}{}
	for _, b := range blocks {
		for _, s := range b.sentences {
			set[s] = struct{}{}
		}
	}
	return set
}

// findBody returns the page's <body>, or the document when it has none.
func findBody(n *html.Node) *html.Node {
	if n.Type == html.ElementNode && n.DataAtom == atom.Body {
		return n
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if b := findBody(c); b != nil {
			return b
		}
	}
	return nil
}

func holdsAny(sentences []string, set map[string]struct{}) bool {
	for _, s := range sentences {
		if _, ok := set[s]; ok {
			return true
		}
	}
	return false
}

// CoverageOf compares stored (the article's HTML) with page, fetched from link
// with the given Content-Type header ("" when unknown; mod.ParsePage decides
// how it and the page's meta decode the page). Words are counted with
// mod.Words over folded sentences on both sides. It reports false when the
// page is refused (mod.PageAmplifies), cannot be parsed, or holds no block
// with a stored sentence.
//
// The story span is the set of page blocks holding a sentence of
// go-readability's extraction of the page (D176, replay I3): the page
// itself says where its story ends, which a teaser cannot (it holds only the
// start), and no container rule reads every layout (a wrapper per paragraph,
// a body cut by ad slots, a key-points list, comments inside the story's
// container). The share is the held words of the span's blocks over its
// words, Missing its blocks with no stored sentence; a held block outside it
// (a standfirst the extraction left out) counts for neither. When readability
// extracts nothing, or nothing it extracts is held, the span is the spec's
// plain rule (§9.4): the first to the last held block. Blocks keep document
// order, so the report is deterministic.
func CoverageOf(page []byte, contentType, link, stored string) (Coverage, bool) {
	if mod.PageAmplifies(page) {
		return Coverage{}, false
	}
	doc, err := mod.ParsePage(page, contentType)
	if err != nil {
		return Coverage{}, false
	}
	root := findBody(doc)
	if root == nil {
		root = doc
	}
	pageBlocks := covBlocks(root)
	storedBlocks := covBlocks(body(stored))
	storedSet, pageSet := sentenceSet(storedBlocks), sentenceSet(pageBlocks)

	// A block counts as held when any of its sentences is stored, so a
	// pull-quote repeating an article sentence is held wherever it sits.
	held := make([]bool, len(pageBlocks))
	for i, b := range pageBlocks {
		held[i] = holdsAny(b.sentences, storedSet)
	}
	if !slices.Contains(held, true) {
		return Coverage{}, false
	}
	span := storySpan(doc, link, pageBlocks, held)

	var c Coverage
	heldWords := 0
	for i, b := range pageBlocks {
		if !span[i] || len(b.sentences) == 0 {
			continue
		}
		for _, s := range b.sentences {
			w := mod.Words(s)
			c.SpanWords += w
			if _, ok := storedSet[s]; ok {
				heldWords += w
			}
		}
		if !held[i] {
			c.Missing = append(c.Missing, cut(b.text, maxBlockRunes))
		}
	}
	c.Share = float64(heldWords) / float64(c.SpanWords)
	for _, b := range storedBlocks {
		if len(b.sentences) > 0 && !holdsAny(b.sentences, pageSet) {
			c.NotOnPage = append(c.NotOnPage, cut(b.text, maxBlockRunes))
		}
	}
	return c, true
}

// storySpan marks the page blocks of the story span (CoverageOf): those
// holding a sentence of readability's extraction of doc when one of them is
// held, else the first to the last held block. At least one block is held.
func storySpan(doc *html.Node, link string, blocks []covBlock, held []bool) []bool {
	span := make([]bool, len(blocks))
	if story := extractedSentences(doc, link); len(story) > 0 {
		heldAny := false
		for i, b := range blocks {
			span[i] = holdsAny(b.sentences, story)
			heldAny = heldAny || span[i] && held[i]
		}
		if heldAny {
			return span
		}
		clear(span)
	}
	first, last := slices.Index(held, true), len(held)-1
	for !held[last] {
		last--
	}
	for i := first; i <= last; i++ {
		span[i] = true
	}
	return span
}

// extractedSentences is the set of sentences of go-readability's extraction of
// doc, empty when it extracts nothing (D176). ParseDocument works on a
// deep copy of doc (dom.Clone), so readability's pruning never reaches the
// tree whose blocks CoverageOf scores. link is the page URL readability
// resolves against, as #readability passes it; one that is not an absolute
// http(s) URL is replaced by a placeholder, since the text is all that is
// read here.
func extractedSentences(doc *html.Node, link string) map[string]struct{} {
	u, ok := mod.ParseHTTPURL(link)
	if !ok {
		u = &url.URL{Scheme: "https", Host: "example.invalid", Path: "/"}
	}
	art, err := readability.FromDocument(doc, u)
	if err != nil {
		return nil
	}
	return sentenceSet(covBlocks(body(art.Content)))
}
