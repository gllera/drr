package main

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"net/http"
	"strconv"

	"drr/engine"
)

// The category tree's admin routes (D136, the categories design
// §6.1): data, not commands, so they are allowed over HTTP. Each validates
// before it takes the write lock, and each edit asks the sorter for a round
// (editTree, removeCategory), since a changed tree makes the last week's
// articles candidates again.

// msgNegativeCategoryID is the refusal of an id below 0 where an existing
// branch is expected, the admin routes' and MCP's alike (D136).
const msgNegativeCategoryID = "category id must be 0 or greater"

// categoryID parses the {id} of a branch route and answers the 400 itself
// when it names no branch: not an integer, or below 0 (the sentinel -1 is "No
// category", never a branch), for PUT and DELETE alike (D136).
// Either is the client's mistake, decided before the store is touched, so it
// goes out through writeErrStatus as the reader routes' 400s do: writeErr
// logs every 400 it answers (D113), since it cannot tell a refusal from a
// store failure. (A source refusal is also errValidation, so the CLI exits 4;
// over HTTP it is the same default 400.)
func categoryID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	raw := r.PathValue("id")
	id, err := strconv.ParseInt(raw, 10, 64)
	switch {
	case err != nil:
		writeErrStatus(w, http.StatusBadRequest, fmt.Sprintf("invalid category id %q: %v", raw, err))
		return 0, false
	case id < 0:
		writeErrStatus(w, http.StatusBadRequest, msgNegativeCategoryID)
		return 0, false
	}
	return id, true
}

func postCategory(w http.ResponseWriter, r *http.Request) {
	body := struct {
		Parent      int64    `json:"parent"`
		Name        string   `json:"name"`
		Description string   `json:"description"`
		Tags        []string `json:"tags"`
		Feeds       []int64  `json:"feeds"`
	}{Parent: engine.TopLevel}
	if !decodeJSON(w, r, &body) {
		return
	}
	id, err := addCategory(r.Context(), engine.NewCategory{Parent: body.Parent, Name: body.Name, Description: body.Description, Tags: body.Tags, Feeds: body.Feeds})
	if err != nil {
		writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]int64{"id": id})
}

// putCategory changes the fields its body names. There is no pos: siblings are
// alphabetical, so a pos member (any member the body does not name) is
// refused with a 400 that changes nothing (D139): the decoder ignores
// unknown members unless asked to reject them.
func putCategory(w http.ResponseWriter, r *http.Request) {
	id, ok := categoryID(w, r)
	if !ok {
		return
	}
	var body struct {
		Name        *string `json:"name"`
		Description *string `json:"description"`
		// Tags and Feeds: absent leaves a list alone, present replaces it
		// (D137).
		Tags  *[]string `json:"tags"`
		Feeds *[]int64  `json:"feeds"`
		// Closed: absent leaves the branch as it is, present opens or
		// closes it (D141).
		Closed *bool `json:"closed"`
	}
	if !decodeJSON(w, r, &body, json.RejectUnknownMembers(true)) {
		return
	}
	if err := updateCategory(r.Context(), id, engine.CategoryPatch{Name: body.Name, Description: body.Description, Tags: body.Tags, Feeds: body.Feeds, Closed: body.Closed}); err != nil {
		writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// putTreeSources sets the tree's own sources (D138): absent leaves a
// list alone, present replaces it, as the branch route's do.
func putTreeSources(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Tags  *[]string `json:"tags"`
		Feeds *[]int64  `json:"feeds"`
	}
	if !decodeJSON(w, r, &body) {
		return
	}
	if err := setTreeSources(r.Context(), body.Tags, body.Feeds); err != nil {
		writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func deleteCategory(w http.ResponseWriter, r *http.Request) {
	id, ok := categoryID(w, r)
	if !ok {
		return
	}
	// removeCategory runs its own budgeted sessions, so none is open around
	// it, as for the feed DELETE; a started deletion finishes even if the
	// client goes away (D50).
	hits, err := removeCategory(context.WithoutCancel(r.Context()), id)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, struct {
		Status string `json:"status"`
		Hits   int    `json:"hits"`
	}{"deleted", hits})
}

// sortStatusView is the overview's sorting block: whether this process
// sorts, with its health since it started, and the store's count of articles
// the model could not sort. Without a sorter everything but unsortable is
// zero.
type sortStatusView struct {
	Enabled      bool   `json:"enabled"`
	Model        string `json:"model"`
	LastOK       int64  `json:"last_ok"`
	LastFailure  int64  `json:"last_failure"`
	LastError    string `json:"last_error"`
	Failures     int    `json:"failures"`
	ConfigError  string `json:"config_error"`
	Unsortable   int64  `json:"unsortable"`
	Calls        int64  `json:"calls"`
	InputTokens  int64  `json:"input_tokens"`
	OutputTokens int64  `json:"output_tokens"`
}

// categoryBlock is the overview's category half, which drr_list_categories
// returns too: the live branches (Categories), No category's counters, the
// sorter's status and the tree's own sources.
type categoryBlock struct {
	cats          []engine.Category
	uncategorized countsWire
	sorting       *sortStatusView
	treeSources   treeSourcesView
}

// readCategoryBlock reads the category block in db's session.
func readCategoryBlock(ctx context.Context, db *DB) (b categoryBlock, err error) {
	if b.cats, err = db.Categories(ctx); err != nil {
		return b, err
	}
	if b.uncategorized.Total, b.uncategorized.Unread, err = db.tx.Uncategorized(ctx); err != nil {
		return b, err
	}
	if b.sorting, err = viewOfSorting(ctx, db); err != nil {
		return b, err
	}
	b.treeSources, err = db.treeSources(ctx)
	return b, err
}

// viewOfSorting reads the process's sorter, when there is one, and the
// store's unsortable count through db.
func viewOfSorting(ctx context.Context, db *DB) (*sortStatusView, error) {
	n, err := db.tx.UnsortableCount(ctx)
	if err != nil {
		return nil, err
	}
	v := &sortStatusView{Unsortable: n}
	if s := procSorter; s != nil {
		st := s.status()
		v.Enabled, v.Model = true, s.cls.model
		v.LastOK, v.LastFailure, v.LastError, v.Failures = st.LastOK, st.LastFailure, st.LastError, st.Failures
		v.ConfigError = st.Config
		v.Calls, v.InputTokens, v.OutputTokens = st.Calls, st.InputTokens, st.OutputTokens
	}
	return v, nil
}
