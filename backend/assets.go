package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sync/singleflight"

	"drr/engine"
	"drr/internal/jsonx"
	"drr/mod"
)

// errNotAsset classifies UploadCacheRef failures meaning "this reference is
// not an upload marker at all" — it names no regular file in the cache dir
// (an ordinary #fragment) or resolves outside it (attacker-influenced content
// must be ignored, not wedge the feed). The caller declines such references,
// leaving the value untouched; any other failure fails the fetch. The
// wrapping messages keep the specific reason.
var errNotAsset = errors.New("not a cache asset")

// errCorruptAsset classifies a source file that claims a media extension but
// that asset-peek cannot identify AT ALL (no mimetype, no extension,
// unsupported) — truncated or otherwise broken bytes, not merely an exotic
// format (an identified-but-unsupported file is still hosted as-is). The
// caller declines the marker with a warning instead of publishing garbage the
// reader will silently collapse (the chron-437 bug), and instead of failing
// the feed — the bytes won't get better on retry, so a hard error would wedge
// it forever.
var errCorruptAsset = errors.New("corrupt media asset")

// assetFetcher uploads files into the data dir's assets/ tree under a content-hash key,
// returning the relative key. The same key for given bytes makes uploads
// overwrite-safe and idempotent: it backs the end-of-pipeline self-hosting step
// (see UploadCacheRef).
type assetFetcher struct {
	st *engine.Store
	// put writes one asset object: st.AssetPut in production, a test seam for
	// the uploads that must block, count or fail (D74, the storage-collapse spec §2.1, removed the Backend
	// interface that used to carry this).
	put func(ctx context.Context, key string, r io.Reader) error
	// maxBytes is the asset size cap in bytes. The cap is ENFORCED AT DOWNLOAD
	// (#selfhost / external ingest); here it survives only as a fail-soft OOM
	// bound on the asset-process output (checkProcOutput), which is generated
	// at upload and so isn't download-bounded. Zero disables that guard.
	maxBytes int64
	proc     []string // asset-process command (transcode/process bytes); see runProcess
	peek     []string // asset-peek command (identify the asset up front); see runPeek

	// procTimeout bounds a single asset-process AND asset-peek command invocation,
	// separate from the shared mod.CmdTimeout (--cmd-timeout) — which governs
	// ingest/mod commands, never asset work — because media transcoding can run far
	// longer than a feed/ingest command. Set from --asset-process-timeout in
	// fetch_loop.go; a zero value (the default) means UNLIMITED — no deadline,
	// bounded only by run cancellation.
	procTimeout time.Duration

	// procDir is the staging dir for asset-process {output} files —
	// <cache-dir>/_processed, set by fetch_loop.go alongside baseCtx/sem. Big
	// transcodes must not land in a (often tmpfs, RAM-backed) OS temp dir, and
	// a crash-leaked output inside the cache tree is reclaimed by the
	// post-cycle age sweep (sweepAssetCache). Empty falls back to the OS temp
	// dir (bare newAssetFetcher callers).
	procDir string

	// roots memoizes cacheDir -> its symlink-resolved real path; see cacheRoot.
	roots sync.Map

	// seen memoizes source-content-hash -> resolved store key for this run, so a
	// marker reused across a feed's articles (or across feeds) skips the repeat
	// asset-peek subprocess and store existence round-trip. Concurrent-safe (the
	// fetcher is shared across workers); the store existence check below stays the
	// cross-run and cross-worker-race backstop.
	seen sync.Map

	// corruptSeen memoizes source hashes the corrupt-media guard already declined
	// (errCorruptAsset), so a corrupt asset referenced by several articles re-runs
	// the asset-peek subprocess only once — the verdict is deterministic for those
	// bytes. Keyed like seen (source hash); the per-reference decline WARN still
	// fires each time (rewriteItemAssets), only the peek is skipped.
	corruptSeen sync.Map

	// hashed memoizes resolved cache-file path -> content hash for this run,
	// in FRONT of hashSource: seen/corruptSeen key on the hash, so without
	// it a marker referenced by N articles read and hashed the whole file N
	// times before either could hit. Sound because a cache file is write-once
	// (hashSource's contract); concurrent-safe like seen.
	hashed sync.Map

	// flight coalesces concurrent UploadCacheRef calls for the same source bytes
	// into a single peek/process/upload. The parallel upload step
	// (fetchRun.uploadAssets) can hand one asset to several item goroutines at
	// once — within a feed or across feeds sharing this run's fetcher — and the
	// seen memo only short-circuits AFTER the first finishes, so a concurrent wave
	// would otherwise each re-transcode and re-upload the same already-seen asset.
	// Keyed by source content hash (the seen key), so distinct sources never
	// serialize against each other.
	flight singleflight.Group

	// sem is the run-global asset worker pool: only the singleflight LEADER (the
	// goroutine that actually peeks/transcodes/uploads a unique asset) holds a
	// slot, so followers coalescing on the same bytes never pin one. Sized by
	// DRR_ASSET_WORKERS in fetch_loop.go (cap >= 1).
	sem chan struct{}

	// baseCtx is the run/shutdown context the singleflight body runs under (set in
	// fetch_loop.go). It is deliberately decoupled from any single feed's errgroup
	// context: the fetcher is shared across feeds, so a follower feed must not be
	// poisoned by the leader feed's cancellation — only run shutdown aborts the
	// shared peek/transcode/upload. (containedctx: a run-scoped helper, by design.)
	baseCtx context.Context

	// active/done count leader jobs for the fetch status line: active while a
	// leader holds a worker slot (peeking/transcoding/uploading a unique asset),
	// done bumped as each leader job completes (success or failure — a job
	// counter, not a success meter). Followers and memo hits don't count.
	active, done atomic.Int64

	// procFailed counts asset-peek/asset-process command failures this run and
	// corrupt counts declined unidentifiable media (errCorruptAsset). Each
	// failure already warns per asset, but a systemic cause (the command
	// missing from PATH, a broken transcoder) would drown in per-asset noise —
	// runFetch aggregates these into one cycle-level warning.
	procFailed, corrupt atomic.Int64
}

// assetPrefix is the data dir's tree for self-hosted media, served at
// /assets/<key> (spec §3.6). The reader resolves keys under it against its
// own origin. The engine's key harvesting (engine.AssetKeys) keeps its own
// copy beside engine.AssetKeyRe, and the pre-pipeline absolutizer
// (mod.AbsolutizeNodes) its own as mod.assetKeyPrefix.
const assetPrefix = "assets/"

// newAssetFetcher builds the run's asset uploader. maxKB caps a single stored
// object's size. procCmd (asset-process) is the optional command run per asset
// to process its bytes — split on whitespace, empty disabling it. The optional
// asset-peek command is assigned to the returned fetcher's peek field by the
// caller (fetch_loop.go), before workers run. See runProcess / runPeek for the
// {input}/{output} token contract.
func newAssetFetcher(st *engine.Store, maxKB int, procCmd string) *assetFetcher {
	return &assetFetcher{
		st:       st,
		put:      st.AssetPut,
		maxBytes: int64(maxKB) * (1 << 10),
		proc:     strings.Fields(procCmd),
		// Valid out of the box so any caller can run UploadCacheRef: a never-cancel
		// base ctx and a single-slot worker pool. FetchCmd.fetch overrides both —
		// baseCtx with the run/shutdown ctx, sem sized by DRR_ASSET_WORKERS — before
		// workers run, so run shutdown propagates and the pool matches the flag.
		baseCtx: context.Background(),
		sem:     make(chan struct{}, 1),
	}
}

// assetInMemoryMax is the source-size ceiling for holding an asset's bytes in
// memory between hashing and upload. Below it the one read that hashes the file
// also IS the upload body (most assets are images of a few hundred KB); above it
// the bytes are dropped and the upload streams straight off disk, so a big asset
// costs one io.Copy buffer instead of its own size. That matters because asset
// jobs run concurrently: slurping made peak heap DRR_ASSET_WORKERS × the largest
// asset, and a video-heavy feed spikes hundreds of MB of transient heap on an
// 8 GB host. A var so tests can shrink it (maxOutPayload's precedent).
var assetInMemoryMax int64 = 1 << 20

// assetPayload is the bytes an upload will store, in whichever form is cheapest
// to hold: an in-memory copy (a small source, or stdout-mode asset-process
// output, which is in memory by construction) or a FILE the upload streams from.
// Exactly one applies — a non-empty path means "stream from disk".
//
// It is a plain value on purpose: it crosses the singleflight boundary, where a
// follower's copy is never used and the leader's may outlive the caller that
// built it, so it must not own an open descriptor.
type assetPayload struct {
	data []byte // the whole payload, when it is held in memory
	path string // the file to stream from; empty when data holds the payload
}

// open returns the reader AssetPut writes from, plus its closer: the in-memory
// bytes, or the file streamed from disk.
func (p assetPayload) open() (io.Reader, func(), error) {
	if p.path == "" {
		return bytes.NewReader(p.data), func() {}, nil
	}
	f, err := os.Open(p.path)
	if err != nil {
		return nil, nil, err
	}
	return f, func() { f.Close() }, nil
}

// head is the payload's first sniffLen bytes (all of a shorter one; none when
// its file cannot be read, which the upload's own open then reports): what
// http.DetectContentType reads.
func (p assetPayload) head() []byte {
	if p.path == "" {
		return p.data[:min(len(p.data), sniffLen)]
	}
	f, err := os.Open(p.path)
	if err != nil {
		return nil
	}
	defer f.Close()
	b := make([]byte, sniffLen)
	n, _ := io.ReadFull(f, b)
	return b[:n]
}

// sniffLen is how much of a payload http.DetectContentType considers.
const sniffLen = 512

// hashSource hashes the cache file's bytes — the asset's identity — and, when it
// is small enough to be worth one read, keeps them as the upload payload. A
// bigger file is hashed streaming and re-opened at upload; the two reads see the
// same bytes because a cache file is written once, before anything references
// it, and never rewritten in place. statSize is the Lstat size, a hint for the
// keep-or-stream decision only — the hash, and whether the capture is the whole
// payload, come from the read itself.
func hashSource(full, localname string, statSize int64) (assetPayload, [32]byte, error) {
	var sum [32]byte
	f, err := os.Open(full)
	if err != nil {
		return assetPayload{}, sum, fmt.Errorf("open asset %q: %w", localname, err)
	}
	defer f.Close()

	h := sha256.New()
	var w io.Writer = h
	var keep *capWriter
	if statSize <= assetInMemoryMax {
		keep = &capWriter{max: assetInMemoryMax, buf: make([]byte, 0, statSize)}
		w = io.MultiWriter(h, keep)
	}
	n, err := io.Copy(w, f)
	if err != nil {
		return assetPayload{}, sum, fmt.Errorf("read asset %q: %w", localname, err)
	}
	copy(sum[:], h.Sum(nil))

	// The capture is the payload only when it is provably COMPLETE: a file that
	// grew past the ceiling between the stat and the read leaves a prefix behind,
	// and a prefix must never be mistaken for the whole object at an immutable
	// content-hash key.
	if keep != nil && int64(len(keep.buf)) == n {
		return assetPayload{data: keep.buf}, sum, nil
	}
	return assetPayload{path: full}, sum, nil
}

// capWriter tees at most max bytes into buf and discards the rest, so hashing a
// large asset costs the hash state and nothing more.
type capWriter struct {
	buf []byte
	max int64
}

func (w *capWriter) Write(p []byte) (int, error) {
	if room := min(w.max-int64(len(w.buf)), int64(len(p))); room > 0 {
		w.buf = append(w.buf, p[:room]...)
	}
	return len(p), nil
}

// cacheRoot resolves a cache dir's symlinks once per run. The containment
// check runs per asset REFERENCE while the dir itself is a run constant, so
// this was three syscalls per reference for one unchanging answer. Keyed by
// the dir (UploadCacheRef takes it as a parameter, so "there is only one" is
// not this type's to assume); failures are deliberately not memoized.
func (a *assetFetcher) cacheRoot(dir string) (string, error) {
	if v, ok := a.roots.Load(dir); ok {
		return v.(string), nil
	}
	root, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", err
	}
	a.roots.Store(dir, root)
	return root, nil
}

// cachePath is the cache file a "#"-marker names: localname joined under the
// cache dir, before any symlink resolution (the containment check resolves
// both sides; a removal targets this path, the entry itself). Shared with the
// upload step, which records it per consumed marker (D90).
func cachePath(cacheDir, localname string) string {
	return filepath.Join(cacheDir, filepath.FromSlash(localname))
}

// UploadCacheRef resolves localname inside cacheDir and uploads the file to the
// store under a key derived from the ORIGINAL file's content hash, returning
// that key. It backs the end-of-pipeline upload step (inlined in feed.fetch):
// an out-of-repo ingest fetcher downloads files into the run's shared cache dir
// and refers to them by relative path in item content; drr owns the assets/ key
// (sha256 of the source bytes, so identical content from any source dedups) and
// the upload, so the fetcher needs no store credentials.
//
// The dedup key hashes the SOURCE bytes (so an asset already in the store is
// returned without re-running asset-process or the upload), but its extension
// comes from asset-peek when configured — the probe that predicts the
// post-process format and runs before the existence check. On a miss the
// asset-process command (if configured, and the asset is peek-supported)
// processes the file just before upload; when it fails, the original goes up
// under the key of its own type instead (ownExt, D102).
//
// Guards (localname comes from item content, which may be attacker-influenced):
// the resolved path must stay within cacheDir (no "..", no symlinked escape) and
// must be a regular file. The asset size cap is NOT checked here — it is enforced
// at download by whoever fetched the file (#selfhost / external ingest), so the
// cache file is trusted; only the asset-process output keeps a fail-soft guard.
//
// Nothing here charges a feed for the bytes: the feed's own write session
// (commitFeed, D75) charges its AssetBytes from the stat of the own keys its
// committed articles reference (D3), so bytes uploaded for a discarded record
// charge nobody, and a key found already stored is still charged.
func (a *assetFetcher) UploadCacheRef(ctx context.Context, cacheDir, localname string) (string, error) {
	if localname == "" {
		return "", fmt.Errorf("empty asset reference: %w", errNotAsset)
	}

	full := cachePath(cacheDir, localname)

	// Reject symlinks and non-regular files outright (Lstat does not follow the
	// final component).
	fi, err := os.Lstat(full)
	if err != nil {
		return "", fmt.Errorf("stat asset %q: %w: %w", localname, errNotAsset, err)
	}
	if !fi.Mode().IsRegular() {
		return "", fmt.Errorf("asset %q is not a regular file: %w", localname, errNotAsset)
	}

	// Containment: resolve symlinks on both sides and confirm the file stays
	// under the cache dir, so neither a "../" reference nor a symlinked path
	// component can point the upload at an arbitrary file.
	root, err := a.cacheRoot(cacheDir)
	if err != nil {
		return "", fmt.Errorf("resolve cache dir: %w", err)
	}
	real, err := filepath.EvalSymlinks(full)
	if err != nil {
		return "", fmt.Errorf("resolve asset %q: %w", localname, err)
	}
	if rel, err := filepath.Rel(root, real); err != nil || !filepath.IsLocal(rel) {
		return "", fmt.Errorf("asset %q escapes cache dir: %w", localname, errNotAsset)
	}

	// The self-hosted-object size cap is enforced at DOWNLOAD by whoever fetched
	// the file (the #selfhost mod or an external ingest command, via
	// Request.MaxAssetSize) — so the cache file is trusted here and read without a
	// re-check. Only the asset-process output, generated below and NOT
	// download-bounded, keeps a fail-soft size guard (see checkProcOutput).
	//
	// Key on the ORIGINAL file's content hash so an asset already in the store is
	// recognized before the (possibly expensive) pre-upload processing runs. The
	// hash is a streaming pass that keeps the bytes only below assetInMemoryMax;
	// a big asset is re-opened and streamed at upload instead of held. One hash
	// per path per run (the hashed memo): the memos below key on the hash, so a
	// marker reused across articles would otherwise re-read the whole file on
	// every reference before they could hit.
	var src assetPayload
	var sum [32]byte
	if v, ok := a.hashed.Load(full); ok {
		src, sum = assetPayload{path: full}, v.([32]byte)
	} else if src, sum, err = hashSource(full, localname, fi.Size()); err != nil {
		return "", err
	} else {
		a.hashed.Store(full, sum)
	}

	// Mark the source file as consumed: the post-cycle age sweep
	// (sweepAssetCache) treats mtime as "last relevant", so touching here —
	// before the memo/store-hit/upload branching — guarantees a file the
	// pipeline still references never ages out, even when the ingest strategy
	// that cached it doesn't refresh mtimes on reuse itself. Best-effort.
	if now := time.Now(); os.Chtimes(full, now, now) != nil {
		slog.Debug("asset touch failed", "asset", localname)
	}

	// Within-run memo: identical source bytes resolve to one key, so a marker
	// reused across articles/feeds in this fetch short-circuits before the repeat
	// asset-peek subprocess and the store existence round-trip below.
	if cached, ok := a.seen.Load(sum); ok {
		return cached.(string), nil
	}
	// Same short-circuit for a source already declined as corrupt media: skip the
	// repeat peek subprocess but still return the sentinel so the caller declines
	// this reference (and WARNs) exactly as it would on the first.
	if _, bad := a.corruptSeen.Load(sum); bad {
		return "", fmt.Errorf("peek previously identified nothing for media file %q: %w", localname, errCorruptAsset)
	}

	// Coalesce a concurrent wave referencing the SAME source bytes into one
	// peek/process/upload (the parallel upload step can hand one asset to many
	// item goroutines before the memo above is populated). Only the LEADER runs
	// the body — and holds a worker slot (a.sem); followers wait on the channel
	// WITHOUT a slot, so a heavy shared transcode can't starve distinct-asset
	// jobs. The body runs under a.baseCtx (the run/shutdown ctx), NOT the caller's
	// per-feed ctx, so one feed's cancellation can't poison a follower feed sharing
	// the asset; only run shutdown aborts it. The leader's result — success or
	// error — is shared with the wave (a shared asset that fails to upload fails
	// every referencing feed; each self-heals next fetch), and singleflight re-runs
	// for the next wave, so a transient failure isn't cached.
	ch := a.flight.DoChan(string(sum[:]), func() (any, error) {
		select {
		case a.sem <- struct{}{}:
		case <-a.baseCtx.Done():
			return nil, a.baseCtx.Err()
		}
		defer func() { <-a.sem }()
		a.active.Add(1)
		defer func() { a.active.Add(-1); a.done.Add(1) }()
		return a.resolveAndUpload(a.baseCtx, full, localname, src, sum)
	})
	// A follower whose own feed is cancelling bails here without waiting on the
	// leader (and without ever taking a slot); the leader's body still completes
	// and caches the result for the next wave.
	select {
	case res := <-ch:
		if res.Err != nil {
			return "", res.Err
		}
		return res.Val.(string), nil
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

// resolveAndUpload is the single-flighted body of UploadCacheRef: it identifies
// the asset (asset-peek), checks the store for the content-hash key, and — on a
// miss — runs asset-process and uploads, memoizing the resolved key. full is the
// validated cache-file path, src the source payload (its bytes when they were
// small enough to keep, else the path to stream from), sum their hash.
// Concurrent UploadCacheRef calls for the same sum share one invocation (see
// flight).
func (a *assetFetcher) resolveAndUpload(ctx context.Context, full, localname string, src assetPayload, sum [32]byte) (string, error) {
	// asset-peek (if configured) identifies the asset up front — before the dedup
	// check — so the key reflects the post-process format while dedup still keys
	// on the source bytes. It sets the stored extension (a transcoded asset then
	// carries its true output extension, which is what decides the Content-Type
	// /assets/ serves, spec §3.6) and whether asset-process should run at all
	// (supported). Fail-soft: a peek error or invalid JSON falls back to the
	// source extension and leaves the asset supported (asset-process runs if
	// configured).
	storedExt := path.Ext(localname)
	supported := true
	if len(a.peek) > 0 {
		pr, ok := a.runPeek(ctx, full, localname)
		if !ok {
			a.procFailed.Add(1)
		} else {
			// Corrupt-media guard: the peek ran fine but identified NOTHING
			// (no mimetype, no extension, unsupported) on a file whose source
			// extension claims media — truncated/broken bytes. Refuse instead
			// of hosting them as-is; an identified-but-unsupported format (a
			// real .mov the transcoder skips) still passes through below.
			unidentified := pr.Mimetype == "" || pr.Mimetype == "application/octet-stream"
			if !pr.Supported && unidentified && normalizeExt(pr.Extension) == "" && isMediaExt(storedExt) {
				a.corrupt.Add(1)
				a.corruptSeen.Store(sum, struct{}{})
				return "", fmt.Errorf("peek identified nothing for media file %q: %w", localname, errCorruptAsset)
			}
			if ext := normalizeExt(pr.Extension); ext != "" {
				storedExt = ext
			}
			supported = pr.Supported
		}
	}
	key := contentHashKey(storedExt, sum)

	// Already uploaded? Skip the asset-process command and the upload — the common
	// case for an image reused across articles or feeds. (asset-peek still ran, to
	// fix the key extension; it is the cheap probe.) A nil error from Stat
	// PROVES presence, so this is the whole check: absence is fs.ErrNotExist and
	// nothing else is. The size is deliberately not consulted: a zero-byte
	// stored asset is present.
	stored, err := a.st.AssetExists(ctx, key)
	if err != nil {
		return "", fmt.Errorf("check asset %q: %w", key, err)
	}
	if stored {
		slog.Debug("asset already stored, skipping process+upload", "asset", localname, "key", key)
		a.seen.Store(sum, key)
		return key, nil
	}
	slog.Debug("asset store miss, processing+uploading", "asset", localname, "key", key)

	// First time we've seen these bytes: run the configured asset-process command
	// (any processing — e.g. media transcoding) on the file just before upload,
	// unless asset-peek marked the asset unsupported (host it as-is). The key
	// keeps the peek extension (decided before the dedup check), and that
	// extension is what /assets/ serves the object as (spec §3.6): a process
	// extension that disagrees only warns. Fail-soft: a command that errors or
	// emits nothing uploads the original unchanged — under the key of its own
	// type (ownExt), never the one picked for the processed bytes, so no object
	// is stored under an extension its bytes contradict (D102). When the two
	// keys differ, the processed one stays free, so a later run that meets the
	// source processes it again.
	payload := src
	if supported && len(a.proc) > 0 {
		if p, pm, ok := a.runProcess(ctx, full, localname); ok {
			// {output} mode hands back a staging FILE the upload streams from, so
			// it outlives runProcess and removing it is this function's job.
			if p.path != "" {
				defer os.Remove(p.path)
			}
			payload = p
			if pe := normalizeExt(pm.Extension); pe != "" && pe != storedExt {
				slog.Warn("asset-process extension differs from asset-peek; keeping the peek key", "asset", localname, "peek", storedExt, "process", pe)
			}
		} else {
			a.procFailed.Add(1)
			if own := contentHashKey(ownExt(src, path.Ext(localname)), sum); own != key {
				key = own
				stored, err := a.st.AssetExists(ctx, key)
				if err != nil {
					return "", fmt.Errorf("check asset %q: %w", key, err)
				}
				if stored {
					a.seen.Store(sum, key)
					return key, nil
				}
			}
		}
	}

	body, closeBody, err := payload.open()
	if err != nil {
		return "", fmt.Errorf("read asset %q: %w", localname, err)
	}
	defer closeBody()
	if err := a.put(ctx, key, body); err != nil {
		return "", fmt.Errorf("store asset %q: %w", key, err)
	}
	a.seen.Store(sum, key)
	return key, nil
}

// inputToken / outputToken mark where an asset command (process or peek)
// receives the cache file path and (asset-process only) an output path. {input}
// is substituted per arg (e.g. "enc -i {input} --flags"); with no {input} the
// path is appended as the final arg. {output} switches asset-process to file
// mode: drr substitutes a fresh temp path, reads the processed bytes back from
// it, and parses a metadata JSON from stdout. With no {output} the command
// writes processed bytes to stdout.
const (
	inputToken  = "{input}"
	outputToken = "{output}"
)

// buildAssetArgv assembles the argv for an asset command: full is substituted
// for every {input} token (appended as the final arg when no arg carries one),
// and outPath — when non-empty — for every {output} token. It never mutates spec
// (shared across workers). Shared by runProcess and runPeek so the token
// contract lives in one place.
func buildAssetArgv(spec []string, full, outPath string) []string {
	hasInput := false
	argv := make([]string, len(spec))
	for i, f := range spec {
		if strings.Contains(f, inputToken) {
			hasInput = true
		}
		f = strings.ReplaceAll(f, inputToken, full)
		if outPath != "" {
			f = strings.ReplaceAll(f, outputToken, outPath)
		}
		argv[i] = f
	}
	if !hasInput {
		argv = append(argv, full)
	}
	return argv
}

// assetMeta is what an asset-peek or asset-process command reports on stdout
// (JSON). The extension sets (peek) or checks (process) the key's extension,
// which decides the Content-Type /assets/ serves (spec §3.6); peek's mimetype
// feeds only the corrupt-media guard. Other members, such as an "encoding",
// are ignored: /assets/ never sends a Content-Encoding, so an asset-process
// result must be the plain bytes.
type assetMeta struct {
	Mimetype  string `json:"mimetype"`
	Extension string `json:"extension"`
}

// peekResult is the JSON an asset-peek command prints to stdout: the identified
// assetMeta plus whether asset-process supports the file.
type peekResult struct {
	assetMeta
	Supported bool `json:"supported"`
}

// runProcess runs the configured asset-process command on the cache file just
// before upload, returning the processed payload and (in {output} mode) the
// metadata it declared. The cache file path is substituted for every {input}
// token (per arg); with no token it is appended as the final argument. In
// {output} mode (an arg carries {output}) drr substitutes a fresh staging path
// under procDir (<cache-dir>/_processed; OS temp dir when unset) and returns
// THAT FILE as the payload — the upload streams from it, so a transcode's result
// is never slurped into the heap — plus the metadata JSON parsed from stdout;
// otherwise the bytes are read from stdout (no declared metadata). The staging
// file is removed here on every failure path and by the CALLER on success, once
// the upload has read it. stderr is captured, not passed through — a
// transcoder's progress narration would garble drr's own output — and its
// tail rides the error into the warn
// line on failure (see mod.RunCommandTimeout). Fail-soft: it returns ok=false — the
// caller uploads the original unchanged — when the command errors, writes no
// output, or (file mode) prints invalid metadata, so a processing hiccup or an
// unhandled file type never wedges a feed. Runs through mod.RunCommandTimeout
// under procTimeout (--asset-process-timeout, its own much longer bound since
// transcoding can outlast a feed/ingest command), keeping the WaitDelay and
// capped-stdout hardening: a hung transcoder can't wedge the worker and runaway
// output can't OOM it.
func (a *assetFetcher) runProcess(ctx context.Context, full, localname string) (assetPayload, assetMeta, bool) {
	hasOutput := slices.ContainsFunc(a.proc, func(f string) bool { return strings.Contains(f, outputToken) })

	// {output} mode: a fresh staging file the command writes its result to,
	// under <cache-dir>/_processed (procDir; OS temp dir when unset). The
	// source extension is a hint for tools that pick a format from it; drr takes
	// the bytes regardless. Removed on every failure path below and by the caller
	// after a successful upload; a leak from a crash mid-transcode ages out via
	// the cache sweep.
	var outPath string
	keepOutput := false
	if hasOutput {
		if a.procDir != "" {
			if err := os.MkdirAll(a.procDir, 0o700); err != nil {
				slog.Warn("asset-process: create staging dir failed; uploading original", "asset", localname, "err", err)
				return assetPayload{}, assetMeta{}, false
			}
		}
		tmp, err := os.CreateTemp(a.procDir, "drr-asset-*"+path.Ext(localname))
		if err != nil {
			slog.Warn("asset-process: create output file failed; uploading original", "asset", localname, "err", err)
			return assetPayload{}, assetMeta{}, false
		}
		outPath = tmp.Name()
		tmp.Close()
		defer func() {
			if !keepOutput {
				os.Remove(outPath)
			}
		}()
	}

	argv := buildAssetArgv(a.proc, full, outPath)
	// procTimeout <= 0 means unlimited (the default): RunCommandTimeout adds no
	// deadline, so a long media transcode is never capped by a timeout — only run
	// cancellation (SIGINT/SIGTERM) stops it. A positive value bounds the command.
	out, err := mod.RunCommandTimeout(ctx, a.procTimeout, argv[0], argv[1:]...)
	if err != nil {
		slog.Warn("asset-process command failed; uploading original", "asset", localname, "cmd", a.proc[0], "err", err)
		return assetPayload{}, assetMeta{}, false
	}

	if !hasOutput {
		// stdout mode: the processed bytes are stdout; no declared metadata. They
		// are in memory by construction — RunCommandTimeout already collected them.
		if len(out) == 0 {
			slog.Warn("asset-process command produced no output; uploading original", "asset", localname, "cmd", a.proc[0])
			return assetPayload{}, assetMeta{}, false
		}
		// RunCommandTimeout already bounds stdout at 64 MiB for OOM safety; this
		// enforces --max-asset-size, as the {output} path does.
		if a.overCap(int64(len(out)), localname) {
			return assetPayload{}, assetMeta{}, false
		}
		return assetPayload{data: out}, assetMeta{}, true
	}

	// {output} mode: the payload is the staging FILE, metadata JSON from stdout.
	if !a.checkProcOutput(outPath, localname) {
		return assetPayload{}, assetMeta{}, false
	}
	var m assetMeta
	if err := jsonx.Unmarshal(out, &m); err != nil {
		slog.Warn("asset-process metadata JSON invalid; uploading original", "asset", localname, "cmd", a.proc[0], "err", err)
		return assetPayload{}, assetMeta{}, false
	}
	keepOutput = true
	return assetPayload{path: outPath}, m, true
}

// checkProcOutput validates the {output}-mode result file.
// The upload streams from that file instead of slurping it, so what used to be
// checks around the read are checks on an OPEN handle: opening here proves the
// upload's own open will work (that one is a hard error, while every failure in
// this function is fail-soft — the caller uploads the original), and statting
// the handle makes readability and size one observation instead of two racing
// ones. An empty, oversize, or unreadable file fails soft.
func (a *assetFetcher) checkProcOutput(outPath, localname string) bool {
	f, err := os.Open(outPath)
	if err != nil {
		slog.Warn("asset-process: open output failed; uploading original", "asset", localname, "err", err)
		return false
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		slog.Warn("asset-process: stat output failed; uploading original", "asset", localname, "err", err)
		return false
	}
	if a.overCap(fi.Size(), localname) {
		return false
	}
	if fi.Size() == 0 {
		slog.Warn("asset-process produced no output file; uploading original", "asset", localname, "cmd", a.proc[0])
		return false
	}
	return true
}

// overCap is the fail-soft size guard on an asset-process output: the output is
// generated here and isn't download-bounded, so one over --max-asset-size is
// logged and the caller uploads the original instead.
func (a *assetFetcher) overCap(size int64, localname string) bool {
	if a.maxBytes > 0 && size > a.maxBytes {
		slog.Warn("asset-process output exceeds cap; uploading original", "asset", localname, "size", size, "cap", a.maxBytes)
		return true
	}
	return false
}

// runPeek runs the configured asset-peek command on the cache file to identify
// the asset before the dedup check, returning its parsed JSON and ok=true. The
// cache file path is substituted for every {input} token (per arg); with no
// token it is appended as the final arg. Fail-soft: ok=false (the caller falls
// back to the source extension and treats the asset as supported) when the
// command errors or prints invalid JSON, so a peek hiccup never wedges a feed.
// Bounded by procTimeout (--asset-process-timeout, unlimited by default), the same
// as runProcess — the shared --cmd-timeout deliberately does NOT govern asset work.
func (a *assetFetcher) runPeek(ctx context.Context, full, localname string) (peekResult, bool) {
	argv := buildAssetArgv(a.peek, full, "")
	out, err := mod.RunCommandTimeout(ctx, a.procTimeout, argv[0], argv[1:]...)
	if err != nil {
		slog.Warn("asset-peek failed; using source extension", "asset", localname, "cmd", a.peek[0], "err", err)
		return peekResult{}, false
	}
	var pr peekResult
	if err := jsonx.Unmarshal(out, &pr); err != nil {
		slog.Warn("asset-peek JSON invalid; using source extension", "asset", localname, "cmd", a.peek[0], "err", err)
		return peekResult{}, false
	}
	return pr, true
}

// mediaExts is the conservative set of source extensions the corrupt-media
// guard treats as "claims to be media": a file named like these that asset-peek
// cannot identify at all is broken bytes, not a document. Documents and unknown
// extensions stay outside the guard (host-as-is, drr can't judge them).
var mediaExts = map[string]bool{
	".jpg": true, ".jpeg": true, ".png": true, ".gif": true, ".webp": true, ".avif": true,
	".mp4": true, ".webm": true, ".mkv": true, ".mov": true, ".avi": true, ".m4v": true,
	".mp3": true, ".m4a": true, ".ogg": true, ".oga": true, ".opus": true, ".flac": true, ".wav": true,
}

// isMediaExt reports whether ext (leading dot, any case) claims a media format.
func isMediaExt(ext string) bool {
	return mediaExts[strings.ToLower(ext)]
}

// sniffedExts maps the types http.DetectContentType names by a binary
// signature onto the assetMime extensions bytes with that signature may be
// stored under, the canonical one first. Its text verdicts rest on no
// signature (an SVG reads as text/plain or text/xml), so they stay out, and
// the source extension decides there. "audio/mpeg" is Go's verdict for an
// ID3v2 tag, which names no codec: MPEG audio, ADTS AAC and FLAC streams all
// carry it prefixed (MP3's own, so .mp3 leads), while the containers (MP4,
// RIFF, Ogg) open with their own signature, so their extensions contradict it.
var sniffedExts = map[string][]string{
	"image/jpeg":      {".jpg", ".jpeg"},
	"image/png":       {".png"},
	"image/gif":       {".gif"},
	"image/webp":      {".webp"},
	"image/bmp":       {".bmp"},
	"image/x-icon":    {".ico"},
	"audio/mpeg":      {".mp3", ".aac", ".flac"},
	"audio/wave":      {".wav"},
	"application/ogg": {".ogg", ".oga", ".opus"},
	"video/mp4":       {".mp4", ".m4v", ".m4a", ".mov"},
	"video/webm":      {".webm", ".mkv"},
	"application/pdf": {".pdf"},
}

// ownExt is the extension of the original bytes' own type, which keys an
// original that asset-process failed to process (D102): the source
// extension when the bytes' signature agrees with it or names no type in
// sniffedExts, else the canonical extension of the type it names. Go's BMP
// signature is the two bytes "BM", which any text may open with, so that
// verdict stands only over a DIB header (isBMP); otherwise it names nothing.
func ownExt(src assetPayload, srcExt string) string {
	head := src.head()
	ct := http.DetectContentType(head)
	if ct == "image/bmp" && !isBMP(head) {
		return srcExt
	}
	exts := sniffedExts[ct]
	if len(exts) == 0 || slices.Contains(exts, strings.ToLower(srcExt)) {
		return srcExt
	}
	return exts[0]
}

// isBMP reports whether head, which opens with "BM", goes on to a BMP's DIB
// header: the header's size, at offset 14 after the 14-byte file header, is
// one of the sizes the format's header versions define.
func isBMP(head []byte) bool {
	if len(head) < 18 {
		return false
	}
	switch binary.LittleEndian.Uint32(head[14:18]) {
	case 12, 16, 40, 52, 56, 64, 108, 124:
		return true
	}
	return false
}

// normalizeExt returns ext with a leading dot ("webp" -> ".webp"), leaving an
// empty string and an already-dotted extension untouched, so an asset-peek /
// asset-process command may report the extension either way.
func normalizeExt(ext string) string {
	if ext == "" || strings.HasPrefix(ext, ".") {
		return ext
	}
	return "." + ext
}

// contentHashKey derives the relative store key (assets/<2>/<16><ext>) from the
// content hash plus the given extension (leading dot). Content-addressed, so
// identical bytes from any source dedup to one key; the layout is part of the
// API (spec §3.6: /assets/<key>, which the reader resolves against its own
// origin).
func contentHashKey(ext string, sum [32]byte) string {
	h := hex.EncodeToString(sum[:])
	key := assetPrefix + h[:2] + "/" + h[:16] + ext
	// The extension is attacker-influenced — it comes from the marker's cache-file
	// name (path.Ext) or an asset-peek report — so it can carry a hyphen, extra
	// dot, space, query fragment, or non-ASCII. Such a key stores fine but is
	// invisible to expiration's harvest and to `drr asset heal` (both gate on
	// engine.AssetKeyRe), leaking the object forever. Drop the extension when it makes
	// the key un-harvestable; the reader resolves keys literally, so the
	// no-extension key still loads (as application/octet-stream), and the hash
	// portion is always valid hex, so the fallback always matches.
	if !engine.AssetKeyRe.MatchString(key) {
		key = assetPrefix + h[:2] + "/" + h[:16]
	}
	return key
}
