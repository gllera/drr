package main

import (
	"context"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"
)

// feedFilter restricts a fetch cycle to a subset of feeds by tag and/or feed
// id, with both include and exclude logic. It is embedded in FetchCmd (backs
// `drr fetch`) and ServeCmd (backs `drr serve --interval`) so the same
// DRR_FETCH_* env reaches the persistent loop. All four are sep:"," slices, so
// each accepts comma-separated values AND repeats (`--tag a,b` ≡ `--tag a
// --tag b`), and kong splits env values on the same separator. Tag selectors
// match hierarchically (see matchTag). Empty = no restriction (fetch every
// feed), the historical default. Its two halves are separate structs because
// the exclusions also bind every on-demand fetch of the process (D13), and
// `drr mcp` takes them alone.
type feedFilter struct {
	includeFilter
	excludeFilter
}

// includeFilter is the loop's selection: only these tags and ids.
type includeFilter struct {
	Tag  []string `short:"g" sep:"," env:"DRR_FETCH_TAG" help:"Only fetch feeds whose tag is (or is under) one of these; comma-separated or repeated. Hierarchical: 'news' also matches 'news/tech'."`
	Feed []int    `short:"i" sep:"," env:"DRR_FETCH_FEED" help:"Only fetch these feed ids; comma-separated or repeated."`
}

// excludeFilter names the feeds this process never fetches (D13): FetchCmd,
// ServeCmd and McpCmd store theirs in fetchExclusions before anything runs, and
// every fetch path of the process — the loop, `drr fetch`, the reader's
// fetch-all and per-feed fetch, MCP drr_fetch — skips them. It is the second
// layer of the spec §6 guard that keeps a feed one box must fetch away from
// every other box's fetches.
type excludeFilter struct {
	ExcludeTag  []string `sep:"," env:"DRR_FETCH_EXCLUDE_TAG" help:"Skip feeds whose tag is (or is under) one of these; comma-separated or repeated. Hierarchical, like --tag. Binds every fetch this process runs."`
	ExcludeFeed []int    `sep:"," env:"DRR_FETCH_EXCLUDE_FEED" help:"Skip these feed ids; comma-separated or repeated. Binds every fetch this process runs."`
}

// excludes reports whether the filter names ch, by id or by (hierarchical)
// tag.
func (f excludeFilter) excludes(ch *Feed) bool {
	return feedMatchesTag(ch.Tag, f.ExcludeTag) || slices.Contains(f.ExcludeFeed, ch.id)
}

// fetchExclusions is the process's excludeFilter (D13), set by the command
// that runs the process before anything fetches; selectFeeds applies it on
// every path.
var fetchExclusions excludeFilter

// errExcluded is D45's answer to a fetch that names an excluded feed: a plain
// error (SSE in-band, an MCP tool error, CLI exit 1). A fetch-all skips the
// feed silently instead.
func errExcluded(id int) error {
	return fmt.Errorf("feed %d is excluded from fetching in this process (DRR_FETCH_EXCLUDE_FEED/_TAG)", id)
}

// matchTag reports whether a feed's tag satisfies a hierarchical tag selector:
// an exact match, or the tag sitting under the selector's subtree. The trailing
// "/" guards against false prefixes, so selector "news" matches "news" and
// "news/tech" but not the sibling "news2".
func matchTag(feedTag, sel string) bool {
	return feedTag == sel || strings.HasPrefix(feedTag, sel+"/")
}

// apply selects feeds from all per the include/exclude filter. The candidate
// set is the union of feeds matching any include tag (prefix) or include feed
// id — or every feed when no include selector is given — with any feed matching
// an exclude tag (prefix) or exclude feed id then removed. Selected feeds are
// returned sorted by id (deterministic). It never errors: a selector matching
// no feed in the store, and an empty result, are reported as human-readable
// warnings for the caller to log (typo detection without aborting a shared
// per-box config). Match tracking scans the whole store per selector,
// independent of the include/exclude interplay, so the warning means "this
// selector names nothing that exists", not "this selector changed the result".
func (f feedFilter) apply(all map[int]*Feed) (selected []*Feed, warnings []string) {
	hasInclude := len(f.Tag) > 0 || len(f.Feed) > 0

	ids := slices.Sorted(maps.Keys(all))

	for _, id := range ids {
		ch := all[id]
		if !hasInclude || feedMatchesTag(ch.Tag, f.Tag) || slices.Contains(f.Feed, id) {
			if !f.excludes(ch) {
				selected = append(selected, ch)
			}
		}
	}

	tagExists := func(sel string) bool {
		for _, id := range ids {
			if matchTag(all[id].Tag, sel) {
				return true
			}
		}
		return false
	}
	// One warning rule per selector, over two tables rather than four loops, so
	// a fifth selector is a row and the wording cannot drift between the
	// include and exclude halves of the same axis.
	for _, sel := range []struct {
		flag string
		tags []string
	}{{"--tag", f.Tag}, {"--exclude-tag", f.ExcludeTag}} {
		for _, t := range sel.tags {
			if !tagExists(t) {
				warnings = append(warnings, fmt.Sprintf("%s %q matched no feeds", sel.flag, t))
			}
		}
	}
	for _, sel := range []struct {
		flag string
		ids  []int
	}{{"--feed", f.Feed}, {"--exclude-feed", f.ExcludeFeed}} {
		for _, id := range sel.ids {
			if _, ok := all[id]; !ok {
				warnings = append(warnings, fmt.Sprintf("%s %d matched no feeds", sel.flag, id))
			}
		}
	}
	if len(selected) == 0 {
		warnings = append(warnings, "feed filter selected no feeds this cycle (maintenance still runs)")
	}
	return selected, warnings
}

func feedMatchesTag(feedTag string, sels []string) bool {
	for _, sel := range sels {
		if matchTag(feedTag, sel) {
			return true
		}
	}
	return false
}

// selectFeeds resolves the feeds a cycle should fetch. The GUI/MCP on-demand
// path (o.only) resolves each id from the feed map, erroring on an unknown one
// (fs.ErrNotExist, the text FeedByID gives), and returns the named feeds
// sorted by id, each once; otherwise the include/exclude filter runs over
// every feed, logging (never erroring on) any no-match selector or an empty
// result. On every path the process's exclusions (fetchExclusions, D13) apply
// last: an excluded feed is skipped, and one the caller named by id is an
// error (D45) — o.only, or the --feed include of a one-shot `drr fetch`. An
// --interval loop skips it and warns instead, every cycle, so a contradictory
// config costs that feed, not every cycle (D73). now is the cycle's clock: the
// due test (filterDue: the backoff and the gap) measures each feed's due time
// against it, and it is stamped as the feed's attempt time with the backoff
// off too.
func (o *FetchCmd) selectFeeds(ctx context.Context, db *DB, now int64) ([]*Feed, error) {
	all, err := db.Feeds(ctx)
	if err != nil {
		return nil, err
	}
	if len(o.only) > 0 {
		ids := slices.Compact(slices.Sorted(slices.Values(o.only)))
		feeds := make([]*Feed, 0, len(ids))
		for _, id := range ids {
			if id < 0 {
				return nil, fmt.Errorf("feed id must be ≥ 0, got %d", id)
			}
			ch, ok := all[id]
			if !ok {
				return nil, fmt.Errorf("feed id %d not found: %w", id, fs.ErrNotExist)
			}
			if fetchExclusions.excludes(ch) {
				return nil, errExcluded(id)
			}
			feeds = append(feeds, ch)
		}
		return feeds, nil
	}
	for _, id := range o.Feed {
		ch, ok := all[id]
		if !ok || !fetchExclusions.excludes(ch) {
			continue
		}
		if o.Interval <= 0 {
			return nil, errExcluded(id)
		}
		slog.Warn(fmt.Sprintf("feed filter: --feed %d is excluded from fetching in this process (DRR_FETCH_EXCLUDE_FEED/_TAG); skipping it", id))
	}
	feeds, warnings := o.apply(all)
	for _, w := range warnings {
		slog.Warn("feed filter: " + w)
	}
	feeds = slices.DeleteFunc(feeds, fetchExclusions.excludes)
	if o.gapActive() {
		var b *backoff
		if o.backoffActive() {
			b = &backoff{
				base:     int64(o.Interval / time.Second),
				maxT:     int64(globals.FetchBackoffMax / time.Second),
				retryMax: int64(globals.FetchRetryMax / time.Second),
			}
		}
		feeds = filterDue(feeds, o.lastAttempt, now, b)
		// Stamp the attempt clock for everything this cycle selected, so the
		// failure backoff and the gap have something to count from next cycle.
		if o.lastAttempt == nil {
			o.lastAttempt = make(map[int]int64, len(feeds))
		}
		for _, ch := range feeds {
			o.lastAttempt[ch.id] = now
		}
	}
	return feeds, nil
}

// gapActive gates a feed's check_minutes gap (D135) to every --interval loop,
// include selectors or not: the gap is the operator's promise to a source
// about how often drr calls it, and a selector in a unit's environment
// (DRR_FETCH_TAG/_FEED) is a standing setting, not a person. Only a one-shot
// run (Interval == 0) and the on-demand path (o.only, which returns before
// this is consulted) ignore it. The backoff kill switch leaves it in force.
func (o *FetchCmd) gapActive() bool {
	return o.Interval > 0
}

// backoffActive gates the dormancy backoff to the unattended full-set loop:
// one-shot runs, the on-demand path and any explicit include selector are a
// human asking for those feeds NOW, so they always poll at full rate. The env
// kill-switch (DRR_FETCH_BACKOFF_MAX=0) disables it without a redeploy. It
// implies gapActive, under which selectFeeds runs it.
func (o *FetchCmd) backoffActive() bool {
	return o.Interval > 0 && len(o.Tag) == 0 && len(o.Feed) == 0 && globals.FetchBackoffMax > 0
}

// targetInterval is a feed's current poll interval: the loop base for an
// active feed, drifting up as time-since-last-new-article/8 once it goes
// quiet (≥40 min quiet at a 5-min base before the first skip), capped at
// maxT. filterDue may lengthen the wait to a feed's check_minutes gap (D135).
// LastNew == 0 (never produced here) stays at the base — a fresh feed
// must not start life backed off.
func targetInterval(ch *Feed, now, base, maxT int64) int64 {
	if ch.LastNew <= 0 || now <= ch.LastNew {
		return base
	}
	t := (now - ch.LastNew) / 8
	if t < base {
		return base
	}
	return min(t, maxT)
}

// retryInterval is a failing feed's retry cadence: the loop base doubled once
// per consecutive failure and capped at maxT (the streak is clamped first so
// the shift can't run away). Never below base — a failing feed must not be
// polled more eagerly than a healthy one.
func retryInterval(streak int, base, maxT int64) int64 {
	t := base << min(streak, 10)
	if t <= 0 || t > maxT { // t <= 0 == shift overflow
		t = maxT
	}
	return max(t, base)
}

// backoff is the dormancy and failure backoff's bounds, in seconds: base the
// loop interval, maxT --fetch-backoff-max (the healthy branch's cap) and
// retryMax --fetch-retry-max (the failing branch's, D106). filterDue takes
// nil when the backoff is off.
type backoff struct{ base, maxT, retryMax int64 }

// filterDue keeps the feeds due for a check this cycle, in their order, by
// one test per feed:
//
//	now - clock >= max(cadence, gap)
//
// The clock and the cadence differ by health, because the two states have
// different evidence available:
//
//   - Healthy (FailStreak == 0): dormancy backoff off LastOK — stamped on every
//     success incl. 304, so it is the real poll clock — at targetInterval. A
//     feed that produces an article snaps back to the base automatically:
//     LastNew moves to ~now, so targetInterval collapses to base on the next
//     cycle.
//   - Failing: LastOK is frozen by definition, so `now - LastOK` is always past
//     due and a dead feed would be retried every single cycle forever (16 dead
//     feeds at a 5-min cadence = ~4,600 doomed requests/day). Count from this
//     process's own lastAttempt clock instead, at retryInterval, an
//     exponential cadence with its own cap, retryMax (--fetch-retry-max,
//     D106), so a mass outage can be bounded at 24 h without lengthening a
//     healthy feed's dormancy interval.
//
// With the backoff off (b nil) the cadence is 0. The gap is the feed's
// check_minutes (D135), read on the same clock, and only ever lengthens the
// wait: a gap of 0 changes nothing, and a feed never checked (LastOK 0) is due
// at once. A feed with neither a cadence nor a gap (the backoff off, no gap)
// is kept whatever its clock says.
//
// Backoff only delays retries — it never hides the outage: ferr/fail_streak
// keep reporting it, and the first success resets the streak so the feed snaps
// straight back to the healthy path.
func filterDue(feeds []*Feed, lastAttempt map[int]int64, now int64, b *backoff) []*Feed {
	out := feeds[:0]
	for _, ch := range feeds {
		gap := int64(ch.CheckMinutes) * 60
		if b == nil && gap <= 0 {
			out = append(out, ch)
			continue
		}
		clock, wait := ch.LastOK, int64(0)
		switch {
		case ch.FailStreak > 0:
			clock = lastAttempt[ch.id]
			if b != nil {
				wait = retryInterval(ch.FailStreak, b.base, b.retryMax)
			}
		case b != nil:
			wait = targetInterval(ch, now, b.base, b.maxT)
		}
		if gap > 0 {
			wait = max(wait, gap)
		}
		if now-clock >= wait {
			out = append(out, ch)
		}
	}
	return out
}
