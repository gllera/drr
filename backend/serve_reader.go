package main

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"

	"drr/engine"
)

// The reader routes (spec §4.1–§4.4, step-3 design §4): the six /api/ routes
// the reader speaks. They call the engine directly on the process's store
// (openStore): none of them needs a store session (db.go), and none can zero
// an asset reference, so none needs D47's sweep.

// registerReader adds the reader routes to the API mux. GET /api/state takes
// no i (spec §4.4); every other reader route runs behind reader's instance
// check.
func registerReader(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/state", getState)
	mux.Handle("GET /api/article/{id}", reader(getArticle))
	mux.Handle("GET /api/list", reader(getList))
	mux.Handle("POST /api/read", reader(postRead))
	mux.Handle("POST /api/read/lane", reader(postReadLane))
	mux.Handle("POST /api/saved", reader(postSaved))
}

// readerHandler is a reader route past the instance check: st is the store
// whose instance the request's i named, q the query reader already parsed.
type readerHandler func(w http.ResponseWriter, r *http.Request, st *engine.Store, q url.Values)

// reader is spec §4.4's instance check, run before anything is read or
// written and before a body is decoded (D57: 412 before 415): a malformed
// query or a missing i answers 400; an i that is not the store's instance,
// byte for byte, answers 412 {"error":"instance"}. Every route behind it is a
// list, a mark or an article, so every answer starts no-store (D59) — its own
// 400/412 and an openStore failure included; an article 200 overwrites it.
func reader(h readerHandler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		q, err := readerQuery(r)
		if err != nil {
			writeErrStatus(w, http.StatusBadRequest, err.Error())
			return
		}
		i, _, err := param(q, "i")
		if err != nil {
			writeErrStatus(w, http.StatusBadRequest, err.Error())
			return
		}
		if i == "" {
			writeErrStatus(w, http.StatusBadRequest, "missing i: the store instance GET /api/state names")
			return
		}
		st, err := openStore(r.Context())
		if err != nil {
			readerErr(w, r, err)
			return
		}
		if i != st.Instance() {
			writeErrStatus(w, http.StatusPreconditionFailed, "instance")
			return
		}
		h(w, r, st, q)
	})
}

// readerQuery parses the request's query strictly: a malformed pair is a 400,
// where url.URL.Query would drop it silently.
func readerQuery(r *http.Request) (url.Values, error) {
	q, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return nil, fmt.Errorf("malformed query: %w", err)
	}
	return q, nil
}

// param is one query parameter a reader route parses: absent (ok false), or
// present exactly once. A repeated parameter is an error (the caller's 400),
// never a silent first-wins: one request has one spelling (D57, 3b-a).
func param(q url.Values, name string) (v string, ok bool, err error) {
	vs, ok := q[name]
	switch {
	case !ok:
		return "", false, nil
	case len(vs) > 1:
		return "", true, fmt.Errorf("parameter %s given %d times", name, len(vs))
	}
	return vs[0], true, nil
}

// readerErr answers a reader route's failure (D55), in this order:
//  1. the request's own context is done — the client went away (the reader
//     aborts a superseded search on every keystroke): write nothing, log at
//     most at Debug;
//  2. busy (os.ErrExist, which engine.ErrBusy wraps): 409;
//  3. anything else: 500 {error} and an error log.
//
// Validation answers 400 where it is found and never comes here; the search
// deadline's 503 is decided by the caller, after rule 1 and before this,
// because the engine reports a deadline at BEGIN as busy.
func readerErr(w http.ResponseWriter, r *http.Request, err error) {
	if r.Context().Err() != nil {
		slog.Debug("reader request ended by its client", "method", r.Method, "path", r.URL.Path, "error", err)
		return
	}
	if errors.Is(err, os.ErrExist) {
		writeErrStatus(w, http.StatusConflict, msgLockContention)
		return
	}
	slog.Error("reader request failed", "method", r.Method, "path", r.URL.Path, "error", err)
	writeErrStatus(w, http.StatusInternalServerError, err.Error())
}

// getState is GET /api/state (spec §4.1): the settings first, and a 304 when
// If-None-Match matches the ETag they make, without reading the rest;
// otherwise the whole state, from the same transaction as its ETag. The
// process's part of the state (procState) is read once, before both, and
// the ETag and the body are made from that one value.
func getState(w http.ResponseWriter, r *http.Request) {
	st, err := openStore(r.Context())
	if err != nil {
		readerErr(w, r, err)
		return
	}
	var (
		proc  = currentProcState()
		etag  string
		fresh bool
		state engine.State
	)
	err = st.Read(r.Context(), func(tx *engine.Tx) error {
		s, err := tx.Settings(r.Context())
		if err != nil {
			return err
		}
		etag = stateETag(s, proc)
		if fresh = etagMatch(strings.Join(r.Header.Values("If-None-Match"), ","), etag); fresh {
			return nil
		}
		state, err = tx.State(r.Context())
		return err
	})
	if err != nil {
		readerErr(w, r, err)
		return
	}
	w.Header().Set("ETag", etag)
	w.Header().Set("Cache-Control", "no-cache")
	if fresh {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	writeJSON(w, http.StatusOK, stateWireOf(state, proc))
}

// stateETag is spec §4.1's `"<instance>.<gen>.<rgen>.<fetched_at>"` followed
// by the process's part, p.etagPart() (today `.<0|1>` for csort; D136, ruling
// R30): it moves on every state-visible change because every such writer
// bumps gen (D43, D44) or rgen (D52), or moves fetched_at, and the process's
// part of the body changes only with the process, which a restart that adds
// or removes the key file does over the same store. The reader treats the tag
// as opaque.
func stateETag(s engine.Settings, p procState) string {
	return `"` + s.Instance + "." + strconv.FormatInt(s.Gen, 10) + "." + strconv.FormatInt(s.RGen, 10) + "." +
		strconv.FormatInt(s.FetchedAt, 10) + p.etagPart() + `"`
}

// procState is the part of GET /api/state's body that belongs to this
// process rather than to its store: no store counter moves when it changes,
// so the ETag carries it as parts of its own (ruling R30). getState reads it
// once and makes both the ETag (etagPart) and the body (stateWireOf) from that
// value, so a field added here must reach both, which
// TestProcStateReachesTheETagAndTheBody checks field by field.
type procState struct {
	Sorting bool // csort: this process sorts (sortingEnabled, D136)
}

// currentProcState is this process's procState, read from what serve
// installed at startup (procSorter).
func currentProcState() procState { return procState{Sorting: sortingEnabled()} }

// etagPart is the ETag's process part: `.<0|1>` for Sorting, R30's spelling.
func (p procState) etagPart() string {
	if p.Sorting {
		return ".1"
	}
	return ".0"
}

// etagMatch is If-None-Match's weak comparison (RFC 9110 §13.1.2, D60): "*"
// matches, and so does any listed entity-tag whose opaque part equals etag's
// once a W/ prefix is dropped from either. A proxy that weakens the tag when
// it compresses the response therefore still earns 304s. A malformed list
// matches nothing past the point where it stops parsing.
func etagMatch(header, etag string) bool {
	etag = strings.TrimPrefix(etag, "W/")
	for {
		header = strings.TrimLeft(header, " \t,")
		switch {
		case header == "":
			return false
		case header[0] == '*':
			return true
		}
		header = strings.TrimPrefix(header, "W/")
		if header == "" || header[0] != '"' {
			return false
		}
		end := strings.IndexByte(header[1:], '"')
		if end < 0 {
			return false
		}
		if header[:end+2] == etag {
			return true
		}
		header = header[end+2:]
	}
}

// sortingEnabled reports whether this process runs a category sorter: the
// state's csort, which tells the reader whether new articles get sorted
// (D136). Only a serve with --categorize-key-file has one.
func sortingEnabled() bool { return procSorter != nil }
