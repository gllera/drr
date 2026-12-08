package main

import (
	"context"
	"strings"
	"testing"
)

// The feed doctor's checks and checkup are parked (D178).

// The #checkup ingest and the checkup: URL are refused on every write path,
// before anything is stored.
func TestCheckupParked(t *testing.T) {
	setupEmptyDB(t)
	wantErr(t, (&AddCmd{Title: "C", URL: "https://example.com/f", Ingest: "#checkup"}).Run(), `unknown built-in ingest "#checkup"`)
	wantErr(t, (&AddCmd{Title: "C", URL: "checkup:?day=mon"}).Run(), `invalid url "checkup:?day=mon"`)
	err := withDB(true, func(ctx context.Context, db *DB) error {
		return setRecipe(ctx, db, "c", "#checkup", nil, nil)
	})
	wantErr(t, err, "unknown built-in ingest")

	cs := mcpSessionOn(t, newMCPServer())
	if e := callConfig(t, cs, "drr_add_feed", map[string]any{"title": "C", "url": "https://example.com/f", "ingest": "#checkup"}, nil); e == "" {
		t.Error("drr_add_feed accepted #checkup")
	}

	db := reopenDB(t)
	if n := len(db.Feeds()); n != 0 {
		t.Errorf("feeds stored = %d, want 0", n)
	}
	if _, ok := db.Recipes()["c"]; ok {
		t.Error("recipe c stored")
	}
}

// A session that still sends drr_feed_health {"content": true} gets a
// definite refusal and nothing is written.
func TestFeedHealthContentParked(t *testing.T) {
	seedHealthFeeds(t, 1_000_000)
	cs := mcpSessionWith(t, addHealthTools)
	gens := func() [2]int64 {
		t.Helper()
		var g [2]int64
		err := withDB(false, func(ctx context.Context, db *DB) error {
			st, err := db.Tx().Settings(ctx)
			g = [2]int64{st.Gen, st.RGen}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		return g
	}
	before := gens()
	// The tool's input schema no longer has content, and the SDK refuses a
	// property it does not know, with an error that names it.
	e := callConfig(t, cs, "drr_feed_health", map[string]any{"content": true}, nil)
	if !strings.Contains(e, `unexpected additional properties ["content"]`) {
		t.Errorf("content:true error = %q, want the unknown property refused by name", e)
	}
	if e := callConfig(t, cs, "drr_feed_health", map[string]any{}, nil); e != "" {
		t.Errorf("plain call after the refusal: %s", e)
	}
	if after := gens(); after != before {
		t.Errorf("gen/rgen moved %v -> %v", before, after)
	}
}

// No write path records a cfg-<id> config-change checkpoint.
func TestNoConfigCheckpoint(t *testing.T) {
	db, _ := setupTestDB(t)
	stubPassthroughResolve(t)
	f := &Feed{Title: "A", URL: "https://example.com/f", Pipe: []string{"#default"}}
	seedFeed(t, db, f)
	putArticles(t, &Item{Feed: f, Title: "a0", Content: "x", Link: "https://example.com/a0"})
	cs := mcpSessionOn(t, newMCPServer())
	call := func(tool string, args map[string]any) {
		t.Helper()
		if e := callConfig(t, cs, tool, args, nil); e != "" {
			t.Fatalf("%s %v: %s", tool, args, e)
		}
	}
	call("drr_update_feed", map[string]any{"id": f.id, "pipe": []string{"#sanitize"}})
	call("drr_set_recipe", map[string]any{"name": "r", "pipe": []string{"#sanitize"}})
	call("drr_update_feed", map[string]any{"id": f.id, "recipe": "r"})
	editFeed(t, f.id, func(f *Feed) { f.Pipe = []string{"#ai name=t", "#default"} })
	setSpec := func(spec string) {
		t.Helper()
		if err := withDB(true, func(ctx context.Context, db *DB) error {
			return setTransform(ctx, db, "t", []byte(spec))
		}); err != nil {
			t.Fatal(err)
		}
	}
	setSpec(testTransformSpec)
	setSpec(strings.Replace(testTransformSpec, "Find the offers", "Find every offer", 1))
	editFeed(t, f.id, func(f *Feed) { setFeedURL(f, "https://example.com/g") })
	err := withDB(false, func(ctx context.Context, db *DB) error {
		cps, err := db.Tx().Checkpoints(ctx)
		for _, c := range cps {
			if strings.HasPrefix(c.Name, "cfg-") {
				t.Errorf("checkpoint %q written", c.Name)
			}
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}
