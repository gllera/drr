package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"sort"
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
// changed. The session commits when its function returns nil. A change marks
// cfg-<id> of every feed whose effective pipe names the transform, as a
// recipe change marks its feeds: a fix for ai-failed is often the transform,
// and its feeds are judged on what it writes next (D173, checkup M12).
// No feed names a transform it may delete, so a delete marks nothing.
func (db *DB) PutTransform(ctx context.Context, name, spec string) (bool, error) {
	changed, err := db.Tx().PutTransform(ctx, name, spec)
	if err != nil || !changed {
		return changed, err
	}
	feeds, _, err := transformRefs(ctx, db, name)
	if err != nil {
		return changed, err
	}
	for _, id := range feeds {
		if err := db.markConfigChange(ctx, id); err != nil {
			return changed, err
		}
	}
	return changed, nil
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
	if t.Use != aitx.UseDigest {
		all, err := db.Feeds(ctx)
		if err != nil {
			return err
		}
		rs, err := db.Recipes(ctx)
		if err != nil {
			return err
		}
		if ids := digestFeedsNaming(all, rs, name, nil); len(ids) > 0 {
			return badRequest{digestMismatch(name, t.Use, ids)}
		}
	}
	if t.Use != aitx.UseRewrite {
		feeds, recipes, err := transformRefs(ctx, db, name)
		if err != nil {
			return err
		}
		if u := usedBy(feeds, recipes); u != "" {
			return badRequest{fmt.Errorf("transform %q has use %q, but #ai runs only rewrite transforms and %s name it", name, t.Use, u)}
		}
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

// transformRefs lists what names the transform in a pipe: every feed whose
// effective pipe does (its own, or the one it inherits from its recipe), by
// id, and every recipe whose own pipe does, by name.
func transformRefs(ctx context.Context, db *DB, name string) (feeds []int, recipes []string, err error) {
	rs, err := db.Recipes(ctx)
	if err != nil {
		return nil, nil, err
	}
	all, err := db.Feeds(ctx)
	if err != nil {
		return nil, nil, err
	}
	for id, f := range all {
		if slices.Contains(mod.AITransforms(f.effective(rs).Pipe), name) {
			feeds = append(feeds, id)
		}
	}
	sort.Ints(feeds)
	for rn, r := range rs {
		if slices.Contains(mod.AITransforms(r.Pipe), name) {
			recipes = append(recipes, rn)
		}
	}
	sort.Strings(recipes)
	return feeds, recipes, nil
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
	feeds, recipes, err := transformRefs(ctx, db, name)
	if err != nil {
		return err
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
	if u := usedBy(feeds, recipes); u != "" {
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

// usedBy names transformRefs' feeds and recipes, as "feed(s) 1, 2 and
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
