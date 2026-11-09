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
// short. A feed deletion's batch takes the same slice of the write lock (D77).
const ExpireBudget = 5000

// The expiry and deletion statements (spec §3.5), constants so the plan tests
// check the production text. The probe reads articles_feed_fetched (covering,
// D76); the article deletes and the feed deletion's emptiness probe use
// articles_feed; the set statements take the deleted ids as one JSON array
// (D76; the bodies one is D77's; the category hits' and sorts rows' are
// D136'; the dedup rows' D184's).
const (
	expireProbeSQL = `SELECT id FROM articles INDEXED BY articles_feed_fetched WHERE feed_id = ? AND fetched_at >= ? ORDER BY id LIMIT 1`
	expireBelowSQL = `DELETE FROM articles WHERE id IN
  (SELECT id FROM articles WHERE feed_id = ? AND id < ? AND saved IS NULL ORDER BY id LIMIT ?)
  RETURNING id, feed_id, isize, read, tier`
	expireAllSQL = `DELETE FROM articles WHERE id IN
  (SELECT id FROM articles WHERE feed_id = ? AND saved IS NULL ORDER BY id LIMIT ?)
  RETURNING id, feed_id, isize, read, tier`
	deleteFeedBatchSQL = `DELETE FROM articles WHERE id IN
  (SELECT id FROM articles INDEXED BY articles_feed WHERE feed_id = ? ORDER BY id LIMIT ?)
  RETURNING id, feed_id, isize, read, tier, saved IS NOT NULL`
	feedHasArticlesSQL = `SELECT 1 FROM articles INDEXED BY articles_feed WHERE feed_id = ? LIMIT 1`
	deleteFTSSQL       = `DELETE FROM articles_fts WHERE rowid IN (SELECT value FROM json_each(?))`
	// The hit deletes return each hit's article: its tier is the one the
	// article's own DELETE returned, the row being gone by then
	// (D189).
	deleteHitsSQL     = `DELETE FROM watch_hits WHERE article_id IN (SELECT value FROM json_each(?)) RETURNING article_id, rule, read`
	deleteAssetsSQL   = `DELETE FROM article_assets WHERE article_id IN (SELECT value FROM json_each(?)) RETURNING key`
	deleteBodiesSQL   = `DELETE FROM bodies WHERE id IN (SELECT value FROM json_each(?))`
	deleteCatHitsSQL  = `DELETE FROM category_hits WHERE article_id IN (SELECT value FROM json_each(?)) RETURNING article_id, category, read`
	deleteCatSortsSQL = `DELETE FROM category_sorts WHERE article_id IN (SELECT value FROM json_each(?))`
	deleteQueueSQL    = `DELETE FROM summary_queue WHERE article_id IN (SELECT value FROM json_each(?))`
	deleteDedupSQL    = `DELETE FROM dedup_keys WHERE article_id IN (SELECT value FROM json_each(?))`
)

// deletedRow is one article row a DELETE … RETURNING removed. saved is
// returned by DeleteFeedBatch's delete only (expiry never deletes a saved
// row).
type deletedRow struct {
	id    int64
	feed  int
	isize int64
	read  bool
	tier  *int // D189: the bucket its unread counters move in
	saved bool
}

// deleteReturning runs a DELETE … RETURNING id, feed_id, isize, read, tier
// and drains its rows before any follow-up statement runs.
func (t *Tx) deleteReturning(ctx context.Context, q string, args ...any) ([]deletedRow, error) {
	return queryAll(ctx, t.tx, func(rows *sql.Rows, r *deletedRow) error {
		return rows.Scan(&r.id, &r.feed, &r.isize, &r.read, &r.tier)
	}, q, args...)
}

// Expire deletes, for each feed with exp > 0 in id order until budget rows
// are gone, the feed's articles fetched before now − exp days, except saved
// ones (spec §3.4(b): the exemption is the DELETE's own WHERE, so a save
// committed after the fetch snapshot is honoured). It probes the feed's
// lowest young id and deletes only below it: fetched_at is non-decreasing in
// id, and if it ever is not, expiry is merely delayed. Each feed's deleted
// rows go through one dropArticles; gen is bumped iff a row was deleted.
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
		if err := t.dropArticles(ctx, drs, d); err != nil {
			return 0, err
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

// FeedDeleted is what a feed deletion removed, summed over its batches: the
// feed's article count and how many of them were ★ Saved (the confirmation
// states both, D8).
type FeedDeleted struct{ Articles, Saved int }

// FeedBatch is what one DeleteFeedBatch removed: its article count, how many
// of them were ★ Saved, and Done when the feed row went with them.
type FeedBatch struct {
	Articles, Saved int
	Done            bool
}

// DeleteFeedBatch is one batch of a feed deletion (spec §3.5, D77): it deletes
// up to budget of the feed's articles, lowest ids first and saved ones
// included, through one dropArticles, so no one hold of the write lock deletes
// more than a budget's rows. The article and saved counts come from the
// DELETE's RETURNING, with no count pass (D76). Asset keys its articles
// referenced are released, whoever owns them. When the feed then holds no
// article, its seen rows and the feed row go in this same transaction and the
// batch is Done; the probe runs after the delete, inside the transaction that
// deletes the row, so an article a fetch appended between two batches is
// taken by a later batch, never orphaned. gen is bumped once per batch. An
// unknown id wraps fs.ErrNotExist; a budget below 1 is refused (LIMIT 0 would
// never finish a feed, and SQLite reads a negative LIMIT as none).
func (t *Tx) DeleteFeedBatch(ctx context.Context, id, budget int) (FeedBatch, error) {
	var b FeedBatch
	if err := t.mustWrite(); err != nil {
		return b, err
	}
	if budget < 1 {
		return b, fmt.Errorf("feed deletion batch of %d rows: the budget must be at least 1", budget)
	}
	if ok, err := t.feedExists(ctx, id); err != nil {
		return b, err
	} else if !ok {
		return b, fmt.Errorf("feed %d: %w", id, fs.ErrNotExist)
	}
	drs, err := queryAll(ctx, t.tx, func(rows *sql.Rows, r *deletedRow) error {
		return rows.Scan(&r.id, &r.feed, &r.isize, &r.read, &r.tier, &r.saved)
	}, deleteFeedBatchSQL, id, budget)
	if err != nil {
		return b, err
	}
	b.Articles = len(drs)
	for _, r := range drs {
		if r.saved {
			b.Saved++
		}
	}
	d := newDeltas()
	if err := t.dropArticles(ctx, drs, d); err != nil {
		return b, err
	}
	if err := d.apply(ctx, t.tx); err != nil {
		return b, err
	}
	var one int
	switch err := t.tx.QueryRowContext(ctx, feedHasArticlesSQL, id).Scan(&one); {
	case errors.Is(err, sql.ErrNoRows):
		b.Done = true
	case err != nil:
		return b, err
	}
	if b.Done {
		if _, err := t.tx.ExecContext(ctx, `DELETE FROM seen WHERE feed_id = ?`, id); err != nil {
			return b, err
		}
		if _, err := t.tx.ExecContext(ctx, `DELETE FROM feeds WHERE id = ?`, id); err != nil {
			return b, err
		}
		// The feed's source claim goes with its row (D137).
		if _, err := t.tx.ExecContext(ctx, releaseSourceSQL, feedSource(int64(id))); err != nil {
			return b, err
		}
	}
	if _, err := t.bump(ctx, "gen"); err != nil {
		return b, err
	}
	return b, nil
}

// dropArticles finishes the article rows one DELETE … RETURNING removed
// (Expire, once per feed batch, and DeleteFeedBatch) in set statements over
// their ids (D76): their bodies rows go in the transaction that deleted the
// rows (D77: one COMMIT, so no body outlives its article); their FTS entries,
// watch hits and category hits go, with the rules' and branches' counter
// deltas taken from RETURNING, and so do their sorts rows (D136), their
// summary queue rows (D158) and their dedup rows (D184);
// their article_assets rows go and each returned key is released, once per
// article that held it; cb drops by each row's isize. Every unread move takes
// the bucket of the article's tier, as the rows returned it (D189).
// No body is read or decoded under the write lock (D74, the storage-collapse
// spec §2.2): everything a delete needs is in the rows and in article_assets.
//
// Releasing a category hit here moves gen with the caller's bump and never
// cgen (D136): an article that leaves the store leaves every lane
// at once, its feed's and tag's as its branches', and the reader's lane
// window treats the vanished card the same way in each. cgen is for a lane
// whose members change below its top while their articles stay.
func (t *Tx) dropArticles(ctx context.Context, rows []deletedRow, d *deltas) error {
	if len(rows) == 0 {
		return nil
	}
	ids := make([]int64, len(rows))
	tiers := make(map[int64]*int, len(rows))
	for i, r := range rows {
		ids[i] = r.id
		tiers[r.id] = r.tier
		fd := d.feed(r.feed)
		fd.total--
		if !r.read {
			fd.addUnread(-1, r.tier)
		}
		fd.cb -= r.isize
	}
	list := jsonInts(ids)
	if _, err := t.tx.ExecContext(ctx, deleteBodiesSQL, list); err != nil {
		return err
	}
	if _, err := t.tx.ExecContext(ctx, deleteFTSSQL, list); err != nil {
		return err
	}
	if err := releaseHits(ctx, t, deleteHitsSQL, list, tiers, d.rule); err != nil {
		return err
	}
	if err := releaseHits(ctx, t, deleteCatHitsSQL, list, tiers, d.cat); err != nil {
		return err
	}
	if _, err := t.tx.ExecContext(ctx, deleteCatSortsSQL, list); err != nil {
		return err
	}
	if _, err := t.tx.ExecContext(ctx, deleteQueueSQL, list); err != nil {
		return err
	}
	if _, err := t.tx.ExecContext(ctx, deleteDedupSQL, list); err != nil {
		return err
	}
	keys, err := queryAll(ctx, t.tx, func(rows *sql.Rows, k *string) error { return rows.Scan(k) }, deleteAssetsSQL, list)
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

// releaseHits runs a hit delete (DELETE … RETURNING the article, the rule or
// branch, and read) over list and takes each deleted hit off its counter in
// delta, an unread one from the bucket of its article's tier, tiers[article]
// (D189).
func releaseHits[K any](ctx context.Context, t *Tx, q, list string, tiers map[int64]*int, delta func(K) *ruleDelta) error {
	type hit struct {
		article int64
		key     K
		read    bool
	}
	hits, err := queryAll(ctx, t.tx, func(r *sql.Rows, h *hit) error { return r.Scan(&h.article, &h.key, &h.read) }, q, list)
	if err != nil {
		return err
	}
	for _, h := range hits {
		rd := delta(h.key)
		rd.total--
		if !h.read {
			rd.addUnread(-1, tiers[h.article])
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
