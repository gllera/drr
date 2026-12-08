package engine

import (
	"context"
	"database/sql"
	"errors"
	"slices"
)

// The summary queue and the batch ledger (D158, schema 12):
// summary_queue holds an article awaiting its summary (batch NULL = unsent,
// else the id of the ai_batches row that carries it; sends counts the sends),
// and ai_batches is the ledger of batches the API has accepted and drr has not
// yet received. The statements are constants so the plan tests check the
// production text. Every method is a write except the reads named below, and
// none does network I/O.
const (
	queueSummarySQL    = `INSERT OR IGNORE INTO summary_queue(article_id, feed_id, queued_at) SELECT value, ?, ? FROM json_each(?)`
	summaryPendingSQL  = `SELECT 1 FROM summary_queue WHERE article_id = ?`
	unsentSummariesSQL = `SELECT article_id, feed_id, queued_at, sends FROM summary_queue
WHERE batch IS NULL ORDER BY queued_at, article_id LIMIT ?`
	recordBatchSQL = `INSERT INTO ai_batches(id, kind, sent_at, spec, reserved) VALUES (?, ?, ?, ?, ?)`
	markSentSQL    = `UPDATE summary_queue SET batch = ?1, sends = sends + 1
WHERE batch IS NULL AND article_id IN (SELECT value FROM json_each(?2)) RETURNING article_id`
	openBatchesSQL    = `SELECT id, kind, sent_at, spec, reserved FROM ai_batches WHERE kind = ? ORDER BY sent_at, id`
	batchMembersSQL   = `SELECT article_id, feed_id, queued_at, sends FROM summary_queue WHERE batch = ? ORDER BY queued_at, article_id`
	requeueSummarySQL = `UPDATE summary_queue SET batch = NULL
WHERE batch = ?1 AND article_id IN (SELECT value FROM json_each(?2)) AND sends < ?3`
	dropMembersSQL = `DELETE FROM summary_queue WHERE batch = ? AND article_id IN (SELECT value FROM json_each(?))`
	dropUnsentSQL  = `DELETE FROM summary_queue WHERE batch IS NULL AND article_id IN (SELECT value FROM json_each(?))`
	// countSendSQL counts a send on the unsent rows ?1 names, and
	// dropSpentSQL drops those of them sent ?2 times (CountFailedSend).
	countSendSQL     = `UPDATE summary_queue SET sends = sends + 1 WHERE batch IS NULL AND article_id IN (SELECT value FROM json_each(?))`
	dropSpentSQL     = `DELETE FROM summary_queue WHERE batch IS NULL AND article_id IN (SELECT value FROM json_each(?1)) AND sends >= ?2`
	pruneGoneSQL     = `DELETE FROM summary_queue WHERE batch IS NULL AND article_id NOT IN (SELECT id FROM articles)`
	pruneUntickedSQL = `DELETE FROM summary_queue WHERE batch IS NULL AND feed_id NOT IN (SELECT id FROM feeds WHERE sm <> 0)`
	pruneAgedSQL     = `DELETE FROM summary_queue WHERE batch IS NULL AND queued_at < ?`
	requeueBatchSQL  = `UPDATE summary_queue SET batch = NULL WHERE batch = ? AND sends < ?`
	dropBatchSQL     = `DELETE FROM summary_queue WHERE batch = ?`
	deleteBatchSQL   = `DELETE FROM ai_batches WHERE id = ?`
	// addDayTokensSQL: ?1 n, ?2 day, ?3 the tokens key, ?4 the day key.
	//nolint:gosec // G101: SQL text, not a credential
	addDayTokensSQL = `INSERT INTO settings(key, value) VALUES (?3, ?1)
ON CONFLICT(key) DO UPDATE SET value = CASE
  WHEN (SELECT value FROM settings WHERE key = ?4) IS ?2 THEN value + excluded.value
  ELSE excluded.value END RETURNING value`
	summaryStatsSQL = `SELECT
  (SELECT count(*) FROM summary_queue WHERE batch IS NULL),
  (SELECT count(*) FROM summary_queue WHERE batch IS NOT NULL),
  (SELECT count(*) FROM ai_batches WHERE kind = 'summary')`
	takeQueuedSQL       = `DELETE FROM summary_queue WHERE article_id = ? AND batch = ? RETURNING feed_id`
	setISizeSQL         = `UPDATE articles SET isize = ?1 WHERE id = ?2 AND isize = ?3 RETURNING feed_id`
	setSummaryBodySQL   = `UPDATE bodies SET body = ? WHERE id = ?`
	moveCBSQL           = `UPDATE feeds SET cb = cb + ? WHERE id = ?`
	orphanQueueSQL      = `SELECT count(*) FROM summary_queue WHERE article_id NOT IN (SELECT id FROM articles)`
	orphanQueueBatchSQL = `SELECT count(*) FROM summary_queue WHERE batch IS NOT NULL AND batch NOT IN (SELECT id FROM ai_batches)`
)

// QueuedSummary is one summary_queue row.
type QueuedSummary struct {
	ID, Feed, QueuedAt int64
	Sends              int
}

// SummaryPrune counts what PruneSummaryQueue deleted, by reason.
type SummaryPrune struct{ Gone, Unticked, Aged int }

// AIBatch is one ai_batches row: Spec is the transform's Digest, Reserved the
// tokens the send reserved against the day's cap.
type AIBatch struct {
	ID, Kind, Spec   string
	SentAt, Reserved int64
}

// QueueSummaries queues ids of feed, queued_at being the articles' fetched_at.
// An id already queued keeps its row.
func (t *Tx) QueueSummaries(ctx context.Context, feed, queuedAt int64, ids []int64) error {
	if err := t.mustWrite(); err != nil {
		return err
	}
	_, err := t.tx.ExecContext(ctx, queueSummarySQL, feed, queuedAt, jsonInts(ids))
	return err
}

// SummaryPending reports whether article id has a queue row, sent or not.
func (t *Tx) SummaryPending(ctx context.Context, id int64) (bool, error) {
	var one int
	err := t.tx.QueryRowContext(ctx, summaryPendingSQL, id).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

// PruneSummaryQueue deletes unsent rows only: an article gone, a feed gone or
// with sm = 0, or queued_at below before. A row in a batch stays.
func (t *Tx) PruneSummaryQueue(ctx context.Context, before int64) (SummaryPrune, error) {
	var p SummaryPrune
	if err := t.mustWrite(); err != nil {
		return p, err
	}
	for _, c := range []struct {
		q    string
		n    *int
		args []any
	}{{pruneGoneSQL, &p.Gone, nil}, {pruneUntickedSQL, &p.Unticked, nil}, {pruneAgedSQL, &p.Aged, []any{before}}} {
		var err error
		if *c.n, err = t.execCount(ctx, c.q, c.args...); err != nil {
			return p, err
		}
	}
	return p, nil
}

func scanQueued(rows *sql.Rows, q *QueuedSummary) error {
	return rows.Scan(&q.ID, &q.Feed, &q.QueuedAt, &q.Sends)
}

// UnsentSummaries returns up to limit unsent rows, oldest first.
func (t *Tx) UnsentSummaries(ctx context.Context, limit int) ([]QueuedSummary, error) {
	return queryAll(ctx, t.tx, scanQueued, unsentSummariesSQL, limit)
}

// RecordBatch inserts b (a plain INSERT: batch ids come from the API and are
// never reused, so a duplicate id fails rather than replacing a reservation) and marks the ids that are still unsent as carried by
// it (batch = b.ID, sends + 1). A row another session queued meanwhile, or one
// already sent, is not among marked, ascending.
func (t *Tx) RecordBatch(ctx context.Context, b AIBatch, ids []int64) (marked []int64, err error) {
	if err := t.mustWrite(); err != nil {
		return nil, err
	}
	if _, err := t.tx.ExecContext(ctx, recordBatchSQL, b.ID, b.Kind, b.SentAt, b.Spec, b.Reserved); err != nil {
		return nil, err
	}
	marked, err = queryAll(ctx, t.tx, func(rows *sql.Rows, id *int64) error { return rows.Scan(id) }, markSentSQL, b.ID, jsonInts(ids))
	slices.Sort(marked)
	return marked, err
}

// OpenBatches lists the ledger rows of kind, oldest send first.
func (t *Tx) OpenBatches(ctx context.Context, kind string) ([]AIBatch, error) {
	return queryAll(ctx, t.tx, func(rows *sql.Rows, b *AIBatch) error {
		return rows.Scan(&b.ID, &b.Kind, &b.SentAt, &b.Spec, &b.Reserved)
	}, openBatchesSQL, kind)
}

const batchTotalsSQL = `SELECT count(*), coalesce(sum(reserved), 0) FROM ai_batches WHERE kind = ?`

// BatchTotals counts the ledger rows of kind and sums their reservations,
// with no row's spec read.
func (t *Tx) BatchTotals(ctx context.Context, kind string) (count int, reserved int64, err error) {
	err = t.tx.QueryRowContext(ctx, batchTotalsSQL, kind).Scan(&count, &reserved)
	return count, reserved, err
}

// BatchMembers lists the queue rows a batch carries.
func (t *Tx) BatchMembers(ctx context.Context, batch string) ([]QueuedSummary, error) {
	return queryAll(ctx, t.tx, scanQueued, batchMembersSQL, batch)
}

// ReleaseSummaries takes ids out of batch. With retry the rows whose sends are
// below maxSends go back to unsent and the rest are deleted; without it all
// are deleted.
func (t *Tx) ReleaseSummaries(ctx context.Context, batch string, ids []int64, retry bool, maxSends int) (requeued, dropped int, err error) {
	if err := t.mustWrite(); err != nil {
		return 0, 0, err
	}
	list := jsonInts(ids)
	if retry {
		if requeued, err = t.execCount(ctx, requeueSummarySQL, batch, list, maxSends); err != nil {
			return 0, 0, err
		}
	}
	dropped, err = t.execCount(ctx, dropMembersSQL, batch, list)
	return requeued, dropped, err
}

// DropUnsentSummaries deletes the unsent rows among ids: a request that cannot
// be built is final. A row in a batch stays.
func (t *Tx) DropUnsentSummaries(ctx context.Context, ids []int64) (int, error) {
	if err := t.mustWrite(); err != nil {
		return 0, err
	}
	return t.execCount(ctx, dropUnsentSQL, jsonInts(ids))
}

// CountFailedSend counts one send on the unsent rows among ids, those of a
// send that failed or that the ledger could not record, which the API may
// have made and billed all the same, and deletes those it brings to
// maxSends: a row is sent at most maxSends times, whatever sent it back
// (D158). A row in a batch stays.
func (t *Tx) CountFailedSend(ctx context.Context, ids []int64, maxSends int) (dropped int, err error) {
	if err := t.mustWrite(); err != nil {
		return 0, err
	}
	list := jsonInts(ids)
	if _, err := t.tx.ExecContext(ctx, countSendSQL, list); err != nil {
		return 0, err
	}
	return t.execCount(ctx, dropSpentSQL, list, maxSends)
}

// CloseBatch deletes the ledger row; the rows still in the batch are
// released with retry: those with sends below maxSends go back to unsent, the
// rest are deleted.
func (t *Tx) CloseBatch(ctx context.Context, batch string, maxSends int) (requeued, dropped int, err error) {
	if err := t.mustWrite(); err != nil {
		return 0, 0, err
	}
	if requeued, err = t.execCount(ctx, requeueBatchSQL, batch, maxSends); err != nil {
		return 0, 0, err
	}
	if dropped, err = t.execCount(ctx, dropBatchSQL, batch); err != nil {
		return requeued, 0, err
	}
	_, err = t.tx.ExecContext(ctx, deleteBatchSQL, batch)
	return requeued, dropped, err
}

// AddDayTokens adds n to the day's token count of an engine family, restarting
// it at n when day differs from the stored day, and returns the total. The
// rows are <prefix>_day and <prefix>_tokens ("summary", "digest": D159),
// both lazy: a fresh store has neither.
func (t *Tx) AddDayTokens(ctx context.Context, prefix string, day, n int64) (int64, error) {
	if err := t.mustWrite(); err != nil {
		return 0, err
	}
	var total int64
	if err := t.tx.QueryRowContext(ctx, addDayTokensSQL, n, day, prefix+"_tokens", prefix+"_day").Scan(&total); err != nil {
		return 0, err
	}
	return total, t.setSetting(ctx, prefix+"_day", day)
}

// SummaryQueueStats counts the unsent rows, the rows in a batch and the open
// summary batches.
func (t *Tx) SummaryQueueStats(ctx context.Context) (unsent, inBatch, batches int, err error) {
	err = t.tx.QueryRowContext(ctx, summaryStatsSQL).Scan(&unsent, &inBatch, &batches)
	return
}

// SetSummary writes a late summary when the article's queue row is still in
// batch and its isize is still oldISize: it removes the queue row, writes the
// body, sets the article's isize and moves its feed's cb by newISize-oldISize
// (oldISize comes from DecodeMember, member and newISize from
// SummarizedMember). false: nothing written
// (already handled, the article gone or changed); a changed article's queue
// row is still removed, its summary dropped rather than retried. gen, rgen and
// every counter but the feed's cb stay put (D158).
func (t *Tx) SetSummary(ctx context.Context, batch string, id, oldISize int64, member []byte, newISize int64) (bool, error) {
	if err := t.mustWrite(); err != nil {
		return false, err
	}
	var feed int64
	if err := t.tx.QueryRowContext(ctx, takeQueuedSQL, id, batch).Scan(&feed); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		return false, err
	}
	if err := t.tx.QueryRowContext(ctx, setISizeSQL, newISize, id, oldISize).Scan(&feed); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		return false, err
	}
	if _, err := t.tx.ExecContext(ctx, setSummaryBodySQL, member, id); err != nil {
		return false, err
	}
	if _, err := t.tx.ExecContext(ctx, moveCBSQL, newISize-oldISize, feed); err != nil {
		return false, err
	}
	return true, nil
}
