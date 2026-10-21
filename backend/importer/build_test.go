package importer

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"drr/engine"
	"drr/internal/jsonx"
	"drr/internal/srrimport"
)

// fixtureDir is a committed srr fixture store (4a.1).
func fixtureDir(name string) string {
	return filepath.Join("..", "internal", "srrimport", "testdata", "srr", name)
}

func testBuildOptions() buildOptions {
	return buildOptions{batch: DefaultBatch, workers: 4, sample: 1000, seed: 1, now: 2_000_000}
}

// buildInto snapshots from and builds a fresh store in a temp dir; the store
// is closed by t.Cleanup.
func buildInto(t *testing.T, from string, o buildOptions, eo engine.Options) (*engine.Store, *snapshot, *built, error) {
	t.Helper()
	s, err := takeSnapshot(from, snapshotSeams{})
	if err != nil {
		t.Fatal(err)
	}
	st, err := engine.Open(context.Background(), t.TempDir(), withMigrate(eo))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	b, err := build(context.Background(), st, from, s, o)
	return st, s, b, err
}

func mustBuild(t *testing.T, from string, o buildOptions) (*engine.Store, *snapshot, *built) {
	t.Helper()
	st, s, b, err := buildInto(t, from, o, engine.Options{})
	if err != nil {
		t.Fatal(err)
	}
	return st, s, b
}

func read(t *testing.T, st *engine.Store, fn func(*engine.Tx) error) {
	t.Helper()
	if err := st.Read(context.Background(), fn); err != nil {
		t.Fatal(err)
	}
}

func checkOK(t *testing.T, st *engine.Store) {
	t.Helper()
	r, err := st.Check(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !r.OK() || len(r.Warnings) > 0 {
		t.Fatalf("store check: errors %v warnings %v", r.Errors, r.Warnings)
	}
}

func listAll(t *testing.T, st *engine.Store) []engine.ListedArticle {
	t.Helper()
	var page engine.ArticlePage
	read(t, st, func(tx *engine.Tx) error {
		var err error
		page, err = tx.ListArticles(context.Background(), engine.ArticleQuery{Limit: 1 << 30})
		return err
	})
	return page.Articles
}

func TestBuildTheBasicStore(t *testing.T) {
	src := basicSrc(t)
	src.file("assets/ef/ef0123456789abcd.png", []byte("unreferenced"))
	st, _, b := mustBuild(t, src.dir, testBuildOptions())
	ctx := context.Background()

	if b.lines != 5 || b.dataLines != 4 || b.deltaLines != 1 || b.imported != 3 ||
		b.skippedRemoved != 1 || b.skippedBelow != 1 {
		t.Fatalf("walk counts %+v", b)
	}
	var ids []int64
	for _, a := range listAll(t, st) {
		ids = append(ids, a.ID)
	}
	if !slices.Equal(ids, []int64{4, 2, 0}) {
		t.Fatalf("article ids %v, want [4 2 0] (srr chrons, gaps kept)", ids)
	}
	read(t, st, func(tx *engine.Tx) error {
		last, err := tx.LastID(ctx)
		if err != nil || last != 4 {
			t.Errorf("LastID %d, %v; want 4 (total_art − 1)", last, err)
		}
		set, err := tx.Settings(ctx)
		if err != nil || set.FetchedAt != basicT || set.DedupDays != 45 {
			t.Errorf("settings %+v, %v; want fetched_at %d (root t), dd 45", set, err, basicT)
		}
		feeds, err := tx.Feeds(ctx)
		if err != nil || len(feeds) != 2 {
			t.Fatalf("feeds %+v, %v", feeds, err)
		}
		a, c := feeds[0], feeds[1]
		if a.ID != 0 || a.URL != urlA || a.Tag != "news" || a.Recipe != "clip" || a.DedupDays != 7 || !a.DedupTitle ||
			a.ETag != `"a-1"` || a.LastModified != "Mon, 05 Oct 2026 10:00:00 GMT" ||
			a.Watermark != 500 || a.LastOK != 900 || a.Total != 2 || a.Unread != 0 || a.CreatedAt != 0 {
			t.Errorf("feed 0 %+v", a)
		}
		if c.ID != 2 || c.ExpireDays != 30 || !slices.Equal(c.Pipe, []string{"#default", "#minify"}) || c.Total != 1 {
			t.Errorf("feed 2 %+v", c)
		}
		if a.AssetBytes != int64(len("png bytes")) {
			t.Errorf("feed 0 ab %d, want %d (the missing key adds nothing)", a.AssetBytes, len("png bytes"))
		}
		recipes, err := tx.Recipes(ctx)
		if err != nil || len(recipes) != 2 || !slices.Equal(recipes["clip"].Secrets, []string{"demo"}) {
			t.Errorf("recipes %+v, %v", recipes, err)
		}
		// D92: srr's bg {7, 8} becomes window rows at day 0 beside the
		// sidecar's entries (feed 0: two pooled hashes, feed 2: one).
		type row struct {
			feed int
			hash uint32
		}
		got := map[row]bool{}
		if err := tx.LoadSeen(ctx, []int{0, 1, 2}, func(f int, h uint32, day int64, w bool) {
			if w != (h == 7 || h == 8) || (w && day != 0) {
				t.Errorf("seen row feed %d hash %d day %d window %v", f, h, day, w)
			}
			got[row{f, h}] = true
		}); err != nil || len(got) != 5 || !got[row{0, 7}] || !got[row{0, 8}] || got[row{1, 20000}] {
			t.Errorf("seen rows %v, %v; want 5 (the removed feed's row dropped, bg 7 and 8 as window rows)", got, err)
		}
		rules, err := tx.WatchRules(ctx)
		if err != nil {
			t.Fatal(err)
		}
		want := []engine.WatchRule{
			{Name: "all", Spec: "title=/alpha/i", Since: basicT - 50, Total: 2},
			{Name: "late", Spec: "content=/three/", Since: basicT - 30, Total: 1},
		}
		if !slices.Equal(rules, want) {
			t.Errorf("rules %+v, want %+v", rules, want)
		}
		return nil
	})
	if b.seenRows != 5 || b.seenDropped != 1 || b.feedStates != 1 {
		t.Errorf("seen %d kept, %d dropped, %d feed states", b.seenRows, b.seenDropped, b.feedStates)
	}
	if b.keysCopied != 1 || b.bytesCopied != int64(len("png bytes")) {
		t.Errorf("copied %d keys, %d bytes", b.keysCopied, b.bytesCopied)
	}
	if want := []MissingAsset{{ID: 2, Feed: 0, Key: basicKeyGone}}; !slices.Equal(b.missing, want) {
		t.Errorf("missing %+v, want %+v", b.missing, want)
	}
	fi, err := os.Stat(filepath.Join(st.Dir(), filepath.FromSlash(basicKeyA)))
	if err != nil || fi.Mode().Perm() != 0o640 {
		t.Errorf("copied asset: %v, %v (want mode 0640)", fi, err)
	}
	if _, err := os.Stat(filepath.Join(st.Dir(), "assets", "ef")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("an unreferenced asset was copied: %v", err)
	}
	checkOK(t, st)
}

func TestBuildRefusesATombstoneAtAnImportedPosition(t *testing.T) {
	src := basicSrc(t)
	src.put("data/2.gz", `{"f":2,"a":999990,"p":200}`+"\n") // no "c": a compaction tombstone at chron 4 ≥ add_idx 4
	_, _, _, err := buildInto(t, src.dir, testBuildOptions(), engine.Options{})
	if !errors.Is(err, ErrVerify) || !strings.Contains(err.Error(), "chron 4 (feed 2) is a compaction tombstone") {
		t.Fatalf("err = %v, want the tombstone failure", err)
	}
}

func TestBuildAcceptsATombstoneBelowAddIdx(t *testing.T) {
	src := basicSrc(t)
	src.put("data/1.gz", // chron 3 (feed 2, add_idx 4) has no "c": a tombstone below the floor is skipped like any orphan
		`{"f":0,"a":999950,"t":"alpha one","c":"<p>one</p>"}`+"\n"+`{"f":1,"a":999960,"c":"x"}`+"\n"+
			`{"f":0,"a":999970,"t":"beta two","c":"<p>two</p>"}`+"\n"+`{"f":2,"a":999980}`+"\n")
	if _, _, b := mustBuild(t, src.dir, testBuildOptions()); b.imported != 3 || b.skippedBelow != 1 {
		t.Fatalf("imported %d, skipped below %d", b.imported, b.skippedBelow)
	}
}

func TestBuildAnAllDeltaStore(t *testing.T) {
	src := newSrc(t)
	src.root(1, 10)
	src.manifest(srcManifest{M: 1, FetchedAt: 10, TotalArt: 2, NA: 2,
		Names: map[string]any{"deltas": map[string]any{"s": "data", "r": []int{5, 6}}},
		Feeds: map[int]srcFeed{0: {URL: urlA, TotalArt: 2}}})
	src.data("data/5.gz", srcLine{F: 0, A: 5, T: "one", C: "1"})
	src.data("data/6.gz", srcLine{F: 0, A: 6, T: "two", C: "2"})
	st, _, b := mustBuild(t, src.dir, testBuildOptions())
	if b.dataLines != 0 || b.deltaLines != 2 || b.imported != 2 || len(b.segments) != 2 {
		t.Fatalf("walk %+v", b)
	}
	checkOK(t, st)
}

func TestBuildAnEmptyStore(t *testing.T) {
	src := newSrc(t)
	src.root(1, 77)
	src.manifest(srcManifest{M: 1, FetchedAt: 70, Feeds: map[int]srcFeed{}})
	st, _, b := mustBuild(t, src.dir, testBuildOptions())
	read(t, st, func(tx *engine.Tx) error {
		last, err := tx.LastID(context.Background())
		if err != nil || last != -1 {
			t.Errorf("LastID %d, %v; want -1 (no articles sequence row, D42)", last, err)
		}
		feeds, err := tx.Feeds(context.Background())
		if err != nil || len(feeds) != 0 {
			t.Errorf("feeds %v, %v", feeds, err)
		}
		return nil
	})
	if b.imported != 0 || b.stamp != 77 {
		t.Fatalf("imported %d, stamp %d", b.imported, b.stamp)
	}
	checkOK(t, st)
}

// decreasesSrc is a store with decreasing `a` along the walk and among the
// imported rows, its highest imported `a` (90) above the manifest's
// fetched_at (50), and a root without `t`.
func decreasesSrc(t *testing.T) *srcStore {
	t.Helper()
	src := newSrc(t)
	src.put("db.gz", map[string]any{"v": 3, "m": 1}) // no t: the stamp must not be 0
	src.manifest(srcManifest{M: 1, FetchedAt: 50, TotalArt: 5,
		Names: map[string]any{"data": map[string]any{"b": 1, "r": [][2]int{{1, 1}}}},
		Feeds: map[int]srcFeed{0: {URL: urlA, TotalArt: 4}}})
	src.data("data/1.gz",
		srcLine{F: 0, A: 40, C: "a"},
		srcLine{F: 9, A: 30, C: "a removed feed's line: a decrease along the walk only"},
		srcLine{F: 0, A: 45, C: "b"},
		srcLine{F: 0, A: 44, C: "a decrease along the walk and among imported rows"},
		srcLine{F: 0, A: 90, C: "above the manifest's fetched_at"},
	)
	return src
}

func TestBuildCountsDecreasesAndRaisesTheStamp(t *testing.T) {
	src := decreasesSrc(t)
	_, _, b := mustBuild(t, src.dir, testBuildOptions())
	if b.decWalk.n != 2 || b.decImported.n != 1 {
		t.Fatalf("decreases: walk %+v imported %+v; want 2 and 1", b.decWalk, b.decImported)
	}
	if want := (Decrease{Chron: 3, A: 44, Prev: 45}); b.decImported.first[0] != want {
		t.Fatalf("first imported decrease %+v, want %+v", b.decImported.first[0], want)
	}
	if b.stamp != 90 {
		t.Fatalf("stamp %d, want 90 (the highest imported a, IMP-k)", b.stamp)
	}
	src.data("data/1.gz", srcLine{F: 0, A: 40, C: "a"})
	src.manifest(srcManifest{M: 1, FetchedAt: 50, TotalArt: 1,
		Names: map[string]any{"data": map[string]any{"b": 1, "r": [][2]int{{1, 1}}}},
		Feeds: map[int]srcFeed{0: {URL: urlA, TotalArt: 1}}})
	if _, _, b := mustBuild(t, src.dir, testBuildOptions()); b.stamp != 50 {
		t.Fatalf("stamp %d, want 50 (the manifest's fetched_at when the root has no t)", b.stamp)
	}
}

// trailingGapSrc is basicSrc with a sixth line, chron 5, of the removed feed:
// the walk's LAST line is skipped, so srr's total_art − 1 (5) lies above the
// last imported id (4) — a trailing gap no committed fixture has. Its third
// watch rule, `never`, has its floor at 6, above every imported chron, so its
// since must fall back to the import time.
func trailingGapSrc(t *testing.T) *srcStore {
	t.Helper()
	src := basicSrc(t)
	src.data("data/2.gz",
		srcLine{F: 2, A: basicT - 10, P: 200, T: "Alpha three", C: `<p>three <img src="` + basicKeyA + `"></p>`},
		srcLine{F: 1, A: basicT - 5, T: "removed feed, last line", C: "<p>gone</p>"},
	)
	m := basicManifest()
	m.TotalArt, m.NA = 6, 2
	m.WF["never"] = 6
	src.manifest(m)
	cfg := basicConfig()
	cfg["watch"].(map[string]string)["never"] = "title=/zzz/"
	src.put("config.gz", cfg)
	return src
}

func TestBuildKeepsTrailingGapsAndFallsBackToNow(t *testing.T) {
	o := testBuildOptions()
	st, _, b := mustBuild(t, trailingGapSrc(t).dir, o)
	if b.lastID != 4 || b.lines != 6 || b.skippedRemoved != 2 {
		t.Fatalf("walk: last imported id %d, %d lines, %d of removed feeds; want 4, 6, 2", b.lastID, b.lines, b.skippedRemoved)
	}
	read(t, st, func(tx *engine.Tx) error {
		ctx := context.Background()
		last, err := tx.LastID(ctx)
		if err != nil || last != 5 {
			t.Errorf("LastID %d, %v; want 5: srr's total_art − 1, above the last imported id 4 (spec:720-722)", last, err)
		}
		rules, err := tx.WatchRules(ctx)
		if err != nil {
			return err
		}
		since := map[string]int64{}
		for _, r := range rules {
			since[r.Name] = r.Since
		}
		if since["never"] != o.now || since["late"] != basicT-30 {
			t.Errorf("since %v; want never at the import time %d (no imported article at or above its floor, spec:727-730) and late at %d",
				since, o.now, basicT-30)
		}
		return nil
	})
	checkOK(t, st)
}

func TestWalkSourceStopsOnACancelledContext(t *testing.T) {
	src := basicSrc(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	lines := 0
	_, _, err := walkSource(ctx, src.dir, []string{"data/1.gz", "data/2.gz"}, 0, func(int64, []byte, srrimport.Line) error {
		lines++
		return nil
	})
	if !errors.Is(err, context.Canceled) || lines != 0 {
		t.Fatalf("err = %v after %d lines, want context.Canceled before the first object (a walk whose lines are all skipped must still stop)", err, lines)
	}
}

func TestBuildRefusesASymlinkOrAFIFOAtAnAssetKey(t *testing.T) {
	for _, c := range []struct {
		name, want string
		plant      func(p string) error
	}{
		{"symlink", "is a symlink", func(p string) error { return os.Symlink(filepath.Join(filepath.Dir(p), "elsewhere"), p) }},
		{"fifo", "is not a regular file", func(p string) error { return syscall.Mkfifo(p, 0o640) }},
		{"directory", "is not a regular file", func(p string) error { return os.Mkdir(p, 0o750) }},
	} {
		t.Run(c.name, func(t *testing.T) {
			src := basicSrc(t)
			p := filepath.Join(src.dir, filepath.FromSlash(basicKeyA))
			if err := os.Remove(p); err != nil {
				t.Fatal(err)
			}
			if err := c.plant(p); err != nil {
				t.Fatal(err)
			}
			// Everything that can fail the test runs here, on the test
			// goroutine (t.Fatal must not run on another); only the build,
			// which could hang, runs in the goroutine.
			s, err := takeSnapshot(src.dir, snapshotSeams{})
			if err != nil {
				t.Fatal(err)
			}
			st, err := engine.Open(context.Background(), t.TempDir(), engine.Options{Mode: engine.Migrate})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = st.Close() })
			done := make(chan error, 1)
			go func() {
				_, err := build(context.Background(), st, src.dir, s, testBuildOptions())
				done <- err
			}()
			select {
			case err := <-done:
				if err == nil || !strings.Contains(err.Error(), c.want) {
					t.Fatalf("err = %v, want %q", err, c.want)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("the build hung on the asset (a FIFO opened without O_NONBLOCK?)")
			}
		})
	}
}

func TestBuildAnAssetUnlinkedBeforeItsCopyIsMissing(t *testing.T) {
	src := basicSrc(t)
	o := testBuildOptions()
	o.beforeCopy = func(key string) {
		if key == basicKeyA {
			_ = os.Remove(filepath.Join(src.dir, filepath.FromSlash(key)))
		}
	}
	st, _, b := mustBuild(t, src.dir, o)
	want := []MissingAsset{{ID: 0, Feed: 0, Key: basicKeyA}, {ID: 2, Feed: 0, Key: basicKeyGone}, {ID: 4, Feed: 2, Key: basicKeyA}}
	if !slices.Equal(b.missing, want) || b.keysCopied != 0 {
		t.Fatalf("missing %+v (copied %d), want %+v", b.missing, b.keysCopied, want)
	}
	checkOK(t, st)
}

func TestBuildFiresItsFaultPoints(t *testing.T) {
	src := basicSrc(t)
	o := testBuildOptions()
	o.batch = 2
	var points []string
	o.hook = func(p string) error { points = append(points, p); return nil }
	mustBuild(t, src.dir, o)
	if want := []string{"setup", "copy:1", "batch:1", "copy:2", "batch:2", "final"}; !slices.Equal(points, want) {
		t.Fatalf("points %v, want %v", points, want)
	}
}

// oracle is a chaos store's chaos-oracle.json (tag:chaos_test.go).
type oracle struct {
	TotalArt int            `json:"total_art"`
	Feeds    map[string]int `json:"feeds"`
	Live     []struct {
		Chron     int64  `json:"c"`
		FeedID    int    `json:"f"`
		Title     string `json:"t"`
		Link      string `json:"l"`
		Published int64  `json:"p"`
	} `json:"live"`
}

func readOracle(t *testing.T, dir string) oracle {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, "chaos-oracle.json"))
	if err != nil {
		t.Fatal(err)
	}
	var o oracle
	if err := jsonx.Unmarshal(raw, &o); err != nil {
		t.Fatal(err)
	}
	return o
}

func TestBuildChaos7(t *testing.T) {
	from := fixtureDir("chaos-7")
	st, _, b := mustBuild(t, from, testBuildOptions())
	if o := readOracle(t, from); b.imported != len(o.Live) || b.lines != o.TotalArt {
		t.Fatalf("imported %d of %d lines; the oracle has %d live of %d", b.imported, b.lines, len(o.Live), o.TotalArt)
	}
	checkOK(t, st)
}

// withMigrate is eo with Mode Migrate: only Migrate creates a store (D101).
func withMigrate(eo engine.Options) engine.Options {
	eo.Mode = engine.Migrate
	return eo
}
