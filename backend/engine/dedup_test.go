package engine

import (
	"database/sql"
	"fmt"
	"os"
	"slices"
	"testing"
)

// D184: the cross-feed dedup keys (schema 13).

// recordKeys runs RecordDedupKeys for feed's articles at stamp, in its own
// Write, as the feed's session runs it after its Append.
func recordKeys(t *testing.T, s *Store, feed int, stamp int64, keys ...DedupKey) []DedupCopy {
	t.Helper()
	var out []DedupCopy
	mustWrite(t, s, func(tx *Tx) (err error) { out, err = tx.RecordDedupKeys(ctx, feed, stamp, keys); return err })
	return out
}

// keyedPhase appends one article per hash for feed at stamp and records its
// key in the same Write, as the feed's session does: the copies come back
// with the ids.
func keyedPhase(t *testing.T, s *Store, stamp int64, feed int, hashes ...int64) ([]int64, []DedupCopy) {
	t.Helper()
	arts := make([]*Prepared, len(hashes))
	for i, h := range hashes {
		arts[i] = prepT(t, ArticleData{FeedID: feed, FetchedAt: stamp, Title: fmt.Sprint("deal ", h), Content: "<p>deal</p>"})
	}
	var (
		r      AppendResult
		copies []DedupCopy
	)
	mustWrite(t, s, func(tx *Tx) (err error) {
		if r, err = tx.Append(ctx, stamp, arts, nil); err != nil {
			return err
		}
		keys := make([]DedupKey, len(hashes))
		for i, h := range hashes {
			keys[i] = DedupKey{ID: r.IDs[i], Hash: h}
		}
		copies, err = tx.RecordDedupKeys(ctx, feed, r.Stamp, keys)
		return err
	})
	return r.IDs, copies
}

func readFlag(t *testing.T, s *Store, id int64) bool {
	t.Helper()
	return queryInt(t, s, `SELECT read FROM articles WHERE id = ?`, id) == 1
}

// A copy of a deal another feed stored is stored read, in the session that
// appends it: the first copy stays unread, the feed's unread counter and a
// watch rule's move by the mark (each equal to its recount), rgen moves once
// and gen once (the Append's), and the copy names the first copy. A feed's own
// repeat is not marked, nor is an article whose hash no other feed holds; a
// hash 0 is a hash like any other.
func TestRecordDedupKeysMarksAnotherFeedsCopy(t *testing.T) {
	t.Parallel()
	s := openT(t, Options{})
	a := addFeed(t, s, "https://a.example/deals")
	b := addFeed(t, s, "https://b.example/deals")
	setRule(t, s, "deals", "title=/deal/", 1)
	const t0 = 1_000_000

	first, copies := keyedPhase(t, s, t0, a, 42, 0)
	if len(copies) != 0 {
		t.Fatalf("the first copies = %+v, want none marked", copies)
	}
	again, copies := keyedPhase(t, s, t0+60, a, 42)
	if len(copies) != 0 || readFlag(t, s, again[0]) {
		t.Fatalf("the feed's own repeat = %+v, read %v; want it unread", copies, readFlag(t, s, again[0]))
	}

	before := settingsOf(t, s)
	later, copies := keyedPhase(t, s, t0+day, b, 42, 7, 0)
	if want := []DedupCopy{{ID: later[0], Earlier: first[0]}, {ID: later[2], Earlier: first[1]}}; !slices.Equal(copies, want) {
		t.Fatalf("copies = %+v, want %+v", copies, want)
	}
	for id, want := range map[int64]bool{first[0]: false, first[1]: false, again[0]: false, later[0]: true, later[1]: false, later[2]: true} {
		if got := readFlag(t, s, id); got != want {
			t.Errorf("article %d read = %v, want %v", id, got, want)
		}
	}
	after := settingsOf(t, s)
	if after.RGen != before.RGen+1 || after.Gen != before.Gen+1 {
		t.Errorf("gen %d → %d, rgen %d → %d; want each +1", before.Gen, after.Gen, before.RGen, after.RGen)
	}
	if f := feedRow(t, s, b); f.Total != 3 || f.Unread != 1 {
		t.Errorf("feed b total/unread = %d/%d, want 3/1", f.Total, f.Unread)
	}
	if n := queryInt(t, s, `SELECT unread FROM watch_rules WHERE name = 'deals'`); n != 4 {
		t.Errorf("the rule's unread = %d, want 4: the marked hits mirrored", n)
	}
	if n := queryInt(t, s, `SELECT count(*) FROM dedup_keys`); n != 6 {
		t.Errorf("%d dedup rows, want one per keyed article, 6", n)
	}
	requireRecount(t, s, "after the marks")
	requireClean(t, s)

	// A session with no copy marks nothing and leaves rgen.
	before = settingsOf(t, s)
	if _, copies := keyedPhase(t, s, t0+day+60, b, 9); len(copies) != 0 {
		t.Fatalf("a new hash = %+v, want no copy", copies)
	}
	if after := settingsOf(t, s); after.RGen != before.RGen {
		t.Errorf("rgen %d → %d with nothing marked", before.RGen, after.RGen)
	}
}

// A feed's own repost within the window is never marked, even when another
// feed holds the key: A, then B (stored read), then A' (A reposts) and B'
// (B reposts) both stay unread. In one session, of two articles with one hash
// that another feed holds, the first is marked and the second, which finds
// the first's row, its own feed's, is not.
func TestRecordDedupKeysSparesAFeedsOwnRepost(t *testing.T) {
	t.Parallel()
	s := openT(t, Options{})
	a := addFeed(t, s, "https://a.example/deals")
	b := addFeed(t, s, "https://b.example/deals")
	c := addFeed(t, s, "https://c.example/deals")
	const t0 = 1_000_000

	first, _ := keyedPhase(t, s, t0, a, 42)
	copied, copies := keyedPhase(t, s, t0+60, b, 42)
	if want := []DedupCopy{{ID: copied[0], Earlier: first[0]}}; !slices.Equal(copies, want) {
		t.Fatalf("B's copy: copies = %+v, want %+v", copies, want)
	}
	reposts := map[string]int{"A'": a, "B'": b}
	for _, name := range []string{"A'", "B'"} {
		ids, copies := keyedPhase(t, s, t0+day, reposts[name], 42)
		if len(copies) != 0 || readFlag(t, s, ids[0]) {
			t.Errorf("%s: copies = %+v, read %v; want its feed's own repost unread", name, copies, readFlag(t, s, ids[0]))
		}
	}

	twice, copies := keyedPhase(t, s, t0+day+60, c, 42, 42)
	if want := []DedupCopy{{ID: twice[0], Earlier: first[0]}}; !slices.Equal(copies, want) {
		t.Errorf("one session's two copies: copies = %+v, want the first alone %+v", copies, want)
	}
	if !readFlag(t, s, twice[0]) || readFlag(t, s, twice[1]) {
		t.Errorf("one session's two copies: read %v, %v; want the first read and the second, its feed's own repost, unread",
			readFlag(t, s, twice[0]), readFlag(t, s, twice[1]))
	}
	requireRecount(t, s, "after the reposts")
	requireClean(t, s)
}

// The window is DedupWindow from the new article's fetched_at, inclusive: a
// copy fetched exactly 7 days after the first is marked, one a second later is
// not, and that one's own row then marks the next copy, which is the first
// copy within the window.
func TestRecordDedupKeysWindow(t *testing.T) {
	t.Parallel()
	s := openT(t, Options{})
	a := addFeed(t, s, "https://a.example/deals")
	b := addFeed(t, s, "https://b.example/deals")
	c := addFeed(t, s, "https://c.example/deals")
	const t0 = 1_000_000

	ids, _ := keyedPhase(t, s, t0, a, 1, 2)
	edge, copies := keyedPhase(t, s, t0+DedupWindow, b, 1)
	if want := []DedupCopy{{ID: edge[0], Earlier: ids[0]}}; !slices.Equal(copies, want) {
		t.Errorf("at the window's edge: copies = %+v, want %+v", copies, want)
	}
	past, copies := keyedPhase(t, s, t0+DedupWindow+1, b, 2)
	if len(copies) != 0 || readFlag(t, s, past[0]) {
		t.Errorf("past the window: copies = %+v, read %v; want unread", copies, readFlag(t, s, past[0]))
	}
	next, copies := keyedPhase(t, s, t0+DedupWindow+2, c, 2)
	if want := []DedupCopy{{ID: next[0], Earlier: past[0]}}; !slices.Equal(copies, want) {
		t.Errorf("the next copy: copies = %+v, want %+v (the first within the window)", copies, want)
	}
	requireRecount(t, s, "after the window")
}

// A dedup row goes with its article (dropArticles' set statement): expiry
// and each budgeted feed-deletion batch leave no row of a deleted article and
// keep every other.
func TestDedupRowsGoWithTheirArticles(t *testing.T) {
	t.Parallel()
	s := openT(t, Options{})
	old := addFeed(t, s, "https://a.example/old", func(f *NewFeed) { f.ExpireDays = 10 })
	gone := addFeed(t, s, "https://a.example/gone")
	kept := addFeed(t, s, "https://a.example/kept")
	const t0 = 1_000_000
	expired, _ := keyedPhase(t, s, t0, old, 1, 2)
	young, _ := keyedPhase(t, s, t0+20*day, old, 3)
	doomed, _ := keyedPhase(t, s, t0+20*day, gone, 4, 5, 6)
	stays, _ := keyedPhase(t, s, t0+20*day, kept, 7)
	rows := func() []string {
		return queryStrings(t, s, `SELECT article_id FROM dedup_keys ORDER BY article_id`)
	}
	str := func(ids ...int64) []string {
		out := make([]string, len(ids))
		for i, id := range ids {
			out[i] = fmt.Sprint(id)
		}
		return out
	}

	if n, _ := expire(t, s, t0+10*day+1, ExpireBudget); n != len(expired) {
		t.Fatalf("expiry deleted %d, want %d", n, len(expired))
	}
	if got, want := rows(), str(slices.Concat(young, doomed, stays)...); !slices.Equal(got, want) {
		t.Errorf("after expiry: rows %v, want %v", got, want)
	}
	for _, want := range []FeedBatch{{Articles: 2}, {Articles: 1, Done: true}} {
		if b := deleteBatch(t, s, gone, 2); b != want {
			t.Fatalf("batch = %+v, want %+v", b, want)
		}
		requireRecount(t, s, "between batches")
	}
	if got, want := rows(), str(slices.Concat(young, stays)...); !slices.Equal(got, want) {
		t.Errorf("after the feed deletion: rows %v, want %v", got, want)
	}
	requireClean(t, s)
}

// PruneDedupKeys deletes the rows fetched more than DedupWindow before now,
// oldest first, at most budget a pass, and keeps the young ones and every
// article: gen and the counters stay.
func TestPruneDedupKeys(t *testing.T) {
	t.Parallel()
	s := openT(t, Options{})
	a := addFeed(t, s, "https://a.example/deals")
	const t0 = 1_000_000
	old, _ := keyedPhase(t, s, t0, a, 1, 2, 3)
	young, _ := keyedPhase(t, s, t0+2*day, a, 4)
	now := int64(t0 + DedupWindow + day)
	prune := func(budget int) int {
		t.Helper()
		var n int
		mustWrite(t, s, func(tx *Tx) (err error) { n, err = tx.PruneDedupKeys(ctx, now, budget); return err })
		return n
	}
	gen := settingsOf(t, s).Gen
	if n := prune(2); n != 2 {
		t.Fatalf("the first pass pruned %d, want the budget, 2", n)
	}
	if got := queryStrings(t, s, `SELECT article_id FROM dedup_keys ORDER BY article_id`); !slices.Equal(got, []string{fmt.Sprint(old[2]), fmt.Sprint(young[0])}) {
		t.Errorf("after one pass: rows %v, want the third old one and the young one", got)
	}
	if n := prune(5); n != 1 {
		t.Fatalf("the second pass pruned %d, want the last old row", n)
	}
	if n := prune(5); n != 0 {
		t.Fatalf("a third pass pruned %d, want none", n)
	}
	if n := queryInt(t, s, `SELECT count(*) FROM articles`); n != 4 {
		t.Errorf("%d articles, want all 4: a prune deletes no article", n)
	}
	if g := settingsOf(t, s).Gen; g != gen {
		t.Errorf("gen %d → %d: a prune is not reader-facing", gen, g)
	}
	requireClean(t, s)
}

// store check reports a dedup row whose article is gone, and --repair
// deletes it (D184).
func TestRepairDeletesOrphanDedupRows(t *testing.T) {
	t.Parallel()
	s := openT(t, Options{})
	a := addFeed(t, s, "https://a.example/deals")
	ids, _ := keyedPhase(t, s, 1_000_000, a, 1)
	exec(t, s, `INSERT INTO dedup_keys(article_id, hash, feed_id, fetched_at) VALUES (999, 1, ?, 1000000)`, a)
	if r := checkOf(t, s); !slices.Equal(r.Errors, []string{"1 dedup_keys rows name an article that does not exist"}) {
		t.Fatalf("check errors = %q", r.Errors)
	}
	rr, err := s.Repair(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(rr.Repaired, "deleted 1 dedup_keys rows whose article does not exist") {
		t.Errorf("repaired = %q", rr.Repaired)
	}
	if got := queryStrings(t, s, `SELECT article_id FROM dedup_keys`); !slices.Equal(got, []string{fmt.Sprint(ids[0])}) {
		t.Errorf("rows after the repair = %v, want the live article's alone", got)
	}
	requireClean(t, s)
}

// The statements' plans: the lookup and its own-feed exclusion each read the
// hash index for the hash and the window, the set delete and the prune walk
// the rowid.
func TestPlanDedupKeys(t *testing.T) {
	t.Parallel()
	runPlanRows(t, planStore(t), []planRow{
		{"earlier copy", earlierDedupSQL, []any{1, 5, 2}, wantPlan(`SEARCH dedup_keys USING INDEX dedup_keys_hash \(hash=\? AND fetched_at>\?\)`,
			`SEARCH dedup_keys USING INDEX dedup_keys_hash \(hash=\? AND fetched_at>\?\)`, `USE TEMP B-TREE FOR ORDER BY`)},
		{"set dedup row delete", deleteDedupSQL, []any{"[1,2]"}, wantPlan(`SEARCH dedup_keys USING INTEGER PRIMARY KEY \(rowid=\?\)`)},
		{"prune", pruneDedupSQL, []any{5, 7}, wantPlan(`SEARCH dedup_keys USING INTEGER PRIMARY KEY \(rowid=\?\)`, `LIST SUBQUERY 1`, `SCAN dedup_keys`)},
	})
}

// Migration 13 creates dedup_keys and gives schema 12's articles no rows.
func TestMigrate12To13AddsDedupKeys(t *testing.T) {
	dir := t.TempDir()
	full := migrations
	migrations = full[:8:8] // the baseline and migrations 6 to 12
	restored := false
	restore := func() {
		if !restored {
			migrations, restored = full, true
		}
	}
	t.Cleanup(restore)
	d, err := openDB(ctx, dir, Migrate)
	if err != nil {
		t.Fatalf("openDB at version 12: %v", err)
	}
	if err := d.Write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO feeds(url, title) VALUES ('https://a.example/f', 'A')`); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO articles(feed_id, fetched_at) VALUES (1, 100)`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := d.Close(); err != nil {
		t.Fatal(err)
	}
	restore()

	s := openAt(t, dir, Options{Mode: Migrate})
	if n := queryInt(t, s, `PRAGMA user_version`); n != SchemaVersion {
		t.Fatalf("user_version = %d, want %d", n, SchemaVersion)
	}
	if n := queryInt(t, s, `SELECT count(*) FROM dedup_keys`); n != 0 {
		t.Fatalf("%d dedup rows after the migration, want 0", n)
	}
	recordKeys(t, s, 1, 200, DedupKey{ID: 1, Hash: 5})
	if n := queryInt(t, s, `SELECT count(*) FROM dedup_keys`); n != 1 {
		t.Fatalf("%d dedup rows after recording one, want 1", n)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	d, err = openDB(ctx, dir, Existing)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	want, err := os.ReadFile(schemaGolden)
	if err != nil {
		t.Fatal(err)
	}
	if got := schemaDump(t, d); got != string(want) {
		t.Errorf("a migrated store's schema differs from %s\n--- got\n%s", schemaGolden, got)
	}
}
