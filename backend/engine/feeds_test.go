package engine

import (
	"errors"
	"io/fs"
	"os"
	"reflect"
	"strings"
	"testing"
)

// D42: a fresh store's first feed is id 0, and ids are never reused — the
// allocation is the sequence + 1, not the lowest free id.
func TestInsertFeedAllocatesFromZeroAndNeverReuses(t *testing.T) {
	s := openT(t, Options{})
	if id := addFeed(t, s, "https://a.example/0"); id != 0 {
		t.Fatalf("first feed id = %d, want 0", id)
	}
	if id := addFeed(t, s, "https://a.example/1"); id != 1 {
		t.Fatalf("second feed id = %d, want 1", id)
	}
	mustWrite(t, s, func(tx *Tx) error {
		_, err := tx.tx.ExecContext(ctx, `DELETE FROM feeds WHERE id IN (0, 1)`)
		return err
	})
	if id := addFeed(t, s, "https://a.example/2"); id != 2 {
		t.Fatalf("feed id after deleting every feed = %d, want 2 (never reused)", id)
	}
}

// A test fixture's explicit ids, 0 and gaps included (the shape the srr import
// left, spec §6): an explicit id raises the sequence, and one at or below it is
// refused.
func TestInsertFeedExplicitIDs(t *testing.T) {
	s := openT(t, Options{})
	addFeed(t, s, "https://a.example/0", func(f *NewFeed) { f.ID = new(0) })
	addFeed(t, s, "https://a.example/5", func(f *NewFeed) { f.ID = new(5) })
	if id := addFeed(t, s, "https://a.example/next"); id != 6 {
		t.Fatalf("allocation after explicit ids 0 and 5 = %d, want 6", id)
	}
	for _, id := range []int{3, 6} {
		err := s.Write(ctx, func(tx *Tx) error {
			_, err := tx.InsertFeed(ctx, NewFeed{ID: new(id), URL: "https://b.example/"})
			return err
		})
		if err == nil || !strings.Contains(err.Error(), "never reused") {
			t.Errorf("explicit id %d at or below the sequence = %v, want a refusal", id, err)
		}
	}
}

// One INSERT writes config and fetch state, so a seeded ETag or a migrated bg
// persists; every field round-trips.
func TestInsertFeedRoundTripsEveryColumn(t *testing.T) {
	s := openT(t, Options{})
	want := NewFeed{
		URL: "https://a.example/f", Title: "A", Tag: "news", NoTitle: true, ExpireDays: 7,
		Recipe: "r", Ingest: "#feed", Pipe: []string{"#sanitize", "#minify"}, Secrets: []string{"tg"},
		DedupDays: 14, DedupTitle: true, CheckMinutes: 45,
		ETag: `"e1"`, LastModified: "Mon, 02 Jan 2006 15:04:05 GMT",
		Watermark: 1_690_000_000, FetchError: "boom", LastOK: 1_690_000_100, FailStreak: 3, LastNew: 1_690_000_050,
		CreatedAt: 1_700_000_000,
	}
	id := addFeed(t, s, want.URL, func(f *NewFeed) { *f = want })
	got := feedRow(t, s, id)
	if !reflect.DeepEqual(got.FeedConfig, want.FeedConfig) {
		t.Errorf("config = %+v\nwant %+v", got.FeedConfig, want.FeedConfig)
	}
	if !reflect.DeepEqual(got.FetchState, want.FetchState) {
		t.Errorf("fetch state = %+v\nwant %+v", got.FetchState, want.FetchState)
	}
	if got.CreatedAt != want.CreatedAt || got.Total != 0 || got.Unread != 0 || got.Saved != 0 || got.ContentBytes != 0 || got.AssetBytes != 0 {
		t.Errorf("engine columns = %+v, want created_at set and every counter 0", got)
	}
	if st := settingsOf(t, s); st.Gen != 1 {
		t.Errorf("gen after InsertFeed = %d, want 1", st.Gen)
	}
}

// Empty lists are stored as NULL and read back as nil.
func TestEmptyListsAreNull(t *testing.T) {
	s := openT(t, Options{})
	id := addFeed(t, s, "https://a.example/f", func(f *NewFeed) {
		f.Pipe, f.Secrets = []string{}, nil
	})
	mustRead(t, s, func(tx *Tx) error {
		var nulls int
		if err := tx.tx.QueryRowContext(ctx,
			`SELECT (pipe IS NULL) + (secrets IS NULL) FROM feeds WHERE id = ?`, id).Scan(&nulls); err != nil {
			return err
		}
		if nulls != 2 {
			t.Errorf("%d of pipe/secrets are NULL, want 2", nulls)
		}
		return nil
	})
	if f := feedRow(t, s, id); f.Pipe != nil || f.Secrets != nil {
		t.Errorf("read back pipe %v secrets %v, want nil", f.Pipe, f.Secrets)
	}
	// And a patch back to empty clears a stored value.
	mustWrite(t, s, func(tx *Tx) error {
		return tx.UpdateFeed(ctx, id, FeedPatch{Pipe: new([]string{"#x"})})
	})
	mustWrite(t, s, func(tx *Tx) error {
		return tx.UpdateFeed(ctx, id, FeedPatch{Pipe: new([]string{})})
	})
	if f := feedRow(t, s, id); f.Pipe != nil {
		t.Errorf("after clearing: pipe %v, want nil", f.Pipe)
	}
}

// D4: a URL another feed holds is refused with a validation error naming that
// feed — never os.ErrExist, which means "store busy".
func TestInsertAndUpdateRefuseATakenURL(t *testing.T) {
	s := openT(t, Options{})
	a := addFeed(t, s, "https://a.example/f")
	b := addFeed(t, s, "https://b.example/f")
	check := func(what string, err error) {
		t.Helper()
		if err == nil || err.Error() != "a feed with this URL already exists (id 0)" {
			t.Errorf("%s = %v, want D4's error naming id 0", what, err)
		}
		if errors.Is(err, os.ErrExist) {
			t.Errorf("%s wraps os.ErrExist; D4 is a validation error", what)
		}
	}
	check("InsertFeed", s.Write(ctx, func(tx *Tx) error {
		_, err := tx.InsertFeed(ctx, NewFeed{URL: "https://a.example/f"})
		return err
	}))
	check("UpdateFeed url", s.Write(ctx, func(tx *Tx) error {
		return tx.UpdateFeed(ctx, b, FeedPatch{URL: new("https://a.example/f")})
	}))
	// A feed keeping its own URL is no conflict.
	mustWrite(t, s, func(tx *Tx) error { return tx.UpdateFeed(ctx, a, FeedPatch{URL: new("https://a.example/f")}) })
	// An empty URL is refused on both paths.
	if err := s.Write(ctx, func(tx *Tx) error {
		_, err := tx.InsertFeed(ctx, NewFeed{})
		return err
	}); err == nil {
		t.Error("InsertFeed with no URL succeeded")
	}
	if err := s.Write(ctx, func(tx *Tx) error { return tx.UpdateFeed(ctx, a, FeedPatch{URL: new("")}) }); err == nil {
		t.Error("UpdateFeed to an empty URL succeeded")
	}
}

// The UNIQUE violation itself is unreachable through the API (both paths check
// first); its mapping to D4's text is belt and braces, pinned here directly.
func TestURLConflictMapsToTheD4Error(t *testing.T) {
	s := openT(t, Options{})
	addFeed(t, s, "https://a.example/f")
	mustWrite(t, s, func(tx *Tx) error {
		_, err := tx.tx.ExecContext(ctx, `INSERT INTO feeds(id, url) VALUES (9, 'https://a.example/f')`)
		if err == nil {
			t.Fatal("duplicate url inserted")
		}
		if got := tx.mapURLConflict(ctx, err, "https://a.example/f"); got == nil || got.Error() != "a feed with this URL already exists (id 0)" {
			t.Errorf("mapURLConflict = %v", got)
		}
		other := errors.New("unrelated")
		if got := tx.mapURLConflict(ctx, other, "x"); !errors.Is(got, other) {
			t.Errorf("an unrelated error was rewritten: %v", got)
		}
		return nil
	})
}

// Rule (c): UpdateFeed names only the patched columns, so a column another
// write changed after the caller's snapshot survives.
func TestUpdateFeedWritesOnlyThePatchedColumns(t *testing.T) {
	s := openT(t, Options{})
	id := addFeed(t, s, "https://a.example/f", func(f *NewFeed) { f.ETag = `"old"` })
	snapshot := feedRow(t, s, id)
	// A concurrent fetch commit advances the ETag and a counter.
	mustWrite(t, s, func(tx *Tx) error {
		if err := tx.UpdateFeed(ctx, id, FeedPatch{ETag: new(`"new"`)}); err != nil {
			return err
		}
		_, err := tx.tx.ExecContext(ctx, `UPDATE feeds SET total = total + 4 WHERE id = ?`, id)
		return err
	})
	// The caller, working from its pre-commit snapshot, edits only the title.
	if snapshot.ETag != `"old"` || snapshot.Total != 0 {
		t.Fatalf("snapshot = %+v", snapshot)
	}
	mustWrite(t, s, func(tx *Tx) error { return tx.UpdateFeed(ctx, id, FeedPatch{Title: new("Renamed")}) })
	got := feedRow(t, s, id)
	if got.Title != "Renamed" || got.ETag != `"new"` || got.Total != 4 {
		t.Errorf("after the title edit: title %q etag %s total %d; want Renamed, \"new\", 4", got.Title, got.ETag, got.Total)
	}
}

// Patch entries equal to the row write nothing and do not bump gen.
func TestUpdateFeedEqualValuesWriteNothing(t *testing.T) {
	s := openT(t, Options{})
	id := addFeed(t, s, "https://a.example/f", func(f *NewFeed) {
		f.Tag, f.ExpireDays, f.Pipe = "t", 3, []string{"#x"}
	})
	gen := settingsOf(t, s).Gen
	mustWrite(t, s, func(tx *Tx) error {
		var before, after int64
		if err := tx.tx.QueryRowContext(ctx, `SELECT total_changes()`).Scan(&before); err != nil {
			return err
		}
		if err := tx.UpdateFeed(ctx, id, FeedPatch{
			URL: new("https://a.example/f"), Title: new("https://a.example/f"), Tag: new("t"),
			ExpireDays: new(3), Pipe: new([]string{"#x"}), ETag: new(""),
		}); err != nil {
			return err
		}
		if err := tx.tx.QueryRowContext(ctx, `SELECT total_changes()`).Scan(&after); err != nil {
			return err
		}
		if after != before {
			t.Errorf("an all-equal patch changed %d rows", after-before)
		}
		return nil
	})
	if got := settingsOf(t, s).Gen; got != gen {
		t.Errorf("an all-equal patch moved gen %d → %d", gen, got)
	}
}

// Spec §3.4's gen rule: url, title, tag, nt and exp edits bump gen (once per
// transaction); config and fetch-state edits do not.
func TestUpdateFeedGenRule(t *testing.T) {
	s := openT(t, Options{})
	id := addFeed(t, s, "https://a.example/f")
	for _, c := range []struct {
		name string
		p    FeedPatch
		bump bool
	}{
		{"url", FeedPatch{URL: new("https://a.example/g")}, true},
		{"title", FeedPatch{Title: new("T2")}, true},
		{"tag", FeedPatch{Tag: new("tag")}, true},
		{"nt", FeedPatch{NoTitle: new(true)}, true},
		{"exp", FeedPatch{ExpireDays: new(9)}, true},
		{"recipe", FeedPatch{Recipe: new("r")}, false},
		{"ingest", FeedPatch{Ingest: new("cmd")}, false},
		{"pipe", FeedPatch{Pipe: new([]string{"#a"})}, false},
		{"secrets", FeedPatch{Secrets: new([]string{"s"})}, false},
		{"dd", FeedPatch{DedupDays: new(5)}, false},
		{"dt", FeedPatch{DedupTitle: new(true)}, false},
		{"cm", FeedPatch{CheckMinutes: new(45)}, false},
		{"etag", FeedPatch{ETag: new("e")}, false},
		{"last_modified", FeedPatch{LastModified: new("lm")}, false},
		{"wm", FeedPatch{Watermark: new(int64(5))}, false},
		{"ferr", FeedPatch{FetchError: new("x")}, false},
		{"last_ok", FeedPatch{LastOK: new(int64(5))}, false},
		{"fail_streak", FeedPatch{FailStreak: new(2)}, false},
		{"last_new", FeedPatch{LastNew: new(int64(5))}, false},
	} {
		before := settingsOf(t, s).Gen
		mustWrite(t, s, func(tx *Tx) error { return tx.UpdateFeed(ctx, id, c.p) })
		want := before
		if c.bump {
			want++
		}
		if after := settingsOf(t, s).Gen; after != want {
			t.Errorf("%s edit: gen %d → %d, want %d", c.name, before, after, want)
		}
	}
	before := settingsOf(t, s).Gen
	mustWrite(t, s, func(tx *Tx) error {
		if err := tx.UpdateFeed(ctx, id, FeedPatch{Title: new("T3")}); err != nil {
			return err
		}
		return tx.UpdateFeed(ctx, id, FeedPatch{Tag: new("t3")})
	})
	if after := settingsOf(t, s).Gen; after != before+1 {
		t.Errorf("two gen edits in one transaction: gen %d → %d, want +1", before, after)
	}
}

func TestUnknownFeedIsNotExist(t *testing.T) {
	s := openT(t, Options{})
	mustRead(t, s, func(tx *Tx) error {
		if _, err := tx.Feed(ctx, 42); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("Feed(42) = %v, want fs.ErrNotExist", err)
		}
		if _, ok, err := tx.FeedIDByURL(ctx, "https://nope.example/"); ok || err != nil {
			t.Errorf("FeedIDByURL(unknown) = %v, %v", ok, err)
		}
		return nil
	})
	if err := s.Write(ctx, func(tx *Tx) error { return tx.UpdateFeed(ctx, 42, FeedPatch{Title: new("x")}) }); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("UpdateFeed(42) = %v, want fs.ErrNotExist", err)
	}
	id := addFeed(t, s, "https://a.example/f")
	mustRead(t, s, func(tx *Tx) error {
		if got, ok, err := tx.FeedIDByURL(ctx, "https://a.example/f"); got != id || !ok || err != nil {
			t.Errorf("FeedIDByURL = %d, %v, %v; want %d", got, ok, err, id)
		}
		return nil
	})
}

// Feeds lists every feed in id order with its ★ Saved count.
func TestFeedsCarryTheSavedCount(t *testing.T) {
	s := openT(t, Options{})
	a := addFeed(t, s, "https://a.example/f")
	b := addFeed(t, s, "https://b.example/f")
	mustWrite(t, s, func(tx *Tx) error {
		_, err := tx.tx.ExecContext(ctx, `INSERT INTO articles(id, feed_id, fetched_at, saved) VALUES
			(0, ?, 1, 1), (1, ?, 1, NULL), (2, ?, 1, 2), (3, ?, 1, NULL)`, a, a, a, b)
		return err
	})
	mustRead(t, s, func(tx *Tx) error {
		feeds, err := tx.Feeds(ctx)
		if err != nil {
			return err
		}
		if len(feeds) != 2 || feeds[0].ID != a || feeds[1].ID != b {
			t.Fatalf("Feeds = %+v, want ids [%d %d]", feeds, a, b)
		}
		if feeds[0].Saved != 2 || feeds[1].Saved != 0 {
			t.Errorf("saved counts = %d, %d; want 2, 0", feeds[0].Saved, feeds[1].Saved)
		}
		return nil
	})
}

// D76: the write path's feed read skips the saved-count join.
func TestPlanFeedRowSQL(t *testing.T) {
	t.Parallel()
	s := planStore(t)
	runPlanRows(t, s, []planRow{
		{"FeedRow() no saved join", feedRowSQL, []any{1}, wantPlan(`SEARCH f USING INTEGER PRIMARY KEY \(rowid=\?\)`)},
	})
}

// FeedRow is Feed with the ★ Saved count left at 0: every other column is
// equal, and UpdateFeed (which diffs through FeedRow) still writes only the
// named, changed columns of a feed that has saved articles.
func TestFeedRowOmitsTheSavedCount(t *testing.T) {
	s := openT(t, Options{})
	feed := addFeed(t, s, "https://a.example/f")
	r := phase(t, s, 1000, feed, "one", "two", "three")
	mustWrite(t, s, func(tx *Tx) error {
		for _, id := range r.IDs[:2] {
			if _, _, err := tx.SetSaved(ctx, id, true); err != nil {
				return err
			}
		}
		return nil
	})
	var full, row FeedRow
	mustRead(t, s, func(tx *Tx) (err error) {
		if full, err = tx.Feed(ctx, feed); err != nil {
			return err
		}
		row, err = tx.FeedRow(ctx, feed)
		return err
	})
	if full.Saved != 2 {
		t.Fatalf("Feed Saved = %d, want 2", full.Saved)
	}
	if row.Saved != 0 {
		t.Fatalf("FeedRow Saved = %d, want 0", row.Saved)
	}
	row.Saved = full.Saved
	if !reflect.DeepEqual(full, row) {
		t.Fatalf("FeedRow differs from Feed beyond Saved:\n%+v\n%+v", row, full)
	}
	mustRead(t, s, func(tx *Tx) error {
		if _, err := tx.FeedRow(ctx, feed+99); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("FeedRow of an unknown id: %v, want ErrNotExist", err)
		}
		return nil
	})
	title := "renamed"
	mustWrite(t, s, func(tx *Tx) error { return tx.UpdateFeed(ctx, feed, FeedPatch{Title: &title}) })
	mustRead(t, s, func(tx *Tx) error {
		got, err := tx.Feed(ctx, feed)
		if err != nil || got.Title != title || got.Saved != 2 {
			t.Errorf("after UpdateFeed: %+v, %v; want title %q and Saved 2", got, err, title)
		}
		return nil
	})
}

// D156: feeds.sm round-trips through InsertFeed and UpdateFeed.
func TestFeedSummarizeRoundTrip(t *testing.T) {
	s := openT(t, Options{})
	id := addFeed(t, s, "https://a.example/f", func(f *NewFeed) { f.Summarize = true })
	if !feedRow(t, s, id).Summarize {
		t.Fatal("Summarize after InsertFeed = false, want true")
	}
	mustWrite(t, s, func(tx *Tx) error {
		return tx.UpdateFeed(ctx, id, FeedPatch{Summarize: new(false)})
	})
	if feedRow(t, s, id).Summarize {
		t.Error("Summarize after UpdateFeed(false) = true, want false")
	}
}

// D169: the feed card's past-week count is how many of a feed's
// articles were fetched after an instant, strictly, per feed.
func TestFetchedSince(t *testing.T) {
	s := openT(t, Options{})
	a := addFeed(t, s, "https://a.example/f")
	b := addFeed(t, s, "https://b.example/f")
	since := func(feed int, at int64) (n int) {
		mustRead(t, s, func(tx *Tx) (err error) { n, err = tx.FetchedSince(ctx, feed, at); return err })
		return n
	}
	if n := since(a, 0); n != 0 {
		t.Errorf("empty feed: FetchedSince = %d, want 0", n)
	}
	phase(t, s, 100, a, "a0", "a1")
	phase(t, s, 200, b, "b0")
	phase(t, s, 300, a, "a2")
	for _, c := range []struct {
		feed int
		at   int64
		want int
	}{
		{a, 99, 3},
		{a, 100, 1}, // strictly after: the batch stamped 100 is out
		{a, 299, 1},
		{a, 300, 0},
		{b, 100, 1}, // another feed's articles are not counted
		{b, 200, 0},
	} {
		if n := since(c.feed, c.at); n != c.want {
			t.Errorf("FetchedSince(%d, %d) = %d, want %d", c.feed, c.at, n, c.want)
		}
	}
}

// D169: the count is a range of articles_feed_fetched alone, so the
// overview reads no article row however many a feed stores.
func TestPlanFetchedSince(t *testing.T) {
	t.Parallel()
	runPlanRows(t, planStore(t), []planRow{
		{"fetched since", fetchedSinceSQL, []any{1, 1000},
			wantPlan(`SEARCH articles USING COVERING INDEX articles_feed_fetched \(feed_id=\? AND fetched_at>\?\)`)},
	})
}
