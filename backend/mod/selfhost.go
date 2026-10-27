package mod

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"golang.org/x/net/html"
)

// #selfhost downloads an item's remote <img>/<video>/<audio> media into the
// fetch run's shared cache dir and rewrites each reference to a "#"-marker, so
// the end-of-pipeline upload step (main.Feed.fetch -> RewriteAttrs ->
// assetFetcher.UploadCacheRef) peeks, converts via DRR_ASSET_PROCESS, and
// content-hash uploads it to assets/. The mod itself stores/converts nothing.
//
// Place it AFTER #default (recipe pipe ["#default", "#selfhost"]): it then downloads
// only sanitizer-approved media, and its markers (incl. <video poster>) never
// round-trip through #sanitize. Network-bound, so it honours the fetch context.
//
// Fail-open per asset (unless the fetch context is done, which returns its
// error, D102): a bad URL, non-2xx, oversize, SSRF-blocked dial, or write
// error leaves the original remote URL in place (WARN). It is a no-op when the
// fetch context carries no cache dir (drr preview).
//
// Parameters tune the per-asset fetch (defaults below): "timeout" (Go duration)
// and "maxbody" (byte size). A malformed/unknown parameter is a hard error.
//
//	#selfhost timeout=10m maxbody=128MiB
const (
	selfhostTimeout   = 10 * time.Minute
	selfhostMaxBody   = 128 << 20
	selfhostUserAgent = "Mozilla/5.0 (compatible; drr/1.0; +media-self-host)"
)

// MaxAssetSize is the self-hosted-object size cap in bytes (--max-asset-size),
// set by main before the fetch run. #selfhost enforces it HERE, at download: a
// body exceeding it is left as its remote URL (fail-open), so the cap is spent
// before the bytes hit disk and the upload step can trust the cache file without
// re-checking. It clamps the per-pipeline maxbody (the effective download cap is
// min(maxbody, MaxAssetSize)). Zero means unset (only maxbody applies).
var MaxAssetSize int64

func init() {
	RegisterDOM("selfhost", func(p Params) (DOMProcessor, error) {
		timeout, err := p.Duration("timeout", selfhostTimeout)
		if err != nil {
			return nil, err
		}
		pipeMax, err := p.Bytes("maxbody", selfhostMaxBody)
		if err != nil {
			return nil, err
		}
		if err := p.only("timeout", "maxbody"); err != nil {
			return nil, err
		}
		// The process's one SSRF-guarded client (safeClient): media URLs come
		// from attacker-controlled feed content, so dials to
		// private/loopback/link-local addresses are refused.
		client := safeClient()
		return func(ctx context.Context, i *RawItem, body *html.Node) (bool, error) {
			// The self-host object cap is enforced at download: clamp the download
			// limit to it so an over-cap asset is never written to the cache (the
			// upload step trusts whatever lands there).
			maxBody := pipeMax
			if MaxAssetSize > 0 {
				maxBody = min(maxBody, MaxAssetSize)
			}

			// One walk, two sources of outcomes (D176): a download into
			// the run's cache dir, or, in a replay, the recording's outcome for
			// the URL (a marker rewrites it as a download would, a miss keeps
			// it and is noted, an unrecorded URL is kept and reported).
			var outcome func(val string) (marker string, ok bool, miss string)
			if tape := TapeFrom(ctx); tape != nil {
				outcome = func(val string) (string, bool, string) {
					if _, ok := ParseHTTPURL(val); !ok {
						return "", false, ""
					}
					marker, miss, recorded := tape.Selfhost(val)
					if !recorded {
						tape.Unrecorded("selfhost " + val)
						return "", false, ""
					}
					return marker, marker != "", miss
				}
			} else {
				cacheDir := cacheDirFromContext(ctx)
				if cacheDir == "" {
					// No run cache dir (preview): nothing to download into
					// and no uploader downstream. Leave content as-is.
					return false, nil
				}
				outcome = func(val string) (string, bool, string) {
					marker, ok, miss := downloadToCache(ctx, client, cacheDir, val, timeout, maxBody)
					// Report the outcome (never the bytes) of each media URL; a
					// done context is no outcome.
					if rec := RecorderFrom(ctx); rec != nil && ctx.Err() == nil && (ok || miss != "") {
						rec.Selfhost(val, marker, miss)
					}
					return marker, ok, miss
				}
			}

			misses := map[string]int{}
			changed, err := walkNode(body, mediaAttrs, func(val string) (string, bool, error) {
				marker, ok, miss := outcome(val)
				if !ok {
					if miss != "" {
						misses[miss]++
					}
					// A done fetch context (shutdown, abort) is not a failed
					// asset: stop, so the cycle records nothing (D102).
					if cerr := ctx.Err(); cerr != nil {
						return "", false, cerr
					}
				}
				return marker, ok, nil // fail-open: ok=false leaves the URL
			})
			if cerr := ctx.Err(); cerr != nil {
				return false, cerr
			}
			if err != nil {
				// Unreachable while fn is fail-open (it never errors), but kept so
				// a future fatal condition degrades to "keep the remote URLs"
				// rather than failing the whole feed.
				slog.Log(ctx, LogLevel(ctx), "selfhost: content rewrite failed; keeping original", "link", i.Link, "err", err, "feed", logFeed(ctx))
			}
			if note := selfhostNote(misses); note != "" {
				i.AddNote("#selfhost", NoteSelfhostKept, note)
			}
			return changed, nil
		}, nil
	})
}

// downloadToCache fetches an absolute http(s) media URL into cacheDir under a
// URL-hashed filename and returns the "#<filename>" marker the upload step
// consumes. It returns ("", false) — leaving the original value — for any
// non-fatal condition (relative/non-http ref, fetch failure, non-2xx, oversize,
// write error), so one bad asset never fails the item. A file already present
// for the URL is reused (download dedup; upload dedup is UploadCacheRef's).
func downloadToCache(ctx context.Context, client *http.Client, cacheDir, rawURL string, timeout time.Duration, maxBody int64) (marker string, ok bool, miss string) {
	_, ok = ParseHTTPURL(rawURL)
	if !ok {
		return "", false, "" // relative assets/ keys, #fragments, data: — not ours
	}

	marker = selfhostMarker(rawURL)
	full := filepath.Join(cacheDir, marker[1:])

	// URL-level download cache: a URL already fetched (this run or a prior one)
	// is reused as-is. Refresh its mtime so the post-cycle age-based cache
	// sweep (sweepAssetCache) never deletes a file a live feed still consumes.
	if _, err := os.Stat(full); err == nil {
		now := time.Now()
		if err := os.Chtimes(full, now, now); err != nil {
			slog.Debug("selfhost: touch cached file", "file", full, "err", err)
		}
		return marker, true, ""
	}

	cctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(cctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return "", false, "network error"
	}
	req.Header.Set("User-Agent", selfhostUserAgent)

	resp, err := client.Do(req)
	if err != nil {
		slog.Log(ctx, LogLevel(ctx), "selfhost: download failed; keeping remote URL", "url", rawURL, "err", err, "feed", logFeed(ctx))
		if ctx.Err() != nil {
			return "", false, "" // a done context is not a miss
		}
		return "", false, "network error"
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		slog.Log(ctx, LogLevel(ctx), "selfhost: non-2xx; keeping remote URL", "url", rawURL, "status", resp.StatusCode, "feed", logFeed(ctx))
		return "", false, fmt.Sprintf("HTTP %d", resp.StatusCode)
	}

	// LimitReader to maxBody+1 so an over-cap body is detected (n > maxBody) and
	// rejected rather than silently truncated and stored.
	if miss := streamToCacheFile(ctx, full, io.LimitReader(resp.Body, maxBody+1), maxBody); miss != "" {
		return "", false, miss
	}
	return marker, true, ""
}

// selfhostName is the cache filename of a media URL: 16 hex of its hash plus
// a clean extension.
func selfhostName(rawURL, urlPath string) string {
	sum := sha256.Sum256([]byte(rawURL))
	return hex.EncodeToString(sum[:8]) + cleanExt(urlPath)
}

// selfhostMarker is the "#"-marker downloadToCache returns for a URL.
func selfhostMarker(rawURL string) string {
	u, ok := ParseHTTPURL(rawURL)
	if !ok {
		return ""
	}
	return "#" + selfhostName(rawURL, u.Path)
}

// selfhostNote is the note's reason for the media #selfhost kept remote:
// "kept N remote media (R1 ×n1, R2 ×n2)", reasons by count descending, then
// by name (D172). "" when there is none.
func selfhostNote(misses map[string]int) string {
	if len(misses) == 0 {
		return ""
	}
	reasons := slices.Collect(maps.Keys(misses))
	slices.SortFunc(reasons, func(a, b string) int {
		return cmp.Or(cmp.Compare(misses[b], misses[a]), cmp.Compare(a, b))
	})
	total := 0
	parts := make([]string, 0, len(reasons))
	for _, r := range reasons {
		total += misses[r]
		parts = append(parts, fmt.Sprintf("%s ×%d", r, misses[r]))
	}
	return fmt.Sprintf("kept %d remote media (%s)", total, strings.Join(parts, ", "))
}

// streamToCacheFile spools r to a temp file in full's directory and atomically
// renames it onto full. Returns false (removing the temp file) on an over-cap
// body (n > maxBody) or any IO error, so the caller leaves the original URL.
// The temp file shares full's directory so the rename is intra-directory and
// atomic; a cancelled/failed download never leaves a partial file at full.
func streamToCacheFile(ctx context.Context, full string, r io.Reader, maxBody int64) string {
	tmp, err := os.CreateTemp(filepath.Dir(full), ".selfhost-*")
	if err != nil {
		slog.Log(ctx, LogLevel(ctx), "selfhost: temp create failed", "err", err, "feed", logFeed(ctx))
		return "write error"
	}
	tmpName := tmp.Name()
	n, copyErr := io.Copy(tmp, r)
	closeErr := tmp.Close()
	if copyErr != nil || closeErr != nil || n > maxBody {
		os.Remove(tmpName)
		if n > maxBody {
			slog.Log(ctx, LogLevel(ctx), "selfhost: asset over size cap; keeping remote URL", "max", maxBody, "feed", logFeed(ctx))
		} else {
			// A genuine IO failure (mid-body reset, flush error): fail-open like
			// the rest of the module, but never silently — ops needs to know why
			// an asset wasn't self-hosted.
			slog.Log(ctx, LogLevel(ctx), "selfhost: cache write failed; keeping remote URL", "copy_err", copyErr, "close_err", closeErr, "feed", logFeed(ctx))
		}
		if n > maxBody {
			return "too large"
		}
		return "write error"
	}
	if err := os.Rename(tmpName, full); err != nil {
		os.Remove(tmpName)
		slog.Log(ctx, LogLevel(ctx), "selfhost: rename failed", "err", err, "feed", logFeed(ctx))
		return "write error"
	}
	return ""
}

// cleanExt returns the URL path's extension when it is a short, clean
// alphanumeric extension (2-6 chars incl. the dot), else "". A query-laden or
// extension-less URL yields ""; asset-peek/asset-process identify the real type
// by bytes regardless, so the cache extension is only a hint.
func cleanExt(p string) string {
	ext := path.Ext(p)
	if len(ext) < 2 || len(ext) > 6 {
		return ""
	}
	for _, r := range ext[1:] {
		alnum := r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9'
		if !alnum {
			return ""
		}
	}
	return strings.ToLower(ext)
}
