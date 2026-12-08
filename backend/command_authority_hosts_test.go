package main

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// D202 (amends D200): over HTTP, the admin API under /api/ and the
// MCP tools at /mcp, a shell command uses a secret scope only on a host a
// stored feed already fetches with that same command and scope. The store's
// secret hosts are, for every stored feed, each command-and-scope pairing of
// its run (D200) with the host of its URL; a recipe's own run fetches nothing
// and adds none. A remote write may leave no feed whose run and host make a
// triple the store did not hold, and a remote probe runs a pairing only on a
// host the store holds it for, each triple checked on its own. The CLI and
// stdio `drr mcp` reach any host.

const (
	knownHost    = "https://feeds.example.com"
	attackerHost = "https://attacker.example.net"
)

// hostRefusal checks a remote refusal of a pairing on a host no feed fetches
// with it: it names the host as new and the CLI command that does the write.
func hostRefusal(t *testing.T, where, msg, cli string) {
	t.Helper()
	if !strings.Contains(msg, "only on a host a stored feed already fetches") || !strings.Contains(msg, "do it with the CLI ("+cli+")") {
		t.Errorf("%s: refusal = %q, want it to name a new host and %q", where, msg, "do it with the CLI ("+cli+")")
	}
}

// storeFeedsOn adds one feed on recipe at each base URL (a scheme and host)
// through the store's own path, as the CLI would, so the store fetches each
// host with the recipe's pairings.
func storeFeedsOn(t *testing.T, db *testDB, recipe string, bases ...string) {
	t.Helper()
	for i, base := range bases {
		seedFeed(t, db, &Feed{Title: recipe, URL: fmt.Sprintf("%s/%s-%d", base, recipe, i), Recipe: recipe})
	}
}

// hostRun is the granting run storeHostRun stores on the recipe "tgr": the
// command under test is its ingest, or a step of its pipe, and writes the
// secretScopeEnv value it sees to marker. known is the scheme and host of
// the stored feed on "tgr", attacker those of a host no feed fetches.
type hostRun struct {
	ingest          string
	pipe            []string
	marker          string
	known, attacker string
}

// args are the run's ingest and pipe as request members, absent when unset.
func (hr hostRun) args(m map[string]any) map[string]any {
	if hr.ingest != "" {
		m["ingest"] = hr.ingest
	}
	if hr.pipe != nil {
		m["pipe"] = hr.pipe
	}
	return m
}

// storeHostRun sets up a store whose recipe "tgr" pairs a scopeEcho command
// (the axis's: "ingest" or "pipe") with the scope "tg", and whose feed 0 on
// "tgr" fetches hr.known+"/a". A pipe step runs on items, so on the pipe axis
// the run fetches a live feed through the built-in #feed: one local server
// under two host names, 127.0.0.1 the known one and localhost the other.
func storeHostRun(t *testing.T, axis string) (*testDB, hostRun) {
	t.Helper()
	db, _ := setupTestDB(t)
	stubPassthroughResolve(t)
	allowLoopback(t)
	setSecretScopeFixture(t)
	ingest, step, ingestSaw, stepSaw := scopeEcho(t)
	var hr hostRun
	if axis == "ingest" {
		hr = hostRun{ingest: ingest, marker: ingestSaw, known: knownHost, attacker: attackerHost}
	} else {
		rss := rssServer(t)
		if !strings.Contains(rss, "127.0.0.1") {
			t.Fatalf("the test server %s is not on 127.0.0.1", rss)
		}
		hr = hostRun{pipe: []string{"#sanitize", step}, marker: stepSaw, known: rss, attacker: strings.Replace(rss, "127.0.0.1", "localhost", 1)}
	}
	storeGrant(t, "tgr", []string{"tg"}, hr.ingest, hr.pipe...)
	seedFeed(t, db, &Feed{Title: "Known", URL: hr.known + "/a", Recipe: "tgr"})
	return db, hr
}

// apiCall sends one admin-API request and returns "" for a 200 and the body
// for a 400; any other status fails the test.
func apiCall(t *testing.T, method, path, contentType, body string) string {
	t.Helper()
	rec := doRawReq(t, newMux(), method, path, contentType, body)
	switch rec.Code {
	case http.StatusOK:
		return ""
	case http.StatusBadRequest:
		return rec.Body.String()
	}
	t.Fatalf("%s %s = %d (%s), want 200 or 400", method, path, rec.Code, rec.Body)
	return ""
}

func overviewOf(t *testing.T) string {
	t.Helper()
	return doReq(t, newMux(), "GET", "/api/overview", "").Body.String()
}

// The exfiltration: the store sends a command's secret scope to one host, and
// every remote surface that writes a feed or probes a URL under that pairing
// refuses another host (400 or a tool error naming the CLI command), runs
// nothing and writes nothing; it accepts another URL on the stored host, where
// a probe's command sees the scope; and once the CLI has added a feed fetching
// the new host with that pairing, the same remote call is accepted.
func TestRemoteSecretScopeReachesOnlyKnownHosts(t *testing.T) {
	const jsonCT = "application/json"
	feed := func(t *testing.T, url string) string {
		return probeBody(t, map[string]any{"title": "New", "url": url, "recipe": "tgr"})
	}
	both, ingestOnly := []string{"ingest", "pipe"}, []string{"ingest"}
	surfaces := []struct {
		name, cli string
		axes      []string
		probe     bool // the surface runs the run's command on the URL
		call      func(t *testing.T, cs *mcp.ClientSession, url string) string
	}{
		{"POST /api/feeds", "drr feed add", both, false, func(t *testing.T, _ *mcp.ClientSession, url string) string {
			return apiCall(t, "POST", "/api/feeds", jsonCT, feed(t, url))
		}},
		// Feed 0 moves from the stored host.
		{"PUT /api/feeds/{id}", "drr feed upd", both, false, func(t *testing.T, _ *mcp.ClientSession, url string) string {
			return apiCall(t, "PUT", "/api/feeds/0", jsonCT, probeBody(t, map[string]any{"title": "Known", "url": url, "recipe": "tgr"}))
		}},
		{"POST /api/feeds/apply", "drr feed add", both, false, func(t *testing.T, _ *mcp.ClientSession, url string) string {
			return apiCall(t, "POST", "/api/feeds/apply", jsonCT, "["+feed(t, url)+"]")
		}},
		{"POST /api/import", "drr feed add", both, false, func(t *testing.T, _ *mcp.ClientSession, url string) string {
			opml := `<opml version="2.0"><body><outline text="New" type="rss" xmlUrl="` + url + `"/></body></opml>`
			return apiCall(t, "POST", "/api/import?recipe=tgr", "application/xml", opml)
		}},
		{"POST /api/preview", "drr feed add", both, true, func(t *testing.T, _ *mcp.ClientSession, url string) string {
			return apiCall(t, "POST", "/api/preview", jsonCT, probeBody(t, map[string]any{"url": url, "recipe": "tgr"}))
		}},
		// A resolve runs the ingest and no pipe.
		{"POST /api/resolve", "drr feed add", ingestOnly, true, func(t *testing.T, _ *mcp.ClientSession, url string) string {
			return apiCall(t, "POST", "/api/resolve", jsonCT, probeBody(t, map[string]any{"url": url, "recipe": "tgr"}))
		}},
		{"drr_add_feed", "drr feed add", both, false, func(t *testing.T, cs *mcp.ClientSession, url string) string {
			return callConfig(t, cs, "drr_add_feed", map[string]any{"title": "New", "url": url, "recipe": "tgr"}, nil)
		}},
		{"drr_update_feed", "drr feed upd", both, false, func(t *testing.T, cs *mcp.ClientSession, url string) string {
			return callConfig(t, cs, "drr_update_feed", map[string]any{"id": 0, "url": url}, nil)
		}},
		{"drr_preview_feed", "drr feed add", both, true, func(t *testing.T, cs *mcp.ClientSession, url string) string {
			return callConfig(t, cs, "drr_preview_feed", map[string]any{"url": url, "recipe": "tgr"}, nil)
		}},
		{"drr_resolve_feed", "drr feed add", ingestOnly, true, func(t *testing.T, cs *mcp.ClientSession, url string) string {
			return callConfig(t, cs, "drr_resolve_feed", map[string]any{"url": url, "recipe": "tgr"}, nil)
		}},
	}
	for _, s := range surfaces {
		for _, axis := range s.axes {
			t.Run(s.name+"/"+axis, func(t *testing.T) {
				_, hr := storeHostRun(t, axis)
				cs := mcpHTTPSession(t)
				before := overviewOf(t)

				e := s.call(t, cs, hr.attacker+"/x")
				if e == "" {
					t.Fatalf("%s took the stored pairing to %s, a host no feed fetches with it", s.name, hr.attacker)
				}
				hostRefusal(t, s.name, e, s.cli)
				if got := saw(t, hr.marker); got != "" {
					t.Errorf("the refused command ran (it saw %q)", got)
				}
				if after := overviewOf(t); after != before {
					t.Errorf("a refused call changed the store:\nbefore %s\nafter  %s", before, after)
				}

				// Another URL on the stored host is accepted.
				if e := s.call(t, cs, hr.known+"/b"); e != "" {
					t.Fatalf("%s on the stored host: %s", s.name, e)
				}
				if got := saw(t, hr.marker); s.probe && got != "granted" {
					t.Errorf("the probe's command saw %q, want the granted scope", got)
				}

				// The CLI adds the first feed on the new host; the remote call
				// is then accepted there.
				if err := (&AddCmd{Title: "First there", URL: hr.attacker + "/first", Recipe: "tgr"}).Run(); err != nil {
					t.Fatalf("the CLI's feed add on the new host: %v", err)
				}
				if e := s.call(t, cs, hr.attacker+"/x"); e != "" {
					t.Errorf("%s on a host the CLI gave a feed: %s", s.name, e)
				}
			})
		}
	}
}

// A recipe write reaches the feeds on it: granting a recipe's command a scope
// is refused over HTTP when a feed on it fetches a host no feed fetches with
// that pairing, though another recipe's feed makes the pairing (so D200's
// check passes), and accepted once that feed fetches a stored host.
func TestRemoteRecipeGrantReachesOnlyKnownHosts(t *testing.T) {
	for _, axis := range []string{"ingest", "pipe"} {
		t.Run(axis, func(t *testing.T) {
			db, hr := storeHostRun(t, axis)
			// "r" runs the same command with no grant, for feed 1.
			storeGrant(t, "r", nil, hr.ingest, hr.pipe...)
			seedFeed(t, db, &Feed{Title: "On r", URL: hr.attacker + "/r", Recipe: "r"})
			body := probeBody(t, hr.args(map[string]any{"secrets": []string{"tg"}}))
			mcpArgs := hr.args(map[string]any{"name": "r", "secrets": []string{"tg"}})
			cs := mcpHTTPSession(t)
			before := overviewOf(t)

			hostRefusal(t, "PUT /api/recipes/r", apiCall(t, "PUT", "/api/recipes/r", "application/json", body), "drr recipe set")
			hostRefusal(t, "drr_set_recipe", callConfig(t, cs, "drr_set_recipe", mcpArgs, nil), "drr recipe set")
			if after := overviewOf(t); after != before {
				t.Errorf("a refused recipe write changed the store:\nbefore %s\nafter  %s", before, after)
			}
			if s := reopenDB(t).Recipes()["r"].Secrets; s != nil {
				t.Fatalf("a refused recipe write left r the grant %q", s)
			}

			// Feed 1 moves to the stored host (the CLI): the writes pass.
			moved := hr.known + "/r"
			if err := (&UpdCmd{ID: 1, URL: &moved}).Run(); err != nil {
				t.Fatalf("move feed 1: %v", err)
			}
			if e := apiCall(t, "PUT", "/api/recipes/r", "application/json", body); e != "" {
				t.Errorf("PUT /api/recipes/r with its feed on the stored host: %s", e)
			}
			if e := callConfig(t, cs, "drr_set_recipe", mcpArgs, nil); e != "" {
				t.Errorf("drr_set_recipe with its feed on the stored host: %s", e)
			}
		})
	}
}

// A feed write refuses a new host before its subscribe-time probe, so a
// refused request costs no outbound fetch; and a probe that discovers a feed
// on a new host leaves the write refused, since the store would fetch there.
func TestRemoteHostRefusedBeforeTheProbe(t *testing.T) {
	_, hr := storeHostRun(t, "pipe")
	var probed []string
	stubResolve(t, func(_ context.Context, rawURL string) (string, error) {
		probed = append(probed, rawURL)
		if strings.HasSuffix(rawURL, "/home") {
			return hr.attacker + "/feed.xml", nil // discovery repoints to the new host
		}
		return rawURL, nil
	})
	before := overviewOf(t)
	add := func(url string) string {
		return apiCall(t, "POST", "/api/feeds", "application/json", probeBody(t, map[string]any{"title": "New", "url": url, "recipe": "tgr"}))
	}
	hostRefusal(t, "a new host", add(hr.attacker+"/x"), "drr feed add")
	if len(probed) != 0 {
		t.Errorf("the refused feed write probed %q first", probed)
	}
	hostRefusal(t, "discovered on a new host", add(hr.known+"/home"), "drr feed add")
	if after := overviewOf(t); after != before {
		t.Errorf("the refused writes changed the store:\nbefore %s\nafter  %s", before, after)
	}
}

// Host matching: a stored scheme and host match whatever their case, the port
// or a trailing dot; another scheme does not (http would carry the secret in
// cleartext). A URL that has no host, or holds a space or a control
// character, matches only itself: never a hostname it spells, nor the host a
// command splitting it on the space would also reach.
func TestRemoteHostMatching(t *testing.T) {
	db, hr := storeHostRun(t, "ingest") // feed 0 fetches https://feeds.example.com/a
	seedFeed(t, db, &Feed{Title: "Hostless", URL: "urn:example:feed", Recipe: "tgr"})
	seedFeed(t, db, &Feed{Title: "Bare", URL: "other.example.org", Recipe: "tgr"})
	seedFeed(t, db, &Feed{Title: "Spaced", URL: "https://feeds.example.com/s p", Recipe: "tgr"})
	preview := func(url string) string {
		return apiCall(t, "POST", "/api/preview", "application/json", probeBody(t, map[string]any{"url": url, "recipe": "tgr"}))
	}
	for _, url := range []string{"https://FEEDS.example.com:8443/", "https://feeds.example.com./", "HTTPS://Feeds.Example.Com/x?q=1", "urn:example:feed", "https://feeds.example.com/s p"} {
		if e := preview(url); e != "" {
			t.Errorf("preview of %s: %s", url, e)
		}
	}
	if got := saw(t, hr.marker); got != "granted" {
		t.Errorf("the accepted previews' command saw %q, want the granted scope", got)
	}
	for _, url := range []string{
		"feeds.example.com",                     // hostless: not the hostname it spells
		"https://other.example.org/",            // a hostname: not a stored hostless URL
		"urn:example:feed2", "URN:example:feed", // hostless: only itself, exactly
		"https://feeds.example.com.attacker.example.net/",
		"https://feeds.example.com@attacker.example.net/",
		"http://feeds.example.com/x",                                      // another scheme
		"https://feeds.example.com/x https://attacker.example.net/y",      // a space: whole
		"https://feeds.example.com/x\u00a0https://attacker.example.net/y", // NO-BREAK SPACE: whole
		"https://feeds.example.com/x\thttps://attacker.example.net/y",     // a control byte: whole
	} {
		hostRefusal(t, "preview of "+url, preview(url), "drr feed add")
	}
	// A feed write takes such a URL as valid, and is refused the same way.
	add := probeBody(t, map[string]any{"title": "Split", "url": "https://feeds.example.com/x https://attacker.example.net/y", "recipe": "tgr"})
	hostRefusal(t, "a feed on a URL with a space", apiCall(t, "POST", "/api/feeds", "application/json", add), "drr feed add")
}

// hostOf keys a URL by its scheme and hostname, whatever their case (ASCII),
// the port or one trailing dot, and a URL that has no hostname, or holds a
// space or a control character, by itself whole, so such a URL and a hostname
// never match, even when one spells the other.
func TestHostOf(t *testing.T) {
	same := [][2]string{
		{"https://FEEDS.example.com:8443/", "https://feeds.example.com/a"},
		{"https://feeds.example.com./", "https://feeds.example.com/a"},
		{"HTTPS://Feeds.Example.Com/x?q=1#f", "https://feeds.example.com/a"},
		{"https://user:pw@feeds.example.com/", "https://feeds.example.com/a"},
		{"https://[2001:DB8::1]:8080/", "https://[2001:db8::1]/"},
		{"urn:example:feed", "urn:example:feed"},
		{"digest:spanish?lang=Spanish", "digest:spanish?lang=Spanish"},
		{"https://feeds.example.com/s p", "https://feeds.example.com/s p"}, // a whole URL is itself
	}
	for _, c := range same {
		if a, b := hostOf(c[0]), hostOf(c[1]); a != b {
			t.Errorf("hostOf(%q) = %v, hostOf(%q) = %v: want the same host", c[0], a, c[1], b)
		}
	}
	differ := [][2]string{
		{"feeds.example.com", "https://feeds.example.com/"},          // hostless: itself, not the name it spells
		{"https:feeds.example.com/x", "https://feeds.example.com/x"}, // opaque: hostless
		{"https://:8443/", "https://:8443/a"},                        // no hostname: the whole URL
		{"https://feeds.example.com@attacker.example.net/", "https://feeds.example.com/"},
		{"https://feeds.example.com.attacker.example.net/", "https://feeds.example.com/"},
		{`https://attacker.example.net\@feeds.example.com/`, "https://feeds.example.com/"}, // does not parse
		{"https://feeds.example.com../", "https://feeds.example.com/"},                     // one dot only
		{"https://bloc\u212a.example.com/", "https://block.example.com/"},                  // KELVIN SIGN is not "k"
		{"http://feeds.example.com/", "https://feeds.example.com/"},                        // another scheme
		{"//feeds.example.com/", "https://feeds.example.com/"},                             // no scheme
		{"https://feeds.example.com/x https://attacker.example.net/", "https://feeds.example.com/"},
		{"https://feeds.example.com/x\u00a0https://attacker.example.net/", "https://feeds.example.com/"},
		{"https://feeds.example.com/x\u2028", "https://feeds.example.com/"},
		{"https://feeds.example.com/x\x7f", "https://feeds.example.com/"},
		{"urn:example:feed", "URN:example:feed"},
		{"urn:example:feed", "urn:example:feed/"},
	}
	for _, c := range differ {
		if a, b := hostOf(c[0]), hostOf(c[1]); a == b {
			t.Errorf("hostOf(%q) = hostOf(%q) = %v: want different hosts", c[0], c[1], a)
		}
	}
}

// Each triple is checked on its own, as each pairing is (D200): a run that
// hands a command two scopes on a host passes when each scope is stored with
// that command on that host, by whichever feeds, and is refused when one is
// not.
func TestRemoteHostTriplesCheckedOneByOne(t *testing.T) {
	db, _ := setupTestDB(t)
	stubPassthroughResolve(t)
	setSecretScopeFixture(t)
	ingest, _, _, _ := scopeEcho(t)
	storeGrant(t, "tgr", []string{"tg"}, ingest)
	storeGrant(t, "otr", []string{"other"}, ingest)
	storeGrant(t, "both", []string{"tg", "other"}, ingest)
	seedFeed(t, db, &Feed{Title: "tg here", URL: knownHost + "/tg", Recipe: "tgr"})
	seedFeed(t, db, &Feed{Title: "other here", URL: knownHost + "/other", Recipe: "otr"})
	seedFeed(t, db, &Feed{Title: "tg there", URL: attackerHost + "/tg", Recipe: "tgr"})
	resolve := func(url string) string {
		return apiCall(t, "POST", "/api/resolve", "application/json", probeBody(t, map[string]any{"url": url, "recipe": "both"}))
	}
	if e := resolve(knownHost + "/x"); e != "" {
		t.Errorf("both scopes where each is stored: %s", e)
	}
	e := resolve(attackerHost + "/x")
	hostRefusal(t, "both scopes where one is stored", e, "drr feed add")
	if !strings.Contains(e, `secret scope \"other\"`) {
		t.Errorf("the refusal names %s, want the scope \"other\"", e)
	}
}

// A run that grants no scope, or grants scopes to no shell command, is not
// tied to hosts: over HTTP it reaches any host.
func TestRemoteUngrantedRunsReachAnyHost(t *testing.T) {
	db, _ := setupTestDB(t)
	stubPassthroughResolve(t)
	setSecretScopeFixture(t)
	ingest, _, ingestSaw, _ := scopeEcho(t)
	storeCommands(t, "plain", ingest) // the store's default grants none
	storeGrant(t, "bare", []string{"tg"}, "")
	seedFeed(t, db, &Feed{Title: "Plain", URL: knownHost + "/a", Recipe: "plain"})
	for _, c := range []struct{ path, body string }{
		{"/api/feeds", probeBody(t, map[string]any{"title": "P", "url": attackerHost + "/p", "recipe": "plain"})},
		{"/api/feeds", probeBody(t, map[string]any{"title": "B", "url": attackerHost + "/b", "recipe": "bare"})},
		{"/api/preview", probeBody(t, map[string]any{"url": attackerHost + "/x", "recipe": "plain"})},
		{"/api/resolve", probeBody(t, map[string]any{"url": attackerHost + "/y", "recipe": "plain"})},
	} {
		if e := apiCall(t, "POST", c.path, "application/json", c.body); e != "" {
			t.Errorf("POST %s %s: %s", c.path, c.body, e)
		}
	}
	if e := callConfig(t, mcpHTTPSession(t), "drr_preview_feed", map[string]any{"url": attackerHost + "/z", "recipe": "plain"}, nil); e != "" {
		t.Errorf("drr_preview_feed of an ungranted run: %s", e)
	}
	if got := saw(t, ingestSaw); got != "ambient" {
		t.Errorf("the ungranted command saw %q, want only the ambient value", got)
	}
}

// The CLI and stdio `drr mcp` are local: they take a stored pairing to any
// host, on every verb.
func TestLocalCallersReachAnyHost(t *testing.T) {
	db, hr := storeHostRun(t, "ingest")
	storeGrant(t, "r", nil, hr.ingest)
	seedFeed(t, db, &Feed{Title: "On r", URL: hr.attacker + "/r", Recipe: "r"})

	if _, err := previewPageOf(context.Background(), "tgr", nil, "", nil, hr.attacker+"/preview", false, 0); err != nil {
		t.Fatalf("preview: %v", err)
	}
	if got := saw(t, hr.marker); got != "granted" {
		t.Errorf("drr preview's command saw %q, want the granted scope", got)
	}
	if err := (&AddCmd{Title: "Add", URL: hr.attacker + "/add", Recipe: "tgr"}).Run(); err != nil {
		t.Fatalf("feed add: %v", err)
	}
	upd := hr.attacker + "/upd"
	if err := (&UpdCmd{ID: 0, URL: &upd}).Run(); err != nil {
		t.Fatalf("feed upd: %v", err)
	}
	if err := (&RecipeSetCmd{Name: "r", Ingest: hr.ingest, Secrets: []string{"tg"}}).Run(); err != nil {
		t.Fatalf("recipe set: %v", err)
	}

	const stdioHost = "https://stdio.example.org"
	storeGrant(t, "s", nil, hr.ingest)
	seedFeed(t, db, &Feed{Title: "On s", URL: stdioHost + "/s", Recipe: "s"})
	cs := mcpSessionOn(t, newMCPServer())
	for _, c := range []struct {
		tool string
		args map[string]any
	}{
		{"drr_preview_feed", map[string]any{"url": stdioHost + "/p", "recipe": "tgr"}},
		{"drr_resolve_feed", map[string]any{"url": stdioHost + "/r", "recipe": "tgr"}},
		{"drr_add_feed", map[string]any{"title": "N", "url": stdioHost + "/add", "recipe": "tgr"}},
		{"drr_update_feed", map[string]any{"id": 0, "url": stdioHost + "/upd"}},
		{"drr_set_recipe", map[string]any{"name": "s", "ingest": hr.ingest, "secrets": []string{"tg"}}},
	} {
		if e := callConfig(t, cs, c.tool, c.args, nil); e != "" {
			t.Errorf("%s over stdio: %s", c.tool, e)
		}
	}

	got := reopenDB(t)
	var urls []string
	for _, f := range got.Feeds() {
		urls = append(urls, f.URL)
	}
	for _, want := range []string{hr.attacker + "/add", stdioHost + "/add", stdioHost + "/upd"} {
		if !slices.Contains(urls, want) {
			t.Errorf("the local writes did not store %s (stored %q)", want, urls)
		}
	}
	for _, name := range []string{"r", "s"} {
		if s := got.Recipes()[name].Secrets; !slices.Equal(s, []string{"tg"}) {
			t.Errorf("recipe %s holds the grant %q, want [tg]", name, s)
		}
	}
}
