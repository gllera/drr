package engine

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"slices"
)

// Read-state statements, constants so plan_test.go checks the production
// text.
const (
	markArticlesSQL = `UPDATE articles SET read = ? WHERE id IN (SELECT value FROM json_each(?)) AND read <> ?
  RETURNING id, feed_id`
	markHitsSQL = `UPDATE watch_hits SET read = ? WHERE article_id IN (SELECT value FROM json_each(?)) AND read <> ?
  RETURNING rule`
	saveSQL = `UPDATE articles SET saved = (SELECT coalesce(max(saved), 0) + 1 FROM articles WHERE saved IS NOT NULL)
WHERE id = ? AND saved IS NULL`

	// D64's count reads, run after the counter updates in the same
	// transaction: a mark by ids returns the feeds and rules of the NAMED ids
	// that have a row, flipped or not; a lane mark returns every feed and
	// rule (its touched set is the lane, and enumerating a big w: lane's
	// feeds would cost a scan).
	namedFeedCountsSQL = `SELECT id, unread FROM feeds WHERE id IN
  (SELECT feed_id FROM articles NOT INDEXED WHERE id IN (SELECT value FROM json_each(?1)))`
	namedRuleCountsSQL = `SELECT name, unread FROM watch_rules WHERE name IN
  (SELECT rule FROM watch_hits WHERE article_id IN (SELECT value FROM json_each(?1)))`
	allFeedCountsSQL = `SELECT id, unread FROM feeds`
	allRuleCountsSQL = `SELECT name, unread FROM watch_rules`
)

// markLaneSQL marks read every unread member of an ordered lane up to an id
// (spec §4.2), each pinned to the index spec §8 names for it.
var markLaneSQL = map[LaneKind]string{
	LaneAll: `UPDATE articles INDEXED BY articles_unread_id SET read = 1 WHERE read = 0 AND id <= ?
  RETURNING id, feed_id`,
	LaneFeed: `UPDATE articles INDEXED BY articles_unread SET read = 1 WHERE feed_id = ? AND read = 0 AND id <= ?
  RETURNING id, feed_id`,
	LaneTag: `UPDATE articles INDEXED BY articles_unread SET read = 1
  WHERE feed_id IN (SELECT id FROM feeds WHERE tag = ?) AND read = 0 AND id <= ?
  RETURNING id, feed_id`,
	LaneWatch: `UPDATE articles NOT INDEXED SET read = 1
  WHERE id IN (SELECT article_id FROM watch_hits INDEXED BY watch_unread WHERE rule = ? AND read = 0 AND article_id <= ?)
    AND read = 0
  RETURNING id, feed_id`,
}

// MarkResult is a mark's outcome (spec §4.1's mark response): the ids whose
// flag flipped (ascending), the new unread counts of the feeds and rules the
// mark covers (D64: those of the named ids that have a row, or every feed
// and rule for a lane mark), and this transaction's rgen. The maps are never
// nil.
type MarkResult struct {
	Changed []int64
	Unread  map[int]int64
	Watch   map[string]int64
	RGen    int64
}

func newMarkResult() MarkResult {
	return MarkResult{Changed: []int64{}, Unread: map[int]int64{}, Watch: map[string]int64{}}
}

// markedRow is one row a mark's UPDATE … RETURNING id, feed_id flipped.
type markedRow struct {
	id   int64
	feed int
}

// marked runs a mark UPDATE and drains its RETURNING rows.
func (t *Tx) marked(ctx context.Context, q string, args ...any) ([]markedRow, error) {
	rows, err := t.tx.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []markedRow
	for rows.Next() {
		var r markedRow
		if err := rows.Scan(&r.id, &r.feed); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// MarkRead sets the read flag of ids. Only rows whose flag differs change (an
// unknown id is ignored, a duplicate counts once). rgen is bumped even when
// nothing flipped (D52). The counts are those of every feed and rule that
// owns or hits a named id with a row (D64), so an id read on another device
// still corrects its badges.
func (t *Tx) MarkRead(ctx context.Context, ids []int64, read bool) (MarkResult, error) {
	res := newMarkResult()
	if err := t.mustWrite(); err != nil {
		return res, err
	}
	flag := boolInt(read)
	named := jsonInts(ids)
	rows, err := t.marked(ctx, markArticlesSQL, flag, named, flag)
	if err != nil {
		return res, err
	}
	if err := t.applyMark(ctx, &res, rows, read); err != nil {
		return res, err
	}
	return res, t.markCounts(ctx, &res, namedFeedCountsSQL, namedRuleCountsSQL, named)
}

// MarkLane marks read every unread member of the ordered lane l with id ≤
// upto (spec §4.2's POST /api/read/lane), through the same applyMark as
// MarkRead. A token naming no feed, tag or rule marks nothing (rgen still
// moves, D52). Its counts are every feed's and rule's (D64).
func (t *Tx) MarkLane(ctx context.Context, l Lane, upto int64) (MarkResult, error) {
	res := newMarkResult()
	if err := t.mustWrite(); err != nil {
		return res, err
	}
	q, ok := markLaneSQL[l.Kind]
	if !ok {
		return res, fmt.Errorf("MarkLane: %s is not an ordered lane", l)
	}
	rows, err := t.marked(ctx, q, append(laneArgs(l), upto)...)
	if err != nil {
		return res, err
	}
	if err := t.applyMark(ctx, &res, rows, true); err != nil {
		return res, err
	}
	return res, t.markCounts(ctx, &res, allFeedCountsSQL, allRuleCountsSQL)
}

// applyMark is every mark's tail (design §3.7): Changed sorted; the changed
// ids' hits mirrored in one statement; the feeds' and rules' unread counters
// moved by relative SQL; rgen bumped. A hit naming a rule that does not
// exist (corruption only: store check reports it) moves no counter and is
// logged once, rather than failing the mark.
func (t *Tx) applyMark(ctx context.Context, res *MarkResult, rows []markedRow, read bool) error {
	step := int64(1)
	if read {
		step = -1
	}
	perFeed := map[int]int64{}
	for _, r := range rows {
		res.Changed = append(res.Changed, r.id)
		perFeed[r.feed] += step
	}
	slices.Sort(res.Changed)
	if len(res.Changed) > 0 {
		flag := boolInt(read)
		hits, err := t.tx.QueryContext(ctx, markHitsSQL, flag, jsonInts(res.Changed), flag)
		if err != nil {
			return err
		}
		perRule := map[string]int64{}
		for hits.Next() {
			var rule string
			if err := hits.Scan(&rule); err != nil {
				hits.Close()
				return err
			}
			perRule[rule] += step
		}
		if err := hits.Close(); err != nil {
			return err
		}
		if err := hits.Err(); err != nil {
			return err
		}
		for _, feed := range slices.Sorted(maps.Keys(perFeed)) {
			if _, err := t.tx.ExecContext(ctx, `UPDATE feeds SET unread = unread + ? WHERE id = ?`, perFeed[feed], feed); err != nil {
				return err
			}
		}
		var orphans []string
		for _, rule := range slices.Sorted(maps.Keys(perRule)) {
			r, err := t.tx.ExecContext(ctx, `UPDATE watch_rules SET unread = unread + ? WHERE name = ?`, perRule[rule], rule)
			if err != nil {
				return err
			}
			if n, err := r.RowsAffected(); err != nil {
				return err
			} else if n == 0 {
				orphans = append(orphans, rule)
			}
		}
		if len(orphans) > 0 {
			slog.Warn("a mark mirrored watch hits naming rules that do not exist; `drr store check` reports them",
				"rules", orphans)
		}
	}
	rgen, err := t.bump(ctx, "rgen")
	if err != nil {
		return err
	}
	res.RGen = rgen
	return nil
}

// markCounts reads the counts D64 returns, in this transaction, after the
// counter updates.
func (t *Tx) markCounts(ctx context.Context, res *MarkResult, feedsSQL, rulesSQL string, args ...any) error {
	rows, err := t.tx.QueryContext(ctx, feedsSQL, args...)
	if err != nil {
		return err
	}
	for rows.Next() {
		var (
			id int
			n  int64
		)
		if err := rows.Scan(&id, &n); err != nil {
			rows.Close()
			return err
		}
		res.Unread[id] = n
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if err := rows.Err(); err != nil {
		return err
	}
	rules, err := t.tx.QueryContext(ctx, rulesSQL, args...)
	if err != nil {
		return err
	}
	defer rules.Close()
	for rules.Next() {
		var (
			name string
			n    int64
		)
		if err := rules.Scan(&name, &n); err != nil {
			return err
		}
		res.Watch[name] = n
	}
	return rules.Err()
}

// SetSaved adds id to ★ Saved at the end of the queue (max(saved) + 1, via
// articles_saved) or removes it. Saving a saved article keeps its place;
// unsaving an unsaved one is a no-op. found is false when no row has that id
// (step 3 answers 404 for a save). rgen is bumped either way (D52).
func (t *Tx) SetSaved(ctx context.Context, id int64, saved bool) (found bool, rgen int64, err error) {
	if err := t.mustWrite(); err != nil {
		return false, 0, err
	}
	q := saveSQL
	if !saved {
		q = `UPDATE articles SET saved = NULL WHERE id = ?`
	}
	if _, err := t.tx.ExecContext(ctx, q, id); err != nil {
		return false, 0, err
	}
	var n int
	if err := t.tx.QueryRowContext(ctx, `SELECT count(*) FROM articles WHERE id = ?`, id).Scan(&n); err != nil {
		return false, 0, err
	}
	if rgen, err = t.bump(ctx, "rgen"); err != nil {
		return false, 0, err
	}
	return n > 0, rgen, nil
}
