package main

import (
	"bytes"
	"io/fs"
	"net/http"
	"path"
	"regexp"
	"strings"
	"time"
)

// readerCSP is the reader page's Content-Security-Policy (spec §2.6 item 5).
// Go is its source of truth; the <meta> in frontend/src/index.html must stay
// byte-identical (TestReaderCSPMatchesIndexHTML).
const readerCSP = "script-src 'self'; object-src 'none'; base-uri 'none'"

// readerCSPHeader is the policy sent as a header on index.html: readerCSP plus
// frame-ancestors 'none', which a <meta> CSP cannot carry. The reader hosts the
// management dialogs (design §4.6), which drive a mutating API with the
// operator's session, so it refuses framing as admin.html did.
const readerCSPHeader = readerCSP + "; frame-ancestors 'none'"

// shellHashedRe is a content-hashed bundle file name (frontend.0123abcd.js).
var shellHashedRe = regexp.MustCompile(`^[^/]+\.[0-9a-f]{8,}\.[a-z0-9]+$`)

// shellHandler serves the embedded reader shell (spec §2.2, §2.6
// items 2 and 5): GET/HEAD only, a flat file set (no directories, no SPA
// fallback — routing is in the URL hash), per-file Content-Type from a fixed
// table, and per-file caching: content-hashed files are immutable; the pages,
// the PWA manifest and the service worker (hashed, but it must revalidate so
// an update is noticed) are no-cache.
func shellHandler(files fs.FS) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		name := strings.TrimPrefix(r.URL.Path, "/")
		if name == "" {
			name = "index.html"
		}
		if strings.Contains(name, "/") || !fs.ValidPath(name) || name == "." {
			http.NotFound(w, r)
			return
		}
		b, err := fs.ReadFile(files, name)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		h := w.Header()
		ctype, ok := shellMime[strings.ToLower(path.Ext(name))]
		if !ok {
			ctype = "application/octet-stream"
		}
		h.Set("Content-Type", ctype)
		h.Set("X-Content-Type-Options", "nosniff")
		if shellHashedRe.MatchString(name) && !strings.HasPrefix(name, "sw.") {
			h.Set("Cache-Control", "public, max-age=31536000, immutable")
		} else {
			h.Set("Cache-Control", "no-cache, must-revalidate")
		}
		if name == "index.html" {
			h.Set("Content-Security-Policy", readerCSPHeader)
			h.Set("X-Frame-Options", "DENY")
		}
		http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(b))
	})
}
