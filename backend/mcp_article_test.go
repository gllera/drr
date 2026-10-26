package main

import (
	"compress/gzip"
	"context"
	"drr/engine"
	"errors"
	"io"
	"io/fs"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"drr/internal/jsonx"
)

// drr_get_article (D93): plain text or stored HTML, whole-rune truncation, a
// budget stop, the max_chars bounds, a missing or expired id, an empty store,
// and the tool over the wire.

// articleTestStore seeds one feed and the given articles (ids 0..n-1).
func articleTestStore(t *testing.T, items ...Item) *Feed {
	t.Helper()
	db, _ := setupTestDB(t)
	stubPassthroughResolve()
	f := &Feed{Title: "News feed", URL: "https://n.example/f", Tag: "news"}
	seedFeed(t, db, f)
	ptrs := make([]*Item, len(items))
	for i := range items {
		it := items[i]
		it.Feed = f
		ptrs[i] = &it
	}
	putArticles(t, ptrs...)
	return f
}

func TestMCPGetArticle(t *testing.T) {
	f := articleTestStore(t, Item{
		Title:     "Hello",
		Link:      "https://a.example/1",
		Content:   `<p>One <a href="https://example.com/x">link</a></p><p>Two</p>`,
		Published: 1700000000,
		Lang:      "en",
	})

	t.Run("text by default, id 0", func(t *testing.T) {
		_, out, err := mcpGetArticle(ctx, nil, getArticleIn{ID: 0})
		if err != nil {
			t.Fatalf("mcpGetArticle: %v", err)
		}
		if out.ID != 0 || out.FeedID != f.id || out.FeedTitle != "News feed" || out.Title != "Hello" ||
			out.Link != "https://a.example/1" || out.Published != 1700000000 || out.Lang != "en" || out.FetchedAt == 0 {
			t.Errorf("metadata = %+v", out)
		}
		if want := "One link (https://example.com/x)\n\nTwo"; out.Content != want || out.Truncated {
			t.Errorf("content = %q truncated=%v, want %q", out.Content, out.Truncated, want)
		}
	})
	t.Run("html", func(t *testing.T) {
		_, out, err := mcpGetArticle(ctx, nil, getArticleIn{ID: 0, Format: "html"})
		if err != nil {
			t.Fatalf("mcpGetArticle: %v", err)
		}
		if !strings.HasPrefix(out.Content, "<p>One <a href=") {
			t.Errorf("content = %q, want the stored HTML", out.Content)
		}
	})
	t.Run("bad format", func(t *testing.T) {
		_, _, err := mcpGetArticle(ctx, nil, getArticleIn{ID: 0, Format: "pdf"})
		if err == nil || !strings.Contains(err.Error(), "format") {
			t.Errorf("err = %v, want a format error", err)
		}
	})
	t.Run("never marks read", func(t *testing.T) {
		unread := func() int {
			var n int
			if err := withDB(false, func(ctx context.Context, db *DB) error {
				feeds, e := db.Feeds(ctx)
				if e != nil {
					return e
				}
				n = feeds[f.id].Unread
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			return n
		}
		if before := unread(); before != 1 {
			t.Fatalf("unread before = %d, want 1", before)
		}
		for _, format := range []string{"text", "html"} {
			if _, _, err := mcpGetArticle(ctx, nil, getArticleIn{ID: 0, Format: format}); err != nil {
				t.Fatal(err)
			}
		}
		if after := unread(); after != 1 {
			t.Errorf("unread after = %d, want 1 (reading must not mark read)", after)
		}
	})
}

func TestMCPGetArticleTruncatesWholeRunes(t *testing.T) {
	articleTestStore(t, Item{Title: "t", Content: "<p>" + strings.Repeat("é世", 10) + "</p>"})
	for _, format := range []string{"text", "html"} {
		_, out, err := mcpGetArticle(ctx, nil, getArticleIn{ID: 0, Format: format, MaxChars: 5})
		if err != nil {
			t.Fatalf("%s: %v", format, err)
		}
		if !out.Truncated || !utf8.ValidString(out.Content) || utf8.RuneCountInString(out.Content) != 5 {
			t.Errorf("%s: content %q truncated=%v, want 5 whole runes", format, out.Content, out.Truncated)
		}
	}
	_, out, err := mcpGetArticle(ctx, nil, getArticleIn{ID: 0, MaxChars: 20})
	if err != nil || out.Truncated {
		t.Errorf("exact fit: truncated=%v err=%v, want neither", out.Truncated, err)
	}
}

// A body built to amplify stops the render at its budget before max_chars
// characters, and the tool still reports the cut: a pre run of spaces and
// tabs, or of carriage returns, that its line end trims. (Links no longer
// nest, D111, so their text is never copied twice.)
func TestMCPGetArticleReportsABudgetStop(t *testing.T) {
	articleTestStore(t,
		Item{Title: "spaces and tabs", Content: "<pre>x" + strings.Repeat(" \t", 100000) + "y\n" + strings.Repeat("real text ", 5000) + "</pre>"},
		Item{Title: "carriage returns", Content: "<pre>x" + strings.Repeat("&#13;", 200000) + "\n" + strings.Repeat("real text ", 5000) + "</pre>"},
	)
	for _, id := range []int64{0, 1} {
		_, out, err := mcpGetArticle(ctx, nil, getArticleIn{ID: id})
		if err != nil {
			t.Fatalf("article %d: %v", id, err)
		}
		if n := utf8.RuneCountInString(out.Content); !out.Truncated || n >= mcpDefaultArticleChars {
			t.Errorf("%s: %d characters, truncated %v; want a short render reported as truncated", out.Title, n, out.Truncated)
		}
	}
}

func TestMCPGetArticleMaxCharsBounds(t *testing.T) {
	articleTestStore(t, Item{Title: "t", Content: "x"})
	_, _, err := mcpGetArticle(ctx, nil, getArticleIn{ID: 0, MaxChars: mcpMaxArticleChars + 1})
	if err == nil || !strings.Contains(err.Error(), "max_chars") {
		t.Errorf("err = %v, want a max_chars refusal", err)
	}
	if _, _, err := mcpGetArticle(ctx, nil, getArticleIn{ID: 0, MaxChars: mcpMaxArticleChars}); err != nil {
		t.Errorf("at the cap: %v", err)
	}
	_, _, err = mcpGetArticle(ctx, nil, getArticleIn{ID: 0, MaxChars: -1})
	if err == nil {
		t.Error("negative max_chars accepted")
	}
}

// The not-found answers keep their text and match fs.ErrNotExist, so
// mcpToolErr passes them through unlogged (D113).
func TestMCPGetArticleMissingAndExpired(t *testing.T) {
	db, _ := setupTestDB(t)
	logs := captureSlog(t)
	stubPassthroughResolve()
	keep := &Feed{Title: "Keep", URL: "https://k.example/f"}
	gone := &Feed{Title: "Gone", URL: "https://g.example/f"}
	seedFeed(t, db, keep)
	seedFeed(t, db, gone)
	putArticles(t, &Item{Feed: gone, Title: "old", Content: "x"}, &Item{Feed: keep, Title: "new", Content: "y"})

	if _, _, err := mcpGetArticle(ctx, nil, getArticleIn{ID: 99}); err == nil || err.Error() != "no article has this id" {
		t.Errorf("above newest: err = %v, want %q", err, "no article has this id")
	}
	if _, _, err := mcpGetArticle(ctx, nil, getArticleIn{ID: -1}); err == nil || err.Error() != "no article has this id" {
		t.Errorf("negative: err = %v, want %q", err, "no article has this id")
	}
	// Deleting a feed removes its article rows; the id allocator never goes back.
	if err := db.RemoveFeed(ctx, gone.id); err != nil {
		t.Fatalf("RemoveFeed: %v", err)
	}
	_, _, err := mcpGetArticle(ctx, nil, getArticleIn{ID: 0})
	if err == nil || err.Error() != "article 0 has expired" {
		t.Errorf("expired: err = %v, want %q", err, "article 0 has expired")
	}
	if !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("expired: err = %v does not match fs.ErrNotExist", err)
	}
	if _, out, err := mcpGetArticle(ctx, nil, getArticleIn{ID: 1}); err != nil || out.Title != "new" {
		t.Errorf("survivor: %+v, %v", out, err)
	}
	if logs.Len() != 0 {
		t.Errorf("a not-found answer was logged: %q", logs.String())
	}
}

func TestMCPGetArticleEmptyStore(t *testing.T) {
	setupTestDB(t)
	_, _, err := mcpGetArticle(ctx, nil, getArticleIn{ID: 0})
	if err == nil || err.Error() != "no article has this id" {
		t.Errorf("err = %v, want %q", err, "no article has this id")
	}
}

func TestMCPGetArticleOverTheWire(t *testing.T) {
	articleTestStore(t, Item{Title: "Wire", Content: "<p>hi</p>"})
	cs := mcpSessionWith(t, addArticleTools)

	tools, err := cs.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	if len(tools.Tools) != 1 || tools.Tools[0].Name != "drr_get_article" {
		t.Fatalf("tools = %+v, want exactly drr_get_article", tools.Tools)
	}
	a := tools.Tools[0].Annotations
	if a == nil || !a.ReadOnlyHint || !a.IdempotentHint || a.DestructiveHint == nil || *a.DestructiveHint ||
		a.OpenWorldHint == nil || *a.OpenWorldHint {
		t.Errorf("annotations = %+v, want read-only, idempotent, non-destructive, closed-world", a)
	}

	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "drr_get_article", Arguments: map[string]any{"id": 0}})
	if err != nil || res.IsError {
		t.Fatalf("CallTool: %v, %s", err, rawJSON(t, res.Content))
	}
	var out getArticleOut
	if err := jsonx.Unmarshal([]byte(rawJSON(t, res.StructuredContent)), &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if out.Title != "Wire" || out.Content != "hi" || out.ID != 0 {
		t.Errorf("out = %+v", out)
	}

	res, err = cs.CallTool(ctx, &mcp.CallToolParams{Name: "drr_get_article", Arguments: map[string]any{"id": 7}})
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	if !res.IsError || !strings.Contains(rawJSON(t, res.Content), "no article has this id") {
		t.Errorf("missing id: is_error=%v %s", res.IsError, rawJSON(t, res.Content))
	}
}

// putSummarized stores one article carrying a summary card (D156).
func putSummarized(t *testing.T, f *Feed, content, summary string) {
	t.Helper()
	err := withDB(true, func(ctx context.Context, db *DB) error {
		it := Item{Feed: f, Title: "T", Link: "l", Content: content}
		ad := it.articleData(time.Now().UTC().Unix())
		ad.Summary = summary
		p, err := engine.Prepare(ad, gzip.NewWriter(io.Discard))
		if err != nil {
			return err
		}
		_, err = db.Tx().Append(ctx, ad.FetchedAt, []*engine.Prepared{p}, nil)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

// TestGetArticleSummary pins drr_get_article's summary field (D156).
func TestGetArticleSummary(t *testing.T) {
	db, _ := setupTestDB(t)
	stubPassthroughResolve()
	f := &Feed{Title: "F", URL: "https://n.example/f", Tag: "news"}
	seedFeed(t, db, f)
	putSummarized(t, f, `<p>Body</p>`, `<p>Short <b>card</b></p>`)
	putArticles(t, &Item{Feed: f, Title: "Plain", Content: `<p>Body</p>`, Link: "l2"})

	_, out, err := mcpGetArticle(ctx, nil, getArticleIn{ID: 0})
	if err != nil || out.Summary != "Short card" || out.Content != "Body" {
		t.Errorf("text: %+v %v", out, err)
	}
	_, out, err = mcpGetArticle(ctx, nil, getArticleIn{ID: 0, Format: "html"})
	if err != nil || out.Summary != `<p>Short <b>card</b></p>` {
		t.Errorf("html: %+v %v", out, err)
	}
	_, out, err = mcpGetArticle(ctx, nil, getArticleIn{ID: 0, MaxChars: 5})
	if err != nil || out.Summary != "Short" || !out.Truncated {
		t.Errorf("cut: %+v %v", out, err)
	}
	_, out, err = mcpGetArticle(ctx, nil, getArticleIn{ID: 1})
	if err != nil || out.Summary != "" {
		t.Errorf("absent: %+v %v", out, err)
	}
	b, _ := jsonx.Marshal(out)
	if strings.Contains(string(b), `"summary"`) {
		t.Errorf("summary key present without a summary: %s", b)
	}
}

// D172: the stored page error is the article's page_error; an article
// without one leaves the key out.
func TestGetArticlePageError(t *testing.T) {
	articleTestStore(t,
		Item{Title: "Blocked", Content: "<p>Feed text</p>", PageError: "HTTP 403"},
		Item{Title: "Fine", Content: "<p>Page text</p>"},
	)
	for _, tc := range []struct {
		id   int64
		want string
	}{{0, "HTTP 403"}, {1, ""}} {
		_, out, err := mcpGetArticle(ctx, nil, getArticleIn{ID: tc.id})
		if err != nil {
			t.Fatal(err)
		}
		if out.PageError != tc.want {
			t.Errorf("article %d: page_error = %q, want %q", tc.id, out.PageError, tc.want)
		}
		b, _ := jsonx.Marshal(out)
		if has := strings.Contains(string(b), `"page_error"`); has != (tc.want != "") {
			t.Errorf("article %d: page_error key present = %v in %s", tc.id, has, b)
		}
	}
}
