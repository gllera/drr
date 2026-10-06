package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

// A stamped article survives a real PutArticles → data pack → parseDataPack
// round trip with Lang intact (the member encoding's half of the lang contract
// is engine.TestArticleDataLangPacked).
func TestPutArticlesLangRoundTrip(t *testing.T) {
	db, c, dir := setupTestDB(t)
	f := &Feed{Title: "F", URL: "https://e.example/f"}
	if err := db.AddFeed(f); err != nil {
		t.Fatalf("AddFeed: %v", err)
	}
	if _, err := db.PutArticles(ctx, []*Item{
		{Feed: f, Title: "T", Content: "c", Link: "l", Published: 1000, Lang: "es"},
	}); err != nil {
		t.Fatalf("PutArticles: %v", err)
	}
	if err := db.Commit(ctx); err != nil {
		t.Fatalf("Commit: %v", err)
	}

	raw, err := os.ReadFile(filepath.Join(dir, tailK(c, dataSeries)))
	if err != nil {
		t.Fatalf("read data pack: %v", err)
	}
	plain, err := gunzip(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("gunzip: %v", err)
	}
	arts, err := parseDataPack(plain)
	if err != nil {
		t.Fatalf("parseDataPack: %v", err)
	}
	if len(arts) != 1 {
		t.Fatalf("got %d articles, want 1", len(arts))
	}
	if arts[0].Title != "T" || arts[0].Content != "c" {
		t.Errorf("read back %+v, want the article intact", arts[0])
	}
	if arts[0].Lang != "es" {
		t.Errorf("read-back Lang = %q, want \"es\"", arts[0].Lang)
	}
}
