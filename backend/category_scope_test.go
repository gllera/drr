package main

// The scope index and the subtree a scoped call offers (D137): an
// article's scope is the holder of its feed's claim, else the holder of its
// feed's tag's, else none; the holder is a branch or, since categorizing is
// opt-in (D138), the tree itself, whose articles are sorted over the
// whole tree, and an article claimed nowhere has no scope at all. A scoped
// call chooses among the scope's live descendants only.

import (
	"reflect"
	"testing"

	"drr/engine"
)

// D137: a feed claim beats a tag claim, a tag matches exactly, and an
// empty tag (an untagged feed) is never claimed, even by a branch whose tag
// list holds one. An article no source claims has no scope (D138).
func TestScopeIndexFeedBeatsTag(t *testing.T) {
	const a, b, c int64 = 0, 1, 2
	x := newScopeIndex([]engine.Category{
		{ID: a, Parent: engine.TopLevel, Name: "a", Tags: []string{"ofertas"}, Feeds: []int64{}},
		{ID: b, Parent: a, Name: "b", Tags: []string{}, Feeds: []int64{5}},
		{ID: c, Parent: engine.TopLevel, Name: "c", Tags: []string{""}, Feeds: []int64{}},
	}, nil, nil)
	for _, tc := range []struct {
		src  engine.ArticleSource
		want int64
		ok   bool
	}{
		{engine.ArticleSource{Feed: 5, Tag: "ofertas"}, b, true},
		{engine.ArticleSource{Feed: 5, Tag: ""}, b, true},
		{engine.ArticleSource{Feed: 6, Tag: "ofertas"}, a, true},
		{engine.ArticleSource{Feed: 7, Tag: ""}, 0, false},
		{engine.ArticleSource{Feed: 8, Tag: "ofertas/x"}, 0, false},
		{engine.ArticleSource{Feed: 8, Tag: "ofert"}, 0, false},
	} {
		got, ok := x.of(tc.src)
		if ok != tc.ok || (ok && got != tc.want) {
			t.Errorf("of(%+v) = %d, %v; want %d, %v", tc.src, got, ok, tc.want, tc.ok)
		}
	}
	// Feed 0 is a feed like any other (D5).
	x = newScopeIndex([]engine.Category{{ID: a, Parent: engine.TopLevel, Name: "a", Tags: []string{}, Feeds: []int64{0}}}, nil, nil)
	if got, ok := x.of(engine.ArticleSource{Feed: 0}); !ok || got != a {
		t.Errorf("of(feed 0) = %d, %v; want %d", got, ok, a)
	}
	if got, ok := newScopeIndex(nil, nil, nil).of(engine.ArticleSource{Feed: 0, Tag: "ofertas"}); ok {
		t.Errorf("an empty tree's index = %d, want no scope: nothing claims anything", got)
	}
}

// D138: the tree's own sources scope their articles to the whole
// tree (engine.NoCategory, with ok), under the same rules as a branch's: a
// feed claim beats a tag claim whichever holds each, so a branch's feed claim
// beats the tree's tag claim and the tree's feed claim beats a branch's tag
// claim; an empty tag is never claimed, the tree's list included.
func TestScopeIndexTreeClaims(t *testing.T) {
	const tooling, deals int64 = 0, 1
	x := newScopeIndex([]engine.Category{
		{ID: tooling, Parent: engine.TopLevel, Name: "tooling", Tags: []string{}, Feeds: []int64{3}},
		{ID: deals, Parent: engine.TopLevel, Name: "deals", Tags: []string{"ofertas"}, Feeds: []int64{}},
	}, []string{"english", ""}, []int64{0, 4})
	for _, tc := range []struct {
		src  engine.ArticleSource
		want int64
		ok   bool
	}{
		{engine.ArticleSource{Feed: 0, Tag: ""}, engine.NoCategory, true},        // the tree's feed (id 0, D5)
		{engine.ArticleSource{Feed: 9, Tag: "english"}, engine.NoCategory, true}, // the tree's tag
		{engine.ArticleSource{Feed: 3, Tag: "english"}, tooling, true},           // a branch's feed beats the tree's tag
		{engine.ArticleSource{Feed: 4, Tag: "ofertas"}, engine.NoCategory, true}, // the tree's feed beats a branch's tag
		{engine.ArticleSource{Feed: 5, Tag: "ofertas"}, deals, true},             // a branch's tag
		{engine.ArticleSource{Feed: 6, Tag: ""}, 0, false},                       // untagged and unclaimed
		{engine.ArticleSource{Feed: 7, Tag: "englis"}, 0, false},                 // tags match exactly
	} {
		got, ok := x.of(tc.src)
		if ok != tc.ok || (ok && got != tc.want) {
			t.Errorf("of(%+v) = %d, %v; want %d, %v", tc.src, got, ok, tc.want, tc.ok)
		}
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

// D141: a closed branch's subtree is in a call's tree only when the
// call's scope is that branch or inside it. The whole tree's call drops every
// closed subtree; a scoped call drops the closed subtrees inside its own,
// unless the scope sits in that closed branch; leaf placement is judged on
// what is left, so a scope whose children are all closed has none.
func TestCallableTree(t *testing.T) {
	const offers, clothes, tech, ai int64 = 0, 1, 2, 3
	cats := []engine.Category{
		{ID: offers, Parent: engine.TopLevel, Name: "offers", Closed: true},
		{ID: clothes, Parent: offers, Name: "clothes"},
		{ID: tech, Parent: engine.TopLevel, Name: "tech"},
		{ID: ai, Parent: tech, Name: "ai", Closed: true},
	}
	tree := treePaths(cats)
	closed := map[int64]bool{offers: true, ai: true}
	parents := map[int64]int64{offers: engine.TopLevel, clothes: offers, tech: engine.TopLevel, ai: tech}
	paths := func(ts []treePath) []string {
		out := []string{}
		for _, t := range ts {
			out = append(out, t.Path)
		}
		return out
	}
	for _, tc := range []struct {
		name  string
		scope int64
		want  []string
	}{
		{"the whole tree", engine.NoCategory, []string{"tech"}},
		{"offers", offers, []string{"offers/clothes"}},
		{"offers/clothes", clothes, []string{}},
		{"tech", tech, []string{}},
		{"tech/ai", ai, []string{}},
	} {
		if got := paths(callableTree(tree, closed, parents, tc.scope)); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("callableTree(%s) = %q, want %q", tc.name, got, tc.want)
		}
	}
	// Nothing closed: the whole tree, and a scope's subtree as it is.
	if got := callableTree(tree, nil, parents, engine.NoCategory); !reflect.DeepEqual(got, tree) {
		t.Errorf("callableTree(whole, none closed) = %+v, want the tree", got)
	}
	if got := callableTree(tree, nil, parents, tech); !reflect.DeepEqual(got, subtree(tree, tech)) {
		t.Errorf("callableTree(tech, none closed) = %+v, want its subtree", got)
	}
}
