package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"mime"
	"net/http"
	"slices"
	"strings"
)

// previewArticle is the JSON shape POST /api/preview returns (decoupled from
// the internal Item type).
type previewArticle struct {
	Title     string `json:"title"`
	Link      string `json:"link"`
	Published int64  `json:"published"`
	Content   string `json:"content"`
}

// probeRequest is the body of POST /api/preview and POST /api/resolve: the URL
// plus the feed-level overrides the probe simulates (resolve runs no pipe, so
// it ignores Pipe). A JSON body, never a query string, because both run the
// ingest command they are handed — and preview its pipe — so nothing a bare
// URL can make a browser request (an image, a link) may reach them.
type probeRequest struct {
	URL     string   `json:"url"`
	Recipe  string   `json:"recipe"`
	Ingest  string   `json:"ingest"`
	Pipe    []string `json:"pipe"`
	Secrets []string `json:"secrets"`
}

func handlePreview(w http.ResponseWriter, r *http.Request) {
	var req probeRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	if req.URL == "" {
		writeErr(w, r, fmt.Errorf("url is required"))
		return
	}
	page, err := previewPageOf(r.Context(), req.Recipe, req.Pipe, req.Ingest, req.Secrets, req.URL, false, 0)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	out := make([]previewArticle, 0, len(page.Items))
	for _, i := range page.Items {
		out = append(out, previewArticle{Title: i.Title, Link: i.Link, Published: i.Published, Content: i.Content})
	}
	writeJSON(w, http.StatusOK, out)
}

// handleResolve probes a URL through a recipe's ingest without touching the
// store: POST /api/resolve {url, recipe?, ingest?, secrets?} → {url, title?,
// items} (resolveProbe). The add-feed dialog calls it to read the wire's own
// label before the operator commits.
func handleResolve(w http.ResponseWriter, r *http.Request) {
	var req probeRequest
	if !decodeJSON(w, r, &req) {
		return
	}
	out, err := resolveProbe(r.Context(), req.Recipe, req.Ingest, req.Secrets, req.URL)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// handleDedup sets the store-wide default dedup horizon (settings "dd",
// DB.SetDedupDays), backing the Tools-tab control — the GUI twin of
// `drr store dedup --days N`. Days in [0, 36500]; 0 resets to the built-in default.
// The store default has no off switch — a per-feed -1 disables the pool. Echoes
// the *effective* default so the UI re-displays the built-in after a 0 reset.
func handleDedup(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Days int `json:"days"`
	}
	if !decodeJSON(w, r, &body) {
		return
	}
	if err := validateStoreDedupDays(body.Days); err != nil {
		writeErr(w, r, err)
		return
	}
	err := withDBCtx(r.Context(), true, func(ctx context.Context, db *DB) error {
		return db.SetDedupDays(ctx, body.Days)
	})
	if err != nil {
		writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]int{"dedup_days": effectiveStoreDedup(body.Days)})
}

// handleExport serves the feed list as OPML (default, the interop format) or —
// with ?format=json — the LOSSLESS whole-configuration document `drr store export`
// writes: OPML's leaf carries only title+url, so it is a backup that silently
// restores the wrong processing config.
func handleExport(w http.ResponseWriter, r *http.Request) {
	asJSON := r.URL.Query().Get("format") == "json"
	var data []byte
	err := withDBCtx(r.Context(), false, func(ctx context.Context, db *DB) error {
		var e error
		if asJSON {
			data, e = configDocBytes(ctx, db)
			return e
		}
		feeds, e := db.Feeds(ctx)
		if e != nil {
			return e
		}
		data, e = opmlBytes(slices.Collect(maps.Values(feeds)))
		return e
	})
	if err != nil {
		writeErr(w, r, err)
		return
	}
	if asJSON {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("Content-Disposition", `attachment; filename="drr-config.json"`)
	} else {
		w.Header().Set("Content-Type", "text/x-opml; charset=utf-8")
		w.Header().Set("Content-Disposition", `attachment; filename="drr-feeds.opml"`)
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

// storeCheckResult is POST /api/store/check's answer (D25): the shape of srr's
// /api/inspect, which Settings › Store & data reads.
type storeCheckResult struct {
	Report string `json:"report"`
	OK     bool   `json:"ok"`
	Error  string `json:"error"`
}

// handleStoreCheck runs `drr store check` in-process: the check only, never
// the repair, which stays an operator action (`drr store check --repair`).
// It always answers 200: a failed check, or one that could not run, is a
// result, carried in ok and error.
func handleStoreCheck(w http.ResponseWriter, r *http.Request) {
	var res storeCheckResult
	rep, err := storeCheck(r.Context(), false)
	if rep != nil {
		var b strings.Builder
		_, _ = rep.WriteTo(&b)
		res.Report = strings.TrimRight(b.String(), "\n")
	}
	if err == nil {
		err = checkFailure(rep)
	}
	res.OK = err == nil
	if err != nil {
		res.Error = err.Error()
	}
	writeJSON(w, http.StatusOK, res)
}

// handleImport imports every feed in the uploaded OPML body (like `drr feed import -a`).
// Optional query params: tag (override OPML group tags), recipe (stamp all),
// dry_run=1 (preview only). Subscribe-time discovery resolves homepage URLs.
// The webui only calls the dry run — its review sheet commits the operator's
// selection via POST /api/feeds/apply — but the commit path stays for direct
// API users wanting the one-shot import-all behavior.
//
// The body must be labelled XML, as the reader labels it: an unlabelled or
// text/plain body is what a page of another origin can send with no CORS
// preflight (D227), so it is a 415, and a body over the cap
// is a 413, as decodeJSON answers.
func handleImport(w http.ResponseWriter, r *http.Request) {
	if mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || (mt != "application/xml" && mt != "text/xml") {
		writeErrStatus(w, http.StatusUnsupportedMediaType, "request body must be Content-Type: application/xml or text/xml")
		return
	}
	q := r.URL.Query()
	dryRun := q.Get("dry_run") == "1"
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxRequestBody))
	if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
		writeErrStatus(w, http.StatusRequestEntityTooLarge, fmt.Sprintf("request body over %d MiB", maxRequestBody>>20))
		return
	}
	if err != nil {
		writeErr(w, r, err)
		return
	}
	nodes, err := ParseOPMLBytes(body)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	iw := &importWalker{w: io.Discard, seen: map[string]bool{}, tagOverride: q.Has("tag")}
	newFeeds, err := iw.walk(nodes, "", "", nil, true)
	if err != nil {
		writeErr(w, r, err)
		return
	}

	var tag, recipe *string
	if q.Has("tag") {
		v := q.Get("tag")
		tag = &v
	}
	if q.Has("recipe") {
		v := q.Get("recipe")
		recipe = &v
	}
	kept, failed, err := resolveImportBatch(r.Context(), newFeeds, recipe, tag)
	if err != nil {
		writeErr(w, r, err)
		return
	}
	if failed == nil {
		failed = []importFailure{} // serialize as [] (the UI reads .skipped.length)
	}

	if dryRun {
		previews := make([]feedView, 0, len(kept))
		for _, c := range kept {
			previews = append(previews, feedView{Title: c.Title, URL: c.URL, Tag: c.Tag, Recipe: c.Recipe})
		}
		writeJSON(w, http.StatusOK, map[string]any{"feeds": previews, "skipped": failed})
		return
	}

	err = withDBCtx(r.Context(), true, func(ctx context.Context, db *DB) error {
		return commitImportedFeeds(ctx, db, kept)
	})
	if err != nil {
		writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"imported": len(kept), "skipped": failed})
}
