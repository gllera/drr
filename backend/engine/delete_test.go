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
	mustWrite(t, s, func(tx *Tx) error { _, err := tx.DeleteFeed(ctx, owner); return err })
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

// corruptBody overwrites the middle of article id's body, in its row, with
// garbage: the body no longer inflates.
func corruptBody(t *testing.T, s *Store, id int64) {
	t.Helper()
	b, l := body(t, s, id)
	if l != Found {
		t.Fatalf("no article %d", id)
	}
	b = slices.Clone(b)
	copy(b[10:], "garbage!")
	exec(t, s, `UPDATE articles SET body = ? WHERE id = ?`, b, id)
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
// in one transaction, and reports the article and saved counts.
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
	var res FeedDeleted
	var zeroed bool
	mustWrite(t, s, func(tx *Tx) (err error) {
		res, err = tx.DeleteFeed(ctx, gone)
		zeroed = tx.ZeroedRefs()
		return err
	})
	if res != (FeedDeleted{Articles: 2, Saved: 1}) || !zeroed {
		t.Errorf("DeleteFeed = %+v, zeroed %v; want {2 1}, true", res, zeroed)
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
	if err := s.Write(ctx, func(tx *Tx) error { _, err := tx.DeleteFeed(ctx, gone); return err }); !errors.Is(err, fs.ErrNotExist) {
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
	mustWrite(t, s, func(tx *Tx) error { _, err := tx.DeleteFeed(ctx, feed); return err })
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
	mustWrite(t, s, func(tx *Tx) error { _, err := tx.DeleteFeed(ctx, a); zeroed = tx.ZeroedRefs(); return err })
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

	mustWrite(t, s, func(tx *Tx) error { _, err := tx.DeleteFeed(ctx, b); zeroed = tx.ZeroedRefs(); return err })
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

// D76: DeleteFeed takes its confirmation counts from the article DELETE's
// RETURNING, with no count pass: they equal the feed's rows and saves counted
// before the delete — feed id 0, with saved and read rows, while another
// feed's rows and saves stay out of them — and a feed with no articles
// reports zero and is deleted.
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
	for _, c := range []struct {
		feed int
		want FeedDeleted
	}{{gone, FeedDeleted{Articles: 5, Saved: 2}}, {empty, FeedDeleted{}}} {
		before := count(c.feed)
		if before != c.want {
			t.Fatalf("feed %d holds %+v before the delete, want %+v", c.feed, before, c.want)
		}
		var res FeedDeleted
		mustWrite(t, s, func(tx *Tx) (err error) { res, err = tx.DeleteFeed(ctx, c.feed); return err })
		if res != before {
			t.Errorf("DeleteFeed(%d) = %+v, want the counts before the delete, %+v", c.feed, res, before)
		}
		if n := queryInt(t, s, `SELECT count(*) FROM feeds WHERE id = ?`, c.feed); n != 0 || count(c.feed) != (FeedDeleted{}) {
			t.Errorf("feed %d: %d feed rows and %+v left, want none", c.feed, n, count(c.feed))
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
	mustWrite(t, s, func(tx *Tx) error { _, err := tx.DeleteFeed(ctx, gone); zeroed = tx.ZeroedRefs(); return err })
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
	mustWrite(t, s, func(tx *Tx) error { _, err := tx.DeleteFeed(ctx, b); return err })
	exact("after deleting b", []string{aLast})
	if n := queryInt(t, s, `SELECT count(*) FROM articles`); n != 5 {
		t.Errorf("%d articles left, want a's last and c's four", n)
	}
}
