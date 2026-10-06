package importer

import (
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// srcStore writes a hand-made srr store at format v3 for the refusal, restart
// and build tests: gzip JSON through encoding/json, the `names` object spelled
// by hand, the seen sidecar in srr's binary layout (tag:seen.go marshal). It
// writes only what the importer reads.
type srcStore struct {
	t   *testing.T
	dir string
}

func newSrc(t *testing.T) *srcStore {
	t.Helper()
	return &srcStore{t: t, dir: t.TempDir()}
}

// put writes key gzip-compressed: body is []byte or string as is, anything
// else JSON-encoded.
func (s *srcStore) put(key string, body any) {
	s.t.Helper()
	var raw []byte
	switch b := body.(type) {
	case []byte:
		raw = b
	case string:
		raw = []byte(b)
	default:
		var err error
		if raw, err = json.Marshal(b); err != nil {
			s.t.Fatal(err)
		}
	}
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	if _, err := zw.Write(raw); err != nil {
		s.t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		s.t.Fatal(err)
	}
	s.file(key, buf.Bytes())
}

// file writes key's bytes verbatim (an asset, or a deliberately broken object).
func (s *srcStore) file(key string, body []byte) {
	s.t.Helper()
	p := filepath.Join(s.dir, filepath.FromSlash(key))
	if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
		s.t.Fatal(err)
	}
	if err := os.WriteFile(p, body, 0o640); err != nil {
		s.t.Fatal(err)
	}
}

func (s *srcStore) root(m int, t int64) {
	s.put("db.gz", map[string]any{"v": 3, "m": m, "t": t})
}

// srcFeed is a manifest feed entry (srr's FeedPublic wire keys).
type srcFeed struct {
	Title      string `json:"title"`
	URL        string `json:"url"`
	Watermark  int64  `json:"wm,omitempty"`
	FetchError string `json:"ferr,omitempty"`
	LastOK     int64  `json:"last_ok,omitempty"`
	FailStreak int    `json:"fail_streak,omitempty"`
	LastNew    int64  `json:"last_new,omitempty"`
	Tag        string `json:"tag,omitempty"`
	NoTitle    bool   `json:"nt,omitempty"`
	ExpireDays int    `json:"exp,omitempty"`
	Expired    int    `json:"xp,omitempty"`
	TotalArt   int    `json:"total_art"`
	AddIdx     int    `json:"add_idx"`
}

// srcManifest is manifest/<m>.gz with the fields the importer reads; Names is
// the raw `names` object.
type srcManifest struct {
	V         int             `json:"v"`
	M         int             `json:"m"`
	FetchedAt int64           `json:"fetched_at"`
	TotalArt  int             `json:"total_art"`
	NA        int             `json:"na,omitempty"`
	WF        map[string]int  `json:"wf,omitempty"`
	Names     map[string]any  `json:"names"`
	Feeds     map[int]srcFeed `json:"feeds"`
}

func (s *srcStore) manifest(m srcManifest) {
	s.t.Helper()
	if m.V == 0 {
		m.V = 3
	}
	s.put("manifest/"+strconv.Itoa(m.M)+".gz", m)
}

// srcLine is one data-pack JSONL line (srr's ArticleData wire keys).
type srcLine struct {
	F int    `json:"f"`
	A int64  `json:"a"`
	P int64  `json:"p,omitempty"`
	T string `json:"t,omitempty"`
	L string `json:"l,omitempty"`
	C string `json:"c"`
	G string `json:"g,omitempty"`
}

// data writes key as JSONL of lines (no lines: an empty object).
func (s *srcStore) data(key string, lines ...srcLine) {
	s.t.Helper()
	var b strings.Builder
	for _, l := range lines {
		raw, err := json.Marshal(l)
		if err != nil {
			s.t.Fatal(err)
		}
		b.Write(raw)
		b.WriteByte('\n')
	}
	s.put(key, b.String())
}

// srcSeenEntry and srcFeedState are one row of the seen sidecar's dedup
// section and one record of its per-feed section.
type srcSeenEntry struct {
	feed int
	day  uint16
	hash uint32
}

type srcFeedState struct {
	etag, lastMod string
	bg            []uint32
}

// seen writes the sidecar in srr's v2 layout: SEEN, 2, n, the three columns,
// then the per-feed records sorted by id.
func (s *srcStore) seen(key string, entries []srcSeenEntry, feeds map[int]srcFeedState) {
	s.t.Helper()
	buf := append([]byte("SEEN"), 2)
	buf = binary.LittleEndian.AppendUint32(buf, uint32(len(entries)))
	for _, e := range entries {
		buf = binary.LittleEndian.AppendUint16(buf, uint16(e.feed))
	}
	for _, e := range entries {
		buf = binary.LittleEndian.AppendUint16(buf, e.day)
	}
	for _, e := range entries {
		buf = binary.LittleEndian.AppendUint32(buf, e.hash)
	}
	ids := make([]int, 0, len(feeds))
	for id := range feeds {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	buf = binary.LittleEndian.AppendUint32(buf, uint32(len(ids)))
	for _, id := range ids {
		f := feeds[id]
		buf = binary.LittleEndian.AppendUint16(buf, uint16(id))
		for _, str := range []string{f.etag, f.lastMod} {
			buf = binary.LittleEndian.AppendUint16(buf, uint16(len(str)))
			buf = append(buf, str...)
		}
		buf = binary.LittleEndian.AppendUint16(buf, uint16(len(f.bg)))
		for _, g := range f.bg {
			buf = binary.LittleEndian.AppendUint32(buf, g)
		}
	}
	s.put(key, buf)
}

// The basic store's fixed values. Feed 1 was removed (its line, chron 1, is
// skipped), chron 3 is feed 2's id-reuse orphan below its add_idx 4, and chron
// 4 rides a delta segment: 3 of 5 lines are imported (chrons 0, 2, 4).
const (
	basicT       = int64(1_000_000)
	basicKeyA    = "assets/ab/abcdef0123456789.png"
	basicKeyGone = "assets/cd/cdef0123456789ab.png"
	urlA         = "https://feeds.example.com/a"
	urlC         = "https://feeds.example.org/c"
)

// basicSrc is a small, valid v3 store: manifest 1, feeds 0 and 2 (1 removed),
// data/1.gz holding chrons 0–3, the delta data/2.gz holding chron 4, a seen
// sidecar (one row of the removed feed), config with a recipe, feed overrides
// and two watch rules (`late`'s floor at 2), one asset on disk and one
// referenced key missing.
func basicSrc(t *testing.T) *srcStore {
	t.Helper()
	s := newSrc(t)
	s.root(1, basicT)
	s.manifest(basicManifest())
	s.data("data/1.gz",
		srcLine{F: 0, A: basicT - 50, P: 100, T: "alpha one", L: "https://feeds.example.com/1", C: `<p>one <img src="` + basicKeyA + `"></p>`, G: "en"},
		srcLine{F: 1, A: basicT - 40, T: "removed feed", C: "<p>gone</p>"},
		srcLine{F: 0, A: basicT - 30, T: "beta two", C: `<p>two <img src="` + basicKeyGone + `"></p>`},
		srcLine{F: 2, A: basicT - 20, T: "orphan", C: "<p>below add_idx</p>"},
	)
	s.data("data/2.gz", srcLine{F: 2, A: basicT - 10, P: 200, T: "Alpha three", C: `<p>three <img src="` + basicKeyA + `"></p>`})
	s.seen("seen/0.gz",
		[]srcSeenEntry{{0, 20000, 11}, {0, 20001, 12}, {1, 20000, 13}, {2, 20002, 14}},
		map[int]srcFeedState{0: {etag: `"a-1"`, lastMod: "Mon, 05 Oct 2026 10:00:00 GMT", bg: []uint32{7, 8}}})
	s.put("config.gz", basicConfig())
	s.file(basicKeyA, []byte("png bytes"))
	return s
}

// basicConfig is basicSrc's config.gz; tests edit the copy it returns and
// re-publish it.
func basicConfig() map[string]any {
	return map[string]any{
		"v":       3,
		"recipes": map[string]any{"default": map[string]any{"pipe": []string{"#sanitize", "#minify"}}, "clip": map[string]any{"pipe": []string{"#sanitize"}, "secrets": []string{"demo"}}},
		"dd":      45,
		"watch":   map[string]string{"all": "title=/alpha/i", "late": "content=/three/"},
		"feeds":   map[int]any{0: map[string]any{"recipe": "clip", "dd": 7, "dt": true}, 2: map[string]any{"pipe": []string{"#default", "#minify"}}},
	}
}

// basicManifest is basicSrc's manifest 1; tests edit a copy and re-publish it.
func basicManifest() srcManifest {
	return srcManifest{
		M: 1, FetchedAt: basicT - 10, TotalArt: 5, NA: 1,
		WF: map[string]int{"all": 0, "late": 2},
		Names: map[string]any{
			"data":   map[string]any{"b": 1, "r": [][2]int{{1, 1}}, "l": 1},
			"deltas": map[string]any{"s": "data", "r": []int{2}},
			"seen":   map[string]any{"s": "seen", "stem": 0},
		},
		Feeds: map[int]srcFeed{
			0: {Title: "A", URL: urlA, Tag: "news", Watermark: 500, LastOK: 900, TotalArt: 2, AddIdx: 0},
			2: {Title: "C", URL: urlC, ExpireDays: 30, TotalArt: 1, AddIdx: 4},
		},
	}
}
