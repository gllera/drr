package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"strings"
	"unicode"
	"unicode/utf8"

	"drr/engine"
)

// The category half of the store session (D136, the categories
// design §5.3): the tree, and the sorting state the rounds read and write
// (engine/sorting.go). The sorter's reads run in read sessions and its
// writes in write sessions of their own, never around a call to the Claude
// API (backend/CLAUDE.md's invariants).

// sortExcerptChars is how much of an article's plain text the model sees
// (spec §4: the spike measured about 300 characters).
const sortExcerptChars = 300

// Categories lists the live branches depth first, with their counters.
func (db *DB) Categories(ctx context.Context) ([]engine.Category, error) {
	return db.tx.Categories(ctx)
}

// CategoryTreeVersion is the tree's version (settings ctv), which every
// change of a name, a description or the set of branches moves.
func (db *DB) CategoryTreeVersion(ctx context.Context) (int64, error) {
	return db.tx.CategoryTreeVersion(ctx)
}

// SortWindowStart is the lowest article id fetched at or after since; ok is
// false when no article is that recent.
func (db *DB) SortWindowStart(ctx context.Context, since int64) (id int64, ok bool, err error) {
	return db.tx.SortWindowStart(ctx, since)
}

// SortCandidates is up to limit ids in [from, upto], newest first, that
// have no settled verdict under tree version tv, of the feeds in claimed
// (ClaimedFeeds, D138; none for an empty or nil set).
func (db *DB) SortCandidates(ctx context.Context, from, upto, tv int64, limit int, claimed []int64) ([]int64, error) {
	return db.tx.SortCandidates(ctx, from, upto, tv, limit, claimed)
}

// SortUnsettled is the ids among ids whose article exists and is not settled
// under tv, in one read.
func (db *DB) SortUnsettled(ctx context.Context, ids []int64, tv int64) ([]int64, error) {
	return db.tx.SortUnsettled(ctx, ids, tv)
}

// ClaimedFeeds is the feeds a source of the tree or a live branch claims,
// directly or through their tag, ascending: the only ones whose articles
// are sorted (D138).
func (db *DB) ClaimedFeeds(ctx context.Context) ([]int64, error) {
	return db.tx.ClaimedFeeds(ctx)
}

// RootSources is the tree's own sources, sorted over the whole tree
// (D138).
func (db *DB) RootSources(ctx context.Context) (tags []string, feeds []int64, err error) {
	return db.tx.RootSources(ctx)
}

// SetRootSources sets the tree's own sources (nil leaves a list alone); a
// refusal is an *engine.SourceError (D138).
func (db *DB) SetRootSources(ctx context.Context, tags *[]string, feeds *[]int64) (changed bool, err error) {
	return db.tx.SetRootSources(ctx, tags, feeds)
}

// ReleasePending reports whether a claim removal left a release to run
// (D138).
func (db *DB) ReleasePending(ctx context.Context) (bool, error) {
	return db.tx.ReleasePending(ctx)
}

// ReleaseUnclaimedBatch is one budgeted batch of a release: the hits and
// sorts rows of articles claimed nowhere; done once none is left
// (D138).
func (db *DB) ReleaseUnclaimedBatch(ctx context.Context, budget int) (released int, done bool, err error) {
	return db.tx.ReleaseUnclaimedBatch(ctx, budget)
}

// ApplySorts writes verdicts answered under tree version tv; stale when the
// tree moved since, and then it wrote nothing.
func (db *DB) ApplySorts(ctx context.Context, tv int64, vs []engine.SortVerdict) (applied int, stale bool, err error) {
	return db.tx.ApplySorts(ctx, tv, vs)
}

// RecordMisses counts one miss for each id under tree version tv and lists
// the ids now unsortable; stale, and nothing written, when the tree moved. An
// id with a fallback entry that reaches the miss limit is placed at that
// branch instead, and listed in placed (D137). Each id in first, missed
// for the first time in an again run, starts a fresh count (D136); nil
// outside one.
func (db *DB) RecordMisses(ctx context.Context, tv int64, ids, first []int64, fallback map[int64]int64) (unsortable, placed []int64, stale bool, err error) {
	return db.tx.RecordMisses(ctx, tv, ids, first, fallback)
}

// SortSources is each live article's feed and tag, for the sorter's scope
// lookup (D137).
func (db *DB) SortSources(ctx context.Context, ids []int64) (map[int64]engine.ArticleSource, error) {
	return db.tx.SortSources(ctx, ids)
}

// sortArticles is what the model sees of each id (spec §4), in ids' order:
// the article's title, its feed's title and tag, and the first
// sortExcerptChars characters of its plain text. An id whose article is gone
// is left out. It decodes each body, so it runs in a read session, never in a
// write session.
func (db *DB) sortArticles(ctx context.Context, ids []int64) ([]sortArticle, error) {
	feeds := map[int]engine.FeedRow{}
	out := make([]sortArticle, 0, len(ids))
	for _, id := range ids {
		ad, ok, err := db.tx.Article(ctx, id)
		if err != nil {
			return nil, fmt.Errorf("sorting batch: %w", err)
		}
		if !ok {
			continue
		}
		f, seen := feeds[ad.FeedID]
		if !seen {
			if f, err = db.tx.FeedRow(ctx, ad.FeedID); err != nil {
				return nil, fmt.Errorf("sorting batch: article %d: %w", id, err)
			}
			feeds[ad.FeedID] = f
		}
		text, _ := htmlExcerpt(ad.Content, sortExcerptChars)
		out = append(out, sortArticle{ID: id, Feed: f.Title, Tag: f.Tag, Title: ad.Title, Text: text})
	}
	return out, nil
}

// Branch name and description bounds (the categories design §3; the Global
// Constraints). The engine checks structure only, so every entry point (the
// CLI, the admin API, the MCP tools and import) calls validateCategory before
// it takes the write lock.
const (
	categoryNameMax = 64
	categoryDescMax = 600
)

// validateCategory checks a branch's name and description as an entry point
// stores them: the name already trimmed (cleanCategory), 1 to 64 bytes, no
// "/" (the path separator the model answers with) and no control character;
// the description at most 600 characters.
func validateCategory(name, description string) error {
	if err := validateCategoryName(name); err != nil {
		return err
	}
	return validateCategoryDescription(description)
}

func validateCategoryName(name string) error {
	switch {
	case name == "" || strings.TrimSpace(name) == "":
		return errors.New("category name is required")
	case len(name) > categoryNameMax:
		return fmt.Errorf("category name %q is longer than %d bytes", name, categoryNameMax)
	case strings.Contains(name, "/"):
		return fmt.Errorf("category name %q must not contain \"/\"", name)
	case strings.ContainsFunc(name, unicode.IsControl):
		return fmt.Errorf("category name %q must not contain control characters", name)
	case strings.TrimSpace(name) != name:
		return fmt.Errorf("category name %q must not start or end with whitespace", name)
	}
	return nil
}

func validateCategoryDescription(description string) error {
	if n := utf8.RuneCountInString(description); n > categoryDescMax {
		return fmt.Errorf("category description is %d characters, at most %d", n, categoryDescMax)
	}
	return nil
}

// cleanCategory trims what an operator typed around a name and a
// description, which is what validateCategory then checks and the store keeps.
func cleanCategory(name, description string) (string, string) {
	return strings.TrimSpace(name), strings.TrimSpace(description)
}

// badRequest is err as the caller's mistake: its text unchanged, and
// errValidation, so the CLI exits 4 and the admin API answers 400 (D137).
type badRequest struct{ err error }

func (r badRequest) Error() string   { return r.err.Error() }
func (r badRequest) Unwrap() []error { return []error{errValidation, r.err} }

// refuse is a badRequest with the given text.
func refuse(format string, a ...any) error { return badRequest{fmt.Errorf(format, a...)} }

// validateCategorySources checks a branch's tag sources before the write lock
// is taken: none empty (the engine does not look), each passing validateTag,
// none listed twice (D137).
func validateCategorySources(tags []string) error {
	seen := make(map[string]bool, len(tags))
	for _, t := range tags {
		if t == "" {
			return refuse("a tag source cannot be empty")
		}
		if err := validateTag(t); err != nil {
			return badRequest{err}
		}
		if seen[t] {
			return refuse("tag %q is listed twice", t)
		}
		seen[t] = true
	}
	return nil
}

// sourceRefusal is err as a refusal when the engine refused the sources (a
// claimed source, the cap, a missing feed); other errors, a missing branch's
// fs.ErrNotExist included, pass through.
func sourceRefusal(err error) error {
	var se *engine.SourceError
	if errors.As(err, &se) {
		return badRequest{se}
	}
	return err
}

// setTreeSources validates, then sets the tree's own sources in one write
// session (nil leaves a list alone, an empty list clears it): the tags as a
// branch's are checked (validateCategorySources), the claims and the cap by
// the engine, whose refusals are errValidation. A change asks the sorter for
// a round, as every tree edit does (D138).
func setTreeSources(ctx context.Context, tags *[]string, feeds *[]int64) error {
	if tags != nil {
		if err := validateCategorySources(*tags); err != nil {
			return err
		}
	}
	var changed bool
	err := withDBCtx(ctx, true, func(ctx context.Context, db *DB) (err error) {
		changed, err = db.SetRootSources(ctx, tags, feeds)
		return sourceRefusal(err)
	})
	if err == nil && changed {
		kickSorter()
	}
	return err
}

// prepareNewCategory trims c's name and description (cleanCategory) and
// checks them and its tag sources: what every entry point that adds a branch
// (the CLI, the admin API, MCP) does before it takes the write lock. The
// engine checks the parent, the claims and the cap.
func prepareNewCategory(c *engine.NewCategory) error {
	c.Name, c.Description = cleanCategory(c.Name, c.Description)
	if err := validateCategory(c.Name, c.Description); err != nil {
		return err
	}
	return validateCategorySources(c.Tags)
}

// prepareCategoryPatch is prepareNewCategory for the fields p names.
func prepareCategoryPatch(p *engine.CategoryPatch) error {
	if p.Name != nil {
		n := strings.TrimSpace(*p.Name)
		if err := validateCategoryName(n); err != nil {
			return err
		}
		p.Name = &n
	}
	if p.Description != nil {
		d := strings.TrimSpace(*p.Description)
		if err := validateCategoryDescription(d); err != nil {
			return err
		}
		p.Description = &d
	}
	if p.Tags != nil {
		return validateCategorySources(*p.Tags)
	}
	return nil
}

// AddCategory adds a branch prepareNewCategory checked and returns its id;
// an engine refusal of its sources is errValidation (sourceRefusal).
func (db *DB) AddCategory(ctx context.Context, c engine.NewCategory) (int64, error) {
	id, err := db.tx.AddCategory(ctx, c)
	return id, sourceRefusal(err)
}

// UpdateCategory applies a patch prepareCategoryPatch checked; an unknown id
// wraps fs.ErrNotExist, and an engine refusal of the sources is
// errValidation (sourceRefusal).
func (db *DB) UpdateCategory(ctx context.Context, id int64, p engine.CategoryPatch) error {
	_, err := db.tx.UpdateCategory(ctx, id, p)
	return sourceRefusal(err)
}

// editTree runs one edit of a branch in a write session and, once it
// committed, asks the sorter for a round: a changed tree makes the window's
// articles candidates again, so the re-sort starts now, not at the next fetch
// cycle (D136). In a process without a sorter, the CLI's, the kick is a
// no-op.
func editTree(ctx context.Context, fn func(ctx context.Context, db *DB) error) error {
	if err := withDBCtx(ctx, true, fn); err != nil {
		return err
	}
	kickSorter()
	return nil
}

// addCategory prepares c (prepareNewCategory), then adds the branch
// (c.Parent is engine.TopLevel for none) in one write session (editTree)
// and returns its id.
func addCategory(ctx context.Context, c engine.NewCategory) (int64, error) {
	if err := prepareNewCategory(&c); err != nil {
		return 0, err
	}
	var id int64
	err := editTree(ctx, func(ctx context.Context, db *DB) (err error) {
		id, err = db.AddCategory(ctx, c)
		return err
	})
	return id, err
}

// msgNegativeCategoryID is the refusal of an id below 0 where an existing
// branch is expected (the sentinel -1 is "No category", never a branch).
const msgNegativeCategoryID = "category id must be 0 or greater"

// checkCategoryID is the one place a negative branch id is refused
// (D145), as a client's mistake decided before the store is touched:
// updateCategory and removeCategory call it, so the CLI, the admin routes and
// MCP all answer alike; MCP's set tool, which edits in its own session to read
// the branch back, calls it too.
func checkCategoryID(id int64) error {
	if id < 0 {
		return refuse(msgNegativeCategoryID)
	}
	return nil
}

// updateCategory refuses a negative id (checkCategoryID), prepares p
// (prepareCategoryPatch), then applies it in one write session (editTree); an
// unknown id wraps fs.ErrNotExist.
func updateCategory(ctx context.Context, id int64, p engine.CategoryPatch) error {
	if err := checkCategoryID(id); err != nil {
		return err
	}
	if err := prepareCategoryPatch(&p); err != nil {
		return err
	}
	return editTree(ctx, func(ctx context.Context, db *DB) error {
		return db.UpdateCategory(ctx, id, p)
	})
}

// categoryBatchBudget is the hits one of removeCategory's sessions deletes:
// engine.ExpireBudget, one slice of the write lock. A var so tests reach
// several sessions with a handful of hits, as feedBatchBudget does.
var categoryBatchBudget = engine.ExpireBudget

// betweenCategoryBatches is a test seam: nil in production. removeCategory
// calls it after each committed batch that left the branch's rows in place.
var betweenCategoryBatches func()

// removeCategory deletes a branch with its subtree and their hits in budgeted
// write sessions of its own (the categories design §5.3), so no one hold of
// the write lock deletes more than categoryBatchBudget hits, and returns the
// hits it removed. Its caller holds no session. An unknown id is
// fs.ErrNotExist; a deletion interrupted between sessions (a cancelled ctx,
// ErrBusy) leaves the branch gone from the tree and is finished by deleting it
// again. A finished deletion asks the sorter for a round, as editTree does.
// A negative id is refused before any session (checkCategoryID).
func removeCategory(ctx context.Context, id int64) (hits int, err error) {
	if err := checkCategoryID(id); err != nil {
		return 0, err
	}
	defer func() {
		if err == nil {
			kickSorter()
		}
	}()
	for first := true; ; first = false {
		var b engine.CategoryBatch
		err := withDBCtx(ctx, true, func(ctx context.Context, db *DB) (err error) {
			b, err = db.tx.DeleteCategoryBatch(ctx, id, categoryBatchBudget)
			return err
		})
		// A branch another deletion finished between two sessions is done.
		if !first && errors.Is(err, fs.ErrNotExist) {
			return hits, nil
		}
		if err != nil {
			return hits, err
		}
		hits += b.Hits
		if b.Done {
			return hits, nil
		}
		if betweenCategoryBatches != nil {
			betweenCategoryBatches()
		}
	}
}
