package main

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"reflect"
	"testing"

	"drr/internal/jsonx"
)

// readerView is what the read API serves of globals.Store: the state, and
// each article id from 0 to last_id answered with its gzip member as the
// reader's cache stores it (a status and the bytes).
type readerView struct {
	state    stateWire
	articles map[int64]servedBody
}

type servedBody struct {
	code int
	body []byte
}

// getArticleGz is GET /api/article/{id}?i=instance with Accept-Encoding:
// gzip, the request the reader and its service worker send.
func getArticleGz(t *testing.T, h http.Handler, id int64, instance string) servedBody {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/article/%d?i=%s", id, url.QueryEscape(instance)), nil)
	req.Host = "localhost"
	req.Header.Set("Accept-Encoding", "gzip")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return servedBody{rec.Code, rec.Body.Bytes()}
}

// readerViewOf reads the state through h, then every article it covers.
func readerViewOf(t *testing.T, h http.Handler) readerView {
	t.Helper()
	rec := doRawReq(t, h, http.MethodGet, "/api/state", "", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/state = %d %s", rec.Code, rec.Body)
	}
	v := readerView{articles: map[int64]servedBody{}}
	if err := jsonx.Unmarshal(rec.Body.Bytes(), &v.state); err != nil {
		t.Fatalf("state: %v", err)
	}
	for id := int64(0); id <= v.state.LastID; id++ {
		v.articles[id] = getArticleGz(t, h, id, v.state.Instance)
	}
	return v
}

// D99, the restore end to end: a store backed up by `store backup
// --assets` and served from DIR, as a restore serves it, answers the store's
// state (every count, the read and ★ Saved sets, the watch rule), every
// article's member byte for byte and the same 410 for the deleted one, and
// the asset's bytes, all under a new instance. A request carrying the old
// instance is refused (412) and writes nothing, so the reader adopts the
// restore as a replacement and drops its caches and queued marks (spec
// §4.4): the id the source allocated after the backup, which the restore
// hands out again to another article, is never answered from a cache of the
// old instance's.
func TestStoreBackupServesAsANewInstance(t *testing.T) {
	_, _, misc := seedReaderFixture(t)
	const key = "assets/0a/0123456789abcdef.webp"
	putArticlesAt(t, fixtureStamp+120, &Item{Feed: misc, Title: "Pictured", Content: `<p><img src="` + key + `"></p>`})
	writeStoreAsset(t, key, "webp bytes")
	src := readerViewOf(t, newMux())
	if src.state.LastID != 13 || len(src.state.Saved) != 2 || src.articles[12].code != http.StatusGone || len(src.state.Watch) != 1 {
		t.Fatalf("source: last_id %d, saved %v, article 12 %d, watch %v; want the reader fixture plus article 13",
			src.state.LastID, src.state.Saved, src.articles[12].code, src.state.Watch)
	}
	srcAsset := doRawReq(t, newMux(), http.MethodGet, "/"+key, "", "")
	if srcAsset.Code != http.StatusOK {
		t.Fatalf("GET /%s on the source = %d", key, srcAsset.Code)
	}

	dir := filepath.Join(t.TempDir(), "backup")
	captureCmdStdout(t)
	if err := (&StoreBackupCmd{Dir: dir, Assets: true}).Run(); err != nil {
		t.Fatalf("store backup --assets: %v", err)
	}
	// After the backup the source allocates id 14, and a reader caches it.
	putArticlesAt(t, fixtureStamp+180, &Item{Feed: misc, Title: "After", Content: "<p>in the source</p>"})
	cached := getArticleGz(t, newMux(), 14, src.state.Instance)
	if cached.code != http.StatusOK {
		t.Fatalf("GET /api/article/14 on the source = %d", cached.code)
	}

	testGlobals(t, Globals{Store: dir})
	h := newMux()
	got := readerViewOf(t, h)
	if got.state.Instance == src.state.Instance {
		t.Errorf("the restore serves the source's instance %s; want a new one", src.state.Instance)
	}
	wantState := src.state
	wantState.Instance = got.state.Instance
	if !reflect.DeepEqual(got.state, wantState) {
		t.Errorf("the restore's state:\n%+v\nwant the source's but the instance:\n%+v", got.state, wantState)
	}
	for id, w := range src.articles {
		if g := got.articles[id]; g.code != w.code || !bytes.Equal(g.body, w.body) {
			t.Errorf("article %d: the restore answers %d with %d bytes; the source %d with %d bytes", id, g.code, len(g.body), w.code, len(w.body))
		}
	}
	if rec := doRawReq(t, h, http.MethodGet, "/"+key, "", ""); rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), srcAsset.Body.Bytes()) {
		t.Errorf("GET /%s on the restore = %d with %q; want 200 with the source's %q", key, rec.Code, rec.Body, srcAsset.Body)
	}

	old := url.QueryEscape(src.state.Instance)
	for _, r := range []struct{ method, target, body string }{
		{http.MethodGet, "/api/article/0?i=" + old, ""},
		{http.MethodGet, "/api/list?lane=all&at=newest&i=" + old, ""},
		{http.MethodPost, "/api/read?i=" + old, `{"ids":[0,1,3],"read":true}`},
		{http.MethodPost, "/api/saved?i=" + old, `{"id":0,"saved":true}`},
	} {
		if rec := doReq(t, h, r.method, r.target, r.body); rec.Code != http.StatusPreconditionFailed {
			t.Errorf("%s %s with the source's instance = %d %s, want 412", r.method, r.target, rec.Code, rec.Body)
		}
	}
	if after := readerViewOf(t, h); !reflect.DeepEqual(after.state, got.state) {
		t.Errorf("the refused marks changed the restore's state:\n%+v\nwas:\n%+v", after.state, got.state)
	}

	// The restore hands id 14 out again, to another article: only its own
	// instance reaches it, and the source's cached body is never its answer.
	putArticlesAt(t, fixtureStamp+180, &Item{Feed: misc, Title: "Other", Content: "<p>in the restore</p>"})
	if b := getArticleGz(t, h, 14, got.state.Instance); b.code != http.StatusOK || bytes.Equal(b.body, cached.body) {
		t.Errorf("GET /api/article/14 on the restore = %d (the source's bytes: %t); want 200 with its own article",
			b.code, bytes.Equal(b.body, cached.body))
	}
	if b := getArticleGz(t, h, 14, src.state.Instance); b.code != http.StatusPreconditionFailed {
		t.Errorf("GET /api/article/14 on the restore with the source's instance = %d, want 412", b.code)
	}
}
