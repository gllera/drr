package engine

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// FS is the crash seam (design §2): every mutation the engine makes outside
// SQLite, plus every COMMIT, goes through it, so a test can refuse everything
// past the k-th mutation and prove recovery. Names are paths under the data
// dir; the engine builds them (packPath, assetPath) and FS never joins.
type FS interface {
	// Create opens name O_RDWR|O_CREATE|O_TRUNC, mode 0640: a new pack, or a
	// crash's orphan pack emptied for reuse. Counted.
	Create(name string) (File, error)
	// OpenRW opens the existing current pack O_RDWR. Opening mutates nothing:
	// not counted.
	OpenRW(name string) (File, error)
	// Stat returns name's size; absence is an error wrapping fs.ErrNotExist.
	// Not counted.
	Stat(name string) (int64, error)
	// SyncDir fsyncs a directory after a create in it. Counted.
	SyncDir(dir string) error
	// Remove unlinks name; a missing name is not an error. Counted.
	Remove(name string) error
	// Commit is the gate: Store.Write calls it as the last act before each
	// write transaction's COMMIT, and an error rolls the transaction back.
	// Counted.
	Commit() error
}

// File is an open pack. WriteAt, Truncate and Sync are counted; Close is not.
type File interface {
	WriteAt(p []byte, off int64) (int, error)
	Truncate(size int64) error
	Sync() error
	Close() error
}

// osFS is the production FS.
type osFS struct{}

// OSFS returns the production FS, the one a nil Options.FS means. Tests in
// other packages wrap it to count or fail single operations (`drr`'s write
// phase tests, design §2.2).
func OSFS() FS { return osFS{} }

func (osFS) Create(name string) (File, error) {
	return os.OpenFile(name, os.O_RDWR|os.O_CREATE|os.O_TRUNC, 0o640)
}

func (osFS) OpenRW(name string) (File, error) {
	return os.OpenFile(name, os.O_RDWR, 0)
}

func (osFS) Stat(name string) (int64, error) {
	fi, err := os.Stat(name)
	if err != nil {
		return 0, err
	}
	return fi.Size(), nil
}

func (osFS) SyncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	if err := d.Sync(); err != nil {
		_ = d.Close()
		return err
	}
	return d.Close()
}

func (osFS) Remove(name string) error {
	if err := os.Remove(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

func (osFS) Commit() error { return nil }

// assetPath is the ONLY function that joins an asset key onto the data dir.
// It refuses anything AssetKeyRe rejects — drr.db, drr.db-wal, packs/…, `..`,
// absolute paths — so no key read from content or from asset_refs can name a
// file outside assets/ (design §1.4, "asset paths are validated at every
// join").
func assetPath(dir, key string) (string, error) {
	if !AssetKeyRe.MatchString(key) {
		return "", fmt.Errorf("invalid asset key %q", key)
	}
	return filepath.Join(dir, filepath.FromSlash(key)), nil
}

// AssetPath is assetPath for the asset route (step 3's /assets/ handler): dir
// is the data dir the store opened (Store.Dir), never a re-resolved one.
func AssetPath(dir, key string) (string, error) { return assetPath(dir, key) }
