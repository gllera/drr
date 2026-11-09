package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"sync/atomic"
	"time"

	"drr/engine"
)

// maxQueryBytes caps a search's q (D57).
const maxQueryBytes = 1024

// searchDeadline is one search's deadline on its request's context (spec
// §4.3: 2 s), in nanoseconds; a test shortens it (setSearchDeadlineForTest).
var searchDeadline = func() *atomic.Int64 {
	var d atomic.Int64
	d.Store(int64(2 * time.Second))
	return &d
}()

// getList is GET /api/list (spec §4.1–§4.3): an ordered lane's page, the
// saved lane or a search, by the lane token. Every answer is no-store (D59).
func getList(w http.ResponseWriter, r *http.Request, st *engine.Store, q url.Values) {
	tok, ok, err := param(q, "lane")
	if err == nil && !ok {
		err = errors.New("missing lane")
	}
	var lane engine.Lane
	if err == nil {
		lane, err = engine.ParseLane(tok)
	}
	if err != nil {
		writeErrStatus(w, http.StatusBadRequest, err.Error())
		return
	}
	switch {
	case lane.Ordered():
		listOrdered(w, r, st, q, lane)
	case lane.Kind == engine.LaneSaved:
		listSaved(w, r, st, q)
	default:
		listSearch(w, r, st, q)
	}
}

// listOrdered answers an ordered lane: at= with at and newer_unread, before=
// with neither, after= with newer_unread (D56).
func listOrdered(w http.ResponseWriter, r *http.Request, st *engine.Store, q url.Values, lane engine.Lane) {
	pq, err := parsePageQuery(q, lane)
	if err != nil {
		writeErrStatus(w, http.StatusBadRequest, err.Error())
		return
	}
	var page engine.Page
	if err := st.Read(r.Context(), func(tx *engine.Tx) (err error) { page, err = tx.ListPage(r.Context(), pq); return err }); err != nil {
		readerErr(w, r, err)
		return
	}
	if pq.Cursor.Kind == engine.CursorAt {
		writeJSON(w, http.StatusOK, listAtWireOf(page))
		return
	}
	writeJSON(w, http.StatusOK, listPageWireOf(page, pq.Cursor.Kind == engine.CursorAfter))
}

// parsePageQuery is D57's grammar for an ordered lane: unread 0 or 1 (absent:
// 0); tier 0..3 in canonical decimal (absent or 0: no threshold,
// D189); limit 1..MaxPageLimit in canonical decimal (absent:
// MaxPageLimit); exactly one of at (newest, oldest, first_unread or an id),
// before and after, every id canonical decimal in [0, MaxCursorID].
func parsePageQuery(q url.Values, lane engine.Lane) (engine.PageQuery, error) {
	pq := engine.PageQuery{Lane: lane, Limit: engine.MaxPageLimit}
	switch u, ok, err := param(q, "unread"); {
	case err != nil:
		return pq, err
	case !ok || u == "0":
	case u == "1":
		pq.Unread = true
	default:
		return pq, fmt.Errorf("unread must be 0 or 1, not %q", u)
	}
	if v, ok, err := param(q, "tier"); err != nil {
		return pq, err
	} else if ok {
		if pq.MinTier, err = parseTier(v); err != nil {
			return pq, err
		}
	}
	if l, ok, err := param(q, "limit"); err != nil {
		return pq, err
	} else if ok {
		n, err := engine.ParseID(l)
		if err != nil || n < 1 || n > engine.MaxPageLimit {
			return pq, fmt.Errorf("limit must be 1 to %d in plain decimal, not %q", engine.MaxPageLimit, l)
		}
		pq.Limit = int(n)
	}
	cursors := 0
	for _, name := range []string{"at", "before", "after"} {
		v, ok, err := param(q, name)
		if err != nil {
			return pq, err
		}
		if !ok {
			continue
		}
		cursors++
		if pq.Cursor, err = parseCursor(name, v); err != nil {
			return pq, err
		}
	}
	if cursors != 1 {
		return pq, fmt.Errorf("an ordered lane takes exactly one of at, before and after, not %d", cursors)
	}
	return pq, nil
}

// parseTier is GET /api/list's tier=, a threshold 0..TierMust in canonical
// decimal (D189).
func parseTier(v string) (int, error) {
	n, err := engine.ParseID(v)
	if err != nil || n > engine.TierMust {
		return 0, errTier(v)
	}
	return int(n), nil
}

// errTier refuses a tier threshold, of the query or of a lane mark's body, in
// one message (D189).
func errTier(v string) error {
	return fmt.Errorf("tier must be 0 to %d, not %q", engine.TierMust, v)
}

// parseCursor is one cursor parameter's value.
func parseCursor(name, v string) (engine.Cursor, error) {
	if name == "at" {
		switch v {
		case "newest":
			return engine.Cursor{Kind: engine.CursorAt, Anchor: engine.AtNewest}, nil
		case "oldest":
			return engine.Cursor{Kind: engine.CursorAt, Anchor: engine.AtOldest}, nil
		case "first_unread":
			return engine.Cursor{Kind: engine.CursorAt, Anchor: engine.AtFirstUnread}, nil
		}
	}
	id, err := engine.ParseID(v)
	if err != nil {
		return engine.Cursor{}, fmt.Errorf("%s: %w", name, err)
	}
	switch name {
	case "before":
		return engine.Cursor{Kind: engine.CursorBefore, ID: id}, nil
	case "after":
		return engine.Cursor{Kind: engine.CursorAfter, ID: id}, nil
	}
	return engine.Cursor{Kind: engine.CursorAt, Anchor: engine.AtID, ID: id}, nil
}

// listSaved answers the saved lane: the first SavedCap saves in save order.
// A set lane ignores the cursor parameters, unparsed (spec §4.2), but any
// tier is a 400, 0 included: the saved set is never filtered by relevance
// (D189), and a reader that sends one has lost track of its lane.
func listSaved(w http.ResponseWriter, r *http.Request, st *engine.Store, q url.Values) {
	if q.Has("tier") {
		writeErrStatus(w, http.StatusBadRequest, "the saved lane takes no tier")
		return
	}
	var page engine.SetPage
	if err := st.Read(r.Context(), func(tx *engine.Tx) (err error) { page, err = tx.ListSaved(r.Context()); return err }); err != nil {
		readerErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, setLaneWireOf(page))
}

// listSearch answers lane=search (spec §4.3, D88): q builds the FTS5
// expression (400 without a word of SearchMinRunes or more); scope, an
// ordered lane, is applied inside the statement. The cursor grammar is an
// ordered lane's (exactly one of at, before, after; a tier threshold too,
// D189) minus what a search has no use for: unread=1 and
// at=first_unread are 400. The answer is a
// listAtWire for at= and a listPageWire for before=/after=. The search runs under searchDeadline: past
// it, 503 {"error":"timeout"} — decided after D55's client-gone rule and
// before busy, since the engine reports a deadline at BEGIN as busy.
func listSearch(w http.ResponseWriter, r *http.Request, st *engine.Store, q url.Values) {
	text, ok, err := param(q, "q")
	switch {
	case err != nil:
	case !ok:
		err = errors.New("lane=search needs q")
	case len(text) > maxQueryBytes:
		err = fmt.Errorf("q is over %d bytes", maxQueryBytes)
	}
	if err != nil {
		writeErrStatus(w, http.StatusBadRequest, err.Error())
		return
	}
	match, ok := engine.BuildMatch(text)
	if !ok {
		writeErrStatus(w, http.StatusBadRequest, fmt.Sprintf("a search needs a word of %d or more letters", engine.SearchMinRunes))
		return
	}
	scope := engine.Lane{Kind: engine.LaneAll}
	s, ok, err := param(q, "scope")
	if err == nil && ok {
		scope, err = engine.ParseLane(s)
		if err == nil && !scope.Ordered() {
			err = fmt.Errorf("scope must be an ordered lane (all, f:, t:, w:), not %q", s)
		}
	}
	if err != nil {
		writeErrStatus(w, http.StatusBadRequest, err.Error())
		return
	}
	pq, err := parsePageQuery(q, scope)
	switch {
	case err != nil:
	case pq.Unread:
		err = errors.New("a search ignores unread; send unread=0 or none")
	case pq.Cursor.Kind == engine.CursorAt && pq.Cursor.Anchor == engine.AtFirstUnread:
		err = errors.New("a search has no first_unread anchor")
	}
	if err != nil {
		writeErrStatus(w, http.StatusBadRequest, err.Error())
		return
	}
	deadline := time.Duration(searchDeadline.Load())
	sctx, cancel := context.WithTimeout(r.Context(), deadline)
	defer cancel()
	var page engine.Page
	err = st.Read(sctx, func(tx *engine.Tx) (err error) { page, err = tx.SearchPage(sctx, match, pq); return err })
	if err != nil {
		if r.Context().Err() == nil && errors.Is(sctx.Err(), context.DeadlineExceeded) {
			slog.Warn("search ran past its deadline", "deadline", deadline, "scope", scope.String())
			writeErrStatus(w, http.StatusServiceUnavailable, "timeout")
			return
		}
		readerErr(w, r, err)
		return
	}
	if pq.Cursor.Kind == engine.CursorAt {
		writeJSON(w, http.StatusOK, listAtWireOf(page))
		return
	}
	writeJSON(w, http.StatusOK, listPageWireOf(page, pq.Cursor.Kind == engine.CursorAfter))
}
