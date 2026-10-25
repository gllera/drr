package engine

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"

	"drr/internal/jsonx"
)

// A #digest feed's paid attempts at one edition day (D159): the
// settings row digest_attempts:<feed id>, holding {"day":"YYYY-MM-DD","n":N},
// so there is no schema change. Like a checkpoint it bumps neither gen nor
// rgen: the reader shows nothing of it.
const (
	digestAttemptsPrefix = "digest_attempts:"
	digestAttemptsGetSQL = `SELECT value FROM settings WHERE key = ?`
	digestAttemptsSetSQL = `INSERT INTO settings(key, value) VALUES (?, ?)
ON CONFLICT(key) DO UPDATE SET value = excluded.value`
	digestAttemptsClearSQL = `DELETE FROM settings WHERE key = ?`
	// lastIDFetchedBySQL is the newest article fetched at or before ?: a walk
	// down the rowid from the newest that stops at the first match. As
	// fetched_at is non-decreasing in id (D1), it passes only the articles
	// fetched after ?, a day's at most for a digest's seed.
	lastIDFetchedBySQL = `SELECT id FROM articles WHERE fetched_at <= ? ORDER BY id DESC LIMIT 1`
)

// DigestAttempts is a #digest feed's attempts row: N attempts at the edition
// of Day. The zero value is no row.
type DigestAttempts struct {
	Day string `json:"day"`
	N   int    `json:"n"`
}

func digestAttemptsKey(feed int) string { return digestAttemptsPrefix + strconv.Itoa(feed) }

// DigestAttempts returns feed's attempts row, the zero value when it has
// none. A malformed row reads as none: the next AddDigestAttempt rewrites it.
func (t *Tx) DigestAttempts(ctx context.Context, feed int) (DigestAttempts, error) {
	var v any
	switch err := t.tx.QueryRowContext(ctx, digestAttemptsGetSQL, digestAttemptsKey(feed)).Scan(&v); {
	case errors.Is(err, sql.ErrNoRows):
		return DigestAttempts{}, nil
	case err != nil:
		return DigestAttempts{}, err
	}
	var raw []byte
	switch x := v.(type) {
	case string:
		raw = []byte(x)
	case []byte:
		raw = x
	default:
		return DigestAttempts{}, nil
	}
	var a DigestAttempts
	if err := jsonx.Unmarshal(raw, &a); err != nil || a.Day == "" || a.N < 1 {
		return DigestAttempts{}, nil
	}
	return a, nil
}

// AddDigestAttempt counts one attempt of feed at the edition of day and
// returns the day's count: one more than the row's when the row is day's,
// else 1 (a new day starts again).
func (t *Tx) AddDigestAttempt(ctx context.Context, feed int, day string) (int, error) {
	if err := t.mustWrite(); err != nil {
		return 0, err
	}
	a, err := t.DigestAttempts(ctx, feed)
	if err != nil {
		return 0, err
	}
	if a.Day != day {
		a = DigestAttempts{Day: day}
	}
	a.N++
	val, err := jsonx.Marshal(a)
	if err != nil {
		return 0, err
	}
	if _, err := t.tx.ExecContext(ctx, digestAttemptsSetSQL, digestAttemptsKey(feed), string(val)); err != nil {
		return 0, err
	}
	return a.N, nil
}

// ClearDigestAttempts deletes feed's attempts row, if it has one.
func (t *Tx) ClearDigestAttempts(ctx context.Context, feed int) error {
	if err := t.mustWrite(); err != nil {
		return err
	}
	_, err := t.tx.ExecContext(ctx, digestAttemptsClearSQL, digestAttemptsKey(feed))
	return err
}

// LastIDFetchedBy is the newest article id, of any feed, fetched at or before
// at; ok is false when no article is that old. A #digest feed's first
// checkpoint is seeded with it (D159). A read.
func (t *Tx) LastIDFetchedBy(ctx context.Context, at int64) (id int64, ok bool, err error) {
	switch err := t.tx.QueryRowContext(ctx, lastIDFetchedBySQL, at).Scan(&id); {
	case errors.Is(err, sql.ErrNoRows):
		return 0, false, nil
	case err != nil:
		return 0, false, fmt.Errorf("last id fetched by %d: %w", at, err)
	}
	return id, true, nil
}
