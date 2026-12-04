package engine

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"
)

// Report is `drr store check`'s result.
type Report struct {
	Errors, Warnings, Repaired []string
}

// OK reports whether the check found no errors (warnings are
// unreferenced-key, stray atomic-write leftover and interrupted category
// deletion notes, never failures).
func (r *Report) OK() bool { return len(r.Errors) == 0 }

func (r *Report) errorf(format string, args ...any) {
	r.Errors = append(r.Errors, fmt.Sprintf(format, args...))
}

func (r *Report) warnf(format string, args ...any) {
	r.Warnings = append(r.Warnings, fmt.Sprintf(format, args...))
}

// WriteTo prints the report as text: one line per repair, error and warning,
// then a summary line.
func (r *Report) WriteTo(w io.Writer) (int64, error) {
	var b strings.Builder
	for _, l := range r.Repaired {
		b.WriteString("repaired: " + l + "\n")
	}
	for _, l := range r.Errors {
		b.WriteString("error: " + l + "\n")
	}
	for _, l := range r.Warnings {
		b.WriteString("warning: " + l + "\n")
	}
	if r.OK() {
		fmt.Fprintf(&b, "store check: ok (%d warnings)\n", len(r.Warnings))
	} else {
		fmt.Fprintf(&b, "store check: %d errors, %d warnings\n", len(r.Errors), len(r.Warnings))
	}
	n, err := io.WriteString(w, b.String())
	return int64(n), err
}

// ftsRefreshSQL opens a cursor on articles_fts and finds nothing (ids are
// never negative). Opening it makes FTS5 compare PRAGMA data_version with the
// one its cached index structure was read at, and drop the cache if another
// connection wrote since. PRAGMA integrity_check's FTS5 check does not
// (sqlite 3.53, fts5_main.c's fts5IntegrityMethod): on a long-lived read
// connection it would walk a cached structure whose segments another
// connection's merge has since removed — D78's merge rounds after every
// cycle end, the mechanism behind D54's 'delete-all' symptom too — and
// report "corruption found reading blob" on a sound index.
const ftsRefreshSQL = `SELECT count(*) FROM articles_fts WHERE rowid = -1`

// integrity runs PRAGMA integrity_check, reporting any line but "ok", after
// refreshing FTS5's cached structure (ftsRefreshSQL).
func (t *Tx) integrity(ctx context.Context, r *Report) (ok bool, err error) {
	var n int
	if err := t.tx.QueryRowContext(ctx, ftsRefreshSQL).Scan(&n); err != nil {
		return false, fmt.Errorf("articles_fts: %w", err)
	}
	lines, err := queryAll(ctx, t.tx, func(r *sql.Rows, s *string) error { return r.Scan(s) }, `PRAGMA integrity_check`)
	if err != nil {
		return false, err
	}
	ok = true
	for _, line := range lines {
		if line != "ok" {
			r.errorf("integrity_check: %s", line)
			ok = false
		}
	}
	return ok, nil
}

// The body statements (D77). framingSQL reads each article's body framing and
// not its body: the length, the first two bytes (gzip's magic) and the last
// four (the member's ISIZE trailer), beside the row's isize, walking bodies in
// rowid order and finding each article by rowid. bodilessSQL lists the
// articles without a body row, orphanBodiesSQL the body rows without an
// article, and repairOrphanBodiesSQL deletes those.
const (
	framingSQL = `SELECT a.id, a.feed_id, a.isize, length(b.body), substr(b.body, 1, 2), substr(b.body, -4)
FROM bodies b CROSS JOIN articles a ON a.id = b.id ORDER BY b.id`
	bodilessSQL = `SELECT a.id, a.feed_id FROM articles a INDEXED BY articles_id_feed
WHERE NOT EXISTS (SELECT 1 FROM bodies b WHERE b.id = a.id) ORDER BY a.id`
	orphanBodiesSQL = `SELECT b.id FROM bodies b
WHERE NOT EXISTS (SELECT 1 FROM articles a WHERE a.id = b.id) ORDER BY b.id`
	repairOrphanBodiesSQL = `DELETE FROM bodies AS b
WHERE NOT EXISTS (SELECT 1 FROM articles a WHERE a.id = b.id)`
)

// minMember is a gzip member's fixed framing, a 10-byte header and an 8-byte
// trailer (CRC-32, ISIZE): a shorter body cannot be a member.
const minMember = 18

var gzipMagic = []byte{0x1f, 0x8b}

// bodies checks that every article has a sound body into r (D74, D77),
// inflating nothing: an article with no body row has lost its source of
// truth (spec §3.2); a body shorter than minMember or without gzip's magic is
// not a gzip member; and a member whose ISIZE trailer differs from the row's
// isize contradicts the cb it sums into. It reports whether every article
// passed. A body row with no article is not its concern: that is
// orphanBodiesSQL's, and a repair deletes it.
func (t *Tx) bodies(ctx context.Context, r *Report) (ok bool, err error) {
	ok, err = t.framing(ctx, r)
	if err != nil {
		return false, err
	}
	type bodiless struct{ id, feed int64 }
	missing, err := queryAll(ctx, t.tx, func(rows *sql.Rows, b *bodiless) error { return rows.Scan(&b.id, &b.feed) }, bodilessSQL)
	if err != nil {
		return false, err
	}
	for _, b := range missing {
		r.errorf("article %d (feed %d): no body row", b.id, b.feed)
	}
	return ok && len(missing) == 0, nil
}

// framing is bodies' read of every article's body framing.
func (t *Tx) framing(ctx context.Context, r *Report) (ok bool, err error) {
	rows, err := t.tx.QueryContext(ctx, framingSQL)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	ok = true
	for rows.Next() {
		var (
			id, feed, isize, n int64
			head, tail         []byte
		)
		if err := rows.Scan(&id, &feed, &isize, &n, &head, &tail); err != nil {
			return false, err
		}
		if n < minMember || !bytes.Equal(head, gzipMagic) {
			r.errorf("article %d (feed %d): body is not a gzip member (%d bytes)", id, feed, n)
			ok = false
			continue
		}
		if trailer := binary.LittleEndian.Uint32(tail); int64(trailer) != isize {
			r.errorf("article %d (feed %d): isize %d, gzip trailer %d", id, feed, isize, trailer)
			ok = false
		}
	}
	return ok, rows.Err()
}

// queryIDs runs a one-column integer query.
func (t *Tx) queryIDs(ctx context.Context, q string) ([]int64, error) {
	return queryAll(ctx, t.tx, func(r *sql.Rows, v *int64) error { return r.Scan(v) }, q)
}

// count runs a one-value count query.
func (t *Tx) count(ctx context.Context, q string) (n int64, err error) {
	err = t.tx.QueryRowContext(ctx, q).Scan(&n)
	return n, err
}

// The unread buckets in the recounts (D189), bucketed as TierBucket
// buckets a tier: unscored (NULL, or a value off the scale, which only
// corruption writes), then tiers 0..3. A hit's tier is its article's, and a
// hit whose article is gone counts as unscored. utRewrite is the repair's
// absolute write of the five, whose args are Buckets.args.
const (
	utRecountArticles = `sum(read = 0 AND (tier IS NULL OR tier NOT BETWEEN 0 AND 3)) AS u0, sum(read = 0 AND tier = 0) AS u1,
  sum(read = 0 AND tier = 1) AS u2, sum(read = 0 AND tier = 2) AS u3, sum(read = 0 AND tier = 3) AS u4`
	utRecountHits = `sum(h.read = 0 AND (a.tier IS NULL OR a.tier NOT BETWEEN 0 AND 3)) AS u0, sum(h.read = 0 AND a.tier = 0) AS u1,
  sum(h.read = 0 AND a.tier = 1) AS u2, sum(h.read = 0 AND a.tier = 2) AS u3, sum(h.read = 0 AND a.tier = 3) AS u4`
	utRewrite = `ut0 = ?, ut1 = ?, ut2 = ?, ut3 = ?, ut4 = ?`
)

// scanBuckets appends b's five cells to a scan's destinations.
func scanBuckets(dst []any, b *Buckets) []any {
	return append(dst, &b[0], &b[1], &b[2], &b[3], &b[4])
}

// feedRecount is one feed's stored row-backed counters beside their recounts:
// total, unread and cb from its article rows (cb is Σ isize, D74, the
// storage-collapse spec §2.2), the unread buckets (D189), and ab's
// owner sum, the size of the asset_refs rows it owns with n > 0.
type feedRecount struct {
	id                    int
	total, unread, cb, ab int64
	rTotal, rUnread, rCB  int64
	owned                 int64
	ut, rUT               Buckets
}

const feedRecountSQL = `SELECT f.id, f.total, f.unread, f.cb, f.ab,
       coalesce(a.n, 0), coalesce(a.u, 0), coalesce(a.s, 0), coalesce(o.s, 0),
       f.ut0, f.ut1, f.ut2, f.ut3, f.ut4,
       coalesce(a.u0, 0), coalesce(a.u1, 0), coalesce(a.u2, 0), coalesce(a.u3, 0), coalesce(a.u4, 0)
FROM feeds f
LEFT JOIN (SELECT feed_id, count(*) AS n, sum(read = 0) AS u, sum(isize) AS s, ` + utRecountArticles + `
  FROM articles GROUP BY feed_id) a
  ON a.feed_id = f.id
LEFT JOIN (SELECT owner_feed, sum(size) AS s FROM asset_refs WHERE n > 0 GROUP BY owner_feed) o
  ON o.owner_feed = f.id
ORDER BY f.id`

func (t *Tx) feedRecounts(ctx context.Context) ([]feedRecount, error) {
	return queryAll(ctx, t.tx, func(r *sql.Rows, f *feedRecount) error {
		dst := []any{&f.id, &f.total, &f.unread, &f.cb, &f.ab, &f.rTotal, &f.rUnread, &f.rCB, &f.owned}
		return r.Scan(scanBuckets(scanBuckets(dst, &f.ut), &f.rUT)...)
	}, feedRecountSQL)
}

// ruleCount is one rule's stored counters and their recount from its hits,
// the unread buckets included (D189).
type ruleCount struct {
	name                         string
	total, unread, hits, unreadH int64
	ut, utH                      Buckets
}

const ruleCountSQL = `SELECT r.name, r.total, r.unread, coalesce(x.n, 0), coalesce(x.u, 0),
       r.ut0, r.ut1, r.ut2, r.ut3, r.ut4,
       coalesce(x.u0, 0), coalesce(x.u1, 0), coalesce(x.u2, 0), coalesce(x.u3, 0), coalesce(x.u4, 0)
FROM watch_rules r
LEFT JOIN (SELECT h.rule, count(*) AS n, sum(h.read = 0) AS u, ` + utRecountHits + `
  FROM watch_hits h LEFT JOIN articles a ON a.id = h.article_id GROUP BY h.rule) x ON x.rule = r.name
ORDER BY r.name`

func (t *Tx) ruleCounts(ctx context.Context) ([]ruleCount, error) {
	return queryAll(ctx, t.tx, func(r *sql.Rows, c *ruleCount) error {
		return r.Scan(scanBuckets(scanBuckets([]any{&c.name, &c.total, &c.unread, &c.hits, &c.unreadH}, &c.ut), &c.utH)...)
	}, ruleCountSQL)
}

// categoryRecount is one categories row, the sentinel and gone rows
// included, with its stored counters and their recount from its hits
// (D136), the unread buckets included (D189).
type categoryRecount struct {
	id, parent                   int64
	name                         string
	gone                         bool
	total, unread, hits, unreadH int64
	ut, utH                      Buckets
}

const categoryRecountSQL = `SELECT c.id, c.parent, c.name, c.gone, c.total, c.unread, coalesce(x.n, 0), coalesce(x.u, 0),
       c.ut0, c.ut1, c.ut2, c.ut3, c.ut4,
       coalesce(x.u0, 0), coalesce(x.u1, 0), coalesce(x.u2, 0), coalesce(x.u3, 0), coalesce(x.u4, 0)
FROM categories c
LEFT JOIN (SELECT h.category, count(*) AS n, sum(h.read = 0) AS u, ` + utRecountHits + `
  FROM category_hits h LEFT JOIN articles a ON a.id = h.article_id GROUP BY h.category) x ON x.category = c.id
ORDER BY c.id`

func (t *Tx) categoryRecounts(ctx context.Context) ([]categoryRecount, error) {
	return queryAll(ctx, t.tx, func(r *sql.Rows, c *categoryRecount) error {
		dst := []any{&c.id, &c.parent, &c.name, &c.gone, &c.total, &c.unread, &c.hits, &c.unreadH}
		return r.Scan(scanBuckets(scanBuckets(dst, &c.ut), &c.utH)...)
	}, categoryRecountSQL)
}

// checkBuckets reports a counted row's unread buckets (D189), as
// the unread count beside them is reported: each bucket against its recount,
// then their sum against the row's unread, which every unread move keeps
// equal.
func checkBuckets(r *Report, label string, unread int64, ut, recount Buckets) {
	for i := range TierBuckets {
		if ut[i] != recount[i] {
			r.errorf("%s: ut%d %d, recount %d", label, i, ut[i], recount[i])
		}
	}
	if sum := ut.sum(); sum != unread {
		r.errorf("%s: ut sum %d, unread %d", label, sum, unread)
	}
}

// label names the row in a report line: the sentinel is "No category".
func (c categoryRecount) label() string {
	if c.id == NoCategory {
		return "No category"
	}
	return fmt.Sprintf("category %d %q", c.id, c.name)
}

// interruptedDeletions is one line per gone subtree's root (a gone branch
// whose parent is not gone): a branch deletion that stopped between its
// batches (D136), with the hits its subtree still holds. It is a
// state, not drift: deleting the branch again finishes it.
func interruptedDeletions(cats []categoryRecount) []string {
	gone := map[int64]categoryRecount{}
	for _, c := range cats {
		if c.gone {
			gone[c.id] = c
		}
	}
	root := func(c categoryRecount) int64 {
		for p, ok := gone[c.parent]; ok; p, ok = gone[p.parent] {
			c = p
		}
		return c.id
	}
	left := map[int64]int64{}
	for _, c := range gone {
		left[root(c)] += c.hits
	}
	var out []string
	for _, c := range cats {
		if n, ok := left[c.id]; ok {
			out = append(out, fmt.Sprintf("%s is being deleted (%d hits left in its subtree): deleting it again finishes it", c.label(), n))
		}
	}
	return out
}

// assetRecount is one asset_refs row's key and n beside its recount: the
// live articles whose article_assets rows name the key.
type assetRecount struct {
	key     string
	n, refs int64
}

// assetRecountSQL counts only the article_assets rows of articles that exist:
// an orphan row is drift of its own (orphanAssetsSQL), never a reference. A
// row at n = 0 with no references is a pending sweep and recounts equal.
const assetRecountSQL = `SELECT r.key, r.n, coalesce(c.n, 0) FROM asset_refs r
LEFT JOIN (SELECT key, count(*) AS n FROM article_assets
           WHERE article_id IN (SELECT id FROM articles) GROUP BY key) c ON c.key = r.key
ORDER BY r.key`

func (t *Tx) assetRecounts(ctx context.Context) ([]assetRecount, error) {
	return queryAll(ctx, t.tx, func(r *sql.Rows, a *assetRecount) error { return r.Scan(&a.key, &a.n, &a.refs) },
		assetRecountSQL)
}

// The check's remaining statements: each reports drift by rows or by a count.
const (
	orphanFTSSQL  = `SELECT rowid FROM articles_fts EXCEPT SELECT id FROM articles INDEXED BY articles_feed ORDER BY 1`
	missingFTSSQL = `SELECT id FROM articles INDEXED BY articles_feed EXCEPT SELECT rowid FROM articles_fts ORDER BY 1`
	ghostHitsSQL  = `SELECT rule, count(*) FROM watch_hits
WHERE rule NOT IN (SELECT name FROM watch_rules) GROUP BY rule ORDER BY rule`
	orphanHitsSQL = `SELECT count(*) FROM watch_hits WHERE article_id NOT IN (SELECT id FROM articles)`
	hitReadSQL    = `SELECT count(*) FROM watch_hits h JOIN articles a ON a.id = h.article_id
WHERE h.read <> a.read`
	// A hit mirrors its article's tier as it does its read flag
	// (D203): the hits' tiered twins are what a thresholded lane
	// reads.
	hitTierCheckSQL = `SELECT count(*) FROM watch_hits h JOIN articles a ON a.id = h.article_id
WHERE h.tier IS NOT a.tier`
	// sentinelMissingSQL is 1 when the No category row is gone, one
	// primary-key probe. sentinelRestoreSQL is migration 7's insert.
	sentinelMissingSQL = `SELECT NOT EXISTS (SELECT 1 FROM categories WHERE id = -1)`
	// repairSortedSQL keeps, of the articles ?1 names, the sorted ones (?2): one
	// category_sorts primary-key probe per id. Only a sorted article gets the
	// No category hit back; catOrphansSQL is DeleteCategoryBatch's too.
	repairSortedSQL    = `SELECT s.article_id FROM json_each(?1) j JOIN category_sorts s ON s.article_id = j.value WHERE s.state = ?2`
	sentinelRestoreSQL = `INSERT OR IGNORE INTO categories(id, parent, name) VALUES (-1, -1, '')`
	ghostCatHitsSQL    = `SELECT category, count(*) FROM category_hits
WHERE category NOT IN (SELECT id FROM categories) GROUP BY category ORDER BY category`
	orphanCatHitsSQL = `SELECT count(*) FROM category_hits WHERE article_id NOT IN (SELECT id FROM articles)`
	catHitReadSQL    = `SELECT count(*) FROM category_hits h JOIN articles a ON a.id = h.article_id
WHERE h.read <> a.read`
	catHitTierCheckSQL = `SELECT count(*) FROM category_hits h JOIN articles a ON a.id = h.article_id
WHERE h.tier IS NOT a.tier`
	orphanSortsSQL = `SELECT count(*) FROM category_sorts WHERE article_id NOT IN (SELECT id FROM articles)`
	// orphanSourcesSQL is the category_sources rows (D137) whose holder is
	// neither the tree (-1, D138) nor a live branch, whose feed source
	// names no feed, or whose key is neither a t: nor an f: one; its two flags
	// say which of the first two legs failed. orphanSourcesWhere is the
	// repair's own DELETE condition.
	orphanFeedGone         = `(substr(s.src, 1, 2) = 'f:' AND NOT EXISTS (SELECT 1 FROM feeds f WHERE f.id = CAST(substr(s.src, 3) AS INTEGER)))`
	orphanSourcesWhere     = `NOT ` + sourceHolderLive + ` OR ` + orphanFeedGone + ` OR substr(s.src, 1, 2) NOT IN ('t:', 'f:')`
	orphanSourcesSQL       = `SELECT s.src, s.category, ` + sourceHolderLive + `, ` + orphanFeedGone + ` FROM category_sources s WHERE ` + orphanSourcesWhere + ` ORDER BY s.src`
	repairOrphanSourcesSQL = `DELETE FROM category_sources AS s WHERE ` + orphanSourcesWhere
	orphanAssetsSQL        = `SELECT count(*) FROM article_assets WHERE article_id NOT IN (SELECT id FROM articles)`
	rowlessKeysSQL         = `SELECT key, count(*) FROM article_assets
WHERE article_id IN (SELECT id FROM articles) AND key NOT IN (SELECT key FROM asset_refs)
GROUP BY key ORDER BY key`
)

// keyCount is a key or rule name and how many rows name it.
type keyCount struct {
	key string
	n   int64
}

func (t *Tx) keyCounts(ctx context.Context, q string) ([]keyCount, error) {
	return queryAll(ctx, t.tx, func(r *sql.Rows, k *keyCount) error { return r.Scan(&k.key, &k.n) }, q)
}

// check is `drr store check`'s list (spec §2.4; D74, D77), in its order,
// into r: integrity_check; each article's body (bodies: a body row, a gzip
// member whose ISIZE trailer is its isize); body rows that name no article;
// the FTS rowid set against articles.id both ways; each feed's total/unread/cb against its rows and ab against its owner
// sum; each watch rule's counters against its hits; ghost, orphan and
// mismatched hits; each categories row's counters against its hits, the
// category hits naming a missing branch or article or mismatching their
// article's read flag, and the sorts rows naming a missing article, with an
// interrupted branch deletion named as a warning (D136); the counters of
// feeds, rules and categories rows include their unread buckets, each against
// its recount and their sum against unread (checkBuckets, D189);
// asset_refs rows that name no asset key or whose n differs
// from the key's live article_assets rows; a referenced key with no
// asset_refs row (a warning, §3.5); article_assets rows naming no article.
// Each is one SQL statement over the rows and no body is inflated: a body is
// written in the transaction that writes the row it describes, so the pairing,
// its framing and isize are what can disagree, and page-level damage is
// integrity_check's.
func (t *Tx) check(ctx context.Context, r *Report) error {
	if _, err := t.integrity(ctx, r); err != nil {
		return err
	}
	if _, err := t.bodies(ctx, r); err != nil {
		return err
	}
	orphanBodies, err := t.queryIDs(ctx, orphanBodiesSQL)
	if err != nil {
		return err
	}
	for _, id := range orphanBodies {
		r.errorf("body row %d has no article", id)
	}
	orphanFTS, err := t.queryIDs(ctx, orphanFTSSQL)
	if err != nil {
		return err
	}
	for _, id := range orphanFTS {
		r.errorf("FTS row %d has no article", id)
	}
	missingFTS, err := t.queryIDs(ctx, missingFTSSQL)
	if err != nil {
		return err
	}
	for _, id := range missingFTS {
		r.errorf("article %d has no FTS row", id)
	}
	feeds, err := t.feedRecounts(ctx)
	if err != nil {
		return err
	}
	for _, f := range feeds {
		if f.total != f.rTotal {
			r.errorf("feed %d: total %d, recount %d", f.id, f.total, f.rTotal)
		}
		if f.unread != f.rUnread {
			r.errorf("feed %d: unread %d, recount %d", f.id, f.unread, f.rUnread)
		}
		checkBuckets(r, fmt.Sprintf("feed %d", f.id), f.unread, f.ut, f.rUT)
		if f.cb != f.rCB {
			r.errorf("feed %d: cb %d, recount %d", f.id, f.cb, f.rCB)
		}
		if f.ab != f.owned {
			r.errorf("feed %d: ab %d, owner sum %d", f.id, f.ab, f.owned)
		}
	}
	rules, err := t.ruleCounts(ctx)
	if err != nil {
		return err
	}
	for _, c := range rules {
		if c.total != c.hits {
			r.errorf("watch rule %q: total %d, recount %d", c.name, c.total, c.hits)
		}
		if c.unread != c.unreadH {
			r.errorf("watch rule %q: unread %d, recount %d", c.name, c.unread, c.unreadH)
		}
		checkBuckets(r, fmt.Sprintf("watch rule %q", c.name), c.unread, c.ut, c.utH)
	}
	ghosts, err := t.keyCounts(ctx, ghostHitsSQL)
	if err != nil {
		return err
	}
	for _, g := range ghosts {
		r.errorf("%d watch hits name rule %q, which does not exist", g.n, g.key)
	}
	if err := t.countErrors(ctx, r, []countCheck{
		{orphanHitsSQL, "%d watch hits name an article that does not exist"},
		{hitReadSQL, "%d watch hits disagree with their article's read flag"},
		{hitTierCheckSQL, "%d watch hits disagree with their article's tier"},
	}); err != nil {
		return err
	}
	if err := t.checkCategories(ctx, r); err != nil {
		return err
	}
	if err := t.countErrors(ctx, r, []countCheck{
		// The summary queue (D158): a row whose article is gone, and a row
		// whose batch names no ledger row.
		{orphanQueueSQL, "%d summary_queue rows name an article that does not exist"},
		{orphanQueueBatchSQL, "%d summary_queue rows name a batch that is not in ai_batches"},
		// Dedup (D184): a row whose article is gone, which dropArticles never
		// leaves.
		{orphanDedupSQL, "%d dedup_keys rows name an article that does not exist"},
	}); err != nil {
		return err
	}
	assets, err := t.assetRecounts(ctx)
	if err != nil {
		return err
	}
	for _, a := range assets {
		if !AssetKeyRe.MatchString(a.key) {
			r.errorf("asset_refs row %q is not an asset key", a.key)
			continue
		}
		if a.n != a.refs {
			r.errorf("asset key %s: n %d, recount %d", a.key, a.n, a.refs)
		}
	}
	rowless, err := t.keyCounts(ctx, rowlessKeysSQL)
	if err != nil {
		return err
	}
	for _, k := range rowless {
		r.warnf("asset key %s is referenced by %d articles but has no asset_refs row", k.key, k.n)
	}
	return t.countErrors(ctx, r, []countCheck{
		{orphanAssetsSQL, "%d article_assets rows name an article that does not exist"},
	})
}

// countCheck is a count query of check's and the error it reports, with the
// count, when the count is above 0.
type countCheck struct{ q, format string }

// countErrors runs each query of cs in order and reports the ones above 0.
func (t *Tx) countErrors(ctx context.Context, r *Report, cs []countCheck) error {
	for _, c := range cs {
		n, err := t.count(ctx, c.q)
		if err != nil {
			return err
		}
		if n > 0 {
			r.errorf(c.format, n)
		}
	}
	return nil
}

// orphanSource is a category_sources row whose holder or feed is missing, or
// whose key has no known prefix.
type orphanSource struct {
	src      string
	category int64
	live     bool // its holder is the tree or a live branch
	feedGone bool // an f: key whose feed does not exist
}

// checkCategories is check's category part (D136), beside the
// watch rules': the counters, the ghost, orphan and mismatched hits, the
// orphan sorts rows, and the interrupted deletions as warnings.
func (t *Tx) checkCategories(ctx context.Context, r *Report) error {
	cats, err := t.categoryRecounts(ctx)
	if err != nil {
		return err
	}
	for _, c := range cats {
		if c.total != c.hits {
			r.errorf("%s: total %d, recount %d", c.label(), c.total, c.hits)
		}
		if c.unread != c.unreadH {
			r.errorf("%s: unread %d, recount %d", c.label(), c.unread, c.unreadH)
		}
		checkBuckets(r, c.label(), c.unread, c.ut, c.utH)
	}
	missing, err := t.count(ctx, sentinelMissingSQL)
	if err != nil {
		return err
	}
	if missing > 0 {
		r.errorf("the No category row (id %d) is missing from categories; --repair recreates it", NoCategory)
	}
	ghosts, err := t.keyCounts(ctx, ghostCatHitsSQL)
	if err != nil {
		return err
	}
	for _, g := range ghosts {
		r.errorf("%d category hits name branch %s, which does not exist", g.n, g.key)
	}
	if err := t.countErrors(ctx, r, []countCheck{
		{orphanCatHitsSQL, "%d category hits name an article that does not exist"},
		{catHitReadSQL, "%d category hits disagree with their article's read flag"},
		{catHitTierCheckSQL, "%d category hits disagree with their article's tier"},
		{orphanSortsSQL, "%d category_sorts rows name an article that does not exist"},
	}); err != nil {
		return err
	}
	orphans, err := queryAll(ctx, t.tx, func(rows *sql.Rows, o *orphanSource) error {
		return rows.Scan(&o.src, &o.category, &o.live, &o.feedGone)
	}, orphanSourcesSQL)
	if err != nil {
		return err
	}
	for _, o := range orphans {
		if o.feedGone {
			r.errorf("category source %q names feed %s, which does not exist", o.src, o.src[2:])
		}
		if !o.live {
			r.errorf("category source %q names branch %d, which is not live", o.src, o.category)
		}
		if o.live && !o.feedGone {
			r.errorf("category source %q is neither a tag (t:) nor a feed (f:) key", o.src)
		}
	}
	for _, l := range interruptedDeletions(cats) {
		r.warnf("%s", l)
	}
	return nil
}

// Check runs `drr store check` (spec §2.4; D74): check's list in one read
// transaction. It writes nothing and reads no file but lists the assets/
// directories, for the stranded atomic-write leftovers (warnings, D78).
func (s *Store) Check(ctx context.Context) (*Report, error) {
	r := &Report{}
	if err := s.Read(ctx, func(tx *Tx) error { return tx.check(ctx, r) }); err != nil {
		return nil, err
	}
	// The store-wide staging leftovers of any age: the listing only. Repair
	// removes the stale ones; a young one may be a live writer's.
	ls, err := s.tempLeftovers()
	if err != nil {
		r.warnf("atomic-write leftovers not listed: %v", err)
	}
	now := time.Now()
	for _, l := range ls {
		r.warnf("stray atomic-write leftover %s (%s, removed by --repair once older than %dh)",
			l.rel, now.Sub(l.mod).Round(time.Minute), int(tempSweepMaxAge/time.Hour))
	}
	return r, nil
}

// errRefused rolls back a repair whose precondition failed.
var errRefused = errors.New("repair refused")

// Repair runs `drr store check --repair` (spec §2.4, decision D44; D74, D77).
// In one write transaction it first requires `integrity_check` = ok and then
// every article's body present and its framing sound (bodies) — otherwise it
// rolls back, writing nothing, and returns the failures under a refusal line,
// because absolute rewrites from a recount over damaged pages could zero a
// live key's n, and the sweep would unlink media a live article references;
// and the cb that rewrite recounts sums isize, which a damaged or missing body
// leaves unverified (nothing can recreate a body: it is the article's source
// of truth, spec §3.2). Then rewrite applies every
// repair a recount can make. Repair then sweeps and re-checks: the returned
// report is the re-check plus the Repaired list. (The precondition runs inside
// the repair's own write transaction rather than a separate read: the recount
// it writes is the one taken under the write lock.) The sweep and the re-check
// run under context.WithoutCancel, D50's rule for work after a COMMIT: the
// repair is durable by then, so a caller that goes away must not cut the sweep
// short or lose the report of what was repaired. For the same reason a re-check
// that cannot run does not lose it either: Repair then returns the Repaired
// list (and any sweep warning) beside the error, with an error line saying the
// re-check did not run, so the report never reads as a clean store.
func (s *Store) Repair(ctx context.Context) (*Report, error) {
	var repaired []string
	pre := &Report{}
	err := s.Write(ctx, func(tx *Tx) error {
		intact, err := tx.integrity(ctx, pre)
		if err != nil {
			return err
		}
		if !intact {
			return errRefused
		}
		sound, err := tx.bodies(ctx, pre)
		if err != nil {
			return err
		}
		if !sound {
			return errRefused
		}
		repaired, err = tx.rewrite(ctx)
		return err
	})
	if errors.Is(err, errRefused) {
		pre.Errors = append([]string{"repair refused: integrity_check failed, a body is damaged or an article has no body; nothing was written"}, pre.Errors...)
		return pre, nil
	}
	if err != nil {
		return nil, err
	}
	post := context.WithoutCancel(ctx)
	_, sweepErr := s.SweepAssets(post)
	removed, _, leftErr := s.SweepTempLeftovers(time.Now())
	for _, f := range removed {
		repaired = append(repaired, "removed stale atomic-write leftover "+f)
	}
	r, err := s.Check(post)
	if err != nil {
		r = &Report{}
		r.errorf("the post-repair check could not run: %v", err)
	}
	if sweepErr != nil {
		r.warnf("asset sweep after the repair: %v", sweepErr)
	}
	if leftErr != nil {
		r.warnf("atomic-write leftover sweep after the repair: %v", leftErr)
	}
	r.Repaired = repaired
	return r, err
}

// rewrite is Repair's write half, the documented exception to "counters move
// only by relative SQL": from the recounts it rewrites each feed's
// total/unread/cb; deletes the hits whose rule or article is gone and
// re-mirrors every hit's read from its article; rewrites each watch rule's
// counters; does the same for the category hits (whose branch or article is
// gone, an article that loses its last hit getting No category's) and each
// categories row, and deletes the sorts rows whose article is gone
// (D136); each feed's, rule's and categories row's counters include its
// unread buckets (D189); deletes the article_assets rows and the body rows
// whose article is gone (D77); sets every EXISTING asset_refs.n to its live references (it
// creates no row, §3.5; an unreferenced key gets 0, for the sweep); rewrites
// each feed's ab from its owner sum, after n, which decides which rows count;
// and rebuilds articles_fts from articles.title. It bumps gen and rgen, and
// cgen when it deleted or re-mirrored a category hit (a lane's members
// changed below its top), and returns one line per change. An interrupted
// branch deletion is no drift and stays as it is.
func (t *Tx) rewrite(ctx context.Context) ([]string, error) {
	var out []string
	note := func(format string, args ...any) { out = append(out, fmt.Sprintf(format, args...)) }
	// affected runs q and notes how many rows it changed, if any.
	affected := func(q, format string) (int, error) {
		n, err := t.execCount(ctx, q)
		if err != nil {
			return 0, err
		}
		if n > 0 {
			note(format, n)
		}
		return n, nil
	}
	feeds, err := t.feedRecounts(ctx)
	if err != nil {
		return nil, err
	}
	for _, f := range feeds {
		counts := f.total == f.rTotal && f.unread == f.rUnread && f.cb == f.rCB
		if counts && f.ut == f.rUT {
			continue
		}
		args := append([]any{f.rTotal, f.rUnread, f.rCB}, f.rUT.args()...)
		if _, err := t.tx.ExecContext(ctx, `UPDATE feeds SET total = ?, unread = ?, cb = ?, `+utRewrite+` WHERE id = ?`,
			append(args, f.id)...); err != nil {
			return nil, err
		}
		if !counts {
			note("feed %d: total/unread/cb %d/%d/%d → %d/%d/%d", f.id, f.total, f.unread, f.cb, f.rTotal, f.rUnread, f.rCB)
		}
		if f.ut != f.rUT {
			note("feed %d: ut %v → %v", f.id, f.ut, f.rUT)
		}
	}
	if _, err := affected(`DELETE FROM watch_hits
WHERE rule NOT IN (SELECT name FROM watch_rules) OR article_id NOT IN (SELECT id FROM articles)`,
		"deleted %d watch hits whose rule or article does not exist"); err != nil {
		return nil, err
	}
	if _, err := affected(`UPDATE watch_hits SET read = (SELECT a.read FROM articles a WHERE a.id = article_id)
WHERE read <> (SELECT a.read FROM articles a WHERE a.id = article_id)`,
		"re-mirrored %d watch hits from their articles' read flags"); err != nil {
		return nil, err
	}
	retieredRules, err := affected(`UPDATE watch_hits SET tier = (SELECT a.tier FROM articles a WHERE a.id = article_id)
WHERE tier IS NOT (SELECT a.tier FROM articles a WHERE a.id = article_id)`,
		"re-mirrored %d watch hits from their articles' tiers")
	if err != nil {
		return nil, err
	}
	rules, err := t.ruleCounts(ctx)
	if err != nil {
		return nil, err
	}
	for _, c := range rules {
		counts := c.total == c.hits && c.unread == c.unreadH
		if counts && c.ut == c.utH {
			continue
		}
		args := append([]any{c.hits, c.unreadH}, c.utH.args()...)
		if _, err := t.tx.ExecContext(ctx, `UPDATE watch_rules SET total = ?, unread = ?, `+utRewrite+` WHERE name = ?`,
			append(args, c.name)...); err != nil {
			return nil, err
		}
		if !counts {
			note("watch rule %q: total/unread %d/%d → %d/%d", c.name, c.total, c.unread, c.hits, c.unreadH)
		}
		if c.ut != c.utH {
			note("watch rule %q: ut %v → %v", c.name, c.ut, c.utH)
		}
	}
	// The sentinel's row first (D136): its hits are not ghosts, and
	// deleting them to write them back would run on every repair.
	if _, err := affected(sentinelRestoreSQL, "recreated the No category row (%d)"); err != nil {
		return nil, err
	}
	// A sorted article whose last hit goes here would be in no lane, not
	// even No category: it gets the sentinel's hit, as DeleteCategoryBatch's
	// orphans do (D136); an unsortable or never-sorted one stays
	// in no lane, as the design has it; the recount below then sets every
	// branch's counters from the hits, the sentinel's included.
	ghosts, err := queryAll(ctx, t.tx, func(r *sql.Rows, id *int64) error { return r.Scan(id) }, `DELETE FROM category_hits
WHERE category NOT IN (SELECT id FROM categories) OR article_id NOT IN (SELECT id FROM articles)
RETURNING article_id`)
	if err != nil {
		return nil, err
	}
	ghostCats := len(ghosts)
	if ghostCats > 0 {
		note("deleted %d category hits whose branch or article does not exist", ghostCats)
		sorted, err := queryAll(ctx, t.tx, func(r *sql.Rows, id *int64) error { return r.Scan(id) }, repairSortedSQL, jsonInts(ghosts), sortSorted)
		if err != nil {
			return nil, err
		}
		orphans, err := t.orphansToNoCategory(ctx, sorted)
		if err != nil {
			return nil, err
		}
		if len(orphans) > 0 {
			note("gave %d articles left in no branch the No category hit", len(orphans))
		}
	}
	remirroredCats, err := affected(`UPDATE category_hits SET read = (SELECT a.read FROM articles a WHERE a.id = article_id)
WHERE read <> (SELECT a.read FROM articles a WHERE a.id = article_id)`,
		"re-mirrored %d category hits from their articles' read flags")
	if err != nil {
		return nil, err
	}
	retieredCats, err := affected(`UPDATE category_hits SET tier = (SELECT a.tier FROM articles a WHERE a.id = article_id)
WHERE tier IS NOT (SELECT a.tier FROM articles a WHERE a.id = article_id)`,
		"re-mirrored %d category hits from their articles' tiers")
	if err != nil {
		return nil, err
	}
	cats, err := t.categoryRecounts(ctx)
	if err != nil {
		return nil, err
	}
	for _, c := range cats {
		counts := c.total == c.hits && c.unread == c.unreadH
		if counts && c.ut == c.utH {
			continue
		}
		args := append([]any{c.hits, c.unreadH}, c.utH.args()...)
		if _, err := t.tx.ExecContext(ctx, `UPDATE categories SET total = ?, unread = ?, `+utRewrite+` WHERE id = ?`,
			append(args, c.id)...); err != nil {
			return nil, err
		}
		if !counts {
			note("%s: total/unread %d/%d → %d/%d", c.label(), c.total, c.unread, c.hits, c.unreadH)
		}
		if c.ut != c.utH {
			note("%s: ut %v → %v", c.label(), c.ut, c.utH)
		}
	}
	if _, err := affected(`DELETE FROM category_sorts WHERE article_id NOT IN (SELECT id FROM articles)`,
		"deleted %d category_sorts rows whose article does not exist"); err != nil {
		return nil, err
	}
	if _, err := affected(`DELETE FROM summary_queue WHERE article_id NOT IN (SELECT id FROM articles)`,
		"deleted %d summary_queue rows whose article does not exist"); err != nil {
		return nil, err
	}
	if _, err := affected(`UPDATE summary_queue SET batch = NULL
WHERE batch IS NOT NULL AND batch NOT IN (SELECT id FROM ai_batches)`,
		"released %d summary_queue rows whose batch is not in ai_batches"); err != nil {
		return nil, err
	}
	if _, err := affected(`DELETE FROM dedup_keys WHERE article_id NOT IN (SELECT id FROM articles)`,
		"deleted %d dedup_keys rows whose article does not exist"); err != nil {
		return nil, err
	}
	if _, err := affected(repairOrphanSourcesSQL, "deleted %d category_sources rows whose branch or feed does not exist or whose key has no known prefix"); err != nil {
		return nil, err
	}
	if _, err := affected(`DELETE FROM article_assets WHERE article_id NOT IN (SELECT id FROM articles)`,
		"deleted %d article_assets rows whose article does not exist"); err != nil {
		return nil, err
	}
	if _, err := affected(repairOrphanBodiesSQL, "deleted %d body rows whose article does not exist"); err != nil {
		return nil, err
	}
	assets, err := t.assetRecounts(ctx)
	if err != nil {
		return nil, err
	}
	for _, a := range assets {
		if a.n == a.refs {
			continue
		}
		if _, err := t.tx.ExecContext(ctx, `UPDATE asset_refs SET n = ? WHERE key = ?`, a.refs, a.key); err != nil {
			return nil, err
		}
		note("asset key %s: n %d → %d", a.key, a.n, a.refs)
	}
	if feeds, err = t.feedRecounts(ctx); err != nil {
		return nil, err
	}
	for _, f := range feeds {
		if f.ab == f.owned {
			continue
		}
		if _, err := t.tx.ExecContext(ctx, `UPDATE feeds SET ab = ? WHERE id = ?`, f.owned, f.id); err != nil {
			return nil, err
		}
		note("feed %d: ab %d → %d", f.id, f.ab, f.owned)
	}
	// DELETE, not FTS5's 'delete-all' command (decision D54): on this
	// contentless_delete table, after earlier per-row deletes, a read
	// connection that read the index before a 'delete-all' rebuild keeps a
	// stale view of it, and its integrity_check reports "fts5: corruption
	// found reading blob" until the connection is reopened. drr serve's read
	// pool is long-lived (TestRepairRebuildsFTSUnderAWarmReadConnection).
	if _, err := t.tx.ExecContext(ctx, `DELETE FROM articles_fts`); err != nil {
		return nil, err
	}
	type titled struct {
		id    int64
		title string
	}
	all, err := queryAll(ctx, t.tx, func(r *sql.Rows, a *titled) error { return r.Scan(&a.id, &a.title) },
		`SELECT id, coalesce(title, '') FROM articles ORDER BY id`)
	if err != nil {
		return nil, err
	}
	// Compiled once for the rebuild: the driver has no statement cache
	// (InsertArticles' note).
	insFTS, err := t.tx.PrepareContext(ctx, `INSERT INTO articles_fts(rowid, tf) VALUES (?, ?)`)
	if err != nil {
		return nil, err
	}
	defer insFTS.Close()
	for _, a := range all {
		if _, err := insFTS.ExecContext(ctx, a.id, Fold(a.title)); err != nil {
			return nil, err
		}
	}
	note("articles_fts rebuilt (%d rows)", len(all))
	if _, err := t.bump(ctx, "gen"); err != nil {
		return nil, err
	}
	if _, err := t.bump(ctx, "rgen"); err != nil {
		return nil, err
	}
	if ghostCats+remirroredCats > 0 {
		if _, err := t.bump(ctx, "cgen"); err != nil {
			return nil, err
		}
	}
	// A hit's tier is what a thresholded w: or c: lane reads
	// (D203): rewriting one changed its members, as a tier write
	// does (D189).
	if retieredRules+retieredCats > 0 {
		if _, err := t.bump(ctx, "tgen"); err != nil {
			return nil, err
		}
	}
	return out, nil
}
