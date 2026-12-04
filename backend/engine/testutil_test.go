package engine

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Parallel tests (D116). A test that takes about 0.1 s or more calls
// t.Parallel when it touches no package seam, as do the oracle's seed
// subtests and the two checkAgainstBrute tests. A test that swaps a seam
// stays serial: the timeouts (SetTimeoutsForTest, busyTimeoutMS,
// acquireTimeout), onFatal, backup.go's linkFile and backupClaimed
// (failLinks, onClaim), slog's default logger (captureSlog), and the schema
// history `migrations` (withMigration). Go starts a package's parallel tests
// only once every serial one has returned, its Cleanups included, so a serial
// test's swap never overlaps them; a parallel test that swapped one would race
// every other.

var ctx = context.Background()

// openT opens a store in a fresh temp dir, closed at cleanup.
func openT(t *testing.T, opt Options) *Store {
	t.Helper()
	return openAt(t, t.TempDir(), opt)
}

// openAt opens the store in dir, closed at cleanup. A dir with no drr.db is
// created with Mode Migrate: only Migrate creates a store (D101).
func openAt(t *testing.T, dir string, opt Options) *Store {
	t.Helper()
	if _, err := os.Stat(filepath.Join(dir, FileName)); err != nil {
		opt.Mode = Migrate
	}
	s, err := Open(ctx, dir, opt)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

// captureSlog points slog's default logger at a buffer for the rest of the
// test, restored through t.Cleanup so a t.Fatal cannot leave the package
// logger writing into a dead test's buffer.
func captureSlog(t *testing.T) *bytes.Buffer {
	t.Helper()
	prev := slog.Default()
	t.Cleanup(func() { slog.SetDefault(prev) })
	var logs bytes.Buffer
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	return &logs
}

// mustWrite runs fn in one write transaction and fails the test on error.
func mustWrite(t *testing.T, s *Store, fn func(*Tx) error) {
	t.Helper()
	if err := s.Write(ctx, fn); err != nil {
		t.Fatalf("Write: %v", err)
	}
}

// mustRead runs fn in one read transaction and fails the test on error.
func mustRead(t *testing.T, s *Store, fn func(*Tx) error) {
	t.Helper()
	if err := s.Read(ctx, fn); err != nil {
		t.Fatalf("Read: %v", err)
	}
}

// settingsOf reads the settings in their own read transaction.
func settingsOf(t *testing.T, s *Store) Settings {
	t.Helper()
	var st Settings
	mustRead(t, s, func(tx *Tx) (err error) { st, err = tx.Settings(ctx); return err })
	return st
}

// addFeed inserts a feed with url and the given config tweaks, returning its
// id.
func addFeed(t *testing.T, s *Store, url string, tweak ...func(*NewFeed)) int {
	t.Helper()
	nf := NewFeed{URL: url, Title: url}
	for _, f := range tweak {
		f(&nf)
	}
	var id int
	mustWrite(t, s, func(tx *Tx) (err error) { id, err = tx.InsertFeed(ctx, nf); return err })
	return id
}

// feedRow reads one feed in its own read transaction.
func feedRow(t *testing.T, s *Store, id int) FeedRow {
	t.Helper()
	var f FeedRow
	mustRead(t, s, func(tx *Tx) (err error) { f, err = tx.Feed(ctx, id); return err })
	return f
}

// planLines returns the EXPLAIN QUERY PLAN detail lines of query, in order.
func planLines(t *testing.T, s *Store, query string, args ...any) []string {
	t.Helper()
	var lines []string
	mustRead(t, s, func(tx *Tx) error {
		rows, err := tx.tx.QueryContext(ctx, "EXPLAIN QUERY PLAN "+query, args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id, parent, notused int
			var detail string
			if err := rows.Scan(&id, &parent, &notused, &detail); err != nil {
				return err
			}
			lines = append(lines, detail)
		}
		return rows.Err()
	})
	return lines
}

// prepT prepares one article with a fresh gzip writer.
func prepT(t *testing.T, ad ArticleData) *Prepared {
	t.Helper()
	p, err := Prepare(ad, nil)
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	return p
}

// phase appends one article per title for feed at stamp, in one Write
// (Prepare + Append), content "<p>title</p>".
func phase(t *testing.T, s *Store, stamp int64, feed int, titles ...string) AppendResult {
	t.Helper()
	arts := make([]*Prepared, len(titles))
	for i, title := range titles {
		arts[i] = prepT(t, ArticleData{FeedID: feed, FetchedAt: stamp, Title: title, Content: "<p>" + title + "</p>"})
	}
	var r AppendResult
	mustWrite(t, s, func(tx *Tx) (err error) { r, err = tx.Append(ctx, stamp, arts, nil); return err })
	return r
}

// tierOf is a tier for a fixture (D189): tierOf(TierSkip) is a
// value, and a nil *int is unscored.
func tierOf(v int) *int { return &v }

// tiered is one article for appendTiered: its title and its tier.
type tiered struct {
	title string
	tier  *int
}

// appendTiered appends one article per entry for feed at stamp, in one Write
// (Prepare + Append), each with its tier (D189), and returns the
// ids.
func appendTiered(t *testing.T, s *Store, stamp int64, feed int, arts ...tiered) []int64 {
	t.Helper()
	preps := make([]*Prepared, len(arts))
	for i, a := range arts {
		preps[i] = prepT(t, ArticleData{FeedID: feed, FetchedAt: stamp, Title: a.title, Content: "<p>" + a.title + "</p>"})
		preps[i].Tier = a.tier
	}
	var r AppendResult
	mustWrite(t, s, func(tx *Tx) (err error) { r, err = tx.Append(ctx, stamp, preps, nil); return err })
	return r.IDs
}

// utOf reads one counted row's unread buckets and unread (D189):
// table is feeds or categories, keyed by id, or watch_rules, by name.
func utOf(t *testing.T, s *Store, table string, key any) (Buckets, int64) {
	t.Helper()
	col := "id"
	if table == "watch_rules" {
		col = "name"
	}
	var b Buckets
	var unread int64
	mustRead(t, s, func(tx *Tx) error {
		return tx.tx.QueryRowContext(ctx, `SELECT ut0, ut1, ut2, ut3, ut4, unread FROM `+table+` WHERE `+col+` = ?`, key).
			Scan(&b[0], &b[1], &b[2], &b[3], &b[4], &unread)
	})
	return b, unread
}

// assetKey is the n-th test asset key.
func assetKey(n int) string { return fmt.Sprintf("assets/%02x/%016x.webp", n%256, n) }

// writeAsset writes an asset file into the data dir, as the fan-out's upload
// would.
func writeAsset(t *testing.T, s *Store, key string, body []byte) {
	t.Helper()
	p, err := assetPath(s.Dir(), key)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, body, 0o640); err != nil {
		t.Fatal(err)
	}
}

// articleRow is the SQL side of one article (its body aside).
type articleRow struct {
	ID, FetchedAt, ISize int64
	Feed                 int
	Published            sql.NullInt64
	Title, Lang          sql.NullString
	Read                 bool
	Saved                sql.NullInt64
}

// articleRows returns every article row in id order.
func articleRows(t *testing.T, s *Store) []articleRow {
	t.Helper()
	var out []articleRow
	mustRead(t, s, func(tx *Tx) error {
		rows, err := tx.tx.QueryContext(ctx, `SELECT id, feed_id, fetched_at, published, title, lang, isize, read, saved
			FROM articles ORDER BY id`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var r articleRow
			if err := rows.Scan(&r.ID, &r.Feed, &r.FetchedAt, &r.Published, &r.Title, &r.Lang,
				&r.ISize, &r.Read, &r.Saved); err != nil {
				return err
			}
			out = append(out, r)
		}
		return rows.Err()
	})
	return out
}

// assetRef is one asset_refs row.
type assetRef struct {
	N, Size int64
	Owner   sql.NullInt64
}

// assetRefs returns every asset_refs row by key.
func assetRefs(t *testing.T, s *Store) map[string]assetRef {
	t.Helper()
	out := map[string]assetRef{}
	mustRead(t, s, func(tx *Tx) error {
		rows, err := tx.tx.QueryContext(ctx, `SELECT key, n, owner_feed, size FROM asset_refs`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var k string
			var r assetRef
			if err := rows.Scan(&k, &r.N, &r.Owner, &r.Size); err != nil {
				return err
			}
			out[k] = r
		}
		return rows.Err()
	})
	return out
}

// queryInt runs a one-value query in a read transaction.
func queryInt(t *testing.T, s *Store, q string, args ...any) int64 {
	t.Helper()
	var v int64
	mustRead(t, s, func(tx *Tx) error { return tx.tx.QueryRowContext(ctx, q, args...).Scan(&v) })
	return v
}

// queryStrings runs a one-column text query in a read transaction.
func queryStrings(t *testing.T, s *Store, q string, args ...any) []string {
	t.Helper()
	var out []string
	mustRead(t, s, func(tx *Tx) (err error) {
		out, err = queryAll(ctx, tx.tx, func(r *sql.Rows, v *string) error { return r.Scan(v) }, q, args...)
		return err
	})
	return out
}

const day = int64(86400)

// appendAt appends arts at stamp (each article's FetchedAt is set to it) in
// one Write, with sizes as the stat gate's result, and returns the ids.
func appendAt(t *testing.T, s *Store, stamp int64, sizes map[string]int64, arts ...ArticleData) []int64 {
	t.Helper()
	preps := make([]*Prepared, len(arts))
	for i, ad := range arts {
		ad.FetchedAt = stamp
		preps[i] = prepT(t, ad)
	}
	var r AppendResult
	mustWrite(t, s, func(tx *Tx) (err error) { r, err = tx.Append(ctx, stamp, preps, sizes); return err })
	return r.IDs
}

// expire runs one Expire in its own Write and returns how many rows it
// deleted and whether it zeroed a reference.
func expire(t *testing.T, s *Store, now int64, budget int) (deleted int, zeroed bool) {
	t.Helper()
	mustWrite(t, s, func(tx *Tx) (err error) {
		deleted, err = tx.Expire(ctx, now, budget)
		zeroed = tx.ZeroedRefs()
		return err
	})
	return deleted, zeroed
}

// ids returns the article ids present, ascending.
func ids(t *testing.T, s *Store) []int64 {
	t.Helper()
	var out []int64
	for _, r := range articleRows(t, s) {
		out = append(out, r.ID)
	}
	return out
}

// checkOf runs Check and fails the test on an I/O error.
func checkOf(t *testing.T, s *Store) *Report {
	t.Helper()
	r, err := s.Check(ctx)
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	return r
}

// requireClean fails unless Check reports no errors and no warnings.
func requireClean(t *testing.T, s *Store) {
	t.Helper()
	r := checkOf(t, s)
	if !r.OK() || len(r.Warnings) > 0 {
		var b strings.Builder
		_, _ = r.WriteTo(&b)
		t.Fatalf("store check is not clean:\n%s", b.String())
	}
}

// exec runs raw SQL in its own write transaction: tests inject corruption
// with it.
func exec(t *testing.T, s *Store, q string, args ...any) {
	t.Helper()
	mustWrite(t, s, func(tx *Tx) error { _, err := tx.tx.ExecContext(ctx, q, args...); return err })
}

// recountSQL is the property test's per-operation check, SQL only (no body
// is decoded): feed counters (cb as Σ isize) and rule counters against GROUP
// BY recounts, the hit mirror, orphan hits, ab against the owner sums, the
// FTS rowid set, asset_refs.n against article_assets, the bodies id set
// against articles both ways (D77), and each category row's counters (the
// sentinel and gone rows included) against its hits, with no hit naming a
// missing row or article, every hit mirroring its article's read flag and no
// sorts row naming a missing article (D136), and no dedup row naming a
// missing article or disagreeing with its feed or fetched_at (D184),
// each feed's, rule's and category row's unread buckets against the unread
// rows or hits of each tier (D189), and every hit mirroring its article's
// tier (D203).
// It returns one line per violation.
func recountSQL(t *testing.T, s *Store) []string {
	t.Helper()
	var bad []string
	mustRead(t, s, func(tx *Tx) error {
		for _, q := range []string{
			`SELECT 'feed ' || f.id || ' total/unread/cb ' || f.total || '/' || f.unread || '/' || f.cb
			   || ' vs ' || coalesce(c.n, 0) || '/' || coalesce(c.u, 0) || '/' || coalesce(c.cb, 0)
			 FROM feeds f LEFT JOIN (SELECT feed_id, count(*) AS n, sum(read = 0) AS u, sum(isize) AS cb FROM articles GROUP BY feed_id) c
			   ON c.feed_id = f.id
			 WHERE f.total <> coalesce(c.n, 0) OR f.unread <> coalesce(c.u, 0) OR f.cb <> coalesce(c.cb, 0)`,
			`SELECT 'rule ' || r.name || ' total/unread ' || r.total || '/' || r.unread || ' vs ' || coalesce(h.n, 0) || '/' || coalesce(h.u, 0)
			 FROM watch_rules r LEFT JOIN (SELECT rule, count(*) AS n, sum(read = 0) AS u FROM watch_hits GROUP BY rule) h ON h.rule = r.name
			 WHERE r.total <> coalesce(h.n, 0) OR r.unread <> coalesce(h.u, 0)`,
			`SELECT 'hit ' || h.article_id || '/' || h.rule || ' read ' || h.read || ' vs article ' || coalesce(a.read, 'none')
			 FROM watch_hits h LEFT JOIN articles a ON a.id = h.article_id WHERE a.id IS NULL OR h.read <> a.read`,
			`SELECT 'hit ' || article_id || ' names missing rule ' || rule FROM watch_hits WHERE rule NOT IN (SELECT name FROM watch_rules)`,
			`SELECT 'feed ' || f.id || ' ab ' || f.ab || ' vs owner sum ' || coalesce(o.s, 0)
			 FROM feeds f LEFT JOIN (SELECT owner_feed, sum(size) AS s FROM asset_refs WHERE n > 0 GROUP BY owner_feed) o ON o.owner_feed = f.id
			 WHERE f.ab <> coalesce(o.s, 0)`,
			`SELECT 'fts row ' || rowid || ' has no article' FROM (SELECT rowid FROM articles_fts EXCEPT SELECT id FROM articles)`,
			`SELECT 'article ' || id || ' has no fts row' FROM (SELECT id FROM articles EXCEPT SELECT rowid FROM articles_fts)`,
			`SELECT 'asset ' || key || ' n ' || n || ' < 0' FROM asset_refs WHERE n < 0`,
			`SELECT 'asset ' || r.key || ' n ' || r.n || ' vs article_assets ' || coalesce(c.n, 0)
			 FROM asset_refs r LEFT JOIN (SELECT key, count(*) AS n FROM article_assets GROUP BY key) c ON c.key = r.key
			 WHERE r.n <> coalesce(c.n, 0)`,
			`SELECT 'article_assets key ' || key || ' has no asset_refs row' FROM (SELECT DISTINCT key FROM article_assets)
			 WHERE key NOT IN (SELECT key FROM asset_refs)`,
			`SELECT 'article_assets row ' || article_id || ' ' || key || ' has no article' FROM article_assets
			 WHERE article_id NOT IN (SELECT id FROM articles)`,
			`SELECT 'article ' || id || ' has no body row' FROM (SELECT id FROM articles EXCEPT SELECT id FROM bodies)`,
			`SELECT 'body row ' || id || ' has no article' FROM (SELECT id FROM bodies EXCEPT SELECT id FROM articles)`,
			`SELECT 'category ' || c.id || ' total/unread ' || c.total || '/' || c.unread || ' vs ' || coalesce(h.n, 0) || '/' || coalesce(h.u, 0)
			 FROM categories c LEFT JOIN (SELECT category, count(*) AS n, sum(read = 0) AS u FROM category_hits GROUP BY category) h
			   ON h.category = c.id
			 WHERE c.total <> coalesce(h.n, 0) OR c.unread <> coalesce(h.u, 0)`,
			`SELECT 'category hit ' || article_id || ' names missing category ' || category FROM category_hits
			 WHERE category NOT IN (SELECT id FROM categories)`,
			// A category hit mirrors its article's read flag as a watch hit
			// does, and goes with its article, as its sorts row does
			// (D136).
			`SELECT 'category hit ' || h.article_id || '/' || h.category || ' read ' || h.read || ' vs article ' || coalesce(a.read, 'none')
			 FROM category_hits h LEFT JOIN articles a ON a.id = h.article_id WHERE a.id IS NULL OR h.read <> a.read`,
			`SELECT 'sorts row ' || article_id || ' has no article' FROM category_sorts
			 WHERE article_id NOT IN (SELECT id FROM articles)`,
			// A hit mirrors its article's tier as it does its read flag
			// (D203): the hits' tiered twins read the hit's.
			`SELECT 'hit ' || h.article_id || '/' || h.rule || ' tier ' || coalesce(h.tier, 'none') || ' vs article ' || coalesce(a.tier, 'none')
			 FROM watch_hits h JOIN articles a ON a.id = h.article_id WHERE h.tier IS NOT a.tier`,
			`SELECT 'category hit ' || h.article_id || '/' || h.category || ' tier ' || coalesce(h.tier, 'none') || ' vs article ' || coalesce(a.tier, 'none')
			 FROM category_hits h JOIN articles a ON a.id = h.article_id WHERE h.tier IS NOT a.tier`,
			// A dedup row goes with its article and names its feed and
			// fetched_at (D184).
			`SELECT 'dedup row ' || k.article_id || ' feed/fetched_at ' || k.feed_id || '/' || k.fetched_at
			   || ' vs article ' || coalesce(a.feed_id || '/' || a.fetched_at, 'none')
			 FROM dedup_keys k LEFT JOIN articles a ON a.id = k.article_id
			 WHERE a.id IS NULL OR a.feed_id <> k.feed_id OR a.fetched_at <> k.fetched_at`,
			// The unread buckets: unscored, then tiers 0..3 (D189).
			// A hit's tier is its article's; a hit with no article is
			// unscored, as store check counts it.
			`SELECT 'feed ' || f.id || ' ut ' || f.ut0 || '/' || f.ut1 || '/' || f.ut2 || '/' || f.ut3 || '/' || f.ut4
			   || ' vs ' || coalesce(c.u0, 0) || '/' || coalesce(c.u1, 0) || '/' || coalesce(c.u2, 0) || '/' || coalesce(c.u3, 0) || '/' || coalesce(c.u4, 0)
			 FROM feeds f LEFT JOIN (SELECT feed_id, sum(read = 0 AND tier IS NULL) AS u0, sum(read = 0 AND tier = 0) AS u1,
			   sum(read = 0 AND tier = 1) AS u2, sum(read = 0 AND tier = 2) AS u3, sum(read = 0 AND tier = 3) AS u4
			   FROM articles GROUP BY feed_id) c ON c.feed_id = f.id
			 WHERE f.ut0 <> coalesce(c.u0, 0) OR f.ut1 <> coalesce(c.u1, 0) OR f.ut2 <> coalesce(c.u2, 0)
			   OR f.ut3 <> coalesce(c.u3, 0) OR f.ut4 <> coalesce(c.u4, 0)`,
			`SELECT 'rule ' || r.name || ' ut ' || r.ut0 || '/' || r.ut1 || '/' || r.ut2 || '/' || r.ut3 || '/' || r.ut4
			   || ' vs ' || coalesce(c.u0, 0) || '/' || coalesce(c.u1, 0) || '/' || coalesce(c.u2, 0) || '/' || coalesce(c.u3, 0) || '/' || coalesce(c.u4, 0)
			 FROM watch_rules r LEFT JOIN (SELECT h.rule, sum(h.read = 0 AND a.tier IS NULL) AS u0, sum(h.read = 0 AND a.tier = 0) AS u1,
			   sum(h.read = 0 AND a.tier = 1) AS u2, sum(h.read = 0 AND a.tier = 2) AS u3, sum(h.read = 0 AND a.tier = 3) AS u4
			   FROM watch_hits h LEFT JOIN articles a ON a.id = h.article_id GROUP BY h.rule) c ON c.rule = r.name
			 WHERE r.ut0 <> coalesce(c.u0, 0) OR r.ut1 <> coalesce(c.u1, 0) OR r.ut2 <> coalesce(c.u2, 0)
			   OR r.ut3 <> coalesce(c.u3, 0) OR r.ut4 <> coalesce(c.u4, 0)`,
			`SELECT 'category ' || g.id || ' ut ' || g.ut0 || '/' || g.ut1 || '/' || g.ut2 || '/' || g.ut3 || '/' || g.ut4
			   || ' vs ' || coalesce(c.u0, 0) || '/' || coalesce(c.u1, 0) || '/' || coalesce(c.u2, 0) || '/' || coalesce(c.u3, 0) || '/' || coalesce(c.u4, 0)
			 FROM categories g LEFT JOIN (SELECT h.category, sum(h.read = 0 AND a.tier IS NULL) AS u0, sum(h.read = 0 AND a.tier = 0) AS u1,
			   sum(h.read = 0 AND a.tier = 1) AS u2, sum(h.read = 0 AND a.tier = 2) AS u3, sum(h.read = 0 AND a.tier = 3) AS u4
			   FROM category_hits h LEFT JOIN articles a ON a.id = h.article_id GROUP BY h.category) c ON c.category = g.id
			 WHERE g.ut0 <> coalesce(c.u0, 0) OR g.ut1 <> coalesce(c.u1, 0) OR g.ut2 <> coalesce(c.u2, 0)
			   OR g.ut3 <> coalesce(c.u3, 0) OR g.ut4 <> coalesce(c.u4, 0)`,
		} {
			rows, err := tx.tx.QueryContext(ctx, q)
			if err != nil {
				return err
			}
			for rows.Next() {
				var line string
				if err := rows.Scan(&line); err != nil {
					rows.Close()
					return err
				}
				bad = append(bad, line)
			}
			if err := rows.Close(); err != nil {
				return err
			}
		}
		return nil
	})
	return bad
}
