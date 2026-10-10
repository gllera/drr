package store

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
)

// Local is the asset store over a data dir on the local filesystem.
type Local struct {
	path string
}

// Open opens the data dir at dir, which must exist and be a directory. dir is
// a path, used verbatim (never parsed as a URL), so the asset store and the
// engine always open the same directory.
func Open(dir string) (Backend, error) {
	info, err := os.Stat(dir)
	if err != nil {
		return nil, fmt.Errorf("checking path %s: %w", dir, err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("path %s is not a directory", dir)
	}
	return &Local{path: dir}, nil
}

func (d *Local) localPath(op, key string) string {
	full := filepath.Join(d.path, key)
	slog.Debug("asset store "+op, "path", full)
	return full
}

func (d *Local) Get(_ context.Context, key string) (io.ReadCloser, error) {
	file := d.localPath("read", key)
	f, err := os.Open(file)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, errMissing("opening file", file)
	}
	if err != nil {
		return nil, fmt.Errorf("opening file %s: %w", file, err)
	}
	return f, nil
}

func (d *Local) ensureDir(file string) error {
	if dir := filepath.Dir(file); dir != d.path {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return fmt.Errorf("creating directory %s: %w", dir, err)
		}
	}
	return nil
}

func (d *Local) AtomicPut(_ context.Context, key string, r io.Reader) error {
	file := d.localPath("atomic write", key)
	if err := d.ensureDir(file); err != nil {
		return err
	}
	tmpFile := uniqueTempName(file)

	fs, err := os.OpenFile(tmpFile, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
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
	if _, err := io.Copy(fs, r); err != nil {
		fs.Close()
		_ = os.Remove(tmpFile)
		return fmt.Errorf("writing file %s: %w", tmpFile, err)
	}

	// fsync the bytes before the rename so a crash or power loss can't publish
	// a truncated or zero-length file under the real key: an asset key is
	// content-addressed and served as immutable.
	if err := fs.Sync(); err != nil {
		fs.Close()
		_ = os.Remove(tmpFile)
		return fmt.Errorf("syncing file %s: %w", tmpFile, err)
	}
	if err := fs.Close(); err != nil {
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
// work must never fail or noise up the AtomicPut that triggered it.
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

// Stat returns the file's size. A missing key is an error wrapping
// fs.ErrNotExist per the Backend contract; a nil error therefore PROVES the
// file exists, zero-byte included.
func (d *Local) Stat(_ context.Context, key string) (int64, error) {
	file := d.localPath("stat", key)
	fi, err := os.Stat(file)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, errMissing("stat file", file)
	}
	if err != nil {
		return 0, fmt.Errorf("stat file %s: %w", file, err)
	}
	return fi.Size(), nil
}

func (d *Local) Close() error {
	return nil
}
