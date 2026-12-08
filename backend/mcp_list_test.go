package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"drr/engine"
	"drr/internal/jsonx"
)

// drr_list_articles' briefing inputs (D94): after, the feed and tag exclusions
// (an unknown one refused), excerpts and the page budget, a listing without
// excerpts unchanged, and a page that stops when the client goes away.

func mcpIDs(out listArticlesOut) []int {
	ids := make([]int, len(out.Articles))
	for i, a := range out.Articles {
		ids[i] = a.ChronIdx
	}
	return ids
}

// The mcpTestStore ids: 0..5 newest last; feed f0 (tag news) holds the even
// ids, f1 (tag tech) the odd ones.

func TestMCPListArticlesAfter(t *testing.T) {
	mcpTestStore(t)
	cases := []struct {
		name string
		in   listArticlesIn
		ids  []int
		tot  int
	}{
		{"after 2 bounds the total", listArticlesIn{After: new(2)}, []int{5, 4, 3}, 3},
		{"after with before", listArticlesIn{After: new(0), Before: new(4)}, []int{3, 2, 1}, 5},
		{"after 0 alone", listArticlesIn{After: new(0)}, []int{5, 4, 3, 2, 1}, 5},
		{"after -1 lists everything", listArticlesIn{After: new(-1)}, []int{5, 4, 3, 2, 1, 0}, 6},
		{"after the newest id lists nothing", listArticlesIn{After: new(5)}, []int{}, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, out, err := mcpListArticles(ctx, nil, c.in)
			if err != nil {
				t.Fatal(err)
			}
			if got := mcpIDs(out); !slices.Equal(got, c.ids) {
				t.Errorf("ids = %v, want %v", got, c.ids)
			}
			if out.Total != c.tot {
				t.Errorf("Total = %d, want %d", out.Total, c.tot)
			}
		})
	}
}

func TestMCPListArticlesExclude(t *testing.T) {
	_, f0, f1 := mcpTestStore(t)
	cases := []struct {
		name string
		in   listArticlesIn
		ids  []int
	}{
		{"by id", listArticlesIn{ExcludeFeedIDs: []int{f0.id}}, []int{5, 3, 1}},
		{"by tag", listArticlesIn{ExcludeTags: []string{"tech"}}, []int{4, 2, 0}},
		{"both together", listArticlesIn{ExcludeFeedIDs: []int{f0.id}, ExcludeTags: []string{"tech"}}, []int{}},
		{"feed_ids naming an excluded feed", listArticlesIn{FeedIDs: []int{f0.id}, ExcludeFeedIDs: []int{f0.id}}, []int{}},
		{"tags minus an id", listArticlesIn{Tags: []string{"news", "tech"}, ExcludeFeedIDs: []int{f1.id}}, []int{4, 2, 0}},
		{"everything excluded", listArticlesIn{ExcludeTags: []string{"news", "tech"}}, []int{}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, out, err := mcpListArticles(ctx, nil, c.in)
			if err != nil {
				t.Fatal(err)
			}
			if got := mcpIDs(out); !slices.Equal(got, c.ids) {
				t.Errorf("ids = %v, want %v", got, c.ids)
			}
			if out.Total != len(c.ids) {
				t.Errorf("Total = %d, want %d", out.Total, len(c.ids))
			}
		})
	}
}

func TestMCPListArticlesExcludeRefusesUnknown(t *testing.T) {
	mcpTestStore(t)
	_, _, err := mcpListArticles(ctx, nil, listArticlesIn{ExcludeFeedIDs: []int{7}})
	if err == nil || err.Error() != "exclude_feed_ids: no feed has id 7" {
		t.Errorf("err = %v", err)
	}
	_, _, err = mcpListArticles(ctx, nil, listArticlesIn{ExcludeTags: []string{"x"}})
	if err == nil || err.Error() != `exclude_tags: no feed carries tag "x"` {
		t.Errorf("err = %v", err)
	}
}

func TestMCPListArticlesExcerpt(t *testing.T) {
	db, _ := setupTestDB(t)
	stubPassthroughResolve(t)
	f := &Feed{Title: "Chat", URL: "https://c.example/f", Tag: "chat"}
	seedFeed(t, db, f)
	putArticles(t, &Item{Feed: f, Title: "", Content: `<p>Hello <a href="https://x.example/">brave</a>   new</p><p>world</p>`, Link: "l"})

	_, out, err := mcpListArticles(ctx, nil, listArticlesIn{})
	if err != nil {
		t.Fatal(err)
	}
	if a := out.Articles[0]; a.Excerpt != "" || a.ExcerptTruncated {
		t.Errorf("excerpt without excerpt_chars: %+v", a)
	}

	_, out, err = mcpListArticles(ctx, nil, listArticlesIn{ExcerptChars: 1000})
	if err != nil {
		t.Fatal(err)
	}
	if a := out.Articles[0]; a.Excerpt != "Hello brave new world" || a.ExcerptTruncated || a.Content != "" {
		t.Errorf("titleless excerpt: %+v", a)
	}

	_, out, err = mcpListArticles(ctx, nil, listArticlesIn{ExcerptChars: 5, IncludeContent: true})
	if err != nil {
		t.Fatal(err)
	}
	if a := out.Articles[0]; a.Excerpt != "Hello" || !a.ExcerptTruncated || !strings.Contains(a.Content, "<p>") {
		t.Errorf("excerpt with content: %+v", a)
	}

	for _, n := range []int{-1, 1001} {
		_, _, err = mcpListArticles(ctx, nil, listArticlesIn{ExcerptChars: n})
		if err == nil || err.Error() != "excerpt_chars must be between 0 and 1000" {
			t.Errorf("excerpt_chars %d: err = %v", n, err)
		}
	}
}

func bigArticles(t *testing.T, n, textBytes int) {
	t.Helper()
	db, _ := setupTestDB(t)
	stubPassthroughResolve(t)
	f := &Feed{Title: "Big", URL: "https://b.example/f", Tag: "big"}
	seedFeed(t, db, f)
	body := "<p>" + strings.Repeat("word ", textBytes/5) + "</p>"
	items := make([]*Item, n)
	for i := range items {
		items[i] = &Item{Feed: f, Title: fmt.Sprintf("a%d", i), Content: body, Link: "l"}
	}
	putArticles(t, items...)
}

func TestMCPListArticlesExcerptPageBudget(t *testing.T) {
	t.Run("short page continues after the last returned id", func(t *testing.T) {
		bigArticles(t, 6, 20<<10)
		_, out, err := mcpListArticles(ctx, nil, listArticlesIn{ExcerptChars: 1000, IncludeContent: true})
		if err != nil {
			t.Fatal(err)
		}
		if len(out.Articles) != 2 || out.Total != 6 {
			t.Fatalf("got %d articles, total %d; want a 2-article page of total 6", len(out.Articles), out.Total)
		}
		sum := 0
		for _, a := range out.Articles {
			b, _ := jsonx.Marshal(a)
			sum += len(b)
		}
		if sum > mcpExcerptPageBytes {
			t.Errorf("page bytes %d over the budget", sum)
		}
		if got := mcpIDs(out); !slices.Equal(got, []int{5, 4}) {
			t.Errorf("ids = %v", got)
		}
		if out.NextCursor == nil || *out.NextCursor != 4 {
			t.Fatalf("NextCursor = %v, want 4", out.NextCursor)
		}
		_, out, err = mcpListArticles(ctx, nil, listArticlesIn{ExcerptChars: 1000, IncludeContent: true, Before: out.NextCursor})
		if err != nil {
			t.Fatal(err)
		}
		if got := mcpIDs(out); !slices.Equal(got, []int{3, 2}) {
			t.Errorf("second page ids = %v", got)
		}
	})

	t.Run("one over-budget article comes back alone", func(t *testing.T) {
		bigArticles(t, 3, 60<<10)
		in := listArticlesIn{ExcerptChars: 1000, IncludeContent: true}
		// Each page is one article and continues right after it, down to
		// id 0, whose page has no cursor.
		for _, want := range []int{2, 1, 0} {
			_, out, err := mcpListArticles(ctx, nil, in)
			if err != nil {
				t.Fatal(err)
			}
			if got := mcpIDs(out); !slices.Equal(got, []int{want}) || out.Total != 3 {
				t.Fatalf("page after %v: ids %v, total %d; want [%d] of 3", in.Before, got, out.Total, want)
			}
			if want == 0 {
				if out.NextCursor != nil {
					t.Errorf("last page: NextCursor = %d, want none", *out.NextCursor)
				}
				break
			}
			if out.NextCursor == nil || *out.NextCursor != want {
				t.Fatalf("NextCursor = %v, want %d", out.NextCursor, want)
			}
			in.Before = out.NextCursor
		}
	})

	t.Run("a page that fits keeps the engine's cursor", func(t *testing.T) {
		bigArticles(t, 3, 100)
		_, out, err := mcpListArticles(ctx, nil, listArticlesIn{ExcerptChars: 50, Limit: 2})
		if err != nil {
			t.Fatal(err)
		}
		if len(out.Articles) != 2 || out.NextCursor == nil || *out.NextCursor != 1 {
			t.Errorf("articles %d, NextCursor %v", len(out.Articles), out.NextCursor)
		}
	})
}

func TestMCPListArticlesWithoutExcerptUnchanged(t *testing.T) {
	bigArticles(t, 200, 2<<10)
	_, out, err := mcpListArticles(ctx, nil, listArticlesIn{IncludeContent: true, Limit: 200})
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Articles) != 200 {
		t.Errorf("got %d articles, want 200 (no budget without excerpts)", len(out.Articles))
	}
}

// cancelAfter is a context whose Err reports Canceled once it has answered
// nil n times: a client that goes away while its page is being built.
type cancelAfter struct {
	context.Context
	n int
}

func (c *cancelAfter) Err() error {
	if c.n == 0 {
		return context.Canceled
	}
	c.n--
	return nil
}

// The page loop checks the context before each article (final review I1), so
// a client that went away stops the excerpt work instead of waiting for the
// whole page.
func TestMCPListPageStopsWhenTheClientGoesAway(t *testing.T) {
	res := &articlesOutput{Total: 3}
	for id := range 3 {
		res.Articles = append(res.Articles, articleResult{Idx: id, Content: "<p>x</p>"})
	}
	in := listArticlesIn{ExcerptChars: 100}
	if out, err := mcpListPage(ctx, res, nil, in); err != nil || len(out.Articles) != 3 {
		t.Fatalf("live client: %d articles, %v; want 3", len(out.Articles), err)
	}
	out, err := mcpListPage(&cancelAfter{Context: ctx, n: 1}, res, nil, in)
	if !errors.Is(err, context.Canceled) || len(out.Articles) != 0 {
		t.Fatalf("client gone after one article: %d articles, %v; want context.Canceled", len(out.Articles), err)
	}
}

// sortInto files articles under branches as the sorter would, in one write
// session: each id's branches, empty for "No category" (D136).
func sortInto(t *testing.T, verdicts map[int64][]int64) {
	t.Helper()
	err := withDBCtx(ctx, true, func(ctx context.Context, db *DB) error {
		tv, err := db.Tx().CategoryTreeVersion(ctx)
		if err != nil {
			return err
		}
		var vs []engine.SortVerdict
		for id, cats := range verdicts {
			vs = append(vs, engine.SortVerdict{ID: id, Categories: cats})
		}
		_, stale, err := db.Tx().ApplySorts(ctx, tv, vs)
		if err == nil && stale {
			err = errors.New("tree moved")
		}
		return err
	})
	if err != nil {
		t.Fatalf("sort into: %v", err)
	}
}

// category_id (D136) lists one branch's articles, or -1 the ones in
// no branch, and intersects with every other filter; total counts the filtered
// set. mcpTestStore: ids 0..5, f0 the even ids, f1 the odd ones.
func TestMCPListArticlesCategory(t *testing.T) {
	_, f0, _ := mcpTestStore(t)
	br := addBranches(t, "world", "tech")
	sortInto(t, map[int64][]int64{0: {br["world"]}, 1: {br["world"]}, 2: {br["world"]}, 3: {br["tech"]}, 4: nil, 5: nil})
	markRead(t, []int64{0}, true)
	if _, _, err := mcpSave(ctx, nil, saveIn{ID: 2, Saved: true}); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name string
		in   listArticlesIn
		ids  []int
		tot  int
	}{
		{"a branch", listArticlesIn{CategoryID: new(br["world"])}, []int{2, 1, 0}, 3},
		{"another branch", listArticlesIn{CategoryID: new(br["tech"])}, []int{3}, 1},
		{"no category", listArticlesIn{CategoryID: new(int64(-1))}, []int{5, 4}, 2},
		{"with a feed", listArticlesIn{CategoryID: new(br["world"]), FeedIDs: []int{f0.id}}, []int{2, 0}, 2},
		{"with a tag", listArticlesIn{CategoryID: new(br["world"]), Tags: []string{"tech"}}, []int{1}, 1},
		{"with exclusion", listArticlesIn{CategoryID: new(int64(-1)), ExcludeFeedIDs: []int{f0.id}}, []int{5}, 1},
		{"unread only", listArticlesIn{CategoryID: new(br["world"]), UnreadOnly: true}, []int{2, 1}, 2},
		{"saved only", listArticlesIn{CategoryID: new(br["world"]), SavedOnly: true}, []int{2}, 1},
		{"after", listArticlesIn{CategoryID: new(br["world"]), After: new(0)}, []int{2, 1}, 2},
		{"before", listArticlesIn{CategoryID: new(br["world"]), Before: new(2)}, []int{1, 0}, 3},
		{"query", listArticlesIn{CategoryID: new(br["world"]), Query: "gamma"}, []int{2}, 1},
		{"window", listArticlesIn{CategoryID: new(int64(-1)), Since: "2000-01-01"}, []int{5, 4}, 2},
		{"limit", listArticlesIn{CategoryID: new(br["world"]), Limit: 1}, []int{2}, 3},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, out, err := mcpListArticles(ctx, nil, c.in)
			if err != nil {
				t.Fatal(err)
			}
			if got := mcpIDs(out); !slices.Equal(got, c.ids) || out.Total != c.tot {
				t.Errorf("ids %v total %d; want %v, %d", got, out.Total, c.ids, c.tot)
			}
		})
	}
	// A branch that does not exist is the caller's mistake, not an empty list.
	if _, _, err := mcpListArticles(ctx, nil, listArticlesIn{CategoryID: new(int64(99))}); err == nil || !strings.Contains(err.Error(), "category_id") {
		t.Errorf("unknown branch: %v, want an error naming category_id", err)
	}
	if _, _, err := mcpListArticles(ctx, nil, listArticlesIn{CategoryID: new(int64(-2))}); err == nil {
		t.Error("-2: want an error")
	}
}

// TestListExcerptPrefersSummary pins the excerpt source rule (D156).
func TestListExcerptPrefersSummary(t *testing.T) {
	db, _ := setupTestDB(t)
	stubPassthroughResolve(t)
	f := &Feed{Title: "Chat", URL: "https://c.example/f", Tag: "chat"}
	seedFeed(t, db, f)
	putSummarized(t, f, `<p>Long original body</p>`, `<p>Card <i>opening</i></p>`)
	putArticles(t, &Item{Feed: f, Title: "P", Content: `<p>Long original body</p>`, Link: "l2"})

	_, out, err := mcpListArticles(ctx, nil, listArticlesIn{ExcerptChars: 1000})
	if err != nil || len(out.Articles) != 2 {
		t.Fatalf("%v %+v", err, out)
	}
	// Newest first: the plain article, then the summarized one.
	if got := out.Articles[0].Excerpt; got != "Long original body" {
		t.Errorf("plain excerpt = %q", got)
	}
	if got := out.Articles[1].Excerpt; got != "Card opening" {
		t.Errorf("summarized excerpt = %q", got)
	}
	_, out, _ = mcpListArticles(ctx, nil, listArticlesIn{ExcerptChars: 4, IncludeContent: true})
	if a := out.Articles[1]; a.Excerpt != "Card" || !a.ExcerptTruncated || a.Content != "<p>Long original body</p>" {
		t.Errorf("row = %+v", a)
	}
}

// D189: min_tier keeps the articles at or above a tier, never an
// unscored one, and each article carries its tier as a name.
func TestMCPListArticlesMinTier(t *testing.T) {
	mcpTestStore(t)
	other, conn := lockConn(t)
	for id, tier := range map[int]int{0: 0, 1: 1, 2: 2, 3: 3, 4: 3} { // 5 stays unscored
		if _, err := conn.ExecContext(ctx, `UPDATE articles SET tier = ? WHERE id = ?`, tier, id); err != nil {
			t.Fatal(err)
		}
	}
	conn.Close()
	other.Close()
	_, out, err := mcpListArticles(ctx, nil, listArticlesIn{MinTier: new(2)})
	if err != nil {
		t.Fatal(err)
	}
	if got := mcpIDs(out); !slices.Equal(got, []int{4, 3, 2}) || out.Total != 3 {
		t.Fatalf("min_tier 2: ids %v total %d", got, out.Total)
	}
	for _, a := range out.Articles {
		if a.Tier == nil || *a.Tier != map[int]string{2: "read", 3: "must", 4: "must"}[a.ChronIdx] {
			t.Errorf("article %d tier = %v", a.ChronIdx, a.Tier)
		}
	}
	_, all, err := mcpListArticles(ctx, nil, listArticlesIn{})
	if err != nil || len(all.Articles) != 6 {
		t.Fatalf("all: %v %d", err, len(all.Articles))
	}
	if a := all.Articles[0]; a.ChronIdx != 5 || a.Tier != nil {
		t.Errorf("unscored article 5 carries tier %v", a.Tier)
	}
	if a := all.Articles[5]; a.ChronIdx != 0 || a.Tier == nil || *a.Tier != "skip" {
		t.Errorf("article 0 tier = %v, want skip (0 is a value)", a.Tier)
	}
	_, out, err = mcpListArticles(ctx, nil, listArticlesIn{MinTier: new(1)})
	if err != nil || len(out.Articles) != 4 {
		t.Fatalf("min_tier 1: %v %v", err, mcpIDs(out))
	}
	// 0 is no filter, as an absent min_tier is: every article, the unscored
	// one included, and the same total.
	_, zero, err := mcpListArticles(ctx, nil, listArticlesIn{MinTier: new(0)})
	if err != nil || !slices.Equal(mcpIDs(zero), mcpIDs(all)) || zero.Total != all.Total {
		t.Fatalf("min_tier 0: %v ids %v total %d, want the unfiltered %v total %d", err, mcpIDs(zero), zero.Total, mcpIDs(all), all.Total)
	}
	for _, bad := range []int{4, -1} {
		if _, _, err := mcpListArticles(ctx, nil, listArticlesIn{MinTier: new(bad)}); err == nil || !strings.Contains(err.Error(), "min_tier") {
			t.Errorf("min_tier %d: %v, want a refusal", bad, err)
		}
	}
}
