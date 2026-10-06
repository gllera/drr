package engine

import "context"

// StateFeed is the reader-facing feed (spec §4.1's feeds entry): no config,
// no fetch validators, no boundary GUIDs.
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
}

// State is GET /api/state's content (spec §4.1), read in one transaction.
type State struct {
	Settings
	// LastID is sqlite_sequence's 'articles' value: −1 on a store that never
	// had an article (D42).
	LastID int64
	Feeds  []StateFeed // id order; never nil
	Saved  []int64     // the complete ★ Saved set, save order; never nil
	// Watch is every rule by name; never nil. Spec is never put on the wire
	// (the patterns are operator config, spec §4.1).
	Watch []WatchRule
}

// SetPage is a set lane's response: saved (save order) or search (rank
// order, best first).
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
       cb, ab, total, unread
FROM feeds ORDER BY id`
	stateSavedSQL = `SELECT id FROM articles INDEXED BY articles_saved WHERE saved IS NOT NULL ORDER BY saved`
	savedLaneSQL  = `SELECT ` + cardCols + ` FROM articles a INDEXED BY articles_saved WHERE a.saved IS NOT NULL
ORDER BY a.saved LIMIT ?`
)

// State reads the settings, last_id, every feed, the saved set and every
// watch rule, in t's one transaction.
func (t *Tx) State(ctx context.Context) (State, error) {
	out := State{Feeds: []StateFeed{}, Saved: []int64{}, Watch: []WatchRule{}}
	var err error
	if out.Settings, err = t.Settings(ctx); err != nil {
		return out, err
	}
	if out.LastID, err = t.LastID(ctx); err != nil {
		return out, err
	}
	rows, err := t.tx.QueryContext(ctx, stateFeedsSQL)
	if err != nil {
		return out, err
	}
	for rows.Next() {
		var f StateFeed
		if err := rows.Scan(&f.ID, &f.URL, &f.Title, &f.Tag, &f.NoTitle, &f.ExpireDays, &f.Watermark,
			&f.FetchError, &f.LastOK, &f.FailStreak, &f.LastNew,
			&f.ContentBytes, &f.AssetBytes, &f.Total, &f.Unread); err != nil {
			rows.Close()
			return out, err
		}
		out.Feeds = append(out.Feeds, f)
	}
	if err := rows.Close(); err != nil {
		return out, err
	}
	if err := rows.Err(); err != nil {
		return out, err
	}
	if out.Saved, err = t.queryIDs(ctx, stateSavedSQL); err != nil {
		return out, err
	}
	if out.Saved == nil {
		out.Saved = []int64{}
	}
	rules, err := t.WatchRules(ctx)
	if err != nil {
		return out, err
	}
	out.Watch = append(out.Watch, rules...)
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
