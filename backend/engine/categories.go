package engine

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strconv"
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
	// MaxCategorySources caps the tags and feeds one branch claims
	// (D137).
	MaxCategorySources = 32
	// MaxTreeSources caps the tags and feeds the tree itself claims, the
	// sentinel row's sources: where a large set of feeds opts in
	// (D138).
	MaxTreeSources = 256
)

// SourceError is a refusal of a holder's sources, a branch's or the tree's: a
// tag or feed another holder claims, more than the holder's cap
// (MaxCategorySources, MaxTreeSources), or a feed that does not exist (D137,
// D138). The caller's mistake, apart from a store failure.
type SourceError struct{ msg string }

func (e *SourceError) Error() string { return e.msg }

func sourceErrorf(format string, a ...any) error { return &SourceError{fmt.Sprintf(format, a...)} }

// Category is one live branch with its counters. Pos is its 0-based place
// among its live siblings in the alphabetical order Categories computes
// (D139): reported, never set.
type Category struct {
	ID, Parent        int64
	Name, Description string
	Pos               int
	Total, Unread     int64
	// UT is Unread by tier bucket (D189): their sum is Unread.
	UT Buckets
	// Tags and Feeds are the sources the branch claims (D137), each
	// ascending and never nil.
	Tags  []string
	Feeds []int64
	// Closed: the branch's subtree is offered only to sorting calls of
	// its own sources' articles, its own or a descendant's (D141).
	// The tree, the sentinel, is never closed.
	Closed bool
	// Tier is the relevance tier its articles get from the sorter
	// (D189); nil: none of its own, a descendant inherits the
	// nearest ancestor's (EffectiveTier).
	Tier *int
}

// NewCategory is a branch to add; its place is where its name sorts.
type NewCategory struct {
	Parent            int64
	Name, Description string
	// Tags and Feeds are the sources the branch claims (D137).
	Tags  []string
	Feeds []int64
	// Closed adds the branch closed (D141).
	Closed bool
	// Tier adds the branch with a tier (D189); nil: none.
	Tier *int
}

// CategoryPatch names the fields to change; nil leaves one alone. Tags and
// Feeds replace the branch's sources of that kind (nil leaves them, empty
// clears them; D137); Closed opens or closes the branch (D141).
type CategoryPatch struct {
	Name, Description *string
	Tags              *[]string
	Feeds             *[]int64
	Closed            *bool
	// Tier sets the branch's tier; nil leaves it, *Tier == NoTier clears
	// it (D189).
	Tier *int
}

// Categories returns the live branches depth first: siblings by
// (Fold(name), id), each with its place in that order as Pos (D139).
// The stored pos column is never read; the sort is here, after the query.
func (t *Tx) Categories(ctx context.Context) ([]Category, error) {
	cs, err := queryAll(ctx, t.tx, func(r *sql.Rows, c *Category) error {
		return r.Scan(&c.ID, &c.Parent, &c.Name, &c.Description, &c.Total, &c.Unread, &c.Closed, &c.Tier,
			&c.UT[0], &c.UT[1], &c.UT[2], &c.UT[3], &c.UT[4])
	}, `SELECT id, parent, name, description, total, unread, closed, tier, ut0, ut1, ut2, ut3, ut4
FROM categories WHERE gone = 0 AND id >= 0`)
	if err != nil {
		return nil, fmt.Errorf("categories: %w", err)
	}
	kids := map[int64][]Category{}
	for _, c := range cs {
		kids[c.Parent] = append(kids[c.Parent], c)
	}
	srcs, err := t.allSources(ctx)
	if err != nil {
		return nil, err
	}
	for _, sibs := range kids {
		folded := make(map[int64]string, len(sibs))
		for _, c := range sibs {
			folded[c.ID] = Fold(c.Name)
		}
		slices.SortFunc(sibs, func(a, b Category) int {
			if c := strings.Compare(folded[a.ID], folded[b.ID]); c != 0 {
				return c
			}
			return cmp.Compare(a.ID, b.ID)
		})
	}
	var out []Category
	var walk func(parent int64)
	walk = func(parent int64) {
		for i, c := range kids[parent] {
			c.Pos = i
			c.Tags, c.Feeds = srcs[c.ID].tags(), srcs[c.ID].feeds()
			out = append(out, c)
			walk(c.ID)
		}
	}
	walk(TopLevel)
	return out, nil
}

// sourceSet is one holder's sources, "t:tag" and "f:id" keys.
type sourceSet []string

func tagSource(tag string) string  { return "t:" + tag }
func feedSource(feed int64) string { return "f:" + strconv.FormatInt(feed, 10) }

// tags is the tag sources, ascending, never nil.
func (s sourceSet) tags() []string {
	out := []string{}
	for _, k := range s {
		if tag, ok := strings.CutPrefix(k, "t:"); ok {
			out = append(out, tag)
		}
	}
	slices.Sort(out)
	return out
}

// feeds is the feed sources, ascending, never nil.
func (s sourceSet) feeds() []int64 {
	out := []int64{}
	for _, k := range s {
		if id, ok := strings.CutPrefix(k, "f:"); ok {
			if n, err := strconv.ParseInt(id, 10, 64); err == nil {
				out = append(out, n)
			}
		}
	}
	slices.Sort(out)
	return out
}

const (
	allSourcesSQL          = `SELECT src, category FROM category_sources`
	branchSourcesSQL       = `SELECT src FROM category_sources WHERE category = ?`
	sourceHolderSQL        = `SELECT category FROM category_sources WHERE src = ?`
	deleteBranchSourcesSQL = `DELETE FROM category_sources WHERE category = ?`
	insertSourceSQL        = `INSERT INTO category_sources(src, category) VALUES (?, ?)`
	// releaseSourcesSQL releases the sources of every branch of a subtree (a
	// JSON array of ids); releaseSourceSQL one source key's claim.
	releaseSourcesSQL = `DELETE FROM category_sources WHERE category IN (SELECT value FROM json_each(?))`
	releaseSourceSQL  = `DELETE FROM category_sources WHERE src = ?`
	// sourceHolderLive is true when the category_sources row s is held by the
	// tree (the sentinel -1, D138) or by a live branch: the rows that
	// claim, which the sorter's scope index reads from the tree (D137), and the
	// rows store check calls live. Its categories probe is by primary key.
	sourceHolderLive = `(s.category = -1 OR EXISTS (SELECT 1 FROM categories c WHERE c.id = s.category AND c.gone = 0 AND c.id >= 0))`
)

// allSources reads every source row once, by branch.
func (t *Tx) allSources(ctx context.Context) (map[int64]sourceSet, error) {
	type row struct {
		src string
		cat int64
	}
	rows, err := queryAll(ctx, t.tx, func(r *sql.Rows, v *row) error { return r.Scan(&v.src, &v.cat) }, allSourcesSQL)
	if err != nil {
		return nil, fmt.Errorf("category sources: %w", err)
	}
	out := map[int64]sourceSet{}
	for _, r := range rows {
		out[r.cat] = append(out[r.cat], r.src)
	}
	return out, nil
}

// SourceHolder is a holder of category sources as Claim knows it (D137,
// D138): the tree itself (Tree), or a branch by its a/b/c path. Two holders
// are one only when both kind and path match, so a branch of any name, "the
// whole tree" included, is never the tree (D144).
type SourceHolder struct {
	Tree bool
	Path string
}

// String is the holder as a refusal names it: the tree as the whole tree, a
// branch by its quoted path.
func (h SourceHolder) String() string {
	if h.Tree {
		return "the whole tree"
	}
	return strconv.Quote(h.Path)
}

// SourceClaims is the holder of each source a check has recorded, keyed as
// category_sources keys a source, "t:<tag>" or "f:<feed>", the feed as a
// refusal names it: by its id in the store's own keys, and by its quoted URL
// in store import's, whose feeds may not exist yet (D137). Its Claim is
// the one check of a holder's sources against the cap and the other holders:
// setSources runs it on every write of a holder's sources, and store import
// (main's validateImportSources) once per holder of a document before it
// writes anything, over claims that start as the ones the document leaves
// standing.
type SourceClaims map[string]SourceHolder

// Claim checks the sources keys that holder h is to hold, then records them
// in c. First the cap: keys and kept, the sources h keeps besides them (a
// list the write leaves as stored), are at most MaxTreeSources for the tree
// and MaxCategorySources for a branch. Then each key in order: one c records
// for h is listed twice, one c records for another holder is that holder's,
// and one c does not record is asked of standing, when given, which reports
// its holder in the store when another holder has it, or refuses it (a feed
// that does not exist); setSources' standing also releases a stale row, one
// a gone or absent branch holds, as it reports the key held by no other. A
// refusal is a *SourceError, worded the same for every caller.
func (c SourceClaims) Claim(h SourceHolder, keys []string, kept int, standing func(key string) (SourceHolder, bool, error)) error {
	limit, what := MaxCategorySources, "a category"
	if h.Tree {
		limit, what = MaxTreeSources, "the tree"
	}
	if len(keys)+kept > limit {
		return sourceErrorf("%s has at most %d sources", what, limit)
	}
	for _, k := range keys {
		o, taken := c[k]
		if !taken && standing != nil {
			var err error
			if o, taken, err = standing(k); err != nil {
				return err
			}
		}
		if taken {
			// h itself only by kind and path: a branch named "the whole
			// tree" is another holder than the tree (D144).
			if o == h {
				return sourceErrorf("%s is listed twice", describeSource(k))
			}
			return sourceErrorf("%s is already a source of %s", describeSource(k), o)
		}
		c[k] = h
	}
	return nil
}

// describeSource words a source key for a refusal: a tag quoted, a feed as
// its key names it.
func describeSource(k string) string {
	if tag, ok := strings.CutPrefix(k, "t:"); ok {
		return fmt.Sprintf("tag %q", tag)
	}
	return "feed " + k[2:]
}

// setSources makes holder id's sources exactly the tags and feeds given, a
// nil list keeping that kind as stored: a branch's, or the tree's when id is
// NoCategory (D138). It reports whether the set differs from the stored one,
// and only then checks it (SourceClaims.Claim: the holder's cap, then key by
// key that a feed exists and that no other holder, the tree or a live branch,
// has the source) and writes it, and the caller moves ctv and gen (bumpTree,
// D137). A set that drops a stored source marks a release in the same
// transaction (markRelease, D138): the articles the source claimed may now
// be claimed nowhere.
func (t *Tx) setSources(ctx context.Context, id int64, tags *[]string, feeds *[]int64) (changed bool, err error) {
	have, err := t.branchSources(ctx, id)
	if err != nil {
		return false, err
	}
	nt, nf := have.tags(), have.feeds()
	if tags != nil {
		nt = *tags
	}
	if feeds != nil {
		nf = *feeds
	}
	want := make([]string, 0, len(nt)+len(nf))
	for _, tag := range nt {
		want = append(want, tagSource(tag))
	}
	for _, f := range nf {
		want = append(want, feedSource(f))
	}
	slices.Sort(want)
	want = slices.Compact(want)
	slices.Sort(have)
	if slices.Equal(have, want) {
		return false, nil
	}
	var paths map[int64]string
	// standing is the store's holder of a key, when another holder has it,
	// after its feed is found to exist. A row a gone or absent branch holds
	// claims nothing: standing releases it as it reports the key held by no
	// other, and the write below takes it over (D137).
	standing := func(k string) (SourceHolder, bool, error) {
		if f, ok := strings.CutPrefix(k, "f:"); ok {
			n, _ := strconv.ParseInt(f, 10, 64)
			ok, err := t.feedExists(ctx, int(n))
			if err != nil {
				return SourceHolder{}, false, fmt.Errorf("category source feed %d: %w", n, err)
			}
			if !ok {
				return SourceHolder{}, false, sourceErrorf("category source feed %d: does not exist", n)
			}
		}
		var holder int64
		err := t.tx.QueryRowContext(ctx, sourceHolderSQL, k).Scan(&holder)
		if errors.Is(err, sql.ErrNoRows) || (err == nil && holder == id) {
			return SourceHolder{}, false, nil
		}
		if err != nil {
			return SourceHolder{}, false, fmt.Errorf("category source %q: %w", k, err)
		}
		if holder == NoCategory { // the tree's own source (D138)
			return SourceHolder{Tree: true}, true, nil
		}
		if paths == nil {
			cats, err := t.Categories(ctx)
			if err != nil {
				return SourceHolder{}, false, err
			}
			paths = CategoryPaths(cats)
		}
		path, live := paths[holder]
		if !live { // a row of a gone or absent branch, which store check reports: it holds nothing
			if _, err := t.tx.ExecContext(ctx, releaseSourceSQL, k); err != nil {
				return SourceHolder{}, false, fmt.Errorf("category source %q: %w", k, err)
			}
			return SourceHolder{}, false, nil
		}
		return SourceHolder{Path: path}, true, nil
	}
	// want is distinct and holds the kept lists, and the holder's own path is
	// never named: a refusal names the other holder.
	if err := (SourceClaims{}).Claim(SourceHolder{Tree: id == NoCategory}, want, 0, standing); err != nil {
		return false, err
	}
	if _, err := t.tx.ExecContext(ctx, deleteBranchSourcesSQL, id); err != nil {
		return false, fmt.Errorf("category %d sources: %w", id, err)
	}
	for _, k := range want {
		if _, err := t.tx.ExecContext(ctx, insertSourceSQL, k, id); err != nil {
			return false, fmt.Errorf("category source %q: %w", k, err)
		}
	}
	for _, k := range have {
		if _, kept := slices.BinarySearch(want, k); !kept {
			return true, t.markRelease(ctx)
		}
	}
	return true, nil
}

// RootSources is the tree's own sources (D138), the sentinel row's:
// their articles are sorted over the whole tree. Each list is ascending and
// never nil.
func (t *Tx) RootSources(ctx context.Context) (tags []string, feeds []int64, err error) {
	cur, err := t.branchSources(ctx, NoCategory)
	if err != nil {
		return nil, nil, err
	}
	return cur.tags(), cur.feeds(), nil
}

// SetRootSources sets the tree's own sources (D138): a nil list leaves
// that list alone and an empty one clears it. The checks are a branch's
// (setSources) with the tree's cap, MaxTreeSources, and a refusal is a
// *SourceError. A changed set is a tree edit, as a branch's sources change is
// (D137): it moves ctv and gen, and one that drops a source marks a release.
func (t *Tx) SetRootSources(ctx context.Context, tags *[]string, feeds *[]int64) (changed bool, err error) {
	if err := t.mustWrite(); err != nil {
		return false, err
	}
	if tags == nil && feeds == nil {
		return false, nil
	}
	if changed, err = t.setSources(ctx, NoCategory, tags, feeds); err != nil || !changed {
		return false, err
	}
	if err := t.bumpTree(ctx); err != nil {
		return false, err
	}
	return true, nil
}

// bumpTree moves ctv and gen, as every tree edit does: a branch added,
// changed or deleted, or a holder's sources changed (D136, D137).
func (t *Tx) bumpTree(ctx context.Context) error {
	if _, err := t.bump(ctx, "ctv"); err != nil {
		return err
	}
	_, err := t.bump(ctx, "gen")
	return err
}

// Uncategorized returns the sentinel row's counters.
func (t *Tx) Uncategorized(ctx context.Context) (total, unread int64, err error) {
	c, err := t.UncategorizedRow(ctx)
	return c.Total, c.Unread, err
}

// UncategorizedRow is the sentinel row as the state and the overview carry
// it: its ID (NoCategory) and its counters, the unread buckets included
// (D189).
func (t *Tx) UncategorizedRow(ctx context.Context) (Category, error) {
	c := Category{ID: NoCategory}
	err := t.tx.QueryRowContext(ctx, `SELECT total, unread, ut0, ut1, ut2, ut3, ut4 FROM categories WHERE id = ?`, NoCategory).
		Scan(&c.Total, &c.Unread, &c.UT[0], &c.UT[1], &c.UT[2], &c.UT[3], &c.UT[4])
	if err != nil {
		err = fmt.Errorf("uncategorized: %w", err)
	}
	return c, err
}

// CategoryTreeVersion is the settings row ctv.
func (t *Tx) CategoryTreeVersion(ctx context.Context) (int64, error) {
	var v int64
	if err := t.tx.QueryRowContext(ctx, `SELECT value FROM settings WHERE key = 'ctv'`).Scan(&v); err != nil {
		return 0, fmt.Errorf("category tree version: %w", err)
	}
	return v, nil
}

// CategoryNameKey is the key under which the unique index categories_sibling
// compares sibling names (D136): name COLLATE NOCASE, which lowers every
// ASCII letter and nothing else. Two live siblings never share a key, and a
// caller that matches names before it writes (store import's paths) keys them
// by it; "/" is no letter, so keying an a/b/c path keys each segment.
func CategoryNameKey(name string) string {
	return strings.Map(func(r rune) rune {
		if 'A' <= r && r <= 'Z' {
			return r + ('a' - 'A')
		}
		return r
	}, name)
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
	// pos is written 0: the column is ignored (D139).
	// siblingClash ran in this BEGIN IMMEDIATE transaction, so categories_sibling cannot fire here.
	if _, err := t.tx.ExecContext(ctx, `INSERT INTO categories(id, parent, name, description, pos, closed, tier) VALUES (?, ?, ?, ?, 0, ?, ?)`,
		id, c.Parent, c.Name, c.Description, boolInt(c.Closed), c.Tier); err != nil {
		return 0, fmt.Errorf("insert category: %w", err)
	}
	if _, err := t.setSources(ctx, id, &c.Tags, &c.Feeds); err != nil {
		return 0, err
	}
	if err := t.bumpTree(ctx); err != nil {
		return 0, err
	}
	return id, nil
}

// UpdateCategory applies p to a live branch. A name, description, closed or tier
// change moves ctv and gen (a closed change is a tree edit, D141:
// the window's claimed articles are sorted again, so other sources' leave a
// newly closed branch), and a rename re-sorts the branch among its siblings
// (D139: there is no manual place). A patch that changes nothing moves
// neither. An unknown or gone id wraps fs.ErrNotExist, the sentinel's too:
// the tree is never closed.
func (t *Tx) UpdateCategory(ctx context.Context, id int64, p CategoryPatch) (changed bool, err error) {
	if err := t.mustWrite(); err != nil {
		return false, err
	}
	var parent int64
	var name, desc string
	var closed bool
	var tier *int
	err = t.tx.QueryRowContext(ctx, `SELECT parent, name, description, closed, tier FROM categories WHERE id = ? AND id >= 0 AND gone = 0`, id).
		Scan(&parent, &name, &desc, &closed, &tier)
	if errors.Is(err, sql.ErrNoRows) {
		return false, fmt.Errorf("category %d: %w", id, fs.ErrNotExist)
	}
	if err != nil {
		return false, fmt.Errorf("category %d: %w", id, err)
	}
	meta, srcChanged := false, false
	if p.Name != nil && *p.Name != name {
		if err := t.siblingClash(ctx, parent, *p.Name, id); err != nil {
			return false, err
		}
		name, meta = *p.Name, true
	}
	if p.Description != nil && *p.Description != desc {
		desc, meta = *p.Description, true
	}
	if p.Closed != nil && *p.Closed != closed {
		closed, meta = *p.Closed, true
	}
	if p.Tier != nil {
		var want *int
		if *p.Tier != NoTier {
			want = p.Tier
		}
		if (want == nil) != (tier == nil) || (want != nil && *want != *tier) {
			tier, meta = want, true
		}
	}
	if meta {
		if _, err := t.tx.ExecContext(ctx, `UPDATE categories SET name = ?, description = ?, closed = ?, tier = ? WHERE id = ?`, name, desc, boolInt(closed), tier, id); err != nil {
			return false, fmt.Errorf("update category %d: %w", id, err)
		}
	}
	if p.Tags != nil || p.Feeds != nil {
		if srcChanged, err = t.setSources(ctx, id, p.Tags, p.Feeds); err != nil {
			return false, err
		}
	}
	if !meta && !srcChanged {
		return false, nil
	}
	if err := t.bumpTree(ctx); err != nil {
		return false, err
	}
	return true, nil
}

// branchSources is holder id's stored sources, a branch's or the tree's.
func (t *Tx) branchSources(ctx context.Context, id int64) (sourceSet, error) {
	have, err := queryAll(ctx, t.tx, func(r *sql.Rows, v *string) error { return r.Scan(v) }, branchSourcesSQL, id)
	if err != nil {
		return nil, fmt.Errorf("category %d sources: %w", id, err)
	}
	return have, nil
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
	// branch by branch, and returns each with its article, read flag and the
	// article's tier for the counters (backend/CLAUDE.md's counter rule;
	// D189) and the orphans.
	catBatchSQL = `DELETE FROM category_hits WHERE (article_id, category) IN
  (SELECT article_id, category FROM category_hits INDEXED BY category_lane
   WHERE category IN (SELECT value FROM json_each(?1)) LIMIT ?2)
RETURNING article_id, category, read, ` + hitTierSQL
	// catOrphansSQL gives each named article that holds no hit any more the
	// sentinel's, carrying its read flag and tier (D203), and
	// returns the article and the flag; an article that is gone gets none.
	catOrphansSQL = `INSERT INTO category_hits(article_id, category, read, tier)
SELECT a.id, -1, a.read, a.tier FROM articles a WHERE a.id IN (SELECT value FROM json_each(?))
  AND NOT EXISTS (SELECT 1 FROM category_hits h WHERE h.article_id = a.id)
RETURNING article_id, read`
	catHitsLeftSQL      = `SELECT 1 FROM category_hits INDEXED BY category_lane WHERE category IN (SELECT value FROM json_each(?)) LIMIT 1`
	deleteCategoriesSQL = `DELETE FROM categories WHERE id IN (SELECT value FROM json_each(?))`
)

// orphanHit is one No category hit catOrphansSQL gave an article.
type orphanHit struct {
	article int64
	read    bool
}

// orphansToNoCategory runs catOrphansSQL over arts and returns the hits it
// inserted.
func (t *Tx) orphansToNoCategory(ctx context.Context, arts []int64) ([]orphanHit, error) {
	return queryAll(ctx, t.tx, func(r *sql.Rows, o *orphanHit) error { return r.Scan(&o.article, &o.read) },
		catOrphansSQL, jsonInts(arts))
}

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
// later verdict), releases the subtree's sources, marking a release when it
// released one (D138), and moves ctv and gen; a later batch finds the
// root gone and goes on, so an interrupted deletion is finished by deleting it
// again.
// Each batch deletes up to budget of the subtree's hits, its branches'
// counters moving from the DELETE's RETURNING; an article whose last hit was
// among them gets the sentinel's, "No category", in the same transaction,
// so a sorted article is never in no lane (an orphan that is also claimed
// nowhere is in No category only until the next round's release, which the
// edit's kick starts at once). Its sorts row stays: ctv moved,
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
		// The subtree's sources are released with the mark (D137), and
		// their articles may now be claimed nowhere (D138).
		n, err := t.execCount(ctx, releaseSourcesSQL, sub)
		if err != nil {
			return b, fmt.Errorf("category %d: release sources: %w", id, err)
		}
		if n > 0 {
			if err := t.markRelease(ctx); err != nil {
				return b, err
			}
		}
		if err := t.bumpTree(ctx); err != nil {
			return b, err
		}
	}
	d := newDeltas()
	hits, err := t.deleteHits(ctx, d, catBatchSQL, sub, budget)
	if err != nil {
		return b, fmt.Errorf("category %d: delete hits: %w", id, err)
	}
	b.Hits = len(hits)
	arts := make([]int64, 0, len(hits))
	tiers := make(map[int64]*int, len(hits))
	for _, h := range hits {
		arts = append(arts, h.article)
		tiers[h.article] = h.tier
	}
	if len(hits) > 0 {
		orphans, err := t.orphansToNoCategory(ctx, arts)
		if err != nil {
			return b, fmt.Errorf("category %d: orphans to No category: %w", id, err)
		}
		// An orphan's tier is the one its deleted hits returned
		// (D189).
		cd := d.cat(NoCategory)
		for _, o := range orphans {
			cd.total++
			if !o.read {
				cd.addUnread(1, tiers[o.article])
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
