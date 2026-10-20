package srrimport

import (
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"testing"

	"drr/internal/jsonx"
)

// assetRefRe matches the self-hosted asset keys srr writes into content:
// assets/<2 hex>/<16 hex><ext>.
var assetRefRe = regexp.MustCompile(`assets/[0-9a-f]{2}/[0-9a-f]{16}\.[a-z0-9]+`)

// fixtureRoot holds the committed srr stores (scripts/srr-fixtures/generate.sh,
// step-4 design §7); PROVENANCE there records how each was made.
const fixtureRoot = "testdata/srr"

// fixtureWant is what each committed store must decode to. The chaos stores
// are byte-reproducible, so their numbers are exact. The small store is not
// (srr stamps fetched_at with the clock), so its t is not pinned.
type fixtureWant struct {
	name       string
	m          int
	t          int64 // 0: not pinned (small)
	totalArt   int
	na         int
	deltaKeys  []string
	dataKeys   int    // len(DataKeys)
	firstData  string // DataKeys[0]
	lastData   string // DataKeys[len-1]
	feeds      []int
	seenKey    string
	seenRows   int
	seenFeeds  int
	tombstones int
	oracleLive int // len(chaos-oracle.json live); 0: no oracle (small)
}

var fixtureWants = []fixtureWant{
	{name: "chaos-12345", m: 53, t: 1707167600, totalArt: 600, dataKeys: 17, firstData: "data/101.gz", lastData: "data/118.gz",
		feeds: []int{0, 1, 2, 3}, seenKey: "seen/43.gz", seenRows: 232, tombstones: 508, oracleLive: 90},
	{name: "chaos-7", m: 86, t: 1711066400, totalArt: 600, dataKeys: 18, firstData: "data/6.gz", lastData: "data/96.gz",
		feeds: []int{0, 1, 2, 3}, seenKey: "seen/78.gz", seenRows: 600, oracleLive: 152},
	{name: "chaos-99", m: 91, t: 1712657600, totalArt: 600, dataKeys: 18, firstData: "data/10.gz", lastData: "data/101.gz",
		feeds: []int{0, 1}, seenKey: "seen/83.gz", seenRows: 600, oracleLive: 103},
	{name: "chaos-2026", m: 61, t: 1708553600, totalArt: 600, dataKeys: 19, firstData: "data/100.gz", lastData: "data/119.gz",
		feeds: []int{0, 1, 3, 4, 5}, seenKey: "seen/51.gz", seenRows: 249, tombstones: 446, oracleLive: 89},
	{name: "chaos-livechain", m: 55, t: 1707174800, totalArt: 611, na: 11, deltaKeys: []string{"data/119.gz", "data/120.gz"},
		dataKeys: 17, firstData: "data/101.gz", lastData: "data/118.gz",
		feeds: []int{0, 1, 2, 3}, seenKey: "seen/45.gz", seenRows: 243, tombstones: 508, oracleLive: 101},
	{name: "small", m: 10, totalArt: 8, na: 1, deltaKeys: []string{"data/2.gz"}, dataKeys: 1, firstData: "data/1.gz", lastData: "data/1.gz",
		feeds: []int{0, 1}, seenKey: "seen/5.gz", seenRows: 11, seenFeeds: 2},
}

// readStore decodes one committed fixture the way the importer will: root,
// manifest, config, seen, then every line of every named object in list order.
func readStore(t *testing.T, dir string) (Root, *Manifest, *Config, *Seen, []Line) {
	t.Helper()
	root, err := ReadRoot(dir)
	if err != nil {
		t.Fatalf("ReadRoot(%s): %v", dir, err)
	}
	man, err := ReadManifest(dir, root.ManifestNum)
	if err != nil {
		t.Fatalf("ReadManifest(%s): %v", dir, err)
	}
	cfg, err := ReadConfig(dir)
	if err != nil {
		t.Fatalf("ReadConfig(%s): %v", dir, err)
	}
	var seen *Seen
	if k := man.Names.SeenKey(); k != "" {
		body, err := ReadGz(dir, k)
		if err != nil {
			t.Fatal(err)
		}
		if seen, err = ParseSeen(body); err != nil {
			t.Fatalf("ParseSeen(%s): %v", k, err)
		}
	}
	var lines []Line
	for _, k := range append(man.Names.DataKeys(), man.Names.DeltaKeys()...) {
		body, err := ReadGz(dir, k)
		if err != nil {
			t.Fatal(err)
		}
		raws, ls, err := Lines(body)
		if err != nil || len(raws) != len(ls) {
			t.Fatalf("Lines(%s): %d raw lines for %d decoded, %v", k, len(raws), len(ls), err)
		}
		lines = append(lines, ls...)
	}
	return root, man, cfg, seen, lines
}

func TestFixturesDecode(t *testing.T) {
	for _, w := range fixtureWants {
		t.Run(w.name, func(t *testing.T) {
			dir := filepath.Join(fixtureRoot, w.name)
			root, man, cfg, seen, lines := readStore(t, dir)

			if root.Version != FormatVersion || root.ManifestNum != w.m {
				t.Errorf("root = %+v, want v%d m=%d", root, FormatVersion, w.m)
			}
			if root.FetchedAt != man.FetchedAt || root.FetchedAt <= 0 || (w.t != 0 && root.FetchedAt != w.t) {
				t.Errorf("root t = %d, manifest fetched_at = %d, want both %d", root.FetchedAt, man.FetchedAt, w.t)
			}
			if man.TotalArticles != w.totalArt || man.DeltaArticles != w.na {
				t.Errorf("total_art, na = %d, %d; want %d, %d", man.TotalArticles, man.DeltaArticles, w.totalArt, w.na)
			}
			if got := slices.Sorted(maps.Keys(man.Feeds)); !slices.Equal(got, w.feeds) {
				t.Errorf("feed ids = %v, want %v", got, w.feeds)
			}

			// names: the data series is listed from base 1, its tail is its last
			// position, the runs expand in list order, and the chain carries its
			// own series.
			data := man.Names.Series["data"]
			if data == nil || data.Base != 1 || data.Tail != data.Base+len(data.Stems)-1 {
				t.Fatalf("names.data = %+v, want base 1 with the tail at the last position", data)
			}
			keys := man.Names.DataKeys()
			if len(keys) != w.dataKeys || keys[0] != w.firstData || keys[len(keys)-1] != w.lastData {
				t.Errorf("DataKeys = %v, want %d keys from %s to %s", keys, w.dataKeys, w.firstData, w.lastData)
			}
			if got := man.Names.DeltaKeys(); !slices.Equal(got, w.deltaKeys) {
				t.Errorf("DeltaKeys = %v, want %v", got, w.deltaKeys)
			}
			if man.Names.Deltas.Series != "data" {
				t.Errorf("deltas series = %q, want data", man.Names.Deltas.Series)
			}
			if got := man.Names.SeenKey(); got != w.seenKey {
				t.Errorf("SeenKey = %q, want %q", got, w.seenKey)
			}

			if cfg.Version != FormatVersion || !slices.Equal(cfg.Recipes["default"].Pipe, []string{"#sanitize", "#minify"}) {
				t.Errorf("config = %+v, want v3 with the seeded default recipe", cfg)
			}
			if seen == nil || seen.Version != SeenVersion || len(seen.Entries) != w.seenRows || len(seen.Feeds) != w.seenFeeds {
				t.Fatalf("seen = %+v, want version %d with %d rows and %d feed states", seen, SeenVersion, w.seenRows, w.seenFeeds)
			}

			// lines: Σ = total_art, the chain's share = na, no segment empty, and
			// the tombstones of the churn seeds' compactions. Fatal on a short
			// count: the oracle loop below indexes lines by chron.
			if len(lines) != w.totalArt {
				t.Fatalf("%d lines, want total_art %d", len(lines), w.totalArt)
			}
			deltaLines := 0
			for _, k := range man.Names.DeltaKeys() {
				body, err := ReadGz(dir, k)
				if err != nil {
					t.Fatal(err)
				}
				_, ls, err := Lines(body)
				if err != nil || len(ls) == 0 {
					t.Fatalf("delta segment %s: %d lines, %v", k, len(ls), err)
				}
				deltaLines += len(ls)
			}
			if deltaLines != w.na {
				t.Errorf("%d delta lines, want na %d", deltaLines, w.na)
			}
			tomb := 0
			for i, l := range lines {
				if l.Tombstone {
					tomb++
					if l.Content != "" || l.Title != "" || l.Link != "" {
						t.Errorf("chron %d: tombstone kept t/l/c: %+v", i, l.ArticleData)
					}
				}
			}
			if tomb != w.tombstones {
				t.Errorf("%d tombstones, want %d", tomb, w.tombstones)
			}

			// The chaos driver's own record of every live chron: the decoded line
			// at that chron (the ordinal over the data list, then the chain) is
			// the article srr's script wrote there.
			if w.oracleLive == 0 {
				return
			}
			body, err := os.ReadFile(filepath.Join(dir, "chaos-oracle.json"))
			if err != nil {
				t.Fatal(err)
			}
			var oracle struct {
				TotalArt int `json:"total_art"`
				Live     []struct {
					C int    `json:"c"`
					F int    `json:"f"`
					T string `json:"t"`
					L string `json:"l"`
					P int64  `json:"p"`
				} `json:"live"`
			}
			if err := jsonx.Unmarshal(body, &oracle); err != nil {
				t.Fatal(err)
			}
			if oracle.TotalArt != w.totalArt || len(oracle.Live) != w.oracleLive {
				t.Fatalf("oracle: total_art %d, %d live; want %d, %d", oracle.TotalArt, len(oracle.Live), w.totalArt, w.oracleLive)
			}
			for _, o := range oracle.Live {
				a := lines[o.C]
				if a.Tombstone || a.FeedID != o.F || a.Title != o.T || a.Link != o.L || a.Published != o.P || a.Content == "" {
					t.Errorf("chron %d: decoded %+v, oracle %+v", o.C, a.ArticleData, o)
				}
			}
		})
	}
}

// TestSmallFixture pins fixture (b)'s configuration, fetch state and content,
// which the importer's golden dump later reproduces.
func TestSmallFixture(t *testing.T) {
	dir := filepath.Join(fixtureRoot, "small")
	_, man, cfg, seen, lines := readStore(t, dir)
	if len(lines) != 8 {
		t.Fatalf("%d lines, want 8", len(lines))
	}

	if cfg.DedupDays != 45 || len(cfg.Out) != 0 {
		t.Errorf("config dd = %d, out = %d slots; want 45, 0", cfg.DedupDays, len(cfg.Out))
	}
	if r := cfg.Recipes["clip"]; !slices.Equal(r.Pipe, []string{"#sanitize"}) || !slices.Equal(r.Secrets, []string{"demo"}) || r.Ingest != "" {
		t.Errorf("recipe clip = %+v", r)
	}
	if !maps.Equal(cfg.Watch, map[string]string{"early": "title=/alpha/i", "late": "content=/beta/"}) {
		t.Errorf("config watch = %v", cfg.Watch)
	}
	ingest := `sh "$FIXTURE_DIR/ingest.sh"`
	if f := cfg.Feeds[0]; f.Ingest != ingest || f.DedupDays != 7 || !f.DedupTitle || f.Recipe != "" || f.Pipe != nil {
		t.Errorf("feed 0 config = %+v", f)
	}
	if f := cfg.Feeds[1]; f.Recipe != "clip" || f.Ingest != ingest || !slices.Equal(f.Pipe, []string{"#default", "#minify"}) || !slices.Equal(f.Secrets, []string{"other"}) {
		t.Errorf("feed 1 config = %+v", f)
	}
	if _, ok := cfg.Feeds[2]; ok {
		t.Errorf("config still holds removed feed 2")
	}

	if !maps.Equal(man.WatchFrom, map[string]int{"early": 0, "late": 5}) || man.WatchCovered != 8 {
		t.Errorf("wf = %v, wc = %d; want early 0, late 5, wc 8", man.WatchFrom, man.WatchCovered)
	}
	if f := man.Feeds[0]; f.Title != "Feed A" || f.URL != "https://feeds.example.com/a" || f.Tag != "news" || f.TotalArt != 4 || f.AddIdx != 0 {
		t.Errorf("feed 0 = %+v", f)
	}
	if f := man.Feeds[1]; f.Title != "Feed B" || f.URL != "https://feeds.example.com/b" || f.ExpireDays != 365 || f.TotalArt != 3 {
		t.Errorf("feed 1 = %+v", f)
	}

	perFeed := map[int]int{}
	for _, e := range seen.Entries {
		perFeed[e.Feed]++
	}
	if !maps.Equal(perFeed, map[int]int{0: 8, 1: 3}) {
		t.Errorf("seen rows per feed = %v, want 0:8 (guid and title axes), 1:3", perFeed)
	}
	if fs := seen.Feeds[0]; fs.ETag != `"a-3"` || fs.LastModified != "Mon, 05 Oct 2026 12:00:00 GMT" || !slices.Equal(fs.BG, []uint32{104}) {
		t.Errorf("feed 0 state = %+v", fs)
	}
	if fs := seen.Feeds[1]; fs.ETag != "" || fs.LastModified != "" || !slices.Equal(fs.BG, []uint32{203}) {
		t.Errorf("feed 1 state = %+v", fs)
	}

	// Lines keeps c: chron 3 is feed A's first item, its img rewritten to the
	// shared PNG's content-hash key.
	if got, want := lines[3].Content, `<p>Alpha one body <img src="assets/f8/f8b784c85c7c8173.png"/></p>`; got != want || lines[3].Tombstone {
		t.Errorf("chron 3 c = %q (tombstone %v), want %q", got, lines[3].Tombstone, want)
	}
	if lines[1].FeedID != 2 {
		t.Errorf("chron 1 is feed %d, want the removed feed 2", lines[1].FeedID)
	}
	for i, l := range lines {
		if l.Content == "" || l.Tombstone {
			t.Errorf("chron %d has no content", i)
		}
	}

	// Three referenced asset keys, one of them (aonly.png's) deleted on purpose.
	refs := map[string]bool{}
	for _, l := range lines {
		for _, k := range assetRefRe.FindAllString(l.Content, -1) {
			refs[k] = true
		}
	}
	var missing []string
	for k := range refs {
		if _, err := os.Stat(filepath.Join(dir, k)); err != nil {
			missing = append(missing, k)
		}
	}
	if len(refs) != 3 || !slices.Equal(missing, []string{"assets/26/26b94dda26090741.png"}) {
		t.Errorf("asset refs %v, missing %v; want 3 refs, aonly.png's missing", slices.Sorted(maps.Keys(refs)), missing)
	}
}
