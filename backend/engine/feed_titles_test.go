package engine

import (
	"reflect"
	"testing"
)

func TestFeedTitlesSince(t *testing.T) {
	s := openT(t, Options{})
	a := addFeed(t, s, "https://a.example/f")
	b := addFeed(t, s, "https://b.example/f")
	titles := func(feed int, at int64) (rows []TitleRow) {
		mustRead(t, s, func(tx *Tx) (err error) { rows, err = tx.FeedTitlesSince(ctx, feed, at); return err })
		return rows
	}
	if rows := titles(a, 0); len(rows) != 0 {
		t.Errorf("empty feed: %v, want none", rows)
	}
	phase(t, s, 100, a, "a0", "a1")
	phase(t, s, 200, b, "b0")
	phase(t, s, 300, a, "a2")
	for _, c := range []struct {
		feed int
		at   int64
		want []TitleRow
	}{
		{a, 99, []TitleRow{{0, "a0", 100}, {1, "a1", 100}, {3, "a2", 300}}},
		{a, 100, []TitleRow{{3, "a2", 300}}}, // strictly after
		{a, 300, nil},
		{b, 100, []TitleRow{{2, "b0", 200}}}, // another feed's rows are not returned
	} {
		got := titles(c.feed, c.at)
		if !reflect.DeepEqual(got, c.want) && (len(got) != 0 || len(c.want) != 0) {
			t.Errorf("FeedTitlesSince(%d, %d) = %v, want %v", c.feed, c.at, got, c.want)
		}
	}
}

// D173: the title read is a range of one feed's articles, never a scan
// (a covering-free index range; the order by id may use a temp b-tree).
func TestPlanFeedTitlesSince(t *testing.T) {
	t.Parallel()
	runPlanRows(t, planStore(t), []planRow{
		{"feed titles since", feedTitlesSinceSQL, []any{1, 1000},
			wantPlan(`SEARCH articles USING INDEX articles_feed_fetched \(feed_id=\? AND fetched_at>\?\)`).withTemp()},
	})
}
