package engine

import "testing"

// D189: tier 0 (skip) is a value, nil is unscored.
func TestTierBucket(t *testing.T) {
	zero, three, off, below := 0, 3, 4, -1
	for _, c := range []struct {
		in   *int
		want int
	}{{nil, 0}, {&zero, 1}, {&three, 4}, {&off, 0}, {&below, 0}} {
		if got := TierBucket(c.in); got != c.want {
			t.Errorf("TierBucket(%v) = %d, want %d", c.in, got, c.want)
		}
	}
}

func TestBucketsAtOrAbove(t *testing.T) {
	b := Buckets{2, 1, 1, 1, 1}
	for min, want := range map[int]int64{0: 6, 1: 3, 3: 1} {
		if got := b.AtOrAbove(min); got != want {
			t.Errorf("AtOrAbove(%d) = %d, want %d", min, got, want)
		}
	}
}

func TestParseTierName(t *testing.T) {
	if v, ok := ParseTierName("read"); !ok || v != TierRead {
		t.Errorf("read = %d, %v", v, ok)
	}
	if v, ok := ParseTierName("none"); !ok || v != NoTier {
		t.Errorf("none = %d, %v", v, ok)
	}
	if _, ok := ParseTierName("urgent"); ok {
		t.Error("urgent parsed")
	}
	for i, n := range []string{"skip", "maybe", "read", "must"} {
		if TierName(i) != n {
			t.Errorf("TierName(%d) = %q, want %q", i, TierName(i), n)
		}
	}
}

func TestSetProfile(t *testing.T) {
	s := openT(t, Options{})
	set := func(v string) (changed bool) {
		mustWrite(t, s, func(tx *Tx) (err error) { changed, err = tx.SetProfile(ctx, v); return err })
		return changed
	}
	get := func() (p string) {
		mustRead(t, s, func(tx *Tx) (err error) { p, err = tx.Profile(ctx); return err })
		return p
	}
	g0, c0 := catCounters(t, s)
	if !set("  hello ") || get() != "hello" || settingsOf(t, s).Profile != "hello" {
		t.Fatalf("profile = %q", get())
	}
	g1, c1 := catCounters(t, s)
	if c1 != c0+1 || g1 <= g0 {
		t.Errorf("set: ctv %d -> %d, want +1; gen %d -> %d, want a move", c0, c1, g0, g1)
	}
	if set("hello") {
		t.Error("same value reported changed")
	}
	if g, c := catCounters(t, s); c != c1 || g != g1 {
		t.Errorf("same value moved ctv %d -> %d or gen %d -> %d", c1, c, g1, g)
	}
	// Clearing is no tree edit (ctv stays), but the state's rprof flips, so
	// gen moves and a reader's state ETag refreshes (D189).
	if !set("") || get() != "" {
		t.Errorf("clear: changed/profile = %q", get())
	}
	if n := queryInt(t, s, `SELECT count(*) FROM settings WHERE key = 'rprofile'`); n != 0 {
		t.Errorf("rprofile row survives: %d", n)
	}
	g2, c2 := catCounters(t, s)
	if c2 != c1 {
		t.Errorf("clearing moved ctv %d -> %d", c1, c2)
	}
	if g2 <= g1 {
		t.Errorf("clearing left gen at %d (was %d): a state ETag would keep rprof", g2, g1)
	}
	if set("") || set("  ") {
		t.Error("clearing an empty profile reported changed")
	}
	if g, c := catCounters(t, s); c != c2 || g != g2 {
		t.Errorf("clearing again moved ctv %d -> %d or gen %d -> %d", c2, c, g2, g)
	}
}
