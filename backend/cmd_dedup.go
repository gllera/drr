package main

import (
	"context"
	"fmt"
)

// DedupCmd prints or sets the store-wide default dedup horizon
// (settings "dd", DB.DedupDays) — the fallback for feeds whose own DedupDays is 0.
// A per-feed -1 (feed add/upd --dedup-days -1) disables the pool for that feed;
// the store default has NO off switch, so it must stay >= 0 (0 resets to the
// built-in defaultDedupDays).
type DedupCmd struct {
	Days *int `name:"days" help:"Set the store-wide default dedup horizon in days (0 resets to the built-in default). Omit to print the current default."`
}

func (o *DedupCmd) Run() error {
	if o.Days == nil {
		return withDB(false, func(ctx context.Context, db *DB) error {
			d, err := db.DedupDays(ctx)
			if err != nil {
				return err
			}
			return printJSON(effectiveStoreDedup(d))
		})
	}
	if err := validateStoreDedupDays(*o.Days); err != nil {
		return err
	}
	return withDB(true, func(ctx context.Context, db *DB) error {
		return db.SetDedupDays(ctx, *o.Days)
	})
}

// effectiveStoreDedup resolves the store-wide default dedup horizon: a stored
// value ≤ 0 (unset, or an explicit 0 reset) falls through to the built-in
// defaultDedupDays. Shared by the CLI print, the overview snapshot, and the
// PUT /api/dedup echo so all three report the same effective number.
func effectiveStoreDedup(stored int) int {
	if stored <= 0 {
		return defaultDedupDays
	}
	return stored
}

// maxDedupDays is the ceiling of a dedup horizon in days: the store-wide default's, one
// feed's and the configuration editor's alike (D218, B3).
const maxDedupDays = 36500

// maxExpireDays is the ceiling of a feed's retention in days, 100 years.
const maxExpireDays = 36500

// validateStoreDedupDays bounds the store-wide default to [0, maxDedupDays]. Unlike a
// per-feed override there is no off switch — a per-feed -1 disables the pool,
// the store default cannot. Shared by `drr store dedup --days` and PUT /api/dedup.
func validateStoreDedupDays(d int) error {
	if d < 0 || d > maxDedupDays {
		return fmt.Errorf("store default dedup days must be in [0, %d] (got %d); a per-feed -1 disables the pool, the store default cannot", maxDedupDays, d)
	}
	return nil
}
