package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

// Keyword watch rules through the facade contract (spec §3.4): what the verbs
// store and print, and how the rule set travels in a config backup. Hit
// evaluation, counters and expiry are the engine's (engine/watch_test.go).

// watchLs runs `drr watch ls -f json` and decodes it.
func watchLs(t *testing.T) []watchView {
	t.Helper()
	out := captureCmdStdout(t)
	if err := (&WatchLsCmd{formatFlag: formatFlag{Format: "json"}}).Run(); err != nil {
		t.Fatalf("watch ls: %v", err)
	}
	var v []watchView
	if err := json.Unmarshal(out.Bytes(), &v); err != nil {
		t.Fatalf("decode watch ls %q: %v", out, err)
	}
	return v
}

// watchSet declares a rule the way `drr watch set` does.
func watchSet(t *testing.T, name, spec string) {
	t.Helper()
	if err := withDB(true, func(ctx context.Context, db *DB) error {
		return setWatchRule(ctx, db, name, spec)
	}); err != nil {
		t.Fatalf("setWatchRule %s: %v", name, err)
	}
}

// TestWatchRuleCRUD is the round trip through the verbs the operator types:
// set stores the rule and ls/show print it with its `since` (D26); an
// identical re-set changes nothing; a changed spec replaces the stored one;
// rm removes it, and removing an unknown rule is an error.
func TestWatchRuleCRUD(t *testing.T) {
	setupTestDB(t)

	watchSet(t, "cve", "title=/cve/i")
	views := watchLs(t)
	if len(views) != 1 || views[0].Name != "cve" || views[0].Match != "title=/cve/i" {
		t.Fatalf("watch ls = %+v, want the one cve rule", views)
	}
	out := captureCmdStdout(t)
	if err := (&WatchShowCmd{Name: "cve", formatFlag: formatFlag{Format: "json"}}).Run(); err != nil {
		t.Fatalf("watch show: %v", err)
	}
	var raw map[string]any
	if err := json.Unmarshal(out.Bytes(), &raw); err != nil {
		t.Fatalf("decode watch show %q: %v", out, err)
	}
	if _, ok := raw["since"]; !ok {
		t.Errorf("watch show lacks since: %v", raw)
	}
	if _, ok := raw["from"]; ok {
		t.Errorf("watch show still carries srr's from: %v", raw)
	}

	// Re-declaring the identical rule must not restart the lane.
	watchSet(t, "cve", "title=/cve/i")
	if again := watchLs(t); len(again) != 1 || again[0] != views[0] {
		t.Fatalf("an identical watch set changed the rule: %+v → %+v", views, again)
	}

	// A changed spec replaces the stored one.
	watchSet(t, "cve", "title=/cve/")
	if got := watchSpecs(t)["cve"]; got != "title=/cve/" {
		t.Fatalf("spec after change = %q", got)
	}

	if err := withDB(true, func(ctx context.Context, db *DB) error {
		return removeWatchRule(ctx, db, "nope")
	}); err == nil || !strings.Contains(err.Error(), `watch rule "nope" not found`) {
		t.Fatalf("removing an unknown rule = %v, want a not-found error", err)
	}
	if err := withDB(true, func(ctx context.Context, db *DB) error {
		return removeWatchRule(ctx, db, "cve")
	}); err != nil {
		t.Fatalf("removeWatchRule: %v", err)
	}
	if specs := watchSpecs(t); len(specs) != 0 {
		t.Fatalf("after removing the last rule: %v", specs)
	}
	if err := (&WatchShowCmd{Name: "cve"}).Run(); err == nil {
		t.Fatal("watch show of a removed rule succeeded")
	}
}

// TestWatchSurvivesAReopen: a rule set through one session reads back from a
// store reopened cold, across a batch of articles stored in between.
func TestWatchSurvivesAReopen(t *testing.T) {
	db, _, _ := setupTestDB(t)
	f := &Feed{Title: "F", URL: "https://f.example/x"}
	seedFeed(t, db, f)
	watchSet(t, "cve", "title=/cve/i")
	putArticles(t,
		&Item{Feed: f, Title: "CVE roundup", Content: "<p>c</p>"},
		&Item{Feed: f, Title: "quiet", Content: "<p>q</p>"})

	if got := watchSpecs(t); len(got) != 1 || got["cve"] != "title=/cve/i" {
		t.Fatalf("rules read back cold = %v", got)
	}
	if views := watchLs(t); len(views) != 1 || views[0].Name != "cve" {
		t.Fatalf("watch ls read back cold = %+v", views)
	}
}

// TestWatchConfigExportRoundTrip: the patterns are configuration and belong in
// the config backup; where a lane starts belongs to whichever store the rules
// land in, so an import applies them forward THERE.
func TestWatchConfigExportRoundTrip(t *testing.T) {
	setupTestDB(t)
	watchSet(t, "cve", "title=/cve/i")

	var doc configDoc
	if err := withDB(false, func(ctx context.Context, db *DB) error {
		d, err := buildConfigDoc(ctx, db)
		doc = d
		return err
	}); err != nil {
		t.Fatalf("buildConfigDoc: %v", err)
	}
	if doc.Watch["cve"] != "title=/cve/i" {
		t.Fatalf("export carries watch=%v", doc.Watch)
	}

	// Import into a second, fresh store.
	setupTestDB(t)
	captureCmdStdout(t)
	if err := withDB(true, func(ctx context.Context, db *DB) error {
		return applyConfigDoc(ctx, db, &doc)
	}); err != nil {
		t.Fatalf("applyConfigDoc: %v", err)
	}
	if got := watchSpecs(t); got["cve"] != "title=/cve/i" {
		t.Fatalf("imported rules = %v", got)
	}

	// A spec that will not compile fails the whole import rather than landing
	// in the store to warn on every cycle from then on.
	doc.Watch["broken"] = "title=/[/"
	if err := withDB(true, func(ctx context.Context, db *DB) error {
		return applyConfigDoc(ctx, db, &doc)
	}); err == nil {
		t.Fatal("an uncompilable watch rule imported cleanly")
	}
	if _, ok := watchSpecs(t)["broken"]; ok {
		t.Fatal("the rejected import stored the broken rule")
	}
}

// TestWatchRuleValidation: a malformed rule is rejected at declaration, not
// discovered per-article at fetch time.
func TestWatchRuleValidation(t *testing.T) {
	setupTestDB(t)
	cases := []struct{ name, spec, want string }{
		{"", "title=/x/", "name is required"},
		{"a b", "title=/x/", "must not contain whitespace"},
		{`a"b`, "title=/x/", "must not contain whitespace"},
		{strings.Repeat("x", 65), "title=/x/", "longer than 64 bytes"},
		{"ok", "", "at least one condition"},
		{"ok", "title=/[/", "invalid regex"},
		{"ok", "nope=1", "unknown parameter"},
	}
	for _, tc := range cases {
		err := withDB(true, func(ctx context.Context, db *DB) error { return setWatchRule(ctx, db, tc.name, tc.spec) })
		if err == nil {
			t.Errorf("setWatchRule(%q, %q) succeeded", tc.name, tc.spec)
		} else if !strings.Contains(err.Error(), tc.want) {
			t.Errorf("setWatchRule(%q, %q) error = %q, want it to mention %q", tc.name, tc.spec, err, tc.want)
		}
	}
	if specs := watchSpecs(t); len(specs) != 0 {
		t.Fatalf("a rejected rule was stored anyway: %v", specs)
	}
}
