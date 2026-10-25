package main

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"drr/engine"
	"drr/internal/jsonx"
)

// TestOverview asserts the one snapshot endpoint hands the webui the whole store
// in a single request — feeds (UI-projected), the derived tags, recipes, gen and
// scalars — so every read-tab needs one store read.
func TestOverview(t *testing.T) {
	db, _ := setupTestDB(t)
	beta := &Feed{Title: "Beta", URL: "https://b.example/feed", Tag: "news", FetchError: "boom", FailStreak: 4}
	seedFeed(t, db, beta)
	seedFeed(t, db, &Feed{Title: "Alpha", URL: "https://a.example/feed"}) // untagged
	putArticles(t,
		&Item{Feed: beta, Title: "b0", Content: "c"},
		&Item{Feed: beta, Title: "b1", Content: "c"},
		&Item{Feed: beta, Title: "b2", Content: "c"})

	rec := doReq(t, newMux(), "GET", "/api/overview", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (%s)", rec.Code, rec.Body)
	}
	var got overviewView
	if err := jsonx.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}

	// Feeds: both present, sorted case-insensitively by title, with the UI-shape
	// id + friendly error (not the wire `ferr`).
	if len(got.Feeds) != 2 || got.Feeds[0].Title != "Alpha" || got.Feeds[1].Title != "Beta" {
		t.Fatalf("feeds = %+v, want [Alpha, Beta]", got.Feeds)
	}
	if got.Feeds[1].Error != "boom" || got.Feeds[1].FailStreak != 4 {
		t.Fatalf("feed health fields missing: %+v", got.Feeds[1])
	}
	// Tags: the news bucket counts its one feed; the untagged bucket exists too.
	var news *tagCount
	for i := range got.Tags {
		if got.Tags[i].Tag == "news" {
			news = &got.Tags[i]
		}
	}
	if news == nil || news.Feeds != 1 || news.Articles != 3 {
		t.Fatalf("news tag wrong: %+v (all: %+v)", news, got.Tags)
	}
	// Recipes: the seeded store always carries the reserved default recipe.
	if _, ok := got.Recipes[defaultRecipeName]; !ok {
		t.Fatalf("recipes missing %q: %+v", defaultRecipeName, got.Recipes)
	}
	// D26: the store counters are gen, last_id and total. Three articles were
	// stored, so ids 0..2 exist; the feed row carries its own total and its
	// ★ Saved count. srr's m/total_art, syndication slots and CDN URL are gone.
	if got.Gen <= 0 || got.LastID != 2 || got.Total != 3 {
		t.Fatalf("gen=%d last_id=%d total=%d, want gen>0, last_id 2, total 3", got.Gen, got.LastID, got.Total)
	}
	if got.Feeds[1].Total != 3 || got.Feeds[1].Saved != 0 {
		t.Fatalf("Beta row total=%d saved=%d, want 3/0", got.Feeds[1].Total, got.Feeds[1].Saved)
	}
	var raw map[string]any
	if err := jsonx.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
		t.Fatalf("decode raw: %v", err)
	}
	for _, gone := range []string{"out", "cdn_url", "m", "total_art"} {
		if _, ok := raw[gone]; ok {
			t.Errorf("overview still carries %q", gone)
		}
	}
	row := raw["feeds"].([]any)[1].(map[string]any)
	for _, want := range []string{"total", "saved"} {
		if _, ok := row[want]; !ok {
			t.Errorf("feed row lacks %q: %v", want, row)
		}
	}
	for _, gone := range []string{"total_art", "expired"} {
		if _, ok := row[gone]; ok {
			t.Errorf("feed row still carries %q: %v", gone, row)
		}
	}
	// gen moves on a commit that changes what it counts: renaming a feed.
	editFeed(t, beta.id, func(ch *Feed) { ch.Title = "Beta renamed" })
	var after overviewView
	if err := jsonx.Unmarshal(doReq(t, newMux(), "GET", "/api/overview", "").Body.Bytes(), &after); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if after.Gen <= got.Gen {
		t.Fatalf("gen %d → %d across a feed rename, want it to increase", got.Gen, after.Gen)
	}
	// Version: the running binary's version rides the snapshot so the webui can
	// label itself ("development" here; release ldflags set the real tag).
	if got.Version != "development" {
		t.Fatalf("version = %q, want %q", got.Version, "development")
	}
}

// TestOverviewTagCountsAreLive pins the overview tag buckets to the stored
// article counts (Σ feeds.total over the tag's feeds).
func TestOverviewTagCountsAreLive(t *testing.T) {
	db, _ := setupTestDB(t)
	a := &Feed{Title: "A", URL: "https://a.example/f", Tag: "news"}
	b := &Feed{Title: "B", URL: "https://b.example/f", Tag: "news"}
	seedFeed(t, db, a)
	seedFeed(t, db, b)
	putArticles(t,
		&Item{Feed: a, Title: "a0", Content: "c"}, &Item{Feed: a, Title: "a1", Content: "c"},
		&Item{Feed: a, Title: "a2", Content: "c"}, &Item{Feed: a, Title: "a3", Content: "c"},
		&Item{Feed: b, Title: "b0", Content: "c"}, &Item{Feed: b, Title: "b1", Content: "c"})

	rec := doReq(t, newMux(), "GET", "/api/overview", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d (%s)", rec.Code, rec.Body)
	}
	var ov overviewView
	if err := jsonx.Unmarshal(rec.Body.Bytes(), &ov); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(ov.Tags) != 1 || ov.Tags[0].Feeds != 2 || ov.Tags[0].Articles != 6 {
		t.Fatalf("tags = %+v, want one news bucket: 2 feeds, 6 articles", ov.Tags)
	}
}

// TestOverviewCarriesStoreDedupDefault pins the overview to the *effective*
// store-wide dedup default (the built-in when unset, else the stored value) so
// the Tools tab can render and edit it without knowing the built-in constant.
func TestOverviewCarriesStoreDedupDefault(t *testing.T) {
	setupTestDB(t)

	rec := doReq(t, newMux(), "GET", "/api/overview", "")
	var got overviewView
	if err := jsonx.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if got.DedupDays != defaultDedupDays {
		t.Fatalf("dedup_days = %d, want built-in default %d when unset", got.DedupDays, defaultDedupDays)
	}

	if err := withDB(true, func(ctx context.Context, db *DB) error { return db.SetDedupDays(ctx, 7) }); err != nil {
		t.Fatalf("set dd: %v", err)
	}
	rec = doReq(t, newMux(), "GET", "/api/overview", "")
	got = overviewView{}
	if err := jsonx.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if got.DedupDays != 7 {
		t.Fatalf("dedup_days = %d, want the stored 7", got.DedupDays)
	}
}

// D140: the overview's ai block. With a key and one rewrite through the
// fake API it reports the model and today's counters; over MCP the model is
// blanked; with no key it is {"enabled":false}.
func TestOverviewAIStatus(t *testing.T) {
	db, _ := setupTestDB(t)
	allowLoopback(t)

	rec := doReq(t, newMux(), "GET", "/api/overview", "")
	if !strings.Contains(rec.Body.String(), `"ai":{"enabled":false}`) {
		t.Fatalf("ai without a key is not {\"enabled\":false}: %s", rec.Body)
	}

	putTransform(t, "deals", aiTestSpec)
	api := newFakeMessages(t, dealsAnswers)
	useAIKey(t, api.srv.URL)
	feeds := newAIFeeds(t)
	feeds.set("/a", rssOf(lampItem))
	seedFeed(t, db, &Feed{Title: "A", URL: feeds.url("/a"), Pipe: []string{"#ai name=deals", "#default"}})
	runAICycle(t)

	rec = doReq(t, newMux(), "GET", "/api/overview", "")
	var got overviewView
	if err := jsonx.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if !got.AI.Enabled || got.AI.Model != "claude-haiku-5-5" {
		t.Fatalf("ai = %+v, want enabled with the model", got.AI)
	}
	if d := got.AI.Today["deals"]; d.Calls != 1 || d.Rewritten != 1 {
		t.Fatalf("ai.today.deals = %+v, want one call, one rewrite", d)
	}
	if got.AI.Since["deals"].Calls != 1 {
		t.Fatalf("ai.since = %+v", got.AI.Since)
	}

	cs := mcpSession(t)
	var out overviewOut
	if e := callConfig(t, cs, "drr_overview", map[string]any{}, &out); e != "" {
		t.Fatal(e)
	}
	if !out.Store.AI.Enabled || out.Store.AI.Model != "" || out.Store.AI.Today["deals"].Calls != 1 {
		t.Fatalf("drr_overview ai = %+v, want enabled, no model, the counters", out.Store.AI)
	}
}

// Batch mode reports the queue, the open batches, the ledger's reservations
// and the last received batch on /api/overview and drr_overview, the model
// blanked over MCP (D158).
func TestOverviewSummaryBatch(t *testing.T) {
	x := newBatchFixture(t, nil, "alpha", "beta", "gamma", "delta", "eps")
	allowLoopback(t)
	if err := withDB(true, func(ctx context.Context, db *DB) error {
		_, err := db.Tx().RecordBatch(ctx, engine.AIBatch{ID: "msgbatch_1", Kind: "summary", SentAt: x.now.Unix(),
			Spec: "s", Reserved: 777}, x.ids[:3])
		return err
	}); err != nil {
		t.Fatal(err)
	}
	procSummary.SetReserved(777)
	x.b.last = &summaryBatchReport{At: 1700000000, Batch: "msgbatch_0", Summarized: 4, Kept: 1,
		Requeued: 2, Dropped: 1, Tokens: 900, Failed: map[string]int{"errored": 3}}
	procSummaryBatcher = x.b
	t.Cleanup(func() { procSummaryBatcher = nil })

	rec := doReq(t, newMux(), "GET", "/api/overview", "")
	body := rec.Body.String()
	for _, want := range []string{`"reserved":777`, `"batch":{"mode":"batch","queued":2,"in_batches":3,"open_batches":1,` +
		`"last":{"at":1700000000,"batch":"msgbatch_0","summarized":4,"kept":1,"failed":{"errored":3},"requeued":2,"dropped":1,"tokens":900}}`} {
		if !strings.Contains(body, want) {
			t.Fatalf("overview lacks %s: %s", want, body)
		}
	}

	cs := mcpSession(t)
	var out overviewOut
	if e := callConfig(t, cs, "drr_overview", map[string]any{}, &out); e != "" {
		t.Fatal(e)
	}
	s := out.Store.AI.Summary
	if s == nil || s.Model != "" || s.Batch == nil || s.Batch.Mode != "batch" || s.Batch.Queued != 2 ||
		s.Batch.InBatches != 3 || s.Batch.OpenBatches != 1 || s.Batch.Last == nil || s.Batch.Last.Summarized != 4 {
		t.Fatalf("drr_overview ai.summary = %+v, want the batch block and no model", s)
	}
}

// Without a key a batch-mode process still reports its queue: nothing sends
// it, and the overview says so (D158).
func TestOverviewSummaryBatchWithoutKey(t *testing.T) {
	db, _ := setupTestDB(t)
	allowLoopback(t)
	if err := installSummary(aiFlags{}, func() summaryFlags {
		s := testSummaryFlags("")
		s.SummaryBatch = true
		return s
	}()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(resetSummaryProc)
	f := &Feed{Title: "Ticked", URL: "https://e.example/feed", Summarize: true}
	seedFeed(t, db, f)
	putQueued(t, f, time.Now().UTC().Unix(), "alpha", "beta")

	rec := doReq(t, newMux(), "GET", "/api/overview", "")
	if !strings.Contains(rec.Body.String(), `"summary":{"enabled":false,"batch":{"mode":"batch","queued":2}}`) {
		t.Fatalf("ai.summary without a key: %s", rec.Body)
	}
}

// D169: the overview's feed rows carry how many articles each feed
// stored in the past seven days, by fetch time, a feed with none included;
// the echo of a feed's save does not, since listViewOf reads no store.
func TestOverviewCarriesPastWeek(t *testing.T) {
	db, _ := setupTestDB(t)
	a := &Feed{Title: "A", URL: "https://a.example/f"}
	seedFeed(t, db, a)
	quiet := &Feed{Title: "Q", URL: "https://q.example/f"}
	seedFeed(t, db, quiet)
	now := time.Now().UTC().Unix()
	putArticlesAt(t, now-8*86400, &Item{Feed: a, Title: "old", Content: "c"})
	putArticlesAt(t, now-6*86400, &Item{Feed: a, Title: "a0", Content: "c"}, &Item{Feed: a, Title: "a1", Content: "c"})
	putArticles(t, &Item{Feed: a, Title: "a2", Content: "c"})
	var ov overviewView
	if err := jsonx.Unmarshal(doReq(t, newMux(), "GET", "/api/overview", "").Body.Bytes(), &ov); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(ov.Feeds) != 2 || ov.Feeds[0].Total != 4 {
		t.Fatalf("feeds = %+v, want A with 4 articles, then Q", ov.Feeds)
	}
	for i, want := range []int{3, 0} {
		if got := ov.Feeds[i].PastWeek; got == nil || *got != want {
			t.Errorf("%s: past_week = %v, want %d", ov.Feeds[i].Title, got, want)
		}
	}
	if lv, _ := jsonx.Marshal(listViewOf(a)); strings.Contains(string(lv), `"past_week"`) {
		t.Errorf("listViewOf carries past_week: %s", lv)
	}
}
