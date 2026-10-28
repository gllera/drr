package engine

import (
	"errors"
	"strings"
	"testing"
)

// Checkpoints (D94): the name grammar, SetCheckpoint's bounds and its write
// transaction, the listing (sorted, other settings ignored), the read of one
// by name, a malformed stored value, and a set that bumps neither gen nor
// rgen.

func TestCheckpointNames(t *testing.T) {
	for _, ok := range []string{"briefing", "0", "a-b_c", strings.Repeat("a", 32)} {
		if err := ValidCheckpointName(ok); err != nil {
			t.Errorf("ValidCheckpointName(%q) = %v, want nil", ok, err)
		}
	}
	for _, bad := range []string{"", "-x", "_x", "Briefing", "a b", "a:b", strings.Repeat("a", 33)} {
		want := `checkpoint name "` + bad + `": use 1-32 of a-z, 0-9, _ and -, starting with a letter or digit`
		if err := ValidCheckpointName(bad); err == nil || err.Error() != want {
			t.Errorf("ValidCheckpointName(%q) = %v, want %q", bad, err, want)
		}
	}
}

func setCP(t *testing.T, s *Store, name string, id, at int64) (prev Checkpoint, had bool, err error) {
	t.Helper()
	err = s.Write(ctx, func(tx *Tx) (e error) { prev, had, e = tx.SetCheckpoint(ctx, name, id, at); return e })
	return
}

func listCP(t *testing.T, s *Store) []Checkpoint {
	t.Helper()
	var cps []Checkpoint
	mustRead(t, s, func(tx *Tx) (err error) { cps, err = tx.Checkpoints(ctx); return err })
	return cps
}

func TestSetCheckpoint(t *testing.T) {
	s := openT(t, Options{})
	// An empty store accepts only -1.
	if _, _, err := setCP(t, s, "b", 0, 1); err == nil || err.Error() != "id 0 is above the newest article id -1" {
		t.Errorf("id 0 on an empty store = %v", err)
	}
	if _, had, err := setCP(t, s, "b", -1, 1); err != nil || had {
		t.Fatalf("first set = had %v, err %v", had, err)
	}
	f := addFeed(t, s, "https://a.example/")
	phase(t, s, 10, f, "a", "b", "c", "d", "e", "f") // ids 0..5
	last := int64(5)

	prev, had, err := setCP(t, s, "b", 0, 2)
	if err != nil || !had || prev != (Checkpoint{Name: "b", ID: -1, At: 1}) {
		t.Errorf("second set = %+v, %v, %v", prev, had, err)
	}
	if _, _, err := setCP(t, s, "b", last, 3); err != nil {
		t.Errorf("id LastID refused: %v", err)
	}
	before := listCP(t, s)
	if _, _, err := setCP(t, s, "b", last+1, 4); err == nil || err.Error() != "id 6 is above the newest article id 5" {
		t.Errorf("LastID+1 = %v", err)
	}
	if _, _, err := setCP(t, s, "b", -2, 4); err == nil || err.Error() != "id -2 is below -1" {
		t.Errorf("-2 = %v", err)
	}
	if _, _, err := setCP(t, s, "Bad", 1, 4); err == nil {
		t.Error("invalid name accepted")
	}
	after := listCP(t, s)
	if len(after) != 1 || after[0] != before[0] || after[0] != (Checkpoint{Name: "b", ID: 5, At: 3}) {
		t.Errorf("refused sets wrote: before %+v after %+v", before, after)
	}
}

func TestCheckpointsListsSortedAndIgnoresOtherSettings(t *testing.T) {
	s := openT(t, Options{})
	mustWrite(t, s, func(tx *Tx) error {
		if err := tx.SetDedupDays(ctx, 3); err != nil {
			return err
		}
		_, err := tx.tx.ExecContext(ctx, `INSERT INTO settings(key, value) VALUES ('seen_evicted_day', 5)`)
		return err
	})
	for _, n := range []string{"zeta", "alpha", "0", "mid"} {
		if _, _, err := setCP(t, s, n, -1, 7); err != nil {
			t.Fatal(err)
		}
	}
	var names []string
	for _, c := range listCP(t, s) {
		names = append(names, c.Name)
	}
	if got := strings.Join(names, ","); got != "0,alpha,mid,zeta" {
		t.Errorf("names = %s", got)
	}
}

func TestSetCheckpointNeedsAWriteTx(t *testing.T) {
	s := openT(t, Options{})
	err := s.Read(ctx, func(tx *Tx) error { _, _, e := tx.SetCheckpoint(ctx, "b", -1, 1); return e })
	if !errors.Is(err, errReadOnly) {
		t.Errorf("SetCheckpoint on a read Tx = %v, want errReadOnly", err)
	}
}

func TestSetCheckpointBumpsNothing(t *testing.T) {
	s := openT(t, Options{})
	before := settingsOf(t, s)
	for _, at := range []int64{1, 2} { // a first set, then an overwrite
		if _, _, err := setCP(t, s, "b", -1, at); err != nil {
			t.Fatal(err)
		}
	}
	if after := settingsOf(t, s); after.Gen != before.Gen || after.RGen != before.RGen {
		t.Errorf("gen/rgen moved: %+v -> %+v", before, after)
	}
}

// Checkpoint reads one checkpoint by name: absent is ok false, and another
// checkpoint's malformed row does not concern it.
func TestCheckpointByName(t *testing.T) {
	s := openT(t, Options{})
	get := func(name string) (Checkpoint, bool, error) {
		var c Checkpoint
		var ok bool
		err := s.Read(ctx, func(tx *Tx) (err error) { c, ok, err = tx.Checkpoint(ctx, name); return err })
		return c, ok, err
	}
	if c, ok, err := get("b"); err != nil || ok || c != (Checkpoint{}) {
		t.Errorf("absent = %+v, %v, %v; want zero, false, nil", c, ok, err)
	}
	if _, _, err := setCP(t, s, "b", -1, 7); err != nil {
		t.Fatal(err)
	}
	mustWrite(t, s, func(tx *Tx) error {
		_, err := tx.tx.ExecContext(ctx, `INSERT INTO settings(key, value) VALUES ('checkpoint:bad', 'not json')`)
		return err
	})
	if c, ok, err := get("b"); err != nil || !ok || c != (Checkpoint{Name: "b", ID: -1, At: 7}) {
		t.Errorf("b = %+v, %v, %v", c, ok, err)
	}
}

func TestCheckpointMalformedValue(t *testing.T) {
	for _, bad := range []string{"not json", "{}", "null"} {
		s := openT(t, Options{})
		mustWrite(t, s, func(tx *Tx) error {
			_, err := tx.tx.ExecContext(ctx, `INSERT INTO settings(key, value) VALUES ('checkpoint:bad', ?)`, bad)
			return err
		})
		err := s.Read(ctx, func(tx *Tx) error { _, e := tx.Checkpoints(ctx); return e })
		if err == nil || !strings.Contains(err.Error(), "checkpoint:bad") {
			t.Errorf("%q: Checkpoints = %v, want an error naming the key", bad, err)
		}
		err = s.Read(ctx, func(tx *Tx) error { _, _, e := tx.Checkpoint(ctx, "bad"); return e })
		if err == nil || !strings.Contains(err.Error(), "checkpoint:bad") {
			t.Errorf("%q: Checkpoint = %v, want an error naming the key", bad, err)
		}
		prev, had, err := setCP(t, s, "bad", -1, 1)
		if err != nil || had || prev != (Checkpoint{}) {
			t.Errorf("%q: set over it = %+v, %v, %v; want zero, false, nil", bad, prev, had, err)
		}
		if got := listCP(t, s); len(got) != 1 || got[0] != (Checkpoint{Name: "bad", ID: -1, At: 1}) {
			t.Errorf("%q: after repair = %+v", bad, got)
		}
	}
}
