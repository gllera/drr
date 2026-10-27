package main

import (
	"sync"
	"time"

	"drr/mod"
)

// The hold budget (D186). In drr serve's scheduled cycles a
// #readability page fetch that fails for a reason that may pass (a network
// error, a timeout, HTTP 429 or 5xx, an empty page or one with no article)
// holds the item back: Feed.fetchURL leaves it out of the fetch whole, so
// the next cycle fetches it again as new. The budget bounds that: per feed
// and item GUID, at most holdMax holds, all within holdWindow of the first.
// After that the next fetch stores the fallback, the feed's own text, as a
// fetch with no budget always does: the holdMax+1st ask, and any ask
// holdWindow or more after the first hold, however few came before (a feed
// checked every few hours would otherwise open a new window at each fetch
// and hold a failing item forever). An entry stays, refusing, until the map
// fills and prune drops it. The budget lives in process memory only, so a
// restart forgets it and an item may be held up to holdMax more times; the
// CLI, MCP's drr_fetch, the reader's fetch button and previews run no budget
// and hold nothing.

const (
	// holdMax is how many times one item may be held within holdWindow.
	holdMax = 3
	// holdWindow is how long after its first hold an item may be held again.
	holdWindow = 6 * time.Hour
	// holdEntries bounds the budget's map: past it, with no spent entry to
	// prune, a new item is not held (its fallback is stored, as before).
	holdEntries = 10_000
)

// procHolds is drr serve's budget, which its scheduled loop hands its
// cycles (FetchCmd.holds).
var procHolds = newHoldBudget()

type holdKey struct {
	feed int
	guid uint32
}

type holdEntry struct {
	first time.Time
	n     int
}

// holdBudget counts the holds of each (feed, GUID); concurrent-safe, since a
// cycle's feed workers share it.
type holdBudget struct {
	mu  sync.Mutex
	now func() time.Time // the clock; a test sets its own
	m   map[holdKey]holdEntry
}

func newHoldBudget() *holdBudget {
	return &holdBudget{now: time.Now, m: map[holdKey]holdEntry{}}
}

// take counts one hold of the feed's item and reports whether it may be
// held: false once the item was held holdMax times or its first hold is
// holdWindow old, and for a new item when the map is full of live entries.
// A refused entry stays, so every later ask is refused too.
func (b *holdBudget) take(feed int, guid uint32) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.now()
	k := holdKey{feed, guid}
	e, ok := b.m[k]
	if !ok {
		if len(b.m) >= holdEntries {
			b.prune(now)
			if len(b.m) >= holdEntries {
				return false
			}
		}
		e = holdEntry{first: now}
	}
	if e.n >= holdMax || now.Sub(e.first) >= holdWindow {
		return false
	}
	e.n++
	b.m[k] = e
	return true
}

// prune drops the entries whose window has passed, which refuse every ask.
// take calls it only when the map is full; an item whose entry it dropped
// and whose page fails again starts a new window.
func (b *holdBudget) prune(now time.Time) {
	for k, e := range b.m {
		if now.Sub(e.first) >= holdWindow {
			delete(b.m, k)
		}
	}
}

// feedHolder is a feed's mod.Holder in a scheduled cycle: it holds an item
// while the budget allows.
type feedHolder struct {
	b    *holdBudget
	feed int
}

func (h feedHolder) Hold(i *mod.RawItem) bool { return h.b.take(h.feed, i.GUID) }

// withoutIndexes is s without the elements at the indexes skip names, in
// place.
func withoutIndexes(s []uint32, skip map[int]bool) []uint32 {
	out := s[:0]
	for k, h := range s {
		if !skip[k] {
			out = append(out, h)
		}
	}
	return out
}
