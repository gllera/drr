package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// D156 (spec §4.7): drr preview shows the summaries a feed would get.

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
// summaries and costs no API call (R14); with summarize it does.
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
	page, err = previewPageOf(ctx, "default", nil, "", nil, feeds.url("/t"), true, 0)
	if err != nil || page.Items[0].Summary != storedSummary {
		t.Fatalf("ticked feed, flag: err %v, page %+v", err, page)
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

// POST /api/preview never summarizes (R14, R15): not for a ticked stored feed
// with a key configured, nor for a body that says "summarize":true.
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
