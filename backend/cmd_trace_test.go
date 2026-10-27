package main

import (
	"context"
	"encoding/base64"
	"strconv"
	"strings"
	"testing"

	"drr/internal/jsonx"
	"drr/trace"
)

// D176: the `drr trace` commands, over recordings made as
// mcp_traces_test.go makes them.

// twoRecordings records the fixture's two items, then a second fetch of the
// same feed holding only the first item, as traces.db keeps them.
func twoRecordings(t *testing.T) (a, b int64, f *replayFixture) {
	t.Helper()
	f = recordReplay(t, []string{"#default"}, replayPosts[:2], false)
	a = recordTraces(t, f)
	second := f.rec
	second.At++
	second.Items = f.rec.Items[:1]
	st, err := trace.Open(ctx, globals.Store, true)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if b, err = st.Write(ctx, &second); err != nil {
		t.Fatal(err)
	}
	return a, b, f
}

func TestTraceReplayAllListsChanges(t *testing.T) {
	a, _, _ := twoRecordings(t)
	out := captureCmdStdout(t)

	// The recorded pipe reproduces every hash: no line but the summary.
	if err := (&TraceReplayCmd{Since: "1h", All: true, AI: "recorded"}).Run(); err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(out.String()); got != "replayed 3 items, 0 changed, 0 not replayable" {
		t.Fatalf("unchanged run = %q", got)
	}

	// A candidate dropping one post changes it in the first recording only:
	// the second holds the other post.
	out.Reset()
	cmd := &TraceReplayCmd{Since: "1h", All: true, AI: "recorded", Pipe: []string{"#filter drop_title=/Notes/", "#default"}}
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 2 || !strings.HasPrefix(lines[0], "fetch "+strconv.FormatInt(a, 10)+" ") || !strings.Contains(lines[0], "Notes on lighting") ||
		!strings.Contains(lines[0], "now dropped by filter") || lines[1] != "replayed 3 items, 1 changed, 0 not replayable" {
		t.Fatalf("lines = %q", lines)
	}

	// A candidate whose page fetch is not recorded is not replayable.
	out.Reset()
	cmd = &TraceReplayCmd{Since: "1h", All: true, AI: "recorded", Pipe: []string{"#readability", "#default"}}
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	if last := out.String()[strings.LastIndex(strings.TrimSpace(out.String()), "\n")+1:]; !strings.Contains(last, "not replayable (first: not recorded: request ") {
		t.Fatalf("summary = %q", last)
	}
}

// D176 (the final review's case): `drr trace replay --all -r toolbox`,
// a recipe whose ingest is a command, over the recordings of a live #feed feed
// and of a feed since deleted. The recipe's ingest applies to both, as for any
// feed, so every item is not recorded: the deleted feed's RSS items do not
// replay through toolbox's pipe as if its command were the recorded #feed.
func TestTraceReplayAllRecipeOverADeletedFeed(t *testing.T) {
	f := recordReplay(t, []string{"#default"}, replayPosts[:2], false)
	recordTraces(t, f)
	gone := f.rec
	gone.Feed, gone.At = f.rec.Feed+100, f.rec.At+1 // a feed drr.db does not hold
	st, err := trace.Open(ctx, globals.Store, true)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Write(ctx, &gone); err != nil {
		t.Fatal(err)
	}
	_ = st.Close()
	cmd := toolboxJSON(t)
	if err := withDB(true, func(ctx context.Context, db *DB) error {
		return db.PutRecipe(ctx, "toolbox", Recipe{Ingest: cmd})
	}); err != nil {
		t.Fatal(err)
	}
	out := captureCmdStdout(t)

	recipe := "toolbox"
	if err := (&TraceReplayCmd{Since: "1h", All: true, AI: "recorded", Recipe: &recipe}).Run(); err != nil {
		t.Fatal(err)
	}
	if got, want := strings.TrimSpace(out.String()), "replayed 4 items, 0 changed, 4 not replayable (first: not recorded: ingest "+cmd+")"; got != want {
		t.Fatalf("summary = %q, want %q", got, want)
	}
}

func TestTraceCmdLsShowStatsKeep(t *testing.T) {
	a, _, f := twoRecordings(t)
	out := captureCmdStdout(t)

	if err := (&TraceLsCmd{Since: "1h", Limit: 50}).Run(); err != nil {
		t.Fatal(err)
	}
	var ls listTracesOut
	if err := jsonx.Unmarshal(out.Bytes(), &ls); err != nil || len(ls.Items) != 3 {
		t.Fatalf("ls = %v, %s", err, out)
	}

	out.Reset()
	guid := f.rec.Items[0].GUID
	if err := (&TraceShowCmd{Fetch: a, GUID: guid, Step: 1, Chars: 4000}).Run(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), `step 1 "#sanitize"`) || !strings.Contains(out.String(), "--- output (text)") {
		t.Fatalf("show --step = %s", out)
	}
	out.Reset()
	if err := (&TraceShowCmd{Fetch: a, GUID: guid, Chars: 4000}).Run(); err != nil || !strings.Contains(out.String(), `"pipe"`) {
		t.Fatalf("show = %v, %s", err, out)
	}
	if err := (&TraceShowCmd{Fetch: a, GUID: guid, Step: 9}).Run(); err == nil || !strings.Contains(err.Error(), "the recorded pipe has") {
		t.Fatalf("step beyond: %v", err)
	}

	out.Reset()
	if err := (&TraceStatsCmd{}).Run(); err != nil {
		t.Fatal(err)
	}
	var st traceStatsOut
	if err := jsonx.Unmarshal(out.Bytes(), &st); err != nil || st.Fetches != 2 || st.Items != 3 || st.Oldest == 0 {
		t.Fatalf("stats = %v, %+v", err, st)
	}

	out.Reset()
	if err := (&TraceKeepCmd{Feed: f.rec.Feed, N: 3}).Run(); err != nil {
		t.Fatal(err)
	}
	st2, err := trace.Open(ctx, globals.Store, false)
	if err != nil {
		t.Fatal(err)
	}
	defer st2.Close()
	if s, err := st2.Stats(ctx); err != nil || s.Kept != 3 {
		t.Fatalf("kept = %+v, %v", s, err)
	}
}

func TestTraceCmdNoFile(t *testing.T) {
	setupTestDB(t)
	out := captureCmdStdout(t)
	if err := (&TraceLsCmd{Limit: 50}).Run(); err != nil || !strings.Contains(out.String(), `"items": []`) && !strings.Contains(out.String(), `"items":[]`) {
		t.Fatalf("ls = %v, %s", err, out)
	}
	out.Reset()
	if err := (&TraceStatsCmd{}).Run(); err != nil || !strings.Contains(out.String(), `"fetches"`) {
		t.Fatalf("stats = %v, %s", err, out)
	}
	for name, err := range map[string]error{
		"show":   (&TraceShowCmd{Fetch: 1, GUID: 1}).Run(),
		"replay": (&TraceReplayCmd{Since: "7d", AI: "recorded"}).Run(),
		"all":    (&TraceReplayCmd{Since: "7d", AI: "recorded", All: true}).Run(),
		"export": (&TraceExportCmd{Fetch: 1}).Run(),
	} {
		if err == nil || !strings.Contains(err.Error(), "no recordings in this data dir") {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestTraceCmdExport(t *testing.T) {
	a, _, _ := twoRecordings(t)
	out := captureCmdStdout(t)
	if err := (&TraceExportCmd{Fetch: a}).Run(); err != nil {
		t.Fatal(err)
	}
	var got struct {
		FetchID int64
		Inputs  []struct {
			Kind, Key, Body string
		}
		Items []struct{ GUID uint32 }
	}
	if err := jsonx.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatalf("export is not JSON: %v\n%s", err, out)
	}
	if got.FetchID != a || len(got.Items) != 2 || len(got.Inputs) == 0 {
		t.Fatalf("export = %+v", got)
	}
	st, err := trace.Open(ctx, globals.Store, false)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	rec, err := st.Get(ctx, a)
	if err != nil {
		t.Fatal(err)
	}
	if len(rec.Inputs) != len(got.Inputs) {
		t.Fatalf("inputs %d, exported %d", len(rec.Inputs), len(got.Inputs))
	}
	var bodies int
	for k, in := range rec.Inputs {
		b, err := base64.StdEncoding.DecodeString(got.Inputs[k].Body)
		if err != nil || string(b) != string(in.Body) {
			t.Fatalf("input %d body does not decode to the recorded bytes (err %v)", k, err)
		}
		if len(in.Body) > 0 {
			bodies++
		}
	}
	if bodies == 0 {
		t.Fatal("no input held a body to compare")
	}
}
