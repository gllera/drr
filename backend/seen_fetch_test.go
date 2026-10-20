package main

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"drr/ingest"
	"drr/mod"
)

// fetchWithPool runs one fetchURL cycle threading a shared seenPool and a store
// dedup-days default, then applies the feed's record to the pool at `day` as
// its write session applies it to the seen rows (D75, D92): each stamp
// (StampSeen), then the window (SetSeenWindow; a fetch that produced none keeps
// the last). It deliberately does NOT evict (age and cap eviction are the
// engine's, pinned by its own tests), so a row survives regardless of `day`
// and the cross-fetch dedup is unambiguous.
func fetchWithPool(t *testing.T, ch *Feed, srv *httptest.Server, pool *seenPool, storeDedupDays int, day uint16) []*Item {
	t.Helper()
	buf := make([]byte, 1<<20)
	ch.URL = srv.URL
	ch.ETag, ch.LastModified = "", ""
	const fetchedAt int64 = 4_102_444_800 // 2100-01-01, past every fixture pubDate
	run := &fetchRun{
		client:    srv.Client(),
		fetchedAt: fetchedAt,
		seen:      pool,
		dedupDays: storeDedupDays,
	}
	items, err := ch.fetchURL(context.Background(), run, buf, mod.New(), nil, ingest.Select("", ""))
	if err != nil {
		t.Fatalf("fetch: %v", err)
	}
	for _, h := range ch.seenStamps {
		pool.stamp(ch.id, h, day)
	}
	if len(ch.seenWindow) > 0 {
		pool.setWindow(ch.id, ch.seenWindow, day)
	}
	return items
}

// T1 — the reported re-promotion bug. A feed re-publishes an old item with a
// fresh pubDate but a stable GUID after that GUID has left the feed's window
// (D92): only the pool's unflagged row remembers it, and it must suppress it. Three fetches on one feed:
//
//	X{guid=x,pub=Jan01} → 1 ; Y{guid=y,pub=Jan02} (X gone) → 1 ;
//	X{guid=x,pub=Jan03} (re-promoted, fresh date, X back) → 0.
func TestFetchSeenPoolSuppressesRepromotion(t *testing.T) {
	itemX := func(day string) string {
		return fmt.Sprintf(`<item><title>Offer</title><guid>x</guid><pubDate>%s 00:00:00 GMT</pubDate></item>`, day)
	}
	itemY := `<item><title>News</title><guid>y</guid><pubDate>Tue, 02 Jan 2024 00:00:00 GMT</pubDate></item>`

	var current string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, `<rss version="2.0"><feed>%s</feed></rss>`, current)
	}))
	defer srv.Close()

	pool := newSeenPool()
	ch := &Feed{Title: "T"}

	current = itemX("Mon, 01 Jan 2024")
	if got := fetchWithPool(t, ch, srv, pool, 30, 100); len(got) != 1 {
		t.Fatalf("fetch1: got %d, want 1 (X is new)", len(got))
	}
	current = itemY
	if got := fetchWithPool(t, ch, srv, pool, 30, 100); len(got) != 1 {
		t.Fatalf("fetch2: got %d, want 1 (Y is new; X absent)", len(got))
	}
	current = itemX("Wed, 03 Jan 2024") // re-promoted: fresh date, stable guid, X back
	if got := fetchWithPool(t, ch, srv, pool, 30, 100); len(got) != 0 {
		t.Errorf("fetch3: got %d, want 0 (pool remembers x; re-promotion suppressed)", len(got))
	}
}

// End-to-end through the real runFetch cycle. Each fetchLoop call opens the
// store afresh, so dedup state survives ONLY through what the feed sessions
// persisted — this exercises the full load → fan-out → merge → commit (stamp,
// evict) → reload chain, not just fetchURL. The re-promotion that duplicates
// today (cycle 3) is suppressed once the pool has persisted the GUID.
func TestFetchCycleSeenPoolSuppressesRepromotionEndToEnd(t *testing.T) {
	db, _ := setupTestDB(t)
	allowLoopback(t)

	itemX := func(day string) string {
		return fmt.Sprintf(`<item><title>Offer</title><guid>x</guid><link>https://e.example/x</link><pubDate>%s 00:00:00 GMT</pubDate></item>`, day)
	}
	const itemY = `<item><title>News</title><guid>y</guid><link>https://e.example/y</link><pubDate>Tue, 02 Jan 2024 00:00:00 GMT</pubDate></item>`
	var current string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, `<?xml version="1.0"?><rss version="2.0"><channel><title>S</title>%s</channel></rss>`, current)
	}))
	t.Cleanup(srv.Close)
	seedFeed(t, db, &Feed{Title: "Deals", URL: srv.URL})

	runCycle := func() {
		if err := (&FetchCmd{}).fetchLoop(ctx, newFetchClient(1)); err != nil {
			t.Fatalf("fetchLoop: %v", err)
		}
	}
	total := func() int { return articleTotal(t) }

	current = itemX("Mon, 01 Jan 2024")
	runCycle()
	if got := total(); got != 1 {
		t.Fatalf("after cycle 1: articleTotal = %d, want 1 (X new)", got)
	}
	current = itemY // X gone from the window
	runCycle()
	if got := total(); got != 2 {
		t.Fatalf("after cycle 2: articleTotal = %d, want 2 (Y new)", got)
	}
	current = itemX("Wed, 03 Jan 2024") // X re-promoted: fresh date, stable guid, out of the window
	runCycle()
	if got := total(); got != 2 {
		t.Errorf("after cycle 3: articleTotal = %d, want 2 (re-promotion suppressed by the seen pool)", got)
	}
}

// T2 — title dedup on a `dt` feed catches the other re-promotion variant: a new
// GUID minted for the same headline. With DedupTitle it suppresses; without it,
// the new GUID ingests.
func TestFetchSeenPoolTitleDedup(t *testing.T) {
	build := func(guid, day string) string {
		return fmt.Sprintf(`<rss version="2.0"><feed><item><title>Same Headline</title><guid>%s</guid><pubDate>%s 00:00:00 GMT</pubDate></item></feed></rss>`, guid, day)
	}
	run := func(dedupTitle bool) int {
		var current string
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprint(w, current)
		}))
		defer srv.Close()
		pool := newSeenPool()
		ch := &Feed{Title: "T", DedupTitle: dedupTitle}
		current = build("g1", "Mon, 01 Jan 2024")
		if got := fetchWithPool(t, ch, srv, pool, 30, 100); len(got) != 1 {
			t.Fatalf("fetch1: got %d, want 1", len(got))
		}
		current = build("g2", "Tue, 02 Jan 2024") // new guid, same title, fresh date
		return len(fetchWithPool(t, ch, srv, pool, 30, 100))
	}

	if n := run(true); n != 0 {
		t.Errorf("DedupTitle=true: fetch2 ingested %d, want 0 (same headline, new guid)", n)
	}
	if n := run(false); n != 1 {
		t.Errorf("DedupTitle=false: fetch2 ingested %d, want 1 (title axis off)", n)
	}
}

// T3 — an `nt` (NoTitle microblog) feed ignores the title axis even with
// DedupTitle set: a same-title/new-guid item still ingests (guid axis only).
func TestFetchSeenPoolTitleDedupSkippedForNoTitle(t *testing.T) {
	build := func(guid, day string) string {
		return fmt.Sprintf(`<rss version="2.0"><feed><item><title>Same Headline</title><guid>%s</guid><pubDate>%s 00:00:00 GMT</pubDate></item></feed></rss>`, guid, day)
	}
	var current string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, current)
	}))
	defer srv.Close()
	pool := newSeenPool()
	ch := &Feed{Title: "T", DedupTitle: true, NoTitle: true}

	current = build("g1", "Mon, 01 Jan 2024")
	if got := fetchWithPool(t, ch, srv, pool, 30, 100); len(got) != 1 {
		t.Fatalf("fetch1: got %d, want 1", len(got))
	}
	current = build("g2", "Tue, 02 Jan 2024")
	if got := fetchWithPool(t, ch, srv, pool, 30, 100); len(got) != 1 {
		t.Errorf("nt feed: fetch2 ingested %d, want 1 (title axis must not fire)", len(got))
	}
}

// The title axis must NOT fire on an EMPTY title. engine.Fold("") is "" and
// titleHash("") is a single fixed value, so without a guard every titleless item
// on a DedupTitle feed collides on that one hash — a deterministic, silent,
// indefinite drop of all-but-one titleless item. A titled feed (not NoTitle) can
// still carry occasional titleless posts (photo/link-only), so this is real. The
// guid axis must still ingest each distinct titleless item.
func TestFetchSeenPoolEmptyTitleNotDeduped(t *testing.T) {
	build := func(guid string) string { // no <title> ⇒ empty title
		return fmt.Sprintf(`<rss version="2.0"><feed><item><guid>%s</guid><link>https://e/%s</link><pubDate>Mon, 01 Jan 2024 00:00:00 GMT</pubDate></item></feed></rss>`, guid, guid)
	}
	var current string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, current)
	}))
	defer srv.Close()
	pool := newSeenPool()
	ch := &Feed{Title: "T", DedupTitle: true} // title axis ON, but NOT NoTitle

	current = build("g1") // first titleless item
	if got := fetchWithPool(t, ch, srv, pool, 30, 100); len(got) != 1 {
		t.Fatalf("fetch1: got %d, want 1", len(got))
	}
	current = build("g2") // distinct titleless item; g1 gone from the window
	if got := fetchWithPool(t, ch, srv, pool, 30, 100); len(got) != 1 {
		t.Errorf("fetch2 ingested %d, want 1 (empty titles must not collide on the title axis)", len(got))
	}
}

// T4 — a feed that legitimately recurs a headline with a fresh GUID each time
// (e.g. a weekly column), dt OFF (the default), must NOT over-suppress: every
// new GUID ingests. Guards against accidental blanket title-dedup.
func TestFetchSeenPoolRecurringTitleNotSuppressedByDefault(t *testing.T) {
	build := func(guid, day string) string {
		return fmt.Sprintf(`<rss version="2.0"><feed><item><title>Weekly Roundup</title><guid>%s</guid><pubDate>%s 00:00:00 GMT</pubDate></item></feed></rss>`, guid, day)
	}
	var current string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, current)
	}))
	defer srv.Close()
	pool := newSeenPool()
	ch := &Feed{Title: "T"} // DedupTitle false (default)

	current = build("w1", "Mon, 01 Jan 2024")
	if got := fetchWithPool(t, ch, srv, pool, 30, 100); len(got) != 1 {
		t.Fatalf("fetch1: got %d, want 1", len(got))
	}
	current = build("w2", "Mon, 08 Jan 2024")
	if got := fetchWithPool(t, ch, srv, pool, 30, 100); len(got) != 1 {
		t.Errorf("recurring title, dt off: fetch2 ingested %d, want 1 (must not suppress)", len(got))
	}
}

// T8 — a per-feed disabled pool (DedupDays == -1) falls back to the window
// alone (D92): the T1 re-promotion is NOT suppressed (x left the window at
// fetch2, so it re-ingests), and the feed stamps nothing — the pool holds
// window entries only: the rows its windows wrote, the latest one flagged.
func TestFetchSeenPoolDisabledFallsBackToTheWindow(t *testing.T) {
	itemX := func(day string) string {
		return fmt.Sprintf(`<rss version="2.0"><feed><item><title>Offer</title><guid>x</guid><pubDate>%s 00:00:00 GMT</pubDate></item></feed></rss>`, day)
	}
	itemY := `<rss version="2.0"><feed><item><title>News</title><guid>y</guid><pubDate>Tue, 02 Jan 2024 00:00:00 GMT</pubDate></item></feed></rss>`
	var current string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, current)
	}))
	defer srv.Close()
	pool := newSeenPool()
	ch := &Feed{Title: "T", DedupDays: -1} // pool disabled for this feed
	fetch := func(n int) int {
		t.Helper()
		got := len(fetchWithPool(t, ch, srv, pool, 30, 100))
		if len(ch.seenStamps) != 0 {
			t.Errorf("disabled feed: fetch%d collected %d stamps, want 0", n, len(ch.seenStamps))
		}
		return got
	}

	current = itemX("Mon, 01 Jan 2024")
	if got := fetch(1); got != 1 {
		t.Fatalf("fetch1: got %d, want 1", got)
	}
	current = itemY
	if got := fetch(2); got != 1 {
		t.Fatalf("fetch2: got %d, want 1", got)
	}
	current = itemX("Wed, 03 Jan 2024")
	if got := fetch(3); got != 1 {
		t.Errorf("disabled feed: fetch3 ingested %d, want 1 (window only; no pool suppression)", got)
	}
	// x is fetch3's window; y is fetch2's, unflagged now (the cycle end's
	// disabled-feed purge deletes it). Nothing else: no stamp of either axis.
	want := map[uint64]bool{seenKey(ch.id, ingest.Hash("x")): true, seenKey(ch.id, ingest.Hash("y")): false}
	if len(pool.m) != len(want) {
		t.Errorf("disabled feed has %d pool entries, want %d: its windows' rows only", len(pool.m), len(want))
	}
	for k, w := range want {
		if e, ok := pool.m[k]; !ok || e.window != w {
			t.Errorf("pool entry %#x = %+v (present %v), want window %v", k, e, ok, w)
		}
	}
}

// T12 — a stale-response-guarded fetch and a transient empty fetch each leave
// the pool untouched: no stamps are collected, so the feed's session stamps
// nothing and the pool is unchanged.
func TestFetchSeenPoolStaleAndEmptyDoNotStamp(t *testing.T) {
	feedFresh := `<rss version="2.0"><feed>
		<item><title>NEW</title><guid>new</guid><pubDate>Tue, 02 Jan 2024 00:00:00 GMT</pubDate></item>
		<item><title>OLD</title><guid>old</guid><pubDate>Mon, 01 Jan 2024 00:00:00 GMT</pubDate></item>
	</feed></rss>`
	feedStale := `<rss version="2.0"><feed>
		<item><title>OLD</title><guid>old</guid><pubDate>Mon, 01 Jan 2024 00:00:00 GMT</pubDate></item>
	</feed></rss>`
	feedEmpty := `<rss version="2.0"><feed></feed></rss>`

	for _, tc := range []struct {
		name  string
		after string
	}{
		{"stale", feedStale},
		{"empty", feedEmpty},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var current string
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				fmt.Fprint(w, current)
			}))
			defer srv.Close()
			pool := newSeenPool()
			ch := &Feed{Title: "T"}

			current = feedFresh
			if got := fetchWithPool(t, ch, srv, pool, 30, 100); len(got) != 2 {
				t.Fatalf("fetch1: got %d, want 2", len(got))
			}
			before := maps.Clone(pool.m)

			current = tc.after
			got := fetchWithPool(t, ch, srv, pool, 30, 100)
			if len(got) != 0 {
				t.Fatalf("fetch2 (%s): got %d items, want 0", tc.name, len(got))
			}
			if len(ch.seenStamps) != 0 {
				t.Errorf("fetch2 (%s): collected %d stamps, want 0", tc.name, len(ch.seenStamps))
			}
			if !maps.Equal(pool.m, before) {
				t.Errorf("fetch2 (%s): pool changed, want it unchanged", tc.name)
			}
		})
	}
}

// D92 — the window outlives the pool's horizon. The window bit marks the last
// non-empty response's GUID hashes, and the age pass deletes unflagged rows
// only, so a feed that 304s past its horizon keeps its window: a 304 returns
// from fetchURL before any record is collected (no stamps, no window), and the
// session leaves the rows as they are.
//
// A DATELESS feed (no pubDate ⇒ Watermark stays 0 ⇒ the watermark floor can
// never fire, feed.go's `pubUnix != 0 && pubUnix < priorWatermark` gate) that
// goes quiet past its horizon and then serves the same window again has exactly
// one thing between it and re-ingesting that whole window: the flagged rows.
// Pinned both ways: the window suppresses, and the counterfactual without it
// duplicates. (The successor of FMT3's TestFetchDatelessWindowDedupedByBgAfterPoolHorizon,
// from when the snapshot was feeds.bg.)
func TestFetchDatelessWindowDedupedAfterPoolHorizon(t *testing.T) {
	const window = `<item><title>A</title><guid>a</guid><link>https://e/a</link></item>` +
		`<item><title>B</title><guid>b</guid><link>https://e/b</link></item>`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, `<rss version="2.0"><feed>%s</feed></rss>`, window)
	}))
	defer srv.Close()

	const horizon, day1 = 30, uint16(100)
	const day2 = day1 + horizon + 1 // one day past the horizon

	// run does fetch1 → the age pass past the horizon → fetch2, reporting how
	// many items fetch2 ingested. The age pass (the engine's, pinned by its own
	// tests) deletes every unflagged row older than the horizon, which here is
	// every unflagged row: modelled as the copy of the pool that keeps the
	// window entries alone. dropWindow models a pool without the window.
	run := func(dropWindow bool) int {
		ch := &Feed{Title: "T"}
		pool := newSeenPool()
		if got := fetchWithPool(t, ch, srv, pool, horizon, day1); len(got) != 2 {
			t.Fatalf("fetch1: got %d, want 2 (both dateless items new)", len(got))
		}
		if ch.Watermark != 0 {
			t.Fatalf("Watermark = %d, want 0 — a dateless feed has no watermark floor, which is the premise here", ch.Watermark)
		}
		aged := newSeenPool()
		for k, e := range pool.m {
			if e.window && !dropWindow {
				aged.load(int(k>>32), uint32(k), e.day, e.window)
			}
		}
		if !dropWindow && len(aged.m) != 2 {
			t.Fatalf("aged pool holds %d window entries, want 2 — the premise of this test", len(aged.m))
		}
		return len(fetchWithPool(t, ch, srv, aged, horizon, day2))
	}

	if got := run(false); got != 0 {
		t.Errorf("fetch2 ingested %d, want 0 (the window outlives the horizon that aged the pool)", got)
	}
	if got := run(true); got != 2 {
		t.Errorf("fetch2 without the window ingested %d, want 2 — a dormant dateless feed re-ingests its whole window as duplicates", got)
	}
}

// D92 — the seen pool is GATED PER FEED and the window is not, so a feed that
// opted out keeps its window. `Feed.DedupDays == -1` (dedupDisabled) makes
// `poolOn` false: the feed collects no stamps, the already-seen test asks the
// window alone, and the cycle end's disabled-feed purge deletes the feed's
// unflagged rows only. For such a feed the window is the ONLY GUID memory there
// is, and on a dateless feed (no watermark floor) it is the only dedup of any
// kind: zero re-ingests with no bg slice to fall back on.
//
// TestFetchSeenPoolDisabledFallsBackToTheWindow pins that the pool does not
// suppress here; this pins the other half — that the window does, and that
// nothing else would. (The successor of TestFetchDisabledPoolDedupsDatelessWindowViaBgOnly.)
func TestFetchDisabledPoolKeepsItsWindow(t *testing.T) {
	const window = `<item><title>A</title><guid>a</guid><link>https://e/a</link></item>` +
		`<item><title>B</title><guid>b</guid><link>https://e/b</link></item>`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, `<rss version="2.0"><feed>%s</feed></rss>`, window)
	}))
	defer srv.Close()

	run := func(dropWindow bool) int {
		pool := newSeenPool()
		ch := &Feed{Title: "T", DedupDays: dedupDisabled} // the operator's off switch
		if got := fetchWithPool(t, ch, srv, pool, 30, 100); len(got) != 2 {
			t.Fatalf("fetch1: got %d, want 2", len(got))
		}
		if len(ch.seenStamps) != 0 {
			t.Fatalf("disabled feed collected %d stamps, want 0 — the premise of this test", len(ch.seenStamps))
		}
		if len(pool.m) != 2 {
			t.Fatalf("pool holds %d entries, want 2: the window's", len(pool.m))
		}
		for k, e := range pool.m {
			if !e.window {
				t.Fatalf("pool entry %#x is unflagged, want every entry a window entry", k)
			}
		}
		if dropWindow {
			pool = newSeenPool() // every entry was the window's
		}
		return len(fetchWithPool(t, ch, srv, pool, 30, 100))
	}

	if got := run(false); got != 0 {
		t.Errorf("fetch2 ingested %d, want 0 (the window is the disabled feed's only dedup)", got)
	}
	if got := run(true); got != 2 {
		t.Errorf("fetch2 without the window ingested %d, want 2 — a `--dedup-days -1` dateless feed would have NO dedup at all", got)
	}
}

// D92 — the window has no cap: every first-occurrence GUID of the response is
// the next window, so a response of thousands of dateless items ingests whole
// and dedups whole. (The old 1024 cap ingested 1024 of these 2000 and skipped
// the other 976 from ingestion until the window shrank.)
func TestFetchLargeWindowDedupesWholly(t *testing.T) {
	const n = 2000
	var b strings.Builder
	b.WriteString(`<rss version="2.0"><feed>`)
	for i := range n {
		fmt.Fprintf(&b, `<item><title>T%d</title><guid>g%d</guid></item>`, i, i)
	}
	b.WriteString(`</feed></rss>`)
	feed := b.String()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, feed)
	}))
	defer srv.Close()

	pool := newSeenPool()
	ch := &Feed{Title: "T"}
	if got := fetchWithPool(t, ch, srv, pool, 30, 100); len(got) != n {
		t.Fatalf("fetch1: got %d items, want %d (no cap)", len(got), n)
	}
	if len(ch.seenWindow) != n {
		t.Fatalf("seenWindow = %d entries, want %d", len(ch.seenWindow), n)
	}
	if got := fetchWithPool(t, ch, srv, pool, 30, 100); len(got) != 0 {
		t.Errorf("fetch2: got %d, want 0 (the whole window dedups)", len(got))
	}
}

// D92 — the window holds GUID hashes only. A title-axis hash (dt) is a pool
// stamp, never flagged: a flagged title hash would outlive the horizon and,
// with title dedup toggled off later, keep suppressing a headline the feed no
// longer dedups by.
func TestFetchWindowHoldsGUIDsOnly(t *testing.T) {
	// GUIDs unlike the folded titles: titleHash("A") is Hash("a").
	const feed = `<rss version="2.0"><feed>
		<item><title>A</title><guid>g1</guid><pubDate>Mon, 01 Jan 2024 00:00:00 GMT</pubDate></item>
		<item><title>B</title><guid>g2</guid><pubDate>Mon, 01 Jan 2024 00:00:00 GMT</pubDate></item>
	</feed></rss>`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprint(w, feed)
	}))
	defer srv.Close()

	pool := newSeenPool()
	ch := &Feed{Title: "T", DedupTitle: true}
	if got := fetchWithPool(t, ch, srv, pool, 30, 100); len(got) != 2 {
		t.Fatalf("fetch1: got %d, want 2", len(got))
	}
	if len(ch.seenWindow) != 2 {
		t.Errorf("seenWindow = %v, want the 2 GUID hashes", ch.seenWindow)
	}
	if len(ch.seenStamps) != 4 {
		t.Errorf("seenStamps = %v, want 4 (2 GUIDs, 2 titles)", ch.seenStamps)
	}
	for _, title := range []string{"A", "B"} {
		h := titleHash(title)
		if slices.Contains(ch.seenWindow, h) {
			t.Errorf("seenWindow holds titleHash(%q) = %#x, want GUID hashes only", title, h)
		}
		if !pool.has(ch.id, h) || pool.inWindow(ch.id, h) {
			t.Errorf("titleHash(%q): pooled %v, in window %v; want a pooled, unflagged row", title, pool.has(ch.id, h), pool.inWindow(ch.id, h))
		}
	}
}

// D92 — the window is the latest non-empty response, nothing more: a GUID that
// leaves the response loses the bit and keeps its row (and its day), so it
// still dedups while the pool holds it, and the next response that carries it
// flags it again.
func TestFetchWindowFollowsTheResponse(t *testing.T) {
	item := func(guid string) string { // dateless: no watermark floor
		return fmt.Sprintf(`<item><title>%s</title><guid>%s</guid></item>`, guid, guid)
	}
	var current string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, `<rss version="2.0"><feed>%s</feed></rss>`, current)
	}))
	defer srv.Close()

	pool := newSeenPool()
	ch := &Feed{Title: "T"}
	key := func(guid string) uint64 { return seenKey(ch.id, ingest.Hash(guid)) }

	current = item("a") + item("b")
	if got := fetchWithPool(t, ch, srv, pool, 30, 100); len(got) != 2 {
		t.Fatalf("fetch1: got %d, want 2", len(got))
	}
	current = item("b") + item("c")
	if got := fetchWithPool(t, ch, srv, pool, 30, 110); len(got) != 1 {
		t.Fatalf("fetch2: got %d, want 1 (c)", len(got))
	}
	for guid, want := range map[string]bool{"a": false, "b": true, "c": true} {
		e, ok := pool.m[key(guid)]
		if !ok || e.window != want {
			t.Errorf("pool entry %s = %+v (present %v), want window %v", guid, e, ok, want)
		}
	}
	if e := pool.m[key("a")]; e.day != 100 {
		t.Errorf("a's day = %d, want 100: leaving the window keeps the row's day", e.day)
	}

	current = item("a")
	if got := fetchWithPool(t, ch, srv, pool, 30, 120); len(got) != 0 {
		t.Errorf("fetch3: got %d, want 0 (a is still pooled)", len(got))
	}
	if want := []uint32{ingest.Hash("a")}; !slices.Equal(ch.seenWindow, want) {
		t.Errorf("seenWindow = %v, want %v", ch.seenWindow, want)
	}
}

// D92 — a completed fetch whose window is the snapshot's is not untouched.
// Its session skips the window write, but fetchedFeed.untouched means "the
// cycle's cancellation cut this fetch before it recorded anything", and this
// one recorded its fetch: under a cancelled cycle it is still reported and
// committed, not counted cancelled. The premise is the narrow case where
// nothing else tells them apart: a pool-disabled feed (no stamps) refetched in
// the same second (LastOK) with no validators and no news.
func TestFetchUnchangedWindowIsNotUntouched(t *testing.T) {
	const window = `<item><title>A</title><guid>a</guid></item><item><title>B</title><guid>b</guid></item>`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, `<rss version="2.0"><feed>%s</feed></rss>`, window)
	}))
	defer srv.Close()

	pool := newSeenPool()
	ch := &Feed{Title: "T", DedupDays: dedupDisabled}
	if got := fetchWithPool(t, ch, srv, pool, 30, 100); len(got) != 2 {
		t.Fatalf("fetch1: got %d, want 2", len(got))
	}
	if ch.seenWindowSame {
		t.Error("fetch1 over an empty pool: seenWindowSame, want a window to write")
	}
	rec := fetchedFeed{feed: ch, priorURL: ch.URL, priorState: fetchState(ch), priorWindow: pool.window(ch.id)}
	if got := fetchWithPool(t, ch, srv, pool, 30, 100); len(got) != 0 {
		t.Fatalf("fetch2: got %d, want 0", len(got))
	}
	if !ch.seenWindowSame || len(ch.seenWindow) != 2 {
		t.Errorf("fetch2: seenWindowSame %v, seenWindow %v; want the same window, still carried", ch.seenWindowSame, ch.seenWindow)
	}
	if len(ch.seenStamps) != 0 || !fetchState(ch).equal(rec.priorState) {
		t.Fatalf("premise: stamps %v, state %+v → %+v; want none and the state unmoved", ch.seenStamps, rec.priorState, fetchState(ch))
	}
	if rec.untouched() {
		t.Error("a completed fetch with an unchanged window reads as untouched, want it recorded")
	}
}

// D92 — the stale-response guard does NOT consult the window. Its inputs are
// Watermark and the response's own dates: `maxSeen` and `hasDateless` are
// gathered over first occurrences of every GUID BEFORE the already-seen test,
// so nothing the window holds reaches the condition. (This is fetchURL's
// guard against a stale cache copy. applyFetched's stale-FETCH guard, which
// discards a record a peer fetch superseded, does compare the window, by its
// fingerprint: TestCommitFeedDiscardsARecordWhoseWindowAPeerMoved.)
//
// What the window is to the guard is its PURPOSE, not its input: the guard
// exists because making a stale cache copy the window takes the bit off the
// watermark items' GUIDs, so the fresh copy one cycle later re-ingests them
// wherever the pool no longer holds them. Pinned by firing the guard with an
// EMPTY window — the response's own item is not remembered anywhere, yet the
// response is still ignored wholesale (it does not become the window and its
// ETag is not adopted).
func TestStaleResponseGuardDoesNotConsultTheWindow(t *testing.T) {
	// Newest dated item is Jan 01; the watermark sits a day above it.
	const stale = `<rss version="2.0"><feed><item><title>OLD</title><guid>old</guid>` +
		`<pubDate>Mon, 01 Jan 2024 00:00:00 GMT</pubDate></item></feed></rss>`
	const watermark int64 = 1704153600 // 2024-01-02, strictly above the item's pub

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("ETag", `"stale-copy"`)
		fmt.Fprint(w, stale)
	}))
	defer srv.Close()

	pool := newSeenPool()
	ch := &Feed{Title: "T", Watermark: watermark} // the window deliberately empty

	if got := fetchWithPool(t, ch, srv, pool, 30, 100); len(got) != 0 {
		t.Fatalf("stale fetch ingested %d, want 0", len(got))
	}
	// The guard returns before the tail, so the stale response never becomes
	// the window. Without it, the window would come back as its single GUID.
	if len(ch.seenWindow) != 0 {
		t.Errorf("seenWindow = %v, want empty — the guard must fire on a watermark/date comparison alone, with no window to consult", ch.seenWindow)
	}
	// Same reason the ETag is withheld: the response is ignored wholesale, so the
	// next cycle refetches instead of being answered 304 from a stale generation.
	if ch.ETag != "" {
		t.Errorf("ETag = %q, want empty (a guarded stale response must not advance the validators)", ch.ETag)
	}
	if ch.Watermark != watermark {
		t.Errorf("Watermark = %d, want %d (preserved)", ch.Watermark, watermark)
	}
	if len(pool.m) != 0 {
		t.Errorf("stale response wrote %d pool entries, want 0", len(pool.m))
	}
}
