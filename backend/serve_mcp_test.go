package main

import (
	"crypto/sha256"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/alecthomas/kong"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"drr/internal/jsonx"
)

// D91: the /mcp route, its bearer gate and its guards.

var (
	testMCPToken = strings.Repeat("t", 64)
	testMCPHash  = sha256.Sum256([]byte(testMCPToken))
)

func mcpMux() http.Handler { return newMuxMCP(testShell, mcpHTTPHandler(testMCPHash)) }

const mcpInitBody = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"t","version":"0"}}}`

// mcpPost POSTs an initialize to /mcp with Host localhost; token "" sends no
// Authorization header.
func mcpPost(t *testing.T, h http.Handler, token string, hdr map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(mcpInitBody))
	req.Host = "localhost"
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for k, v := range hdr {
		if k == "Host" {
			req.Host = v
			continue
		}
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestServeMCPAbsentWithoutAToken(t *testing.T) {
	h := newMuxFS(testShell)
	if rec := mcpPost(t, h, "", nil); rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST /mcp = %d, want 405 (the shell)", rec.Code)
	}
	req := httptest.NewRequest(http.MethodGet, "/mcp", nil)
	req.Host = "localhost"
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Errorf("GET /mcp = %d, want 404", rec.Code)
	}
}

func TestServeMCPRequiresTheBearerToken(t *testing.T) {
	setupTestDB(t)
	for name, tok := range map[string]string{"none": "", "short": "x", "wrong": strings.Repeat("u", 64)} {
		rec := mcpPost(t, mcpMux(), tok, nil)
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("%s: code = %d, want 401", name, rec.Code)
		}
		if got := rec.Header().Get("WWW-Authenticate"); got != "Bearer" {
			t.Errorf("%s: WWW-Authenticate = %q, want Bearer", name, got)
		}
		if !strings.Contains(rec.Body.String(), "unauthorized") {
			t.Errorf("%s: body = %q, want unauthorized", name, rec.Body.String())
		}
	}
	rec := mcpPost(t, mcpMux(), testMCPToken, nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("right token: code = %d, body %s", rec.Code, rec.Body.String())
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/json") {
		t.Errorf("Content-Type = %q, want application/json", ct)
	}
	if b := rec.Body.String(); !strings.Contains(b, `"serverInfo"`) || !strings.Contains(b, `"drr"`) {
		t.Errorf("body = %s, want the initialize result naming drr", b)
	}
	rec = mcpPost(t, mcpMux(), testMCPToken, map[string]string{"Authorization": "bearer " + testMCPToken})
	if rec.Code != http.StatusOK {
		t.Errorf("lower-case scheme: code = %d, want 200", rec.Code)
	}
}

func TestServeMCPCarriesTheAPIHeaders(t *testing.T) {
	setupTestDB(t)
	for name, tok := range map[string]string{"401": "", "200": testMCPToken} {
		rec := mcpPost(t, mcpMux(), tok, nil)
		want := map[string]string{
			"Content-Security-Policy": webUICSP,
			"X-Content-Type-Options":  "nosniff",
			"Referrer-Policy":         "no-referrer",
			"X-Frame-Options":         "DENY",
		}
		for k, v := range want {
			if got := rec.Header().Get(k); got != v {
				t.Errorf("%s: %s = %q, want %q", name, k, got, v)
			}
		}
	}
}

func TestServeMCPGuards(t *testing.T) {
	setupTestDB(t)
	for name, hdr := range map[string]map[string]string{
		"foreign Host":   {"Host": "evil.example.com"},
		"foreign Origin": {"Origin": "https://evil.example.com"},
	} {
		if rec := mcpPost(t, mcpMux(), testMCPToken, hdr); rec.Code != http.StatusForbidden {
			t.Errorf("%s: code = %d, want 403", name, rec.Code)
		}
	}
	// Node's fetch sends browser fetch metadata and no Origin.
	rec := mcpPost(t, mcpMux(), testMCPToken, map[string]string{"Sec-Fetch-Mode": "cors", "Sec-Fetch-Dest": "empty"})
	if rec.Code != http.StatusOK {
		t.Errorf("fetch metadata without Origin: code = %d, want 200", rec.Code)
	}
	req := httptest.NewRequest(http.MethodOptions, "/mcp", nil)
	req.Host = "localhost"
	req.Header.Set("Origin", "https://evil.example.com")
	req.Header.Set("Access-Control-Request-Method", "POST")
	pre := httptest.NewRecorder()
	mcpMux().ServeHTTP(pre, req)
	for k := range pre.Header() {
		if strings.HasPrefix(k, "Access-Control-Allow-") {
			t.Errorf("preflight answered with %s", k)
		}
	}
}

// bearerRT adds the token to every request of an SDK client.
type bearerRT struct{ token string }

func (b bearerRT) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+b.token)
	return http.DefaultTransport.RoundTrip(r)
}

// mcpHTTPSession connects the SDK client to a real listener serving /mcp.
func mcpHTTPSession(t *testing.T) *mcp.ClientSession {
	t.Helper()
	srv := httptest.NewServer(mcpMux()) // Host 127.0.0.1:<port>, loopback
	t.Cleanup(srv.Close)
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "drr-test", Version: "0"}, nil).
		Connect(ctx, &mcp.StreamableClientTransport{
			Endpoint:   srv.URL + "/mcp",
			HTTPClient: &http.Client{Transport: bearerRT{token: testMCPToken}},
		}, nil)
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	t.Cleanup(func() { cs.Close() })
	return cs
}

func TestServeMCPToolsOverHTTP(t *testing.T) {
	db, _ := setupTestDB(t)
	seedFeed(t, db, &Feed{Title: "Over HTTP", URL: "https://example.com/feed.xml"})
	cs := mcpHTTPSession(t)

	tools, err := cs.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	var names []string
	for _, tl := range tools.Tools {
		names = append(names, tl.Name)
	}
	slices.Sort(names)
	want := []string{
		"drr_add_feed", "drr_feed_health", "drr_fetch", "drr_get_article",
		"drr_get_checkpoint", "drr_get_trace", "drr_keep_traces", "drr_list_articles", "drr_list_categories", "drr_list_traces", "drr_list_transforms", "drr_list_watch_rules",
		"drr_mark_lane_read", "drr_mark_read", "drr_overview",
		"drr_preview_feed", "drr_remove_category", "drr_remove_recipe", "drr_remove_transform", "drr_remove_watch_rule", "drr_replay",
		"drr_resolve_feed", "drr_save", "drr_set_category", "drr_set_checkpoint", "drr_set_recipe", "drr_set_relevance_profile", "drr_set_transform", "drr_set_tree_sources",
		"drr_set_watch_rule", "drr_update_feed",
	}
	if !slices.Equal(names, want) {
		t.Errorf("tools = %v, want %v", names, want)
	}

	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "drr_overview"})
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	if res.IsError {
		t.Fatalf("drr_overview reported an error: %s", rawJSON(t, res.Content))
	}
	var got overviewOut
	if err := jsonx.Unmarshal([]byte(rawJSON(t, res.StructuredContent)), &got); err != nil {
		t.Fatalf("decode structured content: %v", err)
	}
	if len(got.Store.Feeds) != 1 || got.Store.Feeds[0].Title != "Over HTTP" {
		t.Errorf("store feeds = %+v, want the seeded feed", got.Store.Feeds)
	}
}

// TestFetchExclusionsBindMCPFetchOverHTTP is TestFetchExclusionsBindMCPFetch
// through the HTTP transport: the process's exclusions bind /mcp too (D91).
func TestFetchExclusionsBindMCPFetchOverHTTP(t *testing.T) {
	db, _ := setupTestDB(t)
	allowLoopback(t)
	kept, _ := countingFeed(t, db, "Kept", "news")
	skipped, skippedHits := countingFeed(t, db, "Skipped", "tg/private")
	setExclusions(t, excludeFilter{ExcludeTag: []string{"tg"}})
	cs := mcpHTTPSession(t)

	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "drr_fetch", Arguments: map[string]any{}})
	if err != nil {
		t.Fatal(err)
	}
	if res.IsError {
		t.Fatalf("drr_fetch error: %s", rawJSON(t, res.Content))
	}
	var out fetchOut
	if err := jsonx.Unmarshal([]byte(rawJSON(t, res.StructuredContent)), &out); err != nil {
		t.Fatal(err)
	}
	var ids []int
	for _, p := range out.Feeds {
		ids = append(ids, p.ID)
	}
	if !slices.Equal(ids, []int{kept.id}) || skippedHits.Load() != 0 {
		t.Fatalf("drr_fetch fetched %v (excluded server hits %d); want only feed %d", ids, skippedHits.Load(), kept.id)
	}

	res, err = cs.CallTool(ctx, &mcp.CallToolParams{Name: "drr_fetch", Arguments: map[string]any{"feed_ids": []int{skipped.id}}})
	if err != nil {
		t.Fatal(err)
	}
	if !res.IsError || !strings.Contains(rawJSON(t, res.Content), "excluded from fetching in this process") {
		t.Fatalf("fetch of an excluded feed: IsError=%v content=%s", res.IsError, rawJSON(t, res.Content))
	}
}

// D91: a bad token file fails the start before the store opens or anything listens.
func TestServeRefusesABadMCPTokenFileBeforeListening(t *testing.T) {
	testGlobals(t, Globals{})
	bad := writeTokenFile(t, "short", 0o600)
	done := make(chan error, 1)
	go func() {
		done <- (&ServeCmd{Addr: "127.0.0.1:0", Summary: testSummaryFlags(""), MCPTokenFile: bad}).Run()
	}()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "shorter than 32 characters") || !strings.Contains(err.Error(), bad) {
			t.Fatalf("Run = %v, want an error naming %s and \"shorter than 32 characters\"", err, bad)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("serve is still running with a bad MCP token file: it did not refuse the start")
	}
}

// D91: --mcp-token-file reads DRR_SERVE_MCP_TOKEN_FILE.
func TestServeMCPTokenFileFromTheEnv(t *testing.T) {
	t.Setenv("DRR_SERVE_MCP_TOKEN_FILE", "/x/token")
	resetGlobals(t)
	var cli CLI
	parser, err := kong.New(&cli, kongOptions(nil)...)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := parser.Parse([]string{"serve"}); err != nil {
		t.Fatal(err)
	}
	if cli.Serve.MCPTokenFile != "/x/token" {
		t.Errorf("MCPTokenFile = %q, want /x/token", cli.Serve.MCPTokenFile)
	}
}
