package mod

import (
	"context"
	"regexp"
	"slices"
	"strings"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"

	"drr/internal/jsonx"
)

// cacheDirKey is the unexported context key carrying the fetch run's shared
// asset cache dir. main.Feed.Fetch stamps it via WithCacheDir; #selfhost reads
// it via cacheDirFromContext. A run-scoped working directory crossing the
// main->mod boundary is a legitimate context.Value use; an absent value (e.g.
// drr preview) reads back as "" and #selfhost no-ops.
type cacheDirKey struct{}

// WithCacheDir returns ctx with the fetch run's shared cache dir attached.
func WithCacheDir(ctx context.Context, dir string) context.Context {
	return context.WithValue(ctx, cacheDirKey{}, dir)
}

// cacheDirFromContext returns the cache dir stamped by WithCacheDir, or "" when
// none is set.
func cacheDirFromContext(ctx context.Context) string {
	dir, _ := ctx.Value(cacheDirKey{}).(string)
	return dir
}

// assetAttrs lists every element/attribute pair whose value the END-OF-PIPELINE
// UPLOAD STEP may rewrite from a "#"-marker to an assets/ key: embedded media
// plus <a href> (linked files). Every entry must be one the sanitizer keeps
// (mod/sanitize.go) or the rewritten key would be stripped before storage.
var assetAttrs = map[string][]string{
	"img":   {"src"},
	"video": {"src", "poster"},
	"audio": {"src"},
	"a":     {"href"},
}

// mediaAttrs is the subset #selfhost DOWNLOADS: embedded-media src/poster only,
// NOT <a href> (a link is navigation, not auto-loaded media). <video poster>
// self-hosts because #selfhost runs after #sanitize (see the design's placement
// section), so the marker it writes is never re-sanitized.
var mediaAttrs = map[string][]string{
	"img":   {"src"},
	"video": {"src", "poster"},
	"audio": {"src"},
}

// mediaTags are the embedded media elements, mediaAttrs' keys: what #unlazy
// promotes a lazy src on, #dedupmedia groups, and #enclosure looks for in the body.
var mediaTags = map[string]bool{"img": true, "video": true, "audio": true}

// markerShapeRe matches the raw shape every marker-bearing attribute must
// have: `=`, optional whitespace, optional quote, then the "#" prefix. A bare
// `#` elsewhere (URL fragments, entities — very common) can never parse into
// a marker, so it must not trigger the fragment parse below. Entity-encoded
// prefixes (&num;) are outside the marker contract: cooperating fetchers emit
// the literal "#", and the pipeline built-ins never entity-encode it.
var markerShapeRe = regexp.MustCompile(`=\s*["']?#`)

// HasAssetMarkers reports whether content can carry any "#"-upload marker. A
// marker is always a whole attribute value, so content without the `=["']?#`
// shape holds none — this is the cheap pre-check (memchr-speed common case:
// most feed content has no `="#` at all). The asset-upload pass uses it to
// skip marker-less items without spawning a goroutine; RewriteAttrs uses it to
// skip the HTML parse entirely.
func HasAssetMarkers(content string) bool {
	return strings.Contains(content, "#") && markerShapeRe.MatchString(content)
}

// Markers is the set of "#"-upload markers the upload step honours on an item
// (D201), each without its "#". A marker is adopted only where the
// upload step walks (assetAttrs: img, video and audio src, video poster, a
// href); a "#"-value in <source>, srcset or a data-* attribute is never
// adopted, even when a later built-in moves it into a walked attribute (as
// #unlazy hoists a <source src> into its <video src>).
//
// Only a producer handed the asset dir adds to the set, and each marker it
// adds is its claim on a cache file, which the upload step uploads and the
// cycle end removes (D90):
//   - an external ingest: every marker of its items (AdoptMarkers);
//   - an external pipe step: every marker its output carries that its input
//     did not hold (adoptStepMarkers), compared as strings, raw or with HTML
//     character references decoded. A marker the step derives by a decoding
//     of its own (percent-decoding, a second HTML decoding, case folding),
//     or composes from "#" and feed text (a heading anchor, a table of
//     contents' <a href="#{id}">: <h2 id="tg/chan/1.jpg"> makes the marker
//     "#tg/chan/1.jpg"), is in no string of its input, so it counts as the
//     step's own. A remainder longer than maxMarkerLen, which no cache path
//     can be, is never adopted;
//   - #selfhost: the markers of the media it downloaded.
//
// drr cannot tell a command's own markers from HTML it copied in or values
// it built from feed text: a page it fetched, an API's HTML body, a
// third-party page an external step puts in place of the content, or an
// anchor a step composed is trusted whole. A command that copies HTML it did
// not write, or builds a "#"-value from feed text, must strip or rewrite such
// values in those attributes.
//
// Content from anywhere else, a built-in ingest's feed, a page #readability
// fetched or feed content an external step passed through, may carry a
// marker-shaped value, but the value is not in the set, so it names no cache
// file to the upload step: the file is neither uploaded nor removed. The zero
// value holds none.
type Markers map[string]struct{}

// Has reports whether local, a marker without its "#", is in m.
func (m Markers) Has(local string) bool {
	_, ok := m[local]
	return ok
}

// add puts local in m, making the map on first use.
func (m *Markers) add(local string) {
	if *m == nil {
		*m = Markers{}
	}
	(*m)[local] = struct{}{}
}

// AdoptMarkers adds every "#"-upload marker of i's content to i.Markers: an
// external ingest strategy handed the asset dir owns what its items carry (D201).
func (i *RawItem) AdoptMarkers() {
	for _, local := range contentMarkers(i.Content) {
		i.Markers.add(local)
	}
}

// adoptStepMarkers adds to i.Markers the markers an external pipe step wrote
// (D201): those its output, i.Content, carries and its input did
// not already hold. The input is the content before the step, in, whose
// attribute values count, and the whole item the step read, stdin (its
// encodeStdin bytes): a marker found in any string of it (content, title,
// link, the raw entry, a key), raw or with its character references decoded,
// is the feed's. That covers a marker the step passed through, moved between
// attributes, or built from text or another field it was given (a markdown
// step turning "![](#/x)" into an <img>, a step linking .link). It does not
// see a decoding of the step's own (percent-decoding, a second HTML decoding,
// case folding, base64) or a marker the step composes from "#" and feed text
// (a heading anchor, a table of contents' <a href="#{id}">): such a marker is
// in no string of its input, so it is the step's own. Content no parse may
// read (D110), or a stdin that does not decode, adopts nothing, nor does a
// remainder longer than maxMarkerLen. The work and the memory are linear in
// the output's markers and the input (markerScan), whatever their number and
// lengths.
func adoptStepMarkers(i *RawItem, in string, stdin []byte) {
	out := contentMarkers(i.Content)
	if len(out) == 0 {
		return
	}
	nodes, err := ParseBodyFragment(in)
	if err != nil {
		return
	}
	var given any
	if err := jsonx.Unmarshal(stdin, &given); err != nil {
		return
	}
	held := map[string]bool{}
	for _, n := range nodes {
		for d := range descend(n) {
			for _, a := range d.Attr {
				held[a.Val] = true
			}
		}
	}
	// The output's markers the input's attributes do not hold, each once,
	// none longer than a cache path can be.
	var fresh []string
	for _, local := range out {
		if v := "#" + local; len(local) <= maxMarkerLen && !held[v] {
			held[v] = true
			fresh = append(fresh, v)
		}
	}
	if len(fresh) == 0 {
		return
	}
	s := newMarkerScan(fresh)
	for _, text := range appendStrings(nil, given) {
		s.scan(text)
		s.scan(html.UnescapeString(text))
		if s.left == 0 {
			return
		}
	}
	for m, v := range fresh {
		if !s.found(m) {
			i.Markers.add(v[1:])
		}
	}
}

// maxMarkerLen is the longest marker remainder a step's output may have
// adopted (D201): 4,096 bytes, Linux's PATH_MAX (darwin's is
// 1,024). UploadCacheRef stats the cache dir joined with the remainder, a
// path at least two bytes longer, and the kernel refuses a path of PATH_MAX
// bytes or more (ENAMETOOLONG), which UploadCacheRef declines as errNotAsset
// like any failed Lstat. So leaving a longer one out of the set changes
// nothing for it, and spares markerScan a trie state a byte of it. The one
// exception is a remainder filepath.Join's cleaning shortens under the limit
// (runs of "./" or "/"), which no producer writes: it is declined now,
// failing closed.
const maxMarkerLen = 4096

// markerScan finds which of a set of markers occur in texts
// (D201): an Aho-Corasick automaton over the markers, so its work
// is linear in the texts and the markers together, whatever their number,
// lengths or overlaps. Comparing each marker with each text costs their
// product instead, 11 s an item for a step that unwraps a <noscript> of
// 65,536 images. Its memory is linear too, and small: 14 bytes a trie state
// (at most one a marker byte) in arrays sized once, 8 a marker, and a map
// entry only for a branch, a state's second child or later (at most one a
// marker), since a map entry a byte cost ten times as much. When every
// marker starts with one byte, as an asset marker starts with "#", a scan at
// the root skips to that byte's next occurrence. #enclosure asks it which
// candidate URLs an article names.
type markerScan struct {
	next  []int32          // a state's first child, 0 for none: the root is no state's child
	via   []byte           // the byte leading to next
	more  map[uint64]int32 // edge(state, byte) -> a state's later children
	fail  []int32          // a state's longest proper suffix that is a state
	dict  []int32          // the nearest state on its fail chain that ends a marker, or -1
	flags []uint8          // isEnd, isFound, hasMore
	end   []int32          // per marker: the state that spells it
	n     int32            // the states made
	left  int              // the markers not found yet
	lead  int              // the first byte every marker shares, -1 when they differ
	steps int              // the work done, which TestMarkerScanIsLinear bounds
}

const (
	isEnd   uint8 = 1 << iota // a marker ends at the state
	isFound                   // that marker is found, and so is every one on its dict chain
	hasMore                   // the state has children in more
)

func edge(state int32, b byte) uint64 { return uint64(state)<<8 | uint64(b) }

// newMarkerScan builds the automaton over markers, which are distinct and
// not empty. It builds the trie a depth at a time, the markers longest
// first so that those still growing are a prefix of the order: every proper
// suffix of a new state is shallower, so it is made and linked first.
func newMarkerScan(markers []string) *markerScan {
	size := 1
	for _, v := range markers {
		size += len(v)
	}
	s := &markerScan{
		next:  make([]int32, size),
		via:   make([]byte, size),
		fail:  make([]int32, size),
		dict:  make([]int32, size),
		flags: make([]uint8, size),
		end:   make([]int32, len(markers)),
		n:     1,
		left:  len(markers),
		lead:  -1,
	}
	s.dict[0] = -1
	if len(markers) > 0 {
		s.lead = int(markers[0][0])
		for _, v := range markers[1:] {
			if int(v[0]) != s.lead {
				s.lead = -1
				break
			}
		}
	}
	order := make([]int32, len(markers))
	for m := range order {
		order[m] = int32(m)
	}
	slices.SortFunc(order, func(a, b int32) int { return len(markers[b]) - len(markers[a]) })
	for d, live := 0, len(order); ; d++ {
		for live > 0 && len(markers[order[live-1]]) <= d {
			live--
		}
		if live == 0 {
			return s
		}
		for _, m := range order[:live] {
			s.steps++
			u, b := s.end[m], markers[m][d]
			c := s.child(u, b)
			if c < 0 {
				c = s.add(u, b)
			}
			s.end[m] = c
			if len(markers[m]) == d+1 {
				s.flags[c] |= isEnd
			}
		}
	}
}

// child is the state u's edge on b leads to, or -1.
func (s *markerScan) child(u int32, b byte) int32 {
	if s.next[u] != 0 && s.via[u] == b {
		return s.next[u]
	}
	if s.flags[u]&hasMore != 0 {
		if c, ok := s.more[edge(u, b)]; ok {
			return c
		}
	}
	return -1
}

// add makes u's child on b and links it: its fail is the longest proper
// suffix that is a state, found from u's, and its dict the nearest marker
// end on that chain.
func (s *markerScan) add(u int32, b byte) int32 {
	c := s.n
	s.n++
	if s.next[u] == 0 {
		s.next[u], s.via[u] = c, b
	} else {
		if s.more == nil {
			s.more = map[uint64]int32{}
		}
		s.more[edge(u, b)] = c
		s.flags[u] |= hasMore
	}
	f := int32(0)
	if u != 0 {
		for f = s.fail[u]; ; f = s.fail[f] {
			s.steps++
			if x := s.child(f, b); x >= 0 {
				f = x
				break
			}
			if f == 0 {
				break
			}
		}
	}
	s.fail[c] = f
	if s.flags[f]&isEnd != 0 {
		s.dict[c] = f
	} else {
		s.dict[c] = s.dict[f]
	}
	return c
}

// scan marks found the markers text holds. A state's dict chain is walked
// once over all scans: a state found again was found with its whole chain.
func (s *markerScan) scan(text string) {
	st := int32(0)
	for j := 0; j < len(text) && s.left > 0; j++ {
		s.steps++
		if st == 0 && s.lead >= 0 {
			k := strings.IndexByte(text[j:], byte(s.lead))
			if k < 0 {
				return
			}
			j += k
		}
		for {
			if c := s.child(st, text[j]); c >= 0 {
				st = c
				break
			}
			if st == 0 {
				break
			}
			st = s.fail[st]
			s.steps++
		}
		u := st
		if s.flags[u]&isEnd == 0 {
			u = s.dict[u]
		}
		for ; u > 0 && s.flags[u]&isFound == 0; u = s.dict[u] {
			s.steps++
			s.flags[u] |= isFound
			s.left--
		}
	}
}

// found reports whether a scanned text holds marker m.
func (s *markerScan) found(m int) bool { return s.flags[s.end[m]]&isFound != 0 }

// appendStrings appends every string of a decoded JSON value to dst, object
// keys included.
func appendStrings(dst []string, v any) []string {
	switch v := v.(type) {
	case string:
		dst = append(dst, v)
	case []any:
		for _, e := range v {
			dst = appendStrings(dst, e)
		}
	case map[string]any:
		for k, e := range v {
			dst = appendStrings(append(dst, k), e)
		}
	}
	return dst
}

// contentMarkers lists the "#"-upload markers content carries, each without
// its "#", as RewriteAttrs hands them to its fn: none for content without the
// marker shape or that no parse may read (D110).
func contentMarkers(content string) []string {
	if !HasAssetMarkers(content) {
		return nil
	}
	nodes, err := ParseBodyFragment(content)
	if err != nil {
		return nil
	}
	var out []string
	VisitAssetAttrs(nodes, func(a *html.Attribute) {
		if local, ok := strings.CutPrefix(a.Val, "#"); ok {
			out = append(out, local)
		}
	})
	return out
}

// RewriteAttrs walks the assetAttrs values in content and rewrites their
// "#"-prefixed upload markers via fn (the "#" already stripped). Non-marker
// values never reach fn. fn returns (newValue, true, nil) to replace the
// marker, (_, false, nil) to leave it, or a non-nil error to abort the walk.
// Unparseable content and a no-op pass both return the original string
// verbatim (no re-render), so quoting/whitespace survive when nothing
// changed; an fn or render error is returned with an empty string. It is the
// asset-upload walk behind the end-of-pipeline step in main.Feed.fetch: fn
// owns the upload policy, the item's Markers included (D201).
func RewriteAttrs(content string, fn func(marker string) (string, bool, error)) (string, error) {
	// Marker-less content holds no upload markers — skip the HTML parse entirely
	// (see HasAssetMarkers for the why).
	if !HasAssetMarkers(content) {
		return content, nil
	}
	nodes, err := ParseBodyFragment(content)
	if err != nil {
		// Unparseable content: leave it untouched rather than fail the item.
		return content, nil
	}

	marker := func(val string) (string, bool, error) {
		if !strings.HasPrefix(val, "#") {
			return "", false, nil
		}
		return fn(strings.TrimPrefix(val, "#"))
	}
	changed := false
	for _, n := range nodes {
		c, err := walkNode(n, assetAttrs, marker)
		if err != nil {
			return "", err
		}
		if c {
			changed = true
		}
	}
	if !changed {
		return content, nil
	}

	var b strings.Builder
	for _, n := range nodes {
		if err := html.Render(&b, n); err != nil {
			return "", err
		}
	}
	return b.String(), nil
}

// ParseBodyFragment parses content as an HTML body fragment. Callers treat a
// parse failure as "leave the content alone" — published content is immutable.
// It is the one place the write path parses content, so it refuses content
// whose tree could amplify (Amplifies) with ErrAmplifies before building any
// (D110). The one parse without that scan is a checked session's of the exact
// string its own scan passed (NewCheckedSession).
func ParseBodyFragment(content string) ([]*html.Node, error) {
	if Amplifies(content) {
		return nil, ErrAmplifies
	}
	return parseFragment(content)
}

// parseFragment is ParseBodyFragment's parse without its scan (D110): only
// for a string Amplifies has already passed, which only a checked session
// holds (Session.DOM).
func parseFragment(content string) ([]*html.Node, error) {
	return html.ParseFragment(strings.NewReader(content), newElem(atom.Body))
}

// VisitAssetAttrs calls fn on each attribute in the assetAttrs
// element/attribute set, depth-first across nodes. It is the visit-style view
// of the same table the upload step's RewriteAttrs and AbsolutizeNodes walk,
// exported for the engine's asset-key harvesting, so none of them can drift
// on which attributes carry asset references.
func VisitAssetAttrs(nodes []*html.Node, fn func(a *html.Attribute)) {
	for _, n := range nodes {
		_ = visitNode(n, assetAttrs, func(a *html.Attribute) error {
			fn(a)
			return nil
		})
	}
}

// walkNode applies fn to the attrs-listed attributes on n and its descendants,
// replacing each value when fn returns ok. Returns true if any value changed, or
// the first error fn returns (which stops the walk). The replace-style face of
// visitNode below, kept for #selfhost and RewriteAttrs.
func walkNode(n *html.Node, attrs map[string][]string, fn func(val string) (string, bool, error)) (bool, error) {
	changed := false
	err := visitNode(n, attrs, func(a *html.Attribute) error {
		nv, ok, err := fn(a.Val)
		if err != nil {
			return err
		}
		if ok {
			a.Val = nv
			changed = true
		}
		return nil
	})
	if err != nil {
		return false, err
	}
	return changed, nil
}

// visitNode applies fn to the attrs-listed attributes on n and its
// descendants; the first error fn returns stops the walk.
func visitNode(n *html.Node, attrs map[string][]string, fn func(a *html.Attribute) error) error {
	for d := range descend(n) {
		if d.Type != html.ElementNode {
			continue
		}
		for _, name := range attrs[d.Data] {
			for i := range d.Attr {
				if d.Attr[i].Key != name {
					continue
				}
				if err := fn(&d.Attr[i]); err != nil {
					return err
				}
			}
		}
	}
	return nil
}
