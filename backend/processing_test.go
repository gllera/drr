package main

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/html"

	"drr/ingest"
	"drr/mod"
)

func init() {
	mod.Register("test-mutate-guid", testStep(func(i *mod.RawItem) { i.GUID++ }))
	mod.Register("test-mutate-published", testStep(func(i *mod.RawItem) {
		t := time.Unix(1, 0)
		i.Published = &t
	}))
	// sentinel-later: sets a recognisable string so we can assert it was/wasn't run.
	mod.Register("test-sentinel-later", testStep(func(i *mod.RawItem) { i.Title = "RAN_SENTINEL" }))
	// panic: a built-in with a bug, panicking on the item with GUID 1 only.
	mod.Register("test-panic", testStep(func(i *mod.RawItem) {
		if i.GUID == 1 {
			panic("test-panic on guid 1")
		}
	}))
}

// testStep is a parameterless string-form test built-in running fn per item.
func testStep(fn func(*mod.RawItem)) func(mod.Params) (mod.Processor, error) {
	return func(mod.Params) (mod.Processor, error) {
		return func(_ context.Context, i *mod.RawItem) error {
			fn(i)
			return nil
		}, nil
	}
}

// compiled compiles pipe for a test, failing it on a compile error.
func compiled(t testing.TB, pipe []string) *mod.Pipeline {
	t.Helper()
	p, err := mod.Compile(pipe)
	if err != nil {
		t.Fatalf("mod.Compile(%q): %v", pipe, err)
	}
	return p
}

// processItem must reject any module that mutates GUID or Published —
// downstream dedup, ordering, and storage assume those two fields are
// stable for the lifetime of the item. The same rule applies whether
// the module is built-in or external.
func TestProcessItemRejectsImmutableFieldChange(t *testing.T) {
	now := time.Unix(1700000000, 0)
	tests := []struct {
		name   string
		module string
		want   string
	}{
		{"internal GUID", "#test-mutate-guid", "changed GUID"},
		{"internal Published", "#test-mutate-published", "changed Published"},
		{"external GUID", `jq -c '.guid = 99999'`, "changed GUID"},
		{"external Published", `jq -c '.published = "2000-01-01T00:00:00Z"'`, "changed Published"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			item := &mod.RawItem{GUID: 42, Title: "t", Content: "c", Link: "http://example.com", Published: &now}
			err := processItem(context.Background(), compiled(t, []string{tt.module}), item, "")
			wantErr(t, err, tt.want)
		})
	}
}

// A panicking built-in is contained to its step (D125): processItem returns
// the step's error, attributed like any other, instead of the panic unwinding
// through the feed's fetch.
func TestProcessItemContainsAStepPanic(t *testing.T) {
	captureLogs(t)
	item := &mod.RawItem{GUID: 1, Title: "t", Content: "<p>c</p>", Link: "http://example.com"}
	err := processItem(context.Background(), compiled(t, []string{"#sanitize", "#test-panic", "#test-sentinel-later"}), item, "")
	wantErr(t, err, `module "#test-panic" failed: panicked: test-panic on guid 1`)
	if item.Title == "RAN_SENTINEL" {
		t.Error("a step after the panic ran")
	}
}

// A pipeline step that hard-errors (here a shell mod exiting non-zero) must have
// its error wrapped by processItem as `module "<name>" failed`, attributing the
// offending step — distinct from the GUID/Published-immutability errors, which
// fire on a step that returns nil but mutates a frozen field.
func TestProcessItemWrapsModuleError(t *testing.T) {
	item := &mod.RawItem{GUID: 1, Title: "t", Content: "c", Link: "http://example.com"}
	err := processItem(context.Background(), compiled(t, []string{"exit 1"}), item, "")
	if err == nil {
		t.Fatal("expected an error from a failing module step, got nil")
	}
	if !strings.Contains(err.Error(), `module "exit 1" failed`) {
		t.Errorf("err = %v, want it to contain `module \"exit 1\" failed`", err)
	}
}

const hostileHTML = `<p>safe text</p><script>window.x=1</script><img src=x onerror="window.x=1">`

// Sanitization is NOT implicit: dangerous markup is only neutralized when the
// resolved pipe actually contains #sanitize. processItem normalizes/strips
// control chars but does not sanitize HTML on its own, so a pipe that omits
// #sanitize ships executable markup straight to the reader. This pins the
// trust boundary — the default root pipe ["#sanitize","#minify"] is the guard.
func TestProcessItemSanitizeIsExplicit(t *testing.T) {
	ctx := context.Background()

	// No #sanitize → hostile nodes survive verbatim.
	for _, pipe := range [][]string{nil, {"#minify"}} {
		item := &mod.RawItem{Content: hostileHTML, Link: "http://example.com"}
		if err := processItem(ctx, compiled(t, pipe), item, ""); err != nil {
			t.Fatalf("processItem(pipe=%v): %v", pipe, err)
		}
		if !strings.Contains(item.Content, "<script") || !strings.Contains(item.Content, "onerror") {
			t.Errorf("pipe %v unexpectedly neutralized hostile content: %q", pipe, item.Content)
		}
	}

	// With #sanitize → script element and event handler are gone, safe text stays.
	item := &mod.RawItem{Content: hostileHTML, Link: "http://example.com"}
	if err := processItem(ctx, compiled(t, []string{"#sanitize"}), item, ""); err != nil {
		t.Fatalf("processItem(#sanitize): %v", err)
	}
	if strings.Contains(item.Content, "<script") || strings.Contains(item.Content, "onerror") {
		t.Errorf("#sanitize left dangerous content: %q", item.Content)
	}
	if !strings.Contains(item.Content, "safe text") {
		t.Errorf("#sanitize dropped safe content: %q", item.Content)
	}
}

// TestProcessItemDropShortCircuit verifies that when a pipeline step sets
// i.Drop=true, processItem returns nil immediately, skips all subsequent steps,
// and does NOT run the post-loop Title/Link/Content normalization.
func TestProcessItemDropShortCircuit(t *testing.T) {
	now := time.Now()
	// HTML title with an entity; if normalization ran, it would be decoded.
	item := &mod.RawItem{
		GUID:      42,
		Title:     "&amp;",
		Content:   "  some content  ",
		Link:      "http://example.com",
		Published: &now,
	}
	// Pipeline: #filter drops on title match → sentinel step must NOT run.
	pipe := []string{"#filter drop_title=/amp/", "#test-sentinel-later"}
	err := processItem(context.Background(), compiled(t, pipe), item, "")
	if err != nil {
		t.Fatalf("processItem returned error on drop: %v", err)
	}
	if !item.Drop {
		t.Error("expected i.Drop=true after #filter drop step")
	}
	// The sentinel step must NOT have run.
	if item.Title == "RAN_SENTINEL" {
		t.Error("sentinel step ran after drop — short-circuit failed")
	}
	// Post-loop normalization must NOT have run: Title should be untouched raw value.
	if item.Title != "&amp;" {
		t.Errorf("Title was normalized (%q) on a dropped item — normalization ran when it shouldn't", item.Title)
	}
	// Content whitespace not collapsed.
	if item.Content != "  some content  " {
		t.Errorf("Content was normalized on a dropped item: %q", item.Content)
	}
}

// TestProcessItemDropByExternalMod checks that an external mod emitting
// {"drop":true} also triggers the short-circuit.
func TestProcessItemDropByExternalMod(t *testing.T) {
	now := time.Now()
	item := &mod.RawItem{
		GUID:      7,
		Title:     "title",
		Content:   "content",
		Link:      "http://example.com",
		Published: &now,
	}
	pipe := []string{`echo '{"drop":true}'`, "#test-sentinel-later"}
	err := processItem(context.Background(), compiled(t, pipe), item, "")
	if err != nil {
		t.Fatalf("processItem returned error on drop: %v", err)
	}
	if !item.Drop {
		t.Error("expected i.Drop=true after external drop signal")
	}
	if item.Title == "RAN_SENTINEL" {
		t.Error("sentinel step ran after external drop — short-circuit failed")
	}
}

// Every article gets its language detected BEFORE the pipeline runs (so pipe
// steps like #filter keep_lang can read i.Lang): the stamp fills Lang from a
// confident detection, runs on any pipe (including none), never clobbers a
// declared value, and stays empty on the fail-open path. Fixture texts mirror
// mod/helper_lang_test.go's probe-verified confidences (Spanish → spa 1.0,
// short text → below the 24-rune gate).
func TestProcessItemStampsLang(t *testing.T) {
	const spanish = "El rápido zorro marrón salta sobre el perro perezoso mientras el sol de la mañana se eleva lentamente sobre el tranquilo campo español."
	ctx := context.Background()

	// Confident detection, no pipe at all → stamped.
	item := &mod.RawItem{Content: spanish, Link: "http://example.com"}
	if err := processItem(ctx, compiled(t, nil), item, ""); err != nil {
		t.Fatalf("processItem: %v", err)
	}
	if item.Lang != "es" {
		t.Errorf("Lang = %q, want %q (always-on stamp with empty pipe)", item.Lang, "es")
	}

	// A declared value survives — the stamp never clobbers.
	item = &mod.RawItem{Content: spanish, Link: "http://example.com", Lang: "fr"}
	if err := processItem(ctx, compiled(t, []string{"#minify"}), item, ""); err != nil {
		t.Fatalf("processItem: %v", err)
	}
	if item.Lang != "fr" {
		t.Errorf("Lang = %q, want declared %q preserved", item.Lang, "fr")
	}

	// Below the detection gate → Lang stays empty (fail-open).
	item = &mod.RawItem{Title: "Hi", Content: "Too short", Link: "http://example.com"}
	if err := processItem(ctx, compiled(t, nil), item, ""); err != nil {
		t.Fatalf("processItem: %v", err)
	}
	if item.Lang != "" {
		t.Errorf("Lang = %q, want empty below the detection gate", item.Lang)
	}

	// The stamp precedes the pipeline, so even an item a later step drops
	// carries its detection — the order keep_lang depends on.
	item = &mod.RawItem{Title: "drop me", Content: spanish, Link: "http://example.com"}
	if err := processItem(ctx, compiled(t, []string{"#filter drop_title=/drop/"}), item, ""); err != nil {
		t.Fatalf("processItem: %v", err)
	}
	if !item.Drop {
		t.Fatal("expected i.Drop=true")
	}
	if item.Lang != "es" {
		t.Errorf("Lang = %q on a dropped item, want %q (stamp runs before the pipe)", item.Lang, "es")
	}
}

// The post-pipe detection retry fires whenever the text DetectLangNode judged is
// no longer the text we hold. The guard compares the inputs themselves, never
// their sizes: the detection gate is a rune count of extracted TEXT while bytes
// are mostly markup, so "grew" and "got longer" are different questions.
func TestProcessItemPostPipeDetection(t *testing.T) {
	const spanish = "El rápido zorro marrón salta sobre el perro perezoso mientras el sol de la mañana se eleva lentamente sobre el tranquilo campo español."
	ctx := context.Background()
	grow := fmt.Sprintf("jq -c '.content = %q'", spanish)

	// Too short to detect up front; a step replaces it past the gate → stamped.
	item := &mod.RawItem{Content: "corto", Link: "http://example.com"}
	if err := processItem(ctx, compiled(t, []string{grow}), item, ""); err != nil {
		t.Fatalf("processItem: %v", err)
	}
	if item.Lang != "es" {
		t.Errorf("Lang = %q, want %q — replaced content must be re-detected", item.Lang, "es")
	}

	// The regression: a byte-HEAVY, text-POOR teaser replaced by a byte-light,
	// text-rich body. This is exactly what #readability does to a feed whose
	// teaser is an inline data: image, and a `len(content) > len(pre)` guard
	// skipped it — silently disabling the retry for the case it exists for.
	teaser := `<a href="x"><img src="data:image/png;base64,` + strings.Repeat("A", 3000) + `"></a><p>Leer</p>`
	item = &mod.RawItem{Content: teaser, Link: "http://example.com"}
	if err := processItem(ctx, compiled(t, []string{grow}), item, ""); err != nil {
		t.Fatalf("processItem: %v", err)
	}
	if len(item.Content) >= len(teaser) {
		t.Fatalf("precondition: content should have SHRUNK in bytes (%d -> %d)", len(teaser), len(item.Content))
	}
	if item.Lang != "es" {
		t.Errorf("Lang = %q, want %q — a text-rich body that is byte-smaller must still re-detect", item.Lang, "es")
	}

	// Unchanged inputs skip the retry: DetectLangNode is pure, so the answer cannot
	// differ. Observable only as the same fail-open empty.
	item = &mod.RawItem{Content: "corto pero no detectable", Link: "http://example.com"}
	if err := processItem(ctx, compiled(t, nil), item, ""); err != nil {
		t.Fatalf("processItem: %v", err)
	}
	if item.Lang != "" {
		t.Errorf("Lang = %q, want empty", item.Lang)
	}
}

// TestProcessItemKeepLangUsesStampedLang is the integration pin for the
// restored #filter keep_lang: it consumes the i.Lang the pre-pipe stamp set —
// no detection of its own — dropping a confidently-foreign article, keeping an
// in-list one, and keeping anything the detector was unsure about (fail-open).
func TestProcessItemKeepLangUsesStampedLang(t *testing.T) {
	const spanish = "El rápido zorro marrón salta sobre el perro perezoso mientras el sol de la mañana se eleva lentamente sobre el tranquilo campo español."
	ctx := context.Background()

	// Auto-detected es ∉ {en} → dropped.
	item := &mod.RawItem{Content: spanish, Link: "http://example.com"}
	if err := processItem(ctx, compiled(t, []string{"#filter keep_lang=en"}), item, ""); err != nil {
		t.Fatalf("processItem: %v", err)
	}
	if !item.Drop {
		t.Error("expected Drop=true: stamped es is outside keep_lang=en")
	}

	// Auto-detected es ∈ {en,es} → kept, stamp intact.
	item = &mod.RawItem{Content: spanish, Link: "http://example.com"}
	if err := processItem(ctx, compiled(t, []string{"#filter keep_lang=en,es"}), item, ""); err != nil {
		t.Fatalf("processItem: %v", err)
	}
	if item.Drop || item.Lang != "es" {
		t.Errorf("Drop=%v Lang=%q, want kept with Lang=\"es\"", item.Drop, item.Lang)
	}

	// Below the detection gate → Lang empty → fail-open keep.
	item = &mod.RawItem{Title: "Hi", Content: "Too short", Link: "http://example.com"}
	if err := processItem(ctx, compiled(t, []string{"#filter keep_lang=en"}), item, ""); err != nil {
		t.Fatalf("processItem: %v", err)
	}
	if item.Drop {
		t.Error("expected Drop=false: empty Lang fails open")
	}

	// A declared value drives the decision — Spanish text declared fr is
	// dropped by keep_lang=es (the declaration is authoritative, not the text).
	item = &mod.RawItem{Content: spanish, Link: "http://example.com", Lang: "fr"}
	if err := processItem(ctx, compiled(t, []string{"#filter keep_lang=es"}), item, ""); err != nil {
		t.Fatalf("processItem: %v", err)
	}
	if !item.Drop || item.Lang != "fr" {
		t.Errorf("Drop=%v Lang=%q, want dropped with declared \"fr\" intact", item.Drop, item.Lang)
	}
}

// The feed's own declared language (RSS <language> / Atom xml:lang) is the
// LAST resort of the stamp: declared-per-item > confident detection >
// feed-declared. It exists for the short microblog-style items the detection
// gate deliberately abstains on — which are exactly the items a keep_lang pipe
// would otherwise never be able to judge.
func TestProcessItemFeedLangFallback(t *testing.T) {
	const spanish = "El rápido zorro marrón salta sobre el perro perezoso mientras el sol de la mañana se eleva lentamente sobre el tranquilo campo español."
	ctx := context.Background()

	// (a) Below the detection gate, so detection abstains → the feed's tag fills
	// it, folded to the bare subtag drr stores.
	item := &mod.RawItem{Title: "Hi", Content: "Too short", Link: "http://example.com"}
	if err := processItem(ctx, compiled(t, nil), item, "en-US"); err != nil {
		t.Fatalf("processItem: %v", err)
	}
	if item.Lang != "en" {
		t.Errorf("Lang = %q, want %q from the feed declaration", item.Lang, "en")
	}

	// (b) A confident detection outranks the feed's declaration: the feed says
	// what it usually publishes, the article says what it IS.
	item = &mod.RawItem{Content: spanish, Link: "http://example.com"}
	if err := processItem(ctx, compiled(t, nil), item, "en"); err != nil {
		t.Fatalf("processItem: %v", err)
	}
	if item.Lang != "es" {
		t.Errorf("Lang = %q, want detected %q to beat the feed's \"en\"", item.Lang, "es")
	}

	// (c) A per-item declared value outranks both.
	item = &mod.RawItem{Content: spanish, Link: "http://example.com", Lang: "fr"}
	if err := processItem(ctx, compiled(t, nil), item, "en"); err != nil {
		t.Fatalf("processItem: %v", err)
	}
	if item.Lang != "fr" {
		t.Errorf("Lang = %q, want declared %q to beat detection and the feed", item.Lang, "fr")
	}

	// (d) A junk declaration stamps NOTHING — the no-wrong-confident-stamp
	// property. An unstamped article fails open everywhere downstream; a
	// wrongly stamped one rides into an immutable article body.
	item = &mod.RawItem{Title: "Hi", Content: "Too short", Link: "http://example.com"}
	if err := processItem(ctx, compiled(t, nil), item, "zz"); err != nil {
		t.Fatalf("processItem: %v", err)
	}
	if item.Lang != "" {
		t.Errorf("Lang = %q, want empty for an invalid feed language", item.Lang)
	}
}

// (e) The finding's motivating case: a short item only the feed-level fallback
// can stamp must survive a keep_lang naming that language. Before the fallback
// it reached #filter with an empty Lang — kept by fail-open, but equally kept
// had the feed been in any other language, so the filter did nothing at all on
// the microblog feeds it was configured for.
func TestProcessItemKeepLangUsesFeedLang(t *testing.T) {
	ctx := context.Background()

	item := &mod.RawItem{Title: "Hi", Content: "Too short", Link: "http://example.com"}
	if err := processItem(ctx, compiled(t, []string{"#filter keep_lang=en"}), item, "en-US"); err != nil {
		t.Fatalf("processItem: %v", err)
	}
	if item.Drop || item.Lang != "en" {
		t.Errorf("Drop=%v Lang=%q, want kept with the feed's \"en\"", item.Drop, item.Lang)
	}

	// The other side of the same coin: the fallback now makes such an item
	// judgeable, so a feed declaring a language outside the allowlist drops it.
	item = &mod.RawItem{Title: "Hi", Content: "Too short", Link: "http://example.com"}
	if err := processItem(ctx, compiled(t, []string{"#filter keep_lang=en"}), item, "de"); err != nil {
		t.Fatalf("processItem: %v", err)
	}
	if !item.Drop {
		t.Error("expected Drop=true: the feed declares de, outside keep_lang=en")
	}
}

// (f) The post-pipe retry must still fire on an item carrying only the feed's
// declaration — detection outranks it, so a step that grew a teaser into a full
// body gets to replace it. The interaction is the subtle half of the fallback:
// stamping pre-pipe would otherwise permanently disable the retry, whose gate
// used to be "Lang is empty".
func TestProcessItemPostPipeDetectionOverridesFeedLang(t *testing.T) {
	const spanish = "El rápido zorro marrón salta sobre el perro perezoso mientras el sol de la mañana se eleva lentamente sobre el tranquilo campo español."
	ctx := context.Background()
	grow := fmt.Sprintf("jq -c '.content = %q'", spanish)

	// Too short to detect up front → stamped "en" by the feed; the step grows it
	// past the gate → the detected "es" wins.
	item := &mod.RawItem{Content: "corto", Link: "http://example.com"}
	if err := processItem(ctx, compiled(t, []string{grow}), item, "en"); err != nil {
		t.Fatalf("processItem: %v", err)
	}
	if item.Lang != "es" {
		t.Errorf("Lang = %q, want %q — a grown body must re-detect over the feed fallback", item.Lang, "es")
	}

	// A value a pipeline step chose is NOT ours to replace: the retry leaves it
	// alone even though the content grew and detection would disagree.
	setLang := fmt.Sprintf("jq -c '.lang = \"de\" | .content = %q'", spanish)
	item = &mod.RawItem{Content: "corto", Link: "http://example.com"}
	if err := processItem(ctx, compiled(t, []string{setLang}), item, "en"); err != nil {
		t.Fatalf("processItem: %v", err)
	}
	if item.Lang != "de" {
		t.Errorf("Lang = %q, want the step's %q preserved", item.Lang, "de")
	}

	// And the fallback survives a retry that abstains: the re-detection returns
	// "" on a still-short body, which must not clear a good declaration.
	item = &mod.RawItem{Content: "corto", Link: "http://example.com"}
	if err := processItem(ctx, compiled(t, []string{`jq -c '.content = "aun corto"'`}), item, "en"); err != nil {
		t.Fatalf("processItem: %v", err)
	}
	if item.Lang != "en" {
		t.Errorf("Lang = %q, want the feed's %q kept when the retry abstains", item.Lang, "en")
	}
}

// A content-mutating mod placed AFTER #sanitize can reintroduce dangerous
// markup, because processItem does not re-sanitize at the end. This documents
// and guards the ordering invariant: #sanitize must be the LAST content-
// mutating mod in any pipe. If a future change adds a final sanitize pass,
// this test will fail and should be updated to assert the markup is stripped.
func TestProcessItemSanitizeOrderingHazard(t *testing.T) {
	item := &mod.RawItem{Content: "<p>safe</p>", Link: "http://example.com"}
	pipe := []string{"#sanitize", `jq -c '.content="<script>evil</script>"'`}
	if err := processItem(context.Background(), compiled(t, pipe), item, ""); err != nil {
		t.Fatalf("processItem: %v", err)
	}
	if !strings.Contains(item.Content, "<script>evil</script>") {
		t.Fatalf("post-#sanitize shell mod output should survive unsanitized (ordering hazard), got %q", item.Content)
	}
}

// parseFeedTitle is a test helper that drives a raw RSS title string through
// the real ParseFeed->processItem path and returns the stored title.
// The rssTitle argument is embedded verbatim between <title>...</title> tags,
// so numeric character references like &#x9b; are decoded by the XML parser
// before processItem ever sees the value — exactly the path a real feed takes.
func parseFeedTitle(t *testing.T, rssTitle string) string {
	t.Helper()
	feed := []byte(`<?xml version="1.0" encoding="UTF-8"?><rss version="2.0"><channel>` +
		`<item><title>` + rssTitle + `</title><link>http://example.com</link></item>` +
		`</channel></rss>`)
	var got string
	_, _, _, err := ingest.ParseFeed(feed, func(i *mod.RawItem) error {
		if err := processItem(context.Background(), compiled(t, nil), i, ""); err != nil {
			return err
		}
		got = i.Title
		return nil
	})
	if err != nil {
		t.Fatalf("ParseFeed: %v", err)
	}
	return got
}

// C1 controls (U+0080-U+009F) injected via numeric character references
// (e.g. &#x9b;) survive XML entity decoding and html.UnescapeString but must
// be stripped from Title just as they are from Link and Content. Verified
// codepoints: U+0080 (first), U+009B (CSI, mid-range), U+009F (last).
// Normal titles with spaces and unicode letters must be preserved verbatim.
func TestProcessItemTitleStripsC1Controls(t *testing.T) {
	// C1 controls injected via numeric refs in RSS XML. After XML parsing and
	// html.UnescapeString they are real C1 runes — processItem must strip them.
	c1cases := []struct {
		name     string
		rssTitle string // embedded verbatim in RSS XML; numeric refs are XML-decoded
		want     string
	}{
		{"U+0080 (first C1)", "Hello&#x80;World", "HelloWorld"},
		{"U+009B (CSI)", "Hello&#x9b;World", "HelloWorld"},
		{"U+009F (last C1)", "Hello&#x9f;World", "HelloWorld"},
		{"C1 at start", "&#x9b;Title", "Title"},
		{"C1 at end", "Title&#x9b;", "Title"},
		{"only C1", "&#x80;&#x9b;&#x9f;", ""},
		{"C1 between spaces", "A &#x9b; B C", "A B C"},
	}
	for _, tc := range c1cases {
		t.Run(tc.name, func(t *testing.T) {
			got := parseFeedTitle(t, tc.rssTitle)
			for _, r := range got {
				if r >= 0x80 && r <= 0x9f {
					t.Errorf("C1 control U+%04X survived in title %q", r, got)
				}
			}
			if got != tc.want {
				t.Errorf("title = %q, want %q", got, tc.want)
			}
		})
	}

	// Normal titles: spaces, unicode letters, and punctuation must survive intact.
	normalCases := []struct {
		name     string
		rssTitle string
		want     string
	}{
		{"plain ASCII", "Hello World", "Hello World"},
		{"unicode letters", "Héllo Wörld", "Héllo Wörld"},
		{"leading/trailing spaces collapsed", "  Hello  World  ", "Hello World"},
		{"high BMP codepoints", "日本語タイトル", "日本語タイトル"},
	}
	for _, tc := range normalCases {
		t.Run(tc.name, func(t *testing.T) {
			got := parseFeedTitle(t, tc.rssTitle)
			if got != tc.want {
				t.Errorf("title = %q, want %q", got, tc.want)
			}
		})
	}
}

// The reader resolves a relative reference against its own origin, so plain
// #feed content carrying site-relative URLs must be absolutized against the
// item's own link before it is stored. Ingest "#"-markers,
// in-page fragment anchors, self-hosted assets/ keys, and anything already
// absolute must survive untouched, and so must the lazy-load attributes and
// srcset: the pass over feed content resolves the asset attributes only.
func TestProcessItemAbsolutizesRelativeURLs(t *testing.T) {
	i := &mod.RawItem{
		Link: "https://ex.com/post/1",
		Content: `<img src="/i.jpg"><img src="i.jpg"><a href="//cdn.ex.com/f">f</a>` +
			`<a href="#fn1">fn</a><img src="#/photo.jpg"><img src="assets/ab/cdef.webp">` +
			`<video src="https://other.org/v.mp4" poster="../p.jpg"></video>` +
			`<img data-src="/lazy.jpg" srcset="/s.jpg 1x">`,
	}
	if err := processItem(context.Background(), compiled(t, nil), i, ""); err != nil {
		t.Fatalf("processItem: %v", err)
	}
	for _, want := range []string{
		`src="https://ex.com/i.jpg"`,      // rooted
		`src="https://ex.com/post/i.jpg"`, // path-relative
		`href="https://cdn.ex.com/f"`,     // protocol-relative
		`poster="https://ex.com/p.jpg"`,   // dot-segment relative
		`href="#fn1"`,                     // in-page anchor
		`src="#/photo.jpg"`,               // ingest upload marker
		`src="assets/ab/cdef.webp"`,       // self-hosted key (data-dir relative)
		`src="https://other.org/v.mp4"`,   // already absolute
		`data-src="/lazy.jpg"`,            // lazy attributes: #readability's page only
		`srcset="/s.jpg 1x"`,              // srcset: likewise
	} {
		if !strings.Contains(i.Content, want) {
			t.Errorf("missing %s in %q", want, i.Content)
		}
	}
}

// processItem's post-loop normalization reads and rewrites the content STRING,
// so the content session has to be FLUSHED before it runs — which is what the
// explicit sess.Close() at the end of the pipeline does. Next to the deferred
// Close guarding the function exit that call reads as redundant, and it is not:
// with only the defer, a session still dirty when the loop ends renders its DOM
// back into i.Content when processItem RETURNS, i.e. AFTER the strip — putting
// exactly the control characters normalization removed back into an immutable,
// cached-forever article body, with no repair downstream.
//
// Both shapes that leave the session dirty at that boundary are covered: the
// always-on absolutizer (so a feed with no pipe at all reaches it) and a
// pipeline whose last content-mutating step is a DOM step. #unlazy stands in
// for the production shape ["#default", "#selfhost"], which needs the network.
func TestProcessItemNormalizesFlushedContent(t *testing.T) {
	// U+0001 (C0) and U+009B (C1) both ride HTML text through a parse/render
	// round-trip untouched, so the strip is the only thing that can remove them
	// — which is what makes their survival a clean witness for "the flush
	// happened after the strip".
	const controls = "a\u0001b\u009bc"

	tests := []struct {
		name string
		pipe []string
		body string   // markup for this case's dirtying step to act on
		want []string // substrings the flushed, normalized content must hold
	}{
		{
			// No pipeline at all: absolutizeContent rewrites the site-relative
			// src and marks the session dirty entirely on its own.
			name: "always-on absolutizer",
			body: `<img src="/i.jpg">`,
			want: []string{`src="https://ex.com/i.jpg"`},
		},
		{
			// The last content-mutating step is a DOM step, so its changes are
			// still unrendered when the loop ends.
			name: "pipeline ending in a DOM step",
			pipe: []string{"#unlazy"},
			body: `<img src="/i.jpg"><img data-src="/lazy.jpg">`,
			want: []string{`src="https://ex.com/i.jpg"`, `src="/lazy.jpg"`},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			i := &mod.RawItem{
				Link:    "https://ex.com/post/1",
				Content: "<p>" + controls + "</p>" + tt.body,
			}
			if err := processItem(context.Background(), compiled(t, tt.pipe), i, ""); err != nil {
				t.Fatalf("processItem: %v", err)
			}
			for _, r := range []rune{0x01, 0x9b} {
				if strings.ContainsRune(i.Content, r) {
					t.Errorf("U+%04X survived in %q — the session flushed AFTER the control-character strip, so the DOM re-render undid it", r, i.Content)
				}
			}
			// The other half of the same pin: the DOM's changes must actually
			// have reached the string. A normalization that observed a stale,
			// never-flushed content string would pass the strip check above.
			for _, w := range tt.want {
				if !strings.Contains(i.Content, w) {
					t.Errorf("missing %s in %q — the DOM never reached the content string", w, i.Content)
				}
			}
		})
	}
}

// A link that cannot serve as a base leaves content byte-identical, as does
// content with nothing relative to resolve (no re-render).
func TestProcessItemAbsolutizeNoOp(t *testing.T) {
	const content = `<p ><img src='/i.jpg'>text &amp; more</p >`
	for _, link := range []string{"", "not a url", "mailto:x@ex.com", "/relative/only"} {
		i := &mod.RawItem{Link: link, Content: content}
		if err := processItem(context.Background(), compiled(t, nil), i, ""); err != nil {
			t.Fatalf("processItem: %v", err)
		}
		if i.Content != content {
			t.Errorf("link %q: content changed to %q, want verbatim", link, i.Content)
		}
	}
	i := &mod.RawItem{Link: "https://ex.com/p/1", Content: `<p ><img src='https://x.org/a.jpg'></p >`}
	if err := processItem(context.Background(), compiled(t, nil), i, ""); err != nil {
		t.Fatalf("processItem: %v", err)
	}
	if i.Content != `<p ><img src='https://x.org/a.jpg'></p >` {
		t.Errorf("absolute-only content re-rendered: %q", i.Content)
	}
}

// TestProcessItemDefusesAmplifyingContent: content whose parse could amplify
// (D110; 500 distinct <b id> elements over <p> blocks, a 1.2 GB tree from
// 64 KiB) is defused before the first step, with a WARN naming the item, so
// the always-on passes and the DOM steps run on a copy they can parse instead
// of passing the item through untouched.
func TestProcessItemDefusesAmplifyingContent(t *testing.T) {
	logs := captureLogs(t)
	var b strings.Builder
	b.WriteString("<p>")
	for i := range 500 {
		fmt.Fprintf(&b, `<b id="%d">`, i)
	}
	for b.Len() < 64<<10 {
		b.WriteString(`<p>x <img src="/i.jpg">`)
	}
	i := &mod.RawItem{GUID: 1, Title: "t", Content: b.String(), Link: "https://example.com/post/1"}
	if err := processItem(context.Background(), compiled(t, []string{"#untrack"}), i, ""); err != nil {
		t.Fatalf("processItem: %v", err)
	}
	if mod.Amplifies(i.Content) || strings.Contains(i.Content, "<b") {
		t.Errorf("content not defused: %.200q", i.Content)
	}
	if !strings.Contains(i.Content, `<p>x <img src="https://example.com/i.jpg"/>`) {
		t.Errorf("the absolutizer did not reach the defused copy: %.200q", i.Content)
	}
	if out := logs.String(); !strings.Contains(out, "level=WARN") || !strings.Contains(out, "could amplify") ||
		!strings.Contains(out, "https://example.com/post/1") {
		t.Errorf("no WARN naming the item: %q", out)
	}
}

// storedTokens is stored content as a parser reads it: its tags with their
// attributes, and its text, in order.
func storedTokens(t *testing.T, content string) []html.Token {
	t.Helper()
	var out []html.Token
	z := html.NewTokenizer(strings.NewReader(content))
	for z.Next() != html.ErrorToken {
		out = append(out, z.Token())
	}
	return out
}

// #minify writes a value without quotes when it can, and processItem strips
// control characters from the finished string. A value of nothing else would
// leave `nowrap=` with no value, which then takes the next attribute, quotes
// and all, and turns that one's text into markup. So none reaches #minify, on
// any attribute #sanitize keeps (D262): the attribute after it, an
// id here, always comes out its own.
func TestProcessItemStoresNoValuelessAttribute(t *testing.T) {
	// The policy's own elements and attributes, id aside.
	tags := strings.Fields("a abbr acronym area article aside audio b bdi bdo blockquote br caption cite code col colgroup dd " +
		"del details dfn div dl dt em figcaption figure h1 h2 h3 h4 h5 h6 hgroup hr i img ins li map mark meter ol p pre progress q rp rt ruby " +
		"s samp section small span strike strong sub summary sup table tbody td tfoot th thead time tr tt u ul var video wbr")
	attrs := strings.Fields("abbr align alt autoplay cite colspan controls coords data-drr data-tts data-tts-t datetime dir headers " +
		"height high href lang loop low max min muted name nowrap open optimum playsinline poster preload rel reversed rowspan scope " +
		"shape span src start summary title type usemap valign value width")
	for _, val := range []string{"\x01", "\x7f", "\u0080", "\u009f", "\v", "\f", "\x01\f", " \x01", "\x01\n", "\u00a0\x01"} {
		for _, attr := range attrs {
			var in strings.Builder
			for _, tag := range tags {
				fmt.Fprintf(&in, `<%s %s="%s" id="own">w`, tag, attr, val)
			}
			i := &mod.RawItem{Content: in.String()} // no link: the content is not re-rendered before the pipe
			if err := processItem(context.Background(), compiled(t, defaultRootPipe()), i, ""); err != nil {
				t.Fatalf("processItem: %v", err)
			}
			kept := 0
			for _, tok := range storedTokens(t, i.Content) {
				if tok.Type != html.StartTagToken {
					continue
				}
				kept++
				if !slices.Contains(tok.Attr, html.Attribute{Key: "id", Val: "own"}) {
					t.Errorf("%s=%q on <%s> took the next attribute: %s", attr, val, tok.Data, tok)
				}
			}
			if kept < len(tags) {
				t.Fatalf("%d of %d tags kept: %s", kept, len(tags), i.Content)
			}
		}
	}

	i := &mod.RawItem{Content: `<table><tr><td nowrap="&#1;" lang="x><script>alert(1)</script>">c</td><td nowrap>d</td></tr></table>`}
	if err := processItem(context.Background(), compiled(t, defaultRootPipe()), i, ""); err != nil {
		t.Fatalf("processItem: %v", err)
	}
	if want := `<table><tr><td lang="x><script>alert(1)</script>">c<td nowrap>d</table>`; i.Content != want {
		t.Errorf("stored %s, want %s", i.Content, want)
	}
}
