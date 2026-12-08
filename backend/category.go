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
// (the categories design §4: the spike measured about 300 characters).
const sortExcerptChars = 300

// sortArticles is what the model sees of each id (the categories design §4), in ids' order:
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

// profileMax is the longest relevance profile, in code points
// (D189).
const profileMax = 2000

// validateProfile is the one check of a relevance profile, for the admin
// route, the CLI, MCP and import alike: trimmed, at most profileMax code
// points; a blank one comes back "", which clears the profile.
func validateProfile(s string) (string, error) {
	s = strings.TrimSpace(s)
	if utf8.RuneCountInString(s) > profileMax {
		return "", refuse("profile is over %d characters", profileMax)
	}
	return s, nil
}

// parseTierArg is the tier a name stands for (skip, maybe, read, must; none
// is engine.NoTier), the one parse of a tier on the wire, in the CLI and in
// MCP (D189).
func parseTierArg(s string) (int, error) {
	t, ok := engine.ParseTierName(s)
	if !ok {
		return 0, refuse("tier must be skip, maybe, read, must or none, not %q", s)
	}
	return t, nil
}

// tierPatch is the patch value of a tier name: nil for an absent one (leave),
// a pointer to engine.NoTier for "none" (clear), else the tier.
func tierPatch(name *string) (*int, error) {
	if name == nil {
		return nil, nil
	}
	t, err := parseTierArg(*name)
	if err != nil {
		return nil, err
	}
	return &t, nil
}

// tierNew is the tier of a new branch from a name: nil for an absent name or
// "none" (AddCategory would store engine.NoTier as -1).
func tierNew(name *string) (*int, error) {
	t, err := tierPatch(name)
	if err != nil || t == nil || *t == engine.NoTier {
		return nil, err
	}
	return t, nil
}

// tierView is a stored tier as its name, nil when none.
func tierView(t *int) *string {
	if t == nil {
		return nil
	}
	n := engine.TierName(*t)
	return &n
}

// storeProfile validates s (validateProfile) and stores it in one write
// session; changed is whether the stored value differs. A non-empty change
// makes the sorter score the window again, so it asks for a round as a tree
// edit does.
func storeProfile(ctx context.Context, s string) (stored string, changed bool, err error) {
	if stored, err = validateProfile(s); err != nil {
		return "", false, err
	}
	err = withDBCtx(ctx, true, func(ctx context.Context, db *DB) (err error) {
		changed, err = db.Tx().SetProfile(ctx, stored)
		return err
	})
	if err == nil && changed && stored != "" {
		kickSorter()
	}
	return stored, changed, err
}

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
		changed, err = db.Tx().SetRootSources(ctx, tags, feeds)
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
// A negative id is refused before any session (checkCategoryID). guard, when
// not nil, is handed the tree (Categories) in the first session, before
// anything is deleted, and its error ends the deletion with nothing done, as
// removeFeed's guard does (D204).
func removeCategory(ctx context.Context, id int64, guard func([]engine.Category) error) (hits int, err error) {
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
			if first && guard != nil {
				tree, err := db.tx.Categories(ctx)
				if err != nil {
					return err
				}
				if err := guard(tree); err != nil {
					return err
				}
			}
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
