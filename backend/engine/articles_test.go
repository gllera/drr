package engine

import (
	"bytes"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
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

// bruteList is ListArticles' contract evaluated over every row (articleRows):
// the feed set and the [Since, Until) window on the row's fetched_at, the
// folded-title needle, Total over the whole window, the page below Before
// newest first up to Limit, and the NextCursor rule.
func bruteList(rows []articleRow, q ArticleQuery) (ids []int64, total int, next int64) {
	ids, next = []int64{}, -1
	for i := len(rows) - 1; i >= 0; i-- {
		r := rows[i]
		if q.FeedIDs != nil && !slices.Contains(q.FeedIDs, r.Feed) ||
			q.Since != nil && r.FetchedAt < *q.Since || q.Until != nil && r.FetchedAt >= *q.Until ||
			q.Needle != "" && !strings.Contains(Fold(r.Title.String), q.Needle) {
			continue
		}
		total++
		if (q.Before == nil || r.ID < *q.Before) && len(ids) < q.Limit {
			ids = append(ids, r.ID)
		}
	}
	if n := len(ids); n > 0 && n == q.Limit && ids[n-1] > 0 {
		next = ids[n-1]
	}
	return ids, total, next
}

// checkAgainstBrute runs every combination of the given filters through
// ListArticles and compares each page with bruteList over the same rows.
func checkAgainstBrute(t *testing.T, s *Store, feedSets [][]int, bounds, befores []*int64) {
	t.Helper()
	rows := articleRows(t, s)
	for _, feeds := range feedSets {
		for _, since := range bounds {
			for _, until := range bounds {
				for _, before := range befores {
					for _, limit := range []int{0, 1, 3, 1000} {
						for _, needle := range []string{"", Fold("x")} {
							q := ArticleQuery{FeedIDs: feeds, Since: since, Until: until, Before: before, Limit: limit, Needle: needle}
							wantIDs, wantTotal, wantNext := bruteList(rows, q)
							p := list(t, s, q)
							if !slices.Equal(pageIDs(p), wantIDs) || p.Total != wantTotal || cursor(p) != wantNext {
								t.Errorf("feeds %v since %v until %v before %v limit %d needle %q: ids %v total %d next %d; want %v, %d, %d",
									feeds, deref(since), deref(until), deref(before), limit, needle,
									pageIDs(p), p.Total, cursor(p), wantIDs, wantTotal, wantNext)
							}
						}
					}
				}
			}
		}
	}
}

// deref prints an optional bound: "-" for none.
func deref(p *int64) string {
	if p == nil {
		return "-"
	}
	return strconv.FormatInt(*p, 10)
}

// The window, the feed set and the cursor together, every shape the
// statements are built from: Total and the page equal a brute-force filter
// over the rows (D76). A feed listed twice (-i 3 -g with 3's tag) counts its
// articles once.
func TestListArticlesWindowWithCursorAndFeeds(t *testing.T) {
	s := openT(t, Options{})
	a := addFeed(t, s, "https://a.example/a")
	b := addFeed(t, s, "https://a.example/b")
	c := addFeed(t, s, "https://a.example/c")
	for i, at := range []int64{100, 200, 300, 400, 500} {
		phase(t, s, at, []int{a, b, c}[i%3], "x one", "two")
		phase(t, s, at, []int{b, c, a}[i%3], "three x", "four", "X five")
	}
	if p := list(t, s, ArticleQuery{FeedIDs: []int{a, c}, Since: ptr(int64(200)), Until: ptr(int64(500)), Before: ptr(int64(17)), Limit: 3}); !slices.Equal(pageIDs(p), []int64{16, 15, 14}) || p.Total != 10 || cursor(p) != 14 {
		t.Errorf("feeds a, c over [200, 500) below 17: ids %v total %d next %d; want [16 15 14], 10, 14", pageIDs(p), p.Total, cursor(p))
	}
	checkAgainstBrute(t, s, [][]int{nil, {}, {b}, {a, c}, {c, a, c}, {a, b, c, 99}},
		[]*int64{nil, ptr(int64(0)), ptr(int64(200)), ptr(int64(350)), ptr(int64(500)), ptr(int64(600))},
		[]*int64{nil, ptr(int64(0)), ptr(int64(1)), ptr(int64(13)), ptr(int64(1000))})
}

// Review focus 1: fetched_at is non-decreasing in id (D1), but an imported
// store may dip. A window is evaluated on fetched_at itself, never as an id
// range, so it returns exactly the rows whose fetched_at lies in it.
func TestListArticlesExactUnderAFetchedAtDip(t *testing.T) {
	s := openT(t, Options{})
	a := addFeed(t, s, "https://a.example/a")
	b := addFeed(t, s, "https://a.example/b")
	phase(t, s, 100, a, "a0", "a1 x") // ids 0, 1
	phase(t, s, 200, b, "b2", "b3 x") // ids 2, 3
	phase(t, s, 300, a, "a4", "x a5") // ids 4, 5
	phase(t, s, 400, b, "b6 x", "b7") // ids 6, 7
	// The dips: id 5 falls below every earlier id, id 1 rises above every
	// later one, id 6 falls between ids 0's and 2's.
	exec(t, s, `UPDATE articles SET fetched_at = 50 WHERE id = 5`)
	exec(t, s, `UPDATE articles SET fetched_at = 450 WHERE id = 1`)
	exec(t, s, `UPDATE articles SET fetched_at = 150 WHERE id = 6`)
	for _, c := range []struct {
		since, until int64
		feeds        []int
		ids          []int64
	}{
		{0, 100, nil, []int64{5}},
		{100, 200, nil, []int64{6, 0}},
		{300, 500, nil, []int64{7, 4, 1}},
		{400, 1000, []int{a}, []int64{1}},
		{0, 160, []int{b}, []int64{6}},
	} {
		p := list(t, s, ArticleQuery{FeedIDs: c.feeds, Since: &c.since, Until: &c.until, Limit: 10})
		if !slices.Equal(pageIDs(p), c.ids) || p.Total != len(c.ids) {
			t.Errorf("feeds %v [%d, %d): ids %v total %d; want %v", c.feeds, c.since, c.until, pageIDs(p), p.Total, c.ids)
		}
	}
	checkAgainstBrute(t, s, [][]int{nil, {a}, {b}},
		[]*int64{nil, ptr(int64(50)), ptr(int64(150)), ptr(int64(300)), ptr(int64(450)), ptr(int64(451))},
		[]*int64{nil, ptr(int64(2)), ptr(int64(6)), ptr(int64(7))})
}

// Every statement ListArticles can build names its access path and plans on
// it (D76): the count and the page ids read an index alone; a window ranges
// articles_feed_fetched, a feed set without a window articles_feed; only the
// unfiltered page (bounded by its LIMIT) and the unfiltered needle scan (every
// title must be read) walk the rowid tree. The page rows are one rowid read
// each. The loops cover every input that shapes a statement's text — Since,
// Until, FeedIDs nil or not, Before nil or not — so no statement goes
// unplanned.
func TestListArticlesPlans(t *testing.T) {
	s := planStore(t)
	const (
		jsonFeeds = `LIST SUBQUERY \d+`
		allFeeds  = `USING ROWID SEARCH ON TABLE feeds FOR IN-OPERATOR`
	)
	windows := []struct {
		name         string
		since, until *int64
		key          string // the articles_feed_fetched range
	}{
		{"no window", nil, nil, ""},
		{"since", ptr(int64(1003)), nil, `\(feed_id=\? AND fetched_at>\?\)`},
		{"until", nil, ptr(int64(1007)), `\(feed_id=\? AND fetched_at<\?\)`},
		{"since and until", ptr(int64(1003)), ptr(int64(1007)), `\(feed_id=\? AND fetched_at>\? AND fetched_at<\?\)`},
	}
	var rows []planRow
	for _, w := range windows {
		for _, feeds := range [][]int{nil, {1, 2}} {
			for _, before := range []*int64{nil, ptr(int64(150))} {
				q := ArticleQuery{FeedIDs: feeds, Since: w.since, Until: w.until, Before: before, Limit: 7, Needle: "x"}
				name := fmt.Sprintf("%s, feeds %v, before %s", w.name, feeds, deref(before))
				feedLine := allFeeds
				if feeds != nil {
					feedLine = jsonFeeds
				}
				var count, ids, scan planWant
				switch {
				case w.key != "":
					count = wantPlan(`SEARCH articles USING COVERING INDEX articles_feed_fetched `+w.key, feedLine)
					ids = wantPlan(`SEARCH articles USING COVERING INDEX articles_feed_fetched `+w.key, feedLine).withTemp()
					scan = wantPlan(`SEARCH articles USING INDEX articles_feed_fetched `+w.key, feedLine).withTemp()
				case feeds != nil:
					idsKey := `\(feed_id=\?\)`
					if before != nil {
						idsKey = `\(feed_id=\? AND id<\?\)`
					}
					count = wantPlan(`SEARCH articles USING COVERING INDEX articles_feed \(feed_id=\?\)`, jsonFeeds)
					ids = wantPlan(`SEARCH articles USING COVERING INDEX articles_feed `+idsKey, jsonFeeds).withTemp()
					scan = wantPlan(`SEARCH articles USING INDEX articles_feed \(feed_id=\?\)`, jsonFeeds).withTemp()
				default:
					count = wantPlan(`SCAN articles USING COVERING INDEX articles_id_feed`)
					ids = wantPlan(`SCAN articles USING COVERING INDEX articles_id_feed`)
					if before != nil {
						ids = wantPlan(`SEARCH articles USING COVERING INDEX articles_id_feed \(id<\?\)`)
					}
					scan = wantPlan(`SCAN articles`)
				}
				for _, st := range []struct {
					kind listKind
					want planWant
				}{{listCount, count}, {listIDs, ids}, {listScan, scan}} {
					sql, args := listStatement(q, st.kind)
					rows = append(rows, planRow{fmt.Sprintf("%s: %s", name, st.kind), sql, args, st.want})
				}
			}
		}
	}
	rows = append(rows, planRow{"page row read", listRowSQL, []any{5}, wantPlan(`SEARCH a USING INTEGER PRIMARY KEY \(rowid=\?\)`,
		`SEARCH b USING INTEGER PRIMARY KEY \(rowid=\?\) LEFT-JOIN`)})
	runPlanRows(t, s, rows)
}
