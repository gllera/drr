package engine

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"slices"

	"drr/internal/jsonx"
)

// Dedup pool constants (srr seen.go, unchanged semantics).
const (
	// DefaultDedupDays is the horizon when neither the feed nor the store sets
	// one.
	DefaultDedupDays = 30
	// SeenFeedCap bounds one feed's unflagged seen rows: a feed over the cap
	// keeps its newest SeenFeedCap of them by day (ties by hash ascending).
	// Its window rows (window = 1) neither count nor go (D92), so a feed's
	// rows can exceed the cap by its window's size.
	SeenFeedCap = 4096
	// DedupDisabled is the per-feed dd that turns the pool off for that feed;
	// EffectiveDedupDays returns it, and the cycle end's eviction drops the
	// feed's unflagged rows. Its window rows stay (D92): the window is the
	// feed's dedup with the pool off.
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
// "null", which json_each would read as one NULL value). uint32 takes a seen
// hash slice as it is: its JSON numbers are the int64 values the rows store.
func jsonInts[T int | int64 | uint32](ids []T) string {
	if len(ids) == 0 {
		return "[]"
	}
	b, _ := jsonx.Marshal(ids) // ints always marshal
	return string(b)
}

// LoadSeen calls fn for every seen row of the given feeds, window reporting
// the row's window bit (D92): the fan-out's dedup snapshot, copied in a read
// transaction that ends before any network I/O (spec §2.3).
func (t *Tx) LoadSeen(ctx context.Context, feedIDs []int, fn func(feedID int, h uint32, day int64, window bool)) error {
	rows, err := t.tx.QueryContext(ctx,
		`SELECT feed_id, hash, day, window FROM seen WHERE feed_id IN (SELECT value FROM json_each(?))`, jsonInts(feedIDs))
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var (
			feedID int
			h, day int64
			window bool
		)
		if err := rows.Scan(&feedID, &h, &day, &window); err != nil {
			return err
		}
		fn(feedID, uint32(h), day, window)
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

const (
	// seenWindowClearSQL clears the bit on the feed's flagged rows outside the
	// new window; the primary key bounds the walk to the feed's rows.
	seenWindowClearSQL = `UPDATE seen SET window = 0
 WHERE feed_id = ? AND window = 1 AND hash NOT IN (SELECT value FROM json_each(?))`
	// seenWindowUpsertSQL flags one hash: a new row takes the day, an existing
	// row keeps its own and only gains the bit.
	seenWindowUpsertSQL = `INSERT INTO seen(feed_id, hash, day, window) VALUES (?, ?, ?, 1)
  ON CONFLICT(feed_id, hash) DO UPDATE SET window = 1 WHERE window = 0`
	// seenCapCountSQL counts the rows the flood cap bounds (D92: not the window).
	seenCapCountSQL = `SELECT count(*) FROM seen WHERE feed_id = ? AND window = 0`
	// seenWindowSumSQL fingerprints the feed's window; the primary key bounds
	// the walk to the feed's rows.
	seenWindowSumSQL = `SELECT count(*), coalesce(sum(hash), 0), coalesce(sum((hash >> 16) * (hash & 65535)), 0)
FROM seen WHERE feed_id = ? AND window = 1`
	// The three evictions of a live feed's unflagged rows (evictUnflagged):
	// the age pass, the pool-disabled purge and the flood cap, each returning
	// the days it deleted.
	seenAgeSQL   = `DELETE FROM seen WHERE feed_id = ? AND window = 0 AND day < ? RETURNING day`
	seenPurgeSQL = `DELETE FROM seen WHERE feed_id = ? AND window = 0 RETURNING day`
	seenCapSQL   = `DELETE FROM seen WHERE feed_id = ? AND window = 0 AND hash IN
  (SELECT hash FROM seen WHERE feed_id = ? AND window = 0 ORDER BY day DESC, hash ASC LIMIT -1 OFFSET ?) RETURNING day`
	// seenRaiseSQL raises the feed's window rows dated before ?2 to ?2, the
	// newest day an eviction deleted (D185); the primary key bounds
	// the walk to the feed's rows.
	seenRaiseSQL = `UPDATE seen SET day = ?2 WHERE feed_id = ?1 AND window = 1 AND day < ?2`
)

// SeenWindowSum fingerprints the feed's window (D92): how many of its rows
// carry the bit, the sum of their hashes, and the sum of each hash's high 16
// bits times its low 16 bits. A feed's write session compares it with the one
// its fetch's snapshot held, to see a peer fetch's commit that moved the
// window alone (main's applyFetched): the fetch state's LastOK is a unix
// second, so two fetches of one second can leave everything else equal. The
// product sum tells apart two windows of one count and sum (two hashes
// swapped for two others of the same total). Every writer stores a hash as
// its u32 value (StampSeen, SetSeenWindow, migration 5), so it is never
// negative: each sum's terms stay below 2^32, and neither sum can overflow
// int64 below 2^31 rows.
func (t *Tx) SeenWindowSum(ctx context.Context, feedID int) (n int, sum, prod int64, err error) {
	err = t.tx.QueryRowContext(ctx, seenWindowSumSQL, feedID).Scan(&n, &sum, &prod)
	return n, sum, prod, err
}

// SetSeenWindow makes hashes the feed's window (D92): its flagged rows not in
// hashes lose the bit, and each hash is upserted with the bit, a new row at
// day and an existing row keeping its own. It marks the feed stamped for the
// flood cap, like StampSeen. An empty hashes changes nothing: an empty
// response is no window, and the feed keeps the last one.
func (t *Tx) SetSeenWindow(ctx context.Context, feedID int, hashes []uint32, day int64) error {
	if err := t.mustWrite(); err != nil {
		return err
	}
	if len(hashes) == 0 {
		return nil
	}
	if _, err := t.tx.ExecContext(ctx, seenWindowClearSQL, feedID, jsonInts(hashes)); err != nil {
		return err
	}
	stmt, err := t.tx.PrepareContext(ctx, seenWindowUpsertSQL)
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
// stamps: a dead feed's rows go, all of them; a pool-disabled feed's rows go
// except its window rows (D92: the window is the feed's own boundary memory,
// kept with the pool off); every feed's rows older than its horizon go, window
// rows excepted (H = EffectiveDedupDays: kept while today − day ≤ H); and, for
// the feeds stamped in this transaction only — no other feed's row count can
// have grown — unflagged rows beyond the newest SeenFeedCap by day, ties by
// hash ascending, go. A window row is never evicted while its feed lives; a
// live feed's evictions raise its window rows' days (evictUnflagged,
// D185).
//
// The first two are the age pass, which walks every feed in the pool, and it
// runs once per UTC day (D77): today (unix/86400) is recorded in
// settings.seen_evicted_day in the pass's own transaction, and a call whose
// today equals the recorded day skips the pass and applies only the flood cap
// of the feeds this transaction stamped. Any other today, or no recorded day
// (a fresh store), runs it. A row ages only when the day changes, and a feed
// session stamps at its stamp's day, so a skipped pass would have deleted
// only rows that became deletable after the day's pass — a horizon lowered, a
// feed's pool disabled, a row written for a dead feed — and the next day's
// first call deletes them. On a day the age pass is skipped, a stamped feed
// that is dead or pool-disabled is only capped; the next day's pass purges
// it. A fetch cycle calls it once, in its cycle-end
// session (D75, spec §3.3); a feed's write session runs EvictSeenCap instead,
// the flood cap of the one feed it stamped.
func (t *Tx) EvictSeen(ctx context.Context, today int64) error {
	if err := t.mustWrite(); err != nil {
		return err
	}
	var last int64
	err := t.tx.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = 'seen_evicted_day'`).Scan(&last)
	switch {
	case err == nil && last == today:
		for _, id := range slices.Sorted(maps.Keys(t.stamped)) {
			if err := t.capSeen(ctx, id); err != nil {
				return err
			}
		}
		return nil
	case err != nil && !errors.Is(err, sql.ErrNoRows):
		return err
	}
	if err := t.evictSeenPass(ctx, today); err != nil {
		return err
	}
	_, err = t.tx.ExecContext(ctx, `INSERT INTO settings(key, value) VALUES ('seen_evicted_day', ?)
  ON CONFLICT(key) DO UPDATE SET value = excluded.value`, today)
	return err
}

// evictSeenPass is EvictSeen's full pass: the age pass over every feed in the
// pool, and the flood cap of each live, pooled feed this transaction stamped.
func (t *Tx) evictSeenPass(ctx context.Context, today int64) error {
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
		if !f.live {
			if _, err := t.tx.ExecContext(ctx, `DELETE FROM seen WHERE feed_id = ?`, f.id); err != nil {
				return err
			}
			continue
		}
		if h <= 0 {
			if err := t.evictUnflagged(ctx, f.id, seenPurgeSQL, f.id); err != nil {
				return err
			}
			continue
		}
		if err := t.evictUnflagged(ctx, f.id, seenAgeSQL, f.id, today-int64(h)); err != nil {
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
// SeenFeedCap by day, ties by hash ascending, go (window rows neither count
// nor go, D92). No other bound runs — no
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

// capSeen deletes the feed's unflagged rows beyond its newest SeenFeedCap by
// day, ties by hash ascending: the flood cap both evictions run. Window rows
// are outside it (D92): they neither count toward the cap nor go, or a feed
// at the cap would re-ingest its own window. Almost no feed is over the cap,
// so a count (a walk of the feed's rows) comes first and the sorting delete
// runs only past it; a feed at exactly the cap keeps every row.
func (t *Tx) capSeen(ctx context.Context, feedID int) error {
	var n int
	if err := t.tx.QueryRowContext(ctx, seenCapCountSQL, feedID).Scan(&n); err != nil {
		return err
	}
	if n <= SeenFeedCap {
		return nil
	}
	return t.evictUnflagged(ctx, feedID, seenCapSQL, feedID, feedID, SeenFeedCap)
}

// evictUnflagged runs one eviction of a live feed's unflagged rows (query:
// seenAgeSQL, seenPurgeSQL or seenCapSQL, which return the days they delete),
// then raises the feed's window rows dated before the newest deleted day to
// that day (D185). So no row of a live feed ever went whose day is
// later than the day of any row the feed still has: the age pass and the
// flood cap delete a feed's oldest unflagged rows, and the raise brings any
// older window row up (a window row keeps its day while the feed's pool is
// off, and an item's row is re-dated by every stamp), and every later write
// dates a row at its session's day, which never runs behind. The fetch's
// back-dated rule stands on it (main's fetchURL): an item's row is dated no
// earlier than the item's pub's day, so an item dated after the feed's oldest
// row's day was never stored and evicted. The dead-feed purge needs none: a
// dead feed is never fetched, and ids are never reused (D5). A window row only
// lives longer for it, as a later deletion of it waits for its raised day.
// No writer leaves a NULL day (StampSeen and SetSeenWindow always write one);
// one would raise nothing. The invariant covers the evictions made since the
// raise was deployed, with no migration: a feed that lost rows before it may
// keep an older window row, so a horizon raised, or a pool switched back on,
// for such a feed can admit a stored item served again with its old pub.
// Deploy precondition: every live feed runs the default pool, so check that
// no feed has dedup_days overridden before the deploy.
func (t *Tx) evictUnflagged(ctx context.Context, feedID int, query string, args ...any) error {
	rows, err := t.tx.QueryContext(ctx, query, args...)
	if err != nil {
		return err
	}
	var newest sql.NullInt64
	for rows.Next() {
		var day sql.NullInt64
		if err := rows.Scan(&day); err != nil {
			_ = rows.Close()
			return err
		}
		if day.Valid && (!newest.Valid || day.Int64 > newest.Int64) {
			newest = day
		}
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if !newest.Valid {
		return nil
	}
	_, err = t.tx.ExecContext(ctx, seenRaiseSQL, feedID, newest.Int64)
	return err
}
