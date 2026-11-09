package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"

	"drr/engine"
	"drr/internal/jsonx"
)

// The reader routes' shared helpers (step-3 design §6.3) and the tests of
// what every reader route shares: the instance check, the error classes
// (D55), GET /api/state's ETag and 304 (D60), and decodeJSON's 413.
//
// Every reader test reads headers from rec.Result().Header, the snapshot
// taken when the status was written: rec.Header() is the live map, which
// also shows a header a handler set after writing — one no client receives.

// storeInstance is the test store's instance: the i every reader request
// carries. It opens the store (creating drr.db) when nothing has yet.
func storeInstance(t *testing.T) string {
	t.Helper()
	st, err := openStore(ctx)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	return st.Instance()
}

// withI appends the test store's i to target.
func withI(t *testing.T, target string) string {
	t.Helper()
	sep := "?"
	if strings.Contains(target, "?") {
		sep = "&"
	}
	return target + sep + "i=" + url.QueryEscape(storeInstance(t))
}

// readerReq is doReq on a reader route: it adds the test store's i.
func readerReq(t *testing.T, h http.Handler, method, target, body string) *httptest.ResponseRecorder {
	t.Helper()
	return doReq(t, h, method, withI(t, target), body)
}

// readerSettings reads the test store's settings: gen, rgen, fetched_at.
func readerSettings(t *testing.T) engine.Settings {
	t.Helper()
	st, err := openStore(ctx)
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	var s engine.Settings
	if err := st.Read(ctx, func(tx *engine.Tx) (err error) { s, err = tx.Settings(ctx); return err }); err != nil {
		t.Fatalf("settings: %v", err)
	}
	return s
}

// decodeBody decodes a JSON response body into a generic value.
func decodeBody(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var m map[string]any
	if err := jsonx.Unmarshal(rec.Body.Bytes(), &m); err != nil {
		t.Fatalf("decode %q: %v", rec.Body, err)
	}
	return m
}

// errMsg is a JSON error body's message.
func errMsg(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var e errorWire
	if err := jsonx.Unmarshal(rec.Body.Bytes(), &e); err != nil {
		t.Fatalf("error body %q: %v", rec.Body, err)
	}
	return e.Error
}

// spyWriter records whether a handler wrote anything at all: status stays 0
// when neither WriteHeader nor Write was called.
type spyWriter struct {
	h      http.Header
	status int
	body   bytes.Buffer
}

func (s *spyWriter) Header() http.Header {
	if s.h == nil {
		s.h = http.Header{}
	}
	return s.h
}

func (s *spyWriter) WriteHeader(code int) {
	if s.status == 0 {
		s.status = code
	}
}

func (s *spyWriter) Write(b []byte) (int, error) {
	s.WriteHeader(http.StatusOK)
	return s.body.Write(b)
}

// goneRequest is a request whose client has already gone away: its context
// is cancelled. A JSON body is labelled as such.
func goneRequest(t *testing.T, method, target, body string) *http.Request {
	t.Helper()
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	c, cancel := context.WithCancel(ctx)
	cancel()
	req := httptest.NewRequest(method, target, rd).WithContext(c)
	req.Host = "localhost"
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	return req
}

// The instance check runs before the handler: a missing i is 400, a wrong
// one 412 {"error":"instance"} compared byte for byte, and a repeated i or a
// malformed query is 400 (3b-a). Only the store's own instance reaches h.
func TestReaderInstanceCheck(t *testing.T) {
	setupTestDB(t)
	inst := storeInstance(t)
	reached := 0
	h := apiHeaders(reader(func(w http.ResponseWriter, _ *http.Request, st *engine.Store, _ url.Values) {
		if st.Instance() != inst {
			t.Errorf("the handler got the store of instance %q, want %q", st.Instance(), inst)
		}
		reached++
		w.WriteHeader(http.StatusNoContent)
	}))
	for _, c := range []struct {
		target string
		want   int
		body   string
	}{
		{"/x", http.StatusBadRequest, "missing i"},
		{"/x?i=", http.StatusBadRequest, "missing i"},
		{"/x?lane=all", http.StatusBadRequest, "missing i"},
		{"/x?i=wrong", http.StatusPreconditionFailed, `{"error":"instance"}`},
		{"/x?i=" + strings.ToUpper(inst), http.StatusPreconditionFailed, `{"error":"instance"}`},
		{"/x?i=" + inst + "x", http.StatusPreconditionFailed, `{"error":"instance"}`},
		{"/x?i=" + inst + "&i=" + inst, http.StatusBadRequest, "parameter i given 2 times"},
		{"/x?i=" + inst + "&a=%zz", http.StatusBadRequest, "malformed query"},
		{"/x?i=" + inst, http.StatusNoContent, ""},
		{withI(t, "/x?lane=all"), http.StatusNoContent, ""},
	} {
		rec := doReq(t, h, http.MethodGet, c.target, "")
		if rec.Code != c.want || !strings.Contains(rec.Body.String(), c.body) {
			t.Errorf("GET %s = %d %q, want %d containing %q", c.target, rec.Code, rec.Body, c.want, c.body)
		}
		if got := rec.Result().Header.Get("Content-Security-Policy"); got != webUICSP {
			t.Errorf("GET %s: CSP %q, want the API header set", c.target, got)
		}
		if got := rec.Result().Header.Get("Cache-Control"); got != "no-store" {
			t.Errorf("GET %s: Cache-Control %q, want no-store (D59)", c.target, got)
		}
	}
	if rec := readerReq(t, h, http.MethodGet, "/x", ""); rec.Code != http.StatusNoContent {
		t.Errorf("readerReq = %d, want 204", rec.Code)
	}
	if reached != 3 {
		t.Errorf("the handler ran %d times, want 3 (only for the right i)", reached)
	}
}

// D55: the request's own context decides first (a client that went away gets
// nothing and no error log, even when the error it left is busy — a mark
// abandoned while it waited on the lock), busy is 409, anything else 500
// with a log line. Only the REQUEST's context counts: a context.Canceled
// error under a live request is a failure like any other.
func TestReaderErrClassification(t *testing.T) {
	logs := captureLogs(t)
	for _, err := range []error{context.Canceled, fmt.Errorf("begin: %w", engine.ErrBusy)} {
		spy := &spyWriter{}
		readerErr(spy, goneRequest(t, "GET", "/api/state", ""), err)
		if spy.status != 0 || spy.body.Len() != 0 {
			t.Errorf("a gone client (%v) got %d %q, want nothing written", err, spy.status, spy.body.String())
		}
	}
	if strings.Contains(logs.String(), "level=ERROR") {
		t.Errorf("a gone client was logged as an error: %s", logs)
	}
	live := httptest.NewRequest("GET", "/api/state", nil)
	for _, c := range []struct {
		err    error
		status int
		body   string
		logged bool
	}{
		{fmt.Errorf("read: %w", engine.ErrBusy), http.StatusConflict, msgLockContention, false},
		{errors.New("boom"), http.StatusInternalServerError, `{"error":"boom"}`, true},
		{context.Canceled, http.StatusInternalServerError, `{"error":"context canceled"}`, true},
	} {
		logs.Reset()
		rec := httptest.NewRecorder()
		readerErr(rec, live, c.err)
		if rec.Code != c.status || !strings.Contains(rec.Body.String(), c.body) {
			t.Errorf("readerErr(%v) = %d %q, want %d containing %q", c.err, rec.Code, rec.Body, c.status, c.body)
		}
		if got := strings.Contains(logs.String(), "level=ERROR"); got != c.logged {
			t.Errorf("readerErr(%v) logged an error: %v, want %v (%s)", c.err, got, c.logged, logs)
		}
	}
}

// GET /api/state takes no i. Its ETag is
// "<instance>.<gen>.<rgen>.<fetched_at>.<csort>" (csort 0 or 1,
// D136) with Cache-Control: no-cache; If-None-Match under weak
// comparison (D60) answers 304 with the same two headers, the API header set
// and no body.
func TestStateETagAnd304(t *testing.T) {
	setupTestDB(t)
	inst := storeInstance(t)
	h := newMux()
	rec := doReq(t, h, "GET", "/api/state", "")
	etag := `"` + inst + `.0.0.0.0"`
	if rec.Code != http.StatusOK || rec.Result().Header.Get("ETag") != etag || rec.Result().Header.Get("Cache-Control") != "no-cache" {
		t.Fatalf("GET /api/state = %d ETag %q Cache-Control %q, want 200 %s no-cache", rec.Code,
			rec.Result().Header.Get("ETag"), rec.Result().Header.Get("Cache-Control"), etag)
	}
	want := `{"v":2,"instance":"` + inst + `","gen":0,"rgen":0,"fetched_at":0,"last_id":-1,"feeds":{},"saved":[],"sf":[],"watch":{},"categories":{},"uncategorized":{"total":0,"unread":0,"ut":[0,0,0,0,0]},"csort":false,"cgen":0,"tgen":0,"rprof":false}` + "\n"
	if rec.Body.String() != want || rec.Result().Header.Get("Content-Type") != "application/json" {
		t.Errorf("empty store's state = %q (%s), want %q", rec.Body, rec.Result().Header.Get("Content-Type"), want)
	}
	for _, c := range []struct {
		inm  []string
		want int
	}{
		{[]string{etag}, http.StatusNotModified},
		{[]string{"W/" + etag}, http.StatusNotModified},
		{[]string{`"zzz", ` + etag}, http.StatusNotModified},
		{[]string{`W/"zzz",W/` + etag}, http.StatusNotModified},
		{[]string{`"zzz"`, etag}, http.StatusNotModified}, // two header lines are one list
		{[]string{"*"}, http.StatusNotModified},
		{[]string{`"zzz"`}, http.StatusOK},
		{[]string{strings.Trim(etag, `"`)}, http.StatusOK},
		{[]string{`"` + inst + `.0.0.1.0"`}, http.StatusOK},
		{[]string{`"` + inst + `.0.0.0"`}, http.StatusOK}, // the four-part tag before csort joined it
		{[]string{""}, http.StatusOK},
	} {
		req := httptest.NewRequest("GET", "/api/state", nil)
		req.Host = "localhost"
		for _, v := range c.inm {
			req.Header.Add("If-None-Match", v)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != c.want {
			t.Errorf("If-None-Match %q = %d, want %d", c.inm, rec.Code, c.want)
			continue
		}
		if rec.Result().Header.Get("ETag") != etag || rec.Result().Header.Get("Cache-Control") != "no-cache" ||
			rec.Result().Header.Get("Content-Security-Policy") != webUICSP {
			t.Errorf("If-None-Match %q: headers %v, want the ETag, no-cache and the API header set", c.inm, rec.Result().Header)
		}
		if c.want == http.StatusNotModified && rec.Body.Len() != 0 {
			t.Errorf("If-None-Match %q: a 304 with a body %q", c.inm, rec.Body)
		}
	}
}

// The state's ETag carries whether this process sorts (D136,
// ruling R30): csort is in the body, so a restart that adds or removes the
// key file over the same store answers a reader holding the other tag in
// full, with the new csort, instead of a 304 that keeps the old one.
func TestStateETagCarriesCsort(t *testing.T) {
	setupTestDB(t)
	inst := storeInstance(t)
	h := newMux()
	without := doReq(t, h, "GET", "/api/state", "").Result().Header.Get("ETag")
	setProcSorter(t, newTestSorter(t, "http://127.0.0.1:1", 10))
	with := doReq(t, h, "GET", "/api/state", "").Result().Header.Get("ETag")
	if without != `"`+inst+`.0.0.0.0"` || with != `"`+inst+`.0.0.0.1"` {
		t.Fatalf("ETag without a sorter %s, with one %s; want them to differ in the csort part", without, with)
	}
	req := httptest.NewRequest("GET", "/api/state", nil)
	req.Host = "localhost"
	req.Header.Set("If-None-Match", without)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	var v map[string]any
	if err := jsonx.Unmarshal(rec.Body.Bytes(), &v); rec.Code != http.StatusOK || err != nil || v["csort"] != true {
		t.Fatalf("GET /api/state with the sorterless tag = %d %s, want 200 with csort true", rec.Code, rec.Body)
	}
}

// TestProcStateReachesTheETagAndTheBody: every field of procState, the
// process's part of the state, moves both the ETag's process part and the
// body, so a field added to it cannot reach one and miss the other (ruling
// R30). The zero value and Sorting keep R30's spelling, .0 and .1.
func TestProcStateReachesTheETagAndTheBody(t *testing.T) {
	body := func(p procState) string {
		t.Helper()
		b, err := jsonx.Marshal(stateWireOf(engine.State{LastID: -1}, p))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	var zero procState
	if got, sorting := zero.etagPart(), (procState{Sorting: true}).etagPart(); got != ".0" || sorting != ".1" {
		t.Fatalf("etagPart = %q without a sorter, %q with one; want R30's .0 and .1", got, sorting)
	}
	rt := reflect.TypeFor[procState]()
	for i := range rt.NumField() {
		var p procState
		f := reflect.ValueOf(&p).Elem().Field(i)
		switch f.Kind() {
		case reflect.Bool:
			f.SetBool(true)
		default:
			t.Fatalf("procState.%s is a %s: give this test its non-zero value", rt.Field(i).Name, f.Kind())
		}
		if p.etagPart() == zero.etagPart() {
			t.Errorf("procState.%s does not move the ETag's process part", rt.Field(i).Name)
		}
		if body(p) == body(zero) {
			t.Errorf("procState.%s does not reach GET /api/state's body", rt.Field(i).Name)
		}
	}
}

func TestEtagMatch(t *testing.T) {
	const tag = `"a.1.2.3"`
	for _, c := range []struct {
		header string
		want   bool
	}{
		{`"a.1.2.3"`, true},
		{`W/"a.1.2.3"`, true},
		{` "x" , "a.1.2.3" `, true},
		{`"x",W/"a.1.2.3"`, true},
		{`*`, true},
		{``, false},
		{`"a.1.2.4"`, false},
		{`a.1.2.3`, false},
		{`"a.1.2.3`, false},
		{`"x", junk, "a.1.2.3"`, false}, // matching stops where the list stops parsing
		{`w/"a.1.2.3"`, false},          // the weak prefix is case-sensitive
	} {
		if got := etagMatch(c.header, tag); got != c.want {
			t.Errorf("etagMatch(%q) = %v, want %v", c.header, got, c.want)
		}
	}
}

// D56: every field spec §4.1 lists for a feed is present at its zero value
// too — an untagged, healthy feed says "tag": "", "ferr": "" and
// "fail_streak": 0 — and the counters are the live ones.
func TestStateCarriesEveryFeedFieldAtItsZeroValue(t *testing.T) {
	db, _ := setupTestDB(t)
	f := &Feed{Title: "T", URL: "https://x.example/f"}
	seedFeed(t, db, f)
	putArticlesAt(t, 1_700_000_000, &Item{Feed: f, Content: "<p>untitled</p>"})
	rec := doReq(t, newMux(), "GET", "/api/state", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/state = %d (%s)", rec.Code, rec.Body)
	}
	m := decodeBody(t, rec)
	s := readerSettings(t)
	if m["last_id"] != 0.0 || m["fetched_at"] != 1_700_000_000.0 || m["gen"] != float64(s.Gen) || s.Gen == 0 {
		t.Errorf("last_id %v fetched_at %v gen %v, want 0, the batch stamp and the store's gen %d", m["last_id"], m["fetched_at"], m["gen"], s.Gen)
	}
	feed := m["feeds"].(map[string]any)["0"].(map[string]any)
	for k, v := range map[string]any{
		"title": "T", "url": "https://x.example/f", "tag": "", "nt": false, "exp": 0.0, "wm": 0.0, "ferr": "",
		"last_ok": 0.0, "fail_streak": 0.0, "last_new": 0.0, "ab": 0.0, "total": 1.0, "unread": 1.0,
	} {
		if got, ok := feed[k]; !ok || got != v {
			t.Errorf("feed %q = %v (present %v), want %v", k, got, ok, v)
		}
	}
	if cb, ok := feed["cb"].(float64); !ok || cb <= 0 {
		t.Errorf("feed cb = %v, want the stored member's size", feed["cb"])
	}
	// The unscored article is in the first bucket (D189).
	if ut := fmt.Sprint(feed["ut"]); ut != "[1 0 0 0 0]" {
		t.Errorf("feed ut = %s, want [1 0 0 0 0]", ut)
	}
	if len(feed) != 15 {
		t.Errorf("feed has %d keys, want spec §4.1's 14 and ut: %v", len(feed), feed)
	}
}

// A client that went away before GET /api/state ran gets nothing written and
// leaves no error in the log (D55).
func TestStateClientGoneWritesNothing(t *testing.T) {
	setupTestDB(t)
	logs := captureLogs(t)
	spy := &spyWriter{}
	newMux().ServeHTTP(spy, goneRequest(t, "GET", "/api/state", ""))
	if spy.status != 0 || spy.body.Len() != 0 {
		t.Errorf("a gone client got %d %q, want nothing written", spy.status, spy.body.String())
	}
	if strings.Contains(logs.String(), "level=ERROR") {
		t.Errorf("a gone client was logged as an error: %s", logs)
	}
}

// decodeJSON is shared with the admin routes: a body over the 8 MiB cap is
// 413, naming the cause (D55), and nothing is written.
func TestDecodeJSONAnswers413OverTheCap(t *testing.T) {
	setupTestDB(t)
	body := `{"pipe":["#` + strings.Repeat("a", maxRequestBody) + `"]}`
	rec := doReq(t, newMux(), "PUT", "/api/recipes/big", body)
	if rec.Code != http.StatusRequestEntityTooLarge || errMsg(t, rec) != "request body over 8 MiB" {
		t.Fatalf("an over-cap body = %d %q, want 413 naming the cap", rec.Code, rec.Body)
	}
	var ov overviewView
	if err := jsonx.Unmarshal(doReq(t, newMux(), "GET", "/api/overview", "").Body.Bytes(), &ov); err != nil {
		t.Fatal(err)
	}
	if _, ok := ov.Recipes["big"]; ok {
		t.Error("an over-cap body created its recipe")
	}
}
