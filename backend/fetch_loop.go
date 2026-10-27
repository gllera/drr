package main

import (
	"context"
	"drr/aitx"
	"drr/engine"
	"drr/mod"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// runCycleSafe runs one fetch cycle, converting a panic anywhere in it (outside
// the per-feed fan-out, which recovers itself via runFeedFetch) into an error so
// the long-running `drr serve` --interval loop and the SSE fetch goroutine
// survive a bad cycle instead of crashing the whole process. A normal cycle
// error passes through unchanged. A fan-out worker runs its feed's write
// session under it too, and an alert hand-off its delivery (D75): both run on
// goroutines of their own, out of reach of the cycle's recovery. what names
// the work in the error and the log line: "fetch cycle", "feed commit" or
// "alert delivery".
func runCycleSafe(what string, cycle func() error) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("%s panicked: %v", what, r)
			slog.Error(what+" panicked; recovered", "panic", r, "stack", string(debug.Stack()))
		}
	}()
	return cycle()
}

// fetchCycles is the process's one fetch cycle at a time (D104). The
// --interval loop (fetchLoop), the reader's Fetch now and Fetch all and
// drr_fetch (onDemandCycle) hold its one slot for a whole cycle, so the
// cycles of one process never overlap: no feed is fetched twice at once, no
// external command runs beside itself across cycles, and a cycle's end may
// remove the cache files its own records consumed (D90). runFetch takes no
// slot: the tests that run two runFetch at once stand in for two processes,
// which nothing here serialises (applyFetched's guards cover them).
var fetchCycles = &cycleGuard{slot: make(chan struct{}, 1), stop: context.Background()}

// cycleGuard is fetchCycles' type: the slot, and the shutdown context of the
// process's on-demand cycles.
type cycleGuard struct {
	slot chan struct{}
	mu   sync.Mutex
	stop context.Context // never done until a command installs its own (setStop)
}

// setStop installs stop as the shutdown context of the process's on-demand
// cycles: serve and mcp install their signal context before they serve, so
// an on-demand cycle gets the loop's grace once it is done (cycleContext),
// and none starts after. context.Background() uninstalls it (the tests).
func (g *cycleGuard) setStop(stop context.Context) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.stop = stop
}

// stopContext is the installed shutdown context.
func (g *cycleGuard) stopContext() context.Context {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.stop
}

// acquire takes the slot for one cycle and returns what gives it back. When
// another cycle holds it, acquire logs the wait, calls waiting (when non-nil)
// once, and blocks until the slot is free, ctx is done (the caller left
// before its cycle started) or stop is (a shutdown): both are errors, and
// the cycle does not run. A slot taken once stop is done is given back at
// once: no cycle starts in a shutdown.
func (g *cycleGuard) acquire(ctx, stop context.Context, waiting func()) (release func(), err error) {
	select {
	case g.slot <- struct{}{}:
	default:
		slog.Info("fetch cycle waiting for the one running")
		if waiting != nil {
			waiting()
		}
		select {
		case g.slot <- struct{}{}:
		case <-ctx.Done():
			return nil, fmt.Errorf("waiting for the running fetch cycle: %w", context.Cause(ctx))
		case <-stop.Done():
			return nil, errors.New(msgCycleNotStarted)
		}
	}
	if stop.Err() != nil {
		<-g.slot
		return nil, errors.New(msgCycleNotStarted)
	}
	return sync.OnceFunc(func() { <-g.slot }), nil
}

// msgCycleNotStarted is acquire's refusal once shutdown has begun.
const msgCycleNotStarted = "drr is shutting down: the fetch cycle did not start"

// drain returns once no cycle holds the slot. A command calls it after its
// stop context is done, to wait for the cycle in flight (the loop's or an
// on-demand one, bounded by the grace); acquire starts none after that.
func (g *cycleGuard) drain() {
	g.slot <- struct{}{}
	<-g.slot
}

// cycleContext is the context a cycle of the --interval loop, or an on-demand
// cycle, runs under: DETACHED from stop, so a shutdown, or the caller of an
// on-demand cycle going away, does not cancel the cycle in flight — that
// would discard feeds already fetched but not yet committed, on every
// graceful restart — and UNCAPPED in normal operation, so a legitimately long
// cycle (a big consolidation, slow asset transcodes) runs to its commit. The
// shutdownGrace bound arms ONLY once stop is done, so a wedged cycle cannot
// block shutdown forever; a second signal still hard-kills (NotifyContext
// restores default handling after the first). end releases the context.
func cycleContext(stop context.Context) (cycleCtx context.Context, end func()) {
	cycleCtx, cancel := context.WithCancel(context.WithoutCancel(stop))
	// Read the grace HERE, not inside the callback: context.AfterFunc runs its
	// func on its own goroutine at cancellation, and stopGrace() cannot unrun
	// one already started — so reading the package var in there races anything
	// that writes it (the tests, which shrink it and restore it in Cleanup).
	// Sampling it per cycle is also the honest semantics: the bound in force is
	// the one that was configured when the cycle began.
	grace := shutdownGrace
	stopGrace := context.AfterFunc(stop, func() { time.AfterFunc(grace, cancel) })
	return cycleCtx, func() {
		stopGrace()
		cancel()
	}
}

// onDemandCycle runs the one-shot cycle the GUI's fetch button (SSE) and
// drr_fetch trigger: runFetch restricted to only (empty = every feed; an
// unknown id fails the cycle), under runCycleSafe, reporting each finished
// feed to onFeed. It holds the process's cycle slot (fetchCycles), so it
// first waits for a cycle already running, telling waiting; ctx bounds only
// that wait. The cycle itself runs under the loop's detached context
// (cycleContext over the installed stop), so its caller leaving does not cut
// it and a shutdown gives it the grace. It owns a per-call transport and drops
// its idle keep-alive sockets on return rather than letting them linger ~90s
// (IdleConnTimeout), so rapid re-triggers don't pile up orphaned connections.
// It returns the feeds the cycle skipped because they run #ai and the process
// runs no #ai step (no ai-key-file, or an engine a configuration error
// stopped; D140), which drr_fetch and the fetch stream's `done` report, and,
// apart, the #digest feeds it left out because the process is not drr serve
// (D159), which only drr_fetch reports: the stream runs inside serve.
func onDemandCycle(ctx context.Context, only []int, waiting func(), onFeed func(feedProgress)) (skipped fetchSkips, err error) {
	stop := fetchCycles.stopContext()
	release, err := fetchCycles.acquire(ctx, stop, waiting)
	if err != nil {
		return fetchSkips{}, err
	}
	defer release()
	cycleCtx, end := cycleContext(stop)
	defer end()
	client := newFetchClient(globals.Workers)
	defer client.CloseIdleConnections()
	fc := &FetchCmd{only: only} // an on-demand cycle never records (spec §9.3)
	err = runCycleSafe("fetch cycle", func() (err error) {
		skipped, err = fc.runFetch(cycleCtx, client, onFeed)
		return err
	})
	return skipped, err
}

// runFeedFetch runs one feed's fetch and converts a panic in the (third-party,
// attacker-influenced) content pipeline into a recorded feed error, so a single
// feed can never crash the whole fetch process. The fan-out goroutines below —
// and the `drr serve` --interval loop and SSE fetch that drive runFetch — run
// OUTSIDE net/http's per-request panic recovery, so an unrecovered panic there
// would terminate the reader's server and the fetch loop together. A recovered feed
// is marked failed (like any fetch error) and the cycle continues.
func runFeedFetch(ch *Feed, fetch func()) {
	defer func() {
		if r := recover(); r != nil {
			ch.fail(fmt.Sprintf("panic: %v", r))
			slog.Error("feed fetch panicked; recovered", "feed", ch, "panic", r, "stack", string(debug.Stack()))
		}
	}()
	fetch()
}

// perHostConns caps how many feeds of one hostname are fetched at the same
// time. Feed sets cluster hard on a few hosts (16 nitter feeds here, every
// YouTube feed on one host), so an unbounded fan-out opens `--workers`
// simultaneous connections to a single origin at a fixed 5-minute phase —
// exactly the burst shape a datacenter-IP WAF scores as a bot. 2 keeps a
// single-host cluster politely serialized; against a 5-minute interval the
// extra wall-time is irrelevant.
const perHostConns = 2

// hostGate hands out per-hostname concurrency slots for the feed fan-out.
// Scope is the feed-level fetch only: the per-item second pass (#readability,
// #selfhost) targets article hosts and is deliberately left ungated.
//
// This bounds request *initiation*; the transport's MaxConnsPerHost only pools
// the resulting connections, which is why both exist.
type hostGate struct {
	mu    sync.Mutex
	slots map[string]chan struct{}
}

// acquire blocks until a slot for u's host is free and returns its release
// func. A URL that does not parse (or carries no host) is not gated — the
// fetch will fail on its own terms rather than be silently held up here.
func (g *hostGate) acquire(u string) func() {
	p, err := url.Parse(u)
	if err != nil || p.Hostname() == "" {
		return func() {}
	}
	return g.take(p.Hostname(), perHostConns)
}

// acquireFeed gates one feed of the fan-out. A feed with the built-in ingest
// takes its host's slots (acquire). A feed with an external ingest command
// takes ONE slot on "ingest:"+command, plus the secrets grant when it has one
// (D103): such a command may hold a session that two clients at once would
// corrupt (srr-telegram's account mode), and every feed of that command shares
// it whatever its URL's host. Only this process's fan-out is gated; previews
// and the CLI are other processes.
func (g *hostGate) acquireFeed(ch *Feed, recipes map[string]Recipe) func() {
	eff := ch.effective(recipes)
	if strings.HasPrefix(eff.Ingest, "#") {
		return g.acquire(ch.URL)
	}
	key := "ingest:" + eff.Ingest
	if len(eff.Secrets) > 0 {
		key += "\x00" + strings.Join(eff.Secrets, "\x00")
	}
	return g.take(key, 1)
}

// take blocks until one of key's n slots is free and returns its release func.
func (g *hostGate) take(key string, n int) func() {
	g.mu.Lock()
	if g.slots == nil {
		g.slots = map[string]chan struct{}{}
	}
	ch, ok := g.slots[key]
	if !ok {
		ch = make(chan struct{}, n)
		g.slots[key] = ch
	}
	g.mu.Unlock()

	ch <- struct{}{}
	return func() { <-ch }
}

// feedProgress reports one feed's outcome to a runFetch caller (the SSE
// handler, drr_fetch) once the feed's write session has ended: New is the
// articles it stored, Error the fetch's error, the session's ("fetch: …;
// commit: …" when both failed), or why a guard discarded the record
// ("discarded: …"); D75.
type feedProgress struct {
	ID    int    `json:"id"`
	Title string `json:"title"`
	Error string `json:"error,omitempty"`
	New   int    `json:"new"`

	// The outcome's kind, for the summaries (never on the wire): the fetch
	// failed, the commit session failed, the fetched result was discarded.
	fetchFailed, errored, discarded bool
}

// fetchLoop runs the all-feeds fetch cycle, honoring o.Interval. With a
// positive interval it loops until ctx is cancelled, returning nil on clean
// shutdown and logging (not propagating) a failed cycle so a transient error
// never tears the loop down. The cadence is fixed (D89): the next cycle starts
// one interval after the previous one STARTED, or at once when that cycle
// outran the interval, so a cycle's own duration never stretches the period.
// With a non-positive interval it runs a single cycle under ctx and returns
// its result. Either way each cycle holds the process's cycle slot
// (fetchCycles, D104): the loop waits for an on-demand cycle running when
// its next one is due, and returns nil when shutdown comes meanwhile.
// Shared by `drr fetch --interval` and `drr serve --interval`; the supplied
// client is reused across every cycle so its idle-conn pool isn't orphaned per
// cycle.
func (o *FetchCmd) fetchLoop(ctx context.Context, client *http.Client) error {
	if o.Interval <= 0 {
		release, err := fetchCycles.acquire(ctx, ctx, nil)
		if err != nil {
			return err
		}
		defer release()
		return runCycleSafe("fetch cycle", func() error { _, err := o.runFetch(ctx, client, nil); return err })
	}
	for {
		release, err := fetchCycles.acquire(ctx, ctx, nil)
		if err != nil {
			return nil // shutdown while an on-demand cycle ran
		}
		// Taken once the slot is ours and before runFetch reads its own now
		// (D89): the per-feed backoff's `now - LastOK >= base` test (filterDue)
		// has only timer lateness as margin under the fixed cadence; reversed,
		// or taken before a wait for an on-demand cycle, a feed at the base
		// interval would skip every other cycle.
		next := time.Now().Add(o.Interval)
		// The loop stops starting new cycles at once on SIGTERM (the ctx checks
		// here), but the cycle in flight runs on under cycleContext.
		cycleCtx, end := cycleContext(ctx)
		err = runCycleSafe("fetch cycle", func() error { _, err := o.runFetch(cycleCtx, client, nil); return err })
		end()
		release()
		if err != nil {
			slog.Error("fetch iteration failed", "err", err)
		}
		// After an overrun the timer below is already expired, so with a cancelled
		// ctx both cases are ready and select picks at random: without this check a
		// SIGTERM during an overrunning cycle would start another one (D89).
		if ctx.Err() != nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(time.Until(next)):
		}
	}
}

// newFetchClient builds the shared HTTP client for a fetch run.  It is called
// once per Run() invocation so the same client (and its transport's idle-conn
// pool) is reused across --interval cycles, preventing the per-cycle Transport
// leak where readLoop goroutines keep idle sockets/FDs alive until the remote
// server closes them.
//
// It is built on mod.SafeTransport so the dial-time SSRF guard screens the
// feed-fetch path: the #feed fetcher drives this client for BOTH the configured
// feed URL and the auto-discovered <link rel=alternate> target — a URL pulled
// out of fetched HTML, i.e. attacker-influenced — and the guard re-checks every
// redirect hop. It honors DRR_ALLOW_PRIVATE_FETCH (via mod.AllowPrivateFetch),
// so the flag's documented scope actually covers feed fetches. Pooling limits
// are sized to the worker count; SafeTransport's IdleConnTimeout is 90 s.
func newFetchClient(workers int) *http.Client {
	t := mod.SafeTransport()
	t.MaxIdleConnsPerHost = workers
	t.MaxConnsPerHost = workers
	return &http.Client{
		Timeout:   10 * time.Second,
		Transport: t,
	}
}

// fetchResults is a cycle's state shared by its fan-out workers, each of which
// commits its own feed (D75), and its cycle end: the run-scoped objects the
// cycle reports on (asset counters, the progress line), the stamp floor every
// feed session reads and raises, the totals of the "fetch complete" line, and
// the first feed error, which runFetch returns once the cycle end has run.
type fetchResults struct {
	assets   *assetFetcher
	progress *fetchProgress
	// stampFloor is the cycle's monotone fetched_at floor (D1, D75): the
	// snapshot's fetched_at, raised by every feed session to the stamp it
	// committed, so each later session stamps at or above every earlier one
	// and Append rarely has a member to re-encode under the write lock.
	stampFloor atomic.Int64
	// watch is the watch rules as the snapshot read them: each feed's
	// articles are pre-matched against it before the feed's session, which
	// re-matches only a rule changed since (D77). Nil pre-matches nothing.
	watch *engine.Watchlist
	// The fetch outcomes (feeds fetched cleanly, feeds whose fetch failed,
	// feeds whose fetch the cancellation cut, which record nothing and have
	// no session) and the session outcomes (records committed, records a
	// guard discarded, sessions that failed) of the feeds the fan-out
	// started, and the articles their sessions appended.
	fetched, failed, cancelled, committed, discarded, errored, newArticles atomic.Int64
	// alerts tracks the committed sessions' alert deliveries, which run after
	// their workers gave back their slots; runFetch waits for them last.
	alerts sync.WaitGroup
	// skippedAI is the feeds the snapshot left out because they run #ai and
	// the process runs no #ai step (skipAIFeeds, D140), ascending.
	skippedAI []int
	// skippedDigest is the #digest feeds the snapshot left out because the
	// process is not drr serve (skipDigestFeeds, D159), ascending.
	skippedDigest []int
	// started and cpu0 are the cycle's wall clock and the process's reaped
	// child CPU at its start; the "fetch complete" line reports the deltas
	// (D105). The CPU delta is process-wide, asset leader jobs included.
	started time.Time
	cpu0    time.Duration
	// consumedSrc is the cache sources of the records the feed sessions
	// committed and kept, keptSrc those of every other record (a guard
	// discard, a failed session): the cycle end removes the first minus the
	// second (D90, removeCycleSources), never a feed's commit, since another
	// feed of the cycle may still reference the file.
	consumedMu  sync.Mutex
	consumedSrc []string
	keptSrc     []string

	errMu    sync.Mutex
	firstErr error
}

// raiseFloor lifts the stamp floor to stamp, never lowering it: sessions
// commit concurrently, in any order.
func (r *fetchResults) raiseFloor(stamp int64) {
	for {
		cur := r.stampFloor.Load()
		if stamp <= cur || r.stampFloor.CompareAndSwap(cur, stamp) {
			return
		}
	}
}

// consume hands over the cache sources of a committed, kept record (D90).
func (r *fetchResults) consume(paths []string) {
	if len(paths) == 0 {
		return
	}
	r.consumedMu.Lock()
	defer r.consumedMu.Unlock()
	r.consumedSrc = append(r.consumedSrc, paths...)
}

// keep hands over the cache sources of a record no session committed and
// kept (D90): they stay for its retry, out of the cycle end's removal.
func (r *fetchResults) keep(paths []string) {
	if len(paths) == 0 {
		return
	}
	r.consumedMu.Lock()
	defer r.consumedMu.Unlock()
	r.keptSrc = append(r.keptSrc, paths...)
}

// handOff delivers a committed session's alerts on a goroutine runFetch
// waits for (alerts), so the worker that committed holds nothing while the
// hook runs (D75). The hook runs under WithoutCancel: a cycle shutting down
// still delivers the alerts it committed to send. A panic in the hook is
// recovered and logged, like a cycle's, so it cannot end `drr serve`. No
// alerts hand off nothing.
func (r *fetchResults) handOff(ctx context.Context, alerts []notifyAlert) {
	if len(alerts) == 0 {
		return
	}
	r.alerts.Go(func() {
		_ = runCycleSafe("alert delivery", func() error {
			fireNotify(context.WithoutCancel(ctx), alerts)
			return nil
		})
	})
}

// commitErrText is a failed session's error as a feed's report carries it: a
// busy store reads "store busy" (plus any non-busy parts), never the raw
// os.ErrExist text.
func commitErrText(err error) string {
	busy, rest := presentFetchErr(err)
	switch {
	case !busy:
		return rest
	case rest == "":
		return "store busy"
	}
	return "store busy: " + rest
}

// recordErr keeps the cycle's first feed error.
func (r *fetchResults) recordErr(err error) {
	r.errMu.Lock()
	defer r.errMu.Unlock()
	if r.firstErr == nil {
		r.firstErr = err
	}
}

// err is the cycle's first feed error, nil when every feed session succeeded.
func (r *fetchResults) err() error {
	r.errMu.Lock()
	defer r.errMu.Unlock()
	return r.firstErr
}

// fetchSnapshot is everything the fan-out reads from the store, copied inside
// one read scope that ends before any network I/O (spec §2.3): the selected
// feeds (objects the fan-out mutates), the recipes, the store dedup default,
// the seen-pool view of those feeds, the store's fetched_at — the first value
// of the cycle's stamp floor (D1, D75) — and the compiled watch rules the
// feeds' articles are pre-matched against (D77). With the process's usable AI
// engine (engine, read once per cycle) it holds the parsed transforms; without
// one, skippedAI is the #ai feeds left out of feeds (D140).
type fetchSnapshot struct {
	feeds      []*Feed
	recipes    map[string]Recipe
	dedupDays  int
	seen       *seenPool
	fetchedAt  int64
	watch      *engine.Watchlist
	engine     *aitx.Engine
	transforms map[string]*aitx.Transform
	skippedAI  []int
	// skippedDigest is the #digest feeds left out of feeds in a process that
	// is not drr serve (D159).
	skippedDigest []int
	// summary is the cycle's summarizer (D156), never nil: one
	// with nothing to summarize with says why it is off.
	summary *summaryRun
}

// runFetch runs one fetch cycle over every feed, invoking onFeed (if non-nil)
// once per feed as it finishes; onFeed may run from worker goroutines, so
// callers must guard it.
//
// The cycle is three steps (D75):
//
//  1. snapshot — one read scope copies the feed selection and everything the
//     fan-out reads, then ENDS (no read transaction spans network I/O);
//  2. fanOut — one worker per feed, with no store scope open across its
//     network half (the feed GET, the pipeline, #readability fetches, asset
//     uploads); each worker then prepares its feed's members and commits the
//     feed in its own short write session (commitFeed), and once it has given
//     back its slots hands off the feed's notify alert (handOff);
//  3. closeCycle — after the last commit, one write session stamps
//     fetched_at, evicts the seen pool (its age pass once per UTC day, D77),
//     expires and requests the asset sweep, which runs after its COMMIT;
//     then it removes the cache sources the cycle's committed records
//     consumed (D90); then the FTS5 merge rounds (D78), the ingest-cache
//     sweep, the store-wide leftover sweep (D78; both sweeps once per UTC
//     day, D89), the asset-health summary and the summary line; and it
//     kicks the process's sorter, if it has one (D136).
//
// runFetch returns once the cycle's alerts are out. A feed
// whose session fails costs only that feed's cycle: the others commit, the
// cycle end runs, and runFetch returns the first such error joined with the
// cycle end's own. skippedAI is the feeds the snapshot left out because they
// run #ai and the process runs no #ai step (D140), ascending, for the
// on-demand cycles' reports; nil when the snapshot failed.
func (o *FetchCmd) runFetch(ctx context.Context, client *http.Client, onFeed func(feedProgress)) (skipped fetchSkips, err error) {
	res := &fetchResults{started: time.Now(), cpu0: childCPU()}
	// Deliveries never outlive the cycle, even one whose end panics: the wait
	// below is the normal path, this one the panic's (a no-op after it).
	defer res.alerts.Wait()
	// The progress line spans the fan-out and the cycle end. finish() is
	// idempotent, so this one defer covers every error return alongside
	// closeCycle's own pre-summary call; nil when the cycle failed before the
	// fan-out started the line.
	defer func() {
		if res.progress != nil {
			res.progress.finish()
		}
	}()
	// The persisted day count is shared by every process (D158):
	// this cycle starts from the store's and leaves its tokens in it.
	syncSummaryUsage(context.WithoutCancel(ctx), procSummary)
	defer func() { syncSummaryUsage(context.WithoutCancel(ctx), procSummary) }()
	now := time.Now().UTC().Unix()
	snap, err := o.snapshot(ctx, now)
	if err != nil {
		return fetchSkips{}, err
	}
	res.skippedAI, res.skippedDigest = snap.skippedAI, snap.skippedDigest
	// D1/D75: no feed session stamps below the fetched_at the snapshot saw
	// (fetched_at is non-decreasing), and each raises the floor for the next.
	res.stampFloor.Store(snap.fetchedAt)
	res.watch = snap.watch
	skipped = fetchSkips{AI: res.skippedAI, Digest: res.skippedDigest}
	if err := o.fanOut(ctx, client, now, snap, onFeed, res); err != nil {
		return skipped, err
	}
	res.progress.setSaving()
	closeErr := o.closeCycle(ctx, res)
	// The serving process sorts what the cycle stored (D136): a
	// kick that never waits, so the round runs on the sorter's goroutine
	// and never holds this cycle's slot.
	kickSorter()
	// Alerts still being delivered hold no slot, no lock and not the cycle
	// end; the cycle still returns only once they are out.
	res.alerts.Wait()
	return skipped, errors.Join(res.err(), closeErr)
}

// snapshot is the cycle's read scope: the feed selection (the GUI single-feed
// fetch o.only, the include/exclude filter, or every feed — with the backoff
// clock at now) and copies of everything the fan-out reads. The scope ends
// when this returns; the fan-out then runs over the copied feeds with no store
// scope open. A process with no usable AI engine (no ai-key-file, or one a
// configuration error stopped, D140) drops the #ai feeds from the
// selection before anything else of them is read (skipAIFeeds); one with an
// engine reads the transforms its feeds' #ai steps run (D140). One with a
// summary engine reads them too, for the "summary" transform the cycle's
// summarizer runs; without one, or without that transform, the ticked feeds
// are fetched as any other, and one WARN for the cycle names them
// (D156).
func (o *FetchCmd) snapshot(ctx context.Context, now int64) (*fetchSnapshot, error) {
	var snap *fetchSnapshot
	eng, why := usableAI()
	seng, swhy := usableSummary()
	err := withDBCtx(ctx, false, func(ctx context.Context, db *DB) error {
		feeds, err := o.selectFeeds(ctx, db, now)
		if err != nil {
			return err
		}
		recipes, err := db.Recipes(ctx)
		if err != nil {
			return err
		}
		var transforms map[string]*aitx.Transform
		var skipped, skippedDigest []int
		if eng == nil {
			feeds, skipped = skipAIFeeds(feeds, recipes, why)
		}
		// Only drr serve makes digest editions (D159).
		if !procDigestServe {
			feeds, skippedDigest = skipDigestFeeds(feeds, recipes)
		}
		if eng != nil || seng != nil {
			if transforms, err = loadTransforms(ctx, db); err != nil {
				return err
			}
		}
		summary := newSummaryRun(seng, swhy, transforms)
		// A fetch's items have a feed id and a GUID hash, so its summaries
		// go through the process's cache (D157, the summary
		// cache); a preview's never do.
		summary.cache = procSummaryCache
		if !procSummaryCfg.SummaryBatch { // batch mode queues instead (D158)
			summary.warnOff(feeds)
		}
		ids := make([]int, len(feeds))
		for i, ch := range feeds {
			ids[i] = ch.id
		}
		seen, err := db.seenSnapshot(ctx, ids)
		if err != nil {
			return err
		}
		// The pipes this cycle runs, each warned once per process when it
		// leaves the sanitizer boundary open (D115).
		warnStoredSanitizeGaps(recipes, feeds)
		set, err := db.Settings(ctx)
		if err != nil {
			return err
		}
		watch, err := db.Watchlist(ctx)
		if err != nil {
			return err
		}
		snap = &fetchSnapshot{
			feeds:         feeds,
			recipes:       recipes,
			dedupDays:     set.DedupDays,
			seen:          seen,
			fetchedAt:     set.FetchedAt,
			watch:         watch,
			engine:        eng,
			transforms:    transforms,
			skippedAI:     skipped,
			skippedDigest: skippedDigest,
			summary:       summary,
		}
		return nil
	})
	return snap, err
}

// skipAIFeeds is the rule of a process that runs no #ai step, why says why
// (spec §5.5, D140): a feed whose effective pipe has an #ai
// step, its own or its recipe's, is never fetched there, so none of its fetch
// state moves (no request, no attempt, no failure, no validators, no seen
// rows) and the next process with a working key fetches it as if nothing had
// happened. It returns the other feeds and the skipped ids, ascending, and
// says which it skipped and why once per run (warnAISkip).
func skipAIFeeds(feeds []*Feed, recipes map[string]Recipe, why string) (rest []*Feed, skipped []int) {
	rest = slices.DeleteFunc(feeds, func(ch *Feed) bool {
		if len(mod.AITransforms(ch.effective(recipes).Pipe)) == 0 {
			return false
		}
		skipped = append(skipped, ch.id)
		return true
	})
	if len(skipped) > 0 {
		slices.Sort(skipped)
		warnAISkip(why, skipped)
	}
	return rest, skipped
}

// fanOut runs one worker per snapshot feed, globals.Workers at a time behind
// the per-host gate. A worker fetches its feed with no store scope open — the
// only store writes of that half are content-hash assets/ files — so every
// result (new items, fetch state, seen stamps) lands on the snapshot Feed,
// whose guard record the worker captures first; then it commits the feed in
// its own write session (commitFeed, D75), holding its slots unless it summarized, and only then
// reports the feed to the progress line and onFeed, with what the session
// left: the articles it stored, and as the error the fetch's, the session's
// (both, when both failed), or why a guard discarded the record. A session
// that fails is logged and kept as the cycle's first error; the other workers
// carry on. A fetch the cycle's cancellation cut records nothing, runs no
// session and is not reported (Feed.cut, D102). Between a feed's fetch and its
// session the worker summarizes the new items of a feed with Summarize ticked,
// with both of the feed's slots given back first (D156; D157, the
// worker slot is given back too): its summaries and its session then hold no
// fetch slot, and the process's call slots bound the calls (summary-max-calls).
// Either way the feed's notify alert goes out after the worker has given back
// both slots, tracked by res.alerts: a slow or hung hook must not keep any feed
// from its fetch.
func (o *FetchCmd) fanOut(ctx context.Context, client *http.Client, now int64, snap *fetchSnapshot, onFeed func(feedProgress), res *fetchResults) error {
	st, err := openStore(ctx)
	if err != nil {
		return err
	}
	// Asset uploader for the end-of-pipeline self-hosting step, shared across
	// workers (the process store is concurrent-safe). It reads files an ingest
	// strategy left in the run's cache dir and uploads them under a
	// content-hash key — no outbound HTTP of its own.
	assets := newAssetFetcher(st, globals.MaxAssetSize, globals.AssetProcess)
	assets.peek = strings.Fields(globals.AssetPeek)
	assets.procTimeout = globals.AssetProcessTimeout
	// Run-global asset worker pool + run/shutdown ctx for the singleflight body:
	// the slot is held by the leader job only (see assetFetcher), and the body
	// is decoupled from any single feed's errgroup so one feed's cancellation
	// can't poison a follower feed sharing an asset. ctx here is the fetch ctx
	// (the errgroup parent below), so run shutdown still aborts a long transcode.
	assets.baseCtx = ctx
	assets.sem = make(chan struct{}, max(1, globals.AssetWorkers))
	// Per-worker buffers, built once per command and reused by every cycle it
	// runs (see fetchPools).
	pools := o.workerPools()

	// One asset cache dir shared by every external-ingest feed this run,
	// created once. Each external command runs with this as its working
	// directory and chooses its own file layout inside it. Creation is
	// mandatory: handing a command an empty working dir would run it in drr's
	// own cwd (littering it, and its self-hosted files would never upload), so
	// a dir we can't create is a hard error, not a silent disable. Override
	// the location with --cache-dir/DRR_CACHE_DIR if the default is unwritable.
	// globals.CacheDir is always set (kong ${cacheDir} default + the
	// post-parse floor in main; tests set it in testGlobals), so the shared
	// cache dir needs no fallback resolution here.
	cacheDir := globals.CacheDir
	if err := os.MkdirAll(cacheDir, 0o700); err != nil {
		return fmt.Errorf("create asset cache dir %q: %w", cacheDir, err)
	}
	// Stage asset-process {output} files inside the cache tree (not the OS
	// temp dir): big transcodes can't fill a tmpfs /tmp, and a crash-leaked
	// output is reclaimed by the post-cycle age sweep (closeCycle).
	assets.procDir = filepath.Join(cacheDir, "_processed")
	res.assets = assets

	// Run-scoped deps shared across all workers (all concurrent-safe). The
	// per-worker buf is pulled from its pool inside each worker.
	run := &fetchRun{
		client:       client,
		assets:       assets,
		cacheDir:     cacheDir,
		fetchedAt:    now,
		recipes:      snap.recipes,
		maxAssetSize: int(assets.maxBytes),
		// The dedup pool view + its store-default horizon, read-only during
		// the fan-out; the stamps each feed collects ride its record to its
		// write session.
		seen:      snap.seen,
		dedupDays: snap.dedupDays,
		summary:   snap.summary,
		record:    o.record,
		holds:     o.holds,
	}
	if snap.engine != nil {
		run.ai = &aiRun{engine: snap.engine, transforms: snap.transforms}
	}

	// Live stats on the terminal status line while the cycle runs (feeds
	// done/total, new articles, failures, asset jobs). No-op when stderr
	// isn't a tty (service/cron runs), so logs stay clean. Assigned to res
	// up front so runFetch's deferred finish covers the error returns.
	res.progress = startFetchProgress(len(snap.feeds), assets)

	// Politeness: at most perHostConns feeds of one hostname in flight,
	// whatever --workers allows overall. A feed takes its host slot BEFORE a
	// worker slot, so a run of same-host feeds (an OPML batch, consecutive ids)
	// waits on its host without holding workers the other hosts could use.
	gate := &hostGate{}
	workers := make(chan struct{}, globals.Workers)

	// work is one feed's slot-holding part: fetch, commit, report. It returns
	// the alerts the commit owes, for delivery once its slots are back.
	work := func(ch *Feed) []notifyAlert {
		// Once each: a feed that summarizes gives both slots back early,
		// below. The read buffer is the worker slot's: only the fetch reads
		// into it, and it goes back with the slot.
		release := sync.OnceFunc(gate.acquireFeed(ch, snap.recipes))
		defer release()
		// The capture is the worker's: submitted or not, it is let go here
		// rather than live to the cycle's end (D176).
		defer func() { ch.trace = nil }()
		workers <- struct{}{}
		buf := pools.buf.Get().(*[]byte)
		freeWorker := sync.OnceFunc(func() {
			pools.buf.Put(buf)
			<-workers
		})
		defer freeWorker()
		if ctx.Err() != nil {
			return nil // cancelled before this feed started: it is not fetched
		}
		// The session's guard record, captured BEFORE the fetch mutates the
		// snapshot feed: the URL, fetch state and window fingerprint (D92)
		// the live store should still hold when the result folds back.
		rec := fetchedFeed{feed: ch, priorURL: ch.URL, priorState: ch.FetchState, priorWindow: run.seen.window(ch.id)}

		fctx, cpu := mod.WithCPUMeter(ctx)
		began := time.Now()
		runFeedFetch(ch, func() { ch.Fetch(fctx, run, *buf) })
		logSlowFeed(ch, time.Since(began), cpu.Total())
		if ch.cut {
			// The cancellation cut this fetch (Feed.Fetch, D102): like a
			// feed not started it is neither fetched nor failed, it records
			// nothing, so it runs no session, and it is not reported (spec
			// §3.3). The summary counts it.
			res.cancelled.Add(1)
			return nil
		}
		if ch.FetchError != "" {
			res.failed.Add(1)
		} else {
			res.fetched.Add(1)
		}
		// The new items of a feed with Summarize ticked, past the pipe, the
		// dedup and the uploads, are summarized before the session prepares
		// their members (D156, spec §4.2). The calls touch neither the
		// feed's host nor its ingest command, which has exited, so the gate
		// slot goes back first (D103 holds), and so does the worker slot
		// (D157, the worker slot is given back): a feed that does
		// not summarize never waits on them, though every worker's feed
		// summarizes against an API that hangs. The process's call slots bound
		// the calls instead (summary-max-calls), and the session below needs no
		// fetch slot: the write lock serialises it. The cycle still waits for
		// it (runFetch's fan-out, so the cycle slot of D104 covers it), and its
		// alert still goes out after it. Best effort and never a cut: a
		// cancellation from here on only stops the calls, and the items go to
		// the session as they are.
		if procSummaryCfg.SummaryBatch {
			// Batch mode (D158): no call, with or without an engine or
			// a stored transform. The session queues the articles it appends.
			if ch.Summarize && ch.FetchError == "" {
				for _, it := range ch.newItems {
					it.queueSummary = !summaryShort(it.Content, procSummaryCfg.SummaryMinChars)
				}
			}
		} else if ch.Summarize && ch.FetchError == "" && len(ch.newItems) > 0 && run.summary.ready() {
			release()
			freeWorker()
			run.summary.summarize(ctx, ch, ch.newItems)
		}

		var c feedCommit
		err := runCycleSafe("feed commit", func() (err error) {
			c, err = o.commitFeed(ctx, res, pools, rec)
			return err
		})
		p := feedProgress{ID: ch.id, Title: ch.Title, Error: ch.FetchError, fetchFailed: ch.FetchError != ""}
		switch {
		case err != nil:
			p.errored = true
			slog.Error("feed commit failed; the feed retries next cycle", "feed", ch, "err", err)
			res.errored.Add(1)
			res.recordErr(fmt.Errorf("commit feed %d: %w", ch.id, err))
			if p.Error != "" {
				// Nothing of the failed fetch was saved either: report both.
				p.Error = "fetch: " + p.Error + "; commit: " + commitErrText(err)
			} else {
				p.Error = commitErrText(err)
			}
		case c.discarded != "":
			p.discarded = true
			if p.Error == "" {
				p.Error = "discarded: " + c.discarded
			}
		default:
			p.New = c.appended
			// The session committed and kept the record: hand its capture
			// over (D176). A failed fetch, a cut one, a discarded
			// record and a fetch with no candidate item submit nothing.
			if cp := ch.trace; cp != nil && procTraces != nil && ch.FetchError == "" && cp.hasItems() {
				cp.articles(c.stored)
				procTraces.submit(cp, c.stored)
			}
		}
		res.progress.feedDone(p.Error != "", p.New)
		if onFeed != nil {
			onFeed(p)
		}
		return c.alerts
	}
	var wg sync.WaitGroup
	for _, ch := range snap.feeds {
		wg.Go(func() {
			// Handed off before this worker's wg.Done, so before runFetch
			// waits on res.alerts.
			res.handOff(ctx, work(ch))
		})
	}
	wg.Wait() // per-feed failures ride ch.FetchError and res's first error
	return nil
}

// fetchSkips is the feeds an on-demand cycle left out, by reason: AI, those
// that run #ai in a process with no #ai step (D140), and Digest, the #digest
// feeds of a process that is not drr serve (D159).
type fetchSkips struct{ AI, Digest []int }
