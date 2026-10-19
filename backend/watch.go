package main

import (
	"context"
	"time"

	"drr/engine"
)

// The watch-rule half of the store session: the watch_rules table (spec
// §3.4, apply-forward).

// WatchRules lists the store's watch rules, sorted by name, with since (the
// unix time the rule was set) and its hit counters.
func (db *DB) WatchRules(ctx context.Context) ([]engine.WatchRule, error) {
	return db.Tx().WatchRules(ctx)
}

// Watchlist reads the store's rules compiled, as the fetch cycle's snapshot
// copies them: what each feed's articles are pre-matched against before its
// write session (D77).
func (db *DB) Watchlist(ctx context.Context) (*engine.Watchlist, error) {
	return db.Tx().Watchlist(ctx)
}

// SetWatchRule sets one validated rule, stamping since = now when it is new
// or its spec changed, and reports whether anything changed (an identical
// spec is a no-op). The session commits when its function returns nil.
func (db *DB) SetWatchRule(ctx context.Context, name, spec string) (bool, error) {
	return db.Tx().SetWatchRule(ctx, name, spec, time.Now().UTC().Unix())
}

// DeleteWatchRule removes a rule and its hits; an unknown name is
// fs.ErrNotExist. The session commits when its function returns nil.
func (db *DB) DeleteWatchRule(ctx context.Context, name string) error {
	return db.Tx().DeleteWatchRule(ctx, name)
}
