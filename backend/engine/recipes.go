package engine

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// Recipe is a named {ingest, pipe, secrets} bundle feeds reference by name
// (srr db.go Recipe, with its JSON tags: the overview and `store export`
// marshal it). An empty field inherits the default recipe's value for that
// axis.
type Recipe struct {
	Ingest string   `json:"ingest,omitempty"`
	Pipe   []string `json:"pipe,omitempty"`
	// Secrets grants drr.yaml secret scopes to this recipe's external
	// ingest/pipe commands (SEC5: no grant anywhere ⇒ no secrets).
	Secrets []string `json:"secrets,omitempty"`
}

// Recipes returns the stored recipes. The reserved `default` recipe is seeded
// in memory by the caller when absent; a fresh store stores none.
func (t *Tx) Recipes(ctx context.Context) (map[string]Recipe, error) {
	rows, err := t.tx.QueryContext(ctx, `SELECT name, coalesce(ingest,''), pipe, secrets FROM recipes`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]Recipe{}
	for rows.Next() {
		var (
			name, ingest  string
			pipe, secrets sql.NullString
		)
		if err := rows.Scan(&name, &ingest, &pipe, &secrets); err != nil {
			return nil, err
		}
		r := Recipe{Ingest: ingest}
		if r.Pipe, err = decodeList(pipe); err != nil {
			return nil, fmt.Errorf("recipe %s pipe: %w", name, err)
		}
		if r.Secrets, err = decodeList(secrets); err != nil {
			return nil, fmt.Errorf("recipe %s secrets: %w", name, err)
		}
		out[name] = r
	}
	return out, rows.Err()
}

// PutRecipe inserts or replaces a recipe. Recipes do not bump gen.
func (t *Tx) PutRecipe(ctx context.Context, name string, r Recipe) error {
	if err := t.mustWrite(); err != nil {
		return err
	}
	if name == "" {
		return errors.New("a recipe needs a name")
	}
	pipe, err := encodeList(r.Pipe)
	if err != nil {
		return err
	}
	secrets, err := encodeList(r.Secrets)
	if err != nil {
		return err
	}
	_, err = t.tx.ExecContext(ctx, `INSERT INTO recipes(name, ingest, pipe, secrets) VALUES (?, ?, ?, ?)
  ON CONFLICT(name) DO UPDATE SET ingest = excluded.ingest, pipe = excluded.pipe, secrets = excluded.secrets`,
		name, r.Ingest, pipe, secrets)
	return err
}

// DeleteRecipe deletes a recipe; deleting an absent one is a no-op.
func (t *Tx) DeleteRecipe(ctx context.Context, name string) error {
	if err := t.mustWrite(); err != nil {
		return err
	}
	_, err := t.tx.ExecContext(ctx, `DELETE FROM recipes WHERE name = ?`, name)
	return err
}

// SetDedupDays sets the store-wide dedup default (settings.dd); 0 deletes the
// row, which means DefaultDedupDays. A negative store default is invalid (a
// per-feed −1 is the off switch, the store default has none). No gen bump.
func (t *Tx) SetDedupDays(ctx context.Context, d int) error {
	if err := t.mustWrite(); err != nil {
		return err
	}
	if d < 0 {
		return fmt.Errorf("store dedup days %d: must be ≥ 0", d)
	}
	if d == 0 {
		_, err := t.tx.ExecContext(ctx, `DELETE FROM settings WHERE key = 'dd'`)
		return err
	}
	_, err := t.tx.ExecContext(ctx, `INSERT INTO settings(key, value) VALUES ('dd', ?)
  ON CONFLICT(key) DO UPDATE SET value = excluded.value`, d)
	return err
}
