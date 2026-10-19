package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"
)

var testShell = fstest.MapFS{
	"index.html":            {Data: []byte("<!doctype html><title>reader</title>")},
	"other.html":            {Data: []byte("<!doctype html><title>other</title>")},
	"frontend.0123abcd.js":  {Data: []byte("console.log(1)")},
	"frontend.0123abcd.css": {Data: []byte("body{}")},
	"sw.89abcdef.js":        {Data: []byte("self.x=1")},
	"icon-192.0a1b2c3d.png": {Data: []byte("\x89PNG\r\n")},
	"manifest.webmanifest":  {Data: []byte("{}")},
	"robots.txt":            {Data: []byte("User-agent: *")},
}

func shellReq(t *testing.T, h http.Handler, method, target string, hdr map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, target, nil)
	req.Host = "localhost:8089"
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// Spec §2.6 item 5: every shell file's headers come from tested Go code.
func TestShellHeaders(t *testing.T) {
	setupTestDB(t)
	h := newMuxFS(testShell)
	const noCache = "no-cache, must-revalidate"
	const immutable = "public, max-age=31536000, immutable"
	for _, tc := range []struct {
		path, ctype, cache, csp, body string
	}{
		{"/", "text/html; charset=utf-8", noCache, readerCSPHeader, "reader"},
		{"/index.html", "text/html; charset=utf-8", noCache, readerCSPHeader, "reader"},
		{"/manifest.webmanifest", "application/manifest+json", noCache, "", "{}"},
		{"/sw.89abcdef.js", "text/javascript; charset=utf-8", noCache, "", "self.x"},
		{"/frontend.0123abcd.js", "text/javascript; charset=utf-8", immutable, "", "console"},
		{"/frontend.0123abcd.css", "text/css; charset=utf-8", immutable, "", "body"},
		{"/icon-192.0a1b2c3d.png", "image/png", immutable, "", "PNG"},
		{"/robots.txt", "text/plain; charset=utf-8", noCache, "", "User-agent"},
	} {
		rec := shellReq(t, h, http.MethodGet, tc.path, nil)
		if rec.Code != http.StatusOK {
			t.Errorf("GET %s = %d, want 200", tc.path, rec.Code)
			continue
		}
		hd := rec.Header()
		if got := hd.Get("Content-Type"); got != tc.ctype {
			t.Errorf("%s Content-Type = %q, want %q", tc.path, got, tc.ctype)
		}
		if got := hd.Get("Cache-Control"); got != tc.cache {
			t.Errorf("%s Cache-Control = %q, want %q", tc.path, got, tc.cache)
		}
		if got := hd.Get("Content-Security-Policy"); got != tc.csp {
			t.Errorf("%s CSP = %q, want %q", tc.path, got, tc.csp)
		}
		if got := hd.Get("X-Content-Type-Options"); got != "nosniff" {
			t.Errorf("%s nosniff = %q", tc.path, got)
		}
		if !strings.Contains(rec.Body.String(), tc.body) {
			t.Errorf("%s body = %q, want it to contain %q", tc.path, rec.Body.String(), tc.body)
		}
	}
	// The reader hosts the management dialogs (design §4.6), so it refuses
	// framing: the header policy carries frame-ancestors, and the legacy header
	// says the same for browsers that read only that one.
	if got := shellReq(t, h, http.MethodGet, "/index.html", nil).Header().Get("X-Frame-Options"); got != "DENY" {
		t.Errorf("index.html X-Frame-Options = %q, want DENY", got)
	}
	// "/" serves the index bytes in place: no redirect.
	if rec := shellReq(t, h, http.MethodGet, "/index.html", nil); rec.Header().Get("Location") != "" {
		t.Errorf("/index.html redirected to %q", rec.Header().Get("Location"))
	}
}

// Spec §2.6 item 2: non-API routes are GET/HEAD only.
func TestShellMethodNotAllowed(t *testing.T) {
	setupTestDB(t)
	h := newMuxFS(testShell)
	for _, tc := range []struct{ method, path string }{
		{http.MethodPost, "/"}, {http.MethodPut, "/index.html"}, {http.MethodDelete, "/other.html"},
		{http.MethodPost, "/frontend.0123abcd.js"}, {http.MethodPatch, "/nope"}, {http.MethodPost, "/mcp"},
	} {
		rec := shellReq(t, h, tc.method, tc.path, nil)
		if rec.Code != http.StatusMethodNotAllowed {
			t.Errorf("%s %s = %d, want 405", tc.method, tc.path, rec.Code)
		}
		if got := rec.Header().Get("Allow"); got != "GET, HEAD" {
			t.Errorf("%s %s Allow = %q, want \"GET, HEAD\"", tc.method, tc.path, got)
		}
	}
	if rec := shellReq(t, h, http.MethodHead, "/index.html", nil); rec.Code != http.StatusOK || rec.Body.Len() != 0 {
		t.Errorf("HEAD /index.html = %d with %d body bytes, want 200 and none", rec.Code, rec.Body.Len())
	}
}

// The shell is flat: a nested or traversal path never reaches a file.
func TestShellRejectsNestedAndTraversalPaths(t *testing.T) {
	setupTestDB(t)
	h := newMuxFS(testShell)
	// Each path answers exactly: 404, or net/http's 307 to the cleaned path,
	// which is then a shell file (200) or nothing (404). drr.db is never
	// served.
	for p, want := range map[string]struct {
		code     int
		location string
		then     int
	}{
		"/../drr.db":         {http.StatusTemporaryRedirect, "/drr.db", http.StatusNotFound},
		"/%2e%2e/index.html": {http.StatusNotFound, "", 0},
		"/a/index.html":      {http.StatusNotFound, "", 0},
		"/missing.js":        {http.StatusNotFound, "", 0},
		"/.":                 {http.StatusTemporaryRedirect, "/", http.StatusOK},
		"/mcp":               {http.StatusNotFound, "", 0},
		"//index.html":       {http.StatusTemporaryRedirect, "/index.html", http.StatusOK},
	} {
		rec := shellReq(t, h, http.MethodGet, p, nil)
		loc := rec.Result().Header.Get("Location")
		if rec.Code != want.code || loc != want.location {
			t.Errorf("GET %s = %d Location %q, want %d Location %q", p, rec.Code, loc, want.code, want.location)
			continue
		}
		if want.location != "" {
			if next := shellReq(t, h, http.MethodGet, loc, nil); next.Code != want.then {
				t.Errorf("GET %s → %s = %d, want %d", p, loc, next.Code, want.then)
			}
		}
	}
}

// §2.6 items 0–2: the shell is behind the loopback-Host guard but NOT the
// fetch-only rule, which applies to /api/* alone.
func TestShellGuards(t *testing.T) {
	setupTestDB(t)
	h := newMuxFS(testShell)
	for _, dest := range []string{"document", "script", "style", "image", "serviceworker", "manifest", "empty"} {
		rec := shellReq(t, h, http.MethodGet, "/index.html", map[string]string{"Sec-Fetch-Dest": dest, "Sec-Fetch-Mode": "navigate"})
		if rec.Code != http.StatusOK {
			t.Errorf("shell with Sec-Fetch-Dest %s = %d, want 200", dest, rec.Code)
		}
	}
	req := httptest.NewRequest(http.MethodGet, "/index.html", nil)
	req.Host = "evil.example.com"
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Errorf("shell with non-loopback Host = %d, want 403", rec.Code)
	}
}
