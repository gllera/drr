package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"drr/engine"
)

// Per-feed commits (D75): each fan-out worker commits its own feed in its own
// short write session as soon as the feed is ready, and the cycle end stamps,
// evicts, expires and sweeps once.

// A slow feed does not hold back a fast one (D75): while feed B's server is
// still answering, feed A's article is readable and gen has moved; once B
// lands, both feeds have their rows and fetched_at is non-decreasing in id
// across the two commits (D1).
func TestFetchCommitsEachFeedAsItFinishes(t *testing.T) {
	db, _ := setupTestDB(t)
	allowLoopback(t)
	globals.Workers = max(globals.Workers, 2) // A must never wait for B's worker slot

	release := make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/b" {
			<-release
		}
		w.Header().Set("Content-Type", "application/rss+xml")
		w.Write([]byte(sampleRSS))
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(unblock) // runs before srv.Close, which waits for B's handler
	a := &Feed{Title: "A", URL: srv.URL + "/a"}
	b := &Feed{Title: "B", URL: srv.URL + "/b"}
	seedFeed(t, db, a)
	seedFeed(t, db, b)
	before := reopenDB(t).Gen()

	done := make(chan error, 1)
	go func() { done <- runOnDemandCycle(ctx, nil, nil) }()
	// finish releases B and waits for the cycle, once; the cleanup runs it on
	// every early exit, so the cycle never writes past the test.
	finish := sync.OnceValue(func() error {
		unblock()
		select {
		case err := <-done:
			return err
		case <-time.After(15 * time.Second):
			t.Error("the cycle never finished after feed B was released")
			return nil
		}
	})
	t.Cleanup(func() { _ = finish() })

	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		got := reopenDB(t)
		if ga, gb := got.Feeds()[a.id], got.Feeds()[b.id]; ga.Total > 0 && got.Gen() > before {
			if gb.Total != 0 {
				t.Fatalf("feed B total = %d while its server is still answering, want 0", gb.Total)
			}
			break
		}
		if time.Now().After(deadline) {
			ga, gen := got.Feeds()[a.id].Total, got.Gen()
			t.Fatalf("feed A total %d, gen %d → %d while feed B was still being fetched; want A committed and gen moved",
				ga, before, gen)
		}
	}

	if err := finish(); err != nil {
		t.Fatalf("cycle: %v", err)
	}
	got := reopenDB(t).Feeds()
	if got[a.id].Total != 1 || got[b.id].Total != 1 {
		t.Fatalf("totals = A %d, B %d; want 1 each", got[a.id].Total, got[b.id].Total)
	}
	arts := storedArticles(t)
	for i := 1; i < len(arts); i++ {
		if arts[i].FetchedAt < arts[i-1].FetchedAt {
			t.Fatalf("fetched_at decreases in id: %+v then %+v (D1)", arts[i-1], arts[i])
		}
	}
}

// A notify hook that blocks holds no slot (D12, D75): a feed's alert goes out
// after its worker has given back its host and worker slots, so with a single
// worker the other feed is still fetched and committed while the first alert's
// hook waits, and the cycle returns only once every alert is out, in commit
// order.
func TestFetchBlockedNotifyHookHoldsNoSlot(t *testing.T) {
	db, dir := setupTestDB(t)
	allowLoopback(t)
	globals.Workers = 1 // a slot held through the hook would starve the other feed
	alerts, first, gate := filepath.Join(dir, "notify.log"), filepath.Join(dir, "first"), filepath.Join(dir, "gate")
	// Every alert is recorded as "<feed id> <event>"; the first to run, from
	// whichever feed committed first, then blocks until the test opens the gate.
	globals.Notify = `echo "$SRR_NOTIFY_FEED_ID $SRR_NOTIFY_EVENT" >> '` + alerts + `'
if mkdir '` + first + `' 2>/dev/null; then
	while [ ! -e '` + gate + `' ]; do sleep 0.01; done
fi`
	globals.NotifyAfter = 1
	a := &Feed{Title: "A", URL: downServer(t)}
	b := &Feed{Title: "B", URL: downServer(t)}
	seedFeed(t, db, a)
	seedFeed(t, db, b)

	done := make(chan error, 1)
	go func() { done <- runOnDemandCycle(ctx, nil, nil) }()
	// finish opens the gate and waits for the cycle, once; the cleanup runs it
	// on every early exit, so the cycle never outlives the test.
	finish := sync.OnceValue(func() error {
		if err := os.WriteFile(gate, nil, 0o600); err != nil {
			t.Errorf("open the gate: %v", err)
		}
		select {
		case err := <-done:
			return err
		case <-time.After(15 * time.Second):
			t.Error("the cycle never finished after the gate opened")
			return nil
		}
	})
	t.Cleanup(func() { _ = finish() })

	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		got := reopenDB(t).Feeds()
		if got[a.id].FailStreak == 1 && got[b.id].FailStreak == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("fail streaks A %d, B %d while the first alert's hook blocks; want both feeds fetched and committed",
				got[a.id].FailStreak, got[b.id].FailStreak)
		}
	}
	select {
	case err := <-done:
		t.Fatalf("the cycle returned (%v) with an alert still undelivered", err)
	default:
	}

	if err := finish(); err != nil {
		t.Fatalf("cycle: %v", err)
	}
	data, err := os.ReadFile(alerts)
	if err != nil {
		t.Fatalf("read alerts: %v", err)
	}
	got := strings.Split(strings.TrimSpace(string(data)), "\n")
	slices.Sort(got)
	if want := []string{fmt.Sprintf("%d fail", a.id), fmt.Sprintf("%d fail", b.id)}; !slices.Equal(got, want) {
		t.Fatalf("alerts = %q, want one fail alert per feed %q", got, want)
	}
}

// A failed feed session and a failed cycle end are both reported (D75):
// runFetch joins the first feed error with the cycle end's, and the cycle's
// summary line is logged all the same. The feed's COMMIT fails on the commit
// trap's feeds trigger; the cycle end's on a second trigger, on settings.
func TestFetchReturnsTheFeedErrorAndTheCycleEndError(t *testing.T) {
	db, _ := setupTestDB(t)
	f := &Feed{Title: "Down", URL: downServer(t)}
	seedFeed(t, db, f)
	commitTrap(t)
	storeSQL(t, `CREATE TRIGGER cycle_end_trap AFTER UPDATE ON settings BEGIN INSERT INTO commit_trap VALUES (-1); END`)
	closeStore() // the next open prepares its statements over the new schema
	logs := captureLogs(t)

	err := runOnDemandCycle(ctx, nil, nil)
	if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("commit feed %d: ", f.id)) ||
		strings.Count(err.Error(), "FOREIGN KEY constraint failed") != 2 {
		t.Fatalf("cycle = %v, want the feed's failed COMMIT joined with the cycle end's", err)
	}
	if !strings.Contains(logs.String(), "fetch complete") || !strings.Contains(logs.String(), "errored=1") {
		t.Errorf("no summary line for a cycle whose end failed:\n%s", logs)
	}
}

// rssItem is one item of rssDoc: its title, which is also its guid, and its
// pubDate in unix seconds, 0 for none (a dateless item).
type rssItem struct {
	title string
	pub   int64
}

// rssDoc is an RSS document carrying items in the given order.
func rssDoc(items ...rssItem) string {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0"?><rss version="2.0"><channel><title>S</title>`)
	for _, it := range items {
		fmt.Fprintf(&b, `<item><title>%s</title><guid>%s</guid><link>https://example.com/%s</link><description>b</description>`,
			it.title, it.title, it.title)
		if it.pub != 0 {
			fmt.Fprintf(&b, `<pubDate>%s</pubDate>`, time.Unix(it.pub, 0).UTC().Format(time.RFC1123Z))
		}
		b.WriteString(`</item>`)
	}
	b.WriteString(`</channel></rss>`)
	return b.String()
}

// feedGates is an onFeed that keeps every report (progressLog) and closes the
// gate named after the reported feed's title. A feed reports after its write
// session and everything that follows its COMMIT (D75), so a closed gate
// means the feed is durable. One cycle per feedGates: a gate closes once.
type feedGates struct {
	*progressLog
	gates map[string]chan struct{}
}

func newFeedGates(titles ...string) *feedGates {
	g := &feedGates{progressLog: feedReports(), gates: map[string]chan struct{}{}}
	for _, title := range titles {
		g.gates[title] = make(chan struct{})
	}
	return g
}

func (g *feedGates) onFeed(p feedProgress) {
	g.progressLog.onFeed(p)
	if c, ok := g.gates[p.Title]; ok {
		close(c)
	}
}

// committed closes once the feed titled title has reported.
func (g *feedGates) committed(title string) <-chan struct{} { return g.gates[title] }

// within waits for c to close, failing the test after 10 s.
func within(t *testing.T, c <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-c:
	case <-time.After(10 * time.Second):
		t.Fatalf("timed out waiting for %s", what)
	}
}

// eventually polls cond until it holds, failing the test after 10 s.
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); !cond(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}

// startCycle runs runOnDemandCycle(only, onFeed) on its own goroutine and
// returns a wait for its result. The wait runs once, and runs release first:
// release frees whatever the test's handlers or hooks still hold, so it must
// be idempotent. The cleanup runs the wait too, so a test that stops early
// never leaves a handler blocked or the cycle writing past it.
func startCycle(t *testing.T, only []int, onFeed func(feedProgress), release func()) (wait func() error) {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- runOnDemandCycle(ctx, only, onFeed) }()
	wait = sync.OnceValue(func() error {
		release()
		select {
		case err := <-done:
			return err
		case <-time.After(15 * time.Second):
			t.Error("the cycle never finished")
			return nil
		}
	})
	t.Cleanup(func() { _ = wait() })
	return wait
}

// assetRef reads key's asset_refs count, and whether its row exists.
func assetRef(t *testing.T, key string) (n int64, ok bool) {
	t.Helper()
	other, conn := lockConn(t)
	defer other.Close()
	defer conn.Close()
	err := conn.QueryRowContext(ctx, `SELECT n FROM asset_refs WHERE key = ?`, key).Scan(&n)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, false
	}
	if err != nil {
		t.Fatalf("read asset_refs of %s: %v", key, err)
	}
	return n, true
}

// storeExec runs one statement on the drr.db at path through a connection of
// its own, for a goroutine that is not the test's: it waits out a writer and
// returns its error rather than failing the test.
func storeExec(path, q string, args ...any) error {
	other, err := sql.Open("sqlite", "file:"+path+"?mode=rw&_pragma=busy_timeout(5000)")
	if err != nil {
		return err
	}
	defer other.Close()
	_, err = other.ExecContext(ctx, q, args...)
	return err
}

// alertLines is the notify hook's record, one "<feed id> <event>" per alert
// in delivery order; none when the hook never ran.
func alertLines(t *testing.T, path string) []string {
	t.Helper()
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatalf("read alerts: %v", err)
	}
	if s := strings.TrimSpace(string(data)); s != "" {
		return strings.Split(s, "\n")
	}
	return nil
}

// commitFailures is every line of logs (captureLogs) that reports a failed
// feed session: the worker's ERROR, naming the feed, for each one.
func commitFailures(logs string) []string {
	var out []string
	for l := range strings.SplitSeq(logs, "\n") {
		if strings.Contains(l, `msg="feed commit failed; the feed retries next cycle"`) {
			out = append(out, l)
		}
	}
	return out
}

// assertOneCommitFailure fails the test unless logs report exactly one failed
// feed session, at ERROR, for feed id.
func assertOneCommitFailure(t *testing.T, logs string, id int) {
	t.Helper()
	got := commitFailures(logs)
	if len(got) != 1 || !strings.Contains(got[0], "level=ERROR") || !strings.Contains(got[0], fmt.Sprintf("feed.id=%d ", id)) {
		t.Errorf("failed-session lines = %q, want one ERROR for feed %d", got, id)
	}
}

// requestOrder maps a test server's paths to the feeds seeded there and
// records which feed each request asked for, in arrival order: one worker
// takes the feeds in no fixed order, so a test assigns their parts by the
// order the server sees them in.
type requestOrder struct {
	mu      sync.Mutex
	byPath  map[string]*Feed
	arrived []*Feed
}

// seed seeds one feed per path, titled by it, at base+path.
func (o *requestOrder) seed(t *testing.T, db *testDB, base string, paths ...string) {
	t.Helper()
	for _, p := range paths {
		f := &Feed{Title: p, URL: base + p}
		seedFeed(t, db, f)
		o.mu.Lock()
		if o.byPath == nil {
			o.byPath = map[string]*Feed{}
		}
		o.byPath[p] = f
		o.mu.Unlock()
	}
}

// arrive records the feed r asks for, and returns it with the count of
// requests so far, r included.
func (o *requestOrder) arrive(r *http.Request) (*Feed, int) {
	o.mu.Lock()
	defer o.mu.Unlock()
	f := o.byPath[r.URL.Path]
	o.arrived = append(o.arrived, f)
	return f, len(o.arrived)
}

// nth is the feed the i-th request (from 0) asked for, nil until it arrives.
func (o *requestOrder) nth(i int) *Feed {
	o.mu.Lock()
	defer o.mu.Unlock()
	if i < len(o.arrived) {
		return o.arrived[i]
	}
	return nil
}

// count is the number of requests so far.
func (o *requestOrder) count() int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return len(o.arrived)
}

// feeds is every seeded feed, in no particular order.
func (o *requestOrder) feeds() []*Feed {
	o.mu.Lock()
	defer o.mu.Unlock()
	out := make([]*Feed, 0, len(o.byPath))
	for _, f := range o.byPath {
		out = append(out, f)
	}
	return out
}

// Ids within a cycle (D75, spec §3.5): a feed's batch takes ids in
// publication order, dateless items first, and the feeds take theirs in
// commit order whatever their dates: there is no sort across feeds. Feed A
// lists its items as [300, dateless, 100]; feed B, every item dated before
// all of A's, is answered only once A has committed.
func TestFetchWithinFeedOrderDatelessFirstNoCrossFeedSort(t *testing.T) {
	db, _ := setupTestDB(t)
	allowLoopback(t)
	globals.Workers = max(globals.Workers, 2) // B's held request must not keep A from a worker
	const base = 1_700_000_000
	docA := rssDoc(rssItem{"a300", base + 300}, rssItem{"a-dateless", 0}, rssItem{"a100", base + 100})
	docB := rssDoc(rssItem{"b-older", base - 2000}, rssItem{"b-oldest", base - 3000})
	gates := newFeedGates("A")
	stop := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		doc := docA
		if r.URL.Path == "/b" {
			select {
			case <-gates.committed("A"):
			case <-stop:
			}
			doc = docB
		}
		w.Header().Set("Content-Type", "application/rss+xml")
		w.Write([]byte(doc))
	}))
	t.Cleanup(srv.Close)
	seedFeed(t, db, &Feed{Title: "A", URL: srv.URL + "/a"})
	seedFeed(t, db, &Feed{Title: "B", URL: srv.URL + "/b"})

	wait := startCycle(t, nil, gates.onFeed, sync.OnceFunc(func() { close(stop) }))
	within(t, gates.committed("A"), "feed A's commit")
	if err := wait(); err != nil {
		t.Fatalf("cycle: %v", err)
	}
	var got []string
	for _, a := range storedArticles(t) {
		got = append(got, a.Title)
	}
	if want := []string{"a-dateless", "a100", "a300", "b-oldest", "b-older"}; !slices.Equal(got, want) {
		t.Fatalf("titles in id order = %v, want %v (A by published, dateless first; then B, which committed second)", got, want)
	}
}

// A failed feed session costs that feed's cycle only (D75, spec §3.3): feed
// A's COMMIT fails on the commit trap, armed for A's row alone, so nothing of
// A is written — no rows, and its fetch state is the one it had, validators
// included (D11) — while feed B commits, the cycle end still runs (it stamps
// fetched_at and expires a third, unfetched feed's due article), and the
// cycle returns A's error.
func TestFetchFailedFeedCommitIsIsolated(t *testing.T) {
	db, _ := setupTestDB(t)
	allowLoopback(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", `"`+r.URL.Path+` v2"`)
		w.Header().Set("Content-Type", "application/rss+xml")
		w.Write([]byte(sampleRSS))
	}))
	t.Cleanup(srv.Close)
	a := &Feed{Title: "A", URL: srv.URL + "/a", ETag: `"/a v1"`}
	b := &Feed{Title: "B", URL: srv.URL + "/b"}
	c := &Feed{Title: "C", URL: "http://x/c", ExpireDays: 1}
	seedFeed(t, db, a)
	seedFeed(t, db, b)
	seedFeed(t, db, c)
	putArticlesAt(t, time.Now().UTC().Unix()-3*86400, &Item{Feed: c, Title: "due", Content: "c"})
	before := reopenDB(t)
	commitTrapWhen(t, fmt.Sprintf("NEW.id = %d", a.id))
	logs := captureLogs(t)

	err := runOnDemandCycle(ctx, []int{a.id, b.id}, nil)
	if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("commit feed %d: ", a.id)) ||
		!strings.Contains(err.Error(), "FOREIGN KEY constraint failed") ||
		strings.Contains(err.Error(), fmt.Sprintf("commit feed %d: ", b.id)) {
		t.Fatalf("cycle = %v, want feed %d's failed COMMIT and nothing of feed %d", err, a.id, b.id)
	}
	assertOneCommitFailure(t, logs.String(), a.id)
	after := reopenDB(t)
	if got, was := after.Feeds()[a.id], before.Feeds()[a.id]; got.Total != 0 || !fetchState(got).equal(fetchState(was)) {
		t.Fatalf("feed A after its failed session: total %d, fetch state %+v; want no rows and the state it had, %+v",
			got.Total, fetchState(got), fetchState(was))
	}
	for _, art := range storedArticles(t) {
		if art.FeedID == a.id {
			t.Fatalf("feed A has a stored article %+v after its failed session", art)
		}
	}
	if got := after.Feeds()[b.id]; got.Total != 1 || got.ETag != `"/b v2"` {
		t.Fatalf("feed B: total %d, etag %q; want its own session committed", got.Total, got.ETag)
	}
	if got := after.Feeds()[c.id].Total; got != 0 {
		t.Fatalf("feed C total = %d, want its due article expired by the cycle end", got)
	}
	if after.FetchedAt() <= before.FetchedAt() {
		t.Fatalf("fetched_at %d → %d, want it moved", before.FetchedAt(), after.FetchedAt())
	}
}

// A guard discard costs that feed alone (D75, spec §3.3): feed A, removed by
// another session while its server is still answering, is discarded with the
// guard's warning and leaves nothing behind, while feed B commits in the same
// cycle, which returns no error.
func TestFetchGuardDiscardLeavesTheOthersCommitted(t *testing.T) {
	db, _ := setupTestDB(t)
	allowLoopback(t)
	globals.Workers = max(globals.Workers, 2) // A's held request must not keep B from a worker
	arrived, removed, stop := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var once sync.Once
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/a" {
			once.Do(func() { close(arrived) })
			select {
			case <-removed:
			case <-stop:
			}
		}
		w.Header().Set("Content-Type", "application/rss+xml")
		w.Write([]byte(sampleRSS))
	}))
	t.Cleanup(srv.Close)
	a := &Feed{Title: "A", URL: srv.URL + "/a"}
	b := &Feed{Title: "B", URL: srv.URL + "/b"}
	seedFeed(t, db, a)
	seedFeed(t, db, b)
	logs := captureLogs(t)
	reports := feedReports()

	wait := startCycle(t, nil, reports.onFeed, sync.OnceFunc(func() { close(stop) }))
	within(t, arrived, "feed A's request")
	if err := db.RemoveFeed(ctx, a.id); err != nil {
		t.Fatalf("remove feed A during its fetch: %v", err)
	}
	close(removed)
	if err := wait(); err != nil {
		t.Fatalf("cycle = %v, want nil: a guard discard is not an error", err)
	}
	if !strings.Contains(logs.String(), "feed removed during the fan-out; discarding its fetch") {
		t.Errorf("no discard warning for the removed feed:\n%s", logs)
	}
	if p := reports.of(a.id); p.New != 0 || p.Error != "discarded: the feed was removed during its fetch" {
		t.Errorf("feed A reported %+v; want nothing stored and the discard as its error", p)
	}
	if p := reports.of(b.id); p.New != 1 || p.Error != "" {
		t.Errorf("feed B reported %+v; want its one article stored", p)
	}
	got := reopenDB(t).Feeds()
	if _, ok := got[a.id]; ok {
		t.Fatalf("feed A is back after its removal: %+v", got[a.id])
	}
	if got[b.id].Total != 1 {
		t.Fatalf("feed B total = %d, want its record committed", got[b.id].Total)
	}
	if arts := storedArticles(t); len(arts) != 1 || arts[0].FeedID != b.id {
		t.Fatalf("stored = %+v, want B's one article only", arts)
	}
}

// A graceful stop keeps what is ready (D75, spec §3.3). The loop's shutdown
// cancels the cycle once the grace runs out: a feed fetched by then commits,
// a feed whose request the cancellation cuts records nothing, runs no session
// and is counted as cancelled, a feed not started is neither fetched nor
// counted, and the cycle end runs. One worker takes the three feeds one at a
// time, so the server's request order assigns the parts: the first request is
// answered at once, the second is held until the cancellation reaches it, and
// a third must never come.
func TestFetchShutdownCommitsReadyFeeds(t *testing.T) {
	db, _ := setupTestDB(t)
	allowLoopback(t)
	globals.Workers = 1
	orig := shutdownGrace
	shutdownGrace = 20 * time.Millisecond
	t.Cleanup(func() { shutdownGrace = orig })

	var order requestOrder
	held, cut, stop := make(chan struct{}), make(chan struct{}), make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, n := order.arrive(r)
		switch n {
		case 1:
			w.Header().Set("Content-Type", "application/rss+xml")
			w.Write([]byte(sampleRSS))
		case 2:
			close(held)
			select {
			case <-r.Context().Done():
				close(cut)
			case <-stop:
			}
		default:
			http.Error(w, "a feed the shutdown kept from starting was fetched", http.StatusInternalServerError)
		}
	}))
	t.Cleanup(srv.Close)
	order.seed(t, db, srv.URL, "/x", "/y", "/z")
	before := reopenDB(t)
	logs := captureLogs(t)

	loopCtx, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- (&FetchCmd{Interval: time.Hour}).fetchLoop(loopCtx, newFetchClient(1)) }()
	// finish shuts the loop down and waits for it, once; the cleanup runs it
	// on every early exit, so the loop never outlives the test.
	finish := sync.OnceValue(func() error {
		cancel()
		close(stop)
		select {
		case err := <-done:
			return err
		case <-time.After(15 * time.Second):
			t.Error("the loop never returned after its shutdown")
			return nil
		}
	})
	t.Cleanup(func() { _ = finish() })

	// One worker: the second request means the first feed's worker is done,
	// its session committed, and the third feed waits for the worker.
	within(t, held, "the second feed's request")
	ready, inFlight := order.nth(0), order.nth(1)
	mid := reopenDB(t)
	if got := mid.Feeds()[ready.id].Total; got != 1 {
		t.Fatalf("feed %s total = %d once the next feed was asked for, want its article committed", ready.Title, got)
	}
	cancel() // the shutdown: the cycle is cancelled when the grace runs out
	within(t, cut, "the cancellation reaching the held request")
	if err := finish(); err != nil {
		t.Fatalf("loop = %v, want nil on shutdown", err)
	}

	if requests := order.count(); requests != 2 {
		t.Fatalf("%d requests, want 2: a feed not started when the cycle was cancelled must not be fetched", requests)
	}
	// The feed not started is not counted; the cut one recorded nothing (no
	// error either), so it ran no session and counts as cancelled; the ready
	// one was fetched and committed.
	if want := "fetched=1 failed=0 cancelled=1 committed=1 discarded=0 errored=0"; !strings.Contains(logs.String(), want) {
		t.Fatalf("cycle summary does not read %q:\n%s", want, logs)
	}
	after := reopenDB(t)
	if got := after.Feeds()[ready.id].Total; got != 1 {
		t.Fatalf("feed %s total = %d after the shutdown, want 1", ready.Title, got)
	}
	for _, f := range order.feeds() {
		part := "not started"
		switch f {
		case ready:
			continue
		case inFlight:
			part = "cut in flight"
		}
		got, was := after.Feeds()[f.id], before.Feeds()[f.id]
		if got.Total != 0 || !fetchState(got).equal(fetchState(was)) {
			t.Errorf("feed %s (%s) after the shutdown: total %d, fetch state %+v; want nothing of it written (it had %+v)",
				f.Title, part, got.Total, fetchState(got), fetchState(was))
		}
	}
	// Since the ready feed's commit nothing else wrote but the cycle end: its
	// stamp moved fetched_at, or bumped gen in the same second (D43).
	if after.FetchedAt() == mid.FetchedAt() && after.Gen() == mid.Gen() {
		t.Fatalf("fetched_at %d and gen %d unchanged since the ready feed's commit; want the cycle end to have run",
			after.FetchedAt(), after.Gen())
	}
}

// D102: a fetch the cancellation cuts in its pipeline commits
// nothing. The feed's one item is held in an external step when the on-demand
// cycle is cancelled (the reader's feed card closed, drr_fetch aborted); the
// kill fails the step, which drops the item with its GUID already in the
// window. Recording that fetch would store its ETag and its window, and the
// item would never come back: the fetch is cut instead, runs no session and
// is not reported, and the feed's fetch state and seen rows stay as they were.
func TestFetchCutInItsPipelineCommitsNothing(t *testing.T) {
	db, _ := setupTestDB(t)
	allowLoopback(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("ETag", `"v1"`)
		w.Header().Set("Content-Type", "application/rss+xml")
		w.Write([]byte(sampleRSS))
	}))
	t.Cleanup(srv.Close)
	inPipe := filepath.Join(t.TempDir(), "in-pipe")
	f := &Feed{Title: "Cut", URL: srv.URL, Pipe: []string{fmt.Sprintf(`touch '%s'; exec sleep 30`, inPipe)}}
	seedFeed(t, db, f)
	before := reopenDB(t).Feeds()[f.id]
	logs := captureLogs(t)

	cycleCtx, cancel := context.WithCancel(ctx)
	var reported atomic.Int32
	done := make(chan error, 1)
	go func() {
		done <- runOnDemandCycle(cycleCtx, []int{f.id}, func(feedProgress) { reported.Add(1) })
	}()
	// stop cancels the cycle and waits for it, once; the cleanup runs it on
	// every early exit, so the cycle never outlives the test.
	stop := sync.OnceValue(func() error {
		cancel()
		select {
		case err := <-done:
			return err
		case <-time.After(15 * time.Second):
			t.Error("the cycle never finished")
			return nil
		}
	})
	t.Cleanup(func() { _ = stop() })
	eventually(t, "the feed's item in its pipe step", func() bool {
		_, err := os.Stat(inPipe)
		return err == nil
	})
	if err := stop(); err != nil {
		t.Fatalf("cycle = %v, want nil: a cut feed is no failure", err)
	}

	if n := reported.Load(); n != 0 {
		t.Errorf("the cut feed was reported %d times, want never", n)
	}
	if want := "fetched=0 failed=0 cancelled=1 committed=0 discarded=0 errored=0"; !strings.Contains(logs.String(), want) {
		t.Errorf("cycle summary does not read %q:\n%s", want, logs)
	}
	got := reopenDB(t).Feeds()[f.id]
	if got.Total != 0 || !fetchState(got).equal(fetchState(before)) {
		t.Errorf("feed after the cut: total %d, fetch state %+v; want nothing written (it had %+v)",
			got.Total, fetchState(got), fetchState(before))
	}
	if rows := seenRows(t, f.id)[f.id]; len(rows) != 0 {
		t.Errorf("seen rows after the cut = %v, want none: the window must not advance", rows)
	}
}

// The sweep runs at the cycle end only (D75, spec §3.2): a zero-reference
// asset that a slow feed's uploader finds on disk, and so does not store
// again, survives a faster feed's earlier commit, and the slow feed's commit
// references it before the cycle end sweeps. The media feed's own key is
// planted at n = 0 (as an expiry leaves a key until the sweep after it), and
// the feed is held in its asset-peek command, which runs before the
// uploader's existence check, until the plain feed has committed.
func TestFetchSweepsOnlyAtTheCycleEnd(t *testing.T) {
	media, plain, key, dir := mediaFixture(t)
	globals.Workers = max(globals.Workers, 2) // the held media feed must not keep the plain one from a worker
	path := filepath.Join(dir, filepath.FromSlash(key))
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(jpegBytes), 0o640); err != nil {
		t.Fatal(err)
	}
	storeSQL(t, `INSERT INTO asset_refs(key, n, owner_feed, size) VALUES (?, 0, NULL, ?)`, key, len(jpegBytes))
	planted, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	gate := filepath.Join(t.TempDir(), "gate")
	globals.AssetPeek = fakeProcess(t, `while [ ! -e '`+gate+`' ]; do sleep 0.01; done
echo '{"mimetype":"image/jpeg","extension":".jpg","supported":true}'`)
	gates := newFeedGates(plain.Title)
	openGate := sync.OnceFunc(func() {
		if err := os.WriteFile(gate, nil, 0o600); err != nil {
			t.Errorf("open the gate: %v", err)
		}
	})

	wait := startCycle(t, nil, gates.onFeed, openGate)
	within(t, gates.committed(plain.Title), "the plain feed's commit")
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("the zero-reference asset after the plain feed's commit: %v; want it kept, a feed session never sweeps", err)
	}
	if n, ok := assetRef(t, key); !ok || n != 0 {
		t.Fatalf("asset_refs after the plain feed's commit: n %d, row %v; want the row at n = 0", n, ok)
	}
	if got := feedTotal(t, media.id); got != 0 {
		t.Fatalf("media total = %d while its peek is held, want 0", got)
	}

	openGate()
	if err := wait(); err != nil {
		t.Fatalf("cycle: %v", err)
	}
	now, err := os.Stat(path)
	if err != nil {
		t.Fatalf("the asset after the cycle end's sweep: %v; want it kept, the media feed's commit references it", err)
	}
	if !os.SameFile(planted, now) {
		t.Fatal("the asset was stored again; want the uploader to have found it on disk and skipped the upload")
	}
	if n, ok := assetRef(t, key); !ok || n != 1 {
		t.Fatalf("asset_refs after the cycle: n %d, row %v; want n = 1", n, ok)
	}
	if f := reopenDB(t).Feeds()[media.id]; f.Total != 1 || f.AssetBytes != int64(len(jpegBytes)) {
		t.Fatalf("media feed: total %d, ab %d; want 1 and %d (its own key, charged at its commit)", f.Total, f.AssetBytes, len(jpegBytes))
	}
	assertStoreClean(t)
}

// A quiet cycle still stamps (D75, spec §3.2): when every feed answers 304, no
// feed session appends anything, yet the cycle end moves settings.fetched_at
// to its own stamp — the reader shows it and the watchdog alerts on it. A
// cycle end whose stamp equals the stored one, as a second cycle in the same
// second has, moves gen instead (D43). A stored fetched_at ahead of the clock
// pins that stamp (D1: max(now, fetched_at)).
func TestFetchQuietCycleStillStamps(t *testing.T) {
	db, _ := setupTestDB(t)
	allowLoopback(t)
	var quiet atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("If-None-Match") == `"v1"` {
			quiet.Add(1)
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", `"v1"`)
		w.Header().Set("Content-Type", "application/rss+xml")
		w.Write([]byte(sampleRSS))
	}))
	t.Cleanup(srv.Close)
	seedFeed(t, db, &Feed{Title: "A", URL: srv.URL + "/a", ETag: `"v1"`})
	seedFeed(t, db, &Feed{Title: "B", URL: srv.URL + "/b", ETag: `"v1"`})
	before := reopenDB(t)

	start := time.Now().UTC().Unix()
	if err := runOnDemandCycle(ctx, nil, nil); err != nil {
		t.Fatalf("cycle 1: %v", err)
	}
	end := time.Now().UTC().Unix()
	got := reopenDB(t)
	if q, n := quiet.Load(), articleTotal(t); q != 2 || n != 0 {
		t.Fatalf("304 answers %d, articles %d; want one 304 per feed and nothing stored", q, n)
	}
	if fa := got.FetchedAt(); fa < start || fa > end || fa == before.FetchedAt() {
		t.Fatalf("fetched_at %d → %d, want the cycle end's stamp, in [%d, %d]", before.FetchedAt(), fa, start, end)
	}

	pinned := end + 3600
	storeSQL(t, `UPDATE settings SET value = ? WHERE key = 'fetched_at'`, pinned)
	mid := reopenDB(t)
	if err := runOnDemandCycle(ctx, nil, nil); err != nil {
		t.Fatalf("cycle 2: %v", err)
	}
	after := reopenDB(t)
	if q, n := quiet.Load(), articleTotal(t); q != 4 || n != 0 {
		t.Fatalf("304 answers %d, articles %d after cycle 2; want 4 and nothing stored", q, n)
	}
	if after.FetchedAt() != pinned || after.Gen() <= mid.Gen() {
		t.Fatalf("fetched_at %d, gen %d → %d; want fetched_at kept at %d and gen moved (D43)",
			after.FetchedAt(), mid.Gen(), after.Gen(), pinned)
	}
}

// The cycle end ages the seen pool out (D75, spec §3.1): a feed session
// evicts only when it stamped, so a quiet feed's rows past their horizon go
// at the cycle end alone. Both feeds answer 304, so no session stamps and
// none can have evicted; feed A's stale row goes, its row of today stays.
func TestFetchCycleEndAgesOutAQuietFeedsSeenRows(t *testing.T) {
	db, _ := setupTestDB(t)
	allowLoopback(t)
	var quiet atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("If-None-Match") == `"v1"` {
			quiet.Add(1)
			w.WriteHeader(http.StatusNotModified)
			return
		}
		http.Error(w, "the feed's validator was not sent", http.StatusInternalServerError)
	}))
	t.Cleanup(srv.Close)
	a := &Feed{Title: "A", URL: srv.URL + "/a", ETag: `"v1"`}
	b := &Feed{Title: "B", URL: srv.URL + "/b", ETag: `"v1"`}
	seedFeed(t, db, a)
	seedFeed(t, db, b)
	today := time.Now().UTC().Unix() / 86400
	stale := today - int64(a.dedupDays(reopenDB(t).DedupDays())) - 10
	storeSQL(t, `INSERT INTO seen(feed_id, hash, day) VALUES (?, 1, ?), (?, 2, ?)`, a.id, stale, a.id, today)

	if err := runOnDemandCycle(ctx, nil, nil); err != nil {
		t.Fatalf("cycle: %v", err)
	}
	if q, n := quiet.Load(), articleTotal(t); q != 2 || n != 0 {
		t.Fatalf("304 answers %d, articles %d; want one 304 per feed and nothing stored, so no session stamped", q, n)
	}
	if got := seenRows(t, a.id)[a.id]; len(got) != 1 || got[2] != today {
		t.Fatalf("feed A seen rows = %v, want only hash 2 at day %d: the row at day %d is past the horizon", got, today, stale)
	}
}

// Alerts follow feed commit order (D12, per feed session since D75).
func TestFetchAlertsFollowFeedCommitOrder(t *testing.T) {
	// Feed A crosses the fail threshold and commits first; its alert is held
	// before it records itself while feed B, answered only then, commits
	// second: B's alert waits its turn, and the hook records A, then B.
	t.Run("A then B", func(t *testing.T) {
		db, dir := setupTestDB(t)
		allowLoopback(t)
		globals.Workers = max(globals.Workers, 2) // B's held request must not keep A from a worker
		answerB, stop := make(chan struct{}), make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/b" {
				select {
				case <-answerB:
				case <-stop:
				}
			}
			http.Error(w, "down", http.StatusInternalServerError)
		}))
		t.Cleanup(srv.Close)
		a := &Feed{Title: "A", URL: srv.URL + "/a"}
		b := &Feed{Title: "B", URL: srv.URL + "/b"}
		seedFeed(t, db, a)
		seedFeed(t, db, b)
		alerts, gate := filepath.Join(dir, "notify.log"), filepath.Join(dir, "gate")
		// A's alert waits for the gate BEFORE recording itself: an alert that
		// overtook it would be recorded first.
		globals.Notify = fmt.Sprintf(`if [ "$SRR_NOTIFY_FEED_ID" = %d ]; then
	while [ ! -e '%s' ]; do sleep 0.01; done
fi
echo "$SRR_NOTIFY_FEED_ID $SRR_NOTIFY_EVENT" >> '%s'`, a.id, gate, alerts)
		globals.NotifyAfter = 1
		_, next := tapNotify(t)
		openGate := sync.OnceFunc(func() {
			if err := os.WriteFile(gate, nil, 0o600); err != nil {
				t.Errorf("open the gate: %v", err)
			}
		})
		releaseB := sync.OnceFunc(func() { close(answerB) })

		wait := startCycle(t, nil, nil, sync.OnceFunc(func() { close(stop); openGate() }))
		if l := next(); l != "feed notify fail" {
			t.Fatalf("first notify line = %q, want feed A's fail alert under way", l)
		}
		releaseB()
		if l := next(); l != "notify waiting for an earlier commit's alerts" {
			t.Fatalf("feed B logged %q while A's alert was held, want it to wait its turn", l)
		}
		openGate()
		if err := wait(); err != nil {
			t.Fatalf("cycle: %v", err)
		}
		if got, want := alertLines(t, alerts), []string{fmt.Sprintf("%d fail", a.id), fmt.Sprintf("%d fail", b.id)}; !slices.Equal(got, want) {
			t.Fatalf("alerts = %q, want %q (commit order)", got, want)
		}
	})

	// A feed whose session takes its turn and then fails its COMMIT fires
	// nothing, and hands its turn off rather than wait in its slot for an
	// earlier alert still running: with one worker and the first alert held,
	// the next feed is still fetched and committed, and its alert arrives
	// once the first is out. The server's request order assigns the parts:
	// the second feed asked for is the one the commit trap is armed for.
	t.Run("a failed commit fires none", func(t *testing.T) {
		db, dir := setupTestDB(t)
		allowLoopback(t)
		globals.Workers = 1 // a slot the failed session kept would starve the last feed
		alerts, first, gate := filepath.Join(dir, "notify.log"), filepath.Join(dir, "first"), filepath.Join(dir, "gate")
		globals.Notify = `if mkdir '` + first + `' 2>/dev/null; then
	while [ ! -e '` + gate + `' ]; do sleep 0.01; done
fi
echo "$SRR_NOTIFY_FEED_ID $SRR_NOTIFY_EVENT" >> '` + alerts + `'`
		globals.NotifyAfter = 1
		dbPath := filepath.Join(dir, engine.FileName)
		var order requestOrder
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if f, n := order.arrive(r); n == 2 {
				if err := storeExec(dbPath, `INSERT INTO trap_target VALUES (?)`, f.id); err != nil {
					t.Errorf("arm the trap for feed %d: %v", f.id, err)
				}
			}
			http.Error(w, "down", http.StatusInternalServerError)
		}))
		t.Cleanup(srv.Close)
		order.seed(t, db, srv.URL, "/x", "/y", "/z")
		storeSQL(t, `CREATE TABLE trap_target(id INTEGER)`)
		commitTrapWhen(t, `NEW.id IN (SELECT id FROM trap_target)`)
		openGate := sync.OnceFunc(func() {
			if err := os.WriteFile(gate, nil, 0o600); err != nil {
				t.Errorf("open the gate: %v", err)
			}
		})

		logs := captureLogs(t)
		wait := startCycle(t, nil, nil, openGate)
		eventually(t, "the third feed's failure committed while the first alert is held", func() bool {
			f := order.nth(2)
			return f != nil && reopenDB(t).Feeds()[f.id].FailStreak == 1
		})
		if got := alertLines(t, alerts); len(got) != 0 {
			t.Fatalf("alerts %q recorded while the first is held, want none yet", got)
		}
		openGate()
		err := wait()
		p, q, r := order.nth(0), order.nth(1), order.nth(2)
		if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("commit feed %d: ", q.id)) {
			t.Fatalf("cycle = %v, want feed %d's failed COMMIT", err, q.id)
		}
		assertOneCommitFailure(t, logs.String(), q.id)
		if got, want := alertLines(t, alerts), []string{fmt.Sprintf("%d fail", p.id), fmt.Sprintf("%d fail", r.id)}; !slices.Equal(got, want) {
			t.Fatalf("alerts = %q, want %q: none for the failed commit, the others in commit order", got, want)
		}
		if got := reopenDB(t).Feeds()[q.id].FailStreak; got != 0 {
			t.Fatalf("trapped feed's fail streak = %d, want 0 (nothing committed)", got)
		}
	})
}

// A panic in an alert's delivery is recovered (D75): the delivery runs on a
// goroutine of its own, out of reach of the cycle's recovery, where an
// unrecovered panic would end `drr serve`. Its turn is still passed on, so
// the next alert is not stranded behind it.
func TestFetchAlertHandOffRecoversAPanic(t *testing.T) {
	setupTestDB(t)
	logs := captureLogs(t)
	res := &fetchResults{}
	// A nil feed makes the hook's environment panic before any command runs.
	res.handOff(ctx, &alertDelivery{turn: takeNotifyTurn(), alerts: []notifyAlert{{event: notifyFail}}})
	res.alerts.Wait()
	next, passed := takeNotifyTurn(), make(chan struct{})
	go func() {
		next.done() // waits for the panicked delivery's turn first
		close(passed)
	}()
	within(t, passed, "the turn after the panicked delivery")
	if !strings.Contains(logs.String(), `msg="alert delivery panicked; recovered"`) {
		t.Fatalf("no recovered panic logged:\n%s", logs)
	}
}
