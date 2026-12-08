package mod

import (
	"fmt"
	"math/rand"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/html"
)

func countSub(s, sub string) int { return strings.Count(s, sub) }

// The motivating case (a WordPress blog): a WordPress plugin prepends a bare
// featured image the body repeats with alt text and dimensions. The rich body
// copy survives; the bare lead and its emptied wrapper go.
func TestDedupMediaLeadDuplicateKeepsRichCopy(t *testing.T) {
	got := runMod(t, "#dedupmedia",
		`<p><img src="https://x.org/up/a.jpg"></p><p>cap</p>`+
			`<blockquote><img src="https://x.org/up/a.jpg" alt="t" width="383" height="680"><p>[link]</p></blockquote>`)
	if countSub(got, "<img") != 1 {
		t.Fatalf("want 1 img, got %q", got)
	}
	if !strings.Contains(got, `alt="t"`) {
		t.Errorf("rich copy should survive, got %q", got)
	}
	if !strings.HasPrefix(got, "<p>cap") {
		t.Errorf("lead image wrapper should be pruned, got %q", got)
	}
}

// A resized WordPress variant (-150x150) is the same picture; the canonical
// full-size file wins even when the variant carries alt text.
func TestDedupMediaSizeVariantCanonicalWins(t *testing.T) {
	got := runMod(t, "#dedupmedia",
		`<p><img src="https://x.org/up/b.jpg"></p><p><img src="https://x.org/up/b-150x150.jpg" alt="thumb"></p>`)
	if countSub(got, "<img") != 1 || strings.Contains(got, "150x150") {
		t.Fatalf("canonical file should win over sized variant, got %q", got)
	}
}

// A wp.com Photon proxy URL is the same file as the direct one.
func TestDedupMediaPhotonProxy(t *testing.T) {
	got := runMod(t, "#dedupmedia",
		`<p><img src="https://i0.wp.com/x.org/up/c.jpg?resize=300,200"></p><p>t</p><p><img src="https://x.org/up/c.jpg" alt="z"></p>`)
	if countSub(got, "<img") != 1 || strings.Contains(got, "i0.wp.com") {
		t.Fatalf("proxied duplicate should collapse to the canonical copy, got %q", got)
	}
}

func TestDedupMediaQueryStringVariant(t *testing.T) {
	got := runMod(t, "#dedupmedia",
		`<p><img src="https://x.org/d.jpg?w=600"></p><p>t</p><p><img src="https://x.org/d.jpg" alt="q"></p>`)
	if countSub(got, "<img") != 1 {
		t.Fatalf("query-string duplicate should collapse, got %q", got)
	}
}

// Distinct images are untouched — and the content comes back VERBATIM (no
// re-render), so quoting/whitespace survive a no-op pass.
func TestDedupMediaUniqueImagesVerbatim(t *testing.T) {
	in := `<p><img src='https://x.org/e1.jpg'></p>` + "\n" + `<p><img src=https://x.org/e2.jpg></p>`
	if got := runMod(t, "#dedupmedia", in); got != in {
		t.Fatalf("unique images must be a verbatim no-op, got %q", got)
	}
}

func TestDedupMediaThreeCopiesKeepOne(t *testing.T) {
	got := runMod(t, "#dedupmedia",
		`<img src="https://x.org/f.jpg"><img src="https://x.org/f.jpg" alt="k"><img src="https://x.org/f.jpg">`)
	if countSub(got, "<img") != 1 || !strings.Contains(got, `alt="k"`) {
		t.Fatalf("want only the alt'd copy, got %q", got)
	}
}

// Removing a duplicate prunes wrappers left saying nothing (<a> around it,
// then the emptied <p>), but never a wrapper that still has text.
func TestDedupMediaPrunesEmptyWrappers(t *testing.T) {
	got := runMod(t, "#dedupmedia",
		`<p><a href="https://x.org/g"><img src="https://x.org/g.jpg"></a></p><p>txt <img src="https://x.org/g.jpg" alt="g"></p>`)
	if countSub(got, "<img") != 1 || strings.Contains(got, "<a") || countSub(got, "<p") != 1 {
		t.Fatalf("wrappers should prune with the removed duplicate, got %q", got)
	}
}

func TestDedupMediaVideoDuplicate(t *testing.T) {
	got := runMod(t, "#dedupmedia",
		`<video src="https://x.org/v.mp4"></video><p>t</p>`+
			`<video src="https://x.org/v.mp4" controls poster="https://x.org/p.jpg"></video>`)
	if countSub(got, "<video") != 1 || !strings.Contains(got, "controls") {
		t.Fatalf("want the controls+poster copy only, got %q", got)
	}
}

// The same file behind different element types is not a duplicate (an <img>
// and a <video> render differently even off one URL).
func TestDedupMediaTagsNotMerged(t *testing.T) {
	in := `<img src="https://x.org/h.jpg"><video src="https://x.org/h.jpg"></video>`
	if got := runMod(t, "#dedupmedia", in); got != in {
		t.Fatalf("cross-tag same-URL must be a no-op, got %q", got)
	}
}

func TestDedupMediaNoMediaVerbatim(t *testing.T) {
	for _, in := range []string{"<p>hello</p>", ""} {
		if got := runMod(t, "#dedupmedia", in); got != in {
			t.Fatalf("no-media content must come back verbatim, got %q", got)
		}
	}
}

// Images functioning as text or layout repeat on purpose: WordPress emoji
// (<img class="wp-smiley">, s.w.org URLs, emoji alt), small icons, and
// spacer/placeholder gifs never join a dedup group.
func TestDedupMediaGlyphsExempt(t *testing.T) {
	cases := map[string]string{
		"wp-smiley": `<p>go <img src="https://s.w.org/images/core/emoji/15.1.0/72x72/27a1.png" alt="➡" class="wp-smiley" style="height: 1em; max-height: 1em;"> A</p>` +
			`<p>go <img src="https://s.w.org/images/core/emoji/15.1.0/72x72/27a1.png" alt="➡" class="wp-smiley" style="height: 1em; max-height: 1em;"> B</p>`,
		"bare s.w.org (post-sanitize form)": `<p><img src="https://s.w.org/images/core/emoji/15.1.0/72x72/27a1.png"> x</p>` +
			`<p><img src="https://s.w.org/images/core/emoji/15.1.0/72x72/27a1.png"> y</p>`,
		"twemoji class + emoji alt": `<p><img class="emoji" alt="🔥" src="https://cdn.example/72/1f525.png"> a` +
			` <img class="emoji" alt="🔥" src="https://cdn.example/72/1f525.png"> b</p>`,
		"small icons":       `<img src="https://x.org/star.png" width="48" height="48"><img src="https://x.org/star.png" width="48" height="48">`,
		"blank.gif spacers": `<img height="80" src="https://x.org/themes/t/images/default/blank.gif"><p>a</p><img height="80" src="https://x.org/themes/t/images/default/blank.gif">`,
	}
	for name, in := range cases {
		if got := runMod(t, "#dedupmedia", in); got != in {
			t.Errorf("%s: glyphs must never dedup, got %q", name, got)
		}
	}
}

// The glyph exemption must not shadow a real duplicate in the same article.
func TestDedupMediaMixedGlyphAndContentDup(t *testing.T) {
	emoji := `<img class="wp-smiley" style="height:1em" src="https://s.w.org/images/core/emoji/15.1.0/72x72/27a1.png" alt="➡">`
	got := runMod(t, "#dedupmedia",
		`<p><img src="https://x.org/big.jpg"></p><p>`+emoji+` deal `+emoji+`</p>`+
			`<p><img src="https://x.org/big.jpg" alt="d" width="800" height="600"></p>`)
	if countSub(got, "big.jpg") != 1 {
		t.Errorf("content duplicate should collapse, got %q", got)
	}
	if countSub(got, "emoji/15.1.0") != 2 {
		t.Errorf("repeated emoji must survive, got %q", got)
	}
}

// TestDedupMediaKeepTagWrapperSurvives pins the pruning safety guarantee
// (hasRealContent's keep-tag branch): removing a duplicate <img> must NOT prune
// a wrapper that still holds a DISTINCT keep-worthy element (another <img>, or a
// <table>) — only wrappers left saying nothing collapse.
func TestDedupMediaKeepTagWrapperSurvives(t *testing.T) {
	cases := map[string]struct {
		in       string
		survives string
		wantImgs int
	}{
		"sibling img keeps div": {
			`<div><img src="https://x.org/dup.jpg"><img src="https://x.org/other.jpg"></div>` +
				`<p>t <img src="https://x.org/dup.jpg" alt="k"></p>`,
			"other.jpg", 2, // the div's other.jpg + the surviving alt copy
		},
		"sibling table keeps div": {
			`<div><img src="https://x.org/dup.jpg"><table><tr><td>cell</td></tr></table></div>` +
				`<p>t <img src="https://x.org/dup.jpg" alt="k"></p>`,
			"<table", 1, // only the surviving alt copy remains an <img>
		},
	}
	for name, c := range cases {
		got := runMod(t, "#dedupmedia", c.in)
		if n := countSub(got, "<img"); n != c.wantImgs {
			t.Errorf("%s: want %d img(s), got %d in %q", name, c.wantImgs, n, got)
		}
		if !strings.Contains(got, `alt="k"`) {
			t.Errorf("%s: rich duplicate copy should survive, got %q", name, got)
		}
		if !strings.Contains(got, c.survives) {
			t.Errorf("%s: wrapper holding a distinct keep-tag (%q) must survive, got %q", name, c.survives, got)
		}
		if !strings.Contains(got, "<div") {
			t.Errorf("%s: the <div> wrapper must survive pruning, got %q", name, got)
		}
	}
}

// regexpMediaFileID is the pre-simplification implementation, kept as the
// oracle. It must stay a literal transcription of the three patterns.
func regexpMediaFileID(src string) string {
	u := mediaSchemeRe.ReplaceAllString(strings.TrimSpace(src), "")
	u = mediaPhotonRe.ReplaceAllString(u, "")
	if i := strings.IndexAny(u, "?#"); i >= 0 {
		u = u[:i]
	}
	return mediaWPSizeRe.ReplaceAllString(u, "$1")
}

// TestMediaFileIDMatchesRegexpForms holds the string implementations to the
// three anchored patterns they replaced, which stay declared as the
// specification. Fixed edge cases first (empty, bare scheme, uppercase host,
// a dotless name, a size suffix with no dash, a two-dot extension), then a
// couple hundred thousand random strings drawn from the alphabet the patterns
// care about — the shapes nobody thinks to write by hand.
func TestMediaFileIDMatchesRegexpForms(t *testing.T) {
	fixed := []string{
		"", ".", "..", "-", "x", "http://", "https://", "HTTP://a/b.jpg",
		"https://i0.wp.com/site/x.jpg", "https://I3.WP.COM/site/x.jpg",
		"i9.wp.com/a/b-100x200.png", "http://ex.com/a/foo-383x680.jpg",
		"foo-383x680.jpg", "-100x200.jpg", "foo-100x200.tar.gz", "foo-x200.jpg",
		"foo-100x.jpg", "foo100x200.jpg", "foo-100x200.", "foo-100x200",
		"foo-100x200.JPG", "a/b/c-1x1.gif?x=1#frag", "  https://e.com/p.png  ",
		"https://e.com/p.png#a-1x1.gif", "i.wp.com/x.jpg", "iz.wp.com/x.jpg",
		"foo-0x0.a", "foo--1x1.jpg", "https://x/-1x1.webp", "foo-12x34.jpeg",
	}
	for _, s := range fixed {
		if got, want := mediaFileID(s), regexpMediaFileID(s); got != want {
			t.Errorf("mediaFileID(%q) = %q, regexp form = %q", s, got, want)
		}
	}
	// Random strings from the alphabet the patterns care about.
	const alpha = "abzAZ09-x./:htps?#w mcoi"
	r := rand.New(rand.NewSource(7)) //nolint:gosec // G404: a FIXED seed is the point — the corpus must be reproducible
	for range 200000 {
		n := r.Intn(24)
		var b strings.Builder
		for range n {
			b.WriteByte(alpha[r.Intn(len(alpha))])
		}
		s := b.String()
		if got, want := mediaFileID(s), regexpMediaFileID(s); got != want {
			t.Fatalf("mediaFileID(%q) = %q, regexp form = %q", s, got, want)
		}
	}
}

// A batch of removals prunes its wrappers in one walk of the article: a climb
// per removed copy walked its parent's subtree again each time, and a <div>
// holding n empty <span>s before n copies of a picture took 36 s at 3.2 MB.
// Here, at 2 MB, the climbs took 18 s and the walk takes a few
// hundredths of a second; the ceiling sits far from both.
func TestDedupMediaManyCopiesLinear(t *testing.T) {
	if raceEnabled {
		t.Skip("a timing ceiling under -race measures the detector")
	}
	const n = 40000
	in := "<div>" + strings.Repeat("<span></span>", n) +
		strings.Repeat(`<img src="https://example.com/a.jpg">`, n) + "</div>"
	start := time.Now()
	got := runMod(t, "#dedupmedia", in)
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("#dedupmedia took %v over %d copies behind %d empty wrappers, want well under 2s", d, n, n)
	}
	if countSub(got, "<img") != 1 || countSub(got, "<span>") != n {
		t.Errorf("want one copy and the %d spans, got %d copies and %d spans", n, countSub(got, "<img"), countSub(got, "<span>"))
	}
}

// pruneEmptied leaves what a climb after each removal (pruneEmptyWrappers)
// leaves, over random trees: wrappers nested and side by side, blank and real
// text, comments, keep-worthy elements, and media removed in a random order,
// a copy sometimes inside another (an <img> in a <video>), the batch in
// another order than the climbs.
func TestPruneEmptiedMatchesClimbs(t *testing.T) {
	r := rand.New(rand.NewSource(11)) //nolint:gosec // G404: a FIXED seed is the point — the sweep must be reproducible
	var tree func(depth int) string
	tree = func(depth int) string {
		var b strings.Builder
		for range 1 + r.Intn(4) {
			switch k := r.Intn(10); {
			case k < 4 && depth > 0:
				tag := []string{"div", "p", "span", "a", "figure"}[r.Intn(5)]
				fmt.Fprintf(&b, "<%s>%s</%s>", tag, tree(depth-1), tag)
			case k < 6:
				fmt.Fprintf(&b, `<img src="https://example.com/%d.jpg">`, r.Intn(3))
			case k == 6:
				fmt.Fprintf(&b, `<video src="https://example.com/v.mp4">%s</video>`, tree(0))
			case k == 7:
				b.WriteString([]string{" ", "\n", "x"}[r.Intn(3)])
			default:
				b.WriteString([]string{"<br>", "<!-- c -->", "<table><tr><td></td></tr></table>", "<iframe></iframe>"}[r.Intn(4)])
			}
		}
		return b.String()
	}
	media := func(body *html.Node) []*html.Node {
		var out []*html.Node
		for n := range descend(body) {
			if n.Type == html.ElementNode && mediaTags[n.Data] {
				out = append(out, n)
			}
		}
		return out
	}
	for range 5000 {
		in := tree(4)
		climbs, batch := ParseBodyHTML(in), ParseBodyHTML(in)
		a, b := media(climbs), media(batch)
		var picked []int
		for i := range a {
			if r.Intn(2) == 0 {
				picked = append(picked, i)
			}
		}
		r.Shuffle(len(picked), func(i, j int) { picked[i], picked[j] = picked[j], picked[i] })
		for _, i := range picked {
			parent := a[i].Parent
			parent.RemoveChild(a[i])
			pruneEmptyWrappers(parent, climbs)
		}
		r.Shuffle(len(picked), func(i, j int) { picked[i], picked[j] = picked[j], picked[i] })
		var parents []*html.Node
		for _, i := range picked {
			parents = append(parents, b[i].Parent)
			b[i].Parent.RemoveChild(b[i])
		}
		pruneEmptied(batch, parents)
		want, _ := renderBodyHTML(climbs)
		got, _ := renderBodyHTML(batch)
		if got != want {
			t.Fatalf("%q less %d media: batch\n%q, climbs\n%q", in, len(picked), got, want)
		}
	}
}
