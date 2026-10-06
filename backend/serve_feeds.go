package main

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
)

// feedListView is the read-only feed shape the GUI table consumes: the feedView
// projection (so every writable field round-trips — the GUI's full-replace save
// would silently wipe one it lacked) plus server-owned health fields. Writes
// (POST/PUT) accept title/url/tag/recipe/ingest/pipe/no_title/expire_days/
// dedup_days/dedup_title — full-replace semantics, like `feed apply` (the edit
// modal always sends the no_title checkbox, expire_days, the dedup pool
// overrides, and the ingest/pipe override values).
type feedListView struct {
	feedView
	// ID shadows feedView's *int (for encoding/json and jsonschema-go alike):
	// a listed feed always has one, so "id" stays a required plain int.
	ID         int   `json:"id"`
	FailStreak int   `json:"fail_streak"`
	LastOK     int64 `json:"last_ok"`
	LastNew    int64 `json:"last_new"`
	// Total is the feed's stored article count; Saved how many of them are in
	// ★ Saved — the count the delete confirmation states (D26, spec §4.5).
	Total int `json:"total"`
	Saved int `json:"saved"`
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
// requireTitle rejects a view whose title is empty; see saveFeedTwoPhase for
// which surfaces ask for it. claimURL refuses a URL another feed holds (D4)
// before any field is written. Returns the stored *Feed for echo-back.
func saveFeed(ctx context.Context, db *DB, v *feedView, requireTitle bool) (*Feed, error) {
	if requireTitle && v.Title == "" {
		return nil, fmt.Errorf("title required")
	}
	if !validFeedURL(v.URL) {
		return nil, fmt.Errorf("invalid url %q", v.URL)
	}
	isCreate := v.ID == nil
	var ch *Feed
	if isCreate {
		ch = &Feed{}
	} else {
		existing, err := db.FeedByID(*v.ID)
		if err != nil {
			return nil, err
		}
		ch = existing
	}
	if err := claimURL(db, ch, v.URL); err != nil {
		return nil, err
	}
	// v.URL was resolved by phase 1 (outside any write scope); the
	// field-writer just folds it in. No network probe on this path.
	writeFeedView(ch, v)
	if err := normalizeFeed(ch, db.core.Recipes); err != nil {
		return nil, err
	}
	if isCreate {
		if err := db.AddFeed(ch); err != nil {
			return nil, err
		}
	}
	return ch, db.Commit(ctx)
}

func updateFeed(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		writeErr(w, err)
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
// Phase 1 is a read scope: build the target view, run the offline field
// checks, copy the recipes and the stored URL, and end. The subscribe-time
// discovery probe then runs with no store scope open — it is network I/O and
// must never hold the write lock. Phase 2 is the write scope, and it calls
// build AGAIN against the rows it loaded (spec §3.4 rule (c)): a partial
// update's merge base is the stored feed as of this write, never a copy read
// before it, so a peer's change between the phases (a discovery repoint, an
// advanced ETag) survives an edit that did not name those fields. The probe's
// answer applies only to the URL phase 1 resolved: when the stored URL moved
// between the phases and the caller named none, v2.URL is that stored URL and
// is kept as is.
//
// build must therefore be pure over the *DB it is given and safe to call
// twice; a surface whose view does not depend on the store returns a fresh
// copy of its request view each call.
//
// requireTitle is the one rule the surfaces do NOT share. The creates (`feed
// add`, drr_add_feed) and the admin API's full-replace save reject a view whose
// title is empty; the partial updates (`feed upd`, drr_update_feed) pass false,
// because their view merges the STORED title and a store can hold an empty one
// (`store import` titles a feed from its outline's title= else text=, "" when
// it has neither). Rejecting that would refuse every other edit of such a feed,
// so they refuse only an explicit empty title (updateFeedIn.titleErr).
func saveFeedTwoPhase(ctx context.Context, requireTitle bool, build func(db *DB) (*feedView, error)) (*Feed, error) {
	var v1 *feedView
	var recipes map[string]Recipe
	oldURL := ""
	if err := withDBCtx(ctx, false, func(_ context.Context, db *DB) error {
		v, err := build(db)
		if err != nil {
			return err
		}
		// Offline field checks before the probe, so bad input never triggers a fetch.
		if err := validateFeedFields(v.ExpireDays, v.DedupDays, v.Ingest, v.Pipe, v.Tag); err != nil {
			return err
		}
		if v.ID != nil {
			existing, err := db.FeedByID(*v.ID)
			if err != nil {
				return err
			}
			oldURL = existing.URL
		}
		v1, recipes = v, maps.Clone(db.core.Recipes)
		return nil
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
		v2, err := build(db)
		if err != nil {
			return err
		}
		if v2.URL == v1.URL {
			v2.URL = resolved
		}
		s, err := saveFeed(ctx, db, v2, requireTitle)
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
	saved, err := saveFeedTwoPhase(r.Context(), true, func(*DB) (*feedView, error) {
		c := v // a fresh copy per call: saveFeedTwoPhase builds twice
		return &c, nil
	})
	if err != nil {
		writeErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, listViewOf(saved))
}

func deleteFeed(w http.ResponseWriter, r *http.Request) {
	id, err := pathID(r)
	if err != nil {
		writeErr(w, err)
		return
	}
	mutateStore(w, r, "deleted", func(ctx context.Context, db *DB) error {
		if _, e := db.FeedByID(id); e != nil {
			return e // 404 when absent
		}
		if e := db.RemoveFeed(ctx, id); e != nil {
			return e
		}
		return db.Commit(ctx)
	})
}

func createFeed(w http.ResponseWriter, r *http.Request) {
	handleFeedSave(w, r, nil) // nil id ⇒ create (any id in the body is ignored)
}

func applyFeedsHandler(w http.ResponseWriter, r *http.Request) {
	// Raw, because parseApplyInput (shared with `drr feed apply`) decides
	// between one object and an array itself.
	var data json.RawMessage
	if !decodeJSON(w, r, &data) {
		return
	}
	views, err := parseApplyInput(data)
	if err != nil {
		writeErr(w, err)
		return
	}
	err = withDBCtx(r.Context(), true, func(ctx context.Context, db *DB) error {
		return applyViews(ctx, db, views)
	})
	if err != nil {
		writeErr(w, err)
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
