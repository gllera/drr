package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strings"

	"drr/aitx"
	"drr/engine"
	"drr/mod"
)

// The AI-transform half of the store session (D140): the ai_transforms
// table. A transform changes nothing a reader shows until a fetch runs it, so
// none of these moves gen.

// Transforms lists the stored transforms, sorted by name.
func (db *DB) Transforms(ctx context.Context) ([]engine.Transform, error) {
	return db.Tx().Transforms(ctx)
}

// PutTransform stores one validated transform and reports whether anything
// changed. The session commits when its function returns nil.
func (db *DB) PutTransform(ctx context.Context, name, spec string) (bool, error) {
	return db.Tx().PutTransform(ctx, name, spec)
}

// DeleteTransform removes a transform; an unknown name is fs.ErrNotExist.
func (db *DB) DeleteTransform(ctx context.Context, name string) error {
	return db.Tx().DeleteTransform(ctx, name)
}

// setTransform validates and upserts. A spec aitx.Parse refuses is a
// badRequest (errValidation, exit 4) that names the field; so is a use other
// than rewrite for a transform an #ai step names (D156), which
// would fail those feeds' fetches. An unchanged spec is a no-op, so the
// session rolls back (errRollback), as setWatchRule does.
func setTransform(ctx context.Context, db *DB, name string, spec []byte) error {
	t, err := aitx.Parse(name, spec)
	if err != nil {
		return badRequest{err}
	}
	all, err := db.Feeds(ctx)
	if err != nil {
		return err
	}
	rs, err := db.Recipes(ctx)
	if err != nil {
		return err
	}
	if err := checkDigestUse(name, t.Use, all, rs, nil); err != nil {
		return badRequest{err}
	}
	if err := checkAIUse(name, t.Use, all, rs, nil, nil); err != nil {
		return badRequest{err}
	}
	if err := checkSummaryName(name, t.Use); err != nil {
		return badRequest{err}
	}
	changed, err := db.PutTransform(ctx, name, string(spec))
	if err != nil {
		return err
	}
	if !changed {
		return errRollback
	}
	return nil
}

// checkSummaryName refuses the transform named summaryTransform with a use
// other than summary (D218 B2): the summary engine looks it up by
// name and, finding another use, stops every summary with only a log warning.
// A use: summary transform under another name stays allowed: it never runs,
// but it is a draft to swap in by renaming.
func checkSummaryName(name string, use aitx.Use) error {
	if name == summaryTransform && use != aitx.UseSummary {
		return fmt.Errorf("transform %q has use %q, but the summary engine runs only a transform of use %q under that name: set use: %s, or rename it", name, use, aitx.UseSummary, aitx.UseSummary)
	}
	return nil
}

// checkAIUse refuses a use other than rewrite for a transform an #ai step
// names (D156): in a feed's effective pipe or a recipe's own, except the
// feeds whose URL is in skipURL and the recipes in skipRecipe (a document
// about to replace them).
func checkAIUse(name string, use aitx.Use, feeds map[int]*Feed, recipes map[string]Recipe, skipURL map[string]bool, skipRecipe map[string]Recipe) error {
	if use == aitx.UseRewrite {
		return nil
	}
	if u := usedBy(aiFeedsNaming(feeds, recipes, name, skipURL), aiRecipesNaming(recipes, name, skipRecipe)); u != "" {
		return fmt.Errorf("transform %q has use %q, but #ai runs only rewrite transforms and %s name it", name, use, u)
	}
	return nil
}

// checkDigestUse refuses a use other than digest for a transform a #digest
// feed's URL names (D159), except the feeds whose URL is in skip.
func checkDigestUse(name string, use aitx.Use, feeds map[int]*Feed, recipes map[string]Recipe, skip map[string]bool) error {
	if use == aitx.UseDigest {
		return nil
	}
	if ids := digestFeedsNaming(feeds, recipes, name, skip); len(ids) > 0 {
		return digestMismatch(name, use, ids)
	}
	return nil
}

// aiFeedsNaming lists, by id, every feed whose effective pipe (its own, or
// the one it inherits from its recipe) has an #ai step naming the transform,
// skipping those whose URL is in skip (a document about to replace them).
func aiFeedsNaming(feeds map[int]*Feed, recipes map[string]Recipe, name string, skip map[string]bool) []int {
	var ids []int
	for id, f := range feeds {
		if !skip[f.URL] && slices.Contains(mod.AITransforms(f.effective(recipes).Pipe), name) {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	return ids
}

// aiRecipesNaming lists, by name, every recipe whose own pipe has an #ai step
// naming the transform, skipping those in skip (a document's recipes, about
// to replace them).
func aiRecipesNaming(recipes map[string]Recipe, name string, skip map[string]Recipe) []string {
	var names []string
	for rn, r := range recipes {
		if _, replaced := skip[rn]; !replaced && slices.Contains(mod.AITransforms(r.Pipe), name) {
			names = append(names, rn)
		}
	}
	slices.Sort(names)
	return names
}

// removeTransform deletes a transform, refusing one a pipe still names, as
// removeRecipe refuses a referenced recipe.
func removeTransform(ctx context.Context, db *DB, name string) error {
	stored, err := db.Transforms(ctx)
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(stored, func(t engine.Transform) bool { return t.Name == name }) {
		return fmt.Errorf("transform %q not found", name)
	}
	all, err := db.Feeds(ctx)
	if err != nil {
		return err
	}
	rs, err := db.Recipes(ctx)
	if err != nil {
		return err
	}
	if ids := digestFeedsNaming(all, rs, name, nil); len(ids) > 0 {
		return fmt.Errorf("transform %q is named by #digest %s; point them at another transform first", name, usedBy(ids, nil))
	}
	if u := usedBy(aiFeedsNaming(all, rs, name, nil), aiRecipesNaming(rs, name, nil)); u != "" {
		return fmt.Errorf("transform %q is used by %s; remove it from their pipes first", name, u)
	}
	if err := db.DeleteTransform(ctx, name); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("transform %q not found", name)
		}
		return err
	}
	return nil
}

// usedBy names feeds by id and recipes by name, as "feed(s) 1, 2 and
// recipe(s) r", or "" when there are none.
func usedBy(feeds []int, recipes []string) string {
	var used []string
	if len(feeds) > 0 {
		ids := make([]string, len(feeds))
		for i, id := range feeds {
			ids[i] = fmt.Sprint(id)
		}
		used = append(used, "feed(s) "+strings.Join(ids, ", "))
	}
	if len(recipes) > 0 {
		used = append(used, "recipe(s) "+strings.Join(recipes, ", "))
	}
	return strings.Join(used, " and ")
}

// pipeRefs is what a pipe may name: the recipes a feed can use and the
// transforms an #ai step can run (D140), name to spec, which is parsed
// only for the transforms a pipe names (validateTransformRefs).
type pipeRefs struct {
	recipes    map[string]Recipe
	transforms map[string]string
}

// loadPipeRefs reads the stored recipes and transforms, inside the caller's
// session.
func loadPipeRefs(ctx context.Context, db *DB) (pipeRefs, error) {
	recipes, err := db.Recipes(ctx)
	if err != nil {
		return pipeRefs{}, err
	}
	ts, err := db.Transforms(ctx)
	if err != nil {
		return pipeRefs{}, err
	}
	specs := make(map[string]string, len(ts))
	for _, t := range ts {
		specs[t.Name] = t.Spec
	}
	return pipeRefs{recipes: recipes, transforms: specs}, nil
}

// validateTransformRefs refuses a pipe whose #ai step names a transform not in
// transforms, or one whose use is not rewrite (D156): #ai replaces
// the article with the card, and a summary's card goes beside it. A spec that
// does not parse is left to the fetch, which refuses it as unknown (D140).
// Run after validatePipe, so every #ai token parses.
func validateTransformRefs(pipe []string, transforms map[string]string) error {
	for tok, name := range mod.AISteps(pipe) {
		spec, ok := transforms[name]
		if !ok {
			return fmt.Errorf("pipe step %q: no transform %q (drr transform ls)", strings.TrimSpace(tok), name)
		}
		if t, err := aitx.Parse(name, []byte(spec)); err == nil && t.Use != aitx.UseRewrite {
			return fmt.Errorf("pipe step %q: transform %q has use %q; #ai runs only rewrite transforms", strings.TrimSpace(tok), name, t.Use)
		}
	}
	return nil
}
