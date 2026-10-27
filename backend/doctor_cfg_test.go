package main

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"drr/engine"
	"drr/ingest"
)

// cfgMarks reads every checkpoint by name.
func cfgMarks(t *testing.T) map[string]engine.Checkpoint {
	t.Helper()
	m := map[string]engine.Checkpoint{}
	err := withDB(false, func(ctx context.Context, db *DB) error {
		cps, err := db.Tx().Checkpoints(ctx)
		for _, c := range cps {
			m[c.Name] = c
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// putRecipes stores recipes by name, in one write session each.
func putRecipes(t *testing.T, rs map[string]Recipe) {
	t.Helper()
	for _, name := range slices.Sorted(maps.Keys(rs)) {
		if err := withDB(true, func(ctx context.Context, db *DB) error { return db.PutRecipe(ctx, name, rs[name]) }); err != nil {
			t.Fatal(err)
		}
	}
}

// D173: a pipe, recipe, ingest or dedup-title change records the
// checkpoint cfg-<id> at the store's last article id, in the same write.
func TestSaveFeedMarksConfigChange(t *testing.T) {
	db, _ := setupTestDB(t)
	f := &Feed{Title: "A", URL: "http://x/a"}
	seedFeed(t, db, f)
	putArticles(t, &Item{Feed: f, Title: "a0", Content: "x", Link: "https://example.com/a0"})
	// The feed's own pipe below wins over r's, so r differs in its ingest:
	// moving onto it changes what the fetch runs (checkup M11).
	putRecipes(t, map[string]Recipe{"r": {Ingest: "r-ingest"}})
	edit := func(fn func(*Feed)) { t.Helper(); editFeed(t, f.id, fn) }

	edit(func(f *Feed) { f.Title = "B" })
	edit(func(f *Feed) { f.Pipe = nil }) // the same value re-sent
	if m := cfgMarks(t); len(m) != 0 {
		t.Fatalf("title edit / unchanged pipe left checkpoints %v", m)
	}
	edit(func(f *Feed) { f.Pipe = []string{"#sanitize"} })
	c, ok := cfgMarks(t)["cfg-0"]
	if !ok || c.ID != 0 {
		t.Fatalf("pipe change: checkpoint = %+v (found %v), want cfg-0 at LastID 0", c, ok)
	}
	if d := time.Now().Unix() - c.At; d < 0 || d > 1 {
		t.Errorf("checkpoint At is %ds old, want within a second", d)
	}
	for _, tc := range []struct {
		name string
		fn   func(*Feed)
	}{
		{"recipe", func(f *Feed) { f.Recipe = "r" }},
		{"ingest", func(f *Feed) { f.Ingest = "cmd" }},
		{"dedup-title", func(f *Feed) { f.DedupTitle = true }},
	} {
		putArticles(t, &Item{Feed: f, Title: "n-" + tc.name, Content: "x", Link: "https://example.com/" + tc.name})
		before := cfgMarks(t)["cfg-0"].ID
		edit(tc.fn)
		if got := cfgMarks(t)["cfg-0"].ID; got != before+1 {
			t.Errorf("%s change: cfg-0 at %d, want %d", tc.name, got, before+1)
		}
	}
}

// D173 (checkup M11): a feed edit marks cfg-<id> only when what the
// fetch runs changed, its effective ingest and pipe resolved as the fetch
// resolves them, or its dedup_title: a recipe of "" made "default", a feed
// pipe of ["#default"] over its recipe, a move between two recipes of the
// same content and the built-in ingest named are no change; a pipe that runs
// another step is.
func TestFeedEditMarksByEffect(t *testing.T) {
	db, _ := setupTestDB(t)
	same := Recipe{Pipe: []string{"#readability", "#sanitize"}}
	putRecipes(t, map[string]Recipe{"r1": same, "r2": same})
	feeds := map[string]*Feed{
		"recipe default":   {Title: "D", URL: "http://x/d"},
		"pipe #default":    {Title: "P", URL: "http://x/p", Recipe: "r1"},
		"identical recipe": {Title: "I", URL: "http://x/i", Recipe: "r1"},
		"builtin ingest":   {Title: "B", URL: "http://x/b"},
		"pipe change":      {Title: "C", URL: "http://x/c", Recipe: "r1"},
	}
	for _, name := range slices.Sorted(maps.Keys(feeds)) {
		seedFeed(t, db, feeds[name])
	}
	putArticles(t, &Item{Feed: feeds["pipe change"], Title: "a0", Content: "x", Link: "https://example.com/a0"})
	edits := map[string]func(*Feed){
		"recipe default":   func(f *Feed) { f.Recipe = "default" },
		"pipe #default":    func(f *Feed) { f.Pipe = []string{"#default"} },
		"identical recipe": func(f *Feed) { f.Recipe = "r2" },
		"builtin ingest":   func(f *Feed) { f.Ingest = ingest.Builtin },
		"pipe change":      func(f *Feed) { f.Pipe = []string{"#default", "#minify"} },
	}
	for _, name := range slices.Sorted(maps.Keys(edits)) {
		editFeed(t, feeds[name].id, edits[name])
	}
	var marked []string
	m := cfgMarks(t)
	for name, f := range feeds {
		if _, ok := m[cfgCheckpointName(f.id)]; ok {
			marked = append(marked, name)
		}
	}
	slices.Sort(marked)
	if want := []string{"pipe change"}; !slices.Equal(marked, want) {
		t.Fatalf("marked %v, want %v", marked, want)
	}
	if c := m[cfgCheckpointName(feeds["pipe change"].id)]; c.ID != 0 {
		t.Errorf("pipe change: cfg at %d, want the last article id 0", c.ID)
	}
}

// D173 (checkup M12): a URL change marks the feed, so a teaser feed
// swapped for a full-text one is judged on the new articles; a transform
// write marks every feed whose effective pipe names it, through its own pipe
// or its recipe's, and no other; an unchanged write marks nothing.
func TestURLAndTransformChangesMark(t *testing.T) {
	db, _ := setupTestDB(t)
	run := func(fn func(ctx context.Context, db *DB) error) {
		t.Helper()
		if err := withDB(true, fn); err != nil {
			t.Fatal(err)
		}
	}
	setSpec := func(spec string) {
		t.Helper()
		run(func(ctx context.Context, db *DB) error { return setTransform(ctx, db, "deals", []byte(spec)) })
	}
	setSpec(testTransformSpec)
	putRecipes(t, map[string]Recipe{"cards": {Pipe: []string{"#ai name=deals", "#sanitize"}}})
	own := &Feed{Title: "Own", URL: "http://x/own", Pipe: []string{"#ai name=deals", "#default"}}
	viaRecipe := &Feed{Title: "Recipe", URL: "http://x/recipe", Recipe: "cards"}
	other := &Feed{Title: "Other", URL: "http://x/other", Pipe: []string{"#sanitize"}}
	for _, f := range []*Feed{own, viaRecipe, other} {
		seedFeed(t, db, f)
	}
	putArticles(t, &Item{Feed: other, Title: "a0", Content: "x", Link: "https://example.com/a0"})
	marked := func() []int {
		t.Helper()
		var out []int
		for _, f := range []*Feed{own, viaRecipe, other} {
			if _, ok := cfgMarks(t)[cfgCheckpointName(f.id)]; ok {
				out = append(out, f.id)
			}
		}
		return out
	}
	setSpec(testTransformSpec)
	if got := marked(); len(got) != 0 {
		t.Fatalf("an unchanged transform marked %v", got)
	}
	setSpec(strings.Replace(testTransformSpec, "Find the offers", "Find every offer", 1))
	if got, want := marked(), []int{own.id, viaRecipe.id}; !slices.Equal(got, want) {
		t.Fatalf("a transform change marked %v, want %v", got, want)
	}
	editFeed(t, other.id, func(f *Feed) { setFeedURL(f, "http://x/other-full") })
	if got, want := marked(), []int{own.id, viaRecipe.id, other.id}; !slices.Equal(got, want) {
		t.Fatalf("after a URL change marked %v, want %v", got, want)
	}
}

// A recipe write marks exactly the feeds whose effective ingest or pipe it
// changed, whichever recipe changed (D173): a feed naming it, one on
// default through an empty or unknown Recipe, one on a recipe that expands
// #default when default changes, and not one whose own pipe or recipe skips
// the change. An unchanged put marks nothing; a delete marks its feeds.
func TestRecipeChangeMarksItsFeeds(t *testing.T) {
	db, _ := setupTestDB(t)
	f0 := &Feed{Title: "F0", URL: "http://x/0", Recipe: "r"}
	f1 := &Feed{Title: "F1", URL: "http://x/1", Recipe: "r"}
	f2 := &Feed{Title: "F2", URL: "http://x/2", Recipe: "default"}
	f3 := &Feed{Title: "F3", URL: "http://x/3"}
	f4 := &Feed{Title: "F4", URL: "http://x/4", Recipe: "missing"} // runs on default
	for _, f := range []*Feed{f0, f1, f2, f3, f4} {
		seedFeed(t, db, f)
	}
	art := 0
	newArticle := func() int64 { // moves the store's last id, so a new mark is told from an old one
		t.Helper()
		putArticles(t, &Item{Feed: f0, Title: fmt.Sprintf("a%d", art), Content: "x", Link: fmt.Sprintf("https://example.com/a%d", art)})
		art++
		return int64(art - 1)
	}
	newArticle()
	// at is every cfg mark by name, at its article id.
	at := func() map[string]int64 {
		out := map[string]int64{}
		for name, c := range cfgMarks(t) {
			out[name] = c.ID
		}
		return out
	}
	run := func(fn func(ctx context.Context, db *DB) error) {
		t.Helper()
		if err := withDB(true, fn); err != nil {
			t.Fatal(err)
		}
	}
	put := func(name string, r Recipe) {
		run(func(ctx context.Context, db *DB) error { return db.PutRecipe(ctx, name, r) })
	}
	put("r", Recipe{Pipe: []string{"#sanitize"}})
	if got := at(); !maps.Equal(got, map[string]int64{"cfg-0": 0, "cfg-1": 0}) {
		t.Fatalf("put r marked %v, want cfg-0 cfg-1", got)
	}
	put("r", Recipe{Pipe: []string{"#sanitize"}})
	if got := at(); len(got) != 2 {
		t.Fatalf("unchanged put marked more: %v", got)
	}
	// r's pipe skips #default: its feeds run as they did, unmarked.
	last := newArticle()
	put("default", Recipe{Pipe: []string{"#minify"}})
	if got := at(); !maps.Equal(got, map[string]int64{"cfg-0": 0, "cfg-1": 0, "cfg-2": last, "cfg-3": last, "cfg-4": last}) {
		t.Fatalf("put default marked %v, want cfg-2/3/4 at %d and cfg-0/1 unmoved", got, last)
	}

	// Deleting r marks its feeds again, at the new last id: they fall back to
	// default, whose pipe differs from r's.
	last = newArticle()
	run(func(ctx context.Context, db *DB) error { return db.DeleteRecipe(ctx, "r") })
	if m := at(); m["cfg-0"] != last || m["cfg-1"] != last || m["cfg-2"] != last-1 {
		t.Errorf("after delete r: %v, want cfg-0/1 at %d and cfg-2 at %d", m, last, last-1)
	}
}

// A change of default marks a feed on a recipe that expands #default and a
// feed whose own pipe expands it, and leaves a feed with no recipe whose own
// pipe skips #default, and one on a recipe that replaces default's pipe, as
// they were. An ingest change of default marks the feeds that inherit it.
func TestDefaultRecipeChangeMarksByEffect(t *testing.T) {
	db, _ := setupTestDB(t)
	run := func(fn func(ctx context.Context, db *DB) error) {
		t.Helper()
		if err := withDB(true, fn); err != nil {
			t.Fatal(err)
		}
	}
	put := func(name string, r Recipe) {
		run(func(ctx context.Context, db *DB) error { return db.PutRecipe(ctx, name, r) })
	}
	put("expands", Recipe{Pipe: []string{"#readability", "#default"}})
	put("replaces", Recipe{Pipe: []string{"#readability", "#sanitize"}})
	put("cmd", Recipe{Ingest: "my-ingest"})
	feeds := map[string]*Feed{
		"on expands":        {Title: "E", URL: "http://x/e", Recipe: "expands"},
		"on replaces":       {Title: "R", URL: "http://x/r", Recipe: "replaces"},
		"own pipe skips":    {Title: "S", URL: "http://x/s", Pipe: []string{"#sanitize"}},
		"own pipe expands":  {Title: "O", URL: "http://x/o", Pipe: []string{"#unlazy", "#default"}},
		"own ingest, skips": {Title: "I", URL: "http://x/i", Ingest: "own-ingest", Pipe: []string{"#sanitize"}},
		"recipe's ingest":   {Title: "C", URL: "http://x/c", Recipe: "cmd", Pipe: []string{"#sanitize"}},
		"inherits all":      {Title: "D", URL: "http://x/d"},
	}
	for _, name := range slices.Sorted(maps.Keys(feeds)) {
		seedFeed(t, db, feeds[name])
	}
	marked := func() []string {
		t.Helper()
		var out []string
		m := cfgMarks(t)
		for name, f := range feeds {
			if _, ok := m[cfgCheckpointName(f.id)]; ok {
				out = append(out, name)
			}
		}
		slices.Sort(out)
		return out
	}
	if got := marked(); len(got) != 0 {
		t.Fatalf("seeding marked %v", got)
	}
	put("default", Recipe{Pipe: []string{"#sanitize", "#minify", "#untrack"}})
	if got, want := marked(), []string{"inherits all", "on expands", "own pipe expands"}; !slices.Equal(got, want) {
		t.Fatalf("pipe change of default marked %v, want %v", got, want)
	}
	put("default", Recipe{Ingest: "new-ingest", Pipe: []string{"#sanitize", "#minify", "#untrack"}})
	// Ingest: every feed with no ingest of its own whose recipe names none.
	if got, want := marked(), []string{"inherits all", "on expands", "on replaces", "own pipe expands", "own pipe skips"}; !slices.Equal(got, want) {
		t.Fatalf("after the ingest change of default: %v, want %v", got, want)
	}
}

// An empty store has no article: the checkpoint lands at id -1.
func TestSaveFeedMarksConfigChangeOnEmptyStore(t *testing.T) {
	db, _ := setupTestDB(t)
	seedFeed(t, db, &Feed{Title: "A", URL: "http://x/a"})
	if err := withDB(true, func(ctx context.Context, db *DB) error {
		base, err := db.FeedByID(ctx, 0)
		if err != nil {
			return err
		}
		cur := base.clone()
		cur.Pipe = []string{"#sanitize"}
		return db.SaveFeed(ctx, base, cur)
	}); err != nil {
		t.Fatal(err)
	}
	c, ok := cfgMarks(t)["cfg-0"]
	if !ok || c.ID != -1 {
		t.Fatalf("checkpoint = %+v (found %v), want cfg-0 at -1", c, ok)
	}
}
