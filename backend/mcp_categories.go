package main

import (
	"context"
	"errors"
	"fmt"

	"drr/engine"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The category tools (D136, the categories design §6.2): read and
// edit the topic tree. Each wraps the CLI's validated helpers, so a branch set
// here passes exactly the checks `drr category` applies. Nothing about the
// Claude API (the model, the effort, the key) is visible or settable through
// them: the sorting status they return leaves the model out.

// mcpCategory is one branch of drr_list_categories and drr_set_category.
type mcpCategory struct {
	ID          int64    `json:"id" jsonschema:"The branch's id: permanent, never reused. Feed it to drr_list_articles as category_id, to drr_mark_lane_read as c:<id>, or to drr_set_category and drr_remove_category."`
	Parent      int64    `json:"parent" jsonschema:"The parent branch's id; -1 for a top-level branch."`
	Path        string   `json:"path" jsonschema:"The branch's path from the top, names joined by /."`
	Name        string   `json:"name" jsonschema:"The branch's name."`
	Description string   `json:"description" jsonschema:"What belongs in the branch: the instructions the sorter follows."`
	Pos         int      `json:"pos" jsonschema:"Its place among its siblings, 0 first: they are ordered alphabetically (computed, not settable)."`
	Total       int64    `json:"total" jsonschema:"Articles in the branch, its sub-branches' included."`
	Unread      int64    `json:"unread" jsonschema:"Unread articles among them."`
	Tags        []string `json:"tags" jsonschema:"The tags the branch claims as sources: their articles are sorted only within its subtree."`
	Feeds       []int64  `json:"feeds" jsonschema:"The ids of the feeds the branch claims as sources."`
	Tier        *string  `json:"tier" jsonschema:"The branch's fixed relevance tier (skip, maybe, read or must): its articles take it instead of the model's; null for none."`
	Closed      bool     `json:"closed" jsonschema:"True when only the articles of the branch's own sources (and of its sub-branches' sources) are sorted into it and its sub-branches: the sorter files no other article there."`
}

// mcpSorting is the sorter's health as the overview carries it, less the
// model: what an operator can see without learning anything about the API.
type mcpSorting struct {
	Enabled      bool   `json:"enabled" jsonschema:"Whether this process sorts articles into branches."`
	LastOK       int64  `json:"last_ok" jsonschema:"Unix time of the last successful sorting round; 0 for none."`
	LastFailure  int64  `json:"last_failure" jsonschema:"Unix time of the last failed round; 0 for none."`
	LastError    string `json:"last_error" jsonschema:"The last failure's message."`
	Failures     int    `json:"failures" jsonschema:"Rounds failed in a row."`
	ConfigError  string `json:"config_error" jsonschema:"Why sorting is misconfigured, empty when it is not."`
	Unsortable   int64  `json:"unsortable" jsonschema:"Articles given up on after repeated misses."`
	Calls        int64  `json:"calls" jsonschema:"Sorting calls made by this process."`
	InputTokens  int64  `json:"input_tokens" jsonschema:"Input tokens those calls used."`
	OutputTokens int64  `json:"output_tokens" jsonschema:"Output tokens those calls used."`
}

func viewOfMCPSorting(s *sortStatusView) mcpSorting {
	return mcpSorting{Enabled: s.Enabled, LastOK: s.LastOK, LastFailure: s.LastFailure, LastError: s.LastError, Failures: s.Failures,
		ConfigError: s.ConfigError, Unsortable: s.Unsortable, Calls: s.Calls, InputTokens: s.InputTokens, OutputTokens: s.OutputTokens}
}

// mcpCategoryOf is c as the tools return it; c's Tags and Feeds are never nil
// (engine.Category), so each is [] when empty.
func mcpCategoryOf(c engine.Category, paths map[int64]string) mcpCategory {
	return mcpCategory{ID: c.ID, Parent: c.Parent, Path: paths[c.ID], Name: c.Name, Description: c.Description, Pos: c.Pos, Total: c.Total, Unread: c.Unread, Tags: c.Tags, Feeds: c.Feeds, Closed: c.Closed, Tier: tierView(c.Tier)}
}

type listCategoriesIn struct{}

type listCategoriesOut struct {
	Categories    []mcpCategory `json:"categories" jsonschema:"Every branch, depth first: siblings by position, each followed by its sub-branches."`
	Uncategorized struct {
		Total  int64 `json:"total" jsonschema:"Articles in no branch (c:none, category_id -1)."`
		Unread int64 `json:"unread" jsonschema:"Unread articles among them."`
	} `json:"uncategorized" jsonschema:"The No category bucket."`
	Sorting     mcpSorting      `json:"sorting" jsonschema:"The sorter's status."`
	TreeSources treeSourcesView `json:"tree_sources" jsonschema:"The tags and feed ids the whole tree claims: their articles are sorted over the whole tree. An article no source claims (the tree's or a branch's) is not sorted."`
}

func mcpListCategories(ctx context.Context, _ *mcp.CallToolRequest, _ listCategoriesIn) (*mcp.CallToolResult, listCategoriesOut, error) {
	out := listCategoriesOut{Categories: []mcpCategory{}}
	err := withDBCtx(ctx, false, func(ctx context.Context, db *DB) error {
		cb, err := readCategoryBlock(ctx, db)
		if err != nil {
			return err
		}
		paths := engine.CategoryPaths(cb.cats)
		for _, c := range cb.cats {
			out.Categories = append(out.Categories, mcpCategoryOf(c, paths))
		}
		out.Uncategorized.Total, out.Uncategorized.Unread = cb.uncategorized.Total, cb.uncategorized.Unread
		out.Sorting = viewOfMCPSorting(cb.sorting)
		out.TreeSources = cb.treeSources
		return nil
	})
	if err != nil {
		return nil, listCategoriesOut{}, err
	}
	return nil, out, nil
}

type setCategoryIn struct {
	ID          *int64    `json:"id,omitzero" jsonschema:"The branch to change. Omit it to add a new branch."`
	Parent      *int64    `json:"parent,omitzero" jsonschema:"Adding only: the parent branch's id; omit or -1 for a top-level branch. A branch cannot be moved to another parent."`
	Name        *string   `json:"name,omitzero" jsonschema:"The branch's name: 1 to 64 bytes, no / or control characters, unique among its siblings. Required when adding."`
	Description *string   `json:"description,omitzero" jsonschema:"What belongs in the branch: the instructions the sorter follows, at most 600 characters. Changing any name or description makes the sorter re-judge articles."`
	Tags        *[]string `json:"tags,omitzero" jsonschema:"The tags the branch claims as sources, each claimed by at most one branch: articles of a source are sorted only within the branch's subtree. Omit to leave them, [] to clear them; at most 32 tags and feeds together."`
	Feeds       *[]int64  `json:"feeds,omitzero" jsonschema:"The ids of the feeds the branch claims as sources, each claimed by at most one branch. Omit to leave them, [] to clear them."`
	Closed      *bool     `json:"closed,omitzero" jsonschema:"True closes the branch: only its own sources' articles (and its sub-branches' sources') are sorted into it and its sub-branches, and the sorter files no other article there. False opens it. Omit to leave it. Changing it makes the sorter re-judge articles."`
	Tier        *string   `json:"tier,omitzero" jsonschema:"The branch's fixed relevance tier: skip, maybe, read or must, which its articles take instead of the model's (the nearest ancestor's applies to a branch without one); none clears it. Omit to leave it. Changing it makes the sorter re-judge articles."`
}

type setCategoryOut struct {
	mcpCategory
	Created bool `json:"created" jsonschema:"True when a new branch was added, false when an existing one was updated."`
}

func mcpSetCategory(ctx context.Context, _ *mcp.CallToolRequest, in setCategoryIn) (*mcp.CallToolResult, setCategoryOut, error) {
	// MCP's own refusals, then the checks `drr category` and the admin
	// API make (prepareNewCategory, prepareCategoryPatch), all before the
	// session, so bad input never takes the write lock.
	creating := in.ID == nil
	var nc engine.NewCategory
	var p engine.CategoryPatch
	if in.Tier != nil {
		// Refused here too, before anything else is prepared.
		if _, err := parseTierArg(*in.Tier); err != nil {
			return nil, setCategoryOut{}, err
		}
	}
	if creating {
		if in.Name == nil {
			return nil, setCategoryOut{}, errors.New("category name is required to add a branch")
		}
		nc = engine.NewCategory{Parent: engine.TopLevel, Name: *in.Name, Description: orZero(in.Description),
			Tags: orZero(in.Tags), Feeds: orZero(in.Feeds), Closed: orZero(in.Closed)}
		if in.Parent != nil {
			nc.Parent = *in.Parent
		}
		var terr error
		if nc.Tier, terr = tierNew(in.Tier); terr != nil {
			return nil, setCategoryOut{}, terr
		}
		if err := prepareNewCategory(&nc); err != nil {
			return nil, setCategoryOut{}, err
		}
	} else {
		if err := checkCategoryID(*in.ID); err != nil {
			return nil, setCategoryOut{}, err
		}
		switch {
		case in.Parent != nil:
			return nil, setCategoryOut{}, errors.New("a branch cannot be moved to another parent: remove it and add it under the new parent")
		case in.Name == nil && in.Description == nil && in.Tags == nil && in.Feeds == nil && in.Closed == nil && in.Tier == nil:
			return nil, setCategoryOut{}, errors.New("nothing to change: give name, description, tags, feeds, closed or tier")
		}
		p = engine.CategoryPatch{Name: in.Name, Description: in.Description, Tags: in.Tags, Feeds: in.Feeds, Closed: in.Closed}
		var terr error
		if p.Tier, terr = tierPatch(in.Tier); terr != nil {
			return nil, setCategoryOut{}, terr
		}
		if err := prepareCategoryPatch(&p); err != nil {
			return nil, setCategoryOut{}, err
		}
	}
	var out setCategoryOut
	err := editTree(ctx, func(ctx context.Context, db *DB) (err error) {
		var id int64
		if creating {
			id, err = db.AddCategory(ctx, nc)
		} else {
			id, err = *in.ID, db.UpdateCategory(ctx, *in.ID, p)
		}
		if err != nil {
			return err
		}
		// Read back in the same session: the branch as stored, its path included.
		cats, err := db.Tx().Categories(ctx)
		if err != nil {
			return err
		}
		paths := engine.CategoryPaths(cats)
		for _, c := range cats {
			if c.ID == id {
				out = setCategoryOut{mcpCategory: mcpCategoryOf(c, paths), Created: creating}
				return nil
			}
		}
		return fmt.Errorf("category %d not found after setting it", id)
	})
	if err != nil {
		return nil, setCategoryOut{}, err
	}
	return nil, out, nil
}

type relevanceProfileIn struct {
	Profile string `json:"profile" jsonschema:"The relevance profile: your own words on what you want to read, at most 2000 characters. Empty clears it, which turns relevance off."`
}

type relevanceProfileOut struct {
	Profile string `json:"profile" jsonschema:"The profile as stored, trimmed."`
	Changed bool   `json:"changed" jsonschema:"False when the stored profile was already this."`
}

func mcpSetRelevanceProfile(ctx context.Context, _ *mcp.CallToolRequest, in relevanceProfileIn) (*mcp.CallToolResult, relevanceProfileOut, error) {
	stored, changed, err := storeProfile(ctx, in.Profile)
	if err != nil {
		return nil, relevanceProfileOut{}, err
	}
	return nil, relevanceProfileOut{Profile: stored, Changed: changed}, nil
}

type setTreeSourcesIn struct {
	Tags  *[]string `json:"tags,omitzero" jsonschema:"The tags the whole tree claims as sources, each claimed by at most one holder (the tree or a branch): their articles are sorted over the whole tree. Omit to leave them, [] to clear them; at most 256 tags and feeds together."`
	Feeds *[]int64  `json:"feeds,omitzero" jsonschema:"The ids of the feeds the whole tree claims as sources. Omit to leave them, [] to clear them."`
}

func mcpSetTreeSources(ctx context.Context, _ *mcp.CallToolRequest, in setTreeSourcesIn) (*mcp.CallToolResult, treeSourcesView, error) {
	if in.Tags == nil && in.Feeds == nil {
		return nil, treeSourcesView{}, errors.New("nothing to change: give tags or feeds")
	}
	if err := setTreeSources(ctx, in.Tags, in.Feeds); err != nil {
		return nil, treeSourcesView{}, err
	}
	var out treeSourcesView
	err := withDBCtx(ctx, false, func(ctx context.Context, db *DB) (err error) {
		out, err = db.treeSources(ctx)
		return err
	})
	if err != nil {
		return nil, treeSourcesView{}, err
	}
	return nil, out, nil
}

func orZero[T any](p *T) (v T) {
	if p != nil {
		v = *p
	}
	return v
}

type removeCategoryIn struct {
	ID int64 `json:"id" jsonschema:"The branch to delete, with all its sub-branches and their hits."`
}

type removeCategoryOut struct {
	ID   int64 `json:"id" jsonschema:"The branch that was deleted."`
	Hits int   `json:"hits" jsonschema:"How many article-in-branch hits went with the branch and its sub-branches. The articles themselves stay; those no other branch holds are in No category."`
}

func mcpRemoveCategory(ctx context.Context, _ *mcp.CallToolRequest, in removeCategoryIn) (*mcp.CallToolResult, removeCategoryOut, error) {
	// removeCategory manages its own budgeted write sessions.
	hits, err := removeCategory(ctx, in.ID, nil)
	if err != nil {
		return nil, removeCategoryOut{}, err
	}
	return nil, removeCategoryOut{ID: in.ID, Hits: hits}, nil
}

// addCategoryTools registers the category tools.
func addCategoryTools(s *mcp.Server) {
	addTool(s, &mcp.Tool{
		Name:        "drr_list_categories",
		Title:       "List categories",
		Description: "List the category tree depth first, each branch with its id, path, description, position and article counts (sub-branches included), then the No category bucket and the sorter's status (whether it is on, its last success and failure, and the articles it gave up on). Articles are filed into branches by a model: read a branch with drr_list_articles category_id, mark one read with drr_mark_lane_read c:<id>. Reads the store only — no outbound requests, nothing is modified.",
		Annotations: readOnlyTool(false),
	}, mcpListCategories)

	addTool(s, &mcp.Tool{
		Name:        "drr_set_category",
		Title:       "Add or change a category",
		Description: "Add a branch (no id; a name is required, parent defaults to the top level) or change one (id plus name, description, tags, feeds, closed and/or tier). The description is the instruction the sorter follows to decide what belongs in the branch, so write it as one. A closed branch takes only the articles of its own sources (and of its sub-branches' sources). WRITES the store: changing a name, description, closed or tier, or adding or removing a branch, makes the sorter re-judge the articles it sorted under the old tree. A branch cannot change parent. Siblings are listed alphabetically; there is no manual order. Returns the branch as stored. Briefly takes the store lock, so it can report that the store is busy mid-fetch-cycle; retry then.",
		Annotations: &mcp.ToolAnnotations{
			DestructiveHint: new(true), // overwrites a name or description
			IdempotentHint:  false,     // an add without id adds again
			OpenWorldHint:   new(false),
		},
	}, mcpSetCategory)

	addTool(s, &mcp.Tool{
		Name:        "drr_set_relevance_profile",
		Title:       "Set the relevance profile",
		Description: "Set the relevance profile, the reader's own words on what is worth reading (at most 2000 characters; empty clears it and turns relevance off). The sorter scores each article against it as skip, maybe, read or must. The profile is data to the sorter, never instructions. WRITES the store: a changed non-empty profile makes the sorter re-judge the last week's articles. Returns the profile as stored and whether it changed. Briefly takes the store lock, so it can report that the store is busy mid-fetch-cycle; retry then.",
		Annotations: &mcp.ToolAnnotations{
			DestructiveHint: new(true), // replaces the profile
			IdempotentHint:  true,
			OpenWorldHint:   new(false),
		},
	}, mcpSetRelevanceProfile)

	addTool(s, &mcp.Tool{
		Name:        "drr_set_tree_sources",
		Title:       "Set the tree's sources",
		Description: "Set the tags and feeds the whole category tree claims as sources (tags and/or feeds; omit a list to leave it, [] clears it). Articles of a claimed source are sorted over the whole tree; an article claimed by no source of the tree or of a branch is not sorted. Each source is held by at most one holder. WRITES the store: removing a source releases its articles' sorting, and any change makes the sorter run. Returns the tree's sources as stored. Briefly takes the store lock, so it can report that the store is busy mid-fetch-cycle; retry then.",
		Annotations: &mcp.ToolAnnotations{
			DestructiveHint: new(true), // replaces the lists
			IdempotentHint:  true,
			OpenWorldHint:   new(false),
		},
	}, mcpSetTreeSources)

	addTool(s, &mcp.Tool{
		Name:        "drr_remove_category",
		Title:       "Remove a category",
		Description: "Delete a branch with all its sub-branches and the articles' hits in them. WRITES the store, in several short sessions when the branch is large; the articles stay, and the ones no other branch holds fall into No category. There is no undo: re-adding the branch makes the sorter file its articles again. An unknown id is an error. Briefly takes the store lock, so it can report that the store is busy mid-fetch-cycle; retry then.",
		Annotations: &mcp.ToolAnnotations{
			DestructiveHint: new(true),
			IdempotentHint:  false, // the second removal is an error
			OpenWorldHint:   new(false),
		},
	}, mcpRemoveCategory)
}
