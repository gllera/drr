package main

import (
	"context"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"drr/aitx"
	"drr/engine"
	"drr/ingest"
)

// The #digest feed's source side (D159): its URL parameters, its due
// time, the window of articles it reads and its validation. The registry
// matches an ingest name exactly, so "#digest" takes no arguments: they ride
// in the feed's URL,
//
//	digest:<tag>[,<tag>…]?lang=<Language>[&at=HH:MM][&tz=<IANA zone>][&transform=<name>]
//
// with the defaults at=07:00, tz=UTC and transform=digest. The URL is unique
// per feed, and changing it keeps the feed's seen rows (D92).

const (
	digestScheme       = "digest"
	digestDefaultAt    = "07:00"
	digestDefaultXform = "digest"
	// digestMaxLang is the longest language name.
	digestMaxLang = 32
	// digestMaxArticles caps a window: more is an error, not a truncation.
	digestMaxArticles = 5000
	// digestFloor is how far back a window reaches whatever its checkpoint says.
	digestFloor = 72 * time.Hour
	// digestFresh is a preview's window, which reads no checkpoint.
	digestFresh = 24 * time.Hour
	// digestSummaryRunes and digestContentRunes cut a story's text.
	digestSummaryRunes = 400
	digestContentRunes = 600
	// digestPageSize is how many articles one engine page lists.
	digestPageSize = 500
)

// digestParams is a digest feed's parsed URL.
type digestParams struct {
	Tags            []string
	Lang, Transform string
	Hour, Min       int
	Loc             *time.Location
}

// isDigestURL reports whether raw is shaped like a digest feed's URL.
func isDigestURL(raw string) bool { return strings.HasPrefix(raw, digestScheme+":") }

// parseDigestURL reads and validates a digest feed's URL.
func parseDigestURL(raw string) (digestParams, error) {
	p := digestParams{Transform: digestDefaultXform, Loc: time.UTC}
	if !isDigestURL(raw) {
		return p, fmt.Errorf("digest url %q: must start with %q", raw, digestScheme+":")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Opaque == "" || u.Host != "" {
		return p, fmt.Errorf("digest url %q: want digest:<tag>[,<tag>…]?lang=<Language>", raw)
	}
	for _, tag := range strings.Split(u.Opaque, ",") {
		if tag == "" {
			return p, fmt.Errorf("digest url %q: tag list has an empty tag", raw)
		}
		if err := validateTag(tag); err != nil {
			return p, fmt.Errorf("digest url: %w", err)
		}
		p.Tags = append(p.Tags, tag)
	}
	q, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return p, fmt.Errorf("digest url %q: query: %w", raw, err)
	}
	at := digestDefaultAt
	for key, vals := range q {
		if len(vals) != 1 {
			return p, fmt.Errorf("digest url: %s is given %d times", key, len(vals))
		}
		v := vals[0]
		switch key {
		case "lang":
			p.Lang = v
		case "at":
			at = v
		case "tz":
			if v == "" || v == "Local" {
				return p, fmt.Errorf("digest url: tz %q is not an IANA zone name", v)
			}
			if p.Loc, err = time.LoadLocation(v); err != nil {
				return p, fmt.Errorf("digest url: tz %q: %w", v, err)
			}
		case "transform":
			if err := aitx.ValidName(v); err != nil {
				return p, fmt.Errorf("digest url: %w", err)
			}
			p.Transform = v
		default:
			return p, fmt.Errorf("digest url: unknown key %q (only lang, at, tz and transform)", key)
		}
	}
	if n := utf8.RuneCountInString(p.Lang); n < 1 || n > digestMaxLang {
		return p, fmt.Errorf("digest url: lang is required, 1-%d characters", digestMaxLang)
	}
	for _, r := range p.Lang {
		if !unicode.IsLetter(r) && r != ' ' && r != '-' {
			return p, fmt.Errorf("digest url: lang %q: only letters, spaces and hyphens", p.Lang)
		}
	}
	if len(at) != 5 || at[2] != ':' {
		return p, fmt.Errorf("digest url: at %q: want HH:MM", at)
	}
	if _, err := fmt.Sscanf(at, "%02d:%02d", &p.Hour, &p.Min); err != nil || p.Hour > 23 || p.Min > 59 || at != fmt.Sprintf("%02d:%02d", p.Hour, p.Min) {
		return p, fmt.Errorf("digest url: at %q: want HH:MM between 00:00 and 23:59", at)
	}
	return p, nil
}

// digestDue is the edition now belongs to: day is the local date (in the
// feed's zone) of the latest at-instant at or before now, due that instant.
func digestDue(p digestParams, now time.Time) (day string, due time.Time) {
	local := now.In(p.Loc)
	y, m, d := local.Date()
	due = time.Date(y, m, d, p.Hour, p.Min, 0, 0, p.Loc)
	if due.After(now) {
		y, m, d = time.Date(y, m, d-1, 12, 0, 0, 0, p.Loc).Date()
		due = time.Date(y, m, d, p.Hour, p.Min, 0, 0, p.Loc)
	}
	return fmt.Sprintf("%04d-%02d-%02d", y, int(m), d), due
}

// digestCheckpointName is the checkpoint a digest feed moves: its id is the
// upper bound of the window its last edition covered (the store's LastID at
// the send) and its at the due instant of that edition. A new feed's first
// fetch seeds it (seedDigest); set by hand (drr_set_checkpoint), it marks
// published the edition due at or before its at and moves the next window's
// start to its id: the cutover from another generator (D159).
func digestCheckpointName(feedID int) string { return fmt.Sprintf("digest-%d", feedID) }

// digestCheckpoint returns the feed's digest checkpoint, if it has one.
func digestCheckpoint(ctx context.Context, db *DB, feedID int) (engine.Checkpoint, bool, error) {
	cps, err := db.Tx().Checkpoints(ctx)
	if err != nil {
		return engine.Checkpoint{}, false, err
	}
	name := digestCheckpointName(feedID)
	for _, cp := range cps {
		if cp.Name == name {
			return cp, true, nil
		}
	}
	return engine.Checkpoint{}, false, nil
}

// digestPublished reports whether the edition due at due is out by the
// feed's checkpoint cp: its at is at or after due.
func digestPublished(cp engine.Checkpoint, due time.Time) bool { return cp.At >= due.Unix() }

// digestSource is one article of a window, as the model is shown it.
type digestSource struct {
	ID                      int64
	Feed, Title, Link, Text string
}

// digestWindow is what an edition covers. After is the checkpoint's id (-1
// for a preview's), Upto the store's last id read before listing, Since the
// fetched_at floor; Sources are oldest first.
type digestWindow struct {
	After, Upto, Since int64
	Sources            []digestSource
}

// readDigestWindow reads the articles of the feeds tagged with one of p's tags
// with id in (C, L] and fetched_at at or after the floor, oldest first,
// inside the caller's read session. C is the feed's checkpoint cp (its id may
// be -1: nothing covered yet) and L the store's last id; the floor is 72
// hours back. With cp nil, a preview's, the window is the last 24 hours
// instead of (C, L]: a fetch reads it only once the feed is seeded. Feeds
// tagged "digest" and every feed whose effective ingest is #digest are left
// out. More than digestMaxArticles is an error.
func readDigestWindow(ctx context.Context, db *DB, p digestParams, now time.Time, cp *engine.Checkpoint) (digestWindow, error) {
	w := digestWindow{After: -1, Since: now.Add(-digestFloor).Unix()}
	if cp != nil {
		w.After = cp.ID
	} else {
		w.Since = now.Add(-digestFresh).Unix()
	}
	last, err := db.Tx().LastID(ctx)
	if err != nil {
		return w, err
	}
	w.Upto = last
	feeds, err := db.Feeds(ctx)
	if err != nil {
		return w, err
	}
	recipes, err := db.Recipes(ctx)
	if err != nil {
		return w, err
	}
	ids := []int{}
	titles := map[int]string{}
	for id, f := range feeds {
		if f.Tag == "digest" || !slices.Contains(p.Tags, f.Tag) || f.effective(recipes).Ingest == ingest.Digest {
			continue
		}
		ids = append(ids, id)
		titles[id] = f.Title
	}
	if len(ids) == 0 || last <= w.After {
		return w, nil
	}
	var newestFirst []digestSource
	before := last + 1
	for {
		q := engine.ArticleQuery{FeedIDs: ids, Limit: digestPageSize, Since: &w.Since, Before: &before}
		if w.After >= 0 {
			q.After = &w.After
		}
		page, err := db.Tx().ListArticles(ctx, q)
		if err != nil {
			return w, err
		}
		if page.Total > digestMaxArticles {
			return w, fmt.Errorf("digest window holds %d articles, over the %d cap", page.Total, digestMaxArticles)
		}
		for _, a := range page.Articles {
			newestFirst = append(newestFirst, digestSource{
				ID: a.ID, Feed: titles[a.FeedID], Title: a.Title, Link: a.Link, Text: digestText(a.Summary, a.Content),
			})
		}
		if page.NextCursor == nil {
			break
		}
		before = *page.NextCursor
	}
	slices.Reverse(newestFirst)
	w.Sources = newestFirst
	return w, nil
}

// digestText is a story's text for the model: the summary as plain text cut
// to 400 runes, or else the content as plain text cut to 600.
func digestText(summary, content string) string {
	if s, _ := htmlExcerpt(summary, 4*digestSummaryRunes); s != "" {
		return cutWords(s, digestSummaryRunes)
	}
	s, _ := htmlExcerpt(content, 4*digestContentRunes)
	return cutWords(s, digestContentRunes)
}

// cutWords cuts s to at most n runes on a word boundary and appends "…" when
// it cut. A single word longer than n is cut where it stands.
func cutWords(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	cut := r[:n]
	if !unicode.IsSpace(r[n]) {
		if j := lastSpace(cut); j >= 0 {
			cut = cut[:j]
		}
	}
	return strings.TrimRightFunc(string(cut), unicode.IsSpace) + "…"
}

// validateDigestFeed checks a feed on its way to the store: a digest feed
// (its effective ingest is #digest, its own or its recipe's) has a digest URL
// whose transform exists with use digest and does not summarize (the
// summarizer would pay to summarize its edition, D159), and a digest
// URL belongs only to a digest feed.
func validateDigestFeed(ch *Feed, refs pipeRefs) error {
	if ch.effective(refs.recipes).Ingest != ingest.Digest {
		if isDigestURL(ch.URL) {
			return fmt.Errorf("url %q is a digest feed's: its ingest must be %q", ch.URL, ingest.Digest)
		}
		return nil
	}
	if ch.Summarize {
		return fmt.Errorf("digest feed: summarize is not allowed: its articles are the digest's own editions")
	}
	p, err := parseDigestURL(ch.URL)
	if err != nil {
		return err
	}
	spec, ok := refs.transforms[p.Transform]
	if !ok {
		return fmt.Errorf("digest feed: no transform %q (drr transform ls)", p.Transform)
	}
	t, err := aitx.Parse(p.Transform, []byte(spec))
	if err != nil {
		return fmt.Errorf("digest feed: %w", err)
	}
	if t.Use != aitx.UseDigest {
		return fmt.Errorf("digest feed: transform %q has use %q; #digest runs only %s transforms", p.Transform, t.Use, aitx.UseDigest)
	}
	return nil
}

// digestFeedsNaming lists, by id, the digest feeds whose URL names the
// transform, skipping those whose URL is in skip (a document about to replace
// them).
func digestFeedsNaming(feeds map[int]*Feed, recipes map[string]Recipe, name string, skip map[string]bool) []int {
	var ids []int
	for id, f := range feeds {
		if skip[f.URL] || f.effective(recipes).Ingest != ingest.Digest {
			continue
		}
		if p, err := parseDigestURL(f.URL); err == nil && p.Transform == name {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	return ids
}

// digestMismatch is the refusal for a transform set to another use while
// digest feeds name it.
func digestMismatch(name string, use aitx.Use, feeds []int) error {
	return fmt.Errorf("transform %q has use %q, but #digest feeds %s name it", name, use, usedBy(feeds, nil))
}

// lastSpace is the index of the last space in r, -1 with none.
func lastSpace(r []rune) int {
	for i := len(r) - 1; i >= 0; i-- {
		if unicode.IsSpace(r[i]) {
			return i
		}
	}
	return -1
}
