package mod

import (
	"context"
	"fmt"
	"maps"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/html"

	"drr/internal/jsonx"
)

// upMarker mirrors the real upload-marker policy (the upload step inlined in
// main.Feed.fetch): RewriteAttrs hands fn the marker remainder (the "#" already
// stripped) only for "#"-prefixed values, and the policy maps it under prefix.
func upMarker(prefix string) func(string) (string, bool, error) {
	return func(marker string) (string, bool, error) {
		return prefix + marker, true, nil
	}
}

func TestRewriteAttrsRewritesImgVideoAnchor(t *testing.T) {
	in := `<p><img src="#/ab/photo.jpg"></p>` +
		`<video src="#/clip.mp4"></video>` +
		`<a href="#/doc.pdf">file</a>`
	out, err := RewriteAttrs(in, upMarker("assets/zz"))
	if err != nil {
		t.Fatalf("RewriteAttrs: %v", err)
	}
	for _, want := range []string{"assets/zz/ab/photo.jpg", "assets/zz/clip.mp4", "assets/zz/doc.pdf"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
	if strings.Contains(out, `"#/`) || strings.Contains(out, "=#/") {
		t.Errorf("upload marker survived:\n%s", out)
	}
}

// Non-marker attribute values (no "#" prefix) are passed through untouched and
// never reach fn — the marker convention lives in the walk, so fn only ever sees
// markers.
func TestRewriteAttrsLeavesNonMarkerValues(t *testing.T) {
	calls := 0
	in := `<img src="https://example.com/a.jpg"><img src="assets/aa/1.jpg"><img src="#/m.jpg"><a href="/page">x</a>`
	out, err := RewriteAttrs(in, func(string) (string, bool, error) {
		calls++
		return "", false, nil
	})
	if err != nil {
		t.Fatalf("RewriteAttrs: %v", err)
	}
	if calls != 1 {
		t.Fatalf("fn called %d times, want 1 (only the #-marker)", calls)
	}
	if !strings.Contains(out, "https://example.com/a.jpg") || !strings.Contains(out, "assets/aa/1.jpg") || !strings.Contains(out, `href="/page"`) {
		t.Errorf("non-marker values altered:\n%s", out)
	}
}

func TestRewriteAttrsKeepsValueOnResolveFalse(t *testing.T) {
	in := `<img src="#missing.jpg">`
	out, err := RewriteAttrs(in, func(string) (string, bool, error) { return "", false, nil })
	if err != nil {
		t.Fatalf("RewriteAttrs: %v", err)
	}
	if !strings.Contains(out, "#missing.jpg") {
		t.Errorf("unresolved marker should be left in place:\n%s", out)
	}
	// A pass that changed nothing returns the input itself, not a re-render
	// (which would self-close the <img>).
	if out != in {
		t.Errorf("no-op pass = %q, want the original %q verbatim", out, in)
	}
}

// RewriteAttrs strips the "#" and hands fn the marker remainder, so the caller's
// policy works with the bare path rather than the marker syntax.
func TestRewriteAttrsPassesStrippedMarker(t *testing.T) {
	var got string
	if _, err := RewriteAttrs(`<a href="#/sub/dir/file.pdf">x</a>`, func(marker string) (string, bool, error) {
		got = marker
		return "assets/k", true, nil
	}); err != nil {
		t.Fatalf("RewriteAttrs: %v", err)
	}
	if got != "/sub/dir/file.pdf" {
		t.Errorf("marker = %q, want %q", got, "/sub/dir/file.pdf")
	}
}

// A non-nil fn error aborts the walk and is surfaced verbatim, with empty
// content (no partial rewrite) — this is what lets the caller (Feed.fetch)
// hard-fail a feed when an asset upload fails.
func TestRewriteAttrsPropagatesFnError(t *testing.T) {
	wantErr := fmt.Errorf("upload boom")
	calls := 0
	out, err := RewriteAttrs(`<img src="#/a.jpg"><img src="#/b.jpg">`, func(string) (string, bool, error) {
		calls++
		return "", false, wantErr
	})
	// Identity, not errors.Is: "surfaced verbatim" is the contract under test,
	// and errors.Is would pass just as happily on a wrapped error.
	//nolint:errorlint // deliberate identity check
	if err != wantErr {
		t.Fatalf("err = %v, want %v", err, wantErr)
	}
	if out != "" {
		t.Errorf("content on fn error = %q, want empty", out)
	}
	if calls != 1 {
		t.Errorf("walk did not stop on first error: fn called %d times", calls)
	}
}

func TestCacheDirContextRoundTrips(t *testing.T) {
	ctx := WithCacheDir(context.Background(), "/tmp/run-cache")
	if got := cacheDirFromContext(ctx); got != "/tmp/run-cache" {
		t.Errorf("cacheDirFromContext = %q, want %q", got, "/tmp/run-cache")
	}
	if got := cacheDirFromContext(context.Background()); got != "" {
		t.Errorf("absent cache dir = %q, want empty string", got)
	}
}

// walkNode visits EVERY listed attribute (not just "#"-markers); the
// callback decides. Here it uppercases each img/video/audio src to prove the
// generic walk + selective rewrite behavior.
func TestWalkNodeRewritesSelected(t *testing.T) {
	nodes, err := ParseBodyFragment(`<img src="a"><video src="b"></video><audio src="c"></audio><a href="d">x</a>`)
	if err != nil {
		t.Fatalf("ParseBodyFragment: %v", err)
	}
	var b strings.Builder
	for _, n := range nodes {
		if _, err := walkNode(n, mediaAttrs, func(val string) (string, bool, error) {
			return strings.ToUpper(val), true, nil
		}); err != nil {
			t.Fatalf("walkNode: %v", err)
		}
		if err := html.Render(&b, n); err != nil {
			t.Fatalf("Render: %v", err)
		}
	}
	out := b.String()
	for _, want := range []string{`src="A"`, `src="B"`, `src="C"`} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in %s", want, out)
		}
	}
	// mediaAttrs does NOT include <a href>, so the link is untouched.
	if !strings.Contains(out, `href="d"`) {
		t.Errorf("anchor href should be untouched: %s", out)
	}
}

func TestWalkNodeNoMatchReportsUnchanged(t *testing.T) {
	nodes, err := ParseBodyFragment(`<p>no media here</p>`)
	if err != nil {
		t.Fatalf("ParseBodyFragment: %v", err)
	}
	for _, n := range nodes {
		changed, err := walkNode(n, mediaAttrs, func(_ string) (string, bool, error) {
			t.Fatal("fn must not be called when no listed attribute is present")
			return "", false, nil
		})
		if err != nil || changed {
			t.Errorf("got (%v, %v), want (false, nil)", changed, err)
		}
	}
}

// assetAttrs now covers <audio src>, so the upload step rewrites an audio marker.
func TestRewriteAttrsCoversAudio(t *testing.T) {
	out, err := RewriteAttrs(`<audio src="#/clip.mp3"></audio>`, upMarker("assets/zz"))
	if err != nil {
		t.Fatalf("RewriteAttrs: %v", err)
	}
	if !strings.Contains(out, "assets/zz/clip.mp3") {
		t.Errorf("audio marker not rewritten: %s", out)
	}
}

func TestHasAssetMarkers(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want bool
	}{
		{"img marker", `<img src="#/a.jpg">`, true},
		{"anchor marker", `<a href="#/doc.pdf">x</a>`, true},
		{"single-quoted marker", `<img src='#/a.jpg'>`, true},
		{"bare fragment anchor", `<a href="#section">x</a>`, true}, // shape matches; fn declines later
		{"plain hash text", `<p>cost is #1 today</p>`, false},
		{"no hash at all", `<p><img src="https://x/a.jpg"></p>`, false},
		{"empty", "", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := HasAssetMarkers(c.in); got != c.want {
				t.Errorf("HasAssetMarkers(%q) = %v, want %v", c.in, got, c.want)
			}
		})
	}
}

// D201: an external ingest's item owns every "#"-marker of its
// asset attributes, footnote anchors included (the upload step declines what
// names no file); a "#"-value outside them is no marker.
func TestAdoptMarkers(t *testing.T) {
	i := &RawItem{Content: `<p><img src="#/a.jpg"><video src="#/v.mp4" poster="#/p.jpg"></video>` +
		`<audio src="#/s.mp3"></audio><a href="#fn1">1</a><a href="https://example.com/#/no">x</a>` +
		`<img data-src="#/lazy.jpg"></p>`}
	i.AdoptMarkers()
	want := Markers{"/a.jpg": {}, "/v.mp4": {}, "/p.jpg": {}, "/s.mp3": {}, "fn1": {}}
	if !maps.Equal(i.Markers, want) {
		t.Errorf("Markers = %v, want %v", i.Markers, want)
	}

	plain := &RawItem{Content: `<p>cost #1, <a href="https://example.com/a">a</a></p>`}
	plain.AdoptMarkers()
	if plain.Markers != nil {
		t.Errorf("Markers of marker-less content = %v, want none", plain.Markers)
	}
}

// writingStep is an external step that replaces the item's content with out
// and leaves its own file, tts/a.mp3, in SRR_ASSET_DIR when it has one, as a
// narration step does.
func writingStep(t *testing.T, out string) string {
	t.Helper()
	f := filepath.Join(t.TempDir(), "out.html")
	if err := os.WriteFile(f, []byte(out), 0o644); err != nil {
		t.Fatal(err)
	}
	return `[ -z "$SRR_ASSET_DIR" ] || { mkdir -p "$SRR_ASSET_DIR/tts" && printf A > "$SRR_ASSET_DIR/tts/a.mp3"; }; ` +
		`jq -c --rawfile c ` + f + ` '.content = $c'`
}

// D201: an external step owns the markers its output carries and
// its input did not; one it passed through, moved from another attribute, or
// built from the input's text (raw or with its references decoded) stays the
// feed's. A marker an earlier producer wrote stays the item's.
func TestExternalStepAdoptsOnlyItsOwnMarkers(t *testing.T) {
	const own = `<audio src="#/tts/a.mp3"></audio>`
	cases := []struct {
		name, in, out string
	}{
		{"passed through", `<p><a href="#/x">x</a><img src="#/sub/y.jpg"></p>`,
			`<p><a href="#/x">x</a><img src="#/sub/y.jpg"></p>` + own},
		{"moved from another attribute", `<img data-src="#/w.jpg">`, `<img src="#/w.jpg">` + own},
		{"built from text", `<p>![photo](#/t.jpg)</p>`, `<p><img src="#/t.jpg"></p>` + own},
		{"decoded from a reference", `<img src="&#35;/z.jpg">`, `<img src="#/z.jpg">` + own},
		{"decoded from text", `<p>&#35;/u.jpg</p>`, `<p><img src="#/u.jpg"></p>` + own},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			i := &RawItem{GUID: 1, Content: c.in}
			if err := Process(WithCacheDir(context.Background(), t.TempDir()), writingStep(t, c.out), i); err != nil {
				t.Fatalf("Process: %v", err)
			}
			if want := (Markers{"/tts/a.mp3": {}}); !maps.Equal(i.Markers, want) {
				t.Errorf("Markers = %v, want %v", i.Markers, want)
			}
		})
	}

	// The step reads the whole item, not only its content: a marker built
	// from the link, the title or the raw entry is the feed's too.
	fields := []struct {
		name string
		item RawItem
		step string
	}{
		{"built from the link", RawItem{Link: "#/victim.jpg"},
			`jq -c '.content += "<p><a href=\"" + .link + "\">source</a></p>"'`},
		{"built from the title, decoded", RawItem{Title: "&#35;/t.jpg"},
			`jq -c '.content += "<p><img src=\"" + .title + "\"></p>"'`},
		{"built from raw", RawItem{Raw: RawFeedItem{"enclosure": {{Attr: map[string]string{"url": "#/victim.mp3"}}}}},
			`jq -c '.content += "<audio src=\"" + .raw.enclosure[0]["$"].url + "\"></audio>"'`},
	}
	for _, c := range fields {
		t.Run(c.name, func(t *testing.T) {
			i := c.item
			i.GUID, i.Content = 1, "<p>x</p>"
			step := strings.TrimSuffix(c.step, `'`) + ` | .content += "` + strings.ReplaceAll(own, `"`, `\"`) + `"'`
			if err := Process(WithCacheDir(context.Background(), t.TempDir()), step, &i); err != nil {
				t.Fatalf("Process: %v", err)
			}
			if !strings.Contains(i.Content, own) {
				t.Fatalf("the step did not run as meant: %s", i.Content)
			}
			if want := (Markers{"/tts/a.mp3": {}}); !maps.Equal(i.Markers, want) {
				t.Errorf("Markers = %v, want %v", i.Markers, want)
			}
		})
	}

	t.Run("an earlier producer's marker", func(t *testing.T) {
		i := &RawItem{GUID: 1, Content: `<img src="#/tg/1.jpg">`}
		i.AdoptMarkers()
		if err := Process(WithCacheDir(context.Background(), t.TempDir()), writingStep(t, `<img src="#/tg/1.jpg">`+own), i); err != nil {
			t.Fatalf("Process: %v", err)
		}
		if want := (Markers{"/tg/1.jpg": {}, "/tts/a.mp3": {}}); !maps.Equal(i.Markers, want) {
			t.Errorf("Markers = %v, want %v", i.Markers, want)
		}
	})

	// Markers are not on the wire: a step can neither read nor forge them.
	t.Run("forged on the wire", func(t *testing.T) {
		i := &RawItem{GUID: 1, Content: `<img src="#/x">`}
		forge := `jq -c '.content += "<audio src=\"#/tts/a.mp3\"></audio>" | .markers = {"/x": {}} | .Markers = {"/x": {}}'`
		if err := Process(WithCacheDir(context.Background(), t.TempDir()), forge, i); err != nil {
			t.Fatalf("Process: %v", err)
		}
		if want := (Markers{"/tts/a.mp3": {}}); !maps.Equal(i.Markers, want) {
			t.Errorf("Markers = %v, want %v", i.Markers, want)
		}
		b, err := jsonx.Marshal(i)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(strings.ToLower(string(b)), `"markers"`) {
			t.Errorf("markers on the wire: %s", b)
		}
	})

	// The limit the Markers comment names: a marker the step composes from
	// "#" and feed text (an anchor to a heading's id) is in no string of its
	// input, so it is the step's own.
	t.Run("composed from an id", func(t *testing.T) {
		i := &RawItem{GUID: 1, Content: `<h2 id="tg/chan/1.jpg">x</h2>`}
		toc := `jq -c '.content += "<a href=\"#" + (.content | capture("id=\"(?<id>[^\"]*)\"").id) + "\">x</a>"'`
		if err := Process(WithCacheDir(context.Background(), t.TempDir()), toc, i); err != nil {
			t.Fatalf("Process: %v", err)
		}
		if !strings.Contains(i.Content, `<a href="#tg/chan/1.jpg">`) {
			t.Fatalf("the step did not run as meant: %s", i.Content)
		}
		if want := (Markers{"tg/chan/1.jpg": {}}); !maps.Equal(i.Markers, want) {
			t.Errorf("Markers = %v, want %v", i.Markers, want)
		}
	})

	// Preview hands no asset dir: nothing will upload, so nothing is adopted.
	t.Run("no asset dir", func(t *testing.T) {
		i := &RawItem{GUID: 1, Content: "<p>x</p>"}
		if err := Process(context.Background(), writingStep(t, own), i); err != nil {
			t.Fatalf("Process: %v", err)
		}
		if i.Markers != nil {
			t.Errorf("Markers = %v, want none", i.Markers)
		}
	})

	// An input no parse may read (D110) cannot show what the step was
	// given, so none of its markers are adopted.
	t.Run("amplifying input", func(t *testing.T) {
		in := hostileBodies()["one b with 2,000 attributes, 64 KiB"]
		if in == "" {
			t.Fatal("the amplifying fixture is gone")
		}
		i := &RawItem{GUID: 1, Content: in}
		if err := Process(WithCacheDir(context.Background(), t.TempDir()), writingStep(t, own), i); err != nil {
			t.Fatalf("Process: %v", err)
		}
		if i.Markers != nil {
			t.Errorf("Markers = %v, want none", i.Markers)
		}
	})
}

// unwrapped is a step's item that carries many markers its input held: n
// distinct <img> markers that the input carried as the text of a
// <noscript>, as a step that unwraps one returns them. 65,536 of them are
// 1.1 MiB.
func unwrapped(n int) (in string, stdin []byte, out string) {
	var b strings.Builder
	for k := range n {
		fmt.Fprintf(&b, `<img src="#/%04x">`, k)
	}
	out = b.String()
	in = "<noscript>" + out + "</noscript>"
	buf, err := encodeStdin(&RawItem{GUID: 1, Content: in})
	if err != nil {
		panic(err)
	}
	return in, buf.Bytes(), out
}

// D201: telling a step's markers from its input's is linear in
// the two, so a step that unwraps a <noscript> of 65,536 images costs about
// what its parses cost; comparing each marker with each text took 11 s for
// this item. The ceiling is coarse so that a loaded machine does not trip
// it; markerScan's own bound is TestMarkerScanIsLinear's.
func TestAdoptStepMarkersManyMarkers(t *testing.T) {
	if raceEnabled {
		t.Skip("a timing ceiling under -race measures the detector")
	}
	in, stdin, out := unwrapped(1 << 16)
	i := &RawItem{GUID: 1, Content: out}
	start := time.Now()
	adoptStepMarkers(i, in, stdin)
	if d := time.Since(start); d > 2*time.Second {
		t.Errorf("adoptStepMarkers took %v over 65,536 markers, want well under 2s", d)
	}
	if i.Markers != nil {
		t.Errorf("adopted %d markers the input carried", len(i.Markers))
	}
}

func BenchmarkAdoptStepMarkers(b *testing.B) {
	in, stdin, out := unwrapped(1 << 16)
	for b.Loop() {
		adoptStepMarkers(&RawItem{GUID: 1, Content: out}, in, stdin)
	}
}

// D201: markerScan's work, its build included, is linear in its
// texts and markers whatever their shapes: markers nested in one another
// ("#", "##", ...), a text of nothing but "#", and a long marker never
// found, which keeps every scan going to its text's end and would make a
// walk from each "#" cost the text times the marker.
func TestMarkerScanIsLinear(t *testing.T) {
	var nested []string
	for k := 1; k <= 512; k++ {
		nested = append(nested, strings.Repeat("#", k))
	}
	in, _, _ := unwrapped(1 << 16)
	var images []string
	for k := range 1 << 16 {
		images = append(images, fmt.Sprintf("#/%04x", k))
	}
	cases := []struct {
		name    string
		markers []string
		texts   []string
		missing []string
	}{
		{"nested in a text of hashes", nested, []string{strings.Repeat("#", 1<<20)}, nil},
		{"a long marker never found", append(slices.Clone(nested), strings.Repeat("#", 4096)+"x"),
			[]string{strings.Repeat("#", 1<<20), strings.Repeat("#", 4096) + "y"}, []string{strings.Repeat("#", 4096) + "x"}},
		{"the unwrapped images", images, []string{in}, nil},
		{"one marker in plain text", []string{"#/tts/a.mp3"},
			[]string{strings.Repeat("plain words, no hash ", 1<<15)}, []string{"#/tts/a.mp3"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := newMarkerScan(c.markers)
			size := 0
			for _, m := range c.markers {
				size += len(m)
			}
			for _, text := range c.texts {
				s.scan(text)
				size += len(text)
			}
			var missing []string
			for m, v := range c.markers {
				if !s.found(m) {
					missing = append(missing, v)
				}
			}
			if !slices.Equal(missing, c.missing) {
				t.Errorf("missing %d markers %.60q, want %.60q", len(missing), missing, c.missing)
			}
			if s.steps > 4*size {
				t.Errorf("%d steps over %d bytes of markers and texts, want at most 4 a byte", s.steps, size)
			}
		})
	}
}

// D201: telling a step's markers from its input's allocates at
// most linearAlloc bytes a byte it is handed (the output, the input content
// and stdin), the discipline of a guarded parse (D110), over what the call
// spends on an item of a few bytes (two parses and a decode, about 70 KB),
// whatever the markers' lengths: a marker longer than maxMarkerLen names no
// cache file and is never adopted, so it costs no automaton, and one at the
// cap costs markerScan 14 bytes a byte. The step's own markers are the
// costliest shape, its input holding none of their bytes.
func TestAdoptStepMarkersAllocation(t *testing.T) {
	small, err := encodeStdin(&RawItem{GUID: 1, Content: `<p>x</p>`})
	if err != nil {
		t.Fatal(err)
	}
	base := allocated(func() { adoptStepMarkers(&RawItem{GUID: 1, Content: `<img src="#x">`}, `<p>x</p>`, small.Bytes()) })
	at := strings.Repeat("a", maxMarkerLen)
	over := strings.Repeat("a", 1<<20)
	var own256 strings.Builder
	for k := range 256 {
		fmt.Fprintf(&own256, `<img src="#%04x%s">`, k, at[4:])
	}
	in65k, _, out65k := unwrapped(1 << 16)
	cases := []struct {
		name, in, out string
		adopted       int
	}{
		{"one marker at the cap, its input's text", `<noscript><img src="#` + at + `"></noscript>`, `<img src="#` + at + `">`, 0},
		{"one marker at the cap, the step's own", `<p>x</p>`, `<img src="#` + at + `">`, 1},
		{"one marker of 1 MiB, its input's text", `<noscript><img src="#` + over + `"></noscript>`, `<img src="#` + over + `">`, 0},
		{"one marker of 1 MiB, the step's own", `<p>x</p>`, `<img src="#` + over + `">`, 0},
		{"256 markers at the cap, the step's own", `<p>x</p>`, own256.String(), 256},
		{"the unwrapped images", in65k, out65k, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			buf, err := encodeStdin(&RawItem{GUID: 1, Content: c.in})
			if err != nil {
				t.Fatal(err)
			}
			stdin := buf.Bytes()
			i := &RawItem{GUID: 1, Content: c.out}
			got := allocated(func() { adoptStepMarkers(i, c.in, stdin) })
			if len(i.Markers) != c.adopted {
				t.Errorf("adopted %d markers, want %d", len(i.Markers), c.adopted)
			}
			size := len(c.out) + len(c.in) + len(stdin)
			if bound := base + linearAlloc*uint64(size); !raceEnabled && got > bound {
				t.Errorf("allocated %d bytes from %d (%d over %d, %.1f a byte), want at most %d",
					got, size, got-min(got, base), base, float64(got-min(got, base))/float64(size), bound)
			}
		})
	}
}

// D201: markerScan finds exactly the markers strings.Contains
// finds, over seeded random markers and texts: an alphabet of "#", "/", a
// multibyte rune and the bytes 0x00 and 0xff, markers of 1 to 6 bytes
// (a bare "#" among them) that nest, overlap and end one another, and the
// fixed case of a marker found only through a dict link off the trie path
// ("#b" inside "#a#bd", on the way to "#a#bc"). A set of markers that do not
// all start with "#" (#enclosure's URLs, "https://" or "HTTP://") scans
// without the skip to their first byte, every fourth set here.
func TestMarkerScanMatchesContains(t *testing.T) {
	type tc struct{ markers, texts []string }
	cases := []tc{{[]string{"#a#bc", "#b"}, []string{"#a#bd"}}}
	r := rand.New(rand.NewPCG(11, 0)) //nolint:gosec // G404: a fixed seed, a reproducible sweep
	alphabet := []string{"#", "#", "/", "a", "b", "\u00e9", "\x00", "\xff"}
	piece := func(n int) string {
		var b strings.Builder
		for b.Len() < n {
			b.WriteString(alphabet[r.IntN(len(alphabet))])
		}
		return b.String()[:n]
	}
	for range 4000 {
		var c tc
		seen := map[string]bool{}
		anyLead := r.IntN(4) == 0
		for range 1 + r.IntN(8) {
			m := "#" + piece(r.IntN(6))
			if anyLead {
				m = piece(1 + r.IntN(6))
			}
			if !seen[m] {
				seen[m] = true
				c.markers = append(c.markers, m)
			}
		}
		for range 1 + r.IntN(3) {
			text := piece(r.IntN(24))
			if r.IntN(2) == 0 {
				k := r.IntN(len(text) + 1)
				text = text[:k] + c.markers[r.IntN(len(c.markers))] + text[k:]
			}
			c.texts = append(c.texts, text)
		}
		cases = append(cases, c)
	}
	for _, c := range cases {
		s := newMarkerScan(c.markers)
		for _, text := range c.texts {
			s.scan(text)
		}
		left := 0
		for m, v := range c.markers {
			want := slices.ContainsFunc(c.texts, func(text string) bool { return strings.Contains(text, v) })
			if !want {
				left++
			}
			if s.found(m) != want {
				t.Fatalf("markers %q, texts %q: found(%q) = %v, want %v", c.markers, c.texts, v, s.found(m), want)
			}
		}
		if s.left != left {
			t.Fatalf("markers %q, texts %q: left = %d, want %d", c.markers, c.texts, s.left, left)
		}
	}
}
