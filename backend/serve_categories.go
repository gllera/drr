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

// categoryID parses the {id} of a branch route and answers the 400 itself
// when it is not an integer, a client's mistake decided before the store is
// touched, so it goes out through writeErrStatus as the reader routes' 400s
// do. A negative id parses: updateCategory and removeCategory refuse it
// (D145, D136), and writeErr logs that 400 (D113) as it does a source
// refusal.
func categoryID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	raw := r.PathValue("id")
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		writeErrStatus(w, http.StatusBadRequest, fmt.Sprintf("invalid category id %q: %v", raw, err))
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
		// Tier is a name (D189); absent or "none" adds no tier.
		Tier *string `json:"tier"`
	}{Parent: engine.TopLevel}
	if !decodeJSON(w, r, &body) {
		return
	}
	tier, err := tierNew(body.Tier)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	id, err := addCategory(r.Context(), engine.NewCategory{Parent: body.Parent, Name: body.Name, Description: body.Description, Tags: body.Tags, Feeds: body.Feeds, Tier: tier})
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
		// Tier: a name, "none" clears, absent or null leaves
		// (D189).
		Tier *string `json:"tier"`
	}
	if !decodeJSON(w, r, &body, json.RejectUnknownMembers(true)) {
		return
	}
	tier, err := tierPatch(body.Tier)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	if err := updateCategory(r.Context(), id, engine.CategoryPatch{Name: body.Name, Description: body.Description, Tags: body.Tags, Feeds: body.Feeds, Closed: body.Closed, Tier: tier}); err != nil {
		writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

// putRelevanceProfile stores the relevance profile (D189): store
// data the dialog edits, not a setting that costs money. The answer is the
// stored text and whether it changed.
func putRelevanceProfile(w http.ResponseWriter, r *http.Request) {
	// Strict (D139): a body without "profile", or with a misspelt member,
	// is refused rather than clearing the profile; "" clears it.
	var body struct {
		Profile *string `json:"profile"`
	}
	if !decodeJSON(w, r, &body, json.RejectUnknownMembers(true)) {
		return
	}
	if body.Profile == nil {
		writeErrStatus(w, http.StatusBadRequest, `"profile" is required: "" clears the profile`)
		return
	}
	stored, changed, err := storeProfile(r.Context(), *body.Profile)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, struct {
		Profile string `json:"profile"`
		Changed bool   `json:"changed"`
	}{stored, changed})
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
	hits, err := removeCategory(context.WithoutCancel(r.Context()), id, nil)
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
	if b.cats, err = db.Tx().Categories(ctx); err != nil {
		return b, err
	}
	u, err := db.tx.UncategorizedRow(ctx)
	if err != nil {
		return b, err
	}
	b.uncategorized = countsWireOf(u)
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
