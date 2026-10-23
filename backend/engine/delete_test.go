package engine

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"strings"
	"testing"
)

func TestExpireWithNoExpiringFeedIsANoop(t *testing.T) {
	s := openT(t, Options{})
	feed := addFeed(t, s, "https://a.example/f")
	phase(t, s, 1000, feed, "a")
	gen := settingsOf(t, s).Gen
	if n, _ := expire(t, s, 1000+400*day, ExpireBudget); n != 0 {
		t.Errorf("deleted %d, want 0", n)
	}
	if got := settingsOf(t, s).Gen; got != gen {
		t.Errorf("a no-op expiry moved gen %d → %d", gen, got)
	}
}

// Rows older than the cutoff are deleted with everything they own: counters
// (cb by ISIZE), FTS entries, hits and rule counters (srr's
// ExpireBumpsAddIdx, now real deletion).
func TestExpireDeletesOldRowsAndWhatTheyOwn(t *testing.T) {
	s := openT(t, Options{})
	feed := addFeed(t, s, "https://a.example/f", func(f *NewFeed) { f.ExpireDays = 10 })
	setRule(t, s, "all", "title=/./", 1)
	old := phase(t, s, 1000, feed, "old one", "old two")
	young := phase(t, s, 1000+5*day, feed, "young")
	mustWrite(t, s, func(tx *Tx) error { _, err := tx.MarkRead(ctx, old.IDs[:1], true); return err })
	gen := settingsOf(t, s).Gen
	if n, _ := expire(t, s, 1000+10*day+1, ExpireBudget); n != 2 {
		t.Fatalf("deleted %d, want the 2 old rows", n)
	}
	if got := ids(t, s); !slices.Equal(got, young.IDs) {
		t.Errorf("ids left = %v, want %v", got, young.IDs)
	}
	f := feedRow(t, s, feed)
	youngISize := prepT(t, ArticleData{FeedID: feed, FetchedAt: 1000 + 5*day, Title: "young", Content: "<p>young</p>"}).ISize
	if f.Total != 1 || f.Unread != 1 || f.ContentBytes != youngISize {
		t.Errorf("feed after expiry = total %d unread %d cb %d; want 1, 1, %d", f.Total, f.Unread, f.ContentBytes, youngISize)
	}
	if n := queryInt(t, s, `SELECT count(*) FROM articles_fts`); n != 1 {
		t.Errorf("%d FTS rows, want 1", n)
	}
	if r, _ := watchRule(t, s, "all"); r.Total != 1 || r.Unread != 1 || hitCount(t, s, "all") != 1 {
		t.Errorf("rule after expiry = %+v (%d hits), want 1/1", r, hitCount(t, s, "all"))
	}
	if got := settingsOf(t, s).Gen; got != gen+1 {
		t.Errorf("gen %d → %d, want +1", gen, got)
	}
	mustRead(t, s, func(tx *Tx) error {
		if _, ok, err := tx.Article(ctx, old.IDs[0]); ok || err != nil {
			t.Errorf("an expired article is still readable: %v, %v", ok, err)
		}
		return nil
	})
	// A second run finds nothing (srr's ExpireSecondRunIsNoop).
	if n, _ := expire(t, s, 1000+10*day+1, ExpireBudget); n != 0 {
		t.Errorf("second run deleted %d", n)
	}
}

// An article exactly exp days old is kept; one second older goes (srr's
// ExpireCutoffBoundaryKeepsExactAge).
func TestExpireKeepsTheExactAge(t *testing.T) {
	s := openT(t, Options{})
	feed := addFeed(t, s, "https://a.example/f", func(f *NewFeed) { f.ExpireDays = 3 })
	phase(t, s, 1000, feed, "a")
	if n, _ := expire(t, s, 1000+3*day, ExpireBudget); n != 0 {
		t.Errorf("an article exactly 3 days old was expired")
	}
	if n, _ := expire(t, s, 1000+3*day+1, ExpireBudget); n != 1 {
		t.Errorf("an article 3 days + 1 s old was kept")
	}
}

// D76, Review Focus 1: fetched_at is non-decreasing in id (D1) but an imported
// store may dip. The expiry probe must still be the smallest id among the
// young rows, never a proxy through fetched_at order: with fetched_at 1000,
// 3000, 2600 and a cutoff of 2500, only id 0 is old; id 1 (the smallest young
// id) is the probe's answer, and id 2 must not become it.
func TestExpireExactUnderAFetchedAtDip(t *testing.T) {
	s := openT(t, Options{})
	feed := addFeed(t, s, "https://a.example/f", func(f *NewFeed) { f.ExpireDays = 1 })
	p := phase(t, s, 1000, feed, "a", "b", "c")
	if !slices.Equal(p.IDs, []int64{0, 1, 2}) {
		t.Fatalf("premise: ids = %v, want 0, 1, 2", p.IDs)
	}
	mustWrite(t, s, func(tx *Tx) error {
		_, err := tx.tx.ExecContext(ctx, `UPDATE articles SET fetched_at = CASE id WHEN 0 THEN 1000 WHEN 1 THEN 3000 ELSE 2600 END`)
		return err
	})
	const cutoff = 2500
	var first int64
	mustWrite(t, s, func(tx *Tx) error {
		return tx.tx.QueryRowContext(ctx, expireProbeSQL, feed, cutoff).Scan(&first)
	})
	if first != 1 {
		t.Errorf("probe = %d, want 1 (the smallest young id)", first)
	}
	if n, _ := expire(t, s, cutoff+86400, ExpireBudget); n != 1 {
		t.Fatalf("deleted %d, want only id 0", n)
	}
	if got := ids(t, s); !slices.Equal(got, []int64{1, 2}) {
		t.Errorf("ids left = %v, want [1 2]", got)
	}
}

// Each feed expires against its own window (srr's ExpirePerFeedCutoffs).
func TestExpirePerFeedCutoffs(t *testing.T) {
	s := openT(t, Options{})
	short := addFeed(t, s, "https://a.example/short", func(f *NewFeed) { f.ExpireDays = 1 })
	long := addFeed(t, s, "https://a.example/long", func(f *NewFeed) { f.ExpireDays = 10 })
	keep := addFeed(t, s, "https://a.example/keep")
	appendAt(t, s, 1000, nil,
		ArticleData{FeedID: short, Title: "s"}, ArticleData{FeedID: long, Title: "l"}, ArticleData{FeedID: keep, Title: "k"})
	if n, _ := expire(t, s, 1000+2*day, ExpireBudget); n != 1 {
		t.Fatalf("deleted %d, want only the short-window feed's article", n)
	}
	if feedRow(t, s, short).Total != 0 || feedRow(t, s, long).Total != 1 || feedRow(t, s, keep).Total != 1 {
		t.Error("the wrong feed expired")
	}
}

// Spec §3.4(b)/§11.5: a saved article never expires, and becomes eligible the
// cycle after it is unsaved.
func TestExpireNeverDeletesSavedRows(t *testing.T) {
	s := openT(t, Options{})
	feed := addFeed(t, s, "https://a.example/f", func(f *NewFeed) { f.ExpireDays = 1 })
	r := phase(t, s, 1000, feed, "keep me", "drop me")
	mustWrite(t, s, func(tx *Tx) error { _, _, err := tx.SetSaved(ctx, r.IDs[0], true); return err })
	if n, _ := expire(t, s, 1000+5*day, ExpireBudget); n != 1 {
		t.Fatalf("deleted %d, want only the unsaved article", n)
	}
	if got := ids(t, s); !slices.Equal(got, r.IDs[:1]) {
		t.Fatalf("ids = %v, want the saved one", got)
	}
	mustWrite(t, s, func(tx *Tx) error { _, _, err := tx.SetSaved(ctx, r.IDs[0], false); return err })
	if n, _ := expire(t, s, 1000+5*day, ExpireBudget); n != 1 {
		t.Errorf("after unsave: deleted %d, want 1", n)
	}
}

// The budget is spent in feed-id order; a feed it did not reach waits.
func TestExpireBudgetIsSpentInFeedIDOrder(t *testing.T) {
	s := openT(t, Options{})
	a := addFeed(t, s, "https://a.example/a", func(f *NewFeed) { f.ExpireDays = 1 })
	b := addFeed(t, s, "https://a.example/b", func(f *NewFeed) { f.ExpireDays = 1 })
	phase(t, s, 1000, a, "a1", "a2", "a3")
	rb := phase(t, s, 1001, b, "b1", "b2", "b3")
	if n, _ := expire(t, s, 1000+2*day, 4); n != 4 {
		t.Fatalf("first phase deleted %d, want the budget of 4", n)
	}
	if got := ids(t, s); !slices.Equal(got, rb.IDs[1:]) {
		t.Errorf("after the first phase ids = %v, want %v (all of a, then b's lowest)", got, rb.IDs[1:])
	}
	if n, _ := expire(t, s, 1000+2*day, 4); n != 2 {
		t.Errorf("second phase deleted %d, want b's remaining 2", n)
	}
}

// Expiry releases asset references: a key only the expired article held
// reaches n = 0 (its owner's ab released, ZeroedRefs set, the sweep unlinks
// it); a key a live article still references survives with its owner still
// charged (srr's ExpireDeletesAssetsSharedOrNot, KeepSharedAssetUntilLastReferrer,
// ReleasesAssetBytesFromTheOwner, …FromAnOwnerThatDidNotExpire).
func TestExpireReleasesAssets(t *testing.T) {
	s := openT(t, Options{})
	a := addFeed(t, s, "https://a.example/a", func(f *NewFeed) { f.ExpireDays = 1 })
	b := addFeed(t, s, "https://a.example/b")
	only, shared, foreign := assetKey(1), assetKey(2), assetKey(3)
	for _, k := range []string{only, shared, foreign} {
		writeAsset(t, s, k, []byte("data"))
	}
	// foreign is owned by b (b references it first); a's expiring article
	// references all three.
	appendAt(t, s, 900, map[string]int64{foreign: 7}, ArticleData{FeedID: b, Content: img(foreign)})
	appendAt(t, s, 1000, map[string]int64{only: 10, shared: 20},
		ArticleData{FeedID: a, Content: img(only, shared, foreign)})
	appendAt(t, s, 1000+3*day, nil, ArticleData{FeedID: b, Content: img(shared)})

	before := articleAssets(t, s)
	n, zeroed := expire(t, s, 1000+2*day, ExpireBudget)
	if n != 1 || !zeroed {
		t.Fatalf("expire = %d deleted, zeroed %v; want 1, true", n, zeroed)
	}
	// The expired article (id 1) held three rows; the others keep theirs.
	if got, want := articleAssets(t, s), []string{"0 " + foreign, "2 " + shared}; !slices.Equal(got, want) {
		t.Errorf("article_assets = %q, want %q (before: %q)", got, want, before)
	}
	refs := assetRefs(t, s)
	if r := refs[only]; r.N != 0 {
		t.Errorf("only = %+v, want n 0", r)
	}
	if r := refs[shared]; r.N != 1 || int(r.Owner.Int64) != a {
		t.Errorf("shared = %+v, want n 1, still owned by a", r)
	}
	if r := refs[foreign]; r.N != 1 || int(r.Owner.Int64) != b {
		t.Errorf("foreign = %+v, want n 1, owner b", r)
	}
	if fa, fb := feedRow(t, s, a), feedRow(t, s, b); fa.AssetBytes != 20 || fb.AssetBytes != 7 {
		t.Errorf("ab a %d b %d, want 20 (shared still charged), 7", fa.AssetBytes, fb.AssetBytes)
	}
	if removed, err := s.SweepAssets(ctx); removed != 1 || err != nil {
		t.Errorf("sweep = %d, %v; want the zeroed key", removed, err)
	}
	onlyPath, _ := assetPath(s.Dir(), only)
	if _, err := os.Stat(onlyPath); !os.IsNotExist(err) {
		t.Errorf("the released key's file survived the sweep: %v", err)
	}
}

// A key whose owner feed is gone is released without error, charging nobody.
func TestExpireReleaseToADeletedOwnerIsANoop(t *testing.T) {
	s := openT(t, Options{})
	owner := addFeed(t, s, "https://a.example/owner")
	a := addFeed(t, s, "https://a.example/a", func(f *NewFeed) { f.ExpireDays = 1 })
	k := assetKey(5)
	appendAt(t, s, 900, map[string]int64{k: 50}, ArticleData{FeedID: owner, Content: img(k)})
	appendAt(t, s, 1000, nil, ArticleData{FeedID: a, Content: img(k)})
	mustWrite(t, s, func(tx *Tx) error { _, err := deleteFeedIn(tx, owner); return err })
	if n, zeroed := expire(t, s, 1000+2*day, ExpireBudget); n != 1 || !zeroed {
		t.Fatalf("expire = %d, %v", n, zeroed)
	}
	if r := assetRefs(t, s)[k]; r.N != 0 || int(r.Owner.Int64) != owner {
		t.Errorf("row = %+v, want n 0 and the gone owner", r)
	}
	if fa := feedRow(t, s, a); fa.AssetBytes != 0 {
		t.Errorf("a was charged %d for a key it never owned", fa.AssetBytes)
	}
}

// corruptBody overwrites the middle of article id's body, in its bodies row,
// with garbage: the body no longer inflates.
func corruptBody(t *testing.T, s *Store, id int64) {
	t.Helper()
	b, l := body(t, s, id)
	if l != Found {
		t.Fatalf("no article %d", id)
	}
	b = slices.Clone(b)
	copy(b[10:], "garbage!")
	exec(t, s, `UPDATE bodies SET body = ? WHERE id = ?`, b, id)
}

// articleAssets returns the article_assets rows as "id key", in key order.
func articleAssets(t *testing.T, s *Store) []string {
	t.Helper()
	return queryStrings(t, s, `SELECT article_id || ' ' || key FROM article_assets ORDER BY article_id, key`)
}

// D74, the storage-collapse spec §2.2: a delete decodes no body. An article
// whose body would not inflate expires like any other: cb drops by its row's
// isize, its FTS entry and hits go, and its keys are released from
// article_assets.
func TestExpireNeverReadsTheBody(t *testing.T) {
	s := openT(t, Options{})
	feed := addFeed(t, s, "https://a.example/f", func(f *NewFeed) { f.ExpireDays = 1 })
	setRule(t, s, "all", "title=/./", 1)
	k := assetKey(1)
	ids0 := appendAt(t, s, 1000, map[string]int64{k: 9}, ArticleData{FeedID: feed, Title: "broken", Content: img(k)})
	appendAt(t, s, 1000+5*day, nil, ArticleData{FeedID: feed, Title: "fine"})
	before := feedRow(t, s, feed)
	isize := articleRows(t, s)[0].ISize
	corruptBody(t, s, ids0[0])
	if n, zeroed := expire(t, s, 1000+2*day, ExpireBudget); n != 1 || !zeroed {
		t.Fatalf("expiry of a corrupt body = %d deleted, zeroed %v; want 1, true", n, zeroed)
	}
	after := feedRow(t, s, feed)
	if after.ContentBytes != before.ContentBytes-isize || after.Total != 1 || after.AssetBytes != 0 {
		t.Errorf("cb %d → %d (want −%d, the row's isize), total %d, ab %d", before.ContentBytes, after.ContentBytes, isize,
			after.Total, after.AssetBytes)
	}
	if n := queryInt(t, s, `SELECT count(*) FROM watch_hits WHERE article_id = ?`, ids0[0]); n != 0 {
		t.Error("the deleted article's hit survived")
	}
	if r := assetRefs(t, s)[k]; r.N != 0 {
		t.Errorf("the deleted article's key = %+v, want n 0 (released)", r)
	}
	if got := articleAssets(t, s); len(got) != 0 {
		t.Errorf("article_assets = %q, want none", got)
	}
	requireClean(t, s)
}

// Spec §3.5: deleting a feed deletes all its articles (saved ones included),
// their FTS entries, hits and asset references, its seen rows and the feed,
// and reports the article and saved counts. A feed within one budget goes in
// one batch, which is Done (D77).
func TestDeleteFeed(t *testing.T) {
	s := openT(t, Options{})
	gone := addFeed(t, s, "https://a.example/gone")
	other := addFeed(t, s, "https://a.example/other")
	setRule(t, s, "all", "title=/./", 1)
	own, shared, others := assetKey(1), assetKey(2), assetKey(3)
	appendAt(t, s, 900, map[string]int64{others: 5}, ArticleData{FeedID: other, Title: "o", Content: img(others)})
	r := appendAt(t, s, 1000, map[string]int64{own: 10, shared: 20},
		ArticleData{FeedID: gone, Title: "g1", Content: img(own, shared, others)},
		ArticleData{FeedID: gone, Title: "g2"})
	appendAt(t, s, 1100, nil, ArticleData{FeedID: other, Title: "o2", Content: img(shared)})
	mustWrite(t, s, func(tx *Tx) error {
		if _, _, err := tx.SetSaved(ctx, r[1], true); err != nil {
			return err
		}
		return tx.StampSeen(ctx, gone, []uint32{1, 2}, 5)
	})
	gen := settingsOf(t, s).Gen
	var res FeedBatch
	var zeroed bool
	mustWrite(t, s, func(tx *Tx) (err error) {
		res, err = tx.DeleteFeedBatch(ctx, gone, ExpireBudget)
		zeroed = tx.ZeroedRefs()
		return err
	})
	if res != (FeedBatch{Articles: 2, Saved: 1, Done: true}) || !zeroed {
		t.Errorf("DeleteFeedBatch = %+v, zeroed %v; want {2 1 true}, true", res, zeroed)
	}
	for _, q := range []string{
		`SELECT count(*) FROM articles WHERE feed_id = ?`,
		`SELECT count(*) FROM seen WHERE feed_id = ?`,
		`SELECT count(*) FROM feeds WHERE id = ?`,
	} {
		if n := queryInt(t, s, q, gone); n != 0 {
			t.Errorf("%s = %d, want 0", q, n)
		}
	}
	if n := queryInt(t, s, `SELECT count(*) FROM watch_hits WHERE article_id IN (SELECT value FROM json_each(?))`, jsonInts(r)); n != 0 {
		t.Errorf("%d hits of the deleted articles survived", n)
	}
	if n := queryInt(t, s, `SELECT count(*) FROM articles_fts`); n != 2 {
		t.Errorf("%d FTS rows left, want the other feed's 2", n)
	}
	refs := assetRefs(t, s)
	if refs[own].N != 0 || refs[shared].N != 1 || refs[others].N != 1 {
		t.Errorf("refs own %+v shared %+v others %+v; want n 0, 1, 1", refs[own], refs[shared], refs[others])
	}
	if fo := feedRow(t, s, other); fo.AssetBytes != 5 {
		t.Errorf("the other feed's ab = %d, want 5 (shared stays charged to the deleted owner: nobody)", fo.AssetBytes)
	}
	if got := settingsOf(t, s).Gen; got != gen+1 {
		t.Errorf("gen %d → %d, want +1", gen, got)
	}
	if err := s.Write(ctx, func(tx *Tx) error { _, err := tx.DeleteFeedBatch(ctx, gone, ExpireBudget); return err }); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("deleting it again = %v, want fs.ErrNotExist", err)
	}
	if id := addFeed(t, s, "https://a.example/gone"); id != other+1 {
		t.Errorf("the next feed got id %d, want %d (never reused)", id, other+1)
	}
}

// D74, the storage-collapse spec §2.2, on the delete path: a feed whose
// article's body would not inflate is deleted like any other, its keys
// released.
func TestDeleteFeedNeverReadsTheBody(t *testing.T) {
	s := openT(t, Options{})
	feed := addFeed(t, s, "https://a.example/f")
	k := assetKey(1)
	r := appendAt(t, s, 1000, map[string]int64{k: 9}, ArticleData{FeedID: feed, Title: "broken", Content: img(k)})
	corruptBody(t, s, r[0])
	mustWrite(t, s, func(tx *Tx) error { _, err := deleteFeedIn(tx, feed); return err })
	if n := len(articleRows(t, s)); n != 0 {
		t.Errorf("%d rows left", n)
	}
	if got, ref := articleAssets(t, s), assetRefs(t, s)[k]; len(got) != 0 || ref.N != 0 {
		t.Errorf("article_assets %q, asset_refs %+v; want none and n 0", got, ref)
	}
}

// D74, the storage-collapse spec §2.2: a key two feeds' articles share is
// released once per article. Deleting one feed leaves n = 1 and the file
// (the sweep keeps it); deleting the other zeroes it and the sweep unlinks it.
func TestDeleteFeedReleasesSharedKeyOnce(t *testing.T) {
	s := openT(t, Options{})
	a := addFeed(t, s, "https://a.example/a")
	b := addFeed(t, s, "https://a.example/b")
	k := assetKey(4)
	writeAsset(t, s, k, []byte("shared"))
	appendAt(t, s, 1000, map[string]int64{k: 6}, ArticleData{FeedID: a, Title: "a", Content: img(k, k)})
	rb := appendAt(t, s, 1001, nil, ArticleData{FeedID: b, Title: "b", Content: img(k)})
	p, _ := assetPath(s.Dir(), k)

	var zeroed bool
	mustWrite(t, s, func(tx *Tx) error { _, err := deleteFeedIn(tx, a); zeroed = tx.ZeroedRefs(); return err })
	if r := assetRefs(t, s)[k]; r.N != 1 || zeroed {
		t.Fatalf("after deleting a: %+v, zeroed %v; want n 1 and nothing zeroed", r, zeroed)
	}
	if got := articleAssets(t, s); len(got) != 1 || got[0] != fmt.Sprint(rb[0], " ", k) {
		t.Errorf("article_assets = %q, want only b's article", got)
	}
	if removed, err := s.SweepAssets(ctx); removed != 0 || err != nil {
		t.Errorf("sweep = %d, %v; want nothing removed", removed, err)
	}
	if _, err := os.Stat(p); err != nil {
		t.Errorf("the shared file is gone while b references it: %v", err)
	}

	mustWrite(t, s, func(tx *Tx) error { _, err := deleteFeedIn(tx, b); zeroed = tx.ZeroedRefs(); return err })
	if r := assetRefs(t, s)[k]; r.N != 0 || !zeroed {
		t.Fatalf("after deleting b: %+v, zeroed %v; want n 0, zeroed", r, zeroed)
	}
	if removed, err := s.SweepAssets(ctx); removed != 1 || err != nil {
		t.Errorf("sweep = %d, %v; want the zeroed key", removed, err)
	}
	if _, err := os.Stat(p); !os.IsNotExist(err) {
		t.Errorf("the released file survived the sweep: %v", err)
	}
}

// D76, D77: each batch takes its confirmation counts from its article
// DELETE's RETURNING, with no count pass: they equal the rows and saves of the
// id range it deleted, counted before — feed id 0, budget 2, saved rows in
// two batches and read rows across them, while another feed's rows and saves
// stay out of them — and a feed with no articles reports zero in one Done
// batch and is deleted.
func TestDeleteFeedCountsFromReturning(t *testing.T) {
	s := openT(t, Options{})
	gone := addFeed(t, s, "https://a.example/gone")
	other := addFeed(t, s, "https://a.example/other")
	empty := addFeed(t, s, "https://a.example/empty")
	if gone != 0 {
		t.Fatalf("the first feed got id %d; the test wants id 0", gone)
	}
	r := phase(t, s, 1000, gone, "a", "b", "c", "d", "e")
	o := phase(t, s, 1001, other, "x", "y")
	mustWrite(t, s, func(tx *Tx) error {
		for _, id := range []int64{r.IDs[0], r.IDs[3], o.IDs[0]} {
			if _, _, err := tx.SetSaved(ctx, id, true); err != nil {
				return err
			}
		}
		_, err := tx.MarkRead(ctx, []int64{r.IDs[1], r.IDs[2], r.IDs[3]}, true) // 3 read, 2 saved
		return err
	})
	count := func(feed int) FeedDeleted {
		return FeedDeleted{
			Articles: int(queryInt(t, s, `SELECT count(*) FROM articles WHERE feed_id = ?`, feed)),
			Saved:    int(queryInt(t, s, `SELECT count(saved) FROM articles WHERE feed_id = ?`, feed)),
		}
	}
	lowest := func(feed, n int) FeedDeleted {
		q := `SELECT count(*), count(saved) FROM (SELECT saved FROM articles WHERE feed_id = ? ORDER BY id LIMIT ?)`
		var c FeedDeleted
		mustRead(t, s, func(tx *Tx) error { return tx.tx.QueryRowContext(ctx, q, feed, n).Scan(&c.Articles, &c.Saved) })
		return c
	}
	if got := count(gone); got != (FeedDeleted{Articles: 5, Saved: 2}) {
		t.Fatalf("feed %d holds %+v before the delete, want {5 2}", gone, got)
	}
	var sum FeedDeleted
	for i, want := range []FeedBatch{{Articles: 2, Saved: 1}, {Articles: 2, Saved: 1}, {Articles: 1, Done: true}} {
		before := lowest(gone, 2)
		var res FeedBatch
		mustWrite(t, s, func(tx *Tx) (err error) { res, err = tx.DeleteFeedBatch(ctx, gone, 2); return err })
		if res != want || (FeedDeleted{Articles: res.Articles, Saved: res.Saved}) != before {
			t.Errorf("batch %d = %+v, want %+v (the range held %+v before)", i, res, want, before)
		}
		sum.Articles += res.Articles
		sum.Saved += res.Saved
	}
	if sum != (FeedDeleted{Articles: 5, Saved: 2}) {
		t.Errorf("the batches sum to %+v, want the feed's {5 2}", sum)
	}
	var res FeedBatch
	mustWrite(t, s, func(tx *Tx) (err error) { res, err = tx.DeleteFeedBatch(ctx, empty, 2); return err })
	if res != (FeedBatch{Done: true}) {
		t.Errorf("DeleteFeedBatch(empty) = %+v, want {0 0 true}", res)
	}
	for _, feed := range []int{gone, empty} {
		if n := queryInt(t, s, `SELECT count(*) FROM feeds WHERE id = ?`, feed); n != 0 || count(feed) != (FeedDeleted{}) {
			t.Errorf("feed %d: %d feed rows and %+v left, want none", feed, n, count(feed))
		}
	}
	if got := count(other); got != (FeedDeleted{Articles: 2, Saved: 1}) {
		t.Errorf("the other feed holds %+v, want {2 1}", got)
	}
	if bad := recountSQL(t, s); len(bad) > 0 {
		t.Errorf("counters drifted:\n%s", strings.Join(bad, "\n"))
	}
}

// Review focus 3 (D76): the set release still calls releaseRef once per
// returned key. A key that two articles of the deleted feed and one of
// another feed share drops n 3 → 1, with nothing zeroed and its owner (the
// other feed) still charged; expiring the last referrer takes n to 0, releases
// the owner's ab and lets the sweep unlink the file.
func TestDropArticlesReleasesSharedKeysOnce(t *testing.T) {
	s := openT(t, Options{})
	owner := addFeed(t, s, "https://a.example/owner", func(f *NewFeed) { f.ExpireDays = 1 })
	gone := addFeed(t, s, "https://a.example/gone")
	k := assetKey(7)
	writeAsset(t, s, k, []byte("shared"))
	appendAt(t, s, 900, map[string]int64{k: 30}, ArticleData{FeedID: owner, Title: "o", Content: img(k)})
	appendAt(t, s, 1000, nil,
		ArticleData{FeedID: gone, Title: "g1", Content: img(k)}, ArticleData{FeedID: gone, Title: "g2", Content: img(k)})
	if r := assetRefs(t, s)[k]; r.N != 3 || int(r.Owner.Int64) != owner || feedRow(t, s, owner).AssetBytes != 30 {
		t.Fatalf("before: %+v, owner ab %d; want n 3 owned by %d, ab 30", r, feedRow(t, s, owner).AssetBytes, owner)
	}

	var zeroed bool
	mustWrite(t, s, func(tx *Tx) error { _, err := deleteFeedIn(tx, gone); zeroed = tx.ZeroedRefs(); return err })
	if r := assetRefs(t, s)[k]; r.N != 1 || int(r.Owner.Int64) != owner || zeroed {
		t.Fatalf("after deleting the feed: %+v, zeroed %v; want n 1, still owned by %d, nothing zeroed", r, zeroed, owner)
	}
	if ab := feedRow(t, s, owner).AssetBytes; ab != 30 {
		t.Errorf("the owner's ab = %d after a release above 0, want 30", ab)
	}

	if n, z := expire(t, s, 900+2*day, ExpireBudget); n != 1 || !z {
		t.Fatalf("expiring the last referrer = %d deleted, zeroed %v; want 1, true", n, z)
	}
	if r := assetRefs(t, s)[k]; r.N != 0 || feedRow(t, s, owner).AssetBytes != 0 {
		t.Errorf("after the last release: %+v, owner ab %d; want n 0, ab 0", r, feedRow(t, s, owner).AssetBytes)
	}
	if removed, err := s.SweepAssets(ctx); removed != 1 || err != nil {
		t.Errorf("sweep = %d, %v; want the zeroed key", removed, err)
	}
	requireClean(t, s)
}

// D76: the three set statements delete exactly the dropped ids — FTS
// entries, hits and article_assets rows — never a neighbour's. Three feeds'
// ids interleave; a budgeted expiry batch (id 0 among it) and then a feed
// deletion each leave the FTS rowids and the hit ids equal to the live ids,
// the live articles' asset rows untouched, and the counters clean.
func TestDropArticlesDeletesExactlyTheDroppedIDs(t *testing.T) {
	s := openT(t, Options{})
	a := addFeed(t, s, "https://a.example/a", func(f *NewFeed) { f.ExpireDays = 1 })
	b := addFeed(t, s, "https://a.example/b")
	c := addFeed(t, s, "https://a.example/c")
	setRule(t, s, "all", "title=/./", 1)
	var aIDs []int64
	var bAssets []string
	for i := range 4 {
		r := appendAt(t, s, int64(1000+i), map[string]int64{assetKey(i): 1},
			ArticleData{FeedID: a, Title: "a", Content: img(assetKey(i))},
			ArticleData{FeedID: b, Title: "b", Content: img(assetKey(10 + i))},
			ArticleData{FeedID: c, Title: "c"})
		aIDs = append(aIDs, r[0])
		bAssets = append(bAssets, fmt.Sprint(r[1], " ", assetKey(10+i)))
	}
	if aIDs[0] != 0 {
		t.Fatalf("the first article got id %d; the test wants id 0 dropped", aIDs[0])
	}
	exact := func(when string, wantAssets []string) {
		t.Helper()
		live := queryStrings(t, s, `SELECT id FROM articles ORDER BY id`)
		for _, q := range []string{
			`SELECT rowid FROM articles_fts ORDER BY rowid`,
			`SELECT DISTINCT article_id FROM watch_hits ORDER BY article_id`,
		} {
			if got := queryStrings(t, s, q); !slices.Equal(got, live) {
				t.Errorf("%s: %s = %v, want the live ids %v", when, q, got, live)
			}
		}
		got := articleAssets(t, s)
		slices.Sort(got)
		slices.Sort(wantAssets)
		if !slices.Equal(got, wantAssets) {
			t.Errorf("%s: article_assets = %q, want %q", when, got, wantAssets)
		}
		if bad := recountSQL(t, s); len(bad) > 0 {
			t.Errorf("%s: counters drifted:\n%s", when, strings.Join(bad, "\n"))
		}
	}
	if n, _ := expire(t, s, 1000+10*day, 3); n != 3 {
		t.Fatalf("expiry deleted %d, want the budget of 3", n)
	}
	if got := queryStrings(t, s, `SELECT id FROM articles WHERE feed_id = ?`, a); !slices.Equal(got, []string{fmt.Sprint(aIDs[3])}) {
		t.Fatalf("feed a keeps %v, want only %d", got, aIDs[3])
	}
	aLast := fmt.Sprint(aIDs[3], " ", assetKey(3))
	exact("after expiry", append(slices.Clone(bAssets), aLast))
	mustWrite(t, s, func(tx *Tx) error { _, err := deleteFeedIn(tx, b); return err })
	exact("after deleting b", []string{aLast})
	if n := queryInt(t, s, `SELECT count(*) FROM articles`); n != 5 {
		t.Errorf("%d articles left, want a's last and c's four", n)
	}
}

// deleteFeedIn deletes feed id inside tx, one DeleteFeedBatch of ExpireBudget
// after another until Done, and sums them: the whole feed in one
// transaction, as the tests over a handful of articles want it.
func deleteFeedIn(tx *Tx, id int) (FeedDeleted, error) {
	var sum FeedDeleted
	for {
		b, err := tx.DeleteFeedBatch(ctx, id, ExpireBudget)
		if err != nil {
			return sum, err
		}
		sum.Articles += b.Articles
		sum.Saved += b.Saved
		if b.Done {
			return sum, nil
		}
	}
}

// deleteBatch runs one DeleteFeedBatch in its own Write.
func deleteBatch(t *testing.T, s *Store, id, budget int) FeedBatch {
	t.Helper()
	var b FeedBatch
	mustWrite(t, s, func(tx *Tx) (err error) { b, err = tx.DeleteFeedBatch(ctx, id, budget); return err })
	return b
}

// requireRecount fails the test when a counter differs from its recount.
func requireRecount(t *testing.T, s *Store, when string) {
	t.Helper()
	if bad := recountSQL(t, s); len(bad) > 0 {
		t.Fatalf("%s: counters drifted:\n%s", when, strings.Join(bad, "\n"))
	}
}

// requireFeedGone fails the test when anything of feed id survives: its row,
// an article, a seen row, or an FTS entry, hit or article_assets row of an
// article that no longer exists.
func requireFeedGone(t *testing.T, s *Store, id int) {
	t.Helper()
	for _, q := range []string{
		`SELECT count(*) FROM feeds WHERE id = ?`,
		`SELECT count(*) FROM articles WHERE feed_id = ?`,
		`SELECT count(*) FROM seen WHERE feed_id = ?`,
	} {
		if n := queryInt(t, s, q, id); n != 0 {
			t.Errorf("feed %d: %s = %d, want 0", id, q, n)
		}
	}
	for _, q := range []string{
		`SELECT count(*) FROM (SELECT rowid FROM articles_fts EXCEPT SELECT id FROM articles)`,
		`SELECT count(*) FROM watch_hits WHERE article_id NOT IN (SELECT id FROM articles)`,
		`SELECT count(*) FROM article_assets WHERE article_id NOT IN (SELECT id FROM articles)`,
	} {
		if n := queryInt(t, s, q); n != 0 {
			t.Errorf("%s = %d, want no orphan", q, n)
		}
	}
}

// D77: a feed deletion runs in budgeted batches, so no one hold of the write
// lock deletes more than ExpireBudget rows. A 12,000-article feed goes in
// three batches, lowest ids first, saved ones included: after each the
// counters equal a recount (the shared asset key still charged to the feed
// until its last referrer goes), the other feed is untouched, gen moved by
// one, and only the last batch is Done, taking the seen rows and the feed row
// with it.
func TestDeleteFeedBatchesExactAfterEach(t *testing.T) {
	t.Parallel()
	s := openT(t, Options{})
	gone := addFeed(t, s, "https://a.example/gone")
	other := addFeed(t, s, "https://a.example/other")
	setRule(t, s, "all", "title=/./", 1)
	k := assetKey(1)
	writeAsset(t, s, k, []byte("shared"))
	const total, chunk = 12_000, 2_000
	var all []int64
	for c := range total / chunk {
		arts := make([]ArticleData, chunk)
		for i := range arts {
			arts[i] = ArticleData{FeedID: gone, Title: fmt.Sprint("g", c*chunk+i), Content: "<p>g</p>"}
		}
		var sizes map[string]int64
		switch c {
		case 0:
			arts[0].Content, sizes = img(k), map[string]int64{k: 6}
		case total/chunk - 1:
			arts[chunk-1].Content = img(k)
		}
		all = append(all, appendAt(t, s, int64(1000+c), sizes, arts...)...)
	}
	o := phase(t, s, 2000, other, "o1", "o2")
	saved := []int64{all[0], all[ExpireBudget], all[total-1]}
	mustWrite(t, s, func(tx *Tx) error {
		for _, id := range append(slices.Clone(saved), o.IDs[0]) {
			if _, _, err := tx.SetSaved(ctx, id, true); err != nil {
				return err
			}
		}
		if _, err := tx.MarkRead(ctx, all[ExpireBudget-10:ExpireBudget+10], true); err != nil {
			return err
		}
		return tx.StampSeen(ctx, gone, []uint32{1, 2}, 5)
	})
	if f := feedRow(t, s, gone); f.Total != total || f.AssetBytes != 6 {
		t.Fatalf("premise: feed holds total %d ab %d, want %d and 6", f.Total, f.AssetBytes, total)
	}
	counters := func(f FeedRow) [5]int64 {
		return [5]int64{int64(f.Total), int64(f.Unread), int64(f.Saved), f.ContentBytes, f.AssetBytes}
	}
	otherBefore := counters(feedRow(t, s, other))
	var sum FeedDeleted
	for i, want := range []FeedBatch{
		{Articles: ExpireBudget, Saved: 1},
		{Articles: ExpireBudget, Saved: 1},
		{Articles: total - 2*ExpireBudget, Saved: 1, Done: true},
	} {
		gen := settingsOf(t, s).Gen
		var b FeedBatch
		var zeroed bool
		mustWrite(t, s, func(tx *Tx) (err error) {
			b, err = tx.DeleteFeedBatch(ctx, gone, ExpireBudget)
			zeroed = tx.ZeroedRefs()
			return err
		})
		if b != want {
			t.Fatalf("batch %d = %+v, want %+v", i, b, want)
		}
		if zeroed != b.Done {
			t.Errorf("batch %d zeroed %v; the shared key's last referrer goes with the last batch only", i, zeroed)
		}
		if got := settingsOf(t, s).Gen; got != gen+1 {
			t.Errorf("batch %d: gen %d → %d, want +1", i, gen, got)
		}
		requireRecount(t, s, fmt.Sprint("after batch ", i))
		sum.Articles += b.Articles
		sum.Saved += b.Saved
		left := total - sum.Articles
		if !b.Done {
			f := feedRow(t, s, gone)
			if f.Total != left || f.AssetBytes != 6 {
				t.Errorf("after batch %d the feed holds total %d ab %d, want %d and 6", i, f.Total, f.AssetBytes, left)
			}
			if lo := queryInt(t, s, `SELECT min(id) FROM articles WHERE feed_id = ?`, gone); lo != all[sum.Articles] {
				t.Errorf("after batch %d the lowest id left is %d, want %d (lowest ids first)", i, lo, all[sum.Articles])
			}
			if n := queryInt(t, s, `SELECT count(*) FROM seen WHERE feed_id = ?`, gone); n != 2 {
				t.Errorf("after batch %d: %d seen rows, want both until the feed goes", i, n)
			}
		}
		if got := counters(feedRow(t, s, other)); got != otherBefore {
			t.Errorf("after batch %d the other feed's total/unread/saved/cb/ab moved: %v → %v", i, otherBefore, got)
		}
	}
	if sum != (FeedDeleted{Articles: total, Saved: len(saved)}) {
		t.Errorf("the batches sum to %+v, want {%d %d}", sum, total, len(saved))
	}
	requireFeedGone(t, s, gone)
	if r := assetRefs(t, s)[k]; r.N != 0 {
		t.Errorf("the shared key = %+v, want n 0", r)
	}
	requireClean(t, s)
}

// D77, Review Focus 2: an append to the feed between two batches (a fetch's
// session committing while the deletion is between sessions) does not end
// the loop early. The batch that would have been the last deletes the
// original rows, finds the late one and is not Done; one more batch takes it
// with its hit, FTS entry and asset reference, and nothing of the feed
// survives its row. A control feed of the same six articles takes two
// batches.
func TestDeleteFeedBatchAppendBetweenBatchesExtendsTheLoop(t *testing.T) {
	s := openT(t, Options{})
	gone := addFeed(t, s, "https://a.example/gone")
	control := addFeed(t, s, "https://a.example/control")
	setRule(t, s, "all", "title=/./", 1)
	titles := []string{"a", "b", "c", "d", "e", "f"}
	phase(t, s, 1000, gone, titles...)
	phase(t, s, 1000, control, titles...)

	if b := deleteBatch(t, s, control, 3); b != (FeedBatch{Articles: 3}) {
		t.Fatalf("control batch 1 = %+v, want {3 0 false}", b)
	}
	if b := deleteBatch(t, s, control, 3); b != (FeedBatch{Articles: 3, Done: true}) {
		t.Fatalf("control batch 2 = %+v, want {3 0 true}: six rows, budget 3, two batches", b)
	}

	if b := deleteBatch(t, s, gone, 3); b != (FeedBatch{Articles: 3}) {
		t.Fatalf("batch 1 = %+v, want {3 0 false}", b)
	}
	k := assetKey(9)
	writeAsset(t, s, k, []byte("late"))
	late := appendAt(t, s, 2000, map[string]int64{k: 4}, ArticleData{FeedID: gone, Title: "late", Content: img(k)})
	if b := deleteBatch(t, s, gone, 3); b != (FeedBatch{Articles: 3}) {
		t.Fatalf("batch 2 = %+v, want {3 0 false}: the late row is still there", b)
	}
	requireRecount(t, s, "after batch 2")
	if got := queryStrings(t, s, `SELECT id FROM articles WHERE feed_id = ?`, gone); !slices.Equal(got, []string{fmt.Sprint(late[0])}) {
		t.Fatalf("after batch 2 the feed holds %v, want only the late row %d", got, late[0])
	}
	if f := feedRow(t, s, gone); f.Total != 1 || f.AssetBytes != 4 {
		t.Errorf("after batch 2 the feed holds total %d ab %d, want 1 and 4", f.Total, f.AssetBytes)
	}
	if b := deleteBatch(t, s, gone, 3); b != (FeedBatch{Articles: 1, Done: true}) {
		t.Fatalf("batch 3 = %+v, want {1 0 true}", b)
	}
	requireFeedGone(t, s, gone)
	requireFeedGone(t, s, control)
	if r := assetRefs(t, s)[k]; r.N != 0 {
		t.Errorf("the late row's key = %+v, want n 0", r)
	}
	requireClean(t, s)
}

// D77, Review Focus 2: a deletion interrupted between batches — the second
// batch's transaction rolled back, as a crash, a cancelled request or a 409
// leaves it — keeps the first batch's work and nothing of the second. The
// feed is still there with its highest four rows, its counters exact and the
// store check clean; the next deletion finishes it, its batches summing to
// what was left.
func TestDeleteFeedBatchInterruptedThenFinished(t *testing.T) {
	s := openT(t, Options{})
	feed := addFeed(t, s, "https://a.example/f")
	setRule(t, s, "all", "title=/./", 1)
	r := phase(t, s, 1000, feed, "a", "b", "c", "d", "e", "f", "g")
	mustWrite(t, s, func(tx *Tx) error {
		for _, id := range []int64{r.IDs[1], r.IDs[5]} {
			if _, _, err := tx.SetSaved(ctx, id, true); err != nil {
				return err
			}
		}
		_, err := tx.MarkRead(ctx, r.IDs[2:4], true)
		return err
	})
	if b := deleteBatch(t, s, feed, 3); b != (FeedBatch{Articles: 3, Saved: 1}) {
		t.Fatalf("batch 1 = %+v, want {3 1 false}", b)
	}
	gen := settingsOf(t, s).Gen
	crash := errors.New("interrupted")
	err := s.Write(ctx, func(tx *Tx) error {
		if b, err := tx.DeleteFeedBatch(ctx, feed, 3); err != nil || b.Articles != 3 {
			return fmt.Errorf("the interrupted batch = %+v, %w", b, err)
		}
		return crash
	})
	if !errors.Is(err, crash) {
		t.Fatalf("interrupted batch = %v, want the interruption", err)
	}
	if got := settingsOf(t, s).Gen; got != gen {
		t.Errorf("the rolled-back batch moved gen %d → %d", gen, got)
	}
	if got := ids(t, s); !slices.Equal(got, r.IDs[3:]) {
		t.Errorf("after the interruption ids = %v, want the highest four %v", got, r.IDs[3:])
	}
	if f := feedRow(t, s, feed); f.Total != 4 || f.Unread != 3 {
		t.Errorf("after the interruption total %d unread %d, want 4 and 3", f.Total, f.Unread)
	}
	requireRecount(t, s, "after the interruption")
	requireClean(t, s)

	var rest FeedDeleted
	mustWrite(t, s, func(tx *Tx) (err error) { rest, err = deleteFeedIn(tx, feed); return err })
	if rest != (FeedDeleted{Articles: 4, Saved: 1}) {
		t.Errorf("the next deletion = %+v, want what was left, {4 1}", rest)
	}
	requireFeedGone(t, s, feed)
	requireClean(t, s)
}

// A batch needs a budget of at least one row: LIMIT 0 would never finish a
// feed and SQLite reads a negative LIMIT as none. A read transaction refuses
// the batch too.
func TestDeleteFeedBatchRefusesABadBudget(t *testing.T) {
	s := openT(t, Options{})
	feed := addFeed(t, s, "https://a.example/f")
	phase(t, s, 1000, feed, "a", "b")
	for _, budget := range []int{0, -1} {
		if err := s.Write(ctx, func(tx *Tx) error { _, err := tx.DeleteFeedBatch(ctx, feed, budget); return err }); err == nil {
			t.Errorf("budget %d was accepted", budget)
		}
	}
	if err := s.Read(ctx, func(tx *Tx) error { _, err := tx.DeleteFeedBatch(ctx, feed, 1); return err }); err == nil {
		t.Error("DeleteFeedBatch on a read Tx succeeded")
	}
	if f := feedRow(t, s, feed); f.Total != 2 {
		t.Errorf("a refused batch left total %d, want 2", f.Total)
	}
}

// D77's two statements read articles_feed only: the batch's id subquery
// walks the feed's index entries in id order (no sort, no row read) and the
// emptiness probe is one index seek.
func TestPlanFeedDeletionBatch(t *testing.T) {
	t.Parallel()
	runPlanRows(t, planStore(t), []planRow{
		{"feed deletion batch", deleteFeedBatchSQL, []any{1, 7}, wantPlan(`SEARCH articles USING INTEGER PRIMARY KEY \(rowid=\?\)`,
			`SEARCH articles USING COVERING INDEX articles_feed \(feed_id=\?\)`)},
		{"feed deletion's emptiness probe", feedHasArticlesSQL, []any{1},
			wantPlan(`SEARCH articles USING COVERING INDEX articles_feed \(feed_id=\?\)`)},
	})
}

// Expiry and feed deletion release their articles' category hits and sorts
// rows in set statements over the deleted ids, as they release watch hits
// (the categories design §5.3, D136), moving every branch's
// counters, the sentinel's included, from the DELETE's RETURNING: after the
// expiry and after each budgeted batch no hit or sorts row names a missing
// article, every counter equals its recount, and no mark by id reports a
// branch through an expired article. Both move gen and never cgen: an
// article that leaves the store leaves every lane at once, a feed's as a
// branch's, and the reader treats a vanished card the same way in each.
func TestExpireAndFeedDeletionReleaseCategoryHits(t *testing.T) {
	s := openT(t, Options{})
	old := addFeed(t, s, "https://a.example/old", func(f *NewFeed) { f.ExpireDays = 10 })
	gone := addFeed(t, s, "https://a.example/gone")
	offers := addCat(t, s, TopLevel, "offers")
	shoes := addCat(t, s, offers, "shoes")
	spain := addCat(t, s, TopLevel, "spain")
	expired := phase(t, s, 1000, old, "o1", "o2", "o3").IDs
	kept := phase(t, s, 1000+20*day, old, "k1").IDs
	doomed := phase(t, s, 1000+20*day, gone, "g1", "g2", "g3", "g4").IDs
	tv := treeVersion(t, s)
	applySorts(t, s, tv,
		SortVerdict{ID: expired[0], Categories: []int64{shoes}},
		SortVerdict{ID: expired[1]},
		SortVerdict{ID: kept[0], Categories: []int64{shoes, spain}},
		SortVerdict{ID: doomed[0], Categories: []int64{shoes}},
		SortVerdict{ID: doomed[1], Categories: []int64{spain}},
		SortVerdict{ID: doomed[2]})
	recordMisses(t, s, tv, expired[2], doomed[3]) // a pending sorts row each, no hit
	mark(t, s, true, expired[0], doomed[0])
	counts := func(when string, want map[int64][2]int64) {
		t.Helper()
		for c, w := range want {
			if got := catCount(t, s, c); got != w {
				t.Errorf("%s: category %d total/unread = %v, want %v", when, c, got, w)
			}
		}
		requireRecount(t, s, when)
	}
	released := func(when string, ids ...int64) {
		t.Helper()
		for _, q := range []string{
			`SELECT count(*) FROM category_hits WHERE article_id IN (SELECT value FROM json_each(?))`,
			`SELECT count(*) FROM category_sorts WHERE article_id IN (SELECT value FROM json_each(?))`,
		} {
			if n := queryInt(t, s, q, jsonInts(ids)); n != 0 {
				t.Errorf("%s: %s = %d for the deleted ids, want 0", when, q, n)
			}
		}
	}
	counts("before", map[int64][2]int64{shoes: {3, 1}, offers: {3, 1}, spain: {2, 2}, NoCategory: {2, 2}})

	gen, cgen := settingsOf(t, s).Gen, cgenOf(t, s)
	if n, _ := expire(t, s, 1000+10*day+1, ExpireBudget); n != 3 {
		t.Fatalf("expiry deleted %d, want the 3 old rows", n)
	}
	released("after expiry", expired...)
	counts("after expiry", map[int64][2]int64{shoes: {2, 1}, offers: {2, 1}, spain: {2, 2}, NoCategory: {1, 1}})
	if g, c := settingsOf(t, s).Gen, cgenOf(t, s); g != gen+1 || c != cgen {
		t.Errorf("expiry: gen %d → %d, cgen %d → %d; want gen +1 and cgen unmoved", gen, g, cgen, c)
	}
	if got := mark(t, s, true, expired...); len(got.Changed) != 0 || len(got.Categories) != 0 {
		t.Errorf("a mark of the expired ids = changed %v, categories %v; want neither", got.Changed, got.Categories)
	}

	for i, want := range []FeedBatch{{Articles: 2}, {Articles: 2, Done: true}} {
		gen, cgen := settingsOf(t, s).Gen, cgenOf(t, s)
		if b := deleteBatch(t, s, gone, 2); b != want {
			t.Fatalf("batch %d = %+v, want %+v", i, b, want)
		}
		released(fmt.Sprint("after batch ", i), doomed[:2*i+2]...)
		if g, c := settingsOf(t, s).Gen, cgenOf(t, s); g != gen+1 || c != cgen {
			t.Errorf("batch %d: gen %d → %d, cgen %d → %d; want gen +1 and cgen unmoved", i, gen, g, cgen, c)
		}
	}
	counts("after the feed deletion", map[int64][2]int64{shoes: {1, 1}, offers: {1, 1}, spain: {1, 1}, NoCategory: {0, 0}})
	if got := queryStrings(t, s, `SELECT article_id FROM category_sorts`); !slices.Equal(got, []string{fmt.Sprint(kept[0])}) {
		t.Errorf("sorts rows left = %v, want the kept article's alone", got)
	}
	requireClean(t, s)
}
