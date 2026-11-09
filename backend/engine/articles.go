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
// false when no body row has that id (no article, or the bodiless article
// store check reports).
func (t *Tx) Article(ctx context.Context, id int64) (ArticleData, bool, error) {
	var m []byte
	err := t.tx.QueryRowContext(ctx, bodySQL, id).Scan(&m)
	if errors.Is(err, sql.ErrNoRows) {
		return ArticleData{}, false, nil
	}
	if err != nil {
		return ArticleData{}, false, err
	}
	ad, _, err := DecodeMember(m)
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
	// After is an exclusive lower id bound: only ids above it, counted in
	// Total (unlike Before).
	After *int64
	// Since and Until bound fetched_at to [Since, Until).
	Since, Until *int64
	// Needle is an already-Fold()ed substring the folded title must contain;
	// "" filters nothing.
	Needle string
	// Unread keeps only the unread articles (read = 0); Saved only the saved
	// ones (saved IS NOT NULL). Both together keep the saved unread ones;
	// neither filters nothing (D93).
	Unread, Saved bool
	// Category, when set, keeps only the articles holding a hit in that
	// branch (a branch's hits include its sub-branches', rolled up at sort
	// time) or, for NoCategory, the unsorted ones (D136). It
	// intersects with every other filter.
	Category *int64
	// MinTier keeps only the articles with tier >= MinTier, an unscored one
	// never (D189); 0 filters nothing, and ListArticles refuses a
	// value outside 0..3.
	MinTier int
}

// ListedArticle is one listed article: its id, its read and saved flags
// (D93), and its full record.
type ListedArticle struct {
	ID int64
	// Read and Saved are the row's flags: read = 1, saved IS NOT NULL.
	Read, Saved bool
	// Tier is the row's relevance tier, nil: unscored (D189).
	Tier *int
	ArticleData
}

// ArticlePage is one listing page.
type ArticlePage struct {
	// Articles is the page, newest first, each decoded from its body.
	Articles []ListedArticle
	// Total counts the matches in the whole window (After included), ignoring
	// Before and Limit.
	Total int
	// NextCursor is the page's last id iff it is above 0 and the page is
	// full (srr's rule, cmd_art.go): id 0 is the lowest id, so a cursor at it
	// could only yield an empty page.
	NextCursor *int64
}

// listKind names one of ListArticles' statements.
type listKind uint8

// The three.
const (
	// listCount is Total when Needle is "".
	listCount listKind = iota
	// listIDs is the page's ids when Needle is "".
	listIDs
	// listScan reads id and title over the window when Needle is set, so Go
	// can count and pick the folded-title matches.
	listScan
)

// listKinds is each kind's name and select list, one table so they cannot
// drift.
var listKinds = [...]struct{ name, cols string }{
	listCount: {"count", `count(*)`},
	listIDs:   {"page ids", `id`},
	listScan:  {"needle scan", `id, coalesce(title, '')`},
}

func (k listKind) String() string { return listKinds[k].name }

// listStatement builds q's statement of kind and its arguments from the
// predicates q gives (D76): no `?1 OR ...` or `? IS NULL OR ...` form, which
// would block every index. The flags are the literals `read = 0` and `saved IS
// NOT NULL` (D93): a bound `read = ?` hides the partial indexes at prepare
// time (TestPlanGateRejectsInvertedJoins). The first case that applies wins,
// so the switch order matters:
//   - saved: FROM articles INDEXED BY articles_saved, saved IS NOT NULL, and
//     every other filter (the feed set, read = 0, the window) tested on the
//     row. The saved set is a read-later queue filled by hand (the reader's
//     saved lane shows its first SavedCap), so it is the smallest start
//     whatever else is set; it wins even over a window, whose range would
//     read every row fetched in it (the whole table for a window from 0) to
//     find a few saved ones;
//   - a window: FROM articles INDEXED BY articles_feed_fetched, feed_id IN
//     the feed set (every feed when FeedIDs is nil), fetched_at tested
//     itself, never as an id range (an imported store's fetched_at may dip);
//     read = 0, when given, tested on the row;
//   - unread with a feed set: FROM articles INDEXED BY articles_unread,
//     feed_id IN the feed set, the partial index proving read = 0;
//   - a feed set: FROM articles INDEXED BY articles_feed, feed_id IN the feed
//     set;
//   - unread without either: FROM articles INDEXED BY articles_unread_id,
//     read = 0 (the partial index holds the unread rows alone, in id order,
//     so the page ids stop at the LIMIT and the needle scan reads the unread
//     rows' titles only);
//   - the count without any: FROM articles INDEXED BY articles_id_feed, no
//     predicate (SQLite's whole-table count ignores the hint and takes the
//     narrowest index);
//   - the page ids without any: FROM articles INDEXED BY articles_id_feed, no
//     predicate (the covering index walk stops at the LIMIT); the needle scan
//     without any: FROM articles NOT INDEXED (it reads title), the one shape
//     that walks the whole table.
//
// A set Category adds `id IN (SELECT article_id FROM category_hits INDEXED BY
// category_lane WHERE category = ?)` to whichever case applies (NoCategory is
// the hits' own -1), without changing the case.
//
// Every kind adds After as id > ?, so Total and the needle scan count it;
// listIDs also adds Before as id < ?. TestListArticlesPlans pins every shape.
func listStatement(q ArticleQuery, kind listKind) (string, []any) {
	window := q.Since != nil || q.Until != nil
	var from string
	switch {
	case q.Saved:
		from = `articles INDEXED BY articles_saved`
	case window:
		from = `articles INDEXED BY articles_feed_fetched`
	case q.FeedIDs != nil && q.Unread:
		from = `articles INDEXED BY articles_unread`
	case q.FeedIDs != nil:
		from = `articles INDEXED BY articles_feed`
	case q.Unread:
		from = `articles INDEXED BY articles_unread_id`
	case kind == listCount, kind == listIDs:
		from = `articles INDEXED BY articles_id_feed`
	default:
		from = `articles NOT INDEXED`
	}
	var where []string
	var args []any
	if q.Saved {
		where = append(where, `saved IS NOT NULL`)
	}
	switch {
	case q.FeedIDs != nil:
		where, args = append(where, `feed_id IN (SELECT value FROM json_each(?))`), append(args, jsonInts(q.FeedIDs))
	case window && !q.Saved:
		// articles_feed_fetched leads with feed_id: every feed is ranged.
		where = append(where, `feed_id IN (SELECT id FROM feeds)`)
	}
	if q.Category != nil {
		// The branch's hits drive a subquery on category_lane; the FROM above is
		// unchanged, so each case keeps its plan and only tests id in the set.
		where, args = append(where, `id IN (SELECT article_id FROM category_hits INDEXED BY category_lane WHERE category = ?)`), append(args, *q.Category)
	}
	if q.Unread {
		where = append(where, `read = 0`)
	}
	if q.Since != nil {
		where, args = append(where, `fetched_at >= ?`), append(args, *q.Since)
	}
	if q.Until != nil {
		where, args = append(where, `fetched_at < ?`), append(args, *q.Until)
	}
	if q.MinTier > 0 {
		where, args = append(where, `tier >= ?`), append(args, q.MinTier)
	}
	if q.After != nil {
		where, args = append(where, `id > ?`), append(args, *q.After)
	}
	if kind == listIDs && q.Before != nil {
		where, args = append(where, `id < ?`), append(args, *q.Before)
	}
	var b strings.Builder
	b.WriteString(`SELECT ` + listKinds[kind].cols)
	b.WriteString(` FROM ` + from)
	if len(where) > 0 {
		b.WriteString(` WHERE ` + strings.Join(where, ` AND `))
	}
	if kind != listCount {
		b.WriteString(` ORDER BY id DESC`)
	}
	if kind == listIDs {
		b.WriteString(` LIMIT ?`)
		args = append(args, q.Limit)
	}
	return b.String(), args
}

// listRowSQL reads one page row by rowid: the fields an unreadable body is
// listed from, the read and saved flags (D93), and the body from its bodies
// row (D77), NULL when the row has none, which lists it from its row like any
// unreadable body.
const listRowSQL = `SELECT a.feed_id, a.fetched_at, coalesce(a.published, 0), coalesce(a.title, ''), coalesce(a.lang, ''),
a.read, a.saved IS NOT NULL, a.tier, b.body
FROM articles a NOT INDEXED LEFT JOIN bodies b ON b.id = a.id WHERE a.id = ?`

// ListArticles lists articles newest first: Total over the whole window, the
// page below Before up to Limit (listStatement's statements; the
// folded-title substring is matched in Go over a scan of the window's
// titles), then each page row read by rowid, with its read and saved flags,
// and its body decoded for the full record. A page row whose body will not
// decode is listed from its row (no link or content) with a warning.
func (t *Tx) ListArticles(ctx context.Context, q ArticleQuery) (ArticlePage, error) {
	page := ArticlePage{Articles: []ListedArticle{}}
	if q.MinTier < 0 || q.MinTier > TierMust {
		return page, fmt.Errorf("ListArticles: tier %d outside 0..%d", q.MinTier, TierMust)
	}
	var ids []int64
	var err error
	if q.Needle == "" {
		ids, page.Total, err = t.listIndexed(ctx, q)
	} else {
		ids, page.Total, err = t.listNeedle(ctx, q)
	}
	if err != nil {
		return page, err
	}
	if len(ids) > 0 {
		// Compiled once for the page: the driver has no statement cache.
		readRow, err := t.tx.PrepareContext(ctx, listRowSQL)
		if err != nil {
			return page, err
		}
		defer readRow.Close()
		for _, id := range ids {
			var row ArticleData
			var read, saved bool
			var tier *int
			var m []byte
			if err := readRow.QueryRowContext(ctx, id).Scan(&row.FeedID, &row.FetchedAt, &row.Published, &row.Title, &row.Lang,
				&read, &saved, &tier, &m); err != nil {
				return page, err
			}
			ad, _, err := DecodeMember(m)
			if err != nil {
				slog.Warn("article member unreadable; listed from its row", "article", id, "feed", row.FeedID, "error", err)
				ad = row
			}
			page.Articles = append(page.Articles, ListedArticle{ID: id, Read: read, Saved: saved, Tier: tier, ArticleData: ad})
		}
	}
	if n := len(ids); n > 0 && n == q.Limit && ids[n-1] > 0 {
		last := ids[n-1]
		page.NextCursor = &last
	}
	return page, nil
}

// listIndexed is ListArticles without a needle: Total by one count, the page
// ids by one LIMITed read (none when Limit ≤ 0), both on an index, reading the
// row only for a flag or feed the index does not carry.
func (t *Tx) listIndexed(ctx context.Context, q ArticleQuery) (ids []int64, total int, err error) {
	countSQL, args := listStatement(q, listCount)
	if err := t.tx.QueryRowContext(ctx, countSQL, args...).Scan(&total); err != nil {
		return nil, 0, err
	}
	if q.Limit <= 0 {
		return nil, total, nil
	}
	idsSQL, args := listStatement(q, listIDs)
	ids, err = queryAll(ctx, t.tx, func(rows *sql.Rows, id *int64) error { return rows.Scan(id) }, idsSQL, args...)
	return ids, total, err
}

// listNeedle is ListArticles with a needle: one scan of the window's ids and
// titles, newest first, counting every folded-title match and picking the
// page's ids from them.
func (t *Tx) listNeedle(ctx context.Context, q ArticleQuery) (ids []int64, total int, err error) {
	scanSQL, args := listStatement(q, listScan)
	rows, err := t.tx.QueryContext(ctx, scanSQL, args...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var title string
		if err := rows.Scan(&id, &title); err != nil {
			return nil, 0, err
		}
		if !strings.Contains(Fold(title), q.Needle) {
			continue
		}
		total++
		if (q.Before == nil || id < *q.Before) && len(ids) < q.Limit {
			ids = append(ids, id)
		}
	}
	if err := rows.Close(); err != nil {
		return nil, 0, err
	}
	return ids, total, rows.Err()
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

// bodySQL reads an article's body by rowid from its bodies row (D77;
// plan_test.go pins the rowid lookup).
const bodySQL = `SELECT body FROM bodies WHERE id = ?`

// Body returns id's body — its gzip member, the bytes /api/article serves —
// read inside the caller's read transaction (D74, D77). A missing body row is
// Gone when id ≤ LastID (it existed: 410) and Missing above it (404), which
// is also every id on an empty store (LastID −1) and any negative id (spec
// §3.5); an article whose body row is missing, the corruption store check
// reports, answers Gone like a deleted one.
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
