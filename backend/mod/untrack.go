package mod

import (
	"regexp"
	"strings"

	"golang.org/x/net/html"
)

// #untrack — strip the tracking freight feeds ship inside article content.
//
// Three cleanups:
//   - tracking pixels: an <img> declaring both sides <= 2px, or whose src
//     matches a known beacon endpoint (feedburner ~4, Mailchimp open.php,
//     WordPress.com stats, Google Analytics, Facebook tr, …) is removed and
//     its emptied wrappers pruned;
//   - tracking query parameters (utm_*, fbclid, gclid, mc_eid, …) are
//     dropped from <a href> and media src/poster URLs — parameters that only
//     identify the reader or campaign, never the resource. Other parameters
//     keep their order and encoding verbatim; non-http(s) URLs are never
//     touched;
//   - the WordPress trailer: a final "The post X appeared first on Y" block,
//     or its Spanish forms "La entrada X aparece primero en Y.", "La entrada X
//     se publicó primero en Y." and "La noticia X fue publicada originalmente
//     en Y por Z." (D180), is removed — matched only as the last
//     block of the article, also inside the elements that wrap it (never a
//     wrapper whole; see removeWPTrailer), by the whole block's text,
//     case-insensitively. Wrappers the removal empties are pruned, and an
//     <hr> it leaves as the last element goes with it.
//
// Takes no parameters. Pure CPU, never fails an item: unparseable content
// passes through untouched, an untouched item returns verbatim (no
// re-render). Place it BEFORE #sanitize and AFTER #unlazy (e.g. ["#unlazy",
// "#untrack", "#default"]) — a not-yet-promoted lazy placeholder can declare
// 1x1 and must not be mistaken for a beacon (the size rule also skips any
// <img> still carrying a lazy data-src URL, so the order is belt-and-braces).

func init() {
	RegisterDOMBody("untrack", untrackContent)
}

// trackingParams are query parameters that only ever identify the reader or
// campaign, never the resource; stripping them is always content-preserving.
// utm_* is matched by prefix separately.
var trackingParams = map[string]bool{
	"fbclid": true, "gclid": true, "dclid": true, "gbraid": true, "wbraid": true,
	"msclkid": true, "mc_cid": true, "mc_eid": true, "igshid": true, "yclid": true,
	"twclid": true, "ttclid": true, "_hsenc": true, "_hsmi": true, "mkt_tok": true,
	"vero_id": true, "oly_enc_id": true, "oly_anon_id": true, "ck_subscriber_id": true,
}

var (
	// trackerPixelRe matches beacon endpoints regardless of declared size.
	trackerPixelRe = regexp.MustCompile(`(?i)(?:feedburner\.com/~r/.+/~4/|pixel\.wp\.com/|stats\.wordpress\.com/[bg]\.gif|list-manage\.com/track/open|google-analytics\.com/(?:collect|__utm\.gif)|facebook\.com/tr\b|b\.scorecardresearch\.com/|pixel\.quantserve\.com/|ad\.doubleclick\.net/|mc\.yandex\.ru/watch/)`)
	// wpTrailerRe matches the WordPress syndication trailer (English and the
	// Spanish forms), whitespace collapsed, as the whole text of a trailing block.
	wpTrailerRe = regexp.MustCompile(`(?i)^(?:the post .+ (?:appeared first|first appeared) on .+|la entrada .+ (?:aparece primero|se publicó primero) en .+|la noticia .+ fue publicada originalmente en .+ por .+)$`)
)

// untrackAttrs lists the URL-bearing attributes cleaned per element.
var untrackAttrs = map[string][]string{
	"a": {"href"}, "img": {"src"}, "video": {"src", "poster"},
	"audio": {"src"}, "source": {"src"},
}

// untrackContent applies the cleanups to the content DOM, reporting whether it
// changed anything — false leaves the session's content string untouched.
func untrackContent(body *html.Node) bool {
	changed := false
	var pixels []*html.Node
	for n := range descend(body) {
		if n.Type != html.ElementNode {
			continue
		}
		if n.Data == "img" && isTrackerPixel(n) {
			pixels = append(pixels, n)
			continue
		}
		for _, key := range untrackAttrs[n.Data] {
			if v := mediaAttr(n, key); v != "" {
				if cleaned, ok := stripTrackingParams(v); ok {
					setNodeAttr(n, key, cleaned)
					changed = true
				}
			}
		}
	}

	for _, n := range pixels {
		parent := n.Parent
		parent.RemoveChild(n)
		pruneEmptyWrappers(parent, body)
		changed = true
	}
	if removeWPTrailer(body) {
		changed = true
	}
	return changed
}

// trackerHints are literal substrings, at least one of which EVERY alternative
// of trackerPixelRe necessarily contains. They are a pre-filter, not a second
// rule: a src holding none of them cannot match the pattern, so the pattern
// never runs on it.
//
// It exists because trackerPixelRe has no literal prefix, so Go's regexp falls
// back to backtracking and restarts the alternation at every offset of the URL.
// Profiling a real article (40 images, the full built-in pipe) put that one
// MatchString at 8% of total CPU — ~6µs to reject a 30-byte URL. Every <img> of
// every article pays it.
//
// TestTrackerHintsAreNecessary pins the implication in the direction that
// matters: adding an alternative without a hint silently stops matching it.
var trackerHints = []string{
	"feedburner.", "pixel.", "stats.wordpress.", "list-manage.",
	"google-analytics.", "facebook.com/tr", "scorecardresearch.",
	"quantserve.", "doubleclick.", "yandex.",
}

// matchesTrackerPixel is trackerPixelRe.MatchString with the hint pre-filter in
// front. Same answer for every input, by construction.
func matchesTrackerPixel(src string) bool {
	if src == "" {
		return false
	}
	lower := strings.ToLower(src)
	for _, h := range trackerHints {
		if strings.Contains(lower, h) {
			return trackerPixelRe.MatchString(src)
		}
	}
	return false
}

// isTrackerPixel reports whether an <img> is an analytics beacon: a known
// endpoint, or both sides declared <= 2px. An element still carrying a lazy
// data-src URL is never size-classified — the placeholder may declare 1x1
// while the real image waits in the data attribute.
func isTrackerPixel(n *html.Node) bool {
	if matchesTrackerPixel(mediaAttr(n, "src")) {
		return true
	}
	for _, k := range lazySrcAttrs {
		if v := strings.TrimSpace(mediaAttr(n, k)); v != "" && lazyURLRe.MatchString(v) {
			return false
		}
	}
	w, wok := declaredPx(mediaAttr(n, "width"))
	h, hok := declaredPx(mediaAttr(n, "height"))
	return wok && hok && w <= 2 && h <= 2
}

// declaredPx parses a numeric width/height attribute; ok=false when the
// attribute is absent or does not start with a digit.
func declaredPx(s string) (int, bool) { return pxDimOK(strings.TrimSpace(s)) }

// stripTrackingParams removes tracking query parameters from an http(s) URL,
// preserving the remaining query verbatim (order and encoding). ok reports
// whether anything was removed.
func stripTrackingParams(raw string) (string, bool) {
	lower := strings.ToLower(raw)
	if !strings.HasPrefix(lower, "http://") && !strings.HasPrefix(lower, "https://") {
		return raw, false
	}
	// Split the fragment off FIRST: a fragment may itself contain "?" (a hash
	// router route like "#route?x=1"), so cutting on "?" before "#" would parse a
	// spurious query out of the fragment and drop part of it. A real query always
	// precedes the fragment, so this ordering is also correct for the common case.
	beforeFrag, frag := raw, ""
	if before, after, cut := strings.Cut(raw, "#"); cut {
		beforeFrag, frag = before, "#"+after
	}
	base, query, found := strings.Cut(beforeFrag, "?")
	if !found {
		return raw, false
	}
	var kept []string
	dropped := false
	for seg := range strings.SplitSeq(query, "&") {
		name, _, _ := strings.Cut(seg, "=")
		name = strings.ToLower(name)
		if strings.HasPrefix(name, "utm_") || trackingParams[name] {
			dropped = true
			continue
		}
		kept = append(kept, seg)
	}
	if !dropped {
		return raw, false
	}
	if len(kept) == 0 {
		return base + frag, true
	}
	return base + "?" + strings.Join(kept, "&") + frag, true
}

// lastElement is the body's last child that is not a blank text node.
func lastElement(body *html.Node) *html.Node {
	last := body.LastChild
	for last != nil && last.Type == html.TextNode && strings.TrimSpace(last.Data) == "" {
		last = last.PrevSibling
	}
	return last
}

// removeWPTrailer drops a final WordPress syndication footer ("The post X
// appeared first on Y" or a Spanish form), the wrappers that removal empties
// and the <hr> that then ends the article. The footer is the article's last
// block: the deepest block element on the chain of last elements down from
// the body (its last element, that one's last element, and so on), else the
// body's last element when no block is on the chain. So a footer inside the
// element that wraps the article is found (a #readability selector= keeps
// its container, D182; D180), and a block that holds
// another block is a wrapper, never matched whole: its text, the whole
// story's, may start with the phrase and hold the rest further on. The phrase
// mid-article is left alone. Linear: one walk down the chain, then one pass
// over the candidate.
func removeWPTrailer(body *html.Node) bool {
	last := lastElement(body)
	if last == nil || last.Type != html.ElementNode {
		return false
	}
	trailer := last
	for n := last; n != nil && n.Type == html.ElementNode; n = lastElement(n) {
		if isBlockAtom(n.DataAtom) {
			trailer = n
		}
	}
	if holdsBlock(trailer) {
		return false // the article ends with loose text inside a wrapper
	}
	txt := strings.Join(strings.Fields(nodeText(trailer)), " ")
	if !wpTrailerRe.MatchString(txt) {
		return false
	}
	n := trailer.Parent
	n.RemoveChild(trailer)
	for n != body && !hasRealContent(n) {
		up := n.Parent
		up.RemoveChild(n)
		n = up
	}
	if hr := lastElement(n); hr != nil && isHr(hr) {
		n.RemoveChild(hr)
	}
	return true
}

// holdsBlock reports whether a block element lies under n.
func holdsBlock(n *html.Node) bool {
	for d := range descend(n) {
		if d != n && d.Type == html.ElementNode && isBlockAtom(d.DataAtom) {
			return true
		}
	}
	return false
}

// nodeText concatenates the text nodes under n.
func nodeText(n *html.Node) string {
	var b strings.Builder
	for d := range descend(n) {
		if d.Type == html.TextNode {
			b.WriteString(d.Data)
		}
	}
	return b.String()
}
