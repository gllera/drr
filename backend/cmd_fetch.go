package main

import (
	"compress/gzip"
	"context"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"
)

// shutdownGrace bounds how long an in-flight --interval or on-demand cycle
// (cycleContext, D104) may keep running AFTER SIGTERM/SIGINT — and only
// then. The loop stops starting new cycles at once, but letting the current
// one finish is what keeps a fetched-but-uncommitted batch from being thrown
// away by every graceful restart; the bound only stops a cycle that is
// already wedged from blocking shutdown forever, and a second signal still
// hard-kills. A cycle in NORMAL operation (no shutdown pending)
// runs uncapped — a legitimately long cycle (a big consolidation, slow asset
// transcodes) must not be guillotined mid-commit and rolled back. A var, not a
// const, so tests can shrink it.
var shutdownGrace = 30 * time.Second

type FetchCmd struct {
	Cycle cycleFlags `embed:"" group:"Fetch-cycle flags:"`
	Net   netFlags   `embed:"" group:"Network flags:"`
	// AI runs the feeds' #ai steps; without a key file the cycle skips the
	// feeds that have one (D140).
	AI      aiFlags      `embed:"" group:"AI transform flags:"`
	Summary summaryFlags `embed:"" group:"Article summary flags:"`
	Digest  digestFlags  `embed:"" group:"Daily digest flags:"`

	Interval time.Duration `help:"Run fetch in a loop with this interval." default:"0" env:"DRR_FETCH_INTERVAL"`

	feedFilter

	// record makes the cycles this command runs record their fetches
	// (D176): only `drr serve`'s scheduled loop sets it, so an
	// on-demand cycle (drr_fetch, the reader's button) and the CLI never do.
	record bool
	// holds is the budget under which the cycles this command runs hold an
	// item whose #readability page fetch failed for a reason that may pass
	// (D186, fetch_hold.go): only `drr serve`'s scheduled loop sets
	// it (procHolds), so every other cycle stores the fallback at once.
	holds *holdBudget

	// lastAttempt records, per feed id, the cycle time at which this process
	// last selected that feed — the clock the failure backoff below counts
	// from, since a failing feed's LastOK is frozen by definition. In-memory
	// only: it matters solely in the long-running --interval loop (the one path
	// where gapActive() is true: it is stamped there with the backoff off too, so
	// a feed's check_minutes gap counts from it), and a restart deliberately clears it so a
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
// default) per worker (FET14).
//
// A feed's pipeline is not pooled: Feed.Fetch compiles it once per fetch, and
// its compiled steps keep no state between items (D125). The per-worker
// module pool this replaced was forced by per-instance state — #filter's and
// #readability's parse caches and the step-resolution memo, plain maps — not
// by the minifier, whose M.String is safe for concurrent use; the minifier and
// the #sanitize policy are each one process-wide value now (mod/minify.go,
// mod/sanitize.go).
//
// The pools stay sync.Pools, so an idle loop still returns that memory to the
// runtime at the next GC; what the hoist removes is the guaranteed rebuild.
type fetchPools struct {
	// buf: one feed-read buffer per worker. Pointer-like payload (SA6002): a
	// bare slice header would be boxed into a fresh interface allocation on
	// every Put.
	buf sync.Pool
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
			gz: sync.Pool{New: func() any { return gzip.NewWriter(nil) }},
		}
	}
	return o.pools
}

func (o *FetchCmd) Run() error {
	if err := installAI(o.AI); err != nil {
		return err
	}
	if err := installSummary(o.AI, o.Summary); err != nil {
		return err
	}
	if err := installDigest(o.AI, o.Digest); err != nil {
		return err
	}
	defer logAIUsage()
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
