package main

import (
	"context"
	"slices"
	"testing"
	"time"

	"drr/engine"
	"drr/internal/jsonx"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// drr_feed_health (D93): the status grading (the reader's, D85), the report and
// its unread count, and the tool.

func TestFeedStatus(t *testing.T) {
	const now = int64(10_000_000)
	for _, tc := range []struct {
		name        string
		err         string
		streak      int
		lastOK      int64
		status, sev string
	}{
		{"error text", "boom", 0, now, "error", "crit"},
		{"error beats age", "boom", 0, now - 20*86400, "error", "crit"},
		{"streak 2", "", 2, now, "healthy", ""},
		{"streak 3", "", 3, now, "error", "crit"},
		{"3d minus 1s", "", 0, now - (3*86400 - 1), "healthy", ""},
		{"3d", "", 0, now - 3*86400, "stale", "warn"},
		{"14d minus 1s", "", 0, now - (14*86400 - 1), "stale", "warn"},
		{"14d", "", 0, now - 14*86400, "stale", "crit"},
		{"never", "", 0, 0, "never_fetched", "warn"},
		{"never with streak 2", "", 2, 0, "never_fetched", "warn"},
		{"fresh", "", 0, now, "healthy", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st, sev := feedStatus(tc.err, tc.streak, tc.lastOK, now)
			if st != tc.status || sev != tc.sev {
				t.Fatalf("feedStatus = %q/%q, want %q/%q", st, sev, tc.status, tc.sev)
			}
		})
	}
}

// seedHealthFeeds adds one feed of each status, the vitals written through
// the engine's UpdateFeed as the fetch path does. Ids: 0 healthy, 1 error,
// 2 stale warn, 3 stale crit, 4 never fetched, 5 streak 3 without error text.
func seedHealthFeeds(t *testing.T, now int64) {
	t.Helper()
	db, _ := setupTestDB(t)
	for _, u := range []string{"a", "b", "c", "d", "e", "f"} {
		seedFeed(t, db, &Feed{Title: "Feed " + u, URL: "https://example.com/" + u})
	}
	i64 := func(v int64) *int64 { return &v }
	str := func(v string) *string { return &v }
	num := func(v int) *int { return &v }
	patches := map[int]engine.FeedPatch{
		0: {LastOK: i64(now - 60)},
		1: {LastOK: i64(now - 60), FetchError: str("boom"), FailStreak: num(1)},
		2: {LastOK: i64(now - 4*86400)},
		3: {LastOK: i64(now - 15*86400)},
		5: {LastOK: i64(now - 60), FailStreak: num(3)},
	}
	err := withDB(true, func(ctx context.Context, db *DB) error {
		for id, p := range patches {
			if err := db.tx.UpdateFeed(ctx, id, p); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("seed vitals: %v", err)
	}
}

func ids(fs []feedHealthFeed) []int {
	out := []int{}
	for _, f := range fs {
		out = append(out, f.ID)
	}
	return out
}

func TestFeedHealthReport(t *testing.T) {
	now := time.Now().Unix()
	seedHealthFeeds(t, now)

	out, err := feedHealth(ctx, feedHealthIn{}, now)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := ids(out.Feeds), []int{1, 3, 5, 2, 4}; !slices.Equal(got, want) {
		t.Fatalf("default ids = %v, want %v (crit then warn, by id)", got, want)
	}
	if out.Now != now || out.Counts != (feedHealthCounts{Healthy: 1, Error: 2, Stale: 2, NeverFetched: 1}) {
		t.Fatalf("now/counts = %d/%+v", out.Now, out.Counts)
	}

	all, err := feedHealth(ctx, feedHealthIn{IncludeHealthy: true}, now)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := ids(all.Feeds), []int{1, 3, 5, 2, 4, 0}; !slices.Equal(got, want) {
		t.Fatalf("include_healthy ids = %v, want %v", got, want)
	}
	if f := all.Feeds[0]; f.Error != "boom" || f.FailStreak != 1 || f.Status != "error" || f.Title != "Feed b" || f.URL != "https://example.com/b" {
		t.Fatalf("feed 1 = %+v", f)
	}

	one, err := feedHealth(ctx, feedHealthIn{FeedIDs: []int{0, 4}, IncludeHealthy: true}, now)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := ids(one.Feeds), []int{4, 0}; !slices.Equal(got, want) {
		t.Fatalf("feed_ids ids = %v, want %v", got, want)
	}
	if one.Counts != (feedHealthCounts{Healthy: 1, NeverFetched: 1}) {
		t.Fatalf("narrowed counts = %+v", one.Counts)
	}
}

// Unread comes from the reader's state: feed 4 holds two articles, one read.
func TestFeedHealthUnreadCount(t *testing.T) {
	now := time.Now().Unix()
	seedHealthFeeds(t, now)
	f4 := reopenDB(t).Feeds()[4]
	putArticles(t,
		&Item{Feed: f4, Title: "x0", Content: "c", Link: "l0", Published: 1},
		&Item{Feed: f4, Title: "x1", Content: "c", Link: "l1", Published: 2},
	)
	err := withDB(true, func(ctx context.Context, db *DB) error {
		_, err := db.tx.MarkRead(ctx, []int64{0}, true)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	out, err := feedHealth(ctx, feedHealthIn{FeedIDs: []int{4}}, now)
	if err != nil || len(out.Feeds) != 1 || out.Feeds[0].Total != 2 || out.Feeds[0].Unread != 1 {
		t.Fatalf("out = %+v, err = %v", out, err)
	}
}

// The health readout carries the store's count of articles the category
// sorter gave up on (the categories design §4, D136), over MCP
// too.
func TestFeedHealthCarriesTheUnsortableCount(t *testing.T) {
	sortFixture(t, 3, "offers")
	tv := treeVersion(t)
	err := withDB(true, func(ctx context.Context, db *DB) error {
		for range engine.SortMissLimit {
			if _, _, _, err := db.Tx().RecordMisses(ctx, tv, []int64{2, 0}, nil, nil); err != nil {
				return err
			}
		}
		_, _, _, err := db.Tx().RecordMisses(ctx, tv, []int64{1}, nil, nil) // one miss: pending, not unsortable
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	out, err := feedHealth(ctx, feedHealthIn{}, time.Now().Unix())
	if err != nil || out.Unsortable != 2 {
		t.Fatalf("unsortable = %d, %v; want 2", out.Unsortable, err)
	}
	cs := mcpSessionWith(t, addHealthTools)
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "drr_feed_health", Arguments: map[string]any{}})
	if err != nil || res.IsError {
		t.Fatalf("CallTool: %v %+v", err, res)
	}
	var v map[string]any
	if err := jsonx.Unmarshal([]byte(rawJSON(t, res.StructuredContent)), &v); err != nil {
		t.Fatal(err)
	}
	if v["unsortable"] != float64(2) {
		t.Fatalf("drr_feed_health's unsortable = %v, want 2", v["unsortable"])
	}
}

func TestMCPFeedHealth(t *testing.T) {
	seedHealthFeeds(t, time.Now().Unix())
	cs := mcpSessionWith(t, addHealthTools)
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "drr_feed_health", Arguments: map[string]any{}})
	if err != nil || res.IsError {
		t.Fatalf("CallTool: %v %+v", err, res)
	}
	var out feedHealthOut
	if err := jsonx.Unmarshal([]byte(rawJSON(t, res.StructuredContent)), &out); err != nil {
		t.Fatal(err)
	}
	if got, want := ids(out.Feeds), []int{1, 3, 5, 2, 4}; !slices.Equal(got, want) {
		t.Fatalf("ids = %v, want %v", got, want)
	}
	if out.Counts != (feedHealthCounts{Healthy: 1, Error: 2, Stale: 2, NeverFetched: 1}) {
		t.Fatalf("counts = %+v", out.Counts)
	}
	tools, err := cs.ListTools(ctx, nil)
	if err != nil || len(tools.Tools) != 1 || tools.Tools[0].Name != "drr_feed_health" {
		t.Fatalf("tools = %+v, %v", tools, err)
	}
	a := tools.Tools[0].Annotations
	if !a.ReadOnlyHint || a.DestructiveHint == nil || *a.DestructiveHint || a.OpenWorldHint == nil || *a.OpenWorldHint {
		t.Fatalf("annotations = %+v", a)
	}
}
