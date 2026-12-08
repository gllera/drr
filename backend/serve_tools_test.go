package main

import (
	"context"
	"fmt"
	"net/http"
	neturl "net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"drr/internal/jsonx"
	"drr/mod"
)

const sampleRSS = `<?xml version="1.0"?><rss version="2.0"><channel>
<title>S</title>
<item><title>Hello</title><link>https://e.example/a</link><description>&lt;p&gt;Body&lt;/p&gt;</description></item>
</channel></rss>`

// probeBody is the JSON body the two probe routes take.
func probeBody(t *testing.T, fields map[string]any) string {
	t.Helper()
	b, err := jsonx.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestPreview(t *testing.T) {
	setupTestDB(t)
	allowLoopback(t)
	url := rssServer(t)

	rec := doReq(t, newMux(), "POST", "/api/preview", probeBody(t, map[string]any{"url": url}))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d (%s)", rec.Code, rec.Body)
	}
	var got []previewArticle
	if err := jsonx.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(got) != 1 || got[0].Title != "Hello" {
		t.Fatalf("got %+v", got)
	}
	if got[0].Link != "https://e.example/a" {
		t.Errorf("link = %q, want https://e.example/a", got[0].Link)
	}
	if !strings.Contains(got[0].Content, "Body") {
		t.Errorf("content = %q, want it to contain Body", got[0].Content)
	}
}

// TestRenderPreviewDropsFilteredItem exercises renderPreview's i.Drop skip: a
// #filter drop_title pipe override fetches, processes, then DROPS the matching
// item instead of returning it.
func TestRenderPreviewDropsFilteredItem(t *testing.T) {
	setupTestDB(t)
	allowLoopback(t)
	url := rssServer(t)

	recipes := map[string]Recipe{"default": {Pipe: []string{"#sanitize", "#minify"}}}
	items, err := renderPreview(ctx, recipes, "default", []string{"#filter drop_title=/Hello/"}, "", nil, url)
	if err != nil {
		t.Fatalf("renderPreview: %v", err)
	}
	if len(items) != 0 {
		t.Fatalf("got %d items, want 0 (Hello dropped by #filter)", len(items))
	}
}

// TestRenderPreviewDefaultOverrideResolvesRecipe pins the feed-level override
// semantics of a ["#default"] pipe override: it expands to the *recipe's*
// effective pipe, not the global default's. Proven by pointing the same
// override at a filtering recipe (item dropped) vs the plain default (item
// kept).
func TestRenderPreviewDefaultOverrideResolvesRecipe(t *testing.T) {
	setupTestDB(t)
	allowLoopback(t)
	url := rssServer(t)

	recipes := map[string]Recipe{
		"default": {Pipe: []string{"#sanitize", "#minify"}},
		"dropper": {Pipe: []string{"#filter drop_title=/Hello/"}},
	}
	dropped, err := renderPreview(ctx, recipes, "dropper", []string{"#default"}, "", nil, url)
	if err != nil {
		t.Fatalf("renderPreview dropper: %v", err)
	}
	if len(dropped) != 0 {
		t.Fatalf("got %d items, want 0 (#default expanded to dropper's filtering pipe)", len(dropped))
	}

	kept, err := renderPreview(ctx, recipes, "default", []string{"#default"}, "", nil, url)
	if err != nil {
		t.Fatalf("renderPreview default: %v", err)
	}
	if len(kept) != 1 {
		t.Fatalf("got %d items, want 1 (#default expanded to the default recipe, keeps Hello)", len(kept))
	}
}

func TestPreviewRequiresURL(t *testing.T) {
	setupTestDB(t)
	rec := doReq(t, newMux(), "POST", "/api/preview", `{}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", rec.Code)
	}
}

// previewTitles POSTs body to /api/preview and returns the processed
// articles' titles.
func previewTitles(t *testing.T, body string) []string {
	t.Helper()
	rec := doReq(t, newMux(), "POST", "/api/preview", body)
	if rec.Code != http.StatusOK {
		t.Fatalf("preview status = %d (%s)", rec.Code, rec.Body)
	}
	var arts []previewArticle
	if err := jsonx.Unmarshal(rec.Body.Bytes(), &arts); err != nil {
		t.Fatalf("decode: %v", err)
	}
	titles := make([]string, 0, len(arts))
	for _, a := range arts {
		titles = append(titles, a.Title)
	}
	return titles
}

// The body's recipe, pipe and ingest reach the probes with feed-level
// semantics. Each preview case is built so that a dropped field changes the
// answer: without its recipe or its pipe the feed's "Hello" survives, and
// without its ingest the feed itself is read instead.
func TestProbeBodyOverrides(t *testing.T) {
	setupTestDB(t)
	allowLoopback(t)
	url := rssServer(t)
	if err := withDB(true, func(ctx context.Context, db *DB) error {
		return setRecipe(ctx, db, "dropper", "", []string{"#filter drop_title=/Hello/"}, nil)
	}); err != nil {
		t.Fatalf("seed recipe: %v", err)
	}

	if got := previewTitles(t, probeBody(t, map[string]any{"url": url, "pipe": []string{"#filter drop_title=/Hello/"}})); len(got) != 0 {
		t.Errorf("preview with a dropping pipe override = %q, want none", got)
	}
	if got := previewTitles(t, probeBody(t, map[string]any{"url": url, "recipe": "dropper"})); len(got) != 0 {
		t.Errorf("preview through a dropping recipe = %q, want none", got)
	}
	ingest := `printf '{"items":[{"title":"from ingest","link":"https://e.example/i"}]}'`
	wire := `printf '{"title":"wire","items":[]}'`
	// A probe over HTTP runs only a stored command (D114): the CLI's path stores both first.
	storeCommands(t, "held", ingest)
	storeCommands(t, "held-wire", wire)
	if got := previewTitles(t, probeBody(t, map[string]any{"url": url, "ingest": ingest})); len(got) != 1 || got[0] != "from ingest" {
		t.Errorf("preview with an ingest override = %q, want [\"from ingest\"]", got)
	}

	rec := doReq(t, newMux(), "POST", "/api/resolve",
		probeBody(t, map[string]any{"url": "https://x.example/f", "ingest": wire}))
	if rec.Code != http.StatusOK {
		t.Fatalf("resolve status = %d (%s)", rec.Code, rec.Body)
	}
	var got struct {
		Title string `json:"title"`
	}
	if err := jsonx.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if got.Title != "wire" {
		t.Errorf("resolve with an ingest override: title = %q, want %q", got.Title, "wire")
	}
}

// The probes run the ingest (and, for preview, the pipe) they are handed, so
// they answer POST only: a GET — anything a URL alone can trigger — runs
// nothing.
func TestProbesRefuseGET(t *testing.T) {
	setupTestDB(t)
	marker := filepath.Join(t.TempDir(), "ran")
	q := neturl.Values{"url": {"https://x.example/f"}, "ingest": {"touch " + marker}}
	for _, path := range []string{"/api/preview", "/api/resolve"} {
		rec := doReq(t, newMux(), "GET", path+"?"+q.Encode(), "")
		if rec.Code != http.StatusMethodNotAllowed {
			t.Errorf("GET %s = %d, want 405 (%s)", path, rec.Code, rec.Body)
		}
		if _, err := os.Stat(marker); err == nil {
			t.Fatalf("GET %s ran its ingest command", path)
		}
	}
}

// POST /api/resolve reads the wire's own label: the feed-level title, the item
// count, and the (possibly discovery-resolved) feed URL — what the add-feed
// dialog pre-fills before the operator commits.
func TestResolve(t *testing.T) {
	setupTestDB(t)
	allowLoopback(t)
	url := rssServer(t)

	rec := doReq(t, newMux(), "POST", "/api/resolve", probeBody(t, map[string]any{"url": url}))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d (%s)", rec.Code, rec.Body)
	}
	var got struct {
		URL   string `json:"url"`
		Title string `json:"title"`
		Items int    `json:"items"`
	}
	if err := jsonx.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if got.URL != url || got.Title != "S" || got.Items != 1 {
		t.Fatalf("got %+v, want url=%s title=S items=1", got, url)
	}
}

func TestResolveInvalidURL(t *testing.T) {
	setupTestDB(t)
	rec := doReq(t, newMux(), "POST", "/api/resolve", `{"url":"notaurl"}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", rec.Code)
	}
}

func TestServeExportImportRoundTrip(t *testing.T) {
	db, _ := setupTestDB(t)
	stubPassthroughResolve(t)
	seedFeed(t, db, &Feed{Title: "Alpha", URL: "https://a.example/feed", Tag: "news"})

	exp := doReq(t, newMux(), "GET", "/api/export", "")
	if exp.Code != http.StatusOK {
		t.Fatalf("export = %d", exp.Code)
	}
	opml := exp.Body.String()
	if !strings.Contains(opml, "https://a.example/feed") {
		t.Fatalf("export missing feed: %s", opml)
	}

	// Fresh store; import the exported OPML.
	setupTestDB(t)
	stubPassthroughResolve(t)
	imp := doRawReq(t, newMux(), "POST", "/api/import", "application/xml", opml)
	if imp.Code != http.StatusOK {
		t.Fatalf("import = %d (%s)", imp.Code, imp.Body)
	}
	ov := doReq(t, newMux(), "GET", "/api/overview", "")
	if !strings.Contains(ov.Body.String(), "https://a.example/feed") {
		t.Fatalf("imported feed not listed in overview: %s", ov.Body)
	}
}

func TestHandleImportTagOverrideSkipsGroupResolution(t *testing.T) {
	setupTestDB(t)
	stubPassthroughResolve(t) // keep the feed (else it lands in skipped, tagless)
	// A numeric-only folder name ("2024") makes resolveTag/normalizeGroupName error;
	// a ?tag= override must skip that resolution (the CLI -g does).
	opml := `<opml version="2.0"><body><outline text="2024">` +
		`<outline text="Alpha" type="rss" xmlUrl="https://a.example/feed"/></outline></body></opml>`
	rec := doRawReq(t, newMux(), "POST", "/api/import?tag=mytag&dry_run=1", "application/xml", opml)
	if rec.Code != http.StatusOK {
		t.Fatalf("import status = %d, body %s", rec.Code, rec.Body.String())
	}
	// The override tag reached the resolved feed (numeric-folder resolution skipped).
	var got struct {
		Feeds []struct {
			Tag string `json:"tag"`
		} `json:"feeds"`
	}
	if err := jsonx.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(got.Feeds) != 1 || got.Feeds[0].Tag != "mytag" {
		t.Fatalf("feeds = %+v, want one feed tagged \"mytag\"", got.Feeds)
	}
}

// A malformed OPML upload is a 400 from ParseOPMLBytes, before any walk or probe.
func TestHandleImportMalformedOPML(t *testing.T) {
	setupTestDB(t)
	rec := doRawReq(t, newMux(), "POST", "/api/import", "application/xml", "not-xml")
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400 (%s)", rec.Code, rec.Body)
	}
}

// handleResolve, past the validFeedURL guard, 400s when the fetch itself fails.
// A valid-form loopback URL is blocked by the SSRF guard (allowLoopback NOT
// enabled), so previewFetch errors — exercising handleResolve's previewFetch
// error branch (only the validFeedURL guard was previously covered).
func TestResolveFetchFails(t *testing.T) {
	setupTestDB(t)
	rec := doReq(t, newMux(), "POST", "/api/resolve", `{"url":"http://127.0.0.1:9/feed"}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400 (fetch failure)", rec.Code)
	}
}

// TestSetStoreDedupDefault drives PUT /api/dedup — the GUI twin of `drr store dedup
// --days N`: it persists the store-wide default and echoes the effective value,
// with 0 resetting to the built-in default.
func TestSetStoreDedupDefault(t *testing.T) {
	setupTestDB(t)

	rec := doReq(t, newMux(), "PUT", "/api/dedup", `{"days":14}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d (%s)", rec.Code, rec.Body)
	}
	var got map[string]int
	if err := jsonx.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if got["dedup_days"] != 14 {
		t.Fatalf("echo dedup_days = %d, want 14", got["dedup_days"])
	}
	if got := reopenDB(t).DedupDays(); got != 14 {
		t.Fatalf("stored DedupDays = %d, want 14", got)
	}

	// 0 stores 0 but the echo reports the effective built-in default.
	rec = doReq(t, newMux(), "PUT", "/api/dedup", `{"days":0}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("reset status = %d (%s)", rec.Code, rec.Body)
	}
	got = map[string]int{}
	if err := jsonx.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if got["dedup_days"] != defaultDedupDays {
		t.Fatalf("echo after reset = %d, want built-in default %d", got["dedup_days"], defaultDedupDays)
	}
}

// The store default has no off switch: a negative value is a 400 (a per-feed -1
// is the disable lever, not this).
func TestSetStoreDedupRejectsNegative(t *testing.T) {
	setupTestDB(t)
	rec := doReq(t, newMux(), "PUT", "/api/dedup", `{"days":-1}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400 (%s)", rec.Code, rec.Body)
	}
}

// GET /api/export?format=json serves the lossless configuration document
// (OPML, the default, drops every processing field).
func TestServeExportJSONFormat(t *testing.T) {
	db, _ := setupTestDB(t)
	stubPassthroughResolve(t)
	seedFeed(t, db, &Feed{Title: "Alpha", URL: "https://a.example/feed", Tag: "news", ExpireDays: 30, DedupTitle: true})

	res := doReq(t, newMux(), "GET", "/api/export?format=json", "")
	if res.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", res.Code)
	}
	if ct := res.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Errorf("Content-Type = %q, want application/json", ct)
	}
	var doc configDoc
	if err := jsonx.Unmarshal(res.Body.Bytes(), &doc); err != nil {
		t.Fatalf("body is not a config document: %v\n%s", err, res.Body)
	}
	if doc.Version != configExportVersion {
		t.Errorf("version = %d, want %d", doc.Version, configExportVersion)
	}
	// The fields OPML would have dropped must be present.
	if len(doc.Feeds) != 1 || doc.Feeds[0].ExpireDays != 30 || !doc.Feeds[0].DedupTitle {
		t.Errorf("json export is lossy: %+v", doc.Feeds)
	}

	// No format param ⇒ OPML, unchanged.
	opml := doReq(t, newMux(), "GET", "/api/export", "")
	if ct := opml.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/x-opml") {
		t.Errorf("default Content-Type = %q, want text/x-opml", ct)
	}
	if !strings.Contains(opml.Body.String(), "<opml") {
		t.Errorf("default export is not OPML: %s", opml.Body)
	}
}

// --- SEC5: the PROBE surfaces' secret-scope gate ----------------------------
//
// grantSecrets (feed.go) is SEC5's second, hand-written gate — the one the
// probe surfaces use, where Feed.Fetch inlines the same steps for the real
// fetch. Three call sites depend on it: renderPreview (cmd_preview.go),
// handleResolve (serve_tools.go) and mcpResolveFeed (mcp_tools.go).
//
// It is UNTESTABLE BY ACCIDENT, and that is the whole reason these fixtures
// exist. The grant is fail-CLOSED by design — an unstamped ctx merges no
// secrets at all (mod.WithSecretScopes / mod.SubprocessEnv) — so every way of
// getting it wrong is SILENT: dropping the call, or resolving the wrong scope
// list, raises no error anywhere. It merely hands a third-party ingest/pipe
// command either every credential the box holds or none of them. Line coverage
// is actively misleading here: grantSecrets EXECUTES on all three paths, so it
// reads ~83% covered while nothing observes its EFFECT.
//
// The only observable is the subprocess environment itself, so both fixtures
// below make an external command REPORT what it sees: the pipe step writes the
// scoped var to a file, the ingest strategy returns it as the wire's title.

// secretScopeEnv is the var drr.yaml's "tg" scope overrides. It is set in the
// ambient environment too, so "granted" vs "ambient" distinguishes a real
// grant from a merely-inherited process env — an over-grant and a revocation
// are then two different wrong answers rather than one absent value.
// G101 reads any const whose name contains "secret" as a leaked credential.
// This is the NAME of an environment variable, in a test; the values it
// carries ("granted"/"ambient") are the assertion, not a secret.
//
//nolint:gosec // G101: an env-var name, not a credential
const secretScopeEnv = "SRR_TEST_SCOPED"

// setSecretScopeFixture declares one drr.yaml scope ("tg") that overrides
// secretScopeEnv, plus the ambient value it must beat.
func setSecretScopeFixture(t *testing.T) {
	t.Helper()
	t.Setenv(secretScopeEnv, "ambient")
	t.Cleanup(func() { mod.SetSecrets(nil) })
	mod.SetSecrets(map[string]map[string]string{"tg": {secretScopeEnv: "granted"}})
}

// seedSecretEchoRecipe commits a recipe that grants scopes and whose INGEST is
// an external command echoing the scoped var back as the feed's own title.
// previewFetch — the only thing the two resolve surfaces run — never executes
// a pipe, so the ingest strategy is the sole place their subprocess
// environment is observable.
func seedSecretEchoRecipe(t *testing.T, name string, scopes ...string) {
	t.Helper()
	cmd := fmt.Sprintf(`printf '{"title":"%%s","items":[]}' "$%s"`, secretScopeEnv)
	if err := withDB(true, func(ctx context.Context, db *DB) error {
		return setRecipe(ctx, db, name, cmd, nil, scopes)
	}); err != nil {
		t.Fatalf("seed %q recipe: %v", name, err)
	}
}

// renderPreview stamps the grant onto ctx before both the ingest probe and the
// pipe, exactly as a real fetch does — so an external PIPE step sees a scoped
// secret only when the caller's secretsOverride (the feed-level axis) or the
// recipe grants it. Ungranted, the very same command sees only the ambient
// value.
func TestRenderPreviewSecretScopeGrant(t *testing.T) {
	setupTestDB(t)
	allowLoopback(t)
	feedURL := rssServer(t)
	setSecretScopeFixture(t)

	// The recipe grants nothing, so whatever the step sees came from the
	// secretsOverride argument alone.
	recipes := map[string]Recipe{defaultRecipeName: {Pipe: []string{"#sanitize"}}}

	run := func(secretsOverride []string) string {
		t.Helper()
		out := filepath.Join(t.TempDir(), "v.txt")
		// Trailing `cat` republishes the item verbatim on stdout — the external
		// mod protocol's no-op — so the capture step observes and changes nothing.
		step := fmt.Sprintf(`printf '%%s' "$%s" > %q; cat`, secretScopeEnv, out)
		items, err := renderPreview(ctx, recipes, defaultRecipeName, []string{step}, "", secretsOverride, feedURL)
		if err != nil {
			t.Fatalf("renderPreview: %v", err)
		}
		if len(items) != 1 {
			t.Fatalf("got %d items, want 1 (the capture step is a no-op)", len(items))
		}
		data, err := os.ReadFile(out)
		if err != nil {
			t.Fatalf("read captured env: %v", err)
		}
		return string(data)
	}

	if got := run([]string{"tg"}); got != "granted" {
		t.Errorf("granted override: pipe step saw %q, want %q", got, "granted")
	}
	if got := run(nil); got != "ambient" {
		t.Errorf("ungranted preview: pipe step saw %q, want the ambient %q", got, "ambient")
	}
}

// POST /api/preview hands the body's secrets to grantSecrets as the feed-level
// axis, so a feed whose ingest needs a scope it grants itself previews with it.
// The recipe grants nothing, so whatever the ingest sees came from the body.
func TestPreviewSecretScopeGrant(t *testing.T) {
	db, _ := setupTestDB(t)
	setSecretScopeFixture(t)

	ingest := fmt.Sprintf(`printf '{"items":[{"title":"%%s","link":"https://e.example/i"}]}' "$%s"`, secretScopeEnv)
	// A probe over HTTP runs only a stored command (D114), with a scope only
	// where the store pairs that command with it (D200), on a host a stored
	// feed fetches with that pairing (D202): the CLI's path stores
	// the pairing first, on a recipe the probe does not use, and a feed on it.
	storeGrant(t, "held", []string{"tg"}, ingest)
	storeFeedsOn(t, db, "held", "https://x.example")
	title := func(secrets []string) string {
		t.Helper()
		got := previewTitles(t, probeBody(t, map[string]any{"url": "https://x.example/f", "ingest": ingest, "secrets": secrets}))
		if len(got) != 1 {
			t.Fatalf("preview = %q, want one article", got)
		}
		return got[0]
	}

	if got := title([]string{"tg"}); got != "granted" {
		t.Errorf("granted scope: ingest command saw %q, want %q", got, "granted")
	}
	if got := title(nil); got != "ambient" {
		t.Errorf("ungranted preview: ingest command saw %q, want the ambient %q", got, "ambient")
	}
}

// POST /api/resolve probes a URL through a recipe's ingest and must resolve the
// same grant the real fetch would: an external ingest needing its credentials
// has to get them here too, and only the scopes the request names.
func TestResolveSecretScopeGrant(t *testing.T) {
	db, _ := setupTestDB(t)
	setSecretScopeFixture(t)
	seedSecretEchoRecipe(t, "probe")
	// Over HTTP the scope reaches the command only where the store pairs them
	// (D200), on a host a stored feed fetches with that pairing
	// (D202): the CLI's path stores the pairing on a recipe the
	// probe does not use, and a feed on it.
	seedSecretEchoRecipe(t, "held", "tg")
	storeFeedsOn(t, db, "held", "https://x.example")

	// The URL is never dereferenced — the external ingest ignores it — but it
	// still has to clear handleResolve's validFeedURL gate.
	title := func(secrets []string) string {
		t.Helper()
		body := probeBody(t, map[string]any{"url": "https://x.example/f", "recipe": "probe", "secrets": secrets})
		rec := doReq(t, newMux(), "POST", "/api/resolve", body)
		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d (%s)", rec.Code, rec.Body)
		}
		var got struct {
			Title string `json:"title"`
		}
		if err := jsonx.Unmarshal(rec.Body.Bytes(), &got); err != nil {
			t.Fatalf("decode: %v", err)
		}
		return got.Title
	}

	if got := title([]string{"tg"}); got != "granted" {
		t.Errorf("granted scope: ingest command saw %q, want %q", got, "granted")
	}
	if got := title(nil); got != "ambient" {
		t.Errorf("ungranted resolve: ingest command saw %q, want the ambient %q", got, "ambient")
	}
}
