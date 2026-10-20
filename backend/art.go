package main

import (
	"context"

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
	if len(q.ids) > 0 || len(q.tags) > 0 {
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
