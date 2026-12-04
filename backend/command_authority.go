package main

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"slices"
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
// Secret scopes follow the same authority (D200). A run hands each
// of its shell commands the secret scopes of its grant (the secrets axis,
// mod.SubprocessEnv), so the store decides which command sees which secrets.
// A local caller may pair any command with any scope; a remote caller may
// use only a pairing the store already makes: some recipe's run (a feed on it
// with no override of its own, so the recipe's own grant) or some feed's run
// pairs that command with that scope. An HTTP write therefore never adds a
// pairing to the store, and an HTTP probe runs a command only with scopes the
// store already gives it.
//
// The two HTTP mounts mark their requests (remoteCallers on /api/,
// remoteCallerMiddleware on /mcp's server); every surface that writes or runs
// an ingest or a pipe checks with refuseNewCommands, and every one that writes
// them or runs them under a grant checks with refuseNewGrants too (a replay
// runs under none). A context without the mark is a local caller's.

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

// newCommandErr marks a refusal itself, refuseNewCommands's or
// refuseNewGrants's, as opposed to a store error met while reading what the
// store holds.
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

// pairing is one secret scope a run grants one of its shell commands.
type pairing struct{ cmd, scope string }

// pairings returns the pairings run makes, in order: each shell command among
// its ingest and its pipe steps with each scope of its grant.
func pairings(run Recipe) []pairing {
	if len(run.Secrets) == 0 {
		return nil
	}
	var cmds []string
	if ingestCommand(run.Ingest) {
		cmds = append(cmds, run.Ingest)
	}
	for _, s := range run.Pipe {
		if pipeCommand(s) {
			cmds = append(cmds, s)
		}
	}
	out := make([]pairing, 0, len(cmds)*len(run.Secrets))
	for _, c := range cmds {
		for _, scope := range run.Secrets {
			out = append(out, pairing{c, scope})
		}
	}
	return out
}

// storeRuns returns every run a store of recipes and feeds makes, in a fixed
// order: for each recipe by name, a feed's on it with no override of its own;
// then each feed's own, by id.
func storeRuns(recipes map[string]Recipe, feeds map[int]*Feed) []Recipe {
	runs := make([]Recipe, 0, len(recipes)+len(feeds))
	for _, name := range slices.Sorted(maps.Keys(recipes)) {
		runs = append(runs, effectiveRecipe(recipes, name, Recipe{}))
	}
	for _, id := range slices.Sorted(maps.Keys(feeds)) {
		runs = append(runs, feeds[id].effective(recipes))
	}
	return runs
}

// refuseNewGrants refuses, for a remote caller, a write or a probe that would
// pair a shell command with a secret scope that no run of the store pairs it
// with (D200). runs maps the store's recipes and feeds, read in
// db's session, to the runs the store makes once the write lands, or to the
// run the probe makes; the values are compared as refuseNewCommands compares
// them. cli names the command that can grant the scope ("drr feed upd"); its
// --secrets flag follows it in the message. For a local caller it reads
// nothing.
func refuseNewGrants(ctx context.Context, db *DB, cli string, runs func(recipes map[string]Recipe, feeds map[int]*Feed) []Recipe) error {
	if !isRemoteCaller(ctx) {
		return nil
	}
	recipes, err := db.Recipes(ctx)
	if err != nil {
		return err
	}
	feeds, err := db.Feeds(ctx)
	if err != nil {
		return err
	}
	var want []pairing
	for _, run := range runs(recipes, feeds) {
		want = append(want, pairings(run)...)
	}
	if len(want) == 0 {
		return nil
	}
	held := map[pairing]bool{}
	for _, run := range storeRuns(recipes, feeds) {
		for _, p := range pairings(run) {
			held[p] = true
		}
	}
	for _, p := range want {
		if !held[p] {
			return newCommandErr{fmt.Errorf("secret scope %q is a new grant for the shell command %q: no feed or recipe in this store runs that command with that scope, and over HTTP (the admin API, /mcp) only a stored grant can be used; do it with the CLI (%s)",
				p.scope, p.cmd, cli)}
		}
	}
	return nil
}

// refuseFeedGrants is refuseNewGrants for the run of a feed that carries o
// over recipeName: a feed write (the feed as it will be stored; the store's
// other runs stay as they are) or a preview, which simulates one.
func refuseFeedGrants(ctx context.Context, db *DB, cli, recipeName string, o Recipe) error {
	return refuseNewGrants(ctx, db, cli, func(recipes map[string]Recipe, _ map[int]*Feed) []Recipe {
		return []Recipe{effectiveRecipe(recipes, recipeName, o)}
	})
}

// refuseRecipeGrants is refuseNewGrants for storing r as the recipe name. The
// write changes the run of every feed on that recipe, and for the default
// recipe the run of every other recipe and feed too (each axis falls back to
// it), so every run of the store is checked as it will be.
func refuseRecipeGrants(ctx context.Context, db *DB, cli, name string, r Recipe) error {
	return refuseNewGrants(ctx, db, cli, func(recipes map[string]Recipe, feeds map[int]*Feed) []Recipe {
		staged := maps.Clone(recipes)
		staged[name] = r
		return storeRuns(staged, feeds)
	})
}
