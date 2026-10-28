package engine

import (
	"errors"
	"testing"
)

// D159: a #digest feed's attempts row, digest_attempts:<feed id> in
// settings: absent reads as no attempt, an attempt on the stored day counts
// up, one on another day starts again at 1, a clear deletes the row, a
// malformed value reads as none and the next attempt repairs it, and every
// change needs a write transaction and bumps neither gen nor rgen.

func attemptsOf(t *testing.T, s *Store, feed int) DigestAttempts {
	t.Helper()
	var a DigestAttempts
	mustRead(t, s, func(tx *Tx) (err error) { a, err = tx.DigestAttempts(ctx, feed); return err })
	return a
}

func addAttempt(t *testing.T, s *Store, feed int, day string) int {
	t.Helper()
	var n int
	mustWrite(t, s, func(tx *Tx) (err error) { n, err = tx.AddDigestAttempt(ctx, feed, day); return err })
	return n
}

func TestDigestAttempts(t *testing.T) {
	s := openT(t, Options{})
	before := settingsOf(t, s)
	if a := attemptsOf(t, s, 0); a != (DigestAttempts{}) {
		t.Fatalf("no row = %+v, want the zero value", a)
	}
	for i, want := range []int{1, 2, 3} {
		if n := addAttempt(t, s, 0, "2026-10-25"); n != want {
			t.Fatalf("attempt %d = %d, want %d", i+1, n, want)
		}
	}
	if a := attemptsOf(t, s, 0); a != (DigestAttempts{Day: "2026-10-25", N: 3}) {
		t.Fatalf("row = %+v", a)
	}
	if n := addAttempt(t, s, 0, "2026-10-26"); n != 1 {
		t.Fatalf("an attempt on another day = %d, want 1", n)
	}
	if n := addAttempt(t, s, 7, "2026-10-26"); n != 1 || attemptsOf(t, s, 0).N != 1 {
		t.Fatalf("feed 7's first attempt = %d, feed 0's row %+v: the rows are per feed", n, attemptsOf(t, s, 0))
	}
	mustWrite(t, s, func(tx *Tx) error { return tx.ClearDigestAttempts(ctx, 0) })
	if a := attemptsOf(t, s, 0); a != (DigestAttempts{}) {
		t.Fatalf("after clear = %+v", a)
	}
	if a := attemptsOf(t, s, 7); a != (DigestAttempts{Day: "2026-10-26", N: 1}) {
		t.Fatalf("clearing feed 0 touched feed 7: %+v", a)
	}
	mustWrite(t, s, func(tx *Tx) error { return tx.ClearDigestAttempts(ctx, 0) }) // no row: no error
	if after := settingsOf(t, s); after.Gen != before.Gen || after.RGen != before.RGen {
		t.Errorf("gen/rgen moved: %+v -> %+v", before, after)
	}
}

func TestDigestAttemptsMalformed(t *testing.T) {
	t.Parallel()
	for _, bad := range []string{"not json", "null", `{"day":5}`, "7"} {
		s := openT(t, Options{})
		mustWrite(t, s, func(tx *Tx) error {
			_, err := tx.tx.ExecContext(ctx, `INSERT INTO settings(key, value) VALUES ('digest_attempts:3', ?)`, bad)
			return err
		})
		if a := attemptsOf(t, s, 3); a != (DigestAttempts{}) {
			t.Errorf("%q reads as %+v, want none", bad, a)
		}
		if n := addAttempt(t, s, 3, "2026-10-25"); n != 1 {
			t.Errorf("%q: the next attempt = %d, want 1", bad, n)
		}
		if a := attemptsOf(t, s, 3); a != (DigestAttempts{Day: "2026-10-25", N: 1}) {
			t.Errorf("%q: not repaired: %+v", bad, a)
		}
	}
}

func TestDigestAttemptsNeedAWriteTx(t *testing.T) {
	s := openT(t, Options{})
	for name, fn := range map[string]func(*Tx) error{
		"AddDigestAttempt":    func(tx *Tx) error { _, err := tx.AddDigestAttempt(ctx, 0, "2026-10-25"); return err },
		"ClearDigestAttempts": func(tx *Tx) error { return tx.ClearDigestAttempts(ctx, 0) },
	} {
		if err := s.Read(ctx, fn); !errors.Is(err, errReadOnly) {
			t.Errorf("%s on a read Tx = %v, want errReadOnly", name, err)
		}
	}
}

// D159: a #digest feed's first checkpoint is seeded at the newest
// article fetched at or before its last due instant, so its first edition
// covers what came after. Store-wide, any feed; ok false when no article is
// that old, an empty store included. A read.
func TestLastIDFetchedBy(t *testing.T) {
	s := openT(t, Options{})
	by := func(at int64) (int64, bool) {
		var id int64
		var ok bool
		mustRead(t, s, func(tx *Tx) (err error) { id, ok, err = tx.LastIDFetchedBy(ctx, at); return err })
		return id, ok
	}
	if id, ok := by(1000); ok {
		t.Errorf("empty store: LastIDFetchedBy = %d, true; want ok false", id)
	}
	fa := addFeed(t, s, "https://seed.example/a")
	fb := addFeed(t, s, "https://seed.example/b")
	phase(t, s, 100, fa, "a0")       // 0
	phase(t, s, 150, fa, "a1")       // 1
	phase(t, s, 200, fb, "b2", "b3") // 2, 3
	phase(t, s, 300, fa, "a4")       // 4
	for _, c := range []struct {
		at, want int64
		ok       bool
	}{
		{99, 0, false}, // nothing that old
		{100, 0, true}, // id 0 is a real article
		{149, 0, true},
		{150, 1, true},
		{200, 3, true}, // another feed's, the newest of its stamp
		{299, 3, true},
		{300, 4, true},
		{1 << 40, 4, true},
	} {
		id, ok := by(c.at)
		if ok != c.ok || (ok && id != c.want) {
			t.Errorf("LastIDFetchedBy(%d) = %d, %v; want %d, %v", c.at, id, ok, c.want, c.ok)
		}
	}
}

// The ledger's totals per kind: the open batches of one kind and the sum of
// their reservations, 0 and 0 with none, never another kind's.
func TestBatchTotals(t *testing.T) {
	s := openT(t, Options{})
	totals := func(kind string) (int, int64) {
		var n int
		var r int64
		mustRead(t, s, func(tx *Tx) (err error) { n, r, err = tx.BatchTotals(ctx, kind); return err })
		return n, r
	}
	if n, r := totals("digest"); n != 0 || r != 0 {
		t.Fatalf("empty ledger: %d batches, %d reserved; want 0, 0", n, r)
	}
	for _, b := range []AIBatch{
		{ID: "d1", Kind: "digest", Spec: "{}", SentAt: 1, Reserved: 300},
		{ID: "d2", Kind: "digest", Spec: "{}", SentAt: 2, Reserved: 45},
		{ID: "s1", Kind: "summary", Spec: "x", SentAt: 3, Reserved: 7},
	} {
		mustWrite(t, s, func(tx *Tx) error { _, err := tx.RecordBatch(ctx, b, nil); return err })
	}
	if n, r := totals("digest"); n != 2 || r != 345 {
		t.Errorf("digest: %d batches, %d reserved; want 2, 345", n, r)
	}
	if n, r := totals("summary"); n != 1 || r != 7 {
		t.Errorf("summary: %d batches, %d reserved; want 1, 7", n, r)
	}
}
