package engine

import (
	"bufio"
	"bytes"
	"context"
	"database/sql"
	"errors"
	"io/fs"
	"os"
	osexec "os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// openDBT opens dir's database; a dir with no drr.db is created with Mode
// Migrate, the only mode that creates one (D101).
func openDBT(t *testing.T, dir string, mode Mode) *sqlDB {
	t.Helper()
	if _, err := os.Stat(filepath.Join(dir, FileName)); err != nil {
		mode = Migrate
	}
	d, err := openDB(context.Background(), dir, mode)
	if err != nil {
		t.Fatalf("openDB: %v", err)
	}
	t.Cleanup(func() { _ = d.Close() })
	return d
}

func pragma(t *testing.T, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, name string) string {
	t.Helper()
	var v string
	if err := q.QueryRowContext(context.Background(), "PRAGMA "+name).Scan(&v); err != nil {
		t.Fatalf("PRAGMA %s: %v", name, err)
	}
	return v
}

// Spec §2.3: every connection, read and write pool alike, carries the five
// pragmas; read connections are query_only.
func TestOpenAppliesPragmas(t *testing.T) {
	d := openDBT(t, t.TempDir(), Existing)
	want := map[string]string{
		"journal_mode": "wal", "busy_timeout": "15000", "synchronous": "2",
		"foreign_keys": "1", "journal_size_limit": "16777216",
	}
	ctx := context.Background()
	err := d.Write(ctx, func(tx *sql.Tx) error {
		for k, v := range want {
			if got := pragma(t, tx, k); got != v {
				t.Errorf("write pool %s = %s, want %s", k, got, v)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	err = d.Read(ctx, func(tx *sql.Tx) error {
		for k, v := range want {
			if got := pragma(t, tx, k); got != v {
				t.Errorf("read pool %s = %s, want %s", k, got, v)
			}
		}
		if got := pragma(t, tx, "query_only"); got != "1" {
			t.Errorf("read pool query_only = %s, want 1", got)
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO settings(key, value) VALUES ('x', 1)"); err == nil {
			t.Error("a read transaction could write")
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestOpenCreatesDirAndDatabase(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "a", "b")
	d := openDBT(t, dir, Existing)
	if d.Path() != filepath.Join(dir, FileName) {
		t.Errorf("Path = %q", d.Path())
	}
	if _, err := os.Stat(d.Path()); err != nil {
		t.Fatal(err)
	}
}

// The path is spliced into a file: URI, where '?' and '#' end the path and
// %HH is decoded: data dir "x%41" would create and migrate "xA"'s drr.db.
// Open must refuse such a path up front, before SQLite creates anything.
func TestOpenRejectsDSNMetacharacters(t *testing.T) {
	for _, tc := range []struct{ name, decoy string }{
		{"a?b", ""}, {"a#b", ""}, {"a%41b", "aAb"}, // decoy: the existing dir SQLite would open instead
	} {
		parent := t.TempDir()
		if tc.decoy != "" {
			if err := os.Mkdir(filepath.Join(parent, tc.decoy), 0o750); err != nil {
				t.Fatal(err)
			}
		}
		dir := filepath.Join(parent, tc.name)
		_, err := openDB(context.Background(), dir, Existing)
		if err == nil || !strings.Contains(err.Error(), "not allowed") {
			t.Errorf("Open(%q) = %v, want the metacharacter refusal", dir, err)
		}
		ents, rerr := os.ReadDir(parent)
		if rerr != nil {
			t.Fatal(rerr)
		}
		for _, e := range ents {
			if e.Name() != tc.name && e.Name() != tc.decoy {
				t.Errorf("Open(%q) left %q beside the requested dir", dir, e.Name())
			}
		}
		if tc.decoy != "" {
			if ents, _ := os.ReadDir(filepath.Join(parent, tc.decoy)); len(ents) != 0 {
				t.Errorf("Open(%q) wrote into %q", dir, tc.decoy)
			}
		}
	}
}

// Spec §3.4 (a refused file is never migrated or overwritten): a SQLite file
// drr did not create is refused without being touched — in particular the
// pools' journal_mode=WAL pragma, a persistent change, must never reach it.
func TestOpenLeavesForeignFileUntouched(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	path := filepath.Join(dir, FileName)
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, "CREATE TABLE other(x)"); err != nil {
		t.Fatal(err)
	}
	if got := pragma(t, db, "journal_mode"); got != "delete" {
		t.Fatalf("fixture journal_mode = %s, want delete", got)
	}
	_ = db.Close()
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []Mode{Existing, Migrate} {
		if _, err := openDB(ctx, dir, mode); !errors.Is(err, ErrNotDrr) {
			t.Fatalf("Open(mode %d) on a foreign database = %v, want ErrNotDrr", mode, err)
		}
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Error("a refused Open changed the foreign file's bytes")
	}
	db, err = sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
	if got := pragma(t, db, "journal_mode"); got != "delete" {
		t.Errorf("foreign file's journal_mode after a refused Open = %s, want delete", got)
	}
}

func TestFTS5ProbeSucceeds(t *testing.T) {
	d := openDBT(t, t.TempDir(), Existing)
	if err := checkFTS5(context.Background(), d.write); err != nil {
		t.Fatalf("checkFTS5: %v", err)
	}
}

func TestReadSeesCommittedWriteAndRunsDuringAWrite(t *testing.T) {
	d := openDBT(t, t.TempDir(), Existing)
	ctx := context.Background()
	if err := d.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "INSERT INTO settings(key, value) VALUES ('probe', 'one')")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	inWrite, release := make(chan struct{}), make(chan struct{})
	go func() {
		_ = d.Write(ctx, func(tx *sql.Tx) error {
			if _, err := tx.ExecContext(ctx, "UPDATE settings SET value='two' WHERE key='probe'"); err != nil {
				return err
			}
			close(inWrite)
			<-release
			return nil
		})
	}()
	<-inWrite
	var v string
	if err := d.Read(ctx, func(tx *sql.Tx) error {
		return tx.QueryRowContext(ctx, "SELECT value FROM settings WHERE key='probe'").Scan(&v)
	}); err != nil {
		t.Fatal(err)
	}
	close(release)
	if v != "one" {
		t.Errorf("read during an open write saw %q, want the committed %q", v, "one")
	}
}

func TestWriteRollsBackOnError(t *testing.T) {
	d := openDBT(t, t.TempDir(), Existing)
	ctx := context.Background()
	boom := errors.New("boom")
	err := d.Write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "INSERT INTO settings(key, value) VALUES ('gone', 1)"); err != nil {
			return err
		}
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("Write = %v, want boom", err)
	}
	var n int
	_ = d.Read(ctx, func(tx *sql.Tx) error {
		return tx.QueryRowContext(ctx, "SELECT count(*) FROM settings WHERE key='gone'").Scan(&n)
	})
	if n != 0 {
		t.Error("a failed Write committed")
	}
}

// D7: this process's one write connection staying taken past acquireTimeout
// is contention, not a hang.
func TestWriteAcquireTimeoutIsBusy(t *testing.T) {
	old := acquireTimeout
	acquireTimeout = 50 * time.Millisecond
	t.Cleanup(func() { acquireTimeout = old })
	d := openDBT(t, t.TempDir(), Existing)
	ctx := context.Background()
	held, release := make(chan struct{}), make(chan struct{})
	go func() {
		_ = d.Write(ctx, func(*sql.Tx) error { close(held); <-release; return nil })
	}()
	<-held
	err := d.Write(ctx, func(*sql.Tx) error { return nil })
	close(release)
	if !errors.Is(err, ErrBusy) || !errors.Is(err, os.ErrExist) {
		t.Fatalf("second Write = %v, want ErrBusy wrapping os.ErrExist", err)
	}
}

// Spec §2.3: the request context's deadline expiring while Write waits for
// the write connection is contention (409 / exit 3), like acquireTimeout; a
// cancelled context is not, and passes through.
func TestWriteParentDeadlineIsBusyCancelIsNot(t *testing.T) {
	t.Parallel()
	d := openDBT(t, t.TempDir(), Existing)
	held, release := make(chan struct{}), make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = d.Write(context.Background(), func(*sql.Tx) error { close(held); <-release; return nil })
	}()
	<-held
	t.Cleanup(func() { close(release); <-done })

	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	err := d.Write(ctx, func(*sql.Tx) error { return nil })
	if !errors.Is(err, ErrBusy) || !errors.Is(err, os.ErrExist) {
		t.Errorf("Write past the parent deadline = %v, want ErrBusy wrapping os.ErrExist", err)
	}

	ctx, cancel = context.WithCancel(context.Background())
	time.AfterFunc(50*time.Millisecond, cancel)
	err = d.Write(ctx, func(*sql.Tx) error { return nil })
	if !errors.Is(err, context.Canceled) || errors.Is(err, ErrBusy) {
		t.Errorf("Write with a cancelled context = %v, want context.Canceled, not ErrBusy", err)
	}
}

// Spec §2.3/§8: across processes SQLite's write lock is the only exclusion:
// a second writer waits busy_timeout and then answers ErrBusy, and kill -9 of
// the holder releases the lock.
func TestBusyAcrossProcessesAndKill9Releases(t *testing.T) {
	if os.Getenv("DRR_SQLSTORE_HOLDER") != "" {
		return // the helper process runs TestHelperHoldWriteLock instead
	}
	old := busyTimeoutMS
	busyTimeoutMS = 300
	t.Cleanup(func() { busyTimeoutMS = old })
	dir := t.TempDir()
	openDBT(t, dir, Existing).Close()

	cmd := osexec.Command(os.Args[0], "-test.run=^TestHelperHoldWriteLock$", "-test.v") //nolint:gosec // G204: re-runs this test binary as the lock-holder helper
	cmd.Env = append(os.Environ(), "DRR_SQLSTORE_HOLDER="+dir)
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
	sc := bufio.NewScanner(out)
	for sc.Scan() && !strings.Contains(sc.Text(), "HOLDING") {
	}

	d := openDBT(t, dir, Existing)
	ctx := context.Background()
	start := time.Now()
	err = d.Write(ctx, func(*sql.Tx) error { return nil })
	if !errors.Is(err, ErrBusy) || !errors.Is(err, os.ErrExist) {
		t.Fatalf("Write while another process holds the lock = %v, want ErrBusy", err)
	}
	if waited := time.Since(start); waited < 250*time.Millisecond {
		t.Errorf("gave up after %s, want it to wait out busy_timeout (300ms)", waited)
	}

	if err := cmd.Process.Signal(os.Kill); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	if err := d.Write(ctx, func(*sql.Tx) error { return nil }); err != nil {
		t.Fatalf("Write after the holder was killed = %v, want success", err)
	}
}

// TestHelperHoldWriteLock is the holder process for the test above; it is a
// no-op in a normal run.
func TestHelperHoldWriteLock(t *testing.T) {
	dir := os.Getenv("DRR_SQLSTORE_HOLDER")
	if dir == "" {
		t.Skip("helper process only")
	}
	d, err := openDB(context.Background(), dir, Existing)
	if err != nil {
		t.Fatal(err)
	}
	_ = d.Write(context.Background(), func(*sql.Tx) error {
		os.Stdout.WriteString("HOLDING\n")
		time.Sleep(time.Hour) // hold BEGIN IMMEDIATE until killed (select{} could trip the deadlock detector)
		return nil
	})
}

// D49: SetTimeoutsForTest changes what Open gives the stores opened after it,
// and only those; restore puts the production values back.
func TestSetTimeoutsForTestAffectsLaterOpens(t *testing.T) {
	ctx := context.Background()
	before := openDBT(t, t.TempDir(), Existing)
	restore := SetTimeoutsForTest(40*time.Millisecond, 60*time.Millisecond)
	after := openDBT(t, t.TempDir(), Existing)
	restore()
	restored := openDBT(t, t.TempDir(), Existing)

	for _, c := range []struct {
		name    string
		d       *sqlDB
		busy    string
		acquire time.Duration
	}{
		{"before", before, "15000", 30 * time.Second},
		{"after", after, "40", 60 * time.Millisecond},
		{"restored", restored, "15000", 30 * time.Second},
	} {
		if err := c.d.Write(ctx, func(tx *sql.Tx) error {
			if got := pragma(t, tx, "busy_timeout"); got != c.busy {
				t.Errorf("%s: busy_timeout = %s, want %s", c.name, got, c.busy)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if c.d.acquire != c.acquire {
			t.Errorf("%s: acquire deadline = %s, want %s", c.name, c.d.acquire, c.acquire)
		}
	}
}

// A fresh drr.db carries ApplicationID. A SQLite file without it is not
// drr's even at user_version 1 with tables (both modes refuse it, untouched),
// and drr's own id beside tables at user_version 0 is refused as well.
func TestApplicationIDIsStampedAndChecked(t *testing.T) {
	ctx := context.Background()
	d := openDBT(t, t.TempDir(), Existing)
	if err := d.Read(ctx, func(tx *sql.Tx) error {
		if got, want := pragma(t, tx, "application_id"), strconv.Itoa(ApplicationID); got != want {
			t.Errorf("fresh application_id = %s, want %s", got, want)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()
	path := filepath.Join(dir, FileName)
	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, "CREATE TABLE other(x); PRAGMA user_version = 1"); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []Mode{Existing, Migrate} {
		if _, err := openDB(ctx, dir, mode); !errors.Is(err, ErrNotDrr) || !strings.Contains(err.Error(), "application_id") {
			t.Errorf("Open(mode %d) on a foreign v1 database = %v, want ErrNotDrr naming application_id", mode, err)
		}
	}
	if after, _ := os.ReadFile(path); !bytes.Equal(before, after) {
		t.Error("a refused Open changed the foreign file's bytes")
	}

	dir = t.TempDir()
	d = openDBT(t, dir, Existing)
	if _, err := d.write.ExecContext(ctx, "PRAGMA user_version = 0"); err != nil {
		t.Fatal(err)
	}
	_ = d.Close()
	if _, err := openDB(ctx, dir, Migrate); !errors.Is(err, ErrNotDrr) || !strings.Contains(err.Error(), "no drr schema version") {
		t.Errorf("Open on drr's id at user_version 0 = %v, want ErrNotDrr (no schema version)", err)
	}
}

// A file that is not SQLite at all is ErrNotDrr, not the driver's raw "file
// is not a database (26)", and the refusal leaves it untouched.
func TestOpenRefusesANonSQLiteFile(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	path := filepath.Join(dir, FileName)
	junk := bytes.Repeat([]byte("this is not a database\n"), 100)
	if err := os.WriteFile(path, junk, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []Mode{Existing, Migrate} {
		if _, err := openDB(ctx, dir, mode); !errors.Is(err, ErrNotDrr) {
			t.Errorf("Open(mode %d) on a non-SQLite file = %v, want ErrNotDrr", mode, err)
		}
	}
	if after, _ := os.ReadFile(path); !bytes.Equal(junk, after) {
		t.Error("a refused Open changed the file")
	}
}

// D101: only Mode Migrate creates a store. Mode Existing on a missing
// drr.db fails with fs.ErrNotExist naming `drr store migrate`, and creates
// neither the file nor a missing data dir.
func TestOpenExistingRefusesAMissingStore(t *testing.T) {
	for _, tc := range []struct{ name, dir string }{
		{"an empty dir", t.TempDir()},
		{"a missing dir", filepath.Join(t.TempDir(), "typo", "store")},
	} {
		_, err := openDB(context.Background(), tc.dir, Existing)
		if !errors.Is(err, fs.ErrNotExist) || !strings.Contains(err.Error(), "drr store migrate") {
			t.Errorf("%s: Open(Existing) = %v, want fs.ErrNotExist naming `drr store migrate`", tc.name, err)
		}
		if _, serr := os.Stat(filepath.Join(tc.dir, FileName)); !errors.Is(serr, fs.ErrNotExist) {
			t.Errorf("%s: Open(Existing) left %s (stat: %v)", tc.name, FileName, serr)
		}
	}
	missing := filepath.Join(t.TempDir(), "typo", "store")
	if _, err := openDB(context.Background(), missing, Existing); err == nil {
		t.Fatal("Open(Existing) on a missing dir succeeded")
	}
	if _, err := os.Stat(missing); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("Open(Existing) created the data dir (stat: %v)", err)
	}
	openDBT(t, missing, Migrate).Close()
}

// An empty drr.db (0 bytes, or a SQLite file with no schema at all) is no
// store either: Mode Existing refuses it as it refuses a missing one, and
// leaves it as it was; Mode Migrate creates the store in it.
func TestOpenExistingRefusesAnEmptyStore(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, FileName)
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := openDB(context.Background(), dir, Existing)
	if !errors.Is(err, fs.ErrNotExist) || !strings.Contains(err.Error(), "drr store migrate") {
		t.Errorf("Open(Existing) on an empty drr.db = %v, want fs.ErrNotExist naming `drr store migrate`", err)
	}
	if fi, serr := os.Stat(path); serr != nil || fi.Size() != 0 {
		t.Errorf("Open(Existing) changed the empty drr.db (stat: %v, %v)", fi, serr)
	}
	openDBT(t, dir, Migrate).Close()
	openDBT(t, dir, Existing).Close()
}
