package main

import (
	"slices"
	"strings"
	"testing"
	"time"

	"drr/internal/jsonx"
)

// TestParseTimeBound covers the --since/--until value grammar: relative
// durations (Go units plus the d/w extensions) resolved against the caller's
// `now`, bare local dates, and RFC3339 instants — plus the forms deliberately
// rejected, bare unix seconds among them.
func TestParseTimeBound(t *testing.T) {
	now := time.Date(2026, 7, 19, 12, 0, 0, 0, time.UTC)

	t.Run("relative", func(t *testing.T) {
		cases := []struct {
			in   string
			back time.Duration
		}{
			{"24h", 24 * time.Hour},
			{"90m", 90 * time.Minute},
			{"7d", 7 * 24 * time.Hour},
			{"2w", 14 * 24 * time.Hour},
			{"1.5d", 36 * time.Hour},
			{"1d12h", 36 * time.Hour}, // d/w compose with Go's own units
		}
		for _, c := range cases {
			got, err := parseTimeBound(c.in, now)
			if err != nil {
				t.Errorf("parseTimeBound(%q): %v", c.in, err)
				continue
			}
			if want := now.Add(-c.back).Unix(); got != want {
				t.Errorf("parseTimeBound(%q) = %d, want %d (%v before now)", c.in, got, want, c.back)
			}
		}
	})

	t.Run("date is local midnight", func(t *testing.T) {
		got, err := parseTimeBound("2026-07-15", now)
		if err != nil {
			t.Fatalf("parseTimeBound: %v", err)
		}
		want := time.Date(2026, 7, 15, 0, 0, 0, 0, time.Local).Unix()
		if got != want {
			t.Errorf("parseTimeBound(date) = %d, want %d (local midnight)", got, want)
		}
	})

	t.Run("rfc3339", func(t *testing.T) {
		got, err := parseTimeBound("2026-07-15T10:00:00Z", now)
		if err != nil {
			t.Fatalf("parseTimeBound: %v", err)
		}
		if want := time.Date(2026, 7, 15, 10, 0, 0, 0, time.UTC).Unix(); got != want {
			t.Errorf("parseTimeBound(Z) = %d, want %d", got, want)
		}
		// An explicit offset is honoured as given, not reinterpreted locally.
		got, err = parseTimeBound("2026-07-15T12:00:00+02:00", now)
		if err != nil {
			t.Fatalf("parseTimeBound(offset): %v", err)
		}
		if want := time.Date(2026, 7, 15, 10, 0, 0, 0, time.UTC).Unix(); got != want {
			t.Errorf("parseTimeBound(offset) = %d, want %d", got, want)
		}
	})

	t.Run("rejects", func(t *testing.T) {
		for _, in := range []string{
			"",
			"1719792000", // bare unix seconds: deliberately not a form
			"-24h",       // a negative window bound is meaningless
			"7x",
			"garbage",
			"2026-13-45",
			"2026-07-15T10:00:00", // RFC3339 requires a zone
		} {
			if got, err := parseTimeBound(in, now); err == nil {
				t.Errorf("parseTimeBound(%q) = %d, want error", in, got)
			}
		}
	})
}

// artTestStore builds and commits a small store used by the `drr art` tests:
// two feeds (news/tech), five interleaved articles with ids 0..4 in one batch.
// Content is padded so the members are not trivially small. Returns a fresh
// handle opened after the commit and that handle's two feeds.
func artTestStore(t *testing.T) (*testDB, *Feed, *Feed) {
	t.Helper()
	db, _ := setupTestDB(t)
	f0 := &Feed{Title: "News feed", URL: "https://n.example/f", Tag: "news"}
	f1 := &Feed{Title: "Tech feed", URL: "https://t.example/f", Tag: "tech"}
	seedFeed(t, db, f0)
	seedFeed(t, db, f1)
	pad := strings.Repeat("x", 700)
	putArticles(t,
		&Item{Feed: f0, Title: "a0", Content: pad, Link: "l0", Published: 100},
		&Item{Feed: f1, Title: "a1", Content: pad, Link: "l1", Published: 101},
		&Item{Feed: f0, Title: "a2", Content: pad, Link: "l2", Published: 102},
		&Item{Feed: f1, Title: "a3", Content: pad, Link: "l3", Published: 103},
		&Item{Feed: f0, Title: "a4", Content: pad, Link: "l4", Published: 104, Lang: "es"},
	)
	fresh := reopenDB(t)
	return fresh, fresh.Feeds()[f0.id], fresh.Feeds()[f1.id]
}

// artRun runs an ArtCmd against the committed store (which it reopens
// read-only) and decodes the JSON it prints.
func artRun(t *testing.T, cmd *ArtCmd) articlesOutput {
	t.Helper()
	var out articlesOutput
	raw := captureOutput(t, func() {
		if err := cmd.Run(); err != nil {
			t.Fatalf("ArtCmd.Run: %v", err)
		}
	})
	if err := jsonx.Unmarshal([]byte(raw), &out); err != nil {
		t.Fatalf("decode art output: %v (raw: %q)", err, raw)
	}
	return out
}

func artTitles(out articlesOutput) []string {
	titles := make([]string, len(out.Articles))
	for i, a := range out.Articles {
		titles[i] = a.Title
	}
	return titles
}

// TestArtListNewestFirst covers the un-filtered read path: articles come back
// in descending id order (newest first) with content loaded, Total is the
// full count, and no next_cursor is emitted when the page isn't full.
func TestArtListNewestFirst(t *testing.T) {
	artTestStore(t)

	out := artRun(t, &ArtCmd{Limit: 50})
	if out.Total != 5 {
		t.Errorf("Total = %d, want 5", out.Total)
	}
	if want := []string{"a4", "a3", "a2", "a1", "a0"}; !slices.Equal(artTitles(out), want) {
		t.Errorf("titles = %v, want %v (newest-first)", artTitles(out), want)
	}
	// Idx (the article id) strictly descending; content + link read from the bodies.
	for i, a := range out.Articles {
		if i > 0 && out.Articles[i-1].Idx <= a.Idx {
			t.Errorf("Idx not strictly descending at %d: %d then %d", i, out.Articles[i-1].Idx, a.Idx)
		}
		if a.Content == "" {
			t.Errorf("article %q has empty content (loadContent didn't fill it)", a.Title)
		}
	}
	if out.Articles[0].Link != "l4" {
		t.Errorf("newest link = %q, want l4", out.Articles[0].Link)
	}
	// Lang rides the embedded ArticleData ("g") through the body write, read-back,
	// and the printed JSON — present when stamped, absent otherwise.
	if out.Articles[0].Lang != "es" {
		t.Errorf("newest Lang = %q, want es", out.Articles[0].Lang)
	}
	if out.Articles[1].Lang != "" {
		t.Errorf("a3 Lang = %q, want empty (never stamped)", out.Articles[1].Lang)
	}
	if out.NextCursor != nil {
		t.Errorf("NextCursor = %v, want nil (page not full)", *out.NextCursor)
	}
}

// TestArtListFilters covers the -i (feed id) and -g (tag) filter-set build and
// filteredTotal accounting: each restricts the result set and Total to the
// matching feed's live articles.
func TestArtListFilters(t *testing.T) {
	artTestStore(t)

	t.Run("by feed id", func(t *testing.T) {
		out := artRun(t, &ArtCmd{ID: []int{1}, Limit: 50})
		if want := []string{"a3", "a1"}; !slices.Equal(artTitles(out), want) {
			t.Errorf("titles = %v, want %v (feed 1 only)", artTitles(out), want)
		}
		if out.Total != 2 {
			t.Errorf("Total = %d, want 2", out.Total)
		}
	})

	t.Run("by tag", func(t *testing.T) {
		out := artRun(t, &ArtCmd{Tag: []string{"news"}, Limit: 50})
		if want := []string{"a4", "a2", "a0"}; !slices.Equal(artTitles(out), want) {
			t.Errorf("titles = %v, want %v (tag news = feed 0)", artTitles(out), want)
		}
		if out.Total != 3 {
			t.Errorf("Total = %d, want 3", out.Total)
		}
	})
}

// TestArtListCursorPagination walks the whole store two-at-a-time via --before,
// asserting the next_cursor contract: it is the lowest id returned, is
// emitted only while a full page (len==limit) with a positive lastID is
// produced, and drives the following page's --before cursor.
func TestArtListCursorPagination(t *testing.T) {
	artTestStore(t)

	// Page 1: newest two (chron 4,3). Full page → cursor = 3.
	p1 := artRun(t, &ArtCmd{Limit: 2})
	if want := []string{"a4", "a3"}; !slices.Equal(artTitles(p1), want) {
		t.Fatalf("page1 titles = %v, want %v", artTitles(p1), want)
	}
	if p1.Total != 5 {
		t.Errorf("page1 Total = %d, want 5 (full store)", p1.Total)
	}
	if p1.NextCursor == nil || *p1.NextCursor != 3 {
		t.Fatalf("page1 NextCursor = %v, want 3", p1.NextCursor)
	}

	// Page 2: chron 2,1. Full page → cursor = 1.
	p2 := artRun(t, &ArtCmd{Limit: 2, Before: p1.NextCursor})
	if want := []string{"a2", "a1"}; !slices.Equal(artTitles(p2), want) {
		t.Fatalf("page2 titles = %v, want %v", artTitles(p2), want)
	}
	if p2.NextCursor == nil || *p2.NextCursor != 1 {
		t.Fatalf("page2 NextCursor = %v, want 1", p2.NextCursor)
	}

	// Page 3: chron 0 only. Not a full page → no cursor.
	p3 := artRun(t, &ArtCmd{Limit: 2, Before: p2.NextCursor})
	if want := []string{"a0"}; !slices.Equal(artTitles(p3), want) {
		t.Fatalf("page3 titles = %v, want %v", artTitles(p3), want)
	}
	if p3.NextCursor != nil {
		t.Errorf("page3 NextCursor = %v, want nil (last, partial page)", *p3.NextCursor)
	}
}

// TestArtListFilteredTotalVsLimit pins filteredTotal (all matching, ignoring the
// page window) diverging from the returned page (capped by --limit), and the
// cursor pointing at the last returned match rather than the last raw chron.
func TestArtListFilteredTotalVsLimit(t *testing.T) {
	artTestStore(t)

	out := artRun(t, &ArtCmd{Tag: []string{"news"}, Limit: 2})
	if want := []string{"a4", "a2"}; !slices.Equal(artTitles(out), want) {
		t.Fatalf("titles = %v, want %v (news, first page of 2)", artTitles(out), want)
	}
	if out.Total != 3 {
		t.Errorf("Total = %d, want 3 (all news articles, not just the page)", out.Total)
	}
	if out.NextCursor == nil || *out.NextCursor != 2 {
		t.Fatalf("NextCursor = %v, want 2 (last returned match, skipping feed-1 chron 3)", out.NextCursor)
	}
}

// artCycleTimes are the fetch-cycle stamps artTimeStore commits, one per
// cycle. fetched_at is chron-monotone (one stamp per cycle, applied to the
// whole batch), which is what makes a --since/--until window a contiguous
// chron range.
var artCycleTimes = []time.Time{
	time.Date(2026, 7, 1, 0, 0, 0, 0, time.UTC),
	time.Date(2026, 7, 2, 0, 0, 0, 0, time.UTC),
	time.Date(2026, 7, 3, 0, 0, 0, 0, time.UTC),
}

// artTimeStore commits three fetch cycles of two articles each (one per feed),
// so ids 0..5 carry three distinct fetched_at stamps: a0,a1 | b0,b1 | c0,c1.
// Index 0 is the news feed, 1 the tech feed. Returns a fresh handle opened
// after the commits and that handle's two feeds.
func artTimeStore(t *testing.T) (*testDB, *Feed, *Feed) {
	t.Helper()
	db, _ := setupTestDB(t)
	f0 := &Feed{Title: "News feed", URL: "https://n.example/f", Tag: "news"}
	f1 := &Feed{Title: "Tech feed", URL: "https://t.example/f", Tag: "tech"}
	seedFeed(t, db, f0)
	seedFeed(t, db, f1)
	for i, name := range []string{"a", "b", "c"} {
		putArticlesAt(t, artCycleTimes[i].Unix(),
			&Item{Feed: f0, Title: name + "0", Content: "body", Link: "l"},
			&Item{Feed: f1, Title: name + "1", Content: "body", Link: "l"})
	}
	fresh := reopenDB(t)
	return fresh, fresh.Feeds()[f0.id], fresh.Feeds()[f1.id]
}

// artStamp renders a cycle time as an RFC3339 --since/--until value.
func artStamp(i int) string { return artCycleTimes[i].Format(time.RFC3339) }

// artRunErr runs an ArtCmd expecting a hard error, and returns it.
func artRunErr(t *testing.T, cmd *ArtCmd) error {
	t.Helper()
	err := cmd.Run()
	if err == nil {
		t.Fatal("ArtCmd.Run: want error, got nil")
	}
	return err
}

// TestArtListSince pins the --since half of the window: the bound is
// inclusive, so the cycle stamped exactly at it is kept, and Total counts the
// window rather than the whole store.
func TestArtListSince(t *testing.T) {
	artTimeStore(t)

	out := artRun(t, &ArtCmd{Limit: 50, Since: artStamp(1)})
	if want := []string{"c1", "c0", "b1", "b0"}; !slices.Equal(artTitles(out), want) {
		t.Errorf("titles = %v, want %v (cycles 1-2, newest first)", artTitles(out), want)
	}
	if out.Total != 4 {
		t.Errorf("Total = %d, want 4 (window only, not the 6-article store)", out.Total)
	}
}

// TestArtListUntil pins the --until half: exclusive, so the cycle stamped
// exactly at the bound is dropped.
func TestArtListUntil(t *testing.T) {
	artTimeStore(t)

	out := artRun(t, &ArtCmd{Limit: 50, Until: artStamp(1)})
	if want := []string{"a1", "a0"}; !slices.Equal(artTitles(out), want) {
		t.Errorf("titles = %v, want %v (cycle 0 only, newest first)", artTitles(out), want)
	}
	if out.Total != 2 {
		t.Errorf("Total = %d, want 2", out.Total)
	}
}

// TestArtListWindow pins both bounds together: the half-open [since, until)
// window keeps the cycle at --since and drops the one at --until, so
// consecutive windows compose without overlap.
func TestArtListWindow(t *testing.T) {
	artTimeStore(t)

	out := artRun(t, &ArtCmd{Limit: 50, Since: artStamp(1), Until: artStamp(2)})
	if want := []string{"b1", "b0"}; !slices.Equal(artTitles(out), want) {
		t.Errorf("titles = %v, want %v (single cycle)", artTitles(out), want)
	}
	if out.Total != 2 {
		t.Errorf("Total = %d, want 2", out.Total)
	}
}

// TestArtListWindowEmpty covers a valid window no article falls in: an empty
// page, not an error.
func TestArtListWindowEmpty(t *testing.T) {
	artTimeStore(t)

	out := artRun(t, &ArtCmd{Limit: 50, Since: "2026-08-01T00:00:00Z"})
	if len(out.Articles) != 0 || out.Total != 0 {
		t.Errorf("out = %+v, want an empty page with Total 0", out)
	}
	if out.NextCursor != nil {
		t.Errorf("NextCursor = %v, want nil", *out.NextCursor)
	}
}

// TestArtListWindowWithFilter pins the window composing with -g: both narrow
// the same result set and the same Total.
func TestArtListWindowWithFilter(t *testing.T) {
	artTimeStore(t)

	out := artRun(t, &ArtCmd{Limit: 50, Tag: []string{"news"}, Since: artStamp(1)})
	if want := []string{"c0", "b0"}; !slices.Equal(artTitles(out), want) {
		t.Errorf("titles = %v, want %v (news feed within the window)", artTitles(out), want)
	}
	if out.Total != 2 {
		t.Errorf("Total = %d, want 2", out.Total)
	}
}

// TestArtListWindowPaging pins --before paging staying inside the window: the
// cursor never walks below the --since bound.
func TestArtListWindowPaging(t *testing.T) {
	artTimeStore(t)

	p1 := artRun(t, &ArtCmd{Limit: 2, Since: artStamp(1)})
	if want := []string{"c1", "c0"}; !slices.Equal(artTitles(p1), want) {
		t.Fatalf("page1 titles = %v, want %v", artTitles(p1), want)
	}
	if p1.Total != 4 {
		t.Errorf("page1 Total = %d, want 4 (whole window)", p1.Total)
	}
	if p1.NextCursor == nil {
		t.Fatal("page1 NextCursor = nil, want a cursor (full page)")
	}

	p2 := artRun(t, &ArtCmd{Limit: 2, Since: artStamp(1), Before: p1.NextCursor})
	if want := []string{"b1", "b0"}; !slices.Equal(artTitles(p2), want) {
		t.Fatalf("page2 titles = %v, want %v", artTitles(p2), want)
	}

	// Page 3 would cross below the window: it must come back empty, never
	// leaking cycle-0 articles.
	if p2.NextCursor != nil {
		p3 := artRun(t, &ArtCmd{Limit: 2, Since: artStamp(1), Before: p2.NextCursor})
		if len(p3.Articles) != 0 {
			t.Errorf("page3 titles = %v, want none (window exhausted)", artTitles(p3))
		}
	}
}

// TestArtListWindowInverted pins since >= until as a hard error rather than a
// silently empty result — with an exclusive --until, equality is a provably
// empty window too.
func TestArtListWindowInverted(t *testing.T) {
	artTimeStore(t)

	err := artRunErr(t, &ArtCmd{Limit: 50, Since: artStamp(2), Until: artStamp(0)})
	if !strings.Contains(err.Error(), "since") {
		t.Errorf("error = %v, want it to name --since/--until", err)
	}
	err = artRunErr(t, &ArtCmd{Limit: 50, Since: artStamp(1), Until: artStamp(1)})
	if !strings.Contains(err.Error(), "since") {
		t.Errorf("error = %v, want since == until to be the same hard error", err)
	}
}

// TestArtListWindowBadValue pins an unparseable bound failing the command —
// on both flags, each error naming the flag it came from.
func TestArtListWindowBadValue(t *testing.T) {
	artTimeStore(t)

	err := artRunErr(t, &ArtCmd{Limit: 50, Since: "last tuesday"})
	if !strings.Contains(err.Error(), "--since") {
		t.Errorf("error = %v, want it to name --since", err)
	}
	err = artRunErr(t, &ArtCmd{Limit: 50, Until: "last tuesday"})
	if !strings.Contains(err.Error(), "--until") {
		t.Errorf("error = %v, want it to name --until", err)
	}
}

// TestArtListWindowBeforeAboveCeiling pins --before being clamped DOWN to the
// window ceiling: a cursor taken from an unwindowed page sits above --until, and
// paging from it must still start at the newest in-window article rather than
// leaking the ones above the bound.
func TestArtListWindowBeforeAboveCeiling(t *testing.T) {
	artTimeStore(t)

	above := 6 // one past the newest chron in the store
	out := artRun(t, &ArtCmd{Limit: 50, Until: artStamp(2), Before: &above})
	if want := []string{"b1", "b0", "a1", "a0"}; !slices.Equal(artTitles(out), want) {
		t.Errorf("titles = %v, want %v (cursor clamped to the --until ceiling)", artTitles(out), want)
	}
	if out.Total != 4 {
		t.Errorf("Total = %d, want 4", out.Total)
	}
}

// artQueryStore commits three fetch cycles of two articles each, titled so the
// -q needle exercises the folding contract: accents, case, and a substring that
// is not a whole word. Index 0 is the news feed, 1 the tech feed; the "Café"
// family spans all three cycles so a query composes with a window and paging.
func artQueryStore(t *testing.T) *testDB {
	t.Helper()
	db, _ := setupTestDB(t)
	f0 := &Feed{Title: "News feed", URL: "https://n.example/f", Tag: "news"}
	f1 := &Feed{Title: "Tech feed", URL: "https://t.example/f", Tag: "tech"}
	seedFeed(t, db, f0)
	seedFeed(t, db, f1)
	titles := [][2]string{
		{"Café society", "unrelated one"},   // cycle 0: ids 0,1
		{"CAFETERIA hours", "Le Café noir"}, // cycle 1: ids 2,3
		{"unrelated two", "cafe latte"},     // cycle 2: ids 4,5
	}
	for i, pair := range titles {
		putArticlesAt(t, artCycleTimes[i].Unix(),
			&Item{Feed: f0, Title: pair[0], Content: "body", Link: "l"},
			&Item{Feed: f1, Title: pair[1], Content: "body", Link: "l"})
	}
	return reopenDB(t)
}

// TestArtListQueryFold covers the -q title filter: the needle and every title
// fold through engine.Fold (the shared search contract), so the match is
// accent- and case-insensitive and lands on substrings, not just whole words;
// Total counts the matches inside the window rather than the articles in it;
// and the filter composes with -g, --since/--until and --before paging. A
// query that folds to nothing is a hard error, never a match-everything.
func TestArtListQueryFold(t *testing.T) {
	artQueryStore(t)

	t.Run("accent and case insensitive", func(t *testing.T) {
		out := artRun(t, &ArtCmd{Limit: 50, Query: "cafe"})
		want := []string{"cafe latte", "Le Café noir", "CAFETERIA hours", "Café society"}
		if !slices.Equal(artTitles(out), want) {
			t.Errorf("titles = %v, want %v", artTitles(out), want)
		}
		if out.Total != 4 {
			t.Errorf("Total = %d, want 4 (matches, not the 6-article store)", out.Total)
		}
		// The needle folds too: an accented, upper-cased query is the same query.
		if alt := artRun(t, &ArtCmd{Limit: 50, Query: "CAFÉ"}); !slices.Equal(artTitles(alt), want) {
			t.Errorf("titles for %q = %v, want %v (the needle folds as well)", "CAFÉ", artTitles(alt), want)
		}
	})

	t.Run("no match", func(t *testing.T) {
		out := artRun(t, &ArtCmd{Limit: 50, Query: "zzz"})
		if len(out.Articles) != 0 || out.Total != 0 {
			t.Errorf("out = %+v, want an empty page with Total 0", out)
		}
	})

	t.Run("composes with the feed filter", func(t *testing.T) {
		out := artRun(t, &ArtCmd{Limit: 50, Query: "cafe", Tag: []string{"news"}})
		if want := []string{"CAFETERIA hours", "Café society"}; !slices.Equal(artTitles(out), want) {
			t.Errorf("titles = %v, want %v (news feed only)", artTitles(out), want)
		}
		if out.Total != 2 {
			t.Errorf("Total = %d, want 2", out.Total)
		}
	})

	t.Run("Total counts matches inside the window", func(t *testing.T) {
		// Cycles 1-2 only: three of the store's four "cafe" articles.
		out := artRun(t, &ArtCmd{Limit: 50, Query: "cafe", Since: artStamp(1)})
		want := []string{"cafe latte", "Le Café noir", "CAFETERIA hours"}
		if !slices.Equal(artTitles(out), want) {
			t.Errorf("titles = %v, want %v", artTitles(out), want)
		}
		if out.Total != 3 {
			t.Errorf("Total = %d, want 3 (window matches, excluding chron 0)", out.Total)
		}
		// The exclusive --until half narrows it to a single cycle.
		out = artRun(t, &ArtCmd{Limit: 50, Query: "cafe", Since: artStamp(1), Until: artStamp(2)})
		if want := []string{"Le Café noir", "CAFETERIA hours"}; !slices.Equal(artTitles(out), want) {
			t.Errorf("titles = %v, want %v (single cycle)", artTitles(out), want)
		}
		if out.Total != 2 {
			t.Errorf("Total = %d, want 2", out.Total)
		}
	})

	t.Run("paging with --before", func(t *testing.T) {
		// Total stays the full match count on every page, while the cursor
		// skips the non-matching entries between two matches.
		p1 := artRun(t, &ArtCmd{Limit: 2, Query: "cafe"})
		if want := []string{"cafe latte", "Le Café noir"}; !slices.Equal(artTitles(p1), want) {
			t.Fatalf("page1 titles = %v, want %v", artTitles(p1), want)
		}
		if p1.Total != 4 {
			t.Errorf("page1 Total = %d, want 4 (all matches, not the page)", p1.Total)
		}
		if p1.NextCursor == nil || *p1.NextCursor != 3 {
			t.Fatalf("page1 NextCursor = %v, want 3 (last returned match)", p1.NextCursor)
		}

		p2 := artRun(t, &ArtCmd{Limit: 2, Query: "cafe", Before: p1.NextCursor})
		if want := []string{"CAFETERIA hours", "Café society"}; !slices.Equal(artTitles(p2), want) {
			t.Fatalf("page2 titles = %v, want %v", artTitles(p2), want)
		}
		if p2.Total != 4 {
			t.Errorf("page2 Total = %d, want 4 (the match count is page-independent)", p2.Total)
		}
		// Page 2 ends on chron 0, which the pre-existing `lastID > 0` cursor
		// guard suppresses — the query doesn't change that contract.
		if p2.NextCursor != nil {
			t.Errorf("page2 NextCursor = %v, want nil (last match is chron 0)", *p2.NextCursor)
		}
	})

	t.Run("query composed with the window and paging", func(t *testing.T) {
		p1 := artRun(t, &ArtCmd{Limit: 1, Query: "cafe", Since: artStamp(1)})
		if want := []string{"cafe latte"}; !slices.Equal(artTitles(p1), want) {
			t.Fatalf("page1 titles = %v, want %v", artTitles(p1), want)
		}
		if p1.Total != 3 {
			t.Errorf("page1 Total = %d, want 3 (window matches)", p1.Total)
		}
		p2 := artRun(t, &ArtCmd{Limit: 1, Query: "cafe", Since: artStamp(1), Before: p1.NextCursor})
		if want := []string{"Le Café noir"}; !slices.Equal(artTitles(p2), want) {
			t.Fatalf("page2 titles = %v, want %v", artTitles(p2), want)
		}
		p3 := artRun(t, &ArtCmd{Limit: 1, Query: "cafe", Since: artStamp(1), Before: p2.NextCursor})
		if want := []string{"CAFETERIA hours"}; !slices.Equal(artTitles(p3), want) {
			t.Fatalf("page3 titles = %v, want %v", artTitles(p3), want)
		}
		// Paging never walks below the --since bound to reach "Café society".
		if p3.NextCursor != nil {
			p4 := artRun(t, &ArtCmd{Limit: 1, Query: "cafe", Since: artStamp(1), Before: p3.NextCursor})
			if len(p4.Articles) != 0 {
				t.Errorf("page4 titles = %v, want none (window exhausted)", artTitles(p4))
			}
		}
	})

	t.Run("unsearchable query is a hard error", func(t *testing.T) {
		err := artRunErr(t, &ArtCmd{Limit: 50, Query: "!!!"})
		if !strings.Contains(err.Error(), "nothing to search") {
			t.Errorf("error = %v, want a punctuation-only query refused", err)
		}
	})
}

// TestArtListEmptyStore covers the total==0 short-circuit.
func TestArtListEmptyStore(t *testing.T) {
	setupTestDB(t)
	out := artRun(t, &ArtCmd{Limit: 50})
	if out.Total != 0 || len(out.Articles) != 0 {
		t.Errorf("empty store = %+v, want zero articles", out)
	}
}

// TestArtListCategory pins --category: a branch id lists that branch's
// articles, -1 the ones in none, and it intersects with -i (D136).
func TestArtListCategory(t *testing.T) {
	_, f0, _ := artTestStore(t)
	br := addBranches(t, "world")
	sortInto(t, map[int64][]int64{0: {br["world"]}, 1: {br["world"]}, 2: {br["world"]}, 3: nil, 4: nil})

	out := artRun(t, &ArtCmd{Limit: 50, Category: new(br["world"])})
	if want := []string{"a2", "a1", "a0"}; !slices.Equal(artTitles(out), want) || out.Total != 3 {
		t.Errorf("--category world: %v total %d; want %v, 3", artTitles(out), out.Total, want)
	}
	out = artRun(t, &ArtCmd{Limit: 50, Category: new(int64(-1))})
	if want := []string{"a4", "a3"}; !slices.Equal(artTitles(out), want) || out.Total != 2 {
		t.Errorf("--category -1: %v total %d; want %v, 2", artTitles(out), out.Total, want)
	}
	out = artRun(t, &ArtCmd{Limit: 50, Category: new(br["world"]), ID: []int{f0.id}})
	if want := []string{"a2", "a0"}; !slices.Equal(artTitles(out), want) || out.Total != 2 {
		t.Errorf("--category world -i f0: %v total %d; want %v, 2", artTitles(out), out.Total, want)
	}
	artRunErr(t, &ArtCmd{Limit: 50, Category: new(int64(99))})

	// The flag parses as `drr art --category N`.
	cli, _, err := parseCLI(t, "-o", globals.Store, "art", "--category=-1")
	if err != nil || cli.Art.Category == nil || *cli.Art.Category != -1 {
		t.Fatalf("parse --category -1: %+v, %v", cli.Art.Category, err)
	}
}
