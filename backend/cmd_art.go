package main

import (
	"context"
	"fmt"
	"regexp"
	"strconv"
	"time"

	"drr/engine"
)

// dayWeekRe matches the `d`/`w` duration units time.ParseDuration lacks. No Go
// duration unit contains either letter (ns/µs/ms/s/m/h), so rewriting them to
// hours is unambiguous and composes with the built-in units ("1d12h").
var dayWeekRe = regexp.MustCompile(`([0-9]+(?:\.[0-9]+)?)([dw])`)

// parseTimeBound resolves a --since/--until value to a unix second. Accepted
// forms, tried in order: a relative duration before `now` (Go units plus d/w),
// a bare local date, or an RFC3339 instant. Bare unix seconds are deliberately
// not a form.
func parseTimeBound(s string, now time.Time) (int64, error) {
	if s == "" {
		return 0, fmt.Errorf("empty time value")
	}

	expanded := dayWeekRe.ReplaceAllStringFunc(s, func(m string) string {
		g := dayWeekRe.FindStringSubmatch(m)
		n, err := strconv.ParseFloat(g[1], 64)
		if err != nil {
			return m // leave it for ParseDuration to reject
		}
		if g[2] == "w" {
			n *= 7
		}
		return strconv.FormatFloat(n*24, 'f', -1, 64) + "h"
	})
	if d, err := time.ParseDuration(expanded); err == nil {
		if d < 0 {
			return 0, fmt.Errorf("negative duration %q: a window bound cannot be in the future", s)
		}
		return now.Add(-d).Unix(), nil
	}

	if t, err := time.ParseInLocation("2006-01-02", s, time.Local); err == nil {
		return t.Unix(), nil
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t.Unix(), nil
	}

	return 0, fmt.Errorf("invalid time %q: want a duration before now (24h, 7d, 2w), a date (2006-01-02), or an RFC3339 instant (2006-01-02T15:04:05Z)", s)
}

type ArtCmd struct {
	ID     []int    `short:"i" optional:"" help:"Filter by feed ID(s)."`
	Tag    []string `short:"g" optional:"" help:"Filter by tag(s)."`
	Limit  int      `short:"l" default:"50" help:"Max articles to return."`
	Before *int     `short:"b" optional:"" help:"Return articles before this artID (exclusive). Omit for newest."`
	Query  string   `short:"q" optional:"" help:"Only articles whose title contains this text (accent- and case-insensitive)."`
	Since  string   `short:"s" optional:"" help:"Only articles fetched at or after this time (inclusive): a duration before now (24h, 7d, 2w), a date (2026-07-15), or an RFC3339 instant."`
	Until  string   `short:"u" optional:"" help:"Only articles fetched before this time (exclusive; same forms as --since)."`
	// Category is a branch id, or -1 for the articles in no branch.
	Category *int64 `optional:"" help:"Only articles in this category branch (its id, sub-branches included), or -1 for the ones in no category."`
}

// parseWindow resolves a since/until pair into the half-open [since, until)
// unix-second window, over the shared parseTimeBound grammar. The clock is
// fetched_at (ingest time), not published: it is chron-monotone, so a window
// is a contiguous chron range. Both bounds resolve against ONE now (so a
// relative window can't straddle a clock tick), either may be open (a nil
// bound), and an empty window is refused — the rules the CLI (`drr art`) and
// the MCP tool must answer identically, stated here once. The labels are the
// caller's names for the two bounds (`--since`/`--until` for the flags,
// `since`/`until` for the tool's fields), which is the only thing that ever
// differed between the two.
func parseWindow(sinceStr, untilStr string, now time.Time, sinceLabel, untilLabel string) (since, until *int64, err error) {
	if sinceStr != "" {
		t, err := parseTimeBound(sinceStr, now)
		if err != nil {
			return nil, nil, fmt.Errorf("%s: %w", sinceLabel, err)
		}
		since = &t
	}
	if untilStr != "" {
		t, err := parseTimeBound(untilStr, now)
		if err != nil {
			return nil, nil, fmt.Errorf("%s: %w", untilLabel, err)
		}
		until = &t
	}
	if since != nil && until != nil && *since >= *until {
		return nil, nil, fmt.Errorf("%s %q is not before %s %q: the window is empty", sinceLabel, sinceStr, untilLabel, untilStr)
	}
	return since, until, nil
}

type articlesOutput struct {
	Articles   []articleResult `json:"articles"`
	Total      int             `json:"total"`
	NextCursor *int            `json:"next_cursor,omitzero"`
}

// artQuery is one resolved article listing — the filters `listArticles`
// answers, already parsed by whichever front end asked (CLI flags today, the
// MCP tool layer next). The time window arrives as absolute unix-second
// bounds rather than as the raw strings: both front ends resolve them through
// parseWindow, each with its own labels (--since/--until for the CLI,
// since/until for MCP).
type artQuery struct {
	ids    []int
	tags   []string
	limit  int
	before *int
	// after is an exclusive lower id bound that also bounds the total (D94).
	after *int
	// excludeIDs and excludeTags remove feeds from the selection (D94 §2); the
	// MCP listing sets them, `drr art` leaves them zero.
	excludeIDs  []int
	excludeTags []string
	since       *int64
	until       *int64
	query       string
	// unread and saved keep only unread / saved rows (the MCP listing; `drr art`
	// sets neither).
	unread, saved bool
	// category keeps only the articles in that branch (engine.NoCategory, -1,
	// the ones in none); nil filters nothing (D136).
	category *int64
	// minTier keeps the articles with tier >= minTier, never an unscored
	// one; 0 filters nothing (D189).
	minTier int
}

func (o *ArtCmd) Run() error {
	since, until, err := parseWindow(o.Since, o.Until, time.Now(), "--since", "--until")
	if err != nil {
		return err
	}
	return withDB(false, func(ctx context.Context, db *DB) error {
		out, err := listArticles(ctx, db, artQuery{
			ids:    o.ID,
			tags:   o.Tag,
			limit:  o.Limit,
			before: o.Before,
			since:  since,
			until:  until,
			query:  o.Query,

			category: o.Category,
		})
		if err != nil {
			return err
		}
		return printJSON(out)
	})
}

// articleResult is one listed article: its full record plus its id ("x").
type articleResult struct {
	engine.ArticleData
	Idx int `json:"x"`
	// Read and Saved are the row's flags for the MCP listing; json:"-" keeps
	// `drr art`'s output unchanged.
	Read, Saved bool `json:"-"`
	// Tier is the row's relevance tier, nil unscored; the MCP listing's.
	Tier *int `json:"-"`
}

// listArticles is the whole `drr art` collection body, factored out so other
// consumers (the MCP tool layer) wrap it instead of forking it. The caller owns
// the DB scope. The title query is folded through the shared search contract
// (engine.Fold, mirrored by the frontend), so it matches accent- and
// case-insensitively; a query that folds to nothing — all punctuation — is
// rejected rather than silently matching everything (the empty string is a
// substring of every title). The listing itself is the engine's
// (DB.queryArticles): newest first, Total counted over the whole window,
// next_cursor per the rule its doc states.
func listArticles(ctx context.Context, db *DB, q artQuery) (*articlesOutput, error) {
	var needle string
	if q.query != "" {
		if needle = engine.Fold(q.query); needle == "" {
			return nil, fmt.Errorf("query %q holds no letters or numbers: there is nothing to search for", q.query)
		}
	}
	return db.queryArticles(ctx, q, needle)
}
