package main

import (
	"context"
	"fmt"
	"maps"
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
				stubPassthroughResolve(t)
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
	stubPassthroughResolve(t)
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
	stubPassthroughResolve(t)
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
	stubPassthroughResolve(t)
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

// D200: secret scopes follow the command authority. A run hands
// each of its shell commands the scopes of its grant, so over HTTP a write or
// a probe may pair a shell command with a secret scope only when a recipe or a
// feed in the store already runs that command with that scope; the CLI and
// stdio `drr mcp` may make any pairing.

// scopeEcho returns an ingest command and a pipe step, each stored by the CLI
// with no grant, that write the secretScopeEnv value they see to their own
// file, and those files. The ingest answers an empty item list and the step
// passes its item through.
func scopeEcho(t *testing.T) (ingest, step, ingestSaw, stepSaw string) {
	t.Helper()
	dir := t.TempDir()
	ingestSaw, stepSaw = filepath.Join(dir, "ingest-saw"), filepath.Join(dir, "step-saw")
	ingest = fmt.Sprintf(`printf '%%s' "$%s" > %s; printf '{"items":[]}'`, secretScopeEnv, ingestSaw)
	step = fmt.Sprintf(`printf '%%s' "$%s" > %s; cat`, secretScopeEnv, stepSaw)
	return ingest, step, ingestSaw, stepSaw
}

// storeGrant stores ingest and pipe on the recipe name with the grant scopes
// through the CLI's own path (`drr recipe set`, a local caller), so every
// command among them is paired with every scope.
func storeGrant(t *testing.T, name string, scopes []string, ingest string, pipe ...string) {
	t.Helper()
	if err := withDB(true, func(ctx context.Context, db *DB) error {
		return setRecipe(ctx, db, name, ingest, pipe, scopes)
	}); err != nil {
		t.Fatalf("store the grant on recipe %q: %v", name, err)
	}
}

// saw is what a scopeEcho command wrote, "" when it did not run.
func saw(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return string(data)
}

// grantRefusalMsg checks a remote refusal of a new pairing: it names the scope
// as a new grant for a shell command and the CLI command that grants it.
func grantRefusalMsg(t *testing.T, where, msg, cli string) {
	t.Helper()
	if !strings.Contains(msg, "is a new grant for the shell command") || !strings.Contains(msg, "do it with the CLI ("+cli+")") {
		t.Errorf("%s: refusal = %q, want it to name a new grant and %q", where, msg, "do it with the CLI ("+cli+")")
	}
}

// Every admin-API route that writes or runs an ingest or a pipe step refuses a
// stored command paired with a scope no stored run pairs it with (400, naming
// the CLI command that grants it), runs nothing and writes nothing; once the
// CLI has stored that pairing, on feeds fetching the request's hosts
// (D202), the same request succeeds and the command sees the
// scope. The pairing may come from the request's secrets, from the recipe it
// names, or from a recipe write that widens a stored feed's grant.
func TestAPIRefusesNewGrants(t *testing.T) {
	type body func(ingest string, pipe []string, rss string) string
	feed := func(url string, extra map[string]any) body {
		return func(ingest string, pipe []string, _ string) string {
			m := map[string]any{"title": "T", "url": url, "ingest": ingest, "pipe": pipe}
			maps.Copy(m, extra)
			return probeBody(t, m)
		}
	}
	tg := map[string]any{"secrets": []string{"tg"}}
	both, ingestOnly := []string{"ingest", "pipe"}, []string{"ingest"}
	// plain stores the commands with no grant (the store's default grants
	// none), so the request's pairing is new.
	plain := func(t *testing.T, _ *testDB, ingest string, pipe []string) {
		storeCommands(t, "plain", ingest, pipe...)
	}
	routes := []struct {
		name, method, path, cli string
		seed                    func(t *testing.T, db *testDB, ingest string, pipe []string)
		body                    body
		axes                    []string
		probe                   bool // the route runs the command it is handed
	}{
		{"create a feed", "POST", "/api/feeds", "drr feed add", plain, feed("https://n.example/feed", tg), both, false},
		{"update a feed", "PUT", "/api/feeds/0", "drr feed upd", plain, feed("https://t.example/feed", tg), both, false},
		{"apply feeds", "POST", "/api/feeds/apply", "drr feed add", plain,
			func(ingest string, pipe []string, rss string) string {
				return "[" + feed("https://a.example/feed", tg)(ingest, pipe, rss) + "]"
			}, both, false},
		{"set a recipe", "PUT", "/api/recipes/r", "drr recipe set", plain,
			func(ingest string, pipe []string, _ string) string {
				return probeBody(t, map[string]any{"ingest": ingest, "pipe": pipe, "secrets": []string{"tg"}})
			}, both, false},
		{"preview", "POST", "/api/preview", "drr recipe set", plain,
			func(ingest string, pipe []string, rss string) string {
				return probeBody(t, map[string]any{"url": rss, "ingest": ingest, "pipe": pipe, "secrets": []string{"tg"}})
			}, both, true},
		{"resolve", "POST", "/api/resolve", "drr feed add", plain,
			func(ingest string, _ []string, _ string) string {
				return probeBody(t, map[string]any{"url": "https://x.example/f", "ingest": ingest, "secrets": []string{"tg"}})
			}, ingestOnly, true},
		// The pairing comes from the recipe the request names: "granted"
		// grants tg and runs no command of its own.
		{"preview through a granting recipe", "POST", "/api/preview", "drr recipe set",
			func(t *testing.T, db *testDB, ingest string, pipe []string) {
				plain(t, db, ingest, pipe)
				storeGrant(t, "granted", []string{"tg"}, "")
			},
			func(ingest string, _ []string, _ string) string {
				return probeBody(t, map[string]any{"url": "https://x.example/f", "recipe": "granted", "ingest": ingest})
			}, ingestOnly, true},
		{"update a feed onto a granting recipe", "PUT", "/api/feeds/0", "drr feed upd",
			func(t *testing.T, db *testDB, ingest string, pipe []string) {
				plain(t, db, ingest, pipe)
				storeGrant(t, "granted", []string{"tg"}, "")
			},
			feed("https://t.example/feed", map[string]any{"recipe": "granted"}), ingestOnly, false},
		// A recipe write reaches the feeds on it: "r" grants nothing and a
		// feed on it runs the command; granting tg to "r" pairs them.
		{"grant a recipe a stored feed runs on", "PUT", "/api/recipes/r", "drr recipe set",
			func(t *testing.T, db *testDB, ingest string, _ []string) {
				storeGrant(t, "r", nil, "")
				seedFeed(t, db, &Feed{Title: "On r", URL: "https://r.example/feed", Recipe: "r", Ingest: ingest})
			},
			func(string, []string, string) string {
				return probeBody(t, map[string]any{"secrets": []string{"tg"}})
			}, ingestOnly, false},
		// Clearing a recipe's grant falls back to the default recipe's: "r"
		// runs the command with "other", and the default grants tg.
		{"clear a recipe's grant under a granting default", "PUT", "/api/recipes/r", "drr recipe set",
			func(t *testing.T, _ *testDB, ingest string, _ []string) {
				storeGrant(t, defaultRecipeName, []string{"tg"}, "", defaultRootPipe()...)
				storeGrant(t, "r", []string{"other"}, ingest)
			},
			func(ingest string, _ []string, _ string) string {
				return probeBody(t, map[string]any{"ingest": ingest})
			}, ingestOnly, false},
	}
	for _, rt := range routes {
		for _, axis := range rt.axes {
			t.Run(rt.name+"/"+axis, func(t *testing.T) {
				db, _ := setupTestDB(t)
				stubPassthroughResolve(t)
				allowLoopback(t)
				setSecretScopeFixture(t)
				seedFeed(t, db, &Feed{Title: "T", URL: "https://t.example/feed"})
				ingest, step, ingestSaw, stepSaw := scopeEcho(t)
				var inIngest, marker string
				var inPipe []string
				if axis == "ingest" {
					inIngest, marker = ingest, ingestSaw
				} else {
					inPipe, marker = []string{"#sanitize", step}, stepSaw
				}
				rt.seed(t, db, inIngest, inPipe)
				rss := rssServer(t)
				req := rt.body(inIngest, inPipe, rss)
				before := doReq(t, newMux(), "GET", "/api/overview", "").Body.String()

				rec := doReq(t, newMux(), rt.method, rt.path, req)
				if rec.Code != http.StatusBadRequest {
					t.Fatalf("a new pairing: %s %s = %d (%s), want 400", rt.method, rt.path, rec.Code, rec.Body)
				}
				grantRefusalMsg(t, rt.name, rec.Body.String(), rt.cli)
				if got := saw(t, marker); got != "" {
					t.Errorf("the refused command ran (it saw %q)", got)
				}
				if after := doReq(t, newMux(), "GET", "/api/overview", "").Body.String(); after != before {
					t.Errorf("a refused write changed the store:\nbefore %s\nafter  %s", before, after)
				}

				// The CLI pairs the very same command with the scope; the
				// request now succeeds, and a probe's command sees the scope.
				storeGrant(t, "held", []string{"tg"}, inIngest, inPipe...)
				storeFeedsOn(t, db, "held", "https://n.example", "https://t.example", "https://a.example", "https://x.example", "https://r.example", rss)
				if rec := doReq(t, newMux(), rt.method, rt.path, req); rec.Code != http.StatusOK {
					t.Fatalf("a stored pairing: %s %s = %d (%s), want 200", rt.method, rt.path, rec.Code, rec.Body)
				}
				if got := saw(t, marker); rt.probe && got != "granted" {
					t.Errorf("the probe's command saw %q, want the granted scope", got)
				}
			})
		}
	}
}

// A feed write refuses a new pairing before its subscribe-time probe, so a
// refused request costs no outbound fetch.
func TestAPIRefusesNewGrantsBeforeTheProbe(t *testing.T) {
	setupTestDB(t)
	probed := false
	stubResolve(t, func(_ context.Context, rawURL string) (string, error) {
		probed = true
		return rawURL, nil
	})
	_, step, _, _ := scopeEcho(t)
	storeCommands(t, "plain", "", step)
	rec := doReq(t, newMux(), "POST", "/api/feeds", probeBody(t, map[string]any{
		"title": "T", "url": "https://n.example/feed", "pipe": []string{step}, "secrets": []string{"tg"},
	}))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("a new pairing = %d (%s), want 400", rec.Code, rec.Body)
	}
	grantRefusalMsg(t, "create", rec.Body.String(), "drr feed add")
	if probed {
		t.Error("the refused feed write probed its URL first")
	}
}

// The reader's dialogs keep working on what is stored: over HTTP the feed
// editor re-saves, previews and probes a feed with its own grant, a feed on a
// granting recipe and a new feed on that recipe; a new feed may take a pairing
// another feed holds; a recipe re-saves as it is; and a probe of a feed's
// ingest ignores its recipe's pipe, which the probe does not run. Each probe
// and new feed is on a host a stored feed fetches with its pairings
// (D202).
func TestAPIKeepsStoredGrants(t *testing.T) {
	db, _ := setupTestDB(t)
	stubPassthroughResolve(t)
	allowLoopback(t)
	setSecretScopeFixture(t)
	rss := rssServer(t)
	recipeIngest, _, recipeSaw, _ := scopeEcho(t)
	ownIngest, ownStep, ownSaw, ownStepSaw := scopeEcho(t)
	_, recipeStep, _, _ := scopeEcho(t)
	// "tgr" grants tg to its own ingest; "piped" runs a step and grants
	// nothing. Feed 0 is on "tgr"; feed 1 grants itself tg on its own ingest
	// and step; feed 2 is on "piped" with its own pipe, ingest and grant.
	storeGrant(t, "tgr", []string{"tg"}, recipeIngest)
	storeGrant(t, "piped", nil, "", "#sanitize", recipeStep)
	seedFeed(t, db, &Feed{Title: "On tgr", URL: "https://a.example/feed", Recipe: "tgr"})
	seedFeed(t, db, &Feed{Title: "Own", URL: rss, Ingest: ownIngest, Pipe: []string{"#sanitize", ownStep}, Secrets: []string{"tg"}})
	seedFeed(t, db, &Feed{Title: "Piped", URL: "https://p.example/feed", Recipe: "piped", Ingest: ownIngest, Pipe: []string{"#minify"}, Secrets: []string{"tg"}})

	for _, rt := range []struct{ name, method, path, body string }{
		{"re-save a feed on a granting recipe", "PUT", "/api/feeds/0", probeBody(t, map[string]any{"title": "On tgr 2", "url": "https://a.example/feed", "recipe": "tgr"})},
		{"re-save a feed with its own grant", "PUT", "/api/feeds/1", probeBody(t, map[string]any{"title": "Own 2", "url": rss, "ingest": ownIngest, "pipe": []string{"#sanitize", ownStep}, "secrets": []string{"tg"}})},
		{"preview a granting recipe", "POST", "/api/preview", probeBody(t, map[string]any{"url": "https://a.example/f", "recipe": "tgr"})},
		{"preview a feed's own pipe with its grant", "POST", "/api/preview", probeBody(t, map[string]any{"url": rss, "recipe": defaultRecipeName, "pipe": []string{"#sanitize", ownStep}, "secrets": []string{"tg"}})},
		{"resolve a feed with its own grant", "POST", "/api/resolve", probeBody(t, map[string]any{"url": "https://p.example/f", "recipe": defaultRecipeName, "ingest": ownIngest, "secrets": []string{"tg"}})},
		{"resolve a feed whose recipe's pipe is not granted", "POST", "/api/resolve", probeBody(t, map[string]any{"url": "https://p.example/f", "recipe": "piped", "ingest": ownIngest, "secrets": []string{"tg"}})},
		{"add a feed on a granting recipe", "POST", "/api/feeds", probeBody(t, map[string]any{"title": "New on tgr", "url": "https://a.example/c", "recipe": "tgr"})},
		{"add a feed taking another feed's pairing", "POST", "/api/feeds", probeBody(t, map[string]any{"title": "Twin", "url": "https://p.example/d", "ingest": ownIngest, "secrets": []string{"tg"}})},
		{"re-save a granting recipe", "PUT", "/api/recipes/tgr", probeBody(t, map[string]any{"ingest": recipeIngest, "secrets": []string{"tg"}})},
	} {
		if rec := doReq(t, newMux(), rt.method, rt.path, rt.body); rec.Code != http.StatusOK {
			t.Errorf("%s: %s %s = %d (%s), want 200", rt.name, rt.method, rt.path, rec.Code, rec.Body)
		}
	}
	for what, path := range map[string]string{"the recipe's ingest": recipeSaw, "the feed's ingest": ownSaw, "the feed's step": ownStepSaw} {
		if got := saw(t, path); got != "granted" {
			t.Errorf("%s saw %q in its probe, want the granted scope", what, got)
		}
	}

	// A partial MCP update keeps the stored pairing.
	if e := callConfig(t, mcpHTTPSession(t), "drr_update_feed", map[string]any{"id": 1, "tag": "kept"}, nil); e != "" {
		t.Errorf("drr_update_feed of a feed with its own grant: %s", e)
	}
}

// The MCP tools at /mcp are remote callers: drr_set_recipe, drr_add_feed,
// drr_update_feed, drr_preview_feed and drr_resolve_feed refuse a stored
// command with a scope no stored run grants it, and accept the same call once
// the CLI has stored that pairing, on feeds fetching the calls' hosts
// (D202).
func TestMCPOverHTTPRefusesNewGrants(t *testing.T) {
	db, _ := setupTestDB(t)
	stubPassthroughResolve(t)
	setSecretScopeFixture(t)
	seedFeed(t, db, &Feed{Title: "T", URL: "https://t.example/feed"})
	ingest, _, ingestSaw, _ := scopeEcho(t)
	storeCommands(t, "plain", ingest)
	tg := []string{"tg"}
	calls := []struct {
		tool, cli string
		args      map[string]any
	}{
		{"drr_set_recipe", "drr recipe set", map[string]any{"name": "r", "ingest": ingest, "secrets": tg}},
		{"drr_add_feed", "drr feed add", map[string]any{"title": "N", "url": "https://n.example/feed", "ingest": ingest, "secrets": tg}},
		{"drr_update_feed", "drr feed upd", map[string]any{"id": 0, "ingest": ingest, "secrets": tg}},
		{"drr_preview_feed", "drr recipe set", map[string]any{"url": "https://x.example/f", "ingest": ingest, "secrets": tg}},
		{"drr_resolve_feed", "drr feed add", map[string]any{"url": "https://x.example/f", "ingest": ingest, "secrets": tg}},
	}
	cs := mcpHTTPSession(t)
	for _, c := range calls {
		e := callConfig(t, cs, c.tool, c.args, nil)
		if e == "" {
			t.Errorf("%s %v: a new pairing was accepted over /mcp", c.tool, c.args)
			continue
		}
		grantRefusalMsg(t, c.tool, e, c.cli)
	}
	if got := saw(t, ingestSaw); got != "" {
		t.Fatalf("a refused command ran over /mcp (it saw %q)", got)
	}
	got := reopenDB(t)
	if len(got.Feeds()) != 1 || got.Feeds()[0].Ingest != "" || got.Feeds()[0].Secrets != nil {
		t.Fatalf("refused calls changed the feeds: %+v", got.Feeds())
	}
	if _, ok := got.Recipes()["r"]; ok {
		t.Fatal("a refused drr_set_recipe stored its recipe")
	}

	storeGrant(t, "held", tg, ingest)
	storeFeedsOn(t, db, "held", "https://n.example", "https://t.example", "https://x.example")
	for _, c := range calls {
		if e := callConfig(t, cs, c.tool, c.args, nil); e != "" {
			t.Errorf("%s %v with a stored pairing: %s", c.tool, c.args, e)
		}
	}
	if got := saw(t, ingestSaw); got != "granted" {
		t.Errorf("the probes' command saw %q, want the granted scope", got)
	}
}

// The CLI and stdio `drr mcp` are local: they pair a stored command with any
// scope, each verb with a scope no run of the store pairs it with yet.
func TestLocalCallersPairNewGrants(t *testing.T) {
	db, _ := setupTestDB(t)
	stubPassthroughResolve(t)
	setSecretScopeFixture(t)
	seedFeed(t, db, &Feed{Title: "T", URL: "https://t.example/feed"})
	ingest, _, ingestSaw, _ := scopeEcho(t)
	storeCommands(t, "plain", ingest)

	if _, err := previewPageOf(context.Background(), "", nil, ingest, []string{"tg"}, "https://x.example/f", false, 0); err != nil {
		t.Fatalf("preview: %v", err)
	}
	if got := saw(t, ingestSaw); got != "granted" {
		t.Errorf("drr preview's command saw %q, want the granted scope", got)
	}
	if err := (&RecipeSetCmd{Name: "r", Ingest: ingest, Secrets: []string{"recipe"}}).Run(); err != nil {
		t.Fatalf("recipe set: %v", err)
	}
	if err := (&AddCmd{Title: "A", URL: "https://a.example/feed", Ingest: ingest, Secrets: []string{"add"}}).Run(); err != nil {
		t.Fatalf("feed add: %v", err)
	}
	upd := []string{"upd"}
	if err := (&UpdCmd{ID: 0, Ingest: &ingest, Secrets: upd}).Run(); err != nil {
		t.Fatalf("feed upd: %v", err)
	}
	cs := mcpSessionOn(t, newMCPServer())
	for _, c := range []struct {
		tool string
		args map[string]any
	}{
		{"drr_preview_feed", map[string]any{"url": "https://x.example/f", "ingest": ingest, "secrets": []string{"stdio-preview"}}},
		{"drr_resolve_feed", map[string]any{"url": "https://x.example/f", "ingest": ingest, "secrets": []string{"stdio-resolve"}}},
		{"drr_set_recipe", map[string]any{"name": "s", "ingest": ingest, "secrets": []string{"stdio-recipe"}}},
		{"drr_add_feed", map[string]any{"title": "N", "url": "https://n.example/feed", "ingest": ingest, "secrets": []string{"stdio-add"}}},
		{"drr_update_feed", map[string]any{"id": 0, "secrets": []string{"stdio-upd"}}},
	} {
		if e := callConfig(t, cs, c.tool, c.args, nil); e != "" {
			t.Errorf("%s over stdio: %s", c.tool, e)
		}
	}
	got := reopenDB(t)
	if s := got.Recipes()["r"].Secrets; !slices.Equal(s, []string{"recipe"}) {
		t.Errorf("recipe set stored the grant %q", s)
	}
	if s := got.Feeds()[0].Secrets; !slices.Equal(s, []string{"stdio-upd"}) {
		t.Errorf("the updates left feed 0 the grant %q", s)
	}
}

// A feed with no recipe of its own runs the default recipe, so widening the
// default recipe's grant reaches every such feed's commands (D200): over HTTP
// (the admin API and /mcp) the write is refused like any new pairing and
// changes nothing, and the CLI, a local caller, stores it.
func TestRemoteRefusesWideningTheDefaultRecipeGrant(t *testing.T) {
	db, _ := setupTestDB(t)
	stubPassthroughResolve(t)
	setSecretScopeFixture(t)
	ingest, _, ingestSaw, _ := scopeEcho(t)
	// The feed names no recipe and runs a stored command; the default recipe
	// grants nothing, so no stored run pairs that command with "tg".
	seedFeed(t, db, &Feed{Title: "On default", URL: "https://d.example/feed", Ingest: ingest})
	storeGrant(t, defaultRecipeName, nil, "", defaultRootPipe()...)
	before := doReq(t, newMux(), "GET", "/api/overview", "").Body.String()

	rec := doReq(t, newMux(), "PUT", "/api/recipes/"+defaultRecipeName, probeBody(t, map[string]any{"secrets": []string{"tg"}}))
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("widen the default recipe over the API = %d (%s), want 400", rec.Code, rec.Body)
	}
	grantRefusalMsg(t, "PUT default recipe", rec.Body.String(), "drr recipe set")

	cs := mcpHTTPSession(t)
	e := callConfig(t, cs, "drr_set_recipe", map[string]any{"name": defaultRecipeName, "secrets": []string{"tg"}}, nil)
	if e == "" {
		t.Fatal("drr_set_recipe widened the default recipe over /mcp")
	}
	grantRefusalMsg(t, "drr_set_recipe default", e, "drr recipe set")

	if got := saw(t, ingestSaw); got != "" {
		t.Errorf("a refused write ran the command (it saw %q)", got)
	}
	if after := doReq(t, newMux(), "GET", "/api/overview", "").Body.String(); after != before {
		t.Errorf("a refused write changed the store:\nbefore %s\nafter  %s", before, after)
	}

	if err := (&RecipeSetCmd{Name: defaultRecipeName, Secrets: []string{"tg"}}).Run(); err != nil {
		t.Fatalf("the CLI widening the default recipe: %v", err)
	}
	if s := reopenDB(t).Recipes()[defaultRecipeName].Secrets; !slices.Equal(s, []string{"tg"}) {
		t.Errorf("the CLI stored the default recipe's grant %q, want [tg]", s)
	}
}

// D204: the pure cores (commandsIn, commandRefusal, grantRefusal)
// give the same verdict as the store-reading wrappers, for the cases the
// config editor will judge in memory.
func TestAuthorityCoresMatchWrappers(t *testing.T) {
	db, _ := setupTestDB(t)
	seedFeed(t, db, &Feed{Title: "A", URL: "https://a.example.com/feed", Ingest: "cmd-a", Secrets: []string{"s1"}})
	ctx := withRemoteCaller(context.Background())

	var recipes map[string]Recipe
	var feeds map[int]*Feed
	if err := withDBCtx(ctx, false, func(ctx context.Context, d *DB) error {
		var err error
		if recipes, err = d.Recipes(ctx); err != nil {
			return err
		}
		feeds, err = d.Feeds(ctx)
		return err
	}); err != nil {
		t.Fatalf("read the store: %v", err)
	}
	stored := commandsIn(recipes, feeds)

	same := func(name string, wrapper, core error) {
		t.Helper()
		switch {
		case wrapper == nil && core == nil:
		case wrapper == nil || core == nil || wrapper.Error() != core.Error():
			t.Errorf("%s: wrapper = %v, core = %v", name, wrapper, core)
		}
	}
	for _, c := range []struct {
		name, ingest string
		wantErr      bool
	}{
		{"new command", "cmd-new", true},
		{"held command", "cmd-a", false},
	} {
		w := withDBCtx(ctx, false, func(ctx context.Context, d *DB) error {
			return refuseNewCommands(ctx, d, "drr feed add", c.ingest, nil)
		})
		core := commandRefusal("drr feed add", c.ingest, nil, stored)
		same(c.name, w, core)
		if (w != nil) != c.wantErr {
			t.Errorf("%s: refused = %v, want %v", c.name, w != nil, c.wantErr)
		}
	}

	for _, c := range []struct {
		name, cmd, scope, url string
		wantErr               bool
	}{
		{"new pairing", "cmd-a", "s2", "https://a.example.com/feed", true},
		{"held pairing, new host", "cmd-a", "s1", "https://b.example.com/feed", true},
		{"held pairing, held host", "cmd-a", "s1", "https://a.example.com/feed", false},
	} {
		uses := func(map[string]Recipe, map[int]*Feed) []runUse {
			return []runUse{{run: Recipe{Ingest: c.cmd, Secrets: []string{c.scope}}, url: c.url, fetches: true}}
		}
		w := withDBCtx(ctx, false, func(ctx context.Context, d *DB) error {
			return refuseNewGrants(ctx, d, "drr feed upd", "drr feed upd", uses)
		})
		core := grantRefusal("drr feed upd", "drr feed upd", recipes, feeds, uses(recipes, feeds))
		same(c.name, w, core)
		if (w != nil) != c.wantErr {
			t.Errorf("%s: refused = %v, want %v", c.name, w != nil, c.wantErr)
		}
	}
}
