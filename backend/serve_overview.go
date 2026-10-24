package main

import (
	"cmp"
	"context"
	"net/http"
	"slices"
	"strings"
)

// overviewView is the whole-store snapshot the reader's management dialogs
// render from in a single store read, with feeds projected to the UI list shape —
// exposing the id and the friendly `error`, and omitting the per-feed
// dedup/cache internals (etag/wm/last_modified) that the UI can't use and
// that would bloat the payload — plus the derived tag buckets riding along so
// the client needn't re-aggregate.
type overviewView struct {
	Feeds   []feedListView    `json:"feeds"`
	Tags    []tagCount        `json:"tags"`
	Recipes map[string]Recipe `json:"recipes"`
	// Gen is the store's change counter (D26): it moves whenever articles are
	// added or deleted, a feed is added, removed or renamed, or a watch rule
	// changes, so the console can tell a stale snapshot from a fresh one.
	Gen int64 `json:"gen"`
	// LastID is the highest article id ever allocated; -1 on an empty store.
	LastID    int64 `json:"last_id"`
	FetchedAt int64 `json:"fetched_at"`
	// Total is the number of articles stored across every feed (Σ feeds.total).
	Total int `json:"total"`
	// DedupDays is the *effective* store-wide default dedup horizon (the stored
	// default, or the built-in when unset/≤0) — the Tools tab renders and edits
	// it. Always present so the webui needn't know the built-in default.
	DedupDays int `json:"dedup_days"`
	// Version is the running binary's version ("development" outside release
	// builds — main.go's ldflags var), so the webui can label itself.
	Version string `json:"version"`
	// Categories are the live branches depth first, with their descriptions
	// and counters (the state carries no description); Uncategorized is "No
	// category"; Sorting is the sorter's health (D136).
	Categories    []categoryView  `json:"categories"`
	Uncategorized countsWire      `json:"uncategorized"`
	Sorting       *sortStatusView `json:"sorting"`
	// TreeSources are the tags and feeds the whole tree claims, always
	// present, [] when none (D138).
	TreeSources treeSourcesView `json:"tree_sources"`
}

// buildOverview projects an already-open DB into the overview snapshot. It is
// the whole body of the `/api/overview` handler, factored out so other
// consumers of the same projection (the MCP tool layer) wrap it instead of
// forking it — the wire shape stays defined in exactly one place. The caller
// owns the DB scope; every read is in its one transaction.
func buildOverview(ctx context.Context, db *DB) (overviewView, error) {
	all, err := db.Feeds(ctx)
	if err != nil {
		return overviewView{}, err
	}
	recipes, err := db.Recipes(ctx)
	if err != nil {
		return overviewView{}, err
	}
	set, err := db.Settings(ctx)
	if err != nil {
		return overviewView{}, err
	}
	lastID, err := db.LastID(ctx)
	if err != nil {
		return overviewView{}, err
	}
	cats, err := db.Categories(ctx)
	if err != nil {
		return overviewView{}, err
	}
	categories := make([]categoryView, 0, len(cats))
	for _, c := range cats {
		categories = append(categories, viewOfCategory(c))
	}
	uTotal, uUnread, err := db.tx.Uncategorized(ctx)
	if err != nil {
		return overviewView{}, err
	}
	sorting, err := viewOfSorting(ctx, db)
	if err != nil {
		return overviewView{}, err
	}
	treeTags, treeFeeds, err := db.RootSources(ctx)
	if err != nil {
		return overviewView{}, err
	}
	// Project feeds to the UI list shape, sorted case-insensitively by title —
	// on one precomputed key per feed, not a ToLower per comparison (the
	// console re-pulls this snapshot after every fetch stream).
	type keyedView struct {
		key  string
		view feedListView
	}
	rows := make([]keyedView, 0, len(all))
	total := 0
	for _, ch := range all {
		v := listViewOf(ch)
		rows = append(rows, keyedView{strings.ToLower(v.Title), v})
		total += ch.Total
	}
	slices.SortFunc(rows, func(a, b keyedView) int { return cmp.Compare(a.key, b.key) })
	feeds := make([]feedListView, len(rows))
	for i, r := range rows {
		feeds[i] = r.view
	}
	// Aggregate feeds into tag buckets (tag "" = untagged), sorted by tag.
	agg := map[string]*tagCount{}
	for _, ch := range all {
		tc := agg[ch.Tag]
		if tc == nil {
			tc = &tagCount{Tag: ch.Tag}
			agg[ch.Tag] = tc
		}
		tc.Feeds++
		tc.Articles += ch.Total
	}
	tags := make([]tagCount, 0, len(agg))
	for _, tc := range agg {
		tags = append(tags, *tc)
	}
	slices.SortFunc(tags, func(a, b tagCount) int { return cmp.Compare(a.Tag, b.Tag) })
	return overviewView{
		Feeds:     feeds,
		Tags:      tags,
		Recipes:   recipes,
		Gen:       set.Gen,
		LastID:    lastID,
		FetchedAt: set.FetchedAt,
		Total:     total,
		DedupDays: effectiveStoreDedup(set.DedupDays),
		Version:   version,

		Categories:    categories,
		Uncategorized: countsWire{Total: uTotal, Unread: uUnread},
		Sorting:       sorting,
		TreeSources:   treeSourcesView{Tags: nonNil(treeTags), Feeds: nonNil(treeFeeds)},
	}, nil
}

func getOverview(w http.ResponseWriter, r *http.Request) {
	var out overviewView
	err := withDBCtx(r.Context(), false, func(ctx context.Context, db *DB) error {
		var e error
		out, e = buildOverview(ctx, db)
		return e
	})
	if err != nil {
		writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}
