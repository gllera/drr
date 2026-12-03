package main

// D201: the upload step honours a "#"-marker only when a producer
// handed the asset dir wrote it (an external ingest, an external pipe step,
// #selfhost). A marker-shaped value that arrived in feed content, or that an
// external step passed through, names no cache file: the file stays, and no
// copy of it is stored.

import (
	"crypto/sha256"
	"errors"
	"html"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"drr/mod"
)

// producedItem is an Item whose every marker a producer wrote, as an external
// ingest's are: what the upload step's own tests drive.
func producedItem(content string) *Item {
	ri := &mod.RawItem{Content: content}
	ri.AdoptMarkers()
	return &Item{Content: content, markers: ri.Markers}
}

// markerBody is an item's content carrying two marker-shaped values: a link
// and an image naming files another feed's media could have left in the
// cache.
const markerBody = `<p>hello</p><a href="#/x">x</a><img src="#/sub/y.jpg">`

// hostileServer serves an RSS feed of one item whose description is
// markerBody followed by extra, and returns its URL.
func hostileServer(t *testing.T, extra string) string {
	t.Helper()
	rss := `<?xml version="1.0"?><rss version="2.0"><channel><title>H</title>` +
		`<item><title>Hostile</title><link>https://h.example/1</link><guid>h1</guid>` +
		`<description>` + html.EscapeString(markerBody+extra) + `</description></item></channel></rss>`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/rss+xml")
		_, _ = w.Write([]byte(rss))
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// victimFiles writes the two cache files markerBody names and returns a check
// that both are still there, unchanged.
func victimFiles(t *testing.T) (check func()) {
	t.Helper()
	files := map[string]string{"x": "SECRET-OF-ANOTHER-FEED", "sub/y.jpg": jpegBytes}
	for name, content := range files {
		writeCacheFile(t, globals.CacheDir, name, content)
	}
	return func() {
		t.Helper()
		for name, content := range files {
			got, err := os.ReadFile(filepath.Join(globals.CacheDir, filepath.FromSlash(name)))
			if err != nil {
				t.Errorf("cache file %s after the cycle: %v, want it kept", name, err)
				continue
			}
			if string(got) != content {
				t.Errorf("cache file %s = %q, want %q", name, got, content)
			}
		}
	}
}

// storedAssets lists the files under the store's assets/ tree, as
// slash-separated paths relative to the data dir.
func storedAssets(t *testing.T, dir string) []string {
	t.Helper()
	var out []string
	err := filepath.WalkDir(filepath.Join(dir, "assets"), func(p string, d fs.DirEntry, err error) error {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil || d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		out = append(out, filepath.ToSlash(rel))
		return err
	})
	if err != nil {
		t.Fatalf("walk assets: %v", err)
	}
	return out
}

// onlyArticle returns the content of the one article feed id stored.
func onlyArticle(t *testing.T, id int) string {
	t.Helper()
	var got []string
	for _, a := range storedArticles(t) {
		if a.FeedID == id {
			got = append(got, a.Content)
		}
	}
	if len(got) != 1 {
		t.Fatalf("feed %d stored %d articles, want 1: %q", id, len(got), got)
	}
	return got[0]
}

// D201: a #feed item on the default recipe names two cache files with
// marker-shaped values. The fetch neither uploads them nor removes them at the
// cycle end.
func TestFeedContentMarkersAreNotHonoured(t *testing.T) {
	db, dir := setupTestDB(t)
	allowLoopback(t)
	check := victimFiles(t)
	f := &Feed{Title: "Hostile", URL: hostileServer(t, "")}
	seedFeed(t, db, f)

	if err := runOnDemandCycle(ctx, nil, nil, nil); err != nil {
		t.Fatalf("cycle: %v", err)
	}

	check()
	content := onlyArticle(t, f.id)
	if strings.Contains(content, "assets/") {
		t.Errorf("article = %q, want no uploaded copy of a cache file", content)
	}
	if got := storedAssets(t, dir); len(got) != 0 {
		t.Errorf("store assets = %v, want none", got)
	}
	if ab := reopenDB(t).Feeds()[f.id].AssetBytes; ab != 0 {
		t.Errorf("feed ab = %d, want 0", ab)
	}
	assertStoreClean(t)
}

// An external pipe step that downloads a file into SRR_ASSET_DIR and adds its
// marker still gets it uploaded and the cache file removed at the cycle end;
// the feed content it passed through unchanged is not honoured.
func TestExternalStepMarkerHonouredPassthroughIsNot(t *testing.T) {
	db, dir := setupTestDB(t)
	allowLoopback(t)
	check := victimFiles(t)
	step := fakeProcess(t, `mkdir -p "$SRR_ASSET_DIR/tts" && printf AUDIO > "$SRR_ASSET_DIR/tts/a.mp3" &&
jq -c '.content += "<audio src=\"#/tts/a.mp3\"></audio>"'
`)
	f := &Feed{Title: "Narrated", URL: hostileServer(t, ""), Pipe: []string{"#default", step}}
	seedFeed(t, db, f)

	if err := runOnDemandCycle(ctx, nil, nil, nil); err != nil {
		t.Fatalf("cycle: %v", err)
	}

	check()
	key := contentHashKey(".mp3", sha256.Sum256([]byte("AUDIO")))
	content := onlyArticle(t, f.id)
	if !strings.Contains(content, `src="`+key+`"`) || strings.Contains(content, "#/tts/a.mp3") {
		t.Errorf("article = %q, want the step's audio rewritten to %s", content, key)
	}
	if got := storedAssets(t, dir); len(got) != 1 || got[0] != key {
		t.Errorf("store assets = %v, want only %s", got, key)
	}
	src := filepath.Join(globals.CacheDir, "tts", "a.mp3")
	if _, err := os.Stat(src); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the step's cache file after the cycle: %v, want removed", err)
	}
	assertStoreClean(t)
}

// #selfhost's own download is uploaded and its cache file removed at the cycle
// end; the marker-shaped values the feed's content brought beside it are not.
func TestSelfhostMarkerHonouredFeedMarkersAreNot(t *testing.T) {
	db, dir := setupTestDB(t)
	allowLoopback(t)
	check := victimFiles(t)
	const pic = "\xff\xd8\xff\xe0\x00\x10JFIF\x00selfhosted-jpeg"
	media := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(pic))
	}))
	t.Cleanup(media.Close)
	f := &Feed{Title: "Selfhosted", URL: hostileServer(t, `<img src="`+media.URL+`/pic.jpg">`),
		Pipe: []string{"#default", "#selfhost"}}
	seedFeed(t, db, f)

	if err := runOnDemandCycle(ctx, nil, nil, nil); err != nil {
		t.Fatalf("cycle: %v", err)
	}

	check()
	key := contentHashKey(".jpg", sha256.Sum256([]byte(pic)))
	content := onlyArticle(t, f.id)
	if !strings.Contains(content, `src="`+key+`"`) || !strings.Contains(content, `src="#/sub/y.jpg"`) {
		t.Errorf("article = %q, want the downloaded image as %s and the feed's marker untouched", content, key)
	}
	if got := storedAssets(t, dir); len(got) != 1 || got[0] != key {
		t.Errorf("store assets = %v, want only %s", got, key)
	}
	ents, err := os.ReadDir(globals.CacheDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range ents {
		if e.Name() != "x" && e.Name() != "sub" {
			t.Errorf("cache entry %s after the cycle, want #selfhost's download removed", e.Name())
		}
	}
	assertStoreClean(t)
}

// An external ingest command that downloads a file into its working directory
// (the asset dir) and emits its marker still gets it uploaded through the
// default pipe, and the cache file removed at the cycle end.
func TestExternalIngestMarkerHonoured(t *testing.T) {
	db, dir := setupTestDB(t)
	cmd := fakeProcess(t, `mkdir -p tg && printf TGPHOTO > tg/1.jpg && cat <<'EOF'
{"items":[{"guid":1,"title":"t","link":"https://e.example/1","content":"<p>photo</p><p><img src=\"#/tg/1.jpg\"></p>"}]}
EOF
`)
	f := &Feed{Title: "Channel", URL: "stub://channel", Ingest: cmd}
	seedFeed(t, db, f)

	if err := runOnDemandCycle(ctx, nil, nil, nil); err != nil {
		t.Fatalf("cycle: %v", err)
	}

	key := contentHashKey(".jpg", sha256.Sum256([]byte("TGPHOTO")))
	content := onlyArticle(t, f.id)
	if !strings.Contains(content, `src="`+key+`"`) {
		t.Errorf("article = %q, want the ingest's image rewritten to %s", content, key)
	}
	if got := storedAssets(t, dir); len(got) != 1 || got[0] != key {
		t.Errorf("store assets = %v, want only %s", got, key)
	}
	if _, err := os.Stat(filepath.Join(globals.CacheDir, "tg", "1.jpg")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the ingest's cache file after the cycle: %v, want removed", err)
	}
	assertStoreClean(t)
}
