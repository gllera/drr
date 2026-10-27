package engine

import (
	"bytes"
	"fmt"
	"log/slog"
	"reflect"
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
		{new(int64(3)), 2, []int64{2, 1}, 1},
		{new(int64(1)), 2, []int64{0}, -1}, // a short page has no cursor
		{new(int64(1)), 1, []int64{0}, -1}, // a full page ending at id 0 has none either
		{new(int64(0)), 5, []int64{}, -1},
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
	if len(p.Articles) != 1 || !reflect.DeepEqual(p.Articles[0].ArticleData, in) || p.Articles[0].ID != 0 {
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
	p := list(t, s, ArticleQuery{Since: new(int64(200)), Until: new(int64(300)), Limit: 10})
	if !slices.Equal(pageIDs(p), []int64{1}) || p.Total != 1 {
		t.Errorf("[200, 300): %v total %d, want [1]", pageIDs(p), p.Total)
	}
	if p := list(t, s, ArticleQuery{Since: new(int64(200)), Limit: 10}); !slices.Equal(pageIDs(p), []int64{2, 1}) {
		t.Errorf("since 200: %v", pageIDs(p))
	}
	if p := list(t, s, ArticleQuery{Until: new(int64(200)), Limit: 10}); !slices.Equal(pageIDs(p), []int64{0}) {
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

// markFlags marks the ids in read read and saves the ids in saved, in one
// Write.
func markFlags(t *testing.T, s *Store, read, saved []int64) {
	t.Helper()
	mustWrite(t, s, func(tx *Tx) error {
		if _, err := tx.MarkRead(ctx, read, true); err != nil {
			return err
		}
		for _, id := range saved {
			found, _, err := tx.SetSaved(ctx, id, true)
			if err != nil {
				return err
			}
			if !found {
				return fmt.Errorf("save %d: no such article", id)
			}
		}
		return nil
	})
}

// flagStore is two feeds' eight articles holding every combination of the
// read and saved flags (D93):
//
//	id  feed  fetched_at  title   read  saved
//	0   a     100         x a0          yes
//	1   a     100         a1      yes
//	2   b     100         b2      yes   yes
//	3   b     100         b3 x
//	4   a     200         a4
//	5   a     200         x a5    yes   yes
//	6   b     200         x b6    yes
//	7   b     200         b7            yes
func flagStore(t *testing.T) (s *Store, a, b int) {
	t.Helper()
	s = openT(t, Options{})
	a = addFeed(t, s, "https://a.example/a")
	b = addFeed(t, s, "https://a.example/b")
	phase(t, s, 100, a, "x a0", "a1")
	phase(t, s, 100, b, "b2", "b3 x")
	phase(t, s, 200, a, "a4", "x a5")
	phase(t, s, 200, b, "x b6", "b7")
	markFlags(t, s, []int64{1, 2, 5, 6}, []int64{0, 2, 5, 7})
	return s, a, b
}

// flagCase is one filtered listing and the page, Total and cursor it must
// give.
type flagCase struct {
	name  string
	q     ArticleQuery
	ids   []int64
	total int
	next  int64
}

// checkFlagCases lists each case and compares it, and checks every listed
// article with ok, which names a flag the filter promises.
func checkFlagCases(t *testing.T, s *Store, cases []flagCase, ok func(ListedArticle) bool) {
	t.Helper()
	for _, c := range cases {
		p := list(t, s, c.q)
		if !slices.Equal(pageIDs(p), c.ids) || p.Total != c.total || cursor(p) != c.next {
			t.Errorf("%s: ids %v total %d next %d; want %v, %d, %d", c.name, pageIDs(p), p.Total, cursor(p), c.ids, c.total, c.next)
		}
		for _, a := range p.Articles {
			if !ok(a) {
				t.Errorf("%s: article %d listed with read %v saved %v", c.name, a.ID, a.Read, a.Saved)
			}
		}
	}
}

// Unread lists only the rows with read = 0, alone and with every other
// filter; Total counts the unread matches and the cursor follows the
// filtered page (D93).
func TestListArticlesUnreadFilter(t *testing.T) {
	s, a, b := flagStore(t) // unread: 0, 3, 4, 7
	checkFlagCases(t, s, []flagCase{
		{"alone", ArticleQuery{Unread: true, Limit: 10}, []int64{7, 4, 3, 0}, 4, -1},
		{"feed a", ArticleQuery{Unread: true, FeedIDs: []int{a}, Limit: 10}, []int64{4, 0}, 2, -1},
		{"feed b", ArticleQuery{Unread: true, FeedIDs: []int{b}, Limit: 10}, []int64{7, 3}, 2, -1},
		{"an empty feed set", ArticleQuery{Unread: true, FeedIDs: []int{}, Limit: 10}, []int64{}, 0, -1},
		{"since 200", ArticleQuery{Unread: true, Since: new(int64(200)), Limit: 10}, []int64{7, 4}, 2, -1},
		{"feed b until 200", ArticleQuery{Unread: true, FeedIDs: []int{b}, Until: new(int64(200)), Limit: 10}, []int64{3}, 1, -1},
		{"needle", ArticleQuery{Unread: true, Needle: Fold("x"), Limit: 10}, []int64{3, 0}, 2, -1},
		{"needle, feed a, until 200", ArticleQuery{Unread: true, Needle: Fold("x"), FeedIDs: []int{a}, Until: new(int64(200)), Limit: 10}, []int64{0}, 1, -1},
		{"needle below 7", ArticleQuery{Unread: true, Needle: Fold("x"), Before: new(int64(7)), Limit: 1}, []int64{3}, 2, 3},
		{"limit 2", ArticleQuery{Unread: true, Limit: 2}, []int64{7, 4}, 4, 4},
		{"below 4, limit 1", ArticleQuery{Unread: true, Before: new(int64(4)), Limit: 1}, []int64{3}, 4, 3},
		{"below 3, limit 1: a full page ending at id 0", ArticleQuery{Unread: true, Before: new(int64(3)), Limit: 1}, []int64{0}, 4, -1},
		{"feed a below 4", ArticleQuery{Unread: true, FeedIDs: []int{a}, Before: new(int64(4)), Limit: 10}, []int64{0}, 2, -1},
		{"since 100 below 7", ArticleQuery{Unread: true, Since: new(int64(100)), Before: new(int64(7)), Limit: 10}, []int64{4, 3, 0}, 4, -1},
	}, func(a ListedArticle) bool { return !a.Read })
}

// Saved lists only the rows with saved IS NOT NULL, alone, with every other
// filter and with Unread; Total counts the saved matches and the cursor
// follows the filtered page (D93).
func TestListArticlesSavedFilter(t *testing.T) {
	s, a, b := flagStore(t) // saved: 0, 2, 5, 7; saved and unread: 0, 7
	checkFlagCases(t, s, []flagCase{
		{"alone", ArticleQuery{Saved: true, Limit: 10}, []int64{7, 5, 2, 0}, 4, -1},
		{"feed a", ArticleQuery{Saved: true, FeedIDs: []int{a}, Limit: 10}, []int64{5, 0}, 2, -1},
		{"feed b", ArticleQuery{Saved: true, FeedIDs: []int{b}, Limit: 10}, []int64{7, 2}, 2, -1},
		{"an empty feed set", ArticleQuery{Saved: true, FeedIDs: []int{}, Limit: 10}, []int64{}, 0, -1},
		{"since 200", ArticleQuery{Saved: true, Since: new(int64(200)), Limit: 10}, []int64{7, 5}, 2, -1},
		{"feed a until 200", ArticleQuery{Saved: true, FeedIDs: []int{a}, Until: new(int64(200)), Limit: 10}, []int64{0}, 1, -1},
		{"needle", ArticleQuery{Saved: true, Needle: Fold("x"), Limit: 10}, []int64{5, 0}, 2, -1},
		{"needle since 200", ArticleQuery{Saved: true, Needle: Fold("x"), Since: new(int64(200)), Limit: 10}, []int64{5}, 1, -1},
		{"needle below 5", ArticleQuery{Saved: true, Needle: Fold("x"), Before: new(int64(5)), Limit: 10}, []int64{0}, 2, -1},
		{"limit 2", ArticleQuery{Saved: true, Limit: 2}, []int64{7, 5}, 4, 5},
		{"below 5, limit 1", ArticleQuery{Saved: true, Before: new(int64(5)), Limit: 1}, []int64{2}, 4, 2},
		{"below 2, limit 1: a full page ending at id 0", ArticleQuery{Saved: true, Before: new(int64(2)), Limit: 1}, []int64{0}, 4, -1},
		{"feed b below 7, window", ArticleQuery{Saved: true, FeedIDs: []int{b}, Since: new(int64(100)), Until: new(int64(300)), Before: new(int64(7)), Limit: 10}, []int64{2}, 2, -1},
		{"unread", ArticleQuery{Saved: true, Unread: true, Limit: 10}, []int64{7, 0}, 2, -1},
		{"unread, feed a", ArticleQuery{Saved: true, Unread: true, FeedIDs: []int{a}, Limit: 10}, []int64{0}, 1, -1},
		{"unread since 200", ArticleQuery{Saved: true, Unread: true, Since: new(int64(200)), Limit: 10}, []int64{7}, 1, -1},
		{"unread, needle", ArticleQuery{Saved: true, Unread: true, Needle: Fold("x"), Limit: 10}, []int64{0}, 1, -1},
		{"unread below 7, limit 1", ArticleQuery{Saved: true, Unread: true, Before: new(int64(7)), Limit: 1}, []int64{0}, 2, -1},
	}, func(a ListedArticle) bool { return a.Saved })
}

// Every listed article carries its row's read and saved flags, under every
// filter, including a row listed from its row because its body will not
// decode (D93).
func TestListArticlesCarriesReadAndSaved(t *testing.T) {
	s, a, _ := flagStore(t)
	corruptBody(t, s, 5) // read and saved
	captureSlog(t)
	byID := map[int64]articleRow{}
	for _, r := range articleRows(t, s) {
		byID[r.ID] = r
	}
	var all []string
	for _, art := range list(t, s, ArticleQuery{Limit: 10}).Articles {
		all = append(all, fmt.Sprintf("%d read=%v saved=%v", art.ID, art.Read, art.Saved))
	}
	if want := []string{"7 read=false saved=true", "6 read=true saved=false", "5 read=true saved=true", "4 read=false saved=false",
		"3 read=false saved=false", "2 read=true saved=true", "1 read=true saved=false", "0 read=false saved=true"}; !slices.Equal(all, want) {
		t.Errorf("flags %q, want %q", all, want)
	}
	for _, q := range []ArticleQuery{
		{Limit: 10}, {FeedIDs: []int{a}, Limit: 10}, {Since: new(int64(100)), Limit: 10}, {Needle: Fold("x"), Limit: 10},
		{Unread: true, Limit: 10}, {Saved: true, Limit: 10}, {Unread: true, Saved: true, Limit: 10},
	} {
		p := list(t, s, q)
		if len(p.Articles) == 0 {
			t.Fatalf("%+v: an empty page proves nothing", q)
		}
		for _, art := range p.Articles {
			if r := byID[art.ID]; art.Read != r.Read || art.Saved != r.Saved.Valid {
				t.Errorf("%+v: article %d read %v saved %v; the row has read %v saved %v", q, art.ID, art.Read, art.Saved, r.Read, r.Saved.Valid)
			}
		}
	}
}

// bruteList is ListArticles' contract evaluated over every row (articleRows):
// the feed set and the [Since, Until) window on the row's fetched_at, the
// folded-title needle, the unread and saved flags, the exclusive After id
// bound, Total over the whole window (After counted, Before not), the page
// below Before newest first up to Limit, and the NextCursor rule.
func bruteList(rows []articleRow, q ArticleQuery) (ids []int64, total int, next int64) {
	ids, next = []int64{}, -1
	for _, r := range slices.Backward(rows) {
		if q.FeedIDs != nil && !slices.Contains(q.FeedIDs, r.Feed) ||
			q.Since != nil && r.FetchedAt < *q.Since || q.Until != nil && r.FetchedAt >= *q.Until ||
			q.Needle != "" && !strings.Contains(Fold(r.Title.String), q.Needle) ||
			q.After != nil && r.ID <= *q.After ||
			q.Unread && r.Read || q.Saved && !r.Saved.Valid {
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

// checkAgainstBrute runs every combination of the given filters, each with
// every combination of the unread and saved flags, through ListArticles and
// compares each page with bruteList over the same rows, and each listed
// article's flags with its row's. Under -race it returns at once (D112): the
// walk is sequential, so the detector has nothing to find, and it costs tens of
// seconds there; the callers' other assertions still run.
func checkAgainstBrute(t *testing.T, s *Store, feedSets [][]int, bounds, befores []*int64) {
	t.Helper()
	if raceEnabled {
		return
	}
	rows := articleRows(t, s)
	byID := map[int64]articleRow{}
	for _, r := range rows {
		byID[r.ID] = r
	}
	afters := []*int64{nil, new(int64(-1)), new(rows[len(rows)/2].ID), new(rows[len(rows)-1].ID)}
	for _, feeds := range feedSets {
		for _, since := range bounds {
			for _, until := range bounds {
				for _, before := range befores {
					for _, after := range afters {
						for _, limit := range []int{0, 1, 3, 1000} {
							for _, needle := range []string{"", Fold("x")} {
								for flags := range 4 {
									q := ArticleQuery{FeedIDs: feeds, Since: since, Until: until, Before: before, After: after, Limit: limit, Needle: needle,
										Unread: flags&1 != 0, Saved: flags&2 != 0}
									wantIDs, wantTotal, wantNext := bruteList(rows, q)
									p := list(t, s, q)
									if !slices.Equal(pageIDs(p), wantIDs) || p.Total != wantTotal || cursor(p) != wantNext {
										t.Errorf("feeds %v since %v until %v before %v after %v limit %d needle %q unread %v saved %v: ids %v total %d next %d; want %v, %d, %d",
											feeds, deref(since), deref(until), deref(before), deref(after), limit, needle, q.Unread, q.Saved,
											pageIDs(p), p.Total, cursor(p), wantIDs, wantTotal, wantNext)
									}
									for _, a := range p.Articles {
										if r := byID[a.ID]; a.Read != r.Read || a.Saved != r.Saved.Valid {
											t.Errorf("article %d listed with read %v saved %v; its row has %v, %v", a.ID, a.Read, a.Saved, r.Read, r.Saved.Valid)
										}
									}
								}
							}
						}
					}
				}
			}
		}
	}
}

// After is an exclusive lower id bound that, unlike Before, narrows Total
// (D94).
func TestListArticlesAfter(t *testing.T) {
	s := openT(t, Options{})
	a := addFeed(t, s, "https://a.example/a")
	phase(t, s, 100, a, "0", "1", "2", "3", "4", "5", "6", "7", "8", "9")
	for _, c := range []struct {
		name          string
		after, before *int64
		want          []int64
		total         int
	}{
		{"middle", new(int64(4)), nil, []int64{9, 8, 7, 6, 5}, 5},
		{"minus one lists all", new(int64(-1)), nil, []int64{9, 8, 7, 6, 5, 4, 3, 2, 1, 0}, 10},
		{"the last id", new(int64(9)), nil, []int64{}, 0},
		{"with before", new(int64(4)), new(int64(8)), []int64{7, 6, 5}, 5},
	} {
		p := list(t, s, ArticleQuery{After: c.after, Before: c.before, Limit: 100})
		if !slices.Equal(pageIDs(p), c.want) || p.Total != c.total {
			t.Errorf("%s: ids %v total %d; want %v, %d", c.name, pageIDs(p), p.Total, c.want, c.total)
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

// The window, the feed set, the cursor and the two flags together, every
// shape the statements are built from: Total and the page equal a
// brute-force filter over the rows (D76, D93). A feed listed twice (-i 3 -g
// with 3's tag) counts its articles once.
func TestListArticlesWindowWithCursorAndFeeds(t *testing.T) {
	t.Parallel()
	s := openT(t, Options{})
	a := addFeed(t, s, "https://a.example/a")
	b := addFeed(t, s, "https://a.example/b")
	c := addFeed(t, s, "https://a.example/c")
	for i, at := range []int64{100, 200, 300, 400, 500} {
		phase(t, s, at, []int{a, b, c}[i%3], "x one", "two")
		phase(t, s, at, []int{b, c, a}[i%3], "three x", "four", "X five")
	}
	// Every flag combination, id 0 read and saved.
	var read, saved []int64
	for id := range int64(25) {
		if id%3 == 0 {
			read = append(read, id)
		}
		if id%4 == 1 || id == 0 || id == 12 {
			saved = append(saved, id)
		}
	}
	markFlags(t, s, read, saved)
	if p := list(t, s, ArticleQuery{FeedIDs: []int{a, c}, Since: new(int64(200)), Until: new(int64(500)), Before: new(int64(17)), Limit: 3}); !slices.Equal(pageIDs(p), []int64{16, 15, 14}) || p.Total != 10 || cursor(p) != 14 {
		t.Errorf("feeds a, c over [200, 500) below 17: ids %v total %d next %d; want [16 15 14], 10, 14", pageIDs(p), p.Total, cursor(p))
	}
	checkAgainstBrute(t, s, [][]int{nil, {}, {b}, {a, c}, {c, a, c}, {a, b, c, 99}},
		[]*int64{nil, new(int64(0)), new(int64(200)), new(int64(350)), new(int64(500)), new(int64(600))},
		[]*int64{nil, new(int64(0)), new(int64(1)), new(int64(13)), new(int64(1000))})
}

// D76, Review Focus 1: fetched_at is non-decreasing in id (D1), but an
// imported store may dip. A window is evaluated on fetched_at itself, never as an id
// range, so it returns exactly the rows whose fetched_at lies in it.
func TestListArticlesExactUnderAFetchedAtDip(t *testing.T) {
	t.Parallel()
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
	markFlags(t, s, []int64{1, 2, 5}, []int64{0, 5, 6})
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
		[]*int64{nil, new(int64(50)), new(int64(150)), new(int64(300)), new(int64(450)), new(int64(451))},
		[]*int64{nil, new(int64(2)), new(int64(6)), new(int64(7))})
}

// idRange is the plan's key text for the id bounds a page-ids statement tests.
func idRange(before, after *int64) string {
	switch {
	case before != nil && after != nil:
		return `\(id>\? AND id<\?\)`
	case after != nil:
		return `\(id>\?\)`
	}
	return `\(id<\?\)`
}

// Every statement ListArticles can build names its access path and plans on
// it (D76, D93): the count and the page ids read an index alone unless a flag
// must be read from the row; a window ranges articles_feed_fetched, a feed
// set without a window articles_feed, or articles_unread when only unread
// rows are wanted, and the unread rows without either walk articles_unread_id;
// the saved rows start from articles_saved whatever else is set. Only the
// unfiltered page (bounded by its LIMIT) and the unfiltered needle scan
// (every title must be read) walk the rowid tree. The page rows are one rowid
// read each. The loops cover every input that shapes a statement's text —
// Since, Until, FeedIDs nil or not, Before and After nil or not, Unread,
// Saved — so no statement goes unplanned.
func TestListArticlesPlans(t *testing.T) {
	t.Parallel()
	s := planStore(t)
	const (
		jsonFeeds = `LIST SUBQUERY \d+`
		allFeeds  = `USING ROWID SEARCH ON TABLE feeds FOR IN-OPERATOR`
		savedKey  = `articles_saved \(saved>\?\)`
	)
	windows := []struct {
		name         string
		since, until *int64
		key          string // the articles_feed_fetched range
	}{
		{"no window", nil, nil, ""},
		{"since", new(int64(1003)), nil, `\(feed_id=\? AND fetched_at>\?\)`},
		{"until", nil, new(int64(1007)), `\(feed_id=\? AND fetched_at<\?\)`},
		{"since and until", new(int64(1003)), new(int64(1007)), `\(feed_id=\? AND fetched_at>\? AND fetched_at<\?\)`},
	}
	var rows []planRow
	for flags := range 4 {
		unread, saved := flags&1 != 0, flags&2 != 0
		for _, w := range windows {
			for _, feeds := range [][]int{nil, {1, 2}} {
				for _, before := range []*int64{nil, new(int64(150))} {
					for _, after := range []*int64{nil, new(int64(100))} {
						q := ArticleQuery{FeedIDs: feeds, Since: w.since, Until: w.until, Before: before, After: after, Limit: 7, Needle: "x",
							Unread: unread, Saved: saved}
						name := fmt.Sprintf("%s, feeds %v, before %s, after %s, unread %v, saved %v", w.name, feeds, deref(before), deref(after), unread, saved)
						feedLine := allFeeds
						if feeds != nil {
							feedLine = jsonFeeds
						}
						var count, ids, scan planWant
						switch {
						case saved:
							// The saved set first; the index covers only when no
							// other filter reads the row (Before tests the rowid it
							// carries).
							var also []string
							if feeds != nil {
								also = append(also, jsonFeeds)
							}
							index := `INDEX`
							if !unread && feeds == nil && w.key == "" {
								index = `COVERING INDEX`
							}
							count = wantPlan(`SEARCH articles USING `+index+` `+savedKey, also...)
							ids = wantPlan(`SEARCH articles USING `+index+` `+savedKey, also...).withTemp()
							scan = wantPlan(`SEARCH articles USING INDEX `+savedKey, also...).withTemp()
						case w.key != "":
							index := `COVERING INDEX`
							if unread {
								index = `INDEX`
							}
							count = wantPlan(`SEARCH articles USING `+index+` articles_feed_fetched `+w.key, feedLine)
							ids = wantPlan(`SEARCH articles USING `+index+` articles_feed_fetched `+w.key, feedLine).withTemp()
							scan = wantPlan(`SEARCH articles USING INDEX articles_feed_fetched `+w.key, feedLine).withTemp()
						case feeds != nil:
							index := `articles_feed`
							if unread {
								index = `articles_unread`
							}
							scanKey, idsKey := `\(feed_id=\?\)`, `\(feed_id=\?\)`
							if after != nil {
								scanKey, idsKey = `\(feed_id=\? AND id>\?\)`, `\(feed_id=\? AND id>\?\)`
							}
							if before != nil && after != nil {
								idsKey = `\(feed_id=\? AND id>\? AND id<\?\)`
							} else if before != nil {
								idsKey = `\(feed_id=\? AND id<\?\)`
							}
							count = wantPlan(`SEARCH articles USING COVERING INDEX `+index+` `+scanKey, jsonFeeds)
							ids = wantPlan(`SEARCH articles USING COVERING INDEX `+index+` `+idsKey, jsonFeeds).withTemp()
							scan = wantPlan(`SEARCH articles USING INDEX `+index+` `+scanKey, jsonFeeds).withTemp()
						case unread:
							count = wantPlan(`SCAN articles USING COVERING INDEX articles_unread_id`)
							scan = wantPlan(`SCAN articles USING INDEX articles_unread_id`)
							if after != nil {
								count = wantPlan(`SEARCH articles USING COVERING INDEX articles_unread_id \(id>\?\)`)
								scan = wantPlan(`SEARCH articles USING INDEX articles_unread_id \(id>\?\)`)
							}
							ids = wantPlan(`SEARCH articles USING COVERING INDEX articles_unread_id ` + idRange(before, after))
							if before == nil && after == nil {
								ids = wantPlan(`SCAN articles USING COVERING INDEX articles_unread_id`)
							}
						default:
							count = wantPlan(`SCAN articles USING COVERING INDEX articles_id_feed`)
							scan = wantPlan(`SCAN articles`)
							if after != nil {
								count = wantPlan(`SEARCH articles USING COVERING INDEX articles_id_feed \(id>\?\)`)
								scan = wantPlan(`SEARCH articles USING INTEGER PRIMARY KEY \(rowid>\?\)`)
							}
							ids = wantPlan(`SEARCH articles USING COVERING INDEX articles_id_feed ` + idRange(before, after))
							if before == nil && after == nil {
								ids = wantPlan(`SCAN articles USING COVERING INDEX articles_id_feed`)
							}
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
		}
	}
	// A set Category adds the branch's hits as an id subquery on category_lane
	// and leaves the FROM of each case as it was (D136): the
	// outer loop is still a SEARCH on that case's articles index (never a
	// SCAN of articles), and the hits are one covering search on category_lane.
	for flags := range 4 {
		unread, saved := flags&1 != 0, flags&2 != 0
		for _, w := range windows {
			for _, feeds := range [][]int{nil, {1, 2}} {
				for _, before := range []*int64{nil, new(int64(150))} {
					for _, after := range []*int64{nil, new(int64(100))} {
						index := `articles_id_feed`
						var also = []string{`SEARCH category_hits USING COVERING INDEX category_lane \(category=\?\)`}
						switch {
						case saved:
							index = `articles_saved`
						case w.key != "":
							index = `articles_feed_fetched`
						case feeds != nil && unread:
							index = `articles_unread`
						case feeds != nil:
							index = `articles_feed`
						case unread:
							index = `articles_unread_id`
						}
						if feeds == nil && w.key != "" && !saved {
							also = append(also, allFeeds)
						}
						for _, cat := range []int64{1, NoCategory} {
							q := ArticleQuery{FeedIDs: feeds, Since: w.since, Until: w.until, Before: before, After: after, Limit: 7, Needle: "x",
								Unread: unread, Saved: saved, Category: new(cat)}
							name := fmt.Sprintf("category %d, %s, feeds %v, before %s, after %s, unread %v, saved %v", cat, w.name, feeds, deref(before), deref(after), unread, saved)
							for _, k := range []listKind{listCount, listIDs, listScan} {
								outer := `SEARCH articles USING (COVERING )?INDEX ` + index + ` .+`
								if k == listScan && index == `articles_id_feed` {
									// The unfiltered needle scan reads titles from the rows
									// themselves (NOT INDEXED), probed by rowid.
									outer = `SEARCH articles USING INTEGER PRIMARY KEY \(rowid=\?\)`
								}
								want := wantPlan(outer, also...)
								if k != listCount {
									want = want.withTemp()
								}
								sql, args := listStatement(q, k)
								rows = append(rows, planRow{fmt.Sprintf("%s: %s", name, k), sql, args, want})
							}
						}
					}
				}
			}
		}
	}
	rows = append(rows, planRow{"page row read", listRowSQL, []any{5}, wantPlan(`SEARCH a USING INTEGER PRIMARY KEY \(rowid=\?\)`,
		`SEARCH b USING INTEGER PRIMARY KEY \(rowid=\?\) LEFT-JOIN`)})
	runPlanRows(t, s, rows)
}

// ArticleTitle reads the row, so a member that will not decode still has one.
func TestArticleTitleSurvivesAnUnreadableMember(t *testing.T) {
	s := openT(t, Options{})
	feed := addFeed(t, s, "https://a.example/f")
	r := phase(t, s, 1000, feed, "broken")
	corruptBody(t, s, r.IDs[0])
	var title string
	var ok, okMissing bool
	mustRead(t, s, func(tx *Tx) (err error) {
		if title, ok, err = tx.ArticleTitle(ctx, r.IDs[0]); err != nil {
			return err
		}
		_, okMissing, err = tx.ArticleTitle(ctx, 999)
		return err
	})
	if !ok || title != "broken" || okMissing {
		t.Errorf("title %q ok %v, ok for a missing id %v; want %q true false", title, ok, okMissing, "broken")
	}
}
