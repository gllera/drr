package main

import (
	"bufio"
	"io"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// drr serve waits for an on-demand cycle at shutdown (D104). A Fetch all,
// asked for through the real server, holds its one feed at the feed's server
// when SIGTERM comes: the cycle gets the loop's grace, then its cut feed
// records nothing, and its cycle end commits before Run returns. Without the
// wait, Run returned while the cycle still ran, and main closed the store
// under it. The guard channel keeps a missing SIGTERM handler from letting
// the signal kill the test binary.
func TestServeShutdownWaitsForAnOnDemandCycle(t *testing.T) {
	guard := make(chan os.Signal, 1)
	signal.Notify(guard, syscall.SIGTERM)
	defer signal.Stop(guard)
	db, _ := setupTestDB(t)
	allowLoopback(t)
	orig := shutdownGrace
	shutdownGrace = 50 * time.Millisecond
	t.Cleanup(func() { shutdownGrace = orig })
	f, arrived, release := heldFeed(t, db, "Held")
	before := reopenDB(t)

	// Run prints the address it bound to stdout: read it from a pipe, and put
	// stdout back only once Run has returned, so nothing races the swap.
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout := os.Stdout
	os.Stdout = w
	addr := make(chan string, 1)
	go func() {
		line, _ := bufio.NewReader(r).ReadString('\n')
		rest, _ := strings.CutPrefix(line, "drr at http://")
		host, _, _ := strings.Cut(rest, " ")
		addr <- host
		_, _ = io.Copy(io.Discard, r)
	}()
	done := make(chan error, 1)
	go func() { done <- (&ServeCmd{Addr: "127.0.0.1:0", Summary: testSummaryFlags("")}).Run() }()
	stopped := false
	t.Cleanup(func() {
		release()
		if !stopped {
			_ = syscall.Kill(syscall.Getpid(), syscall.SIGTERM)
			<-done
		}
		os.Stdout = stdout
		w.Close()
	})
	var host string
	select {
	case host = <-addr:
	case <-time.After(10 * time.Second):
		t.Fatal("serve never announced its address")
	}

	res, err := http.Post("http://"+host+"/api/fetch", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	within(t, arrived, "the on-demand cycle at the held feed")
	if err := syscall.Kill(syscall.Getpid(), syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		stopped = true
		if err != nil {
			t.Fatalf("Run = %v, want nil on SIGTERM", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("serve did not stop")
	}

	after := reopenDB(t)
	if after.FetchedAt() == before.FetchedAt() && after.Gen() == before.Gen() {
		t.Fatal("Run returned before its on-demand cycle's end committed: fetched_at and gen unchanged")
	}
	if got, was := after.Feeds()[f.id], before.Feeds()[f.id]; got.Total != 0 || got.FetchState != was.FetchState {
		t.Fatalf("the cut feed: total %d, fetch state %+v; want nothing of it written (it had %+v)",
			got.Total, got.FetchState, was.FetchState)
	}
	body, _ := io.ReadAll(res.Body)
	if !strings.HasSuffix(string(body), "event: done\n"+`data: {"status":"ok"}`+"\n\n") {
		t.Fatalf("stream = %q, want it to end with the cycle's done frame", body)
	}
}

// drr serve with a key file starts a sorting round at startup, and SIGTERM
// cancels the round in flight: Run returns only once the sorter has, and
// the cut call writes nothing (D136, the categories design §5.2).
func TestServeKicksARoundAtStartupAndSIGTERMCancelsIt(t *testing.T) {
	guard := make(chan os.Signal, 1)
	signal.Notify(guard, syscall.SIGTERM)
	defer signal.Stop(guard)
	sortFixture(t, 3, "offers")
	// The startup round's call waits at the fake until the shutdown
	// cancels it.
	arrived, cancelled := make(chan struct{}), make(chan struct{})
	var in, out sync.Once
	fake := newFakeMessages(t, func(w http.ResponseWriter, r *http.Request) {
		in.Do(func() { close(arrived) })
		<-r.Context().Done()
		out.Do(func() { close(cancelled) })
	})
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout := os.Stdout
	os.Stdout = w
	go func() { _, _ = io.Copy(io.Discard, r) }()
	done := make(chan error, 1)
	go func() {
		done <- (&ServeCmd{Addr: "127.0.0.1:0", Summary: testSummaryFlags(""), Categorize: testCategorizeFlags(t, fake.srv.URL)}).Run()
	}()
	stopped := false
	t.Cleanup(func() {
		if !stopped {
			_ = syscall.Kill(syscall.Getpid(), syscall.SIGTERM)
			<-done
		}
		os.Stdout = stdout
		w.Close()
		procSorter = nil
	})
	within(t, arrived, "serve's startup round")
	if !sortingEnabled() {
		t.Error("csort is false under a serve with a key file")
	}
	if err := syscall.Kill(syscall.Getpid(), syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		stopped = true
		if err != nil {
			t.Fatalf("Run = %v, want nil on SIGTERM", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("serve did not stop")
	}
	within(t, cancelled, "the held call's cancellation")
	if rows, hits := sortRows(t), catHits(t); len(rows) != 0 || len(hits) != 0 {
		t.Fatalf("the cut round wrote sorts %v, hits %v", rows, hits)
	}
}
