package main

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"

	"drr/engine"
)

// The mark routes (spec §4.1–§4.2): POST /api/read, POST /api/read/lane and
// POST /api/saved. Each runs behind reader's instance check, decodes its body
// with decodeJSON (415, 413, 400) and writes in one transaction; every answer
// is no-store (D59), and busy is 409 (D7, D55).

// errNoRow refuses a save of an id that has no row. The write function returns
// it so the transaction — and its rgen bump — rolls back before the 404.
var errNoRow = errors.New("no article has this id")

// postRead is POST /api/read: {ids, read}, both required (D57); ids may be
// empty, a no-op that still bumps rgen (D52). Unknown ids are ignored and
// never answer 410 (spec §4.2). The counts cover the feeds and rules of every
// named id that has a row, flipped or not (D64).
func postRead(w http.ResponseWriter, r *http.Request, st *engine.Store, _ url.Values) {
	var req readReq
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.IDs == nil || req.Read == nil {
		writeErrStatus(w, http.StatusBadRequest, "POST /api/read needs ids (an array, possibly empty) and read")
		return
	}
	var res engine.MarkResult
	if err := st.Write(r.Context(), func(tx *engine.Tx) (err error) { res, err = tx.MarkRead(r.Context(), req.IDs, *req.Read); return err }); err != nil {
		readerErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, markWireOf(res))
}

// postReadLane is POST /api/read/lane: {lane, upto} marks read every member
// of an ordered lane with id ≤ upto (spec §4.2; 400 for saved and search). A
// token naming no feed, tag or rule marks nothing and answers 200. The counts
// cover every feed and rule (D64). An optional tier 1..3 marks only the
// members at or above it, what the lane shows under that threshold; absent
// or 0 is none, and anything else a 400 (D189).
func postReadLane(w http.ResponseWriter, r *http.Request, st *engine.Store, _ url.Values) {
	var req laneReadReq
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.Lane == "" || req.Upto == nil {
		writeErrStatus(w, http.StatusBadRequest, "POST /api/read/lane needs lane and upto")
		return
	}
	lane, err := engine.ParseLane(req.Lane)
	if err == nil && !lane.Ordered() {
		err = fmt.Errorf("a lane mark takes an ordered lane (all, f:, t:, w:), not %q", req.Lane)
	}
	if err == nil && (req.Tier < 0 || req.Tier > engine.TierMust) {
		err = errTier(strconv.Itoa(req.Tier))
	}
	if err != nil {
		writeErrStatus(w, http.StatusBadRequest, err.Error())
		return
	}
	var res engine.MarkResult
	if err := st.Write(r.Context(), func(tx *engine.Tx) (err error) {
		res, err = tx.MarkLane(r.Context(), lane, *req.Upto, req.Tier)
		return err
	}); err != nil {
		readerErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, markWireOf(res))
}

// postSaved is POST /api/saved: {id, saved}, both required. Saving an id
// with no row is 404 with nothing written (spec §4.1); saving a saved id
// keeps its place, and unsaving an unsaved or unknown one is a no-op 200
// (spec §4.2).
func postSaved(w http.ResponseWriter, r *http.Request, st *engine.Store, _ url.Values) {
	var req savedReq
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.ID == nil || req.Saved == nil {
		writeErrStatus(w, http.StatusBadRequest, "POST /api/saved needs id and saved")
		return
	}
	var rgen int64
	err := st.Write(r.Context(), func(tx *engine.Tx) error {
		found, g, err := tx.SetSaved(r.Context(), *req.ID, *req.Saved)
		if err != nil {
			return err
		}
		if *req.Saved && !found {
			return errNoRow
		}
		rgen = g
		return nil
	})
	switch {
	case errors.Is(err, errNoRow):
		writeErrStatus(w, http.StatusNotFound, "not found")
	case err != nil:
		readerErr(w, r, err)
	default:
		writeJSON(w, http.StatusOK, savedWire{RGen: rgen})
	}
}
