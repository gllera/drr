package main

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// D114: command authority. Over HTTP — the admin API under /api/ and the
// MCP tools at /mcp — a write or a probe may use a shell command (a pipe step
// or an ingest that is not a "#" built-in) only when this store already holds
// that exact string on a feed or a recipe. The CLI and stdio `drr mcp`, local
// processes with the operator's trust, may introduce one.

// newCommands returns a fresh ingest command and pipe step that each leave a
// marker file when they run, and the markers' paths. The ingest answers an
// empty item list and the step passes its item through, so either is a valid
// command once it is allowed to run.
func newCommands(t *testing.T) (ingest, step, ingestRan, stepRan string) {
	t.Helper()
	dir := t.TempDir()
	ingestRan, stepRan = filepath.Join(dir, "ingest-ran"), filepath.Join(dir, "step-ran")
	ingest = fmt.Sprintf(`touch %s; printf '{"items":[]}'`, ingestRan)
	step = fmt.Sprintf(`touch %s; cat`, stepRan)
	return ingest, step, ingestRan, stepRan
}

// storeCommands stores ingest and pipe on the recipe name through the CLI's
// own path (`drr recipe set`, a local caller), so they become stored commands.
func storeCommands(t *testing.T, name, ingest string, pipe ...string) {
	t.Helper()
	if err := withDB(true, func(ctx context.Context, db *DB) error {
		return setRecipe(ctx, db, name, ingest, pipe, nil)
	}); err != nil {
		t.Fatalf("store the commands on recipe %q: %v", name, err)
	}
}

func ran(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// refusal checks a remote refusal: it names the command as a new shell
// command and the CLI command (with its flag) that can add it.
func refusal(t *testing.T, where, msg, cli string) {
	t.Helper()
	if !strings.Contains(msg, "is a new shell command") || !strings.Contains(msg, cli) {
		t.Errorf("%s: refusal = %q, want it to name a new shell command and %q", where, msg, cli)
	}
}

// Every admin-API route that writes or runs an ingest or a pipe step refuses a
// command the store does not hold (400, naming the CLI command that adds it),
// runs nothing and writes nothing; once the CLI has stored that exact string,
// the same request succeeds.
func TestAPIRefusesNewCommands(t *testing.T) {
	// body builds a route's request for one ingest and pipe; rss is a live
	// feed, for the preview whose pipe needs items to run on.
	type body func(t *testing.T, ingest string, pipe []string, rss string) string
	feed := func(url string) body {
		return func(t *testing.T, ingest string, pipe []string, _ string) string {
			return probeBody(t, map[string]any{"title": "T", "url": url, "ingest": ingest, "pipe": pipe})
		}
	}
	both := []string{"ingest", "pipe"}
	routes := []struct {
		name, method, path, cli string
		body                    body
		axes                    []string
		probe                   bool // the route runs the command it is handed
	}{
		{"create a feed", "POST", "/api/feeds", "drr feed add", feed("https://n.example/feed"), both, false},
		{"update a feed", "PUT", "/api/feeds/0", "drr feed upd", feed("https://t.example/feed"), both, false},
		{"apply feeds", "POST", "/api/feeds/apply", "drr feed add",
			func(t *testing.T, ingest string, pipe []string, rss string) string {
				return "[" + feed("https://a.example/feed")(t, ingest, pipe, rss) + "]"
			}, both, false},
		{"set a recipe", "PUT", "/api/recipes/r", "drr recipe set",
			func(t *testing.T, ingest string, pipe []string, _ string) string {
				return probeBody(t, map[string]any{"ingest": ingest, "pipe": pipe})
			}, both, false},
		// A preview stores nothing: its refusal names the command that stores
		// the string, after which the remote preview runs it.
		{"preview", "POST", "/api/preview", "drr recipe set",
			func(t *testing.T, ingest string, pipe []string, rss string) string {
				return probeBody(t, map[string]any{"url": rss, "ingest": ingest, "pipe": pipe})
			}, both, true},
		// Resolve runs the ingest it is handed, and no pipe.
		{"resolve", "POST", "/api/resolve", "drr feed add",
			func(t *testing.T, ingest string, _ []string, _ string) string {
				return probeBody(t, map[string]any{"url": "https://x.example/f", "ingest": ingest})
			}, []string{"ingest"}, true},
	}
	for _, rt := range routes {
		for _, axis := range rt.axes {
			t.Run(rt.name+"/"+axis, func(t *testing.T) {
				db, _ := setupTestDB(t)
				stubPassthroughResolve()
				allowLoopback(t)
				seedFeed(t, db, &Feed{Title: "T", URL: "https://t.example/feed"})
				ingest, step, ingestRan, stepRan := newCommands(t)
				var inIngest, flag, marker string
				var inPipe []string
				if axis == "ingest" {
					inIngest, flag, marker = ingest, "-i", ingestRan
				} else {
					inPipe, flag, marker = []string{"#sanitize", step}, "-p", stepRan
				}
				req := rt.body(t, inIngest, inPipe, rssServer(t))
				before := doReq(t, newMux(), "GET", "/api/overview", "").Body.String()

				rec := doReq(t, newMux(), rt.method, rt.path, req)
				if rec.Code != http.StatusBadRequest {
					t.Fatalf("a new command: %s %s = %d (%s), want 400", rt.method, rt.path, rec.Code, rec.Body)
				}
				refusal(t, rt.name, rec.Body.String(), rt.cli+" "+flag)
				if ran(marker) {
					t.Error("the refused command ran")
				}
				if after := doReq(t, newMux(), "GET", "/api/overview", "").Body.String(); after != before {
					t.Errorf("a refused write changed the store:\nbefore %s\nafter  %s", before, after)
				}

				// The CLI stores the very same string; the request now succeeds.
				storeCommands(t, "held", inIngest, inPipe...)
				if rec := doReq(t, newMux(), rt.method, rt.path, req); rec.Code != http.StatusOK {
					t.Fatalf("a stored command: %s %s = %d (%s), want 200", rt.method, rt.path, rec.Code, rec.Body)
				}
				if rt.probe && !ran(marker) {
					t.Error("the probe did not run the stored command")
				}
			})
		}
	}
}

// A feed write refuses a new command before its subscribe-time probe, so a
// refused request costs no outbound fetch.
func TestAPIRefusesNewCommandsBeforeTheProbe(t *testing.T) {
	setupTestDB(t)
	probed := false
	stubResolve(t, func(_ context.Context, rawURL string) (string, error) {
		probed = true
		return rawURL, nil
	})
	_, step, _, _ := newCommands(t)
	rec := doReq(t, newMux(), "POST", "/api/feeds", probeBody(t, map[string]any{"title": "T", "url": "https://n.example/feed", "pipe": []string{step}}))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("a new command = %d (%s), want 400", rec.Code, rec.Body)
	}
	if probed {
		t.Error("the refused feed write probed its URL first")
	}
}

// The steps editor (D81) keeps working on what is stored: re-saving a recipe
// or a feed with its own commands, reordered, beside a new built-in, succeeds
// over HTTP; and a feed's command already stored on that feed counts.
func TestAPIResavesStoredCommands(t *testing.T) {
	db, _ := setupTestDB(t)
	stubPassthroughResolve()
	ingest, step, _, _ := newCommands(t)
	storeCommands(t, "r", "", "#sanitize", step)
	seedFeed(t, db, &Feed{Title: "T", URL: "https://t.example/feed", Ingest: ingest})

	for _, rt := range []struct{ method, path, body string }{
		{"PUT", "/api/recipes/r", probeBody(t, map[string]any{"pipe": []string{"#sanitize", step}})},
		{"PUT", "/api/recipes/r", probeBody(t, map[string]any{"pipe": []string{step, "#minify", "#sanitize"}})},
		{"PUT", "/api/feeds/0", probeBody(t, map[string]any{"title": "T2", "url": "https://t.example/feed", "ingest": ingest})},
		{"PUT", "/api/feeds/0", probeBody(t, map[string]any{"title": "T3", "url": "https://t.example/feed", "ingest": ingest, "pipe": []string{"#default", step}})},
	} {
		if rec := doReq(t, newMux(), rt.method, rt.path, rt.body); rec.Code != http.StatusOK {
			t.Errorf("%s %s %s = %d (%s), want 200", rt.method, rt.path, rt.body, rec.Code, rec.Body)
		}
	}
}

// POST /api/import commits OPML outlines, which carry no ingest or pipe; its
// commit, commitImportedFeeds, is a feed writer all the same, so it refuses a
// remote caller's new command and takes a local one's.
func TestImportCommitRefusesARemoteNewCommand(t *testing.T) {
	setupTestDB(t)
	ingest, _, _, _ := newCommands(t)
	feeds := func() []*Feed { return []*Feed{{Title: "I", URL: "https://i.example/feed", Ingest: ingest}} }
	err := withDBCtx(withRemoteCaller(context.Background()), true, func(ctx context.Context, db *DB) error {
		return commitImportedFeeds(ctx, db, feeds())
	})
	if err == nil {
		t.Fatal("a remote import committed a new command")
	}
	refusal(t, "import", err.Error(), "drr feed add -i")
	if n := len(reopenDB(t).Feeds()); n != 0 {
		t.Fatalf("the refused import stored %d feeds", n)
	}
	if err := withDB(true, func(ctx context.Context, db *DB) error {
		return commitImportedFeeds(ctx, db, feeds())
	}); err != nil {
		t.Fatalf("a local import: %v", err)
	}
}

// The MCP tools at /mcp are remote callers: drr_set_recipe, drr_add_feed,
// drr_update_feed, drr_preview_feed and drr_resolve_feed refuse a new command
// and accept the same one once the CLI has stored it.
func TestMCPOverHTTPRefusesNewCommands(t *testing.T) {
	db, _ := setupTestDB(t)
	stubPassthroughResolve()
	allowLoopback(t)
	rss := rssServer(t)
	seedFeed(t, db, &Feed{Title: "T", URL: "https://t.example/feed"})
	ingest, step, ingestRan, stepRan := newCommands(t)
	calls := []struct {
		tool, cli string
		args      map[string]any
	}{
		{"drr_set_recipe", "drr recipe set -i", map[string]any{"name": "r", "ingest": ingest}},
		{"drr_set_recipe", "drr recipe set -p", map[string]any{"name": "r", "pipe": []string{"#sanitize", step}}},
		{"drr_add_feed", "drr feed add -i", map[string]any{"title": "N", "url": "https://n.example/feed", "ingest": ingest}},
		{"drr_add_feed", "drr feed add -p", map[string]any{"title": "P", "url": "https://p.example/feed", "pipe": []string{step}}},
		{"drr_update_feed", "drr feed upd -i", map[string]any{"id": 0, "ingest": ingest}},
		{"drr_update_feed", "drr feed upd -p", map[string]any{"id": 0, "pipe": []string{step}}},
		{"drr_preview_feed", "drr recipe set -i", map[string]any{"url": "https://x.example/f", "ingest": ingest}},
		{"drr_preview_feed", "drr recipe set -p", map[string]any{"url": rss, "pipe": []string{step}}},
		{"drr_resolve_feed", "drr feed add -i", map[string]any{"url": "https://x.example/f", "ingest": ingest}},
	}
	cs := mcpHTTPSession(t)
	for _, c := range calls {
		e := callConfig(t, cs, c.tool, c.args, nil)
		if e == "" {
			t.Errorf("%s %v: a new command was accepted over /mcp", c.tool, c.args)
			continue
		}
		refusal(t, c.tool, e, c.cli)
	}
	if ran(ingestRan) || ran(stepRan) {
		t.Fatal("a refused command ran over /mcp")
	}
	got := reopenDB(t)
	if len(got.Feeds()) != 1 || got.Feeds()[0].Ingest != "" || got.Feeds()[0].Pipe != nil {
		t.Fatalf("refused calls changed the feeds: %+v", got.Feeds())
	}
	if _, ok := got.Recipes()["r"]; ok {
		t.Fatal("a refused drr_set_recipe stored its recipe")
	}

	storeCommands(t, "held", ingest, step)
	for _, c := range calls {
		if e := callConfig(t, cs, c.tool, c.args, nil); e != "" {
			t.Errorf("%s %v with a stored command: %s", c.tool, c.args, e)
		}
	}
	if !ran(ingestRan) || !ran(stepRan) {
		t.Error("the probes did not run the stored commands")
	}
}

// Every tool that takes an ingest or a pipe says the rule in its description,
// which is what an MCP client reads.
func TestMCPCommandToolsStateTheRule(t *testing.T) {
	cs := mcpSession(t)
	res, err := cs.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	takes := map[string]bool{"drr_set_recipe": true, "drr_add_feed": true, "drr_update_feed": true, "drr_preview_feed": true, "drr_resolve_feed": true}
	for _, tl := range res.Tools {
		if got := strings.HasSuffix(tl.Description, mcpCommandRule); got != takes[tl.Name] {
			t.Errorf("%s: states the command rule = %v, want %v", tl.Name, got, takes[tl.Name])
		}
	}
}

// Stdio `drr mcp` is a local process: on its server, newMCPServer's, the same
// tools introduce a new command.
func TestMCPOverStdioIntroducesCommands(t *testing.T) {
	db, _ := setupTestDB(t)
	stubPassthroughResolve()
	seedFeed(t, db, &Feed{Title: "T", URL: "https://t.example/feed"})
	ingest, step, ingestRan, _ := newCommands(t)
	cs := mcpSessionOn(t, newMCPServer())
	for _, c := range []struct {
		tool string
		args map[string]any
	}{
		{"drr_preview_feed", map[string]any{"url": "https://x.example/f", "ingest": ingest}},
		{"drr_set_recipe", map[string]any{"name": "r", "ingest": ingest, "pipe": []string{step}}},
		{"drr_add_feed", map[string]any{"title": "N", "url": "https://n.example/feed", "ingest": ingest + " # add"}},
		{"drr_update_feed", map[string]any{"id": 0, "pipe": []string{step + " # upd"}}},
		{"drr_resolve_feed", map[string]any{"url": "https://x.example/f", "ingest": ingest + " # resolve"}},
	} {
		if e := callConfig(t, cs, c.tool, c.args, nil); e != "" {
			t.Errorf("%s over stdio: %s", c.tool, e)
		}
	}
	if !ran(ingestRan) {
		t.Error("the stdio preview did not run its command")
	}
}

// The CLI introduces new commands on every writing verb (`drr store import`
// included) and in `drr preview`.
func TestCLIIntroducesCommands(t *testing.T) {
	setupEmptyDB(t)
	ingest, step, ingestRan, _ := newCommands(t)
	if err := (&RecipeSetCmd{Name: "r", Ingest: ingest, Pipe: []string{step}}).Run(); err != nil {
		t.Fatalf("recipe set: %v", err)
	}
	if err := (&AddCmd{Title: "A", URL: "https://a.example/feed", Ingest: ingest + " # add"}).Run(); err != nil {
		t.Fatalf("feed add: %v", err)
	}
	upd := []string{step + " # upd"}
	if err := (&UpdCmd{ID: 0, Pipe: upd}).Run(); err != nil {
		t.Fatalf("feed upd: %v", err)
	}
	apply := &ApplyCmd{in: strings.NewReader(`{"title":"B","url":"https://b.example/feed","ingest":"true # apply"}`)}
	if err := apply.Run(); err != nil {
		t.Fatalf("feed apply: %v", err)
	}
	// store import names its own cli and is refused nothing: a local caller.
	imp := `{"version":1,"recipes":{"imp":{"pipe":["true # import recipe","#sanitize"]}},"feeds":[{"title":"C","url":"https://c.example/feed","ingest":"true # import"}]}`
	captureCmdStdout(t)
	if err := importDoc(imp); err != nil {
		t.Fatalf("store import: %v", err)
	}
	if _, err := previewPageOf(context.Background(), "", nil, ingest+" # preview", nil, "https://x.example/f", false, 0); err != nil {
		t.Fatalf("preview: %v", err)
	}
	if !ran(ingestRan) {
		t.Error("drr preview did not run its new command")
	}
	got := reopenDB(t)
	stored := append([]string{got.Recipes()["r"].Ingest}, got.Recipes()["imp"].Pipe...)
	for _, f := range got.Feeds() {
		stored = append(append(stored, f.Ingest), f.Pipe...)
	}
	for _, want := range []string{ingest, ingest + " # add", step + " # upd", "true # apply", "true # import recipe", "true # import"} {
		if !slices.Contains(stored, want) {
			t.Errorf("the CLI did not store %q (stored %q)", want, stored)
		}
	}
}
