package main

import (
	"context"
	"errors"
	"fmt"

	"drr/engine"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The category tools (D136, the categories design §6.2): read and
// edit the topic tree. Each wraps Task 9's validated helpers, so a branch set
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

func mcpCategoryOf(c engine.Category, paths map[int64]string) mcpCategory {
	return mcpCategory{ID: c.ID, Parent: c.Parent, Path: paths[c.ID], Name: c.Name, Description: c.Description, Pos: c.Pos, Total: c.Total, Unread: c.Unread, Tags: nonNil(c.Tags), Feeds: nonNil(c.Feeds), Closed: c.Closed}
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
		cats, err := db.Categories(ctx)
		if err != nil {
			return err
		}
		paths := engine.CategoryPaths(cats)
		for _, c := range cats {
			out.Categories = append(out.Categories, mcpCategoryOf(c, paths))
		}
		if out.Uncategorized.Total, out.Uncategorized.Unread, err = db.tx.Uncategorized(ctx); err != nil {
			return err
		}
		s, err := viewOfSorting(ctx, db)
		if err != nil {
			return err
		}
		out.Sorting = viewOfMCPSorting(s)
		tags, feeds, err := db.RootSources(ctx)
		if err != nil {
			return err
		}
		out.TreeSources = treeSourcesView{Tags: nonNil(tags), Feeds: nonNil(feeds)}
		return nil
	})
	if err != nil {
		return nil, listCategoriesOut{}, mcpToolErr("drr_list_categories", err)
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
}

type setCategoryOut struct {
	mcpCategory
	Created bool `json:"created" jsonschema:"True when a new branch was added, false when an existing one was updated."`
}

func mcpSetCategory(ctx context.Context, _ *mcp.CallToolRequest, in setCategoryIn) (*mcp.CallToolResult, setCategoryOut, error) {
	fail := func(err error) (*mcp.CallToolResult, setCategoryOut, error) {
		return nil, setCategoryOut{}, mcpToolErr("drr_set_category", err)
	}
	// Validated before the session, so bad input never takes the write lock.
	var name, desc *string
	if in.Name != nil {
		n, _ := cleanCategory(*in.Name, "")
		name = &n
	}
	if in.Description != nil {
		_, d := cleanCategory("", *in.Description)
		desc = &d
	}
	creating := in.ID == nil
	if !creating && *in.ID < 0 {
		return fail(errors.New(msgNegativeCategoryID))
	}
	switch {
	case creating:
		if name == nil {
			return fail(errors.New("category name is required to add a branch"))
		}
		if err := validateCategory(*name, orZero(desc)); err != nil {
			return fail(err)
		}
	default:
		if in.Parent != nil {
			return fail(errors.New("a branch cannot be moved to another parent: remove it and add it under the new parent"))
		}
		if name == nil && desc == nil && in.Tags == nil && in.Feeds == nil && in.Closed == nil {
			return fail(errors.New("nothing to change: give name, description, tags, feeds or closed"))
		}
		if name != nil {
			if err := validateCategoryName(*name); err != nil {
				return fail(err)
			}
		}
		if desc != nil {
			if err := validateCategoryDescription(*desc); err != nil {
				return fail(err)
			}
		}
	}
	if in.Tags != nil {
		if err := validateCategorySources(*in.Tags); err != nil {
			return fail(err)
		}
	}
	var out setCategoryOut
	err := withDBCtx(ctx, true, func(ctx context.Context, db *DB) error {
		var id int64
		if creating {
			parent := engine.TopLevel
			if in.Parent != nil {
				parent = *in.Parent
			}
			var err error
			if id, err = db.tx.AddCategory(ctx, engine.NewCategory{Parent: parent, Name: *name, Description: orZero(desc), Tags: orZero(in.Tags), Feeds: orZero(in.Feeds), Closed: orZero(in.Closed)}); err != nil {
				return sourceRefusal(err)
			}
		} else {
			id = *in.ID
			if _, err := db.tx.UpdateCategory(ctx, id, engine.CategoryPatch{Name: name, Description: desc, Tags: in.Tags, Feeds: in.Feeds, Closed: in.Closed}); err != nil {
				return sourceRefusal(err)
			}
		}
		// Read back in the same session: the branch as stored, its path included.
		cats, err := db.Categories(ctx)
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
		return fail(err)
	}
	// As the admin routes do: a changed tree makes the window's articles
	// candidates again, so the re-sort starts now, not at the next cycle.
	kickSorter()
	return nil, out, nil
}

type setTreeSourcesIn struct {
	Tags  *[]string `json:"tags,omitzero" jsonschema:"The tags the whole tree claims as sources, each claimed by at most one holder (the tree or a branch): their articles are sorted over the whole tree. Omit to leave them, [] to clear them; at most 256 tags and feeds together."`
	Feeds *[]int64  `json:"feeds,omitzero" jsonschema:"The ids of the feeds the whole tree claims as sources. Omit to leave them, [] to clear them."`
}

func mcpSetTreeSources(ctx context.Context, _ *mcp.CallToolRequest, in setTreeSourcesIn) (*mcp.CallToolResult, treeSourcesView, error) {
	fail := func(err error) (*mcp.CallToolResult, treeSourcesView, error) {
		return nil, treeSourcesView{}, mcpToolErr("drr_set_tree_sources", err)
	}
	if in.Tags == nil && in.Feeds == nil {
		return fail(errors.New("nothing to change: give tags or feeds"))
	}
	if err := setTreeSources(ctx, in.Tags, in.Feeds); err != nil {
		return fail(err)
	}
	var out treeSourcesView
	err := withDBCtx(ctx, false, func(ctx context.Context, db *DB) error {
		tags, feeds, err := db.RootSources(ctx)
		out = treeSourcesView{Tags: nonNil(tags), Feeds: nonNil(feeds)}
		return err
	})
	if err != nil {
		return fail(err)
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
	if in.ID < 0 {
		return nil, removeCategoryOut{}, mcpToolErr("drr_remove_category", errors.New(msgNegativeCategoryID))
	}
	// removeCategory manages its own budgeted write sessions.
	hits, err := removeCategory(ctx, in.ID)
	if err != nil {
		return nil, removeCategoryOut{}, mcpToolErr("drr_remove_category", err)
	}
	kickSorter()
	return nil, removeCategoryOut{ID: in.ID, Hits: hits}, nil
}

// addCategoryTools registers the category tools.
func addCategoryTools(s *mcp.Server) {
	mcp.AddTool(s, &mcp.Tool{
		Name:        "drr_list_categories",
		Title:       "List categories",
		Description: "List the category tree depth first, each branch with its id, path, description, position and article counts (sub-branches included), then the No category bucket and the sorter's status (whether it is on, its last success and failure, and the articles it gave up on). Articles are filed into branches by a model: read a branch with drr_list_articles category_id, mark one read with drr_mark_lane_read c:<id>. Reads the store only — no outbound requests, nothing is modified.",
		Annotations: readOnlyTool(false),
	}, mcpListCategories)

	mcp.AddTool(s, &mcp.Tool{
		Name:        "drr_set_category",
		Title:       "Add or change a category",
		Description: "Add a branch (no id; a name is required, parent defaults to the top level) or change one (id plus name, description, tags, feeds and/or closed). The description is the instruction the sorter follows to decide what belongs in the branch, so write it as one. A closed branch takes only the articles of its own sources (and of its sub-branches' sources). WRITES the store: changing a name, description or closed, or adding or removing a branch, makes the sorter re-judge the articles it sorted under the old tree. A branch cannot change parent. Siblings are listed alphabetically; there is no manual order. Returns the branch as stored. Briefly takes the store lock, so it can report that the store is busy mid-fetch-cycle; retry then.",
		Annotations: &mcp.ToolAnnotations{
			DestructiveHint: new(true), // overwrites a name or description
			IdempotentHint:  false,     // an add without id adds again
			OpenWorldHint:   new(false),
		},
	}, mcpSetCategory)

	mcp.AddTool(s, &mcp.Tool{
		Name:        "drr_set_tree_sources",
		Title:       "Set the tree's sources",
		Description: "Set the tags and feeds the whole category tree claims as sources (tags and/or feeds; omit a list to leave it, [] clears it). Articles of a claimed source are sorted over the whole tree; an article claimed by no source of the tree or of a branch is not sorted. Each source is held by at most one holder. WRITES the store: removing a source releases its articles' sorting, and any change makes the sorter run. Returns the tree's sources as stored. Briefly takes the store lock, so it can report that the store is busy mid-fetch-cycle; retry then.",
		Annotations: &mcp.ToolAnnotations{
			DestructiveHint: new(true), // replaces the lists
			IdempotentHint:  true,
			OpenWorldHint:   new(false),
		},
	}, mcpSetTreeSources)

	mcp.AddTool(s, &mcp.Tool{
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
