package engine

import (
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// fixedMember is n bytes of the letter c: the pack writer never looks inside a
// member, so tests use plain bytes where the size is what matters.
func fixedMember(c byte, n int) []byte { return bytes.Repeat([]byte{c}, n) }

func newPackDir(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "packs")
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatal(err)
	}
	return dir
}

func readPack(t *testing.T, dir string, pack int64) []byte {
	t.Helper()
	b, err := os.ReadFile(packPath(dir, pack))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestPackRotationAtThreshold(t *testing.T) {
	dir := newPackDir(t)
	w := &packWriter{fs: osFS{}, dir: dir, rotate: 120}
	ms := [][]byte{fixedMember('a', 40), fixedMember('b', 40), fixedMember('c', 40), fixedMember('d', 40), fixedMember('e', 40)}
	places, pack, size, err := w.write(0, 0, ms)
	if err != nil {
		t.Fatal(err)
	}
	// a, b, c end exactly at the threshold (120 is not past it); d rotates.
	want := []Place{{0, 0, 40}, {0, 40, 40}, {0, 80, 40}, {1, 0, 40}, {1, 40, 40}}
	if !slices.Equal(places, want) {
		t.Fatalf("places = %v, want %v", places, want)
	}
	if pack != 1 || size != 80 {
		t.Fatalf("(pack, size) = (%d, %d), want (1, 80)", pack, size)
	}
	if got := readPack(t, dir, 0); !bytes.Equal(got, slices.Concat(ms[0], ms[1], ms[2])) {
		t.Errorf("pack 0 = %q", got)
	}
	if got := readPack(t, dir, 1); !bytes.Equal(got, slices.Concat(ms[3], ms[4])) {
		t.Errorf("pack 1 = %q", got)
	}
}

func TestPackOversizeMemberGoesAlone(t *testing.T) {
	dir := newPackDir(t)
	w := &packWriter{fs: osFS{}, dir: dir, rotate: 100}
	if _, _, _, err := w.write(0, 0, [][]byte{fixedMember('a', 30)}); err != nil {
		t.Fatal(err)
	}
	big, small := fixedMember('B', 150), fixedMember('s', 10)
	places, pack, size, err := w.write(0, 30, [][]byte{big, small})
	if err != nil {
		t.Fatal(err)
	}
	want := []Place{{1, 0, 150}, {2, 0, 10}}
	if !slices.Equal(places, want) || pack != 2 || size != 10 {
		t.Fatalf("places %v (pack %d, size %d), want %v (2, 10)", places, pack, size, want)
	}
	if got := readPack(t, dir, 0); !bytes.Equal(got, fixedMember('a', 30)) {
		t.Errorf("outgoing pack 0 = %d bytes, want exactly its last member's end (30)", len(got))
	}
	if got := readPack(t, dir, 1); !bytes.Equal(got, big) {
		t.Errorf("pack 1 holds %d bytes, want the oversize member alone", len(got))
	}

	// On a fresh series the oversize member is written at offset 0 of pack 0:
	// it is alone there, and the next member rotates.
	dir2 := newPackDir(t)
	w2 := &packWriter{fs: osFS{}, dir: dir2, rotate: 100}
	places, pack, size, err = w2.write(0, 0, [][]byte{big, small})
	if err != nil {
		t.Fatal(err)
	}
	if want := []Place{{0, 0, 150}, {1, 0, 10}}; !slices.Equal(places, want) || pack != 1 || size != 10 {
		t.Fatalf("fresh series: places %v (pack %d, size %d), want %v (1, 10)", places, pack, size, want)
	}
}

// A new writer (a reopened store) continues exactly at the committed size.
func TestPackContinuesAtCommittedSize(t *testing.T) {
	dir := newPackDir(t)
	m0, m1, m2 := fixedMember('x', 7), fixedMember('y', 9), fixedMember('z', 11)
	if _, _, _, err := (&packWriter{fs: osFS{}, dir: dir, rotate: RotateSize}).write(0, 0, [][]byte{m0, m1}); err != nil {
		t.Fatal(err)
	}
	places, pack, size, err := (&packWriter{fs: osFS{}, dir: dir, rotate: RotateSize}).write(0, 16, [][]byte{m2})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(places, []Place{{0, 16, 11}}) || pack != 0 || size != 27 {
		t.Fatalf("places %v (pack %d, size %d)", places, pack, size)
	}
	if got := readPack(t, dir, 0); !bytes.Equal(got, slices.Concat(m0, m1, m2)) {
		t.Errorf("pack 0 = %q", got)
	}
}

// Bytes past the committed size are crash residue: the next append
// overwrites them and trims the pack to its new end (spec §3.3).
func TestPackTrimsResiduePastCommittedSize(t *testing.T) {
	for _, residue := range []int{3, 500} { // shorter and longer than the next member
		t.Run(fmt.Sprint(residue), func(t *testing.T) {
			dir := newPackDir(t)
			w := &packWriter{fs: osFS{}, dir: dir, rotate: RotateSize}
			m0, m1 := fixedMember('a', 20), fixedMember('b', 30)
			if _, _, _, err := w.write(0, 0, [][]byte{m0}); err != nil {
				t.Fatal(err)
			}
			f, err := os.OpenFile(packPath(dir, 0), os.O_WRONLY|os.O_APPEND, 0)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := f.Write(fixedMember('#', residue)); err != nil {
				t.Fatal(err)
			}
			f.Close()
			if _, _, size, err := w.write(0, 20, [][]byte{m1}); err != nil || size != 50 {
				t.Fatalf("write = size %d, %v; want 50", size, err)
			}
			if got := readPack(t, dir, 0); !bytes.Equal(got, slices.Concat(m0, m1)) {
				t.Errorf("pack 0 = %q, want exactly the two members", got)
			}
		})
	}
}

// A committed size of 0 re-creates the pack with O_TRUNC: residue of a crashed
// first append (or a rotation's orphan) is emptied, not appended to.
func TestPackZeroSizeCreatesWithTruncOverResidue(t *testing.T) {
	dir := newPackDir(t)
	if err := os.WriteFile(packPath(dir, 0), fixedMember('#', 64), 0o640); err != nil {
		t.Fatal(err)
	}
	m := fixedMember('m', 10)
	if _, _, _, err := (&packWriter{fs: osFS{}, dir: dir, rotate: RotateSize}).write(0, 0, [][]byte{m}); err != nil {
		t.Fatal(err)
	}
	if got := readPack(t, dir, 0); !bytes.Equal(got, m) {
		t.Errorf("pack 0 = %q, want only the new member", got)
	}
}

func TestPackMissingCurrentPackIsAnError(t *testing.T) {
	dir := newPackDir(t)
	_, _, _, err := (&packWriter{fs: osFS{}, dir: dir, rotate: RotateSize}).write(3, 100, [][]byte{fixedMember('m', 5)})
	if !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("write to a missing current pack = %v, want fs.ErrNotExist", err)
	}
}

// recordFS logs every FS and File call, in order.
type recordFS struct {
	inner FS
	log   []string
}

type recordFile struct {
	inner File
	name  string
	r     *recordFS
}

func (r *recordFS) Create(name string) (File, error) {
	r.log = append(r.log, "create "+filepath.Base(name))
	f, err := r.inner.Create(name)
	if err != nil {
		return nil, err
	}
	return &recordFile{inner: f, name: filepath.Base(name), r: r}, nil
}

func (r *recordFS) OpenRW(name string) (File, error) {
	r.log = append(r.log, "openrw "+filepath.Base(name))
	f, err := r.inner.OpenRW(name)
	if err != nil {
		return nil, err
	}
	return &recordFile{inner: f, name: filepath.Base(name), r: r}, nil
}

func (r *recordFS) Stat(name string) (int64, error) { return r.inner.Stat(name) }

func (r *recordFS) SyncDir(dir string) error {
	r.log = append(r.log, "syncdir "+filepath.Base(dir))
	return r.inner.SyncDir(dir)
}

func (r *recordFS) Remove(name string) error {
	r.log = append(r.log, "remove "+filepath.Base(name))
	return r.inner.Remove(name)
}

func (r *recordFS) Commit() error {
	r.log = append(r.log, "commit")
	return r.inner.Commit()
}

func (f *recordFile) WriteAt(p []byte, off int64) (int, error) {
	f.r.log = append(f.r.log, fmt.Sprintf("writeat %s %d+%d", f.name, off, len(p)))
	return f.inner.WriteAt(p, off)
}

func (f *recordFile) Truncate(size int64) error {
	f.r.log = append(f.r.log, fmt.Sprintf("truncate %s %d", f.name, size))
	return f.inner.Truncate(size)
}

func (f *recordFile) Sync() error {
	f.r.log = append(f.r.log, "sync "+f.name)
	return f.inner.Sync()
}

func (f *recordFile) Close() error {
	f.r.log = append(f.r.log, "close "+f.name)
	return f.inner.Close()
}

// The mutation order is spec §3.3 step 3 / design §1.5: pwrite at the
// committed size, ftruncate the outgoing pack at a rotation, create the next,
// ftruncate the last pack to its end, fsync every pack written, then fsync
// packs/ iff a file was created.
func TestPackMutationOrder(t *testing.T) {
	dir := newPackDir(t)
	rec := &recordFS{inner: osFS{}}
	w := &packWriter{fs: rec, dir: dir, rotate: 100}
	if _, _, _, err := w.write(0, 0, [][]byte{fixedMember('a', 60)}); err != nil {
		t.Fatal(err)
	}
	want := []string{"create 0.gz", "writeat 0.gz 0+60", "truncate 0.gz 60", "sync 0.gz", "syncdir packs", "close 0.gz"}
	if !slices.Equal(rec.log, want) {
		t.Fatalf("first append:\n got %q\nwant %q", rec.log, want)
	}

	rec.log = nil
	if _, _, _, err := w.write(0, 60, [][]byte{fixedMember('b', 30)}); err != nil {
		t.Fatal(err)
	}
	want = []string{"openrw 0.gz", "writeat 0.gz 60+30", "truncate 0.gz 90", "sync 0.gz", "close 0.gz"}
	if !slices.Equal(rec.log, want) {
		t.Fatalf("append without a create (no directory fsync):\n got %q\nwant %q", rec.log, want)
	}

	rec.log = nil
	if _, _, _, err := w.write(0, 90, [][]byte{fixedMember('c', 5), fixedMember('d', 50)}); err != nil {
		t.Fatal(err)
	}
	want = []string{
		"openrw 0.gz", "writeat 0.gz 90+5",
		"truncate 0.gz 95", "create 1.gz", "writeat 1.gz 0+50",
		"truncate 1.gz 50", "sync 0.gz", "sync 1.gz", "syncdir packs",
		"close 0.gz", "close 1.gz",
	}
	if !slices.Equal(rec.log, want) {
		t.Fatalf("append with a rotation:\n got %q\nwant %q", rec.log, want)
	}
}

func gzipped(t *testing.T, s string) []byte {
	t.Helper()
	var b bytes.Buffer
	zw := gzip.NewWriter(&b)
	if _, err := zw.Write([]byte(s)); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestReadMemberAndISize(t *testing.T) {
	dir := newPackDir(t)
	m0, m1 := gzipped(t, "first member"), gzipped(t, strings.Repeat("second ", 50))
	places, _, _, err := (&packWriter{fs: osFS{}, dir: dir, rotate: RotateSize}).write(0, 0, [][]byte{m0, m1})
	if err != nil {
		t.Fatal(err)
	}
	got, err := readMember(dir, places[1].Pack, places[1].Off, places[1].Len)
	if err != nil || !bytes.Equal(got, m1) {
		t.Fatalf("readMember = %d bytes, %v; want member 1", len(got), err)
	}
	if n, err := memberISize(got); err != nil || n != int64(len(strings.Repeat("second ", 50))) {
		t.Errorf("memberISize = %d, %v; want %d", n, err, len(strings.Repeat("second ", 50)))
	}
	if _, err := readMember(dir, 0, places[1].Off, places[1].Len+1); err == nil {
		t.Error("readMember past the end of the pack succeeded")
	}
	if _, err := readMember(dir, 7, 0, 10); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("readMember of a missing pack = %v, want fs.ErrNotExist", err)
	}
	if _, err := memberISize([]byte{1, 2, 3}); err == nil {
		t.Error("memberISize of 3 bytes succeeded")
	}
}

func TestAssetPathRefusesNonKeys(t *testing.T) {
	dir := t.TempDir()
	for _, key := range []string{
		"drr.db", "drr.db-wal", "packs/0.gz", "../x", "/etc/passwd",
		"assets/zz/0123456789abcdef.webp", "assets/../drr.db", "assets/aa/0123456789abcdef/../../../drr.db", "",
	} {
		if p, err := assetPath(dir, key); err == nil {
			t.Errorf("assetPath(%q) = %q, want a refusal", key, p)
		}
	}
	p, err := assetPath(dir, "assets/aa/0123456789abcdef.webp")
	if err != nil || p != filepath.Join(dir, "assets", "aa", "0123456789abcdef.webp") {
		t.Errorf("assetPath(valid key) = %q, %v", p, err)
	}
}
