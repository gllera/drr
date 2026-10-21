package engine

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
)

type migration struct {
	version int
	// rebuild marks a migration that rebuilds a table: it runs with
	// foreign_keys=OFF on the write connection (set before BEGIN — the pragma
	// is a no-op inside a transaction) and checks PRAGMA foreign_key_check
	// before COMMIT (spec §3.4).
	rebuild bool
	// up runs inside the migration's BEGIN IMMEDIATE; dir is the data dir,
	// for a migration that reads files beside drr.db (migrateV2).
	up func(ctx context.Context, tx *sql.Tx, dir string) error
}

// migrations is the ordered schema history: migrations[k-1].version == k (version 5
// adds seen.window, D92). A var so tests can append a version.
var migrations = []migration{{1, false, migrateV1}, {2, false, migrateV2}, {3, false, migrateV3}, {4, true, migrateV4}, {5, false, migrateV5}}

func latestVersion() int { return migrations[len(migrations)-1].version }

// schemaV1 is spec §3.4's schema, as version 1 created it; migrateV2 turns
// it into version 2 (its seen table gains window in version 5, D92). Columns the
// spec types as JSON are TEXT holding JSON (a declared type of "JSON" would get
// NUMERIC affinity).
const schemaV1 = `
CREATE TABLE feeds(
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  url TEXT NOT NULL UNIQUE,
  title TEXT, tag TEXT, nt INTEGER, exp INTEGER,
  recipe TEXT, ingest TEXT, pipe TEXT, secrets TEXT, dd INTEGER, dt INTEGER,
  etag TEXT, last_modified TEXT, bg BLOB,
  wm INTEGER, ferr TEXT, last_ok INTEGER, fail_streak INTEGER, last_new INTEGER,
  cb INTEGER NOT NULL DEFAULT 0,
  ab INTEGER NOT NULL DEFAULT 0,
  total INTEGER NOT NULL DEFAULT 0,
  unread INTEGER NOT NULL DEFAULT 0,
  created_at INTEGER);

CREATE TABLE articles(
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  feed_id INTEGER NOT NULL REFERENCES feeds(id),
  fetched_at INTEGER NOT NULL, published INTEGER, title TEXT, lang TEXT,
  pack INTEGER NOT NULL, off INTEGER NOT NULL, len INTEGER NOT NULL,
  read INTEGER NOT NULL DEFAULT 0,
  saved INTEGER);
CREATE INDEX articles_feed      ON articles(feed_id, id);
CREATE INDEX articles_unread    ON articles(feed_id, id) WHERE read = 0;
CREATE INDEX articles_unread_id ON articles(id) WHERE read = 0;
CREATE INDEX articles_saved     ON articles(saved) WHERE saved IS NOT NULL;

CREATE VIRTUAL TABLE articles_fts USING ` + ftsArgs + `;

CREATE TABLE recipes(name TEXT PRIMARY KEY, ingest TEXT, pipe TEXT, secrets TEXT);
CREATE TABLE watch_rules(name TEXT PRIMARY KEY, spec TEXT NOT NULL, since INTEGER NOT NULL,
  total INTEGER NOT NULL DEFAULT 0, unread INTEGER NOT NULL DEFAULT 0);
CREATE TABLE watch_hits(article_id INTEGER, rule TEXT, read INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY(article_id, rule)) WITHOUT ROWID;
CREATE INDEX watch_rule   ON watch_hits(rule, article_id);
CREATE INDEX watch_unread ON watch_hits(rule, article_id) WHERE read = 0;
CREATE TABLE seen(feed_id INTEGER, hash INTEGER, day INTEGER, PRIMARY KEY(feed_id, hash)) WITHOUT ROWID;
CREATE TABLE asset_refs(key TEXT PRIMARY KEY, n INTEGER NOT NULL, owner_feed INTEGER,
  size INTEGER NOT NULL) WITHOUT ROWID;
CREATE TABLE settings(key TEXT PRIMARY KEY, value);
`

func migrateV1(ctx context.Context, tx *sql.Tx, _ string) error {
	if _, err := tx.ExecContext(ctx, schemaV1); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, fmt.Sprintf("PRAGMA application_id = %d", ApplicationID)); err != nil {
		return err
	}
	instance, err := newInstance()
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO settings(key, value) VALUES
		('instance', ?), ('gen', 0), ('rgen', 0), ('fetched_at', 0), ('pack', 0), ('pack_size', 0)`,
		instance)
	return err
}

// newInstance is a fresh settings.instance: 128 random bits in hex, drawn
// when a database is created and again for every backup's copy (BackupTo,
// D99).
func newInstance() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

// dropV1Refs drops schema 1's member references (D74). migrateV2 runs it
// while the rows are still small: a DROP COLUMN rewrites every row of the
// table, so run after the bodies were filled it would copy every body again.
const dropV1Refs = `
ALTER TABLE articles DROP COLUMN pack;
ALTER TABLE articles DROP COLUMN off;
ALTER TABLE articles DROP COLUMN len;
`

// schemaV2 is what version 2 adds (D74): an article's isize (its member's
// uncompressed length, the cb unit) and body (the gzip member, byte for byte)
// on its row, and the asset keys each article references in article_assets,
// so a delete releases them by SQL with no body decoded. isize comes before
// body: SQLite reads a row's columns in order, so a column stored after the
// blob would walk the body's overflow chain in every statement that reads it.
const schemaV2 = `
ALTER TABLE articles ADD COLUMN isize INTEGER NOT NULL DEFAULT 0;
ALTER TABLE articles ADD COLUMN body BLOB NOT NULL DEFAULT x'';
CREATE TABLE article_assets(article_id INTEGER NOT NULL, key TEXT NOT NULL,
  PRIMARY KEY(article_id, key)) WITHOUT ROWID;
`

// schemaV3 is what version 3 adds (D76): two covering indexes, so a statement
// that needs only (feed_id, fetched_at) or (id, feed_id) never reads an
// articles row, whose body (D74) made every row-read cost a page or more
// until schema 4 moved it out (D77).
// articles_feed_fetched serves the expiry probe; articles_id_feed serves the
// statements that map article ids to feeds.
const schemaV3 = `
CREATE INDEX IF NOT EXISTS articles_feed_fetched ON articles(feed_id, fetched_at);
CREATE INDEX IF NOT EXISTS articles_id_feed ON articles(id, feed_id);
`

// migrateV3 is D76: the two indexes of schemaV3, built in one transaction (a
// scan of the table's rows, about a second at 110k articles). IF NOT EXISTS
// lets a half-done manual rollback (version set back to 2, an index kept)
// migrate forward; the version re-read in the transaction still gates the step.
func migrateV3(ctx context.Context, tx *sql.Tx, _ string) error {
	_, err := tx.ExecContext(ctx, schemaV3)
	return err
}

// Schema 5 (D92) adds seen.window: 1 marks a GUID hash of the feed's most
// recent non-empty response, the boundary snapshot feeds.bg held until it
// moves here. Eviction never touches a flagged row. The migration adds the
// column, upserts every feed's bg hashes as flagged rows (a new row at day 0,
// an existing row keeps its day and gains the bit) and drops feeds.bg.
// Not a rebuild: DROP COLUMN rewrites only the feeds rows. A bg that is no
// u32 array (its length not a multiple of 4) is warned about and skipped:
// its feed starts with no window, a one-time re-ingest of its current
// response at worst, where refusing the migration would leave the new binary
// unable to open the store at all.
const schemaV5 = "ALTER TABLE seen ADD COLUMN window INTEGER NOT NULL DEFAULT 0"

func migrateV5(ctx context.Context, tx *sql.Tx, _ string) error {
	if _, err := tx.ExecContext(ctx, schemaV5); err != nil {
		return err
	}
	type bgRow struct {
		feed int
		bg   []byte
	}
	rows, err := queryAll(ctx, tx, func(r *sql.Rows, b *bgRow) error { return r.Scan(&b.feed, &b.bg) },
		`SELECT id, bg FROM feeds WHERE bg IS NOT NULL ORDER BY id`)
	if err != nil {
		return err
	}
	up, err := tx.PrepareContext(ctx, `INSERT INTO seen(feed_id, hash, day, window) VALUES (?, ?, 0, 1)
ON CONFLICT(feed_id, hash) DO UPDATE SET window = 1`)
	if err != nil {
		return err
	}
	defer up.Close()
	var feeds, n int
	for _, r := range rows {
		hs, err := decodeBGV4(r.bg)
		if err != nil {
			slog.Warn("migrating seen: a malformed bg, its feed gets no window rows", "feed", r.feed, "bytes", len(r.bg))
			continue
		}
		for _, h := range hs {
			if _, err := up.ExecContext(ctx, r.feed, int64(h)); err != nil {
				return err
			}
			n++
		}
		if len(hs) > 0 {
			feeds++
		}
	}
	if feeds > 0 {
		slog.Info("migrating seen: the boundary snapshot becomes window rows", "feeds", feeds, "rows", n)
	}
	_, err = tx.ExecContext(ctx, `ALTER TABLE feeds DROP COLUMN bg`)
	return err
}

// decodeBGV4 reads schema 4's feeds.bg, a little-endian u32 array; it exists
// for migrateV5 only.
func decodeBGV4(b []byte) ([]uint32, error) {
	if len(b)%4 != 0 {
		return nil, fmt.Errorf("%d bytes is not a u32 array", len(b))
	}
	bg := make([]uint32, len(b)/4)
	for i := range bg {
		bg[i] = binary.LittleEndian.Uint32(b[4*i:])
	}
	return bg, nil
}

// Schema 4 (D77) moves each body out of its articles row into a 1:1 side
// table, so the rows every mark, count and scan reads are a few dozen bytes
// instead of a page or more each. bodies has no foreign key: the engine
// writes and deletes a body in the transaction that writes or deletes its
// article (InsertArticles, dropArticles), and store check audits the pairing
// both ways. isize stays on the article row (cb and the delete's RETURNING
// read it without the body). The articles table is rebuilt without body,
// column for column otherwise; articlesV4Indexes recreates its six indexes
// exactly as schemas 1 and 3 wrote them.
const (
	bodiesTable = `CREATE TABLE bodies(id INTEGER PRIMARY KEY, body BLOB NOT NULL)`
	articlesV4  = `CREATE TABLE articles_new(
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  feed_id INTEGER NOT NULL REFERENCES feeds(id),
  fetched_at INTEGER NOT NULL, published INTEGER, title TEXT, lang TEXT,
  read INTEGER NOT NULL DEFAULT 0,
  saved INTEGER,
  isize INTEGER NOT NULL DEFAULT 0)`
	// dropV3Indexes drops the old table's six indexes; IF EXISTS is
	// defensive: the indexes may already be gone.
	dropV3Indexes = `
DROP INDEX IF EXISTS articles_feed;
DROP INDEX IF EXISTS articles_unread;
DROP INDEX IF EXISTS articles_unread_id;
DROP INDEX IF EXISTS articles_saved;
DROP INDEX IF EXISTS articles_feed_fetched;
DROP INDEX IF EXISTS articles_id_feed;
`
	articlesV4Indexes = `
CREATE INDEX articles_feed      ON articles(feed_id, id);
CREATE INDEX articles_unread    ON articles(feed_id, id) WHERE read = 0;
CREATE INDEX articles_unread_id ON articles(id) WHERE read = 0;
CREATE INDEX articles_saved     ON articles(saved) WHERE saved IS NOT NULL;
CREATE INDEX articles_feed_fetched ON articles(feed_id, fetched_at);
CREATE INDEX articles_id_feed ON articles(id, feed_id);
`
	// migrateV4IDsSQL lists the old table's ids, ascending, from the covering
	// index migration 3 built (TestPlanMigrateV4 pins the four statements on
	// the old table).
	migrateV4IDsSQL = `SELECT id FROM articles INDEXED BY articles_id_feed ORDER BY id`
	// migrateV4RowsSQL is every row but its body, in one walk of the table;
	// migrateV4 inserts it into articles_new.
	migrateV4RowsSQL = `SELECT id, feed_id, fetched_at, published, title, lang, read, saved, isize FROM articles`
	// migrateV4BodiesSQL is one slice of bodies, a rowid range; moveBodies
	// inserts it into bodies, then deletes the slice with migrateV4FreeSQL.
	migrateV4BodiesSQL = `SELECT id, body FROM articles NOT INDEXED WHERE id BETWEEN ? AND ?`
	migrateV4FreeSQL   = `DELETE FROM articles NOT INDEXED WHERE id BETWEEN ? AND ?`
)

// migrateV4 is D77, a table rebuild in the migration's one transaction (spec
// §3.4: rebuild, so it runs under foreign_keys=OFF and applyMigration checks
// foreign_key_check before the COMMIT). It reads the articles sequence and
// the ids; drops the old table's indexes; copies every column but body into
// articles_new; moves the bodies into bodies (moveBodies); drops the old
// table, empty by then, with its sqlite_sequence row; renames articles_new;
// recreates the indexes; and puts the sequence back (restoreArticlesSequence).
// A failure anywhere rolls the whole migration back: the store stays at
// version 3, bodies in the rows.
//
// The order keeps the file near its old size, at no cost in WAL or time: the
// WAL holds every page the transaction writes, so its peak is the bodies'
// size whatever the order (measured at 110,530 articles: 392 MiB, the whole
// migration 2.4 s with the file in cache), but the pages each moved slice
// frees in the old table are reused by the next slice, and the dropped
// indexes' by the copy, so drr.db grew by 36 MiB (one slice's free pages)
// instead of the 382 MiB of copying every body before dropping the old table.
func migrateV4(ctx context.Context, tx *sql.Tx, _ string) error {
	var seq sql.NullInt64
	err := tx.QueryRowContext(ctx, `SELECT seq FROM sqlite_sequence WHERE name = 'articles'`).Scan(&seq)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	ids, err := queryAll(ctx, tx, func(r *sql.Rows, id *int64) error { return r.Scan(id) }, migrateV4IDsSQL)
	if err != nil {
		return err
	}
	for _, q := range []string{
		dropV3Indexes,
		articlesV4,
		`INSERT INTO articles_new(id, feed_id, fetched_at, published, title, lang, read, saved, isize) ` + migrateV4RowsSQL,
		bodiesTable,
	} {
		if _, err := tx.ExecContext(ctx, q); err != nil {
			return err
		}
	}
	if err := moveBodies(ctx, tx, ids); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DROP TABLE articles; ALTER TABLE articles_new RENAME TO articles;`+articlesV4Indexes); err != nil {
		return err
	}
	return restoreArticlesSequence(ctx, tx, seq)
}

// moveBodies is migrateV4's fill of bodies: the old rows' bodies, in id
// slices of migrateProgressEvery, each slice inserted into bodies by one
// INSERT … SELECT over its rowid range (no body passes through Go: SQLite
// copies each record itself), then deleted from the old table, whose freed
// pages the next slice reuses; one progress line per slice. Its statements
// are closed before migrateV4 drops the table they read.
func moveBodies(ctx context.Context, tx *sql.Tx, ids []int64) error {
	move, err := tx.PrepareContext(ctx, `INSERT INTO bodies(id, body) `+migrateV4BodiesSQL)
	if err != nil {
		return err
	}
	defer move.Close()
	free, err := tx.PrepareContext(ctx, migrateV4FreeSQL)
	if err != nil {
		return err
	}
	defer free.Close()
	for start := 0; start < len(ids); start += migrateProgressEvery {
		end := min(start+migrateProgressEvery, len(ids))
		lo, hi, want := ids[start], ids[end-1], int64(end-start)
		for _, st := range []*sql.Stmt{move, free} {
			res, err := st.ExecContext(ctx, lo, hi)
			if err != nil {
				return err
			}
			n, err := res.RowsAffected()
			if err != nil {
				return err
			}
			if n != want {
				return fmt.Errorf("moving the bodies of articles %d to %d: %d rows, want %d", lo, hi, n, want)
			}
		}
		slog.Info("migrating bodies", "done", end, "of", len(ids))
	}
	return nil
}

// restoreArticlesSequence leaves the rebuilt articles table exactly one
// sqlite_sequence row holding max(old, max(id)), or none when both are absent.
// The rename carried the copy's row, which is wrong both ways: max(id) is
// below the old value when the newest articles were deleted, and an id is
// never reused (D42); and SQLite writes an AUTOINCREMENT table's row at the
// end of every INSERT, so a copy of no row left seq 0 where a store that
// never had an article has none (its first article is id 0).
func restoreArticlesSequence(ctx context.Context, tx *sql.Tx, old sql.NullInt64) error {
	var top sql.NullInt64
	if err := tx.QueryRowContext(ctx, `SELECT max(id) FROM articles`).Scan(&top); err != nil {
		return err
	}
	if top.Valid && (!old.Valid || top.Int64 > old.Int64) {
		old = top
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM sqlite_sequence WHERE name = 'articles'`); err != nil {
		return err
	}
	if !old.Valid {
		return nil
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO sqlite_sequence(name, seq) VALUES ('articles', ?)`, old.Int64)
	return err
}

// migrateProgressEvery is how many articles migrateV2 fills, and migrateV4
// moves the bodies of, between two progress lines. A var so a test can watch
// the lines on a small store.
var migrateProgressEvery = 10_000

// migrateV2 is D74: schema 1 kept each article's member in packs/<pack>.gz at
// [off, off+len); version 2 keeps it in the row. In its one transaction it
// reads every row's (id, pack, off, len); drops pack, off and len while the
// rows are still small (dropV1Refs); adds isize, body and article_assets
// (schemaV2); then fills them in (pack, off) order — so the pack files are
// read front to back, one open at a time — reading each member, inflating it
// exactly once, storing it as body with its isize and inserting its asset
// keys, with an Info line every migrateProgressEvery articles and one at the
// end; and last deletes the pack and pack_size settings. Nothing holds more
// than one body: each is written before the next is read. A member that
// cannot be read, inflated or decoded fails the migration with the article's
// id, and the transaction rolls back with the store still at version 1, pack
// columns and all; so does a row whose range lies past its pack's end,
// refused before its length sizes a buffer. packs/ itself is left for the
// operator to remove once a backup exists (packsNotice, logged after the
// COMMIT).
func migrateV2(ctx context.Context, tx *sql.Tx, dir string) error {
	// The (id, pack, off, len) of every article, in (pack, off) order, are read
	// and the cursor closed before the first write: the columns are dropped
	// next, and the loop below writes on the same connection, where a cursor
	// open across those writes would lean on SQLite's sort having been
	// materialised. Four integers per row; no body is held until its turn.
	type ref struct{ id, pack, off, n int64 }
	var refs []ref
	rows, err := tx.QueryContext(ctx, `SELECT id, pack, off, len FROM articles ORDER BY pack, off`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var r ref
		if err := rows.Scan(&r.id, &r.pack, &r.off, &r.n); err != nil {
			_ = rows.Close()
			return err
		}
		refs = append(refs, r)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, dropV1Refs+schemaV2); err != nil {
		return err
	}
	setBody, err := tx.PrepareContext(ctx, `UPDATE articles SET body = ?, isize = ? WHERE id = ?`)
	if err != nil {
		return err
	}
	defer setBody.Close()
	addKey, err := tx.PrepareContext(ctx, `INSERT INTO article_assets(article_id, key) VALUES (?, ?)`)
	if err != nil {
		return err
	}
	defer addKey.Close()
	packs := filepath.Join(dir, "packs")
	var (
		f                *os.File
		curPack, curSize int64
	)
	defer func() {
		if f != nil {
			_ = f.Close()
		}
	}()
	for i, r := range refs {
		id, pack, off, n := r.id, r.pack, r.off, r.n
		if f == nil || pack != curPack {
			if f != nil {
				_ = f.Close()
				f = nil
			}
			// Every pack drr wrote is named by its number alone.
			if f, err = os.Open(filepath.Join(packs, fmt.Sprintf("%d.gz", pack))); err != nil {
				return fmt.Errorf("article %d: member at pack %d offset %d: %w", id, pack, off, err)
			}
			fi, err := f.Stat()
			if err != nil {
				return fmt.Errorf("article %d: member at pack %d offset %d: %w", id, pack, off, err)
			}
			curPack, curSize = pack, fi.Size()
		}
		m, ad, isize, err := readV1Member(f, curSize, off, n)
		if err != nil {
			return fmt.Errorf("article %d: member at pack %d offset %d: %w", id, pack, off, err)
		}
		if _, err := setBody.ExecContext(ctx, m, isize, id); err != nil {
			return err
		}
		for _, key := range AssetKeys(ad.Content) {
			if _, err := addKey.ExecContext(ctx, id, key); err != nil {
				return err
			}
		}
		if done := i + 1; done%migrateProgressEvery == 0 || done == len(refs) {
			slog.Info("migrating articles", "done", done, "of", len(refs))
		}
	}
	_, err = tx.ExecContext(ctx, `DELETE FROM settings WHERE key IN ('pack', 'pack_size')`)
	return err
}

// packsNotice is D74, the storage-collapse spec §2.3 step 4: once migration 2
// has committed, it logs at Info that <dir>/packs is no longer used, when it
// exists (a fresh store has none). migrate calls it after the COMMIT, never
// from inside the transaction, which could still roll back.
func packsNotice(dir string) {
	packs := filepath.Join(dir, "packs")
	if _, err := os.Stat(packs); err == nil {
		slog.Info("packs/ is no longer used by drr; remove " + packs + " once a backup exists")
	}
}

// readV1Member reads the member at [off, off+n) of an open schema-1 pack of
// size bytes and returns its bytes, its record and its ISIZE. A range past
// the file's end is an error, refused before n sizes the buffer: a committed
// row always lay inside its pack, so its len is damage.
func readV1Member(f *os.File, size, off, n int64) ([]byte, ArticleData, int64, error) {
	if off < 0 || n <= 0 {
		return nil, ArticleData{}, 0, fmt.Errorf("invalid member range [%d, +%d)", off, n)
	}
	if n > size-off {
		return nil, ArticleData{}, 0, fmt.Errorf("length %d ends past the file's end (%d bytes)", n, size)
	}
	m := make([]byte, n)
	if _, err := f.ReadAt(m, off); err != nil {
		if errors.Is(err, io.EOF) {
			err = io.ErrUnexpectedEOF
		}
		return nil, ArticleData{}, 0, err
	}
	ad, isize, err := decodeMember(m) // inflates exactly one member
	if err != nil {
		return nil, ArticleData{}, 0, err
	}
	return m, ad, isize, nil
}

// migrate applies every pending migration, each in its own BEGIN IMMEDIATE
// (spec §3.4). A concurrent migrator is harmless: each step re-reads
// user_version inside its transaction and skips work already done. The
// user_version it reads once, before the first step, decides whether the
// steps log their start: a file at version 0 is a fresh one whose migrations
// run on empty tables, and the "migrating drr.db" line is for existing data
// (D74).
func (d *sqlDB) migrate(ctx context.Context) error {
	conn, err := d.writeConn(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	var from int
	if err := conn.QueryRowContext(ctx, "PRAGMA user_version").Scan(&from); err != nil {
		return err
	}
	dir := filepath.Dir(d.path)
	for _, m := range migrations {
		applied, err := applyMigration(ctx, conn, m, dir, from > 0)
		if err != nil {
			return fmt.Errorf("migration %d: %w", m.version, err)
		}
		if applied && m.version == 2 {
			packsNotice(dir)
		}
	}
	return nil
}

// applyMigration runs m in one BEGIN IMMEDIATE and reports whether this call
// applied it: false, with no error, when the database is already at m's
// version (possibly by another process). With logStart it logs the step at
// Info before running it.
func applyMigration(ctx context.Context, conn *sql.Conn, m migration, dir string, logStart bool) (applied bool, err error) {
	if m.rebuild {
		if _, err := conn.ExecContext(ctx, "PRAGMA foreign_keys=OFF"); err != nil {
			return false, err
		}
		defer func() {
			_, e := conn.ExecContext(context.WithoutCancel(ctx), "PRAGMA foreign_keys=ON")
			if err == nil {
				err = e
			}
		}()
	}
	tx, err := conn.BeginTx(ctx, nil) // BEGIN IMMEDIATE
	if err != nil {
		return false, mapBusy(err)
	}
	defer func() { _ = tx.Rollback() }()
	var v int
	if err := tx.QueryRowContext(ctx, "PRAGMA user_version").Scan(&v); err != nil {
		return false, err
	}
	if v >= m.version {
		return false, nil // already applied, possibly by another process
	}
	if v != m.version-1 {
		return false, fmt.Errorf("database is at version %d", v)
	}
	if logStart {
		slog.Info("migrating drr.db", "from", v, "to", m.version)
	}
	if err := m.up(ctx, tx, dir); err != nil {
		return false, err
	}
	if m.rebuild {
		if err := foreignKeyCheck(ctx, tx); err != nil {
			return false, err
		}
	}
	if _, err := tx.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d", m.version)); err != nil { //nolint:gosec // an int from this file
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, mapBusy(err)
	}
	return true, nil
}

func foreignKeyCheck(ctx context.Context, tx *sql.Tx) error {
	rows, err := tx.QueryContext(ctx, "PRAGMA foreign_key_check")
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	if rows.Next() {
		var table, parent string
		var rowid sql.NullInt64
		var fkid int
		if err := rows.Scan(&table, &rowid, &parent, &fkid); err != nil {
			return err
		}
		return fmt.Errorf("foreign key violation after migration: %s row %d references a missing %s", table, rowid.Int64, parent)
	}
	return rows.Err()
}
