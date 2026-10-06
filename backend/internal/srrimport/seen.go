package srrimport

import (
	"cmp"
	"encoding/binary"
	"fmt"
	"slices"
)

// The seen sidecar's binary layout. tag:seen.go:50-56
const (
	seenMagic = "SEEN"
	// SeenVersion is the layout srr writes (v2 adds each feed's bg).
	SeenVersion = 2
	// seenHeaderLen is magic(4) + version(1) + count u32(4).
	seenHeaderLen = 9
	// seenRowLen is the per-entry on-disk size across the three columns:
	// feed_id u16 + when u16 + hash u32.
	seenRowLen = 2 + 2 + 4
)

// SeenEntry is one remembered (feed, hash) and the unix-day it was last
// present in the feed's window. Edit 3: one entry of srr's pool map, whose
// key seenKey packs (tag:seen.go:98), split back into its feed and hash.
type SeenEntry struct {
	Feed int
	Hash uint32
	Day  uint16
}

// FeedState is one feed's persisted fetch state: the HTTP validators and the
// BoundaryGUIDs window (bg; nil in a version-1 sidecar). tag:seen.go:85-89
// (feedState)
type FeedState struct {
	ETag         string
	LastModified string
	BG           []uint32
}

// Seen is a decoded seen sidecar (edit 3: a plain result instead of srr's
// in-memory pool).
type Seen struct {
	// Version is the sidecar's layout version, 1 or 2.
	Version int
	// Entries holds one entry per (feed, hash), sorted by feed, day, hash.
	Entries []SeenEntry
	// Feeds holds the per-feed fetch state, keyed by feed id.
	Feeds map[int]FeedState
}

// seenKey packs a feed id and a u32 hash into the pool's map key.
// tag:seen.go:98
func seenKey(feedID int, h uint32) uint64 { return uint64(uint16(feedID))<<32 | uint64(h) }

// ParseSeen decodes a gunzipped seen sidecar. A bad magic or version, a
// truncated section, or trailing bytes is a corruption error. srr degraded to
// an empty pool on one; the importer refuses (IMP-g). tag:seen.go:360-434
// (parseSeen), with edit 3: the rows land in the same map srr's pool used (a
// repeated (feed, hash) keeps its last day, as in srr) and are then listed.
func ParseSeen(data []byte) (*Seen, error) {
	if len(data) < seenHeaderLen {
		return nil, fmt.Errorf("seen: short body (%d bytes)", len(data))
	}
	if string(data[:4]) != seenMagic {
		return nil, fmt.Errorf("seen: bad magic %q", data[:4])
	}
	version := data[4]
	if version != 1 && version != 2 {
		return nil, fmt.Errorf("seen: unsupported version %d", version)
	}
	n := int(binary.LittleEndian.Uint32(data[5:seenHeaderLen]))

	// Dedup section: three columns of n entries.
	pos := seenHeaderLen
	if n < 0 || len(data)-pos < n*seenRowLen {
		return nil, fmt.Errorf("seen: truncated dedup section (%d entries, %d bytes left)", n, len(data)-pos)
	}
	pool := map[uint64]uint16{}
	fidOff := pos
	whenOff := fidOff + n*2
	hashOff := whenOff + n*2
	for i := range n {
		fid := binary.LittleEndian.Uint16(data[fidOff+i*2:])
		when := binary.LittleEndian.Uint16(data[whenOff+i*2:])
		h := binary.LittleEndian.Uint32(data[hashOff+i*4:])
		pool[seenKey(int(fid), h)] = when
	}
	pos = hashOff + n*4

	// Per-feed section: count, then per-feed length-prefixed records (+ v2 bg).
	feeds := map[int]FeedState{}
	if len(data)-pos < 4 {
		return nil, fmt.Errorf("seen: missing feed section")
	}
	m := int(binary.LittleEndian.Uint32(data[pos:]))
	pos += 4
	for range m {
		if len(data)-pos < 2 {
			return nil, fmt.Errorf("seen: truncated feed record")
		}
		fid := int(binary.LittleEndian.Uint16(data[pos:]))
		pos += 2
		etag, np, err := readLenPrefixed(data, pos)
		if err != nil {
			return nil, err
		}
		lastMod, np2, err := readLenPrefixed(data, np)
		if err != nil {
			return nil, err
		}
		pos = np2
		fs := FeedState{ETag: etag, LastModified: lastMod}
		if version >= 2 {
			if len(data)-pos < 2 {
				return nil, fmt.Errorf("seen: truncated bg count")
			}
			bn := int(binary.LittleEndian.Uint16(data[pos:]))
			pos += 2
			if len(data)-pos < bn*4 {
				return nil, fmt.Errorf("seen: bg overruns body (%d entries, %d left)", bn, len(data)-pos)
			}
			bg := make([]uint32, bn)
			for j := range bn {
				bg[j] = binary.LittleEndian.Uint32(data[pos:])
				pos += 4
			}
			fs.BG = bg
		}
		feeds[fid] = fs
	}
	if pos != len(data) {
		return nil, fmt.Errorf("seen: %d trailing bytes", len(data)-pos)
	}

	s := &Seen{Version: int(version), Entries: make([]SeenEntry, 0, len(pool)), Feeds: feeds}
	for k, day := range pool {
		s.Entries = append(s.Entries, SeenEntry{Feed: int(k >> 32), Hash: uint32(k), Day: day})
	}
	slices.SortFunc(s.Entries, func(a, b SeenEntry) int {
		return cmp.Or(cmp.Compare(a.Feed, b.Feed), cmp.Compare(a.Day, b.Day), cmp.Compare(a.Hash, b.Hash))
	})
	return s, nil
}

// readLenPrefixed reads a u16 LE length then that many bytes as a string,
// returning the value and the new cursor. tag:seen.go:438-448
func readLenPrefixed(data []byte, pos int) (string, int, error) {
	if len(data)-pos < 2 {
		return "", 0, fmt.Errorf("seen: truncated length prefix")
	}
	n := int(binary.LittleEndian.Uint16(data[pos:]))
	pos += 2
	if len(data)-pos < n {
		return "", 0, fmt.Errorf("seen: string overruns body (%d bytes, %d left)", n, len(data)-pos)
	}
	return string(data[pos : pos+n]), pos + n, nil
}
