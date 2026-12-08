package engine

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"math"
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
// bumpHitChange, and tgen with every tier change (writeVerdicts,
// D189).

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
	// sortClaimedCandidatesSQL is a round's next batch, over the claimed
	// feeds ?1 (a JSON array, D138) and driven by them: per feed one
	// articles_feed range, a category_sorts probe per article, then the sort
	// for the order (TestPlanCategoryOptIn). An unclaimed article is never
	// read, so however many are newer the claimed ones are found in the first
	// batch.
	sortClaimedCandidatesSQL = `SELECT a.id FROM json_each(?1) j CROSS JOIN articles a INDEXED BY articles_feed ON a.feed_id = j.value
WHERE a.id BETWEEN ?2 AND ?3
  AND NOT EXISTS (SELECT 1 FROM category_sorts s WHERE s.article_id = a.id AND s.state <> 0 AND s.tv = ?4)
ORDER BY a.id DESC LIMIT ?5`
	// sortUnsettledSQL is the ids of ?1 (a JSON array) whose article exists
	// and is not settled under ?2, sortClaimedCandidatesSQL's test for a set of
	// known ids: one virtual-table scan of them, a rowid probe of articles and
	// a category_sorts probe each (TestPlanCategoryOptIn).
	sortUnsettledSQL = `SELECT a.id FROM json_each(?1) j JOIN articles a ON a.id = j.value
WHERE NOT EXISTS (SELECT 1 FROM category_sorts s WHERE s.article_id = a.id AND s.state <> 0 AND s.tv = ?2)`
	// feedClaimed is a feed f's claim (D138): a category_sources
	// primary-key probe for the feed's own and one for its tag's, under the
	// tree or a live branch. An empty tag is never claimed, as the sorter's
	// scope index has it (D137).
	feedClaimed = `(EXISTS (SELECT 1 FROM category_sources s WHERE s.src = 'f:' || f.id AND ` + sourceHolderLive + `)
  OR (f.tag <> '' AND EXISTS (SELECT 1 FROM category_sources s WHERE s.src = 't:' || f.tag AND ` + sourceHolderLive + `)))`
	// claimedFeedsSQL is the feeds a source claims (D138): one scan of
	// feeds (~600 rows), each with feedClaimed's probes.
	claimedFeedsSQL = `SELECT f.id FROM feeds f
WHERE ` + feedClaimed + `
ORDER BY f.id`
	// feedClaimedSQL is whether feed ?1 is claimed: claimedFeedsSQL's test
	// for one feed, its row by its primary key, which a sorting write asks
	// once per distinct feed of its articles (sortStmts.claimed).
	feedClaimedSQL = `SELECT EXISTS (SELECT 1 FROM feeds f WHERE f.id = ?1 AND ` + feedClaimed + `)`
	// sourcesHeldSQL is the lowest source key, NULL when the store holds no
	// source: one end of category_sources' primary key. A sorting write
	// checks claims only when it is not NULL (prepareSortStmts).
	sourcesHeldSQL = `SELECT min(src) FROM category_sources`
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

	// sortArticleReadSQL is an article's read flag, which its hits carry,
	// its tier, the bucket their unread counters move in (D189), and
	// its feed, whose claim a write checks (D138).
	sortArticleReadSQL = `SELECT read, tier, feed_id FROM articles WHERE id = ?`
	// sortSetTierSQL writes an article's tier and returns its feed, whose
	// buckets an unread article's change moves (D189): one
	// primary-key probe.
	sortSetTierSQL = `UPDATE articles SET tier = ? WHERE id = ? RETURNING feed_id`
	// sortUnreadRulesSQL is the rules an article's unread watch hits name,
	// whose buckets its tier change moves (D189): one
	// watch_hits primary-key range.
	sortUnreadRulesSQL = `SELECT rule FROM watch_hits WHERE article_id = ? AND read = 0`
	// sortTierWatchHitsSQL and sortTierCatHitsSQL mirror an article's new
	// tier ?1 into its hits, read or unread (D203): the hits'
	// tiered twins are what a w: or c: lane under a threshold reads. One
	// primary-key range each; a hit that already holds it (inserted with
	// it in this write) is left alone.
	sortTierWatchHitsSQL = `UPDATE watch_hits SET tier = ?1 WHERE article_id = ?2 AND tier IS NOT ?1`
	sortTierCatHitsSQL   = `UPDATE category_hits SET tier = ?1 WHERE article_id = ?2 AND tier IS NOT ?1`
	// sortHitsSQL is an article's hits as they stand, which a verdict
	// that leaves them so does not rewrite (writeVerdicts).
	sortHitsSQL       = `SELECT category, read FROM category_hits WHERE article_id = ?`
	sortDeleteHitsSQL = `DELETE FROM category_hits WHERE article_id = ? RETURNING category, read`
	sortInsertHitSQL  = `INSERT INTO category_hits(article_id, category, read, tier) VALUES (?, ?, ?, ?)`
	sortSortedSQL     = `INSERT INTO category_sorts(article_id, tv, state, misses) VALUES (?, ?, 1, 0)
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
	// (RecordMisses' first): a fresh count of 1 under ?2 whatever the row held,
	// a row unsortable under ?2 included.
	sortMissFreshSQL = `INSERT INTO category_sorts(article_id, tv, state, misses) VALUES (?1, ?2, iif(1 >= ?3, 2, 0), 1)
ON CONFLICT(article_id) DO UPDATE SET misses = 1, state = iif(1 >= ?3, 2, 0), tv = excluded.tv
RETURNING state`
)

// SortVerdict is the model's answer for one article: the branches it named,
// none meaning "No category", and the relevance tier it judged
// (D189): nil when the call asked for none (no profile), and for
// a placement by code, which has no call. The tier a write stores is
// verdictTier's.
type SortVerdict struct {
	ID         int64
	Categories []int64
	Tier       *int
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
// article in the range), of the feeds in claimed (ClaimedFeeds, D138):
// an article no source claims is never a candidate, so an empty or nil
// claimed set has none, and nothing is read. A read: it runs on Store.Read.
func (t *Tx) SortCandidates(ctx context.Context, from, upto, tv int64, limit int, claimed []int64) ([]int64, error) {
	if limit < 1 {
		return nil, fmt.Errorf("sort candidates: a limit of %d, want at least 1", limit)
	}
	if len(claimed) == 0 {
		return nil, nil
	}
	feeds := slices.Compact(slices.Sorted(slices.Values(claimed)))
	ids, err := queryAll(ctx, t.tx, func(r *sql.Rows, id *int64) error { return r.Scan(id) },
		sortClaimedCandidatesSQL, jsonInts(feeds), from, upto, tv, limit)
	if err != nil {
		return nil, fmt.Errorf("sort candidates: %w", err)
	}
	return ids, nil
}

// SortUnsettled is the ids among ids whose article exists and is not settled
// under tv (under UnheldTreeVersion, every one whose article exists), in no
// particular order: SortCandidates' test for articles a caller already
// knows, in one statement. A read: it runs on Store.Read.
func (t *Tx) SortUnsettled(ctx context.Context, ids []int64, tv int64) ([]int64, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	out, err := queryAll(ctx, t.tx, func(r *sql.Rows, id *int64) error { return r.Scan(id) }, sortUnsettledSQL, jsonInts(ids), tv)
	if err != nil {
		return nil, fmt.Errorf("sort unsettled: %w", err)
	}
	return out, nil
}

// ClaimedFeeds is the feeds whose articles are sorted at all (D138),
// ascending and never nil: each feed an f: source names and each feed whose
// tag a t: source names, the tree's or a live branch's. A read or a write.
func (t *Tx) ClaimedFeeds(ctx context.Context) ([]int64, error) {
	ids, err := queryAll(ctx, t.tx, func(r *sql.Rows, id *int64) error { return r.Scan(id) }, claimedFeedsSQL)
	if err != nil {
		return nil, fmt.Errorf("claimed feeds: %w", err)
	}
	if ids == nil {
		ids = []int64{}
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
// since the round's read is skipped, leaving no orphan hit or sorts row) and
// whose feed a source still claims (one unclaimed since is skipped alike,
// sortStmts.claimed: a retag moves no ctv, and another process's release may
// already have passed the article, so a hit written now would never be
// released, D138):
// its hits are replaced by the verdict's set — each named live branch with
// its live ancestors, a gone or unknown id dropped, and the sentinel alone
// when nothing is left — each carrying the article's read flag, its tier
// becomes verdictTier's when that is one (D189), and its sorts
// row becomes sorted under tv. applied counts the verdicts written. A
// verdict's tier outside 0..3 is an error, and nothing is written.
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

// verdictTier is the tier a sorting write stores for verdict v
// (D189, the relevance design's §4.2), cats being the live tree:
// the highest effective fixed tier (EffectiveTier: a branch's own, else its
// nearest ancestor's) among the branches v names, when any has one, since a
// branch's fixed tier wins over the model's judgment; else v.Tier, the
// model's, which a "No category" verdict (no branch) carries too; else nil,
// which leaves the article's stored tier as it is. A placement by code (a
// leaf scope, a miss's fallback, D137) names its scope with no tier of its
// own, so it takes the scope's fixed tier or leaves the article as it was:
// there is no tier-only call.
func verdictTier(cats []Category, v SortVerdict) *int {
	var best *int
	for _, b := range v.Categories {
		if f := EffectiveTier(cats, b); f != nil && (best == nil || *f > *best) {
			best = f
		}
	}
	if best != nil {
		return best
	}
	return v.Tier
}

// writeVerdicts is ApplySorts' write, shared with the miss fallback
// (D137) so both give identical hits, roll-up, tier and sorted state: it
// replaces each verdict's article's hits and sorts row and writes its tier
// (verdictTier, D189), adding the counter moves to d and
// reporting whether a hit set or a tier changed (changed, for gen: the
// state's buckets and a card's tier move with a tier) and whether a hit set
// did at or below top (reached, for cgen: a tier change alone leaves every
// lane's hits as they were). The caller has checked tv against ctv, and
// applies d and bumps gen and cgen; a tier change bumps tgen here, whatever
// the article's id (a thresholded lane's top need not hold a hit, so top is
// no bound for it). An article whose hits already are the verdict's set,
// each with the article's read flag, keeps them as they are: deleting and
// inserting the same rows would move every counter by zero, change no hit
// set and cost each index a delete and an insert, which a tree edit's
// re-sort, answering most articles as before, would pay thousands of times
// under the write lock. Its tier change alone then moves its branches'
// buckets.
func (t *Tx) writeVerdicts(ctx context.Context, tv int64, vs []SortVerdict, top catTop, d *deltas) (applied int, changed, reached bool, err error) {
	for _, v := range vs {
		if !validTier(v.Tier) {
			return 0, false, false, fmt.Errorf("article %d: tier %d is not a tier (0 to 3)", v.ID, *v.Tier)
		}
	}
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
	for _, p := range []struct {
		dst **sql.Stmt
		sql string
	}{{&st.tier, sortSetTierSQL}, {&st.rules, sortUnreadRulesSQL},
		{&st.watchTiers, sortTierWatchHitsSQL}, {&st.catTiers, sortTierCatHitsSQL}} {
		if *p.dst, err = t.tx.PrepareContext(ctx, p.sql); err != nil {
			return 0, false, false, fmt.Errorf("prepare sorting statement: %w", err)
		}
	}
	hits, err := t.tx.PrepareContext(ctx, sortHitsSQL)
	if err != nil {
		return 0, false, false, fmt.Errorf("prepare sorting statement: %w", err)
	}
	defer hits.Close()
	for _, v := range vs {
		read, tier, ok, err := st.articleRead(ctx, v.ID)
		if err != nil {
			return 0, false, false, err
		}
		if !ok {
			continue
		}
		set := verdictSet(v.Categories, anc)
		next := tier // the tier the article holds after the write
		retier := false
		if vt := verdictTier(cats, v); vt != nil && (tier == nil || *tier != *vt) {
			next, retier = vt, true
		}
		same, err := holdsHits(ctx, hits, v.ID, set, read)
		if err != nil {
			return 0, false, false, err
		}
		if !same {
			// The old hits leave their old tier's bucket, the new ones join
			// the new tier's.
			old, err := st.dropHits(ctx, v.ID, tier, d)
			if err != nil {
				return 0, false, false, err
			}
			for _, c := range set {
				if _, err := st.insertHit.ExecContext(ctx, v.ID, c, boolInt(read), next); err != nil {
					return 0, false, false, fmt.Errorf("article %d: category hit %d: %w", v.ID, c, err)
				}
				cd := d.cat(c)
				cd.total++
				if !read {
					cd.addUnread(1, next)
				}
			}
			if !slices.Equal(old, set) {
				changed = true
				reached = reached || top.reaches(v.ID)
			}
		} else if retier && !read {
			for _, c := range set {
				moveTier(d.cat(c), tier, next)
			}
		}
		if retier {
			if err := st.writeTier(ctx, v.ID, read, tier, next, d); err != nil {
				return 0, false, false, err
			}
			// tgen moves with every tier change, at any id: a lane under a
			// threshold gains or loses this article wherever it sits, and
			// the reader reopens such a lane when tgen moves (D189).
			if _, err := t.bump(ctx, "tgen"); err != nil {
				return 0, false, false, err
			}
			changed = true
		}
		if _, err := st.upsert.ExecContext(ctx, v.ID, tv); err != nil {
			return 0, false, false, fmt.Errorf("article %d: sorts row: %w", v.ID, err)
		}
		applied++
	}
	return applied, changed, reached, nil
}

// moveTier moves one unread article from tier from's bucket to tier to's
// on a counted row (D189): unread is left as it is.
func moveTier(r *ruleDelta, from, to *int) {
	r.addUnread(-1, from)
	r.addUnread(1, to)
}

// RecordMisses counts one miss for each id (left out of an answer, or failing
// alone) under tree version tv. When tv is no longer the store's ctv it
// writes nothing and reports stale, as ApplySorts does: tv was read before
// this transaction began, and a miss against an older tree must neither
// count against the new one nor drop an article's hits. Otherwise the count
// restarts at 1 when the row was tagged with another version, and the row
// turns unsortable on reaching SortMissLimit, losing its hits (the
// sentinel's included) with their counters. An id with no article, or whose
// feed no source claims any more, is skipped, as ApplySorts skips one.
// unsortable lists the ids that are unsortable after this call, in
// input order, for the caller's WARN. An id that reaches the limit and has an
// entry in fallback is not unsortable: in the same transaction it is sorted as
// the verdict [fallback[id]], the hits, roll-up and counters ApplySorts writes
// (D137), and placed lists those ids, ascending, once each. A nil map
// is none.
//
// first is for `drr category sort --again` (D136), whose run gives
// every article of its range SortMissLimit chances counted from zero: each
// id in first is missed for the first time in the run, so its count restarts
// at 1 under tv whatever its row held. Without the restart an article already
// unsortable under tv would be unsortable again after one miss, and a pending
// one would get fewer chances than the limit. An id of first is restarted
// once; a repeat of it in ids counts as any other miss. Any other run passes
// nil.
func (t *Tx) RecordMisses(ctx context.Context, tv int64, ids, first []int64, fallback map[int64]int64) (unsortable, placed []int64, stale bool, err error) {
	if err := t.mustWrite(); err != nil {
		return nil, nil, false, err
	}
	cur, err := t.CategoryTreeVersion(ctx)
	if err != nil {
		return nil, nil, false, err
	}
	if cur != tv {
		return nil, nil, true, nil
	}
	if len(ids) == 0 {
		return nil, nil, false, nil
	}
	top, err := t.categoryTop(ctx)
	if err != nil {
		return nil, nil, false, err
	}
	st, err := t.prepareSortStmts(ctx, sortMissSQL)
	if err != nil {
		return nil, nil, false, err
	}
	defer st.close()
	restart := make(map[int64]bool, len(first))
	for _, id := range first {
		restart[id] = true
	}
	var fresh *sql.Stmt
	if len(restart) > 0 {
		if fresh, err = t.tx.PrepareContext(ctx, sortMissFreshSQL); err != nil {
			return nil, nil, false, fmt.Errorf("prepare sorting statement: %w", err)
		}
		defer fresh.Close()
	}
	d := newDeltas()
	var changed, reached bool
	var fell []SortVerdict
	for _, id := range ids {
		_, tier, ok, err := st.articleRead(ctx, id)
		if err != nil {
			return nil, nil, false, err
		}
		if !ok {
			continue
		}
		upsert := st.upsert
		if restart[id] {
			upsert = fresh
			delete(restart, id)
		}
		var state int
		if err := upsert.QueryRowContext(ctx, id, tv, SortMissLimit).Scan(&state); err != nil {
			return nil, nil, false, fmt.Errorf("article %d: sorts row: %w", id, err)
		}
		if state != sortUnsortable {
			continue
		}
		if branch, ok := fallback[id]; ok {
			// Placed, not unsortable: the verdict path below replaces its hits.
			fell = append(fell, SortVerdict{ID: id, Categories: []int64{branch}})
			placed = append(placed, id)
			continue
		}
		unsortable = append(unsortable, id)
		old, err := st.dropHits(ctx, id, tier, d)
		if err != nil {
			return nil, nil, false, err
		}
		if len(old) > 0 {
			changed = true
			reached = reached || top.reaches(id)
		}
	}
	if len(fell) > 0 {
		_, c, r, err := t.writeVerdicts(ctx, tv, fell, top, d)
		if err != nil {
			return nil, nil, false, err
		}
		changed, reached = changed || c, reached || r
	}
	if err := d.apply(ctx, t.tx); err != nil {
		return nil, nil, false, err
	}
	if err := t.bumpHitChange(ctx, changed || d.catsMoved(), reached); err != nil {
		return nil, nil, false, err
	}
	// An id missed twice in ids may reach the limit twice.
	slices.Sort(placed)
	return unsortable, slices.Compact(placed), false, nil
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

// removedHit is one category hit a DELETE … RETURNING took, with its
// article's tier (D189).
type removedHit struct {
	article, category int64
	read              bool
	tier              *int
}

// hitTierSQL is a category_hits RETURNING clause's article tier
// (D189): one articles primary-key probe per hit, NULL for a hit
// whose article is gone, which store check counts as unscored too.
const hitTierSQL = `(SELECT a.tier FROM articles a WHERE a.id = category_hits.article_id)`

// deleteHits runs q, a DELETE of category_hits … RETURNING article_id,
// category, read and the article's tier (hitTierSQL), and takes each hit it
// removed off its category's counters in d, unread from its tier's bucket:
// the relative moves backend/CLAUDE.md's counter rule asks for, from the rows
// the statement itself deleted. A branch deletion's batch and a release batch
// (D138) share it; the caller applies d.
func (t *Tx) deleteHits(ctx context.Context, d *deltas, q string, args ...any) ([]removedHit, error) {
	hits, err := queryAll(ctx, t.tx, func(r *sql.Rows, h *removedHit) error {
		return r.Scan(&h.article, &h.category, &h.read, &h.tier)
	}, q, args...)
	if err != nil {
		return nil, err
	}
	for _, h := range hits {
		cd := d.cat(h.category)
		cd.total--
		if !h.read {
			cd.addUnread(-1, h.tier)
		}
	}
	return hits, nil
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
	// tier and rules are a tier write's (writeTier, D189), and
	// watchTiers and catTiers its hits' mirror (D203), which
	// writeVerdicts alone compiles: no other sorting write changes a tier.
	tier, rules, watchTiers, catTiers *sql.Stmt
	// claim is feedClaimedSQL, nil when the store holds no source, and
	// claims its answers by feed (claimed).
	claim  *sql.Stmt
	claims map[int64]bool
}

// prepareSortStmts compiles the shared statements and upsertSQL, the call's
// sorts-row write, and the claim check when the store holds a source.
func (t *Tx) prepareSortStmts(ctx context.Context, upsertSQL string) (*sortStmts, error) {
	st := &sortStmts{claims: map[int64]bool{}}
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
	var held sql.NullString
	if err := t.tx.QueryRowContext(ctx, sourcesHeldSQL).Scan(&held); err != nil {
		st.close()
		return nil, fmt.Errorf("category sources held: %w", err)
	}
	if held.Valid {
		var err error
		if st.claim, err = t.tx.PrepareContext(ctx, feedClaimedSQL); err != nil {
			st.close()
			return nil, fmt.Errorf("prepare sorting statement: %w", err)
		}
	}
	return st, nil
}

func (st *sortStmts) close() {
	for _, s := range []*sql.Stmt{st.read, st.deleteHits, st.insertHit, st.upsert, st.tier, st.rules, st.watchTiers, st.catTiers, st.claim} {
		if s != nil {
			_ = s.Close()
		}
	}
}

// holdsHits reports whether article id's hits (hits, a prepared
// sortHitsSQL) are exactly set, ascending, each with the read flag read. The
// primary key holds one hit per branch, so as many rows as set, each in it,
// is the set.
func holdsHits(ctx context.Context, hits *sql.Stmt, id int64, set []int64, read bool) (bool, error) {
	rows, err := hits.QueryContext(ctx, id)
	if err != nil {
		return false, fmt.Errorf("article %d: category hits: %w", id, err)
	}
	type hit struct {
		c int64
		r bool
	}
	got, err := collect(rows, func(r *sql.Rows, h *hit) error { return r.Scan(&h.c, &h.r) })
	if err != nil {
		return false, err
	}
	same := true
	for _, h := range got {
		_, in := slices.BinarySearch(set, h.c)
		same = same && in && h.r == read
	}
	return same && len(got) == len(set), nil
}

// articleRead is article id's read flag and its tier (D189); ok
// is false when it has no row, or when no source claims its feed any more
// (claimed): a sorting write skips both alike.
func (st *sortStmts) articleRead(ctx context.Context, id int64) (read bool, tier *int, ok bool, err error) {
	var feed int64
	err = st.read.QueryRowContext(ctx, id).Scan(&read, &tier, &feed)
	switch {
	case err == nil:
	case errors.Is(err, sql.ErrNoRows):
		return false, nil, false, nil
	default:
		return false, nil, false, fmt.Errorf("article %d: %w", id, err)
	}
	if ok, err = st.claimed(ctx, feed); err != nil || !ok {
		return false, nil, false, err
	}
	return read, tier, true, nil
}

// claimed reports whether a source claims feed (D138), read in the
// write's own transaction once per feed. The articles a round sends were
// claimed when it planned them, and a change of the sources moves ctv, which
// the write checks first, but a feed's retag moves none (UpdateFeed): another
// process may retag the feed while the model runs and then release its
// articles, finding none of them with a hit yet, so the claim is read again
// here. A store that holds no source at all skips the check: no round plans
// there (D138), and a round that planned under a source finds one here or
// is stale, since only a change of the sources or the feed's own deletion
// removes one.
func (st *sortStmts) claimed(ctx context.Context, feed int64) (bool, error) {
	if st.claim == nil {
		return true, nil
	}
	if c, ok := st.claims[feed]; ok {
		return c, nil
	}
	var c bool
	if err := st.claim.QueryRowContext(ctx, feed).Scan(&c); err != nil {
		return false, fmt.Errorf("feed %d: claim: %w", feed, err)
	}
	st.claims[feed] = c
	return c, nil
}

// writeTier stores to, a tier, as article id's and as each of its hits'
// (D203) and, when the article is unread, moves it from tier from's
// bucket to to's on its feed and on every rule its unread watch hits name
// (D189), unread left as it is; its branches' buckets are
// writeVerdicts'. A read article's change moves no counter.
func (st *sortStmts) writeTier(ctx context.Context, id int64, read bool, from, to *int, d *deltas) error {
	var feed int
	if err := st.tier.QueryRowContext(ctx, *to, id).Scan(&feed); err != nil {
		return fmt.Errorf("article %d: tier: %w", id, err)
	}
	for _, mirror := range []*sql.Stmt{st.watchTiers, st.catTiers} {
		if _, err := mirror.ExecContext(ctx, *to, id); err != nil {
			return fmt.Errorf("article %d: hit tiers: %w", id, err)
		}
	}
	if read {
		return nil
	}
	fd := d.feed(feed)
	fd.addUnread(-1, from)
	fd.addUnread(1, to)
	rows, err := st.rules.QueryContext(ctx, id)
	if err != nil {
		return fmt.Errorf("article %d: watch hits: %w", id, err)
	}
	rules, err := collect(rows, func(r *sql.Rows, name *string) error { return r.Scan(name) })
	if err != nil {
		return fmt.Errorf("article %d: watch hits: %w", id, err)
	}
	for _, name := range rules {
		moveTier(d.rule(name), from, to)
	}
	return nil
}

// dropHits deletes article id's category hits, takes them off their
// branches' counters in d, the unread ones from the bucket of tier, the
// article's (D189), and returns their categories, ascending.
func (st *sortStmts) dropHits(ctx context.Context, id int64, tier *int, d *deltas) ([]int64, error) {
	rows, err := st.deleteHits.QueryContext(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("article %d: delete category hits: %w", id, err)
	}
	type hit struct {
		c    int64
		read bool
	}
	hits, err := collect(rows, func(r *sql.Rows, h *hit) error { return r.Scan(&h.c, &h.read) })
	if err != nil {
		return nil, err
	}
	var old []int64
	for _, h := range hits {
		cd := d.cat(h.c)
		cd.total--
		if !h.read {
			cd.addUnread(-1, tier)
		}
		old = append(old, h.c)
	}
	slices.Sort(old)
	return old, nil
}

// The release (D138). An article whose feed no source claims is never
// sorted, holds no hit and has no sorts row. A claim removal (setSources,
// DeleteCategoryBatch) can leave sorted articles claimed nowhere; it marks
// a release, the setting crel = 1, and ReleaseUnclaimedBatch takes their
// hits and sorts rows away in budgeted write sessions, as the sorter's
// rounds run them first while crel is set. The batches walk the articles
// newest first, a window at a time, and keep their place in the setting
// crelpos (the walk has covered every article id at or above it): with no
// index from a feed to its hits, a batch that searched the whole store for
// unclaimed hits would read every claimed one each time, so a release over a
// large store would hold the write lock for a scan per batch. A removal
// moves the walk back to the top, since what it unclaimed may be above
// where the walk stood. No migration writes a crel row, and a missing one
// reads as pending: such a store was never released, and one sorted before
// opt-in (production's, D136's hits on every recent article, where adding
// the first sources only adds) must be. On a store that holds no hit or sorts
// row the first batch is done after its bounds query. Every write of crel or
// crelpos is an upsert.

// releaseWindowFactor is how many budgets of articles one release batch
// walks at most. Where every article is unclaimed and sorted, the budget
// binds first and a batch releases about a full budget; where the window
// holds no unclaimed hit, the batch releases none, moves on and is not done.
const releaseWindowFactor = 4

const (
	releasePendingSQL = `SELECT value FROM settings WHERE key = 'crel'`
	releaseMarkSQL    = `INSERT INTO settings(key, value) VALUES ('crel', 1) ON CONFLICT(key) DO UPDATE SET value = 1`
	releaseClearSQL   = `INSERT INTO settings(key, value) VALUES ('crel', 0) ON CONFLICT(key) DO UPDATE SET value = 0`
	// The walk's place: absent is the top.
	releaseWalkSQL      = `SELECT value FROM settings WHERE key = 'crelpos'`
	releaseWalkSetSQL   = `INSERT INTO settings(key, value) VALUES ('crelpos', ?) ON CONFLICT(key) DO UPDATE SET value = excluded.value`
	releaseWalkClearSQL = `DELETE FROM settings WHERE key = 'crelpos'`
	// releaseBoundsSQL is the lowest and highest article ids holding a hit,
	// then those holding a sorts row: the walk covers the ids between, the
	// rest have nothing to release. Four primary-key ends.
	releaseBoundsSQL = `SELECT (SELECT min(article_id) FROM category_hits), (SELECT max(article_id) FROM category_hits),
  (SELECT min(article_id) FROM category_sorts), (SELECT max(article_id) FROM category_sorts)`
	// releaseWindowSQL is the walk's next window: up to ?3 article ids in
	// [?1, ?2), newest first, with their feeds, from articles_id_feed alone.
	releaseWindowSQL = `SELECT id, feed_id FROM articles INDEXED BY articles_id_feed WHERE id >= ?1 AND id < ?2 ORDER BY id DESC LIMIT ?3`
	// releaseHitCountsSQL is each named article's hit count, one
	// category_hits primary-key range each, so a batch takes whole articles.
	releaseHitCountsSQL = `SELECT j.value, (SELECT count(*) FROM category_hits h WHERE h.article_id = j.value) FROM json_each(?1) j`
	// releaseHitsSQL deletes every hit of the articles ?1 names (a JSON
	// array), returning each with its article, read flag and the article's
	// tier for the counters (D189): one category_hits primary-key
	// range per article.
	releaseHitsSQL = `DELETE FROM category_hits WHERE article_id IN (SELECT value FROM json_each(?1))
RETURNING article_id, category, read, ` + hitTierSQL
	// releaseSortsSQL deletes the sorts rows of the articles ?1 names that
	// hold no hit: those releaseHitsSQL emptied, and the pending and
	// unsortable ones, which held none.
	releaseSortsSQL = `DELETE FROM category_sorts WHERE article_id IN (SELECT value FROM json_each(?1))
  AND NOT EXISTS (SELECT 1 FROM category_hits h WHERE h.article_id = category_sorts.article_id)`
)

// ReleasePending reports whether a release is marked (the setting crel): a
// claim went since the last batch that found nothing left, or the store has
// no crel row, so was never released. A read or a write.
func (t *Tx) ReleasePending(ctx context.Context) (bool, error) {
	var v int64
	switch err := t.tx.QueryRowContext(ctx, releasePendingSQL).Scan(&v); {
	case errors.Is(err, sql.ErrNoRows):
		return true, nil
	case err != nil:
		return false, fmt.Errorf("release pending: %w", err)
	}
	return v != 0, nil
}

// markRelease marks a release (crel = 1) and moves the walk back to the top.
func (t *Tx) markRelease(ctx context.Context) error {
	if _, err := t.tx.ExecContext(ctx, releaseMarkSQL); err != nil {
		return fmt.Errorf("mark release: %w", err)
	}
	if _, err := t.tx.ExecContext(ctx, releaseWalkClearSQL); err != nil {
		return fmt.Errorf("mark release: %w", err)
	}
	return nil
}

// ReleaseUnclaimedBatch is one batch of a release (D138): from where the
// walk stands, a window of up to releaseWindowFactor × budget articles,
// newest first, and of those whose feed is claimed nowhere (ClaimedFeeds,
// read in this transaction) every hit of whole articles, newest first, while
// their hits fit the budget (an article holding more than the budget goes
// alone), then the sorts rows of the window's unclaimed articles left with no
// hit, pending and unsortable ones included. An article's hits go in one
// batch, so a feed re-claimed between two batches never keeps part of an
// article's roll-up. The counters move by relative SQL from the deleted rows
// (deleteHits), and gen and cgen by D136's rule (bumpHitChange): the
// released hits are at or below the top, so a batch that released one moves
// both, as a branch deletion's does. When the budget binds the walk stays at
// the first unclaimed article it did not take; otherwise it moves below the
// window. Once it passes the lowest
// article holding a hit or a sorts row, the batch is done: crel goes to 0
// and the walk's place is dropped. A batch may release none and not be done,
// its window all claimed. A batch costs no API call. A budget below 1 is
// refused.
func (t *Tx) ReleaseUnclaimedBatch(ctx context.Context, budget int) (released int, done bool, err error) {
	if err := t.mustWrite(); err != nil {
		return 0, false, err
	}
	if budget < 1 {
		return 0, false, fmt.Errorf("release batch of %d hits: the budget must be at least 1", budget)
	}
	lo, upper, held, err := t.releaseRange(ctx)
	if err != nil {
		return 0, false, err
	}
	if !held || upper <= lo {
		return 0, true, t.finishRelease(ctx)
	}
	claimed, err := t.ClaimedFeeds(ctx)
	if err != nil {
		return 0, false, err
	}
	isClaimed := make(map[int64]bool, len(claimed))
	for _, f := range claimed {
		isClaimed[f] = true
	}
	type windowRow struct{ id, feed int64 }
	window := budget * releaseWindowFactor
	if budget > math.MaxInt/releaseWindowFactor {
		window = math.MaxInt
	}
	rows, err := queryAll(ctx, t.tx, func(r *sql.Rows, w *windowRow) error { return r.Scan(&w.id, &w.feed) },
		releaseWindowSQL, lo, upper, window)
	if err != nil {
		return 0, false, fmt.Errorf("release window: %w", err)
	}
	var unclaimed []int64
	for _, w := range rows {
		if !isClaimed[w.feed] {
			unclaimed = append(unclaimed, w.id)
		}
	}
	var hits []removedHit
	var stop int64 // the first unclaimed article holding hits not taken
	stopped := false
	if len(unclaimed) > 0 {
		ids := jsonInts(unclaimed)
		type count struct {
			id int64
			n  int
		}
		counts, err := queryAll(ctx, t.tx, func(r *sql.Rows, c *count) error { return r.Scan(&c.id, &c.n) }, releaseHitCountsSQL, ids)
		if err != nil {
			return 0, false, fmt.Errorf("release hit counts: %w", err)
		}
		held := make(map[int64]int, len(counts))
		for _, c := range counts {
			held[c.id] = c.n
		}
		var take []int64
		n := 0
		for _, id := range unclaimed { // newest first
			c := held[id]
			if c == 0 {
				continue
			}
			if len(take) > 0 && n+c > budget {
				stop, stopped = id, true
				break
			}
			take, n = append(take, id), n+c
		}
		if len(take) > 0 {
			d := newDeltas()
			if hits, err = t.deleteHits(ctx, d, releaseHitsSQL, jsonInts(take)); err != nil {
				return 0, false, fmt.Errorf("release hits: %w", err)
			}
			if err := d.apply(ctx, t.tx); err != nil {
				return 0, false, err
			}
		}
		if _, err := t.tx.ExecContext(ctx, releaseSortsSQL, ids); err != nil {
			return 0, false, fmt.Errorf("release sorts rows: %w", err)
		}
	}
	released = len(hits)
	if err := t.bumpHitChange(ctx, released > 0, released > 0); err != nil {
		return 0, false, err
	}
	var next int64
	switch {
	case stopped:
		// The next window starts at the article the budget left.
		next = stop + 1
	case len(rows) == window:
		next = rows[len(rows)-1].id
	default:
		return released, true, t.finishRelease(ctx)
	}
	if _, err := t.tx.ExecContext(ctx, releaseWalkSetSQL, next); err != nil {
		return 0, false, fmt.Errorf("release walk: %w", err)
	}
	return released, false, nil
}

// releaseRange is the ids the walk has left: [lo, upper), lo the lowest
// article id holding a hit or a sorts row and upper the walk's place, or the
// highest such id + 1 when that is lower; held is false when no article
// holds either.
func (t *Tx) releaseRange(ctx context.Context) (lo, upper int64, held bool, err error) {
	var hits, sorts [2]sql.NullInt64 // each table's lowest and highest
	if err := t.tx.QueryRowContext(ctx, releaseBoundsSQL).Scan(&hits[0], &hits[1], &sorts[0], &sorts[1]); err != nil {
		return 0, 0, false, fmt.Errorf("release bounds: %w", err)
	}
	var hi int64
	for _, b := range [][2]sql.NullInt64{hits, sorts} {
		if !b[0].Valid {
			continue
		}
		if !held || b[0].Int64 < lo {
			lo = b[0].Int64
		}
		if !held || b[1].Int64 > hi {
			hi = b[1].Int64
		}
		held = true
	}
	if !held {
		return 0, 0, false, nil
	}
	upper = hi + 1
	var at int64
	switch err := t.tx.QueryRowContext(ctx, releaseWalkSQL).Scan(&at); {
	case errors.Is(err, sql.ErrNoRows):
	case err != nil:
		return 0, 0, false, fmt.Errorf("release walk: %w", err)
	default:
		upper = min(upper, at)
	}
	return lo, upper, true, nil
}

// finishRelease ends a release: crel = 0, the walk's place dropped.
func (t *Tx) finishRelease(ctx context.Context) error {
	if _, err := t.tx.ExecContext(ctx, releaseClearSQL); err != nil {
		return fmt.Errorf("finish release: %w", err)
	}
	if _, err := t.tx.ExecContext(ctx, releaseWalkClearSQL); err != nil {
		return fmt.Errorf("finish release: %w", err)
	}
	return nil
}
