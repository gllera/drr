package main

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"

	"drr/importer"
	"drr/internal/jsonx"
	"drr/internal/srrimport"
)

// srrImported walks src the way spec §6 defines an import, read through the
// frozen decoders: chron = the line's ordinal over names.data then
// names.deltas, and a line is imported iff its feed is in the manifest and
// chron ≥ the feed's add_idx. It returns the manifest and every imported
// chron's srr line.
func srrImported(t *testing.T, src string) (*srrimport.Manifest, map[int64]srrimport.Line) {
	t.Helper()
	root, err := srrimport.ReadRoot(src)
	if err != nil {
		t.Fatal(err)
	}
	man, err := srrimport.ReadManifest(src, root.ManifestNum)
	if err != nil {
		t.Fatal(err)
	}
	imported := map[int64]srrimport.Line{}
	var chron int64
	for _, key := range slices.Concat(man.Names.DataKeys(), man.Names.DeltaKeys()) {
		data, err := srrimport.ReadGz(src, key)
		if err != nil {
			t.Fatal(err)
		}
		_, lines, err := srrimport.Lines(data)
		if err != nil {
			t.Fatalf("%s: %v", key, err)
		}
		for _, l := range lines {
			if f, ok := man.Feeds[l.FeedID]; ok && chron >= int64(f.AddIdx) {
				imported[chron] = l
			}
			chron++
		}
	}
	return man, imported
}

// TestServeImportedStore serves an imported store through the read API
// (step-4 design §8, "Imported data through the read API"). Step 5 builds its
// browser stores with drr feed add and drr fetch, so without this test nothing
// would serve an imported store end to end. It pins only what the import
// decides: every article and hit read, srr's ids and their gaps, srr's
// content, and the copied (or missing) assets. The status codes and shapes are
// the ones step 3's contract suite pins (spec §3.5, §4.1; step-3 design §4).
func TestServeImportedStore(t *testing.T) {
	src := copyStore(t, smallStore)
	man, lines := srrImported(t, src)
	dir := t.TempDir()
	rep, err := importer.Run(ctx, importer.Options{From: src, Dir: dir, Out: io.Discard})
	if err != nil {
		t.Fatalf("import: %v", err)
	}
	testGlobals(t, Globals{Store: dir})
	h := newMux()
	get := func(target string) *httptest.ResponseRecorder {
		t.Helper()
		return doRawReq(t, h, http.MethodGet, target, "", "")
	}

	// The state: every feed and rule all read, srr's numbering, the import's stamp.
	rec := get("/api/state")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/state = %d %s", rec.Code, rec.Body)
	}
	var st struct {
		Instance  string `json:"instance"`
		FetchedAt int64  `json:"fetched_at"`
		LastID    int64  `json:"last_id"`
		Feeds     map[string]struct {
			URL    string `json:"url"`
			Total  int    `json:"total"`
			Unread int    `json:"unread"`
		} `json:"feeds"`
		Saved []int64 `json:"saved"`
		Watch map[string]struct {
			Total  int64 `json:"total"`
			Unread int64 `json:"unread"`
		} `json:"watch"`
	}
	if err := jsonx.Unmarshal(rec.Body.Bytes(), &st); err != nil {
		t.Fatalf("state: %v", err)
	}
	if st.Instance == "" || st.FetchedAt != rep.FetchedAt || st.LastID != int64(man.TotalArticles)-1 {
		t.Errorf("state instance %q, fetched_at %d, last_id %d; want an instance, the import's stamp %d and srr's total_art-1 = %d",
			st.Instance, st.FetchedAt, st.LastID, rep.FetchedAt, man.TotalArticles-1)
	}
	if len(st.Feeds) != len(man.Feeds) || len(st.Saved) != 0 {
		t.Errorf("state has %d feeds and %d saved; want srr's %d feeds and none saved", len(st.Feeds), len(st.Saved), len(man.Feeds))
	}
	for id, f := range man.Feeds {
		got, ok := st.Feeds[strconv.Itoa(id)]
		if !ok || got.URL != f.URL || got.Total != f.TotalArt-f.Expired || got.Unread != 0 {
			t.Errorf("feed %d in the state = %+v (present %v); want url %s, total %d, unread 0", id, got, ok, f.URL, f.TotalArt-f.Expired)
		}
	}
	var hits int64
	for name, w := range st.Watch {
		if w.Unread != 0 {
			t.Errorf("watch rule %s: unread %d, want 0 (every imported hit is read)", name, w.Unread)
		}
		hits += w.Total
	}
	if len(st.Watch) != rep.Rules || hits != rep.Hits || hits == 0 {
		t.Errorf("state watch: %d rules, %d hits; want the import's %d rules and %d hits (non-zero)", len(st.Watch), hits, rep.Rules, rep.Hits)
	}

	// The all lane: every imported article, newest first, all read.
	i := url.QueryEscape(st.Instance)
	rec = get("/api/list?i=" + i + "&lane=all&at=newest")
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/list = %d %s", rec.Code, rec.Body)
	}
	var list struct {
		Cards []struct {
			ID   int64  `json:"id"`
			F    int    `json:"f"`
			T    string `json:"t"`
			Read bool   `json:"read"`
		} `json:"cards"`
		MoreOlder   bool `json:"more_older"`
		MoreNewer   bool `json:"more_newer"`
		NewerUnread int  `json:"newer_unread"`
	}
	if err := jsonx.Unmarshal(rec.Body.Bytes(), &list); err != nil {
		t.Fatalf("list: %v", err)
	}
	var want, got []int64
	for id := range lines {
		want = append(want, id)
	}
	slices.Sort(want)
	slices.Reverse(want)
	for _, c := range list.Cards {
		got = append(got, c.ID)
		if l := lines[c.ID]; !c.Read || c.F != l.FeedID || c.T != l.Title {
			t.Errorf("card %d = %+v; want read, feed %d, title %q", c.ID, c, l.FeedID, l.Title)
		}
	}
	if !slices.Equal(got, want) || list.MoreOlder || list.MoreNewer || list.NewerUnread != 0 {
		t.Errorf("all lane = ids %v (more_older %v, more_newer %v, newer_unread %d); want %v, no more, 0 newer unread",
			got, list.MoreOlder, list.MoreNewer, list.NewerUnread, want)
	}

	// Every imported article answers 200 with srr's article, content included.
	for id, l := range lines {
		rec := get(fmt.Sprintf("/api/article/%d?i=%s", id, i))
		var a srrimport.ArticleData
		if rec.Code != http.StatusOK || jsonx.Unmarshal(rec.Body.Bytes(), &a) != nil || a != l.ArticleData {
			t.Errorf("GET /api/article/%d = %d %s; want 200 with srr's line %+v", id, rec.Code, rec.Body, l.ArticleData)
		}
	}
	// srr's skipped chrons are gaps below the sequence (410); total_art was
	// never allocated (404).
	gaps := 0
	for id := int64(0); id < int64(man.TotalArticles); id++ {
		if _, ok := lines[id]; ok {
			continue
		}
		gaps++
		if rec := get(fmt.Sprintf("/api/article/%d?i=%s", id, i)); rec.Code != http.StatusGone {
			t.Errorf("GET /api/article/%d (an srr chron the import skipped) = %d, want 410", id, rec.Code)
		}
	}
	if gaps == 0 {
		t.Error("the fixture has no skipped chron: the 410 rows checked nothing")
	}
	if rec := get(fmt.Sprintf("/api/article/%d?i=%s", man.TotalArticles, i)); rec.Code != http.StatusNotFound {
		t.Errorf("GET /api/article/%d (srr's total_art) = %d, want 404", man.TotalArticles, rec.Code)
	}

	// The copied assets serve their bytes; the key srr had already lost is 404.
	for name, code := range map[string]int{"shared.png": http.StatusOK, "bonly.png": http.StatusOK, "aonly.png": http.StatusNotFound} {
		b, err := os.ReadFile(filepath.Join(fixtureScripts, "media", name))
		if err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(b)
		key := fmt.Sprintf("assets/%x/%x.png", sum[:1], sum[:8])
		rec := get("/" + key)
		if rec.Code != code {
			t.Errorf("GET /%s (%s) = %d, want %d", key, name, rec.Code, code)
			continue
		}
		if code == http.StatusOK && (!bytes.Equal(rec.Body.Bytes(), b) || rec.Header().Get("Content-Type") != "image/png") {
			t.Errorf("GET /%s (%s): %d bytes as %q, want the PNG's %d bytes as image/png", key, name, rec.Body.Len(), rec.Header().Get("Content-Type"), len(b))
		}
	}
}
