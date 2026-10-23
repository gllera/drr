package engine

import (
	"database/sql"
	"errors"
	"maps"
	"reflect"
	"slices"
	"testing"
)

// The sorting writes (D136): verdicts, misses, the candidates of a
// round and its window, and the cgen rule.

// treeVersion reads ctv in its own read transaction.
func treeVersion(t *testing.T, s *Store) int64 {
	t.Helper()
	var v int64
	mustRead(t, s, func(tx *Tx) (err error) { v, err = tx.CategoryTreeVersion(ctx); return err })
	return v
}

// cgenOf reads the settings row cgen.
func cgenOf(t *testing.T, s *Store) int64 {
	t.Helper()
	return queryInt(t, s, `SELECT value FROM settings WHERE key = 'cgen'`)
}

// applySorts runs one ApplySorts in its own write.
func applySorts(t *testing.T, s *Store, tv int64, vs ...SortVerdict) (applied int, stale bool) {
	t.Helper()
	mustWrite(t, s, func(tx *Tx) (err error) { applied, stale, err = tx.ApplySorts(ctx, tv, vs); return err })
	return applied, stale
}

// recordMisses runs one RecordMisses in its own write; tv must be current.
func recordMisses(t *testing.T, s *Store, tv int64, ids ...int64) []int64 {
	t.Helper()
	var un []int64
	var stale bool
	mustWrite(t, s, func(tx *Tx) (err error) { un, stale, err = tx.RecordMisses(ctx, tv, ids, nil); return err })
	if stale {
		t.Fatalf("RecordMisses(tv %d): stale", tv)
	}
	return un
}

// sortSnapshot is everything a sorting write may change: the sorts rows, the
// hits, every categories row's counters, gen and cgen.
func sortSnapshot(t *testing.T, s *Store) []string {
	t.Helper()
	out := queryStrings(t, s, `SELECT 'sort ' || article_id || ' ' || tv || '/' || state || '/' || misses FROM category_sorts ORDER BY article_id`)
	out = append(out, queryStrings(t, s, `SELECT 'hit ' || article_id || ' ' || category || ' ' || read FROM category_hits ORDER BY article_id, category`)...)
	out = append(out, queryStrings(t, s, `SELECT 'category ' || id || ' ' || total || '/' || unread FROM categories ORDER BY id`)...)
	return append(out, queryStrings(t, s, `SELECT key || ' ' || value FROM settings WHERE key IN ('gen', 'cgen') ORDER BY key`)...)
}

// catHits maps each category hit of article id to its read flag.
func catHits(t *testing.T, s *Store, id int64) map[int64]bool {
	t.Helper()
	out := map[int64]bool{}
	mustRead(t, s, func(tx *Tx) error {
		rows, err := tx.tx.QueryContext(ctx, `SELECT category, read FROM category_hits WHERE article_id = ?`, id)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var c int64
			var read bool
			if err := rows.Scan(&c, &read); err != nil {
				return err
			}
			out[c] = read
		}
		return rows.Err()
	})
	return out
}

// catCount reads one categories row's counters, the sentinel included.
func catCount(t *testing.T, s *Store, id int64) [2]int64 {
	t.Helper()
	var c [2]int64
	mustRead(t, s, func(tx *Tx) error {
		return tx.tx.QueryRowContext(ctx, `SELECT total, unread FROM categories WHERE id = ?`, id).Scan(&c[0], &c[1])
	})
	return c
}

// sortRow is one category_sorts row; ok is false when the article has none.
type sortRow struct {
	TV, State, Misses int64
	ok                bool
}

func sortRowOf(t *testing.T, s *Store, id int64) sortRow {
	t.Helper()
	var r sortRow
	mustRead(t, s, func(tx *Tx) error {
		err := tx.tx.QueryRowContext(ctx, `SELECT tv, state, misses FROM category_sorts WHERE article_id = ?`, id).
			Scan(&r.TV, &r.State, &r.Misses)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		r.ok = err == nil
		return err
	})
	return r
}

// sortStore is a store with one feed and n articles (ids 0..n-1), unread.
func sortStore(t *testing.T, n int) (*Store, int) {
	t.Helper()
	s := openT(t, Options{})
	feed := addFeed(t, s, "https://sort.example/1")
	titles := make([]string, n)
	for i := range titles {
		titles[i] = "t" + string(rune('a'+i%26))
	}
	if got := phase(t, s, 1000, feed, titles...).IDs; len(got) != n || got[0] != 0 {
		t.Fatalf("seeded ids %v", got)
	}
	return s, feed
}

func TestApplySortsRollsUpAncestors(t *testing.T) {
	s, feed := sortStore(t, 1)
	offers := addCat(t, s, TopLevel, "offers")
	clothes := addCat(t, s, offers, "clothes")
	shoes := addCat(t, s, clothes, "shoes")
	const a = int64(0)
	tv := treeVersion(t, s)
	gen0 := settingsOf(t, s).Gen

	if applied, stale := applySorts(t, s, tv, SortVerdict{ID: a, Categories: []int64{shoes}}); applied != 1 || stale {
		t.Fatalf("ApplySorts = %d, %v; want 1, false", applied, stale)
	}
	if got, want := catHits(t, s, a), map[int64]bool{shoes: false, clothes: false, offers: false}; !reflect.DeepEqual(got, want) {
		t.Errorf("hits = %v, want %v", got, want)
	}
	for _, c := range []int64{offers, clothes, shoes} {
		if got := catCount(t, s, c); got != [2]int64{1, 1} {
			t.Errorf("branch %d total/unread = %v, want [1 1]", c, got)
		}
	}
	if got := catCount(t, s, NoCategory); got != [2]int64{0, 0} {
		t.Errorf("sentinel = %v, want untouched", got)
	}
	if g := settingsOf(t, s).Gen; g != gen0+1 {
		t.Errorf("gen %d -> %d, want one bump", gen0, g)
	}
	if got := sortRowOf(t, s, a); got != (sortRow{TV: tv, State: 1, Misses: 0, ok: true}) {
		t.Errorf("sorts row = %+v, want (%d, 1, 0)", got, tv)
	}

	// A read article's hits carry its flag; its unread counters stay put.
	b := phase(t, s, 2000, feed, "sandals").IDs[0]
	mustWrite(t, s, func(tx *Tx) error { _, err := tx.MarkRead(ctx, []int64{b}, true); return err })
	applySorts(t, s, tv, SortVerdict{ID: b, Categories: []int64{shoes}})
	if got, want := catHits(t, s, b), map[int64]bool{shoes: true, clothes: true, offers: true}; !reflect.DeepEqual(got, want) {
		t.Errorf("read article's hits = %v, want %v", got, want)
	}
	if got := catCount(t, s, offers); got != [2]int64{2, 1} {
		t.Errorf("offers after a read hit = %v, want [2 1]", got)
	}
	requireRecount(t, s, "end")
}

func TestApplySortsNoneGoesToTheSentinel(t *testing.T) {
	s, _ := sortStore(t, 1)
	spain := addCat(t, s, TopLevel, "spain")
	applySorts(t, s, treeVersion(t, s), SortVerdict{ID: 0})
	if got, want := catHits(t, s, 0), map[int64]bool{NoCategory: false}; !reflect.DeepEqual(got, want) {
		t.Errorf("hits = %v, want %v", got, want)
	}
	mustRead(t, s, func(tx *Tx) error {
		total, unread, err := tx.Uncategorized(ctx)
		if err != nil || total != 1 || unread != 1 {
			t.Errorf("Uncategorized = %d, %d, %v; want 1, 1", total, unread, err)
		}
		return nil
	})
	if got := catCount(t, s, spain); got != [2]int64{0, 0} {
		t.Errorf("spain = %v, want [0 0]", got)
	}
	requireRecount(t, s, "end")
}

func TestApplySortsReplacesEarlierHits(t *testing.T) {
	s, _ := sortStore(t, 1)
	spain := addCat(t, s, TopLevel, "spain")
	offers := addCat(t, s, TopLevel, "offers")
	applySorts(t, s, treeVersion(t, s), SortVerdict{ID: 0, Categories: []int64{spain}})
	addCat(t, s, TopLevel, "misc") // a newer tree
	tv := treeVersion(t, s)
	applySorts(t, s, tv, SortVerdict{ID: 0, Categories: []int64{offers}})
	if got, want := catHits(t, s, 0), map[int64]bool{offers: false}; !reflect.DeepEqual(got, want) {
		t.Errorf("hits = %v, want %v", got, want)
	}
	if got := catCount(t, s, spain); got != [2]int64{0, 0} {
		t.Errorf("spain = %v, want [0 0]", got)
	}
	if got := catCount(t, s, offers); got != [2]int64{1, 1} {
		t.Errorf("offers = %v, want [1 1]", got)
	}
	if got := sortRowOf(t, s, 0); got.TV != tv || got.State != 1 {
		t.Errorf("sorts row = %+v, want tv %d state 1", got, tv)
	}
	requireRecount(t, s, "end")
}

func TestApplySortsStaleTree(t *testing.T) {
	s, _ := sortStore(t, 1)
	spain := addCat(t, s, TopLevel, "spain")
	tv := treeVersion(t, s)
	gen0, cgen0 := settingsOf(t, s).Gen, cgenOf(t, s)
	applied, stale := applySorts(t, s, tv-1, SortVerdict{ID: 0, Categories: []int64{spain}})
	if applied != 0 || !stale {
		t.Fatalf("ApplySorts(tv-1) = %d, %v; want 0, true", applied, stale)
	}
	if n := queryInt(t, s, `SELECT count(*) FROM category_hits`); n != 0 {
		t.Errorf("%d hits written by a stale verdict", n)
	}
	if r := sortRowOf(t, s, 0); r.ok {
		t.Errorf("a stale verdict wrote a sorts row %+v", r)
	}
	if g, c := settingsOf(t, s).Gen, cgenOf(t, s); g != gen0 || c != cgen0 {
		t.Errorf("gen %d -> %d, cgen %d -> %d; want neither to move", gen0, g, cgen0, c)
	}
	if got := catCount(t, s, spain); got != [2]int64{0, 0} {
		t.Errorf("spain = %v, want [0 0]", got)
	}
}

// An article deleted between a round's read and its write (the categories
// plan's Review Focus 3, D136): no orphan hit or sorts row.
func TestApplySortsSkipsDeletedArticles(t *testing.T) {
	s, _ := sortStore(t, 1)
	other := addFeed(t, s, "https://sort.example/2")
	gone := phase(t, s, 2000, other, "doomed").IDs[0]
	spain := addCat(t, s, TopLevel, "spain")
	tv := treeVersion(t, s)
	mustWrite(t, s, func(tx *Tx) error { _, err := tx.DeleteFeedBatch(ctx, other, 10); return err })

	applied, stale := applySorts(t, s, tv,
		SortVerdict{ID: gone, Categories: []int64{spain}},
		SortVerdict{ID: 0, Categories: []int64{spain}},
		SortVerdict{ID: 999},
	)
	if applied != 1 || stale {
		t.Fatalf("ApplySorts = %d, %v; want 1 (the live article only), false", applied, stale)
	}
	for _, id := range []int64{gone, 999} {
		if h := catHits(t, s, id); len(h) != 0 {
			t.Errorf("article %d (no row) got hits %v", id, h)
		}
		if r := sortRowOf(t, s, id); r.ok {
			t.Errorf("article %d (no row) got a sorts row %+v", id, r)
		}
	}
	if got := catCount(t, s, spain); got != [2]int64{1, 1} {
		t.Errorf("spain = %v, want [1 1]", got)
	}
	if got := catCount(t, s, NoCategory); got != [2]int64{0, 0} {
		t.Errorf("sentinel = %v, want [0 0]", got)
	}
	requireRecount(t, s, "end")
}

// A gone or unknown branch is dropped from a verdict; a verdict left with
// none goes to the sentinel, as an empty one does (D136).
func TestApplySortsDropsGoneBranches(t *testing.T) {
	s, _ := sortStore(t, 2)
	offers := addCat(t, s, TopLevel, "offers")
	home := addCat(t, s, offers, "home")
	spain := addCat(t, s, TopLevel, "spain")
	exec(t, s, `UPDATE categories SET gone = 1 WHERE id = ?`, spain)
	tv := treeVersion(t, s)
	applied, _ := applySorts(t, s, tv,
		SortVerdict{ID: 0, Categories: []int64{spain, home, 77}},
		SortVerdict{ID: 1, Categories: []int64{spain, 77}},
	)
	if applied != 2 {
		t.Fatalf("applied = %d, want 2", applied)
	}
	if got, want := catHits(t, s, 0), map[int64]bool{home: false, offers: false}; !reflect.DeepEqual(got, want) {
		t.Errorf("article 0 hits = %v, want %v", got, want)
	}
	if got, want := catHits(t, s, 1), map[int64]bool{NoCategory: false}; !reflect.DeepEqual(got, want) {
		t.Errorf("article 1 hits = %v, want %v", got, want)
	}
	if got := catCount(t, s, spain); got != [2]int64{0, 0} {
		t.Errorf("gone spain = %v, want [0 0]", got)
	}
	requireRecount(t, s, "end")
}

func TestRecordMisses(t *testing.T) {
	s, _ := sortStore(t, 2)
	spain := addCat(t, s, TopLevel, "spain")
	const a = int64(0)
	applySorts(t, s, treeVersion(t, s), SortVerdict{ID: a, Categories: []int64{spain}})
	addCat(t, s, TopLevel, "offers")
	tv := treeVersion(t, s)

	for i, want := range []sortRow{{TV: tv, State: 0, Misses: 1, ok: true}, {TV: tv, State: 0, Misses: 2, ok: true}} {
		gen0 := settingsOf(t, s).Gen
		if un := recordMisses(t, s, tv, a); len(un) != 0 {
			t.Errorf("miss %d: unsortable %v, want none", i+1, un)
		}
		if got := sortRowOf(t, s, a); got != want {
			t.Errorf("miss %d: sorts row %+v, want %+v", i+1, got, want)
		}
		if got := catHits(t, s, a); !reflect.DeepEqual(got, map[int64]bool{spain: false}) {
			t.Errorf("miss %d: hits %v, want the earlier sort's", i+1, got)
		}
		if g := settingsOf(t, s).Gen; g != gen0 {
			t.Errorf("miss %d: gen moved %d -> %d with no hit change", i+1, gen0, g)
		}
	}
	gen0 := settingsOf(t, s).Gen
	if un := recordMisses(t, s, tv, a); !reflect.DeepEqual(un, []int64{a}) {
		t.Errorf("third miss: unsortable %v, want [%d]", un, a)
	}
	if got := sortRowOf(t, s, a); got != (sortRow{TV: tv, State: 2, Misses: SortMissLimit, ok: true}) {
		t.Errorf("third miss: sorts row %+v, want state 2", got)
	}
	if h := catHits(t, s, a); len(h) != 0 {
		t.Errorf("an unsortable article kept hits %v", h)
	}
	if got := catCount(t, s, spain); got != [2]int64{0, 0} {
		t.Errorf("spain = %v, want [0 0]", got)
	}
	if g := settingsOf(t, s).Gen; g != gen0+1 {
		t.Errorf("gen %d -> %d, want one bump for the deleted hits", gen0, g)
	}
	var n int64
	mustRead(t, s, func(tx *Tx) (err error) { n, err = tx.UnsortableCount(ctx); return err })
	if n != 1 {
		t.Errorf("UnsortableCount = %d, want 1", n)
	}

	addCat(t, s, TopLevel, "misc")
	tv2 := treeVersion(t, s)
	if un := recordMisses(t, s, tv2, a, 999); len(un) != 0 {
		t.Errorf("miss under a newer tv: unsortable %v, want none", un)
	}
	if got := sortRowOf(t, s, a); got != (sortRow{TV: tv2, State: 0, Misses: 1, ok: true}) {
		t.Errorf("miss under a newer tv: sorts row %+v, want the count restarted at 1", got)
	}
	if r := sortRowOf(t, s, 999); r.ok {
		t.Errorf("a miss for an id with no article wrote a sorts row %+v", r)
	}
	mustRead(t, s, func(tx *Tx) (err error) { n, err = tx.UnsortableCount(ctx); return err })
	if n != 0 {
		t.Errorf("UnsortableCount after the restart = %d, want 0", n)
	}
	requireRecount(t, s, "end")
}

// RecordMissesAgain restarts the count of each id in first at 1 under tv
// whatever its row held (D136, `drr category sort --again`): an
// unsortable row becomes pending (it holds no hit, so no counter moves), a
// pending one starts over, a sorted one keeps its hits as any first miss
// does; a repeat of an id in the same call counts on from the restart, and
// an id outside first counts as RecordMisses does.
func TestRecordMissesAgain(t *testing.T) {
	s, _ := sortStore(t, 4)
	spain := addCat(t, s, TopLevel, "spain")
	tv := treeVersion(t, s)
	const un, pending, sorted, plain = int64(0), int64(1), int64(2), int64(3)
	applySorts(t, s, tv, SortVerdict{ID: sorted, Categories: []int64{spain}})
	recordMisses(t, s, tv, un, pending, plain)
	recordMisses(t, s, tv, un, pending, plain)
	recordMisses(t, s, tv, un)
	if r := sortRowOf(t, s, un); r.State != 2 {
		t.Fatalf("premise: %+v", r)
	}
	gen0 := settingsOf(t, s).Gen
	var got []int64
	mustWrite(t, s, func(tx *Tx) (err error) {
		var stale bool
		got, stale, err = tx.RecordMissesAgain(ctx, tv, []int64{un, pending, sorted, plain, pending}, []int64{un, pending, sorted}, nil)
		if stale {
			t.Fatal("stale")
		}
		return err
	})
	if len(got) != 1 || got[0] != plain {
		t.Errorf("unsortable = %v, want [%d]: only the one counted on", got, plain)
	}
	for id, want := range map[int64]sortRow{
		un:      {TV: tv, State: 0, Misses: 1, ok: true},
		pending: {TV: tv, State: 0, Misses: 2, ok: true}, // restarted, then its repeat
		sorted:  {TV: tv, State: 0, Misses: 1, ok: true},
		plain:   {TV: tv, State: 2, Misses: SortMissLimit, ok: true},
	} {
		if r := sortRowOf(t, s, id); r != want {
			t.Errorf("article %d: %+v, want %+v", id, r, want)
		}
	}
	if h := catHits(t, s, sorted); !reflect.DeepEqual(h, map[int64]bool{spain: false}) {
		t.Errorf("the sorted article's hits = %v, want spain's kept", h)
	}
	if g := settingsOf(t, s).Gen; g != gen0 {
		t.Errorf("gen %d -> %d with no hit change", gen0, g)
	}
	requireRecount(t, s, "end")
}

func TestSortCandidates(t *testing.T) {
	s, _ := sortStore(t, 10)
	spain := addCat(t, s, TopLevel, "spain")
	applySorts(t, s, treeVersion(t, s), SortVerdict{ID: 3, Categories: []int64{spain}}, SortVerdict{ID: 5})
	addCat(t, s, TopLevel, "offers")
	tv := treeVersion(t, s)
	applySorts(t, s, tv, SortVerdict{ID: 7, Categories: []int64{spain}})
	recordMisses(t, s, tv, 6)
	for range SortMissLimit {
		recordMisses(t, s, tv, 8)
	}
	candidates := func(from, upto int64, limit int) []int64 {
		var out []int64
		mustRead(t, s, func(tx *Tx) (err error) { out, err = tx.SortCandidates(ctx, from, upto, tv, limit); return err })
		return out
	}
	for _, c := range []struct {
		from, upto int64
		limit      int
		want       []int64
	}{
		{0, 9, 100, []int64{9, 6, 5, 4, 3, 2, 1, 0}}, // 7 sorted and 8 unsortable under tv; 3, 5 under an older one; 6 pending
		{2, 6, 100, []int64{6, 5, 4, 3, 2}},
		{0, 9, 3, []int64{9, 6, 5}},
		{0, 99, 1, []int64{9}},
		{8, 8, 10, nil},
	} {
		if got := candidates(c.from, c.upto, c.limit); !slices.Equal(got, c.want) {
			t.Errorf("SortCandidates(%d, %d, limit %d) = %v, want %v", c.from, c.upto, c.limit, got, c.want)
		}
	}
	// Under a tree version no row holds, every article in the range is a
	// candidate, settled or not (drr category sort --again, D136).
	var all []int64
	mustRead(t, s, func(tx *Tx) (err error) { all, err = tx.SortCandidates(ctx, 0, 9, UnheldTreeVersion, 100); return err })
	if want := []int64{9, 8, 7, 6, 5, 4, 3, 2, 1, 0}; !slices.Equal(all, want) {
		t.Errorf("SortCandidates under UnheldTreeVersion = %v, want %v", all, want)
	}
	mustRead(t, s, func(tx *Tx) error {
		if _, err := tx.SortCandidates(ctx, 0, 9, tv, 0); err == nil {
			t.Error("SortCandidates with limit 0: no error")
		}
		return nil
	})
}

func TestSortWindowStart(t *testing.T) {
	s := openT(t, Options{})
	start := func(since int64) (int64, bool) {
		var id int64
		var ok bool
		mustRead(t, s, func(tx *Tx) (err error) { id, ok, err = tx.SortWindowStart(ctx, since); return err })
		return id, ok
	}
	if id, ok := start(0); ok {
		t.Errorf("empty store: SortWindowStart = %d, true; want ok false", id)
	}
	fa := addFeed(t, s, "https://sort.example/a")
	fb := addFeed(t, s, "https://sort.example/b")
	phase(t, s, 100, fa, "a0", "a1") // 0, 1
	phase(t, s, 200, fb, "b2")       // 2
	phase(t, s, 300, fa, "a3")       // 3
	phase(t, s, 400, fb, "b4", "b5") // 4, 5
	for _, c := range []struct {
		since, want int64
		ok          bool
	}{
		{0, 0, true},
		{100, 0, true},
		{150, 2, true}, // a's first is 3, b's is 2
		{250, 3, true}, // a's first is 3, b's is 4
		{350, 4, true}, // a has none
		{400, 4, true},
		{401, 0, false}, // nothing that recent
	} {
		id, ok := start(c.since)
		if ok != c.ok || (ok && id != c.want) {
			t.Errorf("SortWindowStart(%d) = %d, %v; want %d, %v", c.since, id, ok, c.want, c.ok)
		}
	}
}

// The cgen rule (D136): a hit change of an article at
// or below the highest article_id in category_hits at the call's start moves
// cgen once; a change above it, or an unchanged hit set, does not, so a normal
// batch, newer than everything sorted, never moves it.
func TestCgenMovesOnlyBelowTheTop(t *testing.T) {
	s, feed := sortStore(t, 12)
	offers := addCat(t, s, TopLevel, "offers")
	spain := addCat(t, s, TopLevel, "spain")
	tv := treeVersion(t, s)
	step := func(name string, want int64, write func()) {
		t.Helper()
		write()
		if got := cgenOf(t, s); got != want {
			t.Fatalf("%s: cgen = %d, want %d", name, got, want)
		}
	}
	step("9 and 10 into a store with no hits", 0, func() {
		applySorts(t, s, tv, SortVerdict{ID: 9, Categories: []int64{offers}}, SortVerdict{ID: 10, Categories: []int64{spain}})
	})
	step("5, below the top", 1, func() { applySorts(t, s, tv, SortVerdict{ID: 5, Categories: []int64{offers}}) })
	step("11, above the top", 1, func() { applySorts(t, s, tv, SortVerdict{ID: 11, Categories: []int64{spain}}) })
	addCat(t, s, TopLevel, "misc")
	tv2 := treeVersion(t, s)
	gen0 := settingsOf(t, s).Gen
	step("5's identical set under a newer tv", 1, func() { applySorts(t, s, tv2, SortVerdict{ID: 5, Categories: []int64{offers}}) })
	if g := settingsOf(t, s).Gen; g != gen0 {
		t.Errorf("an unchanged hit set moved gen %d -> %d", gen0, g)
	}
	step("5's set changed", 2, func() { applySorts(t, s, tv2, SortVerdict{ID: 5, Categories: []int64{spain}}) })
	step("two misses of 9", 2, func() { recordMisses(t, s, tv2, 9); recordMisses(t, s, tv2, 9) })
	step("9 unsortable", 3, func() {
		if un := recordMisses(t, s, tv2, 9); !slices.Equal(un, []int64{9}) {
			t.Fatalf("unsortable = %v, want [9]", un)
		}
	})
	if got := slices.Sorted(maps.Keys(catHits(t, s, 9))); len(got) != 0 {
		t.Errorf("9 kept hits %v", got)
	}
	step("11's identical set: the top, unchanged", 3, func() { applySorts(t, s, tv2, SortVerdict{ID: 11, Categories: []int64{spain}}) })
	step("11's set changed: the top itself leaves a lane", 4, func() {
		applySorts(t, s, tv2, SortVerdict{ID: 11, Categories: []int64{offers}})
	})
	more := phase(t, s, 2000, feed, "n12", "n13").IDs
	step("a normal batch, newer than everything sorted", 4, func() {
		applySorts(t, s, tv2, SortVerdict{ID: more[0], Categories: []int64{spain}}, SortVerdict{ID: more[1]})
	})
	requireRecount(t, s, "end")
}

// A miss answered under a tree that changed while the model ran writes
// nothing (D136): it cannot count a miss against the new tree, nor
// turn an article unsortable and drop its hits.
func TestRecordMissesStaleTree(t *testing.T) {
	s, _ := sortStore(t, 2)
	spain := addCat(t, s, TopLevel, "spain")
	tv := treeVersion(t, s)
	applySorts(t, s, tv, SortVerdict{ID: 0, Categories: []int64{spain}})
	for range SortMissLimit - 1 {
		recordMisses(t, s, tv, 1) // one more would make 1 unsortable
	}
	addCat(t, s, TopLevel, "offers") // the tree changes while the model runs
	before := sortSnapshot(t, s)
	for range SortMissLimit {
		var un []int64
		var stale bool
		mustWrite(t, s, func(tx *Tx) (err error) { un, stale, err = tx.RecordMisses(ctx, tv, []int64{0, 1}, nil); return err })
		if !stale || len(un) != 0 {
			t.Fatalf("RecordMisses(stale tv) = %v, %v; want none, stale", un, stale)
		}
	}
	if after := sortSnapshot(t, s); !slices.Equal(after, before) {
		t.Errorf("a stale RecordMisses wrote:\nbefore %q\nafter  %q", before, after)
	}
}

// The writes refuse a read transaction; the reads run on one.
func TestSortWritesRefuseAReadTransaction(t *testing.T) {
	s, _ := sortStore(t, 1)
	tv := treeVersion(t, s)
	mustRead(t, s, func(tx *Tx) error {
		if _, _, err := tx.ApplySorts(ctx, tv, []SortVerdict{{ID: 0}}); !errors.Is(err, errReadOnly) {
			t.Errorf("ApplySorts on a read: %v, want errReadOnly", err)
		}
		if _, _, err := tx.RecordMisses(ctx, tv, []int64{0}, nil); !errors.Is(err, errReadOnly) {
			t.Errorf("RecordMisses on a read: %v, want errReadOnly", err)
		}
		if n, err := tx.UnsortableCount(ctx); err != nil || n != 0 {
			t.Errorf("UnsortableCount on a read = %d, %v; want 0, nil", n, err)
		}
		return nil
	})
	if r := sortRowOf(t, s, 0); r.ok {
		t.Errorf("a refused write left a sorts row %+v", r)
	}
}

// D137: SortSources is each live article's feed and its feed's tag.
func TestSortSources(t *testing.T) {
	s := openT(t, Options{})
	f1 := addFeed(t, s, "https://src.example/1", func(f *NewFeed) { f.Tag = "ofertas" })
	f2 := addFeed(t, s, "https://src.example/2")
	ids := slices.Concat(phase(t, s, 1000, f1, "a", "b").IDs, phase(t, s, 1001, f2, "c").IDs)
	mustWrite(t, s, func(tx *Tx) error {
		_, err := tx.tx.ExecContext(ctx, `DELETE FROM articles WHERE id = ?`, ids[1])
		return err
	})
	var got map[int64]ArticleSource
	mustRead(t, s, func(tx *Tx) (err error) { got, err = tx.SortSources(ctx, ids); return err })
	want := map[int64]ArticleSource{ids[0]: {Feed: int64(f1), Tag: "ofertas"}, ids[2]: {Feed: int64(f2), Tag: ""}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("SortSources = %v, want %v", got, want)
	}
}

// D137: the third miss of an article with a fallback places it there
// by the verdict path: hits on the branch and its ancestors, sorted, counters
// moved once, never unsortable. Without a fallback it is unsortable as ever.
func TestRecordMissesFallback(t *testing.T) {
	s, _ := sortStore(t, 3)
	top := addCat(t, s, TopLevel, "top")
	sub := addCat(t, s, top, "sub")
	tv := treeVersion(t, s)
	const a, b = int64(0), int64(1)
	misses := func(tv int64, fb map[int64]int64, ids ...int64) (un []int64, stale bool) {
		mustWrite(t, s, func(tx *Tx) (err error) { un, stale, err = tx.RecordMisses(ctx, tv, ids, fb); return err })
		return un, stale
	}
	fb := map[int64]int64{a: sub}
	for i := range 2 {
		if un, _ := misses(tv, fb, a, b); len(un) != 0 {
			t.Fatalf("miss %d: unsortable %v", i+1, un)
		}
	}
	gen0, cgen0 := settingsOf(t, s).Gen, cgenOf(t, s)
	un, stale := misses(tv, fb, a, b)
	if stale || !reflect.DeepEqual(un, []int64{b}) {
		t.Fatalf("third miss: unsortable %v stale %v, want only %d", un, stale, b)
	}
	if got := catHits(t, s, a); !reflect.DeepEqual(got, map[int64]bool{sub: false, top: false}) {
		t.Errorf("hits of the fallen-back article = %v, want sub and top", got)
	}
	if r := sortRowOf(t, s, a); r != (sortRow{TV: tv, State: 1, Misses: 0, ok: true}) {
		t.Errorf("sorts row = %+v, want sorted", r)
	}
	if r := sortRowOf(t, s, b); r.State != 2 {
		t.Errorf("article without a fallback: sorts row %+v, want unsortable", r)
	}
	for _, c := range []int64{sub, top} {
		if got := catCount(t, s, c); got != [2]int64{1, 1} {
			t.Errorf("category %d counters = %v, want [1 1]", c, got)
		}
	}
	if g := settingsOf(t, s).Gen; g != gen0+1 {
		t.Errorf("gen %d -> %d, want one bump", gen0, g)
	}
	// No category_hits row existed when the call began (the first two misses
	// wrote none), so the D136 rule's top is unset and no hit change reaches
	// it: the fallback moves gen but not cgen.
	if c := cgenOf(t, s); c != cgen0 {
		t.Errorf("cgen %d -> %d, want it unmoved: no hit existed at the call's start", cgen0, c)
	}
	requireSortedHaveHits(t, s, "after the fallback")
	requireRecount(t, s, "after the fallback")

	// A stale tv writes nothing.
	addCat(t, s, TopLevel, "later")
	before := sortSnapshot(t, s)
	if un, stale := misses(tv, map[int64]int64{2: sub}, 2); !stale || len(un) != 0 {
		t.Errorf("stale tv: %v %v, want none and stale", un, stale)
	}
	if after := sortSnapshot(t, s); !slices.Equal(before, after) {
		t.Errorf("a stale RecordMisses wrote:\nbefore %q\nafter  %q", before, after)
	}
}

// D137: RecordMissesAgain falls back the same way.
func TestRecordMissesAgainFallback(t *testing.T) {
	s, _ := sortStore(t, 1)
	sub := addCat(t, s, TopLevel, "sub")
	tv := treeVersion(t, s)
	fb := map[int64]int64{0: sub}
	for i := range 2 { // the first miss of the run restarts the count; the next one counts on
		first := []int64{0}
		if i > 0 {
			first = nil
		}
		mustWrite(t, s, func(tx *Tx) error { _, _, err := tx.RecordMissesAgain(ctx, tv, []int64{0}, first, fb); return err })
	}
	var un []int64
	mustWrite(t, s, func(tx *Tx) (err error) { un, _, err = tx.RecordMissesAgain(ctx, tv, []int64{0}, nil, fb); return err })
	if len(un) != 0 || sortRowOf(t, s, 0).State != 1 || len(catHits(t, s, 0)) != 1 {
		t.Errorf("again fallback: unsortable %v, row %+v, hits %v", un, sortRowOf(t, s, 0), catHits(t, s, 0))
	}
}
