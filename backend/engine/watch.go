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
	// UT is Unread by tier bucket (D189): their sum is Unread.
	UT Buckets
}

// WatchRules returns every rule, sorted by name (byte order).
func (t *Tx) WatchRules(ctx context.Context) ([]WatchRule, error) {
	return queryAll(ctx, t.tx, func(rows *sql.Rows, r *WatchRule) error {
		return rows.Scan(&r.Name, &r.Spec, &r.Since, &r.Total, &r.Unread, &r.UT[0], &r.UT[1], &r.UT[2], &r.UT[3], &r.UT[4])
	}, `SELECT name, spec, since, total, unread, ut0, ut1, ut2, ut3, ut4 FROM watch_rules ORDER BY name`)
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
		// Each hit with its article's tier, the bucket an unread one leaves
		// (D189): one articles primary-key probe per hit.
		type hit struct {
			read bool
			tier *int
		}
		hits, err := queryAll(ctx, t.tx, func(r *sql.Rows, h *hit) error { return r.Scan(&h.read, &h.tier) },
			`DELETE FROM watch_hits WHERE rule = ?
RETURNING read, (SELECT a.tier FROM articles a WHERE a.id = watch_hits.article_id)`, name)
		if err != nil {
			return false, err
		}
		var rd ruleDelta
		for _, h := range hits {
			rd.total--
			if !h.read {
				rd.addUnread(-1, h.tier)
			}
		}
		args := append([]any{spec, now, rd.total, rd.unread}, rd.ut.args()...)
		if _, err := t.tx.ExecContext(ctx, `UPDATE watch_rules SET spec = ?, since = ?,
       total = total + ?, unread = unread + ?, `+utMoves+` WHERE name = ?`, append(args, name)...); err != nil {
			return false, err
		}
	}
	if _, err := t.bump(ctx, "gen"); err != nil {
		return false, err
	}
	return true, nil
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
	n, err := t.execCount(ctx, `DELETE FROM watch_rules WHERE name = ?`, name)
	if err != nil {
		return err
	}
	if n == 0 {
		return fmt.Errorf("watch rule %q: %w", name, fs.ErrNotExist)
	}
	_, err = t.bump(ctx, "gen")
	return err
}

// matcherCache holds compiled rule specs, keyed by spec text, for the life of
// the Store. A spec that will not compile is not cached: it is warned about
// at every read of the rules that skips it (each insert, and each fetch
// cycle's snapshot, D77).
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
		slog.Warn("watch rule will not compile; it gets no hits",
			"rule", name, "spec", spec, "error", err)
		return nil
	}
	if c.m == nil {
		c.m = map[string]*mod.Match{}
	}
	c.m[spec] = m
	return m
}

// ruleMatcher is one compiled rule, with the name and spec it was read with.
type ruleMatcher struct {
	name, spec string
	m          *mod.Match
}

// matches reports whether the rule hits p's article: by p's pre-match when it
// holds a verdict of this rule under this same spec (D77), else by matching
// now. A rule added or edited since the pre-match is so matched live, and a
// verdict of a rule removed since is never asked for.
func (r ruleMatcher) matches(p *Prepared) bool {
	for _, w := range p.Watch {
		if w.Name == r.name && w.Spec == r.spec {
			return w.Hit
		}
	}
	return r.m.Match(p.Article.Title, p.Article.Content, p.Article.Lang)
}

// WatchMatch is one rule's verdict on one article, reached before the
// article's write session (D77): the rule's name and spec as the pre-match
// read them, and whether the article matched.
type WatchMatch struct {
	Name, Spec string
	Hit        bool
}

// Watchlist is the store's compilable watch rules as one transaction read
// them: what a fetch pre-matches each article against before its write
// session begins (D77), so the rules' regexps run with no lock held. Safe for
// concurrent use: its matchers are immutable.
type Watchlist struct {
	rules []ruleMatcher
}

// Watchlist reads and compiles the store's rules (watchMatchers), on a read
// or a write transaction.
func (t *Tx) Watchlist(ctx context.Context) (*Watchlist, error) {
	rules, err := t.watchMatchers(ctx)
	if err != nil {
		return nil, err
	}
	return &Watchlist{rules: rules}, nil
}

// Match evaluates every rule against one article's title, content and lang —
// the fields InsertArticles matches — and returns one verdict per rule, by
// name: a Prepared's Watch. A nil Watchlist, or one with no rules, returns
// nil: no pre-match, so the insert matches every live rule itself.
func (w *Watchlist) Match(title, content, lang string) []WatchMatch {
	if w == nil || len(w.rules) == 0 {
		return nil
	}
	out := make([]WatchMatch, len(w.rules))
	for i, r := range w.rules {
		out[i] = WatchMatch{Name: r.name, Spec: r.spec, Hit: r.m.Match(title, content, lang)}
	}
	return out
}

// watchMatchers compiles the store's rules, by name, skipping (and warning
// about) any that will not compile: one bad rule must not stop the other
// lanes, nor an insert (InsertArticles; srr's watchRules).
func (t *Tx) watchMatchers(ctx context.Context) ([]ruleMatcher, error) {
	type rule struct{ name, spec string }
	rules, err := queryAll(ctx, t.tx, func(r *sql.Rows, v *rule) error { return r.Scan(&v.name, &v.spec) },
		`SELECT name, spec FROM watch_rules ORDER BY name`)
	if err != nil {
		return nil, err
	}
	var out []ruleMatcher
	for _, v := range rules {
		if m := t.s.matchers.get(v.name, v.spec); m != nil {
			out = append(out, ruleMatcher{name: v.name, spec: v.spec, m: m})
		}
	}
	return out, nil
}
