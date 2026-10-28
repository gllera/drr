package engine

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"drr/internal/jsonx"
)

// Checkpoint is a named article id a recurring summary records as "covered up
// to here" (D94). ID runs from -1 ("nothing covered yet") to the store's
// LastID; At is the unix second it was set. Stored in settings under
// "checkpoint:<name>", so there is no schema change.
type Checkpoint struct {
	Name string
	ID   int64
	At   int64
}

const checkpointPrefix = "checkpoint:"

var checkpointNameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,31}$`)

// ValidCheckpointName reports whether name is a legal checkpoint name.
func ValidCheckpointName(name string) error {
	if !checkpointNameRE.MatchString(name) {
		return fmt.Errorf("checkpoint name %q: use 1-32 of a-z, 0-9, _ and -, starting with a letter or digit", name)
	}
	return nil
}

type checkpointValue struct {
	ID *int64 `json:"id"`
	At int64  `json:"at"`
}

func decodeCheckpoint(key string, v any) (Checkpoint, error) {
	var raw string
	switch x := v.(type) {
	case string:
		raw = x
	case []byte:
		raw = string(x)
	default:
		return Checkpoint{}, fmt.Errorf("settings %s: unexpected %T value", key, v)
	}
	var cv checkpointValue
	if err := jsonx.Unmarshal([]byte(raw), &cv); err != nil {
		return Checkpoint{}, fmt.Errorf("settings %s: %w", key, err)
	}
	if cv.ID == nil {
		return Checkpoint{}, fmt.Errorf("settings %s: no id", key)
	}
	return Checkpoint{Name: strings.TrimPrefix(key, checkpointPrefix), ID: *cv.ID, At: cv.At}, nil
}

// Checkpoints returns every checkpoint, sorted by name.
func (t *Tx) Checkpoints(ctx context.Context) ([]Checkpoint, error) {
	rows, err := t.tx.QueryContext(ctx,
		`SELECT key, value FROM settings WHERE key >= 'checkpoint:' AND key < 'checkpoint;' ORDER BY key`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Checkpoint
	for rows.Next() {
		var key string
		var v any
		if err := rows.Scan(&key, &v); err != nil {
			return nil, err
		}
		c, err := decodeCheckpoint(key, v)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// Checkpoint returns the checkpoint called name, if the store holds one. A
// malformed row is an error, as it is to Checkpoints.
func (t *Tx) Checkpoint(ctx context.Context, name string) (Checkpoint, bool, error) {
	key := checkpointPrefix + name
	v, ok, err := t.checkpointValue(ctx, key)
	if err != nil || !ok {
		return Checkpoint{}, false, err
	}
	c, err := decodeCheckpoint(key, v)
	if err != nil {
		return Checkpoint{}, false, err
	}
	return c, true, nil
}

// checkpointValue is the settings value stored under key, if any.
func (t *Tx) checkpointValue(ctx context.Context, key string) (any, bool, error) {
	var v any
	err := t.tx.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = ?`, key).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	return v, err == nil, err
}

// SetCheckpoint upserts the checkpoint name at article id, stamped at, and
// returns the previous value when there was one. id must be within -1..LastID
// (id 0 is valid, D5/D42). A refused set writes nothing. No gen bump: nothing
// in the reader shows a checkpoint and read state is untouched.
func (t *Tx) SetCheckpoint(ctx context.Context, name string, id, at int64) (prev Checkpoint, hadPrev bool, err error) {
	if err := t.mustWrite(); err != nil {
		return prev, false, err
	}
	if err := ValidCheckpointName(name); err != nil {
		return prev, false, err
	}
	if id < -1 {
		return prev, false, fmt.Errorf("id %d is below -1", id)
	}
	last, err := t.LastID(ctx)
	if err != nil {
		return prev, false, err
	}
	if id > last {
		return prev, false, fmt.Errorf("id %d is above the newest article id %d", id, last)
	}
	key := checkpointPrefix + name
	old, ok, err := t.checkpointValue(ctx, key)
	if err != nil {
		return prev, false, err
	}
	if ok {
		// A malformed row counts as no previous value, so a set repairs it.
		if p, derr := decodeCheckpoint(key, old); derr == nil {
			prev, hadPrev = p, true
		}
	}
	val, err := jsonx.Marshal(checkpointValue{ID: &id, At: at})
	if err != nil {
		return Checkpoint{}, false, err
	}
	_, err = t.tx.ExecContext(ctx, `INSERT INTO settings(key, value) VALUES (?, ?)
  ON CONFLICT(key) DO UPDATE SET value = excluded.value`, key, string(val))
	if err != nil {
		return Checkpoint{}, false, err
	}
	return prev, hadPrev, nil
}
