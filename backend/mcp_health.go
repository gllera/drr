package main

import (
	"cmp"
	"context"
	"slices"
	"time"

	"drr/doctor"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The thresholds are the reader's grading too: gen-ts emits them into
// format.gen.ts as FAIL_STREAK_CRIT, STALE_AFTER_SEC and STALE_CRIT_SEC, which
// feedGrade (frontend/src/js/manage/feed-health.ts) and isStale
// (frontend/src/js/fmt.ts) read, so the two sides grade alike (D85, D93,
// D115).
const (
	healthFailStreak = 3
	healthStaleAfter = 3 * 86400
	healthStaleCrit  = 14 * 86400
)

// Feed statuses and severities of drr_feed_health.
const (
	healthOK           = "healthy"
	healthError        = "error"
	healthStale        = "stale"
	healthNeverFetched = "never_fetched"

	sevWarn = "warn"
	sevCrit = "crit"
)

// feedStatus grades one feed from its vitals: errText is the last fetch's
// error ("" when it succeeded), failStreak the consecutive failures, lastOK
// the unix time of the last successful fetch (0: never) and now the clock.
func feedStatus(errText string, failStreak int, lastOK, now int64) (status, severity string) {
	switch {
	case errText != "" || failStreak >= healthFailStreak:
		return healthError, sevCrit
	case lastOK <= 0:
		return healthNeverFetched, sevWarn
	}
	switch age := now - lastOK; {
	case age >= healthStaleCrit:
		return healthStale, sevCrit
	case age >= healthStaleAfter:
		return healthStale, sevWarn
	}
	return healthOK, ""
}

type feedHealthIn struct {
	IncludeHealthy bool  `json:"include_healthy,omitzero" jsonschema:"Also list the healthy feeds. Off by default: only feeds that are failing, stale or never fetched are listed. The counts always cover every selected feed."`
	FeedIDs        []int `json:"feed_ids,omitempty" jsonschema:"Only these feed ids (counts included). Omit for every feed. Ids come from drr_overview."`
	Content        bool  `json:"content,omitzero" jsonschema:"Also check each feed: for text feeds (Summarize on) their recent articles for thin bodies, a block repeated across articles and duplicate titles, and their recorded coverage; for every feed the processing notes (excerpt, truncated, ai-failed, strip-held, selfhost-kept) and what #strip removed (stripped: text no other article's removals share) in the last 7 days' recordings. Reads the store and traces.db only."`
}

type feedHealthCounts struct {
	Healthy      int `json:"healthy" jsonschema:"Feeds fetched successfully within the last 3 days and not failing."`
	Error        int `json:"error" jsonschema:"Feeds whose last fetch failed, or that failed 3 or more fetches in a row."`
	Stale        int `json:"stale" jsonschema:"Feeds with no successful fetch for 3 or more days (warn), 14 or more (crit), and no error."`
	NeverFetched int `json:"never_fetched" jsonschema:"Feeds with no successful fetch yet and no error."`
}

type feedHealthFeed struct {
	ID         int    `json:"id" jsonschema:"Feed id."`
	Title      string `json:"title" jsonschema:"Feed title."`
	URL        string `json:"url" jsonschema:"Feed URL."`
	Tag        string `json:"tag,omitempty" jsonschema:"The feed's tag, if any."`
	Status     string `json:"status" jsonschema:"One of healthy, error, stale, never_fetched."`
	Severity   string `json:"severity,omitempty" jsonschema:"warn or crit; absent for a healthy feed."`
	Error      string `json:"error,omitempty" jsonschema:"The last fetch's error text; absent when it succeeded."`
	FailStreak int    `json:"fail_streak" jsonschema:"Consecutive failed fetches."`
	LastOK     int64  `json:"last_ok" jsonschema:"Unix seconds of the last successful fetch; 0 when there has been none."`
	LastNew    int64  `json:"last_new" jsonschema:"Unix seconds when the feed last stored a new article; 0 when never."`
	Total      int    `json:"total" jsonschema:"Stored articles of this feed."`
	Unread     int    `json:"unread" jsonschema:"Unread stored articles of this feed."`
	// Content is set only with content: true (D173).
	Content             []doctor.Finding `json:"content,omitempty" jsonschema:"Content findings: thin, repeated, duplicates, coverage, stripped, and fallback note kinds; only with content: true."`
	ContentWaitingSince int64            `json:"content_waiting_since,omitzero" jsonschema:"Unix seconds of the feed's last config change when too few articles have arrived since to judge it (changed, waiting for new articles); only with content: true."`
	// The sample's dates: a quiet feed is judged on old articles (spec §4,
	// checkup M5).
	SampleFrom int64 `json:"sample_from,omitzero" jsonschema:"Unix seconds when the oldest article the thin, repeated and duplicates checks sampled was stored; only with content: true, for a Summarize feed with a sample."`
	SampleTo   int64 `json:"sample_to,omitzero" jsonschema:"Unix seconds when the newest sampled article was stored; with sample_from it dates the sample, which for a quiet feed may be old."`
}

type feedHealthOut struct {
	Now    int64            `json:"now" jsonschema:"The clock the grades were computed at, unix seconds."`
	Counts feedHealthCounts `json:"counts" jsonschema:"Feeds per status among the selected feeds."`
	Feeds  []feedHealthFeed `json:"feeds" jsonschema:"The non-healthy feeds (all selected feeds with include_healthy), crit before warn then by id."`
	// Unsortable is the store's, whatever the feeds selected (the
	// categories design §4, D136).
	Unsortable int64 `json:"unsortable" jsonschema:"Articles the category sorter gave up on: the model gave no usable verdict for them 3 times (drr category sort --again tries them again). 0 without categories."`
	// Traces is tracesState's note (D176).
	Traces string `json:"traces,omitempty" jsonschema:"Set when the checks over the recordings (fallback notes, coverage, stripped) could not judge the last day: traces.db unreadable or holding no recording (they did not run), or nothing recorded since a date (the recorder stopped; they judged only what came before). Absent when they ran over a live recorder, and without content."`
}

// feedHealth is the drr_feed_health report at the clock now: the overview's
// vitals graded, with the unread counts of the reader's state and the
// store's unsortable count, all read in one session.
func feedHealth(ctx context.Context, in feedHealthIn, now int64) (feedHealthOut, error) {
	out := feedHealthOut{Now: now, Feeds: []feedHealthFeed{}}
	err := withDBCtx(ctx, false, func(ctx context.Context, db *DB) error {
		ov, err := buildOverview(ctx, db)
		if err != nil {
			return err
		}
		st, err := db.Tx().State(ctx)
		if err != nil {
			return err
		}
		// The overview read the store's count in this session (viewOfSorting).
		out.Unsortable = ov.Sorting.Unsortable
		var acks []checkupAck
		var trs *doctorTraceReads
		if in.Content {
			if acks, err = checkupAcks(ctx, db); err != nil {
				return err
			}
			// Opened once per call, closed before it returns (D176).
			trs = openDoctorTraces(ctx, globals.Store)
			defer trs.close()
		}
		unread := make(map[int]int, len(st.Feeds))
		for _, f := range st.Feeds {
			unread[f.ID] = f.Unread
		}
		for _, f := range ov.Feeds {
			if len(in.FeedIDs) > 0 && !slices.Contains(in.FeedIDs, f.ID) {
				continue
			}
			status, sev := feedStatus(f.Error, f.FailStreak, f.LastOK, now)
			switch status {
			case healthError:
				out.Counts.Error++
			case healthStale:
				out.Counts.Stale++
			case healthNeverFetched:
				out.Counts.NeverFetched++
			default:
				out.Counts.Healthy++
			}
			var content feedContent
			if in.Content {
				feed, err := db.FeedByID(ctx, f.ID)
				if err != nil {
					return err
				}
				if content, err = feedContentFindings(ctx, db, trs.store(), feed, now); err != nil {
					return err
				}
				trs.saw(content)
				markAcknowledged(content.Findings, feed, acks)
			}
			if status == healthOK && !in.IncludeHealthy &&
				len(content.Findings) == 0 && content.WaitingSince == 0 {
				continue
			}
			out.Feeds = append(out.Feeds, feedHealthFeed{
				ID: f.ID, Title: f.Title, URL: f.URL, Tag: f.Tag,
				Status: status, Severity: sev, Error: f.Error,
				FailStreak: f.FailStreak, LastOK: f.LastOK, LastNew: f.LastNew,
				Total: f.Total, Unread: unread[f.ID],
				Content: content.Findings, ContentWaitingSince: content.WaitingSince,
				SampleFrom: content.Sample[0], SampleTo: content.Sample[1],
			})
		}
		if in.Content {
			_, _, out.Traces = trs.state(now)
		}
		return nil
	})
	if err != nil {
		return feedHealthOut{}, err
	}
	rank := func(s string) int {
		switch s {
		case sevCrit:
			return 0
		case sevWarn:
			return 1
		}
		return 2
	}
	slices.SortFunc(out.Feeds, func(a, b feedHealthFeed) int {
		return cmp.Or(cmp.Compare(rank(a.Severity), rank(b.Severity)), cmp.Compare(a.ID, b.ID))
	})
	return out, nil
}

func mcpFeedHealth(ctx context.Context, _ *mcp.CallToolRequest, in feedHealthIn) (*mcp.CallToolResult, feedHealthOut, error) {
	out, err := feedHealth(ctx, in, time.Now().Unix())
	if err != nil {
		return nil, feedHealthOut{}, err
	}
	return nil, out, nil
}

// addHealthTools registers the feed-health tool group.
func addHealthTools(s *mcp.Server) {
	addTool(s, &mcp.Tool{
		Name:        "drr_feed_health",
		Title:       "Feed health",
		Description: "List the feeds that are failing or stale, graded like the reader's feed manager: error (the last fetch failed, or 3+ in a row; crit), stale (no successful fetch for 3+ days, warn; 14+ days, crit), never_fetched (no successful fetch and no error; warn). Each feed carries its error, fail streak, last success, last new article, article total and unread count; counts per status cover every selected feed. Healthy feeds are listed only with include_healthy, or with content when they have a content finding. With content, each Summarize feed's 10 newest articles (those after its last config change) are also checked for thin bodies, a block repeated across articles and duplicate titles, its recorded coverage against the pages is checked (median under 0.8), and every feed's processing notes in the last 7 days of recordings (traces.db) are checked for fallbacks, and what #strip removed for text no other article's removals share (stripped: likely story text), with no outbound request. A sampled feed carries its sample's dates (sample_from, sample_to), and traces says when the recordings could not be judged (traces.db unreadable, none, or the recorder stopped). unsortable counts the articles the category sorter gave up on. Reads the store, and with content traces.db — no outbound requests, nothing is modified." + mcpTraceWarning,
		Annotations: readOnlyTool(false),
	}, mcpFeedHealth)
}
