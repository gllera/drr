package main

import (
	"context"
	"slices"
	"strings"
	"testing"
)

// loadWatchRegion reads the bitmap object covering a chron and reports which
// rules claim it. TEST-ONLY, and it lives here for that reason: the writer only
// ever extends the region it is already holding, --validate reads planes
// through parseWatchDoc directly, and the reader lane that will want this shape
// is not built yet. It moved out of watch.go when its doc comment there was
// found naming a consumer (`srr inspect`) that does not exist — production code
// advertising a caller is what stops the next person deleting it.
func (o *DB) loadWatchRegion(ctx context.Context, chron int) (watchPlanes, int, error) {
	c := &o.core
	p := chron / watchPackSize
	key, err := c.Names.key(watchSeries, p)
	if err != nil {
		return nil, 0, err
	}
	buf, err := o.readGz(ctx, key)
	if err != nil {
		return nil, 0, err
	}
	base := p * watchPackSize
	n := min(c.TotalArticles-base, watchPackSize)
	planes, err := parseWatchDoc(buf, base, n)
	return planes, base, err
}

// watched reports whether a rule's plane claims a chron — test-only, like the
// reader above. The coverage gate is the caller's: a chron outside [WatchFrom[rule], WatchCovered) has no answer
// here, and a zero bit there means "never evaluated", not "no match".
func (p watchPlanes) watched(rule string, offset int) bool {
	plane := p[rule]
	if plane == nil || offset < 0 || offset>>3 >= len(plane) {
		return false
	}
	return plane[offset>>3]&(1<<(offset&7)) != 0
}

// Keyword watchlists (FMT5) — the per-article axis over a chron-aligned bitmap
// sidecar. What these tests are for, in order of how much they matter:
//
//  1. ALIGNMENT. Bit i of the object at position p means chron p*watchPackSize+i
//     and nothing else, across a pack split, across the pack↔delta seam, and
//     across both operations that remove articles without renumbering them
//     (expiration, `srr store compact`). That is invariant M8 wearing this feature's
//     clothes, and it is the property everything else is built on.
//  2. COVERAGE. A rule's lane starts where the operator declared it and ends
//     where the last successful sync reached — never wider, in either direction.
//  3. DEGRADATION. An absent or damaged sidecar costs watch lanes and nothing
//     else: never an article, never a misattribution.

// watchFeed seeds one feed on a fresh store.
func watchFeed(t *testing.T, db *DB, title, url string) *Feed {
	t.Helper()
	f := &Feed{Title: title, URL: url}
	if err := db.AddFeed(f); err != nil {
		t.Fatalf("AddFeed %s: %v", title, err)
	}
	return f
}

// watchPut writes one batch through the production path and syncs the bitmaps,
// exactly as a fetch cycle does (PutArticles → … → SyncWatch → Commit).
func watchPut(t *testing.T, db *DB, f *Feed, titles ...string) {
	t.Helper()
	items := make([]*Item, len(titles))
	for i, title := range titles {
		items[i] = &Item{Feed: f, Title: title, Content: "<p>" + title + "</p>", Link: "l"}
	}
	written, err := db.PutArticles(ctx, items)
	if err != nil {
		t.Fatalf("PutArticles: %v", err)
	}
	if err := db.SyncWatch(ctx, written); err != nil {
		t.Fatalf("SyncWatch: %v", err)
	}
	if err := db.Commit(ctx); err != nil {
		t.Fatalf("Commit: %v", err)
	}
}

// watchSet declares a rule the way the CLI does: pattern into config.gz,
// coverage floor into the manifest, both in one locked commit.
func watchSet(t *testing.T, db *DB, name, spec string) {
	t.Helper()
	if err := setWatchRule(ctx, db, name, spec); err != nil {
		t.Fatalf("setWatchRule %s: %v", name, err)
	}
}

// watchHits reads the published bitmaps back and returns the chrons a rule
// claims, THROUGH the coverage gate — which is the only way anything is ever
// allowed to read them: a zero bit outside [from, covered) means "never
// evaluated", not "no match".
func watchHits(t *testing.T, db *DB, rule string) []int {
	t.Helper()
	c := &db.core
	from, ok := c.WatchFrom[rule]
	if !ok {
		t.Fatalf("watch rule %q is not in the roster", rule)
	}
	var out []int
	for chron := from; chron < c.WatchCovered; {
		planes, base, err := db.loadWatchRegion(ctx, chron)
		if err != nil {
			t.Fatalf("loadWatchRegion(%d): %v", chron, err)
		}
		end := min(base+watchPackSize, c.WatchCovered)
		for ; chron < end; chron++ {
			if planes.watched(rule, chron-base) {
				out = append(out, chron)
			}
		}
	}
	return out
}

func eqInts(a, b []int) bool { return slices.Equal(a, b) }

// --- the bitmap body itself -------------------------------------------------

// --- rules, CRUD and coverage ----------------------------------------------

// TestWatchRuleCRUD is the round-trip through the verbs the operator actually
// types, including the two properties that are decisions rather than plumbing:
// re-declaring an identical rule is a no-op (the lane must not restart), and
// removing the last rule returns the store to having never had any.
func TestWatchRuleCRUD(t *testing.T) {
	db, c, _ := setupTestDB(t)
	f := watchFeed(t, db, "F", "https://f.example/x")
	watchPut(t, db, f, "a", "b", "c")

	watchSet(t, db, "cve", "title=/cve/i")
	if c.Watch["cve"] != "title=/cve/i" {
		t.Fatalf("rule spec = %q", c.Watch["cve"])
	}
	// Apply-forward-only: the lane starts at the store's CURRENT head, so the
	// three articles that predate the declaration are outside it.
	if c.WatchFrom["cve"] != 3 {
		t.Fatalf("coverage floor = %d, want the store's article count 3", c.WatchFrom["cve"])
	}

	// Re-declaring the identical rule must not restart the lane.
	watchPut(t, db, f, "d", "e")
	watchSet(t, db, "cve", "title=/cve/i")
	if c.WatchFrom["cve"] != 3 {
		t.Fatalf("an identical `watch set` moved the floor to %d", c.WatchFrom["cve"])
	}

	// A CHANGED spec DOES restart it: the published bits describe a predicate
	// that no longer exists, and re-stamping is how the store says so.
	watchSet(t, db, "cve", "title=/cve/")
	if c.WatchFrom["cve"] != 5 {
		t.Fatalf("a changed spec left the floor at %d, want the current head 5", c.WatchFrom["cve"])
	}

	// ls/show project both halves together.
	views := watchViews(c)
	if len(views) != 1 || views[0].Name != "cve" || views[0].From != 5 {
		t.Fatalf("watchViews = %+v", views)
	}

	if err := removeWatchRule(ctx, db, "nope"); err == nil {
		t.Fatal("removing an unknown rule succeeded")
	}
	if err := removeWatchRule(ctx, db, "cve"); err != nil {
		t.Fatalf("removeWatchRule: %v", err)
	}
	if len(c.Watch) != 0 || len(c.WatchFrom) != 0 || c.WatchCovered != 0 {
		t.Fatalf("after removing the last rule: watch=%v from=%v covered=%d", c.Watch, c.WatchFrom, c.WatchCovered)
	}
	if c.Names.Series[watchSeries] != nil {
		t.Fatal("the watch series row survived the last rule's removal, so its objects can never be reclaimed")
	}
}

// TestWatchSurvivesAReopen: the axis SPLITS across two objects — patterns into
// the backend-only config.gz, roster and coverage into the manifest — so the
// one thing worth proving beyond the in-memory CRUD is that both halves come
// back, and come back TOGETHER, from a store reopened cold.
func TestWatchSurvivesAReopen(t *testing.T) {
	db, _, _ := setupTestDB(t)
	f := watchFeed(t, db, "F", "https://f.example/x")
	watchSet(t, db, "cve", "title=/cve/i")
	watchPut(t, db, f, "CVE roundup", "quiet")

	fresh, err := NewDB(ctx, false)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer fresh.Close(ctx)

	if got := fresh.core.Watch["cve"]; got != "title=/cve/i" {
		t.Fatalf("the pattern did not survive config.gz: %q", got)
	}
	if got, ok := fresh.core.WatchFrom["cve"]; !ok || got != 0 {
		t.Fatalf("the coverage floor did not survive the manifest: %d (present=%v)", got, ok)
	}
	if fresh.core.WatchCovered != 2 {
		t.Fatalf("coverage = %d, want 2", fresh.core.WatchCovered)
	}
	if got, want := watchHits(t, fresh, "cve"), []int{0}; !eqInts(got, want) {
		t.Fatalf("lane read from a cold store = %v, want %v", got, want)
	}
}

// TestWatchConfigExportRoundTrip: the patterns are configuration and belong in
// the config backup; the coverage floor is derived state belonging to whichever
// store the rules land in, so an import stamps it apply-forward THERE.
func TestWatchConfigExportRoundTrip(t *testing.T) {
	db, c, _ := setupTestDB(t)
	f := watchFeed(t, db, "F", "https://f.example/x")
	watchSet(t, db, "cve", "title=/cve/i")
	watchPut(t, db, f, "a", "b")

	doc := buildConfigDoc(db)
	if doc.Watch["cve"] != "title=/cve/i" {
		t.Fatalf("export carries watch=%v", doc.Watch)
	}

	// Import into a store that already has articles: the floor must be that
	// store's head, never the source's.
	dst, dc, _ := setupTestDB(t)
	g := watchFeed(t, dst, "G", "https://f.example/x")
	watchPut(t, dst, g, "x", "y", "z")
	if err := applyConfigDoc(ctx, dst, &doc); err != nil {
		t.Fatalf("applyConfigDoc: %v", err)
	}
	if got := dc.WatchFrom["cve"]; got != 3 {
		t.Fatalf("imported floor = %d, want the destination's head 3 (source's was %d)", got, c.WatchFrom["cve"])
	}

	// A spec that will not compile fails the whole import rather than landing in
	// config.gz to warn on every cycle from then on.
	doc.Watch["broken"] = "title=/[/"
	if err := applyConfigDoc(ctx, dst, &doc); err == nil {
		t.Fatal("an uncompilable watch rule imported cleanly")
	}
}

// TestWatchRuleValidation: a malformed rule is rejected at declaration, not
// discovered per-article at fetch time. That is the whole point of parsing in
// the constructor.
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

// --- alignment: the invariant everything rests on ---------------------------

// --- degradation ------------------------------------------------------------

// --- the checker ------------------------------------------------------------
