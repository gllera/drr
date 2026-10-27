package main

import (
	"context"
	"fmt"
	"slices"

	"drr/engine"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The watch-rule and recipe tools (D93). Each wraps the CLI's validated
// helper (validateWatchRule, removeWatchRule, setRecipe, removeRecipe), so a
// rule or recipe set here passes exactly the checks `drr watch set` and
// `drr recipe set` apply, and over /mcp the command check of a remote caller
// (D114). Each write is one withDBCtx write session.

type watchRuleOut struct {
	Name  string `json:"name" jsonschema:"The watch rule's name, also the reader's lane label."`
	Match string `json:"match" jsonschema:"The match specification, #filter syntax."`
	Since int64  `json:"since" jsonschema:"Unix time at which the rule's lane starts. Nothing before it is counted or backfilled."`
}

type listWatchRulesIn struct{}

type listWatchRulesOut struct {
	Rules []watchRuleOut `json:"rules" jsonschema:"Every watch rule, sorted by name."`
}

func mcpListWatchRules(ctx context.Context, _ *mcp.CallToolRequest, _ listWatchRulesIn) (*mcp.CallToolResult, listWatchRulesOut, error) {
	out := listWatchRulesOut{Rules: []watchRuleOut{}}
	err := withDBCtx(ctx, false, func(ctx context.Context, db *DB) error {
		rules, err := db.WatchRules(ctx)
		if err != nil {
			return err
		}
		for _, r := range rules {
			v := viewOfWatch(r)
			out.Rules = append(out.Rules, watchRuleOut(v))
		}
		return nil
	})
	if err != nil {
		return nil, listWatchRulesOut{}, err
	}
	slices.SortFunc(out.Rules, func(a, b watchRuleOut) int {
		switch {
		case a.Name < b.Name:
			return -1
		case a.Name > b.Name:
			return 1
		}
		return 0
	})
	return nil, out, nil
}

type setWatchRuleIn struct {
	Name  string `json:"name" jsonschema:"Rule name: at most 64 bytes, no whitespace, quotes or control characters. Setting an existing name replaces that rule."`
	Match string `json:"match" jsonschema:"Match conditions in #filter syntax, all of which must hold: title=/re/[i] content=/re/[i] any=/re/[i] lang=en,es min_words=N."`
}

type setWatchRuleOut struct {
	watchRuleOut
	Changed bool `json:"changed" jsonschema:"False when the identical rule already existed: nothing was written and its lane was not restarted."`
}

func mcpSetWatchRule(ctx context.Context, _ *mcp.CallToolRequest, in setWatchRuleIn) (*mcp.CallToolResult, setWatchRuleOut, error) {
	// Validated before the session, so bad input never takes the write lock.
	if err := validateWatchRule(in.Name, in.Match); err != nil {
		return nil, setWatchRuleOut{}, err
	}
	var out setWatchRuleOut
	err := withDBCtx(ctx, true, func(ctx context.Context, db *DB) error {
		changed, err := db.SetWatchRule(ctx, in.Name, in.Match)
		if err != nil {
			return err
		}
		// Read back in the same session: a removal racing the write can
		// neither hide the rule nor turn a committed write into an error.
		rules, err := db.WatchRules(ctx)
		if err != nil {
			return err
		}
		i := slices.IndexFunc(rules, func(r engine.WatchRule) bool { return r.Name == in.Name })
		if i < 0 {
			return fmt.Errorf("watch rule %q not found after setting it", in.Name)
		}
		out = setWatchRuleOut{watchRuleOut: watchRuleOut(viewOfWatch(rules[i])), Changed: changed}
		if !changed {
			return errRollback // an unchanged rule is a no-op, as in the CLI
		}
		return nil
	})
	if err != nil {
		return nil, setWatchRuleOut{}, err
	}
	return nil, out, nil
}

type removeByNameIn struct {
	Name string `json:"name" jsonschema:"The name to remove."`
}

type removedOut struct {
	Name string `json:"name" jsonschema:"The name that was removed."`
}

func mcpRemoveWatchRule(ctx context.Context, _ *mcp.CallToolRequest, in removeByNameIn) (*mcp.CallToolResult, removedOut, error) {
	err := withDBCtx(ctx, true, func(ctx context.Context, db *DB) error {
		return removeWatchRule(ctx, db, in.Name)
	})
	if err != nil {
		return nil, removedOut{}, err
	}
	return nil, removedOut(in), nil
}

type setRecipeIn struct {
	Name    string   `json:"name" jsonschema:"Recipe name. Setting an existing name replaces it entirely; the name default is the recipe every feed without its own uses."`
	Ingest  string   `json:"ingest,omitempty" jsonschema:"Ingest step: a #builtin name (#feed, #digest or #checkup), or a shell command. Omit to keep the default ingest."`
	Pipe    []string `json:"pipe,omitempty" jsonschema:"Pipeline steps in order: #builtin steps with optional params, or shell commands. Blank entries are dropped."`
	Secrets []string `json:"secrets,omitempty" jsonschema:"drr.yaml secret scopes whose vars this recipe's external commands may see: the grant exposes those secret values to its shell steps on every fetch of every feed using the recipe, unless a feed sets its own grant. Scope NAMES, never values. No grant anywhere means no secrets."`
}

type recipeOut struct {
	Name    string   `json:"name" jsonschema:"The recipe's name."`
	Ingest  string   `json:"ingest" jsonschema:"The stored ingest step; empty means the default."`
	Pipe    []string `json:"pipe" jsonschema:"The stored pipeline steps, after normalisation."`
	Secrets []string `json:"secrets" jsonschema:"The stored secret scopes."`
}

func mcpSetRecipe(ctx context.Context, _ *mcp.CallToolRequest, in setRecipeIn) (*mcp.CallToolResult, recipeOut, error) {
	out := recipeOut{Name: in.Name, Pipe: []string{}, Secrets: []string{}}
	err := withDBCtx(ctx, true, func(ctx context.Context, db *DB) error {
		if err := setRecipe(ctx, db, in.Name, in.Ingest, in.Pipe, in.Secrets); err != nil {
			return err
		}
		recipes, err := db.Recipes(ctx)
		if err != nil {
			return err
		}
		r := recipes[in.Name]
		out.Ingest = r.Ingest
		out.Pipe = append(out.Pipe, r.Pipe...)
		out.Secrets = append(out.Secrets, r.Secrets...)
		return nil
	})
	if err != nil {
		return nil, recipeOut{}, err
	}
	return nil, out, nil
}

func mcpRemoveRecipe(ctx context.Context, _ *mcp.CallToolRequest, in removeByNameIn) (*mcp.CallToolResult, removedOut, error) {
	err := withDBCtx(ctx, true, func(ctx context.Context, db *DB) error {
		return removeRecipe(ctx, db, in.Name)
	})
	if err != nil {
		return nil, removedOut{}, err
	}
	return nil, removedOut(in), nil
}

// --- AI transforms (D140) -----------------------------------------------

type transformOut struct {
	Name string `json:"name" jsonschema:"The transform's name, the one a pipe step #ai name=<name> refers to."`
	Spec string `json:"spec" jsonschema:"The stored specification, YAML: prompt, fields, template, an optional title and an optional use."`
}

type listTransformsIn struct{}

type listTransformsOut struct {
	Transforms []transformOut `json:"transforms" jsonschema:"Every stored AI transform, sorted by name."`
}

func mcpListTransforms(ctx context.Context, _ *mcp.CallToolRequest, _ listTransformsIn) (*mcp.CallToolResult, listTransformsOut, error) {
	out := listTransformsOut{Transforms: []transformOut{}}
	err := withDBCtx(ctx, false, func(ctx context.Context, db *DB) error {
		ts, err := db.Transforms(ctx)
		if err != nil {
			return err
		}
		for _, t := range ts {
			out.Transforms = append(out.Transforms, transformOut{Name: t.Name, Spec: t.Spec})
		}
		return nil
	})
	if err != nil {
		return nil, listTransformsOut{}, err
	}
	return nil, out, nil
}

type setTransformIn struct {
	Name string `json:"name" jsonschema:"Transform name: lowercase letters, digits, - and _, starting with a letter or digit, at most 64 bytes. Setting an existing name replaces it."`
	Spec string `json:"spec" jsonschema:"The specification, YAML with prompt (what to find in a post), fields (name: text|verbatim|code|link|image|bool, each optionally suffixed ?, or a list of scalar fields; only a transform with use: summary may declare code, and a code value must appear in the article with its exact spacing and line breaks) and template (the HTML the answer is rendered through), and optionally title (a plain-text template over the same answer whose one-line output, when not empty, replaces the article's title) and use (rewrite, the default: a pipe step #ai runs it and its card replaces the article; or summary: its card is the article's summary, stored beside it, and it takes no title)."`
}

func mcpSetTransform(ctx context.Context, _ *mcp.CallToolRequest, in setTransformIn) (*mcp.CallToolResult, transformOut, error) {
	err := withDBCtx(ctx, true, func(ctx context.Context, db *DB) error {
		return setTransform(ctx, db, in.Name, []byte(in.Spec))
	})
	if err != nil {
		return nil, transformOut{}, err
	}
	return nil, transformOut(in), nil
}

func mcpRemoveTransform(ctx context.Context, _ *mcp.CallToolRequest, in removeByNameIn) (*mcp.CallToolResult, removedOut, error) {
	err := withDBCtx(ctx, true, func(ctx context.Context, db *DB) error {
		return removeTransform(ctx, db, in.Name)
	})
	if err != nil {
		return nil, removedOut{}, err
	}
	return nil, removedOut(in), nil
}

// addConfigTools registers the watch-rule, recipe and AI-transform tools (D93
// decisions 7-9, D140).
func addConfigTools(s *mcp.Server) {
	addTool(s, &mcp.Tool{
		Name:        "drr_list_watch_rules",
		Title:       "List watch rules",
		Description: "List the keyword watch rules (name, match specification, and the time each rule's lane starts), sorted by name. Reads the store only — no outbound requests, nothing is modified.",
		Annotations: readOnlyTool(false),
	}, mcpListWatchRules)

	addTool(s, &mcp.Tool{
		Name:        "drr_set_watch_rule",
		Title:       "Set a watch rule",
		Description: "Add or replace a keyword watch rule. WRITES the store: a new or changed rule replaces the stored one and its lane starts now (nothing is backfilled); an identical rule is a no-op reported as changed=false. The match is validated like `drr watch set`. Briefly takes the store lock, so it can report that the store is busy mid-fetch-cycle; retry then.",
		Annotations: &mcp.ToolAnnotations{
			DestructiveHint: new(true), // overwrites a rule of the same name
			IdempotentHint:  true,
			OpenWorldHint:   new(false),
		},
	}, mcpSetWatchRule)

	addTool(s, &mcp.Tool{
		Name:        "drr_remove_watch_rule",
		Title:       "Remove a watch rule",
		Description: "Remove a watch rule and its lane. WRITES the store; an unknown name is an error. Briefly takes the store lock, so it can report that the store is busy mid-fetch-cycle; retry then.",
		Annotations: &mcp.ToolAnnotations{
			DestructiveHint: new(true),
			IdempotentHint:  false, // the second removal is an error
			OpenWorldHint:   new(false),
		},
	}, mcpRemoveWatchRule)

	addTool(s, &mcp.Tool{
		Name:        "drr_set_recipe",
		Title:       "Set a recipe",
		Description: "Add or fully replace a named processing recipe (ingest step, pipeline, secret scopes), validated like `drr recipe set`. WRITES the store. A step or ingest that does not start with # is a SHELL COMMAND that will run on every fetch of every feed using the recipe, and the recipe named `default` applies to every feed without a recipe of its own. Returns the recipe as stored. Briefly takes the store lock, so it can report that the store is busy mid-fetch-cycle; retry then. A feed-doctor fix is applied only after the operator has seen the change and the replay or preview and said yes." + mcpCommandRule,
		Annotations: &mcp.ToolAnnotations{
			DestructiveHint: new(true), // overwrites a recipe of the same name
			IdempotentHint:  true,
			OpenWorldHint:   new(false),
		},
	}, mcpSetRecipe)

	addTool(s, &mcp.Tool{
		Name:        "drr_remove_recipe",
		Title:       "Remove a recipe",
		Description: "Remove a named recipe. WRITES the store. Refuses the reserved `default` recipe and any recipe a feed still uses (re-point those feeds first); an unknown name is an error. Briefly takes the store lock, so it can report that the store is busy mid-fetch-cycle; retry then.",
		Annotations: &mcp.ToolAnnotations{
			DestructiveHint: new(true),
			IdempotentHint:  false,
			OpenWorldHint:   new(false),
		},
	}, mcpRemoveRecipe)

	addTool(s, &mcp.Tool{
		Name:        "drr_list_transforms",
		Title:       "List AI transforms",
		Description: "List the stored AI transforms (name and YAML specification), sorted by name. A transform is what a pipe step `#ai name=<name>` applies to a post. Reads the store only — no outbound requests, nothing is modified.",
		Annotations: readOnlyTool(false),
	}, mcpListTransforms)

	addTool(s, &mcp.Tool{
		Name:        "drr_set_transform",
		Title:       "Set an AI transform",
		Description: "Add or replace an AI transform, validated like `drr transform set`. WRITES the store; no model is called and nothing runs until a feed's pipe names it with `#ai name=<name>`. An identical spec is a no-op. Briefly takes the store lock, so it can report that the store is busy mid-fetch-cycle; retry then.",
		Annotations: &mcp.ToolAnnotations{
			DestructiveHint: new(true), // overwrites a transform of the same name
			IdempotentHint:  true,
			OpenWorldHint:   new(false),
		},
	}, mcpSetTransform)

	addTool(s, &mcp.Tool{
		Name:        "drr_remove_transform",
		Title:       "Remove an AI transform",
		Description: "Remove an AI transform. WRITES the store. Refuses one a feed's pipe or a recipe still names (change those first); an unknown name is an error. Briefly takes the store lock, so it can report that the store is busy mid-fetch-cycle; retry then.",
		Annotations: &mcp.ToolAnnotations{
			DestructiveHint: new(true),
			IdempotentHint:  false,
			OpenWorldHint:   new(false),
		},
	}, mcpRemoveTransform)
}
