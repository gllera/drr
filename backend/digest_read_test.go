package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"drr/engine"
)

// D167: a #digest edition's member records its window, "dw", the ids
// of every article its batch was sent with (the spec's Arts, linked by the
// edition or not), so the reader can mark them read in one action. The ids
// ride the feed's per-run carrier (digestDone) to its write session, which
// gives them to the edition's item, found by its GUID after the pipe: they
// never cross the external wire, so no step can drop or forge them.

// memberJSON is article id's stored member, inflated: the raw JSON the
// reader's GET /api/article/{id} answers.
func memberJSON(t *testing.T, id int64) string {
	t.Helper()
	var raw []byte
	if err := withDB(false, func(ctx context.Context, db *DB) error {
		body, loc, err := db.Tx().Body(ctx, id)
		if err != nil {
			return err
		}
		if loc != engine.Found {
			t.Fatalf("article %d: no body (%v)", id, loc)
		}
		raw, err = engine.MemberJSON(body)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// editionIDs is the ids of f's stored articles, ascending.
func editionIDs(t *testing.T, f *Feed) []int64 {
	t.Helper()
	var ids []int64
	if err := withDB(false, func(ctx context.Context, db *DB) error {
		page, err := db.Tx().ListArticles(ctx, engine.ArticleQuery{FeedIDs: []int{f.id}, Limit: 1000})
		for _, a := range page.Articles {
			ids = append(ids, a.ID)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	slices.Sort(ids)
	return ids
}

// The edition's member carries dw = every id of the window it was sent with,
// in the window's order, though the answer cites only one of them; the
// articles of the window, and every other article, carry none.
func TestDigestEditionRecordsItsWindow(t *testing.T) {
	x := newDigestFixture(t)
	dg, ids := x.sent(t)
	window := specOf(t, openDigestBatches(t)[0]).ids()
	if !slices.Equal(window, ids) {
		t.Fatalf("the sent window %v, want the spanish articles %v", window, ids)
	}
	x.end("msgbatch_1", digestSucceeded(t, dg, digestAnswer(t, 2), 1000, 200)) // cites Beta alone
	x.clock(8 * time.Hour)
	x.cycle(t, dg)

	eds := editionsOf(t, dg)
	if len(eds) != 1 {
		t.Fatalf("%d editions, want 1", len(eds))
	}
	if !slices.Equal(eds[0].DigestWindow, window) {
		t.Errorf("the edition's dw %v, want the whole window %v", eds[0].DigestWindow, window)
	}
	if linksTo(eds[0].Content, ids[0]) {
		t.Fatalf("the edition links %d: the test wants an uncited window article", ids[0])
	}
	ed := editionIDs(t, dg)[0]
	if raw := memberJSON(t, ed); !strings.Contains(raw, `"dw":[`+strconv.FormatInt(ids[0], 10)+","+strconv.FormatInt(ids[1], 10)+"]") {
		t.Errorf("the edition's member %s lacks its dw", raw)
	}
	for _, a := range storedArticles(t) {
		if a.FeedID != dg.id && a.DigestWindow != nil {
			t.Errorf("article %q of feed %d has dw %v", a.Title, a.FeedID, a.DigestWindow)
		}
	}
	for _, id := range ids {
		if raw := memberJSON(t, id); strings.Contains(raw, `"dw"`) {
			t.Errorf("window article %d's member %s has a dw key", id, raw)
		}
	}
	assertStoreClean(t)
}

// The digest feed's pipe may run an external step (srr-tts, in production),
// which reads the item as JSON and answers with its own: the ids are not on
// that wire, so the step's rewrite of the item keeps them, and the edition
// stores both the step's change and the window.
func TestDigestWindowSurvivesExternalStep(t *testing.T) {
	x := newDigestFixture(t)
	step := `sed 's/"title":"/"title":"Leído: /'`
	dg, ids := x.sent(t, step, "#default")
	x.end("msgbatch_1", digestSucceeded(t, dg, digestAnswer(t, 1, 2), 1000, 200))
	x.clock(8 * time.Hour)
	x.cycle(t, dg)

	eds := editionsOf(t, dg)
	if len(eds) != 1 {
		t.Fatalf("%d editions, want 1 (error %q)", len(eds), liveFeed(t, dg).FetchError)
	}
	if want := "Leído: Digest — " + x.day(0); eds[0].Title != want {
		t.Errorf("the edition's title %q, want %q: the external step did not run", eds[0].Title, want)
	}
	if !slices.Equal(eds[0].DigestWindow, ids) {
		t.Errorf("the edition's dw %v after the external step, want %v", eds[0].DigestWindow, ids)
	}
}

// No pipe step can give an article a window: an external step that answers
// with a "dw" member of its own is read into the item, which has no such
// field, so a feed's article is stored without one.
func TestPipeCannotForgeDigestWindow(t *testing.T) {
	db, _ := setupTestDB(t)
	allowLoopback(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/rss+xml")
		_, _ = w.Write([]byte(rssDoc(rssItem{title: "Forged", pub: time.Now().Add(-time.Hour).Unix()})))
	}))
	t.Cleanup(srv.Close)
	f := &Feed{Title: "Plain", URL: srv.URL, Pipe: []string{`sed 's/^{/{"dw":[1,2],/'`, "#default"}}
	seedFeed(t, db, f)
	if _, err := (&FetchCmd{}).runFetch(ctx, newFetchClient(2), nil); err != nil {
		t.Fatalf("fetch cycle: %v", err)
	}
	ids := editionIDs(t, f)
	if len(ids) != 1 {
		t.Fatalf("%d articles stored, want 1 (error %q)", len(ids), liveFeed(t, f).FetchError)
	}
	if raw := memberJSON(t, ids[0]); strings.Contains(raw, `"dw"`) {
		t.Errorf("the article's member %s has a dw key", raw)
	}
}
