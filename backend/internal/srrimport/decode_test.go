package srrimport

import (
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func TestDecodeRootVersionGate(t *testing.T) {
	for _, c := range []struct {
		body    string
		version int
		legacy  bool   // ErrLegacyFormat, else ErrUnsupportedFormat
		text    string // a substring of the message
	}{
		{`{"seq":3,"total_art":5,"feeds":{}}`, 0, true, "db.gz is at format v0, the layout before srr's manifest cutover"},
		{`{"v":1,"m":4}`, 1, true, "format v1"},
		{`{"v":2,"m":4}`, 2, false, "an intermediate build of the manifest cutover"},
		{`{"v":4,"m":4}`, 4, false, "db.gz was written by a newer srr (format v4, this binary supports v3)"},
	} {
		_, err := DecodeRoot([]byte(c.body))
		var fe *FormatError
		if !errors.As(err, &fe) || fe.Version != c.version || fe.Key != RootKey || !strings.Contains(err.Error(), c.text) {
			t.Errorf("DecodeRoot(%s) = %v, want a FormatError at v%d containing %q", c.body, err, c.version, c.text)
		}
		if errors.Is(err, ErrLegacyFormat) != c.legacy || errors.Is(err, ErrUnsupportedFormat) == c.legacy {
			t.Errorf("DecodeRoot(%s) = %v: legacy %v, unsupported %v; want legacy %v", c.body, err,
				errors.Is(err, ErrLegacyFormat), errors.Is(err, ErrUnsupportedFormat), c.legacy)
		}
	}
	if _, err := DecodeRoot([]byte(`{"v":3}`)); err == nil || !strings.Contains(err.Error(), "a v3 root must name a manifest (m=0)") {
		t.Errorf("m absent: %v", err)
	}
	if _, err := DecodeRoot([]byte(`{"v":3,`)); err == nil || !strings.HasPrefix(err.Error(), "decode db.gz: ") {
		t.Errorf("broken JSON: %v", err)
	}
	r, err := DecodeRoot([]byte(`{"v":3,"m":7,"t":12}`))
	if err != nil || r != (Root{Version: 3, ManifestNum: 7, FetchedAt: 12}) {
		t.Errorf("DecodeRoot = %+v, %v", r, err)
	}
}

func TestDecodeManifestChecks(t *testing.T) {
	for _, c := range []struct{ body, text string }{
		{`{"v":3,"m":4}`, "manifest/5.gz declares generation 4 but db.gz names 5"},
		{`{"m":5}`, "manifest/5.gz declares format v0, which no srr manifest ever carried"},
		{`{"v":1,"m":5}`, "manifest/5.gz declares format v1, which no srr manifest ever carried"},
		{`{"v":2,"m":5}`, "manifest/5.gz is at format v2"},
		{`{"v":4,"m":5}`, "manifest/5.gz was written by a newer srr"},
		{`{"v":3,"m":5,"total_art":-1}`, "decode db.gz: total_art -1 is negative"},
		{`{"v":3,"m":5,"total_art":3,"na":4,"names":{"deltas":{"r":[9]}}}`, "na 4 out of range [0, total_art=3]"},
		{`{"v":3,"m":5,"total_art":3,"names":{"deltas":{"r":[9]}}}`, "1 delta segment(s) named for 0 delta article(s)"},
		{`{"v":3,"m":5,"total_art":3,"na":2}`, "0 delta segment(s) named for 2 delta article(s)"},
		{`{"v":3,"m":5,"feeds":{"65536":{"url":"u"}}}`, "feed id 65536 out of range [0, 65535]"},
		{`{"v":3,"m":5,"feeds":{"-1":{"url":"u"}}}`, "feed id -1 out of range"},
		{`{"v":3,"m":5,"feeds":{"x":{}}}`, "decode manifest/5.gz: "},
		// encoding/json/v2 frames a method's error with its own clause (D96).
		{`{"v":3,"m":5,"names":{"data":{"r":[[1,-1]]}}}`, `manifest names "data": …negative run length -1`},
	} {
		_, err := DecodeManifest([]byte(c.body), 5)
		for _, frag := range strings.Split(c.text, "…") {
			if err == nil || !strings.Contains(err.Error(), frag) {
				t.Errorf("DecodeManifest(%s) = %v, want %q", c.body, err, c.text)
			}
		}
	}
	// Every manifest v but 3 is unsupported and never legacy: srr wrote no
	// manifest before its cutover, so R1's migration hint must not apply.
	for _, v := range []int{0, 1, 2, 4} {
		_, err := DecodeManifest([]byte(`{"v":`+strconv.Itoa(v)+`,"m":5}`), 5)
		var fe *FormatError
		if !errors.As(err, &fe) || fe.Key != "manifest/5.gz" || fe.Version != v || !errors.Is(err, ErrUnsupportedFormat) || errors.Is(err, ErrLegacyFormat) {
			t.Errorf("manifest v%d: %v, want an unsupported, never legacy, FormatError", v, err)
		}
	}
	// No names at all: an empty table, not a nil one.
	m, err := DecodeManifest([]byte(`{"v":3,"m":5,"fetched_at":9,"feeds":{"0":{"url":"u","total_art":0,"add_idx":0}}}`), 5)
	if err != nil || m.Names == nil || m.Names.DataKeys() != nil || len(m.Names.DeltaKeys()) != 0 || m.Names.SeenKey() != "" || m.FetchedAt != 9 || m.Feeds[0].URL != "u" {
		t.Errorf("DecodeManifest without names = %+v, %v", m, err)
	}
}

func TestNamesDecode(t *testing.T) {
	m, err := DecodeManifest([]byte(`{"v":3,"m":1,"total_art":20,"na":2,"names":{
		"data":{"b":1,"r":[[101,2],[116,1]],"l":3},
		"idx":{"r":[[0,1]],"l":0},
		"watch":{"r":[[2,1]],"l":0},
		"deltas":{"r":[7,8]},
		"seen":{"s":"seen","stem":4},
		"aref":{"s":"seen","stem":5},
		"hsum":{"s":"idx","stem":6,"covers":1},
		"ssum":{"s":"meta","stem":7,"covers":1},
		"next":{"data":9}}}`), 1)
	if err != nil {
		t.Fatal(err)
	}
	n := m.Names
	if d := n.Series["data"]; d.Base != 1 || !slices.Equal(d.Stems, []int{101, 102, 116}) || d.Tail != 3 {
		t.Errorf("data = %+v", d)
	}
	if !slices.Equal(n.DataKeys(), []string{"data/101.gz", "data/102.gz", "data/116.gz"}) {
		t.Errorf("DataKeys = %v", n.DataKeys())
	}
	// deltas.s defaults to the data series; the singletons are not series.
	if n.Deltas.Series != "data" || !slices.Equal(n.DeltaKeys(), []string{"data/7.gz", "data/8.gz"}) {
		t.Errorf("deltas = %+v, keys %v", n.Deltas, n.DeltaKeys())
	}
	if len(n.Series) != 3 || n.Series["idx"] == nil || n.Series["watch"] == nil {
		t.Errorf("series = %v, want data, idx and watch only", n.Series)
	}
	if n.SeenKey() != "seen/4.gz" || n.ARef.Key() != "seen/5.gz" || n.HSum.Key() != "idx/6.gz" || n.SSum.Covers != 1 || n.Next["data"] != 9 {
		t.Errorf("singletons = seen %v aref %v hsum %v ssum %v next %v", n.Seen, n.ARef, n.HSum, n.SSum, n.Next)
	}

	// DataKeys keeps the list order and never sorts: chron is the ordinal over
	// names.data as listed (design §4.2). Every committed store happens to list
	// ascending stems, so only this case tells the two apart.
	m, err = DecodeManifest([]byte(`{"v":3,"m":1,"names":{"data":{"b":1,"r":[[116,1],[101,2]],"l":3}}}`), 1)
	if err != nil {
		t.Fatal(err)
	}
	if got := m.Names.DataKeys(); !slices.Equal(got, []string{"data/116.gz", "data/101.gz", "data/102.gz"}) {
		t.Errorf("non-monotone runs: DataKeys = %v, want list order", got)
	}
}

func TestSeriesNamesRefusals(t *testing.T) {
	for _, c := range []struct{ body, text string }{
		{`{"b":1,"r":[[1,-1]]}`, "negative run length -1"},
		{`{"b":1,"r":[[1,2]],"l":3}`, "tail position 3 outside the listed range [1, 3)"},
		{`{"b":1,"r":[[1,2]],"l":0}`, "tail position 0 outside the listed range [1, 3)"},
		{`{"b":0,"l":0}`, "tail position 0 outside the listed range [0, 0)"},
	} {
		var s SeriesNames
		if err := s.UnmarshalJSON([]byte(c.body)); err == nil || err.Error() != c.text {
			t.Errorf("UnmarshalJSON(%s) = %v, want %q", c.body, err, c.text)
		}
	}
	var s SeriesNames
	if err := s.UnmarshalJSON([]byte(`{"r":[[5,1]]}`)); err != nil || s.Tail != -1 || !slices.Equal(s.Stems, []int{5}) {
		t.Errorf("no tail: %+v, %v", s, err)
	}
}

func TestDecodeConfig(t *testing.T) {
	c, err := DecodeConfig(nil)
	if err != nil || c.Version != 0 || c.Recipes != nil || c.Feeds != nil || c.DedupDays != 0 {
		t.Errorf("absent config = %+v, %v; want the zero config", c, err)
	}
	if _, err := DecodeConfig([]byte{}); err == nil || !strings.HasPrefix(err.Error(), "decode config.gz: ") {
		t.Errorf("present but empty: %v", err)
	}
	if _, err := DecodeConfig([]byte(`{"v":4}`)); !errors.Is(err, ErrUnsupportedFormat) || !strings.Contains(err.Error(), "config.gz was written by a newer srr") {
		t.Errorf("v4: %v", err)
	}
	// srr's own config gate refuses only a newer v (edit 5 does not apply).
	c, err = DecodeConfig([]byte(`{"v":2,"dd":9,"out":[{"name":"x"},{"name":"y"}],"feeds":{"3":{"recipe":"r","dt":true}}}`))
	if err != nil || c.DedupDays != 9 || len(c.Out) != 2 || c.Feeds[3].Recipe != "r" || !c.Feeds[3].DedupTitle {
		t.Errorf("v2 config = %+v, %v", c, err)
	}
}
