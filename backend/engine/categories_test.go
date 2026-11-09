package engine

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func addCat(t *testing.T, s *Store, parent int64, name string) int64 {
	t.Helper()
	var id int64
	mustWrite(t, s, func(tx *Tx) (err error) {
		id, err = tx.AddCategory(ctx, NewCategory{Parent: parent, Name: name})
		return err
	})
	return id
}

func catCounters(t *testing.T, s *Store) (gen, ctv int64) {
	t.Helper()
	mustRead(t, s, func(tx *Tx) (err error) {
		st, err := tx.Settings(ctx)
		gen = st.Gen
		if err != nil {
			return err
		}
		ctv, err = tx.CategoryTreeVersion(ctx)
		return err
	})
	return gen, ctv
}

func listCats(t *testing.T, s *Store) []Category {
	t.Helper()
	var cats []Category
	mustRead(t, s, func(tx *Tx) (err error) { cats, err = tx.Categories(ctx); return err })
	return cats
}

func TestAddCategoryAllocatesFromZero(t *testing.T) {
	s := openT(t, Options{})
	g0, c0 := catCounters(t, s)
	if a := addCat(t, s, TopLevel, "a"); a != 0 {
		t.Fatalf("first id = %d, want 0", a)
	}
	g1, c1 := catCounters(t, s)
	if g1 != g0+1 || c1 != c0+1 {
		t.Errorf("after first: gen %d->%d ctv %d->%d, want +1 each", g0, g1, c0, c1)
	}
	if b := addCat(t, s, TopLevel, "b"); b != 1 {
		t.Fatalf("second id = %d, want 1", b)
	}
	g2, c2 := catCounters(t, s)
	if g2 != g1+1 || c2 != c1+1 {
		t.Errorf("after second: gen %d->%d ctv %d->%d, want +1 each", g1, g2, c1, c2)
	}
}

func TestCategoriesDepthFirst(t *testing.T) {
	s := openT(t, Options{})
	offers := addCat(t, s, TopLevel, "offers")
	addCat(t, s, TopLevel, "spain")
	clothes := addCat(t, s, offers, "clothes")
	addCat(t, s, clothes, "shoes")
	addCat(t, s, offers, "home")
	cats := listCats(t, s)
	var names []string
	for _, c := range cats {
		names = append(names, c.Name)
	}
	if want := []string{"offers", "clothes", "shoes", "home", "spain"}; !reflect.DeepEqual(names, want) {
		t.Fatalf("order = %v, want %v", names, want)
	}
	paths := CategoryPaths(cats)
	want := map[int64]string{0: "offers", 1: "spain", 2: "offers/clothes", 3: "offers/clothes/shoes", 4: "offers/home"}
	if !reflect.DeepEqual(paths, want) {
		t.Errorf("paths = %v, want %v", paths, want)
	}
	anc := CategoryAncestors(cats)
	if want := []int64{3, 2, 0}; !reflect.DeepEqual(anc[3], want) {
		t.Errorf("ancestors(3) = %v, want %v", anc[3], want)
	}
	if want := []int64{1}; !reflect.DeepEqual(anc[1], want) {
		t.Errorf("ancestors(1) = %v, want %v", anc[1], want)
	}
}

func TestSameNameUnderDifferentParents(t *testing.T) {
	s := openT(t, Options{})
	offers := addCat(t, s, TopLevel, "offers")
	auto := addCat(t, s, TopLevel, "automations")
	h1 := addCat(t, s, offers, "home")
	h2 := addCat(t, s, auto, "home")
	paths := CategoryPaths(listCats(t, s))
	if paths[h1] != "offers/home" || paths[h2] != "automations/home" {
		t.Errorf("paths = %v", paths)
	}
	for _, n := range []string{"home", "HOME"} {
		err := s.Write(ctx, func(tx *Tx) error {
			_, err := tx.AddCategory(ctx, NewCategory{Parent: offers, Name: n})
			return err
		})
		if err == nil || !strings.Contains(err.Error(), `"home"`) {
			t.Errorf("add %q: err = %v, want one naming the existing sibling", n, err)
		}
	}
}

// CategoryNameKey is the sibling index's comparison (D136): two names
// share a key exactly when SQLite's COLLATE NOCASE calls them equal, which
// folds ASCII letters only.
func TestCategoryNameKeyIsCollateNocase(t *testing.T) {
	s := openT(t, Options{})
	for _, p := range [][2]string{
		{"Offers", "offers"}, {"OFFERS/Clothes", "offers/clothes"}, {"a b", "A B"}, {"offers", "offer"},
		{"Äpfel", "äpfel"}, {"STRASSE", "straße"}, {"K", "K"}, {"I", "ı"}, {"ǅ", "ǆ"},
	} {
		nocase := queryInt(t, s, `SELECT ? = ? COLLATE NOCASE`, p[0], p[1]) == 1
		if keyed := CategoryNameKey(p[0]) == CategoryNameKey(p[1]); keyed != nocase {
			t.Errorf("%q, %q: same key %v, COLLATE NOCASE equal %v", p[0], p[1], keyed, nocase)
		}
	}
}

func TestAddCategoryRefusesUnknownOrGoneParent(t *testing.T) {
	s := openT(t, Options{})
	err := s.Write(ctx, func(tx *Tx) error {
		_, err := tx.AddCategory(ctx, NewCategory{Parent: 42, Name: "x"})
		return err
	})
	if !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("unknown parent: %v, want fs.ErrNotExist", err)
	}
	p := addCat(t, s, TopLevel, "p")
	mustWrite(t, s, func(tx *Tx) error {
		_, err := tx.tx.ExecContext(ctx, `UPDATE categories SET gone = 1 WHERE id = ?`, p)
		return err
	})
	err = s.Write(ctx, func(tx *Tx) error {
		_, err := tx.AddCategory(ctx, NewCategory{Parent: p, Name: "x"})
		return err
	})
	if !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("gone parent: %v, want fs.ErrNotExist", err)
	}
}

func TestAddCategoryRefusesThe201st(t *testing.T) {
	s := openT(t, Options{})
	mustWrite(t, s, func(tx *Tx) error {
		for i := 0; i < MaxCategories; i++ {
			if _, err := tx.AddCategory(ctx, NewCategory{Parent: TopLevel, Name: "c" + strings.Repeat("x", i%7) + string(rune('A'+i/7))}); err != nil {
				return err
			}
		}
		return nil
	})
	err := s.Write(ctx, func(tx *Tx) error {
		_, err := tx.AddCategory(ctx, NewCategory{Parent: TopLevel, Name: "one-too-many"})
		return err
	})
	if err == nil || !strings.Contains(err.Error(), "200") {
		t.Errorf("201st: err = %v, want the cap", err)
	}
	if n := len(listCats(t, s)); n != MaxCategories {
		t.Errorf("%d categories, want %d", n, MaxCategories)
	}
}

func TestUpdateCategory(t *testing.T) {
	s := openT(t, Options{})
	id := addCat(t, s, TopLevel, "a")
	addCat(t, s, TopLevel, "b")
	update := func(p CategoryPatch) (bool, int64, int64) {
		g0, c0 := catCounters(t, s)
		var ch bool
		mustWrite(t, s, func(tx *Tx) (err error) { ch, err = tx.UpdateCategory(ctx, id, p); return err })
		g1, c1 := catCounters(t, s)
		return ch, g1 - g0, c1 - c0
	}
	str := func(v string) *string { return &v }

	if ch, dg, dc := update(CategoryPatch{Name: str("a2")}); !ch || dg != 1 || dc != 1 {
		t.Errorf("rename: changed=%v dgen=%d dctv=%d", ch, dg, dc)
	}
	if ch, dg, dc := update(CategoryPatch{Description: str("d")}); !ch || dg != 1 || dc != 1 {
		t.Errorf("describe: changed=%v dgen=%d dctv=%d", ch, dg, dc)
	}
	if ch, dg, dc := update(CategoryPatch{Name: str("a2"), Description: str("d")}); ch || dg != 0 || dc != 0 {
		t.Errorf("identical: changed=%v dgen=%d dctv=%d", ch, dg, dc)
	}
	if err := s.Write(ctx, func(tx *Tx) error {
		_, err := tx.UpdateCategory(ctx, id, CategoryPatch{Name: str("B")})
		return err
	}); err == nil || !strings.Contains(err.Error(), `"b"`) {
		t.Errorf("rename onto sibling: %v", err)
	}
	err := s.Write(ctx, func(tx *Tx) error {
		_, err := tx.UpdateCategory(ctx, 99, CategoryPatch{Name: str("z")})
		return err
	})
	if !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("unknown id: %v, want fs.ErrNotExist", err)
	}
}

// placed lists the live categories as "name:pos", in the order Categories
// returns them.
func placed(t *testing.T, s *Store) []string {
	t.Helper()
	var got []string
	for _, x := range listCats(t, s) {
		got = append(got, fmt.Sprintf("%s:%d", x.Name, x.Pos))
	}
	return got
}

// Siblings are ordered by (Fold(name), id), the place in that order is Pos,
// and each parent's children are ordered on their own (D139).
func TestCategoriesOrderAlphabetically(t *testing.T) {
	s := openT(t, Options{})
	p1 := addCat(t, s, TopLevel, "p1")
	p2 := addCat(t, s, TopLevel, "p2")
	for _, n := range []string{"deals", "Électronique", "cine2", "Cine", "apps"} {
		addCat(t, s, p1, n)
	}
	// Épsilon is the fold's to place: byte order puts É after every ASCII
	// letter, so after zed; folded, it is epsilon, between Alef and zed.
	for _, n := range []string{"zed", "Épsilon", "Alef"} {
		addCat(t, s, p2, n)
	}
	want := []string{"p1:0", "apps:0", "Cine:1", "cine2:2", "deals:3", "Électronique:4", "p2:1", "Alef:0", "Épsilon:1", "zed:2"}
	if got := placed(t, s); !slices.Equal(got, want) {
		t.Fatalf("Categories = %v, want %v", got, want)
	}
}

// A rename re-sorts the branch among its siblings and still moves ctv and gen
// (D139); the stored pos column is never read.
func TestCategoryRenameReorders(t *testing.T) {
	s := openT(t, Options{})
	addCat(t, s, TopLevel, "alpha2")
	z := addCat(t, s, TopLevel, "zeta")
	addCat(t, s, TopLevel, "mid")
	if got := catNames(t, s); !slices.Equal(got, []string{"alpha2", "mid", "zeta"}) {
		t.Fatalf("before = %v", got)
	}
	g0, c0 := catCounters(t, s)
	name := "alpha"
	mustWrite(t, s, func(tx *Tx) error {
		_, err := tx.UpdateCategory(ctx, z, CategoryPatch{Name: &name})
		return err
	})
	g1, c1 := catCounters(t, s)
	if g1-g0 != 1 || c1-c0 != 1 {
		t.Errorf("rename: dgen=%d dctv=%d, want 1 and 1", g1-g0, c1-c0)
	}
	if got, want := placed(t, s), []string{"alpha:0", "alpha2:1", "mid:2"}; !slices.Equal(got, want) {
		t.Fatalf("after rename = %v, want %v", got, want)
	}
}

// A deletion leaves no gap in what a reader sees (D139).
func TestCategoriesReportThePlace(t *testing.T) {
	s := openT(t, Options{})
	addCat(t, s, TopLevel, "a")
	b := addCat(t, s, TopLevel, "b")
	addCat(t, s, TopLevel, "c")
	if got := deleteCatBatch(t, s, b, ExpireBudget); !got.Done {
		t.Fatalf("delete b = %+v", got)
	}
	if got, want := placed(t, s), []string{"a:0", "c:1"}; !slices.Equal(got, want) {
		t.Fatalf("Categories = %v, want %v", got, want)
	}
}

func TestCategoriesHideTheSentinel(t *testing.T) {
	s := openT(t, Options{})
	addCat(t, s, TopLevel, "a")
	mustWrite(t, s, func(tx *Tx) error {
		_, err := tx.tx.ExecContext(ctx, `UPDATE categories SET total = 7, unread = 3 WHERE id = -1`)
		return err
	})
	for _, c := range listCats(t, s) {
		if c.ID == NoCategory {
			t.Errorf("Categories returned the sentinel")
		}
	}
	mustRead(t, s, func(tx *Tx) error {
		total, unread, err := tx.Uncategorized(ctx)
		if err != nil || total != 7 || unread != 3 {
			t.Errorf("Uncategorized = %d, %d, %v; want 7, 3", total, unread, err)
		}
		return nil
	})
}

// deleteCatBatch runs one DeleteCategoryBatch in its own Write.
func deleteCatBatch(t *testing.T, s *Store, id int64, budget int) CategoryBatch {
	t.Helper()
	var b CategoryBatch
	mustWrite(t, s, func(tx *Tx) (err error) { b, err = tx.DeleteCategoryBatch(ctx, id, budget); return err })
	return b
}

// catNames is the live tree's names, depth first.
func catNames(t *testing.T, s *Store) []string {
	t.Helper()
	var out []string
	for _, c := range listCats(t, s) {
		out = append(out, c.Name)
	}
	return out
}

// requireSortedHaveHits fails when an article sorted under some tree (state
// 1) holds no category hit, the sentinel included: it would be in no lane,
// not even "No category" (D136).
func requireSortedHaveHits(t *testing.T, s *Store, when string) {
	t.Helper()
	if bare := queryStrings(t, s, `SELECT article_id FROM category_sorts s WHERE state = 1
  AND NOT EXISTS (SELECT 1 FROM category_hits h WHERE h.article_id = s.article_id) ORDER BY article_id`); len(bare) > 0 {
		t.Fatalf("%s: sorted articles %v hold no category hit", when, bare)
	}
}

// A branch's deletion runs in budgeted write sessions, like a feed's (the
// categories design §5.3, D136): clothes' subtree holds 7 hits
// (clothes' 4 and shoes' 3), so a budget of 3 takes three batches. The first
// marks the subtree gone, so neither branch is in the tree from then on, and
// moves ctv and gen; every batch that removes a hit moves gen and cgen (the
// removed hits are at or below the top); the tree left keeps exact counters
// after each; the last batch deletes the subtree's rows and is Done, and the
// ids are never reused.
func TestDeleteCategoryBatchBudgeted(t *testing.T) {
	s, _ := sortStore(t, 5)
	offers := addCat(t, s, TopLevel, "offers")
	clothes := addCat(t, s, offers, "clothes")
	shoes := addCat(t, s, clothes, "shoes")
	spain := addCat(t, s, TopLevel, "spain")
	applySorts(t, s, treeVersion(t, s),
		SortVerdict{ID: 0, Categories: []int64{shoes}},
		SortVerdict{ID: 1, Categories: []int64{shoes}},
		SortVerdict{ID: 2, Categories: []int64{shoes}},
		SortVerdict{ID: 3, Categories: []int64{clothes}},
		SortVerdict{ID: 4, Categories: []int64{spain}})
	mark(t, s, true, 1)
	const subtree = `SELECT count(*) FROM category_hits WHERE category IN (?, ?)`
	if n := queryInt(t, s, subtree, clothes, shoes); n != 7 {
		t.Fatalf("premise: clothes' subtree holds %d hits, want 7", n)
	}
	left := int64(7)
	for i, want := range []CategoryBatch{{Hits: 3}, {Hits: 3}, {Hits: 1, Done: true}} {
		gen, ctv, cgen := settingsOf(t, s).Gen, treeVersion(t, s), cgenOf(t, s)
		if got := deleteCatBatch(t, s, clothes, 3); got != want {
			t.Fatalf("batch %d = %+v, want %+v", i, got, want)
		}
		left -= int64(want.Hits)
		wantCtv := ctv
		if i == 0 {
			wantCtv++
		}
		if g, c, cg := settingsOf(t, s).Gen, treeVersion(t, s), cgenOf(t, s); g != gen+1 || c != wantCtv || cg != cgen+1 {
			t.Errorf("batch %d: gen %d → %d, ctv %d → %d, cgen %d → %d; want gen and cgen +1, ctv %d",
				i, gen, g, ctv, c, cgen, cg, wantCtv)
		}
		if got := catNames(t, s); !slices.Equal(got, []string{"offers", "spain"}) {
			t.Errorf("batch %d: the tree is %v, want offers and spain", i, got)
		}
		if n := queryInt(t, s, subtree, clothes, shoes); n != left {
			t.Errorf("batch %d: %d hits left in the subtree, want %d", i, n, left)
		}
		if got := catCount(t, s, offers); got != [2]int64{4, 3} {
			t.Errorf("batch %d: offers = %v, want [4 3]", i, got)
		}
		if got := catCount(t, s, spain); got != [2]int64{1, 1} {
			t.Errorf("batch %d: spain = %v, want [1 1]", i, got)
		}
		if got := catCount(t, s, NoCategory); got != [2]int64{0, 0} {
			t.Errorf("batch %d: the sentinel = %v, want [0 0] (every article keeps offers)", i, got)
		}
		requireRecount(t, s, fmt.Sprint("after batch ", i))
	}
	if n := queryInt(t, s, `SELECT count(*) FROM categories WHERE id IN (?, ?)`, clothes, shoes); n != 0 {
		t.Errorf("%d rows of the deleted subtree survived", n)
	}
	if err := s.Write(ctx, func(tx *Tx) error { _, err := tx.DeleteCategoryBatch(ctx, clothes, 3); return err }); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("deleting it again = %v, want fs.ErrNotExist", err)
	}
	if id := addCat(t, s, offers, "clothes"); id != spain+1 {
		t.Errorf("a new clothes got id %d, want %d (ids are never reused)", id, spain+1)
	}
	requireSortedHaveHits(t, s, "end")
	requireClean(t, s)
}

// Deleting a branch deletes its subtree's hits, never an ancestor's: an
// article sorted into shoes stays in clothes and offers (D136).
func TestDeleteCategoryKeepsAncestorHits(t *testing.T) {
	s, _ := sortStore(t, 2)
	offers := addCat(t, s, TopLevel, "offers")
	clothes := addCat(t, s, offers, "clothes")
	shoes := addCat(t, s, clothes, "shoes")
	applySorts(t, s, treeVersion(t, s),
		SortVerdict{ID: 0, Categories: []int64{shoes}},
		SortVerdict{ID: 1, Categories: []int64{clothes}})
	if got := deleteCatBatch(t, s, shoes, ExpireBudget); got != (CategoryBatch{Hits: 1, Done: true}) {
		t.Fatalf("DeleteCategoryBatch = %+v, want {1 true}", got)
	}
	for _, id := range []int64{0, 1} {
		if got, want := catHits(t, s, id), map[int64]bool{clothes: false, offers: false}; !maps.Equal(got, want) {
			t.Errorf("article %d hits = %v, want %v", id, got, want)
		}
	}
	for _, c := range []int64{offers, clothes} {
		if got := catCount(t, s, c); got != [2]int64{2, 2} {
			t.Errorf("branch %d = %v, want [2 2]", c, got)
		}
	}
	if got := catCount(t, s, NoCategory); got != [2]int64{0, 0} {
		t.Errorf("the sentinel = %v, want [0 0]", got)
	}
	if got := catNames(t, s); !slices.Equal(got, []string{"offers", "clothes"}) {
		t.Errorf("the tree is %v, want offers and clothes", got)
	}
	requireRecount(t, s, "end")
	requireClean(t, s)
}

// An article whose last hits were in the deleted subtree gets the sentinel's
// hit, "No category", in the batch that deletes the last of them, carrying
// its read flag; one that keeps a hit elsewhere gets none (D136).
// Its sorts row stays sorted under the tree it was answered for: the
// deletion moved ctv, so it is a candidate again inside the window. Under a
// budget of one hit per batch no batch leaves a sorted article without a
// hit.
func TestDeleteCategoryMovesOrphansToNoCategory(t *testing.T) {
	for _, budget := range []int{ExpireBudget, 1} {
		t.Run(fmt.Sprint("budget ", budget), func(t *testing.T) {
			s, _ := sortStore(t, 4)
			offers := addCat(t, s, TopLevel, "offers")
			clothes := addCat(t, s, offers, "clothes")
			shoes := addCat(t, s, clothes, "shoes")
			spain := addCat(t, s, TopLevel, "spain")
			tv := treeVersion(t, s)
			applySorts(t, s, tv,
				SortVerdict{ID: 0, Categories: []int64{shoes}},
				SortVerdict{ID: 1, Categories: []int64{shoes, spain}},
				SortVerdict{ID: 2, Categories: []int64{offers}},
				SortVerdict{ID: 3})
			mark(t, s, true, 2)
			batches, hits := 0, 0
			for {
				b := deleteCatBatch(t, s, offers, budget)
				batches++
				hits += b.Hits
				requireRecount(t, s, fmt.Sprint("after batch ", batches))
				requireSortedHaveHits(t, s, fmt.Sprint("after batch ", batches))
				if b.Done {
					break
				}
				if batches > 10 {
					t.Fatal("the deletion does not finish")
				}
			}
			if wantBatches := map[int]int{ExpireBudget: 1, 1: 7}[budget]; batches != wantBatches || hits != 7 {
				t.Errorf("%d batches removed %d hits, want %d and 7", batches, hits, wantBatches)
			}
			for id, want := range map[int64]map[int64]bool{
				0: {NoCategory: false},
				1: {spain: false},
				2: {NoCategory: true},
				3: {NoCategory: false},
			} {
				if got := catHits(t, s, id); !maps.Equal(got, want) {
					t.Errorf("article %d hits = %v, want %v", id, got, want)
				}
				if r := sortRowOf(t, s, id); r != (sortRow{TV: tv, State: 1, ok: true}) {
					t.Errorf("article %d sorts row = %+v, want sorted under tv %d", id, r, tv)
				}
			}
			if got := catCount(t, s, NoCategory); got != [2]int64{3, 2} {
				t.Errorf("the sentinel = %v, want [3 2]", got)
			}
			if got := catCount(t, s, spain); got != [2]int64{1, 1} {
				t.Errorf("spain = %v, want [1 1]", got)
			}
			if got := catNames(t, s); !slices.Equal(got, []string{"spain"}) {
				t.Errorf("the tree is %v, want spain alone", got)
			}
			requireClean(t, s)
		})
	}
}

// The refusals change nothing: the sentinel, −1, is no branch to delete; an
// unknown id wraps fs.ErrNotExist; a budget below 1 is refused (LIMIT 0
// would never finish, and SQLite reads a negative LIMIT as none); and so is
// a read transaction.
func TestDeleteCategoryBatchRefuses(t *testing.T) {
	s, _ := sortStore(t, 1)
	spain := addCat(t, s, TopLevel, "spain")
	applySorts(t, s, treeVersion(t, s), SortVerdict{ID: 0, Categories: []int64{spain}})
	before, ctv := sortSnapshot(t, s), treeVersion(t, s)
	for _, c := range []struct {
		name   string
		id     int64
		budget int
	}{{"the sentinel", NoCategory, ExpireBudget}, {"budget 0", spain, 0}, {"budget -1", spain, -1}} {
		if err := s.Write(ctx, func(tx *Tx) error { _, err := tx.DeleteCategoryBatch(ctx, c.id, c.budget); return err }); err == nil {
			t.Errorf("%s was accepted", c.name)
		} else if errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s: %v, want a refusal, not fs.ErrNotExist", c.name, err)
		}
	}
	for _, id := range []int64{99, -2} {
		if err := s.Write(ctx, func(tx *Tx) error { _, err := tx.DeleteCategoryBatch(ctx, id, ExpireBudget); return err }); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("unknown id %d: %v, want fs.ErrNotExist", id, err)
		}
	}
	if err := s.Read(ctx, func(tx *Tx) error { _, err := tx.DeleteCategoryBatch(ctx, spain, 1); return err }); err == nil {
		t.Error("DeleteCategoryBatch on a read Tx succeeded")
	}
	if after := sortSnapshot(t, s); !slices.Equal(after, before) || treeVersion(t, s) != ctv {
		t.Errorf("a refused deletion wrote: %v → %v (ctv %d → %d)", before, after, ctv, treeVersion(t, s))
	}
}

// A gone branch whose hits are all released (here the last one by its
// feed's deletion, while its own deletion was between batches) answers its
// lane's at=<id> with no cards and at: null, as an unknown token does (D56,
// pages.go's exists `gone = 0`), where a live branch with no hits answers
// the anchor's card. The next batch finds no hit, deletes the row and is
// Done; it removed no hit, so gen and cgen stay (D136).
func TestGoneBranchWithNoHitsAnswersAtNull(t *testing.T) {
	s, _ := sortStore(t, 1)
	other := addFeed(t, s, "https://sort.example/2")
	late := phase(t, s, 2000, other, "late").IDs[0]
	spain := addCat(t, s, TopLevel, "spain")
	misc := addCat(t, s, TopLevel, "misc")
	applySorts(t, s, treeVersion(t, s),
		SortVerdict{ID: 0, Categories: []int64{spain}}, SortVerdict{ID: late, Categories: []int64{spain}})
	if b := deleteCatBatch(t, s, spain, 1); b != (CategoryBatch{Hits: 1}) {
		t.Fatalf("first batch = %+v, want {1 false}", b)
	}
	if got := catHits(t, s, late); !maps.Equal(got, map[int64]bool{spain: false}) {
		t.Fatalf("premise: the late article's hits = %v, want gone spain's", got)
	}
	mustWrite(t, s, func(tx *Tx) error { _, err := deleteFeedIn(tx, other); return err })
	if got := catCount(t, s, spain); got != [2]int64{0, 0} {
		t.Fatalf("premise: gone spain = %v, want no hit left", got)
	}
	p := listPage(t, s, atQ(Lane{Kind: LaneCategory, Category: spain}, 0, 10))
	if p.At != nil || len(p.Cards) != 0 {
		t.Errorf("gone spain at=0: at %d, cards %v; want at null and no card", atID(p), cardIDs(p.Cards))
	}
	if p := listPage(t, s, atQ(Lane{Kind: LaneCategory, Category: misc}, 0, 10)); atID(p) != 0 || len(p.Cards) != 0 {
		t.Errorf("live misc at=0: at %d, cards %v; want article 0's card and no card in the lane", atID(p), cardIDs(p.Cards))
	}
	gen, cgen := settingsOf(t, s).Gen, cgenOf(t, s)
	if b := deleteCatBatch(t, s, spain, 1); b != (CategoryBatch{Done: true}) {
		t.Errorf("finishing batch = %+v, want {0 true}", b)
	}
	if g, c := settingsOf(t, s).Gen, cgenOf(t, s); g != gen || c != cgen {
		t.Errorf("a batch that removed no hit moved gen %d → %d, cgen %d → %d", gen, g, cgen, c)
	}
	if n := queryInt(t, s, `SELECT count(*) FROM categories WHERE id = ?`, spain); n != 0 {
		t.Errorf("gone spain's row survived its last batch")
	}
	requireClean(t, s)
}

// Category sources (D137): a branch claims tags and feeds.

// srcCat adds a branch under parent claiming tags and feeds.
func srcCat(t *testing.T, s *Store, parent int64, name string, tags []string, feeds []int64) int64 {
	t.Helper()
	var id int64
	mustWrite(t, s, func(tx *Tx) (err error) {
		id, err = tx.AddCategory(ctx, NewCategory{Parent: parent, Name: name, Tags: tags, Feeds: feeds})
		return err
	})
	return id
}

// writeErr runs fn in a write and returns its error, the write rolled back.
func writeErr(s *Store, fn func(*Tx) error) error { return s.Write(ctx, fn) }

func catByID(t *testing.T, s *Store, id int64) Category {
	t.Helper()
	for _, c := range listCats(t, s) {
		if c.ID == id {
			return c
		}
	}
	t.Fatalf("category %d is not in the tree", id)
	return Category{}
}

// D137: sources are stored sorted, a branch with none reads empty
// slices, and Update's nil leaves a list alone while an empty one clears it.
func TestCategorySourcesRoundTrip(t *testing.T) {
	s := openT(t, Options{})
	f1, f2, f3 := int64(addFeed(t, s, "https://src.example/1")), int64(addFeed(t, s, "https://src.example/2")), int64(addFeed(t, s, "https://src.example/3"))
	bare := addCat(t, s, TopLevel, "bare")
	if c := catByID(t, s, bare); c.Tags == nil || c.Feeds == nil || len(c.Tags) != 0 || len(c.Feeds) != 0 {
		t.Errorf("a branch with no sources reads Tags %#v Feeds %#v, want empty non-nil slices", c.Tags, c.Feeds)
	}
	deals := srcCat(t, s, TopLevel, "deals", []string{"ofertas"}, []int64{f3, f1})
	c := catByID(t, s, deals)
	if !reflect.DeepEqual(c.Tags, []string{"ofertas"}) || !reflect.DeepEqual(c.Feeds, []int64{f1, f3}) {
		t.Errorf("sources = %v %v, want [ofertas] [%d %d]", c.Tags, c.Feeds, f1, f3)
	}
	mustWrite(t, s, func(tx *Tx) error {
		_, err := tx.UpdateCategory(ctx, deals, CategoryPatch{Tags: &[]string{}})
		return err
	})
	c = catByID(t, s, deals)
	if c.Tags == nil || len(c.Tags) != 0 || !reflect.DeepEqual(c.Feeds, []int64{f1, f3}) {
		t.Errorf("after clearing the tags: %#v %v, want [] and the feeds kept", c.Tags, c.Feeds)
	}
	mustWrite(t, s, func(tx *Tx) error {
		_, err := tx.UpdateCategory(ctx, deals, CategoryPatch{Tags: &[]string{"b", "a"}, Feeds: &[]int64{f2}})
		return err
	})
	c = catByID(t, s, deals)
	if !reflect.DeepEqual(c.Tags, []string{"a", "b"}) || !reflect.DeepEqual(c.Feeds, []int64{f2}) {
		t.Errorf("after replacing both: %v %v, want [a b] [%d]", c.Tags, c.Feeds, f2)
	}
}

// D137: a changed set moves ctv and gen by one; the same set in
// another order moves neither.
func TestCategorySourcesMoveCtvOnlyWhenTheSetChanges(t *testing.T) {
	s := openT(t, Options{})
	deals := addCat(t, s, TopLevel, "deals")
	set := func(tags []string) (changed bool, dgen, dctv int64) {
		g0, c0 := catCounters(t, s)
		mustWrite(t, s, func(tx *Tx) (err error) {
			changed, err = tx.UpdateCategory(ctx, deals, CategoryPatch{Tags: &tags})
			return err
		})
		g1, c1 := catCounters(t, s)
		return changed, g1 - g0, c1 - c0
	}
	if ch, dg, dc := set([]string{"a", "b"}); !ch || dg != 1 || dc != 1 {
		t.Errorf("a new set: changed %v gen %+d ctv %+d, want true +1 +1", ch, dg, dc)
	}
	if ch, dg, dc := set([]string{"b", "a"}); ch || dg != 0 || dc != 0 {
		t.Errorf("the same set reordered: changed %v gen %+d ctv %+d, want false 0 0", ch, dg, dc)
	}
	if ch, dg, dc := set([]string{"a", "a", "b"}); ch || dg != 0 || dc != 0 {
		t.Errorf("the same set with a repeat: changed %v gen %+d ctv %+d, want false 0 0", ch, dg, dc)
	}
}

// D137: a tag or a feed belongs to at most one branch.
func TestCategorySourceClaimedOnce(t *testing.T) {
	s := openT(t, Options{})
	f := int64(addFeed(t, s, "https://src.example/claimed"))
	deals := srcCat(t, s, TopLevel, "deals", []string{"ofertas"}, nil)
	clothes := srcCat(t, s, deals, "clothes", nil, []int64{f})
	other := addCat(t, s, TopLevel, "other")
	_ = clothes
	err := writeErr(s, func(tx *Tx) error {
		_, err := tx.UpdateCategory(ctx, other, CategoryPatch{Tags: &[]string{"ofertas"}})
		return err
	})
	if err == nil || err.Error() != `tag "ofertas" is already a source of "deals"` {
		t.Errorf("claiming a held tag: %v", err)
	}
	err = writeErr(s, func(tx *Tx) error {
		_, err := tx.AddCategory(ctx, NewCategory{Parent: TopLevel, Name: "third", Feeds: []int64{f}})
		return err
	})
	if want := fmt.Sprintf(`feed %d is already a source of "deals/clothes"`, f); err == nil || err.Error() != want {
		t.Errorf("claiming a held feed: %v, want %s", err, want)
	}
	if names := catNames(t, s); slices.Contains(names, "third") {
		t.Errorf("a refused add left its branch: %v", names)
	}
	if err := writeErr(s, func(tx *Tx) error {
		_, err := tx.UpdateCategory(ctx, deals, CategoryPatch{Tags: &[]string{"ofertas", "more"}})
		return err
	}); err != nil {
		t.Errorf("a branch re-claiming its own source: %v", err)
	}
}

// D137: a stale row, held by a gone branch or by no branch at all, claims
// nothing, so the next holder to list its source takes it over.
func TestCategorySourceTakesOverAStaleClaim(t *testing.T) {
	s := openT(t, Options{})
	f := int64(addFeed(t, s, "https://src.example/stale"))
	exec(t, s, `INSERT INTO categories(id, parent, name, gone) VALUES (50, -1, 'dead', 1)`)
	exec(t, s, `INSERT INTO category_sources(src, category) VALUES ('t:ofertas', 50), (?, 99)`, fmt.Sprintf("f:%d", f))
	deals := srcCat(t, s, TopLevel, "deals", []string{"ofertas"}, []int64{f})
	for _, src := range []string{"t:ofertas", fmt.Sprintf("f:%d", f)} {
		if got := queryInt(t, s, `SELECT category FROM category_sources WHERE src = ?`, src); got != deals {
			t.Errorf("%s is held by %d, want deals (%d)", src, got, deals)
		}
	}
}

// D137: a source feed must exist.
func TestCategorySourceFeedMustExist(t *testing.T) {
	s := openT(t, Options{})
	err := writeErr(s, func(tx *Tx) error {
		_, err := tx.AddCategory(ctx, NewCategory{Parent: TopLevel, Name: "x", Feeds: []int64{99}})
		return err
	})
	var se *SourceError
	if !errors.As(err, &se) || errors.Is(err, fs.ErrNotExist) || err.Error() != "category source feed 99: does not exist" {
		t.Errorf("a missing feed: %v", err)
	}
}

// D137: at most 32 sources per branch, tags and feeds together.
func TestCategorySourcesCap(t *testing.T) {
	s := openT(t, Options{})
	tags := make([]string, MaxCategorySources+1)
	for i := range tags {
		tags[i] = fmt.Sprintf("t%02d", i)
	}
	err := writeErr(s, func(tx *Tx) error {
		_, err := tx.AddCategory(ctx, NewCategory{Parent: TopLevel, Name: "x", Tags: tags})
		return err
	})
	if err == nil || err.Error() != "a category has at most 32 sources" {
		t.Errorf("33 sources: %v", err)
	}
	if err := writeErr(s, func(tx *Tx) error {
		_, err := tx.AddCategory(ctx, NewCategory{Parent: TopLevel, Name: "x", Tags: tags[:MaxCategorySources]})
		return err
	}); err != nil {
		t.Errorf("32 sources: %v", err)
	}
}

// D137: a branch's deletion releases its subtree's sources when it
// begins, so another branch can claim them while the hits are still going.
func TestDeletingABranchReleasesItsSubtreesSources(t *testing.T) {
	s := openT(t, Options{})
	f := int64(addFeed(t, s, "https://src.example/rel"))
	deals := srcCat(t, s, TopLevel, "deals", []string{"ofertas"}, nil)
	srcCat(t, s, deals, "clothes", []string{"ropa"}, []int64{f})
	keep := srcCat(t, s, TopLevel, "keep", []string{"kept"}, nil)
	deleteCatBatch(t, s, deals, 1)
	if got := queryStrings(t, s, `SELECT src FROM category_sources ORDER BY src`); !slices.Equal(got, []string{"t:kept"}) {
		t.Errorf("sources after the deletion began = %v, want only keep's", got)
	}
	mustWrite(t, s, func(tx *Tx) error {
		_, err := tx.UpdateCategory(ctx, keep, CategoryPatch{Tags: &[]string{"kept", "ofertas", "ropa"}, Feeds: &[]int64{f}})
		return err
	})
}

// D137: deleting a feed releases its source with the feed row.
func TestDeleteFeedReleasesItsSource(t *testing.T) {
	s := openT(t, Options{})
	f := int64(addFeed(t, s, "https://src.example/a"))
	g := int64(addFeed(t, s, "https://src.example/b"))
	deals := srcCat(t, s, TopLevel, "deals", nil, []int64{f, g})
	mustWrite(t, s, func(tx *Tx) error { _, err := deleteFeedIn(tx, int(f)); return err })
	if c := catByID(t, s, deals); !reflect.DeepEqual(c.Feeds, []int64{g}) {
		t.Errorf("Feeds after deleting feed %d = %v, want [%d]", f, c.Feeds, g)
	}
}

// Opt-in categorizing (D138): the tree, the sentinel row -1, claims
// tags and feeds as a branch does, and a claim removal marks a release.

// rootSources reads the tree's sources in a read.
func rootSources(t *testing.T, s *Store) (tags []string, feeds []int64) {
	t.Helper()
	mustRead(t, s, func(tx *Tx) (err error) { tags, feeds, err = tx.RootSources(ctx); return err })
	return tags, feeds
}

// setRoot runs one SetRootSources in its own write.
func setRoot(t *testing.T, s *Store, tags *[]string, feeds *[]int64) bool {
	t.Helper()
	var changed bool
	mustWrite(t, s, func(tx *Tx) (err error) { changed, err = tx.SetRootSources(ctx, tags, feeds); return err })
	return changed
}

// crelOf reads the setting crel, -1 when the row is absent (which reads as
// pending: such a store was never released).
func crelOf(t *testing.T, s *Store) int64 {
	t.Helper()
	return queryInt(t, s, `SELECT coalesce((SELECT value FROM settings WHERE key = 'crel'), -1)`)
}

// D138: the tree's sources read back sorted and never nil; a nil list
// leaves that list alone and an empty one clears it; a changed set moves ctv
// and gen by one, the same set neither; and no branch lists them.
func TestRootSourcesRoundTrip(t *testing.T) {
	s := openT(t, Options{})
	for i := range 4 {
		addFeed(t, s, fmt.Sprintf("https://root.example/%d", i))
	}
	deals := addCat(t, s, TopLevel, "deals")
	if tags, feeds := rootSources(t, s); tags == nil || feeds == nil || len(tags) != 0 || len(feeds) != 0 {
		t.Errorf("a fresh tree's sources = %#v %#v, want empty non-nil slices", tags, feeds)
	}
	set := func(tags *[]string, feeds *[]int64) (changed bool, dgen, dctv int64) {
		g0, c0 := catCounters(t, s)
		changed = setRoot(t, s, tags, feeds)
		g1, c1 := catCounters(t, s)
		return changed, g1 - g0, c1 - c0
	}
	if ch, dg, dc := set(&[]string{"english"}, &[]int64{3}); !ch || dg != 1 || dc != 1 {
		t.Errorf("a new set: changed %v gen %+d ctv %+d, want true +1 +1", ch, dg, dc)
	}
	if tags, feeds := rootSources(t, s); !reflect.DeepEqual(tags, []string{"english"}) || !reflect.DeepEqual(feeds, []int64{3}) {
		t.Errorf("sources = %v %v, want [english] [3]", tags, feeds)
	}
	if ch, dg, dc := set(&[]string{"english"}, &[]int64{3}); ch || dg != 0 || dc != 0 {
		t.Errorf("the same set: changed %v gen %+d ctv %+d, want false 0 0", ch, dg, dc)
	}
	if ch, dg, dc := set(nil, &[]int64{3, 1}); !ch || dg != 1 || dc != 1 {
		t.Errorf("new feeds: changed %v gen %+d ctv %+d, want true +1 +1", ch, dg, dc)
	}
	if tags, feeds := rootSources(t, s); !reflect.DeepEqual(tags, []string{"english"}) || !reflect.DeepEqual(feeds, []int64{1, 3}) {
		t.Errorf("after a nil tags list: %v %v, want the tags kept and [1 3]", tags, feeds)
	}
	if ch, dg, dc := set(nil, nil); ch || dg != 0 || dc != 0 {
		t.Errorf("two nil lists: changed %v gen %+d ctv %+d, want false 0 0", ch, dg, dc)
	}
	if ch, _, _ := set(&[]string{}, nil); !ch {
		t.Error("clearing the tags: changed false")
	}
	if tags, feeds := rootSources(t, s); tags == nil || len(tags) != 0 || !reflect.DeepEqual(feeds, []int64{1, 3}) {
		t.Errorf("after clearing the tags: %#v %v, want [] and the feeds kept", tags, feeds)
	}
	if c := catByID(t, s, deals); len(c.Tags) != 0 || len(c.Feeds) != 0 {
		t.Errorf("a branch lists the tree's sources: %v %v", c.Tags, c.Feeds)
	}
	for _, c := range listCats(t, s) {
		if c.ID == NoCategory {
			t.Errorf("Categories lists the tree's row: %+v", c)
		}
	}
}

// D138: a source has one holder, the tree or one branch. A branch's
// claim on a source the tree holds is refused with the tree's text, and the
// tree's claim on a branch's source with D137's.
func TestRootAndBranchClaimsExcludeEachOther(t *testing.T) {
	s := openT(t, Options{})
	for i := range 4 {
		addFeed(t, s, fmt.Sprintf("https://root.example/%d", i))
	}
	setRoot(t, s, &[]string{"english"}, &[]int64{2})
	deals := srcCat(t, s, TopLevel, "deals", []string{"ofertas"}, []int64{3})
	refused := func(what string, err error, want string) {
		t.Helper()
		var se *SourceError
		if !errors.As(err, &se) || err.Error() != want {
			t.Errorf("%s: %v, want the SourceError %q", what, err, want)
		}
	}
	refused("a branch edit claiming the tree's tag", writeErr(s, func(tx *Tx) error {
		_, err := tx.UpdateCategory(ctx, deals, CategoryPatch{Tags: &[]string{"ofertas", "english"}})
		return err
	}), `tag "english" is already a source of the whole tree`)
	refused("a new branch claiming the tree's feed", writeErr(s, func(tx *Tx) error {
		_, err := tx.AddCategory(ctx, NewCategory{Parent: TopLevel, Name: "other", Feeds: []int64{2}})
		return err
	}), `feed 2 is already a source of the whole tree`)
	refused("the tree claiming a branch's feed", writeErr(s, func(tx *Tx) error {
		_, err := tx.SetRootSources(ctx, nil, &[]int64{2, 3})
		return err
	}), `feed 3 is already a source of "deals"`)
	refused("the tree claiming a branch's tag", writeErr(s, func(tx *Tx) error {
		_, err := tx.SetRootSources(ctx, &[]string{"english", "ofertas"}, nil)
		return err
	}), `tag "ofertas" is already a source of "deals"`)
	if names := catNames(t, s); slices.Contains(names, "other") {
		t.Errorf("a refused add left its branch: %v", names)
	}
	if tags, feeds := rootSources(t, s); !reflect.DeepEqual(tags, []string{"english"}) || !reflect.DeepEqual(feeds, []int64{2}) {
		t.Errorf("a refused tree edit changed the tree's sources: %v %v", tags, feeds)
	}
	// Each holder re-claims its own sources freely.
	setRoot(t, s, &[]string{"english", "more"}, &[]int64{2, 1})
	mustWrite(t, s, func(tx *Tx) error {
		_, err := tx.UpdateCategory(ctx, deals, CategoryPatch{Tags: &[]string{"ofertas", "rebajas"}})
		return err
	})
}

// D138: the tree holds at most 256 sources, tags and feeds together,
// where a branch keeps D137's 32.
func TestRootSourcesCap(t *testing.T) {
	s := openT(t, Options{})
	f := int64(addFeed(t, s, "https://root.example/cap"))
	tags := make([]string, MaxTreeSources+1)
	for i := range tags {
		tags[i] = fmt.Sprintf("t%03d", i)
	}
	err := writeErr(s, func(tx *Tx) error {
		_, err := tx.SetRootSources(ctx, &tags, nil)
		return err
	})
	var se *SourceError
	if !errors.As(err, &se) || err.Error() != "the tree has at most 256 sources" {
		t.Errorf("257 tag sources: %v", err)
	}
	err = writeErr(s, func(tx *Tx) error {
		_, err := tx.SetRootSources(ctx, new(tags[:MaxTreeSources]), &[]int64{f})
		return err
	})
	if !errors.As(err, &se) || err.Error() != "the tree has at most 256 sources" {
		t.Errorf("256 tags and a feed: %v", err)
	}
	if !setRoot(t, s, new(tags[:MaxTreeSources]), nil) {
		t.Error("256 sources: unchanged")
	}
	if got, _ := rootSources(t, s); len(got) != MaxTreeSources {
		t.Errorf("the tree holds %d tags, want %d", len(got), MaxTreeSources)
	}
}

// D138: every change that removes a source marks a release (crel = 1)
// in its own transaction: a branch's edit, the tree's edit and a branch's
// deletion that released sources. An edit that only adds sources, a branch
// deletion that released none, a feed's deletion and a refused edit leave it
// at 0.
func TestClaimRemovalSetsCrel(t *testing.T) {
	s := openT(t, Options{})
	f0, f1 := int64(addFeed(t, s, "https://crel.example/0")), int64(addFeed(t, s, "https://crel.example/1"))
	reset := func() {
		t.Helper()
		exec(t, s, `INSERT INTO settings(key, value) VALUES ('crel', 0) ON CONFLICT(key) DO UPDATE SET value = 0`)
	}
	want := func(when string, v int64) {
		t.Helper()
		if got := crelOf(t, s); got != v {
			t.Errorf("%s: crel = %d, want %d", when, got, v)
		}
	}
	want("a fresh store, never released", -1)
	reset()
	deals := srcCat(t, s, TopLevel, "deals", []string{"a"}, []int64{f0})
	want("a branch added with sources", 0)
	update := func(p CategoryPatch) {
		t.Helper()
		mustWrite(t, s, func(tx *Tx) error { _, err := tx.UpdateCategory(ctx, deals, p); return err })
	}
	update(CategoryPatch{Tags: &[]string{"a", "b"}})
	want("a branch edit adding a tag", 0)
	update(CategoryPatch{Tags: &[]string{"b"}})
	want("a branch edit removing a tag", 1)
	reset()
	update(CategoryPatch{Feeds: &[]int64{f1}})
	want("a branch edit swapping a feed", 1)
	reset()

	setRoot(t, s, &[]string{"x"}, nil)
	setRoot(t, s, &[]string{"x", "y"}, &[]int64{f0})
	want("tree edits adding sources", 0)
	setRoot(t, s, nil, &[]int64{})
	want("a tree edit removing a feed", 1)
	reset()

	if err := writeErr(s, func(tx *Tx) error {
		_, err := tx.SetRootSources(ctx, &[]string{"b"}, nil)
		return err
	}); err == nil {
		t.Fatal("the tree claimed a branch's tag")
	}
	want("a refused tree edit", 0)

	bare := addCat(t, s, TopLevel, "bare")
	deleteCatBatch(t, s, bare, 1)
	want("deleting a branch with no sources", 0)
	deleteCatBatch(t, s, deals, 1)
	want("deleting a branch with sources", 1)
	reset()

	setRoot(t, s, nil, &[]int64{f1})
	mustWrite(t, s, func(tx *Tx) error { _, err := deleteFeedIn(tx, int(f1)); return err })
	want("deleting a claimed feed", 0)
	if _, feeds := rootSources(t, s); len(feeds) != 0 {
		t.Errorf("the deleted feed's claim survived: %v", feeds)
	}
}

// releasePending runs ReleasePending in a read.
func releasePending(t *testing.T, s *Store) (p bool) {
	t.Helper()
	mustRead(t, s, func(tx *Tx) (err error) { p, err = tx.ReleasePending(ctx); return err })
	return p
}

// D138: a store with no crel row, a fresh one or one from before the
// marker, was never released, so it reads as pending. Where no article holds
// a hit or a sorts row the first batch is done at once and writes crel = 0;
// a removal marks it again.
func TestCrelRowAbsentReadsAsPending(t *testing.T) {
	s := openT(t, Options{})
	exec(t, s, `DELETE FROM settings WHERE key = 'crel'`)
	if !releasePending(t, s) {
		t.Error("no crel row: not pending")
	}
	if released, done := releaseBatch(t, s, ExpireBudget); released != 0 || !done {
		t.Errorf("the first batch of a store with nothing held = %d, %v; want 0, true", released, done)
	}
	if releasePending(t, s) || crelOf(t, s) != 0 {
		t.Errorf("after the batch: pending %v, crel %d; want false, 0", releasePending(t, s), crelOf(t, s))
	}
	setRoot(t, s, &[]string{"a"}, nil)
	if releasePending(t, s) {
		t.Error("an add-only edit marked a release")
	}
	setRoot(t, s, &[]string{}, nil)
	if !releasePending(t, s) || crelOf(t, s) != 1 {
		t.Errorf("after a removal: pending %v, crel %d; want true, 1", releasePending(t, s), crelOf(t, s))
	}
}

// D141: a branch's closed flag reads back as set, false by default
// and on a branch added open; a change of it is a tree edit, moving ctv and
// gen by one, and setting the value a branch already has moves neither. A
// branch may be added closed. The tree (the sentinel -1) is no branch, so it
// is never closed: a patch naming it is fs.ErrNotExist.
func TestCategoryClosedRoundTrip(t *testing.T) {
	s := openT(t, Options{})
	offers := addCat(t, s, TopLevel, "offers")
	if catByID(t, s, offers).Closed {
		t.Fatal("a branch added open reads closed")
	}
	set := func(closed bool) (changed bool, dgen, dctv int64) {
		g0, c0 := catCounters(t, s)
		mustWrite(t, s, func(tx *Tx) (err error) {
			changed, err = tx.UpdateCategory(ctx, offers, CategoryPatch{Closed: &closed})
			return err
		})
		g1, c1 := catCounters(t, s)
		return changed, g1 - g0, c1 - c0
	}
	if ch, dg, dc := set(true); !ch || dg != 1 || dc != 1 {
		t.Errorf("closing: changed %v gen %+d ctv %+d, want true +1 +1", ch, dg, dc)
	}
	if !catByID(t, s, offers).Closed {
		t.Error("closing did not read back")
	}
	if ch, dg, dc := set(true); ch || dg != 0 || dc != 0 {
		t.Errorf("closing a closed branch: changed %v gen %+d ctv %+d, want false 0 0", ch, dg, dc)
	}
	name := "offers"
	g0, c0 := catCounters(t, s)
	mustWrite(t, s, func(tx *Tx) error {
		_, err := tx.UpdateCategory(ctx, offers, CategoryPatch{Name: &name})
		return err
	})
	if g1, c1 := catCounters(t, s); g1 != g0 || c1 != c0 || !catByID(t, s, offers).Closed {
		t.Errorf("a patch without closed: gen %+d ctv %+d, closed %v; want 0 0 and still closed", g1-g0, c1-c0, catByID(t, s, offers).Closed)
	}
	if ch, dg, dc := set(false); !ch || dg != 1 || dc != 1 {
		t.Errorf("opening: changed %v gen %+d ctv %+d, want true +1 +1", ch, dg, dc)
	}
	if catByID(t, s, offers).Closed {
		t.Error("opening did not read back")
	}
	var shut int64
	mustWrite(t, s, func(tx *Tx) (err error) {
		shut, err = tx.AddCategory(ctx, NewCategory{Parent: offers, Name: "shut", Closed: true})
		return err
	})
	if !catByID(t, s, shut).Closed || catByID(t, s, offers).Closed {
		t.Errorf("a branch added closed: shut %v, its parent %v; want true, false", catByID(t, s, shut).Closed, catByID(t, s, offers).Closed)
	}
	closed := true
	err := writeErr(s, func(tx *Tx) error {
		_, err := tx.UpdateCategory(ctx, NoCategory, CategoryPatch{Closed: &closed})
		return err
	})
	if !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("closing the tree: %v, want fs.ErrNotExist", err)
	}
}

// D189: a tier change is a tree edit, as Closed is.
func TestCategoryTierPatchBumpsTree(t *testing.T) {
	s := openT(t, Options{})
	id := addCat(t, s, TopLevel, "a")
	patch := func(v int) {
		mustWrite(t, s, func(tx *Tx) error {
			_, err := tx.UpdateCategory(ctx, id, CategoryPatch{Tier: &v})
			return err
		})
	}
	_, c0 := catCounters(t, s)
	patch(TierMust)
	_, c1 := catCounters(t, s)
	if c1 != c0+1 || listCats(t, s)[0].Tier == nil || *listCats(t, s)[0].Tier != TierMust {
		t.Fatalf("after set: ctv %d->%d tier %v", c0, c1, listCats(t, s)[0].Tier)
	}
	patch(TierMust)
	if _, c := catCounters(t, s); c != c1 {
		t.Errorf("same tier moved ctv to %d", c)
	}
	patch(NoTier)
	_, c2 := catCounters(t, s)
	if c2 != c1+1 || listCats(t, s)[0].Tier != nil {
		t.Errorf("after clear: ctv %d->%d tier %v", c1, c2, listCats(t, s)[0].Tier)
	}
}

func TestAddCategoryWithTier(t *testing.T) {
	s := openT(t, Options{})
	tier := TierMaybe
	mustWrite(t, s, func(tx *Tx) error {
		_, err := tx.AddCategory(ctx, NewCategory{Parent: TopLevel, Name: "a", Tier: &tier})
		return err
	})
	if got := listCats(t, s)[0].Tier; got == nil || *got != TierMaybe {
		t.Errorf("tier = %v", got)
	}
}

func TestEffectiveTierInherits(t *testing.T) {
	s := openT(t, Options{})
	p := addCat(t, s, TopLevel, "p")
	var c int64
	mustWrite(t, s, func(tx *Tx) (err error) {
		c, err = tx.AddCategory(ctx, NewCategory{Parent: p, Name: "c"})
		return err
	})
	setTier := func(id int64, v int) {
		mustWrite(t, s, func(tx *Tx) error {
			_, err := tx.UpdateCategory(ctx, id, CategoryPatch{Tier: &v})
			return err
		})
	}
	if got := EffectiveTier(listCats(t, s), c); got != nil {
		t.Errorf("neither: %d", *got)
	}
	setTier(p, TierMaybe)
	if got := EffectiveTier(listCats(t, s), c); got == nil || *got != TierMaybe {
		t.Errorf("inherited: %v", got)
	}
	setTier(c, TierMust)
	if got := EffectiveTier(listCats(t, s), c); got == nil || *got != TierMust {
		t.Errorf("own: %v", got)
	}
}
