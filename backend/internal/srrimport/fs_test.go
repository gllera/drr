package srrimport

import (
	"bytes"
	"compress/gzip"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func gz(t *testing.T, body string) []byte {
	t.Helper()
	var b bytes.Buffer
	zw := gzip.NewWriter(&b)
	if _, err := zw.Write([]byte(body)); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func writeFile(t *testing.T, path string, body []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, body, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestReadGzReadsTheGrammarOnly(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "db.gz"), gz(t, `{"v":3,"m":1}`))
	writeFile(t, filepath.Join(dir, "x.gz"), gz(t, "outside the grammar"))
	if got, err := ReadGz(dir, RootKey); err != nil || string(got) != `{"v":3,"m":1}` {
		t.Fatalf("ReadGz(db.gz) = %q, %v", got, err)
	}
	for _, key := range []string{"x.gz", "../db.gz", "/db.gz", "data/../db.gz", "data/x.gz", "data/1.gz.tmp", "idx/0.gz",
		"assets/ab/0123456789abcdef.png", "manifest/1", "seen/-1.gz", "data//1.gz", ""} {
		_, err := ReadGz(dir, key)
		if err == nil || !strings.Contains(err.Error(), "is not an srr store key this importer reads") {
			t.Errorf("ReadGz(%q) = %v, want the grammar refusal", key, err)
		}
		if b, err := ReadGzOptional(dir, key); err == nil || b != nil || errors.Is(err, fs.ErrNotExist) {
			t.Errorf("ReadGzOptional(%q) = %q, %v; a refused key must never read as absent", key, b, err)
		}
	}
}

func TestReadGzRefusesWhatIsNotARegularFile(t *testing.T) {
	dir := t.TempDir()
	other := t.TempDir()
	writeFile(t, filepath.Join(other, "real.gz"), gz(t, "x"))
	if err := os.MkdirAll(filepath.Join(dir, "data"), 0o755); err != nil {
		t.Fatal(err)
	}

	// A symlink at the key: O_NOFOLLOW fails the open itself.
	if err := os.Symlink(filepath.Join(other, "real.gz"), filepath.Join(dir, "data", "1.gz")); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadGz(dir, "data/1.gz"); !errors.Is(err, syscall.ELOOP) {
		t.Errorf("symlink at the key: %v, want ELOOP", err)
	}

	// A directory at the key.
	if err := os.Mkdir(filepath.Join(dir, "data", "3.gz"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadGz(dir, "data/3.gz"); err == nil || !strings.Contains(err.Error(), "data/3.gz is not a regular file") {
		t.Errorf("directory at the key: %v", err)
	}

	// A FIFO at the key: O_NONBLOCK opens it at once, fstat refuses it, and
	// nothing waits for a writer that never comes.
	if err := syscall.Mkfifo(filepath.Join(dir, "data", "2.gz"), 0o644); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := ReadGz(dir, "data/2.gz")
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "data/2.gz is not a regular file") {
			t.Errorf("FIFO at the key: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("ReadGz blocked on a FIFO")
	}
}

func TestReadGzFollowsIntermediateSymlinks(t *testing.T) {
	// An operator may keep data/ on another disk: only the final component is
	// opened O_NOFOLLOW.
	dir := t.TempDir()
	elsewhere := t.TempDir()
	writeFile(t, filepath.Join(elsewhere, "4.gz"), gz(t, "line\n"))
	if err := os.Symlink(elsewhere, filepath.Join(dir, "data")); err != nil {
		t.Fatal(err)
	}
	if got, err := ReadGz(dir, "data/4.gz"); err != nil || string(got) != "line\n" {
		t.Errorf("ReadGz through a symlinked data/ = %q, %v", got, err)
	}
}

func TestReadGzOptional(t *testing.T) {
	dir := t.TempDir()
	if b, err := ReadGzOptional(dir, ConfigKey); b != nil || err != nil {
		t.Errorf("absent = %q, %v; want nil, nil", b, err)
	}
	if b, err := ReadGzOptional(dir, "seen/3.gz"); b != nil || err != nil {
		t.Errorf("absent under a missing directory = %q, %v; want nil, nil", b, err)
	}
	if _, err := ReadGz(dir, ConfigKey); !errors.Is(err, fs.ErrNotExist) || !strings.HasPrefix(err.Error(), "read config.gz: ") {
		t.Errorf("ReadGz of an absent key = %v, want a wrapped ErrNotExist", err)
	}
	writeFile(t, filepath.Join(dir, ConfigKey), []byte("not gzip"))
	if b, err := ReadGzOptional(dir, ConfigKey); b != nil || err == nil || !strings.HasPrefix(err.Error(), "decompress config.gz: ") {
		t.Errorf("corrupt = %q, %v; a damaged object must never read as absent", b, err)
	}
	writeFile(t, filepath.Join(dir, ConfigKey), gz(t, `{"v":3,"dd":4}`))
	c, err := ReadConfig(dir)
	if err != nil || c.DedupDays != 4 {
		t.Errorf("ReadConfig = %+v, %v", c, err)
	}
	if err := os.Remove(filepath.Join(dir, ConfigKey)); err != nil {
		t.Fatal(err)
	}
	if c, err := ReadConfig(dir); err != nil || c.Version != 0 {
		t.Errorf("ReadConfig of an absent sidecar = %+v, %v", c, err)
	}
}
