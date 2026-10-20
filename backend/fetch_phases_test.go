package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"drr/engine"
)

// The fetch cycle's shape (spec §2.3, §2.4): the store is written only by
// short write sessions — each feed's own and the cycle end's (D75) — never
// across a feed's network fetch, and a feed's session folds its result back
// through applyFetched's guards. These tests observe the store only through
// the seams (step-2 design §5.5) and call applyFetched inside a write scope,
// one record per session as a feed's worker does.

// TestFetchFanOutHoldsNoStoreLock pins the lock-free fan-out: the feed server
// checks whether any writer holds the store while it is being fetched — the
// one moment a pre-FET5 cycle was guaranteed to hold it.
func TestFetchFanOutHoldsNoStoreLock(t *testing.T) {
	db, _ := setupTestDB(t)
	allowLoopback(t)

	var lockedDuringFetch atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if storeLockHeld(t) {
			lockedDuringFetch.Store(true)
		}
		w.Header().Set("Content-Type", "application/rss+xml")
		w.Write([]byte(sampleRSS))
	}))
	t.Cleanup(srv.Close)
	seedFeed(t, db, &Feed{Title: "Live", URL: srv.URL})

	if err := (&FetchCmd{}).fetchLoop(ctx, newFetchClient(1)); err != nil {
		t.Fatalf("fetchLoop: %v", err)
	}
	if lockedDuringFetch.Load() {
		t.Fatal("the store was write-locked during the network fan-out; want a lock-free fan-out")
	}
	if n := articleTotal(t); n != 1 {
		t.Fatalf("articleTotal = %d, want 1", n)
	}
}

// snapFeed builds the detached snapshot double of live that the fan-out would
// have mutated, plus the fetchedFeed guard record captured before the fan-out:
// its window fingerprint is the store's now, read through the snapshot's own
// pool (DB.seenSnapshot, D92).
func snapFeed(t *testing.T, live *Feed) (*Feed, fetchedFeed) {
	t.Helper()
	snap := &Feed{Title: live.Title, URL: live.URL}
	snap.id = live.id
	var pool *seenPool
	if err := withDB(false, func(ctx context.Context, db *DB) error {
		var err error
		pool, err = db.seenSnapshot(ctx, []int{live.id})
		return err
	}); err != nil {
		t.Fatalf("snapshot of feed %d's seen rows: %v", live.id, err)
	}
	return snap, fetchedFeed{
		feed:        snap,
		priorURL:    live.URL,
		priorState:  fetchState(live),
		priorWindow: pool.window(live.id),
	}
}

// applyIn runs applyFetched in a write scope, lets mutate move the live feeds
// first (the concurrent writer a guard exists for), and commits what it
// applied. It returns the applied records.
func applyIn(t *testing.T, mutate func(ctx context.Context, db *DB) error, recs ...fetchedFeed) []appliedFeed {
	t.Helper()
	var applied []appliedFeed
	if err := withDB(true, func(ctx context.Context, db *DB) error {
		if mutate != nil {
			if err := mutate(ctx, db); err != nil {
				return err
			}
		}
		var err error
		applied, _, err = applyFetched(ctx, db, recs, nil)
		return err
	}); err != nil {
		t.Fatalf("applyFetched: %v", err)
	}
	return applied
}

// TestApplyFetchedFoldsResultsOntoFreshFeeds is the happy path of a feed's
// write session: the snapshot's fetch state lands on the freshly-loaded feed,
// its items are repointed at that feed, and its dedup stamps come back for the
// session to record.
func TestApplyFetchedFoldsResultsOntoFreshFeeds(t *testing.T) {
	db, _ := setupTestDB(t)
	live := &Feed{Title: "A", URL: "http://x/feed"}
	seedFeed(t, db, live)

	snap, rec := snapFeed(t, live)
	snap.Watermark = 99
	snap.ETag = "e2"
	snap.LastOK = 111
	snap.LastNew = 111
	snap.newItems = []*Item{{Feed: snap, Title: "n1", Published: 5}}
	snap.seenStamps = []uint32{7}

	applied := applyIn(t, nil, rec)

	if len(applied) != 1 || applied[0].feed.id != live.id {
		t.Fatalf("applied = %+v, want the one record on feed %d", applied, live.id)
	}
	a := applied[0]
	if len(a.items) != 1 || a.items[0].Feed != a.feed {
		t.Fatalf("items = %v, want the snapshot's item repointed at the live feed", a.items)
	}
	if !slices.Equal(a.stamps, []uint32{7}) {
		t.Fatalf("stamps = %v, want [7]", a.stamps)
	}
	got := reopenDB(t).Feeds()[live.id]
	if got.Watermark != 99 || got.ETag != "e2" || got.LastOK != 111 || got.LastNew != 111 {
		t.Fatalf("fetch state not adopted: wm=%d etag=%q last_ok=%d last_new=%d",
			got.Watermark, got.ETag, got.LastOK, got.LastNew)
	}
}

// TestApplyFetchedPersistsDiscoveryRepoint: our own fan-out repointing the URL
// (subscribe-time discovery on an HTML page) is not a conflict — the live feed
// still holds the pre-fan-out URL, and the repoint must persist.
func TestApplyFetchedPersistsDiscoveryRepoint(t *testing.T) {
	db, _ := setupTestDB(t)
	live := &Feed{Title: "A", URL: "http://x/page"}
	seedFeed(t, db, live)

	snap, rec := snapFeed(t, live)
	snap.URL = "http://x/feed" // discovery repoint during the fan-out
	snap.newItems = []*Item{{Feed: snap, Title: "n1"}}

	if applied := applyIn(t, nil, rec); len(applied) != 1 || len(applied[0].items) != 1 {
		t.Fatalf("applied = %+v, want the repointed feed's item applied", applied)
	}
	if got := reopenDB(t).Feeds()[live.id].URL; got != "http://x/feed" {
		t.Fatalf("URL = %q, want the discovery repoint persisted", got)
	}
}

// TestApplyFetchedDiscardsURLRepoint: the operator repointed the feed while the
// fan-out ran — the results describe a different source and are discarded,
// leaving the live feed untouched.
func TestApplyFetchedDiscardsURLRepoint(t *testing.T) {
	db, _ := setupTestDB(t)
	live := &Feed{Title: "A", URL: "http://x/feed"}
	seedFeed(t, db, live)

	snap, rec := snapFeed(t, live)
	snap.LastOK = 111
	snap.newItems = []*Item{{Feed: snap, Title: "n1"}}
	snap.seenStamps = []uint32{7}

	applied := applyIn(t, func(ctx context.Context, db *DB) error {
		return editIn(ctx, db, live.id, func(f *Feed) { f.URL = "http://y/other" }) // concurrent operator repoint
	}, rec)

	if len(applied) != 0 {
		t.Fatalf("applied = %+v, want nothing from a repointed feed", applied)
	}
	if got := reopenDB(t).Feeds()[live.id]; got.LastOK != 0 || got.URL != "http://y/other" {
		t.Fatalf("feed = %+v, want the operator's URL and untouched fetch state", got)
	}
}

// TestApplyFetchedDiscardsUnknownFeed: the feed was removed while the fan-out
// ran; its results have nowhere to land and are dropped without a panic.
func TestApplyFetchedDiscardsUnknownFeed(t *testing.T) {
	db, _ := setupTestDB(t)
	live := &Feed{Title: "A", URL: "http://x/feed"}
	seedFeed(t, db, live)

	snap, rec := snapFeed(t, live)
	snap.id = 99
	snap.newItems = []*Item{{Feed: snap, Title: "n1"}}

	if applied := applyIn(t, nil, rec); len(applied) != 0 {
		t.Fatalf("applied = %+v, want nothing for an unknown feed", applied)
	}
}

// TestApplyFetchedDiscardsConcurrentAdvance: another fetch of the same feed
// committed between the snapshot and the feed's write session (a GUI
// single-feed fetch racing the loop). Applying our stale result would
// re-ingest its articles as duplicates — the whole record is discarded
// instead.
func TestApplyFetchedDiscardsConcurrentAdvance(t *testing.T) {
	db, _ := setupTestDB(t)
	live := &Feed{Title: "A", URL: "http://x/feed"}
	seedFeed(t, db, live)

	snap, rec := snapFeed(t, live)
	snap.LastOK = 111
	snap.newItems = []*Item{{Feed: snap, Title: "n1"}}

	applied := applyIn(t, func(ctx context.Context, db *DB) error {
		return editIn(ctx, db, live.id, func(f *Feed) { f.LastOK = 555 }) // the other fetch's fold advanced the live state
	}, rec)

	if len(applied) != 0 {
		t.Fatalf("applied = %+v, want nothing once another fetch advanced the feed", applied)
	}
	if got := reopenDB(t).Feeds()[live.id].LastOK; got != 555 {
		t.Fatalf("LastOK = %d, want the other fetch's state kept", got)
	}
}

// D4: a discovery repoint onto a URL another feed holds is skipped with a
// warning — the feed keeps its URL and the rest of the record still applies.
func TestApplyFetchedSkipsRepointOntoTakenURL(t *testing.T) {
	db, _ := setupTestDB(t)
	a := &Feed{Title: "A", URL: "http://x/a"}
	b := &Feed{Title: "B", URL: "http://x/b"}
	seedFeed(t, db, a)
	seedFeed(t, db, b)
	logs := captureLogs(t)

	snap, rec := snapFeed(t, a)
	snap.URL = b.URL // discovery found the feed B already subscribes to
	snap.LastOK = 111
	snap.newItems = []*Item{{Feed: snap, Title: "n1"}}

	applied := applyIn(t, nil, rec)
	if len(applied) != 1 || len(applied[0].items) != 1 {
		t.Fatalf("applied = %+v, want the record applied without its repoint", applied)
	}
	got := reopenDB(t).Feeds()
	if got[a.id].URL != a.URL || got[a.id].LastOK != 111 {
		t.Fatalf("feed A = %+v, want its own URL kept and the fetch state applied", got[a.id])
	}
	if got[b.id].URL != b.URL {
		t.Fatalf("feed B = %+v, want it untouched", got[b.id])
	}
	if !strings.Contains(logs.String(), "belongs to another feed") {
		t.Errorf("no warning for the skipped repoint:\n%s", logs)
	}
}

// D4 across feed sessions: a repoint is checked against the URLs the store
// holds when its session applies it, so a cycle where B moves u2→u3 and A
// moves u1→u2 never writes two feeds with one URL, in either commit order.
// B's session first frees u2 and A takes it (D74, the storage-collapse spec
// §2.5, retires D53's "held at load"); A's session first finds u2 still B's,
// keeps u1 and repoints on a later cycle.
func TestApplyFetchedRepointBatchNeverCollides(t *testing.T) {
	for _, tc := range []struct{ order, wantA string }{
		{"B then A", "http://x/u2"},
		{"A then B", "http://x/u1"},
	} {
		order := tc.order
		t.Run(order, func(t *testing.T) {
			db, _ := setupTestDB(t)
			a := &Feed{Title: "A", URL: "http://x/u1"}
			b := &Feed{Title: "B", URL: "http://x/u2"}
			seedFeed(t, db, a)
			seedFeed(t, db, b)

			snapA, recA := snapFeed(t, a)
			snapA.URL = "http://x/u2"
			snapB, recB := snapFeed(t, b)
			snapB.URL = "http://x/u3"
			recs := []fetchedFeed{recB, recA}
			if order == "A then B" {
				recs = []fetchedFeed{recA, recB}
			}

			for _, rec := range recs {
				if applied := applyIn(t, nil, rec); len(applied) != 1 {
					t.Fatalf("applied = %+v, want feed %d's record applied", applied, rec.feed.id)
				}
			}
			got := reopenDB(t).Feeds()
			if got[a.id].URL != tc.wantA || got[b.id].URL != "http://x/u3" {
				t.Fatalf("URLs = A %q, B %q; want A at %s, B moved to u3", got[a.id].URL, got[b.id].URL, tc.wantA)
			}
		})
	}
}

// TestFetchMutationDuringFanOutNotBlocked pins the point of FET5: a store
// mutation (a GUI save, a feed edit) does not contend with a running cycle's
// network fan-out. The feed server wedges the fan-out open while the test
// performs a write-scoped title edit, which must complete promptly; the cycle
// then finishes and must keep BOTH the edit and the fetched article.
func TestFetchMutationDuringFanOutNotBlocked(t *testing.T) {
	db, _ := setupTestDB(t)
	allowLoopback(t)

	release := make(chan struct{})
	started := make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		select {
		case started <- struct{}{}:
		default:
		}
		<-release // hold the fan-out open until the mutation below lands
		w.Header().Set("Content-Type", "application/rss+xml")
		w.Write([]byte(sampleRSS))
	}))
	t.Cleanup(srv.Close)
	seedFeed(t, db, &Feed{Title: "Old", URL: srv.URL})

	done := make(chan error, 1)
	go func() { done <- (&FetchCmd{}).fetchLoop(ctx, newFetchClient(1)) }()

	select {
	case <-started:
	case <-time.After(2 * time.Second):
		close(release)
		t.Fatal("fetch never reached the server")
	}

	// The concurrent operator edit, bounded so a cycle that held the store
	// across the fan-out fails the test after 2s instead of hanging it.
	dctx, dcancel := context.WithTimeout(context.Background(), 2*time.Second)
	mutErr := withDBCtx(dctx, true, func(ctx context.Context, d *DB) error {
		return editIn(ctx, d, 0, func(f *Feed) { f.Title = "Renamed" })
	})
	dcancel()

	close(release)
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("fetchLoop: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("fetch cycle did not finish after the wedge was released")
	}

	if mutErr != nil {
		t.Fatalf("store mutation during the fan-out failed: %v (the cycle must not hold the store across network I/O)", mutErr)
	}
	if got := reopenDB(t).Feeds()[0].Title; got != "Renamed" {
		t.Fatalf("Title = %q, want the concurrent edit %q to survive the feed's write session", got, "Renamed")
	}
	if n := articleTotal(t); n != 1 {
		t.Fatalf("articleTotal = %d, want the fetched article stored alongside the edit", n)
	}
}

// prepareFeed encodes every new item of one feed with that feed's stamp
// before its write session (D75): member bytes, ISIZE and the record the
// member holds. Two feeds prepared at two stamps each carry their own.
func TestPrepareFeedEncodesEveryItemWithTheFeedStamp(t *testing.T) {
	testGlobals(t, Globals{})
	f0 := &Feed{id: 0}
	f1 := &Feed{id: 1}
	f0.newItems = []*Item{{Feed: f0, Title: "a", Content: "<p>x</p>", Published: 5}, {Feed: f0, Title: "b", Content: "y"}}
	f1.newItems = []*Item{{Feed: f1, Title: "c", Content: "z", Lang: "es"}}
	stamps := map[*Feed]int64{f0: 1_700_000_000, f1: 1_700_000_007}

	o := &FetchCmd{}
	for _, f := range []*Feed{f0, f1} {
		if err := o.prepareFeed(f.newItems, stamps[f], o.workerPools()); err != nil {
			t.Fatalf("prepareFeed of feed %d: %v", f.id, err)
		}
		for _, it := range f.newItems {
			if it.prep == nil {
				t.Fatalf("item %q has no prepared member", it.Title)
			}
			want := it.articleData(stamps[f])
			if it.prep.Article != want {
				t.Errorf("item %q prepared as %+v, want %+v", it.Title, it.prep.Article, want)
			}
			raw, err := engine.EncodeMember(want)
			if err != nil {
				t.Fatal(err)
			}
			if it.prep.ISize != int64(len(raw)) {
				t.Errorf("item %q ISize = %d, want %d", it.Title, it.prep.ISize, len(raw))
			}
			got, err := gunzip(bytes.NewReader(it.prep.Member))
			if err != nil || !bytes.Equal(got, raw) {
				t.Errorf("item %q member = %q (%v), want %q", it.Title, got, err, raw)
			}
		}
	}
}

// D3 at the guard: a record whose own key the stat reports missing is
// discarded whole — its fetch state included — while a record whose own keys
// are present applies in its own session, and their sizes come back for the
// append.
func TestApplyFetchedGatesOnOwnKeys(t *testing.T) {
	db, _ := setupTestDB(t)
	a := &Feed{Title: "A", URL: "http://x/a"}
	b := &Feed{Title: "B", URL: "http://x/b"}
	seedFeed(t, db, a)
	seedFeed(t, db, b)
	const gone, kept = "assets/aa/0000000000000001.jpg", "assets/bb/0000000000000002.jpg"
	snapA, recA := snapFeed(t, a)
	snapA.ownKeys, snapA.LastOK = []string{gone}, 9
	snapA.newItems = []*Item{{Feed: snapA, Title: "a1"}}
	snapB, recB := snapFeed(t, b)
	snapB.ownKeys, snapB.LastOK = []string{kept}, 9
	snapB.newItems = []*Item{{Feed: snapB, Title: "b1"}}
	stat := func(keys []string) (map[string]int64, []string, error) {
		if slices.Contains(keys, gone) {
			return map[string]int64{}, []string{gone}, nil
		}
		return map[string]int64{kept: 42}, nil, nil
	}
	session := func(rec fetchedFeed) (applied []appliedFeed, sizes map[string]int64) {
		t.Helper()
		if err := withDB(true, func(ctx context.Context, db *DB) error {
			var err error
			applied, sizes, err = applyFetched(ctx, db, []fetchedFeed{rec}, stat)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return applied, sizes
	}
	if applied, sizes := session(recA); len(applied) != 0 || len(sizes) != 0 {
		t.Fatalf("feed A: applied %+v, sizes %v; want its record discarded", applied, sizes)
	}
	applied, sizes := session(recB)
	if len(applied) != 1 || applied[0].feed.id != b.id {
		t.Fatalf("applied = %+v, want feed B's record", applied)
	}
	if !maps.Equal(sizes, map[string]int64{kept: 42}) {
		t.Fatalf("sizes = %v, want B's own key with its size", sizes)
	}
	got := reopenDB(t).Feeds()
	if got[a.id].LastOK != 0 || got[b.id].LastOK != 9 {
		t.Fatalf("last_ok = A %d, B %d; want A untouched (discarded) and B applied", got[a.id].LastOK, got[b.id].LastOK)
	}
}

// gunzip decompresses a gzip stream into a single byte slice.
func gunzip(r io.Reader) ([]byte, error) {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return nil, err
	}
	defer gz.Close()
	return io.ReadAll(gz)
}
