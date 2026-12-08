package main

import (
	"context"
	"math"
	"net/http"
	"sync"
	"testing"
	"time"

	"drr/aitx"
	"drr/engine"
)

// D158: batch mode queues a ticked feed's new articles at fetch, and
// the persisted day count is shared by every process.

// useSummaryBatch installs the summary engine in batch mode against baseURL.
func useSummaryBatch(t *testing.T, baseURL string) {
	t.Helper()
	useSummaryWith(t, baseURL, func(s *summaryFlags) { s.SummaryBatch, s.SummaryBatchEvery = true, time.Hour })
}

// queuedRows is the store's unsent summary queue.
func queuedRows(t *testing.T) []engine.QueuedSummary {
	t.Helper()
	var out []engine.QueuedSummary
	if err := withDB(false, func(ctx context.Context, db *DB) error {
		var err error
		out, err = db.Tx().UnsentSummaries(ctx, math.MaxInt32)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestBatchModeQueuesInsteadOfCalling(t *testing.T) {
	db, _ := setupTestDB(t)
	allowLoopback(t)
	putTransform(t, "summary", summarizeSpec)
	api := newFakeMessages(t, summaryAnswers)
	useSummaryBatch(t, api.srv.URL)
	feeds := newAIFeeds(t)
	feeds.set("/t", rssOf(sumItem("Alpha", 1000, 10), sumItem("Short", 300, 11), sumItem("Gamma", 1000, 12)))
	ticked := &Feed{Title: "Ticked", URL: feeds.url("/t"), Summarize: true}
	seedFeed(t, db, ticked)

	runAICycle(t)

	if n := len(api.requests()); n != 0 {
		t.Errorf("the API got %d requests, want none", n)
	}
	ids := map[string]int64{}
	if err := withDB(false, func(ctx context.Context, db *DB) error {
		page, err := db.Tx().ListArticles(ctx, engine.ArticleQuery{Limit: math.MaxInt})
		for _, a := range page.Articles {
			ids[a.Link] = a.ID
			if a.Summary != "" {
				t.Errorf("%s has s %q", a.Link, a.Summary)
			}
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if len(ids) != 3 {
		t.Fatalf("stored %d articles, want 3", len(ids))
	}
	fetchedAt := articlesByFeed(t)[ticked.id]["https://e.example/Alpha"].FetchedAt
	got := map[int64]engine.QueuedSummary{}
	for _, q := range queuedRows(t) {
		got[q.ID] = q
	}
	if len(got) != 2 {
		t.Fatalf("queued %v, want the two long articles", got)
	}
	for _, w := range []string{"Alpha", "Gamma"} {
		q, ok := got[ids["https://e.example/"+w]]
		if !ok || q.Feed != int64(ticked.id) || q.QueuedAt != fetchedAt {
			t.Errorf("%s: row %+v (queued %v), want feed %d queued_at %d", w, q, ok, ticked.id, fetchedAt)
		}
	}
	if _, ok := got[ids["https://e.example/Short"]]; ok {
		t.Error("the short article is queued")
	}
}

func TestBatchModeQueuesWithoutKey(t *testing.T) {
	db, _ := setupTestDB(t)
	allowLoopback(t)
	t.Cleanup(resetSummaryProc)
	s := testSummaryFlags("")
	s.SummaryBatch, s.SummaryBatchEvery = true, time.Hour
	if err := installSummary(aiFlags{}, s); err != nil {
		t.Fatal(err)
	}
	feeds := newAIFeeds(t)
	feeds.set("/t", rssOf(sumItem("Alpha", 1000, 10)))
	seedFeed(t, db, &Feed{Title: "Ticked", URL: feeds.url("/t"), Summarize: true})
	logs := captureLogs(t)

	runAICycle(t)

	if n := len(queuedRows(t)); n != 1 {
		t.Errorf("queued %d rows, want 1", n)
	}
	if l := logLine(logs, "ticked feeds are not summarized"); l != "" {
		t.Errorf("batch mode warned: %s", l)
	}
}

func TestSummaryUsagePersistsAcrossRestart(t *testing.T) {
	setupTestDB(t)
	allowLoopback(t)
	putTransform(t, "summary", summarizeSpec)
	api := newFakeMessages(t, func(w http.ResponseWriter, _ *http.Request) {
		writeFakeJSON(w, http.StatusOK, map[string]any{
			"id": "msg_test", "type": "message", "role": "assistant", "model": "claude-haiku-5-5",
			"content":     []any{map[string]any{"type": "text", "text": answerSummary}},
			"stop_reason": "end_turn", "stop_sequence": nil,
			"usage": map[string]any{"input_tokens": 10, "output_tokens": 5},
		})
	})
	useSummaryWith(t, api.srv.URL, func(s *summaryFlags) { s.SummaryDailyTokens = 20 })
	tr, err := aitx.Parse("summary", []byte(summarizeSpec))
	if err != nil {
		t.Fatal(err)
	}
	procSummary.Rewrite(context.Background(), tr, "T", "<p>text</p>")
	if got := procSummary.Status().DayTokens; got != 15 {
		t.Fatalf("engine A counted %d, want 15", got)
	}
	syncSummaryUsage(context.Background(), procSummary)
	day, _ := procSummary.TakeUnflushed()
	if total := storedDayTokens(t, day); total != 15 {
		t.Fatalf("the store's day holds %d, want 15", total)
	}

	// A new process: a fresh engine knows only the store.
	useSummaryWith(t, api.srv.URL, func(s *summaryFlags) { s.SummaryDailyTokens = 20 })
	if got := procSummary.Status().DayTokens; got != 0 {
		t.Fatalf("a fresh engine counts %d, want 0", got)
	}
	syncSummaryUsage(context.Background(), procSummary)
	if got := procSummary.Status().DayTokens; got != 15 {
		t.Errorf("after its sync engine B counts %d, want 15", got)
	}
	if room := procSummary.Room(); room != 5 {
		t.Errorf("Room = %d, want 5", room)
	}
	syncSummaryUsage(context.Background(), nil) // a nil engine does nothing
}

// D158: concurrent syncs end with the engine's day on the store's
// total and nothing unflushed. A smoke test, also for -race: the interleaving
// dayUsageMu rules out (a SyncDay of an older total running after a newer
// one) sits between a COMMIT and the next statement, where no real condition
// can hold a caller, so it is not forced here.
func TestSummaryUsageConcurrentSyncs(t *testing.T) {
	setupTestDB(t)
	useSummaryWith(t, "http://127.0.0.1:1", nil)
	eng := procSummary
	const workers, rounds = 8, 25
	var wg sync.WaitGroup
	for range workers {
		wg.Go(func() {
			for range rounds {
				eng.CountEstimate(1)
				syncSummaryUsage(context.Background(), eng)
			}
		})
	}
	wg.Wait()
	day, n := eng.TakeUnflushed()
	if n != 0 {
		t.Fatalf("%d tokens left unflushed", n)
	}
	if stored, got := storedDayTokens(t, day), eng.Status().DayTokens; stored != workers*rounds || got != stored {
		t.Errorf("stored %d, engine %d; want %d each", stored, got, workers*rounds)
	}
}

// storedDayTokens is the store's total for day, read without adding to it.
func storedDayTokens(t *testing.T, day int64) int64 {
	t.Helper()
	var total int64
	if err := withDB(true, func(ctx context.Context, db *DB) error {
		var err error
		total, err = db.Tx().AddDayTokens(ctx, "summary", day, 0)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return total
}

func TestSummaryBatchEveryMinimum(t *testing.T) {
	t.Cleanup(resetSummaryProc)
	s := testSummaryFlags("")
	s.SummaryBatch, s.SummaryBatchEvery = true, 30*time.Second
	if err := installSummary(testAIFlags(t, ""), s); err == nil {
		t.Error("30s with a key: want an error")
	}
	if err := installSummary(aiFlags{}, s); err == nil {
		t.Error("30s without a key: want an error")
	}
	s.SummaryBatchEvery = time.Minute
	if err := installSummary(aiFlags{}, s); err != nil {
		t.Errorf("1m: %v", err)
	}
}

// todayDay is the UTC day the engine counts in.
func todayDay() int64 { return time.Now().UTC().Unix() / 86400 }

// A live-mode cycle that summarizes leaves its tokens in the store
// (runFetch's sync) and queues nothing.
func TestLiveCycleSavesSummaryUsage(t *testing.T) {
	db, _ := setupTestDB(t)
	allowLoopback(t)
	putTransform(t, "summary", summarizeSpec)
	api := newFakeMessages(t, summaryAnswers)
	useSummaryWith(t, api.srv.URL, nil)
	feeds := newAIFeeds(t)
	feeds.set("/t", rssOf(sumItem("Alpha", 1000, 10)))
	seedFeed(t, db, &Feed{Title: "Ticked", URL: feeds.url("/t"), Summarize: true})

	runAICycle(t)

	if len(api.requests()) != 1 {
		t.Fatalf("the API got %d calls, want 1", len(api.requests()))
	}
	spent := procSummary.Status().DayTokens
	if spent == 0 {
		t.Fatal("the engine counted no tokens")
	}
	if got := storedDayTokens(t, todayDay()); got != spent {
		t.Errorf("the store's day holds %d, want the engine's %d", got, spent)
	}
	if n := len(queuedRows(t)); n != 0 {
		t.Errorf("live mode queued %d rows", n)
	}
}

// A preview that summarizes saves its tokens, and one in a process whose store
// is already at the cap makes no call (the batch-summaries design §5.6).
func TestPreviewSyncsSummaryUsage(t *testing.T) {
	setupTestDB(t)
	allowLoopback(t)
	putTransform(t, "summary", summarizeSpec)
	api := newFakeMessages(t, summaryAnswers)
	useSummaryWith(t, api.srv.URL, func(s *summaryFlags) { s.SummaryDailyTokens = 5000 })
	feeds := newAIFeeds(t)
	feeds.set("/a", rssOf(sumItem("Alpha", 1000, 10)))

	page, err := previewPageOf(ctx, "default", nil, "", nil, feeds.url("/a"), true, 0)
	if err != nil || page.Items[0].Summary != storedSummary {
		t.Fatalf("preview: err %v, page %+v", err, page)
	}
	spent := procSummary.Status().DayTokens
	if got := storedDayTokens(t, todayDay()); spent == 0 || got != spent {
		t.Errorf("the store's day holds %d, want the engine's %d", got, spent)
	}

	// A fresh process whose store is at the cap.
	if err := withDB(true, func(ctx context.Context, db *DB) error {
		_, err := db.Tx().AddDayTokens(ctx, "summary", todayDay(), 5000)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	useSummaryWith(t, api.srv.URL, func(s *summaryFlags) { s.SummaryDailyTokens = 5000 })
	before := len(api.requests())
	page, err = previewPageOf(ctx, "default", nil, "", nil, feeds.url("/a"), true, 0)
	if err != nil || page.Items[0].Summary != "" || len(api.requests()) != before {
		t.Errorf("preview at the stored cap: err %v, summary %q, %d new calls; want none", err, page.Items[0].Summary, len(api.requests())-before)
	}
}

func TestInstallSummaryMinCharsWithoutKey(t *testing.T) {
	t.Cleanup(resetSummaryProc)
	s := testSummaryFlags("")
	s.SummaryBatch, s.SummaryMinChars = true, -1
	if err := installSummary(aiFlags{}, s); err == nil {
		t.Error("negative summary-min-chars without a key: want an error")
	}
}
