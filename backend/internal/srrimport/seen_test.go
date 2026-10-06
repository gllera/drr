package srrimport

import (
	"encoding/binary"
	"maps"
	"slices"
	"testing"
)

// seenBody encodes a seen sidecar the way srr's marshal did
// (tag:seen.go:292-348): header, the three columns, then the feed section.
func seenBody(version byte, rows [][3]uint32, feeds map[uint16]FeedState) []byte {
	b := append([]byte(seenMagic), version)
	b = binary.LittleEndian.AppendUint32(b, uint32(len(rows)))
	for _, r := range rows {
		b = binary.LittleEndian.AppendUint16(b, uint16(r[0]))
	}
	for _, r := range rows {
		b = binary.LittleEndian.AppendUint16(b, uint16(r[1]))
	}
	for _, r := range rows {
		b = binary.LittleEndian.AppendUint32(b, r[2])
	}
	b = binary.LittleEndian.AppendUint32(b, uint32(len(feeds)))
	for _, id := range slices.Sorted(maps.Keys(feeds)) {
		fs := feeds[id]
		b = binary.LittleEndian.AppendUint16(b, id)
		for _, s := range []string{fs.ETag, fs.LastModified} {
			b = binary.LittleEndian.AppendUint16(b, uint16(len(s)))
			b = append(b, s...)
		}
		if version >= 2 {
			b = binary.LittleEndian.AppendUint16(b, uint16(len(fs.BG)))
			for _, g := range fs.BG {
				b = binary.LittleEndian.AppendUint32(b, g)
			}
		}
	}
	return b
}

func TestParseSeen(t *testing.T) {
	// rows are {feed, day, hash}; a repeated (feed, hash) keeps its last day,
	// as srr's pool map did.
	rows := [][3]uint32{{1, 20500, 7}, {0, 20501, 9}, {1, 20499, 3}, {0, 20501, 9}, {1, 20510, 7}}
	feeds := map[uint16]FeedState{0: {ETag: `"e"`, LastModified: "lm", BG: []uint32{5, 6}}, 4: {}}
	s, err := ParseSeen(seenBody(2, rows, feeds))
	if err != nil {
		t.Fatal(err)
	}
	wantRows := []SeenEntry{{0, 9, 20501}, {1, 3, 20499}, {1, 7, 20510}}
	if s.Version != 2 || !slices.Equal(s.Entries, wantRows) {
		t.Errorf("v2 = version %d entries %v, want %v", s.Version, s.Entries, wantRows)
	}
	if f := s.Feeds[0]; f.ETag != `"e"` || f.LastModified != "lm" || !slices.Equal(f.BG, []uint32{5, 6}) || len(s.Feeds) != 2 {
		t.Errorf("v2 feeds = %+v", s.Feeds)
	}
	// Version 1 has no bg.
	s, err = ParseSeen(seenBody(1, rows[:1], map[uint16]FeedState{3: {ETag: "x"}}))
	if err != nil || s.Version != 1 || s.Feeds[3].ETag != "x" || s.Feeds[3].BG != nil {
		t.Errorf("v1 = %+v, %v", s, err)
	}
	// An empty pool still has its feed section.
	if s, err := ParseSeen(seenBody(2, nil, nil)); err != nil || len(s.Entries) != 0 || len(s.Feeds) != 0 {
		t.Errorf("empty = %+v, %v", s, err)
	}
}

func TestParseSeenRefusesCorruption(t *testing.T) {
	good := seenBody(2, [][3]uint32{{0, 1, 2}}, map[uint16]FeedState{0: {ETag: "ab", BG: []uint32{1}}})
	// good: header 9 | columns 8 | feed count 4 | id 2 | etag 2+2 | lm 2 | bg count 2 | bg 4 = 35
	if len(good) != 35 {
		t.Fatalf("good body is %d bytes, want 35", len(good))
	}
	set := func(b []byte, off int, v ...byte) []byte {
		c := slices.Clone(b)
		copy(c[off:], v)
		return c
	}
	for _, c := range []struct {
		name string
		body []byte
		text string
	}{
		{"short", good[:8], "seen: short body (8 bytes)"},
		{"magic", set(good, 0, 'S', 'E', 'E', 'X'), `seen: bad magic "SEEX"`},
		{"version", set(good, 4, 3), "seen: unsupported version 3"},
		{"dedup", set(good, 5, 9), "seen: truncated dedup section (9 entries, 26 bytes left)"},
		{"feed section", good[:17], "seen: missing feed section"},
		{"feed record", good[:22], "seen: truncated feed record"},
		{"length prefix", good[:24], "seen: truncated length prefix"},
		{"string", set(good, 23, 99), "seen: string overruns body (99 bytes, 10 left)"},
		{"bg count", good[:30], "seen: truncated bg count"},
		{"bg", set(good, 29, 2), "seen: bg overruns body (2 entries, 4 left)"},
		{"trailing", append(slices.Clone(good), 0), "seen: 1 trailing bytes"},
	} {
		if _, err := ParseSeen(c.body); err == nil || err.Error() != c.text {
			t.Errorf("%s: ParseSeen = %v, want %q", c.name, err, c.text)
		}
	}
}
