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
