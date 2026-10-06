package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"drr/engine"
)

// D6's remedy in the fetch cycle (Task 3b.8): collectExpiryFacts reads the
// due members before the write phase, and commitPhase hands them to the
// expiry, so no due member is read under the write lock.

// damageMember writes garbage into the middle of article id's member, leaving
// its 4-byte trailer intact: a later read of it fails to inflate.
func damageMember(t *testing.T, id int64) {
	t.Helper()
	st, err := openStore(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var p engine.Place
	if err := st.Read(ctx, func(tx *engine.Tx) (err error) { p, _, err = tx.Locate(ctx, id); return err }); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(filepath.Join(st.Dir(), "packs", fmt.Sprintf("%d.gz", p.Pack)), os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteAt([]byte("garbage!"), p.Off+10); err != nil {
		t.Fatal(err)
	}
}

// The facts collected before the phase are what its expiry uses: a member
// damaged after the collection is never read, so its asset key is released
// and swept, where reading it would have kept the key and warned (D41).
func TestCommitPhaseTakesTheExpiryFacts(t *testing.T) {
	db, _, dir := setupTestDB(t)
	f := &Feed{Title: "Old", URL: "http://x/old", ExpireDays: 1}
	seedFeed(t, db, f)
	const key = "assets/aa/00000000000000a1.jpg"
	path := writeAssetFile(t, dir, key)
	now := time.Now().UTC().Unix()
	putArticlesAt(t, now-3*86400, &Item{Feed: f, Title: "stale", Content: `<img src="` + key + `">`})
	res := &fetchResults{stamp: now}
	if res.expiry = collectExpiryFacts(ctx, now); res.expiry.Len() != 1 {
		t.Fatalf("collected %d facts, want the one due article", res.expiry.Len())
	}
	damageMember(t, 0)
	logs := captureLogs(t)
	commitIn(t, res)
	if n := articleTotal(t); n != 0 {
		t.Fatalf("%d articles left, want the stale one expired", n)
	}
	if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the expired article's asset: %v, want it released and swept", err)
	}
	if strings.Contains(logs.String(), "unreadable") {
		t.Errorf("the phase read the member its fact covered:\n%s", logs)
	}
}

// A collection that fails costs only its speed: a warning, no facts, and the
// phase reads the due members itself.
func TestCollectExpiryFactsFailureCostsOnlySpeed(t *testing.T) {
	db, _, _ := setupTestDB(t)
	f := &Feed{Title: "Old", URL: "http://x/old", ExpireDays: 1}
	seedFeed(t, db, f)
	now := time.Now().UTC().Unix()
	putArticlesAt(t, now-3*86400, &Item{Feed: f, Title: "stale", Content: "c"})
	logs := captureLogs(t)
	gone, cancel := context.WithCancel(ctx)
	cancel()
	res := &fetchResults{stamp: now, expiry: collectExpiryFacts(gone, now)}
	if res.expiry.Len() != 0 || !strings.Contains(logs.String(), "expiry facts not collected") {
		t.Fatalf("a failed collection = %d facts, logs %q; want none and a warning", res.expiry.Len(), logs)
	}
	commitIn(t, res)
	if n := articleTotal(t); n != 0 {
		t.Errorf("%d articles left, want the stale one expired without facts", n)
	}
	assertStoreClean(t)
}
