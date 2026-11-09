package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"drr/engine"
	"drr/internal/jsonx"
)

// The whole point of these verbs: OPML drops everything but title+url, so a
// restore from it silently fetches the wrong content. Configure a store with
// every writable field set, export it, import into a FRESH store, and require
// the configuration to come back identical.
func TestConfigExportImportRoundTrip(t *testing.T) {
	setupEmptyDB(t)
	mustRun := func(c interface{ Run() error }) {
		t.Helper()
		if err := c.Run(); err != nil {
			t.Fatalf("Run: %v", err)
		}
	}
	// The secret-scope grants (SEC5) ride BOTH halves of the split — a recipe's
	// and a feed-level override — because they are fail-closed: no grant means
	// no drr.yaml secret reaches the feed's external ingest/pipe commands. A
	// restore that drops the field therefore raises no error at all; it just
	// revokes every credential and the next fetch cycle quietly stops
	// authenticating. That is the one loss this round trip must not tolerate.
	mustRun(&RecipeSetCmd{Name: "read", Pipe: []string{"#readability", "#default"}, Secrets: []string{"telegram"}})
	mustRun(&DedupCmd{Days: new(45)})
	mustRun(&AddCmd{
		Title: "Alpha", URL: "https://a.example.com/feed",
		Tag: "news", Recipe: "read",
		Ingest: "#feed", Pipe: []string{"#minify"}, Secrets: []string{"telegram"},
		Expire: 30, DedupDays: 7, DedupTitle: true, CheckMinutes: 360, Summarize: true,
	})
	mustRun(&AddCmd{Title: "Beta", URL: "https://b.example.com/feed"})

	out := captureCmdStdout(t)
	mustRun(&ExportAllCmd{})
	doc := out.String()
	for _, want := range []string{
		`"dedup_days": 45`, `"recipe": "read"`, `"#readability"`, `"expire_days": 30`,
		`"dedup_title": true`, `"check_minutes": 360`, `"summarize": true`, `"tag": "news"`, `"telegram"`,
	} {
		if !strings.Contains(doc, want) {
			t.Fatalf("export missing %s:\n%s", want, doc)
		}
	}
	// Counted, not Contains: the recipe half and the feed half each emit their
	// own "secrets" key, so a bare Contains would still pass with one of the
	// two projections dropped — exactly the half-loss this pins.
	if n := strings.Count(doc, `"secrets"`); n != 2 {
		t.Fatalf("export carries %d secret grant(s), want 2 (recipe read's and Alpha's):\n%s", n, doc)
	}
	// Fetch state is bookkeeping, not config — it must NOT ride along.
	for _, never := range []string{`"wm"`, `"etag"`, `"add_idx"`, `"expired"`, `"content_bytes"`, `"out"`} {
		if strings.Contains(doc, never) {
			t.Errorf("export leaked fetch state %s", never)
		}
	}

	// Restore into a fresh store and compare the configuration.
	setupEmptyDB(t)
	if err := (&ImportAllCmd{in: strings.NewReader(doc)}).Run(); err != nil {
		t.Fatalf("ImportAllCmd: %v", err)
	}
	db := reopenDB(t)

	if db.DedupDays() != 45 {
		t.Errorf("store dedup default = %d, want 45", db.DedupDays())
	}
	if r := db.Recipes()["read"]; len(r.Pipe) != 2 || r.Pipe[0] != "#readability" ||
		!slices.Equal(r.Secrets, []string{"telegram"}) {
		t.Errorf("recipe read = %+v, want the exported pipe and secret grant", r)
	}
	var alpha *Feed
	alphaID := -1
	for id, ch := range db.Feeds() {
		if ch.URL == "https://a.example.com/feed" {
			alpha, alphaID = ch, id
		}
	}
	if alpha == nil {
		t.Fatal("Alpha not restored")
	}
	if alpha.Title != "Alpha" || alpha.Tag != "news" || alpha.Recipe != "read" ||
		alpha.Ingest != "#feed" || len(alpha.Pipe) != 1 || alpha.Pipe[0] != "#minify" ||
		alpha.ExpireDays != 30 || alpha.DedupDays != 7 || !alpha.DedupTitle || alpha.CheckMinutes != 360 || !alpha.Summarize { // D156
		t.Errorf("Alpha restored lossily: %+v", alpha)
	}
	// Called out separately from the field sweep above: a missing grant is the
	// one lossy restore that stays silent at every layer (fail-closed ⇒ the
	// feed's external commands simply see no credentials).
	if !slices.Equal(alpha.Secrets, []string{"telegram"}) {
		t.Errorf("Alpha secret grant = %v, want [telegram] — a restore must not revoke credentials", alpha.Secrets)
	}

	// Idempotent: importing the same document again updates in place (matched
	// by url) instead of duplicating the feeds. Revoking Alpha's grant first
	// aims that same re-import at the UPDATE branch (writeConfig, the
	// full-replace path a restore onto a LIVE store takes) with a field whose
	// stored value differs from the document's — without that difference,
	// "carries the grant across" and "leaves the field untouched" look
	// identical, and a restore reporting "1 updated" while the feed stays
	// revoked would pass.
	before := len(db.Feeds())
	mustRun(&UpdCmd{ID: alphaID, Secrets: []string{""}}) // lone --secrets "" clears
	if revoked := reopenDB(t).Feeds()[alphaID]; revoked == nil || len(revoked.Secrets) != 0 {
		t.Fatalf("setup: revoke left Alpha as %+v, want its secret grant cleared", revoked)
	}
	if err := (&ImportAllCmd{in: strings.NewReader(doc)}).Run(); err != nil {
		t.Fatalf("second import: %v", err)
	}
	db2 := reopenDB(t)
	if len(db2.Feeds()) != before {
		t.Errorf("re-import changed feed count %d → %d, want idempotent", before, len(db2.Feeds()))
	}
	alpha2 := db2.Feeds()[alphaID]
	if alpha2 == nil {
		t.Fatalf("Alpha (id %d) missing after the re-import", alphaID)
	}
	if !slices.Equal(alpha2.Secrets, []string{"telegram"}) {
		t.Errorf("re-import left Alpha's secret grant %v, want [telegram] restored", alpha2.Secrets)
	}
}

// A document that fails validation must leave the store completely untouched —
// the whole import is staged behind the validation pass.
func TestConfigImportRejectsInvalidDocumentAtomically(t *testing.T) {
	setupEmptyDB(t)
	if err := (&AddCmd{Title: "Keep", URL: "https://keep.example.com/feed"}).Run(); err != nil {
		t.Fatal(err)
	}
	cases := []struct{ name, doc, want string }{
		{"unknown recipe", `{"version":1,"feeds":[{"title":"X","url":"https://x.example.com/f","recipe":"nope"}]}`, "recipe"},
		{"bad url", `{"version":1,"feeds":[{"title":"X","url":"not-a-url"}]}`, "invalid url"},
		{"duplicate url", `{"version":1,"feeds":[{"title":"X","url":"https://x.example.com/f"},{"title":"Y","url":"https://x.example.com/f"}]}`, "duplicate"},
		{"negative store dedup", `{"version":1,"dedup_days":-1,"feeds":[]}`, "dedup_days"},
		{"future version", `{"version":99,"feeds":[]}`, "newer than this drr"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			err := (&ImportAllCmd{in: strings.NewReader(c.doc)}).Run()
			if err == nil {
				t.Fatal("import accepted an invalid document")
			}
			if !strings.Contains(err.Error(), c.want) {
				t.Errorf("error = %v, want it to mention %q", err, c.want)
			}
			if n := len(reopenDB(t).Feeds()); n != 1 {
				t.Errorf("store mutated by a rejected import: %d feeds, want 1", n)
			}
		})
	}
}

// An srr export may carry syndication slots ("out"). drr has no syndication:
// the import keeps everything else, ignores the slots with exactly one
// warning, and a re-export never writes the member.
func TestConfigImportIgnoresOutWithWarning(t *testing.T) {
	setupEmptyDB(t)
	logs := captureLogs(t)
	captureCmdStdout(t)
	doc := `{"version":1,"out":[{"name":"news","format":"rss","tags":["news"],"limit":20}],` +
		`"feeds":[{"title":"A","url":"https://a.example.com/feed","tag":"news"}]}`
	if err := (&ImportAllCmd{in: strings.NewReader(doc)}).Run(); err != nil {
		t.Fatalf("import of an srr export carrying out: %v", err)
	}
	if n := strings.Count(logs.String(), "syndication"); n != 1 {
		t.Errorf("syndication warnings = %d, want exactly 1:\n%s", n, logs)
	}
	if n := len(reopenDB(t).Feeds()); n != 1 {
		t.Fatalf("feeds after import = %d, want 1", n)
	}
	out := captureCmdStdout(t)
	if err := (&ExportAllCmd{}).Run(); err != nil {
		t.Fatalf("export: %v", err)
	}
	if strings.Contains(out.String(), `"out"`) {
		t.Errorf("re-export carries an out member:\n%s", out)
	}
	// An absent, null or empty out member is not a warning.
	for _, empty := range []string{``, `"out":null,`, `"out":[],`} {
		logs.Reset()
		d := `{"version":1,` + empty + `"feeds":[]}`
		if err := (&ImportAllCmd{in: strings.NewReader(d)}).Run(); err != nil {
			t.Fatalf("import %s: %v", d, err)
		}
		if strings.Contains(logs.String(), "syndication") {
			t.Errorf("import %s warned: %s", d, logs)
		}
	}
}

// treeStamp is the store's gen and the category tree's version.
func treeStamp(t *testing.T) (gen, ctv int64) {
	t.Helper()
	if err := withDB(false, func(ctx context.Context, db *DB) error {
		set, err := db.Settings(ctx)
		if err != nil {
			return err
		}
		gen = set.Gen
		ctv, err = db.Tx().CategoryTreeVersion(ctx)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return gen, ctv
}

func exportDoc(t *testing.T) (configDoc, string) {
	t.Helper()
	out := captureCmdStdout(t)
	if err := (&ExportAllCmd{}).Run(); err != nil {
		t.Fatal(err)
	}
	var doc configDoc
	if err := jsonx.Unmarshal(out.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	return doc, out.String()
}

func importDoc(doc string) error {
	return (&ImportAllCmd{in: strings.NewReader(doc)}).Run()
}

func TestExportCarriesTheTree(t *testing.T) {
	setupEmptyDB(t)
	if doc, raw := exportDoc(t); doc.Categories != nil || strings.Contains(raw, `"categories"`) {
		t.Fatalf("an empty tree exports %q", raw)
	}
	for _, args := range [][]string{
		{"add", "offers", "Deals"},
		{"add", "--parent", "0", "clothes", "Shirts and shoes"},
		{"add", "spain"},
	} {
		if _, err := runCategory(t, args...); err != nil {
			t.Fatal(err)
		}
	}
	doc, raw := exportDoc(t)
	want := []categoryConfig{{Path: "offers", Description: "Deals"}, {Path: "offers/clothes", Description: "Shirts and shoes"}, {Path: "spain", Description: ""}}
	if !slices.EqualFunc(doc.Categories, want, sameBranch) {
		t.Fatalf("categories = %+v, want %+v", doc.Categories, want)
	}
	if _, again := exportDoc(t); again != raw {
		t.Fatalf("two exports of an unchanged store differ:\n%s\n%s", raw, again)
	}
}

func TestImportMergesTheTreeByPath(t *testing.T) {
	setupEmptyDB(t)
	for _, args := range [][]string{{"add", "offers", "Old"}, {"add", "milei"}} {
		if _, err := runCategory(t, args...); err != nil {
			t.Fatal(err)
		}
	}
	doc := `{"version":1,"categories":[{"path":"offers","description":"New"},{"path":"offers/clothes","description":"Shirts"},{"path":"spain"}],"feeds":[]}`
	gen0, ctv0 := treeStamp(t)
	if err := importDoc(doc); err != nil {
		t.Fatal(err)
	}
	got, _ := exportDoc(t)
	want := []categoryConfig{{Path: "milei", Description: ""}, {Path: "offers", Description: "New"}, {Path: "offers/clothes", Description: "Shirts"}, {Path: "spain", Description: ""}}
	if !slices.EqualFunc(got.Categories, want, sameBranch) {
		t.Fatalf("categories = %+v, want %+v", got.Categories, want)
	}
	gen1, ctv1 := treeStamp(t)
	if ctv1 != ctv0+1 || gen1 != gen0+1 {
		t.Fatalf("ctv %d→%d, gen %d→%d; want one bump each", ctv0, ctv1, gen0, gen1)
	}
	if err := importDoc(doc); err != nil {
		t.Fatal(err)
	}
	if gen2, ctv2 := treeStamp(t); gen2 != gen1 || ctv2 != ctv1 {
		t.Fatalf("the same document again moved ctv %d→%d, gen %d→%d", ctv1, ctv2, gen1, gen2)
	}
}

func TestImportRefusesABadTree(t *testing.T) {
	setupEmptyDB(t)
	if _, err := runCategory(t, "add", "keep"); err != nil {
		t.Fatal(err)
	}
	var many []string
	for i := range engine.MaxCategories {
		many = append(many, fmt.Sprintf(`{"path":"c%d"}`, i))
	}
	cases := map[string]string{
		"orphan":    `{"path":"nope/x"}`,
		"empty seg": `{"path":"offers//x"}`,
		"long name": `{"path":"` + strings.Repeat("a", 65) + `"}`,
		"twice":     `{"path":"a"},{"path":"a"}`,
		"too many":  strings.Join(many, ","),
	}
	for name, cats := range cases {
		t.Run(name, func(t *testing.T) {
			gen0, ctv0 := treeStamp(t)
			doc := `{"version":1,"categories":[{"path":"ok"},` + cats + `],"watch":{"w":"title=/apple/i"},"feeds":[{"title":"F","url":"https://f.example.com/feed"}]}`
			if err := importDoc(doc); err == nil || !strings.Contains(err.Error(), "categor") {
				t.Fatalf("import of a bad tree = %v, want a category error", err)
			}
			if gen, ctv := treeStamp(t); gen != gen0 || ctv != ctv0 {
				t.Fatalf("a refused import wrote: gen %d→%d, ctv %d→%d", gen0, gen, ctv0, ctv)
			}
			if n := len(reopenDB(t).Feeds()); n != 0 {
				t.Fatalf("%d feeds written", n)
			}
		})
	}
}

// Import matches a path segment by segment ignoring ASCII case, as the
// engine keeps sibling names unique (COLLATE NOCASE, D136): a path
// that differs from a branch's only in case is that branch, whose description
// it updates and whose stored name it keeps, and a child under it lands under
// that branch. COLLATE NOCASE folds ASCII alone, so a name that differs in a
// non-ASCII letter's case is another branch, as the engine allows.
func TestImportMatchesPathsIgnoringCase(t *testing.T) {
	setupEmptyDB(t)
	for _, args := range [][]string{{"add", "Offers", "Old"}, {"add", "Äpfel"}} {
		if _, err := runCategory(t, args...); err != nil {
			t.Fatal(err)
		}
	}
	doc := `{"version":1,"categories":[{"path":"offers","description":"New"},{"path":"OFFERS/Clothes","description":"Shirts"},{"path":"äpfel"}],"feeds":[]}`
	if err := importDoc(doc); err != nil {
		t.Fatal(err)
	}
	got, _ := exportDoc(t)
	want := []categoryConfig{{Path: "Äpfel", Description: ""}, {Path: "äpfel", Description: ""}, {Path: "Offers", Description: "New"}, {Path: "Offers/Clothes", Description: "Shirts"}}
	if !slices.EqualFunc(got.Categories, want, sameBranch) {
		t.Fatalf("categories = %+v, want %+v", got.Categories, want)
	}
}

// A description is checked as it is stored, trimmed (D136): 600
// characters with trailing spaces import, as `drr category add` takes them.
func TestImportChecksTheTrimmedDescription(t *testing.T) {
	setupEmptyDB(t)
	d := strings.Repeat("é", categoryDescMax)
	if err := importDoc(`{"version":1,"categories":[{"path":"long","description":"` + d + `   "}],"feeds":[]}`); err != nil {
		t.Fatalf("import of a %d-character description with trailing spaces: %v", categoryDescMax, err)
	}
	if got, _ := exportDoc(t); len(got.Categories) != 1 || got.Categories[0].Description != d {
		t.Fatalf("categories = %+v, want the description trimmed", got.Categories)
	}
	if err := importDoc(`{"version":1,"categories":[{"path":"longer","description":"` + d + `x"}],"feeds":[]}`); err == nil ||
		!strings.Contains(err.Error(), "at most") {
		t.Fatalf("import of %d characters = %v, want refused", categoryDescMax+1, err)
	}
}

// Two document paths that differ only in case name one branch, so the
// document lists it twice: refused before anything is written, as an exact
// repeat is (D136).
func TestImportRefusesAPathTwiceInAnotherCase(t *testing.T) {
	setupEmptyDB(t)
	err := importDoc(`{"version":1,"categories":[{"path":"news"},{"path":"News/x"},{"path":"NEWS"}],"feeds":[]}`)
	if err == nil || !strings.Contains(err.Error(), `category "NEWS": listed twice in the document`) {
		t.Fatalf("import = %v, want NEWS refused as listed twice", err)
	}
	if got, _ := exportDoc(t); len(got.Categories) != 0 {
		t.Fatalf("a refused import wrote %+v", got.Categories)
	}
}

// The branch cap counts only the branches an import adds: a store at the cap
// takes a document naming its own branches in another case (D136).
func TestImportAtTheCapCountsOnlyNewBranches(t *testing.T) {
	setupEmptyDB(t)
	var names, paths []string
	for i := range engine.MaxCategories {
		names = append(names, fmt.Sprintf("c%d", i))
		paths = append(paths, fmt.Sprintf(`{"path":"C%d","description":"d"}`, i))
	}
	addBranches(t, names...)
	doc := `{"version":1,"categories":[` + strings.Join(paths, ",") + `],"feeds":[]}`
	if err := importDoc(doc); err != nil {
		t.Fatalf("import at the cap of the store's own branches: %v", err)
	}
	got, _ := exportDoc(t)
	if len(got.Categories) != engine.MaxCategories || got.Categories[0].Path != "c0" || got.Categories[0].Description != "d" {
		t.Fatalf("after the import: %d branches, first %+v", len(got.Categories), got.Categories[0])
	}
	if err := importDoc(`{"version":1,"categories":[{"path":"C0"},{"path":"new"}],"feeds":[]}`); err == nil ||
		!strings.Contains(err.Error(), "at most") {
		t.Fatalf("a new branch past the cap: %v, want the cap", err)
	}
}

func TestTreeRoundTrip(t *testing.T) {
	setupEmptyDB(t)
	for _, args := range [][]string{{"add", "b", "B"}, {"add", "--parent", "0", "x", "X"}, {"add", "a"}} {
		if _, err := runCategory(t, args...); err != nil {
			t.Fatal(err)
		}
	}
	first, raw := exportDoc(t)
	setupEmptyDB(t)
	if err := importDoc(raw); err != nil {
		t.Fatal(err)
	}
	second, _ := exportDoc(t)
	if len(first.Categories) != 3 || !slices.EqualFunc(first.Categories, second.Categories, sameBranch) {
		t.Fatalf("round trip: %+v then %+v", first.Categories, second.Categories)
	}
}

// GET /api/export?format=json shares configDocBytes with `store export`, so
// the tree rides it too (POST /api/import is OPML; the JSON document is
// restored by `store import`).
func TestServeExportJSONCarriesTheTree(t *testing.T) {
	setupEmptyDB(t)
	if _, err := runCategory(t, "add", "offers", "Deals"); err != nil {
		t.Fatal(err)
	}
	rec := doReq(t, newMux(), "GET", "/api/export?format=json", "")
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `"path": "offers"`) {
		t.Fatalf("GET /api/export?format=json = %d %s", rec.Code, rec.Body)
	}
}

// sameBranch compares two exported branches, sources included.
func sameBranch(a, b categoryConfig) bool {
	return a.Path == b.Path && a.Description == b.Description && slices.Equal(a.Tags, b.Tags) && slices.Equal(a.Feeds, b.Feeds) &&
		(a.Closed == nil) == (b.Closed == nil) && (a.Closed == nil || *a.Closed == *b.Closed) && // D141
		orZero(a.Tier) == orZero(b.Tier) // D189
}

// D140: transforms travel in the config backup, and one that does not
// parse fails the whole import before anything is written.
func TestTransformConfigExportRoundTrip(t *testing.T) {
	setupTestDB(t)
	if err := transformSet(t, "deals", testTransformSpec); err != nil {
		t.Fatal(err)
	}
	var doc configDoc
	if err := withDB(false, func(ctx context.Context, db *DB) error {
		d, err := buildConfigDoc(ctx, db)
		doc = d
		return err
	}); err != nil {
		t.Fatalf("buildConfigDoc: %v", err)
	}
	if doc.Transforms["deals"] != testTransformSpec {
		t.Fatalf("export carries transforms=%v", doc.Transforms)
	}

	setupTestDB(t)
	captureCmdStdout(t)
	apply := func() error {
		return withDB(true, func(ctx context.Context, db *DB) error { return applyConfigDoc(ctx, db, &doc) })
	}
	if err := apply(); err != nil {
		t.Fatalf("applyConfigDoc: %v", err)
	}
	stored := func() map[string]string {
		got := map[string]string{}
		if err := withDB(false, func(ctx context.Context, db *DB) error {
			ts, err := db.Transforms(ctx)
			for _, tf := range ts {
				got[tf.Name] = tf.Spec
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return got
	}
	if got := stored(); len(got) != 1 || got["deals"] != testTransformSpec {
		t.Fatalf("imported transforms = %v", got)
	}

	// A transform that will not parse refuses the import atomically.
	setupTestDB(t)
	doc.Transforms["broken"] = "prompt: x\n"
	doc.Recipes = map[string]Recipe{"r": {Pipe: []string{"#sanitize"}}}
	doc.Feeds = []feedConfig{{Title: "F", URL: "https://f.example/x"}}
	err := apply()
	if !errors.Is(err, errValidation) || !strings.Contains(err.Error(), "broken") {
		t.Fatalf("import with an unparsable transform = %v, want errValidation naming it", err)
	}
	if got := stored(); len(got) != 0 {
		t.Fatalf("the refused import stored transforms %v", got)
	}
	d := openDB(t)
	if _, ok := d.recipes["r"]; ok || len(d.feeds) != 0 {
		t.Fatalf("the refused import wrote recipes %v or feeds %d", d.recipes, len(d.feeds))
	}
}

// A document may not switch a transform to use: summary while a STORED feed or
// recipe it leaves out still names it in #ai: setTransform refuses that, and
// import is the same write (D156). The refusal leaves the store unchanged.
func TestImportRefusesSummaryUseForAStoredPipeRef(t *testing.T) {
	d, _ := setupTestDB(t)
	if err := transformSet(t, "deals", testTransformSpec); err != nil {
		t.Fatal(err)
	}
	direct := &Feed{Title: "A", URL: "https://a.example/x", Pipe: []string{"#ai name=deals"}}
	if err := d.AddFeed(direct); err != nil {
		t.Fatal(err)
	}
	if err := withDB(true, func(ctx context.Context, db *DB) error {
		return db.PutRecipe(ctx, "offers", Recipe{Pipe: []string{"#ai name=deals"}})
	}); err != nil {
		t.Fatal(err)
	}
	captureCmdStdout(t)
	doc := configDoc{Transforms: map[string]string{"deals": "use: summary\n" + testTransformSpec}}
	err := withDB(true, func(ctx context.Context, db *DB) error { return applyConfigDoc(ctx, db, &doc) })
	want := fmt.Sprintf(`transform "deals" has use "summary", but #ai runs only rewrite transforms and feed(s) %d and recipe(s) offers name it`, direct.id)
	if !errors.Is(err, errValidation) || err.Error() != want {
		t.Fatalf("import = %v, want errValidation %q", err, want)
	}
	if err := withDB(false, func(ctx context.Context, db *DB) error {
		ts, err := db.Transforms(ctx)
		if err == nil && (len(ts) != 1 || ts[0].Spec != testTransformSpec) {
			err = fmt.Errorf("stored transforms changed: %v", ts)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}

	// A document that replaces both (the feed by URL, the recipe by name) is fine.
	doc.Feeds = []feedConfig{{Title: "A", URL: "https://a.example/x"}}
	doc.Recipes = map[string]Recipe{"offers": {Pipe: []string{"#sanitize"}}}
	if err := withDB(true, func(ctx context.Context, db *DB) error { return applyConfigDoc(ctx, db, &doc) }); err != nil {
		t.Fatalf("import replacing every reference: %v", err)
	}
}

// D189: the profile and the branches' tiers travel in the backup:
// absent leaves, "" clears the profile, "none" clears a tier.
func TestRelevanceConfigRoundTrip(t *testing.T) {
	setupEmptyDB(t)
	if doc, raw := exportDoc(t); doc.RelevanceProfile != nil || strings.Contains(raw, "relevance_profile") || strings.Contains(raw, `"tier"`) {
		t.Fatalf("an empty store exports %s", raw)
	}
	for _, args := range [][]string{{"add", "deals", "--tier", "skip"}, {"add", "news"}, {"profile", "set", "Go and security"}} {
		if _, err := runCategory(t, args...); err != nil {
			t.Fatal(err)
		}
	}
	first, raw := exportDoc(t)
	if first.RelevanceProfile == nil || *first.RelevanceProfile != "Go and security" ||
		len(first.Categories) != 2 || first.Categories[0].Tier == nil || *first.Categories[0].Tier != "skip" || first.Categories[1].Tier != nil {
		t.Fatalf("export = %s", raw)
	}
	setupEmptyDB(t)
	if err := importDoc(raw); err != nil {
		t.Fatal(err)
	}
	second, _ := exportDoc(t)
	if second.RelevanceProfile == nil || *second.RelevanceProfile != "Go and security" || !slices.EqualFunc(first.Categories, second.Categories, sameBranch) {
		t.Fatalf("round trip: %+v then %+v", first, second)
	}
	// Absent members leave both alone.
	if err := importDoc(`{"version":1,"categories":[{"path":"deals"}],"feeds":[]}`); err != nil {
		t.Fatal(err)
	}
	third, _ := exportDoc(t)
	if third.RelevanceProfile == nil || third.Categories[0].Tier == nil || *third.Categories[0].Tier != "skip" {
		t.Fatalf("absent members changed things: %+v", third)
	}
	// "none" and "" clear.
	if err := importDoc(`{"version":1,"relevance_profile":"","categories":[{"path":"deals","tier":"none"},{"path":"fresh","tier":"must"}],"feeds":[]}`); err != nil {
		t.Fatal(err)
	}
	fourth, _ := exportDoc(t)
	if fourth.RelevanceProfile != nil || fourth.Categories[0].Tier != nil || fourth.Categories[1].Path != "fresh" || fourth.Categories[1].Tier == nil || *fourth.Categories[1].Tier != "must" {
		t.Fatalf("after clearing: %+v", fourth)
	}
	for _, bad := range []string{
		`"relevance_profile":"` + strings.Repeat("x", 2001) + `","categories":[]`,
		`"categories":[{"path":"deals","tier":"urgent"}]`,
	} {
		if err := importDoc(`{"version":1,` + bad + `,"feeds":[]}`); err == nil {
			t.Errorf("import of %.40s... succeeded", bad)
		}
	}
}
