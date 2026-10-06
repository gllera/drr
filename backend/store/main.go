package store

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/url"
	"os"
	"path"
	"strings"
	"sync/atomic"
	"time"
)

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
// (another process uploading into the same data dir); no single atomic write
// runs anywhere near this long.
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
