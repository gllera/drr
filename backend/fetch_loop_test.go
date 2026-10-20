package main

import (
	"context"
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
