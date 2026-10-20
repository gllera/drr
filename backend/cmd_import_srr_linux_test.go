package main

import (
	"bytes"
	"compress/gzip"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"drr/engine"
	"drr/importer"
	"drr/ingest"
	"drr/internal/jsonx"
	"drr/internal/srrimport"
)

// smallStore is fixture (b), the CLI-scripted small srr store (step-4 design
// §7.3): 8 lines, 7 importable (chron 1 is removed feed 2's), feeds 0 and 1
// fetched through scripts/srr-fixtures/ingest.sh.
const smallStore = "internal/srrimport/testdata/srr/small"

// fixtureScripts is scripts/srr-fixtures, whose ingest.sh the small store's
// feeds run (the literal ingest command `sh "$FIXTURE_DIR/ingest.sh"`).
const fixtureScripts = "../scripts/srr-fixtures"

// copyStore copies a committed srr store into a temp dir. The importer never
// writes its source, and the copy keeps a regression from writing testdata.
func copyStore(t *testing.T, src string) string {
	t.Helper()
	dst := filepath.Join(t.TempDir(), "srr")
	if err := os.CopyFS(dst, os.DirFS(src)); err != nil {
		t.Fatalf("copy %s: %v", src, err)
	}
	return dst
}

// The command imports through importer.Run and prints its report on stdout,
// and it never opens the data dir through the facade (IMP-l): no store is
// left in the process's openStore memo.
func TestImportSrrCommandImportsTheSmallStore(t *testing.T) {
	resetStoreForTest(t)
	src := copyStore(t, smallStore)
	dir := t.TempDir()
	out := captureCmdStdout(t)
	_, kctx, err := parseCLI(t, "import", "srr", "--from", src, "-o", dir, "-w", "2")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if err := kctx.Run(); err != nil {
		t.Fatalf("import srr: %v", err)
	}
	report := out.String()
	for _, want := range []string{
		"drr import srr: " + src + " (v3, m=",
		"→ " + dir + "\n",
		"  articles   7 of 8 lines (data 7, deltas 1); skipped: 0 below add_idx, 1 of removed feeds;",
		"  verify     counts OK; 7 of 7 members equal their srr lines",
		"store check OK (0 warnings)",
	} {
		if !strings.Contains(report, want) {
			t.Errorf("report lacks %q:\n%s", want, report)
		}
	}
	for _, name := range []string{"drr.db", "assets"} {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Errorf("published store: %v", err)
		}
	}
	for _, name := range []string{".import", "drr.db-wal", "drr.db-shm", "packs"} {
		if _, err := os.Lstat(filepath.Join(dir, name)); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s after a successful import: err = %v, want it absent", name, err)
		}
	}
	storeMemo.Lock()
	opened := storeMemo.s != nil
	storeMemo.Unlock()
	if opened {
		t.Error("import srr opened the data dir through openStore (IMP-l)")
	}
}

// D78: a successful import is followed by the FTS5 merge rounds over the
// published store: a round starts once drr.db is in place and .import gone,
// on a store the command opened on its own — the process's store memo stays
// empty (IMP-l) and no -wal or -shm is left behind.
func TestImportSrrMergesThePublishedStore(t *testing.T) {
	resetStoreForTest(t)
	src := copyStore(t, smallStore)
	dir := t.TempDir()
	captureCmdStdout(t)
	var rounds []bool
	tapFTSMerge(t, func() {
		if _, err := os.Stat(filepath.Join(dir, engine.FileName)); err != nil {
			t.Errorf("a merge round started before drr.db was published: %v", err)
		}
		if _, err := os.Lstat(filepath.Join(dir, ".import")); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("a merge round started with .import still there: %v", err)
		}
	}, &rounds)
	_, kctx, err := parseCLI(t, "import", "srr", "--from", src, "-o", dir, "-w", "2")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if err := kctx.Run(); err != nil {
		t.Fatalf("import srr: %v", err)
	}
	if len(rounds) == 0 || rounds[len(rounds)-1] {
		t.Fatalf("merge rounds = %v, want at least one, the last reporting no more work", rounds)
	}
	storeMemo.Lock()
	opened := storeMemo.s != nil
	storeMemo.Unlock()
	if opened {
		t.Error("the merge after the import opened the data dir through openStore (IMP-l)")
	}
	for _, name := range []string{"drr.db-wal", "drr.db-shm"} {
		if _, err := os.Lstat(filepath.Join(dir, name)); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s after the import's merge: err = %v, want it absent", name, err)
		}
	}
}

// runDrr runs drr's real main() with args in a child process (this test
// binary, TestHelperDrrMain) under an empty inline config, and returns its
// exit code, stdout and stderr. Only a real process sees main()'s own steps:
// kong's usage exit (80), the exit-code mapping, and anything main() might
// one day do to -o before dispatch (design §6.1's constraint on D10).
func runDrr(t *testing.T, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	enc, err := jsonx.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestHelperDrrMain$") //nolint:gosec // G204: re-runs this test binary as drr itself
	cmd.Env = append(os.Environ(), "DRR_TEST_MAIN_ARGS="+string(enc), "DRR_CONFIG_INLINE={}")
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	err = cmd.Run()
	var exit *exec.ExitError
	switch {
	case err == nil:
	case errors.As(err, &exit):
		code = exit.ExitCode()
	default:
		t.Fatalf("run drr %v: %v", args, err)
	}
	return code, out.String(), errb.String()
}

// TestHelperDrrMain is drr itself for runDrr; it is a no-op in a normal run.
// main() exits the process with drr's exit code, or returns on success.
func TestHelperDrrMain(t *testing.T) {
	enc := os.Getenv("DRR_TEST_MAIN_ARGS")
	if enc == "" {
		t.Skip("helper process only")
	}
	var args []string
	if err := jsonx.Unmarshal([]byte(enc), &args); err != nil {
		t.Fatal(err)
	}
	os.Args = append([]string{"drr"}, args...)
	main()
}

// bumpTotalArt rewrites store's current manifest with total_art one higher
// than its walk yields, which only the importer's verification (V1) sees.
func bumpTotalArt(t *testing.T, store string) {
	t.Helper()
	root, err := srrimport.ReadRoot(store)
	if err != nil {
		t.Fatal(err)
	}
	key := fmt.Sprintf("manifest/%d.gz", root.ManifestNum)
	raw, err := srrimport.ReadGz(store, key)
	if err != nil {
		t.Fatal(err)
	}
	// Raw members, so every other value goes back byte for byte.
	var man map[string]jsontext.Value
	if err := jsonx.Unmarshal(raw, &man); err != nil {
		t.Fatal(err)
	}
	total, err := strconv.ParseInt(string(man["total_art"]), 10, 64)
	if err != nil {
		t.Fatalf("%s: total_art = %s: %v", key, man["total_art"], err)
	}
	man["total_art"] = jsontext.Value(strconv.FormatInt(total+1, 10))
	body, err := jsonx.Marshal(man)
	if err != nil {
		t.Fatal(err)
	}
	var gz bytes.Buffer
	zw := gzip.NewWriter(&gz)
	if _, err := zw.Write(body); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(store, key), gz.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
}

// `import srr -o <missing>` is refused, and nothing creates the directory
// (spec §6: <dir> must exist; IMP-l). It runs the real main(), so it also
// fails if main() ever creates -o before dispatch: D10's auto-create must stay
// inside openStore (step-4 design §6.1's constraint on step 2 and later).
func TestImportSrrRefusesAMissingDir(t *testing.T) {
	src := copyStore(t, smallStore)
	missing := filepath.Join(t.TempDir(), "drr.new")
	code, _, stderr := runDrr(t, "import", "srr", "--from", src, "-o", missing)
	if code != exitGeneric || !strings.Contains(stderr, "does not exist: create it first") {
		t.Errorf("exit %d, stderr %q; want %d and the refusal", code, stderr, exitGeneric)
	}
	if _, err := os.Lstat(missing); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("-o %s after the refusal: err = %v, want it still absent", missing, err)
	}
}

// The exit codes of a real `drr import srr` (step-4 design §6.2), one row per
// class a real run can produce. A publish conflict, off Linux and a
// cancellation cannot be provoked here; TestImportErrMapsTheImporterClasses
// pins them.
func TestImportSrrExitCodes(t *testing.T) {
	src := copyStore(t, smallStore)

	t.Run("an import exits 0 and prints its report", func(t *testing.T) {
		dir := t.TempDir()
		code, stdout, stderr := runDrr(t, "import", "srr", "--from", src, "-o", dir)
		if code != 0 || !strings.Contains(stdout, "drr import srr: "+src) {
			t.Fatalf("exit %d, stdout %q, stderr %q; want 0 and the report", code, stdout, stderr)
		}
		// A second import into the same dir is refused: it holds a store.
		code, _, stderr = runDrr(t, "import", "srr", "--from", src, "-o", dir)
		if code != exitGeneric || !strings.Contains(stderr, "already holds a drr store") {
			t.Errorf("re-import: exit %d, stderr %q; want %d and the refusal", code, stderr, exitGeneric)
		}
	})

	t.Run("another import holding the dir exits 3", func(t *testing.T) {
		dir := t.TempDir()
		f, err := os.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
			t.Fatal(err)
		}
		code, _, stderr := runDrr(t, "import", "srr", "--from", src, "-o", dir)
		if code != exitLocked || !strings.Contains(stderr, "another drr import srr is running") {
			t.Errorf("exit %d, stderr %q; want %d and the busy message", code, stderr, exitLocked)
		}
	})

	t.Run("a failed verification exits 4 and leaves .import", func(t *testing.T) {
		bad := copyStore(t, smallStore)
		bumpTotalArt(t, bad)
		dir := t.TempDir()
		code, _, stderr := runDrr(t, "import", "srr", "--from", bad, "-o", dir)
		if code != exitValidation || !strings.Contains(stderr, "import verification failed") {
			t.Errorf("exit %d, stderr %q; want %d and the verification failure", code, stderr, exitValidation)
		}
		if _, err := os.Stat(filepath.Join(dir, ".import")); err != nil {
			t.Errorf("the failed import's .import: %v, want it left for inspection", err)
		}
	})

	// The importer splits a bad --from in two (the 4b plan's table): a path
	// that does not exist is a refusal by name (exit 1), while an existing
	// directory without db.gz is an unreadable source (exit 5, below).
	t.Run("a --from that does not exist is a refusal (exit 1)", func(t *testing.T) {
		code, _, stderr := runDrr(t, "import", "srr", "--from", filepath.Join(t.TempDir(), "missing"), "-o", t.TempDir())
		if code != exitGeneric || !strings.Contains(stderr, "does not exist: it is not an srr store directory") {
			t.Errorf("exit %d, stderr %q; want %d and the refusal", code, stderr, exitGeneric)
		}
	})

	t.Run("an unreadable source exits 5", func(t *testing.T) {
		code, _, stderr := runDrr(t, "import", "srr", "--from", t.TempDir(), "-o", t.TempDir())
		if code != exitStoreIO || !strings.Contains(stderr, "db.gz") {
			t.Errorf("exit %d, stderr %q; want %d naming db.gz", code, stderr, exitStoreIO)
		}
	})

	t.Run("an empty --from is refused by name, never read as the working directory", func(t *testing.T) {
		code, _, stderr := runDrr(t, "import", "srr", "--from", "", "-o", t.TempDir())
		if code != exitGeneric || !strings.Contains(stderr, "--from is empty") {
			t.Errorf("exit %d, stderr %q; want %d and the refusal", code, stderr, exitGeneric)
		}
	})

	t.Run("no --from is kong's usage error", func(t *testing.T) {
		code, _, stderr := runDrr(t, "import", "srr", "-o", t.TempDir())
		if code != 80 || !strings.Contains(stderr, "--from") {
			t.Errorf("exit %d, stderr %q; want kong's 80 naming --from", code, stderr)
		}
	})

	t.Run("a negative --sample exits 1", func(t *testing.T) {
		code, _, stderr := runDrr(t, "import", "srr", "--from", src, "-o", t.TempDir(), "--sample=-1")
		if code != exitGeneric || !strings.Contains(stderr, "--sample -1") {
			t.Errorf("exit %d, stderr %q; want %d naming --sample", code, stderr, exitGeneric)
		}
	})
}

// SIGINT cancels an import (design §6.1; PROPOSED 4c-c): importContext is the
// context Run hands importer.Run, and the signal must reach it. The guard
// channel keeps a broken importContext from letting SIGINT kill the test
// binary, so the failure is this test's and not the process's.
func TestImportSrrCancelsOnSIGINT(t *testing.T) {
	guard := make(chan os.Signal, 1)
	signal.Notify(guard, os.Interrupt)
	defer signal.Stop(guard)
	ctx, stop := importContext()
	defer stop()
	if err := syscall.Kill(syscall.Getpid(), syscall.SIGINT); err != nil {
		t.Fatal(err)
	}
	select {
	case <-ctx.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("SIGINT did not cancel the import's context within 5s")
	}
}

// The first drr fetch after an import is incremental (step-4 design §6.4):
// it reads the imported etag/last_modified and the seen pool (GUID and dt
// title axes) exactly as srr wrote them. bg is copied too (4b's golden dump
// pins it), but round 4 does not exercise it: every item it re-presents is
// stopped by the pool or by wm first. Round 4 (scripts/srr-fixtures/items)
// re-presents every earlier item (one re-dated above its feed's watermark, one
// undated), adds a new GUID carrying an old title, and has one genuinely new
// item, the positive control: srr itself ingests exactly that one
// (generate.sh's round-4 check). Nothing here depends on the date: the fetch
// loads the whole imported pool, and eviction runs after its stamps.
func TestFetchAfterImportIsIncremental(t *testing.T) {
	src := copyStore(t, smallStore)
	dir := t.TempDir()
	rep, err := importer.Run(ctx, importer.Options{From: src, Dir: dir, Out: io.Discard})
	if err != nil {
		t.Fatalf("import: %v", err)
	}
	totalArt := rep.ArticlesSeq + 1

	testGlobals(t, Globals{Store: dir})
	scripts, err := filepath.Abs(fixtureScripts)
	if err != nil {
		t.Fatal(err)
	}
	rec := t.TempDir()
	t.Setenv("FIXTURE_DIR", scripts)
	t.Setenv("FIXTURE_ROUND", "4")
	t.Setenv("FIXTURE_RECORD", rec)
	if err := (&FetchCmd{}).fetchLoop(ctx, newFetchClient(1)); err != nil {
		t.Fatalf("the first fetch: %v", err)
	}

	s, err := openStore(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var (
		lastID int64
		first  engine.ArticleData
		found  bool
		feeds  []engine.FeedRow
	)
	if err := s.Read(ctx, func(tx *engine.Tx) error {
		var err error
		if lastID, err = tx.LastID(ctx); err != nil {
			return err
		}
		if first, found, err = tx.Article(ctx, totalArt); err != nil {
			return err
		}
		feeds, err = tx.Feeds(ctx)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	// Exactly one new article, the positive control, at the first id past
	// srr's range: without it, "nothing new" would also pass a fetch that
	// silently did nothing.
	if lastID != totalArt || !found {
		t.Fatalf("after the fetch last_id = %d (article %d found: %v), want exactly one new article at id %d", lastID, totalArt, found, totalArt)
	}
	if first.FeedID != 1 || first.Title != "Bee four" || first.Link != "https://feeds.example.com/b/4" {
		t.Errorf("the new article = feed %d %q %s, want feed 1's \"Bee four\" (https://feeds.example.com/b/4)", first.FeedID, first.Title, first.Link)
	}
	byID := map[int]engine.FeedRow{}
	for _, f := range feeds {
		byID[f.ID] = f
	}
	a, b := byID[0], byID[1]
	// It arrives unread; every imported article stays read (spec §6).
	if a.Unread != 0 || b.Unread != 1 {
		t.Errorf("unread: feed 0 %d, feed 1 %d; want 0 and 1", a.Unread, b.Unread)
	}
	// Feed A answered (its five items all deduped): its result was applied.
	if a.FetchError != "" || b.FetchError != "" {
		t.Errorf("fetch errors: feed 0 %q, feed 1 %q", a.FetchError, b.FetchError)
	}
	if a.ETag != `"a-4"` || a.LastModified != "Mon, 05 Oct 2026 14:00:00 GMT" {
		t.Errorf("feed 0's validators after the fetch = %q, %q; want round 4's", a.ETag, a.LastModified)
	}

	// Feed A's request carried the imported validators.
	var req ingest.Request
	body, err := os.ReadFile(filepath.Join(rec, "a.json"))
	if err != nil {
		t.Fatalf("feed A's recorded request: %v", err)
	}
	if err := jsonx.Unmarshal(body, &req); err != nil {
		t.Fatal(err)
	}
	if req.ETag != `"a-3"` || req.LastModified != "Mon, 05 Oct 2026 12:00:00 GMT" {
		t.Errorf("feed A's request carried etag %q, last_modified %q; want the imported \"a-3\" and Mon, 05 Oct 2026 12:00:00 GMT", req.ETag, req.LastModified)
	}
	if _, err := os.Stat(filepath.Join(rec, "b.json")); err != nil {
		t.Errorf("feed B was not fetched: %v", err)
	}
	if _, err := os.Stat(filepath.Join(rec, "c.json")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("removed feed C was fetched: %v", err)
	}

	chk, err := s.Check(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !chk.OK() {
		t.Errorf("store check after the fetch: %v", chk.Errors)
	}
}
