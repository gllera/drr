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
// rule set/change/rm, dd changes, sweeps and heals — with the SQL-only
// recount after every operation and between batches, and a full Check every
// 50 and at the end.
func TestCountersEqualRecountsUnderRandomOperations(t *testing.T) {
	t.Parallel()
	rng := rand.New(rand.NewPCG(2026, 10)) //nolint:gosec // G404: a fixed seed is the point — the walk must replay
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
			_, err = tx.Append(ctx, now, arts, got)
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
		{"seen", 5, func() error {
			feed := feeds[rng.IntN(len(feeds))]
			return s.Write(ctx, func(tx *Tx) error {
				if err := tx.StampSeen(ctx, feed, []uint32{rng.Uint32(), rng.Uint32()}, now/day); err != nil {
					return err
				}
				return tx.EvictSeen(ctx, now/day)
			})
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
}
