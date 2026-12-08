package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"drr/engine"
	"drr/internal/jsonx"
	"drr/webui"
)

// doReq sends body as JSON, labelled the way the reader's apiRequest labels
// every body it sends.
func doReq(t *testing.T, h http.Handler, method, target, body string) *httptest.ResponseRecorder {
	t.Helper()
	contentType := ""
	if body != "" {
		contentType = "application/json"
	}
	return doRawReq(t, h, method, target, contentType, body)
}

// doRawReq is doReq with the Content-Type spelled out ("" sends none): the
// non-JSON bodies (an OPML import) and the media-type checks themselves.
func doRawReq(t *testing.T, h http.Handler, method, target, contentType, body string) *httptest.ResponseRecorder {
	t.Helper()
	var r io.Reader
	if body != "" {
		r = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, target, r)
	req.Host = "localhost"
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func seedFeed(t *testing.T, db *testDB, ch *Feed) {
	t.Helper()
	if err := db.AddFeed(ch); err != nil {
		t.Fatalf("AddFeed: %v", err)
	}
}

// serve answers two route families behind the Host guard: the embedded
// reader shell at "/" (GET/HEAD only, so any other method is 405) and
// the admin API under /api/. There is no HTTP MCP transport — MCP is stdio
// (`drr mcp`) only — so /mcp is just a missing shell file.
func TestServeRoutesShellAndAPI(t *testing.T) {
	setupTestDB(t)
	h := newMuxFS(testShell)
	for _, tc := range []struct {
		method, path string
		want         int
	}{
		{http.MethodGet, "/", http.StatusOK},
		{http.MethodGet, "/index.html", http.StatusOK},
		{http.MethodGet, "/mcp", http.StatusNotFound},
		{http.MethodPost, "/mcp", http.StatusMethodNotAllowed},
		{http.MethodDelete, "/mcp", http.StatusMethodNotAllowed},
		{http.MethodGet, "/api/overview", http.StatusOK},
		{http.MethodGet, "/api/nope", http.StatusNotFound},
		// drr store check's route (D25): a POST, never a GET.
		{http.MethodPost, "/api/store/check", http.StatusOK},
		{http.MethodGet, "/api/store/check", http.StatusMethodNotAllowed},
		// srr's retired routes stay gone: the generation bump (the manifest
		// counter has no drr equivalent) and the pack inspector.
		{http.MethodPost, "/api/gen/bump", http.StatusNotFound},
		{http.MethodGet, "/api/inspect", http.StatusNotFound},
	} {
		rec := doReq(t, h, tc.method, tc.path, "")
		if rec.Code != tc.want {
			t.Errorf("%s %s = %d, want %d (%s)", tc.method, tc.path, rec.Code, tc.want, rec.Body)
		}
	}
}

// A malformed JSON body is rejected with 400 by every mutating handler that
// decodes one (the shared decodeJSON seam): feeds save and recipe put.
// decodeJSON runs before any DB scope, so a bad body never touches state.
func TestServeMalformedJSONBodyRejected(t *testing.T) {
	setupTestDB(t)
	stubPassthroughResolve(t)
	for _, tc := range []struct{ method, path string }{
		{"POST", "/api/feeds"},
		{"PUT", "/api/recipes/x"},
	} {
		rec := doReq(t, newMux(), tc.method, tc.path, `{bad`)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s %s with malformed body = %d, want 400 (%s)", tc.method, tc.path, rec.Code, rec.Body)
		}
	}
}

// A JSON body must say it is JSON. A plain HTML form submits only
// text/plain, application/x-www-form-urlencoded or multipart/form-data, and a
// text/plain form can carry a body that parses as JSON — so a route that
// decoded whatever arrived could be driven by a form. Every JSON-body route
// answers anything but application/json with 415, before touching the store
// or running a probe.
func TestServeJSONBodyRequiresJSONContentType(t *testing.T) {
	setupTestDB(t)
	stubPassthroughResolve(t)
	marker := filepath.Join(t.TempDir(), "ran")
	probe := probeBody(t, map[string]any{"url": "https://x.example/f", "ingest": "touch " + marker})
	routes := []struct{ method, path, body string }{
		{"POST", "/api/feeds", `{"title":"T","url":"https://x.example/feed"}`},
		{"PUT", "/api/feeds/0", `{"title":"T","url":"https://x.example/feed"}`},
		{"POST", "/api/feeds/apply", `[{"title":"T","url":"https://x.example/feed"}]`},
		{"PUT", "/api/recipes/x", `{"pipe":["#sanitize"]}`},
		{"PUT", "/api/dedup", `{"days":14}`},
		{"POST", "/api/preview", probe},
		{"POST", "/api/resolve", probe},
	}
	for _, rt := range routes {
		for _, ct := range []string{
			"",
			"text/plain",
			"text/plain;charset=UTF-8",
			"application/x-www-form-urlencoded",
			"multipart/form-data; boundary=x",
			"application/jsonx",
			"application/json, text/plain",
		} {
			rec := doRawReq(t, newMux(), rt.method, rt.path, ct, rt.body)
			if rec.Code != http.StatusUnsupportedMediaType {
				t.Errorf("%s %s with Content-Type %q = %d, want 415 (%s)", rt.method, rt.path, ct, rec.Code, rec.Body)
			}
		}
	}
	if _, err := os.Stat(marker); err == nil {
		t.Error("a probe ran its ingest command on a non-JSON body")
	}
	var ov overviewView
	if err := jsonx.Unmarshal(doReq(t, newMux(), "GET", "/api/overview", "").Body.Bytes(), &ov); err != nil {
		t.Fatal(err)
	}
	if _, ok := ov.Recipes["x"]; len(ov.Feeds) != 0 || ok || ov.DedupDays != defaultDedupDays {
		t.Errorf("a non-JSON body changed the store: %+v", ov)
	}
}

// The check is on the media type alone: parameters ride along and the type
// is case-insensitive.
func TestServeJSONContentTypeParametersAndCase(t *testing.T) {
	setupTestDB(t)
	for i, ct := range []string{
		"application/json",
		"application/json; charset=utf-8",
		"application/json;charset=UTF-8",
		"Application/JSON",
	} {
		rec := doRawReq(t, newMux(), "PUT", "/api/dedup", ct, fmt.Sprintf(`{"days":%d}`, 10+i))
		if rec.Code != http.StatusOK {
			t.Errorf("Content-Type %q = %d, want 200 (%s)", ct, rec.Code, rec.Body)
		}
	}
}

// A JSON body is one JSON value and nothing after it. A streaming decoder
// stops at the end of the first value, so a route reading through one would
// act on that value and drop whatever followed — a second value, or garbage —
// with a 200, where `srr feed apply` rejects the same input. Every JSON-body
// route answers 400 instead, before touching the store or running a probe.
func TestServeJSONBodyRejectsTrailingData(t *testing.T) {
	setupTestDB(t)
	stubPassthroughResolve(t)
	if rec := doReq(t, newMux(), "POST", "/api/feeds", `{"title":"Keep","url":"https://keep.example/feed"}`); rec.Code != http.StatusOK {
		t.Fatalf("seed = %d (%s)", rec.Code, rec.Body)
	}
	marker := filepath.Join(t.TempDir(), "ran")
	probe := probeBody(t, map[string]any{"url": "https://x.example/f", "ingest": "touch " + marker})
	routes := []struct{ method, path, body string }{
		{"POST", "/api/feeds", `{"title":"T","url":"https://x.example/feed"}`},
		{"PUT", "/api/feeds/0", `{"title":"T","url":"https://keep.example/feed"}`},
		{"POST", "/api/feeds/apply", `{"title":"T","url":"https://x.example/feed"}`},
		{"POST", "/api/feeds/apply", `[{"title":"T","url":"https://x.example/feed"}]`},
		{"PUT", "/api/recipes/x", `{"pipe":["#sanitize"]}`},
		{"PUT", "/api/dedup", `{"days":14}`},
		{"POST", "/api/preview", probe},
		{"POST", "/api/resolve", probe},
	}
	before := doReq(t, newMux(), "GET", "/api/overview", "").Body.String()
	for _, rt := range routes {
		// "}" and "]" are the stray closers a check for "is another value
		// coming?" would read as the end of an enclosing one.
		for _, tail := range []string{"\n" + rt.body, " trailing-garbage", "}", "]"} {
			rec := doReq(t, newMux(), rt.method, rt.path, rt.body+tail)
			if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "decode request body") {
				t.Errorf("%s %s with %q after the value = %d (%s), want 400 from the decode", rt.method, rt.path, tail, rec.Code, rec.Body)
			}
		}
	}
	if _, err := os.Stat(marker); err == nil {
		t.Error("a probe ran its ingest command on a body with trailing data")
	}
	if after := doReq(t, newMux(), "GET", "/api/overview", "").Body.String(); after != before {
		t.Errorf("a body with trailing data changed the store:\nbefore %s\nafter  %s", before, after)
	}
}

// Whitespace after the value is not data: a body ending in a newline, as a
// file sent with `curl --data-binary @feeds.json` usually does, is accepted
// on every JSON-body route.
func TestServeJSONBodyAllowsTrailingWhitespace(t *testing.T) {
	setupTestDB(t)
	stubPassthroughResolve(t)
	allowLoopback(t)
	probe := probeBody(t, map[string]any{"url": rssServer(t)})
	// Each pass creates feeds under its own URLs: a second create of one URL
	// is refused (D4), which is not what this test is about.
	for i, tail := range []string{"\n", " \t\r\n"} {
		for _, rt := range []struct{ method, path, body string }{
			{"POST", "/api/feeds", fmt.Sprintf(`{"title":"T","url":"https://x%d.example/feed"}`, i)},
			{"PUT", "/api/feeds/0", `{"title":"U","url":"https://x0.example/feed"}`},
			{"POST", "/api/feeds/apply", fmt.Sprintf(`{"title":"A","url":"https://a%d.example/feed"}`, i)},
			{"POST", "/api/feeds/apply", fmt.Sprintf(`[{"title":"B","url":"https://b%d.example/feed"}]`, i)},
			{"PUT", "/api/recipes/x", `{"pipe":["#sanitize"]}`},
			{"PUT", "/api/dedup", `{"days":14}`},
			{"POST", "/api/preview", probe},
			{"POST", "/api/resolve", probe},
		} {
			if rec := doReq(t, newMux(), rt.method, rt.path, rt.body+tail); rec.Code != http.StatusOK {
				t.Errorf("%s %s with %q after the value = %d, want 200 (%s)", rt.method, rt.path, tail, rec.Code, rec.Body)
			}
		}
	}
}

// A JSON body names each member once and is valid UTF-8 (D95). A lenient
// decoder takes the last of two "url"s and turns bad bytes into U+FFFD, so a
// body can mean one thing to whatever reads its first member and another to
// drr. Every JSON-body route answers 400 from the decode instead, nested
// members of an apply array included, before touching the store or running
// a probe.
func TestServeJSONBodyRejectsDuplicateNamesAndInvalidUTF8(t *testing.T) {
	setupTestDB(t)
	stubPassthroughResolve(t)
	if rec := doReq(t, newMux(), "POST", "/api/feeds", `{"title":"Keep","url":"https://keep.example/feed"}`); rec.Code != http.StatusOK {
		t.Fatalf("seed = %d (%s)", rec.Code, rec.Body)
	}
	marker := filepath.Join(t.TempDir(), "ran")
	probe := probeBody(t, map[string]any{"url": "https://x.example/f", "ingest": "touch " + marker})
	// The duplicate comes first, so a decoder that keeps the last one runs
	// the probe's real ingest command.
	dupProbe := `{"ingest":"true",` + probe[1:]
	badProbe := strings.Replace(probe, "x.example", "x\xff.example", 1)
	for _, rt := range []struct{ method, path, body string }{
		{"POST", "/api/feeds", `{"title":"T","url":"https://x.example/feed","url":"https://y.example/feed"}`},
		{"POST", "/api/feeds", "{\"title\":\"T\xff\",\"url\":\"https://x.example/feed\"}"},
		{"PUT", "/api/feeds/0", `{"title":"T","title":"U","url":"https://keep.example/feed"}`},
		{"PUT", "/api/feeds/0", "{\"title\":\"\xc3\",\"url\":\"https://keep.example/feed\"}"},
		{"POST", "/api/feeds/apply", `{"title":"T","url":"https://x.example/feed","title":"U"}`},
		{"POST", "/api/feeds/apply", `[{"title":"T","url":"https://x.example/feed","url":"https://y.example/feed"}]`},
		{"POST", "/api/feeds/apply", "[{\"title\":\"T\",\"url\":\"https://x.example/feed\xff\"}]"},
		{"PUT", "/api/recipes/x", `{"pipe":["#sanitize"],"pipe":["#minify"]}`},
		{"PUT", "/api/recipes/x", "{\"pipe\":[\"#sanitize\xff\"]}"},
		{"PUT", "/api/dedup", `{"days":14,"days":15}`},
		// Bad bytes in a member no field reads are still bad bytes.
		{"PUT", "/api/dedup", "{\"days\":14,\"note\":\"\xff\"}"},
		{"POST", "/api/preview", dupProbe},
		{"POST", "/api/preview", badProbe},
		{"POST", "/api/resolve", dupProbe},
		{"POST", "/api/resolve", badProbe},
	} {
		rec := doReq(t, newMux(), rt.method, rt.path, rt.body)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "decode request body") {
			t.Errorf("%s %s %q = %d (%s), want 400 from the decode", rt.method, rt.path, rt.body, rec.Code, rec.Body)
		}
	}
	if _, err := os.Stat(marker); err == nil {
		t.Error("a probe ran its ingest command on a body with a duplicate member")
	}
	var ov overviewView
	if err := jsonx.Unmarshal(doReq(t, newMux(), "GET", "/api/overview", "").Body.Bytes(), &ov); err != nil {
		t.Fatal(err)
	}
	if len(ov.Feeds) != 1 || ov.Feeds[0].Title != "Keep" || ov.Feeds[0].URL != "https://keep.example/feed" {
		t.Errorf("a refused body changed the feeds: %+v", ov.Feeds)
	}
	if _, ok := ov.Recipes["x"]; ok {
		t.Error("a refused body created its recipe")
	}
}

func TestServeHostGuardRejectsNonLoopback(t *testing.T) {
	h := newMux()
	req := httptest.NewRequest("GET", "/api/overview", nil)
	req.Host = "evil.example.com"
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("non-loopback Host = %d, want 403", rec.Code)
	}
}

func TestServeHostGuardRejectsCrossOrigin(t *testing.T) {
	h := newMux()
	req := httptest.NewRequest("GET", "/api/overview", nil)
	req.Host = "localhost"
	req.Header.Set("Origin", "http://evil.example.com")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("cross-origin = %d, want 403", rec.Code)
	}
}

// A GUI served through a Host-rewriting reverse proxy (one that rewrites Host
// to the loopback address, docs/SELF-HOSTING.md) presents a loopback Host but
// the browser's real, non-loopback Origin on every mutation. The browser-set
// Sec-Fetch-Site header
// distinguishes the GUI's own requests (same-origin) from a CSRF attacker's
// (cross-site), so only the former may bypass the loopback-Origin requirement.
func TestServeHostGuardProxiedOrigin(t *testing.T) {
	setupTestDB(t)
	for _, tc := range []struct {
		fetchSite string
		want      int
	}{
		{"same-origin", http.StatusOK},
		{"cross-site", http.StatusForbidden},
		{"same-site", http.StatusForbidden},
		{"", http.StatusForbidden},
	} {
		h := newMux()
		req := httptest.NewRequest("GET", "/api/overview", nil)
		req.Host = "localhost:8088"
		req.Header.Set("Origin", "https://srr.example.com")
		if tc.fetchSite != "" {
			req.Header.Set("Sec-Fetch-Site", tc.fetchSite)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != tc.want {
			t.Errorf("Sec-Fetch-Site %q = %d, want %d", tc.fetchSite, rec.Code, tc.want)
		}
	}
}

// Sec-Fetch-Site must not weaken the Host check: a DNS-rebinding page IS
// same-origin from the browser's perspective, but its Host is the attacker's
// hostname — the guard rejects it regardless of fetch metadata.
func TestServeHostGuardRebindingDespiteSameOrigin(t *testing.T) {
	h := newMux()
	req := httptest.NewRequest("GET", "/api/overview", nil)
	req.Host = "evil.example.com:8088"
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("rebound Host with same-origin fetch metadata = %d, want 403", rec.Code)
	}
}

// Markup can make a browser request a same-origin URL with no script at all:
// an <img>/<video>/<audio> src, a stylesheet, a frame, a form post. Through the
// Host-rewriting proxy such a request presents a loopback Host and, being a
// GET or same-origin, nothing the Origin check refuses — the same shape as the
// reader's own calls. Fetch metadata tells them apart: the reader and its
// management dialogs reach the API only through fetch(), whose destination is
// "empty", and the one navigation the API answers is the Export download.
// A request carrying no Sec-Fetch-Dest at all (curl, MCP, an older browser)
// keeps passing. The rule guards /api/* alone: the shell is loaded as markup.
func TestServeHostGuardFetchDestination(t *testing.T) {
	setupTestDB(t)
	for _, tc := range []struct {
		method, target, dest string
		want                 int
	}{
		{"GET", "/api/overview", "image", http.StatusForbidden},
		{"GET", "/api/overview", "script", http.StatusForbidden},
		{"GET", "/api/overview", "style", http.StatusForbidden},
		{"GET", "/api/overview", "video", http.StatusForbidden},
		{"GET", "/api/overview", "iframe", http.StatusForbidden},
		{"GET", "/api/overview", "document", http.StatusForbidden},
		{"POST", "/api/feeds", "document", http.StatusForbidden}, // a form post
		{"POST", "/api/feeds", "iframe", http.StatusForbidden},   // a form posted into a frame
		{"GET", "/api/export", "image", http.StatusForbidden},
		{"GET", "/api/export", "iframe", http.StatusForbidden},
		{"POST", "/api/export", "document", http.StatusForbidden},
		{"GET", "/api/export/x", "document", http.StatusForbidden},
		{"GET", "/api/store/check", "image", http.StatusForbidden},
		{"POST", "/api/store/check", "document", http.StatusForbidden}, // a form post

		{"GET", "/api/overview", "empty", http.StatusOK},
		{"GET", "/api/overview", "", http.StatusOK},
		{"GET", "/api/export", "document", http.StatusOK},
		{"GET", "/api/export?format=json", "document", http.StatusOK},
		{"HEAD", "/api/export", "document", http.StatusOK},

		// The rule is /api/*-only: the browser legitimately loads the shell
		// as a document, its scripts and its images.
		{"GET", "/index.html", "document", http.StatusOK},
		{"GET", "/index.html", "script", http.StatusOK},
		{"GET", "/index.html", "image", http.StatusOK},
		{"GET", "/frontend.0123abcd.js", "document", http.StatusOK},
		{"GET", "/frontend.0123abcd.js", "script", http.StatusOK},
		{"GET", "/frontend.0123abcd.js", "image", http.StatusOK},
	} {
		req := httptest.NewRequest(tc.method, tc.target, nil)
		req.Host = "localhost:8088"
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		if tc.method != http.MethodGet && tc.method != http.MethodHead {
			req.Header.Set("Origin", "https://srr.example.com")
		}
		if tc.dest != "" {
			req.Header.Set("Sec-Fetch-Dest", tc.dest)
		}
		rec := httptest.NewRecorder()
		// testShell carries the shell rows' files (the stub has neither).
		newMuxFS(testShell).ServeHTTP(rec, req)
		if rec.Code != tc.want {
			t.Errorf("%s %s with Sec-Fetch-Dest %q = %d, want %d (%s)", tc.method, tc.target, tc.dest, rec.Code, tc.want, rec.Body)
		}
	}
}

// The guard runs before any handler: an image pointed at a probe route must
// not get as far as the ingest command it names.
func TestServeHostGuardImageCannotRunProbe(t *testing.T) {
	setupTestDB(t)
	marker := filepath.Join(t.TempDir(), "ran")
	q := url.Values{"url": {"https://x.example/f"}, "ingest": {"touch " + marker}}
	for _, path := range []string{"/api/preview", "/api/resolve"} {
		req := httptest.NewRequest(http.MethodGet, path+"?"+q.Encode(), nil)
		req.Host = "localhost:8088"
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		req.Header.Set("Sec-Fetch-Dest", "image")
		rec := httptest.NewRecorder()
		newMux().ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Errorf("image GET %s = %d, want 403 (%s)", path, rec.Code, rec.Body)
		}
		if _, err := os.Stat(marker); err == nil {
			t.Fatalf("image GET %s ran its ingest command", path)
		}
	}
}

// Destination "empty" is not fetch() alone: markup reaches it too — an
// <a ping> (a POST, on a click) and a <link rel=prefetch> — in mode "no-cors".
// fetch() and the reader's keepalive PUT run in mode "cors" ("same-origin" if a
// caller ever asks for it), and the Export download is a "navigate". The
// headers are what Chrome sends for each.
func TestServeHostGuardFetchMode(t *testing.T) {
	setupTestDB(t)
	for _, tc := range []struct {
		name, method, target, dest, mode, contentType, body string
		want                                                int
	}{
		{"a ping", "POST", "/api/fetch?id=1", "empty", "no-cors", "text/ping", "PING", http.StatusForbidden},
		{"a prefetch", "GET", "/api/overview", "empty", "no-cors", "", "", http.StatusForbidden},

		{"fetch()", "GET", "/api/overview", "empty", "cors", "", "", http.StatusOK},
		{"fetch() same-origin mode", "GET", "/api/overview", "empty", "same-origin", "", "", http.StatusOK},
		{"the Export download", "GET", "/api/export", "document", "navigate", "", "", http.StatusOK},
		{"fetch metadata without a mode", "GET", "/api/overview", "empty", "", "", "", http.StatusOK},
	} {
		var body io.Reader
		if tc.body != "" {
			body = strings.NewReader(tc.body)
		}
		req := httptest.NewRequest(tc.method, tc.target, body)
		req.Host = "localhost:8088"
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		req.Header.Set("Sec-Fetch-Dest", tc.dest)
		if tc.mode != "" {
			req.Header.Set("Sec-Fetch-Mode", tc.mode)
		}
		if tc.method != http.MethodGet && tc.method != http.MethodHead {
			req.Header.Set("Origin", "https://srr.example.com")
		}
		if tc.contentType != "" {
			req.Header.Set("Content-Type", tc.contentType)
		}
		rec := httptest.NewRecorder()
		newMux().ServeHTTP(rec, req)
		if rec.Code != tc.want {
			t.Errorf("%s: %s %s (dest %q, mode %q) = %d, want %d (%s)", tc.name, tc.method, tc.target, tc.dest, tc.mode, rec.Code, tc.want, rec.Body)
		}
	}
}

// The API header set (SEC3) is stamped on every /api/* response and on every
// guard 403, whichever route the refused request named. The shell sets its own
// per-file headers (TestShellHeaders).
func TestServeSecHeaders(t *testing.T) {
	setupTestDB(t)
	h := newMuxFS(testShell)
	want := map[string]string{
		"Content-Security-Policy": webUICSP,
		"X-Content-Type-Options":  "nosniff",
		"Referrer-Policy":         "no-referrer",
		"X-Frame-Options":         "DENY",
	}
	type status struct {
		desc string
		ok   func(int) bool
	}
	check := func(name string, rec *httptest.ResponseRecorder, code status) {
		if !code.ok(rec.Code) {
			t.Errorf("%s: precondition: status %d, want %s", name, rec.Code, code.desc)
		}
		for k, v := range want {
			if got := rec.Header().Get(k); got != v {
				t.Errorf("%s: %s = %q, want %q", name, k, got, v)
			}
		}
	}
	is := func(want int) status { return status{fmt.Sprint(want), func(c int) bool { return c == want }} }
	is4xx := status{"4xx", func(c int) bool { return c >= 400 && c < 500 }}

	check("GET /api/overview (200)", doReq(t, h, "GET", "/api/overview", ""), is(http.StatusOK))
	check("DELETE missing feed (4xx)", doReq(t, h, "DELETE", "/api/feeds/99999", ""), is4xx)

	for _, target := range []string{"/api/overview", "/index.html"} {
		req := httptest.NewRequest("GET", target, nil)
		req.Host = "evil.example.com"
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		check("non-loopback Host "+target+" (403)", rec, is(http.StatusForbidden))
	}

	req := httptest.NewRequest("GET", "/api/overview", nil)
	req.Host = "localhost"
	req.Header.Set("Sec-Fetch-Dest", "image")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	check("Sec-Fetch-Dest image /api/overview (403)", rec, is(http.StatusForbidden))
}

// The same-origin design has NO CORS layer — a negative test so nobody
// re-introduces Access-Control-* (Candidate A's tax) without noticing.
func TestServeNoCORSHeaders(t *testing.T) {
	setupTestDB(t)
	h := newMuxFS(testShell)
	for _, target := range []string{"/", "/api/overview"} {
		rec := doReq(t, h, "GET", target, "")
		for _, k := range []string{
			"Access-Control-Allow-Origin",
			"Access-Control-Allow-Credentials",
			"Access-Control-Allow-Methods",
			"Access-Control-Allow-Headers",
		} {
			if got := rec.Header().Get(k); got != "" {
				t.Errorf("GET %s emitted %s: %q, want none", target, k, got)
			}
		}
	}
}

func TestLoopbackHost(t *testing.T) {
	for _, tc := range []struct {
		host string
		want bool
	}{
		{"localhost", true},
		{"localhost:8088", true},
		{"127.0.0.1", true},
		{"127.0.0.1:8088", true},
		{"::1", true},
		{"[::1]", true},
		{"[::1]:8088", true},
		{"evil.example.com", false},
		{"evil.example.com:8088", false},
		{"", false},
		{"10.0.0.1:8080", false},
	} {
		if got := loopbackHost(tc.host); got != tc.want {
			t.Errorf("loopbackHost(%q) = %v, want %v", tc.host, got, tc.want)
		}
	}
}

// 404 must be decided by the wrapped fs.ErrNotExist sentinel, not by the words
// in the message — and a validation rejection whose text happens to contain
// "not found" must stay a 400.
func TestServeWriteErrStatusIsStructural(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/api/feeds", nil)
	rec := httptest.NewRecorder()
	writeErr(rec, req, fmt.Errorf("feed id 7 not found: %w", fs.ErrNotExist))
	if rec.Code != http.StatusNotFound {
		t.Errorf("sentinel-wrapped error = %d, want 404", rec.Code)
	}

	rec2 := httptest.NewRecorder()
	writeErr(rec2, req, fmt.Errorf("recipe %q not found in the pipeline", "x"))
	if rec2.Code != http.StatusBadRequest {
		t.Errorf("plain validation error mentioning 'not found' = %d, want 400", rec2.Code)
	}

	rec3 := httptest.NewRecorder()
	writeErr(rec3, req, fmt.Errorf("busy: %w", os.ErrExist))
	if rec3.Code != http.StatusConflict {
		t.Errorf("lock contention = %d, want 409", rec3.Code)
	}

	// drr's write lock is SQLite's: engine.ErrBusy wraps os.ErrExist, so the
	// same structural rule answers 409 for it (D7).
	rec4 := httptest.NewRecorder()
	writeErr(rec4, req, fmt.Errorf("feed save: %w", engine.ErrBusy))
	if rec4.Code != http.StatusConflict {
		t.Errorf("engine.ErrBusy = %d, want 409", rec4.Code)
	}
}

// drr serve opens drr.db, with migrate rights (spec §3.4), before it listens:
// a data dir it cannot open fails the start instead of the first request.
func TestServeOpensTheStoreBeforeListening(t *testing.T) {
	dir := testGlobals(t, Globals{})
	if err := os.WriteFile(filepath.Join(dir, engine.FileName), []byte("not a database"), 0o640); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- (&ServeCmd{Addr: "127.0.0.1:0", Summary: testSummaryFlags("")}).Run() }()
	select {
	case err := <-done:
		if !errors.Is(err, engine.ErrNotDrr) {
			t.Fatalf("Run = %v, want an error wrapping engine.ErrNotDrr", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("serve is still running on a data dir it cannot open: it listened before opening drr.db")
	}
}

// openStoreMigrate leaves the process's store open, opened with migrate
// rights: every later session of the process (openStore) uses that store.
// openStoreMigrate alone opens with migrate rights: on a data dir with no
// drr.db, which production's Existing mode refuses, it succeeds, and every
// later openStore returns that store.
func TestOpenStoreMigratePrimesTheProcessStore(t *testing.T) {
	testGlobals(t, Globals{})
	refuseMissingStores(t) // production's zero options: only Migrate may create the missing drr.db (D101)
	if err := openStoreMigrate(ctx); err != nil {
		t.Fatal(err)
	}
	storeMemo.Lock()
	primed := storeMemo.s
	storeMemo.Unlock()
	s, err := openStore(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if s != primed || s == nil {
		t.Fatalf("openStore = %p, want the store openStoreMigrate opened (%p)", s, primed)
	}
}

// captureSlog routes the default logger into a buffer for one test.
func captureSlog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
	return &buf
}

// An error that is neither busy nor not-found is logged with the request's
// method and path (D113); the two classified ones are not, and the status
// stays 400 either way.
func TestServeWriteErrLogsInternalErrorsOnly(t *testing.T) {
	buf := captureSlog(t)
	req := httptest.NewRequest(http.MethodPost, "/api/feeds/7", nil)

	rec := httptest.NewRecorder()
	writeErr(rec, req, errors.New("disk I/O error"))
	if rec.Code != http.StatusBadRequest {
		t.Errorf("status = %d, want 400", rec.Code)
	}
	for _, want := range []string{"level=ERROR", "method=POST", "path=/api/feeds/7", "disk I/O error"} {
		if !strings.Contains(buf.String(), want) {
			t.Errorf("log %q lacks %q", buf.String(), want)
		}
	}

	buf.Reset()
	writeErr(httptest.NewRecorder(), req, fmt.Errorf("busy: %w", os.ErrExist))
	writeErr(httptest.NewRecorder(), req, fmt.Errorf("gone: %w", fs.ErrNotExist))
	if buf.Len() != 0 {
		t.Errorf("busy/not-found logged: %q", buf.String())
	}
}

// newMux is the production mux without /mcp over the embedded shell; the
// tests' default handler.
func newMux() http.Handler { return newMuxFS(webui.FS) }

// newMuxFS is newMux over an explicit shell file system; tests pass a
// fstest.MapFS so the per-file header rules are checked without a bundle.
func newMuxFS(shell fs.FS) http.Handler { return newMuxMCP(shell, nil) }
