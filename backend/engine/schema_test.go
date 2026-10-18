package engine

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"regexp"
	"sort"
	"strings"
	"testing"
)

func TestSchemaVersionIsLatestMigration(t *testing.T) {
	if got := latestVersion(); got != SchemaVersion {
		t.Fatalf("latest migration = %d, SchemaVersion = %d", got, SchemaVersion)
	}
}

// Spec §3.4 and D74, the storage-collapse spec §2.3: a fresh database runs
// migrations 1 to 3 and is schema version 3, with exactly these objects.
func TestFreshDatabaseIsSchemaV3(t *testing.T) {
	d := openDBT(t, t.TempDir(), Existing)
	ctx := context.Background()
	var names []string
	var uv int
	err := d.Read(ctx, func(tx *sql.Tx) error {
		if err := tx.QueryRowContext(ctx, "PRAGMA user_version").Scan(&uv); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx,
			`SELECT type || ' ' || name FROM sqlite_schema
			 WHERE name NOT LIKE 'sqlite_%' AND name NOT LIKE 'articles_fts_%' ORDER BY 1`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var s string
			if err := rows.Scan(&s); err != nil {
				return err
			}
			names = append(names, s)
		}
		return rows.Err()
	})
	if err != nil {
		t.Fatal(err)
	}
	if uv != 3 {
		t.Errorf("user_version = %d, want 3", uv)
	}
	want := []string{
		"index articles_feed", "index articles_feed_fetched", "index articles_id_feed", "index articles_saved", "index articles_unread", "index articles_unread_id",
		"index watch_rule", "index watch_unread",
		"table article_assets", "table articles", "table articles_fts", "table asset_refs", "table feeds", "table recipes",
		"table seen", "table settings", "table watch_hits", "table watch_rules",
	}
	sort.Strings(names)
	if strings.Join(names, ",") != strings.Join(want, ",") {
		t.Errorf("schema objects:\n got %v\nwant %v", names, want)
	}
}

// D76: migration 3 adds the two covering indexes to a schema-2 store, which
// Existing mode refuses and Migrate mode brings to version 3.
func TestMigrateV3AddsTheIndexes(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	openDBT(t, dir, Existing).Close()
	raw, err := sql.Open("sqlite", "file:"+dir+"/"+FileName)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{`DROP INDEX articles_feed_fetched`, `DROP INDEX articles_id_feed`, `PRAGMA user_version = 2`} {
		if _, err := raw.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	_ = raw.Close()
	if _, err := openDB(ctx, dir, Existing); !errors.Is(err, ErrSchemaVersion) {
		t.Fatalf("Open(Existing) on schema 2 = %v, want ErrSchemaVersion", err)
	}
	d := openDBT(t, dir, Migrate)
	var uv, n int
	if err := d.Read(ctx, func(tx *sql.Tx) error {
		if err := tx.QueryRowContext(ctx, "PRAGMA user_version").Scan(&uv); err != nil {
			return err
		}
		return tx.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_schema WHERE type = 'index'
			AND (name, tbl_name, sql) IN (
			 ('articles_feed_fetched', 'articles', 'CREATE INDEX articles_feed_fetched ON articles(feed_id, fetched_at)'),
			 ('articles_id_feed', 'articles', 'CREATE INDEX articles_id_feed ON articles(id, feed_id)'))`).Scan(&n)
	}); err != nil {
		t.Fatal(err)
	}
	if uv != 3 || n != 2 {
		t.Errorf("after Migrate: user_version %d, %d of the 2 indexes; want 3 and 2", uv, n)
	}
}

// A half-done manual rollback leaves one index behind with user_version 2; the
// migration must still reach 3 with both.
func TestMigrateV3ToleratesAnExistingIndex(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	openDBT(t, dir, Existing).Close()
	raw, err := sql.Open("sqlite", "file:"+dir+"/"+FileName)
	if err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{`DROP INDEX articles_feed_fetched`, `PRAGMA user_version = 2`} {
		if _, err := raw.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	_ = raw.Close()
	d := openDBT(t, dir, Migrate)
	var uv, n int
	if err := d.Read(ctx, func(tx *sql.Tx) error {
		if err := tx.QueryRowContext(ctx, "PRAGMA user_version").Scan(&uv); err != nil {
			return err
		}
		return tx.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_schema WHERE type = 'index'
			AND name IN ('articles_feed_fetched', 'articles_id_feed')`).Scan(&n)
	}); err != nil {
		t.Fatal(err)
	}
	if uv != 3 || n != 2 {
		t.Errorf("after Migrate: user_version %d, %d of the 2 indexes; want 3 and 2", uv, n)
	}
}

func TestFreshDatabaseSettings(t *testing.T) {
	d := openDBT(t, t.TempDir(), Existing)
	ctx := context.Background()
	inst, err := d.Instance(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`^[0-9a-f]{32}$`).MatchString(inst) {
		t.Errorf("instance = %q, want 32 lowercase hex chars", inst)
	}
	err = d.Read(ctx, func(tx *sql.Tx) error {
		for _, k := range []string{"gen", "rgen", "fetched_at"} {
			var v int64
			if err := tx.QueryRowContext(ctx, "SELECT value FROM settings WHERE key = ?", k).Scan(&v); err != nil {
				t.Errorf("settings %s: %v", k, err)
			} else if v != 0 {
				t.Errorf("settings %s = %d, want 0", k, v)
			}
		}
		var n int
		if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM settings WHERE key = 'dd'").Scan(&n); err != nil {
			return err
		}
		if n != 0 {
			t.Error("a fresh database has a dd row; absent means the 30-day default")
		}
		if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM settings WHERE key IN ('pack', 'pack_size')").Scan(&n); err != nil {
			return err
		}
		if n != 0 {
			t.Error("a fresh database has schema 1's pack rows; migration 2 deletes them")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestInstanceIsPerDatabaseAndStable(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	instance := func(d *sqlDB) string {
		t.Helper()
		s, err := d.Instance(ctx)
		if err != nil {
			t.Fatalf("Instance: %v", err)
		}
		return s
	}
	a := openDBT(t, dir, Existing)
	ia := instance(a)
	_ = a.Close()
	ia2 := instance(openDBT(t, dir, Existing))
	ib := instance(openDBT(t, t.TempDir(), Existing))
	if ia != ia2 {
		t.Errorf("reopen changed the instance: %s → %s", ia, ia2)
	}
	if ia == ib {
		t.Error("two databases share an instance")
	}
}

// withMigration appends a test migration (version SchemaVersion+1) for one
// test.
func withMigration(t *testing.T, m migration) {
	t.Helper()
	old := migrations
	migrations = append(append([]migration(nil), old...), m)
	t.Cleanup(func() { migrations = old })
}

// Spec §3.4: a process that may not migrate refuses a lower version; migrate
// mode applies it.
func TestExistingModeRefusesLowerVersionMigrateApplies(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	openDBT(t, dir, Existing).Close() // at SchemaVersion
	withMigration(t, migration{version: SchemaVersion + 1, up: func(ctx context.Context, tx *sql.Tx, _ string) error {
		_, err := tx.ExecContext(ctx, "INSERT INTO settings(key, value) VALUES ('next', 1)")
		return err
	}})
	_, err := openDB(ctx, dir, Existing)
	if !errors.Is(err, ErrSchemaVersion) || !strings.Contains(err.Error(), "drr store migrate") {
		t.Fatalf("Open(Existing) with a newer version compiled in = %v, want ErrSchemaVersion naming `drr store migrate`", err)
	}
	// The refusal migrated nothing: still SchemaVersion, no 'next' row (read
	// raw — Open(Existing) refuses it while a newer version is compiled in).
	raw, err := sql.Open("sqlite", "file:"+dir+"/"+FileName)
	if err != nil {
		t.Fatal(err)
	}
	var uv, next int
	if err := raw.QueryRowContext(ctx, "PRAGMA user_version").Scan(&uv); err != nil {
		t.Fatal(err)
	}
	if err := raw.QueryRowContext(ctx, "SELECT count(*) FROM settings WHERE key='next'").Scan(&next); err != nil {
		t.Fatal(err)
	}
	_ = raw.Close()
	if uv != SchemaVersion || next != 0 {
		t.Fatalf("after the refused Open: user_version %d, %d 'next' rows; want %d and 0", uv, next, SchemaVersion)
	}
	d := openDBT(t, dir, Migrate)
	var n int
	_ = d.Read(ctx, func(tx *sql.Tx) error {
		return tx.QueryRowContext(ctx, "SELECT count(*) FROM settings WHERE key='next'").Scan(&n)
	})
	if n != 1 {
		t.Errorf("migration %d did not run", SchemaVersion+1)
	}
}

func TestRefusesNewerVersion(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	d := openDBT(t, dir, Existing)
	if _, err := d.write.ExecContext(ctx, "PRAGMA user_version = 99"); err != nil {
		t.Fatal(err)
	}
	_ = d.Close()
	for _, mode := range []Mode{Existing, Migrate} {
		if _, err := openDB(ctx, dir, mode); !errors.Is(err, ErrSchemaVersion) {
			t.Errorf("Open(mode %d) on v99 = %v, want ErrSchemaVersion", mode, err)
		}
	}
}

func TestRefusesForeignSQLiteFile(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	db, err := sql.Open("sqlite", "file:"+dir+"/"+FileName)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, "CREATE TABLE other(x)"); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	if _, err := openDB(ctx, dir, Migrate); !errors.Is(err, ErrNotDrr) {
		t.Fatalf("Open on a foreign database = %v, want ErrNotDrr", err)
	}
}

// Spec §3.4: a table-rebuild migration runs with foreign_keys OFF on the
// write connection and checks foreign_key_check before COMMIT.
func TestRebuildMigrationRunsWithForeignKeysOff(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	openDBT(t, dir, Existing).Close()
	var fkDuring string
	withMigration(t, migration{version: SchemaVersion + 1, rebuild: true, up: func(ctx context.Context, tx *sql.Tx, _ string) error {
		if err := tx.QueryRowContext(ctx, "PRAGMA foreign_keys").Scan(&fkDuring); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `
			CREATE TABLE recipes_new(name TEXT PRIMARY KEY, ingest TEXT, pipe TEXT, secrets TEXT);
			INSERT INTO recipes_new SELECT * FROM recipes;
			DROP TABLE recipes;
			ALTER TABLE recipes_new RENAME TO recipes;`)
		return err
	}})
	d := openDBT(t, dir, Migrate)
	if fkDuring != "0" {
		t.Errorf("foreign_keys during a rebuild migration = %s, want 0", fkDuring)
	}
	if err := d.Write(ctx, func(tx *sql.Tx) error {
		if got := pragma(t, tx, "foreign_keys"); got != "1" {
			t.Errorf("foreign_keys after the migration = %s, want 1", got)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestRebuildMigrationAbortsOnForeignKeyViolation(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	openDBT(t, dir, Existing).Close()
	withMigration(t, migration{version: SchemaVersion + 1, rebuild: true, up: func(ctx context.Context, tx *sql.Tx, _ string) error {
		_, err := tx.ExecContext(ctx, "INSERT INTO articles(feed_id, fetched_at) VALUES (12345, 1)")
		return err
	}})
	if _, err := openDB(ctx, dir, Migrate); err == nil || !strings.Contains(err.Error(), "foreign key") {
		t.Fatalf("Open = %v, want a foreign key violation error", err)
	}
	// The migration rolled back: the file is still at SchemaVersion (read it
	// raw — Open would now refuse it, since the test compiled a newer one in).
	raw, err := sql.Open("sqlite", "file:"+dir+"/"+FileName)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	var uv int
	if err := raw.QueryRowContext(ctx, "PRAGMA user_version").Scan(&uv); err != nil || uv != SchemaVersion {
		t.Fatalf("user_version after the failed migration = %d (%v), want %d", uv, err, SchemaVersion)
	}
}

// Spec §2.3: right after BEGIN IMMEDIATE, a write checks user_version and
// (dev, ino); a mismatch rolls back and the process exits non-zero.
func TestWriteAbortsWhenSchemaVersionChanged(t *testing.T) {
	ctx := context.Background()
	var fatal error
	old := onFatal
	onFatal = func(err error) { fatal = err }
	t.Cleanup(func() { onFatal = old })
	dir := t.TempDir()
	d := openDBT(t, dir, Existing)
	other := openDBT(t, dir, Existing)
	if _, err := other.write.ExecContext(ctx, "PRAGMA user_version = 7"); err != nil {
		t.Fatal(err)
	}
	ran := false
	err := d.Write(ctx, func(*sql.Tx) error { ran = true; return nil })
	if !errors.Is(err, ErrSchemaVersion) || !errors.Is(fatal, ErrSchemaVersion) {
		t.Fatalf("Write = %v, onFatal(%v); want ErrSchemaVersion from both", err, fatal)
	}
	if ran {
		t.Error("fn ran after the version check failed")
	}
}

func TestWriteAbortsWhenDatabaseReplaced(t *testing.T) {
	ctx := context.Background()
	var fatal error
	old := onFatal
	onFatal = func(err error) { fatal = err }
	t.Cleanup(func() { onFatal = old })
	dir := t.TempDir()
	d := openDBT(t, dir, Existing)
	// Swap a different database file in under the same name.
	other := t.TempDir()
	openDBT(t, other, Existing).Close()
	if err := os.Rename(other+"/"+FileName, dir+"/"+FileName); err != nil {
		t.Fatal(err)
	}
	err := d.Write(ctx, func(*sql.Tx) error { return nil })
	if !errors.Is(err, ErrReplaced) || !errors.Is(fatal, ErrReplaced) {
		t.Fatalf("Write = %v, onFatal(%v); want ErrReplaced from both", err, fatal)
	}
}
