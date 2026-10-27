package main

import (
	"context"
	"fmt"
	"math"
	"path/filepath"
	"slices"
	"testing"

	"drr/engine"
)

// D184: a deal another feed already stored arrives read, through
// whole fetch cycles over a real store, real feed servers and the fake
// Messages API: the deals transform with dedup: on the product and the
// price, the lamp posts (lampItem, lamp2Item) both answered as one offer of
// "Lamp LED" at "10,83€", so they share a key.

// dedupTestSpec is aiTestSpec with dedup: on the offer's product and price.
const dedupTestSpec = aiTestSpec + "dedup: [offers.product, offers.price]\n"

// listedByFeed is the stored articles with their ids and read flags, by feed
// id and link.
func listedByFeed(t *testing.T) map[int]map[string]engine.ListedArticle {
	t.Helper()
	out := map[int]map[string]engine.ListedArticle{}
	if err := withDB(false, func(ctx context.Context, db *DB) error {
		page, err := db.Tx().ListArticles(ctx, engine.ArticleQuery{Limit: math.MaxInt})
		for _, a := range page.Articles {
			if out[a.FeedID] == nil {
				out[a.FeedID] = map[string]engine.ListedArticle{}
			}
			out[a.FeedID][a.Link] = a
		}
		return err
	}); err != nil {
		t.Fatalf("list articles: %v", err)
	}
	return out
}

// feedCounts is a feed's stored total and unread counters.
func feedCounts(t *testing.T, id int) (total, unread int) {
	t.Helper()
	if err := withDB(false, func(ctx context.Context, db *DB) error {
		f, err := db.FeedByID(ctx, id)
		if err == nil {
			total, unread = f.Total, f.Unread
		}
		return err
	}); err != nil {
		t.Fatalf("feed %d: %v", id, err)
	}
	return total, unread
}

// dedupFeeds seeds two #ai feeds, A and B, over spec, with the fake API and
// the key in place.
func dedupFeeds(t *testing.T, spec string) (feeds *aiFeeds, a, b *Feed, dir string) {
	t.Helper()
	db, dir := setupTestDB(t)
	allowLoopback(t)
	putTransform(t, "deals", spec)
	api := newFakeMessages(t, dealsAnswers)
	useAIKey(t, api.srv.URL)
	feeds = newAIFeeds(t)
	a = &Feed{Title: "A", URL: feeds.url("/a"), Pipe: []string{"#ai name=deals", "#default"}}
	b = &Feed{Title: "B", URL: feeds.url("/b"), Pipe: []string{"#ai name=deals", "#default"}}
	seedFeed(t, db, a)
	seedFeed(t, db, b)
	return feeds, a, b, dir
}

// A copy of A's deal in B, the next cycle, is stored read with one INFO line
// naming B, the copy and A's article; A's stays unread, and B's counters
// count the copy as read: B holds the copy and an unread plain post.
func TestFetchStoresAnotherFeedsDealRead(t *testing.T) {
	feeds, a, b, _ := dedupFeeds(t, dedupTestSpec)
	feeds.set("/a", rssOf(lampItem, notesItem))
	feeds.set("/b", rssOf())
	runAICycle(t)

	logs := captureLogs(t)
	feeds.set("/b", rssOf(lampItem, plainItem))
	runAICycle(t)

	got := listedByFeed(t)
	first, copied := got[a.id]["https://e.example/lamp"], got[b.id]["https://e.example/lamp"]
	if first.Read || !copied.Read {
		t.Fatalf("A's lamp read %v, B's copy read %v; want the first unread and the copy read", first.Read, copied.Read)
	}
	if plain := got[b.id]["https://e.example/plain"]; plain.Read {
		t.Error("B's plain post is read, want unread: it has no key")
	}
	if total, unread := feedCounts(t, b.id); total != 2 || unread != 1 {
		t.Errorf("B total/unread = %d/%d, want 2/1", total, unread)
	}
	if total, unread := feedCounts(t, a.id); total != 2 || unread != 2 {
		t.Errorf("A total/unread = %d/%d, want 2/2", total, unread)
	}
	if logLine(logs, "stored read", fmt.Sprintf("feed.id=%d", b.id), fmt.Sprintf("article=%d", copied.ID),
		fmt.Sprintf("earlier=%d", first.ID)) == "" {
		t.Errorf("no INFO line names B, its copy %d and A's %d:\n%s", copied.ID, first.ID, logs)
	}
}

// A feed's own repeat of a deal (back in stock) is not marked: A's second
// lamp post, with the same key, is stored unread beside the first.
func TestFetchKeepsAFeedsOwnRepeatUnread(t *testing.T) {
	feeds, a, _, _ := dedupFeeds(t, dedupTestSpec)
	feeds.set("/a", rssOf(lampItem))
	feeds.set("/b", rssOf())
	runAICycle(t)
	feeds.set("/a", rssOf(lamp2Item, lampItem))
	runAICycle(t)

	got := listedByFeed(t)[a.id]
	for _, link := range []string{"https://e.example/lamp", "https://e.example/lamp2"} {
		if l, ok := got[link]; !ok || l.Read {
			t.Errorf("%s: stored %v, read %v; want it stored unread", link, ok, l.Read)
		}
	}
	if total, unread := feedCounts(t, a.id); total != 2 || unread != 2 {
		t.Errorf("A total/unread = %d/%d, want 2/2", total, unread)
	}
}

// A feed's own repost is not marked even when another feed holds the deal:
// A stores the lamp, B's copy is stored read, then A reposts it (lamp2, the
// same key) and B does too; both reposts are stored unread, and only B's
// first copy is read.
func TestFetchKeepsAFeedsOwnRepostUnreadAfterAnotherFeedsCopy(t *testing.T) {
	feeds, a, b, _ := dedupFeeds(t, dedupTestSpec)
	feeds.set("/a", rssOf(lampItem))
	feeds.set("/b", rssOf())
	runAICycle(t)
	feeds.set("/b", rssOf(lampItem))
	runAICycle(t)
	feeds.set("/a", rssOf(lamp2Item, lampItem))
	runAICycle(t)
	feeds.set("/b", rssOf(lamp2Item, lampItem))
	runAICycle(t)

	got := listedByFeed(t)
	for _, c := range []struct {
		name string
		feed int
		link string
		read bool
	}{
		{"A's lamp", a.id, "https://e.example/lamp", false},
		{"B's copy", b.id, "https://e.example/lamp", true},
		{"A's repost", a.id, "https://e.example/lamp2", false},
		{"B's repost", b.id, "https://e.example/lamp2", false},
	} {
		if l, ok := got[c.feed][c.link]; !ok || l.Read != c.read {
			t.Errorf("%s: stored %v, read %v; want stored, read %v", c.name, ok, l.Read, c.read)
		}
	}
	if total, unread := feedCounts(t, a.id); total != 2 || unread != 2 {
		t.Errorf("A total/unread = %d/%d, want 2/2", total, unread)
	}
	if total, unread := feedCounts(t, b.id); total != 2 || unread != 1 {
		t.Errorf("B total/unread = %d/%d, want 2/1", total, unread)
	}
}

// Past the window, and for a transform without dedup:, nothing is marked: a
// first copy whose row is 8 days old marks no copy, and the cycle end prunes
// that row; a transform without dedup: stores no row at all.
func TestFetchDedupNeedsTheWindowAndTheKey(t *testing.T) {
	for _, c := range []struct {
		name, spec string
		age        bool
	}{
		{"past the window", dedupTestSpec, true},
		{"no dedup:", aiTestSpec, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			feeds, a, b, dir := dedupFeeds(t, c.spec)
			feeds.set("/a", rssOf(lampItem))
			feeds.set("/b", rssOf())
			runAICycle(t)
			if c.age {
				if err := storeExec(filepath.Join(dir, engine.FileName),
					`UPDATE dedup_keys SET fetched_at = fetched_at - ?`, engine.DedupWindow+86400); err != nil {
					t.Fatal(err)
				}
			}
			feeds.set("/b", rssOf(lampItem))
			runAICycle(t)

			got := listedByFeed(t)
			if l := got[b.id]["https://e.example/lamp"]; l.Read {
				t.Errorf("B's lamp is read, want unread")
			}
			if l := got[a.id]["https://e.example/lamp"]; l.Read {
				t.Errorf("A's lamp is read, want unread")
			}
			// The aged row went at the second cycle's end, which prunes
			// past the window; B's own is a day old.
			var want []int64
			if c.age {
				want = []int64{got[b.id]["https://e.example/lamp"].ID}
			}
			if rows := dedupRows(t); !slices.Equal(rows, want) {
				t.Errorf("dedup rows %v, want %v", rows, want)
			}
		})
	}
}

// dedupRows is the article ids of the stored dedup rows, ascending.
func dedupRows(t *testing.T) []int64 {
	t.Helper()
	other, conn := lockConn(t)
	defer other.Close()
	defer conn.Close()
	rows, err := conn.QueryContext(ctx, `SELECT article_id FROM dedup_keys ORDER BY article_id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		out = append(out, id)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}
