package engine

import (
	"errors"
	"fmt"
	"io/fs"
	"math/rand/v2"
	"strings"
	"testing"
)

// TestCountersEqualRecountsUnderRandomOperations is spec §8's "counters equal
// recomputed counts after every operation": a seeded walk of 500 random
// operations — appends with shared, own and feed-supplied assets, expiry with
// small budgets, marks, saves and unsaves, feed additions, feed deletions in
// small budgeted batches with appends to the feed between them (D77), watch
// rule set/change/rm, dd changes, dedup keys recorded with half the appends
// (marking other feeds' recent copies read) and pruned (D184),
// sweeps and heals, sort verdicts and misses
// over a small category tree with re-descriptions that move its version, and
// budgeted branch deletions with sorts, expiry and marks between their
// batches (D136), the appended articles of every tier and unscored, and
// sort verdicts with a model's tier or none under a branch with a fixed tier
// that its child inherits (D189) — with the SQL-only recount after every operation
// and between batches, and a full Check every 50 and at the end.
func TestCountersEqualRecountsUnderRandomOperations(t *testing.T) {
	t.Parallel()
	rng := rand.New(rand.NewPCG(2026, 10)) //nolint:gosec // G404: a fixed seed is the point — the walk must replay
	// Each appended article's tier, unscored or 0..3 (D189), comes
	// from a source of its own, so the walk's operations are those of the
	// same seed before tiers.
	tiers := rand.New(rand.NewPCG(2026, 14)) //nolint:gosec // G404: as rng
	s := openT(t, Options{})
	now := int64(20_000) * day
	var feeds []int
	addRandomFeed := func() {
		n := len(feeds)
		feeds = append(feeds, addFeed(t, s, fmt.Sprintf("https://p.example/%d-%d", n, rng.IntN(1000)), func(f *NewFeed) {
			f.ExpireDays = rng.IntN(3) // 0 = keep forever
		}))
	}
	for range 3 {
		addRandomFeed()
	}
	keys := make([]string, 8)
	for i := range keys {
		keys[i] = assetKey(100 + i)
	}
	words := []string{"alpha", "beta", "gamma", "news", "go", "release", "", "Ünïcödé"}
	specs := []string{"title=/alpha/i", "title=/news|go/i", "any=/beta/", "lang=en"}
	liveIDs := func() []int64 { return ids(t, s) }
	// A small tree, a, a/b, a/b/c, d, d/e: node i's parent is an earlier
	// node, and branches[i] is its live id. A deleted subtree is added back
	// under fresh ids, so the walk always has a whole tree to sort into.
	tree := []struct {
		parent int
		name   string
	}{{-1, "a"}, {0, "b"}, {1, "c"}, {-1, "d"}, {3, "e"}}
	branches := make([]int64, len(tree))
	addBranches := func(from int, in func(i int) bool) error {
		return s.Write(ctx, func(tx *Tx) error {
			for i := from; i < len(tree); i++ {
				if !in(i) {
					continue
				}
				parent := TopLevel
				if p := tree[i].parent; p >= 0 {
					parent = branches[p]
				}
				// d holds a fixed tier, which e inherits (D189).
				var fixed *int
				if tree[i].name == "d" {
					fixed = tierOf(TierMaybe)
				}
				id, err := tx.AddCategory(ctx, NewCategory{Parent: parent, Name: tree[i].name, Tier: fixed})
				if err != nil {
					return err
				}
				branches[i] = id
			}
			return nil
		})
	}
	if err := addBranches(0, func(int) bool { return true }); err != nil {
		t.Fatal(err)
	}
	// inSubtree reports whether node i is node root or below it.
	inSubtree := func(root, i int) bool {
		for ; i >= 0; i = tree[i].parent {
			if i == root {
				return true
			}
		}
		return false
	}
	deletedBranches := 0
	// pickBranches is a verdict's answer: none (the sentinel), some live
	// branches, sometimes an unknown id.
	pickBranches := func() []int64 {
		var out []int64
		for range rng.IntN(3) {
			out = append(out, branches[rng.IntN(len(branches))])
		}
		if rng.IntN(8) == 0 {
			out = append(out, 4242)
		}
		return out
	}
	// pickLive is a random handful of live ids, sometimes with one that has no
	// article (deleted between a round's read and its write).
	pickLive := func() []int64 {
		live := liveIDs()
		var out []int64
		for range min(len(live), 1+rng.IntN(4)) {
			out = append(out, live[rng.IntN(len(live))])
		}
		if rng.IntN(4) == 0 {
			out = append(out, 999_999)
		}
		return out
	}

	dedupCopies := 0 // the articles RecordDedupKeys stored read
	// appendTo is one fetch session's append to feed.
	appendTo := func(feed int) error {
		now += rng.N(int64(3)) * day / 2 // sometimes the same second (D43)
		var arts []*Prepared
		sizes := map[string]int64{}
		for range 1 + rng.IntN(3) {
			var content strings.Builder
			for range rng.IntN(3) {
				k := keys[rng.IntN(len(keys))]
				content.WriteString(`<img src="` + k + `">`)
				if rng.IntN(2) == 0 { // this record's own upload: on disk, stat'd
					writeAsset(t, s, k, make([]byte, 10+rng.IntN(90)))
					sizes[k] = -1
				}
			}
			ad := ArticleData{FeedID: feed, FetchedAt: now, Title: words[rng.IntN(len(words))] + " " + words[rng.IntN(len(words))],
				Content: content.String()}
			if rng.IntN(2) == 0 {
				ad.Lang = "en"
			}
			p, err := Prepare(ad, nil)
			if err != nil {
				return err
			}
			if v := tiers.IntN(TierMust + 2); v <= TierMust {
				p.Tier = tierOf(v)
			}
			arts = append(arts, p)
		}
		return s.Write(ctx, func(tx *Tx) error {
			own := make([]string, 0, len(sizes))
			for k := range sizes {
				own = append(own, k)
			}
			got, _, err := tx.StatAssets(ctx, own)
			if err != nil {
				return err
			}
			r, err := tx.Append(ctx, now, arts, got)
			if err != nil || rng.IntN(2) == 0 {
				return err
			}
			// A deal feed's session: dedup keys from a small set, so other
			// feeds' recent copies are marked read in it (D184).
			keys := make([]DedupKey, len(r.IDs))
			for i, id := range r.IDs {
				keys[i] = DedupKey{ID: id, Hash: int64(rng.IntN(4))}
			}
			copies, err := tx.RecordDedupKeys(ctx, feed, r.Stamp, keys)
			dedupCopies += len(copies)
			return err
		})
	}

	// applyRandomSorts is one sorting batch's verdicts over a handful of live
	// ids, one time in ten answered for an older tree.
	applyRandomSorts := func() error {
		var vs []SortVerdict
		for _, id := range pickLive() {
			v := SortVerdict{ID: id, Categories: pickBranches()}
			if t := tiers.IntN(TierMust + 2); t <= TierMust {
				v.Tier = tierOf(t) // the model's; else none, as with no profile
			}
			vs = append(vs, v)
		}
		return s.Write(ctx, func(tx *Tx) error {
			tv, err := tx.CategoryTreeVersion(ctx)
			if err != nil {
				return err
			}
			if rng.IntN(10) == 0 {
				tv-- // a round that answered for an older tree
			}
			_, _, err = tx.ApplySorts(ctx, tv, vs)
			return err
		})
	}

	ops := []struct {
		name   string
		weight int
		run    func() error
	}{
		{"append", 30, func() error { return appendTo(feeds[rng.IntN(len(feeds))]) }},
		{"expire", 10, func() error {
			now += day
			return s.Write(ctx, func(tx *Tx) error { _, err := tx.Expire(ctx, now, 1+rng.IntN(5)); return err })
		}},
		{"mark", 15, func() error {
			live := liveIDs()
			var pick []int64
			for _, id := range live {
				if rng.IntN(3) == 0 {
					pick = append(pick, id)
				}
			}
			pick = append(pick, 999_999) // an unknown id is ignored
			return s.Write(ctx, func(tx *Tx) error { _, err := tx.MarkRead(ctx, pick, rng.IntN(2) == 0); return err })
		}},
		{"save", 8, func() error {
			live := liveIDs()
			if len(live) == 0 {
				return nil
			}
			id := live[rng.IntN(len(live))]
			return s.Write(ctx, func(tx *Tx) error { _, _, err := tx.SetSaved(ctx, id, rng.IntN(3) > 0); return err })
		}},
		{"add feed", 3, func() error { addRandomFeed(); return nil }},
		{"delete feed", 2, func() error {
			if len(feeds) < 2 {
				return nil
			}
			i := rng.IntN(len(feeds))
			id := feeds[i]
			budget := 2 + rng.IntN(4)
			for {
				var b FeedBatch
				if err := s.Write(ctx, func(tx *Tx) (err error) { b, err = tx.DeleteFeedBatch(ctx, id, budget); return err }); err != nil {
					return err
				}
				if b.Done {
					break
				}
				if bad := recountSQL(t, s); len(bad) > 0 {
					return fmt.Errorf("between batches: counters drifted:\n%s", strings.Join(bad, "\n"))
				}
				if rng.IntN(3) == 0 { // a fetch's session lands between two batches
					if err := appendTo(id); err != nil {
						return err
					}
				}
			}
			feeds = append(feeds[:i], feeds[i+1:]...)
			return nil
		}},
		{"watch set", 4, func() error {
			name := fmt.Sprintf("r%d", rng.IntN(3))
			return s.Write(ctx, func(tx *Tx) error {
				_, err := tx.SetWatchRule(ctx, name, specs[rng.IntN(len(specs))], now)
				return err
			})
		}},
		{"watch rm", 2, func() error {
			name := fmt.Sprintf("r%d", rng.IntN(3))
			return s.Write(ctx, func(tx *Tx) error {
				if err := tx.DeleteWatchRule(ctx, name); err != nil && !errors.Is(err, fs.ErrNotExist) {
					return err
				}
				return nil
			})
		}},
		{"dd", 2, func() error { return s.Write(ctx, func(tx *Tx) error { return tx.SetDedupDays(ctx, rng.IntN(5)) }) }},
		{"prune dedup keys", 3, func() error {
			return s.Write(ctx, func(tx *Tx) error { _, err := tx.PruneDedupKeys(ctx, now, 1+rng.IntN(5)); return err })
		}},
		{"seen", 5, func() error {
			feed := feeds[rng.IntN(len(feeds))]
			return s.Write(ctx, func(tx *Tx) error {
				if err := tx.StampSeen(ctx, feed, []uint32{rng.Uint32(), rng.Uint32()}, now/day); err != nil {
					return err
				}
				return tx.EvictSeen(ctx, now/day)
			})
		}},
		{"apply sorts", 10, applyRandomSorts},
		{"record misses", 6, func() error {
			// Sometimes the same ids miss SortMissLimit rounds in a row, so
			// some turn unsortable before a tree change (each branch
			// deletion and re-add moves ctv) restarts their count.
			ids, rounds := pickLive(), 1
			if rng.IntN(3) == 0 {
				rounds = SortMissLimit
			}
			for range rounds {
				if err := s.Write(ctx, func(tx *Tx) error {
					tv, err := tx.CategoryTreeVersion(ctx)
					if err != nil {
						return err
					}
					if rng.IntN(10) == 0 {
						tv-- // misses answered for an older tree
					}
					_, _, _, err = tx.RecordMisses(ctx, tv, ids, nil, nil)
					return err
				}); err != nil {
					return err
				}
			}
			return nil
		}},
		{"tree edit", 2, func() error {
			desc := fmt.Sprintf("d%d", rng.IntN(1000))
			return s.Write(ctx, func(tx *Tx) error {
				_, err := tx.UpdateCategory(ctx, branches[rng.IntN(len(branches))], CategoryPatch{Description: &desc})
				return err
			})
		}},
		{"delete category batch", 2, func() error {
			// A branch's budgeted deletion (D136), the recount
			// between its batches, and sometimes a sorting batch, an expiry
			// or a mark landing between two of them; then its subtree is
			// added back.
			root := rng.IntN(len(tree))
			id, budget := branches[root], 1+rng.IntN(4)
			for {
				var b CategoryBatch
				if err := s.Write(ctx, func(tx *Tx) (err error) { b, err = tx.DeleteCategoryBatch(ctx, id, budget); return err }); err != nil {
					return err
				}
				if b.Done {
					break
				}
				if bad := recountSQL(t, s); len(bad) > 0 {
					return fmt.Errorf("between batches: counters drifted:\n%s", strings.Join(bad, "\n"))
				}
				switch rng.IntN(6) {
				case 0:
					if err := applyRandomSorts(); err != nil {
						return err
					}
				case 1:
					now += day
					if err := s.Write(ctx, func(tx *Tx) error { _, err := tx.Expire(ctx, now, 1+rng.IntN(5)); return err }); err != nil {
						return err
					}
				case 2:
					if err := s.Write(ctx, func(tx *Tx) error { _, err := tx.MarkRead(ctx, pickLive(), rng.IntN(2) == 0); return err }); err != nil {
						return err
					}
				}
			}
			deletedBranches++
			return addBranches(root, func(i int) bool { return inSubtree(root, i) })
		}},
		{"sweep", 5, func() error { _, err := s.SweepAssets(ctx); return err }},
		{"heal", 3, func() error {
			k := keys[rng.IntN(len(keys))]
			return s.Write(ctx, func(tx *Tx) error { _, err := tx.SetAssetSize(ctx, k, rng.N(int64(500))); return err })
		}},
	}
	weightSum := 0
	for _, op := range ops {
		weightSum += op.weight
	}
	for i := range 500 {
		roll := rng.IntN(weightSum)
		for _, op := range ops {
			if roll -= op.weight; roll < 0 {
				if err := op.run(); err != nil {
					t.Fatalf("op %d (%s): %v", i, op.name, err)
				}
				if bad := recountSQL(t, s); len(bad) > 0 {
					t.Fatalf("op %d (%s): counters drifted:\n%s", i, op.name, strings.Join(bad, "\n"))
				}
				break
			}
		}
		if i%50 == 49 {
			if r := checkOf(t, s); !r.OK() {
				t.Fatalf("after op %d: check errors %q", i, r.Errors)
			}
		}
	}
	if r := checkOf(t, s); !r.OK() {
		t.Fatalf("final check errors %q", r.Errors)
	}
	if n := len(liveIDs()); n == 0 {
		t.Error("the walk ended with no articles: it no longer exercises much")
	}
	if deletedBranches == 0 {
		t.Error("the walk deleted no category: it no longer exercises the budgeted deletion")
	}
	if dedupCopies == 0 {
		t.Error("the walk stored no dedup copy read: it no longer exercises the mark at insert")
	}
	for q, what := range map[string]string{
		`SELECT count(*) FROM category_hits WHERE category >= 0`: "branch hits",
		`SELECT count(*) FROM category_hits WHERE category = -1`: "sentinel hits",
		`SELECT count(*) FROM category_sorts WHERE state = 2`:    "unsortable rows",
	} {
		if queryInt(t, s, q) == 0 {
			t.Errorf("the walk ended with no %s: it no longer exercises the sorting writes", what)
		}
	}
}
