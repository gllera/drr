package engine

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

func stateOf(t *testing.T, s *Store) State {
	t.Helper()
	var st State
	mustRead(t, s, func(tx *Tx) (err error) { st, err = tx.State(ctx); return err })
	return st
}

func savedLane(t *testing.T, s *Store) SetPage {
	t.Helper()
	var p SetPage
	mustRead(t, s, func(tx *Tx) (err error) { p, err = tx.ListSaved(ctx); return err })
	return p
}

func save(t *testing.T, s *Store, id int64, on bool) {
	t.Helper()
	mustWrite(t, s, func(tx *Tx) error { _, _, err := tx.SetSaved(ctx, id, on); return err })
}

// The empty store (design §11.2 q3): last_id −1, no feeds, saved or rules,
// every slice non-nil.
func TestStateOfAnEmptyStore(t *testing.T) {
	s := openT(t, Options{})
	st := stateOf(t, s)
	if st.LastID != -1 || st.Gen != 0 || st.RGen != 0 || st.FetchedAt != 0 || st.Instance != s.Instance() {
		t.Errorf("empty state = %+v", st)
	}
	if st.Feeds == nil || st.Saved == nil || st.Watch == nil || len(st.Feeds)+len(st.Saved)+len(st.Watch) != 0 {
		t.Errorf("feeds %#v saved %#v watch %#v, want three empty non-nil slices", st.Feeds, st.Saved, st.Watch)
	}
	if p := savedLane(t, s); p.Cards == nil || len(p.Cards) != 0 || p.Truncated {
		t.Errorf("empty saved lane = %+v", p)
	}
}

// Every reader-facing field comes from the feed row; total and unread are the
// counters, which equal a recount, and so are the unread buckets, all
// unscored here (D189).
func TestStateCarriesTheFeedRows(t *testing.T) {
	s := openT(t, Options{})
	a := addFeed(t, s, "https://s.example/a", func(f *NewFeed) {
		f.Title, f.Tag, f.NoTitle, f.ExpireDays = "Feed A", "news", true, 7
		f.Watermark, f.FetchError, f.LastOK, f.FailStreak, f.LastNew = 11, "boom", 12, 3, 13
		f.Recipe, f.Pipe, f.Secrets, f.DedupDays = "r", []string{"#minify"}, []string{"tg"}, 5
	})
	b := addFeed(t, s, "https://s.example/b")
	setRule(t, s, "x", "title=/x/", 99)
	r := phase(t, s, 1000, a, "x1", "two", "x3")
	phase(t, s, 1001, b, "four")
	mark(t, s, true, r.IDs[0])
	save(t, s, r.IDs[2], true)
	st := stateOf(t, s)
	if st.LastID != 3 || st.Gen != settingsOf(t, s).Gen || st.RGen != 2 || st.FetchedAt != 1001 {
		t.Errorf("state header = last_id %d gen %d rgen %d fetched_at %d", st.LastID, st.Gen, st.RGen, st.FetchedAt)
	}
	if len(st.Feeds) != 2 || st.Feeds[0].ID != a || st.Feeds[1].ID != b {
		t.Fatalf("feeds = %+v, want a then b", st.Feeds)
	}
	fa := feedRow(t, s, a)
	want := StateFeed{ID: a, Title: "Feed A", URL: "https://s.example/a", Tag: "news", NoTitle: true, ExpireDays: 7,
		Watermark: 11, FetchError: "boom", LastOK: 12, FailStreak: 3, LastNew: 13,
		ContentBytes: fa.ContentBytes, AssetBytes: fa.AssetBytes, Total: 3, Unread: 2, UT: Buckets{2, 0, 0, 0, 0}}
	if st.Feeds[0] != want {
		t.Errorf("feed a = %+v\nwant %+v", st.Feeds[0], want)
	}
	if fb := st.Feeds[1]; fb.Tag != "" || fb.FetchError != "" || fb.Total != 1 || fb.Unread != 1 || fb.ContentBytes == 0 {
		t.Errorf("feed b = %+v", fb)
	}
	if !slices.Equal(st.Saved, []int64{r.IDs[2]}) {
		t.Errorf("saved = %v", st.Saved)
	}
	if len(st.Watch) != 1 || st.Watch[0] != (WatchRule{Name: "x", Spec: "title=/x/", Since: 99, Total: 2, Unread: 1, UT: Buckets{1, 0, 0, 0, 0}}) {
		t.Errorf("watch = %+v", st.Watch)
	}
	if bad := recountSQL(t, s); len(bad) > 0 {
		t.Errorf("counters drifted: %v", bad)
	}
}

// The reader-facing read takes no config column: recipes, ingest/pipe
// commands, secret scopes, dedup tuning and fetch validators stay private
// (the leak-shrinker survives the move to a private API).
func TestStateReadsNoConfigColumns(t *testing.T) {
	for _, col := range []string{"recipe", "ingest", "pipe", "secrets", "dd", "dt", "etag", "last_modified", "created_at"} {
		for _, field := range strings.FieldsFunc(stateFeedsSQL, func(r rune) bool { return r == ',' || r == ' ' || r == '\n' || r == '(' || r == ')' }) {
			if field == col {
				t.Errorf("stateFeedsSQL reads %s", col)
			}
		}
	}
}

// ★ Saved: save order, a re-save keeps its place, an unsave then a save moves
// to the back; the lane and the state list agree.
func TestSavedOrder(t *testing.T) {
	s := openT(t, Options{})
	feed := addFeed(t, s, "https://s.example/f")
	r := phase(t, s, 1000, feed, "zero", "one", "two", "three")
	for _, id := range []int64{2, 0, 3} {
		save(t, s, r.IDs[id], true)
	}
	save(t, s, r.IDs[0], true)  // keeps its place
	save(t, s, r.IDs[2], false) // leaves the queue
	save(t, s, r.IDs[1], false) // a no-op
	save(t, s, r.IDs[2], true)  // back at the end
	want := []int64{0, 3, 2}
	if p := savedLane(t, s); !slices.Equal(cardIDs(p.Cards), want) || p.Truncated {
		t.Errorf("saved lane = %v (truncated %v), want %v", cardIDs(p.Cards), p.Truncated, want)
	}
	if st := stateOf(t, s); !slices.Equal(st.Saved, want) {
		t.Errorf("state saved = %v, want %v", st.Saved, want)
	}
	p := savedLane(t, s)
	if c := p.Cards[0]; c.Feed != feed || c.Title != "zero" || c.W != 1000 || c.Read {
		t.Errorf("saved card = %+v", c)
	}
	if st := settingsOf(t, s); p.Gen != st.Gen || p.RGen != st.RGen {
		t.Errorf("saved lane gen/rgen %d/%d, settings %d/%d", p.Gen, p.RGen, st.Gen, st.RGen)
	}
}

// The saved lane returns the queue front, SavedCap cards, and says when the
// queue is longer; the state list is always complete.
func TestSavedLaneTruncatesAtTheCap(t *testing.T) {
	t.Parallel()
	s := openT(t, Options{})
	feed := addFeed(t, s, "https://s.example/f")
	titles := make([]string, SavedCap+1)
	for i := range titles {
		titles[i] = fmt.Sprint("t", i)
	}
	r := phase(t, s, 1000, feed, titles...)
	order := slices.Clone(r.IDs)
	slices.Reverse(order) // save newest first: save order is not id order
	mustWrite(t, s, func(tx *Tx) error {
		for _, id := range order[:SavedCap] {
			if _, _, err := tx.SetSaved(ctx, id, true); err != nil {
				return err
			}
		}
		return nil
	})
	if p := savedLane(t, s); len(p.Cards) != SavedCap || p.Truncated {
		t.Errorf("exactly %d saves: %d cards, truncated %v; want all, not truncated", SavedCap, len(p.Cards), p.Truncated)
	}
	save(t, s, order[SavedCap], true)
	p := savedLane(t, s)
	if len(p.Cards) != SavedCap || !p.Truncated || !slices.Equal(cardIDs(p.Cards), order[:SavedCap]) {
		t.Errorf("%d saves: %d cards, truncated %v, front %v…; want the first %d in save order, truncated",
			SavedCap+1, len(p.Cards), p.Truncated, cardIDs(p.Cards)[:3], SavedCap)
	}
	if st := stateOf(t, s); !slices.Equal(st.Saved, order) {
		t.Errorf("state saved has %d ids, want all %d in save order", len(st.Saved), len(order))
	}
}

func TestPlanStateAndSaved(t *testing.T) {
	t.Parallel()
	runPlanRows(t, planStore(t), []planRow{
		{"state feeds (counters, no article index)", stateFeedsSQL, nil, wantPlan(`SCAN feeds`)},
		// The state's saved list reads each save's feed_id beside its id (D84), so
		// like the saved lane it walks articles_saved and reads one row per save —
		// bounded by the saved count, never by the store.
		{"state saved list", stateSavedSQL, nil, wantPlan(`SEARCH articles USING (COVERING )?INDEX articles_saved \(saved>\?\)`)},
		{"saved lane", savedLaneSQL, []any{SavedCap + 1}, wantPlan(`SEARCH a USING (COVERING )?INDEX articles_saved \(saved>\?\)`)},
	})
}

// D84: SavedFeeds is Saved's parallel array — each saved article's feed id in
// save order, feed 0 included — and an empty non-nil slice on an empty store.
func TestStateSavedFeedsParallelsSaved(t *testing.T) {
	s := openT(t, Options{})
	if st := stateOf(t, s); st.SavedFeeds == nil || len(st.SavedFeeds) != 0 {
		t.Errorf("empty store's SavedFeeds = %#v, want an empty non-nil slice", st.SavedFeeds)
	}
	a := addFeed(t, s, "https://s.example/a") // feed 0
	b := addFeed(t, s, "https://s.example/b")
	ra := phase(t, s, 1000, a, "a0", "a1")
	rb := phase(t, s, 1001, b, "b0")
	save(t, s, rb.IDs[0], true)
	save(t, s, ra.IDs[1], true)
	save(t, s, ra.IDs[0], true)
	st := stateOf(t, s)
	if want := []int64{rb.IDs[0], ra.IDs[1], ra.IDs[0]}; !slices.Equal(st.Saved, want) {
		t.Fatalf("saved = %v, want %v", st.Saved, want)
	}
	if want := []int64{int64(b), int64(a), int64(a)}; !slices.Equal(st.SavedFeeds, want) {
		t.Errorf("saved feeds = %v, want %v (parallel to saved %v)", st.SavedFeeds, want, st.Saved)
	}
	save(t, s, ra.IDs[1], false)
	if st := stateOf(t, s); len(st.SavedFeeds) != len(st.Saved) || !slices.Equal(st.SavedFeeds, []int64{int64(b), int64(a)}) {
		t.Errorf("after an unsave: saved %v, saved feeds %v, want the pair to stay parallel", st.Saved, st.SavedFeeds)
	}
}

// State lists the live branches depth first with their counters, the
// sentinel's apart, and carries cgen (D136).
func TestStateCarriesCategories(t *testing.T) {
	s, _ := sortStore(t, 3)
	if st := stateOf(t, s); st.Categories == nil || len(st.Categories) != 0 || st.Uncategorized.Total != 0 || st.Uncategorized.Unread != 0 {
		t.Fatalf("empty tree state: categories %#v uncategorized %+v", st.Categories, st.Uncategorized)
	}
	offers := addCat(t, s, TopLevel, "offers")
	shoes := addCat(t, s, offers, "shoes")
	spain := addCat(t, s, TopLevel, "spain")
	applySorts(t, s, treeVersion(t, s),
		SortVerdict{ID: 0, Categories: []int64{shoes}}, SortVerdict{ID: 1, Categories: []int64{spain}}, SortVerdict{ID: 2})
	mark(t, s, true, 0)

	st := stateOf(t, s)
	var order []int64
	for _, c := range st.Categories {
		order = append(order, c.ID)
	}
	if want := []int64{offers, shoes, spain}; !slices.Equal(order, want) {
		t.Fatalf("categories order = %v, want %v", order, want)
	}
	for _, c := range st.Categories {
		want := map[int64][2]int64{offers: {1, 0}, shoes: {1, 0}, spain: {1, 1}}[c.ID]
		if got := [2]int64{c.Total, c.Unread}; got != want {
			t.Errorf("category %d total/unread = %v, want %v", c.ID, got, want)
		}
	}
	if st.Uncategorized.Total != 1 || st.Uncategorized.Unread != 1 {
		t.Errorf("uncategorized = %+v, want 1/1", st.Uncategorized)
	}
	if st.CGen != cgenOf(t, s) {
		t.Errorf("State.CGen = %d, settings row %d", st.CGen, cgenOf(t, s))
	}
}
