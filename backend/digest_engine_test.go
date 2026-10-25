package main

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"drr/aitx"
	"drr/engine"
	"drr/internal/jsonx"
)

// D159: the digest engine beside the #ai and summary ones.

func testDigestFlags(baseURL string) digestFlags {
	return digestFlags{
		DigestModel: "claude-opus-5-5", DigestEffort: "medium", DigestThinking: "adaptive",
		DigestTimeout: 5 * time.Minute, DigestDailyTokens: 1000000, DigestMaxInput: 1000000,
		DigestBaseURL: baseURL,
	}
}

func useDigest(t *testing.T, baseURL string) {
	t.Helper()
	if err := installDigest(testAIFlags(t, baseURL), testDigestFlags(baseURL)); err != nil {
		t.Fatalf("installDigest: %v", err)
	}
	t.Cleanup(resetDigestProc)
}

func TestDigestFlagsDefaults(t *testing.T) {
	testGlobals(t, Globals{})
	want := testDigestFlags("")
	for _, c := range []struct {
		args []string
		f    func(*CLI) digestFlags
	}{
		{[]string{"serve"}, func(c *CLI) digestFlags { return c.Serve.Digest }},
		{[]string{"fetch"}, func(c *CLI) digestFlags { return c.Fetch.Digest }},
		{[]string{"mcp"}, func(c *CLI) digestFlags { return c.Mcp.Digest }},
		{[]string{"preview", "https://e.example/feed"}, func(c *CLI) digestFlags { return c.Preview.Digest }},
		{[]string{"config"}, func(c *CLI) digestFlags { return c.Config.Digest }},
	} {
		if got := c.f(parseWithConfig(t, "", c.args...)); got != want {
			t.Errorf("drr %s: digest flags %+v, want %+v", c.args[0], got, want)
		}
	}
	got := parseWithConfig(t, "digest-model: claude-test-model\ndigest-max-input: 5\n", "serve").Serve.Digest
	if got.DigestModel != "claude-test-model" || got.DigestMaxInput != 5 {
		t.Errorf("drr.yaml keys did not reach the digest flags: %+v", got)
	}
	t.Setenv("DRR_DIGEST_DAILY_TOKENS", "7")
	t.Setenv("DRR_DIGEST_EFFORT", "high")
	got = parseWithConfig(t, "", "serve").Serve.Digest
	if got.DigestDailyTokens != 7 || got.DigestEffort != "high" {
		t.Errorf("DRR_DIGEST_* env did not reach the digest flags: %+v", got)
	}
}

func TestInstallDigest(t *testing.T) {
	t.Cleanup(resetDigestProc)
	if err := installDigest(aiFlags{}, testDigestFlags("")); err != nil || procDigest != nil {
		t.Fatalf("installDigest with no key file = %v, engine %v; want none", err, procDigest)
	}
	if e, why := usableDigest(); e != nil || why != aiOffNoKey {
		t.Fatalf("usableDigest = %v, %q", e, why)
	}

	ai := testAIFlags(t, "")
	d := testDigestFlags("")
	if err := installDigest(ai, d); err != nil || procDigest == nil {
		t.Fatalf("installDigest = %v, engine %v", err, procDigest)
	}
	if procDigestCfg != d {
		t.Fatalf("procDigestCfg = %+v, want %+v", procDigestCfg, d)
	}
	if e, why := usableDigest(); e != procDigest || why != "" {
		t.Fatalf("usableDigest = %v, %q", e, why)
	}
	if procDigest == procAI || procDigest == procSummary {
		t.Fatal("the digest engine is shared with another")
	}

	// Opus rejects disabled thinking: the engine starts stopped, not failed.
	d.DigestThinking = "off"
	if err := installDigest(ai, d); err != nil || procDigest == nil || !procDigest.Stopped() {
		t.Fatalf("opus with thinking off = %v, engine %v; want a stopped engine", err, procDigest)
	}
	if st := procDigest.Status(); !strings.Contains(st.ConfigError, "digest-thinking") {
		t.Fatalf("config error %q does not name --digest-thinking", st.ConfigError)
	}
	if e, why := usableDigest(); e != nil || why != aiOffStopped {
		t.Fatalf("usableDigest on a stopped engine = %v, %q", e, why)
	}

	d = testDigestFlags("")
	d.DigestMaxInput = -1
	if err := installDigest(ai, d); err == nil || !strings.Contains(err.Error(), "digest-max-input") || procDigest != nil {
		t.Fatalf("negative max input: err %v, engine %v; want a startup error", err, procDigest)
	}
}

func TestOverviewDigestBlock(t *testing.T) {
	resetDigestProc()
	setupTestDB(t)
	rec := doReq(t, newMux(), "GET", "/api/overview", "")
	if strings.Contains(rec.Body.String(), `"digest"`) {
		t.Fatalf("overview without a key has a digest block: %s", rec.Body)
	}
	api := newFakeMessages(t, dealsAnswers)
	useDigest(t, api.srv.URL)
	rec = doReq(t, newMux(), "GET", "/api/overview", "")
	var got overviewView
	if err := jsonx.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	d := got.AI.Digest
	if d == nil || !d.Enabled || d.Model != "claude-opus-5-5" || d.DailyCap != 1000000 || d.OpenBatches != 0 {
		t.Fatalf("ai.digest = %+v, want enabled, the model and its own cap", d)
	}

	if err := withDBCtx(ctx, true, func(ctx context.Context, db *DB) error {
		_, err := db.Tx().RecordBatch(ctx, engine.AIBatch{ID: "b1", Kind: "digest", SentAt: 1, Spec: "{}", Reserved: 10}, nil)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := withDBCtx(ctx, true, func(ctx context.Context, db *DB) error {
		_, err := db.Tx().RecordBatch(ctx, engine.AIBatch{ID: "s1", Kind: "summary", SentAt: 1, Spec: "{}", Reserved: 10}, nil)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	rec = doReq(t, newMux(), "GET", "/api/overview", "")
	if err := jsonx.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.AI.Digest == nil || got.AI.Digest.OpenBatches != 1 {
		t.Fatalf("ai.digest = %+v, want open_batches 1 (a summary batch is not a digest's)", got.AI.Digest)
	}

	cs := mcpSession(t)
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: "drr_overview"})
	if err != nil || res.IsError {
		t.Fatalf("drr_overview: %v %+v", err, res)
	}
	raw := rawJSON(t, res.StructuredContent)
	if strings.Contains(raw, "claude-opus-5-5") {
		t.Errorf("drr_overview shows the digest model: %s", raw)
	}
	var out overviewOut
	if err := jsonx.Unmarshal([]byte(raw), &out); err != nil {
		t.Fatal(err)
	}
	if d := out.Store.AI.Digest; d == nil || !d.Enabled || d.Model != "" {
		t.Errorf("drr_overview ai.digest = %+v, want enabled with no model", d)
	}
}

// The digest's day count persists in its own rows, apart from the summaries'.
func TestSyncDigestUsage(t *testing.T) {
	setupTestDB(t)
	api := newFakeMessages(t, dealsAnswers)
	useDigest(t, api.srv.URL)
	tr, err := aitx.Parse("deals", []byte(aiTestSpec))
	if err != nil {
		t.Fatal(err)
	}
	procDigest.Rewrite(context.Background(), tr, "Lamp LED", "<p>Lamp LED</p>")
	spent := procDigest.Status().DayTokens
	if spent == 0 {
		t.Fatal("the digest engine counted no tokens")
	}
	syncDigestUsage(context.Background(), procDigest)
	syncDigestUsage(context.Background(), nil) // a nil engine does nothing
	var total, summary int64
	if err := withDBCtx(ctx, true, func(ctx context.Context, db *DB) error {
		var err error
		if total, err = db.Tx().AddDayTokens(ctx, "digest", procDigest.Status().Day, 0); err != nil {
			return err
		}
		summary, err = db.Tx().AddDayTokens(ctx, "summary", procDigest.Status().Day, 0)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if total != spent || summary != 0 {
		t.Fatalf("stored digest tokens %d, summary tokens %d; want %d and 0", total, summary, spent)
	}
}
