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
	"syscall"
	"testing"
	"time"

	"drr/engine"
	"drr/mod"
	"drr/sqlstore"
)

// The write phase end to end (step-2 design §3.5).

// seenRows reads the seen pool's rows of the given feeds: feed → hash → day.
func seenRows(t *testing.T, ids ...int) map[int]map[uint32]int64 {
	t.Helper()
	out := map[int]map[uint32]int64{}
	if err := withDB(false, func(ctx context.Context, db *DB) error {
		return db.Tx().LoadSeen(ctx, ids, func(f int, h uint32, day int64) {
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

// commitIn prepares res's members and runs commitPhase in one write session.
func commitIn(t *testing.T, res *fetchResults) {
	t.Helper()
	if err := (&FetchCmd{}).prepare(res); err != nil {
		t.Fatalf("prepare: %v", err)
	}
	if err := withDB(true, func(ctx context.Context, db *DB) error {
		return (&FetchCmd{}).commitPhase(ctx, db, res)
	}); err != nil {
		t.Fatalf("commitPhase: %v", err)
	}
}

// One write phase: the batch lands sorted by published with the phase's
// stamp, fetched_at moves to it, the record's fetch state is flushed, its
// seen stamps are written at the stamp's day, eviction drops a pool-disabled
// feed's rows, and expiry deletes another feed's articles past its window.
func TestCommitPhaseEndToEnd(t *testing.T) {
	db, _, _ := setupTestDB(t)
	now := time.Now().UTC().Unix()
	fresh := &Feed{Title: "Fresh", URL: "http://x/fresh"}
	old := &Feed{Title: "Old", URL: "http://x/old", ExpireDays: 1}
	off := &Feed{Title: "Off", URL: "http://x/off", DedupDays: dedupDisabled}
	seedFeed(t, db, fresh)
	seedFeed(t, db, old)
	seedFeed(t, db, off)
	putArticlesAt(t, now-3*86400, &Item{Feed: old, Title: "stale", Content: "c"})
	if err := withDB(true, func(ctx context.Context, db *DB) error {
		if err := db.Tx().StampSeen(ctx, off.id, []uint32{1, 2}, now/86400); err != nil {
			return err
		}
		return db.Commit(ctx)
	}); err != nil {
		t.Fatal(err)
	}

	snap, rec := snapFeed(fresh)
	snap.ETag, snap.LastOK, snap.LastNew = "e2", now, now
	snap.newItems = []*Item{
		{Feed: snap, Title: "late", Content: "b", Published: 20},
		{Feed: snap, Title: "early", Content: "a", Published: 10},
	}
	snap.seenStamps = []uint32{11, 12}
	commitIn(t, &fetchResults{fetched: []fetchedFeed{rec}, stamp: now})

	arts := storedArticles(t)
	var titles []string
	for _, a := range arts {
		titles = append(titles, a.Title)
		if a.FeedID != fresh.id || a.FetchedAt != now {
			t.Errorf("article %+v: want feed %d fetched at %d", a, fresh.id, now)
		}
	}
	if !slices.Equal(titles, []string{"early", "late"}) {
		t.Fatalf("stored titles = %v, want [early late] (stale expired; batch sorted by published)", titles)
	}
	got := reopenDB(t)
	if f := got.Feeds()[fresh.id]; f.ETag != "e2" || f.LastOK != now || f.Total != 2 {
		t.Fatalf("fresh feed = etag %q last_ok %d total %d; want e2, %d, 2", f.ETag, f.LastOK, f.Total, now)
	}
	if f := got.Feeds()[old.id]; f.Total != 0 {
		t.Fatalf("old feed total = %d, want 0 after expiry", f.Total)
	}
	if got.FetchedAt() != now {
		t.Fatalf("fetched_at = %d, want %d", got.FetchedAt(), now)
	}
	rows := seenRows(t, fresh.id, off.id)
	if hs := slices.Sorted(maps.Keys(rows[fresh.id])); !slices.Equal(hs, []uint32{11, 12}) || rows[fresh.id][11] != now/86400 {
		t.Fatalf("fresh seen rows = %v, want 11 and 12 at day %d", rows[fresh.id], now/86400)
	}
	if len(rows[off.id]) != 0 {
		t.Fatalf("pool-disabled feed keeps seen rows %v, want none", rows[off.id])
	}
}

// D53 at the write phase: "B u2→u3, A u1→u2" in one batch commits in either
// record order — A keeps u1, B moves to u3 — and never reaches UNIQUE.
func TestCommitPhaseRepointBatchNeverHitsUnique(t *testing.T) {
	for _, order := range []string{"B then A", "A then B"} {
		t.Run(order, func(t *testing.T) {
			db, _, _ := setupTestDB(t)
			a := &Feed{Title: "A", URL: "http://x/u1"}
			b := &Feed{Title: "B", URL: "http://x/u2"}
			seedFeed(t, db, a)
			seedFeed(t, db, b)
			snapA, recA := snapFeed(a)
			snapA.URL = "http://x/u2"
			snapB, recB := snapFeed(b)
			snapB.URL = "http://x/u3"
			recs := []fetchedFeed{recB, recA}
			if order == "A then B" {
				recs = []fetchedFeed{recA, recB}
			}
			commitIn(t, &fetchResults{fetched: recs, stamp: time.Now().UTC().Unix()})
			got := reopenDB(t).Feeds()
			if got[a.id].URL != "http://x/u1" || got[b.id].URL != "http://x/u3" {
				t.Fatalf("URLs = A %q, B %q; want A kept at u1, B moved to u3", got[a.id].URL, got[b.id].URL)
			}
		})
	}
}

// D47: every fetch write phase requests the asset sweep, not only one whose
// transaction zeroed a reference. A reference zeroed by a write whose sweep
// never ran (a crash between its COMMIT and the sweep: Store.Write never
// sweeps on its own) is collected by the next cycle, which zeroes nothing.
func TestFetchWritePhaseAlwaysSweeps(t *testing.T) {
	db, _, dir := setupTestDB(t)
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
		_, err := tx.DeleteFeed(ctx, gone.id)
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
		t.Fatalf("asset after a fetch write phase: %v, want it swept (D47)", err)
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
	db, _, dir := setupTestDB(t)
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

// D3: an asset a record's own upload produced, gone before the write phase,
// discards that record — no rows, no seen stamps, no fetch state — while
// another feed's record commits; the next cycle uploads it again and commits,
// charging the bytes to the feed whose articles reference them.
func TestFetchDiscardsARecordWhoseOwnAssetVanished(t *testing.T) {
	media, plain, key, dir := mediaFixture(t)
	vanish := func(p feedProgress) {
		if p.ID == media.id {
			if err := os.Remove(filepath.Join(dir, filepath.FromSlash(key))); err != nil {
				t.Errorf("remove the uploaded asset: %v", err)
			}
		}
	}
	if err := runOnDemandCycle(ctx, nil, vanish); err != nil {
		t.Fatalf("cycle 1: %v", err)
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

// D3: keys that only appear in feed-supplied content never gate. A feed whose
// articles name an assets/ key that does not exist commits every cycle; the
// key is counted (size 0) and charges nothing.
func TestFetchFeedSuppliedAssetKeysNeverGate(t *testing.T) {
	db, _, _ := setupTestDB(t)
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
// ab is charged by the write phase, never by the upload.
func TestFetchChargesNobodyForADiscardedRecordsUpload(t *testing.T) {
	media, plain, key, dir := mediaFixture(t)
	advance := func(p feedProgress) {
		if p.ID != media.id {
			return
		}
		// Another fetch of the media feed commits first: the record's guard
		// (fetch state advanced) discards it.
		if err := withDB(true, func(ctx context.Context, db *DB) error {
			db.Feeds()[media.id].LastOK = 555
			return db.Commit(ctx)
		}); err != nil {
			t.Errorf("advance the media feed: %v", err)
		}
	}
	if err := runOnDemandCycle(ctx, nil, advance); err != nil {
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

// statFailFS fails every stat with an I/O error.
type statFailFS struct{ engine.FS }

func (statFailFS) Stat(string) (int64, error) { return 0, syscall.EIO }

// D11 at the gate: a stat that fails with anything but ENOENT aborts the whole
// write phase — no feed's record commits — and the next cycle commits both.
func TestFetchStatErrorAbortsTheWholePhase(t *testing.T) {
	media, plain, _, _ := mediaFixture(t)
	closeStore()
	storeOptions.FS = statFailFS{engine.OSFS()}
	if err := runOnDemandCycle(ctx, nil, nil); !errors.Is(err, syscall.EIO) {
		t.Fatalf("cycle with a failing stat = %v, want an error wrapping EIO", err)
	}
	closeStore()
	storeOptions.FS = nil
	for _, f := range []*Feed{media, plain} {
		if got := reopenDB(t).Feeds()[f.id]; got.Total != 0 || got.LastOK != 0 {
			t.Fatalf("feed %d after the aborted phase: total %d, last_ok %d; want nothing committed", f.id, got.Total, got.LastOK)
		}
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

// Spec §8: a mark and a save committed between the cycle's snapshot and its
// write transaction leave every counter equal to a recount, and the saved row
// survives the expiry pass that deletes its unsaved, read neighbour.
func TestFetchMarkDuringTheFanOutKeepsCountersExact(t *testing.T) {
	db, _, _ := setupTestDB(t)
	f := &Feed{Title: "F", ExpireDays: 1}
	var once sync.Once
	f.URL = hookedRSSServer(t, func() {
		once.Do(func() {
			if err := withDB(true, func(ctx context.Context, db *DB) error {
				if _, err := db.Tx().MarkRead(ctx, []int64{1, 2}, true); err != nil {
					return err
				}
				if _, _, err := db.Tx().SetSaved(ctx, 0, true); err != nil {
					return err
				}
				return db.Commit(ctx)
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
	db, _, dir := setupTestDB(t)
	var probed atomic.Bool
	url := hookedRSSServer(t, func() {
		other, err := sql.Open("sqlite", "file:"+filepath.Join(dir, sqlstore.FileName)+"?mode=rw&_pragma=busy_timeout(0)")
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

// syncFailFS fails every pack fsync: the write phase's durability barrier.
type syncFailFS struct{ engine.FS }

type syncFailFile struct{ engine.File }

func (syncFailFile) Sync() error { return syscall.EIO }

func (f syncFailFS) Create(name string) (engine.File, error) {
	fl, err := f.FS.Create(name)
	if err != nil {
		return nil, err
	}
	return syncFailFile{fl}, nil
}

func (f syncFailFS) OpenRW(name string) (engine.File, error) {
	fl, err := f.FS.OpenRW(name)
	if err != nil {
		return nil, err
	}
	return syncFailFile{fl}, nil
}

// D11: a pack fsync that fails rolls the whole write phase back — no rows, no
// fetch state, no seen rows, fetched_at unchanged — and the next cycle
// commits.
func TestFetchPackSyncFailureRollsBackThePhase(t *testing.T) {
	db, _, _ := setupTestDB(t)
	allowLoopback(t)
	f := &Feed{Title: "F", URL: rssServer(t)}
	seedFeed(t, db, f)
	closeStore()
	storeOptions.FS = syncFailFS{engine.OSFS()}
	if err := runOnDemandCycle(ctx, nil, nil); !errors.Is(err, syscall.EIO) {
		t.Fatalf("cycle = %v, want an error wrapping EIO", err)
	}
	closeStore()
	storeOptions.FS = nil
	got := reopenDB(t)
	if ch := got.Feeds()[f.id]; ch.Total != 0 || ch.LastOK != 0 || len(ch.BoundaryGUIDs) != 0 {
		t.Fatalf("feed after the failed phase: total %d, last_ok %d, bg %v; want nothing committed", ch.Total, ch.LastOK, ch.BoundaryGUIDs)
	}
	if got.FetchedAt() != 0 {
		t.Fatalf("fetched_at = %d, want 0 (unchanged)", got.FetchedAt())
	}
	if rows := seenRows(t, f.id); len(rows[f.id]) != 0 {
		t.Fatalf("seen rows = %v, want none", rows[f.id])
	}
	if err := runOnDemandCycle(ctx, nil, nil); err != nil {
		t.Fatalf("retry: %v", err)
	}
	if n := feedTotal(t, f.id); n != 1 {
		t.Fatalf("total after the retry = %d, want 1", n)
	}
	assertStoreClean(t)
}

// errCommitRefused is commitFailFS's gate error.
var errCommitRefused = errors.New("COMMIT refused (test)")

// commitFailFS refuses every COMMIT: the gate is the last act before each
// write transaction's COMMIT (design §2.1).
type commitFailFS struct{ engine.FS }

func (commitFailFS) Commit() error { return errCommitRefused }

// D12: a write phase whose COMMIT fails fires none of its alerts and passes
// its notify turn on, so a later cycle's alert is delivered rather than
// waiting forever.
func TestFetchFailedCommitFiresNoAlertAndReleasesItsTurn(t *testing.T) {
	db, _, dir := setupTestDB(t)
	alerts := filepath.Join(dir, "notify.log")
	globals.Notify = `echo "$SRR_NOTIFY_FEED_ID $SRR_NOTIFY_EVENT" >> '` + alerts + `'`
	globals.NotifyAfter = 1
	f := &Feed{Title: "Down", URL: downServer(t)}
	seedFeed(t, db, f)

	closeStore()
	storeOptions.FS = commitFailFS{engine.OSFS()}
	if err := runOnDemandCycle(ctx, nil, nil); !errors.Is(err, errCommitRefused) {
		t.Fatalf("cycle = %v, want the refused COMMIT", err)
	}
	if b, _ := os.ReadFile(alerts); len(b) != 0 {
		t.Fatalf("alerts after a failed COMMIT = %q, want none", b)
	}
	closeStore()
	storeOptions.FS = nil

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

// Expiry inside the fetch cycle (spec §3.5): articles past their feed's window
// are deleted with their counters and content bytes, and the sweep after the
// phase unlinks an asset only they referenced while a shared one survives.
func TestFetchCycleExpiresArticles(t *testing.T) {
	db, _, dir := setupTestDB(t)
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

// D50: a caller that goes away after the fan-out (a closed SSE request, a
// departed MCP client) does not throw the completed fan-out away: the write
// phase commits under a context the caller cannot cancel.
func TestFetchCommitsAfterTheCallerGoesAway(t *testing.T) {
	db, _, _ := setupTestDB(t)
	allowLoopback(t)
	f := &Feed{Title: "F", URL: rssServer(t)}
	seedFeed(t, db, f)
	cctx, cancel := context.WithCancel(ctx)
	defer cancel()
	if err := runOnDemandCycle(cctx, nil, func(feedProgress) { cancel() }); err != nil {
		t.Fatalf("cycle whose caller left after the fan-out = %v, want nil", err)
	}
	if n := feedTotal(t, f.id); n != 1 {
		t.Fatalf("total = %d, want the completed feed committed", n)
	}
}

// D43: a phase whose stamp equals the stored fetched_at (two phases in one
// second; D1 makes fetched_at non-decreasing, not increasing) still moves
// gen, so a health change alone cannot hide behind the state ETag.
func TestFetchPhaseInTheSameSecondMovesGen(t *testing.T) {
	db, _, _ := setupTestDB(t)
	f := &Feed{Title: "Down", URL: downServer(t)}
	seedFeed(t, db, f)
	// A stored fetched_at in the future pins this phase's stamp to it (D1:
	// stamp = max(now, fetched_at)), the same second as the last phase.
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
