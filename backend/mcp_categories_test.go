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

// D189: drr_set_relevance_profile stores the profile through the
// one validation and answers what is stored; empty clears.
func TestMCPSetRelevanceProfile(t *testing.T) {
	sortFixture(t, 0)
	cs := mcpSessionWith(t, addCategoryTools)
	var out relevanceProfileOut
	if e := callConfig(t, cs, "drr_set_relevance_profile", map[string]any{"profile": "  Go and security  "}, &out); e != "" || out.Profile != "Go and security" || !out.Changed {
		t.Fatalf("set = %+v, %q", out, e)
	}
	if e := callConfig(t, cs, "drr_set_relevance_profile", map[string]any{"profile": "Go and security"}, &out); e != "" || out.Changed {
		t.Fatalf("same = %+v, %q; want changed false", out, e)
	}
	if e := callConfig(t, cs, "drr_set_relevance_profile", map[string]any{"profile": strings.Repeat("x", 2001)}, nil); !strings.Contains(e, "profile is over 2000 characters") {
		t.Fatalf("long: %q", e)
	}
	if e := callConfig(t, cs, "drr_set_relevance_profile", map[string]any{"profile": ""}, &out); e != "" || out.Profile != "" || !out.Changed {
		t.Fatalf("clear = %+v, %q", out, e)
	}
}

func TestMCPSetCategoryTier(t *testing.T) {
	sortFixture(t, 0)
	cs := mcpSessionWith(t, addCategoryTools)
	var c setCategoryOut
	if e := callConfig(t, cs, "drr_set_category", map[string]any{"name": "deals", "tier": "maybe"}, &c); e != "" || c.Tier == nil || *c.Tier != "maybe" {
		t.Fatalf("add = %+v, %q", c, e)
	}
	if e := callConfig(t, cs, "drr_set_category", map[string]any{"id": c.ID, "tier": "skip"}, &c); e != "" || c.Tier == nil || *c.Tier != "skip" {
		t.Fatalf("set skip = %+v, %q", c, e)
	}
	var list struct {
		Categories []mcpCategory `json:"categories"`
	}
	if e := callConfig(t, cs, "drr_list_categories", map[string]any{}, &list); e != "" || len(list.Categories) != 1 || list.Categories[0].Tier == nil || *list.Categories[0].Tier != "skip" {
		t.Fatalf("list = %+v, %q", list, e)
	}
	if e := callConfig(t, cs, "drr_set_category", map[string]any{"id": c.ID, "tier": "urgent"}, nil); !strings.Contains(e, "tier must be skip, maybe, read, must or none") {
		t.Fatalf("urgent: %q", e)
	}
	if e := callConfig(t, cs, "drr_set_category", map[string]any{"id": c.ID, "tier": "none"}, &c); e != "" || c.Tier != nil {
		t.Fatalf("none = %+v, %q", c, e)
	}
}
