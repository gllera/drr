package engine

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"strings"
)

// Article returns one article's full record, decoded from its body; ok is
// false when no row has that id.
func (t *Tx) Article(ctx context.Context, id int64) (ArticleData, bool, error) {
	var m []byte
	err := t.tx.QueryRowContext(ctx, bodySQL, id).Scan(&m)
	if errors.Is(err, sql.ErrNoRows) {
		return ArticleData{}, false, nil
	}
	if err != nil {
		return ArticleData{}, false, err
	}
	ad, _, err := decodeMember(m)
	if err != nil {
		return ArticleData{}, false, fmt.Errorf("article %d: %w", id, err)
	}
	return ad, true, nil
}

// ArticleQuery is one `drr art` listing (srr cmd_art.go semantics).
type ArticleQuery struct {
	// FeedIDs nil means every feed; non-nil (even empty) means only these —
	// the caller resolves -i and the exact-tag -g into it.
	FeedIDs []int
	// Limit caps the page; a page is never longer, and ≤ 0 gives an empty
	// page (srr's rule).
	Limit int
	// Before is an exclusive id cursor: the page holds ids below it.
	Before *int64
	// Since and Until bound fetched_at to [Since, Until).
	Since, Until *int64
	// Needle is an already-Fold()ed substring the folded title must contain;
	// "" filters nothing.
	Needle string
}

// ListedArticle is one listed article: its id and full record.
type ListedArticle struct {
	ID int64
	ArticleData
}

// ArticlePage is one listing page.
type ArticlePage struct {
	// Articles is the page, newest first, each decoded from its body.
	Articles []ListedArticle
	// Total counts the matches in the whole window, ignoring Before and
	// Limit.
	Total int
	// NextCursor is the page's last id iff it is above 0 and the page is
	// full (srr's rule, cmd_art.go): id 0 is the lowest id, so a cursor at it
	// could only yield an empty page.
	NextCursor *int64
}

// listSQL scans the rows' SQL half only: a body is read for the page's rows
// alone (bodySQL), never for every match Total counts.
const listSQL = `SELECT id, feed_id, fetched_at, coalesce(published, 0), coalesce(title, ''), coalesce(lang, '')
FROM articles
WHERE (?1 OR feed_id IN (SELECT value FROM json_each(?2)))
  AND (?3 IS NULL OR fetched_at >= ?3) AND (?4 IS NULL OR fetched_at < ?4)
ORDER BY id DESC`

// ListArticles lists articles newest first: the feed filter and the
// fetched_at window in SQL, the folded-title substring in Go, Total over the
// whole window, the page below Before up to Limit, each page row's body read
// and decoded for the full record. A page row whose body will not decode is
// listed from its row (no link or content) with a warning.
func (t *Tx) ListArticles(ctx context.Context, q ArticleQuery) (ArticlePage, error) {
	page := ArticlePage{Articles: []ListedArticle{}}
	type pageRow struct {
		ad ArticleData
		id int64
	}
	var picked []pageRow
	rows, err := t.tx.QueryContext(ctx, listSQL, q.FeedIDs == nil, jsonInts(q.FeedIDs), nullInt(q.Since), nullInt(q.Until))
	if err != nil {
		return page, err
	}
	defer rows.Close()
	for rows.Next() {
		var r pageRow
		if err := rows.Scan(&r.id, &r.ad.FeedID, &r.ad.FetchedAt, &r.ad.Published, &r.ad.Title, &r.ad.Lang); err != nil {
			return page, err
		}
		if q.Needle != "" && !strings.Contains(Fold(r.ad.Title), q.Needle) {
			continue
		}
		page.Total++
		if (q.Before != nil && r.id >= *q.Before) || len(picked) >= q.Limit {
			continue
		}
		picked = append(picked, r)
	}
	if err := rows.Close(); err != nil {
		return page, err
	}
	if err := rows.Err(); err != nil {
		return page, err
	}
	if len(picked) > 0 {
		// Compiled once for the page: the driver has no statement cache.
		readBody, err := t.tx.PrepareContext(ctx, bodySQL)
		if err != nil {
			return page, err
		}
		defer readBody.Close()
		for _, r := range picked {
			var m []byte
			if err := readBody.QueryRowContext(ctx, r.id).Scan(&m); err != nil {
				return page, err
			}
			ad, _, err := decodeMember(m)
			if err != nil {
				slog.Warn("article member unreadable; listed from its row", "article", r.id, "feed", r.ad.FeedID, "error", err)
				ad = r.ad
			}
			page.Articles = append(page.Articles, ListedArticle{ID: r.id, ArticleData: ad})
		}
	}
	if n := len(picked); n > 0 && n == q.Limit && picked[n-1].id > 0 {
		last := picked[n-1].id
		page.NextCursor = &last
	}
	return page, nil
}

func nullInt(p *int64) any {
	if p == nil {
		return nil
	}
	return *p
}

// Located is Body's answer for an id (spec §3.5).
type Located uint8

// The three answers.
const (
	// Missing: no row, and the id was never allocated (404).
	Missing Located = iota
	// Found: the row exists; Body returns its bytes.
	Found
	// Gone: no row, but the id was allocated once (410).
	Gone
)

// bodySQL reads a row's body by rowid (plan_test.go pins the rowid lookup).
const bodySQL = `SELECT body FROM articles WHERE id = ?`

// Body returns id's body — its gzip member, the bytes /api/article serves —
// read inside the caller's read transaction (D74, the storage-collapse spec
// §2.2). A missing row is Gone when id ≤ LastID (it existed: 410) and Missing
// above it (404), which is also every id on an empty store (LastID −1) and
// any negative id (spec §3.5).
func (t *Tx) Body(ctx context.Context, id int64) ([]byte, Located, error) {
	var m []byte
	err := t.tx.QueryRowContext(ctx, bodySQL, id).Scan(&m)
	if err == nil {
		return m, Found, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, Missing, err
	}
	last, err := t.LastID(ctx)
	if err != nil {
		return nil, Missing, err
	}
	if id >= 0 && id <= last {
		return nil, Gone, nil
	}
	return nil, Missing, nil
}
