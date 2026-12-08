package main

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"drr/mod"
)

// D156 (the summaries design §4.7): drr preview shows the summaries a feed would get.

// --summarize on a URL that is no stored feed summarizes each long post; the
// short one costs no call. The page and the text output show the card.
func TestPreviewSummarize(t *testing.T) {
	setupTestDB(t)
	allowLoopback(t)
	putTransform(t, "summary", summarizeSpec)
	api := newFakeMessages(t, summaryAnswers)
	useSummaryWith(t, api.srv.URL, nil)
	feeds := newAIFeeds(t)
	feeds.set("/a", rssOf(sumItem("Alpha", 1000, 10), sumItem("Beta", 1000, 11), sumItem("Tiny", 50, 12)))

	page, err := previewPageOf(ctx, "default", nil, "", nil, feeds.url("/a"), true, 0)
	if err != nil {
		t.Fatal(err)
	}
	if page.SummaryOff != "" || len(page.Items) != 3 {
		t.Fatalf("page = off %q, %d items", page.SummaryOff, len(page.Items))
	}
	for _, it := range page.Items {
		want := storedSummary
		if strings.HasPrefix(it.Title, "Tiny") {
			want = ""
		}
		if it.Summary != want {
			t.Errorf("%s: summary %q, want %q", it.Title, it.Summary, want)
		}
	}
	if n := len(api.requests()); n != 2 {
		t.Errorf("the API got %d calls, want 2", n)
	}
	if body := previewBody(t, page); !strings.Contains(body, "The main fact.") {
		t.Errorf("the page lacks the summary:\n%s", body)
	}
	if text := previewText(page); !strings.Contains(text, "Alpha post\n    The main fact.\n") || strings.Contains(text, "Tiny") {
		t.Errorf("text output:\n%s", text)
	}

	// Without the flag, a URL that is no stored feed is not summarized.
	api2 := len(api.requests())
	page, err = previewPageOf(ctx, "default", nil, "", nil, feeds.url("/a"), false, 0)
	if err != nil || page.Items[0].Summary != "" || page.SummaryOff != "" || len(api.requests()) != api2 {
		t.Errorf("unflagged preview: err %v, page %+v, calls %d", err, page, len(api.requests())-api2)
	}
}

// A stored feed with Summarize ticked previewed without summarize gets no
// summaries and costs no API call (D156, previews summarize only when asked);
// with summarize it does. The summaries' INFO line names the previewed URL: a
// preview reads no stored feed to label it (D156).
func TestPreviewSummarizeStoredFeed(t *testing.T) {
	db, _ := setupTestDB(t)
	allowLoopback(t)
	putTransform(t, "summary", summarizeSpec)
	api := newFakeMessages(t, summaryAnswers)
	useSummaryWith(t, api.srv.URL, nil)
	feeds := newAIFeeds(t)
	feeds.set("/t", rssOf(sumItem("Alpha", 1000, 10)))
	seedFeed(t, db, &Feed{Title: "Ticked", URL: feeds.url("/t"), Summarize: true})

	page, err := previewPageOf(ctx, "default", nil, "", nil, feeds.url("/t"), false, 0)
	if err != nil || len(page.Items) != 1 || page.Items[0].Summary != "" || page.SummaryOff != "" || len(api.requests()) != 0 {
		t.Fatalf("ticked feed, no flag: err %v, page %+v, calls %d", err, page, len(api.requests()))
	}
	logs := captureLogs(t)
	page, err = previewPageOf(ctx, "default", nil, "", nil, feeds.url("/t"), true, 0)
	if err != nil || page.Items[0].Summary != storedSummary {
		t.Fatalf("ticked feed, flag: err %v, page %+v", err, page)
	}
	if line := logLine(logs, `msg="feed summaries"`); !strings.Contains(line, "feed="+feeds.url("/t")+" ") ||
		strings.Contains(line, "feed.id=") {
		t.Errorf("the INFO line does not name the previewed URL alone: %q", line)
	}
}

// Without a key the preview still runs and says why nothing is summarized;
// with a key but no stored transform it says that.
func TestPreviewSummarizeOff(t *testing.T) {
	setupTestDB(t)
	allowLoopback(t)
	feeds := newAIFeeds(t)
	feeds.set("/a", rssOf(sumItem("Alpha", 1000, 10)))

	page, err := previewPageOf(ctx, "default", nil, "", nil, feeds.url("/a"), true, 0)
	if err != nil || page.SummaryOff != aiOffNoKey || len(page.Items) != 1 || page.Items[0].Summary != "" {
		t.Fatalf("keyless: err %v, page %+v", err, page)
	}
	if body := previewBody(t, page); !strings.Contains(body, "Summaries are off: "+aiOffNoKey) {
		t.Errorf("page lacks the banner:\n%s", body)
	}
	if text := previewText(page); !strings.Contains(text, aiOffNoKey) {
		t.Errorf("text lacks the reason: %q", text)
	}

	api := newFakeMessages(t, func(w http.ResponseWriter, r *http.Request) { t.Error("unexpected API call") })
	useSummaryWith(t, api.srv.URL, nil)
	page, err = previewPageOf(ctx, "default", nil, "", nil, feeds.url("/a"), true, 0)
	if err != nil || !strings.Contains(page.SummaryOff, `no stored transform "summary"`) {
		t.Fatalf("no transform: err %v, page %+v", err, page)
	}
}

// D156 (stoppedBy): a preview that summarized nothing because the process's
// breaker stands says so, with the time calls resume, on the page, in the
// text output and in drr_preview_feed's summary_off; the posts are shown
// without summaries and no call is made.
func TestPreviewSummaryOffWhilePaused(t *testing.T) {
	setupTestDB(t)
	allowLoopback(t)
	putTransform(t, "summary", summarizeSpec)
	api := newFakeMessages(t, summaryAnswers)
	useSummaryWith(t, api.srv.URL, nil)
	clock := newTestClock()
	procSummaryTrip.now = clock.now
	for range summaryBreaker {
		procSummaryTrip.note(signalStruggling) // three timeouts in the fetch loop
	}
	feeds := newAIFeeds(t)
	feeds.set("/a", rssOf(sumItem("Alpha", 1000, 10), sumItem("Beta", 1000, 11)))
	const want = "paused after 3 Claude API failures or timeouts in a row until 2026-10-25T12:10:00Z"

	page, err := previewPageOf(ctx, "default", nil, "", nil, feeds.url("/a"), true, 0)
	if err != nil || len(page.Items) != 2 || page.Items[0].Summary != "" || page.SummaryOff != want {
		t.Fatalf("err %v, page %+v; want no summary and SummaryOff %q", err, page, want)
	}
	if body := previewBody(t, page); !strings.Contains(body, "Summaries are off: "+want+".") {
		t.Errorf("page lacks the banner:\n%s", body)
	}
	if text := previewText(page); !strings.Contains(text, want) {
		t.Errorf("text lacks the reason: %q", text)
	}
	_, out, err := mcpPreviewFeed(ctx, nil, previewFeedIn{URL: feeds.url("/a"), Summarize: true})
	if err != nil || out.SummaryOff != want || out.Articles[0].Summary != "" {
		t.Fatalf("drr_preview_feed: err %v, out %+v; want summary_off %q", err, out, want)
	}
	if n := len(api.requests()); n != 0 {
		t.Errorf("the API got %d calls while paused, want none", n)
	}
}

// D156 (stoppedBy): a preview that summarized nothing because the daily cap
// is reached says so; one that summarized something before the cap does
// not. Each fake answer spends 1,708 tokens, so a 1,000-token cap lets one
// call through: the first preview summarizes Alpha, the second nothing.
func TestPreviewSummaryOffAtDailyCap(t *testing.T) {
	setupTestDB(t)
	allowLoopback(t)
	putTransform(t, "summary", summarizeSpec)
	api := newFakeMessages(t, summaryAnswers)
	useSummaryWith(t, api.srv.URL, func(s *summaryFlags) { s.SummaryCalls, s.SummaryDailyTokens = 1, 1000 })
	feeds := newAIFeeds(t)
	feeds.set("/a", rssOf(sumItem("Alpha", 1000, 10), sumItem("Beta", 1000, 11)))
	const want = "the daily token cap (summary-daily-tokens) is reached until the next UTC day"

	page, err := previewPageOf(ctx, "default", nil, "", nil, feeds.url("/a"), true, 0)
	if err != nil || page.Items[0].Summary != storedSummary || page.SummaryOff != "" {
		t.Fatalf("first preview: err %v, page %+v; want Alpha summarized and no SummaryOff", err, page)
	}
	page, err = previewPageOf(ctx, "default", nil, "", nil, feeds.url("/a"), true, 0)
	if err != nil || page.Items[0].Summary != "" || page.SummaryOff != want {
		t.Fatalf("second preview: err %v, page %+v; want no summary and SummaryOff %q", err, page, want)
	}
	if body := previewBody(t, page); !strings.Contains(body, "Summaries are off: "+want+".") {
		t.Errorf("page lacks the banner:\n%s", body)
	}
	_, out, err := mcpPreviewFeed(ctx, nil, previewFeedIn{URL: feeds.url("/a"), Summarize: true})
	if err != nil || out.SummaryOff != want {
		t.Fatalf("drr_preview_feed: err %v, out %+v; want summary_off %q", err, out, want)
	}
	if n := len(api.requests()); n != 1 {
		t.Errorf("the API got %d calls, want 1", n)
	}
}

// D157 (a preview says why): a configuration error met during the
// preview itself (the first call answered 401, so the engine stopped and
// every later article failed for "config" with no request) is named on the
// page, as the engine's own error after the stopped engine's reason. A
// preview after it sees the engine stopped from the start and says the
// reason alone. One call at a time, so the first call is the only request.
func TestPreviewSummaryOffOnConfigStop(t *testing.T) {
	setupTestDB(t)
	allowLoopback(t)
	putTransform(t, "summary", summarizeSpec)
	api := newFakeMessages(t, replyAPIError(http.StatusUnauthorized, "authentication_error", "invalid x-api-key"))
	useSummaryWith(t, api.srv.URL, func(s *summaryFlags) { s.SummaryCalls = 1 })
	feeds := newAIFeeds(t)
	feeds.set("/a", rssOf(sumItem("Alpha", 1000, 10), sumItem("Beta", 1000, 11)))

	page, err := previewPageOf(ctx, "default", nil, "", nil, feeds.url("/a"), true, 0)
	if err != nil || len(page.Items) != 2 || page.Items[0].Summary != "" || page.Items[1].Summary != "" {
		t.Fatalf("err %v, page %+v; want both posts without a summary", err, page)
	}
	if !strings.HasPrefix(page.SummaryOff, aiOffStopped+": ") || !strings.Contains(page.SummaryOff, "refused the configuration") ||
		!strings.Contains(page.SummaryOff, "--summary-model") || !strings.Contains(page.SummaryOff, "401") {
		t.Errorf("SummaryOff = %q, want the stopped engine's reason and its configuration error", page.SummaryOff)
	}
	if body := previewBody(t, page); !strings.Contains(body, "Summaries are off: "+aiOffStopped+": ") {
		t.Errorf("page lacks the banner:\n%s", body)
	}
	if n := len(api.requests()); n != 1 {
		t.Errorf("the API got %d calls, want 1: the stopped engine sends nothing more", n)
	}
	_, out, err := mcpPreviewFeed(ctx, nil, previewFeedIn{URL: feeds.url("/a"), Summarize: true})
	if err != nil || out.SummaryOff != aiOffStopped || out.Articles[0].Summary != "" {
		t.Fatalf("drr_preview_feed after the stop: err %v, out %+v; want summary_off %q", err, out, aiOffStopped)
	}
}

// drr_preview_feed takes summarize and returns each article's summary.
func TestMCPPreviewFeedSummarize(t *testing.T) {
	setupTestDB(t)
	allowLoopback(t)
	putTransform(t, "summary", summarizeSpec)
	api := newFakeMessages(t, summaryAnswers)
	useSummaryWith(t, api.srv.URL, nil)
	feeds := newAIFeeds(t)
	feeds.set("/a", rssOf(sumItem("Alpha", 1000, 10)))

	_, out, err := mcpPreviewFeed(ctx, nil, previewFeedIn{URL: feeds.url("/a"), Summarize: true})
	if err != nil || len(out.Articles) != 1 || out.Articles[0].Summary != storedSummary || out.SummaryOff != "" {
		t.Fatalf("summarize: err %v, out %+v", err, out)
	}
	_, out, err = mcpPreviewFeed(ctx, nil, previewFeedIn{URL: feeds.url("/a")})
	if err != nil || out.Articles[0].Summary != "" {
		t.Fatalf("plain: err %v, out %+v", err, out)
	}
}

// drr_preview_feed summarizes only the articles it returns: limit 2 over a
// five-item feed costs two calls (D156).
func TestMCPPreviewFeedSummarizeLimit(t *testing.T) {
	setupTestDB(t)
	allowLoopback(t)
	putTransform(t, "summary", summarizeSpec)
	api := newFakeMessages(t, summaryAnswers)
	useSummaryWith(t, api.srv.URL, nil)
	feeds := newAIFeeds(t)
	feeds.set("/a", rssOf(sumItem("Alpha", 1000, 10), sumItem("Beta", 1000, 11), sumItem("Gamma", 1000, 12),
		sumItem("Delta", 1000, 13), sumItem("Epsilon", 1000, 14)))

	_, out, err := mcpPreviewFeed(ctx, nil, previewFeedIn{URL: feeds.url("/a"), Summarize: true, Limit: 2})
	if err != nil || len(out.Articles) != 2 || out.Total != 5 {
		t.Fatalf("err %v, out %+v", err, out)
	}
	for _, a := range out.Articles {
		if a.Summary != storedSummary {
			t.Errorf("%s: summary %q", a.Title, a.Summary)
		}
	}
	if n := len(api.requests()); n != 2 {
		t.Errorf("the API got %d calls, want 2", n)
	}
}

// POST /api/preview never summarizes (D156, the reader's preview never asks):
// not for a ticked stored feed with a key configured, nor for a body that says
// "summarize":true.
func TestAPIPreviewNeverSummarizes(t *testing.T) {
	db, _ := setupTestDB(t)
	allowLoopback(t)
	putTransform(t, "summary", summarizeSpec)
	api := newFakeMessages(t, summaryAnswers)
	useSummaryWith(t, api.srv.URL, nil)
	feeds := newAIFeeds(t)
	feeds.set("/t", rssOf(sumItem("Alpha", 1000, 10)))
	seedFeed(t, db, &Feed{Title: "Ticked", URL: feeds.url("/t"), Summarize: true})

	for _, extra := range []string{``, `,"summarize":true`} {
		req := httptest.NewRequest(http.MethodPost, "/api/preview", strings.NewReader(`{"url":"`+feeds.url("/t")+`"`+extra+`}`))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		handlePreview(rec, req)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "Alpha post") {
			t.Fatalf("body %q: %d %s", extra, rec.Code, rec.Body)
		}
		if strings.Contains(rec.Body.String(), "main fact") {
			t.Errorf("body %q: the preview carries a summary: %s", extra, rec.Body)
		}
	}
	if n := len(api.requests()); n != 0 {
		t.Errorf("the API got %d calls, want 0", n)
	}
}

// D172: drr_preview_feed returns the notes of the steps that fell back.
func TestPreviewFeedReturnsNotes(t *testing.T) {
	setupTestDB(t)
	allowLoopback(t)
	pages := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(pages.Close)
	feeds := newAIFeeds(t)
	feeds.set("/n", rssOf(`<item><title>Post</title><link>`+pages.URL+`/p</link><guid>`+pages.URL+`/p</guid>`+
		`<description>&lt;p&gt;Feed text&lt;/p&gt;</description></item>`))

	_, out, err := mcpPreviewFeed(ctx, nil, previewFeedIn{URL: feeds.url("/n"), Pipe: []string{"#readability", "#default"}})
	if err != nil || len(out.Articles) != 1 {
		t.Fatalf("err %v, out %+v", err, out)
	}
	want := []mod.Note{{Step: "#readability", Kind: "excerpt", Reason: "HTTP 404"}}
	if !slices.Equal(out.Articles[0].Notes, want) {
		t.Errorf("notes = %+v, want %+v", out.Articles[0].Notes, want)
	}
}
