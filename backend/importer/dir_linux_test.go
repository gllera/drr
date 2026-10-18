package importer

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

// fakeBuild stands in for the real build (4b.4 wires that): it asserts
// .import is empty when handed over (the RENAME_NOREPLACE probe cleaned up),
// then writes a drr.db and an asset the way engine.Open and the build would,
// and returns a no-op closer.
func fakeBuild(t *testing.T) func(string) (func() error, error) {
	t.Helper()
	return func(imp string) (func() error, error) {
		if entries, err := os.ReadDir(imp); err != nil || len(entries) != 0 {
			t.Errorf(".import at build start: %v, %v (want empty)", entries, err)
		}
		writeFile(t, filepath.Join(imp, dbName), "not really sqlite")
		writeFile(t, filepath.Join(imp, assetsName, "ab", "abcdef0123456789.png"), "png")
		return func() error { return nil }, nil
	}
}

func writeFile(t *testing.T, p, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o640); err != nil {
		t.Fatal(err)
	}
}

func runFake(t *testing.T, dir, from string, hook func(string) error) error {
	t.Helper()
	_, err := runProtocol(dir, from, protocol{build: fakeBuild(t), publishHook: hook})
	return err
}

// shape lists <dir>'s top level, a trailing "/" on directories, sorted.
func shape(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		n := e.Name()
		if e.IsDir() {
			n += "/"
		}
		out = append(out, n)
	}
	return out
}

func wantShape(t *testing.T, dir string, want ...string) {
	t.Helper()
	slices.Sort(want)
	if got := shape(t, dir); !slices.Equal(got, want) {
		t.Fatalf("%s holds %v, want %v", dir, got, want)
	}
}

func wantRefusal(t *testing.T, err error, substr string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), substr) {
		t.Fatalf("err = %v, want a refusal containing %q", err, substr)
	}
	if errors.Is(err, os.ErrExist) {
		t.Fatalf("refusal %v wraps os.ErrExist (exit 3 is the lock's alone)", err)
	}
}

func TestProtocolPublishesIntoAnEmptyDir(t *testing.T) {
	dir, from := t.TempDir(), t.TempDir()
	if err := runFake(t, dir, from, nil); err != nil {
		t.Fatal(err)
	}
	wantShape(t, dir, "assets/", dbName)
	wantShape(t, filepath.Join(dir, assetsName), "ab/")
}

func TestProtocolRefusesAMissingDirAndCreatesNothing(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing")
	for _, c := range []struct {
		name, dir, from, want, notWant string
	}{
		{"-o missing", missing, t.TempDir(), "-o " + missing + " does not exist: create it first", ""},
		{"--from missing", t.TempDir(), missing, "--from " + missing + " does not exist: it is not an srr store directory", "create it first"},
		{"-o empty", "", t.TempDir(), "-o is empty", ""},
		{"--from empty", t.TempDir(), "", "--from is empty", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			err := runFake(t, c.dir, c.from, nil)
			wantRefusal(t, err, c.want)
			if c.notWant != "" && strings.Contains(err.Error(), c.notWant) {
				t.Fatalf("err = %v: a missing source is not something to create", err)
			}
			if _, serr := os.Stat(missing); !errors.Is(serr, os.ErrNotExist) {
				t.Fatalf("%s exists after the refusal: %v", missing, serr)
			}
			// An empty path must not resolve to the working directory.
			if _, serr := os.Stat(importDirName); !errors.Is(serr, os.ErrNotExist) {
				t.Fatalf("the refusal created %s in the working directory: %v", importDirName, serr)
			}
		})
	}
}

func TestProtocolRefusesAStore(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, dbName), "x")
	wantRefusal(t, runFake(t, dir, t.TempDir(), nil), "already holds a drr store")
	if err := os.Mkdir(filepath.Join(dir, importDirName), 0o750); err != nil {
		t.Fatal(err)
	}
	err := runFake(t, dir, t.TempDir(), nil)
	wantRefusal(t, err, "is a completed import: rmdir "+filepath.Join(dir, importDirName))
	wantShape(t, dir, ".import/", dbName)
}

func TestProtocolRefusesForeignEntriesAndKeepsThem(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "notes.txt"), "mine")
	wantRefusal(t, runFake(t, dir, t.TempDir(), nil), "did not create: notes.txt")
	wantShape(t, dir, "notes.txt")
}

func TestProtocolRefusesABareAssetsDir(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, assetsName, "keep"), "data")
	wantRefusal(t, runFake(t, dir, t.TempDir(), nil), "assets/ is not a leftover of drr import srr (no .import/ beside it)")
	wantShape(t, dir, "assets/")
	wantShape(t, filepath.Join(dir, assetsName), "keep")
}

// A packs/ directory is no import's leftover (D74, the storage-collapse spec
// §2.6): the build never creates one, so even beside .import/ it is a foreign
// entry, refused and kept.
func TestProtocolRefusesAPacksDirEvenBesideImport(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, importDirName, "stale"), "old run")
	writeFile(t, filepath.Join(dir, "packs", "0.gz"), "data")
	wantRefusal(t, runFake(t, dir, t.TempDir(), nil), "did not create: packs")
	wantShape(t, dir, ".import/", "packs/")
	wantShape(t, filepath.Join(dir, "packs"), "0.gz")
}

func TestProtocolRefusesAnAllowlistedNameThatIsNotADirectory(t *testing.T) {
	t.Run("file", func(t *testing.T) {
		dir := t.TempDir()
		writeFile(t, filepath.Join(dir, importDirName), "a file")
		wantRefusal(t, runFake(t, dir, t.TempDir(), nil), ".import is not a directory")
	})
	t.Run("symlink", func(t *testing.T) {
		dir, elsewhere := t.TempDir(), t.TempDir()
		if err := os.Mkdir(filepath.Join(dir, importDirName), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(elsewhere, filepath.Join(dir, assetsName)); err != nil {
			t.Fatal(err)
		}
		wantRefusal(t, runFake(t, dir, t.TempDir(), nil), "assets is not a directory")
		if _, err := os.Stat(elsewhere); err != nil {
			t.Fatalf("the symlink's target is gone: %v", err)
		}
	})
}

func TestProtocolRefusesOverlap(t *testing.T) {
	base := t.TempDir()
	inner := filepath.Join(base, "inner")
	if err := os.Mkdir(inner, 0o750); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(base, link); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ name, dir, from string }{
		{"equal", base, base},
		{"from inside dir", base, inner},
		{"dir inside from", inner, base},
		{"equal through a symlink", base, link},
		{"dir inside from through a symlink", inner, link},
	} {
		t.Run(c.name, func(t *testing.T) {
			wantRefusal(t, runFake(t, c.dir, c.from, nil), "overlap")
		})
	}
}

func TestProtocolClearsEveryAllowedLeftoverShape(t *testing.T) {
	for _, set := range [][]string{
		{importDirName},
		{importDirName, assetsName},
	} {
		t.Run(strings.Join(set, "+"), func(t *testing.T) {
			dir := t.TempDir()
			for _, n := range set {
				writeFile(t, filepath.Join(dir, n, "stale"), "old run")
			}
			if err := runFake(t, dir, t.TempDir(), nil); err != nil {
				t.Fatal(err)
			}
			wantShape(t, dir, "assets/", dbName)
			if _, err := os.Stat(filepath.Join(dir, assetsName, "stale")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("assets/stale survived the clear: %v", err)
			}
		})
	}
}

func TestProtocolClearsImportLastAndACrashInsideTheClearConverges(t *testing.T) {
	dir := t.TempDir()
	for _, n := range []string{importDirName, assetsName} {
		writeFile(t, filepath.Join(dir, n, "stale"), "old run")
	}
	var order []string
	removeAll = func(p string) error {
		order = append(order, filepath.Base(p))
		if filepath.Base(p) == assetsName {
			// What RemoveAll returns when something refills the directory
			// meanwhile: ENOTEMPTY satisfies os.ErrExist, which only the lock
			// may claim (IMP-o), so the clear must flatten it.
			return &os.PathError{Op: "unlinkat", Path: p, Err: unix.ENOTEMPTY}
		}
		return os.RemoveAll(p)
	}
	t.Cleanup(func() { removeAll = os.RemoveAll })
	if err := runFake(t, dir, t.TempDir(), nil); err == nil || errors.Is(err, os.ErrExist) ||
		!strings.Contains(err.Error(), "clear a failed import's") {
		t.Fatalf("the crashed clear: err = %v, want a clear failure that is not os.ErrExist (exit 3 is the lock's alone)", err)
	}
	if want := []string{assetsName}; !slices.Equal(order, want) {
		t.Fatalf("clear order %v, want %v first (.import last)", order, want)
	}
	wantShape(t, dir, ".import/", "assets/")
	removeAll = os.RemoveAll
	if err := runFake(t, dir, t.TempDir(), nil); err != nil {
		t.Fatalf("the run after a crash inside the clear: %v", err)
	}
	wantShape(t, dir, "assets/", dbName)
}

func TestProtocolLockBusyWrapsErrExistAndReleases(t *testing.T) {
	dir := t.TempDir()
	fd, err := unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	err = runFake(t, dir, t.TempDir(), nil)
	if !errors.Is(err, os.ErrExist) || !strings.Contains(err.Error(), "another drr import srr is running") {
		t.Fatalf("err = %v, want busy wrapping os.ErrExist", err)
	}
	wantShape(t, dir)
	_ = unix.Close(fd)
	if err := runFake(t, dir, t.TempDir(), nil); err != nil {
		t.Fatalf("after the holder released the lock: %v", err)
	}
}

func TestProtocolPublishConflictIsNotErrExist(t *testing.T) {
	for _, name := range []string{assetsName, dbName} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			build := fakeBuild(t)
			_, err := runProtocol(dir, t.TempDir(), protocol{build: func(imp string) (func() error, error) {
				closer, err := build(imp)
				writeFile(t, filepath.Join(dir, name), "created meanwhile") // e.g. drr serve on <dir> (D10)
				return closer, err
			}})
			if err == nil || !strings.Contains(err.Error(), "publish "+name) {
				t.Fatalf("err = %v, want a publish conflict on %s", err, name)
			}
			if errors.Is(err, os.ErrExist) {
				t.Fatalf("publish conflict %v satisfies os.ErrExist: it would exit 3", err)
			}
		})
	}
}

func TestProtocolCrashTable(t *testing.T) {
	inj := errors.New("injected crash")
	for _, c := range []struct {
		after string
		shape []string
		rerun string // "" = the re-run publishes; else its refusal
	}{
		{hookClosed, []string{".import/"}, ""},
		{hookWALChecked, []string{".import/"}, ""},
		{hookSynced, []string{".import/"}, ""},
		{hookIdentity, []string{".import/"}, ""},
		{hookAssetsMoved, []string{".import/", "assets/"}, ""},
		{hookDirSynced, []string{".import/", "assets/"}, ""},
		{hookDBMoved, []string{".import/", "assets/", dbName}, "is a completed import"},
		{hookDone, []string{"assets/", dbName}, "already holds a drr store"},
	} {
		t.Run(c.after, func(t *testing.T) {
			dir := t.TempDir()
			err := runFake(t, dir, t.TempDir(), func(label string) error {
				if label == c.after {
					return inj
				}
				return nil
			})
			if !errors.Is(err, inj) {
				t.Fatalf("err = %v, want the injected crash", err)
			}
			wantShape(t, dir, c.shape...)
			err = runFake(t, dir, t.TempDir(), nil)
			if c.rerun == "" {
				if err != nil {
					t.Fatalf("re-run: %v", err)
				}
				wantShape(t, dir, "assets/", dbName)
				return
			}
			wantRefusal(t, err, c.rerun)
			wantShape(t, dir, c.shape...)
		})
	}
}

func TestProtocolPlantedWALFailsThePublish(t *testing.T) {
	dir := t.TempDir()
	err := runFake(t, dir, t.TempDir(), func(label string) error {
		if label == hookClosed {
			writeFile(t, filepath.Join(dir, importDirName, dbName+"-wal"), "committed frames")
		}
		return nil
	})
	if err == nil || !strings.Contains(err.Error(), "drr.db-wal remains") {
		t.Fatalf("err = %v, want the WAL refusal", err)
	}
	wantShape(t, dir, ".import/")
	wantShape(t, filepath.Join(dir, importDirName), "assets/", dbName, dbName+"-wal")
}

func TestProtocolBuildFailureLeavesImportAndNamesIt(t *testing.T) {
	dir := t.TempDir()
	closed := false
	_, err := runProtocol(dir, t.TempDir(), protocol{build: func(imp string) (func() error, error) {
		writeFile(t, filepath.Join(imp, dbName), "half")
		return func() error { closed = true; return nil }, errors.New("build failed")
	}})
	if err == nil || !strings.Contains(err.Error(), "the failed import is left in "+filepath.Join(dir, importDirName)) {
		t.Fatalf("err = %v, want the left-for-inspection note", err)
	}
	if !closed {
		t.Fatal("the store's closer was not called after a failed build")
	}
	wantShape(t, dir, ".import/")
}

func TestProtocolPreflightRefusalTouchesNothing(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, importDirName, "stale"), "old run")
	_, err := runProtocol(dir, t.TempDir(), protocol{
		preflight: func() error { return errors.New("pre-flight refusal") },
		build:     fakeBuild(t),
	})
	wantRefusal(t, err, "pre-flight refusal")
	wantShape(t, filepath.Join(dir, importDirName), "stale")
}

func TestProtocolIdentityCheckRefusesAReplacedImportDir(t *testing.T) {
	dir := t.TempDir()
	err := runFake(t, dir, t.TempDir(), func(label string) error {
		if label != hookSynced {
			return nil
		}
		if err := os.Rename(filepath.Join(dir, importDirName), filepath.Join(dir, "moved")); err != nil {
			return err
		}
		return os.Mkdir(filepath.Join(dir, importDirName), 0o750)
	})
	if err == nil || !strings.Contains(err.Error(), "was replaced during the import") {
		t.Fatalf("err = %v, want the identity refusal", err)
	}
	wantShape(t, dir, ".import/", "moved/")
	wantShape(t, filepath.Join(dir, importDirName))
}

func TestSysErrClassifiesExistAsAConflict(t *testing.T) {
	for _, c := range []struct {
		cause                 error
		exist, notExist, perm bool
	}{
		{unix.EEXIST, false, false, false},
		{unix.ENOTEMPTY, false, false, false},
		{unix.ENOENT, false, true, false},
		{unix.EACCES, false, false, true},
	} {
		err := sysErr("op", c.cause)
		if errors.Is(err, os.ErrExist) != c.exist || errors.Is(err, os.ErrNotExist) != c.notExist || errors.Is(err, os.ErrPermission) != c.perm {
			t.Errorf("sysErr(%v) = %v: ErrExist %v ErrNotExist %v ErrPermission %v", c.cause, err,
				errors.Is(err, os.ErrExist), errors.Is(err, os.ErrNotExist), errors.Is(err, os.ErrPermission))
		}
	}
	if sysErr("op", nil) != nil {
		t.Error("sysErr(nil) is not nil")
	}
}
