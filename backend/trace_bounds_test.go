package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/alecthomas/kong"

	"drr/doctor"
	"drr/internal/jsonx"
	"drr/trace"
)

// D176: the review's round-1 fixes: bounded diffs and lists, the -p
// flag keeping commas, drr_replay's hints, a keep never setting a file aside,
// and a multi-fetch run's failures.

const stripCandidate = "#strip select=div.note-b"

func TestTraceDiffsAreBounded(t *testing.T) {
	f := recordReplay(t, []string{"#default"}, replayPosts[2:], false)
	id := recordTraces(t, f)
	c := traceCaller(t)

	m := c.ok("drr_replay", map[string]any{"fetch_ids": []int64{id}, "pipe": []string{stripCandidate, "#default"}, "max_content_chars": 30})
	a := arr(m, "articles")[0].(decoded)
	diff, _ := a["diff"].(string)
	if a["diff_truncated"] != true || len([]rune(diff)) != 30 {
		t.Fatalf("replay diff = %q, truncated %v; want cut at 30", diff, a["diff_truncated"])
	}
	full := c.ok("drr_replay", map[string]any{"fetch_ids": []int64{id}, "pipe": []string{stripCandidate, "#default"}})
	fa := arr(full, "articles")[0].(decoded)
	if fa["diff_truncated"] != nil || !strings.Contains(fa["diff"].(string), "-Note B") {
		t.Fatalf("an uncut diff = %v", fa)
	}
}

func TestTraceStepDiffIsBounded(t *testing.T) {
	f := recordReplay(t, []string{stripCandidate, "#default"}, replayPosts[2:], false)
	id := recordTraces(t, f)
	c := traceCaller(t)
	m := c.ok("drr_get_trace", map[string]any{"fetch_id": id, "guid": float64(f.rec.Items[0].GUID), "step": 1, "max_chars": 30})
	step := m["step"].(decoded)
	if step["diff_truncated"] != true || len([]rune(step["diff"].(string))) != 30 {
		t.Fatalf("step = %v", step)
	}
}

func TestTraceListsAreCapped(t *testing.T) {
	l := make([]string, traceListCap+5)
	if got, more := capList(l); len(got) != traceListCap || more != 5 {
		t.Fatalf("capList = %d, %d", len(got), more)
	}
	if got, more := capList(l[:3]); len(got) != 3 || more != 0 {
		t.Fatalf("capList short = %d, %d", len(got), more)
	}
	out := capCoverage(&doctor.Coverage{Share: 0.5, Missing: l, NotOnPage: l[:2], SpanWords: 9})
	if len(out.Missing) != traceListCap || out.MissingMore != 5 || len(out.NotOnPage) != 2 || out.NotOnPageMore != 0 || out.SpanWords != 9 {
		t.Fatalf("capCoverage = %+v", out)
	}
	if capCoverage(nil) != nil {
		t.Fatal("capCoverage(nil)")
	}
}

func TestTraceReplayPipeFlagKeepsCommas(t *testing.T) {
	var cmd TraceReplayCmd
	p, err := kong.New(&cmd)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Parse([]string{"-p", "#strip select=div.a, div.b", "-p", "#default"}); err != nil {
		t.Fatal(err)
	}
	if want := []string{"#strip select=div.a, div.b", "#default"}; !slices.Equal(cmd.Pipe, want) {
		t.Fatalf("pipe = %q, want %q", cmd.Pipe, want)
	}
}

// A replay's candidate reads its fields as drr_update_feed and drr feed upd
// read theirs (D176): absent keeps the feed's, an explicit empty value
// clears it (recipe "" is the default recipe, pipe [] or a lone -p "" and
// ingest "" drop the feed's own for the recipe's), and the ingest and steps
// are trimmed as normalizeFeed trims them. drr_replay's arguments and the
// CLI's flags resolve alike, over the feed as drr.db holds it.
func TestTraceReplayCandidateTellsEmptyFromAbsent(t *testing.T) {
	recipes := map[string]Recipe{
		defaultRecipeName: {Ingest: "#feed", Pipe: []string{"#sanitize", "#minify"}},
		"toolbox":         {Ingest: "cmd", Pipe: []string{"#readability", "#default"}},
	}
	feed := map[int]replayFeed{1: {Recipe: "toolbox", Pipe: []string{"#strip select=p", "#default"}, Ingest: "own-cmd"}}
	rec := trace.Recording{Feed: 1, Ingest: "rec-ingest", Pipe: []string{"#rec"}}
	for _, tc := range []struct {
		name string
		cli  []string
		mcp  string
		want Recipe
	}{
		{"nothing named", nil, `{}`, Recipe{Ingest: "rec-ingest", Pipe: []string{"#rec"}}},
		{"recipe cleared", []string{"-r", ""}, `{"recipe":""}`,
			Recipe{Ingest: "own-cmd", Pipe: []string{"#strip select=p", "#sanitize", "#minify"}}},
		{"pipe cleared", []string{"-p", ""}, `{"pipe":[]}`,
			Recipe{Ingest: "own-cmd", Pipe: []string{"#readability", "#sanitize", "#minify"}}},
		{"ingest cleared", []string{"-i", ""}, `{"ingest":""}`,
			Recipe{Ingest: "cmd", Pipe: []string{"#strip select=p", "#readability", "#sanitize", "#minify"}}},
		{"ingest trimmed", []string{"-i", " other "}, `{"ingest":" other "}`,
			Recipe{Ingest: "other", Pipe: []string{"#strip select=p", "#readability", "#sanitize", "#minify"}}},
		{"recipe cleared with a pipe", []string{"-r", "", "-p", "#default"}, `{"recipe":"","pipe":["#default"]}`,
			Recipe{Ingest: "own-cmd", Pipe: []string{"#sanitize", "#minify"}}},
		{"steps trimmed", []string{"-p", " #default "}, `{"pipe":[" #default ",""]}`,
			Recipe{Ingest: "own-cmd", Pipe: []string{"#readability", "#sanitize", "#minify"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var cmd TraceReplayCmd
			p, err := kong.New(&cmd)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := p.Parse(tc.cli); err != nil {
				t.Fatal(err)
			}
			var in replayIn
			if err := jsonx.Unmarshal([]byte(tc.mcp), &in); err != nil {
				t.Fatal(err)
			}
			for via, cand := range map[string]replayCandidate{"cli": cmd.candidate(), "mcp": in.candidate()} {
				got, err := cand.forFeed(feed, 1).effective(&rec, recipes)
				if err != nil || got.Ingest != tc.want.Ingest || !slices.Equal(got.Pipe, tc.want.Pipe) {
					t.Errorf("%s: %+v, %v; want %+v", via, got, err, tc.want)
				}
			}
		})
	}
}

func TestTraceReplayEmptySinceHasNoLowerBound(t *testing.T) {
	twoRecordings(t)
	out := captureCmdStdout(t)
	if err := (&TraceReplayCmd{Since: "", All: true, AI: "recorded"}).Run(); err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(out.String()); got != "replayed 3 items, 0 changed, 0 not replayable" {
		t.Fatalf("summary = %q", got)
	}
}

// The candidate is judged once for the whole call (a typo is one refusal,
// never a failure per recording), in the CLI and over MCP.
func TestTraceReplayCandidateRefusedOnce(t *testing.T) {
	_, _, f := twoRecordings(t)
	c := traceCaller(t)

	for _, args := range []decoded{
		{"feed_id": f.rec.Feed, "recipe": "nope"},
		{"feed_id": f.rec.Feed, "pipe": []string{"#ai name=ghost"}},
		{"feed_id": f.rec.Feed, "pipe": []string{"#nonsense"}},
	} {
		msg := c.refused("drr_replay", args)
		if !strings.Contains(msg, "nope") && !strings.Contains(msg, "ghost") && !strings.Contains(msg, "invalid pipeline") {
			t.Errorf("%v: %s", args, msg)
		}
	}
	for _, cmd := range []*TraceReplayCmd{
		{Since: "1h", All: true, AI: "recorded", Recipe: new("nope")},
		{Since: "1h", All: true, AI: "recorded", Pipe: []string{"#ai name=ghost", "#default"}},
		{Since: "1h", AI: "recorded", Recipe: new("nope")},
	} {
		err := cmd.Run()
		if err == nil || !errors.Is(err, errValidation) {
			t.Errorf("%+v: err %v, want a validation refusal", cmd, err)
		}
	}
}

// A recording's own failure (here a transform its pipe names that has since
// been removed) is an entry, or counted in the summary, never the run's error.
func TestTraceReplayRecordingFailureIsAnEntry(t *testing.T) {
	f := recordReplay(t, []string{"#ai name=deals", "#default"}, replayPosts[:2], true)
	recordTraces(t, f)
	second := f.rec
	second.At++
	second.Items = f.rec.Items[:1]
	st, err := trace.Open(ctx, globals.Store, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Write(ctx, &second); err != nil {
		t.Fatal(err)
	}
	_ = st.Close()
	if err := withDB(true, func(ctx context.Context, db *DB) error { return db.DeleteTransform(ctx, "deals") }); err != nil {
		t.Fatal(err)
	}

	m := traceCaller(t).ok("drr_replay", map[string]any{"feed_id": f.rec.Feed})
	if failed := arr(m, "failed"); len(failed) != 2 || len(arr(m, "articles")) != 0 {
		t.Fatalf("replay = %v", m)
	}
	out := captureCmdStdout(t)
	if err := (&TraceReplayCmd{Since: "1h", All: true, AI: "recorded"}).Run(); err != nil {
		t.Fatalf("run error: %v", err)
	}
	if got := strings.TrimSpace(out.String()); !strings.HasPrefix(got, "replayed 3 items, 0 changed, 3 not replayable (first: ") {
		t.Fatalf("summary = %q", got)
	}
	// By id, one recording answers its own error.
	if _, err := replay(ctx, replayPlan{FetchIDs: []int64{1}}, 0); err == nil {
		t.Fatal("a single fetch by id did not fail")
	}
}

func TestTraceReplayDropsRepeatedFetchIDs(t *testing.T) {
	twoRecordings(t)
	st, err := trace.Open(ctx, globals.Store, false)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	items, failed, err := replayFetches(ctx, st, replayPlan{Since: 0, Slim: true})
	if err != nil || len(failed) != 0 || len(items) != 3 {
		t.Fatalf("items %d, failed %v, err %v", len(items), failed, err)
	}
	for _, i := range items {
		if i.Content != "" || i.Hash == "" || i.Title == "" {
			t.Fatalf("slim item = %+v", i)
		}
	}
}

func TestTraceDrReplayHints(t *testing.T) {
	cs := mcpSessionWith(t, addTraceTools)
	tools, err := cs.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tl := range tools.Tools {
		if tl.Name != "drr_replay" {
			continue
		}
		a := tl.Annotations
		if !a.ReadOnlyHint || a.DestructiveHint == nil || *a.DestructiveHint || a.OpenWorldHint == nil || !*a.OpenWorldHint {
			t.Fatalf("drr_replay hints = %+v", a)
		}
		return
	}
	t.Fatal("no drr_replay")
}

func TestTraceKeepNeverSetsAFileAside(t *testing.T) {
	db, _ := setupTestDB(t)
	feed := &Feed{Title: "Keep", URL: "https://example.com/feed.xml"}
	seedFeed(t, db, feed)
	path := filepath.Join(globals.Store, trace.FileName)
	junk := []byte("this is not a database, and keep must not move it")
	if err := os.WriteFile(path, junk, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := (&TraceKeepCmd{Feed: feed.id, N: 2}).Run(); err == nil {
		t.Fatal("keep on a foreign traces.db succeeded")
	}
	got, err := os.ReadFile(path)
	if err != nil || string(got) != string(junk) {
		t.Fatalf("the file changed: %v %q", err, got)
	}
	left, _ := filepath.Glob(path + ".broken-*")
	if len(left) != 0 {
		t.Fatalf("a keep set the file aside: %v", left)
	}
	// The writer, which owns the file, still starts it over.
	st, err := trace.Open(ctx, globals.Store, true)
	if err != nil {
		t.Fatal(err)
	}
	_ = st.Close()
	if left, _ = filepath.Glob(path + ".broken-*"); len(left) != 1 {
		t.Fatalf("the writer's open set aside %v", left)
	}
}

func TestTracesReplayRefusesNewIngestOverHTTP(t *testing.T) {
	f := recordReplay(t, []string{"#default"}, replayPosts[:2], false)
	id := recordTraces(t, f)
	h := cpCaller{t, mcpHTTPSession(t)}
	msg := h.refused("drr_replay", map[string]any{"fetch_ids": []int64{id}, "ingest": "fetch-new-ingest"})
	if !strings.Contains(msg, "ingest \"fetch-new-ingest\" is a new shell command") {
		t.Fatalf("over HTTP: %s", msg)
	}
}
