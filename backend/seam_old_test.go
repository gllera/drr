package main

import (
	"bytes"
	"context"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"drr/store"
)

// The test seams' srr-engine bodies (step-2 design §5.5). Every helper here has
// a SQLite twin with the same signature in seam_sql_test.go (2c.1); surviving
// tests call only these names, never the engine internals behind them. This
// file is tagged !drrsql in 2c.1 and deleted at the swap (2c.3).

// resetStoreForTest is testGlobals' engine half: the pack-size floor, the
// zopfli stub and the process-global memo resets the static engine needs.
func resetStoreForTest(t *testing.T) {
	t.Helper()
	if globals.PackSize == 0 {
		globals.PackSize = 1 // 1 KB, small to test pack splitting
	}
	// Skip zopfli recompression of finalized packs: the 50k-boundary tests
	// would pay ~10s per finalized search shard for bytes whose validity
	// gzipBest's own tests already pin.
	finalGzip = func(_ string, gz []byte) ([]byte, error) { return gz, nil }
	t.Cleanup(func() { finalGzip = gzipBest })
	// Fresh test stores share seq/count shapes, so a stale memo entry from the
	// previous test could be trusted here and hand it another store's lines.
	metaTailMemo.reset()
	seenBodyMemo.reset()
	refsBodyMemo.reset()
}

// openDB returns a read handle on globals.Store, closed at test end.
func openDB(t *testing.T) *DB {
	t.Helper()
	db, err := NewDB(ctx, false)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { db.Close(ctx) })
	return db
}

// reopenDB is a fresh handle that sees everything committed so far.
func reopenDB(t *testing.T) *DB {
	t.Helper()
	return openDB(t)
}

// putArticles commits items as one fetch batch stamped now.
func putArticles(t *testing.T, items ...*Item) {
	t.Helper()
	putArticlesAt(t, time.Now().UTC().Unix(), items...)
}

// putArticlesAt commits items as one fetch batch stamped `stamp` (the batch's
// fetched_at). Each item's Feed is resolved by id in the writing session, so a
// test may pass the *Feed it seeded on its setupTestDB handle.
func putArticlesAt(t *testing.T, stamp int64, items ...*Item) {
	t.Helper()
	err := withDB(true, func(ctx context.Context, db *DB) error {
		batch := make([]*Item, len(items))
		for i, it := range items {
			live, err := db.FeedByID(it.Feed.id)
			if err != nil {
				return err
			}
			cp := *it
			cp.Feed = live
			batch[i] = &cp
		}
		db.core.FetchedAt = stamp
		if _, err := db.PutArticles(ctx, batch); err != nil {
			return err
		}
		return db.Commit(ctx)
	})
	if err != nil {
		t.Fatalf("putArticles: %v", err)
	}
}

// storedArticles returns every live stored article in ascending id order:
// the rows the SQLite twin's ListArticles returns. srr's packs still hold
// logically deleted articles (an expired chron below its feed's AddIdx, or a
// removed feed's lines), so the walk skips them; both engines answer with the
// same set even for a test that expires or removes before reading.
func storedArticles(t *testing.T) []ArticleData {
	t.Helper()
	var out []ArticleData
	err := withDB(false, func(ctx context.Context, db *DB) error {
		return db.walkArticles(ctx, 0, db.core.TotalArticles, func(chron int, ad *ArticleData) error {
			if ch, ok := db.core.Feeds[ad.FeedID]; ok && chron >= ch.AddIdx {
				out = append(out, *ad)
			}
			return nil
		})
	})
	if err != nil {
		t.Fatalf("storedArticles: %v", err)
	}
	return out
}

// articleTotal is the number of live stored articles across every feed: the
// SQLite twin's Σ Feed.Total. Summing each present feed's LiveArt (not
// core.TotalArticles, which also counts expired chrons and removed feeds'
// lines) keeps the two engines equal for a test that expires or removes first.
func articleTotal(t *testing.T) int {
	t.Helper()
	var n int
	if err := withDB(false, func(_ context.Context, db *DB) error {
		for _, ch := range db.core.Feeds {
			n += ch.LiveArt()
		}
		return nil
	}); err != nil {
		t.Fatalf("articleTotal: %v", err)
	}
	return n
}

// feedTotal is one feed's live article count.
func feedTotal(t *testing.T, id int) int {
	t.Helper()
	var n int
	if err := withDB(false, func(_ context.Context, db *DB) error {
		ch, err := db.FeedByID(id)
		if err != nil {
			return err
		}
		n = ch.LiveArt()
		return nil
	}); err != nil {
		t.Fatalf("feedTotal(%d): %v", id, err)
	}
	return n
}

// watchSpecs is the stored watch rule set, name → match spec.
func watchSpecs(t *testing.T) map[string]string {
	t.Helper()
	out := map[string]string{}
	if err := withDB(false, func(_ context.Context, db *DB) error {
		maps.Copy(out, db.core.Watch)
		return nil
	}); err != nil {
		t.Fatalf("watchSpecs: %v", err)
	}
	return out
}

// holdStoreLock makes the store look write-locked by ANOTHER process until the
// returned release runs (also registered as a cleanup; release is idempotent).
// srr's engine: a live lease owned by somebody else — a second locked handle
// in this process would not do, because lock.go reclaims a marker bearing this
// process's own instance id.
func holdStoreLock(t *testing.T) (release func()) {
	t.Helper()
	be, err := store.Open(ctx, globals.Store)
	if err != nil {
		t.Fatalf("holdStoreLock: open store: %v", err)
	}
	writeMarker(t, be, dbLockKey, marshalLease(t, storeLease{
		Owner: "otherhost/999/deadbeef", Expires: time.Now().Add(time.Hour).Unix(),
	}))
	var once sync.Once
	release = func() {
		once.Do(func() {
			if err := be.Rm(ctx, dbLockKey); err != nil {
				t.Errorf("holdStoreLock: release: %v", err)
			}
			be.Close()
		})
	}
	t.Cleanup(release)
	return release
}

// storeLockHeld reports whether some writer holds the store right now.
func storeLockHeld(t *testing.T) bool {
	t.Helper()
	_, err := os.Stat(filepath.Join(globals.Store, dbLockKey))
	return err == nil
}

// writeMarker plants a marker with an arbitrary payload, standing in for
// whatever a previous writer (or an older srr) left behind.
func writeMarker(t *testing.T, b store.Backend, key string, payload []byte) {
	t.Helper()
	if err := b.AtomicPut(ctx, key, bytes.NewReader(payload), store.ObjectMeta{}); err != nil {
		t.Fatalf("plant marker: %v", err)
	}
}

func marshalLease(t *testing.T, l storeLease) []byte {
	t.Helper()
	b, err := json.Marshal(l)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
