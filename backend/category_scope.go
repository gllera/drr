package main

import (
	"strings"

	"drr/engine"
)

// Category sources (D137): a branch may claim tags and feeds, and an
// article of a claimed source is sorted only within the claiming branch's
// subtree. An article's scope is the branch claiming its feed, else the
// branch claiming its feed's tag (an exact match, as the reader's t: lane
// matches), else none: engine.NoCategory, an article sorted over the whole
// tree as D136 sorts every article. A claim routes a source's articles and
// fences nothing, so an unscoped call still offers the claiming branches.
// sorter.go's header has what a round does with a scope.

// scopeIndex maps the sources a tree's branches claim to those branches.
type scopeIndex struct {
	tags  map[string]int64
	feeds map[int64]int64
}

// newScopeIndex indexes the sources of cats (Categories' read). An empty tag
// is never claimed: an untagged feed's articles are unscoped unless their
// feed is claimed.
func newScopeIndex(cats []engine.Category) scopeIndex {
	x := scopeIndex{tags: map[string]int64{}, feeds: map[int64]int64{}}
	for _, c := range cats {
		for _, tag := range c.Tags {
			if tag != "" {
				x.tags[tag] = c.ID
			}
		}
		for _, f := range c.Feeds {
			x.feeds[f] = c.ID
		}
	}
	return x
}

// of is the scope of an article from src: the branch claiming its feed, else
// the branch claiming its tag, else engine.NoCategory.
func (x scopeIndex) of(src engine.ArticleSource) int64 {
	if b, ok := x.feeds[src.Feed]; ok {
		return b
	}
	if src.Tag == "" {
		return engine.NoCategory
	}
	if b, ok := x.tags[src.Tag]; ok {
		return b
	}
	return engine.NoCategory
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
