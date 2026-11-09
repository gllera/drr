package engine

import (
	"context"
	"database/sql"
)

// StateFeed is the reader-facing feed (spec §4.1's feeds entry): no config,
// no fetch validators.
type StateFeed struct {
	ID                       int
	Title, URL, Tag          string
	NoTitle                  bool
	ExpireDays               int
	Watermark                int64
	FetchError               string
	LastOK                   int64
	FailStreak               int
	LastNew                  int64
	ContentBytes, AssetBytes int64
	Total, Unread            int
	// UT is Unread by tier bucket (D189): their sum is Unread.
	UT Buckets
}

// State is GET /api/state's content (spec §4.1), read in one transaction.
type State struct {
	Settings
	// LastID is sqlite_sequence's 'articles' value: −1 on a store that never
	// had an article (D42).
	LastID int64
	Feeds  []StateFeed // id order; never nil
	Saved  []int64     // the complete ★ Saved set, save order; never nil
	// SavedFeeds is Saved's parallel array: the feed id of each saved article,
	// same length, same order (D84: the reader scopes the saved set to a feed
	// or tag itself, and counts it per feed, with no second request). Never nil.
	SavedFeeds []int64
	// Watch is every rule by name; never nil. Spec is never put on the wire
	// (the patterns are operator config, spec §4.1).
	Watch []WatchRule
	// Categories is every live branch depth first, with its counters; never
	// nil. Uncategorized is the "No category" sentinel's counters, its unread
	// buckets included (its ID is NoCategory; D189). Descriptions are management data and stay out of the state
	// (D136).
	Categories    []Category
	Uncategorized Category
}

// SetPage is the saved lane's response, in save order (a search pages as an
// ordered lane does, D88).
type SetPage struct {
	Gen, RGen int64
	Cards     []Card // never nil
	Truncated bool
}

// The state and saved statements (design §3.4). The feeds read takes the
// counters, not an article index (spec §3.4 "counters, not scans"), and none
// of the config columns.
const (
	stateFeedsSQL = `SELECT id, url, coalesce(title,''), coalesce(tag,''), coalesce(nt,0), coalesce(exp,0), coalesce(wm,0),
       coalesce(ferr,''), coalesce(last_ok,0), coalesce(fail_streak,0), coalesce(last_new,0),
       cb, ab, total, unread, ut0, ut1, ut2, ut3, ut4
FROM feeds ORDER BY id`
	stateSavedSQL = `SELECT id, feed_id FROM articles INDEXED BY articles_saved WHERE saved IS NOT NULL ORDER BY saved`
	savedLaneSQL  = `SELECT ` + cardCols + ` FROM articles a INDEXED BY articles_saved WHERE a.saved IS NOT NULL
ORDER BY a.saved LIMIT ?`
)

// State reads the settings, last_id, every feed, the saved set, every
// watch rule and the category tree, in t's one transaction.
func (t *Tx) State(ctx context.Context) (State, error) {
	out := State{Feeds: []StateFeed{}, Saved: []int64{}, SavedFeeds: []int64{}, Watch: []WatchRule{}, Categories: []Category{}}
	var err error
	if out.Settings, err = t.Settings(ctx); err != nil {
		return out, err
	}
	if out.LastID, err = t.LastID(ctx); err != nil {
		return out, err
	}
	feeds, err := queryAll(ctx, t.tx, func(r *sql.Rows, f *StateFeed) error {
		return r.Scan(&f.ID, &f.URL, &f.Title, &f.Tag, &f.NoTitle, &f.ExpireDays, &f.Watermark,
			&f.FetchError, &f.LastOK, &f.FailStreak, &f.LastNew,
			&f.ContentBytes, &f.AssetBytes, &f.Total, &f.Unread, &f.UT[0], &f.UT[1], &f.UT[2], &f.UT[3], &f.UT[4])
	}, stateFeedsSQL)
	if err != nil {
		return out, err
	}
	out.Feeds = append(out.Feeds, feeds...)
	saved, err := queryAll(ctx, t.tx, func(r *sql.Rows, v *[2]int64) error { return r.Scan(&v[0], &v[1]) }, stateSavedSQL)
	if err != nil {
		return out, err
	}
	for _, s := range saved {
		out.Saved = append(out.Saved, s[0])
		out.SavedFeeds = append(out.SavedFeeds, s[1])
	}
	rules, err := t.WatchRules(ctx)
	if err != nil {
		return out, err
	}
	out.Watch = append(out.Watch, rules...)
	cats, err := t.Categories(ctx)
	if err != nil {
		return out, err
	}
	out.Categories = append(out.Categories, cats...)
	if out.Uncategorized, err = t.UncategorizedRow(ctx); err != nil {
		return out, err
	}
	return out, nil
}

// ListSaved is the saved lane (spec §4.2): the first SavedCap saves in save
// order, Truncated when there are more.
func (t *Tx) ListSaved(ctx context.Context) (SetPage, error) {
	out := SetPage{Cards: []Card{}}
	st, err := t.Settings(ctx)
	if err != nil {
		return out, err
	}
	out.Gen, out.RGen = st.Gen, st.RGen
	cards, err := t.cards(ctx, savedLaneSQL, SavedCap+1)
	if err != nil {
		return SetPage{Cards: []Card{}}, err
	}
	out.Truncated = len(cards) > SavedCap
	out.Cards = cards[:min(len(cards), SavedCap)]
	return out, nil
}
