package main

import (
	"cmp"
	"context"
	"encoding/json/jsontext"
	"fmt"
	"strconv"
	"strings"
	"time"

	"drr/mod"
)

// `drr trace` (D176, spec §9.5): the flight recorder from the CLI, over
// the cores the MCP tools share (mcp_traces.go). The reads open traces.db
// read-only; only keep writes it. Recorded pages are third-party text.
type TraceGroup struct {
	Ls     TraceLsCmd     `cmd:"" help:"List the recorded items, newest first."`
	Show   TraceShowCmd   `cmd:"" help:"Show one recorded item: its coverage report and inputs, or with --step its content after a step of the pipe."`
	Replay TraceReplayCmd `cmd:"" help:"Replay recordings through a candidate recipe, pipe or ingest with no request; --all runs every recording since --since through this binary and lists the items that changed."`
	Keep   TraceKeepCmd   `cmd:"" help:"Keep the next N recorded items of a feed for 30 days."`
	Export TraceExportCmd `cmd:"" help:"Write one recording as JSON on stdout, bodies base64."`
	Stats  TraceStatsCmd  `cmd:"" help:"Print traces.db's size, counts, oldest recording and the drops per day."`
}

type TraceLsCmd struct {
	Feed  []int  `optional:"" help:"Only this feed (repeatable)."`
	Since string `optional:"" help:"Only fetches at or after this time: a duration before now (7d), a date or an RFC3339 instant."`
	Until string `optional:"" help:"Only fetches before this time."`
	Why   string `optional:"" help:"Only items kept for this reason: sample, note or keep."`
	Limit int    `default:"50" help:"Maximum items."`
	formatFlag
}

func (o *TraceLsCmd) Run() error {
	out, err := listTraces(context.Background(), o.Feed, o.Since, o.Until, o.Why, o.Limit)
	if err != nil {
		return err
	}
	return printFormatted(o.Format, out)
}

type TraceShowCmd struct {
	Fetch int64  `arg:"" help:"The recording (fetch id), from 'trace ls'."`
	GUID  uint32 `arg:"" help:"The item's guid."`
	Step  int    `optional:"" help:"The item's content after this step of the recorded pipe (1-based), with a diff against the step before."`
	HTML  bool   `name:"html" help:"With --step: print the content's markup, not its text."`
	Chars int    `default:"4000" help:"With --step: cut the content to this many characters (negative: no cut)."`
	formatFlag
}

func (o *TraceShowCmd) Run() error {
	in := getTraceIn{FetchID: o.Fetch, GUID: o.GUID, Step: o.Step, MaxChars: o.Chars}
	if o.HTML {
		in.Format = "html"
	}
	out, err := getTrace(context.Background(), in)
	if err != nil {
		return err
	}
	if out.Step == nil {
		return printFormatted(o.Format, out)
	}
	s := out.Step
	fmt.Fprintf(stdout, "fetch %d item %d, step %d %q\n", out.FetchID, out.GUID, s.N, s.Name)
	if s.Error != "" {
		fmt.Fprintln(stdout, "error:", s.Error)
	}
	switch s.Dropped {
	case "":
	case heldOutcome:
		fmt.Fprintln(stdout, "held for the next fetch")
	default:
		fmt.Fprintln(stdout, "dropped by", s.Dropped)
	}
	if s.Diff != "" {
		fmt.Fprintln(stdout, s.Diff)
	} else if s.Error == "" && s.Dropped == "" {
		fmt.Fprintln(stdout, "(this step changed nothing)")
	}
	if s.Output != "" {
		fmt.Fprintf(stdout, "--- output (%s)\n%s\n", s.Format, s.Output)
		if s.Truncated {
			fmt.Fprintln(stdout, "[cut at --chars]")
		}
	}
	return nil
}

type TraceReplayCmd struct {
	Feed   []int    `optional:"" help:"Only this feed's recordings (repeatable); every feed by default."`
	Since  string   `default:"7d" help:"Replay the fetches at or after this time: a duration before now, a date or an RFC3339 instant."`
	Recipe *string  `short:"r" optional:"" help:"Replay as if the feed used this recipe; without -p under the feed's own pipe, as drr feed upd -r keeps it. Empty (\"\") for the default recipe."`
	Pipe   []string `short:"p" sep:"none" optional:"" help:"Replay through this pipe, one step per -p, as a feed-level pipe; #default expands to the recipe's effective pipe: -r's, else the feed's current recipe, as drr feed upd -p would run it. A single -p \"\" replays without the feed's own pipe (⇒ recipe's)."`
	Ingest *string  `short:"i" optional:"" help:"Replay through this ingest (default: the feed's own, else its recipe's; for a deleted feed, the recorded one unless -r names a recipe; one the recording did not run is not recorded). Empty (\"\") replays without the feed's own (⇒ recipe's)."`
	AI     string   `name:"ai" default:"recorded" enum:"recorded,live" help:"#ai steps: recorded answers only, or live (calls the Claude API for an input the recording lacks; spends)."`
	All    bool     `help:"Replay every recording since --since and list only the items whose result changed from the recording's, then one summary line."`
	Limit  int      `default:"20" help:"Without --all: maximum articles printed."`
	Chars  int      `default:"4000" help:"Without --all: cut each article's content to this many characters (negative: no cut)."`
	formatFlag
}

// candidate is the flags' candidate, read as drr feed upd reads the same
// flags (UpdCmd): an absent flag keeps the feed's, an empty one clears; -p is
// nil when absent, and a lone -p "" is present and clears (candidateOf).
func (o *TraceReplayCmd) candidate() replayCandidate {
	var pipe *[]string
	if o.Pipe != nil {
		pipe = &o.Pipe
	}
	return candidateOf(o.Recipe, pipe, o.Ingest)
}

func (o *TraceReplayCmd) Run() error {
	ctx := context.Background()
	since, _, err := parseWindow(o.Since, "", time.Now(), "--since", "--until")
	if err != nil {
		return refuse("%v", err)
	}
	plan := replayPlan{Feeds: o.Feed, AI: o.AI, Cand: o.candidate()}
	if since != nil { // "" is no lower bound
		plan.Since = *since
	}
	if o.All {
		plan.Slim = true
		return replayAll(ctx, plan)
	}
	plan.Limit = o.Limit
	out, err := replay(ctx, plan, o.Chars)
	if err != nil {
		return err
	}
	return printFormatted(o.Format, out)
}

// replayAll is `trace replay --all`: every recording since the plan's start
// through the candidate (the recorded pipe by default), judged by the hash
// against the recorded item's whatever the versions (Same is nil across
// them), listing only the changed items and ending with one summary line.
func replayAll(ctx context.Context, plan replayPlan) error {
	st, err := openTracesRead(ctx, globals.Store)
	if err != nil {
		return err
	}
	if st == nil {
		return refuse("%s", noRecordingsMsg)
	}
	defer func() { _ = st.Close() }()
	items, failed, err := replayFetches(ctx, st, plan)
	if err != nil {
		return err
	}
	// Not replayable is a result with no outcome to compare: a missing input
	// (Err with no Dropped: not recorded, not yielded, no such item) or a
	// recording that failed. A pipe error is an outcome (Dropped "error: ...")
	// and compares like any other.
	var replayed, changed, unreplayable int
	firstErr := ""
	for _, f := range failed {
		n := max(f.Items, 1)
		replayed += n
		unreplayable += n
		firstErr = cmp.Or(firstErr, f.Err)
	}
	for _, i := range items {
		replayed++
		switch {
		case i.Err != "" && i.Dropped == "":
			unreplayable++
			firstErr = cmp.Or(firstErr, i.Err)
		case i.Hash != i.RecordedHash || i.Dropped != i.RecordedDropped:
			changed++
			fmt.Fprintf(stdout, "fetch %d feed %d item %d %s: %s\n", i.FetchID, i.Feed, i.GUID, strconv.Quote(i.Title), changeText(i))
		}
	}
	line := fmt.Sprintf("replayed %d items, %d changed, %d not replayable", replayed, changed, unreplayable)
	if firstErr != "" {
		line += " (first: " + firstErr + ")"
	}
	fmt.Fprintln(stdout, line)
	return nil
}

func changeText(i replayedItem) string {
	switch {
	case strings.HasPrefix(i.Dropped, "error: ") && i.Dropped != i.RecordedDropped:
		return "now fails (" + i.Dropped + ")"
	case i.Dropped != i.RecordedDropped && i.Dropped != "":
		return "now dropped by " + i.Dropped
	case i.RecordedDropped == heldOutcome && i.Dropped == "":
		return "was held, now kept"
	case i.Dropped != i.RecordedDropped:
		return "was dropped by " + i.RecordedDropped + ", now kept"
	}
	return "content changed"
}

type TraceKeepCmd struct {
	Feed int `arg:"" help:"The feed."`
	N    int `arg:"" help:"How many of its next recorded items to keep (1-50)."`
}

func (o *TraceKeepCmd) Run() error {
	if err := keepTraces(context.Background(), o.Feed, o.N); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "keeping the next %d recorded items of feed %d\n", o.N, o.Feed)
	return nil
}

type TraceExportCmd struct {
	Fetch int64 `arg:"" help:"The recording (fetch id)."`
}

type exportInput struct {
	Kind string         `json:"kind"`
	Key  string         `json:"key"`
	Meta map[string]any `json:"meta,omitempty"`
	GUID uint32         `json:"guid,omitzero"`
	Body []byte         `json:"body,omitempty"` // base64
}

type exportItem struct {
	GUID     uint32         `json:"guid"`
	Article  *int64         `json:"article_id,omitzero"`
	Title    string         `json:"title,omitempty"`
	Link     string         `json:"link,omitempty"`
	Item     jsontext.Value `json:"item,omitempty"`
	Notes    []mod.Note     `json:"notes,omitempty"`
	Dropped  string         `json:"dropped,omitempty"`
	Hash     string         `json:"hash,omitempty"`
	Why      string         `json:"why,omitempty"`
	Until    int64          `json:"until,omitzero"`
	Coverage *float64       `json:"coverage,omitzero"`
	Report   jsontext.Value `json:"report,omitempty"`
}

type exportOut struct {
	FetchID   int64         `json:"fetch_id"`
	Feed      int           `json:"feed_id"`
	At        int64         `json:"at"`
	Version   string        `json:"version"`
	URL       string        `json:"url"`
	Ingest    string        `json:"ingest"`
	Pipe      []string      `json:"pipe"`
	Lang      string        `json:"lang,omitempty"`
	Summarize bool          `json:"summarize,omitzero"`
	Inputs    []exportInput `json:"inputs"`
	Items     []exportItem  `json:"items"`
}

func (o *TraceExportCmd) Run() error {
	ctx := context.Background()
	st, err := openTracesRead(ctx, globals.Store)
	if err != nil {
		return err
	}
	if st == nil {
		return refuse("%s", noRecordingsMsg)
	}
	defer func() { _ = st.Close() }()
	rec, err := st.Get(ctx, o.Fetch)
	if err != nil {
		return err
	}
	out := exportOut{FetchID: o.Fetch, Feed: rec.Feed, At: rec.At, Version: rec.Version, URL: rec.URL, Ingest: rec.Ingest,
		Pipe: rec.Pipe, Lang: rec.Lang, Summarize: rec.Summarize, Inputs: []exportInput{}, Items: []exportItem{}}
	if out.Pipe == nil {
		out.Pipe = []string{}
	}
	for _, x := range rec.Inputs {
		out.Inputs = append(out.Inputs, exportInput{Kind: x.Kind, Key: x.Key, Meta: x.Meta, GUID: x.GUID, Body: x.Body})
	}
	for _, it := range rec.Items {
		e := exportItem{GUID: it.GUID, Article: it.Article, Title: it.Title, Link: it.Link, Notes: it.Notes,
			Dropped: it.Dropped, Hash: it.Hash, Why: it.Why, Until: it.Until, Coverage: it.Coverage}
		e.Item, e.Report = it.Item, it.Report // the recorded bytes as they are
		out.Items = append(out.Items, e)
	}
	return printFormatted("json", out)
}

type TraceStatsCmd struct {
	formatFlag
}

type traceStatsOut struct {
	Bytes        int64            `json:"bytes"`
	Fetches      int64            `json:"fetches"`
	Items        int64            `json:"items"`
	Kept         int64            `json:"kept"`
	Oldest       int64            `json:"oldest"`
	DroppedByDay map[string]int64 `json:"dropped_by_day"`
}

func (o *TraceStatsCmd) Run() error {
	ctx := context.Background()
	out := traceStatsOut{DroppedByDay: map[string]int64{}}
	st, err := openTracesRead(ctx, globals.Store)
	if err != nil {
		return err
	}
	if st != nil {
		defer func() { _ = st.Close() }()
		s, err := st.Stats(ctx)
		if err != nil {
			return err
		}
		out = traceStatsOut{Bytes: s.Bytes, Fetches: s.Fetches, Items: s.Items, Kept: s.Kept, Oldest: s.Oldest, DroppedByDay: s.DroppedByDay}
	}
	return printFormatted(o.Format, out)
}
