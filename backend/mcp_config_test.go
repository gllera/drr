package main

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"drr/internal/jsonx"
)

// The rule and recipe tools (D93): the watch rules (a spec validated before the
// write lock), the recipes, and the tools' annotations.

// callConfig calls one tool over the wire and decodes its structured result
// into out; it returns the error text when the tool reported an error.
func callConfig(t *testing.T, cs *mcp.ClientSession, name string, args map[string]any, out any) string {
	t.Helper()
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		return err.Error()
	}
	if res.IsError {
		var sb strings.Builder
		for _, c := range res.Content {
			if tc, ok := c.(*mcp.TextContent); ok {
				sb.WriteString(tc.Text)
			}
		}
		return sb.String()
	}
	if out != nil {
		if err := jsonx.Unmarshal([]byte(rawJSON(t, res.StructuredContent)), out); err != nil {
			t.Fatalf("decode %s: %v", name, err)
		}
	}
	return ""
}

func TestMCPWatchRules(t *testing.T) {
	setupTestDB(t)
	cs := mcpSessionWith(t, addConfigTools)

	var list listWatchRulesOut
	if e := callConfig(t, cs, "drr_list_watch_rules", map[string]any{}, &list); e != "" {
		t.Fatal(e)
	}
	if list.Rules == nil || len(list.Rules) != 0 {
		t.Fatalf("empty store: rules = %#v, want []", list.Rules)
	}

	var a setWatchRuleOut
	before := time.Now().Unix()
	if e := callConfig(t, cs, "drr_set_watch_rule", map[string]any{"name": "cve", "match": "title=/CVE/i"}, &a); e != "" {
		t.Fatal(e)
	}
	if !a.Changed || a.Name != "cve" || a.Match != "title=/CVE/i" || a.Since < before-2 || a.Since > time.Now().Unix()+2 {
		t.Fatalf("create = %+v", a)
	}
	// Same spec: a no-op, so the lane keeps a stamp seeded in the past.
	old := time.Now().Unix() - 1000
	if err := withDBCtx(ctx, true, func(ctx context.Context, db *DB) error {
		_, err := db.Tx().SetWatchRule(ctx, "seeded", "lang=en", old)
		return err
	}); err != nil {
		t.Fatalf("seed: %v", err)
	}
	var b setWatchRuleOut
	if e := callConfig(t, cs, "drr_set_watch_rule", map[string]any{"name": "seeded", "match": "lang=en"}, &b); e != "" {
		t.Fatal(e)
	}
	if b.Changed || b.Since != old {
		t.Fatalf("repeat = %+v, want unchanged with since %d", b, old)
	}
	// New spec replaces.
	var c setWatchRuleOut
	if e := callConfig(t, cs, "drr_set_watch_rule", map[string]any{"name": "cve", "match": "any=/zero-day/"}, &c); e != "" {
		t.Fatal(e)
	}
	if !c.Changed || c.Match != "any=/zero-day/" {
		t.Fatalf("replace = %+v", c)
	}
	if e := callConfig(t, cs, "drr_set_watch_rule", map[string]any{"name": "aaa", "match": "lang=en"}, nil); e != "" {
		t.Fatal(e)
	}
	if e := callConfig(t, cs, "drr_list_watch_rules", map[string]any{}, &list); e != "" {
		t.Fatal(e)
	}
	if len(list.Rules) != 3 || list.Rules[0].Name != "aaa" || list.Rules[1].Name != "cve" || list.Rules[2].Name != "seeded" {
		t.Fatalf("list = %+v, want aaa, cve, seeded", list.Rules)
	}

	if e := callConfig(t, cs, "drr_set_watch_rule", map[string]any{"name": "bad", "match": "title=/(/"}, nil); !strings.Contains(e, `watch rule "bad"`) {
		t.Errorf("invalid match error = %q", e)
	}
	if e := callConfig(t, cs, "drr_set_watch_rule", map[string]any{"name": "has space", "match": "lang=en"}, nil); !strings.Contains(e, "must not contain whitespace") {
		t.Errorf("invalid name error = %q", e)
	}

	var rm removedOut
	if e := callConfig(t, cs, "drr_remove_watch_rule", map[string]any{"name": "cve"}, &rm); e != "" || rm.Name != "cve" {
		t.Fatalf("remove = %+v %q", rm, e)
	}
	if e := callConfig(t, cs, "drr_remove_watch_rule", map[string]any{"name": "cve"}, nil); !strings.Contains(e, `watch rule "cve" not found`) {
		t.Errorf("second remove error = %q", e)
	}
}

// A bad rule is refused before the write session opens, so it never takes
// the store lock: with the lock held elsewhere it still reports the bad match,
// not a busy store.
func TestMCPSetWatchRuleValidatesBeforeTheLock(t *testing.T) {
	setupTestDB(t)
	holdStoreLock(t)
	_, _, err := mcpSetWatchRule(ctx, nil, setWatchRuleIn{Name: "bad", Match: "title=/(/"})
	if err == nil || !strings.Contains(err.Error(), `watch rule "bad"`) {
		t.Fatalf("err = %v, want the match's validation error", err)
	}
	if _, _, err := withToolErr("drr_set_watch_rule", mcpSetWatchRule)(ctx, nil, setWatchRuleIn{Name: "ok", Match: "lang=en"}); err == nil ||
		!strings.Contains(err.Error(), msgMCPStoreBusy) {
		t.Fatalf("valid rule under the held lock: err = %v, want %q", err, msgMCPStoreBusy)
	}
}

func TestMCPRecipes(t *testing.T) {
	db, _ := setupTestDB(t)
	cs := mcpSessionWith(t, addConfigTools)

	var r recipeOut
	e := callConfig(t, cs, "drr_set_recipe", map[string]any{
		"name": "read", "pipe": []string{" #readability ", "", "#sanitize"}, "secrets": []string{"telegram"},
	}, &r)
	if e != "" {
		t.Fatal(e)
	}
	if r.Name != "read" || r.Ingest != "" || !slices.Equal(r.Pipe, []string{"#readability", "#sanitize"}) || !slices.Equal(r.Secrets, []string{"telegram"}) {
		t.Fatalf("set_recipe = %+v", r)
	}
	var bare recipeOut
	callConfig(t, cs, "drr_set_recipe", map[string]any{"name": "bare"}, &bare)
	if bare.Pipe == nil || bare.Secrets == nil {
		t.Errorf("empty recipe must carry [] not null: %+v", bare)
	}
	if e := callConfig(t, cs, "drr_set_recipe", map[string]any{"name": "x", "ingest": "#feeds"}, nil); e == "" {
		t.Error("unknown #builtin ingest accepted")
	}
	if e := callConfig(t, cs, "drr_set_recipe", map[string]any{"name": "x", "pipe": []string{"#nosuchmod"}}, nil); !strings.Contains(e, "unknown built-in") {
		t.Errorf("unknown pipe step error = %q", e)
	}

	if e := callConfig(t, cs, "drr_remove_recipe", map[string]any{"name": "default"}, nil); !strings.Contains(e, "cannot remove the reserved") {
		t.Errorf("remove default = %q", e)
	}
	seedFeed(t, db, &Feed{Title: "f", URL: "https://example.com/feed", Recipe: "read"})
	if e := callConfig(t, cs, "drr_remove_recipe", map[string]any{"name": "read"}, nil); !strings.Contains(e, "is referenced by feed(s)") {
		t.Errorf("remove used = %q", e)
	}
	var rm removedOut
	if e := callConfig(t, cs, "drr_remove_recipe", map[string]any{"name": "bare"}, &rm); e != "" || rm.Name != "bare" {
		t.Fatalf("remove unused = %+v %q", rm, e)
	}
	if e := callConfig(t, cs, "drr_remove_recipe", map[string]any{"name": "bare"}, nil); !strings.Contains(e, `recipe "bare" not found`) {
		t.Errorf("second remove = %q", e)
	}
}

func TestMCPConfigToolAnnotations(t *testing.T) {
	cs := mcpSessionWith(t, addConfigTools)
	res, err := cs.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	type ann struct{ readOnly, destructive, idempotent bool }
	want := map[string]ann{
		"drr_list_watch_rules":  {true, false, true},
		"drr_set_watch_rule":    {false, true, true},
		"drr_remove_watch_rule": {false, true, false},
		"drr_set_recipe":        {false, true, true},
		"drr_remove_recipe":     {false, true, false},
		"drr_list_transforms":   {true, false, true},
		"drr_set_transform":     {false, true, true},
		"drr_remove_transform":  {false, true, false},
	}
	if len(res.Tools) != len(want) {
		t.Fatalf("%d tools, want %d", len(res.Tools), len(want))
	}
	for _, tl := range res.Tools {
		w, ok := want[tl.Name]
		a := tl.Annotations
		if !ok || a == nil || a.DestructiveHint == nil || a.OpenWorldHint == nil {
			t.Errorf("%s: unexpected or incomplete annotations %+v", tl.Name, a)
			continue
		}
		if got := (ann{a.ReadOnlyHint, *a.DestructiveHint, a.IdempotentHint}); got != w || *a.OpenWorldHint {
			t.Errorf("%s: annotations = %+v openWorld %v, want %+v closed-world", tl.Name, got, *a.OpenWorldHint, w)
		}
	}
	for _, tl := range res.Tools {
		if tl.Name == "drr_set_recipe" && (!strings.Contains(tl.Description, "SHELL COMMAND") || !strings.Contains(tl.Description, "default")) {
			t.Errorf("drr_set_recipe description lacks the shell/default warning: %s", tl.Description)
		}
	}
}

// The category tools (D136): the tree read, add and update through
// one setter validated like `drr category`, a removal in budgeted sessions, and
// nothing about the Claude API in what they return.
func TestMCPCategories(t *testing.T) {
	setupTestDB(t)
	cs := mcpSessionWith(t, addCategoryTools)

	var list listCategoriesOut
	if e := callConfig(t, cs, "drr_list_categories", map[string]any{}, &list); e != "" {
		t.Fatal(e)
	}
	if list.Categories == nil || len(list.Categories) != 0 || list.Uncategorized.Total != 0 || list.Sorting.Enabled {
		t.Fatalf("empty store: %+v", list)
	}

	var world, spain, tech setCategoryOut
	if e := callConfig(t, cs, "drr_set_category", map[string]any{"name": "world", "description": "News from abroad"}, &world); e != "" {
		t.Fatal(e)
	}
	if !world.Created || world.ID != 0 || world.Parent != -1 || world.Name != "world" || world.Description != "News from abroad" || world.Path != "world" {
		t.Fatalf("add world = %+v", world)
	}
	if e := callConfig(t, cs, "drr_set_category", map[string]any{"name": "spain", "parent": world.ID}, &spain); e != "" {
		t.Fatal(e)
	}
	if !spain.Created || spain.Parent != world.ID || spain.Path != "world/spain" {
		t.Fatalf("add spain = %+v", spain)
	}
	// Siblings are alphabetical (D139): "tech" sorts before "world".
	if e := callConfig(t, cs, "drr_set_category", map[string]any{"name": "tech"}, &tech); e != "" {
		t.Fatal(e)
	}
	if !tech.Created || tech.Pos != 0 {
		t.Fatalf("add tech at 0 = %+v", tech)
	}
	if e := callConfig(t, cs, "drr_list_categories", map[string]any{}, &list); e != "" {
		t.Fatal(e)
	}
	var top []string
	for _, c := range list.Categories {
		if c.Parent == -1 {
			top = append(top, fmt.Sprintf("%s:%d", c.Name, c.Pos))
		}
	}
	if want := []string{"tech:0", "world:1"}; !slices.Equal(top, want) {
		t.Fatalf("after adding tech, the top level = %v, want %v", top, want)
	}

	// An update changes only the fields given.
	var upd setCategoryOut
	if e := callConfig(t, cs, "drr_set_category", map[string]any{"id": spain.ID, "description": "Everything in Spain"}, &upd); e != "" {
		t.Fatal(e)
	}
	if upd.Created || upd.Name != "spain" || upd.Description != "Everything in Spain" {
		t.Fatalf("update description = %+v", upd)
	}
	if e := callConfig(t, cs, "drr_set_category", map[string]any{"id": spain.ID, "name": "iberia"}, &upd); e != "" || upd.Name != "iberia" || upd.Description != "Everything in Spain" || upd.Path != "world/iberia" {
		t.Fatalf("rename = %+v %q", upd, e)
	}
	// pos is no member of the input any more: the SDK's schema refuses it
	// (D139), and nothing moves.
	if e := callConfig(t, cs, "drr_set_category", map[string]any{"id": world.ID, "pos": 0}, &upd); !strings.Contains(e, `unexpected additional properties ["pos"]`) {
		t.Fatalf("pos: refusal %q, result %+v; want the schema's unknown-member refusal", e, upd)
	}

	if e := callConfig(t, cs, "drr_list_categories", map[string]any{}, &list); e != "" {
		t.Fatal(e)
	}
	var paths []string
	for _, c := range list.Categories {
		paths = append(paths, c.Path)
	}
	if want := []string{"tech", "world", "world/iberia"}; !slices.Equal(paths, want) {
		t.Fatalf("tree = %v, want %v (depth first, alphabetical)", paths, want)
	}

	for name, c := range map[string]struct {
		args map[string]any
		want string
	}{
		"slash":         {map[string]any{"name": "a/b"}, `must not contain "/"`},
		"no name":       {map[string]any{"description": "x"}, "name is required"},
		"long desc":     {map[string]any{"name": "ok", "description": strings.Repeat("d", categoryDescMax+1)}, "at most"},
		"unknown id":    {map[string]any{"id": 99, "name": "x"}, "not exist"},
		"empty update":  {map[string]any{"id": world.ID}, "nothing to change"},
		"parent moves":  {map[string]any{"id": world.ID, "parent": tech.ID}, "parent"},
		"unknown prnt":  {map[string]any{"name": "x", "parent": 99}, ""},
		"sibling clash": {map[string]any{"name": "tech"}, ""},
	} {
		if e := callConfig(t, cs, "drr_set_category", c.args, nil); e == "" || !strings.Contains(e, c.want) {
			t.Errorf("%s: error %q, want it to contain %q", name, e, c.want)
		}
	}

	var rm removeCategoryOut
	if e := callConfig(t, cs, "drr_remove_category", map[string]any{"id": world.ID}, &rm); e != "" || rm.ID != world.ID {
		t.Fatalf("remove = %+v %q", rm, e)
	}
	if e := callConfig(t, cs, "drr_remove_category", map[string]any{"id": world.ID}, nil); e == "" {
		t.Error("second remove must fail")
	}
	if e := callConfig(t, cs, "drr_list_categories", map[string]any{}, &list); e != "" || len(list.Categories) != 1 || list.Categories[0].Name != "tech" {
		t.Fatalf("after remove: %+v %q; want tech alone (the subtree went with its parent)", list, e)
	}
}

// The listing carries the counts, the "No category" bucket and the sorting
// status; the status never names the model, and a removal reports its hits.
func TestMCPCategoryCountsAndRemoval(t *testing.T) {
	mcpTestStore(t)
	cs := mcpSessionWith(t, addCategoryTools)
	br := addBranches(t, "world")
	sortInto(t, map[int64][]int64{0: {br["world"]}, 1: {br["world"]}, 2: nil, 3: nil, 4: nil, 5: nil})
	markRead(t, []int64{0}, true)

	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "drr_list_categories", Arguments: map[string]any{}})
	if err != nil || res.IsError {
		t.Fatalf("list: %v %+v", err, res)
	}
	raw := rawJSON(t, res.StructuredContent)
	for _, banned := range []string{"model", "effort", "key"} {
		if strings.Contains(raw, `"`+banned) {
			t.Errorf("listing shows %q: %s", banned, raw)
		}
	}
	var list listCategoriesOut
	if e := callConfig(t, cs, "drr_list_categories", map[string]any{}, &list); e != "" {
		t.Fatal(e)
	}
	if len(list.Categories) != 1 || list.Categories[0].Total != 2 || list.Categories[0].Unread != 1 ||
		list.Uncategorized.Total != 4 || list.Uncategorized.Unread != 4 {
		t.Fatalf("counts = %+v", list)
	}

	var rm removeCategoryOut
	if e := callConfig(t, cs, "drr_remove_category", map[string]any{"id": br["world"]}, &rm); e != "" || rm.Hits != 2 {
		t.Fatalf("remove = %+v %q; want 2 hits", rm, e)
	}
	// Its articles are in no category now.
	if e := callConfig(t, cs, "drr_list_categories", map[string]any{}, &list); e != "" || list.Uncategorized.Total != 6 {
		t.Fatalf("after remove: %+v %q; want 6 uncategorised", list, e)
	}
}

// Removing a branch in several sessions through the tool.
func TestMCPRemoveCategoryRunsSeveralSessions(t *testing.T) {
	mcpTestStore(t)
	cs := mcpSessionWith(t, addCategoryTools)
	br := addBranches(t, "world")
	sortInto(t, map[int64][]int64{0: {br["world"]}, 1: {br["world"]}, 2: {br["world"]}, 3: {br["world"]}, 4: {br["world"]}, 5: {br["world"]}})
	old := categoryBatchBudget
	categoryBatchBudget = 2
	t.Cleanup(func() { categoryBatchBudget = old })
	var rm removeCategoryOut
	if e := callConfig(t, cs, "drr_remove_category", map[string]any{"id": br["world"]}, &rm); e != "" || rm.Hits != 6 {
		t.Fatalf("remove = %+v %q; want 6 hits over three sessions", rm, e)
	}
}

// D140: the transform tools over the wire. A valid spec is stored and
// listed, a bad one returns aitx.Parse's text without touching the store, and a
// transform a feed's pipe names cannot be removed.
func TestTransformMCPTools(t *testing.T) {
	db, _ := setupTestDB(t)
	cs := mcpSessionWith(t, addConfigTools)

	var set transformOut
	if e := callConfig(t, cs, "drr_set_transform", map[string]any{"name": "deals", "spec": aiTestSpec}, &set); e != "" {
		t.Fatal(e)
	}
	if set.Name != "deals" || set.Spec != aiTestSpec {
		t.Fatalf("set = %+v", set)
	}
	bad := callConfig(t, cs, "drr_set_transform", map[string]any{"name": "broken", "spec": "prompt: x\nfields: {}\n"}, nil)
	if bad == "" {
		t.Fatal("an invalid spec was accepted")
	}
	var list listTransformsOut
	if e := callConfig(t, cs, "drr_list_transforms", map[string]any{}, &list); e != "" {
		t.Fatal(e)
	}
	if len(list.Transforms) != 1 || list.Transforms[0].Name != "deals" || list.Transforms[0].Spec != aiTestSpec {
		t.Fatalf("list = %+v, want only deals", list.Transforms)
	}

	seedFeed(t, db, &Feed{Title: "A", URL: "https://a.example/feed", Pipe: []string{"#ai name=deals", "#default"}})
	e := callConfig(t, cs, "drr_remove_transform", map[string]any{"name": "deals"}, nil)
	if !strings.Contains(e, "deals") || !strings.Contains(e, "feed") {
		t.Fatalf("removing a referenced transform = %q, want the refusal naming the feed", e)
	}
	if e := callConfig(t, cs, "drr_remove_transform", map[string]any{"name": "nope"}, nil); !strings.Contains(e, "not found") {
		t.Fatalf("removing an unknown transform = %q", e)
	}
	if e := callConfig(t, cs, "drr_set_transform", map[string]any{"name": "spare", "spec": aiTestSpec}, nil); e != "" {
		t.Fatal(e)
	}
	var gone removedOut
	if e := callConfig(t, cs, "drr_remove_transform", map[string]any{"name": "spare"}, &gone); e != "" || gone.Name != "spare" {
		t.Fatalf("removing an unreferenced transform = %q, %+v", e, gone)
	}
}
