// D140: tests for the Engine. An httptest.Server answers like the
// Messages API; no test reaches the real one.
package aitx

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/anthropics/anthropic-sdk-go"

	"drr/internal/jsonx"
)

//nolint:gosec // G101: a test fixture, not a credential
const testKey = "sk-ant-test-key-0123456789"

type fakeMessages struct {
	srv  *httptest.Server
	mu   sync.Mutex
	reqs []fakeRequest
}

type fakeRequest struct {
	header http.Header
	body   []byte
}

func newFakeMessages(t *testing.T, reply http.HandlerFunc) *fakeMessages {
	t.Helper()
	f := &fakeMessages{}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("fake messages: read body: %v", err)
			return
		}
		f.mu.Lock()
		f.reqs = append(f.reqs, fakeRequest{header: r.Header.Clone(), body: body})
		f.mu.Unlock()
		r.Body = io.NopCloser(bytes.NewReader(body))
		reply(w, r)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeMessages) requests() []fakeRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]fakeRequest(nil), f.reqs...)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	b, err := jsonx.Marshal(v)
	if err != nil {
		panic(err)
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	w.Write(b)
}

// replyMessage answers with a message that stopped for stop and carries text,
// with the given usage.
func replyMessage(stop, text string, in, out, cw, cr int) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{
			"id": "msg_test", "type": "message", "role": "assistant", "model": "claude-haiku-5-5",
			"content": []any{
				map[string]any{"type": "thinking", "thinking": "", "signature": "sig"},
				map[string]any{"type": "text", "text": text},
			},
			"stop_reason": stop, "stop_sequence": nil,
			"usage": map[string]any{
				"input_tokens": in, "output_tokens": out,
				"cache_creation_input_tokens": cw, "cache_read_input_tokens": cr,
			},
		})
	}
}

func replyAPIError(status int) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("retry-after-ms", "0")
		writeJSON(w, status, map[string]any{
			"type": "error", "error": map[string]any{"type": "api_error", "message": "boom"},
		})
	}
}

const engineSpec = "prompt: Extract the offer.\nfields:\n  name: text\ntemplate: '<p>{{.name}}</p>'\n"

const (
	answerRewrite = `{"keep":false,"name":"Luz"}`
	answerKeep    = `{"keep":true,"name":null}`
	engineBody    = `<p>Luz LED</p>`
)

func testTransform(t *testing.T) *Transform {
	t.Helper()
	tr, err := Parse("deals", []byte(engineSpec))
	if err != nil {
		t.Fatal(err)
	}
	return tr
}

func testConfig(t *testing.T, baseURL string) Config {
	t.Helper()
	p := filepath.Join(t.TempDir(), "key")
	if err := os.WriteFile(p, []byte(testKey+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return Config{
		KeyFile: p, Model: "claude-haiku-5-5", Effort: "low", Thinking: "off",
		Timeout: 10 * time.Second, DailyTokens: 0, MaxInput: 10000, BaseURL: baseURL,
	}
}

func newTestEngine(t *testing.T, cfg Config) *Engine {
	t.Helper()
	e, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func TestEngineRequestShape(t *testing.T) {
	for _, thinking := range []string{"off", "adaptive"} {
		t.Run(thinking, func(t *testing.T) {
			fake := newFakeMessages(t, replyMessage("end_turn", answerRewrite, 1, 1, 0, 0))
			cfg := testConfig(t, fake.srv.URL)
			cfg.Thinking = thinking
			tr := testTransform(t)
			doc, err := Compact("Title", engineBody, cfg.MaxInput, false)
			if err != nil {
				t.Fatal(err)
			}
			res := newTestEngine(t, cfg).Rewrite(context.Background(), tr, "Title", engineBody)
			if res.Outcome != Rewritten {
				t.Fatalf("res = %+v", res)
			}
			reqs := fake.requests()
			if len(reqs) != 1 {
				t.Fatalf("%d requests", len(reqs))
			}
			var got map[string]any
			if err := jsonx.Unmarshal(reqs[0].body, &got); err != nil {
				t.Fatal(err)
			}
			if got["model"] != "claude-haiku-5-5" || got["max_tokens"] != float64(MaxTokens) {
				t.Fatalf("model/max_tokens: %v %v", got["model"], got["max_tokens"])
			}
			sys, _ := got["system"].([]any)
			if len(sys) != 1 {
				t.Fatalf("system = %v", got["system"])
			}
			blk := sys[0].(map[string]any)
			if blk["text"] != tr.System() || blk["cache_control"].(map[string]any)["type"] != "ephemeral" {
				t.Fatalf("system block = %v", blk)
			}
			msgs, _ := got["messages"].([]any)
			if len(msgs) != 1 {
				t.Fatalf("messages = %v", got["messages"])
			}
			m := msgs[0].(map[string]any)
			parts := m["content"].([]any)
			if m["role"] != "user" || len(parts) != 1 || parts[0].(map[string]any)["text"] != doc.Text {
				t.Fatalf("message = %v, want the compact text %q", m, doc.Text)
			}
			oc := got["output_config"].(map[string]any)
			if oc["effort"] != "low" {
				t.Fatalf("effort = %v", oc["effort"])
			}
			wantFmt, _ := jsonx.Marshal(map[string]any{"type": "json_schema", "schema": tr.Schema()})
			gotFmt, _ := jsonx.Marshal(oc["format"])
			var a, b any
			_ = jsonx.Unmarshal(wantFmt, &a)
			_ = jsonx.Unmarshal(gotFmt, &b)
			wa, _ := jsonx.Marshal(a)
			wb, _ := jsonx.Marshal(b)
			if !bytes.Equal(wa, wb) {
				t.Fatalf("format = %s, want %s", wb, wa)
			}
			wantThinking := "disabled"
			if thinking == "adaptive" {
				wantThinking = "adaptive"
			}
			if th, _ := got["thinking"].(map[string]any); th["type"] != wantThinking {
				t.Fatalf("thinking = %v, want %s", got["thinking"], wantThinking)
			}
			for _, k := range []string{"tools", "tool_choice", "temperature", "top_p", "top_k"} {
				if _, ok := got[k]; ok {
					t.Fatalf("request has %q", k)
				}
			}
		})
	}
}

func TestEngineRewritesAndCounts(t *testing.T) {
	fake := newFakeMessages(t, replyMessage("end_turn", answerRewrite, 900, 40, 512, 256))
	e := newTestEngine(t, testConfig(t, fake.srv.URL))
	tr := testTransform(t)
	res := e.Rewrite(context.Background(), tr, "Title", engineBody)
	if res.Outcome != Rewritten || res.Content != "<p>Luz</p>" {
		t.Fatalf("res = %+v", res)
	}
	st := e.Status()
	want := TransformStats{Calls: 1, InputTokens: 900, OutputTokens: 40, CacheWriteTokens: 512, CacheReadTokens: 256, Rewritten: 1}
	for name, m := range map[string]map[string]TransformStats{"Today": st.Today, "Since": st.Since} {
		got := m["deals"]
		if len(got.Failed) != 0 {
			t.Fatalf("%s failed = %v", name, got.Failed)
		}
		got.Failed = nil
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("%s = %+v, want %+v", name, got, want)
		}
	}
	if st.DayTokens != 900+40+512+256 || st.Model != "claude-haiku-5-5" {
		t.Fatalf("status = %+v", st)
	}
}

// A rewrite carries the title template's output (D151); without a
// title template, and on every result that is not a rewrite, Title is empty.
func TestEngineRewriteCarriesTitle(t *testing.T) {
	tr, err := Parse("deals", []byte(engineSpec+"title: 'Oferta: {{.name}}'\n"))
	if err != nil {
		t.Fatal(err)
	}
	e := newTestEngine(t, testConfig(t, newFakeMessages(t, replyMessage("end_turn", answerRewrite, 10, 5, 0, 0)).srv.URL))
	if res := e.Rewrite(context.Background(), tr, "Title", engineBody); res.Outcome != Rewritten || res.Title != "Oferta: Luz" {
		t.Fatalf("with a title template: res = %+v", res)
	}
	if res := e.Rewrite(context.Background(), testTransform(t), "Title", engineBody); res.Outcome != Rewritten || res.Title != "" {
		t.Fatalf("without one: res = %+v", res)
	}
	e = newTestEngine(t, testConfig(t, newFakeMessages(t, replyMessage("end_turn", answerKeep, 10, 5, 0, 0)).srv.URL))
	if res := e.Rewrite(context.Background(), tr, "Title", engineBody); res.Outcome != Kept || res.Title != "" {
		t.Fatalf("kept: res = %+v", res)
	}
}

func TestEngineKeptCounts(t *testing.T) {
	fake := newFakeMessages(t, replyMessage("end_turn", answerKeep, 10, 5, 0, 0))
	e := newTestEngine(t, testConfig(t, fake.srv.URL))
	res := e.Rewrite(context.Background(), testTransform(t), "Title", engineBody)
	if res.Outcome != Kept || res.Content != engineBody {
		t.Fatalf("res = %+v", res)
	}
	if got := e.Status().Today["deals"]; got.Kept != 1 || got.Rewritten != 0 {
		t.Fatalf("stats = %+v", got)
	}
}

func TestEngineFailures(t *testing.T) {
	cases := []struct {
		name     string
		reply    http.HandlerFunc
		timeout  time.Duration
		body     string
		reason   string
		requests int
	}{
		{"refusal", replyMessage("refusal", "", 10, 1, 0, 0), 0, engineBody, "refusal", 1},
		{"max_tokens", replyMessage("max_tokens", `{"keep":`, 10, 1, 0, 0), 0, engineBody, "max-tokens", 1},
		{"bad answer", replyMessage("end_turn", `nope`, 10, 1, 0, 0), 0, engineBody, "bad-answer", 1},
		{"500", replyAPIError(500), 0, engineBody, "api", 3},
		{"too large", replyMessage("end_turn", answerRewrite, 1, 1, 0, 0), 0, "<p>" + strings.Repeat("palabra ", 2000) + "</p>", "too-large", 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			fake := newFakeMessages(t, c.reply)
			e := newTestEngine(t, testConfig(t, fake.srv.URL))
			res := e.Rewrite(context.Background(), testTransform(t), "Title", c.body)
			if res.Outcome != Failed || res.Reason != c.reason || res.Content != c.body {
				t.Fatalf("res = %+v, want Failed %s with the content unchanged", res, c.reason)
			}
			if n := len(fake.requests()); n != c.requests {
				t.Fatalf("%d requests, want %d", n, c.requests)
			}
			if got := e.Status().Today["deals"].Failed[c.reason]; got != 1 {
				t.Fatalf("Failed[%s] = %d", c.reason, got)
			}
		})
	}

	t.Run("timeout", func(t *testing.T) {
		release := make(chan struct{})
		fake := newFakeMessages(t, func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-r.Context().Done():
			case <-release:
			}
		})
		t.Cleanup(func() { close(release) })
		cfg := testConfig(t, fake.srv.URL)
		cfg.Timeout = 50 * time.Millisecond
		res := newTestEngine(t, cfg).Rewrite(context.Background(), testTransform(t), "Title", engineBody)
		if res.Outcome != Failed || res.Reason != "timeout" || !errors.Is(res.Err, context.DeadlineExceeded) {
			t.Fatalf("res = %+v", res)
		}
	})

	// The stop is said once, at WARN, in the sorter's wording (D140), and
	// both it and the ConfigError the overview shows name the engine's own
	// feature and model flag: a stopped summary engine says "summaries" and
	// --summary-model, never the #ai engine's (D156).
	for _, c := range []struct{ flag, stopped, check string }{
		{"", "ai transforms stopped until drr restarts; fix the configuration", `--ai-model "claude-haiku-5-5"`},
		{"summary", "summaries stopped until drr restarts; fix the configuration", `--summary-model "claude-haiku-5-5"`},
	} {
		t.Run("config stays stopped "+cmp.Or(c.flag, "ai"), func(t *testing.T) {
			fake := newFakeMessages(t, replyAPIError(401))
			cfg := testConfig(t, fake.srv.URL)
			cfg.Flag = c.flag
			e := newTestEngine(t, cfg)
			if e.Stopped() {
				t.Fatal("a new engine is stopped")
			}
			var logs bytes.Buffer
			prev := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
			t.Cleanup(func() { slog.SetDefault(prev) })
			for i := range 3 {
				res := e.Rewrite(context.Background(), testTransform(t), "Title", engineBody)
				if res.Outcome != Failed || res.Reason != "config" || res.Content != engineBody {
					t.Fatalf("call %d: res = %+v", i, res)
				}
			}
			if n := len(fake.requests()); n != 1 {
				t.Fatalf("%d requests, want 1", n)
			}
			if e.Status().ConfigError == "" || !e.Stopped() {
				t.Fatalf("ConfigError %q, Stopped %v; want the stop", e.Status().ConfigError, e.Stopped())
			}
			if ce := e.Status().ConfigError; !strings.Contains(ce, "check the key, the account's billing and "+c.check) {
				t.Errorf("ConfigError %q does not name %s", ce, c.check)
			}
			if n := strings.Count(logs.String(), `level=WARN msg="`+c.stopped+`"`); n != 1 {
				t.Fatalf("the stop %q was logged %d times, want once:\n%s", c.stopped, n, logs.String())
			}
			if other := map[string]string{"": "summaries", "summary": "ai transforms"}[c.flag]; strings.Contains(logs.String(), other) {
				t.Errorf("the log names the other engine's %q:\n%s", other, logs.String())
			}
		})
	}
}

// TestAPIErrorCarriesNoDeadline pins the premise of callError's timeout
// test: the SDK's API error neither wraps nor matches another error, so
// errors.Is(err, context.DeadlineExceeded) is never true of an answer with an
// error status, and such an answer stays "api" (the 500 case above). An SDK
// whose *anthropic.Error grows an Unwrap or an Is fails here; callError must
// then rule the API error out before it tests for the deadline.
func TestAPIErrorCarriesNoDeadline(t *testing.T) {
	var apiErr any = &anthropic.Error{}
	if _, ok := apiErr.(interface{ Unwrap() error }); ok {
		t.Error("*anthropic.Error has an Unwrap() error")
	}
	if _, ok := apiErr.(interface{ Unwrap() []error }); ok {
		t.Error("*anthropic.Error has an Unwrap() []error")
	}
	if _, ok := apiErr.(interface{ Is(error) bool }); ok {
		t.Error("*anthropic.Error has an Is(error) bool")
	}
}

func TestEngineDailyCap(t *testing.T) {
	fake := newFakeMessages(t, replyMessage("end_turn", answerRewrite, 1000, 0, 0, 0))
	cfg := testConfig(t, fake.srv.URL)
	cfg.DailyTokens = 1500
	e := newTestEngine(t, cfg)
	day := time.Date(2026, 10, 24, 12, 0, 0, 0, time.UTC)
	e.now = func() time.Time { return day }
	tr := testTransform(t)
	for i := range 2 {
		if res := e.Rewrite(context.Background(), tr, "T", engineBody); res.Outcome != Rewritten {
			t.Fatalf("call %d: %+v", i, res)
		}
	}
	res := e.Rewrite(context.Background(), tr, "T", engineBody)
	if res.Outcome != Failed || res.Reason != "daily-cap" || res.Content != engineBody {
		t.Fatalf("call 3: %+v", res)
	}
	if n := len(fake.requests()); n != 2 {
		t.Fatalf("%d requests, want 2", n)
	}
	st := e.Status()
	if st.DayTokens != 2000 || st.DailyCap != 1500 {
		t.Fatalf("status = %+v", st)
	}
	day = day.Add(24 * time.Hour)
	if st := e.Status(); st.DayTokens != 0 || len(st.Today) != 0 || st.Since["deals"].Calls != 2 {
		t.Fatalf("after the day change: %+v", st)
	}
	if res := e.Rewrite(context.Background(), tr, "T", engineBody); res.Outcome != Rewritten {
		t.Fatalf("next day: %+v", res)
	}
}

// D234: each call on its way holds its estimate
// (above its 1,000 tokens of usage here) against the cap, so four workers
// never pass it together, as they could when only the answered calls
// counted; the counters stay exact and every hold is settled.
func TestEngineDailyCapUnderConcurrency(t *testing.T) {
	fake := newFakeMessages(t, replyMessage("end_turn", answerRewrite, 1000, 0, 0, 0))
	cfg := testConfig(t, fake.srv.URL)
	cfg.DailyTokens = 10000
	e := newTestEngine(t, cfg)
	tr := testTransform(t)
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 10 {
				e.Rewrite(context.Background(), tr, "T", engineBody)
			}
		}()
	}
	wg.Wait()
	n := len(fake.requests())
	if n < 1 || n > 10 {
		t.Fatalf("%d requests, want 1..10: the day may not pass the cap", n)
	}
	st := e.Status()
	if st.DayTokens != int64(1000*n) {
		t.Fatalf("DayTokens = %d, want %d", st.DayTokens, 1000*n)
	}
	if r := e.Room(); r != cfg.DailyTokens-st.DayTokens {
		t.Fatalf("Room = %d, want %d: a hold outlived its call", r, cfg.DailyTokens-st.DayTokens)
	}
	for name, m := range map[string]map[string]TransformStats{"Since": st.Since, "Today": st.Today} {
		s := m["deals"]
		if s.Calls != int64(n) || s.Rewritten != int64(n) || s.Kept != 0 || s.Failed["daily-cap"] != int64(40-n) {
			t.Fatalf("%s = %+v, want Calls and Rewritten %d, daily-cap %d", name, s, n, 40-n)
		}
		total := s.Rewritten + s.Kept
		for _, c := range s.Failed {
			total += c
		}
		if total != 40 {
			t.Fatalf("%s outcomes sum to %d, want 40", name, total)
		}
	}
}

// D234: a live call holds its estimate against the
// cap from its admission until its usage replaces it, so calls started
// together see each other. With room for one call's estimate, four started
// together send one: the other three fail daily-cap while it is on its way,
// whatever their order. Once it answers, the day holds its usage and no
// hold is left. So for an #ai or a live summary call (Rewrite) and a digest
// preview (Digest) alike.
func TestEngineCapHoldsCallsOnTheirWay(t *testing.T) {
	together := func(t *testing.T, reply http.HandlerFunc, capTokens int64, run func(*Engine) string) *Engine {
		t.Helper()
		arrived := make(chan struct{}, 4)
		release := make(chan struct{})
		fake := newFakeMessages(t, func(w http.ResponseWriter, r *http.Request) {
			arrived <- struct{}{}
			<-release
			reply(w, r)
		})
		cfg := testConfig(t, fake.srv.URL)
		cfg.DailyTokens = capTokens
		e := newTestEngine(t, cfg)
		results := make(chan string, 4)
		for range 4 {
			go func() { results <- run(e) }()
		}
		sent, refused := 0, 0
		for (sent != 1 || refused != 3) && sent < 2 {
			select {
			case <-arrived:
				sent++
			case r := <-results:
				if r != "daily-cap" {
					t.Errorf("a call admitted with no room left ended %q, want daily-cap", r)
				}
				refused++
			}
		}
		close(release)
		if sent != 1 {
			t.Errorf("%d calls sent together, want 1: the first one's hold leaves no room", sent)
		}
		for range 4 - refused {
			if r := <-results; r != "" && r != "daily-cap" {
				t.Errorf("the call sent ended %q", r)
			}
		}
		return e
	}
	t.Run("rewrite", func(t *testing.T) {
		tr := testTransform(t)
		doc, err := Compact("T", engineBody, testConfig(t, "").MaxInput, false)
		if err != nil {
			t.Fatal(err)
		}
		hold := estimate(tr, doc.Text)
		e := together(t, replyMessage("end_turn", answerRewrite, 1000, 0, 0, 0), hold, func(e *Engine) string {
			return e.Rewrite(context.Background(), tr, "T", engineBody).Reason
		})
		if st := e.Status(); st.DayTokens != 1000 || st.Today["deals"].Calls != 1 || st.Today["deals"].Failed["daily-cap"] != 3 {
			t.Fatalf("day tokens %d, stats %+v; want 1000, one call and 3 daily-cap", st.DayTokens, st.Today["deals"])
		}
		if r := e.Room(); r != hold-1000 {
			t.Fatalf("Room = %d, want %d: the answer's usage replaces the hold", r, hold-1000)
		}
	})
	t.Run("digest", func(t *testing.T) {
		tr, w := digestTransform(t, digestTestSpec), digestWindow(t)
		hold := estimate(tr, w.Text())
		e := together(t, digestRoutes(digestAnswer), hold, func(e *Engine) string {
			if _, f := e.Digest(context.Background(), tr, w); f != nil {
				return f.Reason
			}
			return ""
		})
		if st := e.Status(); st.DayTokens != 120 || st.Today["digest"].Calls != 1 || st.Today["digest"].Failed["daily-cap"] != 3 {
			t.Fatalf("day tokens %d, stats %+v; want 120, one call and 3 daily-cap", st.DayTokens, st.Today["digest"])
		}
		if r := e.Room(); r != hold-120 {
			t.Fatalf("Room = %d, want %d: the answer's usage replaces the hold", r, hold-120)
		}
	})
}

// D234: a call that fails releases its hold and
// counts nothing, as before holds: an API error, and a call cut before it
// was on its way.
func TestEngineFailedCallReleasesHold(t *testing.T) {
	quietLogs(t)
	fake := newFakeMessages(t, replyAPIError(http.StatusBadRequest))
	cfg := testConfig(t, fake.srv.URL)
	cfg.DailyTokens = 1 << 20
	e := newTestEngine(t, cfg)
	tr := testTransform(t)
	if res := e.Rewrite(context.Background(), tr, "T", engineBody); res.Reason != "api" {
		t.Fatalf("res = %+v, want api", res)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, f := e.Digest(ctx, digestTransform(t, digestTestSpec), digestWindow(t)); f == nil || !errors.Is(f, context.Canceled) {
		t.Fatalf("failure %v, want cancelled", f)
	}
	if st, r := e.Status(), e.Room(); st.DayTokens != 0 || r != cfg.DailyTokens {
		t.Fatalf("day tokens %d, Room %d; want 0 and %d", st.DayTokens, r, cfg.DailyTokens)
	}
}

func TestEngineCancelled(t *testing.T) {
	arrived := make(chan struct{})
	var once atomic.Bool
	fake := newFakeMessages(t, func(w http.ResponseWriter, r *http.Request) {
		if once.CompareAndSwap(false, true) {
			close(arrived)
		}
		<-r.Context().Done()
	})
	e := newTestEngine(t, testConfig(t, fake.srv.URL))
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		<-arrived
		cancel()
	}()
	res := e.Rewrite(ctx, testTransform(t), "T", engineBody)
	if res.Outcome != Failed || !errors.Is(res.Err, context.Canceled) || res.Content != engineBody {
		t.Fatalf("res = %+v", res)
	}
}

func TestEngineIgnoresEnvironment(t *testing.T) {
	for _, k := range []string{"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_BASE_URL"} {
		t.Setenv(k, "http://127.0.0.1:1/bogus")
	}
	fake := newFakeMessages(t, replyMessage("end_turn", answerRewrite, 1, 1, 0, 0))
	e := newTestEngine(t, testConfig(t, fake.srv.URL))
	if res := e.Rewrite(context.Background(), testTransform(t), "T", engineBody); res.Outcome != Rewritten {
		t.Fatalf("res = %+v", res)
	}
	h := fake.requests()[0].header
	if h.Get("X-Api-Key") != testKey || h.Get("Authorization") != "" {
		t.Fatalf("headers = %v", h)
	}
}

func TestNewValidates(t *testing.T) {
	base := testConfig(t, "")
	cases := []struct {
		name string
		mod  func(*Config)
		want string
	}{
		{"no key file", func(c *Config) { c.KeyFile = "" }, "no key file"},
		{"model", func(c *Config) { c.Model = "" }, "model"},
		{"effort", func(c *Config) { c.Effort = "max" }, "effort"},
		{"thinking", func(c *Config) { c.Thinking = "on" }, "thinking"},
		{"timeout", func(c *Config) { c.Timeout = 0 }, "timeout"},
		{"cap", func(c *Config) { c.DailyTokens = -1 }, "daily"},
		{"max input", func(c *Config) { c.MaxInput = 0 }, "max-input"},
		{"base url", func(c *Config) { c.BaseURL = "ftp://x" }, "base-url"},
		{"key", func(c *Config) { c.KeyFile = filepath.Join(t.TempDir(), "nope") }, "ai key file"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			cfg := base
			c.mod(&cfg)
			if _, err := New(cfg); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v, want %q", err, c.want)
			}
		})
	}
}

// D157 (a thinking mismatch starts the engine stopped): a model
// whose API rejects disabled thinking, configured with thinking off, is no
// startup error: New builds an engine stopped from the start, whose ConfigError
// (the overview's) names the model, the flag and adaptive, says so once at
// ERROR, and sends nothing. A dated or suffixed id of such a model is caught by
// its prefix, a longer version number is not; with adaptive, or another model,
// the engine runs.
func TestEngineStoppedByDisabledThinking(t *testing.T) {
	logs := func(t *testing.T) *bytes.Buffer {
		var b bytes.Buffer
		prev := slog.Default()
		slog.SetDefault(slog.New(slog.NewTextHandler(&b, nil)))
		t.Cleanup(func() { slog.SetDefault(prev) })
		return &b
	}
	for _, c := range []struct{ model, flag, feature string }{
		{"claude-opus-5-5", "", "ai transforms"},
		{"claude-sonnet-5-5", "", "ai transforms"},
		{"claude-fable-5", "", "ai transforms"},
		{"claude-fable-5-1", "", "ai transforms"},
		{"claude-mythos-5", "", "ai transforms"},
		{"claude-mythos-5-1", "summary", "summaries"},
		{"claude-sonnet-5-5-20261001", "", "ai transforms"},
		{"claude-opus-5-5@20261101", "", "ai transforms"},
		{"claude-fable-5-1-20261015", "summary", "summaries"},
		{"claude-sonnet-5-5", "summary", "summaries"},
	} {
		t.Run(c.model+" "+cmp.Or(c.flag, "ai"), func(t *testing.T) {
			b := logs(t)
			fake := newFakeMessages(t, replyMessage("end_turn", answerRewrite, 1, 1, 0, 0))
			cfg := testConfig(t, fake.srv.URL)
			cfg.Model, cfg.Thinking, cfg.Flag = c.model, "off", c.flag
			e, err := New(cfg)
			if err != nil {
				t.Fatalf("New = %v, want a stopped engine", err)
			}
			if !e.Stopped() {
				t.Fatal("the engine is not stopped")
			}
			ce := e.Status().ConfigError
			for _, want := range []string{c.model, "--" + cmp.Or(c.flag, "ai") + "-thinking", "adaptive"} {
				if !strings.Contains(ce, want) {
					t.Errorf("ConfigError %q does not name %q", ce, want)
				}
			}
			res := e.Rewrite(context.Background(), testTransform(t), "Title", engineBody)
			if res.Outcome != Failed || res.Reason != "config" || res.Content != engineBody {
				t.Fatalf("res = %+v, want Failed config with the content unchanged", res)
			}
			if n := len(fake.requests()); n != 0 {
				t.Fatalf("%d requests, want none", n)
			}
			want := `level=ERROR msg="` + c.feature + ` stopped until drr restarts; fix the configuration"`
			if n := strings.Count(b.String(), "level="); n != 1 || !strings.Contains(b.String(), want) || !strings.Contains(b.String(), c.model) {
				t.Fatalf("logs:\n%s\nwant one line, %s, naming the model", b.String(), want)
			}
		})
	}
	for _, c := range []struct{ model, thinking string }{
		{"claude-sonnet-5-5", "adaptive"},
		{"claude-fable-5-1-20261015", "adaptive"},
		{"claude-haiku-5-5", "off"},
		{"claude-haiku-5-5-20261001", "off"},
		{"claude-sonnet-5-50", "off"},
		{"claude-fable-51", "off"},
		{"claude-mythos-50", "off"},
		{"claude-mythos-5-1", "adaptive"},
	} {
		b := logs(t)
		cfg := testConfig(t, "")
		cfg.Model, cfg.Thinking = c.model, c.thinking
		if e, err := New(cfg); err != nil || e.Stopped() || b.Len() != 0 {
			t.Errorf("%s with %s: err %v, stopped %v, logs %q; want a running engine", c.model, c.thinking, err, e != nil && e.Stopped(), b.String())
		}
	}
	// Every other setting is still checked first: a bad key file fails New.
	cfg := testConfig(t, "")
	cfg.Model, cfg.Thinking, cfg.KeyFile = "claude-sonnet-5-5", "off", filepath.Join(t.TempDir(), "nope")
	if _, err := New(cfg); err == nil || !strings.Contains(err.Error(), "ai key file") {
		t.Fatalf("a bad key file beside the mismatch: err = %v", err)
	}
}

func TestLoadKey(t *testing.T) {
	write := func(content string, mode fs.FileMode) string {
		p := filepath.Join(t.TempDir(), "key")
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(p, mode); err != nil {
			t.Fatal(err)
		}
		return p
	}
	for _, content := range []string{testKey, testKey + "\n", "  " + testKey + "\r\n"} {
		got, err := LoadKey(write(content, 0o640), "ai key file")
		if err != nil || got != testKey {
			t.Fatalf("%q: %q, %v", content, got, err)
		}
	}
	if _, err := LoadKey(write(testKey, 0o601), "ai key file"); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name, content string
		mode          fs.FileMode
		want          string
	}{
		{"empty", "\n", 0o600, "empty"},
		{"inner whitespace", "sk-ant-a b", 0o600, "contains whitespace"},
		{"others read", testKey, 0o644, "readable or writable by others"},
		{"others write", testKey, 0o602, "readable or writable by others"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := write(c.content, c.mode)
			_, err := LoadKey(p, "ai key file")
			if err == nil || !strings.Contains(err.Error(), c.want) || !strings.HasPrefix(err.Error(), "ai key file "+p) {
				t.Fatalf("err = %v", err)
			}
		})
	}
	p := filepath.Join(t.TempDir(), "nope")
	if _, err := LoadKey(p, "ai key file"); !errors.Is(err, fs.ErrNotExist) || !strings.Contains(err.Error(), p) {
		t.Fatalf("err = %v", err)
	}
}

// D156: Rewrite compacts with the transform's use: a summary
// transform's request keeps the article's <pre> lines and carries the summary
// preamble, its answer's code is checked exactly against them, and the result
// is the summary card; a rewrite transform's request collapses them, as
// before.
func TestEngineSummaryKeepsPre(t *testing.T) {
	const body = "<p>Clean  up first.</p><pre>rm -rf /tmp/x\nif x:\n    y()\n</pre>"
	const answer = `{"keep":false,"lead":"Clean up first.","steps":[{"step":"Remove it","code":"if x:\n    y()"}],"links":[]}`
	summary, err := Parse("summary", []byte(summarySpec))
	if err != nil {
		t.Fatal(err)
	}
	userText := func(f *fakeMessages, i int) (system, user string) {
		t.Helper()
		var got struct {
			System   []struct{ Text string }
			Messages []struct{ Content []struct{ Text string } }
		}
		if err := jsonx.Unmarshal(f.requests()[i].body, &got); err != nil {
			t.Fatal(err)
		}
		return got.System[0].Text, got.Messages[0].Content[0].Text
	}

	fake := newFakeMessages(t, replyMessage("end_turn", answer, 10, 5, 0, 0))
	e := newTestEngine(t, testConfig(t, fake.srv.URL))
	res := e.Rewrite(context.Background(), summary, "Title", body)
	if res.Outcome != Rewritten || res.Title != "" || res.Dropped != 0 {
		t.Fatalf("res = %+v", res)
	}
	if want := `<p data-drr="lead">Clean up first.</p><p>Remove it</p><pre>if x:
    y()</pre>`; res.Content != want {
		t.Fatalf("Content = %q\nwant %q", res.Content, want)
	}
	sys, user := userText(fake, 0)
	if sys != summary.System() || !strings.HasPrefix(sys, "You summarize one article") {
		t.Fatalf("system = %q", sys)
	}
	if want := "Title\n\nClean up first.\nrm -rf /tmp/x\nif x:\n    y()"; user != want {
		t.Fatalf("user message = %q\nwant %q", user, want)
	}
	if got := e.Status().Today["summary"]; got.Calls != 1 || got.Rewritten != 1 {
		t.Fatalf("stats = %+v", got)
	}

	// The same answer's code, collapsed, is not in the article: the step
	// stays without it, and Dropped counts it (the AI-transforms design §4.3).
	collapsedAnswer := strings.Replace(answer, `if x:\n    y()`, `if x: y()`, 1)
	fake = newFakeMessages(t, replyMessage("end_turn", collapsedAnswer, 10, 5, 0, 0))
	res = newTestEngine(t, testConfig(t, fake.srv.URL)).Rewrite(context.Background(), summary, "Title", body)
	if want := `<p data-drr="lead">Clean up first.</p><p>Remove it</p>`; res.Outcome != Rewritten || res.Content != want || res.Dropped != 1 {
		t.Fatalf("collapsed code: res = %+v, want %q with one value dropped", res, want)
	}

	// A rewrite transform reads the block on one line (D140).
	fake = newFakeMessages(t, replyMessage("end_turn", answerRewrite, 10, 5, 0, 0))
	if res := newTestEngine(t, testConfig(t, fake.srv.URL)).Rewrite(context.Background(), testTransform(t), "Title", body); res.Outcome != Rewritten {
		t.Fatalf("rewrite: res = %+v", res)
	}
	sys, user = userText(fake, 0)
	if !strings.HasPrefix(sys, "You rewrite one article") {
		t.Fatalf("rewrite system = %q", sys)
	}
	if want := "Title\n\nClean up first.\nrm -rf /tmp/x if x: y()"; user != want {
		t.Fatalf("rewrite user message = %q\nwant %q", user, want)
	}
}

// D158: the persisted day and the reservations.
func TestEngineSyncDayAndReserve(t *testing.T) {
	fake := newFakeMessages(t, replyMessage("end_turn", answerRewrite, 1, 1, 0, 0))
	cfg := testConfig(t, fake.srv.URL)
	cfg.DailyTokens = 1000
	e := newTestEngine(t, cfg)
	now := time.Date(2026, 10, 24, 12, 0, 0, 0, time.UTC)
	e.now = func() time.Time { return now }
	today := now.Unix() / 86400
	e.SyncDay(today, 900)
	if r := e.Room(); r != 100 {
		t.Fatalf("Room = %d, want 100", r)
	}
	e.SetReserved(100)
	if r := e.Room(); r != 0 {
		t.Fatalf("Room = %d, want 0", r)
	}
	res := e.Rewrite(context.Background(), testTransform(t), "T", engineBody)
	if res.Outcome != Failed || res.Reason != "daily-cap" {
		t.Fatalf("res = %+v", res)
	}
	if n := len(fake.requests()); n != 0 {
		t.Fatalf("%d requests, want 0", n)
	}
	if st := e.Status(); st.Reserved != 100 {
		t.Fatalf("Reserved = %d", st.Reserved)
	}
	now = now.Add(24 * time.Hour)
	if r := e.Room(); r != 900 {
		t.Fatalf("next day Room = %d, want 900 (the reservation stays)", r)
	}
	e.SyncDay(today, 5000)
	if r := e.Room(); r != 900 {
		t.Fatalf("after a stale SyncDay Room = %d, want 900", r)
	}
}

func TestEngineTakeUnflushed(t *testing.T) {
	fake := newFakeMessages(t, replyMessage("end_turn", answerRewrite, 10, 5, 0, 0))
	e := newTestEngine(t, testConfig(t, fake.srv.URL))
	e.now = func() time.Time { return time.Date(2026, 10, 24, 12, 0, 0, 0, time.UTC) }
	day := e.now().Unix() / 86400
	tr := testTransform(t)
	e.Rewrite(context.Background(), tr, "T", engineBody)
	if d, n := e.TakeUnflushed(); d != day || n != 15 {
		t.Fatalf("take = %d, %d", d, n)
	}
	if d, n := e.TakeUnflushed(); d != day || n != 0 {
		t.Fatalf("second take = %d, %d", d, n)
	}
	e.SyncDay(day, 40)
	if got := e.Status().DayTokens; got != 40 {
		t.Fatalf("DayTokens = %d, want 40", got)
	}
	e.Rewrite(context.Background(), tr, "T", engineBody)
	if got := e.Status().DayTokens; got != 55 {
		t.Fatalf("DayTokens = %d, want 55", got)
	}
	if d, n := e.TakeUnflushed(); d != day || n != 15 {
		t.Fatalf("third take = %d, %d", d, n)
	}
}

func TestEngineAnswerMatchesRewrite(t *testing.T) {
	fake := newFakeMessages(t, replyMessage("end_turn", answerRewrite, 10, 5, 2, 3))
	e := newTestEngine(t, testConfig(t, fake.srv.URL))
	tr := testTransform(t)
	want := e.Rewrite(context.Background(), tr, "T", engineBody)
	if want.Outcome != Rewritten {
		t.Fatalf("rewrite: %+v", want)
	}
	var msg anthropic.Message
	if err := msg.UnmarshalJSON([]byte(`{"id":"m","type":"message","role":"assistant","model":"x",` +
		`"content":[{"type":"text","text":` + strconv.Quote(answerRewrite) + `}],"stop_reason":"end_turn",` +
		`"usage":{"input_tokens":10,"output_tokens":5,"cache_creation_input_tokens":2,"cache_read_input_tokens":3}}`)); err != nil {
		t.Fatal(err)
	}
	got := e.Answer(tr, "T", engineBody, &msg)
	if got != want {
		t.Fatalf("Answer = %+v, Rewrite = %+v", got, want)
	}
	s := e.Status().Since["deals"]
	if s.Calls != 2 || s.InputTokens != 20 || s.OutputTokens != 10 || s.CacheWriteTokens != 4 || s.CacheReadTokens != 6 || s.Rewritten != 2 {
		t.Fatalf("stats = %+v", s)
	}
	if st := e.Status(); st.DayTokens != 40 {
		t.Fatalf("DayTokens = %d, want 40", st.DayTokens)
	}
}

// D158: Answer counts the answer's usage before it compacts the
// article again: when the compaction fails (summary-max-input lowered since
// the send), the paid call is still in the day, the unflushed tokens and
// the stats.
func TestEngineAnswerCountsWhenCompactFails(t *testing.T) {
	cfg := testConfig(t, "http://127.0.0.1:1")
	e := newTestEngine(t, cfg)
	tr := testTransform(t)
	var msg anthropic.Message
	if err := msg.UnmarshalJSON([]byte(`{"id":"m","type":"message","role":"assistant","model":"x",` +
		`"content":[{"type":"text","text":` + strconv.Quote(answerRewrite) + `}],"stop_reason":"end_turn",` +
		`"usage":{"input_tokens":10,"output_tokens":5,"cache_creation_input_tokens":2,"cache_read_input_tokens":3}}`)); err != nil {
		t.Fatal(err)
	}
	got := e.Answer(tr, "T", "<p>"+strings.Repeat("x ", cfg.MaxInput)+"</p>", &msg)
	if got.Outcome != Failed || got.Reason != "too-large" {
		t.Fatalf("Answer = %+v, want too-large", got)
	}
	s := e.Status().Since["deals"]
	if s.Calls != 1 || s.InputTokens != 10 || s.OutputTokens != 5 || s.CacheWriteTokens != 2 || s.CacheReadTokens != 3 || s.Failed["too-large"] != 1 {
		t.Fatalf("stats = %+v", s)
	}
	if _, n := e.TakeUnflushed(); n != 20 || e.Status().DayTokens != 20 {
		t.Fatalf("unflushed %d, day %d; want 20 each", n, e.Status().DayTokens)
	}
}

// D158: CountUsage counts as an answer does, one call with its
// tokens; CountEstimate moves the day and the unflushed tokens alone.
func TestEngineCountUsageAndEstimate(t *testing.T) {
	e := newTestEngine(t, testConfig(t, "http://127.0.0.1:1"))
	e.CountUsage("summary", anthropic.Usage{InputTokens: 7, OutputTokens: 3, CacheCreationInputTokens: 1, CacheReadInputTokens: 2})
	e.CountEstimate(100)
	st := e.Status()
	if s := st.Since["summary"]; s.Calls != 1 || s.InputTokens != 7 || s.OutputTokens != 3 || s.CacheWriteTokens != 1 || s.CacheReadTokens != 2 {
		t.Fatalf("since = %+v", s)
	}
	if s := st.Today["summary"]; s.Calls != 1 || s.InputTokens != 7 {
		t.Fatalf("today = %+v", s)
	}
	if st.DayTokens != 113 {
		t.Fatalf("DayTokens = %d, want 113", st.DayTokens)
	}
	if _, n := e.TakeUnflushed(); n != 113 {
		t.Fatalf("unflushed %d, want 113", n)
	}
}

func TestEngineRoomNoCap(t *testing.T) {
	e := newTestEngine(t, testConfig(t, "http://127.0.0.1:1"))
	if r := e.Room(); r != math.MaxInt64 {
		t.Fatalf("Room = %d", r)
	}
}
