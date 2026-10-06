package main

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"slices"

	"drr/engine"
)

// collectExpiryFacts is D6's remedy, run before the write phase: the members
// its expiry will delete — the rows due at now, a subset of those due at the
// phase's own stamp, which D1 only raises — read and decoded with no
// transaction open, so the phase reads none of them under the write lock.
// A failure only costs that speed: the phase reads what the facts lack.
func collectExpiryFacts(ctx context.Context, now int64) engine.ExpiryFacts {
	st, err := openStore(ctx)
	if err == nil {
		var f engine.ExpiryFacts
		if f, err = st.CollectExpiryFacts(ctx, now, engine.ExpireBudget); err == nil {
			return f
		}
	}
	slog.Warn("expiry facts not collected; the write phase reads its members itself", "error", err)
	return engine.ExpiryFacts{}
}

// commitPhase is the locked half of a cycle, inside the session's BEGIN
// IMMEDIATE: it folds the fan-out's results back onto the feeds loaded in
// this transaction (applyFetched's guards), appends the surviving articles'
// prepared members (D1 re-checks the stamp), stamps and evicts the seen pool,
// runs one budgeted expiry pass and flushes every feed's fetch state and
// repoint. Any error rolls the whole phase back (D11); the next cycle retries.
// It requests the one post-COMMIT asset sweep (D47). The own-key gate (D3)
// stats inside this transaction, so no sweep can unlink a key between its
// stat and the COMMIT that references it.
func (o *FetchCmd) commitPhase(ctx context.Context, db *DB, res *fetchResults) error {
	tx := db.Tx()
	stat := func(keys []string) (map[string]int64, []string, error) { return tx.StatAssets(ctx, keys) }
	applied, sizes, err := db.applyFetched(res.fetched, stat)
	if err != nil {
		return err
	}
	// Dateless items keep the lowest ids of the batch: a stable sort by
	// published over the records in fan-out order.
	var items []*Item
	for _, a := range applied {
		items = append(items, a.items...)
	}
	slices.SortStableFunc(items, func(a, b *Item) int { return cmp.Compare(a.Published, b.Published) })
	preps := make([]*engine.Prepared, len(items))
	for i, it := range items {
		if it.prep == nil {
			return fmt.Errorf("article %q of feed %d was not prepared", it.Title, it.Feed.id)
		}
		preps[i] = it.prep
	}

	r, err := tx.Append(ctx, res.stamp, preps, sizes)
	if err != nil {
		return err
	}
	today := r.Stamp / 86400
	for _, a := range applied {
		if err := tx.StampSeen(ctx, a.feed.id, a.stamps, today); err != nil {
			return err
		}
	}
	if err := tx.EvictSeen(ctx, today); err != nil {
		return err
	}
	tx.UseExpiryFacts(res.expiry)
	if _, err := tx.Expire(ctx, r.Stamp, engine.ExpireBudget); err != nil {
		return err
	}
	db.sweep = true
	if err := db.Commit(ctx); err != nil {
		return err
	}

	// Failure counting stays on the SNAPSHOT feeds — the fan-out's outcome is
	// what this cycle did, whether or not every record survived the fold.
	failed := 0
	for _, rec := range res.fetched {
		if rec.feed.FetchError != "" {
			failed++
		}
	}
	if res.progress != nil {
		res.progress.finish()
	}
	slog.Info("fetch complete",
		"new_articles", len(preps),
		"fetched", len(res.fetched)-failed,
		"failed", failed,
	)
	return nil
}
