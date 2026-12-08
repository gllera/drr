package mod

import (
	"strings"
	"testing"
	"time"
)

// utm_* parameters are dropped; other parameters keep order and encoding.
func TestUntrackUTMStripped(t *testing.T) {
	got := runMod(t, "#untrack",
		`<a href="https://x.org/p?id=3&amp;utm_source=rss&amp;utm_medium=feed&amp;page=2">l</a>`)
	if !strings.Contains(got, `href="https://x.org/p?id=3&amp;page=2"`) {
		t.Fatalf("utm params should be stripped, others kept in order, got %q", got)
	}
}

// A query reduced to nothing loses its "?"; fragments survive.
func TestUntrackFullQueryRemoved(t *testing.T) {
	got := runMod(t, "#untrack", `<a href="https://x.org/p?fbclid=abc#frag">l</a>`)
	if !strings.Contains(got, `href="https://x.org/p#frag"`) {
		t.Fatalf("emptied query should drop the ?, keep fragment, got %q", got)
	}
}

// A URL with NO query whose fragment itself contains "?" must be left intact —
// the "?" belongs to the fragment (a hash router route), not a query, so nothing
// is stripped.
func TestUntrackQuerylessFragmentWithQuestionMarkKept(t *testing.T) {
	got := runMod(t, "#untrack", `<a href="https://x.org/a#route?fbclid=123">l</a>`)
	if !strings.Contains(got, `href="https://x.org/a#route?fbclid=123"`) {
		t.Fatalf("fragment containing ? must be preserved verbatim, got %q", got)
	}
}

// Media srcs are cleaned like anchors.
func TestUntrackImgSrcParams(t *testing.T) {
	got := runMod(t, "#untrack", `<img src="https://x.org/a.jpg?w=640&amp;mc_eid=xyz">`)
	if !strings.Contains(got, `src="https://x.org/a.jpg?w=640"`) {
		t.Fatalf("img tracking params should be stripped, got %q", got)
	}
}

// Non-http(s) URLs are never touched — relative asset keys included.
func TestUntrackNonHTTPUntouched(t *testing.T) {
	in := `<a href="mailto:a@b.c?subject=utm_source">m</a><img src="assets/ab/cd.webp">`
	if got := runMod(t, "#untrack", in); got != in {
		t.Fatalf("non-http URLs must pass through, got %q", got)
	}
}

// A 1x1 beacon is removed and its emptied wrapper pruned.
func TestUntrackPixelRemoved(t *testing.T) {
	got := runMod(t, "#untrack",
		`<p>text</p><p><img src="https://x.org/open.gif" width="1" height="1"></p>`)
	if strings.Contains(got, "<img") || strings.Contains(got, "open.gif") {
		t.Fatalf("1x1 pixel should be removed, got %q", got)
	}
	if got != "<p>text</p>" {
		t.Errorf("emptied wrapper should be pruned, got %q", got)
	}
}

// Known beacon endpoints are removed regardless of declared size.
func TestUntrackBeaconEndpointRemoved(t *testing.T) {
	for _, src := range []string{
		"https://feeds.feedburner.com/~r/SomeFeed/~4/abcdef",
		"https://xyz.list-manage.com/track/open.php?u=1&id=2",
		"https://pixel.wp.com/b.gif?host=x.org",
	} {
		got := runMod(t, "#untrack", `<p>t</p><img src="`+src+`">`)
		if strings.Contains(got, "<img") {
			t.Errorf("beacon %q should be removed, got %q", src, got)
		}
	}
}

// Small-but-real images stay: only <=2px on both sides classifies as beacon.
func TestUntrackSmallIconKept(t *testing.T) {
	in := `<img src="https://x.org/icon.png" width="16" height="16">`
	if got := runMod(t, "#untrack", in); got != in {
		t.Fatalf("16px icon must survive, got %q", got)
	}
}

// A lazy placeholder declaring 1x1 is not a beacon while its data-src holds
// the real image.
func TestUntrackLazyPlaceholderKept(t *testing.T) {
	in := `<img src="https://x.org/sp.gif" width="1" height="1" data-src="https://x.org/real.jpg">`
	if got := runMod(t, "#untrack", in); got != in {
		t.Fatalf("lazy placeholder must survive for #unlazy, got %q", got)
	}
}

// The trailing WordPress syndication footer is removed.
func TestUntrackWPTrailerRemoved(t *testing.T) {
	got := runMod(t, "#untrack",
		`<p>body</p><p>The post <a href="https://x.org/p">Title</a> appeared first on <a href="https://x.org">X</a>.</p>`)
	if got != "<p>body</p>" {
		t.Fatalf("WP trailer should be removed, got %q", got)
	}
}

// The phrase mid-article is not a trailer.
func TestUntrackWPTrailerMidArticleKept(t *testing.T) {
	in := `<p>The post X appeared first on Y.</p><p>more body</p>`
	if got := runMod(t, "#untrack", in); got != in {
		t.Fatalf("mid-article phrase must survive, got %q", got)
	}
}

// Clean content returns verbatim — odd quoting preserved.
func TestUntrackNoOpVerbatim(t *testing.T) {
	in := `<p ><a href='https://x.org/p?id=3'>a &amp; b</a></p >`
	if got := runMod(t, "#untrack", in); got != in {
		t.Fatalf("no-op must return verbatim, got %q", got)
	}
}

// The alternate "... first appeared on ..." phrasing is also a WordPress
// syndication trailer (wpTrailerRe allows both orderings).
func TestUntrackWPTrailerFirstAppearedOn(t *testing.T) {
	got := runMod(t, "#untrack",
		`<p>body</p><p>The post <a href="https://x.org/p">Title</a> first appeared on <a href="https://x.org">X</a>.</p>`)
	if got != "<p>body</p>" {
		t.Fatalf("'first appeared on' trailer should be removed, got %q", got)
	}
}

// A trailer followed by a trailing whitespace-only text node still matches:
// removeWPTrailer skips blank trailing text nodes to find the last element.
func TestUntrackWPTrailerTrailingWhitespaceNode(t *testing.T) {
	got := runMod(t, "#untrack", "<p>body</p><p>The post X first appeared on Y.</p>\n  ")
	if strings.Contains(got, "first appeared on") {
		t.Fatalf("trailer before a whitespace text node should be removed, got %q", got)
	}
	if !strings.Contains(got, "<p>body</p>") {
		t.Errorf("real body should survive trailer removal, got %q", got)
	}
}

// The Spanish WordPress trailers are removed like the English one (D180).
func TestUntrackSpanishTrailersRemoved(t *testing.T) {
	for name, trailer := range map[string]string{
		"aparece": `<p>La entrada <a href="https://example.com/p">Un titulo</a> aparece primero en <a href="https://example.com">Example Site</a>.</p>`,
		"publico": `<p>La entrada Un titulo se publicó primero en Example Site.</p>`,
		"noticia": `<p>La noticia Un titulo fue publicada originalmente en Example Site por Ana Perez.</p>`,
		"upper":   `<p>LA ENTRADA Un titulo APARECE PRIMERO EN Example Site.</p>`,
		"wrapped": `<div><span>La entrada Un titulo</span> aparece primero en <a href="https://example.com">Example Site</a>.</div>`,
	} {
		t.Run(name, func(t *testing.T) {
			got := runMod(t, "#untrack", "<p>cuerpo</p>"+trailer)
			if got != "<p>cuerpo</p>" {
				t.Fatalf("Spanish trailer should be removed, got %q", got)
			}
		})
	}
}

// A sentence that merely contains the phrase, or a trailer that is not the last
// element, is body text and stays.
func TestUntrackSpanishTrailerKept(t *testing.T) {
	for name, in := range map[string]string{
		"midsentence": `<p>cuerpo</p><p>Dice que la entrada aparece primero en la portada, y luego baja.</p>`,
		"notlast":     `<p>La entrada Un titulo aparece primero en Example Site.</p><p>mas cuerpo</p>`,
		"noticia":     `<p>La noticia Un titulo fue publicada originalmente en Example Site por Ana.</p><p>mas</p>`,
	} {
		t.Run(name, func(t *testing.T) {
			if got := runMod(t, "#untrack", in); got != in {
				t.Fatalf("got %q, want it verbatim %q", got, in)
			}
		})
	}
}

// An <hr> left last by the removal goes too, for the Spanish and the English
// trailer alike; an <hr> elsewhere stays.
func TestUntrackTrailerTakesItsHr(t *testing.T) {
	for name, in := range map[string]string{
		"es":     `<p>cuerpo</p><hr><p>La noticia Un titulo fue publicada originalmente en Example Site por Ana.</p>`,
		"en":     `<p>cuerpo</p><hr/><p>The post Title appeared first on Example Site.</p>`,
		"spaced": "<p>cuerpo</p>\n<hr>\n<p>La entrada X aparece primero en Y.</p>\n",
	} {
		t.Run(name, func(t *testing.T) {
			got := runMod(t, "#untrack", in)
			if strings.Contains(got, "<hr") || !strings.Contains(got, "<p>cuerpo</p>") {
				t.Fatalf("trailer and its hr should go, got %q", got)
			}
		})
	}
	in := `<p>a</p><hr><p>b</p><p>La entrada X aparece primero en Y.</p>`
	if got := runMod(t, "#untrack", in); got != `<p>a</p><hr/><p>b</p>` {
		t.Fatalf("an hr before body must stay, got %q", got)
	}
	// no trailer: a final hr is untouched
	if got := runMod(t, "#untrack", `<p>a</p><hr>`); got != `<p>a</p><hr>` {
		t.Fatalf("lone hr must stay, got %q", got)
	}
}

// A #readability selector= keeps its container (D182), so the
// trailer sits inside the single element that wraps the article, or several
// (D180): it goes with its <hr> there, innermost first, so a
// wrapper whose own text reads like a trailer keeps the story; a wrapper the
// removal empties goes too. The phrase mid-wrapper stays.
func TestUntrackTrailerInsideAWrapper(t *testing.T) {
	for name, c := range map[string]struct{ in, want string }{
		"container": {
			"<div id=\"content_wrapper\"><p>cuerpo</p><hr><p>La entrada X aparece primero en Example Site.</p>\n</div>",
			"<div id=\"content_wrapper\"><p>cuerpo</p>\n</div>",
		},
		"nested wrappers": {
			`<article><div class="entry"><p>body</p><p>The post X appeared first on Example Site.</p></div></article>`,
			`<article><div class="entry"><p>body</p></div></article>`,
		},
		"a wrapper whose text reads like a trailer": {
			`<div><p>La entrada al museo es gratis los domingos.</p><p>La entrada X aparece primero en Example Site.</p></div>`,
			`<div><p>La entrada al museo es gratis los domingos.</p></div>`,
		},
		"a wrapper holding only the trailer": {
			`<div class="entry"><p>The post X appeared first on Example Site.</p></div>`,
			``,
		},
		"the trailer alone": {
			`<p>The post X appeared first on Example Site.</p>`,
			``,
		},
		"the last of several wrappers": {
			`<p>intro</p><div><p>The post X appeared first on Example Site.</p></div>`,
			`<p>intro</p>`,
		},
		"an hr outside the wrapper it empties": {
			`<div class="a"><p>body</p></div><hr><div class="b"><p>La entrada X aparece primero en Example Site.</p></div>`,
			`<div class="a"><p>body</p></div>`,
		},
		"mid-wrapper": {
			`<div><p>La entrada X aparece primero en Example Site.</p><p>mas cuerpo</p></div>`,
			`<div><p>La entrada X aparece primero en Example Site.</p><p>mas cuerpo</p></div>`,
		},
		"a wrapper ending in loose text": {
			`<div><p>La entrada al museo es gratis. </p><p>Aparece primero en la lista.</p> fin</div>`,
			`<div><p>La entrada al museo es gratis. </p><p>Aparece primero en la lista.</p> fin</div>`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			if got := runMod(t, "#untrack", c.in); got != c.want {
				t.Errorf("got %q, want %q", got, c.want)
			}
		})
	}
}

// TestTrackerHintsAreNecessary pins the pre-filter's one obligation: every
// string trackerPixelRe accepts must contain a hint, or matchesTrackerPixel
// would silently stop recognising a tracker the pattern still lists. The corpus
// is one canonical URL per alternative plus near-misses; each is checked BOTH
// ways, so a hint that is merely sufficient (or a pattern edit that outgrows
// its hint) fails here rather than in production.
func TestTrackerHintsAreNecessary(t *testing.T) {
	corpus := []string{
		"https://feeds.feedburner.com/~r/blog/~4/abc123",
		"https://pixel.wp.com/g.gif?v=ext",
		"https://stats.wordpress.com/b.gif?host=x",
		"https://stats.wordpress.com/g.gif?host=x",
		"https://list.us1.list-manage.com/track/open.php?u=1",
		"https://www.google-analytics.com/collect?v=1",
		"https://www.google-analytics.com/__utm.gif?x=1",
		"https://www.facebook.com/tr?id=1&ev=PageView",
		"https://b.scorecardresearch.com/p?c1=2",
		"https://pixel.quantserve.com/pixel/p-1.gif",
		"https://ad.doubleclick.net/ddm/x",
		"https://mc.yandex.ru/watch/12345",
		// Case variance: the pattern is (?i), so the filter must be too.
		"https://PIXEL.WP.COM/g.gif",
		"HTTPS://Feeds.FeedBurner.com/~r/blog/~4/x",
		// Near-misses that must stay unmatched by both.
		"https://example.com/image.png",
		"https://feedburner.com/not-a-tracker.png",
		"https://facebook.com/trending",
		"https://cdn.example.com/pixel-art.png",
		"",
	}
	for _, u := range corpus {
		want := trackerPixelRe.MatchString(u)
		if u == "" {
			want = false // matchesTrackerPixel short-circuits the empty src
		}
		if got := matchesTrackerPixel(u); got != want {
			t.Errorf("matchesTrackerPixel(%q) = %v, trackerPixelRe = %v — the hint list no longer implies the pattern", u, got, want)
		}
	}
}

// The pixels' wrappers are pruned in one walk of the article, as
// #dedupmedia's copies' are (pruneEmptied): a climb per pixel walked its
// parent's subtree again each time, 10 s for 2.3 MB of pixels behind empty
// wrappers. Here, at 2.8 MB, the climbs took 21 s and the walk takes a
// few hundredths of a second; the ceiling sits far from both.
func TestUntrackManyPixelsLinear(t *testing.T) {
	if raceEnabled {
		t.Skip("a timing ceiling under -race measures the detector")
	}
	const n = 40000
	in := "<div>" + strings.Repeat("<span></span>", n) +
		strings.Repeat(`<img src="https://example.com/p.gif" width="1" height="1">`, n) + "<p>story</p></div>"
	start := time.Now()
	got := runMod(t, "#untrack", in)
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("#untrack took %v over %d pixels behind %d empty wrappers, want well under 2s", d, n, n)
	}
	if strings.Contains(got, "<img") || countSub(got, "<span>") != n || !strings.Contains(got, "<p>story</p>") {
		t.Errorf("want the pixels gone and the rest kept, got %d imgs and %d spans", countSub(got, "<img"), countSub(got, "<span>"))
	}
}
