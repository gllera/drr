package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alecthomas/kong"

	"drr/sqlstore"
)

// D13/D45: the process's fetch exclusions bind every fetch path of the
// process, not only the loop: the admin page's fetch-all and per-feed fetch,
// MCP drr_fetch and `drr fetch`.

// setExclusions installs a process's exclusions for one test.
func setExclusions(t *testing.T, ex excludeFilter) {
	t.Helper()
	fetchExclusions = ex
	t.Cleanup(func() { fetchExclusions = excludeFilter{} })
}

// countingFeed seeds a feed served by a sampleRSS server that counts its
// requests.
func countingFeed(t *testing.T, db *DB, title, tag string) (*Feed, *atomic.Int64) {
	t.Helper()
	var hits atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/rss+xml")
		w.Write([]byte(sampleRSS))
	}))
	t.Cleanup(srv.Close)
	f := &Feed{Title: title, URL: srv.URL, Tag: tag}
	seedFeed(t, db, f)
	return f, &hits
}

// postFetch runs POST /api/fetch[?id=…] against a test server and returns the
// SSE body.
func postFetch(t *testing.T, srv *httptest.Server, query string) string {
	t.Helper()
	res, err := http.Post(srv.URL+"/api/fetch"+query, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	return string(body)
}

// The admin page's fetch-all skips an excluded feed (its server is never hit)
// and fetches the rest; naming the excluded feed reports the refusal in-band.
func TestFetchExclusionsBindTheAdminFetches(t *testing.T) {
	db, _, _ := setupTestDB(t)
	allowLoopback(t)
	kept, keptHits := countingFeed(t, db, "Kept", "")
	skipped, skippedHits := countingFeed(t, db, "Skipped", "")
	setExclusions(t, excludeFilter{ExcludeFeed: []int{skipped.id}})
	srv := httptest.NewServer(newMux())
	t.Cleanup(srv.Close)

	if body := postFetch(t, srv, ""); !strings.Contains(body, "event: done") {
		t.Fatalf("fetch-all stream:\n%s", body)
	}
	if keptHits.Load() != 1 || skippedHits.Load() != 0 {
		t.Fatalf("server hits: kept %d, excluded %d; want 1 and 0", keptHits.Load(), skippedHits.Load())
	}
	if feedTotal(t, kept.id) != 1 || feedTotal(t, skipped.id) != 0 {
		t.Fatalf("totals: kept %d, excluded %d; want 1 and 0", feedTotal(t, kept.id), feedTotal(t, skipped.id))
	}

	body := postFetch(t, srv, "?id="+strconv.Itoa(skipped.id))
	if !strings.Contains(body, "event: error") || !strings.Contains(body, "excluded from fetching in this process") {
		t.Fatalf("fetch of the excluded id: stream\n%s\nwant an in-band error naming the exclusion", body)
	}
	if skippedHits.Load() != 0 {
		t.Fatal("the excluded feed's server was hit")
	}
}

// MCP drr_fetch: an excluded feed (here by tag, hierarchically) is skipped by
// a fetch of everything, and naming it is a tool error.
func TestFetchExclusionsBindMCPFetch(t *testing.T) {
	db, _, _ := setupTestDB(t)
	allowLoopback(t)
	kept, _ := countingFeed(t, db, "Kept", "news")
	skipped, skippedHits := countingFeed(t, db, "Skipped", "tg/private")
	setExclusions(t, excludeFilter{ExcludeTag: []string{"tg"}})

	_, out, err := mcpFetch(ctx, nil, fetchIn{})
	if err != nil {
		t.Fatal(err)
	}
	var ids []int
	for _, p := range out.Feeds {
		ids = append(ids, p.ID)
	}
	if !slices.Equal(ids, []int{kept.id}) || skippedHits.Load() != 0 {
		t.Fatalf("drr_fetch fetched %v (excluded server hits %d); want only feed %d", ids, skippedHits.Load(), kept.id)
	}
	_, _, err = mcpFetch(ctx, nil, fetchIn{FeedIDs: []int{skipped.id}})
	wantErr(t, err, "excluded from fetching in this process")
}

// `drr fetch -i N` naming a feed the process excludes is an error (exit 1),
// not an empty cycle.
func TestFetchCLIRefusesAnExcludedFeedID(t *testing.T) {
	db, _, _ := setupTestDB(t)
	allowLoopback(t)
	f, hits := countingFeed(t, db, "F", "")
	setExclusions(t, excludeFilter{})
	cmd := &FetchCmd{feedFilter: feedFilter{
		includeFilter: includeFilter{Feed: []int{f.id}},
		excludeFilter: excludeFilter{ExcludeFeed: []int{f.id}},
	}}
	err := cmd.Run()
	if err == nil || !strings.Contains(err.Error(), "excluded from fetching in this process") {
		t.Fatalf("Run = %v, want the exclusion refusal", err)
	}
	if code := exitCodeFor(err); code != exitGeneric || hits.Load() != 0 {
		t.Fatalf("exit code %d, server hits %d; want %d and 0", code, hits.Load(), exitGeneric)
	}
}

// drr serve installs its exclusions before anything else, so its admin
// fetches are bound from the start.
func TestServeInstallsItsFetchExclusions(t *testing.T) {
	dir := testGlobals(t, Globals{})
	setExclusions(t, excludeFilter{})
	// A data dir serve cannot open makes Run return right after its first
	// steps instead of listening.
	if err := os.WriteFile(filepath.Join(dir, sqlstore.FileName), []byte("not a database"), 0o640); err != nil {
		t.Fatal(err)
	}
	want := excludeFilter{ExcludeTag: []string{"tg"}, ExcludeFeed: []int{4}}
	cmd := &ServeCmd{Addr: "127.0.0.1:0", feedFilter: feedFilter{excludeFilter: want}}
	if err := cmd.Run(); err == nil {
		t.Fatal("Run on an unopenable data dir = nil")
	}
	if !slices.Equal(fetchExclusions.ExcludeTag, want.ExcludeTag) || !slices.Equal(fetchExclusions.ExcludeFeed, want.ExcludeFeed) {
		t.Fatalf("fetchExclusions = %+v, want %+v", fetchExclusions, want)
	}
}

// drr mcp installs its exclusions before it serves, so drr_fetch is bound
// from its first call.
func TestMcpInstallsItsFetchExclusions(t *testing.T) {
	testGlobals(t, Globals{})
	setExclusions(t, excludeFilter{})
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	w.Close() // EOF: the stdio session ends at once
	prev := os.Stdin
	os.Stdin = r
	t.Cleanup(func() {
		os.Stdin = prev
		r.Close()
	})
	want := excludeFilter{ExcludeTag: []string{"tg"}, ExcludeFeed: []int{4}}
	if err := (&McpCmd{excludeFilter: want}).Run(); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(fetchExclusions.ExcludeTag, want.ExcludeTag) || !slices.Equal(fetchExclusions.ExcludeFeed, want.ExcludeFeed) {
		t.Fatalf("fetchExclusions = %+v, want %+v", fetchExclusions, want)
	}
}

// DRR_FETCH_EXCLUDE_FEED/_TAG reach the exclusions of every command that
// fetches: fetch and serve (with the loop's filter) and mcp (alone).
func TestFetchExclusionEnvReachesEveryFetchingCommand(t *testing.T) {
	t.Setenv("DRR_FETCH_EXCLUDE_FEED", "4,5")
	t.Setenv("DRR_FETCH_EXCLUDE_TAG", "tg")
	for _, args := range [][]string{{"fetch"}, {"serve"}, {"mcp"}} {
		resetGlobals(t)
		var cli CLI
		parser, err := kong.New(&cli, kongOptions(nil)...)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := parser.Parse(args); err != nil {
			t.Fatalf("parse %v: %v", args, err)
		}
		got := map[string]excludeFilter{
			"fetch": cli.Fetch.excludeFilter, "serve": cli.Serve.excludeFilter, "mcp": cli.Mcp.excludeFilter,
		}[args[0]]
		if !slices.Equal(got.ExcludeFeed, []int{4, 5}) || !slices.Equal(got.ExcludeTag, []string{"tg"}) {
			t.Errorf("%s exclusions from the env = %+v, want feeds [4 5] and tag tg", args[0], got)
		}
	}
}

// D73: an --interval loop whose --feed include names a feed the process
// excludes skips that feed instead of failing every cycle, and says so
// every cycle: feedFilter.apply warns only about selectors that match no feed,
// so without its own warning the contradiction would be silent.
func TestFetchLoopSkipsAnExcludedIncludeID(t *testing.T) {
	db, _, _ := setupTestDB(t)
	a := &Feed{Title: "A", URL: "http://x/a"}
	b := &Feed{Title: "B", URL: "http://x/b"}
	seedFeed(t, db, a)
	seedFeed(t, db, b)
	setExclusions(t, excludeFilter{ExcludeFeed: []int{a.id}})
	logs := captureLogs(t)
	loop := &FetchCmd{Interval: time.Minute, feedFilter: feedFilter{
		includeFilter: includeFilter{Feed: []int{a.id, b.id}},
		excludeFilter: excludeFilter{ExcludeFeed: []int{a.id}},
	}}
	if err := withDB(false, func(_ context.Context, db *DB) error {
		feeds, err := loop.selectFeeds(db, time.Now().Unix())
		if err != nil {
			return err
		}
		if len(feeds) != 1 || feeds[0].id != b.id {
			t.Errorf("selected %v, want only feed %d", feeds, b.id)
		}
		return nil
	}); err != nil {
		t.Fatalf("the loop's selection = %v, want the excluded include skipped", err)
	}
	if want := "--feed " + strconv.Itoa(a.id) + " is excluded from fetching in this process"; !strings.Contains(logs.String(), want) {
		t.Fatalf("logs:\n%s\nwant a warning containing %q", logs.String(), want)
	}
}
