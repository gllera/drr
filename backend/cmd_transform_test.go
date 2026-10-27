package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A small valid transform spec (D140).
const testTransformSpec = `prompt: |
  Find the offers in the post.
fields:
  offers:
    list:
      product: text
      price: verbatim
template: |
  {{range .offers}}<section data-drr="card"><p data-drr="product">{{.product}}</p></section>{{end}}
`

func transformSet(t *testing.T, name, spec string) error {
	t.Helper()
	path := filepath.Join(t.TempDir(), "spec.yaml")
	if err := os.WriteFile(path, []byte(spec), 0o600); err != nil {
		t.Fatal(err)
	}
	return (&TransformSetCmd{Name: name, File: path}).Run()
}

func TestTransformCLI(t *testing.T) {
	setupTestDB(t)
	out := captureCmdStdout(t)

	if err := transformSet(t, "deals", testTransformSpec); err != nil {
		t.Fatalf("set: %v", err)
	}
	if err := (&TransformLsCmd{}).Run(); err != nil {
		t.Fatal(err)
	}
	if got := out.String(); got != "deals\n" {
		t.Fatalf("ls printed %q, want \"deals\\n\"", got)
	}
	out.Reset()
	if err := (&TransformShowCmd{Name: "deals"}).Run(); err != nil {
		t.Fatal(err)
	}
	if out.String() != testTransformSpec {
		t.Fatalf("show printed %q, want the file's bytes", out.String())
	}
	// The same spec again changes nothing and is not an error.
	if err := transformSet(t, "deals", testTransformSpec); err != nil {
		t.Fatalf("re-set: %v", err)
	}

	// -f - reads stdin.
	if err := (&TransformSetCmd{Name: "viastdin", File: "-", in: strings.NewReader(testTransformSpec)}).Run(); err != nil {
		t.Fatalf("set from stdin: %v", err)
	}

	bad := strings.Replace(testTransformSpec, "verbatim", "bogus", 1)
	err := transformSet(t, "broken", bad)
	if !errors.Is(err, errValidation) || exitCodeFor(err) != exitValidation || !strings.Contains(err.Error(), "price") {
		t.Fatalf("set of an invalid spec = %v (exit %d), want errValidation naming the field", err, exitCodeFor(err))
	}
	if err := transformSet(t, "Bad", testTransformSpec); err == nil || !strings.Contains(err.Error(), "must match") {
		t.Fatalf("set with name Bad = %v, want a name refusal", err)
	}

	out.Reset()
	if err := (&TransformRmCmd{Name: "deals"}).Run(); err != nil {
		t.Fatalf("rm: %v", err)
	}
	if err := (&TransformLsCmd{}).Run(); err != nil {
		t.Fatal(err)
	}
	if got := out.String(); got != "viastdin\n" {
		t.Fatalf("ls after rm printed %q, want only viastdin", got)
	}
	if err := (&TransformRmCmd{Name: "deals"}).Run(); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("rm of a missing transform = %v, want not found", err)
	}
}

// Review Focus 2: a pipe names a transform directly, through a recipe's own
// pipe, or by inheriting that recipe, and any of them blocks its removal. The
// pipes are seeded below validatePipe, which refuses #ai until the step is
// registered.
func TestRemoveTransformRefusedByFeedAndRecipe(t *testing.T) {
	d, _ := setupTestDB(t)
	if err := transformSet(t, "deals", testTransformSpec); err != nil {
		t.Fatal(err)
	}
	direct := &Feed{Title: "A", URL: "https://a.example/x", Pipe: []string{"#ai name=deals"}}
	inherits := &Feed{Title: "B", URL: "https://b.example/x", Recipe: "offers"}
	for _, f := range []*Feed{direct, inherits} {
		if err := d.AddFeed(f); err != nil {
			t.Fatal(err)
		}
	}
	if err := withDB(true, func(ctx context.Context, db *DB) error {
		return db.PutRecipe(ctx, "offers", Recipe{Pipe: []string{"#ai name=deals"}})
	}); err != nil {
		t.Fatal(err)
	}

	remove := func() error {
		return withDB(true, func(ctx context.Context, db *DB) error { return removeTransform(ctx, db, "deals") })
	}
	want := fmt.Sprintf(`transform "deals" is used by feed(s) %d, %d and recipe(s) offers; remove it from their pipes first`, direct.id, inherits.id)
	if err := remove(); err == nil || err.Error() != want {
		t.Fatalf("rm = %v\nwant %s", err, want)
	}

	// Only the recipe names it now (the direct feed lets go): the feed that
	// inherits it is still listed, and the feeds clause stays.
	editFeed(t, direct.id, func(f *Feed) { f.Pipe = nil })
	want = fmt.Sprintf(`transform "deals" is used by feed(s) %d and recipe(s) offers; remove it from their pipes first`, inherits.id)
	if err := remove(); err == nil || err.Error() != want {
		t.Fatalf("rm = %v\nwant %s", err, want)
	}

	// Only a feed names it: the recipe clause goes.
	if err := withDB(true, func(ctx context.Context, db *DB) error {
		return db.PutRecipe(ctx, "offers", Recipe{})
	}); err != nil {
		t.Fatal(err)
	}
	editFeed(t, direct.id, func(f *Feed) { f.Pipe = []string{"#ai name=deals"} })
	want = fmt.Sprintf(`transform "deals" is used by feed(s) %d; remove it from their pipes first`, direct.id)
	if err := remove(); err == nil || err.Error() != want {
		t.Fatalf("rm = %v\nwant %s", err, want)
	}

	editFeed(t, direct.id, func(f *Feed) { f.Pipe = nil })
	if err := remove(); err != nil {
		t.Fatalf("rm of an unreferenced transform: %v", err)
	}
}

// D140: a pipe naming a transform the store does not hold is refused at
// write, on the feed axis, the recipe axis and over HTTP; storing the
// transform lets the same writes pass.
func TestFeedPipeNamingUnknownTransformRefused(t *testing.T) {
	setupEmptyDB(t)
	const want = `pipe step "#ai name=nope": no transform "nope" (drr transform ls)`
	add := &AddCmd{Title: "A", URL: "https://a.example.com/feed", Pipe: []string{"#ai name=nope", "#sanitize"}}
	if err := add.Run(); err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("feed add: err = %v, want %q", err, want)
	}
	recipe := &RecipeSetCmd{Name: "r", Pipe: []string{"#ai name=nope", "#sanitize"}}
	if err := recipe.Run(); err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("recipe set: err = %v, want %q", err, want)
	}
	rec := doReq(t, newMux(), "PUT", "/api/recipes/r", `{"pipe":["#ai name=nope","#sanitize"]}`)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `no transform \"nope\"`) {
		t.Fatalf("PUT /api/recipes/r = %d %s, want 400 naming the transform", rec.Code, rec.Body)
	}
	if got := len(reopenDB(t).Recipes()); got != 1 { // the seeded default only
		t.Fatalf("%d recipes stored, want only the default", got)
	}

	if err := transformSet(t, "nope", testTransformSpec); err != nil {
		t.Fatal(err)
	}
	if err := add.Run(); err != nil {
		t.Fatalf("feed add with the transform stored: %v", err)
	}
	if err := recipe.Run(); err != nil {
		t.Fatalf("recipe set with the transform stored: %v", err)
	}
	rec = doReq(t, newMux(), "PUT", "/api/recipes/r", `{"pipe":["#ai name=nope","#sanitize"]}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("PUT /api/recipes/r = %d %s, want 200", rec.Code, rec.Body)
	}
}

// D140: a config import is judged against its own transforms merged with
// the store's.
func TestConfigImportChecksTransformRefs(t *testing.T) {
	setupEmptyDB(t)
	doc := &configDoc{Recipes: map[string]Recipe{"r": {Pipe: []string{"#ai name=ghost", "#sanitize"}}}}
	err := withDB(true, func(ctx context.Context, db *DB) error { return applyConfigDoc(ctx, db, doc) })
	if err == nil || !strings.Contains(err.Error(), `no transform "ghost"`) {
		t.Fatalf("err = %v, want no transform \"ghost\"", err)
	}
	if err := transformSet(t, "ghost", testTransformSpec); err != nil {
		t.Fatal(err)
	}
	if err := withDB(true, func(ctx context.Context, db *DB) error { return applyConfigDoc(ctx, db, doc) }); err != nil {
		t.Fatalf("with the transform stored: %v", err)
	}
}

// D156: a transform an #ai step names stays a rewrite. Setting it to
// use: summary is refused (errValidation), naming the feeds and recipes whose
// pipes run it, until none does; a summary transform no pipe names is stored.
func TestSetSummaryUseRefusedWhilePipesNameIt(t *testing.T) {
	d, _ := setupTestDB(t)
	if err := transformSet(t, "x", testTransformSpec); err != nil {
		t.Fatal(err)
	}
	direct := &Feed{Title: "A", URL: "https://a.example/x", Pipe: []string{"#ai name=x"}}
	if err := d.AddFeed(direct); err != nil {
		t.Fatal(err)
	}
	if err := withDB(true, func(ctx context.Context, db *DB) error {
		return db.PutRecipe(ctx, "offers", Recipe{Pipe: []string{"#ai name=x"}})
	}); err != nil {
		t.Fatal(err)
	}
	summary := "use: summary\n" + testTransformSpec
	err := transformSet(t, "x", summary)
	want := fmt.Sprintf(`transform "x" has use "summary", but #ai runs only rewrite transforms and feed(s) %d and recipe(s) offers name it`, direct.id)
	if !errors.Is(err, errValidation) || !strings.Contains(err.Error(), want) {
		t.Fatalf("set = %v\nwant errValidation with %s", err, want)
	}
	if err := withDB(true, func(ctx context.Context, db *DB) error {
		return db.PutRecipe(ctx, "offers", Recipe{})
	}); err != nil {
		t.Fatal(err)
	}
	editFeed(t, direct.id, func(f *Feed) { f.Pipe = nil })
	if err := transformSet(t, "x", summary); err != nil {
		t.Fatalf("set with no pipe naming it: %v", err)
	}
	if err := transformSet(t, "y", summary); err != nil {
		t.Fatalf("set of a new summary transform: %v", err)
	}
}

// D156: a config import judges an #ai step by the document's own
// spec for the transform: a summary-use one is refused, the same name as a
// rewrite passes.
func TestConfigImportRefusesSummaryTransformInPipe(t *testing.T) {
	setupEmptyDB(t)
	doc := &configDoc{
		Transforms: map[string]string{"s": "use: summary\n" + testTransformSpec},
		Recipes:    map[string]Recipe{"r": {Pipe: []string{"#ai name=s", "#sanitize"}}},
	}
	err := withDB(true, func(ctx context.Context, db *DB) error { return applyConfigDoc(ctx, db, doc) })
	if err == nil || !strings.Contains(err.Error(), `transform "s" has use "summary"`) {
		t.Fatalf("err = %v, want the summary transform refused", err)
	}
	doc.Transforms["s"] = testTransformSpec
	if err := withDB(true, func(ctx context.Context, db *DB) error { return applyConfigDoc(ctx, db, doc) }); err != nil {
		t.Fatalf("as a rewrite: %v", err)
	}
}

// D184: dedup: is checked when the transform is written, by `drr
// transform set` and drr_set_transform alike: a good path list is stored as
// written; a path naming no declared field, and dedup: on a summary, are
// refused (errValidation over the CLI) with the path or the use named, and
// nothing is stored.
func TestTransformSetChecksDedup(t *testing.T) {
	setupTestDB(t)
	good := testTransformSpec + "dedup: [offers.product, offers.price]\n"
	if err := transformSet(t, "deals", good); err != nil {
		t.Fatalf("set with dedup: %v", err)
	}
	err := transformSet(t, "broken", testTransformSpec+"dedup: [offers.nope]\n")
	if !errors.Is(err, errValidation) || !strings.Contains(err.Error(), "offers.nope") {
		t.Fatalf("set with an unknown path = %v, want errValidation naming it", err)
	}
	summary := "use: summary\nprompt: Summarize.\nfields:\n  lead: text\ntemplate: '<p>{{.lead}}</p>'\ndedup: [lead]\n"
	if err := transformSet(t, "summary", summary); !errors.Is(err, errValidation) || !strings.Contains(err.Error(), "use: summary") {
		t.Fatalf("set of a summary with dedup = %v, want errValidation naming the use", err)
	}

	cs := mcpSessionWith(t, addConfigTools)
	if e := callConfig(t, cs, "drr_set_transform", map[string]any{"name": "other", "spec": testTransformSpec + "dedup: [offers]\n"}, nil); !strings.Contains(e, "names a list") {
		t.Fatalf("drr_set_transform with a list path = %q, want the refusal", e)
	}
	var list listTransformsOut
	if e := callConfig(t, cs, "drr_list_transforms", map[string]any{}, &list); e != "" {
		t.Fatal(e)
	}
	if len(list.Transforms) != 1 || list.Transforms[0].Name != "deals" || list.Transforms[0].Spec != good {
		t.Fatalf("stored transforms = %+v, want deals alone, as written", list.Transforms)
	}
}
