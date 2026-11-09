package engine

import (
	"maps"
	"slices"
	"testing"
)

func mark(t *testing.T, s *Store, read bool, ids ...int64) MarkResult {
	t.Helper()
	var r MarkResult
	mustWrite(t, s, func(tx *Tx) (err error) { r, err = tx.MarkRead(ctx, ids, read); return err })
	return r
}

// hitsMirrorBroken counts the hits that break spec §3.4's mirror:
// watch_hits.read must equal its article's read flag.
func hitsMirrorBroken(t *testing.T, s *Store) int64 {
	t.Helper()
	return queryInt(t, s, `SELECT count(*) FROM watch_hits h JOIN articles a ON a.id = h.article_id WHERE h.read <> a.read`)
}

// catHitsMirrorBroken counts the category hits whose read flag differs from
// their article's (D136: a category hit mirrors it as a watch hit
// does).
func catHitsMirrorBroken(t *testing.T, s *Store) int64 {
	t.Helper()
	return queryInt(t, s, `SELECT count(*) FROM category_hits h JOIN articles a ON a.id = h.article_id WHERE h.read <> a.read`)
}

// A mark mirrors an article's category hits as it mirrors its watch hits
// (D136): the branch it was sorted into, the ancestors rolled up
// with it and the sentinel move unread by one per flipped article, and
// Categories carries the branches the named ids hit (D64's rule for rules),
// flipped or not.
func TestMarkReadMirrorsCategoryHits(t *testing.T) {
	s, feed := sortStore(t, 3)
	offers := addCat(t, s, TopLevel, "offers")
	clothes := addCat(t, s, offers, "clothes")
	shoes := addCat(t, s, clothes, "shoes")
	spain := addCat(t, s, TopLevel, "spain")
	applySorts(t, s, treeVersion(t, s),
		SortVerdict{ID: 0, Categories: []int64{shoes}}, SortVerdict{ID: 1, Categories: []int64{shoes}}, SortVerdict{ID: 2})
	branches := []int64{shoes, clothes, offers}
	counts := func(want [2]int64, ids ...int64) {
		t.Helper()
		for _, c := range ids {
			if got := catCount(t, s, c); got != want {
				t.Errorf("category %d total/unread = %v, want %v", c, got, want)
			}
		}
	}

	got := mark(t, s, true, 0)
	if want := map[int64]int64{shoes: 1, clothes: 1, offers: 1}; !maps.Equal(got.Categories, want) {
		t.Errorf("mark read: Categories = %v, want %v", got.Categories, want)
	}
	counts([2]int64{2, 1}, branches...)
	counts([2]int64{0, 0}, spain)
	if h, want := catHits(t, s, 0), map[int64]bool{shoes: true, clothes: true, offers: true}; !maps.Equal(h, want) {
		t.Errorf("article 0's hits = %v, want %v", h, want)
	}

	back := mark(t, s, false, 0)
	if want := map[int64]int64{shoes: 2, clothes: 2, offers: 2}; !maps.Equal(back.Categories, want) {
		t.Errorf("mark unread: Categories = %v, want %v", back.Categories, want)
	}
	counts([2]int64{2, 2}, branches...)

	none := mark(t, s, true, 2)
	if want := map[int64]int64{NoCategory: 0}; !maps.Equal(none.Categories, want) {
		t.Errorf("sentinel mark: Categories = %v, want %v", none.Categories, want)
	}
	counts([2]int64{1, 0}, NoCategory)
	if h := catHits(t, s, 2); !maps.Equal(h, map[int64]bool{NoCategory: true}) {
		t.Errorf("article 2's hits = %v, want the sentinel's, read", h)
	}

	// D64: an already-read id still reports its branches; an unknown id and
	// an unsorted article report none.
	unsorted := phase(t, s, 2000, feed, "loose").IDs[0]
	again := mark(t, s, true, 2, 999, unsorted)
	if !slices.Equal(again.Changed, []int64{unsorted}) || !maps.Equal(again.Categories, map[int64]int64{NoCategory: 0}) {
		t.Errorf("second mark = %+v, want only the unsorted article changed and the sentinel's count", again)
	}
	if got := mark(t, s, true, unsorted); got.Categories == nil || len(got.Categories) != 0 {
		t.Errorf("an unsorted article's mark: Categories = %#v, want an empty map", got.Categories)
	}
	if n := catHitsMirrorBroken(t, s); n != 0 {
		t.Errorf("%d category hits disagree with their article's read flag", n)
	}
	requireRecount(t, s, "end")
}

// D189: a mark moves the article's tier bucket with unread, on its
// feed, on each rule it hits and on each branch it is sorted into, and
// marking it unread again moves them back.
func TestMarkReadMovesTierBuckets(t *testing.T) {
	s := openT(t, Options{})
	feed := addFeed(t, s, "https://a.example/f")
	setRule(t, s, "x", "title=/x/", 1)
	ids := appendTiered(t, s, 1000, feed, tiered{"x scored", tierOf(TierRead)}, tiered{"x unscored", nil})
	news := addCat(t, s, TopLevel, "news")
	applySorts(t, s, treeVersion(t, s),
		SortVerdict{ID: ids[0], Categories: []int64{news}}, SortVerdict{ID: ids[1], Categories: []int64{news}})
	buckets := func(when string, want Buckets, unread int64) {
		t.Helper()
		for _, row := range []struct {
			table string
			key   any
		}{{"feeds", feed}, {"watch_rules", "x"}, {"categories", news}} {
			if ut, n := utOf(t, s, row.table, row.key); ut != want || n != unread {
				t.Errorf("%s: %s ut = %v, unread %d; want %v, %d", when, row.table, ut, n, want, unread)
			}
		}
	}
	buckets("before", Buckets{1, 0, 0, 1, 0}, 2)
	mark(t, s, true, ids[0])
	buckets("read", Buckets{1, 0, 0, 0, 0}, 1)
	mark(t, s, false, ids[0])
	buckets("unread again", Buckets{1, 0, 0, 1, 0}, 2)
	requireRecount(t, s, "end")
}

// D189: a category lane mark moves each flipped article's bucket
// on the branches it hits: the branch's buckets go to zeros while No
// category's, which holds another article, stay as they were; the feed keeps
// that article's alone, and the state carries both rows' buckets.
func TestMarkLaneMovesBucketsByHit(t *testing.T) {
	s := openT(t, Options{})
	feed := addFeed(t, s, "https://a.example/f")
	ids := appendTiered(t, s, 1000, feed,
		tiered{"must", tierOf(TierMust)}, tiered{"unscored", nil}, tiered{"maybe", tierOf(TierMaybe)})
	news := addCat(t, s, TopLevel, "news")
	applySorts(t, s, treeVersion(t, s),
		SortVerdict{ID: ids[0], Categories: []int64{news}}, SortVerdict{ID: ids[1], Categories: []int64{news}},
		SortVerdict{ID: ids[2]})
	sentinel := Buckets{0, 0, 1, 0, 0}
	if ut, n := utOf(t, s, "categories", news); ut != (Buckets{1, 0, 0, 0, 1}) || n != 2 {
		t.Fatalf("premise: news ut = %v, unread %d; want [1 0 0 0 1], 2", ut, n)
	}
	if ut, n := utOf(t, s, "categories", NoCategory); ut != sentinel || n != 1 {
		t.Fatalf("premise: No category ut = %v, unread %d; want %v, 1", ut, n, sentinel)
	}
	markLane(t, s, Lane{Kind: LaneCategory, Category: news}, ids[2])
	if ut, n := utOf(t, s, "categories", news); ut != (Buckets{}) || n != 0 {
		t.Errorf("news ut = %v, unread %d; want zeros", ut, n)
	}
	if ut, n := utOf(t, s, "categories", NoCategory); ut != sentinel || n != 1 {
		t.Errorf("No category ut = %v, unread %d; want %v, 1 (untouched)", ut, n, sentinel)
	}
	if ut, n := utOf(t, s, "feeds", feed); ut != sentinel || n != 1 {
		t.Errorf("feed ut = %v, unread %d; want %v, 1", ut, n, sentinel)
	}
	st := stateOf(t, s)
	if len(st.Categories) != 1 || st.Categories[0].UT != (Buckets{}) || st.Uncategorized.UT != sentinel {
		t.Errorf("state: categories %+v, No category ut %v; want news at zeros, No category %v",
			st.Categories, st.Uncategorized.UT, sentinel)
	}
	requireRecount(t, s, "end")
}

// A branch whose deletion has begun (gone = 1, its hits not yet released) is
// no branch of the tree: a mark still mirrors its hits and moves its counter,
// so the counters stay exact, but no mark reports it (D136).
func TestMarkCountsLeaveOutAGoneBranch(t *testing.T) {
	s, _ := sortStore(t, 2)
	offers := addCat(t, s, TopLevel, "offers")
	shoes := addCat(t, s, offers, "shoes")
	applySorts(t, s, treeVersion(t, s), SortVerdict{ID: 0, Categories: []int64{shoes}}, SortVerdict{ID: 1, Categories: []int64{shoes}})
	exec(t, s, `UPDATE categories SET gone = 1 WHERE id = ?`, shoes)
	if got := mark(t, s, true, 0); !maps.Equal(got.Categories, map[int64]int64{offers: 1}) {
		t.Errorf("mark by id: Categories = %v, want offers alone", got.Categories)
	}
	if got := markLane(t, s, Lane{Kind: LaneAll}, 1); !maps.Equal(got.Categories, map[int64]int64{offers: 0, NoCategory: 0}) {
		t.Errorf("lane mark: Categories = %v, want offers and the sentinel", got.Categories)
	}
	if got := catCount(t, s, shoes); got != [2]int64{2, 0} {
		t.Errorf("gone shoes = %v, want [2 0]: its hits are still mirrored", got)
	}
	requireRecount(t, s, "end")
}

// A mark flips only rows whose flag differs, mirrors their hits in the same
// transaction, moves the touched feeds' and rules' unread counters and
// returns them with this transaction's rgen.
func TestMarkReadFlipsOnlyChangedRows(t *testing.T) {
	s := openT(t, Options{})
	a := addFeed(t, s, "https://a.example/a")
	b := addFeed(t, s, "https://a.example/b")
	setRule(t, s, "x", "title=/x/", 1)
	ra := phase(t, s, 1000, a, "x0", "x1", "plain")
	rb := phase(t, s, 1000, b, "x2")

	got := mark(t, s, true, ra.IDs[0], ra.IDs[1], rb.IDs[0])
	if !slices.Equal(got.Changed, []int64{ra.IDs[0], ra.IDs[1], rb.IDs[0]}) {
		t.Errorf("Changed = %v", got.Changed)
	}
	if !maps.Equal(got.Unread, map[int]int64{a: 1, b: 0}) || !maps.Equal(got.Watch, map[string]int64{"x": 0}) {
		t.Errorf("Unread = %v Watch = %v; want {a:1 b:0} {x:0}", got.Unread, got.Watch)
	}
	if got.RGen != 1 {
		t.Errorf("RGen = %d, want 1", got.RGen)
	}
	// D64: the counts cover every named id with a row, flipped or not, so
	// the already-read x1 still reports its rule.
	again := mark(t, s, true, ra.IDs[1], ra.IDs[2])
	if !slices.Equal(again.Changed, []int64{ra.IDs[2]}) || !maps.Equal(again.Unread, map[int]int64{a: 0}) ||
		!maps.Equal(again.Watch, map[string]int64{"x": 0}) {
		t.Errorf("second mark = %+v, want only the plain article changed, counts {a: 0} {x: 0}", again)
	}
	back := mark(t, s, false, ra.IDs[0])
	if !slices.Equal(back.Changed, []int64{ra.IDs[0]}) || back.Unread[a] != 1 || back.Watch["x"] != 1 || back.RGen != 3 {
		t.Errorf("mark unread = %+v, want a: 1, x: 1, rgen 3", back)
	}
	if n := hitsMirrorBroken(t, s); n != 0 {
		t.Errorf("%d hits disagree with their article's read flag", n)
	}
	if f := feedRow(t, s, a); f.Unread != 1 {
		t.Errorf("a's unread = %d, want 1", f.Unread)
	}
	if r, _ := watchRule(t, s, "x"); r.Unread != 1 || r.Total != 3 {
		t.Errorf("x = %+v, want 3 total, 1 unread", r)
	}
	if st := settingsOf(t, s); st.RGen != 3 {
		t.Errorf("settings rgen = %d, want 3", st.RGen)
	}
}

// D52: a mark that changes nothing still bumps rgen. D64: naming an
// already-read id still reports its feed's count.
func TestMarkReadThatChangesNothingBumpsRGen(t *testing.T) {
	s := openT(t, Options{})
	feed := addFeed(t, s, "https://a.example/f")
	r := phase(t, s, 1000, feed, "a")
	mark(t, s, true, r.IDs[0])
	for i, c := range []struct {
		ids    []int64
		unread map[int]int64
	}{{nil, map[int]int64{}}, {[]int64{r.IDs[0]}, map[int]int64{feed: 0}}} {
		got := mark(t, s, true, c.ids...)
		if len(got.Changed) != 0 || !maps.Equal(got.Unread, c.unread) || got.RGen != int64(i+2) {
			t.Errorf("no-op mark %d = %+v, want nothing changed, counts %v and rgen %d", i, got, c.unread, i+2)
		}
	}
}

// Spec §4.1 (POST /api/read's changed and unread): one request naming an id
// twice, an unknown id and id 0 counts each existing row once and ignores the
// unknown one.
func TestMarkReadDuplicateUnknownAndZeroIDs(t *testing.T) {
	s := openT(t, Options{})
	feed := addFeed(t, s, "https://a.example/f")
	r := phase(t, s, 1000, feed, "zero", "one")
	if r.IDs[0] != 0 {
		t.Fatalf("premise: the first article is id %d, want 0", r.IDs[0])
	}
	got := mark(t, s, true, 0, 0, 999, 0, 1, 1)
	if !slices.Equal(got.Changed, []int64{0, 1}) || got.Unread[feed] != 0 {
		t.Errorf("mark = %+v, want Changed [0 1] and unread 0", got)
	}
	if f := feedRow(t, s, feed); f.Unread != 0 || f.Total != 2 {
		t.Errorf("feed = %d unread / %d total, want 0 / 2 (no double count)", f.Unread, f.Total)
	}
}

func TestSetSaved(t *testing.T) {
	s := openT(t, Options{})
	feed := addFeed(t, s, "https://a.example/f")
	r := phase(t, s, 1000, feed, "zero", "one", "two")
	saved := func() map[int64]int64 {
		out := map[int64]int64{}
		for _, row := range articleRows(t, s) {
			if row.Saved.Valid {
				out[row.ID] = row.Saved.Int64
			}
		}
		return out
	}
	set := func(id int64, on bool) (bool, int64) {
		var found bool
		var rgen int64
		mustWrite(t, s, func(tx *Tx) (err error) { found, rgen, err = tx.SetSaved(ctx, id, on); return err })
		return found, rgen
	}
	if found, rgen := set(r.IDs[2], true); !found || rgen != 1 {
		t.Errorf("save = %v, rgen %d", found, rgen)
	}
	set(r.IDs[0], true) // id 0 is an ordinary id
	if got := saved(); !maps.Equal(got, map[int64]int64{r.IDs[2]: 1, r.IDs[0]: 2}) {
		t.Errorf("saved = %v, want queue order 1, 2", got)
	}
	set(r.IDs[2], true) // re-save keeps its place
	if got := saved(); got[r.IDs[2]] != 1 {
		t.Errorf("a re-save moved the article to %d", got[r.IDs[2]])
	}
	set(r.IDs[2], false)
	set(r.IDs[1], false) // unsaving an unsaved article is a no-op
	set(r.IDs[2], true)  // back at the end: max + 1
	if got := saved(); !maps.Equal(got, map[int64]int64{r.IDs[0]: 2, r.IDs[2]: 3}) {
		t.Errorf("saved = %v, want {0: 2, 2: 3}", got)
	}
	if found, rgen := set(42, true); found || rgen != 7 {
		t.Errorf("save of an unknown id = found %v, rgen %d; want false, 7 (rgen still moves)", found, rgen)
	}
	if f := feedRow(t, s, feed); f.Saved != 2 {
		t.Errorf("feed saved count = %d, want 2", f.Saved)
	}
}

func TestReadStateMutatorsOnAReadTxFail(t *testing.T) {
	s := openT(t, Options{})
	mustRead(t, s, func(tx *Tx) error {
		if _, err := tx.MarkRead(ctx, []int64{0}, true); err == nil {
			t.Error("MarkRead on a read Tx succeeded")
		}
		if _, _, err := tx.SetSaved(ctx, 0, true); err == nil {
			t.Error("SetSaved on a read Tx succeeded")
		}
		if _, err := tx.MarkLane(ctx, Lane{Kind: LaneAll}, 0, 0); err == nil {
			t.Error("MarkLane on a read Tx succeeded")
		}
		if _, err := tx.Expire(ctx, 0, 1); err == nil {
			t.Error("Expire on a read Tx succeeded")
		}
		if _, err := tx.DeleteFeedBatch(ctx, 0, ExpireBudget); err == nil {
			t.Error("DeleteFeedBatch on a read Tx succeeded")
		}
		return nil
	})
}

// The engine-level form of spec §8's "a mark committed between the snapshot
// and the write transaction leaves counters equal to a recount": the fan-out's
// read scope copies a feed's state; then a mark (of a row the next expiry
// deletes, and of one it would delete but for the save) and a save commit;
// then a write transaction appends and expires. Expiry's deltas come from its
// DELETE … RETURNING, so the deleted read row costs no unread.
func TestMarkBetweenSnapshotAndWritePhase(t *testing.T) {
	s := openT(t, Options{})
	feed := addFeed(t, s, "https://a.example/f", func(f *NewFeed) { f.ExpireDays = 1 })
	setRule(t, s, "all", "title=/./", 1)
	old := phase(t, s, 1000, feed, "old one", "old two", "old three")
	var snap FeedRow
	mustRead(t, s, func(tx *Tx) (err error) { snap, err = tx.Feed(ctx, feed); return err })
	mustWrite(t, s, func(tx *Tx) error {
		if _, err := tx.MarkRead(ctx, old.IDs[1:], true); err != nil {
			return err
		}
		_, _, err := tx.SetSaved(ctx, old.IDs[2], true)
		return err
	})
	if snap.Unread != 3 {
		t.Fatalf("premise: the snapshot predates the mark (unread %d)", snap.Unread)
	}
	stamp := 1000 + 2*day
	fresh := prepT(t, ArticleData{FeedID: feed, FetchedAt: stamp, Title: "new"})
	mustWrite(t, s, func(tx *Tx) error {
		res, err := tx.Append(ctx, stamp, []*Prepared{fresh}, nil)
		if err != nil {
			return err
		}
		_, err = tx.Expire(ctx, res.Stamp, 3)
		return err
	})
	requireClean(t, s)
	f := feedRow(t, s, feed)
	if f.Total != 2 || f.Unread != 1 {
		t.Errorf("feed = %d total / %d unread, want 2 / 1 (the saved, read old article and the new one)", f.Total, f.Unread)
	}
	if got := ids(t, s); len(got) != 2 || got[0] != old.IDs[2] {
		t.Errorf("ids = %v, want the saved article to survive expiry", got)
	}
}

// D189: a lane mark under a threshold marks only what the lane
// shows, on every ordered lane kind: the read and must articles flip, up to
// upto; the unscored, skip and maybe ones stay unread, so the feed's, the
// rule's and the branch's counters move only in the read and must buckets.
func TestMarkLaneTierLeavesHidden(t *testing.T) {
	for i := range 5 {
		s, ids, lanes := tierStore(t)
		l := lanes[i]
		markTier := func(upto int64) MarkResult {
			t.Helper()
			var r MarkResult
			mustWrite(t, s, func(tx *Tx) (err error) { r, err = tx.MarkLane(ctx, l, upto, TierRead); return err })
			return r
		}
		if got := markTier(ids[3]); !slices.Equal(got.Changed, []int64{ids[3]}) {
			t.Errorf("%s up to 3, tier read: Changed %v, want [%d]", l, got.Changed, ids[3])
		}
		got := markTier(ids[5])
		if !slices.Equal(got.Changed, []int64{ids[4]}) {
			t.Errorf("%s up to 5, tier read: Changed %v, want [%d]", l, got.Changed, ids[4])
		}
		var unread []int64
		for _, r := range articleRows(t, s) {
			if !r.Read {
				unread = append(unread, r.ID)
			}
		}
		if want := []int64{ids[0], ids[1], ids[2], ids[5]}; !slices.Equal(unread, want) {
			t.Errorf("%s: unread %v, want %v (the hidden ones)", l, unread, want)
		}
		feed, news := lanes[1].Feed, lanes[4].Category
		for _, row := range []struct {
			table string
			key   any
		}{{"feeds", feed}, {"watch_rules", "kiwi"}, {"categories", news}} {
			if ut, n := utOf(t, s, row.table, row.key); ut != (Buckets{2, 1, 1, 0, 0}) || n != 4 {
				t.Errorf("%s: %s ut = %v, unread %d; want [2 1 1 0 0], 4", l, row.table, ut, n)
			}
		}
		if got.Unread[feed] != 4 || got.Watch["kiwi"] != 4 || got.Categories[news] != 4 {
			t.Errorf("%s: counts %v %v %v, want 4 for the feed, the rule and the branch", l, got.Unread, got.Watch, got.Categories)
		}
		requireRecount(t, s, l.String())
	}
}
