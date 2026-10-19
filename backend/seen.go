package main

import (
	"drr/engine"
	"drr/ingest"
)

// The seen pool is drr's persistent, age-bounded dedup memory: the `seen`
// table, remembering per feed the last day each item GUID (and, optionally,
// folded title) was present in the feed window. It catches re-promotion
// duplicates — a feed re-publishing an old item with a fresh pubDate but a
// stable GUID that has fallen out of the small per-feed BoundaryGUIDs
// snapshot — which neither the watermark (the re-dated pub sits above it) nor
// bg (the GUID aged out) can. The engine owns the rows (stamp, age, flood cap,
// dead-feed purge: engine/seen.go); a fetch cycle copies the selected feeds'
// rows into a seenPool in its snapshot (DB.seenSnapshot), the fan-out reads
// it lock-free, and each feed's write session stamps what its record saw, if
// the record survived (D75).
//
// The pool does NOT make bg redundant (FMT3): the pool is age-bounded (the
// cycle end's eviction sweeps the whole pool once per UTC day, D77, so a feed
// that 304s past its horizon keeps nothing; a feed's session trims only its
// own flood cap, EvictSeenCap, D75) and gated per feed (DedupDays == -1 turns it off),
// while bg is an un-aged, ungated snapshot of the last window. They cover complementary failures —
// see Feed.BoundaryGUIDs for the full case.

const (
	// The dedup horizon and its off switch live in the engine
	// (engine.DefaultDedupDays, engine.DedupDisabled); these are their names
	// in this package.
	defaultDedupDays = engine.DefaultDedupDays
	dedupDisabled    = engine.DedupDisabled
)

// seenPool is the fan-out's read-only view of the pool: one flat map keyed
// feed_id<<32 | hash → the day it was last seen (unix days). Reads (has) are
// lock-free — the pool is the cycle's snapshot, immutable during the
// concurrent feed fan-out; each feed's new stamps ride its record to its write
// session instead. Every method is nil-receiver-safe so the fetch tests'
// pool-less fetchRun literals (and a feed with the pool disabled) don't panic.
type seenPool struct {
	m map[uint64]uint16
}

func newSeenPool() *seenPool {
	return &seenPool{m: map[uint64]uint16{}}
}

// seenKey packs a feed id and a u32 hash into the pool's map key. drr's feed
// ids are never reused and have no 65536 ceiling (D5), so the id keeps all 32
// bits; ids below 2^32 never collide.
func seenKey(feedID int, h uint32) uint64 { return uint64(uint32(feedID))<<32 | uint64(h) }

// fnv32 delegates to ingest.Hash (ingest/feed.go, the single FNV-32a
// implementation), so a folded-title hash lands in the same u32 keyspace the
// ingest layer stamps item GUIDs into — membership (has) is the OR over both
// axes.
func fnv32(s string) uint32 { return ingest.Hash(s) }

// titleHash hashes a folded title (engine.Fold, the same folding title search
// uses) into the shared per-feed keyspace. Two titles that fold to the
// same tokens collide — the intended title-dedup behavior.
func titleHash(title string) uint32 { return fnv32(engine.Fold(title)) }

// has reports whether (feedID, hash) is remembered. Pure read: no lazy init, no
// memoization, so concurrent fan-out readers need no lock.
func (p *seenPool) has(feedID int, h uint32) bool {
	if p == nil {
		return false
	}
	_, ok := p.m[seenKey(feedID, h)]
	return ok
}

// stamp records that (feedID, hash) was present on day: how seenSnapshot
// fills the pool from the seen rows.
func (p *seenPool) stamp(feedID int, h uint32, day uint16) {
	if p == nil {
		return
	}
	p.m[seenKey(feedID, h)] = day
}
