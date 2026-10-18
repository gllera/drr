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
// one body per engine).
func testGlobals(t *testing.T, g Globals) string {
	t.Helper()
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
	resetStoreForTest(t)
	return g.Store
}

// setupTestDB gives a test a fresh data dir and a handle on it. The handle is
// for SEEDING only (AddFeed, RemoveFeed, Commit, Feeds, FeedByID,
// core.Recipes, core.DedupDays): a production function that takes a *DB is
// called inside withDB/withDBCtx, never on this handle (design §5.5).
func setupTestDB(t *testing.T) (*DB, *DBCore, string) {
	t.Helper()
	dir := testGlobals(t, Globals{})
	db := openDB(t)
	return db, &db.core, dir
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
