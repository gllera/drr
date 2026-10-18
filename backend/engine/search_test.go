package engine

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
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
	if err := json.Unmarshal(b, &doc); err != nil {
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

func searchOf(t *testing.T, s *Store, match string, scope Lane) SetPage {
	t.Helper()
	var p SetPage
	mustRead(t, s, func(tx *Tx) (err error) { p, err = tx.Search(ctx, match, scope); return err })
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

// referenceSearch is the exact-selection check (design §6.1 (a)). In tx it
// reads SQLite's own rank of every match — BM25 uses table-wide statistics,
// so a row's rank is the same in a scoped query, and one snapshot gives the
// same doubles — keeps the members, keeps only the newest window ids when
// window > 0, orders by (rank, id descending) and cuts at SearchCap. It
// catches a search that ranks only the newest matches, applies the scope or
// the LIMIT before the sort, or breaks ties the wrong way. It returns errors
// rather than failing the test, so the concurrent oracle's readers can call
// it from their own goroutines.
func referenceSearch(tx *Tx, match string, member func(int64) bool, window int64) (ids []int64, truncated bool, err error) {
	type hit struct {
		id   int64
		rank float64
	}
	rows, err := tx.tx.QueryContext(ctx, `SELECT rowid, rank FROM articles_fts WHERE articles_fts MATCH ?`, match)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	var hits []hit
	for rows.Next() {
		var h hit
		if err := rows.Scan(&h.id, &h.rank); err != nil {
			return nil, false, err
		}
		if member(h.id) {
			hits = append(hits, h)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	if window > 0 {
		slices.SortFunc(hits, func(a, b hit) int { return int(b.id - a.id) })
		hits = hits[:min(len(hits), int(window))]
	}
	slices.SortFunc(hits, func(a, b hit) int {
		switch {
		case a.rank < b.rank:
			return -1
		case a.rank > b.rank:
			return 1
		}
		return int(b.id - a.id)
	})
	ids = []int64{}
	for _, h := range hits[:min(len(hits), SearchCap)] {
		ids = append(ids, h.id)
	}
	return ids, len(hits) > SearchCap, nil
}

// checkSearch runs Search and the reference in one read transaction and
// fails unless they agree exactly, in order.
func checkSearch(t *testing.T, s *Store, match string, scope Lane) SetPage {
	t.Helper()
	var p SetPage
	mustRead(t, s, func(tx *Tx) (err error) {
		if p, err = tx.Search(ctx, match, scope); err != nil {
			return err
		}
		members := sqlMembers(t, tx, scope)
		want, trunc, err := referenceSearch(tx, match, func(id int64) bool { return members[id] }, searchWindow.Load())
		if err != nil {
			return err
		}
		if got := cardIDs(p.Cards); !slices.Equal(got, want) || p.Truncated != trunc {
			t.Errorf("Search(%s, %s) = %d cards %v… truncated %v; want %d %v… truncated %v", match, scope,
				len(got), got[:min(5, len(got))], p.Truncated, len(want), want[:min(5, len(want))], trunc)
		}
		return nil
	})
	return p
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
		p := checkSearch(t, s, match, Lane{Kind: LaneAll})
		got := cardIDs(p.Cards)
		slices.Sort(got)
		if !slices.Equal(got, c.want) {
			t.Errorf("%q (%s) matched %v, want %v", c.q, match, got, c.want)
		}
	}
}

// Design §6.1 (c): repetition beats a single mention, a shorter title beats
// a longer one, identical titles come newest first; cards carry the rows.
func TestSearchRanksObviousOrders(t *testing.T) {
	s := openT(t, Options{})
	feed := addFeed(t, s, "https://q.example/f")
	once := phase(t, s, 1000, feed, "kiwi one two three four").IDs[0]
	twice := phase(t, s, 1001, feed, "kiwi kiwi one two three").IDs[0]
	short := phase(t, s, 1002, feed, "kiwi").IDs[0]
	same := phase(t, s, 1003, feed, "kiwi pie", "kiwi pie", "kiwi pie").IDs
	mark(t, s, true, same[1])
	p := checkSearch(t, s, `"kiwi"*`, Lane{Kind: LaneAll})
	want := []int64{short, same[2], same[1], same[0], twice, once}
	if got := cardIDs(p.Cards); !slices.Equal(got, want) {
		t.Errorf("rank order = %v, want %v (short, identical newest first, twice, once)", got, want)
	}
	if c := p.Cards[2]; c.ID != same[1] || !c.Read || c.Title != "kiwi pie" || c.W != 1003 || c.Feed != feed {
		t.Errorf("card = %+v", c)
	}
	if st := settingsOf(t, s); p.Gen != st.Gen || p.RGen != st.RGen || p.Truncated {
		t.Errorf("gen/rgen %d/%d truncated %v; settings %d/%d", p.Gen, p.RGen, p.Truncated, st.Gen, st.RGen)
	}
}

// SearchCap cards at most, Truncated exactly when more matched.
func TestSearchCapsAtFiveHundred(t *testing.T) {
	s := openT(t, Options{})
	feed := addFeed(t, s, "https://q.example/f")
	titles := make([]string, SearchCap+1)
	for i := range titles {
		titles[i] = fmt.Sprintf("plum %d", i)
	}
	phase(t, s, 1000, feed, titles...)
	if p := checkSearch(t, s, `"plum"*`, Lane{Kind: LaneAll}); len(p.Cards) != SearchCap || !p.Truncated {
		t.Errorf("%d matches: %d cards, truncated %v; want %d, true", SearchCap+1, len(p.Cards), p.Truncated, SearchCap)
	}
	mustWrite(t, s, func(tx *Tx) error {
		_, err := tx.DeleteFeed(ctx, feed)
		return err
	})
	feed = addFeed(t, s, "https://q.example/g")
	phase(t, s, 2000, feed, titles[:SearchCap]...)
	if p := checkSearch(t, s, `"plum"*`, Lane{Kind: LaneAll}); len(p.Cards) != SearchCap || p.Truncated {
		t.Errorf("%d matches: %d cards, truncated %v; want all, false", SearchCap, len(p.Cards), p.Truncated)
	}
}

// rankStore is design §6.1 (b)'s "best matches are the oldest" fixture, once
// unscoped and once per scope kind:
//   - feed "plain": quux in three groups, oldest best — A (100) "quux quux
//     quux quux", B (450) "quux quux plain", C (100) "quux plain tail";
//   - feed "in" (tag "in", rule inrule): zorb in the same three groups, every
//     title carrying "inmark";
//   - feed "out": 600 newer noise titles "zorb ×8" that outrank every zorb
//     in "in", so a scope applied after the cap — or outside the bound —
//     would return none of "in".
func rankStore(t *testing.T) (s *Store, in int) {
	t.Helper()
	s = openT(t, Options{})
	plain := addFeed(t, s, "https://q.example/plain")
	in = addFeed(t, s, "https://q.example/in", func(f *NewFeed) { f.Tag = "in" })
	out := addFeed(t, s, "https://q.example/out")
	setRule(t, s, "inrule", "title=/inmark/", 1)
	groups := func(feed int, stamp int64, best, mid, worst string) {
		for _, g := range []struct {
			n     int
			title string
		}{{100, best}, {450, mid}, {100, worst}} {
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
	return s, in
}

func TestSearchSelectsTheExactTopUnderBothRankings(t *testing.T) {
	s, in := rankStore(t)
	cases := []struct {
		match string
		scope Lane
	}{
		{`"quux"*`, Lane{Kind: LaneAll}},
		{`"zorb"*`, Lane{Kind: LaneFeed, Feed: in}},
		{`"zorb"*`, Lane{Kind: LaneTag, Name: "in"}},
		{`"zorb"*`, Lane{Kind: LaneWatch, Name: "inrule"}},
	}
	for _, c := range cases {
		exact := checkSearch(t, s, c.match, c.scope)
		if len(exact.Cards) != SearchCap || !exact.Truncated {
			t.Errorf("%s %s exact: %d cards, truncated %v; want a truncated %d", c.match, c.scope, len(exact.Cards), exact.Truncated, SearchCap)
		}
		restore := SetSearchRankWindowForTest(600)
		bounded := checkSearch(t, s, c.match, c.scope)
		restore()
		if slices.Equal(cardIDs(exact.Cards), cardIDs(bounded.Cards)) {
			t.Errorf("%s %s: the bounded ranking returned the exact list; the fixture no longer tells them apart", c.match, c.scope)
		}
		if len(bounded.Cards) != SearchCap {
			t.Errorf("%s %s bounded: %d cards, want %d (the scope sits inside the bound)", c.match, c.scope, len(bounded.Cards), SearchCap)
		}
	}
}

// Review Focus 5: a narrow scope whose hits rank below the global top 500
// still returns them all — the scope is inside the statement, before the cap.
func TestSearchScopeIsInsideTheStatement(t *testing.T) {
	s, in := rankStore(t)
	for _, c := range []struct {
		scope Lane
		want  int
	}{{Lane{Kind: LaneAll}, 0}, {Lane{Kind: LaneFeed, Feed: in}, SearchCap}} {
		p := searchOf(t, s, `"zorb"*`, c.scope)
		n := 0
		for _, card := range p.Cards {
			if card.Feed == in {
				n++
			}
		}
		if n != c.want {
			t.Errorf("%s: %d of the cards are feed in's, want %d", c.scope, n, c.want)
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
	if got, de := searchOf(t, s, match, Lane{Kind: LaneAll}), searchOf(t, s, `"de"`, Lane{Kind: LaneAll}); !slices.Equal(cardIDs(got.Cards), cardIDs(de.Cards)) || len(de.Cards) != 2 {
		t.Errorf("%s = %v, want what \"de\" alone matches, %v", match, cardIDs(got.Cards), cardIDs(de.Cards))
	}
	if p := searchOf(t, s, `"ᦰᦰᦰ"*`, Lane{Kind: LaneAll}); len(p.Cards) != 0 {
		t.Errorf("the dropped word alone matched %v", cardIDs(p.Cards))
	}
}

// A done context fails Search with ctx's own error, unwrapped (D55
// classifies it), and leaves the pool usable. Search reads settings first, so
// here the error comes before the MATCH statement starts; an interrupt
// INSIDE a ranking step is proved on the 1M store (perfdb's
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
			_, err := tx.Search(c, `"melon"*`, Lane{Kind: LaneAll})
			if !errors.Is(err, want) {
				t.Errorf("Search under a done context = %v, want %v", err, want)
			}
			return nil
		})
	}
	if p := searchOf(t, s, `"melon"*`, Lane{Kind: LaneAll}); len(p.Cards) != 2 {
		t.Errorf("the pool did not survive: %+v", p)
	}
}

// Results are identical whenever the matches fit the window (spec §4.3).
func TestSearchBoundedEqualsExactWhenItFits(t *testing.T) {
	s, in := rankStore(t)
	for _, c := range []struct {
		match string
		scope Lane
	}{
		{`"quux" "tail"`, Lane{Kind: LaneAll}},
		{`"zorb" "tail"`, Lane{Kind: LaneTag, Name: "in"}},
		{`"plain"*`, Lane{Kind: LaneAll}},
		{`"zorb"*`, Lane{Kind: LaneFeed, Feed: in}},
	} {
		exact := searchOf(t, s, c.match, c.scope)
		restore := SetSearchRankWindowForTest(20_000)
		bounded := searchOf(t, s, c.match, c.scope)
		restore()
		if !slices.Equal(cardIDs(exact.Cards), cardIDs(bounded.Cards)) || exact.Truncated != bounded.Truncated {
			t.Errorf("%s %s: bounded %v… ≠ exact %v…", c.match, c.scope, cardIDs(bounded.Cards)[:3], cardIDs(exact.Cards)[:3])
		}
	}
}

// An orphan FTS row (corruption only) is never a card but still counts
// toward the cap (the unscoped LEFT JOIN keeps it, design §3.5); a set lane is
// not a scope.
func TestSearchOrphanRowsAndBadScopes(t *testing.T) {
	s := openT(t, Options{})
	feed := addFeed(t, s, "https://q.example/f")
	phase(t, s, 1000, feed, "fig", "fig jam", "figs")
	exec(t, s, `INSERT INTO articles_fts(rowid, tf) VALUES (9999, 'fig')`)
	if p := searchOf(t, s, `"fig"*`, Lane{Kind: LaneAll}); len(p.Cards) != 3 || p.Truncated {
		t.Errorf("with an orphan FTS row: %d cards, truncated %v; want the 3 articles", len(p.Cards), p.Truncated)
	}
	// 497 more: 500 articles and the orphan are 501 matches. The orphan's
	// one-word row ranks first and takes one of the 501 slots: 499 cards and
	// truncated (one real match is left out). An orphan that did not count
	// would answer all 500, not truncated.
	more := make([]string, 497)
	for i := range more {
		more[i] = fmt.Sprint("fig tart ", i)
	}
	phase(t, s, 2000, feed, more...)
	if p := searchOf(t, s, `"fig"*`, Lane{Kind: LaneAll}); len(p.Cards) != SearchCap-1 || !p.Truncated || slices.Contains(cardIDs(p.Cards), 9999) {
		t.Errorf("500 articles and the orphan: %d cards, truncated %v; want %d cards, truncated, no orphan", len(p.Cards), p.Truncated, SearchCap-1)
	}
	for _, scope := range []Lane{{Kind: LaneSaved}, {Kind: LaneSearch}, {}} {
		err := s.Read(ctx, func(tx *Tx) error { _, err := tx.Search(ctx, `"fig"`, scope); return err })
		if err == nil {
			t.Errorf("Search accepted the scope %s", scope)
		}
	}
}

// oldSearchScope and oldSearchStmts are the scoped statements before D76,
// kept as TestScopedSearchMatchesTheOldShape's oracle: the scope read each
// match's articles row (a CROSS JOIN, FTS5 outer) before ranking.
var oldSearchScope = map[LaneKind]string{
	LaneFeed:  `%[1]s.feed_id = ?2`,
	LaneTag:   `%[1]s.feed_id IN (SELECT id FROM feeds WHERE tag = ?2)`,
	LaneWatch: `EXISTS (SELECT 1 FROM watch_hits h WHERE h.article_id = %[1]s.id AND h.rule = ?2)`,
}

func oldSearchStmts() map[LaneKind]searchSQL {
	limit := fmt.Sprint(SearchCap + 1)
	const leftCols = `t.id, a.feed_id, coalesce(a.published, a.fetched_at), coalesce(a.title, ''), a.read`
	out := map[LaneKind]searchSQL{}
	for k, pred := range oldSearchScope {
		out[k] = searchSQL{
			exact: `SELECT ` + cardCols + ` FROM articles_fts f CROSS JOIN articles a ON a.id = f.rowid
WHERE f.articles_fts MATCH ?1 AND ` + fmt.Sprintf(pred, "a") + `
ORDER BY f.rank, f.rowid DESC LIMIT ` + limit,
			bounded: `SELECT ` + leftCols + `
FROM (SELECT id, r FROM (SELECT f.rowid AS id, f.rank AS r FROM articles_fts f CROSS JOIN articles s ON s.id = f.rowid
      WHERE f.articles_fts MATCH ?1 AND ` + fmt.Sprintf(pred, "s") + `
      ORDER BY f.rowid DESC LIMIT ?3)
      ORDER BY r, id DESC LIMIT ` + limit + `) t
LEFT JOIN articles a ON a.id = t.id
ORDER BY t.r, t.id DESC`,
		}
	}
	return out
}

// scanSearch runs a search statement and reads it as Search does: at most
// SearchCap cards, Truncated past them, a row with no article counted and
// skipped.
func scanSearch(tx *Tx, q string, args ...any) (cards []Card, truncated bool, err error) {
	rows, err := tx.tx.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	cards = []Card{}
	n := 0
	for rows.Next() {
		if n++; n > SearchCap {
			truncated = true
			break
		}
		var (
			id      int64
			feed, w sql.NullInt64
			title   sql.NullString
			read    sql.NullBool
		)
		if err := rows.Scan(&id, &feed, &w, &title, &read); err != nil {
			return nil, false, err
		}
		if feed.Valid {
			cards = append(cards, Card{ID: id, Feed: int(feed.Int64), W: w.Int64, Title: title.String, Read: read.Bool})
		}
	}
	return cards, truncated, rows.Err()
}

// scopeStore is TestScopedSearchMatchesTheOldShape's fixture: five feeds —
// two tagged "news" (the first is feed 0), two "tech", one untagged — rules
// kiwi and lime, and about 1,900 articles over several fetches whose titles
// draw repeated words from a small vocabulary, so ranks spread and tie,
// every fourth article is read, every other one has a published time, and
// "plum" matches past 501 in feed 0, in tag news and under rule kiwi.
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

// D76: the scoped statements rank inside FTS5 and test the scope from
// indexes alone, yet on a consistent store they answer exactly what the
// pre-D76 statements answered — the same cards, field for field, in the same
// order, with the same Truncated — for every scope kind, exact and bounded,
// over scopes that pass 501 matches, scopes that do not, and scopes that are
// empty or name nothing. Both run in one read transaction.
func TestScopedSearchMatchesTheOldShape(t *testing.T) {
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
	truncated := map[string]bool{}
	cases := 0
	for _, window := range []int{0, 50, 600, 100_000} {
		restore := SetSearchRankWindowForTest(window)
		mustRead(t, s, func(tx *Tx) error {
			for _, match := range []string{`"plum"*`, `"kiwi"*`, `"lime" "plum"`, `"pea"*`, `"con"*`, `"the" "tail"`, `"zzz"*`} {
				for _, scope := range scopes {
					got, err := tx.Search(ctx, match, scope)
					if err != nil {
						return err
					}
					q, args := old[scope.Kind].exact, append([]any{match}, laneArgs(scope)...)
					if window > 0 {
						q, args = old[scope.Kind].bounded, append(args, window)
					}
					cards, trunc, err := scanSearch(tx, q, args...)
					if err != nil {
						return err
					}
					type answer struct {
						Cards     []Card
						Truncated bool
					}
					gb, _ := json.Marshal(answer{got.Cards, got.Truncated})
					wb, _ := json.Marshal(answer{cards, trunc})
					if string(gb) != string(wb) {
						t.Errorf("window %d, %s %s: %d cards %v… truncated %v; the old shape %d %v… truncated %v", window, match, scope,
							len(got.Cards), cardIDs(got.Cards)[:min(5, len(got.Cards))], got.Truncated,
							len(cards), cardIDs(cards)[:min(5, len(cards))], trunc)
					}
					if trunc {
						truncated[scope.String()] = true
					}
					cases++
				}
			}
			return nil
		})
		restore()
	}
	for _, scope := range []Lane{{Kind: LaneFeed, Feed: feeds[0]}, {Kind: LaneTag, Name: "news"}, {Kind: LaneWatch, Name: "kiwi"}} {
		if !truncated[scope.String()] {
			t.Errorf("premise: %s never passed %d matches; the fixture no longer exercises the cap", scope, SearchCap+1)
		}
	}
	t.Logf("%d scoped searches compared; truncated in %v", cases, slices.Sorted(maps.Keys(truncated)))
}

// Review Focus 4 (D76): an orphan FTS row — corruption only, store check
// reports it — that falls inside a scope counts toward the 501 cap and is
// never listed, as in the unscoped search. Only a w: scope can hold one: its
// test reads watch_hits, while f: and t: test the article's own feed, which
// an orphan has none of, so there it is outside the scope and counts for
// nothing. Both rankings.
func TestScopedSearchOrphanRowsCountTowardTheCap(t *testing.T) {
	s := openT(t, Options{})
	feed := addFeed(t, s, "https://q.example/f", func(f *NewFeed) { f.Tag = "food" })
	setRule(t, s, "fig", "title=/fig/", 1)
	phase(t, s, 1000, feed, "fig", "fig jam", "figs")
	exec(t, s, `INSERT INTO articles_fts(rowid, tf) VALUES (9999, 'fig')`)
	exec(t, s, `INSERT INTO watch_hits(article_id, rule, read) VALUES (9999, 'fig', 0)`)
	watch, byFeed, byTag := Lane{Kind: LaneWatch, Name: "fig"}, Lane{Kind: LaneFeed, Feed: feed}, Lane{Kind: LaneTag, Name: "food"}
	check := func(stage string, want map[Lane]int, trunc map[Lane]bool) {
		t.Helper()
		for _, window := range []int{0, 20_000} {
			restore := SetSearchRankWindowForTest(window)
			for _, scope := range []Lane{watch, byFeed, byTag} {
				p := searchOf(t, s, `"fig"*`, scope)
				if len(p.Cards) != want[scope] || p.Truncated != trunc[scope] || slices.Contains(cardIDs(p.Cards), 9999) {
					t.Errorf("%s, window %d, %s: %d cards, truncated %v, orphan listed %v; want %d, %v, false", stage, window, scope,
						len(p.Cards), p.Truncated, slices.Contains(cardIDs(p.Cards), 9999), want[scope], trunc[scope])
				}
			}
			restore()
		}
	}
	check("3 articles and the orphan", map[Lane]int{watch: 3, byFeed: 3, byTag: 3}, nil)
	// 497 more: 500 articles. Under w: the orphan's one-word row ranks first
	// and takes one of the 501 slots: 499 cards and truncated (one real match
	// is left out); an orphan that did not count would answer all 500, not
	// truncated. Under f: and t: it is outside the scope: all 500.
	more := make([]string, 497)
	for i := range more {
		more[i] = fmt.Sprint("fig tart ", i)
	}
	phase(t, s, 2000, feed, more...)
	check("500 articles and the orphan", map[Lane]int{watch: SearchCap - 1, byFeed: SearchCap, byTag: SearchCap},
		map[Lane]bool{watch: true})
}

func searchPlanRows() []planRow {
	const (
		ftsExact = `SCAN f VIRTUAL TABLE INDEX 0:M\d+`
		// 192 is FTS5's ORDER BY rowid DESC (0x40 | 0x80): FTS5 itself yields
		// the newest matches first and the window's LIMIT stops it.
		ftsBounded = `SCAN f VIRTUAL TABLE INDEX 192:M\d+`
		aLeft      = `SEARCH a USING INTEGER PRIMARY KEY \(rowid=\?\) LEFT-JOIN`
		// The scope tests read an index and never an articles row (D76): f: is
		// one probe of articles_feed, t: one probe of articles_id_feed with the
		// tag's feeds a filter on its feed_id (never an IN-list of probes), w:
		// one probe of watch_hits' key.
		sFeed   = `SEARCH s EXISTS USING COVERING INDEX articles_feed \(feed_id=\? AND id=\? AND rowid=\?\)`
		sTag    = `SEARCH s EXISTS USING COVERING INDEX articles_id_feed \(id=\?\)`
		hExists = `SEARCH h EXISTS USING PRIMARY KEY \(article_id=\? AND rule=\?\)`
	)
	m := `"con"*`
	return []planRow{
		{"search all, exact", searchStmts[LaneAll].exact, []any{m}, wantPlan(ftsExact, aLeft).withTemp()},
		{"search all, bounded", searchStmts[LaneAll].bounded, []any{m, 600}, wantPlan(ftsBounded, aLeft).withTemp()},
		{"search f:, exact", searchStmts[LaneFeed].exact, []any{m, 0}, wantPlan(ftsExact, sFeed, aLeft).withTemp()},
		{"search t:, exact", searchStmts[LaneTag].exact, []any{m, "big"}, wantPlan(ftsExact, sTag, aLeft).withTemp()},
		{"search w:, exact", searchStmts[LaneWatch].exact, []any{m, "x"}, wantPlan(ftsExact, hExists, aLeft).withTemp()},
		{"search f:, bounded", searchStmts[LaneFeed].bounded, []any{m, 0, 600}, wantPlan(ftsBounded, sFeed, aLeft).withTemp()},
		{"search t:, bounded", searchStmts[LaneTag].bounded, []any{m, "big", 600}, wantPlan(ftsBounded, sTag, aLeft).withTemp()},
		{"search w:, bounded", searchStmts[LaneWatch].bounded, []any{m, "x", 600}, wantPlan(ftsBounded, hExists, aLeft).withTemp()},
	}
}

func TestPlanSearch(t *testing.T) {
	s := planStore(t)
	runPlanRows(t, s, searchPlanRows())
	// The bounded rows bite: a window whose rowid order FTS5 cannot consume
	// plans 0:M1 and a second temp b-tree — every match sorted, exact
	// ranking's cost under the bounded name — and is rejected.
	bounded := searchPlanRows()[1]
	for _, spelling := range []string{"ORDER BY f.rowid+0 DESC LIMIT ?2", "ORDER BY +f.rowid DESC LIMIT ?2"} {
		q := strings.Replace(bounded.sql, "ORDER BY f.rowid DESC LIMIT ?2", spelling, 1)
		if q == bounded.sql {
			t.Fatalf("%s: the window's ORDER BY was not found", bounded.name)
		}
		if bad := planProblems(planLines(t, s, q, bounded.args...), bounded.want); len(bad) == 0 {
			t.Errorf("a bounded search spelled %q was accepted", spelling)
		}
	}
	// The scoped rows bite: the pre-D76 shape (each match's row read by the
	// CROSS JOIN before ranking), a scope test that reads the row (its index
	// unnamed), and a t: test that probes the index once per tagged feed are
	// each rejected.
	rows := map[string]planRow{}
	for _, r := range searchPlanRows() {
		rows[r.name] = r
	}
	old := oldSearchStmts()
	for _, c := range []struct{ row, sql string }{
		{"search f:, exact", old[LaneFeed].exact},
		{"search t:, exact", old[LaneTag].exact},
		{"search w:, exact", old[LaneWatch].exact},
		{"search f:, bounded", old[LaneFeed].bounded},
		{"search t:, bounded", old[LaneTag].bounded},
		{"search w:, bounded", old[LaneWatch].bounded},
		{"search f:, exact", strings.Replace(rows["search f:, exact"].sql, "INDEXED BY articles_feed", "NOT INDEXED", 1)},
		{"search t:, exact", strings.Replace(rows["search t:, exact"].sql, "INDEXED BY articles_id_feed", "NOT INDEXED", 1)},
		{"search t:, bounded", strings.Replace(rows["search t:, bounded"].sql, "+s.feed_id IN", "s.feed_id IN", 1)},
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

func TestPlanGateCoversEverySearchStatement(t *testing.T) {
	planned := map[string]bool{}
	for _, r := range searchPlanRows() {
		planned[r.sql] = true
	}
	for k, ss := range searchStmts {
		for _, q := range []string{ss.exact, ss.bounded} {
			if !planned[q] {
				t.Errorf("no plan row asserts scope %d's statement:\n%s", k, q)
			}
		}
	}
	if len(searchStmts) != 4 {
		t.Errorf("searchStmts has %d scopes, want all, f:, t:, w:", len(searchStmts))
	}
}
