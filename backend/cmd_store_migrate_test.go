package main

import (
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"drr/engine"
)

func TestStoreMigrateCreatesDatabase(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	testGlobals(t, Globals{Store: dir})
	buf := captureCmdStdout(t)

	if err := (&StoreMigrateCmd{}).Run(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "drr.db")); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	if !strings.Contains(out, "schema version "+strconv.Itoa(engine.SchemaVersion)) || !strings.Contains(out, "instance ") {
		t.Errorf("output = %q", out)
	}
	// Idempotent: a second run migrates nothing and reports the same
	// database, version and instance, byte for byte.
	buf.Reset()
	if err := (&StoreMigrateCmd{}).Run(); err != nil {
		t.Fatal(err)
	}
	if again := buf.String(); again != out {
		t.Errorf("second run output = %q, want the first run's %q", again, out)
	}
}

func TestStoreMigrateRefusesRemoteStore(t *testing.T) {
	testGlobals(t, Globals{Store: "s3://bucket/prefix"})
	if err := (&StoreMigrateCmd{}).Run(); err == nil {
		t.Fatal("store migrate accepted a remote store")
	}
}

// D100: a drr.db below schema 5 (a backup from before the baseline) is
// refused by an error that names the tag whose binary migrates it, and the
// command exits 1: a schema refusal is not busy, validation or I/O.
func TestStoreMigrateRefusesASchemaBelowTheBaseline(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	testGlobals(t, Globals{Store: dir})
	captureCmdStdout(t)
	if err := (&StoreMigrateCmd{}).Run(); err != nil {
		t.Fatal(err)
	}
	storeSQL(t, `PRAGMA user_version = 4`)
	err := (&StoreMigrateCmd{}).Run()
	if !errors.Is(err, engine.ErrSchemaVersion) || !strings.Contains(err.Error(), "drr-schema-chain-final") {
		t.Fatalf("store migrate on schema 4 = %v, want ErrSchemaVersion naming the tag drr-schema-chain-final", err)
	}
	if code := exitCodeFor(err); code != exitGeneric {
		t.Errorf("exit code = %d, want %d", code, exitGeneric)
	}
}

// D78, D100: `store migrate` (like serve startup, a Migrate-mode open)
// puts articles_fts's merge config back on a store that lacks it, as one an
// older drr migrated to schema 5 would.
func TestStoreMigrateConfiguresFTS(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	testGlobals(t, Globals{Store: dir})
	captureCmdStdout(t)
	if err := (&StoreMigrateCmd{}).Run(); err != nil {
		t.Fatal(err)
	}
	storeSQL(t, `DELETE FROM articles_fts_config WHERE k IN ('automerge', 'crisismerge')`)
	if err := (&StoreMigrateCmd{}).Run(); err != nil {
		t.Fatal(err)
	}
	other, conn := lockConn(t)
	defer other.Close()
	defer conn.Close()
	var automerge, crisismerge sql.NullInt64
	if err := conn.QueryRowContext(ctx, `SELECT
		(SELECT v FROM articles_fts_config WHERE k = 'automerge'),
		(SELECT v FROM articles_fts_config WHERE k = 'crisismerge')`).Scan(&automerge, &crisismerge); err != nil {
		t.Fatal(err)
	}
	if automerge != (sql.NullInt64{Int64: 0, Valid: true}) || crisismerge != (sql.NullInt64{Int64: 32, Valid: true}) {
		t.Errorf("after store migrate: automerge %+v, crisismerge %+v; want 0 and 32 stored", automerge, crisismerge)
	}
}
