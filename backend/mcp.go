package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// This file owns the MCP server registry; the tool handlers themselves live in
// mcp_tools.go, mcp_marks.go, mcp_article.go, mcp_health.go, mcp_config.go, mcp_categories.go and mcp_checkpoint.go
// (26 tools, D93, D94, D136, D140). MCP is served over stdio (`drr mcp`, cmd_mcp.go) and, when
// serve has a token file, over HTTP at /mcp (serve_mcp.go, D91).
//
// STDOUT DISCIPLINE: nothing under the MCP surface may write to os.Stdout.
// The stdio transport (`drr mcp`, cmd_mcp.go) speaks JSON-RPC on stdout, so a
// stray printJSON / fmt.Print* from a tool handler would corrupt the protocol
// stream mid-session. The HTTP transport (serve_mcp.go) does not relax this:
// the same handlers serve both, and in `serve` a stray print would land in
// the service's output instead.
// Enforced by construction: every handler returns a typed value the SDK
// marshals, and every wrapped helper (listArticles, buildOverview,
// previewURL, resolveProbe, saveFeed, runOnDemandCycle) is a value-returning
// function — the printing lives in the CLI Run() methods, which the tool layer
// never calls. Logging stays on slog (stderr).

// newMCPServer builds the drr MCP server with every tool registered. The
// version is the same ldflags-stamped `version` the CLI and the admin GUI
// report, so a client can tell which binary it is talking to.
func newMCPServer() *mcp.Server {
	s := mcp.NewServer(&mcp.Implementation{
		Name:    "drr",
		Title:   "drr — RSS reader",
		Version: version,
	}, nil)
	addMCPTools(s)
	return s
}

// msgMCPStoreBusy mirrors the admin API's 409 contract (msgLockContention) in
// the vocabulary a tool caller can act on: the store lock is held by another
// drr process — almost always the fetch loop mid-cycle — and the right move is
// to retry, not to change the arguments.
const msgMCPStoreBusy = "store busy: fetch cycle in progress; retry shortly"

// msgMCPFetchWaited is the note of a drr_fetch result whose call waited for
// another cycle of the process before running its own (D104): the time the
// call took is that cycle's too.
const msgMCPFetchWaited = "another fetch cycle was running in this process: this call waited for it to end, then ran its own"

// mcpToolErr maps an internal error to the message a tool call returns.
// Structural classification only (same discipline as writeErr): lock
// contention and cancellation get an operator-grade rewrite, a not-found
// answer (fs.ErrNotExist: an unknown feed id, an expired or unknown article)
// passes through as the caller's mistake, and everything else passes through,
// logged with the tool name (D113) — validation messages from
// normalizeFeed/listArticles/the ingest engine are already written for a human
// and need no translation.
func mcpToolErr(tool string, err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, os.ErrExist) {
		return errors.New(msgMCPStoreBusy)
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("cancelled: %w", err)
	}
	if errors.Is(err, fs.ErrNotExist) {
		return err
	}
	slog.Error("mcp tool failed", "tool", tool, "err", err)
	return err
}

// notFoundErr is a not-found answer whose message is its text alone; it
// matches fs.ErrNotExist, so mcpToolErr passes it through unlogged.
type notFoundErr string

func (e notFoundErr) Error() string { return string(e) }

func (e notFoundErr) Is(target error) bool { return target == fs.ErrNotExist }
