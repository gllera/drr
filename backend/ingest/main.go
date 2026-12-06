// Package ingest abstracts the I/O+parse step that turns a source URL
// into a slice of mod.RawItems. The built-in fetcher (#feed) registers
// itself at init(); any other name is treated as a shell command per the
// external-fetcher wire protocol (see Fetch).
//
// A FetchFunc owns I/O and parsing only — dedup, watermarking, pipeline
// modules, and storage all stay in the caller (Source.fetch) and operate
// uniformly on the items each fetcher returns.
package ingest

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"

	"drr/internal/jsonx"
	"drr/mod"
)

// Request is what a FetchFunc receives. ETag / LastModified are advisory;
// a FetchFunc that doesn't understand them simply returns Items every
// call and lets the caller's GUID-based dedup handle re-presented items.
// JSON tags double as the external-fetcher stdin wire schema.
type Request struct {
	URL          string `json:"url"`
	ETag         string `json:"etag,omitempty"`
	LastModified string `json:"last_modified,omitempty"`
	MaxSize      int    `json:"max_size"`
	// MaxAssetSize is the size cap in bytes for any single file the fetcher
	// self-hosts via a "#"-marker (from --max-asset-size). The fetcher MUST honor
	// it at download — skip an over-cap file and leave its remote URL — because the
	// caller's upload step trusts whatever the marker points at and no longer
	// re-checks size. Zero means unset (no asset cap).
	MaxAssetSize int `json:"max_asset_size,omitzero"`
	// AssetDir is the fetcher's persistent download cache, one directory shared by
	// every feed this run: the caller creates it (and never deletes the directory;
	// a file an article's marker consumed is removed once the cycle that
	// committed the article has ended (one cycle at a time per process,
	// D104), so a file referenced in a previous run may be gone, D90) and, for
	// an external strategy, the command runs in it (its working directory, set as
	// cmd.Dir below) — a built-in fetcher may read this path and download into it
	// just the same. The fetcher stashes files under a layout it chooses
	// (namespacing as needed, since feeds share the dir) and checks it to skip
	// re-downloading. To self-host a file, the fetcher references it in item
	// content as "#<relative-path>" (e.g. "#/photo.jpg"); the caller's
	// end-of-pipeline upload step (main.Feed.fetch) uploads each referenced
	// file to the store and rewrites the reference to the final key. Only an
	// external fetcher's markers are honoured (D201, see Fetch): a
	// built-in that downloads here adopts its items' markers itself
	// (mod.RawItem.AdoptMarkers). Empty (and the working directory left
	// unchanged) when self-hosting is disabled (no store wired, e.g. preview).
	AssetDir string `json:"asset_dir,omitempty"`
}

// Result is what a FetchFunc returns. NotModified short-circuits the
// caller's processing (Items are inspected only when false). ETag /
// LastModified, when non-empty, persist on the Source for the next call.
// JSON tags double as the external-fetcher stdout wire schema.
type Result struct {
	NotModified  bool           `json:"not_modified,omitzero"`
	ETag         string         `json:"etag,omitempty"`
	LastModified string         `json:"last_modified,omitempty"`
	Items        []*mod.RawItem `json:"items,omitempty"`
	// ResolvedURL is set when the #feed fetcher auto-discovered a feed URL
	// from an HTML page and refetched from that URL. The caller should persist
	// ch.URL = ResolvedURL to avoid re-discovering on every subsequent fetch.
	// omitempty keeps the external-fetcher wire protocol unaffected.
	ResolvedURL string `json:"resolved_url,omitempty"`
	// Title is the feed's own channel/feed-level title ("" when the source
	// declares none). Set by the built-in #feed fetcher; an external strategy
	// MAY set it too — omitempty keeps the wire protocol backward-compatible.
	// Consumed by serve's POST /api/resolve to pre-fill the add-feed dialog;
	// the fetch loop ignores it (a stored feed's title is operator-owned).
	Title string `json:"title,omitempty"`
	// Lang is the feed's OWN declared language — the root xml:lang or the
	// <channel><language> element ("" when the source declares none). Set by the
	// built-in #feed fetcher; an external strategy MAY set it too — omitempty
	// keeps the wire protocol backward-compatible. It is the LOWEST-priority
	// language source: a per-item declared RawItem.Lang and a confident
	// detection both beat it, so it only ever fills the short items detection
	// abstains on (processItem owns that precedence). Unvalidated here — a
	// publisher's junk tag is normalized away by mod.NormalizeLangCode before
	// anything is stamped.
	Lang string `json:"lang,omitempty"`
	// Partial marks a response whose Items are only a prefix of the source (the
	// #feed parser stopped at a malformed mid-feed element). The caller ingests
	// the items normally but must neither store HTTP validators (ETag /
	// LastModified stay empty here) nor advance the feed watermark, so the next
	// cycle refetches the full document and ingests the missed remainder —
	// otherwise everything after the malformed element is silently skipped until
	// the publisher's bytes change. An external strategy MAY set it with the
	// same meaning; omitempty keeps the wire protocol backward-compatible.
	Partial bool `json:"partial,omitzero"`
}

// userAgent is the User-Agent header value sent by built-in HTTP-based
// fetchers. A bare "drr" scores badly with the WAF class that already blocks
// datacenter egress, so it carries the version and a contact URL — the
// convention every established feed reader follows. The zero value is a valid
// header, so tests and any caller that never calls SetUserAgent still send a
// well-formed identifier rather than an empty one.
// Held atomically: SetUserAgent runs once at startup, but the fetch workers
// read it concurrently, so an atomic keeps the store/load race-free (it is
// benign in production — the write lands before any worker spawns — but a test
// that reconfigures it alongside a fetch would otherwise trip -race).
var userAgent atomic.Pointer[string]

// contactURL is where a publisher who sees drr in a log finds out what it is:
// drr's own repository (D190; srr's until the repository went public, as the
// design's rename list left it "decided with the repo").
const contactURL = "https://github.com/gllera/drr"

// UserAgentFor is the identifier of a build: "drr/<version> (+<contactURL>)".
func UserAgentFor(version string) string { return "drr/" + version + " (+" + contactURL + ")" }

func init() {
	def := UserAgentFor("dev")
	userAgent.Store(&def)
}

// getUserAgent returns the current identifier (always non-empty: init seeds a
// well-formed default, and SetUserAgent rejects "").
func getUserAgent() string { return *userAgent.Load() }

// SetUserAgent overrides the identifier sent by the built-in fetchers. main
// calls it once at startup with the binary's version; mod/readability keeps
// its own deliberately keyword-free default and is unaffected.
func SetUserAgent(ua string) {
	if ua != "" {
		userAgent.Store(&ua)
	}
}

// acceptFeed is the Accept header sent with every #feed request. Without it a
// content-negotiating endpoint serves HTML and the fetch pays for the discovery
// double-fetch below; text/html stays at a low q so it remains the last resort
// rather than the default.
const acceptFeed = "application/rss+xml, application/atom+xml, application/rdf+xml;q=0.9, application/xml;q=0.8, text/xml;q=0.7, text/html;q=0.4"

// probeBufs pools the body buffers of the one-off PROBE paths — subscribe-time
// discovery (Resolve) and the preview/resolve endpoints — which are not
// per-worker like the fetch loop's: each probe used to allocate a fresh
// --max-feed-size buffer (5 MB by default), and an OPML import allocated one
// per feed, concurrently (FET14). Pointer payload (SA6002); like every
// sync.Pool it still releases the memory under GC pressure.
var probeBufs sync.Pool

// ProbeBuf borrows a maxSize+1 byte read buffer (the sizing every fetch path
// uses — cap-1 is the real limit) from the shared probe pool, returning it
// with the function that puts it back. A pooled buffer too small for maxSize
// is dropped rather than grown: maxSize is a process-wide setting, so that
// happens at most once.
func ProbeBuf(maxSize int) ([]byte, func()) {
	n := maxSize + 1
	if v, ok := probeBufs.Get().(*[]byte); ok && cap(*v) >= n {
		*v = (*v)[:n]
		return *v, func() { probeBufs.Put(v) }
	}
	buf := make([]byte, n)
	return buf, func() { probeBufs.Put(&buf) }
}

// readBody streams body into the caller's per-worker buf via io.ReadFull
// and maps the three meaningful outcomes: oversize (entire buf filled),
// empty body, and the expected short-read. what is the source noun used
// in the size/empty error message (e.g. "feed").
func readBody(body io.Reader, buf []byte, what string) ([]byte, error) {
	n, err := io.ReadFull(body, buf)
	if err == nil {
		// len, not cap: a pooled probe buffer may be larger than the limit this
		// call was sized for, and the message must name the limit that fired.
		return nil, fmt.Errorf("%s bigger than %d bytes", what, len(buf)-1)
	}
	if errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("empty response from %s", what)
	}
	if !errors.Is(err, io.ErrUnexpectedEOF) {
		return nil, err
	}
	return buf[:n], nil
}

// FetchFunc fetches a single URL into a Result. Built-in fetchers register
// one of these directly (Register) at init; the built-ins are stateless, so
// there is no per-instance state to build.
//
// The shared *http.Client is provided for HTTP-based built-ins; external
// fetchers ignore it. The shared buf is the caller's per-worker read
// buffer — built-ins should reuse it, external fetchers leave it alone.
type FetchFunc func(ctx context.Context, client *http.Client, buf []byte, req Request) (Result, error)

var registry = map[string]FetchFunc{}

// Register registers a built-in fetcher available as "#name". Names
// without a leading "#" get one prepended so init() calls can pass either
// form.
func Register(name string, fn FetchFunc) {
	if !strings.HasPrefix(name, "#") {
		name = "#" + name
	}
	registry[name] = fn
}

// Builtins returns the names of the registered built-in strategies, sorted
// (#digest, #feed): the configuration editor documents each, and its test fails
// on one it has no line for (D214).
func Builtins() []string { return slices.Sorted(maps.Keys(registry)) }

// Builtin is the token of the zero-config built-in fetcher (registered as
// "feed" → "#feed"). It is the final fallback of Select and the value callers
// compare against to decide whether subscribe-time discovery applies.
const Builtin = "#feed"

// IsBuiltin reports whether name is a registered built-in ingest strategy
// (Builtin, "#feed", and Digest, "#digest"). Callers validate a "#"-prefixed ingest
// override against this so a typo fails at config time (recipe set / feed add),
// not at fetch time where it would silently run as a shell command.
func IsBuiltin(name string) bool {
	_, ok := registry[name]
	return ok
}

// Digest is the token of the daily-digest ingest (D159). drr itself
// runs it inside the fetch with the Claude batch calls, so the registered
// function is only a placeholder that makes IsBuiltin accept the name and
// that must never run in practice. Its parameters ride in the feed's URL
// ("digest:<tag>?lang=…"), since the registry matches the name exactly.
const Digest = "#digest"

func init() {
	Register("digest", func(context.Context, *http.Client, []byte, Request) (Result, error) {
		return Result{}, errors.New("#digest runs inside drr")
	})
}

// Select applies the caller's precedence rule: the first non-empty name wins
// (feed-level override > feed's recipe > default recipe). Empty strings fall
// through; all empty falls back to the built-in "#feed".
func Select(names ...string) string {
	for _, name := range names {
		if name != "" {
			return name
		}
	}
	return Builtin
}

// Fetch dispatches by name. A built-in registered as "#name" runs its
// FetchFunc; any other args string is executed as a shell command per
// the external-fetcher wire protocol — JSON-encoded Request on stdin,
// JSON Result on stdout, stderr passthrough. Items on the wire are
// mod.RawItem records: `guid` is the FNV-32a hash (uint32) of any stable
// per-item string (computed by the external fetcher to match the dedup
// contract used by built-ins); `published` is RFC3339 or null/absent for
// dateless items.
//
// A non-zero exit code, empty stdout, or output over the subprocess output cap
// is a hard error (fails just this feed's fetch). The author-facing spec and a
// reference implementation live in README.md (Ingest Strategies).
//
// A null element of items (an external fetcher's `{"items":[null]}` decodes to
// a nil *mod.RawItem) is dropped here, once, so no consumer of Result.Items
// meets one: an all-null response is an empty one.
//
// With an AssetDir, the shell path's items adopt every "#"-marker they carry
// (mod.RawItem.AdoptMarkers, D201), so the upload step honours
// them; a built-in's items adopt none.
//
// Concurrent-safe: the registry is written only at init, the built-ins are
// stateless, and the shell path spawns a subprocess per call.
func Fetch(ctx context.Context, args string, client *http.Client, buf []byte, req Request) (Result, error) {
	res, err := fetch(ctx, args, client, buf, req)
	res.Items = slices.DeleteFunc(res.Items, func(i *mod.RawItem) bool { return i == nil })
	return res, err
}

func fetch(ctx context.Context, args string, client *http.Client, buf []byte, req Request) (Result, error) {
	if fn, ok := registry[args]; ok {
		return fn(ctx, client, buf, req)
	}

	// The command runs under --cmd-timeout when the operator set one (see
	// mod.CmdTimeout; unlimited by default — bounded only by run
	// cancellation). The caller's shared download cache (Request.AssetDir)
	// doubles as the command's working directory, so it can stash and reference
	// files with relative paths. The environment is computed per call from the
	// ctx-carried secret-scope grant (mod.SubprocessEnv) — only granted scopes
	// reach it.
	var raw []byte
	if tape := mod.TapeFrom(ctx); tape != nil {
		// A replay (D176) never runs the command.
		rec, ok := tape.IngestStdout()
		if !ok {
			tape.Missing("ingest command")
			return Result{}, mod.NotRecorded("ingest command")
		}
		raw = rec
	} else {
		var err error
		raw, err = mod.RunSubprocessJSON(ctx, args, mod.SubprocessEnv(ctx), req.AssetDir, req)
		if err != nil {
			return Result{}, fmt.Errorf("fetcher command %q: %w", args, err)
		}
		if r := mod.RecorderFrom(ctx); r != nil {
			r.IngestStdout(raw)
		}
	}

	// Empty stdout is a protocol violation, not a no-op: a fetcher that has
	// nothing to report must still say so explicitly ({"items":[]} or
	// {"not_modified":true}). Reporting it here beats letting json.Unmarshal
	// fail on "" with an opaque "unexpected end of JSON input".
	if len(raw) == 0 {
		return Result{}, fmt.Errorf("fetcher command %q produced no output", args)
	}

	var resp Result
	if err := jsonx.Unmarshal(raw, &resp); err != nil {
		return Result{}, fmt.Errorf("decode fetcher response: %w", err)
	}
	// A command handed the asset dir owns the "#"-markers its items carry:
	// it may have downloaded the files they name (D201).
	if req.AssetDir != "" {
		for _, it := range resp.Items {
			if it != nil {
				it.AdoptMarkers()
			}
		}
	}
	return resp, nil
}
