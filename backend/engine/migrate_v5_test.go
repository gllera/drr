package engine

import (
	"encoding/binary"
	"fmt"
	"maps"
	"strings"
	"testing"
)

// D92 (Review Focus 4): migration 5 turns each feed's bg blob into window
// rows. A bg hash that already has a seen row keeps its day and gains the
// bit; one without a row gets day 0; an unflagged row stays unflagged; and
// feeds.bg is gone.
func TestMigrateV5MovesBgIntoWindowRows(t *testing.T) {
	dir := t.TempDir()
	full := migrations
	t.Cleanup(func() { migrations = full })
	migrations = full[:4]
	s4 := openAt(t, dir, Options{})
	a := addFeed(t, s4, "https://a.example/f")
	b := addFeed(t, s4, "https://b.example/f")
	var bg []byte
	for _, h := range []uint32{10, 20} {
		bg = binary.LittleEndian.AppendUint32(bg, h)
	}
	mustWrite(t, s4, func(tx *Tx) error {
		for _, q := range []struct {
			sql  string
			args []any
		}{
			{`UPDATE feeds SET bg = ? WHERE id = ?`, []any{bg, a}},
			{`INSERT INTO seen(feed_id, hash, day) VALUES (?, 20, 100)`, []any{a}},
			{`INSERT INTO seen(feed_id, hash, day) VALUES (?, 30, 100)`, []any{b}},
		} {
			if _, err := tx.tx.ExecContext(ctx, q.sql, q.args...); err != nil {
				return err
			}
		}
		return nil
	})
	if v := queryInt(t, s4, `PRAGMA user_version`); v != 4 {
		t.Fatalf("premise: user_version = %d, want 4", v)
	}
	if err := s4.Close(); err != nil {
		t.Fatal(err)
	}
	migrations = full

	logs := captureSlog(t)
	s := openAt(t, dir, Options{Mode: Migrate})
	if v := queryInt(t, s, `PRAGMA user_version`); v != 5 {
		t.Errorf("user_version = %d, want 5", v)
	}
	if want := `msg="migrating seen: the boundary snapshot becomes window rows" feeds=1 rows=2`; !strings.Contains(logs.String(), want) {
		t.Errorf("the migration did not log %q:\n%s", want, logs.String())
	}
	got := seenRows(t, s, a, b)
	want := map[int]map[uint32]seenRow{
		a: {10: {0, true}, 20: {100, true}},
		b: {30: {100, false}},
	}
	if len(got) != len(want) {
		t.Errorf("seen feeds = %v, want %v", got, want)
	}
	for f, rows := range want {
		if !maps.Equal(got[f], rows) {
			t.Errorf("feed %d seen = %v, want %v", f, got[f], rows)
		}
	}
	if n := queryInt(t, s, `SELECT count(*) FROM pragma_table_info('feeds') WHERE name = 'bg'`); n != 0 {
		t.Error("feeds still has a bg column")
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	logs.Reset()
	openAt(t, dir, Options{Mode: Migrate})
	if strings.Contains(logs.String(), "migrating") {
		t.Errorf("a third open migrated again:\n%s", logs.String())
	}
}

// D92: migration 5 survives a malformed bg blob. A blob whose length is not a
// multiple of 4 is no u32 array: the migration warns, naming the feed and the
// length, writes no window rows for that feed, carries on with the others and
// still drops the column, so the new binary opens the store. Its info line
// counts what it wrote.
func TestMigrateV5SkipsAMalformedBg(t *testing.T) {
	dir := t.TempDir()
	full := migrations
	t.Cleanup(func() { migrations = full })
	migrations = full[:4]
	s4 := openAt(t, dir, Options{})
	bad := addFeed(t, s4, "https://bad.example/f")
	good := addFeed(t, s4, "https://good.example/f")
	var bg []byte
	for _, h := range []uint32{10, 20} {
		bg = binary.LittleEndian.AppendUint32(bg, h)
	}
	mustWrite(t, s4, func(tx *Tx) error {
		if _, err := tx.tx.ExecContext(ctx, `UPDATE feeds SET bg = ? WHERE id = ?`, make([]byte, 7), bad); err != nil {
			return err
		}
		_, err := tx.tx.ExecContext(ctx, `UPDATE feeds SET bg = ? WHERE id = ?`, bg, good)
		return err
	})
	if err := s4.Close(); err != nil {
		t.Fatal(err)
	}
	migrations = full

	logs := captureSlog(t)
	s, err := Open(ctx, dir, Options{Mode: Migrate})
	if err != nil {
		t.Fatalf("open over a malformed bg: %v, want the migration to carry on", err)
	}
	t.Cleanup(func() { _ = s.Close() })
	if v := queryInt(t, s, `PRAGMA user_version`); v != 5 {
		t.Errorf("user_version = %d, want 5", v)
	}
	if want := fmt.Sprintf(`level=WARN msg="migrating seen: a malformed bg, its feed gets no window rows" feed=%d bytes=7`, bad); !strings.Contains(logs.String(), want) {
		t.Errorf("the migration did not warn %q:\n%s", want, logs.String())
	}
	if want := `msg="migrating seen: the boundary snapshot becomes window rows" feeds=1 rows=2`; !strings.Contains(logs.String(), want) {
		t.Errorf("the migration did not log %q:\n%s", want, logs.String())
	}
	got := seenRows(t, s, bad, good)
	if len(got[bad]) != 0 {
		t.Errorf("the malformed feed's seen = %v, want no rows", got[bad])
	}
	if want := map[uint32]seenRow{10: {0, true}, 20: {0, true}}; !maps.Equal(got[good], want) {
		t.Errorf("the valid feed's seen = %v, want %v", got[good], want)
	}
	if n := queryInt(t, s, `SELECT count(*) FROM pragma_table_info('feeds') WHERE name = 'bg'`); n != 0 {
		t.Error("feeds still has a bg column")
	}
}
