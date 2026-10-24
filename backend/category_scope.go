package main

import (
	"slices"

	"drr/engine"
)

// Category sources (D137): a branch may claim tags and feeds, and an
// article of a claimed source is sorted only within the claiming branch's
// subtree. Categorizing is opt-in (D138): the tree itself claims tags
// and feeds too (the sources of the sentinel engine.NoCategory), whose
// articles are sorted over the whole tree, D136's call, and an article no
// source claims is never sorted. An article's scope is the holder of its
// feed's claim, else the holder of its feed's tag's claim (an exact match,
// as the reader's t: lane matches), else none; a source has one holder, the
// tree or one branch, so a feed claim beats a tag claim whichever holds each.
// A claim routes a source's articles and fences nothing, so a call over the
// whole tree still offers the claiming branches, unless a branch is closed
// (D141): a closed branch's subtree is offered only to calls whose
// scope is the branch or inside it (callableTree), so no other source's
// article can land there. sorter.go's header has what a round does with a
// scope.

// scopeIndex maps each claimed source to its holder: a branch, or
// engine.NoCategory for the tree's own.
type scopeIndex struct {
	tags  map[string]int64
	feeds map[int64]int64
}

// newScopeIndex indexes the sources of cats (Categories' read) and the
// tree's own, rootTags and rootFeeds (RootSources' read), read in one
// session. An empty tag is never claimed, by a branch or by the tree: an
// untagged feed's articles are claimed only through their feed.
func newScopeIndex(cats []engine.Category, rootTags []string, rootFeeds []int64) scopeIndex {
	x := scopeIndex{tags: map[string]int64{}, feeds: map[int64]int64{}}
	claim := func(holder int64, tags []string, feeds []int64) {
		for _, tag := range tags {
			if tag != "" {
				x.tags[tag] = holder
			}
		}
		for _, f := range feeds {
			x.feeds[f] = holder
		}
	}
	claim(engine.NoCategory, rootTags, rootFeeds)
	for _, c := range cats {
		claim(c.ID, c.Tags, c.Feeds)
	}
	return x
}

// of is the scope of an article from src: the holder of its feed's claim,
// else of its tag's, a branch or engine.NoCategory (the whole tree). ok is
// false when no source claims it: the article is not sorted at all, and
// scope means nothing then (D138).
func (x scopeIndex) of(src engine.ArticleSource) (scope int64, ok bool) {
	if b, ok := x.feeds[src.Feed]; ok {
		return b, true
	}
	if src.Tag == "" {
		return engine.NoCategory, false
	}
	if b, ok := x.tags[src.Tag]; ok {
		return b, true
	}
	return engine.NoCategory, false
}

// subtree is what a call scoped to the branch scope offers: its live
// descendants with their full paths, in tree's depth-first order, the scope
// itself excluded; none for a leaf or a branch tree does not hold. anc is
// engine.CategoryAncestors of the branches tree was read from: a descendant
// is a branch whose ancestors hold the scope.
func subtree(tree []treePath, anc map[int64][]int64, scope int64) []treePath {
	var out []treePath
	for _, t := range tree {
		if t.ID != scope && slices.Contains(anc[t.ID], scope) {
			out = append(out, t)
		}
	}
	return out
}

// scopeBranch is the branch scope as tree holds it.
func scopeBranch(tree []treePath, scope int64) (treePath, bool) {
	for _, t := range tree {
		if t.ID == scope {
			return t, true
		}
	}
	return treePath{}, false
}

// treeShape is what callableTree needs of cats (Categories' read) besides
// its paths: the closed branches, and each branch with its live ancestors
// (engine.CategoryAncestors: the branch first, the top-level one last).
func treeShape(cats []engine.Category) (closed map[int64]bool, anc map[int64][]int64) {
	closed = map[int64]bool{}
	for _, c := range cats {
		if c.Closed {
			closed[c.ID] = true
		}
	}
	return closed, engine.CategoryAncestors(cats)
}

// callableTree is the tree a call of scope may see (D141), in tree's
// depth-first order: for the whole tree's call (engine.NoCategory) the tree
// less every closed branch's subtree; for a branch's, its subtree (subtree,
// the scope itself excluded) less the subtree of every closed branch C,
// unless the scope is C or one of C's descendants. So a closed branch is
// offered only to its own sources' articles and those of the branches inside
// it, a closed descendant is hidden from an ancestor's scope, and a scope
// inside a closed branch still sees its own subtree. closed and anc are
// treeShape's, read with tree; nil closed is a tree with none closed. A
// round judges leaf placement on the result: an empty one has no call.
func callableTree(tree []treePath, closed map[int64]bool, anc map[int64][]int64, scope int64) []treePath {
	cands := tree
	if scope != engine.NoCategory {
		cands = subtree(tree, anc, scope)
	}
	if len(closed) == 0 {
		return cands
	}
	// within is the scope and its ancestors: a closed one among them is the
	// scope's own fence, which keeps no branch of the scope's subtree out.
	var within []int64
	if scope != engine.NoCategory {
		within = anc[scope]
	}
	fence := func(id int64) bool { return closed[id] && !slices.Contains(within, id) }
	var out []treePath
	for _, t := range cands {
		if !slices.ContainsFunc(anc[t.ID], fence) {
			out = append(out, t)
		}
	}
	return out
}
