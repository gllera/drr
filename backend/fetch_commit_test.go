package main

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"maps"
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

// The fetch cycle's writes end to end (step-2 design §3.5): each feed's own
// write session (commitFeed) and the cycle end (closeCycle), D75.

// seenRows reads the seen pool's rows of the given feeds: feed → hash → day.
func seenRows(t *testing.T, ids ...int) map[int]map[uint32]int64 {
	t.Helper()
	out := map[int]map[uint32]int64{}
	if err := withDB(false, func(ctx context.Context, db *DB) error {
		return db.Tx().LoadSeen(ctx, ids, func(f int, h uint32, day int64, _ bool) {
			if out[f] == nil {
				out[f] = map[uint32]int64{}
			}
			out[f][h] = day
		})
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

// newCycle is the cycle state runFetch hands its workers, its stamp floor
// seeded with floor (the snapshot's fetched_at). A floor ahead of the clock
// pins every session's stamp to it, so a test can name the stamp exactly.
func newCycle(floor int64) *fetchResults {
	res := &fetchResults{}
	res.stampFloor.Store(floor)
	return res
}

// commitIn runs each record's feed session (commitFeed) in order, as the
// cycle's workers would commit them, delivering any alert it owes, then the
// cycle end (closeCycle).
func commitIn(t *testing.T, res *fetchResults, recs ...fetchedFeed) {
	t.Helper()
	o := &FetchCmd{}
	for _, rec := range recs {
		c, err := o.commitFeed(ctx, res, o.workerPools(), rec)
		if err != nil {
			t.Fatalf("commitFeed of feed %d: %v", rec.feed.id, err)
		}
		c.alert.deliver(ctx)
	}
	if err := o.closeCycle(ctx, res); err != nil {
		t.Fatalf("closeCycle: %v", err)
	}
}

// One feed session and the cycle end: the feed's batch lands sorted by
// published (dateless first) at the session's stamp, fetched_at moves to it,
// the record's fetch state is saved, its seen stamps are written at the
// stamp's day, eviction drops a pool-disabled feed's rows, and the cycle end's
// expiry deletes another feed's articles past its window.
func TestCommitFeedAndCycleEndEndToEnd(t *testing.T) {
	db, _ := setupTestDB(t)
	now := time.Now().UTC().Unix()
	stamp := now + 3600 // the cycle's floor, ahead of the clock: every stamp is it
	fresh := &Feed{Title: "Fresh", URL: "http://x/fresh"}
	old := &Feed{Title: "Old", URL: "http://x/old", ExpireDays: 1}
	off := &Feed{Title: "Off", URL: "http://x/off", DedupDays: dedupDisabled}
	seedFeed(t, db, fresh)
	seedFeed(t, db, old)
	seedFeed(t, db, off)
	putArticlesAt(t, now-3*86400, &Item{Feed: old, Title: "stale", Content: "c"})
	if err := withDB(true, func(ctx context.Context, db *DB) error {
		return db.Tx().StampSeen(ctx, off.id, []uint32{1, 2}, now/86400)
	}); err != nil {
		t.Fatal(err)
	}

	snap, rec := snapFeed(t, fresh)
	snap.ETag, snap.LastOK, snap.LastNew = "e2", now, now
	snap.newItems = []*Item{
		{Feed: snap, Title: "late", Content: "b", Published: 20},
		{Feed: snap, Title: "dateless", Content: "d"},
		{Feed: snap, Title: "early", Content: "a", Published: 10},
	}
	snap.seenStamps = []uint32{11, 12}
	commitIn(t, newCycle(stamp), rec)

	arts := storedArticles(t)
	var titles []string
	for _, a := range arts {
		titles = append(titles, a.Title)
		if a.FeedID != fresh.id || a.FetchedAt != stamp {
			t.Errorf("article %+v: want feed %d fetched at %d", a, fresh.id, stamp)
		}
	}
	if !slices.Equal(titles, []string{"dateless", "early", "late"}) {
		t.Fatalf("stored titles = %v, want [dateless early late] (stale expired; the feed's batch sorted by published, dateless first)", titles)
	}
	got := reopenDB(t)
	if f := got.Feeds()[fresh.id]; f.ETag != "e2" || f.LastOK != now || f.Total != 3 {
		t.Fatalf("fresh feed = etag %q last_ok %d total %d; want e2, %d, 3", f.ETag, f.LastOK, f.Total, now)
	}
	if f := got.Feeds()[old.id]; f.Total != 0 {
		t.Fatalf("old feed total = %d, want 0 after expiry", f.Total)
	}
	if got.FetchedAt() != stamp {
		t.Fatalf("fetched_at = %d, want %d", got.FetchedAt(), stamp)
	}
	rows := seenRows(t, fresh.id, off.id)
	if hs := slices.Sorted(maps.Keys(rows[fresh.id])); !slices.Equal(hs, []uint32{11, 12}) || rows[fresh.id][11] != stamp/86400 {
		t.Fatalf("fresh seen rows = %v, want 11 and 12 at day %d", rows[fresh.id], stamp/86400)
	}
	if len(rows[off.id]) != 0 {
		t.Fatalf("pool-disabled feed keeps seen rows %v, want none", rows[off.id])
	}
}

// D92: a feed's session sets its record's window after its stamps, pool on
// or off: the response's GUID hashes carry the bit, the last window's other
// rows lose it and stay, and a record with no window (a 304, an empty or a
// stale response) keeps the last one.
func TestCommitFeedSetsTheWindow(t *testing.T) {
	db, _ := setupTestDB(t)
	stamp := time.Now().UTC().Unix() + 3600 // the cycle's floor: every session stamps it
	on := &Feed{Title: "On", URL: "http://x/on"}
	off := &Feed{Title: "Off", URL: "http://x/off", DedupDays: dedupDisabled}
	seedFeed(t, db, on)
	seedFeed(t, db, off)
	commit := func(live *Feed, stamps, window []uint32) {
		t.Helper()
		snap, rec := snapFeed(t, live)
		snap.seenStamps, snap.seenWindow = stamps, window
		o := &FetchCmd{}
		if _, err := o.commitFeed(ctx, newCycle(stamp), o.workerPools(), rec); err != nil {
			t.Fatalf("commitFeed of feed %d: %v", live.id, err)
		}
	}
	rows := func(id int) map[uint32]bool {
		t.Helper()
		out := map[uint32]bool{}
		if err := withDB(false, func(ctx context.Context, db *DB) error {
			return db.Tx().LoadSeen(ctx, []int{id}, func(_ int, h uint32, day int64, window bool) {
				if day != stamp/86400 {
					t.Errorf("feed %d row %d at day %d, want %d", id, h, day, stamp/86400)
				}
				out[h] = window
			})
		}); err != nil {
			t.Fatal(err)
		}
		return out
	}
	check := func(when string, id int, want map[uint32]bool) {
		t.Helper()
		if got := rows(id); !maps.Equal(got, want) {
			t.Errorf("%s: feed %d rows (hash → window) = %v, want %v", when, id, got, want)
		}
	}

	commit(on, []uint32{11, 12}, []uint32{11, 13})
	commit(off, nil, []uint32{21, 22})
	check("first sessions", on.id, map[uint32]bool{11: true, 12: false, 13: true})
	check("first sessions", off.id, map[uint32]bool{21: true, 22: true})

	commit(on, []uint32{12}, []uint32{12})
	commit(off, nil, nil)
	check("second sessions", on.id, map[uint32]bool{11: false, 12: true, 13: false})
	check("a record with no window", off.id, map[uint32]bool{21: true, 22: true})

	commit(off, nil, []uint32{22, 23})
	check("third session", off.id, map[uint32]bool{21: false, 22: true, 23: true})
}

// D92: the stale-fetch guard sees a peer's commit that moved only the feed's
// window. Two fetches of one feed take their snapshot before either commits
// and fetch in the same second, so their fetch states come out equal: LastOK
// is that second, the validators did not move, and the new items are
// dateless, so the watermark did not either. The peer commits first, its
// window replacing the snapshot's. Ours was deduped against the snapshot's
// window, so applying it would re-ingest the peer's items and lay its own
// window over the peer's: the guard compares the window too, by its
// fingerprint, and discards it. The fingerprint is the count, the sum and the
// sum of hi16·lo16 products of the flagged hashes, so a peer window of the
// same count and sum as the snapshot's (two hashes swapped for two others of
// the same total) is still caught.
func TestCommitFeedDiscardsARecordWhoseWindowAPeerMoved(t *testing.T) {
	// a+b == c+d, while a's and b's hi16·lo16 products (2, 12) differ from
	// c's and d's (4, 6).
	const a, b, c, d uint32 = 0x0001_0002, 0x0003_0004, 0x0001_0004, 0x0003_0002
	for _, tc := range []struct {
		name                   string
		snapshot, peer, ours   []uint32
		peerTitles, oursTitles []string
		wantRows               map[uint32]bool
	}{
		{"the count moved", []uint32{1, 2}, []uint32{1, 2, 3}, []uint32{1, 2, 3, 4},
			[]string{"three"}, []string{"three", "four"}, // 3 is new against the snapshot's window
			map[uint32]bool{1: true, 2: true, 3: true}},
		{"the same count and sum", []uint32{a, b}, []uint32{c, d}, []uint32{c, d},
			[]string{"c", "d"}, []string{"c", "d"}, // the same response, deduped against {a, b}
			map[uint32]bool{a: false, b: false, c: true, d: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, _ := setupTestDB(t)
			stamp := time.Now().UTC().Unix() + 3600 // the cycle's floor: every session stamps it
			f := &Feed{Title: "F", URL: "http://x/f"}
			seedFeed(t, db, f)
			editFeed(t, f.id, func(f *Feed) { f.ETag, f.LastOK, f.LastNew = `"e"`, 111, 111 })
			if err := withDB(true, func(ctx context.Context, db *DB) error {
				return db.Tx().SetSeenWindow(ctx, f.id, tc.snapshot, 0)
			}); err != nil {
				t.Fatal(err)
			}
			live := reopenDB(t).Feeds()[f.id]

			// record is a fetch of the snapshot that answered in the same
			// second with the same validators: its state is the snapshot's,
			// its news dateless.
			record := func(window []uint32, titles []string) fetchedFeed {
				snap, rec := snapFeed(t, live)
				fetchState(live).applyTo(snap)
				for _, title := range titles {
					snap.newItems = append(snap.newItems, &Item{Feed: snap, Title: title, Content: "c"})
				}
				snap.seenWindow = window
				return rec
			}
			peer := record(tc.peer, tc.peerTitles)
			ours := record(tc.ours, tc.oursTitles)

			o := &FetchCmd{}
			res := newCycle(stamp)
			if c, err := o.commitFeed(ctx, res, o.workerPools(), peer); err != nil || c.discarded != "" {
				t.Fatalf("the peer's session: %+v, %v; want it applied", c, err)
			}
			if got := reopenDB(t).Feeds()[f.id]; !fetchState(got).equal(fetchState(live)) {
				t.Fatalf("premise: the peer moved the fetch state %+v → %+v; want only its window moved", fetchState(live), fetchState(got))
			}
			c, err := o.commitFeed(ctx, res, o.workerPools(), ours)
			if err != nil {
				t.Fatalf("our session: %v", err)
			}
			if c.discarded == "" {
				t.Errorf("our record applied over a peer's window-only advance (appended %d); want it discarded", c.appended)
			}
			var titles []string
			for _, art := range storedArticles(t) {
				titles = append(titles, art.Title)
			}
			if !slices.Equal(titles, tc.peerTitles) {
				t.Errorf("stored titles = %v, want the peer's %v alone", titles, tc.peerTitles)
			}
			got := map[uint32]bool{}
			if err := withDB(false, func(ctx context.Context, db *DB) error {
				return db.Tx().LoadSeen(ctx, []int{f.id}, func(_ int, h uint32, _ int64, window bool) { got[h] = window })
			}); err != nil {
				t.Fatal(err)
			}
			if !maps.Equal(got, tc.wantRows) {
				t.Errorf("seen rows (hash → window) = %v, want the peer's window %v", got, tc.wantRows)
			}
		})
	}
}

// windowWriteTrap fails every later seen insert that carries the window bit,
// which is SetSeenWindow's upsert, a real failure (D92): the trigger fires
// before the upsert's conflict check, so it catches an upsert that would
// change nothing. StampSeen's inserts leave the bit at its default, 0, and
// pass. The returned func removes the trap.
func windowWriteTrap(t *testing.T) func() {
	t.Helper()
	storeSQL(t, `CREATE TRIGGER window_trap BEFORE INSERT ON seen WHEN NEW.window = 1
BEGIN SELECT RAISE(ABORT, 'window write trapped'); END`)
	closeStore() // the next open prepares its statements over the new schema
	return func() {
		storeSQL(t, `DROP TRIGGER window_trap`)
		closeStore()
	}
}

// D92: a feed's session writes its window only when the response's window
// differs from the snapshot's. The same set of first-occurrence GUIDs, in any
// order and with any repeats, is no write: SetSeenWindow would upsert every
// hash and clear none, and the session skips it. Any other set is a write.
// Pool on and off; through the real cycle, with windowWriteTrap failing the
// session that writes. A no-write session must still apply its record (its
// report is no discard, and it saves the response's ETag): a record the
// guard discarded writes no window either, and must not pass for a skip.
func TestFetchWritesTheWindowOnlyWhenItChanged(t *testing.T) {
	body := func(guids []string) string {
		var b strings.Builder
		for _, g := range guids { // dateless: no watermark floor
			fmt.Fprintf(&b, `<item><title>%s</title><guid>%s</guid><link>https://e.example/%s</link></item>`, g, g, g)
		}
		return `<?xml version="1.0"?><rss version="2.0"><channel><title>S</title>` + b.String() + `</channel></rss>`
	}
	for _, tc := range []struct {
		name          string
		first, second []string
		write         bool
	}{
		{"same", []string{"a", "b", "c"}, []string{"a", "b", "c"}, false},
		{"reordered", []string{"a", "b", "c"}, []string{"c", "a", "b"}, false},
		{"repeated", []string{"a", "b"}, []string{"a", "b", "a"}, false},
		{"fewer", []string{"a", "b", "c"}, []string{"a", "b"}, true},
		{"more", []string{"a", "b"}, []string{"a", "b", "c"}, true},
		{"other", []string{"a", "b"}, []string{"a", "c"}, true},
	} {
		for _, dd := range []int{0, dedupDisabled} {
			t.Run(fmt.Sprintf("%s/dd=%d", tc.name, dd), func(t *testing.T) {
				db, _ := setupTestDB(t)
				allowLoopback(t)
				var (
					mu            sync.Mutex
					current, etag string
				)
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					mu.Lock()
					defer mu.Unlock()
					w.Header().Set("ETag", etag)
					fmt.Fprint(w, current)
				}))
				t.Cleanup(srv.Close)
				serve := func(guids []string, tag string) {
					mu.Lock()
					defer mu.Unlock()
					current, etag = body(guids), tag
				}
				f := &Feed{Title: "F", URL: srv.URL, DedupDays: dd}
				seedFeed(t, db, f)

				serve(tc.first, `"v1"`)
				if err := runOnDemandCycle(ctx, []int{f.id}, nil); err != nil {
					t.Fatalf("cycle 1: %v", err)
				}
				defer windowWriteTrap(t)()
				serve(tc.second, `"v2"`)
				reports := feedReports()
				err := runOnDemandCycle(ctx, []int{f.id}, reports.onFeed)
				switch {
				case tc.write && (err == nil || !strings.Contains(err.Error(), "window write trapped")):
					t.Fatalf("cycle 2 = %v, want its session to write the new window (the trap)", err)
				case !tc.write && err != nil:
					t.Fatalf("cycle 2 = %v, want no window write for the same window", err)
				}
				if tc.write {
					return
				}
				if p := reports.of(f.id); p.discarded || p.errored || p.Error != "" {
					t.Fatalf("cycle 2's report = %+v, want its record applied (a discard writes no window either)", p)
				}
				if got := reopenDB(t).Feeds()[f.id].ETag; got != `"v2"` {
					t.Fatalf("ETag after cycle 2 = %q, want the response's \"v2\": the record applied", got)
				}
				want := map[uint32]bool{}
				for _, g := range tc.first {
					want[ingest.Hash(g)] = true
				}
				got := map[uint32]bool{}
				if err := withDB(false, func(ctx context.Context, db *DB) error {
					return db.Tx().LoadSeen(ctx, []int{f.id}, func(_ int, h uint32, _ int64, window bool) { got[h] = window })
				}); err != nil {
					t.Fatal(err)
				}
				if !maps.Equal(got, want) {
					t.Errorf("seen rows (hash → window) = %v, want the window %v kept", got, want)
				}
			})
		}
	}
}

// D92 (5): a fetch adopting its own discovery repoint is the same logical
// feed, so its session keeps every seen row. fetchURL takes the URL from
// Result.ResolvedURL before its 304, empty and stale returns, so an empty or
// stale response repoints with no window to write: the old one stays. A fresh
// response keeps the unflagged rows and sets its window. An operator's URL
// change keeps them too (D92, decision C: TestSaveFeedURLChangeKeepsSeen,
// TestFetchOperatorRepointToTheSameSourceIngestsNothing). Through the
// real cycle: the publisher moves its feed, the old URL now serving a page
// that links to the new one, and the third cycle re-serves what the rows
// remember.
func TestFetchDiscoveryRepointKeepsTheSeenRows(t *testing.T) {
	item := func(guid, pub string) string {
		date := ""
		if pub != "" {
			date = "<pubDate>" + pub + " 00:00:00 GMT</pubDate>"
		}
		return fmt.Sprintf(`<item><title>%s</title><guid>%s</guid><link>https://e.example/%s</link>%s</item>`, guid, guid, guid, date)
	}
	const jan1, jan2 = "Mon, 01 Jan 2024", "Tue, 02 Jan 2024"
	for _, tc := range []struct {
		name               string
		first, moved, then string // the old URL's feed; the new URL's at the repoint, then after it
		ingestedAtRepoint  int
		rows               map[string]bool // GUID → window bit, after the repoint
	}{
		{"empty", item("a", "") + item("b", ""), "", item("a", "") + item("b", ""),
			0, map[string]bool{"a": true, "b": true}},
		{"stale", item("n", jan2) + item("o", jan1), item("o", jan1), item("n", jan2) + item("o", jan1),
			0, map[string]bool{"n": true, "o": true}},
		{"fresh", item("a", "") + item("b", ""), item("b", "") + item("c", ""), item("a", ""),
			1, map[string]bool{"a": false, "b": true, "c": true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db, _ := setupTestDB(t)
			allowLoopback(t)
			var (
				mu         sync.Mutex
				moved      bool   // the old URL serves the page that links to the new one
				oldF, newF string // the two URLs' feed bodies
			)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				body := newF
				switch {
				case r.URL.Path == "/old.xml" && moved:
					w.Header().Set("Content-Type", "text/html")
					fmt.Fprint(w, `<!doctype html><html><head><link rel="alternate" type="application/rss+xml" href="/new.xml"></head><body></body></html>`)
					return
				case r.URL.Path == "/old.xml":
					body = oldF
				}
				fmt.Fprintf(w, `<?xml version="1.0"?><rss version="2.0"><channel><title>S</title>%s</channel></rss>`, body)
			}))
			t.Cleanup(srv.Close)
			set := func(isMoved bool, oldBody, newBody string) {
				mu.Lock()
				defer mu.Unlock()
				moved, oldF, newF = isMoved, oldBody, newBody
			}
			ch := &Feed{Title: "F", URL: srv.URL + "/old.xml"}
			seedFeed(t, db, ch)
			cycle := func(n, want int) {
				t.Helper()
				before := articleTotal(t)
				if err := (&FetchCmd{}).fetchLoop(ctx, newFetchClient(1)); err != nil {
					t.Fatalf("cycle %d: %v", n, err)
				}
				if got := articleTotal(t) - before; got != want {
					t.Errorf("cycle %d ingested %d, want %d", n, got, want)
				}
			}

			set(false, tc.first, "")
			cycle(1, 2)
			set(true, "", tc.moved)
			cycle(2, tc.ingestedAtRepoint)
			if got := reopenDB(t).Feeds()[ch.id].URL; got != srv.URL+"/new.xml" {
				t.Fatalf("URL after the repoint = %q, want the discovered %q — the premise of this test", got, srv.URL+"/new.xml")
			}
			want := map[uint32]bool{}
			for guid, window := range tc.rows {
				want[ingest.Hash(guid)] = window
			}
			got := map[uint32]bool{}
			if err := withDB(false, func(ctx context.Context, db *DB) error {
				return db.Tx().LoadSeen(ctx, []int{ch.id}, func(_ int, h uint32, _ int64, window bool) { got[h] = window })
			}); err != nil {
				t.Fatal(err)
			}
			if !maps.Equal(got, want) {
				t.Errorf("seen rows (hash → window) after the repoint = %v, want %v", got, want)
			}
			set(true, "", tc.then)
			cycle(3, 0) // what the rows remember dedups
		})
	}
}

// sameItemsRSS is a feed of three items, two dated and one dateless, whose
// links are their GUIDs: what a source serves at any of its URLs.
const sameItemsRSS = `<?xml version="1.0"?><rss version="2.0"><channel><title>S</title>` +
	`<item><title>a</title><guid>a</guid><link>https://e.example/a</link><pubDate>Mon, 01 Jan 2024 00:00:00 GMT</pubDate></item>` +
	`<item><title>b</title><guid>b</guid><link>https://e.example/b</link><pubDate>Tue, 02 Jan 2024 00:00:00 GMT</pubDate></item>` +
	`<item><title>c</title><guid>c</guid><link>https://e.example/c</link></item>` +
	`</channel></rss>`

// fetchCycleIngests runs one real fetch cycle and fails the test unless it
// stored want articles.
func fetchCycleIngests(t *testing.T, n, want int) {
	t.Helper()
	before := articleTotal(t)
	if err := (&FetchCmd{}).fetchLoop(ctx, newFetchClient(1)); err != nil {
		t.Fatalf("cycle %d: %v", n, err)
	}
	if got := articleTotal(t) - before; got != want {
		t.Errorf("cycle %d ingested %d, want %d", n, got, want)
	}
}

// D92 (I, decision C), scenario 1: an operator repoints a feed at another URL
// of the same source (http to https, a feed moved, feedburner to the origin).
// `feed upd -u` resets the fetch state — the watermark too, so the dated
// items are no longer below it — and keeps the seen rows, so the fetch after
// the change ingests none of the items the old URL served, pool on (its rows)
// or off (its window).
func TestFetchOperatorRepointToTheSameSourceIngestsNothing(t *testing.T) {
	for _, dd := range []int{0, dedupDisabled} {
		t.Run(fmt.Sprintf("dd=%d", dd), func(t *testing.T) {
			db, _ := setupTestDB(t)
			allowLoopback(t)
			stubResolve(t, func(_ context.Context, u string) (string, error) { return u, nil })
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				fmt.Fprint(w, sameItemsRSS)
			}))
			t.Cleanup(srv.Close)
			f := &Feed{Title: "F", URL: srv.URL + "/old.xml", DedupDays: dd}
			seedFeed(t, db, f)

			fetchCycleIngests(t, 1, 3)
			if err := (&UpdCmd{ID: f.id, URL: new(srv.URL + "/new.xml")}).Run(); err != nil {
				t.Fatalf("feed upd -u: %v", err)
			}
			if got := reopenDB(t).Feeds()[f.id]; got.URL != srv.URL+"/new.xml" || got.Watermark != 0 || got.LastOK != 0 {
				t.Fatalf("premise: after feed upd -u the feed is at %q, watermark %d, last_ok %d; want the new URL and the fetch state reset",
					got.URL, got.Watermark, got.LastOK)
			}
			fetchCycleIngests(t, 2, 0)
		})
	}
}

// D92 (I, decision C): the `feed apply` revert loop. A feed applied at a
// page's URL is repointed by its first fetch to the feed the page links to
// (a discovery repoint). Re-applying the same document puts the page's URL
// back: an operator URL change, which resets the fetch state. The next fetch
// rediscovers the same feed and ingests nothing, pool on or off, every cycle
// the loop repeats.
func TestFetchFeedApplyRevertOfADiscoveredURLIngestsNothing(t *testing.T) {
	for _, dd := range []int{0, dedupDisabled} {
		t.Run(fmt.Sprintf("dd=%d", dd), func(t *testing.T) {
			setupTestDB(t)
			allowLoopback(t)
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/page" {
					w.Header().Set("Content-Type", "text/html")
					fmt.Fprint(w, `<!doctype html><html><head><link rel="alternate" type="application/rss+xml" href="/feed.xml"></head><body></body></html>`)
					return
				}
				fmt.Fprint(w, sameItemsRSS)
			}))
			t.Cleanup(srv.Close)
			page, feed := srv.URL+"/page", srv.URL+"/feed.xml"
			doc := fmt.Sprintf(`{"id":0,"title":"F","url":%q,"dedup_days":%d}`, page, dd)
			if err := applyFromString(t, fmt.Sprintf(`{"title":"F","url":%q,"dedup_days":%d}`, page, dd)); err != nil {
				t.Fatalf("feed apply (create): %v", err)
			}
			url := func() string {
				t.Helper()
				fs := reopenDB(t).Feeds()
				if len(fs) != 1 || fs[0] == nil {
					t.Fatalf("feeds = %v, want feed 0 alone", fs)
				}
				return fs[0].URL
			}

			fetchCycleIngests(t, 1, 3)
			for n := 2; n <= 3; n++ {
				if got := url(); got != feed {
					t.Fatalf("before apply %d: URL = %q, want the discovered %q — the premise of this test", n, got, feed)
				}
				if err := applyFromString(t, doc); err != nil {
					t.Fatalf("feed apply %d: %v", n, err)
				}
				if got := url(); got != page {
					t.Fatalf("after apply %d: URL = %q, want the page %q back", n, got, page)
				}
				fetchCycleIngests(t, n, 0)
			}
		})
	}
}

// A feed session evicts only its own flood cap (D75, EvictSeenCap): feed B's
// seen row past its horizon survives feed A's session, which stamped, and
// goes at the cycle end, whose full pass (EvictSeen) ages out every feed.
func TestFeedSessionLeavesOtherFeedsSeenRowsToTheCycleEnd(t *testing.T) {
	db, _ := setupTestDB(t)
	now := time.Now().UTC().Unix()
	a := &Feed{Title: "A", URL: "http://x/a"}
	b := &Feed{Title: "B", URL: "http://x/b"}
	seedFeed(t, db, a)
	seedFeed(t, db, b)
	stale := now/86400 - int64(b.dedupDays(reopenDB(t).DedupDays())) - 10
	storeSQL(t, `INSERT INTO seen(feed_id, hash, day) VALUES (?, 1, ?)`, b.id, stale)

	res := newCycle(now)
	snap, rec := snapFeed(t, a)
	snap.ETag, snap.LastOK = "e1", now
	snap.seenStamps = []uint32{7}
	o := &FetchCmd{}
	if _, err := o.commitFeed(ctx, res, o.workerPools(), rec); err != nil {
		t.Fatalf("commitFeed of feed A: %v", err)
	}
	rows := seenRows(t, a.id, b.id)
	if _, ok := rows[a.id][7]; !ok {
		t.Fatalf("feed A seen rows = %v, want hash 7: its session stamped", rows[a.id])
	}
	if got := rows[b.id]; len(got) != 1 || got[1] != stale {
		t.Fatalf("feed B seen rows after A's session = %v, want its row at day %d: a feed session evicts only its own flood cap", got, stale)
	}
	if err := o.closeCycle(ctx, res); err != nil {
		t.Fatalf("closeCycle: %v", err)
	}
	if got := seenRows(t, b.id)[b.id]; len(got) != 0 {
		t.Fatalf("feed B seen rows after the cycle end = %v, want none: the row at day %d is past the horizon", got, stale)
	}
}

// D77: the cycle end ages the seen pool on its first cycle of each UTC day
// (the day of its stamp, max(now, the floor)) and on no later one that day,
// across a restart too: a stale row written after the day's first cycle end
// survives the day's later ones and goes at the next day's first.
func TestCycleEndAgesTheSeenPoolOncePerUTCDay(t *testing.T) {
	db, _ := setupTestDB(t)
	b := &Feed{Title: "B", URL: "http://x/b"}
	seedFeed(t, db, b)
	// Noon two days ahead: every stamp is the floor, whatever the clock does
	// while the test runs.
	floor := (time.Now().UTC().Unix()/86400+2)*86400 + 43200
	stale := floor/86400 - int64(b.dedupDays(reopenDB(t).DedupDays())) - 10
	o := &FetchCmd{}
	cycleEnd := func(floor int64) {
		t.Helper()
		if err := o.closeCycle(ctx, newCycle(floor)); err != nil {
			t.Fatalf("closeCycle: %v", err)
		}
	}
	storeSQL(t, `INSERT INTO seen(feed_id, hash, day) VALUES (?, 1, ?)`, b.id, stale)
	cycleEnd(floor)
	if got := seenRows(t, b.id)[b.id]; len(got) != 0 {
		t.Fatalf("seen rows after the day's first cycle end = %v, want none", got)
	}
	storeSQL(t, `INSERT INTO seen(feed_id, hash, day) VALUES (?, 2, ?)`, b.id, stale)
	cycleEnd(floor)
	closeStore() // a restart
	cycleEnd(floor + 3600)
	if got := seenRows(t, b.id)[b.id]; len(got) != 1 || got[2] != stale {
		t.Fatalf("seen rows after the day's later cycle ends = %v, want hash 2 at day %d: the age pass runs once a day", got, stale)
	}
	cycleEnd(floor + 86400)
	if got := seenRows(t, b.id)[b.id]; len(got) != 0 {
		t.Fatalf("seen rows after the next day's first cycle end = %v, want none", got)
	}
}

// watchHitTitles lists every watch hit as "title:rule", by article id, then
// rule.
func watchHitTitles(t *testing.T) []string {
	t.Helper()
	other, conn := lockConn(t)
	defer other.Close()
	defer conn.Close()
	rows, err := conn.QueryContext(ctx, `SELECT a.title || ':' || h.rule FROM watch_hits h JOIN articles a ON a.id = h.article_id
ORDER BY h.article_id, h.rule`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var h string
		if err := rows.Scan(&h); err != nil {
			t.Fatal(err)
		}
		out = append(out, h)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// D77, Review Focus 3: a feed's articles are pre-matched, before its session,
// against the watch rules the cycle's snapshot read (each verdict rides its
// Prepared with the rule's name and spec); the session matches a rule edited
// or added since live and a rule removed since not at all, so the hits are
// those of the rules live in the session.
func TestCommitFeedPreMatchesAgainstTheSnapshotsRules(t *testing.T) {
	db, _ := setupTestDB(t)
	f := &Feed{Title: "F", URL: "http://x/f"}
	seedFeed(t, db, f)
	watchSet(t, "edited", "title=/alpha/i")
	watchSet(t, "kept", "title=/news/i")
	watchSet(t, "removed", "title=/./")
	o := &FetchCmd{}
	snap, err := o.snapshot(ctx, time.Now().UTC().Unix())
	if err != nil {
		t.Fatal(err)
	}
	watchSet(t, "edited", "title=/beta/i")
	watchSet(t, "added", "title=/weekly|alpha/i")
	if err := withDB(true, func(ctx context.Context, db *DB) error { return removeWatchRule(ctx, db, "removed") }); err != nil {
		t.Fatal(err)
	}

	res := newCycle(0)
	res.watch = snap.watch
	fsnap, rec := snapFeed(t, f)
	fsnap.newItems = []*Item{
		{Feed: fsnap, Title: "alpha news", Content: "a", Published: 1},
		{Feed: fsnap, Title: "beta weekly", Content: "b", Published: 2},
	}
	if _, err := o.commitFeed(ctx, res, o.workerPools(), rec); err != nil {
		t.Fatalf("commitFeed: %v", err)
	}
	for _, it := range fsnap.newItems {
		var rules []string
		for _, w := range it.prep.Watch {
			rules = append(rules, w.Name+" "+w.Spec)
		}
		if want := []string{"edited title=/alpha/i", "kept title=/news/i", "removed title=/./"}; !slices.Equal(rules, want) {
			t.Errorf("%q was pre-matched against %q, want the snapshot's rules %q", it.Title, rules, want)
		}
	}
	want := []string{"alpha news:added", "alpha news:kept", "beta weekly:added", "beta weekly:edited"}
	if got := watchHitTitles(t); !slices.Equal(got, want) {
		t.Errorf("hits = %q\nwant %q (the rules live in the session)", got, want)
	}
}

// D77 through a whole cycle: rules edited during the fan-out — after the
// snapshot read them, before the feed's session — are matched with the rules
// live in that session: the edited rule under its new spec, the removed one
// not at all, the untouched one as before.
func TestFetchCycleMatchesARuleEditedDuringTheFanOutLive(t *testing.T) {
	db, _ := setupTestDB(t)
	watchSet(t, "edited", "title=/nomatch/")
	watchSet(t, "kept", "title=/hello/i")
	watchSet(t, "removed", "title=/./")
	var once sync.Once
	url := hookedRSSServer(t, func() {
		once.Do(func() {
			if err := withDB(true, func(ctx context.Context, db *DB) error {
				if err := setWatchRule(ctx, db, "edited", "title=/Hello/"); err != nil {
					return err
				}
				return removeWatchRule(ctx, db, "removed")
			}); err != nil {
				t.Errorf("edit the rules during the fan-out: %v", err)
			}
		})
	})
	seedFeed(t, db, &Feed{Title: "F", URL: url})
	if err := runOnDemandCycle(ctx, nil, nil); err != nil {
		t.Fatal(err)
	}
	if got, want := watchHitTitles(t), []string{"Hello:edited", "Hello:kept"}; !slices.Equal(got, want) {
		t.Errorf("hits = %q, want %q (the rules live in the session)", got, want)
	}
}

// D4 across feed sessions: "B u2→u3, A u1→u2" in one cycle commits in either
// session order and never reaches UNIQUE. B always moves to u3; A takes u2
// only when B's session gave it up first (D74, the storage-collapse spec
// §2.5: a URL freed by an earlier commit may be taken), and keeps u1 when it
// commits first.
func TestCommitFeedRepointsNeverHitUnique(t *testing.T) {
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
			commitIn(t, newCycle(0), recs...)
			got := reopenDB(t).Feeds()
			if got[a.id].URL != tc.wantA || got[b.id].URL != "http://x/u3" {
				t.Fatalf("URLs = A %q, B %q; want A at %s, B moved to u3", got[a.id].URL, got[b.id].URL, tc.wantA)
			}
		})
	}
}

// D47: every fetch cycle end requests the asset sweep, not only one whose
// transaction zeroed a reference. A reference zeroed by a write whose sweep
// never ran (a crash between its COMMIT and the sweep: Store.Write never
// sweeps on its own) is collected by the next cycle, which zeroes nothing.
func TestFetchCycleEndAlwaysSweeps(t *testing.T) {
	db, dir := setupTestDB(t)
	allowLoopback(t)
	gone := &Feed{Title: "Gone", URL: "http://x/gone"}
	live := &Feed{Title: "Live", URL: rssServer(t)}
	seedFeed(t, db, gone)
	seedFeed(t, db, live)
	const key = "assets/ab/0123456789abcdef.png"
	p := writeAssetFile(t, dir, key)
	putArticles(t, &Item{Feed: gone, Title: "pic", Content: `<img src="` + key + `">`})
	s, err := openStore(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Write(ctx, func(tx *engine.Tx) error {
		_, err := tx.DeleteFeedBatch(ctx, gone.id, engine.ExpireBudget)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(p); err != nil {
		t.Fatalf("asset after the unswept delete: %v, want it still on disk", err)
	}
	if err := runOnDemandCycle(ctx, nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(p); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("asset after a fetch cycle: %v, want it swept at the cycle end (D47)", err)
	}
}

// assertStoreClean runs `drr store check`'s engine check and fails on any
// error: counters, ab against the owner sums, asset references, FTS.
func assertStoreClean(t *testing.T) {
	t.Helper()
	s, err := openStore(ctx)
	if err != nil {
		t.Fatal(err)
	}
	rep, err := s.Check(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !rep.OK() {
		var b strings.Builder
		_, _ = rep.WriteTo(&b)
		t.Fatalf("store check:\n%s", b.String())
	}
}

// mediaFixture seeds a feed whose fetch is the "asset-stub" ingest
// (feed_test.go) returning one article with an upload marker for a cache file,
// plus a plain RSS feed, and returns both feeds and the uploaded file's key.
func mediaFixture(t *testing.T) (media, plain *Feed, key, dir string) {
	t.Helper()
	db, dir := setupTestDB(t)
	allowLoopback(t)
	media = &Feed{Title: "Media", URL: "stub://media", Ingest: "#asset-stub"}
	plain = &Feed{Title: "Plain", URL: rssServer(t)}
	seedFeed(t, db, media)
	seedFeed(t, db, plain)
	writeCacheFile(t, globals.CacheDir, "pic.jpg", jpegBytes)
	pub := time.Unix(1_700_000_000, 0)
	assetStubItems = []*mod.RawItem{{GUID: 7, Title: "pic", Link: "https://x.example/7", Published: &pub,
		Content: `<p><img src="#/pic.jpg"></p>`}}
	t.Cleanup(func() { assetStubItems = nil })
	return media, plain, contentHashKey(".jpg", sha256.Sum256([]byte(jpegBytes))), dir
}

// holdWriterUntil takes the process's one write connection before a cycle
// starts and holds it until ready reports true, then runs act in that session
// and commits: act lands after a feed's fetch and before the feed's own write
// session, which waits for the connection meanwhile (D75). The fan-out needs
// no write connection, so the cycle runs up to its first commit. The returned
// func waits for the held session and fails the test on its error.
func holdWriterUntil(t *testing.T, ready func() bool, act func(ctx context.Context, db *DB) error) (wait func()) {
	t.Helper()
	held := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- withDB(true, func(ctx context.Context, db *DB) error {
			close(held)
			for deadline := time.Now().Add(10 * time.Second); !ready(); time.Sleep(5 * time.Millisecond) {
				if time.Now().After(deadline) {
					return errors.New("the feed never got ready")
				}
			}
			return act(ctx, db)
		})
	}()
	select {
	case <-held:
	case err := <-done:
		t.Fatalf("hold the write session: %v", err)
	}
	return func() {
		t.Helper()
		if err := <-done; err != nil {
			t.Errorf("held write session: %v", err)
		}
	}
}

// progressLog collects a cycle's onFeed reports, which arrive from the
// workers' goroutines.
type progressLog struct {
	mu   sync.Mutex
	byID map[int]feedProgress
}

func feedReports() *progressLog { return &progressLog{byID: map[int]feedProgress{}} }

func (l *progressLog) onFeed(p feedProgress) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.byID[p.ID] = p
}

func (l *progressLog) of(id int) feedProgress {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.byID[id]
}

// uploaded reports whether the media fixture's upload has landed: its feed is
// fetched, and its session is next (or waiting for the write connection).
func uploaded(dir, key string) func() bool {
	return func() bool {
		_, err := os.Stat(filepath.Join(dir, filepath.FromSlash(key)))
		return err == nil
	}
}

// D3: an asset a record's own upload produced, gone before the feed's write
// session, discards that record — no rows, no seen stamps, no fetch state —
// while another feed's record commits; the next cycle uploads it again and
// commits, charging the bytes to the feed whose articles reference them.
func TestFetchDiscardsARecordWhoseOwnAssetVanished(t *testing.T) {
	media, plain, key, dir := mediaFixture(t)
	wait := holdWriterUntil(t, uploaded(dir, key), func(context.Context, *DB) error {
		return os.Remove(filepath.Join(dir, filepath.FromSlash(key)))
	})
	reports := feedReports()
	err := runOnDemandCycle(ctx, nil, reports.onFeed)
	wait()
	if err != nil {
		t.Fatalf("cycle 1: %v", err)
	}
	// D90: a discarded record keeps its cache sources for the retry below.
	if _, err := os.Stat(filepath.Join(globals.CacheDir, "pic.jpg")); err != nil {
		t.Fatalf("discarded record's source: %v, want kept", err)
	}
	// The report is the session's outcome: nothing stored, and why.
	if p := reports.of(media.id); p.New != 0 || !strings.HasPrefix(p.Error, "discarded: ") {
		t.Fatalf("media feed reported %+v; want new 0 and the discard as its error", p)
	}
	if p := reports.of(plain.id); p.New != 1 || p.Error != "" {
		t.Fatalf("plain feed reported %+v; want its one article stored", p)
	}
	got := reopenDB(t).Feeds()
	if f := got[media.id]; f.Total != 0 || f.LastOK != 0 || f.AssetBytes != 0 {
		t.Fatalf("media feed after a vanished asset: total %d, last_ok %d, ab %d; want the record discarded",
			f.Total, f.LastOK, f.AssetBytes)
	}
	if got[plain.id].Total != 1 {
		t.Fatalf("plain feed total = %d, want its record committed", got[plain.id].Total)
	}
	if rows := seenRows(t, media.id); len(rows[media.id]) != 0 {
		t.Fatalf("media feed seen rows = %v, want none", rows[media.id])
	}

	if err := runOnDemandCycle(ctx, nil, nil); err != nil {
		t.Fatalf("cycle 2: %v", err)
	}
	f := reopenDB(t).Feeds()[media.id]
	if f.Total != 1 || f.AssetBytes != int64(len(jpegBytes)) {
		t.Fatalf("media feed after the retry: total %d, ab %d; want 1 and %d", f.Total, f.AssetBytes, len(jpegBytes))
	}
	assertStoreClean(t)
}

// D90: a committed record's cache sources are removed at the cycle end; the
// article keeps its key, which the store holds.
func TestFetchRemovesConsumedSourcesAtCycleEnd(t *testing.T) {
	media, _, key, dir := mediaFixture(t)
	src := filepath.Join(globals.CacheDir, "pic.jpg")
	if err := runOnDemandCycle(ctx, nil, nil); err != nil {
		t.Fatalf("cycle: %v", err)
	}
	if _, err := os.Stat(src); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("consumed source after the cycle: %v, want removed", err)
	}
	if _, err := os.Stat(filepath.Join(dir, filepath.FromSlash(key))); err != nil {
		t.Fatalf("asset %s in the store: %v, want present", key, err)
	}
	if f := reopenDB(t).Feeds()[media.id]; f.Total != 1 || f.AssetBytes != int64(len(jpegBytes)) {
		t.Fatalf("media feed: total %d, ab %d; want 1 and %d", f.Total, f.AssetBytes, len(jpegBytes))
	}
	assertStoreClean(t)
}

// D90: a feed whose session fails keeps its sources: the next cycle re-collects
// the same items and reuses the cache instead of downloading again.
func TestFetchFailedCommitKeepsConsumedSources(t *testing.T) {
	media, _, _, _ := mediaFixture(t)
	src := filepath.Join(globals.CacheDir, "pic.jpg")
	untrap := commitTrapWhen(t, fmt.Sprintf("NEW.id = %d", media.id))
	if err := runOnDemandCycle(ctx, nil, nil); err == nil || !strings.Contains(err.Error(), "FOREIGN KEY constraint failed") {
		t.Fatalf("cycle = %v, want the failed COMMIT", err)
	}
	if _, err := os.Stat(src); err != nil {
		t.Fatalf("source after the failed session: %v, want kept", err)
	}
	untrap()
	if err := runOnDemandCycle(ctx, nil, nil); err != nil {
		t.Fatalf("retry cycle: %v", err)
	}
	if _, err := os.Stat(src); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("source after the retry's commit: %v, want removed", err)
	}
	if f := reopenDB(t).Feeds()[media.id]; f.Total != 1 {
		t.Fatalf("media feed total = %d, want 1", f.Total)
	}
}

// assertServedKey fails unless feed id stored exactly one article and that
// article references key. An upload that found its source gone declines the
// marker (it names no file), so the article would keep "#/pic.jpg" instead.
func assertServedKey(t *testing.T, id int, key string) {
	t.Helper()
	var got []string
	for _, a := range storedArticles(t) {
		if a.FeedID == id {
			got = append(got, a.Content)
		}
	}
	if len(got) != 1 || !strings.Contains(got[0], key) {
		t.Fatalf("feed %d's articles = %q, want one referencing %s: its cache source was gone before its upload", id, got, key)
	}
}

// D102, through a whole cycle: asset-peek predicts the processed
// format (AVIF) and asset-process fails, so the original JPEG goes up under
// the key of its own type, the stored article references that key, and
// nothing is stored under the key the peek predicted.
func TestFetchProcessFailureStoresTheOriginalUnderItsOwnType(t *testing.T) {
	media, _, key, dir := mediaFixture(t)
	globals.AssetPeek = fakePeek(t, `{"mimetype":"image/avif","extension":"avif","supported":true}`)
	globals.AssetProcess = fakeProcess(t, "echo boom >&2\nexit 1")
	if err := runOnDemandCycle(ctx, []int{media.id}, nil); err != nil {
		t.Fatalf("cycle: %v", err)
	}
	assertServedKey(t, media.id, key)
	if got, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(key))); err != nil || string(got) != jpegBytes {
		t.Fatalf("stored %s = %q, %v; want the original JPEG", key, got, err)
	}
	if ct := assetContentType(key); ct != "image/jpeg" {
		t.Errorf("served as %q, want image/jpeg", ct)
	}
	predicted := contentHashKey(".avif", sha256.Sum256([]byte(jpegBytes)))
	if _, err := os.Stat(filepath.Join(dir, filepath.FromSlash(predicted))); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the peek's key %s: %v, want nothing stored under it", predicted, err)
	}
	assertStoreClean(t)
}

// D90: the removal waits for the cycle end, not the feed's commit, so a second
// feed of the same cycle referencing the same cache file still uploads (or
// claims) it. Both feeds use the asset-stub strategy, which hands each caller
// its own copy of the same item. One worker runs the two feeds one after the
// other, so the second fetches only once the first has committed: a source
// removed at the first commit would leave the second's marker naming no file.
func TestFetchSharedSourceServesEveryFeedBeforeRemoval(t *testing.T) {
	media, _, key, dir := mediaFixture(t)
	globals.Workers = 1
	second := &Feed{Title: "Media 2", URL: "stub://media2", Ingest: "#asset-stub"}
	seedFeed(t, reopenDB(t), second)
	src := filepath.Join(globals.CacheDir, "pic.jpg")
	logs := captureLogs(t)
	if err := runOnDemandCycle(ctx, []int{media.id, second.id}, nil); err != nil {
		t.Fatalf("cycle: %v", err)
	}
	for _, id := range []int{media.id, second.id} {
		assertServedKey(t, id, key)
	}
	got := reopenDB(t).Feeds()
	// A key is charged to ONE owner (spec §3.4: the first feed to reference
	// it), so the two feeds' asset bytes sum to the file's size.
	if ab := got[media.id].AssetBytes + got[second.id].AssetBytes; ab != int64(len(jpegBytes)) {
		t.Fatalf("asset bytes charged across both feeds = %d, want %d", ab, len(jpegBytes))
	}
	if _, err := os.Stat(src); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("shared source after the cycle: %v, want removed", err)
	}
	if strings.Contains(logs.String(), "remove consumed cache source") {
		t.Fatalf("the shared source's second removal warned:\n%s", logs)
	}
	if _, err := os.Stat(filepath.Join(dir, filepath.FromSlash(key))); err != nil {
		t.Fatalf("asset %s in the store: %v, want present", key, err)
	}
	assertStoreClean(t)
}

// D90: kept wins. Two feeds of one cycle share a cache file; one commits, the
// other's record is not committed — its session fails (a real failed COMMIT
// on its row) or a guard discards it (a peer advanced its fetch state before
// its session). That record keeps the file for its retry, so the committed
// one's consumption does not remove it; the retry commits the second feed
// with the key, and the file goes at that cycle's end.
func TestFetchSourceSharedWithAnUncommittedRecordIsKept(t *testing.T) {
	for _, tc := range []struct {
		name string
		// arrange sets the second feed's record up to fail or be discarded
		// in the first cycle, and returns what undoes it after that cycle.
		arrange func(t *testing.T, second *Feed, dir, key string) (after func())
		wantErr bool
	}{
		{"a failed session", func(t *testing.T, second *Feed, _, _ string) func() {
			return commitTrapWhen(t, fmt.Sprintf("NEW.id = %d", second.id))
		}, true},
		{"a guard discard", func(t *testing.T, second *Feed, dir, key string) func() {
			// Every session waits for the held write connection, so the
			// edit lands before the second feed's session, whichever feed
			// uploaded first.
			return holdWriterUntil(t, uploaded(dir, key), func(ctx context.Context, db *DB) error {
				return editIn(ctx, db, second.id, func(f *Feed) { f.ETag = `"peer"` })
			})
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			media, _, key, dir := mediaFixture(t)
			second := &Feed{Title: "Media 2", URL: "stub://media2", Ingest: "#asset-stub"}
			seedFeed(t, reopenDB(t), second)
			src := filepath.Join(globals.CacheDir, "pic.jpg")
			only := []int{media.id, second.id}
			after := tc.arrange(t, second, dir, key)
			err := runOnDemandCycle(ctx, only, nil)
			after()
			if tc.wantErr != (err != nil) || err != nil && !strings.Contains(err.Error(), fmt.Sprintf("commit feed %d: ", second.id)) {
				t.Fatalf("cycle = %v, want an error %v, from feed %d's session", err, tc.wantErr, second.id)
			}
			assertServedKey(t, media.id, key)
			if n := feedTotal(t, second.id); n != 0 {
				t.Fatalf("second feed total = %d, want its record not committed", n)
			}
			if _, err := os.Stat(src); err != nil {
				t.Fatalf("shared source after the cycle: %v, want kept for the uncommitted record's retry", err)
			}
			if err := runOnDemandCycle(ctx, only, nil); err != nil {
				t.Fatalf("retry cycle: %v", err)
			}
			assertServedKey(t, second.id, key)
			if _, err := os.Stat(src); !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("shared source after the retry committed: %v, want removed", err)
			}
			assertStoreClean(t)
		})
	}
}

// D90: the fetch cycles of one process overlap (the reader's fetch button and
// drr_fetch beside the --interval loop) and share the cache dir, so a cycle's
// end leaves what its records consumed to the end of the last cycle active.
// Cycle Y's feed has the shared file's marker and is held in an external pipe
// step, before its upload; cycle X, over a feed sharing the file, runs to its
// end meanwhile. The file survives X's end, Y's article stores the key (a
// source removed under it would leave the "#/pic.jpg" marker), and the file
// goes once Y, the last cycle, ends: one removal, logged once.
func TestFetchOverlappingCyclesRemoveASharedSourceAtTheLastEnd(t *testing.T) {
	media, _, key, _ := mediaFixture(t)
	gates := t.TempDir()
	inPipe, gate := filepath.Join(gates, "in-pipe"), filepath.Join(gates, "gate")
	held := &Feed{Title: "Held", URL: "stub://held", Ingest: "#asset-stub",
		Pipe: []string{fmt.Sprintf(`touch '%s'; while [ ! -e '%s' ]; do sleep 0.01; done; cat`, inPipe, gate)}}
	seedFeed(t, reopenDB(t), held)
	src := filepath.Join(globals.CacheDir, "pic.jpg")
	openGate := sync.OnceFunc(func() {
		if err := os.WriteFile(gate, nil, 0o600); err != nil {
			t.Errorf("open the gate: %v", err)
		}
	})
	logs := captureLogs(t)

	wait := startCycle(t, []int{held.id}, nil, openGate)
	eventually(t, "the held feed in its pipe step", func() bool {
		_, err := os.Stat(inPipe)
		return err == nil
	})
	if err := runOnDemandCycle(ctx, []int{media.id}, nil); err != nil {
		t.Fatalf("cycle X: %v", err)
	}
	assertServedKey(t, media.id, key)
	if _, err := os.Stat(src); err != nil {
		t.Fatalf("shared source after cycle X ended beside the held cycle: %v, want kept for the held feed", err)
	}
	openGate()
	if err := wait(); err != nil {
		t.Fatalf("cycle Y: %v", err)
	}
	assertServedKey(t, held.id, key)
	if _, err := os.Stat(src); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("shared source after the last cycle ended: %v, want removed", err)
	}
	if n := strings.Count(logs.String(), `msg="consumed cache sources removed" removed=1`); n != 1 {
		t.Errorf("removal lines = %d, want one, from the last cycle's end:\n%s", n, logs)
	}
	assertStoreClean(t)
}

// D90: a cycle that fails before its fan-out still leaves the process's
// registry of consumed sources (the deferred leave a panic takes too), or no
// later cycle would ever be the last one and nothing would be removed again.
func TestFetchCycleFailedBeforeItsFanOutLeavesTheRegistry(t *testing.T) {
	mediaFixture(t)
	cacheDir := globals.CacheDir
	blocker := filepath.Join(t.TempDir(), "blocker")
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	globals.CacheDir = filepath.Join(blocker, "cache") // a file stands where its parent should be
	if err := runOnDemandCycle(ctx, nil, nil); err == nil || !strings.Contains(err.Error(), "create asset cache dir") {
		t.Fatalf("cycle = %v, want the cache dir's creation to fail", err)
	}
	globals.CacheDir = cacheDir
	if err := runOnDemandCycle(ctx, nil, nil); err != nil {
		t.Fatalf("cycle: %v", err)
	}
	if _, err := os.Stat(filepath.Join(cacheDir, "pic.jpg")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("consumed source after the next cycle: %v, want removed: the failed cycle never left", err)
	}
}

// D90: the sources a cycle's feed sessions committed are removed whatever its
// cycle-end session does: their articles are durable already. The trap is a
// real condition only the cycle end meets: it alone deletes articles (its
// expiry pass), and a trigger on that delete fails its COMMIT.
func TestFetchFailedCycleEndStillRemovesConsumedSources(t *testing.T) {
	media, _, key, _ := mediaFixture(t)
	old := &Feed{Title: "Old", URL: "http://x/old", ExpireDays: 1}
	seedFeed(t, reopenDB(t), old)
	putArticlesAt(t, time.Now().UTC().Unix()-3*86400, &Item{Feed: old, Title: "stale", Content: "c"})
	storeSQL(t, `CREATE TABLE commit_trap(feed INTEGER REFERENCES feeds(id) DEFERRABLE INITIALLY DEFERRED)`)
	storeSQL(t, `CREATE TRIGGER commit_trap AFTER DELETE ON articles BEGIN INSERT INTO commit_trap VALUES (-1); END`)
	closeStore() // the next open prepares its statements over the new schema
	err := runOnDemandCycle(ctx, []int{media.id}, nil)
	if err == nil || !strings.Contains(err.Error(), "FOREIGN KEY constraint failed") || strings.Contains(err.Error(), "commit feed") {
		t.Fatalf("cycle = %v, want the cycle end's failed COMMIT alone", err)
	}
	assertServedKey(t, media.id, key)
	if n := feedTotal(t, old.id); n != 1 {
		t.Fatalf("old feed total = %d, want its stale article kept: the cycle end rolled back", n)
	}
	if _, err := os.Stat(filepath.Join(globals.CacheDir, "pic.jpg")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("consumed source after a failed cycle end: %v, want removed: the session that consumed it committed", err)
	}
}

// D3: keys that only appear in feed-supplied content never gate. A feed whose
// articles name an assets/ key that does not exist commits every cycle; the
// key is counted (size 0) and charges nothing.
func TestFetchFeedSuppliedAssetKeysNeverGate(t *testing.T) {
	db, _ := setupTestDB(t)
	f := &Feed{Title: "Phantom", URL: "stub://phantom", Ingest: "#asset-stub"}
	seedFeed(t, db, f)
	const phantom = "assets/ab/0123456789abcdef.png"
	t.Cleanup(func() { assetStubItems = nil })
	for cycle := 1; cycle <= 2; cycle++ {
		pub := time.Unix(1_700_000_000+int64(cycle), 0)
		assetStubItems = []*mod.RawItem{{GUID: uint32(cycle), Title: fmt.Sprintf("a%d", cycle), Published: &pub,
			Content: `<p><img src="` + phantom + `"></p>`}}
		if err := runOnDemandCycle(ctx, nil, nil); err != nil {
			t.Fatalf("cycle %d: %v", cycle, err)
		}
		if got := feedTotal(t, f.id); got != cycle {
			t.Fatalf("after cycle %d: total %d, want %d (a feed-supplied key must not gate)", cycle, got, cycle)
		}
	}
	for _, a := range storedArticles(t) {
		if !strings.Contains(a.Content, phantom) {
			t.Fatalf("stored content %q lost the key: the test would gate nothing", a.Content)
		}
	}
	if ab := reopenDB(t).Feeds()[f.id].AssetBytes; ab != 0 {
		t.Fatalf("ab = %d, want 0 for a key no file backs", ab)
	}
	assertStoreClean(t)
}

// D3: bytes the fan-out uploaded for a record a guard then discarded are
// charged to no feed. The file stays (content-addressed), and the next cycle,
// which finds it already stored (UploadCacheRef reports 0 bytes), commits the
// record and charges the stat's size to the feed whose articles reference it:
// ab is charged by the feed's write session, never by the upload.
func TestFetchChargesNobodyForADiscardedRecordsUpload(t *testing.T) {
	media, plain, key, dir := mediaFixture(t)
	// Another fetch of the media feed commits first: the record's guard
	// (fetch state advanced) discards it.
	wait := holdWriterUntil(t, uploaded(dir, key), func(ctx context.Context, db *DB) error {
		return editIn(ctx, db, media.id, func(f *Feed) { f.LastOK = 555 })
	})
	err := runOnDemandCycle(ctx, nil, nil)
	wait()
	if err != nil {
		t.Fatal(err)
	}
	for id, f := range reopenDB(t).Feeds() {
		if f.AssetBytes != 0 {
			t.Errorf("feed %d ab = %d, want 0: a discarded record's upload charges nobody", id, f.AssetBytes)
		}
	}
	if got := feedTotal(t, media.id); got != 0 {
		t.Fatalf("media total = %d, want the record discarded", got)
	}
	if got := feedTotal(t, plain.id); got != 1 {
		t.Fatalf("plain total = %d, want 1", got)
	}
	if _, err := os.Stat(filepath.Join(dir, filepath.FromSlash(key))); err != nil {
		t.Fatalf("the discarded record's upload: %v, want it kept on disk", err)
	}

	if err := runOnDemandCycle(ctx, nil, nil); err != nil {
		t.Fatalf("retry: %v", err)
	}
	if f := reopenDB(t).Feeds()[media.id]; f.Total != 1 || f.AssetBytes != int64(len(jpegBytes)) {
		t.Fatalf("media feed after the retry: total %d ab %d; want 1, %d", f.Total, f.AssetBytes, len(jpegBytes))
	}
	assertStoreClean(t)
}

// D11 at the gate: a stat that fails with anything but ENOENT aborts the
// feed's whole write session — nothing of that feed commits — while the other
// feed commits, the cycle runs to its end and returns the error; the next
// cycle commits the failed feed. The media feed's upload lands, then its shard
// directory loses search permission, so the gate's stat answers EACCES.
func TestFetchStatErrorAbortsThatFeedsSession(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions: a shard without search permission cannot fail the stat")
	}
	media, plain, key, dir := mediaFixture(t)
	shard := filepath.Dir(filepath.Join(dir, filepath.FromSlash(key)))
	t.Cleanup(func() { _ = os.Chmod(shard, 0o750) }) // before TempDir's removal
	wait := holdWriterUntil(t, uploaded(dir, key), func(context.Context, *DB) error {
		return os.Chmod(shard, 0)
	})
	reports := feedReports()
	err := runOnDemandCycle(ctx, nil, reports.onFeed)
	wait()
	if !errors.Is(err, fs.ErrPermission) {
		t.Fatalf("cycle with a failing stat = %v, want an error wrapping EACCES", err)
	}
	if p := reports.of(media.id); p.New != 0 || !strings.Contains(p.Error, "permission denied") {
		t.Fatalf("media feed reported %+v; want new 0 and its session's error", p)
	}
	if err := os.Chmod(shard, 0o750); err != nil {
		t.Fatal(err)
	}
	got := reopenDB(t).Feeds()
	if f := got[media.id]; f.Total != 0 || f.LastOK != 0 {
		t.Fatalf("media feed after its aborted session: total %d, last_ok %d; want nothing committed", f.Total, f.LastOK)
	}
	if f := got[plain.id]; f.Total != 1 || f.LastOK == 0 {
		t.Fatalf("plain feed: total %d, last_ok %d; want its own session committed", f.Total, f.LastOK)
	}
	if err := runOnDemandCycle(ctx, nil, nil); err != nil {
		t.Fatalf("retry: %v", err)
	}
	if feedTotal(t, media.id) != 1 || feedTotal(t, plain.id) != 1 {
		t.Fatalf("totals after the retry = %d, %d; want 1, 1", feedTotal(t, media.id), feedTotal(t, plain.id))
	}
	assertStoreClean(t)
}

// hookedRSSServer is rssServer (one dateless article, sampleRSS) running hook
// first on every request: hook runs while the cycle's fan-out is in flight.
func hookedRSSServer(t *testing.T, hook func()) string {
	t.Helper()
	allowLoopback(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hook()
		w.Header().Set("Content-Type", "application/rss+xml")
		w.Write([]byte(sampleRSS))
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// downServer answers every request 500: a feed whose fetch fails.
func downServer(t *testing.T) string {
	t.Helper()
	allowLoopback(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "down", http.StatusInternalServerError)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// Spec §8: a mark and a save committed between the cycle's snapshot and the
// feed's write session leave every counter equal to a recount, and the saved
// row survives the cycle end's expiry pass that deletes its unsaved, read
// neighbour.
func TestFetchMarkDuringTheFanOutKeepsCountersExact(t *testing.T) {
	db, _ := setupTestDB(t)
	f := &Feed{Title: "F", ExpireDays: 1}
	var once sync.Once
	f.URL = hookedRSSServer(t, func() {
		once.Do(func() {
			if err := withDB(true, func(ctx context.Context, db *DB) error {
				if _, err := db.Tx().MarkRead(ctx, []int64{1, 2}, true); err != nil {
					return err
				}
				_, _, err := db.Tx().SetSaved(ctx, 0, true)
				return err
			}); err != nil {
				t.Errorf("mark during the fan-out: %v", err)
			}
		})
	})
	seedFeed(t, db, f)
	now := time.Now().UTC().Unix()
	putArticlesAt(t, now-3*86400, &Item{Feed: f, Title: "keep", Content: "a"}, &Item{Feed: f, Title: "drop", Content: "b"})
	putArticlesAt(t, now-3600, &Item{Feed: f, Title: "recent", Content: "c"})

	if err := runOnDemandCycle(ctx, nil, nil); err != nil {
		t.Fatal(err)
	}
	var titles []string
	for _, a := range storedArticles(t) {
		titles = append(titles, a.Title)
	}
	if !slices.Equal(titles, []string{"keep", "recent", "Hello"}) {
		t.Fatalf("stored = %v, want [keep recent Hello] (the saved row survives; the read one expires)", titles)
	}
	got := reopenDB(t).Feeds()[f.id]
	if got.Total != 3 || got.Unread != 2 || got.Saved != 1 {
		t.Fatalf("counters = total %d unread %d saved %d; want 3, 2, 1", got.Total, got.Unread, got.Saved)
	}
	assertStoreClean(t)
}

// Spec §2.3: the fan-out holds no transaction. While the feed server answers,
// another connection can take the write lock and truncate the WAL — which a
// read transaction left open across the network I/O would pin.
func TestFetchFanOutHoldsNoTransaction(t *testing.T) {
	db, dir := setupTestDB(t)
	var probed atomic.Bool
	url := hookedRSSServer(t, func() {
		other, err := sql.Open("sqlite", "file:"+filepath.Join(dir, engine.FileName)+"?mode=rw&_pragma=busy_timeout(0)")
		if err != nil {
			t.Errorf("open a second connection: %v", err)
			return
		}
		defer other.Close()
		conn, err := other.Conn(ctx)
		if err != nil {
			t.Errorf("connect: %v", err)
			return
		}
		defer conn.Close()
		if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
			t.Errorf("BEGIN IMMEDIATE during the fan-out: %v (a write transaction is open)", err)
		} else if _, err := conn.ExecContext(ctx, "ROLLBACK"); err != nil {
			t.Errorf("ROLLBACK: %v", err)
		}
		var busy, frames, done int
		if err := conn.QueryRowContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)").Scan(&busy, &frames, &done); err != nil || busy != 0 {
			t.Errorf("wal_checkpoint(TRUNCATE) during the fan-out: busy %d, err %v; want it to complete (no transaction pins the WAL)", busy, err)
		}
		probed.Store(true)
	})
	f := &Feed{Title: "F", URL: url}
	seedFeed(t, db, f)
	if err := runOnDemandCycle(ctx, nil, nil); err != nil {
		t.Fatal(err)
	}
	if !probed.Load() || feedTotal(t, f.id) != 1 {
		t.Fatalf("probed %v, total %d; want the probe run and the article stored", probed.Load(), feedTotal(t, f.id))
	}
}

// commitTrap makes the next write that updates a feed fail at its COMMIT, a
// real one: a trigger inserts a dangling reference under a deferred foreign
// key, which SQLite checks only when the transaction commits (the store runs
// with foreign_keys on). The returned func removes the trap.
func commitTrap(t *testing.T) func() {
	t.Helper()
	return commitTrapWhen(t, "")
}

// commitTrapWhen is commitTrap for the writes that update a feed row matching
// cond, an SQL condition over the updated row (NEW); "" matches every row.
func commitTrapWhen(t *testing.T, cond string) func() {
	t.Helper()
	when := ""
	if cond != "" {
		when = "WHEN " + cond + " "
	}
	for _, q := range []string{
		`CREATE TABLE commit_trap(feed INTEGER REFERENCES feeds(id) DEFERRABLE INITIALLY DEFERRED)`,
		`CREATE TRIGGER commit_trap AFTER UPDATE ON feeds ` + when + `BEGIN INSERT INTO commit_trap VALUES (-1); END`,
	} {
		storeSQL(t, q)
	}
	closeStore() // the next open prepares its statements over the new schema
	return func() {
		storeSQL(t, `DROP TRIGGER commit_trap`)
		storeSQL(t, `DROP TABLE commit_trap`)
		closeStore()
	}
}

// cycleEndCommitTrap is commitTrap for the cycle end: its session appends
// nothing and writes only settings (fetched_at), never a feed row, so the trap
// fires on a settings update. The returned func removes it.
func cycleEndCommitTrap(t *testing.T) func() {
	t.Helper()
	for _, q := range []string{
		`CREATE TABLE commit_trap(feed INTEGER REFERENCES feeds(id) DEFERRABLE INITIALLY DEFERRED)`,
		`CREATE TRIGGER commit_trap AFTER UPDATE ON settings BEGIN INSERT INTO commit_trap VALUES (-1); END`,
	} {
		storeSQL(t, q)
	}
	closeStore() // the next open prepares its statements over the new schema
	return func() {
		storeSQL(t, `DROP TRIGGER commit_trap`)
		storeSQL(t, `DROP TABLE commit_trap`)
		closeStore()
	}
}

// A cycle end whose session fails still sweeps the leftovers (as before D89)
// and does not consume the day: the day's first COMMITTED cycle end runs
// both sweeps.
func TestCloseCycleFailedSessionDoesNotConsumeTheSweepDay(t *testing.T) {
	dir := testGlobals(t, Globals{CacheMaxAge: 24 * time.Hour})
	openDB(t)
	o := &FetchCmd{}
	day1 := time.Now().UTC().Unix() + 86400 // a floor ahead of the clock pins the stamp
	leftover := plantLeftover(t, dir, "df", "df1fc9a9e3edc324.mp4.tmp.780692.247", 30*time.Hour)
	cache1 := filepath.Join(globals.CacheDir, "tg", "one.mp4")
	writeAged(t, cache1, 48*time.Hour)

	disarm := cycleEndCommitTrap(t)
	err := o.closeCycle(ctx, newCycle(day1))
	if err == nil || !strings.Contains(err.Error(), "FOREIGN KEY constraint failed") {
		t.Fatalf("closeCycle over the trap = %v, want the failed COMMIT", err)
	}
	if !gone(leftover) {
		t.Errorf("stale leftover %s survived a failed cycle end", leftover)
	}
	if gone(cache1) {
		t.Errorf("cache file %s swept after a failed cycle end", cache1)
	}

	disarm()
	cache2 := filepath.Join(globals.CacheDir, "tg", "two.mp4")
	writeAged(t, cache2, 48*time.Hour)
	if err := o.closeCycle(ctx, newCycle(day1)); err != nil {
		t.Fatalf("closeCycle: %v", err)
	}
	if !gone(cache1) || !gone(cache2) {
		t.Errorf("the day's first committed cycle end left cache files behind (one gone=%v, two gone=%v)", gone(cache1), gone(cache2))
	}
}

// D12: a feed session whose COMMIT fails fires none of its alerts and passes
// its notify turn on, so a later cycle's alert is delivered rather than
// waiting forever. Its report keeps the failed fetch's error beside the
// session's: neither was saved.
func TestFetchFailedCommitFiresNoAlertAndReleasesItsTurn(t *testing.T) {
	db, dir := setupTestDB(t)
	alerts := filepath.Join(dir, "notify.log")
	globals.Notify = `echo "$SRR_NOTIFY_FEED_ID $SRR_NOTIFY_EVENT" >> '` + alerts + `'`
	globals.NotifyAfter = 1
	f := &Feed{Title: "Down", URL: downServer(t)}
	seedFeed(t, db, f)

	untrap := commitTrap(t)
	reports := feedReports()
	if err := runOnDemandCycle(ctx, nil, reports.onFeed); err == nil || !strings.Contains(err.Error(), "FOREIGN KEY constraint failed") {
		t.Fatalf("cycle = %v, want the failed COMMIT", err)
	}
	p := reports.of(f.id)
	if fetchErr, commitErr, ok := strings.Cut(strings.TrimPrefix(p.Error, "fetch: "), "; commit: "); !strings.HasPrefix(p.Error, "fetch: ") ||
		!ok || !strings.Contains(fetchErr, "500") || !strings.Contains(commitErr, "FOREIGN KEY constraint failed") {
		t.Errorf("feed reported %q, want \"fetch: <its HTTP 500>; commit: <the failed COMMIT>\"", p.Error)
	}
	if b, _ := os.ReadFile(alerts); len(b) != 0 {
		t.Fatalf("alerts after a failed COMMIT = %q, want none", b)
	}
	if got := reopenDB(t).Feeds()[f.id]; got.FailStreak != 0 {
		t.Fatalf("fail streak after the failed COMMIT = %d, want 0 (nothing committed)", got.FailStreak)
	}
	untrap()

	done := make(chan error, 1)
	go func() { done <- runOnDemandCycle(ctx, nil, nil) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the next cycle is stuck: the failed cycle never passed its notify turn on")
	}
	b, err := os.ReadFile(alerts)
	if err != nil || strings.TrimSpace(string(b)) != fmt.Sprintf("%d fail", f.id) {
		t.Fatalf("alerts = %q (%v), want one fail alert for feed %d", b, err, f.id)
	}
}

// A record a guard discards alerts nothing (D12, D75): its crossing is not the
// stored one. Feed A's fetch crosses the fail threshold, but another session
// advances A's fetch state while A's server is answering, so A's record is
// discarded; feed B crosses too and commits, and its alert is the only one.
func TestFetchGuardDiscardedRecordAlertsNothing(t *testing.T) {
	db, dir := setupTestDB(t)
	allowLoopback(t)
	alerts := filepath.Join(dir, "notify.log")
	globals.Notify = `echo "$SRR_NOTIFY_FEED_ID $SRR_NOTIFY_EVENT" >> '` + alerts + `'`
	globals.NotifyAfter = 1
	dbPath := filepath.Join(dir, engine.FileName)
	var a *Feed
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/a" {
			if err := storeExec(dbPath, `UPDATE feeds SET last_ok = 555 WHERE id = ?`, a.id); err != nil {
				t.Errorf("advance feed A's fetch state during its fetch: %v", err)
			}
		}
		http.Error(w, "down", http.StatusInternalServerError)
	}))
	t.Cleanup(srv.Close)
	a = &Feed{Title: "A", URL: srv.URL + "/a"}
	b := &Feed{Title: "B", URL: srv.URL + "/b"}
	seedFeed(t, db, a)
	seedFeed(t, db, b)
	logs := captureLogs(t)

	if err := runOnDemandCycle(ctx, nil, nil); err != nil {
		t.Fatalf("cycle: %v", err)
	}
	if !strings.Contains(logs.String(), "another fetch advanced this feed during the fan-out") {
		t.Fatalf("feed A's record was not discarded:\n%s", logs)
	}
	if got, want := alertLines(t, alerts), []string{fmt.Sprintf("%d fail", b.id)}; !slices.Equal(got, want) {
		t.Fatalf("alerts = %q, want %q: none for the discarded record", got, want)
	}
	if got := reopenDB(t).Feeds()[a.id]; got.FailStreak != 0 || got.LastOK != 555 {
		t.Fatalf("feed A: fail streak %d, last_ok %d; want the other session's state, 0 and 555", got.FailStreak, got.LastOK)
	}
}

// Expiry inside the fetch cycle (spec §3.5): at the cycle end, articles past
// their feed's window are deleted with their counters and content bytes, and
// the sweep after it unlinks an asset only they referenced while a shared one
// survives.
func TestFetchCycleExpiresArticles(t *testing.T) {
	db, dir := setupTestDB(t)
	allowLoopback(t)
	f := &Feed{Title: "F", URL: rssServer(t), ExpireDays: 1}
	seedFeed(t, db, f)
	const only, shared = "assets/aa/00000000000000a1.jpg", "assets/aa/00000000000000a2.jpg"
	onlyPath := writeAssetFile(t, dir, only)
	sharedPath := writeAssetFile(t, dir, shared)
	now := time.Now().UTC().Unix()
	putArticlesAt(t, now-3*86400, &Item{Feed: f, Title: "old", Content: `<img src="` + only + `"><img src="` + shared + `">`})
	putArticlesAt(t, now-3600, &Item{Feed: f, Title: "recent", Content: `<img src="` + shared + `">`})

	if err := runOnDemandCycle(ctx, nil, nil); err != nil {
		t.Fatal(err)
	}
	var titles []string
	for _, a := range storedArticles(t) {
		titles = append(titles, a.Title)
	}
	if !slices.Equal(titles, []string{"recent", "Hello"}) {
		t.Fatalf("stored = %v, want [recent Hello]", titles)
	}
	if n := feedTotal(t, f.id); n != 2 {
		t.Fatalf("total = %d, want 2", n)
	}
	if _, err := os.Stat(onlyPath); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the expired article's own asset: %v, want it unlinked by the sweep", err)
	}
	if _, err := os.Stat(sharedPath); err != nil {
		t.Fatalf("the shared asset: %v, want it kept", err)
	}
	assertStoreClean(t) // cb, total and the references equal a recount
}

// D50: a caller that goes away once a feed is fetched (a closed SSE request,
// a departed MCP client) does not throw the fetched feed away: its write
// session, and the cycle end after it, commit under a context the caller
// cannot cancel.
func TestFetchCommitsAfterTheCallerGoesAway(t *testing.T) {
	db, _ := setupTestDB(t)
	allowLoopback(t)
	f := &Feed{Title: "F", URL: rssServer(t)}
	seedFeed(t, db, f)

	// The sessions themselves, on a context already cancelled.
	gone, cancel := context.WithCancel(ctx)
	cancel()
	snap, rec := snapFeed(t, f)
	snap.LastOK = 7
	snap.newItems = []*Item{{Feed: snap, Title: "fetched", Content: "c"}}
	res := newCycle(0)
	o := &FetchCmd{}
	if _, err := o.commitFeed(gone, res, o.workerPools(), rec); err != nil {
		t.Fatalf("feed session after the caller left = %v, want nil", err)
	}
	if err := o.closeCycle(gone, res); err != nil {
		t.Fatalf("cycle end after the caller left = %v, want nil", err)
	}
	if got := reopenDB(t); got.Feeds()[f.id].Total != 1 || got.FetchedAt() == 0 {
		t.Fatalf("total %d, fetched_at %d; want the fetched feed and the cycle end committed",
			got.Feeds()[f.id].Total, got.FetchedAt())
	}

	// A whole cycle whose caller leaves as the feed reports done: the cycle
	// end still runs and the cycle succeeds.
	cctx, cancel := context.WithCancel(ctx)
	defer cancel()
	if err := runOnDemandCycle(cctx, nil, func(feedProgress) { cancel() }); err != nil {
		t.Fatalf("cycle whose caller left after the feed committed = %v, want nil", err)
	}
	if n := feedTotal(t, f.id); n != 2 {
		t.Fatalf("total = %d, want the cycle's article committed beside the first", n)
	}
}

// D43: a cycle end whose stamp equals the stored fetched_at (two cycles in
// one second; D1 makes fetched_at non-decreasing, not increasing) still moves
// gen, so a health change alone cannot hide behind the state ETag: the feed's
// own session saves only its error and streak, which move no gen.
func TestFetchCycleEndInTheSameSecondMovesGen(t *testing.T) {
	db, _ := setupTestDB(t)
	f := &Feed{Title: "Down", URL: downServer(t)}
	seedFeed(t, db, f)
	// A stored fetched_at in the future pins this cycle's stamp to it (D1:
	// stamp = max(now, fetched_at)), the same second as the last cycle.
	putArticlesAt(t, time.Now().UTC().Unix()+3600, &Item{Feed: f, Title: "x", Content: "c"})
	before := reopenDB(t)
	if err := runOnDemandCycle(ctx, nil, nil); err != nil {
		t.Fatal(err)
	}
	after := reopenDB(t)
	if after.FetchedAt() != before.FetchedAt() || after.Feeds()[f.id].FailStreak != 1 {
		t.Fatalf("fetched_at %d → %d, fail_streak %d; want the same stamp and one failure",
			before.FetchedAt(), after.FetchedAt(), after.Feeds()[f.id].FailStreak)
	}
	if after.Gen() <= before.Gen() {
		t.Fatalf("gen %d → %d, want it to move (D43)", before.Gen(), after.Gen())
	}
}

// D76: the fetch session's guard read skips the saved-count join, so a feed
// with saved articles commits as before: the fetch state lands, the counters
// move by the batch, and the feed's Saved count is untouched.
func TestCommitFeedOfAFeedWithSavedArticles(t *testing.T) {
	db, _ := setupTestDB(t)
	now := time.Now().UTC().Unix()
	stamp := now + 3600
	f := &Feed{Title: "Saved", URL: "http://x/saved"}
	seedFeed(t, db, f)
	putArticlesAt(t, now-100, &Item{Feed: f, Title: "keep", Content: "c"}, &Item{Feed: f, Title: "keep2", Content: "c"})
	if err := withDB(true, func(ctx context.Context, db *DB) error {
		page, err := db.Tx().ListArticles(ctx, engine.ArticleQuery{Limit: 10})
		if err != nil {
			return err
		}
		for _, a := range page.Articles {
			if _, _, err := db.Tx().SetSaved(ctx, a.ID, true); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	snap, rec := snapFeed(t, f)
	snap.ETag, snap.LastOK, snap.LastNew = "e9", now, now
	snap.newItems = []*Item{{Feed: snap, Title: "fresh", Content: "n"}}
	commitIn(t, newCycle(stamp), rec)

	got := reopenDB(t)
	if g := got.Feeds()[f.id]; g.ETag != "e9" || g.LastOK != now || g.Total != 3 || g.Saved != 2 {
		t.Fatalf("feed = etag %q last_ok %d total %d saved %d; want e9, %d, 3, 2", g.ETag, g.LastOK, g.Total, g.Saved, now)
	}
}

// D78: the cycle end's FTS5 merge rounds run after its session committed —
// the session's fetched_at is visible to a fresh read and no write session
// is open when a round starts — and merge what the cycle's feed sessions
// flushed; a cycle end whose session fails to commit runs none.
func TestCloseCycleMergesAfterTheSession(t *testing.T) {
	db, _ := setupTestDB(t)
	f := &Feed{Title: "F", URL: "http://x/f"}
	seedFeed(t, db, f)
	for i := range 5 { // five sessions, five level-0 segments: automerge is off
		putArticles(t, &Item{Feed: f, Title: fmt.Sprint("title ", i), Content: "c"})
	}
	rowsBefore := ftsDataRows(t)
	floor := time.Now().UTC().Unix() + 86400 // the cycle end's stamp, exactly
	var rounds []bool
	tapFTSMerge(t, func() {
		if got := reopenDB(t).FetchedAt(); got != floor {
			t.Errorf("a merge round started with fetched_at %d visible, want the cycle end's %d: its session had not committed", got, floor)
		}
		if storeLockHeld(t) {
			t.Errorf("a merge round started inside a write session")
		}
	}, &rounds)
	o := &FetchCmd{}
	if err := o.closeCycle(ctx, newCycle(floor)); err != nil {
		t.Fatalf("closeCycle: %v", err)
	}
	if len(rounds) == 0 || rounds[len(rounds)-1] {
		t.Fatalf("merge rounds = %v, want at least one, the last reporting no more work", rounds)
	}
	if rowsAfter := ftsDataRows(t); rowsAfter >= rowsBefore {
		t.Errorf("index rows %d → %d, want fewer: the cycle end merged nothing", rowsBefore, rowsAfter)
	}
	assertStoreClean(t)

	// The cycle end's session fails at COMMIT (a deferred foreign key a
	// trigger on its settings update plants): no round runs.
	for i := range 5 {
		putArticles(t, &Item{Feed: f, Title: fmt.Sprint("later ", i), Content: "c"})
	}
	cycleEndCommitTrap(t)
	rounds = nil
	if err := o.closeCycle(ctx, newCycle(floor+1)); err == nil || !strings.Contains(err.Error(), "FOREIGN KEY constraint failed") {
		t.Fatalf("closeCycle over the trap = %v, want the failed COMMIT", err)
	}
	if len(rounds) != 0 {
		t.Errorf("merge rounds after a failed cycle end = %v, want none", rounds)
	}
}
