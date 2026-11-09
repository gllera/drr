package engine

import (
	"maps"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"

	"drr/mod"
)

// The brute-force oracle's model (design §6.1): spec §4.2–§4.3 over plain
// slices — no SQL, no index, no early exit. page() is written from the spec's
// text (spec §4.2), not from ListPage's algorithm (design §3.3), so a shared
// misreading would have to be made twice.

// mArt is one article of the model.
type mArt struct {
	id, fetchedAt, w int64
	feed             int
	title            string
	read             bool
	saved            int64 // 0: not saved; else its place in the queue
	hits             map[string]bool
	// cats are the article's category hits (D136): the branches
	// its last verdict named with their ancestors, or NoCategory alone;
	// empty while it is unsorted.
	cats map[int64]bool
}

type model struct {
	arts  []mArt                // ascending id
	tag   map[int]string        // every existing feed → its tag ("" untagged)
	exp   map[int]int           // feed → expiry days
	specs map[string]string     // rule → spec
	rules map[string]*mod.Match // rule → compiled spec (mod.ParseMatch, as the engine compiles it)
	tree  map[int64]int64       // live category branch → its parent (TopLevel at the top)
}

func newModel() *model {
	return &model{tag: map[int]string{}, exp: map[int]int{}, specs: map[string]string{}, rules: map[string]*mod.Match{},
		tree: map[int64]int64{}}
}

func (m *model) row(id int64) (int, bool) {
	i := sort.Search(len(m.arts), func(i int) bool { return m.arts[i].id >= id })
	return i, i < len(m.arts) && m.arts[i].id == id
}

func mCard(a mArt) Card { return Card{ID: a.id, Feed: a.feed, W: a.w, Title: a.title, Read: a.read} }

func backward(a []mArt) []mArt {
	out := slices.Clone(a)
	slices.Reverse(out)
	return out
}

// exists reports whether the lane token names a feed, tag, rule or branch
// (the sentinel's c:none always does).
func (m *model) exists(l Lane) bool {
	switch l.Kind {
	case LaneAll:
		return true
	case LaneFeed:
		_, ok := m.tag[l.Feed]
		return ok
	case LaneTag:
		return slices.Contains(slices.Collect(maps.Values(m.tag)), l.Name)
	case LaneWatch:
		_, ok := m.specs[l.Name]
		return ok
	case LaneCategory:
		_, ok := m.tree[l.Category]
		return ok || l.Category == NoCategory
	}
	return false
}

// member reports whether a is in the ordered lane l.
func (m *model) member(a mArt, l Lane) bool {
	switch l.Kind {
	case LaneAll:
		return true
	case LaneFeed:
		return a.feed == l.Feed
	case LaneTag:
		return m.tag[a.feed] == l.Name
	case LaneWatch:
		return a.hits[l.Name]
	case LaneCategory:
		return a.cats[l.Category]
	}
	return false
}

// page is spec §4.2, literally: filter the members; resolve a named anchor
// by walking the member list; split at the anchor and fill; flags from their
// definitions; newer_unread over the unfiltered unread members; at null for
// a token naming nothing (D56).
func (m *model) page(q PageQuery) Page {
	return m.pageOver(q, func(mArt) bool { return true })
}

// searchPage is a search's page (D88): page's arithmetic over the members of
// pq.Lane, the scope, that also match q (searchSet). ok is false when no word
// of q is long enough (the 3-letter rule).
func (m *model) searchPage(q string, pq PageQuery) (Page, bool) {
	set, ok := m.searchSet(q, pq.Lane)
	if !ok {
		return Page{}, false
	}
	return m.pageOver(pq, func(a mArt) bool { return set[a.id] }), true
}

// pageOver is page over the members of q.Lane that in also keeps.
func (m *model) pageOver(q PageQuery, in func(mArt) bool) Page {
	p := Page{Cards: []Card{}}
	var all, mem []mArt // ascending
	for _, a := range m.arts {
		if m.member(a, q.Lane) && in(a) {
			all = append(all, a)
			if !q.Unread || !a.read {
				mem = append(mem, a)
			}
		}
	}
	var cards []mArt // newest first
	switch q.Cursor.Kind {
	case CursorBefore:
		for i := len(mem) - 1; i >= 0 && len(cards) < q.Limit; i-- {
			if mem[i].id < q.Cursor.ID {
				cards = append(cards, mem[i])
			}
		}
	case CursorAfter:
		var asc []mArt
		for _, a := range mem {
			if a.id > q.Cursor.ID && len(asc) < q.Limit {
				asc = append(asc, a)
			}
		}
		cards = backward(asc)
	case CursorAt:
		anchor, ok := m.anchor(q.Cursor.Anchor, q.Cursor.ID, all, mem)
		if !ok {
			break
		}
		var below, above []mArt // below: ≤ anchor, newest first; above: > anchor, oldest first
		for _, m := range slices.Backward(mem) {
			if m.id <= anchor {
				below = append(below, m)
			}
		}
		for _, a := range mem {
			if a.id > anchor {
				above = append(above, a)
			}
		}
		nb := min(len(below), (q.Limit+1)/2) // up to ceil(limit/2) at or below
		na := min(len(above), q.Limit-nb)    // the rest above
		nb = min(len(below), q.Limit-na)     // below fills what above could not
		cards = append(backward(above[:na]), below[:nb]...)
		if m.exists(q.Lane) {
			if i, found := m.row(anchor); found {
				c := mCard(m.arts[i])
				p.At = &c
			}
		}
	}
	for _, a := range cards {
		p.Cards = append(p.Cards, mCard(a))
	}
	if len(cards) == 0 {
		return p
	}
	lo, hi := cards[len(cards)-1].id, cards[0].id
	for _, a := range mem {
		p.MoreOlder = p.MoreOlder || a.id < lo
		p.MoreNewer = p.MoreNewer || a.id > hi
	}
	if q.Cursor.Kind != CursorBefore {
		n := 0
		for _, a := range all {
			if !a.read && a.id > hi {
				n++
			}
		}
		p.NewerUnread = min(n, NewerUnreadCap)
	}
	return p
}

// anchor resolves at=: the id itself; the newest or oldest member; the
// lowest unread member, else the newest. ok is false for a named anchor on
// an empty (filtered) lane.
func (m *model) anchor(k AnchorKind, id int64, all, mem []mArt) (int64, bool) {
	switch k {
	case AtID:
		return id, true
	case AtFirstUnread:
		for _, a := range all {
			if !a.read {
				return a.id, true
			}
		}
		fallthrough
	case AtNewest:
		if len(mem) > 0 {
			return mem[len(mem)-1].id, true
		}
	case AtOldest:
		if len(mem) > 0 {
			return mem[0].id, true
		}
	}
	return 0, false
}

// saved is the saved lane: the first SavedCap saves in save order.
func (m *model) saved() SetPage {
	var s []mArt
	for _, a := range m.arts {
		if a.saved > 0 {
			s = append(s, a)
		}
	}
	slices.SortFunc(s, func(a, b mArt) int { return int(a.saved - b.saved) })
	p := SetPage{Cards: []Card{}, Truncated: len(s) > SavedCap}
	for _, a := range s[:min(len(s), SavedCap)] {
		p.Cards = append(p.Cards, mCard(a))
	}
	return p
}

// searchSet is spec §4.3's match SET (no ranking) over the members of scope
// (LaneAll or an ordered lane): every word of Fold(q) must match a word of
// Fold(title) — whole, except a last word of SearchMinRunes or more code
// points, which matches as a prefix. ok is false when no word is long enough.
func (m *model) searchSet(q string, scope Lane) (map[int64]bool, bool) {
	folded := Fold(q)
	if folded == "" {
		return nil, false
	}
	words := strings.Split(folded, " ")
	if !slices.ContainsFunc(words, func(w string) bool { return utf8.RuneCountInString(w) >= SearchMinRunes }) {
		return nil, false
	}
	out := map[int64]bool{}
	for _, a := range m.arts {
		if !m.member(a, scope) {
			continue
		}
		toks := strings.Fields(Fold(a.title))
		all := true
		for i, w := range words {
			prefix := i == len(words)-1 && utf8.RuneCountInString(w) >= SearchMinRunes
			all = all && slices.ContainsFunc(toks, func(tok string) bool {
				return tok == w || (prefix && strings.HasPrefix(tok, w))
			})
		}
		if all {
			out[a.id] = true
		}
	}
	return out, true
}

func (m *model) feedUnread(f int) int64 {
	var n int64
	for _, a := range m.arts {
		if a.feed == f && !a.read {
			n++
		}
	}
	return n
}

func (m *model) ruleUnread(r string) int64 {
	var n int64
	for _, a := range m.arts {
		if a.hits[r] && !a.read {
			n++
		}
	}
	return n
}

func (m *model) catUnread(c int64) int64 {
	var n int64
	for _, a := range m.arts {
		if a.cats[c] && !a.read {
			n++
		}
	}
	return n
}

// markRead is POST /api/read: Changed lists the flipped ids; the counts are
// those of the feeds, rules and categories of every named id with a row (D64,
// D136).
func (m *model) markRead(ids []int64, read bool) MarkResult {
	res := newMarkResult()
	for _, id := range ids {
		i, ok := m.row(id)
		if !ok {
			continue
		}
		a := &m.arts[i]
		res.Unread[a.feed] = 0
		for r := range a.hits {
			res.Watch[r] = 0
		}
		for c := range a.cats {
			res.Categories[c] = 0
		}
		if a.read != read {
			a.read = read
			res.Changed = append(res.Changed, id)
		}
	}
	slices.Sort(res.Changed)
	for f := range res.Unread {
		res.Unread[f] = m.feedUnread(f)
	}
	for r := range res.Watch {
		res.Watch[r] = m.ruleUnread(r)
	}
	for c := range res.Categories {
		res.Categories[c] = m.catUnread(c)
	}
	unscoredBuckets(&res)
	return res
}

// unscoredBuckets sets res's bucket maps from its counts: the model's
// articles are all unscored, so each count is its unscored bucket, the first
// (D189).
func unscoredBuckets(res *MarkResult) {
	for f, n := range res.Unread {
		res.UT[f] = Buckets{n}
	}
	for r, n := range res.Watch {
		res.WatchUT[r] = Buckets{n}
	}
	for c, n := range res.Categories {
		res.CatUT[c] = Buckets{n}
	}
}

// markLane is POST /api/read/lane: every unread member ≤ upto; every feed's,
// rule's and branch's count, the sentinel's included (D64, D136).
func (m *model) markLane(l Lane, upto int64) MarkResult {
	res := newMarkResult()
	for i := range m.arts {
		a := &m.arts[i]
		if a.id <= upto && !a.read && m.member(*a, l) {
			a.read = true
			res.Changed = append(res.Changed, a.id)
		}
	}
	for f := range m.tag {
		res.Unread[f] = m.feedUnread(f)
	}
	for r := range m.specs {
		res.Watch[r] = m.ruleUnread(r)
	}
	for c := range m.tree {
		res.Categories[c] = m.catUnread(c)
	}
	res.Categories[NoCategory] = m.catUnread(NoCategory)
	unscoredBuckets(&res)
	return res
}

// setSaved is POST /api/saved: a save goes to max(saved) + 1 (a re-save keeps
// its place); found is false when no row has the id.
func (m *model) setSaved(id int64, on bool) bool {
	i, ok := m.row(id)
	if !ok {
		return false
	}
	switch {
	case !on:
		m.arts[i].saved = 0
	case m.arts[i].saved == 0:
		var top int64
		for _, a := range m.arts {
			top = max(top, a.saved)
		}
		m.arts[i].saved = top + 1
	}
	return true
}

// insert records appended articles; their hits are computed by every rule
// that exists now (apply-forward, spec §3.4).
func (m *model) insert(ids []int64, stamp int64, ads []ArticleData) {
	for i, ad := range ads {
		a := mArt{id: ids[i], fetchedAt: stamp, w: stamp, feed: ad.FeedID, title: ad.Title, hits: map[string]bool{}, cats: map[int64]bool{}}
		if ad.Published != 0 {
			a.w = ad.Published
		}
		for name, r := range m.rules {
			if r.Match(ad.Title, ad.Content, ad.Lang) {
				a.hits[name] = true
			}
		}
		m.arts = append(m.arts, a)
	}
}

// sort applies a batch's verdicts in order, as ApplySorts does under the
// current tree version (D136): an article with a row gets the named
// live branches with their ancestors as its category hits, an unknown branch
// dropped, and NoCategory alone when nothing is left; an id with no row is
// skipped. It reports how many verdicts replaced a set the article already
// had with a different one.
func (m *model) sort(vs []SortVerdict) (resorted int) {
	for _, v := range vs {
		i, ok := m.row(v.ID)
		if !ok {
			continue
		}
		set := map[int64]bool{}
		for _, b := range v.Categories {
			// Up from b to the top: TopLevel, like an unknown id, is no
			// branch of the tree.
			for c := b; ; {
				parent, live := m.tree[c]
				if !live {
					break
				}
				set[c] = true
				c = parent
			}
		}
		if len(set) == 0 {
			set[NoCategory] = true
		}
		a := &m.arts[i]
		if len(a.cats) > 0 && !maps.Equal(a.cats, set) {
			resorted++
		}
		a.cats = set
	}
	return resorted
}

// expire deletes, for every feed with exp > 0, its unsaved articles fetched
// before now − exp days; their category hits go with them, as in the store.
func (m *model) expire(now int64) {
	m.arts = slices.DeleteFunc(m.arts, func(a mArt) bool {
		e := m.exp[a.feed]
		return e > 0 && a.saved == 0 && a.fetchedAt < now-int64(e)*day
	})
}

// deleteFeed deletes feed f and its articles, their category hits with them.
func (m *model) deleteFeed(f int) {
	m.arts = slices.DeleteFunc(m.arts, func(a mArt) bool { return a.feed == f })
	delete(m.tag, f)
	delete(m.exp, f)
}

// setRule is SetWatchRule: unchanged is a no-op; new or changed drops the
// rule's hits (nothing backfills).
func (m *model) setRule(name, spec string) {
	if m.specs[name] == spec {
		return
	}
	m.dropHits(name)
	m.specs[name] = spec
	r, err := mod.ParseMatch(spec)
	if err != nil {
		panic(err) // the driver's specs all compile
	}
	m.rules[name] = r
}

func (m *model) deleteRule(name string) {
	m.dropHits(name)
	delete(m.specs, name)
	delete(m.rules, name)
}

func (m *model) dropHits(name string) {
	for i := range m.arts {
		delete(m.arts[i].hits, name)
	}
}
