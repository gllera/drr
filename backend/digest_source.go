package main

import (
	"context"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strconv"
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
//	digest:[<tag or feed id>[,<tag or feed id>…]]?lang=<Language>[&at=HH:MM][&transform=<name>]
//
// with the defaults at=07:00 and transform=digest. The window reads the
// feeds tagged with one of the tags and the feeds listed by id, together
// (D161). An item made only of digits is a feed id, any other a tag: no tag
// is all digits (normalizeGroupName refuses one), so the list is never
// ambiguous; an empty list is every feed (D162). at is UTC, always
// (D160): there is no zone parameter, so every edition day is 24 hours
// and the due time never moves with a daylight-saving change. The URL is
// unique per feed, and changing it keeps the feed's seen rows (D92).

const (
	digestScheme       = "digest"
	digestDefaultAt    = "07:00"
	digestDefaultXform = "digest"
	// digestMaxLang is the longest language name.
	digestMaxLang = 32
	// digestMaxFeeds caps the feeds a URL lists by id.
	digestMaxFeeds = 256
	// digestMaxArticles caps a window: more is an error, not a truncation.
	digestMaxArticles = 5000
	// digestFloor is how far back a window reaches whatever its checkpoint says.
	digestFloor = 72 * time.Hour
	// digestFresh is a preview's window, which reads no checkpoint.
	digestFresh = 24 * time.Hour
	// digestSummaryRunes and digestContentRunes cut a story's text.
	digestSummaryRunes = 400
	digestContentRunes = 600
	// digestPrevRunes cuts the previous edition's text in a window's header
	// (D164): a whole edition, at most about 3k tokens. Raised from 6,000
	// (D166): the editions of 2026-10-24/25 ran 6,170 to 6,671
	// characters and the old generator's 8,725, so 6,000 cut their last
	// section, and a replay repeated the story that sat past the cut.
	digestPrevRunes = 12000
	// digestPageSize is how many articles one engine page lists.
	digestPageSize = 500
)

// digestParams is a digest feed's parsed URL.
type digestParams struct {
	Tags            []string
	Feeds           []int // listed by id, beside the tags (D161, D162)
	Lang, Transform string
	Hour, Min       int // at, in UTC
}

// reads reports whether a window of p takes the feed id with tag: one of
// p's tags or feeds, or any feed when p names neither (D162).
func (p digestParams) reads(id int, tag string) bool {
	if len(p.Tags) == 0 && len(p.Feeds) == 0 {
		return true
	}
	return slices.Contains(p.Tags, tag) || slices.Contains(p.Feeds, id)
}

// isDigestURL reports whether raw is shaped like a digest feed's URL.
func isDigestURL(raw string) bool { return strings.HasPrefix(raw, digestScheme+":") }

// parseDigestURL reads and validates a digest feed's URL.
func parseDigestURL(raw string) (digestParams, error) {
	p := digestParams{Transform: digestDefaultXform}
	if !isDigestURL(raw) {
		return p, fmt.Errorf("digest url %q: must start with %q", raw, digestScheme+":")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host != "" || (u.Opaque == "" && u.RawQuery == "") {
		return p, fmt.Errorf("digest url %q: want digest:[<tag or feed id>[,…]]?lang=<Language>", raw)
	}
	if u.Opaque != "" {
		if p.Tags, p.Feeds, err = parseDigestSources(u.Opaque); err != nil {
			return p, err
		}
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
		case "transform":
			if err := aitx.ValidName(v); err != nil {
				return p, fmt.Errorf("digest url: %w", err)
			}
			p.Transform = v
		default:
			return p, fmt.Errorf("digest url: unknown key %q (only lang, at and transform; at is UTC)", key)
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

// parseDigestSources reads the list after "digest:": an item of digits only
// is a feed id, written as itself (no leading zero), none twice, at most
// digestMaxFeeds; any other item is a tag (D162). An id need not name
// a feed now: a window skips one that does not (D161).
func parseDigestSources(list string) (tags []string, feeds []int, err error) {
	for item := range strings.SplitSeq(list, ",") {
		switch {
		case item == "":
			return nil, nil, fmt.Errorf("digest url: %q has an empty item", list)
		case strings.Trim(item, "0123456789") == "":
			id, err := strconv.Atoi(item)
			if err != nil || strconv.Itoa(id) != item {
				return nil, nil, fmt.Errorf("digest url: %q is not a feed id (no leading zero)", item)
			}
			if slices.Contains(feeds, id) {
				return nil, nil, fmt.Errorf("digest url: feed %d is listed twice", id)
			}
			if len(feeds) == digestMaxFeeds {
				return nil, nil, fmt.Errorf("digest url: more than %d feed ids, over %d", digestMaxFeeds, digestMaxFeeds)
			}
			feeds = append(feeds, id)
		default:
			if err := validateTag(item); err != nil {
				return nil, nil, fmt.Errorf("digest url: %w", err)
			}
			tags = append(tags, item)
		}
	}
	return tags, feeds, nil
}

// digestDue is the edition now belongs to: day is the UTC date of the latest
// at-instant at or before now, due that instant (in UTC, D160).
func digestDue(p digestParams, now time.Time) (day string, due time.Time) {
	y, m, d := now.UTC().Date()
	due = time.Date(y, m, d, p.Hour, p.Min, 0, 0, time.UTC)
	if due.After(now) {
		due = due.AddDate(0, 0, -1)
	}
	return due.Format(time.DateOnly), due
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
	return db.Tx().Checkpoint(ctx, digestCheckpointName(feedID))
}

// digestPublished reports whether the edition due at due is out by the
// feed's checkpoint cp: its at is at or after due.
func digestPublished(cp engine.Checkpoint, due time.Time) bool { return cp.At >= due.Unix() }

// digestSource is one article of a window, as the model is shown it, and
// its fetched_at, which bounds the window's period (D164) and is
// not sent per article.
type digestSource struct {
	ID                      int64
	Feed, Title, Link, Text string
	FetchedAt               int64
	// Tier is the article's tier name, "" unscored (D189).
	Tier string
}

// digestWindow is what an edition covers. After is the span's lower id
// bound (-1 for a preview's), Upto the window's last id, Since the fetched_at
// floor; Sources are oldest first. From and To are the period the header
// names, From never after the oldest listed article's fetched_at, and Prev
// the previous edition, nil with none (D164), which the caller reads
// in the same session (readDigestPrev).
type digestWindow struct {
	After, Upto, Since int64
	From, To           time.Time
	Prev               *aitx.Previous
	Sources            []digestSource
}

// digestSpan is what a window read covers: the articles with id in
// (After, Upto] fetched at or after Since, and the period From to To its
// header names (D164). Upto nil is the store's LastID, read first: a
// live window, which ends now (To). A replay's Upto is explicit, the last
// id fetched by its due instant (replaySpan, D165).
type digestSpan struct {
	After    int64
	Upto     *int64
	Since    int64
	From, To time.Time
}

// liveSpan is the span of a window read now. With cp, a send's: (C, L] with C
// cp's id and fetched_at within the 72-hour floor, its period from cp's at
// (the previous due instant) floored the same way, to now. With cp nil, a
// preview's: the last 24 hours, whatever the checkpoint says.
func liveSpan(now time.Time, cp *engine.Checkpoint) digestSpan {
	floor := now.Add(-digestFloor)
	s := digestSpan{After: -1, Since: floor.Unix(), From: floor, To: now}
	if cp == nil {
		s.From = now.Add(-digestFresh)
		s.Since = s.From.Unix()
		return s
	}
	s.After = cp.ID
	if at := time.Unix(cp.At, 0); at.After(floor) {
		s.From = at
	}
	return s
}

// replaySpan is the span of the edition due at due, replayed by `drr preview
// --day` (D165): the articles fetched in (due − 24 h, due], as ids
// above the last fetched by due − 24 h (-1 with none) up to the last fetched
// by due (-1 with none: an empty window), within the 72-hour floor before
// due as a send's are; its period due − 24 h to due. As fetched_at is
// non-decreasing in id (D1), the id bounds are the instants'.
func replaySpan(ctx context.Context, db *DB, due time.Time) (digestSpan, error) {
	from := due.Add(-digestFresh)
	upto := int64(-1)
	s := digestSpan{After: -1, Upto: &upto, Since: due.Add(-digestFloor).Unix(), From: from, To: due}
	for _, b := range []struct {
		at  time.Time
		dst *int64
	}{{from, &s.After}, {due, &upto}} {
		id, ok, err := db.Tx().LastIDFetchedBy(ctx, b.at.Unix())
		if err != nil {
			return s, err
		}
		if ok {
			*b.dst = id
		}
	}
	return s, nil
}

// readDigestWindow reads the articles of the feeds tagged with one of p's
// tags or listed in its feeds (D161; an id that is no feed is skipped), or of
// every feed when p names neither (D162), with id in (C, L] and fetched_at
// at or after the floor, oldest first, inside the caller's read session. C is
// s's After (-1: nothing covered yet), L its Upto, the store's last id when
// it has none, and the floor s's Since (liveSpan says what a send's and a
// preview's are, replaySpan a replay's). A fetch reads it only once the feed
// is seeded. Feeds tagged "digest" and every feed whose effective ingest is
// #digest are left out. More than digestMaxArticles is an error. The window's
// From is the earlier of s's From and the oldest listed article's fetched_at
// (D164): a checkpoint set by hand at a cutover stamps its at with the
// time of the call, which may be later than articles its id leaves in the
// window, and the header's period must hold every article it lists.
func readDigestWindow(ctx context.Context, db *DB, p digestParams, s digestSpan) (digestWindow, error) {
	w := digestWindow{After: s.After, Since: s.Since, From: s.From, To: s.To}
	if s.Upto != nil {
		w.Upto = *s.Upto
	} else {
		last, err := db.Tx().LastID(ctx)
		if err != nil {
			return w, err
		}
		w.Upto = last
	}
	last := w.Upto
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
		if f.Tag == "digest" || !p.reads(id, f.Tag) || f.effective(recipes).Ingest == ingest.Digest {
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
				FetchedAt: a.FetchedAt, Tier: tierLabel(a.Tier),
			})
			// Every listed article, not only the lowest id: an imported
			// store's fetched_at may dip.
			if at := time.Unix(a.FetchedAt, 0); at.Before(w.From) {
				w.From = at
			}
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

// tierLabel is a tier's name for the window, "" for an unscored article.
func tierLabel(t *int) string {
	if t == nil {
		return ""
	}
	return engine.TierName(*t)
}

// readDigestPrev is the previous edition a window of the digest feed feedID
// shows over s (D164): the feed's newest article fetched within the
// 72 hours before s's end, To, and, for a span with an explicit Upto (a
// replay's, D165), at or before To; nil with none, or when its text
// is empty. It runs inside the caller's read session, the window's.
func readDigestPrev(ctx context.Context, db *DB, feedID int, s digestSpan) (*aitx.Previous, error) {
	since := s.To.Add(-digestFloor).Unix()
	q := engine.ArticleQuery{FeedIDs: []int{feedID}, Limit: 1, Since: &since}
	if s.Upto != nil {
		until := s.To.Unix() + 1 // Until is exclusive
		q.Until = &until
	}
	page, err := db.Tx().ListArticles(ctx, q)
	if err != nil || len(page.Articles) == 0 {
		return nil, err
	}
	a := page.Articles[0]
	text := digestPrevText(a.Content)
	if text == "" {
		return nil, nil
	}
	return &aitx.Previous{Title: a.Title, Text: text}, nil
}

// digestPrevText is the previous edition's text for the model (D164):
// its stored HTML as plain text, cut to digestPrevRunes on a word boundary.
// It is rendered bare (htmlTextBare): the lines drr_get_article's htmlText
// keeps, but a link only as its text and no image, since source URLs and
// image alts tell the model nothing about which stories were told and would
// spend the budget (an old generator's edition links every story by absolute
// URL). A narration step's markup leaves nothing either: no attribute is
// printed, so data-tts and data-tts-t are dropped, and an <audio> with no
// fallback text renders nothing.
func digestPrevText(html string) string {
	text, _ := htmlTextBare(html, articleTextBudget(digestPrevRunes))
	return cutWords(strings.TrimSpace(text), digestPrevRunes)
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

// digestFeedsOnRecipes re-judges, with validateDigestFeed, every feed that a
// recipe write moves onto or off #digest (D159): before and after are the
// recipes without and with the write, and a feed whose URL is in skip (a
// document about to replace it, judged by normalizeFeed) is left out. Only the
// effective ingest of a feed moves with its recipe, so a feed it leaves on the
// same side keeps the verdict it was stored with, and a store a rule predates
// refuses no unrelated recipe edit; moving a feed back repairs it.
func digestFeedsOnRecipes(before, after map[string]Recipe, feeds map[int]*Feed, skip map[string]bool, transforms map[string]string) error {
	refs := pipeRefs{recipes: after, transforms: transforms}
	for _, id := range slices.Sorted(maps.Keys(feeds)) {
		f := feeds[id]
		if skip[f.URL] {
			continue
		}
		now := f.effective(after).Ingest
		if (f.effective(before).Ingest == ingest.Digest) == (now == ingest.Digest) {
			continue
		}
		if err := validateDigestFeed(f, refs); err != nil {
			return fmt.Errorf("feed %d %q would run ingest %q: %w", id, f.Title, now, err)
		}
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
