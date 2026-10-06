package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"drr/engine"
)

// The facade's own tests (step-2 design §1.6): what one store session loads,
// flushes and refuses.

// engineOwned are the Feed fields the engine owns: loaded read-only, never
// flushed, refused by AddFeed.
var engineOwned = map[string]bool{
	"Total": true, "Unread": true, "Saved": true, "ContentBytes": true, "AssetBytes": true, "CreatedAt": true,
}

// writableFeedFields are the indexes of the Feed fields a session writes:
// exported, not embedded, not engine-owned. Both reflection tests below walk
// exactly this set.
func writableFeedFields() []int {
	ft := reflect.TypeFor[Feed]()
	var out []int
	for i := range ft.NumField() {
		if sf := ft.Field(i); sf.IsExported() && !sf.Anonymous && !engineOwned[sf.Name] {
			out = append(out, i)
		}
	}
	return out
}

// setDistinct sets v to a non-zero value of its kind derived from n, so fields
// given different n never hold equal values (a bool can only be true), or
// reports false for a kind it does not handle.
func setDistinct(v reflect.Value, n int) bool {
	switch v.Kind() {
	case reflect.String:
		v.SetString(fmt.Sprintf("v%d", n))
	case reflect.Int, reflect.Int64:
		v.SetInt(int64(100 + n))
	case reflect.Uint32:
		v.SetUint(uint64(100 + n))
	case reflect.Bool:
		v.SetBool(true)
	case reflect.Slice:
		s := reflect.MakeSlice(v.Type(), 1, 1)
		if !setDistinct(s.Index(0), n) {
			return false
		}
		v.Set(s)
	default:
		return false
	}
	return true
}

// Every writable Feed field reaches exactly one FeedPatch field, and every
// FeedPatch field is reached: a field valuesOf or patchOf forgot would never
// be flushed, and nothing else would notice.
func TestFacadePatchCoversEveryWritableFeedField(t *testing.T) {
	ft := reflect.TypeFor[Feed]()
	hit := map[string]string{}
	for _, i := range writableFeedFields() {
		sf := ft.Field(i)
		var f Feed
		if !setDistinct(reflect.ValueOf(&f).Elem().Field(i), i) {
			t.Fatalf("Feed.%s: unhandled kind %s", sf.Name, sf.Type)
		}
		p, changed := patchOf(valuesOf(&Feed{}), valuesOf(&f))
		if !changed {
			t.Errorf("Feed.%s: a change is not seen by valuesOf/patchOf", sf.Name)
			continue
		}
		pv := reflect.ValueOf(p)
		var named []string
		for j := range pv.NumField() {
			if !pv.Field(j).IsNil() {
				named = append(named, pv.Type().Field(j).Name)
			}
		}
		if len(named) != 1 {
			t.Errorf("Feed.%s: patch names %v, want exactly one column", sf.Name, named)
			continue
		}
		if prev, dup := hit[named[0]]; dup {
			t.Errorf("FeedPatch.%s is reached by both Feed.%s and Feed.%s", named[0], prev, sf.Name)
		}
		hit[named[0]] = sf.Name
	}
	pt := reflect.TypeFor[engine.FeedPatch]()
	for j := range pt.NumField() {
		if _, ok := hit[pt.Field(j).Name]; !ok {
			t.Errorf("FeedPatch.%s is reached by no Feed field", pt.Field(j).Name)
		}
	}
}

// Every writable field a session sets is what a fresh handle reads back. The
// feed is built by reflection over writableFeedFields, each field a distinct
// value, and compared field by field: a field rowToFeed forgets, or reads from
// another field's column, fails here even when valuesOf and patchOf have it.
func TestFacadeEveryWritableFieldRoundTrips(t *testing.T) {
	db, _, _ := setupTestDB(t)
	seedFeed(t, db, &Feed{Title: "A", URL: "http://x/a"})
	var want Feed
	wv := reflect.ValueOf(&want).Elem()
	for _, i := range writableFeedFields() {
		if !setDistinct(wv.Field(i), i) {
			t.Fatalf("Feed.%s: unhandled kind %s", wv.Type().Field(i).Name, wv.Type().Field(i).Type)
		}
	}
	if err := withDB(true, func(ctx context.Context, db *DB) error {
		f := db.Feeds()[0]
		id := f.id
		*f = want
		f.id = id
		return db.Commit(ctx)
	}); err != nil {
		t.Fatal(err)
	}
	gv := reflect.ValueOf(reopenDB(t).Feeds()[0]).Elem()
	for _, i := range writableFeedFields() {
		if g, w := gv.Field(i).Interface(), wv.Field(i).Interface(); !reflect.DeepEqual(g, w) {
			t.Errorf("Feed.%s read back %v, want %v", wv.Type().Field(i).Name, g, w)
		}
	}
}

// A fresh store's first feed is id 0, and AddFeed knows the id at once: the
// row is in the session's transaction before Commit.
func TestFacadeAddFeedIDIsKnownAtOnce(t *testing.T) {
	testGlobals(t, Globals{})
	if err := withDB(true, func(ctx context.Context, db *DB) error {
		f := &Feed{Title: "A", URL: "http://x/a"}
		if err := db.AddFeed(f); err != nil {
			return err
		}
		if f.id != 0 {
			t.Errorf("first feed id = %d, want 0", f.id)
		}
		if row, err := db.Tx().Feed(ctx, f.id); err != nil || row.URL != f.URL {
			t.Errorf("Tx().Feed(%d) before Commit = %+v, %v; want the inserted row", f.id, row, err)
		}
		return db.Commit(ctx)
	}); err != nil {
		t.Fatal(err)
	}
}

// AddFeed refuses a feed carrying values the engine owns, and inserts nothing.
func TestFacadeAddFeedRefusesEngineOwnedValues(t *testing.T) {
	db, _, _ := setupTestDB(t)
	created := &Feed{URL: "http://x/6"}
	created.CreatedAt = 1
	for _, f := range []*Feed{
		{URL: "http://x/1", Total: 1}, {URL: "http://x/2", Unread: 1}, {URL: "http://x/3", Saved: 1},
		{URL: "http://x/4", ContentBytes: 1}, {URL: "http://x/5", AssetBytes: 1}, created,
	} {
		if err := db.AddFeed(f); err == nil || !strings.Contains(err.Error(), "engine-owned") {
			t.Errorf("AddFeed(%s) = %v, want the engine-owned refusal", f.URL, err)
		}
	}
	if n := len(reopenDB(t).Feeds()); n != 0 {
		t.Fatalf("store holds %d feeds, want 0", n)
	}
}

// AddFeed writes config and fetch state in one INSERT: a seeded ETag,
// watermark, error, streak, health stamps and boundary GUIDs persist, and
// created_at is set.
func TestFacadeAddFeedPersistsSeededFetchState(t *testing.T) {
	db, _, _ := setupTestDB(t)
	f := &Feed{Title: "A", URL: "http://x/a", ETag: "e", LastModified: "lm", Watermark: 5, FetchError: "x",
		FailStreak: 2, LastOK: 7, LastNew: 9, BoundaryGUIDs: []uint32{1, 2}}
	if err := db.AddFeed(f); err != nil {
		t.Fatal(err)
	}
	got := reopenDB(t).Feeds()[f.id]
	if !reflect.DeepEqual(valuesOf(got), valuesOf(f)) {
		t.Fatalf("read back %+v\nwant %+v", valuesOf(got), valuesOf(f))
	}
	if got.CreatedAt == 0 {
		t.Error("created_at = 0, want the insert's time (D48)")
	}
}

// A write session whose function returns without Commit persists nothing —
// not even the row AddFeed inserted at once — and is not an error.
func TestFacadeWriteWithoutCommitPersistsNothing(t *testing.T) {
	db, _, _ := setupTestDB(t)
	seedFeed(t, db, &Feed{Title: "A", URL: "http://x/a"})
	if err := withDB(true, func(_ context.Context, db *DB) error {
		db.Feeds()[0].Title = "B"
		db.core.DedupDays = 9
		db.core.Recipes["r"] = Recipe{Ingest: "cmd"}
		return db.AddFeed(&Feed{Title: "C", URL: "http://x/c"})
	}); err != nil {
		t.Fatalf("withDB = %v, want nil", err)
	}
	got := reopenDB(t)
	if len(got.Feeds()) != 1 || got.Feeds()[0].Title != "A" || got.core.DedupDays != 0 {
		t.Fatalf("feeds = %v, dd = %d; want only feed A, untouched, and no dd", got.Feeds(), got.core.DedupDays)
	}
	if _, ok := got.core.Recipes["r"]; ok {
		t.Fatal("recipe r persisted without Commit")
	}
}

// The `default` recipe is seeded in memory and written only once edited.
func TestFacadeDefaultRecipeStaysInMemoryUntilEdited(t *testing.T) {
	testGlobals(t, Globals{})
	stored := func() map[string]Recipe {
		var r map[string]Recipe
		if err := withDB(false, func(ctx context.Context, db *DB) error {
			var err error
			r, err = db.Tx().Recipes(ctx)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return r
	}
	if err := withDB(true, func(ctx context.Context, db *DB) error {
		if _, ok := db.core.Recipes[defaultRecipeName]; !ok {
			t.Error("no in-memory default recipe")
		}
		return db.Commit(ctx)
	}); err != nil {
		t.Fatal(err)
	}
	if r := stored(); len(r) != 0 {
		t.Fatalf("stored recipes after an unchanged Commit = %v, want none", r)
	}
	if err := withDB(true, func(ctx context.Context, db *DB) error {
		db.core.Recipes[defaultRecipeName] = Recipe{Pipe: []string{"#minify"}}
		return db.Commit(ctx)
	}); err != nil {
		t.Fatal(err)
	}
	if r := stored(); !slices.Equal(r[defaultRecipeName].Pipe, []string{"#minify"}) {
		t.Fatalf("stored recipes = %v, want the edited default", r)
	}
}

// RemoveFeed deletes the feed in the session: FeedByID answers
// fs.ErrNotExist at once and in a fresh handle; an unknown id is
// fs.ErrNotExist.
func TestFacadeRemoveFeed(t *testing.T) {
	db, _, _ := setupTestDB(t)
	seedFeed(t, db, &Feed{Title: "A", URL: "http://x/a"})
	if err := withDB(true, func(ctx context.Context, db *DB) error {
		if err := db.RemoveFeed(ctx, 0); err != nil {
			return err
		}
		if _, err := db.FeedByID(0); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("FeedByID(0) after RemoveFeed = %v, want fs.ErrNotExist", err)
		}
		if err := db.RemoveFeed(ctx, 99); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("RemoveFeed(99) = %v, want fs.ErrNotExist", err)
		}
		return db.Commit(ctx)
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := reopenDB(t).FeedByID(0); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("FeedByID(0) after reopen = %v, want fs.ErrNotExist", err)
	}
}

// D53: a URL a feed held when the session loaded stays taken for the whole
// session, even after that feed is removed; a later session may claim it.
func TestFacadeURLHeldAtLoadStaysTaken(t *testing.T) {
	db, _, _ := setupTestDB(t)
	seedFeed(t, db, &Feed{Title: "A", URL: "http://x/a"})
	if err := withDB(true, func(ctx context.Context, db *DB) error {
		if err := db.RemoveFeed(ctx, 0); err != nil {
			return err
		}
		err := db.AddFeed(&Feed{Title: "B", URL: "http://x/a"})
		if err == nil || err.Error() != "a feed with this URL already exists (id 0)" || errors.Is(err, os.ErrExist) {
			t.Errorf("AddFeed of a URL held at load = %v, want D4's error naming id 0", err)
		}
		return db.Commit(ctx)
	}); err != nil {
		t.Fatal(err)
	}
	if err := withDB(true, func(ctx context.Context, db *DB) error {
		if err := db.AddFeed(&Feed{Title: "B", URL: "http://x/a"}); err != nil {
			return err
		}
		return db.Commit(ctx)
	}); err != nil {
		t.Fatalf("a later session cannot claim the freed URL: %v", err)
	}
}

// The flush runs in id order and never reaches the UNIQUE index: a session
// that moved feed 0 onto the URL feed 1 still holds in the database (bypassing
// claimURL) gets D4's error from the engine's pre-check, and nothing persists.
func TestFacadeFlushNeverHitsUnique(t *testing.T) {
	db, _, _ := setupTestDB(t)
	seedFeed(t, db, &Feed{Title: "A", URL: "http://x/u1"})
	seedFeed(t, db, &Feed{Title: "B", URL: "http://x/u2"})
	err := withDB(true, func(ctx context.Context, db *DB) error {
		db.Feeds()[0].URL = "http://x/u2"
		db.Feeds()[1].URL = "http://x/u3"
		return db.Commit(ctx)
	})
	if err == nil || !strings.Contains(err.Error(), "a feed with this URL already exists (id 1)") || errors.Is(err, os.ErrExist) {
		t.Fatalf("Commit = %v, want D4's error naming id 1", err)
	}
	got := reopenDB(t).Feeds()
	if got[0].URL != "http://x/u1" || got[1].URL != "http://x/u2" {
		t.Fatalf("URLs = %q, %q; want both untouched", got[0].URL, got[1].URL)
	}
}

// A detached handle's Commit names only the fields its test changed: a value
// another session committed after the handle loaded — a column, a counter —
// survives.
func TestFacadeDetachedCommitKeepsAPeersColumns(t *testing.T) {
	db, _, _ := setupTestDB(t)
	f := &Feed{Title: "A", URL: "http://x/a"}
	seedFeed(t, db, f)
	stale := reopenDB(t)
	if err := withDB(true, func(ctx context.Context, db *DB) error {
		db.Feeds()[0].ETag = "peer"
		db.Feeds()[0].Tag = "peer-tag"
		return db.Commit(ctx)
	}); err != nil {
		t.Fatal(err)
	}
	putArticles(t, &Item{Feed: f, Title: "one", Content: "c"})
	stale.Feeds()[0].Title = "B"
	if err := stale.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	got := reopenDB(t).Feeds()[0]
	if got.Title != "B" || got.ETag != "peer" || got.Tag != "peer-tag" || got.Total != 1 {
		t.Fatalf("feed = title %q etag %q tag %q total %d; want B, peer, peer-tag, 1", got.Title, got.ETag, got.Tag, got.Total)
	}
}

// A write session loads inside its BEGIN IMMEDIATE (spec §3.4 rule (c)): a
// session queued behind another writer sees that writer's committed values.
func TestFacadeWriteSessionLoadsInsideItsTransaction(t *testing.T) {
	db, _, _ := setupTestDB(t)
	seedFeed(t, db, &Feed{Title: "A", URL: "http://x/a"})
	inA, releaseA := make(chan struct{}), make(chan struct{})
	errA, errB := make(chan error, 1), make(chan error, 1)
	go func() {
		errA <- withDB(true, func(ctx context.Context, db *DB) error {
			db.Feeds()[0].ETag = "set-by-A"
			close(inA)
			<-releaseA
			return db.Commit(ctx)
		})
	}()
	<-inA
	var seen string
	go func() {
		errB <- withDB(true, func(ctx context.Context, db *DB) error {
			seen = db.Feeds()[0].ETag
			return db.Commit(ctx)
		})
	}()
	time.Sleep(100 * time.Millisecond) // B is queued on the write connection
	close(releaseA)
	if err := <-errA; err != nil {
		t.Fatal(err)
	}
	if err := <-errB; err != nil {
		t.Fatal(err)
	}
	if seen != "set-by-A" {
		t.Fatalf("the queued session loaded ETag %q, want A's committed %q", seen, "set-by-A")
	}
}

// commitCountFS counts the engine's COMMIT gate: one per write transaction.
type commitCountFS struct {
	engine.FS
	commits atomic.Int64
}

func (c *commitCountFS) Commit() error {
	c.commits.Add(1)
	return c.FS.Commit()
}

// writeAssetFile writes an asset file under the data dir.
func writeAssetFile(t *testing.T, dir, key string) string {
	t.Helper()
	p := filepath.Join(dir, filepath.FromSlash(key))
	if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("png"), 0o640); err != nil {
		t.Fatal(err)
	}
	return p
}

// D47: a write that zeroed an asset reference is followed by exactly one
// sweep (its own write transaction), which unlinks the file; a write that
// zeroed nothing runs none.
func TestFacadeSweepsOnceAfterAWriteThatZeroedARef(t *testing.T) {
	db, _, dir := setupTestDB(t)
	f := &Feed{Title: "A", URL: "http://x/a"}
	seedFeed(t, db, f)
	const key = "assets/ab/0123456789abcdef.png"
	p := writeAssetFile(t, dir, key)
	putArticles(t, &Item{Feed: f, Title: "pic", Content: `<img src="` + key + `">`})

	cfs := &commitCountFS{FS: engine.OSFS()}
	closeStore()
	storeOptions.FS = cfs
	if err := withDB(true, func(ctx context.Context, db *DB) error {
		db.Feeds()[0].Title = "B"
		return db.Commit(ctx)
	}); err != nil {
		t.Fatal(err)
	}
	if n := cfs.commits.Load(); n != 1 {
		t.Fatalf("a write that zeroed nothing: %d commits, want 1 (no sweep)", n)
	}
	cfs.commits.Store(0)
	if err := withDB(true, func(ctx context.Context, db *DB) error {
		if err := db.RemoveFeed(ctx, 0); err != nil {
			return err
		}
		return db.Commit(ctx)
	}); err != nil {
		t.Fatal(err)
	}
	if n := cfs.commits.Load(); n != 2 {
		t.Fatalf("a write that zeroed a reference: %d commits, want 2 (the write, then one sweep)", n)
	}
	if _, err := os.Stat(p); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("asset after the sweep: %v, want it unlinked", err)
	}
}
