// Package store is drr's asset store: the data dir's assets/ tree as the
// fetch pipeline's uploader and `drr asset heal` write it (spec §3.6). It is
// a local directory and nothing else (spec §2.5); the engine owns drr.db,
// packs/ and every asset deletion.
package store

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"strings"
	"sync/atomic"
	"time"
)

// Backend is the asset store's interface. Local is its only implementation;
// the interface stays so tests can wrap a real store and inject faults.
//
// MISSING KEYS ARE ONE CONTRACT: Get and Stat report an absent key as an
// error satisfying errors.Is(err, fs.ErrNotExist), and nothing else may. A
// caller that mistook "I could not tell" for "it is not there" would make an
// irreversible decision on a lie, such as re-uploading an object it already
// has. Callers ask with errors.Is (or StatOptional) and get a truthful answer
// or an error.
type Backend interface {
	// Get streams key's body. A missing key is an error wrapping
	// fs.ErrNotExist.
	Get(ctx context.Context, key string) (io.ReadCloser, error)
	// Stat returns key's size in bytes without reading the body. A missing
	// key is an error wrapping fs.ErrNotExist, so a nil error PROVES the
	// object exists, a zero-byte one included.
	Stat(ctx context.Context, key string) (int64, error)
	// AtomicPut writes key through a temp file, an fsync and a rename, so a
	// crash never leaves a partial object under a content-hash key.
	AtomicPut(ctx context.Context, key string, r io.Reader) error
	Close() error
}

// errMissing is the ONE missing-key error, so the codebase asks the absence
// question exactly one way: errors.Is(err, fs.ErrNotExist). The key rides the
// message because a bare sentinel names nothing three layers up.
func errMissing(op, key string) error {
	return fmt.Errorf("%s %s: %w", op, key, fs.ErrNotExist)
}

// isNotExist reports whether an error from the os package means "no such
// file": errors.Is catches a wrapped sentinel, os.IsNotExist a bare
// *PathError or syscall.ENOENT.
func isNotExist(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || os.IsNotExist(err)
}

// tmpWriteCounter makes atomic-write temp names unique across concurrent
// writers of the SAME key. The asset uploader writes one content-hash key from
// several fetch workers at once; a fixed "<file>.tmp" would have them share,
// and corrupt, one temp file.
var tmpWriteCounter atomic.Uint64

// uniqueTempName returns a collision-free temp path for an atomic write of
// file, unique per call even for concurrent writers of the same key.
func uniqueTempName(file string) string {
	return fmt.Sprintf("%s.tmp.%d.%d", file, os.Getpid(), tmpWriteCounter.Add(1))
}

// tempSweepMaxAge is how old a uniqueTempName staging leftover must be before
// AtomicPut's pre-write sweep deletes it. Every failure path removes its own
// staging file, so a leftover exists only when a hard kill (SIGKILL, power
// loss, OOM) landed between the temp create and the rename. Its name is
// unique per process and write, so nothing ever overwrites it: without the
// sweep each such crash strands one file in assets/ forever. The age gate
// keeps the sweep off a live writer's in-flight staging file (another process
// uploading into the same data dir); no single atomic write runs anywhere near
// this long.
const tempSweepMaxAge = 24 * time.Hour

// staleTemp reports whether a staging file stamped mod is old enough to sweep.
//
// What makes this safe is the CALLER's discipline: mod and now come from the
// same directory listing, now being the caller's own just-created staging
// file (see staleTempLeftovers). One clock, one call. A data dir on an NFS or
// SMB mount stamps mtimes with the server's clock, which may run behind this
// host's; asset uploads run concurrently within one process, so two live
// temps in one directory need no second writer at all. Do not reintroduce a
// separately obtained now.
//
// The IsZero arm is belt and braces: unknown age never means "delete".
func staleTemp(mod, now time.Time) bool {
	return !mod.IsZero() && now.Sub(mod) >= tempSweepMaxAge
}

// staleTempLeftovers selects, from one listing of a directory, the
// uniqueTempName staging leftovers old enough to sweep.
//
// ownTemp names the caller's OWN staging file, just created in that
// directory: its mtime in this very listing is the reference "now", so both
// sides of staleTemp's comparison come from one clock and one call: the
// filesystem's. If our own entry is missing from the listing (or its info
// cannot be read), nothing is selected: no reference, no judgement. Info is
// read lazily, only for ownTemp and the name-matched regular candidates.
func staleTempLeftovers(entries []fs.DirEntry, ownTemp string) []string {
	var now time.Time
	for _, e := range entries {
		if e.Name() == ownTemp {
			if fi, err := e.Info(); err == nil {
				now = fi.ModTime()
			}
			break
		}
	}
	if now.IsZero() {
		return nil
	}
	var stale []string
	for _, e := range entries {
		if e.Name() == ownTemp || !e.Type().IsRegular() || !isTempLeftover(e.Name()) {
			continue
		}
		if fi, err := e.Info(); err == nil && staleTemp(fi.ModTime(), now) {
			stale = append(stale, e.Name())
		}
	}
	return stale
}

// isTempLeftover reports whether a directory entry name is a uniqueTempName
// staging file (<base>.tmp.<pid>.<n>). The strict digits-suffix match keeps
// the sweep from ever touching a file that merely contains ".tmp.".
func isTempLeftover(name string) bool {
	i := strings.LastIndex(name, ".tmp.")
	if i < 0 {
		return false
	}
	pid, n, ok := strings.Cut(name[i+len(".tmp."):], ".")
	return ok && isDigits(pid) && isDigits(n)
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// StatOptional answers the question every existence probe asks: present (with
// its size), provably absent, or COULD NOT TELL. A nil error proves presence,
// fs.ErrNotExist proves absence, and any other error proves nothing: a size of
// 0 is a present, empty object, not an absent one.
//
// A non-nil err leaves exists false and size 0 and must NEVER be read as
// absence: that is how a transient error turns into "create it, then".
func StatOptional(ctx context.Context, be Backend, key string) (size int64, exists bool, err error) {
	size, err = be.Stat(ctx, key)
	switch {
	case err == nil:
		return size, true, nil
	case errors.Is(err, fs.ErrNotExist):
		return 0, false, nil
	default:
		return 0, false, err
	}
}

// Exists is StatOptional for callers that do not need the size.
func Exists(ctx context.Context, be Backend, key string) (bool, error) {
	_, exists, err := StatOptional(ctx, be, key)
	return exists, err
}
