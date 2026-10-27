package main

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"drr/ingest"
	"drr/mod"
)

// Command authority (D114). A pipe step whose first word is not a "#"
// built-in, and an ingest that is not a built-in, run as `/bin/sh -c` with the
// drr user's rights (mod.RunSubprocess), and that user reads drr.yaml, secrets
// and all. Who may introduce such a string is therefore decided by where the
// request comes from, not merely by who can write the store:
//
//   - a local process, the CLI or stdio `drr mcp`, runs with the operator's
//     trust and may introduce any command;
//   - a request over HTTP, the admin API under /api/ or the MCP tools at /mcp,
//     is gated only by the proxy's session cookie or a bearer token, so it may
//     use a command only when this store already holds that exact string on a
//     feed or a recipe, as an ingest or a pipe step. Anything else is a client
//     error naming the CLI command that adds it.
//
// The two HTTP mounts mark their requests (remoteCallers on /api/,
// remoteCallerMiddleware on /mcp's server); every surface that writes or runs
// an ingest or a pipe checks with refuseNewCommands. A context without the
// mark is a local caller's.

type remoteCallerKey struct{}

// withRemoteCaller marks ctx as a remote (HTTP) caller's.
func withRemoteCaller(ctx context.Context) context.Context {
	return context.WithValue(ctx, remoteCallerKey{}, true)
}

// isRemoteCaller reports whether ctx carries withRemoteCaller's mark.
func isRemoteCaller(ctx context.Context) bool {
	remote, _ := ctx.Value(remoteCallerKey{}).(bool)
	return remote
}

// remoteCallers marks every request it serves as a remote caller's: the /api/
// mount (newMuxMCP).
func remoteCallers(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r.WithContext(withRemoteCaller(r.Context())))
	})
}

// remoteCallerMiddleware marks every request an MCP server receives as a
// remote caller's: /mcp's server (mcpHTTPHandler), never stdio's.
func remoteCallerMiddleware(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		return next(withRemoteCaller(ctx), method, req)
	}
}

// ingestCommand reports whether an ingest value runs as a shell command: a
// non-empty value that is not a registered built-in (ingest.Fetch's dispatch).
func ingestCommand(s string) bool { return s != "" && !ingest.IsBuiltin(s) }

// pipeCommand reports whether a pipe step runs as a shell command: its first
// word does not start with "#" (mod's dispatch; validation refuses an unknown
// "#" token, and a blank step runs nothing).
func pipeCommand(step string) bool {
	name := mod.StepName(step)
	return name != "" && !strings.HasPrefix(name, "#")
}

// newCommandErr marks refuseNewCommands's refusal itself, as opposed to a
// store error met while reading the commands the store holds.
type newCommandErr struct{ error }

func (e newCommandErr) Unwrap() error { return e.error }

// refuseNewCommands refuses, for a remote caller, any shell command among
// ingestVal and pipe that the store does not already hold verbatim as some
// feed's or recipe's ingest or pipe step, read in db's session. The values
// are compared as they will be stored or run: a writer passes them after
// normalisation, a probe as given. cli names the command that can add one
// ("drr recipe set"); the axis's flag, -i or -p, follows it in the message.
// For a local caller, or with no command among the values, it reads nothing.
func refuseNewCommands(ctx context.Context, db *DB, cli, ingestVal string, pipe []string) error {
	if !isRemoteCaller(ctx) {
		return nil
	}
	type candidate struct{ what, flag, cmd string }
	var cands []candidate
	if ingestCommand(ingestVal) {
		cands = append(cands, candidate{"ingest", "-i", ingestVal})
	}
	for _, s := range pipe {
		if pipeCommand(s) {
			cands = append(cands, candidate{"pipe step", "-p", s})
		}
	}
	if len(cands) == 0 {
		return nil
	}
	stored, err := storedCommands(ctx, db)
	if err != nil {
		return err
	}
	for _, c := range cands {
		if !stored[c.cmd] {
			return newCommandErr{fmt.Errorf("%s %q is a new shell command: no feed or recipe in this store holds it, and over HTTP (the admin API, /mcp) only a stored command can be used; add it with the CLI (%s %s)",
				c.what, c.cmd, cli, c.flag)}
		}
	}
	return nil
}

// storedCommands is the set of every ingest and pipe step string the store
// holds on a recipe or a feed, built-ins included (they are never looked up).
func storedCommands(ctx context.Context, db *DB) (map[string]bool, error) {
	recipes, err := db.Recipes(ctx)
	if err != nil {
		return nil, err
	}
	feeds, err := db.Feeds(ctx)
	if err != nil {
		return nil, err
	}
	set := map[string]bool{}
	add := func(ingest string, pipe []string) {
		set[ingest] = true
		for _, s := range pipe {
			set[s] = true
		}
	}
	for _, r := range recipes {
		add(r.Ingest, r.Pipe)
	}
	for _, f := range feeds {
		add(f.Ingest, f.Pipe)
	}
	return set, nil
}
