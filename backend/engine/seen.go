package engine

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
)

// Dedup pool constants (srr seen.go, unchanged semantics).
const (
	// DefaultDedupDays is the horizon when neither the feed nor the store sets
	// one.
	DefaultDedupDays = 30
	// SeenFeedCap bounds one feed's retained seen rows: a feed over the cap
	// keeps its newest SeenFeedCap by day (ties by hash ascending).
	SeenFeedCap = 4096
	// DedupDisabled is the per-feed dd that turns the pool off for that feed;
	// EffectiveDedupDays returns it, and eviction drops the feed's rows.
	DedupDisabled = -1
)

// EffectiveDedupDays resolves a feed's dedup horizon in days: DedupDisabled
// when the feed opts out (feedDD == -1), the feed's own value when positive,
// else the store default when positive, else DefaultDedupDays. (srr's
// (*Feed).dedupDays, moved.)
func EffectiveDedupDays(feedDD, storeDD int) int {
	switch {
	case feedDD == DedupDisabled:
		return DedupDisabled
	case feedDD > 0:
		return feedDD
	case storeDD > 0:
		return storeDD
	default:
		return DefaultDedupDays
	}
}

// jsonInts encodes ids as a JSON array for json_each, "[]" when empty (never
// "null", which json_each would read as one NULL value).
func jsonInts[T int | int64](ids []T) string {
	if len(ids) == 0 {
		return "[]"
	}
	b, _ := json.Marshal(ids) // ints always marshal
	return string(b)
}

// LoadSeen calls fn for every seen row of the given feeds: the fan-out's
// dedup snapshot, copied in a read transaction that ends before any network
// I/O (spec §2.3).
func (t *Tx) LoadSeen(ctx context.Context, feedIDs []int, fn func(feedID int, h uint32, day int64)) error {
	rows, err := t.tx.QueryContext(ctx,
		`SELECT feed_id, hash, day FROM seen WHERE feed_id IN (SELECT value FROM json_each(?))`, jsonInts(feedIDs))
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var (
			feedID int
			h, day int64
		)
		if err := rows.Scan(&feedID, &h, &day); err != nil {
			return err
		}
		fn(feedID, uint32(h), day)
	}
	return rows.Err()
}

// StampSeen records that the feed saw each hash on day (an upsert that only
// writes a changed day), and marks the feed stamped for the flood cap
// (EvictSeen, EvictSeenCap).
func (t *Tx) StampSeen(ctx context.Context, feedID int, hashes []uint32, day int64) error {
	if err := t.mustWrite(); err != nil {
		return err
	}
	if len(hashes) == 0 {
		return nil
	}
	stmt, err := t.tx.PrepareContext(ctx, `INSERT INTO seen(feed_id, hash, day) VALUES (?, ?, ?)
  ON CONFLICT(feed_id, hash) DO UPDATE SET day = excluded.day WHERE day <> excluded.day`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	for _, h := range hashes {
		if _, err := stmt.ExecContext(ctx, feedID, int64(h), day); err != nil {
			return err
		}
	}
	if t.stamped == nil {
		t.stamped = map[int]bool{}
	}
	t.stamped[feedID] = true
	return nil
}

// EvictSeen applies srr's three bounds (seen.go evict) after a transaction's
// stamps: a dead feed's rows and a pool-disabled feed's rows go; every feed's
// rows older than its horizon go (H = EffectiveDedupDays: kept while
// today − day ≤ H); and, for the feeds stamped in this transaction only — no
// other feed's row count can have grown — rows beyond the newest SeenFeedCap
// by day, ties by hash ascending, go.
//
// It is the full pass, and walks every feed in the pool: a fetch cycle runs
// it once, in its cycle-end session (D75, spec §3.3). A feed's write session
// runs EvictSeenCap instead, the flood cap of the one feed it stamped, so a
// session's cost does not grow with the pool's feed count.
func (t *Tx) EvictSeen(ctx context.Context, today int64) error {
	if err := t.mustWrite(); err != nil {
		return err
	}
	st, err := t.Settings(ctx)
	if err != nil {
		return err
	}
	type poolFeed struct {
		id   int
		live bool
		dd   int
	}
	feeds, err := queryAll(ctx, t.tx, func(r *sql.Rows, f *poolFeed) error { return r.Scan(&f.id, &f.live, &f.dd) },
		`SELECT s.feed_id, f.id IS NOT NULL, coalesce(f.dd, 0)
FROM (SELECT DISTINCT feed_id FROM seen) s LEFT JOIN feeds f ON f.id = s.feed_id`)
	if err != nil {
		return err
	}
	for _, f := range feeds {
		h := EffectiveDedupDays(f.dd, st.DedupDays)
		if !f.live || h <= 0 {
			if _, err := t.tx.ExecContext(ctx, `DELETE FROM seen WHERE feed_id = ?`, f.id); err != nil {
				return err
			}
			continue
		}
		if _, err := t.tx.ExecContext(ctx, `DELETE FROM seen WHERE feed_id = ? AND day < ?`, f.id, today-int64(h)); err != nil {
			return err
		}
		if t.stamped[f.id] {
			if err := t.capSeen(ctx, f.id); err != nil {
				return err
			}
		}
	}
	return nil
}

// EvictSeenCap applies the flood cap alone to one feed this transaction
// stamped (D75: a feed's write session): its rows beyond the newest
// SeenFeedCap by day, ties by hash ascending, go. No other bound runs — no
// age pass, no dead- or disabled-feed purge, for this feed or any other;
// those are the cycle end's EvictSeen. A feed the transaction did not stamp is
// an error: only a stamped feed's row count can have grown.
func (t *Tx) EvictSeenCap(ctx context.Context, feedID int) error {
	if err := t.mustWrite(); err != nil {
		return err
	}
	if !t.stamped[feedID] {
		return fmt.Errorf("EvictSeenCap(%d): feed not stamped in this transaction", feedID)
	}
	return t.capSeen(ctx, feedID)
}

// capSeen deletes the feed's rows beyond its newest SeenFeedCap by day, ties
// by hash ascending: the flood cap both evictions run. Almost no feed is over
// the cap, so a count (an index-only walk of the feed's rows) comes first and
// the sorting delete runs only past it; a feed at exactly the cap keeps every
// row.
func (t *Tx) capSeen(ctx context.Context, feedID int) error {
	var n int
	if err := t.tx.QueryRowContext(ctx, `SELECT count(*) FROM seen WHERE feed_id = ?`, feedID).Scan(&n); err != nil {
		return err
	}
	if n <= SeenFeedCap {
		return nil
	}
	_, err := t.tx.ExecContext(ctx, `DELETE FROM seen WHERE feed_id = ? AND hash IN
  (SELECT hash FROM seen WHERE feed_id = ? ORDER BY day DESC, hash ASC LIMIT -1 OFFSET ?)`, feedID, feedID, SeenFeedCap)
	return err
}
