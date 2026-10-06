package main

import (
	"context"
	"errors"
	"io/fs"
	"maps"
	"os"
	"slices"
	"testing"
	"time"

	"drr/engine"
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
