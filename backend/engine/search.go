package engine

import (
	"context"
	"errors"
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

// searchScope is a scope's test on an FTS5 row f, its one argument the
// statement's second (after the MATCH's, before the keyset's). None reads an
// articles row (D76, when a row held its body; since D77 a row is small, and
// the index probe is still the narrower read): f: is one probe of
// articles_feed; t: one probe of articles_id_feed, the tag's feeds a filter
// on the feed_id it carries (the + keeps the IN from becoming one probe per
// tagged feed); w: one probe of watch_hits' key; c: one probe of
// category_hits' key (D136).
var searchScope = map[LaneKind]string{
	LaneFeed:     `EXISTS (SELECT 1 FROM articles s INDEXED BY articles_feed WHERE s.feed_id = ? AND s.id = f.rowid)`,
	LaneTag:      `EXISTS (SELECT 1 FROM articles s INDEXED BY articles_id_feed WHERE s.id = f.rowid AND +s.feed_id IN (SELECT id FROM feeds WHERE tag = ?))`,
	LaneWatch:    `EXISTS (SELECT 1 FROM watch_hits h WHERE h.article_id = f.rowid AND h.rule = ?)`,
	LaneCategory: `EXISTS (SELECT 1 FROM category_hits h WHERE h.article_id = f.rowid AND h.category = ?)`,
}

// searchTierTest is a threshold's test on an FTS5 row f (D189):
// its article's tier, one probe of the all lane's tiered twin
// (D203), which holds the scored articles alone, so an unscored
// match misses at once and its row is never read; inside the MATCH
// statement and after the scope's test, so the cut's LIMIT counts only the
// matches the threshold shows. Its argument follows the scope's, before the
// keyset's.
const searchTierTest = ` AND EXISTS (SELECT 1 FROM articles s INDEXED BY articles_tier WHERE s.id = f.rowid AND s.tier >= ?)`

// searchPageStmts are a search's statements, one laneSQL per scope kind
// (D88), so the ordered-lane pager runs a search as it runs a lane: its
// members are the scope's articles whose FTS row matches, and its arguments
// the match, the scope's, then the pager's own (x, then n).
var searchPageStmts = buildSearchPageStmts()

// buildSearchPageStmts builds every scope kind's statements in one shape
// (design §3.5, D76, D87, D88). FTS5 walks the matches from the cursor in a
// subquery — rowid < x under ORDER BY rowid DESC, rowid > x under ASC: a
// bound and an order FTS5 itself consumes, so the scan starts at the cursor,
// stops at the LIMIT and never sorts the match set — the scope test, if any,
// inside the MATCH statement, before the cut (spec §4.3); then the ≤ n cards
// come by rowid (CROSS JOIN pins FTS5 outer, as the lanes' watch statements
// pin watch_hits; NOT INDEXED: never through articles_id_feed). Id order is
// fetch order: fetched_at is non-decreasing in id (D1). newer_unread counts
// the same members above x whose row is unread.
//
// The CROSS JOIN is an inner join, so it drops an orphan FTS row (corruption
// only; store check reports it): never a card, never an error. But the row
// still counts against the cut's LIMIT before the join drops it, so a page
// whose cut holds one can come a card short, with MoreOlder or MoreNewer
// false while a member remains past it (D88); in a scope only w: and c: can
// hold one, through a hit row, as f: and t: test the article's own feed. A
// search has no unread filter (SearchPage refuses one), so the unread
// variants are the plain ones (laneSQL is the pager's one type), and the
// scope's exists is its lane's. The T variants (D189) add
// searchTierTest to the cut and tierFilter to newer_unread's count, whose
// join already holds the row.
func buildSearchPageStmts() map[LaneKind]laneSQL {
	out := map[LaneKind]laneSQL{}
	for _, k := range []LaneKind{LaneAll, LaneFeed, LaneTag, LaneWatch, LaneCategory} {
		scope := ""
		if pred, ok := searchScope[k]; ok {
			scope = ` AND ` + pred
		}
		page := func(tier, op, dir string) string {
			return `SELECT ` + cardCols + `
FROM (SELECT f.rowid AS id FROM articles_fts f WHERE f.articles_fts MATCH ?` + scope + tier + ` AND f.rowid ` + op + ` ?
      ORDER BY f.rowid ` + dir + ` LIMIT ?) t
CROSS JOIN articles a NOT INDEXED ON a.id = t.id
ORDER BY a.id ` + dir
		}
		count := func(tier string) string {
			return `SELECT count(*) FROM (SELECT 1 FROM articles_fts f CROSS JOIN articles a NOT INDEXED ON a.id = f.rowid
WHERE f.articles_fts MATCH ?` + scope + tier + ` AND f.rowid > ? AND a.read = 0 LIMIT ` + fmt.Sprint(NewerUnreadCap) + `)`
		}
		below, above := page("", "<", "DESC"), page("", ">", "ASC")
		belowT, aboveT := page(searchTierTest, "<", "DESC"), page(searchTierTest, ">", "ASC")
		out[k] = laneSQL{
			below: below, above: above, belowU: below, aboveU: above, newerUnread: count(""),
			belowT: belowT, aboveT: aboveT, belowUT: belowT, aboveUT: aboveT, newerUnreadT: count(tierFilter),
			exists: laneStmts[k].exists,
		}
	}
	return out
}

// SearchPage answers one page of a search (spec §4.3, D88): match (from
// BuildMatch) inside q.Lane, the scope — LaneAll, or an ordered lane applied
// inside the MATCH statement — paged as ListPage pages an ordered lane (spec
// §4.2): by keyset on id, newest first, under at=, before= or after=, with
// at, both flags and newer_unread defined as there, over the scope's
// articles whose FTS row matches, at or above q.MinTier when it is set
// (D189). A search has no unread filter and no
// first_unread anchor (main answers both with a 400), so either is an error
// here, as is any query ListPage refuses. It honours ctx: modernc interrupts
// the running statement when ctx ends and SearchPage returns ctx's error.
func (t *Tx) SearchPage(ctx context.Context, match string, q PageQuery) (Page, error) {
	if err := q.validate(); err != nil {
		return Page{Cards: []Card{}}, err
	}
	switch {
	case q.Unread:
		return Page{Cards: []Card{}}, errors.New("SearchPage: a search has no unread filter")
	case q.Cursor.Kind == CursorAt && q.Cursor.Anchor == AtFirstUnread:
		return Page{Cards: []Card{}}, errors.New("SearchPage: a search has no first_unread anchor")
	}
	p := &pager{t: t, ls: searchPageStmts[q.Lane.Kind], args: append([]any{match}, laneArgs(q.Lane)...), q: q}
	return p.run(ctx)
}
