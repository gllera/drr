package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"
)

// This file is the data dir's assets/ tree as the fetch pipeline's uploader
// and `drr asset heal` write it (spec §3.6; D74, the storage-collapse spec
// §2.1): five methods on *Store, a local directory and nothing else (spec
// §2.5). Every deletion stays in delete.go.
//
// MISSING KEYS ARE ONE CONTRACT: AssetGet and AssetStat report an absent key
// as an error satisfying errors.Is(err, fs.ErrNotExist), and nothing else may.
// A caller that mistook "I could not tell" for "it is not there" would make an
// irreversible decision on a lie, such as re-uploading an object it already
// has. Callers ask with errors.Is (or AssetStatOptional) and get a truthful
// answer or an error.

// errMissing is the ONE missing-key error, so the codebase asks the absence
// question exactly one way: errors.Is(err, fs.ErrNotExist). The key rides the
// message because a bare sentinel names nothing three layers up.
func errMissing(op, key string) error {
	return fmt.Errorf("%s %s: %w", op, key, fs.ErrNotExist)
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
// AssetPut's pre-write sweep deletes it. Every failure path removes its own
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
// SweepTempLeftovers is the one caller with no staging file of its own to read
// the clock off: it passes the host's clock. That is acceptable there because
// the 24 h tempSweepMaxAge margin dwarfs any plausible skew between the host
// and a network filesystem's clock, and a skew that does misjudge a file
// misjudges it by minutes against a leftover that is days old, or a live write
// that is seconds old.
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

// AssetStatOptional answers the question every existence probe asks: present
// (with its size), provably absent, or COULD NOT TELL. A nil error proves
// presence, fs.ErrNotExist proves absence, and any other error proves nothing:
// a size of 0 is a present, empty object, not an absent one.
//
// A non-nil err leaves exists false and size 0 and must NEVER be read as
// absence: that is how a transient error turns into "create it, then".
func (s *Store) AssetStatOptional(ctx context.Context, key string) (size int64, exists bool, err error) {
	size, err = s.AssetStat(ctx, key)
	switch {
	case err == nil:
		return size, true, nil
	case errors.Is(err, fs.ErrNotExist):
		return 0, false, nil
	default:
		return 0, false, err
	}
}

// AssetExists is AssetStatOptional for callers that do not need the size.
func (s *Store) AssetExists(ctx context.Context, key string) (bool, error) {
	_, exists, err := s.AssetStatOptional(ctx, key)
	return exists, err
}

// assetPath is the ONLY function that joins an asset key onto the data dir.
// It refuses anything AssetKeyRe rejects — drr.db, drr.db-wal, `..`, absolute
// paths, any name outside assets/ — so no key read from content or from
// asset_refs can name a file outside assets/ (design §1.4, "asset paths are
// validated at every join").
func assetPath(dir, key string) (string, error) {
	if !AssetKeyRe.MatchString(key) {
		return "", fmt.Errorf("invalid asset key %q", key)
	}
	return filepath.Join(dir, filepath.FromSlash(key)), nil
}

// AssetPath is assetPath for the asset route (step 3's /assets/ handler): dir
// is the data dir the store opened (Store.Dir), never a re-resolved one.
func AssetPath(dir, key string) (string, error) { return assetPath(dir, key) }

// assetFile joins key under the data dir (an invalid key is an error) and
// logs the operation.
func (s *Store) assetFile(op, key string) (string, error) {
	full, err := assetPath(s.dir, key)
	if err != nil {
		return "", err
	}
	slog.Debug("asset store "+op, "path", full)
	return full, nil
}

// AssetGet streams key's body. A missing key is an error wrapping
// fs.ErrNotExist.
func (s *Store) AssetGet(_ context.Context, key string) (io.ReadCloser, error) {
	file, err := s.assetFile("read", key)
	if err != nil {
		return nil, err
	}
	f, err := os.Open(file)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, errMissing("opening file", file)
	}
	if err != nil {
		return nil, fmt.Errorf("opening file %s: %w", file, err)
	}
	return f, nil
}

// AssetStat returns key's size in bytes without reading the body. A missing
// key is an error wrapping fs.ErrNotExist, so a nil error PROVES the file
// exists, zero-byte included.
func (s *Store) AssetStat(_ context.Context, key string) (int64, error) {
	file, err := s.assetFile("stat", key)
	if err != nil {
		return 0, err
	}
	fi, err := os.Stat(file)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, errMissing("stat file", file)
	}
	if err != nil {
		return 0, fmt.Errorf("stat file %s: %w", file, err)
	}
	return fi.Size(), nil
}

// AssetPut writes key through a temp file, an fsync and a rename, so a crash
// never leaves a partial object under a content-hash key.
func (s *Store) AssetPut(_ context.Context, key string, r io.Reader) error {
	file, err := s.assetFile("atomic write", key)
	if err != nil {
		return err
	}
	if dir := filepath.Dir(file); dir != s.dir {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("creating directory %s: %w", dir, err)
		}
	}
	tmpFile := uniqueTempName(file)

	f, err := os.OpenFile(tmpFile, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return fmt.Errorf("opening file %s: %w", tmpFile, err)
	}
	// Sweep AFTER creating our own staging file, so the sweep can read the
	// filesystem's clock off it (see sweepTempLeftovers). Trade-off of that
	// ordering: a directory where the temp create ITSELF keeps failing (gone
	// read-only, disk full) is never swept, so self-healing is gated on the
	// operation that is failing. Acceptable: a store that cannot be written
	// to has a louder problem than a stale staging file.
	sweepTempLeftovers(filepath.Dir(file), filepath.Base(tmpFile))

	// Remove the staging file on every failure path, so a recurring failure
	// (a full disk hit every serve --interval cycle) can't accumulate
	// orphaned <key>.tmp.<pid>.<n> files that only sweepTempLeftovers knows.
	if _, err := io.Copy(f, r); err != nil {
		f.Close()
		_ = os.Remove(tmpFile)
		return fmt.Errorf("writing file %s: %w", tmpFile, err)
	}

	// fsync the bytes before the rename so a crash or power loss can't publish
	// a truncated or zero-length file under the real key: an asset key is
	// content-addressed and served as immutable.
	if err := f.Sync(); err != nil {
		f.Close()
		_ = os.Remove(tmpFile)
		return fmt.Errorf("syncing file %s: %w", tmpFile, err)
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmpFile)
		return fmt.Errorf("closing file %s: %w", tmpFile, err)
	}

	if err := os.Rename(tmpFile, file); err != nil {
		_ = os.Remove(tmpFile)
		return fmt.Errorf("renaming %s to %s: %w", tmpFile, file, err)
	}
	// fsync the parent directory so the rename itself is durable across a crash.
	if dir, err := os.Open(filepath.Dir(file)); err == nil {
		_ = dir.Sync()
		dir.Close()
	}
	return nil
}

// sweepTempLeftovers removes uniqueTempName staging files a hard-killed
// predecessor stranded in dir (its rename never ran; the per-process unique
// name means nothing ever overwrites them; see tempSweepMaxAge, which also
// age-gates the sweep off any live writer's in-flight staging file).
//
// ownTemp names the caller's OWN staging file, just created in dir: its mtime
// in this very listing is the reference "now" (see staleTempLeftovers, which
// owns that selection). Concurrent asset uploads inside ONE process already
// put several live staging files in a shard, so a skewed reference would
// matter even with a single writer. Best-effort and silent on errors: janitor
// work must never fail or noise up the AssetPut that triggered it.
func sweepTempLeftovers(dir, ownTemp string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, name := range staleTempLeftovers(entries, ownTemp) {
		file := filepath.Join(dir, name)
		if err := os.Remove(file); err == nil {
			slog.Info("removed stale atomic-write leftover", "file", file)
		}
	}
}

// tempLeftover is one uniqueTempName staging file found by a store-wide walk:
// rel is its key-style path under the data dir (assets/<shard>/<name>).
type tempLeftover struct {
	rel, path string
	mod       time.Time
}

// tempLeftovers lists every uniqueTempName staging file under assets/, in
// every shard, of any age. A missing assets/ is empty, and an unreadable
// shard or entry is skipped: the walk is best-effort janitor work, like
// sweepTempLeftovers. Only regular files whose names isTempLeftover accepts
// are listed, so a name that merely contains ".tmp." is never one.
func (s *Store) tempLeftovers() ([]tempLeftover, error) {
	root := filepath.Join(s.dir, "assets")
	shards, err := os.ReadDir(root)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("listing %s: %w", root, err)
	}
	var out []tempLeftover
	for _, sh := range shards {
		if !sh.IsDir() {
			continue
		}
		entries, err := os.ReadDir(filepath.Join(root, sh.Name()))
		if err != nil {
			continue
		}
		for _, e := range entries {
			if !e.Type().IsRegular() || !isTempLeftover(e.Name()) {
				continue
			}
			fi, err := e.Info()
			if err != nil {
				continue
			}
			out = append(out, tempLeftover{
				rel:  "assets/" + sh.Name() + "/" + e.Name(),
				path: filepath.Join(root, sh.Name(), e.Name()),
				mod:  fi.ModTime(),
			})
		}
	}
	return out, nil
}

// SweepTempLeftovers removes the uniqueTempName staging leftovers older than
// tempSweepMaxAge from EVERY shard of assets/ (AssetPut's own sweep only
// visits the shard it writes into, so a leftover in a shard that receives no
// upload would stay forever) and returns the removed and the still-young
// paths (relative, assets/<shard>/<name>). A young one may be a live writer's
// in-flight file in another process and is never touched. now is the caller's
// reference clock, as in staleTemp. Best-effort: a per-file or per-shard error
// is skipped; only an assets/ that cannot be listed (other than missing) is
// returned.
func (s *Store) SweepTempLeftovers(now time.Time) (removed, young []string, err error) {
	ls, err := s.tempLeftovers()
	if err != nil {
		return nil, nil, err
	}
	for _, l := range ls {
		if !staleTemp(l.mod, now) {
			young = append(young, l.rel)
			continue
		}
		if err := os.Remove(l.path); err == nil {
			slog.Info("removed stale atomic-write leftover", "file", l.path)
			removed = append(removed, l.rel)
		}
	}
	return removed, young, nil
}
