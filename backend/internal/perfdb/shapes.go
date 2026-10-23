package perfdb

import (
	"context"
	"maps"
	"slices"
	"sort"

	"drr/engine"
)

// Shapes is spec §8's query mix, derived from a store's own counters, so the
// same harness measures a generated store and a real import
// (DRR_PERF_STORE).
type Shapes struct {
	LargestFeed int    // the feed with the most rows
	BigTag      string // the tag holding the largest feed
	SmallTag    string // the non-empty tag with the fewest rows
	DenseRule   string // the rule with the most hits
	SparseRule  string // the rule with the fewest hits (the caught-up rule)
	// DenseCategory and SparseCategory are the branches holding the most and
	// the fewest (non-empty) articles, -1 when the store has fewer than two.
	DenseCategory  int64
	SparseCategory int64
	DeepID         int64 // 30 % of last_id: a deep anchor
	LastID         int64
	// Queries is the search mix's raw queries (spec §8): "con", "des" and the
	// short-word "de la con"; the scoped "con" runs in SmallTag.
	Queries []string
}

// Missing names the shapes the store could not supply.
func (s Shapes) Missing() []string {
	var out []string
	for name, empty := range map[string]bool{
		"largest feed": s.LastID < 0, "big tag": s.BigTag == "", "small tag": s.SmallTag == "",
		"dense rule": s.DenseRule == "", "sparse rule": s.SparseRule == "", "deep id": s.DeepID <= 0,
		"dense category": s.DenseCategory < 0, "sparse category": s.SparseCategory < 0,
	} {
		if empty {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out
}

// DeriveShapes reads st's state and picks the shapes.
func DeriveShapes(ctx context.Context, st *engine.Store) (Shapes, error) {
	sh := Shapes{Queries: []string{"con", "des", "de la con"}, LastID: -1, DenseCategory: -1, SparseCategory: -1}
	var state engine.State
	if err := st.Read(ctx, func(tx *engine.Tx) (err error) { state, err = tx.State(ctx); return err }); err != nil {
		return sh, err
	}
	sh.LastID = state.LastID
	sh.DeepID = state.LastID * 3 / 10
	tags := map[string]int{}
	best := -1
	for _, f := range state.Feeds {
		if f.Total > best {
			best, sh.LargestFeed = f.Total, f.ID
		}
		if f.Tag != "" {
			tags[f.Tag] += f.Total
		}
	}
	for _, f := range state.Feeds {
		if f.ID == sh.LargestFeed {
			sh.BigTag = f.Tag
		}
	}
	small := -1
	for _, tag := range slices.Sorted(maps.Keys(tags)) {
		if n := tags[tag]; n > 0 && (small < 0 || n < small) {
			small, sh.SmallTag = n, tag
		}
	}
	rules := append([]engine.WatchRule{}, state.Watch...)
	sort.SliceStable(rules, func(i, j int) bool { return rules[i].Total > rules[j].Total })
	if len(rules) > 0 && rules[0].Total > 0 {
		sh.DenseRule = rules[0].Name
	}
	if n := len(rules); n > 1 && rules[n-1].Total > 0 {
		sh.SparseRule = rules[n-1].Name
	}
	cats := slices.DeleteFunc(slices.Clone(state.Categories), func(c engine.Category) bool { return c.Total == 0 })
	sort.SliceStable(cats, func(i, j int) bool { return cats[i].Total > cats[j].Total })
	if len(cats) > 1 {
		sh.DenseCategory, sh.SparseCategory = cats[0].ID, cats[len(cats)-1].ID
	}
	return sh, nil
}
