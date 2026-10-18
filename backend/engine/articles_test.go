package engine

import (
	"bytes"
	"log/slog"
	"slices"
	"strings"
	"testing"
)

func list(t *testing.T, s *Store, q ArticleQuery) ArticlePage {
	t.Helper()
	var p ArticlePage
	mustRead(t, s, func(tx *Tx) (err error) { p, err = tx.ListArticles(ctx, q); return err })
	return p
}

func pageIDs(p ArticlePage) []int64 {
	out := []int64{}
	for _, a := range p.Articles {
		out = append(out, a.ID)
	}
	return out
}

func cursor(p ArticlePage) int64 {
	if p.NextCursor == nil {
		return -1
	}
	return *p.NextCursor
}

// Newest first; Total counts the whole window; NextCursor is the last id iff
// the page is full and that id is above 0 (srr's rule, kept verbatim).
func TestListArticlesPagesNewestFirst(t *testing.T) {
	s := openT(t, Options{})
	feed := addFeed(t, s, "https://a.example/f")
	phase(t, s, 1000, feed, "a0", "a1", "a2", "a3", "a4") // ids 0..4
	for _, c := range []struct {
		before *int64
		limit  int
		ids    []int64
		next   int64
	}{
		{nil, 2, []int64{4, 3}, 3},
		{ptr(int64(3)), 2, []int64{2, 1}, 1},
		{ptr(int64(1)), 2, []int64{0}, -1}, // a short page has no cursor
		{ptr(int64(1)), 1, []int64{0}, -1}, // a full page ending at id 0 has none either
		{ptr(int64(0)), 5, []int64{}, -1},
		{nil, 0, []int64{}, -1},
	} {
		p := list(t, s, ArticleQuery{Before: c.before, Limit: c.limit})
		if !slices.Equal(pageIDs(p), c.ids) || cursor(p) != c.next || p.Total != 5 {
			t.Errorf("before %v limit %d: ids %v next %d total %d; want %v, %d, 5", c.before, c.limit, pageIDs(p), cursor(p), p.Total, c.ids, c.next)
		}
	}
}

// Each page row is its body's full record.
func TestListArticlesReturnsFullRecords(t *testing.T) {
	s := openT(t, Options{})
	feed := addFeed(t, s, "https://a.example/f")
	in := ArticleData{FeedID: feed, Title: "T", Link: "https://a.example/1", Content: "<p>body</p>", Published: 7, Lang: "fr"}
	appendAt(t, s, 1000, nil, in)
	in.FetchedAt = 1000
	p := list(t, s, ArticleQuery{Limit: 10})
	if len(p.Articles) != 1 || p.Articles[0].ArticleData != in || p.Articles[0].ID != 0 {
		t.Errorf("page = %+v, want %+v", p.Articles, in)
	}
}

// FeedIDs nil means every feed; an empty, non-nil list means none (a tag
// matching no feed).
func TestListArticlesFeedFilter(t *testing.T) {
	s := openT(t, Options{})
	a := addFeed(t, s, "https://a.example/a")
	b := addFeed(t, s, "https://a.example/b")
	appendAt(t, s, 1000, nil, ArticleData{FeedID: a, Title: "a"}, ArticleData{FeedID: b, Title: "b"}, ArticleData{FeedID: a, Title: "a2"})
	if p := list(t, s, ArticleQuery{Limit: 10}); p.Total != 3 {
		t.Errorf("all feeds: total %d", p.Total)
	}
	if p := list(t, s, ArticleQuery{FeedIDs: []int{b}, Limit: 10}); !slices.Equal(pageIDs(p), []int64{1}) || p.Total != 1 {
		t.Errorf("feed b: %v total %d", pageIDs(p), p.Total)
	}
	if p := list(t, s, ArticleQuery{FeedIDs: []int{}, Limit: 10}); len(p.Articles) != 0 || p.Total != 0 {
		t.Errorf("an empty feed list matched %v", pageIDs(p))
	}
}

// The window is [Since, Until) over fetched_at.
func TestListArticlesWindow(t *testing.T) {
	s := openT(t, Options{})
	feed := addFeed(t, s, "https://a.example/f")
	for _, at := range []int64{100, 200, 300} {
		appendAt(t, s, at, nil, ArticleData{FeedID: feed, Title: "t"})
	}
	p := list(t, s, ArticleQuery{Since: ptr(int64(200)), Until: ptr(int64(300)), Limit: 10})
	if !slices.Equal(pageIDs(p), []int64{1}) || p.Total != 1 {
		t.Errorf("[200, 300): %v total %d, want [1]", pageIDs(p), p.Total)
	}
	if p := list(t, s, ArticleQuery{Since: ptr(int64(200)), Limit: 10}); !slices.Equal(pageIDs(p), []int64{2, 1}) {
		t.Errorf("since 200: %v", pageIDs(p))
	}
	if p := list(t, s, ArticleQuery{Until: ptr(int64(200)), Limit: 10}); !slices.Equal(pageIDs(p), []int64{0}) {
		t.Errorf("until 200: %v", pageIDs(p))
	}
}

// The needle is a substring of the folded title; Total counts matches only.
func TestListArticlesNeedle(t *testing.T) {
	s := openT(t, Options{})
	feed := addFeed(t, s, "https://a.example/f")
	phase(t, s, 1000, feed, "Café Éclair", "nothing", "CAFETERIA news", "")
	p := list(t, s, ArticleQuery{Needle: Fold("cafe"), Limit: 1})
	if !slices.Equal(pageIDs(p), []int64{2}) || p.Total != 2 || cursor(p) != 2 {
		t.Errorf("needle cafe: %v total %d next %d; want [2], 2, 2", pageIDs(p), p.Total, cursor(p))
	}
}

func TestListArticlesOnAnEmptyStore(t *testing.T) {
	s := openT(t, Options{})
	p := list(t, s, ArticleQuery{Limit: 10})
	if p.Articles == nil || len(p.Articles) != 0 || p.Total != 0 || p.NextCursor != nil {
		t.Errorf("empty store page = %+v, want an empty non-nil list", p)
	}
}

// A page row whose body will not decode is listed from its row, with one
// warning naming the article.
func TestListArticlesListsAnUnreadableMemberFromItsRow(t *testing.T) {
	s := openT(t, Options{})
	feed := addFeed(t, s, "https://a.example/f")
	r := phase(t, s, 1000, feed, "broken")
	corruptBody(t, s, r.IDs[0])
	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelWarn})))
	t.Cleanup(func() { slog.SetDefault(prev) })
	p := list(t, s, ArticleQuery{Limit: 10})
	if n := strings.Count(logs.String(), "level=WARN"); n != 1 || !strings.Contains(logs.String(), "article=0") {
		t.Errorf("logged %d warnings, want one naming article 0:\n%s", n, logs.String())
	}
	if len(p.Articles) != 1 || p.Articles[0].Title != "broken" || p.Articles[0].FeedID != feed || p.Articles[0].Content != "" {
		t.Errorf("page = %+v, want the row's title and feed with no content", p.Articles)
	}
}
