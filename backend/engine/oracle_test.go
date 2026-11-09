package engine

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"math/rand/v2"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// The brute-force oracle, sequential (design §6.1): a seeded walk of random
// operations through the engine and the model alike; after EVERY operation
// the counters equal a recount (spec §8) and three random queries — a page,
// the saved lane, a search — equal the model's answer. Paging sessions commit
// between page requests and compare each request with the model at request
// time (no snapshot pinning, spec §4.2). Every mark's result is compared too.

// oracleWords tokenize identically under Fold and unicode61 (ASCII, accented
// Latin, Greek), with prefix collisions (co/con/contra, de/des/desde) and one
// common word, so searches span several pages.
var oracleWords = []string{
	"co", "con", "contra", "contrato", "de", "des", "desde", "la", "las", "news", "news", "news", "news", "news", "news",
	"café", "más", "année", "über", "naïve", "λόγος", "λογική", "go", "rust", "release", "2026", "x",
}

var oracleSpecs = []string{"title=/news/", "title=/con|des/", "lang=en", "title=/λ/i", "any=/rust/"}

// oracleTree is the walk's category tree (D136), added in this
// order, so its ids are 0, 1 and 2: branch 0 at the top with its child 1, and
// branch 2 at the top. Its lanes are c:0 (its own hits and its child's,
// rolled up), c:1, c:none and c:9, a token naming nothing; c:2's hits are
// walked through the marks' mirror and counts.
var oracleTree = []NewCategory{{Parent: TopLevel, Name: "c0"}, {Parent: 0, Name: "c1"}, {Parent: TopLevel, Name: "c2"}}

type oracle struct {
	t     *testing.T
	s     *Store
	m     *model
	rng   *rand.Rand
	now   int64
	feeds []int // existing feeds, ascending
	urls  int
	// onCommit runs inside every write transaction, after the engine call
	// and the model's mirror of it, before COMMIT: the concurrent driver
	// records its snapshots there (oracle_concurrent_test.go).
	onCommit func(*Tx) error
	// watch is the Watchlist appendBatch pre-matches with (D77), read at
	// some earlier append and kept across rule edits on purpose, so the
	// model — which matches with the rules live at insert — checks that a
	// stale verdict never decides. watchRng picks when to re-read it (or to
	// pre-match nothing), apart from rng so the walk replays as before.
	watch    *Watchlist
	watchRng *rand.Rand
	// searchRng draws each search's page request (D88), apart from rng so
	// the walk replays as it did when a search was one request.
	searchRng *rand.Rand
	// seen counts what the walk exercised, so a vocabulary or weight change
	// that makes it vacuous fails instead of passing quietly.
	seen struct {
		pages, ats, newerUnread, moreOlder, searches, searchMore, lanes, sessions, emptyPhases, staleWatch int
		catPages, catSearches, catLanes, resorts, staleSorts                                               int
	}
}

func newOracle(t *testing.T, seed uint64) *oracle {
	o := &oracle{t: t, s: openT(t, Options{}), m: newModel(),
		rng: rand.New(rand.NewPCG(seed, 2026)), now: 20_000 * day} //nolint:gosec // G404: a fixed seed is the point — the walk must replay
	o.watchRng = rand.New(rand.NewPCG(seed, 77))  //nolint:gosec // G404: as rng
	o.searchRng = rand.New(rand.NewPCG(seed, 88)) //nolint:gosec // G404: as rng
	for range 3 {
		o.addFeed()
	}
	o.write(func(tx *Tx) error {
		for i, c := range oracleTree {
			id, err := tx.AddCategory(ctx, c)
			if err != nil {
				return err
			}
			if id != int64(i) {
				t.Fatalf("premise: branch %q is id %d, want %d", c.Name, id, i)
			}
			o.m.tree[id] = c.Parent
		}
		return nil
	})
	return o
}

func (o *oracle) pick(n int) int { return o.rng.IntN(n) }

func (o *oracle) read(fn func(*Tx) error) {
	o.t.Helper()
	mustRead(o.t, o.s, fn)
}

// write runs fn — the engine call AND the model's mirror of it — in one
// write transaction, then onCommit, then COMMIT.
func (o *oracle) write(fn func(*Tx) error) {
	o.t.Helper()
	mustWrite(o.t, o.s, func(tx *Tx) error {
		if err := fn(tx); err != nil {
			return err
		}
		if o.onCommit != nil {
			return o.onCommit(tx)
		}
		return nil
	})
}

func (o *oracle) addFeed() {
	o.urls++
	url, exp := fmt.Sprintf("https://o.example/%d", o.urls), []int{0, 0, 0, 1, 3}[o.pick(5)]
	o.write(func(tx *Tx) error {
		id, err := tx.InsertFeed(ctx, NewFeed{URL: url, Title: url, ExpireDays: exp})
		if err != nil {
			return err
		}
		o.m.tag[id], o.m.exp[id] = "", exp
		o.feeds = append(o.feeds, id)
		return nil
	})
}

func (o *oracle) title() string {
	if o.pick(15) == 0 {
		return ""
	}
	var w []string
	for range 1 + o.pick(6) {
		w = append(w, oracleWords[o.pick(len(oracleWords))])
	}
	if o.pick(4) == 0 {
		w[0] = strings.ToUpper(w[0]) + "!"
	}
	return strings.Join(w, " ")
}

func (o *oracle) ids() []int64 {
	out := make([]int64, len(o.m.arts))
	for i, a := range o.m.arts {
		out[i] = a.id
	}
	return out
}

// queryGen draws random requests over a model: the sequential walk's and,
// over a snapshot, the concurrent readers'.
type queryGen struct {
	m   *model
	rng *rand.Rand
}

func (g queryGen) pick(n int) int { return g.rng.IntN(n) }

// id is an existing id, a deleted or never-allocated one, 0 or the largest
// cursor.
func (g queryGen) id() int64 {
	var top int64
	if n := len(g.m.arts); n > 0 {
		top = g.m.arts[n-1].id
	}
	switch r := g.pick(10); {
	case r < 6 && len(g.m.arts) > 0:
		return g.m.arts[g.pick(len(g.m.arts))].id
	case r < 8:
		return int64(g.pick(int(top) + 4))
	case r < 9:
		return 0
	}
	return MaxCursorID
}

// lane is an ordered lane, sometimes a token naming nothing.
func (g queryGen) lane() Lane {
	switch g.pick(10) {
	case 0, 1:
		return Lane{Kind: LaneAll}
	case 2, 3:
		feeds := slices.Sorted(maps.Keys(g.m.tag))
		return Lane{Kind: LaneFeed, Feed: feeds[g.pick(len(feeds))]}
	case 4:
		return Lane{Kind: LaneFeed, Feed: 900 + g.pick(5)}
	case 5:
		return Lane{Kind: LaneTag, Name: []string{"t0", "t1", "t2", "nope"}[g.pick(4)]}
	case 6, 7:
		return Lane{Kind: LaneWatch, Name: []string{"r0", "r1", "r2", "nope"}[g.pick(4)]}
	}
	return Lane{Kind: LaneCategory, Category: []int64{0, 1, NoCategory, 9}[g.pick(4)]}
}

func (g queryGen) pageQuery() PageQuery {
	q := PageQuery{Lane: g.lane(), Unread: g.pick(2) == 0, Limit: []int{1, 2, 3, 7, 100}[g.pick(5)]}
	switch g.pick(3) {
	case 0:
		q.Cursor = Cursor{Kind: CursorAt, Anchor: AnchorKind(g.pick(4))}
		if q.Cursor.Anchor == AtID {
			q.Cursor.ID = g.id()
		}
	case 1:
		q.Cursor = Cursor{Kind: CursorBefore, ID: g.id()}
	default:
		q.Cursor = Cursor{Kind: CursorAfter, ID: g.id()}
	}
	return q
}

// search is a query and its page request (D88).
func (g queryGen) search() (string, PageQuery) {
	q, scope := g.searchText()
	return q, g.searchPage(scope)
}

// searchPage is pageQuery's cursor and limit over scope, with no unread
// filter and no first_unread anchor, which a search refuses.
func (g queryGen) searchPage(scope Lane) PageQuery {
	pq := g.pageQuery()
	pq.Lane, pq.Unread = scope, false
	if pq.Cursor.Kind == CursorAt && pq.Cursor.Anchor == AtFirstUnread {
		pq.Cursor.Anchor = AtNewest
	}
	return pq
}

// searchText is a query and its scope: all, or an ordered lane.
func (g queryGen) searchText() (string, Lane) {
	if g.pick(5) == 0 { // the common word: hundreds of matches, several pages
		return []string{"news", "NEW", "new"}[g.pick(3)], Lane{Kind: LaneAll}
	}
	var w []string
	for range 1 + g.pick(3) {
		word := oracleWords[g.pick(len(oracleWords))]
		if r := []rune(word); len(r) > 3 && g.pick(2) == 0 {
			word = string(r[:3+g.pick(len(r)-3)]) // a prefix
		}
		w = append(w, word)
	}
	scope := Lane{Kind: LaneAll}
	if g.pick(2) == 0 {
		scope = g.lane()
	}
	return strings.Join(w, " "), scope
}

func (o *oracle) gen() queryGen { return queryGen{m: o.m, rng: o.rng} }

func pageString(p Page) string {
	at := "null"
	if p.At != nil {
		at = fmt.Sprintf("%+v", *p.At)
	}
	return fmt.Sprintf("cards %v at %s older %v newer %v newer_unread %d", cardIDs(p.Cards), at, p.MoreOlder, p.MoreNewer, p.NewerUnread)
}

// pageDiff compares a page with the model's (gen and rgen aside); "" when
// they agree.
func pageDiff(m *model, q PageQuery, got Page) string {
	return diffPages(fmt.Sprintf("ListPage(%s unread=%v cursor=%+v limit=%d)", q.Lane, q.Unread, q.Cursor, q.Limit), got, m.page(q))
}

// diffPages compares got (gen and rgen aside) with want, exactly: every card
// field for field and in order, at, both flags and newer_unread; "" when
// they agree, else call's difference.
func diffPages(call string, got, want Page) string {
	got.Gen, got.RGen = 0, 0
	if reflect.DeepEqual(got, want) {
		return ""
	}
	return fmt.Sprintf("%s:\n got %s\nwant %s", call, pageString(got), pageString(want))
}

// savedDiff compares the saved lane with the model's.
func savedDiff(m *model, got SetPage) string {
	got.Gen, got.RGen = 0, 0
	if want := m.saved(); !reflect.DeepEqual(got, want) {
		return fmt.Sprintf("ListSaved = %v (truncated %v), want %v (%v)", cardIDs(got.Cards), got.Truncated, cardIDs(want.Cards), want.Truncated)
	}
	return ""
}

// ftsMatches is the match set FTS5 itself returns for match.
func ftsMatches(tx *Tx, match string) (map[int64]bool, error) {
	rows, err := tx.tx.QueryContext(ctx, `SELECT rowid FROM articles_fts WHERE articles_fts MATCH ?`, match)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]bool{}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out[id] = true
	}
	return out, rows.Err()
}

// searchDiff runs SearchPage in tx and compares it with the model:
// BuildMatch agrees with the 3-letter rule; FTS5's match set equals the
// model's (whole words, the last-word prefix, AND); and the page is EXACTLY
// the model's page over the scope's matches (design §6.1 (a), D88): spec
// §4.2's cards, at, flags and newer_unread, newest first. It returns the
// difference ("" when none) and the page.
func searchDiff(tx *Tx, m *model, q string, pq PageQuery) (string, Page, error) {
	match, ok := BuildMatch(q)
	all, mok := m.searchSet(q, Lane{Kind: LaneAll})
	if ok != mok {
		return fmt.Sprintf("BuildMatch(%q) ok = %v, the model's 3-letter rule says %v", q, ok, mok), Page{}, nil
	}
	if !ok {
		return "", Page{}, nil
	}
	got, err := tx.SearchPage(ctx, match, pq)
	if err != nil {
		return "", got, err
	}
	fts, err := ftsMatches(tx, match)
	if err != nil {
		return "", got, err
	}
	if !maps.Equal(fts, all) {
		return fmt.Sprintf("FTS5 matches %s (%q): %d ids, the model %d", match, q, len(fts), len(all)), got, nil
	}
	want, _ := m.searchPage(q, pq)
	return diffPages(fmt.Sprintf("SearchPage(%s %q, %s cursor=%+v limit=%d)", match, q, pq.Lane, pq.Cursor, pq.Limit), got, want), got, nil
}

// checkPage compares one ListPage with the model's page.
func (o *oracle) checkPage(q PageQuery) Page {
	o.t.Helper()
	var got Page
	o.read(func(tx *Tx) (err error) { got, err = tx.ListPage(ctx, q); return err })
	o.seen.pages += min(len(got.Cards), 1)
	o.seen.ats += min(len(got.Cards), boolInt(got.At != nil))
	o.seen.newerUnread += boolInt(got.NewerUnread > 0)
	o.seen.moreOlder += boolInt(got.MoreOlder && got.MoreNewer)
	o.seen.catPages += boolInt(q.Lane.Kind == LaneCategory && len(got.Cards) > 0)
	if d := pageDiff(o.m, q, got); d != "" {
		o.t.Fatal(d)
	}
	return got
}

func (o *oracle) checkSaved() {
	o.t.Helper()
	var got SetPage
	o.read(func(tx *Tx) (err error) { got, err = tx.ListSaved(ctx); return err })
	if d := savedDiff(o.m, got); d != "" {
		o.t.Fatal(d)
	}
}

func (o *oracle) checkSearch(q string, pq PageQuery) {
	o.t.Helper()
	o.read(func(tx *Tx) error {
		d, got, err := searchDiff(tx, o.m, q, pq)
		if err != nil {
			return err
		}
		if d != "" {
			o.t.Fatal(d)
		}
		o.seen.searches += min(len(got.Cards), 1)
		o.seen.searchMore += boolInt(got.MoreOlder)
		o.seen.catSearches += boolInt(pq.Lane.Kind == LaneCategory && len(got.Cards) > 0)
		return nil
	})
}

// checkMark compares a mark's result with the model's (RGen aside).
func (o *oracle) checkMark(what string, got, want MarkResult) {
	o.t.Helper()
	got.RGen = 0
	if !reflect.DeepEqual(got, want) {
		o.t.Fatalf("%s = %+v, want %+v", what, got, want)
	}
}

func (o *oracle) checkCounters(after string) {
	o.t.Helper()
	if bad := recountSQL(o.t, o.s); len(bad) > 0 {
		o.t.Fatalf("after %s: counters drifted:\n%s", after, strings.Join(bad, "\n"))
	}
}

// mutations are the operations, weighted. Each runs the engine call and the
// model's mirror in one o.write.
func (o *oracle) mutations() []struct {
	name   string
	weight int
	run    func()
} {
	return []struct {
		name   string
		weight int
		run    func()
	}{
		{"append", 35, func() { o.appendBatch(1+o.pick(10), "") }},
		{"empty phase", 3, o.opEmptyPhase},
		{"mark", 12, o.opMark},
		{"mark lane", 5, o.opMarkLane},
		{"save", 8, o.opSave},
		{"expire", 6, o.opExpire},
		{"delete feed", 1, o.opDeleteFeed},
		{"add feed", 3, o.addFeed},
		{"retag", 5, o.opRetag},
		{"watch set", 4, o.opSetRule},
		{"watch rm", 2, o.opDeleteRule},
		{"sort", 8, o.opSort},
	}
}

// appendBatch appends n articles to a random feed, each title led by lead.
func (o *oracle) appendBatch(n int, lead string) {
	o.now += int64(o.pick(3)) * day / 2
	feed := o.feeds[o.pick(len(o.feeds))]
	ads := make([]ArticleData, n)
	preps := make([]*Prepared, n)
	for i := range ads {
		ads[i] = ArticleData{FeedID: feed, FetchedAt: o.now, Title: strings.TrimSpace(lead + " " + o.title())}
		ads[i].Content = "<p>" + ads[i].Title + "</p>"
		if o.pick(2) == 0 {
			ads[i].Lang = "en"
		}
		if o.pick(10) > 0 {
			ads[i].Published = o.now - int64(o.pick(int(day)))
		}
		preps[i] = prepT(o.t, ads[i])
	}
	if w := o.watchlist(); w != nil {
		for i, ad := range ads {
			preps[i].Watch = w.Match(ad.Title, ad.Content, ad.Lang)
		}
	}
	o.write(func(tx *Tx) error {
		r, err := tx.Append(ctx, o.now, preps, nil)
		if err == nil {
			o.m.insert(r.IDs, r.Stamp, ads)
		}
		return err
	})
}

// watchlist is the Watchlist the next append pre-matches with: nil a quarter
// of the time (the insert matches every rule), a fresh read another quarter,
// else the last one read, however stale (counted when its rules are not the
// model's).
func (o *oracle) watchlist() *Watchlist {
	switch o.watchRng.IntN(4) {
	case 0:
		return nil
	case 1:
		o.read(func(tx *Tx) (err error) { o.watch, err = tx.Watchlist(ctx); return err })
	}
	if o.watch == nil {
		return nil
	}
	stale := len(o.watch.rules) != len(o.m.specs)
	for _, r := range o.watch.rules {
		stale = stale || o.m.specs[r.name] != r.spec
	}
	o.seen.staleWatch += boolInt(stale)
	return o.watch
}

// opEmptyPhase is a fetch phase that found nothing: Append with no articles
// moves fetched_at and, at an equal stamp, gen (D43: two phases in one second
// still move the state ETag) — nothing a list shows. The concurrent oracle's
// snapshot key carries fetched_at for exactly this step.
func (o *oracle) opEmptyPhase() {
	o.now += int64(o.pick(2)) * day / 2
	o.write(func(tx *Tx) error {
		before, err := tx.Settings(ctx)
		if err != nil {
			return err
		}
		r, err := tx.Append(ctx, o.now, nil, nil)
		if err != nil {
			return err
		}
		after, err := tx.Settings(ctx)
		if err != nil {
			return err
		}
		equal := r.Stamp == before.FetchedAt
		if r.Stamp != max(o.now, before.FetchedAt) || after.FetchedAt != r.Stamp || (after.Gen != before.Gen) != equal {
			o.t.Fatalf("empty phase at %d over fetched_at %d: stamp %d, fetched_at %d, gen %d → %d (D43: gen moves iff the stamp is equal)",
				o.now, before.FetchedAt, r.Stamp, after.FetchedAt, before.Gen, after.Gen)
		}
		o.seen.emptyPhases++
		return nil
	})
}

func (o *oracle) opMark() {
	var ids []int64
	for _, id := range o.ids() {
		if o.pick(4) == 0 {
			ids = append(ids, id)
			if o.pick(5) == 0 {
				ids = append(ids, id) // a duplicate counts once
			}
		}
	}
	ids = append(ids, 999_999, 0) // unknown ids are ignored; 0 is an ordinary id
	read := o.pick(3) > 0
	o.write(func(tx *Tx) error {
		got, err := tx.MarkRead(ctx, ids, read)
		if err == nil {
			o.checkMark(fmt.Sprintf("MarkRead(%d ids, %v)", len(ids), read), got, o.m.markRead(ids, read))
		}
		return err
	})
}

// opMarkLane marks a random lane up to the largest cursor, an id of the
// lane's own (so an off-by-one at upto shows), or any id.
func (o *oracle) opMarkLane() {
	l, upto := o.gen().lane(), o.gen().id()
	var members []int64
	for _, a := range o.m.arts {
		if o.m.member(a, l) {
			members = append(members, a.id)
		}
	}
	switch r := o.pick(3); {
	case r == 0:
		upto = MaxCursorID
	case r == 1 && len(members) > 0:
		upto = members[o.pick(len(members))]
	}
	o.write(func(tx *Tx) error {
		got, err := tx.MarkLane(ctx, l, upto, 0)
		if err == nil {
			o.seen.lanes += min(len(got.Changed), 1)
			o.seen.catLanes += boolInt(l.Kind == LaneCategory && len(got.Changed) > 0)
			o.checkMark(fmt.Sprintf("MarkLane(%s, %d)", l, upto), got, o.m.markLane(l, upto))
		}
		return err
	})
}

func (o *oracle) opSave() {
	id, on := o.gen().id(), o.pick(3) > 0
	o.write(func(tx *Tx) error {
		found, _, err := tx.SetSaved(ctx, id, on)
		if want := o.m.setSaved(id, on); err == nil && found != want {
			o.t.Fatalf("SetSaved(%d, %v) found = %v, the model %v", id, on, found, want)
		}
		return err
	})
}

func (o *oracle) opExpire() {
	o.now += day
	o.write(func(tx *Tx) error {
		_, err := tx.Expire(ctx, o.now, 1<<30)
		o.m.expire(o.now)
		return err
	})
}

func (o *oracle) opDeleteFeed() {
	if len(o.feeds) < 3 {
		return
	}
	i := o.pick(len(o.feeds))
	id := o.feeds[i]
	o.feeds = slices.Delete(o.feeds, i, i+1)
	o.write(func(tx *Tx) error {
		_, err := deleteFeedIn(tx, id)
		o.m.deleteFeed(id)
		return err
	})
}

// opSort writes one sorting batch's verdicts (D136): half the time
// a round's batch, the newest articles; else a re-sort of articles anywhere,
// old ones included, so a lane changes below its top; sometimes with an id
// that has no article; one time in ten under a stale tree version, which
// writes nothing.
func (o *oracle) opSort() {
	var ids []int64
	if n := 1 + o.pick(12); o.pick(2) == 0 {
		for i := len(o.m.arts) - 1; i >= 0 && len(ids) < n; i-- {
			ids = append(ids, o.m.arts[i].id)
		}
	} else if len(o.m.arts) > 0 {
		for range n {
			ids = append(ids, o.m.arts[o.pick(len(o.m.arts))].id)
		}
	}
	if o.pick(4) == 0 {
		ids = append(ids, 999_999)
	}
	o.sortBatch(ids, o.pick(10) == 0)
}

// sortBatch gives each id a random verdict — none (the sentinel), one or two
// of the tree's branches, sometimes an unknown id — and applies the batch
// under the current tree version, or under an older one when stale.
func (o *oracle) sortBatch(ids []int64, stale bool) {
	vs := make([]SortVerdict, len(ids))
	for i, id := range ids {
		vs[i].ID = id
		for range o.pick(3) {
			vs[i].Categories = append(vs[i].Categories, int64(o.pick(len(oracleTree))))
		}
		if o.pick(10) == 0 {
			vs[i].Categories = append(vs[i].Categories, 77)
		}
	}
	o.write(func(tx *Tx) error {
		tv, err := tx.CategoryTreeVersion(ctx)
		if err != nil {
			return err
		}
		if stale {
			tv--
		}
		_, got, err := tx.ApplySorts(ctx, tv, vs)
		if err != nil {
			return err
		}
		if got != stale {
			o.t.Fatalf("ApplySorts(stale %v) reported stale %v", stale, got)
		}
		if stale {
			o.seen.staleSorts++
		} else {
			o.seen.resorts += o.m.sort(vs)
		}
		return nil
	})
}

func (o *oracle) opRetag() {
	id, tag := o.feeds[o.pick(len(o.feeds))], []string{"", "t0", "t1", "t2"}[o.pick(4)]
	o.write(func(tx *Tx) error {
		o.m.tag[id] = tag
		return tx.UpdateFeed(ctx, id, FeedPatch{Tag: &tag})
	})
}

func (o *oracle) opSetRule() {
	name, spec := fmt.Sprint("r", o.pick(3)), oracleSpecs[o.pick(len(oracleSpecs))]
	o.write(func(tx *Tx) error {
		_, err := tx.SetWatchRule(ctx, name, spec, o.now)
		o.m.setRule(name, spec)
		return err
	})
}

func (o *oracle) opDeleteRule() {
	name := fmt.Sprint("r", o.pick(3))
	o.write(func(tx *Tx) error {
		o.m.deleteRule(name)
		if err := tx.DeleteWatchRule(ctx, name); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return nil
	})
}

// mutate runs one weighted random mutation and returns its name.
func (o *oracle) mutate() string {
	ops := o.mutations()
	sum := 0
	for _, op := range ops {
		sum += op.weight
	}
	roll := o.pick(sum)
	for _, op := range ops {
		if roll -= op.weight; roll < 0 {
			op.run()
			return op.name
		}
	}
	panic("unreachable")
}

// session opens an at= page, lets 0–3 mutations commit, then pages before
// its oldest card and after its newest, each against the model at request
// time.
func (o *oracle) session() {
	q := o.gen().pageQuery()
	q.Cursor = Cursor{Kind: CursorAt, Anchor: AnchorKind(o.pick(4)), ID: o.gen().id()}
	if q.Cursor.Anchor != AtID {
		q.Cursor.ID = 0
	}
	p := o.checkPage(q)
	o.seen.sessions++
	for range o.pick(4) {
		o.mutate()
		o.checkCounters("a mutation inside a session")
	}
	if len(p.Cards) == 0 {
		return
	}
	q.Cursor = Cursor{Kind: CursorBefore, ID: p.Cards[len(p.Cards)-1].ID}
	o.checkPage(q)
	q.Cursor = Cursor{Kind: CursorAfter, ID: p.Cards[0].ID}
	o.checkPage(q)
}

// warmUp appends 900 articles whose titles all carry "news", so searches
// span several pages from the first step, and sorts every third batch, so the
// category lanes do too.
func (o *oracle) warmUp() {
	for i := range 45 {
		o.appendBatch(20, "news")
		if i%3 == 0 {
			batch := o.ids()[len(o.m.arts)-20:]
			slices.Reverse(batch)
			o.sortBatch(batch, false)
		}
	}
}

// run is the walk: the warm-up, then n steps, each a mutation or a paging
// session followed by the recount and three random queries.
func (o *oracle) run(n int) {
	o.warmUp()
	o.checkCounters("the warm-up")
	for i := range n {
		name := "session"
		if o.pick(10) == 0 {
			o.session()
		} else {
			name = o.mutate()
		}
		o.checkCounters(fmt.Sprintf("step %d (%s)", i, name))
		o.checkPage(o.gen().pageQuery())
		o.checkSaved()
		q, scope := o.gen().searchText()
		o.checkSearch(q, queryGen{m: o.m, rng: o.searchRng}.searchPage(scope))
	}
	if len(o.m.arts) < n/2 {
		o.t.Errorf("the walk ended with %d articles: it no longer exercises much", len(o.m.arts))
	}
	if sv := o.seen; sv.pages < n/4 || sv.ats < n/20 || sv.newerUnread < n/20 || sv.moreOlder < n/20 ||
		sv.searches < n/4 || sv.lanes == 0 || sv.sessions == 0 || sv.emptyPhases == 0 || sv.staleWatch == 0 ||
		sv.searchMore == 0 || sv.catPages < n/20 || sv.catSearches == 0 || sv.catLanes == 0 || sv.resorts == 0 ||
		sv.staleSorts == 0 {
		o.t.Errorf("the walk exercised too little: %+v over %d steps", sv, n)
	}
}

// Skipped under -race, not shortened (D112): the walk is one goroutine, so
// the detector has nothing to find in it and modernc makes it ~10x slower;
// oracle_concurrent_test.go is the race target.
func TestQueriesMatchTheOracle(t *testing.T) {
	if raceEnabled {
		t.Skip("sequential walk: nothing for -race to find")
	}
	t.Parallel()
	for _, seed := range []uint64{1, 2, 3} {
		t.Run(fmt.Sprint("seed ", seed), func(t *testing.T) {
			t.Parallel()
			newOracle(t, seed).run(600)
		})
	}
}
