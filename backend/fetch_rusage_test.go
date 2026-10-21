package main

import (
	"strings"
	"testing"
	"time"
)

func TestLogSlowFeedThreshold(t *testing.T) {
	logs := captureLogs(t)
	f := &Feed{Title: "Heavy", URL: "https://example.com/feed"}
	logSlowFeed(f, 2*time.Minute, slowFeedChildCPU-time.Millisecond)
	if strings.Contains(logs.String(), "slow feed") {
		t.Fatalf("a feed under the threshold was logged:\n%s", logs)
	}
	logSlowFeed(f, 95*time.Second, slowFeedChildCPU+1500*time.Millisecond)
	out := logs.String()
	for _, want := range []string{"slow feed", "duration_s=95", "child_cpu_s=31.5"} {
		if !strings.Contains(out, want) {
			t.Errorf("slow feed line lacks %q:\n%s", want, out)
		}
	}
}

func TestFetchCompleteReportsDurationAndChildCPU(t *testing.T) {
	db, _ := setupTestDB(t)
	seedFeed(t, db, &Feed{Title: "Down", URL: downServer(t)})
	logs := captureLogs(t)
	if err := runOnDemandCycle(ctx, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	var line string
	for l := range strings.SplitSeq(logs.String(), "\n") {
		if strings.Contains(l, "fetch complete") {
			line = l
		}
	}
	for _, want := range []string{"duration_s=", "child_cpu_s="} {
		if !strings.Contains(line, want) {
			t.Errorf("fetch complete line lacks %q: %q", want, line)
		}
	}
}
