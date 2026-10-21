package main

import (
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"time"
)

// removeCycleSources removes the cache sources a cycle's committed records
// consumed, minus the ones any record of the cycle kept (D90: a source a
// discarded or failed record kept stays for its retry, whoever else consumed
// it; kept wins), each once, and logs how many went. A cycle's end does this
// for its own records alone: the process runs one cycle at a time
// (fetchCycles, D104), so no feed of another cycle of the process can have
// found such a file and not uploaded it yet. A `drr fetch`, or the stdio
// `drr mcp`'s drr_fetch, in another process sharing the cache dir is not
// covered: give it its own cache dir; the age sweep is the backstop.
func removeCycleSources(consumed, kept []string) {
	keep := make(map[string]struct{}, len(kept))
	for _, p := range kept {
		keep[p] = struct{}{}
	}
	var drain []string
	for _, p := range consumed {
		if _, ok := keep[p]; !ok {
			drain = append(drain, p)
		}
	}
	slices.Sort(drain)
	n := removeConsumedSources(slices.Compact(drain))
	if n > 0 {
		slog.Info("consumed cache sources removed", "removed", n)
	}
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
// that cycle's end removes what its committed records consumed (D90), so the
// age sweep is left with what no committed record consumed: a dropped item's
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
