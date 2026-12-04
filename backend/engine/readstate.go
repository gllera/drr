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
  RETURNING id, feed_id, tier`
	// The hit mirrors return each hit's article, whose tier the article
	// UPDATE before them returned (D189): a mirror only touches the
	// hits of the articles that UPDATE flipped.
	markHitsSQL = `UPDATE watch_hits SET read = ? WHERE article_id IN (SELECT value FROM json_each(?)) AND read <> ?
  RETURNING article_id, rule`
	// markCatHitsSQL mirrors a mark into the changed articles' category hits,
	// as markHitsSQL does into their watch hits (D136).
	markCatHitsSQL = `UPDATE category_hits SET read = ? WHERE article_id IN (SELECT value FROM json_each(?)) AND read <> ?
  RETURNING article_id, category`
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
	// alone would select, with a row lookup per branch. Each read returns
	// the unread count's tier buckets after it (D189).
	namedFeedCountsSQL = `SELECT id, unread, ut0, ut1, ut2, ut3, ut4 FROM feeds WHERE id IN
  (SELECT feed_id FROM articles NOT INDEXED WHERE id IN (SELECT value FROM json_each(?1)))`
	namedRuleCountsSQL = `SELECT name, unread, ut0, ut1, ut2, ut3, ut4 FROM watch_rules WHERE name IN
  (SELECT rule FROM watch_hits WHERE article_id IN (SELECT value FROM json_each(?1)))`
	namedCatCountsSQL = `SELECT id, unread, ut0, ut1, ut2, ut3, ut4 FROM categories WHERE gone = 0 AND id IN
  (SELECT category FROM category_hits WHERE article_id IN (SELECT value FROM json_each(?1)))`
	allFeedCountsSQL = `SELECT id, unread, ut0, ut1, ut2, ut3, ut4 FROM feeds`
	allRuleCountsSQL = `SELECT name, unread, ut0, ut1, ut2, ut3, ut4 FROM watch_rules`
	allCatCountsSQL  = `SELECT id, unread, ut0, ut1, ut2, ut3, ut4 FROM categories NOT INDEXED WHERE gone = 0`
)

// markLaneWhere is each ordered lane's mark (spec §4.2) up to the end of its
// articles UPDATE's WHERE: every unread member up to an id, pinned to the
// index spec §8 names for it.
var markLaneWhere = map[LaneKind]string{
	LaneAll:  `UPDATE articles INDEXED BY articles_unread_id SET read = 1 WHERE read = 0 AND id <= ?`,
	LaneFeed: `UPDATE articles INDEXED BY articles_unread SET read = 1 WHERE feed_id = ? AND read = 0 AND id <= ?`,
	LaneTag: `UPDATE articles INDEXED BY articles_unread SET read = 1
  WHERE feed_id IN (SELECT id FROM feeds WHERE tag = ?) AND read = 0 AND id <= ?`,
	LaneWatch: `UPDATE articles NOT INDEXED SET read = 1
  WHERE id IN (SELECT article_id FROM watch_hits INDEXED BY watch_unread WHERE rule = ? AND read = 0 AND article_id <= ?)
    AND read = 0`,
	LaneCategory: `UPDATE articles NOT INDEXED SET read = 1
  WHERE id IN (SELECT article_id FROM category_hits INDEXED BY category_unread WHERE category = ? AND read = 0 AND article_id <= ?)
    AND read = 0`,
}

// markLaneTierWhere is each ordered lane's mark under a tier threshold
// (D189): its unread members at or above it, the ones the lane shows,
// through the tiered twin of the mark's index (D203), which holds
// the scored unread members alone, so an unscored one is never read and
// stays unread (SQL's NULL >= ? is never true). The test is on the
// articles row in all, f: and t:, and on the hit's mirror of its article's
// tier in w: and c:, inside their hits' subquery, as their lanes test it.
// Its argument comes after upto.
var markLaneTierWhere = map[LaneKind]string{
	LaneAll:  `UPDATE articles INDEXED BY articles_unread_id_tier SET read = 1 WHERE read = 0 AND id <= ? AND tier >= ?`,
	LaneFeed: `UPDATE articles INDEXED BY articles_unread_tier SET read = 1 WHERE feed_id = ? AND read = 0 AND id <= ? AND tier >= ?`,
	LaneTag: `UPDATE articles INDEXED BY articles_unread_tier SET read = 1
  WHERE feed_id IN (SELECT id FROM feeds WHERE tag = ?) AND read = 0 AND id <= ? AND tier >= ?`,
	LaneWatch: `UPDATE articles NOT INDEXED SET read = 1
  WHERE id IN (SELECT article_id FROM watch_hits INDEXED BY watch_unread_tier
      WHERE rule = ? AND read = 0 AND article_id <= ? AND tier >= ?)
    AND read = 0`,
	LaneCategory: `UPDATE articles NOT INDEXED SET read = 1
  WHERE id IN (SELECT article_id FROM category_hits INDEXED BY category_unread_tier
      WHERE category = ? AND read = 0 AND article_id <= ? AND tier >= ?)
    AND read = 0`,
}

// markLaneSQL marks read every unread member of an ordered lane up to an id;
// markLaneTierSQL only those at or above a tier threshold.
var markLaneSQL, markLaneTierSQL = buildMarkLaneSQL()

func buildMarkLaneSQL() (plain, tiered map[LaneKind]string) {
	const returning = `
  RETURNING id, feed_id, tier`
	plain, tiered = map[LaneKind]string{}, map[LaneKind]string{}
	for k, where := range markLaneWhere {
		plain[k] = where + returning
		tiered[k] = markLaneTierWhere[k] + returning
	}
	return plain, tiered
}

// MarkResult is a mark's outcome (spec §4.1's mark response): the ids whose
// flag flipped (ascending), the new unread counts of the feeds, rules and
// branches the mark covers (D64: those of the named ids that have a row, or
// every feed, rule and branch for a lane mark; Categories carries the
// sentinel's under NoCategory, D136), each count's tier buckets under the
// same key (UT, WatchUT, CatUT; D189), and this transaction's rgen.
// The maps are never nil.
type MarkResult struct {
	Changed    []int64
	Unread     map[int]int64
	UT         map[int]Buckets
	Watch      map[string]int64
	WatchUT    map[string]Buckets
	Categories map[int64]int64
	CatUT      map[int64]Buckets
	RGen       int64
}

func newMarkResult() MarkResult {
	return MarkResult{Changed: []int64{}, Unread: map[int]int64{}, UT: map[int]Buckets{}, Watch: map[string]int64{},
		WatchUT: map[string]Buckets{}, Categories: map[int64]int64{}, CatUT: map[int64]Buckets{}}
}

// markedRow is one row a mark's UPDATE … RETURNING id, feed_id, tier
// flipped.
type markedRow struct {
	id   int64
	feed int
	tier *int // D189: the bucket its counters move in
}

// marked runs a mark UPDATE and drains its RETURNING rows.
func (t *Tx) marked(ctx context.Context, q string, args ...any) ([]markedRow, error) {
	return queryAll(ctx, t.tx, func(rows *sql.Rows, r *markedRow) error { return rows.Scan(&r.id, &r.feed, &r.tier) }, q, args...)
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
// MarkRead. Under a threshold, minTier 1..3, it marks only the members at or
// above it, what the lane shows, and leaves the hidden ones unread; 0 is no
// threshold (D189). A token naming no feed, tag, rule or branch
// marks nothing (rgen still moves, D52). Its counts are every feed's, rule's
// and branch's (D64).
func (t *Tx) MarkLane(ctx context.Context, l Lane, upto int64, minTier int) (MarkResult, error) {
	res := newMarkResult()
	if err := t.mustWrite(); err != nil {
		return res, err
	}
	if minTier < 0 || minTier > TierMust {
		return res, fmt.Errorf("MarkLane: tier %d outside 0..%d", minTier, TierMust)
	}
	q, ok := markLaneSQL[l.Kind]
	if !ok {
		return res, fmt.Errorf("MarkLane: %s is not an ordered lane", l)
	}
	args := append(laneArgs(l), upto)
	if minTier > 0 {
		q, args = markLaneTierSQL[l.Kind], append(args, minTier)
	}
	rows, err := t.marked(ctx, q, args...)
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
// moved by relative SQL, each with the buckets of the flipped articles'
// tiers (D189); rgen bumped. A mark changes read flags, never a
// lane's membership, so it moves neither gen nor cgen. A hit naming a rule
// or a branch that does not exist (corruption only: store check reports it)
// moves no counter and is logged once, rather than failing the mark.
func (t *Tx) applyMark(ctx context.Context, res *MarkResult, rows []markedRow, read bool) error {
	step := int64(1)
	if read {
		step = -1
	}
	perFeed := map[int]*Buckets{}
	tiers := make(map[int64]*int, len(rows))
	for _, r := range rows {
		res.Changed = append(res.Changed, r.id)
		moveBucket(perFeed, r.feed, r.tier, step)
		tiers[r.id] = r.tier
	}
	slices.Sort(res.Changed)
	if len(res.Changed) > 0 {
		flag, changed := boolInt(read), jsonInts(res.Changed)
		perRule, err := mirrorHits[string](ctx, t, markHitsSQL, flag, changed, step, tiers)
		if err != nil {
			return err
		}
		perCat, err := mirrorHits[int64](ctx, t, markCatHitsSQL, flag, changed, step, tiers)
		if err != nil {
			return err
		}
		for _, feed := range slices.Sorted(maps.Keys(perFeed)) {
			b := perFeed[feed]
			args := append([]any{b.sum()}, b.args()...)
			if _, err := t.tx.ExecContext(ctx, `UPDATE feeds SET unread = unread + ?, `+utMoves+` WHERE id = ?`, append(args, feed)...); err != nil {
				return err
			}
		}
		var orphans []string
		for _, rule := range slices.Sorted(maps.Keys(perRule)) {
			b := perRule[rule]
			args := append([]any{b.sum()}, b.args()...)
			n, err := t.execCount(ctx, `UPDATE watch_rules SET unread = unread + ?, `+utMoves+` WHERE name = ?`, append(args, rule)...)
			if err != nil {
				return err
			}
			if n == 0 {
				orphans = append(orphans, rule)
			}
		}
		if len(orphans) > 0 {
			slog.Warn("a mark mirrored watch hits naming rules that do not exist; `drr store check` reports them",
				"rules", orphans)
		}
		var lost []int64
		for _, c := range slices.Sorted(maps.Keys(perCat)) {
			b := perCat[c]
			args := append([]any{b.sum()}, b.args()...)
			n, err := t.execCount(ctx, `UPDATE categories SET unread = unread + ?, `+utMoves+` WHERE id = ?`, append(args, c)...)
			if err != nil {
				return err
			}
			if n == 0 {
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
// RETURNING the hit's article and its rule or branch) over the changed ids
// and sums step per rule or branch, in the bucket of the article's tier,
// tiers[article] (D189).
func mirrorHits[K comparable](ctx context.Context, t *Tx, q string, flag int, changed string, step int64, tiers map[int64]*int) (map[K]*Buckets, error) {
	type hit struct {
		article int64
		k       K
	}
	hits, err := queryAll(ctx, t.tx, func(r *sql.Rows, h *hit) error { return r.Scan(&h.article, &h.k) }, q, flag, changed, flag)
	if err != nil {
		return nil, err
	}
	out := map[K]*Buckets{}
	for _, h := range hits {
		moveBucket(out, h.k, tiers[h.article], step)
	}
	return out, nil
}

// moveBucket adds step to key k's bucket of tier t in m (D189).
func moveBucket[K comparable](m map[K]*Buckets, k K, t *int, step int64) {
	b := m[k]
	if b == nil {
		b = &Buckets{}
		m[k] = b
	}
	b[TierBucket(t)] += step
}

// markCounts reads the counts D64 returns, in this transaction, after the
// counter updates: the feeds', the rules' and the branches', each with its
// tier buckets (D189).
func (t *Tx) markCounts(ctx context.Context, res *MarkResult, feedsSQL, rulesSQL, catsSQL string, args ...any) error {
	if err := readCounts(ctx, t, res.Unread, res.UT, feedsSQL, args...); err != nil {
		return err
	}
	if err := readCounts(ctx, t, res.Watch, res.WatchUT, rulesSQL, args...); err != nil {
		return err
	}
	return readCounts(ctx, t, res.Categories, res.CatUT, catsSQL, args...)
}

// readCounts runs a count read (SELECT key, unread, ut0 … ut4 …) into dst
// and the buckets into ut, under the same key.
func readCounts[K comparable](ctx context.Context, t *Tx, dst map[K]int64, ut map[K]Buckets, q string, args ...any) error {
	type count struct {
		k K
		n int64
		b Buckets
	}
	counts, err := queryAll(ctx, t.tx, func(r *sql.Rows, c *count) error { return r.Scan(scanBuckets([]any{&c.k, &c.n}, &c.b)...) }, q, args...)
	if err != nil {
		return err
	}
	for _, c := range counts {
		dst[c.k], ut[c.k] = c.n, c.b
	}
	return nil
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
