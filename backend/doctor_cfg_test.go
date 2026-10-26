package main

import (
	"context"
	"slices"
	"testing"
	"time"

	"drr/engine"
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

// D173: a pipe, recipe, ingest or dedup-title change records the
// checkpoint cfg-<id> at the store's last article id, in the same write.
func TestSaveFeedMarksConfigChange(t *testing.T) {
	db, _ := setupTestDB(t)
	f := &Feed{Title: "A", URL: "http://x/a"}
	seedFeed(t, db, f)
	putArticles(t, &Item{Feed: f, Title: "a0", Content: "x", Link: "https://example.com/a0"})
	edit := func(fn func(*Feed)) {
		t.Helper()
		if err := withDB(true, func(ctx context.Context, db *DB) error {
			base, err := db.FeedByID(ctx, 0)
			if err != nil {
				return err
			}
			cur := base.clone()
			fn(cur)
			return db.SaveFeed(ctx, base, cur)
		}); err != nil {
			t.Fatal(err)
		}
	}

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

// A recipe write marks the feeds that use it: named, or on default through an
// empty Recipe. An unchanged put marks nothing; a delete marks its feeds.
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
	putArticles(t, &Item{Feed: f0, Title: "a", Content: "x", Link: "https://example.com/a"})
	marked := func() []string {
		var out []string
		for name := range cfgMarks(t) {
			out = append(out, name)
		}
		slices.Sort(out)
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
	if got := marked(); !slices.Equal(got, []string{"cfg-0", "cfg-1"}) {
		t.Fatalf("put r marked %v, want cfg-0 cfg-1", got)
	}
	put("r", Recipe{Pipe: []string{"#sanitize"}})
	if got := marked(); len(got) != 2 {
		t.Fatalf("unchanged put marked more: %v", got)
	}
	put("default", Recipe{Pipe: []string{"#minify"}})
	if got := marked(); !slices.Equal(got, []string{"cfg-0", "cfg-1", "cfg-2", "cfg-3", "cfg-4"}) {
		t.Fatalf("put default marked %v, want all five", got)
	}

	// Deleting r marks its feeds again, at the new last id.
	putArticles(t, &Item{Feed: f0, Title: "b", Content: "x", Link: "https://example.com/b"})
	run(func(ctx context.Context, db *DB) error { return db.DeleteRecipe(ctx, "r") })
	m := cfgMarks(t)
	if m["cfg-0"].ID != 1 || m["cfg-1"].ID != 1 || m["cfg-2"].ID != 0 {
		t.Errorf("after delete r: cfg-0/1/2 at %d/%d/%d, want 1/1/0", m["cfg-0"].ID, m["cfg-1"].ID, m["cfg-2"].ID)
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
