package engine

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"modernc.org/sqlite"
)

// checkStore is a store exercising every counter the check recounts: two
// feeds, a watch rule with read and unread hits, own,
// shared and feed-supplied asset keys, a saved article, a category tree
// (offers, its child shoes, and spain) with branch, sentinel and read hits
// and a pending sorts row, an expired article and a deleted feed, both
// sorted.
type checkStore struct {
	s             *Store
	a, b          int
	ids           []int64
	own, plain    string // assetKey(1), an own key; assetKey(2), feed-supplied (size 0)
	offers, shoes int64  // ids[0] is in both, read; spain holds ids[1], unread; ids[2] is in none, read
}

func newCheckStore(t *testing.T) checkStore {
	t.Helper()
	s := openT(t, Options{})
	c := checkStore{s: s, own: assetKey(1), plain: assetKey(2)}
	c.a = addFeed(t, s, "https://a.example/a", func(f *NewFeed) { f.ExpireDays = 1 })
	c.b = addFeed(t, s, "https://a.example/b")
	gone := addFeed(t, s, "https://a.example/gone")
	setRule(t, s, "news", "title=/news/i", 1)
	writeAsset(t, s, c.own, make([]byte, 64))
	old := appendAt(t, s, 1000, map[string]int64{c.own: 64}, ArticleData{FeedID: c.a, Title: "old news", Content: img(c.own)})
	c.ids = appendAt(t, s, 1000+2*day, map[string]int64{c.own: 64},
		ArticleData{FeedID: c.a, Title: "News one", Content: img(c.own, c.plain)},
		ArticleData{FeedID: c.b, Title: "two", Content: img(c.own), Link: "https://b.example/2"},
		ArticleData{FeedID: c.b, Title: "News three", Lang: "en"},
		ArticleData{FeedID: gone, Title: "gone news", Content: img(c.plain)},
		ArticleData{FeedID: c.b, Title: "four " + strings.Repeat("padding ", 30)})
	c.offers = addCat(t, s, TopLevel, "offers")
	c.shoes = addCat(t, s, c.offers, "shoes")
	spain := addCat(t, s, TopLevel, "spain")
	tv := treeVersion(t, s)
	applySorts(t, s, tv,
		SortVerdict{ID: old[0], Categories: []int64{c.shoes}},
		SortVerdict{ID: c.ids[0], Categories: []int64{c.shoes}},
		SortVerdict{ID: c.ids[1], Categories: []int64{spain}},
		SortVerdict{ID: c.ids[2]},
		SortVerdict{ID: c.ids[3], Categories: []int64{spain}})
	recordMisses(t, s, tv, c.ids[4])
	mustWrite(t, s, func(tx *Tx) error {
		if _, err := tx.MarkRead(ctx, []int64{c.ids[0], c.ids[2]}, true); err != nil {
			return err
		}
		if _, _, err := tx.SetSaved(ctx, c.ids[1], true); err != nil {
			return err
		}
		if _, err := tx.Expire(ctx, 1000+2*day, ExpireBudget); err != nil {
			return err
		}
		_, err := deleteFeedIn(tx, gone)
		return err
	})
	c.ids = []int64{c.ids[0], c.ids[1], c.ids[2], c.ids[4]}
	return c
}

func TestCheckIsCleanOnAStoreThatWentThroughEveryOperation(t *testing.T) {
	c := newCheckStore(t)
	requireClean(t, c.s)
}

// A dateless, titleless, langless, linkless, empty article — with id 0 — is
// no drift: its isize sums into cb like any other's, it references no key,
// and it gets its FTS row.
func TestCheckIsCleanOnSparseArticles(t *testing.T) {
	s := openT(t, Options{})
	feed := addFeed(t, s, "https://a.example/f")
	ids := appendAt(t, s, 1000, nil,
		ArticleData{FeedID: feed},
		ArticleData{FeedID: feed, Title: "!!!"}, // folds to nothing
		ArticleData{FeedID: feed, Published: 5, Lang: "en", Link: "l"})
	if ids[0] != 0 {
		t.Fatalf("premise: the first id is %d", ids[0])
	}
	requireClean(t, s)
}

// Each item of the check's list (D74, the storage-collapse spec §2.4) fires on
// a drift injected by SQL, in the list's order. integrity_check has its own
// test (TestRepairRefusesWhenIntegrityCheckFails), and so do the bodies
// (TestCheckReportsADamagedBody) and the warning
// (TestCheckWarnsOnAReferencedKeyWithNoRow).
func TestCheckFindsEachCorruption(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		inject func(t *testing.T, c checkStore)
		want   func(c checkStore) string
	}{
		{"missing FTS row", func(t *testing.T, c checkStore) {
			exec(t, c.s, `DELETE FROM articles_fts WHERE rowid = ?`, c.ids[1])
		}, func(c checkStore) string { return fmt.Sprintf("article %d has no FTS row", c.ids[1]) }},
		{"FTS row with no article", func(t *testing.T, c checkStore) {
			exec(t, c.s, `INSERT INTO articles_fts(rowid, tf) VALUES (999, 'ghost')`)
		}, func(checkStore) string { return "FTS row 999 has no article" }},
		{"feed total", func(t *testing.T, c checkStore) {
			exec(t, c.s, `UPDATE feeds SET total = total + 1 WHERE id = ?`, c.b)
		}, func(c checkStore) string { return fmt.Sprintf("feed %d: total 4, recount 3", c.b) }},
		{"feed unread", func(t *testing.T, c checkStore) {
			exec(t, c.s, `UPDATE feeds SET unread = unread - 1 WHERE id = ?`, c.b)
		}, func(c checkStore) string { return fmt.Sprintf("feed %d: unread 1, recount 2", c.b) }},
		{"feed cb", func(t *testing.T, c checkStore) {
			exec(t, c.s, `UPDATE feeds SET cb = cb + 3 WHERE id = ?`, c.a)
		}, func(c checkStore) string { return fmt.Sprintf("feed %d: cb ", c.a) }},
		{"ab of a feed that owns nothing", func(t *testing.T, c checkStore) {
			exec(t, c.s, `UPDATE feeds SET ab = 5 WHERE id = ?`, c.b)
		}, func(c checkStore) string { return fmt.Sprintf("feed %d: ab 5, owner sum 0", c.b) }},
		{"ab of an owner", func(t *testing.T, c checkStore) {
			exec(t, c.s, `UPDATE feeds SET ab = ab + 1 WHERE id = ?`, c.a)
		}, func(c checkStore) string { return fmt.Sprintf("feed %d: ab 65, owner sum 64", c.a) }},
		{"rule total", func(t *testing.T, c checkStore) {
			exec(t, c.s, `UPDATE watch_rules SET total = total + 2`)
		}, func(checkStore) string { return `watch rule "news": total 4, recount 2` }},
		{"rule unread", func(t *testing.T, c checkStore) {
			exec(t, c.s, `UPDATE watch_rules SET unread = unread + 2`)
		}, func(checkStore) string { return `watch rule "news": unread 2, recount 0` }},
		{"a hit for a missing rule", func(t *testing.T, c checkStore) {
			exec(t, c.s, `INSERT INTO watch_hits(article_id, rule, read) VALUES (?, 'ghost', 0)`, c.ids[1])
		}, func(checkStore) string { return `1 watch hits name rule "ghost", which does not exist` }},
		{"orphan hit", func(t *testing.T, c checkStore) {
			exec(t, c.s, `INSERT INTO watch_hits(article_id, rule, read) VALUES (999, 'news', 0)`)
		}, func(checkStore) string { return "1 watch hits name an article that does not exist" }},
		{"hit read mismatch", func(t *testing.T, c checkStore) {
			exec(t, c.s, `UPDATE watch_hits SET read = 1 - read WHERE article_id = ?`, c.ids[2])
		}, func(checkStore) string { return "1 watch hits disagree with their article's read flag" }},
		// D203: a hit mirrors its article's tier, which the
		// thresholded lanes read from the hit.
		{"hit tier mismatch", func(t *testing.T, c checkStore) {
			exec(t, c.s, `UPDATE watch_hits SET tier = 3 WHERE article_id = ?`, c.ids[2])
		}, func(checkStore) string { return "1 watch hits disagree with their article's tier" }},
		{"invalid key row", func(t *testing.T, c checkStore) {
			exec(t, c.s, `INSERT INTO asset_refs(key, n, owner_feed, size) VALUES ('drr.db', 0, 0, 1)`)
		}, func(checkStore) string { return `asset_refs row "drr.db" is not an asset key` }},
		{"asset_refs.n", func(t *testing.T, c checkStore) {
			exec(t, c.s, `UPDATE asset_refs SET n = n + 1 WHERE key = ?`, c.own)
		}, func(c checkStore) string { return "asset key " + c.own + ": n 3, recount 2" }},
		{"asset_refs.n of a key nothing references", func(t *testing.T, c checkStore) {
			exec(t, c.s, `INSERT INTO asset_refs(key, n, owner_feed, size) VALUES (?, 2, ?, 0)`, assetKey(8), c.a)
		}, func(checkStore) string { return "asset key " + assetKey(8) + ": n 2, recount 0" }},
		{"orphan article_assets row", func(t *testing.T, c checkStore) {
			exec(t, c.s, `INSERT INTO article_assets(article_id, key) VALUES (999, ?)`, c.own)
		}, func(checkStore) string { return "1 article_assets rows name an article that does not exist" }},
		{"article without a body row", func(t *testing.T, c checkStore) {
			exec(t, c.s, `DELETE FROM bodies WHERE id = ?`, c.ids[1])
		}, func(c checkStore) string { return fmt.Sprintf("article %d (feed %d): no body row", c.ids[1], c.b) }},
		{"body row without an article", func(t *testing.T, c checkStore) {
			exec(t, c.s, `INSERT INTO bodies(id, body) SELECT 999, body FROM bodies WHERE id = ?`, c.ids[1])
		}, func(checkStore) string { return "body row 999 has no article" }},
		// The category checks (D136).
		{"branch unread", func(t *testing.T, c checkStore) {
			exec(t, c.s, `UPDATE categories SET unread = unread + 1 WHERE id = ?`, c.shoes)
		}, func(c checkStore) string { return fmt.Sprintf(`category %d "shoes": unread 1, recount 0`, c.shoes) }},
		{"the sentinel's total", func(t *testing.T, c checkStore) {
			exec(t, c.s, `UPDATE categories SET total = total - 1 WHERE id = -1`)
		}, func(checkStore) string { return "No category: total 0, recount 1" }},
		{"a category hit on a missing branch", func(t *testing.T, c checkStore) {
			exec(t, c.s, `INSERT INTO category_hits(article_id, category, read) VALUES (?, 77, 0)`, c.ids[1])
		}, func(checkStore) string { return "1 category hits name branch 77, which does not exist" }},
		{"orphan category hit", func(t *testing.T, c checkStore) {
			exec(t, c.s, `INSERT INTO category_hits(article_id, category, read) VALUES (999, ?, 0)`, c.offers)
		}, func(checkStore) string { return "1 category hits name an article that does not exist" }},
		{"category hit read mismatch", func(t *testing.T, c checkStore) {
			exec(t, c.s, `UPDATE category_hits SET read = 1 - read WHERE article_id = ?`, c.ids[1])
		}, func(checkStore) string { return "1 category hits disagree with their article's read flag" }},
		{"category hit tier mismatch", func(t *testing.T, c checkStore) {
			exec(t, c.s, `UPDATE category_hits SET tier = 0 WHERE article_id = ?`, c.ids[1])
		}, func(checkStore) string { return "1 category hits disagree with their article's tier" }},
		{"orphan sorts row", func(t *testing.T, c checkStore) {
			exec(t, c.s, `INSERT INTO category_sorts(article_id, tv, state, misses) VALUES (999, 0, 1, 0)`)
		}, func(checkStore) string { return "1 category_sorts rows name an article that does not exist" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newCheckStore(t)
			tc.inject(t, c)
			r := checkOf(t, c.s)
			if want := tc.want(c); r.OK() || !strings.Contains(strings.Join(r.Errors, "\n"), want) {
				t.Errorf("errors = %q, want one containing %q", r.Errors, want)
			}
		})
	}
}

// D189: store check recounts each feed's, rule's and category
// row's unread buckets, and checks that they sum to its unread. A bucket
// broken by hand is two errors, the bucket against its recount and the sum
// against unread; --repair rewrites the buckets from the recount, says so,
// and the store checks clean.
func TestCheckRecountsTierBuckets(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		table string
		key   func(feed int, news int64) any
		label func(feed int, news int64) string
		want  Buckets // before the break
	}{
		{"feed", "feeds", func(f int, _ int64) any { return f }, func(f int, _ int64) string { return fmt.Sprintf("feed %d", f) },
			Buckets{1, 0, 0, 1, 0}},
		{"rule", "watch_rules", func(int, int64) any { return "x" }, func(int, int64) string { return `watch rule "x"` },
			Buckets{0, 0, 0, 1, 0}},
		{"branch", "categories", func(_ int, n int64) any { return n }, func(_ int, n int64) string { return fmt.Sprintf(`category %d "news"`, n) },
			Buckets{0, 0, 0, 1, 0}},
		{"No category", "categories", func(int, int64) any { return NoCategory }, func(int, int64) string { return "No category" },
			Buckets{1, 0, 0, 0, 0}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := openT(t, Options{})
			feed := addFeed(t, s, "https://a.example/f")
			setRule(t, s, "x", "title=/x/", 1)
			ids := appendTiered(t, s, 1000, feed, tiered{"x scored", tierOf(TierRead)}, tiered{"unscored", nil})
			news := addCat(t, s, TopLevel, "news")
			applySorts(t, s, treeVersion(t, s), SortVerdict{ID: ids[0], Categories: []int64{news}}, SortVerdict{ID: ids[1]})
			requireClean(t, s)
			key, label := tc.key(feed, news), tc.label(feed, news)
			col := "id"
			if tc.table == "watch_rules" {
				col = "name"
			}
			exec(t, s, `UPDATE `+tc.table+` SET ut2 = ut2 + 1 WHERE `+col+` = ?`, key)

			_, unread := utOf(t, s, tc.table, key)
			want := []string{
				fmt.Sprintf("%s: ut2 1, recount 0", label),
				fmt.Sprintf("%s: ut sum %d, unread %d", label, unread+1, unread),
			}
			if r := checkOf(t, s); !slices.Equal(r.Errors, want) {
				t.Errorf("errors = %q, want %q", r.Errors, want)
			}

			r, err := s.Repair(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if !r.OK() || len(r.Warnings) != 0 {
				var b bytes.Buffer
				_, _ = r.WriteTo(&b)
				t.Fatalf("repair left a finding:\n%s", b.String())
			}
			broken := tc.want
			broken[2]++
			if line := fmt.Sprintf("%s: ut %v → %v", label, broken, tc.want); !slices.Contains(r.Repaired, line) {
				t.Errorf("repaired = %q, want %q", r.Repaired, line)
			}
			if ut, _ := utOf(t, s, tc.table, key); ut != tc.want {
				t.Errorf("ut after the repair = %v, want %v", ut, tc.want)
			}
			requireRecount(t, s, "after the repair")
		})
	}
}

// D189: every write that takes unread articles or hits out of a
// counter moves their tiers' buckets with unread: expiry, a rule's respec, a
// miss that turns an article unsortable, a branch deletion (its orphans going
// to No category with their buckets), the release of unclaimed hits and a feed
// deletion. Each step is checked against the recount, over articles of every
// tier, one of them read.
func TestUnreadReleasesMoveTierBuckets(t *testing.T) {
	s := openT(t, Options{})
	old := addFeed(t, s, "https://r.example/old", func(f *NewFeed) { f.ExpireDays = 1 })
	feed := addFeed(t, s, "https://r.example/f")
	setRule(t, s, "x", "title=/x/", 1)
	every := []tiered{{"x unscored", nil}, {"x skip", tierOf(TierSkip)}, {"x maybe", tierOf(TierMaybe)},
		{"x read", tierOf(TierRead)}, {"x must", tierOf(TierMust)}}
	expiring := appendTiered(t, s, 1000, old, every...)
	ids := appendTiered(t, s, 1000+3*day, feed, append(every, tiered{"x read too", tierOf(TierRead)})...)
	mark(t, s, true, ids[5])
	news := addCat(t, s, TopLevel, "news")
	sub := addCat(t, s, news, "sub")
	tv := treeVersion(t, s)
	var vs []SortVerdict
	for i, id := range append(slices.Clone(expiring), ids...) {
		switch i % 3 {
		case 0:
			vs = append(vs, SortVerdict{ID: id, Categories: []int64{sub}})
		case 1:
			vs = append(vs, SortVerdict{ID: id, Categories: []int64{news}})
		default:
			vs = append(vs, SortVerdict{ID: id})
		}
	}
	applySorts(t, s, tv, vs...)
	requireRecount(t, s, "sorted")
	if ut, _ := utOf(t, s, "watch_rules", "x"); ut != (Buckets{2, 2, 2, 2, 2}) {
		t.Fatalf("premise: rule x ut = %v, want two unread in each bucket", ut)
	}

	if d, _ := expire(t, s, 1000+3*day, ExpireBudget); d != len(expiring) {
		t.Fatalf("premise: expired %d, want %d", d, len(expiring))
	}
	requireRecount(t, s, "expiry")
	if ut, _ := utOf(t, s, "watch_rules", "x"); ut != (Buckets{1, 1, 1, 1, 1}) {
		t.Errorf("rule x after the expiry: ut %v, want one unread in each bucket", ut)
	}
	setRule(t, s, "x", "title=/nothing/", 2)
	requireRecount(t, s, "a rule's respec")
	if ut, n := utOf(t, s, "watch_rules", "x"); ut != (Buckets{}) || n != 0 {
		t.Errorf("rule x after its respec: ut %v, unread %d; want zeros", ut, n)
	}
	for range SortMissLimit {
		recordMisses(t, s, tv, ids[3], ids[4])
	}
	requireRecount(t, s, "unsortable")
	// news's subtree holds sub: its articles lose every hit and go to No
	// category.
	for {
		b := deleteCatBatch(t, s, news, 1)
		requireRecount(t, s, "a branch deletion's batch")
		if b.Done {
			break
		}
	}
	for {
		_, done := releaseBatch(t, s, 2)
		requireRecount(t, s, "a release batch")
		if done {
			break
		}
	}
	if n := queryInt(t, s, `SELECT count(*) FROM category_hits`); n != 0 {
		t.Errorf("%d category hits after the release, want none: no source claims the feed", n)
	}
	mustWrite(t, s, func(tx *Tx) error { _, err := deleteFeedIn(tx, feed); return err })
	requireRecount(t, s, "a feed deletion")
	requireClean(t, s)
}

// The check reads each body's framing, inflating nothing (D74): a body too
// short for a gzip member or without gzip's magic, and a member whose ISIZE
// trailer differs from the row's isize, are each one error naming the
// article and its feed. The isize case moves the feed's cb with it, so the
// body's line is the only error.
func TestCheckReportsADamagedBody(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		damage []string
		want   func(id, feed, isize int64) string
	}{
		{"empty body", []string{`UPDATE bodies SET body = x'' WHERE id = ?`},
			func(id, feed, _ int64) string {
				return fmt.Sprintf("article %d (feed %d): body is not a gzip member (0 bytes)", id, feed)
			}},
		{"20 zero bytes", []string{`UPDATE bodies SET body = x'` + strings.Repeat("00", 20) + `' WHERE id = ?`},
			func(id, feed, _ int64) string {
				return fmt.Sprintf("article %d (feed %d): body is not a gzip member (20 bytes)", id, feed)
			}},
		{"isize off by one", []string{
			`UPDATE articles SET isize = isize + 1 WHERE id = ?`,
			`UPDATE feeds SET cb = cb + 1 WHERE id = (SELECT feed_id FROM articles WHERE id = ?)`,
		}, func(id, feed, isize int64) string {
			return fmt.Sprintf("article %d (feed %d): isize %d, gzip trailer %d", id, feed, isize+1, isize)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newCheckStore(t)
			id := c.ids[1]
			feed := queryInt(t, c.s, `SELECT feed_id FROM articles WHERE id = ?`, id)
			isize := queryInt(t, c.s, `SELECT isize FROM articles WHERE id = ?`, id)
			for _, q := range tc.damage {
				exec(t, c.s, q, id)
			}
			if r := checkOf(t, c.s); !slices.Equal(r.Errors, []string{tc.want(id, feed, isize)}) {
				t.Errorf("errors = %q, want exactly %q", r.Errors, tc.want(id, feed, isize))
			}
		})
	}
}

// A damaged body refuses the repair as a failing integrity_check does (D44,
// D74), writing nothing: not the counter drift it would otherwise fix, not
// gen or rgen. The report is the refusal followed by the body's line.
func TestRepairRefusesWithADamagedBody(t *testing.T) {
	c := newCheckStore(t)
	id := c.ids[1]
	feed := queryInt(t, c.s, `SELECT feed_id FROM articles WHERE id = ?`, id)
	exec(t, c.s, `UPDATE feeds SET total = total + 1 WHERE id = ?`, c.b) // a drift it would otherwise fix
	exec(t, c.s, `UPDATE bodies SET body = x'' WHERE id = ?`, id)
	before, totalBefore := settingsOf(t, c.s), feedRow(t, c.s, c.b).Total
	rr, err := c.s.Repair(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		refusedLine,
		fmt.Sprintf("article %d (feed %d): body is not a gzip member (0 bytes)", id, feed),
	}
	if !slices.Equal(rr.Errors, want) || len(rr.Repaired) != 0 {
		t.Fatalf("Repair = %+v, want errors %q and nothing repaired", rr, want)
	}
	if after := settingsOf(t, c.s); after != before {
		t.Errorf("settings changed %+v → %+v", before, after)
	}
	if total := feedRow(t, c.s, c.b).Total; total != totalBefore {
		t.Errorf("the refused repair rewrote total %d → %d", totalBefore, total)
	}
}

// refusedLine heads the report of a repair its precondition refused.
const refusedLine = "repair refused: integrity_check failed, a body is damaged or an article has no body; nothing was written"

// An article without its body row refuses the repair as a damaged body does
// (D77, Review Focus 1): the body is the article's source of truth (spec
// §3.2) and nothing can recreate it, and the cb a repair recounts sums an
// isize no member vouches for any more. Nothing is written, not the drift it
// would otherwise fix, not gen or rgen; the report is the refusal and the
// article's line.
func TestRepairRefusesOverABodilessArticle(t *testing.T) {
	c := newCheckStore(t)
	id := c.ids[1]
	exec(t, c.s, `UPDATE feeds SET total = total + 1 WHERE id = ?`, c.b) // a drift it would otherwise fix
	exec(t, c.s, `DELETE FROM bodies WHERE id = ?`, id)
	before, totalBefore := settingsOf(t, c.s), feedRow(t, c.s, c.b).Total
	rr, err := c.s.Repair(ctx)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{refusedLine, fmt.Sprintf("article %d (feed %d): no body row", id, c.b)}
	if !slices.Equal(rr.Errors, want) || len(rr.Repaired) != 0 {
		t.Fatalf("Repair = %+v, want errors %q and nothing repaired", rr, want)
	}
	if after := settingsOf(t, c.s); after != before {
		t.Errorf("settings changed %+v → %+v", before, after)
	}
	if total := feedRow(t, c.s, c.b).Total; total != totalBefore {
		t.Errorf("the refused repair rewrote total %d → %d", totalBefore, total)
	}
	if n := queryInt(t, c.s, `SELECT count(*) FROM articles WHERE id = ?`, id); n != 1 {
		t.Error("the refused repair deleted the bodiless article")
	}
}

// A body row whose article does not exist is an error, and the repair deletes
// it (D77, Review Focus 1): a delete removes an article's body in its own
// transaction, so an orphan body is drift, never a pending state, and no
// counter sums it. The re-check is clean and the live bodies are untouched.
func TestRepairDeletesAnOrphanBody(t *testing.T) {
	c := newCheckStore(t)
	exec(t, c.s, `INSERT INTO bodies(id, body) SELECT 999, body FROM bodies WHERE id = ?`, c.ids[1])
	exec(t, c.s, `INSERT INTO bodies(id, body) VALUES (998, x'00')`) // its framing is nobody's: not a refusal
	r := checkOf(t, c.s)
	if want := []string{"body row 998 has no article", "body row 999 has no article"}; !slices.Equal(r.Errors, want) {
		t.Fatalf("errors = %q, want exactly %q", r.Errors, want)
	}
	live := queryStrings(t, c.s, `SELECT id || ' ' || hex(body) FROM bodies WHERE id < 998 ORDER BY id`)
	rr, err := c.s.Repair(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(rr.Repaired, "\n"), "deleted 2 body rows whose article does not exist") {
		t.Errorf("repaired = %q, want the orphan bodies' line", rr.Repaired)
	}
	if !rr.OK() || len(rr.Warnings) != 0 {
		t.Errorf("re-check after the repair = %+v, want clean", rr)
	}
	if n := queryInt(t, c.s, `SELECT count(*) FROM bodies WHERE id IN (998, 999)`); n != 0 {
		t.Errorf("%d orphan bodies survived the repair", n)
	}
	if got := queryStrings(t, c.s, `SELECT id || ' ' || hex(body) FROM bodies ORDER BY id`); !slices.Equal(got, live) {
		t.Error("the repair changed a live article's body")
	}
	requireClean(t, c.s)
}

// A key referenced by live articles with no row is a warning, never an
// error (§3.5: kept, never unlinked).
func TestCheckWarnsOnAReferencedKeyWithNoRow(t *testing.T) {
	c := newCheckStore(t)
	exec(t, c.s, `DELETE FROM asset_refs WHERE key = ?`, c.plain) // size 0: no ab moves
	r := checkOf(t, c.s)
	if !r.OK() || len(r.Warnings) != 1 || r.Warnings[0] != "asset key "+c.plain+" is referenced by 1 articles but has no asset_refs row" {
		t.Errorf("report = %+v, want OK with one warning naming %s", r, c.plain)
	}
}

// An asset_refs row at n = 0 that nothing references is a pending sweep, not
// drift: the commit that zeroed it and the sweep that unlinks it are separate
// transactions (spec §3.3). It is neither an error nor a warning, and its size
// is in no feed's ab.
func TestCheckLeavesAZeroRowToTheSweep(t *testing.T) {
	c := newCheckStore(t)
	exec(t, c.s, `INSERT INTO asset_refs(key, n, owner_feed, size) VALUES (?, 0, ?, 7)`, assetKey(8), c.a)
	requireClean(t, c.s)
}

// An article_assets row or a watch hit naming an article that does not exist
// is an error, and the repair deletes both (D74, the storage-collapse spec
// §2.4): a delete releases its article's rows in its own transaction, so
// either is drift, never a pending state. An orphan article_assets row is no
// reference: n is judged by the live articles' rows alone.
func TestCheckReportsOrphanAssetRowsAndOrphanHits(t *testing.T) {
	c := newCheckStore(t)
	exec(t, c.s, `INSERT INTO article_assets(article_id, key) VALUES (999, ?), (998, ?)`, c.own, c.plain)
	exec(t, c.s, `INSERT INTO watch_hits(article_id, rule, read) VALUES (999, 'news', 0)`)
	r := checkOf(t, c.s)
	errs := strings.Join(r.Errors, "\n")
	for _, want := range []string{
		"2 article_assets rows name an article that does not exist",
		"1 watch hits name an article that does not exist",
	} {
		if !strings.Contains(errs, want) {
			t.Errorf("errors = %q, want one containing %q", r.Errors, want)
		}
	}
	if strings.Contains(errs, "asset key ") {
		t.Errorf("an orphan article_assets row moved a key's recount: %q", r.Errors)
	}

	rr, err := c.s.Repair(ctx)
	if err != nil {
		t.Fatal(err)
	}
	repaired := strings.Join(rr.Repaired, "\n")
	for _, want := range []string{
		"deleted 2 article_assets rows whose article does not exist",
		"deleted 1 watch hits whose rule or article does not exist",
	} {
		if !strings.Contains(repaired, want) {
			t.Errorf("repaired = %q, want a line containing %q", rr.Repaired, want)
		}
	}
	if !rr.OK() || len(rr.Warnings) != 0 {
		t.Errorf("re-check after the repair = %+v, want clean", rr)
	}
	if n := queryInt(t, c.s, `SELECT count(*) FROM article_assets WHERE article_id IN (998, 999)`); n != 0 {
		t.Errorf("%d orphan article_assets rows survived the repair", n)
	}
	if n := queryInt(t, c.s, `SELECT count(*) FROM watch_hits WHERE article_id = 999`); n != 0 {
		t.Errorf("%d orphan hits survived the repair", n)
	}
	requireClean(t, c.s)
}

// Repair fixes every repairable drift at once (D44) and lists each: the feed
// counters, FTS, the hit mirror and orphan hits, orphan article_assets rows,
// asset_refs.n of existing rows (an unreferenced row goes to 0 and is swept)
// and ab; it creates no asset_refs row and bumps gen and rgen.
func TestRepairFixesEveryRepairableDrift(t *testing.T) {
	c := newCheckStore(t)
	unref := assetKey(7)
	writeAsset(t, c.s, unref, []byte("x"))
	exec(t, c.s, `UPDATE feeds SET total = total + 1, unread = unread + 1, cb = cb + 9, ab = ab + 4 WHERE id = ?`, c.b)
	exec(t, c.s, `DELETE FROM articles_fts WHERE rowid = ?`, c.ids[1])
	exec(t, c.s, `INSERT INTO articles_fts(rowid, tf) VALUES (999, 'ghost')`)
	exec(t, c.s, `UPDATE asset_refs SET n = n + 2 WHERE key = ?`, c.own)
	exec(t, c.s, `INSERT INTO asset_refs(key, n, owner_feed, size) VALUES (?, 3, ?, 1)`, unref, c.a)
	exec(t, c.s, `DELETE FROM asset_refs WHERE key = ?`, c.plain)
	exec(t, c.s, `INSERT INTO article_assets(article_id, key) VALUES (999, ?)`, c.own)
	exec(t, c.s, `INSERT INTO watch_hits(article_id, rule, read) VALUES (?, 'ghost', 0), (999, 'news', 0)`, c.ids[1])
	exec(t, c.s, `UPDATE watch_hits SET read = 1 - read WHERE article_id = ?`, c.ids[2])
	exec(t, c.s, `UPDATE watch_rules SET total = total + 5`)
	before := settingsOf(t, c.s)
	r, err := c.s.Repair(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !r.OK() {
		var b bytes.Buffer
		_, _ = r.WriteTo(&b)
		t.Fatalf("repair left errors:\n%s", b.String())
	}
	repaired := strings.Join(r.Repaired, "\n")
	for _, want := range []string{
		fmt.Sprintf("feed %d: total/unread/cb 4/3/", c.b),
		"deleted 2 watch hits whose rule or article does not exist",
		"re-mirrored 1 watch hits from their articles' read flags",
		`watch rule "news": total/unread 7/0 → 2/0`,
		"deleted 1 article_assets rows whose article does not exist",
		"asset key " + c.own + ": n 4 → 2",
		"asset key " + unref + ": n 3 → 0",
		fmt.Sprintf("feed %d: ab 4 → 0", c.b),
		"articles_fts rebuilt (4 rows)",
	} {
		if !strings.Contains(repaired, want) {
			t.Errorf("repaired = %q, want a line containing %q", r.Repaired, want)
		}
	}
	refs := assetRefs(t, c.s)
	if _, ok := refs[unref]; ok {
		t.Error("the unreferenced row survived the repair's sweep")
	}
	if _, ok := refs[c.plain]; ok {
		t.Error("repair created an asset_refs row")
	}
	if len(r.Warnings) != 1 || !strings.Contains(r.Warnings[0], c.plain) {
		t.Errorf("warnings = %q, want the row-less referenced key", r.Warnings)
	}
	after := settingsOf(t, c.s)
	if after.Gen != before.Gen+1 || after.RGen != before.RGen+1 {
		t.Errorf("gen/rgen %d/%d → %d/%d, want each +1", before.Gen, before.RGen, after.Gen, after.RGen)
	}
}

// Repair fixes the five category drifts at once and lists each
// (D136): it deletes the hits whose branch or article is gone,
// re-mirrors every hit's read from its article, rewrites each branch's
// counters (the sentinel's included) from the hits left, and deletes the
// sorts rows whose article is gone. A repair that rewrote a hit moves cgen
// as well as gen and rgen: the lanes changed below their top.
func TestRepairFixesCategoryDrift(t *testing.T) {
	c := newCheckStore(t)
	exec(t, c.s, `UPDATE categories SET total = total + 1, unread = unread + 1 WHERE id = ?`, c.shoes)
	exec(t, c.s, `UPDATE categories SET total = total - 1 WHERE id = -1`)
	exec(t, c.s, `INSERT INTO category_hits(article_id, category, read) VALUES (?, 77, 0), (999, ?, 0)`, c.ids[1], c.offers)
	exec(t, c.s, `UPDATE category_hits SET read = 1 - read WHERE article_id = ?`, c.ids[2])
	exec(t, c.s, `INSERT INTO category_sorts(article_id, tv, state, misses) VALUES (999, 0, 1, 0)`)
	before, cgen := settingsOf(t, c.s), cgenOf(t, c.s)
	r, err := c.s.Repair(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !r.OK() || len(r.Warnings) != 0 {
		var b bytes.Buffer
		_, _ = r.WriteTo(&b)
		t.Fatalf("repair left a finding:\n%s", b.String())
	}
	repaired := strings.Join(r.Repaired, "\n")
	for _, want := range []string{
		"deleted 2 category hits whose branch or article does not exist",
		"re-mirrored 1 category hits from their articles' read flags",
		fmt.Sprintf(`category %d "shoes": total/unread 2/1 → 1/0`, c.shoes),
		"No category: total/unread 0/0 → 1/0",
		"deleted 1 category_sorts rows whose article does not exist",
	} {
		if !strings.Contains(repaired, want) {
			t.Errorf("repaired = %q, want a line containing %q", r.Repaired, want)
		}
	}
	if strings.Contains(repaired, `"offers": total/unread`) {
		t.Errorf("repaired = %q: offers' counters were right once its orphan hit went", r.Repaired)
	}
	after := settingsOf(t, c.s)
	if after.Gen != before.Gen+1 || after.RGen != before.RGen+1 || cgenOf(t, c.s) != cgen+1 {
		t.Errorf("gen/rgen/cgen %d/%d/%d → %d/%d/%d, want each +1", before.Gen, before.RGen, cgen, after.Gen, after.RGen, cgenOf(t, c.s))
	}
	requireClean(t, c.s)
	requireRecount(t, c.s, "after the repair")
}

// A repair that deletes the hits of a branch with no row never leaves a
// sorted article in no lane (D136): one whose last hit went gets
// the No category hit in the same transaction, carrying its read flag, as
// DeleteCategoryBatch's orphans do; one with a hit left, or whose article is
// gone, gets none. The counters are exact after, and cgen moves with gen and
// rgen, as for the repair's other hit rewrites.
func TestRepairMovesOrphanedArticlesToNoCategory(t *testing.T) {
	c := newCheckStore(t)
	// spain holds ids[1] alone, unread: its one hit now names a missing branch.
	exec(t, c.s, `UPDATE category_hits SET category = 77 WHERE article_id = ?`, c.ids[1])
	// ids[0], read, keeps offers and shoes beside a hit on a missing branch.
	exec(t, c.s, `INSERT INTO category_hits(article_id, category, read) VALUES (?, 78, 1), (999, 79, 0)`, c.ids[0])
	before, cgen := settingsOf(t, c.s), cgenOf(t, c.s)
	r, err := c.s.Repair(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !r.OK() || len(r.Warnings) != 0 {
		var b bytes.Buffer
		_, _ = r.WriteTo(&b)
		t.Fatalf("repair left a finding:\n%s", b.String())
	}
	repaired := strings.Join(r.Repaired, "\n")
	for _, want := range []string{
		"deleted 3 category hits whose branch or article does not exist",
		"gave 1 articles left in no branch the No category hit",
		"No category: total/unread 1/0 → 2/1",
	} {
		if !strings.Contains(repaired, want) {
			t.Errorf("repaired = %q, want a line containing %q", r.Repaired, want)
		}
	}
	hits := func(id int64) []string {
		return queryStrings(t, c.s, `SELECT category || ':' || read FROM category_hits WHERE article_id = ? ORDER BY category`, id)
	}
	if got := hits(c.ids[1]); !slices.Equal(got, []string{"-1:0"}) {
		t.Errorf("the orphaned article's hits = %v, want No category's, unread", got)
	}
	if got, want := hits(c.ids[0]), []string{fmt.Sprintf("%d:1", c.offers), fmt.Sprintf("%d:1", c.shoes)}; !slices.Equal(got, want) {
		t.Errorf("the article with hits left = %v, want %v", got, want)
	}
	if got := hits(999); len(got) != 0 {
		t.Errorf("a missing article got hits %v", got)
	}
	after := settingsOf(t, c.s)
	if after.Gen != before.Gen+1 || after.RGen != before.RGen+1 || cgenOf(t, c.s) != cgen+1 {
		t.Errorf("gen/rgen/cgen %d/%d/%d → %d/%d/%d, want each +1", before.Gen, before.RGen, cgen, after.Gen, after.RGen, cgenOf(t, c.s))
	}
	requireSortedHaveHits(t, c.s, "after the repair")
	requireClean(t, c.s)
	requireRecount(t, c.s, "after the repair")
}

// D203: a repair re-mirrors each hit's tier from its article, as
// it does the read flag, says so for each table, and moves tgen: the hits'
// tiered twins are what a thresholded w: or c: lane reads, so its members
// changed. The store checks clean after.
func TestRepairRemirrorsHitTiers(t *testing.T) {
	c := newCheckStore(t)
	exec(t, c.s, `UPDATE watch_hits SET tier = 3 WHERE article_id = ?`, c.ids[2])
	exec(t, c.s, `UPDATE category_hits SET tier = 0 WHERE article_id = ?`, c.ids[1])
	before := settingsOf(t, c.s)
	r, err := c.s.Repair(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !r.OK() || len(r.Warnings) != 0 {
		var b bytes.Buffer
		_, _ = r.WriteTo(&b)
		t.Fatalf("repair left a finding:\n%s", b.String())
	}
	repaired := strings.Join(r.Repaired, "\n")
	for _, want := range []string{
		"re-mirrored 1 watch hits from their articles' tiers",
		"re-mirrored 1 category hits from their articles' tiers",
	} {
		if !strings.Contains(repaired, want) {
			t.Errorf("repaired = %q, want a line containing %q", r.Repaired, want)
		}
	}
	if after := settingsOf(t, c.s); after.TGen != before.TGen+1 {
		t.Errorf("tgen %d → %d, want +1", before.TGen, after.TGen)
	}
	requireClean(t, c.s)
	requireRecount(t, c.s, "after the repair")
	// A repair with no tier to re-mirror leaves tgen.
	tgen := settingsOf(t, c.s).TGen
	if _, err := c.s.Repair(ctx); err != nil {
		t.Fatal(err)
	}
	if got := settingsOf(t, c.s).TGen; got != tgen {
		t.Errorf("a repair with nothing to re-mirror moved tgen %d → %d", tgen, got)
	}
}

// cgen moves only when a repair rewrote a category hit (D136): a
// counter rewrite alone changes no lane's members.
func TestRepairMovesCgenOnlyWhenItRewroteAHit(t *testing.T) {
	c := newCheckStore(t)
	exec(t, c.s, `UPDATE categories SET total = total + 3 WHERE id = ?`, c.offers)
	cgen := cgenOf(t, c.s)
	r, err := c.s.Repair(ctx)
	if err != nil || !r.OK() {
		t.Fatalf("Repair = %+v, %v", r, err)
	}
	if !strings.Contains(strings.Join(r.Repaired, "\n"), fmt.Sprintf(`category %d "offers": total/unread 4/0 → 1/0`, c.offers)) {
		t.Errorf("repaired = %q, want offers' counters", r.Repaired)
	}
	if got := cgenOf(t, c.s); got != cgen {
		t.Errorf("a counter-only repair moved cgen %d → %d", cgen, got)
	}
	exec(t, c.s, `UPDATE category_hits SET read = 1 - read WHERE article_id = ?`, c.ids[0])
	if _, err := c.s.Repair(ctx); err != nil {
		t.Fatal(err)
	}
	if got := cgenOf(t, c.s); got != cgen+1 {
		t.Errorf("a repair that re-mirrored a hit: cgen %d → %d, want +1", cgen, got)
	}
	requireClean(t, c.s)
}

// A branch deletion interrupted between its batches leaves its subtree gone
// with hits left: a state the next deletion of the branch finishes, not
// drift. The check names it, as a warning, once per interrupted deletion
// (the subtree's root), with the hits its subtree still holds; the store
// stays OK, and a repair leaves it as it is (D136).
func TestCheckNamesAnInterruptedCategoryDeletion(t *testing.T) {
	c := newCheckStore(t)
	if b := deleteCatBatch(t, c.s, c.offers, 1); b != (CategoryBatch{Hits: 1}) {
		t.Fatalf("first batch = %+v, want {1 false}", b)
	}
	want := fmt.Sprintf(`category %d "offers" is being deleted (1 hits left in its subtree): deleting it again finishes it`, c.offers)
	r := checkOf(t, c.s)
	if !r.OK() || !slices.Equal(r.Warnings, []string{want}) {
		t.Errorf("report = %+v, want OK with the one warning %q", r, want)
	}
	rr, err := c.s.Repair(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !rr.OK() || !slices.Equal(rr.Warnings, []string{want}) {
		t.Errorf("after a repair = %+v, want OK with the warning kept", rr)
	}
	if b := deleteCatBatch(t, c.s, c.offers, ExpireBudget); b != (CategoryBatch{Hits: 1, Done: true}) {
		t.Fatalf("finishing batch = %+v, want {1 true}", b)
	}
	requireClean(t, c.s)
}

// What a recount cannot fix stays after a repair: a row naming no asset key
// stays an error (it is never unlinked, so the sweep keeps it), and a key live
// articles reference with no asset_refs row stays a warning (repair creates
// no row, §3.5).
func TestRepairLeavesWhatItCannotFix(t *testing.T) {
	c := newCheckStore(t)
	exec(t, c.s, `DELETE FROM asset_refs WHERE key = ?`, c.plain)
	exec(t, c.s, `INSERT INTO asset_refs(key, n, owner_feed, size) VALUES ('../x', 1, 0, 1)`)
	logs := captureSlog(t)
	r, err := c.s.Repair(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Errors) != 1 || r.Errors[0] != `asset_refs row "../x" is not an asset key` {
		t.Errorf("errors after repair = %q, want the row naming no asset key alone", r.Errors)
	}
	if len(r.Warnings) != 1 || r.Warnings[0] != "asset key "+c.plain+" is referenced by 1 articles but has no asset_refs row" {
		t.Errorf("warnings after repair = %q, want the row-less referenced key", r.Warnings)
	}
	refs := assetRefs(t, c.s)
	if _, ok := refs[c.plain]; ok {
		t.Error("repair created an asset_refs row")
	}
	if _, ok := refs["../x"]; !ok {
		t.Error("the sweep deleted the row naming no asset key")
	}
	if !strings.Contains(logs.String(), "asset_refs row is not an asset key; kept, nothing unlinked") {
		t.Errorf("the sweep did not warn about the row it kept:\n%s", logs.String())
	}
}

// breakIndex redefines the partial index articles_unread_id in sqlite_schema
// without rebuilding it, so its entries no longer match the rows it indexes:
// SQL-made damage that PRAGMA integrity_check reports. It returns the store
// reopened, so every connection parses the new definition.
func breakIndex(t *testing.T, s *Store) *Store {
	t.Helper()
	mustWrite(t, s, func(tx *Tx) error {
		for _, q := range []string{
			`PRAGMA writable_schema = ON`,
			`UPDATE sqlite_schema SET sql = 'CREATE INDEX articles_unread_id ON articles(feed_id) WHERE read = 0'
WHERE name = 'articles_unread_id'`,
			`PRAGMA writable_schema = OFF`,
		} {
			if _, err := tx.tx.ExecContext(ctx, q); err != nil {
				return err
			}
		}
		return nil
	})
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	return openAt(t, s.Dir(), Options{})
}

// integrity_check is the one item of the check's list a repair cannot run
// past (D74, the storage-collapse spec §2.4): Check reports its lines, and
// Repair refuses, writing nothing — not even the counter drift it would
// otherwise fix.
func TestRepairRefusesWhenIntegrityCheckFails(t *testing.T) {
	c := newCheckStore(t)
	exec(t, c.s, `UPDATE feeds SET total = total + 1 WHERE id = ?`, c.b) // a drift it would otherwise fix
	s := breakIndex(t, c.s)
	r := checkOf(t, s)
	if r.OK() || !strings.HasPrefix(r.Errors[0], "integrity_check: ") {
		t.Fatalf("Check = %+v, want integrity_check's lines first", r)
	}
	before, totalBefore := settingsOf(t, s), feedRow(t, s, c.b).Total
	rr, err := s.Repair(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if rr.OK() || len(rr.Repaired) != 0 || len(rr.Errors) < 2 ||
		rr.Errors[0] != refusedLine ||
		!strings.HasPrefix(rr.Errors[1], "integrity_check: ") {
		t.Fatalf("Repair = %+v, want the refusal followed by integrity_check's lines", rr)
	}
	if after := settingsOf(t, s); after != before {
		t.Errorf("settings changed %+v → %+v", before, after)
	}
	if total := feedRow(t, s, c.b).Total; total != totalBefore {
		t.Errorf("the refused repair rewrote total %d → %d", totalBefore, total)
	}
}

func TestReportWriteTo(t *testing.T) {
	var b bytes.Buffer
	r := &Report{Errors: []string{"e1"}, Warnings: []string{"w1"}, Repaired: []string{"r1"}}
	if _, err := r.WriteTo(&b); err != nil {
		t.Fatal(err)
	}
	want := "repaired: r1\nerror: e1\nwarning: w1\nstore check: 1 errors, 1 warnings\n"
	if b.String() != want {
		t.Errorf("WriteTo =\n%s\nwant\n%s", b.String(), want)
	}
	b.Reset()
	if _, err := (&Report{}).WriteTo(&b); err != nil || b.String() != "store check: ok (0 warnings)\n" {
		t.Errorf("clean WriteTo = %q, %v", b.String(), err)
	}
}

// The FTS rebuild must leave an index that a read connection which read it
// BEFORE the rebuild still reads correctly, because drr serve's read pool is
// long-lived. After earlier per-row deletes, FTS5's 'delete-all' command
// fails this on a contentless_delete table: the warm connection keeps a
// stale view of the index and its integrity_check reports "fts5: corruption
// found reading blob", whether the rebuilt table is empty or not.
func TestRepairRebuildsFTSUnderAWarmReadConnection(t *testing.T) {
	for _, tc := range []struct {
		name string
		live []string // articles still live after the expiry
	}{
		{"emptied", nil},
		{"non-empty", []string{"c"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := openT(t, Options{})
			feed := addFeed(t, s, "https://a.example/f", func(f *NewFeed) { f.ExpireDays = 1 })
			phase(t, s, 1000, feed, "a", "b")
			if len(tc.live) > 0 {
				phase(t, s, 1000+2*day, feed, tc.live...)
			}
			expire(t, s, 1000+2*day, ExpireBudget) // per-row FTS deletes
			requireClean(t, s)                     // a pooled read connection reads the index
			r, err := s.Repair(ctx)
			if err != nil || !r.OK() {
				t.Fatalf("Repair = %+v, %v", r, err)
			}
			requireClean(t, s)
		})
	}
}

// seedUnreferencedRow gives s one article and an asset_refs row at n = 1 that
// nothing references, with its file, and returns its key: the repair sets the
// row's n to 0, and the sweep that follows unlinks the file and deletes the
// row. Nothing reads through s's read pool.
func seedUnreferencedRow(t *testing.T, s *Store) string {
	t.Helper()
	feed := addFeed(t, s, "https://a.example/f")
	phase(t, s, 1000, feed, "one")
	unref := assetKey(9)
	writeAsset(t, s, unref, []byte("x"))
	exec(t, s, `INSERT INTO asset_refs(key, n, owner_feed, size) VALUES (?, 1, ?, 1)`, unref, feed)
	return unref
}

// onCommit runs fn inside every COMMIT of s's write connection (SQLite's
// commit hook): the moment a write transaction becomes durable, before the
// code after it runs. The write pool is that one connection, kept for the
// store's life. The hook is removed at cleanup.
func onCommit(t *testing.T, s *Store, fn func()) {
	t.Helper()
	set := func(hook sqlite.CommitHookFn) error {
		conn, err := s.db.write.Conn(ctx)
		if err != nil {
			return err
		}
		defer func() { _ = conn.Close() }()
		return conn.Raw(func(dc any) error {
			h, ok := dc.(sqlite.HookRegisterer)
			if !ok {
				return fmt.Errorf("driver connection %T takes no commit hook", dc)
			}
			h.RegisterCommitHook(hook)
			return nil
		})
	}
	if err := set(func() int32 { fn(); return 0 }); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := set(nil); err != nil {
			t.Error(err)
		}
	})
}

// The committed repair's sweep and re-check run on an uncancellable context
// (D50's rule for work after a COMMIT): a caller that leaves the moment the
// repair commits (an operator's ^C) still gets the swept store and the
// report, because the repair itself is already durable. The caller's context
// is cancelled from inside the repair's COMMIT, so it is already cancelled
// when Repair reaches the sweep.
func TestRepairFinishesAfterTheCallerGoesAway(t *testing.T) {
	s := openT(t, Options{})
	unref := seedUnreferencedRow(t, s)
	cctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var commits atomic.Int32
	onCommit(t, s, func() { commits.Add(1); cancel() })

	r, err := s.Repair(cctx)
	if err != nil {
		t.Fatalf("Repair after the caller left: %v", err)
	}
	if commits.Load() == 0 || cctx.Err() == nil {
		t.Fatal("premise: the repair's COMMIT cancels the caller's context")
	}
	if !r.OK() || len(r.Warnings) != 0 || len(r.Repaired) == 0 {
		var b bytes.Buffer
		_, _ = r.WriteTo(&b)
		t.Fatalf("report:\n%s\nwant repairs, no errors, no warnings (the sweep finished)", b.String())
	}
	if _, ok := assetRefs(t, s)[unref]; ok {
		t.Error("the swept row survived: the sweep was cut short")
	}
	p, _ := assetPath(s.Dir(), unref)
	if _, err := os.Stat(p); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the unreferenced file: %v, want it unlinked", err)
	}
	// What makes the above mean something: under the caller's context, the
	// sweep would not have run at all.
	if _, err := s.SweepAssets(cctx); !errors.Is(err, context.Canceled) {
		t.Errorf("premise: a sweep under the cancelled context = %v, want context.Canceled", err)
	}
}

// A sweep that fails after a committed repair loses nothing: Repair returns
// what it rewrote, the re-check still runs, and the failure is a warning. The
// zeroed row stays for the next sweep, which reclaims the file. The unlink
// fails because the key's shard directory is read-only.
func TestRepairKeepsItsListWhenTheSweepFails(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions: a read-only shard cannot make the sweep's unlink fail")
	}
	s := openT(t, Options{})
	unref := seedUnreferencedRow(t, s)
	p, _ := assetPath(s.Dir(), unref)
	shard := filepath.Dir(p)
	if err := os.Chmod(shard, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(shard, 0o750) }) // before TempDir's removal

	r, err := s.Repair(ctx)
	if err != nil {
		t.Fatalf("Repair with a failing sweep = %v, want the report alone", err)
	}
	if !r.OK() || !strings.Contains(strings.Join(r.Repaired, "\n"), "asset key "+unref+": n 1 → 0") {
		t.Errorf("report = %+v, want the repair's list and a clean re-check", r)
	}
	if len(r.Warnings) != 1 || !strings.HasPrefix(r.Warnings[0], "asset sweep after the repair: unlink "+unref+": ") {
		t.Errorf("warnings = %q, want the sweep's unlink failure", r.Warnings)
	}
	if ref, ok := assetRefs(t, s)[unref]; !ok || ref.N != 0 {
		t.Errorf("the zeroed row = %+v, %v; want it kept at n 0 for the next sweep", ref, ok)
	}
	if _, err := os.Stat(p); err != nil {
		t.Errorf("the file the sweep could not unlink: %v", err)
	}
	if err := os.Chmod(shard, 0o750); err != nil {
		t.Fatal(err)
	}
	if n, err := s.SweepAssets(ctx); n != 1 || err != nil {
		t.Errorf("the next sweep = %d, %v; want the row reclaimed", n, err)
	}
	requireClean(t, s)
}

// A re-check that cannot run after a committed repair still returns what the
// repair rewrote, beside the error: the repair is durable, and its list is the
// only record of what the store had wrong. An error line says the re-check
// did not run, so the report can never read as a clean store. The re-check
// is Repair's only read (its precondition and recount run inside its own
// write transaction, and the sweep is a write), so a closed read pool fails
// it alone.
func TestRepairKeepsItsListWhenTheRecheckFails(t *testing.T) {
	s := openT(t, Options{})
	unref := seedUnreferencedRow(t, s)
	if err := s.db.read.Close(); err != nil {
		t.Fatal(err)
	}

	r, err := s.Repair(ctx)
	if err == nil || !strings.Contains(err.Error(), "database is closed") {
		t.Fatalf("Repair with no read pool = %v, want the re-check's error", err)
	}
	if r == nil || len(r.Repaired) == 0 || r.OK() {
		t.Fatalf("report = %+v, want the repair's list and an error line beside the error", r)
	}
	if !strings.Contains(strings.Join(r.Errors, "\n"), "the post-repair check could not run: ") {
		t.Errorf("errors %q do not say the re-check did not run", r.Errors)
	}
	var rows int64
	mustWrite(t, s, func(tx *Tx) error {
		return tx.tx.QueryRowContext(ctx, `SELECT count(*) FROM asset_refs WHERE key = ?`, unref).Scan(&rows)
	})
	if rows != 0 {
		t.Error("the repair or its sweep did not commit")
	}
}

// The check's two id-set statements read articles through the index that
// covers id, never the table (D76, when a table scan read every body page).
func TestPlanCheckIDSets(t *testing.T) {
	t.Parallel()
	s := planStore(t)
	for name, q := range map[string]string{"orphan FTS": orphanFTSSQL, "missing FTS": missingFTSSQL} {
		lines := planLines(t, s, q)
		var covered bool
		for _, l := range lines {
			if l == "SCAN articles" || strings.HasPrefix(l, "SCAN articles ") && !strings.Contains(l, "USING COVERING INDEX articles_feed") {
				t.Errorf("%s: scans the table: %q", name, l)
			}
			covered = covered || strings.Contains(l, "COVERING INDEX articles_feed")
		}
		if !covered {
			t.Errorf("%s: no COVERING INDEX articles_feed line in:\n  %s", name, strings.Join(lines, "\n  "))
		}
	}
}

// The check's body statements (D77) walk bodies by rowid and find the other
// table's row by rowid (articles) or through the covering articles_id_feed,
// never a temp b-tree: the framing join, the bodiless articles, the orphan
// bodies and the repair's delete of them.
func TestPlanCheckBodies(t *testing.T) {
	t.Parallel()
	runPlanRows(t, planStore(t), []planRow{
		{"framing", framingSQL, nil, wantPlan(`SCAN b`, `SEARCH a USING INTEGER PRIMARY KEY \(rowid=\?\)`)},
		{"bodiless articles", bodilessSQL, nil, wantPlan(`SCAN a USING COVERING INDEX articles_id_feed`,
			`CORRELATED SCALAR SUBQUERY \d+`, `SEARCH b USING INTEGER PRIMARY KEY \(rowid=\?\)`)},
		{"orphan bodies", orphanBodiesSQL, nil, wantPlan(`SCAN b`,
			`CORRELATED SCALAR SUBQUERY \d+`, `SEARCH a USING INTEGER PRIMARY KEY \(rowid=\?\)`)},
		{"repair's orphan body delete", repairOrphanBodiesSQL, nil, wantPlan(`SCAN b`,
			`CORRELATED SCALAR SUBQUERY \d+`, `SEARCH a USING INTEGER PRIMARY KEY \(rowid=\?\)`)},
	})
}

// store check lists every staging leftover of any age and removes none (D78).
func TestCheckWarnsAboutLeftovers(t *testing.T) {
	s := openT(t, Options{})
	old := leftoverAt(t, s.Dir(), "df", "df1fc9a9e3edc324.mp4.tmp.780692.247", 30*time.Hour)
	young := leftoverAt(t, s.Dir(), "aa", "aa00000000000000.mp4.tmp.1.2", time.Hour)
	r, err := s.Check(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !r.OK() || len(r.Warnings) != 2 {
		t.Fatalf("report = %+v, want ok with two warnings", r)
	}
	w := strings.Join(r.Warnings, "\n")
	for _, want := range []string{
		"stray atomic-write leftover assets/df/df1fc9a9e3edc324.mp4.tmp.780692.247 (30h",
		"stray atomic-write leftover assets/aa/aa00000000000000.mp4.tmp.1.2 (1h",
	} {
		if !strings.Contains(w, want) || !strings.Contains(w, "removed by --repair once older than 24h)") {
			t.Errorf("warnings = %q, want %q", w, want)
		}
	}
	for _, p := range []string{old, young} {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("Check removed %s", p)
		}
	}
}

// store check --repair sweeps the stale leftovers (D78).
func TestRepairSweepsStaleLeftovers(t *testing.T) {
	s := openT(t, Options{})
	old := leftoverAt(t, s.Dir(), "df", "df1fc9a9e3edc324.mp4.tmp.780692.247", 30*time.Hour)
	young := leftoverAt(t, s.Dir(), "aa", "aa00000000000000.mp4.tmp.1.2", time.Hour)
	r, err := s.Repair(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(r.Repaired, "\n"); !strings.Contains(got, "removed stale atomic-write leftover assets/df/df1fc9a9e3edc324.mp4.tmp.780692.247") {
		t.Errorf("repaired = %q, want the removal listed", r.Repaired)
	}
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Errorf("stale leftover still present: %v", err)
	}
	if _, err := os.Stat(young); err != nil {
		t.Errorf("young leftover removed: %v", err)
	}
	if len(r.Warnings) != 1 || !strings.Contains(r.Warnings[0], "assets/aa/aa00000000000000.mp4.tmp.1.2") {
		t.Errorf("warnings = %q, want only the young leftover", r.Warnings)
	}
}

// A store whose No category row (id -1) is missing is a problem the check
// reports, and a repair recreates the row as migration 7 inserted it before
// it deletes any ghost hit, so a second repair finds nothing to do and the
// sentinel's hits are never deleted and written back on every run
// (D136).
func TestRepairRestoresTheMissingSentinelRow(t *testing.T) {
	c := newCheckStore(t)
	exec(t, c.s, `DELETE FROM categories WHERE id = -1`)
	if r := checkOf(t, c.s); r.OK() || !strings.Contains(strings.Join(r.Errors, "\n"), "the No category row (id -1) is missing") {
		t.Fatalf("check problems = %q, want the missing sentinel row", r.Errors)
	}
	r, err := c.s.Repair(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !r.OK() {
		t.Fatalf("repair left problems: %q", r.Errors)
	}
	if got := strings.Join(r.Repaired, "\n"); !strings.Contains(got, "recreated the No category row") ||
		strings.Contains(got, "deleted") {
		t.Errorf("repaired = %q, want the row recreated and no hit deleted", r.Repaired)
	}
	if got := queryStrings(t, c.s, `SELECT id || ':' || parent || ':' || name FROM categories WHERE id = -1`); !slices.Equal(got, []string{"-1:-1:"}) {
		t.Errorf("the sentinel row = %v, want the migration's", got)
	}
	requireClean(t, c.s)
	requireRecount(t, c.s, "after the first repair")
	r2, err := c.s.Repair(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// The repair's FTS rebuild and gen bumps always run; no category line may.
	if got := strings.ToLower(strings.Join(r2.Repaired, "\n")); strings.Contains(got, "categor") {
		t.Errorf("the second repair did %q, want nothing about categories", r2.Repaired)
	}
	requireClean(t, c.s)
}

// Repair gives the No category hit only to a sorted article (D136,
// design: an unsortable article is in no category lane, No category included,
// and a never-sorted one is in none yet): an article whose only hit was a
// ghost and whose sorts row says pending or unsortable ends in no lane.
func TestRepairGivesNoCategoryOnlyToSortedArticles(t *testing.T) {
	c := newCheckStore(t)
	sorted, unsortable, pending := c.ids[1], c.ids[2], c.ids[3]
	exec(t, c.s, `UPDATE category_hits SET category = 77 WHERE article_id = ?`, sorted)
	exec(t, c.s, `DELETE FROM category_hits WHERE article_id IN (?, ?)`, unsortable, pending)
	exec(t, c.s, `UPDATE category_sorts SET state = 2 WHERE article_id = ?`, unsortable)
	exec(t, c.s, `UPDATE category_sorts SET state = 0 WHERE article_id = ?`, pending)
	exec(t, c.s, `INSERT INTO category_hits(article_id, category, read) VALUES (?, 78, 0), (?, 79, 0)`, unsortable, pending)
	r, err := c.s.Repair(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !r.OK() {
		t.Fatalf("repair left problems: %q", r.Errors)
	}
	hits := func(id int64) []string {
		return queryStrings(t, c.s, `SELECT category || ':' || read FROM category_hits WHERE article_id = ? ORDER BY category`, id)
	}
	if got := hits(sorted); !slices.Equal(got, []string{"-1:0"}) {
		t.Errorf("the sorted article's hits = %v, want No category's", got)
	}
	for name, id := range map[string]int64{"unsortable": unsortable, "never-sorted": pending} {
		if got := hits(id); len(got) != 0 {
			t.Errorf("the %s article's hits = %v, want no lane", name, got)
		}
	}
	if got := strings.Join(r.Repaired, "\n"); !strings.Contains(got, "gave 1 articles left in no branch the No category hit") {
		t.Errorf("repaired = %q, want one article given the hit", r.Repaired)
	}
	requireSortedHaveHits(t, c.s, "after the repair")
	requireRecount(t, c.s, "after the repair")
}

// D137: a source row naming a gone or absent branch, or a feed that is
// absent, or a key with no t:/f: prefix, is a problem the repair deletes, and
// each names the leg that failed.
func TestCheckReportsSourcesOfMissingBranchOrFeed(t *testing.T) {
	c := newCheckStore(t)
	exec(t, c.s, `INSERT INTO category_sources(src, category) VALUES ('t:ghost', 99), ('f:777', ?), ('t:fine', ?), ('x:odd', ?)`, c.offers, c.offers, c.offers)
	exec(t, c.s, `INSERT INTO categories(id, parent, name, gone) VALUES (50, -1, 'dead', 1)`)
	exec(t, c.s, `INSERT INTO category_sources(src, category) VALUES ('t:dead', 50)`)
	r, err := c.s.Check(ctx)
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(r.Errors, "\n")
	for _, want := range []string{`category source "t:ghost" names branch 99, which is not live`, `category source "f:777" names feed 777, which does not exist`, `category source "t:dead" names branch 50, which is not live`, `category source "x:odd" is neither a tag (t:) nor a feed (f:) key`} {
		if !strings.Contains(joined, want) {
			t.Errorf("check errors %q lack %q", r.Errors, want)
		}
	}
	if strings.Contains(joined, `"f:777" names branch`) {
		t.Errorf("the feed leg's problem named the live branch: %q", r.Errors)
	}
	if strings.Contains(joined, "t:fine") {
		t.Errorf("check flagged a healthy source: %q", r.Errors)
	}
	rr, err := c.s.Repair(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(rr.Repaired, "\n"), "deleted 4 category_sources rows") {
		t.Errorf("repaired = %q, want the four sources deleted", rr.Repaired)
	}
	if got := queryStrings(t, c.s, `SELECT src FROM category_sources`); !slices.Equal(got, []string{"t:fine"}) {
		t.Errorf("sources after the repair = %v, want only t:fine", got)
	}
	rr, err = c.s.Repair(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(strings.Join(rr.Repaired, "\n"), "category_sources") {
		t.Errorf("a second repair found sources again: %q", rr.Repaired)
	}
}

// D138: a category_sources row held by the tree (-1) is a live claim,
// no store check problem, and the repair keeps it.
func TestCheckTreatsTheTreeAsALiveHolder(t *testing.T) {
	c := newCheckStore(t)
	mustWrite(t, c.s, func(tx *Tx) error {
		_, err := tx.SetRootSources(ctx, &[]string{"english"}, &[]int64{int64(c.b)})
		return err
	})
	exec(t, c.s, `INSERT INTO category_sources(src, category) VALUES ('t:raw', -1)`)
	requireClean(t, c.s)
	r, err := c.s.Repair(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(strings.Join(r.Repaired, "\n"), "category_sources") {
		t.Errorf("the repair deleted the tree's sources: %q", r.Repaired)
	}
	want := []string{fmt.Sprintf("f:%d", c.b), "t:english", "t:raw"}
	if got := queryStrings(t, c.s, `SELECT src FROM category_sources WHERE category = -1 ORDER BY src`); !slices.Equal(got, want) {
		t.Errorf("the tree's sources after the repair = %v, want %v", got, want)
	}
}
