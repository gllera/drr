package main

import (
	"context"
	"errors"
	"fmt"

	"drr/engine"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The mark tools (D93): the reader's own marks over MCP. Each is one engine
// call in one write session, exactly as the HTTP routes in serve_marks.go run
// it, so each bumps rgen and every reader picks the change up on its next
// poll. Nothing here writes to stdout (see mcp.go).

// mcpMarkMaxIDs caps drr_mark_read's ids per call.
const mcpMarkMaxIDs = 1000

type markReadIn struct {
	IDs  []int64 `json:"ids" jsonschema:"Article ids to mark (1 to 1000). Ids with no article are ignored. Article ids come from drr_list_articles."`
	Read bool    `json:"read" jsonschema:"true marks the articles read, false marks them unread."`
}

type markReadOut struct {
	Changed int   `json:"changed" jsonschema:"How many of the articles actually flipped; ones already in the requested state are not counted."`
	RGen    int64 `json:"rgen" jsonschema:"The store's read-state generation after the write."`
}

type markLaneIn struct {
	Lane string `json:"lane" jsonschema:"The lane to mark: all, f:<feed id>, t:<tag>, w:<watch rule name>, c:<category id> (a branch and its sub-branches) or c:none (the articles in no category). Tags and rule names match exactly. The set lanes saved and search are refused."`
	Upto *int64 `json:"upto,omitzero" jsonschema:"Mark every member of the lane with an article id at or below this. Omit it to mark everything up to the newest article now."`
}

type markLaneOut struct {
	Changed int   `json:"changed" jsonschema:"How many articles flipped to read; members already read are not counted. A lane naming no feed, tag or rule marks nothing."`
	Upto    int64 `json:"upto" jsonschema:"The id bound that was applied (-1 on an empty store)."`
	RGen    int64 `json:"rgen" jsonschema:"The store's read-state generation after the write."`
}

type saveIn struct {
	ID    int64 `json:"id" jsonschema:"The article id to save or unsave."`
	Saved bool  `json:"saved" jsonschema:"true saves the article (keeping its place if already saved), false unsaves it."`
}

type saveOut struct {
	ID    int64 `json:"id" jsonschema:"The article id."`
	Saved bool  `json:"saved" jsonschema:"The saved state now."`
	RGen  int64 `json:"rgen" jsonschema:"The store's read-state generation after the write."`
}

func mcpMarkRead(ctx context.Context, _ *mcp.CallToolRequest, in markReadIn) (*mcp.CallToolResult, markReadOut, error) {
	if len(in.IDs) == 0 || len(in.IDs) > mcpMarkMaxIDs {
		return nil, markReadOut{}, fmt.Errorf("ids must hold 1 to %d article ids, got %d", mcpMarkMaxIDs, len(in.IDs))
	}
	var out markReadOut
	err := withDBCtx(ctx, true, func(ctx context.Context, db *DB) error {
		res, err := db.Tx().MarkRead(ctx, in.IDs, in.Read)
		out = markReadOut{Changed: len(res.Changed), RGen: res.RGen}
		return err
	})
	if err != nil {
		return nil, markReadOut{}, mcpToolErr("drr_mark_read", err)
	}
	return nil, out, nil
}

func mcpMarkLaneRead(ctx context.Context, _ *mcp.CallToolRequest, in markLaneIn) (*mcp.CallToolResult, markLaneOut, error) {
	lane, err := engine.ParseLane(in.Lane)
	if err == nil && !lane.Ordered() {
		err = fmt.Errorf("a lane mark takes an ordered lane (all, f:<id>, t:<tag>, w:<rule>, c:<id>, c:none), not %q", in.Lane)
	}
	if err != nil {
		return nil, markLaneOut{}, err
	}
	var out markLaneOut
	err = withDBCtx(ctx, true, func(ctx context.Context, db *DB) error {
		upto := int64(0)
		if in.Upto != nil {
			upto = *in.Upto
		} else {
			last, err := db.Tx().LastID(ctx)
			if err != nil {
				return err
			}
			upto = last
		}
		res, err := db.Tx().MarkLane(ctx, lane, upto)
		out = markLaneOut{Changed: len(res.Changed), Upto: upto, RGen: res.RGen}
		return err
	})
	if err != nil {
		return nil, markLaneOut{}, mcpToolErr("drr_mark_lane_read", err)
	}
	return nil, out, nil
}

func mcpSave(ctx context.Context, _ *mcp.CallToolRequest, in saveIn) (*mcp.CallToolResult, saveOut, error) {
	var out saveOut
	err := withDBCtx(ctx, true, func(ctx context.Context, db *DB) error {
		found, rgen, err := db.Tx().SetSaved(ctx, in.ID, in.Saved)
		if err != nil {
			return err
		}
		if in.Saved && !found {
			// Returning the error rolls the session back: nothing is written.
			return errNoRow
		}
		out = saveOut{ID: in.ID, Saved: in.Saved, RGen: rgen}
		return nil
	})
	if errors.Is(err, errNoRow) {
		return nil, saveOut{}, errNoRow
	}
	if err != nil {
		return nil, saveOut{}, mcpToolErr("drr_save", err)
	}
	return nil, out, nil
}

// addMarkTools registers the mark tools. Annotations are stated in full
// (DestructiveHint and OpenWorldHint default to true when nil, D93 decision 8).
func addMarkTools(s *mcp.Server) {
	mcp.AddTool(s, &mcp.Tool{
		Name:        "drr_mark_read",
		Title:       "Mark articles read or unread",
		Description: "Mark the given articles read or unread, exactly as the reader does: it writes the store's read state, which every reader picks up on its next poll. Takes 1 to 1000 article ids; ids with no article are ignored. Returns how many actually flipped. Briefly takes the store lock, so it can report that the store is busy mid-fetch-cycle; retry then.",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: new(false), IdempotentHint: true, OpenWorldHint: new(false)},
	}, mcpMarkRead)

	mcp.AddTool(s, &mcp.Tool{
		Name:        "drr_mark_lane_read",
		Title:       "Mark a lane read",
		Description: "Mark read every member of a lane with an article id at or below upto (default: the newest article now), exactly as the reader's mark-all does: it writes the store's read state for every reader. The lane is a token: all, f:<feed id>, t:<tag> (tags match exactly), w:<watch rule name>, c:<category id> (the branch and its sub-branches) or c:none (articles in no category); saved and search are refused. A bulk mark has no single undo (drr_mark_read can unmark chosen ids). Returns how many flipped and the upto applied. Briefly takes the store lock; retry if busy.",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: new(true), IdempotentHint: true, OpenWorldHint: new(false)},
	}, mcpMarkLaneRead)

	mcp.AddTool(s, &mcp.Tool{
		Name:        "drr_save",
		Title:       "Save or unsave an article",
		Description: "Save an article to, or unsave it from, the reader's saved list, exactly as the reader's save button does; every reader picks it up on its next poll. Saving an id with no article is an error (no article has this id) and writes nothing; unsaving an unsaved or unknown id is a no-op success. Briefly takes the store lock; retry if busy.",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: new(false), IdempotentHint: true, OpenWorldHint: new(false)},
	}, mcpSave)
}
