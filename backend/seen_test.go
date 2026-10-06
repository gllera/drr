package main

import (
	"testing"
)

// fnv32 must be byte-for-byte the FNV-32a used by ingest.Hash (ingest/feed.go),
// so a title/guid hashed here lands in the same u32 keyspace the ingest layer
// stamps GUIDs into. Pinned to the standard FNV-1a-32 test vectors.
func TestFNV32MatchesFNVBasis(t *testing.T) {
	cases := []struct {
		in   string
		want uint32
	}{
		{"", 0x811c9dc5},       // the FNV offset basis
		{"a", 0xe40c292c},      // standard vector
		{"foobar", 0xbf9cf968}, // standard vector
	}
	for _, c := range cases {
		if got := fnv32(c.in); got != c.want {
			t.Errorf("fnv32(%q) = %#x, want %#x", c.in, got, c.want)
		}
	}
}

// A nil *seenPool must be safe on every method: has→false, stamp→no-op.
// The fetch tests build fetchRun{…} literals with no pool, so an unconditional
// run.seen.has(...) would nil-panic every existing feed test (plan §5 B1, T10).
func TestSeenPoolNilSafe(t *testing.T) {
	var p *seenPool
	if p.has(1, 2) {
		t.Error("nil pool has() = true, want false")
	}
	// Must not panic.
	p.stamp(1, 2, 3)
}

// stamp then has: membership is keyed by (feed_id, hash); a different feed id or
// a different hash is a miss.
func TestSeenPoolHasStamp(t *testing.T) {
	p := newSeenPool()
	p.stamp(5, 0xdead, 100)
	if !p.has(5, 0xdead) {
		t.Error("has(5, 0xdead) = false after stamp, want true")
	}
	if p.has(6, 0xdead) {
		t.Error("has(6, 0xdead) = true, want false (different feed id)")
	}
	if p.has(5, 0xbeef) {
		t.Error("has(5, 0xbeef) = true, want false (different hash)")
	}
}

// titleHash folds the title (foldSearchText) before hashing, so titles that
// fold to the same tokens collide (the intended title-dedup behavior) while
// distinct titles do not.
func TestTitleHashFolds(t *testing.T) {
	if titleHash("Hello World") != titleHash("hello   world!") {
		t.Error("titleHash not fold-insensitive: 'Hello World' vs 'hello   world!'")
	}
	if titleHash("Hello World") == titleHash("Goodbye World") {
		t.Error("titleHash collided two distinct titles")
	}
}

// D5: drr's feed ids are never reused and have no 65536 ceiling, so the pool
// key keeps all 32 bits of the id — feed 70000 and feed 4464 (70000 mod 65536)
// must not share entries.
func TestSeenKeyKeepsWideFeedIDs(t *testing.T) {
	p := newSeenPool()
	p.stamp(70000, 5, 1)
	if !p.has(70000, 5) {
		t.Fatal("feed 70000 lost its stamp")
	}
	if p.has(70000-65536, 5) {
		t.Fatal("feed 4464 sees feed 70000's stamp: the pool key truncates ids to 16 bits")
	}
}
