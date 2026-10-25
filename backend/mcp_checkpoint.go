package main

import (
	"context"
	"time"

	"drr/engine"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The checkpoint tools (D94): a named article id a recurring summary records
// as "covered up to here". Validation lives in the engine (Tx.SetCheckpoint);
// the tools register through addTool, which passes their errors through
// mcpToolErr. Setting one bumps neither gen nor rgen, so read state is
// untouched. Nothing here writes to stdout.
//
// The descriptions state the one workflow that skips nothing (R7, final
// review): read last_id L before listing, bound every listing with
// before=L+1, page each to its end, then set the checkpoint to L. Ids are
// allocated inside SQLite's one write transaction at a time, so every id up
// to L is committed when L is read, and anything ingested meanwhile is above
// L for the next run, whatever filters each listing used.

type getCheckpointIn struct {
	Name string `json:"name,omitempty" jsonschema:"A checkpoint name (1-32 of a-z, 0-9, _ and -, starting with a letter or digit). Omit it to list every checkpoint."`
}

type checkpointOut struct {
	Name  string `json:"name" jsonschema:"The checkpoint's name."`
	ID    int64  `json:"id" jsonschema:"The article id covered up to. Pass it as drr_list_articles's after, with before = last_id+1, to list only what came later. Absent or -1: a first run, so use since, not after."`
	SetAt int64  `json:"set_at" jsonschema:"When it was set, in unix seconds."`
}

type getCheckpointOut struct {
	Checkpoints []checkpointOut `json:"checkpoints" jsonschema:"The matching checkpoints, sorted by name; empty when the given name is unknown."`
	LastID      int64           `json:"last_id" jsonschema:"The store's newest article id now (-1 on an empty store). Every article up to it is already stored; later ones get higher ids. Keep it as L: bound this summary's listings with before = L+1, and set the checkpoint to L when they are done."`
}

type setCheckpointIn struct {
	Name string `json:"name" jsonschema:"The checkpoint's name: 1-32 of a-z, 0-9, _ and -, starting with a letter or digit, e.g. daily-briefing. Created if new, overwritten if it exists."`
	ID   int64  `json:"id" jsonschema:"The last_id drr_get_checkpoint returned before this summary's listings, each listed with before = last_id+1 and paged until next_cursor was absent. Not an article id you read: with several listings, or one not paged to its end, that would skip articles. -1 starts over (nothing covered); it may not exceed the store's newest article id."`
}

type setCheckpointOut struct {
	Name       string `json:"name" jsonschema:"The checkpoint's name."`
	ID         int64  `json:"id" jsonschema:"The id now stored."`
	SetAt      int64  `json:"set_at" jsonschema:"When it was set, in unix seconds."`
	PreviousID *int64 `json:"previous_id,omitzero" jsonschema:"The id it held before; absent when the name was new."`
}

func mcpGetCheckpoint(ctx context.Context, _ *mcp.CallToolRequest, in getCheckpointIn) (*mcp.CallToolResult, getCheckpointOut, error) {
	if in.Name != "" {
		if err := engine.ValidCheckpointName(in.Name); err != nil {
			return nil, getCheckpointOut{}, rawToolErr(err)
		}
	}
	out := getCheckpointOut{Checkpoints: []checkpointOut{}}
	err := withDBCtx(ctx, false, func(ctx context.Context, db *DB) error {
		tx := db.Tx()
		all, err := tx.Checkpoints(ctx)
		if err != nil {
			return err
		}
		for _, c := range all {
			if in.Name == "" || c.Name == in.Name {
				out.Checkpoints = append(out.Checkpoints, checkpointOut{Name: c.Name, ID: c.ID, SetAt: c.At})
			}
		}
		out.LastID, err = tx.LastID(ctx)
		return err
	})
	if err != nil {
		return nil, getCheckpointOut{}, err
	}
	return nil, out, nil
}

func mcpSetCheckpoint(ctx context.Context, _ *mcp.CallToolRequest, in setCheckpointIn) (*mcp.CallToolResult, setCheckpointOut, error) {
	// A bad name is refused before the write session, so a fetch cycle
	// holding the store lock cannot turn it into "store busy". The engine
	// checks it again; its message is the one text (M4).
	if err := engine.ValidCheckpointName(in.Name); err != nil {
		return nil, setCheckpointOut{}, rawToolErr(err)
	}
	out := setCheckpointOut{Name: in.Name, ID: in.ID, SetAt: time.Now().Unix()}
	err := withDBCtx(ctx, true, func(ctx context.Context, db *DB) error {
		prev, had, err := db.Tx().SetCheckpoint(ctx, in.Name, in.ID, out.SetAt)
		if had {
			out.PreviousID = &prev.ID
		}
		return err
	})
	if err != nil {
		return nil, setCheckpointOut{}, err
	}
	return nil, out, nil
}

// addCheckpointTools registers the checkpoint tools. Annotations are stated in
// full (DestructiveHint and OpenWorldHint default to true when nil, D93).
func addCheckpointTools(s *mcp.Server) {
	addTool(s, &mcp.Tool{
		Name:        "drr_get_checkpoint",
		Title:       "Get summary checkpoints",
		Description: "Read the named checkpoints a recurring summary (e.g. a daily briefing) left, each the article id it covered up to (-1: nothing yet), plus last_id, the store's newest article id now. With name, only that checkpoint (an empty list if unknown); without, all, sorted by name. Reads only. A summary that skips nothing: (1) call this first; keep the checkpoint's id as C (none, or -1, on a first run) and last_id as L. (2) Call drr_list_articles for every listing the summary needs with after = C and before = L+1; on a first run use since (e.g. \"24h\") instead of after, since after = -1 lists the whole store. Page each listing with before = next_cursor until next_cursor is absent. (3) Only then call drr_set_checkpoint with id = L.",
		Annotations: readOnlyTool(false),
	}, mcpGetCheckpoint)

	addTool(s, &mcp.Tool{
		Name:        "drr_set_checkpoint",
		Title:       "Set a summary checkpoint",
		Description: "Record, under a name, the article id a summary covered up to, overwriting the name's earlier value (returned as previous_id when there was one). Call it last, with id = L, the last_id drr_get_checkpoint returned before the summary's listings, once every listing (each with before = L+1) was paged until next_cursor was absent. Never pass an article id you read: listings run newest first and differ by filter, so no single article marks where all of them ended. The next run lists with after = this id. -1 starts over. The id may not exceed the store's newest article id. Read state is untouched. Briefly takes the store lock; retry if busy. A #digest feed's own checkpoint is digest-<feed id> (its edition window's end and due instant): setting it marks published the feed's edition due at or before now and starts its next window after id, so the next edition is the following due instant's; a batch the feed already sent still publishes and moves the checkpoint over this value. Use it to cut a digest feed over from another digest generator once that one's last edition is out; leave it alone otherwise.",
		Annotations: &mcp.ToolAnnotations{DestructiveHint: new(true), IdempotentHint: true, OpenWorldHint: new(false)},
	}, mcpSetCheckpoint)
}
