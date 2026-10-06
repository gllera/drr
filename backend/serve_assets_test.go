package main

import (
	"bytes"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"drr/engine"
)

// putAssetFile writes body as the test store's file for key and returns key.
func putAssetFile(t *testing.T, key string, body []byte) string {
	t.Helper()
	st, err := openStore(ctx)
	if err != nil {
		t.Fatal(err)
	}
	p, err := engine.AssetPath(st.Dir(), key)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, body, 0o640); err != nil {
		t.Fatal(err)
	}
	return key
}

// assetReq sends method /path through the full mux with a loopback Host.
func assetReq(t *testing.T, method, target string, hdr map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, target, nil)
	req.Host = "localhost"
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	newMuxFS(testShell).ServeHTTP(rec, req)
	return rec
}

// specMime is spec §3.6's table as design §4.4 writes it, 31 pairs, kept
// apart from assetMime so a wrong or an extra entry there fails the test.
var specMime = map[string]string{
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

// Spec §3.6: the type comes from the fixed table by the key's lower-cased
// extension and nothing else — no host mime database, no sniffing — so x.es,
// x.JS, x.exe and an extensionless HTML-looking file are all octet-stream.
// Every asset is sandboxed, nosniff, private and immutable (D59), and never
// carries the admin CSP.
func TestAssetContentTypes(t *testing.T) {
	setupTestDB(t)
	if len(specMime) != 31 || !maps.Equal(assetMime, specMime) {
		t.Errorf("assetMime differs from spec §3.6's 31 pairs:\n got %v\nwant %v", assetMime, specMime)
	}
	html := []byte("<!doctype html><html><script>alert(1)</script></html>")
	cases := map[string]string{
		".es":  "application/octet-stream",
		".JS":  "application/octet-stream",
		".js":  "application/octet-stream",
		".exe": "application/octet-stream",
		".PNG": "image/png",
		".Svg": "image/svg+xml",
		".PDF": "application/pdf",
		"":     "application/octet-stream",
	}
	for ext, ct := range specMime {
		cases[ext] = ct
	}
	n := 0
	for ext, want := range cases {
		n++
		key := putAssetFile(t, fmt.Sprintf("assets/ab/%016x%s", n, ext), html)
		rec := assetReq(t, "GET", "/"+key, nil)
		if rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), html) {
			t.Errorf("GET /%s = %d (%d bytes), want 200 and the file", key, rec.Code, rec.Body.Len())
		}
		for k, v := range map[string]string{
			"Content-Type":            want,
			"Content-Security-Policy": "sandbox",
			"X-Content-Type-Options":  "nosniff",
			"Cache-Control":           "private, max-age=31536000, immutable",
		} {
			if got := rec.Result().Header.Get(k); got != v {
				t.Errorf("GET /%s: %s = %q, want %q", key, k, got, v)
			}
		}
		if rec.Result().Header.Get("X-Frame-Options") != "" || rec.Result().Header.Get("Referrer-Policy") != "" {
			t.Errorf("GET /%s carries the API header set: %v", key, rec.Result().Header)
		}
	}
}

// http.ServeContent answers Range (206 with Content-Range) and HEAD (no body)
// with the asset headers already set.
func TestAssetRangeAndHead(t *testing.T) {
	setupTestDB(t)
	key := putAssetFile(t, "assets/0a/0123456789abcdef.mp4", []byte("0123456789"))
	rec := assetReq(t, "GET", "/"+key, map[string]string{"Range": "bytes=2-5"})
	if rec.Code != http.StatusPartialContent || rec.Body.String() != "2345" || rec.Result().Header.Get("Content-Range") != "bytes 2-5/10" ||
		rec.Result().Header.Get("Content-Type") != "video/mp4" || rec.Result().Header.Get("Content-Security-Policy") != "sandbox" {
		t.Errorf("Range bytes=2-5 = %d %q %v", rec.Code, rec.Body, rec.Result().Header)
	}
	rec = assetReq(t, "HEAD", "/"+key, nil)
	if rec.Code != http.StatusOK || rec.Body.Len() != 0 || rec.Result().Header.Get("Content-Length") != "10" {
		t.Errorf("HEAD = %d, %d body bytes, Content-Length %q", rec.Code, rec.Body.Len(), rec.Result().Header.Get("Content-Length"))
	}
}

// Only a key AssetKeyRe accepts, naming a regular file under assets/, is ever
// served. Each path's exact outcome: 404 from the handler, or the mux's 307
// to the cleaned path (which is then the shell's, or a valid asset's). No
// answer ever carries drr.db's bytes.
func TestAssetRefusals(t *testing.T) {
	setupTestDB(t)
	putAssetFile(t, "assets/ab/0123456789abcdef.png", []byte("png"))
	st, err := openStore(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(st.Dir(), "assets", "ab", "0123456789abcdee.png"), 0o750); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		path     string
		want     int
		location string
	}{
		{"/assets/", http.StatusNotFound, ""},
		{"/assets/ab", http.StatusNotFound, ""},
		{"/assets/ab/0123456789abcdef", http.StatusNotFound, ""},       // no such file
		{"/assets/ab/0123456789abcdee.png", http.StatusNotFound, ""},   // a directory
		{"/assets/AB/0123456789abcdef.png", http.StatusNotFound, ""},   // upper-case hex
		{"/assets/ab/0123456789abcdef.png/", http.StatusNotFound, ""},  // nested
		{"/assets/ab/0123456789abcdef.png/x", http.StatusNotFound, ""}, // nested
		{"/assets/drr.db", http.StatusNotFound, ""},
		{"/assets/packs/0.gz", http.StatusNotFound, ""},
		{"/assets/%2e%2e/drr.db", http.StatusNotFound, ""},
		{"/assets/..%2Fdrr.db", http.StatusNotFound, ""},
		{"/assets/ab%2F..%2F..%2Fdrr.db", http.StatusNotFound, ""},
		{"/assets/ab/0123456789abcdef.png%00", http.StatusNotFound, ""},
		{"/assets", http.StatusTemporaryRedirect, "/assets/"},
		{"/assets/../drr.db", http.StatusTemporaryRedirect, "/drr.db"},
		{"/assets/ab/../../drr.db", http.StatusTemporaryRedirect, "/drr.db"},
		{"/assets//ab/0123456789abcdef.png", http.StatusTemporaryRedirect, "/assets/ab/0123456789abcdef.png"},
	} {
		rec := assetReq(t, "GET", c.path, nil)
		if rec.Code != c.want || rec.Result().Header.Get("Location") != c.location {
			t.Errorf("GET %s = %d Location %q, want %d %q", c.path, rec.Code, rec.Result().Header.Get("Location"), c.want, c.location)
		}
		if c.want == http.StatusNotFound && (rec.Result().Header.Get("Content-Security-Policy") != "sandbox" ||
			rec.Result().Header.Get("X-Content-Type-Options") != "nosniff") {
			t.Errorf("GET %s: a 404 without the asset header set: %v", c.path, rec.Result().Header)
		}
		if strings.Contains(rec.Body.String(), "SQLite format") {
			t.Fatalf("GET %s served drr.db", c.path)
		}
	}
	if rec := assetReq(t, "GET", "/drr.db", nil); rec.Code != http.StatusNotFound {
		t.Errorf("the redirect target /drr.db = %d, want the shell's 404", rec.Code)
	}
}

// /assets/* is GET/HEAD only: anything else is 405 with Allow, text/plain,
// and still sandboxed.
func TestAssetMethods(t *testing.T) {
	setupTestDB(t)
	key := putAssetFile(t, "assets/ab/0123456789abcdef.png", []byte("png"))
	for _, m := range []string{"POST", "PUT", "DELETE", "PATCH"} {
		rec := assetReq(t, m, "/"+key, nil)
		if rec.Code != http.StatusMethodNotAllowed || rec.Result().Header.Get("Allow") != "GET, HEAD" ||
			!strings.HasPrefix(rec.Result().Header.Get("Content-Type"), "text/plain") ||
			rec.Result().Header.Get("Content-Security-Policy") != "sandbox" {
			t.Errorf("%s /%s = %d %v", m, key, rec.Code, rec.Result().Header)
		}
	}
}
