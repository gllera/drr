package engine

import (
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"testing"
	"time"
)

func TestOpenCreatesTheDataDir(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	s := openAt(t, dir, Options{})
	if s.Dir() != dir {
		t.Errorf("Dir = %q, want %q", s.Dir(), dir)
	}
	for _, name := range []string{"drr.db", "assets"} {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	fi, err := os.Stat(filepath.Join(dir, "assets"))
	if err != nil {
		t.Fatal(err)
	}
	if perm := fi.Mode().Perm(); perm&^0o750 != 0 {
		t.Errorf("assets mode %o, want at most 0750", perm)
	}
	// D74, the storage-collapse spec §2.2: bodies live in drr.db.
	if _, err := os.Stat(filepath.Join(dir, "packs")); !os.IsNotExist(err) {
		t.Errorf("Open created packs/: %v", err)
	}
}

func TestSettingsOfAFreshStore(t *testing.T) {
	s := openT(t, Options{})
	st := settingsOf(t, s)
	if !regexp.MustCompile(`^[0-9a-f]{32}$`).MatchString(st.Instance) {
		t.Errorf("Instance = %q, want 32 hex chars", st.Instance)
	}
	if st.Gen != 0 || st.RGen != 0 || st.FetchedAt != 0 || st.DedupDays != 0 {
		t.Errorf("fresh settings = %+v, want all zero", st)
	}
	mustRead(t, s, func(tx *Tx) error {
		if last, err := tx.LastID(ctx); err != nil || last != -1 {
			t.Errorf("LastID of an empty store = %d, %v; want -1 (D42)", last, err)
		}
		return nil
	})
}

func TestSetFetchedAt(t *testing.T) {
	s := openT(t, Options{})
	mustWrite(t, s, func(tx *Tx) error { return tx.SetFetchedAt(ctx, 1_700_000_000) })
	if got := settingsOf(t, s).FetchedAt; got != 1_700_000_000 {
		t.Errorf("FetchedAt = %d, want 1700000000", got)
	}
	if got := settingsOf(t, s).Gen; got != 0 {
		t.Errorf("SetFetchedAt bumped gen to %d", got)
	}
}

func TestMutatorsOnAReadTxFail(t *testing.T) {
	s := openT(t, Options{})
	id := addFeed(t, s, "https://a.example/f")
	mustRead(t, s, func(tx *Tx) error {
		for name, err := range map[string]error{
			"SetFetchedAt": tx.SetFetchedAt(ctx, 5),
			"SetDedupDays": tx.SetDedupDays(ctx, 5),
			"PutRecipe":    tx.PutRecipe(ctx, "r", Recipe{Ingest: "x"}),
			"DeleteRecipe": tx.DeleteRecipe(ctx, "r"),
			"UpdateFeed":   tx.UpdateFeed(ctx, id, FeedPatch{Title: new("t")}),
		} {
			if !errors.Is(err, errReadOnly) {
				t.Errorf("%s on a read Tx = %v, want errReadOnly", name, err)
			}
		}
		if _, err := tx.InsertFeed(ctx, NewFeed{URL: "https://b.example/"}); !errors.Is(err, errReadOnly) {
			t.Errorf("InsertFeed on a read Tx = %v, want errReadOnly", err)
		}
		return nil
	})
}

// A write whose fn fails rolls the whole transaction back, the id it
// allocated included: the rolled-back id is not consumed.
func TestWriteErrorRollsBack(t *testing.T) {
	s := openT(t, Options{})
	boom := errors.New("refused")
	err := s.Write(ctx, func(tx *Tx) error {
		if _, err := tx.InsertFeed(ctx, NewFeed{URL: "https://a.example/f"}); err != nil {
			return err
		}
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("Write = %v, want fn's error", err)
	}
	mustRead(t, s, func(tx *Tx) error {
		feeds, err := tx.Feeds(ctx)
		if len(feeds) != 0 {
			t.Errorf("a rolled-back write committed %d feeds", len(feeds))
		}
		return err
	})
	if st := settingsOf(t, s); st.Gen != 0 {
		t.Errorf("gen = %d after a rolled-back write, want 0", st.Gen)
	}
	if id := addFeed(t, s, "https://a.example/f"); id != 0 {
		t.Errorf("first committed feed id = %d, want 0 (the rolled-back id is not consumed)", id)
	}
}

// Counters are bumped eagerly, once per transaction; a rolled-back
// transaction takes its bump with it.
func TestBumpIsEagerAndOncePerTransaction(t *testing.T) {
	s := openT(t, Options{})
	mustWrite(t, s, func(tx *Tx) error {
		a, err := tx.bump(ctx, "gen")
		if err != nil {
			return err
		}
		b, err := tx.bump(ctx, "gen")
		if err != nil {
			return err
		}
		st, err := tx.Settings(ctx)
		if err != nil {
			return err
		}
		if a != 1 || b != 1 || st.Gen != 1 {
			t.Errorf("bump, bump, Settings.Gen = %d, %d, %d; want 1, 1, 1", a, b, st.Gen)
		}
		r, err := tx.bump(ctx, "rgen")
		if err != nil {
			return err
		}
		if r != 1 {
			t.Errorf("rgen bump = %d, want 1", r)
		}
		return nil
	})
	boom := errors.New("roll back")
	if err := s.Write(ctx, func(tx *Tx) error {
		if _, err := tx.bump(ctx, "gen"); err != nil {
			return err
		}
		return boom
	}); !errors.Is(err, boom) {
		t.Fatal(err)
	}
	if st := settingsOf(t, s); st.Gen != 1 || st.RGen != 1 {
		t.Errorf("after a rolled-back bump: gen %d rgen %d, want 1 1", st.Gen, st.RGen)
	}
}

// Another connection holding SQLite's write lock makes Write answer
// ErrBusy (os.ErrExist: 409 / exit 3) once busy_timeout expires.
func TestWriteIsBusyWhileAnotherConnectionHoldsTheLock(t *testing.T) {
	restore := SetTimeoutsForTest(50*time.Millisecond, 50*time.Millisecond)
	s := openT(t, Options{})
	restore()

	holder, err := sql.Open("sqlite", "file:"+filepath.Join(s.Dir(), "drr.db")+"?_pragma=busy_timeout(0)")
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close()
	conn, err := holder.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	err = s.Write(ctx, func(tx *Tx) error { return tx.SetFetchedAt(ctx, 1) })
	if !errors.Is(err, ErrBusy) || !errors.Is(err, os.ErrExist) {
		t.Fatalf("Write under a held lock = %v, want ErrBusy", err)
	}
	if _, err := conn.ExecContext(ctx, "ROLLBACK"); err != nil {
		t.Fatal(err)
	}
	conn.Close()
	mustWrite(t, s, func(tx *Tx) error { return tx.SetFetchedAt(ctx, 1) })
}
