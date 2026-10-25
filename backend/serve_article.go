package main

import (
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"drr/engine"
)

// getArticle is GET /api/article/{id} (spec §3.5, §4.1): the article's gzip
// member, its bodies row (D74, D77). A malformed id
// is 400 (D57); an id at or below last_id with no row is 410 and any other
// missing id 404, both no-store (D59). The body is read inside the read
// transaction and served unchanged as Content-Encoding: gzip to a client that
// accepts gzip (D58), inflated after the transaction otherwise; either form
// private and immutable (D59) unless its summary is queued, then no-cache
// (D158), with Vary: Accept-Encoding. A reverse proxy's
// encode leaves a response that already carries Content-Encoding alone, so the
// member is never compressed twice.
func getArticle(w http.ResponseWriter, r *http.Request, st *engine.Store, _ url.Values) {
	id, err := engine.ParseID(r.PathValue("id"))
	if err != nil {
		writeErrStatus(w, http.StatusBadRequest, err.Error())
		return
	}
	var (
		body    []byte
		loc     engine.Located
		pending bool
	)
	if err := st.Read(r.Context(), func(tx *engine.Tx) (err error) {
		if body, loc, err = tx.Body(r.Context(), id); err != nil || loc != engine.Found {
			return err
		}
		// Same transaction as the body: a summary landing between two reads
		// cannot leave an immutable answer for a body without it (D158).
		pending, err = tx.SummaryPending(r.Context(), id)
		return err
	}); err != nil {
		readerErr(w, r, err)
		return
	}
	switch loc {
	case engine.Missing:
		writeErrStatus(w, http.StatusNotFound, "not found")
		return
	case engine.Gone:
		writeErrStatus(w, http.StatusGone, "gone")
		return
	}
	gz := acceptsGzip(r.Header.Values("Accept-Encoding"))
	if !gz {
		if body, err = engine.MemberJSON(body); err != nil {
			readerErr(w, r, fmt.Errorf("article %d: %w", id, err))
			return
		}
	}
	h := w.Header()
	h.Set("Content-Type", "application/json")
	h.Set("Content-Length", strconv.Itoa(len(body)))
	h.Set("Vary", "Accept-Encoding")
	if pending {
		h.Set("Cache-Control", "private, no-cache")
	} else {
		h.Set("Cache-Control", "private, max-age=31536000, immutable")
	}
	if gz {
		h.Set("Content-Encoding", "gzip")
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(body)
}

// acceptsGzip is D58 over every Accept-Encoding line: true iff gzip or x-gzip
// is listed with q > 0 — or, with neither listed, "*" is — and neither is
// refused with q=0. No header gets identity (RFC 9110 lets the server choose
// it; it keeps curl readable, and browsers always send the header). A weight
// that does not parse as a number in [0, 1] refuses its coding.
func acceptsGzip(lines []string) bool {
	listed, refused, star := false, false, false
	for _, line := range lines {
		for part := range strings.SplitSeq(line, ",") {
			coding, params, _ := strings.Cut(part, ";")
			q := 1.0
			for p := range strings.SplitSeq(params, ";") {
				if k, v, ok := strings.Cut(p, "="); ok && strings.EqualFold(strings.TrimSpace(k), "q") {
					f, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
					if err != nil || f < 0 || f > 1 {
						f = 0
					}
					q = f
				}
			}
			switch strings.ToLower(strings.TrimSpace(coding)) {
			case "gzip", "x-gzip":
				listed, refused = listed || q > 0, refused || q == 0
			case "*":
				star = star || q > 0
			}
		}
	}
	return !refused && (listed || star)
}
