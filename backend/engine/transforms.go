package engine

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
)

// Transform is one AI transform as stored: its name and its YAML spec text
// (D140). The engine holds the text verbatim; the caller parses and
// validates it (aitx.Parse) before a write.
type Transform struct {
	Name, Spec string
}

// Transforms returns every transform, by name.
func (t *Tx) Transforms(ctx context.Context) ([]Transform, error) {
	return queryAll(ctx, t.tx, func(rows *sql.Rows, r *Transform) error {
		return rows.Scan(&r.Name, &r.Spec)
	}, `SELECT name, spec FROM ai_transforms ORDER BY name`)
}

// PutTransform stores a transform's spec under name and reports whether the
// store changed (an identical spec is a no-op). It bumps no generation: a
// transform shows nothing in the reader until a fetch runs it.
func (t *Tx) PutTransform(ctx context.Context, name, spec string) (changed bool, err error) {
	if err := t.mustWrite(); err != nil {
		return false, err
	}
	if name == "" || spec == "" {
		return false, errors.New("a transform needs a name and a spec")
	}
	var cur string
	err = t.tx.QueryRowContext(ctx, `SELECT spec FROM ai_transforms WHERE name = ?`, name).Scan(&cur)
	switch {
	case err != nil && !errors.Is(err, sql.ErrNoRows):
		return false, err
	case err == nil && cur == spec:
		return false, nil
	}
	_, err = t.tx.ExecContext(ctx, `INSERT INTO ai_transforms(name, spec) VALUES (?, ?)
       ON CONFLICT(name) DO UPDATE SET spec = excluded.spec`, name, spec)
	return err == nil, err
}

// DeleteTransform removes a transform; an unknown name wraps fs.ErrNotExist.
func (t *Tx) DeleteTransform(ctx context.Context, name string) error {
	if err := t.mustWrite(); err != nil {
		return err
	}
	res, err := t.tx.ExecContext(ctx, `DELETE FROM ai_transforms WHERE name = ?`, name)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return fmt.Errorf("transform %q: %w", name, fs.ErrNotExist)
	}
	return nil
}
