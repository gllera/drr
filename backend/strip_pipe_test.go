package main

import (
	"context"
	"slices"
	"strings"
	"testing"

	"drr/mod"
)

// One #strip per effective pipe is refused when a pipe is written, not only
// at the next fetch (D174).

func stripSetRecipe(name string, pipe ...string) error {
	return withDB(true, func(ctx context.Context, db *DB) error {
		return setRecipe(ctx, db, name, "", pipe, nil)
	})
}

func stripSaveFeed(title, recipe string, pipe ...string) error {
	return withDB(true, func(ctx context.Context, db *DB) error {
		_, err := upsertView(ctx, db, nil, &feedView{Title: title, URL: "https://example.com/" + title, Recipe: recipe, Pipe: pipe})
		return err
	})
}

func TestStripFeedWriteRefusedOverRecipeWithStrip(t *testing.T) {
	setupEmptyDB(t)
	if err := stripSetRecipe("r", "#strip select=div.a", "#default"); err != nil {
		t.Fatalf("recipe with one #strip: %v", err)
	}
	err := stripSaveFeed("one", "r", "#strip select=div.b", "#default")
	if err == nil || !strings.Contains(err.Error(), `a pipe holds at most one #strip (recipe "r" already has one)`) {
		t.Fatalf("feed over a recipe with #strip: %v", err)
	}
	// Replacing the recipe's pipe (no #default) leaves one; so does no #strip of its own.
	if err := stripSaveFeed("two", "r", "#strip select=div.b"); err != nil {
		t.Fatalf("feed replacing the pipe: %v", err)
	}
	if err := stripSaveFeed("three", "r", "#default", "#minify"); err != nil {
		t.Fatalf("feed without a #strip of its own: %v", err)
	}
}

func TestStripRecipeWriteRefusedOverFeedWithStrip(t *testing.T) {
	setupEmptyDB(t)
	if err := stripSetRecipe("plain", "#minify"); err != nil {
		t.Fatal(err)
	}
	if err := stripSaveFeed("own", "plain", "#strip select=div.e", "#default"); err != nil {
		t.Fatalf("feed holding the only #strip: %v", err)
	}
	err := stripSetRecipe("plain", "#strip select=div.f", "#default")
	if err == nil || !strings.Contains(err.Error(), `a pipe holds at most one #strip (feed `) || !strings.Contains(err.Error(), `"own" already has one`) {
		t.Fatalf("recipe write over a feed's #strip: %v", err)
	}
	if err := stripSetRecipe("plain", "#minify", "#sanitize"); err != nil {
		t.Fatalf("recipe write without a #strip: %v", err)
	}
}

// A #strip put into default reaches every recipe whose pipe expands #default:
// one that already holds a #strip is refused, named, whether or not a feed
// runs it, and default keeps its old pipe.
func TestStripDefaultRecipeWriteChecksOtherRecipes(t *testing.T) {
	setupEmptyDB(t)
	if err := stripSetRecipe("x", "#strip select=div.b", "#default"); err != nil {
		t.Fatalf("recipe with one #strip over default: %v", err)
	}
	err := stripSetRecipe("default", "#strip select=div.a", "#sanitize")
	if err == nil || !strings.Contains(err.Error(), `a pipe holds at most one #strip (recipe "x" already has one)`) {
		t.Fatalf("default write under a recipe with #strip: %v", err)
	}
	// With a feed on x that has no pipe of its own, the same.
	if err := stripSaveFeed("onx", "x"); err != nil {
		t.Fatal(err)
	}
	if err := stripSetRecipe("default", "#strip select=div.a", "#sanitize"); err == nil {
		t.Fatal("default write refused once, accepted with a feed on x")
	}
	if err := withDB(false, func(ctx context.Context, db *DB) error {
		recipes, err := db.Recipes(ctx)
		if err == nil && mod.StripCount(recipes[defaultRecipeName].Pipe) != 0 {
			t.Errorf("default after the refusals = %q", recipes[defaultRecipeName].Pipe)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	// A recipe that replaces default's pipe (no #default) does not stand in the way.
	if err := stripSetRecipe("x", "#strip select=div.b", "#sanitize"); err != nil {
		t.Fatal(err)
	}
	if err := stripSetRecipe("default", "#strip select=div.a", "#sanitize"); err != nil {
		t.Fatalf("default write once x no longer expands it: %v", err)
	}
}

func TestStripDefaultRecipeWriteChecksFeedsWithoutRecipe(t *testing.T) {
	setupEmptyDB(t)
	if err := stripSaveFeed("bare", "", "#strip select=div.e", "#default"); err != nil {
		t.Fatal(err)
	}
	err := stripSetRecipe("default", "#strip select=div.f", "#sanitize")
	if err == nil || !strings.Contains(err.Error(), `(feed `) {
		t.Fatalf("default recipe write: %v", err)
	}
}

// D178: a pipe may hold #readability twice, on every write path, where
// a second #strip is still refused with the plain message.
func TestTwoReadabilityAccepted(t *testing.T) {
	setup := func(t *testing.T) {
		t.Helper()
		setupEmptyDB(t)
		if err := stripSetRecipe("readability", "#readability", "#default"); err != nil {
			t.Fatalf("recipe with one #readability: %v", err)
		}
	}
	stored := func(t *testing.T, title string, want ...string) {
		t.Helper()
		if err := withDB(false, func(ctx context.Context, db *DB) error {
			fs, err := db.Feeds(ctx)
			if err != nil {
				return err
			}
			for _, f := range fs {
				if f.Title == title {
					if !slices.Equal(f.Pipe, want) {
						t.Errorf("%s pipe = %q, want %q", title, f.Pipe, want)
					}
					return nil
				}
			}
			t.Errorf("feed %q not stored", title)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	feedPipe := []string{"#readability", "#default"}
	storedRecipePipe := func(t *testing.T, name string, want ...string) {
		t.Helper()
		if err := withDB(false, func(ctx context.Context, db *DB) error {
			recipes, err := db.Recipes(ctx)
			if err != nil {
				return err
			}
			if got := recipes[name].Pipe; !slices.Equal(got, want) {
				t.Errorf("recipe %q pipe = %q, want %q", name, got, want)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	storedRecipeOf := func(t *testing.T, title string) string {
		t.Helper()
		var got string
		if err := withDB(false, func(ctx context.Context, db *DB) error {
			fs, err := db.Feeds(ctx)
			if err != nil {
				return err
			}
			for _, f := range fs {
				if f.Title == title {
					got = f.Recipe
					return nil
				}
			}
			t.Errorf("feed %q not stored", title)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		return got
	}

	t.Run("saveFeed", func(t *testing.T) {
		setup(t)
		if err := stripSaveFeed("one", "readability", feedPipe...); err != nil {
			t.Fatalf("own pipe over a recipe holding one: %v", err)
		}
		stored(t, "one", feedPipe...)
	})
	t.Run("own pipe holds two", func(t *testing.T) {
		setupEmptyDB(t)
		if err := stripSaveFeed("dbl", "", "#readability", "#readability", "#sanitize"); err != nil {
			t.Fatal(err)
		}
		stored(t, "dbl", "#readability", "#readability", "#sanitize")
	})
	t.Run("drr_update_feed", func(t *testing.T) {
		setup(t)
		if err := stripSaveFeed("one", "", "#readability", "#default"); err != nil {
			t.Fatal(err)
		}
		r := "readability"
		if _, _, err := mcpUpdateFeed(context.Background(), nil, updateFeedIn{ID: 0, Recipe: &r}); err != nil {
			t.Fatal(err)
		}
		if got := storedRecipeOf(t, "one"); got != "readability" {
			t.Errorf("recipe after the update = %q, want readability", got)
		}
		stored(t, "one", feedPipe...)
	})
	t.Run("recipe write", func(t *testing.T) {
		setup(t)
		if err := stripSetRecipe("plain", "#minify"); err != nil {
			t.Fatal(err)
		}
		if err := stripSaveFeed("own", "plain", "#readability", "#default"); err != nil {
			t.Fatal(err)
		}
		if err := stripSetRecipe("plain", "#readability", "#default"); err != nil {
			t.Fatal(err)
		}
		storedRecipePipe(t, "plain", "#readability", "#default")
		stored(t, "own", feedPipe...)
	})
	t.Run("default write", func(t *testing.T) {
		setup(t)
		if err := stripSetRecipe("default", "#readability", "#sanitize"); err != nil {
			t.Fatal(err)
		}
		storedRecipePipe(t, "default", "#readability", "#sanitize")
	})
	t.Run("feed apply", func(t *testing.T) {
		setup(t)
		doc := `{"title":"F","url":"https://example.com/f","recipe":"readability","pipe":["#readability","#strip select=x","#default"]}`
		if err := applyFromString(t, doc); err != nil {
			t.Fatal(err)
		}
		stored(t, "F", "#readability", "#strip select=x", "#default")
		if got := storedRecipeOf(t, "F"); got != "readability" {
			t.Errorf("recipe after the apply = %q, want readability", got)
		}
	})
	t.Run("import", func(t *testing.T) {
		setupEmptyDB(t)
		doc := `{"version":1,"recipes":{"readability":{"pipe":["#readability","#default"]}},"feeds":[{"title":"F","url":"https://example.com/f","recipe":"readability","pipe":["#readability","#default"]}]}`
		if err := importDoc(doc); err != nil {
			t.Fatal(err)
		}
		storedRecipePipe(t, "readability", "#readability", "#default")
		stored(t, "F", feedPipe...)
		if got := storedRecipeOf(t, "F"); got != "readability" {
			t.Errorf("recipe after the import = %q, want readability", got)
		}
	})
	t.Run("two strip still refused", func(t *testing.T) {
		setupEmptyDB(t)
		if err := stripSetRecipe("s", "#strip select=p", "#default"); err != nil {
			t.Fatal(err)
		}
		const msg = "a pipe holds at most one #strip"
		errs := map[string]error{
			"saveFeed":  stripSaveFeed("one", "s", "#strip select=p", "#default"),
			"own pipe":  stripSaveFeed("two", "", "#strip select=p", "#strip select=p"),
			"recipe":    stripSetRecipe("t", "#strip select=p", "#strip select=p"),
			"feedApply": applyFromString(t, `{"title":"F","url":"https://example.com/f","recipe":"s","pipe":["#strip select=p","#default"]}`),
		}
		for name, err := range errs {
			if err == nil || !strings.Contains(err.Error(), msg) {
				t.Errorf("%s: err = %v, want %q", name, err, msg)
			}
		}
	})
}

// An import document is judged recipe by recipe against the stored ones
// (D174): recipe r, which expands #default, over a stored default that holds
// a #strip, holds two and is refused, and nothing is stored.
func TestImportRefusesRecipeWithSecondStrip(t *testing.T) {
	setupEmptyDB(t)
	if err := stripSetRecipe("default", "#strip select=div.a", "#sanitize"); err != nil {
		t.Fatal(err)
	}
	doc := `{"version":1,"recipes":{"r":{"pipe":["#strip select=p","#default"]}}}`
	err := importDoc(doc)
	if err == nil || !strings.Contains(err.Error(), "a pipe holds at most one #strip") {
		t.Fatalf("import err = %v, want the one-#strip refusal", err)
	}
	if err := withDB(false, func(ctx context.Context, db *DB) error {
		recipes, err := db.Recipes(ctx)
		if err != nil {
			return err
		}
		if _, ok := recipes["r"]; ok {
			t.Errorf("recipe r stored despite the refusal: %q", recipes["r"].Pipe)
		}
		if got := recipes[defaultRecipeName].Pipe; !slices.Equal(got, []string{"#strip select=div.a", "#sanitize"}) {
			t.Errorf("default after the refusal = %q", got)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
