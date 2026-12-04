package engine

import (
	"bytes"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"testing"
)

func markLane(t *testing.T, s *Store, l Lane, upto int64) MarkResult {
	t.Helper()
	var r MarkResult
	mustWrite(t, s, func(tx *Tx) (err error) { r, err = tx.MarkLane(ctx, l, upto, 0); return err })
	return r
}

// allCounts is every feed's and rule's stored unread counter: what a lane
// mark must return (D64).
func allCounts(t *testing.T, s *Store) (map[int]int64, map[string]int64) {
	t.Helper()
	feeds, rules := map[int]int64{}, map[string]int64{}
	st := stateOf(t, s)
	for _, f := range st.Feeds {
		feeds[f.ID] = int64(f.Unread)
	}
	for _, r := range st.Watch {
		rules[r.Name] = r.Unread
	}
	return feeds, rules
}

// allCatCounts is every live categories row's stored unread counter, the
// sentinel's under NoCategory: what a lane mark must return (D64,
// D136).
func allCatCounts(t *testing.T, s *Store) map[int64]int64 {
	t.Helper()
	out := map[int64]int64{}
	mustRead(t, s, func(tx *Tx) error {
		rows, err := tx.tx.QueryContext(ctx, `SELECT id, unread FROM categories WHERE gone = 0`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id, n int64
			if err := rows.Scan(&id, &n); err != nil {
				return err
			}
			out[id] = n
		}
		return rows.Err()
	})
	return out
}

// unreadMembers is the lane's unread ids ≤ upto, from plain SQL.
func unreadMembers(t *testing.T, s *Store, l Lane, upto int64) []int64 {
	t.Helper()
	q, args := `SELECT id FROM articles WHERE read = 0 AND id <= ?`, []any{upto}
	switch l.Kind {
	case LaneFeed:
		q, args = q+` AND feed_id = ?`, append(args, l.Feed)
	case LaneTag:
		q, args = q+` AND feed_id IN (SELECT id FROM feeds WHERE tag = ?)`, append(args, l.Name)
	case LaneWatch:
		q, args = q+` AND id IN (SELECT article_id FROM watch_hits WHERE rule = ?)`, append(args, l.Name)
	case LaneCategory:
		q, args = q+` AND id IN (SELECT article_id FROM category_hits WHERE category = ?)`, append(args, l.Category)
	}
	out := []int64{}
	mustRead(t, s, func(tx *Tx) error {
		rows, err := tx.tx.QueryContext(ctx, q+` ORDER BY id`, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id int64
			if err := rows.Scan(&id); err != nil {
				return err
			}
			out = append(out, id)
		}
		return rows.Err()
	})
	return out
}

// markStore: feeds a and b tagged "ab", c untagged; rules x and y; twelve
// articles, some hitting both rules; ids 2 and 7 already read.
func markStore(t *testing.T) (s *Store, a, b, c int) {
	t.Helper()
	s = openT(t, Options{})
	a = addFeed(t, s, "https://m.example/a", func(f *NewFeed) { f.Tag = "ab" })
	b = addFeed(t, s, "https://m.example/b", func(f *NewFeed) { f.Tag = "ab" })
	c = addFeed(t, s, "https://m.example/c")
	setRule(t, s, "x", "title=/x/", 1)
	setRule(t, s, "y", "title=/y/", 1)
	phase(t, s, 1000, a, "x0", "y1", "xy2", "p3")   // 0..3
	phase(t, s, 1001, b, "x4", "xy5", "p6", "y7")   // 4..7
	phase(t, s, 1002, c, "x8", "p9", "xy10", "y11") // 8..11
	mark(t, s, true, 2, 7)
	return s, a, b, c
}

// POST /api/read/lane (spec §4.2): every unread member ≤ upto of each lane
// kind flips, its hits are mirrored for every rule, the counters follow, and
// the result carries every feed's and rule's count (D64).
func TestMarkLaneEachKind(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		lane func(a, b, c int) Lane
		upto int64
	}{
		{"all", func(int, int, int) Lane { return Lane{Kind: LaneAll} }, 9},
		{"f:", func(a, _, _ int) Lane { return Lane{Kind: LaneFeed, Feed: a} }, 3},
		{"f: upto inside", func(_, b, _ int) Lane { return Lane{Kind: LaneFeed, Feed: b} }, 5},
		{"t:", func(int, int, int) Lane { return Lane{Kind: LaneTag, Name: "ab"} }, 6},
		{"w:", func(int, int, int) Lane { return Lane{Kind: LaneWatch, Name: "x"} }, 10},
		{"w: id 0", func(int, int, int) Lane { return Lane{Kind: LaneWatch, Name: "x"} }, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, a, b, cf := markStore(t)
			l := c.lane(a, b, cf)
			want := unreadMembers(t, s, l, c.upto)
			if len(want) == 0 {
				t.Fatalf("premise: %s ≤ %d has no unread member", l, c.upto)
			}
			rgen := settingsOf(t, s).RGen
			got := markLane(t, s, l, c.upto)
			if !slices.Equal(got.Changed, want) {
				t.Errorf("Changed = %v, want %v", got.Changed, want)
			}
			if left := unreadMembers(t, s, l, c.upto); len(left) != 0 {
				t.Errorf("unread members left ≤ upto: %v", left)
			}
			feeds, rules := allCounts(t, s)
			if !maps.Equal(got.Unread, feeds) || !maps.Equal(got.Watch, rules) {
				t.Errorf("counts = %v %v, want every feed and rule %v %v", got.Unread, got.Watch, feeds, rules)
			}
			if want := map[int64]int64{NoCategory: 0}; !maps.Equal(got.Categories, want) {
				t.Errorf("Categories = %v, want the sentinel's count alone (no tree) %v", got.Categories, want)
			}
			if got.RGen != rgen+1 {
				t.Errorf("RGen = %d, want %d", got.RGen, rgen+1)
			}
			if n := hitsMirrorBroken(t, s); n != 0 {
				t.Errorf("%d hits disagree with their article", n)
			}
			if bad := recountSQL(t, s); len(bad) > 0 {
				t.Errorf("counters drifted: %v", bad)
			}
		})
	}
}

// POST /api/read/lane on a category lane (D136): every unread
// member ≤ upto flips — the branch's own hits and the ones rolled up from its
// descendants — every category hit and watch hit of a flipped article is
// mirrored, another branch's included, and the result carries every live
// branch's count, the sentinel's under NoCategory.
func TestMarkLaneCategory(t *testing.T) {
	s, _, _, _ := markStore(t)
	offers := addCat(t, s, TopLevel, "offers")
	clothes := addCat(t, s, offers, "clothes")
	shoes := addCat(t, s, clothes, "shoes")
	spain := addCat(t, s, TopLevel, "spain")
	applySorts(t, s, treeVersion(t, s),
		SortVerdict{ID: 0, Categories: []int64{shoes}}, SortVerdict{ID: 1, Categories: []int64{clothes, spain}},
		SortVerdict{ID: 2, Categories: []int64{offers}}, SortVerdict{ID: 4, Categories: []int64{spain}},
		SortVerdict{ID: 5, Categories: []int64{shoes}}, SortVerdict{ID: 8}, SortVerdict{ID: 9},
		SortVerdict{ID: 10, Categories: []int64{offers}}, SortVerdict{ID: 11, Categories: []int64{shoes}})
	l := Lane{Kind: LaneCategory, Category: offers}
	want := unreadMembers(t, s, l, 10)
	if !slices.Equal(want, []int64{0, 1, 5, 10}) {
		t.Fatalf("premise: %s's unread members ≤ 10 are %v, want [0 1 5 10] (2 is read, 11 is above upto)", l, want)
	}
	spainBefore, yBefore := catCount(t, s, spain), func() WatchRule { r, _ := watchRule(t, s, "y"); return r }()
	rgen := settingsOf(t, s).RGen
	got := markLane(t, s, l, 10)
	if !slices.Equal(got.Changed, want) {
		t.Errorf("Changed = %v, want %v", got.Changed, want)
	}
	if left := unreadMembers(t, s, l, 10); len(left) != 0 {
		t.Errorf("unread members left ≤ upto: %v", left)
	}
	if all := allCatCounts(t, s); !maps.Equal(got.Categories, all) || len(all) != 5 {
		t.Errorf("Categories = %v, want every live branch and the sentinel %v", got.Categories, all)
	}
	if after := catCount(t, s, spain); after[1] != spainBefore[1]-1 || got.Categories[spain] != after[1] {
		t.Errorf("spain unread %d → %d (reported %d), want −1: article 1's spain hit is mirrored", spainBefore[1], after[1], got.Categories[spain])
	}
	if y, _ := watchRule(t, s, "y"); y.Unread != yBefore.Unread-3 || got.Watch["y"] != y.Unread { // y1, xy5 and xy10
		t.Errorf("y unread %d → %d (reported %d), want −3", yBefore.Unread, y.Unread, got.Watch["y"])
	}
	feeds, rules := allCounts(t, s)
	if !maps.Equal(got.Unread, feeds) || !maps.Equal(got.Watch, rules) {
		t.Errorf("counts = %v %v, want every feed and rule %v %v", got.Unread, got.Watch, feeds, rules)
	}
	if got.RGen != rgen+1 {
		t.Errorf("RGen = %d, want %d", got.RGen, rgen+1)
	}

	none := markLane(t, s, Lane{Kind: LaneCategory, Category: NoCategory}, MaxCursorID)
	if !slices.Equal(none.Changed, []int64{8, 9}) || none.Categories[NoCategory] != 0 {
		t.Errorf("c:none mark = %+v, want 8 and 9 changed and the sentinel at 0", none)
	}
	if n := hitsMirrorBroken(t, s) + catHitsMirrorBroken(t, s); n != 0 {
		t.Errorf("%d hits disagree with their article", n)
	}
	requireRecount(t, s, "end")
}

// Marking w:x read also reads the y hits of the articles it flips: the
// mirror is per article, not per lane.
func TestMarkLaneMirrorsEveryRuleOfAChangedArticle(t *testing.T) {
	s, _, _, _ := markStore(t)
	before, _ := watchRule(t, s, "y")
	got := markLane(t, s, Lane{Kind: LaneWatch, Name: "x"}, 100)
	if !slices.Equal(got.Changed, []int64{0, 4, 5, 8, 10}) {
		t.Fatalf("Changed = %v", got.Changed)
	}
	after, _ := watchRule(t, s, "y")
	if after.Unread != before.Unread-2 || got.Watch["y"] != after.Unread { // xy5 and xy10 (xy2 was read)
		t.Errorf("y unread %d → %d (reported %d), want −2", before.Unread, after.Unread, got.Watch["y"])
	}
}

// Tokens naming nothing mark nothing but still bump rgen (D52) and report
// every count; upto below every member marks nothing; set lanes are refused.
func TestMarkLaneUnknownTokensAndBounds(t *testing.T) {
	s, a, _, _ := markStore(t)
	for _, l := range []Lane{{Kind: LaneFeed, Feed: 999}, {Kind: LaneTag, Name: "nope"}, {Kind: LaneWatch, Name: "nope"},
		{Kind: LaneCategory, Category: 999}} {
		rgen := settingsOf(t, s).RGen
		got := markLane(t, s, l, 100)
		feeds, rules := allCounts(t, s)
		if len(got.Changed) != 0 || got.RGen != rgen+1 || !maps.Equal(got.Unread, feeds) || !maps.Equal(got.Watch, rules) ||
			!maps.Equal(got.Categories, allCatCounts(t, s)) {
			t.Errorf("unknown %s: %+v, want a no-op with every count and rgen %d", l, got, rgen+1)
		}
	}
	if got := markLane(t, s, Lane{Kind: LaneFeed, Feed: a}, -1); len(got.Changed) != 0 {
		t.Errorf("upto −1 changed %v", got.Changed)
	}
	for _, l := range []Lane{{Kind: LaneSaved}, {Kind: LaneSearch}, {}} {
		if err := s.Write(ctx, func(tx *Tx) error { _, err := tx.MarkLane(ctx, l, 100, 0); return err }); err == nil {
			t.Errorf("MarkLane accepted %s", l)
		}
	}
	for _, minTier := range []int{-1, TierMust + 1} { // D189: 0..3
		if err := s.Write(ctx, func(tx *Tx) error { _, err := tx.MarkLane(ctx, Lane{Kind: LaneAll}, 100, minTier); return err }); err == nil {
			t.Errorf("MarkLane accepted tier %d", minTier)
		}
	}
}

// D64 for marks by id: the feeds and rules of every NAMED id with a row,
// whether it flipped or not; an unknown id contributes nothing.
func TestMarkReadCountsCoverTheNamedIDs(t *testing.T) {
	s, a, b, c := markStore(t)
	got := mark(t, s, true, 2, 999, 9) // 2 (a, x+y) is already read; 9 (c) flips
	if !slices.Equal(got.Changed, []int64{9}) {
		t.Errorf("Changed = %v, want [9]", got.Changed)
	}
	feeds, rules := allCounts(t, s)
	wantUnread := map[int]int64{a: feeds[a], c: feeds[c]}
	wantWatch := map[string]int64{"x": rules["x"], "y": rules["y"]}
	if !maps.Equal(got.Unread, wantUnread) || !maps.Equal(got.Watch, wantWatch) {
		t.Errorf("counts = %v %v, want %v %v (not b: nothing named it)", got.Unread, got.Watch, wantUnread, wantWatch)
	}
	if _, ok := got.Unread[b]; ok {
		t.Error("b, which no named id belongs to, was reported")
	}
}

// The nits backlog's mark-API item: a hit naming a rule that no longer
// exists (corruption only) used to fail the whole mark with ErrNoRows. Now
// the mark succeeds, the orphan moves no counter and is left out of Watch,
// one warning is logged, and store check still reports it.
func TestMarkSurvivesAnOrphanHit(t *testing.T) {
	s, _, _, _ := markStore(t)
	exec(t, s, `INSERT INTO watch_hits(article_id, rule, read) VALUES (3, 'ghost', 0)`)
	var logs bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelWarn})))
	t.Cleanup(func() { slog.SetDefault(prev) })
	got := mark(t, s, true, 3)
	if !slices.Equal(got.Changed, []int64{3}) {
		t.Errorf("Changed = %v, want [3]", got.Changed)
	}
	if _, ok := got.Watch["ghost"]; ok {
		t.Errorf("Watch = %v, includes the orphan rule", got.Watch)
	}
	if n := strings.Count(logs.String(), "level=WARN"); n != 1 || !strings.Contains(logs.String(), "ghost") {
		t.Errorf("logged %d warnings, want one naming ghost:\n%s", n, logs.String())
	}
	mark(t, s, false, 3)
	if got := markLane(t, s, Lane{Kind: LaneAll}, 100); !slices.Contains(got.Changed, 3) {
		t.Errorf("a lane mark over the orphan's article: %+v", got)
	}
	r := checkOf(t, s)
	if !slices.ContainsFunc(r.Errors, func(e string) bool { return strings.Contains(e, `rule "ghost"`) }) {
		t.Errorf("store check errors %q, want the orphan hit reported", r.Errors)
	}
}

func markPlanRows() []planRow {
	return []planRow{
		{"markLane all", markLaneSQL[LaneAll], []any{50}, wantPlan(`SEARCH articles USING COVERING INDEX articles_unread_id \(id<\?\)`)},
		{"markLane f:", markLaneSQL[LaneFeed], []any{0, 50},
			wantPlan(`SEARCH articles USING COVERING INDEX articles_unread \(feed_id=\? AND id<\?\)`)},
		{"markLane t:", markLaneSQL[LaneTag], []any{"big", 50},
			wantPlan(`SEARCH articles USING COVERING INDEX articles_unread \(feed_id=\? AND id<\?\)`)},
		{"markLane w:", markLaneSQL[LaneWatch], []any{"x", 50}, wantPlan(`SEARCH articles USING INTEGER PRIMARY KEY \(rowid=\?\)`,
			`SEARCH watch_hits USING COVERING INDEX watch_unread \(rule=\? AND article_id<\?\)`)},
		{"markLane c:", markLaneSQL[LaneCategory], []any{int64(0), 50}, wantPlan(`SEARCH articles USING INTEGER PRIMARY KEY \(rowid=\?\)`,
			`SEARCH category_hits USING COVERING INDEX category_unread \(category=\? AND article_id<\?\)`)},
		// Under a threshold (D189) the tiered twins of the same
		// indexes (D203), which hold the scored unread members alone
		// and their tiers, a hit's its own mirror; the threshold's argument
		// comes after upto.
		{"markLane all, tier", markLaneTierSQL[LaneAll], []any{50, TierRead},
			wantPlan(`SEARCH articles USING COVERING INDEX articles_unread_id_tier \(id<\?\)`)},
		{"markLane f:, tier", markLaneTierSQL[LaneFeed], []any{0, 50, TierRead},
			wantPlan(`SEARCH articles USING COVERING INDEX articles_unread_tier \(feed_id=\? AND id<\?\)`)},
		{"markLane t:, tier", markLaneTierSQL[LaneTag], []any{"big", 50, TierRead},
			wantPlan(`SEARCH articles USING COVERING INDEX articles_unread_tier \(feed_id=\? AND id<\?\)`)},
		{"markLane w:, tier", markLaneTierSQL[LaneWatch], []any{"x", 50, TierRead},
			wantPlan(`SEARCH articles USING INTEGER PRIMARY KEY \(rowid=\?\)`,
				`SEARCH watch_hits USING COVERING INDEX watch_unread_tier \(rule=\? AND article_id<\?\)`)},
		{"markLane c:, tier", markLaneTierSQL[LaneCategory], []any{int64(0), 50, TierRead},
			wantPlan(`SEARCH articles USING INTEGER PRIMARY KEY \(rowid=\?\)`,
				`SEARCH category_hits USING COVERING INDEX category_unread_tier \(category=\? AND article_id<\?\)`)},
		{"D64 named feed counts", namedFeedCountsSQL, []any{"[1,2]"}, wantPlan(`SEARCH feeds USING INTEGER PRIMARY KEY \(rowid=\?\)`,
			`SEARCH articles USING INTEGER PRIMARY KEY \(rowid=\?\)`)},
		{"D64 named rule counts", namedRuleCountsSQL, []any{"[1,2]"},
			wantPlan(`SEARCH watch_rules USING INDEX sqlite_autoindex_watch_rules_1 \(name=\?\)`,
				`SEARCH watch_hits USING PRIMARY KEY \(article_id=\?\)`)},
		{"D64 named category counts", namedCatCountsSQL, []any{"[1,2]"},
			wantPlan(`SEARCH categories USING INTEGER PRIMARY KEY \(rowid=\?\)`,
				`SEARCH category_hits USING PRIMARY KEY \(article_id=\?\)`)},
		{"D64 every feed", allFeedCountsSQL, nil, wantPlan(`SCAN feeds`)},
		{"D64 every rule", allRuleCountsSQL, nil, wantPlan(`SCAN watch_rules`)},
		{"D64 every category", allCatCountsSQL, nil, wantPlan(`SCAN categories`)},
	}
}

func TestPlanMarks(t *testing.T) {
	t.Parallel()
	runPlanRows(t, planStore(t), markPlanRows())
}

func TestPlanGateCoversEveryMarkStatement(t *testing.T) {
	planned := map[string]bool{}
	for _, r := range markPlanRows() {
		planned[r.sql] = true
	}
	stmts := []string{namedFeedCountsSQL, namedRuleCountsSQL, namedCatCountsSQL, allFeedCountsSQL, allRuleCountsSQL, allCatCountsSQL}
	for k, q := range markLaneSQL {
		stmts = append(stmts, q, markLaneTierSQL[k])
	}
	for _, q := range stmts {
		if !planned[q] {
			t.Errorf("no plan row asserts:\n%s", q)
		}
	}
	if len(markLaneSQL) != 5 || len(markLaneTierSQL) != 5 {
		t.Errorf("markLaneSQL has %d kinds and markLaneTierSQL %d, want the 5 ordered ones", len(markLaneSQL), len(markLaneTierSQL))
	}
}
