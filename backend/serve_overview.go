package main

import (
	"cmp"
	"context"
	"net/http"
	"slices"
	"strings"
)

// overviewView is the whole-store snapshot the admin console renders every tab
// from in a single store read, with feeds projected to the UI list shape —
// exposing the id and the friendly `error`, and omitting the per-feed
// dedup/cache internals (bg/etag/wm/last_modified) that the UI can't use and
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
}

// buildOverview projects an already-open DB into the overview snapshot. It is
// the whole body of the `/api/overview` handler, factored out so other
// consumers of the same projection (the MCP tool layer) wrap it instead of
// forking it — the wire shape stays defined in exactly one place. The caller
// owns the DB scope; this reads only what that scope already loaded.
func buildOverview(db *DB) overviewView {
	// Project feeds to the UI list shape, sorted case-insensitively by title —
	// on one precomputed key per feed, not a ToLower per comparison (the
	// console re-pulls this snapshot after every fetch stream).
	type keyedView struct {
		key  string
		view feedListView
	}
	rows := make([]keyedView, 0, len(db.Feeds()))
	total := 0
	for _, ch := range db.Feeds() {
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
	for _, ch := range db.Feeds() {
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
		Recipes:   db.core.Recipes,
		Gen:       db.Gen(),
		LastID:    db.LastID(),
		FetchedAt: db.FetchedAt(),
		Total:     total,
		DedupDays: effectiveStoreDedup(db.core.DedupDays),
		Version:   version,
	}
}

func getOverview(w http.ResponseWriter, r *http.Request) {
	var out overviewView
	err := withDBCtx(r.Context(), false, func(_ context.Context, db *DB) error {
		out = buildOverview(db)
		return nil
	})
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}
