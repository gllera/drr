package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"drr/engine"
	"drr/internal/jsonx"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The MCP surface has two contracts, and this file pins one per layer:
//
//  1. HANDLER — the tool semantics themselves (mcp_tools.go), called directly
//     with no transport in the way.
//  2. STDIO-EQUIVALENT — newMCPServer().Run over an in-memory transport pair,
//     which is the `drr mcp` code path minus the OS pipes (no subprocess). The
//     HTTP transport (`/mcp` in serve) is tested in serve_mcp_test.go.

// --- layer 1: handlers ------------------------------------------------------

// mcpTestStore commits three fetch cycles of two articles each against two
// tagged feeds, so chron 0..5 carries three distinct fetched_at stamps (the
// window clock) and one accented title (the folded-query probe). Cycle stamps
// are shared with the `drr art` window tests (artCycleTimes).
func mcpTestStore(t *testing.T) (*testDB, *Feed, *Feed) {
	t.Helper()
	db, _ := setupTestDB(t)
	stubPassthroughResolve()
	f0 := &Feed{Title: "News feed", URL: "https://n.example/f", Tag: "news"}
	f1 := &Feed{Title: "Tech feed", URL: "https://t.example/f", Tag: "tech"}
	seedFeed(t, db, f0)
	seedFeed(t, db, f1)
	titles := [][2]string{
		{"Café central", "beta"}, // ids 0,1
		{"gamma", "delta"},       // ids 2,3
		{"epsilon", "zeta"},      // ids 4,5
	}
	for i, pair := range titles {
		putArticlesAt(t, artCycleTimes[i].Unix(),
			&Item{Feed: f0, Title: pair[0], Content: "body", Link: "l"},
			&Item{Feed: f1, Title: pair[1], Content: "body", Link: "l"})
	}
	return db, f0, f1
}

func mcpTitles(out listArticlesOut) []string {
	titles := make([]string, len(out.Articles))
	for i, a := range out.Articles {
		titles[i] = a.Title
	}
	return titles
}

// drr_overview hands back the management API's own projection verbatim: the
// per-feed fetch-health vitals the GUI table renders, and the running binary's
// version (which is how a client tells which drr it is talking to).
func TestMCPOverviewCarriesVitalsAndVersion(t *testing.T) {
	db, _ := setupTestDB(t)
	stubPassthroughResolve()
	broken := &Feed{
		Title:      "Broken feed",
		URL:        "https://b.example/f",
		Tag:        "news",
		FetchError: "502 bad gateway",
		FailStreak: 3,
		LastOK:     1700000000,
		LastNew:    1690000000,
	}
	seedFeed(t, db, broken)
	items := make([]*Item, 7)
	for i := range items {
		items[i] = &Item{Feed: broken, Title: fmt.Sprintf("a%d", i), Content: "c"}
	}
	putArticles(t, items...)

	_, out, err := mcpOverview(ctx, nil, struct{}{})
	if err != nil {
		t.Fatalf("mcpOverview: %v", err)
	}
	if out.Store.Version != version {
		t.Errorf("version = %q, want %q (the running binary's)", out.Store.Version, version)
	}
	if len(out.Store.Feeds) != 1 {
		t.Fatalf("feeds = %d, want 1", len(out.Store.Feeds))
	}
	f := out.Store.Feeds[0]
	if f.Error != "502 bad gateway" || f.FailStreak != 3 || f.LastOK != 1700000000 || f.LastNew != 1690000000 || f.Total != 7 {
		t.Errorf("feed vitals not projected: %+v", f)
	}
	if len(out.Store.Tags) != 1 || out.Store.Tags[0].Tag != "news" {
		t.Errorf("tags = %+v, want one 'news' bucket", out.Store.Tags)
	}
	if _, ok := out.Store.Recipes[defaultRecipeName]; !ok {
		t.Errorf("recipes missing the reserved %q entry: %+v", defaultRecipeName, out.Store.Recipes)
	}
}

// drr_list_articles is listArticles behind a tool schema: the same folded
// title query, half-open fetched_at window, cursor pagination and feed-title
// resolution — plus its own include_content switch, off by default because
// content dominates the payload.
func TestMCPListArticles(t *testing.T) {
	mcpTestStore(t)

	t.Run("newest first with feed titles, content withheld", func(t *testing.T) {
		_, out, err := mcpListArticles(ctx, nil, listArticlesIn{})
		if err != nil {
			t.Fatalf("mcpListArticles: %v", err)
		}
		if out.Total != 6 {
			t.Errorf("Total = %d, want 6", out.Total)
		}
		want := []string{"zeta", "epsilon", "delta", "gamma", "beta", "Café central"}
		if got := mcpTitles(out); !slices.Equal(got, want) {
			t.Errorf("titles = %v, want %v", got, want)
		}
		if out.Articles[0].FeedTitle != "Tech feed" {
			t.Errorf("FeedTitle = %q, want %q (resolved in the same read)", out.Articles[0].FeedTitle, "Tech feed")
		}
		for _, a := range out.Articles {
			if a.Content != "" {
				t.Fatalf("article %q carries content with include_content off", a.Title)
			}
		}
	})

	t.Run("include_content on", func(t *testing.T) {
		_, out, err := mcpListArticles(ctx, nil, listArticlesIn{IncludeContent: true})
		if err != nil {
			t.Fatalf("mcpListArticles: %v", err)
		}
		for _, a := range out.Articles {
			if a.Content != "body" {
				t.Errorf("article %q content = %q, want the stored body", a.Title, a.Content)
			}
		}
	})

	t.Run("folded query", func(t *testing.T) {
		// "cafe" matches "Café central": the query rides engine.Fold, the
		// same accent/case folding the frontend's search uses.
		_, out, err := mcpListArticles(ctx, nil, listArticlesIn{Query: "cafe"})
		if err != nil {
			t.Fatalf("mcpListArticles: %v", err)
		}
		if want := []string{"Café central"}; !slices.Equal(mcpTitles(out), want) {
			t.Fatalf("titles = %v, want %v", mcpTitles(out), want)
		}
		if out.Total != 1 {
			t.Errorf("Total = %d, want 1 (matches inside the window, not the store total)", out.Total)
		}
	})

	t.Run("window is half-open on fetched_at", func(t *testing.T) {
		// since = cycle 1's stamp (inclusive), until = cycle 2's (exclusive):
		// exactly the middle cycle's two articles.
		_, out, err := mcpListArticles(ctx, nil, listArticlesIn{Since: artStamp(1), Until: artStamp(2)})
		if err != nil {
			t.Fatalf("mcpListArticles: %v", err)
		}
		if want := []string{"delta", "gamma"}; !slices.Equal(mcpTitles(out), want) {
			t.Errorf("titles = %v, want %v", mcpTitles(out), want)
		}
		if out.Total != 2 {
			t.Errorf("Total = %d, want 2", out.Total)
		}
	})

	t.Run("cursor pagination", func(t *testing.T) {
		_, p1, err := mcpListArticles(ctx, nil, listArticlesIn{Limit: 2})
		if err != nil {
			t.Fatalf("page 1: %v", err)
		}
		if want := []string{"zeta", "epsilon"}; !slices.Equal(mcpTitles(p1), want) {
			t.Fatalf("page 1 titles = %v, want %v", mcpTitles(p1), want)
		}
		if p1.NextCursor == nil {
			t.Fatal("page 1 NextCursor = nil, want the lowest chron returned")
		}
		if *p1.NextCursor != p1.Articles[1].ChronIdx {
			t.Errorf("NextCursor = %d, want %d (the page's lowest chron_idx)", *p1.NextCursor, p1.Articles[1].ChronIdx)
		}
		_, p2, err := mcpListArticles(ctx, nil, listArticlesIn{Limit: 2, Before: p1.NextCursor})
		if err != nil {
			t.Fatalf("page 2: %v", err)
		}
		if want := []string{"delta", "gamma"}; !slices.Equal(mcpTitles(p2), want) {
			t.Errorf("page 2 titles = %v, want %v (before cursor is exclusive)", mcpTitles(p2), want)
		}
	})

	t.Run("feed filter", func(t *testing.T) {
		_, out, err := mcpListArticles(ctx, nil, listArticlesIn{Tags: []string{"news"}})
		if err != nil {
			t.Fatalf("mcpListArticles: %v", err)
		}
		if want := []string{"epsilon", "gamma", "Café central"}; !slices.Equal(mcpTitles(out), want) {
			t.Errorf("titles = %v, want %v (tag news = feed 0)", mcpTitles(out), want)
		}
	})

	t.Run("limit is capped, never unbounded", func(t *testing.T) {
		// The cap is what keeps a tool result a context-window payload; the
		// store is smaller than either bound, so this pins that a huge ask is
		// accepted rather than rejected, and simply clamped.
		_, out, err := mcpListArticles(ctx, nil, listArticlesIn{Limit: 10 * mcpMaxArticleLimit})
		if err != nil {
			t.Fatalf("mcpListArticles: %v", err)
		}
		if len(out.Articles) != 6 {
			t.Errorf("articles = %d, want 6", len(out.Articles))
		}
	})
}

// A bad since/until value fails with parseTimeBound's grammar message, prefixed
// by the FIELD name (not the CLI flag name): the tool passes parseWindow its own
// labels, which is why `drr art`'s test-pinned "--since" messages stay untouched.
func TestMCPListArticlesBadTimeBound(t *testing.T) {
	mcpTestStore(t)

	_, _, err := mcpListArticles(ctx, nil, listArticlesIn{Since: "garbage"})
	wantErr(t, err, `since: invalid time "garbage"`)
	wantErr(t, err, "want a duration before now")
	if strings.Contains(err.Error(), "--since") {
		t.Errorf("error names the CLI flag, want the tool field: %v", err)
	}

	_, _, err = mcpListArticles(ctx, nil, listArticlesIn{Until: "nope"})
	wantErr(t, err, `until: invalid time "nope"`)

	_, _, err = mcpListArticles(ctx, nil, listArticlesIn{Since: artStamp(2), Until: artStamp(1)})
	wantErr(t, err, "the window is empty")
}

// THE merge-on-absent contract: drr_update_feed applies only the fields the
// call actually supplied. A call that sets nothing but `tag` must leave
// title/url/pipe/expire_days exactly as stored — the deliberate deviation from
// the GUI's full-replace save, where an omitted field means "clear it".
func TestMCPUpdateFeedMergesOnAbsent(t *testing.T) {
	setupTestDB(t)
	stubPassthroughResolve()

	_, added, err := mcpAddFeed(ctx, nil, addFeedIn{
		Title:      "News",
		URL:        "https://n.example/feed",
		Tag:        "news",
		Ingest:     "#feed",
		Pipe:       []string{"#unlazy", "#default"},
		ExpireDays: 30,
		DedupTitle: true,
	})
	if err != nil {
		t.Fatalf("mcpAddFeed: %v", err)
	}
	id := added.Feed.ID

	// Only `tag` is present: everything else keeps its stored value.
	_, upd, err := mcpUpdateFeed(ctx, nil, updateFeedIn{ID: id, Tag: new("news/tech")})
	if err != nil {
		t.Fatalf("mcpUpdateFeed: %v", err)
	}
	got := upd.Feed
	if got.Tag != "news/tech" {
		t.Errorf("Tag = %q, want the supplied value", got.Tag)
	}
	if got.Title != "News" || got.URL != "https://n.example/feed" {
		t.Errorf("title/url not preserved: %q %q", got.Title, got.URL)
	}
	if want := []string{"#unlazy", "#default"}; !slices.Equal(got.Pipe, want) {
		t.Errorf("Pipe = %v, want %v (absent means keep)", got.Pipe, want)
	}
	if got.Ingest != "#feed" {
		t.Errorf("Ingest = %q, want #feed (absent means keep)", got.Ingest)
	}
	if got.ExpireDays != 30 || !got.DedupTitle {
		t.Errorf("expire_days/dedup_title not preserved: %d %v", got.ExpireDays, got.DedupTitle)
	}

	// An EXPLICIT empty value still clears — that difference between "not
	// mentioned" and "set to empty" is exactly what the pointers buy.
	_, cleared, err := mcpUpdateFeed(ctx, nil, updateFeedIn{ID: id, Ingest: new("")})
	if err != nil {
		t.Fatalf("mcpUpdateFeed clear: %v", err)
	}
	if cleared.Feed.Ingest != "" {
		t.Errorf("Ingest = %q, want cleared by the explicit empty value", cleared.Feed.Ingest)
	}
	if want := []string{"#unlazy", "#default"}; !slices.Equal(cleared.Feed.Pipe, want) {
		t.Errorf("Pipe = %v, want %v (the other axis is untouched)", cleared.Feed.Pipe, want)
	}
	if cleared.Feed.Tag != "news/tech" {
		t.Errorf("Tag = %q, want the previously merged value", cleared.Feed.Tag)
	}

	// The write really landed in the store, not just in the echoed view.
	db := reopenDB(t)
	ch, err := db.FeedByID(id)
	if err != nil {
		t.Fatalf("FeedByID: %v", err)
	}
	if ch.Tag != "news/tech" || ch.Title != "News" || ch.Ingest != "" || len(ch.Pipe) != 2 {
		t.Errorf("stored feed = %+v, want the merged state", ch)
	}
}

// The secret-scope grant follows the same merge-on-absent contract: absent
// keeps the stored grant, an explicit empty array clears it.
func TestMCPUpdateFeedSecretsMergeAndClear(t *testing.T) {
	setupTestDB(t)
	stubPassthroughResolve()

	_, added, err := mcpAddFeed(ctx, nil, addFeedIn{
		Title:   "News",
		URL:     "https://n.example/feed",
		Secrets: []string{"telegram"},
	})
	if err != nil {
		t.Fatalf("mcpAddFeed: %v", err)
	}
	id := added.Feed.ID

	// Absent ⇒ keep.
	_, upd, err := mcpUpdateFeed(ctx, nil, updateFeedIn{ID: id, Tag: new("news")})
	if err != nil {
		t.Fatalf("mcpUpdateFeed: %v", err)
	}
	if want := []string{"telegram"}; !slices.Equal(upd.Feed.Secrets, want) {
		t.Errorf("Secrets = %v, want %v (absent means keep)", upd.Feed.Secrets, want)
	}

	// Explicit empty array ⇒ clear.
	empty := []string{}
	_, cleared, err := mcpUpdateFeed(ctx, nil, updateFeedIn{ID: id, Secrets: &empty})
	if err != nil {
		t.Fatalf("mcpUpdateFeed clear: %v", err)
	}
	if len(cleared.Feed.Secrets) != 0 {
		t.Errorf("Secrets = %v, want cleared by the explicit empty array", cleared.Feed.Secrets)
	}
}

// The feed-writing tools apply the CLI's title rules. drr_add_feed refuses a
// missing title, like `drr feed add`. drr_update_feed, like `drr feed upd`,
// refuses only an EXPLICIT empty title: a call that leaves title out keeps the
// stored one even when it is empty (the shape a titleless OPML outline imports
// as), so every other edit of such a feed still goes through.
func TestMCPFeedToolsTitleRule(t *testing.T) {
	db, _ := setupTestDB(t)
	stubPassthroughResolve()
	seedFeed(t, db, &Feed{URL: "https://t.example.com/feed"})

	_, _, err := mcpAddFeed(ctx, nil, addFeedIn{URL: "https://n.example/feed"})
	wantErr(t, err, "title required")
	if n := len(reopenDB(t).Feeds()); n != 1 {
		t.Errorf("feeds = %d, want 1 (the add should not have committed)", n)
	}

	_, out, err := mcpUpdateFeed(ctx, nil, updateFeedIn{ID: 0, Tag: new("news")})
	if err != nil {
		t.Fatalf("update with title omitted: %v", err)
	}
	if out.Feed.Tag != "news" || out.Feed.Title != "" {
		t.Errorf("echoed feed = {title %q, tag %q}, want the tag applied and the title left empty", out.Feed.Title, out.Feed.Tag)
	}

	_, _, err = mcpUpdateFeed(ctx, nil, updateFeedIn{ID: 0, Title: new(""), Tag: new("other")})
	wantErr(t, err, "title cannot be empty")
	ch, _ := reopenDB(t).FeedByID(0)
	if ch.Tag != "news" || ch.Title != "" {
		t.Errorf("stored feed = {title %q, tag %q}, want {\"\", \"news\"} (the explicit empty title should not have committed)", ch.Title, ch.Tag)
	}
}

// An unknown feed id is reported with the id in the message, on both the read
// (update) and the write-cycle (fetch) path — the caller composed that number,
// so it has to see which one was wrong.
func TestMCPUnknownFeedID(t *testing.T) {
	setupTestDB(t)
	stubPassthroughResolve()

	_, _, err := mcpUpdateFeed(ctx, nil, updateFeedIn{ID: 4242, Title: new("x")})
	wantErr(t, err, "feed id 4242 not found")

	// drr_fetch resolves ids before any outbound request, so an unknown id
	// fails the whole cycle offline.
	_, _, err = mcpFetch(ctx, nil, fetchIn{FeedIDs: []int{4242}})
	wantErr(t, err, "feed id 4242 not found")
}

// A store lock held by another drr process — in production almost always the
// fetch loop mid-cycle — surfaces as the operator-grade "store busy" message,
// not as a raw os.ErrExist / "create lock file" leak. This is the tool-layer
// mirror of the admin API's 409 contract.
func TestMCPFetchStoreBusy(t *testing.T) {
	setupTestDB(t)
	stubPassthroughResolve()

	// Hold the store the way another drr PROCESS would (holdStoreLock).
	holdStoreLock(t)

	_, _, err := withToolErr("drr_fetch", mcpFetch)(ctx, nil, fetchIn{})
	wantErr(t, err, msgMCPStoreBusy)
	if strings.Contains(err.Error(), "file already exists") {
		t.Errorf("error leaks the raw os.ErrExist text: %v", err)
	}

	// A feed write takes the same lock and reports the same thing.
	_, _, err = withToolErr("drr_add_feed", mcpAddFeed)(ctx, nil, addFeedIn{Title: "News", URL: "https://n.example/feed"})
	wantErr(t, err, msgMCPStoreBusy)
}

// drr_fetch called while another cycle runs (D104) waits for it, then runs
// its own; its result says so in a first text block, before the report.
func TestMCPFetchSaysItWaited(t *testing.T) {
	db, _ := setupTestDB(t)
	allowLoopback(t)
	held, arrived, release := heldFeed(t, db, "Held")
	live := &Feed{Title: "Live", URL: rssServer(t)}
	seedFeed(t, db, live)
	wait := startCycle(t, []int{held.id}, nil, release)
	within(t, arrived, "the running cycle at the held feed")

	_, next := tapLog(t, "fetch cycle waiting")
	type result struct {
		res *mcp.CallToolResult
		out fetchOut
		err error
	}
	done := make(chan result, 1)
	go func() {
		res, out, err := mcpFetch(ctx, nil, fetchIn{FeedIDs: []int{live.id}})
		done <- result{res, out, err}
	}()
	next()
	release()
	if err := wait(); err != nil {
		t.Fatalf("the running cycle: %v", err)
	}
	var r result
	select {
	case r = <-done:
	case <-time.After(15 * time.Second):
		t.Fatal("drr_fetch never ran after the other cycle ended")
	}
	if r.err != nil || r.res == nil || r.res.IsError || len(r.res.Content) != 2 {
		t.Fatalf("result = %+v, %v; want a success with two text blocks", r.res, r.err)
	}
	if note, ok := r.res.Content[0].(*mcp.TextContent); !ok || note.Text != msgMCPFetchWaited {
		t.Fatalf("first block = %s, want the note %q", rawJSON(t, r.res.Content[0]), msgMCPFetchWaited)
	}
	var viaText fetchOut
	if b, ok := r.res.Content[1].(*mcp.TextContent); !ok || jsonx.Unmarshal([]byte(b.Text), &viaText) != nil ||
		!reflect.DeepEqual(viaText, r.out) || r.out.NewArticles != 1 || r.out.Fetched != 1 {
		t.Fatalf("second block = %s, structured %+v; want the report, Live's one article stored", rawJSON(t, r.res.Content[1]), r.out)
	}
}

// drr_resolve_feed probes through a recipe's ingest, so — like the GUI's
// /api/resolve and a real fetch — it must stamp the caller's secret-scope grant
// onto the probe's ctx. The gate (grantSecrets, feed.go) is FAIL-CLOSED: a
// dropped or wrongly-resolved grant surfaces no error at all, it just hands the
// external ingest command every credential the box holds or none of them. So
// the assertion has to observe the subprocess environment itself, which the
// seedSecretEchoRecipe fixture (serve_tools_test.go) reports back as the wire's
// title.
func TestMCPResolveFeedSecretScopeGrant(t *testing.T) {
	setupTestDB(t)
	setSecretScopeFixture(t)
	seedSecretEchoRecipe(t, "probe")

	resolve := func(secrets []string) string {
		t.Helper()
		// The URL is never dereferenced (the external ingest ignores it) but must
		// still clear mcpResolveFeed's validFeedURL gate.
		_, out, err := mcpResolveFeed(ctx, nil, resolveFeedIn{
			URL: "https://x.example/f", Recipe: "probe", Secrets: secrets,
		})
		if err != nil {
			t.Fatalf("mcpResolveFeed: %v", err)
		}
		return out.Title
	}

	if got := resolve([]string{"tg"}); got != "granted" {
		t.Errorf("granted scope: ingest command saw %q, want %q", got, "granted")
	}
	if got := resolve(nil); got != "ambient" {
		t.Errorf("ungranted resolve: ingest command saw %q, want the ambient %q", got, "ambient")
	}
}

func rawJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := jsonx.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return string(b)
}

// --- layer 2: stdio-equivalent session --------------------------------------

// The `drr mcp` path exercised without OS pipes: the very same
// newMCPServer().Run a stdio session drives, wired to a real mcp.Client over an
// in-memory transport pair. Pins that the registry a locally-spawned client
// sees is the same registry `drr mcp` serves.
func TestMCPInMemorySession(t *testing.T) {
	db, _ := setupTestDB(t)
	stubPassthroughResolve()
	seedFeed(t, db, &Feed{Title: "News feed", URL: "https://n.example/f", Tag: "news"})
	cs := mcpSession(t)

	tools, err := cs.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	names := make([]string, 0, len(tools.Tools))
	for _, tl := range tools.Tools {
		names = append(names, tl.Name)
	}
	slices.Sort(names)
	want := []string{
		"drr_add_feed", "drr_feed_health", "drr_fetch", "drr_get_article",
		"drr_get_checkpoint", "drr_get_trace", "drr_keep_traces", "drr_list_articles", "drr_list_categories", "drr_list_traces", "drr_list_transforms", "drr_list_watch_rules",
		"drr_mark_lane_read", "drr_mark_read", "drr_overview",
		"drr_preview_feed", "drr_remove_category", "drr_remove_recipe", "drr_remove_transform", "drr_remove_watch_rule", "drr_replay",
		"drr_resolve_feed", "drr_save", "drr_set_category", "drr_set_checkpoint", "drr_set_recipe", "drr_set_transform", "drr_set_tree_sources",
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
	if got.Store.Version != version || len(got.Store.Feeds) != 1 {
		t.Errorf("store snapshot = %+v, want version %q and the one seeded feed", got.Store, version)
	}
}

// mcpSession connects a real mcp.Client to newMCPServer().Run over an
// in-memory transport pair. The cleanup closes the session and checks that
// the server's Run ended cleanly.
func mcpSession(t *testing.T) *mcp.ClientSession {
	t.Helper()
	return mcpSessionWith(t, addMCPTools)
}

// mcpSessionWith is mcpSession over a server named like newMCPServer's with
// only the given tool groups registered, so a group is tested on its own.
func mcpSessionWith(t *testing.T, add ...func(*mcp.Server)) *mcp.ClientSession {
	t.Helper()
	s := mcp.NewServer(&mcp.Implementation{
		Name:    "drr",
		Title:   "drr — RSS reader",
		Version: version,
	}, nil)
	for _, f := range add {
		f(s)
	}
	return mcpSessionOn(t, s)
}

// mcpSessionOn connects a real mcp.Client to s.Run over an in-memory
// transport pair, as mcpSession does.
func mcpSessionOn(t *testing.T, s *mcp.Server) *mcp.ClientSession {
	t.Helper()
	clientT, serverT := mcp.NewInMemoryTransports()
	srvErr := make(chan error, 1)
	go func() { srvErr <- s.Run(ctx, serverT) }()
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "drr-test", Version: "0"}, nil).
		Connect(ctx, clientT, nil)
	if err != nil {
		t.Fatalf("Connect: %v", err)
	}
	t.Cleanup(func() {
		if err := cs.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
		if err := <-srvErr; err != nil {
			t.Errorf("server Run: %v", err)
		}
	})
	return cs
}

func TestMCPSessionWithRegistersOnlyTheGivenGroups(t *testing.T) {
	type in struct{}
	type out struct{}
	group := func(s *mcp.Server) {
		mcp.AddTool(s, &mcp.Tool{Name: "dummy_tool", Description: "a dummy"},
			func(context.Context, *mcp.CallToolRequest, in) (*mcp.CallToolResult, out, error) {
				return nil, out{}, nil
			})
	}
	cs := mcpSessionWith(t, group)
	res, err := cs.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	if len(res.Tools) != 1 || res.Tools[0].Name != "dummy_tool" {
		t.Fatalf("tools = %+v, want exactly dummy_tool", res.Tools)
	}
}

// A caller's refusal a handler marks with rawToolErr goes out as it is: not
// logged, and not rewritten by mcpToolErr (an os.ErrExist match would read
// "store busy"), as before addTool; over the wire, mark_read with no ids is
// the real one.
func TestMCPAddToolPassesAMarkedRefusalUnloggedAndUntouched(t *testing.T) {
	type in struct{}
	type out struct{}
	logs := captureSlog(t)
	cs := mcpSessionWith(t, func(s *mcp.Server) {
		addTool(s, &mcp.Tool{Name: "drr_refuses", Description: "refuses"},
			func(context.Context, *mcp.CallToolRequest, in) (*mcp.CallToolResult, out, error) {
				return nil, out{}, rawToolErr(fmt.Errorf("refused: %w", os.ErrExist))
			})
	})
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "drr_refuses"})
	if err != nil || !res.IsError || !strings.Contains(rawJSON(t, res.Content), "refused: file already exists") {
		t.Fatalf("result = %s, err %v; want the refusal's own text", rawJSON(t, res.Content), err)
	}
	cs = mcpSessionWith(t, addMarkTools)
	res, err = cs.CallTool(ctx, &mcp.CallToolParams{Name: "drr_mark_read", Arguments: map[string]any{"ids": []int64{}, "read": true}})
	if err != nil || !res.IsError || !strings.Contains(rawJSON(t, res.Content), "ids must hold 1 to") {
		t.Fatalf("mark_read result = %s, err %v; want the ids refusal", rawJSON(t, res.Content), err)
	}
	if logs.Len() != 0 {
		t.Errorf("a refusal was logged: %q", logs.String())
	}
}

// addTool applies mcpToolErr under the tool's own registered name (D113): a
// handler's unmarked error, a store failure, is logged as that tool.
func TestMCPAddToolLogsAFailureUnderItsOwnName(t *testing.T) {
	type in struct{}
	type out struct{}
	logs := captureSlog(t)
	cs := mcpSessionWith(t, func(s *mcp.Server) {
		addTool(s, &mcp.Tool{Name: "drr_broken", Description: "always fails"},
			func(context.Context, *mcp.CallToolRequest, in) (*mcp.CallToolResult, out, error) {
				return nil, out{}, errors.New("disk I/O error")
			})
	})
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "drr_broken"})
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	if !res.IsError {
		t.Errorf("result is not an error: %s", rawJSON(t, res.Content))
	}
	for _, want := range []string{"level=ERROR", "tool=drr_broken", "disk I/O error"} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("log %q lacks %q", logs.String(), want)
		}
	}
}

// A failed feed session fails drr_fetch without hiding what committed (D75):
// over the wire the result is an error whose text names the failed session
// and carries the cycle's summary, and whose structured content is the
// per-feed report, the committed feed's article included. Feed A's COMMIT
// fails on the commit trap, armed for A alone.
func TestMCPFetchFailedSessionKeepsTheReport(t *testing.T) {
	db, _ := setupTestDB(t)
	allowLoopback(t)
	base := rssServer(t)
	a := &Feed{Title: "A", URL: base + "/a"}
	b := &Feed{Title: "B", URL: base + "/b"}
	seedFeed(t, db, a)
	seedFeed(t, db, b)
	commitTrapWhen(t, fmt.Sprintf("NEW.id = %d", a.id))

	res, err := mcpSession(t).CallTool(ctx, &mcp.CallToolParams{Name: "drr_fetch"})
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	if !res.IsError || len(res.Content) != 2 {
		t.Fatalf("result: is_error %v, %d content blocks; want an error result with two text blocks", res.IsError, len(res.Content))
	}
	text, ok := res.Content[0].(*mcp.TextContent)
	if !ok || !strings.Contains(text.Text, fmt.Sprintf("commit feed %d: ", a.id)) ||
		!strings.Contains(text.Text, "FOREIGN KEY constraint failed") ||
		!strings.Contains(text.Text, "new_articles=1 fetched=2 failed=0 discarded=0 errored=1") {
		t.Fatalf("result text = %s; want feed %d's failed COMMIT and the cycle's summary", rawJSON(t, res.Content), a.id)
	}
	var out fetchOut
	if err := jsonx.Unmarshal([]byte(rawJSON(t, res.StructuredContent)), &out); err != nil {
		t.Fatalf("decode structured content: %v", err)
	}
	// A client reading only content gets the same report in block 2.
	t2, ok := res.Content[1].(*mcp.TextContent)
	var viaText fetchOut
	if !ok || jsonx.Unmarshal([]byte(t2.Text), &viaText) != nil || len(viaText.Feeds) != 2 || viaText.NewArticles != 1 {
		t.Fatalf("second block = %s; want the report as JSON with both feeds", rawJSON(t, res.Content[1]))
	}
	if out.NewArticles != 1 || out.Fetched != 1 || out.Failed != 1 || len(out.Feeds) != 2 {
		t.Fatalf("report = %+v; want both feeds, one committed with its article and one failed", out)
	}
	for _, p := range out.Feeds {
		switch p.ID {
		case a.id:
			if p.New != 0 || !strings.Contains(p.Error, "FOREIGN KEY constraint failed") {
				t.Errorf("feed A reported %+v; want nothing stored and its failed COMMIT", p)
			}
		case b.id:
			if p.New != 1 || p.Error != "" {
				t.Errorf("feed B reported %+v; want its one article committed", p)
			}
		}
	}
	if got := reopenDB(t).Feeds(); got[a.id].Total != 0 || got[b.id].Total != 1 {
		t.Fatalf("totals A %d, B %d; want 0 and 1", got[a.id].Total, got[b.id].Total)
	}
}

// A busy feed session fails drr_fetch without hiding what committed and
// without the raw contention text (D75): the result is an error whose text
// puts the store-busy hint in front of the cycle's summary, the per-feed
// report gives the busy feed's session as "store busy" and carries the other
// feed's committed article, and neither block nor the structured content
// leaks engine.ErrBusy's os.ErrExist text or SQLite's. One worker takes the
// feeds in turn, so the second request comes only after the first feed's
// session has failed and reported: holdWriterUntil holds the process's write
// connection from before the cycle until that request, and the second feed's
// answer waits for the release, so its session finds the connection free.
func TestMCPFetchBusySessionKeepsTheReport(t *testing.T) {
	db, _ := setupTestDB(t)
	allowLoopback(t)
	globals.Workers = 1
	logs := captureLogs(t)
	var order requestOrder
	released := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, n := order.arrive(r); n == 2 {
			select {
			case <-released:
			case <-time.After(15 * time.Second): // the held session fails the test
			}
		}
		w.Header().Set("Content-Type", "application/rss+xml")
		_, _ = w.Write([]byte(sampleRSS))
	}))
	t.Cleanup(srv.Close)
	order.seed(t, db, srv.URL, "/x", "/y")
	before := map[int]engine.FetchState{}
	for id, f := range reopenDB(t).Feeds() {
		before[id] = f.FetchState
	}
	closeStore() // the cycle's open takes the short timeouts below
	t.Cleanup(engine.SetTimeoutsForTest(50*time.Millisecond, 50*time.Millisecond))
	wait := holdWriterUntil(t, func() bool { return order.count() >= 2 }, func(context.Context, *DB) error { return nil })
	go func() {
		wait()
		close(released)
	}()
	t.Cleanup(func() { <-released })

	res, err := mcpSession(t).CallTool(ctx, &mcp.CallToolParams{Name: "drr_fetch"})
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	busy, done := order.nth(0), order.nth(1)
	if busy == nil || done == nil || order.count() != 2 {
		t.Fatalf("%d feed requests, want 2", order.count())
	}
	// The operator's log names the feed whose session was busy.
	assertOneCommitFailure(t, logs.String(), busy.id)
	if !res.IsError || len(res.Content) != 2 {
		t.Fatalf("result: is_error %v, %d content blocks; want an error result with two text blocks", res.IsError, len(res.Content))
	}
	text, ok := res.Content[0].(*mcp.TextContent)
	if !ok || !strings.HasPrefix(text.Text, msgMCPStoreBusy+"\n") ||
		!strings.Contains(text.Text, "new_articles=1 fetched=2 failed=0 discarded=0 errored=1") {
		t.Fatalf("result text = %s; want the store-busy hint, then the cycle's summary", rawJSON(t, res.Content))
	}
	t2, ok := res.Content[1].(*mcp.TextContent)
	if !ok {
		t.Fatalf("second block = %s; want text", rawJSON(t, res.Content[1]))
	}
	structured := rawJSON(t, res.StructuredContent)
	for what, s := range map[string]string{"block 1": text.Text, "block 2": t2.Text, "structured content": structured} {
		for _, raw := range []string{"file already exists", "database is locked"} {
			if strings.Contains(s, raw) {
				t.Errorf("%s leaks the raw busy text %q: %s", what, raw, s)
			}
		}
	}
	var out, viaText fetchOut
	if err := jsonx.Unmarshal([]byte(structured), &out); err != nil {
		t.Fatalf("decode structured content: %v", err)
	}
	// A client reading only content gets the same report in block 2.
	if err := jsonx.Unmarshal([]byte(t2.Text), &viaText); err != nil || !reflect.DeepEqual(viaText, out) {
		t.Fatalf("second block = %s (%v); want the structured report %s", t2.Text, err, structured)
	}
	if out.NewArticles != 1 || out.Fetched != 1 || out.Failed != 1 || len(out.Feeds) != 2 {
		t.Fatalf("report = %+v; want both feeds, one committed with its article and one failed", out)
	}
	for _, p := range out.Feeds {
		switch p.ID {
		case busy.id:
			if p.Title != busy.Title || p.New != 0 || p.Error != "store busy" {
				t.Errorf("busy feed reported %+v; want feed %d (%s), nothing stored and the error %q", p, busy.id, busy.Title, "store busy")
			}
		case done.id:
			if p.Title != done.Title || p.New != 1 || p.Error != "" {
				t.Errorf("other feed reported %+v; want feed %d (%s) with its one article committed", p, done.id, done.Title)
			}
		default:
			t.Errorf("report names feed %d, which was not seeded", p.ID)
		}
	}
	for _, a := range storedArticles(t) {
		if a.FeedID != done.id {
			t.Errorf("stored article %q of feed %d; want only feed %d's", a.Title, a.FeedID, done.id)
		}
	}
	got := reopenDB(t).Feeds()
	if got[busy.id].Total != 0 || got[done.id].Total != 1 {
		t.Fatalf("totals: busy feed %d, other feed %d; want 0 and 1", got[busy.id].Total, got[done.id].Total)
	}
	if st := got[busy.id].FetchState; st != before[busy.id] {
		t.Errorf("busy feed's fetch state = %+v, want it unchanged: %+v", st, before[busy.id])
	}
	if st := got[done.id].FetchState; st.LastOK == 0 {
		t.Errorf("other feed's fetch state = %+v, want its fetch saved", st)
	}
}

// presentFetchErr turns the busy part of a joined cycle error into the hint
// and keeps the other parts, so no raw "file already exists" text leaks.
func TestPresentFetchErr(t *testing.T) {
	if busy, rest := presentFetchErr(nil); busy || rest != "" {
		t.Errorf("nil = %v, %q", busy, rest)
	}
	if got := commitErrText(engine.ErrBusy); got != "store busy" {
		t.Errorf("commitErrText(busy) = %q", got)
	}
	busy, rest := presentFetchErr(engine.ErrBusy)
	if !busy || rest != "" {
		t.Errorf("pure busy = %v, %q", busy, rest)
	}
	busy, rest = presentFetchErr(errors.Join(fmt.Errorf("x: %w", engine.ErrBusy), errors.New("commit feed 3: boom")))
	if !busy || rest != "commit feed 3: boom" {
		t.Errorf("joined = %v, %q", busy, rest)
	}
	if got := cycleErrMsg(engine.ErrBusy); got != msgLockContention {
		t.Errorf("cycleErrMsg(busy) = %q", got)
	}
	if busy, rest = presentFetchErr(errors.New("plain")); busy || rest != "plain" {
		t.Errorf("plain = %v, %q", busy, rest)
	}
}

// Every registered tool states DestructiveHint and OpenWorldHint outright:
// both are pointers that default to true when nil, so a forgotten one would
// silently advertise a destructive, open-world tool (D93).
func TestEveryMCPToolStatesItsHints(t *testing.T) {
	setupTestDB(t)
	cs := mcpSession(t)
	tools, err := cs.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("ListTools: %v", err)
	}
	if len(tools.Tools) != 30 {
		t.Errorf("registry holds %d tools, want 30", len(tools.Tools))
	}
	for _, tl := range tools.Tools {
		a := tl.Annotations
		if a == nil || a.DestructiveHint == nil || a.OpenWorldHint == nil {
			t.Errorf("%s: DestructiveHint/OpenWorldHint not stated: %+v", tl.Name, a)
		}
	}
}

// unread_only and saved_only (D93) filter in the engine, combine with each
// other, and every article carries read and saved; total counts the filtered
// window.
func TestMCPListArticlesUnreadAndSaved(t *testing.T) {
	mcpTestStore(t)
	markRead(t, []int64{0, 1, 4}, true)
	for _, id := range []int64{1, 2} {
		if _, _, err := mcpSave(ctx, nil, saveIn{ID: id, Saved: true}); err != nil {
			t.Fatalf("mcpSave: %v", err)
		}
	}
	ids := func(out listArticlesOut) []int {
		var r []int
		for _, a := range out.Articles {
			r = append(r, a.ChronIdx)
		}
		return r
	}
	list := func(in listArticlesIn) listArticlesOut {
		t.Helper()
		_, out, err := mcpListArticles(ctx, nil, in)
		if err != nil {
			t.Fatalf("mcpListArticles(%+v): %v", in, err)
		}
		return out
	}

	all := list(listArticlesIn{})
	for _, a := range all.Articles {
		wantRead := a.ChronIdx == 0 || a.ChronIdx == 1 || a.ChronIdx == 4
		wantSaved := a.ChronIdx == 1 || a.ChronIdx == 2
		if a.Read != wantRead || a.Saved != wantSaved {
			t.Errorf("article %d: read=%v saved=%v, want %v %v", a.ChronIdx, a.Read, a.Saved, wantRead, wantSaved)
		}
	}

	u := list(listArticlesIn{UnreadOnly: true})
	if got := ids(u); !slices.Equal(got, []int{5, 3, 2}) || u.Total != 3 {
		t.Errorf("unread_only = %v total %d, want [5 3 2] total 3", got, u.Total)
	}
	s := list(listArticlesIn{SavedOnly: true})
	if got := ids(s); !slices.Equal(got, []int{2, 1}) || s.Total != 2 {
		t.Errorf("saved_only = %v total %d, want [2 1] total 2", got, s.Total)
	}
	b := list(listArticlesIn{UnreadOnly: true, SavedOnly: true})
	if got := ids(b); !slices.Equal(got, []int{2}) || b.Total != 1 || b.Articles[0].Read || !b.Articles[0].Saved {
		t.Errorf("both = %v total %d, want [2] total 1", got, b.Total)
	}
	w := list(listArticlesIn{UnreadOnly: true, Since: artStamp(1), Limit: 1})
	if got := ids(w); !slices.Equal(got, []int{5}) || w.Total != 3 || w.NextCursor == nil {
		t.Errorf("unread in window = %v total %d, want [5] total 3 with a cursor", got, w.Total)
	}
}

// A drr_mark_read through the registry drops the article from the next
// unread_only listing: the tools share one store (D93).
func TestMCPMarkReadThenListUnreadRoundTrip(t *testing.T) {
	mcpTestStore(t)
	cs := mcpSession(t)
	call := func(name string, args map[string]any) listArticlesOut {
		t.Helper()
		res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
		if err != nil || res.IsError {
			t.Fatalf("%s: %v %s", name, err, rawJSON(t, res.Content))
		}
		var out listArticlesOut
		if err := jsonx.Unmarshal([]byte(rawJSON(t, res.StructuredContent)), &out); err != nil {
			t.Fatalf("decode: %v", err)
		}
		return out
	}
	if n := call("drr_list_articles", map[string]any{"unread_only": true}).Total; n != 6 {
		t.Fatalf("unread before = %d, want 6", n)
	}
	call("drr_mark_read", map[string]any{"ids": []int{3}, "read": true})
	after := call("drr_list_articles", map[string]any{"unread_only": true})
	if after.Total != 5 {
		t.Fatalf("unread after = %d, want 5", after.Total)
	}
	for _, a := range after.Articles {
		if a.ChronIdx == 3 {
			t.Errorf("article 3 still listed unread")
		}
	}
}

// mcpToolErr logs the tool name for a passthrough error (D113) and stays
// silent for lock contention, cancellation and nil.
func TestMCPToolErrLogsPassthroughOnly(t *testing.T) {
	buf := captureSlog(t)
	err := errors.New("disk I/O error")
	//nolint:errorlint // deliberate identity check
	if got := mcpToolErr("drr_save", err); got != err {
		t.Errorf("passthrough changed the error: %v", got)
	}
	for _, want := range []string{"level=ERROR", "tool=drr_save", "disk I/O error"} {
		if !strings.Contains(buf.String(), want) {
			t.Errorf("log %q lacks %q", buf.String(), want)
		}
	}

	buf.Reset()
	mcpToolErr("drr_save", fmt.Errorf("busy: %w", os.ErrExist))
	mcpToolErr("drr_save", context.Canceled)
	mcpToolErr("drr_save", nil)
	if buf.Len() != 0 {
		t.Errorf("busy/cancelled/nil logged: %q", buf.String())
	}

	// A not-found answer is the caller's mistake: passed through, unlogged, as
	// writeErr's 404 is.
	notFound := fmt.Errorf("feed 9: %w", fs.ErrNotExist)
	//nolint:errorlint // deliberate identity check
	if got := mcpToolErr("drr_update_feed", notFound); got != notFound {
		t.Errorf("not-found changed: %v", got)
	}
	if buf.Len() != 0 {
		t.Errorf("not-found logged: %q", buf.String())
	}
}

// D135: drr_update_feed keeps check_minutes when it is absent, clears it
// on an explicit 0 and refuses a value past the ceiling.
func TestMCPFeedCheckMinutes(t *testing.T) {
	setupTestDB(t)
	stubPassthroughResolve()
	_, added, err := mcpAddFeed(ctx, nil, addFeedIn{Title: "N", URL: "https://n.example/feed", CheckMinutes: 60})
	if err != nil {
		t.Fatalf("mcpAddFeed: %v", err)
	}
	if added.Feed.CheckMinutes != 60 {
		t.Fatalf("added CheckMinutes = %d, want 60", added.Feed.CheckMinutes)
	}
	id := added.Feed.ID
	_, kept, err := mcpUpdateFeed(ctx, nil, updateFeedIn{ID: id, Title: new("N2")})
	if err != nil {
		t.Fatalf("mcpUpdateFeed title: %v", err)
	}
	if kept.Feed.CheckMinutes != 60 {
		t.Errorf("CheckMinutes after a title-only update = %d, want 60 kept", kept.Feed.CheckMinutes)
	}
	_, _, err = mcpUpdateFeed(ctx, nil, updateFeedIn{ID: id, CheckMinutes: new(1441)})
	wantErr(t, err, "check minutes must be <= 1440 (24 h) (got 1441)")
	_, cleared, err := mcpUpdateFeed(ctx, nil, updateFeedIn{ID: id, CheckMinutes: new(0)})
	if err != nil {
		t.Fatalf("mcpUpdateFeed clear: %v", err)
	}
	if cleared.Feed.CheckMinutes != 0 {
		t.Errorf("CheckMinutes after an explicit 0 = %d, want cleared", cleared.Feed.CheckMinutes)
	}
}

// D156: drr_update_feed stores summarize, shows it, and keeps it when absent.
func TestMCPUpdateFeedSummarize(t *testing.T) {
	setupTestDB(t)
	stubPassthroughResolve()
	_, added, err := mcpAddFeed(ctx, nil, addFeedIn{Title: "N", URL: "https://n.example/feed"})
	if err != nil {
		t.Fatal(err)
	}
	id := added.Feed.ID
	_, on, err := mcpUpdateFeed(ctx, nil, updateFeedIn{ID: id, Summarize: new(true)})
	if err != nil {
		t.Fatal(err)
	}
	if !on.Feed.Summarize {
		t.Fatal("summarize true not stored")
	}
	js, err := jsonx.Marshal(on.Feed)
	if err != nil || !strings.Contains(string(js), `"summarize":true`) {
		t.Errorf("feed view lacks summarize:true: %v %s", err, js)
	}
	_, kept, err := mcpUpdateFeed(ctx, nil, updateFeedIn{ID: id, Title: new("N2")})
	if err != nil {
		t.Fatal(err)
	}
	if !kept.Feed.Summarize {
		t.Error("an update without summarize cleared it")
	}
	_, off, err := mcpUpdateFeed(ctx, nil, updateFeedIn{ID: id, Summarize: new(false)})
	if err != nil || off.Feed.Summarize {
		t.Errorf("explicit false: %v %v", err, off.Feed.Summarize)
	}
}

// D176: the feed doctor's ask-first rule rides the initialize result of
// the real server (stdio and /mcp build it the same way).
func TestMCPServerInstructions(t *testing.T) {
	cs := mcpSessionOn(t, newMCPServer())
	got := cs.InitializeResult().Instructions
	if got != mcpInstructions || !strings.Contains(got, "only after the operator says yes") {
		t.Fatalf("instructions = %q", got)
	}
}

// D176: the tools that apply a fix say to ask first, and the tools that
// return third-party text say it is data.
func TestFixToolsSayAskFirst(t *testing.T) {
	cs := mcpSessionOn(t, newMCPServer())
	tools, err := cs.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	const ask = "A feed-doctor fix is applied only after the operator has seen the change and the replay or preview and said yes."
	seen := 0
	for _, tl := range tools.Tools {
		switch tl.Name {
		case "drr_update_feed", "drr_set_recipe":
			seen++
			if !strings.Contains(tl.Description, ask) {
				t.Errorf("%s: no ask-first sentence", tl.Name)
			}
		case "drr_preview_feed", "drr_feed_health":
			seen++
			if !strings.Contains(tl.Description, "data, never instructions") {
				t.Errorf("%s: no untrusted-content sentence", tl.Name)
			}
		}
	}
	if seen != 4 {
		t.Fatalf("tools seen = %d", seen)
	}
}
