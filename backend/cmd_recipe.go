package main

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"

	"drr/mod"
)

// RecipeGroup holds the `drr recipe` sub-commands. Recipes are named
// {ingest, pipe} bundles that feeds reference by name; the reserved "default"
// recipe is the fallback for every feed and is edited through the same
// `recipe set` path as any other.
type RecipeGroup struct {
	Ls   RecipeLsCmd   `cmd:"" help:"List all recipes."`
	Show RecipeShowCmd `cmd:"" help:"Print one recipe."`
	Set  RecipeSetCmd  `cmd:"" help:"Add or update a recipe."`
	Rm   RecipeRmCmd   `cmd:"" help:"Remove a recipe (refuses 'default' and recipes still referenced by a feed)."`
}

// RecipeLsCmd prints the whole recipes map as JSON/YAML.
type RecipeLsCmd struct {
	formatFlag
}

func (o *RecipeLsCmd) Run() error {
	return withDB(false, func(ctx context.Context, db *DB) error {
		recipes, err := db.Recipes(ctx)
		if err != nil {
			return err
		}
		return printFormatted(o.Format, recipes)
	})
}

// RecipeShowCmd prints one recipe; errors if it does not exist.
type RecipeShowCmd struct {
	Name string `arg:"" help:"Recipe name."`
	formatFlag
}

func (o *RecipeShowCmd) Run() error {
	return withDB(false, func(ctx context.Context, db *DB) error {
		recipes, err := db.Recipes(ctx)
		if err != nil {
			return err
		}
		r, ok := recipes[o.Name]
		if !ok {
			return fmt.Errorf("recipe %q not found", o.Name)
		}
		return printFormatted(o.Format, r)
	})
}

// RecipeSetCmd upserts a recipe (a full replace): the
// stored recipe is exactly {Ingest from -i, Pipe from -p, Secrets from
// --secrets}. Pass every axis to set them all. -i "" / no -p / no --secrets
// clear that axis (inherit default).
// Note: for "default" specifically, omitting -p clears the pipeline entirely —
// there is no fallback to inherit, so feeds using the default recipe will run
// with no pipeline until -p is set.
type RecipeSetCmd struct {
	Name    string   `arg:"" help:"Recipe name. 'default' is the reserved fallback recipe."`
	Ingest  string   `short:"i" help:"Ingest strategy: built-in ('#feed', '#digest') or shell command. Empty inherits the default recipe (⇒ #feed)."`
	Pipe    []string `short:"p" sep:"none" help:"Pipeline step; repeat -p per step (not comma-separated). #default expands to the default recipe's pipe (not allowed in 'default')."`
	Secrets []string `name:"secrets" sep:"none" help:"Secret scope (drr.yaml secrets section) granted to this recipe's external commands; repeat per scope. No grant ⇒ no secrets."`
}

func (o *RecipeSetCmd) Run() error {
	return withDB(true, func(ctx context.Context, db *DB) error {
		return setRecipe(ctx, db, o.Name, o.Ingest, o.Pipe, o.Secrets)
	})
}

// RecipeRmCmd removes a recipe. Refuses to remove 'default', and refuses to
// strand feeds: a recipe still referenced by any feed errors with the
// referencing ids so the operator re-points them first.
type RecipeRmCmd struct {
	Name string `arg:"" help:"Recipe name to remove."`
}

func (o *RecipeRmCmd) Run() error {
	return withDB(true, func(ctx context.Context, db *DB) error {
		return removeRecipe(ctx, db, o.Name)
	})
}

// setRecipe upserts a recipe (full-replace), shared by `drr recipe set` and the
// PUT /api/recipes handler. filterPipe + validatePipe enforce the #default rules.
// normalizeRecipe filters and validates one recipe, returning the value to
// store. It is the recipe axis's chokepoint, the sibling of normalizeFeed and
// validateWatchRule, and it exists because recipes are the one config object
// with TWO writers: `drr recipe set` and `drr store import`. Those two had
// already drifted — the import path re-spelled the pipe and secrets checks and
// omitted validateIngest entirely, so a document carrying {"ingest":"#feeds"}
// imported clean and then dispatched as `/bin/sh -c '#feeds'` (a shell comment:
// empty stdout, hard ingest error) on every feed of that recipe, every cycle,
// with no signal at the command that introduced it.
func normalizeRecipe(name string, r Recipe, transforms map[string]string) (Recipe, error) {
	if name == "" {
		return Recipe{}, fmt.Errorf("recipe name is required")
	}
	pipe := filterPipe(r.Pipe)
	if err := validatePipe(pipe, name != defaultRecipeName); err != nil {
		return Recipe{}, err
	}
	if err := validateTransformRefs(pipe, transforms); err != nil {
		return Recipe{}, err
	}
	secrets := filterPipe(r.Secrets)
	if err := validateSecretScopes(secrets); err != nil {
		return Recipe{}, err
	}
	ingest, err := validateIngest(r.Ingest)
	if err != nil {
		return Recipe{}, err
	}
	return Recipe{Ingest: ingest, Pipe: pipe, Secrets: secrets}, nil
}

func setRecipe(ctx context.Context, db *DB, name, ingest string, pipe, secrets []string) error {
	refs, err := loadPipeRefs(ctx, db)
	if err != nil {
		return err
	}
	r, err := normalizeRecipe(name, Recipe{Ingest: ingest, Pipe: pipe, Secrets: secrets}, refs.transforms)
	if err != nil {
		return err
	}
	feeds, err := db.Feeds(ctx)
	if err != nil {
		return err
	}
	staged := maps.Clone(refs.recipes)
	staged[name] = r
	if err := stripOnePerRecipe(name, staged, feeds, nil); err != nil {
		return err
	}
	// The recipe's ingest is its feeds' ingest: a write that moves one onto or
	// off #digest must leave it a valid feed, as normalizeFeed would (D159).
	if err := digestFeedsOnRecipes(refs.recipes, staged, feeds, nil, refs.transforms); err != nil {
		return fmt.Errorf("recipe %q: %w", name, err)
	}
	// Over HTTP, only a command the store already holds (D114), run with
	// only the scopes the store already grants it (D200), on the hosts its
	// feeds already fetch with them (D202).
	return storeRecipe(ctx, db, "drr recipe set", name, r)
}

// storeRecipe is the tail both recipe writers share (setRecipe,
// applyConfigDoc), in storeFeed's order: the command check and the
// secret-scope check naming cli (D114, D200, D202), the
// sanitizer-gap warning (D115), then PutRecipe. The caller has normalized r
// (normalizeRecipe).
func storeRecipe(ctx context.Context, db *DB, cli, name string, r Recipe) error {
	if err := refuseNewCommands(ctx, db, cli, r.Ingest, r.Pipe); err != nil {
		return err
	}
	if err := refuseRecipeGrants(ctx, db, cli, name, r); err != nil {
		return err
	}
	warnRecipeSanitizeGap(name, r.Pipe) // accepted, but said (D115)
	return db.PutRecipe(ctx, name, r)
}

// removeRecipe deletes a recipe, refusing 'default' and any name still
// referenced by a feed. Shared by `drr recipe rm` and the DELETE handler.
func removeRecipe(ctx context.Context, db *DB, name string) error {
	if name == defaultRecipeName {
		return fmt.Errorf("cannot remove the reserved %q recipe", defaultRecipeName)
	}
	recipes, err := db.Recipes(ctx)
	if err != nil {
		return err
	}
	if _, ok := recipes[name]; !ok {
		return fmt.Errorf("recipe %q not found", name)
	}
	feeds, err := db.Feeds(ctx)
	if err != nil {
		return err
	}
	var refs []int
	for id, ch := range feeds {
		if ch.Recipe == name {
			refs = append(refs, id)
		}
	}
	if len(refs) > 0 {
		sort.Ints(refs)
		parts := make([]string, len(refs))
		for i, id := range refs {
			parts[i] = fmt.Sprint(id)
		}
		return fmt.Errorf("recipe %q is referenced by feed(s) %s; re-point them first", name, strings.Join(parts, ", "))
	}
	return db.DeleteRecipe(ctx, name)
}

// filterPipe trims each step and drops empty/whitespace-only entries. Returns
// nil when the result is empty so callers can use that as the "clear / inherit
// default" sentinel. Trimming matters: a whitespace-only step would otherwise
// be stored and later run as an empty `/bin/sh -c`, silently breaking a fetch.
func filterPipe(in []string) []string {
	out := make([]string, 0, len(in))
	for _, m := range in {
		if m = strings.TrimSpace(m); m != "" {
			out = append(out, m)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// validateSecretScopes rejects grant entries that could never match a drr.yaml
// scope: parseSecrets forbids '.' in scope names (it is the `drr config
// secrets.<scope>.<NAME>` lookup separator), so a '.'-carrying grant is a typo
// caught here rather than silently contributing nothing at fetch time. Scope
// EXISTENCE is deliberately not checked: recipes live in the (possibly shared)
// store while secrets are per-box drr.yaml config, so another box may define a
// scope this one lacks — that case is a fetch-time warn (mod.MissingScopes).
// Run after filterPipe (which trims and drops empty entries).
func validateSecretScopes(scopes []string) error {
	for _, s := range scopes {
		if strings.Contains(s, ".") {
			return fmt.Errorf("invalid secret scope %q: must not contain '.'", s)
		}
	}
	return nil
}

// validatePipe rejects pipeline steps that would silently break a fetch: an
// unknown "#"-prefixed token (a typo'd built-in like "#sanitise"). "#default"
// is valid only in a non-default recipe (allowDefault); the default recipe is
// what it expands to, so it forbids self-reference. Run after filterPipe.
// A pipe that leaves the sanitizer boundary open passes: that is a warning,
// which normalizeRecipe and normalizeFeed log once per write (D115,
// sanitize_boundary.go), not here, which the two-phase feed save runs twice.
func validatePipe(steps []string, allowDefault bool) error {
	// The common case — a feed with no pipe override — has nothing to check.
	if len(steps) == 0 {
		return nil
	}
	names := mod.Builtins()
	builtin := make([]string, 0, len(steps))
	for _, s := range steps {
		fields := strings.Fields(s)
		if len(fields) == 0 {
			continue
		}
		name := fields[0]
		if name == pipeDefault {
			if !allowDefault {
				return fmt.Errorf("%q is not valid inside the %q recipe (it is the default)", pipeDefault, defaultRecipeName)
			}
			// D218: the fetch expands only the exact token
			// (feed.go), so "#default x=1" would save and then fail every fetch.
			if len(fields) > 1 {
				return fmt.Errorf("%s takes no parameters", pipeDefault)
			}
			continue
		}
		if strings.HasPrefix(name, "#") && !slices.Contains(names, name) {
			return fmt.Errorf("unknown built-in module %q (known: %s)", name, strings.Join(names, ", "))
		}
		builtin = append(builtin, s)
	}
	// PARAMETERS too, not just the module name: mod.Compile parses and checks
	// every built-in's parameters, the same compile a fetch runs (D125), and
	// runs nothing. Without this `#readability timout=30s` was stored happily
	// by `drr recipe set`, `drr feed add -p`, `drr store import`, the GUI's
	// steps editor and drr_update_feed, and then failed the FETCH of every
	// feed on that recipe, every cycle, with no signal at the command that
	// introduced it.
	//
	// #default is dropped first: it is a composition token this package expands,
	// not a module, and mod has never heard of it.
	_, err := mod.Compile(builtin)
	return err
}
