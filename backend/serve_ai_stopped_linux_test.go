package main

import (
	"bufio"
	"io"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"testing"
	"time"

	"drr/internal/jsonx"
)

// D157 (a thinking mismatch starts the engine stopped): a drr.yaml
// naming a model that rejects disabled thinking, with thinking off, no longer
// keeps drr serve down. Both engines start stopped, serve listens, the overview
// names each engine's reason, and the #ai feeds and the summaries are off as
// with an engine a configuration error stopped. The guard channel keeps a
// missing SIGTERM handler from letting the signal kill the test binary.
func TestServeStartsWithAThinkingMismatch(t *testing.T) {
	guard := make(chan os.Signal, 1)
	signal.Notify(guard, syscall.SIGTERM)
	defer signal.Stop(guard)
	testGlobals(t, Globals{})
	t.Cleanup(func() {
		procAI = nil
		resetSummaryProc()
		resetDigestProc()
	})
	ai := testAIFlags(t, "")
	ai.AiModel = "claude-sonnet-5-5"
	sum := testSummaryFlags("")
	sum.SummaryModel = "claude-sonnet-5-5-20261001"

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
	go func() {
		done <- (&ServeCmd{Addr: "127.0.0.1:0", AI: ai, Summary: sum, Digest: testDigestFlags("")}).Run()
	}()
	stopped := false
	t.Cleanup(func() {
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
	case err := <-done:
		stopped = true
		t.Fatalf("serve did not start: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("serve never announced its address")
	}

	if !procDigestServe { // D159: only drr serve sends and receives digest batches
		t.Error("serve left procDigestServe false")
	}
	res, err := http.Get("http://" + host + "/api/overview")
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(res.Body)
	res.Body.Close()
	if err != nil || res.StatusCode != http.StatusOK {
		t.Fatalf("GET /api/overview: %d %v %s", res.StatusCode, err, body)
	}
	var got overviewView
	if err := jsonx.Unmarshal(body, &got); err != nil {
		t.Fatal(err)
	}
	var sumView *engineStatusView
	if got.AI.Summary != nil {
		sumView = &got.AI.Summary.engineStatusView
	}
	for _, c := range []struct {
		name string
		e    *engineStatusView
		want []string
	}{
		{"ai", &got.AI.engineStatusView, []string{"claude-sonnet-5-5", "--ai-thinking", "adaptive"}},
		{"ai.summary", sumView, []string{"claude-sonnet-5-5-20261001", "--summary-thinking", "adaptive"}},
	} {
		if c.e == nil || !c.e.Enabled {
			t.Fatalf("%s = %+v, want the engine there", c.name, c.e)
		}
		for _, w := range c.want {
			if !strings.Contains(c.e.ConfigError, w) {
				t.Errorf("%s.config_error = %q, want it to name %q", c.name, c.e.ConfigError, w)
			}
		}
	}
	if e, why := usableAI(); e != nil || why != aiOffStopped {
		t.Errorf("usableAI = %v, %q; want none, %q", e, why, aiOffStopped)
	}
	if e, why := usableSummary(); e != nil || why != aiOffStopped {
		t.Errorf("usableSummary = %v, %q; want none, %q", e, why, aiOffStopped)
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
}
