package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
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
	"drr/mod"
	"drr/store"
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

// assetFetcher uploads files into the store backend under a content-hash key,
// returning the relative key. The same key for given bytes makes uploads
// overwrite-safe and idempotent: it backs the end-of-pipeline self-hosting step
// (see UploadCacheRef).
type assetFetcher struct {
	be store.Backend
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
	// cmd_fetch.go; a zero value (the default) means UNLIMITED — no deadline,
	// bounded only by run cancellation.
	procTimeout time.Duration

	// procDir is the staging dir for asset-process {output} files —
	// <cache-dir>/_processed, set by cmd_fetch.go alongside baseCtx/sem. Big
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

	// hashed memoizes resolved cache-file path -> (content hash, size) for this
	// run, in FRONT of hashSource: seen/corruptSeen key on the hash, so without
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
	// DRR_ASSET_WORKERS in cmd_fetch.go (cap >= 1).
	sem chan struct{}

	// baseCtx is the run/shutdown context the singleflight body runs under (set in
	// cmd_fetch.go). It is deliberately decoupled from any single feed's errgroup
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

// assetPrefix is the reserved store prefix for self-hosted media, analogous to
// idx/ and data/. The frontend resolves keys under this prefix against the
// pack base. Also shared by rewriteAssetURLs (CDN-prefixing) and
// absolutizeContent; the engine's key harvesting (engine.AssetKeys) keeps its
// own copy beside engine.AssetKeyRe.
const assetPrefix = "assets/"

// newAssetFetcher builds the run's asset uploader. maxKB caps a single stored
// object's size. procCmd (asset-process) is the optional command run per asset
// to process its bytes — split on whitespace, empty disabling it. The optional
// asset-peek command is assigned to the returned fetcher's peek field by the
// caller (cmd_fetch), before workers run. See runProcess / runPeek for the
// {input}/{output} token contract.
func newAssetFetcher(be store.Backend, maxKB int, procCmd string) *assetFetcher {
	return &assetFetcher{
		be:       be,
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

// sniffLen is what http.DetectContentType reads; no more is ever consulted.
const sniffLen = 512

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
	size int64  // the stored size either way
}

// open returns the reader AtomicPut writes from, plus its closer. The file form
// hands over an *os.File, an io.ReadSeeker: the S3 backend's request signing and
// the SDK's own retries rewind it exactly as they rewind a bytes.Reader.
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

// sniffType classifies the payload by its own leading bytes
// (http.DetectContentType — the algorithm net/http serves files with). Only the
// no-peek Content-Type fallback in resolveAndUpload calls it.
func (p assetPayload) sniffType() (string, error) {
	head := p.data
	if p.path != "" {
		f, err := os.Open(p.path)
		if err != nil {
			return "", err
		}
		defer f.Close()
		buf := make([]byte, sniffLen)
		n, err := io.ReadFull(f, buf)
		if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
			return "", err
		}
		head = buf[:n]
	}
	if len(head) > sniffLen {
		head = head[:sniffLen]
	}
	return http.DetectContentType(head), nil
}

// sniffedMediaType returns ct when it is an INERT type safe to stamp on a
// self-hosted asset, else "". Sniffing is the zero-config fallback (see
// resolveAndUpload) and is deliberately not authority to serve just anything:
// the asset store is a separate origin a reader loads media from, so a sniffed
// text/html would turn an attacker-influenced `a href` marker into a
// script-execution surface on the store's own domain, where the
// application/octet-stream default is a download and nothing more. Media, ogg
// containers and PDFs cover every case the fallback exists for.
func sniffedMediaType(ct string) string {
	base, _, _ := strings.Cut(ct, ";")
	base = strings.TrimSpace(base)
	switch {
	case strings.HasPrefix(base, "image/"), strings.HasPrefix(base, "video/"), strings.HasPrefix(base, "audio/"):
		return ct
	case base == "application/ogg", base == "application/pdf":
		return ct
	}
	return ""
}

// hashSource hashes the cache file's bytes — the asset's identity — and, when it
// is small enough to be worth one read, keeps them as the upload payload. A
// bigger file is hashed streaming and re-opened at upload; the two reads see the
// same bytes because a cache file is written once, before anything references
// it, and never rewritten in place. statSize is the Lstat size, a hint for the
// keep-or-stream decision only — the hash and the payload size come from the
// read itself.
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
		return assetPayload{data: keep.buf, size: n}, sum, nil
	}
	return assetPayload{path: full, size: n}, sum, nil
}

// hashedSource is the hashed memo's value: a cache file's content hash and
// size — enough to re-synthesize a streaming assetPayload without re-reading
// the file (the same form hashSource returns for anything past
// assetInMemoryMax, so the upload path treats the two identically).
type hashedSource struct {
	sum  [32]byte
	size int64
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

// UploadCacheRef resolves localname inside cacheDir and uploads the file to the
// store under a key derived from the ORIGINAL file's content hash, returning
// that key. It backs the end-of-pipeline upload step (inlined in feed.fetch):
// an out-of-repo ingest fetcher downloads files into the run's shared cache dir
// and refers to them by relative path in item content; SRR owns the assets/ key
// (sha256 of the source bytes, so identical content from any source dedups) and
// the upload, so the fetcher needs no store credentials.
//
// The dedup key hashes the SOURCE bytes (so an asset already in the store is
// returned without re-running asset-process or the upload), but its extension
// comes from asset-peek when configured — the probe that predicts the
// post-process format and runs before the existence check. On a miss the
// asset-process command (if configured, and the asset is peek-supported)
// processes the file just before upload.
//
// Guards (localname comes from item content, which may be attacker-influenced):
// the resolved path must stay within cacheDir (no "..", no symlinked escape) and
// must be a regular file. The asset size cap is NOT checked here — it is enforced
// at download by whoever fetched the file (#selfhost / external ingest), so the
// cache file is trusted; only the asset-process output keeps a fail-soft guard.
//
// The second return is the bytes this call actually added to the store (the Put
// payload): 0 on a memo/store dedup hit, and 0 for singleflight followers — only
// the leader call that ran the upload reports them. No caller charges them: the
// fetch write phase charges a feed's AssetBytes from the stat of the own keys
// its committed articles reference (D3), so bytes uploaded for a discarded
// record charge nobody, and a key found already stored is still charged.
func (a *assetFetcher) UploadCacheRef(ctx context.Context, cacheDir, localname string) (string, int64, error) {
	if localname == "" {
		return "", 0, fmt.Errorf("empty asset reference: %w", errNotAsset)
	}

	full := filepath.Join(cacheDir, filepath.FromSlash(localname))

	// Reject symlinks and non-regular files outright (Lstat does not follow the
	// final component).
	fi, err := os.Lstat(full)
	if err != nil {
		return "", 0, fmt.Errorf("stat asset %q: %w: %w", localname, errNotAsset, err)
	}
	if !fi.Mode().IsRegular() {
		return "", 0, fmt.Errorf("asset %q is not a regular file: %w", localname, errNotAsset)
	}

	// Containment: resolve symlinks on both sides and confirm the file stays
	// under the cache dir, so neither a "../" reference nor a symlinked path
	// component can point the upload at an arbitrary file.
	root, err := a.cacheRoot(cacheDir)
	if err != nil {
		return "", 0, fmt.Errorf("resolve cache dir: %w", err)
	}
	real, err := filepath.EvalSymlinks(full)
	if err != nil {
		return "", 0, fmt.Errorf("resolve asset %q: %w", localname, err)
	}
	if rel, err := filepath.Rel(root, real); err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", 0, fmt.Errorf("asset %q escapes cache dir: %w", localname, errNotAsset)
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
		h := v.(hashedSource)
		src, sum = assetPayload{path: full, size: h.size}, h.sum
	} else if src, sum, err = hashSource(full, localname, fi.Size()); err != nil {
		return "", 0, err
	} else {
		a.hashed.Store(full, hashedSource{sum: sum, size: src.size})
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
		return cached.(string), 0, nil
	}
	// Same short-circuit for a source already declined as corrupt media: skip the
	// repeat peek subprocess but still return the sentinel so the caller declines
	// this reference (and WARNs) exactly as it would on the first.
	if _, bad := a.corruptSeen.Load(sum); bad {
		return "", 0, fmt.Errorf("peek previously identified nothing for media file %q: %w", localname, errCorruptAsset)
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
	// uploaded is written only when THIS call's closure runs — i.e. this call is
	// the singleflight leader (followers' closures never execute, so their var
	// stays 0). The channel receive below orders the read after the write, and
	// the wave shares the key but the byte count is reported exactly once.
	var uploaded int64
	ch := a.flight.DoChan(string(sum[:]), func() (any, error) {
		select {
		case a.sem <- struct{}{}:
		case <-a.baseCtx.Done():
			return nil, a.baseCtx.Err()
		}
		defer func() { <-a.sem }()
		a.active.Add(1)
		defer func() { a.active.Add(-1); a.done.Add(1) }()
		key, n, err := a.resolveAndUpload(a.baseCtx, full, localname, src, sum)
		uploaded = n
		return key, err
	})
	// A follower whose own feed is cancelling bails here without waiting on the
	// leader (and without ever taking a slot); the leader's body still completes
	// and caches the result for the next wave.
	select {
	case res := <-ch:
		if res.Err != nil {
			return "", 0, res.Err
		}
		return res.Val.(string), uploaded, nil
	case <-ctx.Done():
		return "", 0, ctx.Err()
	}
}

// resolveAndUpload is the single-flighted body of UploadCacheRef: it identifies
// the asset (asset-peek), checks the store for the content-hash key, and — on a
// miss — runs asset-process and uploads, memoizing the resolved key. full is the
// validated cache-file path, src the source payload (its bytes when they were
// small enough to keep, else the path to stream from), sum their hash.
// Concurrent UploadCacheRef calls for the same sum share one invocation (see
// flight). The second return is the size of the payload it Put (0 on a store
// hit), which UploadCacheRef reports to its leader call.
func (a *assetFetcher) resolveAndUpload(ctx context.Context, full, localname string, src assetPayload, sum [32]byte) (string, int64, error) {
	// asset-peek (if configured) identifies the asset up front — before the dedup
	// check — so the key reflects the post-process format while dedup still keys
	// on the source bytes. It sets the stored extension (a transcoded asset then
	// carries its true output extension), its Content-Type/-Encoding, and whether
	// asset-process should run at all (supported). Fail-soft: a peek error or
	// invalid JSON falls back to the source extension and leaves the asset
	// supported (asset-process runs if configured).
	storedExt := path.Ext(localname)
	supported := true
	var meta store.ObjectMeta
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
				return "", 0, fmt.Errorf("peek identified nothing for media file %q: %w", localname, errCorruptAsset)
			}
			if ext := normalizeExt(pr.Extension); ext != "" {
				storedExt = ext
			}
			supported = pr.Supported
			meta = pr.objectMeta()
		}
	}
	key := contentHashKey(storedExt, sum)

	// Already uploaded? Skip the asset-process command and the upload — the common
	// case for an image reused across articles or feeds. (asset-peek still ran, to
	// fix the key extension; it is the cheap probe.) A nil error from Stat now
	// PROVES presence, so this is the whole check: absence is fs.ErrNotExist and
	// nothing else is. The size is deliberately not consulted — a zero-byte
	// stored asset and an HTTP store that omits Content-Length both report 0 and
	// are both present. That ambiguity is what used to force a second,
	// body-carrying Get on EVERY first upload of every asset; it is gone.
	stored, err := store.Exists(ctx, a.be, key)
	if err != nil {
		return "", 0, fmt.Errorf("check asset %q: %w", key, err)
	}
	if stored {
		slog.Debug("asset already stored, skipping process+upload", "asset", localname, "key", key)
		a.seen.Store(sum, key)
		return key, 0, nil
	}
	slog.Debug("asset store miss, processing+uploading", "asset", localname, "key", key)

	// First time we've seen these bytes: run the configured asset-process command
	// (any processing — e.g. media transcoding) on the file just before upload,
	// unless asset-peek marked the asset unsupported (host it as-is). In {output}
	// mode the command declares the result's Content-Type/-Encoding — the actual
	// result, so it wins over peek's prediction. The key keeps the peek extension
	// (decided before the dedup check); a process extension that disagrees only
	// warns. Fail-soft: a command that errors or emits nothing uploads the
	// original unchanged.
	payload := src
	if supported && len(a.proc) > 0 {
		if p, pm, ok := a.runProcess(ctx, full, localname); ok {
			// {output} mode hands back a staging FILE the upload streams from, so
			// it outlives runProcess and removing it is this function's job.
			if p.path != "" {
				defer os.Remove(p.path)
			}
			payload = p
			if pm.Mimetype != "" || pm.Encoding != "" {
				meta = pm.objectMeta()
			}
			if pe := normalizeExt(pm.Extension); pe != "" && pe != storedExt {
				slog.Warn("asset-process extension differs from asset-peek; keeping the peek key", "asset", localname, "peek", storedExt, "process", pe)
			}
		} else {
			a.procFailed.Add(1)
		}
	}

	// Content-Type: asset-peek and asset-process stay the single source of truth
	// wherever they are configured — a peek-configured install behaves exactly as
	// before, including when the peek fails soft and declares nothing. With NO
	// peek command AND nothing declared, the object used to fall to the backend's
	// application/octet-stream default, i.e. a zero-config install served every
	// self-hosted image as a download. Sniff the payload's own leading bytes
	// instead, adopting the answer only for inert types (sniffedMediaType).
	if len(a.peek) == 0 && meta.ContentType == "" {
		if ct, err := payload.sniffType(); err != nil {
			slog.Warn("asset content-type sniff failed; using the store default", "asset", localname, "err", err)
		} else if mt := sniffedMediaType(ct); mt != "" {
			meta.ContentType = mt
		}
	}

	body, closeBody, err := payload.open()
	if err != nil {
		return "", 0, fmt.Errorf("read asset %q: %w", localname, err)
	}
	defer closeBody()
	if err := a.be.AtomicPut(ctx, key, body, meta); err != nil {
		return "", 0, fmt.Errorf("store asset %q: %w", key, err)
	}
	a.seen.Store(sum, key)
	return key, payload.size, nil
}

// inputToken / outputToken mark where an asset command (process or peek)
// receives the cache file path and (asset-process only) an output path. {input}
// is substituted per arg (e.g. "enc -i {input} --flags"); with no {input} the
// path is appended as the final arg. {output} switches asset-process to file
// mode: SRR substitutes a fresh temp path, reads the processed bytes back from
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

// assetMeta is the type/encoding an asset-peek or asset-process command reports
// on stdout (JSON): it feeds the stored object's Content-Type/-Encoding and, for
// peek, the key extension.
type assetMeta struct {
	Mimetype  string `json:"mimetype"`
	Extension string `json:"extension"`
	Encoding  string `json:"encoding"`
}

// objectMeta maps the reported type/encoding onto the store's response-header
// metadata (the field-name translation lives here, not at each call site).
func (m assetMeta) objectMeta() store.ObjectMeta {
	return store.ObjectMeta{ContentType: m.Mimetype, ContentEncoding: m.Encoding}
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
// {output} mode (an arg carries {output}) SRR substitutes a fresh staging path
// under procDir (<cache-dir>/_processed; OS temp dir when unset) and returns
// THAT FILE as the payload — the upload streams from it, so a transcode's result
// is never slurped into the heap — plus the metadata JSON parsed from stdout;
// otherwise the bytes are read from stdout (no declared metadata). The staging
// file is removed here on every failure path and by the CALLER on success, once
// the upload has read it (never unlinked while open: Windows is a release target).
// stderr is captured, not passed through — a transcoder's progress narration
// would garble srr's own output — and its tail rides the error into the warn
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
	// source extension is a hint for tools that pick a format from it; SRR takes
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
		// Same fail-soft size guard as the {output} path (checkProcOutput): the
		// process output is generated here and isn't download-bounded, so an
		// over-cap result uploads the original instead. (RunCommandTimeout already
		// bounds stdout at 64 MiB for OOM safety; this enforces --max-asset-size.)
		if a.maxBytes > 0 && int64(len(out)) > a.maxBytes {
			slog.Warn("asset-process output exceeds cap; uploading original", "asset", localname, "size", len(out), "cap", a.maxBytes)
			return assetPayload{}, assetMeta{}, false
		}
		return assetPayload{data: out, size: int64(len(out))}, assetMeta{}, true
	}

	// {output} mode: the payload is the staging FILE, metadata JSON from stdout.
	size, ok := a.checkProcOutput(outPath, localname)
	if !ok {
		return assetPayload{}, assetMeta{}, false
	}
	var m assetMeta
	if err := json.Unmarshal(out, &m); err != nil {
		slog.Warn("asset-process metadata JSON invalid; uploading original", "asset", localname, "cmd", a.proc[0], "err", err)
		return assetPayload{}, assetMeta{}, false
	}
	keepOutput = true
	return assetPayload{path: outPath, size: size}, m, true
}

// checkProcOutput validates the {output}-mode result file and returns its size.
// The upload streams from that file instead of slurping it, so what used to be
// checks around the read are checks on an OPEN handle: opening here proves the
// upload's own open will work (that one is a hard error, while every failure in
// this function is fail-soft — the caller uploads the original), and statting
// the handle makes readability and size one observation instead of two racing
// ones. An empty, oversize, or unreadable file fails soft.
func (a *assetFetcher) checkProcOutput(outPath, localname string) (int64, bool) {
	f, err := os.Open(outPath)
	if err != nil {
		slog.Warn("asset-process: open output failed; uploading original", "asset", localname, "err", err)
		return 0, false
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		slog.Warn("asset-process: stat output failed; uploading original", "asset", localname, "err", err)
		return 0, false
	}
	if a.maxBytes > 0 && fi.Size() > a.maxBytes {
		slog.Warn("asset-process output exceeds cap; uploading original", "asset", localname, "size", fi.Size(), "cap", a.maxBytes)
		return 0, false
	}
	if fi.Size() == 0 {
		slog.Warn("asset-process produced no output file; uploading original", "asset", localname, "cmd", a.proc[0])
		return 0, false
	}
	return fi.Size(), true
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
	if err := json.Unmarshal(out, &pr); err != nil {
		slog.Warn("asset-peek JSON invalid; using source extension", "asset", localname, "cmd", a.peek[0], "err", err)
		return peekResult{}, false
	}
	return pr, true
}

// mediaExts is the conservative set of source extensions the corrupt-media
// guard treats as "claims to be media": a file named like these that asset-peek
// cannot identify at all is broken bytes, not a document. Documents and unknown
// extensions stay outside the guard (host-as-is, srr can't judge them).
var mediaExts = map[string]bool{
	".jpg": true, ".jpeg": true, ".png": true, ".gif": true, ".webp": true, ".avif": true,
	".mp4": true, ".webm": true, ".mkv": true, ".mov": true, ".avi": true, ".m4v": true,
	".mp3": true, ".m4a": true, ".ogg": true, ".oga": true, ".opus": true, ".flac": true, ".wav": true,
}

// isMediaExt reports whether ext (leading dot, any case) claims a media format.
func isMediaExt(ext string) bool {
	return mediaExts[strings.ToLower(ext)]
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
// writer↔reader contract (the frontend resolves keys under assetPrefix against
// the pack base).
func contentHashKey(ext string, sum [32]byte) string {
	h := hex.EncodeToString(sum[:])
	key := assetPrefix + h[:2] + "/" + h[:16] + ext
	// The extension is attacker-influenced — it comes from the marker's cache-file
	// name (path.Ext) or an asset-peek report — so it can carry a hyphen, extra
	// dot, space, query fragment, or non-ASCII. Such a key stores fine but is
	// invisible to expiration's harvest and to `drr asset heal` (both gate on
	// engine.AssetKeyRe), leaking the object forever. Drop the extension when it makes
	// the key un-harvestable; the frontend resolves keys literally, so the
	// no-extension key still renders (S3 carries the peek Content-Type regardless,
	// and the hash portion is always valid hex, so the fallback always matches).
	if !engine.AssetKeyRe.MatchString(key) {
		key = assetPrefix + h[:2] + "/" + h[:16]
	}
	return key
}
