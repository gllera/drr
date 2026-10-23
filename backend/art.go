package main

import (
	"context"
	"fmt"
	"slices"

	"drr/engine"
)

// The article listing (step-2 design §1.4): the articles table behind
// DB.queryArticles, which `drr art` and the MCP tool share (listArticles).

// queryArticles adapts one resolved `drr art` query to Tx.ListArticles: -i
// and the exact-tag -g resolve to a feed-id set (nil when neither is given),
// the article id is the result's x, and next_cursor follows the engine's
// (srr's) rule. needle is the folded title query, "" for none.
func (db *DB) queryArticles(ctx context.Context, q artQuery, needle string) (*articlesOutput, error) {
	eq := engine.ArticleQuery{Limit: q.limit, Since: q.since, Until: q.until, Needle: needle, Unread: q.unread, Saved: q.saved}
	if len(q.excludeIDs) > 0 || len(q.excludeTags) > 0 {
		feeds, err := db.Feeds(ctx)
		if err != nil {
			return nil, err
		}
		ids, err := excludeFeeds(feeds, q)
		if err != nil {
			return nil, err
		}
		eq.FeedIDs = ids
	} else if len(q.ids) > 0 || len(q.tags) > 0 {
		eq.FeedIDs = append([]int{}, q.ids...)
		var feeds map[int]*Feed
		if len(q.tags) > 0 {
			var err error
			if feeds, err = db.Feeds(ctx); err != nil {
				return nil, err
			}
		}
		for _, tag := range q.tags {
			for id, ch := range feeds {
				if ch.Tag == tag {
					eq.FeedIDs = append(eq.FeedIDs, id)
				}
			}
		}
	}
	if q.category != nil {
		if err := checkCategory(ctx, db, *q.category); err != nil {
			return nil, err
		}
		eq.Category = q.category
	}
	if q.after != nil {
		a := int64(*q.after)
		eq.After = &a
	}
	if q.before != nil {
		b := int64(*q.before)
		eq.Before = &b
	}
	page, err := db.Tx().ListArticles(ctx, eq)
	if err != nil {
		return nil, err
	}
	out := &articlesOutput{Articles: make([]articleResult, 0, len(page.Articles)), Total: page.Total}
	for _, a := range page.Articles {
		out.Articles = append(out.Articles, articleResult{ArticleData: a.ArticleData, Idx: int(a.ID), Read: a.Read, Saved: a.Saved})
	}
	if page.NextCursor != nil {
		c := int(*page.NextCursor)
		out.NextCursor = &c
	}
	return out, nil
}

// excludeFeeds resolves a query carrying exclusions into its feed-id set,
// sorted ascending and never nil (D94 §2): the selected feeds (ids plus the
// feeds carrying a tag, or every feed when neither is given) minus the
// excluded ones. Exclusion wins; an exclusion naming no feed is refused, since
// a silent no-op would inflate a summary unseen. An empty result is a valid
// empty selection.
func excludeFeeds(feeds map[int]*Feed, q artQuery) ([]int, error) {
	drop := make(map[int]bool, len(q.excludeIDs))
	for _, id := range q.excludeIDs {
		if feeds[id] == nil {
			return nil, fmt.Errorf("exclude_feed_ids: no feed has id %d", id)
		}
		drop[id] = true
	}
	for _, tag := range q.excludeTags {
		found := false
		for id, ch := range feeds {
			if ch.Tag == tag {
				drop[id], found = true, true
			}
		}
		if !found {
			return nil, fmt.Errorf("exclude_tags: no feed carries tag %q", tag)
		}
	}
	pick := make(map[int]bool)
	if len(q.ids) == 0 && len(q.tags) == 0 {
		for id := range feeds {
			pick[id] = true
		}
	}
	for _, id := range q.ids {
		pick[id] = true
	}
	for _, tag := range q.tags {
		for id, ch := range feeds {
			if ch.Tag == tag {
				pick[id] = true
			}
		}
	}
	ids := []int{}
	for id := range pick {
		if !drop[id] {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	return ids, nil
}

// checkCategory refuses a category filter naming a branch that does not exist:
// an empty page would read as "nothing there" when the id was a mistake
// (a removed branch, a typo). -1 is the No category bucket and always exists.
func checkCategory(ctx context.Context, db *DB, id int64) error {
	if id == engine.NoCategory {
		return nil
	}
	cats, err := db.Categories(ctx)
	if err != nil {
		return err
	}
	for _, c := range cats {
		if c.ID == id {
			return nil
		}
	}
	return fmt.Errorf("category_id: no category has id %d (-1 lists the articles in none)", id)
}
