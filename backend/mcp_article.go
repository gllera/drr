package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// This file holds drr_get_article (D93): one article read as plain text or
// stored HTML. Reading never marks the article read; marks are drr_mark_read's.

const (
	// mcpDefaultArticleChars bounds one article's content when max_chars is omitted.
	mcpDefaultArticleChars = 20000
	// mcpMaxArticleChars is the largest max_chars accepted; above it the call is refused.
	mcpMaxArticleChars = 200000
)

// articleTextBudget is htmlText's byte budget for a max_chars cut: a character
// is at most four bytes, so 4·maxChars bytes hold the maxChars characters the
// cut keeps, and the slack covers the list prefix and trailing space a stopped
// render stores but does not show. An ordinary body therefore stops, if at
// all, past maxChars characters, and cuts to the content its whole render
// would. A body built to amplify can stop sooner: a pre run of spaces, tabs
// or carriage returns longer than the slack, which its line end trims. No
// render costs more than the budget, and mcpGetArticle reports any stop as
// truncated.
func articleTextBudget(maxChars int) int { return 4*maxChars + 4096 }

type getArticleIn struct {
	ID       int64  `json:"id" jsonschema:"Article id, as returned by drr_list_articles (its chron_idx). Id 0 is valid."`
	Format   string `json:"format,omitempty" jsonschema:"\"text\" (default) renders the article as plain text: paragraphs, \"- \" list items, links as \"text (url)\" and images as [image: alt]. \"html\" returns the HTML as the feed's pipeline stored it (the default recipe sanitises it)."`
	MaxChars int    `json:"max_chars,omitzero" jsonschema:"Cut the content, and the summary when there is one, each to at most this many characters, never mid-character; truncated reports a cut of either. Default 20000; values above 200000 are refused."`
}

type getArticleOut struct {
	ID        int64  `json:"id" jsonschema:"The article id."`
	FeedID    int    `json:"feed_id" jsonschema:"Id of the feed it came from."`
	FeedTitle string `json:"feed_title,omitempty" jsonschema:"Title of that feed. Absent if the feed has since been removed."`
	Title     string `json:"title,omitempty" jsonschema:"Article title."`
	Link      string `json:"link,omitempty" jsonschema:"Canonical URL of the article."`
	Published int64  `json:"published,omitzero" jsonschema:"Publisher's date, Unix seconds. Absent for a dateless article."`
	FetchedAt int64  `json:"fetched_at" jsonschema:"When drr ingested the article, Unix seconds."`
	Lang      string `json:"lang,omitempty" jsonschema:"ISO 639-1 language code detected at fetch. Absent means unknown."`
	Content   string `json:"content" jsonschema:"The article body in the requested format, cut at max_chars."`
	Truncated bool   `json:"truncated" jsonschema:"True when content or the summary was cut at max_chars (each is cut on its own)."`
	Summary   string `json:"summary,omitempty" jsonschema:"The article's summary card in the requested format, cut at max_chars like content. Absent when the article has no summary."`
	PageError string `json:"page_error,omitempty" jsonschema:"Why drr could not use the article's page, so it holds the feed's own text (HTTP 403, timeout, …). Absent otherwise, and on articles stored before drr recorded it."`
}

func mcpGetArticle(ctx context.Context, _ *mcp.CallToolRequest, in getArticleIn) (*mcp.CallToolResult, getArticleOut, error) {
	switch in.Format {
	case "", "text", "html":
	default:
		return nil, getArticleOut{}, rawToolErr(fmt.Errorf("format must be \"text\" or \"html\", got %q", in.Format))
	}
	maxChars := in.MaxChars
	switch {
	case maxChars < 0:
		return nil, getArticleOut{}, rawToolErr(fmt.Errorf("max_chars must be ≥ 0, got %d", maxChars))
	case maxChars > mcpMaxArticleChars:
		return nil, getArticleOut{}, rawToolErr(fmt.Errorf("max_chars %d is above the %d cap", maxChars, mcpMaxArticleChars))
	case maxChars == 0:
		maxChars = mcpDefaultArticleChars
	}

	var out getArticleOut
	err := withDBCtx(ctx, false, func(ctx context.Context, db *DB) error {
		tx := db.Tx()
		ad, ok, e := tx.Article(ctx, in.ID)
		if e != nil {
			return e
		}
		if !ok {
			// Ids are never reused: a missing id at or below the newest one
			// ever allocated had a row once.
			last, e := tx.LastID(ctx)
			if e != nil {
				return e
			}
			if in.ID >= 0 && in.ID <= last {
				return notFoundErr(fmt.Sprintf("article %d has expired", in.ID))
			}
			return notFoundErr("no article has this id")
		}
		out = getArticleOut{
			ID:        in.ID,
			FeedID:    ad.FeedID,
			Title:     ad.Title,
			Link:      ad.Link,
			Published: ad.Published,
			FetchedAt: ad.FetchedAt,
			Lang:      ad.Lang,
			PageError: ad.PageError,
		}
		if f, e := db.FeedByID(ctx, ad.FeedID); e == nil {
			out.FeedTitle = f.Title
		} else if !errors.Is(e, fs.ErrNotExist) {
			return e
		}
		body, stopped := ad.Content, false
		if in.Format != "html" {
			body, stopped = htmlText(body, articleTextBudget(maxChars))
		}
		out.Content, out.Truncated = truncateRunes(body, maxChars)
		// A render the budget stopped is cut even when it is short.
		out.Truncated = out.Truncated || stopped
		// The summary card (D156) takes the same format and budget; a
		// cut summary also reports truncated.
		if ad.Summary != "" {
			sum, sstopped := ad.Summary, false
			if in.Format != "html" {
				sum, sstopped = htmlText(sum, articleTextBudget(maxChars))
			}
			var cut bool
			out.Summary, cut = truncateRunes(sum, maxChars)
			out.Truncated = out.Truncated || cut || sstopped
		}
		return nil
	})
	if err != nil {
		return nil, getArticleOut{}, err
	}
	return nil, out, nil
}

func addArticleTools(s *mcp.Server) {
	addTool(s, &mcp.Tool{
		Name:        "drr_get_article",
		Description: "Read one article by id, as plain text (default) or the stored HTML, cut at max_chars. Use it after drr_list_articles or a search to read what an article says. Read-only: it never marks the article read (that is drr_mark_read), and it writes nothing. An id whose article has been deleted by retention reports that it has expired.",
		Annotations: readOnlyTool(false),
	}, mcpGetArticle)
}
