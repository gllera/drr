package main

import (
	"context"
	"maps"
	"slices"
)

// The facade contract (step-2 design §5.3): the methods the commands may call
// on a *DB beside the session basics in db.go.

// FetchedAt is settings.fetched_at as loaded: the last fetch phase's stamp.
func (db *DB) FetchedAt() int64 { return db.set.FetchedAt }

// Gen is settings.gen as loaded: the store's change counter (D26).
func (db *DB) Gen() int64 { return db.set.Gen }

// LastID is the highest article id ever allocated, -1 on an empty store
// (D42).
func (db *DB) LastID() int64 { return db.lastID }

// seenSnapshot is the dedup-pool view of the given feeds the fan-out reads:
// their seen rows, copied into a fresh pool inside this read transaction.
func (db *DB) seenSnapshot(ctx context.Context, ids []int) (*seenPool, error) {
	pool := newSeenPool()
	err := db.Tx().LoadSeen(ctx, ids, func(feedID int, h uint32, day int64) {
		pool.stamp(feedID, h, uint16(day))
	})
	if err != nil {
		return nil, err
	}
	return pool, nil
}

// urlTaken reports whether a feed other than self holds url now, or held it
// when this session loaded (D4/D53), and names the lowest such id. self is -1
// for a feed that is not in the store yet.
func (db *DB) urlTaken(url string, self int) (owner int, taken bool) {
	owner = -1
	for _, id := range slices.Sorted(maps.Keys(db.core.Feeds)) {
		if id != self && db.core.Feeds[id].URL == url {
			owner = id
			break
		}
	}
	if id, ok := db.urlAtLoad[url]; ok && id != self && (owner < 0 || id < owner) {
		owner = id
	}
	return owner, owner >= 0
}

// FeedByURL returns the feed that holds url now, or nil.
func (db *DB) FeedByURL(url string) *Feed {
	for _, id := range slices.Sorted(maps.Keys(db.core.Feeds)) {
		if ch := db.core.Feeds[id]; ch.URL == url {
			return ch
		}
	}
	return nil
}
