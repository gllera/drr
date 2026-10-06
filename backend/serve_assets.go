package main

import (
	"errors"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path"
	"strings"

	"drr/engine"
)

// assetMime is spec §3.6's fixed Content-Type table: srr's Caddy allowlist
// (avif … vtt) with explicit types, looked up by the key's lower-cased
// extension. Anything else is application/octet-stream, so neither the host's
// mime database nor content sniffing ever picks a type (the x.es →
// text/javascript trap).
var assetMime = map[string]string{
	".avif": "image/avif", ".webp": "image/webp", ".png": "image/png", ".jpg": "image/jpeg",
	".jpeg": "image/jpeg", ".gif": "image/gif", ".svg": "image/svg+xml", ".ico": "image/x-icon",
	".bmp": "image/bmp", ".tif": "image/tiff", ".tiff": "image/tiff", ".heic": "image/heic",
	".mp4": "video/mp4", ".m4v": "video/mp4", ".webm": "video/webm", ".mov": "video/quicktime",
	".mkv": "video/x-matroska", ".mp3": "audio/mpeg", ".m4a": "audio/mp4", ".aac": "audio/aac",
	".ogg": "audio/ogg", ".oga": "audio/ogg", ".opus": "audio/ogg", ".wav": "audio/wav",
	".flac": "audio/flac", ".pdf": "application/pdf", ".htm": "text/html; charset=utf-8",
	".html": "text/html; charset=utf-8", ".xml": "application/xml",
	".txt": "text/plain; charset=utf-8", ".vtt": "text/vtt; charset=utf-8",
}

// assetContentType is the Content-Type /assets/ serves key with: assetMime's
// entry for the key's lower-cased extension, else application/octet-stream.
// `drr asset heal --dry-run` reports it too.
func assetContentType(key string) string {
	if ct, ok := assetMime[strings.ToLower(path.Ext(key))]; ok {
		return ct
	}
	return "application/octet-stream"
}

// assetHandler is GET/HEAD /assets/<key> (spec §2.6 item 2, §3.6), behind
// hostGuard only: the browser loads assets as images, media and documents,
// so the API's fetch-only rule does not apply (D15). It runs no query.
// engine.AssetPath validates the key (anything AssetKeyRe refuses is 404) and
// joins it onto the data dir the process's store opened, never a re-resolved
// one. Every answer carries Content-Security-Policy: sandbox and nosniff; a
// served file also gets its type from assetMime and private, immutable
// caching (D59), set before http.ServeContent — which answers Range, If-Range
// and If-Modified-Since, and never sniffs a type already set. The validator
// is the file's mtime, since `drr asset heal` rewrites a key in place.
func assetHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "sandbox")
		h.Set("X-Content-Type-Options", "nosniff")
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			h.Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		st, err := openStore(r.Context())
		if err != nil {
			slog.Error("asset: open store", "path", r.URL.Path, "error", err)
			http.Error(w, "store unavailable", http.StatusInternalServerError)
			return
		}
		key := strings.TrimPrefix(r.URL.Path, "/")
		p, err := engine.AssetPath(st.Dir(), key)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		f, err := os.Open(p)
		if errors.Is(err, fs.ErrNotExist) {
			http.NotFound(w, r)
			return
		}
		if err != nil {
			slog.Error("asset: open", "key", key, "error", err)
			http.Error(w, "asset unreadable", http.StatusInternalServerError)
			return
		}
		defer f.Close()
		fi, err := f.Stat()
		if err != nil || !fi.Mode().IsRegular() {
			http.NotFound(w, r)
			return
		}
		h.Set("Content-Type", assetContentType(key))
		h.Set("Cache-Control", "private, max-age=31536000, immutable")
		http.ServeContent(w, r, "", fi.ModTime(), f)
	})
}
