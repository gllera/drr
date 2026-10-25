package main

import (
	"container/list"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"log/slog"
	"maps"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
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
// A feed that does not summarize never waits on them within a cycle (spec
// §4.2): the worker gives back both of the feed's fetch slots before the calls,
// which touch neither, the gate slot (its host's, or its ingest command's,
// D103) and its worker slot (D157, the worker slot is given back),
// and the feed's write session after them needs neither. The next cycle does
// wait on them, as D104 runs one at a time: a reader's Fetch now (event:
// waiting), an MCP drr_fetch or the loop's next tick starts once a running
// cycle's ticked feeds are done, about one summary-timeout at most under an API
// that hangs (the bounds below). The calls are bounded by summary-calls for one
// feed and by summary-max-calls across the process (procSummaryCalls, every
// feed's and preview's), and a feed's summaries, so its commit, take a bounded
// time: no call starts once one summary-timeout has passed since the feed's
// first, nor after summaryBreaker failures in a row that say the API is
// struggling (api, timeout). Those bounds are one feed's; an API that hangs
// instead of failing would still hold the process's call slots for a timeout at
// a time, so the process has a breaker of its own (summaryTrip, D156, the
// process breaker): summaryBreaker such failures in a row across every feed and
// cycle stop every summary call from starting for summaryCooldown.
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
// every summary call from starting (D156, the process breaker).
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

// summaryTrip is the process's summary breaker (D156, the process breaker):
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
func (b *summaryTrip) tripped() bool { return !b.pausedUntil().IsZero() }

// pausedUntil is when summary calls start again while the breaker stands, and
// the zero time when they may start now.
func (b *summaryTrip) pausedUntil() time.Time {
	now := b.now()
	b.mu.Lock()
	defer b.mu.Unlock()
	if now.Before(b.until) {
		return b.until
	}
	return time.Time{}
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

// summaryCacheTTL and summaryCacheMax bound the process's summary cache
// (summaryCache, D157): an entry lives two hours, and past 2,000 the
// oldest goes first.
const (
	summaryCacheTTL = 2 * time.Hour
	summaryCacheMax = 2000
)

// summaryKey names a summary across fetches: the article (its feed's id and
// the item's dedup GUID hash, mod.RawItem.GUID, the identity the seen pool
// dedups on), what the call was sent of it (input: the sha256 of its title and
// content) and the transform that wrote it (spec: its aitx Digest). A
// same-GUID item fetched again with other content, or any item once the
// operator has edited the summary transform, is another key, so a miss and
// a new call (D157, the summary cache).
type summaryKey struct {
	feed        int
	guid        uint32
	input, spec [sha256.Size]byte
}

// summaryKeyOf is it's key under the transform t.
func summaryKeyOf(it *Item, t *aitx.Transform) summaryKey {
	h := sha256.New()
	// The title's length first, so no title and content split the same
	// bytes another way.
	h.Write(binary.BigEndian.AppendUint64(nil, uint64(len(it.Title))))
	h.Write([]byte(it.Title))
	h.Write([]byte(it.Content))
	k := summaryKey{feed: it.Feed.id, guid: it.guid, spec: t.Digest()}
	h.Sum(k.input[:0])
	return k
}

// summaryCache is the process's summaries by summaryKey (D157):
// a record a guard discards (spec §2.4; a peer fetch committed the feed
// first, say) took its paid summaries with it, and the next cycle fetches the
// same articles again; a summary found here, of the same content by the same
// transform, costs no call. Every summary a
// fetch makes is put here, before its record is stored or discarded; entries
// live summaryCacheTTL, at most summaryCacheMax of them, the oldest evicted
// first. In memory only, per process, concurrent-safe. A preview neither
// reads nor fills it: its posts have no feed id or GUID hash.
type summaryCache struct {
	// now is the cache's clock; a test sets it.
	now func() time.Time

	mu    sync.Mutex
	byKey map[summaryKey]*list.Element // of *cachedSummary
	order *list.List                   // oldest first
}

type cachedSummary struct {
	key  summaryKey
	card string
	at   time.Time
}

func newSummaryCache() *summaryCache {
	return &summaryCache{now: time.Now, byKey: map[summaryKey]*list.Element{}, order: list.New()}
}

// get is k's summary, while it is younger than summaryCacheTTL.
func (c *summaryCache) get(k summaryKey) (string, bool) {
	now := c.now()
	c.mu.Lock()
	defer c.mu.Unlock()
	c.expire(now)
	e, ok := c.byKey[k]
	if !ok {
		return "", false
	}
	return e.Value.(*cachedSummary).card, true
}

// put keeps card as k's summary from now, evicting what has expired and,
// past summaryCacheMax entries, the oldest.
func (c *summaryCache) put(k summaryKey, card string) {
	now := c.now()
	c.mu.Lock()
	defer c.mu.Unlock()
	if e, ok := c.byKey[k]; ok {
		c.order.Remove(e)
	}
	c.byKey[k] = c.order.PushBack(&cachedSummary{key: k, card: card, at: now})
	c.expire(now)
	for c.order.Len() > summaryCacheMax {
		c.drop(c.order.Front())
	}
}

// expire drops the entries summaryCacheTTL old at now: the oldest are first.
// The caller holds c.mu.
func (c *summaryCache) expire(now time.Time) {
	for e := c.order.Front(); e != nil; e = c.order.Front() {
		if now.Before(e.Value.(*cachedSummary).at.Add(summaryCacheTTL)) {
			return
		}
		c.drop(e)
	}
}

// drop removes e. The caller holds c.mu.
func (c *summaryCache) drop(e *list.Element) {
	delete(c.byKey, e.Value.(*cachedSummary).key)
	c.order.Remove(e)
}

// len is how many entries c holds.
func (c *summaryCache) len() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.order.Len()
}

// summaryCall and summaryText are the summarizer's call and its plain-text
// render, vars only so a test can make them panic (no real input does): a
// panic there must cost one article's summary, or the feed's, never the
// process (D125's rule for a step's panic).
var (
	summaryCall = (*aitx.Engine).Rewrite
	summaryText = htmlText
)

// summaryRun is a fetch cycle's summarizer: the process's summary engine,
// breaker and call slots (procSummaryCalls), its summary cache (a fetch's
// only; nil in a preview), the stored "summary" transform as the cycle's
// snapshot read it, and the summary-calls, summary-min-chars and
// summary-timeout settings (budget is a feed's time to start calls). A nil
// transform means nothing to summarize with, and off says why.
// Concurrent-safe: one run serves every feed worker.
type summaryRun struct {
	engine          *aitx.Engine
	trip            *summaryTrip
	slots           chan struct{}
	cache           *summaryCache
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
		trip: procSummaryTrip, slots: procSummaryCalls,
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

// summaryOffWarned is the reason the "not summarized" WARN last named: a
// standing condition is said once, and again when the reason changes or when
// it comes back after the summarizer worked. Unlike warnAISkip's, the key
// holds no feed set (D156): the ticked feeds a cycle has due come and go with
// the loop's backoff while the reason stands, and a set in the key said the
// same reason every few cycles.
var summaryOffWarned struct {
	sync.Mutex
	key string
}

// warnOff WARNs, naming the ticked feeds among feeds, that they are not
// summarized and why, when r has nothing to summarize with: one line, and
// none while the same reason stands, whatever ticked feeds later cycles have.
// A cycle with no ticked feed says nothing and keeps the reason; a cycle that
// can summarize forgets it.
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
	summaryOffWarned.Lock()
	said := summaryOffWarned.key == r.off
	summaryOffWarned.key = r.off
	summaryOffWarned.Unlock()
	if !said {
		slog.Warn("ticked feeds are not summarized: "+r.off, "feeds", ids)
	}
}

// summaryStats is one feed's summaries in a cycle: the INFO line's counts.
// cached counts the articles whose summary the process's cache held (no
// call, not in summarized). skipped counts the articles no call was started
// for, by why: the feed's time ran out ("time") or the breaker stopped it
// ("breaker"). streak is the breaker's count, api and timeout failures in a
// row, not logged.
type summaryStats struct {
	summarized, cached, kept, short, dropped, cancelled int
	failed, skipped                                     map[string]int
	streak                                              int
}

// summarize sets the Summary of each of a feed's new items it can summarize:
// from the process's cache when it holds the item's summary (r.cache,
// D157), with no call, else by a call. At most r.calls calls are in
// flight at once for the feed, each holding one of the process's call slots
// (r.slots) while it runs; none is made for an item whose plain text is under
// r.minChars characters, and none once ctx is done, summaryBreaker api or
// timeout failures came in a row (the feed's, or the process's while its
// breaker stands) or the feed's budget has passed since its first call. A
// summary is the card the engine rendered, sanitized like article content
// (mod.Sanitize); a kept or failed call leaves the item's Summary empty. It
// never fails, and a panic in it is logged and costs the summaries, not the
// fetch: the items go to the feed's session either way. A nil r, or one with
// nothing to summarize with, does nothing (warnOff has said why). feed is what
// the log lines name, like feedRewriter's: the *Feed of a fetch, the URL of a
// preview, which reads no stored feed to label them. st is the counts its INFO
// line logged, for a preview to say why it summarized nothing (stoppedBy).
func (r *summaryRun) summarize(ctx context.Context, feed any, items []*Item) (st summaryStats) {
	if !r.ready() || len(items) == 0 {
		return st
	}
	defer func() {
		if p := recover(); p != nil {
			slog.Error("feed summaries panicked; its articles are stored as they are",
				"feed", feed, "panic", p, "stack", string(debug.Stack()))
		}
	}()
	st = summaryStats{failed: map[string]int{}, skipped: map[string]int{}}
	queue := make([]*Item, 0, len(items))
	for _, it := range items {
		switch {
		case r.cached(it):
			st.cached++
		case r.isShort(it.Content):
			st.short++
		default:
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
			card := summaryCard(res)
			mu.Lock()
			defer mu.Unlock()
			r.record(ctx, &st, feed, it, res, card)
		}
	)
	// take hands out the queue in order, and nothing once ctx is done, a
	// breaker has tripped or the budget has run out. The breakers come
	// first: when the API hangs the budget runs out too, and the breaker is
	// the reason worth naming.
	//
	// verdict is the stop reason the checks give now, "" when a call may
	// start; the caller holds mu.
	verdict := func(now time.Time) string {
		switch {
		case ctx.Err() != nil:
			return "cancelled"
		case st.streak >= summaryBreaker || r.trip.tripped():
			return "breaker"
		case !start.IsZero() && r.budget > 0 && !now.Before(start.Add(r.budget)):
			return "time"
		}
		return ""
	}
	take := func() *Item {
		mu.Lock()
		defer mu.Unlock()
		now := r.trip.now()
		if next == len(queue) || stop != "" {
			return nil
		}
		if stop = verdict(now); stop != "" {
			return nil
		}
		if start.IsZero() {
			start = now
		}
		next++
		return queue[next-1]
	}
	// wanted reports that a caller may still start a call, so it is worth a
	// process call slot: a feed whose queue is used up or whose checks say
	// stop (its budget out, a breaker tripped, ctx done) lets its callers exit
	// with no turn on the process semaphore, which other feeds hold. A stop
	// it finds is the feed's, set here as take sets its own: a caller turned
	// away never asks take, so no call starts without a slot even when the
	// checks would pass a moment later (an answer resets the streak, the
	// process's pause ends; D157, a call holds a slot). take
	// makes the checks again once a slot is held.
	wanted := func() bool {
		mu.Lock()
		defer mu.Unlock()
		if next == len(queue) || stop != "" {
			return false
		}
		stop = verdict(r.trip.now())
		return stop == ""
	}
	// Each of the feed's callers takes one of the process's call slots before
	// it asks take for an article, so the checks take makes (the breakers,
	// the budget) see the moment a call really starts, not the start of a
	// wait for a slot other feeds hold. A slot wait the cycle's cancellation
	// ends holds nothing, and take then stops the feed for "cancelled".
	for range min(r.calls, len(queue)) {
		wg.Go(func() {
			for wanted() {
				free := r.slot(ctx)
				it := take()
				if it == nil {
					free()
					return
				}
				process(it)
				free()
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
	return st
}

// slot waits for one of the process's call slots and returns what gives it
// back. Once ctx is done it waits no more and holds nothing: take then
// stops the feed for "cancelled". A run without slots (a test's) is
// unbounded.
func (r *summaryRun) slot(ctx context.Context) (free func()) {
	if r.slots == nil {
		return func() {}
	}
	select {
	case r.slots <- struct{}{}:
		return func() { <-r.slots }
	case <-ctx.Done():
		return func() {}
	}
}

// stoppedBy is why a run that summarized nothing, st, was stopped by the
// process rather than by its articles (D156): a configuration error that
// stopped the engine during the run (a 401, 402 or 404 on its first call,
// after which every article fails for "config"; D157, a preview
// says why), the breaker, with the time calls resume while the process's
// stands, or the daily cap. "" when something was summarized, or nothing
// stopped it (every article short, kept by the model or failed its checks).
// A preview shows it as its SummaryOff: without it, a preview after the
// fetch loop tripped the breaker returned no summary and no reason.
func (r *summaryRun) stoppedBy(st summaryStats) string {
	switch {
	case st.summarized > 0:
		return ""
	case st.failed["config"] > 0 && r.engine != nil && r.engine.Stopped():
		return aiOffStopped + ": " + r.engine.Status().ConfigError
	case st.skipped["breaker"] > 0:
		why := fmt.Sprintf("paused after %d Claude API failures or timeouts in a row", summaryBreaker)
		if until := r.trip.pausedUntil(); !until.IsZero() {
			why += " until " + until.UTC().Format(time.RFC3339)
		}
		return why
	case st.failed["daily-cap"] > 0:
		return "the daily token cap (summary-daily-tokens) is reached until the next UTC day"
	}
	return ""
}

// record applies one call's result to its item and counts it in st; card is
// the sanitized card of a rewritten one. The caller holds the lock on st.
func (r *summaryRun) record(ctx context.Context, st *summaryStats, feed any, it *Item, res aitx.Result, card string) {
	// The breakers count the failures that say the API is struggling; an
	// answer resets them, and a call the cancellation cut, or an article
	// that failed before any request, says nothing. The feed's counts this
	// feed's calls, the process's every feed's (D156, the process breaker).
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
		// A card with no text (blankText) is no summary. A summary is
		// cached before its record is stored or discarded (D157,
		// the summary cache).
		if card != "" {
			it.Summary = card
			st.summarized++
			st.dropped += res.Dropped
			if r.cache != nil {
				r.cache.put(summaryKeyOf(it, r.transform), card)
			}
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

// cached sets it.Summary from the process's cache when the cache holds one
// for it (D157): a summary its feed paid for in a record a guard
// discarded. Only a fetch's run has a cache.
func (r *summaryRun) cached(it *Item) bool {
	if r.cache == nil {
		return false
	}
	card, ok := r.cache.get(summaryKeyOf(it, r.transform))
	if ok {
		it.Summary = card
	}
	return ok
}

// summaryCard is the card a summary result stores as "s", "" for none: a
// rewritten result's card, sanitized like article content (mod.Sanitize):
// the sanitizer takes out whatever the template wrote that article content
// may not hold (spec §4.4), and a card with no text left is no summary,
// whatever markup wraps the nothing (D157, emptiness on text). The live
// fetch and the batcher (D158) both store it.
func summaryCard(res aitx.Result) string {
	if res.Outcome != aitx.Rewritten {
		return ""
	}
	card := mod.Sanitize(res.Content)
	if blankText(card) {
		return ""
	}
	return card
}

// blankText reports that card has no text a reader would see (D156;
// D157, emptiness on text): its plain text (summaryText, whole: a
// card is one model answer, bounded by its output tokens) holds only white
// space and format characters (the zero-width space and joiners, the byte order
// mark), which TrimSpace keeps. Emptiness is judged on that text, never on the
// HTML: a template's wrapper around a nulled or invisible lead is markup with
// nothing to read.
func blankText(card string) bool {
	text, _ := summaryText(card, 0)
	for _, r := range text {
		if !unicode.IsSpace(r) && !unicode.Is(unicode.Cf, r) {
			return false
		}
	}
	return true
}

// isShort reports that content has under r.minChars characters of plain text
// (htmlText). The render is bounded at four bytes a character: one the bound
// stops has more text than that, so it is not short.
func (r *summaryRun) isShort(content string) bool { return summaryShort(content, r.minChars) }

// summaryShort is isShort without a run: the batch-mode fetch applies the
// same rule when it queues (D158).
func summaryShort(content string, minChars int) bool {
	if minChars <= 0 {
		return false
	}
	text, stopped := summaryText(content, 4*minChars)
	return !stopped && utf8.RuneCountInString(text) < minChars
}

// log is the feed's one INFO line for the cycle: its articles summarized,
// kept by the model, too short to send, failed (and by reason), skipped (and
// why), found in the cache, left by the cycle's cancellation, and the values
// the summaries' checks dropped.
func (r *summaryRun) log(feed any, st summaryStats) {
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
	if st.cached > 0 {
		attrs = append(attrs, "cached", st.cached)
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
