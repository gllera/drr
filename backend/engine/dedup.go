package engine

import (
	"context"
	"database/sql"
	"errors"
)

// The cross-feed dedup keys (D184, schema 13): dedup_keys holds
// one row per article whose #ai card had a dedup key, (article_id, hash,
// feed_id, fetched_at), written in the article's own COMMIT and deleted with
// it (dropArticles), and pruned past DedupWindow at the cycle end. A new
// article whose hash a row of another feed holds, fetched within the window,
// is stored read, unless a row of its own feed holds the hash within the
// window too: the first copy stays unread, so a lane shows each deal once, and
// a feed's own repost (a deal back in stock) stays unread even when another
// feed has the deal. The statements are constants so the plan tests check the
// production text.
const (
	insertDedupKeySQL = `INSERT INTO dedup_keys(article_id, hash, feed_id, fetched_at) VALUES (?, ?, ?, ?)`
	// earlierDedupSQL is the first copy another feed stored within the
	// window, none when the new article's own feed stored the hash within it
	// (its repost, or an earlier article of the same session): ?1 the hash,
	// ?2 the window's start, ?3 the new article's feed. Both reads are the
	// hash index's (hash, fetched_at) range.
	earlierDedupSQL = `SELECT article_id FROM dedup_keys WHERE hash = ?1 AND fetched_at >= ?2 AND feed_id <> ?3
  AND NOT EXISTS (SELECT 1 FROM dedup_keys WHERE hash = ?1 AND fetched_at >= ?2 AND feed_id = ?3)
ORDER BY article_id LIMIT 1`
	// pruneDedupSQL deletes up to ?2 rows fetched before ?1, oldest first: the
	// rowid order is the age order, fetched_at being non-decreasing in id (D1).
	// SQLite does not know that, so the subquery's rowid scan reads on past
	// the expired rows: with fewer than ?2 of them it visits every row, once a
	// cycle. That is harmless at a week of keyed deals (a few thousand rows),
	// and keeps the table to one index.
	pruneDedupSQL = `DELETE FROM dedup_keys WHERE article_id IN
  (SELECT article_id FROM dedup_keys WHERE fetched_at < ?1 ORDER BY article_id LIMIT ?2)`
	orphanDedupSQL = `SELECT count(*) FROM dedup_keys WHERE article_id NOT IN (SELECT id FROM articles)`
)

// DedupWindow is how far back, in seconds, a stored copy marks a new one
// read, and how long its row is kept (D184): 7 days, the span
// in which the deal sites repost one another's deals.
const DedupWindow = 7 * 86400

// DedupKey is one new article's dedup key: its id and its hash.
type DedupKey struct{ ID, Hash int64 }

// DedupCopy is a new article RecordDedupKeys stored read: its id, and the id
// of the first copy another feed stored within the window.
type DedupCopy struct{ ID, Earlier int64 }

// RecordDedupKeys writes the dedup rows of feed's new articles, appended in
// this transaction at fetchedAt (the Append's effective stamp), and marks read
// those whose hash a row of another feed holds with fetched_at within
// DedupWindow of it and no row of feed holds within it, through MarkRead
// (relative counter SQL, the hits mirrored, rgen bumped), so the article is
// stored read in its own COMMIT. keys go in their order, each row written
// after its lookup: of two articles of one session with one hash, the second
// finds the first's row, its feed's own, and stays unread whatever the first
// was. copies lists the marked in keys' order; none marks nothing and leaves
// rgen.
func (t *Tx) RecordDedupKeys(ctx context.Context, feed int, fetchedAt int64, keys []DedupKey) (copies []DedupCopy, err error) {
	if err := t.mustWrite(); err != nil {
		return nil, err
	}
	var read []int64
	for _, k := range keys {
		var earlier int64
		switch err := t.tx.QueryRowContext(ctx, earlierDedupSQL, k.Hash, fetchedAt-DedupWindow, feed).Scan(&earlier); {
		case errors.Is(err, sql.ErrNoRows):
		case err != nil:
			return nil, err
		default:
			copies = append(copies, DedupCopy{ID: k.ID, Earlier: earlier})
			read = append(read, k.ID)
		}
		if _, err := t.tx.ExecContext(ctx, insertDedupKeySQL, k.ID, k.Hash, feed, fetchedAt); err != nil {
			return nil, err
		}
	}
	if len(read) > 0 {
		if _, err := t.MarkRead(ctx, read, true); err != nil {
			return nil, err
		}
	}
	return copies, nil
}

// PruneDedupKeys deletes up to budget dedup rows fetched more than
// DedupWindow before now, oldest first, the cycle end's pass beside Expire
// (budgeted like it). It moves no counter and no gen: the rows are not
// reader-facing.
func (t *Tx) PruneDedupKeys(ctx context.Context, now int64, budget int) (int, error) {
	if err := t.mustWrite(); err != nil {
		return 0, err
	}
	res, err := t.tx.ExecContext(ctx, pruneDedupSQL, now-DedupWindow, budget)
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	return int(n), err
}
