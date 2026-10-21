package main

import (
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"
)

// sourceRegistry is the process's registry of consumed cache sources (D90).
// The fetch cycles of one process overlap by design (the reader's fetch
// button and drr_fetch beside the --interval loop, a retry beside the cycle
// it retries) and share one cache dir, so a cycle's end cannot remove what
// its committed records consumed: another cycle may still have a feed that
// found the same file and has not uploaded it. Each cycle enters before its
// fan-out and leaves exactly once, handing over its consumed and kept lists;
// the leave that brings the active count to zero removes the window's
// consumed sources minus the kept ones (a source any discarded or failed
// record of the window kept stays for its retry, whoever else consumed it).
// The removal runs under the lock enter takes, so a cycle starting meanwhile
// finds the files already gone and its strategy downloads them again. A
// `drr fetch`, or the stdio `drr mcp`'s drr_fetch, in another process sharing
// the cache dir is not covered: its cycles count in its own registry, and the
// age sweep is the backstop.
type sourceRegistry struct {
	mu       sync.Mutex
	active   int
	consumed map[string]struct{}
	kept     map[string]struct{}
}

// cacheSources is the one registry every cycle of the process enters.
var cacheSources sourceRegistry

// enter counts one more active cycle.
func (g *sourceRegistry) enter() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.active++
}

// leave adds a cycle's consumed and kept sources to the window and counts the
// cycle out. The last cycle of the window removes every consumed source no
// record of the window kept, logs how many went, and starts a new window;
// it returns that count (0 for any other leave).
func (g *sourceRegistry) leave(consumed, kept []string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.consumed == nil {
		g.consumed, g.kept = map[string]struct{}{}, map[string]struct{}{}
	}
	for _, p := range consumed {
		g.consumed[p] = struct{}{}
	}
	for _, p := range kept {
		g.kept[p] = struct{}{}
	}
	g.active--
	if g.active > 0 {
		return 0
	}
	var drain []string
	for p := range g.consumed {
		if _, ok := g.kept[p]; !ok {
			drain = append(drain, p)
		}
	}
	g.consumed, g.kept = nil, nil
	slices.Sort(drain)
	n := removeConsumedSources(drain)
	if n > 0 {
		slog.Info("consumed cache sources removed", "removed", n)
	}
	return n
}

// removeConsumedSources unlinks the given consumed cache sources (D90),
// returning how many it removed. Best-effort: a file already gone (the age
// sweep, an operator) is silent, any other failure warns and the age sweep is
// the backstop.
func removeConsumedSources(paths []string) int {
	removed := 0
	for _, p := range paths {
		err := os.Remove(p)
		switch {
		case err == nil:
			removed++
		case errors.Is(err, fs.ErrNotExist):
		default:
			slog.Warn("remove consumed cache source", "file", p, "err", err)
		}
	}
	return removed
}

// sweepAssetCache deletes ingest-cache files unused for longer than maxAge,
// returning how many were removed. A download is consumed — uploaded to the
// store under its content-hash key — within the cycle that fetched it, and
// the registry removes what committed records consumed (D90), so the age
// sweep is left with what no committed record consumed: a dropped item's
// media, debris from an interrupted run, a declined corrupt asset, the files
// a discarded or failed record kept. Both cache consumers (an external
// ingest's own reuse check, #selfhost's URL cache) refresh a file's mtime
// when they reuse it, so a feed retrying after a failed or discarded cycle
// keeps its files for the window, and a feed warming a big backlog across
// failing cycles keeps them fresh through those reuse touches. maxAge <= 0
// disables. Best-effort: unreadable entries and remove failures are skipped
// (warn), a missing dir is a quiet no-op.
func sweepAssetCache(dir string, maxAge time.Duration) int {
	if maxAge <= 0 {
		return 0
	}
	cutoff := time.Now().Add(-maxAge)
	removed := 0
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return nil
		}
		fi, err := d.Info()
		if err != nil || fi.ModTime().After(cutoff) {
			return nil
		}
		// G122 warns about symlink TOCTOU between WalkDir's stat and this Remove.
		// The tree is drr's own ingest cache, written only by this process; WalkDir
		// does not follow symlinks and the IsRegular guard above already skips any
		// it finds, so a swap would have to be won by something that can already
		// write inside the cache dir. Rewriting the sweep on os.Root would buy
		// nothing against an attacker who is by then inside the trust boundary.
		//nolint:gosec // G122: own cache tree, symlinks already filtered
		if err := os.Remove(p); err != nil {
			slog.Warn("sweep asset cache: remove", "file", p, "err", err)
			return nil
		}
		removed++
		return nil
	})
	return removed
}
