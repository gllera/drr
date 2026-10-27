package main

import (
	"context"
	"strings"
	"testing"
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
		if err == nil && stripCount(recipes[defaultRecipeName].Pipe) != 0 {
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

// A second #readability in an effective pipe re-fetches the page and, when it
// fails, flags a good article as the feed's text (D172): refused on the
// paths the one-#strip rule covers, naming where the other one is.
func TestRefuseTwoReadabilityInAPipe(t *testing.T) {
	const msg = "a pipe holds at most one #readability"
	setup := func(t *testing.T) {
		t.Helper()
		setupEmptyDB(t)
		if err := stripSetRecipe("readability", "#readability", "#default"); err != nil {
			t.Fatalf("recipe with one #readability: %v", err)
		}
	}
	want := func(t *testing.T, err error, parts ...string) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), msg) {
			t.Fatalf("err = %v, want %q", err, msg)
		}
		for _, p := range parts {
			if !strings.Contains(err.Error(), p) {
				t.Errorf("err = %v, want it to name %q", err, p)
			}
		}
	}
	feedPipe := []string{"#readability", "#strip select=x", "#default"}

	t.Run("saveFeed", func(t *testing.T) {
		setup(t)
		want(t, stripSaveFeed("one", "readability", feedPipe...), `recipe "readability"`)
		if err := stripSaveFeed("two", "readability", "#readability", "#strip select=x"); err != nil {
			t.Fatalf("a pipe that replaces the recipe's: %v", err)
		}
	})
	t.Run("own pipe holds two", func(t *testing.T) {
		setupEmptyDB(t)
		err := stripSaveFeed("dbl", "", "#readability", "#readability", "#sanitize")
		want(t, err, "the feed's own pipe holds two")
		if strings.Contains(err.Error(), "recipe") {
			t.Errorf("err = %v, must not blame a recipe that has none", err)
		}
	})
	t.Run("drr_update_feed", func(t *testing.T) {
		setup(t)
		if err := stripSaveFeed("one", "", "#readability", "#default"); err != nil {
			t.Fatal(err)
		}
		r := "readability"
		_, _, err := mcpUpdateFeed(context.Background(), nil, updateFeedIn{ID: 0, Recipe: &r})
		want(t, err, `recipe "readability"`)
	})
	t.Run("recipe write", func(t *testing.T) {
		setup(t)
		if err := stripSetRecipe("plain", "#minify"); err != nil {
			t.Fatal(err)
		}
		if err := stripSaveFeed("own", "plain", "#readability", "#default"); err != nil {
			t.Fatal(err)
		}
		want(t, stripSetRecipe("plain", "#readability", "#default"), `feed `, `"own"`)
	})
	t.Run("default write", func(t *testing.T) {
		setup(t)
		want(t, stripSetRecipe("default", "#readability", "#sanitize"), `recipe "readability"`)
	})
	t.Run("feed apply", func(t *testing.T) {
		setup(t)
		doc := `{"title":"F","url":"https://example.com/f","recipe":"readability","pipe":["#readability","#strip select=x","#default"]}`
		want(t, applyFromString(t, doc), `recipe "readability"`)
	})
	t.Run("import", func(t *testing.T) {
		setupEmptyDB(t)
		doc := `{"version":1,"recipes":{"readability":{"pipe":["#readability","#default"]}},"feeds":[{"title":"F","url":"https://example.com/f","recipe":"readability","pipe":["#readability","#default"]}]}`
		want(t, importDoc(doc))
	})
}
