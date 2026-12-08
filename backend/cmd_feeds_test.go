package main

import (
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func setupFeedsTestDB(t *testing.T) {
	t.Helper()
	setupEmptyDB(t)
	// The seeded fetch state (ETag, Watermark) persists with the feed, so it
	// reads back on every reopen.
	seedFeed(t, openDB(t), &Feed{
		Title:     "Test",
		URL:       "https://a.example.com/feed",
		ETag:      "etag-a",
		Watermark: 0x111,
	})
}

func wantErr(t *testing.T, err error, substr string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), substr) {
		t.Fatalf("error = %v, want substring %q", err, substr)
	}
}

// stubResolve installs a subscribe-time discovery stub for one test and
// restores the previous one afterwards. Restoring matters: resolveFeedURL is a
// PRODUCTION var, so a test that leaves its own stub behind hands it to
// whatever runs next — which passes under `go test ./...` (the next setup
// helper re-stubs it) and behaves differently under `-run` in isolation, the
// worst shape a test failure can have.
func stubResolve(t *testing.T, fn func(context.Context, string) (string, error)) {
	t.Helper()
	prev := resolveFeedURL
	t.Cleanup(func() { resolveFeedURL = prev })
	resolveFeedURL = fn
}

// stubPassthroughResolve makes subscribe-time discovery an offline no-op (URL
// stored verbatim), so cmd tests that aren't about resolution never hit the
// network. Installed by the setup helpers; resolution tests override it. The
// stub is undone when the test ends, so a test that needs it installs it.
func stubPassthroughResolve(t *testing.T) {
	t.Helper()
	stubResolve(t, func(_ context.Context, rawURL string) (string, error) { return rawURL, nil })
}

// feed add stores the discovered feed URL when subscribe-time discovery
// repoints a homepage URL to its <link rel=alternate> feed.
func TestFeedAddStoresDiscoveredURL(t *testing.T) {
	setupEmptyDB(t)
	stubResolve(t, func(_ context.Context, _ string) (string, error) {
		return "https://blog.example.com/feed.xml", nil
	})
	cmd := &AddCmd{Title: "News", URL: "https://blog.example.com/"}
	if err := cmd.Run(); err != nil {
		t.Fatalf("Run: %v", err)
	}
	ch := reopenDB(t).Feeds()[0]
	if ch.URL != "https://blog.example.com/feed.xml" {
		t.Errorf("URL = %q, want resolved feed URL", ch.URL)
	}
}

// feed add hard-fails and stores nothing when no feed can be resolved.
func TestFeedAddHardFailsWhenUnresolvable(t *testing.T) {
	setupEmptyDB(t)
	stubResolve(t, func(_ context.Context, _ string) (string, error) {
		return "", fmt.Errorf("no feed found")
	})
	wantErr(t, (&AddCmd{Title: "News", URL: "https://blog.example.com/"}).Run(), "no feed found")
	if n := len(reopenDB(t).Feeds()); n != 0 {
		t.Errorf("Feeds len = %d, want 0 (add rejected)", n)
	}
}

// feed add skips resolution when its recipe's ingest is external — that source
// is not an HTTP-fetchable feed, so probing it would wrongly reject the add.
func TestFeedAddSkipsResolveForExternalIngest(t *testing.T) {
	setupEmptyDB(t)
	if err := recipeSet(t, "ext", "my-fetcher"); err != nil {
		t.Fatalf("recipe set: %v", err)
	}
	called := false
	stubResolve(t, func(_ context.Context, rawURL string) (string, error) {
		called = true
		return rawURL, nil
	})
	cmd := &AddCmd{Title: "X", URL: "https://x.example/", Recipe: "ext"}
	if err := cmd.Run(); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if called {
		t.Error("resolveFeedURL must not run for an external ingest strategy")
	}
}

// feed add eagerly rejects a reference to a recipe that does not exist —
// BEFORE the subscribe-time network probe (so the operator gets the clear
// "recipe does not exist" rather than a resolve error). The resolver is rigged
// to fail the test if it is ever called.
func TestFeedAddRejectsUnknownRecipe(t *testing.T) {
	setupEmptyDB(t)
	stubResolve(t, func(_ context.Context, _ string) (string, error) {
		t.Error("resolveFeedURL must not run when the recipe ref is invalid")
		return "", fmt.Errorf("network probe should not have happened")
	})
	cmd := &AddCmd{Title: "X", URL: "https://x.example.com/feed", Recipe: "nope"}
	wantErr(t, cmd.Run(), `recipe "nope" does not exist`)
	if n := len(reopenDB(t).Feeds()); n != 0 {
		t.Errorf("Feeds len = %d, want 0 (add rejected)", n)
	}
}

// feed upd -u resolves the new URL and stores the discovered feed URL.
func TestFeedUpdResolvesNewURL(t *testing.T) {
	setupFeedsTestDB(t)
	stubResolve(t, func(_ context.Context, _ string) (string, error) {
		return "https://a.example.com/discovered.xml", nil
	})
	if err := (&UpdCmd{ID: 0, URL: new("https://a.example.com/homepage")}).Run(); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if got := reopenDB(t).Feeds()[0].URL; got != "https://a.example.com/discovered.xml" {
		t.Errorf("URL = %q, want resolved feed URL", got)
	}
}

// D92 (I, decision C) at an operator's entry point: `feed upd -u`
// (saveFeedTwoPhase → upsertView → SaveFeed, the funnel the admin API and the
// MCP tools share) resets the feed's fetch state and keeps its seen rows,
// window and pool.
func TestFeedUpdURLChangeKeepsSeen(t *testing.T) {
	setupFeedsTestDB(t)
	stubResolve(t, func(_ context.Context, u string) (string, error) { return u, nil })
	if err := withDB(true, func(ctx context.Context, db *DB) error {
		if err := db.Tx().StampSeen(ctx, 0, []uint32{1}, 100); err != nil {
			return err
		}
		return db.Tx().SetSeenWindow(ctx, 0, []uint32{2}, 100)
	}); err != nil {
		t.Fatal(err)
	}
	if err := (&UpdCmd{ID: 0, URL: new("https://b.example.com/feed")}).Run(); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if got, want := seenRows(t, 0)[0], map[uint32]int64{1: 100, 2: 100}; !maps.Equal(got, want) {
		t.Errorf("seen rows (hash → day) after feed upd -u = %v, want %v kept", got, want)
	}
	window := map[uint32]bool{}
	if err := withDB(false, func(ctx context.Context, db *DB) error {
		return db.Tx().LoadSeen(ctx, []int{0}, func(_ int, h uint32, _ int64, w bool) { window[h] = w })
	}); err != nil {
		t.Fatal(err)
	}
	if want := map[uint32]bool{1: false, 2: true}; !maps.Equal(window, want) {
		t.Errorf("window bits after feed upd -u = %v, want %v", window, want)
	}
	if ch := reopenDB(t).Feeds()[0]; ch.ETag != "" || ch.Watermark != 0 {
		t.Errorf("fetch state after feed upd -u: etag %q, watermark %#x; want it reset", ch.ETag, ch.Watermark)
	}
}

// feed upd -u hard-fails and leaves the feed untouched when the new URL is
// unresolvable.
func TestFeedUpdHardFailsWhenUnresolvable(t *testing.T) {
	setupFeedsTestDB(t)
	stubResolve(t, func(_ context.Context, _ string) (string, error) {
		return "", fmt.Errorf("no feed found")
	})
	wantErr(t, (&UpdCmd{ID: 0, URL: new("https://a.example.com/homepage")}).Run(), "no feed found")
	if got := reopenDB(t).Feeds()[0].URL; got != "https://a.example.com/feed" {
		t.Errorf("URL = %q, want unchanged after failed resolve", got)
	}
}

// feed upd -u does not resolve when the URL is unchanged (no repoint, no probe).
func TestFeedUpdSkipsResolveWhenURLUnchanged(t *testing.T) {
	setupFeedsTestDB(t)
	called := false
	stubResolve(t, func(_ context.Context, u string) (string, error) {
		called = true
		return u, nil
	})
	if err := (&UpdCmd{ID: 0, URL: new("https://a.example.com/feed")}).Run(); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if called {
		t.Error("resolveFeedURL must not run when the URL is unchanged")
	}
}

func setupEmptyDB(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	testGlobals(t, Globals{Store: dir})
	stubPassthroughResolve(t)
}

func TestFeedAddCreates(t *testing.T) {
	setupEmptyDB(t)
	cmd := &AddCmd{
		Title: "News",
		URL:   "https://feed.example.com/rss",
		Tag:   "tech",
	}
	if err := cmd.Run(); err != nil {
		t.Fatalf("Run: %v", err)
	}

	db := reopenDB(t)
	if len(db.Feeds()) != 1 {
		t.Fatalf("Feeds len = %d, want 1", len(db.Feeds()))
	}
	ch := db.Feeds()[0]
	if ch == nil {
		t.Fatal("expected feed at id 0")
	}
	if ch.Title != "News" {
		t.Errorf("Title = %q, want %q", ch.Title, "News")
	}
	if ch.URL != "https://feed.example.com/rss" {
		t.Errorf("URL = %q, want one URL", ch.URL)
	}
	if ch.Tag != "tech" {
		t.Errorf("Tag = %q, want %q", ch.Tag, "tech")
	}
}

func TestFeedAddRequiresTitle(t *testing.T) {
	setupEmptyDB(t)
	cmd := &AddCmd{URL: "https://feed.example.com/rss"}
	wantErr(t, cmd.Run(), "title is required")
}

func TestFeedAddRequiresURL(t *testing.T) {
	setupEmptyDB(t)
	cmd := &AddCmd{Title: "News"}
	wantErr(t, cmd.Run(), "--url is required")
}

func TestFeedAddRejectsInvalidURL(t *testing.T) {
	setupEmptyDB(t)
	cmd := &AddCmd{Title: "News", URL: "not-a-url"}
	wantErr(t, cmd.Run(), "invalid url")
}

func TestRmCmdRemovesFeeds(t *testing.T) {
	setupFeedsTestDB(t)
	// Add a second feed so we can verify only the requested one is removed.
	if err := (&AddCmd{Title: "Other", URL: "https://z.example.com/feed"}).Run(); err != nil {
		t.Fatalf("AddCmd: %v", err)
	}
	feeds := reopenDB(t).Feeds()
	if len(feeds) != 2 {
		t.Fatalf("setup: Feeds len = %d, want 2", len(feeds))
	}

	if err := (&RmCmd{ID: []int{0}}).Run(); err != nil {
		t.Fatalf("RmCmd: %v", err)
	}
	feeds = reopenDB(t).Feeds()
	if len(feeds) != 1 {
		t.Fatalf("after rm Feeds len = %d, want 1", len(feeds))
	}
	if _, ok := feeds[0]; ok {
		t.Error("feed 0 should have been removed")
	}
}

func TestLsCmdEmitsRecipe(t *testing.T) {
	setupEmptyDB(t)
	if err := recipeSet(t, "read", "", "#sanitize"); err != nil {
		t.Fatalf("recipe set: %v", err)
	}
	mustRun := func(c interface{ Run() error }) {
		t.Helper()
		if err := c.Run(); err != nil {
			t.Fatalf("Run: %v", err)
		}
	}
	mustRun(&AddCmd{Title: "A", URL: "https://a.example.com/feed", Recipe: "read"})

	out := captureCmdStdout(t)

	if err := (&LsCmd{Format: "json"}).Run(); err != nil {
		t.Fatalf("LsCmd: %v", err)
	}
	if !strings.Contains(out.String(), `"recipe":"read"`) {
		t.Errorf("ls output missing recipe field: %s", out.String())
	}
}

func TestLsCmdFiltersByTag(t *testing.T) {
	setupEmptyDB(t)
	mustRun := func(c interface{ Run() error }) {
		t.Helper()
		if err := c.Run(); err != nil {
			t.Fatalf("Run: %v", err)
		}
	}
	mustRun(&AddCmd{Title: "A", URL: "https://a.example.com/feed", Tag: "tech"})
	mustRun(&AddCmd{Title: "B", URL: "https://b.example.com/feed", Tag: "news"})

	out := captureCmdStdout(t)

	if err := (&LsCmd{Tag: new("tech"), Format: "json"}).Run(); err != nil {
		t.Fatalf("LsCmd: %v", err)
	}
	body := out.String()
	if !strings.Contains(body, `"title":"A"`) {
		t.Errorf("expected feed A in filtered output: %s", body)
	}
	if strings.Contains(body, `"title":"B"`) {
		t.Errorf("did not expect feed B in tech-filtered output: %s", body)
	}
}

func TestValidFeedURL(t *testing.T) {
	cases := []struct {
		raw  string
		want bool
	}{
		{"https://example.com/feed", true},
		{"http://example.com", true},
		{"ftp://example.com/feed", true}, // any scheme + host is structurally valid
		{"not-a-url", false},
		{"", false},
		{"http://", false},   // missing host
		{"/relative", false}, // missing scheme + host
	}
	for _, c := range cases {
		if got := validFeedURL(c.raw); got != c.want {
			t.Errorf("validFeedURL(%q) = %v, want %v", c.raw, got, c.want)
		}
	}
}

func TestFeedUpdReplacesURLResetsState(t *testing.T) {
	setupFeedsTestDB(t)
	cmd := &UpdCmd{ID: 0, URL: new("https://c.example.com/feed")}
	if err := cmd.Run(); err != nil {
		t.Fatalf("Run: %v", err)
	}
	ch := reopenDB(t).Feeds()[0]
	if ch.URL != "https://c.example.com/feed" {
		t.Errorf("URL = %q, want the new url", ch.URL)
	}
	if ch.ETag != "" || ch.Watermark != 0 {
		t.Errorf("fetch state not reset on URL change: etag=%q wm=%#x", ch.ETag, ch.Watermark)
	}
}

func TestFeedUpdSameURLPreservesState(t *testing.T) {
	setupFeedsTestDB(t)
	// Re-setting the same URL must not clear the per-feed fetch state.
	cmd := &UpdCmd{ID: 0, URL: new("https://a.example.com/feed")}
	if err := cmd.Run(); err != nil {
		t.Fatalf("Run: %v", err)
	}
	ch := reopenDB(t).Feeds()[0]
	if ch.ETag != "etag-a" || ch.Watermark != 0x111 {
		t.Errorf("state lost on unchanged URL: etag=%q wm=%#x", ch.ETag, ch.Watermark)
	}
}

func TestFeedUpdRejectsInvalidURL(t *testing.T) {
	setupFeedsTestDB(t)
	cmd := &UpdCmd{ID: 0, URL: new("not-a-url")}
	wantErr(t, cmd.Run(), "invalid url")
}

func TestFeedUpdRequiresFieldFlag(t *testing.T) {
	setupFeedsTestDB(t)
	cmd := &UpdCmd{ID: 0}
	wantErr(t, cmd.Run(), "nothing to update")
}

func TestFeedUpdFeedNotFound(t *testing.T) {
	setupFeedsTestDB(t)
	cmd := &UpdCmd{ID: 99, Title: new("X")}
	wantErr(t, cmd.Run(), "not found")
}

func TestFeedUpdChangesTitle(t *testing.T) {
	setupFeedsTestDB(t)
	cmd := &UpdCmd{ID: 0, Title: new("New Title")}
	if err := cmd.Run(); err != nil {
		t.Fatalf("Run: %v", err)
	}
	ch := reopenDB(t).Feeds()[0]
	if ch.Title != "New Title" {
		t.Errorf("Title = %q, want %q", ch.Title, "New Title")
	}
	if ch.URL != "https://a.example.com/feed" {
		t.Errorf("URL = %q, want unchanged", ch.URL)
	}
}

func TestFeedUpdEmptyTitleRejected(t *testing.T) {
	setupFeedsTestDB(t)
	wantErr(t, (&UpdCmd{ID: 0, Title: new("")}).Run(), "title cannot be empty")
	if got := reopenDB(t).Feeds()[0].Title; got != "Test" {
		t.Errorf("Title = %q, want %q (should not have committed)", got, "Test")
	}
}

// A store can legitimately hold a feed with an EMPTY title: `store import`
// titles a feed from its outline's title= else text=, and an outline carrying
// neither imports as "". `feed upd` rejects only an EXPLICIT -t "", so every
// other edit of such a feed — before and after a -u probe — must still land,
// with the title left as stored.
func TestFeedUpdTitlelessImportedFeed(t *testing.T) {
	setupEmptyDB(t)
	opml := `<?xml version="1.0"?><opml version="2.0"><body>
<outline type="rss" xmlUrl="https://a.example.com/feed"/>
</body></opml>`
	captureCmdStdout(t)
	if err := (&ImportCmd{Path: writeTempFile(t, opml), All: true}).Run(); err != nil {
		t.Fatalf("import: %v", err)
	}
	if got := reopenDB(t).Feeds()[0].Title; got != "" {
		t.Fatalf("setup: imported Title = %q, want \"\"", got)
	}

	if err := (&UpdCmd{ID: 0, Tag: new("news")}).Run(); err != nil {
		t.Fatalf("upd -g: %v", err)
	}
	if err := (&UpdCmd{ID: 0, URL: new("https://b.example.com/feed")}).Run(); err != nil {
		t.Fatalf("upd -u: %v", err)
	}
	ch := reopenDB(t).Feeds()[0]
	if ch.Tag != "news" || ch.URL != "https://b.example.com/feed" || ch.Title != "" {
		t.Errorf("feed = {title %q, url %q, tag %q}, want the edits applied and the title left empty", ch.Title, ch.URL, ch.Tag)
	}

	wantErr(t, (&UpdCmd{ID: 0, Title: new(""), Tag: new("other")}).Run(), "title cannot be empty")
	if got := reopenDB(t).Feeds()[0].Tag; got != "news" {
		t.Errorf("Tag = %q, want %q (an explicit -t \"\" should not have committed)", got, "news")
	}
}

func TestFeedUpdClearsTag(t *testing.T) {
	setupFeedsTestDB(t)
	if err := (&UpdCmd{ID: 0, Tag: new("tech")}).Run(); err != nil {
		t.Fatalf("set tag: %v", err)
	}
	if reopenDB(t).Feeds()[0].Tag != "tech" {
		t.Fatal("setup: tag not set")
	}
	if err := (&UpdCmd{ID: 0, Tag: new("")}).Run(); err != nil {
		t.Fatalf("clear tag: %v", err)
	}
	if got := reopenDB(t).Feeds()[0].Tag; got != "" {
		t.Errorf("Tag = %q, want \"\"", got)
	}
}

func TestFeedUpdSetsRecipe(t *testing.T) {
	setupFeedsTestDB(t)
	if err := recipeSet(t, "read", "", "#readability", "#default"); err != nil {
		t.Fatalf("recipe set: %v", err)
	}
	cmd := &UpdCmd{ID: 0, Recipe: new("read")}
	if err := cmd.Run(); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if got := reopenDB(t).Feeds()[0].Recipe; got != "read" {
		t.Errorf("Recipe = %q, want %q", got, "read")
	}
}

func TestFeedUpdClearsRecipe(t *testing.T) {
	setupFeedsTestDB(t)
	if err := recipeSet(t, "read", "", "#sanitize"); err != nil {
		t.Fatalf("recipe set: %v", err)
	}
	if err := (&UpdCmd{ID: 0, Recipe: new("read")}).Run(); err != nil {
		t.Fatalf("set recipe: %v", err)
	}
	if err := (&UpdCmd{ID: 0, Recipe: new("")}).Run(); err != nil {
		t.Fatalf("clear recipe: %v", err)
	}
	if got := reopenDB(t).Feeds()[0].Recipe; got != "" {
		t.Errorf("Recipe = %q, want \"\" (⇒ default)", got)
	}
}

func TestFeedUpdRejectsUnknownRecipe(t *testing.T) {
	setupFeedsTestDB(t)
	wantErr(t, (&UpdCmd{ID: 0, Recipe: new("nope")}).Run(), `recipe "nope" does not exist`)
	if got := reopenDB(t).Feeds()[0].Recipe; got != "" {
		t.Errorf("Recipe = %q, want unchanged (commit rejected)", got)
	}
}

func TestFeedUpdSetsIngestAndPipe(t *testing.T) {
	setupFeedsTestDB(t)
	cmd := &UpdCmd{ID: 0, Ingest: new("my-fetcher"), Pipe: []string{"#readability", "#default"}}
	if err := cmd.Run(); err != nil {
		t.Fatalf("Run: %v", err)
	}
	ch := reopenDB(t).Feeds()[0]
	if ch.Ingest != "my-fetcher" {
		t.Errorf("Ingest = %q, want %q", ch.Ingest, "my-fetcher")
	}
	if want := []string{"#readability", "#default"}; !slices.Equal(ch.Pipe, want) {
		t.Errorf("Pipe = %v, want %v", ch.Pipe, want)
	}
}

// A lone -p "" clears the feed-level pipe (filterPipe folds it to nil ⇒
// inherit the recipe's), and -i "" clears the ingest override.
func TestFeedUpdClearsIngestAndPipe(t *testing.T) {
	setupFeedsTestDB(t)
	if err := (&UpdCmd{ID: 0, Ingest: new("my-fetcher"), Pipe: []string{"#minify"}}).Run(); err != nil {
		t.Fatalf("set overrides: %v", err)
	}
	if err := (&UpdCmd{ID: 0, Ingest: new(""), Pipe: []string{""}}).Run(); err != nil {
		t.Fatalf("clear overrides: %v", err)
	}
	ch := reopenDB(t).Feeds()[0]
	if ch.Ingest != "" {
		t.Errorf("Ingest = %q, want \"\" (⇒ recipe's)", ch.Ingest)
	}
	if ch.Pipe != nil {
		t.Errorf("Pipe = %v, want nil (⇒ recipe's)", ch.Pipe)
	}
}

// A feed-level pipe goes through the same token validation as a recipe pipe:
// a typo'd built-in is rejected before commit.
func TestFeedUpdRejectsUnknownPipeBuiltin(t *testing.T) {
	setupFeedsTestDB(t)
	wantErr(t, (&UpdCmd{ID: 0, Pipe: []string{"#sanitise"}}).Run(), `unknown built-in module "#sanitise"`)
	if got := reopenDB(t).Feeds()[0].Pipe; got != nil {
		t.Errorf("Pipe = %v, want unchanged nil (commit rejected)", got)
	}
}

// TestFeedAddValidatesBeforeProbe guards that offline field validation (here an
// out-of-range expire) rejects the input BEFORE the subscribe-time network
// probe runs, so a bad flag never triggers a wasted fetch.
func TestFeedAddValidatesBeforeProbe(t *testing.T) {
	setupEmptyDB(t)
	called := false
	stubResolve(t, func(_ context.Context, u string) (string, error) {
		called = true
		return u, nil
	})
	cmd := &AddCmd{Title: "X", URL: "https://x.example/feed", Expire: -5}
	if err := cmd.Run(); err == nil {
		t.Fatal("feed add -e -5 should be rejected")
	}
	if called {
		t.Error("resolveFeedURL ran despite invalid input; offline validation must precede the probe")
	}
}

// TestFeedUpdRejectsUnknownIngestBuiltin mirrors the pipe check on the ingest
// axis: a typo'd #-builtin override must fail at `feed upd`, not silently run as
// a shell command at fetch time.
func TestFeedUpdRejectsUnknownIngestBuiltin(t *testing.T) {
	setupFeedsTestDB(t)
	wantErr(t, (&UpdCmd{ID: 0, Ingest: new("#feeds")}).Run(), `unknown built-in ingest "#feeds"`)
	if got := reopenDB(t).Feeds()[0].Ingest; got != "" {
		t.Errorf("Ingest = %q, want unchanged (commit rejected)", got)
	}
}

// feed add -i with an external command skips subscribe-time discovery — the
// feed-level override wins over the (default) recipe's #feed, same gating as
// an external-ingest recipe.
func TestFeedAddSkipsResolveForFeedIngestOverride(t *testing.T) {
	setupEmptyDB(t)
	called := false
	stubResolve(t, func(_ context.Context, rawURL string) (string, error) {
		called = true
		return rawURL, nil
	})
	cmd := &AddCmd{Title: "X", URL: "https://x.example/", Ingest: "my-fetcher"}
	if err := cmd.Run(); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if called {
		t.Error("resolveFeedURL must not run when the feed-level ingest is external")
	}
	if got := reopenDB(t).Feeds()[0].Ingest; got != "my-fetcher" {
		t.Errorf("Ingest = %q, want %q", got, "my-fetcher")
	}
}

func TestFeedShowFound(t *testing.T) {
	setupFeedsTestDB(t)
	out := captureCmdStdout(t)

	if err := (&ShowCmd{ID: 0, Format: "json"}).Run(); err != nil {
		t.Fatalf("Run: %v", err)
	}
	body := out.String()
	if !strings.Contains(body, `"id":0`) {
		t.Errorf("missing id: %s", body)
	}
	if !strings.Contains(body, `"title":"Test"`) {
		t.Errorf("missing title: %s", body)
	}
	if !strings.Contains(body, `"url":"https://a.example.com/feed"`) {
		t.Errorf("missing feed url: %s", body)
	}
}

func TestFeedShowMissing(t *testing.T) {
	setupFeedsTestDB(t)
	wantErr(t, (&ShowCmd{ID: 99, Format: "json"}).Run(), "not found")
}

func TestFeedShowYAML(t *testing.T) {
	setupFeedsTestDB(t)
	out := captureCmdStdout(t)

	if err := (&ShowCmd{ID: 0, Format: "yaml"}).Run(); err != nil {
		t.Fatalf("Run: %v", err)
	}
	body := out.String()
	if !strings.Contains(body, "title: Test") {
		t.Errorf("missing yaml title: %s", body)
	}
}

func TestFeedShowEmitsRecipe(t *testing.T) {
	setupEmptyDB(t)
	if err := recipeSet(t, "read", "", "#sanitize"); err != nil {
		t.Fatalf("recipe set: %v", err)
	}
	if err := (&AddCmd{
		Title:  "P",
		URL:    "https://p.example.com/feed",
		Recipe: "read",
	}).Run(); err != nil {
		t.Fatalf("setup: %v", err)
	}
	ch := reopenDB(t).Feeds()[0]

	out := captureCmdStdout(t)

	if err := (&ShowCmd{ID: ch.id, Format: "json"}).Run(); err != nil {
		t.Fatalf("ShowCmd: %v", err)
	}
	if !strings.Contains(out.String(), `"recipe":"read"`) {
		t.Errorf("show output missing recipe field: %s", out.String())
	}
}

// applyFromString runs ApplyCmd against an in-memory JSON payload.
func applyFromString(t *testing.T, json string) error {
	t.Helper()
	cmd := &ApplyCmd{}
	cmd.in = strings.NewReader(json)
	return cmd.Run()
}

func TestFeedApplySingleCreate(t *testing.T) {
	setupEmptyDB(t)
	err := applyFromString(t, `{"title":"NewCh","url":"https://x.example.com/feed","tag":"t"}`)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	db := reopenDB(t)
	if len(db.Feeds()) != 1 {
		t.Fatalf("Feeds len = %d, want 1", len(db.Feeds()))
	}
	ch := db.Feeds()[0]
	if ch.Title != "NewCh" || ch.Tag != "t" {
		t.Errorf("unexpected feed: %+v", ch)
	}
	if ch.URL != "https://x.example.com/feed" {
		t.Errorf("URL = %q, want the applied url", ch.URL)
	}
}

func TestFeedApplySingleUpdate(t *testing.T) {
	setupFeedsTestDB(t)
	err := applyFromString(t, `{"id":0,"title":"Renamed","url":"https://a.example.com/feed"}`)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	ch := reopenDB(t).Feeds()[0]
	if ch.Title != "Renamed" {
		t.Errorf("Title = %q, want Renamed", ch.Title)
	}
}

// apply carries the feed-level ingest/pipe overrides, and its full-replace
// semantics clear them when a later apply omits the fields.
func TestFeedApplyIngestPipeRoundTrip(t *testing.T) {
	setupEmptyDB(t)
	err := applyFromString(t, `{"title":"O","url":"https://o.example.com/feed",`+
		`"ingest":"my-fetcher","pipe":["#readability","#default"]}`)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	ch := reopenDB(t).Feeds()[0]
	if ch.Ingest != "my-fetcher" {
		t.Errorf("Ingest = %q, want %q", ch.Ingest, "my-fetcher")
	}
	if want := []string{"#readability", "#default"}; !slices.Equal(ch.Pipe, want) {
		t.Errorf("Pipe = %v, want %v", ch.Pipe, want)
	}

	// Full replace: re-applying without the fields clears both overrides.
	err = applyFromString(t, `{"id":0,"title":"O","url":"https://o.example.com/feed"}`)
	if err != nil {
		t.Fatalf("re-apply: %v", err)
	}
	ch = reopenDB(t).Feeds()[0]
	if ch.Ingest != "" || ch.Pipe != nil {
		t.Errorf("overrides not cleared by full-replace: ingest=%q pipe=%v", ch.Ingest, ch.Pipe)
	}
}

func TestFeedApplyPreservesStateOnUnchangedURL(t *testing.T) {
	setupFeedsTestDB(t)
	err := applyFromString(t, `{"id":0,"title":"Test","url":"https://a.example.com/feed"}`)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	ch := reopenDB(t).Feeds()[0]
	if ch.ETag != "etag-a" || ch.Watermark != 0x111 {
		t.Errorf("kept feed state lost on unchanged URL: etag=%q wm=%#x", ch.ETag, ch.Watermark)
	}
}

func TestFeedApplyResetsStateOnChangedURL(t *testing.T) {
	setupFeedsTestDB(t)
	err := applyFromString(t, `{"id":0,"title":"Test","url":"https://c.example.com/feed"}`)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	ch := reopenDB(t).Feeds()[0]
	if ch.URL != "https://c.example.com/feed" {
		t.Errorf("URL = %q, want the new url", ch.URL)
	}
	if ch.ETag != "" || ch.Watermark != 0 {
		t.Errorf("state not reset on URL change: etag=%q wm=%#x", ch.ETag, ch.Watermark)
	}
}

func TestFeedApplyArray(t *testing.T) {
	setupEmptyDB(t)
	err := applyFromString(t, `[
		{"title":"A","url":"https://a.example.com/feed"},
		{"title":"B","url":"https://b.example.com/feed"}
	]`)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if got := len(reopenDB(t).Feeds()); got != 2 {
		t.Errorf("Feeds len = %d, want 2", got)
	}
}

func TestFeedApplyAtomicRollback(t *testing.T) {
	setupEmptyDB(t)
	// Second item missing title -> whole input must reject without writes.
	err := applyFromString(t, `[
		{"title":"A","url":"https://a.example.com/feed"},
		{"url":"https://b.example.com/feed"}
	]`)
	if err == nil {
		t.Fatal("expected error")
	}
	if got := len(reopenDB(t).Feeds()); got != 0 {
		t.Errorf("Feeds len = %d, want 0 (rollback)", got)
	}
}

func TestFeedApplyAtomicRollbackOnBadURL(t *testing.T) {
	setupEmptyDB(t)
	// Second item has an invalid URL — rejected during apply, after entry A
	// has been added in-memory. Disk should still rollback.
	err := applyFromString(t, `[
		{"title":"A","url":"https://a.example.com/feed"},
		{"title":"B","url":"not-a-url"}
	]`)
	if err == nil {
		t.Fatal("expected error")
	}
	if got := len(reopenDB(t).Feeds()); got != 0 {
		t.Errorf("Feeds len = %d, want 0 (disk rollback)", got)
	}
}

func TestFeedApplyNullArrayEntry(t *testing.T) {
	setupEmptyDB(t)
	err := applyFromString(t, `[{"title":"A","url":"https://a.example.com/feed"}, null]`)
	wantErr(t, err, "null entry")
	if got := len(reopenDB(t).Feeds()); got != 0 {
		t.Errorf("Feeds len = %d, want 0", got)
	}
}

func TestFeedApplyIdMissingErrors(t *testing.T) {
	setupFeedsTestDB(t)
	err := applyFromString(t, `{"id":99,"title":"x","url":"https://x.example.com/feed"}`)
	wantErr(t, err, "not found")
}

func TestFeedApplyInvalidJSON(t *testing.T) {
	setupEmptyDB(t)
	// A leading '{' routes to the object decoder, so the error names that path.
	wantErr(t, applyFromString(t, `{not json`), "decode object")
}

// feed apply reads its document as the API reads a body (D95): a member named
// twice, or invalid UTF-8, is refused rather than resolved to the last member
// or to U+FFFD, and a member's name matches its field exactly, so "URL" is
// not url.
func TestFeedApplyDecodesStrictly(t *testing.T) {
	setupEmptyDB(t)
	for _, in := range []string{
		`{"title":"T","url":"https://x.example.com/feed","url":"https://y.example.com/feed"}`,
		`[{"title":"T","title":"U","url":"https://x.example.com/feed"}]`,
		"{\"title\":\"T\xff\",\"url\":\"https://x.example.com/feed\"}",
	} {
		wantErr(t, applyFromString(t, in), "decode")
	}
	wantErr(t, applyFromString(t, `{"title":"T","URL":"https://x.example.com/feed"}`), "url required")
	if n := len(reopenDB(t).Feeds()); n != 0 {
		t.Errorf("a refused document created %d feeds", n)
	}
}

// parseApplyInput rejects a body that is neither a JSON object nor an array:
// empty/whitespace-only input and a bare scalar both fail with the same guidance.
func TestParseApplyInputRejectsNonObjectOrArray(t *testing.T) {
	for _, in := range []string{"", "   \n\t ", "42", `"hi"`, "true"} {
		if _, err := parseApplyInput([]byte(in)); err == nil ||
			!strings.Contains(err.Error(), "must be a feed object or array") {
			t.Errorf("parseApplyInput(%q) = %v, want a 'must be a feed object or array' error", in, err)
		}
	}
}

func TestFeedApplyCreateMissingURL(t *testing.T) {
	setupEmptyDB(t)
	err := applyFromString(t, `{"title":"X"}`)
	wantErr(t, err, "url required")
}

func TestFeedApplyIgnoresReadOnlyFields(t *testing.T) {
	setupFeedsTestDB(t)
	// Input includes "etag"; stored ETag must NOT be overwritten (it's a
	// read-only-from-input field — only the feedView's url/title/tag/recipe
	// are applied).
	err := applyFromString(t, `{"id":0,"title":"Test","url":"https://a.example.com/feed","etag":"bogus-from-input"}`)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	ch := reopenDB(t).Feeds()[0]
	if ch.ETag != "etag-a" {
		t.Errorf("apply leaked input etag into stored state: %q", ch.ETag)
	}
}

// writeEditorScript writes a /bin/sh script to a tempfile, chmods it +x, and
// returns its path. The script body receives the JSON tempfile as $1.
// Tests then point $EDITOR (or $VISUAL) at this path. It also points TMPDIR at
// a directory of the test's own: a failed edit keeps its tempfile by design,
// and in the shared TMPDIR every run would leave one more.
func writeEditorScript(t *testing.T, body string) string {
	t.Helper()
	t.Setenv("TMPDIR", t.TempDir())
	dir := t.TempDir()
	path := dir + "/editor.sh"
	content := "#!/bin/sh\n" + body + "\n"
	if err := os.WriteFile(path, []byte(content), 0o755); err != nil {
		t.Fatalf("write editor script: %v", err)
	}
	return path
}

func TestFeedEditApplies(t *testing.T) {
	setupFeedsTestDB(t)
	// Editor: rewrite title to "Renamed", keep url and id intact.
	script := writeEditorScript(t, `cat > "$1" <<'EOF'
{"id":0,"title":"Renamed","url":"https://a.example.com/feed"}
EOF`)
	t.Setenv("EDITOR", script)
	t.Setenv("VISUAL", "")

	if err := (&EditCmd{ID: 0}).Run(); err != nil {
		t.Fatalf("Run: %v", err)
	}
	ch := reopenDB(t).Feeds()[0]
	if ch.Title != "Renamed" {
		t.Errorf("Title = %q, want Renamed", ch.Title)
	}
	if ch.ETag != "etag-a" {
		t.Errorf("feed state lost: %q", ch.ETag)
	}
}

func TestFeedEditNoChangeNoOp(t *testing.T) {
	setupFeedsTestDB(t)
	// Editor: do nothing — leave the file exactly as written.
	script := writeEditorScript(t, `: # no-op`)
	t.Setenv("EDITOR", script)
	t.Setenv("VISUAL", "")

	before := reopenDB(t).Feeds()[0].Title

	if err := (&EditCmd{ID: 0}).Run(); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if got := reopenDB(t).Feeds()[0].Title; got != before {
		t.Errorf("title changed unexpectedly: %q -> %q", before, got)
	}
}

func TestFeedEditIdChangedErrors(t *testing.T) {
	setupFeedsTestDB(t)
	script := writeEditorScript(t, `cat > "$1" <<'EOF'
{"id":7,"title":"Hijack","url":"https://a.example.com/feed"}
EOF`)
	t.Setenv("EDITOR", script)
	t.Setenv("VISUAL", "")

	err := (&EditCmd{ID: 0}).Run()
	wantErr(t, err, "id from 0 to 7")
	if reopenDB(t).Feeds()[0].Title == "Hijack" {
		t.Errorf("hijacked title was applied")
	}
}

func TestFeedEditInvalidJsonErrors(t *testing.T) {
	setupFeedsTestDB(t)
	script := writeEditorScript(t, `printf 'not json' > "$1"`)
	t.Setenv("EDITOR", script)
	t.Setenv("VISUAL", "")

	err := (&EditCmd{ID: 0}).Run()
	if err == nil {
		t.Fatal("expected error")
	}
	if !strings.Contains(err.Error(), "JSON") && !strings.Contains(err.Error(), "json") {
		t.Errorf("error should mention JSON: %v", err)
	}
}

// feed edit reads the edited document as apply does (D95): a member named
// twice is refused, not resolved to the last one, and nothing is applied.
func TestFeedEditRejectsDuplicateNames(t *testing.T) {
	setupFeedsTestDB(t)
	script := writeEditorScript(t, `cat > "$1" <<'EOF'
{"id":0,"title":"Renamed","url":"https://a.example.com/feed","title":"Again"}
EOF`)
	t.Setenv("EDITOR", script)
	t.Setenv("VISUAL", "")

	wantErr(t, (&EditCmd{ID: 0}).Run(), "duplicate object member name")
	if got := reopenDB(t).Feeds()[0].Title; got == "Renamed" || got == "Again" {
		t.Errorf("a refused edit was applied: title %q", got)
	}
}

func TestFeedEditEditorNonZeroExit(t *testing.T) {
	setupFeedsTestDB(t)
	script := writeEditorScript(t, `exit 42`)
	t.Setenv("EDITOR", script)
	t.Setenv("VISUAL", "")

	err := (&EditCmd{ID: 0}).Run()
	wantErr(t, err, "editor exited")
	if reopenDB(t).Feeds()[0].Title != "Test" {
		t.Errorf("Title unexpectedly changed despite editor failure")
	}
}

func TestFeedEditFeedNotFound(t *testing.T) {
	setupFeedsTestDB(t)
	t.Setenv("EDITOR", writeEditorScript(t, `:`))
	t.Setenv("VISUAL", "")
	wantErr(t, (&EditCmd{ID: 99}).Run(), "not found")
}

// TestValidateTag verifies that validateTag only accepts tags that survive
// normalizeGroupName unchanged on every /-segment — ensuring export→import -a
// is identity (B2).
func TestValidateTag(t *testing.T) {
	// Tags that should be REJECTED (import would mutate or error on them).
	bad := []string{
		"Tech-News", // dash → underscore by normalizeGroupName
		"My Blog",   // space → underscore
		"UPPER",     // uppercase lowercased
		"tech/2024", // second segment is numeric-only
		"tech/",     // trailing slash → empty segment
		"/tech",     // leading slash → empty segment
		"café/news", // non-ASCII letter dropped → segment mutated
	}
	for _, tag := range bad {
		if err := validateTag(tag); err == nil {
			t.Errorf("validateTag(%q) = nil, want error", tag)
		}
	}

	// Tags that should be ACCEPTED (already normalized; no mutation by import).
	good := []string{
		"",              // empty = no tag, always ok
		"tech",          // single lower-only segment
		"news",          // single lower-only segment
		"tech_news",     // underscores fine
		"tech/news",     // two valid segments
		"tech/go_blogs", // nested valid segments
	}
	for _, tag := range good {
		if err := validateTag(tag); err != nil {
			t.Errorf("validateTag(%q) = %v, want nil", tag, err)
		}
	}
}

// TestTagCannotSpellAWatchToken pins the guarantee the reader leans on: no tag a
// store can carry is spelled like a watch-lane token ("w:<rule>"), so
// frontend/src/js/nav/lane.ts isWatchKey's precedence can never shadow a real
// tag. Every write path reaches validateTag — the add/serve pre-flight through
// validateFeedFields, every commit (feed upd/apply, the GUI and MCP saves, OPML
// and config import) through normalizeFeed.
func TestTagCannotSpellAWatchToken(t *testing.T) {
	setupTestDB(t)
	for _, tag := range []string{"w:hot", "news/w:hot", "w:"} {
		if err := validateFeedFields(0, 0, 0, "", nil, tag); err == nil {
			t.Errorf("validateFeedFields accepted tag %q", tag)
		}
		if err := normalizeFeed(&Feed{Title: "A", URL: "https://example.com/f.xml", Tag: tag}, pipeRefs{recipes: map[string]Recipe{}}); err == nil {
			t.Errorf("normalizeFeed accepted tag %q", tag)
		}
	}
	// drr serve's feed save and the MCP add/update tools (saveFeedTwoPhase → saveFeed).
	if err := withDB(true, func(ctx context.Context, db *DB) error {
		_, err := saveFeed(ctx, db, nil, &feedView{Title: "A", URL: "https://example.com/g.xml", Tag: "w:hot"}, true)
		return err
	}); err == nil {
		t.Error("saveFeed accepted a watch-token tag")
	}
	// OPML import, CLI and HTTP.
	if err := withDB(true, func(ctx context.Context, db *DB) error {
		return commitImportedFeeds(ctx, db, []*Feed{{Title: "A", URL: "https://example.com/h.xml", Tag: "w:hot"}})
	}); err == nil {
		t.Error("commitImportedFeeds accepted a watch-token tag")
	}
	// Config import.
	doc := &configDoc{Version: configExportVersion, Feeds: []docFeed{{feedConfig: feedConfig{Title: "A", URL: "https://example.com/i.xml", Tag: "w:hot"}}}}
	if err := withDB(true, func(ctx context.Context, db *DB) error { return applyConfigDoc(ctx, db, doc) }); err == nil {
		t.Error("applyConfigDoc accepted a watch-token tag")
	}
	// `drr feed add` rejects it before the store lock and the network probe.
	wantErr(t, (&AddCmd{Title: "A", URL: "https://example.com/j.xml", Tag: "w:hot"}).Run(), "tag")
}

func TestFeedEditApplyFailsPreservesTempfile(t *testing.T) {
	setupFeedsTestDB(t)
	// Editor writes valid JSON with an invalid URL — passes JSON parse
	// and id check, fails inside applyViews validation during apply.
	script := writeEditorScript(t, `cat > "$1" <<'EOF'
{"id":0,"title":"Test","url":"not-a-url"}
EOF`)
	t.Setenv("EDITOR", script)
	t.Setenv("VISUAL", "")

	err := (&EditCmd{ID: 0}).Run()
	if err == nil {
		t.Fatal("expected error")
	}
	if !strings.Contains(err.Error(), "tempfile:") {
		t.Errorf("error should embed tempfile path: %v", err)
	}
	if !strings.Contains(err.Error(), "invalid url") {
		t.Errorf("error should mention invalid url: %v", err)
	}
	if kept, _ := filepath.Glob(filepath.Join(os.TempDir(), "drr-feed-0-*.json")); len(kept) != 1 {
		t.Errorf("tempfiles kept = %v, want the one edit's", kept)
	}
	// And no DB write.
	if reopenDB(t).Feeds()[0].Title != "Test" {
		t.Errorf("Title unexpectedly changed despite apply failure")
	}
}

// TestFeedApplySetsNoTitle: `feed apply` with no_title:true persists the flag
// onto the Feed (the reader hides the heading for titleless feeds like Telegram).
func TestFeedApplySetsNoTitle(t *testing.T) {
	setupFeedsTestDB(t)
	err := applyFromString(t, `{"id":0,"title":"T","url":"https://a.example.com/feed","no_title":true}`)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	ch := reopenDB(t).Feeds()[0]
	if !ch.NoTitle {
		t.Errorf("NoTitle = false, want true after apply with no_title:true")
	}
}

// TestFeedViewEmitsNoTitle: viewOf surfaces the flag so `feed edit` (editor on
// the feed JSON) round-trips it instead of clearing it on save.
func TestFeedViewEmitsNoTitle(t *testing.T) {
	v := viewOf(&Feed{Title: "T", URL: "https://x/feed", NoTitle: true})
	if !v.NoTitle {
		t.Errorf("viewOf NoTitle = false, want true (feed edit must round-trip the flag)")
	}
}

func TestFeedExpireDaysApplyRoundTrip(t *testing.T) {
	setupTestDB(t)
	views := []*feedView{{Title: "A", URL: "https://example.com/f.xml", ExpireDays: 30}}
	if err := withDB(true, func(ctx context.Context, db *DB) error { return applyViews(ctx, db, views) }); err != nil {
		t.Fatalf("applyViews: %v", err)
	}
	ch := reopenDB(t).Feeds()[0]
	if ch.ExpireDays != 30 {
		t.Fatalf("ExpireDays = %d, want 30", ch.ExpireDays)
	}
	if v := viewOf(ch); v.ExpireDays != 30 {
		t.Fatalf("viewOf ExpireDays = %d, want 30", v.ExpireDays)
	}
}

func TestFeedViewConfigIgnoresReadOnlyCounters(t *testing.T) {
	// ContentBytes is server-owned read-only state (like Error): an apply/edit
	// round-trip must never zero or overwrite the counter.
	ch := &Feed{ContentBytes: 7}
	v := &feedView{Title: "A", URL: "https://example.com/f.xml", ExpireDays: 3, ContentBytes: 99}
	writeConfig(ch, v.config())
	if ch.ContentBytes != 7 {
		t.Fatalf("ContentBytes = %d, want 7 (read-only)", ch.ContentBytes)
	}
	if ch.ExpireDays != 3 {
		t.Fatalf("ExpireDays = %d, want 3", ch.ExpireDays)
	}
}

func TestNormalizeFeedRejectsNegativeExpireDays(t *testing.T) {
	err := normalizeFeed(&Feed{Title: "A", URL: "https://example.com/f.xml", ExpireDays: -1}, pipeRefs{recipes: map[string]Recipe{}})
	if err == nil {
		t.Fatal("want error for negative expire days")
	}
}

func TestNormalizeFeedRejectsHugeExpireDays(t *testing.T) {
	err := normalizeFeed(&Feed{Title: "A", URL: "https://example.com/f.xml", ExpireDays: 36501}, pipeRefs{recipes: map[string]Recipe{}})
	if err == nil {
		t.Fatal("want error for expire days above the 36500 ceiling")
	}
	// The ceiling itself is accepted.
	if err := normalizeFeed(&Feed{Title: "A", URL: "https://example.com/f.xml", ExpireDays: 36500}, pipeRefs{recipes: map[string]Recipe{}}); err != nil {
		t.Fatalf("ExpireDays == ceiling rejected: %v", err)
	}
}

// feed rm is irreversible: the removed feed's articles go with it. --dry-run
// must report the consequences and change nothing; without feed rm's own
// --force (D8), removing a feed that HAS stored articles must be refused
// outright.
func TestFeedRmDryRunAndForceGuard(t *testing.T) {
	setupEmptyDB(t)
	if err := (&AddCmd{Title: "News", URL: "https://n.example.com/rss", Tag: "world"}).Run(); err != nil {
		t.Fatal(err)
	}
	// Give it stored articles (the irreversible case): seven real ones.
	f := reopenDB(t).Feeds()[0]
	items := make([]*Item, 7)
	for i := range items {
		items[i] = &Item{Feed: f, Title: fmt.Sprintf("a%d", i), Content: "c"}
	}
	putArticles(t, items...)
	if n := feedTotal(t, 0); n != 7 {
		t.Fatalf("feedTotal(0) = %d, want 7", n)
	}

	out := captureCmdStdout(t)
	if err := (&RmCmd{ID: []int{0}, DryRun: true}).Run(); err != nil {
		t.Fatalf("dry run: %v", err)
	}
	body := out.String()
	for _, want := range []string{`feed 0: "News"`, "articles: 7", "saved: 0", "dry run"} {
		if !strings.Contains(body, want) {
			t.Errorf("dry-run report missing %q:\n%s", want, body)
		}
	}
	assertFeedCount := func(want int) {
		t.Helper()
		if got := len(reopenDB(t).Feeds()); got != want {
			t.Fatalf("feed count = %d, want %d", got, want)
		}
	}
	assertFeedCount(1)

	// Unforced removal of a feed with articles is refused.
	err := (&RmCmd{ID: []int{0}}).Run()
	if err == nil {
		t.Fatal("removal of a feed with stored articles was allowed without --force")
	}
	if !strings.Contains(err.Error(), "--force") {
		t.Errorf("error = %v, want it to point at --force", err)
	}
	assertFeedCount(1)

	// feed rm's own --force goes through, and the articles go with the feed.
	if err := (&RmCmd{ID: []int{0}, Force: true}).Run(); err != nil {
		t.Fatalf("forced removal: %v", err)
	}
	assertFeedCount(0)
	if n := len(storedArticles(t)); n != 0 {
		t.Errorf("%d articles survived their feed's removal", n)
	}
}

// saveArticles ★-saves the given article ids in one write session.
func saveArticles(t *testing.T, ids ...int64) {
	t.Helper()
	err := withDB(true, func(ctx context.Context, db *DB) error {
		for _, id := range ids {
			found, _, err := db.Tx().SetSaved(ctx, id, true)
			if err != nil {
				return err
			}
			if !found {
				return fmt.Errorf("no article %d", id)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("save %v: %v", ids, err)
	}
}

// D8: a feed with ★ Saved articles says so before it goes. The dry run and
// the refusal both state the saved count, because a save is the one thing a
// reader marks to keep, and removing the feed deletes it with the rest.
func TestFeedRmStatesTheSavedCount(t *testing.T) {
	setupEmptyDB(t)
	if err := (&AddCmd{Title: "Keepers", URL: "https://k.example.com/rss"}).Run(); err != nil {
		t.Fatal(err)
	}
	f := reopenDB(t).Feeds()[0]
	putArticles(t, &Item{Feed: f, Title: "one", Content: "c"}, &Item{Feed: f, Title: "two", Content: "c"},
		&Item{Feed: f, Title: "three", Content: "c"})
	saveArticles(t, 0, 2)

	out := captureCmdStdout(t)
	if err := (&RmCmd{ID: []int{0}, DryRun: true}).Run(); err != nil {
		t.Fatalf("dry run: %v", err)
	}
	for _, want := range []string{"articles: 3", "saved: 2"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("dry-run report missing %q:\n%s", want, out)
		}
	}

	err := (&RmCmd{ID: []int{0}}).Run()
	if err == nil {
		t.Fatal("a feed with saved articles was removed without --force")
	}
	for _, want := range []string{"3 stored article(s)", "2 of them ★ Saved", "--force"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("refusal %q does not say %q", err, want)
		}
	}
	if n := len(storedArticles(t)); n != 3 {
		t.Fatalf("the refused removal left %d articles, want 3", n)
	}

	if err := (&RmCmd{ID: []int{0}, Force: true}).Run(); err != nil {
		t.Fatalf("forced removal: %v", err)
	}
	if n := len(storedArticles(t)); n != 0 {
		t.Errorf("%d articles survived, ★ Saved ones included; want none", n)
	}
}

// An empty feed (nothing stored yet) stays removable without ceremony — the
// guard exists for the irreversible case only.
func TestFeedRmEmptyFeedNeedsNoForce(t *testing.T) {
	setupEmptyDB(t)
	if err := (&AddCmd{Title: "Fresh", URL: "https://f.example.com/rss"}).Run(); err != nil {
		t.Fatal(err)
	}
	if err := (&RmCmd{ID: []int{0}}).Run(); err != nil {
		t.Fatalf("removing an article-less feed: %v", err)
	}
}

// D8 across several ids, D77: every id is checked before any is removed, so
// one refused feed leaves the others in place even though each removal runs
// its own sessions; with --force both go, the one with articles in two
// sessions at a budget of 2.
func TestFeedRmRefusalRemovesNothing(t *testing.T) {
	setupEmptyDB(t)
	for _, f := range []*AddCmd{{Title: "Fresh", URL: "https://f.example.com/rss"}, {Title: "Full", URL: "https://g.example.com/rss"}} {
		if err := f.Run(); err != nil {
			t.Fatal(err)
		}
	}
	full := reopenDB(t).Feeds()[1]
	putArticles(t, &Item{Feed: full, Title: "one", Content: "c"}, &Item{Feed: full, Title: "two", Content: "c"},
		&Item{Feed: full, Title: "three", Content: "c"})
	err := (&RmCmd{ID: []int{0, 1}}).Run()
	if err == nil || !strings.Contains(err.Error(), "--force") {
		t.Fatalf("rm 0 1 = %v, want feed 1's refusal", err)
	}
	if n := len(reopenDB(t).Feeds()); n != 2 {
		t.Fatalf("the refusal left %d feeds, want both", n)
	}
	sessions := 1
	withFeedBatches(t, 2, func() { sessions++ })
	out := captureCmdStdout(t)
	if err := (&RmCmd{ID: []int{0, 1}, Force: true}).Run(); err != nil {
		t.Fatalf("forced rm 0 1: %v", err)
	}
	for _, want := range []string{"removed feed 0: 0 articles, 0 saved", "removed feed 1: 3 articles, 0 saved"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("rm output missing %q:\n%s", want, out)
		}
	}
	if n := len(reopenDB(t).Feeds()); n != 0 || sessions != 2 {
		t.Errorf("forced rm left %d feeds after %d sessions of feed 1, want none after 2", n, sessions)
	}
	if n := len(storedArticles(t)); n != 0 {
		t.Errorf("%d articles survived, want none", n)
	}
}

// D135: check_minutes is 0..1440, 0 meaning drr decides.
func TestValidateFeedFieldsCheckMinutes(t *testing.T) {
	wantErr(t, validateFeedFields(0, 0, -1, "", nil, ""), "check minutes must be >= 0 (got -1)")
	wantErr(t, validateFeedFields(0, 0, 1441, "", nil, ""), "check minutes must be <= 1440 (24 h) (got 1441)")
	for _, n := range []int{0, 1440} {
		if err := validateFeedFields(0, 0, n, "", nil, ""); err != nil {
			t.Errorf("validateFeedFields(check minutes %d) = %v, want nil", n, err)
		}
	}
}

// D135: `feed add --check-minutes` stores the gap, `feed ls` prints it,
// an unrelated `feed upd` keeps it, and `--check-minutes 0` clears it (the
// member leaves the listing, omitzero).
func TestFeedCheckMinutesCLI(t *testing.T) {
	setupEmptyDB(t)
	run := func(c interface{ Run() error }) {
		t.Helper()
		if err := c.Run(); err != nil {
			t.Fatalf("Run: %v", err)
		}
	}
	ls := func() string {
		t.Helper()
		out := captureCmdStdout(t)
		run(&LsCmd{Format: "json"})
		return out.String()
	}
	run(&AddCmd{Title: "A", URL: "https://a.example.com/feed", CheckMinutes: 360})
	if got := reopenDB(t).Feeds()[0].CheckMinutes; got != 360 {
		t.Fatalf("stored CheckMinutes = %d, want 360", got)
	}
	if out := ls(); !strings.Contains(out, `"check_minutes":360`) {
		t.Errorf("feed ls missing check_minutes:360: %s", out)
	}
	run(&UpdCmd{ID: 0, Title: new("X")})
	if got := reopenDB(t).Feeds()[0].CheckMinutes; got != 360 {
		t.Errorf("CheckMinutes after an unrelated upd = %d, want 360 kept", got)
	}
	run(&UpdCmd{ID: 0, CheckMinutes: new(0)})
	if got := reopenDB(t).Feeds()[0].CheckMinutes; got != 0 {
		t.Errorf("CheckMinutes after --check-minutes 0 = %d, want 0", got)
	}
	if out := ls(); strings.Contains(out, "check_minutes") {
		t.Errorf("feed ls still prints check_minutes at 0: %s", out)
	}
	wantErr(t, (&UpdCmd{ID: 0, CheckMinutes: new(1441)}).Run(), "check minutes must be <= 1440")
}

// D156: `feed add --summarize` stores true, an unrelated `feed set`
// keeps it, and `--no-summarize` (kong's negatable on the *bool) stores false.
func TestFeedAddSummarize(t *testing.T) {
	setupEmptyDB(t)
	if err := (&AddCmd{Title: "A", URL: "https://a.example.com/feed", Summarize: true}).Run(); err != nil {
		t.Fatal(err)
	}
	if !reopenDB(t).Feeds()[0].Summarize {
		t.Fatal("feed add --summarize stored false")
	}
	out := captureCmdStdout(t)
	if err := (&LsCmd{Format: "json"}).Run(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), `"summarize":true`) {
		t.Errorf("feed ls missing summarize:true: %s", out)
	}
}

func TestFeedSetSummarizeNegatable(t *testing.T) {
	setupEmptyDB(t)
	if err := (&AddCmd{Title: "A", URL: "https://a.example.com/feed", Summarize: true}).Run(); err != nil {
		t.Fatal(err)
	}
	if err := (&UpdCmd{ID: 0, Title: new("X")}).Run(); err != nil {
		t.Fatal(err)
	}
	if !reopenDB(t).Feeds()[0].Summarize {
		t.Fatal("an unrelated feed upd cleared Summarize")
	}
	// The real parser: --no-summarize must reach the *bool as false.
	saved := globals // parseCLI repoints the process globals; the run below needs the test store's
	cli, _, err := parseCLI(t, "feed", "upd", "0", "--no-summarize")
	globals = saved
	if err != nil {
		t.Fatalf("parse --no-summarize: %v", err)
	}
	if cli.Feed.Upd.Summarize == nil || *cli.Feed.Upd.Summarize {
		t.Fatalf("--no-summarize parsed to %v, want false", cli.Feed.Upd.Summarize)
	}
	if err := (&UpdCmd{ID: 0, Summarize: cli.Feed.Upd.Summarize}).Run(); err != nil {
		t.Fatal(err)
	}
	if reopenDB(t).Feeds()[0].Summarize {
		t.Error("feed upd --no-summarize kept Summarize true")
	}
	cli, _, err = parseCLI(t, "feed", "upd", "0", "--summarize")
	globals = saved
	if err != nil || cli.Feed.Upd.Summarize == nil || !*cli.Feed.Upd.Summarize {
		t.Errorf("--summarize parsed to %v (%v), want true", cli.Feed.Upd.Summarize, err)
	}
}

// A partial update refuses a title of only spaces, like an empty one
// (D218 B6).
func TestUpdFeedRefusesBlankTitle(t *testing.T) {
	setupFeedsTestDB(t)
	wantErr(t, (&UpdCmd{ID: 0, Title: new("   ")}).Run(), "title cannot be empty")
	if got := reopenDB(t).Feeds()[0].Title; got != "Test" {
		t.Errorf("Title = %q, want %q (should not have committed)", got, "Test")
	}
}
