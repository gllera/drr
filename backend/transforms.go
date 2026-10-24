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
// changed. The session commits when its function returns nil.
func (db *DB) PutTransform(ctx context.Context, name, spec string) (bool, error) {
	return db.Tx().PutTransform(ctx, name, spec)
}

// DeleteTransform removes a transform; an unknown name is fs.ErrNotExist.
func (db *DB) DeleteTransform(ctx context.Context, name string) error {
	return db.Tx().DeleteTransform(ctx, name)
}

// setTransform validates and upserts. A spec aitx.Parse refuses is a
// badRequest (errValidation, exit 4) that names the field; an unchanged one is
// a no-op, so the session rolls back (errRollback), as setWatchRule does.
func setTransform(ctx context.Context, db *DB, name string, spec []byte) error {
	if _, err := aitx.Parse(name, spec); err != nil {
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
		eff := effectiveRecipe(rs, f.Recipe, Recipe{Ingest: f.Ingest, Pipe: f.Pipe, Secrets: f.Secrets})
		if slices.Contains(mod.AITransforms(eff.Pipe), name) {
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
	if len(used) > 0 {
		return fmt.Errorf("transform %q is used by %s; remove it from their pipes first", name, strings.Join(used, " and "))
	}
	if err := db.DeleteTransform(ctx, name); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("transform %q not found", name)
		}
		return err
	}
	return nil
}

// pipeRefs is what a pipe may name: the recipes a feed can use and the
// transforms an #ai step can run (D140).
type pipeRefs struct {
	recipes    map[string]Recipe
	transforms map[string]bool
}

// loadPipeRefs reads the stored recipes and transform names, inside the
// caller's session.
func loadPipeRefs(ctx context.Context, db *DB) (pipeRefs, error) {
	recipes, err := db.Recipes(ctx)
	if err != nil {
		return pipeRefs{}, err
	}
	ts, err := db.Transforms(ctx)
	if err != nil {
		return pipeRefs{}, err
	}
	names := make(map[string]bool, len(ts))
	for _, t := range ts {
		names[t.Name] = true
	}
	return pipeRefs{recipes: recipes, transforms: names}, nil
}

// validateTransformRefs refuses a pipe whose #ai step names a transform not in
// transforms. Run after validatePipe, so every #ai token parses.
func validateTransformRefs(pipe []string, transforms map[string]bool) error {
	for _, tok := range pipe {
		step, p, err := mod.ParseStep(tok)
		if err != nil || step != mod.AIStep {
			continue
		}
		if name := p["name"]; !transforms[name] {
			return fmt.Errorf("pipe step %q: no transform %q (drr transform ls)", strings.TrimSpace(tok), name)
		}
	}
	return nil
}
