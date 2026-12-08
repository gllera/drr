// D159: tests for a digest's answer and its calls. An
// httptest.Server answers like the Messages and Message Batches APIs; no
// test reaches the real one.
package aitx

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/anthropics/anthropic-sdk-go"

	"drr/internal/jsonx"
)

// digestTestSpec has a required and an optional top-level ref, and a list
// whose items hold a required and an optional one.
const digestTestSpec = `use: digest
prompt: Write the digest.
fields:
  top: text
  lead: ref
  pick: ref?
  stories:
    list:
      claim: text
      ref: ref
      also: ref?
template: |
  <p>{{.top}}</p><a data-drr="lead" href="{{.lead.href}}">{{.lead.title}}</a>{{range .stories}}
  <h3>{{.claim}}</h3><a href="{{.ref.href}}">{{.ref.title}}</a> <span>{{.ref.feed}}</span> <a href="{{.ref.link}}">src</a>{{with .also}} <a href="{{.href}}">{{.title}}</a>{{end}}{{end}}
title: '{{.top}} · {{.date}} ({{.count}})'
`

func digestTransform(t *testing.T, spec string) *Transform {
	t.Helper()
	tr, err := Parse("digest", []byte(spec))
	if err != nil {
		t.Fatal(err)
	}
	return tr
}

// digestWindow is a 3-article window; the first article's id is 0, a valid
// id (D5, D42).
func digestWindow(t *testing.T) *Window {
	t.Helper()
	w, err := ComposeWindow("Spanish", "2026-10-25", []WindowArticle{
		{ID: 0, Feed: "Feed Zero", Title: "Story zero", Link: "https://example.com/0", Text: "zero"},
		{ID: 41, Feed: "Feed One", Title: "Story one", Link: "https://example.com/41", Text: "one"},
		{ID: 1007, Feed: "Feed Two", Title: "Story two", Link: "https://example.com/1007", Text: "two"},
	}, 0)
	if err != nil {
		t.Fatal(err)
	}
	return w
}

const digestAnswer = `{"top":"Lead","lead":3,"pick":null,"stories":[` +
	`{"claim":"Claim three","ref":3,"also":1},{"claim":"Claim one","ref":1,"also":null}]}`

func TestApplyDigestRendersRefs(t *testing.T) {
	ed, err := digestTransform(t, digestTestSpec).ApplyDigest(digestWindow(t), []byte(digestAnswer))
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`<a data-drr="lead" href="./#1007">Story two</a>`,
		`<h3>Claim three</h3><a href="./#1007">Story two</a> <span>Feed Two</span> <a href="https://example.com/1007">src</a> <a href="./#0">Story zero</a>`,
		`<h3>Claim one</h3><a href="./#0">Story zero</a> <span>Feed Zero</span> <a href="https://example.com/0">src</a>`,
	} {
		if !strings.Contains(ed.HTML, want) {
			t.Errorf("HTML lacks %q:\n%s", want, ed.HTML)
		}
	}
	if strings.Contains(ed.HTML, "Story one") || ed.HTML != strings.TrimSpace(ed.HTML) {
		t.Errorf("HTML:\n%q", ed.HTML)
	}
	if want := []int64{1007, 0}; !reflect.DeepEqual(ed.Refs, want) {
		t.Fatalf("Refs = %v, want %v", ed.Refs, want)
	}
	if ed.Title != "Lead · 2026-10-25 (3)" {
		t.Fatalf("Title = %q", ed.Title)
	}

	// Without a title template, and with one that renders nothing, the
	// title is the default.
	noTitle := strings.Replace(digestTestSpec, "title: '{{.top}} · {{.date}} ({{.count}})'\n", "", 1)
	blankTitle := strings.Replace(digestTestSpec, "title: '{{.top}} · {{.date}} ({{.count}})'", `title: '{{if eq .top "Lead"}} {{else}}x{{end}}'`, 1)
	for name, spec := range map[string]string{"none": noTitle, "blank": blankTitle} {
		if spec == digestTestSpec {
			t.Fatalf("%s: the replace missed", name)
		}
		ed, err := digestTransform(t, spec).ApplyDigest(digestWindow(t), []byte(digestAnswer))
		if err != nil || ed.Title != "Digest — 2026-10-25" {
			t.Fatalf("%s: title %q err %v", name, ed.Title, err)
		}
	}
}

// The body template sees the edition's date and article count, as the title
// template does: they are a digest's reserved names, and a body naming them
// passes its dry run at transform set (D159).
func TestApplyDigestBodySeesDateAndCount(t *testing.T) {
	tr := digestTransform(t, "use: digest\nprompt: p\nfields:\n  top: text\n"+
		"template: '<p>{{.date}} · {{.count}}: {{.top}}</p>'\ntitle: '{{.top}} {{.date}}'\n")
	ed, err := tr.ApplyDigest(digestWindow(t), []byte(`{"top":"T"}`))
	if err != nil {
		t.Fatal(err)
	}
	if ed.HTML != "<p>2026-10-25 · 3: T</p>" || ed.Title != "T 2026-10-25" {
		t.Fatalf("HTML %q, title %q", ed.HTML, ed.Title)
	}
}

// Any ref that does not name one of the window's articles rejects the whole
// answer, at the top or in a list, as does a null required ref: null is
// never read as an article (D159).
func TestApplyDigestRejectsBadRefs(t *testing.T) {
	tr, w := digestTransform(t, digestTestSpec), digestWindow(t)
	answer := func(lead, story, also string) string {
		return `{"top":"Lead","lead":` + lead + `,"pick":null,"stories":[` +
			`{"claim":"a","ref":1,"also":null},{"claim":"b","ref":` + story + `,"also":` + also + `}]}`
	}
	for name, a := range map[string]string{
		"0":                  answer("0", "2", "null"),
		"N+1":                answer("4", "2", "null"),
		"-1":                 answer("-1", "2", "null"),
		`"2"`:                answer(`"2"`, "2", "null"),
		"1.5":                answer("1.5", "2", "null"),
		"true":               answer("true", "2", "null"),
		"null required":      answer("null", "2", "null"),
		"list ref 9":         answer("1", "9", "null"),
		"list ref null":      answer("1", "null", "null"),
		"list optional ref":  answer("1", "2", "0"),
		"top optional ref 4": `{"top":"Lead","lead":1,"pick":4,"stories":[]}`,
	} {
		ed, err := tr.ApplyDigest(w, []byte(a))
		if reason(err) != "unknown-id" || !reflect.DeepEqual(ed, Edition{}) {
			t.Errorf("%s: edition %+v, err %v; want unknown-id", name, ed, err)
		}
	}
	// The failure names the value, cut short.
	_, err := tr.ApplyDigest(w, []byte(answer(strconv.Quote(strings.Repeat("x", 500)), "2", "null")))
	if err == nil || len(err.Error()) > 300 || !strings.Contains(err.Error(), `"xxx`) {
		t.Fatalf("err = %v", err)
	}
	// The valid edge values pass.
	if _, err := tr.ApplyDigest(w, []byte(answer("3", "1", "3"))); err != nil {
		t.Fatalf("refs 1 and 3: %v", err)
	}
}

// A required text, at the top or in a list item, that is blank or null is
// the failure "empty": strict, as a rewrite is, so the whole answer goes
// (D159).
func TestApplyDigestBlankRequiredText(t *testing.T) {
	tr, w := digestTransform(t, digestTestSpec), digestWindow(t)
	for name, a := range map[string]string{
		"top empty":      `{"top":"","lead":1,"pick":null,"stories":[]}`,
		"top blank":      `{"top":" \n\t","lead":1,"pick":null,"stories":[]}`,
		"top null":       `{"top":null,"lead":1,"pick":null,"stories":[]}`,
		"claim blank":    `{"top":"Lead","lead":1,"pick":null,"stories":[{"claim":"  ","ref":1,"also":null}]}`,
		"claim null":     `{"top":"Lead","lead":1,"pick":null,"stories":[{"claim":null,"ref":1,"also":null}]}`,
		"second claim":   `{"top":"Lead","lead":1,"pick":null,"stories":[{"claim":"ok","ref":1,"also":null},{"claim":"","ref":2,"also":null}]}`,
		"empty template": `{"top":"Lead","lead":1,"pick":null,"stories":[]}`,
	} {
		tr := tr
		if name == "empty template" {
			tr = digestTransform(t, "use: digest\nprompt: p\nfields:\n  top: text\n  lead: ref\n  pick: ref?\n  stories:\n    list:\n      claim: text\n      ref: ref\n      also: ref?\ntemplate: '{{range .stories}}{{.claim}}{{end}} '\n")
		}
		ed, err := tr.ApplyDigest(w, []byte(a))
		if reason(err) != "empty" || !reflect.DeepEqual(ed, Edition{}) {
			t.Errorf("%s: edition %+v, err %v; want empty", name, ed, err)
		}
	}
	// An optional text may be blank or null.
	opt := digestTransform(t, "use: digest\nprompt: p\nfields:\n  top: text\n  note: text?\ntemplate: '{{.top}}{{with .note}}[{{.}}]{{end}}'\n")
	for _, note := range []string{`null`, `""`, `" "`} {
		if ed, err := opt.ApplyDigest(w, []byte(`{"top":"T","note":`+note+`}`)); err != nil || !strings.HasPrefix(ed.HTML, "T") {
			t.Errorf("note %s: %+v %v", note, ed, err)
		}
	}
}

// Malformed JSON or a value that does not match the declaration is
// bad-answer; a template that fails on the answer is template.
func TestApplyDigestBadShapeAndTemplate(t *testing.T) {
	tr, w := digestTransform(t, digestTestSpec), digestWindow(t)
	for name, a := range map[string]string{
		"not JSON":         `nope`,
		"null":             `null`,
		"array":            `[]`,
		"missing member":   `{"top":"Lead","lead":1,"pick":null}`,
		"extra member":     `{"top":"Lead","lead":1,"pick":null,"stories":[],"keep":false}`,
		"renamed member":   `{"top":"Lead","lead":1,"pick":null,"story":[]}`,
		"text a number":    `{"top":5,"lead":1,"pick":null,"stories":[]}`,
		"list null":        `{"top":"Lead","lead":1,"pick":null,"stories":null}`,
		"list an object":   `{"top":"Lead","lead":1,"pick":null,"stories":{}}`,
		"item not object":  `{"top":"Lead","lead":1,"pick":null,"stories":["x"]}`,
		"item extra field": `{"top":"Lead","lead":1,"pick":null,"stories":[{"claim":"a","ref":1,"also":null,"x":1}]}`,
		"item missing":     `{"top":"Lead","lead":1,"pick":null,"stories":[{"claim":"a","ref":1}]}`,
		"item renamed":     `{"top":"Lead","lead":1,"pick":null,"stories":[{"claim":"a","ref":1,"alsoo":null}]}`,
	} {
		ed, err := tr.ApplyDigest(w, []byte(a))
		if reason(err) != "bad-answer" || !reflect.DeepEqual(ed, Edition{}) {
			t.Errorf("%s: edition %+v, err %v; want bad-answer", name, ed, err)
		}
	}
	b := digestTransform(t, "use: digest\nprompt: p\nfields:\n  ok: bool\n  maybe: bool?\ntemplate: '{{.ok}}{{with .maybe}}!{{end}}'\n")
	for _, a := range []string{`{"ok":null,"maybe":null}`, `{"ok":"true","maybe":null}`, `{"ok":true,"maybe":1}`} {
		if _, err := b.ApplyDigest(w, []byte(a)); reason(err) != "bad-answer" {
			t.Errorf("%s: err %v; want bad-answer", a, err)
		}
	}
	if ed, err := b.ApplyDigest(w, []byte(`{"ok":true,"maybe":null}`)); err != nil || ed.HTML != "true" {
		t.Errorf("bools: %+v %v", ed, err)
	}

	// A template that cannot run on this answer: the dry runs pass ("x"),
	// the answer's value reaches the missing key.
	// Both failures read the same way, naming the template that failed.
	for name, spec := range map[string]string{
		"body":  "use: digest\nprompt: p\nfields:\n  top: text\ntemplate: '{{if eq .top \"boom\"}}{{.nope}}{{end}}{{.top}}'\n",
		"title": "use: digest\nprompt: p\nfields:\n  top: text\ntemplate: '{{.top}}'\ntitle: '{{if eq .top \"boom\"}}{{.nope}}{{end}}{{.top}}'\n",
	} {
		ed, err := digestTransform(t, spec).ApplyDigest(w, []byte(`{"top":"boom"}`))
		if reason(err) != "template" || !reflect.DeepEqual(ed, Edition{}) || !strings.HasPrefix(err.Error(), "aitx: template: "+name+": ") {
			t.Errorf("%s: edition %+v, err %v; want template", name, ed, err)
		}
	}

	// A transform of another use is no digest.
	if _, err := testTransform(t).ApplyDigest(w, []byte(`{"name":"x"}`)); reason(err) != "bad-answer" {
		t.Errorf("a rewrite: err %v; want bad-answer", err)
	}
}

// quietLogs keeps a stop's log line out of the test's output.
func quietLogs(t *testing.T) {
	prev := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
	t.Cleanup(func() { slog.SetDefault(prev) })
}

// digestRoutes serves batch creation and the live Messages call, which
// answers with answer.
func digestRoutes(answer string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/batches":
			writeJSON(w, http.StatusOK, batchJSON("in_progress"))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages":
			replyMessage("end_turn", answer, 100, 20, 0, 0)(w, r)
		default:
			http.NotFound(w, r)
		}
	}
}

// digestMessage is a message as a batch result carries it.
func digestMessage(t *testing.T, stop, text string) *anthropic.Message {
	t.Helper()
	var msg anthropic.Message
	if err := msg.UnmarshalJSON([]byte(`{"id":"m","type":"message","role":"assistant","model":"x",` +
		`"content":[{"type":"text","text":` + strconv.Quote(text) + `}],"stop_reason":"` + stop + `",` +
		`"usage":{"input_tokens":100,"output_tokens":20,"cache_creation_input_tokens":4,"cache_read_input_tokens":6}}`)); err != nil {
		t.Fatal(err)
	}
	return &msg
}

// The digest's request is the one build makes, with the window's text as
// the user message: the digest preamble and the prompt as the cached system
// block, the schema as the output format; the batch's params and the live
// call's are the same. Its answer gives the edition and is counted
// (D159).
func TestDigestRequestAndAnswerFakeAPI(t *testing.T) {
	fake := newFakeMessages(t, digestRoutes(digestAnswer))
	cfg := testConfig(t, fake.srv.URL)
	cfg.Thinking = "adaptive"
	e := newTestEngine(t, cfg)
	tr, w := digestTransform(t, digestTestSpec), digestWindow(t)

	br, err := e.DigestRequest(tr, "d7", w)
	if err != nil {
		t.Fatal(err)
	}
	schema, _ := jsonx.Marshal(tr.Schema())
	if wantEst := int64(len(tr.System())+len(w.Text()))/3 + 2000; br.Estimate != wantEst || br.CustomID != "d7" {
		t.Fatalf("estimate %d (want %d), custom id %q", br.Estimate, wantEst, br.CustomID)
	}
	if wantSize := len(tr.System()) + len(w.Text()) + len(schema) + 1024; br.Size != wantSize {
		t.Fatalf("size %d, want %d", br.Size, wantSize)
	}
	if id, err := e.SendBatch(context.Background(), []BatchRequest{br}); err != nil || id != "msgbatch_1" {
		t.Fatalf("id %q err %v", id, err)
	}
	live, failure := e.Digest(context.Background(), tr, w)
	if failure != nil {
		t.Fatal(failure)
	}

	reqs := fake.requests()
	if len(reqs) != 2 {
		t.Fatalf("%d requests, want 2", len(reqs))
	}
	var batch, call map[string]any
	if err := jsonx.Unmarshal(reqs[0].body, &batch); err != nil {
		t.Fatal(err)
	}
	if err := jsonx.Unmarshal(reqs[1].body, &call); err != nil {
		t.Fatal(err)
	}
	items, _ := batch["requests"].([]any)
	if len(items) != 1 || items[0].(map[string]any)["custom_id"] != "d7" {
		t.Fatalf("batch body %v", batch)
	}
	params := items[0].(map[string]any)["params"].(map[string]any)
	sys := params["system"].([]any)
	blk := sys[0].(map[string]any)
	if len(sys) != 1 || blk["text"] != digestPreamble+"Write the digest." ||
		blk["cache_control"].(map[string]any)["type"] != "ephemeral" {
		t.Fatalf("system = %v", params["system"])
	}
	msgs := params["messages"].([]any)
	m := msgs[0].(map[string]any)
	parts := m["content"].([]any)
	if len(msgs) != 1 || m["role"] != "user" || len(parts) != 1 || parts[0].(map[string]any)["text"] != w.Text() {
		t.Fatalf("messages = %v, want the window's text", params["messages"])
	}
	oc := params["output_config"].(map[string]any)
	if !jsonEqual(t, oc["format"], map[string]any{"type": "json_schema", "schema": tr.Schema()}) || oc["effort"] != "low" {
		t.Fatalf("output_config = %v", oc)
	}
	if th := params["thinking"].(map[string]any); th["type"] != "adaptive" {
		t.Fatalf("thinking = %v", th)
	}
	if !jsonEqual(t, params, call) {
		t.Fatalf("batch params differ from the live call\nbatch: %v\nlive:  %v", params, call)
	}

	// The batch's answer, as a result carries it.
	ed, failure := e.AnswerDigest(tr, w, digestMessage(t, "end_turn", digestAnswer))
	if failure != nil {
		t.Fatal(failure)
	}
	if !reflect.DeepEqual(ed, live) || ed.Title != "Lead · 2026-10-25 (3)" || !reflect.DeepEqual(ed.Refs, []int64{1007, 0}) {
		t.Fatalf("answer %+v, live %+v", ed, live)
	}
	st := e.Status()
	want := TransformStats{Calls: 2, InputTokens: 200, OutputTokens: 40, CacheWriteTokens: 4, CacheReadTokens: 6, Rewritten: 2}
	if got := st.Since["digest"]; !reflect.DeepEqual(got, want) {
		t.Fatalf("stats = %+v, want %+v", got, want)
	}
	if st.DayTokens != 250 {
		t.Fatalf("DayTokens = %d, want 250", st.DayTokens)
	}
}

// AnswerDigest counts the usage first, then fails on the stop reason or the
// checks, each counted under its reason (D159).
func TestAnswerDigestFailures(t *testing.T) {
	tr, w := digestTransform(t, digestTestSpec), digestWindow(t)
	for _, c := range []struct{ stop, text, reason string }{
		{"refusal", "", "refusal"},
		{"max_tokens", `{"top":`, "max-tokens"},
		{"pause_turn", digestAnswer, "api"},
		{"end_turn", strings.Replace(digestAnswer, `"lead":3`, `"lead":4`, 1), "unknown-id"},
		{"end_turn", `{}`, "bad-answer"},
	} {
		t.Run(c.reason, func(t *testing.T) {
			e := newTestEngine(t, testConfig(t, "http://127.0.0.1:1"))
			ed, failure := e.AnswerDigest(tr, w, digestMessage(t, c.stop, c.text))
			if failure == nil || failure.Reason != c.reason || !reflect.DeepEqual(ed, Edition{}) {
				t.Fatalf("edition %+v, failure %v; want %s", ed, failure, c.reason)
			}
			if strings.Count(failure.Error(), "aitx: "+c.reason) != 1 {
				t.Errorf("error %q repeats its reason", failure.Error())
			}
			s := e.Status().Today["digest"]
			if s.Calls != 1 || s.InputTokens != 100 || s.Failed[c.reason] != 1 || s.Rewritten != 0 {
				t.Fatalf("stats = %+v", s)
			}
		})
	}
}

// The cap and a configuration stop refuse a digest's request, batch or
// live, before anything is sent, and count it (D159).
func TestDigestRequestCapAndStop(t *testing.T) {
	tr, w := digestTransform(t, digestTestSpec), digestWindow(t)
	check := func(t *testing.T, e *Engine, fake *fakeMessages, reason string) {
		t.Helper()
		_, err := e.DigestRequest(tr, "d1", w)
		var f *Failure
		if !errors.As(err, &f) || f.Reason != reason {
			t.Fatalf("DigestRequest err %v, want %s", err, reason)
		}
		if ed, failure := e.Digest(context.Background(), tr, w); failure == nil || failure.Reason != reason || !reflect.DeepEqual(ed, Edition{}) {
			t.Fatalf("Digest = %+v, %v; want %s", ed, failure, reason)
		}
		if n := len(fake.requests()); n != 0 {
			t.Fatalf("%d requests, want none", n)
		}
		if n := e.Status().Today["digest"].Failed[reason]; n != 2 {
			t.Fatalf("Failed[%s] = %d, want 2", reason, n)
		}
	}
	t.Run("cap", func(t *testing.T) {
		fake := newFakeMessages(t, digestRoutes(digestAnswer))
		cfg := testConfig(t, fake.srv.URL)
		cfg.DailyTokens = 1000
		e := newTestEngine(t, cfg)
		e.SetReserved(400)
		e.CountEstimate(600)
		check(t, e, fake, "daily-cap")
		e.SetReserved(0) // below the cap again: the request is built
		if _, err := e.DigestRequest(tr, "d1", w); err != nil {
			t.Fatalf("under the cap: %v", err)
		}
	})
	t.Run("stopped", func(t *testing.T) {
		quietLogs(t)
		fake := newFakeMessages(t, digestRoutes(digestAnswer))
		cfg := testConfig(t, fake.srv.URL)
		cfg.Model, cfg.Thinking = "claude-opus-5-5", "off"
		e := newTestEngine(t, cfg)
		if !e.Stopped() {
			t.Fatal("the engine is not stopped")
		}
		check(t, e, fake, "config")
	})
	t.Run("not a digest", func(t *testing.T) {
		fake := newFakeMessages(t, digestRoutes(digestAnswer))
		e := newTestEngine(t, testConfig(t, fake.srv.URL))
		if _, err := e.DigestRequest(testTransform(t), "d1", w); reason(err) != "bad-answer" {
			t.Fatalf("DigestRequest err %v", err)
		}
		if _, failure := e.Digest(context.Background(), testTransform(t), w); failure == nil || failure.Reason != "bad-answer" {
			t.Fatalf("Digest failure %v", failure)
		}
		if n := len(fake.requests()); n != 0 {
			t.Fatalf("%d requests, want none", n)
		}
	})
}

// The live call runs under the engine's timeout, and an API's refusal of
// the configuration stops the engine, as Rewrite's (D159).
func TestDigestLiveCallFailures(t *testing.T) {
	tr, w := digestTransform(t, digestTestSpec), digestWindow(t)
	t.Run("timeout", func(t *testing.T) {
		release := make(chan struct{})
		fake := newFakeMessages(t, func(_ http.ResponseWriter, r *http.Request) {
			select {
			case <-r.Context().Done():
			case <-release:
			}
		})
		t.Cleanup(func() { close(release) })
		cfg := testConfig(t, fake.srv.URL)
		cfg.Timeout = 50 * time.Millisecond
		e := newTestEngine(t, cfg)
		_, failure := e.Digest(context.Background(), tr, w)
		if failure == nil || failure.Reason != "timeout" || !errors.Is(failure, context.DeadlineExceeded) {
			t.Fatalf("failure %v", failure)
		}
		if n := e.Status().Today["digest"].Failed["timeout"]; n != 1 {
			t.Fatalf("Failed[timeout] = %d", n)
		}
		// The request was out, so its estimate counts (D159), and
		// replaces its hold (D234): nothing else is held.
		if st := e.Status(); st.DayTokens != estimate(tr, w.Text()) {
			t.Fatalf("day tokens %d, want the request's estimate %d", st.DayTokens, estimate(tr, w.Text()))
		}
		if e.live != 0 {
			t.Fatalf("%d tokens still held", e.live)
		}
	})
	t.Run("config", func(t *testing.T) {
		quietLogs(t)
		fake := newFakeMessages(t, replyAPIError(401))
		e := newTestEngine(t, testConfig(t, fake.srv.URL))
		if _, failure := e.Digest(context.Background(), tr, w); failure == nil || failure.Reason != "config" || !e.Stopped() {
			t.Fatalf("failure %v, stopped %v", failure, e.Stopped())
		}
	})
	t.Run("cancelled", func(t *testing.T) {
		fake := newFakeMessages(t, digestRoutes(digestAnswer))
		e := newTestEngine(t, testConfig(t, fake.srv.URL))
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		_, failure := e.Digest(ctx, tr, w)
		if failure == nil || !errors.Is(failure, context.Canceled) {
			t.Fatalf("failure %v", failure)
		}
		if n := len(e.Status().Today["digest"].Failed); n != 0 {
			t.Fatalf("a cancelled call was counted: %v", e.Status().Today["digest"].Failed)
		}
		if st := e.Status(); st.DayTokens != 0 {
			t.Fatalf("a call never sent counted %d tokens", st.DayTokens)
		}
	})
	// A caller that leaves once the request is out (the reader's Preview
	// timing out, its client gone) may still be billed for it: the
	// request's estimate, the one a batch of it reserves, counts against the
	// day, never zero, though not as a failure (D159).
	t.Run("cut after the send", func(t *testing.T) {
		arrived := make(chan struct{})
		fake := newFakeMessages(t, func(_ http.ResponseWriter, r *http.Request) {
			close(arrived)
			<-r.Context().Done() // blocks until the client cancels
		})
		e := newTestEngine(t, testConfig(t, fake.srv.URL))
		ctx, cancel := context.WithCancel(context.Background())
		go func() {
			<-arrived
			cancel()
		}()
		_, failure := e.Digest(ctx, tr, w)
		if failure == nil || !errors.Is(failure, context.Canceled) {
			t.Fatalf("failure %v", failure)
		}
		br, err := e.DigestRequest(tr, "d1", w)
		if err != nil {
			t.Fatal(err)
		}
		st := e.Status()
		if st.DayTokens != br.Estimate || br.Estimate <= 0 {
			t.Fatalf("day tokens %d, want the request's estimate %d", st.DayTokens, br.Estimate)
		}
		if s := st.Today["digest"]; len(s.Failed) != 0 || s.Calls != 0 {
			t.Fatalf("stats %+v: a cut call is neither a failure nor a counted call", s)
		}
	})
}
