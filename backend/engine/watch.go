package engine

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"sync"

	"drr/mod"
)

// WatchRule is one keyword-watchlist rule: its spec, the unix time it was set
// (apply-forward: hits exist only for articles inserted since) and its hit
// counters.
type WatchRule struct {
	Name, Spec           string
	Since, Total, Unread int64
}

// WatchRules returns every rule, by name.
func (t *Tx) WatchRules(ctx context.Context) ([]WatchRule, error) {
	rows, err := t.tx.QueryContext(ctx, `SELECT name, spec, since, total, unread FROM watch_rules ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []WatchRule
	for rows.Next() {
		var r WatchRule
		if err := rows.Scan(&r.Name, &r.Spec, &r.Since, &r.Total, &r.Unread); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// SetWatchRule sets a rule's spec with spec §3.4's apply-forward semantics:
// an unchanged spec is a no-op (changed = false: no hit deletion, no since
// change, no gen); a new rule is inserted with since = now; a changed spec
// deletes the rule's hits, subtracts them from its counters (leaving both 0)
// and sets since = now. Both bump gen. Nothing backfills. The caller validates
// the spec (`watch set`, `store import`); one that will not compile is warned
// and skipped at insert time.
func (t *Tx) SetWatchRule(ctx context.Context, name, spec string, now int64) (changed bool, err error) {
	if err := t.mustWrite(); err != nil {
		return false, err
	}
	if name == "" || spec == "" {
		return false, errors.New("a watch rule needs a name and a spec")
	}
	var cur string
	err = t.tx.QueryRowContext(ctx, `SELECT spec FROM watch_rules WHERE name = ?`, name).Scan(&cur)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		if _, err := t.tx.ExecContext(ctx, `INSERT INTO watch_rules(name, spec, since) VALUES (?, ?, ?)`, name, spec, now); err != nil {
			return false, err
		}
	case err != nil:
		return false, err
	case cur == spec:
		return false, nil
	default:
		rows, err := t.tx.QueryContext(ctx, `DELETE FROM watch_hits WHERE rule = ? RETURNING read`, name)
		if err != nil {
			return false, err
		}
		var deleted, deletedUnread int64
		for rows.Next() {
			var read int
			if err := rows.Scan(&read); err != nil {
				rows.Close()
				return false, err
			}
			deleted++
			if read == 0 {
				deletedUnread++
			}
		}
		if err := rows.Close(); err != nil {
			return false, err
		}
		if err := rows.Err(); err != nil {
			return false, err
		}
		if _, err := t.tx.ExecContext(ctx, `UPDATE watch_rules SET spec = ?, since = ?,
       total = total - ?, unread = unread - ? WHERE name = ?`, spec, now, deleted, deletedUnread, name); err != nil {
			return false, err
		}
	}
	if _, err := t.bump(ctx, "gen"); err != nil {
		return false, err
	}
	return true, nil
}

// PutWatchRule upserts a rule's spec and since as given, never touching its
// hits or counters, and bumps gen. The importer's call: it sets since from
// srr's floor, before (and, when since is only known then, again after) the
// articles.
func (t *Tx) PutWatchRule(ctx context.Context, name, spec string, since int64) error {
	if err := t.mustWrite(); err != nil {
		return err
	}
	if name == "" || spec == "" {
		return errors.New("a watch rule needs a name and a spec")
	}
	if _, err := t.tx.ExecContext(ctx, `INSERT INTO watch_rules(name, spec, since) VALUES (?, ?, ?)
  ON CONFLICT(name) DO UPDATE SET spec = excluded.spec, since = excluded.since`, name, spec, since); err != nil {
		return err
	}
	_, err := t.bump(ctx, "gen")
	return err
}

// DeleteWatchRule deletes a rule and its hits, and bumps gen; an unknown rule
// wraps fs.ErrNotExist.
func (t *Tx) DeleteWatchRule(ctx context.Context, name string) error {
	if err := t.mustWrite(); err != nil {
		return err
	}
	if _, err := t.tx.ExecContext(ctx, `DELETE FROM watch_hits WHERE rule = ?`, name); err != nil {
		return err
	}
	res, err := t.tx.ExecContext(ctx, `DELETE FROM watch_rules WHERE name = ?`, name)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return fmt.Errorf("watch rule %q: %w", name, fs.ErrNotExist)
	}
	_, err = t.bump(ctx, "gen")
	return err
}

// matcherCache holds compiled rule specs, keyed by spec text, for the life of
// the Store. A spec that will not compile is not cached: it is warned about
// at every insert that skips it.
type matcherCache struct {
	mu sync.Mutex
	m  map[string]*mod.Match
}

func (c *matcherCache) get(name, spec string) *mod.Match {
	c.mu.Lock()
	defer c.mu.Unlock()
	if m, ok := c.m[spec]; ok {
		return m
	}
	m, err := mod.ParseMatch(spec)
	if err != nil {
		slog.Warn("watch rule will not compile; it gets no hits from this insert",
			"rule", name, "spec", spec, "error", err)
		return nil
	}
	if c.m == nil {
		c.m = map[string]*mod.Match{}
	}
	c.m[spec] = m
	return m
}

// ruleMatcher is one compiled rule.
type ruleMatcher struct {
	name string
	m    *mod.Match
}

// watchMatchers compiles the store's rules, by name, skipping (and warning
// about) any that will not compile: one bad rule must not stop the other
// lanes, nor a write phase (srr's watchRules).
func (t *Tx) watchMatchers(ctx context.Context) ([]ruleMatcher, error) {
	rows, err := t.tx.QueryContext(ctx, `SELECT name, spec FROM watch_rules ORDER BY name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ruleMatcher
	for rows.Next() {
		var name, spec string
		if err := rows.Scan(&name, &spec); err != nil {
			return nil, err
		}
		if m := t.s.matchers.get(name, spec); m != nil {
			out = append(out, ruleMatcher{name: name, m: m})
		}
	}
	return out, rows.Err()
}
