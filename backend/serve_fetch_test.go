package main

import (
	"bufio"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"drr/engine"
	"drr/internal/jsonx"
	"drr/mod"
)

func rssServer(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/rss+xml")
		w.Write([]byte(sampleRSS)) // defined in serve_tools_test.go
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

func allowLoopback(t *testing.T) {
	t.Helper()
	prev := mod.AllowPrivateFetch()
	mod.SetAllowPrivateFetch(true)
	t.Cleanup(func() { mod.SetAllowPrivateFetch(prev) })
}

func TestRunFetchAllAndProgress(t *testing.T) {
	db, _ := setupTestDB(t)
	allowLoopback(t)
	seedFeed(t, db, &Feed{Title: "Live", URL: rssServer(t)})

	// Exactly one feed is seeded, so onFeed fires once from a single worker —
	// the unguarded append is safe here. A multi-feed caller (e.g. the SSE
	// handler) must guard onFeed; it does so by pushing to a channel.
	var seen []feedProgress
	_, err := (&FetchCmd{}).runFetch(ctx, newFetchClient(1), func(p feedProgress) {
		seen = append(seen, p)
	})
	if err != nil {
		t.Fatalf("runFetch: %v", err)
	}
	if len(seen) != 1 || seen[0].New != 1 {
		t.Fatalf("progress = %+v, want one feed with 1 new", seen)
	}
	if n := articleTotal(t); n != 1 {
		t.Fatalf("articleTotal = %d, want 1", n)
	}
}

func TestFetchSSE(t *testing.T) {
	db, _ := setupTestDB(t)
	allowLoopback(t)
	seedFeed(t, db, &Feed{Title: "Live", URL: rssServer(t)})

	srv := httptest.NewServer(newMux())
	t.Cleanup(srv.Close)
	res, err := http.Post(srv.URL+"/api/fetch", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", res.StatusCode)
	}
	body, _ := io.ReadAll(res.Body)
	s := string(body)
	if !strings.Contains(s, "event: feed") {
		t.Fatalf("stream missing feed event:\n%s", s)
	}
	// The webui's live ticker (applyFeedEvent) matches events to rows by id.
	if !strings.Contains(s, `"id":`) {
		t.Fatalf("feed event missing id field:\n%s", s)
	}
	if !strings.Contains(s, "event: done") {
		t.Fatalf("stream missing done event:\n%s", s)
	}
}

// TestFetchSSESingleFeed asserts POST /api/fetch?id=N restricts the cycle to
// that one feed: only its feed event streams, and only its articles land.
func TestFetchSSESingleFeed(t *testing.T) {
	db, _ := setupTestDB(t)
	allowLoopback(t)
	live := &Feed{Title: "Live", URL: rssServer(t)}
	other := &Feed{Title: "Other", URL: rssServer(t)}
	seedFeed(t, db, live)
	seedFeed(t, db, other)

	srv := httptest.NewServer(newMux())
	t.Cleanup(srv.Close)
	res, err := http.Post(fmt.Sprintf("%s/api/fetch?id=%d", srv.URL, live.id), "", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	s := string(body)
	if strings.Count(s, "event: feed") != 1 || !strings.Contains(s, `"Live"`) || strings.Contains(s, `"Other"`) {
		t.Fatalf("want exactly the Live feed event, got:\n%s", s)
	}
	if !strings.Contains(s, "event: done") {
		t.Fatalf("stream missing done event:\n%s", s)
	}
	if n := articleTotal(t); n != 1 {
		t.Fatalf("articleTotal = %d, want 1 (only Live fetched)", n)
	}
	if got, err := reopenDB(t).FeedByID(other.id); err != nil || got.LastOK != 0 {
		t.Fatalf("Other feed was fetched (feed %+v, err %v)", got, err)
	}
}

// A Fetch now asked for while another cycle runs (D104) streams a
// `waiting` frame first, then, once that cycle has ended, its feed's frame
// and `done`.
func TestFetchSSESaysItWaits(t *testing.T) {
	db, _ := setupTestDB(t)
	allowLoopback(t)
	held, arrived, release := heldFeed(t, db, "Held")
	live := &Feed{Title: "Live", URL: rssServer(t)}
	seedFeed(t, db, live)
	wait := startCycle(t, []int{held.id}, nil, release)
	within(t, arrived, "the running cycle at the held feed")

	srv := httptest.NewServer(newMux())
	t.Cleanup(srv.Close)
	res, err := http.Post(fmt.Sprintf("%s/api/fetch?id=%d", srv.URL, live.id), "", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	frames := bufio.NewReader(res.Body)
	first, err := frames.ReadString('\n')
	if err != nil || first != "event: waiting\n" {
		t.Fatalf("first stream line = %q (%v), want the waiting frame while the other cycle runs", first, err)
	}
	release()
	if err := wait(); err != nil {
		t.Fatalf("the running cycle: %v", err)
	}
	rest, _ := io.ReadAll(frames)
	s := string(rest)
	if !strings.HasPrefix(s, `data: {"status":"waiting"}`+"\n\n") || !strings.Contains(s, "event: feed") ||
		!strings.Contains(s, `"Live"`) || !strings.HasSuffix(s, "event: done\n"+`data: {"status":"ok"}`+"\n\n") {
		t.Fatalf("stream after the waiting frame:\n%s\nwant its data, then the Live feed's frame and done", s)
	}
	if n := feedTotal(t, live.id); n != 1 {
		t.Fatalf("Live total = %d, want 1", n)
	}
}

// An unknown id can only fail in-band: SSE has already sent 200.
func TestFetchSSESingleFeedUnknownID(t *testing.T) {
	db, _ := setupTestDB(t)
	allowLoopback(t)
	seedFeed(t, db, &Feed{Title: "Live", URL: rssServer(t)})

	srv := httptest.NewServer(newMux())
	t.Cleanup(srv.Close)
	res, err := http.Post(srv.URL+"/api/fetch?id=999", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	if !strings.Contains(string(body), "event: error") || !strings.Contains(string(body), "not found") {
		t.Fatalf("expected in-band not-found error event, got:\n%s", body)
	}
}

// A malformed id is caught before the SSE headers, so it is a plain 400.
func TestFetchSSEBadIDParam(t *testing.T) {
	_, _ = setupTestDB(t)
	srv := httptest.NewServer(newMux())
	t.Cleanup(srv.Close)
	res, err := http.Post(srv.URL+"/api/fetch?id=abc", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", res.StatusCode)
	}
}

// A cycle end that meets the store busy fails in-band with the lock hint in
// front of what failed.
func TestFetchSSELockContention(t *testing.T) {
	setupTestDB(t)
	holdStoreLock(t)
	srv := httptest.NewServer(newMux())
	t.Cleanup(srv.Close)
	evs := fetchEvents(t, srv)
	if last := evs[len(evs)-1]; last.name != "error" ||
		!strings.HasPrefix(last.str("error"), msgLockContention) || strings.Contains(last.str("error"), "file already exists") {
		t.Fatalf("last event = %+v, want an in-band error with the lock hint and no raw busy text", last)
	}
}

// One feed session that meets the store busy costs that feed alone (D75):
// the stream still carries every feed, the committed one with its article,
// and the error event names the failed session behind the lock hint rather
// than calling the whole cycle locked. One worker takes the feeds in turn;
// another connection holds the write lock through the first feed's session
// and lets go once the second feed is asked for.
func TestFetchSSEBusySessionNamesTheFeed(t *testing.T) {
	db, _ := setupTestDB(t)
	allowLoopback(t)
	globals.Workers = 1
	var order requestOrder
	var unlock func()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, n := order.arrive(r); n == 2 {
			unlock()
		}
		w.Header().Set("Content-Type", "application/rss+xml")
		w.Write([]byte(sampleRSS))
	}))
	t.Cleanup(srv.Close)
	order.seed(t, db, srv.URL, "/x", "/y")
	closeStore()
	refuseMissingStores(t) // reopens under the lock must not write (Mode Existing)
	// the cycle's open takes the short timeouts below
	t.Cleanup(engine.SetTimeoutsForTest(50*time.Millisecond, 50*time.Millisecond))
	other, conn := lockConn(t)
	t.Cleanup(func() { _ = conn.Close(); _ = other.Close() })
	if _, err := conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		t.Fatalf("take the write lock: %v", err)
	}
	unlock = sync.OnceFunc(func() {
		if _, err := conn.ExecContext(ctx, "ROLLBACK"); err != nil {
			t.Errorf("release the write lock: %v", err)
		}
	})
	t.Cleanup(unlock)

	api := httptest.NewServer(newMux())
	t.Cleanup(api.Close)
	evs := fetchEvents(t, api)
	busy, done := order.nth(0), order.nth(1)
	if busy == nil || done == nil {
		t.Fatalf("%d feed requests, want 2", order.count())
	}
	feeds := map[int]sseEvent{}
	for _, ev := range evs {
		if strings.Contains(fmt.Sprint(ev.data), "file already exists") {
			t.Errorf("event %+v leaks the raw busy text", ev)
		}
	}
	for _, ev := range evs[:len(evs)-1] {
		if ev.name != "feed" {
			t.Fatalf("event %+v before the last, want only feed events", ev)
		}
		feeds[int(ev.data["id"].(float64))] = ev
	}
	if ev := feeds[busy.id]; ev.data["new"] != 0.0 || !strings.Contains(ev.str("error"), "store busy") {
		t.Errorf("busy feed's event = %+v, want nothing stored and its session's busy error", ev)
	}
	if ev := feeds[done.id]; ev.data["new"] != 1.0 || ev.str("error") != "" {
		t.Errorf("other feed's event = %+v, want its article committed", ev)
	}
	last := evs[len(evs)-1]
	if msg := last.str("error"); last.name != "error" || msg != msgLockContention {
		t.Fatalf("last event = %+v, want the bare lock hint (feed %d's event carries its failure)", last, busy.id)
	}
	if got := reopenDB(t).Feeds(); got[busy.id].Total != 0 || got[done.id].Total != 1 {
		t.Fatalf("totals: busy feed %d, other %d; want 0 and 1", got[busy.id].Total, got[done.id].Total)
	}
}

// sseEvent is one event of the fetch stream: its name and its data object.
type sseEvent struct {
	name string
	data map[string]any
}

// str is the event's data field k as a string, "" when absent.
func (e sseEvent) str(k string) string {
	s, _ := e.data[k].(string)
	return s
}

// fetchEvents runs POST /api/fetch against a test server (postFetch) and
// parses every event of its stream.
func fetchEvents(t *testing.T, srv *httptest.Server) []sseEvent {
	t.Helper()
	body := postFetch(t, srv, "")
	var evs []sseEvent
	for block := range strings.SplitSeq(strings.TrimSpace(body), "\n\n") {
		name, data, ok := strings.Cut(block, "\ndata: ")
		ev := sseEvent{name: strings.TrimPrefix(name, "event: ")}
		if !ok || jsonx.Unmarshal([]byte(data), &ev.data) != nil {
			t.Fatalf("malformed event %q in the stream:\n%s", block, body)
		}
		evs = append(evs, ev)
	}
	if len(evs) == 0 {
		t.Fatal("empty fetch stream")
	}
	return evs
}
