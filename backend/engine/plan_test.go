package engine

import (
	"fmt"
	"regexp"
	"strings"
	"testing"
)

// The plan gate (spec §8, design §3.8). Each production statement's EXPLAIN
// QUERY PLAN is PARSED, line by line, rather than searched for substrings: a
// substring check accepts an inverted join (it names the right indexes and no
// forbidden word) and rejects correct plans that spell an index differently.
//
//   - outer must match the FIRST data-access line (SEARCH … / SCAN …): it pins
//     the loop order.
//   - each also pattern must match some other line.
//   - every other data-access line on a gated name — a, s, articles, h,
//     watch_hits, f, articles_fts — fails the plan: a bare SCAN a, an
//     unexpected USING INDEX, an FTS line with a pushed rowid (0:=M1).
//   - lines that are always allowed: allowedPlanLines.
//   - USE TEMP B-TREE FOR ORDER BY only when temp is set, and then once: a
//     second one sorts what the plan should stream (a bounded search whose
//     rowid order FTS5 no longer consumes ranks every match). Any other
//     line fails unless an also pattern names it.
//
// Plans come from the schema alone (drr runs no ANALYZE) and from modernc's
// pinned SQLite: a driver upgrade that changes a line fails here and is
// reviewed, which is the gate's point.

type planWant struct {
	outer *regexp.Regexp
	also  []*regexp.Regexp
	temp  bool
}

// planRow is one statement the gate asserts.
type planRow struct {
	name string
	sql  string
	args []any
	want planWant
}

// planRe anchors a plan-line pattern.
func planRe(p string) *regexp.Regexp { return regexp.MustCompile("^" + p + "$") }

// wantPlan builds a planWant: outer, then the also patterns.
func wantPlan(outer string, also ...string) planWant {
	w := planWant{outer: planRe(outer)}
	for _, a := range also {
		w.also = append(w.also, planRe(a))
	}
	return w
}

// withTemp allows one USE TEMP B-TREE FOR ORDER BY.
func (w planWant) withTemp() planWant {
	w.temp = true
	return w
}

// gatedNames are the tables and aliases whose every access line a row must
// name: articles (a, s), watch_hits and category_hits (h), articles_fts (f)
// and bodies (b).
var gatedNames = map[string]bool{
	"a": true, "s": true, "articles": true, "h": true, "watch_hits": true, "f": true, "articles_fts": true,
	"b": true, "bodies": true, "category_hits": true,
}

// allowedPlanLines are always acceptable: the tag subquery's feeds scan
// (~600 rows), json_each, a co-routine's own output, subquery and bloom
// markers, and lookups on feeds, watch_rules and json_each.
var allowedPlanLines = []*regexp.Regexp{
	planRe(`SCAN feeds`),
	planRe(`SCAN json_each VIRTUAL TABLE INDEX \d+:`),
	planRe(`SCAN (t|\(subquery-\d+\))`),
	planRe(`SEARCH (feeds|watch_rules|json_each) .+`),
	planRe(`(LIST|SCALAR) SUBQUERY \d+`),
	planRe(`CO-ROUTINE .+`),
	planRe(`CREATE BLOOM FILTER`),
}

func dataAccess(line string) bool {
	return strings.HasPrefix(line, "SEARCH ") || strings.HasPrefix(line, "SCAN ")
}

// planProblems returns what is wrong with lines under w; none means the plan
// passes.
func planProblems(lines []string, w planWant) []string {
	var bad []string
	first := -1
	for i, l := range lines {
		if dataAccess(l) {
			first = i
			break
		}
	}
	matched := make([]bool, len(lines))
	switch {
	case first < 0:
		bad = append(bad, "no data-access line")
	case !w.outer.MatchString(lines[first]):
		bad = append(bad, fmt.Sprintf("outer loop is %q, want /%s/", lines[first], w.outer))
	default:
		matched[first] = true
	}
	for _, a := range w.also {
		found := false
		for i, l := range lines {
			if i != first && !matched[i] && a.MatchString(l) {
				matched[i], found = true, true
				break
			}
		}
		if !found {
			bad = append(bad, fmt.Sprintf("no line matches /%s/", a))
		}
	}
	temps := 0
	for i, l := range lines {
		if matched[i] {
			continue
		}
		if w.temp && l == "USE TEMP B-TREE FOR ORDER BY" {
			if temps++; temps > 1 {
				bad = append(bad, "a second USE TEMP B-TREE FOR ORDER BY")
			}
			continue
		}
		if dataAccess(l) {
			if name := strings.Fields(l)[1]; gatedNames[name] {
				bad = append(bad, fmt.Sprintf("unexpected access %q", l))
				continue
			}
		}
		allowed := false
		for _, a := range allowedPlanLines {
			allowed = allowed || a.MatchString(l)
		}
		if !allowed {
			bad = append(bad, fmt.Sprintf("unexpected line %q", l))
		}
	}
	return bad
}

// assertPlan fails the test when lines do not satisfy w.
func assertPlan(t *testing.T, name string, lines []string, w planWant) {
	t.Helper()
	if bad := planProblems(lines, w); len(bad) > 0 {
		t.Errorf("%s: plan rejected: %s\nplan:\n  %s", name, strings.Join(bad, "; "), strings.Join(lines, "\n  "))
	}
}

// runPlanRows asserts every row's plan on s.
func runPlanRows(t *testing.T, s *Store, rows []planRow) {
	t.Helper()
	for _, r := range rows {
		assertPlan(t, r.name, planLines(t, s, r.sql, r.args...), r.want)
	}
}

// planStore is a store seeded with a few hundred articles, so the planner sees
// real tables: two feeds tagged "big" and one "small", rules x and y, a
// category tree (0, its child 1, and 2) over which every article is sorted
// (a third into 1 and so 0, a third into 2, a third into none), 300 articles
// (every third read), five saved.
func planStore(t *testing.T) *Store {
	t.Helper()
	s := openT(t, Options{})
	feeds := []int{
		addFeed(t, s, "https://plan.example/1", func(f *NewFeed) { f.Tag = "big" }),
		addFeed(t, s, "https://plan.example/2", func(f *NewFeed) { f.Tag = "big" }),
		addFeed(t, s, "https://plan.example/3", func(f *NewFeed) { f.Tag = "small" }),
	}
	setRule(t, s, "x", "title=/x/", 1)
	setRule(t, s, "y", "title=/y/", 1)
	titles := []string{"x alpha", "beta y", "x y gamma", "delta", "con x", "des y", "de la con", "epsilon", "x", "zeta y"}
	var all []int64
	for i := range 10 {
		for _, f := range feeds {
			all = append(all, phase(t, s, int64(1000+i), f, titles...).IDs...)
		}
	}
	mustWrite(t, s, func(tx *Tx) error {
		var cats []int64
		for _, c := range []NewCategory{{Parent: TopLevel, Name: "c0"}, {Parent: 0, Name: "c1"}, {Parent: TopLevel, Name: "c2"}} {
			id, err := tx.AddCategory(ctx, c)
			if err != nil {
				return err
			}
			cats = append(cats, id)
		}
		tv, err := tx.CategoryTreeVersion(ctx)
		if err != nil {
			return err
		}
		vs := make([]SortVerdict, len(all))
		for i, id := range all {
			vs[i] = SortVerdict{ID: id}
			if i%3 < 2 {
				vs[i].Categories = []int64{cats[1+i%3]}
			}
		}
		_, _, err = tx.ApplySorts(ctx, tv, vs)
		return err
	})
	var read []int64
	for i, id := range all {
		if i%3 == 0 {
			read = append(read, id)
		}
	}
	mustWrite(t, s, func(tx *Tx) error {
		if _, err := tx.MarkRead(ctx, read, true); err != nil {
			return err
		}
		for _, id := range all[:5] {
			if _, _, err := tx.SetSaved(ctx, id, true); err != nil {
				return err
			}
		}
		return nil
	})
	return s
}

// Step 2's statements, migrated from substring checks to the parsed gate.
func TestPlanStepTwoStatements(t *testing.T) {
	t.Parallel()
	s := planStore(t)
	runPlanRows(t, s, []planRow{
		{"Feeds() saved join", feedsSQL, nil, wantPlan(`SEARCH articles USING INDEX articles_saved \(saved>\?\)`,
			`MATERIALIZE s`, `USE TEMP B-TREE FOR GROUP BY`, `SCAN f`, `BLOOM FILTER ON s \(feed_id=\?\)`,
			`SEARCH s USING AUTOMATIC COVERING INDEX \(feed_id=\?\) LEFT-JOIN`)},
		{"expiry probe", expireProbeSQL, []any{1, 5}, wantPlan(`SEARCH articles USING COVERING INDEX articles_feed_fetched \(feed_id=\? AND fetched_at>\?\)`, `USE TEMP B-TREE FOR ORDER BY`)},
		{"expiry ranged delete", expireBelowSQL, []any{1, 9, 7}, wantPlan(`SEARCH articles USING INTEGER PRIMARY KEY \(rowid=\?\)`,
			`SEARCH articles USING INDEX articles_feed \(feed_id=\? AND id<\?\)`)},
		{"expiry whole-window delete", expireAllSQL, []any{1, 7}, wantPlan(`SEARCH articles USING INTEGER PRIMARY KEY \(rowid=\?\)`,
			`SEARCH articles USING INDEX articles_feed \(feed_id=\?\)`)},
		{"set FTS delete", deleteFTSSQL, []any{"[1,2]"}, wantPlan(`SCAN articles_fts VIRTUAL TABLE INDEX 0:=`)},
		{"set hit delete", deleteHitsSQL, []any{"[1,2]"}, wantPlan(`SEARCH watch_hits USING PRIMARY KEY \(article_id=\?\)`)},
		{"set category hit delete", deleteCatHitsSQL, []any{"[1,2]"}, wantPlan(`SEARCH category_hits USING PRIMARY KEY \(article_id=\?\)`)},
		{"set sorts row delete", deleteCatSortsSQL, []any{"[1,2]"}, wantPlan(`SEARCH category_sorts USING INTEGER PRIMARY KEY \(rowid=\?\)`)},
		{"set queue row delete", deleteQueueSQL, []any{"[1,2]"}, wantPlan(`SEARCH summary_queue USING INTEGER PRIMARY KEY \(rowid=\?\)`)},
		{"queue summaries", queueSummarySQL, []any{1, 5, "[1,2]"}, wantPlan(`SCAN json_each VIRTUAL TABLE INDEX \d+:`)},
		{"summary pending", summaryPendingSQL, []any{1}, wantPlan(`SEARCH summary_queue USING INTEGER PRIMARY KEY \(rowid=\?\)`)},
		{"batch members", batchMembersSQL, []any{"b"}, wantPlan(`SEARCH summary_queue USING INDEX summary_queue_batch \(batch=\?\)`, `USE TEMP B-TREE FOR ORDER BY`)},
		{"batch release", dropMembersSQL, []any{"b", "[1,2]"}, wantPlan(`SEARCH summary_queue USING COVERING INDEX summary_queue_batch \(batch=\? AND rowid=\?\)`, `LIST SUBQUERY 1`, `SCAN json_each VIRTUAL TABLE INDEX 1:`)},
		{"unsent summaries", unsentSummariesSQL, []any{10}, wantPlan(`SCAN summary_queue`, `USE TEMP B-TREE FOR ORDER BY`)},
		{"mark sent", markSentSQL, []any{"b", "[1,2]"}, wantPlan(`SEARCH summary_queue USING INTEGER PRIMARY KEY \(rowid=\?\)`)},
		{"requeue", requeueSummarySQL, []any{"b", "[1,2]", 2}, wantPlan(`SEARCH summary_queue USING INDEX summary_queue_batch \(batch=\? AND rowid=\?\)`, `LIST SUBQUERY 1`, `SCAN json_each VIRTUAL TABLE INDEX 1:`)},
		{"drop unsent", dropUnsentSQL, []any{"[1,2]"}, wantPlan(`SEARCH summary_queue USING INTEGER PRIMARY KEY \(rowid=\?\)`)},
		{"count a failed send", countSendSQL, []any{"[1,2]"}, wantPlan(`SEARCH summary_queue USING INTEGER PRIMARY KEY \(rowid=\?\)`)},
		{"drop rows sent the most times", dropSpentSQL, []any{"[1,2]", 2}, wantPlan(`SEARCH summary_queue USING INTEGER PRIMARY KEY \(rowid=\?\)`)},
		{"prune gone", pruneGoneSQL, nil, wantPlan(`SCAN summary_queue`, `USING ROWID SEARCH ON TABLE articles FOR IN-OPERATOR`)},
		{"prune unticked", pruneUntickedSQL, nil, wantPlan(`SCAN summary_queue`)},
		{"prune aged", pruneAgedSQL, []any{5}, wantPlan(`SCAN summary_queue`)},
		{"requeue batch", requeueBatchSQL, []any{"b", 2}, wantPlan(`SEARCH summary_queue USING INDEX summary_queue_batch \(batch=\?\)`)},
		{"drop batch", dropBatchSQL, []any{"b"}, wantPlan(`SEARCH summary_queue USING INDEX summary_queue_batch \(batch=\?\)`)},
		{"set asset release", deleteAssetsSQL, []any{"[1,2]"}, wantPlan(`SEARCH article_assets USING PRIMARY KEY \(article_id=\?\)`)},
		{"mark's article update", markArticlesSQL, []any{1, "[1,2]", 1}, wantPlan(`SEARCH articles USING INTEGER PRIMARY KEY \(rowid=\?\)`)},
		{"mark's hit update", markHitsSQL, []any{1, "[1,2]", 1}, wantPlan(`SEARCH watch_hits USING PRIMARY KEY \(article_id=\?\)`)},
		{"mark's category hit update", markCatHitsSQL, []any{1, "[1,2]", 1}, wantPlan(`SEARCH category_hits USING PRIMARY KEY \(article_id=\?\)`)},
		{"save's max(saved)", saveSQL, []any{3}, wantPlan(`SEARCH articles USING INTEGER PRIMARY KEY \(rowid=\?\)`,
			`SEARCH articles USING COVERING INDEX articles_saved \(saved>\?\)`)},
	})
}

// SetSeenWindow's clear, capSeen's count and SeenWindowSum walk only the
// feed's rows by the seen primary key (D92), as do a live feed's three
// evictions and the window rows' raise after them (D185).
func TestPlanSeenWindow(t *testing.T) {
	t.Parallel()
	byFeed := `SEARCH seen USING PRIMARY KEY \(feed_id=\?\)`
	runPlanRows(t, planStore(t), []planRow{
		{"window clear", seenWindowClearSQL, []any{1, "[1]"}, wantPlan(byFeed)},
		{"cap count", seenCapCountSQL, []any{1}, wantPlan(byFeed)},
		{"window sum", seenWindowSumSQL, []any{1}, wantPlan(byFeed)},
		{"age pass", seenAgeSQL, []any{1, 100}, wantPlan(byFeed)},
		{"pool-disabled purge", seenPurgeSQL, []any{1}, wantPlan(byFeed)},
		{"flood cap", seenCapSQL, []any{1, 1, SeenFeedCap},
			wantPlan(`SEARCH seen USING PRIMARY KEY \(feed_id=\? AND hash=\?\)`, byFeed).withTemp()},
		{"window raise", seenRaiseSQL, []any{1, 100}, wantPlan(byFeed)},
	})
}

// A #digest feed's seed (D159) walks the rowid down from the newest
// article and stops at the first fetched by the due instant: no index, no
// sort, so it passes only the articles fetched since (fetched_at is
// non-decreasing in id, D1).
func TestPlanDigestSeed(t *testing.T) {
	t.Parallel()
	runPlanRows(t, planStore(t), []planRow{
		{"last id fetched by", lastIDFetchedBySQL, []any{1000}, wantPlan(`SCAN articles`)},
		{"tier breakdown", tierBreakdownSQL, []any{5}, wantPlan(`SEARCH articles USING INTEGER PRIMARY KEY \(rowid>\?\)`, `USE TEMP B-TREE FOR GROUP BY`)},
	})
}

// Body (and Article) is one rowid lookup in bodies (D77); ListArticles' page
// reads have their own one-row statement (listRowSQL), pinned in
// articles_test.go.
func TestPlanBody(t *testing.T) {
	t.Parallel()
	runPlanRows(t, planStore(t), []planRow{
		{"Body", bodySQL, []any{5}, wantPlan(`SEARCH bodies USING INTEGER PRIMARY KEY \(rowid=\?\)`)},
	})
}

// The predicate is proved to bite: deliberately wrong spellings — the loop
// order inverted, a scope pushed into FTS5 as a rowid list, an unread filter
// the partial index cannot be proved from — are rejected, while the right
// spellings of the same queries pass. (A bound `read = ?` is not one of them:
// SQLite 3.53 consults the bound value when it plans a partial index, so
// EXPLAIN with 0 bound shows articles_unread_id; and with INDEXED BY the
// statement fails to prepare, "no query solution". The literal `read = 0`
// keeps the index provable at prepare time.)
func TestPlanGateRejectsInvertedJoins(t *testing.T) {
	t.Parallel()
	s := planStore(t)
	const cols = `a.id, a.feed_id, coalesce(a.published, a.fetched_at), coalesce(a.title, ''), a.read`
	scoped := wantPlan(`SCAN f VIRTUAL TABLE INDEX 0:M\d+`, `SEARCH a USING INTEGER PRIMARY KEY \(rowid=\?\)`).withTemp()
	watchBelow := wantPlan(`SEARCH h USING COVERING INDEX watch_rule \(rule=\? AND article_id<\?\)`,
		`SEARCH a USING INTEGER PRIMARY KEY \(rowid=\?\)`)
	unreadBelow := wantPlan(`SEARCH a USING INDEX articles_unread_id \(id<\?\)`)
	for _, c := range []struct {
		name string
		sql  string
		args []any
		want planWant
		ok   bool
	}{
		{"scoped search, FTS5 outer (right)", `SELECT ` + cols + ` FROM articles_fts f CROSS JOIN articles a ON a.id = f.rowid
WHERE f.articles_fts MATCH ?1 AND a.feed_id = ?2 ORDER BY f.rank, f.rowid DESC LIMIT 501`, []any{`"con"*`, 0}, scoped, true},
		{"scoped search, articles outer", `SELECT ` + cols + ` FROM articles a CROSS JOIN articles_fts f ON f.rowid = a.id
WHERE f.articles_fts MATCH ?1 AND a.feed_id = ?2 ORDER BY f.rank, f.rowid DESC LIMIT 501`, []any{`"con"*`, 0}, scoped, false},
		{"scoped search, scope as a rowid list (0:=M1)", `SELECT ` + cols + ` FROM articles_fts f JOIN articles a ON a.id = f.rowid
WHERE f.articles_fts MATCH ?1 AND f.rowid IN (SELECT id FROM articles INDEXED BY articles_feed WHERE feed_id = ?2)
ORDER BY f.rank, f.rowid DESC LIMIT 501`, []any{`"con"*`, 0}, scoped, false},
		{"w: below, hits outer (right)", `SELECT ` + cols + ` FROM watch_hits h INDEXED BY watch_rule CROSS JOIN articles a ON a.id = h.article_id
WHERE h.rule = ? AND h.article_id < ? ORDER BY h.article_id DESC LIMIT ?`, []any{"x", 50, 7}, watchBelow, true},
		{"w: below, articles outer", `SELECT ` + cols + ` FROM articles a NOT INDEXED CROSS JOIN watch_hits h ON h.article_id = a.id
WHERE h.rule = ? AND a.id < ? ORDER BY a.id DESC LIMIT ?`, []any{"x", 50, 7}, watchBelow, false},
		{"all unread below, literal read = 0 (right)", `SELECT ` + cols + ` FROM articles a INDEXED BY articles_unread_id
WHERE a.read = 0 AND a.id < ? ORDER BY a.id DESC LIMIT ?`, []any{50, 7}, unreadBelow, true},
		{"all unread below, read <> 1 without INDEXED BY", `SELECT ` + cols + ` FROM articles a
WHERE a.read <> 1 AND a.id < ? ORDER BY a.id DESC LIMIT ?`, []any{50, 7}, unreadBelow, false},
	} {
		lines := planLines(t, s, c.sql, c.args...)
		if bad := planProblems(lines, c.want); (len(bad) == 0) != c.ok {
			t.Errorf("%s: accepted = %v, want %v (problems %q)\nplan:\n  %s", c.name, len(bad) == 0, c.ok, bad,
				strings.Join(lines, "\n  "))
		}
	}
	err := s.Read(ctx, func(tx *Tx) error {
		rows, err := tx.tx.QueryContext(ctx, `SELECT a.id FROM articles a INDEXED BY articles_unread_id
WHERE a.read = ? AND a.id < ? ORDER BY a.id DESC LIMIT ?`, 0, 50, 7)
		if err == nil {
			rows.Close()
		}
		return err
	})
	if err == nil || !strings.Contains(err.Error(), "no query solution") {
		t.Errorf("INDEXED BY articles_unread_id with a bound read = ?: err = %v, want a prepare-time \"no query solution\"", err)
	}
	if bad := planProblems([]string{"SCAN a"}, wantPlan(`SEARCH a USING INTEGER PRIMARY KEY \(rowid<\?\)`)); len(bad) == 0 {
		t.Error("a bare SCAN a was accepted")
	}
	if bad := planProblems([]string{"SEARCH a USING INTEGER PRIMARY KEY (rowid<?)", "USE TEMP B-TREE FOR ORDER BY"},
		wantPlan(`SEARCH a USING INTEGER PRIMARY KEY \(rowid<\?\)`)); len(bad) == 0 {
		t.Error("a temp b-tree was accepted on a row that does not allow one")
	}
	if bad := planProblems([]string{"SCAN f VIRTUAL TABLE INDEX 192:M1", "USE TEMP B-TREE FOR ORDER BY", "USE TEMP B-TREE FOR ORDER BY"},
		wantPlan(`SCAN f VIRTUAL TABLE INDEX 192:M\d+`).withTemp()); len(bad) == 0 {
		t.Error("two temp b-trees were accepted on a row that allows one")
	}
}

// The sorting statements (D136): a round's window start is one
// articles_feed_fetched probe per feed (the outer loop has no constraint and
// walks every feed, ~600 rows, through the narrowest covering index; SQLite
// labels a min() aggregate's loop SEARCH even so, and NOT INDEXED only makes
// it a bare "SEARCH f"); the cgen rule's top is one probe of category_hits'
// primary key; the unsortable count reads only the partial index. A round's
// candidates come only from the claimed feeds since categorizing is opt-in
// (D138): TestPlanCategoryOptIn pins them.
func TestPlanSorting(t *testing.T) {
	t.Parallel()
	runPlanRows(t, planStore(t), []planRow{
		{"sort window start", sortWindowStartSQL, []any{1005}, wantPlan(`SEARCH f USING COVERING INDEX sqlite_autoindex_feeds_1`,
			`CORRELATED SCALAR SUBQUERY \d+`,
			`SEARCH a USING COVERING INDEX articles_feed_fetched \(feed_id=\? AND fetched_at>\?\)`)},
		{"category hits' top", categoryTopSQL, nil, wantPlan(`SEARCH category_hits USING PRIMARY KEY`)},
		{"unsortable count", unsortableCountSQL, nil, wantPlan(`SCAN category_sorts USING COVERING INDEX category_sorts_unsortable`)},
		{"an article's hits", sortHitsSQL, []any{1}, wantPlan(`SEARCH category_hits USING PRIMARY KEY \(article_id=\?\)`)},
		// A tier write (D189): the article by rowid, its unread
		// watch hits by their primary key's range.
		{"an article's tier", sortSetTierSQL, []any{2, 1}, wantPlan(`SEARCH articles USING INTEGER PRIMARY KEY \(rowid=\?\)`)},
		{"an article's unread rules", sortUnreadRulesSQL, []any{1}, wantPlan(`SEARCH watch_hits USING PRIMARY KEY \(article_id=\?\)`)},
		// Its hits' mirror of the tier (D203): each table's
		// primary-key range for the article.
		{"an article's watch hit tiers", sortTierWatchHitsSQL, []any{2, 1}, wantPlan(`SEARCH watch_hits USING PRIMARY KEY \(article_id=\?\)`)},
		{"an article's category hit tiers", sortTierCatHitsSQL, []any{2, 1}, wantPlan(`SEARCH category_hits USING PRIMARY KEY \(article_id=\?\)`)},
	})
}

// A branch deletion's statements (D136): the subtree is a
// recursive walk whose step scans categories (a few hundred rows at most,
// with no index on parent alone: categories_sibling is partial, live rows
// only), never articles or category_hits; the batch's hit delete walks
// category_lane branch by branch under its LIMIT and deletes each hit by its
// primary key; the orphans' sentinel insert probes each named article by
// rowid and its remaining hits by category_hits' primary key; the hits-left
// probe is one category_lane seek per branch; the gone mark and the rows'
// delete are primary-key probes of categories.
func TestPlanCategoryDeletion(t *testing.T) {
	t.Parallel()
	runPlanRows(t, planStore(t), []planRow{
		{"category subtree", categorySubtreeSQL, []any{0}, wantPlan(`SCAN CONSTANT ROW`,
			`SETUP`, `RECURSIVE STEP`, `SCAN c`, `SCAN sub`, `SCAN sub`)},
		{"category gone mark", categoryGoneSQL, []any{"[0,1]"}, wantPlan(`SEARCH categories USING INTEGER PRIMARY KEY \(rowid=\?\)`)},
		// The RETURNING's article tier is one articles probe per hit
		// (hitTierSQL, D189).
		{"category batch hit delete", catBatchSQL, []any{"[0,1]", 7}, wantPlan(
			`SEARCH category_hits USING PRIMARY KEY \(article_id=\? AND category=\?\)`,
			`SEARCH category_hits USING COVERING INDEX category_lane \(category=\?\)`,
			`CORRELATED SCALAR SUBQUERY \d+`, `SEARCH a USING INTEGER PRIMARY KEY \(rowid=\?\)`)},
		{"category orphans to No category", catOrphansSQL, []any{"[1,2]"}, wantPlan(`SEARCH a USING INTEGER PRIMARY KEY \(rowid=\?\)`,
			`CORRELATED SCALAR SUBQUERY \d+`, `SEARCH h USING PRIMARY KEY \(article_id=\?\)`)},
		{"repair sorted ghost articles", repairSortedSQL, []any{"[1,2]", sortSorted}, wantPlan(`SCAN j VIRTUAL TABLE INDEX 1:`, `SEARCH s USING INTEGER PRIMARY KEY \(rowid=\?\)`)},
		{"category hits left", catHitsLeftSQL, []any{"[0,1]"}, wantPlan(`SEARCH category_hits USING COVERING INDEX category_lane \(category=\?\)`)},
		{"category rows delete", deleteCategoriesSQL, []any{"[0,1]"}, wantPlan(`SEARCH categories USING INTEGER PRIMARY KEY \(rowid=\?\)`)},
	})
}

// D137: the statements the category sources add on feeds, articles and
// category_hits.
func TestPlanCategorySources(t *testing.T) {
	t.Parallel()
	runPlanRows(t, planStore(t), []planRow{
		{"sort sources", sortSourcesSQL, []any{"[1,2,3]"}, wantPlan(`SCAN j VIRTUAL TABLE INDEX 1:`,
			`SEARCH a USING INTEGER PRIMARY KEY \(rowid=\?\)`, `SEARCH f USING INTEGER PRIMARY KEY \(rowid=\?\)`)},
		{"source feed exists", feedExistsSQL, []any{1}, wantPlan(`SEARCH feeds USING INTEGER PRIMARY KEY \(rowid=\?\)`)},
		{"orphan sources", orphanSourcesSQL, nil, wantPlan(`SCAN s`, `CORRELATED SCALAR SUBQUERY \d+`, `SEARCH c USING INTEGER PRIMARY KEY \(rowid=\?\)`,
			`CORRELATED SCALAR SUBQUERY \d+`, `SEARCH f USING INTEGER PRIMARY KEY \(rowid=\?\)`,
			`CORRELATED SCALAR SUBQUERY \d+`, `SEARCH c USING INTEGER PRIMARY KEY \(rowid=\?\)`,
			`CORRELATED SCALAR SUBQUERY \d+`, `SEARCH f USING INTEGER PRIMARY KEY \(rowid=\?\)`)},
		{"repair orphan sources", repairOrphanSourcesSQL, nil, wantPlan(`SCAN s`, `CORRELATED SCALAR SUBQUERY \d+`, `SEARCH c USING INTEGER PRIMARY KEY \(rowid=\?\)`,
			`CORRELATED SCALAR SUBQUERY \d+`, `SEARCH f USING INTEGER PRIMARY KEY \(rowid=\?\)`)},
	})
}

// D138: the opt-in statements. ClaimedFeeds is one scan of feeds
// (~600 rows) with a category_sources primary-key probe for its feed's claim
// and one for its tag's, each holder checked by one categories probe. The
// claimed candidates are driven by the claimed feeds' ids: one articles_feed
// range per feed and a category_sorts probe per article, then sorted, so an
// unclaimed article is never read, however many are newer (no starvation).
// The carried articles' check (SortUnsettled) is a rowid probe of articles
// and one of category_sorts per named id. A sorting write reads each
// article's feed with its read flag and tier by rowid, whether the store
// holds a source by one end of category_sources' key, and each distinct
// feed's claim by its rowid and ClaimedFeeds' probes. The release's bounds are the four primary-key ends of category_hits and
// category_sorts; its window is one range of articles_id_feed alone; its hit
// counts and its hit delete are one category_hits primary-key range per named
// article, so it takes whole articles; its sorts delete is one rowid probe
// per named article with a hits probe each. The crel and walk
// reads and the walk's clear are settings key probes, and the upserts have no
// plan: an INSERT … VALUES reads nothing, its conflict is the key's own
// probe.
func TestPlanCategoryOptIn(t *testing.T) {
	t.Parallel()
	s := planStore(t)
	runPlanRows(t, s, []planRow{
		{"claimed feeds", claimedFeedsSQL, nil, wantPlan(`SCAN f`,
			`CORRELATED SCALAR SUBQUERY \d+`, `SEARCH s USING PRIMARY KEY \(src=\?\)`,
			`CORRELATED SCALAR SUBQUERY \d+`, `SEARCH c USING INTEGER PRIMARY KEY \(rowid=\?\)`,
			`CORRELATED SCALAR SUBQUERY \d+`, `SEARCH s USING PRIMARY KEY \(src=\?\)`,
			`CORRELATED SCALAR SUBQUERY \d+`, `SEARCH c USING INTEGER PRIMARY KEY \(rowid=\?\)`)},
		{"sort candidates, claimed", sortClaimedCandidatesSQL, []any{"[0,2]", 0, 300, 1, 100}, wantPlan(`SCAN j VIRTUAL TABLE INDEX \d+:`,
			`SEARCH a USING COVERING INDEX articles_feed \(feed_id=\? AND id>\? AND id<\?\)`,
			`CORRELATED SCALAR SUBQUERY \d+`, `SEARCH s USING INTEGER PRIMARY KEY \(rowid=\?\)`).withTemp()},
		{"sort candidates, claimed, again", sortClaimedCandidatesSQL, []any{"[0,2]", 0, 300, UnheldTreeVersion, 100}, wantPlan(`SCAN j VIRTUAL TABLE INDEX \d+:`,
			`SEARCH a USING COVERING INDEX articles_feed \(feed_id=\? AND id>\? AND id<\?\)`,
			`CORRELATED SCALAR SUBQUERY \d+`, `SEARCH s USING INTEGER PRIMARY KEY \(rowid=\?\)`).withTemp()},
		{"feed claimed", feedClaimedSQL, []any{1}, wantPlan(`SCAN CONSTANT ROW`,
			`SCALAR SUBQUERY \d+`, `SEARCH f USING INTEGER PRIMARY KEY \(rowid=\?\)`,
			`CORRELATED SCALAR SUBQUERY \d+`, `SEARCH s USING PRIMARY KEY \(src=\?\)`,
			`CORRELATED SCALAR SUBQUERY \d+`, `SEARCH c USING INTEGER PRIMARY KEY \(rowid=\?\)`,
			`CORRELATED SCALAR SUBQUERY \d+`, `SEARCH s USING PRIMARY KEY \(src=\?\)`,
			`CORRELATED SCALAR SUBQUERY \d+`, `SEARCH c USING INTEGER PRIMARY KEY \(rowid=\?\)`)},
		{"sources held", sourcesHeldSQL, nil, wantPlan(`SEARCH category_sources USING PRIMARY KEY`)},
		{"sort article read", sortArticleReadSQL, []any{1}, wantPlan(`SEARCH articles USING INTEGER PRIMARY KEY \(rowid=\?\)`)},
		{"sort unsettled", sortUnsettledSQL, []any{"[3,2,1]", 1}, wantPlan(`SCAN j VIRTUAL TABLE INDEX \d+:`,
			`SEARCH a USING INTEGER PRIMARY KEY \(rowid=\?\)`,
			`CORRELATED SCALAR SUBQUERY \d+`, `SEARCH s USING INTEGER PRIMARY KEY \(rowid=\?\)`)},
		{"release bounds", releaseBoundsSQL, nil, wantPlan(`SCAN CONSTANT ROW`,
			`SEARCH category_hits USING PRIMARY KEY`, `SEARCH category_hits USING PRIMARY KEY`,
			`SEARCH category_sorts`, `SEARCH category_sorts`)},
		{"release window", releaseWindowSQL, []any{0, 300, 20}, wantPlan(`SEARCH articles USING COVERING INDEX articles_id_feed \(id>\? AND id<\?\)`)},
		{"release hit counts", releaseHitCountsSQL, []any{"[3,2,1]"}, wantPlan(`SCAN j VIRTUAL TABLE INDEX \d+:`,
			`CORRELATED SCALAR SUBQUERY \d+`, `SEARCH h USING PRIMARY KEY \(article_id=\?\)`)},
		{"release hit delete", releaseHitsSQL, []any{"[3,2,1]"}, wantPlan(`SEARCH category_hits USING PRIMARY KEY \(article_id=\?\)`,
			`CORRELATED SCALAR SUBQUERY \d+`, `SEARCH a USING INTEGER PRIMARY KEY \(rowid=\?\)`)},
		{"release sorts delete", releaseSortsSQL, []any{"[3,2,1]"}, wantPlan(`SEARCH category_sorts USING INTEGER PRIMARY KEY \(rowid=\?\)`,
			`CORRELATED SCALAR SUBQUERY \d+`, `SEARCH h USING PRIMARY KEY \(article_id=\?\)`)},
		{"crel read", releasePendingSQL, nil, wantPlan(`SEARCH settings USING INDEX sqlite_autoindex_settings_1 \(key=\?\)`)},
		{"release walk read", releaseWalkSQL, nil, wantPlan(`SEARCH settings USING INDEX sqlite_autoindex_settings_1 \(key=\?\)`)},
		{"release walk clear", releaseWalkClearSQL, nil, wantPlan(`SEARCH settings USING INDEX sqlite_autoindex_settings_1 \(key=\?\)`)},
	})
	for _, u := range []struct {
		name string
		sql  string
		args []any
	}{{"crel mark", releaseMarkSQL, nil}, {"crel clear", releaseClearSQL, nil}, {"release walk set", releaseWalkSetSQL, []any{7}}} {
		for _, l := range planLines(t, s, u.sql, u.args...) {
			if dataAccess(l) {
				t.Errorf("%s: plan line %q, want an upsert that reads nothing", u.name, l)
			}
		}
	}
}
