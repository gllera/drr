package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"net/url"
	"os"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sync/errgroup"
)

const (
	// CacheImmutable stamps write-once keys: finalized packs (idx|data|
	// meta/<n>.gz) never change once written; latest packs (L<seq>) and the
	// summaries (idx/h<N>, meta/s<N>) are write-once names — never rewritten
	// after the db.gz commit that publishes them; assets/ keys are
	// content-hashed. The CDN/client may cache them all forever. Exported so
	// `srr frontend update` stamps its hashed bundle assets with the same
	// directive.
	CacheImmutable = "public, max-age=31536000, immutable"
)

// PackSeries is the write-once object-name grammar, one row per series: the
// directory plus the kind letters a stem may carry in front of the digit run.
// Every row is now bare-stem-only — the kind letters ("L" latest generations,
// "h"/"s" summaries, "d" delta segments) were retired at the generation-manifest
// cutover (docs/MANIFEST-SPEC.md §4.5): a stem is drawn from a per-series
// monotone counter that is never reused, and the manifest's ordered name list
// says what each object holds. `idx/812.gz` means "idx-series object #812" and
// nothing more, which is exactly what makes a rebuild write NEW names beside
// the old ones instead of over them.
//
// Single source of truth for both sides of the contract: packKeyRe below and
// the service worker's RE_PACK/parsePackName (via `srr gen-ts` →
// format.gen.ts PACK_SERIES_KINDS) are built from it.
//
//   - "manifest" holds manifest/<m>.gz, the immutable generation manifest every
//     Commit publishes (§4.2). The manifest counter IS the name.
//   - "seen" holds the backend-only sidecars, each a manifest-named immutable
//     object rather than a mutable slot: the persistent-dedup pool (§10.2, once
//     a ping/pong pair) and the asset refcount table (§4.7). They share the
//     directory and its stem counter because a manifest singleton carries its
//     own series, so nothing here — or in the generated PACK_SERIES_KINDS, or
//     in the SW's route regex — has to learn about a second backend-only class.
//     The frontend/service-worker never fetch either.
//   - "watch" holds the keyword-watchlist bitmaps (§4.8, backend/watch.go): one
//     chron-aligned object per stride region, one bit per article per watch
//     rule. It is a POSITIONAL series of its own rather than a seen/ singleton
//     because it is indexed by chron like idx/ and meta/ are, and because it is
//     the one backend-written sidecar a reader is meant to fetch (the "⚡ watch"
//     lane); having it in the grammar is what makes the SW route it. A store
//     with no watch rules never writes one, and the manifest then carries no
//     row for it at all.
var PackSeries = []struct {
	Name  string // series directory
	Kinds string // kind letters valid besides the finalized bare stem ("" = bare only)
}{
	{"idx", ""},
	{"data", ""},
	{"meta", ""},
	{"manifest", ""},
	{"seen", ""},
	{"watch", ""},
}

// packKeyRe matches the write-once pack names, built from PackSeries.
// Anchored strictly — "L", "Lx7" or "LL3" must not be stamped immutable, and
// a kind letter another series owns ("data/h3.gz") is not a pack name.
var packKeyRe = func() *regexp.Regexp {
	alts := make([]string, len(PackSeries))
	for i, s := range PackSeries {
		// A kind-less series takes no character class at all: "[]?" is not a
		// valid empty class, it would swallow the following "]" and mangle the
		// alternation.
		if s.Kinds == "" {
			alts[i] = s.Name + "/"
			continue
		}
		alts[i] = s.Name + "/[" + s.Kinds + "]?"
	}
	return regexp.MustCompile(`^(?:` + strings.Join(alts, "|") + `)[0-9]+\.gz$`)
}()

// ParsePackKey splits a write-once pack-grammar key into the series it belongs
// to and its opaque stem, reporting false for anything the grammar cannot
// produce. It is the only reader of packKeyRe outside this file, and it exists
// so a sweep driven by a store LISTING (the GC's list mode) can ask "is this
// object mine to delete?" without any caller re-deriving the shape.
//
// Everything else answers false — assets/, out/, inbox/, the roots, the
// frontend shell, an AtomicPut staging leftover, a retired kind-lettered
// name — and that is exactly the safety property the list-driven sweep rests on.
func ParsePackKey(key string) (series string, stem int, ok bool) {
	if !packKeyRe.MatchString(key) {
		return "", 0, false
	}
	series, rest, _ := strings.Cut(key, "/")
	stem, err := strconv.Atoi(strings.TrimSuffix(rest, ".gz"))
	if err != nil {
		// The grammar allows an arbitrarily long digit run; one that overflows an
		// int is not a stem any counter here ever handed out.
		return "", 0, false
	}
	return series, stem, true
}

// PackKey formats the write-once pack-grammar key of one series object —
// ParsePackKey's inverse, kept beside the grammar so no caller spells the
// shape for itself.
func PackKey(series string, stem int) string {
	return fmt.Sprintf("%s/%d.gz", series, stem)
}

// feHashedRe matches a content-hashed frontend asset at the store root —
// "<name>.<8+ hex>.<ext>" with no path separator. Parcel emits such names
// (frontend.5730a221.css, sw.57d1d92e.js, icon-192.936dab90.png); the hash
// changes per build, so the bytes are write-once and may be cached forever.
// Anchored and slash-free so it never matches a pack key (idx/0.gz) or db.gz.
var feHashedRe = regexp.MustCompile(`^[^/]+\.[0-9a-f]{8,}\.[a-z0-9]+$`)

// HashedFrontendAsset reports whether key is a content-hashed frontend asset at
// the store root. `srr frontend update` uses it to recognise, in a store
// LISTING, the one frontend class whose names are machine-minted per build and
// therefore accumulate across upgrades — as opposed to db.gz, config.gz, an
// operator's own root file, or the stable-named shell files, none of which a
// listing may ever classify as an upgrade orphan.
func HashedFrontendAsset(key string) bool { return feHashedRe.MatchString(key) }

// EntryPage reports whether key is a frontend entry page — a *.html file at the
// store root (index.html, admin.html). Its name is stable across builds while
// the hashed bundle it references changes, so it must revalidate, and
// `srr frontend update` uploads it only after every asset it could reference.
func EntryPage(key string) bool {
	return strings.HasSuffix(key, ".html") && !strings.Contains(key, "/")
}

// Backend defines the storage operations used by the application.
//
// MISSING KEYS ARE ONE CONTRACT: every read op reports an absent key as an
// error satisfying errors.Is(err, fs.ErrNotExist), and NOTHING else may. That
// is the whole point — three ad-hoc absence conventions (Get's ignoreMissing
// flag, Stat's silent (0, nil), Rm's silence) let a transient network error
// impersonate absence, and a caller that mistakes "I could not tell" for "it is
// not there" makes an irreversible decision on a lie: it drops the config
// naming a file it failed to delete, or re-uploads an object it already has.
// Callers ask the question with errors.Is and get a truthful answer or an error.
//
// Rm stays the one deliberate exception: deleting an absent key IS success, so
// it returns nil rather than an absence error (an idempotent retry after a
// crash re-deletes names its predecessor already removed).
type Backend interface {
	// Get streams key's body. A missing key is an error wrapping fs.ErrNotExist
	// — check with errors.Is, do not string-match.
	Get(ctx context.Context, key string) (io.ReadCloser, error)
	// Stat returns the stored size of key in bytes without reading the body
	// (filesystem stat, S3 HeadObject, HTTP HEAD). A missing key is an error
	// wrapping fs.ErrNotExist; a nil error therefore PROVES the object exists,
	// which is what lets the asset uploader skip its body-carrying Get probe.
	// Callers that want absent-as-zero (expiration's asset-bytes accounting)
	// say so explicitly with errors.Is.
	//
	// A size of 0 with a nil error is a legal answer — a zero-byte object, or a
	// store whose HEAD omits Content-Length. It is NOT absence.
	Stat(ctx context.Context, key string) (int64, error)
	Put(ctx context.Context, key string, r io.Reader, ignoreExisting bool) error
	// AtomicPut writes via temp-then-rename (local/SFTP) or overwrite (S3). meta
	// carries optional response metadata (Content-Type / Content-Encoding) — used
	// by backends that store it (S3); ignored by backends whose headers come from
	// a static server at request time (local/SFTP).
	AtomicPut(ctx context.Context, key string, r io.Reader, meta ObjectMeta) error
	// Version returns an OPAQUE token for key's current content, or "" when the
	// key is absent. It is meaningful only as an argument to PutIfVersion, and
	// each backend picks whatever its store can make a write conditional on (an
	// ETag on S3, a content digest on a filesystem) — nothing may parse it or
	// compare tokens across backends. errors.ErrUnsupported when the backend
	// cannot express one; callers then fall back to an unconditional AtomicPut.
	//
	// Intended for small MUTABLE roots (db.gz). A backend is free to read the
	// object to answer, so do not call it on packs.
	Version(ctx context.Context, key string) (string, error)
	// PutIfVersion is AtomicPut with a precondition: the write lands only while
	// key's version still equals want, where "" means "the key must not exist".
	// It returns the stored object's NEW version, so a caller holding the token
	// across several writes never needs a re-read.
	//
	// A lost race is ErrPreconditionFailed and the stored object is untouched.
	// errors.ErrUnsupported when the backend cannot express the condition.
	PutIfVersion(ctx context.Context, key string, r io.Reader, meta ObjectMeta, want string) (string, error)
	Rm(ctx context.Context, key string) error
	// List returns the store-relative keys of every object whose key starts with
	// prefix, in lexicographic order. It is what lets a sweep ask the store what
	// it HOLDS instead of inferring it from what some record says it should —
	// the absence of which is why the GC drains generation by generation, why
	// `srr frontend update` keeps a sitemap, and why a crash-leaked object is
	// otherwise unfindable forever.
	//
	// A PREFIX IS NOT AN OBJECT: one that matches nothing — including one naming
	// a directory that does not exist — returns an empty slice and a NIL error,
	// never fs.ErrNotExist. Absence is a fact about a key; a prefix names a set,
	// and an empty set is a perfectly good answer.
	//
	// errors.ErrUnsupported when the backend cannot enumerate (plain HTTP has no
	// portable listing verb), and callers then keep whatever fallback they had.
	List(ctx context.Context, prefix string) ([]string, error)
	Close() error
}

// listDir is the directory part of a listing prefix — what a filesystem-shaped
// backend must walk to answer it. "idx/" and "idx/17" both walk "idx/"; "" walks
// the store root. The caller still filters the walk's results by the full
// prefix, so the split is a cost optimisation, never a semantic one.
func listDir(prefix string) string {
	dir, _ := path.Split(prefix)
	return dir
}

// errMissing is the ONE missing-key error every backend returns, so the whole
// codebase asks the absence question exactly one way: errors.Is(err,
// fs.ErrNotExist). The key rides the message because a bare sentinel names
// nothing when it surfaces three layers up in a warn line.
func errMissing(op, key string) error {
	return fmt.Errorf("%s %s: %w", op, key, fs.ErrNotExist)
}

// isNotExist reports whether a backend's underlying error means "no such key".
//
// os.IsNotExist alone is NOT enough and neither is errors.Is alone: the former
// unwraps only *PathError/*LinkError/*SyscallError and misses a sentinel-based
// error (pkg/sftp maps SSH_FX_NO_SUCH_FILE to one), while the latter misses a
// bare syscall.ENOENT that never got wrapped. Backends funnel through here and
// then re-wrap with errMissing, so what leaves the package is uniform however
// it arrived.
func isNotExist(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || os.IsNotExist(err)
}

// ErrPreconditionFailed reports that a conditional write did not land because
// the object changed under it — another writer got there first. It is the
// signal that turns a silent last-write-wins into a loud, retryable abort.
var ErrPreconditionFailed = errors.New("store: object changed under a conditional write")

// ObjectMeta is optional response metadata for a stored object. Backends that
// persist it (S3) stamp these headers; backends whose headers are the static
// server's at request time (local/SFTP) ignore them. An empty ContentType means
// the default (S3 stamps application/octet-stream); an empty ContentEncoding is
// omitted (no Content-Encoding header).
type ObjectMeta struct {
	ContentType     string
	ContentEncoding string
}

// InitFunc builds a backend for an output URL.
type InitFunc func(context.Context, *url.URL) (Backend, error)

var registry = map[string]InitFunc{}

// Register registers a built-in backend available by URL scheme.
func Register(scheme string, init InitFunc) {
	if init == nil {
		panic("db: cannot register nil backend init")
	}

	if _, exists := registry[scheme]; exists {
		panic(fmt.Sprintf("db: backend already registered for scheme %q", scheme))
	}
	registry[scheme] = init
}

// tmpWriteCounter makes atomic-write temp names unique across concurrent writers
// of the SAME key. The asset uploader writes one content-hash key from several
// fetch workers at once; a fixed "<file>.tmp" would have them share — and
// corrupt — one temp file, spuriously failing a whole feed fetch.
var tmpWriteCounter atomic.Uint64

// uniqueTempName returns a collision-free temp path for an atomic write of file
// (temp-then-rename), unique per call even for concurrent writers of the same key.
func uniqueTempName(file string) string {
	return fmt.Sprintf("%s.tmp.%d.%d", file, os.Getpid(), tmpWriteCounter.Add(1))
}

// tempSweepMaxAge is how old a uniqueTempName staging leftover must be before
// AtomicPut's pre-write sweep (local/SFTP) deletes it. Every failure path
// removes its own staging file, so a leftover only exists when a hard kill
// (SIGKILL, power loss, OOM) landed between the temp create and the rename —
// and its name is unique per process+write, so nothing ever overwrites it and
// no GC knows it (the pack sweeps only speak the pack-name grammar): without
// the sweep each such crash strands one file in the store forever. The age
// gate keeps the sweep from racing a live writer's in-flight staging file
// (another process mid-AtomicPut under --force); no single atomic write runs
// anywhere near this long.
const tempSweepMaxAge = 24 * time.Hour

// staleTemp reports whether a staging file stamped mod is old enough to sweep.
//
// What makes this safe is the CALLER's discipline, not anything here: both mod
// and now come from the same directory listing, now being the caller's own
// just-created staging file (see staleTempLeftovers). One clock, one call. An
// SFTP server or an NFS mount whose clock runs behind this host's would
// otherwise make every in-flight staging file look ancient — and asset uploads
// run concurrently within a single process, so two live temps in one directory
// need no second writer at all. Do not reintroduce a separately-obtained now.
//
// The IsZero arm is belt-and-braces only, and deliberately not load-bearing:
// a server that omits mtime in its READDIR attrs reports the Unix epoch, whose
// IsZero() is false (Go's zero time is year 1). Such a server also stamps the
// reference file with the epoch, so now.Sub(mod) is 0 and nothing is swept.
func staleTemp(mod, now time.Time) bool {
	return !mod.IsZero() && now.Sub(mod) >= tempSweepMaxAge
}

// staleTempLeftovers selects, from one listing of a directory, the
// uniqueTempName staging leftovers old enough to sweep — the selection the
// Local and SFTP sweeps share; each only lists, removes and logs.
//
// ownTemp names the caller's OWN staging file, just created in that directory:
// its mtime in this very listing is the reference "now", so both sides of
// staleTemp's comparison come from one clock and one call — the store's, which
// on an NFS/SMB mount or over SFTP is the server's, not this host's. If our
// own entry is missing from the listing (or its info cannot be read) nothing
// is selected: no reference, no judgement. Info is read lazily — only for
// ownTemp and the name-matched regular candidates — so a local listing costs
// no extra lstat per entry.
func staleTempLeftovers(entries []fs.DirEntry, ownTemp string) []string {
	var now time.Time
	for _, e := range entries {
		if e.Name() == ownTemp {
			if fi, err := e.Info(); err == nil {
				now = fi.ModTime()
			}
			break
		}
	}
	if now.IsZero() {
		return nil
	}
	var stale []string
	for _, e := range entries {
		if e.Name() == ownTemp || !e.Type().IsRegular() || !isTempLeftover(e.Name()) {
			continue
		}
		if fi, err := e.Info(); err == nil && staleTemp(fi.ModTime(), now) {
			stale = append(stale, e.Name())
		}
	}
	return stale
}

// isTempLeftover reports whether a directory entry name is a uniqueTempName
// staging file (<base>.tmp.<pid>.<n>). The strict digits-suffix match keeps
// the sweep from ever touching a user file that merely contains ".tmp.".
func isTempLeftover(name string) bool {
	i := strings.LastIndex(name, ".tmp.")
	if i < 0 {
		return false
	}
	pid, n, ok := strings.Cut(name[i+len(".tmp."):], ".")
	return ok && isDigits(pid) && isDigits(n)
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// rmErr maps a remove error to the store's missing-key Rm contract, shared by
// the Local and SFTP backends (whose handling is otherwise identical). A nil
// error or a missing key is success: Rm is contractually silent on missing
// keys, and the GC sweeps (gcSweep) deliberately re-delete a trailing window of
// already-gone names to self-heal crash-leaked packs — so a missing key here is
// expected, not warn-worthy. Debug keeps it inspectable; any other error wraps.
// S3.Rm has no missing-key branch (a delete of a missing key is already
// success) and does not use this.
func rmErr(err error, file string) error {
	if err == nil {
		return nil
	}
	if isNotExist(err) {
		slog.Debug("db not found", "key", file)
		return nil
	}
	return fmt.Errorf("removing %s: %w", file, err)
}

// StatOptional answers the question every existence probe actually asks:
// present (with its size), provably absent, or COULD NOT TELL. The Backend
// contract already settles it — a nil error proves presence, fs.ErrNotExist
// proves absence, any other error proves nothing — but that tri-state was
// being re-derived at every call site, each with its own comment re-explaining
// the trap it had to avoid (a size of 0 is a present object, not an absent
// one: an empty file and an HTTP HEAD without Content-Length both report it).
//
// A non-nil err leaves exists false and size 0 and must NEVER be read as
// absence: that is how a transient outage turns into "create it, then".
func StatOptional(ctx context.Context, be Backend, key string) (size int64, exists bool, err error) {
	size, err = be.Stat(ctx, key)
	switch {
	case err == nil:
		return size, true, nil
	case errors.Is(err, fs.ErrNotExist):
		return 0, false, nil
	default:
		return 0, false, err
	}
}

// Exists is StatOptional for callers that do not need the size.
func Exists(ctx context.Context, be Backend, key string) (bool, error) {
	_, exists, err := StatOptional(ctx, be, key)
	return exists, err
}

// RmAll deletes every key in keys and reports the ones that are still there.
//
// It NEVER stops at the first failure and never cancels a sibling delete,
// because every caller is a reclaim path whose SUCCESSES are real work that
// must not be lost or misreported: the GC's `gcm` low-water mark may advance
// only over a generation it fully cleared, and `srr frontend update` keeps a
// failed delete tracked in its sitemap so the next run retries exactly it.
// "These keys are gone, those are not" is the answer both need, and a
// first-error abort cannot express it.
//
// Per-key semantics are Rm's, unchanged — in particular deleting an ABSENT key
// is success. The GC deliberately re-deletes a trailing window of already-gone
// names to self-heal crash-leaked objects, so a missing key reported as a
// failure would wedge the sweep permanently.
//
// failed is sorted and err is non-nil exactly when failed is non-empty, joining
// every per-key cause (the backends name the key in their own errors, so
// nothing is re-wrapped here). parallel bounds the fan-out.
func RmAll(ctx context.Context, be Backend, keys []string, parallel int) ([]string, error) {
	if len(keys) == 0 {
		return nil, nil
	}

	var mu sync.Mutex
	causes := map[string]error{}
	g := new(errgroup.Group) // no WithContext: a failure must not cancel the rest
	g.SetLimit(max(1, parallel))
	for _, k := range keys {
		g.Go(func() error {
			if err := be.Rm(ctx, k); err != nil {
				mu.Lock()
				causes[k] = err
				mu.Unlock()
			}
			// Failures ride causes, never the group: returning one here would
			// make Wait's arbitrary first error the whole answer.
			return nil
		})
	}
	_ = g.Wait() // every goroutine returns nil, by construction above

	return joinFailures(causes)
}

// joinFailures turns a key→cause map into the (sorted keys, joined error) pair
// RmAll and RmBatch both answer with. Sorted so the report — and the joined
// message — is deterministic however the concurrent deletes interleaved.
func joinFailures(causes map[string]error) ([]string, error) {
	if len(causes) == 0 {
		return nil, nil
	}
	failed := slices.Sorted(maps.Keys(causes))
	errs := make([]error, len(failed))
	for i, k := range failed {
		errs[i] = causes[k]
	}
	return failed, errors.Join(errs...)
}

// versionDigest is the whole Version body of both filesystem backends: open,
// treat absence as the empty token (which is what PutIfVersion's "must not
// exist" precondition compares against), digest, wrap. Only the open differs
// between them, so only the open is a parameter — the absence rule and the
// token's form are stated once, beside digestToken, for the same reason.
func versionDigest(file string, open func() (io.ReadCloser, error)) (string, error) {
	f, err := open()
	if isNotExist(err) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("opening file %s: %w", file, err)
	}
	defer f.Close()
	token, err := digestToken(f)
	if err != nil {
		return "", fmt.Errorf("reading file %s: %w", file, err)
	}
	return token, nil
}

// digestToken is the version token of the two filesystem backends: hex sha256
// of the object's bytes. THE THREE PRODUCERS MUST AGREE BYTE FOR BYTE — the
// two Version implementations and putIfVersionDigest's tee below — because a
// token is only ever compared against one another producer's. Change the hash
// (or prefix it with a length) in one and every conditional root flip on local
// and SFTP fails ErrPreconditionFailed forever, with no error naming the cause.
func digestToken(r io.Reader) (string, error) {
	h := sha256.New()
	if _, err := io.Copy(h, r); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// putIfVersionDigest is the shared PutIfVersion body of the two filesystem
// backends (local, SFTP): a best-effort compare-and-swap — Version, compare,
// then AtomicPut teeing through sha256 so the caller gets the new token
// without a re-read. Best-effort because neither backend has a conditional
// write; see Local.PutIfVersion for what the check-then-rename window buys.
// errPath resolves the key's display path LAZILY: the backends' path helpers
// log at debug, and that log belongs to the precondition-failure branch alone.
func putIfVersionDigest(ctx context.Context, b Backend, errPath func() string, key string, r io.Reader, meta ObjectMeta, want string) (string, error) {
	cur, err := b.Version(ctx, key)
	if err != nil {
		return "", err
	}
	if cur != want {
		return "", fmt.Errorf("%s: %w", errPath(), ErrPreconditionFailed)
	}
	h := sha256.New()
	if err := b.AtomicPut(ctx, key, io.TeeReader(r, h), meta); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil // digestToken's form, teed rather than re-read
}

func Open(ctx context.Context, outputPath string) (Backend, error) {
	u, err := url.Parse(outputPath)
	if err != nil {
		return nil, fmt.Errorf("invalid output path %q: %w", outputPath, err)
	}

	init, ok := registry[u.Scheme]
	if !ok {
		return nil, fmt.Errorf("unsupported output URL scheme %q", u.Scheme)
	}

	backend, err := init(ctx, u)
	if err != nil {
		return nil, fmt.Errorf("initialize database backend: %w", err)
	}
	return backend, nil
}
