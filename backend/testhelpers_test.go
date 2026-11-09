package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"runtime"
	"testing"

	"drr/engine"
)

// The shared test helpers (step-2 design §5.5). Nothing in this file reads
// the engine: the seams that do live in seam_test.go.

var ctx = context.Background()

// getOptional reads key from the asset store, returning (nil, nil) when the
// store does not have it. Absence is the one fact the store states as
// fs.ErrNotExist, and this is the one place a test turns it into a nil
// reader; every other error still propagates.
func getOptional(ctx context.Context, st *engine.Store, key string) (io.ReadCloser, error) {
	rc, err := st.AssetGet(ctx, key)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	return rc, err
}

// testGlobals installs g as the process globals for one test and returns the
// data dir, filling in whatever g leaves unset with the same values main()
// floors, then resets the engine's per-process test state (resetStoreForTest,
// one body per engine) and uninstalls any on-demand cycles' shutdown context.
// At the test's end it fails a test that left a fetch cycle holding the
// process's cycle slot (D104).
func testGlobals(t *testing.T, g Globals) string {
	t.Helper()
	t.Cleanup(resetDigestProc) // a ServeCmd test leaves procDigestServe set (D159)
	if g.Store == "" {
		g.Store = t.TempDir()
	}
	// Floor Workers/MaxFeedSize like main() does, so the fetch/preview paths
	// see realistic values under test without per-call-site guards.
	if g.Workers == 0 {
		g.Workers = runtime.NumCPU()
	}
	if g.MaxFeedSize == 0 {
		g.MaxFeedSize = defaultMaxFeedSize
	}
	// CacheDir is always set in production (kong default + main()'s floor);
	// mirror that here with a per-test dir so fetch-path tests never touch the
	// real user cache.
	if g.CacheDir == "" {
		g.CacheDir = t.TempDir()
	}
	globals = &g
	fetchExclusions = excludeFilter{}
	sanitizeGapsWarned.Clear()   // process-wide: each test warns afresh (D115)
	aiSkipWarned.changed("")     // and so does the #ai skip (D140)
	summaryOffWarned.changed("") // and the ticked feeds not summarized (D156)
	resetStoreForTest(t)
	// A serve or mcp test leaves its own, cancelled, shutdown context
	// installed, under which no on-demand cycle would start (D104).
	fetchCycles.setStop(context.Background())
	// A serve test with a key file installs the process's sorter, and a
	// command with an ai-key-file its AI engine (D140) and its summary
	// engine, whose breaker, cache and call slots would otherwise carry a
	// trip, a card or a held slot into the next test (D156, the process
	// breaker; D157, the call slots and the cache).
	procSorter = nil
	procAI = nil
	resetSummaryProc()
	procSummaryBatcher = nil // a serve test installs its batcher (D158)
	// The cycle slot is process-wide: a test that leaves a cycle holding it
	// would stall every later test's cycle, far from the cause. Registered
	// first, this check runs after the test's own cleanups (startCycle's wait
	// among them), so the leak fails the test that made it.
	t.Cleanup(func() {
		select {
		case fetchCycles.slot <- struct{}{}:
			<-fetchCycles.slot
		default:
			t.Error("the test left a fetch cycle holding the process's cycle slot (D104)")
		}
	})
	return g.Store
}

// resetSummaryProc uninstalls the process's summary engine and gives it what
// a process without an ai-key-file has (installSummary's reset): no engine,
// settings or call slots, a fresh breaker and an empty cache. testGlobals
// runs it before each test, and a test that installs an engine runs it again
// at cleanup (D156, D157).
func resetSummaryProc() {
	procSummary, procSummaryCfg, procSummaryTrip, procSummaryCalls = nil, summaryFlags{}, newSummaryTrip(), nil
	procSummaryCache = newSummaryCache()
}

// resetDigestProc gives the process what one without an ai-key-file has: no
// digest engine, no settings, and not serve (D159). testGlobals runs it
// at cleanup.
func resetDigestProc() {
	procDigest, procDigestCfg, procDigestServe = nil, digestFlags{}, false
	digestServeOnlySaid.Store(false)
}

// setupTestDB gives a test a fresh data dir (installed as globals.Store) and
// a seeding handle on it (testDB): a production function that takes a *DB is
// called inside withDB/withDBCtx, never on this handle (design §5.5).
func setupTestDB(t *testing.T) (*testDB, string) {
	t.Helper()
	dir := testGlobals(t, Globals{})
	return openDB(t), dir
}

// captureCmdStdout redirects the `stdout` command seam (not os.Stdout, which
// utils_test.go's captureStdout covers) for one test, restoring it on cleanup.
// Shared by every verb test that reads a command's printed output.
func captureCmdStdout(t *testing.T) *bytes.Buffer {
	t.Helper()
	var out bytes.Buffer
	saved := stdout
	stdout = &out
	t.Cleanup(func() { stdout = saved })
	return &out
}

// captureCmdStderr redirects the `stderr` command seam for one test, as
// captureCmdStdout does stdout's.
func captureCmdStderr(t *testing.T) *bytes.Buffer {
	t.Helper()
	var out bytes.Buffer
	saved := stderr
	stderr = &out
	t.Cleanup(func() { stderr = saved })
	return &out
}

// captureOutput captures printJSON output by substituting stdout.
func captureOutput(t *testing.T, fn func()) string {
	t.Helper()
	out := captureCmdStdout(t)
	fn()
	return out.String()
}

// captureLogs routes slog's default logger into a buffer for one test and
// restores the previous logger on cleanup.
func captureLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return &buf
}
