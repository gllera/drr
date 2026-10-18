package engine

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
)

// ExpireBudget caps the article rows one expiry pass deletes, feeds taken in
// id order (spec §2.3): a feed the cap did not reach waits for the next pass
// (the fetch cycle runs one, at its end), which keeps the write transaction
// short.
const ExpireBudget = 5000

// The expiry statements (spec §3.5), constants so plan_test.go checks the
// production text. Both use articles_feed.
const (
	expireProbeSQL = `SELECT id FROM articles WHERE feed_id = ? AND fetched_at >= ? ORDER BY id LIMIT 1`
	expireBelowSQL = `DELETE FROM articles WHERE id IN
  (SELECT id FROM articles WHERE feed_id = ? AND id < ? AND saved IS NULL ORDER BY id LIMIT ?)
  RETURNING id, feed_id, isize, read`
	expireAllSQL = `DELETE FROM articles WHERE id IN
  (SELECT id FROM articles WHERE feed_id = ? AND saved IS NULL ORDER BY id LIMIT ?)
  RETURNING id, feed_id, isize, read`
	deleteHitsSQL   = `DELETE FROM watch_hits WHERE article_id = ? RETURNING rule, read`
	deleteAssetsSQL = `DELETE FROM article_assets WHERE article_id = ? RETURNING key`
)

// deletedRow is one article row a DELETE … RETURNING removed.
type deletedRow struct {
	id    int64
	feed  int
	isize int64
	read  bool
}

// deleteReturning runs a DELETE … RETURNING id, feed_id, isize, read and
// drains its rows before any follow-up statement runs.
func (t *Tx) deleteReturning(ctx context.Context, q string, args ...any) ([]deletedRow, error) {
	return queryAll(ctx, t.tx, func(rows *sql.Rows, r *deletedRow) error {
		return rows.Scan(&r.id, &r.feed, &r.isize, &r.read)
	}, q, args...)
}

// Expire deletes, for each feed with exp > 0 in id order until budget rows
// are gone, the feed's articles fetched before now − exp days, except saved
// ones (spec §3.4(b): the exemption is the DELETE's own WHERE, so a save
// committed after the fetch snapshot is honoured). It probes the feed's
// lowest young id and deletes only below it: fetched_at is non-decreasing in
// id, and if it ever is not, expiry is merely delayed. Every deleted row goes
// through dropArticle; gen is bumped iff a row was deleted.
func (t *Tx) Expire(ctx context.Context, now int64, budget int) (deleted int, err error) {
	if err := t.mustWrite(); err != nil {
		return 0, err
	}
	feeds, err := t.expiringFeeds(ctx)
	if err != nil {
		return 0, err
	}
	d := newDeltas()
	for _, f := range feeds {
		remaining := budget - deleted
		if remaining <= 0 {
			break
		}
		var first int64
		var drs []deletedRow
		err := t.tx.QueryRowContext(ctx, expireProbeSQL, f.id, now-f.exp*86400).Scan(&first)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			drs, err = t.deleteReturning(ctx, expireAllSQL, f.id, remaining)
		case err == nil:
			drs, err = t.deleteReturning(ctx, expireBelowSQL, f.id, first, remaining)
		}
		if err != nil {
			return 0, err
		}
		for _, r := range drs {
			if err := t.dropArticle(ctx, r, d); err != nil {
				return 0, err
			}
		}
		deleted += len(drs)
	}
	if deleted == 0 {
		return 0, nil
	}
	if err := d.apply(ctx, t.tx); err != nil {
		return 0, err
	}
	if _, err := t.bump(ctx, "gen"); err != nil {
		return 0, err
	}
	return deleted, nil
}

// expiringFeed is one feed with exp > 0.
type expiringFeed struct {
	id  int
	exp int64
}

// expiringFeeds lists the feeds with exp > 0, in id order: Expire's order.
func (t *Tx) expiringFeeds(ctx context.Context) ([]expiringFeed, error) {
	return queryAll(ctx, t.tx, func(r *sql.Rows, f *expiringFeed) error { return r.Scan(&f.id, &f.exp) },
		`SELECT id, exp FROM feeds WHERE exp > 0 ORDER BY id`)
}

// FeedDeleted is what DeleteFeed removed: the feed's article count and how
// many of them were ★ Saved (the confirmation states both, D8).
type FeedDeleted struct{ Articles, Saved int }

// DeleteFeed deletes a feed in one transaction (spec §3.5): every article,
// saved ones included, through dropArticle; its seen rows; then the feed row.
// Asset keys its articles referenced are released, whoever owns them. gen is
// bumped. An unknown id wraps fs.ErrNotExist.
func (t *Tx) DeleteFeed(ctx context.Context, id int) (FeedDeleted, error) {
	var res FeedDeleted
	if err := t.mustWrite(); err != nil {
		return res, err
	}
	if ok, err := t.feedExists(ctx, id); err != nil {
		return res, err
	} else if !ok {
		return res, fmt.Errorf("feed %d: %w", id, fs.ErrNotExist)
	}
	if err := t.tx.QueryRowContext(ctx,
		`SELECT count(*), count(*) FILTER (WHERE saved IS NOT NULL) FROM articles WHERE feed_id = ?`, id).
		Scan(&res.Articles, &res.Saved); err != nil {
		return res, err
	}
	drs, err := t.deleteReturning(ctx, `DELETE FROM articles WHERE feed_id = ? RETURNING id, feed_id, isize, read`, id)
	if err != nil {
		return res, err
	}
	d := newDeltas()
	for _, r := range drs {
		if err := t.dropArticle(ctx, r, d); err != nil {
			return res, err
		}
	}
	if err := d.apply(ctx, t.tx); err != nil {
		return res, err
	}
	if _, err := t.tx.ExecContext(ctx, `DELETE FROM seen WHERE feed_id = ?`, id); err != nil {
		return res, err
	}
	if _, err := t.tx.ExecContext(ctx, `DELETE FROM feeds WHERE id = ?`, id); err != nil {
		return res, err
	}
	if _, err := t.bump(ctx, "gen"); err != nil {
		return res, err
	}
	return res, nil
}

func (t *Tx) feedExists(ctx context.Context, id int) (bool, error) {
	var one int
	err := t.tx.QueryRowContext(ctx, `SELECT 1 FROM feeds WHERE id = ?`, id).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

// dropArticle finishes one deleted article row (shared by Expire and
// DeleteFeed): its FTS entry and hits go, with the counter deltas taken from
// RETURNING; its article_assets rows go and each key they held is released;
// cb drops by the row's isize. No body is read or decoded under the write
// lock (D74, the storage-collapse spec §2.2): everything a delete needs is in
// the row and in article_assets.
func (t *Tx) dropArticle(ctx context.Context, r deletedRow, d *deltas) error {
	if _, err := t.tx.ExecContext(ctx, `DELETE FROM articles_fts WHERE rowid = ?`, r.id); err != nil {
		return err
	}
	hits, err := t.tx.QueryContext(ctx, deleteHitsSQL, r.id)
	if err != nil {
		return err
	}
	for hits.Next() {
		var (
			rule string
			read bool
		)
		if err := hits.Scan(&rule, &read); err != nil {
			hits.Close()
			return err
		}
		rd := d.rule(rule)
		rd.total--
		if !read {
			rd.unread--
		}
	}
	if err := hits.Close(); err != nil {
		return err
	}
	if err := hits.Err(); err != nil {
		return err
	}
	fd := d.feed(r.feed)
	fd.total--
	if !r.read {
		fd.unread--
	}
	fd.cb -= r.isize
	keys, err := queryAll(ctx, t.tx, func(rows *sql.Rows, k *string) error { return rows.Scan(k) }, deleteAssetsSQL, r.id)
	if err != nil {
		return err
	}
	for _, key := range keys {
		if err := t.releaseRef(ctx, key, d); err != nil {
			return err
		}
	}
	return nil
}

// releaseRef releases one article's reference to key. Reaching n = 0
// subtracts the row's size from its owner's ab (a no-op UPDATE when that feed
// is gone) and marks the transaction as having zeroed a reference, so its
// caller sweeps (D47). A key with no row is a logged no-op (§3.5); a row
// already at 0 is never taken below it.
func (t *Tx) releaseRef(ctx context.Context, key string, d *deltas) error {
	var (
		n, size int64
		owner   sql.NullInt64
	)
	err := t.tx.QueryRowContext(ctx, `SELECT n, owner_feed, size FROM asset_refs WHERE key = ?`, key).Scan(&n, &owner, &size)
	if errors.Is(err, sql.ErrNoRows) {
		slog.Debug("released an asset key that has no reference row", "key", key)
		return nil
	}
	if err != nil {
		return err
	}
	if n <= 0 {
		slog.Warn("asset key released below a zero reference count; left at 0", "key", key)
		return nil
	}
	if _, err := t.tx.ExecContext(ctx, `UPDATE asset_refs SET n = n - 1 WHERE key = ?`, key); err != nil {
		return err
	}
	if n == 1 {
		if owner.Valid {
			d.feed(int(owner.Int64)).ab -= size
		}
		t.zeroed = true
	}
	return nil
}

// ZeroedRefs reports whether this transaction brought some asset_refs.n to
// 0, so its caller runs one sweep after COMMIT (D47).
func (t *Tx) ZeroedRefs() bool { return t.zeroed }
