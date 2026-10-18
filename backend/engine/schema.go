package engine

import (
	"context"
	"crypto/rand"
	"database/sql"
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

// migrations is the ordered schema history: migrations[k-1].version == k. A
// var so tests can append a version.
var migrations = []migration{{1, false, migrateV1}, {2, false, migrateV2}, {3, false, migrateV3}}

func latestVersion() int { return migrations[len(migrations)-1].version }

// schemaV1 is spec §3.4's schema, as version 1 created it; migrateV2 turns
// it into version 2. Columns the spec types as JSON are TEXT
// holding JSON (a declared type of "JSON" would get NUMERIC affinity).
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
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO settings(key, value) VALUES
		('instance', ?), ('gen', 0), ('rgen', 0), ('fetched_at', 0), ('pack', 0), ('pack_size', 0)`,
		hex.EncodeToString(b[:]))
	return err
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
// articles row, whose body (D74) makes every row-read cost a page or more.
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

// migrateProgressEvery is how many articles migrateV2 fills between two
// progress lines. A var so a test can watch the lines on a small store.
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
