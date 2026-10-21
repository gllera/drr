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
	mustWrite(t, s, func(tx *Tx) (err error) { r, err = tx.MarkLane(ctx, l, upto); return err })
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
	for _, l := range []Lane{{Kind: LaneFeed, Feed: 999}, {Kind: LaneTag, Name: "nope"}, {Kind: LaneWatch, Name: "nope"}} {
		rgen := settingsOf(t, s).RGen
		got := markLane(t, s, l, 100)
		feeds, rules := allCounts(t, s)
		if len(got.Changed) != 0 || got.RGen != rgen+1 || !maps.Equal(got.Unread, feeds) || !maps.Equal(got.Watch, rules) {
			t.Errorf("unknown %s: %+v, want a no-op with every count and rgen %d", l, got, rgen+1)
		}
	}
	if got := markLane(t, s, Lane{Kind: LaneFeed, Feed: a}, -1); len(got.Changed) != 0 {
		t.Errorf("upto −1 changed %v", got.Changed)
	}
	for _, l := range []Lane{{Kind: LaneSaved}, {Kind: LaneSearch}, {}} {
		if err := s.Write(ctx, func(tx *Tx) error { _, err := tx.MarkLane(ctx, l, 100); return err }); err == nil {
			t.Errorf("MarkLane accepted %s", l)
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
		{"D64 named feed counts", namedFeedCountsSQL, []any{"[1,2]"}, wantPlan(`SEARCH feeds USING INTEGER PRIMARY KEY \(rowid=\?\)`,
			`SEARCH articles USING INTEGER PRIMARY KEY \(rowid=\?\)`)},
		{"D64 named rule counts", namedRuleCountsSQL, []any{"[1,2]"},
			wantPlan(`SEARCH watch_rules USING INDEX sqlite_autoindex_watch_rules_1 \(name=\?\)`,
				`SEARCH watch_hits USING PRIMARY KEY \(article_id=\?\)`)},
		{"D64 every feed", allFeedCountsSQL, nil, wantPlan(`SCAN feeds`)},
		{"D64 every rule", allRuleCountsSQL, nil, wantPlan(`SCAN watch_rules`)},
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
	stmts := []string{namedFeedCountsSQL, namedRuleCountsSQL, allFeedCountsSQL, allRuleCountsSQL}
	for _, q := range markLaneSQL {
		stmts = append(stmts, q)
	}
	for _, q := range stmts {
		if !planned[q] {
			t.Errorf("no plan row asserts:\n%s", q)
		}
	}
	if len(markLaneSQL) != 4 {
		t.Errorf("markLaneSQL has %d kinds, want the 4 ordered ones", len(markLaneSQL))
	}
}
