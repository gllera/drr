package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"drr/engine"
	"drr/internal/jsonx"
)

// The read API's contract suite (spec §8 "API contract", step-3 design
// §6.3): every reader route's statuses, headers, ETag movement and wire
// shapes, and the srr fix's guard and attack corpus extended to the reader
// routes. cmd_serve_test.go's corpus is left exactly as it is; the rows for
// the reader routes are the sibling tests at the end of this file, which
// send the corpus's own request shapes (3b-d).

// contractReq is one request of the suite. In target, {i} is the test
// store's instance.
type contractReq struct {
	method, target, contentType, body string
	header                            map[string]string
}

func (c contractReq) do(t *testing.T, h http.Handler) *httptest.ResponseRecorder {
	t.Helper()
	var body io.Reader
	if c.body != "" {
		body = strings.NewReader(c.body)
	}
	req := httptest.NewRequest(c.method, strings.ReplaceAll(c.target, "{i}", storeInstance(t)), body)
	req.Host = "localhost"
	if c.contentType != "" {
		req.Header.Set("Content-Type", c.contentType)
	}
	for k, v := range c.header {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// get, post and getWith build the suite's requests.
func get(target string) contractReq { return contractReq{method: "GET", target: target} }

func getWith(target string, header map[string]string) contractReq {
	return contractReq{method: "GET", target: target, header: header}
}

func post(target, body string) contractReq {
	return contractReq{method: "POST", target: target, contentType: "application/json", body: body}
}

// stateTag is GET /api/state's current ETag.
func stateTag(t *testing.T) string {
	t.Helper()
	rec := doReq(t, newMux(), "GET", "/api/state", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/state = %d (%s)", rec.Code, rec.Body)
	}
	return rec.Result().Header.Get("ETag")
}

// The route × status table (spec §8, design §6.3): one row per cell. Busy,
// the 503, the empty store and a deleted id 0 have their own tests below.
func TestReaderRouteStatuses(t *testing.T) {
	news, _, misc := seedReaderFixture(t)
	key := putAssetFile(t, "assets/ab/0123456789abcdef.png", []byte("0123456789"))
	tag := stateTag(t)
	h := newMuxFS(testShell)
	f := fmt.Sprintf
	rows := []struct {
		name string
		req  contractReq
		want int
	}{
		{"state", get("/api/state"), 200},
		{"state 304 exact", getWith("/api/state", map[string]string{"If-None-Match": tag}), 304},
		{"state 304 weak", getWith("/api/state", map[string]string{"If-None-Match": "W/" + tag}), 304},
		{"state 304 list", getWith("/api/state", map[string]string{"If-None-Match": `"x", ` + tag}), 304},
		{"state 304 star", getWith("/api/state", map[string]string{"If-None-Match": "*"}), 304},
		{"state POST", contractReq{method: "POST", target: "/api/state"}, 405},
		{"state PUT", contractReq{method: "PUT", target: "/api/state"}, 405},
		{"state DELETE", contractReq{method: "DELETE", target: "/api/state"}, 405},

		{"list all at=newest", get("/api/list?lane=all&at=newest&i={i}"), 200},
		{"list all at=oldest unread", get("/api/list?lane=all&at=oldest&unread=1&i={i}"), 200},
		{"list all at=first_unread", get("/api/list?lane=all&at=first_unread&i={i}"), 200},
		{"list all at=id", get("/api/list?lane=all&at=5&i={i}"), 200},
		{"list f: before", get(f("/api/list?lane=f:%d&before=8&i={i}", news.id)), 200},
		{"list f: after", get(f("/api/list?lane=f:%d&after=0&i={i}", news.id)), 200},
		{"list t: at", get("/api/list?lane=t:news&at=3&limit=3&i={i}"), 200},
		{"list t: before unread", get("/api/list?lane=t:news&before=11&unread=1&i={i}"), 200},
		{"list w: at", get("/api/list?lane=w:apple&at=newest&i={i}"), 200},
		{"list w: after", get("/api/list?lane=w:apple&after=0&unread=1&i={i}"), 200},
		{"list an empty known lane", get(f("/api/list?lane=f:%d&at=newest&i={i}", misc.id)), 200},
		{"list an unknown lane, an existing anchor", get("/api/list?lane=f:99&at=5&i={i}"), 200},
		{"list saved", get("/api/list?lane=saved&i={i}"), 200},
		{"list search", get("/api/list?lane=search&q=apple&unread=0&at=newest&i={i}"), 200},
		{"list search scoped", get("/api/list?lane=search&q=apple&scope=w:apple&unread=0&at=newest&i={i}"), 200},
		{"list search before", get("/api/list?lane=search&q=apple&before=5&limit=2&i={i}"), 200},
		{"list search after", get("/api/list?lane=search&q=apple&after=0&i={i}"), 200},
		{"list search unread=1", get("/api/list?lane=search&q=apple&unread=1&at=newest&i={i}"), 400},
		{"list search first_unread", get("/api/list?lane=search&q=apple&at=first_unread&i={i}"), 400},
		{"list search no cursor", get("/api/list?lane=search&q=apple&i={i}"), 400},
		{"list search two cursors", get("/api/list?lane=search&q=apple&at=newest&before=3&i={i}"), 400},
		{"list no i", get("/api/list?lane=all&at=newest"), 400},
		{"list bad lane", get("/api/list?lane=x:1&at=newest&i={i}"), 400},
		{"list f:007", get("/api/list?lane=f:007&at=newest&i={i}"), 400},
		{"list at=007", get("/api/list?lane=all&at=007&i={i}"), 400},
		{"list two cursors", get("/api/list?lane=all&at=1&after=1&i={i}"), 400},
		{"list no cursor", get("/api/list?lane=all&i={i}"), 400},
		{"list limit 0", get("/api/list?lane=all&at=newest&limit=0&i={i}"), 400},
		{"list limit 101", get("/api/list?lane=all&at=newest&limit=101&i={i}"), 400},
		{"list unread=2", get("/api/list?lane=all&at=newest&unread=2&i={i}"), 400},
		{"list id 2^53", get("/api/list?lane=all&before=9007199254740992&i={i}"), 400},
		{"list short query", get("/api/list?lane=search&q=de&at=newest&i={i}"), 400},
		{"list scope=saved", get("/api/list?lane=search&q=apple&scope=saved&at=newest&i={i}"), 400},
		{"list POST", post("/api/list?lane=all&at=newest&i={i}", `{}`), 405},
		{"list wrong i", get("/api/list?lane=all&at=newest&i=wrong"), 412},

		{"article gzip", getWith("/api/article/0?i={i}", map[string]string{"Accept-Encoding": "gzip"}), 200},
		{"article identity", get("/api/article/0?i={i}"), 200},
		{"article no i", get("/api/article/0"), 400},
		{"article x", get("/api/article/x?i={i}"), 400},
		{"article -1", get("/api/article/-1?i={i}"), 400},
		{"article 007", get("/api/article/007?i={i}"), 400},
		{"article POST", post("/api/article/0?i={i}", `{}`), 405},
		{"article above last_id", get("/api/article/13?i={i}"), 404},
		{"article deleted", get("/api/article/12?i={i}"), 410},
		{"article wrong i", get("/api/article/0?i=wrong"), 412},

		{"read", post("/api/read?i={i}", `{"ids":[0],"read":true}`), 200},
		{"read ids []", post("/api/read?i={i}", `{"ids":[],"read":true}`), 200},
		{"read unknown ids, never 410", post("/api/read?i={i}", `{"ids":[12,13],"read":false}`), 200},
		{"read no i", post("/api/read", `{"ids":[0],"read":true}`), 400},
		{"read without read", post("/api/read?i={i}", `{"ids":[0]}`), 400},
		{"read without ids", post("/api/read?i={i}", `{"read":true}`), 400},
		{"read ids null", post("/api/read?i={i}", `{"ids":null,"read":true}`), 400},
		{"read GET", get("/api/read?i={i}"), 405},
		{"read wrong i", post("/api/read?i=wrong", `{"ids":[0],"read":true}`), 412},
		{"read text/plain", contractReq{method: "POST", target: "/api/read?i={i}", contentType: "text/plain", body: `{"ids":[0],"read":true}`}, 415},
		{"read trailing JSON", post("/api/read?i={i}", `{"ids":[0],"read":true}{}`), 400},

		{"lane mark", post("/api/read/lane?i={i}", `{"lane":"all","upto":3}`), 200},
		{"lane mark unknown token", post("/api/read/lane?i={i}", `{"lane":"t:nothing","upto":11}`), 200},
		{"lane mark no i", post("/api/read/lane", `{"lane":"all","upto":3}`), 400},
		{"lane mark saved", post("/api/read/lane?i={i}", `{"lane":"saved","upto":3}`), 400},
		{"lane mark search", post("/api/read/lane?i={i}", `{"lane":"search","upto":3}`), 400},
		{"lane mark without upto", post("/api/read/lane?i={i}", `{"lane":"all"}`), 400},
		{"lane mark GET", get("/api/read/lane?i={i}"), 405},
		{"lane mark wrong i", post("/api/read/lane?i=wrong", `{"lane":"all","upto":3}`), 412},
		{"lane mark text/plain", contractReq{method: "POST", target: "/api/read/lane?i={i}", contentType: "text/plain", body: `{"lane":"all","upto":3}`}, 415},
		{"lane mark trailing JSON", post("/api/read/lane?i={i}", `{"lane":"all","upto":3} 1`), 400},

		{"save", post("/api/saved?i={i}", `{"id":8,"saved":true}`), 200},
		{"resave", post("/api/saved?i={i}", `{"id":4,"saved":true}`), 200},
		{"unsave unknown", post("/api/saved?i={i}", `{"id":99,"saved":false}`), 200},
		{"save no i", post("/api/saved", `{"id":8,"saved":true}`), 400},
		{"save without saved", post("/api/saved?i={i}", `{"id":8}`), 400},
		{"save without id", post("/api/saved?i={i}", `{"saved":true}`), 400},
		{"save GET", get("/api/saved?i={i}"), 405},
		{"save unknown", post("/api/saved?i={i}", `{"id":99,"saved":true}`), 404},
		{"save wrong i", post("/api/saved?i=wrong", `{"id":8,"saved":true}`), 412},
		{"save text/plain", contractReq{method: "POST", target: "/api/saved?i={i}", contentType: "text/plain", body: `{"id":8,"saved":true}`}, 415},
		{"save trailing JSON", post("/api/saved?i={i}", `{"id":8,"saved":true}]`), 400},

		{"asset", get("/" + key), 200},
		{"asset range", getWith("/"+key, map[string]string{"Range": "bytes=0-1"}), 206},
		{"asset HEAD", contractReq{method: "HEAD", target: "/" + key}, 200},
		{"asset POST", contractReq{method: "POST", target: "/" + key}, 405},
		{"asset PUT", contractReq{method: "PUT", target: "/" + key}, 405},
		{"asset DELETE", contractReq{method: "DELETE", target: "/" + key}, 405},
		{"asset invalid key", get("/assets/ab/0123"), 404},
		{"asset missing file", get("/assets/ab/0123456789abcdee.png"), 404},
		{"asset bare prefix", get("/assets/"), 404},
	}
	for _, r := range rows {
		rec := r.req.do(t, h)
		if rec.Code != r.want {
			t.Errorf("%s: %s %s = %d (%.200s), want %d", r.name, r.req.method, r.req.target, rec.Code, rec.Body, r.want)
		}
	}
	// The unknown-token row's at is null although row 5 exists (D56).
	if m := decodeBody(t, get("/api/list?lane=f:99&at=5&i={i}").do(t, h)); m["at"] != nil {
		t.Errorf("an unknown lane token with an existing anchor: at = %v, want null", m["at"])
	}
}

// The cells the table cannot hold: an empty store's 404s, a deleted id 0's
// 410, the search deadline's 503 and busy's 409 on every mark route.
func TestReaderRouteStatusesSpecialStores(t *testing.T) {
	db, _ := setupTestDB(t)
	h := newMux()
	for _, id := range []string{"0", "1", "9007199254740991"} {
		if rec := readerReq(t, h, "GET", "/api/article/"+id, ""); rec.Code != http.StatusNotFound {
			t.Errorf("article %s on an empty store = %d, want 404", id, rec.Code)
		}
	}
	if m := decodeBody(t, readerReq(t, h, "GET", "/api/list?lane=all&at=newest", "")); m["at"] != nil || len(m["cards"].([]any)) != 0 {
		t.Errorf("an empty store's newest page = %v, want no cards and at: null", m)
	}
	f := &Feed{Title: "One", URL: "https://one.example/feed"}
	seedFeed(t, db, f)
	putArticlesAt(t, fixtureStamp, &Item{Feed: f, Title: "Only", Content: "<p>x</p>"})
	if err := db.RemoveFeed(ctx, f.id); err != nil {
		t.Fatal(err)
	}
	if rec := readerReq(t, h, "GET", "/api/article/0", ""); rec.Code != http.StatusGone {
		t.Errorf("deleted article 0 = %d, want 410", rec.Code)
	}

	seedReaderFixture(t)
	restore := setSearchDeadlineForTest(time.Nanosecond)
	rec := readerReq(t, newMux(), "GET", "/api/list?lane=search&q=apple&at=newest", "")
	restore()
	if rec.Code != http.StatusServiceUnavailable {
		t.Errorf("search past its deadline = %d, want 503", rec.Code)
	}
	release := holdStoreLock(t)
	defer release()
	for _, c := range []contractReq{
		post("/api/read?i={i}", `{"ids":[0],"read":true}`),
		post("/api/read/lane?i={i}", `{"lane":"all","upto":3}`),
		post("/api/saved?i={i}", `{"id":0,"saved":true}`),
	} {
		if rec := c.do(t, newMux()); rec.Code != http.StatusConflict {
			t.Errorf("%s under a held lock = %d, want 409", c.target, rec.Code)
		}
	}
}

// D55: a request whose client went away — before the handler ran, or while
// it waited on the store — writes nothing and logs no error, on every reader
// route. The reader aborts superseded searches on every keystroke and flushes
// marks on pagehide; neither may turn into a 500 or an error line.
func TestReaderClientGoneWritesNothing(t *testing.T) {
	seedReaderFixture(t)
	logs := captureLogs(t)
	for _, target := range []string{
		"/api/state",
		withI(t, "/api/list?lane=all&at=newest"),
		withI(t, "/api/list?lane=saved"),
		withI(t, "/api/list?lane=search&q=apple&at=newest"),
		withI(t, "/api/article/0"),
	} {
		spy := &spyWriter{}
		newMux().ServeHTTP(spy, goneRequest(t, "GET", target, ""))
		if spy.status != 0 {
			t.Errorf("GET %s from a gone client = %d %q, want nothing written", target, spy.status, spy.body.String())
		}
	}
	marks := []struct{ path, body string }{
		{"/api/read", `{"ids":[0],"read":true}`},
		{"/api/read/lane", `{"lane":"all","upto":3}`},
		{"/api/saved", `{"id":0,"saved":true}`},
	}
	for _, m := range marks {
		spy := &spyWriter{}
		newMux().ServeHTTP(spy, goneRequest(t, "POST", withI(t, m.path), m.body))
		if spy.status != 0 {
			t.Errorf("POST %s from a gone client = %d %q, want nothing written", m.path, spy.status, spy.body.String())
		}
	}
	// During: the client leaves while its mark waits on another process's
	// write lock (50 ms timeouts); the busy error arrives after it left.
	inst := storeInstance(t)
	release := holdStoreLock(t)
	for _, m := range marks {
		c, cancel := context.WithCancel(ctx)
		req := httptest.NewRequest("POST", m.path+"?i="+inst, strings.NewReader(m.body)).WithContext(c)
		req.Host = "localhost"
		req.Header.Set("Content-Type", "application/json")
		timer := time.AfterFunc(10*time.Millisecond, cancel)
		spy := &spyWriter{}
		newMux().ServeHTTP(spy, req)
		timer.Stop()
		cancel()
		if spy.status != 0 {
			t.Errorf("POST %s abandoned mid-wait = %d %q, want nothing written", m.path, spy.status, spy.body.String())
		}
	}
	release()
	if strings.Contains(logs.String(), "level=ERROR") {
		t.Errorf("a gone client was logged as an error:\n%s", logs)
	}
}

// Per-route headers (design §6.3): the API header set on every reader answer
// — 200s, 304s and errors alike; state's ETag and no-cache, also on its 304;
// list, mark and article-error answers no-store (D59), the instance check's
// own 412 included.
func TestReaderHeaders(t *testing.T) {
	seedReaderFixture(t)
	tag := stateTag(t)
	h := newMux()
	for _, c := range []struct {
		req          contractReq
		cacheControl string
	}{
		{get("/api/state"), "no-cache"},
		{getWith("/api/state", map[string]string{"If-None-Match": tag}), "no-cache"},
		{get("/api/list?lane=all&at=newest&i={i}"), "no-store"},
		{get("/api/list?lane=all&at=007&i={i}"), "no-store"},
		{get("/api/list?lane=search&q=apple&at=newest&i={i}"), "no-store"},
		{get("/api/list?lane=all&at=newest&i=wrong"), "no-store"},
		{get("/api/article/0?i={i}"), "private, max-age=31536000, immutable"},
		{get("/api/article/12?i={i}"), "no-store"},
		{get("/api/article/13?i={i}"), "no-store"},
		{get("/api/article/0?i=wrong"), "no-store"},
		{get("/api/article/007?i={i}"), "no-store"},
		{post("/api/read?i={i}", `{"ids":[0],"read":true}`), "no-store"},
		{post("/api/read?i={i}", `{"ids":[0]}`), "no-store"},
		{post("/api/read/lane?i={i}", `{"lane":"all","upto":0}`), "no-store"},
		{post("/api/saved?i={i}", `{"id":99,"saved":true}`), "no-store"},
		{post("/api/saved?i=wrong", `{"id":0,"saved":true}`), "no-store"},
	} {
		rec := c.req.do(t, h)
		for k, v := range map[string]string{
			"Content-Security-Policy": webUICSP,
			"X-Content-Type-Options":  "nosniff",
			"Referrer-Policy":         "no-referrer",
			"X-Frame-Options":         "DENY",
			"Cache-Control":           c.cacheControl,
		} {
			if got := rec.Result().Header.Get(k); got != v {
				t.Errorf("%s %s (%d): %s = %q, want %q", c.req.method, c.req.target, rec.Code, k, got, v)
			}
		}
		if strings.HasPrefix(c.req.target, "/api/state") && rec.Result().Header.Get("ETag") != tag {
			t.Errorf("%s: ETag %q, want %q", c.req.target, rec.Result().Header.Get("ETag"), tag)
		}
	}
}

// Every state-visible writer moves the ETag, so a conditional GET after it is
// a 200 with a new tag: new articles, an empty fetch phase in the same second
// (D43), a feed edit, a mark and a no-op mark (D52), a save, a watch rule,
// asset heal's booking (D43: Tx.SetAssetSize, what `drr asset heal` books
// through) and store check --repair (D44: Store.Repair). Writers that change
// nothing state carries — a recipe, the dd default — keep the 304.
func TestStateETagMovesOnEveryVisibleChange(t *testing.T) {
	news, _, _ := seedReaderFixture(t)
	stubResolve(t, func(_ context.Context, u string) (string, error) { return u, nil })
	key := putAssetFile(t, "assets/ab/0123456789abcdef.png", []byte("png"))
	st, err := openStore(ctx)
	if err != nil {
		t.Fatal(err)
	}
	stamp := fixtureStamp + 600
	mustOK := func(rec *httptest.ResponseRecorder) {
		t.Helper()
		if rec.Code != http.StatusOK {
			t.Fatalf("writer answered %d (%s)", rec.Code, rec.Body)
		}
	}
	var wantRProf *bool // the body's rprof after a write that sets it
	setProfile := func(v string) func() {
		return func() {
			if err := st.Write(ctx, func(tx *engine.Tx) error { _, err := tx.SetProfile(ctx, v); return err }); err != nil {
				t.Fatal(err)
			}
			wantRProf = new(v != "")
		}
	}
	for _, c := range []struct {
		name    string
		visible bool
		write   func()
	}{
		{"a fetch phase with new articles", true, func() {
			putArticlesAt(t, stamp, &Item{Feed: news, Title: "Pic", Content: `<img src="` + key + `">`})
		}},
		{"an empty fetch phase in the same second (D43)", true, func() { putArticlesAt(t, stamp) }},
		{"a feed title edit", true, func() {
			mustOK(doReq(t, newMux(), "PUT", fmt.Sprintf("/api/feeds/%d", news.id), `{"title":"News 2","url":"https://news.example/feed","tag":"news"}`))
		}},
		{"a mark", true, func() { mustOK(readerReq(t, newMux(), "POST", "/api/read", `{"ids":[0],"read":true}`)) }},
		{"a no-op mark (D52)", true, func() { mustOK(readerReq(t, newMux(), "POST", "/api/read", `{"ids":[],"read":true}`)) }},
		{"a save", true, func() { mustOK(readerReq(t, newMux(), "POST", "/api/saved", `{"id":8,"saved":true}`)) }},
		{"a watch rule", true, func() {
			if err := withDB(true, func(ctx context.Context, db *DB) error { return setWatchRule(ctx, db, "pear", "title=/pear/") }); err != nil {
				t.Fatal(err)
			}
		}},
		{"asset heal's booking (D43)", true, func() {
			if err := st.Write(ctx, func(tx *engine.Tx) error {
				found, err := tx.SetAssetSize(ctx, key, 999)
				if err == nil && !found {
					err = fmt.Errorf("%s has no asset_refs row", key)
				}
				return err
			}); err != nil {
				t.Fatal(err)
			}
		}},
		{"store check --repair (D44)", true, func() {
			if _, err := st.Repair(ctx); err != nil {
				t.Fatal(err)
			}
		}},
		{"a recipe edit", false, func() { mustOK(doReq(t, newMux(), "PUT", "/api/recipes/x", `{"pipe":["#sanitize"]}`)) }},
		{"the dd default", false, func() { mustOK(doReq(t, newMux(), "PUT", "/api/dedup", `{"days":14}`)) }},
		// rprof is in the body, so setting and clearing the relevance profile
		// both move the ETag (D189).
		{"a relevance profile set", true, setProfile("I follow example things")},
		{"the relevance profile cleared", true, setProfile("")},
	} {
		tag := stateTag(t)
		wantRProf = nil
		c.write()
		req := httptest.NewRequest("GET", "/api/state", nil)
		req.Host = "localhost"
		req.Header.Set("If-None-Match", tag)
		rec := httptest.NewRecorder()
		newMux().ServeHTTP(rec, req)
		switch {
		case c.visible && (rec.Code != http.StatusOK || rec.Result().Header.Get("ETag") == tag):
			t.Errorf("%s: conditional GET = %d, ETag %s → %s; want 200 with a new tag", c.name, rec.Code, tag, rec.Result().Header.Get("ETag"))
		case !c.visible && rec.Code != http.StatusNotModified:
			t.Errorf("%s: conditional GET = %d, want 304 (state did not change)", c.name, rec.Code)
		}
		if wantRProf != nil && rec.Code == http.StatusOK {
			var s stateWire
			if err := jsonx.Unmarshal(rec.Body.Bytes(), &s); err != nil {
				t.Fatalf("%s: %v", c.name, err)
			}
			if s.RProf != *wantRProf {
				t.Errorf("%s: rprof = %v, want %v", c.name, s.RProf, *wantRProf)
			}
		}
	}
}

// shapeErrs checks a decoded JSON value against a DTO's Go type: every key
// without omitempty or omitzero present, no undeclared key, null only where the type is
// a map, slice or pointer without ts:"nonnull", recursively into structs,
// pointers, slices, arrays (of exactly their length) and map values.
func shapeErrs(path string, v any, typ reflect.Type) []string {
	switch typ.Kind() {
	case reflect.Pointer:
		if v == nil {
			return nil
		}
		return shapeErrs(path, v, typ.Elem())
	case reflect.Struct:
		m, ok := v.(map[string]any)
		if !ok {
			return []string{fmt.Sprintf("%s: %T, want an object", path, v)}
		}
		var errs []string
		declared := map[string]bool{}
		for fld := range typ.Fields() {
			name, opts, _ := strings.Cut(fld.Tag.Get("json"), ",")
			declared[name] = true
			val, present := m[name]
			switch {
			case !present && !strings.Contains(opts, "omitempty") && !strings.Contains(opts, "omitzero"):
				errs = append(errs, fmt.Sprintf("%s.%s: missing", path, name))
			case present && val == nil:
				k := fld.Type.Kind()
				if (k != reflect.Map && k != reflect.Slice && k != reflect.Pointer) || fld.Tag.Get("ts") == "nonnull" {
					errs = append(errs, fmt.Sprintf("%s.%s: null", path, name))
				}
			case present:
				errs = append(errs, shapeErrs(path+"."+name, val, fld.Type)...)
			}
		}
		for k := range m {
			if !declared[k] {
				errs = append(errs, fmt.Sprintf("%s.%s: undeclared", path, k))
			}
		}
		return errs
	case reflect.Slice, reflect.Array:
		a, ok := v.([]any)
		if !ok {
			return []string{fmt.Sprintf("%s: %T, want an array", path, v)}
		}
		if typ.Kind() == reflect.Array && len(a) != typ.Len() {
			return []string{fmt.Sprintf("%s: %d elements, want %d", path, len(a), typ.Len())}
		}
		var errs []string
		for i, e := range a {
			errs = append(errs, shapeErrs(fmt.Sprintf("%s[%d]", path, i), e, typ.Elem())...)
		}
		return errs
	case reflect.Map:
		m, ok := v.(map[string]any)
		if !ok {
			return []string{fmt.Sprintf("%s: %T, want an object", path, v)}
		}
		var errs []string
		for k, e := range m {
			errs = append(errs, shapeErrs(path+"["+k+"]", e, typ.Elem())...)
		}
		return errs
	case reflect.String:
		if _, ok := v.(string); !ok {
			return []string{fmt.Sprintf("%s: %T, want a string", path, v)}
		}
	case reflect.Bool:
		if _, ok := v.(bool); !ok {
			return []string{fmt.Sprintf("%s: %T, want a boolean", path, v)}
		}
	default:
		if n, ok := v.(float64); !ok || n != float64(int64(n)) {
			return []string{fmt.Sprintf("%s: %v, want an integer", path, v)}
		}
	}
	return nil
}

// jsonKeys is a DTO's json key set, in declaration order.
func jsonKeys(typ reflect.Type) []string {
	var out []string
	for field := range typ.Fields() {
		name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
		out = append(out, name)
	}
	return out
}

// "The json tags are the wire contract" is a tested statement: real responses
// on an empty and a seeded store match their DTOs, and the DTOs' key sets are
// spec §4.1's, written out here. The seeded store has an untagged healthy
// feed, a titleless article and a feed that recovered from an error, so
// D56's always-present fields are seen at their zero values.
func TestAPIResponsesMatchTheirDTOs(t *testing.T) {
	for typ, want := range map[reflect.Type]string{
		reflect.TypeFor[stateWire]():         "v instance gen rgen fetched_at last_id feeds saved sf watch categories uncategorized csort cgen tgen rprof",
		reflect.TypeFor[stateFeedWire]():     "title url tag nt exp wm ferr last_ok fail_streak last_new cb ab total unread ut",
		reflect.TypeFor[watchStateWire]():    "total unread ut since",
		reflect.TypeFor[categoryStateWire](): "name parent pos total unread ut",
		reflect.TypeFor[countsWire]():        "total unread ut",
		reflect.TypeFor[cardWire]():          "id f w t read tier",
		reflect.TypeFor[listAtWire]():        "gen rgen cards at more_older more_newer newer_unread",
		reflect.TypeFor[listPageWire]():      "gen rgen cards more_older more_newer newer_unread",
		reflect.TypeFor[setLaneWire]():       "gen rgen cards truncated",
		reflect.TypeFor[markWire]():          "rgen changed unread ut watch wut cat cut",
		reflect.TypeFor[savedWire]():         "rgen",
		reflect.TypeFor[errorWire]():         "error",
	} {
		if got := strings.Join(jsonKeys(typ), " "); got != want {
			t.Errorf("%s keys = %q, want spec §4.1's %q", typ.Name(), got, want)
		}
	}
	check := func(c contractReq, typ reflect.Type, status int) map[string]any {
		t.Helper()
		rec := c.do(t, newMux())
		if rec.Code != status {
			t.Fatalf("%s %s = %d (%s), want %d", c.method, c.target, rec.Code, rec.Body, status)
		}
		var v map[string]any
		if err := jsonx.Unmarshal(rec.Body.Bytes(), &v); err != nil {
			t.Fatalf("%s %s: %v", c.method, c.target, err)
		}
		for _, e := range shapeErrs(typ.Name(), v, typ) {
			t.Errorf("%s %s: %s", c.method, c.target, e)
		}
		return v
	}
	setupTestDB(t)
	check(get("/api/state"), reflect.TypeFor[stateWire](), 200)
	check(get("/api/list?lane=all&at=newest&i={i}"), reflect.TypeFor[listAtWire](), 200)
	check(get("/api/list?lane=saved&i={i}"), reflect.TypeFor[setLaneWire](), 200)

	news, _, _ := seedReaderFixture(t)
	editFeed(t, news.id, func(f *Feed) { f.FetchError, f.FailStreak = "timeout", 3 })
	editFeed(t, news.id, func(f *Feed) { f.FetchError, f.FailStreak = "", 0 })
	state := check(get("/api/state"), reflect.TypeFor[stateWire](), 200)
	if fd := state["feeds"].(map[string]any)[fmt.Sprint(news.id)].(map[string]any); fd["ferr"] != "" || fd["fail_streak"] != 0.0 {
		t.Errorf("a recovered feed: ferr %v, fail_streak %v; want both present at their zero values", fd["ferr"], fd["fail_streak"])
	}
	at := check(get("/api/list?lane=all&at=1&limit=3&i={i}"), reflect.TypeFor[listAtWire](), 200)
	if c := at["at"].(map[string]any); c["t"] != "" {
		t.Errorf("a titleless card: t = %v, want \"\"", c["t"])
	}
	check(get("/api/list?lane=f:99&at=1&i={i}"), reflect.TypeFor[listAtWire](), 200)
	check(get("/api/list?lane=all&before=5&i={i}"), reflect.TypeFor[listPageWire](), 200)
	check(get("/api/list?lane=all&after=5&i={i}"), reflect.TypeFor[listPageWire](), 200)
	check(get("/api/list?lane=saved&i={i}"), reflect.TypeFor[setLaneWire](), 200)
	check(get("/api/list?lane=search&q=apple&at=newest&i={i}"), reflect.TypeFor[listAtWire](), 200)
	check(get("/api/list?lane=search&q=apple&before=5&i={i}"), reflect.TypeFor[listPageWire](), 200)
	check(get("/api/list?lane=all&at=newest&tier=2&i={i}"), reflect.TypeFor[listAtWire](), 200) // D189
	check(post("/api/read?i={i}", `{"ids":[0,1],"read":true}`), reflect.TypeFor[markWire](), 200)
	check(post("/api/read/lane?i={i}", `{"lane":"w:apple","upto":11}`), reflect.TypeFor[markWire](), 200)
	check(post("/api/read/lane?i={i}", `{"lane":"c:none","upto":11}`), reflect.TypeFor[markWire](), 200)
	check(post("/api/read/lane?i={i}", `{"lane":"all","upto":11,"tier":2}`), reflect.TypeFor[markWire](), 200)
	check(post("/api/saved?i={i}", `{"id":0,"saved":true}`), reflect.TypeFor[savedWire](), 200)
	check(get("/api/list?lane=all&i={i}"), reflect.TypeFor[errorWire](), 400)
	check(get("/api/list?lane=all&at=newest&i=wrong"), reflect.TypeFor[errorWire](), 412)
	check(get("/api/article/13?i={i}"), reflect.TypeFor[errorWire](), 404)
	check(get("/api/article/12?i={i}"), reflect.TypeFor[errorWire](), 410)
	check(post("/api/saved?i={i}", `{"id":99,"saved":true}`), reflect.TypeFor[errorWire](), 404)
}

// GET /api/state carries the category tree (D136): the live
// branches by id with their counters, "No category" apart, csort false while
// the process has no sorter, and cgen; a sorting write below the top of the
// sorted hits moves cgen and the ETag; both marks answer cat, the sentinel
// under -1.
func TestStateAndMarksCarryCategories(t *testing.T) {
	seedReaderFixture(t)
	st, err := openStore(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var offers, shoes, tv int64
	if err := st.Write(ctx, func(tx *engine.Tx) (err error) {
		if offers, err = tx.AddCategory(ctx, engine.NewCategory{Parent: engine.TopLevel, Name: "offers"}); err != nil {
			return err
		}
		if shoes, err = tx.AddCategory(ctx, engine.NewCategory{Parent: offers, Name: "shoes", Description: "zzdescription"}); err != nil {
			return err
		}
		tv, err = tx.CategoryTreeVersion(ctx)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	apply := func(vs ...engine.SortVerdict) {
		t.Helper()
		if err := st.Write(ctx, func(tx *engine.Tx) error { _, _, err := tx.ApplySorts(ctx, tv, vs); return err }); err != nil {
			t.Fatal(err)
		}
	}
	apply(engine.SortVerdict{ID: 8, Categories: []int64{shoes}}, engine.SortVerdict{ID: 9})
	stateBody := func() (map[string]any, string) {
		t.Helper()
		rec := readerReq(t, newMux(), "GET", "/api/state", "")
		if rec.Code != http.StatusOK {
			t.Fatalf("state %d (%s)", rec.Code, rec.Body)
		}
		var v map[string]any
		if err := jsonx.Unmarshal(rec.Body.Bytes(), &v); err != nil {
			t.Fatal(err)
		}
		return v, rec.Header().Get("ETag")
	}
	state, tag0 := stateBody()
	if state["csort"] != false {
		t.Errorf("csort = %v, want false with no sorter", state["csort"])
	}
	cats := state["categories"].(map[string]any)
	if len(cats) != 2 {
		t.Fatalf("categories = %v, want the two branches", cats)
	}
	if c := cats[fmt.Sprint(shoes)].(map[string]any); c["name"] != "shoes" || c["parent"] != float64(offers) || c["total"] != 1.0 || c["unread"] != 1.0 {
		t.Errorf("shoes = %v", c)
	}
	if c := cats[fmt.Sprint(offers)].(map[string]any); c["parent"] != -1.0 || c["pos"] != 0.0 || c["total"] != 1.0 {
		t.Errorf("offers = %v", c)
	}
	if u := state["uncategorized"].(map[string]any); u["total"] != 1.0 || u["unread"] != 1.0 {
		t.Errorf("uncategorized = %v, want 1/1", u)
	}
	if strings.Contains(fmt.Sprint(state), "zzdescription") {
		t.Errorf("state carries a category description: %v", state)
	}
	cgen0 := state["cgen"].(float64)

	apply(engine.SortVerdict{ID: 2, Categories: []int64{shoes}}) // below the sorted top (9)
	state, tag1 := stateBody()
	if state["cgen"].(float64) <= cgen0 || tag1 == tag0 {
		t.Errorf("a sorting write below the top: cgen %v -> %v, ETag %s -> %s; want both moved", cgen0, state["cgen"], tag0, tag1)
	}

	// D189: a tier write moves tgen and the ETag, at any id; a
	// hit set left as it was leaves cgen.
	tgen0, cgen1 := state["tgen"].(float64), state["cgen"].(float64)
	apply(engine.SortVerdict{ID: 2, Categories: []int64{shoes}, Tier: new(engine.TierMust)})
	state, tag2 := stateBody()
	if state["tgen"].(float64) <= tgen0 || state["cgen"].(float64) != cgen1 || tag2 == tag1 {
		t.Errorf("a tier write: tgen %v -> %v, cgen %v -> %v, ETag %s -> %s; want tgen and the ETag moved, cgen not",
			tgen0, state["tgen"], cgen1, state["cgen"], tag1, tag2)
	}

	for _, c := range []struct{ target, body string }{
		{"/api/read", `{"ids":[2,9],"read":true}`},
		{"/api/read/lane", `{"lane":"c:none","upto":11}`},
		{"/api/read/lane", fmt.Sprintf(`{"lane":"c:%d","upto":11}`, offers)},
	} {
		rec := readerReq(t, newMux(), "POST", c.target, c.body)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s %s = %d (%s)", c.target, c.body, rec.Code, rec.Body)
		}
		var m struct {
			Cat map[string]int64 `json:"cat"`
		}
		if err := jsonx.Unmarshal(rec.Body.Bytes(), &m); err != nil || m.Cat == nil {
			t.Fatalf("%s %s: cat missing in %s (%v)", c.target, c.body, rec.Body, err)
		}
		if _, ok := m.Cat["-1"]; !ok {
			t.Errorf("%s %s: cat = %v, want the sentinel under -1", c.target, c.body, m.Cat)
		}
	}
	// A mark that touches no branch still answers an object.
	if rec := readerReq(t, newMux(), "POST", "/api/read", `{"ids":[],"read":true}`); !strings.Contains(rec.Body.String(), `"cat":{}`) {
		t.Errorf("an empty mark: %s, want \"cat\":{}", rec.Body)
	}
}

// The leak-shrinker survives the private API (spec §4.1): GET /api/state
// carries no rule spec, recipe, pipe, ingest, secret scope, dedup setting or
// fetch validator, under any key or as any value.
func TestStateCarriesNoConfig(t *testing.T) {
	db, _ := setupTestDB(t)
	mustOK := func(rec *httptest.ResponseRecorder) {
		t.Helper()
		if rec.Code != http.StatusOK {
			t.Fatalf("%d (%s)", rec.Code, rec.Body)
		}
	}
	// Over HTTP a recipe may only name a stored command (D114) with a scope the
	// store already grants it (D200): the CLI's path stores both first.
	storeGrant(t, "zzrecipe", []string{"zzrecipescope"}, "echo zzrecipeingest")
	mustOK(doReq(t, newMux(), "PUT", "/api/recipes/zzrecipe", `{"ingest":"echo zzrecipeingest","pipe":["#sanitize"],"secrets":["zzrecipescope"]}`))
	mustOK(doReq(t, newMux(), "PUT", "/api/dedup", `{"days":17}`))
	seedFeed(t, db, &Feed{
		Title: "F", URL: "https://f.example/feed", Recipe: "zzrecipe", Ingest: "echo zzingest",
		Pipe: []string{"#sanitize", "zzpipe-command"}, Secrets: []string{"zzscope"}, DedupDays: 7, DedupTitle: true,
		ETag: `"zzetag"`, LastModified: "zzlastmodified",
	})
	if err := withDB(true, func(ctx context.Context, db *DB) error {
		// The feed's window (D92: seen rows, once feeds.bg).
		if err := db.Tx().SetSeenWindow(ctx, 0, []uint32{1, 2}, 0); err != nil {
			return err
		}
		return setWatchRule(ctx, db, "r", "title=/zzpattern/")
	}); err != nil {
		t.Fatal(err)
	}
	body := doReq(t, newMux(), "GET", "/api/state", "").Body.String()
	if strings.Contains(body, "zz") {
		t.Errorf("state carries operator config:\n%s", body)
	}
	var v map[string]any
	if err := jsonx.Unmarshal([]byte(body), &v); err != nil {
		t.Fatal(err)
	}
	var keys []string
	var walk func(any)
	walk = func(x any) {
		switch x := x.(type) {
		case map[string]any:
			for k, e := range x {
				keys = append(keys, k)
				walk(e)
			}
		case []any:
			for _, e := range x {
				walk(e)
			}
		}
	}
	walk(v)
	for _, k := range keys {
		if slices.Contains([]string{"recipe", "recipes", "pipe", "ingest", "secrets", "dd", "dt", "etag", "last_modified", "spec", "match"}, k) {
			t.Errorf("state carries the config key %q", k)
		}
	}
}

// ---- The srr fix's guard and attack corpus, extended to the reader routes.
// Each test below sends the request shapes of its namesake in
// cmd_serve_test.go, which stays as it is (3b-d).

// TestServeHostGuardFetchDestination's rows for the reader: markup's
// destinations are refused on every reader route — including a form-shaped
// POST /api/read — while fetch() (empty) and a client without fetch metadata
// pass; /assets/* is loaded as markup and passes every destination.
func TestReaderHostGuardFetchDestination(t *testing.T) {
	seedReaderFixture(t)
	key := putAssetFile(t, "assets/ab/0123456789abcdef.png", []byte("png"))
	for _, tc := range []struct {
		method, target, dest string
		want                 int
	}{
		{"GET", "/api/state", "image", 403},
		{"GET", "/api/state", "script", 403},
		{"GET", "/api/state", "document", 403},
		{"GET", "/api/state", "iframe", 403},
		{"GET", "/api/list?lane=all&at=newest&i={i}", "image", 403},
		{"GET", "/api/list?lane=all&at=newest&i={i}", "script", 403},
		{"GET", "/api/list?lane=all&at=newest&i={i}", "document", 403},
		{"GET", "/api/list?lane=all&at=newest&i={i}", "iframe", 403},
		{"GET", "/api/article/0?i={i}", "image", 403},
		{"GET", "/api/article/0?i={i}", "script", 403},
		{"GET", "/api/article/0?i={i}", "document", 403},
		{"GET", "/api/article/0?i={i}", "iframe", 403},
		{"POST", "/api/read?i={i}", "document", 403}, // a form post
		{"POST", "/api/read?i={i}", "iframe", 403},   // a form posted into a frame
		{"POST", "/api/saved?i={i}", "document", 403},
		{"POST", "/api/read/lane?i={i}", "document", 403},

		{"GET", "/api/state", "empty", 200},
		{"GET", "/api/state", "", 200},
		{"GET", "/api/list?lane=all&at=newest&i={i}", "empty", 200},
		{"GET", "/api/list?lane=all&at=newest&i={i}", "", 200},
		{"GET", "/api/article/0?i={i}", "empty", 200},
		{"GET", "/api/article/0?i={i}", "", 200},

		{"GET", "/" + key, "image", 200},
		{"GET", "/" + key, "video", 200},
		{"GET", "/" + key, "audio", 200},
		{"GET", "/" + key, "document", 200},
		{"GET", "/" + key, "script", 200},
	} {
		req := httptest.NewRequest(tc.method, strings.ReplaceAll(tc.target, "{i}", storeInstance(t)), nil)
		req.Host = "localhost:8088"
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		if tc.method != http.MethodGet && tc.method != http.MethodHead {
			req.Header.Set("Origin", "https://drr.example.com")
		}
		if tc.dest != "" {
			req.Header.Set("Sec-Fetch-Dest", tc.dest)
		}
		rec := httptest.NewRecorder()
		newMuxFS(testShell).ServeHTTP(rec, req)
		if rec.Code != tc.want {
			t.Errorf("%s %s with Sec-Fetch-Dest %q = %d, want %d (%s)", tc.method, tc.target, tc.dest, rec.Code, tc.want, rec.Body)
		}
	}
}

// TestServeHostGuardFetchMode's rows for the reader: an <a ping> to a mark
// route and a <link rel=prefetch> of an article are destination "empty" in
// mode "no-cors", and refused; the reader's keepalive fetch() runs in "cors"
// and passes.
func TestReaderHostGuardFetchMode(t *testing.T) {
	seedReaderFixture(t)
	rgen := readerSettings(t).RGen
	for _, tc := range []struct {
		name, method, target, mode, contentType, body string
		want                                          int
	}{
		{"a ping at /api/read", "POST", "/api/read?i={i}", "no-cors", "text/ping", "PING", 403},
		{"a ping at /api/saved", "POST", "/api/saved?i={i}", "no-cors", "text/ping", "PING", 403},
		{"a ping at /api/read/lane", "POST", "/api/read/lane?i={i}", "no-cors", "text/ping", "PING", 403},
		{"a prefetch of an article", "GET", "/api/article/0?i={i}", "no-cors", "", "", 403},
		{"a prefetch of a list", "GET", "/api/list?lane=all&at=newest&i={i}", "no-cors", "", "", 403},
	} {
		req := httptest.NewRequest(tc.method, strings.ReplaceAll(tc.target, "{i}", storeInstance(t)), strings.NewReader(tc.body))
		req.Host = "localhost:8088"
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		req.Header.Set("Sec-Fetch-Dest", "empty")
		req.Header.Set("Sec-Fetch-Mode", tc.mode)
		if tc.method == http.MethodPost {
			req.Header.Set("Origin", "https://drr.example.com")
		}
		if tc.contentType != "" {
			req.Header.Set("Content-Type", tc.contentType)
		}
		rec := httptest.NewRecorder()
		newMux().ServeHTTP(rec, req)
		if rec.Code != tc.want {
			t.Errorf("%s = %d, want %d (%s)", tc.name, rec.Code, tc.want, rec.Body)
		}
	}
	if readerSettings(t).RGen != rgen {
		t.Error("a refused ping wrote")
	}
	req := httptest.NewRequest("POST", withI(t, "/api/read"), strings.NewReader(`{"ids":[0],"read":true}`))
	req.Host = "localhost:8088"
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	req.Header.Set("Sec-Fetch-Dest", "empty")
	req.Header.Set("Sec-Fetch-Mode", "cors")
	req.Header.Set("Origin", "https://drr.example.com")
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	newMux().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("the reader's keepalive fetch() = %d, want 200 (%s)", rec.Code, rec.Body)
	}
}

// An <img src="/api/read?ids=0&read=true&i=…"> cannot mark: its destination
// is refused (403), and the same GET without fetch metadata has no route
// (405). Either way nothing is written.
func TestServeImageCannotMark(t *testing.T) {
	seedReaderFixture(t)
	rgen := readerSettings(t).RGen
	for _, dest := range []string{"image", ""} {
		req := httptest.NewRequest("GET", withI(t, "/api/read?ids=0&read=true"), nil)
		req.Host = "localhost:8088"
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		if dest != "" {
			req.Header.Set("Sec-Fetch-Dest", dest)
		}
		rec := httptest.NewRecorder()
		newMux().ServeHTTP(rec, req)
		want := http.StatusForbidden
		if dest == "" {
			want = http.StatusMethodNotAllowed
		}
		if rec.Code != want {
			t.Errorf("GET /api/read (dest %q) = %d, want %d", dest, rec.Code, want)
		}
	}
	if readerSettings(t).RGen != rgen {
		t.Error("a GET marked")
	}
}

// readerPosts are the three reader write routes and a valid body each.
var readerPosts = []struct{ path, body string }{
	{"/api/read", `{"ids":[0],"read":true}`},
	{"/api/read/lane", `{"lane":"all","upto":3}`},
	{"/api/saved", `{"id":0,"saved":true}`},
}

// TestServeJSONBodyRequiresJSONContentType's rows for the reader: with a
// valid i, anything but application/json is 415 and nothing is written.
func TestReaderJSONBodyRequiresJSONContentType(t *testing.T) {
	seedReaderFixture(t)
	rgen := readerSettings(t).RGen
	for _, rt := range readerPosts {
		for _, ct := range []string{
			"",
			"text/plain",
			"text/plain;charset=UTF-8",
			"application/x-www-form-urlencoded",
			"multipart/form-data; boundary=x",
			"application/jsonx",
			"application/json, text/plain",
		} {
			rec := doRawReq(t, newMux(), "POST", withI(t, rt.path), ct, rt.body)
			if rec.Code != http.StatusUnsupportedMediaType {
				t.Errorf("POST %s with Content-Type %q = %d, want 415 (%s)", rt.path, ct, rec.Code, rec.Body)
			}
		}
	}
	if readerSettings(t).RGen != rgen {
		t.Error("a non-JSON body wrote")
	}
}

// TestServeJSONBodyRejectsTrailingData's rows for the reader: one JSON value
// and nothing after it, else 400 from the decode and nothing written.
func TestReaderJSONBodyRejectsTrailingData(t *testing.T) {
	seedReaderFixture(t)
	rgen := readerSettings(t).RGen
	for _, rt := range readerPosts {
		for _, tail := range []string{"\n" + rt.body, " trailing-garbage", "}", "]"} {
			rec := readerReq(t, newMux(), "POST", rt.path, rt.body+tail)
			if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "decode request body") {
				t.Errorf("POST %s with %q after the value = %d (%s), want 400 from the decode", rt.path, tail, rec.Code, rec.Body)
			}
		}
	}
	if readerSettings(t).RGen != rgen {
		t.Error("a body with trailing data wrote")
	}
}

// TestServeJSONBodyRejectsDuplicateNamesAndInvalidUTF8's rows for the reader:
// 400 from the decode and nothing written. A member's name matches its field
// exactly, so a wrong-case name sets nothing and the body is missing its
// required members (D95).
func TestReaderJSONBodyRejectsDuplicateNamesAndInvalidUTF8(t *testing.T) {
	seedReaderFixture(t)
	rgen := readerSettings(t).RGen
	for _, rt := range []struct{ path, body, want string }{
		{"/api/read", `{"ids":[],"read":true,"ids":[0]}`, "decode request body"},
		{"/api/read", "{\"ids\":[0],\"read\":true,\"note\":\"\xff\"}", "decode request body"},
		{"/api/read/lane", `{"lane":"f:99","upto":3,"lane":"all"}`, "decode request body"},
		{"/api/read/lane", "{\"lane\":\"all\xff\",\"upto\":3}", "decode request body"},
		{"/api/saved", `{"id":0,"saved":false,"saved":true}`, "decode request body"},
		{"/api/saved", "{\"id\":0,\"saved\":true,\"note\":\"\xc3(\"}", "decode request body"},
		{"/api/read", `{"IDS":[0],"Read":true}`, "needs ids"},
		{"/api/read/lane", `{"Lane":"all","UPTO":3}`, "needs lane and upto"},
		{"/api/saved", `{"ID":0,"Saved":true}`, "needs id and saved"},
	} {
		rec := readerReq(t, newMux(), "POST", rt.path, rt.body)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), rt.want) {
			t.Errorf("POST %s %q = %d (%s), want 400 naming %q", rt.path, rt.body, rec.Code, rec.Body, rt.want)
		}
	}
	if readerSettings(t).RGen != rgen {
		t.Error("a refused body wrote")
	}
}

// TestServeJSONBodyAllowsTrailingWhitespace's rows for the reader.
func TestReaderJSONBodyAllowsTrailingWhitespace(t *testing.T) {
	seedReaderFixture(t)
	for _, rt := range readerPosts {
		for _, tail := range []string{"\n", " \t\r\n"} {
			if rec := readerReq(t, newMux(), "POST", rt.path, rt.body+tail); rec.Code != http.StatusOK {
				t.Errorf("POST %s with %q after the value = %d, want 200 (%s)", rt.path, tail, rec.Code, rec.Body)
			}
		}
	}
}

// TestServeSecHeaders' rows for the reader: the API set on every reader
// answer and on every guard 403 — /assets/'s included — while a served
// asset carries the asset set instead.
func TestReaderSecHeaders(t *testing.T) {
	seedReaderFixture(t)
	key := putAssetFile(t, "assets/ab/0123456789abcdef.png", []byte("png"))
	api := map[string]string{"Content-Security-Policy": webUICSP, "X-Content-Type-Options": "nosniff", "Referrer-Policy": "no-referrer", "X-Frame-Options": "DENY"}
	expect := func(name string, rec *httptest.ResponseRecorder, want map[string]string) {
		t.Helper()
		for k, v := range want {
			if got := rec.Result().Header.Get(k); got != v {
				t.Errorf("%s (%d): %s = %q, want %q", name, rec.Code, k, got, v)
			}
		}
	}
	h := newMuxFS(testShell)
	expect("GET /api/state", doReq(t, h, "GET", "/api/state", ""), api)
	expect("GET /api/list", readerReq(t, h, "GET", "/api/list?lane=all&at=newest", ""), api)
	expect("GET /api/article/0", readerReq(t, h, "GET", "/api/article/0", ""), api)
	expect("GET /api/article/13 (404)", readerReq(t, h, "GET", "/api/article/13", ""), api)
	expect("POST /api/read", readerReq(t, h, "POST", "/api/read", `{"ids":[0],"read":true}`), api)
	expect("GET /"+key, doReq(t, h, "GET", "/"+key, ""), map[string]string{"Content-Security-Policy": "sandbox", "X-Content-Type-Options": "nosniff", "X-Frame-Options": "", "Referrer-Policy": ""})
	for _, target := range []string{"/api/state", "/" + key} {
		req := httptest.NewRequest("GET", target, nil)
		req.Host = "evil.example.com"
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Errorf("non-loopback Host %s = %d, want 403", target, rec.Code)
		}
		expect("non-loopback Host "+target+" (403)", rec, api)
	}
}

// TestServeNoCORSHeaders' rows for the reader.
func TestReaderNoCORSHeaders(t *testing.T) {
	seedReaderFixture(t)
	key := putAssetFile(t, "assets/ab/0123456789abcdef.png", []byte("png"))
	h := newMuxFS(testShell)
	for _, target := range []string{"/api/state", withI(t, "/api/list?lane=all&at=newest"), "/" + key} {
		rec := doReq(t, h, "GET", target, "")
		for k := range rec.Result().Header {
			if strings.HasPrefix(k, "Access-Control-") {
				t.Errorf("GET %s emitted %s", target, k)
			}
		}
	}
}

// TestServeHostGuardRejectsNonLoopback's and …CrossOrigin's rows for the
// reader: /api/state and /assets/<key>.
func TestReaderHostGuardRejectsNonLoopbackAndCrossOrigin(t *testing.T) {
	seedReaderFixture(t)
	key := putAssetFile(t, "assets/ab/0123456789abcdef.png", []byte("png"))
	for _, target := range []string{"/api/state", "/" + key} {
		for name, set := range map[string]func(*http.Request){
			"non-loopback Host": func(r *http.Request) { r.Host = "evil.example.com" },
			"cross-origin":      func(r *http.Request) { r.Host = "localhost"; r.Header.Set("Origin", "http://evil.example.com") },
		} {
			req := httptest.NewRequest("GET", target, nil)
			set(req)
			rec := httptest.NewRecorder()
			newMux().ServeHTTP(rec, req)
			if rec.Code != http.StatusForbidden {
				t.Errorf("%s GET %s = %d, want 403", name, target, rec.Code)
			}
		}
	}
}

// proxiedReq is a production reader request: through the reverse proxy, with
// the rewritten loopback Host, the browser's non-loopback Origin (D40) and
// Sec-Fetch-Site; keepalive adds the outbox pagehide flush's fetch metadata.
func proxiedReq(t *testing.T, host, site, method, target, body string, keepalive bool) *httptest.ResponseRecorder {
	t.Helper()
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, withI(t, target), rd)
	req.Host = host
	req.Header.Set("Origin", "https://drr.example.com")
	if site != "" {
		req.Header.Set("Sec-Fetch-Site", site)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if keepalive {
		req.Header.Set("Sec-Fetch-Mode", "cors")
		req.Header.Set("Sec-Fetch-Dest", "empty")
	}
	rec := httptest.NewRecorder()
	newMux().ServeHTTP(rec, req)
	return rec
}

// TestServeHostGuardProxiedOrigin's rows for the reader: every reader write
// arrives through the proxy with a loopback Host and the browser's
// non-loopback Origin, and passes only when Sec-Fetch-Site says same-origin —
// in the plain shape and in the outbox's keepalive shape — as do the reads.
// Step 5's browser suite runs without the proxy, so nothing else covers it.
func TestReaderProxiedOrigin(t *testing.T) {
	seedReaderFixture(t)
	reqs := append([]struct{ path, body string }{{"/api/list?lane=all&at=newest", ""}, {"/api/article/0", ""}}, readerPosts...)
	for _, r := range reqs {
		method := "GET"
		if r.body != "" {
			method = "POST"
		}
		for _, keepalive := range []bool{false, true} {
			for site, want := range map[string]int{"same-origin": 200, "cross-site": 403, "same-site": 403, "": 403} {
				if rec := proxiedReq(t, "localhost:8088", site, method, r.path, r.body, keepalive); rec.Code != want {
					t.Errorf("%s %s (keepalive %v) with Sec-Fetch-Site %q = %d, want %d (%s)", method, r.path, keepalive, site, rec.Code, want, rec.Body)
				}
			}
		}
	}
}

// TestServeHostGuardRebindingDespiteSameOrigin's rows for the reader: a
// DNS-rebinding page is same-origin to the browser, but its Host is not
// loopback, so every reader write and read is refused whatever its fetch
// metadata, and nothing is written.
func TestReaderRebindingDespiteSameOrigin(t *testing.T) {
	seedReaderFixture(t)
	rgen := readerSettings(t).RGen
	reqs := append([]struct{ path, body string }{{"/api/list?lane=all&at=newest", ""}, {"/api/article/0", ""}}, readerPosts...)
	for _, r := range reqs {
		method := "GET"
		if r.body != "" {
			method = "POST"
		}
		for _, keepalive := range []bool{false, true} {
			if rec := proxiedReq(t, "evil.example.com:8088", "same-origin", method, r.path, r.body, keepalive); rec.Code != http.StatusForbidden {
				t.Errorf("rebound %s %s (keepalive %v) = %d, want 403", method, r.path, keepalive, rec.Code)
			}
		}
	}
	if readerSettings(t).RGen != rgen {
		t.Error("a rebound request wrote")
	}
}

// D204: the configuration editor's routes under the baseline
// (spec §2.6). GET /api/config, POST /api/config/plan and POST
// /api/config/apply require a loopback Host (a rebound page's same-origin
// metadata does not help), answer only fetch()-shaped requests (no document
// navigation, unlike GET /api/export, and no markup's no-cors ping or
// prefetch), take only a JSON body labelled application/json and decoded
// strictly (one value, no member named twice, none unknown), carry the API
// header set, and answer a wrong method 405. GET has no side effect, and no
// refused request writes; the proxied fetch() shape passes.
func TestServeContractConfigRoutes(t *testing.T) {
	seedConfigFixture(t)
	y := routeOpen(t)
	edited := replaceOnce(t, y, "tag: news", "tag: world")
	p := wireOf[wirePlan](t, routePlan(t, y, edited), http.StatusOK)
	routes := []struct{ method, path, body string }{
		{"GET", "/api/config", ""},
		{"POST", "/api/config/plan", routeBody(t, "base", y, "yaml", edited)},
		{"POST", "/api/config/apply", routeBody(t, "base", y, "yaml", edited, "plan", p.Plan)},
	}
	before, tag := storeDoc(t), stateTag(t)
	send := func(method, path, body string, set func(*http.Request)) *httptest.ResponseRecorder {
		t.Helper()
		var rd io.Reader
		if body != "" {
			rd = strings.NewReader(body)
		}
		req := httptest.NewRequest(method, path, rd)
		req.Host = "localhost:8088"
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		set(req)
		rec := httptest.NewRecorder()
		newMux().ServeHTTP(rec, req)
		return rec
	}
	refusals := map[string]func(*http.Request){
		"non-loopback Host": func(r *http.Request) { r.Host = "evil.example.com" },
		"cross-origin":      func(r *http.Request) { r.Header.Set("Origin", "http://evil.example.com") },
		"rebound": func(r *http.Request) {
			r.Host = "evil.example.com:8088"
			r.Header.Set("Origin", "https://drr.example.com")
			r.Header.Set("Sec-Fetch-Site", "same-origin")
		},
		"proxied cross-site": func(r *http.Request) {
			r.Header.Set("Origin", "https://drr.example.com")
			r.Header.Set("Sec-Fetch-Site", "cross-site")
		},
		"a ping or prefetch": func(r *http.Request) {
			r.Header.Set("Sec-Fetch-Dest", "empty")
			r.Header.Set("Sec-Fetch-Mode", "no-cors")
		},
	}
	for _, dest := range []string{"document", "image", "script", "iframe"} {
		refusals["destination "+dest] = func(r *http.Request) { r.Header.Set("Sec-Fetch-Dest", dest) }
	}
	api := map[string]string{"Content-Security-Policy": webUICSP, "X-Content-Type-Options": "nosniff", "Referrer-Policy": "no-referrer", "X-Frame-Options": "DENY"}
	for _, rt := range routes {
		for name, set := range refusals {
			rec := send(rt.method, rt.path, rt.body, set)
			if rec.Code != http.StatusForbidden {
				t.Errorf("%s %s, %s = %d, want 403 (%s)", rt.method, rt.path, name, rec.Code, rec.Body)
			}
			for k, v := range api {
				if got := rec.Result().Header.Get(k); got != v {
					t.Errorf("%s %s, %s: %s = %q, want %q", rt.method, rt.path, name, k, got, v)
				}
			}
		}
		if rt.body == "" {
			continue
		}
		for _, ct := range []string{"", "text/plain", "text/plain;charset=UTF-8", "application/x-www-form-urlencoded", "multipart/form-data; boundary=x"} {
			if rec := doRawReq(t, newMux(), rt.method, rt.path, ct, rt.body); rec.Code != http.StatusUnsupportedMediaType {
				t.Errorf("%s %s with Content-Type %q = %d, want 415", rt.method, rt.path, ct, rec.Code)
			}
		}
		inner := strings.TrimSuffix(rt.body, "}")
		for name, body := range map[string]string{
			"trailing data":     rt.body + " {}",
			"a member twice":    inner + `,"yaml":"version: 1"}`,
			"an unknown member": inner + `,"bogus":1}`,
			"a wrong-case name": strings.Replace(rt.body, `"yaml":`, `"YAML":`, 1),
			"not an object":     `["version: 1"]`,
			"invalid UTF-8":     inner + ",\"x\":\"\xff\"}",
		} {
			if rec := doReq(t, newMux(), rt.method, rt.path, body); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "decode request body") {
				t.Errorf("%s %s with %s = %d (%.300s), want 400 from the decode", rt.method, rt.path, name, rec.Code, rec.Body)
			}
		}
	}
	for _, m := range []struct{ method, path string }{
		{"POST", "/api/config"}, {"PUT", "/api/config"}, {"DELETE", "/api/config"},
		{"GET", "/api/config/plan"}, {"GET", "/api/config/apply"}, {"PUT", "/api/config/apply"},
	} {
		if rec := doReq(t, newMux(), m.method, m.path, ""); rec.Code != http.StatusMethodNotAllowed {
			t.Errorf("%s %s = %d, want 405", m.method, m.path, rec.Code)
		}
	}
	for range 2 {
		if rec := doReq(t, newMux(), "GET", "/api/config", ""); rec.Code != http.StatusOK {
			t.Fatalf("GET /api/config = %d (%s)", rec.Code, rec.Body)
		}
	}
	if after := storeDoc(t); docJSON(t, &after) != docJSON(t, &before) || stateTag(t) != tag {
		t.Fatalf("a GET or a refused request wrote:\n%s", docJSON(t, &after))
	}

	// The reader's own shape, through the proxy: fetch() in cors mode,
	// same-origin, the browser's non-loopback Origin.
	reader := func(r *http.Request) {
		r.Header.Set("Origin", "https://drr.example.com")
		r.Header.Set("Sec-Fetch-Site", "same-origin")
		r.Header.Set("Sec-Fetch-Dest", "empty")
		r.Header.Set("Sec-Fetch-Mode", "cors")
	}
	for _, rt := range routes {
		if rec := send(rt.method, rt.path, rt.body, reader); rec.Code != http.StatusOK {
			t.Errorf("the reader's %s %s = %d, want 200 (%s)", rt.method, rt.path, rec.Code, rec.Body)
		}
	}
	if f := docFeedOf(new(storeDoc(t)), 0); f.Tag != "world" {
		t.Errorf("feed 0's tag %q after the reader's apply, want world", f.Tag)
	}
}

// D227: the Origin rule takes a loopback Origin on any port,
// so a page on another loopback port (same-site to the browser) passed it,
// and the three writes that take no JSON body were simple requests such a
// page sends with no CORS preflight. A write whose Sec-Fetch-Site says
// same-site or cross-site is refused on every route, POST /api/import takes
// only an XML body (415 otherwise, as a browser predating fetch metadata
// could still send one) and answers a body over the cap 413, and nothing
// the refused requests carried is stored. Reads keep the Origin rule alone.
// The reader's own shapes pass: through the production proxy, through `make
// dev-fe`'s Parcel proxy (an Origin on another loopback port, same-origin),
// and from a client that sends no fetch metadata.
func TestServeRefusesWritesFromAnotherSite(t *testing.T) {
	setupTestDB(t)
	stubPassthroughResolve(t)
	const opml = `<opml version="2.0"><body><outline text="Evil" type="rss" xmlUrl="https://evil.example.com/feed"/></body></opml>`
	send := func(method, target, contentType, body string, header map[string]string) *httptest.ResponseRecorder {
		t.Helper()
		return contractReq{method, target, contentType, body, header}.do(t, newMux())
	}
	page := func(origin, site string) map[string]string {
		return map[string]string{"Origin": origin, "Sec-Fetch-Site": site, "Sec-Fetch-Mode": "cors", "Sec-Fetch-Dest": "empty"}
	}
	before := stateTag(t)
	for _, w := range []struct{ method, target, contentType, body string }{
		{"POST", "/api/import", "text/plain", "x=" + opml}, // the reviewer's request
		{"POST", "/api/import", "application/xml", opml},
		{"POST", "/api/fetch", "", ""},
		{"POST", "/api/store/check", "", ""},
		{"PUT", "/api/recipes/evil", "application/json", `{"pipe":["#sanitize"]}`},
	} {
		for _, h := range []map[string]string{
			page("http://localhost:3000", "same-site"),
			page("http://127.0.0.1:3000", "cross-site"),
			page("https://evil.example.com", "cross-site"),
		} {
			if rec := send(w.method, w.target, w.contentType, w.body, h); rec.Code != http.StatusForbidden {
				t.Errorf("%s %s (%s) from %s, %s = %d, want 403 (%s)", w.method, w.target, w.contentType, h["Origin"], h["Sec-Fetch-Site"], rec.Code, rec.Body)
			}
		}
	}
	for _, ct := range []string{"", "text/plain", "text/plain;charset=UTF-8", "application/x-www-form-urlencoded", "multipart/form-data; boundary=x", "application/json"} {
		rec := send("POST", "/api/import", ct, "x="+opml, map[string]string{"Origin": "http://localhost:3000"})
		if rec.Code != http.StatusUnsupportedMediaType {
			t.Errorf("POST /api/import with Content-Type %q = %d, want 415 (%s)", ct, rec.Code, rec.Body)
		}
	}
	if rec := send("POST", "/api/import", "application/xml", opml+strings.Repeat(" ", maxRequestBody), nil); rec.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("POST /api/import over the cap = %d, want 413 (%.200s)", rec.Code, rec.Body)
	}
	if after := stateTag(t); after != before {
		t.Fatalf("a refused request wrote: state ETag %s, was %s", after, before)
	}
	if rec := send("GET", "/api/state", "", "", page("http://localhost:3000", "same-site")); rec.Code != http.StatusOK {
		t.Errorf("GET /api/state from another loopback port = %d, want 200", rec.Code)
	}

	for name, h := range map[string]map[string]string{
		"the dev proxy":        page("http://localhost:1234", "same-origin"),
		"the production proxy": page("https://drr.example.com", "same-origin"),
		"no fetch metadata":    nil,
	} {
		for _, ct := range []string{"application/xml", "text/xml", "application/xml; charset=utf-8"} {
			if rec := send("POST", "/api/import?dry_run=1", ct, opml, h); rec.Code != http.StatusOK {
				t.Errorf("%s: POST /api/import?dry_run=1 (%s) = %d, want 200 (%s)", name, ct, rec.Code, rec.Body)
			}
		}
		if rec := send("POST", "/api/store/check", "", "", h); rec.Code != http.StatusOK {
			t.Errorf("%s: POST /api/store/check = %d, want 200 (%s)", name, rec.Code, rec.Body)
		}
	}
	if rec := send("POST", "/api/import", "application/xml", opml, page("http://localhost:1234", "same-origin")); rec.Code != http.StatusOK {
		t.Fatalf("the dev proxy's import = %d, want 200 (%s)", rec.Code, rec.Body)
	}
	if stateTag(t) == before {
		t.Error("the dev proxy's import stored nothing")
	}
}
