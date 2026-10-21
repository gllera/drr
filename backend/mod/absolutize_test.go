package mod

import (
	"net/url"
	"strings"
	"testing"

	"github.com/go-shiori/dom"
	"golang.org/x/net/html"
)

// absolutize runs AbsolutizeNodes over a parsed content fragment and returns
// the rendered result and the reported change.
func absolutize(t *testing.T, content, base string, page bool) (string, bool) {
	t.Helper()
	u, err := url.Parse(base)
	if err != nil {
		t.Fatalf("base %q: %v", base, err)
	}
	body := parseBodyHTML(content)
	if body == nil {
		t.Fatalf("content did not parse: %q", content)
	}
	changed := AbsolutizeNodes([]*html.Node{body}, u, page)
	out, ok := renderBodyHTML(body)
	if !ok {
		t.Fatal("render failed")
	}
	return out, changed
}

// Feed content (page=false) resolves the asset attributes only: a site-relative
// reference in the feed's own markup resolves against the item's link, while
// ingest "#"-markers, in-page anchors, self-hosted assets/ keys and anything
// already absolute survive untouched — and so do the lazy-load attributes and
// srcset, which the always-on pass over feed content has never touched.
func TestAbsolutizeNodesFeedContent(t *testing.T) {
	got, changed := absolutize(t,
		`<img src="/i.jpg"><img src="i.jpg"><a href="//cdn.example.com/f">f</a>`+
			`<a href="#fn1">fn</a><img src="#/photo.jpg"><img src="assets/ab/cdef.webp">`+
			`<video src="https://example.net/v.mp4" poster="../p.jpg"></video><audio src=" /a.mp3 "></audio>`+
			`<img data-src="/lazy.jpg" srcset="/s-1.jpg 1x" data-srcset="/s-2.jpg 2x">`,
		"https://example.com/post/1", false)
	if !changed {
		t.Fatal("changed = false, want true")
	}
	for _, want := range []string{
		`src="https://example.com/i.jpg"`,      // rooted
		`src="https://example.com/post/i.jpg"`, // path-relative
		`href="https://cdn.example.com/f"`,     // protocol-relative
		`poster="https://example.com/p.jpg"`,   // dot-segment relative
		`src="https://example.com/a.mp3"`,      // surrounding whitespace trimmed
		`href="#fn1"`,                          // in-page anchor
		`src="#/photo.jpg"`,                    // ingest upload marker
		`src="assets/ab/cdef.webp"`,            // self-hosted key (data-dir relative)
		`src="https://example.net/v.mp4"`,      // already absolute
		`data-src="/lazy.jpg"`,                 // lazy attribute: page-only
		`srcset="/s-1.jpg 1x"`,                 // srcset: page-only
		`data-srcset="/s-2.jpg 2x"`,            // data-srcset: page-only
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %s in %q", want, got)
		}
	}
}

// A fetched page (page=true) also resolves what lazy-load markup hides its
// media in — the attributes #unlazy promotes and every srcset candidate — and
// resolves a path-relative assets/ reference, which on a publisher's page is
// the publisher's own path rather than a self-hosted key.
func TestAbsolutizeNodesPage(t *testing.T) {
	got, changed := absolutize(t,
		`<a href="/salir/123">deal</a><a href="#comments">c</a><img src="#/photo.jpg">`+
			`<img src="assets/logo.png">`+
			`<img src="data:image/gif;base64,R0lGOD" data-src="/img/lazy.jpg">`+
			`<img data-lazy-src="//cdn.example.com/l.jpg" data-original="true" data-orig-src="rel.jpg">`+
			`<video data-src="/v.mp4"></video><audio data-lazyload="/a.mp3"></audio>`+
			`<p data-src="/not-media.jpg"></p>`+
			`<img srcset="/a-320.jpg 320w, b-640.jpg 640w,https://example.org/c.jpg 1280w">`+
			`<img data-srcset="  /d.jpg 1x ,/d@2x.jpg 2x  ">`,
		"https://example.com/articles/2026/deal", true)
	if !changed {
		t.Fatal("changed = false, want true")
	}
	for _, want := range []string{
		`href="https://example.com/salir/123"`,
		`href="#comments"`,                                        // in-page anchor stays
		`src="#/photo.jpg"`,                                       // "#" is never resolved
		`src="https://example.com/articles/2026/assets/logo.png"`, // the publisher's path
		`src="data:image/gif;base64,R0lGOD"`,                      // absolute (data:) stays
		`data-src="https://example.com/img/lazy.jpg"`,
		`data-lazy-src="https://cdn.example.com/l.jpg"`,
		`data-original="true"`,    // not URL-shaped: never made promotable
		`data-orig-src="rel.jpg"`, // path-relative: #unlazy would not promote it either
		`<video data-src="https://example.com/v.mp4">`,
		`<audio data-lazyload="https://example.com/a.mp3">`,
		`<p data-src="/not-media.jpg">`, // only media elements carry lazy URLs
		`srcset="https://example.com/a-320.jpg 320w, https://example.com/articles/2026/b-640.jpg 640w,https://example.org/c.jpg 1280w"`,
		`data-srcset="  https://example.com/d.jpg 1x ,https://example.com/d@2x.jpg 2x  "`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %s in %q", want, got)
		}
	}
}

// A page's <noscript> payload is raw text to the parser (scripting on), so page
// mode resolves the markup inside it and writes it back; a payload with nothing
// to resolve keeps its exact text, and feed content's noscripts are untouched.
func TestAbsolutizeNodesPageNoscript(t *testing.T) {
	const in = `<noscript><img src="/img/x.jpg" alt="a"><a href="deal">d</a></noscript>` +
		`<noscript><IMG SRC='https://example.org/y.jpg'></noscript><noscript>plain &amp; text</noscript>`
	got, changed := absolutize(t, in, "https://example.com/articles/2026/deal", true)
	if !changed {
		t.Fatal("changed = false, want true")
	}
	want := `<noscript><img src="https://example.com/img/x.jpg" alt="a"/><a href="https://example.com/articles/2026/deal">d</a></noscript>` +
		`<noscript><IMG SRC='https://example.org/y.jpg'></noscript><noscript>plain &amp; text</noscript>`
	if got != want {
		t.Errorf("page:\n got %q\nwant %q", got, want)
	}

	got, changed = absolutize(t, in, "https://example.com/articles/2026/deal", false)
	if changed || got != in {
		t.Errorf("feed content: got %q, %v; want it untouched", got, changed)
	}
}

// Only the page's own <noscript> fallbacks are re-parsed. A <noscript> nested in
// a payload is raw text again, running to the payload's end, so descending into
// it would re-parse ever-shorter suffixes of the page: quadratic time and live
// memory on a page of repeated unclosed <noscript> tags. #unlazy unwraps one
// level only, so the nested payload stays exactly as published.
func TestAbsolutizeNodesPageNestedNoscript(t *testing.T) {
	const in = `<noscript><img src="/a.jpg"><noscript><img src="/b.jpg"><noscript><img src="/c.jpg">`
	got, changed := absolutize(t, in, "https://example.com/p/1", true)
	if !changed {
		t.Fatal("changed = false, want true")
	}
	want := `<noscript><img src="https://example.com/a.jpg"/>` +
		`<noscript><img src="/b.jpg"><noscript><img src="/c.jpg"></noscript></noscript>`
	if got != want {
		t.Errorf("nested:\n got %q\nwant %q", got, want)
	}

	// The bound, on #readability's own call: a dom.Parse'd page of 400 nested
	// fallbacks (~11 KB) costs two parses, about 130 allocations whatever the
	// depth. Descending re-parsed every level: some 15,000 here, growing with
	// the depth.
	base, _ := url.Parse("https://example.com/p/1")
	page := strings.Repeat(`<noscript><img src="/x.jpg">`, 400)
	allocs := testing.AllocsPerRun(3, func() {
		doc, err := dom.Parse(strings.NewReader(page))
		if err != nil {
			t.Fatal(err)
		}
		AbsolutizeNodes([]*html.Node{doc}, base, true)
	})
	if allocs > 1000 {
		t.Errorf("400 nested <noscript>: %.0f allocations per call, want at most 1000", allocs)
	}
}

// A srcset candidate's URL is its run of non-space characters, so the commas
// inside a data: URI belong to it; a trailing comma ends a descriptor-less
// candidate. Separators, spacing and descriptors survive exactly.
func TestAbsolutizeSrcset(t *testing.T) {
	base, _ := url.Parse("https://example.com/p/1")
	tests := []struct {
		in, want string
		changed  bool
	}{
		{"/a.jpg", "https://example.com/a.jpg", true},
		{"/a.jpg 1x, /b.jpg 2x", "https://example.com/a.jpg 1x, https://example.com/b.jpg 2x", true},
		{"/a.jpg, /b.jpg", "https://example.com/a.jpg, https://example.com/b.jpg", true},           // trailing comma ends a candidate
		{"/a.jpg 1x,/b.jpg 2x", "https://example.com/a.jpg 1x,https://example.com/b.jpg 2x", true}, // a descriptor ends at a comma
		{"/a.jpg,/b.jpg 2x", "https://example.com/a.jpg,/b.jpg 2x", true},                          // one non-space run is one URL
		{"data:image/gif;base64,R0lGOD 1x, /b.jpg 2x", "data:image/gif;base64,R0lGOD 1x, https://example.com/b.jpg 2x", true},
		{"https://example.org/a.jpg 1x", "https://example.org/a.jpg 1x", false},
		{" , ,", " , ,", false},
		{"", "", false},
	}
	for _, tt := range tests {
		got, changed := absolutizeSrcset(base, tt.in)
		if got != tt.want || changed != tt.changed {
			t.Errorf("absolutizeSrcset(%q) = %q, %v; want %q, %v", tt.in, got, changed, tt.want, tt.changed)
		}
	}
}

// Nothing relative to resolve reports no change, so callers can keep their
// content verbatim.
func TestAbsolutizeNodesNoOp(t *testing.T) {
	for _, page := range []bool{false, true} {
		_, changed := absolutize(t,
			`<p>text</p><img src="https://example.org/a.jpg" data-src="https://example.org/b.jpg" srcset="https://example.org/c.jpg 2x"><a href="#top">t</a>`,
			"https://example.com/p/1", page)
		if changed {
			t.Errorf("page=%v: changed = true for absolute-only content", page)
		}
	}
}
