package main

import (
	"strings"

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
// whole tree still offers the claiming branches. sorter.go's header has what
// a round does with a scope.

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
// itself excluded; none for a leaf or a branch tree does not hold. A
// branch's name holds no "/" (validateCategoryName), so the descendants are
// exactly the paths under the scope's path and a "/".
func subtree(tree []treePath, scope int64) []treePath {
	p, ok := scopeBranch(tree, scope)
	if !ok {
		return nil
	}
	var out []treePath
	for _, t := range tree {
		if strings.HasPrefix(t.Path, p.Path+"/") {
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
