package engine

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var ctx = context.Background()

// openT opens a store in a fresh temp dir, closed at cleanup.
func openT(t *testing.T, opt Options) *Store {
	t.Helper()
	return openAt(t, t.TempDir(), opt)
}

// openAt opens the store in dir, closed at cleanup.
func openAt(t *testing.T, dir string, opt Options) *Store {
	t.Helper()
	s, err := Open(ctx, dir, opt)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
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
	nf := NewFeed{FeedConfig: FeedConfig{URL: url, Title: url}}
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

// planOf returns the EXPLAIN QUERY PLAN detail lines of query, one per line.
func planOf(t *testing.T, s *Store, query string, args ...any) string {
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
	return strings.Join(lines, "\n")
}

func ptr[T any](v T) *T { return &v }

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

// articleRow is the SQL side of one article.
type articleRow struct {
	ID, FetchedAt, Pack, Off, Len int64
	Feed                          int
	Published                     sql.NullInt64
	Title, Lang                   sql.NullString
	Read                          bool
	Saved                         sql.NullInt64
}

// articleRows returns every article row in id order.
func articleRows(t *testing.T, s *Store) []articleRow {
	t.Helper()
	var out []articleRow
	mustRead(t, s, func(tx *Tx) error {
		rows, err := tx.tx.QueryContext(ctx, `SELECT id, feed_id, fetched_at, published, title, lang, pack, off, len, read, saved
			FROM articles ORDER BY id`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var r articleRow
			if err := rows.Scan(&r.ID, &r.Feed, &r.FetchedAt, &r.Published, &r.Title, &r.Lang,
				&r.Pack, &r.Off, &r.Len, &r.Read, &r.Saved); err != nil {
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

// recountSQL is the property test's per-operation check, SQL only (no member
// reads): feed and rule counters against GROUP BY recounts, the hit mirror,
// orphan hits, ab against the owner sums, and the FTS rowid set. It returns
// one line per violation.
func recountSQL(t *testing.T, s *Store) []string {
	t.Helper()
	var bad []string
	mustRead(t, s, func(tx *Tx) error {
		for _, q := range []string{
			`SELECT 'feed ' || f.id || ' total/unread ' || f.total || '/' || f.unread || ' vs ' || coalesce(c.n, 0) || '/' || coalesce(c.u, 0)
			 FROM feeds f LEFT JOIN (SELECT feed_id, count(*) AS n, sum(read = 0) AS u FROM articles GROUP BY feed_id) c ON c.feed_id = f.id
			 WHERE f.total <> coalesce(c.n, 0) OR f.unread <> coalesce(c.u, 0)`,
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

// digest is design §2.2's per-step state D_s: the settings that move, every
// row of feeds, articles (with a hash of its member bytes), watch_rules,
// watch_hits, seen and recipes, the asset_refs rows with n > 0, and the FTS
// rowid set. One line per fact, in a fixed order.
func digest(t *testing.T, s *Store) []string {
	t.Helper()
	var out []string
	st := settingsOf(t, s)
	out = append(out, fmt.Sprintf("settings pack=%d pack_size=%d fetched_at=%d gen=%d rgen=%d dd=%d",
		st.Pack, st.PackSize, st.FetchedAt, st.Gen, st.RGen, st.DedupDays))
	mustRead(t, s, func(tx *Tx) error {
		feeds, err := tx.Feeds(ctx)
		if err != nil {
			return err
		}
		for _, f := range feeds {
			out = append(out, fmt.Sprintf("feed %+v", f))
		}
		for _, q := range []string{
			`SELECT 'rule ' || name || ' ' || spec || ' ' || since || ' ' || total || ' ' || unread FROM watch_rules ORDER BY name`,
			`SELECT 'hit ' || article_id || ' ' || rule || ' ' || read FROM watch_hits ORDER BY article_id, rule`,
			`SELECT 'seen ' || feed_id || ' ' || hash || ' ' || day FROM seen ORDER BY feed_id, hash`,
			`SELECT 'recipe ' || name || ' ' || coalesce(ingest, '') || ' ' || coalesce(pipe, '') || ' ' || coalesce(secrets, '') FROM recipes ORDER BY name`,
			`SELECT 'ref ' || key || ' ' || n || ' ' || coalesce(owner_feed, -1) || ' ' || size FROM asset_refs WHERE n > 0 ORDER BY key`,
			`SELECT 'fts ' || rowid FROM articles_fts ORDER BY rowid`,
		} {
			lines, err := queryLines(tx, q)
			if err != nil {
				return err
			}
			out = append(out, lines...)
		}
		return nil
	})
	for _, r := range articleRows(t, s) {
		m, err := s.ReadMember(r.Pack, r.Off, r.Len)
		if err != nil {
			t.Fatalf("digest: article %d: %v", r.ID, err)
		}
		out = append(out, fmt.Sprintf("article %+v member %x", r, sha256.Sum256(m)))
	}
	return out
}

func queryLines(tx *Tx, q string) ([]string, error) {
	rows, err := tx.tx.QueryContext(ctx, q)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			return nil, err
		}
		out = append(out, line)
	}
	return out, rows.Err()
}

// fullState is design §2.2's F: the digest plus every asset_refs row (n = 0
// included), the assets/ listing and every pack file's bytes.
func fullState(t *testing.T, s *Store) []string {
	t.Helper()
	out := digest(t, s)
	mustRead(t, s, func(tx *Tx) error {
		lines, err := queryLines(tx, `SELECT 'allref ' || key || ' ' || n || ' ' || coalesce(owner_feed, -1) || ' ' || size FROM asset_refs ORDER BY key`)
		out = append(out, lines...)
		return err
	})
	for _, sub := range []string{assetsDir, packsDir} {
		root := filepath.Join(s.Dir(), sub)
		err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			b, err := os.ReadFile(p) //nolint:gosec // G122: the test's own temp tree, no symlinks
			if err != nil {
				return err
			}
			rel, _ := filepath.Rel(s.Dir(), p)
			out = append(out, fmt.Sprintf("file %s %x", filepath.ToSlash(rel), sha256.Sum256(b)))
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return out
}

// diffLines reports the first difference between two states.
func diffLines(got, want []string) string {
	for i := range max(len(got), len(want)) {
		var g, w string
		if i < len(got) {
			g = got[i]
		}
		if i < len(want) {
			w = want[i]
		}
		if g != w {
			return fmt.Sprintf("line %d:\n got %s\nwant %s", i, g, w)
		}
	}
	return ""
}

// snapshotStore captures the CLOSED store at dir into snap: drr.db through
// SQLite (VACUUM INTO keeps user_version, the settings rows and
// sqlite_sequence — no code copies a SQLite file byte-wise, spec §2.3), and
// packs/ and assets/ as plain file copies.
func snapshotStore(t *testing.T, dir, snap string) {
	t.Helper()
	vacuumInto(t, filepath.Join(dir, "drr.db"), filepath.Join(snap, "drr.db"))
	for _, sub := range []string{packsDir, assetsDir} {
		copyTree(t, filepath.Join(dir, sub), filepath.Join(snap, sub))
	}
}

// restoreStore materializes snap into a fresh dir, the same way.
func restoreStore(t *testing.T, snap string) string {
	t.Helper()
	dir := t.TempDir()
	snapshotStore(t, snap, dir)
	return dir
}

func vacuumInto(t *testing.T, src, dst string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(dst), 0o750); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", "file:"+src+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.ExecContext(ctx, `VACUUM INTO ?`, dst); err != nil {
		t.Fatalf("VACUUM INTO: %v", err)
	}
}

func copyTree(t *testing.T, src, dst string) {
	t.Helper()
	err := filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o750)
		}
		b, err := os.ReadFile(p) //nolint:gosec // G122: the test's own temp tree, no symlinks
		if err != nil {
			return err
		}
		return os.WriteFile(target, b, 0o640)
	})
	if err != nil {
		t.Fatal(err)
	}
}
