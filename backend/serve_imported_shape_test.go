package main

import (
	"bytes"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"

	"drr/engine"
	"drr/internal/jsonx"
)

// The imported shape is what `drr import srr` left in the production store
// (spec §6, retired by D118): srr's ids kept, so the feed ids and the
// article ids have gaps and both start at 0; every feed's created_at is 0
// (D48: unknown); every imported article and watch hit is read; fetched_at
// may decrease along the ids; a key whose file was gone at copy time has its
// asset_refs row with size 0; and the articles sequence can sit above the
// highest live id. buildImportedShape writes it through the engine, the way
// the importer did, minus srr.
const shapeStamp = 1_760_000_000

var (
	shapeAsset   = "assets/ab/0123456789abcdef.png"
	shapeMissing = "assets/cd/fedcba9876543210.png"
	shapePNG     = []byte("\x89PNG\r\n\x1a\nthe imported shape")
)

// shapeArticles are the shape's articles by id: feed 0 holds 0, 3 and 6,
// feed 2 holds 1 and 4, and feed 3's 7 goes with that feed, so 2, 5 and 7 are
// gaps and the sequence ends at 7. Article 3 was fetched before article 1.
var shapeArticles = map[int64]engine.ArticleData{
	0: {FeedID: 0, FetchedAt: shapeStamp - 300, Published: shapeStamp - 400, Title: "Alpha zero",
		Link: "https://a.example/0", Content: `<p>zero</p><img src="` + shapeAsset + `">`},
	1: {FeedID: 2, FetchedAt: shapeStamp - 200, Title: "Bee one", Link: "https://b.example/1", Content: "<p>one</p>"},
	3: {FeedID: 0, FetchedAt: shapeStamp - 250, Published: shapeStamp - 260, Title: "Alpha three",
		Link: "https://a.example/3", Content: `<p>three</p><img src="` + shapeMissing + `">`},
	4: {FeedID: 2, FetchedAt: shapeStamp - 100, Published: shapeStamp - 120, Title: "Bee four",
		Link: "https://b.example/4", Content: "<p>four</p>"},
	6: {FeedID: 0, FetchedAt: shapeStamp, Title: "Alpha six", Link: "https://a.example/6", Content: "<p>six</p>"},
}

// buildImportedShape builds the imported shape in the test store.
func buildImportedShape(t *testing.T) *engine.Store {
	t.Helper()
	st, err := openStore(ctx)
	if err != nil {
		t.Fatal(err)
	}
	p, err := engine.AssetPath(st.Dir(), shapeAsset)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, shapePNG, 0o640); err != nil {
		t.Fatal(err)
	}
	gone := engine.ArticleData{FeedID: 3, FetchedAt: shapeStamp, Title: "Bee seven", Content: "<p>seven</p>"}
	ids := append(slices.Sorted(maps.Keys(shapeArticles)), 7)
	if err := st.Write(ctx, func(tx *engine.Tx) error {
		for _, f := range []engine.NewFeed{
			{ID: new(0), FeedConfig: engine.FeedConfig{URL: "https://a.example/feed", Title: "Alpha", Tag: "news"}},
			{ID: new(2), FeedConfig: engine.FeedConfig{URL: "https://b.example/feed", Title: "Bee"}},
			{ID: new(3), FeedConfig: engine.FeedConfig{URL: "https://c.example/feed", Title: "Gone"}},
		} {
			if _, err := tx.InsertFeed(ctx, f); err != nil {
				return err
			}
		}
		if _, err := tx.SetWatchRule(ctx, "bee", "title=/bee/i", shapeStamp-500); err != nil {
			return err
		}
		sizes, missing, err := tx.StatAssets(ctx, []string{shapeAsset, shapeMissing})
		if err != nil {
			return err
		}
		if !slices.Equal(missing, []string{shapeMissing}) {
			return fmt.Errorf("missing assets %v, want [%s]", missing, shapeMissing)
		}
		arts := make([]engine.NewArticle, 0, len(ids))
		for _, id := range ids {
			ad, ok := shapeArticles[id]
			if !ok {
				ad = gone
			}
			p, err := engine.Prepare(ad, nil)
			if err != nil {
				return err
			}
			arts = append(arts, engine.NewArticle{ID: id, Prep: p, Read: true})
		}
		if err := tx.InsertArticles(ctx, arts, sizes); err != nil {
			return err
		}
		return tx.SetFetchedAt(ctx, shapeStamp)
	}); err != nil {
		t.Fatalf("build the imported shape: %v", err)
	}
	if err := st.Write(ctx, func(tx *engine.Tx) error {
		b, err := tx.DeleteFeedBatch(ctx, 3, engine.ExpireBudget)
		if err == nil && !b.Done {
			err = fmt.Errorf("feed 3's deletion is not done: %+v", b)
		}
		return err
	}); err != nil {
		t.Fatalf("delete feed 3: %v", err)
	}
	var feeds []engine.FeedRow
	if err := st.Read(ctx, func(tx *engine.Tx) (err error) { feeds, err = tx.Feeds(ctx); return err }); err != nil {
		t.Fatal(err)
	}
	for _, f := range feeds {
		if f.CreatedAt != 0 {
			t.Fatalf("feed %d has created_at %d: the imported shape's is 0", f.ID, f.CreatedAt)
		}
	}
	return st
}

// laneIDs answers lane's newest page and returns its card ids, failing on a
// card that is not the shape's article.
func laneIDs(t *testing.T, h http.Handler, lane string) []int64 {
	t.Helper()
	rec := readerReq(t, h, http.MethodGet, "/api/list?lane="+lane+"&at=newest", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/list lane %s = %d %s", lane, rec.Code, rec.Body)
	}
	var page listAtWire
	if err := jsonx.Unmarshal(rec.Body.Bytes(), &page); err != nil {
		t.Fatal(err)
	}
	if page.MoreOlder || page.MoreNewer {
		t.Errorf("lane %s: more_older %v, more_newer %v; want one page", lane, page.MoreOlder, page.MoreNewer)
	}
	ids := []int64{}
	for _, c := range page.Cards {
		ids = append(ids, c.ID)
		if ad, ok := shapeArticles[c.ID]; ok && (c.Feed != ad.FeedID || c.Title != ad.Title || c.W != ad.DisplayTime()) {
			t.Errorf("lane %s: card %+v; want feed %d, title %q, w %d", lane, c, ad.FeedID, ad.Title, ad.DisplayTime())
		}
	}
	return ids
}

// TestServeImportedShape serves the imported shape through the read API end
// to end (the coverage serve_imported_linux_test.go gave an imported srr
// store until D118): the state and the overview, the lanes, every article
// and gap, the assets, a mark on id 0, the next fetch's first id, and a clean
// store check.
func TestServeImportedShape(t *testing.T) {
	testGlobals(t, Globals{})
	st := buildImportedShape(t)
	h := newMux()

	// The state: feeds 0 and 2 all read, the sequence above the highest live
	// id, the rule's hits all read.
	rec := readerReq(t, h, http.MethodGet, "/api/state", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/state = %d %s", rec.Code, rec.Body)
	}
	var state stateWire
	if err := jsonx.Unmarshal(rec.Body.Bytes(), &state); err != nil {
		t.Fatal(err)
	}
	if state.LastID != 7 || state.FetchedAt != shapeStamp || len(state.Saved) != 0 {
		t.Errorf("state last_id %d, fetched_at %d, saved %v; want 7, %d, none", state.LastID, state.FetchedAt, state.Saved, shapeStamp)
	}
	wantFeeds := map[int]struct{ title string }{0: {"Alpha"}, 2: {"Bee"}}
	if len(state.Feeds) != len(wantFeeds) {
		t.Errorf("state feeds %v; want exactly 0 and 2", slices.Sorted(maps.Keys(state.Feeds)))
	}
	for id, total := range map[int]int{0: 3, 2: 2} {
		f, ok := state.Feeds[id]
		if !ok || f.Title != wantFeeds[id].title || f.Total != total || f.Unread != 0 {
			t.Errorf("state feed %d = %+v (present %v); want %q, total %d, unread 0", id, f, ok, wantFeeds[id].title, total)
		}
	}
	if w := state.Watch["bee"]; len(state.Watch) != 1 || w.Total != 2 || w.Unread != 0 {
		t.Errorf("state watch = %+v; want bee alone, 2 hits, all read", state.Watch)
	}
	// The management dialogs' overview lists the same feeds.
	rec = doReq(t, h, http.MethodGet, "/api/overview", "")
	var ov overviewView
	if err := jsonx.Unmarshal(rec.Body.Bytes(), &ov); rec.Code != http.StatusOK || err != nil {
		t.Fatalf("GET /api/overview = %d %s", rec.Code, rec.Body)
	}
	totals := map[int]int{}
	for _, f := range ov.Feeds {
		totals[f.ID] = f.Total
	}
	if !maps.Equal(totals, map[int]int{0: 3, 2: 2}) || ov.LastID != 7 || ov.Total != 5 {
		t.Errorf("overview feed totals %v, last_id %d, total %d; want map[0:3 2:2], 7, 5", totals, ov.LastID, ov.Total)
	}

	// The lanes: newest first, every id a live one, nothing unread.
	for lane, want := range map[string][]int64{"all": {6, 4, 3, 1, 0}, "f:0": {6, 3, 0}, "f:2": {4, 1}, "t:news": {6, 3, 0}, "w:bee": {4, 1}} {
		if got := laneIDs(t, h, lane); !slices.Equal(got, want) {
			t.Errorf("lane %s = %v, want %v", lane, got, want)
		}
	}
	rec = readerReq(t, h, http.MethodGet, "/api/list?lane=all&unread=1&at=newest", "")
	var unread listAtWire
	if err := jsonx.Unmarshal(rec.Body.Bytes(), &unread); rec.Code != http.StatusOK || err != nil || len(unread.Cards) != 0 {
		t.Errorf("all lane, unread only = %d %s; want 200 and no card", rec.Code, rec.Body)
	}

	// Every live article answers 200 with its record; a gap below the
	// sequence is 410, the first id past it 404.
	for id, want := range shapeArticles {
		rec := readerReq(t, h, http.MethodGet, fmt.Sprintf("/api/article/%d", id), "")
		var got engine.ArticleData
		if rec.Code != http.StatusOK || jsonx.Unmarshal(rec.Body.Bytes(), &got) != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("GET /api/article/%d = %d %s; want 200 with %+v", id, rec.Code, rec.Body, want)
		}
	}
	for id, code := range map[int64]int{2: http.StatusGone, 5: http.StatusGone, 7: http.StatusGone, 8: http.StatusNotFound} {
		if rec := readerReq(t, h, http.MethodGet, fmt.Sprintf("/api/article/%d", id), ""); rec.Code != code {
			t.Errorf("GET /api/article/%d = %d, want %d", id, rec.Code, code)
		}
	}

	// The copied asset serves its bytes; the one missing at copy time is 404.
	if rec := doRawReq(t, h, http.MethodGet, "/"+shapeAsset, "", ""); rec.Code != http.StatusOK ||
		!bytes.Equal(rec.Body.Bytes(), shapePNG) || rec.Result().Header.Get("Content-Type") != "image/png" {
		t.Errorf("GET /%s = %d, %d bytes as %q; want 200, the PNG's %d bytes as image/png",
			shapeAsset, rec.Code, rec.Body.Len(), rec.Result().Header.Get("Content-Type"), len(shapePNG))
	}
	if rec := doRawReq(t, h, http.MethodGet, "/"+shapeMissing, "", ""); rec.Code != http.StatusNotFound {
		t.Errorf("GET /%s (missing at copy time) = %d, want 404", shapeMissing, rec.Code)
	}

	// Id 0 is an article like any other (D5, D42): it marks unread and back.
	for _, read := range []bool{false, true} {
		got := markResp(t, http.MethodPost, "/api/read", fmt.Sprintf(`{"ids":[0],"read":%v}`, read))
		unread := int64(0)
		if !read {
			unread = 1
		}
		if !slices.Equal(got.Changed, []int64{0}) || !reflect.DeepEqual(got.Unread, map[int]int64{0: unread}) || len(got.Watch) != 0 {
			t.Errorf("POST /api/read id 0 read=%v = %+v; want changed [0], feed 0 unread %d, no rule", read, got, unread)
		}
	}

	// The next fetch allocates past the sequence, not past the highest live
	// id, and its article arrives unread.
	p, err := engine.Prepare(engine.ArticleData{FeedID: 2, FetchedAt: shapeStamp + 60, Title: "Bee eight", Content: "<p>eight</p>"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	var res engine.AppendResult
	if err := st.Write(ctx, func(tx *engine.Tx) (err error) {
		res, err = tx.Append(ctx, shapeStamp+60, []*engine.Prepared{p}, nil)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(res.IDs, []int64{8}) {
		t.Errorf("the next fetch allocated %v, want [8]", res.IDs)
	}
	if got := laneIDs(t, h, "w:bee"); !slices.Equal(got, []int64{8, 4, 1}) {
		t.Errorf("lane w:bee after the fetch = %v, want [8 4 1]", got)
	}
	rec = readerReq(t, h, http.MethodGet, "/api/state", "")
	state = stateWire{}
	if err := jsonx.Unmarshal(rec.Body.Bytes(), &state); err != nil {
		t.Fatal(err)
	}
	if f, w := state.Feeds[2], state.Watch["bee"]; state.LastID != 8 || f.Total != 3 || f.Unread != 1 || w.Total != 3 || w.Unread != 1 {
		t.Errorf("state after the fetch: last_id %d, feed 2 %+v, bee %+v; want 8, 3 with 1 unread, 3 hits with 1 unread", state.LastID, f, w)
	}

	// The shape is consistent: the size-0 row of the missing key included.
	chk, err := st.Check(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !chk.OK() {
		t.Errorf("store check: %v", chk.Errors)
	}
}
