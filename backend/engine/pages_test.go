package engine

import (
	"fmt"
	"reflect"
	"slices"
	"testing"
)

func listPage(t *testing.T, s *Store, q PageQuery) Page {
	t.Helper()
	var p Page
	mustRead(t, s, func(tx *Tx) (err error) { p, err = tx.ListPage(ctx, q); return err })
	return p
}

func cardIDs(cards []Card) []int64 {
	out := []int64{}
	for _, c := range cards {
		out = append(out, c.ID)
	}
	return out
}

func atID(p Page) int64 {
	if p.At == nil {
		return -1
	}
	return p.At.ID
}

func atQ(l Lane, id int64, limit int) PageQuery {
	return PageQuery{Lane: l, Cursor: Cursor{Kind: CursorAt, Anchor: AtID, ID: id}, Limit: limit}
}

func anchorQ(l Lane, a AnchorKind, limit int) PageQuery {
	return PageQuery{Lane: l, Cursor: Cursor{Kind: CursorAt, Anchor: a}, Limit: limit}
}

// pagingStore: feeds a and b alternate, so a holds the even ids 0..18 and b
// the odd ids 1..19; titles "a<id>"/"b<id>"; rule "even3" hits a's ids
// divisible by 3 (0, 6, 12, 18).
func pagingStore(t *testing.T) (s *Store, a, b int) {
	t.Helper()
	s = openT(t, Options{})
	a = addFeed(t, s, "https://p.example/a", func(f *NewFeed) { f.Tag = "ab" })
	b = addFeed(t, s, "https://p.example/b", func(f *NewFeed) { f.Tag = "ab" })
	setRule(t, s, "even3", "title=/^a(0|6|12|18)$/", 1)
	for id := range 20 {
		f, name := a, "a"
		if id%2 == 1 {
			f, name = b, "b"
		}
		if got := phase(t, s, int64(1000+id), f, fmt.Sprintf("%s%d", name, id)).IDs[0]; got != int64(id) {
			t.Fatalf("premise: article %d got id %d", id, got)
		}
	}
	return s, a, b
}

// Spec §4.2's fill rule at the edges: up to ceil(limit/2) members at or below
// the anchor and the rest above, each side filling the other's shortfall; the
// at card is the anchor's own, member or not, null when no row has the id.
func TestListPageFillRule(t *testing.T) {
	s, a, _ := pagingStore(t)
	exec(t, s, `DELETE FROM articles WHERE id = 7`) // a missing id inside the range
	exec(t, s, `DELETE FROM articles_fts WHERE rowid = 7`)
	fa := Lane{Kind: LaneFeed, Feed: a}
	all := Lane{Kind: LaneAll}
	for _, c := range []struct {
		name                 string
		q                    PageQuery
		ids                  []int64
		at                   int64
		moreOlder, moreNewer bool
	}{
		{"member, L=3", atQ(fa, 10, 3), []int64{12, 10, 8}, 10, true, true},
		{"member, L=1", atQ(fa, 10, 1), []int64{10}, 10, true, true},
		{"member, L=2", atQ(fa, 10, 2), []int64{12, 10}, 10, true, true},
		{"member, L=100", atQ(fa, 10, 100), []int64{18, 16, 14, 12, 10, 8, 6, 4, 2, 0}, 10, false, false},
		{"non-member anchor (b's 11)", atQ(fa, 11, 3), []int64{12, 10, 8}, 11, true, true},
		{"oldest member, id 0", atQ(fa, 0, 3), []int64{4, 2, 0}, 0, false, true},
		{"newest member", atQ(fa, 18, 3), []int64{18, 16, 14}, 18, true, false},
		{"beyond last_id", atQ(fa, 100, 3), []int64{18, 16, 14}, -1, true, false},
		{"MaxCursorID", atQ(fa, MaxCursorID, 3), []int64{18, 16, 14}, -1, true, false},
		{"a missing id", atQ(all, 7, 4), []int64{9, 8, 6, 5}, -1, true, true},
		{"id 0 on all, L=3", atQ(all, 0, 3), []int64{2, 1, 0}, 0, false, true},
		{"newest", anchorQ(fa, AtNewest, 3), []int64{18, 16, 14}, 18, true, false},
		{"oldest", anchorQ(fa, AtOldest, 3), []int64{4, 2, 0}, 0, false, true},
		{"oldest, L=100", anchorQ(fa, AtOldest, 100), []int64{18, 16, 14, 12, 10, 8, 6, 4, 2, 0}, 0, false, false},
		// Every member is unread: the lowest is id 0, which has one member at
		// or below it, so the side above fills the shortfall.
		{"first_unread, all unread", anchorQ(fa, AtFirstUnread, 3), []int64{4, 2, 0}, 0, false, true},
	} {
		p := listPage(t, s, c.q)
		if !slices.Equal(cardIDs(p.Cards), c.ids) || atID(p) != c.at || p.MoreOlder != c.moreOlder || p.MoreNewer != c.moreNewer {
			t.Errorf("%s: ids %v at %d older %v newer %v; want %v at %d older %v newer %v", c.name,
				cardIDs(p.Cards), atID(p), p.MoreOlder, p.MoreNewer, c.ids, c.at, c.moreOlder, c.moreNewer)
		}
	}
	if p := listPage(t, s, atQ(fa, 11, 3)); p.At == nil || p.At.Feed == a || p.At.Title != "b11" {
		t.Errorf("a non-member anchor's at card = %+v, want b's article 11", p.At)
	}
}

func TestListPageBeforeAndAfter(t *testing.T) {
	s, a, _ := pagingStore(t)
	fa := Lane{Kind: LaneFeed, Feed: a}
	for _, c := range []struct {
		name                 string
		q                    PageQuery
		ids                  []int64
		moreOlder, moreNewer bool
	}{
		{"before 10", PageQuery{Lane: fa, Cursor: Cursor{Kind: CursorBefore, ID: 10}, Limit: 3}, []int64{8, 6, 4}, true, true},
		{"before 4", PageQuery{Lane: fa, Cursor: Cursor{Kind: CursorBefore, ID: 4}, Limit: 3}, []int64{2, 0}, false, true},
		{"before 0", PageQuery{Lane: fa, Cursor: Cursor{Kind: CursorBefore, ID: 0}, Limit: 3}, []int64{}, false, false},
		{"before a non-member", PageQuery{Lane: fa, Cursor: Cursor{Kind: CursorBefore, ID: 11}, Limit: 2}, []int64{10, 8}, true, true},
		{"after 10", PageQuery{Lane: fa, Cursor: Cursor{Kind: CursorAfter, ID: 10}, Limit: 3}, []int64{16, 14, 12}, true, true},
		{"after 14", PageQuery{Lane: fa, Cursor: Cursor{Kind: CursorAfter, ID: 14}, Limit: 3}, []int64{18, 16}, true, false},
		{"after 18", PageQuery{Lane: fa, Cursor: Cursor{Kind: CursorAfter, ID: 18}, Limit: 3}, []int64{}, false, false},
		{"after 0", PageQuery{Lane: fa, Cursor: Cursor{Kind: CursorAfter, ID: 0}, Limit: 1}, []int64{2}, true, true},
		{"after MaxCursorID", PageQuery{Lane: fa, Cursor: Cursor{Kind: CursorAfter, ID: MaxCursorID}, Limit: 3}, []int64{}, false, false},
	} {
		p := listPage(t, s, c.q)
		if !slices.Equal(cardIDs(p.Cards), c.ids) || p.MoreOlder != c.moreOlder || p.MoreNewer != c.moreNewer || p.At != nil {
			t.Errorf("%s: ids %v older %v newer %v at %v; want %v older %v newer %v at nil", c.name,
				cardIDs(p.Cards), p.MoreOlder, p.MoreNewer, p.At, c.ids, c.moreOlder, c.moreNewer)
		}
	}
}

// The unread filter, first_unread and newer_unread: newer_unread counts the
// lane's unread members above the newest card whatever the filter (spec §4.2).
func TestListPageUnreadFirstUnreadAndNewerUnread(t *testing.T) {
	s, a, _ := pagingStore(t)
	var readIDs []int64
	for id := range int64(20) {
		if id != 6 && id != 12 && id != 13 {
			readIDs = append(readIDs, id)
		}
	}
	mark(t, s, true, readIDs...) // unread: a's 6 and 12, b's 13
	fa := Lane{Kind: LaneFeed, Feed: a}
	q := anchorQ(fa, AtFirstUnread, 3)
	p := listPage(t, s, q)
	if !slices.Equal(cardIDs(p.Cards), []int64{8, 6, 4}) || atID(p) != 6 || p.NewerUnread != 1 {
		t.Errorf("first_unread, unread=0: ids %v at %d newer_unread %d; want [8 6 4] at 6, 1 (12)", cardIDs(p.Cards), atID(p), p.NewerUnread)
	}
	q.Unread = true
	p = listPage(t, s, q)
	if !slices.Equal(cardIDs(p.Cards), []int64{12, 6}) || atID(p) != 6 || p.NewerUnread != 0 || p.MoreOlder || p.MoreNewer {
		t.Errorf("first_unread, unread=1: %+v; want [12 6] at 6, nothing more", p)
	}
	p = listPage(t, s, atQ(fa, 0, 3))
	if !slices.Equal(cardIDs(p.Cards), []int64{4, 2, 0}) || p.NewerUnread != 2 {
		t.Errorf("at 0, unread=0: ids %v newer_unread %d; want [4 2 0], 2 (6 and 12: unread members, not read ones)",
			cardIDs(p.Cards), p.NewerUnread)
	}
	p = listPage(t, s, PageQuery{Lane: fa, Unread: true, Cursor: Cursor{Kind: CursorAt, Anchor: AtID, ID: 10}, Limit: 3})
	if !slices.Equal(cardIDs(p.Cards), []int64{12, 6}) || atID(p) != 10 || p.At.Read != true {
		t.Errorf("unread=1 at a read member: ids %v at %+v; want [12 6] and the read anchor's own card", cardIDs(p.Cards), p.At)
	}
	p = listPage(t, s, PageQuery{Lane: fa, Cursor: Cursor{Kind: CursorAfter, ID: 2}, Limit: 2})
	if !slices.Equal(cardIDs(p.Cards), []int64{6, 4}) || p.NewerUnread != 1 {
		t.Errorf("after 2: ids %v newer_unread %d; want [6 4], 1", cardIDs(p.Cards), p.NewerUnread)
	}
	p = listPage(t, s, PageQuery{Lane: fa, Cursor: Cursor{Kind: CursorBefore, ID: 20}, Limit: 2})
	if p.NewerUnread != 0 {
		t.Errorf("before= carries newer_unread %d, want 0 (spec: at and after only)", p.NewerUnread)
	}
	if p = listPage(t, s, anchorQ(fa, AtNewest, 2)); p.NewerUnread != 0 || atID(p) != 18 {
		t.Errorf("newest: %+v, want at 18 and no newer unread", p)
	}
	// No unread member left: first_unread is newest.
	mark(t, s, true, 6, 12)
	p = listPage(t, s, anchorQ(fa, AtFirstUnread, 3))
	if !slices.Equal(cardIDs(p.Cards), []int64{18, 16, 14}) || atID(p) != 18 {
		t.Errorf("first_unread with nothing unread: ids %v at %d; want newest's [18 16 14] at 18", cardIDs(p.Cards), atID(p))
	}
	q.Unread = true
	if p = listPage(t, s, q); len(p.Cards) != 0 || p.At != nil || p.MoreOlder || p.MoreNewer || p.NewerUnread != 0 {
		t.Errorf("first_unread, unread=1, nothing unread: %+v, want an empty page with at null", p)
	}
}

// t: and w: lanes page their members exactly like f:.
func TestListPageTagAndWatchLanes(t *testing.T) {
	s, _, _ := pagingStore(t)
	p := listPage(t, s, atQ(Lane{Kind: LaneTag, Name: "ab"}, 10, 4))
	if !slices.Equal(cardIDs(p.Cards), []int64{12, 11, 10, 9}) || atID(p) != 10 {
		t.Errorf("t:ab at 10: ids %v at %d", cardIDs(p.Cards), atID(p))
	}
	w := Lane{Kind: LaneWatch, Name: "even3"}
	p = listPage(t, s, atQ(w, 10, 3))
	if !slices.Equal(cardIDs(p.Cards), []int64{12, 6, 0}) || atID(p) != 10 || p.NewerUnread != 1 {
		t.Errorf("w:even3 at 10: ids %v at %d newer_unread %d; want [12 6 0], the non-member 10, 1 (18)",
			cardIDs(p.Cards), atID(p), p.NewerUnread)
	}
	mark(t, s, true, 18)
	p = listPage(t, s, PageQuery{Lane: w, Unread: true, Cursor: Cursor{Kind: CursorBefore, ID: 19}, Limit: 5})
	if !slices.Equal(cardIDs(p.Cards), []int64{12, 6, 0}) {
		t.Errorf("w:even3 unread before 19: %v, want [12 6 0] (18 is read)", cardIDs(p.Cards))
	}
}

// D56: a lane token naming no feed, tag or rule answers at: null even when a
// row has the anchor id; a known but empty lane answers the anchor's card.
func TestListPageUnknownAndEmptyLanes(t *testing.T) {
	s, _, _ := pagingStore(t)
	empty := addFeed(t, s, "https://p.example/empty", func(f *NewFeed) { f.Tag = "lonely" })
	setRule(t, s, "nohits", "title=/zzz/", 1)
	for _, l := range []Lane{{Kind: LaneFeed, Feed: 999}, {Kind: LaneTag, Name: "nope"}, {Kind: LaneWatch, Name: "nope"}} {
		p := listPage(t, s, atQ(l, 3, 5))
		if len(p.Cards) != 0 || p.At != nil || p.MoreOlder || p.MoreNewer || p.NewerUnread != 0 {
			t.Errorf("unknown %s at 3: %+v, want an empty page with at null", l, p)
		}
	}
	for _, l := range []Lane{{Kind: LaneFeed, Feed: empty}, {Kind: LaneTag, Name: "lonely"}, {Kind: LaneWatch, Name: "nohits"}} {
		p := listPage(t, s, atQ(l, 3, 5))
		if len(p.Cards) != 0 || atID(p) != 3 || p.MoreOlder || p.MoreNewer {
			t.Errorf("known empty %s at 3: %+v, want no cards and article 3's own card", l, p)
		}
		for _, a := range []AnchorKind{AtNewest, AtOldest, AtFirstUnread} {
			if p := listPage(t, s, anchorQ(l, a, 5)); len(p.Cards) != 0 || p.At != nil {
				t.Errorf("known empty %s, anchor %d: %+v, want empty with at null", l, a, p)
			}
		}
	}
}

func TestListPageNewerUnreadIsCapped(t *testing.T) {
	t.Parallel()
	s := openT(t, Options{})
	feed := addFeed(t, s, "https://a.example/f")
	titles := make([]string, NewerUnreadCap+100)
	for i := range titles {
		titles[i] = fmt.Sprint("t", i)
	}
	phase(t, s, 1000, feed, titles...)
	p := listPage(t, s, anchorQ(Lane{Kind: LaneAll}, AtOldest, 1))
	if p.NewerUnread != NewerUnreadCap {
		t.Errorf("newer_unread = %d, want the cap %d", p.NewerUnread, NewerUnreadCap)
	}
	p = listPage(t, s, PageQuery{Lane: Lane{Kind: LaneAll}, Cursor: Cursor{Kind: CursorAfter, ID: int64(len(titles)) - 5}, Limit: 2})
	if p.NewerUnread != 2 {
		t.Errorf("after near the top: newer_unread = %d, want 2", p.NewerUnread)
	}
}

func TestListPageCountersAndValidation(t *testing.T) {
	s, a, _ := pagingStore(t)
	mark(t, s, true, 1)
	st := settingsOf(t, s)
	if p := listPage(t, s, anchorQ(Lane{Kind: LaneAll}, AtNewest, 3)); p.Gen != st.Gen || p.RGen != st.RGen || st.RGen != 1 {
		t.Errorf("page gen/rgen = %d/%d, settings %d/%d", p.Gen, p.RGen, st.Gen, st.RGen)
	}
	fa := Lane{Kind: LaneFeed, Feed: a}
	for name, q := range map[string]PageQuery{
		"saved lane":    {Lane: Lane{Kind: LaneSaved}, Limit: 3},
		"search lane":   {Lane: Lane{Kind: LaneSearch}, Limit: 3},
		"no lane":       {Limit: 3},
		"limit 0":       atQ(fa, 1, 0),
		"limit 101":     atQ(fa, 1, MaxPageLimit+1),
		"id −1":         atQ(fa, -1, 3),
		"id 2^53":       atQ(fa, MaxCursorID+1, 3),
		"before −1":     {Lane: fa, Cursor: Cursor{Kind: CursorBefore, ID: -1}, Limit: 3},
		"after 2^53":    {Lane: fa, Cursor: Cursor{Kind: CursorAfter, ID: MaxCursorID + 1}, Limit: 3},
		"cursor kind 9": {Lane: fa, Cursor: Cursor{Kind: 9}, Limit: 3},
		"anchor kind 9": {Lane: fa, Cursor: Cursor{Kind: CursorAt, Anchor: 9}, Limit: 3},
		"tier −1":       tierQ(atQ(fa, 1, 3), -1), // D189: 0..3
		"tier 4":        tierQ(atQ(fa, 1, 3), TierMust+1),
	} {
		err := s.Read(ctx, func(tx *Tx) error { _, err := tx.ListPage(ctx, q); return err })
		if err == nil {
			t.Errorf("%s: ListPage accepted %+v", name, q)
		}
	}
}

// tierStore is the threshold fixture (D189): one feed tagged "tt"
// holding six articles "kiwi 0" … "kiwi 5", ids ascending, with the tiers
// [nil, 0, 1, 2, 3, nil]; rule "kiwi" and branch "news" hit every one. It
// returns the ids and the five ordered lanes over them: all, f:, t:, w:, c:.
func tierStore(t *testing.T) (*Store, []int64, []Lane) {
	t.Helper()
	s := openT(t, Options{})
	feed := addFeed(t, s, "https://tier.example/f", func(f *NewFeed) { f.Tag = "tt" })
	setRule(t, s, "kiwi", "title=/kiwi/", 1)
	var arts []tiered
	for i, tr := range []*int{nil, tierOf(TierSkip), tierOf(TierMaybe), tierOf(TierRead), tierOf(TierMust), nil} {
		arts = append(arts, tiered{fmt.Sprint("kiwi ", i), tr})
	}
	ids := appendTiered(t, s, 1000, feed, arts...)
	news := addCat(t, s, TopLevel, "news")
	vs := make([]SortVerdict, len(ids))
	for i, id := range ids {
		vs[i] = SortVerdict{ID: id, Categories: []int64{news}}
	}
	applySorts(t, s, treeVersion(t, s), vs...)
	return s, ids, []Lane{{Kind: LaneAll}, {Kind: LaneFeed, Feed: feed}, {Kind: LaneTag, Name: "tt"},
		{Kind: LaneWatch, Name: "kiwi"}, {Kind: LaneCategory, Category: news}}
}

// cardBuckets is each card's TierBucket: 0 unscored, tier+1 otherwise.
func cardBuckets(cards []Card) []int {
	out := []int{}
	for _, c := range cards {
		out = append(out, TierBucket(c.Tier))
	}
	return out
}

func tierQ(q PageQuery, minTier int) PageQuery {
	q.MinTier = minTier
	return q
}

// D189: a threshold shows only the articles at or above it, on
// every ordered lane: an unscored article is under every threshold, tier 0
// is a value, and MinTier 0 is no filter. The cards carry their tiers, and
// the flags and the at card follow the filter.
func TestListPageTierFilter(t *testing.T) {
	s, ids, lanes := tierStore(t)
	for _, l := range lanes {
		for _, c := range []struct {
			min  int
			want []int64
		}{
			{TierMust, []int64{ids[4]}},
			{TierRead, []int64{ids[4], ids[3]}},
			{TierMaybe, []int64{ids[4], ids[3], ids[2]}},
			{0, descIDs(ids)},
		} {
			p := listPage(t, s, tierQ(anchorQ(l, AtNewest, MaxPageLimit), c.min))
			if !slices.Equal(cardIDs(p.Cards), c.want) || atID(p) != c.want[0] || p.MoreOlder || p.MoreNewer {
				t.Errorf("%s tier %d newest: ids %v at %d older %v newer %v; want %v at %d, nothing more", l, c.min,
					cardIDs(p.Cards), atID(p), p.MoreOlder, p.MoreNewer, c.want, c.want[0])
			}
		}
		if p := listPage(t, s, anchorQ(l, AtNewest, MaxPageLimit)); !slices.Equal(cardBuckets(p.Cards), []int{0, 4, 3, 2, 1, 0}) {
			t.Errorf("%s: card tier buckets %v, want [0 4 3 2 1 0] (nil, must, read, maybe, skip, nil)", l, cardBuckets(p.Cards))
		}
		for _, c := range []struct {
			name                 string
			q                    PageQuery
			ids                  []int64
			at                   int64
			moreOlder, moreNewer bool
		}{
			{"before 4", PageQuery{Lane: l, Cursor: Cursor{Kind: CursorBefore, ID: ids[4]}, Limit: 1}, []int64{ids[3]}, -1, false, true},
			{"before 5, L=1", PageQuery{Lane: l, Cursor: Cursor{Kind: CursorBefore, ID: ids[5]}, Limit: 1}, []int64{ids[4]}, -1, true, false},
			{"after 0", PageQuery{Lane: l, Cursor: Cursor{Kind: CursorAfter, ID: ids[0]}, Limit: 1}, []int64{ids[3]}, -1, false, true},
			{"after 3", PageQuery{Lane: l, Cursor: Cursor{Kind: CursorAfter, ID: ids[3]}, Limit: 5}, []int64{ids[4]}, -1, true, false},
			{"oldest", anchorQ(l, AtOldest, 1), []int64{ids[3]}, ids[3], false, true},
			// A hidden anchor is still the at card (spec §4.2: member or not).
			{"at the hidden 1", atQ(l, ids[1], 2), []int64{ids[4], ids[3]}, ids[1], false, false},
			{"at 4, L=1", atQ(l, ids[4], 1), []int64{ids[4]}, ids[4], true, false},
		} {
			p := listPage(t, s, tierQ(c.q, TierRead))
			if !slices.Equal(cardIDs(p.Cards), c.ids) || atID(p) != c.at || p.MoreOlder != c.moreOlder || p.MoreNewer != c.moreNewer {
				t.Errorf("%s tier read %s: ids %v at %d older %v newer %v; want %v at %d older %v newer %v", l, c.name,
					cardIDs(p.Cards), atID(p), p.MoreOlder, p.MoreNewer, c.ids, c.at, c.moreOlder, c.moreNewer)
			}
		}
	}
	// The unread variants: with the read tier's article read, unread=1 under
	// the read threshold shows the must one alone, both ways.
	mark(t, s, true, ids[3])
	for _, l := range lanes {
		q := tierQ(anchorQ(l, AtNewest, MaxPageLimit), TierRead)
		q.Unread = true
		if p := listPage(t, s, q); !slices.Equal(cardIDs(p.Cards), []int64{ids[4]}) || p.MoreOlder {
			t.Errorf("%s unread, tier read: ids %v older %v; want [%d] alone", l, cardIDs(p.Cards), p.MoreOlder, ids[4])
		}
		q = tierQ(PageQuery{Lane: l, Unread: true, Cursor: Cursor{Kind: CursorAfter, ID: ids[0]}, Limit: 1}, TierMaybe)
		if p := listPage(t, s, q); !slices.Equal(cardIDs(p.Cards), []int64{ids[2]}) || !p.MoreNewer || p.MoreOlder || p.NewerUnread != 1 {
			t.Errorf("%s unread after 0, tier maybe: %s; want [%d], more newer, newer_unread 1", l, pageString(p), ids[2])
		}
	}
}

// D189: first_unread under a threshold lands on the first unread
// article the lane shows, not on the lane's first unread: with all six
// unread and the read threshold, it is the tier-2 article, under either
// unread filter; once that one is read, the must one.
func TestListPageTierFirstUnread(t *testing.T) {
	s, ids, lanes := tierStore(t)
	for _, l := range lanes {
		for _, unread := range []bool{false, true} {
			q := tierQ(anchorQ(l, AtFirstUnread, 3), TierRead)
			q.Unread = unread
			p := listPage(t, s, q)
			if atID(p) != ids[3] || !slices.Equal(cardIDs(p.Cards), []int64{ids[4], ids[3]}) || p.NewerUnread != 0 {
				t.Errorf("%s unread=%v first_unread, tier read: %s; want [%d %d] at %d, newer_unread 0 (5 is unscored)",
					l, unread, pageString(p), ids[4], ids[3], ids[3])
			}
		}
	}
	mark(t, s, true, ids[3])
	for _, l := range lanes {
		if p := listPage(t, s, tierQ(anchorQ(l, AtFirstUnread, 3), TierRead)); atID(p) != ids[4] {
			t.Errorf("%s first_unread, tier read, 3 read: at %d, want %d", l, atID(p), ids[4])
		}
	}
}

// D189: first_unread with the unread filter, when the lane shows no
// unread member, is the empty page from that one probe: the lane under the
// request's own filter has no member, so the newest scan that answers a
// show-read request is never run. A pager whose newest statements fail
// proves it, with and without a threshold, on every ordered lane; the
// real statements answer the same empty page.
func TestFirstUnreadUnreadEmptyIsOneProbe(t *testing.T) {
	s, ids, lanes := tierStore(t)
	mark(t, s, true, ids...)
	for _, l := range lanes {
		for _, min := range []int{0, TierRead} {
			q := tierQ(anchorQ(l, AtFirstUnread, 3), min)
			q.Unread = true
			ls := laneStmts[l.Kind]
			ls.belowU, ls.belowUT = "SELECT * FROM no_such_table", "SELECT * FROM no_such_table"
			var p Page
			mustRead(t, s, func(tx *Tx) (err error) {
				p, err = (&pager{t: tx, ls: ls, args: laneArgs(l), q: q}).run(ctx)
				return err
			})
			want := Page{Cards: []Card{}, Gen: p.Gen, RGen: p.RGen}
			if !reflect.DeepEqual(p, want) {
				t.Errorf("%s tier %d: %s, want the empty page", l, min, pageString(p))
			}
			if real := listPage(t, s, q); !reflect.DeepEqual(real, want) {
				t.Errorf("%s tier %d through ListPage: %s, want the empty page", l, min, pageString(real))
			}
		}
	}
}

// D203: a retier moves an article into and out of every lane's
// threshold at once. The w: and c: lanes read the hit's mirror of its
// article's tier, so the write updates every hit of the article: a read
// one's as well as an unread one's, under a verdict that keeps the hits
// (5 and 4) and one that rewrites them (2, which gains sport).
func TestListPageTierFollowsARetier(t *testing.T) {
	s, ids, lanes := tierStore(t)
	news := lanes[4].Category
	sport := addCat(t, s, TopLevel, "sport")
	mark(t, s, true, ids[2])
	applySorts(t, s, treeVersion(t, s),
		SortVerdict{ID: ids[5], Categories: []int64{news}, Tier: tierOf(TierMust)},        // unscored → must
		SortVerdict{ID: ids[4], Categories: []int64{news}, Tier: tierOf(TierSkip)},        // must → skip
		SortVerdict{ID: ids[2], Categories: []int64{news, sport}, Tier: tierOf(TierRead)}) // read: maybe → read
	requireRecount(t, s, "after the retier")
	for _, l := range lanes {
		for _, c := range []struct {
			min    int
			unread bool
			want   []int64
		}{
			{TierMust, false, []int64{ids[5]}},
			{TierRead, false, []int64{ids[5], ids[3], ids[2]}},
			{TierRead, true, []int64{ids[5], ids[3]}},
			{TierMaybe, false, []int64{ids[5], ids[3], ids[2]}},
		} {
			q := tierQ(anchorQ(l, AtNewest, MaxPageLimit), c.min)
			q.Unread = c.unread
			if p := listPage(t, s, q); !slices.Equal(cardIDs(p.Cards), c.want) {
				t.Errorf("%s tier %d unread=%v after the retier: ids %v, want %v", l, c.min, c.unread, cardIDs(p.Cards), c.want)
			}
		}
	}
}

// D189: newer_unread under a threshold counts only the unread
// articles at or above it, above the page's newest card: after the skip
// article, one card a page.
func TestListPageTierNewerUnread(t *testing.T) {
	s, ids, lanes := tierStore(t)
	for _, l := range lanes {
		for _, c := range []struct {
			min   int
			card  int64
			newer int
		}{
			{TierMust, ids[4], 0},
			{TierRead, ids[3], 1},  // 4
			{TierMaybe, ids[2], 2}, // 3 and 4, not the unscored 5
			{0, ids[2], 3},         // 3, 4 and 5
		} {
			p := listPage(t, s, tierQ(PageQuery{Lane: l, Cursor: Cursor{Kind: CursorAfter, ID: ids[1]}, Limit: 1}, c.min))
			if !slices.Equal(cardIDs(p.Cards), []int64{c.card}) || p.NewerUnread != c.newer {
				t.Errorf("%s after 1, tier %d: %s; want [%d], newer_unread %d", l, c.min, pageString(p), c.card, c.newer)
			}
		}
	}
}
