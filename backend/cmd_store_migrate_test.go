package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestStoreMigrateCreatesDatabase(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	testGlobals(t, Globals{Store: dir})
	var buf bytes.Buffer
	old := stdout
	stdout = &buf
	t.Cleanup(func() { stdout = old })

	if err := (&StoreMigrateCmd{}).Run(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "drr.db")); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	if !strings.Contains(out, "schema version 1") || !strings.Contains(out, "instance ") {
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
