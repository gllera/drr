package engine

import (
	"context"
	"database/sql"
)

// Instance is the database's random 128-bit identity (hex), set when it was
// created and drawn again for every backup's copy (BackupTo, D99): a
// restore (or a swapped data dir) is a new instance, which the reader adopts
// as a replacement (spec §4.4).
func (d *sqlDB) Instance(ctx context.Context) (string, error) {
	var s string
	err := d.Read(ctx, func(tx *sql.Tx) error {
		return tx.QueryRowContext(ctx, "SELECT value FROM settings WHERE key = 'instance'").Scan(&s)
	})
	return s, err
}
