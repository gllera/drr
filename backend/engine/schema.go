package engine

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"fmt"
	"log/slog"
)

type migration struct {
	// version is the user_version the migration leaves; from is the one it
	// applies to (the baseline's is 0, a fresh file).
	version, from int
	// rebuild marks a migration that rebuilds a table: it runs with
	// foreign_keys=OFF on the write connection (set before BEGIN — the pragma
	// is a no-op inside a transaction) and checks PRAGMA foreign_key_check
	// before COMMIT (spec §3.4).
	rebuild bool
	// up runs inside the migration's BEGIN IMMEDIATE.
	up func(ctx context.Context, tx *sql.Tx) error
}

// migrations is the ordered schema history: the baseline, which creates
// schema baselineVersion on a fresh file (D100), then each later version
// from the one before it. A var so tests can append a version.
var migrations = []migration{
	{version: baselineVersion, from: 0, up: createSchema},
	{version: 6, from: 5, up: addCheckMinutes},
	{version: 7, from: 6, up: addCategories},
	{version: 8, from: 7, up: addCategorySources},
	{version: 9, from: 8, up: addAITransforms},
	{version: 10, from: 9, up: addClosedBranches},
	{version: 11, from: 10, up: addSummarize},
	{version: 12, from: 11, up: addSummaryQueue},
	{version: 13, from: 12, up: addDedupKeys},
	{version: 14, from: 13, up: addRelevance},
	{version: 15, from: 14, up: addTierIndexes},
}

// baselineVersion is the schema the baseline creates, and the oldest one
// this drr opens (D100): versions 1 to 4, and migrations 2 to 5 between
// them (D74, D76, D77, D92), were retired once no store in service was below
// 5, and chainTag's binary still migrates such a store.
const baselineVersion = 5

// chainTag is the git tag whose drr migrates a store from version 1 to
// baselineVersion; admit names it when it refuses a store below the baseline.
const chainTag = "drr-schema-chain-final"

func latestVersion() int { return migrations[len(migrations)-1].version }

// schemaDDL is spec §3.4's schema at version 5, each statement verbatim the
// text sqlite_schema held for it in a store the migration chain built
// (D100): the quoted "articles" is migration 4's rename, and the feeds
// and seen columns read as migration 5's DROP and ADD COLUMN left them.
// A fresh store then runs migrations 6 (feeds.cm), 7 (the category
// tables), 8 (category_sources), 9 (ai_transforms), 10 (categories.closed),
// 11 (feeds.sm), 12 (summary_queue, ai_batches), 13 (dedup_keys),
// 14 (the relevance tiers) and 15 (the tiered twins), so the golden is
// schema 15.
// TestSchemaGolden pins every object against engine/testdata/schema.sql, in
// whose order (by table, each table before its indexes) they are written
// here, and perfdb's cache key hashes the same text: an edit here is a
// schema change. Columns the spec types as JSON are TEXT holding JSON (a
// declared type of "JSON" would get NUMERIC affinity). bodies has no foreign
// key: the engine writes and deletes a body with its article, and store
// check audits the pairing (D77).
const schemaDDL = `
CREATE TABLE article_assets(article_id INTEGER NOT NULL, key TEXT NOT NULL,
  PRIMARY KEY(article_id, key)) WITHOUT ROWID;
CREATE TABLE "articles"(
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  feed_id INTEGER NOT NULL REFERENCES feeds(id),
  fetched_at INTEGER NOT NULL, published INTEGER, title TEXT, lang TEXT,
  read INTEGER NOT NULL DEFAULT 0,
  saved INTEGER,
  isize INTEGER NOT NULL DEFAULT 0);
CREATE INDEX articles_feed      ON articles(feed_id, id);
CREATE INDEX articles_feed_fetched ON articles(feed_id, fetched_at);
CREATE INDEX articles_id_feed ON articles(id, feed_id);
CREATE INDEX articles_saved     ON articles(saved) WHERE saved IS NOT NULL;
CREATE INDEX articles_unread    ON articles(feed_id, id) WHERE read = 0;
CREATE INDEX articles_unread_id ON articles(id) WHERE read = 0;
CREATE VIRTUAL TABLE articles_fts USING ` + ftsArgs + `;
CREATE TABLE asset_refs(key TEXT PRIMARY KEY, n INTEGER NOT NULL, owner_feed INTEGER,
  size INTEGER NOT NULL) WITHOUT ROWID;
CREATE TABLE bodies(id INTEGER PRIMARY KEY, body BLOB NOT NULL);
CREATE TABLE feeds(
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  url TEXT NOT NULL UNIQUE,
  title TEXT, tag TEXT, nt INTEGER, exp INTEGER,
  recipe TEXT, ingest TEXT, pipe TEXT, secrets TEXT, dd INTEGER, dt INTEGER,
  etag TEXT, last_modified TEXT, wm INTEGER, ferr TEXT, last_ok INTEGER, fail_streak INTEGER, last_new INTEGER,
  cb INTEGER NOT NULL DEFAULT 0,
  ab INTEGER NOT NULL DEFAULT 0,
  total INTEGER NOT NULL DEFAULT 0,
  unread INTEGER NOT NULL DEFAULT 0,
  created_at INTEGER);
CREATE TABLE recipes(name TEXT PRIMARY KEY, ingest TEXT, pipe TEXT, secrets TEXT);
CREATE TABLE seen(feed_id INTEGER, hash INTEGER, day INTEGER, window INTEGER NOT NULL DEFAULT 0, PRIMARY KEY(feed_id, hash)) WITHOUT ROWID;
CREATE TABLE settings(key TEXT PRIMARY KEY, value);
CREATE TABLE watch_hits(article_id INTEGER, rule TEXT, read INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY(article_id, rule)) WITHOUT ROWID;
CREATE INDEX watch_rule   ON watch_hits(rule, article_id);
CREATE INDEX watch_unread ON watch_hits(rule, article_id) WHERE read = 0;
CREATE TABLE watch_rules(name TEXT PRIMARY KEY, spec TEXT NOT NULL, since INTEGER NOT NULL,
  total INTEGER NOT NULL DEFAULT 0, unread INTEGER NOT NULL DEFAULT 0);
`

// addCheckMinutes is migration 6 (D135): feeds.cm, a feed's least gap in
// minutes between the fetch loop's checks, 0 = drr decides. An ALTER TABLE
// ADD COLUMN, not a rebuild: every existing feed reads 0.
func addCheckMinutes(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, "ALTER TABLE feeds ADD COLUMN cm INTEGER NOT NULL DEFAULT 0")
	return err
}

// addSummarize is migration 11 (D156): feeds.sm, whether the feed's
// new articles are summarized, 0 = no. An ALTER TABLE ADD COLUMN, not a
// rebuild: every existing feed reads 0, and articles gain no column.
func addSummarize(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, "ALTER TABLE feeds ADD COLUMN sm INTEGER NOT NULL DEFAULT 0")
	return err
}

// addSummaryQueue is migration 12 (D158): the queue of articles
// awaiting a summary (batch NULL = unsent, else the ai_batches row carrying
// it; sends counts the sends) and the ledger of batches sent and not yet
// received. Schema 11's articles get no rows. The settings rows summary_day
// and summary_tokens are lazy.
func addSummaryQueue(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, `
CREATE TABLE summary_queue(article_id INTEGER PRIMARY KEY, feed_id INTEGER NOT NULL,
  queued_at INTEGER NOT NULL, batch TEXT, sends INTEGER NOT NULL DEFAULT 0);
CREATE INDEX summary_queue_batch ON summary_queue(batch) WHERE batch IS NOT NULL;
CREATE TABLE ai_batches(id TEXT PRIMARY KEY, kind TEXT NOT NULL, sent_at INTEGER NOT NULL,
  spec TEXT NOT NULL, reserved INTEGER NOT NULL) WITHOUT ROWID;`)
	return err
}

// addDedupKeys is migration 13 (D184): the cross-feed dedup
// keys, one row per article whose #ai card had one, indexed by hash and
// fetched_at for "the same hash, recently". Schema 12's articles get no
// rows: a deal stored before the migration marks no later copy read.
func addDedupKeys(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, `
CREATE TABLE dedup_keys(article_id INTEGER PRIMARY KEY, hash INTEGER NOT NULL, feed_id INTEGER NOT NULL,
  fetched_at INTEGER NOT NULL);
CREATE INDEX dedup_keys_hash ON dedup_keys(hash, fetched_at);`)
	return err
}

// addRelevance is migration 14 (D189): articles.tier and
// categories.tier (NULL = unscored, 0 = skip is a value) and the unread
// counters by tier, ut0 (unscored) to ut4 (must), on the three counted tables.
// Every existing article is unscored, so ut0 starts as unread.
func addRelevance(ctx context.Context, tx *sql.Tx) error {
	stmts := []string{
		"ALTER TABLE articles ADD COLUMN tier INTEGER",
		"ALTER TABLE categories ADD COLUMN tier INTEGER",
	}
	for _, table := range []string{"feeds", "categories", "watch_rules"} {
		for i := range TierBuckets {
			stmts = append(stmts, fmt.Sprintf("ALTER TABLE %s ADD COLUMN ut%d INTEGER NOT NULL DEFAULT 0", table, i))
		}
		stmts = append(stmts, fmt.Sprintf("UPDATE %s SET ut0 = unread", table))
	}
	for _, q := range stmts {
		if _, err := tx.ExecContext(ctx, q); err != nil {
			return err
		}
	}
	return nil
}

// tierTwinsDDL is every lane index's tiered twin (D203): the
// lane index's keys then tier, partial on tier IS NOT NULL beside the lane
// index's own read = 0, so a lane under a threshold walks the scored
// members alone and tests the tier in the index; the all lane's walks the
// rowid, so its twins lead with id. The hits' twins read the hit's tier,
// which mirrors its article's as read does. The bound: a thresholded page
// still walks every scored member below the threshold between its cursor and
// the LIMIT-th member at or above it (for a tag lane, in each feed of the
// tag), and the first_unread probe and the newer_unread count walk the same
// way, so a large lane scored almost entirely below the threshold costs one
// index entry per member (measured ~35–40 ns per entry on the gate box).
const tierTwinsDDL = `
CREATE INDEX articles_tier           ON articles(id, tier) WHERE tier IS NOT NULL;
CREATE INDEX articles_unread_id_tier ON articles(id, tier) WHERE read = 0 AND tier IS NOT NULL;
CREATE INDEX articles_feed_tier      ON articles(feed_id, id, tier) WHERE tier IS NOT NULL;
CREATE INDEX articles_unread_tier    ON articles(feed_id, id, tier) WHERE read = 0 AND tier IS NOT NULL;
CREATE INDEX watch_rule_tier         ON watch_hits(rule, article_id, tier) WHERE tier IS NOT NULL;
CREATE INDEX watch_unread_tier       ON watch_hits(rule, article_id, tier) WHERE read = 0 AND tier IS NOT NULL;
CREATE INDEX category_lane_tier      ON category_hits(category, article_id, tier) WHERE tier IS NOT NULL;
CREATE INDEX category_unread_tier    ON category_hits(category, article_id, tier) WHERE read = 0 AND tier IS NOT NULL;`

// addTierIndexes is migration 15 (D203): watch_hits.tier and
// category_hits.tier, each hit's mirror of its article's tier (NULL
// unscored), copied from the articles, then the tiered twins
// (tierTwinsDDL), which hold the scored rows alone: a store with no
// profile and no fixed tier builds them empty. ALTER TABLE ADD COLUMN, not
// a rebuild.
func addTierIndexes(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, `
ALTER TABLE watch_hits ADD COLUMN tier INTEGER;
ALTER TABLE category_hits ADD COLUMN tier INTEGER;
UPDATE watch_hits SET tier = a.tier FROM articles a WHERE a.id = watch_hits.article_id AND a.tier IS NOT NULL;
UPDATE category_hits SET tier = a.tier FROM articles a WHERE a.id = category_hits.article_id AND a.tier IS NOT NULL;`+
		tierTwinsDDL)
	return err
}

// addCategories is migration 7 (D136): the category tree
// (categories, its sentinel root id -1 so a child's parent is never NULL),
// the article-to-category hits with their own read flag, and the sort
// ledger (category_sorts.state: 0 pending, 1 sorted, 2 unsortable). ctv is
// the tree's version, cgen the category-membership generation.
// Inserting id -1 makes SQLite record seq 0, so the sequence is reset to -1:
// nextID then reads -1 + 1 and the first real category is id 0.
func addCategories(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, `
CREATE TABLE categories(id INTEGER PRIMARY KEY AUTOINCREMENT, parent INTEGER NOT NULL DEFAULT -1,
  name TEXT NOT NULL, description TEXT NOT NULL DEFAULT '', pos INTEGER NOT NULL DEFAULT 0,
  gone INTEGER NOT NULL DEFAULT 0,
  total INTEGER NOT NULL DEFAULT 0, unread INTEGER NOT NULL DEFAULT 0);
CREATE UNIQUE INDEX categories_sibling ON categories(parent, name COLLATE NOCASE) WHERE gone = 0;
CREATE TABLE category_hits(article_id INTEGER, category INTEGER, read INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY(article_id, category)) WITHOUT ROWID;
CREATE INDEX category_lane   ON category_hits(category, article_id);
CREATE INDEX category_unread ON category_hits(category, article_id) WHERE read = 0;
CREATE TABLE category_sorts(article_id INTEGER PRIMARY KEY, tv INTEGER NOT NULL, state INTEGER NOT NULL,
  misses INTEGER NOT NULL DEFAULT 0);
CREATE INDEX category_sorts_unsortable ON category_sorts(article_id) WHERE state = 2;
INSERT INTO categories(id, parent, name) VALUES (-1, -1, '');
INSERT INTO settings(key, value) VALUES ('ctv', 0), ('cgen', 0);
UPDATE sqlite_sequence SET seq = -1 WHERE name = 'categories';`)
	return err
}

// addCategorySources is migration 8 (D137): the tags and feeds a
// branch claims. src is "t:" + tag or "f:" + feed id, and being the primary
// key it lets one branch hold a source at most.
func addCategorySources(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, `CREATE TABLE category_sources(src TEXT PRIMARY KEY, category INTEGER NOT NULL) WITHOUT ROWID`)
	return err
}

// addAITransforms is migration 9 (D140): the AI transforms, one row per
// name holding its YAML spec text.
func addAITransforms(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, `CREATE TABLE ai_transforms(name TEXT PRIMARY KEY, spec TEXT NOT NULL) WITHOUT ROWID`)
	return err
}

// addClosedBranches is migration 10 (D141): categories.closed, a
// branch whose subtree is offered only to calls of its own sources. An ALTER
// TABLE ADD COLUMN, not a rebuild: every existing branch, and the sentinel
// row, which is never closed, reads 0 (open).
func addClosedBranches(ctx context.Context, tx *sql.Tx) error {
	_, err := tx.ExecContext(ctx, "ALTER TABLE categories ADD COLUMN closed INTEGER NOT NULL DEFAULT 0")
	return err
}

// createSchema is the baseline (D100): schemaDDL, application_id, the
// settings rows a fresh store starts with (a new instance, gen, rgen and
// fetched_at at 0) and articles_fts's merge config (D78), all in the one
// transaction that sets user_version.
func createSchema(ctx context.Context, tx *sql.Tx) error {
	if _, err := tx.ExecContext(ctx, schemaDDL); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, fmt.Sprintf("PRAGMA application_id = %d", ApplicationID)); err != nil {
		return err
	}
	instance, err := newInstance()
	if err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO settings(key, value) VALUES
		('instance', ?), ('gen', 0), ('rgen', 0), ('fetched_at', 0)`, instance); err != nil {
		return err
	}
	return ensureFTSConfig(ctx, tx)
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

// migrate applies every pending migration, each in its own BEGIN IMMEDIATE
// (spec §3.4). A concurrent migrator is harmless: each step re-reads
// user_version inside its transaction and skips work already done. The
// user_version it reads once, before the first step, decides whether the
// steps log their start: a file at version 0 is a fresh one, and the
// "migrating drr.db" line is for existing data (D74).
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
	for _, m := range migrations {
		if err := applyMigration(ctx, conn, m, from > 0); err != nil {
			return fmt.Errorf("migration %d: %w", m.version, err)
		}
	}
	return nil
}

// applyMigration runs m in one BEGIN IMMEDIATE; it does nothing when the
// database is already at m's version (possibly by another process). With
// logStart it logs the step at Info before running it.
func applyMigration(ctx context.Context, conn *sql.Conn, m migration, logStart bool) (err error) {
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
	if v != m.from {
		return fmt.Errorf("database is at version %d", v)
	}
	if logStart {
		slog.Info("migrating drr.db", "from", v, "to", m.version)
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
