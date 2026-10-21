package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// TestFetchLoopSingleShot verifies that fetchLoop with a non-positive interval
// runs exactly one fetch cycle and returns runFetch's result directly — the
// behaviour `drr fetch` (no --interval) relies on.
func TestFetchLoopSingleShot(t *testing.T) {
	db, _ := setupTestDB(t)
	allowLoopback(t)
	seedFeed(t, db, &Feed{Title: "Live", URL: rssServer(t)})

	if err := (&FetchCmd{}).fetchLoop(ctx, newFetchClient(1)); err != nil {
		t.Fatalf("fetchLoop: %v", err)
	}
	if n := articleTotal(t); n != 1 {
		t.Fatalf("articleTotal = %d, want 1", n)
	}
}

// TestFetchLoopRepeatsUntilCancel verifies that fetchLoop with a positive
// interval keeps fetching on every tick and returns nil once the context is
// cancelled — the loop shared by `drr fetch --interval` and the new
// `drr serve --interval`.
func TestFetchLoopRepeatsUntilCancel(t *testing.T) {
	allowLoopback(t)
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/rss+xml")
		w.Write([]byte(sampleRSS))
	}))
	t.Cleanup(srv.Close)

	db, _ := setupTestDB(t)
	seedFeed(t, db, &Feed{Title: "Live", URL: srv.URL})

	cctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- (&FetchCmd{Interval: 10 * time.Millisecond}).fetchLoop(cctx, newFetchClient(1))
	}()

	// Wait until the feed has been fetched at least twice — proof the loop ticks
	// rather than running a single cycle.
	deadline := time.After(2 * time.Second)
	for hits.Load() < 2 {
		select {
		case <-deadline:
			t.Fatalf("feed fetched %d times in 2s, want >= 2 (loop not ticking)", hits.Load())
		case <-time.After(2 * time.Millisecond):
		}
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("fetchLoop returned %v, want nil on cancel", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("fetchLoop did not return within 2s of cancel")
	}
}

// TestFetchLoopCycleNotCappedByShutdownGrace pins the fix for the 30s cap bug:
// in normal operation (no shutdown pending) an --interval cycle runs UNCAPPED,
// so a legitimately slow cycle still reaches its commit instead of being
// guillotined at shutdownGrace and rolled back. The grace is shrunk far below
// the cycle's own duration; the pre-fix code applied it to every cycle and this
// feed would never store.
func TestFetchLoopCycleNotCappedByShutdownGrace(t *testing.T) {
	allowLoopback(t)
	orig := shutdownGrace
	shutdownGrace = 20 * time.Millisecond
	t.Cleanup(func() { shutdownGrace = orig })

	// A cycle that takes far longer than the grace but never a shutdown signal.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(150 * time.Millisecond)
		w.Header().Set("Content-Type", "application/rss+xml")
		w.Write([]byte(sampleRSS))
	}))
	t.Cleanup(srv.Close)

	db, _ := setupTestDB(t)
	seedFeed(t, db, &Feed{Title: "Slow", URL: srv.URL})

	cctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- (&FetchCmd{Interval: time.Hour}).fetchLoop(cctx, newFetchClient(1)) }()

	deadline := time.After(3 * time.Second)
	for {
		n := articleTotal(t)
		if n == 1 {
			break
		}
		select {
		case <-deadline:
			t.Fatalf("article never stored (articleTotal=%d): cycle was capped by shutdownGrace", n)
		case <-time.After(10 * time.Millisecond):
		}
	}
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("fetchLoop did not return within 2s of cancel")
	}
}

// TestFetchLoopShutdownGraceBoundsWedgedCycle pins the RETAINED half of the
// contract: once a shutdown signal arrives, an in-flight cycle is still cut
// after shutdownGrace so it cannot block shutdown forever. The handler blocks
// until teardown; without the grace the loop would hang on it, so a prompt
// return proves the bound fired.
func TestFetchLoopShutdownGraceBoundsWedgedCycle(t *testing.T) {
	allowLoopback(t)
	orig := shutdownGrace
	shutdownGrace = 50 * time.Millisecond
	t.Cleanup(func() { shutdownGrace = orig })

	release := make(chan struct{})
	started := make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		select {
		case started <- struct{}{}:
		default:
		}
		<-release // wedge the cycle until the test releases it at teardown
		w.Header().Set("Content-Type", "application/rss+xml")
		w.Write([]byte(sampleRSS))
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(release) }) // runs before srv.Close (LIFO) so Close doesn't hang

	db, _ := setupTestDB(t)
	seedFeed(t, db, &Feed{Title: "Wedged", URL: srv.URL})

	cctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- (&FetchCmd{Interval: time.Hour}).fetchLoop(cctx, newFetchClient(1)) }()

	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("fetch never reached the server")
	}
	cancel() // shutdown while the cycle is wedged in-flight
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("fetchLoop returned %v, want nil on cancel", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("fetchLoop did not honor shutdownGrace: still running 2s after shutdown")
	}
}

// One fetch cycle at a time per process (D104). The loop's cycle is held at
// feed A's server; an on-demand cycle for feed B, asked for meanwhile, says
// once that it waits and fetches nothing until the loop's cycle has ended:
// B's request comes only after A's was answered. Then it runs, and B is
// stored.
func TestOnDemandCycleWaitsForTheLoopsCycle(t *testing.T) {
	db, _ := setupTestDB(t)
	allowLoopback(t)
	arrived, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	var answeredA, overlapped atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/a":
			once.Do(func() { close(arrived) })
			<-release
			answeredA.Store(true)
		case "/b":
			overlapped.Store(!answeredA.Load())
		}
		w.Header().Set("Content-Type", "application/rss+xml")
		w.Write([]byte(sampleRSS))
	}))
	t.Cleanup(srv.Close)
	unblock := sync.OnceFunc(func() { close(release) })
	t.Cleanup(unblock) // runs before srv.Close, which waits for A's handler
	a := &Feed{Title: "A", URL: srv.URL + "/a"}
	b := &Feed{Title: "B", URL: srv.URL + "/b"}
	seedFeed(t, db, a)
	seedFeed(t, db, b)

	loopCtx, stopLoop := context.WithCancel(ctx)
	loop := make(chan error, 1)
	o := &FetchCmd{Interval: time.Hour, feedFilter: feedFilter{includeFilter: includeFilter{Feed: []int{a.id}}}}
	go func() { loop <- o.fetchLoop(loopCtx, newFetchClient(1)) }()
	// stop shuts the loop down and waits for it, once; the cleanup runs it on
	// every early exit, so the loop never outlives the test.
	stop := sync.OnceValue(func() error {
		stopLoop()
		unblock()
		select {
		case err := <-loop:
			return err
		case <-time.After(15 * time.Second):
			t.Error("the loop never stopped")
			return nil
		}
	})
	t.Cleanup(func() { _ = stop() })
	within(t, arrived, "the loop's cycle at feed A")

	var waits atomic.Int32
	waited := make(chan struct{})
	onDemand := make(chan error, 1)
	go func() {
		onDemand <- runOnDemandCycle(ctx, []int{b.id}, func() {
			if waits.Add(1) == 1 {
				close(waited)
			}
		}, nil)
	}()
	within(t, waited, "the on-demand cycle to say it waits")
	unblock()
	select {
	case err := <-onDemand:
		if err != nil {
			t.Fatalf("on-demand cycle: %v", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("the on-demand cycle never ran after the loop's cycle ended")
	}
	if overlapped.Load() {
		t.Fatal("feed B was requested while the loop's cycle still held feed A: the cycles overlapped")
	}
	if n := waits.Load(); n != 1 {
		t.Fatalf("the waiting caller was told %d times, want once", n)
	}
	if got := reopenDB(t).Feeds(); got[a.id].Total != 1 || got[b.id].Total != 1 {
		t.Fatalf("totals A %d, B %d; want each feed stored by its own cycle", got[a.id].Total, got[b.id].Total)
	}
	if err := stop(); err != nil {
		t.Fatalf("loop = %v, want nil on shutdown", err)
	}
}

// The cycle slot's refusals (D104): a caller that leaves while it waits
// starts no cycle, and neither does one once shutdown has begun, whether it
// waited or found the slot free; a refusal leaves the slot as it found it.
func TestCycleSlotRefusesALeftCallerAndAShutdown(t *testing.T) {
	g := &cycleGuard{slot: make(chan struct{}, 1)}
	release, err := g.acquire(ctx, ctx, nil)
	if err != nil {
		t.Fatalf("a free slot: %v", err)
	}
	gone, leave := context.WithCancel(ctx)
	leave()
	if _, err := g.acquire(gone, ctx, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("a caller that left while it waited = %v, want its context's error", err)
	}
	stopped, stop := context.WithCancel(ctx)
	stop()
	if _, err := g.acquire(ctx, stopped, nil); err == nil || err.Error() != msgCycleNotStarted {
		t.Fatalf("a wait that met the shutdown = %v, want %q", err, msgCycleNotStarted)
	}
	release()
	if _, err := g.acquire(ctx, stopped, nil); err == nil || err.Error() != msgCycleNotStarted {
		t.Fatalf("a free slot in a shutdown = %v, want %q", err, msgCycleNotStarted)
	}
	again, err := g.acquire(ctx, ctx, nil)
	if err != nil {
		t.Fatalf("the slot after the refusals: %v, want it free", err)
	}
	again()
}

// An on-demand cycle runs under the loop's detached context (D104): its
// caller leaving (the reader's feed card closed, a drr_fetch call given up)
// does not cut it. The feed is held at its server when the caller's context is
// cancelled; once answered, it is stored and the cycle succeeds.
func TestOnDemandCycleOutlivesItsCaller(t *testing.T) {
	db, _ := setupTestDB(t)
	allowLoopback(t)
	f, arrived, release := heldFeed(t, db, "F")

	caller, leave := context.WithCancel(ctx)
	defer leave()
	wait := startCycleWith(t, caller, []int{f.id}, nil, nil, release)
	within(t, arrived, "the feed's request")
	leave()
	release()
	if err := wait(); err != nil {
		t.Fatalf("cycle whose caller left = %v, want nil", err)
	}
	if n := feedTotal(t, f.id); n != 1 {
		t.Fatalf("total = %d, want the feed stored: the caller's leaving cut the cycle", n)
	}
}

// loopArrivalGap runs fetchLoop against a feed whose server sleeps for fetch
// before answering, waits for two requests, cancels, requires a prompt return,
// and reports the gap between the two arrivals — the cycle cadence, since the
// per-feed backoff is off in tests and every cycle fetches the feed.
func loopArrivalGap(t *testing.T, fetch, interval time.Duration) time.Duration {
	t.Helper()
	allowLoopback(t)
	var (
		mu       sync.Mutex
		arrivals []time.Time
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		arrivals = append(arrivals, time.Now())
		mu.Unlock()
		time.Sleep(fetch)
		w.Header().Set("Content-Type", "application/rss+xml")
		w.Write([]byte(sampleRSS))
	}))
	t.Cleanup(srv.Close)

	db, _ := setupTestDB(t)
	seedFeed(t, db, &Feed{Title: "Cadence", URL: srv.URL})

	cctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- (&FetchCmd{Interval: interval}).fetchLoop(cctx, newFetchClient(1)) }()

	count := func() int { mu.Lock(); defer mu.Unlock(); return len(arrivals) }
	deadline := time.After(3 * time.Second)
	for count() < 2 {
		select {
		case <-deadline:
			t.Fatalf("feed fetched %d times in 3s, want >= 2", count())
		case <-time.After(5 * time.Millisecond):
		}
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("fetchLoop returned %v, want nil on cancel", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("fetchLoop did not return within 2s of cancel")
	}
	mu.Lock()
	defer mu.Unlock()
	// A cancelled loop starts no further cycle (D89): after an overrun the wait
	// timer is already expired, so only the ctx check keeps select from picking
	// it at random.
	if len(arrivals) != 2 {
		t.Fatalf("server saw %d requests, want exactly 2 (a cycle started after cancel)", len(arrivals))
	}
	return arrivals[1].Sub(arrivals[0])
}

// The next cycle starts one interval after the previous one STARTED (D89):
// a 200 ms fetch against a 300 ms interval puts the second request ~300 ms
// after the first. The old loop slept the interval after each cycle and
// needed ~500 ms. The lower bound catches a busy loop.
func TestFetchLoopCadenceCountsFromCycleStart(t *testing.T) {
	gap := loopArrivalGap(t, 200*time.Millisecond, 300*time.Millisecond)
	if gap < 280*time.Millisecond || gap >= 450*time.Millisecond {
		t.Fatalf("gap between cycle starts = %v, want [280ms, 450ms)", gap)
	}
}

// A cycle longer than the interval runs the next cycle at once (D89): a
// 300 ms fetch against a 250 ms interval puts the second request ~300-345 ms
// after the first (the old loop: >= ~550 ms), and cancel during the
// back-to-back run still returns the loop promptly.
func TestFetchLoopCycleLongerThanIntervalRunsNextAtOnce(t *testing.T) {
	gap := loopArrivalGap(t, 300*time.Millisecond, 250*time.Millisecond)
	if gap >= 450*time.Millisecond {
		t.Fatalf("gap between cycle starts = %v, want < 450ms", gap)
	}
}
