package engine

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"unicode/utf8"
)

// BuildMatch turns a raw query into spec §4.3's FTS5 expression: Fold(q)
// split on its single spaces; every word a double-quoted FTS5 string (quotes
// doubled, though Fold output has none); the LAST word gets * iff it has at
// least SearchMinRunes code points; ok is false unless some word has that
// many. Words are joined with one space, FTS5's implicit AND.
//
//	"de la con" → `"de" "la" "con"*`   "con de" → `"con" "de"`   "de la" → ok=false
func BuildMatch(q string) (match string, ok bool) {
	folded := Fold(q)
	if folded == "" {
		return "", false
	}
	words := strings.Split(folded, " ")
	parts := make([]string, len(words))
	for i, w := range words {
		long := utf8.RuneCountInString(w) >= SearchMinRunes
		ok = ok || long
		parts[i] = `"` + strings.ReplaceAll(w, `"`, `""`) + `"`
		if long && i == len(words)-1 {
			parts[i] += "*"
		}
	}
	if !ok {
		return "", false
	}
	return strings.Join(parts, " "), true
}

// searchScope is a scope's test on an FTS5 row f, its one argument bound as
// ?2. None reads an articles row (D76, when a row held its body; since D77 a
// row is small, and the index probe is still the narrower read): f: is one
// probe of articles_feed; t: one probe of articles_id_feed, the tag's feeds a
// filter on the feed_id it carries (the + keeps the IN from becoming one
// probe per tagged feed); w: one probe of watch_hits' key.
var searchScope = map[LaneKind]string{
	LaneFeed:  `EXISTS (SELECT 1 FROM articles s INDEXED BY articles_feed WHERE s.feed_id = ?2 AND s.id = f.rowid)`,
	LaneTag:   `EXISTS (SELECT 1 FROM articles s INDEXED BY articles_id_feed WHERE s.id = f.rowid AND +s.feed_id IN (SELECT id FROM feeds WHERE tag = ?2))`,
	LaneWatch: `EXISTS (SELECT 1 FROM watch_hits h WHERE h.article_id = f.rowid AND h.rule = ?2)`,
}

var searchStmts = buildSearchStmts()

// buildSearchStmts builds every scope kind's statement in one shape (design
// §3.5, D76, D87): FTS5 yields the matches newest first in a subquery — ORDER
// BY rowid DESC is the order FTS5 itself consumes, so the scan stops at the
// LIMIT and never ranks or sorts the whole match set — the scope test, if
// any, inside the MATCH statement, before the cut (spec §4.3) — cut to 501,
// then the ≤ 501 cards come by rowid (NOT INDEXED: never through
// articles_id_feed). Id descending is fetch order: fetched_at is
// non-decreasing in id (D1). LEFT JOIN keeps an orphan FTS row (corruption
// only; store check reports it) as a row with NULL article columns, which
// Search skips but still counts toward 501, so Truncated stays right; in a
// scope only w: can hold one, as f: and t: test the article's own feed.
func buildSearchStmts() map[LaneKind]string {
	limit := fmt.Sprint(SearchCap + 1)
	const cols = `t.id, a.feed_id, coalesce(a.published, a.fetched_at), coalesce(a.title, ''), a.read`
	shape := func(scope string) string {
		return `SELECT ` + cols + `
FROM (SELECT f.rowid AS id FROM articles_fts f WHERE f.articles_fts MATCH ?1` + scope + `
      ORDER BY f.rowid DESC LIMIT ` + limit + `) t
LEFT JOIN articles a NOT INDEXED ON a.id = t.id
ORDER BY t.id DESC`
	}
	out := map[LaneKind]string{LaneAll: shape("")}
	for k, pred := range searchScope {
		out[k] = shape(" AND " + pred)
	}
	return out
}

// Search runs match (from BuildMatch) inside scope — LaneAll, or an ordered
// lane applied inside the MATCH statement — newest first, in fetch order (id
// descending, D87): at most SearchCap cards, Truncated when more matched. It
// honours ctx: modernc interrupts the running statement when ctx ends and
// Search returns ctx's error.
func (t *Tx) Search(ctx context.Context, match string, scope Lane) (SetPage, error) {
	out := SetPage{Cards: []Card{}}
	q, ok := searchStmts[scope.Kind]
	if !ok {
		return out, fmt.Errorf("Search: %s is not a search scope", scope)
	}
	st, err := t.Settings(ctx)
	if err != nil {
		return out, err
	}
	out.Gen, out.RGen = st.Gen, st.RGen
	rows, err := t.tx.QueryContext(ctx, q, append([]any{match}, laneArgs(scope)...)...)
	if err != nil {
		return SetPage{Cards: []Card{}}, err
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		if n++; n > SearchCap {
			out.Truncated = true
			break
		}
		var (
			id      int64
			feed, w sql.NullInt64
			title   sql.NullString
			read    sql.NullBool
		)
		if err := rows.Scan(&id, &feed, &w, &title, &read); err != nil {
			return SetPage{Cards: []Card{}}, err
		}
		if !feed.Valid {
			continue // an orphan FTS row: counted toward the cap, never listed
		}
		out.Cards = append(out.Cards, Card{ID: id, Feed: int(feed.Int64), W: w.Int64, Title: title.String, Read: read.Bool})
	}
	if err := rows.Err(); err != nil {
		return SetPage{Cards: []Card{}}, err
	}
	return out, nil
}
