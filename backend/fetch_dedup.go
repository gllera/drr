package main

import (
	"context"
	"log/slog"

	"drr/engine"
)

// recordDedup is a feed session's half of the cross-feed dedup
// (D184): after the Append that gave items their ids (ids, in
// items' order, at stamp), it writes a dedup row for every item whose #ai
// card had a dedup key, in the articles' own COMMIT, and the engine stores
// read each one another feed already stored within engine.DedupWindow and
// its own feed did not (a feed's repost stays unread). It returns those
// copies, for logCopies once the session committed.
func recordDedup(ctx context.Context, tx *engine.Tx, feed int, stamp int64, items []*Item, ids []int64) ([]engine.DedupCopy, error) {
	var keys []engine.DedupKey
	for i, it := range items {
		if it.dedupKey != nil {
			keys = append(keys, engine.DedupKey{ID: ids[i], Hash: *it.dedupKey})
		}
	}
	if len(keys) == 0 {
		return nil, nil
	}
	return tx.RecordDedupKeys(ctx, feed, stamp, keys)
}

// logCopies says, once per article, that a committed session stored a copy
// read: the feed, the article and the first copy's id.
func logCopies(feed *Feed, copies []engine.DedupCopy) {
	for _, c := range copies {
		slog.Info("deal another feed already stored; stored read", "feed", feed, "article", c.ID, "earlier", c.Earlier)
	}
}
