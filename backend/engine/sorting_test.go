package engine

import (
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"math"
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
	mustWrite(t, s, func(tx *Tx) (err error) { un, _, stale, err = tx.RecordMisses(ctx, tv, ids, nil, nil); return err })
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

// An article deleted between a round's read and its write (D136): no orphan hit or sorts row.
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

// RecordMisses restarts the count of each id in first at 1 under tv
// whatever its row held (D136, `drr category sort --again`): an
// unsortable row becomes pending (it holds no hit, so no counter moves), a
// pending one starts over, a sorted one keeps its hits as any first miss
// does; a repeat of an id in the same call counts on from the restart, and
// an id outside first counts as any other miss.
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
		got, _, stale, err = tx.RecordMisses(ctx, tv, []int64{un, pending, sorted, plain, pending}, []int64{un, pending, sorted}, nil)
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
	s, feed := sortStore(t, 10)
	claimed := []int64{int64(feed)} // the store's one feed (D138)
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
		mustRead(t, s, func(tx *Tx) (err error) {
			out, err = tx.SortCandidates(ctx, from, upto, tv, limit, claimed)
			return err
		})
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
	mustRead(t, s, func(tx *Tx) (err error) {
		all, err = tx.SortCandidates(ctx, 0, 9, UnheldTreeVersion, 100, claimed)
		return err
	})
	if want := []int64{9, 8, 7, 6, 5, 4, 3, 2, 1, 0}; !slices.Equal(all, want) {
		t.Errorf("SortCandidates under UnheldTreeVersion = %v, want %v", all, want)
	}
	mustRead(t, s, func(tx *Tx) error {
		if _, err := tx.SortCandidates(ctx, 0, 9, tv, 0, claimed); err == nil {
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

// A verdict that leaves an article's hit set as it is keeps the rows only
// when each carries the article's read flag (writeVerdicts): a hit whose flag
// went out of step with the article's is rewritten with the article's, as
// any changed set is.
func TestApplySortsRewritesAnOutOfStepReadFlag(t *testing.T) {
	s, _ := sortStore(t, 1)
	spain := addCat(t, s, TopLevel, "spain")
	tv := treeVersion(t, s)
	applySorts(t, s, tv, SortVerdict{ID: 0, Categories: []int64{spain}})
	mustWrite(t, s, func(tx *Tx) error {
		_, err := tx.tx.ExecContext(ctx, `UPDATE category_hits SET read = 1 WHERE article_id = 0`)
		return err
	})
	if n := catHitsMirrorBroken(t, s); n != 1 {
		t.Fatalf("%d hits out of step with their article, want the planted 1", n)
	}
	applySorts(t, s, tv, SortVerdict{ID: 0, Categories: []int64{spain}})
	if n := catHitsMirrorBroken(t, s); n != 0 {
		t.Errorf("%d hits still out of step after the same verdict, want it rewritten", n)
	}
	if got := catHits(t, s, 0); !reflect.DeepEqual(got, map[int64]bool{spain: false}) {
		t.Errorf("hits = %v, want spain unread, as the article is", got)
	}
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
		mustWrite(t, s, func(tx *Tx) (err error) {
			un, _, stale, err = tx.RecordMisses(ctx, tv, []int64{0, 1}, nil, nil)
			return err
		})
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
		if _, _, _, err := tx.RecordMisses(ctx, tv, []int64{0}, nil, nil); !errors.Is(err, errReadOnly) {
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
	var placed []int64
	misses := func(tv int64, fb map[int64]int64, ids ...int64) (un []int64, stale bool) {
		mustWrite(t, s, func(tx *Tx) (err error) { un, placed, stale, err = tx.RecordMisses(ctx, tv, ids, nil, fb); return err })
		return un, stale
	}
	fb := map[int64]int64{a: sub}
	for i := range 2 {
		if un, _ := misses(tv, fb, a, b); len(un) != 0 || len(placed) != 0 {
			t.Fatalf("miss %d: unsortable %v, placed %v", i+1, un, placed)
		}
	}
	gen0, cgen0 := settingsOf(t, s).Gen, cgenOf(t, s)
	un, stale := misses(tv, fb, a, b)
	if stale || !reflect.DeepEqual(un, []int64{b}) {
		t.Fatalf("third miss: unsortable %v stale %v, want only %d", un, stale, b)
	}
	if !reflect.DeepEqual(placed, []int64{a}) {
		t.Fatalf("third miss: placed %v, want only %d", placed, a)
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
	if un, stale := misses(tv, map[int64]int64{2: sub}, 2); !stale || len(un) != 0 || len(placed) != 0 {
		t.Errorf("stale tv: %v %v %v, want none and stale", un, placed, stale)
	}
	if after := sortSnapshot(t, s); !slices.Equal(before, after) {
		t.Errorf("a stale RecordMisses wrote:\nbefore %q\nafter  %q", before, after)
	}
}

// D137: an again run's misses (RecordMisses' first) fall back the same
// way.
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
		mustWrite(t, s, func(tx *Tx) error { _, _, _, err := tx.RecordMisses(ctx, tv, []int64{0}, first, fb); return err })
	}
	var un, placed []int64
	mustWrite(t, s, func(tx *Tx) (err error) {
		un, placed, _, err = tx.RecordMisses(ctx, tv, []int64{0}, nil, fb)
		return err
	})
	if len(un) != 0 || sortRowOf(t, s, 0).State != 1 || len(catHits(t, s, 0)) != 1 || !slices.Equal(placed, []int64{0}) {
		t.Errorf("again fallback: unsortable %v, placed %v, row %+v, hits %v", un, placed, sortRowOf(t, s, 0), catHits(t, s, 0))
	}
}

// D137: an id listed past the miss limit in one call reaches it, and
// its fallback, more than once; it is placed, and listed in placed, once,
// with exact counters.
func TestRecordMissesPlacesOnce(t *testing.T) {
	s, _ := sortStore(t, 1)
	sub := addCat(t, s, TopLevel, "sub")
	tv := treeVersion(t, s)
	var un, placed []int64
	mustWrite(t, s, func(tx *Tx) (err error) {
		un, placed, _, err = tx.RecordMisses(ctx, tv, slices.Repeat([]int64{0}, SortMissLimit+1), nil, map[int64]int64{0: sub})
		return err
	})
	if len(un) != 0 || !slices.Equal(placed, []int64{0}) || sortRowOf(t, s, 0).State != 1 {
		t.Errorf("unsortable %v, placed %v, row %+v; want placed [0], sorted", un, placed, sortRowOf(t, s, 0))
	}
	if got := catCount(t, s, sub); got != [2]int64{1, 1} {
		t.Errorf("sub counters = %v, want [1 1]", got)
	}
	requireRecount(t, s, "after a repeated placement")
}

// Opt-in categorizing (D138): only claimed feeds' articles are
// candidates, and a claim removal releases the articles claimed nowhere.

// claimedFeeds runs ClaimedFeeds in a read.
func claimedFeeds(t *testing.T, s *Store) []int64 {
	t.Helper()
	var out []int64
	mustRead(t, s, func(tx *Tx) (err error) { out, err = tx.ClaimedFeeds(ctx); return err })
	return out
}

// D138: the claimed feeds are those an f: row names and those whose
// tag a t: row names, under the tree or a live branch, ascending. A row of a
// gone branch claims nothing, nor does a t: row with no tag, as the sorter's
// scope index reads them (D137).
func TestClaimedFeeds(t *testing.T) {
	s := openT(t, Options{})
	addFeed(t, s, "https://claim.example/0") // untagged, claimed nowhere
	addFeed(t, s, "https://claim.example/1", func(f *NewFeed) { f.Tag = "english" })
	addFeed(t, s, "https://claim.example/2", func(f *NewFeed) { f.Tag = "english" })
	addFeed(t, s, "https://claim.example/3", func(f *NewFeed) { f.Tag = "ofertas" })
	addFeed(t, s, "https://claim.example/4")
	if got := claimedFeeds(t, s); got == nil || len(got) != 0 {
		t.Errorf("nothing claimed: ClaimedFeeds = %#v, want an empty non-nil slice", got)
	}
	setRoot(t, s, &[]string{"english"}, nil)
	srcCat(t, s, TopLevel, "picked", nil, []int64{4})
	if got, want := claimedFeeds(t, s), []int64{1, 2, 4}; !slices.Equal(got, want) {
		t.Errorf("ClaimedFeeds = %v, want %v", got, want)
	}
	exec(t, s, `INSERT INTO categories(id, parent, name, gone) VALUES (50, -1, 'dead', 1)`)
	exec(t, s, `INSERT INTO category_sources(src, category) VALUES ('t:ofertas', 50), ('f:0', 99), ('t:', -1)`)
	if got, want := claimedFeeds(t, s), []int64{1, 2, 4}; !slices.Equal(got, want) {
		t.Errorf("with a gone holder's, an absent holder's and an empty tag's rows: ClaimedFeeds = %v, want %v", got, want)
	}
}

// D138: candidates come only from the claimed feeds, newest first,
// however many unclaimed articles are newer; an empty or nil claimed set has
// none: no source claims anything then.
func TestSortCandidatesOnlyClaimedFeeds(t *testing.T) {
	s := openT(t, Options{})
	claimed := addFeed(t, s, "https://cand.example/claimed") // feed 0
	other := addFeed(t, s, "https://cand.example/other")
	titles := func(n int) []string {
		out := make([]string, n)
		for i := range out {
			out[i] = fmt.Sprintf("t%d", i)
		}
		return out
	}
	old := phase(t, s, 1000, claimed, titles(5)...).IDs
	newer := phase(t, s, 1001, other, titles(300)...).IDs
	tv := treeVersion(t, s)
	candidates := func(from, upto int64, limit int, feeds []int64) []int64 {
		t.Helper()
		var out []int64
		mustRead(t, s, func(tx *Tx) (err error) { out, err = tx.SortCandidates(ctx, from, upto, tv, limit, feeds); return err })
		return out
	}
	newestFirst := slices.Clone(old)
	slices.Reverse(newestFirst)
	if got := candidates(0, math.MaxInt64, 5, []int64{int64(claimed)}); !slices.Equal(got, newestFirst) {
		t.Errorf("claimed feed 0: %v, want %v", got, newestFirst)
	}
	if got := candidates(0, math.MaxInt64, 5, []int64{}); len(got) != 0 {
		t.Errorf("an empty claimed set: %v, want none", got)
	}
	if got := candidates(0, math.MaxInt64, 5, nil); len(got) != 0 {
		t.Errorf("a nil claimed set: %v, want none", got)
	}
	if got, want := candidates(old[1], old[3], 10, []int64{int64(claimed), int64(claimed)}), []int64{old[3], old[2], old[1]}; !slices.Equal(got, want) {
		t.Errorf("a range, the feed listed twice: %v, want %v", got, want)
	}
	applySorts(t, s, tv, SortVerdict{ID: old[4]})
	if got, want := candidates(0, math.MaxInt64, 3, []int64{int64(claimed), int64(other)}), []int64{newer[299], newer[298], newer[297]}; !slices.Equal(got, want) {
		t.Errorf("both feeds claimed: %v, want %v", got, want)
	}
	if got, want := candidates(0, old[4], 10, []int64{int64(claimed)}), []int64{old[3], old[2], old[1], old[0]}; !slices.Equal(got, want) {
		t.Errorf("after sorting the newest: %v, want %v", got, want)
	}
}

// D138: a sorting write reads its articles' claims again, in its
// own transaction. A round plans articles of feeds f and g, both claimed
// through the tree's tag source deals; while the model runs the operator
// retags f so that nothing claims it, which marks a release and moves no ctv,
// and another process's release, finding no hit to take, clears it. The
// round's writes, under the unchanged tree version, then skip f's articles:
// no hit, no sorts row, no miss and no placement by the miss limit's
// fallback, so f's articles hold nothing a release would have to take, and
// none is pending. g's articles, still claimed, are written as before.
func TestSortWritesSkipFeedsUnclaimedSince(t *testing.T) {
	s := openT(t, Options{})
	f := addFeed(t, s, "https://retag.example/f", func(nf *NewFeed) { nf.Tag = "deals" })
	g := addFeed(t, s, "https://retag.example/g", func(nf *NewFeed) { nf.Tag = "deals" })
	setRoot(t, s, &[]string{"deals"}, nil)
	offers := addCat(t, s, TopLevel, "offers")
	fa := phase(t, s, 1000, f, "f sorted", "f missed").IDs
	ga := phase(t, s, 1000, g, "g sorted", "g missed").IDs
	tv := treeVersion(t, s)

	mustWrite(t, s, func(tx *Tx) error { return tx.UpdateFeed(ctx, f, FeedPatch{Tag: new("news")}) })
	if crelOf(t, s) != 1 || treeVersion(t, s) != tv {
		t.Fatalf("premise: the retag left crel %d and ctv %d (was %d); want 1 and no move", crelOf(t, s), treeVersion(t, s), tv)
	}
	if _, done := releaseBatch(t, s, ExpireBudget); !done || crelOf(t, s) != 0 {
		t.Fatalf("premise: the other process's release left crel %d", crelOf(t, s))
	}

	applied, stale := applySorts(t, s, tv,
		SortVerdict{ID: fa[0], Categories: []int64{offers}}, SortVerdict{ID: ga[0], Categories: []int64{offers}})
	if applied != 1 || stale {
		t.Fatalf("ApplySorts = %d, stale %v; want 1 (g's), not stale", applied, stale)
	}
	if hits, row := catHits(t, s, fa[0]), sortRowOf(t, s, fa[0]); len(hits) != 0 || row.ok {
		t.Errorf("f's sorted article: hits %v, sorts row %+v; want none", hits, row)
	}
	if hits := catHits(t, s, ga[0]); len(hits) != 1 || !sortRowOf(t, s, ga[0]).ok {
		t.Errorf("g's sorted article: hits %v; want offers and a sorts row", hits)
	}

	fallback := map[int64]int64{fa[1]: offers, ga[1]: offers}
	var placed []int64
	for range SortMissLimit {
		mustWrite(t, s, func(tx *Tx) (err error) {
			_, placed, stale, err = tx.RecordMisses(ctx, tv, []int64{fa[1], ga[1]}, nil, fallback)
			return err
		})
		if stale {
			t.Fatal("RecordMisses: stale")
		}
	}
	if !slices.Equal(placed, []int64{ga[1]}) {
		t.Errorf("placed %v at the miss limit, want g's alone", placed)
	}
	if hits, row := catHits(t, s, fa[1]), sortRowOf(t, s, fa[1]); len(hits) != 0 || row.ok {
		t.Errorf("f's missed article: hits %v, sorts row %+v; want none", hits, row)
	}
	if feedSorts(t, s, int64(f)) != 0 || len(feedHits(t, s, int64(f))) != 0 || crelOf(t, s) != 0 {
		t.Errorf("f holds %d sorts rows and hits %v, crel %d; want none and 0", feedSorts(t, s, int64(f)), feedHits(t, s, int64(f)), crelOf(t, s))
	}
	requireRecount(t, s, "after the writes")
	requireSortedHaveHits(t, s, "after the writes")
	requireClean(t, s)
}

// releaseFixture is a store for the release (D138): feeds 0 (claimed
// nowhere, its articles never sorted), 1 and 3 (claimed by the tree, feed
// id), 2 (tag english, claimed by the branch spain); the branches offers >
// clothes and spain. Feeds 1, 2 and 3 publish interleaved, and every article
// is sorted into clothes (so offers), spain, both, or none (No category),
// every third read; feed 3 also holds an unsortable and a pending article,
// neither with a hit.
type releaseFixture struct {
	s                   *Store
	f1, f2, f3          int64
	unsortable, pending int64
}

func releaseStore(t *testing.T, rounds int) releaseFixture {
	t.Helper()
	s := openT(t, Options{})
	f0 := addFeed(t, s, "https://rel.example/0")
	r := releaseFixture{s: s}
	r.f1 = int64(addFeed(t, s, "https://rel.example/1"))
	r.f2 = int64(addFeed(t, s, "https://rel.example/2", func(f *NewFeed) { f.Tag = "english" }))
	r.f3 = int64(addFeed(t, s, "https://rel.example/3"))
	offers := addCat(t, s, TopLevel, "offers")
	clothes := addCat(t, s, offers, "clothes")
	spain := srcCat(t, s, TopLevel, "spain", []string{"english"}, nil)
	setRoot(t, s, nil, &[]int64{r.f1, r.f3})
	var ids []int64
	for i := range rounds {
		for _, f := range []int64{r.f1, r.f3, r.f2} {
			ids = append(ids, phase(t, s, int64(1000+i), int(f), "a", "b").IDs...)
		}
		phase(t, s, int64(1000+i), f0, "unclaimed")
	}
	verdicts := [][]int64{{clothes}, {spain}, nil, {clothes, spain}}
	vs := make([]SortVerdict, len(ids))
	var read []int64
	for i, id := range ids {
		vs[i] = SortVerdict{ID: id, Categories: verdicts[i%len(verdicts)]}
		if i%3 == 0 {
			read = append(read, id)
		}
	}
	tv := treeVersion(t, s)
	applySorts(t, s, tv, vs...)
	mustWrite(t, s, func(tx *Tx) error { _, err := tx.MarkRead(ctx, read, true); return err })
	extra := phase(t, s, int64(1000+rounds), int(r.f3), "unsortable", "pending").IDs
	r.unsortable, r.pending = extra[0], extra[1]
	for range SortMissLimit {
		recordMisses(t, s, tv, r.unsortable)
	}
	recordMisses(t, s, tv, r.pending)
	requireRecount(t, s, "the release fixture")
	return r
}

// feedHits is, per category, the hits and unread hits of feed f's articles.
func feedHits(t *testing.T, s *Store, f int64) map[int64][2]int64 {
	t.Helper()
	out := map[int64][2]int64{}
	for _, row := range queryStrings(t, s, `SELECT h.category || ' ' || count(*) || ' ' || sum(h.read = 0)
FROM category_hits h JOIN articles a ON a.id = h.article_id WHERE a.feed_id = ? GROUP BY h.category`, f) {
		var c, n, u int64
		if _, err := fmt.Sscan(row, &c, &n, &u); err != nil {
			t.Fatal(err)
		}
		out[c] = [2]int64{n, u}
	}
	return out
}

// feedSorts is the number of category_sorts rows of feed f's articles.
func feedSorts(t *testing.T, s *Store, f int64) int64 {
	t.Helper()
	return queryInt(t, s, `SELECT count(*) FROM category_sorts s JOIN articles a ON a.id = s.article_id WHERE a.feed_id = ?`, f)
}

// articleHits maps each of feed f's articles holding a hit to its
// categories, ascending.
func articleHits(t *testing.T, s *Store, f int64) map[int64][]int64 {
	t.Helper()
	out := map[int64][]int64{}
	for _, row := range queryStrings(t, s, `SELECT h.article_id || ' ' || h.category
FROM category_hits h JOIN articles a ON a.id = h.article_id WHERE a.feed_id = ? ORDER BY h.article_id, h.category`, f) {
		var id, c int64
		if _, err := fmt.Sscan(row, &id, &c); err != nil {
			t.Fatal(err)
		}
		out[id] = append(out[id], c)
	}
	return out
}

// releaseBatch runs one ReleaseUnclaimedBatch in its own write.
func releaseBatch(t *testing.T, s *Store, budget int) (released int, done bool) {
	t.Helper()
	mustWrite(t, s, func(tx *Tx) (err error) { released, done, err = tx.ReleaseUnclaimedBatch(ctx, budget); return err })
	return released, done
}

// catTotals is every categories row's counters, the sentinel included.
func catTotals(t *testing.T, s *Store) map[int64][2]int64 {
	t.Helper()
	out := map[int64][2]int64{}
	for _, row := range queryStrings(t, s, `SELECT id || ' ' || total || ' ' || unread FROM categories`) {
		var c, n, u int64
		if _, err := fmt.Sscan(row, &c, &n, &u); err != nil {
			t.Fatal(err)
		}
		out[c] = [2]int64{n, u}
	}
	return out
}

// D138: once feed 3's claim is removed, one batch deletes feed 3's
// hits and sorts rows, those of its hitless unsortable and pending articles
// included, and nothing of feeds 1 and 2; every holder's counters drop by the
// deleted hits, as a recount says; gen and cgen move once; the batch is done
// and clears crel. A budget of 1 takes a batch per article, each article's
// hits all at once, done only once none is left, the counters exact after
// each.
func TestReleaseUnclaimedBatch(t *testing.T) {
	r := releaseStore(t, 3)
	s := r.s
	keep1, keep2 := feedHits(t, s, r.f1), feedHits(t, s, r.f2)
	sorts1, sorts2 := feedSorts(t, s, r.f1), feedSorts(t, s, r.f2)
	gone := feedHits(t, s, r.f3)
	var want int
	before := catTotals(t, s)
	for c, n := range gone {
		want += int(n[0])
		b := before[c]
		before[c] = [2]int64{b[0] - n[0], b[1] - n[1]}
	}
	if want == 0 || feedSorts(t, s, r.f3) == 0 {
		t.Fatal("premise: feed 3 holds no hit or sorts row")
	}
	setRoot(t, s, nil, &[]int64{r.f1})
	if crelOf(t, s) != 1 {
		t.Fatal("premise: removing feed 3's claim left crel unset")
	}
	gen, cgen := settingsOf(t, s).Gen, cgenOf(t, s)
	released, done := releaseBatch(t, s, ExpireBudget)
	if released != want || !done {
		t.Errorf("one batch = %d, %v; want %d, true", released, done, want)
	}
	if got := feedHits(t, s, r.f3); len(got) != 0 {
		t.Errorf("feed 3's hits left: %v", got)
	}
	if n := feedSorts(t, s, r.f3); n != 0 {
		t.Errorf("feed 3's sorts rows left: %d", n)
	}
	for _, id := range []int64{r.unsortable, r.pending} {
		if row := sortRowOf(t, s, id); row.ok {
			t.Errorf("article %d's hitless sorts row survived: %+v", id, row)
		}
	}
	if got := feedHits(t, s, r.f1); !reflect.DeepEqual(got, keep1) || feedSorts(t, s, r.f1) != sorts1 {
		t.Errorf("feed 1 (claimed): hits %v, want %v", got, keep1)
	}
	if got := feedHits(t, s, r.f2); !reflect.DeepEqual(got, keep2) || feedSorts(t, s, r.f2) != sorts2 {
		t.Errorf("feed 2 (claimed by its tag): hits %v, want %v", got, keep2)
	}
	if got := catTotals(t, s); !reflect.DeepEqual(got, before) {
		t.Errorf("counters = %v, want %v", got, before)
	}
	requireRecount(t, s, "after the batch")
	requireSortedHaveHits(t, s, "after the batch")
	if g, c := settingsOf(t, s).Gen, cgenOf(t, s); g != gen+1 || c != cgen+1 {
		t.Errorf("gen %d -> %d, cgen %d -> %d; want one bump each", gen, g, cgen, c)
	}
	if crelOf(t, s) != 0 {
		t.Errorf("crel = %d after the last batch, want 0", crelOf(t, s))
	}
	gen, cgen = settingsOf(t, s).Gen, cgenOf(t, s)
	if released, done := releaseBatch(t, s, ExpireBudget); released != 0 || !done {
		t.Errorf("a batch with nothing left = %d, %v; want 0, true", released, done)
	}
	if g, c := settingsOf(t, s).Gen, cgenOf(t, s); g != gen || c != cgen {
		t.Errorf("a batch that released nothing moved gen %d -> %d, cgen %d -> %d", gen, g, cgen, c)
	}
	requireClean(t, s)

	// A budget of 1.
	r = releaseStore(t, 3)
	s = r.s
	want = 0
	for _, n := range feedHits(t, s, r.f3) {
		want += int(n[0])
	}
	held := articleHits(t, s, r.f3)
	setRoot(t, s, nil, &[]int64{r.f1})
	total, batches := 0, 0
	for {
		if batches > 10*want {
			t.Fatalf("no end after %d batches", batches)
		}
		gen, cgen := settingsOf(t, s).Gen, cgenOf(t, s)
		released, done := releaseBatch(t, s, 1)
		batches++
		total += released
		now := articleHits(t, s, r.f3)
		var took []int64
		for id, cats := range held {
			switch got := now[id]; {
			case len(got) == 0:
				took = append(took, id)
				if released != len(cats) {
					t.Errorf("batch %d released %d hits, taking article %d's %d", batches, released, id, len(cats))
				}
				delete(held, id)
			case !slices.Equal(got, cats):
				t.Fatalf("batch %d split article %d: hits %v of %v", batches, id, got, cats)
			}
		}
		if len(took) > 1 || (len(took) == 0) != (released == 0) {
			t.Fatalf("batch %d released %d hits of articles %v, want one whole article or none", batches, released, took)
		}
		requireRecount(t, s, fmt.Sprintf("after batch %d", batches))
		bumped := int64(0)
		if released > 0 {
			bumped = 1
		}
		if g, c := settingsOf(t, s).Gen, cgenOf(t, s); g != gen+bumped || c != cgen+bumped {
			t.Errorf("batch %d (%d hits): gen %d -> %d, cgen %d -> %d", batches, released, gen, g, cgen, c)
		}
		left := len(feedHits(t, s, r.f3))
		if done {
			if left != 0 {
				t.Errorf("batch %d is done with feed 3's hits left: %v", batches, feedHits(t, s, r.f3))
			}
			break
		}
		if crelOf(t, s) != 1 {
			t.Errorf("batch %d is not done and crel = %d", batches, crelOf(t, s))
		}
	}
	if total != want || len(held) != 0 {
		t.Errorf("%d hits in %d batches, want %d; articles left %v", total, batches, want, held)
	}
	if feedSorts(t, s, r.f3) != 0 || crelOf(t, s) != 0 {
		t.Errorf("after the last batch: %d sorts rows of feed 3, crel %d", feedSorts(t, s, r.f3), crelOf(t, s))
	}
	if got := feedHits(t, s, r.f1); !reflect.DeepEqual(got, keep1) {
		t.Errorf("feed 1 (claimed): hits %v, want %v", got, keep1)
	}
	requireClean(t, s)
}

// D138: a batch walks a window of 4 budgets of articles, newest first,
// so a window of claimed articles costs a batch that releases nothing and is
// not done, and the next one walks on below it; the batches end once the
// walk passes the lowest sorted article.
func TestReleaseWalksPastClaimedArticles(t *testing.T) {
	s := openT(t, Options{})
	gone := addFeed(t, s, "https://walk.example/gone")
	kept := addFeed(t, s, "https://walk.example/kept")
	old := phase(t, s, 1000, gone, "a", "b").IDs
	newer := phase(t, s, 1001, kept, "c", "d", "e", "f", "g", "h", "i", "j", "k").IDs
	setRoot(t, s, nil, &[]int64{int64(gone), int64(kept)})
	var vs []SortVerdict
	for _, id := range slices.Concat(old, newer) {
		vs = append(vs, SortVerdict{ID: id})
	}
	applySorts(t, s, treeVersion(t, s), vs...)
	setRoot(t, s, nil, &[]int64{int64(kept)})
	var got []string
	for range 20 {
		released, done := releaseBatch(t, s, 1)
		got = append(got, fmt.Sprintf("%d/%v", released, done))
		requireRecount(t, s, "between batches")
		if done {
			break
		}
	}
	// Windows of 4: c..k is 9 claimed articles, 3 windows, the third reaching
	// b and releasing its hit, a's not fitting the budget; then a's, with the
	// walk past the bottom.
	if want := []string{"0/false", "0/false", "1/false", "1/true"}; !slices.Equal(got, want) {
		t.Errorf("batches = %v, want %v", got, want)
	}
	for _, id := range old {
		if h := catHits(t, s, id); len(h) != 0 || sortRowOf(t, s, id).ok {
			t.Errorf("released article %d: hits %v, sorts row %v", id, h, sortRowOf(t, s, id).ok)
		}
	}
	for _, id := range newer {
		if h := catHits(t, s, id); len(h) != 1 {
			t.Errorf("claimed article %d: hits %v, want its No category hit", id, h)
		}
	}
}

// D138: a claim removal while a release walks restarts the walk from
// the top: the newly unclaimed articles above the walk are released too.
func TestReleaseRestartsOnARemoval(t *testing.T) {
	s := openT(t, Options{})
	a := addFeed(t, s, "https://restart.example/a")
	b := addFeed(t, s, "https://restart.example/b")
	old := phase(t, s, 1000, a, "1", "2", "3").IDs
	newer := phase(t, s, 1001, b, "4", "5", "6", "7", "8", "9").IDs
	setRoot(t, s, nil, &[]int64{int64(a), int64(b)})
	var vs []SortVerdict
	for _, id := range slices.Concat(old, newer) {
		vs = append(vs, SortVerdict{ID: id})
	}
	applySorts(t, s, treeVersion(t, s), vs...)
	setRoot(t, s, nil, &[]int64{int64(b)})
	if released, done := releaseBatch(t, s, 1); released != 0 || done {
		t.Fatalf("the first batch, a window of b's = %d, %v; want 0, false", released, done)
	}
	setRoot(t, s, nil, &[]int64{})
	for i := 0; ; i++ {
		if i > 50 {
			t.Fatal("no end")
		}
		if _, done := releaseBatch(t, s, 1); done {
			break
		}
	}
	if n := queryInt(t, s, `SELECT count(*) FROM category_hits`); n != 0 {
		t.Errorf("%d hits left once nothing is claimed", n)
	}
	if n := queryInt(t, s, `SELECT count(*) FROM category_sorts`); n != 0 {
		t.Errorf("%d sorts rows left once nothing is claimed", n)
	}
	requireClean(t, s)
}

// D138: the batch is a write with a budget of at least 1.
func TestReleaseUnclaimedBatchRefuses(t *testing.T) {
	s := openT(t, Options{})
	if err := writeErr(s, func(tx *Tx) error { _, _, err := tx.ReleaseUnclaimedBatch(ctx, 0); return err }); err == nil {
		t.Error("a budget of 0: no error")
	}
	if err := s.Read(ctx, func(tx *Tx) error { _, _, err := tx.ReleaseUnclaimedBatch(ctx, 1); return err }); !errors.Is(err, errReadOnly) {
		t.Errorf("on a read: %v, want errReadOnly", err)
	}
}

// D138: a store sorted before opt-in, with D136 hits on its recent
// articles and no crel row (production's shape once deployed), reads as
// pending though the operator's first tree sources only add: one release run
// takes away the hits and sorts rows of every article no source claims,
// keeps the claimed feed's, and leaves crel = 0.
func TestReleaseOfAStoreFromBeforeTheMarker(t *testing.T) {
	s := openT(t, Options{})
	kept := addFeed(t, s, "https://before.example/kept")
	gone := addFeed(t, s, "https://before.example/gone")
	spain := addCat(t, s, TopLevel, "spain")
	var vs []SortVerdict
	for i := range 3 {
		for j, f := range []int{kept, gone} {
			for _, id := range phase(t, s, int64(1000+i), f, "a", "b").IDs {
				v := SortVerdict{ID: id}
				if j == 0 {
					v.Categories = []int64{spain}
				}
				vs = append(vs, v)
			}
		}
	}
	applySorts(t, s, treeVersion(t, s), vs...) // D136: everything sorted
	exec(t, s, `DELETE FROM settings WHERE key = 'crel'`)
	keptHits := articleHits(t, s, int64(kept))
	if len(keptHits) != 6 || len(articleHits(t, s, int64(gone))) != 6 {
		t.Fatalf("premise: hits %v and %v", keptHits, articleHits(t, s, int64(gone)))
	}
	setRoot(t, s, nil, &[]int64{int64(kept)})
	if !releasePending(t, s) || crelOf(t, s) != -1 {
		t.Fatalf("no crel row after an add-only tree edit: pending %v, crel %d; want true, absent", releasePending(t, s), crelOf(t, s))
	}
	for i := 0; ; i++ {
		if i > 20 {
			t.Fatal("no end")
		}
		if _, done := releaseBatch(t, s, ExpireBudget); done {
			break
		}
	}
	if got := articleHits(t, s, int64(gone)); len(got) != 0 || feedSorts(t, s, int64(gone)) != 0 {
		t.Errorf("the unclaimed feed: hits %v, %d sorts rows; want none", got, feedSorts(t, s, int64(gone)))
	}
	if got := articleHits(t, s, int64(kept)); !reflect.DeepEqual(got, keptHits) || feedSorts(t, s, int64(kept)) != 6 {
		t.Errorf("the claimed feed: hits %v, want %v", got, keptHits)
	}
	if releasePending(t, s) || crelOf(t, s) != 0 {
		t.Errorf("after the release: pending %v, crel %d; want false, 0", releasePending(t, s), crelOf(t, s))
	}
	requireClean(t, s)
}

// D138: a batch releases whole articles, the newest unclaimed ones
// whose hits fit its budget, never part of one, so a feed re-claimed between
// two batches keeps every article's whole roll-up; an article holding more
// hits than the budget is released alone.
func TestReleaseTakesWholeArticles(t *testing.T) {
	s := openT(t, Options{})
	f := addFeed(t, s, "https://whole.example/f")
	offers := addCat(t, s, TopLevel, "offers")
	clothes := addCat(t, s, offers, "clothes")
	spain := addCat(t, s, TopLevel, "spain")
	ids := phase(t, s, 1000, f, "x", "y").IDs
	x, y := ids[0], ids[1]
	setRoot(t, s, nil, &[]int64{int64(f)})
	applySorts(t, s, treeVersion(t, s), SortVerdict{ID: x, Categories: []int64{clothes, spain}}, SortVerdict{ID: y})
	xHits := catHits(t, s, x)
	if len(xHits) != 3 {
		t.Fatalf("premise: x's hits %v, want clothes, offers and spain", xHits)
	}
	setRoot(t, s, nil, &[]int64{})
	if released, done := releaseBatch(t, s, 2); released != 1 || done {
		t.Errorf("a budget of 2 = %d, %v; want y's one hit, not done: x's three do not fit", released, done)
	}
	if got := catHits(t, s, x); !maps.Equal(got, xHits) {
		t.Errorf("x after the first batch: %v, want all of %v", got, xHits)
	}
	setRoot(t, s, nil, &[]int64{int64(f)}) // re-claimed by an add-only edit
	for i := 0; ; i++ {
		if i > 10 {
			t.Fatal("no end")
		}
		if _, done := releaseBatch(t, s, 2); done {
			break
		}
	}
	if got := catHits(t, s, x); !maps.Equal(got, xHits) {
		t.Errorf("x, re-claimed, after the release: %v, want all of %v", got, xHits)
	}
	requireRecount(t, s, "after the re-claim")
	requireSortedHaveHits(t, s, "after the re-claim")
	setRoot(t, s, nil, &[]int64{})
	if released, done := releaseBatch(t, s, 1); released != 3 || !done {
		t.Errorf("a budget of 1 over x's three hits = %d, %v; want x alone, 3, true", released, done)
	}
	if got := catHits(t, s, x); len(got) != 0 || sortRowOf(t, s, x).ok {
		t.Errorf("x after its release: hits %v, sorts row %v", got, sortRowOf(t, s, x).ok)
	}
	requireClean(t, s)
}

func retagFeed(t *testing.T, s *Store, f int64, tag string) {
	t.Helper()
	mustWrite(t, s, func(tx *Tx) error { return tx.UpdateFeed(ctx, int(f), FeedPatch{Tag: &tag}) })
}

// D138: a tag change marks a release (crel) and moves no
// ctv. Feed 2 (tag english, claimed by the branch spain) retagged spanish is
// claimed nowhere, so one batch deletes its hits and sorts rows, the
// counters exact; feed 1's stay.
func TestRetagReleasesUnclaimedFeed(t *testing.T) {
	r := releaseStore(t, 3)
	s := r.s
	releaseBatch(t, s, ExpireBudget) // the fixture's own claim removal left a release owed
	if crelOf(t, s) != 0 {
		t.Fatal("premise: crel set before the retag")
	}
	keep1 := feedHits(t, s, r.f1)
	gone := feedHits(t, s, r.f2)
	var want int
	before := catTotals(t, s)
	for c, n := range gone {
		want += int(n[0])
		b := before[c]
		before[c] = [2]int64{b[0] - n[0], b[1] - n[1]}
	}
	if want == 0 || feedSorts(t, s, r.f2) == 0 {
		t.Fatal("premise: feed 2 holds no hit or sorts row")
	}
	tv := treeVersion(t, s)
	retagFeed(t, s, r.f2, "spanish")
	if crelOf(t, s) != 1 {
		t.Fatal("a tag change did not mark a release")
	}
	if treeVersion(t, s) != tv {
		t.Error("a tag change moved ctv")
	}
	if released, done := releaseBatch(t, s, ExpireBudget); released != want || !done {
		t.Errorf("one batch = %d, %v; want %d, true", released, done, want)
	}
	if got := feedHits(t, s, r.f2); len(got) != 0 {
		t.Errorf("feed 2's hits left: %v", got)
	}
	if n := feedSorts(t, s, r.f2); n != 0 {
		t.Errorf("feed 2's sorts rows left: %d", n)
	}
	if got := feedHits(t, s, r.f1); !reflect.DeepEqual(got, keep1) {
		t.Errorf("feed 1 (claimed): hits %v, want %v", got, keep1)
	}
	if got := catTotals(t, s); !reflect.DeepEqual(got, before) {
		t.Errorf("counters = %v, want %v", got, before)
	}
	requireRecount(t, s, "after the retag release")
	requireClean(t, s)
}

// D138: a retag that keeps the feed claimed (another
// holder claims it by id) releases nothing.
func TestRetagKeepsClaimedFeed(t *testing.T) {
	r := releaseStore(t, 3)
	s := r.s
	srcCat(t, s, TopLevel, "by id", nil, []int64{r.f2})
	releaseBatch(t, s, ExpireBudget)
	keep := feedHits(t, s, r.f2)
	sorts := feedSorts(t, s, r.f2)
	before := catTotals(t, s)
	retagFeed(t, s, r.f2, "spanish")
	if released, done := releaseBatch(t, s, ExpireBudget); released != 0 || !done {
		t.Errorf("one batch = %d, %v; want 0, true", released, done)
	}
	if got := feedHits(t, s, r.f2); !reflect.DeepEqual(got, keep) || feedSorts(t, s, r.f2) != sorts {
		t.Errorf("feed 2's hits %v, want %v", got, keep)
	}
	if got := catTotals(t, s); !reflect.DeepEqual(got, before) {
		t.Errorf("counters = %v, want %v", got, before)
	}
	requireRecount(t, s, "after the retag")
}

// articleTier reads article id's tier (D189): nil is unscored.
func articleTier(t *testing.T, s *Store, id int64) *int {
	t.Helper()
	var tier *int
	mustRead(t, s, func(tx *Tx) error {
		return tx.tx.QueryRowContext(ctx, `SELECT tier FROM articles WHERE id = ?`, id).Scan(&tier)
	})
	return tier
}

// wantTier fails unless article id's tier is want (nil: unscored).
func wantTier(t *testing.T, s *Store, id int64, want *int, when string) {
	t.Helper()
	got := articleTier(t, s, id)
	if (got == nil) != (want == nil) || (got != nil && *got != *want) {
		g, w := "nil", "nil"
		if got != nil {
			g = fmt.Sprint(*got)
		}
		if want != nil {
			w = fmt.Sprint(*want)
		}
		t.Fatalf("%s: article %d tier %s, want %s", when, id, g, w)
	}
}

// addTieredCat adds a branch with a fixed tier (nil: none).
func addTieredCat(t *testing.T, s *Store, parent int64, name string, tier *int) int64 {
	t.Helper()
	var id int64
	mustWrite(t, s, func(tx *Tx) (err error) {
		id, err = tx.AddCategory(ctx, NewCategory{Parent: parent, Name: name, Tier: tier})
		return err
	})
	return id
}

// D189: a verdict's tier is written with its hits, a "No
// category" verdict's included, and tier 0 (skip) is a value; a verdict
// with no tier (no profile) leaves the stored tier as it is.
func TestApplySortsWritesTier(t *testing.T) {
	s, _ := sortStore(t, 2)
	news := addCat(t, s, TopLevel, "news")
	tv := treeVersion(t, s)
	applySorts(t, s, tv, SortVerdict{ID: 0, Categories: []int64{news}, Tier: tierOf(TierRead)},
		SortVerdict{ID: 1, Tier: tierOf(TierSkip)})
	wantTier(t, s, 0, tierOf(TierRead), "tier 2")
	wantTier(t, s, 1, tierOf(TierSkip), "No category with tier 0")
	applySorts(t, s, tv, SortVerdict{ID: 0, Categories: []int64{news}}, SortVerdict{ID: 1})
	wantTier(t, s, 0, tierOf(TierRead), "no tier keeps 2")
	wantTier(t, s, 1, tierOf(TierSkip), "no tier keeps 0")
	if got := catHits(t, s, 1); len(got) != 1 {
		t.Fatalf("article 1 hits %v, want No category alone", got)
	}
	requireRecount(t, s, "end")
}

// D189: a fixed branch tier wins over the model's: the highest
// effective fixed tier among the verdict's branches (a branch with none of
// its own inherits its nearest ancestor's); only when none has one is the
// model's tier written. A tier outside 0..3 is refused.
func TestApplySortsFixedTierWins(t *testing.T) {
	s, _ := sortStore(t, 4)
	a := addTieredCat(t, s, TopLevel, "a", tierOf(TierMaybe))
	b := addTieredCat(t, s, a, "b", nil)
	c := addTieredCat(t, s, TopLevel, "c", tierOf(TierMust))
	plain := addTieredCat(t, s, TopLevel, "plain", nil)
	tv := treeVersion(t, s)
	applySorts(t, s, tv,
		SortVerdict{ID: 0, Categories: []int64{b, c}, Tier: tierOf(TierSkip)},
		SortVerdict{ID: 1, Categories: []int64{b}, Tier: tierOf(TierSkip)},
		SortVerdict{ID: 2, Categories: []int64{plain}, Tier: tierOf(TierRead)},
		SortVerdict{ID: 3, Categories: []int64{b}})
	wantTier(t, s, 0, tierOf(TierMust), "b and c: the highest fixed")
	wantTier(t, s, 1, tierOf(TierMaybe), "b alone: inherited from a")
	wantTier(t, s, 2, tierOf(TierRead), "a tierless branch: the model's")
	wantTier(t, s, 3, tierOf(TierMaybe), "b with no model tier: the fixed one")
	requireRecount(t, s, "fixed")

	for _, bad := range []int{-1, 4} {
		err := s.Write(ctx, func(tx *Tx) error {
			_, _, err := tx.ApplySorts(ctx, tv, []SortVerdict{{ID: 2, Categories: []int64{plain}, Tier: tierOf(bad)}})
			return err
		})
		if err == nil {
			t.Fatalf("tier %d was written", bad)
		}
	}
	wantTier(t, s, 2, tierOf(TierRead), "after the refused writes")
}

// D189: an unread article whose tier changes
// moves its old bucket down and its new one up on its feed, on every rule it
// hits and on every branch of its new hit set, unread untouched, whether its
// hits stay or change; a read article's change moves no counter. gen moves
// with the change; cgen does not, the hits being the same.
func TestApplySortsTierMovesBuckets(t *testing.T) {
	s := openT(t, Options{})
	feed := addFeed(t, s, "https://a.example/f")
	setRule(t, s, "x", "title=/x/", 1)
	ids := appendTiered(t, s, 1000, feed, tiered{"x one", nil}, tiered{"x two", nil})
	news := addCat(t, s, TopLevel, "news")
	sport := addCat(t, s, TopLevel, "sport")
	tv := treeVersion(t, s)
	applySorts(t, s, tv, SortVerdict{ID: ids[0], Categories: []int64{news}}, SortVerdict{ID: ids[1], Categories: []int64{news}})
	mark(t, s, true, ids[1])
	type row struct {
		table string
		key   any
	}
	feedRow, ruleRow, newsRow, sportRow := row{"feeds", feed}, row{"watch_rules", "x"}, row{"categories", news}, row{"categories", sport}
	want := func(when string, rows map[row]Buckets) {
		t.Helper()
		for r, b := range rows {
			if ut, n := utOf(t, s, r.table, r.key); ut != b || n != b.sum() {
				t.Errorf("%s: %s %v ut = %v, unread %d; want %v, %d", when, r.table, r.key, ut, n, b, b.sum())
			}
		}
		requireRecount(t, s, when)
	}
	unscored := Buckets{1, 0, 0, 0, 0}
	want("before", map[row]Buckets{feedRow: unscored, ruleRow: unscored, newsRow: unscored, sportRow: {}})

	cgen := cgenOf(t, s)
	gen, _ := catCounters(t, s)
	applySorts(t, s, tv, SortVerdict{ID: ids[0], Categories: []int64{news}, Tier: tierOf(TierRead)})
	read := Buckets{0, 0, 0, 1, 0}
	want("same hits, unscored to read", map[row]Buckets{feedRow: read, ruleRow: read, newsRow: read, sportRow: {}})
	if g, _ := catCounters(t, s); g == gen {
		t.Error("a tier change did not move gen")
	}
	if c := cgenOf(t, s); c != cgen {
		t.Errorf("a tier change with the same hits moved cgen %d -> %d", cgen, c)
	}

	applySorts(t, s, tv, SortVerdict{ID: ids[0], Categories: []int64{sport}, Tier: tierOf(TierMust)})
	must := Buckets{0, 0, 0, 0, 1}
	want("new hits, read to must", map[row]Buckets{feedRow: must, ruleRow: must, newsRow: {}, sportRow: must})

	gen, _ = catCounters(t, s)
	applySorts(t, s, tv, SortVerdict{ID: ids[1], Categories: []int64{news}, Tier: tierOf(TierMaybe)})
	wantTier(t, s, ids[1], tierOf(TierMaybe), "the read article")
	want("a read article's change", map[row]Buckets{feedRow: must, ruleRow: must, newsRow: {}, sportRow: must})
	if g, _ := catCounters(t, s); g != gen+1 {
		t.Errorf("a read article's tier change moved gen %d -> %d, want one bump: its card's tier changed", gen, g)
	}

	applySorts(t, s, tv, SortVerdict{ID: ids[0], Categories: []int64{sport}, Tier: tierOf(TierMust)})
	if g, _ := catCounters(t, s); g != gen+1 {
		t.Errorf("an unchanged verdict and tier moved gen to %d", g)
	}
	want("unchanged", map[row]Buckets{feedRow: must, ruleRow: must, newsRow: {}, sportRow: must})
}

// D189: tgen, the tier generation, moves once per write that
// changes any article's tier (unscored to a tier, or one tier to another),
// whatever the article's id: above category_hits' top as well as below it,
// since a thresholded lane's top need not hold a hit. A verdict batch that
// changes no tier leaves it, and so does a hit-only change; gen moves as
// ever. A store with no tgen row reads 0, and the first change writes it.
func TestTgenMovesOnEveryTierChange(t *testing.T) {
	s, feed := sortStore(t, 6)
	news := addCat(t, s, TopLevel, "news")
	sport := addCat(t, s, TopLevel, "sport")
	fixed := addTieredCat(t, s, TopLevel, "fixed", tierOf(TierMust))
	tv := treeVersion(t, s)
	if g := settingsOf(t, s).TGen; g != 0 {
		t.Fatalf("a fresh store's tgen = %d, want 0", g)
	}
	step := func(name string, want int64, write func()) {
		t.Helper()
		write()
		if got := settingsOf(t, s).TGen; got != want {
			t.Fatalf("%s: tgen = %d, want %d", name, got, want)
		}
	}
	step("hits alone, no tier", 0, func() {
		applySorts(t, s, tv, SortVerdict{ID: 4, Categories: []int64{news}}, SortVerdict{ID: 5, Categories: []int64{news}})
	})
	step("5 unscored to read, above every hit but its own", 1, func() {
		applySorts(t, s, tv, SortVerdict{ID: 5, Categories: []int64{news}, Tier: tierOf(TierRead)})
	})
	step("two tier changes in one batch, below the top: one bump", 2, func() {
		applySorts(t, s, tv, SortVerdict{ID: 1, Categories: []int64{news}, Tier: tierOf(TierSkip)},
			SortVerdict{ID: 2, Tier: tierOf(TierMaybe)})
	})
	gen := settingsOf(t, s).Gen
	step("the same tiers again: no change", 2, func() {
		applySorts(t, s, tv, SortVerdict{ID: 1, Categories: []int64{news}, Tier: tierOf(TierSkip)},
			SortVerdict{ID: 5, Categories: []int64{news}, Tier: tierOf(TierRead)})
	})
	if g := settingsOf(t, s).Gen; g != gen {
		t.Errorf("an unchanged batch moved gen %d -> %d", gen, g)
	}
	step("a hit-only change: 1 moves branch, same tier", 2, func() {
		applySorts(t, s, tv, SortVerdict{ID: 1, Categories: []int64{sport}, Tier: tierOf(TierSkip)})
	})
	if g := settingsOf(t, s).Gen; g != gen+1 {
		t.Errorf("a hit change moved gen %d -> %d, want one bump", gen, g)
	}
	step("a fixed branch tier wins: 1 skip to must", 3, func() {
		applySorts(t, s, tv, SortVerdict{ID: 1, Categories: []int64{fixed}, Tier: tierOf(TierSkip)})
	})
	step("a newer article scored above everything", 4, func() {
		more := phase(t, s, 2000, feed, "n6").IDs
		applySorts(t, s, tv, SortVerdict{ID: more[0], Categories: []int64{news}, Tier: tierOf(TierMaybe)})
	})
	// A placement by code (D137's fallback) takes its scope's fixed tier: a
	// tier change like any other.
	step("the third miss of 0 placed under the fixed branch", 5, func() {
		for range SortMissLimit {
			mustWrite(t, s, func(tx *Tx) error {
				_, _, _, err := tx.RecordMisses(ctx, tv, []int64{0}, nil, map[int64]int64{0: fixed})
				return err
			})
		}
	})
	wantTier(t, s, 0, tierOf(TierMust), "the placed article")
	step("misses that change no tier", 5, func() { recordMisses(t, s, tv, 3) })
	requireRecount(t, s, "end")
}
