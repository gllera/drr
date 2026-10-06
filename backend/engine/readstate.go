package engine

import (
	"context"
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
)

// MarkResult is a mark's outcome: the ids whose flag flipped (ascending), the
// new unread counts of the feeds and rules the mark touched, and this
// transaction's rgen (spec §4.1's mark response).
type MarkResult struct {
	Changed []int64
	Unread  map[int]int64
	Watch   map[string]int64
	RGen    int64
}

// MarkRead sets the read flag of ids. Only rows whose flag differs change (an
// unknown id is ignored, a duplicate counts once); their hits are mirrored in
// one statement; the feeds' and rules' unread counters move by relative SQL.
// rgen is bumped even when nothing flipped (D52).
func (t *Tx) MarkRead(ctx context.Context, ids []int64, read bool) (MarkResult, error) {
	res := MarkResult{Changed: []int64{}, Unread: map[int]int64{}, Watch: map[string]int64{}}
	if err := t.mustWrite(); err != nil {
		return res, err
	}
	flag, step := boolInt(read), int64(1)
	if read {
		step = -1
	}
	rows, err := t.tx.QueryContext(ctx, markArticlesSQL, flag, jsonInts(ids), flag)
	if err != nil {
		return res, err
	}
	perFeed := map[int]int64{}
	for rows.Next() {
		var (
			id   int64
			feed int
		)
		if err := rows.Scan(&id, &feed); err != nil {
			rows.Close()
			return res, err
		}
		res.Changed = append(res.Changed, id)
		perFeed[feed] += step
	}
	if err := rows.Close(); err != nil {
		return res, err
	}
	if err := rows.Err(); err != nil {
		return res, err
	}
	slices.Sort(res.Changed)
	if len(res.Changed) > 0 {
		perRule := map[string]int64{}
		hits, err := t.tx.QueryContext(ctx, markHitsSQL, flag, jsonInts(res.Changed), flag)
		if err != nil {
			return res, err
		}
		for hits.Next() {
			var rule string
			if err := hits.Scan(&rule); err != nil {
				hits.Close()
				return res, err
			}
			perRule[rule] += step
		}
		if err := hits.Close(); err != nil {
			return res, err
		}
		if err := hits.Err(); err != nil {
			return res, err
		}
		for _, feed := range slices.Sorted(maps.Keys(perFeed)) {
			var n int64
			if err := t.tx.QueryRowContext(ctx, `UPDATE feeds SET unread = unread + ? WHERE id = ? RETURNING unread`,
				perFeed[feed], feed).Scan(&n); err != nil {
				return res, err
			}
			res.Unread[feed] = n
		}
		for _, rule := range slices.Sorted(maps.Keys(perRule)) {
			var n int64
			if err := t.tx.QueryRowContext(ctx, `UPDATE watch_rules SET unread = unread + ? WHERE name = ? RETURNING unread`,
				perRule[rule], rule).Scan(&n); err != nil {
				return res, err
			}
			res.Watch[rule] = n
		}
	}
	rgen, err := t.bump(ctx, "rgen")
	if err != nil {
		return res, err
	}
	res.RGen = rgen
	return res, nil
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
