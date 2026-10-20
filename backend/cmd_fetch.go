package main

import (
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"drr/engine"
	"drr/mod"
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
// layer of the spec §7 guard that keeps a feed one box must fetch away from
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

// shutdownGrace bounds how long an in-flight --interval cycle may keep running
// AFTER SIGTERM/SIGINT — and only then. The loop stops starting new cycles at
// once, but letting the current one finish is what keeps a fetched-but-uncommitted
// batch from being thrown away by every graceful restart; the bound only stops
// a cycle that is already wedged from blocking shutdown forever, and a second
// signal still hard-kills. A cycle in NORMAL operation (no shutdown pending)
// runs uncapped — a legitimately long cycle (a big consolidation, slow asset
// transcodes) must not be guillotined mid-commit and rolled back. A var, not a
// const, so tests can shrink it.
var shutdownGrace = 30 * time.Second

type FetchCmd struct {
	Cycle cycleFlags `embed:"" group:"Fetch-cycle flags:"`
	Net   netFlags   `embed:"" group:"Network flags:"`

	Interval time.Duration `help:"Run fetch in a loop with this interval." default:"0" env:"DRR_FETCH_INTERVAL"`

	feedFilter

	// lastAttempt records, per feed id, the cycle time at which this process
	// last selected that feed — the clock the failure backoff below counts
	// from, since a failing feed's LastOK is frozen by definition. In-memory
	// only: it matters solely in the long-running --interval loop (the one path
	// where backoffActive() is true), and a restart deliberately clears it so a
	// human restarting the loop gets one full poll before backoff resumes.
	lastAttempt map[int]int64

	// only restricts the cycle to these feed ids (empty = every feed). Set by
	// the serve SSE handler for the GUI's single-feed fetch; an unknown id
	// fails the cycle. Distinct from the feedFilter above: this is the GUI's
	// exact-id path with a hard-error-on-unknown contract. Not a CLI flag.
	only []int

	// pools holds the fan-out's per-worker resources, built on first use and
	// then reused by every cycle this command runs. See fetchPools.
	pools *fetchPools

	// sweptDay is the UTC day (unix seconds / 86400) whose cycle-end sweeps
	// (ingest cache, store-wide leftovers) have run; 0 means never. In memory
	// and per FetchCmd: the loop's one command sweeps once a day, an on-demand
	// or one-shot command is fresh and sweeps at its first cycle end (D89).
	sweptDay int64
}

// fetchPools is the fan-out's reusable worker state, scoped to the COMMAND
// rather than the cycle: an --interval loop runs thousands of cycles through
// one FetchCmd, and rebuilding these every five minutes re-seeded pools whose
// payloads are expensive to make — a feed buffer is --max-feed-size (5 MB by
// default) per worker, and each mod.Module builds a minifier plus every
// built-in's per-instance state (FET14). The #sanitize policy is not part of
// that cost: it is one process-wide value (mod/sanitize.go).
//
// The pools stay sync.Pools, so an idle loop still returns that memory to the
// runtime at the next GC; what the hoist removes is the guaranteed rebuild.
type fetchPools struct {
	// buf: one feed-read buffer per worker. Pointer-like payload (SA6002): a
	// bare slice header would be boxed into a fresh interface allocation on
	// every Put.
	buf sync.Pool
	// proc: one module processor per worker. Built-in processors hold mutable
	// state (minify reuses internal buffers and is not goroutine-safe), so a
	// single shared *mod.Module across workers is unsafe.
	proc sync.Pool
	// gz: one gzip writer per prepare worker (prepare Resets it onto each
	// member's buffer), so a batch reuses compressor state instead of
	// allocating one per article.
	gz sync.Pool
}

// workerPools returns the command's fan-out pools, building them on first use.
// Cycles are serial within one FetchCmd — the --interval loop, a one-shot run,
// one GUI/MCP request each construct their own — so this needs no locking.
func (o *FetchCmd) workerPools() *fetchPools {
	if o.pools == nil {
		o.pools = &fetchPools{
			buf: sync.Pool{New: func() any {
				buf := make([]byte, globals.MaxFeedSize*(1<<10)+1)
				return &buf
			}},
			proc: sync.Pool{New: func() any { return mod.New() }},
			gz:   sync.Pool{New: func() any { return gzip.NewWriter(nil) }},
		}
	}
	return o.pools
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
// path (o.only) hard-errors on an unknown id, then selects those ids through
// feedFilter.apply (one pass over the feed map, so a repeated id still yields
// its feed once); otherwise the include/exclude filter runs over every feed,
// logging (never erroring on) any no-match selector or an empty result. On
// every path the process's exclusions (fetchExclusions, D13) apply last: an
// excluded feed is skipped, and one the caller named by id is an error (D45) —
// o.only, or the --feed include of a one-shot `drr fetch`. An --interval loop
// skips it and warns instead, every cycle, so a contradictory config costs that
// feed, not every cycle (D73). now is the cycle's clock: the backoff
// filter measures each feed's due time against it and stamps it as the feed's
// attempt time.
func (o *FetchCmd) selectFeeds(ctx context.Context, db *DB, now int64) ([]*Feed, error) {
	if len(o.only) > 0 {
		for _, id := range o.only {
			ch, err := db.FeedByID(ctx, id)
			if err != nil {
				return nil, err
			}
			if fetchExclusions.excludes(ch) {
				return nil, errExcluded(id)
			}
		}
	}
	all, err := db.Feeds(ctx)
	if err != nil {
		return nil, err
	}
	if len(o.only) > 0 {
		feeds, _ := feedFilter{includeFilter: includeFilter{Feed: o.only}}.apply(all)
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
	if o.backoffActive() {
		feeds = filterDue(feeds, o.lastAttempt, now,
			int64(o.Interval/time.Second), int64(globals.FetchBackoffMax/time.Second))
		// Stamp the attempt clock for everything this cycle selected, so the
		// failure backoff has something to count from next cycle.
		if o.lastAttempt == nil {
			o.lastAttempt = make(map[int]int64, len(feeds))
		}
		for _, ch := range feeds {
			o.lastAttempt[ch.id] = now
		}
	}
	return feeds, nil
}

// backoffActive gates the dormancy backoff to the unattended full-set loop:
// one-shot runs (Interval == 0), the GUI single-feed path (o.only, which
// returns before this is consulted), and any explicit include selector are a
// human asking for those feeds NOW, so they always poll at full rate. The
// env kill-switch (DRR_FETCH_BACKOFF_MAX=0) disables it without a redeploy.
func (o *FetchCmd) backoffActive() bool {
	return o.Interval > 0 && globals.FetchBackoffMax > 0 &&
		len(o.Tag) == 0 && len(o.Feed) == 0
}

// targetInterval is a feed's current poll interval: the loop base for an
// active feed, drifting up as time-since-last-new-article/8 once it goes
// quiet (≥40 min quiet at a 5-min base before the first skip), capped at
// maxT. LastNew == 0 (never produced here) stays at the base — a fresh feed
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

// filterDue keeps the feeds whose target interval has elapsed since their last
// poll. The clock differs by health, because the two states have different
// evidence available:
//
//   - Healthy (FailStreak == 0): dormancy backoff off LastOK — stamped on every
//     success incl. 304, so it is the real poll clock. A feed that produces an
//     article snaps back to the base automatically: LastNew moves to ~now, so
//     targetInterval collapses to base on the next cycle.
//   - Failing: LastOK is frozen by definition, so `now - LastOK` is always past
//     due and a dead feed would be retried every single cycle forever (16 dead
//     feeds at a 5-min cadence = ~4,600 doomed requests/day). Count from this
//     process's own lastAttempt clock instead, on an exponential cadence.
//
// Backoff only delays retries — it never hides the outage: ferr/fail_streak
// keep reporting it, and the first success resets the streak so the feed snaps
// straight back to the healthy path.
func filterDue(feeds []*Feed, lastAttempt map[int]int64, now, base, maxT int64) []*Feed {
	out := feeds[:0]
	for _, ch := range feeds {
		var due bool
		if ch.FailStreak > 0 {
			due = now-lastAttempt[ch.id] >= retryInterval(ch.FailStreak, base, maxT)
		} else {
			due = now-ch.LastOK >= targetInterval(ch, now, base, maxT)
		}
		if due {
			out = append(out, ch)
		}
	}
	return out
}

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

// runOnDemandCycle runs the one-shot cycle the GUI's fetch button (SSE) and
// drr_fetch trigger: runFetch restricted to only (empty = every feed; an
// unknown id fails the cycle), under runCycleSafe, reporting each finished
// feed to onFeed. It owns a per-call transport and drops its idle keep-alive
// sockets on return rather than letting them linger ~90s (IdleConnTimeout),
// so rapid re-triggers don't pile up orphaned connections.
func runOnDemandCycle(ctx context.Context, only []int, onFeed func(feedProgress)) error {
	client := newFetchClient(globals.Workers)
	defer client.CloseIdleConnections()
	fc := &FetchCmd{only: only}
	return runCycleSafe("fetch cycle", func() error { return fc.runFetch(ctx, client, onFeed) })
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
	host := p.Hostname()

	g.mu.Lock()
	if g.slots == nil {
		g.slots = map[string]chan struct{}{}
	}
	ch, ok := g.slots[host]
	if !ok {
		ch = make(chan struct{}, perHostConns)
		g.slots[host] = ch
	}
	g.mu.Unlock()

	ch <- struct{}{}
	return func() { <-ch }
}

// fetchedFeed pairs a fan-out feed (the snapshot object its worker mutated)
// with the pre-fetch values its write session guards on: the URL the live
// store should still hold, and the fetch state (whose FailStreak is also the
// notify hook's pre-cycle streak) and window fingerprint (D92) that must not
// have moved underneath. applyFetched records why it discarded the record,
// for the worker's report.
type fetchedFeed struct {
	feed        *Feed
	priorURL    string
	priorState  feedFetchState
	priorWindow windowSum
	discarded   string
}

// untouched reports whether the fetch left the snapshot feed as the record
// captured it: no new items, no seen stamps, no window (D92; a fetch whose
// window is the snapshot's still carries it, seenWindowSame), and the URL and
// fetch state from before the fetch. Feed.Fetch leaves a feed so when a
// cancellation cuts its fetch (a shutdown is not a feed fault), and a session
// would write nothing of it and owe no alert; under a cancelled cycle it is
// what tells a cut fetch from one that finished, whatever error an earlier
// cycle left on the feed.
func (r fetchedFeed) untouched() bool {
	ch := r.feed
	return len(ch.newItems) == 0 && len(ch.seenStamps) == 0 && len(ch.seenWindow) == 0 &&
		ch.URL == r.priorURL && fetchState(ch).equal(r.priorState)
}

// appliedFeed is one fan-out record that survived applyFetched's guards: the
// live feed it folded onto, its new items (already repointed at that feed),
// the seen-pool hashes its write session stamps for it and the window it
// sets (D92; empty keeps the feed's last: a 304, empty or stale response, or
// one whose window is the snapshot's, Feed.seenWindowSame).
type appliedFeed struct {
	feed   *Feed
	items  []*Item
	stamps []uint32
	window []uint32
}

// statFunc stats asset keys inside the write transaction: the sizes of the
// keys present, the keys missing, or an I/O error that aborts the session. It
// is the D3 own-key gate (step-2 design §3.5 step 5): a feed's write session
// passes the engine's StatAssets; nil means "no gate" (tests of the other
// guards).
type statFunc func(keys []string) (sizes map[string]int64, missing []string, err error)

// applyFetched folds the lock-free fan-out's per-feed results onto the live
// feed rows this write session reads (each by id, D75: a feed's own session
// passes its one record), and saves each surviving feed's changed fields. The
// guards are srr's, in srr's order, and every one discards the WHOLE record —
// no items, no seen stamps, no window, no fetch state:
//
//  1. the feed was removed during the fan-out;
//  2. its URL changed during the fan-out (an operator repoint): the results
//     describe a different source;
//  3. another fetch of the same feed advanced its fetch state or moved its
//     window (a GUI single-feed fetch racing the loop): our items were
//     deduped against a superseded window and would re-ingest the winner's
//     articles. The window is compared up to its fingerprint (D92: the
//     count, the sum and the hi16·lo16 product sum of its hashes,
//     windowSum), since a peer that fetched in the same second (LastOK is a
//     unix second) with unmoved validators and only dateless news leaves the
//     fetch state as it found it;
//  4. an asset its own upload step produced (Feed.ownKeys) is gone from
//     assets/ (D3): its articles would reference a missing file. Nothing of
//     the record is kept, so its validators do not advance and the next cycle
//     re-fetches, re-uploads and commits it.
//
// A surviving record adopts the fan-out's fetch state wholesale. Its own
// discovery repoint (the snapshot's URL moved off the pre-fan-out URL) is kept
// only when no other feed holds that URL in this transaction now (D4: a URL an
// earlier commit gave up may be taken, D74, the storage-collapse spec §2.5);
// otherwise the repoint is skipped with a warning, the feed keeps its URL and
// the record still applies. That is what keeps the cycle's sessions from ever
// writing two feeds with one URL, in whatever order they commit.
//
// stat is the D3 gate described at statFunc; the sizes it reports for the
// surviving records' own keys are returned for the session's asset
// accounting, and its I/O error aborts the session (D11), as does any error
// reading a live row other than its absence. Discards are warn-only: each
// discarded record's reason is set on it (fetchedFeed.discarded) for the
// caller's report and summary.
func applyFetched(ctx context.Context, db *DB, fetched []fetchedFeed, stat statFunc) ([]appliedFeed, map[string]int64, error) {
	var applied []appliedFeed
	sizes := map[string]int64{}
	for i := range fetched {
		f := &fetched[i]
		snap := f.feed
		live, err := db.feedForWrite(ctx, snap.id)
		if errors.Is(err, fs.ErrNotExist) {
			slog.Warn("feed removed during the fan-out; discarding its fetch",
				"feed_id", snap.id, "url", snap.URL)
			f.discarded = "the feed was removed during its fetch"
			continue
		}
		if err != nil {
			return nil, nil, err
		}
		if live.URL != f.priorURL {
			slog.Warn("feed URL repointed during the fan-out; discarding its fetch",
				"feed", live, "fetched_url", f.priorURL, "feed_url", live.URL)
			f.discarded = "the feed's URL changed during its fetch"
			continue
		}
		advanced := !fetchState(live).equal(f.priorState)
		if !advanced {
			w, err := db.seenWindowSum(ctx, live.id)
			if err != nil {
				return nil, nil, err
			}
			advanced = w != f.priorWindow
		}
		if advanced {
			slog.Warn("another fetch advanced this feed during the fan-out; discarding this cycle's result",
				"feed", live)
			f.discarded = "another fetch of the feed committed first"
			continue
		}
		if stat != nil && len(snap.ownKeys) > 0 {
			got, missing, err := stat(snap.ownKeys)
			if err != nil {
				return nil, nil, err
			}
			if len(missing) > 0 {
				slog.Warn("an asset this cycle uploaded is gone; discarding the feed's fetch (the next cycle uploads it again)",
					"feed", live, "asset", missing[0], "missing", len(missing))
				f.discarded = "an asset its fetch uploaded is gone"
				continue
			}
			maps.Copy(sizes, got)
		}
		base := live.clone()
		if snap.URL != live.URL {
			owner, taken, err := db.Tx().FeedIDByURL(ctx, snap.URL)
			if err != nil {
				return nil, nil, err
			}
			if taken && owner != live.id {
				slog.Warn("discovered feed URL belongs to another feed; keeping this feed's URL",
					"feed", live, "discovered_url", snap.URL, "owner_id", owner)
			} else {
				live.URL = snap.URL
			}
		}
		fetchState(snap).applyTo(live)
		// A discovery repoint adopted above keeps every seen row, as any URL
		// change does (D92, SaveFeed): the window too when this response is
		// 304, empty or stale and brings none to replace it.
		if err := db.SaveFeed(ctx, base, live); err != nil {
			return nil, nil, err
		}
		for _, it := range snap.newItems {
			it.Feed = live
		}
		window := snap.seenWindow
		if snap.seenWindowSame {
			window = nil // the live window is the snapshot's: guard 3 compared them
		}
		applied = append(applied, appliedFeed{feed: live, items: snap.newItems, stamps: snap.seenStamps, window: window})
	}
	return applied, sizes, nil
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

func (o *FetchCmd) Run() error {
	fetchExclusions = o.excludeFilter
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()

	// Build once per Run so the transport's idle-conn pool is shared across
	// all --interval cycles.  A fresh transport per cycle would orphan
	// readLoop goroutines that keep their sockets/FDs alive until the remote
	// server closes the connection.
	client := newFetchClient(globals.Workers)
	return o.fetchLoop(ctx, client)
}

// fetchLoop runs the all-feeds fetch cycle, honoring o.Interval. With a
// positive interval it loops until ctx is cancelled, returning nil on clean
// shutdown and logging (not propagating) a failed cycle so a transient error
// never tears the loop down. The cadence is fixed (D89): the next cycle starts
// one interval after the previous one STARTED, or at once when that cycle
// outran the interval, so a cycle's own duration never stretches the period.
// With a non-positive interval it runs a single cycle and returns its result.
// Shared by `drr fetch --interval` and `drr serve --interval`; the supplied
// client is reused across every cycle so its idle-conn pool isn't orphaned per
// cycle.
func (o *FetchCmd) fetchLoop(ctx context.Context, client *http.Client) error {
	if o.Interval <= 0 {
		return runCycleSafe("fetch cycle", func() error { return o.runFetch(ctx, client, nil) })
	}
	for {
		// Taken before runFetch reads its own now (D89): the per-feed backoff's
		// `now - LastOK >= base` test (filterDue) has only timer lateness as margin
		// under the fixed cadence; reversed, a feed at the base interval would skip
		// every other cycle.
		next := time.Now().Add(o.Interval)
		// The cycle runs under a DETACHED context: on SIGTERM the loop must stop
		// starting new cycles immediately (the ctx.Done() check below) but must
		// not cancel the cycle already in flight — that discards a batch already
		// fetched but not yet committed, on every graceful restart. In normal
		// operation the cycle is UNCAPPED: a legitimately long cycle (a big
		// consolidation, slow asset transcodes) must run to its commit, not be
		// guillotined at a fixed deadline and rolled back. The shutdownGrace bound
		// arms ONLY once ctx is cancelled (shutdown), so a wedged cycle can't block
		// shutdown forever; a second signal still hard-kills (NotifyContext restores
		// default handling after the first).
		cycleCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
		// Read the grace HERE, not inside the callback: context.AfterFunc runs its
		// func on its own goroutine at cancellation, and stopGrace() cannot unrun
		// one already started — so reading the package var in there races anything
		// that writes it (the tests, which shrink it and restore it in Cleanup).
		// Sampling it per cycle is also the honest semantics: the bound in force is
		// the one that was configured when the cycle began.
		grace := shutdownGrace
		stopGrace := context.AfterFunc(ctx, func() { time.AfterFunc(grace, cancel) })
		err := runCycleSafe("fetch cycle", func() error { return o.runFetch(cycleCtx, client, nil) })
		stopGrace()
		cancel()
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

// sourceRegistry is the process's registry of consumed cache sources (D90).
// The fetch cycles of one process overlap by design (the reader's fetch
// button and drr_fetch beside the --interval loop, a retry beside the cycle
// it retries) and share one cache dir, so a cycle's end cannot remove what
// its committed records consumed: another cycle may still have a feed that
// found the same file and has not uploaded it. Each cycle enters before its
// fan-out and leaves exactly once, handing over its consumed and kept lists;
// the leave that brings the active count to zero removes the window's
// consumed sources minus the kept ones (a source any discarded or failed
// record of the window kept stays for its retry, whoever else consumed it).
// The removal runs under the lock enter takes, so a cycle starting meanwhile
// finds the files already gone and its strategy downloads them again. A
// `drr fetch`, or the stdio `drr mcp`'s drr_fetch, in another process sharing
// the cache dir is not covered: its cycles count in its own registry, and the
// age sweep is the backstop.
type sourceRegistry struct {
	mu       sync.Mutex
	active   int
	consumed map[string]struct{}
	kept     map[string]struct{}
}

// cacheSources is the one registry every cycle of the process enters.
var cacheSources sourceRegistry

// enter counts one more active cycle.
func (g *sourceRegistry) enter() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.active++
}

// leave adds a cycle's consumed and kept sources to the window and counts the
// cycle out. The last cycle of the window removes every consumed source no
// record of the window kept, logs how many went, and starts a new window;
// it returns that count (0 for any other leave).
func (g *sourceRegistry) leave(consumed, kept []string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.consumed == nil {
		g.consumed, g.kept = map[string]struct{}{}, map[string]struct{}{}
	}
	for _, p := range consumed {
		g.consumed[p] = struct{}{}
	}
	for _, p := range kept {
		g.kept[p] = struct{}{}
	}
	g.active--
	if g.active > 0 {
		return 0
	}
	var drain []string
	for p := range g.consumed {
		if _, ok := g.kept[p]; !ok {
			drain = append(drain, p)
		}
	}
	g.consumed, g.kept = nil, nil
	slices.Sort(drain)
	n := removeConsumedSources(drain)
	if n > 0 {
		slog.Info("consumed cache sources removed", "removed", n)
	}
	return n
}

// removeConsumedSources unlinks the given consumed cache sources (D90),
// returning how many it removed. Best-effort: a file already gone (the age
// sweep, an operator) is silent, any other failure warns and the age sweep is
// the backstop.
func removeConsumedSources(paths []string) int {
	removed := 0
	for _, p := range paths {
		err := os.Remove(p)
		switch {
		case err == nil:
			removed++
		case errors.Is(err, fs.ErrNotExist):
		default:
			slog.Warn("remove consumed cache source", "file", p, "err", err)
		}
	}
	return removed
}

// sweepAssetCache deletes ingest-cache files unused for longer than maxAge,
// returning how many were removed. A download is consumed — uploaded to the
// store under its content-hash key — within the cycle that fetched it, and
// the registry removes what committed records consumed (D90), so the age
// sweep is left with what no committed record consumed: a dropped item's
// media, debris from an interrupted run, a declined corrupt asset, the files
// a discarded or failed record kept. Both cache consumers (an external
// ingest's own reuse check, #selfhost's URL cache) refresh a file's mtime
// when they reuse it, so a feed retrying after a failed or discarded cycle
// keeps its files for the window, and a feed warming a big backlog across
// failing cycles keeps them fresh through those reuse touches. maxAge <= 0
// disables. Best-effort: unreadable entries and remove failures are skipped
// (warn), a missing dir is a quiet no-op.
func sweepAssetCache(dir string, maxAge time.Duration) int {
	if maxAge <= 0 {
		return 0
	}
	cutoff := time.Now().Add(-maxAge)
	removed := 0
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return nil
		}
		fi, err := d.Info()
		if err != nil || fi.ModTime().After(cutoff) {
			return nil
		}
		// G122 warns about symlink TOCTOU between WalkDir's stat and this Remove.
		// The tree is drr's own ingest cache, written only by this process; WalkDir
		// does not follow symlinks and the IsRegular guard above already skips any
		// it finds, so a swap would have to be won by something that can already
		// write inside the cache dir. Rewriting the sweep on os.Root would buy
		// nothing against an attacker who is by then inside the trust boundary.
		//nolint:gosec // G122: own cache tree, symlinks already filtered
		if err := os.Remove(p); err != nil {
			slog.Warn("sweep asset cache: remove", "file", p, "err", err)
			return nil
		}
		removed++
		return nil
	})
	return removed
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
	// feeds whose fetch the cancellation cut before it recorded anything,
	// which have no session) and the session outcomes (records committed,
	// records a guard discarded, sessions that failed) of the feeds the
	// fan-out started, and the articles their sessions appended.
	fetched, failed, cancelled, committed, discarded, errored, newArticles atomic.Int64
	// alerts tracks the committed sessions' alert deliveries, which run after
	// their workers gave back their slots; runFetch waits for them last.
	alerts sync.WaitGroup
	// consumedSrc is the cache sources of the records the feed sessions
	// committed and kept, keptSrc those of every other record (a guard
	// discard, a failed session): the cycle hands both to the process's
	// registry when it leaves it (D90), never at a feed's commit, since
	// another feed, of this cycle or another, may still reference the file.
	consumedMu  sync.Mutex
	consumedSrc []string
	keptSrc     []string
	// registered is set once runFetch entered the registry (cacheSources);
	// left makes the leave happen once, at closeCycle or on an early return.
	registered bool
	left       sync.Once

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
// kept (D90): they stay for its retry, out of the window's removal.
func (r *fetchResults) keep(paths []string) {
	if len(paths) == 0 {
		return
	}
	r.consumedMu.Lock()
	defer r.consumedMu.Unlock()
	r.keptSrc = append(r.keptSrc, paths...)
}

// enterCycle registers the cycle with the process's registry of consumed
// cache sources (D90). runFetch calls it first, so before any ingest strategy
// or pipe step of the cycle can find a file in the cache.
func (r *fetchResults) enterCycle() {
	cacheSources.enter()
	r.registered = true
}

// leaveCycle hands the cycle's consumed and kept sources to the registry and
// leaves it, once: from closeCycle, or from runFetch's defer when the cycle
// ended early (an error before the fan-out, a panic). Only a registered cycle
// leaves: closeCycle also runs over results runFetch never registered (the
// tests that drive it directly).
func (r *fetchResults) leaveCycle() {
	if !r.registered {
		return
	}
	r.left.Do(func() {
		r.consumedMu.Lock()
		consumed, kept := r.consumedSrc, r.keptSrc
		r.consumedMu.Unlock()
		cacheSources.leave(consumed, kept)
	})
}

// handOff delivers d behind every earlier notify turn on a goroutine runFetch
// waits for (alerts), so the caller holds nothing while an earlier hook runs:
// a committed session's alerts, or a failed session's bare turn (no alerts),
// which only passes the turn on in its place (D12, D75). A panic in the hook
// is recovered and logged, like a cycle's, so it cannot end `drr serve`;
// deliver's deferred done still passes the turn on. A nil d hands off nothing.
func (r *fetchResults) handOff(ctx context.Context, d *alertDelivery) {
	if d == nil {
		return
	}
	r.alerts.Go(func() {
		_ = runCycleSafe("alert delivery", func() error {
			d.deliver(ctx)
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
// feeds' articles are pre-matched against (D77).
type fetchSnapshot struct {
	feeds     []*Feed
	recipes   map[string]Recipe
	dedupDays int
	seen      *seenPool
	fetchedAt int64
	watch     *engine.Watchlist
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
//     back its slots delivers the feed's notify alert, in commit order
//     (notifyTurns);
//  3. closeCycle — after the last commit, one write session stamps
//     fetched_at, evicts the seen pool (its age pass once per UTC day, D77),
//     expires and requests the asset sweep, which runs after its COMMIT;
//     then the cycle leaves the registry of consumed cache sources, the last
//     active cycle of the process removing the window's (D90); then the FTS5
//     merge rounds (D78), the ingest-cache sweep, the store-wide leftover
//     sweep (D78; both sweeps once per UTC day, D89), the asset-health
//     summary and the summary line.
//
// Before step 1 the cycle enters the process's registry of consumed cache
// sources (D90), and it leaves it exactly once: in step 3, or on any earlier
// return or panic. runFetch returns once the cycle's alerts are out. A feed
// whose session fails costs only that feed's cycle: the others commit, the
// cycle end runs, and runFetch returns the first such error joined with the
// cycle end's own.
func (o *FetchCmd) runFetch(ctx context.Context, client *http.Client, onFeed func(feedProgress)) error {
	res := &fetchResults{}
	// D90: registered before the snapshot, so before any feed of the cycle can
	// find a file in the cache; the deferred leave covers an early return and
	// a panic (runCycleSafe recovers it above this frame), and is a no-op
	// after closeCycle's.
	res.enterCycle()
	defer res.leaveCycle()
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
	now := time.Now().UTC().Unix()
	snap, err := o.snapshot(ctx, now)
	if err != nil {
		return err
	}
	// D1/D75: no feed session stamps below the fetched_at the snapshot saw
	// (fetched_at is non-decreasing), and each raises the floor for the next.
	res.stampFloor.Store(snap.fetchedAt)
	res.watch = snap.watch
	if err := o.fanOut(ctx, client, now, snap, onFeed, res); err != nil {
		return err
	}
	res.progress.setSaving()
	closeErr := o.closeCycle(ctx, res)
	// Alerts still being delivered hold no slot, no lock and not the cycle
	// end; the cycle still returns only once they are out.
	res.alerts.Wait()
	return errors.Join(res.err(), closeErr)
}

// snapshot is the cycle's read scope: the feed selection (the GUI single-feed
// fetch o.only, the include/exclude filter, or every feed — with the backoff
// clock at now) and copies of everything the fan-out reads. The scope ends
// when this returns; the fan-out then runs over the copied feeds with no store
// scope open.
func (o *FetchCmd) snapshot(ctx context.Context, now int64) (*fetchSnapshot, error) {
	var snap *fetchSnapshot
	err := withDBCtx(ctx, false, func(ctx context.Context, db *DB) error {
		feeds, err := o.selectFeeds(ctx, db, now)
		if err != nil {
			return err
		}
		ids := make([]int, len(feeds))
		for i, ch := range feeds {
			ids[i] = ch.id
		}
		seen, err := db.seenSnapshot(ctx, ids)
		if err != nil {
			return err
		}
		recipes, err := db.Recipes(ctx)
		if err != nil {
			return err
		}
		set, err := db.Settings(ctx)
		if err != nil {
			return err
		}
		watch, err := db.Watchlist(ctx)
		if err != nil {
			return err
		}
		snap = &fetchSnapshot{
			feeds:     feeds,
			recipes:   recipes,
			dedupDays: set.DedupDays,
			seen:      seen,
			fetchedAt: set.FetchedAt,
			watch:     watch,
		}
		return nil
	})
	return snap, err
}

// fanOut runs one worker per snapshot feed, globals.Workers at a time behind
// the per-host gate. A worker fetches its feed with no store scope open — the
// only store writes of that half are content-hash assets/ files — so every
// result (new items, fetch state, seen stamps) lands on the snapshot Feed,
// whose guard record the worker captures first; then it commits the feed in
// its own write session (commitFeed, D75), holding its slots, and only then
// reports the feed to the progress line and onFeed, with what the session
// left: the articles it stored, and as the error the fetch's, the session's
// (both, when both failed), or why a guard discarded the record. A session
// that fails is logged and kept as the cycle's first error; the other workers
// carry on. A fetch the cycle's cancellation cut before it recorded anything
// runs no session and is not reported (fetchedFeed.untouched). The feed's
// notify alert goes out after the worker has given back both slots, tracked
// by res.alerts: a slow or hung hook must not keep any feed from its fetch.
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
	// Per-worker buffers/processors, built once per command and reused by
	// every cycle it runs (see fetchPools).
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
	// per-worker buf/processor are pulled from their pools inside each worker.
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
	// the alert the commit owes, for delivery once its slots are back.
	work := func(ch *Feed) *alertDelivery {
		release := gate.acquire(ch.URL)
		defer release()
		workers <- struct{}{}
		defer func() { <-workers }()
		if ctx.Err() != nil {
			return nil // cancelled before this feed started: it is not fetched
		}
		// The session's guard record, captured BEFORE the fetch mutates the
		// snapshot feed: the URL, fetch state and window fingerprint (D92)
		// the live store should still hold when the result folds back.
		rec := fetchedFeed{feed: ch, priorURL: ch.URL, priorState: fetchState(ch), priorWindow: run.seen.window(ch.id)}

		buf := pools.buf.Get().(*[]byte)
		defer pools.buf.Put(buf)
		processor := pools.proc.Get().(*mod.Module)
		defer pools.proc.Put(processor)
		runFeedFetch(ch, func() { ch.Fetch(ctx, run, *buf, processor) })
		if ctx.Err() != nil && rec.untouched() {
			// The cancellation cut this fetch and it recorded nothing: like a
			// feed not started it is neither fetched nor failed, its state
			// stays as it is and it is not reported (spec §3.3), and it runs
			// no session, which would write nothing. The summary counts it.
			res.cancelled.Add(1)
			return nil
		}
		if ch.FetchError != "" {
			res.failed.Add(1)
		} else {
			res.fetched.Add(1)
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
		}
		res.progress.feedDone(p.Error != "", p.New)
		if onFeed != nil {
			onFeed(p)
		}
		return c.alert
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

// feedFetchState is the per-feed fetch state a cycle produces: exactly the set
// Feed.Fetch mutates and the feed's write session persists in the feeds row.
// The worker's guard record captures it before the network I/O
// (fetchedFeed.priorState) and the session compares and adopts it. The window
// is not in it (D92: seen rows): the guard compares it beside this state, by
// its fingerprint (fetchedFeed.priorWindow), because two fetches in one
// second can leave LastOK, the validators and the watermark equal.
type feedFetchState struct {
	Watermark    int64
	ETag         string
	LastModified string
	FetchError   string
	LastOK       int64
	FailStreak   int
	LastNew      int64
}

// fetchState projects the per-feed fetch state Feed.Fetch mutates — the
// feedFetchState set — so the guard, the fold and setFeedURL's reset share one
// field list.
func fetchState(ch *Feed) feedFetchState {
	return feedFetchState{
		Watermark:    ch.Watermark,
		ETag:         ch.ETag,
		LastModified: ch.LastModified,
		FetchError:   ch.FetchError,
		LastOK:       ch.LastOK,
		FailStreak:   ch.FailStreak,
		LastNew:      ch.LastNew,
	}
}

// applyTo adopts the state wholesale onto f — the single write-side fold of
// the projection above, shared by applyFetched and setFeedURL's reset (a zero
// feedFetchState IS the fresh-source state), so the field set can't drift.
func (s feedFetchState) applyTo(f *Feed) {
	f.Watermark = s.Watermark
	f.ETag = s.ETag
	f.LastModified = s.LastModified
	f.FetchError = s.FetchError
	f.LastOK = s.LastOK
	f.FailStreak = s.FailStreak
	f.LastNew = s.LastNew
}

// equal reports whether two fetch states are identical — the "did anything
// advance this feed underneath the fan-out" guard of applyFetched.
func (s feedFetchState) equal(o feedFetchState) bool {
	return s.Watermark == o.Watermark &&
		s.ETag == o.ETag &&
		s.LastModified == o.LastModified &&
		s.FetchError == o.FetchError &&
		s.LastOK == o.LastOK &&
		s.FailStreak == o.FailStreak &&
		s.LastNew == o.LastNew
}
