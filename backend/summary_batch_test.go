package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"reflect"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/anthropics/anthropic-sdk-go"

	"drr/aitx"
	"drr/engine"
	"drr/internal/jsonx"
)

// D158: the batcher in drr serve sends the summary queue as Message
// Batches and writes each summary into its article's body when its batch
// ends, through real SQLite and an httptest.Server that answers like the
// Message Batches API (tests never reach the real one). The articles are ids
// 0 and up, so article 0's custom_id a0 round-trips.

// batchAPI is the Message Batches API: a create gets the next id
// (msgbatch_1, msgbatch_2, …) and starts in_progress; a test sets a batch's
// state ("ended"; "gone" for a 404 on everything, "results-gone" for an
// ended batch whose results answer 404, "error" for a 500 on its get) and
// its results. POST /v1/messages answers a summary, for the live request a
// batch's params are compared with.
type batchAPI struct {
	*fakeMessages
	mu       sync.Mutex
	n        int
	attempts int // creates asked for, failed or not
	state    map[string]string
	results  map[string]string
	creates  []batchCreate
	// hold, when set, runs on each create once it is recorded, before the
	// answer.
	hold func(*http.Request)
	// createStatus, when set, fails every create with that status.
	createStatus int
	// onPoll, when set, runs on each get of a batch, before the answer.
	onPoll func(id string)
}

// batchCreate is one create's body, and the id it was given.
type batchCreate struct {
	ID       string `json:"-"`
	Requests []struct {
		CustomID string         `json:"custom_id"`
		Params   map[string]any `json:"params"`
	} `json:"requests"`
}

func (c batchCreate) customIDs() []string {
	out := make([]string, len(c.Requests))
	for i, r := range c.Requests {
		out[i] = r.CustomID
	}
	return out
}

func newBatchAPI(t *testing.T) *batchAPI {
	t.Helper()
	a := &batchAPI{state: map[string]string{}, results: map[string]string{}}
	a.fakeMessages = newFakeMessages(t, func(w http.ResponseWriter, r *http.Request) {
		const root = "/v1/messages/batches"
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages":
			summaryAnswers(w, r)
			return
		case r.Method == http.MethodPost && r.URL.Path == root:
			body, _ := io.ReadAll(r.Body)
			var c batchCreate
			if err := jsonx.Unmarshal(body, &c); err != nil {
				t.Errorf("batch create body: %v", err)
			}
			a.mu.Lock()
			a.attempts++
			if st := a.createStatus; st != 0 {
				a.mu.Unlock()
				replyAPIError(st, "invalid_request_error", "bad batch")(w, r)
				return
			}
			a.n++
			c.ID = fmt.Sprintf("msgbatch_%d", a.n)
			a.creates = append(a.creates, c)
			a.state[c.ID] = "in_progress"
			hold := a.hold
			a.mu.Unlock()
			if hold != nil {
				hold(r)
			}
			writeFakeJSON(w, http.StatusOK, batchObject(c.ID, "in_progress"))
			return
		}
		rest, ok := strings.CutPrefix(r.URL.Path, root+"/")
		id, what, _ := strings.Cut(rest, "/")
		a.mu.Lock()
		st, known := a.state[id]
		results := a.results[id]
		onPoll := a.onPoll
		a.mu.Unlock()
		switch {
		case !ok:
			http.NotFound(w, r)
		case !known || st == "gone" || (st == "results-gone" && what != ""):
			replyAPIError(http.StatusNotFound, "not_found_error", "no such batch")(w, r)
		case r.Method == http.MethodGet && what == "":
			if onPoll != nil {
				onPoll(id)
			}
			switch st {
			case "error":
				replyAPIError(http.StatusInternalServerError, "api_error", "boom")(w, r)
			case "results-gone":
				writeFakeJSON(w, http.StatusOK, batchObject(id, "ended"))
			default:
				writeFakeJSON(w, http.StatusOK, batchObject(id, st))
			}
		case r.Method == http.MethodGet && what == "results":
			w.Header().Set("Content-Type", "application/x-jsonl")
			io.WriteString(w, results)
		case r.Method == http.MethodPost && what == "cancel":
			writeFakeJSON(w, http.StatusOK, batchObject(id, "canceling"))
		default:
			http.NotFound(w, r)
		}
	})
	return a
}

// set gives batch id its state and its results (JSONL).
func (a *batchAPI) set(id, state string, results ...string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.state[id] = state
	a.results[id] = strings.Join(results, "")
}

func (a *batchAPI) created() []batchCreate {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.creates)
}

// tried is the number of creates asked for, failed or not.
func (a *batchAPI) tried() int {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.attempts
}

// failCreates makes every create answer status (0: succeed again).
func (a *batchAPI) failCreates(status int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.createStatus = status
}

// asked reports whether the API got a request for path.
func (a *batchAPI) asked(path string) bool {
	return slices.ContainsFunc(a.requests(), func(r fakeRequest) bool { return r.path == path })
}

func batchObject(id, status string) map[string]any {
	return map[string]any{
		"id": id, "type": "message_batch", "processing_status": status,
		"request_counts": map[string]any{"processing": 0, "succeeded": 0, "errored": 0, "canceled": 0, "expired": 0},
		"created_at":     "2026-10-25T00:00:00Z", "expires_at": "2026-10-26T00:00:00Z",
		"ended_at": nil, "archived_at": nil, "cancel_initiated_at": nil, "results_url": nil,
	}
}

// batchMessage is a model answer that stopped for stop, with its usage.
func batchMessage(stop, text string, in, out int64) map[string]any {
	return map[string]any{
		"id": "msg_b", "type": "message", "role": "assistant", "model": "claude-haiku-5-5",
		"content":     []any{map[string]any{"type": "text", "text": text}},
		"stop_reason": stop, "stop_sequence": nil,
		"usage": map[string]any{"input_tokens": in, "output_tokens": out,
			"cache_creation_input_tokens": 0, "cache_read_input_tokens": 0},
	}
}

func resultLine(t *testing.T, id int64, result map[string]any) string {
	t.Helper()
	b, err := jsonx.Marshal(map[string]any{"custom_id": summaryCustomID(id), "result": result})
	if err != nil {
		t.Fatal(err)
	}
	return string(b) + "\n"
}

// succeeded is article id's result: the model's answer text, stopped for
// stop, with in and out tokens.
func succeeded(t *testing.T, id int64, stop, text string, in, out int64) string {
	t.Helper()
	return resultLine(t, id, map[string]any{"type": "succeeded", "message": batchMessage(stop, text, in, out)})
}

// unanswered is article id's result of kind errored, expired or canceled.
func unanswered(t *testing.T, id int64, kind string) string {
	t.Helper()
	r := map[string]any{"type": kind}
	if kind == "errored" {
		r["error"] = map[string]any{"type": "error", "error": map[string]any{"type": "api_error", "message": "boom"}}
	}
	return resultLine(t, id, r)
}

// putQueued stores one long article per word in feed f, stamped stamp, and
// queues each for a summary as a batch-mode fetch does (queued_at its
// fetched_at); it returns their ids.
func putQueued(t *testing.T, f *Feed, stamp int64, words ...string) []int64 {
	t.Helper()
	var ids []int64
	if err := withDB(true, func(ctx context.Context, db *DB) error {
		live, err := db.FeedByID(ctx, f.id)
		if err != nil {
			return err
		}
		preps := make([]*engine.Prepared, len(words))
		for i, w := range words {
			it := &Item{Feed: live, Title: w + " post", Link: "https://e.example/" + w,
				Content: "<p>" + strings.Repeat(w+" ", 200) + "</p>"}
			if preps[i], err = engine.Prepare(it.articleData(stamp), nil); err != nil {
				return err
			}
		}
		r, err := db.Tx().Append(ctx, stamp, preps, nil)
		if err != nil {
			return err
		}
		ids = r.IDs
		return db.Tx().QueueSummaries(ctx, int64(f.id), r.Stamp, ids)
	}); err != nil {
		t.Fatalf("putQueued: %v", err)
	}
	return ids
}

// articleOf is article id's stored record, ok false once it is gone.
func articleOf(t *testing.T, id int64) (ad engine.ArticleData, ok bool) {
	t.Helper()
	if err := withDB(false, func(ctx context.Context, db *DB) (err error) {
		ad, ok, err = db.Tx().Article(ctx, id)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return ad, ok
}

func summaryPending(t *testing.T, id int64) bool {
	t.Helper()
	var p bool
	if err := withDB(false, func(ctx context.Context, db *DB) (err error) {
		p, err = db.Tx().SummaryPending(ctx, id)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return p
}

// openSummaryBatches is the ledger's summary batches.
func openSummaryBatches(t *testing.T) []engine.AIBatch {
	t.Helper()
	var out []engine.AIBatch
	if err := withDB(false, func(ctx context.Context, db *DB) (err error) {
		out, err = db.Tx().OpenBatches(ctx, summaryBatchKind)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

func batchMembers(t *testing.T, batch string) []engine.QueuedSummary {
	t.Helper()
	var out []engine.QueuedSummary
	if err := withDB(false, func(ctx context.Context, db *DB) (err error) {
		out, err = db.Tx().BatchMembers(ctx, batch)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

func queuedIDs(t *testing.T) []int64 {
	t.Helper()
	var out []int64
	for _, q := range queuedRows(t) {
		out = append(out, q.ID)
	}
	return out
}

func parseSummarySpec(t *testing.T, spec string) *aitx.Transform {
	t.Helper()
	tr, err := aitx.Parse("summary", []byte(spec))
	if err != nil {
		t.Fatal(err)
	}
	return tr
}

// batchFixture is a store with the summary transform, the batch API and the
// summary engine in batch mode against it, a ticked feed holding words' long
// articles (ids 0 and up) queued for a summary, a batcher, and the test clock
// at the articles' stamp.
type batchFixture struct {
	db   *testDB
	api  *batchAPI
	feed *Feed
	ids  []int64
	b    *summaryBatcher
	now  time.Time
}

func newBatchFixture(t *testing.T, edit func(*summaryFlags), words ...string) *batchFixture {
	t.Helper()
	db, _ := setupTestDB(t)
	putTransform(t, "summary", summarizeSpec)
	api := newBatchAPI(t)
	useSummaryWith(t, api.srv.URL, func(s *summaryFlags) {
		s.SummaryBatch, s.SummaryBatchEvery = true, time.Hour
		if edit != nil {
			edit(s)
		}
	})
	f := &Feed{Title: "Ticked", URL: "https://e.example/feed", Summarize: true}
	seedFeed(t, db, f)
	stamp := time.Now().UTC().Unix()
	return &batchFixture{db: db, api: api, feed: f, ids: putQueued(t, f, stamp, words...),
		b: newSummaryBatcher(procSummary, procSummaryCfg), now: time.Unix(stamp, 0)}
}

// tick runs one batcher tick at the fixture's clock plus d.
func (x *batchFixture) tick(t *testing.T, d time.Duration) {
	t.Helper()
	if err := x.b.tick(ctx, x.now.Add(d)); err != nil {
		t.Fatalf("tick at +%s: %v", d, err)
	}
}

// liveParams is the request the live path sends for title and content, as
// the API receives it.
func liveParams(t *testing.T, api *batchAPI, tr *aitx.Transform, title, content string) map[string]any {
	t.Helper()
	before := len(api.requests())
	if res := procSummary.Rewrite(ctx, tr, title, content); res.Outcome != aitx.Rewritten {
		t.Fatalf("live call: %+v", res)
	}
	reqs := api.requests()[before:]
	if len(reqs) != 1 || reqs[0].path != "/v1/messages" {
		t.Fatalf("live call made %v", reqs)
	}
	var live map[string]any
	if err := jsonx.Unmarshal(reqs[0].body, &live); err != nil {
		t.Fatal(err)
	}
	if s, ok := live["stream"]; ok && s == nil {
		delete(live, "stream")
	}
	return live
}

// The first tick sends one batch of a0 and a1, each request the live one; the
// ledger holds the transform's spec and the reservation the engine holds. The
// batch ends, and the next tick writes each sanitized card as its article's
// "s", empties the ledger and the queue, releases the reservation and counts
// the answers' tokens; the store checks clean.
func TestSummaryBatchSendsAndReceives(t *testing.T) {
	x := newBatchFixture(t, nil, "Alpha", "Bravo")
	if !slices.Equal(x.ids, []int64{0, 1}) {
		t.Fatalf("ids %v, want 0 and 1", x.ids)
	}
	tr := parseSummarySpec(t, summarizeSpec)
	logs := captureLogs(t)

	x.tick(t, 0)

	creates := x.api.created()
	if len(creates) != 1 || !slices.Equal(creates[0].customIDs(), []string{"a0", "a1"}) {
		t.Fatalf("creates %+v, want one of a0 and a1", creates)
	}
	open := openSummaryBatches(t)
	if len(open) != 1 || open[0].ID != "msgbatch_1" || open[0].Spec != transformHash(tr) || open[0].Reserved <= 0 {
		t.Fatalf("ledger %+v, want msgbatch_1 with the spec %s and a reservation", open, transformHash(tr))
	}
	if got := procSummary.Status().Reserved; got != open[0].Reserved {
		t.Fatalf("engine reserves %d, want the ledger's %d", got, open[0].Reserved)
	}
	if logLine(logs, "level=INFO", `msg="summary batch sent"`, "batch=msgbatch_1", "articles=2", "feeds=1") == "" {
		t.Errorf("no INFO line for the send:\n%s", logs)
	}

	x.api.set("msgbatch_1", "ended",
		succeeded(t, 1, "end_turn", answerSummary, 300, 30),
		succeeded(t, 0, "end_turn", answerSummary, 200, 20))
	x.tick(t, 5*time.Minute)

	for _, id := range x.ids {
		if ad, _ := articleOf(t, id); ad.Summary != storedSummary {
			t.Errorf("article %d: s = %q, want %q", id, ad.Summary, storedSummary)
		}
		if summaryPending(t, id) {
			t.Errorf("article %d is still queued", id)
		}
	}
	if open := openSummaryBatches(t); len(open) != 0 {
		t.Errorf("ledger %+v, want empty", open)
	}
	st := procSummary.Status()
	if st.Reserved != 0 || st.DayTokens != 550 {
		t.Errorf("reserved %d, day tokens %d; want 0 and 550", st.Reserved, st.DayTokens)
	}
	assertStoreClean(t)
	if logLine(logs, "level=INFO", `msg="summary batch received"`, "batch=msgbatch_1", "summarized=2",
		"kept=0", "failed=0", "requeued=0", "dropped=0", "tokens=550") == "" {
		t.Errorf("no INFO line for the receive:\n%s", logs)
	}
	if last := x.b.status(); last == nil || last.Batch != "msgbatch_1" || last.Summarized != 2 || last.Tokens != 550 {
		t.Errorf("status last = %+v", last)
	}

	// Each request's params are the live call's for its article.
	for i, id := range x.ids {
		ad, _ := articleOf(t, id)
		if live := liveParams(t, x.api, tr, ad.Title, ad.Content); !reflect.DeepEqual(creates[0].Requests[i].Params, live) {
			t.Errorf("a%d: batch params differ from the live call\nbatch: %v\nlive:  %v", id, creates[0].Requests[i].Params, live)
		}
	}
}

// A results read cut part-way writes nothing (the stream is
// read whole or not at all), WARNs and leaves the batch open. A crash after
// the first chunk was written leaves a0 summarized and a1 in the open batch;
// the next tick reads every result again, skips a0 before its answer is
// checked, and writes a1: two answers counted, not three.
func TestSummaryBatchReceiveResumes(t *testing.T) {
	x := newBatchFixture(t, nil, "Alpha", "Bravo")
	logs := captureLogs(t)
	x.tick(t, 0)
	a0 := succeeded(t, 0, "end_turn", answerSummary, 200, 20)
	x.api.set("msgbatch_1", "ended", a0, `{"custom_id":"a1","result":{"type":"succ`)

	x.tick(t, 5*time.Minute)

	for _, id := range x.ids {
		if ad, _ := articleOf(t, id); ad.Summary != "" {
			t.Errorf("article %d has s %q after a cut read", id, ad.Summary)
		}
	}
	if open := openSummaryBatches(t); len(open) != 1 {
		t.Fatalf("ledger %+v, want the batch still open", open)
	}
	if logLine(logs, "level=WARN", `msg="summary batch results not read; the next tick reads them again"`, "batch=msgbatch_1") == "" {
		t.Errorf("no WARN for the cut read:\n%s", logs)
	}

	// The crash: the batcher wrote a0's chunk and died before the rest.
	var msg anthropic.Message
	if err := msg.UnmarshalJSON(mustJSON(t, batchMessage("end_turn", answerSummary, 200, 20))); err != nil {
		t.Fatal(err)
	}
	ob := openSummaryBatches(t)[0]
	rep := &summaryBatchReport{Failed: map[string]int{}}
	chunk := []batchAnswer{{id: 0, res: aitx.BatchResult{CustomID: "a0", Message: &msg}}}
	if err := x.b.applyChunk(ctx, procSummary, ob, parseSummarySpec(t, summarizeSpec), chunk, rep); err != nil {
		t.Fatal(err)
	}
	if ad, _ := articleOf(t, 0); ad.Summary != storedSummary || !summaryPending(t, 1) {
		t.Fatalf("after the first chunk: a0 s %q, a1 queued %v", ad.Summary, summaryPending(t, 1))
	}

	x.api.set("msgbatch_1", "ended", a0, succeeded(t, 1, "end_turn", answerSummary, 300, 30))
	x.tick(t, 10*time.Minute)

	if ad, _ := articleOf(t, 1); ad.Summary != storedSummary {
		t.Errorf("a1: s = %q, want %q", ad.Summary, storedSummary)
	}
	if n := procSummary.Status().Since["summary"].Calls; n != 2 {
		t.Errorf("answers counted %d, want 2: a0's is not counted again", n)
	}
	if open := openSummaryBatches(t); len(open) != 0 {
		t.Errorf("ledger %+v, want empty", open)
	}
	if logLine(logs, `msg="summary batch received"`, "summarized=1", "skipped=1", "tokens=330") == "" {
		t.Errorf("the receive line does not count a1 alone:\n%s", logs)
	}
	assertStoreClean(t)
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := jsonx.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// An errored and an expired request go back to the queue and into the next
// batch, sent a second time; when they fail again their rows are gone. A
// refusal, an answer with no lead and the model's keep end their rows at
// once.
func TestSummaryBatchFailuresRetryOnce(t *testing.T) {
	x := newBatchFixture(t, nil, "Alpha", "Bravo", "Charlie", "Delta", "Echo")
	logs := captureLogs(t)
	x.tick(t, 0)
	x.api.set("msgbatch_1", "ended",
		unanswered(t, 0, "errored"),
		unanswered(t, 1, "expired"),
		succeeded(t, 2, "refusal", "", 50, 0),
		succeeded(t, 3, "end_turn", `{"keep":false,"lead":"","image":null}`, 50, 5),
		succeeded(t, 4, "end_turn", `{"keep":true,"lead":"","image":null}`, 50, 5))

	x.tick(t, time.Hour)

	creates := x.api.created()
	if len(creates) != 2 || !slices.Equal(creates[1].customIDs(), []string{"a0", "a1"}) {
		t.Fatalf("creates %+v, want a second of a0 and a1", creates)
	}
	members := batchMembers(t, "msgbatch_2")
	if len(members) != 2 || members[0].Sends != 2 || members[1].Sends != 2 {
		t.Fatalf("msgbatch_2 members %+v, want a0 and a1 sent twice", members)
	}
	for _, id := range []int64{2, 3, 4} {
		if summaryPending(t, id) {
			t.Errorf("article %d is still queued", id)
		}
		if ad, _ := articleOf(t, id); ad.Summary != "" {
			t.Errorf("article %d has s %q", id, ad.Summary)
		}
	}
	if logLine(logs, `msg="summary batch received"`, "batch=msgbatch_1", "summarized=0", "kept=1", "failed=4",
		"failed_by=empty:1,errored:1,expired:1,refusal:1", "requeued=2", "dropped=0") == "" {
		t.Errorf("the first receive line:\n%s", logs)
	}

	x.api.set("msgbatch_2", "ended", unanswered(t, 0, "errored"), unanswered(t, 1, "errored"))
	x.tick(t, time.Hour+5*time.Minute)

	if q := queuedRows(t); len(q) != 0 || summaryPending(t, 0) || summaryPending(t, 1) {
		t.Errorf("rows left %+v, want none: a second failure is final", q)
	}
	if open := openSummaryBatches(t); len(open) != 0 {
		t.Errorf("ledger %+v, want empty", open)
	}
	if last := x.b.status(); last == nil || last.Batch != "msgbatch_2" || last.Dropped != 2 || last.Requeued != 0 {
		t.Errorf("last report %+v, want msgbatch_2 with dropped=2", last)
	}
	if logLine(logs, `msg="summary batch received"`, "batch=msgbatch_2", "requeued=0", "dropped=2") == "" {
		t.Errorf("the second receive line:\n%s", logs)
	}
	assertStoreClean(t)
}

// A batch the API answers 404 for, on its get or on its
// ended results, is closed: its rows go back to the queue, its reservation
// leaves the reserved sum and is counted as the day's spend (the API forgets
// only a batch that ran, D158), and the engine is not stopped (a 404
// is not ModelNotServed).
func TestSummaryBatchGoneRequeues(t *testing.T) {
	for _, state := range []string{"gone", "results-gone"} {
		t.Run(state, func(t *testing.T) {
			x := newBatchFixture(t, nil, "Alpha", "Bravo")
			room := procSummary.Room()
			logs := captureLogs(t)
			x.tick(t, 0)
			if procSummary.Room() >= room {
				t.Fatalf("Room %d after the send, want under %d", procSummary.Room(), room)
			}
			reserved := openSummaryBatches(t)[0].Reserved
			x.api.set("msgbatch_1", state)

			x.tick(t, 5*time.Minute)

			if asked := x.api.asked("/v1/messages/batches/msgbatch_1/results"); asked != (state == "results-gone") {
				t.Errorf("results asked for: %v", asked)
			}
			if open := openSummaryBatches(t); len(open) != 0 {
				t.Errorf("ledger %+v, want empty", open)
			}
			q := queuedRows(t)
			if len(q) != 2 || q[0].ID != 0 || q[1].ID != 1 || q[0].Sends != 1 || q[1].Sends != 1 {
				t.Errorf("unsent rows %+v, want a0 and a1 back, sent once", q)
			}
			if st := procSummary.Status(); st.Reserved != 0 || st.DayTokens != reserved {
				t.Errorf("reserved %d, day %d; want 0 and the reservation %d", st.Reserved, st.DayTokens, reserved)
			}
			if got := procSummary.Room(); got != room-reserved {
				t.Errorf("Room %d, want %d", got, room-reserved)
			}
			if got := storedDayTokens(t, time.Now().UTC().Unix()/86400); got != reserved {
				t.Errorf("the store's day holds %d, want %d", got, reserved)
			}
			if procSummary.Stopped() {
				t.Error("a 404 stopped the engine")
			}
			if logLine(logs, "level=WARN", "summary batch gone", "batch=msgbatch_1", "requeued=2", "dropped=0",
				fmt.Sprintf("tokens=%d", reserved), "estimated=true") == "" {
				t.Errorf("no WARN for the gone batch:\n%s", logs)
			}
			assertStoreClean(t)
		})
	}
}

// A batch built with a summary transform the operator edited before it ended
// is not applied: no "s" is written and its rows go back to the queue, so
// the next batch carries the new transform's spec. It was paid for: its
// results are read once for their usage, counted against the day as answers
// are (two calls, 440 tokens), with no answer applied.
func TestSummaryBatchTransformChanged(t *testing.T) {
	x := newBatchFixture(t, nil, "Alpha", "Bravo")
	logs := captureLogs(t)
	x.tick(t, 0)
	edited := strings.Replace(summarizeSpec, "Summarize the article.", "Summarize the article briefly.", 1)
	putTransform(t, "summary", edited)
	x.api.set("msgbatch_1", "ended",
		succeeded(t, 0, "end_turn", answerSummary, 200, 20),
		succeeded(t, 1, "end_turn", answerSummary, 200, 20))

	x.tick(t, time.Hour)

	for _, id := range x.ids {
		if ad, _ := articleOf(t, id); ad.Summary != "" {
			t.Errorf("article %d has s %q from the old transform", id, ad.Summary)
		}
	}
	open := openSummaryBatches(t)
	if len(open) != 1 || open[0].ID != "msgbatch_2" || open[0].Spec != transformHash(parseSummarySpec(t, edited)) {
		t.Fatalf("ledger %+v, want msgbatch_2 with the edited transform's spec", open)
	}
	if m := batchMembers(t, "msgbatch_2"); len(m) != 2 || m[0].Sends != 2 {
		t.Errorf("msgbatch_2 members %+v, want both, sent twice", m)
	}
	st := procSummary.Status()
	if s := st.Since["summary"]; s.Calls != 2 || s.InputTokens != 400 || s.OutputTokens != 40 || s.Rewritten != 0 {
		t.Errorf("stats %+v, want two calls' usage and nothing rewritten", s)
	}
	if st.DayTokens != 440 || storedDayTokens(t, time.Now().UTC().Unix()/86400) != 440 {
		t.Errorf("day tokens %d (stored %d), want 440", st.DayTokens, storedDayTokens(t, time.Now().UTC().Unix()/86400))
	}
	if logLine(logs, "level=INFO", "summary batch not applied", "batch=msgbatch_1", "requeued=2", "tokens=440") == "" {
		t.Errorf("the not-applied line:\n%s", logs)
	}
	if last := x.b.status(); last == nil || last.Batch != "msgbatch_1" || last.Tokens != 440 {
		t.Errorf("last report %+v", last)
	}
}

// With the summary transform deleted and the ended batch's results
// unreadable, the batch is closed unread all the same and its reservation
// counts as spent, the conservative guess; its rows wait unsent.
func TestSummaryBatchUnreadCountsReservation(t *testing.T) {
	x := newBatchFixture(t, nil, "Alpha", "Bravo")
	logs := captureLogs(t)
	x.tick(t, 0)
	reserved := openSummaryBatches(t)[0].Reserved
	storeSQL(t, `DELETE FROM ai_transforms WHERE name = 'summary'`)
	x.api.set("msgbatch_1", "results-gone")

	x.tick(t, time.Hour)

	if open := openSummaryBatches(t); len(open) != 0 {
		t.Errorf("ledger %+v, want empty", open)
	}
	if q := queuedRows(t); len(q) != 2 || q[0].Sends != 1 {
		t.Errorf("unsent %+v, want both rows back, sent once", q)
	}
	st := procSummary.Status()
	if st.DayTokens != reserved || st.Reserved != 0 || st.Since["summary"].Calls != 0 {
		t.Errorf("day %d, reserved %d, calls %d; want the reservation %d spent and released, no call",
			st.DayTokens, st.Reserved, st.Since["summary"].Calls, reserved)
	}
	if got := storedDayTokens(t, time.Now().UTC().Unix()/86400); got != reserved {
		t.Errorf("the store's day holds %d, want %d", got, reserved)
	}
	if logLine(logs, "summary batch not applied", "batch=msgbatch_1", fmt.Sprintf("tokens=%d", reserved), "estimated=true") == "" {
		t.Errorf("the not-applied line:\n%s", logs)
	}
}

// Spec §5.6: a send takes rows while their estimates fit in what is left of
// the day. With room for one estimate, one request goes and the other row
// waits; once the first's answer has filled the day it still waits, and on
// the next UTC day it goes. The engine's clock is its own (aitx keeps it
// unexported, and this task adds no seam), so the new day is the store's:
// the persisted day is set back one, and the next tick's sync starts the
// count at zero, as a day's turn does.
func TestSummaryBatchCutToRoom(t *testing.T) {
	x := newBatchFixture(t, func(s *summaryFlags) { s.SummaryDailyTokens = 0 }, "Alpha", "Bravo")
	tr := parseSummarySpec(t, summarizeSpec)
	est := make([]int64, 2)
	for i, id := range x.ids {
		ad, _ := articleOf(t, id)
		br, err := procSummary.BatchRequest(tr, summaryCustomID(id), ad.Title, ad.Content)
		if err != nil {
			t.Fatal(err)
		}
		est[i] = br.Estimate
	}
	capTokens := est[0] + est[1] - 1
	useSummaryWith(t, x.api.srv.URL, func(s *summaryFlags) {
		s.SummaryBatch, s.SummaryBatchEvery, s.SummaryDailyTokens = true, time.Hour, capTokens
	})
	x.b = newSummaryBatcher(procSummary, procSummaryCfg)

	x.tick(t, 0)

	if c := x.api.created(); len(c) != 1 || !slices.Equal(c[0].customIDs(), []string{"a0"}) {
		t.Fatalf("creates %+v, want one of a0 alone", c)
	}
	if q := queuedIDs(t); !slices.Equal(q, []int64{1}) {
		t.Fatalf("unsent %v, want a1", q)
	}

	// a0's answer spends its estimate: what is left is under a1's.
	x.api.set("msgbatch_1", "ended", succeeded(t, 0, "end_turn", answerSummary, est[0], 10))
	x.tick(t, time.Hour)
	if c := x.api.created(); len(c) != 1 {
		t.Fatalf("%d creates, want a1 cut: Room %d, its estimate %d", len(c), procSummary.Room(), est[1])
	}

	syncSummaryUsage(ctx, procSummary)
	storeSQL(t, `UPDATE settings SET value = value - 1 WHERE key = 'summary_day'`)
	x.tick(t, time.Hour+5*time.Minute)

	if c := x.api.created(); len(c) != 2 || !slices.Equal(c[1].customIDs(), []string{"a1"}) {
		t.Fatalf("creates %+v, want a second of a1 on the new day", c)
	}
}

// A day the cap has filled builds no request (none fails for
// daily-cap, none is counted), and its rows wait unsent; nothing is dropped.
func TestSummaryBatchFullDayLeavesRowsQueued(t *testing.T) {
	x := newBatchFixture(t, func(s *summaryFlags) { s.SummaryDailyTokens = 1000 }, "Alpha", "Bravo")
	day := time.Now().UTC().Unix() / 86400
	if err := withDB(true, func(ctx context.Context, db *DB) error {
		_, err := db.Tx().AddDayTokens(ctx, "summary", day, 1000)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	x.tick(t, 0)

	if c := x.api.created(); len(c) != 0 {
		t.Errorf("creates %+v, want none on a full day", c)
	}
	if q := queuedIDs(t); !slices.Equal(q, []int64{0, 1}) {
		t.Errorf("unsent %v, want both rows kept", q)
	}
	if f := procSummary.Status().Today["summary"].Failed; len(f) != 0 {
		t.Errorf("failures counted %v, want none", f)
	}
}

// A row whose request cannot be built for a reason of its own (too large)
// is dropped and logged; the others go.
func TestSummaryBatchDropsUnbuildableRows(t *testing.T) {
	x := newBatchFixture(t, func(s *summaryFlags) { s.SummaryMaxInput = 1500 }, "Al", "Bravissimo")
	logs := captureLogs(t)

	x.tick(t, 0)

	if c := x.api.created(); len(c) != 1 || !slices.Equal(c[0].customIDs(), []string{"a0"}) {
		t.Fatalf("creates %+v, want one of a0 alone", c)
	}
	if summaryPending(t, 1) {
		t.Error("the too-large article is still queued")
	}
	if logLine(logs, "level=INFO", "summary queue rows dropped", "dropped=1", "failed_by=too-large:1") == "" {
		t.Errorf("no INFO line for the dropped row:\n%s", logs)
	}
}

// Sends are summary-batch-every apart: two ticks 5 minutes apart, with a new
// row between them, make one create; a tick past the interval makes the
// second, of the new row.
func TestSummaryBatchSendsAtMostEvery(t *testing.T) {
	x := newBatchFixture(t, nil, "Alpha", "Bravo")
	x.tick(t, 0)
	putQueued(t, x.feed, x.now.Unix(), "Charlie")

	x.tick(t, 5*time.Minute)
	if c := x.api.created(); len(c) != 1 {
		t.Fatalf("%d creates 5 minutes on, want 1", len(c))
	}

	x.tick(t, time.Hour)
	if c := x.api.created(); len(c) != 2 || !slices.Equal(c[1].customIDs(), []string{"a2"}) {
		t.Fatalf("creates %+v, want a second of a2", c)
	}
}

// Every tick prunes the unsent rows of a feed no longer ticked and those
// 72 hours old, and logs them; a batcher with no engine prunes too, and
// sends nothing.
func TestSummaryBatchPrunes(t *testing.T) {
	x := newBatchFixture(t, nil, "Alpha")
	unticked := &Feed{Title: "Unticked", URL: "https://e.example/u"}
	seedFeed(t, x.db, unticked)
	putQueued(t, unticked, x.now.Unix(), "Bravo")
	aged := putQueued(t, x.feed, x.now.Unix(), "Charlie")[0]
	storeSQL(t, `UPDATE summary_queue SET queued_at = ? WHERE article_id = ?`, x.now.Add(-73*time.Hour).Unix(), aged)
	logs := captureLogs(t)

	x.tick(t, 0)

	if logLine(logs, "level=INFO", `msg="summary queue pruned"`, "gone=0", "unticked=1", "aged=1") == "" {
		t.Errorf("no INFO line for the prune:\n%s", logs)
	}
	if c := x.api.created(); len(c) != 1 || !slices.Equal(c[0].customIDs(), []string{"a0"}) {
		t.Fatalf("creates %+v, want one of a0", c)
	}

	logs.Reset()
	ids := putQueued(t, x.feed, x.now.Unix(), "Delta", "Echo")
	storeSQL(t, `UPDATE summary_queue SET queued_at = ? WHERE article_id = ?`, x.now.Add(-73*time.Hour).Unix(), ids[0])
	keyless := newSummaryBatcher(nil, procSummaryCfg)
	if err := keyless.tick(ctx, x.now.Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if logLine(logs, `msg="summary queue pruned"`, "aged=1") == "" {
		t.Errorf("the keyless batcher did not prune:\n%s", logs)
	}
	if q := queuedIDs(t); !slices.Equal(q, []int64{ids[1]}) {
		t.Errorf("unsent %v, want %d alone", q, ids[1])
	}
	if c := x.api.created(); len(c) != 1 {
		t.Errorf("%d creates, want the keyless batcher to send none", len(c))
	}
}

// An article that expires between send and receive took its queue row: its
// result writes nothing and its answer is not checked or counted; the other
// article gets its summary, and the store checks clean.
func TestSummaryBatchArticleDeleted(t *testing.T) {
	db, _ := setupTestDB(t)
	putTransform(t, "summary", summarizeSpec)
	api := newBatchAPI(t)
	useSummaryBatch(t, api.srv.URL)
	old := &Feed{Title: "Old", URL: "https://e.example/old", Summarize: true, ExpireDays: 1}
	young := &Feed{Title: "Young", URL: "https://e.example/young", Summarize: true}
	seedFeed(t, db, old)
	seedFeed(t, db, young)
	now := time.Now().UTC()
	gone := putQueued(t, old, now.Add(-48*time.Hour).Unix(), "Alpha")[0]
	kept := putQueued(t, young, now.Unix(), "Bravo")[0]
	b := newSummaryBatcher(procSummary, procSummaryCfg)
	if err := b.tick(ctx, now); err != nil {
		t.Fatal(err)
	}
	if err := withDB(true, func(ctx context.Context, db *DB) error {
		n, err := db.Tx().Expire(ctx, now.Unix(), 5000)
		if err == nil && n != 1 {
			err = fmt.Errorf("expired %d, want 1", n)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	api.set("msgbatch_1", "ended",
		succeeded(t, gone, "end_turn", answerSummary, 200, 20),
		succeeded(t, kept, "end_turn", answerSummary, 200, 20))

	if err := b.tick(ctx, now.Add(5*time.Minute)); err != nil {
		t.Fatal(err)
	}

	if _, ok := articleOf(t, gone); ok {
		t.Fatalf("article %d is back", gone)
	}
	if ad, _ := articleOf(t, kept); ad.Summary != storedSummary {
		t.Errorf("article %d: s = %q", kept, ad.Summary)
	}
	if n := procSummary.Status().Since["summary"].Calls; n != 1 {
		t.Errorf("answers counted %d, want 1: the deleted article's is not checked", n)
	}
	if open := openSummaryBatches(t); len(open) != 0 {
		t.Errorf("ledger %+v, want empty", open)
	}
	assertStoreClean(t)
}

// A batch the API accepted but the ledger could not record (the store is
// locked by another process) is cancelled, and its rows stay unsent.
func TestSummaryBatchRecordFailsCancels(t *testing.T) {
	x := newBatchFixture(t, nil, "Alpha", "Bravo")
	logs := captureLogs(t)
	release := holdStoreLock(t)

	if err := x.b.tick(ctx, x.now); err != nil {
		t.Logf("tick under the lock: %v", err)
	}
	release()

	if !x.api.asked("/v1/messages/batches/msgbatch_1/cancel") {
		t.Errorf("the API got no cancel of msgbatch_1: %v", x.api.requests())
	}
	if q := queuedIDs(t); !slices.Equal(q, []int64{0, 1}) {
		t.Errorf("unsent %v, want both rows", q)
	}
	if open := openSummaryBatches(t); len(open) != 0 {
		t.Errorf("ledger %+v, want empty", open)
	}
	if logLine(logs, "level=WARN", "summary batch sent but not recorded", "batch=msgbatch_1") == "" {
		t.Errorf("no WARN for the unrecorded batch:\n%s", logs)
	}
}

// D158, as D159's sendDigest counts its own: a create that fails may
// have made a batch all the same (its answer lost on the way back, or a retry
// of the SDK's after a create that timed out), which runs and is paid for and
// which the ledger never holds. So a failed send counts the batch's estimate
// against the day, in the store too, and one send on each of its rows, so a
// row is sent at most summaryMaxSends times: a0, refused twice, is dropped.
// A batch the API accepted and the ledger refused (a trigger here) is
// cancelled and counts the same; its row stays queued after its first send.
func TestSummaryBatchFailedSendCounts(t *testing.T) {
	x := newBatchFixture(t, nil, "Alpha")
	tr := parseSummarySpec(t, summarizeSpec)
	estimate := func(id int64) int64 {
		t.Helper()
		ad, _ := articleOf(t, id)
		br, err := procSummary.BatchRequest(tr, summaryCustomID(id), ad.Title, ad.Content)
		if err != nil {
			t.Fatal(err)
		}
		return br.Estimate
	}
	sends := func(id int64) int {
		t.Helper()
		for _, q := range queuedRows(t) {
			if q.ID == id {
				return q.Sends
			}
		}
		t.Fatalf("article %d is not queued unsent", id)
		return 0
	}
	day := procSummary.Status().Day
	est0 := estimate(x.ids[0])
	x.api.failCreates(http.StatusBadRequest)
	logs := captureLogs(t)

	x.tick(t, 0)
	if got := procSummary.Status().DayTokens; got != est0 {
		t.Errorf("after a failed send: day tokens %d, want its estimate %d", got, est0)
	}
	if got := storedDayTokens(t, day); got != est0 {
		t.Errorf("after a failed send: stored day tokens %d, want %d", got, est0)
	}
	if n := sends(x.ids[0]); n != 1 {
		t.Errorf("after a failed send: a0 has %d sends, want 1", n)
	}

	x.tick(t, time.Hour)
	if q := queuedIDs(t); len(q) != 0 {
		t.Errorf("unsent %v after a second failed send, want a0 dropped", q)
	}
	if got := procSummary.Status().DayTokens; got != 2*est0 {
		t.Errorf("after two failed sends: day tokens %d, want %d", got, 2*est0)
	}
	if logLine(logs, "level=INFO", "summary queue rows dropped: sent the most times allowed", "dropped=1") == "" {
		t.Errorf("no INFO line for the dropped row:\n%s", logs)
	}

	x.api.failCreates(0)
	bravo := putQueued(t, x.feed, x.now.Unix(), "Bravo")[0]
	est1 := estimate(bravo)
	storeSQL(t, `CREATE TRIGGER refuse_batch BEFORE INSERT ON ai_batches BEGIN SELECT RAISE(ABORT, 'refused'); END`)
	x.tick(t, 2*time.Hour)
	storeSQL(t, `DROP TRIGGER refuse_batch`)
	if !x.api.asked("/v1/messages/batches/msgbatch_1/cancel") {
		t.Errorf("the API got no cancel of msgbatch_1: %v", x.api.requests())
	}
	if got := procSummary.Status().DayTokens; got != 2*est0+est1 {
		t.Errorf("after an unrecorded send: day tokens %d, want %d", got, 2*est0+est1)
	}
	if got := storedDayTokens(t, day); got != 2*est0+est1 {
		t.Errorf("after an unrecorded send: stored day tokens %d, want %d", got, 2*est0+est1)
	}
	if n := sends(bravo); n != 1 {
		t.Errorf("after an unrecorded send: its row has %d sends, want 1", n)
	}
	if logLine(logs, "level=WARN", "summary batch sent but not recorded", "batch=msgbatch_1", fmt.Sprintf("tokens=%d", est1)) == "" {
		t.Errorf("no WARN for the unrecorded batch:\n%s", logs)
	}
}

// drr serve runs the batcher, and its shutdown returns only once the
// batcher's goroutine has: the startup tick receives an ended batch (its
// tokens counted and saved), then its send is held at the API; SIGTERM cuts
// the send, and the batcher's last act, saving the day's tokens (a write
// session even with none left to save), waits on a store lock another
// process holds. Run must not return while it waits; once the lock goes, Run
// returns with the tokens saved. The guard channel keeps a missing SIGTERM
// handler from letting the signal kill the test binary.
func TestServeWaitsForSummaryBatcher(t *testing.T) {
	guard := make(chan os.Signal, 1)
	signal.Notify(guard, syscall.SIGTERM)
	defer signal.Stop(guard)
	x := newBatchFixture(t, nil, "Alpha", "Bravo")
	// A batch sent two hours ago, by an earlier process; it has ended.
	if err := x.b.tick(ctx, time.Now().Add(-2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	putQueued(t, x.feed, x.now.Unix(), "Charlie")
	x.api.set("msgbatch_1", "ended",
		succeeded(t, 0, "end_turn", answerSummary, 200, 20),
		succeeded(t, 1, "end_turn", answerSummary, 300, 30))
	arrived, cancelled := make(chan struct{}), make(chan struct{})
	var in, out sync.Once
	x.api.mu.Lock()
	x.api.hold = func(r *http.Request) {
		in.Do(func() { close(arrived) })
		<-r.Context().Done()
		out.Do(func() { close(cancelled) })
	}
	x.api.mu.Unlock()

	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout := os.Stdout
	os.Stdout = w
	go func() { _, _ = io.Copy(io.Discard, r) }()
	sum := testSummaryFlags(x.api.srv.URL)
	sum.SummaryBatch, sum.SummaryBatchEvery = true, time.Hour
	done := make(chan error, 1)
	go func() {
		done <- (&ServeCmd{Addr: "127.0.0.1:0", AI: testAIFlags(t, x.api.srv.URL), Summary: sum, Digest: testDigestFlags(x.api.srv.URL)}).Run()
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
	within(t, arrived, "the startup tick's send")
	if ad, _ := articleOf(t, 1); ad.Summary != storedSummary {
		t.Fatalf("the startup tick did not receive msgbatch_1: a1 s %q", ad.Summary)
	}
	if b, last := procSummaryBatcher, procSummaryBatcher.status(); !b.cfg.SummaryBatch || last == nil || last.Batch != "msgbatch_1" || last.Summarized != 2 {
		t.Fatalf("serve's batcher in batch mode %v, last %+v; want batch mode and msgbatch_1's report", b.cfg.SummaryBatch, last)
	}

	other, conn := lockConn(t)
	defer other.Close()
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Kill(syscall.Getpid(), syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	within(t, cancelled, "the held send's cancellation")
	select {
	case err := <-done:
		stopped = true
		t.Fatalf("Run returned (%v) while the batcher waited to save its tokens", err)
	case <-time.After(300 * time.Millisecond):
	}
	if _, err := conn.ExecContext(ctx, "ROLLBACK"); err != nil {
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
	day := time.Now().UTC().Unix() / 86400
	if got := storedDayTokens(t, day); got != 550 {
		t.Errorf("the store's day holds %d tokens, want the batch's 550", got)
	}
	if q := queuedIDs(t); !slices.Equal(q, []int64{2}) {
		t.Errorf("unsent %v, want a2: the cut send recorded nothing", q)
	}
	if open := openSummaryBatches(t); len(open) != 0 {
		t.Errorf("ledger %+v, want empty", open)
	}
}

// bodiesCommitTrap is commitTrap for the write that updates article id's
// body: SetSummary's session then fails at its COMMIT. The returned func
// removes the trap.
func bodiesCommitTrap(t *testing.T, id int64) func() {
	t.Helper()
	for _, q := range []string{
		`CREATE TABLE commit_trap(feed INTEGER REFERENCES feeds(id) DEFERRABLE INITIALLY DEFERRED)`,
		fmt.Sprintf(`CREATE TRIGGER commit_trap AFTER UPDATE ON bodies WHEN NEW.id = %d BEGIN INSERT INTO commit_trap VALUES (-1); END`, id),
	} {
		storeSQL(t, q)
	}
	closeStore() // the next open prepares its statements over the new schema
	return func() {
		storeSQL(t, `DROP TRIGGER commit_trap`)
		storeSQL(t, `DROP TABLE commit_trap`)
		closeStore()
	}
}

// Its real shape: 51 results are two chunks. The first
// commits; the second's write fails at its COMMIT, so the tick fails and the
// batch stays open. The next read is cut (nothing written or counted, one
// WARN), and a restart reads the whole stream again: the 50 summarized
// articles are skipped before Answer, and a50 is written. Answer ran 51 times
// before the restart and once after: the failed chunk's one answer is
// counted twice (the over-count receiveBatch documents), no committed one is.
func TestSummaryBatchResumesAfterFailedChunk(t *testing.T) {
	words := make([]string, summaryApplyChunk+1)
	for i := range words {
		words[i] = fmt.Sprintf("Word%02d", i)
	}
	x := newBatchFixture(t, nil, words...)
	logs := captureLogs(t)
	x.tick(t, 0)
	if c := x.api.created(); len(c) != 1 || len(c[0].Requests) != len(words) {
		t.Fatalf("creates %d, want one of %d requests", len(c), len(words))
	}
	lines := make([]string, len(x.ids))
	for i, id := range x.ids {
		lines[i] = succeeded(t, id, "end_turn", answerSummary, 100, 10)
	}
	x.api.set("msgbatch_1", "ended", lines...)
	last := x.ids[summaryApplyChunk]
	untrap := bodiesCommitTrap(t, last)

	if err := x.b.tick(ctx, x.now.Add(5*time.Minute)); err == nil {
		t.Fatal("the tick whose second chunk failed to commit returned nil")
	}
	untrap()

	for _, id := range x.ids[:summaryApplyChunk] {
		if ad, _ := articleOf(t, id); ad.Summary != storedSummary || summaryPending(t, id) {
			t.Fatalf("article %d of the first chunk: s %q, queued %v", id, ad.Summary, summaryPending(t, id))
		}
	}
	if ad, _ := articleOf(t, last); ad.Summary != "" || !summaryPending(t, last) {
		t.Fatalf("a%d after its chunk failed: s %q, queued %v", last, ad.Summary, summaryPending(t, last))
	}
	if open := openSummaryBatches(t); len(open) != 1 {
		t.Fatalf("ledger %+v, want the batch still open", open)
	}
	if n := procSummary.Status().Since["summary"].Calls; n != summaryApplyChunk+1 {
		t.Fatalf("answers counted %d, want %d", n, summaryApplyChunk+1)
	}

	x.api.set("msgbatch_1", "ended", lines[0], `{"custom_id":"a1","result":{"type":"succ`)
	x.tick(t, 10*time.Minute)
	if n := procSummary.Status().Since["summary"].Calls; n != summaryApplyChunk+1 {
		t.Errorf("answers counted %d after a cut read, want still %d", n, summaryApplyChunk+1)
	}
	if logLine(logs, "level=WARN", "summary batch results not read", "batch=msgbatch_1") == "" {
		t.Errorf("no WARN for the cut read:\n%s", logs)
	}

	// The process stops; the next one reads the whole stream.
	useSummaryBatch(t, x.api.srv.URL)
	b := newSummaryBatcher(procSummary, procSummaryCfg)
	x.api.set("msgbatch_1", "ended", lines...)
	if err := b.tick(ctx, x.now.Add(15*time.Minute)); err != nil {
		t.Fatal(err)
	}

	if ad, _ := articleOf(t, last); ad.Summary != storedSummary || summaryPending(t, last) {
		t.Errorf("a%d: s %q, queued %v", last, ad.Summary, summaryPending(t, last))
	}
	if n := procSummary.Status().Since["summary"].Calls; n != 1 {
		t.Errorf("the restart counted %d answers, want a%d's alone", n, last)
	}
	if open := openSummaryBatches(t); len(open) != 0 {
		t.Errorf("ledger %+v, want empty", open)
	}
	if logLine(logs, `msg="summary batch received"`, "summarized=1", "tokens=110", fmt.Sprintf("skipped=%d", summaryApplyChunk)) == "" {
		t.Errorf("the receive line does not count a%d alone:\n%s", last, logs)
	}
	day := time.Now().UTC().Unix() / 86400
	if got, want := storedDayTokens(t, day), int64(summaryApplyChunk+2)*110; got != want {
		t.Errorf("the store's day holds %d tokens, want %d: 50 answers, and a%d's twice", got, want, last)
	}
	assertStoreClean(t)
}

// A restart with two open batches, one whose get answers 500 and one still in
// progress: the new engine holds both batches' reservations while it polls
// (reserve runs before receive too), and the failing batch WARNs once over
// two ticks although the other's poll succeeds between them (the WARN keys
// are per batch). Once it ends cleanly, its keys are forgotten.
func TestSummaryBatchPollErrorWarnsOnce(t *testing.T) {
	x := newBatchFixture(t, nil, "Alpha", "Bravo")
	x.tick(t, 0)
	putQueued(t, x.feed, x.now.Unix(), "Charlie")
	x.tick(t, time.Hour)
	open := openSummaryBatches(t)
	if len(open) != 2 {
		t.Fatalf("ledger %+v, want two open batches", open)
	}
	want := open[0].Reserved + open[1].Reserved
	x.api.set("msgbatch_1", "error")

	useSummaryBatch(t, x.api.srv.URL) // the restart: an engine that reserves nothing yet
	eng := procSummary
	if r := eng.Status().Reserved; r != 0 {
		t.Fatalf("a new engine reserves %d", r)
	}
	x.b = newSummaryBatcher(eng, procSummaryCfg)
	var (
		mu   sync.Mutex
		seen []int64
	)
	x.api.mu.Lock()
	x.api.onPoll = func(string) {
		mu.Lock()
		defer mu.Unlock()
		seen = append(seen, eng.Status().Reserved)
	}
	x.api.mu.Unlock()
	logs := captureLogs(t)

	x.tick(t, time.Hour+5*time.Minute)
	x.tick(t, time.Hour+10*time.Minute)

	mu.Lock()
	polled := slices.Clone(seen)
	mu.Unlock()
	if len(polled) == 0 || slices.ContainsFunc(polled, func(r int64) bool { return r != want }) {
		t.Errorf("reserved during the polls %v, want %d each time", polled, want)
	}
	if n := strings.Count(logs.String(), "summary batch not checked"); n != 1 {
		t.Errorf("%d poll WARNs over two ticks, want 1:\n%s", n, logs)
	}
	if logLine(logs, "level=WARN", "summary batch not checked", "batch=msgbatch_1", "500") == "" {
		t.Errorf("the poll WARN does not name msgbatch_1 and its 500:\n%s", logs)
	}

	x.api.set("msgbatch_1", "ended",
		succeeded(t, 0, "end_turn", answerSummary, 200, 20),
		succeeded(t, 1, "end_turn", answerSummary, 200, 20))
	x.tick(t, time.Hour+15*time.Minute)
	if open := openSummaryBatches(t); len(open) != 1 || open[0].ID != "msgbatch_2" {
		t.Fatalf("ledger %+v, want msgbatch_2 alone", open)
	}
	for k := range x.b.warned {
		if strings.HasSuffix(k, ":msgbatch_1") {
			t.Errorf("WARN key %q outlives its batch", k)
		}
	}
}

// An article whose stored size moved since its body was read is not
// written (SetSummary refuses), and counts as dropped: no "s", its queue row
// gone.
func TestSummaryBatchStaleSizeDropped(t *testing.T) {
	x := newBatchFixture(t, nil, "Alpha", "Bravo")
	logs := captureLogs(t)
	x.tick(t, 0)
	storeSQL(t, `UPDATE articles SET isize = isize + 1 WHERE id = 1`)
	storeSQL(t, `UPDATE feeds SET cb = cb + 1 WHERE id = ?`, x.feed.id)
	x.api.set("msgbatch_1", "ended",
		succeeded(t, 0, "end_turn", answerSummary, 200, 20),
		succeeded(t, 1, "end_turn", answerSummary, 200, 20))

	x.tick(t, 5*time.Minute)

	if ad, _ := articleOf(t, 0); ad.Summary != storedSummary {
		t.Errorf("a0: s %q", ad.Summary)
	}
	if ad, _ := articleOf(t, 1); ad.Summary != "" || summaryPending(t, 1) {
		t.Errorf("a1: s %q, queued %v; want neither", ad.Summary, summaryPending(t, 1))
	}
	if open := openSummaryBatches(t); len(open) != 0 {
		t.Errorf("ledger %+v, want empty", open)
	}
	if last := x.b.status(); last == nil || last.Summarized != 1 || last.Dropped != 1 {
		t.Errorf("last report %+v, want summarized 1, dropped 1", last)
	}
	if logLine(logs, `msg="summary batch received"`, "summarized=1", "dropped=1") == "" {
		t.Errorf("the receive line:\n%s", logs)
	}
	storeSQL(t, `UPDATE articles SET isize = isize - 1 WHERE id = 1`)
	storeSQL(t, `UPDATE feeds SET cb = cb - 1 WHERE id = ?`, x.feed.id)
	assertStoreClean(t)
}

// A result whose custom_id names no article drr sends is ignored with one
// WARN, however many the stream holds; the batch's own results are applied,
// the receive line counts the foreign ones, and the WARN goes with the batch.
func TestSummaryBatchForeignCustomID(t *testing.T) {
	x := newBatchFixture(t, nil, "Alpha", "Bravo")
	logs := captureLogs(t)
	x.tick(t, 0)
	foreign := func(id string) string {
		return string(mustJSON(t, map[string]any{"custom_id": id, "result": map[string]any{"type": "expired"}})) + "\n"
	}
	x.api.set("msgbatch_1", "ended",
		foreign("x9"),
		succeeded(t, 0, "end_turn", answerSummary, 200, 20),
		foreign("a"),
		succeeded(t, 1, "end_turn", answerSummary, 200, 20))

	x.tick(t, 5*time.Minute)

	if n := strings.Count(logs.String(), "a custom_id drr does not send"); n != 1 {
		t.Errorf("%d custom_id WARNs, want 1:\n%s", n, logs)
	}
	for _, id := range x.ids {
		if ad, _ := articleOf(t, id); ad.Summary != storedSummary {
			t.Errorf("article %d: s %q", id, ad.Summary)
		}
	}
	if logLine(logs, `msg="summary batch received"`, "summarized=2", "foreign=2") == "" {
		t.Errorf("the receive line does not count the foreign results:\n%s", logs)
	}
	if len(x.b.warned) != 0 {
		t.Errorf("WARN keys %v outlive the batch", x.b.warned)
	}
}

// A send the API refuses WARNs once and counts for the pace like
// a sent batch: no attempt 5 minutes on, one at the interval (no second WARN
// for the same error), and the rows go once the API takes them. Each refused
// send counts as one of its rows' sends (TestSummaryBatchFailedSendCounts), so
// a0, refused twice, is dropped, and a1, queued after the first, goes.
func TestSummaryBatchSendErrorPaces(t *testing.T) {
	x := newBatchFixture(t, nil, "Alpha")
	x.api.failCreates(http.StatusBadRequest)
	logs := captureLogs(t)

	x.tick(t, 0)
	if n := x.api.tried(); n != 1 {
		t.Fatalf("%d creates tried, want 1", n)
	}
	if logLine(logs, "level=WARN", "summary batch not sent", "articles=1") == "" {
		t.Errorf("no WARN for the refused send:\n%s", logs)
	}
	putQueued(t, x.feed, x.now.Unix(), "Bravo")

	x.tick(t, 5*time.Minute)
	if n := x.api.tried(); n != 1 {
		t.Errorf("%d creates tried 5 minutes on, want still 1", n)
	}
	x.tick(t, time.Hour)
	if n := x.api.tried(); n != 2 {
		t.Errorf("%d creates tried at the interval, want 2", n)
	}
	if n := strings.Count(logs.String(), "summary batch not sent"); n != 1 {
		t.Errorf("%d send WARNs, want 1:\n%s", n, logs)
	}

	x.api.failCreates(0)
	x.tick(t, 2*time.Hour)
	if c := x.api.created(); len(c) != 1 || !slices.Equal(c[0].customIDs(), []string{"a1"}) {
		t.Errorf("creates %+v, want one of a1", c)
	}
	if q := queuedIDs(t); len(q) != 0 {
		t.Errorf("unsent %v, want none", q)
	}
	if procSummary.Stopped() {
		t.Error("a refused send stopped the engine")
	}
}

// A batch-mode batcher with no engine (no key) and rows waiting
// says once why they are not sent, with their count; in live mode it says
// nothing.
func TestSummaryBatchNoEngineWarns(t *testing.T) {
	x := newBatchFixture(t, nil, "Alpha")
	logs := captureLogs(t)
	keyless := newSummaryBatcher(nil, procSummaryCfg)
	for _, d := range []time.Duration{0, 5 * time.Minute} {
		if err := keyless.tick(ctx, x.now.Add(d)); err != nil {
			t.Fatal(err)
		}
	}
	if n := strings.Count(logs.String(), "queued articles are not sent"); n != 1 {
		t.Errorf("%d WARNs over two ticks, want 1:\n%s", n, logs)
	}
	if logLine(logs, "level=WARN", "queued articles are not sent: "+aiOffNoKey, "waiting=1") == "" {
		t.Errorf("the WARN does not give the reason and the count:\n%s", logs)
	}

	logs.Reset()
	live := procSummaryCfg
	live.SummaryBatch = false
	if err := newSummaryBatcher(nil, live).tick(ctx, x.now); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(logs.String(), "level=WARN") {
		t.Errorf("live mode WARNed:\n%s", logs)
	}
}

// Batch mode with rows waiting and no stored summary transform
// sends nothing and says so once, with the count; a send once the transform
// is back forgets the WARN, so losing it again says so again.
func TestSummaryBatchNoTransformWarns(t *testing.T) {
	x := newBatchFixture(t, nil, "Alpha", "Bravo")
	storeSQL(t, `DELETE FROM ai_transforms WHERE name = 'summary'`)
	logs := captureLogs(t)

	x.tick(t, 0)
	x.tick(t, 5*time.Minute)

	if n := x.api.tried(); n != 0 {
		t.Fatalf("%d creates tried with no transform", n)
	}
	if n := strings.Count(logs.String(), "queued articles are not sent"); n != 1 {
		t.Errorf("%d WARNs over two ticks, want 1:\n%s", n, logs)
	}
	if logLine(logs, "level=WARN", "queued articles are not sent: no stored transform", "waiting=2") == "" {
		t.Errorf("the WARN does not give the reason and the count:\n%s", logs)
	}

	putTransform(t, "summary", summarizeSpec)
	x.tick(t, 10*time.Minute)
	if c := x.api.created(); len(c) != 1 {
		t.Fatalf("%d creates once the transform is back, want 1", len(c))
	}

	storeSQL(t, `DELETE FROM ai_transforms WHERE name = 'summary'`)
	putQueued(t, x.feed, x.now.Unix(), "Charlie")
	x.tick(t, time.Hour+10*time.Minute)
	if n := strings.Count(logs.String(), "queued articles are not sent"); n != 2 {
		t.Errorf("%d WARNs, want a second after the send:\n%s", n, logs)
	}
	if logLine(logs, "level=WARN", "queued articles are not sent", "waiting=1") == "" {
		t.Errorf("the second WARN does not count the one row:\n%s", logs)
	}
}

// A result of a type the client does not know ends its row (it is not sent
// again) and the other results are applied.
func TestSummaryBatchUnknownResultFinal(t *testing.T) {
	x := newBatchFixture(t, nil, "Alpha", "Bravo")
	logs := captureLogs(t)
	x.tick(t, 0)
	x.api.set("msgbatch_1", "ended",
		succeeded(t, 0, "end_turn", answerSummary, 200, 20),
		resultLine(t, 1, map[string]any{"type": "deferred"}))

	x.tick(t, 5*time.Minute)

	if ad, _ := articleOf(t, 0); ad.Summary != storedSummary {
		t.Errorf("a0: s %q", ad.Summary)
	}
	if summaryPending(t, 1) {
		t.Error("a1 is still queued after a result of an unknown type")
	}
	if logLine(logs, `msg="summary batch received"`, "summarized=1", "failed=1", "failed_by=unknown:1", "requeued=0") == "" {
		t.Errorf("the receive line:\n%s", logs)
	}
	assertStoreClean(t)
}

// A batch not received 72 hours after its send, whether it has not ended,
// its poll fails or its results do not read, is abandoned: the API is asked
// to cancel it, it is closed with its rows dropped, and its reservation
// counts as spent, with one WARN. An hour before that it is left alone.
func TestSummaryBatchStaleAbandoned(t *testing.T) {
	for _, tc := range []struct {
		name, state string
		results     []string
	}{
		{"not ended", "in_progress", nil},
		{"poll error", "error", nil},
		{"results error", "ended", []string{`{"custom_id":"a0","result":{"type":"succ`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := newBatchFixture(t, nil, "Alpha", "Bravo")
			logs := captureLogs(t)
			x.tick(t, 0)
			reserved := openSummaryBatches(t)[0].Reserved
			x.api.set("msgbatch_1", tc.state, tc.results...)

			x.tick(t, summaryQueueMaxAge-time.Hour)
			if open := openSummaryBatches(t); len(open) != 1 || x.api.asked("/v1/messages/batches/msgbatch_1/cancel") {
				t.Fatalf("an hour early: ledger %+v, cancel asked %v", open, x.api.asked("/v1/messages/batches/msgbatch_1/cancel"))
			}

			x.tick(t, summaryQueueMaxAge)

			if !x.api.asked("/v1/messages/batches/msgbatch_1/cancel") {
				t.Error("the API got no cancel")
			}
			if slices.ContainsFunc(openSummaryBatches(t), func(b engine.AIBatch) bool { return b.ID == "msgbatch_1" }) {
				t.Error("msgbatch_1 is still open")
			}
			if n := strings.Count(logs.String(), "summary batch abandoned"); n != 1 {
				t.Errorf("%d abandon WARNs, want 1:\n%s", n, logs)
			}
			if logLine(logs, "level=WARN", "summary batch abandoned", "batch=msgbatch_1", "age=72h0m0s",
				"requeued=0", "dropped=2", fmt.Sprintf("tokens=%d", reserved)) == "" {
				t.Errorf("the abandon WARN:\n%s", logs)
			}
			if got := procSummary.Status().DayTokens; got != reserved {
				t.Errorf("day tokens %d, want the reservation %d", got, reserved)
			}
			if got := storedDayTokens(t, time.Now().UTC().Unix()/86400); got != reserved {
				t.Errorf("the store's day holds %d, want %d", got, reserved)
			}
			// Its rows are dropped, not resent: queued before the send, they
			// are past the prune's age (a resend would be a backfill).
			if q := queuedRows(t); len(q) != 0 {
				t.Errorf("queue %+v, want the abandoned batch's rows dropped", q)
			}
			if open := openSummaryBatches(t); len(open) != 0 {
				t.Errorf("ledger %+v, want nothing sent", open)
			}
		})
	}
}

// An answer whose article no longer compacts (summary-max-input lowered
// between the send and the receive, across a restart) fails too-large, and
// its paid usage is counted all the same: the report's tokens are what the
// day got.
func TestSummaryBatchLoweredMaxInputCounts(t *testing.T) {
	x := newBatchFixture(t, nil, "Alpha")
	logs := captureLogs(t)
	x.tick(t, 0)
	x.api.set("msgbatch_1", "ended", succeeded(t, 0, "end_turn", answerSummary, 200, 20))
	useSummaryWith(t, x.api.srv.URL, func(s *summaryFlags) {
		s.SummaryBatch, s.SummaryBatchEvery, s.SummaryMaxInput = true, time.Hour, 200
	})
	b := newSummaryBatcher(procSummary, procSummaryCfg)

	if err := b.tick(ctx, x.now.Add(5*time.Minute)); err != nil {
		t.Fatal(err)
	}

	if ad, _ := articleOf(t, 0); ad.Summary != "" {
		t.Errorf("a0 has s %q", ad.Summary)
	}
	if logLine(logs, `msg="summary batch received"`, "failed_by=too-large:1", "tokens=220") == "" {
		t.Errorf("the receive line:\n%s", logs)
	}
	if got := procSummary.Status().DayTokens; got != 220 {
		t.Errorf("day tokens %d, want the report's 220", got)
	}
}
