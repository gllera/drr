package engine

import "testing"

// laneArg is a filter argument the plan store has for each kind.
var laneArg = map[LaneKind][]any{LaneAll: nil, LaneFeed: {0}, LaneTag: {"big"}, LaneWatch: {"x"}, LaneCategory: {int64(0)}}

// lanePlanRows is spec §8's table for the ordered lanes (design §3.8): per
// kind, the outer access path of below/above (any filter), their unread
// variants and newer_unread, then each under a tier threshold
// (D189): the T variants keep their twins' index and loop order,
// the tier a test on the article row each candidate reads by its rowid or
// its index (so an index that covered its twin no longer covers it).
func lanePlanRows() []planRow {
	idx := func(index, op string) string {
		return `SEARCH a USING (COVERING )?INDEX ` + index + ` \(feed_id=\? AND id` + op + `\?\)`
	}
	hits := func(index, op string) string {
		return `SEARCH h USING COVERING INDEX ` + index + ` \(rule=\? AND article_id` + op + `\?\)`
	}
	cats := func(index, op string) string {
		return `SEARCH h USING COVERING INDEX ` + index + ` \(category=\? AND article_id` + op + `\?\)`
	}
	const rowidEq = `SEARCH a USING INTEGER PRIMARY KEY \(rowid=\?\)`
	type shape struct {
		below, above, belowU, aboveU, newer      planWant
		belowT, aboveT, belowUT, aboveUT, newerT planWant // D189
	}
	shapes := map[LaneKind]shape{
		LaneAll: {
			below:  wantPlan(`SEARCH a USING INTEGER PRIMARY KEY \(rowid<\?\)`),
			above:  wantPlan(`SEARCH a USING INTEGER PRIMARY KEY \(rowid>\?\)`),
			belowU: wantPlan(`SEARCH a USING (COVERING )?INDEX articles_unread_id \(id<\?\)`),
			aboveU: wantPlan(`SEARCH a USING (COVERING )?INDEX articles_unread_id \(id>\?\)`),
			newer:  wantPlan(`SEARCH a USING COVERING INDEX articles_unread_id \(id>\?\)`),
			// The rowid scan, and the unread index that reads each row's tier.
			belowT:  wantPlan(`SEARCH a USING INTEGER PRIMARY KEY \(rowid<\?\)`),
			aboveT:  wantPlan(`SEARCH a USING INTEGER PRIMARY KEY \(rowid>\?\)`),
			belowUT: wantPlan(`SEARCH a USING INDEX articles_unread_id \(id<\?\)`),
			aboveUT: wantPlan(`SEARCH a USING INDEX articles_unread_id \(id>\?\)`),
			newerT:  wantPlan(`SEARCH a USING INDEX articles_unread_id \(id>\?\)`),
		},
		LaneFeed: {
			below:   wantPlan(idx("articles_feed", "<")),
			above:   wantPlan(idx("articles_feed", ">")),
			belowU:  wantPlan(idx("articles_unread", "<")),
			aboveU:  wantPlan(idx("articles_unread", ">")),
			newer:   wantPlan(idx("articles_unread", ">")),
			belowT:  wantPlan(idx("articles_feed", "<")),
			aboveT:  wantPlan(idx("articles_feed", ">")),
			belowUT: wantPlan(idx("articles_unread", "<")),
			aboveUT: wantPlan(idx("articles_unread", ">")),
			newerT:  wantPlan(idx("articles_unread", ">")),
		},
		LaneTag: { // the IN-list: SQLite stops each arm at the LIMIT; the temp b-tree merges them (spec §8)
			below:   wantPlan(idx("articles_feed", "<")).withTemp(),
			above:   wantPlan(idx("articles_feed", ">")).withTemp(),
			belowU:  wantPlan(idx("articles_unread", "<")).withTemp(),
			aboveU:  wantPlan(idx("articles_unread", ">")).withTemp(),
			newer:   wantPlan(idx("articles_unread", ">")),
			belowT:  wantPlan(idx("articles_feed", "<")).withTemp(),
			aboveT:  wantPlan(idx("articles_feed", ">")).withTemp(),
			belowUT: wantPlan(idx("articles_unread", "<")).withTemp(),
			aboveUT: wantPlan(idx("articles_unread", ">")).withTemp(),
			newerT:  wantPlan(idx("articles_unread", ">")),
		},
		LaneWatch: {
			below:   wantPlan(hits("watch_rule", "<"), rowidEq),
			above:   wantPlan(hits("watch_rule", ">"), rowidEq),
			belowU:  wantPlan(hits("watch_unread", "<"), rowidEq),
			aboveU:  wantPlan(hits("watch_unread", ">"), rowidEq),
			newer:   wantPlan(hits("watch_unread", ">")), // no join: the index alone answers it
			belowT:  wantPlan(hits("watch_rule", "<"), rowidEq),
			aboveT:  wantPlan(hits("watch_rule", ">"), rowidEq),
			belowUT: wantPlan(hits("watch_unread", "<"), rowidEq),
			aboveUT: wantPlan(hits("watch_unread", ">"), rowidEq),
			newerT:  wantPlan(hits("watch_unread", ">"), rowidEq), // the tier is the article's: one PK probe per hit
		},
		LaneCategory: { // the watch lane's shapes over category_hits (D136)
			below:   wantPlan(cats("category_lane", "<"), rowidEq),
			above:   wantPlan(cats("category_lane", ">"), rowidEq),
			belowU:  wantPlan(cats("category_unread", "<"), rowidEq),
			aboveU:  wantPlan(cats("category_unread", ">"), rowidEq),
			newer:   wantPlan(cats("category_unread", ">")),
			belowT:  wantPlan(cats("category_lane", "<"), rowidEq),
			aboveT:  wantPlan(cats("category_lane", ">"), rowidEq),
			belowUT: wantPlan(cats("category_unread", "<"), rowidEq),
			aboveUT: wantPlan(cats("category_unread", ">"), rowidEq),
			newerT:  wantPlan(cats("category_unread", ">"), rowidEq),
		},
	}
	var rows []planRow
	for _, k := range []LaneKind{LaneAll, LaneFeed, LaneTag, LaneWatch, LaneCategory} {
		ls, sh, arg := laneStmts[k], shapes[k], laneArg[k]
		with := func(extra ...any) []any { return append(append([]any{}, arg...), extra...) }
		name := Lane{Kind: k, Feed: 0, Name: "x"}.String()
		rows = append(rows,
			planRow{name + " below", ls.below, with(50, 7), sh.below},
			planRow{name + " above", ls.above, with(50, 7), sh.above},
			planRow{name + " unread below", ls.belowU, with(50, 7), sh.belowU},
			planRow{name + " unread above (also first_unread)", ls.aboveU, with(-1, 1), sh.aboveU},
			planRow{name + " newer_unread", ls.newerUnread, with(50), sh.newer},
			// The threshold's argument comes before the cursor's.
			planRow{name + " tier below", ls.belowT, with(TierRead, 50, 7), sh.belowT},
			planRow{name + " tier above", ls.aboveT, with(TierRead, 50, 7), sh.aboveT},
			planRow{name + " tier unread below", ls.belowUT, with(TierRead, 50, 7), sh.belowUT},
			planRow{name + " tier unread above (also first_unread)", ls.aboveUT, with(TierRead, -1, 1), sh.aboveUT},
			planRow{name + " tier newer_unread", ls.newerUnreadT, with(TierRead, 50), sh.newerT},
		)
	}
	return append(rows,
		planRow{"card", cardSQL, []any{5}, wantPlan(rowidEq)},
		planRow{"laneExists f:", laneStmts[LaneFeed].exists, []any{0}, wantPlan(`SEARCH feeds USING INTEGER PRIMARY KEY \(rowid=\?\)`)},
		planRow{"laneExists t:", laneStmts[LaneTag].exists, []any{"big"}, wantPlan(`SCAN feeds`)},
		planRow{"laneExists w:", laneStmts[LaneWatch].exists, []any{"x"},
			wantPlan(`SEARCH watch_rules USING COVERING INDEX sqlite_autoindex_watch_rules_1 \(name=\?\)`)},
		planRow{"laneExists c:", laneStmts[LaneCategory].exists, []any{int64(0)},
			wantPlan(`SEARCH categories USING INTEGER PRIMARY KEY \(rowid=\?\)`)},
	)
}

func TestPlanOrderedLanes(t *testing.T) {
	t.Parallel()
	runPlanRows(t, planStore(t), lanePlanRows())
}

// Every statement ListPage can run has a plan row: a new statement cannot
// skip the gate.
func TestPlanGateCoversEveryLaneStatement(t *testing.T) {
	planned := map[string]bool{}
	for _, r := range lanePlanRows() {
		planned[r.sql] = true
	}
	stmts := []string{cardSQL}
	for k, ls := range laneStmts {
		stmts = append(stmts, ls.below, ls.above, ls.belowU, ls.aboveU, ls.newerUnread,
			ls.belowT, ls.aboveT, ls.belowUT, ls.aboveUT, ls.newerUnreadT)
		if ls.exists != "" {
			stmts = append(stmts, ls.exists)
		} else if k != LaneAll {
			t.Errorf("lane kind %d has no laneExists statement", k)
		}
	}
	for _, q := range stmts {
		if !planned[q] {
			t.Errorf("no plan row asserts:\n%s", q)
		}
	}
	if len(laneStmts) != 5 {
		t.Errorf("laneStmts has %d kinds, want the 5 ordered ones", len(laneStmts))
	}
}
