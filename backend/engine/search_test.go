package engine

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"drr/internal/jsonx"
)

// TestBuildMatchVectors pins BuildMatch over testdata/search-vectors.json,
// which step 5's reader test (shortQuery) reads too: one file, both sides.
func TestBuildMatchVectors(t *testing.T) {
	b, err := os.ReadFile("testdata/search-vectors.json")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Vectors []struct {
			Q     string  `json:"q"`
			Match *string `json:"match"`
		} `json:"vectors"`
	}
	if err := jsonx.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Vectors) < 20 {
		t.Fatalf("%d vectors, want the full table", len(doc.Vectors))
	}
	for _, v := range doc.Vectors {
		got, ok := BuildMatch(v.Q)
		switch {
		case v.Match == nil && ok:
			t.Errorf("BuildMatch(%q) = %q, want no query (no word of %d code points)", v.Q, got, SearchMinRunes)
		case v.Match != nil && (!ok || got != *v.Match):
			t.Errorf("BuildMatch(%q) = %q, %v; want %q", v.Q, got, ok, *v.Match)
		}
	}
}

// unscoped is a search over every article (scope all).
var unscoped = Lane{Kind: LaneAll}

// searchAt, searchBefore and searchAfter are a search's page queries: the
// scope is the query's lane (D88).
func searchAt(scope Lane, anchor AnchorKind, id int64, limit int) PageQuery {
	return PageQuery{Lane: scope, Cursor: Cursor{Kind: CursorAt, Anchor: anchor, ID: id}, Limit: limit}
}

func searchBefore(scope Lane, id int64, limit int) PageQuery {
	return PageQuery{Lane: scope, Cursor: Cursor{Kind: CursorBefore, ID: id}, Limit: limit}
}

func searchAfter(scope Lane, id int64, limit int) PageQuery {
	return PageQuery{Lane: scope, Cursor: Cursor{Kind: CursorAfter, ID: id}, Limit: limit}
}

// searchOf runs SearchPage alone.
func searchOf(t *testing.T, s *Store, match string, q PageQuery) Page {
	t.Helper()
	var p Page
	mustRead(t, s, func(tx *Tx) (err error) { p, err = tx.SearchPage(ctx, match, q); return err })
	return p
}

// sqlMembers is a scope's membership, from plain SQL that shares nothing
// with the production statements.
func sqlMembers(t *testing.T, tx *Tx, scope Lane) map[int64]bool {
	t.Helper()
	q, args := `SELECT id FROM articles`, []any{}
	switch scope.Kind {
	case LaneFeed:
		q, args = `SELECT id FROM articles WHERE feed_id = ?`, []any{scope.Feed}
	case LaneTag:
		q, args = `SELECT a.id FROM articles a JOIN feeds f ON f.id = a.feed_id WHERE f.tag = ?`, []any{scope.Name}
	case LaneWatch:
		q, args = `SELECT h.article_id FROM watch_hits h JOIN articles a ON a.id = h.article_id WHERE h.rule = ?`, []any{scope.Name}
	case LaneCategory:
		q, args = `SELECT h.article_id FROM category_hits h JOIN articles a ON a.id = h.article_id WHERE h.category = ?`, []any{scope.Category}
	}
	rows, err := tx.tx.QueryContext(ctx, q, args...)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[int64]bool{}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		out[id] = true
	}
	return out
}

// sqlScopeNames reports whether a scope token names a feed, tag or rule, from
// plain SQL of its own.
func sqlScopeNames(tx *Tx, scope Lane) (bool, error) {
	var q string
	var arg any
	switch scope.Kind {
	case LaneAll:
		return true, nil
	case LaneFeed:
		q, arg = `SELECT count(*) FROM feeds WHERE id = ?`, scope.Feed
	case LaneTag:
		q, arg = `SELECT count(*) FROM feeds WHERE tag = ?`, scope.Name
	case LaneWatch:
		q, arg = `SELECT count(*) FROM watch_rules WHERE name = ?`, scope.Name
	case LaneCategory:
		q, arg = `SELECT count(*) FROM categories WHERE id = ? AND gone = 0`, scope.Category
	default:
		return false, fmt.Errorf("%s is not a scope", scope)
	}
	var n int
	err := tx.tx.QueryRowContext(ctx, q, arg).Scan(&n)
	return n > 0, err
}

// sqlCards is every article's card by id, its tier included
// (D189), from plain SQL of its own.
func sqlCards(tx *Tx) (map[int64]Card, error) {
	rows, err := tx.tx.QueryContext(ctx, `SELECT id, feed_id, coalesce(published, fetched_at), coalesce(title, ''), read, tier FROM articles`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]Card{}
	for rows.Next() {
		var c Card
		if err := rows.Scan(&c.ID, &c.Feed, &c.W, &c.Title, &c.Read, &c.Tier); err != nil {
			return nil, err
		}
		out[c.ID] = c
	}
	return out, rows.Err()
}

// referenceSearchPage is the selection check (design §6.1 (a)) for one
// search page (D88). In tx it reads every match's rowid from FTS5, keeps the
// members — those at or above q.MinTier when it is set (D189);
// ascending, which is fetch order under D1's invariant (fetched_at is
// non-decreasing in id) — and applies spec §4.2 to them literally, the
// arithmetic of the oracle model's page: before= the limit members below the
// cursor, newest first; after= the limit above it, oldest first, then
// reversed; at= up to ceil(limit/2) at or below the anchor and the rest above
// it, each side filling the other's shortfall; both flags by existence;
// newer_unread the unread members above the newest card, capped; at the
// anchor's own card, member or not, nil when no row has it or the scope names
// nothing (D56). It catches a page that applies the scope or the cut before
// the order, or pages the wrong way. It returns errors rather than failing
// the test.
func referenceSearchPage(tx *Tx, match string, q PageQuery, member func(int64) bool) (Page, error) {
	p := Page{Cards: []Card{}}
	fts, err := ftsMatches(tx, match)
	if err != nil {
		return p, err
	}
	cards, err := sqlCards(tx)
	if err != nil {
		return p, err
	}
	var mem []int64 // ascending
	for id := range fts {
		if member(id) && tierShown(cards[id].Tier, q.MinTier) {
			mem = append(mem, id)
		}
	}
	slices.Sort(mem)
	desc := func(ids []int64) []int64 {
		out := slices.Clone(ids)
		slices.Reverse(out)
		return out
	}
	var ids []int64 // the page, newest first
	x := q.Cursor.ID
	switch q.Cursor.Kind {
	case CursorBefore:
		for i := len(mem) - 1; i >= 0 && len(ids) < q.Limit; i-- {
			if mem[i] < x {
				ids = append(ids, mem[i])
			}
		}
	case CursorAfter:
		var asc []int64
		for _, id := range mem {
			if id > x && len(asc) < q.Limit {
				asc = append(asc, id)
			}
		}
		ids = desc(asc)
	case CursorAt:
		switch q.Cursor.Anchor {
		case AtID:
		case AtNewest, AtOldest:
			if len(mem) == 0 {
				return p, nil
			}
			x = mem[len(mem)-1]
			if q.Cursor.Anchor == AtOldest {
				x = mem[0]
			}
		default:
			return p, fmt.Errorf("the reference has no anchor %d", q.Cursor.Anchor)
		}
		var below, above []int64 // below: ≤ the anchor, newest first; above: > it, oldest first
		for _, id := range mem {
			if id > x {
				above = append(above, id)
			} else {
				below = append(below, id)
			}
		}
		below = desc(below)
		nb := min(len(below), (q.Limit+1)/2)
		na := min(len(above), q.Limit-nb)
		nb = min(len(below), q.Limit-na)
		ids = append(desc(above[:na]), below[:nb]...)
		names, err := sqlScopeNames(tx, q.Lane)
		if err != nil {
			return p, err
		}
		if c, ok := cards[x]; ok && names {
			p.At = &c
		}
	}
	for _, id := range ids {
		p.Cards = append(p.Cards, cards[id])
	}
	if len(ids) == 0 {
		return p, nil
	}
	lo, hi := ids[len(ids)-1], ids[0]
	unread := 0
	for _, id := range mem {
		p.MoreOlder = p.MoreOlder || id < lo
		p.MoreNewer = p.MoreNewer || id > hi
		unread += boolInt(id > hi && !cards[id].Read)
	}
	if q.Cursor.Kind != CursorBefore {
		p.NewerUnread = min(unread, NewerUnreadCap)
	}
	return p, nil
}

// tierShown reports whether an article of tier t shows under the threshold
// min (D189): every article under 0, else a scored one at or
// above it.
func tierShown(t *int, min int) bool { return min == 0 || (t != nil && *t >= min) }

// checkSearchPage runs SearchPage and the reference in one read transaction
// and fails unless they agree exactly: every card field for field and in
// order, at, both flags and newer_unread (gen and rgen aside).
func checkSearchPage(t *testing.T, s *Store, match string, q PageQuery) Page {
	t.Helper()
	var p Page
	mustRead(t, s, func(tx *Tx) (err error) {
		if p, err = tx.SearchPage(ctx, match, q); err != nil {
			return err
		}
		members := sqlMembers(t, tx, q.Lane)
		want, err := referenceSearchPage(tx, match, q, func(id int64) bool { return members[id] })
		if err != nil {
			return err
		}
		call := fmt.Sprintf("SearchPage(%s, %s cursor=%+v limit=%d tier=%d)", match, q.Lane, q.Cursor, q.Limit, q.MinTier)
		if d := diffPages(call, p, want); d != "" {
			t.Error(d)
		}
		return nil
	})
	return p
}

// descIDs is ids newest first.
func descIDs(ids []int64) []int64 {
	out := slices.Sorted(slices.Values(ids))
	slices.Reverse(out)
	return out
}

// plums are n titles "plum 0" … "plum n−1".
func plums(n int) []string {
	out := make([]string, n)
	for i := range out {
		out[i] = fmt.Sprint("plum ", i)
	}
	return out
}

// Whole words for every word but a last one of 3+ code points, which matches
// as a prefix (spec §4.3); words AND.
func TestSearchWholeWordsAndLastWordPrefix(t *testing.T) {
	s := openT(t, Options{})
	feed := addFeed(t, s, "https://q.example/f")
	r := phase(t, s, 1000, feed, "con", "contra", "de la con", "desde la casa", "la de", "con de", "Côn", "deconstruct")
	ids := r.IDs
	for _, c := range []struct {
		q    string
		want []int64
	}{
		{"con", []int64{ids[0], ids[1], ids[2], ids[5], ids[6]}}, // con* — not deconstruct (a prefix of a word, not of "con")
		{"de con", []int64{ids[2], ids[5]}},                      // "de" whole word, con*
		{"con de", []int64{ids[2], ids[5]}},                      // "con" whole, "de" whole (short last word: no *)
		{"de la", nil},                                           // no word of 3: no query
		{"des", []int64{ids[3]}},                                 // desde
		{"la de con", []int64{ids[2]}},                           // all three
		{"contra", []int64{ids[1]}},
	} {
		match, ok := BuildMatch(c.q)
		if c.want == nil {
			if ok {
				t.Errorf("%q built %q, want no query", c.q, match)
			}
			continue
		}
		p := checkSearchPage(t, s, match, searchAt(unscoped, AtNewest, 0, MaxPageLimit))
		got := cardIDs(p.Cards)
		slices.Sort(got)
		if !slices.Equal(got, c.want) {
			t.Errorf("%q (%s) matched %v, want %v", c.q, match, got, c.want)
		}
	}
}

// Spec §4.3 (D87): matches come newest first — fetch order, id descending —
// whatever BM25 would make of them: a one-word title, a repeated word and a
// shorter title all sit where their fetch put them. At newest the page is an
// ordered lane's (D88): at is its first card, nothing is newer, and the cards
// carry the rows.
func TestSearchPageNewestFirst(t *testing.T) {
	s := openT(t, Options{})
	feed := addFeed(t, s, "https://q.example/f")
	once := phase(t, s, 1000, feed, "kiwi one two three four").IDs[0]
	twice := phase(t, s, 1001, feed, "kiwi kiwi one two three").IDs[0]
	short := phase(t, s, 1002, feed, "kiwi").IDs[0]
	same := phase(t, s, 1003, feed, "kiwi pie", "kiwi pie", "kiwi pie").IDs
	mark(t, s, true, same[1])
	p := checkSearchPage(t, s, `"kiwi"*`, searchAt(unscoped, AtNewest, 0, MaxPageLimit))
	want := []int64{same[2], same[1], same[0], short, twice, once}
	if got := cardIDs(p.Cards); !slices.Equal(got, want) {
		t.Fatalf("order = %v, want %v (newest first: the three identical, then short, twice, once)", got, want)
	}
	if p.At == nil || *p.At != p.Cards[0] || p.MoreOlder || p.MoreNewer || p.NewerUnread != 0 {
		t.Errorf("%s; want at the first card, no more either way, newer_unread 0", pageString(p))
	}
	if c := p.Cards[1]; c.ID != same[1] || !c.Read || c.Title != "kiwi pie" || c.W != 1003 || c.Feed != feed {
		t.Errorf("card = %+v", c)
	}
	if st := settingsOf(t, s); p.Gen != st.Gen || p.RGen != st.RGen {
		t.Errorf("gen/rgen %d/%d; settings %d/%d", p.Gen, p.RGen, st.Gen, st.RGen)
	}
}

// D88: a search pages by keyset on id like an ordered lane — no cap. 250
// matches are three pages of 100, 100 and 50, each strictly below the last,
// the flags saying which way there is more; after= the second page's newest
// card is the first page again.
func TestSearchPagesByKeyset(t *testing.T) {
	s := openT(t, Options{})
	feed := addFeed(t, s, "https://q.example/f")
	ids := phase(t, s, 1000, feed, plums(250)...).IDs
	mark(t, s, true, ids...)
	desc := descIDs(ids)
	const m = `"plum"*`
	check := func(name string, p Page, want []int64, older, newer bool) {
		t.Helper()
		if got := cardIDs(p.Cards); !slices.Equal(got, want) || p.MoreOlder != older || p.MoreNewer != newer || p.NewerUnread != 0 {
			t.Fatalf("%s: %d cards, older %v, newer %v, newer_unread %d; want %d cards %d…%d, older %v, newer %v, newer_unread 0",
				name, len(got), p.MoreOlder, p.MoreNewer, p.NewerUnread, len(want), want[0], want[len(want)-1], older, newer)
		}
	}
	p1 := checkSearchPage(t, s, m, searchAt(unscoped, AtNewest, 0, 100))
	check("at=newest", p1, desc[:100], true, false)
	p2 := checkSearchPage(t, s, m, searchBefore(unscoped, p1.Cards[99].ID, 100))
	check("before page 1", p2, desc[100:200], true, true)
	p3 := checkSearchPage(t, s, m, searchBefore(unscoped, p2.Cards[99].ID, 100))
	check("before page 2", p3, desc[200:], false, true)
	back := checkSearchPage(t, s, m, searchAfter(unscoped, p2.Cards[0].ID, 100))
	check("after page 2", back, desc[:100], true, false)
}

// at=<id> on a member (spec §4.2): ceil(limit/2) at or below it, the rest
// above, at its own card; newer_unread counts the unread matches above the
// newest card.
func TestSearchPageAtAnchor(t *testing.T) {
	s := openT(t, Options{})
	feed := addFeed(t, s, "https://q.example/f")
	ids := phase(t, s, 1000, feed, plums(250)...).IDs
	if !slices.IsSorted(ids) {
		t.Fatal("premise: one phase allocates ascending ids")
	}
	read := ids[115:135]
	mark(t, s, true, read...)
	anchor := ids[125]
	p := checkSearchPage(t, s, `"plum"*`, searchAt(unscoped, AtID, anchor, 10))
	if got, want := cardIDs(p.Cards), descIDs(ids[121:131]); !slices.Equal(got, want) {
		t.Fatalf("cards %v, want %v (5 at or below the anchor, 5 above)", got, want)
	}
	unread := 0
	for _, id := range ids[131:] {
		unread += boolInt(!slices.Contains(read, id))
	}
	if p.At == nil || p.At.ID != anchor || !p.MoreOlder || !p.MoreNewer || p.NewerUnread != unread {
		t.Errorf("%s; want at %d, more both ways, newer_unread %d", pageString(p), anchor, unread)
	}
}

// Review Focus 2: at=<id> on an article the query does not match carries
// that article's card in at — the reader inserts it at its id position — with
// the matches split around its id, and no card of the page is it.
func TestSearchPageAtNonMemberCarriesItsCard(t *testing.T) {
	s := openT(t, Options{})
	feed := addFeed(t, s, "https://q.example/f")
	titles := plums(100)
	lo := phase(t, s, 1000, feed, titles[:50]...).IDs
	fig := phase(t, s, 1001, feed, "fig").IDs[0]
	hi := phase(t, s, 1002, feed, titles[50:]...).IDs
	p := checkSearchPage(t, s, `"plum"*`, searchAt(unscoped, AtID, fig, 10))
	if p.At == nil || p.At.ID != fig || p.At.Title != "fig" || p.At.Feed != feed {
		t.Errorf("at = %+v, want the fig's own card", p.At)
	}
	if got, want := cardIDs(p.Cards), append(descIDs(hi[:5]), descIDs(lo[45:])...); !slices.Equal(got, want) {
		t.Errorf("cards %v, want %v (5 matches above the fig, 5 below)", got, want)
	}
}

// Review Focus 1 (spec §4.2, D56): a scope token naming no feed, tag or rule
// is an empty lane — no cards, at null, no more either way — under every
// cursor, at=<an existing id> included, never an error. A real tag with no
// match is empty too, but its at=<id> carries that article's card, as any
// lane's does.
func TestSearchPageUnknownScopeIsEmpty(t *testing.T) {
	s := openT(t, Options{})
	feed := addFeed(t, s, "https://q.example/f", func(f *NewFeed) { f.Tag = "food" })
	other := addFeed(t, s, "https://q.example/g", func(f *NewFeed) { f.Tag = "drink" })
	setRule(t, s, "fig", "title=/fig/", 1)
	ids := phase(t, s, 1000, feed, "fig", "fig jam", "figs").IDs
	tea := phase(t, s, 1001, other, "tea").IDs[0]
	empty := func(p Page) bool {
		return len(p.Cards) == 0 && p.At == nil && !p.MoreOlder && !p.MoreNewer && p.NewerUnread == 0
	}
	for _, scope := range []Lane{{Kind: LaneTag, Name: "none"}, {Kind: LaneWatch, Name: "none"}, {Kind: LaneFeed, Feed: 99},
		{Kind: LaneCategory, Category: 99}} {
		for _, q := range []PageQuery{
			searchAt(scope, AtNewest, 0, MaxPageLimit), searchAt(scope, AtOldest, 0, MaxPageLimit),
			searchAt(scope, AtID, ids[1], MaxPageLimit), searchBefore(scope, MaxCursorID, MaxPageLimit),
			searchAfter(scope, 0, MaxPageLimit),
		} {
			if p := checkSearchPage(t, s, `"fig"*`, q); !empty(p) {
				t.Errorf("%s cursor=%+v: %s; want the empty page, at null", scope, q.Cursor, pageString(p))
			}
		}
	}
	for _, scope := range []Lane{{Kind: LaneTag, Name: "drink"}, {Kind: LaneFeed, Feed: other}} {
		if p := checkSearchPage(t, s, `"fig"*`, searchAt(scope, AtNewest, 0, MaxPageLimit)); !empty(p) {
			t.Errorf("%s at=newest: %s; want the empty page", scope, pageString(p))
		}
		p := checkSearchPage(t, s, `"fig"*`, searchAt(scope, AtID, tea, MaxPageLimit))
		if len(p.Cards) != 0 || p.At == nil || p.At.ID != tea {
			t.Errorf("%s at=%d: %s; want no cards, at the tea's card", scope, tea, pageString(p))
		}
	}
}

// ageStore is design §6.1 (b)'s "the scoped matches are the oldest"
// fixture, once unscoped and once per scope kind:
//   - feed "plain": 650 quux titles in three stamps;
//   - feed "in" (tag "in", rule inrule): 650 zorb titles in three stamps,
//     every one carrying "inmark";
//   - feed "out": 600 NEWER zorb titles, which fill an unscoped search's
//     first six pages before any of "in"'s, so a scope applied after the cut
//     would return none of "in".
func ageStore(t *testing.T) (s *Store, in, out int) {
	t.Helper()
	s = openT(t, Options{})
	plain := addFeed(t, s, "https://q.example/plain")
	in = addFeed(t, s, "https://q.example/in", func(f *NewFeed) { f.Tag = "in" })
	out = addFeed(t, s, "https://q.example/out")
	setRule(t, s, "inrule", "title=/inmark/", 1)
	groups := func(feed int, stamp int64, a, b, c string) {
		for _, g := range []struct {
			n     int
			title string
		}{{100, a}, {450, b}, {100, c}} {
			titles := make([]string, g.n)
			for i := range titles {
				titles[i] = g.title
			}
			phase(t, s, stamp, feed, titles...)
			stamp++
		}
	}
	groups(plain, 1000, "quux quux quux quux", "quux quux plain", "quux plain tail")
	groups(in, 2000, "zorb zorb zorb inmark", "zorb zorb inmark", "zorb inmark tail")
	noise := make([]string, 600)
	for i := range noise {
		noise[i] = strings.Repeat("zorb ", 8)
	}
	phase(t, s, 3000, out, noise...)
	return s, in, out
}

// Review Focus 5: a narrow scope whose matches are all older than the
// unscoped search's first pages still pages them from its newest — the scope
// is inside the statement, before the cut — for every scope kind; unscoped,
// the first page is feed out's newest.
func TestSearchScopeIsInsideTheStatement(t *testing.T) {
	t.Parallel()
	s, in, out := ageStore(t)
	for _, c := range []struct {
		scope Lane
		feed  int
	}{
		{Lane{Kind: LaneFeed, Feed: in}, in},
		{Lane{Kind: LaneTag, Name: "in"}, in},
		{Lane{Kind: LaneWatch, Name: "inrule"}, in},
		{unscoped, out},
	} {
		p := checkSearchPage(t, s, `"zorb"*`, searchAt(c.scope, AtNewest, 0, MaxPageLimit))
		if len(p.Cards) != MaxPageLimit || !p.MoreOlder {
			t.Errorf("%s: %d cards, older %v; want a full page and more", c.scope, len(p.Cards), p.MoreOlder)
		}
		for _, card := range p.Cards {
			if card.Feed != c.feed {
				t.Errorf("%s: card %d is feed %d's, want every card feed %d's", c.scope, card.ID, card.Feed, c.feed)
				break
			}
		}
	}
}

// Review Focus 4: an orphan FTS row — corruption only, store check reports
// it — is never a card and never makes a page fail, in every scope kind (a
// w: or c: scope holds one through its watch_hits or category_hits row): the
// page over it lists the three articles, its newer_unread counts articles
// only, and at=<the orphan> answers at null, as for any id with no row.
func TestSearchPageNeverListsAnOrphanRow(t *testing.T) {
	s := openT(t, Options{})
	feed := addFeed(t, s, "https://q.example/f", func(f *NewFeed) { f.Tag = "food" })
	setRule(t, s, "fig", "title=/fig/", 1)
	ids := phase(t, s, 1000, feed, "fig", "fig jam", "figs").IDs
	fruit := addCat(t, s, TopLevel, "fruit")
	applySorts(t, s, treeVersion(t, s), SortVerdict{ID: ids[0], Categories: []int64{fruit}},
		SortVerdict{ID: ids[1], Categories: []int64{fruit}}, SortVerdict{ID: ids[2], Categories: []int64{fruit}})
	exec(t, s, `INSERT INTO articles_fts(rowid, tf) VALUES (9999, 'fig')`)
	exec(t, s, `INSERT INTO watch_hits(article_id, rule, read) VALUES (9999, 'fig', 0)`)
	exec(t, s, `INSERT INTO category_hits(article_id, category, read) VALUES (9999, ?, 0)`, fruit)
	for _, scope := range []Lane{unscoped, {Kind: LaneFeed, Feed: feed}, {Kind: LaneTag, Name: "food"}, {Kind: LaneWatch, Name: "fig"},
		{Kind: LaneCategory, Category: fruit}} {
		for _, q := range []PageQuery{searchAt(scope, AtNewest, 0, MaxPageLimit), searchAt(scope, AtID, 9999, MaxPageLimit)} {
			p := checkSearchPage(t, s, `"fig"*`, q)
			if got := cardIDs(p.Cards); !slices.Equal(got, descIDs(ids)) || p.MoreNewer {
				t.Errorf("%s cursor=%+v: %s; want the 3 articles, nothing newer", scope, q.Cursor, pageString(p))
			}
			if q.Cursor.Anchor == AtID && p.At != nil {
				t.Errorf("%s at=9999: at %+v, want null (no row)", scope, *p.At)
			}
		}
		if p := checkSearchPage(t, s, `"fig"*`, searchAt(scope, AtID, ids[0], 1)); p.NewerUnread != 2 {
			t.Errorf("%s at=%d limit=1: newer_unread %d, want 2 (the orphan is no article)", scope, ids[0], p.NewerUnread)
		}
		if p := checkSearchPage(t, s, `"fig"*`, searchAfter(scope, ids[2], MaxPageLimit)); len(p.Cards) != 0 {
			t.Errorf("%s after=%d: %s; want no cards", scope, ids[2], pageString(p))
		}
	}
}

// A search scoped to c:<id> lists only that branch's matches, the ones rolled
// up from its descendants included, and c:none only the sentinel's; an
// unsorted match is in no category scope (D136).
func TestSearchScopedToACategory(t *testing.T) {
	s := openT(t, Options{})
	feed := addFeed(t, s, "https://q.example/f")
	ids := phase(t, s, 1000, feed, "fig", "fig jam", "figs", "fig tart", "plain fig", "date fig", "date").IDs
	fruit := addCat(t, s, TopLevel, "fruit")
	figs := addCat(t, s, fruit, "figs")
	misc := addCat(t, s, TopLevel, "misc")
	applySorts(t, s, treeVersion(t, s),
		SortVerdict{ID: ids[0], Categories: []int64{figs}}, SortVerdict{ID: ids[1], Categories: []int64{fruit}},
		SortVerdict{ID: ids[2], Categories: []int64{misc}}, SortVerdict{ID: ids[3]},
		SortVerdict{ID: ids[5], Categories: []int64{figs, misc}}, SortVerdict{ID: ids[6], Categories: []int64{fruit}})
	for _, c := range []struct {
		scope Lane
		want  []int64
	}{
		{Lane{Kind: LaneCategory, Category: fruit}, []int64{ids[5], ids[1], ids[0]}},
		{Lane{Kind: LaneCategory, Category: figs}, []int64{ids[5], ids[0]}},
		{Lane{Kind: LaneCategory, Category: misc}, []int64{ids[5], ids[2]}},
		{Lane{Kind: LaneCategory, Category: NoCategory}, []int64{ids[3]}},
	} {
		for _, q := range []PageQuery{searchAt(c.scope, AtNewest, 0, MaxPageLimit), searchAt(c.scope, AtID, ids[4], 2)} {
			p := checkSearchPage(t, s, `"fig"*`, q)
			if q.Cursor.Anchor == AtNewest && !slices.Equal(cardIDs(p.Cards), c.want) {
				t.Errorf("%s: %s; want %v", c.scope, pageString(p), c.want)
			}
		}
	}
}

// A query main never sends is an error: an unread filter or a first_unread
// anchor (spec §4.3: main answers both with a 400), a set lane or no lane as
// the scope, a limit outside 1..MaxPageLimit.
func TestSearchPageRejectsBadQueries(t *testing.T) {
	s := openT(t, Options{})
	feed := addFeed(t, s, "https://q.example/f")
	phase(t, s, 1000, feed, "fig")
	unread := searchAt(unscoped, AtNewest, 0, 10)
	unread.Unread = true
	unreadBefore := searchBefore(unscoped, MaxCursorID, 10)
	unreadBefore.Unread = true
	for name, q := range map[string]PageQuery{
		"unread at=newest":    unread,
		"unread before=":      unreadBefore,
		"at=first_unread":     searchAt(unscoped, AtFirstUnread, 0, 10),
		"scope saved":         searchAt(Lane{Kind: LaneSaved}, AtNewest, 0, 10),
		"scope search":        searchAt(Lane{Kind: LaneSearch}, AtNewest, 0, 10),
		"no scope":            searchAt(Lane{}, AtNewest, 0, 10),
		"limit 0":             searchAt(unscoped, AtNewest, 0, 0),
		"limit above the max": searchAt(unscoped, AtNewest, 0, MaxPageLimit+1),
	} {
		err := s.Read(ctx, func(tx *Tx) error { _, err := tx.SearchPage(ctx, `"fig"`, q); return err })
		if err == nil {
			t.Errorf("SearchPage accepted %s: %+v", name, q)
		}
	}
}

// Design §3.5's accepted edge (D63): a word Fold keeps but unicode61 cannot
// tokenize (U+19B0, a letter to Go, a mark in SQLite's tables) is an empty
// phrase — alone it matches nothing, inside an AND it is ignored.
func TestSearchIgnoresAWordTheTokenizerDrops(t *testing.T) {
	s := openT(t, Options{})
	feed := addFeed(t, s, "https://q.example/f")
	phase(t, s, 1000, feed, "de uno", "de dos", "tres")
	match, ok := BuildMatch("de ᦰᦰᦰ")
	if !ok {
		t.Fatal("premise: U+19B0 counts as letters, so the query builds")
	}
	newest := searchAt(unscoped, AtNewest, 0, MaxPageLimit)
	if got, de := searchOf(t, s, match, newest), searchOf(t, s, `"de"`, newest); !slices.Equal(cardIDs(got.Cards), cardIDs(de.Cards)) || len(de.Cards) != 2 {
		t.Errorf("%s = %v, want what \"de\" alone matches, %v", match, cardIDs(got.Cards), cardIDs(de.Cards))
	}
	if p := searchOf(t, s, `"ᦰᦰᦰ"*`, newest); len(p.Cards) != 0 {
		t.Errorf("the dropped word alone matched %v", cardIDs(p.Cards))
	}
}

// A done context fails SearchPage with ctx's own error, unwrapped (D55
// classifies it), and leaves the pool usable. SearchPage reads settings
// first, so here the error comes before the MATCH statement starts; an
// interrupt INSIDE the FTS5 scan is proved on the 1M store (perfdb's
// TestPerfSearchInterrupt, DRR_PERF=1).
func TestSearchHonoursTheContext(t *testing.T) {
	s := openT(t, Options{})
	feed := addFeed(t, s, "https://q.example/f")
	phase(t, s, 1000, feed, "melon", "melon pie")
	expired, cancel1 := context.WithDeadline(ctx, time.Now().Add(-time.Second))
	defer cancel1()
	cancelled, cancel2 := context.WithCancel(ctx)
	cancel2()
	for want, c := range map[error]context.Context{context.DeadlineExceeded: expired, context.Canceled: cancelled} {
		mustRead(t, s, func(tx *Tx) error {
			_, err := tx.SearchPage(c, `"melon"*`, searchAt(unscoped, AtNewest, 0, 10))
			if !errors.Is(err, want) {
				t.Errorf("SearchPage under a done context = %v, want %v", err, want)
			}
			return nil
		})
	}
	if p := searchOf(t, s, `"melon"*`, searchAt(unscoped, AtNewest, 0, 10)); len(p.Cards) != 2 {
		t.Errorf("the pool did not survive: %+v", p)
	}
}

// oldSearchScope and oldSearchStmts are the scoped statements' shape before
// D76, under D87's order and D88's keyset, kept as
// TestScopedSearchMatchesTheOldShape's oracle: the scope read each match's
// articles row (a CROSS JOIN, FTS5 outer) before the cut. The arguments are
// the match, the scope's, the before= cursor and the limit.
var oldSearchScope = map[LaneKind]string{
	LaneFeed:  `a.feed_id = ?2`,
	LaneTag:   `a.feed_id IN (SELECT id FROM feeds WHERE tag = ?2)`,
	LaneWatch: `EXISTS (SELECT 1 FROM watch_hits h WHERE h.article_id = a.id AND h.rule = ?2)`,
}

func oldSearchStmts() map[LaneKind]string {
	out := map[LaneKind]string{}
	for k, pred := range oldSearchScope {
		out[k] = `SELECT ` + cardCols + ` FROM articles_fts f CROSS JOIN articles a ON a.id = f.rowid
WHERE f.articles_fts MATCH ?1 AND ` + pred + ` AND f.rowid < ?3
ORDER BY f.rowid DESC LIMIT ?4`
	}
	return out
}

// scanSearch runs a search statement and reads every row's card, its tier
// included (cardCols, D189).
func scanSearch(tx *Tx, q string, args ...any) ([]Card, error) {
	rows, err := tx.tx.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	cards := []Card{}
	for rows.Next() {
		var c Card
		if err := rows.Scan(&c.ID, &c.Feed, &c.W, &c.Title, &c.Read, &c.Tier); err != nil {
			return nil, err
		}
		cards = append(cards, c)
	}
	return cards, rows.Err()
}

// scopeStore is TestScopedSearchMatchesTheOldShape's fixture: five feeds —
// two tagged "news" (the first is feed 0), two "tech", one untagged — rules
// kiwi and lime, and about 1,900 articles over several fetches whose titles
// draw repeated words from a small vocabulary, every fourth article is read, every other one has a published time, and
// "plum" matches past several pages in feed 0, in tag news and under rule kiwi.
func scopeStore(t *testing.T) (s *Store, feeds []int) {
	t.Helper()
	s = openT(t, Options{})
	for i, tag := range []string{"news", "news", "tech", "tech", ""} {
		feeds = append(feeds, addFeed(t, s, fmt.Sprintf("https://scope.example/%d", i), func(f *NewFeed) { f.Tag = tag }))
	}
	setRule(t, s, "kiwi", "title=/kiwi/", 1)
	setRule(t, s, "lime", "title=/lime/", 1)
	words := []string{"plum", "plum", "plum", "kiwi", "kiwi", "lime", "pear", "peach", "con", "contra", "the", "tail"}
	rng := uint64(7)
	next := func(n int) int { rng = rng*6364136223846793005 + 1442695040888963407; return int(rng>>33) % n }
	var all []int64
	for i, n := range []int{700, 400, 350, 250, 200} {
		for batch := range 4 {
			stamp := int64(1000 + 10*batch + i)
			arts := make([]ArticleData, n/4)
			for j := range arts {
				var title []string
				for range 1 + next(5) {
					title = append(title, words[next(len(words))])
				}
				if next(3) > 0 && !slices.Contains(title, "plum") {
					title = append(title, "plum")
				}
				arts[j] = ArticleData{FeedID: feeds[i], Title: strings.Join(title, " ")}
				if j%2 == 0 {
					arts[j].Published = stamp - 500 + int64(j)
				}
				arts[j].Content = "<p>" + arts[j].Title + "</p>"
			}
			all = append(all, appendAt(t, s, stamp, nil, arts...)...)
		}
	}
	var read []int64
	for i, id := range all {
		if i%4 == 0 {
			read = append(read, id)
		}
	}
	mark(t, s, true, read...)
	return s, feeds
}

// D76: the scoped statements cut inside FTS5 and test the scope from indexes
// alone, yet on a consistent store a page of them answers exactly what the
// pre-D76 shape answers under the same keyset (D88) — the same cards, field
// for field, in the same order, with the same MoreOlder — for every scope
// kind, from the top, from the middle and from near the bottom, over scopes
// that span several pages, scopes that do not, and scopes that are empty or
// name nothing. Both run in one read transaction.
func TestScopedSearchMatchesTheOldShape(t *testing.T) {
	t.Parallel()
	s, feeds := scopeStore(t)
	if feeds[0] != 0 {
		t.Fatalf("premise: the first feed is id 0, got %d", feeds[0])
	}
	old := oldSearchStmts()
	var scopes []Lane
	for _, f := range append(slices.Clone(feeds), 99) {
		scopes = append(scopes, Lane{Kind: LaneFeed, Feed: f})
	}
	for _, tag := range []string{"news", "tech", "none"} {
		scopes = append(scopes, Lane{Kind: LaneTag, Name: tag})
	}
	for _, rule := range []string{"kiwi", "lime", "none"} {
		scopes = append(scopes, Lane{Kind: LaneWatch, Name: rule})
	}
	paged := map[string]bool{}
	cases := 0
	mustRead(t, s, func(tx *Tx) error {
		last, err := tx.LastID(ctx)
		if err != nil {
			return err
		}
		for _, match := range []string{`"plum"*`, `"kiwi"*`, `"lime" "plum"`, `"pea"*`, `"con"*`, `"the" "tail"`, `"zzz"*`} {
			for _, scope := range scopes {
				for _, x := range []int64{MaxCursorID + 1, last / 2, 5} {
					// before= names no id past MaxCursorID; at=newest is
					// that page's cards and MoreOlder.
					q := searchBefore(scope, x, MaxPageLimit)
					if x > MaxCursorID {
						q = searchAt(scope, AtNewest, 0, MaxPageLimit)
					}
					got, err := tx.SearchPage(ctx, match, q)
					if err != nil {
						return err
					}
					rows, err := scanSearch(tx, old[scope.Kind], append(append([]any{match}, laneArgs(scope)...), x, MaxPageLimit+1)...)
					if err != nil {
						return err
					}
					type answer struct {
						Cards     []Card
						MoreOlder bool
					}
					cards, more := rows[:min(len(rows), MaxPageLimit)], len(rows) > MaxPageLimit
					gb, _ := jsonx.Marshal(answer{got.Cards, got.MoreOlder})
					wb, _ := jsonx.Marshal(answer{cards, more})
					if string(gb) != string(wb) {
						t.Errorf("%s %s before=%d: %d cards %v… older %v; the old shape %d %v… older %v", match, scope, x,
							len(got.Cards), cardIDs(got.Cards)[:min(5, len(got.Cards))], got.MoreOlder,
							len(cards), cardIDs(cards)[:min(5, len(cards))], more)
					}
					if more && x > MaxCursorID {
						paged[scope.String()] = true
					}
					cases++
				}
			}
		}
		return nil
	})
	for _, scope := range []Lane{{Kind: LaneFeed, Feed: feeds[0]}, {Kind: LaneTag, Name: "news"}, {Kind: LaneWatch, Name: "kiwi"}} {
		if !paged[scope.String()] {
			t.Errorf("premise: %s never passed one page of %d; the fixture no longer exercises the keyset", scope, MaxPageLimit)
		}
	}
	t.Logf("%d scoped pages compared; more than a page in %v", cases, slices.Sorted(maps.Keys(paged)))
}

// searchPlanRows is spec §8's table for a search (D88): per scope kind, the
// pager's below, above and newer_unread statements.
func searchPlanRows() []planRow {
	const (
		// FTS5 consumes the keyset and its order itself: idxNum 192 is ORDER
		// BY rowid DESC (0x40 | 0x80), 64 ORDER BY rowid ASC, 0 no order; the
		// idxStr's < and > are the rowid bound. So the scan starts at the
		// cursor and the LIMIT stops it; newer_unread's count needs no order.
		ftsBelow = `SCAN f VIRTUAL TABLE INDEX 192:M\d+<`
		ftsAbove = `SCAN f VIRTUAL TABLE INDEX 64:M\d+>`
		ftsCount = `SCAN f VIRTUAL TABLE INDEX 0:M\d+>`
		aJoin    = `SEARCH a USING INTEGER PRIMARY KEY \(rowid=\?\)`
		// The cut is a co-routine of its own, so the articles row is read for
		// the ≤ n rows it keeps and never for a match it passes over: the line
		// that tells this shape from the pre-D76 one, whose CROSS JOIN read
		// each match's row inside the scan (the same three lines for w:).
		cut = `CO-ROUTINE t`
		// The scope tests read an index and never an articles row (D76): f: is
		// one probe of articles_feed, t: one probe of articles_id_feed with the
		// tag's feeds a filter on its feed_id (never an IN-list of probes), w:
		// one probe of watch_hits' key.
		sFeed   = `SEARCH s EXISTS USING COVERING INDEX articles_feed \(feed_id=\? AND id=\? AND rowid=\?\)`
		sTag    = `SEARCH s EXISTS USING COVERING INDEX articles_id_feed \(id=\?\)`
		hExists = `SEARCH h EXISTS USING PRIMARY KEY \(article_id=\? AND rule=\?\)`
		// c: is one probe of category_hits' key, as w: is of watch_hits'
		// (D136).
		cExists = `SEARCH h EXISTS USING PRIMARY KEY \(article_id=\? AND category=\?\)`
		// Under a threshold (D189) the cut reads each candidate's
		// tier from the all lane's tiered twin (D203), one probe that
		// misses at once for an unscored match and never reads its row; the
		// count reads it from the row its join already holds.
		sTier = `SEARCH s EXISTS USING COVERING INDEX articles_tier \(id=\? AND tier>\?\)`
	)
	scopeLine := map[LaneKind]string{LaneFeed: sFeed, LaneTag: sTag, LaneWatch: hExists, LaneCategory: cExists}
	names := map[LaneKind]string{LaneAll: "all", LaneFeed: "f:", LaneTag: "t:", LaneWatch: "w:", LaneCategory: "c:"}
	m := `"con"*`
	var rows []planRow
	for _, k := range []LaneKind{LaneAll, LaneFeed, LaneTag, LaneWatch, LaneCategory} {
		ls := searchPageStmts[k]
		with := func(extra ...any) []any { return append(append([]any{m}, laneArg[k]...), extra...) }
		// below and above: the cut's ≤ n rows sorted once by the outer ORDER
		// BY; newer_unread: no temp b-tree.
		page := func(fts string, more ...string) planWant {
			if line, ok := scopeLine[k]; ok {
				more = append(more, line)
			}
			return wantPlan(fts, append(more, cut, aJoin)...).withTemp()
		}
		count := wantPlan(ftsCount, aJoin)
		if line, ok := scopeLine[k]; ok {
			count = wantPlan(ftsCount, aJoin, line)
		}
		name := "search " + names[k]
		rows = append(rows,
			planRow{name + " below", ls.below, with(5, 100), page(ftsBelow)},
			planRow{name + " above", ls.above, with(5, 100), page(ftsAbove)},
			planRow{name + " newer_unread", ls.newerUnread, with(5), count},
			// The threshold's argument comes before the cursor's.
			planRow{name + " tier below", ls.belowT, with(TierRead, 5, 100), page(ftsBelow, sTier)},
			planRow{name + " tier above", ls.aboveT, with(TierRead, 5, 100), page(ftsAbove, sTier)},
			planRow{name + " tier newer_unread", ls.newerUnreadT, with(TierRead, 5), count},
		)
	}
	return rows
}

func TestPlanSearch(t *testing.T) {
	t.Parallel()
	s := planStore(t)
	runPlanRows(t, s, searchPlanRows())
	rows := map[string]planRow{}
	for _, r := range searchPlanRows() {
		rows[r.name] = r
	}
	old := oldSearchStmts()
	for _, c := range []struct{ row, sql string }{
		// An order or a bound FTS5 cannot consume: +f.rowid plans 0:M1< and a
		// second temp b-tree (every match past the cursor sorted before the
		// cut); f.rowid+0 plans 192:M1, the scan from the newest match rather
		// than from the cursor.
		{"search all below", strings.Replace(rows["search all below"].sql, "ORDER BY f.rowid DESC", "ORDER BY +f.rowid DESC", 1)},
		{"search all below", strings.Replace(rows["search all below"].sql, "f.rowid < ?", "f.rowid+0 < ?", 1)},
		// The pre-D76 shape (each match's row read by the CROSS JOIN before
		// the cut; for w: only the cut's co-routine tells it apart), a scope
		// test that reads the row (its index unnamed), and a t: test that
		// probes the index once per tagged feed.
		{"search f: below", old[LaneFeed]},
		{"search t: below", old[LaneTag]},
		{"search w: below", old[LaneWatch]},
		{"search f: below", strings.Replace(rows["search f: below"].sql, "INDEXED BY articles_feed", "NOT INDEXED", 1)},
		{"search t: below", strings.Replace(rows["search t: below"].sql, "INDEXED BY articles_id_feed", "NOT INDEXED", 1)},
		{"search t: below", strings.Replace(rows["search t: below"].sql, "+s.feed_id IN", "s.feed_id IN", 1)},
	} {
		r := rows[c.row]
		if c.sql == r.sql {
			t.Fatalf("%s: the variant left the statement unchanged", c.row)
		}
		if bad := planProblems(planLines(t, s, c.sql, r.args...), r.want); len(bad) == 0 {
			t.Errorf("%s: a wrong spelling was accepted:\n%s", c.row, c.sql)
		}
	}
}

// Every statement SearchPage can run has a plan row: below, above and
// newer_unread here, and each under a threshold (D189); the unread
// variants are below and above themselves, tiered or not (a search has no
// unread filter), and the scope's exists is the lane's own, which
// TestPlanOrderedLanes asserts.
func TestPlanGateCoversEverySearchStatement(t *testing.T) {
	planned := map[string]bool{}
	for _, r := range searchPlanRows() {
		planned[r.sql] = true
	}
	for k, ls := range searchPageStmts {
		for _, q := range []string{ls.below, ls.above, ls.newerUnread, ls.belowT, ls.aboveT, ls.newerUnreadT} {
			if !planned[q] {
				t.Errorf("no plan row asserts scope %d's statement:\n%s", k, q)
			}
		}
		if ls.belowU != ls.below || ls.aboveU != ls.above || ls.belowUT != ls.belowT || ls.aboveUT != ls.aboveT {
			t.Errorf("scope %d has unread variants of its own, which no plan row asserts", k)
		}
		if ls.exists != laneStmts[k].exists {
			t.Errorf("scope %d's exists is not its lane's:\n%s", k, ls.exists)
		}
	}
	if len(searchPageStmts) != 5 {
		t.Errorf("searchPageStmts has %d scopes, want all, f:, t:, w:, c:", len(searchPageStmts))
	}
}

// D189: a search under a threshold pages only the matches at or
// above it, in every scope: the must article alone at the must threshold,
// and at each threshold and cursor exactly the reference's page with the
// tier in its membership (an unscored match is under every threshold).
func TestSearchTierFilter(t *testing.T) {
	s, ids, lanes := tierStore(t)
	match, _ := BuildMatch("kiwi")
	for _, l := range lanes {
		q := searchAt(l, AtNewest, 0, MaxPageLimit)
		q.MinTier = TierMust
		if p := checkSearchPage(t, s, match, q); !slices.Equal(cardIDs(p.Cards), []int64{ids[4]}) {
			t.Errorf("%s tier must: %v, want [%d]", l, cardIDs(p.Cards), ids[4])
		}
		for _, limit := range []int{1, 2} {
			for _, q := range []PageQuery{
				searchAt(l, AtNewest, 0, limit), searchAt(l, AtOldest, 0, limit), searchAt(l, AtID, ids[1], limit),
				searchAt(l, AtID, ids[3], limit), searchBefore(l, ids[5], limit), searchAfter(l, ids[0], limit),
			} {
				for _, min := range []int{TierSkip, TierMaybe, TierRead, TierMust} {
					q.MinTier = min
					checkSearchPage(t, s, match, q)
				}
			}
		}
	}
}
