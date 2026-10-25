// D158: tests for the batch calls. An httptest.Server answers like
// the Message Batches API; no test reaches the real one.
package aitx

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"drr/internal/jsonx"
)

func batchJSON(status string) map[string]any {
	return map[string]any{
		"id": "msgbatch_1", "type": "message_batch", "processing_status": status,
		"request_counts": map[string]any{"processing": 0, "succeeded": 0, "errored": 0, "canceled": 0, "expired": 0},
		"created_at":     "2026-10-25T00:00:00Z", "expires_at": "2026-10-26T00:00:00Z",
		"ended_at": nil, "archived_at": nil, "cancel_initiated_at": nil, "results_url": nil,
	}
}

func msgObject(text string) map[string]any {
	return map[string]any{
		"id": "msg_b", "type": "message", "role": "assistant", "model": "claude-haiku-5-5",
		"content":     []any{map[string]any{"type": "text", "text": text}},
		"stop_reason": "end_turn", "stop_sequence": nil,
		"usage": map[string]any{"input_tokens": 1, "output_tokens": 1,
			"cache_creation_input_tokens": 0, "cache_read_input_tokens": 0},
	}
}

func jsonLine(t *testing.T, v any) string {
	t.Helper()
	b, err := jsonx.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b) + "\n"
}

// batchRoutes serves the four batch routes plus POST /v1/messages (Rewrite).
func batchRoutes(results string, getStatus int, createStatus int) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/batches":
			if createStatus != 0 {
				replyAPIError(createStatus)(w, r)
				return
			}
			writeJSON(w, http.StatusOK, batchJSON("in_progress"))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/messages/batches/msgbatch_1":
			if getStatus != 0 {
				replyAPIError(getStatus)(w, r)
				return
			}
			writeJSON(w, http.StatusOK, batchJSON("ended"))
		case r.Method == http.MethodGet && r.URL.Path == "/v1/messages/batches/msgbatch_1/results":
			w.Header().Set("Content-Type", "application/x-jsonl")
			_, _ = w.Write([]byte(results))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/batches/msgbatch_1/cancel":
			writeJSON(w, http.StatusOK, batchJSON("canceling"))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages":
			replyMessage("end_turn", answerRewrite, 1, 1, 0, 0)(w, r)
		default:
			http.NotFound(w, r)
		}
	}
}

func TestBatchRequestIsRewritesRequest(t *testing.T) {
	fake := newFakeMessages(t, batchRoutes("", 0, 0))
	e := newTestEngine(t, testConfig(t, fake.srv.URL))
	tr := testTransform(t)
	ctx := context.Background()

	if res := e.Rewrite(ctx, tr, "Title", engineBody); res.Outcome != Rewritten {
		t.Fatalf("res = %+v", res)
	}
	br, err := e.BatchRequest(tr, "a0", "Title", engineBody)
	if err != nil {
		t.Fatal(err)
	}
	if br.Estimate <= 2000 || br.Size <= 1024 {
		t.Fatalf("estimate %d, size %d", br.Estimate, br.Size)
	}
	id, err := e.SendBatch(ctx, []BatchRequest{br})
	if err != nil || id != "msgbatch_1" {
		t.Fatalf("id %q err %v", id, err)
	}
	var live, batch map[string]any
	for _, r := range fake.requests() {
		switch {
		case len(live) == 0 && !strings.Contains(string(r.body), "custom_id"):
			if err := jsonx.Unmarshal(r.body, &live); err != nil {
				t.Fatal(err)
			}
		case strings.Contains(string(r.body), "custom_id"):
			if err := jsonx.Unmarshal(r.body, &batch); err != nil {
				t.Fatal(err)
			}
		}
	}
	reqs, _ := batch["requests"].([]any)
	if len(reqs) != 1 {
		t.Fatalf("batch body %v", batch)
	}
	first := reqs[0].(map[string]any)
	if first["custom_id"] != "a0" {
		t.Fatalf("custom_id %v", first["custom_id"])
	}
	params := first["params"].(map[string]any)
	if stream, ok := live["stream"]; ok && stream == nil {
		delete(live, "stream")
	}
	if !jsonEqual(t, params, live) {
		t.Fatalf("batch params differ from the live call\nbatch: %v\nlive:  %v", params, live)
	}
}

func jsonEqual(t *testing.T, a, b any) bool {
	t.Helper()
	x, err1 := jsonx.Marshal(a)
	y, err2 := jsonx.Marshal(b)
	if err1 != nil || err2 != nil {
		t.Fatal(err1, err2)
	}
	var xa, ya any
	if err := jsonx.Unmarshal(x, &xa); err != nil {
		t.Fatal(err)
	}
	if err := jsonx.Unmarshal(y, &ya); err != nil {
		t.Fatal(err)
	}
	xs, _ := jsonx.Marshal(xa)
	ys, _ := jsonx.Marshal(ya)
	return string(xs) == string(ys)
}

func TestSendBatchAndResults(t *testing.T) {
	results := jsonLine(t, map[string]any{"custom_id": "a3", "result": map[string]any{"type": "succeeded", "message": msgObject("hi")}}) +
		jsonLine(t, map[string]any{"custom_id": "a1", "result": map[string]any{"type": "errored", "error": map[string]any{
			"type": "error", "error": map[string]any{"type": "invalid_request_error", "message": "bad"}}}}) +
		jsonLine(t, map[string]any{"custom_id": "a2", "result": map[string]any{"type": "expired"}}) +
		jsonLine(t, map[string]any{"custom_id": "a0", "result": map[string]any{"type": "canceled"}})
	fake := newFakeMessages(t, batchRoutes(results, 0, 0))
	e := newTestEngine(t, testConfig(t, fake.srv.URL))
	ctx := context.Background()

	br, err := e.BatchRequest(testTransform(t), "a0", "Title", engineBody)
	if err != nil {
		t.Fatal(err)
	}
	id, err := e.SendBatch(ctx, []BatchRequest{br})
	if err != nil || id != "msgbatch_1" {
		t.Fatalf("id %q err %v", id, err)
	}
	if ended, err := e.BatchEnded(ctx, id); err != nil || !ended {
		t.Fatalf("ended %v err %v", ended, err)
	}
	got := map[string]BatchResult{}
	var order []string
	err = e.BatchResults(ctx, id, func(r BatchResult) error {
		got[r.CustomID] = r
		order = append(order, r.CustomID)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(order, ",") != "a3,a1,a2,a0" {
		t.Fatalf("order %v", order)
	}
	for id, want := range map[string]string{"a3": "", "a1": "errored", "a2": "expired", "a0": "canceled"} {
		r := got[id]
		if r.Failure != want || (r.Message != nil) != (id == "a3") {
			t.Fatalf("%s: %+v", id, r)
		}
	}
	if err := got["a1"].Err; err == nil || !strings.Contains(err.Error(), "invalid_request_error") || !strings.Contains(err.Error(), "bad") {
		t.Fatalf("a1 err = %v", err)
	}
	if err := e.CancelBatch(ctx, id); err != nil {
		t.Fatal(err)
	}
}

func TestBatchEndedGone(t *testing.T) {
	fake := newFakeMessages(t, batchRoutes("", http.StatusNotFound, 0))
	e := newTestEngine(t, testConfig(t, fake.srv.URL))
	_, err := e.BatchEnded(context.Background(), "msgbatch_1")
	if !errors.Is(err, ErrBatchGone) || e.Stopped() {
		t.Fatalf("err %v stopped %v", err, e.Stopped())
	}
	if err := e.CancelBatch(context.Background(), "msgbatch_x"); !errors.Is(err, ErrBatchGone) || e.Stopped() {
		t.Fatalf("cancel err %v stopped %v", err, e.Stopped())
	}
	if err := e.BatchResults(context.Background(), "msgbatch_x", func(BatchResult) error { return nil }); !errors.Is(err, ErrBatchGone) || e.Stopped() {
		t.Fatalf("results err %v stopped %v", err, e.Stopped())
	}
}

func TestSendBatchConfigStops(t *testing.T) {
	fake := newFakeMessages(t, batchRoutes("", 0, http.StatusUnauthorized))
	e := newTestEngine(t, testConfig(t, fake.srv.URL))
	br, err := e.BatchRequest(testTransform(t), "a0", "Title", engineBody)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.SendBatch(context.Background(), []BatchRequest{br}); err == nil || !e.Stopped() {
		t.Fatalf("err %v stopped %v", err, e.Stopped())
	}
}

func TestBatchResultsStreamError(t *testing.T) {
	good := jsonLine(t, map[string]any{"custom_id": "a0", "result": map[string]any{"type": "expired"}})
	fake := newFakeMessages(t, batchRoutes(good+`{"custom_id":"a1","result":{"type":"succ`, 0, 0))
	e := newTestEngine(t, testConfig(t, fake.srv.URL))
	var seen []string
	err := e.BatchResults(context.Background(), "msgbatch_1", func(r BatchResult) error {
		seen = append(seen, r.CustomID)
		return nil
	})
	if err == nil {
		t.Fatal("a cut stream gave no error")
	}
	if len(seen) != 0 {
		t.Fatalf("seen %v", seen)
	}
}

// D158: a result of a type this client does not know is that
// request's failure, ResultUnknown, and the results around it still read.
func TestBatchResultsUnknownType(t *testing.T) {
	results := jsonLine(t, map[string]any{"custom_id": "a0", "result": map[string]any{"type": "expired"}}) +
		jsonLine(t, map[string]any{"custom_id": "a1", "result": map[string]any{"type": "deferred"}}) +
		jsonLine(t, map[string]any{"custom_id": "a2", "result": map[string]any{"type": "succeeded", "message": msgObject("hi")}})
	fake := newFakeMessages(t, batchRoutes(results, 0, 0))
	e := newTestEngine(t, testConfig(t, fake.srv.URL))
	var got []BatchResult
	err := e.BatchResults(context.Background(), "msgbatch_1", func(r BatchResult) error {
		got = append(got, r)
		return nil
	})
	if err != nil || len(got) != 3 {
		t.Fatalf("err %v, %d results", err, len(got))
	}
	if r := got[1]; r.CustomID != "a1" || r.Failure != ResultUnknown || r.Message != nil ||
		r.Err == nil || !strings.Contains(r.Err.Error(), `"deferred"`) {
		t.Fatalf("a1: %+v", r)
	}
	if got[0].Failure != "expired" || got[2].Message == nil {
		t.Fatalf("around it: %+v, %+v", got[0], got[2])
	}
}

// D158: the deadline covers the download, not each's work.
func TestBatchResultsDeadlineSparesEach(t *testing.T) {
	old := batchCallTimeout
	batchCallTimeout = 100 * time.Millisecond
	t.Cleanup(func() { batchCallTimeout = old })
	results := jsonLine(t, map[string]any{"custom_id": "a0", "result": map[string]any{"type": "expired"}}) +
		jsonLine(t, map[string]any{"custom_id": "a1", "result": map[string]any{"type": "canceled"}})
	fake := newFakeMessages(t, batchRoutes(results, 0, 0))
	e := newTestEngine(t, testConfig(t, fake.srv.URL))
	n := 0
	err := e.BatchResults(context.Background(), "msgbatch_1", func(BatchResult) error {
		n++
		time.Sleep(150 * time.Millisecond)
		return nil
	})
	if err != nil || n != 2 {
		t.Fatalf("n %d err %v", n, err)
	}
}

func TestBatchRequestTooLarge(t *testing.T) {
	fake := newFakeMessages(t, batchRoutes("", 0, 0))
	cfg := testConfig(t, fake.srv.URL)
	e := newTestEngine(t, cfg)
	tr := testTransform(t)
	_, err := e.BatchRequest(tr, "a0", "Title", "<p>"+strings.Repeat("x ", cfg.MaxInput)+"</p>")
	var f *Failure
	if !errors.As(err, &f) || f.Reason != "too-large" {
		t.Fatalf("err %v", err)
	}
	if n := e.Status().Today[tr.Name].Failed["too-large"]; n != 1 {
		t.Fatalf("Failed = %d", n)
	}
	if len(fake.requests()) != 0 {
		t.Fatal("a request was sent")
	}
}
