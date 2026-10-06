package main

import (
	"context"
	"errors"
	"net/http"
	"os"
	"strings"
	"testing"
)

// D4: feeds.url is unique. Every user write path refuses a URL another feed
// holds with one validation error naming that feed — 400 from the API, exit 1
// from the CLI, never the busy class (os.ErrExist → 409 / exit 3).

const d4Msg = "a feed with this URL already exists (id 0)"

// d4Store seeds feed 0 (url u0) and feed 1 (url u1) and stubs discovery.
func d4Store(t *testing.T) (u0, u1 string) {
	t.Helper()
	db, _, _ := setupTestDB(t)
	stubPassthroughResolve()
	u0, u1 = "https://a.example.com/feed", "https://b.example.com/feed"
	seedFeed(t, db, &Feed{Title: "A", URL: u0})
	seedFeed(t, db, &Feed{Title: "B", URL: u1})
	return u0, u1
}

// assertD4 checks one refusal: the message names feed 0, the error is not the
// busy class, and the store still holds exactly the two seeded feeds.
func assertD4(t *testing.T, path string, err error) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), d4Msg) {
		t.Fatalf("%s: err = %v, want %q", path, err, d4Msg)
	}
	if errors.Is(err, os.ErrExist) || exitCodeFor(err) != exitGeneric {
		t.Errorf("%s: err %v classifies as exit %d, want %d (a validation error)", path, err, exitCodeFor(err), exitGeneric)
	}
	feeds := reopenDB(t).Feeds()
	if len(feeds) != 2 || feeds[0].URL != "https://a.example.com/feed" || feeds[1].URL != "https://b.example.com/feed" {
		t.Errorf("%s: store changed: %v", path, feeds)
	}
}

func TestFeedURLUniqueOnEveryWritePath(t *testing.T) {
	t.Run("feed add", func(t *testing.T) {
		u0, _ := d4Store(t)
		assertD4(t, "feed add", (&AddCmd{Title: "X", URL: u0}).Run())
	})
	t.Run("feed upd -u", func(t *testing.T) {
		u0, _ := d4Store(t)
		assertD4(t, "feed upd", (&UpdCmd{ID: 1, URL: &u0}).Run())
	})
	t.Run("feed apply", func(t *testing.T) {
		u0, _ := d4Store(t)
		assertD4(t, "feed apply", applyFromString(t, `{"id":1,"title":"B","url":"`+u0+`"}`))
	})
	t.Run("feed import (OPML)", func(t *testing.T) {
		u0, _ := d4Store(t)
		captureCmdStdout(t)
		opml := `<?xml version="1.0"?><opml version="2.0"><body><outline title="X" text="X" xmlUrl="` + u0 + `"/></body></opml>`
		assertD4(t, "feed import", (&ImportCmd{Path: writeTempFile(t, opml), All: true}).Run())
	})
	t.Run("admin API create", func(t *testing.T) {
		u0, _ := d4Store(t)
		rec := doReq(t, newMux(), "POST", "/api/feeds", `{"title":"X","url":"`+u0+`"}`)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), d4Msg) {
			t.Fatalf("POST /api/feeds = %d %s, want 400 naming feed 0", rec.Code, rec.Body)
		}
	})
	t.Run("admin API update", func(t *testing.T) {
		u0, _ := d4Store(t)
		rec := doReq(t, newMux(), "PUT", "/api/feeds/1", `{"title":"B","url":"`+u0+`"}`)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), d4Msg) {
			t.Fatalf("PUT /api/feeds/1 = %d %s, want 400 naming feed 0", rec.Code, rec.Body)
		}
	})
	t.Run("admin API import", func(t *testing.T) {
		u0, _ := d4Store(t)
		opml := `<?xml version="1.0"?><opml version="2.0"><body><outline title="X" text="X" xmlUrl="` + u0 + `"/></body></opml>`
		rec := doRawReq(t, newMux(), "POST", "/api/import", "application/xml", opml)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), d4Msg) {
			t.Fatalf("POST /api/import = %d %s, want 400 naming feed 0", rec.Code, rec.Body)
		}
	})
	t.Run("MCP add", func(t *testing.T) {
		u0, _ := d4Store(t)
		_, _, err := mcpAddFeed(ctx, nil, addFeedIn{Title: "X", URL: u0})
		assertD4(t, "drr_add_feed", err)
	})
	t.Run("MCP update", func(t *testing.T) {
		u0, _ := d4Store(t)
		_, _, err := mcpUpdateFeed(ctx, nil, updateFeedIn{ID: 1, URL: &u0})
		assertD4(t, "drr_update_feed", err)
	})
	// store import matches its feeds by URL, so a document URL a feed already
	// holds UPDATES that feed: it can never create a second holder.
	t.Run("store import", func(t *testing.T) {
		u0, _ := d4Store(t)
		captureCmdStdout(t)
		doc := `{"version":1,"feeds":[{"title":"Renamed","url":"` + u0 + `"}]}`
		if err := (&ImportAllCmd{in: strings.NewReader(doc)}).Run(); err != nil {
			t.Fatalf("store import: %v", err)
		}
		feeds := reopenDB(t).Feeds()
		if len(feeds) != 2 || feeds[0].Title != "Renamed" || feeds[0].URL != u0 {
			t.Fatalf("feeds = %v, want feed 0 updated in place", feeds)
		}
	})
}

// D53: within one write, a URL another feed holds is taken even when that feed
// gives it up in the same batch, so an apply that swaps two feeds' URLs is
// refused as a whole (do it in two steps).
func TestFeedApplyRefusesURLSwap(t *testing.T) {
	u0, u1 := d4Store(t)
	err := applyFromString(t, `[{"id":0,"title":"A","url":"`+u1+`"},{"id":1,"title":"B","url":"`+u0+`"}]`)
	if err == nil || !strings.Contains(err.Error(), "a feed with this URL already exists (id 1)") {
		t.Fatalf("swap apply = %v, want a refusal naming feed 1", err)
	}
	feeds := reopenDB(t).Feeds()
	if feeds[0].URL != u0 || feeds[1].URL != u1 {
		t.Fatalf("store changed by a refused apply: %v", feeds)
	}
}

// Spec §3.4 rule (c) on the two-phase save: phase 2 rebuilds the view from the
// row it loaded, so a peer's change between the phases (here a discovery
// repoint that also moved the ETag) survives a `feed upd` that named neither.
func TestFeedUpdKeepsRepointBetweenSavePhases(t *testing.T) {
	setupFeedsTestDB(t) // feed 0: https://a.example.com/feed, ETag etag-a
	betweenSavePhases = func() {
		repointFeed0(t, "https://a.example.com/rss", "etag-b")
	}
	t.Cleanup(func() { betweenSavePhases = nil })

	if err := (&UpdCmd{ID: 0, Title: strPtr("New")}).Run(); err != nil {
		t.Fatalf("feed upd -t: %v", err)
	}
	assertRepointKept(t)
}

// The same rule through drr_update_feed, which shares the partial-update build.
func TestMCPUpdateFeedKeepsRepointBetweenSavePhases(t *testing.T) {
	setupFeedsTestDB(t)
	betweenSavePhases = func() {
		repointFeed0(t, "https://a.example.com/rss", "etag-b")
	}
	t.Cleanup(func() { betweenSavePhases = nil })

	if _, _, err := mcpUpdateFeed(ctx, nil, updateFeedIn{ID: 0, Title: strPtr("New")}); err != nil {
		t.Fatalf("drr_update_feed: %v", err)
	}
	assertRepointKept(t)
}

// A feed deleted between the phases is gone by the time the write runs: the
// save answers 404, it does not resurrect the feed.
func TestSaveFeedDeletedBetweenPhasesIs404(t *testing.T) {
	setupFeedsTestDB(t)
	betweenSavePhases = func() {
		if err := withDB(true, func(ctx context.Context, db *DB) error {
			if err := db.RemoveFeed(ctx, 0); err != nil {
				return err
			}
			return db.Commit(ctx)
		}); err != nil {
			t.Errorf("delete between phases: %v", err)
		}
	}
	t.Cleanup(func() { betweenSavePhases = nil })

	rec := doReq(t, newMux(), "PUT", "/api/feeds/0", `{"title":"New","url":"https://a.example.com/feed"}`)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("PUT /api/feeds/0 = %d %s, want 404", rec.Code, rec.Body)
	}
	if n := len(reopenDB(t).Feeds()); n != 0 {
		t.Fatalf("feeds = %d, want 0 (the save must not resurrect the feed)", n)
	}
}

// repointFeed0 is the concurrent writer: what a discovery repoint commits —
// the new URL together with the fetch state that came with it.
func repointFeed0(t *testing.T, url, etag string) {
	t.Helper()
	if err := withDB(true, func(ctx context.Context, db *DB) error {
		ch, err := db.FeedByID(0)
		if err != nil {
			return err
		}
		ch.URL, ch.ETag = url, etag
		return db.Commit(ctx)
	}); err != nil {
		t.Errorf("repoint between phases: %v", err)
	}
}

func assertRepointKept(t *testing.T) {
	t.Helper()
	ch := reopenDB(t).Feeds()[0]
	if ch.Title != "New" {
		t.Errorf("Title = %q, want the edit applied", ch.Title)
	}
	if ch.URL != "https://a.example.com/rss" || ch.ETag != "etag-b" {
		t.Errorf("URL/ETag = %q/%q, want the repoint made between the phases kept (rule (c))", ch.URL, ch.ETag)
	}
}
