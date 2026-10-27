package main

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"drr/engine"
	"drr/ingest"
)

// D185: with the seen pool on, a post a site publishes dated before
// its newest one (below Watermark) is stored when no seen row remembers it,
// its pub is within the dedup horizon and on a UTC day after the feed's oldest
// seen row, and the same response holds a remembered post dated after it;
// nothing stored before under its GUID is stored again, the flood cap
// included, and a site that changes every GUID stores no more than main did.
// One post whose GUID alone changed, beside a remembered newer post, is
// stored again unless dedup_title remembers its title: the residual feed.go
// names, not pinned here.
// Whole cycles through fetchLoop over real SQLite: each cycle reloads the pool
// from the rows the feed sessions wrote.

// postAt is one RSS item with guid and link from name, dated pub.
func postAt(name string, pub time.Time) string {
	return postTitled(name, name, pub)
}

// postTitled is postAt with a title of its own.
func postTitled(name, title string, pub time.Time) string {
	return fmt.Sprintf(`<item><title>%s</title><guid>%s</guid><link>https://e.example/%s</link><pubDate>%s</pubDate></item>`,
		title, name, name, pub.UTC().Format(time.RFC1123Z))
}

// backdateCycle runs one whole fetch cycle over every feed.
func backdateCycle(t *testing.T) {
	t.Helper()
	if err := (&FetchCmd{}).fetchLoop(ctx, newFetchClient(1)); err != nil {
		t.Fatalf("fetchLoop: %v", err)
	}
}

// stampHistory writes seen rows for the GUIDs at day, as an earlier
// session's stamps would have: the feed's older history.
func stampHistory(t *testing.T, f *Feed, day int64, guids ...string) {
	t.Helper()
	hashes := make([]uint32, len(guids))
	for i, g := range guids {
		hashes[i] = ingest.Hash(g)
	}
	if err := withDB(true, func(ctx context.Context, db *DB) error {
		return db.Tx().StampSeen(ctx, f.id, hashes, day)
	}); err != nil {
		t.Fatalf("StampSeen: %v", err)
	}
}

// seenDays is the feed's seen rows, GUID hash → day.
func seenDays(t *testing.T, f *Feed) map[uint32]int64 {
	t.Helper()
	out := map[uint32]int64{}
	if err := withDB(false, func(ctx context.Context, db *DB) error {
		return db.Tx().LoadSeen(ctx, []int{f.id}, func(_ int, h uint32, day int64, _ bool) {
			out[h] = day
		})
	}); err != nil {
		t.Fatalf("LoadSeen: %v", err)
	}
	return out
}

// storedLinks is the feed's stored article links.
func storedLinks(t *testing.T, f *Feed) map[string]bool {
	t.Helper()
	out := map[string]bool{}
	for link := range articlesByFeed(t)[f.id] {
		out[strings.TrimPrefix(link, "https://e.example/")] = true
	}
	return out
}

// newBackdateFeed seeds feed against a fresh document server and returns
// the server.
func newBackdateFeed(t *testing.T, f *Feed) *aiFeeds {
	t.Helper()
	db, _ := setupTestDB(t)
	allowLoopback(t)
	srv := newAIFeeds(t)
	f.Title, f.URL = "Site", srv.url("/feed")
	seedFeed(t, db, f)
	return srv
}

// A new post dated a day before the newest, served beside that remembered
// newest post, is stored, and the watermark stays where the newest put it.
func TestFetchStoresBackdatedPost(t *testing.T) {
	now := time.Now()
	today := now.Unix() / 86400
	f := &Feed{}
	srv := newBackdateFeed(t, f)

	srv.set("/feed", rssOf(postAt("a", now.Add(-time.Hour))))
	backdateCycle(t)
	watermark := liveFeed(t, f).Watermark
	if watermark == 0 {
		t.Fatal("cycle 1 left no watermark: the premise of this test")
	}
	stampHistory(t, f, today-10, "older")

	srv.set("/feed", rssOf(postAt("a", now.Add(-time.Hour)), postAt("b", now.Add(-24*time.Hour))))
	backdateCycle(t)
	if got := storedLinks(t, f); !got["b"] || len(got) != 2 {
		t.Fatalf("stored %v, want a and the back-dated b", got)
	}
	if got := liveFeed(t, f).Watermark; got != watermark {
		t.Errorf("Watermark = %d, want %d: a back-dated post never moves it", got, watermark)
	}

	backdateCycle(t)
	if got := articleTotal(t); got != 2 {
		t.Errorf("cycle 3 stored %d articles in all, want 2: b's row keeps it from a second copy", got)
	}
}

// A back-dated post older than the horizon is skipped; one within it is
// stored, even though the feed's oldest row is older than both.
func TestFetchSkipsBackdatedPostBeyondTheHorizon(t *testing.T) {
	now := time.Now()
	today := now.Unix() / 86400
	f := &Feed{DedupDays: 3}
	srv := newBackdateFeed(t, f)

	srv.set("/feed", rssOf(postAt("a", now.Add(-time.Hour))))
	backdateCycle(t)
	stampHistory(t, f, today-10, "older")

	srv.set("/feed", rssOf(
		postAt("a", now.Add(-time.Hour)),
		postAt("b", now.Add(-5*24*time.Hour)),
		postAt("c", now.Add(-2*24*time.Hour)),
	))
	backdateCycle(t)
	if got := storedLinks(t, f); !got["c"] || got["b"] || len(got) != 2 {
		t.Errorf("stored %v, want a and c: b is beyond the 3-day horizon", got)
	}
}

// A post stored before, re-served with the pub it was stored with after it
// left the window, is not stored again: its row remembers it, on the GUID
// axis and, for a title-dedup feed, on the title axis under a new GUID.
func TestFetchBackdateKeepsSeenPostsOut(t *testing.T) {
	now := time.Now()
	today := now.Unix() / 86400
	for _, tc := range []struct {
		name  string
		feed  Feed
		again string
	}{
		{"same guid", Feed{}, postAt("x", now.Add(-48*time.Hour))},
		{"same title, new guid", Feed{DedupTitle: true}, postTitled("x2", "x", now.Add(-48*time.Hour))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &tc.feed
			srv := newBackdateFeed(t, f)
			a := postAt("a", now.Add(-time.Hour))

			srv.set("/feed", rssOf(a, postAt("x", now.Add(-48*time.Hour))))
			backdateCycle(t)
			stampHistory(t, f, today-10, "older")
			srv.set("/feed", rssOf(a))
			backdateCycle(t)
			srv.set("/feed", rssOf(a, tc.again))
			backdateCycle(t)
			if got := storedLinks(t, f); len(got) != 2 {
				t.Errorf("stored %v, want a and x only", got)
			}
		})
	}
}

// With the pool off (dedup_days -1) a back-dated post is skipped as before:
// the window is the feed's only memory.
func TestFetchPoolOffSkipsBackdatedPost(t *testing.T) {
	now := time.Now()
	today := now.Unix() / 86400
	f := &Feed{DedupDays: dedupDisabled}
	srv := newBackdateFeed(t, f)

	srv.set("/feed", rssOf(postAt("a", now.Add(-time.Hour))))
	backdateCycle(t)
	stampHistory(t, f, today-10, "older")

	srv.set("/feed", rssOf(postAt("a", now.Add(-time.Hour)), postAt("b", now.Add(-24*time.Hour))))
	backdateCycle(t)
	if got := storedLinks(t, f); len(got) != 1 {
		t.Errorf("stored %v, want a only: the pool is off", got)
	}
}

// The flood cap deletes the oldest unflagged rows, within the horizon: a
// stored post whose row it deleted, re-served with its old pub, is dated on
// or before the oldest row the cap kept, so it stays out, while a new post
// dated after that row is stored. A horizon-only rule would store x again.
func TestFetchBackdateSurvivesTheFloodCap(t *testing.T) {
	now := time.Now()
	today := now.Unix() / 86400
	f := &Feed{}
	srv := newBackdateFeed(t, f)
	y := postAt("y", now.Add(-time.Hour))
	x := postAt("x", now.Add(-6*24*time.Hour))

	srv.set("/feed", rssOf(y, x))
	backdateCycle(t)
	srv.set("/feed", rssOf(y)) // x leaves the window: its row is unflagged
	backdateCycle(t)
	// x was last seen five days ago; the feed then saw SeenFeedCap posts
	// that left its window, four days ago.
	stampHistory(t, f, today-5, "x")
	flood := make([]string, engine.SeenFeedCap)
	for i := range flood {
		flood[i] = fmt.Sprintf("flood-%d", i)
	}
	stampHistory(t, f, today-4, flood...)

	backdateCycle(t) // y stamped: the cap trims one row, x's
	if _, ok := seenDays(t, f)[ingest.Hash("x")]; ok {
		t.Fatal("x's row survived the flood cap: the premise of this test")
	}

	srv.set("/feed", rssOf(y, x, postAt("z", now.Add(-2*24*time.Hour))))
	backdateCycle(t)
	if got := storedLinks(t, f); len(got) != 3 || !got["z"] {
		t.Errorf("stored %v, want y, x once, and the back-dated z", got)
	}
	if got := articleTotal(t); got != 3 {
		t.Errorf("articleTotal = %d, want 3: x stored once", got)
	}
}

// The rows prove nothing about a post served under a new GUID. A site that
// changes its GUIDs serves its whole window as new: nothing in it is
// remembered, so no post below the Watermark is admitted, and only the
// newest one (at the Watermark, as main stores it) is stored again. The same
// rule leaves a back-dated post served beside no remembered newer post lost,
// as main does.
func TestFetchBackdateNeedsARememberedNewerPost(t *testing.T) {
	now := time.Now()
	today := now.Unix() / 86400
	at := func(guid, name string, pub time.Time) string {
		return fmt.Sprintf(`<item><title>%s</title><guid>%s</guid><link>https://e.example/%s</link><pubDate>%s</pubDate></item>`,
			name, guid, name, pub.UTC().Format(time.RFC1123Z))
	}
	t.Run("new guids", func(t *testing.T) {
		f := &Feed{}
		srv := newBackdateFeed(t, f)
		srv.set("/feed", rssOf(postAt("a", now.Add(-time.Hour)), postAt("x", now.Add(-48*time.Hour))))
		backdateCycle(t)
		stampHistory(t, f, today-10, "older")

		srv.set("/feed", rssOf(at("v2/a", "a", now.Add(-time.Hour)), at("v2/x", "x", now.Add(-48*time.Hour))))
		backdateCycle(t)
		if got := articleTotal(t); got != 3 {
			t.Errorf("articleTotal = %d, want 3: a stored again at the Watermark, as main does, and x not", got)
		}
	})
	t.Run("no remembered newer post", func(t *testing.T) {
		f := &Feed{}
		srv := newBackdateFeed(t, f)
		srv.set("/feed", rssOf(postAt("a", now.Add(-time.Hour)), postAt("c", now.Add(-72*time.Hour))))
		backdateCycle(t)
		stampHistory(t, f, today-10, "older")

		// a has left the response for a new post n; c, remembered, is older
		// than b.
		srv.set("/feed", rssOf(postAt("n", now), postAt("c", now.Add(-72*time.Hour)), postAt("b", now.Add(-48*time.Hour))))
		backdateCycle(t)
		if got := storedLinks(t, f); len(got) != 3 || !got["n"] || got["b"] {
			t.Errorf("stored %v, want a, c and n: b is beside no remembered newer post", got)
		}
	})
}
