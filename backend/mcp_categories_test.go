package main

import (
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"drr/internal/jsonx"
)

// Over MCP nothing about the Claude API is visible (design §6.2): drr_overview
// carries no model, while GET /api/overview keeps it for the reader's dialog.
func TestMCPOverviewHidesTheSortingModel(t *testing.T) {
	setupTestDB(t)
	fake := newFakeMessages(t, sortAnswer(t, everyArticle("x")))
	s := newTestSorter(t, fake.srv.URL, 10)
	setProcSorter(t, s)
	if s.cls.model == "" {
		t.Fatal("test sorter has no model")
	}

	var api overviewView
	if err := jsonx.Unmarshal(doReq(t, newMux(), "GET", "/api/overview", "").Body.Bytes(), &api); err != nil {
		t.Fatal(err)
	}
	if api.Sorting == nil || !api.Sorting.Enabled || api.Sorting.Model != s.cls.model {
		t.Fatalf("/api/overview sorting = %+v, want model %q", api.Sorting, s.cls.model)
	}

	cs := mcpSession(t)
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "drr_overview"})
	if err != nil || res.IsError {
		t.Fatalf("drr_overview: %v %+v", err, res)
	}
	raw := rawJSON(t, res.StructuredContent)
	if strings.Contains(raw, s.cls.model) {
		t.Errorf("drr_overview shows the model %q: %s", s.cls.model, raw)
	}
	var got overviewOut
	if err := jsonx.Unmarshal([]byte(raw), &got); err != nil {
		t.Fatal(err)
	}
	if got.Store.Sorting == nil || !got.Store.Sorting.Enabled || got.Store.Sorting.Model != "" {
		t.Errorf("drr_overview sorting = %+v, want enabled with no model", got.Store.Sorting)
	}
}

// The MCP tree edits ask the sorter for a round, exactly where the admin
// routes do (D136): an add, an update and a removal each move the
// tree, which makes the window's articles candidates again, so the re-sort
// starts at once rather than at the next fetch cycle. No fetch cycle runs
// here: each round below is the edit's.
func TestMCPCategoryEditsKickTheSorter(t *testing.T) {
	sortFixture(t, 2)
	// An empty answer is valid under any tree: No category.
	fake := newFakeMessages(t, sortAnswer(t, func(sortArticle) []string { return []string{} }))
	s := newTestSorter(t, fake.srv.URL, 10)
	setProcSorter(t, s)
	runSorter(t, s)
	cs := mcpSessionWith(t, addCategoryTools)
	rounds := func(n int, after string) {
		t.Helper()
		eventually(t, after+"'s round", func() bool { return len(fake.requests()) == n })
	}

	var world, spain setCategoryOut
	if e := callConfig(t, cs, "drr_set_category", map[string]any{"name": "world"}, &world); e != "" {
		t.Fatal(e)
	}
	rounds(1, "the add")
	if e := callConfig(t, cs, "drr_set_category", map[string]any{"id": world.ID, "description": "News from abroad"}, nil); e != "" {
		t.Fatal(e)
	}
	rounds(2, "the update")
	if e := callConfig(t, cs, "drr_set_category", map[string]any{"name": "spain"}, &spain); e != "" {
		t.Fatal(e)
	}
	rounds(3, "the second add")
	var rm removeCategoryOut
	if e := callConfig(t, cs, "drr_remove_category", map[string]any{"id": world.ID}, &rm); e != "" {
		t.Fatal(e)
	}
	rounds(4, "the removal")
	for _, b := range sentBatches(t, fake) {
		if !slices.Equal(b, []int64{1, 0}) {
			t.Fatalf("batches = %v, want each round to send both articles", sentBatches(t, fake))
		}
	}
}

// A negative id where an existing branch is expected is refused with the admin
// route's words before the store is touched (D136); an absent id
// is still an add, and the tree is unchanged by the refusals.
func TestMCPNegativeCategoryIDIsRefused(t *testing.T) {
	sortFixture(t, 0, "world")
	cs := mcpSessionWith(t, addCategoryTools)
	tree := func() string {
		t.Helper()
		var list struct {
			Categories []mcpCategory `json:"categories"`
		}
		if e := callConfig(t, cs, "drr_list_categories", map[string]any{}, &list); e != "" {
			t.Fatal(e)
		}
		return rawJSON(t, list)
	}
	before := tree()
	for _, c := range []struct {
		tool string
		args map[string]any
	}{
		{"drr_set_category", map[string]any{"id": -1, "name": "renamed"}},
		{"drr_remove_category", map[string]any{"id": -1}},
	} {
		if e := callConfig(t, cs, c.tool, c.args, nil); !strings.Contains(e, "category id must be 0 or greater") {
			t.Errorf("%s with id -1: error %q, want the route's message", c.tool, e)
		}
	}
	if after := tree(); after != before {
		t.Errorf("the tree changed:\nbefore %s\nafter  %s", before, after)
	}
	if e := callConfig(t, cs, "drr_set_category", map[string]any{"name": "spain"}, nil); e != "" {
		t.Errorf("an add without an id was refused: %s", e)
	}
}
