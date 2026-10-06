package srrimport

import (
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"syscall"
)

// keyRe is the grammar of every key this package reads (edit 4): the root,
// the config sidecar, and a manifest, data or seen object. It is checked
// before any path join, so no key can climb out of the store root.
var keyRe = regexp.MustCompile(`^(db\.gz|config\.gz|(manifest|data|seen)/[0-9]+\.gz)$`)

// open opens <dir>/<key> read-only (edit 4). The final component is opened
// O_NOFOLLOW|O_NONBLOCK and then fstat'ed, so there is no check-then-open
// window: a symlink at the key fails the open (ELOOP), and a FIFO opens at
// once and is then refused as not regular instead of blocking the open.
// Intermediate directories may be symlinks (an operator may keep data/ on
// another disk). os.OpenFile adds O_CLOEXEC.
func open(dir, key string) (*os.File, error) {
	if !keyRe.MatchString(key) {
		return nil, fmt.Errorf("%q is not an srr store key this importer reads", key)
	}
	f, err := os.OpenFile(filepath.Join(dir, key), os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	st, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, err
	}
	if !st.Mode().IsRegular() {
		f.Close()
		return nil, fmt.Errorf("%s is not a regular file (%v)", key, st.Mode().Type())
	}
	return f, nil
}

// gunzip decompresses a gzip stream into a single byte slice.
// tag:db.go:179-186
func gunzip(r io.Reader) ([]byte, error) {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return nil, err
	}
	defer gz.Close()
	return io.ReadAll(gz)
}

// ReadGz reads and gunzips <dir>/<key>. Every call returns a fresh slice.
// tag:db.go:1030-1041 (readGz), with edit 4
func ReadGz(dir, key string) ([]byte, error) {
	f, err := open(dir, key)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", key, err)
	}
	defer f.Close()
	out, err := gunzip(f)
	if err != nil {
		return nil, fmt.Errorf("decompress %s: %w", key, err)
	}
	return out, nil
}

// ReadGzOptional is ReadGz for an object whose absence is legal (config.gz):
// (nil, nil) when it does not exist. Every other error propagates, gzip damage
// included: a present but corrupt object must never read as absent.
// tag:db.go:192-203 (readGzOptional), with edit 4
func ReadGzOptional(dir, key string) ([]byte, error) {
	f, err := open(dir, key)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", key, err)
	}
	defer f.Close()
	out, err := gunzip(f)
	if err != nil {
		return nil, fmt.Errorf("decompress %s: %w", key, err)
	}
	return out, nil
}
