package main

import (
	"context"
	"net/http"
	"testing"
)

func TestPutRecipe(t *testing.T) {
	setupTestDB(t)
	body := `{"ingest":"","pipe":["#sanitize","#minify"]}`
	rec := doReq(t, newMux(), "PUT", "/api/recipes/clean", body)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d (%s)", rec.Code, rec.Body)
	}
	recipes := reopenDB(t).Recipes()
	if r, ok := recipes["clean"]; !ok || len(r.Pipe) != 2 {
		t.Fatalf("recipe not stored: %+v", recipes)
	}
}

func TestPutRecipeRejectsDefaultTokenInDefault(t *testing.T) {
	setupTestDB(t)
	body := `{"pipe":["#default"]}`
	rec := doReq(t, newMux(), "PUT", "/api/recipes/default", body)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", rec.Code)
	}
}

func TestDeleteRecipeDefaultRefused(t *testing.T) {
	setupTestDB(t)
	rec := doReq(t, newMux(), "DELETE", "/api/recipes/default", "")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", rec.Code)
	}
}

func TestDeleteRecipeReferencedRefused(t *testing.T) {
	setupTestDB(t)
	if err := withDB(true, func(ctx context.Context, d *DB) error {
		return setRecipe(ctx, d, "x", "", []string{"#minify"}, nil)
	}); err != nil {
		t.Fatal(err)
	}
	if err := withDB(true, func(ctx context.Context, d *DB) error {
		return d.AddFeed(ctx, &Feed{Title: "F", URL: "https://f.example/feed", Recipe: "x"})
	}); err != nil {
		t.Fatal(err)
	}

	rec := doReq(t, newMux(), "DELETE", "/api/recipes/x", "")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400 (referenced)", rec.Code)
	}
}

func TestDeleteRecipe(t *testing.T) {
	setupTestDB(t)
	if err := withDB(true, func(ctx context.Context, d *DB) error {
		return setRecipe(ctx, d, "tmp", "", []string{"#minify"}, nil)
	}); err != nil {
		t.Fatal(err)
	}
	rec := doReq(t, newMux(), "DELETE", "/api/recipes/tmp", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d (%s)", rec.Code, rec.Body)
	}
	// Re-read: the recipe is actually gone from the committed store (not just 200).
	if _, ok := reopenDB(t).Recipes()["tmp"]; ok {
		t.Error(`recipe "tmp" still present after DELETE`)
	}
}
