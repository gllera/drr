package engine

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
)

// SweepAssets is spec §3.3 step 5, in its own write transaction: every
// asset_refs row at n = 0 has its file unlinked (a missing file is fine) and
// the row deleted. A row whose key is not a valid asset key is kept, with a
// warning, and nothing is unlinked for it; a row whose unlink fails is kept
// for the next sweep, and the failures are returned after the successful
// deletions commit. A crash between the commit that reached n = 0 and the
// unlink leaves the row, so the next sweep retries it.
func (s *Store) SweepAssets(ctx context.Context) (removed int, err error) {
	var failed []error
	err = s.Write(ctx, func(tx *Tx) error {
		removed, failed = 0, nil
		rows, err := tx.tx.QueryContext(ctx, `SELECT key FROM asset_refs WHERE n = 0 ORDER BY key`)
		if err != nil {
			return err
		}
		var keys []string
		for rows.Next() {
			var k string
			if err := rows.Scan(&k); err != nil {
				rows.Close()
				return err
			}
			keys = append(keys, k)
		}
		if err := rows.Close(); err != nil {
			return err
		}
		if err := rows.Err(); err != nil {
			return err
		}
		for _, key := range keys {
			p, err := assetPath(s.dir, key)
			if err != nil {
				slog.Warn("asset_refs row is not an asset key; kept, nothing unlinked", "key", key)
				continue
			}
			if err := s.fs.Remove(p); err != nil {
				failed = append(failed, fmt.Errorf("unlink %s: %w", key, err))
				continue
			}
			if _, err := tx.tx.ExecContext(ctx, `DELETE FROM asset_refs WHERE key = ? AND n = 0`, key); err != nil {
				return err
			}
			removed++
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return removed, errors.Join(failed...)
}

// SetAssetSize records a healed asset's new size (`drr asset heal`, §4.2): it
// updates asset_refs.size, applies the delta to the owner's ab when the key
// is referenced (n > 0), and bumps gen (D43: ab is in /api/state and nothing
// else moves). A key with no row is found = false and changes nothing.
func (t *Tx) SetAssetSize(ctx context.Context, key string, size int64) (found bool, err error) {
	if err := t.mustWrite(); err != nil {
		return false, err
	}
	if !AssetKeyRe.MatchString(key) {
		return false, fmt.Errorf("invalid asset key %q", key)
	}
	var (
		n, old int64
		owner  sql.NullInt64
	)
	err = t.tx.QueryRowContext(ctx, `SELECT n, owner_feed, size FROM asset_refs WHERE key = ?`, key).Scan(&n, &owner, &old)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if _, err := t.tx.ExecContext(ctx, `UPDATE asset_refs SET size = ? WHERE key = ?`, size, key); err != nil {
		return false, err
	}
	if n > 0 && owner.Valid && size != old {
		if _, err := t.tx.ExecContext(ctx, `UPDATE feeds SET ab = ab + ? WHERE id = ?`, size-old, owner.Int64); err != nil {
			return false, err
		}
	}
	if _, err := t.bump(ctx, "gen"); err != nil {
		return false, err
	}
	return true, nil
}
