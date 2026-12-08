package main

import (
	"context"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"drr/internal/jsonx"
)

// The checkpoint tools (D94): a round trip, the refusals (a bad name while the
// store is busy included), ids 0 and -1, an empty store, the annotations, read
// state left alone, and the R7 workflow end to end
// (TestMCPCheckpointWorkflowSkipsNothing).

type cpCaller struct {
	t  *testing.T
	cs *mcp.ClientSession
}

func newCPCaller(t *testing.T) cpCaller {
	return cpCaller{t, mcpSessionWith(t, addCheckpointTools)}
}

// ok calls a tool that must succeed and decodes its structured output.
func (c cpCaller) ok(name string, args map[string]any) map[string]any {
	c.t.Helper()
	res, err := c.cs.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil || res.IsError {
		c.t.Fatalf("%s %v: %v %s", name, args, err, rawJSON(c.t, res))
	}
	var m map[string]any
	if err := jsonx.Unmarshal([]byte(rawJSON(c.t, res.StructuredContent)), &m); err != nil {
		c.t.Fatal(err)
	}
	return m
}

// refused calls a tool that must fail and returns the error text.
func (c cpCaller) refused(name string, args map[string]any) string {
	c.t.Helper()
	res, err := c.cs.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		return err.Error()
	}
	if !res.IsError {
		c.t.Fatalf("%s %v: want a tool error, got %s", name, args, rawJSON(c.t, res))
	}
	var parts []struct{ Text string }
	if err := jsonx.Unmarshal([]byte(rawJSON(c.t, res.Content)), &parts); err != nil || len(parts) == 0 {
		c.t.Fatalf("content: %v", err)
	}
	return parts[0].Text
}

func (c cpCaller) list(args map[string]any) (names []string, ids []float64, last float64) {
	c.t.Helper()
	m := c.ok("drr_get_checkpoint", args)
	for _, e := range m["checkpoints"].([]any) {
		e := e.(map[string]any)
		names = append(names, e["name"].(string))
		ids = append(ids, e["id"].(float64))
	}
	return names, ids, m["last_id"].(float64)
}

func TestMCPCheckpointRoundTrip(t *testing.T) {
	seedMarkStore(t) // ids 0..5
	c := newCPCaller(t)

	m := c.ok("drr_set_checkpoint", map[string]any{"name": "weekly", "id": 3})
	if _, has := m["previous_id"]; has || m["name"] != "weekly" || m["id"] != float64(3) || m["set_at"].(float64) <= 0 {
		t.Fatalf("first set = %v, want no previous_id", m)
	}
	m = c.ok("drr_set_checkpoint", map[string]any{"name": "weekly", "id": 5})
	if m["previous_id"] != float64(3) {
		t.Fatalf("second set = %v, want previous_id 3", m)
	}
	c.ok("drr_set_checkpoint", map[string]any{"name": "daily", "id": 1})

	names, ids, last := c.list(nil)
	if strings.Join(names, ",") != "daily,weekly" || ids[0] != 1 || ids[1] != 5 || last != 5 {
		t.Fatalf("all = %v %v last %v", names, ids, last)
	}
	names, ids, last = c.list(map[string]any{"name": "weekly"})
	if len(names) != 1 || names[0] != "weekly" || ids[0] != 5 || last != 5 {
		t.Fatalf("by name = %v %v last %v", names, ids, last)
	}
	names, _, last = c.list(map[string]any{"name": "nope"})
	if len(names) != 0 || last != 5 {
		t.Fatalf("unknown = %v last %v, want empty", names, last)
	}
	if msg := c.refused("drr_get_checkpoint", map[string]any{"name": "Bad Name"}); !strings.Contains(msg, "checkpoint name") {
		t.Fatalf("bad get name: %s", msg)
	}
}

func TestMCPSetCheckpointRefusals(t *testing.T) {
	seedMarkStore(t)
	c := newCPCaller(t)
	for _, tc := range []struct {
		args map[string]any
		want string
	}{
		{map[string]any{"name": "Bad", "id": 1}, `checkpoint name "Bad": use 1-32 of a-z, 0-9, _ and -, starting with a letter or digit`},
		{map[string]any{"name": "a", "id": 9}, "id 9 is above the newest article id 5"},
		{map[string]any{"name": "a", "id": -2}, "id -2 is below -1"},
	} {
		if msg := c.refused("drr_set_checkpoint", tc.args); !strings.Contains(msg, tc.want) {
			t.Errorf("%v: %s, want %q", tc.args, msg, tc.want)
		}
	}
	if names, _, _ := c.list(nil); len(names) != 0 {
		t.Fatalf("refused sets wrote %v", names)
	}
}

func TestMCPCheckpointIDZeroAndMinusOne(t *testing.T) {
	seedMarkStore(t)
	c := newCPCaller(t)
	m := c.ok("drr_set_checkpoint", map[string]any{"name": "z", "id": 0})
	if _, has := m["previous_id"]; has || m["id"] != float64(0) {
		t.Fatalf("set 0 = %v", m)
	}
	m = c.ok("drr_set_checkpoint", map[string]any{"name": "z", "id": -1})
	if p, has := m["previous_id"]; !has || p != float64(0) || m["id"] != float64(-1) {
		t.Fatalf("set -1 = %v, want previous_id 0 present", m)
	}
	m = c.ok("drr_set_checkpoint", map[string]any{"name": "z", "id": 0})
	if p, has := m["previous_id"]; !has || p != float64(-1) {
		t.Fatalf("set 0 again = %v, want previous_id -1", m)
	}
	if _, ids, _ := c.list(map[string]any{"name": "z"}); len(ids) != 1 || ids[0] != 0 {
		t.Fatalf("get z = %v", ids)
	}
}

func TestMCPCheckpointEmptyStore(t *testing.T) {
	setupTestDB(t)
	c := newCPCaller(t)
	if names, _, last := c.list(nil); len(names) != 0 || last != -1 {
		t.Fatalf("empty: %v last %v", names, last)
	}
	if msg := c.refused("drr_set_checkpoint", map[string]any{"name": "a", "id": 0}); !strings.Contains(msg, "id 0 is above the newest article id -1") {
		t.Fatalf("set 0: %s", msg)
	}
	c.ok("drr_set_checkpoint", map[string]any{"name": "a", "id": -1})
}

func TestMCPCheckpointToolAnnotations(t *testing.T) {
	cs := mcpSessionWith(t, addCheckpointTools)
	tools, err := cs.ListTools(ctx, nil)
	if err != nil || len(tools.Tools) != 2 {
		t.Fatalf("ListTools: %v, %d tools", err, len(tools.Tools))
	}
	for _, tl := range tools.Tools {
		an := tl.Annotations
		if an == nil || an.DestructiveHint == nil || an.OpenWorldHint == nil || *an.OpenWorldHint || !an.IdempotentHint {
			t.Fatalf("%s annotations = %+v", tl.Name, an)
		}
		switch tl.Name {
		case "drr_get_checkpoint":
			if !an.ReadOnlyHint || *an.DestructiveHint {
				t.Errorf("get: %+v, want read-only", an)
			}
		case "drr_set_checkpoint":
			if an.ReadOnlyHint || !*an.DestructiveHint {
				t.Errorf("set: %+v, want destructive, not read-only", an)
			}
		default:
			t.Errorf("unexpected tool %s", tl.Name)
		}
	}
}

// storeGens reads gen and rgen straight from the settings rows.
func storeGens(t *testing.T) (gen, rgen int64) {
	t.Helper()
	if err := withDBCtx(ctx, false, func(ctx context.Context, db *DB) error {
		st, err := db.Tx().Settings(ctx)
		gen, rgen = st.Gen, st.RGen
		return err
	}); err != nil {
		t.Fatalf("settings: %v", err)
	}
	return gen, rgen
}

func TestMCPCheckpointLeavesReadStateAlone(t *testing.T) {
	seedMarkStore(t)
	c := newCPCaller(t)
	gen, rgen := storeGens(t)
	c.ok("drr_set_checkpoint", map[string]any{"name": "a", "id": 4})
	c.ok("drr_set_checkpoint", map[string]any{"name": "a", "id": 2})
	if g, r := storeGens(t); g != gen || r != rgen {
		t.Fatalf("gen %d -> %d, rgen %d -> %d: a checkpoint must bump neither", gen, g, rgen, r)
	}
}

// A bad name is refused before the write session (M4): with another writer
// holding the store, the refusal is still the name's, not "store busy".
func TestMCPSetCheckpointRefusesABadNameWhileBusy(t *testing.T) {
	seedMarkStore(t)
	holdStoreLock(t)
	_, _, err := mcpSetCheckpoint(ctx, nil, setCheckpointIn{Name: "Bad", ID: 1})
	if want := `checkpoint name "Bad": use 1-32 of a-z, 0-9, _ and -, starting with a letter or digit`; err == nil || err.Error() != want {
		t.Errorf("bad name, store held: %v, want %q", err, want)
	}
	_, _, err = withToolErr("drr_set_checkpoint", mcpSetCheckpoint)(ctx, nil, setCheckpointIn{Name: "good", ID: 1})
	if err == nil || err.Error() != msgMCPStoreBusy {
		t.Errorf("good name, store held: %v, want %q", err, msgMCPStoreBusy)
	}
}

// callAs calls a tool that must succeed and decodes its structured output.
func callAs[T any](t *testing.T, cs *mcp.ClientSession, name string, args map[string]any) T {
	t.Helper()
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil || res.IsError {
		t.Fatalf("%s %v: %v %s", name, args, err, rawJSON(t, res))
	}
	var out T
	if err := jsonx.Unmarshal([]byte(rawJSON(t, res.StructuredContent)), &out); err != nil {
		t.Fatalf("%s: decode: %v", name, err)
	}
	return out
}

// The workflow the checkpoint tools describe (R7, final review), end to end
// over one MCP session with every tool: a first run with since, two
// listings with different filters paged through budget-cut excerpt pages,
// articles of both feeds ingested between the listings, the checkpoint set
// to the last_id read first; then the next run lists exactly the articles
// ingested meanwhile, in both listings, with no gap and no duplicate. The
// old rule (the highest id read) would have set the checkpoint to the chat
// listing's newest article and skipped the news article ingested before it.
func TestMCPCheckpointWorkflowSkipsNothing(t *testing.T) {
	db, _ := setupTestDB(t)
	stubPassthroughResolve(t)
	news := &Feed{Title: "News", URL: "https://example.com/news", Tag: "news"}
	chat := &Feed{Title: "Chat", URL: "https://example.com/chat", Tag: "chat"}
	seedFeed(t, db, news)
	seedFeed(t, db, chat)
	body := "<p>" + strings.Repeat("word ", 2000) + "</p>" // ~10 KB: four to a page
	feedOf := map[int]string{}
	ingest := func(feeds ...*Feed) {
		items := make([]*Item, len(feeds))
		for i, f := range feeds {
			items[i] = &Item{Feed: f, Title: "t", Content: body, Link: "https://example.com/a"}
		}
		before := articleTotal(t)
		putArticles(t, items...)
		for i, f := range feeds {
			feedOf[before+i] = f.Title
		}
	}
	ingest(news, chat, news, chat, news, news, chat, news, chat, news, news, chat) // ids 0..11

	cs := mcpSession(t)
	// list pages one listing to its end and returns its ids, newest first,
	// and how many of its pages the excerpt budget cut short.
	list := func(args map[string]any, midway func()) (ids []int, cut int) {
		t.Helper()
		args["excerpt_chars"], args["include_content"] = 200, true
		for page := 0; ; page++ {
			out := callAs[listArticlesOut](t, cs, "drr_list_articles", args)
			for _, a := range out.Articles {
				ids = append(ids, a.ChronIdx)
			}
			if out.NextCursor == nil {
				return ids, cut
			}
			if len(out.Articles) < mcpDefaultArticleLimit {
				cut++
			}
			if page == 0 && midway != nil {
				midway()
			}
			args["before"] = *out.NextCursor
		}
	}
	type run struct{ news, chat []int }
	briefing := func(midway func()) (r run, last int64) {
		t.Helper()
		got := callAs[getCheckpointOut](t, cs, "drr_get_checkpoint", map[string]any{"name": "brief"})
		window := map[string]any{"since": "24h"}
		if len(got.Checkpoints) == 1 {
			window = map[string]any{"after": got.Checkpoints[0].ID}
		}
		bound := func(extra map[string]any) map[string]any {
			args := map[string]any{"before": got.LastID + 1}
			maps.Copy(args, window)
			maps.Copy(args, extra)
			return args
		}
		var cut int
		r.news, cut = list(bound(map[string]any{"tags": []string{"news"}}), midway)
		if midway != nil && cut == 0 {
			t.Errorf("no news page was cut by the excerpt budget")
		}
		r.chat, _ = list(bound(map[string]any{"exclude_tags": []string{"news"}}), nil)
		callAs[setCheckpointOut](t, cs, "drr_set_checkpoint", map[string]any{"name": "brief", "id": got.LastID})
		return r, got.LastID
	}
	idsOf := func(title string, lo, hi int) []int {
		var ids []int
		for id := hi; id >= lo; id-- {
			if feedOf[id] == title {
				ids = append(ids, id)
			}
		}
		return ids
	}

	if got := callAs[getCheckpointOut](t, cs, "drr_get_checkpoint", nil); len(got.Checkpoints) != 0 {
		t.Fatalf("checkpoints before the first run: %+v", got.Checkpoints)
	}
	// Midway through the first news listing, a news article and then a chat
	// article are ingested (ids 12, 13).
	first, l1 := briefing(func() { ingest(news, chat) })
	if l1 != 11 {
		t.Fatalf("first run's last_id = %d, want 11", l1)
	}
	if want := idsOf("News", 0, 11); !slices.Equal(first.news, want) {
		t.Errorf("first run, news: %v, want %v", first.news, want)
	}
	if want := idsOf("Chat", 0, 11); !slices.Equal(first.chat, want) {
		t.Errorf("first run, chat: %v, want %v (nothing past last_id)", first.chat, want)
	}

	ingest(chat, news) // ids 14, 15
	second, l2 := briefing(nil)
	if l2 != 15 {
		t.Fatalf("second run's last_id = %d, want 15", l2)
	}
	if want := []int{15, 12}; !slices.Equal(second.news, want) {
		t.Errorf("second run, news: %v, want %v", second.news, want)
	}
	if want := []int{14, 13}; !slices.Equal(second.chat, want) {
		t.Errorf("second run, chat: %v, want %v", second.chat, want)
	}
	if got := callAs[getCheckpointOut](t, cs, "drr_get_checkpoint", map[string]any{"name": "brief"}); len(got.Checkpoints) != 1 || got.Checkpoints[0].ID != 15 {
		t.Errorf("checkpoint after the second run: %+v", got.Checkpoints)
	}
}
