package main

import (
	"context"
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
	if _, _, err := mcpSetWatchRule(ctx, nil, setWatchRuleIn{Name: "ok", Match: "lang=en"}); err == nil ||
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
