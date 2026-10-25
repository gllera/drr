package main

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"drr/aitx"
	"drr/mod"
)

// The summaries a fetch writes (D156, spec §4.2). Every new article
// of a feed with Summarize ticked is summarized at fetch time, by the feed's
// worker after its fetch (so after its pipe, the seen-pool dedup and its
// uploads: a duplicate costs no call, and a self-hosted picture is already
// its asset key) and before its write session prepares the members, so the
// calls run outside every transaction and the summary is stored once, with
// the body, as the member's "s" (spec §4.4).
//
// A feed that does not summarize never waits on them (spec §4.2): the worker
// gives back the feed's gate slot (its host's, or its ingest command's, D103)
// before the calls, which touch neither, and the time it keeps its worker
// slot is bounded: no call starts once one summary-timeout has passed since
// the feed's first, nor after summaryBreaker failures in a row that say the
// API is struggling (api, timeout). Those bounds are one feed's; an API that
// hangs instead of failing would still hold a worker slot per summarizing
// feed for a timeout at a time, so the process has a breaker of its own
// (summaryTrip, ruling R16): summaryBreaker such failures in a row across
// every feed and cycle stop every summary call from starting for
// summaryCooldown.
//
// Best effort, unlike #ai (D140): a summarizing feed is fetched by any
// process, with a key or without. No engine, no stored "summary" transform,
// an API error, a timeout, a refusal, a failed check, the model's keep, the
// daily cap, the feed's time running out, a breaker or a panic: the article
// is stored without "s", a counter moves, and the feed's line in the log says
// why. Nothing is retried, and nothing here fails or cuts a fetch: the
// cycle's cancellation stops the calls not yet started, and the articles go
// to their session as they are.

// summaryTransform is the stored transform the summarizer runs; its use must
// be summary (aitx.UseSummary).
const summaryTransform = "summary"

// summaryBreaker is how many api or timeout failures in a row, in the order
// the calls end, stop a feed's summaries for the cycle, and, counted across
// the process, every summary call for summaryCooldown (summaryTrip).
const summaryBreaker = 3

// summaryCooldown is how long the process's breaker, once tripped, keeps
// every summary call from starting (D156, ruling R16).
const summaryCooldown = 10 * time.Minute

// apiSignal is what one call's result says about the API, for the breakers:
// nothing, that it answered, or that it is struggling.
type apiSignal int

const (
	// signalNone: the cycle's cancellation cut the call, or the article
	// failed before any request (too large, the daily cap, a stopped
	// engine).
	signalNone apiSignal = iota
	// signalAnswered: the API answered, whatever the answer.
	signalAnswered
	// signalStruggling: an api or timeout failure.
	signalStruggling
)

// signalOf is what res, a call made under ctx, says about the API.
func signalOf(ctx context.Context, res aitx.Result) apiSignal {
	switch {
	case ctx.Err() != nil:
		return signalNone
	case res.Outcome != aitx.Failed:
		return signalAnswered
	}
	switch res.Reason {
	case "api", "timeout":
		return signalStruggling
	case "too-large", "daily-cap", "config":
		return signalNone
	}
	return signalAnswered
}

// summaryTrip is the process's summary breaker (D156, ruling R16):
// summaryBreaker api or timeout failures in a row, counted across every feed
// and every cycle of the process in the order the calls end, keep every
// summary call from starting for summaryCooldown, and the articles not
// started meanwhile are skipped for "breaker". An answer anywhere resets the
// count. Once the cooldown has passed calls start again and the count starts
// from zero; a call that ends while it stands is not counted (it started
// before the trip). One per process (procSummaryTrip), shared by every
// feed's run, so concurrent-safe.
type summaryTrip struct {
	// now is the summaries' clock: the breaker's, and the feed budget's
	// (summaryRun.summarize). A test sets it.
	now func() time.Time

	mu     sync.Mutex
	streak int
	until  time.Time // no call starts before it
}

func newSummaryTrip() *summaryTrip { return &summaryTrip{now: time.Now} }

// tripped reports that no summary call may start now.
func (b *summaryTrip) tripped() bool {
	now := b.now()
	b.mu.Lock()
	defer b.mu.Unlock()
	return now.Before(b.until)
}

// note counts one call's signal, and trips the breaker on the
// summaryBreaker-th struggling call in a row: a WARN says so once, with the
// time calls resume.
func (b *summaryTrip) note(sig apiSignal) {
	if sig == signalNone {
		return
	}
	now := b.now()
	b.mu.Lock()
	switch {
	case now.Before(b.until):
		b.mu.Unlock()
		return
	case sig == signalAnswered:
		b.streak = 0
		b.mu.Unlock()
		return
	}
	b.streak++
	if b.streak < summaryBreaker {
		b.mu.Unlock()
		return
	}
	b.streak, b.until = 0, now.Add(summaryCooldown)
	until := b.until
	b.mu.Unlock()
	slog.Warn("summaries paused: the Claude API failed or timed out on the last calls in a row",
		"calls", summaryBreaker, "until", until.UTC().Format(time.RFC3339))
}

// summaryCall and summaryText are the summarizer's call and its plain-text
// render, vars only so a test can make them panic (no real input does): a
// panic there must cost one article's summary, or the feed's, never the
// process (D125's rule for a step's panic).
var (
	summaryCall = (*aitx.Engine).Rewrite
	summaryText = htmlText
)

// summaryRun is a fetch cycle's summarizer: the process's summary engine and
// breaker, the stored "summary" transform as the cycle's snapshot read it,
// and the summary-calls, summary-min-chars and summary-timeout settings
// (budget is a feed's time to start calls). A nil transform means nothing to
// summarize with, and off says why. Concurrent-safe: one run serves every
// feed worker.
type summaryRun struct {
	engine          *aitx.Engine
	trip            *summaryTrip
	transform       *aitx.Transform
	off             string
	calls, minChars int
	budget          time.Duration
}

// newSummaryRun builds a run's summarizer from the summary engine (nil, and
// why, when the process cannot summarize: usableSummary) and the transforms
// the run read from the store.
func newSummaryRun(eng *aitx.Engine, why string, transforms map[string]*aitx.Transform) *summaryRun {
	r := &summaryRun{
		trip:  procSummaryTrip,
		calls: max(procSummaryCfg.SummaryCalls, 1), minChars: procSummaryCfg.SummaryMinChars,
		budget: procSummaryCfg.SummaryTimeout,
	}
	t := transforms[summaryTransform]
	switch {
	case eng == nil:
		r.off = why
	case t == nil:
		r.off = fmt.Sprintf("no stored transform %q", summaryTransform)
	case t.Use != aitx.UseSummary:
		r.off = fmt.Sprintf("transform %q has use %q, not %q", summaryTransform, t.Use, aitx.UseSummary)
	default:
		r.engine, r.transform = eng, t
	}
	return r
}

// ready reports that r summarizes: a nil r, or one with nothing to summarize
// with, does not.
func (r *summaryRun) ready() bool { return r != nil && r.transform != nil }

// summaryOffWarned is the reason and feed set the "not summarized" WARN last
// named: a standing condition is said once, and again when the reason or the
// set changes (like warnAISkip), or when it comes back after the summarizer
// worked.
var summaryOffWarned struct {
	sync.Mutex
	key string
}

// warnOff WARNs, naming the ticked feeds among feeds, that they are not
// summarized and why, when r has nothing to summarize with: one line for the
// cycle, and none while the same reason and set stand. A cycle that can
// summarize forgets the last one.
func (r *summaryRun) warnOff(feeds []*Feed) {
	if r.ready() {
		summaryOffWarned.Lock()
		summaryOffWarned.key = ""
		summaryOffWarned.Unlock()
		return
	}
	var ids []int
	for _, f := range feeds {
		if f.Summarize {
			ids = append(ids, f.id)
		}
	}
	if len(ids) == 0 {
		return
	}
	slices.Sort(ids)
	key := r.off + " " + fmt.Sprint(ids)
	summaryOffWarned.Lock()
	said := summaryOffWarned.key == key
	summaryOffWarned.key = key
	summaryOffWarned.Unlock()
	if !said {
		slog.Warn("ticked feeds are not summarized: "+r.off, "feeds", ids)
	}
}

// summaryStats is one feed's summaries in a cycle: the INFO line's counts.
// skipped counts the articles no call was started for, by why: the feed's
// time ran out ("time") or the breaker stopped it ("breaker"). streak is the
// breaker's count, api and timeout failures in a row, not logged.
type summaryStats struct {
	summarized, kept, short, dropped, cancelled int
	failed, skipped                             map[string]int
	streak                                      int
}

// summarize sets the Summary of each of feed's new items it can summarize: at
// most r.calls calls in flight at once, none for an item whose plain text is
// under r.minChars characters, and none once ctx is done, summaryBreaker api
// or timeout failures came in a row (the feed's, or the process's while its
// breaker stands) or the feed's budget has passed since its first call. A
// summary is the card the engine rendered, sanitized like
// article content (mod.Sanitize); a kept or failed call leaves the item's
// Summary empty. It never fails, and a panic in it is logged and costs the
// summaries, not the fetch: the items go to the feed's session either way. A
// nil r, or one with nothing to summarize with, does nothing (warnOff has
// said why).
func (r *summaryRun) summarize(ctx context.Context, feed *Feed, items []*Item) {
	if !r.ready() || len(items) == 0 {
		return
	}
	defer func() {
		if p := recover(); p != nil {
			slog.Error("feed summaries panicked; its articles are stored as they are",
				"feed", feed, "panic", p, "stack", string(debug.Stack()))
		}
	}()
	st := summaryStats{failed: map[string]int{}, skipped: map[string]int{}}
	queue := make([]*Item, 0, len(items))
	for _, it := range items {
		if r.isShort(it.Content) {
			st.short++
		} else {
			queue = append(queue, it)
		}
	}
	var (
		mu      sync.Mutex
		next    int
		stop    string // why take stopped handing out the queue
		start   time.Time
		wg      sync.WaitGroup
		process = func(it *Item) {
			defer func() {
				if p := recover(); p != nil {
					slog.Error("article summary panicked; recovered", "feed", feed, "link", it.Link,
						"panic", p, "stack", string(debug.Stack()))
					mu.Lock()
					st.failed["panic"]++
					mu.Unlock()
				}
			}()
			res := summaryCall(r.engine, ctx, r.transform, it.Title, it.Content)
			var card string
			if res.Outcome == aitx.Rewritten {
				// The sanitizer takes out whatever the template wrote that
				// article content may not hold (spec §4.4).
				card = mod.Sanitize(res.Content)
			}
			mu.Lock()
			defer mu.Unlock()
			r.record(ctx, &st, feed, it, res, card)
		}
	)
	// take hands out the queue in order, and nothing once ctx is done, a
	// breaker has tripped or the budget has run out. The breakers come
	// first: when the API hangs the budget runs out too, and the breaker is
	// the reason worth naming.
	take := func() *Item {
		mu.Lock()
		defer mu.Unlock()
		now := r.trip.now()
		switch {
		case next == len(queue) || stop != "":
			return nil
		case ctx.Err() != nil:
			stop = "cancelled"
			return nil
		case st.streak >= summaryBreaker || r.trip.tripped():
			stop = "breaker"
			return nil
		case !start.IsZero() && r.budget > 0 && !now.Before(start.Add(r.budget)):
			stop = "time"
			return nil
		}
		if start.IsZero() {
			start = now
		}
		next++
		return queue[next-1]
	}
	for range min(r.calls, len(queue)) {
		wg.Go(func() {
			for it := take(); it != nil; it = take() {
				process(it)
			}
		})
	}
	wg.Wait()
	if left := len(queue) - next; left > 0 {
		if stop == "cancelled" {
			st.cancelled += left
		} else {
			st.skipped[stop] += left
		}
	}
	r.log(feed, st)
}

// record applies one call's result to its item and counts it in st; card is
// the sanitized card of a rewritten one. The caller holds the lock on st.
func (r *summaryRun) record(ctx context.Context, st *summaryStats, feed *Feed, it *Item, res aitx.Result, card string) {
	// The breakers count the failures that say the API is struggling; an
	// answer resets them, and a call the cancellation cut, or an article
	// that failed before any request, says nothing. The feed's counts this
	// feed's calls, the process's every feed's (R16).
	sig := signalOf(ctx, res)
	switch sig {
	case signalStruggling:
		st.streak++
	case signalAnswered:
		st.streak = 0
	}
	r.trip.note(sig)
	switch {
	case res.Outcome == aitx.Rewritten:
		// A card the sanitizer emptied is no summary.
		if strings.TrimSpace(card) != "" {
			it.Summary = card
			st.summarized++
			st.dropped += res.Dropped
		} else {
			st.failed["empty"]++
		}
	case res.Outcome == aitx.Kept:
		st.kept++
	case ctx.Err() != nil:
		// The cycle's cancellation cut the call: not the article's failure.
		st.cancelled++
	default:
		st.failed[res.Reason]++
		// The cap is the same for every article after it: the feed's line
		// counts it, and only the other reasons name the article.
		if res.Reason != "daily-cap" {
			slog.Debug("article not summarized", "feed", feed, "link", it.Link, "reason", res.Reason, "err", res.Err)
		}
	}
}

// isShort reports that content has under r.minChars characters of plain text
// (htmlText). The render is bounded at four bytes a character: one the bound
// stops has more text than that, so it is not short.
func (r *summaryRun) isShort(content string) bool {
	if r.minChars <= 0 {
		return false
	}
	text, stopped := summaryText(content, 4*r.minChars)
	return !stopped && utf8.RuneCountInString(text) < r.minChars
}

// log is the feed's one INFO line for the cycle: its articles summarized,
// kept by the model, too short to send, failed (and by reason), skipped (and
// why), left by the cycle's cancellation, and the values the summaries'
// checks dropped.
func (r *summaryRun) log(feed *Feed, st summaryStats) {
	failed, failedBy := countBy(st.failed)
	skipped, skippedBy := countBy(st.skipped)
	attrs := []any{"feed", feed, "summarized", st.summarized, "kept", st.kept, "short", st.short,
		"failed", failed, "dropped", st.dropped}
	if failed > 0 {
		attrs = append(attrs, "failed_by", failedBy)
	}
	if skipped > 0 {
		attrs = append(attrs, "skipped", skipped, "skipped_by", skippedBy)
	}
	if st.cancelled > 0 {
		attrs = append(attrs, "cancelled", st.cancelled)
	}
	slog.Info("feed summaries", attrs...)
}

// countBy is m's total and its "reason:n" pairs, by reason.
func countBy(m map[string]int) (int, string) {
	total, pairs := 0, make([]string, 0, len(m))
	for _, k := range slices.Sorted(maps.Keys(m)) {
		total += m[k]
		pairs = append(pairs, fmt.Sprintf("%s:%d", k, m[k]))
	}
	return total, strings.Join(pairs, ",")
}
