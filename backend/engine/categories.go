package engine

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strings"
)

// The category tree (D136): operator-defined branches in the
// categories table, whose sentinel row id -1 is the root and the home of the
// Uncategorized counters. The engine checks structure only (a live parent,
// sibling-name uniqueness, the branch cap); name and description rules belong
// to main's validateCategory.
const (
	// NoCategory is the sentinel id: Uncategorized, and the "no hit" value.
	NoCategory int64 = -1
	// TopLevel is the parent of a branch with no parent.
	TopLevel int64 = -1
	// MaxCategories caps the live branches, the sentinel excluded.
	MaxCategories = 200
)

// Category is one live branch with its counters. Pos is its 0-based place
// among its live siblings (D136), the value CategoryPatch.Pos
// takes: the stored column may hold gaps a deletion left, never what a
// reader sees.
type Category struct {
	ID, Parent        int64
	Name, Description string
	Pos               int
	Total, Unread     int64
}

// NewCategory is a branch to add, appended after its siblings.
type NewCategory struct {
	Parent            int64
	Name, Description string
}

// CategoryPatch names the fields to change; nil leaves one alone. Pos is a
// 0-based place among the branch's live siblings (UpdateCategory).
type CategoryPatch struct {
	Name, Description *string
	Pos               *int
}

// Categories returns the live branches depth first: siblings by pos, then id,
// each with its place among them as Pos.
func (t *Tx) Categories(ctx context.Context) ([]Category, error) {
	rows, err := t.tx.QueryContext(ctx, `SELECT id, parent, name, description, pos, total, unread
FROM categories WHERE gone = 0 AND id >= 0 ORDER BY pos, id`)
	if err != nil {
		return nil, fmt.Errorf("categories: %w", err)
	}
	defer rows.Close()
	kids := map[int64][]Category{}
	for rows.Next() {
		var c Category
		if err := rows.Scan(&c.ID, &c.Parent, &c.Name, &c.Description, &c.Pos, &c.Total, &c.Unread); err != nil {
			return nil, fmt.Errorf("categories: %w", err)
		}
		kids[c.Parent] = append(kids[c.Parent], c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("categories: %w", err)
	}
	var out []Category
	var walk func(parent int64)
	walk = func(parent int64) {
		for i, c := range kids[parent] {
			c.Pos = i
			out = append(out, c)
			walk(c.ID)
		}
	}
	walk(TopLevel)
	return out, nil
}

// Uncategorized returns the sentinel row's counters.
func (t *Tx) Uncategorized(ctx context.Context) (total, unread int64, err error) {
	err = t.tx.QueryRowContext(ctx, `SELECT total, unread FROM categories WHERE id = ?`, NoCategory).Scan(&total, &unread)
	if err != nil {
		err = fmt.Errorf("uncategorized: %w", err)
	}
	return total, unread, err
}

// CategoryTreeVersion is the settings row ctv.
func (t *Tx) CategoryTreeVersion(ctx context.Context) (int64, error) {
	var v int64
	if err := t.tx.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = 'ctv'`).Scan(&v); err != nil {
		return 0, fmt.Errorf("category tree version: %w", err)
	}
	return v, nil
}

// siblingClash names the live sibling already called name under parent
// (case-insensitively), ignoring the row except.
func (t *Tx) siblingClash(ctx context.Context, parent int64, name string, except int64) error {
	var existing string
	err := t.tx.QueryRowContext(ctx, `SELECT name FROM categories
WHERE parent = ? AND name = ? COLLATE NOCASE AND gone = 0 AND id <> ?`, parent, name, except).Scan(&existing)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("category sibling check: %w", err)
	}
	return fmt.Errorf("category %q: a sibling %q already exists under this parent", name, existing)
}

// AddCategory appends a branch after its siblings and returns its id.
func (t *Tx) AddCategory(ctx context.Context, c NewCategory) (int64, error) {
	if err := t.mustWrite(); err != nil {
		return 0, err
	}
	if c.Parent != TopLevel {
		var gone int
		err := t.tx.QueryRowContext(ctx, `SELECT gone FROM categories WHERE id = ? AND id >= 0`, c.Parent).Scan(&gone)
		if errors.Is(err, sql.ErrNoRows) || (err == nil && gone != 0) {
			return 0, fmt.Errorf("category parent %d: %w", c.Parent, fs.ErrNotExist)
		}
		if err != nil {
			return 0, fmt.Errorf("category parent: %w", err)
		}
	}
	var n int
	if err := t.tx.QueryRowContext(ctx, `SELECT count(*) FROM categories WHERE gone = 0 AND id >= 0`).Scan(&n); err != nil {
		return 0, fmt.Errorf("count categories: %w", err)
	}
	if n >= MaxCategories {
		return 0, fmt.Errorf("at most %d categories", MaxCategories)
	}
	if err := t.siblingClash(ctx, c.Parent, c.Name, NoCategory-1); err != nil {
		return 0, err
	}
	id, err := t.nextID(ctx, "categories")
	if err != nil {
		return 0, err
	}
	var pos int
	if err := t.tx.QueryRowContext(ctx, `SELECT coalesce(max(pos), -1) + 1 FROM categories WHERE parent = ? AND gone = 0 AND id >= 0`, c.Parent).Scan(&pos); err != nil {
		return 0, fmt.Errorf("category position: %w", err)
	}
	if _, err := t.tx.ExecContext(ctx, `INSERT INTO categories(id, parent, name, description, pos) VALUES (?, ?, ?, ?, ?)`,
		id, c.Parent, c.Name, c.Description, pos); err != nil {
		if strings.Contains(err.Error(), "categories.parent") || strings.Contains(err.Error(), "UNIQUE") {
			return 0, fmt.Errorf("category %q: a sibling of that name already exists under this parent", c.Name)
		}
		return 0, fmt.Errorf("insert category: %w", err)
	}
	if _, err := t.bump(ctx, "ctv"); err != nil {
		return 0, err
	}
	if _, err := t.bump(ctx, "gen"); err != nil {
		return 0, err
	}
	return id, nil
}

// UpdateCategory applies p to a live branch. A name or description change
// moves ctv and gen. Pos is the branch's 0-based place among its live
// siblings (D136, ruling R29), clamped to them: the branch moves
// there and the siblings' pos are renumbered 0..n-1 in the new order, in this
// transaction, so no two share a place; a reorder moves gen alone (the model
// sees no order). A patch that changes nothing, a branch set to the place it
// holds included, moves neither. An unknown or gone id wraps fs.ErrNotExist.
func (t *Tx) UpdateCategory(ctx context.Context, id int64, p CategoryPatch) (changed bool, err error) {
	if err := t.mustWrite(); err != nil {
		return false, err
	}
	var parent int64
	var name, desc string
	err = t.tx.QueryRowContext(ctx, `SELECT parent, name, description FROM categories WHERE id = ? AND id >= 0 AND gone = 0`, id).
		Scan(&parent, &name, &desc)
	if errors.Is(err, sql.ErrNoRows) {
		return false, fmt.Errorf("category %d: %w", id, fs.ErrNotExist)
	}
	if err != nil {
		return false, fmt.Errorf("category %d: %w", id, err)
	}
	meta := false
	if p.Name != nil && *p.Name != name {
		if err := t.siblingClash(ctx, parent, *p.Name, id); err != nil {
			return false, err
		}
		name, meta = *p.Name, true
	}
	if p.Description != nil && *p.Description != desc {
		desc, meta = *p.Description, true
	}
	if meta {
		if _, err := t.tx.ExecContext(ctx, `UPDATE categories SET name = ?, description = ? WHERE id = ?`, name, desc, id); err != nil {
			return false, fmt.Errorf("update category %d: %w", id, err)
		}
	}
	moved := false
	if p.Pos != nil {
		if moved, err = t.placeCategory(ctx, id, parent, *p.Pos); err != nil {
			return false, err
		}
	}
	if !meta && !moved {
		return false, nil
	}
	if meta {
		if _, err := t.bump(ctx, "ctv"); err != nil {
			return false, err
		}
	}
	if _, err := t.bump(ctx, "gen"); err != nil {
		return false, err
	}
	return true, nil
}

// placeCategory moves branch id to place among parent's live branches
// (clamped to [0, n-1]) and renumbers them 0..n-1 in that order, the others
// keeping the order the tree shows (pos, then id), so a store whose siblings
// share a pos is normalised too. It writes only the rows whose pos changes
// and reports whether any did.
func (t *Tx) placeCategory(ctx context.Context, id, parent int64, place int) (bool, error) {
	type sib struct {
		id  int64
		pos int
	}
	sibs, err := queryAll(ctx, t.tx, func(r *sql.Rows, s *sib) error { return r.Scan(&s.id, &s.pos) },
		`SELECT id, pos FROM categories WHERE parent = ? AND gone = 0 AND id >= 0 ORDER BY pos, id`, parent)
	if err != nil {
		return false, fmt.Errorf("category %d siblings: %w", id, err)
	}
	i := slices.IndexFunc(sibs, func(s sib) bool { return s.id == id })
	if i < 0 {
		return false, fmt.Errorf("category %d: %w", id, fs.ErrNotExist)
	}
	me := sibs[i]
	sibs = slices.Delete(sibs, i, i+1)
	sibs = slices.Insert(sibs, min(max(place, 0), len(sibs)), me)
	moved := false
	for k, s := range sibs {
		if s.pos == k {
			continue
		}
		if _, err := t.tx.ExecContext(ctx, `UPDATE categories SET pos = ? WHERE id = ?`, k, s.id); err != nil {
			return false, fmt.Errorf("category %d: position: %w", s.id, err)
		}
		moved = true
	}
	return moved, nil
}

// CategoryPaths maps each branch id to its a/b/c path.
func CategoryPaths(cats []Category) map[int64]string {
	by := make(map[int64]Category, len(cats))
	for _, c := range cats {
		by[c.ID] = c
	}
	out := make(map[int64]string, len(cats))
	var path func(id int64) string
	path = func(id int64) string {
		if p, ok := out[id]; ok {
			return p
		}
		c := by[id]
		p := c.Name
		if pp, ok := by[c.Parent]; ok {
			p = path(pp.ID) + "/" + c.Name
		}
		out[id] = p
		return p
	}
	for _, c := range cats {
		path(c.ID)
	}
	return out
}

// CategoryAncestors maps each branch id to itself and its live ancestors,
// the branch first and the top-level ancestor last.
func CategoryAncestors(cats []Category) map[int64][]int64 {
	by := make(map[int64]Category, len(cats))
	for _, c := range cats {
		by[c.ID] = c
	}
	out := make(map[int64][]int64, len(cats))
	for _, c := range cats {
		chain := []int64{c.ID}
		for p, ok := by[c.Parent]; ok; p, ok = by[p.Parent] {
			chain = append(chain, p.ID)
		}
		out[c.ID] = chain
	}
	return out
}

// The branch deletion's statements (D136), constants so the plan
// gate checks the production text. Each takes the subtree as one JSON array.
const (
	// categorySubtreeSQL is a branch and everything below it, gone rows
	// included (an earlier deletion of a descendant may have been
	// interrupted): a recursive walk over parent. categories holds at most
	// MaxCategories live rows and the gone ones of unfinished deletions, so
	// each step's scan of it is small. UNION, not UNION ALL, so a cycle could
	// not make it loop.
	categorySubtreeSQL = `WITH RECURSIVE sub(id) AS (
  SELECT ?1 UNION SELECT c.id FROM categories c JOIN sub ON c.parent = sub.id)
SELECT id FROM sub`
	categoryGoneSQL = `UPDATE categories SET gone = 1 WHERE id IN (SELECT value FROM json_each(?)) AND gone = 0`
	// catBatchSQL deletes up to ?2 hits of the subtree, walking category_lane
	// branch by branch, and returns each with its article and read flag for
	// the counters (backend/CLAUDE.md's counter rule) and the orphans.
	catBatchSQL = `DELETE FROM category_hits WHERE (article_id, category) IN
  (SELECT article_id, category FROM category_hits INDEXED BY category_lane
   WHERE category IN (SELECT value FROM json_each(?1)) LIMIT ?2)
RETURNING article_id, category, read`
	// catOrphansSQL gives each named article that holds no hit any more the
	// sentinel's, carrying its read flag; an article that is gone gets none.
	catOrphansSQL = `INSERT INTO category_hits(article_id, category, read)
SELECT a.id, -1, a.read FROM articles a WHERE a.id IN (SELECT value FROM json_each(?))
  AND NOT EXISTS (SELECT 1 FROM category_hits h WHERE h.article_id = a.id)
RETURNING read`
	catHitsLeftSQL      = `SELECT 1 FROM category_hits INDEXED BY category_lane WHERE category IN (SELECT value FROM json_each(?)) LIMIT 1`
	deleteCategoriesSQL = `DELETE FROM categories WHERE id IN (SELECT value FROM json_each(?))`
)

// CategoryBatch is what one DeleteCategoryBatch removed: its hit count, and
// Done when the subtree's rows went with the last of them.
type CategoryBatch struct {
	Hits int
	Done bool
}

// DeleteCategoryBatch is one batch of a branch's deletion (the categories
// design §5.3, D136), budgeted like DeleteFeedBatch (D77) so that
// a branch of 300,000 hits never holds the write lock for seconds. The first
// batch marks the branch and its subtree gone, which takes them out of the
// tree (Categories, the state, the lanes' exists, the marks' counts and every
// later verdict) and moves ctv and gen; a later batch finds the root gone
// and goes on, so an interrupted deletion is finished by deleting it again.
// Each batch deletes up to budget of the subtree's hits, its branches'
// counters moving from the DELETE's RETURNING; an article whose last hit was
// among them gets the sentinel's, "No category", in the same transaction,
// so a sorted article is never in no lane. Its sorts row stays: ctv moved,
// so inside the window it is a candidate again. When the subtree then holds
// no hit its rows go and the batch is Done; the probe runs after the delete,
// in the transaction that deletes the rows. A batch that removed a hit moves
// gen and cgen: the removed hits are at or below category_hits' top, and
// c:none gains members below it. An unknown id wraps fs.ErrNotExist; the
// sentinel is no branch, and a budget below 1 is refused (LIMIT 0 would never
// finish, and SQLite reads a negative LIMIT as none).
func (t *Tx) DeleteCategoryBatch(ctx context.Context, id int64, budget int) (CategoryBatch, error) {
	var b CategoryBatch
	if err := t.mustWrite(); err != nil {
		return b, err
	}
	if id == NoCategory {
		return b, errors.New("category -1 is No category, not a branch: it cannot be deleted")
	}
	if budget < 1 {
		return b, fmt.Errorf("category deletion batch of %d hits: the budget must be at least 1", budget)
	}
	var gone int
	err := t.tx.QueryRowContext(ctx, `SELECT gone FROM categories WHERE id = ? AND id >= 0`, id).Scan(&gone)
	if errors.Is(err, sql.ErrNoRows) {
		return b, fmt.Errorf("category %d: %w", id, fs.ErrNotExist)
	}
	if err != nil {
		return b, fmt.Errorf("category %d: %w", id, err)
	}
	ids, err := queryAll(ctx, t.tx, func(r *sql.Rows, v *int64) error { return r.Scan(v) }, categorySubtreeSQL, id)
	if err != nil {
		return b, fmt.Errorf("category %d subtree: %w", id, err)
	}
	sub := jsonInts(ids)
	if gone == 0 {
		if _, err := t.tx.ExecContext(ctx, categoryGoneSQL, sub); err != nil {
			return b, fmt.Errorf("category %d: mark gone: %w", id, err)
		}
		if _, err := t.bump(ctx, "ctv"); err != nil {
			return b, err
		}
		if _, err := t.bump(ctx, "gen"); err != nil {
			return b, err
		}
	}
	type removed struct {
		article, category int64
		read              bool
	}
	hits, err := queryAll(ctx, t.tx, func(r *sql.Rows, h *removed) error { return r.Scan(&h.article, &h.category, &h.read) },
		catBatchSQL, sub, budget)
	if err != nil {
		return b, fmt.Errorf("category %d: delete hits: %w", id, err)
	}
	b.Hits = len(hits)
	d := newDeltas()
	arts := make([]int64, 0, len(hits))
	for _, h := range hits {
		cd := d.cat(h.category)
		cd.total--
		if !h.read {
			cd.unread--
		}
		arts = append(arts, h.article)
	}
	if len(hits) > 0 {
		orphans, err := queryAll(ctx, t.tx, func(r *sql.Rows, read *bool) error { return r.Scan(read) }, catOrphansSQL, jsonInts(arts))
		if err != nil {
			return b, fmt.Errorf("category %d: orphans to No category: %w", id, err)
		}
		cd := d.cat(NoCategory)
		for _, read := range orphans {
			cd.total++
			if !read {
				cd.unread++
			}
		}
	}
	if err := d.apply(ctx, t.tx); err != nil {
		return b, err
	}
	var one int
	switch err := t.tx.QueryRowContext(ctx, catHitsLeftSQL, sub).Scan(&one); {
	case errors.Is(err, sql.ErrNoRows):
		b.Done = true
	case err != nil:
		return b, fmt.Errorf("category %d: hits left: %w", id, err)
	}
	if b.Done {
		if _, err := t.tx.ExecContext(ctx, deleteCategoriesSQL, sub); err != nil {
			return b, fmt.Errorf("category %d: delete rows: %w", id, err)
		}
	}
	if err := t.bumpHitChange(ctx, b.Hits > 0, b.Hits > 0); err != nil {
		return b, err
	}
	return b, nil
}
