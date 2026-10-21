package engine

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// FTS5 segment merging (D78). Every transaction that indexes a title flushes
// one new level-0 segment into articles_fts at its COMMIT, and FTS5's
// automerge (default 4) then merges segments inside that same COMMIT: with a
// contentless_delete index, deletions count as written leaves too, so a
// 5,000-row deletion session paid 140–290 ms of merging inside its COMMIT
// (D77's measurement; D78's probe: up to 320 ms in the cycle end's, with its
// expiry). drr turns automerge off and merges in
// budgeted rounds of their own after the cycle end (and after a feed
// deletion), each round one short write transaction (Store.MergeFTS).
//
// The two values live in articles_fts_config, which FTS5 persists and every
// connection reloads when the structure record's cookie moves (fts5.html,
// "Configuration Options"): they are a property of the store, not of a
// process, so they are written when the store is created (the baseline,
// createSchema) and put back only by a Migrate-mode Open that finds them
// different (ensureFTSConfig, D100).

const (
	// ftsAutomerge turns FTS5's automatic merging off (fts5.html, "The
	// 'automerge' Configuration Option": 0 disables it).
	ftsAutomerge = 0
	// ftsCrisismerge is the level size at which FTS5 still merges inside
	// the COMMIT that flushed the segment ("The 'crisismerge' Configuration
	// Option"; default 16), which automerge=0 does not switch off. It is the
	// index's growth bound when the merge rounds do not run (a store busy at
	// every cycle end, a long run of failed cycle ends): no level holds more
	// than ftsCrisismerge-1 segments. Measured on the production snapshot
	// (D78's probe): above the segments a production cycle adds (at most
	// about 30 sessions with new titles, beside the three or fewer the
	// rounds leave), so a cycle's own sessions rarely pay a crisis merge, and
	// one that does merges small level-0 segments in a few milliseconds.
	// 64 bounded level 0 at 63 segments, where the probe's searches ran up
	// to 19 % slower than before D78; at 31, up to 7 %. The perf stores'
	// build writes this value (its fresh store's baseline runs
	// ensureFTSConfig) and merges under it: changing it changes
	// internal/perfdb's output and needs a perfdb.GeneratorVersion bump.
	ftsCrisismerge = 32
)

// ensureFTSConfig brings articles_fts's automerge and crisismerge to the
// constants inside tx, writing a value only when the stored one differs: a
// config write moves the structure record's cookie, which makes every other
// connection reload the config, so a redundant one is not free. FTS5 stores
// a set value as a row of articles_fts_config; an absent row is FTS5's
// default (4 and 16), never one of drr's values.
func ensureFTSConfig(ctx context.Context, tx *sql.Tx) error {
	for _, c := range []struct {
		key  string
		want int64
	}{{"automerge", ftsAutomerge}, {"crisismerge", ftsCrisismerge}} {
		var v sql.NullInt64
		err := tx.QueryRowContext(ctx, `SELECT v FROM articles_fts_config WHERE k = ?`, c.key).Scan(&v)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("read articles_fts %s: %w", c.key, err)
		}
		if err == nil && v.Valid && v.Int64 == c.want {
			continue
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO articles_fts(articles_fts, rank) VALUES(?, ?)`, c.key, c.want); err != nil {
			return fmt.Errorf("set articles_fts %s: %w", c.key, err)
		}
	}
	return nil
}

// ftsMergeSQL is FTS5's 'merge' command (fts5.html, "The 'merge'
// Command"). With a positive N it writes roughly N leaf pages of merged
// output and then stops, and it only merges a level that holds usermerge (4)
// segments or more, one whose merge an earlier round started, or (on a
// contentless_delete index) one whose tombstones reach deletemerge (10 %) of
// its entries. Never 'optimize': that rewrites the whole index in one
// transaction.
const ftsMergeSQL = `INSERT INTO articles_fts(articles_fts, rank) VALUES('merge', ?)`

// MergeFTS runs one round of FTS5 segment merging (D78): one BEGIN IMMEDIATE
// transaction that writes about pages leaf pages of merged index, so the
// write lock is held for one budgeted slice. more reports whether the round
// did any work.
//
// The contract, as fts5.html states it for the 'merge' command and as
// sqlite 3.53's fts5_index.c (sqlite3Fts5IndexMerge) implements it: a round
// that finds no level eligible writes nothing at all — not even the structure
// record — so total_changes() moves by exactly one, the command's own row;
// a round that merges writes leaf pages and the structure record, two or more.
// Which level a round picks is a function of the structure record and the
// config alone, so a round that did no work means the next would do none
// (until a write adds segments or tombstones): more = false is exact. more =
// true says the round worked; the next round may still find nothing, which
// costs one transaction that writes nothing. Verified against this driver by
// TestMergeFTSReportsNoMoreWorkOnOneSegment and
// TestMergeFTSMergesALevelThenReportsNoMore.
func (s *Store) MergeFTS(ctx context.Context, pages int) (more bool, err error) {
	if pages <= 0 {
		return false, fmt.Errorf("MergeFTS: pages must be positive, got %d", pages)
	}
	err = s.Write(ctx, func(tx *Tx) error {
		var before, after int64
		if err := tx.tx.QueryRowContext(ctx, `SELECT total_changes()`).Scan(&before); err != nil {
			return err
		}
		if _, err := tx.tx.ExecContext(ctx, ftsMergeSQL, pages); err != nil {
			return fmt.Errorf("fts merge: %w", err)
		}
		if err := tx.tx.QueryRowContext(ctx, `SELECT total_changes()`).Scan(&after); err != nil {
			return err
		}
		more = after-before >= 2
		return nil
	})
	if err != nil {
		return false, err
	}
	return more, nil
}
