package main

import (
	"context"
	"strings"
	"testing"
	"time"

	"drr/aitx"
	"drr/internal/jsonx"
)

// D156: the summary engine beside the #ai one.

func testSummaryFlags(baseURL string) summaryFlags {
	return summaryFlags{
		SummaryModel: "claude-haiku-5-5", SummaryEffort: "low", SummaryThinking: "off",
		SummaryTimeout: time.Minute, SummaryDailyTokens: 3000000, SummaryMaxInput: 40000,
		SummaryCalls: 4, SummaryMinChars: 800, SummaryBaseURL: baseURL,
	}
}

func useSummary(t *testing.T, baseURL string) {
	t.Helper()
	useAIKey(t, baseURL)
	if err := installSummary(testAIFlags(t, baseURL), testSummaryFlags(baseURL)); err != nil {
		t.Fatalf("installSummary: %v", err)
	}
	t.Cleanup(func() { procSummary, procSummaryCfg = nil, summaryFlags{} })
}

func TestInstallSummaryNoKey(t *testing.T) {
	if err := installSummary(aiFlags{}, testSummaryFlags("")); err != nil || procSummary != nil {
		t.Fatalf("installSummary with no key file = %v, engine %v; want none", err, procSummary)
	}
	if e, why := usableSummary(); e != nil || why != aiOffNoKey {
		t.Fatalf("usableSummary = %v, %q", e, why)
	}
}

func TestInstallSummarySeparateCap(t *testing.T) {
	api := newFakeMessages(t, dealsAnswers)
	useSummary(t, api.srv.URL)
	if procAI == nil || procSummary == nil || procAI == procSummary {
		t.Fatalf("engines: ai %p, summary %p; want two", procAI, procSummary)
	}
	tr, err := aitx.Parse("deals", []byte(aiTestSpec))
	if err != nil {
		t.Fatal(err)
	}
	// Whatever the model's answer is made of, the call spent tokens.
	procSummary.Rewrite(context.Background(), tr, "Lamp LED", "<p>Lamp LED</p>")
	if got := procSummary.Status().DayTokens; got == 0 {
		t.Fatal("the summary engine counted no tokens")
	}
	if got := procAI.Status().DayTokens; got != 0 {
		t.Fatalf("procAI.DayTokens = %d after a summary call, want 0", got)
	}
}

func TestInstallSummaryValidates(t *testing.T) {
	ai := testAIFlags(t, "")
	for name, mod := range map[string]func(*summaryFlags){
		"calls":    func(s *summaryFlags) { s.SummaryCalls = 0 },
		"minchars": func(s *summaryFlags) { s.SummaryMinChars = -1 },
		"thinking": func(s *summaryFlags) { s.SummaryModel = "claude-sonnet-5-5" },
	} {
		s := testSummaryFlags("")
		mod(&s)
		if err := installSummary(ai, s); err == nil || procSummary != nil {
			t.Errorf("%s: err = %v, engine %v; want a startup error", name, err, procSummary)
		}
	}
}

func TestSummaryFlagsReachEveryPipeCommand(t *testing.T) {
	testGlobals(t, Globals{})
	const src = "summary-model: claude-test-model\nsummary-calls: 2\n"
	want := summaryFlags{SummaryModel: "claude-test-model", SummaryEffort: "low", SummaryThinking: "off",
		SummaryTimeout: time.Minute, SummaryDailyTokens: 3000000, SummaryMaxInput: 40000,
		SummaryCalls: 2, SummaryMinChars: 800}
	for _, c := range []struct {
		args []string
		f    func(*CLI) summaryFlags
	}{
		{[]string{"serve"}, func(c *CLI) summaryFlags { return c.Serve.Summary }},
		{[]string{"fetch"}, func(c *CLI) summaryFlags { return c.Fetch.Summary }},
		{[]string{"mcp"}, func(c *CLI) summaryFlags { return c.Mcp.Summary }},
		{[]string{"preview", "https://e.example/feed"}, func(c *CLI) summaryFlags { return c.Preview.Summary }},
		{[]string{"config"}, func(c *CLI) summaryFlags { return c.Config.Summary }},
	} {
		if got := c.f(parseWithConfig(t, src, c.args...)); got != want {
			t.Errorf("drr %s: summary flags %+v, want %+v", c.args[0], got, want)
		}
	}
}

func TestOverviewSummaryBlock(t *testing.T) {
	setupTestDB(t)
	rec := doReq(t, newMux(), "GET", "/api/overview", "")
	if strings.Contains(rec.Body.String(), `"summary"`) {
		t.Fatalf("overview without a key has a summary block: %s", rec.Body)
	}
	api := newFakeMessages(t, dealsAnswers)
	useSummary(t, api.srv.URL)
	rec = doReq(t, newMux(), "GET", "/api/overview", "")
	var got overviewView
	if err := jsonx.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	s := got.AI.Summary
	if s == nil || !s.Enabled || s.Model != "claude-haiku-5-5" || s.DailyCap != 3000000 {
		t.Fatalf("ai.summary = %+v, want enabled, the model and its own cap", s)
	}
	if got.AI.DailyCap != 4000000 {
		t.Fatalf("ai.daily_cap = %d, want the #ai cap", got.AI.DailyCap)
	}
}
