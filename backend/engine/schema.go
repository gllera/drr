package engine

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"fmt"
)

type migration struct {
	version int
	// rebuild marks a migration that rebuilds a table: it runs with
	// foreign_keys=OFF on the write connection (set before BEGIN — the pragma
	// is a no-op inside a transaction) and checks PRAGMA foreign_key_check
	// before COMMIT (spec §3.4).
	rebuild bool
	up      func(ctx context.Context, tx *sql.Tx) error
}

// migrations is the ordered schema history: migrations[k-1].version == k. A
// var so tests can append a version.
var migrations = []migration{{version: 1, up: migrateV1}}

func latestVersion() int { return migrations[len(migrations)-1].version }

// schemaV1 is spec §3.4's schema. Columns the spec types as JSON are TEXT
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

func migrateV1(ctx context.Context, tx *sql.Tx) error {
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

// migrate applies every pending migration, each in its own BEGIN IMMEDIATE
// (spec §3.4). A concurrent migrator is harmless: each step re-reads
// user_version inside its transaction and skips work already done.
func (d *sqlDB) migrate(ctx context.Context) error {
	conn, err := d.writeConn(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close() }()
	for _, m := range migrations {
		if err := applyMigration(ctx, conn, m); err != nil {
			return fmt.Errorf("migration %d: %w", m.version, err)
		}
	}
	return nil
}

func applyMigration(ctx context.Context, conn *sql.Conn, m migration) (err error) {
	if m.rebuild {
		if _, err := conn.ExecContext(ctx, "PRAGMA foreign_keys=OFF"); err != nil {
			return err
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
		return mapBusy(err)
	}
	defer func() { _ = tx.Rollback() }()
	var v int
	if err := tx.QueryRowContext(ctx, "PRAGMA user_version").Scan(&v); err != nil {
		return err
	}
	if v >= m.version {
		return nil // already applied, possibly by another process
	}
	if v != m.version-1 {
		return fmt.Errorf("database is at version %d", v)
	}
	if err := m.up(ctx, tx); err != nil {
		return err
	}
	if m.rebuild {
		if err := foreignKeyCheck(ctx, tx); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, fmt.Sprintf("PRAGMA user_version = %d", m.version)); err != nil { //nolint:gosec // an int from this file
		return err
	}
	return mapBusy(tx.Commit())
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
