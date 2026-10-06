package importer

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"drr/engine"
)

// noWAL asserts the published store left no -wal/-shm: before anything opens
// it (an open of a cleanly closed WAL database creates both).
func noWAL(t *testing.T, dir string) {
	t.Helper()
	for _, n := range []string{dbName + "-wal", dbName + "-shm"} {
		if _, err := os.Stat(filepath.Join(dir, n)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s after the import: %v", n, err)
		}
	}
}

// openImported opens a published import and closes it at cleanup.
func openImported(t *testing.T, dir string) *engine.Store {
	t.Helper()
	st, err := engine.Open(context.Background(), dir, engine.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func TestRunImportsTheBasicStore(t *testing.T) {
	src, dir := basicSrc(t), t.TempDir()
	var out bytes.Buffer
	rep, err := Run(context.Background(), Options{From: src.dir, Dir: dir, Out: &out, Seed: 7, Sample: DefaultSample})
	if err != nil {
		t.Fatal(err)
	}
	wantShape(t, dir, "assets/", dbName, "packs/")
	noWAL(t, dir)
	checkOK(t, openImported(t, dir))
	if rep.Imported != 3 || rep.ArticlesSeq != 4 || rep.FeedsSeq != 2 || rep.FetchedAt != basicT || len(rep.Missing) != 1 {
		t.Fatalf("report %+v", rep)
	}
	text := out.String()
	for _, want := range []string{
		"drr import srr: " + src.dir + " (v3, m=1, t=1000000) → " + dir,
		"  feeds      2 (ids 0–2)",
		"  articles   3 of 5 lines (data 4, deltas 1); skipped: 1 below add_idx, 1 of removed feeds;",
		"  sequences  articles 4, feeds 2; fetched_at 1000000",
		"  recipes    2; store dedup default 45 days",
		"  watch      2 rules (3 hits); dropped: none",
		"  seen       3 rows (1 of absent feeds dropped); 1 feeds with etag/last_modified/bg",
		"  assets     1 keys copied (9 bytes); 1 missing",
		"             missing: article 2 (feed 0) references " + basicKeyGone,
		"  verify     counts OK; 3 of 3 members equal their srr lines (seed 0x7); store check OK (0 warnings)",
	} {
		if !strings.Contains(text, want+"\n") {
			t.Errorf("report lacks %q:\n%s", want, text)
		}
	}
	if strings.Contains(text, "  warning ") {
		t.Errorf("the basic store's import warns:\n%s", text)
	}
}

func TestRunCancelledLeavesImport(t *testing.T) {
	src, dir := basicSrc(t), t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	_, err := Run(ctx, Options{From: src.dir, Dir: dir, Batch: 1, buildHook: func(p string) error {
		if p == "batch:1" {
			cancel() // SIGINT, as main wires it (design §6.1)
		}
		return nil
	}})
	if !errors.Is(err, context.Canceled) || !strings.Contains(err.Error(), "the failed import is left in "+filepath.Join(dir, importDirName)) {
		t.Fatalf("err = %v, want context.Canceled with the left-for-inspection note", err)
	}
	wantShape(t, dir, ".import/")
	noWAL(t, filepath.Join(dir, importDirName))
}

func TestRunRefusalLeavesEarlierLeftovers(t *testing.T) {
	src, dir := basicSrc(t), t.TempDir()
	m := basicManifest()
	m.Feeds[2] = srcFeed{URL: urlA, TotalArt: 1, AddIdx: 4}
	src.manifest(m)
	writeFile(t, filepath.Join(dir, importDirName, "stale"), "an earlier run")
	writeFile(t, filepath.Join(dir, packsName, "0.gz"), "an earlier run")
	_, err := Run(context.Background(), Options{From: src.dir, Dir: dir})
	wantRefusal(t, err, "one feed per URL (D4)")
	wantShape(t, dir, ".import/", "packs/")
	wantShape(t, filepath.Join(dir, importDirName), "stale")
}

func TestRunVerifyFailureLeavesImport(t *testing.T) {
	src, dir := basicSrc(t), t.TempDir()
	m := basicManifest()
	f := m.Feeds[0]
	f.Expired = 1
	m.Feeds[0] = f
	src.manifest(m)
	_, err := Run(context.Background(), Options{From: src.dir, Dir: dir})
	wantVerifyErr(t, err, "the failed import is left in "+filepath.Join(dir, importDirName))
	wantShape(t, dir, ".import/")
	noWAL(t, filepath.Join(dir, importDirName))
}

func TestRunTheSmallFixture(t *testing.T) {
	dir := t.TempDir()
	rep, err := Run(context.Background(), Options{From: fixtureDir("small"), Dir: dir, Sample: 0})
	if err != nil {
		t.Fatal(err)
	}
	noWAL(t, dir)
	if rep.Sampled != rep.Imported || rep.Imported == 0 {
		t.Fatalf("compared %d of %d imported", rep.Sampled, rep.Imported)
	}
}
