package mod

import (
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"golang.org/x/net/html"
)

// #dedupmedia — an article never shows the same picture (or video/audio)
// twice; the best copy survives.
//
// WordPress "featured image in feed" plugins prepend a copy of an image the
// body already contains (a WordPress blog), and equivalent duplicates arise
// from CDN proxies and size variants. This step groups <img>/<video>/<audio>
// elements by the file they actually show and removes all but the richest
// copy of each group.
//
// Two URLs are the same file when they match after normalization
// (mediaFileID): scheme and query/fragment ignored, a WordPress size suffix
// stripped (foo-383x680.jpg -> foo.jpg), a wp.com Photon proxy unwrapped
// (i0.wp.com/site/x.jpg -> site/x.jpg).
//
// The kept copy of a group, in priority order (mediaScore): the canonical
// file (an un-suffixed, un-proxied URL beats a resized variant), then alt
// text, then declared pixel area, then attribute richness; ties keep
// document order. Wrappers a removal leaves saying nothing (<a>, <p>,
// <figure> chains without text or other media) are pruned.
//
// Images functioning as text or layout are exempt (isMediaGlyph) — repeating
// them is the point: emoji renderers (class/style/alt/s.w.org signals),
// anything declaring both sides <= 96 px, and blank/spacer/pixel/placeholder
// file names never join a dedup group.
//
// Takes no parameters. Pure CPU, never fails an item: unparseable content
// passes through untouched, an untouched item returns verbatim (no
// re-render). Place it BEFORE #sanitize (e.g. ["#dedupmedia", "#default"])
// so the glyph heuristics still see the class/style attributes the
// sanitizer strips.

func init() {
	RegisterDOMBody("dedupmedia", dedupMedia)
}

// dedupKeepTags are elements whose presence keeps a wrapper alive during
// pruning even when it holds no text.
var dedupKeepTags = map[string]bool{
	"img": true, "video": true, "audio": true, "iframe": true, "table": true,
}

var (
	mediaSchemeRe  = regexp.MustCompile(`^(?i:https?)://`)
	mediaPhotonRe  = regexp.MustCompile(`^(?i:i[0-9]\.wp\.com/)`)
	mediaWPSizeRe  = regexp.MustCompile(`-\d+x\d+(\.[A-Za-z0-9]+)$`)
	glyphNameRe    = regexp.MustCompile(`(?i)/(blank|spacer|pixel|placeholder|loading)[^/]*\.(gif|png|svg)$`)
	glyphEmStyleRe = regexp.MustCompile(`(?i)(max-)?height:\s*[0-9.]+em`)
)

// glyphClasses mark an <img> as an inline text glyph (emoji renderers).
var glyphClasses = map[string]bool{"emoji": true, "wp-smiley": true, "smiley": true}

// dedupMedia removes duplicate media copies from the content DOM, reporting
// whether it changed anything — false leaves the session's content string
// untouched, so quoting/whitespace survive the no-op pass.
func dedupMedia(body *html.Node) bool {
	// Each mediaTags element dedups by its own (tag, file) identity: an <img>
	// and a <video> off one URL render differently and never merge.
	type fileKey struct{ tag, file string }
	groups := map[fileKey][]*html.Node{}
	for n := range descend(body) {
		if n.Type == html.ElementNode && mediaTags[n.Data] {
			if src := strings.TrimSpace(mediaAttr(n, "src")); src != "" && !isMediaGlyph(n) {
				k := fileKey{n.Data, mediaFileID(src)}
				groups[k] = append(groups[k], n)
			}
		}
	}

	var parents []*html.Node
	for _, copies := range groups {
		if len(copies) < 2 {
			continue
		}
		// bestScore rides alongside best: mediaScore runs four regexp passes,
		// and recomputing the incumbent's on every comparison paid them again
		// for a value that only changes when best moves.
		best, bestScore := 0, mediaScore(copies[0])
		for i := 1; i < len(copies); i++ {
			if s := mediaScore(copies[i]); s.beats(bestScore) {
				best, bestScore = i, s
			}
		}
		for i, n := range copies {
			if i == best {
				continue
			}
			parents = append(parents, n.Parent)
			n.Parent.RemoveChild(n)
		}
	}
	pruneEmptied(body, parents)
	return len(parents) > 0
}

// mediaFileID normalizes a media URL to the file identity behind it (see the
// module doc). Two elements with equal IDs show the same picture.
func mediaFileID(src string) string {
	u := trimMediaScheme(strings.TrimSpace(src))
	u = trimPhotonHost(u)
	if i := strings.IndexAny(u, "?#"); i >= 0 {
		u = u[:i]
	}
	return trimWPSize(u)
}

// The three normalizations above as string operations rather than regexp
// replacements. All three patterns are ANCHORED (two prefixes, one suffix), so
// each is a prefix test or a backwards scan — and Regexp.ReplaceAllString
// appends the whole source to a fresh buffer even when nothing matches, which
// is the usual case here. mediaFileID runs ~120 times per article across
// #dedupmedia, #unlazy and #enclosure, and profiling put those unconditional
// allocations at 6% of everything the pipeline allocates.
//
// TestMediaFileIDMatchesRegexpForms holds them to the patterns they replace,
// which stay declared above as the specification.

// trimMediaScheme drops a leading http:// or https:// (mediaSchemeRe).
func trimMediaScheme(u string) string {
	for _, p := range [...]string{"https://", "http://"} {
		if len(u) >= len(p) && strings.EqualFold(u[:len(p)], p) {
			return u[len(p):]
		}
	}
	return u
}

// hasHTTPScheme reports whether u starts with http:// or https://, any case
// (mediaSchemeRe), without lowering or copying it.
func hasHTTPScheme(u string) bool { return trimMediaScheme(u) != u }

// trimPhotonHost drops a leading i<digit>.wp.com/ Photon proxy (mediaPhotonRe).
func trimPhotonHost(u string) string {
	const host = ".wp.com/"
	if len(u) >= len(host)+2 && (u[0] == 'i' || u[0] == 'I') && u[1] >= '0' && u[1] <= '9' &&
		strings.EqualFold(u[2:2+len(host)], host) {
		return u[2+len(host):]
	}
	return u
}

// isAlnumByte reports whether c is [A-Za-z0-9].
func isAlnumByte(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

// trimWPSize drops a WordPress -WIDTHxHEIGHT suffix before the extension
// (mediaWPSizeRe), so foo-383x680.jpg and foo.jpg are one file.
func trimWPSize(u string) string {
	dot := strings.LastIndexByte(u, '.')
	if dot <= 0 || dot == len(u)-1 {
		return u
	}
	for i := dot + 1; i < len(u); i++ { // the extension must be [A-Za-z0-9]+
		if !isAlnumByte(u[i]) {
			return u
		}
	}
	digits := func(end int) int {
		i := end
		for i > 0 && u[i-1] >= '0' && u[i-1] <= '9' {
			i--
		}
		return i
	}
	h := digits(dot) // …-<w>x<HEIGHT>.ext
	if h == dot || h == 0 || u[h-1] != 'x' {
		return u
	}
	w := digits(h - 1) // …-<WIDTH>x…
	if w == h-1 || w == 0 || u[w-1] != '-' {
		return u
	}
	return u[:w-1] + u[dot:]
}

// dedupScore ranks duplicate copies; higher wins, ties keep document order.
type dedupScore struct {
	canonical bool // the URL IS the file identity (no size suffix/proxy/query)
	hasAlt    bool
	area      int
	attrs     int
}

func (a dedupScore) beats(b dedupScore) bool {
	if a.canonical != b.canonical {
		return a.canonical
	}
	if a.hasAlt != b.hasAlt {
		return a.hasAlt
	}
	if a.area != b.area {
		return a.area > b.area
	}
	return a.attrs > b.attrs
}

func mediaScore(n *html.Node) dedupScore {
	src := strings.TrimSpace(mediaAttr(n, "src"))
	return dedupScore{
		canonical: mediaFileID(src) == trimMediaScheme(src),
		hasAlt:    strings.TrimSpace(mediaAttr(n, "alt")) != "",
		area:      pxDim(mediaAttr(n, "width")) * pxDim(mediaAttr(n, "height")),
		attrs:     len(n.Attr),
	}
}

// isMediaGlyph reports whether an <img> functions as text or layout —
// repetition is meaningful there, so it never joins a dedup group.
func isMediaGlyph(n *html.Node) bool {
	if n.Data != "img" {
		return false
	}
	for c := range strings.FieldsSeq(mediaAttr(n, "class")) {
		if glyphClasses[strings.ToLower(c)] {
			return true
		}
	}
	if glyphEmStyleRe.MatchString(mediaAttr(n, "style")) {
		return true
	}
	src := mediaAttr(n, "src")
	if strings.Contains(src, "s.w.org/images/core/emoji") {
		return true
	}
	if alt := strings.TrimSpace(mediaAttr(n, "alt")); alt != "" && utf8.RuneCountInString(alt) <= 2 {
		for _, r := range alt {
			if r > 0x2000 {
				return true
			}
		}
	}
	if w, h := pxDim(mediaAttr(n, "width")), pxDim(mediaAttr(n, "height")); w > 0 && w <= 96 && h > 0 && h <= 96 {
		return true
	}
	name, _, _ := strings.Cut(src, "?")
	return glyphNameRe.MatchString(name)
}

// pruneEmptyWrappers climbs from a removed node's parent, dropping wrappers
// that no longer hold text or keep-worthy elements, stopping at stop. It
// returns the node it stopped at: stop, or the first wrapper it kept.
func pruneEmptyWrappers(n, stop *html.Node) *html.Node {
	for n != nil && n != stop && !hasRealContent(n) {
		parent := n.Parent
		parent.RemoveChild(n)
		n = parent
	}
	return n
}

func hasRealContent(n *html.Node) bool {
	for d := range descend(n) {
		if isRealContent(d) {
			return true
		}
	}
	return false
}

// isRealContent reports whether n itself keeps its wrappers: text that is not
// blank, or a keep-worthy element.
func isRealContent(n *html.Node) bool {
	return n.Type == html.TextNode && strings.TrimSpace(n.Data) != "" ||
		n.Type == html.ElementNode && dedupKeepTags[n.Data]
}

// pruneEmptied is pruneEmptyWrappers after a batch of removals, given the
// parents the removed nodes had: every wrapper under stop that holds one of
// them and no longer holds real content goes. A removal only takes content
// away and a pruned wrapper held none, so this is what a climb after each
// removal leaves, in any order. But it walks the tree once: a climb per
// removal walked again the subtree of the ancestor it stopped at, so a <div>
// holding n empty <span>s before n copies of a picture cost n² (36 s at
// 3.2 MB). A parent a later removal detached is not under stop and is
// skipped, as its climb could change nothing under stop.
func pruneEmptied(stop *html.Node, parents []*html.Node) {
	if len(parents) == 0 {
		return
	}
	const (
		touched uint8 = 1 << iota // a removed node's parent
		chain                     // holds a touched node
		full                      // holds real content
	)
	flags := make(map[*html.Node]uint8, len(parents))
	for _, p := range parents {
		flags[p] = touched
	}
	nodes := slices.Collect(descend(stop)) // stop, then the rest in document order
	for i := len(nodes) - 1; i > 0; i-- {  // each node after all of its descendants
		n := nodes[i]
		f := flags[n]
		if f&touched != 0 {
			f |= chain
		}
		if isRealContent(n) {
			f |= full
		}
		if f != 0 {
			flags[n] = f
			flags[n.Parent] |= f &^ touched
		}
	}
	// The outermost empty wrapper of a chain goes, and the chain under it
	// with it: a chain node's parent is a chain node or stop.
	for _, n := range nodes[1:] {
		if f := flags[n]; f&chain != 0 && f&full == 0 && (n.Parent == stop || flags[n.Parent]&full != 0) {
			n.Parent.RemoveChild(n)
		}
	}
}

// mediaAttr returns the value of the named attribute, or "".
func mediaAttr(n *html.Node, name string) string {
	for _, a := range n.Attr {
		if a.Key == name {
			return a.Val
		}
	}
	return ""
}

// pxDim parses the leading decimal digits of a width/height attribute value
// ("383", "383px"); anything else is 0.
func pxDim(s string) int { v, _ := pxDimOK(s); return v }

// pxDimOK is pxDim keeping the "were there any leading digits at all" answer it
// computes anyway — the predicate #untrack's declaredPx used to re-derive by
// hand. ⚠ It does NOT trim: mediaScore's area must stay 0 for width=" 12", so
// leading whitespace is the caller's to strip (declaredPx does).
func pxDimOK(s string) (int, bool) {
	v, ok := 0, false
	for _, r := range s {
		if r < '0' || r > '9' {
			break
		}
		v, ok = v*10+int(r-'0'), true
		if v > 1<<20 {
			break
		}
	}
	if !ok {
		return 0, false
	}
	return v, true
}
