package main

// The scope index and the subtree a scoped call offers (D137): an
// article's scope is the branch claiming its feed, else the branch claiming
// its feed's tag, else none; a scoped call chooses among the scope's live
// descendants only.

import (
	"reflect"
	"testing"

	"drr/engine"
)

// D137: a feed claim beats a tag claim, a tag matches exactly, and an
// empty tag (an untagged feed) is never claimed, even by a branch whose tag
// list holds one.
func TestScopeIndexFeedBeatsTag(t *testing.T) {
	const a, b, c int64 = 0, 1, 2
	x := newScopeIndex([]engine.Category{
		{ID: a, Parent: engine.TopLevel, Name: "a", Tags: []string{"ofertas"}, Feeds: []int64{}},
		{ID: b, Parent: a, Name: "b", Tags: []string{}, Feeds: []int64{5}},
		{ID: c, Parent: engine.TopLevel, Name: "c", Tags: []string{""}, Feeds: []int64{}},
	})
	for _, tc := range []struct {
		src  engine.ArticleSource
		want int64
	}{
		{engine.ArticleSource{Feed: 5, Tag: "ofertas"}, b},
		{engine.ArticleSource{Feed: 5, Tag: ""}, b},
		{engine.ArticleSource{Feed: 6, Tag: "ofertas"}, a},
		{engine.ArticleSource{Feed: 7, Tag: ""}, engine.NoCategory},
		{engine.ArticleSource{Feed: 8, Tag: "ofertas/x"}, engine.NoCategory},
		{engine.ArticleSource{Feed: 8, Tag: "ofert"}, engine.NoCategory},
	} {
		if got := x.of(tc.src); got != tc.want {
			t.Errorf("of(%+v) = %d, want %d", tc.src, got, tc.want)
		}
	}
	// Feed 0 is a feed like any other (D5).
	x = newScopeIndex([]engine.Category{{ID: a, Parent: engine.TopLevel, Name: "a", Tags: []string{}, Feeds: []int64{0}}})
	if got := x.of(engine.ArticleSource{Feed: 0}); got != a {
		t.Errorf("of(feed 0) = %d, want %d", got, a)
	}
	if got := newScopeIndex(nil).of(engine.ArticleSource{Feed: 0, Tag: "ofertas"}); got != engine.NoCategory {
		t.Errorf("an empty tree's index = %d, want NoCategory", got)
	}
}

// D137: a scope's subtree is its live descendants with their full
// paths, in the tree's depth-first order, the scope itself excluded; a
// branch whose name only starts like the scope's is not under it.
func TestSubtreeIsDescendantsOnly(t *testing.T) {
	tree := treePaths([]engine.Category{
		{ID: 0, Parent: engine.TopLevel, Name: "deals", Description: "offers"},
		{ID: 1, Parent: 0, Name: "clothes", Description: "to wear"},
		{ID: 2, Parent: 1, Name: "shoes"},
		{ID: 3, Parent: engine.TopLevel, Name: "tech"},
		{ID: 4, Parent: 3, Name: "deals"},
		{ID: 5, Parent: engine.TopLevel, Name: "dealsx"},
		{ID: 6, Parent: 5, Name: "more"},
	})
	want := []treePath{{1, "deals/clothes", "to wear"}, {2, "deals/clothes/shoes", ""}}
	if got := subtree(tree, 0); !reflect.DeepEqual(got, want) {
		t.Fatalf("subtree(deals) = %+v, want %+v", got, want)
	}
	if got := subtree(tree, 1); !reflect.DeepEqual(got, want[1:]) {
		t.Fatalf("subtree(deals/clothes) = %+v, want %+v", got, want[1:])
	}
	for _, leaf := range []int64{2, 4, 6} {
		if got := subtree(tree, leaf); len(got) != 0 {
			t.Fatalf("subtree(%d) = %+v, want none: a leaf has no descendants", leaf, got)
		}
	}
	if got := subtree(tree, 99); len(got) != 0 {
		t.Fatalf("subtree of an unknown branch = %+v, want none", got)
	}
}
