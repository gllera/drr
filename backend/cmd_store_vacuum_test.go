package main

import (
	"context"
	"fmt"
	"math"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"drr/engine"
)

// noisyText is n bytes of lowercase words from r: a body gzip cannot shrink
// to nothing, so each article takes real pages.
func noisyText(r *rand.Rand, n int) string {
	b := make([]byte, n)
	for i := range b {
		if r.IntN(7) == 0 {
			b[i] = ' '
		} else {
			b[i] = byte('a' + r.IntN(26))
		}
	}
	return string(b)
}

// pageCount is drr.db's page count as a fresh connection sees it: the last
// committed state, WAL included.
func pageCount(t *testing.T) (int64, error) {
	t.Helper()
	other, conn := lockConn(t)
	defer other.Close()
	defer conn.Close()
	var n int64
	err := conn.QueryRowContext(ctx, `PRAGMA page_count`).Scan(&n)
	return n, err
}

// Review Focus 4: after a deletion of 5,000 articles, store vacuum gives the
// pages back to the filesystem. The sizes it prints are os.Stat's, before and
// after, and the file shrank; the store checks clean. A read transaction
// open from before the VACUUM until the VACUUM has committed (a reader of
// `drr serve`'s) keeps reading its snapshot, a body included, and finishes;
// the checkpoint that shrinks the file waits for it rather than failing.
func TestStoreVacuumShrinksAfterADeletion(t *testing.T) {
	db, _ := setupTestDB(t)
	big := &Feed{Title: "big", URL: "https://big.example/feed"}
	keep := &Feed{Title: "keep", URL: "https://keep.example/feed"}
	seedFeed(t, db, big)
	seedFeed(t, db, keep)
	pool := noisyText(rand.New(rand.NewPCG(1, 2)), 1<<16) //nolint:gosec // G404: a fixed seed, filler text
	body := func(i int) string { o := i * 4099 % (len(pool) - 1500); return "<p>" + pool[o:o+1500] + "</p>" }
	var items []*Item
	for i := range 5000 {
		items = append(items, &Item{Feed: big, Title: fmt.Sprintf("big %d", i), Content: body(i)})
	}
	for i := range 100 {
		items = append(items, &Item{Feed: keep, Title: fmt.Sprintf("keep %d", i), Content: body(5000 + i)})
	}
	putArticles(t, items...)
	if err := db.RemoveFeed(ctx, big.id); err != nil {
		t.Fatal(err)
	}
	if n := articleTotal(t); n != 100 {
		t.Fatalf("%d articles after the deletion, want 100", n)
	}
	path := filepath.Join(globals.Store, "drr.db")
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	pages, err := pageCount(t)
	if err != nil {
		t.Fatal(err)
	}

	st, err := openStore(ctx)
	if err != nil {
		t.Fatal(err)
	}
	type snapshot struct {
		ids  []int64
		body []byte
	}
	read := func(tx *engine.Tx) (s snapshot, err error) {
		page, err := tx.ListArticles(ctx, engine.ArticleQuery{Limit: math.MaxInt})
		if err != nil {
			return s, err
		}
		for _, a := range page.Articles {
			s.ids = append(s.ids, a.ID)
		}
		s.body, _, err = tx.Body(ctx, s.ids[0])
		return s, err
	}
	opened, release := make(chan struct{}), make(chan struct{})
	var first, second snapshot
	readerDone := make(chan error, 1)
	go func() {
		readerDone <- st.Read(context.Background(), func(tx *engine.Tx) (err error) {
			first, err = read(tx)
			close(opened)
			if err != nil {
				return err
			}
			<-release
			second, err = read(tx)
			return err
		})
	}()
	<-opened

	out := captureCmdStdout(t)
	vacDone := make(chan error, 1)
	go func() { vacDone <- (&StoreVacuumCmd{}).Run() }()
	// Release the reader once the VACUUM has committed: a fresh connection
	// sees the rebuilt, smaller file. The checkpoint after it waits for the
	// reader's older snapshot, so the command cannot finish first.
	var vacErr error
	finished := false
	for !finished {
		if n, err := pageCount(t); err == nil && n < pages {
			break
		}
		select {
		case vacErr = <-vacDone:
			finished = true
		case <-time.After(time.Millisecond):
		}
	}
	close(release)
	if err := <-readerDone; err != nil {
		t.Fatalf("the reader open across the vacuum: %v", err)
	}
	if !finished {
		vacErr = <-vacDone
	}
	if vacErr != nil {
		t.Fatalf("store vacuum: %v", vacErr)
	}
	if len(first.ids) != 100 || !slices.Equal(first.ids, second.ids) || len(first.body) == 0 || string(first.body) != string(second.body) {
		t.Errorf("the reader's snapshot moved: %d ids then %d, body %d bytes then %d", len(first.ids), len(second.ids), len(first.body), len(second.body))
	}

	after, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if want := fmt.Sprintf("drr.db: %d → %d bytes\n", before.Size(), after.Size()); out.String() != want {
		t.Errorf("store vacuum printed %q, want os.Stat's sizes %q", out, want)
	}
	if after.Size() >= before.Size()/4 {
		t.Errorf("drr.db %d → %d bytes: the 5,000 deleted articles' pages were not given back", before.Size(), after.Size())
	}
	if n := articleTotal(t); n != 100 {
		t.Errorf("%d articles after the vacuum, want 100", n)
	}
	out.Reset()
	if err := (&StoreCheckCmd{}).Run(); err != nil || !strings.Contains(out.String(), "store check: ok (0 warnings)") {
		t.Errorf("store check after the vacuum: %v\n%s", err, out)
	}
}
