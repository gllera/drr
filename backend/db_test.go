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
	"testing"

	"drr/engine"
)

// The store session's own tests (D74, the storage-collapse spec §2.5): what a
// session writes, what it refuses, and what a rolled-back one leaves behind.

// engineOwned are the Feed fields the engine owns: read with the feed, never
// written by SaveFeed, refused by AddFeed.
var engineOwned = map[string]bool{
	"Total": true, "Unread": true, "Saved": true, "ContentBytes": true, "AssetBytes": true, "CreatedAt": true,
}

// writableFeedFields are the indexes of the Feed fields a session writes:
// exported, not embedded, not engine-owned.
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

// A save names exactly the columns its feed changed: a title edit writes the
// title alone, so a column a peer wrote after the base was read survives, and
// gen moves once (title is reader-facing). An unchanged save issues no
// statement at all: it succeeds even for a feed the store does not hold, and
// gen does not move.
func TestSaveFeedWritesOnlyTheChangedColumns(t *testing.T) {
	db, _ := setupTestDB(t)
	seedFeed(t, db, &Feed{Title: "A", URL: "http://x/a", ETag: "e0"})
	gen0 := storeGen(t)
	if err := withDB(true, func(ctx context.Context, db *DB) error {
		base, err := db.FeedByID(ctx, 0)
		if err != nil {
			return err
		}
		// The peer: the same column set, written after base was read.
		peer := base.clone()
		peer.ETag = "peer"
		if err := db.SaveFeed(ctx, base, peer); err != nil {
			return err
		}
		cur := base.clone()
		cur.Title = "B"
		return db.SaveFeed(ctx, base, cur)
	}); err != nil {
		t.Fatal(err)
	}
	got := reopenDB(t).Feeds()[0]
	if got.Title != "B" || got.ETag != "peer" {
		t.Fatalf("feed = title %q etag %q; want B and the peer's etag kept", got.Title, got.ETag)
	}
	if g := storeGen(t); g != gen0+1 {
		t.Fatalf("gen %d → %d, want one bump for the title edit", gen0, g)
	}

	if err := withDB(true, func(ctx context.Context, db *DB) error {
		f, err := db.FeedByID(ctx, 0)
		if err != nil {
			return err
		}
		if err := db.SaveFeed(ctx, f, f.clone()); err != nil {
			return fmt.Errorf("unchanged save: %w", err)
		}
		ghost := &Feed{id: 99, Title: "G", URL: "http://x/g"}
		if err := db.SaveFeed(ctx, ghost, ghost.clone()); err != nil {
			return fmt.Errorf("unchanged save of an unknown feed ran a statement: %w", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if g := storeGen(t); g != gen0+1 {
		t.Fatalf("gen moved to %d on an unchanged save, want %d", g, gen0+1)
	}
}

// Every writable Feed field reaches exactly one FeedPatch field, every
// FeedPatch field is reached, and a save of each field alone — then of all of
// them at once — is what a fresh session reads back, the other fields
// untouched: a field valuesOf, patchOf or rowToFeed forgot would never be
// written or read, and nothing else would notice.
func TestSaveFeedCoversEveryWritableField(t *testing.T) {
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

	db, _ := setupTestDB(t)
	seedFeed(t, db, &Feed{Title: "A", URL: "http://x/a"})
	save := func(edit func(cur reflect.Value)) (before, after *Feed) {
		t.Helper()
		if err := withDB(true, func(ctx context.Context, db *DB) error {
			base, err := db.FeedByID(ctx, 0)
			if err != nil {
				return err
			}
			before = base.clone()
			cur := base.clone()
			edit(reflect.ValueOf(cur).Elem())
			return db.SaveFeed(ctx, base, cur)
		}); err != nil {
			t.Fatal(err)
		}
		return before, reopenDB(t).Feeds()[0]
	}
	for _, i := range writableFeedFields() {
		name := ft.Field(i).Name
		var want reflect.Value
		before, after := save(func(cur reflect.Value) {
			setDistinct(cur.Field(i), i)
			want = cur.Field(i)
		})
		av, bv := reflect.ValueOf(after).Elem(), reflect.ValueOf(before).Elem()
		if !reflect.DeepEqual(av.Field(i).Interface(), want.Interface()) {
			t.Errorf("Feed.%s read back %v, want %v", name, av.Field(i).Interface(), want.Interface())
		}
		for _, j := range writableFeedFields() {
			if j != i && !reflect.DeepEqual(av.Field(j).Interface(), bv.Field(j).Interface()) {
				t.Errorf("saving Feed.%s alone changed Feed.%s: %v → %v", name, ft.Field(j).Name, bv.Field(j).Interface(), av.Field(j).Interface())
			}
		}
	}
	var want Feed
	wv := reflect.ValueOf(&want).Elem()
	for _, i := range writableFeedFields() {
		setDistinct(wv.Field(i), i+1000)
	}
	_, after := save(func(cur reflect.Value) {
		for _, i := range writableFeedFields() {
			cur.Field(i).Set(wv.Field(i))
		}
	})
	av := reflect.ValueOf(after).Elem()
	for _, i := range writableFeedFields() {
		if g, w := av.Field(i).Interface(), wv.Field(i).Interface(); !reflect.DeepEqual(g, w) {
			t.Errorf("all at once: Feed.%s read back %v, want %v", ft.Field(i).Name, g, w)
		}
	}
}

// A save onto a URL another feed holds is D4's error naming that feed, never
// the busy class, and the session returning it persists nothing — not even
// the feed it added first.
func TestSaveFeedRefusesATakenURL(t *testing.T) {
	db, _ := setupTestDB(t)
	seedFeed(t, db, &Feed{Title: "A", URL: "http://x/u1"})
	seedFeed(t, db, &Feed{Title: "B", URL: "http://x/u2"})
	err := withDB(true, func(ctx context.Context, db *DB) error {
		if err := db.AddFeed(ctx, &Feed{Title: "C", URL: "http://x/u3"}); err != nil {
			return err
		}
		base, err := db.FeedByID(ctx, 0)
		if err != nil {
			return err
		}
		cur := base.clone()
		cur.URL = "http://x/u2"
		return db.SaveFeed(ctx, base, cur)
	})
	if err == nil || !strings.Contains(err.Error(), "a feed with this URL already exists (id 1)") || errors.Is(err, os.ErrExist) {
		t.Fatalf("withDB = %v, want D4's error naming id 1", err)
	}
	got := reopenDB(t).Feeds()
	if len(got) != 2 || got[0].URL != "http://x/u1" || got[1].URL != "http://x/u2" {
		t.Fatalf("feeds = %v; want A and B untouched and no C", got)
	}
}

// A fresh store's first feed is id 0, and AddFeed knows the id at once: the
// row is in the session's transaction, found by id and by URL.
func TestAddFeedIDIsKnownAtOnce(t *testing.T) {
	testGlobals(t, Globals{})
	if err := withDB(true, func(ctx context.Context, db *DB) error {
		f := &Feed{Title: "A", URL: "http://x/a"}
		if err := db.AddFeed(ctx, f); err != nil {
			return err
		}
		if f.id != 0 || f.CreatedAt == 0 {
			t.Errorf("first feed id = %d, created_at %d; want 0 and the insert's time", f.id, f.CreatedAt)
		}
		if row, err := db.Tx().Feed(ctx, f.id); err != nil || row.URL != f.URL {
			t.Errorf("Tx().Feed(%d) = %+v, %v; want the inserted row", f.id, row, err)
		}
		if got, err := db.FeedByURL(ctx, f.URL); err != nil || got == nil || got.id != f.id {
			t.Errorf("FeedByURL(%q) = %v, %v; want feed %d", f.URL, got, err, f.id)
		}
		if got, err := db.FeedByURL(ctx, "http://x/none"); got != nil || err != nil {
			t.Errorf("FeedByURL of an unheld URL = %v, %v; want nil, nil", got, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if n := len(reopenDB(t).Feeds()); n != 1 {
		t.Fatalf("store holds %d feeds, want 1", n)
	}
}

// AddFeed refuses a feed carrying values the engine owns, and inserts nothing.
func TestAddFeedRefusesEngineOwnedValues(t *testing.T) {
	setupTestDB(t)
	created := &Feed{URL: "http://x/6"}
	created.CreatedAt = 1
	for _, f := range []*Feed{
		{URL: "http://x/1", Total: 1}, {URL: "http://x/2", Unread: 1}, {URL: "http://x/3", Saved: 1},
		{URL: "http://x/4", ContentBytes: 1}, {URL: "http://x/5", AssetBytes: 1}, created,
	} {
		err := withDB(true, func(ctx context.Context, db *DB) error { return db.AddFeed(ctx, f) })
		if err == nil || !strings.Contains(err.Error(), "engine-owned") {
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
func TestAddFeedPersistsSeededFetchState(t *testing.T) {
	db, _ := setupTestDB(t)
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

// A write session whose function returns errRollback persists nothing — not
// the feed edit, the dd default, the recipe, the watch rule, nor the row
// AddFeed inserted at once — and withDB answers nil. Any other error is
// returned as is.
func TestRollbackPersistsNothing(t *testing.T) {
	db, _ := setupTestDB(t)
	seedFeed(t, db, &Feed{Title: "A", URL: "http://x/a"})
	gen0 := storeGen(t)
	if err := withDB(true, func(ctx context.Context, db *DB) error {
		base, err := db.FeedByID(ctx, 0)
		if err != nil {
			return err
		}
		cur := base.clone()
		cur.Title = "B"
		if err := db.SaveFeed(ctx, base, cur); err != nil {
			return err
		}
		if err := db.SetDedupDays(ctx, 9); err != nil {
			return err
		}
		if err := db.PutRecipe(ctx, "r", Recipe{Ingest: "cmd"}); err != nil {
			return err
		}
		if _, err := db.SetWatchRule(ctx, "w", "title=/x/"); err != nil {
			return err
		}
		if err := db.AddFeed(ctx, &Feed{Title: "C", URL: "http://x/c"}); err != nil {
			return err
		}
		return errRollback
	}); err != nil {
		t.Fatalf("withDB = %v, want nil", err)
	}
	got := reopenDB(t)
	if feeds := got.Feeds(); len(feeds) != 1 || feeds[0].Title != "A" || got.DedupDays() != 0 {
		t.Fatalf("feeds = %v, dd = %d; want only feed A, untouched, and no dd", feeds, got.DedupDays())
	}
	if _, ok := got.Recipes()["r"]; ok {
		t.Fatal("recipe r persisted from a rolled-back session")
	}
	if specs := watchSpecs(t); len(specs) != 0 {
		t.Fatalf("watch rules = %v, want none", specs)
	}
	if g := got.Gen(); g != gen0 {
		t.Fatalf("gen %d → %d, want it rolled back", gen0, g)
	}

	boom := errors.New("boom")
	if err := withDB(true, func(context.Context, *DB) error { return fmt.Errorf("wrapped: %w", boom) }); !errors.Is(err, boom) {
		t.Fatalf("withDB of a failing session = %v, want it returned", err)
	}
}

// The `default` recipe is seeded in memory and written only once edited: a
// put of the value the session already answers writes nothing.
func TestDefaultRecipeStaysInMemoryUntilEdited(t *testing.T) {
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
		recipes, err := db.Recipes(ctx)
		if err != nil {
			return err
		}
		r, ok := recipes[defaultRecipeName]
		if !ok || !slices.Equal(r.Pipe, defaultRootPipe()) {
			t.Errorf("Recipes()[default] = %+v, %v; want the in-memory default", r, ok)
		}
		return db.PutRecipe(ctx, defaultRecipeName, Recipe{Pipe: defaultRootPipe()})
	}); err != nil {
		t.Fatal(err)
	}
	if r := stored(); len(r) != 0 {
		t.Fatalf("stored recipes after an unchanged put = %v, want none", r)
	}
	if err := withDB(true, func(ctx context.Context, db *DB) error {
		return db.PutRecipe(ctx, defaultRecipeName, Recipe{Pipe: []string{"#minify"}})
	}); err != nil {
		t.Fatal(err)
	}
	if r := stored(); !slices.Equal(r[defaultRecipeName].Pipe, []string{"#minify"}) {
		t.Fatalf("stored recipes = %v, want the edited default", r)
	}
}

// A session reads the recipes table once: Recipes keeps answering that read
// while nothing but the engine below the session writes the table, and the
// session's own PutRecipe and DeleteRecipe drop it, so Recipes follows them.
// Each answer is the caller's copy: editing it changes no later answer.
func TestSessionReadsRecipesOnce(t *testing.T) {
	testGlobals(t, Globals{})
	want := Recipe{Ingest: "cmd", Pipe: []string{"#minify"}}
	if err := withDB(true, func(ctx context.Context, db *DB) error {
		first, err := db.Recipes(ctx)
		if err != nil {
			return err
		}
		first["edited"] = Recipe{Ingest: "x"}
		first[defaultRecipeName].Pipe[0] = "#edited"
		if err := db.Tx().PutRecipe(ctx, "below", Recipe{Ingest: "y"}); err != nil {
			return err
		}
		again, err := db.Recipes(ctx)
		if err != nil {
			return err
		}
		if len(again) != 1 || !slices.Equal(again[defaultRecipeName].Pipe, defaultRootPipe()) {
			t.Errorf("second Recipes = %v, want the first read's answer, unedited: the in-memory default alone", again)
		}
		if err := db.PutRecipe(ctx, "r", want); err != nil {
			return err
		}
		afterPut, err := db.Recipes(ctx)
		if err != nil {
			return err
		}
		if r, ok := afterPut["r"]; !ok || !recipeEqual(r, want) {
			t.Errorf("Recipes after PutRecipe = %v, want r = %+v", afterPut, want)
		}
		if _, ok := afterPut["below"]; !ok {
			t.Errorf("Recipes after PutRecipe = %v, want a fresh read of the table", afterPut)
		}
		if err := db.DeleteRecipe(ctx, "r"); err != nil {
			return err
		}
		afterDelete, err := db.Recipes(ctx)
		if err != nil {
			return err
		}
		if _, ok := afterDelete["r"]; ok {
			t.Errorf("Recipes after DeleteRecipe = %v, still holds r", afterDelete)
		}
		return errRollback
	}); err != nil {
		t.Fatal(err)
	}
}

// withFeedBatches sets removeFeed's batch budget to n rows and between as the
// seam between its sessions, for the test's duration.
func withFeedBatches(t *testing.T, n int, between func()) {
	t.Helper()
	oldBudget, oldBetween := feedBatchBudget, betweenFeedBatches
	feedBatchBudget, betweenFeedBatches = n, between
	t.Cleanup(func() { feedBatchBudget, betweenFeedBatches = oldBudget, oldBetween })
}

// removeFeed runs its own sessions (D77): the feed is gone in a fresh
// session, the confirmation states its article and ★ Saved counts, an unknown
// id is fs.ErrNotExist with nothing changed, and a negative id is an error
// but not a 404.
func TestRemoveFeed(t *testing.T) {
	db, _ := setupTestDB(t)
	a := &Feed{Title: "A", URL: "http://x/a"}
	seedFeed(t, db, a)
	putArticles(t, &Item{Feed: a, Title: "one", Content: "c"}, &Item{Feed: a, Title: "two", Content: "c"})
	saveArticles(t, 1)
	if res, err := removeFeed(ctx, a.id, nil); err != nil || res != (engine.FeedDeleted{Articles: 2, Saved: 1}) {
		t.Fatalf("removeFeed = %+v, %v; want {2 1}", res, err)
	}
	if _, err := reopenDB(t).FeedByID(a.id); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("FeedByID(%d) after removeFeed = %v, want fs.ErrNotExist", a.id, err)
	}
	if res, err := removeFeed(ctx, 99, nil); !errors.Is(err, fs.ErrNotExist) || res != (engine.FeedDeleted{}) {
		t.Errorf("removeFeed(99) = %+v, %v; want nothing and fs.ErrNotExist", res, err)
	}
	if _, err := removeFeed(ctx, -1, nil); err == nil || errors.Is(err, fs.ErrNotExist) {
		t.Errorf("removeFeed(-1) = %v, want an error that is not fs.ErrNotExist", err)
	}
}

// D77: removeFeed deletes in budgeted write sessions, one engine batch each,
// lowest ids first. With a budget of 2 a five-article feed goes in three
// sessions; between them the feed is still there with fewer articles and the
// store check is clean, every session moved gen, the other feed is
// untouched, and the confirmation sums the batches, ★ Saved included.
func TestRemoveFeedRunsBudgetedSessions(t *testing.T) {
	db, _ := setupTestDB(t)
	a := &Feed{Title: "A", URL: "http://x/a"}
	b := &Feed{Title: "B", URL: "http://x/b"}
	seedFeed(t, db, a)
	seedFeed(t, db, b)
	var items []*Item
	for i := range 5 {
		items = append(items, &Item{Feed: a, Title: fmt.Sprint("a", i), Content: "c"})
	}
	putArticles(t, append(items, &Item{Feed: b, Title: "b", Content: "c"})...)
	saveArticles(t, 0, 4, 5)
	var totals []int
	withFeedBatches(t, 2, func() {
		totals = append(totals, feedTotal(t, a.id))
		assertStoreClean(t)
	})
	gen := storeGen(t)
	res, err := removeFeed(ctx, a.id, nil)
	if err != nil || res != (engine.FeedDeleted{Articles: 5, Saved: 2}) {
		t.Fatalf("removeFeed = %+v, %v; want {5 2}", res, err)
	}
	if !slices.Equal(totals, []int{3, 1}) {
		t.Errorf("the feed's total between sessions = %v, want [3 1]: three sessions of at most 2", totals)
	}
	if got := storeGen(t); got != gen+3 {
		t.Errorf("gen %d → %d, want +3, one per session", gen, got)
	}
	if _, err := reopenDB(t).FeedByID(a.id); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("FeedByID(a) = %v, want fs.ErrNotExist", err)
	}
	if n := feedTotal(t, b.id); n != 1 {
		t.Errorf("the other feed holds %d articles, want 1", n)
	}
	assertStoreClean(t)
}

// D77, Review Focus 2: a fetch's session that appends to the feed between two
// of removeFeed's sessions does not end the loop early. Four articles at a
// budget of 2 would take two sessions; the append after the first makes it
// three, the confirmation counts the late article, and nothing of the feed is
// left.
func TestRemoveFeedAppendBetweenSessionsExtendsTheLoop(t *testing.T) {
	db, _ := setupTestDB(t)
	a := &Feed{Title: "A", URL: "http://x/a"}
	seedFeed(t, db, a)
	putArticles(t, &Item{Feed: a, Title: "1", Content: "c"}, &Item{Feed: a, Title: "2", Content: "c"},
		&Item{Feed: a, Title: "3", Content: "c"}, &Item{Feed: a, Title: "4", Content: "c"})
	calls := 0
	withFeedBatches(t, 2, func() {
		if calls++; calls == 1 {
			putArticles(t, &Item{Feed: a, Title: "late", Content: "c"})
		}
	})
	res, err := removeFeed(ctx, a.id, nil)
	if err != nil || res != (engine.FeedDeleted{Articles: 5}) {
		t.Fatalf("removeFeed = %+v, %v; want {5 0}", res, err)
	}
	if calls != 2 {
		t.Errorf("%d seams between sessions, want 2 (three sessions)", calls)
	}
	if n := len(storedArticles(t)); n != 0 {
		t.Errorf("%d articles left, want none", n)
	}
	if _, err := reopenDB(t).FeedByID(a.id); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("FeedByID(a) = %v, want fs.ErrNotExist", err)
	}
	assertStoreClean(t)
}

// D77, Review Focus 2: removeFeed interrupted between sessions (here its
// context cancelled after the first, as a client that went away or a Ctrl-C)
// returns the interruption and leaves the feed with fewer articles, exact
// counters and a clean store check; the next removeFeed finishes it,
// confirming what was left.
func TestRemoveFeedInterruptedFinishesOnTheNextCall(t *testing.T) {
	db, _ := setupTestDB(t)
	a := &Feed{Title: "A", URL: "http://x/a"}
	seedFeed(t, db, a)
	putArticles(t, &Item{Feed: a, Title: "1", Content: "c"}, &Item{Feed: a, Title: "2", Content: "c"},
		&Item{Feed: a, Title: "3", Content: "c"}, &Item{Feed: a, Title: "4", Content: "c"},
		&Item{Feed: a, Title: "5", Content: "c"})
	saveArticles(t, 1, 3)
	cctx, cancel := context.WithCancel(ctx)
	defer cancel()
	withFeedBatches(t, 2, cancel)
	res, err := removeFeed(cctx, a.id, nil)
	if !errors.Is(err, context.Canceled) || res != (engine.FeedDeleted{Articles: 2, Saved: 1}) {
		t.Fatalf("interrupted removeFeed = %+v, %v; want the first batch {2 1} and context.Canceled", res, err)
	}
	if n := feedTotal(t, a.id); n != 3 {
		t.Errorf("the interrupted feed holds %d articles, want 3", n)
	}
	assertStoreClean(t)
	withFeedBatches(t, 2, nil)
	if res, err := removeFeed(ctx, a.id, nil); err != nil || res != (engine.FeedDeleted{Articles: 3, Saved: 1}) {
		t.Fatalf("the next removeFeed = %+v, %v; want what was left, {3 1}", res, err)
	}
	if _, err := reopenDB(t).FeedByID(a.id); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("FeedByID(a) = %v, want fs.ErrNotExist", err)
	}
	assertStoreClean(t)
}

// D77: a feed another deletion finished between two of removeFeed's sessions
// ends the loop as done, not as a 404: the confirmation is what this call's
// own batches deleted.
func TestRemoveFeedVanishedBetweenSessionsIsDone(t *testing.T) {
	db, _ := setupTestDB(t)
	a := &Feed{Title: "A", URL: "http://x/a"}
	seedFeed(t, db, a)
	putArticles(t, &Item{Feed: a, Title: "1", Content: "c"}, &Item{Feed: a, Title: "2", Content: "c"},
		&Item{Feed: a, Title: "3", Content: "c"}, &Item{Feed: a, Title: "4", Content: "c"},
		&Item{Feed: a, Title: "5", Content: "c"})
	var other engine.FeedDeleted
	calls := 0
	withFeedBatches(t, 2, func() {
		if calls++; calls > 1 {
			return
		}
		feedBatchBudget = 100 // the concurrent deletion finishes in one session
		var err error
		if other, err = removeFeed(ctx, a.id, nil); err != nil {
			t.Errorf("the concurrent removeFeed: %v", err)
		}
		feedBatchBudget = 2
	})
	res, err := removeFeed(ctx, a.id, nil)
	if err != nil || res != (engine.FeedDeleted{Articles: 2}) {
		t.Fatalf("removeFeed = %+v, %v; want its own first batch {2 0} and no error", res, err)
	}
	if other != (engine.FeedDeleted{Articles: 3}) {
		t.Errorf("the concurrent removeFeed = %+v, want the rest, {3 0}", other)
	}
	assertStoreClean(t)
}

// removeFeed's guard runs in the first session, on the feed as that session
// reads it, before anything is deleted: a refusal deletes nothing.
func TestRemoveFeedGuardRefusalDeletesNothing(t *testing.T) {
	db, _ := setupTestDB(t)
	a := &Feed{Title: "A", URL: "http://x/a"}
	seedFeed(t, db, a)
	putArticles(t, &Item{Feed: a, Title: "1", Content: "c"}, &Item{Feed: a, Title: "2", Content: "c"},
		&Item{Feed: a, Title: "3", Content: "c"})
	withFeedBatches(t, 2, nil)
	refused := errors.New("refused")
	var seen int
	_, err := removeFeed(ctx, a.id, func(f *Feed) error { seen = f.Total; return refused })
	if !errors.Is(err, refused) || seen != 3 {
		t.Fatalf("guarded removeFeed = %v (the guard saw total %d); want the refusal over total 3", err, seen)
	}
	if n := feedTotal(t, a.id); n != 3 {
		t.Errorf("the refused feed holds %d articles, want 3", n)
	}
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

// D47: the asset sweep runs once after a committed write that zeroed a
// reference, and not after one that zeroed nothing nor after a rolled-back
// one. An unreferenced key left by a write that never swept (here a raw
// engine write) is the witness: only a sweep unlinks it.
func TestSweepsOnceAfterAWriteThatZeroedARef(t *testing.T) {
	db, dir := setupTestDB(t)
	a := &Feed{Title: "A", URL: "http://x/a"}
	b := &Feed{Title: "B", URL: "http://x/b"}
	seedFeed(t, db, a)
	seedFeed(t, db, b)
	const keyA, keyB = "assets/ab/0123456789abcdef.png", "assets/cd/0123456789abcdef.png"
	pa, pb := writeAssetFile(t, dir, keyA), writeAssetFile(t, dir, keyB)
	putArticles(t, &Item{Feed: a, Title: "a", Content: `<img src="` + keyA + `">`},
		&Item{Feed: b, Title: "b", Content: `<img src="` + keyB + `">`})
	s, err := openStore(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Write(ctx, func(tx *engine.Tx) error {
		_, err := tx.DeleteFeedBatch(ctx, a.id, engine.ExpireBudget)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	stillThere := func(when string) {
		t.Helper()
		if _, err := os.Stat(pa); err != nil {
			t.Fatalf("%s: the unreferenced asset is gone (%v), want no sweep", when, err)
		}
	}
	stillThere("after the raw delete")

	if err := withDB(true, func(ctx context.Context, db *DB) error {
		base, err := db.FeedByID(ctx, b.id)
		if err != nil {
			return err
		}
		cur := base.clone()
		cur.Title = "B2"
		return db.SaveFeed(ctx, base, cur)
	}); err != nil {
		t.Fatal(err)
	}
	stillThere("after a write that zeroed nothing")

	if err := withDB(true, func(ctx context.Context, db *DB) error {
		if _, err := db.Tx().DeleteFeedBatch(ctx, b.id, engine.ExpireBudget); err != nil {
			return err
		}
		return errRollback
	}); err != nil {
		t.Fatal(err)
	}
	stillThere("after a rolled-back write that zeroed a reference")
	if _, err := os.Stat(pb); err != nil {
		t.Fatalf("a rolled-back delete unlinked its asset: %v", err)
	}

	if _, err := removeFeed(ctx, b.id, nil); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{pa, pb} {
		if _, err := os.Stat(p); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("asset %s after the sweep: %v, want it unlinked", p, err)
		}
	}
}
