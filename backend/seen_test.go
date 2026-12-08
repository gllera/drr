package main

import (
	"testing"
)

// The pool's test models: production fills a pool through load alone
// (DB.seenSnapshot) and writes the rows, never the pool; these apply a
// feed's record to a pool as its write session applies it to the rows, for
// the fetch tests that carry one pool across fetches (fetchWithPool).

// inWindow reports whether (feedID, hash) is in the feed's window: its row
// carries the window bit (D92). The tests' read of the bit; the
// classification reads it through lookup.
func (p *seenPool) inWindow(feedID int, h uint32) bool {
	_, flagged := p.lookup(feedID, h)
	return flagged
}

// stamp records that (feedID, hash) was present on day, keeping its window
// bit (a new entry is unflagged): Tx.StampSeen's model, for the tests that
// apply a record to a pool as its session applies it to the rows.
func (p *seenPool) stamp(feedID int, h uint32, day uint16) {
	if p == nil {
		return
	}
	k := seenKey(feedID, h)
	e := p.m[k]
	e.day = day
	p.m[k] = e
	p.recountOldest(feedID)
}

// recountOldest recomputes the feed's oldest row day (D185), which
// load keeps as it fills the pool: a scan is fine in a test model.
func (p *seenPool) recountOldest(feedID int) {
	feed := uint64(uint32(feedID))
	delete(p.oldest, feedID)
	for k, e := range p.m {
		if k>>32 != feed {
			continue
		}
		if d, ok := p.oldest[feedID]; !ok || e.day < d {
			p.oldest[feedID] = e.day
		}
	}
}

// setWindow makes hashes the feed's window as Tx.SetSeenWindow makes it in the
// rows (D92): the feed's flagged entries not in hashes lose the bit and keep
// their day, and each hash is flagged, a new entry at day and an existing one
// keeping its own. An empty hashes changes nothing. For the tests that apply a
// record to a pool; production code writes the rows and reloads them.
func (p *seenPool) setWindow(feedID int, hashes []uint32, day uint16) {
	if p == nil || len(hashes) == 0 {
		return
	}
	in := make(map[uint64]struct{}, len(hashes))
	for _, h := range hashes {
		in[seenKey(feedID, h)] = struct{}{}
	}
	feed := uint64(uint32(feedID))
	for k, e := range p.m {
		if _, keep := in[k]; e.window && !keep && k>>32 == feed {
			e.window = false
			p.m[k] = e
		}
	}
	for k := range in {
		e, ok := p.m[k]
		if !ok {
			e.day = day
		}
		e.window = true
		p.m[k] = e
	}
	p.recountOldest(feedID)
	// The fingerprint load keeps, recounted: a scan is fine in a test model.
	var w windowSum
	for k, e := range p.m {
		if e.window && k>>32 == feed {
			w.add(uint32(k))
		}
	}
	p.win[feedID] = w
}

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

// A nil *seenPool must be safe on every method: has, lookup and inWindow →
// false, window → the zero fingerprint, oldestDay → none, load, stamp and
// setWindow → no-op. The fetch tests build fetchRun{…}
// literals with no pool, so an unconditional run.seen.has(...) would nil-panic
// every existing feed test (the seen-pool plan's nil-safety case).
func TestSeenPoolNilSafe(t *testing.T) {
	var p *seenPool
	if p.has(1, 2) {
		t.Error("nil pool has() = true, want false")
	}
	if p.inWindow(1, 2) {
		t.Error("nil pool inWindow() = true, want false")
	}
	if w := p.window(1); w != (windowSum{}) {
		t.Errorf("nil pool window() = %+v, want the zero fingerprint", w)
	}
	if pooled, flagged := p.lookup(1, 2); pooled || flagged {
		t.Errorf("nil pool lookup() = %v, %v; want false, false", pooled, flagged)
	}
	if d, ok := p.oldestDay(1); ok {
		t.Errorf("nil pool oldestDay() = %d, true; want none", d)
	}
	// Must not panic.
	p.load(1, 2, 3, true)
	p.stamp(1, 2, 3)
	p.setWindow(1, []uint32{2}, 3)
}

// The pool mirrors the seen rows' window bit (D92): load copies a row as it
// is and counts a flagged one into its feed's fingerprint (window, what
// SeenWindowSum computes from the rows); stamp moves the day and
// keeps the bit, creating an unflagged entry; setWindow (Tx.SetSeenWindow's
// model) clears the bit on the feed's other flagged entries, flags each hash
// — a new entry at day, an existing one keeping its own — leaves other feeds
// alone, and changes nothing when empty.
func TestSeenPoolWindow(t *testing.T) {
	p := newSeenPool()
	p.load(1, 10, 50, true)
	p.load(1, 11, 51, false)
	p.load(2, 10, 52, true)
	p.load(2, 0xffffffff, 52, true)
	if !p.inWindow(1, 10) || p.inWindow(1, 11) || !p.has(1, 11) {
		t.Fatalf("after load: inWindow(10) %v, inWindow(11) %v, has(11) %v; want true, false, true",
			p.inWindow(1, 10), p.inWindow(1, 11), p.has(1, 11))
	}
	for h, want := range map[uint32][2]bool{10: {true, true}, 11: {true, false}, 12: {false, false}} {
		if pooled, flagged := p.lookup(1, h); [2]bool{pooled, flagged} != want {
			t.Errorf("after load: lookup(1, %d) = %v, %v; want %v", h, pooled, flagged, want)
		}
	}
	for feed, want := range map[int]windowSum{1: {1, 10, 0}, 2: {2, 10 + 0xffffffff, 0xffff * 0xffff}, 3: {}} {
		if w := p.window(feed); w != want {
			t.Errorf("after load: feed %d's window fingerprint = %+v, want %+v", feed, w, want)
		}
	}
	// load keeps each feed's oldest row day, flagged or not (D185).
	for feed, want := range map[int]uint16{1: 50, 2: 52} {
		if d, ok := p.oldestDay(feed); !ok || d != want {
			t.Errorf("after load: feed %d's oldest day = %d, %v; want %d", feed, d, ok, want)
		}
	}
	if d, ok := p.oldestDay(3); ok {
		t.Errorf("feed 3 has no row, but oldestDay = %d", d)
	}
	p.stamp(1, 10, 60)
	p.stamp(1, 12, 60)
	if e := p.m[seenKey(1, 10)]; e != (seenEntry{day: 60, window: true}) {
		t.Errorf("stamped window entry = %+v, want day 60, still flagged", e)
	}
	if e := p.m[seenKey(1, 12)]; e != (seenEntry{day: 60}) {
		t.Errorf("new stamped entry = %+v, want day 60, unflagged", e)
	}

	p.setWindow(1, []uint32{11, 13}, 70)
	want := map[uint64]seenEntry{
		seenKey(1, 10):         {day: 60},               // left the window: bit cleared, day kept
		seenKey(1, 11):         {day: 51, window: true}, // joined: existing day kept
		seenKey(1, 12):         {day: 60},
		seenKey(1, 13):         {day: 70, window: true}, // new: the window's day
		seenKey(2, 10):         {day: 52, window: true}, // another feed's window: untouched
		seenKey(2, 0xffffffff): {day: 52, window: true},
	}
	if len(p.m) != len(want) {
		t.Errorf("pool = %v, want %v", p.m, want)
	}
	for k, w := range want {
		if e := p.m[k]; e != w {
			t.Errorf("entry %#x = %+v, want %+v", k, e, w)
		}
	}

	if w := p.window(1); w != (windowSum{2, 24, 0}) {
		t.Errorf("after setWindow: feed 1's window fingerprint = %+v, want {2 24 0}", w)
	}

	p.setWindow(1, nil, 80)
	if !p.inWindow(1, 11) || !p.inWindow(1, 13) {
		t.Error("an empty setWindow cleared the window, want it kept")
	}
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

// titleHash folds the title (engine.Fold) before hashing, so titles that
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
