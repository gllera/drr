package main

import (
	"compress/gzip"
	"context"
	"database/sql"
	"errors"
	"fmt"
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
)

// The test seams (step-2 design §5.5): the store-touching helpers surviving
// tests call instead of reaching into the engine.

// resetStoreForTest is testGlobals' engine half: no store stays open across
// tests, and the engine options start at Mode Migrate so that a test's first
// open creates its store (production creates one only at serve startup and in
// `store migrate`, D101). A test of the refusal sets storeOptions to zero.
func resetStoreForTest(t *testing.T) {
	t.Helper()
	closeStore()
	storeOptions = engine.Options{Mode: engine.Migrate}
	t.Cleanup(func() {
		closeStore()
		storeOptions = engine.Options{}
	})
}

// refuseMissingStores puts the test's opens back to production's zero
// options: Mode Existing, which never creates a store (D101).
func refuseMissingStores(t *testing.T) {
	t.Helper()
	storeOptions = engine.Options{}
}

// testDB is a test's seeding and inspection handle on globals.Store: a
// snapshot of the feeds, recipes and settings read in one withDB read
// session, which its own AddFeed (one withDB write session, committed at
// once) and RemoveFeed (removeFeed's write sessions, D77) keep current. It
// never writes an edit of a feed it holds: a test that edits one does so
// through a session (editFeed), and production code that takes a *DB runs
// inside withDB/withDBCtx.
type testDB struct {
	t       *testing.T
	feeds   map[int]*Feed
	recipes map[string]Recipe
	set     engine.Settings
}

// openDB returns a seeding handle on globals.Store.
func openDB(t *testing.T) *testDB {
	t.Helper()
	d := &testDB{t: t}
	if err := withDB(false, func(ctx context.Context, db *DB) error {
		var err error
		if d.feeds, err = db.Feeds(ctx); err != nil {
			return err
		}
		if d.recipes, err = db.Recipes(ctx); err != nil {
			return err
		}
		d.set, err = db.Settings(ctx)
		return err
	}); err != nil {
		t.Fatalf("read store: %v", err)
	}
	return d
}

// reopenDB is a fresh handle that sees everything committed so far.
func reopenDB(t *testing.T) *testDB {
	t.Helper()
	return openDB(t)
}

// Feeds is the snapshot's feeds, keyed by id.
func (d *testDB) Feeds() map[int]*Feed { return d.feeds }

// FeedByID is the snapshot's feed id, or an error wrapping fs.ErrNotExist.
func (d *testDB) FeedByID(id int) (*Feed, error) {
	if f := d.feeds[id]; f != nil {
		return f, nil
	}
	return nil, fmt.Errorf("feed id %d not found: %w", id, fs.ErrNotExist)
}

// Recipes is the snapshot's recipes, the in-memory `default` included.
func (d *testDB) Recipes() map[string]Recipe { return d.recipes }

// DedupDays is the snapshot's stored dd default (0: unset).
func (d *testDB) DedupDays() int { return d.set.DedupDays }

// Gen and FetchedAt are the snapshot's settings.gen and fetched_at.
func (d *testDB) Gen() int64       { return d.set.Gen }
func (d *testDB) FetchedAt() int64 { return d.set.FetchedAt }

// AddFeed inserts f in a write session of its own (f's id and CreatedAt are
// set) and adds it to the snapshot.
func (d *testDB) AddFeed(f *Feed) error {
	if err := withDB(true, func(ctx context.Context, db *DB) error { return db.AddFeed(ctx, f) }); err != nil {
		return err
	}
	d.feeds[f.id] = f
	return nil
}

// RemoveFeed deletes feed id through removeFeed, in write sessions of its
// own (D77, each with its asset sweep), and drops it from the snapshot.
func (d *testDB) RemoveFeed(ctx context.Context, id int) error {
	if _, err := removeFeed(ctx, id, nil); err != nil {
		return err
	}
	delete(d.feeds, id)
	return nil
}

// editIn applies edit to feed id inside db's write session and saves the
// fields it changed (DB.SaveFeed).
func editIn(ctx context.Context, db *DB, id int, edit func(f *Feed)) error {
	base, err := db.FeedByID(ctx, id)
	if err != nil {
		return err
	}
	cur := base.clone()
	edit(cur)
	return db.SaveFeed(ctx, base, cur)
}

// editFeed is editIn in a write session of its own: a test's stand-in for an
// operator edit or a concurrent writer.
func editFeed(t *testing.T, id int, edit func(f *Feed)) {
	t.Helper()
	if err := withDB(true, func(ctx context.Context, db *DB) error {
		return editIn(ctx, db, id, edit)
	}); err != nil {
		t.Errorf("edit feed %d: %v", id, err)
	}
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
			live, err := db.FeedByID(ctx, it.Feed.id)
			if err != nil {
				return err
			}
			cp := *it
			cp.Feed = live
			if preps[i], err = engine.Prepare(cp.articleData(stamp), gz); err != nil {
				return err
			}
			preps[i].Tier = it.tier
		}
		_, err := db.Tx().Append(ctx, stamp, preps, nil)
		return err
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
	if err := withDB(false, func(ctx context.Context, db *DB) error {
		feeds, err := db.Feeds(ctx)
		for _, ch := range feeds {
			n += ch.Total
		}
		return err
	}); err != nil {
		t.Fatalf("articleTotal: %v", err)
	}
	return n
}

// feedTotal is one feed's stored article count.
func feedTotal(t *testing.T, id int) int {
	t.Helper()
	var n int
	if err := withDB(false, func(ctx context.Context, db *DB) error {
		ch, err := db.FeedByID(ctx, id)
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
	if _, err := openStore(ctx); err != nil { // creates drr.db when missing (Mode Migrate)
		t.Fatalf("holdStoreLock: open store: %v", err)
	}
	closeStore()
	// Reopens under the lock must not write: Mode Existing, as production's
	// non-serve commands open.
	refuseMissingStores(t)
	restore := engine.SetTimeoutsForTest(50*time.Millisecond, 50*time.Millisecond)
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
	if _, err := os.Stat(filepath.Join(globals.Store, engine.FileName)); errors.Is(err, fs.ErrNotExist) {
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
	path := filepath.Join(globals.Store, engine.FileName)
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
