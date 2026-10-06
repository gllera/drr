package engine

import (
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"drr/sqlstore"
)

func TestOpenCreatesTheDataDir(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "data")
	s := openAt(t, dir, Options{})
	if s.Dir() != dir {
		t.Errorf("Dir = %q, want %q", s.Dir(), dir)
	}
	for _, name := range []string{"drr.db", "packs", "assets"} {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	for _, sub := range []string{"packs", "assets"} {
		fi, err := os.Stat(filepath.Join(dir, sub))
		if err != nil {
			t.Fatal(err)
		}
		if perm := fi.Mode().Perm(); perm&^0o750 != 0 {
			t.Errorf("%s mode %o, want at most 0750", sub, perm)
		}
	}
}

func TestSettingsOfAFreshStore(t *testing.T) {
	s := openT(t, Options{})
	st := settingsOf(t, s)
	if !regexp.MustCompile(`^[0-9a-f]{32}$`).MatchString(st.Instance) {
		t.Errorf("Instance = %q, want 32 hex chars", st.Instance)
	}
	if st.Gen != 0 || st.RGen != 0 || st.FetchedAt != 0 || st.Pack != 0 || st.PackSize != 0 || st.DedupDays != 0 {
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

func TestSetSequence(t *testing.T) {
	s := openT(t, Options{})
	lastID := func() int64 {
		var v int64
		mustRead(t, s, func(tx *Tx) (err error) { v, err = tx.LastID(ctx); return err })
		return v
	}
	seqRows := func() int {
		var n int
		mustRead(t, s, func(tx *Tx) error {
			return tx.tx.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_sequence WHERE name = 'articles'`).Scan(&n)
		})
		return n
	}
	// D42's empty srr store: −1 on a table that never had a sequence is legal
	// and leaves it without one, so the next allocation is 0.
	mustWrite(t, s, func(tx *Tx) error { return tx.SetSequence(ctx, "articles", -1) })
	if got := lastID(); got != -1 || seqRows() != 0 {
		t.Fatalf("after SetSequence(articles, -1) on a fresh table: LastID %d, %d sequence rows; want -1 and 0", got, seqRows())
	}
	// The importer's case: total_art − 1.
	mustWrite(t, s, func(tx *Tx) error { return tx.SetSequence(ctx, "articles", 9) })
	if got := lastID(); got != 9 {
		t.Fatalf("LastID after SetSequence(articles, 9) = %d", got)
	}
	// Lowering a sequence would let ids be reused (D5, D42): 9 → 8 and
	// 9 → −1 are refused and leave it at 9; 9 → 9 is a no-op.
	for _, seq := range []int64{8, -1} {
		if err := s.Write(ctx, func(tx *Tx) error { return tx.SetSequence(ctx, "articles", seq) }); err == nil ||
			!strings.Contains(err.Error(), "never reused") {
			t.Errorf("SetSequence(articles, %d) after 9 = %v, want the never-reused refusal", seq, err)
		}
	}
	mustWrite(t, s, func(tx *Tx) error { return tx.SetSequence(ctx, "articles", 9) })
	if got := lastID(); got != 9 {
		t.Fatalf("LastID after the refused lowerings = %d, want 9", got)
	}

	addFeed(t, s, "https://a.example/0", func(f *NewFeed) { f.ID = ptr(0) })
	addFeed(t, s, "https://a.example/5", func(f *NewFeed) { f.ID = ptr(5) })
	for _, c := range []struct {
		table string
		seq   int64
	}{{"feeds", 4}, {"feeds", -1}, {"articles", -2}, {"watch_rules", 3}, {"sqlite_sequence", 3}} {
		if err := s.Write(ctx, func(tx *Tx) error { return tx.SetSequence(ctx, c.table, c.seq) }); err == nil {
			t.Errorf("SetSequence(%s, %d) succeeded, want a refusal", c.table, c.seq)
		}
	}
	mustWrite(t, s, func(tx *Tx) error { return tx.SetSequence(ctx, "feeds", 5) })
	mustWrite(t, s, func(tx *Tx) error { return tx.SetSequence(ctx, "feeds", 20) })
	if id := addFeed(t, s, "https://a.example/next"); id != 21 {
		t.Errorf("next feed id after SetSequence(feeds, 20) = %d, want 21", id)
	}
}

func TestMutatorsOnAReadTxFail(t *testing.T) {
	s := openT(t, Options{})
	id := addFeed(t, s, "https://a.example/f")
	mustRead(t, s, func(tx *Tx) error {
		for name, err := range map[string]error{
			"SetFetchedAt": tx.SetFetchedAt(ctx, 5),
			"SetSequence":  tx.SetSequence(ctx, "articles", 5),
			"SetDedupDays": tx.SetDedupDays(ctx, 5),
			"PutRecipe":    tx.PutRecipe(ctx, "r", Recipe{Ingest: "x"}),
			"DeleteRecipe": tx.DeleteRecipe(ctx, "r"),
			"UpdateFeed":   tx.UpdateFeed(ctx, id, FeedPatch{Title: ptr("t")}),
		} {
			if !errors.Is(err, errReadOnly) {
				t.Errorf("%s on a read Tx = %v, want errReadOnly", name, err)
			}
		}
		if _, err := tx.InsertFeed(ctx, NewFeed{FeedConfig: FeedConfig{URL: "https://b.example/"}}); !errors.Is(err, errReadOnly) {
			t.Errorf("InsertFeed on a read Tx = %v, want errReadOnly", err)
		}
		return nil
	})
}

// gateFS fails the Commit gate on demand.
type gateFS struct {
	osFS
	fail error
}

func (g *gateFS) Commit() error { return g.fail }

// The gate is the last act before COMMIT: its error rolls the whole
// transaction back, exactly like a crash before COMMIT.
func TestCommitGateErrorRollsBack(t *testing.T) {
	g := &gateFS{}
	s := openT(t, Options{FS: g})
	boom := errors.New("gate refused")
	g.fail = boom
	err := s.Write(ctx, func(tx *Tx) error {
		_, err := tx.InsertFeed(ctx, NewFeed{FeedConfig: FeedConfig{URL: "https://a.example/f"}})
		return err
	})
	if !errors.Is(err, boom) {
		t.Fatalf("Write = %v, want the gate's error", err)
	}
	mustRead(t, s, func(tx *Tx) error {
		feeds, err := tx.Feeds(ctx)
		if len(feeds) != 0 {
			t.Errorf("a refused gate committed %d feeds", len(feeds))
		}
		return err
	})
	if st := settingsOf(t, s); st.Gen != 0 {
		t.Errorf("gen = %d after a rolled-back write, want 0", st.Gen)
	}
	g.fail = nil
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
// sqlstore.ErrBusy (os.ErrExist: 409 / exit 3) once busy_timeout expires.
func TestWriteIsBusyWhileAnotherConnectionHoldsTheLock(t *testing.T) {
	restore := sqlstore.SetTimeoutsForTest(50*time.Millisecond, 50*time.Millisecond)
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
	if !errors.Is(err, sqlstore.ErrBusy) || !errors.Is(err, os.ErrExist) {
		t.Fatalf("Write under a held lock = %v, want sqlstore.ErrBusy", err)
	}
	if _, err := conn.ExecContext(ctx, "ROLLBACK"); err != nil {
		t.Fatal(err)
	}
	conn.Close()
	mustWrite(t, s, func(tx *Tx) error { return tx.SetFetchedAt(ctx, 1) })
}
