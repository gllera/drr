package main

import (
	"compress/gzip"
	"context"
	"database/sql"
	"errors"
	"io"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"drr/engine"
	"drr/sqlstore"
)

// The test seams (step-2 design §5.5): the store-touching helpers surviving
// tests call instead of reaching into the engine.

// resetStoreForTest is testGlobals' engine half: no store stays open across
// tests, and the engine options start at zero.
func resetStoreForTest(t *testing.T) {
	t.Helper()
	closeStore()
	storeOptions = engine.Options{}
	t.Cleanup(func() {
		closeStore()
		storeOptions = engine.Options{}
	})
}

// openDetached returns a detached seeding handle on globals.Store (design
// §1.6): it loads in one read transaction and keeps the load-time copies;
// its AddFeed, RemoveFeed and Commit each run their own write transaction.
func openDetached(t *testing.T) *DB {
	t.Helper()
	s, err := openStore(ctx)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	db := &DB{store: s, detached: true}
	if err := s.Read(ctx, func(tx *engine.Tx) error {
		db.tx = tx
		defer func() { db.tx = nil }()
		return db.load(ctx)
	}); err != nil {
		t.Fatalf("load store: %v", err)
	}
	return db
}

// openDB returns a seeding handle on globals.Store.
func openDB(t *testing.T) *DB {
	t.Helper()
	return openDetached(t)
}

// reopenDB is a fresh handle that sees everything committed so far.
func reopenDB(t *testing.T) *DB {
	t.Helper()
	return openDetached(t)
}

// putArticles commits items as one fetch batch stamped now.
func putArticles(t *testing.T, items ...*Item) {
	t.Helper()
	putArticlesAt(t, time.Now().UTC().Unix(), items...)
}

// putArticlesAt commits items, in order, as one fetch batch stamped `stamp`
// (the engine keeps fetched_at non-decreasing, D1: pass increasing stamps).
// Each item's Feed is resolved by id in the writing session, so a test may
// pass the *Feed it seeded on its setupTestDB handle.
func putArticlesAt(t *testing.T, stamp int64, items ...*Item) {
	t.Helper()
	err := withDB(true, func(ctx context.Context, db *DB) error {
		gz := gzip.NewWriter(io.Discard)
		preps := make([]*engine.Prepared, len(items))
		for i, it := range items {
			live, err := db.FeedByID(it.Feed.id)
			if err != nil {
				return err
			}
			cp := *it
			cp.Feed = live
			if preps[i], err = engine.Prepare(cp.articleData(stamp), gz); err != nil {
				return err
			}
		}
		if _, err := db.Tx().Append(ctx, stamp, preps, nil); err != nil {
			return err
		}
		return db.Commit(ctx)
	})
	if err != nil {
		t.Fatalf("putArticles: %v", err)
	}
}

// storedArticles returns every stored article in ascending id order.
func storedArticles(t *testing.T) []engine.ArticleData {
	t.Helper()
	var out []engine.ArticleData
	err := withDB(false, func(ctx context.Context, db *DB) error {
		page, err := db.Tx().ListArticles(ctx, engine.ArticleQuery{Limit: math.MaxInt})
		if err != nil {
			return err
		}
		for _, a := range slices.Backward(page.Articles) {
			out = append(out, a.ArticleData)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("storedArticles: %v", err)
	}
	return out
}

// articleTotal is the number of stored articles across every feed.
func articleTotal(t *testing.T) int {
	t.Helper()
	var n int
	if err := withDB(false, func(_ context.Context, db *DB) error {
		for _, ch := range db.Feeds() {
			n += ch.Total
		}
		return nil
	}); err != nil {
		t.Fatalf("articleTotal: %v", err)
	}
	return n
}

// feedTotal is one feed's stored article count.
func feedTotal(t *testing.T, id int) int {
	t.Helper()
	var n int
	if err := withDB(false, func(_ context.Context, db *DB) error {
		ch, err := db.FeedByID(id)
		if err != nil {
			return err
		}
		n = ch.Total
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
	if err := withDB(false, func(ctx context.Context, db *DB) error {
		rules, err := db.WatchRules(ctx)
		for _, r := range rules {
			out[r.Name] = r.Spec
		}
		return err
	}); err != nil {
		t.Fatalf("watchSpecs: %v", err)
	}
	return out
}

// holdStoreLock makes the store look write-locked by ANOTHER process until
// the returned release runs (also registered as a cleanup; release is
// idempotent): a second connection holds BEGIN IMMEDIATE on drr.db, and the
// process's store is reopened with 50 ms timeouts, so a writer here answers
// ErrBusy at once instead of after busy_timeout.
func holdStoreLock(t *testing.T) (release func()) {
	t.Helper()
	if _, err := openStore(ctx); err != nil { // creates drr.db when missing
		t.Fatalf("holdStoreLock: open store: %v", err)
	}
	closeStore()
	restore := sqlstore.SetTimeoutsForTest(50*time.Millisecond, 50*time.Millisecond)
	other, conn := lockConn(t)
	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		t.Fatalf("holdStoreLock: BEGIN IMMEDIATE: %v", err)
	}
	var once sync.Once
	release = func() {
		once.Do(func() {
			if _, err := conn.ExecContext(ctx, "ROLLBACK"); err != nil {
				t.Errorf("holdStoreLock: release: %v", err)
			}
			_ = conn.Close()
			_ = other.Close()
			restore()
			closeStore()
		})
	}
	t.Cleanup(release)
	return release
}

// storeLockHeld reports whether some writer holds the store right now: a
// second connection's BEGIN IMMEDIATE with busy_timeout 0 answers busy.
func storeLockHeld(t *testing.T) bool {
	t.Helper()
	if _, err := os.Stat(filepath.Join(globals.Store, sqlstore.FileName)); errors.Is(err, fs.ErrNotExist) {
		return false // no drr.db, so nobody can hold it
	}
	other, conn := lockConn(t)
	defer other.Close()
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return true
	}
	if _, err := conn.ExecContext(ctx, "ROLLBACK"); err != nil {
		t.Fatalf("storeLockHeld: ROLLBACK: %v", err)
	}
	return false
}

// lockConn opens a second, independent connection to the data dir's drr.db
// with busy_timeout 0: another process's view of the file.
func lockConn(t *testing.T) (*sql.DB, *sql.Conn) {
	t.Helper()
	path := filepath.Join(globals.Store, sqlstore.FileName)
	other, err := sql.Open("sqlite", "file:"+path+"?mode=rw&_pragma=busy_timeout(0)")
	if err != nil {
		t.Fatalf("open %s: %v", path, err)
	}
	conn, err := other.Conn(ctx)
	if err != nil {
		_ = other.Close()
		t.Fatalf("connect %s: %v", path, err)
	}
	return other, conn
}
