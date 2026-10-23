package main

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"testing"

	"drr/engine"
	"drr/internal/jsonx"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The mark tools (D93): drr_mark_read, drr_mark_lane_read (the reader's lane
// tokens) and drr_save, each in one write session, and over the wire.

// seedMarkStore seeds feeds a (tag "x"), b (tag "x") and c (tag "y") with two
// articles each, interleaved so ids 0..5 alternate feeds: a b c a b c.
func seedMarkStore(t *testing.T) (a, b, c *Feed) {
	t.Helper()
	db, _ := setupTestDB(t)
	a = &Feed{Title: "A", URL: "https://example.com/a", Tag: "x"}
	b = &Feed{Title: "B", URL: "https://example.com/b", Tag: "x"}
	c = &Feed{Title: "C", URL: "https://example.com/c", Tag: "y"}
	seedFeed(t, db, a)
	seedFeed(t, db, b)
	seedFeed(t, db, c)
	putArticles(t,
		&Item{Feed: a, Title: "a0", Content: "x", Link: "https://example.com/a0"},
		&Item{Feed: b, Title: "b0", Content: "x", Link: "https://example.com/b0"},
		&Item{Feed: c, Title: "c0", Content: "x", Link: "https://example.com/c0"},
		&Item{Feed: a, Title: "a1", Content: "x", Link: "https://example.com/a1"},
		&Item{Feed: b, Title: "b1", Content: "x", Link: "https://example.com/b1"},
		&Item{Feed: c, Title: "c1", Content: "x", Link: "https://example.com/c1"},
	)
	return a, b, c
}

// readIDs returns the ids of every read article, ascending.
func readIDs(t *testing.T) []int64 {
	t.Helper()
	var out []int64
	err := withDBCtx(ctx, false, func(ctx context.Context, db *DB) error {
		page, err := db.Tx().ListPage(ctx, engine.PageQuery{
			Lane:   engine.Lane{Kind: engine.LaneAll},
			Cursor: engine.Cursor{Kind: engine.CursorAt, Anchor: engine.AtNewest},
			Limit:  100,
		})
		if err != nil {
			return err
		}
		for _, c := range slices.Backward(page.Cards) {
			if c.Read {
				out = append(out, c.ID)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("readIDs: %v", err)
	}
	return out
}

func markRead(t *testing.T, ids []int64, read bool) markReadOut {
	t.Helper()
	_, out, err := mcpMarkRead(ctx, nil, markReadIn{IDs: ids, Read: read})
	if err != nil {
		t.Fatalf("mcpMarkRead(%v, %v): %v", ids, read, err)
	}
	return out
}

func TestMCPMarkReadFlipsAndLeavesOthers(t *testing.T) {
	seedMarkStore(t)
	r1 := markRead(t, []int64{0, 2}, true)
	if r1.Changed != 2 {
		t.Fatalf("changed = %d, want 2 (id 0 is valid)", r1.Changed)
	}
	if got := readIDs(t); len(got) != 2 || got[0] != 0 || got[1] != 2 {
		t.Fatalf("read = %v, want [0 2]", got)
	}
	// Re-marking changes nothing; unknown ids are ignored.
	r2 := markRead(t, []int64{0, 999}, true)
	if r2.Changed != 0 || r2.RGen <= r1.RGen {
		t.Fatalf("again: %+v after %+v, want changed 0 and a higher rgen", r2, r1)
	}
	r3 := markRead(t, []int64{0}, false)
	if r3.Changed != 1 || r3.RGen <= r2.RGen {
		t.Fatalf("unread: %+v after %+v", r3, r2)
	}
	if got := readIDs(t); len(got) != 1 || got[0] != 2 {
		t.Fatalf("read = %v, want [2]", got)
	}
}

func TestMCPMarkReadRefusesEmptyAndTooManyIDs(t *testing.T) {
	seedMarkStore(t)
	for name, ids := range map[string][]int64{"empty": {}, "nil": nil, "too many": make([]int64, mcpMarkMaxIDs+1)} {
		if _, _, err := mcpMarkRead(ctx, nil, markReadIn{IDs: ids, Read: true}); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
	if _, _, err := mcpMarkRead(ctx, nil, markReadIn{IDs: make([]int64, mcpMarkMaxIDs), Read: true}); err != nil {
		t.Errorf("exactly %d ids: %v", mcpMarkMaxIDs, err)
	}
}

func markLane(t *testing.T, lane string, upto *int64) (markLaneOut, error) {
	t.Helper()
	_, out, err := mcpMarkLaneRead(ctx, nil, markLaneIn{Lane: lane, Upto: upto})
	return out, err
}

func TestMCPMarkLaneRead(t *testing.T) {
	a, _, _ := seedMarkStore(t)
	// A feed lane with no upto marks every member.
	out, err := markLane(t, "f:"+itoa(a.id), nil)
	if err != nil || out.Changed != 2 || out.Upto != 5 {
		t.Fatalf("f:a: %+v, %v; want changed 2, upto 5", out, err)
	}
	if got := readIDs(t); len(got) != 2 || got[0] != 0 || got[1] != 3 {
		t.Fatalf("read = %v, want [0 3]", got)
	}
	// A tag lane marks that tag's feeds only (b: ids 1, 4; a's already read).
	out2, err := markLane(t, "t:x", nil)
	if err != nil || out2.Changed != 2 || out2.RGen <= out.RGen {
		t.Fatalf("t:x: %+v, %v", out2, err)
	}
	if got := readIDs(t); len(got) != 4 {
		t.Fatalf("read = %v, want 4 ids (c untouched)", got)
	}
	// upto bounds the mark: c0 (id 2) only.
	two := int64(2)
	out3, err := markLane(t, "all", &two)
	if err != nil || out3.Changed != 1 || out3.Upto != 2 {
		t.Fatalf("all upto 2: %+v, %v", out3, err)
	}
	// An unknown feed marks nothing.
	out4, err := markLane(t, "f:999", nil)
	if err != nil || out4.Changed != 0 {
		t.Fatalf("f:999: %+v, %v", out4, err)
	}
}

func TestMCPMarkLaneReadEmptyStore(t *testing.T) {
	setupTestDB(t)
	out, err := markLane(t, "all", nil)
	if err != nil || out.Changed != 0 || out.Upto != -1 {
		t.Fatalf("all on empty store: %+v, %v; want nothing changed and upto -1", out, err)
	}
}

func TestMCPMarkLaneReadRefusesBadLanes(t *testing.T) {
	seedMarkStore(t)
	for _, lane := range []string{"f:x", "saved", "search", "", "nope"} {
		if _, err := markLane(t, lane, nil); err == nil {
			t.Errorf("lane %q: want an error", lane)
		}
	}
	if got := readIDs(t); len(got) != 0 {
		t.Fatalf("read = %v after refusals, want none", got)
	}
}

func TestMCPSaveFlipsAndRefusesMissing(t *testing.T) {
	seedMarkStore(t)
	_, s1, err := mcpSave(ctx, nil, saveIn{ID: 0, Saved: true})
	if err != nil || !s1.Saved || s1.ID != 0 {
		t.Fatalf("save 0: %+v, %v", s1, err)
	}
	if n := savedCount(t); n != 1 {
		t.Fatalf("saved = %d, want 1", n)
	}
	_, s2, err := mcpSave(ctx, nil, saveIn{ID: 0, Saved: false})
	if err != nil || s2.Saved || s2.RGen <= s1.RGen {
		t.Fatalf("unsave: %+v, %v after %+v", s2, err, s1)
	}
	if n := savedCount(t); n != 0 {
		t.Fatalf("saved = %d, want 0", n)
	}
	before := markRead(t, []int64{999}, true).RGen
	_, _, err = mcpSave(ctx, nil, saveIn{ID: 999, Saved: true})
	if err == nil || !strings.Contains(err.Error(), "no article has this id") {
		t.Fatalf("save 999: %v", err)
	}
	if after := markRead(t, []int64{999}, true).RGen; after != before+1 {
		t.Fatalf("rgen %d -> %d: the refused save must write nothing", before, after)
	}
}

func savedCount(t *testing.T) int {
	t.Helper()
	n := 0
	err := withDBCtx(ctx, false, func(ctx context.Context, db *DB) error {
		page, err := db.Tx().ListSaved(ctx)
		n = len(page.Cards)
		return err
	})
	if err != nil {
		t.Fatalf("savedCount: %v", err)
	}
	return n
}

func itoa(i int) string { b, _ := jsonx.Marshal(i); return string(b) }

func TestMCPMarkToolsOverTheWire(t *testing.T) {
	a, _, _ := seedMarkStore(t)
	cs := mcpSessionWith(t, addMarkTools)
	tools, err := cs.ListTools(ctx, nil)
	if err != nil || len(tools.Tools) != 3 {
		t.Fatalf("ListTools: %v, %d tools; want 3", err, len(tools.Tools))
	}
	for _, tl := range tools.Tools {
		an := tl.Annotations
		if an == nil || an.DestructiveHint == nil || an.OpenWorldHint == nil || *an.OpenWorldHint || !an.IdempotentHint || an.ReadOnlyHint {
			t.Errorf("%s annotations = %+v", tl.Name, an)
		}
		wantDestructive := tl.Name == "drr_mark_lane_read"
		if an != nil && an.DestructiveHint != nil && *an.DestructiveHint != wantDestructive {
			t.Errorf("%s destructive = %v", tl.Name, *an.DestructiveHint)
		}
	}
	call := func(name string, args map[string]any) map[string]any {
		t.Helper()
		res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
		if err != nil || res.IsError {
			t.Fatalf("%s: %v %s", name, err, rawJSON(t, res))
		}
		var m map[string]any
		if err := jsonx.Unmarshal([]byte(rawJSON(t, res.StructuredContent)), &m); err != nil {
			t.Fatal(err)
		}
		return m
	}
	if m := call("drr_mark_read", map[string]any{"ids": []int64{1}, "read": true}); m["changed"] != float64(1) {
		t.Fatalf("mark_read: %v", m)
	}
	if m := call("drr_mark_lane_read", map[string]any{"lane": "f:" + itoa(a.id)}); m["changed"] != float64(2) || m["upto"] != float64(5) {
		t.Fatalf("mark_lane_read: %v", m)
	}
	if m := call("drr_save", map[string]any{"id": 2, "saved": true}); m["saved"] != true || m["id"] != float64(2) {
		t.Fatalf("save: %v", m)
	}
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "drr_save", Arguments: map[string]any{"id": 77, "saved": true}})
	if err != nil || !res.IsError {
		t.Fatalf("save missing: %v %+v; want a tool error", err, res)
	}
}

// A category lane (c:<id>, c:none) marks that branch's articles, or the ones in
// no branch, exactly like the other ordered lanes (D136).
func TestMCPMarkLaneReadCategory(t *testing.T) {
	seedMarkStore(t)
	br := addBranches(t, "world")
	sortInto(t, map[int64][]int64{0: {br["world"]}, 1: {br["world"]}, 2: nil, 3: {br["world"]}, 4: nil, 5: nil})
	out, err := markLane(t, "c:"+strconv.FormatInt(br["world"], 10), nil)
	if err != nil || out.Changed != 3 {
		t.Fatalf("c:world: %+v, %v; want 3 changed", out, err)
	}
	if got := readIDs(t); !slices.Equal(got, []int64{0, 1, 3}) {
		t.Fatalf("read = %v, want [0 1 3]", got)
	}
	four := int64(4)
	out, err = markLane(t, "c:none", &four)
	if err != nil || out.Changed != 2 {
		t.Fatalf("c:none upto 4: %+v, %v; want 2 changed (ids 2, 4)", out, err)
	}
	if got := readIDs(t); !slices.Equal(got, []int64{0, 1, 2, 3, 4}) {
		t.Fatalf("read = %v, want [0 1 2 3 4]", got)
	}
	// An unknown branch marks nothing.
	if out, err = markLane(t, "c:999", nil); err != nil || out.Changed != 0 {
		t.Fatalf("c:999: %+v, %v", out, err)
	}
	if _, err := markLane(t, "c:-1", nil); err == nil {
		t.Error("c:-1 must be refused: the lane is spelled c:none")
	}
}
