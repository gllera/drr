package main

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"drr/internal/jsonx"
	"drr/webui"
)

type ServeCmd struct {
	Cycle cycleFlags `embed:"" group:"Fetch-cycle flags:"`
	Net   netFlags   `embed:"" group:"Network flags:"`
	// Categorize turns on the sorting rounds (D136) when it names
	// a key file.
	Categorize categorizeFlags `embed:"" group:"Category sorting flags:"`
	// AI runs the #ai steps of the loop's, the reader's and /mcp's fetches
	// and previews (D140).
	AI      aiFlags      `embed:"" group:"AI transform flags:"`
	Summary summaryFlags `embed:"" group:"Article summary flags:"`
	Digest  digestFlags  `embed:"" group:"Daily digest flags:"`

	Addr     string        `short:"a" default:"127.0.0.1:8089" env:"DRR_SERVE_ADDR" help:"Address to listen on (loopback only by default)."`
	Interval time.Duration `help:"Also run a background fetch loop at this interval (e.g. 30m); 0 disables." default:"0" env:"DRR_SERVE_INTERVAL"`

	// MCPTokenFile turns on /mcp (D91): the MCP tools over HTTP, gated by the
	// bearer token in this file.
	MCPTokenFile string `name:"mcp-token-file" env:"DRR_SERVE_MCP_TOKEN_FILE" type:"path" help:"Serve the MCP tools at /mcp, gated by the bearer token in this file (at least 32 characters, not readable or writable by others). Unset: no /mcp."`

	// feedFilter scopes the background fetch loop to a subset of feeds (same
	// DRR_FETCH_* env/flags as `drr fetch`), copied into the FetchCmd below; its
	// exclusions also bind the reader's management dialogs' fetches (D13).
	feedFilter
}

func (o *ServeCmd) Run() error {
	// The AI engine is built first (D140): a bad key file fails the
	// start before anything opens or listens. serve reports its usage in the
	// overview, not at exit.
	if err := installAIEngines(o.AI, o.Summary, o.Digest); err != nil {
		return err
	}
	procDigestServe = true
	// The exclusions bind every fetch this process runs (D13): the loop, the
	// reader's management dialogs' fetches and anything else that reaches runFetch.
	fetchExclusions = o.excludeFilter
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()

	// The MCP token loads before the store opens (D91): a bad file fails the
	// start before anything is opened or listening.
	var mcpH http.Handler
	if o.MCPTokenFile != "" {
		hash, err := loadMCPToken(o.MCPTokenFile)
		if err != nil {
			return err
		}
		mcpH = mcpHTTPHandler(hash)
	}
	// So does the sorter's key file (D136): with one, a bad file
	// or budget fails the start the same way; without one nothing sorts and
	// nothing else changes.
	var srt *sorter
	if o.Categorize.CategorizeKeyFile != "" {
		var err error
		if srt, err = newSorter(o.Categorize); err != nil {
			return err
		}
	}

	// drr.db opens before anything listens, with migrate rights: serve startup
	// is one of the three moments migrations run (spec §3.4), and a data dir
	// that cannot be opened fails the start rather than the first request.
	// main closes the store when Run returns.
	if err := openStoreMigrate(ctx); err != nil {
		return err
	}
	sweepStoreLeftovers(ctx)

	// No ReadHeaderTimeout (G112, Slowloris). Left as-is rather than "fixed"
	// because the value is not obvious and this server is not the usual shape:
	// it binds 127.0.0.1:8089, its only real client is the reverse proxy
	// (docs/SELF-HOSTING.md) that terminates the public connection and
	// re-originates, and hostGuard already refuses anything whose Host is not
	// loopback. A slow-header attacker
	// therefore needs local access first. Worth revisiting if serve is ever bound
	// to a non-loopback --addr, where the exposure becomes real; whatever value is
	// chosen must bound HEADER reads only, since /api/fetch is a minutes-long SSE
	// stream and OPML import bodies are operator-sized.
	//nolint:gosec // G112: loopback server behind hostGuard; see above
	srv := &http.Server{Addr: o.Addr, Handler: newMuxMCP(webui.FS, mcpH)}
	// Bind before anything starts or is announced: a taken port fails here,
	// before the fetch loop, and the banner names the address actually bound
	// (the kernel's port for :0).
	ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp", o.Addr)
	if err != nil {
		return err
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		<-ctx.Done()
		sctx, c := context.WithTimeout(context.Background(), 5*time.Second)
		defer c()
		_ = srv.Shutdown(sctx)
	}()

	// The reader's Fetch now and Fetch all and drr_fetch run their cycles
	// under this signal context too (D104): at shutdown the one in flight
	// gets the loop's grace, and Run waits for it below.
	fetchCycles.setStop(ctx)

	// The sorting rounds (D136, the categories design §5.2): one
	// at startup, then one after every fetch cycle this process runs, on a
	// goroutine of their own under the signal context, which cancels the
	// round in flight; Run waits for it below, before main closes the store.
	var sorting sync.WaitGroup
	if srt != nil {
		procSorter = srt
		sorting.Go(func() { srt.run(ctx) })
		kickSorter()
	}

	// The summary batcher (D158): in every serve, key or not, on a
	// goroutine of its own under the signal context. It prunes the summary
	// queue always, receives open batches with a usable engine and sends
	// in batch mode. Run waits for it on every return from here, before main
	// closes the store, a failed Serve's included: the deferred wait cancels
	// the signal context first, since nothing else would on that path.
	batcher := newSummaryBatcher(procSummary, procSummaryCfg)
	procSummaryBatcher = batcher
	var batching sync.WaitGroup
	batching.Go(func() { batcher.run(ctx) })
	defer func() {
		cancel()
		batching.Wait()
	}()

	// The flight recorder's writer (D176): procTraces is assigned
	// before the first cycle, cleared after the loop and the on-demand cycles
	// have drained (below, on the normal path only: an error return never
	// waits for the loop, so no deferred reset), and never touched while
	// cycles run, since every fetch worker reads it unlocked. The writer runs
	// on its own context, ended only after that, so the last captures reach
	// it; it drops what is still queued past a short deadline and never waits
	// on a reference fetch. An open error leaves procTraces nil, serve running.
	wctx, wcancel := context.WithCancel(context.WithoutCancel(ctx))
	var tracing sync.WaitGroup
	defer func() {
		wcancel()
		tracing.Wait()
	}()
	if sink := startTraceWriter(ctx, wctx, globals.Store, &tracing); sink != nil {
		procTraces = sink
	}

	// Optional background fetch loop: when --interval is set, serve runs the same
	// all-feeds cycle as `drr fetch --interval`, in-process, sharing the
	// server's signal context so one Ctrl-C/SIGTERM stops both. One cycle runs
	// at a time (fetchCycles): the loop and the on-demand cycles wait for each
	// other. A cycle holds the store's write lock only for its short write
	// sessions, one per feed and one at its end (D75); a GUI mutation that
	// cannot take it within the busy timeout gets a 409 (msgLockContention) —
	// the same contract as a separate fetch process.
	what := "reader and API"
	if mcpH != nil {
		what = "reader, API and MCP at /mcp"
	}
	if srt != nil {
		what += ", sorting categories with " + o.Categorize.CategorizeModel
	}
	var loop sync.WaitGroup
	if o.Interval > 0 {
		client := newFetchClient(globals.Workers)
		loop.Go(func() {
			defer client.CloseIdleConnections()
			(&FetchCmd{Interval: o.Interval, feedFilter: o.feedFilter, record: true, holds: procHolds}).fetchLoop(ctx, client) //nolint:errcheck // always nil when Interval > 0
		})
		fmt.Printf("drr at http://%s  (%s; store: %s, fetching every %s)\n", ln.Addr(), what, globals.Store, o.Interval)
	} else {
		fmt.Printf("drr at http://%s  (%s; store: %s)\n", ln.Addr(), what, globals.Store)
	}

	if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	<-done
	loop.Wait()
	// An on-demand cycle may outlive its request (Shutdown gives the stream
	// 5 s) and main closes the store once Run returns: wait for the cycle,
	// which its grace bounds (D104).
	fetchCycles.drain()
	procTraces = nil
	sorting.Wait()
	return nil // the batcher's wait is deferred above
}

// newMuxMCP wires drr serve's route families behind the loopback-Host guard
// (spec §2.6): /api/* (fetch()-only, the API header set), the data dir's
// /assets/* (GET/HEAD only, the asset header set), the embedded reader shell
// at "/" (GET/HEAD only, per-file headers) and, when mcpH is not nil, /mcp
// served by mcpH (D91); a nil mcpH leaves no /mcp route. /mcp sits inside
// hostGuard but not fetchOnly: an MCP client is no reader page, and Node's
// fetch sends browser fetch metadata. MCP is otherwise stdio (`drr mcp`).
func newMuxMCP(shell fs.FS, mcpH http.Handler) http.Handler {
	api := http.NewServeMux()
	registerAPI(api)
	root := http.NewServeMux()
	// "/api/" (any method) hands the request to the API mux, whose method
	// patterns answer 405 for a wrong method; the methodless "/" is the shell,
	// which answers 405 itself. A "GET /" catch-all would instead win GET
	// /api/preview and answer it 200 (decision D15). Every API request is a
	// remote caller's, which may not introduce a shell command (D114).
	root.Handle("/api/", apiHeaders(fetchOnly(remoteCallers(api))))
	if mcpH != nil {
		root.Handle("/mcp", mcpH)
	}
	root.Handle("/assets/", assetHandler())
	root.Handle("/", shellHandler(shell))
	return hostGuard(root)
}

// webUICSP is the strict policy sent on every API response as defense in
// depth (admin.html, its first home, is gone: design §4). Go is its source of
// truth.
const webUICSP = "default-src 'self'; img-src * data: blob:; media-src * data: blob:; " +
	"style-src 'self'; script-src 'self'; object-src 'none'; frame-src 'self'; " +
	"base-uri 'none'; form-action 'none'; frame-ancestors 'none'"

// setAPIHeaders stamps the static API header set (SEC3): the strict webUICSP
// as defense in depth (an API response is JSON/SSE/text, never a document
// meant to run), nosniff, no-referrer, and X-Frame-Options as the legacy twin
// of frame-ancestors 'none'.
func setAPIHeaders(h http.Header) {
	h.Set("Content-Security-Policy", webUICSP)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Frame-Options", "DENY")
}

// apiHeaders stamps setAPIHeaders on every /api/* response.
func apiHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		setAPIHeaders(w.Header())
		next.ServeHTTP(w, r)
	})
}

// forbid answers a guard refusal: text/plain (spec §4.4) with the API header set.
func forbid(w http.ResponseWriter, msg string) {
	setAPIHeaders(w.Header())
	http.Error(w, msg, http.StatusForbidden)
}

// hostGuard rejects requests whose Host (or cross-origin Origin) is not a
// loopback address — anti-CSRF/DNS-rebinding hardening. It wraps EVERY route:
// the API, the shell and /assets/*.
// A GUI fronted by a Host-rewriting reverse proxy that rewrites Host to the
// loopback address (docs/SELF-HOSTING.md) passes the Host check but its
// browser mutations carry the outer, non-loopback Origin; those are allowed
// only when the browser-set (unforgeable) fetch metadata asserts the request
// initiator shares that outer origin. The Host check stays unconditional: a
// DNS-rebinding page is same-origin to the browser but cannot present a
// loopback Host. Neither check can tell the reader's own calls from a
// request markup made the browser send on the same origin (an <img src>, a
// form post); fetchOnly refuses those on /api/* by their fetch metadata.
//
// The Origin rule takes a loopback Origin on any port (srr's guard, kept for
// a browser without fetch metadata on `make dev-fe`'s Parcel page), so a page
// on another loopback port passes it. A write is therefore also refused when
// the browser labels it another site's (D227): another port
// of localhost is same-site, any other host cross-site, where the reader's own
// calls, the dev proxy's included, are same-origin. A client that is no
// browser (curl, an MCP client, the tests) sends no Sec-Fetch-Site; a GET or
// HEAD has no side effect (spec §2.6 item 3).
func hostGuard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !loopbackHost(r.Host) {
			forbid(w, "forbidden: non-loopback Host")
			return
		}
		if site := r.Header.Get("Sec-Fetch-Site"); (site == "cross-site" || site == "same-site") &&
			r.Method != http.MethodGet && r.Method != http.MethodHead {
			forbid(w, "forbidden: a write from another site's page")
			return
		}
		if origin := r.Header.Get("Origin"); origin != "" && r.Header.Get("Sec-Fetch-Site") != "same-origin" {
			u, err := url.Parse(origin)
			if err != nil || !loopbackHost(u.Host) {
				forbid(w, "forbidden: cross-origin request")
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

// fetchOnly refuses /api/* requests a browser made on behalf of markup (spec
// §2.6 item 1): see fetchDestAllowed. The shell and /assets/* are exempt —
// the browser legitimately loads them as documents, scripts and images.
func fetchOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !fetchDestAllowed(r) {
			forbid(w, "forbidden: not a fetch() request")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// fetchDestAllowed reads the browser-set (unforgeable) Sec-Fetch-Dest. The
// reader and its management dialogs reach the API only through fetch(), whose
// destination is "empty"; any other destination means the browser is loading
// the response AS something — an image, a script, a frame, a document — on
// behalf of markup, and a feed article's markup is exactly what shares this
// origin. "empty" alone does not prove fetch(): markup's <a ping> (a POST, on
// a click) and <link rel=prefetch> carry it too, but in mode "no-cors", where
// fetch() — the reader's keepalive PUT included — runs in "cors" (or
// "same-origin" if asked), so Sec-Fetch-Mode must say one of those.
// The one navigation the API serves is the reader's Export download (a GET of
// /api/export, query and all). A request with no fetch metadata at all —
// curl, MCP, a browser predating it — is not a browser loading markup we can
// identify, so it keeps meeting only the checks above.
func fetchDestAllowed(r *http.Request) bool {
	dest, sent := r.Header["Sec-Fetch-Dest"]
	if !sent {
		return true
	}
	switch strings.Join(dest, ",") {
	case "empty":
		mode, sent := r.Header["Sec-Fetch-Mode"]
		m := strings.Join(mode, ",")
		return !sent || m == "cors" || m == "same-origin"
	case "document":
		return (r.Method == http.MethodGet || r.Method == http.MethodHead) && r.URL.Path == "/api/export"
	}
	return false
}

func loopbackHost(host string) bool {
	h := host
	if hh, _, err := net.SplitHostPort(host); err == nil {
		h = hh
	}
	h = strings.TrimSuffix(strings.TrimPrefix(h, "["), "]")
	return h == "localhost" || h == "127.0.0.1" || h == "::1"
}

// --- shared JSON/HTTP helpers ----------------------------------------------

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = jsonx.Encode(w, v)
}

// writeErrStatus is the JSON error envelope, stated once. writeErr classifies
// an error into a status and comes here; code that already KNOWS its status
// (the decodeJSON helper, whose 415 for a body not labelled JSON is no error
// writeErr could classify) calls it directly instead of respelling the shape.
func writeErrStatus(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

// mutateStore is the shape every plain mutating endpoint has: run fn in a
// LOCKED store scope on the request's context, answer the classified error, or
// answer {"status": …}. The handlers that return a projection of what they
// wrote (the feed save) keep their own tail; these are the ones whose entire
// body was the ladder.
func mutateStore(w http.ResponseWriter, r *http.Request, status string, fn func(context.Context, *DB) error) {
	if err := withDBCtx(r.Context(), true, fn); err != nil {
		writeErr(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": status})
}

// msgLockContention is the operator-facing message when a mutating request can't
// acquire the store lock. Shared with the SSE fetch handler, which can't go
// through writeErr after its 200 headers are sent.
const msgLockContention = "store is locked by another drr process — the fetch loop may be running; try again"

// writeErr maps a handler error to a status: lock contention → 409,
// "not found" → 404, everything else → 400. The message is always echoed; the
// 400 default is also logged with the request's method and path (D113), so a
// store-IO failure that surfaces as a validation-shaped 400 leaves a trace.
func writeErr(w http.ResponseWriter, r *http.Request, err error) {
	status, msg := errStatus(r, err)
	writeErrStatus(w, status, msg)
}

// errStatus is writeErr's mapping, the status and the message, logging the
// 400 default: a route whose error body carries more than the message (the
// configuration apply's deleted labels) classifies through it as well.
func errStatus(r *http.Request, err error) (int, string) {
	if errors.Is(err, os.ErrExist) {
		return http.StatusConflict, msgLockContention
	}
	// 404 is decided STRUCTURALLY: the true not-found producers (FeedByID) wrap
	// the stdlib fs.ErrNotExist sentinel, so classification no longer depends on
	// error wording — a validation message that happens to contain "not found"
	// can't silently become a 404, and a renamed message can't stop being one.
	if errors.Is(err, fs.ErrNotExist) {
		return http.StatusNotFound, err.Error()
	}
	// Default 400: handler errors here are overwhelmingly validation rejections
	// (bad recipe/url/format, dangling refs) which downstream tests assert as 400.
	// The rarer store-IO/open failure also surfaces as 400 but always carries its
	// message in the body; validation and infra errors aren't distinguishable at
	// this shared helper, so every one is logged.
	slog.Error("admin api error", "method", r.Method, "path", r.URL.Path, "err", err)
	return http.StatusBadRequest, err.Error()
}

// maxRequestBody caps every management-API request body but the configuration
// editor's, whose routes read less (maxEditBody). The GUI is loopback/
// forward-auth-gated, but an unbounded io.ReadAll / json.Decode still lets a single
// large body balloon memory — 8 MiB is far above any real feed-config or OPML
// payload.
const maxRequestBody = 8 << 20

// decodeJSON decodes a JSON request body into v. It writes the rejection
// itself and reports false when the handler must stop: 415 unless the body is
// labelled application/json (parameters such as charset ride along), 413 when
// it is over maxRequestBody, 400 when it is not exactly one JSON value
// (whitespace may follow it). A member v has no field for is ignored, unless
// the route passes json.RejectUnknownMembers(true), as putCategory does so an
// old reader's `pos` is a 400 (D139). The label is
// the point: an HTML form can submit only text/plain, urlencoded or multipart
// bodies, and a text/plain one can be made to parse as JSON, so a route that
// decoded whatever arrived could be driven by a form. Every route that takes a
// JSON body goes through here or through decodeJSONUpTo.
func decodeJSON(w http.ResponseWriter, r *http.Request, v any, opts ...json.Options) bool {
	return decodeJSONUpTo(w, r, v, maxRequestBody, fmt.Sprintf("request body over %d MiB", maxRequestBody>>20), opts...)
}

// decodeJSONUpTo is decodeJSON with the body capped at limit bytes instead of
// maxRequestBody: 413 over it, answering tooLarge, which names the limit the
// caller can act on.
func decodeJSONUpTo(w http.ResponseWriter, r *http.Request, v any, limit int64, tooLarge string, opts ...json.Options) bool {
	if mt, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || mt != "application/json" {
		writeErrStatus(w, http.StatusUnsupportedMediaType, "request body must be Content-Type: application/json")
		return false
	}
	// Unmarshal, not a streaming decoder, which stops at the end of the first
	// value, so a second value or garbage after it would be dropped and the
	// first acted on, where Unmarshal refuses it — as `drr feed apply` does.
	// encoding/json/v2's own, not jsonx's lenient read (D95): it refuses a
	// member named twice, where v1 kept the last, and invalid UTF-8, which v1
	// turned into U+FFFD, anywhere in the body; and it matches a member's
	// name to its field exactly. Responses keep v1's bytes through jsonx
	// (D96), which the read API's vectors pin.
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
	if err == nil {
		err = json.Unmarshal(body, v, opts...)
	}
	if err != nil {
		// The cap answers 413, naming the cause (D55); every other failure is
		// a malformed body: 400 through writeErr.
		if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
			writeErrStatus(w, http.StatusRequestEntityTooLarge, tooLarge)
			return false
		}
		writeErr(w, r, fmt.Errorf("decode request body: %w", err))
		return false
	}
	return true
}

func pathID(r *http.Request) (int, error) { return parseFeedID(r.PathValue("id")) }

// parseFeedID parses a feed id from a route path or query value.
func parseFeedID(s string) (int, error) {
	id, err := strconv.Atoi(s)
	if err != nil {
		return 0, fmt.Errorf("invalid feed id %q: %w", s, err)
	}
	return id, nil
}

// registerAPI is grown across phases. Routes are added by their tasks.
func registerAPI(mux *http.ServeMux) {
	registerReader(mux)
	mux.HandleFunc("GET /api/overview", getOverview)
	mux.HandleFunc("POST /api/feeds", createFeed)
	mux.HandleFunc("POST /api/feeds/apply", applyFeedsHandler)
	mux.HandleFunc("PUT /api/feeds/{id}", updateFeed)
	mux.HandleFunc("DELETE /api/feeds/{id}", deleteFeed)
	mux.HandleFunc("PUT /api/recipes/{name}", putRecipe)
	mux.HandleFunc("DELETE /api/recipes/{name}", deleteRecipe)
	mux.HandleFunc("POST /api/categories", postCategory)
	mux.HandleFunc("PUT /api/categories/{id}", putCategory)
	mux.HandleFunc("DELETE /api/categories/{id}", deleteCategory)
	mux.HandleFunc("PUT /api/category-sources", putTreeSources)
	mux.HandleFunc("PUT /api/relevance-profile", putRelevanceProfile)
	mux.HandleFunc("POST /api/preview", handlePreview)
	mux.HandleFunc("POST /api/resolve", handleResolve)
	mux.HandleFunc("PUT /api/dedup", handleDedup)
	mux.HandleFunc("GET /api/export", handleExport)
	mux.HandleFunc("POST /api/import", handleImport)
	mux.HandleFunc("GET /api/config", getConfig)
	mux.HandleFunc("POST /api/config/plan", postConfigPlan)
	mux.HandleFunc("POST /api/config/apply", postConfigApply)
	mux.HandleFunc("POST /api/fetch", handleFetch)
	mux.HandleFunc("POST /api/store/check", handleStoreCheck)
}
