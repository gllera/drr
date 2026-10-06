package main

import (
	"errors"
	"io/fs"
	"slices"
	"strings"
	"testing"
)

// The facade-level store tests, engine-neutral (step-2 design §5.7): they run
// unchanged on srr's pack engine and, from 2c.2, on SQLite. They touch the
// store only through the seeding handle and the seams in seam_*_test.go.

func TestJSONEncodeNoHTMLEscape(t *testing.T) {
	data, err := jsonEncode(map[string]string{"html": "<b>test</b>"})
	if err != nil {
		t.Fatalf("jsonEncode: %v", err)
	}

	s := string(data)
	if strings.Contains(s, `\u003c`) || strings.Contains(s, `\u003e`) {
		t.Errorf("HTML was escaped: %s", s)
	}
}

func TestRecipeForFallback(t *testing.T) {
	recipes := map[string]Recipe{
		"default": {Pipe: []string{"#sanitize", "#minify"}},
		"read":    {Pipe: []string{"#readability", "#default"}},
		"tg":      {Ingest: "srr-telegram"}, // pipe omitted ⇒ falls back to default's
	}
	if got := recipeFor(recipes, "read"); !slices.Equal(got.Pipe, []string{"#readability", "#default"}) {
		t.Errorf("recipeFor(read).Pipe = %v", got.Pipe)
	}
	if got := recipeFor(recipes, "tg"); got.Ingest != "srr-telegram" || got.Pipe != nil {
		t.Errorf("recipeFor(tg) = %+v, want {srr-telegram, nil}", got)
	}
	// empty name ⇒ default
	if got := recipeFor(recipes, ""); !slices.Equal(got.Pipe, []string{"#sanitize", "#minify"}) {
		t.Errorf("recipeFor(\"\") = %v, want default", got.Pipe)
	}
	// unknown name ⇒ default (lenient: a dangling ref never crashes a fetch)
	if got := recipeFor(recipes, "nope"); !slices.Equal(got.Pipe, []string{"#sanitize", "#minify"}) {
		t.Errorf("recipeFor(nope) = %v, want default", got.Pipe)
	}
}

// A fresh store's first feeds are ids 0 and 1 (both engines allocate from 0),
// removal drops the feed, and a later add gets an id no live feed holds.
// Whether a freed id comes back is engine policy (srr reuses the lowest free
// id; drr never reuses, D5/D42), so it is not asserted here.
func TestAddRemoveFeed(t *testing.T) {
	db, _, _ := setupTestDB(t)

	s1 := &Feed{Title: "Feed 1", URL: "http://example.com/1"}
	s2 := &Feed{Title: "Feed 2", URL: "http://example.com/2"}
	if err := db.AddFeed(s1); err != nil {
		t.Fatalf("AddFeed(s1): %v", err)
	}
	if err := db.AddFeed(s2); err != nil {
		t.Fatalf("AddFeed(s2): %v", err)
	}
	if s1.id != 0 || s2.id != 1 {
		t.Errorf("IDs = (%d, %d), want (0, 1)", s1.id, s2.id)
	}
	if len(db.Feeds()) != 2 {
		t.Fatalf("len(Feeds) = %d, want 2", len(db.Feeds()))
	}

	if err := db.RemoveFeed(ctx, 0); err != nil {
		t.Fatalf("RemoveFeed: %v", err)
	}
	if len(db.Feeds()) != 1 {
		t.Fatalf("len(Feeds) after remove = %d, want 1", len(db.Feeds()))
	}
	if db.Feeds()[1].id != 1 {
		t.Errorf("remaining feed ID = %d, want 1", db.Feeds()[1].id)
	}

	s3 := &Feed{Title: "Feed 3", URL: "http://example.com/3"}
	if err := db.AddFeed(s3); err != nil {
		t.Fatalf("AddFeed(s3): %v", err)
	}
	if s3.id == 1 {
		t.Fatalf("s3 took the live feed's id 1")
	}
	if got, err := db.FeedByID(s3.id); err != nil || got != s3 {
		t.Fatalf("FeedByID(%d) = %v, %v; want s3", s3.id, got, err)
	}
}

// An unknown id is fs.ErrNotExist (serve's writeErr maps it to 404); a
// negative id is an error too. drr has no id ceiling (D5), so none is asserted.
func TestFeedByIDUnknownAndNegative(t *testing.T) {
	db, _, _ := setupTestDB(t)
	if _, err := db.FeedByID(999); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("FeedByID(999) = %v, want fs.ErrNotExist", err)
	}
	if _, err := db.FeedByID(-1); err == nil {
		t.Error("FeedByID(-1) = nil error, want an error")
	}
}

// Removing an id the store does not hold changes nothing; srr's engine answers
// nil, drr's fs.ErrNotExist — both callers (feed rm, DELETE /api/feeds) check
// FeedByID first, so either is acceptable here.
func TestRemoveNonExistentFeed(t *testing.T) {
	db, _, _ := setupTestDB(t)
	if err := db.AddFeed(&Feed{Title: "Feed", URL: "http://example.com"}); err != nil {
		t.Fatalf("AddFeed: %v", err)
	}
	if err := db.RemoveFeed(ctx, 999); err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("RemoveFeed(999) = %v, want nil or fs.ErrNotExist", err)
	}
	if len(db.Feeds()) != 1 {
		t.Errorf("len(Feeds) = %d, want 1", len(db.Feeds()))
	}
}

// What one session commits — a feed and a batch with its fetched_at — is what
// a fresh handle reads back.
func TestCommitAndReopen(t *testing.T) {
	db, _, _ := setupTestDB(t)
	f := &Feed{Title: "Persist Feed", URL: "http://example.com/feed"}
	seedFeed(t, db, f)
	putArticlesAt(t, 1234567890, &Item{Feed: f, Title: "one", Content: "c"})

	db2 := reopenDB(t)
	if len(db2.Feeds()) != 1 {
		t.Fatalf("Feeds after reopen: %d, want 1", len(db2.Feeds()))
	}
	if db2.Feeds()[0].Title != "Persist Feed" {
		t.Errorf("Title = %q, want %q", db2.Feeds()[0].Title, "Persist Feed")
	}
	arts := storedArticles(t)
	if len(arts) != 1 || arts[0].FetchedAt != 1234567890 || arts[0].Title != "one" {
		t.Errorf("stored articles = %+v, want one article fetched at 1234567890", arts)
	}
	if n := articleTotal(t); n != 1 {
		t.Errorf("articleTotal = %d, want 1", n)
	}
}

func TestDBOpenEmptyDir(t *testing.T) {
	testGlobals(t, Globals{Store: t.TempDir()})
	if n := len(openDB(t).Feeds()); n != 0 {
		t.Errorf("Feeds = %d, want 0", n)
	}
}

func TestNewDBSeedsDefaultRecipe(t *testing.T) {
	db, _, _ := setupTestDB(t) // fresh, empty store
	r, ok := db.core.Recipes[defaultRecipeName]
	if !ok {
		t.Fatalf("fresh DB has no %q recipe", defaultRecipeName)
	}
	if !slices.Equal(r.Pipe, defaultRootPipe()) {
		t.Errorf("default recipe pipe = %v, want %v", r.Pipe, defaultRootPipe())
	}
	if r.Ingest != "" {
		t.Errorf("default recipe ingest = %q, want empty", r.Ingest)
	}
}
