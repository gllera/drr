package engine

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"slices"
)

// The sorting writes (D136). A round reads its window and candidates in a read transaction, asks
// the Claude API with no transaction open, then writes the batch's verdicts
// (ApplySorts) and its misses (RecordMisses) in one short write session.
// Both compare the tree version the answer was made under with ctv inside
// their own transaction and write nothing when it moved.
//
// category_sorts holds one row per article the sorter answered or missed,
// tagged with the tree version (ctv) it answered under: state 0 pending
// (missed fewer than SortMissLimit times under tv), 1 sorted under tv, 2
// unsortable under tv. An article with no row was never tried. A row is
// settled only under its own tv: a tree change makes every article a
// candidate again, the unsortable ones included.
//
// Hits: a sorted article holds one category_hits row per answered branch and
// per live ancestor of one, each carrying the article's read flag; an empty
// answer is one hit on the sentinel NoCategory; an unsortable article holds
// none, the sentinel included. Counters move by relative SQL from the hits'
// own DELETE … RETURNING (backend/CLAUDE.md's counter rule), the sentinel's
// like any branch's. Every write that changes hits or counters bumps gen once,
// since the state carries the counts under gen; cgen moves by the rule on
// bumpHitChange.

// SortMissLimit is how many answers may leave an article out, or how many
// times it may fail alone, under one tree version before it is unsortable.
const SortMissLimit = 3

// UnheldTreeVersion is a tree version no category_sorts row holds (ctv
// starts at 0 and only grows): SortCandidates under it is every article in
// the range, whatever its sorts row says, which is how `drr category sort
// --again` picks the articles it re-sorts (D136). Writes always
// go under the real ctv.
const UnheldTreeVersion int64 = -1

// sortUnsortable is category_sorts' unsortable state. The SQL spells the
// states as literals: the partial index category_sorts_unsortable is provable
// only from a literal state = 2.
const sortUnsortable = 2

// sortSorted is category_sorts' sorted state: the articles that hold hits.
const sortSorted = 1

const (
	// sortCandidatesSQL is a round's next batch: a rowid range on articles,
	// newest first, with one primary-key probe of category_sorts per id
	// (TestPlanSorting). NOT INDEXED keeps the planner off articles' indexes.
	sortCandidatesSQL = `SELECT a.id FROM articles a NOT INDEXED WHERE a.id BETWEEN ? AND ?
  AND NOT EXISTS (SELECT 1 FROM category_sorts s WHERE s.article_id = a.id AND s.state <> 0 AND s.tv = ?)
ORDER BY a.id DESC LIMIT ?`
	// sortWindowStartSQL is the lowest id fetched at or after ?1: per feed its
	// first article that recent, by one articles_feed_fetched probe, and the
	// least of those, with no index on fetched_at alone. As fetched_at is
	// non-decreasing in id (D1), a feed's first by fetched_at is its lowest
	// such id; among the imported rows' exceptions it may be a little higher,
	// which only narrows the window by those rows.
	sortWindowStartSQL = `SELECT min((SELECT a.id FROM articles a INDEXED BY articles_feed_fetched
            WHERE a.feed_id = f.id AND a.fetched_at >= ?1 ORDER BY a.fetched_at LIMIT 1)) FROM feeds f`
	// categoryTopSQL is the cgen rule's top: one probe of category_hits'
	// primary key, NULL while no article has a hit.
	categoryTopSQL = `SELECT max(article_id) FROM category_hits`
	// unsortableCountSQL counts through the partial index alone.
	unsortableCountSQL = `SELECT count(*) FROM category_sorts INDEXED BY category_sorts_unsortable WHERE state = 2`

	// sortSourcesSQL is each live article's feed and its feed's tag: one
	// virtual-table scan of the ids, a primary-key probe of articles and one of
	// feeds each (TestPlanCategorySources).
	sortSourcesSQL = `SELECT a.id, a.feed_id, coalesce(f.tag, '') FROM json_each(?) j
JOIN articles a ON a.id = j.value JOIN feeds f ON f.id = a.feed_id`

	sortArticleReadSQL = `SELECT read FROM articles WHERE id = ?`
	sortDeleteHitsSQL  = `DELETE FROM category_hits WHERE article_id = ? RETURNING category, read`
	sortInsertHitSQL   = `INSERT INTO category_hits(article_id, category, read) VALUES (?, ?, ?)`
	sortSortedSQL      = `INSERT INTO category_sorts(article_id, tv, state, misses) VALUES (?, ?, 1, 0)
ON CONFLICT(article_id) DO UPDATE SET tv = excluded.tv, state = 1, misses = 0`
	// sortMissSQL counts one miss: misses + 1 under the row's own tv, else a
	// fresh count of 1 under the new one; reaching ?3 (SortMissLimit) makes
	// the row unsortable. Every right-hand side reads the row as it was.
	sortMissSQL = `INSERT INTO category_sorts(article_id, tv, state, misses) VALUES (?1, ?2, iif(1 >= ?3, 2, 0), 1)
ON CONFLICT(article_id) DO UPDATE SET
  misses = iif(tv = excluded.tv, misses + 1, 1),
  state = iif(iif(tv = excluded.tv, misses + 1, 1) >= ?3, 2, 0),
  tv = excluded.tv
RETURNING state`
	// sortMissFreshSQL counts an again run's first miss of an article
	// (RecordMissesAgain): a fresh count of 1 under ?2 whatever the row held,
	// a row unsortable under ?2 included.
	sortMissFreshSQL = `INSERT INTO category_sorts(article_id, tv, state, misses) VALUES (?1, ?2, iif(1 >= ?3, 2, 0), 1)
ON CONFLICT(article_id) DO UPDATE SET misses = 1, state = iif(1 >= ?3, 2, 0), tv = excluded.tv
RETURNING state`
)

// SortVerdict is the model's answer for one article: the branches it named,
// none meaning "No category".
type SortVerdict struct {
	ID         int64
	Categories []int64
}

// ArticleSource is where an article comes from, which decides the category
// branch that claims it (D137): its feed and the feed's tag.
type ArticleSource struct {
	Feed int64
	Tag  string
}

// SortSources maps each id to its article's feed and tag. An id whose article
// no longer exists is absent. A read: it runs on Store.Read.
func (t *Tx) SortSources(ctx context.Context, ids []int64) (map[int64]ArticleSource, error) {
	type row struct {
		id int64
		ArticleSource
	}
	rows, err := queryAll(ctx, t.tx, func(r *sql.Rows, v *row) error { return r.Scan(&v.id, &v.Feed, &v.Tag) },
		sortSourcesSQL, jsonInts(ids))
	if err != nil {
		return nil, fmt.Errorf("sort sources: %w", err)
	}
	out := make(map[int64]ArticleSource, len(rows))
	for _, r := range rows {
		out[r.id] = r.ArticleSource
	}
	return out, nil
}

// SortWindowStart is the lowest article id fetched at or after since; ok is
// false when no article is that recent. A read: it runs on Store.Read.
func (t *Tx) SortWindowStart(ctx context.Context, since int64) (id int64, ok bool, err error) {
	var v sql.NullInt64
	if err := t.tx.QueryRowContext(ctx, sortWindowStartSQL, since).Scan(&v); err != nil {
		return 0, false, fmt.Errorf("sort window: %w", err)
	}
	return v.Int64, v.Valid, nil
}

// SortCandidates is up to limit article ids in [from, upto], newest first,
// that are not settled under tv: never tried, pending, or sorted or
// unsortable under another tree version (under UnheldTreeVersion, every
// article in the range). A read: it runs on Store.Read.
func (t *Tx) SortCandidates(ctx context.Context, from, upto, tv int64, limit int) ([]int64, error) {
	if limit < 1 {
		return nil, fmt.Errorf("sort candidates: a limit of %d, want at least 1", limit)
	}
	ids, err := queryAll(ctx, t.tx, func(r *sql.Rows, id *int64) error { return r.Scan(id) },
		sortCandidatesSQL, from, upto, tv, limit)
	if err != nil {
		return nil, fmt.Errorf("sort candidates: %w", err)
	}
	return ids, nil
}

// UnsortableCount is the number of articles recorded unsortable, under any
// tree version (the health readout's count).
func (t *Tx) UnsortableCount(ctx context.Context) (int64, error) {
	var n int64
	if err := t.tx.QueryRowContext(ctx, unsortableCountSQL).Scan(&n); err != nil {
		return 0, fmt.Errorf("unsortable count: %w", err)
	}
	return n, nil
}

// ApplySorts writes a batch's verdicts answered under tree version tv. When
// tv is no longer the store's ctv (the tree changed while the model ran) it
// writes nothing and reports stale, so no hit names a branch the answer did
// not see. Otherwise, per verdict whose article still exists (one deleted
// since the round's read is skipped, leaving no orphan hit or sorts row):
// its hits are replaced by the verdict's set — each named live branch with
// its live ancestors, a gone or unknown id dropped, and the sentinel alone
// when nothing is left — each carrying the article's read flag, and its
// sorts row becomes sorted under tv. applied counts the verdicts written.
func (t *Tx) ApplySorts(ctx context.Context, tv int64, vs []SortVerdict) (applied int, stale bool, err error) {
	if err := t.mustWrite(); err != nil {
		return 0, false, err
	}
	cur, err := t.CategoryTreeVersion(ctx)
	if err != nil {
		return 0, false, err
	}
	if cur != tv {
		return 0, true, nil
	}
	if len(vs) == 0 {
		return 0, false, nil
	}
	top, err := t.categoryTop(ctx)
	if err != nil {
		return 0, false, err
	}
	d := newDeltas()
	applied, changed, reached, err := t.writeVerdicts(ctx, tv, vs, top, d)
	if err != nil {
		return 0, false, err
	}
	if err := d.apply(ctx, t.tx); err != nil {
		return 0, false, err
	}
	if err := t.bumpHitChange(ctx, changed || d.catsMoved(), reached); err != nil {
		return 0, false, err
	}
	return applied, false, nil
}

// writeVerdicts is ApplySorts' write, shared with the miss fallback
// (D137) so both give identical hits, roll-up and sorted state: it
// replaces each verdict's article's hits and sorts row, adding the counter
// moves to d and reporting whether a hit set changed and whether one did at
// or below top. The caller has checked tv against ctv, and applies d and
// bumps.
func (t *Tx) writeVerdicts(ctx context.Context, tv int64, vs []SortVerdict, top catTop, d *deltas) (applied int, changed, reached bool, err error) {
	cats, err := t.Categories(ctx)
	if err != nil {
		return 0, false, false, err
	}
	anc := CategoryAncestors(cats)
	st, err := t.prepareSortStmts(ctx, sortSortedSQL)
	if err != nil {
		return 0, false, false, err
	}
	defer st.close()
	for _, v := range vs {
		read, ok, err := st.articleRead(ctx, v.ID)
		if err != nil {
			return 0, false, false, err
		}
		if !ok {
			continue
		}
		old, err := st.dropHits(ctx, v.ID, d)
		if err != nil {
			return 0, false, false, err
		}
		set := verdictSet(v.Categories, anc)
		for _, c := range set {
			if _, err := st.insertHit.ExecContext(ctx, v.ID, c, boolInt(read)); err != nil {
				return 0, false, false, fmt.Errorf("article %d: category hit %d: %w", v.ID, c, err)
			}
			cd := d.cat(c)
			cd.total++
			if !read {
				cd.unread++
			}
		}
		if !slices.Equal(old, set) {
			changed = true
			reached = reached || top.reaches(v.ID)
		}
		if _, err := st.upsert.ExecContext(ctx, v.ID, tv); err != nil {
			return 0, false, false, fmt.Errorf("article %d: sorts row: %w", v.ID, err)
		}
		applied++
	}
	return applied, changed, reached, nil
}

// RecordMisses counts one miss for each id (left out of an answer, or failing
// alone) under tree version tv. When tv is no longer the store's ctv it
// writes nothing and reports stale, as ApplySorts does: tv was read before
// this transaction began, and a miss against an older tree must neither
// count against the new one nor drop an article's hits. Otherwise the count
// restarts at 1 when the row was tagged with another version, and the row
// turns unsortable on reaching SortMissLimit, losing its hits (the
// sentinel's included) with their counters. An id with no article is
// skipped. unsortable lists the ids that are unsortable after this call, in
// input order, for the caller's WARN. An id that reaches the limit and has an
// entry in fallback is not unsortable: in the same transaction it is sorted as
// the verdict [fallback[id]], the hits, roll-up and counters ApplySorts writes
// (D137). A nil map is none.
func (t *Tx) RecordMisses(ctx context.Context, tv int64, ids []int64, fallback map[int64]int64) (unsortable []int64, stale bool, err error) {
	return t.recordMisses(ctx, tv, ids, nil, fallback)
}

// RecordMissesAgain is RecordMisses for `drr category sort --again`
// (D136), whose run gives every article of its range
// SortMissLimit chances counted from zero: each id in first is missed for the
// first time in the run, so its count restarts at 1 under tv whatever its row
// held. Without the restart an article already unsortable under tv would be
// unsortable again after one miss, and a pending one would get fewer chances
// than the limit. An id of first is restarted once; a repeat of it in ids
// counts as RecordMisses does.
func (t *Tx) RecordMissesAgain(ctx context.Context, tv int64, ids, first []int64, fallback map[int64]int64) (unsortable []int64, stale bool, err error) {
	return t.recordMisses(ctx, tv, ids, first, fallback)
}

func (t *Tx) recordMisses(ctx context.Context, tv int64, ids, first []int64, fallback map[int64]int64) (unsortable []int64, stale bool, err error) {
	if err := t.mustWrite(); err != nil {
		return nil, false, err
	}
	cur, err := t.CategoryTreeVersion(ctx)
	if err != nil {
		return nil, false, err
	}
	if cur != tv {
		return nil, true, nil
	}
	if len(ids) == 0 {
		return nil, false, nil
	}
	top, err := t.categoryTop(ctx)
	if err != nil {
		return nil, false, err
	}
	st, err := t.prepareSortStmts(ctx, sortMissSQL)
	if err != nil {
		return nil, false, err
	}
	defer st.close()
	restart := make(map[int64]bool, len(first))
	for _, id := range first {
		restart[id] = true
	}
	var fresh *sql.Stmt
	if len(restart) > 0 {
		if fresh, err = t.tx.PrepareContext(ctx, sortMissFreshSQL); err != nil {
			return nil, false, fmt.Errorf("prepare sorting statement: %w", err)
		}
		defer fresh.Close()
	}
	d := newDeltas()
	var changed, reached bool
	var fell []SortVerdict
	for _, id := range ids {
		if _, ok, err := st.articleRead(ctx, id); err != nil {
			return nil, false, err
		} else if !ok {
			continue
		}
		upsert := st.upsert
		if restart[id] {
			upsert = fresh
			delete(restart, id)
		}
		var state int
		if err := upsert.QueryRowContext(ctx, id, tv, SortMissLimit).Scan(&state); err != nil {
			return nil, false, fmt.Errorf("article %d: sorts row: %w", id, err)
		}
		if state != sortUnsortable {
			continue
		}
		if branch, ok := fallback[id]; ok {
			// Placed, not unsortable: the verdict path below replaces its hits.
			fell = append(fell, SortVerdict{ID: id, Categories: []int64{branch}})
			continue
		}
		unsortable = append(unsortable, id)
		old, err := st.dropHits(ctx, id, d)
		if err != nil {
			return nil, false, err
		}
		if len(old) > 0 {
			changed = true
			reached = reached || top.reaches(id)
		}
	}
	if len(fell) > 0 {
		_, c, r, err := t.writeVerdicts(ctx, tv, fell, top, d)
		if err != nil {
			return nil, false, err
		}
		changed, reached = changed || c, reached || r
	}
	if err := d.apply(ctx, t.tx); err != nil {
		return nil, false, err
	}
	if err := t.bumpHitChange(ctx, changed || d.catsMoved(), reached); err != nil {
		return nil, false, err
	}
	return unsortable, false, nil
}

// verdictSet is the hit set a verdict's branches give, ascending: each live
// branch with its live ancestors (anc, from CategoryAncestors). A branch
// that is gone or unknown is dropped; when nothing is left (an empty answer
// included) the set is the sentinel alone, "No category".
func verdictSet(branches []int64, anc map[int64][]int64) []int64 {
	set := map[int64]bool{}
	for _, b := range branches {
		for _, a := range anc[b] {
			set[a] = true
		}
	}
	if len(set) == 0 {
		return []int64{NoCategory}
	}
	return slices.Sorted(maps.Keys(set))
}

// catTop is the highest article_id in category_hits at the call's start; ok
// is false while no article has a hit.
type catTop struct {
	id int64
	ok bool
}

// reaches reports whether a hit change of article id is at or below the top:
// one the reader's lane window would not see by paging newer. The
// top itself counts: a re-sort that takes a lane's newest member out of it is
// invisible to paging newer too.
func (c catTop) reaches(id int64) bool { return c.ok && id <= c.id }

func (t *Tx) categoryTop(ctx context.Context) (catTop, error) {
	var v sql.NullInt64
	if err := t.tx.QueryRowContext(ctx, categoryTopSQL).Scan(&v); err != nil {
		return catTop{}, fmt.Errorf("category hits' top: %w", err)
	}
	return catTop{id: v.Int64, ok: v.Valid}, nil
}

// bumpHitChange bumps gen when a write changed category hits or counters (the
// state's counts and lanes move with gen), and cgen when it added or removed
// a hit of an article at or below the highest article_id category_hits held
// at the call's start (D136). The reader's lane window
// only pages newer after a refresh; a category lane also changes below its
// top (a backlog sorted newest first over several writes, a retried miss, a
// re-sort), and cgen tells the reader to reopen it. A round's batch newer
// than everything sorted, or a verdict that leaves a hit set unchanged, moves
// neither.
func (t *Tx) bumpHitChange(ctx context.Context, changed, reached bool) error {
	if changed {
		if _, err := t.bump(ctx, "gen"); err != nil {
			return err
		}
	}
	if reached {
		if _, err := t.bump(ctx, "cgen"); err != nil {
			return err
		}
	}
	return nil
}

// sortStmts are a sorting write's per-article statements, compiled once per
// call: the driver has no statement cache (InsertArticles' note).
type sortStmts struct {
	read, deleteHits, insertHit, upsert *sql.Stmt
}

// prepareSortStmts compiles the shared statements and upsertSQL, the call's
// sorts-row write.
func (t *Tx) prepareSortStmts(ctx context.Context, upsertSQL string) (*sortStmts, error) {
	st := &sortStmts{}
	for _, p := range []struct {
		dst **sql.Stmt
		sql string
	}{
		{&st.read, sortArticleReadSQL}, {&st.deleteHits, sortDeleteHitsSQL},
		{&st.insertHit, sortInsertHitSQL}, {&st.upsert, upsertSQL},
	} {
		s, err := t.tx.PrepareContext(ctx, p.sql)
		if err != nil {
			st.close()
			return nil, fmt.Errorf("prepare sorting statement: %w", err)
		}
		*p.dst = s
	}
	return st, nil
}

func (st *sortStmts) close() {
	for _, s := range []*sql.Stmt{st.read, st.deleteHits, st.insertHit, st.upsert} {
		if s != nil {
			_ = s.Close()
		}
	}
}

// articleRead is article id's read flag; ok is false when it has no row.
func (st *sortStmts) articleRead(ctx context.Context, id int64) (read, ok bool, err error) {
	err = st.read.QueryRowContext(ctx, id).Scan(&read)
	switch {
	case err == nil:
		return read, true, nil
	case errors.Is(err, sql.ErrNoRows):
		return false, false, nil
	}
	return false, false, fmt.Errorf("article %d: %w", id, err)
}

// dropHits deletes article id's category hits, takes them off their
// branches' counters in d, and returns their categories, ascending.
func (st *sortStmts) dropHits(ctx context.Context, id int64, d *deltas) ([]int64, error) {
	rows, err := st.deleteHits.QueryContext(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("article %d: delete category hits: %w", id, err)
	}
	var old []int64
	for rows.Next() {
		var (
			c    int64
			read bool
		)
		if err := rows.Scan(&c, &read); err != nil {
			rows.Close()
			return nil, err
		}
		cd := d.cat(c)
		cd.total--
		if !read {
			cd.unread--
		}
		old = append(old, c)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	slices.Sort(old)
	return old, nil
}
