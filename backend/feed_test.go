package main

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"drr/engine"
	"drr/ingest"
	"drr/mod"
)

// The "test-stub" ingest strategy returns a fixed result for every URL —
// used to confirm Feed.fetchURL dispatches through the ingest registry
// rather than hard-coding the RSS path.
func init() {
	// Registered once at init; safe because tests use distinct names.
	pub := time.Unix(1700000000, 0)
	items := []*mod.RawItem{
		{GUID: 1, Title: "stub-1", Link: "https://stub/1", Published: &pub},
		{GUID: 2, Title: "stub-2", Link: "https://stub/2", Published: &pub},
	}
	ingest.Register("test-stub", func(_ context.Context, _ *http.Client, _ []byte, _ ingest.Request) (ingest.Result, error) {
		// Fresh copies per call, like a real fetcher parsing a fresh response:
		// processItem MUTATES items (Title/Lang normalization, and #filter sets
		// Drop), so handing out the shared pointers leaks one test's pipeline
		// result into every later test dispatching this stub — a filter test
		// left stub-1/stub-2 permanently dropped, which -shuffle exposed.
		// Published stays shared: it is immutable by pipeline contract.
		out := make([]*mod.RawItem, len(items))
		for n, it := range items {
			cp := *it
			out[n] = &cp
		}
		return ingest.Result{Items: out}, nil
	})
}

// testWindows is the dedup memory the fetchURL tests in this file carry
// across one feed's fetches: the feed's window (D92), as its seen rows keep it
// from one cycle to the next. Their pool holds the window and nothing else, as
// before D92 they ran with no pool and the feed's bg slice, so the window is
// all they remember. Keyed by the feed object: their feeds all carry id 0.
var testWindows sync.Map // *Feed → []uint32

// windowPool is the pool a feed's next fetch reads: its window's rows, filled
// as DB.seenSnapshot fills the cycle's pool.
func windowPool(ch *Feed) *seenPool {
	p := newSeenPool()
	for _, h := range storedWindow(ch) {
		p.load(ch.id, h, 0, true)
	}
	return p
}

// keepWindow applies a fetch's record to the feed's window as the feed's write
// session applies it to the seen rows (SetSeenWindow): a fetch that produced a
// window replaces it, one that produced none (304, empty, stale) keeps it. The
// stamps are not kept: the pool these tests read holds the window alone.
func keepWindow(t *testing.T, ch *Feed) {
	t.Helper()
	if len(ch.seenWindow) > 0 {
		seedWindow(t, ch, slices.Clone(ch.seenWindow)...)
	}
}

// seedWindow sets the feed's window, as a past session would have.
func seedWindow(t *testing.T, ch *Feed, hashes ...uint32) {
	testWindows.Store(ch, hashes)
	t.Cleanup(func() { testWindows.Delete(ch) })
}

// storedWindow is the feed's window as its last session left it.
func storedWindow(ch *Feed) []uint32 {
	w, _ := testWindows.Load(ch)
	hashes, _ := w.([]uint32)
	return hashes
}

// fetchOnce points ch at the test server and runs one fetchURL cycle against
// the feed's window (windowPool), keeping the window its record carries
// (keepWindow). ETag / LastModified are cleared each call so a re-fetch from
// the same server is not answered with a 304 — the dedup tests rely on every
// fetch seeing the body.
func fetchOnce(t *testing.T, ch *Feed, srv *httptest.Server, pipe ...string) []*Item {
	t.Helper()
	buf := make([]byte, 1<<20)
	ch.URL = srv.URL
	ch.ETag, ch.LastModified = "", ""
	// Far enough in the future that test-fixture pubDates of 2024 always pass
	// the future-clamp without affecting the dedup expectations the tests check.
	const fetchedAt int64 = 4_102_444_800 // 2100-01-01
	run := &fetchRun{client: srv.Client(), fetchedAt: fetchedAt, seen: windowPool(ch)}
	items, err := ch.fetchURL(context.Background(), run, buf, compiled(t, pipe), ingest.Select("", ""))
	if err != nil {
		t.Fatalf("fetch: %v", err)
	}
	keepWindow(t, ch)
	return items
}

// dispatchStub runs one fetchURL cycle against the engine's registry (no HTTP
// server) with an explicit ingest name — the URL is irrelevant since test-stub
// ignores it — and the feed's window, as fetchOnce does.
func dispatchStub(t *testing.T, ch *Feed, ingestName string) []*Item {
	t.Helper()
	buf := make([]byte, 1<<20)
	const fetchedAt int64 = 4_102_444_800
	run := &fetchRun{fetchedAt: fetchedAt, seen: windowPool(ch)}
	items, err := ch.fetchURL(context.Background(), run, buf, nil, ingestName)
	if err != nil {
		t.Fatalf("fetch: %v", err)
	}
	keepWindow(t, ch)
	return items
}

// assertWindowKept checks that a fetch produced no window, so the feed's
// session keeps the one it had (D92: SetSeenWindow is never called with an
// empty window), and that the feed's window is still want.
func assertWindowKept(t *testing.T, ch *Feed, want []uint32) {
	t.Helper()
	if len(ch.seenWindow) != 0 {
		t.Errorf("seenWindow = %v, want empty: the fetch must leave the window as it is", ch.seenWindow)
	}
	p := windowPool(ch)
	for _, h := range want {
		if !p.inWindow(ch.id, h) {
			t.Errorf("window lost %d; it is %v, want preserved %v", h, storedWindow(ch), want)
		}
	}
}

// TestFeedFetchCancelledByShutdownDoesNotRecordError guards that a fetch failing
// because the run context was cancelled (SIGTERM mid-cycle) is NOT recorded as a
// feed fault: it is cut (D102), which records nothing and runs no session,
// whereas recording FetchError/FailStreak would flip healthy feeds to "err" on a
// graceful stop. Only a genuine fetch error (ctx live) counts.
func TestFeedFetchCancelledByShutdownDoesNotRecordError(t *testing.T) {
	ingest.Register("test-fetcherr", func(_ context.Context, _ *http.Client, _ []byte, _ ingest.Request) (ingest.Result, error) {
		return ingest.Result{}, fmt.Errorf("boom")
	})
	ch := &Feed{Title: "T", URL: "irrelevant://value"}
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // simulate run shutdown before the fetch records its outcome
	run := &fetchRun{
		fetchedAt: 4_102_444_800,
		recipes:   map[string]Recipe{defaultRecipeName: {Ingest: "#test-fetcherr"}},
	}
	ch.Fetch(ctx, run, make([]byte, 1<<20))
	if ch.FetchError != "" {
		t.Errorf("FetchError = %q, want empty (shutdown is not a feed fault)", ch.FetchError)
	}
	if ch.FailStreak != 0 {
		t.Errorf("FailStreak = %d, want 0", ch.FailStreak)
	}
	if !ch.cut {
		t.Error("cut = false, want the fetch marked cut")
	}
}

// D102: a fetch the cancellation cuts records nothing (spec §3.3),
// even when its ingest and pipeline returned: a step the cancellation cut
// short may have degraded an item (an external step killed mid-item drops it,
// its GUID already in the window), so the fetch stops after the pipeline,
// before the uploads, and Feed.Fetch marks it cut. The stub ingest ignores the
// context, as a strategy that already had its response does.
func TestFeedFetchCutAfterItsPipelineRecordsNothing(t *testing.T) {
	ch := &Feed{Title: "T", URL: "irrelevant://value", ETag: `"old"`}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	run := &fetchRun{
		fetchedAt: 4_102_444_800,
		recipes:   map[string]Recipe{defaultRecipeName: {Ingest: "#test-stub"}},
		seen:      windowPool(ch),
	}
	before := ch.FetchState
	ch.Fetch(ctx, run, make([]byte, 1<<20))
	if !ch.cut {
		t.Error("cut = false, want the fetch marked cut")
	}
	if len(ch.newItems) != 0 || len(ch.seenWindow) != 0 || len(ch.seenStamps) != 0 {
		t.Errorf("items %d, window %v, stamps %v; want nothing recorded by a cut fetch",
			len(ch.newItems), ch.seenWindow, ch.seenStamps)
	}
	if got := ch.FetchState; got != before {
		t.Errorf("fetch state = %+v, want %+v unmoved", got, before)
	}
}

// TestFetchAllNilItemsPreservesDedupState guards that an external ingest
// returning only null items ({"items":[null,null]}) preserves Watermark and
// the window (D92): ingest.Fetch drops the nulls, so the empty-response guard
// covers it — replacing the window would re-ingest the whole remembered window
// as duplicates on the next real fetch.
func TestFetchAllNilItemsPreservesDedupState(t *testing.T) {
	ingest.Register("test-allnil", func(_ context.Context, _ *http.Client, _ []byte, _ ingest.Request) (ingest.Result, error) {
		return ingest.Result{Items: []*mod.RawItem{nil, nil}}, nil
	})
	ch := &Feed{Title: "T", URL: "irrelevant://value", Watermark: 1700000000}
	seedWindow(t, ch, 11, 22, 33)
	items := dispatchStub(t, ch, "#test-allnil")
	if len(items) != 0 {
		t.Fatalf("got %d items, want 0", len(items))
	}
	if ch.Watermark != 1700000000 {
		t.Errorf("Watermark = %d, want preserved 1700000000", ch.Watermark)
	}
	assertWindowKept(t, ch, []uint32{11, 22, 33})
}

// fetchURL dispatches through the engine's registry by the passed ingest name.
func TestFetchURLDispatchesByIngestName(t *testing.T) {
	ch := &Feed{Title: "T", URL: "irrelevant://value"}
	items := dispatchStub(t, ch, "#test-stub")
	if len(items) != 2 {
		t.Fatalf("got %d items, want 2 (resolved ingest used)", len(items))
	}
}

// Feed.Fetch (the production path) selects the ingest from the feed's recipe
// via run.recipes, not from any feed-level field.
func TestFeedFetchSelectsRecipeIngest(t *testing.T) {
	const fetchedAt int64 = 4_102_444_800
	buf := make([]byte, 1<<20)
	// recipe "stub" supplies the ingest; default supplies the (empty) pipe.
	run := &fetchRun{
		fetchedAt: fetchedAt,
		recipes: map[string]Recipe{
			defaultRecipeName: {},
			"stub":            {Ingest: "#test-stub"},
		},
	}
	ch := &Feed{Title: "T", URL: "irrelevant://value", Recipe: "stub"}
	ch.Fetch(context.Background(), run, buf)
	if ch.FetchError != "" {
		t.Fatalf("FetchError = %q, want empty", ch.FetchError)
	}
	if len(ch.newItems) != 2 {
		t.Fatalf("got %d items, want 2 (recipe ingest #test-stub selected)", len(ch.newItems))
	}
}

// Feed.Fetch falls back to the default recipe's ingest when the feed's recipe
// sets only a pipe — proving axis-independent fallback through run.recipes.
func TestFeedFetchFallsBackToDefaultIngest(t *testing.T) {
	const fetchedAt int64 = 4_102_444_800
	buf := make([]byte, 1<<20)
	run := &fetchRun{
		fetchedAt: fetchedAt,
		recipes: map[string]Recipe{
			defaultRecipeName: {Ingest: "#test-stub"},
			"onlypipe":        {Pipe: []string{"#sanitize"}}, // no ingest ⇒ inherit default's
		},
	}
	ch := &Feed{Title: "T", URL: "irrelevant://value", Recipe: "onlypipe"}
	ch.Fetch(context.Background(), run, buf)
	if ch.FetchError != "" {
		t.Fatalf("FetchError = %q, want empty", ch.FetchError)
	}
	if len(ch.newItems) != 2 {
		t.Fatalf("got %d items, want 2 (fell back to default's #test-stub ingest)", len(ch.newItems))
	}
}

// A feed-level Ingest override wins over both the recipe's ingest and the
// default's: the recipe names an unknown built-in that would fail the fetch,
// so items arriving proves the feed's #test-stub was selected instead.
func TestFeedFetchFeedIngestOverridesRecipe(t *testing.T) {
	const fetchedAt int64 = 4_102_444_800
	buf := make([]byte, 1<<20)
	run := &fetchRun{
		fetchedAt: fetchedAt,
		recipes: map[string]Recipe{
			defaultRecipeName: {},
			"bad":             {Ingest: "#no-such-builtin"},
		},
	}
	ch := &Feed{Title: "T", URL: "irrelevant://value", Recipe: "bad", Ingest: "#test-stub"}
	ch.Fetch(context.Background(), run, buf)
	if ch.FetchError != "" {
		t.Fatalf("FetchError = %q, want empty", ch.FetchError)
	}
	if len(ch.newItems) != 2 {
		t.Fatalf("got %d items, want 2 (feed-level ingest override selected)", len(ch.newItems))
	}
}

// A feed-level Pipe override REPLACES the recipe's effective pipe (it does not
// append): the recipe's filter would drop stub-2, the feed's drops stub-1 —
// exactly one survivor proves only the feed's pipe ran.
func TestFeedFetchFeedPipeReplacesRecipePipe(t *testing.T) {
	const fetchedAt int64 = 4_102_444_800
	buf := make([]byte, 1<<20)
	run := &fetchRun{
		fetchedAt: fetchedAt,
		recipes: map[string]Recipe{
			defaultRecipeName: {Ingest: "#test-stub"},
			"r":               {Pipe: []string{"#filter drop_title=/stub-2/"}},
		},
	}
	ch := &Feed{Title: "T", URL: "irrelevant://value", Recipe: "r",
		Pipe: []string{"#filter drop_title=/stub-1/"}}
	ch.Fetch(context.Background(), run, buf)
	if ch.FetchError != "" {
		t.Fatalf("FetchError = %q, want empty", ch.FetchError)
	}
	if len(ch.newItems) != 1 || ch.newItems[0].Title != "stub-2" {
		t.Fatalf("newItems = %+v, want exactly [stub-2] (feed pipe replaced recipe pipe)", ch.newItems)
	}
}

// #default inside a feed-level Pipe expands to the feed's effective recipe
// pipe: with the feed pipe [#default, drop stub-1] both filters run and drop
// everything — proving the recipe's filter was spliced in, not discarded.
func TestFeedFetchFeedPipeDefaultExpandsToRecipePipe(t *testing.T) {
	const fetchedAt int64 = 4_102_444_800
	buf := make([]byte, 1<<20)
	run := &fetchRun{
		fetchedAt: fetchedAt,
		recipes: map[string]Recipe{
			defaultRecipeName: {Ingest: "#test-stub"},
			"r":               {Pipe: []string{"#filter drop_title=/stub-2/"}},
		},
	}
	ch := &Feed{Title: "T", URL: "irrelevant://value", Recipe: "r",
		Pipe: []string{"#default", "#filter drop_title=/stub-1/"}}
	ch.Fetch(context.Background(), run, buf)
	if ch.FetchError != "" {
		t.Fatalf("FetchError = %q, want empty", ch.FetchError)
	}
	if len(ch.newItems) != 0 {
		t.Fatalf("got %d items, want 0 (recipe pipe spliced in via #default drops the rest)", len(ch.newItems))
	}
}

// A step's panic costs its item, not the feed (D125): the fetch succeeds
// with the other items, and the panicked item's GUID is in the window like
// any dropped item's, so the next fetch does not run it again.
func TestFeedFetchContainsAStepPanicToItsItem(t *testing.T) {
	logs := captureLogs(t)
	run := &fetchRun{
		fetchedAt: 4_102_444_800,
		recipes: map[string]Recipe{
			defaultRecipeName: {Ingest: "#test-stub", Pipe: []string{"#test-panic"}},
		},
	}
	ch := &Feed{Title: "T", URL: "irrelevant://value"}
	ch.Fetch(context.Background(), run, make([]byte, 1<<20))

	if ch.FetchError != "" || ch.FailStreak != 0 {
		t.Fatalf("FetchError = %q, FailStreak = %d; want a successful fetch", ch.FetchError, ch.FailStreak)
	}
	if len(ch.newItems) != 1 || ch.newItems[0].Title != "stub-2" {
		t.Fatalf("items = %v, want stub-2 alone", ch.newItems)
	}
	if !slices.Contains(ch.seenWindow, 1) {
		t.Errorf("window = %v, want the panicked item's GUID 1 in it", ch.seenWindow)
	}
	if !strings.Contains(logs.String(), "dropping item: pipeline error") {
		t.Errorf("the dropped item is not logged: %s", logs)
	}
}

// Feed.Fetch's invalid-pipeline guard: a resolved pipe carrying an unknown
// built-in fails mod.Compile up front, so the fetch is skipped — FetchError
// is set, FailStreak bumps to 1, and no items are ingested (the item loop never
// runs). Regression for the "config error would fail identically for every item"
// branch in Feed.Fetch.
func TestFeedFetchInvalidPipelineRecordsError(t *testing.T) {
	run := &fetchRun{
		fetchedAt: 4_102_444_800,
		recipes: map[string]Recipe{
			// The default's ingest would otherwise fetch fine; the bad pipe token
			// short-circuits before any I/O.
			defaultRecipeName: {Ingest: "#test-stub", Pipe: []string{"#no-such-builtin"}},
		},
	}
	ch := &Feed{Title: "T", URL: "irrelevant://value"}
	ch.Fetch(context.Background(), run, make([]byte, 1<<20))

	if ch.FetchError == "" {
		t.Error("FetchError = empty, want non-empty (invalid pipeline)")
	}
	if ch.FailStreak != 1 {
		t.Errorf("FailStreak = %d, want 1", ch.FailStreak)
	}
	if len(ch.newItems) != 0 {
		t.Errorf("newItems = %d, want 0 (fetch skipped before the item loop)", len(ch.newItems))
	}
}

// Auto-discovery repoint: when the ingest Result reports a ResolvedURL different
// from the feed's URL (the #feed fetcher followed a homepage's <link rel=alternate>),
// fetchURL persists c.URL = ResolvedURL but must NOT reset the dedup/watermark
// state — it is the same logical feed with a now-canonical URL (contrast
// setFeedURL, which resets). The stubbed result carries no items so the
// preserved Watermark and window are unambiguous.
func TestFetchURLAutoDiscoveryRepointPreservesDedupState(t *testing.T) {
	const discovered = "https://blog.example/feed.xml"
	ingest.Register("test-repoint", func(_ context.Context, _ *http.Client, _ []byte, _ ingest.Request) (ingest.Result, error) {
		return ingest.Result{ResolvedURL: discovered}, nil
	})
	ch := &Feed{Title: "T", URL: "https://blog.example/", Watermark: 1700000000}
	seedWindow(t, ch, 7, 8, 9)
	items := dispatchStub(t, ch, "#test-repoint")
	if len(items) != 0 {
		t.Fatalf("got %d items, want 0", len(items))
	}
	if ch.URL != discovered {
		t.Errorf("URL = %q, want repointed %q", ch.URL, discovered)
	}
	if ch.Watermark != 1700000000 {
		t.Errorf("Watermark = %d, want preserved 1700000000 (repoint must not reset dedup state)", ch.Watermark)
	}
	assertWindowKept(t, ch, []uint32{7, 8, 9})
}

// The pipe fallback chain composes per level: recipe over default, feed over
// recipe — an empty feed pipe inherits, a non-empty one replaces with #default
// splicing in the recipe's effective pipe.
func TestResolvePipeChainsPerLevel(t *testing.T) {
	def := []string{"#sanitize", "#minify"}
	recipe := []string{"#readability", "#default"}
	effRecipe := resolvePipe(def, recipe)
	if want := []string{"#readability", "#sanitize", "#minify"}; !slices.Equal(effRecipe, want) {
		t.Fatalf("recipe level = %v, want %v", effRecipe, want)
	}
	// Empty feed pipe inherits the recipe's effective pipe untouched.
	if got := resolvePipe(effRecipe, nil); !slices.Equal(got, effRecipe) {
		t.Errorf("empty feed pipe = %v, want inherited %v", got, effRecipe)
	}
	// Non-empty feed pipe replaces it; #default expands to the recipe's
	// effective (already default-expanded) pipe.
	got := resolvePipe(effRecipe, []string{"#filter drop_title=/x/", "#default"})
	want := []string{"#filter drop_title=/x/", "#readability", "#sanitize", "#minify"}
	if !slices.Equal(got, want) {
		t.Errorf("feed level = %v, want %v", got, want)
	}
}

// Items the publisher gave no parseable date for must be stored with
// Published=0 so the frontend renders an empty date (its `p ?? 0` fallback).
func TestFetchDatelessItemHasZeroPublished(t *testing.T) {
	feed := `<rss version="2.0"><feed>
		<item><title>Dateless</title><guid>a</guid></item>
	</feed></rss>`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(feed))
	}))
	defer srv.Close()

	ch := &Feed{Title: "T"}

	items := fetchOnce(t, ch, srv)
	if len(items) != 1 {
		t.Fatalf("got %d items, want 1", len(items))
	}
	if items[0].Published != 0 {
		t.Errorf("Published = %d, want 0", items[0].Published)
	}
}

// Same (pub, guid) appearing twice in one response must be collapsed to one
// stored article.
func TestFetchWithinFetchDuplicateDeduped(t *testing.T) {
	feed := `<rss version="2.0"><feed>
		<item><title>Dup</title><guid>same</guid><pubDate>Mon, 01 Jan 2024 00:00:00 GMT</pubDate></item>
		<item><title>Dup</title><guid>same</guid><pubDate>Mon, 01 Jan 2024 00:00:00 GMT</pubDate></item>
	</feed></rss>`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(feed))
	}))
	defer srv.Close()

	ch := &Feed{Title: "T"}

	items := fetchOnce(t, ch, srv)
	if len(items) != 1 {
		t.Errorf("got %d items, want 1", len(items))
	}
}

// A brand-new GUID published at the same second as a prior boundary item must
// be ingested. The earlier tuple-watermark scheme dropped same-second items
// whose GUID hash sorted below the boundary; the boundary-set model has no
// hash dependency.
func TestFetchSameSecondDifferentGUIDIsIngested(t *testing.T) {
	feed1 := `<rss version="2.0"><feed>
		<item><title>First</title><guid>a</guid><pubDate>Mon, 01 Jan 2024 00:00:00 GMT</pubDate></item>
	</feed></rss>`
	feed2 := `<rss version="2.0"><feed>
		<item><title>Second</title><guid>b</guid><pubDate>Mon, 01 Jan 2024 00:00:00 GMT</pubDate></item>
	</feed></rss>`

	current := feed1
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(current))
	}))
	defer srv.Close()

	ch := &Feed{Title: "T"}

	if got := fetchOnce(t, ch, srv); len(got) != 1 {
		t.Fatalf("fetch1: got %d items, want 1", len(got))
	}

	current = feed2
	if got := fetchOnce(t, ch, srv); len(got) != 1 {
		t.Errorf("fetch2: got %d items, want 1 (same-second item with new GUID dropped)", len(got))
	}
}

// Once a dateless GUID lands in the window, future occurrences must stay
// deduped even if the publisher later adds a date — there's no other dedup
// path for items the publisher initially ships dateless.
func TestFetchDatelessRemainsSkippedWhenLaterDated(t *testing.T) {
	feedWithoutDate := `<rss version="2.0"><feed>
		<item><title>D</title><guid>permanent</guid></item>
	</feed></rss>`
	feedWithDate := `<rss version="2.0"><feed>
		<item><title>D</title><guid>permanent</guid><pubDate>Mon, 01 Jan 2024 00:00:00 GMT</pubDate></item>
	</feed></rss>`

	current := feedWithoutDate
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(current))
	}))
	defer srv.Close()

	ch := &Feed{Title: "T"}

	if got := fetchOnce(t, ch, srv); len(got) != 1 {
		t.Fatalf("fetch1: got %d, want 1", len(got))
	}
	current = feedWithDate
	if got := fetchOnce(t, ch, srv); len(got) != 0 {
		t.Errorf("fetch2: got %d, want 0 (re-ingested previously-dateless item once it gained a date)", len(got))
	}
}

// Items at the prior watermark second that were already in the window must be
// skipped on subsequent fetches.
func TestFetchPriorBoundaryStillDedupes(t *testing.T) {
	feed := `<rss version="2.0"><feed>
		<item><title>A</title><guid>a</guid><pubDate>Mon, 01 Jan 2024 00:00:00 GMT</pubDate></item>
		<item><title>B</title><guid>b</guid><pubDate>Mon, 01 Jan 2024 00:00:00 GMT</pubDate></item>
	</feed></rss>`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(feed))
	}))
	defer srv.Close()

	ch := &Feed{Title: "T"}

	if got := fetchOnce(t, ch, srv); len(got) != 2 {
		t.Fatalf("fetch1: got %d, want 2", len(got))
	}
	if len(ch.seenWindow) != 2 {
		t.Errorf("seenWindow = %v, want 2", ch.seenWindow)
	}
	if got := fetchOnce(t, ch, srv); len(got) != 0 {
		t.Errorf("fetch2: got %d, want 0", len(got))
	}
}

// When the new fetch contains both the prior boundary item and a new sibling
// at the same watermark second, both must end up in the window.
func TestFetchSiblingsAtBoundarySecondBothInBoundary(t *testing.T) {
	feed1 := `<rss version="2.0"><feed>
		<item><title>A</title><guid>a</guid><pubDate>Mon, 01 Jan 2024 00:00:00 GMT</pubDate></item>
	</feed></rss>`
	feed2 := `<rss version="2.0"><feed>
		<item><title>A</title><guid>a</guid><pubDate>Mon, 01 Jan 2024 00:00:00 GMT</pubDate></item>
		<item><title>B</title><guid>b</guid><pubDate>Mon, 01 Jan 2024 00:00:00 GMT</pubDate></item>
	</feed></rss>`

	current := feed1
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(current))
	}))
	defer srv.Close()

	ch := &Feed{Title: "T"}

	if got := fetchOnce(t, ch, srv); len(got) != 1 {
		t.Fatalf("fetch1: got %d, want 1", len(got))
	}

	current = feed2
	if got := fetchOnce(t, ch, srv); len(got) != 1 {
		t.Errorf("fetch2: got %d, want 1 (B is new at the same second)", len(got))
	}
	if len(ch.seenWindow) != 2 {
		t.Errorf("seenWindow = %v, want 2", ch.seenWindow)
	}
}

// A "deals" feed that re-dates its whole window to ~now on every rebuild
// (stable GUIDs, fresh pubDates) must not re-ingest the same articles. The
// watermark can't help — re-dated items always sit above it — so the window
// must remember the whole response, not only the newest item(s) at the
// watermark second. Real case: a deals blog bumps every post's pubDate to
// the fetch minute, so ~half its stored feed was duplicates.
func TestFetchRedatedWholeWindowDedupes(t *testing.T) {
	build := func(day string) string {
		return fmt.Sprintf(`<rss version="2.0"><feed>
			<item><title>A</title><guid>a</guid><pubDate>%s 00:02:00 GMT</pubDate></item>
			<item><title>B</title><guid>b</guid><pubDate>%s 00:01:00 GMT</pubDate></item>
			<item><title>C</title><guid>c</guid><pubDate>%s 00:00:00 GMT</pubDate></item>
		</feed></rss>`, day, day, day)
	}
	current := build("Mon, 01 Jan 2024")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Write([]byte(current))
	}))
	defer srv.Close()

	ch := &Feed{Title: "T"}

	if got := fetchOnce(t, ch, srv); len(got) != 3 {
		t.Fatalf("fetch1: got %d, want 3 (all new)", len(got))
	}
	// Publisher rebuilds the feed, re-dating every item a day later; GUIDs
	// unchanged. Nothing is actually new.
	current = build("Tue, 02 Jan 2024")
	if got := fetchOnce(t, ch, srv); len(got) != 0 {
		t.Errorf("fetch2: got %d, want 0 (re-dated window re-ingested — the window forgot every item below the newest)", len(got))
	}
	// Again, further ahead — dedup must hold across repeated rebuilds.
	current = build("Wed, 03 Jan 2024")
	if got := fetchOnce(t, ch, srv); len(got) != 0 {
		t.Errorf("fetch3: got %d, want 0 (re-dated window re-ingested again)", len(got))
	}
}

// A transient empty fetch must preserve prior dedup state — Watermark and the
// window — otherwise items at the watermark second get re-ingested when the
// feed recovers.
func TestFetchEmptyResponsePreservesDedupState(t *testing.T) {
	feedWithItem := `<rss version="2.0"><feed>
		<item><title>A</title><guid>a</guid><pubDate>Mon, 01 Jan 2024 00:00:00 GMT</pubDate></item>
	</feed></rss>`
	feedEmpty := `<rss version="2.0"><feed></feed></rss>`

	current := feedWithItem
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(current))
	}))
	defer srv.Close()

	ch := &Feed{Title: "T"}

	if got := fetchOnce(t, ch, srv); len(got) != 1 {
		t.Fatalf("fetch1: got %d, want 1", len(got))
	}
	priorWatermark := ch.Watermark
	priorWindow := slices.Clone(storedWindow(ch))

	current = feedEmpty
	if got := fetchOnce(t, ch, srv); len(got) != 0 {
		t.Fatalf("fetch2: got %d, want 0", len(got))
	}
	if ch.Watermark != priorWatermark {
		t.Errorf("Watermark = %d, want %d (preserved across empty fetch)", ch.Watermark, priorWatermark)
	}
	assertWindowKept(t, ch, priorWindow) // preserved across the empty fetch

	current = feedWithItem
	if got := fetchOnce(t, ch, srv); len(got) != 0 {
		t.Errorf("fetch3: got %d, want 0 (item re-ingested after empty fetch)", len(got))
	}
}

// A stale cache copy of the feed — every dated item strictly below the
// watermark — must be ignored wholesale, preserving dedup state. Making it
// the window takes the bit off the watermark item's GUID (D92), so the
// fresh copy one cycle later re-ingests that item as a duplicate (observed
// with YouTube's flappy feed CDN: a new video flickers out of one response
// and comes back the next).
func TestFetchStaleResponsePreservesDedupState(t *testing.T) {
	feedFresh := `<rss version="2.0"><feed>
		<item><title>NEW</title><guid>new</guid><pubDate>Tue, 02 Jan 2024 00:00:00 GMT</pubDate></item>
		<item><title>OLD</title><guid>old</guid><pubDate>Mon, 01 Jan 2024 00:00:00 GMT</pubDate></item>
	</feed></rss>`
	feedStale := `<rss version="2.0"><feed>
		<item><title>OLD</title><guid>old</guid><pubDate>Mon, 01 Jan 2024 00:00:00 GMT</pubDate></item>
	</feed></rss>`

	current := feedFresh
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(current))
	}))
	defer srv.Close()

	ch := &Feed{Title: "T"}

	if got := fetchOnce(t, ch, srv); len(got) != 2 {
		t.Fatalf("fetch1: got %d, want 2", len(got))
	}
	priorWatermark := ch.Watermark
	priorWindow := slices.Clone(storedWindow(ch))

	current = feedStale
	if got := fetchOnce(t, ch, srv); len(got) != 0 {
		t.Fatalf("fetch2 (stale): got %d, want 0", len(got))
	}
	if ch.Watermark != priorWatermark {
		t.Errorf("Watermark = %d, want %d (preserved across stale fetch)", ch.Watermark, priorWatermark)
	}
	assertWindowKept(t, ch, priorWindow) // preserved across the stale fetch

	current = feedFresh
	if got := fetchOnce(t, ch, srv); len(got) != 0 {
		t.Errorf("fetch3: got %d, want 0 (watermark item re-ingested after stale fetch)", len(got))
	}
}

// The stale-response guard must stand down when the response carries any
// dateless item: dateless items bypass the watermark by design, so a response
// whose dated items all sit below the watermark can still hold new content.
func TestFetchStaleGuardStandsDownForDatelessItems(t *testing.T) {
	feedFresh := `<rss version="2.0"><feed>
		<item><title>NEW</title><guid>new</guid><pubDate>Tue, 02 Jan 2024 00:00:00 GMT</pubDate></item>
	</feed></rss>`
	feedMixed := `<rss version="2.0"><feed>
		<item><title>DATELESS</title><guid>dateless</guid></item>
		<item><title>OLD</title><guid>old</guid><pubDate>Mon, 01 Jan 2024 00:00:00 GMT</pubDate></item>
	</feed></rss>`

	current := feedFresh
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(current))
	}))
	defer srv.Close()

	ch := &Feed{Title: "T"}

	if got := fetchOnce(t, ch, srv); len(got) != 1 {
		t.Fatalf("fetch1: got %d, want 1", len(got))
	}

	current = feedMixed
	got := fetchOnce(t, ch, srv)
	if len(got) != 1 || got[0].Title != "DATELESS" {
		t.Errorf("fetch2: got %d items %v, want just DATELESS (guard swallowed a dateless item)", len(got), got)
	}
}

// A within-fetch duplicate GUID with a lower pub on the later occurrence must
// not corrupt the window. The first occurrence wins, so the GUID is in the
// window once and subsequent fetches still dedup it.
func TestFetchWithinFetchDuplicateLowerPubKeepsBoundary(t *testing.T) {
	feed := `<rss version="2.0"><feed>
		<item><title>A1</title><guid>x</guid><pubDate>Mon, 01 Jan 2024 00:05:00 GMT</pubDate></item>
		<item><title>A2</title><guid>x</guid><pubDate>Mon, 01 Jan 2024 00:00:00 GMT</pubDate></item>
	</feed></rss>`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(feed))
	}))
	defer srv.Close()

	ch := &Feed{Title: "T"}

	if got := fetchOnce(t, ch, srv); len(got) != 1 {
		t.Fatalf("fetch1: got %d, want 1", len(got))
	}
	if len(ch.seenWindow) != 1 {
		t.Errorf("seenWindow = %v, want 1 entry (GUID dropped → re-ingestion next fetch)", ch.seenWindow)
	}
	if got := fetchOnce(t, ch, srv); len(got) != 0 {
		t.Errorf("fetch2: got %d, want 0 (dup ingested because the window lost the GUID)", len(got))
	}
}

// A within-fetch duplicate GUID with a higher pub on the later occurrence must
// not advance Watermark past the first occurrence's pub. Otherwise a legit
// item between the two pubs gets permanently skipped on later fetches.
func TestFetchWithinFetchDuplicateHigherPubKeepsWatermark(t *testing.T) {
	feed1 := `<rss version="2.0"><feed>
		<item><title>A1</title><guid>x</guid><pubDate>Mon, 01 Jan 2024 00:00:00 GMT</pubDate></item>
		<item><title>A2</title><guid>x</guid><pubDate>Mon, 01 Jan 2024 00:10:00 GMT</pubDate></item>
	</feed></rss>`
	feed2 := `<rss version="2.0"><feed>
		<item><title>B</title><guid>y</guid><pubDate>Mon, 01 Jan 2024 00:05:00 GMT</pubDate></item>
	</feed></rss>`

	current := feed1
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(current))
	}))
	defer srv.Close()

	ch := &Feed{Title: "T"}

	if got := fetchOnce(t, ch, srv); len(got) != 1 {
		t.Fatalf("fetch1: got %d, want 1", len(got))
	}

	current = feed2
	if got := fetchOnce(t, ch, srv); len(got) != 1 {
		t.Errorf("fetch2: got %d, want 1 (B at 00:05 skipped because watermark jumped to 00:10 on a dup)", len(got))
	}
}

// A publisher bug that ships a far-future pubDate must not push Watermark
// past fetchedAt — otherwise every subsequent real item is silently skipped
// for years. The clamp also guarantees the stored Published value never
// exceeds the moment we fetched.
func TestFetchFutureDatedItemClampedToFetchedAt(t *testing.T) {
	feed := `<rss version="2.0"><feed>
		<item><title>FromTheFuture</title><guid>fut</guid><pubDate>Fri, 01 Jan 2999 00:00:00 GMT</pubDate></item>
	</feed></rss>`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(feed))
	}))
	defer srv.Close()

	ch := &Feed{Title: "T", URL: srv.URL}

	const fetchedAt int64 = 1_700_000_000
	buf := make([]byte, 1<<20)
	run := &fetchRun{client: srv.Client(), fetchedAt: fetchedAt}
	items, err := ch.fetchURL(context.Background(), run, buf, nil, ingest.Select("", ""))
	if err != nil {
		t.Fatalf("fetch: %v", err)
	}
	if len(items) != 1 {
		t.Fatalf("got %d items, want 1", len(items))
	}
	if items[0].Published != fetchedAt {
		t.Errorf("Published = %d, want %d (clamped to fetchedAt)", items[0].Published, fetchedAt)
	}
	if ch.Watermark != fetchedAt {
		t.Errorf("Watermark = %d, want %d (clamped)", ch.Watermark, fetchedAt)
	}
}

func TestFeedLogValue(t *testing.T) {
	ch := &Feed{id: 7, Title: "My Title", URL: "http://x"}
	val := ch.LogValue()
	attrs := val.Group()
	got := map[string]any{}
	for _, a := range attrs {
		got[a.Key] = a.Value.Any()
	}
	if got["id"] != int64(7) {
		t.Errorf("LogValue id = %v, want 7", got["id"])
	}
	if got["title"] != "My Title" {
		t.Errorf("LogValue title = %v, want %q", got["title"], "My Title")
	}
	// URL intentionally omitted to keep per-feed log lines compact.
	if _, ok := got["url"]; ok {
		t.Errorf("LogValue should not include url, got %v", got)
	}
}

func TestStripControl(t *testing.T) {
	tests := []struct {
		input string
		want  string
	}{
		{"hello world", "helloworld"},    // space is <= ' ', removed
		{"hello\tworld", "helloworld"},   // tab removed
		{"hello\nworld", "helloworld"},   // newline removed
		{"hello\x00world", "helloworld"}, // null byte removed
		{"hello\x7fworld", "helloworld"}, // DEL removed
		{"hello\x01world", "helloworld"}, // control char removed
		{"café", "café"},                 // non-ASCII preserved
		{"", ""},                         // empty string
		{"nocontrol", "nocontrol"},       // no changes needed
		{"\t\n\r ", ""},                  // all control/whitespace
		{"a\x1fb", "ab"},                 // unit separator removed
		{"a\u0080b", "ab"},               // C1 PAD removed
		{"a\u009bb", "ab"},               // C1 CSI removed
		{"a\u009fb", "ab"},               // C1 APC removed
		{"a b", "a b"},                   // NBSP (just above C1) preserved
	}

	for _, tt := range tests {
		got := strings.Map(stripControl, tt.input)
		if got != tt.want {
			t.Errorf("stripControl(%q) = %q, want %q", tt.input, got, tt.want)
		}
	}
}

func TestStripControlKeepWS(t *testing.T) {
	tests := []struct {
		input string
		want  string
	}{
		{"hello\tworld", "hello\tworld"}, // tab preserved
		{"hello\nworld", "hello\nworld"}, // newline preserved
		{"hello\rworld", "hello\rworld"}, // carriage return preserved
		{"hello\x00world", "helloworld"}, // null byte removed
		{"hello\x01world", "helloworld"}, // SOH removed
		{"hello\x1fworld", "helloworld"}, // unit separator removed
		{"café", "café"},                 // non-ASCII preserved
		{"", ""},                         // empty string
		{"\t\n\r", "\t\n\r"},             // all kept whitespace
		{"a\x0bb", "ab"},                 // vertical tab removed
		{"hello world", "hello world"},   // space preserved (>= ' ')
		{"a\x7fb", "ab"},                 // DEL removed (kept-WS variant must drop it too)
		{"a\u0080b", "ab"},               // C1 PAD removed
		{"a\u009bb", "ab"},               // C1 CSI removed
		{"a\u009fb", "ab"},               // C1 APC removed
		{"a b", "a b"},                   // NBSP (just above C1) preserved
	}

	for _, tt := range tests {
		got := strings.Map(stripControlKeepWS, tt.input)
		if got != tt.want {
			t.Errorf("stripControlKeepWS(%q) = %q, want %q", tt.input, got, tt.want)
		}
	}
}

// Vitals (LastOK, FailStreak, LastNew) bump rules:
//   - A fetch that ingests ≥1 new articles sets LastOK, resets FailStreak, and
//     sets LastNew.
//   - A 304 / success-with-zero-new-items sets LastOK + resets FailStreak but
//     leaves LastNew unchanged.
//   - An error increments FailStreak and leaves LastOK / LastNew unchanged.
func TestFetchVitals(t *testing.T) {
	const fetchedAt int64 = 4_102_444_800 // 2100-01-01

	feedWithItem := `<rss version="2.0"><feed>
		<item><title>A</title><guid>a</guid><pubDate>Mon, 01 Jan 2024 00:00:00 GMT</pubDate></item>
	</feed></rss>`
	feedEmpty := `<rss version="2.0"><feed></feed></rss>`

	t.Run("real_items_sets_all_three", func(t *testing.T) {
		current := feedWithItem
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Write([]byte(current))
		}))
		defer srv.Close()

		ch := &Feed{Title: "T", URL: srv.URL}
		buf := make([]byte, 1<<20)
		run := &fetchRun{client: srv.Client(), fetchedAt: fetchedAt}

		ch.Fetch(context.Background(), run, buf)
		if ch.FetchError != "" {
			t.Fatalf("unexpected error: %s", ch.FetchError)
		}
		if ch.LastOK != fetchedAt {
			t.Errorf("LastOK = %d, want %d (set on success with items)", ch.LastOK, fetchedAt)
		}
		if ch.FailStreak != 0 {
			t.Errorf("FailStreak = %d, want 0 (reset on success)", ch.FailStreak)
		}
		if ch.LastNew != fetchedAt {
			t.Errorf("LastNew = %d, want %d (set when ≥1 new item ingested)", ch.LastNew, fetchedAt)
		}
	})

	t.Run("success_with_zero_new_items_sets_lastok_not_lastnew", func(t *testing.T) {
		// First fetch stores the item; second fetch sees same item → 0 new items.
		current := feedWithItem
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Write([]byte(current))
		}))
		defer srv.Close()

		ch := &Feed{Title: "T", URL: srv.URL}
		buf := make([]byte, 1<<20)
		const firstAt int64 = 1_000_000
		run1 := &fetchRun{client: srv.Client(), fetchedAt: firstAt, seen: windowPool(ch)}
		ch.Fetch(context.Background(), run1, buf)
		if ch.FetchError != "" {
			t.Fatalf("fetch1 error: %s", ch.FetchError)
		}
		keepWindow(t, ch) // the feed's session keeps fetch1's window (D92)

		// Second fetch: same body, no new items.
		const secondAt int64 = 2_000_000
		run2 := &fetchRun{client: srv.Client(), fetchedAt: secondAt, seen: windowPool(ch)}
		ch.Fetch(context.Background(), run2, buf)
		if ch.FetchError != "" {
			t.Fatalf("fetch2 error: %s", ch.FetchError)
		}

		if ch.LastOK != secondAt {
			t.Errorf("LastOK = %d, want %d (updated on success with 0 new items)", ch.LastOK, secondAt)
		}
		if ch.FailStreak != 0 {
			t.Errorf("FailStreak = %d, want 0 (still reset on success)", ch.FailStreak)
		}
		if ch.LastNew != firstAt {
			t.Errorf("LastNew = %d, want %d (unchanged when 0 new items ingested)", ch.LastNew, firstAt)
		}
	})

	t.Run("success_with_empty_feed_sets_lastok_not_lastnew", func(t *testing.T) {
		// Empty feed response (0 items) is a success but sets no LastNew.
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Write([]byte(feedEmpty))
		}))
		defer srv.Close()

		ch := &Feed{Title: "T", URL: srv.URL}
		buf := make([]byte, 1<<20)
		run := &fetchRun{client: srv.Client(), fetchedAt: fetchedAt}
		ch.Fetch(context.Background(), run, buf)

		if ch.LastOK != fetchedAt {
			t.Errorf("LastOK = %d, want %d (set on empty-feed success)", ch.LastOK, fetchedAt)
		}
		if ch.FailStreak != 0 {
			t.Errorf("FailStreak = %d, want 0", ch.FailStreak)
		}
		if ch.LastNew != 0 {
			t.Errorf("LastNew = %d, want 0 (never set on empty feed)", ch.LastNew)
		}
	})

	t.Run("error_increments_failstreak_leaves_lastok_lastnew", func(t *testing.T) {
		// Set up a feed with known prior vitals.
		// Point at a server that returns an HTTP 500 → hard error.
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
		}))
		defer srv.Close()

		ch := &Feed{Title: "T", URL: srv.URL, LastOK: 999, LastNew: 888, FailStreak: 2}
		buf := make([]byte, 1<<20)
		run := &fetchRun{client: srv.Client(), fetchedAt: fetchedAt}
		ch.Fetch(context.Background(), run, buf)

		if ch.FetchError == "" {
			t.Fatal("expected a FetchError after server error")
		}
		if ch.LastOK != 999 {
			t.Errorf("LastOK = %d, want 999 (unchanged on error)", ch.LastOK)
		}
		if ch.LastNew != 888 {
			t.Errorf("LastNew = %d, want 888 (unchanged on error)", ch.LastNew)
		}
		if ch.FailStreak != 3 {
			t.Errorf("FailStreak = %d, want 3 (incremented on error)", ch.FailStreak)
		}
	})

	t.Run("not_modified_304_sets_lastok_resets_failstreak_leaves_lastnew", func(t *testing.T) {
		// Server responds 304 when the conditional header (If-None-Match) is
		// present, unconditionally otherwise — ensures the real #feed path fires
		// the Not-Modified branch.
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("If-None-Match") != "" {
				w.WriteHeader(http.StatusNotModified)
				return
			}
			// Fallback: should not be reached in this test.
			w.WriteHeader(http.StatusInternalServerError)
		}))
		defer srv.Close()

		const sentinelLastNew int64 = 777
		ch := &Feed{
			Title:      "T",
			URL:        srv.URL,
			ETag:       `"etag-token"`, // triggers If-None-Match on the request
			LastOK:     555,
			LastNew:    sentinelLastNew,
			FailStreak: 3,
		}
		buf := make([]byte, 1<<20)
		run := &fetchRun{client: srv.Client(), fetchedAt: fetchedAt}
		ch.Fetch(context.Background(), run, buf)

		if ch.FetchError != "" {
			t.Fatalf("unexpected FetchError on 304: %s", ch.FetchError)
		}
		if ch.LastOK != fetchedAt {
			t.Errorf("LastOK = %d, want %d (set to fetchedAt on 304)", ch.LastOK, fetchedAt)
		}
		if ch.FailStreak != 0 {
			t.Errorf("FailStreak = %d, want 0 (reset on 304)", ch.FailStreak)
		}
		if ch.LastNew != sentinelLastNew {
			t.Errorf("LastNew = %d, want %d (unchanged on 304 — no new articles)", ch.LastNew, sentinelLastNew)
		}
	})
}

// TestFetchDroppedItemNotInStore verifies that when a pipeline step drops an
// item, the item is NOT added to the returned slice (i.e. never stored), but
// its GUID IS recorded in the window so a second identical fetch ingests
// nothing new (no re-drop churn).
func TestFetchDroppedItemNotInStore(t *testing.T) {
	// Feed with two items: one that matches the drop_title filter and one that
	// doesn't. The kept item must be ingested; the dropped item must not.
	feed := `<rss version="2.0"><feed>
		<item><title>Sponsored: buy now</title><guid>sponsored-1</guid><pubDate>Mon, 01 Jan 2024 00:00:00 GMT</pubDate></item>
		<item><title>Real news today</title><guid>news-1</guid><pubDate>Mon, 01 Jan 2024 00:00:00 GMT</pubDate></item>
	</feed></rss>`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Write([]byte(feed))
	}))
	defer srv.Close()

	ch := &Feed{Title: "T"}
	const dropPipe = "#filter drop_title=/^sponsored/i"

	// First fetch: 2 items in feed, 1 dropped, 1 stored.
	items := fetchOnce(t, ch, srv, dropPipe)
	if len(items) != 1 {
		t.Fatalf("fetch1: got %d items, want 1 (dropped item must not be stored)", len(items))
	}
	if items[0].Title == "Sponsored: buy now" {
		t.Error("fetch1: dropped item appeared in stored items")
	}

	// The dropped item's GUID must be in the window so it won't be re-evaluated.
	// We use the FNV-32a hash that the ingest/feed.go `hash` function uses.
	// Rather than recomputing the hash here, check that a second fetch sees 0 new items
	// (which proves the GUID was retained in the window).
	ch.ETag, ch.LastModified = "", ""
	items2 := fetchOnce(t, ch, srv, dropPipe)
	if len(items2) != 0 {
		t.Errorf("fetch2: got %d items, want 0 (dropped item re-evaluated — GUID not in the window)", len(items2))
	}
}

func TestSelfhostMarkerRoundTripsToAssetsKey(t *testing.T) {
	// Allow the loopback test server through the mod's SSRF guard.
	allowLoopback(t)

	const body = "\xff\xd8\xff\xe0\x00\x10JFIF-some-jpeg-bytes"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()

	be := tempStore(t)
	af := newAssetFetcher(be, 1<<20, "") // no DRR_ASSET_PROCESS: store source bytes
	cacheDir := t.TempDir()
	ctx := mod.WithCacheDir(context.Background(), cacheDir)

	// 1) #selfhost downloads the remote image and rewrites src to a "#"-marker.
	item := &mod.RawItem{Content: `<p><img src="` + srv.URL + `/x.jpg"></p>`}
	if err := mod.Process(ctx, "#selfhost", item); err != nil {
		t.Fatalf("selfhost: %v", err)
	}
	if !strings.Contains(item.Content, `src="#`) {
		t.Fatalf("expected an upload marker, got %q", item.Content)
	}

	// 2) The upload step (mirrors feed.go fetchURL): marker -> assets/ key.
	out, err := mod.RewriteAttrs(item.Content, func(local string) (string, bool, error) {
		key, err := af.UploadCacheRef(ctx, cacheDir, local)
		if err != nil {
			return "", false, err
		}
		return key, true, nil
	})
	if err != nil {
		t.Fatalf("upload step: %v", err)
	}

	sum := sha256.Sum256([]byte(body))
	wantKey := contentHashKey(".jpg", sum)
	if !strings.Contains(out, wantKey) {
		t.Fatalf("content %q missing assets key %q", out, wantKey)
	}
	if got := string(readKey(t, be, wantKey)); got != body {
		t.Errorf("stored bytes = %q, want %q", got, body)
	}
}

// A poster an external ingest command placed in the cache dir rides #sanitize
// as its "#"-marker and the upload step self-hosts it, like the video beside
// it (D115). The poster pattern used to stop at http(s):// and assets/, so
// #sanitize stripped the marker and the poster never reached the store.
func TestIngestPosterMarkerSurvivesSanitizeToAssetsKey(t *testing.T) {
	const poster = "\xff\xd8\xff\xe0\x00\x10JFIF-a-poster-frame"
	be := tempStore(t)
	af := newAssetFetcher(be, 1<<20, "")
	cacheDir := t.TempDir()
	if err := os.WriteFile(filepath.Join(cacheDir, "frame.jpg"), []byte(poster), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx := mod.WithCacheDir(context.Background(), cacheDir)

	item := &mod.RawItem{Content: `<video src="https://cdn.example.com/v.mp4" poster="#frame.jpg" controls></video>`}
	if err := mod.Process(ctx, "#sanitize", item); err != nil {
		t.Fatalf("sanitize: %v", err)
	}
	out, err := mod.RewriteAttrs(item.Content, func(local string) (string, bool, error) {
		key, err := af.UploadCacheRef(ctx, cacheDir, local)
		if err != nil {
			return "", false, err
		}
		return key, true, nil
	})
	if err != nil {
		t.Fatalf("upload step: %v", err)
	}

	wantKey := contentHashKey(".jpg", sha256.Sum256([]byte(poster)))
	if !strings.Contains(out, `poster="`+wantKey+`"`) {
		t.Fatalf("content %q does not carry the self-hosted poster %q", out, wantKey)
	}
	if got := string(readKey(t, be, wantKey)); got != poster {
		t.Errorf("stored bytes = %q, want %q", got, poster)
	}
}

// A publisher re-dating an existing post (same GUID, higher pub) on a later
// fetch must NOT advance the persisted Watermark — otherwise a genuinely-new
// article dated between the old and bumped value is permanently dropped.
func TestFetchRedatedDuplicateDoesNotPoisonWatermark(t *testing.T) {
	feed1 := `<rss version="2.0"><feed>
		<item><title>A</title><guid>a</guid><pubDate>Mon, 01 Jan 2024 00:00:00 GMT</pubDate></item>
	</feed></rss>`
	// A re-dated to 00:10 (publisher bumped/edited it).
	feed2 := `<rss version="2.0"><feed>
		<item><title>A</title><guid>a</guid><pubDate>Mon, 01 Jan 2024 00:10:00 GMT</pubDate></item>
	</feed></rss>`
	// A still re-dated, plus a genuinely-new B dated BETWEEN the old (00:00) and
	// bumped (00:10) watermark.
	feed3 := `<rss version="2.0"><feed>
		<item><title>A</title><guid>a</guid><pubDate>Mon, 01 Jan 2024 00:10:00 GMT</pubDate></item>
		<item><title>B</title><guid>b</guid><pubDate>Mon, 01 Jan 2024 00:05:00 GMT</pubDate></item>
	</feed></rss>`

	current := feed1
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Write([]byte(current))
	}))
	defer srv.Close()

	ch := &Feed{Title: "T"}

	if got := fetchOnce(t, ch, srv); len(got) != 1 {
		t.Fatalf("fetch1: got %d, want 1", len(got))
	}
	current = feed2
	if got := fetchOnce(t, ch, srv); len(got) != 0 {
		t.Fatalf("fetch2: got %d, want 0 (re-dated A is a dup)", len(got))
	}
	current = feed3
	if got := fetchOnce(t, ch, srv); len(got) != 1 {
		t.Errorf("fetch3: got %d, want 1 — B at 00:05 dropped because a re-dated dup poisoned the watermark", len(got))
	}
}

// gateBackend makes the asset put block on a per-call
// release, so a test can drive exactly how many uploads run concurrently and
// assert the observed peak never exceeds the semaphore cap. Deterministic: no
// sleeps — the test releases jobs one at a time and watches arrivals.
type gateBackend struct {
	*engine.Store
	mu      sync.Mutex
	cur     int
	max     int
	arrived chan struct{} // one send per AssetPut entry
	release chan struct{} // one receive unblocks one AssetPut
}

func (g *gateBackend) put(ctx context.Context, key string, r io.Reader) error {
	g.mu.Lock()
	g.cur++
	if g.cur > g.max {
		g.max = g.cur
	}
	g.mu.Unlock()
	g.arrived <- struct{}{}
	<-g.release
	g.mu.Lock()
	g.cur--
	g.mu.Unlock()
	return g.AssetPut(ctx, key, r)
}

// ctxGateBackend blocks the asset put until released OR the passed ctx is cancelled,
// so a test can prove WHICH context the singleflight body runs under: cancelling
// the body's ctx aborts the store, cancelling an unrelated caller's ctx does not.
// (A store that honoured ctx in AssetPut would abort the same way; this
// models one.)
type ctxGateBackend struct {
	*engine.Store
	arrived chan struct{} // buffered; one send per AssetPut entry
	release chan struct{} // buffered; one receive unblocks the store
	stored  chan struct{} // signalled after a real (non-aborted) AssetPut
}

func (g *ctxGateBackend) put(ctx context.Context, key string, r io.Reader) error {
	g.arrived <- struct{}{}
	select {
	case <-g.release:
		err := g.AssetPut(ctx, key, r)
		if err == nil {
			g.stored <- struct{}{}
		}
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// A shared asset's singleflight body runs under the run ctx (a.baseCtx), NOT the
// leader feed's caller ctx: cancelling the LEADER caller must not fail a FOLLOWER
// feed coalescing on the same bytes. Regression for the cross-feed cancellation
// bug — pre-fix the body ran under the leader's per-feed ctx and broadcast its
// context.Canceled to every waiter.
func TestUploadCacheRefLeaderCancelDoesNotPoisonFollower(t *testing.T) {
	gate := &ctxGateBackend{
		Store:   tempStore(t),
		arrived: make(chan struct{}, 4),
		release: make(chan struct{}, 1),
		stored:  make(chan struct{}, 1),
	}
	af := testAssetFetcherPut(gate.Store, gate.put, 1<<20, "", 4) // baseCtx defaults to Background (the run ctx)
	cacheDir := t.TempDir()
	writeCacheFile(t, cacheDir, "shared.jpg", jpegBytes)

	leaderCtx, cancelLeader := context.WithCancel(context.Background())
	leaderDone := make(chan struct{})
	go func() {
		_, _ = af.UploadCacheRef(leaderCtx, cacheDir, "shared.jpg") // leader; may bail on cancel
		close(leaderDone)
	}()
	<-gate.arrived // leader is in-flight, blocked at AssetPut(baseCtx)

	followerRes := make(chan error, 1)
	go func() {
		_, err := af.UploadCacheRef(context.Background(), cacheDir, "shared.jpg") // follower, healthy ctx
		followerRes <- err
	}()

	cancelLeader()             // the leader feed cancels mid-flight
	gate.release <- struct{}{} // the body (under baseCtx) proceeds and stores once
	select {
	case <-gate.stored:
	case <-time.After(2 * time.Second):
		t.Fatal("body did not store under the run ctx — leader cancel aborted the shared upload")
	}

	if err := <-followerRes; err != nil {
		t.Fatalf("follower feed poisoned by the leader's cancel: %v", err)
	}
	<-leaderDone
	select { // coalesced: no second AssetPut arrival
	case <-gate.arrived:
		t.Error("asset uploaded more than once (singleflight did not coalesce)")
	default:
	}
}

// A follower coalescing on an in-flight shared upload honours its OWN ctx: when
// its feed cancels it returns promptly (DoChan caller-select) without waiting on
// the leader — and never held a worker slot. Covers the slot-pinning fix.
func TestUploadCacheRefFollowerBailsOnOwnCtx(t *testing.T) {
	gate := &gateBackend{
		Store:   tempStore(t),
		arrived: make(chan struct{}, 4),
		release: make(chan struct{}),
	}
	af := testAssetFetcherPut(gate.Store, gate.put, 1<<20, "", 4)
	cacheDir := t.TempDir()
	writeCacheFile(t, cacheDir, "shared.jpg", jpegBytes)

	leaderDone := make(chan struct{})
	go func() {
		if _, err := af.UploadCacheRef(context.Background(), cacheDir, "shared.jpg"); err != nil {
			t.Errorf("leader failed: %v", err)
		}
		close(leaderDone)
	}()
	<-gate.arrived // leader blocked at the gate

	followerCtx, cancelFollower := context.WithCancel(context.Background())
	followerRes := make(chan error, 1)
	go func() {
		_, err := af.UploadCacheRef(followerCtx, cacheDir, "shared.jpg")
		followerRes <- err
	}()
	cancelFollower() // the follower's feed cancels; it must not wait for the leader
	select {
	case err := <-followerRes:
		// Identity, not errors.Is: the follower must bail on its OWN ctx and
		// return context.Canceled bare. The leader's failure path wraps, so
		// errors.Is would accept exactly the outcome this test rules out.
		//nolint:errorlint // deliberate identity check
		if err != context.Canceled {
			t.Fatalf("follower err = %v, want context.Canceled (bailed on own ctx)", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("follower blocked on the leader instead of honouring its own ctx")
	}
	gate.release <- struct{}{} // let the leader finish
	<-leaderDone
}

// testAssetFetcher builds an assetFetcher wired the way FetchCmd.fetch does: a
// run/shutdown baseCtx and a worker pool of the given size (cap >= 1), which the
// singleflight leader job holds. Tests that drive uploadAssets construct the
// fetcher through this so the pool/ctx live where production puts them.
func testAssetFetcher(be *engine.Store, maxKB int, procCmd string, workers int) *assetFetcher {
	a := newAssetFetcher(be, maxKB, procCmd)
	a.sem = make(chan struct{}, max(1, workers))
	return a
}

// testAssetFetcherPut is testAssetFetcher with the asset put replaced: the
// seam the blocking and failing fakes plug into.
func testAssetFetcherPut(st *engine.Store, put func(context.Context, string, io.Reader) error, maxKB int, procCmd string, workers int) *assetFetcher {
	a := testAssetFetcher(st, maxKB, procCmd, workers)
	a.put = put
	return a
}

// assetItems builds n items each referencing a distinct cache file (distinct
// bytes ⇒ distinct source hash ⇒ no seen/existence dedup), plus the cache dir.
func assetItems(t *testing.T, n int) (string, []*Item) {
	t.Helper()
	cacheDir := t.TempDir()
	items := make([]*Item, n)
	for k := range n {
		name := fmt.Sprintf("a%d.jpg", k)
		writeCacheFile(t, cacheDir, name, fmt.Sprintf("BYTES-%d", k))
		items[k] = producedItem(fmt.Sprintf(`<p><img src="#/%s"></p>`, name))
	}
	return cacheDir, items
}

func TestUploadAssetsConcurrencyBound(t *testing.T) {
	const limit, n = 2, 3
	gate := &gateBackend{
		Store:   tempStore(t),
		arrived: make(chan struct{}),
		release: make(chan struct{}),
	}
	cacheDir, items := assetItems(t, n)
	run := &fetchRun{
		assets:   testAssetFetcherPut(gate.Store, gate.put, 1<<20, "", limit),
		cacheDir: cacheDir,
	}

	done := make(chan error, 1)
	go func() { done <- run.uploadAssets(context.Background(), &Feed{}, items) }()

	// Exactly `limit` jobs reach AssetPut and block.
	for range limit {
		<-gate.arrived
	}
	// Release one → frees a slot → the (limit+1)-th job now arrives. Proves the
	// cap both holds (only `limit` arrived first) and makes progress.
	gate.release <- struct{}{}
	<-gate.arrived
	// Release the rest.
	for range n - 1 {
		gate.release <- struct{}{}
	}
	if err := <-done; err != nil {
		t.Fatalf("uploadAssets: %v", err)
	}
	if gate.max > limit {
		t.Errorf("peak concurrency = %d, want <= %d", gate.max, limit)
	}
	for k, it := range items {
		if strings.Contains(it.Content, "#/") {
			t.Errorf("item %d not rewritten: %q", k, it.Content)
		}
		if !strings.Contains(it.Content, "assets/") {
			t.Errorf("item %d missing assets/ key: %q", k, it.Content)
		}
	}
}

func TestUploadAssetsRewritesAndSkipsMarkerless(t *testing.T) {
	be := tempStore(t)
	cacheDir, marked := assetItems(t, 2)
	plain := &Item{Content: `<p>no markers, cost #1</p>`}
	items := marked
	items = append(items, plain)
	run := &fetchRun{
		assets:   testAssetFetcher(be, 1<<20, "", 4),
		cacheDir: cacheDir,
	}
	if err := run.uploadAssets(context.Background(), &Feed{}, items); err != nil {
		t.Fatalf("uploadAssets: %v", err)
	}
	for k := range 2 {
		if !strings.Contains(items[k].Content, "assets/") {
			t.Errorf("marked item %d not rewritten: %q", k, items[k].Content)
		}
	}
	if plain.Content != `<p>no markers, cost #1</p>` {
		t.Errorf("marker-less item mutated: %q", plain.Content)
	}
}

func TestUploadAssetsFailsFeedOnUploadError(t *testing.T) {
	st := tempStore(t)
	cacheDir, items := assetItems(t, 2)
	run := &fetchRun{
		assets:   testAssetFetcherPut(st, failMidWritePut(2), 1<<20, "", 4),
		cacheDir: cacheDir,
	}
	if err := run.uploadAssets(context.Background(), &Feed{}, items); err == nil {
		t.Fatal("expected uploadAssets to fail the feed, got nil")
	}
}

// assetStubItems is the per-call result of the "test-asset-stub" ingest strategy; a
// test sets it before driving fetchURL. Registered once below.
var assetStubItems []*mod.RawItem

func init() {
	ingest.Register("test-asset-stub", func(_ context.Context, _ *http.Client, _ []byte, req ingest.Request) (ingest.Result, error) {
		// A real ingest strategy hands each fetch its own items, and the pipeline
		// rewrites an item's content in place: a shared pointer let one feed's
		// upload step strip another feed's markers (and raced under -race).
		items := make([]*mod.RawItem, len(assetStubItems))
		for i, it := range assetStubItems {
			c := *it
			// The stub stands in for an external command, whose items own
			// their markers when it is handed the asset dir (D201).
			if req.AssetDir != "" {
				c.AdoptMarkers()
			}
			items[i] = &c
		}
		return ingest.Result{Items: items}, nil
	})
}

// TestFetchDoesNotReconvertAlreadySeenArticleAsset reproduces the user's report
// — "article assets are processed even when already seen / converted every fetch."
// It drives two full fetchURL cycles over the SAME feed (dedup state carried on
// ch and its window, D92), each with a fresh assetFetcher against ONE persistent store, exactly as
// production does (a new fetcher per run, one durable backend). The marker-bearing
// item is new in cycle 1 (asset converted once) and an already-seen duplicate in
// cycle 2 (deduped before the pipeline, so never re-converted). asset-process must
// run exactly once across both fetches.
func TestFetchDoesNotReconvertAlreadySeenArticleAsset(t *testing.T) {
	proc, processRuns := procCounter(t)

	cacheDir := t.TempDir()
	writeCacheFile(t, cacheDir, "shared.jpg", jpegBytes)
	pub := time.Unix(1700000000, 0)
	assetStubItems = []*mod.RawItem{
		{GUID: 42, Title: "msg", Link: "https://tg/42", Published: &pub,
			Content: `<p><img src="#/shared.jpg"></p>`},
	}

	be := tempStore(t) // one persistent store across both cycles
	ch := &Feed{Title: "tg", URL: "irrelevant://value"}
	buf := make([]byte, 1<<20)
	const fetchedAt int64 = 4_102_444_800

	fetchCycle := func() []*Item {
		run := &fetchRun{
			fetchedAt: fetchedAt,
			assets:    testAssetFetcher(be, 1<<20, proc, 4), // fresh fetcher per run
			cacheDir:  cacheDir,
			seen:      windowPool(ch),
		}
		items, err := ch.fetchURL(context.Background(), run, buf, nil, "#test-asset-stub")
		if err != nil {
			t.Fatalf("fetch: %v", err)
		}
		keepWindow(t, ch)
		return items
	}

	first := fetchCycle()
	if len(first) != 1 {
		t.Fatalf("cycle 1: got %d new items, want 1", len(first))
	}
	// The full fetchURL path records the uploaded key as the record's own (D3;
	// the procCounter command is a pass-through, so the key hashes the source).
	jpegKey := contentHashKey(".jpg", sha256.Sum256([]byte(jpegBytes)))
	if !slices.Equal(ch.ownKeys, []string{jpegKey}) {
		t.Errorf("cycle 1 ownKeys = %v, want [%s]", ch.ownKeys, jpegKey)
	}
	second := fetchCycle()
	if len(second) != 0 {
		t.Fatalf("cycle 2: got %d new items, want 0 (article already seen)", len(second))
	}
	if len(ch.ownKeys) != 0 {
		t.Errorf("cycle 2 ownKeys = %v, want none (no new item, nothing uploaded)", ch.ownKeys)
	}

	if n := processRuns(); n != 1 {
		t.Errorf("asset-process ran %d times across two fetches of one article, want 1", n)
	}
}

// TestUploadAssetsProcessesSharedAssetOnce pins the within-run dedup guarantee
// under the parallel upload path: when several of a feed's articles reference
// the SAME asset (identical bytes ⇒ identical source hash), the asset-process
// command must run exactly once across the whole fetch, not once per article.
// The serial path always hit the memo/store-existence check; the parallel path
// must not regress that into N concurrent transcodes of one already-seen asset.
func TestUploadAssetsProcessesSharedAssetOnce(t *testing.T) {
	const n = 6
	proc, processRuns := procCounter(t)

	// One cache file, n items all referencing it ⇒ one source hash, n markers.
	cacheDir := t.TempDir()
	writeCacheFile(t, cacheDir, "shared.jpg", jpegBytes)
	items := make([]*Item, n)
	for k := range items {
		items[k] = producedItem(`<p><img src="#/shared.jpg"></p>`)
	}

	ch := &Feed{}
	run := &fetchRun{
		assets:   testAssetFetcher(tempStore(t), 1<<20, proc, n), // all items run concurrently
		cacheDir: cacheDir,
	}
	if err := run.uploadAssets(context.Background(), ch, items); err != nil {
		t.Fatalf("uploadAssets: %v", err)
	}

	if n := processRuns(); n != 1 {
		t.Errorf("asset-process ran %d times for one shared asset, want 1", n)
	}
	// One stored object ⇒ one own key, however many concurrent markers raced.
	if want := []string{contentHashKey(".jpg", sha256.Sum256([]byte(jpegBytes)))}; !slices.Equal(ch.ownKeys, want) {
		t.Errorf("ownKeys = %v, want %v (one key for one stored object)", ch.ownKeys, want)
	}
	for k, it := range items {
		if !strings.Contains(it.Content, "assets/") {
			t.Errorf("item %d not rewritten: %q", k, it.Content)
		}
	}
}

// A corrupt asset (errCorruptAsset from UploadCacheRef) must not fail the feed:
// the marker is declined — the article publishes without working media — and
// the run counts it for the cycle-level warning.
func TestRewriteItemAssetsDeclinesCorrupt(t *testing.T) {
	cacheDir := t.TempDir()
	writeCacheFile(t, cacheDir, "clip.mp4", "NOT-A-REAL-MP4")
	af := testAssetFetcher(tempStore(t), 1024, "", 1)
	af.peek = strings.Fields(fakePeek(t, `{"mimetype":"application/octet-stream","extension":"","supported":false}`))
	run := &fetchRun{assets: af, cacheDir: cacheDir}

	item := producedItem(`<p><video src="#/clip.mp4"></video></p>`)
	var owned []string
	if err := run.rewriteItemAssets(context.Background(), item, func(k, _ string) { owned = append(owned, k) }); err != nil {
		t.Fatalf("rewriteItemAssets: %v (corrupt must decline, not fail the feed)", err)
	}
	if !strings.Contains(item.Content, `src="#/clip.mp4"`) {
		t.Errorf("marker rewritten despite corrupt source: %s", item.Content)
	}
	if len(owned) != 0 {
		t.Errorf("a declined marker recorded own keys %v", owned)
	}
}

// Own keys (D3): a feed's own keys are the keys its upload step produced, each
// once — a marker repeated across items adds nothing — and a later run whose
// assets already sit in the store still owns them (claimed through the
// existence check): the feed's write session gates on them all the same. The
// fan-out charges no AssetBytes either way; the write session does.
func TestUploadAssetsRecordsOwnKeysOnce(t *testing.T) {
	be := tempStore(t)
	cacheDir := t.TempDir()
	writeCacheFile(t, cacheDir, "a.jpg", "AAAA")
	writeCacheFile(t, cacheDir, "b.jpg", "BBBBBBBB")
	want := slices.Sorted(slices.Values([]string{
		contentHashKey(".jpg", sha256.Sum256([]byte("AAAA"))),
		contentHashKey(".jpg", sha256.Sum256([]byte("BBBBBBBB"))),
	}))
	items := []*Item{
		producedItem(`<p><img src="#/a.jpg"></p>`),
		producedItem(`<p><img src="#/b.jpg"><img src="#/a.jpg"></p>`), // a.jpg repeated
	}
	ch := &Feed{}
	run := &fetchRun{assets: testAssetFetcher(be, 1<<20, "", 4), cacheDir: cacheDir}
	if err := run.uploadAssets(context.Background(), ch, items); err != nil {
		t.Fatalf("uploadAssets: %v", err)
	}
	if !slices.Equal(ch.ownKeys, want) || ch.AssetBytes != 0 {
		t.Fatalf("ownKeys = %v, AssetBytes = %d; want %v and no charge", ch.ownKeys, ch.AssetBytes, want)
	}

	// Fresh fetcher (no memo), same store: both keys dedup on the existence
	// check, and are still this feed's own.
	ch2 := &Feed{}
	run2 := &fetchRun{assets: testAssetFetcher(be, 1<<20, "", 4), cacheDir: cacheDir}
	items2 := []*Item{producedItem(`<p><img src="#/a.jpg"><img src="#/b.jpg"></p>`)}
	if err := run2.uploadAssets(context.Background(), ch2, items2); err != nil {
		t.Fatalf("uploadAssets 2: %v", err)
	}
	if !slices.Equal(ch2.ownKeys, want) {
		t.Fatalf("ownKeys on the dedup-hit run = %v, want %v", ch2.ownKeys, want)
	}
}

// The run-global fetcher is shared across feeds; when several feeds' fetches
// reference the SAME asset concurrently, the singleflight leader uploads it
// once and every feed records it as its own: each record's articles reference
// it, so each record's write gates on it.
func TestUploadAssetsSharedAcrossFeedsIsOwnedByEach(t *testing.T) {
	const feeds = 4
	cacheDir := t.TempDir()
	writeCacheFile(t, cacheDir, "shared.jpg", jpegBytes)
	run := &fetchRun{assets: testAssetFetcher(tempStore(t), 1<<20, "", feeds), cacheDir: cacheDir}

	chs := make([]*Feed, feeds)
	errs := make([]error, feeds)
	var wg sync.WaitGroup
	for k := range chs {
		chs[k] = &Feed{}
		wg.Go(func() {
			items := []*Item{producedItem(`<p><img src="#/shared.jpg"></p>`)}
			errs[k] = run.uploadAssets(context.Background(), chs[k], items)
		})
	}
	wg.Wait()

	want := []string{contentHashKey(".jpg", sha256.Sum256([]byte(jpegBytes)))}
	for k, ch := range chs {
		if errs[k] != nil {
			t.Fatalf("uploadAssets[%d]: %v", k, errs[k])
		}
		if !slices.Equal(ch.ownKeys, want) {
			t.Errorf("feed %d ownKeys = %v, want %v", k, ch.ownKeys, want)
		}
	}
}

// failAfterNPutsBackend lets okPuts AssetPuts through to the inner backend,
// then fails every subsequent one.
type failAfterNPutsBackend struct {
	*engine.Store
	mu     sync.Mutex
	okPuts int
}

func (f *failAfterNPutsBackend) put(ctx context.Context, key string, r io.Reader) error {
	f.mu.Lock()
	ok := f.okPuts > 0
	if ok {
		f.okPuts--
	}
	f.mu.Unlock()
	if !ok {
		return io.ErrUnexpectedEOF
	}
	return f.AssetPut(ctx, key, r)
}

// D90: the upload step records the cache files its keys came from, under the
// same rule as ownKeys (every upload succeeded), so the cycle end can remove
// them once the record is committed.
func TestUploadAssetsRecordsOwnSourcesOnce(t *testing.T) {
	be := tempStore(t)
	cacheDir := t.TempDir()
	writeCacheFile(t, cacheDir, "a.jpg", "AAAA")
	writeCacheFile(t, cacheDir, "b.jpg", "BBBBBBBB")
	items := []*Item{
		producedItem(`<p><img src="#/a.jpg"></p>`),
		producedItem(`<p><img src="#/b.jpg"><img src="#/a.jpg"></p>`), // a.jpg repeated
	}
	ch := &Feed{}
	run := &fetchRun{assets: testAssetFetcher(be, 1<<20, "", 4), cacheDir: cacheDir}
	if err := run.uploadAssets(context.Background(), ch, items); err != nil {
		t.Fatalf("uploadAssets: %v", err)
	}
	want := []string{filepath.Join(cacheDir, "a.jpg"), filepath.Join(cacheDir, "b.jpg")}
	if !slices.Equal(ch.ownSources, want) {
		t.Fatalf("ownSources = %v, want %v", ch.ownSources, want)
	}
	// Recording is not removing: the fan-out may still need the file.
	for _, p := range want {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("source %s gone after upload: %v", p, err)
		}
	}
}

// A declined marker (an ordinary in-page anchor; a corrupt-media decline takes
// the same path) rewrote nothing and consumed nothing (D90).
func TestUploadAssetsDeclinedMarkersAreNotOwnSources(t *testing.T) {
	be := tempStore(t)
	cacheDir := t.TempDir()
	writeCacheFile(t, cacheDir, "a.jpg", "AAAA")
	items := []*Item{producedItem(`<p><a href="#top">top</a><img src="#/a.jpg"></p>`)}
	ch := &Feed{}
	run := &fetchRun{assets: testAssetFetcher(be, 1<<20, "", 4), cacheDir: cacheDir}
	if err := run.uploadAssets(context.Background(), ch, items); err != nil {
		t.Fatalf("uploadAssets: %v", err)
	}
	if want := []string{filepath.Join(cacheDir, "a.jpg")}; !slices.Equal(ch.ownSources, want) {
		t.Fatalf("ownSources = %v, want %v", ch.ownSources, want)
	}
}

// A batch that fails mid-way fails the feed and records no own keys: its
// record carries no items, so nothing is gated and nothing is charged. The
// Puts that did complete are content-addressed: the retry next fetch claims
// them through the existence check.
func TestUploadAssetsFailureRecordsNoOwnKeys(t *testing.T) {
	be := &failAfterNPutsBackend{Store: tempStore(t), okPuts: 1}
	cacheDir := t.TempDir()
	writeCacheFile(t, cacheDir, "a.jpg", "AAAA")     // 4 bytes — first Put, succeeds
	writeCacheFile(t, cacheDir, "b.jpg", "BBBBBBBB") // second Put, fails
	// One item, two markers: RewriteAttrs uploads sequentially in document
	// order, so the success/failure split is deterministic.
	items := []*Item{producedItem(`<p><img src="#/a.jpg"><img src="#/b.jpg"></p>`)}
	ch := &Feed{}
	run := &fetchRun{assets: testAssetFetcherPut(be.Store, be.put, 1<<20, "", 1), cacheDir: cacheDir}
	if err := run.uploadAssets(context.Background(), ch, items); err == nil {
		t.Fatal("expected uploadAssets to fail on the second Put")
	}
	if ch.ownKeys != nil || ch.ownSources != nil || ch.AssetBytes != 0 {
		t.Fatalf("ownKeys = %v, ownSources = %v, AssetBytes = %d; want none and no charge", ch.ownKeys, ch.ownSources, ch.AssetBytes)
	}
}

// A partial parse (malformed mid-feed element) must not advance the watermark
// or store validators: a first-subscribe truncation would otherwise raise wm
// past the never-ingested older backlog and 304/watermark-skip it forever. The
// prefix items still ingest and enter the window, so the forced refetch dedups them
// and ingests exactly the remainder once.
func TestPartialFetchPreservesWatermarkAndRefetchesRemainder(t *testing.T) {
	const malformed = `<rss version="2.0"><channel>
    <item><guid>a</guid><title>A</title><pubDate>Wed, 01 May 2024 00:00:00 GMT</pubDate></item>
    <item><guid>b</guid><title>bad ]]> bytes</title><pubDate>Fri, 01 Mar 2024 00:00:00 GMT</pubDate></item>
    <item><guid>c</guid><title>C</title><pubDate>Mon, 01 Jan 2024 00:00:00 GMT</pubDate></item>
  </channel></rss>`
	const fixed = `<rss version="2.0"><channel>
    <item><guid>a</guid><title>A</title><pubDate>Wed, 01 May 2024 00:00:00 GMT</pubDate></item>
    <item><guid>b</guid><title>B</title><pubDate>Fri, 01 Mar 2024 00:00:00 GMT</pubDate></item>
    <item><guid>c</guid><title>C</title><pubDate>Mon, 01 Jan 2024 00:00:00 GMT</pubDate></item>
  </channel></rss>`
	var body atomic.Value
	body.Store(malformed)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("ETag", `"v1"`)
		fmt.Fprint(w, body.Load().(string))
	}))
	defer srv.Close()

	ch := &Feed{Title: "T"}
	items := fetchOnce(t, ch, srv)
	if len(items) != 1 || items[0].Title != "A" {
		t.Fatalf("partial fetch: got %d items, want the 1-item prefix [A]", len(items))
	}
	if ch.Watermark != 0 {
		t.Errorf("Watermark = %d, want 0 (preserved on a partial parse)", ch.Watermark)
	}
	if ch.ETag != "" || ch.LastModified != "" {
		t.Errorf("validators = (%q, %q), want empty after a partial parse", ch.ETag, ch.LastModified)
	}

	body.Store(fixed)
	items = fetchOnce(t, ch, srv)
	var titles []string
	for _, it := range items {
		titles = append(titles, it.Title)
	}
	if !slices.Equal(titles, []string{"B", "C"}) {
		t.Fatalf("refetch ingested %v, want exactly the remainder [B C] (A deduped)", titles)
	}
	if ch.Watermark == 0 {
		t.Error("Watermark still 0 after a complete fetch, want advanced")
	}
	if ch.ETag != `"v1"` {
		t.Errorf("ETag = %q, want stored after a complete parse", ch.ETag)
	}

	if items = fetchOnce(t, ch, srv); len(items) != 0 {
		t.Fatalf("third fetch ingested %d items, want 0 (all deduped)", len(items))
	}
}

// The secret-scope grant composes like the ingest axis: the first non-empty
// list wins (feed > recipe > default); all empty resolves to nil — no secrets,
// the fail-closed default.
func TestResolveSecretsFirstNonEmptyWins(t *testing.T) {
	if got := resolveSecrets(nil, nil, nil); got != nil {
		t.Errorf("all empty = %v, want nil", got)
	}
	if got := resolveSecrets(nil, []string{"r"}, []string{"d"}); !slices.Equal(got, []string{"r"}) {
		t.Errorf("recipe level = %v, want [r]", got)
	}
	if got := resolveSecrets([]string{"f"}, []string{"r"}, []string{"d"}); !slices.Equal(got, []string{"f"}) {
		t.Errorf("feed level = %v, want [f]", got)
	}
	if got := resolveSecrets(nil, nil, []string{"d"}); !slices.Equal(got, []string{"d"}) {
		t.Errorf("default level = %v, want [d]", got)
	}
}

// SEC5 end-to-end: an external pipe step sees a secret var only when its feed's
// resolved grant (feed > recipe > default) names the scope; an ungranted feed
// running the very same command sees only the ambient value.
func TestFeedFetchSecretScopeGrant(t *testing.T) {
	t.Setenv("SRR_TEST_SCOPED", "ambient")
	t.Cleanup(func() { mod.SetSecrets(nil) })
	mod.SetSecrets(map[string]map[string]string{"tg": {"SRR_TEST_SCOPED": "granted"}})

	run := func(recipe Recipe, feedSecrets []string) string {
		t.Helper()
		out := t.TempDir() + "/v.txt"
		recipe.Pipe = []string{fmt.Sprintf(`printf '%%s' "$SRR_TEST_SCOPED" > %s; cat`, out)}
		r := &fetchRun{
			fetchedAt: 4_102_444_800,
			recipes: map[string]Recipe{
				defaultRecipeName: {Ingest: "#test-stub"},
				"r":               recipe,
			},
		}
		ch := &Feed{Title: "T", URL: "irrelevant://value", Recipe: "r", Secrets: feedSecrets}
		ch.Fetch(context.Background(), r, make([]byte, 1<<20))
		if ch.FetchError != "" {
			t.Fatalf("FetchError = %q, want empty", ch.FetchError)
		}
		data, err := os.ReadFile(out)
		if err != nil {
			t.Fatalf("read scoped var: %v", err)
		}
		return string(data)
	}

	if got := run(Recipe{Secrets: []string{"tg"}}, nil); got != "granted" {
		t.Errorf("recipe-granted scope: pipe saw %q, want %q", got, "granted")
	}
	if got := run(Recipe{}, []string{"tg"}); got != "granted" {
		t.Errorf("feed-granted scope: pipe saw %q, want %q", got, "granted")
	}
	if got := run(Recipe{}, nil); got != "ambient" {
		t.Errorf("ungranted feed: pipe saw %q, want ambient %q", got, "ambient")
	}
}

// grantSecrets (feed.go) is the SECOND, hand-written copy of the grant above —
// the one the PROBE surfaces use (renderPreview, POST /api/resolve,
// drr_resolve_feed), where Feed.Fetch inlines the same steps because it already
// holds the resolved recipes. Both must resolve the same axis, and neither can
// report its own failure: the grant is fail-CLOSED, so an unstamped ctx merges
// nothing and a wrongly-widened one merges everything, with no error either way.
// This pins the resolution itself by asking mod.SubprocessEnv what the
// subprocess WOULD see; the three surface tests (TestRenderPreviewSecretScopeGrant,
// TestResolveSecretScopeGrant, TestMCPResolveFeedSecretScopeGrant) pin that each
// call site actually reaches it.
func TestGrantSecretsResolvesRecipeAxis(t *testing.T) {
	t.Setenv("SRR_TEST_SCOPED", "ambient")
	t.Cleanup(func() { mod.SetSecrets(nil) })
	mod.SetSecrets(map[string]map[string]string{
		"tg":  {"SRR_TEST_SCOPED": "granted"},
		"def": {"SRR_TEST_SCOPED": "from-default"},
	})

	// What the merged environment would hand an external command: the granted
	// scope's value wins over the ambient one, and no grant leaves it ambient.
	saw := func(recipes map[string]Recipe, name string, override []string) string {
		t.Helper()
		for _, kv := range mod.SubprocessEnv(grantSecrets(context.Background(), recipes, name, override)) {
			if v, ok := strings.CutPrefix(kv, "SRR_TEST_SCOPED="); ok {
				return v
			}
		}
		t.Fatal("SRR_TEST_SCOPED absent from the merged environment")
		return ""
	}

	granting := map[string]Recipe{
		defaultRecipeName: {Secrets: []string{"def"}},
		"r":               {Secrets: []string{"tg"}},
		"plain":           {},
	}
	if got := saw(granting, "plain", []string{"tg"}); got != "granted" {
		t.Errorf("override grant = %q, want %q (the feed axis wins)", got, "granted")
	}
	if got := saw(granting, "r", nil); got != "granted" {
		t.Errorf("recipe grant = %q, want %q", got, "granted")
	}
	if got := saw(granting, "plain", nil); got != "from-default" {
		t.Errorf("default-recipe grant = %q, want %q", got, "from-default")
	}

	// Nothing granted anywhere ⇒ NO secrets. An unknown recipe name resolves to
	// `default`, which grants nothing here either.
	bare := map[string]Recipe{defaultRecipeName: {}, "plain": {}}
	if got := saw(bare, "plain", nil); got != "ambient" {
		t.Errorf("ungranted = %q, want the ambient %q (fail-closed)", got, "ambient")
	}
	if got := saw(bare, "no-such-recipe", nil); got != "ambient" {
		t.Errorf("unknown recipe = %q, want the ambient %q", got, "ambient")
	}
}

// D172: a #readability page that cannot be read leaves the feed's text in the
// stored article; a page that reads replaces it.
func TestFetchReadabilityKeepsFeedTextOnBlockedPage(t *testing.T) {
	db, _ := setupTestDB(t)
	allowLoopback(t)
	pages := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/blocked" {
			http.Error(w, "no", http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		fmt.Fprint(w, `<html><head><title>Fine</title></head><body><article><h1>Fine</h1>`+
			strings.Repeat(`<p>This is a substantial paragraph of the article, long enough to be kept as the page's main text by the extractor.</p>`, 6)+
			`</article></body></html>`)
	}))
	t.Cleanup(pages.Close)
	item := func(slug string) string {
		return `<item><title>Post ` + slug + `</title><link>` + pages.URL + `/` + slug + `</link><guid>` + pages.URL + `/` + slug +
			`</guid><pubDate>Tue, 21 Oct 2025 10:00:00 GMT</pubDate><description>&lt;p&gt;Feed text ` + slug + `&lt;/p&gt;</description></item>`
	}
	feeds := newAIFeeds(t)
	feeds.set("/f", rssOf(item("blocked"), item("fine")))
	f := &Feed{Title: "F", URL: feeds.url("/f"), Pipe: []string{"#readability", "#default"}}
	seedFeed(t, db, f)

	runAICycle(t)

	got := articlesByFeed(t)[f.id]
	blocked, fine := got[pages.URL+"/blocked"], got[pages.URL+"/fine"]
	if !strings.Contains(blocked.Content, "Feed text blocked") {
		t.Errorf("blocked post: content %q; want the feed's text", blocked.Content)
	}
	if strings.Contains(fine.Content, "Feed text") {
		t.Errorf("readable post: content %q; want the page's text", fine.Content)
	}
}
