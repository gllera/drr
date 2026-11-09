package main

import (
	"cmp"
	"context"
	"net/http"
	"slices"
	"strings"
	"time"

	"drr/aitx"
	"drr/engine"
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
	// Categories are the live branches depth first, with their descriptions,
	// counters, sources and closed flag (the state carries none of those but
	// the counters; closed is D141's); Uncategorized is "No
	// category"; Sorting is the sorter's health (D136).
	Categories    []categoryView  `json:"categories"`
	Uncategorized countsWire      `json:"uncategorized"`
	Sorting       *sortStatusView `json:"sorting"`
	// TreeSources are the tags and feeds the whole tree claims, always
	// present, [] when none (D138).
	TreeSources treeSourcesView `json:"tree_sources"`
	// AI is the #ai engine's health in this process (D140): the
	// counters since it started and for today's UTC day.
	AI aiStatusView `json:"ai"`
	// Relevance is the profile and how the sorter's window scored
	// (D189).
	Relevance relevanceView `json:"relevance"`
}

// relevanceView is the overview's relevance block: the profile ("" when
// relevance is off) and the count of the last sortWindow's articles by
// engine.TierBucket (unscored, skip, maybe, read, must).
type relevanceView struct {
	Profile   string         `json:"profile"`
	Breakdown engine.Buckets `json:"breakdown"`
}

// aiStatusView is the overview's ai block; without a key it is
// {"enabled":false}. Over MCP the model is blanked, as sorting.model is.
type aiStatusView struct {
	engineStatusView
	// Summary is the summary engine's block (D156): absent without a key
	// unless summary-batch is on, then {"enabled":false,"batch":{…}} so a
	// queue nothing sends is visible (D158).
	Summary *summaryStatusView `json:"summary,omitzero"`
	// Digest is the digest engine's block (D159): present when the
	// process has the engine.
	Digest *digestStatusView `json:"digest,omitzero"`
}

// blankModels blanks every engine's model: over MCP nothing about the Claude
// API is visible (design §6.2), and config_error stays, as last_error does.
func (v *aiStatusView) blankModels() {
	v.Model = "" // D140
	if v.Summary != nil {
		v.Summary.Model = "" // D156
	}
	if v.Digest != nil {
		v.Digest.Model = "" // D159
	}
}

// digestStatusView is the digest engine's health and its open batches.
type digestStatusView struct {
	engineStatusView
	OpenBatches int `json:"open_batches,omitzero"`
}

// summaryStatusView is the summary engine's health and, when it queues or
// sends batches, the queue's (D158).
type summaryStatusView struct {
	engineStatusView
	// Batch is absent in a process with live summaries and no batcher.
	Batch *summaryBatchView `json:"batch,omitzero"`
}

// summaryBatchView is the summary queue and the batches: its mode, the rows
// not yet sent, the rows in open batches, the open batches, and the last
// batch this process received. Last is the report of drr serve's batcher, so
// it is absent in any other process (D158).
type summaryBatchView struct {
	Mode        string              `json:"mode"` // "live" or "batch"
	Queued      int                 `json:"queued,omitzero"`
	InBatches   int                 `json:"in_batches,omitzero"`
	OpenBatches int                 `json:"open_batches,omitzero"`
	Last        *summaryBatchReport `json:"last,omitzero"`
}

// engineStatusView is one AI engine's health: the #ai one's, or the summary
// one's, which counts its own tokens against its own cap.
type engineStatusView struct {
	Enabled     bool                           `json:"enabled"`
	Model       string                         `json:"model,omitempty"`
	ConfigError string                         `json:"config_error,omitempty"`
	Reserved    int64                          `json:"reserved,omitzero"`
	Day         int64                          `json:"day,omitzero"`
	DayTokens   int64                          `json:"day_tokens,omitzero"`
	DailyCap    int64                          `json:"daily_cap,omitzero"`
	Today       map[string]aitx.TransformStats `json:"today,omitempty"`
	Since       map[string]aitx.TransformStats `json:"since,omitempty"`
}

// viewOfAI reads the process's AI engines, when there are any, and the
// summary queue through db.
func viewOfAI(ctx context.Context, db *DB) (aiStatusView, error) {
	v := aiStatusView{engineStatusView: viewOfEngine(procAI)}
	if procDigest != nil {
		open, _, err := db.Tx().BatchTotals(ctx, digestBatchKind)
		if err != nil {
			return v, err
		}
		v.Digest = &digestStatusView{engineStatusView: viewOfEngine(procDigest), OpenBatches: open}
	}
	if procSummary == nil && !procSummaryCfg.SummaryBatch {
		return v, nil
	}
	sv := &summaryStatusView{engineStatusView: viewOfEngine(procSummary)}
	v.Summary = sv
	if b := procSummaryBatcher; b != nil || procSummaryCfg.SummaryBatch {
		bv := &summaryBatchView{Mode: "live"}
		if procSummaryCfg.SummaryBatch {
			bv.Mode = "batch"
		}
		if b != nil {
			bv.Last = b.status()
		}
		var err error
		if bv.Queued, bv.InBatches, bv.OpenBatches, err = db.Tx().SummaryQueueStats(ctx); err != nil {
			return v, err
		}
		sv.Batch = bv
	}
	return v, nil
}

func viewOfEngine(e *aitx.Engine) engineStatusView {
	if e == nil {
		return engineStatusView{}
	}
	st := e.Status()
	return engineStatusView{Enabled: true, Model: st.Model, ConfigError: st.ConfigError,
		Reserved: st.Reserved, Day: st.Day, DayTokens: st.DayTokens, DailyCap: st.DailyCap, Today: st.Today, Since: st.Since}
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
	cb, err := readCategoryBlock(ctx, db)
	if err != nil {
		return overviewView{}, err
	}
	categories := make([]categoryView, 0, len(cb.cats))
	for _, c := range cb.cats {
		categories = append(categories, viewOfCategory(c))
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
	// Each row's past-week count (D169) is one index range per feed.
	weekAgo := time.Now().Unix() - 7*24*3600
	for _, ch := range all {
		v := listViewOf(ch)
		n, err := db.Tx().FetchedSince(ctx, ch.id, weekAgo)
		if err != nil {
			return overviewView{}, err
		}
		v.PastWeek = &n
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
	ai, err := viewOfAI(ctx, db)
	if err != nil {
		return overviewView{}, err
	}
	var rel relevanceView
	if rel.Profile, err = db.Tx().Profile(ctx); err != nil {
		return overviewView{}, err
	}
	if rel.Breakdown, err = db.Tx().TierBreakdown(ctx, time.Now().Add(-sortWindow).Unix()); err != nil {
		return overviewView{}, err
	}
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
		Uncategorized: cb.uncategorized,
		Sorting:       cb.sorting,
		AI:            ai,
		TreeSources:   cb.treeSources,
		Relevance:     rel,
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
