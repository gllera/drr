package main

import (
	"context"
	"fmt"
	"testing"
	"time"

	"drr/doctor"
	"drr/engine"
)

// putTitled stores one article with an explicit title (D173).
func putTitled(t *testing.T, f *Feed, key int, title string) {
	t.Helper()
	putArticles(t, &Item{Feed: f, Title: title, Content: bodyOf(key, 300, ""),
		Link: fmt.Sprintf("https://example.com/d%d", key)})
}

func setCfgCheckpoint(t *testing.T, f *Feed) {
	t.Helper()
	if err := withDB(true, func(ctx context.Context, db *DB) error {
		last, err := db.Tx().LastID(ctx)
		if err != nil {
			return err
		}
		_, _, err = db.Tx().SetCheckpoint(ctx, cfgCheckpointName(f.id), last, time.Now().Unix())
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func hasCheck(fs []doctor.Finding, name string) bool {
	for _, f := range fs {
		if f.Check == name {
			return true
		}
	}
	return false
}

// D173: duplicates count only pairs both newer than the cfg checkpoint.
func TestContentFindingsDuplicatesAboveCheckpoint(t *testing.T) {
	db, _ := setupTestDB(t)
	f := &Feed{Title: "A", URL: "http://x/a", Summarize: true}
	seedFeed(t, db, f)
	putSample(t, f, 0, 4, 300, "")
	setCfgCheckpoint(t, f)
	putTitled(t, f, 50, "Same headline again")
	putTitled(t, f, 51, "same  HEADLINE again")
	putTitled(t, f, 52, "other one")
	fc := contentOf(t, f)
	if !hasCheck(fc.Findings, "duplicates") {
		t.Fatalf("findings = %v, want duplicates", checkNames(fc.Findings))
	}
}

func TestContentFindingsDuplicatesStraddlingCheckpoint(t *testing.T) {
	db, _ := setupTestDB(t)
	f := &Feed{Title: "A", URL: "http://x/a", Summarize: true}
	seedFeed(t, db, f)
	putSample(t, f, 0, 3, 300, "")
	putTitled(t, f, 50, "Same headline again")
	setCfgCheckpoint(t, f)
	putTitled(t, f, 51, "Same headline again")
	putSample(t, f, 60, 3, 300, "")
	fc := contentOf(t, f)
	if hasCheck(fc.Findings, "duplicates") {
		t.Fatalf("findings = %v, want no duplicates for a pair straddling the checkpoint", checkNames(fc.Findings))
	}
}

func TestContentFindingsDuplicatesNoCheckpoint(t *testing.T) {
	db, _ := setupTestDB(t)
	f := &Feed{Title: "A", URL: "http://x/a", Summarize: true}
	seedFeed(t, db, f)
	putSample(t, f, 0, 3, 300, "")
	putTitled(t, f, 50, "Same headline again")
	putTitled(t, f, 51, "Same headline again")
	fc := contentOf(t, f)
	if !hasCheck(fc.Findings, "duplicates") {
		t.Fatalf("findings = %v, want duplicates", checkNames(fc.Findings))
	}
}

// A feed waiting after a config change is listed though healthy (spec §4).
func TestFeedHealthContentListsWaitingFeed(t *testing.T) {
	db, _ := setupTestDB(t)
	f := &Feed{Title: "A", URL: "http://x/a", Summarize: true}
	seedFeed(t, db, f)
	putSample(t, f, 0, 5, 300, "")
	setCfgCheckpoint(t, f)
	putSample(t, f, 10, 1, 300, "")
	now := time.Now().Unix()
	if err := withDB(true, func(ctx context.Context, db *DB) error {
		return db.tx.UpdateFeed(ctx, 0, engine.FeedPatch{LastOK: &now})
	}); err != nil {
		t.Fatal(err)
	}
	out, err := feedHealth(ctx, feedHealthIn{Content: true}, now)
	if err != nil || len(out.Feeds) != 1 || out.Feeds[0].ContentWaitingSince == 0 || len(out.Feeds[0].Content) != 0 {
		t.Fatalf("out = %+v, %v; want the waiting feed listed without findings", out.Feeds, err)
	}
	if out, err = feedHealth(ctx, feedHealthIn{}, now); err != nil || len(out.Feeds) != 0 {
		t.Fatalf("without content: %+v, %v", out.Feeds, err)
	}
}
