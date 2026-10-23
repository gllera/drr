package engine

import (
	"context"
	"database/sql"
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
	// markCatHitsSQL mirrors a mark into the changed articles' category hits,
	// as markHitsSQL does into their watch hits (D136).
	markCatHitsSQL = `UPDATE category_hits SET read = ? WHERE article_id IN (SELECT value FROM json_each(?)) AND read <> ?
  RETURNING category`
	saveSQL = `UPDATE articles SET saved = (SELECT coalesce(max(saved), 0) + 1 FROM articles WHERE saved IS NOT NULL)
WHERE id = ? AND saved IS NULL`

	// D64's count reads, run after the counter updates in the same
	// transaction: a mark by ids returns the feeds, rules and branches of the
	// NAMED ids that have a row, flipped or not; a lane mark returns every
	// feed, rule and branch (its touched set is the lane, and enumerating a
	// big w: or c: lane's feeds would cost a scan). The branches are the live
	// ones and the sentinel, under NoCategory: a branch whose deletion has
	// begun (gone = 1) is in no state the reader holds (D136).
	// Every branch is one pass over the table (at most a few hundred rows);
	// NOT INDEXED keeps the planner off categories_sibling, which gone = 0
	// alone would select, with a row lookup per branch.
	namedFeedCountsSQL = `SELECT id, unread FROM feeds WHERE id IN
  (SELECT feed_id FROM articles NOT INDEXED WHERE id IN (SELECT value FROM json_each(?1)))`
	namedRuleCountsSQL = `SELECT name, unread FROM watch_rules WHERE name IN
  (SELECT rule FROM watch_hits WHERE article_id IN (SELECT value FROM json_each(?1)))`
	namedCatCountsSQL = `SELECT id, unread FROM categories WHERE gone = 0 AND id IN
  (SELECT category FROM category_hits WHERE article_id IN (SELECT value FROM json_each(?1)))`
	allFeedCountsSQL = `SELECT id, unread FROM feeds`
	allRuleCountsSQL = `SELECT name, unread FROM watch_rules`
	allCatCountsSQL  = `SELECT id, unread FROM categories NOT INDEXED WHERE gone = 0`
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
	LaneCategory: `UPDATE articles NOT INDEXED SET read = 1
  WHERE id IN (SELECT article_id FROM category_hits INDEXED BY category_unread WHERE category = ? AND read = 0 AND article_id <= ?)
    AND read = 0
  RETURNING id, feed_id`,
}

// MarkResult is a mark's outcome (spec §4.1's mark response): the ids whose
// flag flipped (ascending), the new unread counts of the feeds, rules and
// branches the mark covers (D64: those of the named ids that have a row, or
// every feed, rule and branch for a lane mark; Categories carries the
// sentinel's under NoCategory, D136), and this transaction's rgen.
// The maps are never nil.
type MarkResult struct {
	Changed    []int64
	Unread     map[int]int64
	Watch      map[string]int64
	Categories map[int64]int64
	RGen       int64
}

func newMarkResult() MarkResult {
	return MarkResult{Changed: []int64{}, Unread: map[int]int64{}, Watch: map[string]int64{}, Categories: map[int64]int64{}}
}

// markedRow is one row a mark's UPDATE … RETURNING id, feed_id flipped.
type markedRow struct {
	id   int64
	feed int
}

// marked runs a mark UPDATE and drains its RETURNING rows.
func (t *Tx) marked(ctx context.Context, q string, args ...any) ([]markedRow, error) {
	return queryAll(ctx, t.tx, func(rows *sql.Rows, r *markedRow) error { return rows.Scan(&r.id, &r.feed) }, q, args...)
}

// MarkRead sets the read flag of ids. Only rows whose flag differs change (an
// unknown id is ignored, a duplicate counts once). rgen is bumped even when
// nothing flipped (D52). The counts are those of every feed, rule and branch
// that owns or hits a named id with a row (D64), so an id read on another
// device still corrects its badges.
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
	return res, t.markCounts(ctx, &res, namedFeedCountsSQL, namedRuleCountsSQL, namedCatCountsSQL, named)
}

// MarkLane marks read every unread member of the ordered lane l with id ≤
// upto (spec §4.2's POST /api/read/lane), through the same applyMark as
// MarkRead. A token naming no feed, tag, rule or branch marks nothing (rgen
// still moves, D52). Its counts are every feed's, rule's and branch's (D64).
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
	return res, t.markCounts(ctx, &res, allFeedCountsSQL, allRuleCountsSQL, allCatCountsSQL)
}

// applyMark is every mark's tail (design §3.7): Changed sorted; the changed
// ids' watch hits mirrored in one statement and their category hits in
// another (D136); the feeds', rules' and branches' unread counters
// moved by relative SQL; rgen bumped. A mark changes read flags, never a
// lane's membership, so it moves neither gen nor cgen. A hit naming a rule
// or a branch that does not exist (corruption only: store check reports it)
// moves no counter and is logged once, rather than failing the mark.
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
		flag, changed := boolInt(read), jsonInts(res.Changed)
		perRule, err := mirrorHits[string](ctx, t, markHitsSQL, flag, changed, step)
		if err != nil {
			return err
		}
		perCat, err := mirrorHits[int64](ctx, t, markCatHitsSQL, flag, changed, step)
		if err != nil {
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
		var lost []int64
		for _, c := range slices.Sorted(maps.Keys(perCat)) {
			r, err := t.tx.ExecContext(ctx, `UPDATE categories SET unread = unread + ? WHERE id = ?`, perCat[c], c)
			if err != nil {
				return err
			}
			if n, err := r.RowsAffected(); err != nil {
				return err
			} else if n == 0 {
				lost = append(lost, c)
			}
		}
		if len(lost) > 0 {
			slog.Warn("a mark mirrored category hits naming categories that do not exist; `drr store check` reports them",
				"categories", lost)
		}
	}
	rgen, err := t.bump(ctx, "rgen")
	if err != nil {
		return err
	}
	res.RGen = rgen
	return nil
}

// mirrorHits runs a hit mirror (markHitsSQL, markCatHitsSQL: UPDATE …
// RETURNING the hit's rule or branch) over the changed ids and sums step per
// rule or branch.
func mirrorHits[K comparable](ctx context.Context, t *Tx, q string, flag int, changed string, step int64) (map[K]int64, error) {
	rows, err := t.tx.QueryContext(ctx, q, flag, changed, flag)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[K]int64{}
	for rows.Next() {
		var k K
		if err := rows.Scan(&k); err != nil {
			return nil, err
		}
		out[k] += step
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, rows.Close()
}

// markCounts reads the counts D64 returns, in this transaction, after the
// counter updates: the feeds', the rules' and the branches'.
func (t *Tx) markCounts(ctx context.Context, res *MarkResult, feedsSQL, rulesSQL, catsSQL string, args ...any) error {
	if err := readCounts(ctx, t, res.Unread, feedsSQL, args...); err != nil {
		return err
	}
	if err := readCounts(ctx, t, res.Watch, rulesSQL, args...); err != nil {
		return err
	}
	return readCounts(ctx, t, res.Categories, catsSQL, args...)
}

// readCounts runs a count read (SELECT key, unread …) into dst.
func readCounts[K comparable](ctx context.Context, t *Tx, dst map[K]int64, q string, args ...any) error {
	rows, err := t.tx.QueryContext(ctx, q, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var (
			k K
			n int64
		)
		if err := rows.Scan(&k, &n); err != nil {
			return err
		}
		dst[k] = n
	}
	if err := rows.Err(); err != nil {
		return err
	}
	return rows.Close()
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
