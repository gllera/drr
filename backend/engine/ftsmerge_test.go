package engine

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// FTS5's merge policy (D78): the config a fresh store and a Migrate-mode open
// write (D100) and a read-only open never does, MergeFTS's no-more-work
// signal, and store check against another connection's merge and a damaged
// FTS structure.

// ftsConfig reads articles_fts_config's integer rows through a plain
// read-only connection of its own, so the read itself cannot be the writer a
// test looks for.
func ftsConfig(t *testing.T, dir string) map[string]int64 {
	t.Helper()
	db, err := sql.Open("sqlite", "file:"+filepath.Join(dir, FileName)+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	rows, err := db.QueryContext(ctx, `SELECT k, v FROM articles_fts_config`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string]int64{}
	for rows.Next() {
		var k string
		var v int64
		if err := rows.Scan(&k, &v); err != nil {
			t.Fatal(err)
		}
		out[k] = v
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// ftsStructure is the FTS5 structure record (articles_fts_data id 10) as
// bytes: its cookie moves with every config write, its levels with every
// flush and merge.
func ftsStructure(t *testing.T, s *Store) []byte {
	t.Helper()
	var b []byte
	mustRead(t, s, func(tx *Tx) error {
		return tx.tx.QueryRowContext(ctx, `SELECT block FROM articles_fts_data WHERE id = 10`).Scan(&b)
	})
	return b
}

// ftsSegments is the structure record's segment count per level.
func ftsSegments(t *testing.T, s *Store) []int {
	t.Helper()
	var out []int
	for _, l := range decodeFTSStructure(t, ftsStructure(t, s)) {
		out = append(out, l.segs)
	}
	return out
}

// sum adds a level list up.
func sum(xs []int) int {
	n := 0
	for _, x := range xs {
		n += x
	}
	return n
}

// setFTSConfig writes one FTS5 config value by hand, as an operator's
// sqlite3 session (or an older drr) would leave it.
func setFTSConfig(t *testing.T, s *Store, k string, v int) {
	t.Helper()
	exec(t, s, `INSERT INTO articles_fts(articles_fts, rank) VALUES(?, ?)`, k, v)
}

// D78, D100: a fresh store holds articles_fts's automerge and crisismerge
// at the constants from its creation, before any write, and a Migrate-mode
// open (serve startup, `store migrate`) brings them back, writing only what
// differs: on a store already configured the step writes nothing (no config
// row, no structure cookie, no change at all), and a value set by hand is
// put back. A write never runs the step, so a process opened in Existing
// mode leaves a hand-set value alone.
func TestFTSConfigAtCreateAndMigrateOpen(t *testing.T) {
	dir := t.TempDir()
	want := map[string]int64{"automerge": ftsAutomerge, "crisismerge": ftsCrisismerge}

	s := openAt(t, dir, Options{})
	got := ftsConfig(t, dir)
	for k, v := range want {
		if g, ok := got[k]; !ok || g != v {
			t.Errorf("a fresh store before any write: %s = %d (stored: %t), want %d stored (config %v)", k, g, ok, v, got)
		}
	}
	structure := ftsStructure(t, s)
	_ = s.Close()

	// A Migrate-mode open finds the values stored and writes nothing, so the
	// cookie in the structure record stays put.
	s = openAt(t, dir, Options{Mode: Migrate})
	if got := ftsStructure(t, s); !bytes.Equal(got, structure) {
		t.Errorf("a Migrate-mode open of a configured store rewrote the structure record (%x → %x): a redundant config write", structure, got)
	}
	// The step itself on a configured store changes no row at all.
	mustWrite(t, s, func(tx *Tx) error {
		before := totalChanges(t, tx)
		if err := ensureFTSConfig(ctx, tx.tx); err != nil {
			return err
		}
		if after := totalChanges(t, tx); after != before {
			t.Errorf("ensureFTSConfig on a configured store changed %d rows, want 0", after-before)
		}
		return nil
	})

	// A value set by hand (an older drr, a sqlite3 session) is put back, and
	// only that key is written: 2 changed rows, where writing both keys is 4.
	setFTSConfig(t, s, "automerge", 4)
	mustWrite(t, s, func(tx *Tx) error {
		before := totalChanges(t, tx)
		if err := ensureFTSConfig(ctx, tx.tx); err != nil {
			return err
		}
		if n := totalChanges(t, tx) - before; n != 2 {
			t.Errorf("ensureFTSConfig over a hand-set automerge changed %d rows, want 2: that one key's write", n)
		}
		return nil
	})
	if got := ftsConfig(t, dir); got["automerge"] != ftsAutomerge || got["crisismerge"] != ftsCrisismerge {
		t.Errorf("config after the step = %v, want automerge %d and crisismerge %d", got, ftsAutomerge, ftsCrisismerge)
	}

	// Writes leave a hand-set value alone, in this process and in the next
	// one opened in Existing mode.
	setFTSConfig(t, s, "automerge", 4)
	mustWrite(t, s, func(*Tx) error { return nil })
	_ = s.Close()
	s = openAt(t, dir, Options{})
	mustWrite(t, s, func(*Tx) error { return nil })
	_ = s.Close()
	if got := ftsConfig(t, dir); got["automerge"] != 4 {
		t.Errorf("config after writes over a hand-set automerge = %v, want the hand-set 4: only a Migrate-mode open configures", got)
	}
	// The next Migrate-mode open puts it back.
	openAt(t, dir, Options{Mode: Migrate})
	if got := ftsConfig(t, dir); got["automerge"] != ftsAutomerge || got["crisismerge"] != ftsCrisismerge {
		t.Errorf("config after a Migrate-mode open over a hand-set automerge = %v, want automerge %d and crisismerge %d back", got, ftsAutomerge, ftsCrisismerge)
	}
}

// totalChanges is SQLite's total_changes() on the transaction's connection.
func totalChanges(t *testing.T, tx *Tx) int64 {
	t.Helper()
	var n int64
	if err := tx.tx.QueryRowContext(ctx, `SELECT total_changes()`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// D78, Review Focus 1: a process that only reads — `drr art`, `store check`
// without --repair, MCP reads, all an Open in Existing mode followed by read
// transactions — never writes the FTS5 config, even on a store whose config
// differs from the constants: drr.db's bytes and mtime are unchanged, its
// WAL holds no frame while the store is open, and the hand-set values stay.
func TestReadOnlyOpenNeverWritesFTSConfig(t *testing.T) {
	dir := t.TempDir()
	s := openAt(t, dir, Options{})
	feed := addFeed(t, s, "https://example.com/feed")
	phase(t, s, 1000, feed, "alpha beta gamma", "beta gamma delta", "gamma delta epsilon")
	setFTSConfig(t, s, "automerge", 4)
	setFTSConfig(t, s, "crisismerge", 4)
	_ = s.Close()

	db := filepath.Join(dir, FileName)
	sumBefore, mtimeBefore := fileSum(t, db)
	time.Sleep(10 * time.Millisecond) // a write in the same clock tick could keep the mtime

	s, err := Open(ctx, dir, Options{})
	if err != nil {
		t.Fatal(err)
	}
	m, ok := BuildMatch("gamma")
	if !ok {
		t.Fatal("BuildMatch refused")
	}
	var cards []Card
	mustRead(t, s, func(tx *Tx) error {
		pg, err := tx.SearchPage(ctx, m, searchAt(unscoped, AtNewest, 0, MaxPageLimit))
		cards = pg.Cards
		return err
	})
	if len(cards) != 3 {
		t.Fatalf("search = %v, want the three articles", cards)
	}
	if rep := checkOf(t, s); !rep.OK() {
		t.Fatalf("store check: %v", rep.Errors)
	}
	if fi, err := os.Stat(db + "-wal"); err == nil && fi.Size() != 0 {
		t.Errorf("the WAL holds %d bytes while a read-only process has the store open, want none", fi.Size())
	} else if err != nil && !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	sumAfter, mtimeAfter := fileSum(t, db)
	if sumAfter != sumBefore || !mtimeAfter.Equal(mtimeBefore) {
		t.Errorf("drr.db changed under a read-only open (sha256 %x → %x, mtime %v → %v)", sumBefore, sumAfter, mtimeBefore, mtimeAfter)
	}
	if got := ftsConfig(t, dir); got["automerge"] != 4 || got["crisismerge"] != 4 {
		t.Errorf("config after a read-only open = %v, want the hand-set 4 and 4", got)
	}
}

// fileSum is a file's sha256 and mtime.
func fileSum(t *testing.T, path string) ([32]byte, time.Time) {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return sha256.Sum256(b), fi.ModTime()
}

// D78: MergeFTS's "more" is FTS5's own contract (fts5.html, the 'merge'
// command): a round that leaves total_changes() less than two above where it
// started did no work, and the next would find none. An index with no
// segment, and one whose single segment has nothing to merge, answer false
// and keep their structure record byte for byte.
func TestMergeFTSReportsNoMoreWorkOnOneSegment(t *testing.T) {
	s := openT(t, Options{})
	more, err := s.MergeFTS(ctx, 64)
	if err != nil || more {
		t.Fatalf("MergeFTS on an empty index = %v, %v; want false, nil", more, err)
	}
	feed := addFeed(t, s, "https://example.com/feed")
	phase(t, s, 1000, feed, "one title", "two titles", "three titles")
	if segs := ftsSegments(t, s); sum(segs) != 1 {
		t.Fatalf("segments per level = %v, want one segment", segs)
	}
	before := ftsStructure(t, s)
	more, err = s.MergeFTS(ctx, 64)
	if err != nil || more {
		t.Fatalf("MergeFTS on one segment = %v, %v; want false, nil", more, err)
	}
	if after := ftsStructure(t, s); !bytes.Equal(after, before) {
		t.Errorf("a round with no work rewrote the structure record (%x → %x)", before, after)
	}
}

// D78: with automerge off, every write that indexes a title leaves its own
// level-0 segment; a merge round merges a level holding usermerge (4) of
// them into one, reports more, and the round after it reports none.
func TestMergeFTSMergesALevelThenReportsNoMore(t *testing.T) {
	s := openT(t, Options{})
	feed := addFeed(t, s, "https://example.com/feed")
	for i := range 4 {
		phase(t, s, int64(1000+i), feed, fmt.Sprintf("title %d", i))
	}
	if segs := ftsSegments(t, s); !slices.Equal(segs, []int{4}) {
		t.Fatalf("segments per level = %v, want 4 on level 0: automerge is off", segs)
	}
	more, err := s.MergeFTS(ctx, 64)
	if err != nil || !more {
		t.Fatalf("first round = %v, %v; want true, nil (it merged)", more, err)
	}
	if segs := ftsSegments(t, s); sum(segs) != 1 {
		t.Errorf("segments per level after the merge = %v, want one", segs)
	}
	if more, err := s.MergeFTS(ctx, 64); err != nil || more {
		t.Fatalf("second round = %v, %v; want false, nil", more, err)
	}
}

// ftsLevel is one level of the FTS5 structure record: its segment count and
// the input segments of a merge in progress.
type ftsLevel struct{ segs, merge int }

// decodeFTSStructure decodes FTS5's structure record (articles_fts_data id
// 10; sqlite's fts5_index.c, "Structure Records"): a 4-byte cookie, the V2
// marker FF 00 00 01 (a contentless_delete index writes V2), then varints —
// levels, segments, the write counter, and per level the merge's input
// count, the segment count and per segment its id, first and last leaf page
// and, in V2, two origin counters, the tombstone page count and the
// tombstoned and total entry counts. Tests only: drr itself never reads it.
func decodeFTSStructure(t *testing.T, b []byte) []ftsLevel {
	t.Helper()
	if len(b) < 8 {
		t.Fatalf("structure record of %d bytes", len(b))
	}
	i, per := 4, 3
	if b[4] == 0xff && b[5] == 0 && b[6] == 0 && b[7] == 1 {
		i, per = 8, 8
	}
	next := func() int {
		v, n := sqliteVarint(b[i:])
		i += n
		return int(v)
	}
	nLevel := next()
	_ = next() // total segments
	_ = next() // write counter
	out := make([]ftsLevel, nLevel)
	for l := range out {
		out[l].merge = next()
		out[l].segs = next()
		for range out[l].segs * per {
			next()
		}
	}
	return out
}

// sqliteVarint decodes one SQLite varint (big-endian, 1–9 bytes, the ninth
// contributing all 8 bits).
func sqliteVarint(b []byte) (uint64, int) {
	var v uint64
	for i := range 8 {
		v = v<<7 | uint64(b[i]&0x7f)
		if b[i]&0x80 == 0 {
			return v, i + 1
		}
	}
	return v<<8 | uint64(b[8]), 9
}

// D78: PRAGMA integrity_check runs FTS5's integrity check over the index
// structure the connection cached, which FTS5 re-validates only when a
// cursor opens or a write begins. A read connection that cached it before
// another connection's merge removed segments would report "corruption found
// reading blob" on a sound index; Check refreshes it first.
func TestCheckSeesAnotherConnectionsMerge(t *testing.T) {
	s := openT(t, Options{})
	a := addFeed(t, s, "https://example.com/a")
	b := addFeed(t, s, "https://example.com/b")
	var arts []ArticleData
	for i := range 5 {
		arts = append(arts, ArticleData{FeedID: a, Title: fmt.Sprint("a ", i), Content: "c"})
	}
	appendAt(t, s, 1000, nil, append(arts, ArticleData{FeedID: b, Title: "b", Content: "c"})...)
	mustWrite(t, s, func(tx *Tx) error { _, err := tx.DeleteFeedBatch(ctx, a, 10); return err })
	requireClean(t, s) // the read connection caches the structure: one segment, five tombstones
	more, err := s.MergeFTS(ctx, 64)
	if err != nil || !more {
		t.Fatalf("MergeFTS = %v, %v; want the tombstoned segment rewritten", more, err)
	}
	requireClean(t, s)
}

// The refresh before integrity_check does not hide a damaged index: a
// structure record naming a segment whose pages are gone is still a report
// line.
func TestCheckReportsADamagedFTSStructure(t *testing.T) {
	s := openT(t, Options{})
	feed := addFeed(t, s, "https://example.com/feed")
	phase(t, s, 1000, feed, "one", "two")
	// Cookie 0, V2; one level, one segment, write counter 0; level 0: no
	// merge, one segment — id 5, leaves 1..1, origins 1..1, no tombstone
	// page, 0 of 2 entries tombstoned. Segment 5 has no pages.
	exec(t, s, `UPDATE articles_fts_data SET block = unhex('00000000ff00000101010000010501010101000002') WHERE id = 10`)
	r := checkOf(t, s)
	if r.OK() || len(r.Errors) == 0 || !strings.Contains(r.Errors[0], "integrity_check: fts5") {
		t.Fatalf("Check over a dangling FTS structure record = %v, want an integrity_check error", r.Errors)
	}
}
