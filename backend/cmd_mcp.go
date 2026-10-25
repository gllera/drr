package main

import (
	"context"
	"errors"
	"os"
	"os/signal"
	"syscall"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// McpCmd serves the MCP tool set over stdio (`drr serve` serves it over HTTP
// with a token file, serve_mcp.go, D91): a locally-spawned client (`claude mcp add drr -- drr mcp`, or remotely
// `ssh host drr mcp`) owns the process lifetime and speaks JSON-RPC on the pipe.
//
// STDOUT DISCIPLINE (the invariant this command depends on): stdout IS the
// protocol stream here, so nothing on the tool path may write to it. Verified
// by construction rather than by convention:
//   - slog goes to stderr — main() routes the default log handler through
//     `status` (progress.go), which wraps os.Stderr;
//   - the fetch status line is stderr-only and no-ops entirely when stderr is
//     not a terminal (statusLine.tty), which it never is under a client's pipe;
//   - `printJSON` and the CLI banners live in command Run() methods that the
//     tool handlers never call (they wrap the value-returning helpers instead —
//     see mcp.go);
//   - external ingest/mod/asset commands have their stdout CAPTURED
//     (mod.RunSubprocess / mod.RunCommandTimeout) and only their stderr is
//     passed through;
//   - the MCP SDK's own logger defaults to slog.DiscardHandler.
//
// A tool handler must therefore never call printJSON or fmt.Print*; the same
// handlers serve /mcp, so the rule holds for both transports.
type McpCmd struct {
	Cycle cycleFlags `embed:"" group:"Fetch-cycle flags:"`
	Net   netFlags   `embed:"" group:"Network flags:"`
	// AI runs the #ai steps of drr_fetch and drr_preview_feed (D140).
	AI      aiFlags      `embed:"" group:"AI transform flags:"`
	Summary summaryFlags `embed:"" group:"Article summary flags:"`
	Digest  digestFlags  `embed:"" group:"Daily digest flags:"`

	// excludeFilter: the feeds drr_fetch never fetches in this process (D13),
	// from the same DRR_FETCH_EXCLUDE_FEED/_TAG env as the loop.
	excludeFilter
}

func (o *McpCmd) Run() error {
	if err := installAI(o.AI); err != nil {
		return err
	}
	if err := installSummary(o.AI, o.Summary); err != nil {
		return err
	}
	if err := installDigest(o.AI, o.Digest); err != nil {
		return err
	}
	defer logAIUsage()
	fetchExclusions = o.excludeFilter
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// drr_fetch's cycles shut down with the session, as serve's do (D104):
	// a signal, or the client closing the pipe, gives the cycle in flight the
	// loop's grace, and Run waits for it before main closes the store.
	fetchCycles.setStop(ctx)
	err := newMCPServer().Run(ctx, &mcp.StdioTransport{})
	stop()
	fetchCycles.drain()
	// Run returns ctx.Err() when the signal context fires: that is the client
	// (or the operator) asking the session to end, not a failure — reporting it
	// would exit non-zero on every clean Ctrl-C/SIGTERM.
	if errors.Is(err, context.Canceled) {
		return nil
	}
	return err
}
