package main

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"drr/ingest"
)

// recipeSet runs `drr recipe set` against the test store.
func recipeSet(t *testing.T, name, ingest string, pipe ...string) error {
	t.Helper()
	cmd := &RecipeSetCmd{Name: name, Ingest: ingest, Pipe: pipe}
	return cmd.Run()
}

func TestRecipeSetUpsertAndShow(t *testing.T) {
	setupEmptyDB(t) // points globals.Store at a temp dir
	// #default is the composition token; recipes other than default may use it.
	if err := recipeSet(t, "read", "", "#readability", "#sanitize"); err != nil {
		t.Fatalf("recipe set: %v", err)
	}
	if r := reopenDB(t).Recipes()["read"]; !slices.Equal(r.Pipe, []string{"#readability", "#sanitize"}) {
		t.Errorf("read pipe = %v", r.Pipe)
	}
}

// TestRecipeSetRejectsUnknownIngestBuiltin mirrors pipe validation on the ingest
// axis: a typo'd #-builtin must fail at `recipe set`, not silently dispatch as a
// shell command (`/bin/sh -c '#feeds'`) at fetch time and break every feed using
// the recipe.
func TestRecipeSetRejectsUnknownIngestBuiltin(t *testing.T) {
	setupEmptyDB(t)
	if err := recipeSet(t, "foo", "#feeds", "#sanitize"); err == nil {
		t.Fatal("recipe set with ingest '#feeds' should be rejected")
	}
}

// TestRecipeSetTrimsIngest guards that surrounding whitespace is trimmed from
// the ingest override (an untrimmed ' #feed ' would dispatch as a shell command).
func TestRecipeSetTrimsIngest(t *testing.T) {
	setupEmptyDB(t)
	if err := recipeSet(t, "foo", "  #feed  ", "#sanitize"); err != nil {
		t.Fatalf("recipe set: %v", err)
	}
	if got := reopenDB(t).Recipes()["foo"].Ingest; got != "#feed" {
		t.Errorf("ingest = %q, want %q (trimmed)", got, "#feed")
	}
}

func TestRecipeSetClearIngest(t *testing.T) {
	setupEmptyDB(t)
	_ = recipeSet(t, "tg", "srr-telegram", "#sanitize")
	if err := recipeSet(t, "tg", "", "#sanitize"); err != nil { // -i "" clears
		t.Fatalf("recipe set clear ingest: %v", err)
	}
	if got := reopenDB(t).Recipes()["tg"].Ingest; got != "" {
		t.Errorf("tg ingest = %q, want empty", got)
	}
}

func TestRecipeRmRefusesDefault(t *testing.T) {
	setupEmptyDB(t)
	if err := (&RecipeRmCmd{Name: defaultRecipeName}).Run(); err == nil {
		t.Error("recipe rm default accepted, want error")
	}
}

func TestRecipeRmRemoves(t *testing.T) {
	setupEmptyDB(t)
	if err := recipeSet(t, "gone", "", "#sanitize"); err != nil {
		t.Fatalf("recipe set: %v", err)
	}
	if err := (&RecipeRmCmd{Name: "gone"}).Run(); err != nil {
		t.Fatalf("recipe rm: %v", err)
	}
	if _, ok := reopenDB(t).Recipes()["gone"]; ok {
		t.Error("recipe \"gone\" still present after rm")
	}
}

func TestRecipeSetDefaultRejectsDefaultToken(t *testing.T) {
	setupEmptyDB(t)
	// #default is forbidden inside the default recipe (it IS the default).
	if err := recipeSet(t, defaultRecipeName, "", "#default", "#minify"); err == nil {
		t.Error("recipe set default with #default accepted, want error")
	}
	// but allowed in any other recipe
	if err := recipeSet(t, "x", "", "#default"); err != nil {
		t.Errorf("recipe set x with #default rejected: %v", err)
	}
}

// RecipeLsCmd prints every recipe; RecipeShowCmd prints one and errors with a
// "not found" message on an unknown name.
func TestRecipeLsAndShow(t *testing.T) {
	setupEmptyDB(t)
	if err := recipeSet(t, "read", "", "#sanitize"); err != nil {
		t.Fatalf("recipe set: %v", err)
	}

	out := captureCmdStdout(t)

	if err := (&RecipeLsCmd{Format: "json"}).Run(); err != nil {
		t.Fatalf("RecipeLsCmd: %v", err)
	}
	if !strings.Contains(out.String(), "read") || !strings.Contains(out.String(), defaultRecipeName) {
		t.Errorf("ls output missing recipes (read + default): %s", out.String())
	}

	out.Reset()
	if err := (&RecipeShowCmd{Name: "read", Format: "json"}).Run(); err != nil {
		t.Fatalf("RecipeShowCmd: %v", err)
	}
	if !strings.Contains(out.String(), "#sanitize") {
		t.Errorf("show output missing the recipe pipe: %s", out.String())
	}

	err := (&RecipeShowCmd{Name: "nope", Format: "json"}).Run()
	if err == nil || !strings.Contains(err.Error(), `recipe "nope" not found`) {
		t.Errorf("RecipeShowCmd(nope) = %v, want a 'recipe \"nope\" not found' error", err)
	}
}

func TestRecipeRmRefusesReferenced(t *testing.T) {
	setupEmptyDB(t)
	_ = recipeSet(t, "read", "", "#readability", "#default")
	if err := openDB(t).AddFeed(&Feed{Title: "T", URL: "http://example.com/rss", Recipe: "read"}); err != nil {
		t.Fatal(err)
	}
	if err := (&RecipeRmCmd{Name: "read"}).Run(); err == nil {
		t.Error("recipe rm of a referenced recipe accepted, want error listing feed ids")
	}
}

// The secret-scope grant is a first-class recipe axis: `recipe set --secrets`
// stores it (trimmed, empties dropped), a dotted scope is rejected at config
// time (parseSecrets forbids '.' in scope names, so it could never match), and
// a set without --secrets clears it — full-replace like the other axes.
func TestRecipeSetSecrets(t *testing.T) {
	setupEmptyDB(t)
	if err := (&RecipeSetCmd{Name: "tg", Pipe: []string{"#sanitize"}, Secrets: []string{" telegram ", ""}}).Run(); err != nil {
		t.Fatalf("recipe set: %v", err)
	}
	if got := reopenDB(t).Recipes()["tg"].Secrets; !slices.Equal(got, []string{"telegram"}) {
		t.Errorf("secrets = %v, want [telegram] (trimmed, empty dropped)", got)
	}

	if err := (&RecipeSetCmd{Name: "tg", Secrets: []string{"a.b"}}).Run(); err == nil {
		t.Error("dotted secret scope accepted, want config-time rejection")
	}

	// Full replace: re-set without --secrets clears the grant.
	if err := (&RecipeSetCmd{Name: "tg", Pipe: []string{"#sanitize"}}).Run(); err != nil {
		t.Fatalf("recipe set (clear): %v", err)
	}
	if got := reopenDB(t).Recipes()["tg"].Secrets; got != nil {
		t.Errorf("secrets = %v, want nil after a set without --secrets", got)
	}
}

// TestValidatePipeChecksParameters pins the config-time gate on a built-in's
// PARAMETERS, not just its name. A built-in parses its params inside the
// per-item closure, so `#readability timout=30s` used to be stored by every
// write surface (recipe set, feed add -p, store import, the GUI, the MCP tool)
// and then fail the FETCH of every feed on that recipe, every five minutes,
// with nothing pointing back at the command that introduced it.
func TestValidatePipeChecksParameters(t *testing.T) {
	for _, tc := range []struct {
		name string
		pipe []string
		bad  string // substring the error must name; "" = must pass
	}{
		{"unknown param", []string{"#readability timout=30s"}, "timout"},
		{"bad regex", []string{"#filter keep_title=notaregex"}, "keep_title"},
		{"bad duration", []string{"#readability timeout=notaduration"}, "timeout"},
		{"negative int", []string{"#filter min_words=-3"}, "min_words"},
		{"unknown module", []string{"#nosuchmod"}, "unknown built-in"},
		{"valid params", []string{"#readability timeout=30s", "#filter min_words=50"}, ""},
		{"parameterless", []string{"#sanitize", "#minify", "#unlazy"}, ""},
		{"external command untouched", []string{"my-script --flag=bogus"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := validatePipe(tc.pipe, true)
			if tc.bad == "" {
				if err != nil {
					t.Fatalf("validatePipe(%v) = %v, want nil", tc.pipe, err)
				}
				return
			}
			if err == nil {
				t.Fatalf("validatePipe(%v) = nil, want an error naming %q", tc.pipe, tc.bad)
			}
			if !strings.Contains(err.Error(), tc.bad) {
				t.Errorf("error %q does not name %q", err, tc.bad)
			}
		})
	}
}

// #default takes no parameters (D218): the save check read only a
// step's first word, while the fetch expands the exact token, so
// '#default x=1' saved and then failed every fetch of the feed.
func TestValidatePipeDefaultTakesNoParameters(t *testing.T) {
	err := validatePipe([]string{"#default x=1"}, true)
	if err == nil || !strings.Contains(err.Error(), "#default takes no parameters") {
		t.Fatalf("validatePipe(#default x=1) = %v, want %q", err, "#default takes no parameters")
	}
	if err := validatePipe([]string{"#readability", "#default"}, true); err != nil {
		t.Fatalf("validatePipe(#readability, #default) = %v, want nil", err)
	}
}

// D159: a recipe's ingest is its feeds' ingest. A recipe write that would
// move a feed onto #digest with a web URL, or off it with a digest URL, is
// refused naming the feed, as normalizeFeed refuses the feed itself: through
// `drr recipe set`, PUT /api/recipes/{name}, drr_set_recipe and a store
// import's recipes (for the stored feeds the document leaves). A feed the
// write leaves on its side is not judged again: its own ingest wins, an
// unrelated edit passes beside a feed an older drr left broken, and moving
// that feed back repairs it.
func TestRecipeWriteKeepsTheDigestRule(t *testing.T) {
	d, _ := setupTestDB(t)
	seedDigestTransform(t, "digest", digestSpec)
	putRecipe := func(name string, r Recipe) {
		t.Helper()
		if err := withDB(true, func(ctx context.Context, db *DB) error { return db.PutRecipe(ctx, name, r) }); err != nil {
			t.Fatal(err)
		}
	}
	putRecipe("web", Recipe{Pipe: []string{"#sanitize"}})
	putRecipe("dg", Recipe{Ingest: ingest.Digest})
	putRecipe("own", Recipe{Pipe: []string{"#sanitize"}})
	putRecipe("old", Recipe{Ingest: ingest.Digest})
	plain := &Feed{Title: "Plain", URL: "https://example.com/plain.xml"} // runs default
	web := &Feed{Title: "Web", URL: "https://example.com/web.xml", Recipe: "web"}
	daily := &Feed{Title: "Daily", URL: "digest:news?lang=English", Recipe: "dg"}
	own := &Feed{Title: "Own", URL: "https://example.com/own.xml", Recipe: "own", Ingest: ingest.Builtin}
	// The seam writes no check: the shape this bug left in a store.
	broken := &Feed{Title: "Broken", URL: "https://example.com/broken.xml", Recipe: "old"}
	for _, f := range []*Feed{plain, web, daily, own, broken} {
		seedFeed(t, d, f)
	}
	onto := func(f *Feed) string { return fmt.Sprintf(`feed %d %q would run ingest "#digest"`, f.id, f.Title) }
	cs := mcpSessionWith(t, addConfigTools)
	mux := newMux()

	refusals := []struct{ name, ingest, want string }{
		{"web", ingest.Digest, onto(web)},
		{"default", ingest.Digest, onto(plain)}, // every feed that inherits it
		{"dg", "", fmt.Sprintf(`feed %d "Daily" would run ingest "#feed": url "digest:news?lang=English" is a digest feed's`, daily.id)},
	}
	for _, c := range refusals {
		if err := recipeSet(t, c.name, c.ingest, "#sanitize"); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("recipe set %s -i %q: err = %v, want %s", c.name, c.ingest, err, c.want)
		}
		body := fmt.Sprintf(`{"ingest":%q,"pipe":["#sanitize"]}`, c.ingest)
		rec := doReq(t, mux, "PUT", "/api/recipes/"+c.name, body)
		if wantJSON := strings.ReplaceAll(c.want, `"`, `\"`); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), wantJSON) {
			t.Errorf("PUT /api/recipes/%s %s = %d %s, want 400 with %s", c.name, body, rec.Code, rec.Body, c.want)
		}
		args := map[string]any{"name": c.name, "ingest": c.ingest, "pipe": []string{"#sanitize"}}
		if e := callConfig(t, cs, "drr_set_recipe", args, nil); !strings.Contains(e, c.want) {
			t.Errorf("drr_set_recipe %v = %q, want %s", args, e, c.want)
		}
	}
	doc := &configDoc{Recipes: map[string]Recipe{"web": {Ingest: ingest.Digest}}}
	err := withDB(true, func(ctx context.Context, db *DB) error { return applyConfigDoc(ctx, db, doc) })
	if err == nil || !strings.Contains(err.Error(), onto(web)) {
		t.Errorf("store import moving web onto #digest: err = %v, want %s", err, onto(web))
	}
	stored := reopenDB(t).Recipes()
	if stored["web"].Ingest != "" || stored["dg"].Ingest != ingest.Digest || stored[defaultRecipeName].Ingest != "" {
		t.Fatalf("a refused write was stored: %+v", stored)
	}

	// Its own ingest keeps a feed where it is, and a write that moves no
	// feed passes beside the broken one.
	if err := recipeSet(t, "own", ingest.Digest, "#sanitize"); err != nil {
		t.Errorf("recipe set own -i #digest (its one feed has its own ingest): %v", err)
	}
	if err := recipeSet(t, "web", "", "#readability", "#sanitize"); err != nil {
		t.Errorf("recipe set web without an ingest change: %v", err)
	}
	if err := recipeSet(t, "old", "", "#sanitize"); err != nil {
		t.Errorf("recipe set old -i \"\" (moves the broken feed back): %v", err)
	}
}
