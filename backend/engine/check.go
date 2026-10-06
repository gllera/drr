package engine

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
)

// Report is `drr store check`'s result.
type Report struct {
	Errors, Warnings, Repaired []string
}

// OK reports whether the check found no errors (warnings are crash residue
// and unreferenced-key notes, never failures).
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

// feedCount is one feed's recount from its rows and members.
type feedCount struct{ total, unread, cb int64 }

// recount is the member walk shared by Check and Repair: every live row
// checked against its pack and its member, with the counts the member-backed
// counters must equal.
type recount struct {
	feeds map[int]*feedCount
	// keys counts the live articles referencing each asset key.
	keys map[string]int64
	// unreadable counts rows whose member cannot be read and decoded (D44:
	// a repair refuses while any exists).
	unreadable int
}

// walk checks every article row against its pack and its member, reporting
// into r, and returns the recount. An unreadable member's cb share is its
// trailer's ISIZE when readable (the amount D41's delete would release).
func (t *Tx) walk(ctx context.Context, st Settings, r *Report) (*recount, error) {
	rc := &recount{feeds: map[int]*feedCount{}, keys: map[string]int64{}}
	rows, err := t.tx.QueryContext(ctx, `SELECT id, feed_id, fetched_at, coalesce(published, 0), coalesce(title, ''),
       coalesce(lang, ''), pack, off, len, read FROM articles ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	sizes := map[int64]int64{} // pack → file size, -1 when missing
	for rows.Next() {
		var (
			id, fetched, published, pack, off, n int64
			feed                                 int
			title, lang                          string
			read                                 bool
		)
		if err := rows.Scan(&id, &feed, &fetched, &published, &title, &lang, &pack, &off, &n, &read); err != nil {
			return nil, err
		}
		fc := rc.feeds[feed]
		if fc == nil {
			fc = &feedCount{}
			rc.feeds[feed] = fc
		}
		fc.total++
		if !read {
			fc.unread++
		}
		size, ok := sizes[pack]
		if !ok {
			size = -1
			if fi, err := os.Stat(packPath(t.s.packs.dir, pack)); err == nil {
				size = fi.Size()
			} else if !errors.Is(err, fs.ErrNotExist) {
				return nil, err
			}
			sizes[pack] = size
		}
		var bad string
		switch {
		case pack > st.Pack:
			bad = fmt.Sprintf("pack %d is above the current pack %d", pack, st.Pack)
		case size < 0:
			bad = fmt.Sprintf("pack %d is missing", pack)
		case off+n > size:
			bad = fmt.Sprintf("pack %d offset %d +%d ends past the file's end (%d bytes)", pack, off, n, size)
		case pack == st.Pack && off+n > st.PackSize:
			bad = fmt.Sprintf("pack %d offset %d +%d ends past the current pack's committed size %d", pack, off, n, st.PackSize)
		}
		if bad != "" {
			r.errorf("article %d (feed %d): %s", id, feed, bad)
			rc.unreadable++
			continue
		}
		m, err := t.s.ReadMember(pack, off, n)
		var ad ArticleData
		var isize int64
		if err == nil {
			ad, isize, err = decodeMember(m)
		}
		if err != nil {
			r.errorf("article %d (feed %d): member at pack %d offset %d is unreadable: %v", id, feed, pack, off, err)
			rc.unreadable++
			fc.cb += t.s.trailerISize(pack, off, n)
			continue
		}
		fc.cb += isize
		var diffs []string
		if ad.FeedID != feed {
			diffs = append(diffs, fmt.Sprintf("feed %d ≠ %d", feed, ad.FeedID))
		}
		if ad.FetchedAt != fetched {
			diffs = append(diffs, fmt.Sprintf("fetched_at %d ≠ %d", fetched, ad.FetchedAt))
		}
		if ad.Published != published {
			diffs = append(diffs, fmt.Sprintf("published %d ≠ %d", published, ad.Published))
		}
		if ad.Title != title {
			diffs = append(diffs, fmt.Sprintf("title %q ≠ %q", title, ad.Title))
		}
		if ad.Lang != lang {
			diffs = append(diffs, fmt.Sprintf("lang %q ≠ %q", lang, ad.Lang))
		}
		if len(diffs) > 0 {
			r.errorf("article %d (feed %d): row and member disagree: %s", id, feed, strings.Join(diffs, ", "))
		}
		for _, k := range AssetKeys(ad.Content) {
			rc.keys[k]++
		}
	}
	return rc, rows.Err()
}

// integrity runs PRAGMA integrity_check, reporting any line but "ok".
func (t *Tx) integrity(ctx context.Context, r *Report) (ok bool, err error) {
	rows, err := t.tx.QueryContext(ctx, `PRAGMA integrity_check`)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	ok = true
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			return false, err
		}
		if line != "ok" {
			r.errorf("integrity_check: %s", line)
			ok = false
		}
	}
	return ok, rows.Err()
}

// queryIDs runs a one-column integer query.
func (t *Tx) queryIDs(ctx context.Context, q string) ([]int64, error) {
	rows, err := t.tx.QueryContext(ctx, q)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var v int64
		if err := rows.Scan(&v); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// ruleCount is one rule's stored counters and their recount from its hits.
type ruleCount struct {
	name                         string
	total, unread, hits, unreadH int64
}

const ruleCountSQL = `SELECT r.name, r.total, r.unread, coalesce(h.n, 0), coalesce(h.u, 0) FROM watch_rules r
LEFT JOIN (SELECT rule, count(*) AS n, sum(read = 0) AS u FROM watch_hits GROUP BY rule) h ON h.rule = r.name
ORDER BY r.name`

func (t *Tx) ruleCounts(ctx context.Context) ([]ruleCount, error) {
	rows, err := t.tx.QueryContext(ctx, ruleCountSQL)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ruleCount
	for rows.Next() {
		var c ruleCount
		if err := rows.Scan(&c.name, &c.total, &c.unread, &c.hits, &c.unreadH); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// storedFeed is the member-backed counters a feed row stores.
type storedFeed struct {
	id                       int
	total, unread, cb, ab, o int64 // o: Σ size of the asset_refs rows it owns with n > 0
}

const storedFeedsSQL = `SELECT f.id, f.total, f.unread, f.cb, f.ab, coalesce(o.s, 0) FROM feeds f
LEFT JOIN (SELECT owner_feed, sum(size) AS s FROM asset_refs WHERE n > 0 GROUP BY owner_feed) o ON o.owner_feed = f.id
ORDER BY f.id`

func (t *Tx) storedFeeds(ctx context.Context) ([]storedFeed, error) {
	rows, err := t.tx.QueryContext(ctx, storedFeedsSQL)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []storedFeed
	for rows.Next() {
		var f storedFeed
		if err := rows.Scan(&f.id, &f.total, &f.unread, &f.cb, &f.ab, &f.o); err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// assetRow is one asset_refs row's key and count.
type assetRow struct {
	key string
	n   int64
}

func (t *Tx) assetRows(ctx context.Context) ([]assetRow, error) {
	rows, err := t.tx.QueryContext(ctx, `SELECT key, n FROM asset_refs ORDER BY key`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []assetRow
	for rows.Next() {
		var a assetRow
		if err := rows.Scan(&a.key, &a.n); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// check runs every read-only check of spec §2.4 / design §1.4 into r.
func (t *Tx) check(ctx context.Context, r *Report) error {
	if _, err := t.integrity(ctx, r); err != nil {
		return err
	}
	st, err := t.Settings(ctx)
	if err != nil {
		return err
	}
	rc, err := t.walk(ctx, st, r)
	if err != nil {
		return err
	}
	orphanFTS, err := t.queryIDs(ctx, `SELECT rowid FROM articles_fts EXCEPT SELECT id FROM articles ORDER BY 1`)
	if err != nil {
		return err
	}
	for _, id := range orphanFTS {
		r.errorf("FTS row %d has no article", id)
	}
	missingFTS, err := t.queryIDs(ctx, `SELECT id FROM articles EXCEPT SELECT rowid FROM articles_fts ORDER BY 1`)
	if err != nil {
		return err
	}
	for _, id := range missingFTS {
		r.errorf("article %d has no FTS row", id)
	}
	feeds, err := t.storedFeeds(ctx)
	if err != nil {
		return err
	}
	for _, f := range feeds {
		want := rc.feeds[f.id]
		if want == nil {
			want = &feedCount{}
		}
		if f.total != want.total {
			r.errorf("feed %d: total %d, recount %d", f.id, f.total, want.total)
		}
		if f.unread != want.unread {
			r.errorf("feed %d: unread %d, recount %d", f.id, f.unread, want.unread)
		}
		if f.cb != want.cb {
			r.errorf("feed %d: cb %d, recount %d", f.id, f.cb, want.cb)
		}
		if f.ab != f.o {
			r.errorf("feed %d: ab %d, owner sum %d", f.id, f.ab, f.o)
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
	}
	ghostRows, err := t.tx.QueryContext(ctx, `SELECT rule, count(*) FROM watch_hits
WHERE rule NOT IN (SELECT name FROM watch_rules) GROUP BY rule ORDER BY rule`)
	if err != nil {
		return err
	}
	for ghostRows.Next() {
		var (
			rule string
			n    int64
		)
		if err := ghostRows.Scan(&rule, &n); err != nil {
			ghostRows.Close()
			return err
		}
		r.errorf("%d watch hits name rule %q, which does not exist", n, rule)
	}
	if err := ghostRows.Close(); err != nil {
		return err
	}
	if err := ghostRows.Err(); err != nil {
		return err
	}
	var mismatched, orphans int64
	if err := t.tx.QueryRowContext(ctx, `SELECT count(*) FROM watch_hits h JOIN articles a ON a.id = h.article_id
WHERE h.read <> a.read`).Scan(&mismatched); err != nil {
		return err
	}
	if mismatched > 0 {
		r.errorf("%d watch hits disagree with their article's read flag", mismatched)
	}
	if err := t.tx.QueryRowContext(ctx, `SELECT count(*) FROM watch_hits
WHERE article_id NOT IN (SELECT id FROM articles)`).Scan(&orphans); err != nil {
		return err
	}
	if orphans > 0 {
		r.errorf("%d watch hits name an article that does not exist", orphans)
	}
	assets, err := t.assetRows(ctx)
	if err != nil {
		return err
	}
	rowed := map[string]bool{}
	for _, a := range assets {
		rowed[a.key] = true
		if !AssetKeyRe.MatchString(a.key) {
			r.errorf("asset_refs row %q is not an asset key", a.key)
			continue
		}
		if want := rc.keys[a.key]; a.n != want {
			r.errorf("asset key %s: n %d, recount %d", a.key, a.n, want)
		}
	}
	for _, k := range slices.Sorted(maps.Keys(rc.keys)) {
		if !rowed[k] {
			r.warnf("asset key %s is referenced by %d articles but has no asset_refs row", k, rc.keys[k])
		}
	}
	return nil
}

// errRollback ends a probe transaction without committing it.
var errRollback = errors.New("rollback")

// checkInFlight runs the two checks that look at an in-flight append inside a
// short BEGIN IMMEDIATE (rolled back), so no append of this or another
// process is running: what they find is crash residue, a warning, which the
// next append (or rotation) trims or empties (spec §3.3).
func (s *Store) checkInFlight(ctx context.Context, r *Report) error {
	err := s.db.Write(ctx, func(tx *sql.Tx) error {
		st, err := (&Tx{s: s, tx: tx}).Settings(ctx)
		if err != nil {
			return err
		}
		if fi, err := os.Stat(packPath(s.packs.dir, st.Pack)); err == nil && fi.Size() > st.PackSize {
			r.warnf("pack %d holds %d bytes past its committed size %d (crash residue; the next append trims it)",
				st.Pack, fi.Size()-st.PackSize, st.PackSize)
		}
		entries, err := os.ReadDir(s.packs.dir)
		if err != nil {
			return err
		}
		for _, e := range entries {
			n, err := strconv.ParseInt(strings.TrimSuffix(e.Name(), ".gz"), 10, 64)
			if err != nil || !strings.HasSuffix(e.Name(), ".gz") {
				continue
			}
			if n > st.Pack {
				r.warnf("pack %d is above the current pack %d (crash residue; the next rotation empties it)", n, st.Pack)
			}
		}
		return errRollback
	})
	if errors.Is(err, errRollback) {
		return nil
	}
	return err
}

// Check runs `drr store check` (spec §2.4): every check in one read
// transaction, then the in-flight probes. It writes nothing.
func (s *Store) Check(ctx context.Context) (*Report, error) {
	r := &Report{}
	if err := s.Read(ctx, func(tx *Tx) error { return tx.check(ctx, r) }); err != nil {
		return nil, err
	}
	if err := s.checkInFlight(ctx, r); err != nil {
		return nil, err
	}
	return r, nil
}

// errRefused rolls back a repair whose precondition failed.
var errRefused = errors.New("repair refused")

// Repair runs `drr store check --repair` (spec §2.4, decision D44). In one
// write transaction it first requires `integrity_check` = ok and every live
// member readable and decodable — otherwise it rolls back, writing nothing,
// and returns the failures, because an undercounted recount would set a live
// key's n to 0 and the sweep would unlink media live articles reference.
// Then it rewrites, from the recount: feeds.total/unread/cb; orphan hits
// (rule or article gone) deleted; watch_hits.read re-mirrored from
// articles.read; watch_rules.total/unread; every EXISTING asset_refs.n (none
// is created; an unreferenced key gets 0); feeds.ab from the owner sums; and
// articles_fts rebuilt (emptied, then every title re-folded). It bumps gen
// and rgen, then sweeps and re-checks: the returned report is the re-check
// plus the Repaired list. (The precondition runs inside the repair's own
// write transaction rather than a separate read: the members are read once,
// and the recount it writes is the one taken under the write lock.) The
// sweep and the re-check run under context.WithoutCancel, D50's rule for work
// after a COMMIT: the repair is durable by then, so a caller that goes away
// must not cut the sweep short or lose the report of what was repaired. For
// the same reason a re-check that cannot run does not lose it either: Repair
// then returns the Repaired list (and any sweep warning) beside the error,
// with an error line saying the re-check did not run, so the report never
// reads as a clean store.
func (s *Store) Repair(ctx context.Context) (*Report, error) {
	var repaired []string
	pre := &Report{}
	err := s.Write(ctx, func(tx *Tx) error {
		intact, err := tx.integrity(ctx, pre)
		if err != nil {
			return err
		}
		st, err := tx.Settings(ctx)
		if err != nil {
			return err
		}
		rc, err := tx.walk(ctx, st, pre)
		if err != nil {
			return err
		}
		if !intact || rc.unreadable > 0 {
			return errRefused
		}
		repaired, err = tx.rewrite(ctx, rc)
		return err
	})
	if errors.Is(err, errRefused) {
		pre.Errors = append([]string{"repair refused: integrity_check failed or a live member is unreadable; nothing was written"}, pre.Errors...)
		return pre, nil
	}
	if err != nil {
		return nil, err
	}
	post := context.WithoutCancel(ctx)
	_, sweepErr := s.SweepAssets(post)
	r, err := s.Check(post)
	if err != nil {
		r = &Report{}
		r.errorf("the post-repair check could not run: %v", err)
	}
	if sweepErr != nil {
		r.warnf("asset sweep after the repair: %v", sweepErr)
	}
	r.Repaired = repaired
	return r, err
}

// rewrite is Repair's write half: absolute rewrites, the documented
// exception to "counters move only by relative SQL".
func (t *Tx) rewrite(ctx context.Context, rc *recount) ([]string, error) {
	var out []string
	note := func(format string, args ...any) { out = append(out, fmt.Sprintf(format, args...)) }
	feeds, err := t.storedFeeds(ctx)
	if err != nil {
		return nil, err
	}
	for _, f := range feeds {
		want := rc.feeds[f.id]
		if want == nil {
			want = &feedCount{}
		}
		if f.total == want.total && f.unread == want.unread && f.cb == want.cb {
			continue
		}
		if _, err := t.tx.ExecContext(ctx, `UPDATE feeds SET total = ?, unread = ?, cb = ? WHERE id = ?`,
			want.total, want.unread, want.cb, f.id); err != nil {
			return nil, err
		}
		note("feed %d: total/unread/cb %d/%d/%d → %d/%d/%d", f.id, f.total, f.unread, f.cb, want.total, want.unread, want.cb)
	}
	res, err := t.tx.ExecContext(ctx, `DELETE FROM watch_hits
WHERE rule NOT IN (SELECT name FROM watch_rules) OR article_id NOT IN (SELECT id FROM articles)`)
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n > 0 {
		note("deleted %d watch hits whose rule or article does not exist", n)
	}
	res, err = t.tx.ExecContext(ctx, `UPDATE watch_hits SET read = (SELECT a.read FROM articles a WHERE a.id = article_id)
WHERE read <> (SELECT a.read FROM articles a WHERE a.id = article_id)`)
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n > 0 {
		note("re-mirrored %d watch hits from their articles' read flags", n)
	}
	rules, err := t.ruleCounts(ctx)
	if err != nil {
		return nil, err
	}
	for _, c := range rules {
		if c.total == c.hits && c.unread == c.unreadH {
			continue
		}
		if _, err := t.tx.ExecContext(ctx, `UPDATE watch_rules SET total = ?, unread = ? WHERE name = ?`,
			c.hits, c.unreadH, c.name); err != nil {
			return nil, err
		}
		note("watch rule %q: total/unread %d/%d → %d/%d", c.name, c.total, c.unread, c.hits, c.unreadH)
	}
	assets, err := t.assetRows(ctx)
	if err != nil {
		return nil, err
	}
	for _, a := range assets {
		if want := rc.keys[a.key]; a.n != want {
			if _, err := t.tx.ExecContext(ctx, `UPDATE asset_refs SET n = ? WHERE key = ?`, want, a.key); err != nil {
				return nil, err
			}
			note("asset key %s: n %d → %d", a.key, a.n, want)
		}
	}
	if feeds, err = t.storedFeeds(ctx); err != nil {
		return nil, err
	}
	for _, f := range feeds {
		if f.ab != f.o {
			if _, err := t.tx.ExecContext(ctx, `UPDATE feeds SET ab = ? WHERE id = ?`, f.o, f.id); err != nil {
				return nil, err
			}
			note("feed %d: ab %d → %d", f.id, f.ab, f.o)
		}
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
	rows, err := t.tx.QueryContext(ctx, `SELECT id, coalesce(title, '') FROM articles ORDER BY id`)
	if err != nil {
		return nil, err
	}
	type titled struct {
		id    int64
		title string
	}
	var all []titled
	for rows.Next() {
		var a titled
		if err := rows.Scan(&a.id, &a.title); err != nil {
			rows.Close()
			return nil, err
		}
		all = append(all, a)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for _, a := range all {
		if _, err := t.tx.ExecContext(ctx, `INSERT INTO articles_fts(rowid, tf) VALUES (?, ?)`, a.id, Fold(a.title)); err != nil {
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
	return out, nil
}
