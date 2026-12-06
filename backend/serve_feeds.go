package main

import (
	"context"
	"encoding/json/jsontext"
	"fmt"
	"net/http"
	"strings"
)

// feedListView is the read-only feed shape the GUI table consumes: the feedView
// projection (so every writable field round-trips — the GUI's full-replace save
// would silently wipe one it lacked) plus server-owned health fields. Writes
// (POST/PUT) accept title/url/tag/recipe/ingest/pipe/no_title/expire_days/
// dedup_days/dedup_title/check_minutes/summarize — full-replace semantics, like `feed
// apply` (the edit modal always sends the no_title checkbox, expire_days, the
// dedup pool overrides, check_minutes, and the ingest/pipe override values).
// A body without check_minutes resets it to 0 (D135), one without summarize
// to false (D156).
type feedListView struct {
	feedView
	// ID shadows feedView's *int (for jsonx and jsonschema-go alike):
	// a listed feed always has one, so "id" stays a required plain int.
	ID         int   `json:"id"`
	FailStreak int   `json:"fail_streak"`
	LastOK     int64 `json:"last_ok"`
	LastNew    int64 `json:"last_new"`
	// Total is the feed's stored article count; Saved how many of them are in
	// ★ Saved — the count the delete confirmation states (D26, spec §4.5).
	Total int `json:"total"`
	Saved int `json:"saved"`
	// PastWeek is how many articles the feed stored in the past seven days,
	// by fetch time (D169): the feed card's Content line. Only the
	// overview reads it, so listViewOf leaves it nil and a save's echo omits it.
	PastWeek *int `json:"past_week,omitzero"`
}

func listViewOf(ch *Feed) feedListView {
	return feedListView{
		feedView:   *viewOf(ch),
		ID:         ch.id,
		FailStreak: ch.FailStreak,
		LastOK:     ch.LastOK,
		LastNew:    ch.LastNew,
		Total:      ch.Total,
		Saved:      ch.Saved,
	}
}

// saveFeed upserts one feedView whose URL phase 1 already resolved —
// saveFeedTwoPhase's write half, so every surface writes a feed the same way.
// existing is the stored feed the view updates, as this write scope read it,
// or nil for a create. requireTitle rejects a view whose title is empty; see
// saveFeedTwoPhase for which surfaces ask for it. claimURL refuses a URL
// another feed holds (D4) before any field is written. Returns the stored
// *Feed for echo-back; the session commits it when its function returns.
func saveFeed(ctx context.Context, db *DB, existing *Feed, v *feedView, requireTitle bool) (*Feed, error) {
	if requireTitle && strings.TrimSpace(v.Title) == "" { // D218 B6
		return nil, fmt.Errorf("title required")
	}
	if !validFeedURL(v.URL) {
		return nil, fmt.Errorf("invalid url %q", v.URL)
	}
	// v.URL was resolved by phase 1 (outside any write scope); the
	// field-writer just folds it in. No network probe on this path.
	return upsertView(ctx, db, existing, v)
}

func updateFeed(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	handleFeedSave(w, r, &id)
}

// betweenSavePhases is a test seam: nil in production. When set, it runs after
// saveFeedTwoPhase's read scope has ended and its discovery probe returned,
// just before the write scope — where a concurrent writer can land.
var betweenSavePhases func()

// saveFeedTwoPhase is the two-phase feed upsert every writing surface shares
// (the HTTP handlers, the MCP tools, `feed add` and `feed upd`).
//
// id is the feed an update targets, nil for a create. Each phase reads that
// feed once (FeedByID: an unknown id is its 404) and hands it to build as
// existing, the merge base of a partial update and the row the write scope
// writes onto.
//
// Phase 1 is a read scope: read the feed, build the target view, run the
// offline field checks, copy the recipes and the stored URL, and end. The
// subscribe-time discovery probe then runs with no store scope open — it is
// network I/O and must never hold the write lock. Phase 2 is the write scope,
// and it reads the feed and calls build AGAIN against the rows it reads (spec
// §3.4 rule (c)): a partial update's merge base is the stored feed as of this
// write, never a copy read before it, so a peer's change between the phases
// (a discovery repoint, an advanced ETag) survives an edit that did not name
// those fields. The probe's answer applies only to the URL phase 1 resolved:
// when the stored URL moved between the phases and the caller named none,
// v2.URL is that stored URL and is kept as is.
//
// build must therefore be pure over the *DB and the existing feed it is given
// and safe to call twice; a surface whose view does not depend on the store
// returns a fresh copy of its request view each call.
//
// requireTitle is the one rule the surfaces do NOT share. The creates (`feed
// add`, drr_add_feed) and the admin API's full-replace save reject a view whose
// title is empty; the partial updates (`feed upd`, drr_update_feed) pass false,
// because their view merges the STORED title and a store can hold an empty one
// (`store import` titles a feed from its outline's title= else text=, "" when
// it has neither). Rejecting that would refuse every other edit of such a feed,
// so they refuse only an explicit empty title (updateFeedIn.titleErr).
func saveFeedTwoPhase(ctx context.Context, requireTitle bool, id *int, build func(ctx context.Context, db *DB, existing *Feed) (*feedView, error)) (*Feed, error) {
	var v1 *feedView
	var recipes map[string]Recipe
	oldURL := ""
	if err := withDBCtx(ctx, false, func(ctx context.Context, db *DB) error {
		var existing *Feed
		if id != nil {
			var err error
			if existing, err = db.FeedByID(ctx, *id); err != nil {
				return err
			}
			oldURL = existing.URL
		}
		v, err := build(ctx, db, existing)
		if err != nil {
			return err
		}
		// Offline field checks before the probe, so bad input never triggers a
		// fetch: the command and secret-scope checks too (D114,
		// D200), on the values as they will be stored and the URL as given
		// (D202). The write scope checks again, against the rows it
		// reads and on the URL the probe resolved.
		if err := validateFeedFields(v.ExpireDays, v.DedupDays, v.CheckMinutes, v.Ingest, v.Pipe, v.Tag); err != nil {
			return err
		}
		cli, asStored := feedCLI(v.ID == nil), Recipe{Ingest: strings.TrimSpace(v.Ingest), Pipe: filterPipe(v.Pipe), Secrets: filterPipe(v.Secrets)}
		if err := refuseNewCommands(ctx, db, cli, asStored.Ingest, asStored.Pipe); err != nil {
			return err
		}
		if err := refuseFeedGrants(ctx, db, cli, v.Recipe, asStored, v.URL); err != nil {
			return err
		}
		v1 = v
		recipes, err = db.Recipes(ctx)
		return err
	}); err != nil {
		return nil, err
	}
	resolved, err := resolveFeedProbe(ctx, recipes, v1.Recipe, v1.Ingest, oldURL, v1.URL)
	if err != nil {
		return nil, err
	}
	if betweenSavePhases != nil {
		betweenSavePhases()
	}
	var saved *Feed
	err = withDBCtx(ctx, true, func(ctx context.Context, db *DB) error {
		var existing *Feed
		if id != nil {
			var err error
			if existing, err = db.FeedByID(ctx, *id); err != nil {
				return err
			}
		}
		v2, err := build(ctx, db, existing)
		if err != nil {
			return err
		}
		if v2.URL == v1.URL {
			v2.URL = resolved
		}
		s, err := saveFeed(ctx, db, existing, v2, requireTitle)
		saved = s
		return err
	})
	return saved, err
}

// handleFeedSave decodes a feedView, stamps its id (nil = create, non-nil =
// update), upserts via saveFeedTwoPhase, and echoes the stored feed. Shared by
// createFeed + updateFeed.
func handleFeedSave(w http.ResponseWriter, r *http.Request, id *int) {
	var v feedView
	if !decodeJSON(w, r, &v) {
		return
	}
	v.ID = id
	saved, err := saveFeedTwoPhase(r.Context(), true, id, func(context.Context, *DB, *Feed) (*feedView, error) {
		c := v // a fresh copy per call: saveFeedTwoPhase builds twice
		return &c, nil
	})
	if err != nil {
		writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, listViewOf(saved))
}

func deleteFeed(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	// removeFeed runs its own budgeted sessions (D77), so no session is
	// open around it; an absent feed is its first session's 404. A started
	// deletion finishes even if the client goes away (D50).
	if _, err := removeFeed(context.WithoutCancel(r.Context()), id, nil); err != nil {
		writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}

func createFeed(w http.ResponseWriter, r *http.Request) {
	handleFeedSave(w, r, nil) // nil id ⇒ create (any id in the body is ignored)
}

func applyFeedsHandler(w http.ResponseWriter, r *http.Request) {
	// Raw, because parseApplyInput (shared with `drr feed apply`) decides
	// between one object and an array itself.
	var data jsontext.Value
	if !decodeJSON(w, r, &data) {
		return
	}
	views, err := parseApplyInput(data)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	err = withDBCtx(r.Context(), true, func(ctx context.Context, db *DB) error {
		return applyViews(ctx, db, views)
	})
	if err != nil {
		writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]int{"count": len(views)})
}

// tagCount is one tag bucket for the GUI tag filter. Tag "" is the untagged
// bucket. Unlike srr's `inspect --list-tags`, feeds with 0 articles are counted
// so brand-new feeds' tags still appear in the filter.
type tagCount struct {
	Tag      string `json:"tag"`
	Feeds    int    `json:"feeds"`
	Articles int    `json:"articles"`
}
