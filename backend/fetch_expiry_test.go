package main

import (
	"errors"
	"io/fs"
	"os"
	"strings"
	"testing"
	"time"
)

// Expiry runs inside the write phase (spec §3.5): commitPhase expires the due
// article, its asset key is released by SQL and the phase's one sweep unlinks
// the file. No body is read on the way (D74, the storage-collapse spec §2.2),
// so a due article whose body no longer inflates expires the same, with no
// warning.
func TestCommitPhaseExpiresTheDueArticles(t *testing.T) {
	db, dir := setupTestDB(t)
	f := &Feed{Title: "Old", URL: "http://x/old", ExpireDays: 1}
	seedFeed(t, db, f)
	const key = "assets/aa/00000000000000a1.jpg"
	path := writeAssetFile(t, dir, key)
	now := time.Now().UTC().Unix()
	putArticlesAt(t, now-3*86400, &Item{Feed: f, Title: "stale", Content: `<img src="` + key + `">`})
	storeSQL(t, `UPDATE articles SET body = x'00' WHERE id = 0`)
	logs := captureLogs(t)
	commitIn(t, &fetchResults{stamp: now})
	if n := articleTotal(t); n != 0 {
		t.Fatalf("%d articles left, want the stale one expired", n)
	}
	if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the expired article's asset: %v, want it released and swept", err)
	}
	if strings.Contains(logs.String(), "level=WARN") || strings.Contains(logs.String(), "level=ERROR") {
		t.Errorf("the phase warned about the article it expired:\n%s", logs)
	}
	assertStoreClean(t)
}
