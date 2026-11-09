package main

import "drr/engine"

// The read API's wire contract (spec §4.1, step-3 design §5.1): every
// response and request body of the six reader routes, with its json tags.
// gen-ts emits each one into frontend/src/js/format.gen.ts (D19), so these
// tags are the contract the reader compiles against, and
// TestAPIResponsesMatchTheirDTOs checks real responses against them.
//
// No omitempty on state or cards (D56): every field spec §4.1 lists is always
// present, so the reader's in-place state update (spec §5.1) sees a recovered
// feed's "ferr": "" and "fail_streak": 0 instead of a missing key. A
// ts:"nonnull" tag marks a map, slice or pointer the server never sends as
// null: gen-ts drops the `| null` it otherwise emits for those.

// apiVersion is GET /api/state's v (spec §4.4): a shell that supports a lower
// version raises its TooNewError. A change an older shell cannot speak — a
// route's grammar or its response — raises it: 2 since D88, whose search is a
// paged list that a cursor-less pre-D88 request meets with a 400.
const apiVersion = 2

// stateFeedWire is one feed in GET /api/state: srr's reader-facing feed names
// (FeedPublic) minus total_art/add_idx/xp, plus the live total and unread.
type stateFeedWire struct {
	Title        string `json:"title"`
	URL          string `json:"url"`
	Tag          string `json:"tag"` // "" when untagged
	NoTitle      bool   `json:"nt"`
	ExpireDays   int    `json:"exp"`  // 0 = keep forever
	Watermark    int64  `json:"wm"`   // 0 = none yet
	FetchError   string `json:"ferr"` // "" when healthy
	LastOK       int64  `json:"last_ok"`
	FailStreak   int    `json:"fail_streak"`
	LastNew      int64  `json:"last_new"`
	ContentBytes int64  `json:"cb"`
	AssetBytes   int64  `json:"ab"`
	Total        int    `json:"total"`
	Unread       int    `json:"unread"`
	// UT is Unread by tier bucket [unscored, skip, maybe, read, must]; their
	// sum is Unread (D189). Counters, not scans (spec §3.4).
	UT [5]int64 `json:"ut"`
}

// watchStateWire is one watch rule in GET /api/state. The rule's match spec
// is operator config and never ships (spec §4.1).
type watchStateWire struct {
	Total  int64    `json:"total"`
	Unread int64    `json:"unread"`
	UT     [5]int64 `json:"ut"`    // Unread by tier bucket (D189)
	Since  int64    `json:"since"` // unix seconds the spec was set
}

// countsWire is a total, an unread count and its tier buckets
// (D189): "No category" in the state and the overview (D136).
type countsWire struct {
	Total  int64    `json:"total"`
	Unread int64    `json:"unread"`
	UT     [5]int64 `json:"ut"`
}

// categoryStateWire is one live branch in GET /api/state. Its description is
// management data and never ships here.
type categoryStateWire struct {
	Name   string   `json:"name"`
	Parent int64    `json:"parent"` // -1: top level
	Pos    int      `json:"pos"`
	Total  int64    `json:"total"`
	Unread int64    `json:"unread"`
	UT     [5]int64 `json:"ut"` // Unread by tier bucket (D189)
}

// stateWire is GET /api/state's body.
type stateWire struct {
	V         int                   `json:"v"`
	Instance  string                `json:"instance"`
	Gen       int64                 `json:"gen"`
	RGen      int64                 `json:"rgen"`
	FetchedAt int64                 `json:"fetched_at"`
	LastID    int64                 `json:"last_id"` // −1 on a store that never had an article (D42)
	Feeds     map[int]stateFeedWire `json:"feeds" ts:"nonnull"`
	Saved     []int64               `json:"saved" ts:"nonnull"` // the complete ★ Saved set, save order
	// SavedFeeds is saved's parallel array: each saved article's feed id (D84).
	SavedFeeds []int64                   `json:"sf" ts:"nonnull"`
	Watch      map[string]watchStateWire `json:"watch" ts:"nonnull"`
	// Categories are the live branches by id (D136).
	Categories    map[int64]categoryStateWire `json:"categories" ts:"nonnull"`
	Uncategorized countsWire                  `json:"uncategorized"` // "No category"
	Sorting       bool                        `json:"csort"`         // a sorter runs in this process
	CGen          int64                       `json:"cgen"`          // the category-membership generation
	// TGen is the tier generation (D189): it moves with every write
	// that changes an article's tier, and a lane open under a relevance
	// threshold reopens when it moves.
	TGen int64 `json:"tgen"`
	// RProf is whether a relevance profile is set (D189): the
	// reader offers its tier threshold only then. The profile's text is
	// management data and never ships here.
	RProf bool `json:"rprof"`
}

// cardWire is one list row (spec §4.1's {id, f, w, t, read}) and its tier.
type cardWire struct {
	ID    int64  `json:"id"`
	Feed  int    `json:"f"`
	W     int64  `json:"w"` // published, else fetched_at
	Title string `json:"t"` // "" for a titleless article
	Read  bool   `json:"read"`
	// Tier is the article's relevance tier 0..3, null when unscored: always
	// present, and skip's 0 is a value (D189).
	Tier *int `json:"tier"`
}

// listAtWire is an ordered lane's at= response: at (a card or null) and
// newer_unread are always present (D56).
type listAtWire struct {
	Gen         int64      `json:"gen"`
	RGen        int64      `json:"rgen"`
	Cards       []cardWire `json:"cards" ts:"nonnull"`
	At          *cardWire  `json:"at"` // null: no row has the anchor id, or the lane token names nothing
	MoreOlder   bool       `json:"more_older"`
	MoreNewer   bool       `json:"more_newer"`
	NewerUnread int        `json:"newer_unread"`
}

// listPageWire is an ordered lane's before= or after= response: no at, and
// newer_unread on after= only (D56).
type listPageWire struct {
	Gen         int64      `json:"gen"`
	RGen        int64      `json:"rgen"`
	Cards       []cardWire `json:"cards" ts:"nonnull"`
	MoreOlder   bool       `json:"more_older"`
	MoreNewer   bool       `json:"more_newer"`
	NewerUnread *int       `json:"newer_unread,omitzero"` // after= only
}

// setLaneWire is the saved lane's response (a search answers list pages, D88).
type setLaneWire struct {
	Gen       int64      `json:"gen"`
	RGen      int64      `json:"rgen"`
	Cards     []cardWire `json:"cards" ts:"nonnull"` // save order
	Truncated bool       `json:"truncated"`
}

// markWire is POST /api/read's and POST /api/read/lane's response: the ids
// that flipped and the new counts of the feeds and rules the mark covers
// (D64), each beside its tier buckets, under the same keys (D189).
type markWire struct {
	RGen    int64               `json:"rgen"`
	Changed []int64             `json:"changed" ts:"nonnull"`
	Unread  map[int]int64       `json:"unread" ts:"nonnull"`
	UT      map[int][5]int64    `json:"ut" ts:"nonnull"`
	Watch   map[string]int64    `json:"watch" ts:"nonnull"`
	WatchUT map[string][5]int64 `json:"wut" ts:"nonnull"`
	// Categories are the new unread counts of the branches the mark covers;
	// "No category" is under -1 (D136).
	Categories map[int64]int64    `json:"cat" ts:"nonnull"`
	CatUT      map[int64][5]int64 `json:"cut" ts:"nonnull"`
}

// savedWire is POST /api/saved's response.
type savedWire struct {
	RGen int64 `json:"rgen"`
}

// errorWire is every JSON error body (spec §4.4).
type errorWire struct {
	Error string `json:"error"`
}

// The request bodies. A pointer or a nil slice detects a missing required
// field: an absent "ids" decodes to nil, an empty array to a non-nil slice.

// readReq is POST /api/read's body: both fields required, ids may be empty.
type readReq struct {
	IDs  []int64 `json:"ids" ts:"nonnull"`
	Read *bool   `json:"read" ts:"nonnull"`
}

// laneReadReq is POST /api/read/lane's body: an ordered lane token, the
// highest id to mark and the tier threshold, 0..3, absent or 0 none
// (D189).
type laneReadReq struct {
	Lane string `json:"lane"`
	Upto *int64 `json:"upto" ts:"nonnull"`
	Tier int    `json:"tier,omitzero"`
}

// savedReq is POST /api/saved's body.
type savedReq struct {
	ID    *int64 `json:"id" ts:"nonnull"`
	Saved *bool  `json:"saved" ts:"nonnull"`
}

// stateWireOf projects the engine's state and the process's part of it (p,
// procState) onto the wire. engine.State's feeds carry no config; a rule's
// Spec is dropped here, so no pattern an operator watches for leaves the
// server (spec §4.1).
func stateWireOf(s engine.State, p procState) stateWire {
	out := stateWire{
		V: apiVersion, Instance: s.Instance, Gen: s.Gen, RGen: s.RGen, FetchedAt: s.FetchedAt, LastID: s.LastID,
		Feeds: make(map[int]stateFeedWire, len(s.Feeds)),
		Saved: s.Saved, SavedFeeds: s.SavedFeeds,
		Watch:         make(map[string]watchStateWire, len(s.Watch)),
		Categories:    make(map[int64]categoryStateWire, len(s.Categories)),
		Uncategorized: countsWireOf(s.Uncategorized),
		Sorting:       p.Sorting, CGen: s.CGen, TGen: s.TGen, RProf: s.Profile != "",
	}
	if out.Saved == nil {
		out.Saved = []int64{}
	}
	if out.SavedFeeds == nil {
		out.SavedFeeds = []int64{}
	}
	for _, f := range s.Feeds {
		out.Feeds[f.ID] = stateFeedWire{
			Title: f.Title, URL: f.URL, Tag: f.Tag, NoTitle: f.NoTitle, ExpireDays: f.ExpireDays,
			Watermark: f.Watermark, FetchError: f.FetchError, LastOK: f.LastOK, FailStreak: f.FailStreak,
			LastNew: f.LastNew, ContentBytes: f.ContentBytes, AssetBytes: f.AssetBytes,
			Total: f.Total, Unread: f.Unread, UT: f.UT,
		}
	}
	for _, r := range s.Watch {
		out.Watch[r.Name] = watchStateWire{Total: r.Total, Unread: r.Unread, UT: r.UT, Since: r.Since}
	}
	for _, c := range s.Categories {
		out.Categories[c.ID] = categoryStateWire{Name: c.Name, Parent: c.Parent, Pos: c.Pos, Total: c.Total, Unread: c.Unread, UT: c.UT}
	}
	return out
}

// countsWireOf is a branch's counters, "No category"'s in the state and the
// overview.
func countsWireOf(c engine.Category) countsWire {
	return countsWire{Total: c.Total, Unread: c.Unread, UT: c.UT}
}

func cardWireOf(c engine.Card) cardWire {
	return cardWire{ID: c.ID, Feed: c.Feed, W: c.W, Title: c.Title, Read: c.Read, Tier: c.Tier}
}

// cardsWireOf is never nil: an empty page answers "cards": [].
func cardsWireOf(cs []engine.Card) []cardWire {
	out := make([]cardWire, len(cs))
	for i, c := range cs {
		out[i] = cardWireOf(c)
	}
	return out
}

// listAtWireOf is an at= page's response.
func listAtWireOf(p engine.Page) listAtWire {
	out := listAtWire{
		Gen: p.Gen, RGen: p.RGen, Cards: cardsWireOf(p.Cards),
		MoreOlder: p.MoreOlder, MoreNewer: p.MoreNewer, NewerUnread: p.NewerUnread,
	}
	if p.At != nil {
		at := cardWireOf(*p.At)
		out.At = &at
	}
	return out
}

// listPageWireOf is a before= (after false) or after= page's response.
func listPageWireOf(p engine.Page, after bool) listPageWire {
	out := listPageWire{Gen: p.Gen, RGen: p.RGen, Cards: cardsWireOf(p.Cards), MoreOlder: p.MoreOlder, MoreNewer: p.MoreNewer}
	if after {
		n := p.NewerUnread
		out.NewerUnread = &n
	}
	return out
}

// setLaneWireOf is a saved or search response.
func setLaneWireOf(p engine.SetPage) setLaneWire {
	return setLaneWire{Gen: p.Gen, RGen: p.RGen, Cards: cardsWireOf(p.Cards), Truncated: p.Truncated}
}

// markWireOf is a mark's response; its slices and maps are never null.
func markWireOf(m engine.MarkResult) markWire {
	out := markWire{RGen: m.RGen, Changed: m.Changed, Unread: m.Unread, Watch: m.Watch, Categories: m.Categories,
		UT: bucketsWireOf(m.UT), WatchUT: bucketsWireOf(m.WatchUT), CatUT: bucketsWireOf(m.CatUT)}
	if out.Changed == nil {
		out.Changed = []int64{}
	}
	if out.Unread == nil {
		out.Unread = map[int]int64{}
	}
	if out.Watch == nil {
		out.Watch = map[string]int64{}
	}
	if out.Categories == nil {
		out.Categories = map[int64]int64{}
	}
	return out
}

// bucketsWireOf is a mark's tier buckets by key (D189), never nil.
func bucketsWireOf[K comparable](m map[K]engine.Buckets) map[K][5]int64 {
	out := make(map[K][5]int64, len(m))
	for k, b := range m {
		out[k] = b
	}
	return out
}
