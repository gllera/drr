package main

import (
	"drr/engine"
	"drr/ingest"
)

// The seen pool is drr's dedup memory: the `seen` table, remembering per feed
// the last day each item GUID (and, optionally, folded title) was present in
// the feed's response. It catches re-promotion duplicates — a feed
// re-publishing an old item with a fresh pubDate but a stable GUID after it
// left the feed's window — which the watermark cannot (the re-dated pub sits
// above it). The engine owns the rows (stamp, window, age, flood cap,
// dead-feed purge: engine/seen.go); a fetch cycle copies the selected feeds'
// rows into a seenPool in its snapshot (DB.seenSnapshot), the fan-out reads
// it lock-free, and each feed's write session writes what its record saw, if
// the record survived (D75).
//
// A row's window bit (D92) marks the GUID hashes of the feed's most recent
// non-empty response: an un-aged snapshot of the last window, which was the
// feeds row's bg blob before D92. FMT3's argument — the snapshot is not
// redundant with the pool — now holds between the flagged and unflagged rows
// of one table. Unflagged rows are AGE-BOUNDED (the cycle end's eviction
// sweeps the whole pool once per UTC day, D77, so a feed that 304s past its
// horizon keeps none of them; a feed's session trims only its own flood cap,
// EvictSeenCap, D75) and GATED PER FEED (DedupDays == -1 turns them off and
// purges them). Flagged rows are neither: no age pass, purge or flood cap
// deletes them while the feed lives (each only raises their day to the newest
// it deleted, D185: engine.Tx's evictUnflagged), and the
// classification consults them with the pool on or off.
//
// The oldest day of a feed's rows bounds its back-dated items (D185,
// Feed.fetchURL): no row of a live feed ever went whose day is later than
// the oldest day of the rows it still has, and an item's row is dated no
// earlier than the item's pub, so an unpooled item dated after that day was
// never stored under its GUID. On a dateless feed (no pubDate ⇒ Watermark stays 0
// ⇒ no watermark floor) either gap in the unflagged rows would re-ingest the
// whole window; the flagged ones cover both. Pinned by
// TestFetchDatelessWindowDedupedAfterPoolHorizon and
// TestFetchDisabledPoolKeepsItsWindow.

const (
	// The dedup horizon and its off switch live in the engine
	// (engine.DefaultDedupDays, engine.DedupDisabled); these are their names
	// in this package.
	defaultDedupDays = engine.DefaultDedupDays
	dedupDisabled    = engine.DedupDisabled
)

// seenEntry is one seen row as the pool holds it: the day it was last seen
// (unix days) and its window bit (D92).
type seenEntry struct {
	day    uint16
	window bool
}

// windowSum fingerprints a feed's window (D92): how many hashes carry the
// bit, their sum, and the sum of each one's high 16 bits times its low 16
// bits (which tells apart two windows of one count and sum). The stale-fetch
// guard compares the one a fetch's snapshot held with the live one
// (applyFetched, engine.Tx.SeenWindowSum, which computes it the same way).
type windowSum struct {
	n         int
	sum, prod int64
}

// add counts hash h into the fingerprint.
func (w *windowSum) add(h uint32) {
	w.n++
	w.sum += int64(h)
	w.prod += int64(h>>16) * int64(h&0xffff)
}

// seenPool is the fan-out's read-only view of the pool: one flat map keyed
// feed_id<<32 | hash → the row, and each feed's window fingerprint. Reads
// (has, lookup, window) are lock-free — the pool is the cycle's snapshot,
// immutable during the concurrent feed fan-out; each feed's new stamps and
// window ride its record to its write session instead. Every method is
// nil-receiver-safe so the fetch tests' pool-less fetchRun literals (and a
// feed with the pool disabled) don't panic.
type seenPool struct {
	m map[uint64]seenEntry
	// win is each feed's window fingerprint, kept as load fills m: a guard
	// record reads its feed's in O(1), never a scan of m.
	win map[int]windowSum
	// oldest is each feed's oldest row day, flagged or not, kept as load
	// fills m (D185): the floor of the feed's back-dated items.
	oldest map[int]uint16
}

func newSeenPool() *seenPool {
	return &seenPool{m: map[uint64]seenEntry{}, win: map[int]windowSum{}, oldest: map[int]uint16{}}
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

// has reports whether (feedID, hash) has a row, flagged or not. Pure read: no
// lazy init, no memoization, so concurrent fan-out readers need no lock.
func (p *seenPool) has(feedID int, h uint32) bool {
	if p == nil {
		return false
	}
	_, ok := p.m[seenKey(feedID, h)]
	return ok
}

// lookup reports, in one map read, whether (feedID, hash) has a row (pooled)
// and whether that row carries the window bit (flagged, D92): the
// classification asks both of every GUID (Feed.fetchURL). A pure read, like
// has.
func (p *seenPool) lookup(feedID int, h uint32) (pooled, flagged bool) {
	if p == nil {
		return false, false
	}
	e, ok := p.m[seenKey(feedID, h)]
	return ok, e.window
}

// window is the feed's window fingerprint as the snapshot read it (D92): the
// guard record's priorWindow.
func (p *seenPool) window(feedID int) windowSum {
	if p == nil {
		return windowSum{}
	}
	return p.win[feedID]
}

// oldestDay is the day of the feed's oldest row as the snapshot read it,
// flagged or not; ok is false for a feed with no row (D185).
func (p *seenPool) oldestDay(feedID int) (day uint16, ok bool) {
	if p == nil {
		return 0, false
	}
	day, ok = p.oldest[feedID]
	return day, ok
}

// load copies one seen row into the pool as it is, counts a flagged one
// into its feed's window fingerprint and keeps its feed's oldest day: how
// seenSnapshot fills the pool from the seen rows, each row once (LoadSeen's
// rows are distinct by the primary key).
func (p *seenPool) load(feedID int, h uint32, day uint16, window bool) {
	if p == nil {
		return
	}
	p.m[seenKey(feedID, h)] = seenEntry{day: day, window: window}
	if window {
		w := p.win[feedID]
		w.add(h)
		p.win[feedID] = w
	}
	if d, ok := p.oldest[feedID]; !ok || day < d {
		p.oldest[feedID] = day
	}
}
