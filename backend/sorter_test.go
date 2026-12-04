package main

// The sorting rounds' tests (D136, the categories design §4 and
// §5.2): a real store and a fake Messages API (categorize_test.go's
// fakeMessages) whose answers each test scripts, never the real API. The
// rounds' isolation rules (sorter.go's header) are pinned here: a failing
// batch is split in halves, two failing calls in a row are an outage that
// marks nothing, a lone failure counts only once a later call succeeds, and
// what a round leaves unresolved is tried first by the next one.

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/alecthomas/kong"

	"drr/engine"
	"drr/internal/jsonx"
)

// requestBatch decodes the articles one Messages request carried.
func requestBatch(t *testing.T, body []byte) []sortArticle {
	t.Helper()
	var req struct {
		Messages []struct {
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"messages"`
	}
	if err := jsonx.Unmarshal(body, &req); err != nil || len(req.Messages) != 1 || len(req.Messages[0].Content) != 1 {
		t.Errorf("not a sorting request (%v): %s", err, body)
		return nil
	}
	var arts []sortArticle
	if err := jsonx.Unmarshal([]byte(req.Messages[0].Content[0].Text), &arts); err != nil {
		t.Errorf("the batch is not a JSON array of articles: %v", err)
	}
	return arts
}

// sentBatches is the article ids of every request the fake received, in
// request order.
func sentBatches(t *testing.T, f *fakeMessages) [][]int64 {
	t.Helper()
	var out [][]int64
	for _, r := range f.requests() {
		var ids []int64
		for _, a := range requestBatch(t, r.body) {
			ids = append(ids, a.ID)
		}
		out = append(out, ids)
	}
	return out
}

// sortAnswer answers each request with paths(a) for every article it
// carried; a nil slice leaves the article out of the answer.
func sortAnswer(t *testing.T, paths func(a sortArticle) []string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read the request: %v", err)
		}
		results := []map[string]any{}
		for _, a := range requestBatch(t, body) {
			if p := paths(a); p != nil {
				results = append(results, map[string]any{"id": a.ID, "paths": p})
			}
		}
		b, err := jsonEncode(map[string]any{"results": results})
		if err != nil {
			t.Errorf("encode the answer: %v", err)
		}
		replyMessage("end_turn", strings.TrimSpace(string(b)))(w, r)
	}
}

// everyArticle answers every article with paths.
func everyArticle(paths ...string) func(sortArticle) []string {
	return func(sortArticle) []string { return paths }
}

// refusing answers like the model refusing any batch that holds one of bad,
// and with paths for every article of any other batch.
func refusing(t *testing.T, bad []int64, paths ...string) http.HandlerFunc {
	ok := sortAnswer(t, everyArticle(paths...))
	return func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		for _, a := range requestBatch(t, body) {
			if slices.Contains(bad, a.ID) {
				replyMessage("refusal", "")(w, r)
				return
			}
		}
		r.Body = io.NopCloser(strings.NewReader(string(body)))
		ok(w, r)
	}
}

// desc is the ids hi down to lo, a round's newest-first order.
func desc(hi, lo int64) []int64 {
	var out []int64
	for id := hi; id >= lo; id-- {
		out = append(out, id)
	}
	return out
}

// testFeed is the invented feed the rounds' articles come from.
func testFeed() *Feed {
	return &Feed{Title: "Example News", URL: "https://news.example/feed", Tag: "news"}
}

// sortFixture is a fresh store with testFeed, the given top-level branches
// (their ids by name) and n articles fetched now, ids 0 to n-1.
func sortFixture(t *testing.T, n int, branches ...string) (*Feed, map[string]int64) {
	t.Helper()
	db, _ := setupTestDB(t)
	f := testFeed()
	seedFeed(t, db, f)
	ids := addBranches(t, branches...)
	addArticles(t, f, n)
	return f, ids
}

// addBranches adds top-level branches in a write session of their own, each
// moving ctv, and opts every feed in on the tree (claimAllOnTree).
func addBranches(t *testing.T, names ...string) map[string]int64 {
	t.Helper()
	out := map[string]int64{}
	if err := withDB(true, func(ctx context.Context, db *DB) error {
		for _, n := range names {
			id, err := db.Tx().AddCategory(ctx, engine.NewCategory{Parent: engine.TopLevel, Name: n})
			if err != nil {
				return err
			}
			out[n] = id
		}
		return claimAllOnTree(ctx, db)
	}); err != nil {
		t.Fatalf("add branches: %v", err)
	}
	return out
}

// claimAllOnTree makes the tree's feed sources exactly the store's feeds
// that no branch claims, by feed or by tag, in db's write session
// (D138): it moves ctv when that set changed, and marks a release when
// it dropped one. The tests written when every article was sorted reach it
// through their fixtures (sortFixture, addBranches, addTree, setSources), so
// they sort every article as they did: one no branch claims over the whole
// tree (D136), one a branch claims within its subtree (D137), since a tree
// claim on its feed would beat the branch's on its tag. The tree's tag
// sources are left alone. The opt-in tests build their claims themselves
// (growTree, claimOnTree). It claims feeds one by one, so a fixture with more
// than engine.MaxTreeSources feeds would hit the cap.
func claimAllOnTree(ctx context.Context, db *DB) error {
	cats, err := db.Tx().Categories(ctx)
	if err != nil {
		return err
	}
	feeds, err := db.Feeds(ctx)
	if err != nil {
		return err
	}
	branches := newScopeIndex(cats, nil, nil)
	want := []int64{}
	for id, f := range feeds {
		if _, claimed := branches.of(engine.ArticleSource{Feed: int64(id), Tag: f.Tag}); !claimed {
			want = append(want, int64(id))
		}
	}
	slices.Sort(want)
	_, err = db.Tx().SetRootSources(ctx, nil, &want)
	return err
}

// unclaimOnTree drops feeds from the tree's feed sources in db's write
// session, so that a branch may claim them (a source has one holder,
// D138).
func unclaimOnTree(ctx context.Context, db *DB, feeds []int64) error {
	if len(feeds) == 0 {
		return nil
	}
	_, have, err := db.Tx().RootSources(ctx)
	if err != nil {
		return err
	}
	keep := slices.DeleteFunc(have, func(f int64) bool { return slices.Contains(feeds, f) })
	_, err = db.Tx().SetRootSources(ctx, nil, &keep)
	return err
}

// claimOnTree makes the tree's own sources exactly tags and feeds through the
// engine (D138): a change moves ctv, and one that drops a source marks
// a release.
func claimOnTree(t *testing.T, tags []string, feeds ...*Feed) {
	t.Helper()
	ids := feedIDs(feeds)
	if err := withDB(true, func(ctx context.Context, db *DB) error {
		_, err := db.Tx().SetRootSources(ctx, &tags, &ids)
		return err
	}); err != nil {
		t.Fatalf("set the tree's sources: %v", err)
	}
}

// releasePending reports whether the store marks a release (crel,
// D138).
func releasePending(t *testing.T) bool {
	t.Helper()
	var p bool
	if err := withDB(false, func(ctx context.Context, db *DB) (err error) {
		p, err = db.Tx().ReleasePending(ctx)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return p
}

// addArticles stores n articles of f fetched now, as one batch.
func addArticles(t *testing.T, f *Feed, n int) {
	t.Helper()
	items := make([]*Item, n)
	for i := range items {
		items[i] = &Item{Feed: f, Title: fmt.Sprintf("Article %d", i), Content: "<p>Some text.</p>", Link: "https://news.example/a"}
	}
	putArticles(t, items...)
}

// sortRow is one category_sorts row.
type sortRow struct {
	tv            int64
	state, misses int
}

// sortRows reads category_sorts through a connection of its own.
func sortRows(t *testing.T) map[int64]sortRow {
	t.Helper()
	other, conn := lockConn(t)
	defer other.Close()
	defer conn.Close()
	rows, err := conn.QueryContext(ctx, `SELECT article_id, tv, state, misses FROM category_sorts`)
	if err != nil {
		t.Fatalf("read category_sorts: %v", err)
	}
	defer rows.Close()
	out := map[int64]sortRow{}
	for rows.Next() {
		var id int64
		var r sortRow
		if err := rows.Scan(&id, &r.tv, &r.state, &r.misses); err != nil {
			t.Fatal(err)
		}
		out[id] = r
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// catHits reads category_hits through a connection of its own: each
// article's categories, ascending.
func catHits(t *testing.T) map[int64][]int64 {
	t.Helper()
	other, conn := lockConn(t)
	defer other.Close()
	defer conn.Close()
	rows, err := conn.QueryContext(ctx, `SELECT article_id, category FROM category_hits ORDER BY article_id, category`)
	if err != nil {
		t.Fatalf("read category_hits: %v", err)
	}
	defer rows.Close()
	out := map[int64][]int64{}
	for rows.Next() {
		var id, c int64
		if err := rows.Scan(&id, &c); err != nil {
			t.Fatal(err)
		}
		out[id] = append(out[id], c)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// treeVersion is the store's ctv.
func treeVersion(t *testing.T) int64 {
	t.Helper()
	var tv int64
	if err := withDB(false, func(ctx context.Context, db *DB) (err error) {
		tv, err = db.Tx().CategoryTreeVersion(ctx)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return tv
}

// wantSorted fails unless exactly ids are sorted (state 1) and nothing else
// has a sorts row.
func wantSorted(t *testing.T, ids ...int64) {
	t.Helper()
	rows := sortRows(t)
	for _, id := range ids {
		if r, ok := rows[id]; !ok || r.state != 1 {
			t.Errorf("article %d: sorts row %+v (present %v), want sorted", id, r, ok)
		}
	}
	if len(rows) != len(ids) {
		t.Errorf("%d sorts rows, want %d: %v", len(rows), len(ids), rows)
	}
}

func newTestSorter(t *testing.T, baseURL string, calls int) *sorter {
	t.Helper()
	f := testCategorizeFlags(t, baseURL)
	f.CategorizeCalls = calls
	s, err := newSorter(f)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// allRound runs one round over every id with the sorter's budget.
func allRound(t *testing.T, s *sorter) (int, error) {
	t.Helper()
	return s.round(ctx, 0, math.MaxInt64, s.calls)
}

// setProcSorter installs s as the process's sorter for one test.
func setProcSorter(t *testing.T, s *sorter) {
	t.Helper()
	procSorter = s
	t.Cleanup(func() { procSorter = nil })
}

// runSorter runs s.run on a goroutine until the returned stop, which
// cancels it and waits for it to return (also a cleanup).
func runSorter(t *testing.T, s *sorter) (stop func()) {
	t.Helper()
	c, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.run(c)
	}()
	stop = sync.OnceFunc(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Error("the sorter did not stop")
		}
	})
	t.Cleanup(stop)
	return stop
}

// heldMessages is a fake whose first request waits at the fake until the
// returned release (or the client's cancellation), then answers through
// reply like every later request. arrived closes when the first request is
// in.
func heldMessages(t *testing.T, reply http.HandlerFunc) (f *fakeMessages, arrived <-chan struct{}, release func()) {
	t.Helper()
	in, out := make(chan struct{}), make(chan struct{})
	var first atomic.Bool
	f = newFakeMessages(t, func(w http.ResponseWriter, r *http.Request) {
		if first.CompareAndSwap(false, true) {
			close(in)
			select {
			case <-out:
			case <-r.Context().Done():
				return
			}
		}
		reply(w, r)
	})
	release = sync.OnceFunc(func() { close(out) })
	t.Cleanup(release) // runs before the server's Close, which waits for the handler
	return f, in, release
}

type roundResult struct {
	n   int
	err error
}

// startRound runs allRound on a goroutine.
func startRound(t *testing.T, s *sorter) <-chan roundResult {
	t.Helper()
	done := make(chan roundResult, 1)
	go func() {
		n, err := s.round(ctx, 0, math.MaxInt64, s.calls)
		done <- roundResult{n, err}
	}()
	return done
}

func waitRound(t *testing.T, done <-chan roundResult) roundResult {
	t.Helper()
	select {
	case r := <-done:
		return r
	case <-time.After(10 * time.Second):
		t.Fatal("the round did not end")
		return roundResult{}
	}
}

func TestRoundSortsNewestFirstInBatchesOf100(t *testing.T) {
	_, br := sortFixture(t, 250, "offers")
	fake := newFakeMessages(t, sortAnswer(t, everyArticle("offers")))
	s := newTestSorter(t, fake.srv.URL, 10)
	n, err := allRound(t, s)
	if err != nil || n != 250 {
		t.Fatalf("round = %d, %v; want 250 sorted", n, err)
	}
	if got, want := sentBatches(t, fake), [][]int64{desc(249, 150), desc(149, 50), desc(49, 0)}; !reflect.DeepEqual(got, want) {
		t.Fatalf("batches = %v, want three of 100, 100 and 50, newest first", got)
	}
	wantSorted(t, desc(249, 0)...)
	tv := treeVersion(t)
	for id, r := range sortRows(t) {
		if r.tv != tv {
			t.Fatalf("article %d sorted under tv %d, want %d", id, r.tv, tv)
		}
	}
	for id, cats := range catHits(t) {
		if !slices.Equal(cats, []int64{br["offers"]}) {
			t.Fatalf("article %d hits %v, want offers", id, cats)
		}
	}
	st := s.status()
	if st.LastOK == 0 || st.LastFailure != 0 || st.LastError != "" || st.Failures != 0 || st.Config != "" {
		t.Fatalf("status = %+v, want a success", st)
	}
	// replyMessage bills 900 input and 40 output tokens a call.
	if st.Calls != 3 || st.InputTokens != 2700 || st.OutputTokens != 120 {
		t.Fatalf("usage = %d calls, %d in, %d out; want 3, 2700, 120", st.Calls, st.InputTokens, st.OutputTokens)
	}
}

func TestRoundRespectsTheCallBudget(t *testing.T) {
	sortFixture(t, 350, "offers")
	fake := newFakeMessages(t, sortAnswer(t, everyArticle("offers")))
	s := newTestSorter(t, fake.srv.URL, 3)
	if n, err := allRound(t, s); err != nil || n != 300 {
		t.Fatalf("round = %d, %v; want 300 sorted", n, err)
	}
	if got, want := sentBatches(t, fake), [][]int64{desc(349, 250), desc(249, 150), desc(149, 50)}; !reflect.DeepEqual(got, want) {
		t.Fatalf("batches = %v, want the newest 300 in three calls", got)
	}
	wantSorted(t, desc(349, 50)...)
	// The next round drains what the budget left.
	if n, err := allRound(t, s); err != nil || n != 50 {
		t.Fatalf("second round = %d, %v; want the oldest 50", n, err)
	}
	if got := sentBatches(t, fake); !reflect.DeepEqual(got[3:], [][]int64{desc(49, 0)}) {
		t.Fatalf("second round's batches = %v, want 49..0", got[3:])
	}
	wantSorted(t, desc(349, 0)...)
}

func TestRoundIgnoresOlderThanTheWindow(t *testing.T) {
	db, _ := setupTestDB(t)
	f := testFeed()
	seedFeed(t, db, f)
	addBranches(t, "offers")
	old := time.Now().Add(-8 * 24 * time.Hour).Unix()
	putArticlesAt(t, old, &Item{Feed: f, Title: "Old 0"}, &Item{Feed: f, Title: "Old 1"}, &Item{Feed: f, Title: "Old 2"})
	fake := newFakeMessages(t, sortAnswer(t, everyArticle("offers")))
	s := newTestSorter(t, fake.srv.URL, 10)
	// Nothing in the window: no call at all.
	if n, err := s.windowRound(ctx); err != nil || n != 0 {
		t.Fatalf("round over an empty window = %d, %v", n, err)
	}
	if n := len(fake.requests()); n != 0 {
		t.Fatalf("%d requests for articles older than the window, want none", n)
	}
	addArticles(t, f, 2)
	if n, err := s.windowRound(ctx); err != nil || n != 2 {
		t.Fatalf("round = %d, %v; want the 2 recent articles", n, err)
	}
	if got := sentBatches(t, fake); !reflect.DeepEqual(got, [][]int64{{4, 3}}) {
		t.Fatalf("batches = %v, want only the recent 4 and 3", got)
	}
	wantSorted(t, 4, 3)
}

// Review Focus 4: a key configured but an empty tree makes no API call and
// marks nothing sorted, so the first branch added gets the week sorted.
func TestRoundWithEmptyTreeMakesNoCall(t *testing.T) {
	sortFixture(t, 3)
	fake := newFakeMessages(t, sortAnswer(t, everyArticle("offers")))
	s := newTestSorter(t, fake.srv.URL, 10)
	if n, err := allRound(t, s); err != nil || n != 0 {
		t.Fatalf("round = %d, %v; want nothing sorted, no error", n, err)
	}
	if n, err := s.windowRound(ctx); err != nil || n != 0 {
		t.Fatalf("window round = %d, %v; want nothing sorted, no error", n, err)
	}
	if n := len(fake.requests()); n != 0 {
		t.Fatalf("%d requests with an empty tree, want none", n)
	}
	if rows := sortRows(t); len(rows) != 0 {
		t.Fatalf("sorts rows %v with an empty tree, want none", rows)
	}
	addBranches(t, "offers")
	if n, err := s.windowRound(ctx); err != nil || n != 3 {
		t.Fatalf("round after the first branch = %d, %v; want all 3", n, err)
	}
	wantSorted(t, 2, 1, 0)
}

func TestRoundIsolatesABadArticle(t *testing.T) {
	const x = 3
	f, _ := sortFixture(t, 10, "offers")
	logs := captureLogs(t)
	fake := newFakeMessages(t, refusing(t, []int64{x}, "offers"))
	s := newTestSorter(t, fake.srv.URL, 10)
	n, err := allRound(t, s)
	if err != nil || n != 9 {
		t.Fatalf("round = %d, %v; want the 9 others sorted", n, err)
	}
	// The batch fails, then its halves are tried, down to x alone:
	// 10 → 5 + 5 → 2 + 3 → 1 + 1.
	want := [][]int64{desc(9, 0), desc(9, 5), desc(4, 0), {4, 3}, {2, 1, 0}, {4}, {3}}
	if got := sentBatches(t, fake); !reflect.DeepEqual(got, want) {
		t.Fatalf("batches = %v, want %v", got, want)
	}
	rows := sortRows(t)
	if r := rows[x]; r.state != 0 || r.misses != 1 {
		t.Fatalf("article %d: %+v, want one miss", x, r)
	}
	for _, id := range []int64{9, 8, 7, 6, 5, 4, 2, 1, 0} {
		if rows[id].state != 1 {
			t.Fatalf("article %d: %+v, want sorted", id, rows[id])
		}
	}
	if st := s.status(); st.Failures != 0 || st.LastError != "" {
		t.Fatalf("status = %+v: an isolated article is no failed round", st)
	}
	// Each cycle brings new articles. x goes alone, first, and the new
	// article's success after it pins the failure on x: 3 misses make it
	// unsortable.
	for round, next := 2, int64(10); round <= 3; round, next = round+1, next+1 {
		before := len(fake.requests())
		addArticles(t, f, 1)
		if n, err := allRound(t, s); err != nil || n != 1 {
			t.Fatalf("round %d = %d, %v; want the new article sorted", round, n, err)
		}
		if got := sentBatches(t, fake)[before:]; !reflect.DeepEqual(got, [][]int64{{x}, {next}}) {
			t.Fatalf("round %d's batches = %v, want x alone, then the new article", round, got)
		}
		if r := sortRows(t)[x]; r.misses != round {
			t.Fatalf("round %d: article %d %+v, want %d misses", round, x, r, round)
		}
	}
	if r := sortRows(t)[x]; r.state != 2 {
		t.Fatalf("article %d after 3 misses: %+v, want unsortable", x, r)
	}
	if !strings.Contains(logs.String(), "unsortable") || !strings.Contains(logs.String(), fmt.Sprintf("ids=[%d]", x)) {
		t.Fatalf("no WARN names the unsortable article:\n%s", logs)
	}
	if _, ok := catHits(t)[x]; ok {
		t.Fatalf("the unsortable article holds hits: %v", catHits(t)[x])
	}
	before := len(fake.requests())
	addArticles(t, f, 1)
	if n, err := allRound(t, s); err != nil || n != 1 {
		t.Fatalf("round 4 = %d, %v", n, err)
	}
	if got := sentBatches(t, fake)[before:]; !reflect.DeepEqual(got, [][]int64{{12}}) {
		t.Fatalf("round 4's batches = %v, want only the new article: an unsortable article is sent no more", got)
	}
}

// A failure the batch could cause (here a 400 on every call, which no SDK
// retry repeats) is isolated, and both halves failing too is an outage: the
// round stops and marks nothing (spec §4).
func TestRoundTreatsBothHalvesFailingAsOutage(t *testing.T) {
	sortFixture(t, 4, "offers")
	fake := newFakeMessages(t, replyAPIError(http.StatusBadRequest, "invalid_request_error", "bad request"))
	s := newTestSorter(t, fake.srv.URL, 10)
	n, err := allRound(t, s)
	if err == nil || errors.Is(err, errCategorizeConfig) || errors.Is(err, errCategorizeTransient) || n != 0 {
		t.Fatalf("round = %d, %v; want a failed round, neither a configuration nor a temporary error", n, err)
	}
	// Three calls (the batch and its two halves), then the round stops.
	want := [][]int64{desc(3, 0), {3, 2}, {1, 0}}
	if got := sentBatches(t, fake); !reflect.DeepEqual(got, want) {
		t.Fatalf("batches = %v, want %v", got, want)
	}
	if rows := sortRows(t); len(rows) != 0 {
		t.Fatalf("an outage marked %v, want nothing", rows)
	}
	st := s.status()
	if st.Failures != 1 || st.LastFailure == 0 || st.LastError == "" || st.LastOK != 0 || st.Config != "" {
		t.Fatalf("status = %+v, want one failed round", st)
	}
	if got, want := carryShape(s), []string{"failed 3..2/2", "failed 1..0/2"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("carry = %v, want the two halves %v", got, want)
	}
}

// temporaryFailure is one temporary failure of a call, after the SDK's
// retries: a rate limit, a server error, or the call's own timeout (the
// fake holds the request until the client gives up on it).
type temporaryFailure struct {
	name    string
	reply   http.HandlerFunc
	timeout time.Duration // the sorter's --categorize-timeout; 0 keeps the test default
}

func temporaryFailures() []temporaryFailure {
	return []temporaryFailure{
		{"429", replyAPIError(http.StatusTooManyRequests, "rate_limit_error", "rate limited"), 0},
		{"500", replyAPIError(http.StatusInternalServerError, "api_error", "internal"), 0},
		{"timeout", func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }, time.Second},
	}
}

// newTimedSorter is newTestSorter with the call timeout timeout (0 keeps the
// test default).
func newTimedSorter(t *testing.T, baseURL string, calls int, timeout time.Duration) *sorter {
	t.Helper()
	f := testCategorizeFlags(t, baseURL)
	f.CategorizeCalls = calls
	if timeout > 0 {
		f.CategorizeTimeout = timeout
	}
	s, err := newSorter(f)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// A temporary error says nothing about the batch, so it never counts against
// an article, even right after a successful call, where an article's own
// failure would: the round stops as on an outage, the carry keeps what the
// call was trying, and nothing is marked (D136). Three places
// would otherwise count a miss: a lone suspect tried right after a success,
// the second half of a split after the first half's success, and the first
// half, which the second half's success would answer for.
func TestRoundTemporaryFailureCountsNoMiss(t *testing.T) {
	for _, tf := range temporaryFailures() {
		for _, c := range []struct {
			name string
			n    int   // the fixture's articles
			x    int64 // the article whose own call fails temporarily
			// lone: a first round makes x a lone suspect (its call of its own
			// refused, with no success to tell it from an outage), and then
			// article n arrives.
			lone   bool
			calls  [][]int64 // the (last) round's calls
			sorted []int64
			carry  []string
		}{
			{"a lone suspect after a success", 1, 0, true, [][]int64{{1}, {0}}, []int64{1}, []string{"alone 0..0/1"}},
			{"a second half after the first's success", 2, 0, false, [][]int64{{1, 0}, {1}, {0}}, []int64{1}, []string{"alone 0..0/1 proven"}},
			{"a first half the second would answer for", 2, 1, false, [][]int64{{1, 0}, {1}}, nil, []string{"failed 1..0/2"}},
		} {
			t.Run(tf.name+"/"+c.name, func(t *testing.T) {
				f, _ := sortFixture(t, c.n, "offers")
				var temporary atomic.Bool
				temporary.Store(!c.lone)
				ok := sortAnswer(t, everyArticle("offers"))
				fake := newFakeMessages(t, func(w http.ResponseWriter, r *http.Request) {
					body, _ := io.ReadAll(r.Body)
					r.Body = io.NopCloser(strings.NewReader(string(body)))
					var ids []int64
					for _, a := range requestBatch(t, body) {
						ids = append(ids, a.ID)
					}
					switch {
					case temporary.Load() && slices.Equal(ids, []int64{c.x}):
						tf.reply(w, r)
					case slices.Contains(ids, c.x):
						replyMessage("refusal", "")(w, r)
					default:
						ok(w, r)
					}
				})
				s := newTimedSorter(t, fake.srv.URL, 10, tf.timeout)
				failures := 1
				if c.lone {
					if _, err := allRound(t, s); err == nil {
						t.Fatal("the first round, x's refused call alone, succeeded")
					}
					if got := carryShape(s); !reflect.DeepEqual(got, []string{"alone 0..0/1"}) {
						t.Fatalf("after the first round: carry = %v, want x alone", got)
					}
					addArticles(t, f, 1)
					temporary.Store(true)
					failures++
				}
				before := len(fake.requests())
				n, err := allRound(t, s)
				if !errors.Is(err, errCategorizeTransient) || errors.Is(err, errCategorizeConfig) || n != len(c.sorted) {
					t.Fatalf("round = %d, %v; want %d sorted and a temporary failure", n, err, len(c.sorted))
				}
				if got := roundCalls(t, fake, before); !reflect.DeepEqual(got, c.calls) {
					t.Fatalf("calls = %v, want %v", got, c.calls)
				}
				rows := sortRows(t)
				if r, has := rows[c.x]; has {
					t.Fatalf("article %d: %+v, want no sorts row: a temporary failure is no miss", c.x, r)
				}
				wantSorted(t, c.sorted...)
				if got := carryShape(s); !reflect.DeepEqual(got, c.carry) {
					t.Fatalf("carry = %v, want %v", got, c.carry)
				}
				if st := s.status(); st.Failures != failures || st.Config != "" {
					t.Fatalf("status = %+v, want %d failed rounds", st, failures)
				}
			})
		}
	}
}

// A temporary error on a round's first call stops the round there: the
// batch is not split, nothing is marked, and the batch is held whole, so the
// first call that is answered sorts it (D136).
func TestRoundStopsAtATemporaryError(t *testing.T) {
	sortFixture(t, 4, "offers")
	var up atomic.Bool
	ok := sortAnswer(t, everyArticle("offers"))
	down := replyAPIError(529, "overloaded_error", "overloaded")
	fake := newFakeMessages(t, func(w http.ResponseWriter, r *http.Request) {
		if up.Load() {
			ok(w, r)
			return
		}
		down(w, r)
	})
	s := newTestSorter(t, fake.srv.URL, 10)
	n, err := allRound(t, s)
	if !errors.Is(err, errCategorizeTransient) || n != 0 {
		t.Fatalf("round = %d, %v; want a temporary failure", n, err)
	}
	// One call, tried three times by the SDK's retries.
	b := desc(3, 0)
	if got := sentBatches(t, fake); !reflect.DeepEqual(got, [][]int64{b, b, b}) {
		t.Fatalf("batches = %v, want the one batch, unsplit", got)
	}
	if rows := sortRows(t); len(rows) != 0 {
		t.Fatalf("a temporary error marked %v, want nothing", rows)
	}
	if got := carryShape(s); !reflect.DeepEqual(got, []string{"held 3..0/4"}) {
		t.Fatalf("carry = %v, want the batch held whole", got)
	}
	if st := s.status(); st.Failures != 1 || st.LastError == "" || st.Config != "" {
		t.Fatalf("status = %+v, want one failed round", st)
	}
	up.Store(true)
	before := len(fake.requests())
	if n, err := allRound(t, s); err != nil || n != 4 {
		t.Fatalf("round with the API up = %d, %v; want all 4", n, err)
	}
	if got := roundCalls(t, fake, before); !reflect.DeepEqual(got, [][]int64{b}) {
		t.Fatalf("calls = %v, want the held batch in one call", got)
	}
	wantSorted(t, 3, 2, 1, 0)
}

// However long a temporary outage lasts, every round makes one call and
// splits nothing, from the first round on; the carry holds the window's
// articles in whole batches, and the first round the API answers sorts them
// in as many calls as full batches take (D136).
func TestRoundRidesATemporaryOutage(t *testing.T) {
	f, _ := sortFixture(t, 150, "offers")
	var up atomic.Bool
	ok := sortAnswer(t, everyArticle("offers"))
	down := replyAPIError(http.StatusServiceUnavailable, "api_error", "unavailable")
	fake := newFakeMessages(t, func(w http.ResponseWriter, r *http.Request) {
		if up.Load() {
			ok(w, r)
			return
		}
		down(w, r)
	})
	s := newTestSorter(t, fake.srv.URL, 10)
	outageRound := func(i int, want []int64, carry ...string) {
		t.Helper()
		before := len(fake.requests())
		if _, err := allRound(t, s); !errors.Is(err, errCategorizeTransient) {
			t.Fatalf("outage round %d = %v, want a temporary failure", i, err)
		}
		if got := roundCalls(t, fake, before); !reflect.DeepEqual(got, [][]int64{want}) {
			t.Fatalf("outage round %d's calls = %v, want one call of %v", i, got, want)
		}
		if got := carryShape(s); !reflect.DeepEqual(got, carry) {
			t.Fatalf("after outage round %d: carry = %v, want %v", i, got, carry)
		}
	}
	// The first batch fails and is held; the next round probes with the
	// next fresh batch, held too; then the probe is a held batch.
	outageRound(1, desc(149, 50), "held 149..50/100")
	outageRound(2, desc(49, 0), "held 49..0/50", "held 149..50/100")
	for i := 3; i <= 6; i++ {
		outageRound(i, desc(49, 0), "held 49..0/50", "held 149..50/100")
	}
	addArticles(t, f, 2)
	// An arrival is the probe, held too; the other held articles are
	// carried in full batches, newest first.
	outageRound(7, desc(151, 150), "held 151..150/2", "held 149..50/100", "held 49..0/50")
	if rows := sortRows(t); len(rows) != 0 {
		t.Fatalf("7 outage rounds marked %v, want nothing", rows)
	}
	up.Store(true)
	before := len(fake.requests())
	n, err := allRound(t, s)
	if err != nil || n != 152 {
		t.Fatalf("recovered round = %d, %v; want all 152", n, err)
	}
	want := [][]int64{desc(151, 150), desc(149, 50), desc(49, 0)}
	if got := roundCalls(t, fake, before); !reflect.DeepEqual(got, want) {
		t.Fatalf("recovered round's calls = %v, want %v", got, want)
	}
	if got := carryShape(s); len(got) != 0 {
		t.Fatalf("carry after recovery = %v, want none", got)
	}
}

// roundCalls is the calls the fake received since request before, one per
// call: the SDK's retries of a failed call collapse into it.
func roundCalls(t *testing.T, f *fakeMessages, before int) [][]int64 {
	t.Helper()
	var out [][]int64
	for _, b := range sentBatches(t, f)[before:] {
		if len(out) == 0 || !slices.Equal(out[len(out)-1], b) {
			out = append(out, b)
		}
	}
	return out
}

// carryShape is what the sorter carries to its next round, one
// "<kind> <first>..<last>/<count>[ proven]" per group.
func carryShape(s *sorter) []string {
	names := map[groupKind]string{groupFresh: "fresh", groupFailed: "failed", groupAlone: "alone", groupHeld: "held"}
	var out []string
	for _, g := range s.carry {
		p := ""
		if g.proven {
			p = " proven"
		}
		out = append(out, fmt.Sprintf("%s %d..%d/%d%s", names[g.kind], g.ids[0], g.ids[len(g.ids)-1], len(g.ids), p))
	}
	return out
}

// However long an outage of failures the batch could cause lasts (here a
// 400 on every call), each round after the first makes one call, a probe,
// and splits nothing, so the carry never fragments: it holds the two halves
// the first round stopped at and grows only by the articles that arrive
// meanwhile, held whole. The first round the API answers sorts everything,
// the halves in a few calls and the rest in full batches (D136).
// A temporary error never splits at all (TestRoundRidesATemporaryOutage).
func TestRoundProbesThroughALongOutage(t *testing.T) {
	f, _ := sortFixture(t, 250, "offers")
	var up atomic.Bool
	ok := sortAnswer(t, everyArticle("offers"))
	down := replyAPIError(http.StatusBadRequest, "invalid_request_error", "bad request")
	fake := newFakeMessages(t, func(w http.ResponseWriter, r *http.Request) {
		if up.Load() {
			ok(w, r)
			return
		}
		down(w, r)
	})
	s := newTestSorter(t, fake.srv.URL, 10)
	outageRound := func(i int, want [][]int64) {
		t.Helper()
		before, calls := len(fake.requests()), s.status().Calls
		if _, err := allRound(t, s); err == nil {
			t.Fatalf("outage round %d succeeded", i)
		}
		got := roundCalls(t, fake, before)
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("outage round %d's calls = %v, want %v", i, got, want)
		}
		if n := s.status().Calls - calls; n != int64(len(want)) {
			t.Fatalf("outage round %d: %d calls, want %d", i, n, len(want))
		}
	}
	wantCarry := func(i int, want ...string) {
		t.Helper()
		if got := carryShape(s); !reflect.DeepEqual(got, want) {
			t.Fatalf("after outage round %d: carry = %v, want %v", i, got, want)
		}
	}
	// Round 1 has no carry: the batch and both its halves fail.
	outageRound(1, [][]int64{desc(249, 150), desc(249, 200), desc(199, 150)})
	wantCarry(1, "failed 249..200/50", "failed 199..150/50")
	// Then each round's one call is a probe: the newest fresh batch, which
	// is held...
	outageRound(2, [][]int64{desc(149, 50)})
	outageRound(3, [][]int64{desc(49, 0)})
	// ...and with nothing fresh, the first half sent unchanged.
	steady := []string{"failed 249..200/50", "failed 199..150/50", "held 149..50/100", "held 49..0/50"}
	for i := 4; i <= 19; i++ {
		outageRound(i, [][]int64{desc(249, 200)})
		wantCarry(i, steady...)
	}
	// Articles that arrive during the outage are the next probe, held too.
	addArticles(t, f, 5)
	outageRound(20, [][]int64{desc(254, 250)})
	wantCarry(20, "held 254..250/5", "failed 249..200/50", "failed 199..150/50", "held 149..50/100", "held 49..0/50")
	steady = []string{"failed 249..200/50", "failed 199..150/50", "held 254..55/100", "held 54..0/55"}
	for i := 21; i <= 40; i++ {
		outageRound(i, [][]int64{desc(249, 200)})
		wantCarry(i, steady...)
	}
	if rows := sortRows(t); len(rows) != 0 {
		t.Fatalf("40 outage rounds marked %v, want nothing", rows)
	}
	if st := s.status(); st.Failures != 40 {
		t.Fatalf("failures = %d, want 40", st.Failures)
	}
	// The API answers again: the probe (the first half, whole), the other
	// half in two, and the held articles in full batches.
	up.Store(true)
	before := len(fake.requests())
	n, err := allRound(t, s)
	if err != nil || n != 255 {
		t.Fatalf("recovered round = %d, %v; want all 255 sorted", n, err)
	}
	held := append(desc(254, 250), desc(149, 55)...)
	want := [][]int64{desc(249, 200), desc(199, 175), desc(174, 150), held, desc(54, 0)}
	if got := roundCalls(t, fake, before); !reflect.DeepEqual(got, want) {
		t.Fatalf("recovered round's calls = %v, want %v", got, want)
	}
	if got := carryShape(s); len(got) != 0 {
		t.Fatalf("carry after recovery = %v, want none", got)
	}
	if st := s.status(); st.Failures != 0 || st.LastError != "" {
		t.Fatalf("status = %+v, want a success", st)
	}
	// And the next round is an ordinary one.
	addArticles(t, f, 3)
	before = len(fake.requests())
	if n, err := allRound(t, s); err != nil || n != 3 {
		t.Fatalf("next round = %d, %v", n, err)
	}
	if got := roundCalls(t, fake, before); !reflect.DeepEqual(got, [][]int64{desc(257, 255)}) {
		t.Fatalf("next round's calls = %v, want one batch", got)
	}
}

func TestRoundStopsOnConfigError(t *testing.T) {
	sortFixture(t, 3, "offers")
	var keyOK atomic.Bool
	ok := sortAnswer(t, everyArticle("offers"))
	refused := replyAPIError(http.StatusUnauthorized, "authentication_error", "invalid x-api-key")
	fake := newFakeMessages(t, func(w http.ResponseWriter, r *http.Request) {
		if keyOK.Load() {
			ok(w, r)
			return
		}
		refused(w, r)
	})
	s := newTestSorter(t, fake.srv.URL, 10)
	if n, err := allRound(t, s); !errors.Is(err, errCategorizeConfig) || n != 0 {
		t.Fatalf("round = %d, %v; want a configuration error", n, err)
	}
	if n := len(fake.requests()); n != 1 {
		t.Fatalf("%d requests, want 1: a configuration error is no batch's to isolate", n)
	}
	if rows := sortRows(t); len(rows) != 0 {
		t.Fatalf("a configuration error marked %v, want nothing", rows)
	}
	st := s.status()
	if !strings.Contains(st.Config, "--categorize-key-file") || st.Failures != 1 || st.LastError == "" {
		t.Fatalf("status = %+v, want the configuration error recorded", st)
	}
	// Later rounds and kicks make no request, even once the key works.
	keyOK.Store(true)
	if _, err := allRound(t, s); !errors.Is(err, errCategorizeConfig) {
		t.Fatalf("a later round = %v, want the configuration error again", err)
	}
	setProcSorter(t, s)
	stop := runSorter(t, s)
	kickSorter()
	eventually(t, "the kick taken", func() bool { return len(s.kick) == 0 })
	kickSorter()
	eventually(t, "the second kick taken", func() bool { return len(s.kick) == 0 })
	stop()
	if n := len(fake.requests()); n != 1 {
		t.Fatalf("%d requests after the configuration error, want still 1", n)
	}
	if st := s.status(); st.Failures != 1 {
		t.Fatalf("failures = %d: a stopped sorter's skipped rounds are not failures", st.Failures)
	}
	// A restart (a new sorter) tries again.
	if n, err := allRound(t, newTestSorter(t, fake.srv.URL, 10)); err != nil || n != 3 {
		t.Fatalf("round after a restart = %d, %v; want all 3", n, err)
	}
}

func TestRoundDiscardsAnswerAfterTreeEdit(t *testing.T) {
	// The test holds call number held; its answer, like every earlier one,
	// names offers, and every later one names misc, the branch the edit
	// adds.
	setup := func(t *testing.T, articles int, held int32) (*fakeMessages, *sorter, <-chan struct{}, func()) {
		sortFixture(t, articles, "offers")
		in, out := make(chan struct{}), make(chan struct{})
		var seen atomic.Int32
		offers := sortAnswer(t, everyArticle("offers"))
		misc := sortAnswer(t, everyArticle("misc"))
		fake := newFakeMessages(t, func(w http.ResponseWriter, r *http.Request) {
			n := seen.Add(1)
			if n == held {
				close(in)
				select {
				case <-out:
				case <-r.Context().Done():
					return
				}
			}
			if n <= held {
				offers(w, r)
				return
			}
			misc(w, r)
		})
		release := sync.OnceFunc(func() { close(out) })
		t.Cleanup(release)
		return fake, newTestSorter(t, fake.srv.URL, 3), in, release
	}
	wantMisc := func(t *testing.T, misc int64, ids []int64) {
		t.Helper()
		wantSorted(t, ids...)
		tv := treeVersion(t)
		for id, r := range sortRows(t) {
			if r.tv != tv {
				t.Fatalf("article %d sorted under tv %d, want the new tree's %d", id, r.tv, tv)
			}
		}
		for id, cats := range catHits(t) {
			if !slices.Equal(cats, []int64{misc}) {
				t.Fatalf("article %d hits %v, want misc (%d) alone: a stale answer was written", id, cats, misc)
			}
		}
	}

	t.Run("the next round sorts it", func(t *testing.T) {
		// The round's third and last call is the one held.
		fake, s, arrived, release := setup(t, 300, 3)
		done := startRound(t, s)
		within(t, arrived, "the round's last call")
		misc := addBranches(t, "misc")["misc"]
		release()
		if r := waitRound(t, done); r.err != nil || r.n != 200 {
			t.Fatalf("round = %d, %v; want the first 200 sorted, no error", r.n, r.err)
		}
		rows := sortRows(t)
		for _, id := range desc(99, 0) {
			if _, ok := rows[id]; ok {
				t.Fatalf("article %d of the stale batch: sorts row %+v, want none", id, rows[id])
			}
		}
		if hits := catHits(t); len(hits) != 200 {
			t.Fatalf("%d articles hold hits, want the 200 answered before the edit", len(hits))
		}
		// Under the new tree every article is unsorted again: the next
		// round sorts all 300 under it.
		if n, err := allRound(t, s); err != nil || n != 300 {
			t.Fatalf("next round = %d, %v; want all 300 under the new tree", n, err)
		}
		reqs := fake.requests()
		if len(reqs) != 6 || !strings.Contains(string(reqs[3].body), `"misc"`) {
			t.Fatalf("%d requests; the next round's must offer the new branch", len(reqs))
		}
		wantMisc(t, misc, desc(299, 0))
	})

	t.Run("a round with budget left reads the tree again", func(t *testing.T) {
		fake, s, arrived, release := setup(t, 3, 1)
		done := startRound(t, s)
		within(t, arrived, "the round's call")
		misc := addBranches(t, "misc")["misc"]
		release()
		if r := waitRound(t, done); r.err != nil || r.n != 3 {
			t.Fatalf("round = %d, %v; want all 3 sorted after reading the tree again", r.n, r.err)
		}
		if n := len(fake.requests()); n != 2 {
			t.Fatalf("%d requests, want 2: the discarded call and its resend", n)
		}
		wantMisc(t, misc, []int64{2, 1, 0})
	})
}

func TestRoundNeverHoldsTheWriteLockDuringTheCall(t *testing.T) {
	f, _ := sortFixture(t, 3, "offers")
	fake, arrived, release := heldMessages(t, sortAnswer(t, everyArticle("offers")))
	s := newTestSorter(t, fake.srv.URL, 10)
	done := startRound(t, s)
	within(t, arrived, "the round's call")
	// Another process's writer gets the lock at once (busy_timeout 0)...
	if storeLockHeld(t) {
		t.Error("the store's write lock is held during the API call")
	}
	// ...and so does this process's next write session.
	wctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := withDBCtx(wctx, true, func(ctx context.Context, db *DB) error {
		return editIn(ctx, db, f.id, func(c *Feed) { c.Title = "Renamed" })
	}); err != nil {
		t.Errorf("a write session during the API call: %v", err)
	}
	// No read transaction is open either: a checkpoint that must wait for
	// every reader of the WAL is not busy.
	other, conn := lockConn(t)
	var busy, logFrames, moved int
	if err := conn.QueryRowContext(ctx, `PRAGMA wal_checkpoint(TRUNCATE)`).Scan(&busy, &logFrames, &moved); err != nil {
		t.Errorf("checkpoint: %v", err)
	} else if busy != 0 {
		t.Error("a read transaction is open during the API call")
	}
	conn.Close()
	other.Close()
	release()
	if r := waitRound(t, done); r.err != nil || r.n != 3 {
		t.Fatalf("round = %d, %v; want all 3 sorted", r.n, r.err)
	}
}

func TestTitlelessArticleIsSentWithText(t *testing.T) {
	db, _ := setupTestDB(t)
	f := testFeed()
	seedFeed(t, db, f)
	addBranches(t, "offers")
	long := "<p>" + strings.Repeat("A long paragraph of words. ", 40) + "</p>"
	putArticles(t,
		&Item{Feed: f, Content: "<p>A council <b>meeting</b>\n ran late.</p>"},
		&Item{Feed: f, Title: "Long", Content: long})
	fake := newFakeMessages(t, sortAnswer(t, everyArticle("offers")))
	s := newTestSorter(t, fake.srv.URL, 10)
	if n, err := allRound(t, s); err != nil || n != 2 {
		t.Fatalf("round = %d, %v", n, err)
	}
	reqs := fake.requests()
	if len(reqs) != 1 {
		t.Fatalf("%d requests, want 1", len(reqs))
	}
	got := requestBatch(t, reqs[0].body)
	wantLong, _ := htmlExcerpt(long, 300)
	want := []sortArticle{
		{ID: 1, Feed: "Example News", Tag: "news", Title: "Long", Text: wantLong},
		{ID: 0, Feed: "Example News", Tag: "news", Title: "", Text: "A council meeting ran late."},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("sent %+v, want %+v", got, want)
	}
	if n := utf8.RuneCountInString(got[0].Text); n > 300 || n < 250 {
		t.Fatalf("excerpt of %d characters, want about 300", n)
	}
}

// The serving process's fetch cycles kick the sorter at their end, so a
// cycle's articles reach their lanes after one round (spec §5.2).
func TestRunFetchKicksTheSorter(t *testing.T) {
	db, _ := setupTestDB(t)
	allowLoopback(t)
	_, arrived, releaseFeed := heldFeed(t, db, "Held")
	addBranches(t, "offers")
	fake := newFakeMessages(t, sortAnswer(t, everyArticle("offers")))
	s := newTestSorter(t, fake.srv.URL, 10)
	setProcSorter(t, s)
	wait := startCycle(t, nil, nil, releaseFeed)
	within(t, arrived, "the cycle's feed")
	if len(s.kick) != 0 {
		t.Fatal("the sorter was kicked before the cycle's end")
	}
	if err := wait(); err != nil {
		t.Fatal(err)
	}
	if len(s.kick) != 1 {
		t.Fatal("the cycle's end did not kick the sorter")
	}
	stop := runSorter(t, s)
	eventually(t, "the cycle's article sorted", func() bool { return len(sortRows(t)) == 1 })
	stop()
	if got := sentBatches(t, fake); !reflect.DeepEqual(got, [][]int64{{0}}) {
		t.Fatalf("batches = %v, want one round of the cycle's article", got)
	}
}

func TestShutdownCancelsTheRound(t *testing.T) {
	sortFixture(t, 3, "offers")
	fake, arrived, _ := heldMessages(t, sortAnswer(t, everyArticle("offers")))
	s := newTestSorter(t, fake.srv.URL, 10)
	setProcSorter(t, s)
	stop := runSorter(t, s)
	kickSorter()
	within(t, arrived, "the round's call")
	stop() // cancels run's context and waits for it
	if rows, hits := sortRows(t), catHits(t); len(rows) != 0 || len(hits) != 0 {
		t.Fatalf("a cancelled round wrote sorts %v, hits %v", rows, hits)
	}
	if st := s.status(); st.Failures != 0 || st.LastError != "" {
		t.Fatalf("status = %+v: a shutdown is no failed round", st)
	}
	if n := len(fake.requests()); n != 1 {
		t.Fatalf("%d requests, want the one cancelled", n)
	}
}

// A lone article failing in a call of its own is no miss until a call next
// to it succeeds: alone, its failure looks the same as an outage
// (D136).
func TestRoundLoneFailureWaitsForASuccess(t *testing.T) {
	f, _ := sortFixture(t, 1, "offers")
	fake := newFakeMessages(t, refusing(t, []int64{0}, "offers"))
	s := newTestSorter(t, fake.srv.URL, 10)
	for round := 1; round <= 3; round++ {
		if _, err := allRound(t, s); err == nil {
			t.Fatalf("round %d: a round whose only call failed succeeded", round)
		}
		if rows := sortRows(t); len(rows) != 0 {
			t.Fatalf("round %d: a lone failure marked %v", round, rows)
		}
	}
	if st := s.status(); st.Failures != 3 {
		t.Fatalf("failures = %d, want 3", st.Failures)
	}
	addArticles(t, f, 1)
	before := len(fake.requests())
	if n, err := allRound(t, s); err != nil || n != 1 {
		t.Fatalf("round = %d, %v; want the new article sorted", n, err)
	}
	// 1 is the round's probe; 0 fails right after its success, so the
	// failure is 0's.
	if got := sentBatches(t, fake)[before:]; !reflect.DeepEqual(got, [][]int64{{1}, {0}}) {
		t.Fatalf("batches = %v, want 1, then 0 alone", got)
	}
	if r := sortRows(t)[0]; r.state != 0 || r.misses != 1 {
		t.Fatalf("article 0: %+v, want one miss once a call next to it succeeded", r)
	}
	if st := s.status(); st.Failures != 0 || st.LastError != "" {
		t.Fatalf("status = %+v, want a success", st)
	}
}

// An isolation the budget cuts short goes on in the next round from the
// failing half, instead of mixing the bad article into a fresh batch and
// starting over: the others wait a round, never a backlog (D136).
func TestRoundCarriesTheIsolationOver(t *testing.T) {
	sortFixture(t, 16, "offers")
	fake := newFakeMessages(t, refusing(t, []int64{0}, "offers"))
	s := newTestSorter(t, fake.srv.URL, 4)
	rounds := []struct {
		sorted  int
		batches [][]int64
	}{
		// The last call is left, and a split takes two: 7..0 waits.
		{8, [][]int64{desc(15, 0), desc(15, 8), desc(7, 0)}},
		{6, [][]int64{desc(7, 4), desc(3, 0), {3, 2}, {1, 0}}},
		{1, [][]int64{{1}, {0}}},
	}
	for i, want := range rounds {
		before := len(fake.requests())
		n, err := allRound(t, s)
		if err != nil || n != want.sorted {
			t.Fatalf("round %d = %d, %v; want %d sorted", i+1, n, err, want.sorted)
		}
		if got := sentBatches(t, fake)[before:]; !reflect.DeepEqual(got, want.batches) {
			t.Fatalf("round %d's batches = %v, want %v", i+1, got, want.batches)
		}
	}
	wantMiss := sortRows(t)
	if r := wantMiss[0]; r.state != 0 || r.misses != 1 {
		t.Fatalf("article 0: %+v, want one miss", r)
	}
	for _, id := range desc(15, 1) {
		if wantMiss[id].state != 1 {
			t.Fatalf("article %d: %+v, want sorted", id, wantMiss[id])
		}
	}
}

// Two bad articles in different halves look like an outage: the round stops
// and marks nothing, but keeps the halves, so once a call of a later round
// succeeds each is split on its own and sorting does not stall
// (D136).
func TestRoundTwoBadArticlesDoNotStall(t *testing.T) {
	f, _ := sortFixture(t, 8, "offers")
	fake := newFakeMessages(t, refusing(t, []int64{6, 1}, "offers"))
	s := newTestSorter(t, fake.srv.URL, 10)
	if n, err := allRound(t, s); err == nil || n != 0 {
		t.Fatalf("round 1 = %d, %v; want an outage", n, err)
	}
	if rows := sortRows(t); len(rows) != 0 {
		t.Fatalf("round 1 marked %v", rows)
	}
	// With nothing fresh to probe with, the probe is the first half, which
	// fails again: the round stops, splits nothing and marks nothing.
	before := len(fake.requests())
	if n, err := allRound(t, s); err == nil || n != 0 {
		t.Fatalf("round 2 = %d, %v; want its probe to fail", n, err)
	}
	if got := sentBatches(t, fake)[before:]; !reflect.DeepEqual(got, [][]int64{desc(7, 4)}) {
		t.Fatalf("round 2's batches = %v, want the probe alone", got)
	}
	if rows := sortRows(t); len(rows) != 0 {
		t.Fatalf("round 2 marked %v", rows)
	}
	// A new article answers the probe; then each half is split on its own.
	addArticles(t, f, 1)
	before = len(fake.requests())
	n, err := allRound(t, s)
	if err != nil || n != 7 {
		t.Fatalf("round 3 = %d, %v; want the 7 others sorted", n, err)
	}
	want := [][]int64{{8}, {7, 6}, {5, 4}, {7}, {6}, {3, 2}, {1, 0}, {1}, {0}}
	if got := sentBatches(t, fake)[before:]; !reflect.DeepEqual(got, want) {
		t.Fatalf("round 3's batches = %v, want %v", got, want)
	}
	rows := sortRows(t)
	for _, id := range []int64{6, 1} {
		if r := rows[id]; r.state != 0 || r.misses != 1 {
			t.Fatalf("article %d: %+v, want one miss", id, r)
		}
	}
	if st := s.status(); st.Failures != 0 {
		t.Fatalf("status = %+v, want a success", st)
	}
}

// R4: the state's csort says whether this process sorts (D136).
func TestStateCarriesCsortWithASorter(t *testing.T) {
	setupTestDB(t)
	setProcSorter(t, newTestSorter(t, "http://127.0.0.1:1", 10))
	rec := readerReq(t, newMux(), "GET", "/api/state", "")
	var v map[string]any
	if err := jsonx.Unmarshal(rec.Body.Bytes(), &v); err != nil {
		t.Fatal(err)
	}
	if v["csort"] != true {
		t.Fatalf("csort = %v, want true under a sorter", v["csort"])
	}
}

// Ruling R19: a round needs room for its probe and a split's two calls, so
// the budget is at least 3; with less, a bad article's batch-mates would wait
// unsplit for as long as articles keep arriving, and every round would report
// success (D136).
func TestNewSorterRefusesABudgetBelowThree(t *testing.T) {
	for _, calls := range []int{2, 1, 0, -1} {
		f := testCategorizeFlags(t, "http://127.0.0.1:1")
		f.CategorizeCalls = calls
		_, err := newSorter(f)
		wantErr(t, err, "--categorize-calls")
		wantErr(t, err, "at least 3")
	}
	sortFixture(t, 1, "offers")
	fake := newFakeMessages(t, sortAnswer(t, everyArticle("offers")))
	s := newTestSorter(t, fake.srv.URL, 10)
	for _, calls := range []int{2, 0} {
		_, err := s.round(ctx, 0, math.MaxInt64, calls)
		wantErr(t, err, fmt.Sprintf("budget of %d calls", calls))
	}
	if n := len(fake.requests()); n != 0 {
		t.Fatalf("%d requests on a budget below 3", n)
	}
}

// At the smallest budget a bad article in the newest batch holds up none of
// its batch-mates for long: each round's arrivals are sorted in that round,
// and each round splits the failing group once more and sorts its good
// half, so half the batch is sorted in the first round, three quarters by
// the second, and all of it by the time the bad article is found alone
// (D136, ruling R19).
func TestRoundIsolatesWithTheSmallestBudget(t *testing.T) {
	const x = 95
	f, _ := sortFixture(t, 100, "offers")
	fake := newFakeMessages(t, refusing(t, []int64{x}, "offers"))
	s := newTestSorter(t, fake.srv.URL, 3)
	// Sorted per round: the good half of the failing group, plus the
	// round's 3 arrivals from round 2 on.
	want := []int{50, 25 + 3, 13 + 3, 6 + 3, 3 + 3, 1 + 3, 1 + 3}
	next := int64(100)
	for i, w := range want {
		round := i + 1
		var arrivals []int64
		if round > 1 {
			addArticles(t, f, 3)
			arrivals = []int64{next, next + 1, next + 2}
			next += 3
		}
		before := len(fake.requests())
		n, err := allRound(t, s)
		if err != nil || n != w {
			t.Fatalf("round %d = %d, %v; want %d sorted", round, n, err, w)
		}
		if calls := len(fake.requests()) - before; calls > 3 {
			t.Fatalf("round %d made %d calls, want at most 3", round, calls)
		}
		rows := sortRows(t)
		for _, id := range arrivals {
			if rows[id].state != 1 {
				t.Fatalf("round %d: arrival %d %+v, want sorted in its own round", round, id, rows[id])
			}
		}
		if st := s.status(); st.Failures != 0 {
			t.Fatalf("round %d: status %+v, want no failed round", round, st)
		}
	}
	rows := sortRows(t)
	for id := int64(0); id < next; id++ {
		if id != x && rows[id].state != 1 {
			t.Fatalf("article %d: %+v, want every good article sorted", id, rows[id])
		}
	}
	if r := rows[x]; r.state != 0 || r.misses != 1 {
		t.Fatalf("article %d: %+v, want one miss once found alone", x, r)
	}
}

// An article the answer leaves out is no failure: it is counted a miss and
// batched with the others again (no call of its own), and three answers
// without it make it unsortable, with one WARN naming it (spec §4).
func TestRoundCountsAnArticleLeftOutOfTheAnswer(t *testing.T) {
	const x = 1
	f, br := sortFixture(t, 3, "offers")
	logs := captureLogs(t)
	fake := newFakeMessages(t, sortAnswer(t, func(a sortArticle) []string {
		if a.ID == x {
			return nil
		}
		return []string{"offers"}
	}))
	s := newTestSorter(t, fake.srv.URL, 10)
	for round := 1; round <= 3; round++ {
		before := len(fake.requests())
		addArticles(t, f, 1)
		if _, err := allRound(t, s); err != nil {
			t.Fatalf("round %d: %v", round, err)
		}
		got := sentBatches(t, fake)[before:]
		if len(got) != 1 || !slices.Contains(got[0], x) {
			t.Fatalf("round %d's batches = %v, want one batch with %d among the others", round, got, x)
		}
		if r := sortRows(t)[x]; r.misses != round {
			t.Fatalf("round %d: article %d %+v, want %d misses", round, x, r, round)
		}
	}
	if r := sortRows(t)[x]; r.state != 2 {
		t.Fatalf("article %d: %+v, want unsortable after 3 answers without it", x, r)
	}
	if n := strings.Count(logs.String(), "unsortable"); n != 1 || !strings.Contains(logs.String(), fmt.Sprintf("ids=[%d]", x)) {
		t.Fatalf("%d unsortable WARNs, want one naming %d:\n%s", n, x, logs)
	}
	if hits := catHits(t); len(hits[x]) != 0 || !slices.Equal(hits[0], []int64{br["offers"]}) {
		t.Fatalf("hits = %v: want none for %d and offers for the others", hits, x)
	}
	if st := s.status(); st.Failures != 0 {
		t.Fatalf("status = %+v: a miss is no failed round", st)
	}
}

// run logs a failed round once, whatever its calls (spec §4), and a
// configuration error once, after which kicks do nothing.
func TestRunWarnsOncePerFailedRound(t *testing.T) {
	for _, c := range []struct {
		name   string
		reply  http.HandlerFunc
		warn   string
		rounds int
	}{
		{"outage", replyAPIError(http.StatusInternalServerError, "api_error", "internal"), "sorting round failed", 2},
		{"configuration", replyAPIError(http.StatusForbidden, "permission_error", "not allowed"), "sorting stopped until drr restarts", 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			sortFixture(t, 4, "offers")
			logs := captureLogs(t)
			fake := newFakeMessages(t, c.reply)
			s := newTestSorter(t, fake.srv.URL, 10)
			setProcSorter(t, s)
			stop := runSorter(t, s)
			for i := 1; i <= 2; i++ {
				kickSorter()
				// The WARN is out before the status moves.
				want := min(i, c.rounds)
				eventually(t, "the round's end", func() bool { return len(s.kick) == 0 && s.status().Failures == want })
			}
			stop()
			if n := strings.Count(logs.String(), c.warn); n != c.rounds {
				t.Fatalf("%d %q WARNs, want %d:\n%s", n, c.warn, c.rounds, logs)
			}
			if st := s.status(); st.Failures != c.rounds {
				t.Fatalf("failures = %d, want %d", st.Failures, c.rounds)
			}
		})
	}
}

// A round that panics is a failed round in the status, as any failure is:
// runCycleSafe keeps the panic from the process, and run records it, since
// the round never reached its own record (D136). A sorter with no
// classifier panics at its first call.
func TestRunRecordsAPanickingRound(t *testing.T) {
	sortFixture(t, 1, "offers")
	logs := captureLogs(t)
	s := &sorter{calls: 10, kick: make(chan struct{}, 1)}
	stop := runSorter(t, s)
	s.kick <- struct{}{}
	eventually(t, "the first kick taken", func() bool { return len(s.kick) == 0 })
	// The second kick waits in the channel until the first round is over.
	s.kick <- struct{}{}
	eventually(t, "the second kick taken", func() bool { return len(s.kick) == 0 })
	st := s.status()
	stop()
	if st.Failures < 1 || st.LastFailure == 0 || !strings.Contains(st.LastError, "panicked") || st.Config != "" {
		t.Fatalf("status = %+v, want the panic recorded as a failed round", st)
	}
	if !strings.Contains(logs.String(), "sorting round panicked") || !strings.Contains(logs.String(), "sorting round failed") {
		t.Fatalf("logs lack the panic or the failed round's WARN:\n%s", logs)
	}
}

// A miss counted against a tree that changed during the call is discarded
// like a stale verdict, and the round reads the tree again: the article is
// tried alone again under the new tree, the others re-sorted under it
// (D136).
func TestRoundReadsTheTreeAgainAfterAStaleMiss(t *testing.T) {
	const x = 0
	sortFixture(t, 2, "offers")
	in, out := make(chan struct{}), make(chan struct{})
	var held atomic.Bool
	refuse := refusing(t, []int64{x}, "offers")
	fake := newFakeMessages(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(strings.NewReader(string(body)))
		// Hold the call that tries x alone, the one whose failure counts
		// its miss.
		if arts := requestBatch(t, body); len(arts) == 1 && arts[0].ID == x && held.CompareAndSwap(false, true) {
			close(in)
			select {
			case <-out:
			case <-r.Context().Done():
				return
			}
		}
		refuse(w, r)
	})
	releaseOnce := sync.OnceFunc(func() { close(out) })
	t.Cleanup(releaseOnce)
	s := newTestSorter(t, fake.srv.URL, 10)
	done := startRound(t, s)
	within(t, in, "the call that tries x alone")
	addBranches(t, "misc")
	releaseOnce()
	r := waitRound(t, done)
	if r.err != nil || r.n != 2 {
		t.Fatalf("round = %d, %v; want 1 sorted twice, under each tree", r.n, r.err)
	}
	// x alone (its miss stale), then, under the new tree, x alone first and
	// 1 again, whose success answers for x.
	want := [][]int64{{1, 0}, {1}, {0}, {0}, {1}}
	if got := sentBatches(t, fake); !reflect.DeepEqual(got, want) {
		t.Fatalf("batches = %v, want %v", got, want)
	}
	tv := treeVersion(t)
	rows := sortRows(t)
	if r := rows[x]; r != (sortRow{tv: tv, state: 0, misses: 1}) {
		t.Fatalf("article %d: %+v, want one miss under the new tree %d", x, r, tv)
	}
	if r := rows[1]; r != (sortRow{tv: tv, state: 1}) {
		t.Fatalf("article 1: %+v, want sorted under the new tree %d", r, tv)
	}
}

func TestSortArticlesSkipsAGoneArticle(t *testing.T) {
	sortFixture(t, 2)
	var arts []sortArticle
	if err := withDB(false, func(ctx context.Context, db *DB) (err error) {
		arts, err = db.sortArticles(ctx, []int64{1, 99, 0})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if len(arts) != 2 || arts[0].ID != 1 || arts[1].ID != 0 {
		t.Fatalf("sortArticles = %+v, want 1 and 0 in order, 99 left out", arts)
	}
}

// A kick never waits: kicks while a round is due fold into it.
func TestKickSorterNeverBlocks(t *testing.T) {
	kickSorter() // no sorter: a no-op
	s := &sorter{kick: make(chan struct{}, 1)}
	setProcSorter(t, s)
	for range 3 {
		kickSorter()
	}
	if n := len(s.kick); n != 1 {
		t.Fatalf("%d kicks pending, want 1", n)
	}
}

// serve builds its sorter before the store opens, as it reads the MCP token
// (D91): a bad key file or budget fails the start before drr.db is created
// or anything listens (D136, rulings R13 and R19).
func TestServeRefusesABadCategorizeConfigBeforeTheStore(t *testing.T) {
	cases := []struct {
		name string
		edit func(t *testing.T, f *categorizeFlags)
		want string
	}{
		{"open key file", func(t *testing.T, f *categorizeFlags) {
			f.CategorizeKeyFile = writeTokenFile(t, testAPIKey, 0o644)
		}, "readable or writable by others"},
		{"calls below 3", func(t *testing.T, f *categorizeFlags) { f.CategorizeCalls = 2 }, "--categorize-calls 2: want at least 3"},
		{"no timeout", func(t *testing.T, f *categorizeFlags) { f.CategorizeTimeout = 0 }, "--categorize-timeout"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := testGlobals(t, Globals{})
			f := testCategorizeFlags(t, "http://127.0.0.1:1")
			c.edit(t, &f)
			done := make(chan error, 1)
			go func() { done <- (&ServeCmd{Addr: "127.0.0.1:0", Summary: testSummaryFlags(""), Categorize: f}).Run() }()
			select {
			case err := <-done:
				wantErr(t, err, c.want)
			case <-time.After(10 * time.Second):
				t.Fatal("serve is still running with a bad categorize configuration: it did not refuse the start")
			}
			if _, err := os.Stat(filepath.Join(dir, engine.FileName)); !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("drr.db after the refused start: %v, want none: the store opened first", err)
			}
			if procSorter != nil {
				t.Fatal("a refused start installed a sorter")
			}
		})
	}
}

// The six categorize flags are serve's (the hidden base URL among them), and
// read their DRR_CATEGORIZE_* variables there.
func TestServeEmbedsTheCategorizeFlags(t *testing.T) {
	parser := newTestParser(t)
	serve := nodeFlags(findCmd(t, parser.Model.Node, "serve"))
	for _, name := range structFlagNames(categorizeFlags{}) {
		if !serve[name] {
			t.Errorf("drr serve is missing --%s", name)
		}
	}
	t.Setenv("DRR_CATEGORIZE_KEY_FILE", "/x/key")
	t.Setenv("DRR_CATEGORIZE_CALLS", "3")
	resetGlobals(t)
	var cli CLI
	p, err := kong.New(&cli, kongOptions(nil)...)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Parse([]string{"serve"}); err != nil {
		t.Fatal(err)
	}
	if got := cli.Serve.Categorize; got.CategorizeKeyFile != "/x/key" || got.CategorizeCalls != 3 {
		t.Fatalf("serve's categorize flags = %+v, want the environment's key file and calls", got)
	}
}

// The scope tests (D137): a branch that claims tags and feeds sorts
// their articles within its subtree. A scoped article's call holds only
// articles of its scope and offers only the scope's descendants; a scope
// with none places its articles by code, with no call; an empty answer, or
// SortMissLimit misses, place a scoped article at its scope, never at No
// category and never unsortable.

// scopeTestFeeds are the scope tests' invented feeds.
type scopeTestFeeds struct {
	deals, more, promo, blog *Feed
}

// scopeFeeds is a fresh store with two feeds tagged ofertas (deals and more),
// one tagged promos and one untagged (blog).
func scopeFeeds(t *testing.T) scopeTestFeeds {
	t.Helper()
	db, _ := setupTestDB(t)
	fs := scopeTestFeeds{
		deals: &Feed{Title: "Example Deals", URL: "https://deals.example/feed", Tag: "ofertas"},
		more:  &Feed{Title: "More Deals", URL: "https://more.example/feed", Tag: "ofertas"},
		promo: &Feed{Title: "Example Promos", URL: "https://promo.example/feed", Tag: "promos"},
		blog:  &Feed{Title: "Example Blog", URL: "https://blog.example/feed"},
	}
	for _, f := range []*Feed{fs.deals, fs.more, fs.promo, fs.blog} {
		seedFeed(t, db, f)
	}
	return fs
}

// branchSpec is one branch a scope test adds: its full path, whose head names
// its parent (a branch already in the store or added before it), its
// description and the sources it claims.
type branchSpec struct {
	path, desc string
	tags       []string
	feeds      []*Feed
	closed     bool // D141
	tier       *int // D189: the branch's fixed tier; nil none
}

func feedIDs(feeds []*Feed) []int64 {
	ids := []int64{}
	for _, f := range feeds {
		ids = append(ids, int64(f.id))
	}
	return ids
}

// addTree adds the branches in order through the engine, in one write
// session, opts every feed no branch claims in on the tree
// (claimAllOnTree), and returns the store's branch ids by path.
func addTree(t *testing.T, specs ...branchSpec) map[string]int64 {
	t.Helper()
	var out map[string]int64
	if err := withDB(true, func(ctx context.Context, db *DB) (err error) {
		var claims []int64
		for _, s := range specs {
			claims = append(claims, feedIDs(s.feeds)...)
		}
		if err := unclaimOnTree(ctx, db, claims); err != nil {
			return err
		}
		if out, err = addTreeIn(ctx, db, specs); err != nil {
			return err
		}
		return claimAllOnTree(ctx, db)
	}); err != nil {
		t.Fatalf("add branches: %v", err)
	}
	return out
}

// growTree is addTree without the tree's claims: the opt-in tests
// (D138) make those themselves (claimOnTree).
func growTree(t *testing.T, specs ...branchSpec) map[string]int64 {
	t.Helper()
	var out map[string]int64
	if err := withDB(true, func(ctx context.Context, db *DB) (err error) {
		out, err = addTreeIn(ctx, db, specs)
		return err
	}); err != nil {
		t.Fatalf("add branches: %v", err)
	}
	return out
}

// addTreeIn adds the branches in order in db's write session and returns the
// store's branch ids by path.
func addTreeIn(ctx context.Context, db *DB, specs []branchSpec) (map[string]int64, error) {
	out := map[string]int64{}
	cats, err := db.Tx().Categories(ctx)
	if err != nil {
		return nil, err
	}
	for id, p := range engine.CategoryPaths(cats) {
		out[p] = id
	}
	for _, s := range specs {
		parent, name := engine.TopLevel, s.path
		if i := strings.LastIndex(s.path, "/"); i >= 0 {
			p, ok := out[s.path[:i]]
			if !ok {
				return nil, fmt.Errorf("branch %q: no parent %q", s.path, s.path[:i])
			}
			parent, name = p, s.path[i+1:]
		}
		id, err := db.Tx().AddCategory(ctx, engine.NewCategory{Parent: parent, Name: name, Description: s.desc, Tags: s.tags, Feeds: feedIDs(s.feeds), Closed: s.closed, Tier: s.tier})
		if err != nil {
			return nil, fmt.Errorf("add %q: %w", s.path, err)
		}
		out[s.path] = id
	}
	return out, nil
}

// setSources makes a branch's sources tags and feeds through the engine,
// which moves ctv, and then the tree's (claimAllOnTree): it holds every
// feed no branch claims.
func setSources(t *testing.T, id int64, tags []string, feeds ...*Feed) {
	t.Helper()
	ids := feedIDs(feeds)
	if err := withDB(true, func(ctx context.Context, db *DB) error {
		if err := unclaimOnTree(ctx, db, ids); err != nil {
			return err
		}
		if _, err := db.Tx().UpdateCategory(ctx, id, engine.CategoryPatch{Tags: &tags, Feeds: &ids}); err != nil {
			return err
		}
		return claimAllOnTree(ctx, db)
	}); err != nil {
		t.Fatalf("set sources of %d: %v", id, err)
	}
}

// addCycle stores n articles fetched now as one batch, article i from
// feeds[i % len(feeds)]: in a fresh store article i has id i.
func addCycle(t *testing.T, n int, feeds ...*Feed) {
	t.Helper()
	items := make([]*Item, n)
	for i := range items {
		items[i] = &Item{Feed: feeds[i%len(feeds)], Title: fmt.Sprintf("Article %d", i), Content: "<p>Some text.</p>", Link: "https://news.example/a"}
	}
	putArticles(t, items...)
}

// scopeLine is the last line of a call scoped to the branch at path (exact
// copy, D137).
func scopeLine(path, desc string) string {
	if desc == "" {
		return `Every article below already belongs to the branch "` + path + `". Choose among its sub-branches only; give none when no sub-branch fits.`
	}
	return `Every article below already belongs to the branch "` + path + `" (` + desc + `). Choose among its sub-branches only; give none when no sub-branch fits.`
}

// sortRequest is one Messages request as the scope tests read it.
type sortRequest struct {
	ids    []int64
	enum   []string
	system string
}

func sortRequests(t *testing.T, f *fakeMessages) []sortRequest {
	t.Helper()
	var out []sortRequest
	for _, r := range f.requests() {
		var ids []int64
		for _, a := range requestBatch(t, r.body) {
			ids = append(ids, a.ID)
		}
		out = append(out, sortRequest{ids: ids, enum: requestEnum(t, r.body), system: requestSystemText(t, r.body)})
	}
	return out
}

// enumAnswer answers each article of a request with paths(enum, a), enum
// being the paths the request's schema offers; a nil slice leaves the
// article out of the answer.
func enumAnswer(t *testing.T, paths func(enum []string, a sortArticle) []string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read the request: %v", err)
		}
		enum := requestEnum(t, body)
		results := []map[string]any{}
		for _, a := range requestBatch(t, body) {
			if p := paths(enum, a); p != nil {
				results = append(results, map[string]any{"id": a.ID, "paths": p})
			}
		}
		b, err := jsonEncode(map[string]any{"results": results})
		if err != nil {
			t.Errorf("encode the answer: %v", err)
		}
		replyMessage("end_turn", strings.TrimSpace(string(b)))(w, r)
	}
}

// firstOffered answers with the first path the request offers.
func firstOffered(enum []string, _ sortArticle) []string { return enum[:1] }

// hitSet is the hits a verdict of branches gives: each with its ancestors,
// by path, ascending by id.
func hitSet(br map[string]int64, paths ...string) []int64 {
	set := map[int64]bool{}
	for _, p := range paths {
		for {
			set[br[p]] = true
			i := strings.LastIndex(p, "/")
			if i < 0 {
				break
			}
			p = p[:i]
		}
	}
	out := make([]int64, 0, len(set))
	for id := range set {
		out = append(out, id)
	}
	slices.Sort(out)
	return out
}

// uncategorized is the sentinel's counters.
func uncategorized(t *testing.T) (total, unread int64) {
	t.Helper()
	if err := withDB(false, func(ctx context.Context, db *DB) (err error) {
		total, unread, err = db.Tx().Uncategorized(ctx)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return total, unread
}

// D137: a scope without sub-branches leaves the model nothing to
// choose, so its articles are placed at it by code: no call, the scope's hit
// and its ancestors', sorted, and counted in the round's sorted count. A
// tree edit that comes and goes sorts the window again, by code again.
func TestSortScopeWithoutChildrenMakesNoCall(t *testing.T) {
	fs := scopeFeeds(t)
	br := addTree(t, branchSpec{path: "shop"}, branchSpec{path: "shop/deals", tags: []string{"ofertas"}})
	addCycle(t, 3, fs.deals)
	fake := newFakeMessages(t, enumAnswer(t, firstOffered))
	s := newTestSorter(t, fake.srv.URL, 10)
	check := func(when string) {
		t.Helper()
		if n, err := allRound(t, s); err != nil || n != 3 {
			t.Fatalf("%s: round = %d, %v; want the 3 placed at their scope", when, n, err)
		}
		if n := len(fake.requests()); n != 0 {
			t.Fatalf("%s: %d requests, want none: a scope without sub-branches needs no call", when, n)
		}
		wantSorted(t, 2, 1, 0)
		tv, rows, hits := treeVersion(t), sortRows(t), catHits(t)
		for id := range int64(3) {
			if rows[id].tv != tv {
				t.Fatalf("%s: article %d sorted under tv %d, want %d", when, id, rows[id].tv, tv)
			}
			if want := hitSet(br, "shop/deals"); !slices.Equal(hits[id], want) {
				t.Fatalf("%s: article %d hits %v, want shop/deals and shop %v", when, id, hits[id], want)
			}
		}
	}
	check("the first round")
	kid := addTree(t, branchSpec{path: "shop/deals/shoes"})["shop/deals/shoes"]
	if _, err := removeCategory(ctx, kid, nil); err != nil {
		t.Fatal(err)
	}
	check("after a sub-branch came and went")
}

// D137: a scoped call holds only its scope's articles and offers only
// the scope's descendants, under the scope line; an unscoped call offers the
// whole tree, the claiming branch's subtree included (branches stay open),
// and carries the other articles.
func TestSortScopedCallSeesOnlyItsSubtree(t *testing.T) {
	fs := scopeFeeds(t)
	br := addTree(t,
		branchSpec{path: "deals", desc: "a product at a notable price", tags: []string{"ofertas"}},
		branchSpec{path: "deals/clothes", desc: "things to wear"},
		branchSpec{path: "deals/tech"},
		branchSpec{path: "news", desc: "current events"})
	addCycle(t, 4, fs.deals, fs.blog) // 0 and 2 are ofertas, 1 and 3 untagged
	fake := newFakeMessages(t, enumAnswer(t, firstOffered))
	s := newTestSorter(t, fake.srv.URL, 10)
	if n, err := allRound(t, s); err != nil || n != 4 {
		t.Fatalf("round = %d, %v; want all 4", n, err)
	}
	reqs := sortRequests(t, fake)
	if len(reqs) != 2 {
		t.Fatalf("%d requests, want one per scope: %+v", len(reqs), reqs)
	}
	// Newest batch first: the unscoped one, which holds 3.
	open := reqs[0]
	wantOpen := appendixB + "\n\n" + "deals: a product at a notable price\n  deals/clothes: things to wear\n  deals/tech\nnews: current events\n"
	if !slices.Equal(open.ids, []int64{3, 1}) || !slices.Equal(open.enum, []string{"deals", "deals/clothes", "deals/tech", "news"}) || open.system != wantOpen {
		t.Fatalf("unscoped request = %+v, want 3 and 1 over the whole tree", open)
	}
	scoped := reqs[1]
	wantScoped := appendixB + "\n\n" + "  deals/clothes: things to wear\n  deals/tech\n" + "\n" + scopeLine("deals", "a product at a notable price")
	if !slices.Equal(scoped.ids, []int64{2, 0}) || !slices.Equal(scoped.enum, []string{"deals/clothes", "deals/tech"}) {
		t.Fatalf("scoped request = %+v, want 2 and 0 over deals' sub-branches", scoped)
	}
	if !strings.HasSuffix(scoped.system, scopeLine("deals", "a product at a notable price")) || scoped.system != wantScoped {
		t.Fatalf("scoped system text =\n%q\nwant\n%q", scoped.system, wantScoped)
	}
	hits := catHits(t)
	for id, want := range map[int64][]int64{0: hitSet(br, "deals/clothes"), 2: hitSet(br, "deals/clothes"), 1: hitSet(br, "deals"), 3: hitSet(br, "deals")} {
		if !slices.Equal(hits[id], want) {
			t.Errorf("article %d hits %v, want %v", id, hits[id], want)
		}
	}
}

// D137: an empty answer for a scoped article is its scope: the hit on
// the branch, never "No category".
func TestSortScopedEmptyAnswerIsTheScope(t *testing.T) {
	fs := scopeFeeds(t)
	br := addTree(t, branchSpec{path: "deals", tags: []string{"ofertas"}}, branchSpec{path: "deals/clothes"})
	addCycle(t, 2, fs.deals)
	fake := newFakeMessages(t, enumAnswer(t, func([]string, sortArticle) []string { return []string{} }))
	s := newTestSorter(t, fake.srv.URL, 10)
	total, unread := uncategorized(t)
	if n, err := allRound(t, s); err != nil || n != 2 {
		t.Fatalf("round = %d, %v; want both sorted", n, err)
	}
	if n := len(fake.requests()); n != 1 {
		t.Fatalf("%d requests, want 1", n)
	}
	wantSorted(t, 1, 0)
	hits := catHits(t)
	for id := range int64(2) {
		if !slices.Equal(hits[id], []int64{br["deals"]}) {
			t.Errorf("article %d hits %v, want the scope deals alone", id, hits[id])
		}
	}
	if gt, gu := uncategorized(t); gt != total || gu != unread {
		t.Fatalf("No category = %d total, %d unread; want %d, %d as before: an empty scoped answer is the scope", gt, gu, total, unread)
	}
}

// D137: a feed claim beats a tag claim, so a sub-branch that claims
// one feed of its parent's tag gets that feed's articles, in calls over its
// own subtree, and the tag's other feeds go to the parent's.
func TestSortFeedClaimBeatsTagClaim(t *testing.T) {
	fs := scopeFeeds(t)
	br := addTree(t,
		branchSpec{path: "deals", tags: []string{"ofertas"}},
		branchSpec{path: "deals/clothes", feeds: []*Feed{fs.deals}},
		branchSpec{path: "deals/clothes/shoes"},
		branchSpec{path: "deals/tech"})
	addCycle(t, 4, fs.deals, fs.more) // 0 and 2 from the claimed feed, 1 and 3 from the other ofertas one
	fake := newFakeMessages(t, enumAnswer(t, firstOffered))
	s := newTestSorter(t, fake.srv.URL, 10)
	if n, err := allRound(t, s); err != nil || n != 4 {
		t.Fatalf("round = %d, %v; want all 4", n, err)
	}
	reqs := sortRequests(t, fake)
	if len(reqs) != 2 {
		t.Fatalf("%d requests, want one per scope: %+v", len(reqs), reqs)
	}
	if r := reqs[0]; !slices.Equal(r.ids, []int64{3, 1}) || !slices.Equal(r.enum, []string{"deals/clothes", "deals/clothes/shoes", "deals/tech"}) || !strings.HasSuffix(r.system, "\n\n"+scopeLine("deals", "")) {
		t.Fatalf("the tag's request = %+v, want 3 and 1 over deals' subtree", r)
	}
	if r := reqs[1]; !slices.Equal(r.ids, []int64{2, 0}) || !slices.Equal(r.enum, []string{"deals/clothes/shoes"}) || !strings.HasSuffix(r.system, "\n\n"+scopeLine("deals/clothes", "")) {
		t.Fatalf("the feed's request = %+v, want 2 and 0 over deals/clothes' subtree", r)
	}
	hits := catHits(t)
	for id, want := range map[int64][]int64{0: hitSet(br, "deals/clothes/shoes"), 2: hitSet(br, "deals/clothes/shoes"), 1: hitSet(br, "deals/clothes"), 3: hitSet(br, "deals/clothes")} {
		if !slices.Equal(hits[id], want) {
			t.Errorf("article %d hits %v, want %v", id, hits[id], want)
		}
	}
}

// D137: a scoped article that fails every call is isolated like any
// other, and its SortMissLimit-th miss places it at its scope instead of
// making it unsortable: no WARN, no unsortable count, nothing carried, and it
// counts as sorted. Its lone failures are answered by an unscoped arrival's
// success: any call that succeeds tells a failure from an outage.
func TestSortScopedArticleIsNeverUnsortable(t *testing.T) {
	const x = 3
	fs := scopeFeeds(t)
	br := addTree(t, branchSpec{path: "deals", tags: []string{"ofertas"}}, branchSpec{path: "deals/clothes"}, branchSpec{path: "news"})
	addCycle(t, 10, fs.deals)
	logs := captureLogs(t)
	ok := enumAnswer(t, firstOffered)
	fake := newFakeMessages(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		for _, a := range requestBatch(t, body) {
			if a.ID == x {
				replyMessage("refusal", "")(w, r)
				return
			}
		}
		r.Body = io.NopCloser(strings.NewReader(string(body)))
		ok(w, r)
	})
	s := newTestSorter(t, fake.srv.URL, 10)
	if n, err := allRound(t, s); err != nil || n != 9 {
		t.Fatalf("round = %d, %v; want the 9 others sorted", n, err)
	}
	want := [][]int64{desc(9, 0), desc(9, 5), desc(4, 0), {4, 3}, {2, 1, 0}, {4}, {3}}
	if got := sentBatches(t, fake); !reflect.DeepEqual(got, want) {
		t.Fatalf("batches = %v, want %v", got, want)
	}
	if r := sortRows(t)[x]; r.state != 0 || r.misses != 1 {
		t.Fatalf("article %d: %+v, want one miss", x, r)
	}
	for round, next := 2, int64(10); round <= engine.SortMissLimit; round, next = round+1, next+1 {
		before := len(fake.requests())
		addArticles(t, fs.blog, 1)
		wantN := 1
		if round == engine.SortMissLimit {
			wantN = 2 // the arrival, and x placed at its scope
		}
		if n, err := allRound(t, s); err != nil || n != wantN {
			t.Fatalf("round %d = %d, %v; want %d sorted", round, n, err, wantN)
		}
		if got := sentBatches(t, fake)[before:]; !reflect.DeepEqual(got, [][]int64{{x}, {next}}) {
			t.Fatalf("round %d's batches = %v, want x alone, then the arrival", round, got)
		}
	}
	tv := treeVersion(t)
	if r := sortRows(t)[x]; r != (sortRow{tv: tv, state: 1}) {
		t.Fatalf("article %d after %d misses: %+v, want sorted under %d", x, engine.SortMissLimit, r, tv)
	}
	if got := catHits(t)[x]; !slices.Equal(got, []int64{br["deals"]}) {
		t.Fatalf("article %d hits %v, want its scope deals", x, got)
	}
	if n := unsortableCount(t); n != 0 {
		t.Fatalf("unsortable = %d, want 0", n)
	}
	if strings.Contains(logs.String(), "unsortable") {
		t.Fatalf("a WARN names an unsortable article:\n%s", logs)
	}
	if got := carryShape(s); len(got) != 0 {
		t.Fatalf("carry = %v, want none: a placed article is not tried again", got)
	}
	before := len(fake.requests())
	addArticles(t, fs.blog, 1)
	if n, err := allRound(t, s); err != nil || n != 1 {
		t.Fatalf("round 4 = %d, %v", n, err)
	}
	if got := sentBatches(t, fake)[before:]; !reflect.DeepEqual(got, [][]int64{{12}}) {
		t.Fatalf("round 4's batches = %v, want only the arrival", got)
	}
}

// D137: what a round carries is split by scope when the next one
// plans, so a source edit between rounds never puts a scoped article in a
// call with an unscoped one: each part keeps its group's kind and
// provenness, and each call offers its own scope's tree. A held batch (a
// temporary error on the round's first call) becomes two held groups, the
// first of them the next round's probe; a failed half becomes two lone
// articles.
func TestSortCarriedGroupIsRepartitionedByScope(t *testing.T) {
	for _, c := range []struct {
		name  string
		down  http.HandlerFunc
		carry []string
		calls [][]int64
	}{
		{"held", replyAPIError(529, "overloaded_error", "overloaded"), []string{"held 3..0/4"}, [][]int64{{3, 1}, {2, 0}}},
		{"failed", replyAPIError(http.StatusBadRequest, "invalid_request_error", "bad request"),
			[]string{"failed 3..2/2", "failed 1..0/2"}, [][]int64{{3}, {2}, {1}, {0}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			fs := scopeFeeds(t)
			br := addTree(t, branchSpec{path: "deals"}, branchSpec{path: "deals/clothes"}, branchSpec{path: "news"})
			addCycle(t, 4, fs.deals, fs.blog) // the even ids are ofertas
			var up atomic.Bool
			ok := enumAnswer(t, firstOffered)
			fake := newFakeMessages(t, func(w http.ResponseWriter, r *http.Request) {
				if up.Load() {
					ok(w, r)
					return
				}
				c.down(w, r)
			})
			s := newTestSorter(t, fake.srv.URL, 10)
			if _, err := allRound(t, s); err == nil {
				t.Fatal("the first round succeeded with the API down")
			}
			if got := carryShape(s); !reflect.DeepEqual(got, c.carry) {
				t.Fatalf("carry = %v, want %v", got, c.carry)
			}
			setSources(t, br["deals"], []string{"ofertas"})
			up.Store(true)
			before := len(fake.requests())
			if n, err := allRound(t, s); err != nil || n != 4 {
				t.Fatalf("round after the edit = %d, %v; want all 4", n, err)
			}
			reqs := sortRequests(t, fake)[before:]
			var calls [][]int64
			for _, r := range reqs {
				calls = append(calls, r.ids)
				scoped := r.ids[0]%2 == 0
				for _, id := range r.ids {
					if (id%2 == 0) != scoped {
						t.Fatalf("request %v mixes scoped and unscoped articles", r.ids)
					}
				}
				want := []string{"deals", "deals/clothes", "news"}
				if scoped {
					want = []string{"deals/clothes"}
				}
				if !slices.Equal(r.enum, want) {
					t.Fatalf("request %v offers %v, want %v", r.ids, r.enum, want)
				}
			}
			if !reflect.DeepEqual(calls, c.calls) {
				t.Fatalf("calls = %v, want %v", calls, c.calls)
			}
			wantSorted(t, 3, 2, 1, 0)
			if got := carryShape(s); len(got) != 0 {
				t.Fatalf("carry = %v, want none", got)
			}
		})
	}
}

// D137 (ruling R1: in this file, through CategorySortCmd): `drr
// category sort --again` sorts by scope as a round does. Its budget leaves
// part of each plan's batches unsent, and the scopes' batches interleave in
// id, so the run's cursor must still send every callable article exactly
// once: each request holds one scope's articles over that scope's tree, the
// leaf scope's articles are placed with no call, and every article ends with
// a fresh verdict.
func TestSortScopesWithAgain(t *testing.T) {
	fs := scopeFeeds(t)
	br := addTree(t,
		branchSpec{path: "deals", desc: "a product at a notable price", tags: []string{"ofertas"}},
		branchSpec{path: "deals/clothes"},
		branchSpec{path: "deals/tech"},
		branchSpec{path: "promo", tags: []string{"promos"}},
		branchSpec{path: "news"})
	const n = 400
	// id%5: 0 and 2 ofertas (deals), 1 and 3 untagged, 4 promos (a leaf scope).
	addCycle(t, n, fs.deals, fs.blog, fs.deals, fs.blog, fs.promo)
	class := func(id int64) string { return [...]string{"deals", "open", "deals", "open", "promo"}[id%5] }
	var again atomic.Bool
	fake := newFakeMessages(t, enumAnswer(t, func(enum []string, _ sortArticle) []string {
		scoped := !slices.Contains(enum, "news")
		switch {
		case !again.Load() && scoped:
			return []string{"deals/tech"}
		case !again.Load():
			return []string{}
		case scoped:
			return []string{"deals/clothes"}
		default:
			return []string{"deals"}
		}
	}))
	f := testCategorizeFlags(t, fake.srv.URL)
	out := captureCmdStdout(t)
	if err := (&CategorySortCmd{Since: "1h", Calls: 3, Categorize: f}).Run(); err != nil || out.String() != fmt.Sprintf("sorted %d articles\n", n) {
		t.Fatalf("category sort = %q, %v", out, err)
	}
	again.Store(true)
	before := len(fake.requests())
	out.Reset()
	if err := (&CategorySortCmd{Since: "1h", Calls: 3, Again: true, Categorize: f}).Run(); err != nil || out.String() != fmt.Sprintf("sorted %d articles\n", n) {
		t.Fatalf("category sort --again = %q, %v; want all %d re-sorted", out, err, n)
	}
	whole := []string{"deals", "deals/clothes", "deals/tech", "news", "promo"} // alphabetical (D139)
	sends := map[int64]int{}
	for _, r := range sortRequests(t, fake)[before:] {
		k := class(r.ids[0])
		for _, id := range r.ids {
			sends[id]++
			if class(id) != k {
				t.Fatalf("request %v mixes scopes", r.ids)
			}
		}
		switch k {
		case "deals":
			if !slices.Equal(r.enum, []string{"deals/clothes", "deals/tech"}) || !strings.HasSuffix(r.system, "\n\n"+scopeLine("deals", "a product at a notable price")) {
				t.Fatalf("scoped request %v: enum %v, system %q", r.ids, r.enum, r.system)
			}
		case "open":
			if !slices.Equal(r.enum, whole) || strings.Contains(r.system, "already belongs") {
				t.Fatalf("unscoped request %v: enum %v, system %q", r.ids, r.enum, r.system)
			}
		default:
			t.Fatalf("request %v holds a leaf scope's articles", r.ids)
		}
	}
	tv, rows, hits := treeVersion(t), sortRows(t), catHits(t)
	want := map[string][]int64{"deals": hitSet(br, "deals/clothes"), "open": hitSet(br, "deals"), "promo": hitSet(br, "promo")}
	for id := range int64(n) {
		if k := class(id); k != "promo" && sends[id] != 1 {
			t.Fatalf("article %d (%s) sent %d times by --again, want once", id, k, sends[id])
		}
		if rows[id] != (sortRow{tv: tv, state: 1}) {
			t.Fatalf("article %d: %+v, want sorted under %d", id, rows[id], tv)
		}
		if k := class(id); !slices.Equal(hits[id], want[k]) {
			t.Fatalf("article %d (%s) hits %v, want the fresh verdict %v", id, k, hits[id], want[k])
		}
	}
	if n := unsortableCount(t); n != 0 {
		t.Fatalf("unsortable = %d, want 0", n)
	}
}

// D137: articles placed by code spend none of the budget, so they do
// not crowd a round's calls out: a read they fill entirely is followed by
// another, and so is a drain whose plan placed some, while budget is left.
// Here a round's read is its budget's 300 articles.
func TestSortPlacedArticlesLeaveTheBudgetToCalls(t *testing.T) {
	for _, c := range []struct {
		name  string
		cycle []int // per 6 ids of the newest 300: 0 blog, 1 promo
		calls [][]int64
	}{
		{"a read placed whole", []int{1, 1, 1, 1, 1, 1}, [][]int64{desc(99, 0)}},
		{"a read placed in part", []int{1, 1, 1, 1, 1, 0}, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			fs := scopeFeeds(t)
			addTree(t, branchSpec{path: "promo", tags: []string{"promos"}}, branchSpec{path: "news"})
			addCycle(t, 100, fs.blog) // ids 0..99, unscoped
			var feeds []*Feed
			var open []int64
			for i, k := range c.cycle {
				feeds = append(feeds, []*Feed{fs.blog, fs.promo}[k])
				if k == 0 {
					for id := 100 + i; id < 400; id += len(c.cycle) {
						open = append(open, int64(id))
					}
				}
			}
			items := make([]*Item, 300)
			for i := range items {
				items[i] = &Item{Feed: feeds[i%len(feeds)], Title: fmt.Sprintf("Article %d", 100+i), Link: "https://news.example/a"}
			}
			putArticles(t, items...)
			calls := c.calls
			if calls == nil {
				slices.Sort(open)
				slices.Reverse(open)
				calls = [][]int64{open, desc(99, 0)}
			}
			fake := newFakeMessages(t, enumAnswer(t, firstOffered))
			s := newTestSorter(t, fake.srv.URL, 3)
			if n, err := allRound(t, s); err != nil || n != 400 {
				t.Fatalf("round = %d, %v; want all 400 in one round", n, err)
			}
			if got := sentBatches(t, fake); !reflect.DeepEqual(got, calls) {
				t.Fatalf("batches = %v, want %v", got, calls)
			}
			wantSorted(t, desc(399, 0)...)
		})
	}
}

// storeSettings is the store's settings row (gen, cgen, …).
func storeSettings(t *testing.T) engine.Settings {
	t.Helper()
	var st engine.Settings
	if err := withDB(false, func(ctx context.Context, db *DB) (err error) {
		st, err = db.Settings(ctx)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return st
}

// D137 (review R5): articles placed by code are written in sessions
// of at most sortBatch verdicts, ascending by id, so no placement holds the
// write lock longer than a call's write does, however large --calls is. 250
// leaf-scoped articles take three sessions, each moving gen once. ApplySorts
// reads the hits' top once per session, and each ascending session's
// articles lie above every hit the earlier ones wrote, so a fresh window's
// placements leave cgen where it was, as one session would.
func TestSortPlacementsWriteInBatches(t *testing.T) {
	fs := scopeFeeds(t)
	addTree(t, branchSpec{path: "promo", tags: []string{"promos"}}, branchSpec{path: "news"})
	addCycle(t, 250, fs.promo)
	fake := newFakeMessages(t, enumAnswer(t, firstOffered))
	s := newTestSorter(t, fake.srv.URL, 10)
	before := storeSettings(t)
	if n, err := allRound(t, s); err != nil || n != 250 {
		t.Fatalf("round = %d, %v; want all 250 placed", n, err)
	}
	if n := len(fake.requests()); n != 0 {
		t.Fatalf("%d requests, want none", n)
	}
	after := storeSettings(t)
	if d := after.Gen - before.Gen; d != 3 {
		t.Fatalf("gen moved by %d, want 3: one per session of at most %d placements", d, sortBatch)
	}
	if after.CGen != before.CGen {
		t.Fatalf("cgen %d -> %d, want unchanged: a fresh window's placements are above every hit", before.CGen, after.CGen)
	}
	wantSorted(t, desc(249, 0)...)
}

// D137 (review Minor 1): a call's scope is always a branch with
// children in the round's tree, since the plan that routed it read both.
// One missing from the tree, or a leaf there, is an invariant broken,
// refused loudly before anything is read, sent or spent, never sent as an
// empty-tree call whose failure isolation would count against innocent
// articles.
func TestSortCallRefusesAScopeMissingFromTheTree(t *testing.T) {
	_, br := sortFixture(t, 2, "offers")
	fake := newFakeMessages(t, enumAnswer(t, firstOffered))
	s := newTestSorter(t, fake.srv.URL, 10)
	var cats []engine.Category
	if err := withDB(false, func(ctx context.Context, db *DB) (err error) {
		cats, err = db.Tx().Categories(ctx)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	for name, scope := range map[string]int64{"missing": br["offers"] + 1, "a leaf": br["offers"]} {
		t.Run(name, func(t *testing.T) {
			r := &sortRun{s: s, scope: againScope(0, math.MaxInt64), budget: 3, tree: treePaths(cats), tv: treeVersion(t)}
			r.scope.owed[1], r.scope.owed[0] = true, true
			out, err := r.call(ctx, sortGroup{ids: []int64{1, 0}, scope: scope}, false)
			wantErr(t, err, fmt.Sprintf("scope %d", scope))
			if out != 0 || r.budget != 3 || len(r.scope.owed) != 2 || r.lastErr != nil || r.prevFailed {
				t.Fatalf("outcome %d, budget %d, owed %v, lastErr %v, prevFailed %v: want nothing spent, sent or counted", out, r.budget, r.scope.owed, r.lastErr, r.prevFailed)
			}
			if n := len(fake.requests()); n != 0 {
				t.Fatalf("%d requests, want none", n)
			}
		})
	}
}

// D137 (review Minor 2): a placement session that finds the tree
// moved since the plan's read writes nothing, and the round reads the tree
// again and places under the new one, with no call and no budget spent.
// The edit is a trigger that moves ctv, once, inside the first placement
// session: the second session is then stale. The round's sorted count
// over-reports the stale session's re-placed articles (350 for 250), accepted
// as the stale-miss path does.
func TestSortStalePlacementReadsTheTreeAgain(t *testing.T) {
	fs := scopeFeeds(t)
	addTree(t, branchSpec{path: "promo", tags: []string{"promos"}}, branchSpec{path: "news"})
	addCycle(t, 250, fs.promo)
	tv0 := treeVersion(t)
	for _, q := range []string{
		`CREATE TABLE sort_log(article_id INTEGER, tv INTEGER)`,
		`CREATE TRIGGER sort_log_insert AFTER INSERT ON category_sorts BEGIN INSERT INTO sort_log VALUES (NEW.article_id, NEW.tv); END`,
		`CREATE TRIGGER sort_log_update AFTER UPDATE ON category_sorts BEGIN INSERT INTO sort_log VALUES (NEW.article_id, NEW.tv); END`,
		fmt.Sprintf(`CREATE TRIGGER tree_edit AFTER INSERT ON category_sorts WHEN (SELECT value FROM settings WHERE key = 'ctv') = %d
BEGIN UPDATE settings SET value = value + 1 WHERE key = 'ctv'; END`, tv0),
	} {
		storeSQL(t, q)
	}
	closeStore() // the next open prepares its statements over the new schema
	fake := newFakeMessages(t, enumAnswer(t, firstOffered))
	s := newTestSorter(t, fake.srv.URL, 3)
	// The first session's 100 count, then the round places all 250 again.
	if n, err := allRound(t, s); err != nil || n != 350 {
		t.Fatalf("round = %d, %v; want 100 under the old tree and all 250 under the new one", n, err)
	}
	tv := treeVersion(t)
	if tv != tv0+1 {
		t.Fatalf("ctv = %d, want %d: the trigger moves it once", tv, tv0+1)
	}
	if n := len(fake.requests()); n != 0 {
		t.Fatalf("%d requests, want none", n)
	}
	other, conn := lockConn(t)
	defer other.Close()
	defer conn.Close()
	var oldN, oldLo, oldHi, newN int64
	if err := conn.QueryRowContext(ctx, `SELECT count(*), min(article_id), max(article_id) FROM sort_log WHERE tv = ?`, tv0).Scan(&oldN, &oldLo, &oldHi); err != nil {
		t.Fatal(err)
	}
	if oldN != 100 || oldLo != 0 || oldHi != 99 {
		t.Fatalf("under the old tree: %d writes of %d..%d, want only the first session's 100, 0..99: the stale session wrote nothing", oldN, oldLo, oldHi)
	}
	if err := conn.QueryRowContext(ctx, `SELECT count(*) FROM sort_log WHERE tv = ?`, tv).Scan(&newN); err != nil {
		t.Fatal(err)
	}
	if newN != 250 {
		t.Fatalf("%d writes under the new tree, want all 250 placed again", newN)
	}
	for id, r := range sortRows(t) {
		if r != (sortRow{tv: tv, state: 1}) {
			t.Fatalf("article %d: %+v, want sorted under the new tree %d", id, r, tv)
		}
	}
}

// D137 (review Minor 2): an again run's plan clears an owed article
// that is gone since a plan took it, so a batch the budget left unsent whose
// articles were all deleted before the next round is no work left: the run
// ends, not after categorySortStagnant rounds of sorting nothing.
func TestSortAgainForgetsAnOwedArticleThatIsGone(t *testing.T) {
	fs := scopeFeeds(t)
	addTree(t, branchSpec{path: "news"})
	addCycle(t, 100, fs.more) // ids 0..99, the feed the run deletes
	addCycle(t, 100, fs.blog) // ids 100..199
	var again, deleted atomic.Bool
	ok := enumAnswer(t, firstOffered)
	fake := newFakeMessages(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(strings.NewReader(string(body)))
		if !again.Load() {
			ok(w, r)
			return
		}
		if deleted.CompareAndSwap(false, true) {
			// The run's plan has taken 199..0; its first call is in flight
			// and holds no session.
			if _, err := removeFeed(ctx, fs.more.id, nil); err != nil {
				t.Errorf("delete the feed: %v", err)
			}
		}
		if len(requestBatch(t, body)) > 50 {
			replyMessage("refusal", "")(w, r)
			return
		}
		ok(w, r)
	})
	f := testCategorizeFlags(t, fake.srv.URL)
	out := captureCmdStdout(t)
	if err := (&CategorySortCmd{Since: "1h", Calls: 3, Categorize: f}).Run(); err != nil || out.String() != "sorted 200 articles\n" {
		t.Fatalf("category sort = %q, %v", out, err)
	}
	again.Store(true)
	before := len(fake.requests())
	out.Reset()
	// The first round's budget goes on 199..100 and its halves, so 99..0
	// stays owed; the next round finds it gone.
	if err := (&CategorySortCmd{Since: "1h", Calls: 3, Again: true, Categorize: f}).Run(); err != nil || out.String() != "sorted 100 articles\n" {
		t.Fatalf("category sort --again = %q, %v; want the 100 left re-sorted and the run ended", out, err)
	}
	if got, want := sentBatches(t, fake)[before:], [][]int64{desc(199, 100), desc(199, 150), desc(149, 100)}; !reflect.DeepEqual(got, want) {
		t.Fatalf("--again: batches = %v, want %v", got, want)
	}
	if rows := sortRows(t); len(rows) != 100 {
		t.Fatalf("%d sorts rows, want the 100 of the feed left", len(rows))
	}
}

// The opt-in tests (D138): an article is sorted only when a source
// claims it, directly or by its feed's tag: the tree's own (sorted over the
// whole tree, D136's call, an empty answer No category) or a branch's
// (D137). One claimed nowhere is never sent, by any path, holds no hit and
// has no sorts row; a claim's removal releases what it claimed, in budgeted
// write sessions every round runs before its plan, at no call. These tests
// build their claims themselves (growTree, claimOnTree), where the tests
// above have their fixtures claim every feed on the tree (claimAllOnTree).

// optInTestFeeds are the opt-in tests' invented feeds: two tagged english
// (weekly and docs) and one tagged ofertas (deals).
type optInTestFeeds struct {
	weekly, docs, deals *Feed
}

func optInFeeds(t *testing.T) optInTestFeeds {
	t.Helper()
	db, _ := setupTestDB(t)
	fs := optInTestFeeds{
		weekly: &Feed{Title: "Example Weekly", URL: "https://weekly.example/feed", Tag: "english"},
		docs:   &Feed{Title: "Example Docs", URL: "https://docs.example/feed", Tag: "english"},
		deals:  &Feed{Title: "Example Deals", URL: "https://deals.example/feed", Tag: "ofertas"},
	}
	for _, f := range []*Feed{fs.weekly, fs.docs, fs.deals} {
		seedFeed(t, db, f)
	}
	return fs
}

// withReleaseBatches runs a test's releases in batches of budget hits
// (releaseBatchBudget) and calls between after each batch that was not the
// last (betweenReleaseBatches).
func withReleaseBatches(t *testing.T, budget int, between func()) {
	t.Helper()
	oldBudget, oldBetween := releaseBatchBudget, betweenReleaseBatches
	releaseBatchBudget, betweenReleaseBatches = budget, between
	t.Cleanup(func() { releaseBatchBudget, betweenReleaseBatches = oldBudget, oldBetween })
}

// D138: with no source anywhere, the tree's or a branch's, nothing is
// sorted: a tree of branches over pending articles gives no call and no sorts
// row, in serve's rounds and in `drr category sort`, with or without
// --again, and a round with no work is no failure.
func TestSortNothingClaimedMakesNoCall(t *testing.T) {
	fs := optInFeeds(t)
	growTree(t, branchSpec{path: "news"}, branchSpec{path: "deals"}, branchSpec{path: "deals/clothes"})
	addCycle(t, 6, fs.weekly, fs.docs, fs.deals)
	fake := newFakeMessages(t, enumAnswer(t, firstOffered))
	s := newTestSorter(t, fake.srv.URL, 10)
	if n, err := allRound(t, s); err != nil || n != 0 {
		t.Fatalf("round = %d, %v; want nothing sorted, no error", n, err)
	}
	if n, err := s.windowRound(ctx); err != nil || n != 0 {
		t.Fatalf("window round = %d, %v; want nothing sorted, no error", n, err)
	}
	f := testCategorizeFlags(t, fake.srv.URL)
	out := captureCmdStdout(t)
	for _, again := range []bool{false, true} {
		out.Reset()
		if err := (&CategorySortCmd{Since: "1h", Again: again, Categorize: f}).Run(); err != nil || out.String() != "sorted 0 articles\n" {
			t.Fatalf("category sort (again %v) = %q, %v; want 0 sorted", again, out, err)
		}
	}
	if n := len(fake.requests()); n != 0 {
		t.Fatalf("%d requests with nothing claimed, want none", n)
	}
	if rows := sortRows(t); len(rows) != 0 {
		t.Fatalf("sorts rows %v with nothing claimed, want none", rows)
	}
	if st := s.status(); st.Failures != 0 || st.LastOK == 0 || st.LastError != "" {
		t.Fatalf("status = %+v, want a success: no work is no failure", st)
	}
}

// D138: a tag the tree claims is sorted over the whole tree, D136's
// call: the request holds only the claimed article, offers every branch with
// no scope line, and an empty answer is No category. The article of an
// unclaimed tag is not sent and gets no sorts row.
func TestSortTreeClaimSortsOverTheWholeTree(t *testing.T) {
	fs := optInFeeds(t)
	growTree(t, branchSpec{path: "news", desc: "current events"}, branchSpec{path: "deals"}, branchSpec{path: "deals/clothes"})
	claimOnTree(t, []string{"english"})
	addCycle(t, 2, fs.weekly, fs.deals) // 0 english, 1 ofertas
	fake := newFakeMessages(t, enumAnswer(t, func([]string, sortArticle) []string { return []string{} }))
	s := newTestSorter(t, fake.srv.URL, 10)
	if n, err := allRound(t, s); err != nil || n != 1 {
		t.Fatalf("round = %d, %v; want the english article sorted", n, err)
	}
	reqs := sortRequests(t, fake)
	if len(reqs) != 1 {
		t.Fatalf("%d requests, want 1: %+v", len(reqs), reqs)
	}
	if r := reqs[0]; !slices.Equal(r.ids, []int64{0}) || !slices.Equal(r.enum, []string{"deals", "deals/clothes", "news"}) || strings.Contains(r.system, "already belongs") {
		t.Fatalf("request = %+v, want article 0 alone over the whole tree, unscoped", r)
	}
	wantSorted(t, 0) // and no sorts row for the ofertas article
	if got := catHits(t); !reflect.DeepEqual(got, map[int64][]int64{0: {engine.NoCategory}}) {
		t.Fatalf("hits = %v, want article 0 in No category alone", got)
	}
	if total, unread := uncategorized(t); total != 1 || unread != 1 {
		t.Fatalf("No category = %d total, %d unread; want 1, 1", total, unread)
	}
}

// D138 (the anti-goal, no hidden spend): an article whose claim went is
// never sent again, whatever path holds it: a group a round carries, `drr
// category sort --again` over the range, or an again run's articles a plan
// took before the claim went. In the again run the claim goes while its
// first call is in flight: the rest of that round's calls were planned
// before, and a call leaves out what is claimed nowhere when it reads its
// articles (interleaved); the later plans drop the owed articles no source
// claims and owe them nothing more, so a batch the claim emptied whole is no
// work left and the run ends (in two stretches).
func TestSortNeverSendsAnUnclaimedArticle(t *testing.T) {
	// unclaimedIn fails on a request holding an article of deals, the feed
	// whose claim went.
	unclaimedIn := func(t *testing.T, reqs [][]int64, ofDeals func(int64) bool) {
		t.Helper()
		for _, ids := range reqs {
			for _, id := range ids {
				if ofDeals(id) {
					t.Fatalf("request %v holds %d, whose feed no source claims", ids, id)
				}
			}
		}
	}
	t.Run("a carried group and --again", func(t *testing.T) {
		fs := optInFeeds(t)
		growTree(t, branchSpec{path: "news"}, branchSpec{path: "deals"})
		claimOnTree(t, nil, fs.weekly, fs.deals)
		addCycle(t, 8, fs.weekly, fs.deals) // deals' are the odd ids
		var up atomic.Bool
		ok := enumAnswer(t, firstOffered)
		down := replyAPIError(529, "overloaded_error", "overloaded")
		fake := newFakeMessages(t, func(w http.ResponseWriter, r *http.Request) {
			if up.Load() {
				ok(w, r)
				return
			}
			down(w, r)
		})
		s := newTestSorter(t, fake.srv.URL, 10)
		// The batch fails and is held; the next round's probe is that group,
		// which fails and is carried again.
		for round := 1; round <= 2; round++ {
			if _, err := allRound(t, s); !errors.Is(err, errCategorizeTransient) {
				t.Fatalf("round %d = %v, want a temporary failure", round, err)
			}
			if got := carryShape(s); !reflect.DeepEqual(got, []string{"held 7..0/8"}) {
				t.Fatalf("after round %d: carry = %v, want the batch held whole", round, got)
			}
		}
		claimOnTree(t, nil, fs.weekly)
		up.Store(true)
		before := len(fake.requests())
		if n, err := allRound(t, s); err != nil || n != 4 {
			t.Fatalf("round after the claim went = %d, %v; want the 4 still claimed", n, err)
		}
		if got := roundCalls(t, fake, before); !reflect.DeepEqual(got, [][]int64{{6, 4, 2, 0}}) {
			t.Fatalf("calls = %v, want the carried group's claimed half alone", got)
		}
		wantSorted(t, 6, 4, 2, 0)
		before = len(fake.requests())
		out := captureCmdStdout(t)
		if err := (&CategorySortCmd{Since: "1h", Again: true, Categorize: testCategorizeFlags(t, fake.srv.URL)}).Run(); err != nil || out.String() != "sorted 4 articles\n" {
			t.Fatalf("category sort --again = %q, %v; want the 4 claimed re-sorted", out, err)
		}
		if got := sentBatches(t, fake)[before:]; !reflect.DeepEqual(got, [][]int64{{6, 4, 2, 0}}) {
			t.Fatalf("--again: batches = %v, want the claimed half once", got)
		}
		wantSorted(t, 6, 4, 2, 0)
	})
	for _, c := range []struct {
		name   string
		cycle  func(t *testing.T, fs optInTestFeeds) // 200 articles, ids 0..199
		ofDeal func(id int64) bool
	}{
		{"interleaved", func(t *testing.T, fs optInTestFeeds) { addCycle(t, 200, fs.weekly, fs.deals) },
			func(id int64) bool { return id%2 == 1 }},
		{"in two stretches", func(t *testing.T, fs optInTestFeeds) {
			addCycle(t, 100, fs.deals)
			addCycle(t, 100, fs.weekly)
		}, func(id int64) bool { return id < 100 }},
	} {
		t.Run("an again run's owed articles, "+c.name, func(t *testing.T) {
			fs := optInFeeds(t)
			growTree(t, branchSpec{path: "news"})
			claimOnTree(t, nil, fs.weekly, fs.deals)
			c.cycle(t, fs)
			var again, unclaimed atomic.Bool
			ok := enumAnswer(t, firstOffered)
			fake := newFakeMessages(t, func(w http.ResponseWriter, r *http.Request) {
				body, _ := io.ReadAll(r.Body)
				r.Body = io.NopCloser(strings.NewReader(string(body)))
				if !again.Load() {
					ok(w, r)
					return
				}
				if unclaimed.CompareAndSwap(false, true) {
					// The run's plan has taken 199..0, and its first call
					// (199..100) is in flight, holding no session: deals'
					// claim goes now.
					if err := withDB(true, func(ctx context.Context, db *DB) error {
						ids := []int64{int64(fs.weekly.id)}
						_, err := db.Tx().SetRootSources(ctx, nil, &ids)
						return err
					}); err != nil {
						t.Errorf("drop the claim: %v", err)
					}
				}
				if len(requestBatch(t, body)) > 50 {
					replyMessage("refusal", "")(w, r)
					return
				}
				ok(w, r)
			})
			f := testCategorizeFlags(t, fake.srv.URL)
			out := captureCmdStdout(t)
			if err := (&CategorySortCmd{Since: "1h", Calls: 3, Categorize: f}).Run(); err != nil || out.String() != "sorted 200 articles\n" {
				t.Fatalf("category sort = %q, %v", out, err)
			}
			again.Store(true)
			before := len(fake.requests())
			out.Reset()
			if err := (&CategorySortCmd{Since: "1h", Calls: 3, Again: true, Categorize: f}).Run(); err != nil || out.String() != "sorted 100 articles\n" {
				t.Fatalf("category sort --again = %q, %v; want weekly's 100 re-sorted and the run ended", out, err)
			}
			reqs := sentBatches(t, fake)[before:]
			if len(reqs) < 2 {
				t.Fatalf("--again: batches %v, want calls after the claim went", reqs)
			}
			// The first call went out before the claim went; every later one
			// holds only claimed articles.
			unclaimedIn(t, reqs[1:], c.ofDeal)
			rows, hits, tv := sortRows(t), catHits(t), treeVersion(t)
			for id := range int64(200) {
				r, has := rows[id]
				switch {
				case !c.ofDeal(id) && r != (sortRow{tv: tv, state: 1}):
					t.Fatalf("article %d: %+v (present %v), want re-sorted under the new tree %d", id, r, has, tv)
				case c.ofDeal(id) && (has || len(hits[id]) > 0):
					t.Fatalf("article %d, claimed nowhere: sorts row %+v, hits %v; want both released", id, r, hits[id])
				}
			}
		})
	}
}

// D138: a round's candidates come only from the claimed feeds, so the
// claimed articles are found however many unclaimed ones are newer: all 10
// are sorted in the first round, in one call.
func TestSortClaimedArticlesAreNotStarved(t *testing.T) {
	fs := optInFeeds(t)
	growTree(t, branchSpec{path: "news"})
	claimOnTree(t, nil, fs.weekly)
	addCycle(t, 10, fs.weekly)  // 0..9, claimed
	addCycle(t, 2000, fs.deals) // 10..2009, claimed nowhere
	fake := newFakeMessages(t, enumAnswer(t, firstOffered))
	s := newTestSorter(t, fake.srv.URL, 3)
	if n, err := s.windowRound(ctx); err != nil || n != 10 {
		t.Fatalf("round = %d, %v; want the 10 claimed articles", n, err)
	}
	if got := sentBatches(t, fake); !reflect.DeepEqual(got, [][]int64{desc(9, 0)}) {
		t.Fatalf("batches = %v, want 9..0 in one call", got)
	}
	wantSorted(t, desc(9, 0)...)
}

// D138: a feed claim beats a tag claim whichever holds each, so a
// branch claiming one feed of a tag the tree claims gets that feed's articles,
// in calls over its own subtree, and the tag's other feeds are sorted over the
// whole tree; a feed of an unclaimed tag is in neither call.
func TestSortBranchFeedClaimBeatsTreeTagClaim(t *testing.T) {
	fs := optInFeeds(t)
	br := growTree(t, branchSpec{path: "tooling", feeds: []*Feed{fs.docs}}, branchSpec{path: "tooling/go"}, branchSpec{path: "news"})
	claimOnTree(t, []string{"english"})
	addCycle(t, 6, fs.docs, fs.weekly, fs.deals) // 0 and 3 the branch's feed, 1 and 4 the tree's tag, 2 and 5 claimed nowhere
	fake := newFakeMessages(t, enumAnswer(t, firstOffered))
	s := newTestSorter(t, fake.srv.URL, 10)
	if n, err := allRound(t, s); err != nil || n != 4 {
		t.Fatalf("round = %d, %v; want the 4 claimed", n, err)
	}
	reqs := sortRequests(t, fake)
	if len(reqs) != 2 {
		t.Fatalf("%d requests, want one per scope: %+v", len(reqs), reqs)
	}
	if r := reqs[0]; !slices.Equal(r.ids, []int64{4, 1}) || !slices.Equal(r.enum, []string{"news", "tooling", "tooling/go"}) || strings.Contains(r.system, "already belongs") {
		t.Fatalf("the tree's request = %+v, want 4 and 1 over the whole tree", r)
	}
	if r := reqs[1]; !slices.Equal(r.ids, []int64{3, 0}) || !slices.Equal(r.enum, []string{"tooling/go"}) || !strings.HasSuffix(r.system, "\n\n"+scopeLine("tooling", "")) {
		t.Fatalf("the branch's request = %+v, want 3 and 0 over tooling's subtree", r)
	}
	wantSorted(t, 4, 3, 1, 0)
	hits := catHits(t)
	for id, want := range map[int64][]int64{0: hitSet(br, "tooling/go"), 3: hitSet(br, "tooling/go"), 1: hitSet(br, "news"), 4: hitSet(br, "news")} {
		if !slices.Equal(hits[id], want) {
			t.Errorf("article %d hits %v, want %v", id, hits[id], want)
		}
	}
}

// D138: when the claim on sorted articles goes, the next round, serve's
// or `drr category sort`'s, first releases them: no hit, no sorts row, the
// counters exact against store check's recount, the marker crel cleared, one
// INFO with the hits released, and no call, since nothing is claimed.
func TestSortReleaseOnClaimRemoval(t *testing.T) {
	for _, c := range []struct {
		name string
		run  func(t *testing.T, s *sorter, url string)
	}{
		{"a round", func(t *testing.T, s *sorter, _ string) {
			if n, err := allRound(t, s); err != nil || n != 0 {
				t.Fatalf("round = %d, %v; want nothing sorted", n, err)
			}
		}},
		{"drr category sort", func(t *testing.T, _ *sorter, url string) {
			out := captureCmdStdout(t)
			if err := (&CategorySortCmd{Since: "1h", Categorize: testCategorizeFlags(t, url)}).Run(); err != nil || out.String() != "sorted 0 articles\n" {
				t.Fatalf("category sort = %q, %v; want 0 sorted", out, err)
			}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			fs := optInFeeds(t)
			growTree(t, branchSpec{path: "deals"}, branchSpec{path: "deals/clothes"}, branchSpec{path: "news"})
			claimOnTree(t, []string{"english"})
			addCycle(t, 6, fs.weekly, fs.docs)
			// id%3: 0 deals/clothes (two hits), 1 news, 2 No category: 8 hits.
			fake := newFakeMessages(t, enumAnswer(t, func(_ []string, a sortArticle) []string {
				return [][]string{{"deals/clothes"}, {"news"}, {}}[a.ID%3]
			}))
			s := newTestSorter(t, fake.srv.URL, 10)
			if n, err := allRound(t, s); err != nil || n != 6 {
				t.Fatalf("round = %d, %v; want all 6", n, err)
			}
			markRead(t, []int64{0, 4}, true)
			if hits := catHits(t); len(hits) != 6 {
				t.Fatalf("%d articles hold hits, want 6", len(hits))
			}
			logs := captureLogs(t)
			claimOnTree(t, nil)
			if !releasePending(t) {
				t.Fatal("the claim's removal marked no release")
			}
			before := len(fake.requests())
			c.run(t, s, fake.srv.URL)
			if n := len(fake.requests()) - before; n != 0 {
				t.Fatalf("%d requests after the claim went, want none", n)
			}
			if hits, rows := catHits(t), sortRows(t); len(hits) != 0 || len(rows) != 0 {
				t.Fatalf("after the release: hits %v, sorts rows %v; want none", hits, rows)
			}
			if releasePending(t) {
				t.Fatal("crel is still set after the release")
			}
			if total, unread := uncategorized(t); total != 0 || unread != 0 {
				t.Fatalf("No category = %d total, %d unread; want 0, 0", total, unread)
			}
			assertStoreClean(t)
			if n := strings.Count(logs.String(), "categories: released articles no source claims"); n != 1 || !strings.Contains(logs.String(), "hits=8") {
				t.Fatalf("%d release INFOs, want one with hits=8:\n%s", n, logs)
			}
		})
	}
}

// D138: a release cut between two batches (a cancelled round, here
// after its first batch, whose budget is one hit: the engine takes at least
// one article's hits) has released that batch and no more, keeps crel set
// and fails nothing; the next round finishes it.
func TestSortReleaseResumes(t *testing.T) {
	fs := optInFeeds(t)
	growTree(t, branchSpec{path: "deals"}, branchSpec{path: "deals/clothes"})
	claimOnTree(t, []string{"english"})
	addCycle(t, 3, fs.weekly)
	fake := newFakeMessages(t, enumAnswer(t, func([]string, sortArticle) []string { return []string{"deals/clothes"} }))
	s := newTestSorter(t, fake.srv.URL, 10)
	if n, err := allRound(t, s); err != nil || n != 3 {
		t.Fatalf("round = %d, %v; want all 3", n, err)
	}
	claimOnTree(t, nil)
	cut, cancel := context.WithCancel(ctx)
	defer cancel()
	batches := 0
	withReleaseBatches(t, 1, func() {
		if batches++; batches == 1 {
			cancel()
		}
	})
	if _, err := s.round(cut, 0, math.MaxInt64, s.calls); !errors.Is(err, context.Canceled) {
		t.Fatalf("the cut round = %v, want the cancellation", err)
	}
	if batches != 1 {
		t.Fatalf("%d batches before the cut, want 1", batches)
	}
	hits := 0
	for _, cats := range catHits(t) {
		hits += len(cats)
	}
	if hits == 0 || hits == 6 || !releasePending(t) {
		t.Fatalf("after the cut: %d hits, crel %v; want the first batch's released, the rest of the 6 left and crel set", hits, releasePending(t))
	}
	if st := s.status(); st.Failures != 0 || st.LastError != "" {
		t.Fatalf("status = %+v: a cancelled round is no failure", st)
	}
	assertStoreClean(t)
	if n, err := allRound(t, s); err != nil || n != 0 {
		t.Fatalf("the next round = %d, %v; want the release finished and nothing sorted", n, err)
	}
	if batches < 2 {
		t.Fatalf("%d batches in all, want the next round to run its own", batches)
	}
	if hits, rows := catHits(t), sortRows(t); len(hits) != 0 || len(rows) != 0 || releasePending(t) {
		t.Fatalf("after the next round: hits %v, sorts rows %v, crel %v; want none and crel 0", hits, rows, releasePending(t))
	}
	if n := len(fake.requests()); n != 1 {
		t.Fatalf("%d requests, want the first round's one: a release costs no call", n)
	}
	assertStoreClean(t)
}

// D138: articles a release took out are candidates again once a source
// claims them, and the next round sorts them.
func TestSortReclaimSortsAgain(t *testing.T) {
	fs := optInFeeds(t)
	br := growTree(t, branchSpec{path: "news"}, branchSpec{path: "deals"})
	claimOnTree(t, []string{"english"})
	addCycle(t, 3, fs.weekly)
	fake := newFakeMessages(t, enumAnswer(t, firstOffered))
	s := newTestSorter(t, fake.srv.URL, 10)
	if n, err := allRound(t, s); err != nil || n != 3 {
		t.Fatalf("round = %d, %v; want all 3", n, err)
	}
	claimOnTree(t, nil)
	if n, err := allRound(t, s); err != nil || n != 0 {
		t.Fatalf("the releasing round = %d, %v", n, err)
	}
	if hits := catHits(t); len(hits) != 0 {
		t.Fatalf("hits %v after the release, want none", hits)
	}
	claimOnTree(t, nil, fs.weekly)
	before := len(fake.requests())
	if n, err := allRound(t, s); err != nil || n != 3 {
		t.Fatalf("round after the claim came back = %d, %v; want all 3 again", n, err)
	}
	if got := roundCalls(t, fake, before); !reflect.DeepEqual(got, [][]int64{{2, 1, 0}}) {
		t.Fatalf("calls = %v, want the 3 released articles", got)
	}
	tv := treeVersion(t)
	for id, r := range sortRows(t) {
		if r != (sortRow{tv: tv, state: 1}) {
			t.Fatalf("article %d: %+v, want sorted under %d", id, r, tv)
		}
	}
	for id, cats := range catHits(t) {
		if !slices.Equal(cats, []int64{br["deals"]}) {
			t.Fatalf("article %d hits %v, want deals (the first offered, alphabetically)", id, cats)
		}
	}
}

// D138: a release batch may release no hit and not be done (its window
// held only claimed articles), and the round keeps looping until a batch is
// done. With a budget of one hit (a window of four articles), six claimed
// articles sit newer than two unclaimed ones: the first batch releases
// nothing, and the round still releases every unclaimed hit.
func TestSortReleaseLoopsPastAnEmptyBatch(t *testing.T) {
	fs := optInFeeds(t)
	growTree(t, branchSpec{path: "deals"}, branchSpec{path: "deals/clothes"})
	claimOnTree(t, nil, fs.weekly, fs.docs)
	addCycle(t, 2, fs.docs) // the older, soon unclaimed
	addCycle(t, 6, fs.weekly)
	fake := newFakeMessages(t, enumAnswer(t, func([]string, sortArticle) []string { return []string{"deals/clothes"} }))
	s := newTestSorter(t, fake.srv.URL, 10)
	if n, err := allRound(t, s); err != nil || n != 8 {
		t.Fatalf("round = %d, %v; want all 8", n, err)
	}
	claimOnTree(t, nil, fs.weekly)
	countHits := func() (n int) {
		for _, cats := range catHits(t) {
			n += len(cats)
		}
		return n
	}
	full := countHits()
	batches, afterFirst := 0, -1
	withReleaseBatches(t, 1, func() {
		if batches++; batches == 1 {
			afterFirst = countHits()
		}
	})
	// The edit is a tree edit, so the six claimed articles are sorted again.
	if n, err := allRound(t, s); err != nil || n != 6 {
		t.Fatalf("the releasing round = %d, %v; want the 6 claimed articles sorted again", n, err)
	}
	if afterFirst != full {
		t.Fatalf("%d hits after the first batch, want the %d it started with: it released none", afterFirst, full)
	}
	if batches < 2 {
		t.Fatalf("%d batches between, want the round to go past a batch that released nothing", batches)
	}
	if releasePending(t) {
		t.Fatal("crel is still set after the round")
	}
	rows := sortRows(t)
	hits := catHits(t)
	if len(rows) != 6 || len(hits) != 6 {
		t.Fatalf("%d sorts rows, %d articles with hits; want the 6 claimed ones only", len(rows), len(hits))
	}
	assertStoreClean(t)
}

// The closed-branch tests (D141): a closed branch's subtree is
// offered only to calls whose scope is the branch or inside it, so no
// article of another source can land there; leaf placement is judged on what
// a call may see, and a tree-claimed article with nothing left to see is
// placed on No category by code.

// setClosed opens or closes a branch through the engine: a change is a tree
// edit, which moves ctv.
func setClosed(t *testing.T, id int64, closed bool) {
	t.Helper()
	if err := withDB(true, func(ctx context.Context, db *DB) error {
		_, err := db.Tx().UpdateCategory(ctx, id, engine.CategoryPatch{Closed: &closed})
		return err
	}); err != nil {
		t.Fatalf("set closed %v on %d: %v", closed, id, err)
	}
}

// branchCounts is each live branch's total and unread, by path.
func branchCounts(t *testing.T) map[string][2]int64 {
	t.Helper()
	out := map[string][2]int64{}
	if err := withDB(false, func(ctx context.Context, db *DB) error {
		cats, err := db.Tx().Categories(ctx)
		if err != nil {
			return err
		}
		paths := engine.CategoryPaths(cats)
		for _, c := range cats {
			out[paths[c.ID]] = [2]int64{c.Total, c.Unread}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

// D141: the whole tree's call never offers a closed branch: neither
// its enum nor its prompt's tree lines hold an offers path; the closed
// branch's own source is sorted in a call scoped to it, which offers its
// subtree only.
func TestClosedBranchNeverOfferedToOthers(t *testing.T) {
	fs := optInFeeds(t)
	br := growTree(t,
		branchSpec{path: "news", desc: "current events"},
		branchSpec{path: "offers", desc: "a deal", tags: []string{"ofertas"}, closed: true},
		branchSpec{path: "offers/clothes", desc: "to wear"})
	claimOnTree(t, []string{"english"})
	addCycle(t, 4, fs.deals, fs.weekly) // 0 and 2 ofertas, 1 and 3 english
	fake := newFakeMessages(t, enumAnswer(t, firstOffered))
	s := newTestSorter(t, fake.srv.URL, 10)
	if n, err := allRound(t, s); err != nil || n != 4 {
		t.Fatalf("round = %d, %v; want all 4", n, err)
	}
	reqs := sortRequests(t, fake)
	if len(reqs) != 2 {
		t.Fatalf("%d requests, want one per scope: %+v", len(reqs), reqs)
	}
	// Newest batch first: the whole tree's, which holds 3.
	whole, scoped := reqs[0], reqs[1]
	if !slices.Equal(whole.ids, []int64{3, 1}) || !slices.Equal(whole.enum, []string{"news"}) ||
		whole.system != appendixB+"\n\nnews: current events\n" {
		t.Fatalf("the whole tree's request = %+v, want 3 and 1 over news alone, no offers line", whole)
	}
	for _, p := range whole.enum {
		if strings.HasPrefix(p, "offers") {
			t.Fatalf("the whole tree's enum offers %q, a closed branch", p)
		}
	}
	if !slices.Equal(scoped.ids, []int64{2, 0}) || !slices.Equal(scoped.enum, []string{"offers/clothes"}) ||
		scoped.system != appendixB+"\n\n  offers/clothes: to wear\n\n"+scopeLine("offers", "a deal") {
		t.Fatalf("the scoped request = %+v, want 2 and 0 over offers' subtree", scoped)
	}
	hits := catHits(t)
	for id, want := range map[int64][]int64{1: hitSet(br, "news"), 3: hitSet(br, "news"), 0: hitSet(br, "offers/clothes"), 2: hitSet(br, "offers/clothes")} {
		if !slices.Equal(hits[id], want) {
			t.Errorf("article %d hits %v, want %v", id, hits[id], want)
		}
	}
}

// D141 (review focus 1): a scope whose subtree holds a closed
// branch never offers it, though that branch claims sources of its own and
// has children. With no other child, the scope's articles are placed at the
// scope by code, with no call; once it has an open child, their call offers
// that child alone. The closed branch's own articles see its subtree.
func TestClosedDescendantHiddenFromAncestorScope(t *testing.T) {
	fs := optInFeeds(t)
	br := growTree(t,
		branchSpec{path: "tech", feeds: []*Feed{fs.weekly}},
		branchSpec{path: "tech/ai", feeds: []*Feed{fs.docs}, closed: true},
		branchSpec{path: "tech/ai/llm"})
	addCycle(t, 4, fs.weekly, fs.docs) // 0 and 2 weekly (tech), 1 and 3 docs (tech/ai)
	fake := newFakeMessages(t, enumAnswer(t, firstOffered))
	s := newTestSorter(t, fake.srv.URL, 10)
	if n, err := allRound(t, s); err != nil || n != 4 {
		t.Fatalf("round = %d, %v; want all 4", n, err)
	}
	reqs := sortRequests(t, fake)
	if len(reqs) != 1 {
		t.Fatalf("%d requests, want tech/ai's alone: tech has no child its calls may see: %+v", len(reqs), reqs)
	}
	if r := reqs[0]; !slices.Equal(r.ids, []int64{3, 1}) || !slices.Equal(r.enum, []string{"tech/ai/llm"}) || !strings.HasSuffix(r.system, scopeLine("tech/ai", "")) {
		t.Fatalf("request = %+v, want 3 and 1 over tech/ai's subtree", r)
	}
	hits := catHits(t)
	for id, want := range map[int64][]int64{0: hitSet(br, "tech"), 2: hitSet(br, "tech"), 1: hitSet(br, "tech/ai/llm"), 3: hitSet(br, "tech/ai/llm")} {
		if !slices.Equal(hits[id], want) {
			t.Errorf("article %d hits %v, want %v", id, hits[id], want)
		}
	}
	// An open child: tech's articles go in a call again, which offers it
	// and nothing of tech/ai.
	br = growTree(t, branchSpec{path: "tech/web"})
	before := len(fake.requests())
	if n, err := allRound(t, s); err != nil || n != 4 {
		t.Fatalf("round after tech/web = %d, %v; want all 4 again", n, err)
	}
	reqs = sortRequests(t, fake)[before:]
	if len(reqs) != 2 {
		t.Fatalf("%d requests, want one per scope: %+v", len(reqs), reqs)
	}
	for _, r := range reqs {
		switch {
		case slices.Equal(r.ids, []int64{2, 0}):
			if !slices.Equal(r.enum, []string{"tech/web"}) || strings.Contains(r.system, "tech/ai") {
				t.Fatalf("tech's request = %+v, want tech/web alone and no tech/ai line", r)
			}
		case slices.Equal(r.ids, []int64{3, 1}):
			if !slices.Equal(r.enum, []string{"tech/ai/llm"}) {
				t.Fatalf("tech/ai's request = %+v, want tech/ai/llm alone", r)
			}
		default:
			t.Fatalf("unexpected request %+v", r)
		}
	}
	hits = catHits(t)
	for id, want := range map[int64][]int64{0: hitSet(br, "tech/web"), 2: hitSet(br, "tech/web"), 1: hitSet(br, "tech/ai/llm"), 3: hitSet(br, "tech/ai/llm")} {
		if !slices.Equal(hits[id], want) {
			t.Errorf("after tech/web: article %d hits %v, want %v", id, hits[id], want)
		}
	}
}

// D141 (review focus 2): a scope inside a closed branch, here a
// feed offers/clothes claims under closed offers, sees its own subtree:
// offers' closure fences others out, never its own.
func TestScopeInsideClosedBranchSeesItsSubtree(t *testing.T) {
	fs := optInFeeds(t)
	br := growTree(t,
		branchSpec{path: "offers", tags: []string{"ofertas"}, closed: true},
		branchSpec{path: "offers/clothes", feeds: []*Feed{fs.weekly}},
		branchSpec{path: "offers/clothes/shoes"},
		branchSpec{path: "offers/clothes/tops"},
		branchSpec{path: "offers/home"})
	addCycle(t, 2, fs.weekly)
	fake := newFakeMessages(t, enumAnswer(t, firstOffered))
	s := newTestSorter(t, fake.srv.URL, 10)
	if n, err := allRound(t, s); err != nil || n != 2 {
		t.Fatalf("round = %d, %v; want both", n, err)
	}
	reqs := sortRequests(t, fake)
	if len(reqs) != 1 {
		t.Fatalf("%d requests, want 1: %+v", len(reqs), reqs)
	}
	if r := reqs[0]; !slices.Equal(r.ids, []int64{1, 0}) || !slices.Equal(r.enum, []string{"offers/clothes/shoes", "offers/clothes/tops"}) ||
		!strings.HasSuffix(r.system, scopeLine("offers/clothes", "")) {
		t.Fatalf("request = %+v, want 1 and 0 over offers/clothes' subtree", r)
	}
	hits := catHits(t)
	for id := range int64(2) {
		if want := hitSet(br, "offers/clothes/shoes"); !slices.Equal(hits[id], want) {
			t.Errorf("article %d hits %v, want %v", id, hits[id], want)
		}
	}
}

// D141 (review focus 3, the anti-goal): closing a branch is a tree
// edit, so the window's claimed articles are sorted again, and a
// tree-claimed article that sat in it leaves it: the whole tree's call no
// longer offers it, and the stand-in, which picks offers whenever it is
// offered, answers without it. The branch's own source's articles stay, and
// every counter matches a recount.
func TestClosingABranchMovesOthersOut(t *testing.T) {
	fs := optInFeeds(t)
	br := growTree(t,
		branchSpec{path: "news"},
		branchSpec{path: "offers", tags: []string{"ofertas"}},
		branchSpec{path: "offers/clothes"})
	claimOnTree(t, []string{"english"})
	addCycle(t, 2, fs.weekly, fs.deals) // 0 english (the tree's), 1 ofertas (offers')
	fake := newFakeMessages(t, enumAnswer(t, func(enum []string, _ sortArticle) []string {
		if slices.Contains(enum, "offers") {
			return []string{"offers"}
		}
		return enum[:1]
	}))
	s := newTestSorter(t, fake.srv.URL, 10)
	if n, err := allRound(t, s); err != nil || n != 2 {
		t.Fatalf("round = %d, %v; want both", n, err)
	}
	if hits := catHits(t); !slices.Equal(hits[0], hitSet(br, "offers")) || !slices.Equal(hits[1], hitSet(br, "offers/clothes")) {
		t.Fatalf("open offers: hits %v, want 0 in offers and 1 in offers/clothes", hits)
	}
	if got := branchCounts(t); got["offers"] != [2]int64{2, 2} || got["news"] != [2]int64{0, 0} {
		t.Fatalf("open offers: counts %v, want offers 2/2, news 0/0", got)
	}
	tv := treeVersion(t)
	setClosed(t, br["offers"], true)
	if treeVersion(t) == tv {
		t.Fatal("closing offers did not move ctv")
	}
	if n, err := allRound(t, s); err != nil || n != 2 {
		t.Fatalf("round after closing = %d, %v; want both sorted again", n, err)
	}
	hits := catHits(t)
	if !slices.Equal(hits[0], hitSet(br, "news")) {
		t.Fatalf("article 0 hits %v after closing offers, want news alone", hits[0])
	}
	if !slices.Equal(hits[1], hitSet(br, "offers/clothes")) {
		t.Fatalf("article 1 hits %v, want offers/clothes and offers: its own source's", hits[1])
	}
	want := map[string][2]int64{"news": {1, 1}, "offers": {1, 1}, "offers/clothes": {1, 1}}
	if got := branchCounts(t); !reflect.DeepEqual(got, want) {
		t.Fatalf("counts after closing = %v, want %v", got, want)
	}
	if total, unread := uncategorized(t); total != 0 || unread != 0 {
		t.Fatalf("No category = %d/%d, want 0/0", total, unread)
	}
	assertStoreClean(t)
}

// D141 (review focus 4): when every top-level branch is closed, a
// tree-claimed article's whole-tree call would offer nothing, so it is
// placed on No category by code: no request, sorted, and counted there.
func TestAllTopLevelClosedPlacesOnNoCategory(t *testing.T) {
	fs := optInFeeds(t)
	growTree(t,
		branchSpec{path: "news", closed: true},
		branchSpec{path: "offers", tags: []string{"ofertas"}, closed: true},
		branchSpec{path: "offers/clothes"})
	claimOnTree(t, []string{"english"})
	addCycle(t, 3, fs.weekly, fs.docs)
	fake := newFakeMessages(t, enumAnswer(t, firstOffered))
	s := newTestSorter(t, fake.srv.URL, 10)
	if n, err := allRound(t, s); err != nil || n != 3 {
		t.Fatalf("round = %d, %v; want the 3 placed on No category", n, err)
	}
	if n := len(fake.requests()); n != 0 {
		t.Fatalf("%d requests, want none: the whole tree's call would offer nothing", n)
	}
	wantSorted(t, 2, 1, 0)
	if got := catHits(t); !reflect.DeepEqual(got, map[int64][]int64{0: {engine.NoCategory}, 1: {engine.NoCategory}, 2: {engine.NoCategory}}) {
		t.Fatalf("hits = %v, want the 3 in No category alone", got)
	}
	if total, unread := uncategorized(t); total != 3 || unread != 3 {
		t.Fatalf("No category = %d/%d, want 3/3", total, unread)
	}
	assertStoreClean(t)
}

// articleTiers reads every article's tier through a connection of its own
// (D189): nil is unscored.
func articleTiers(t *testing.T) map[int64]*int {
	t.Helper()
	other, conn := lockConn(t)
	defer other.Close()
	defer conn.Close()
	rows, err := conn.QueryContext(ctx, `SELECT id, tier FROM articles`)
	if err != nil {
		t.Fatalf("read articles' tiers: %v", err)
	}
	defer rows.Close()
	out := map[int64]*int{}
	for rows.Next() {
		var id int64
		var tier *int
		if err := rows.Scan(&id, &tier); err != nil {
			t.Fatal(err)
		}
		out[id] = tier
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// tierString prints a tier for a failure message: "nil" when unscored.
func tierString(p *int) string {
	if p == nil {
		return "nil"
	}
	return fmt.Sprint(*p)
}

// setProfile stores the relevance profile through the engine
// (D189): a changed non-empty one moves ctv.
func setProfile(t *testing.T, profile string) {
	t.Helper()
	if err := withDB(true, func(ctx context.Context, db *DB) error {
		_, err := db.Tx().SetProfile(ctx, profile)
		return err
	}); err != nil {
		t.Fatalf("set the profile: %v", err)
	}
}

// D189: an article placed by code, with no call (a leaf
// scope, D137), takes its scope's effective fixed tier, and stays unscored
// when the scope has none: there is no tier-only call.
func TestSorterLeafPlacementTakesFixedTier(t *testing.T) {
	for _, c := range []struct {
		name string
		tier *int
	}{
		{"a fixed tier", tierPtr(engine.TierMaybe)},
		{"no fixed tier", nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			fs := scopeFeeds(t)
			addTree(t, branchSpec{path: "deals", feeds: []*Feed{fs.deals}, closed: true, tier: c.tier}, branchSpec{path: "news"})
			addCycle(t, 3, fs.deals)
			fake := newFakeMessages(t, enumAnswer(t, firstOffered))
			s := newTestSorter(t, fake.srv.URL, 10)
			if n, err := allRound(t, s); err != nil || n != 3 {
				t.Fatalf("round = %d, %v; want the 3 placed at their scope", n, err)
			}
			if n := len(fake.requests()); n != 0 {
				t.Fatalf("%d requests, want none: a leaf scope needs no call", n)
			}
			wantSorted(t, 2, 1, 0)
			tiers := articleTiers(t)
			for id := range int64(3) {
				if got := tiers[id]; tierString(got) != tierString(c.tier) {
					t.Errorf("article %d: tier %s, want %s", id, tierString(got), tierString(c.tier))
				}
			}
		})
	}
}

// tierAnswer answers each article of a request with paths(a) and, when
// the request's schema asks for one, the tier tier(a) names
// (D189).
func tierAnswer(t *testing.T, paths func(sortArticle) []string, tier func(sortArticle) string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("read the request: %v", err)
		}
		asks := requestTierEnum(t, body) != nil
		results := []map[string]any{}
		for _, a := range requestBatch(t, body) {
			res := map[string]any{"id": a.ID, "paths": paths(a)}
			if asks {
				res["tier"] = tier(a)
			}
			results = append(results, res)
		}
		b, err := jsonEncode(map[string]any{"results": results})
		if err != nil {
			t.Errorf("encode the answer: %v", err)
		}
		replyMessage("end_turn", strings.TrimSpace(string(b)))(w, r)
	}
}

// D189: a profile edit is a tree edit. After a round with no
// profile (no tier asked for, none written), setting one moves ctv, so the
// window's articles are candidates again, and the next round sends each
// call the profile and the tier schema and writes the tiers it answers,
// a No category verdict's included.
func TestProfileEditRescoresWindow(t *testing.T) {
	_, br := sortFixture(t, 3, "news")
	fake := newFakeMessages(t, tierAnswer(t,
		func(a sortArticle) []string {
			if a.ID == 0 {
				return []string{} // No category, still scored
			}
			return []string{"news"}
		},
		func(a sortArticle) string {
			if a.ID == 0 {
				return "skip"
			}
			return "read"
		}))
	s := newTestSorter(t, fake.srv.URL, 10)
	if n, err := allRound(t, s); err != nil || n != 3 {
		t.Fatalf("first round = %d, %v; want 3", n, err)
	}
	for _, r := range sortRequests(t, fake) {
		if strings.Contains(r.system, "Profile (") {
			t.Fatalf("no profile: a call asks for a tier:\n%s", r.system)
		}
	}
	for id, tier := range articleTiers(t) {
		if tier != nil {
			t.Fatalf("no profile: article %d scored %d", id, *tier)
		}
	}

	before := treeVersion(t)
	setProfile(t, "I follow\n  the news.")
	tv := treeVersion(t)
	if tv == before {
		t.Fatal("a profile edit did not move ctv")
	}
	var cands []int64
	if err := withDB(false, func(ctx context.Context, db *DB) error {
		claimed, err := db.Tx().ClaimedFeeds(ctx)
		if err != nil {
			return err
		}
		cands, err = db.Tx().SortCandidates(ctx, 0, math.MaxInt64, tv, sortBatch, claimed)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(cands, desc(2, 0)) {
		t.Fatalf("candidates under the new ctv = %v, want the window again %v", cands, desc(2, 0))
	}

	calls := len(fake.requests())
	if n, err := allRound(t, s); err != nil || n != 3 {
		t.Fatalf("round after the edit = %d, %v; want 3", n, err)
	}
	reqs := fake.requests()[calls:]
	if len(reqs) != 1 {
		t.Fatalf("%d calls after the edit, want 1", len(reqs))
	}
	if sys := requestSystemText(t, reqs[0].body); !strings.HasSuffix(sys, "\nI follow the news.") {
		t.Fatalf("the call does not carry the profile:\n%s", sys)
	}
	if enum := requestTierEnum(t, reqs[0].body); len(enum) != 4 {
		t.Fatalf("the call's schema asks for no tier: %v", enum)
	}
	want := map[int64]int{0: engine.TierSkip, 1: engine.TierRead, 2: engine.TierRead}
	tiers := articleTiers(t)
	for id, w := range want {
		if got := tiers[id]; got == nil || *got != w {
			t.Errorf("article %d: tier %s, want %d", id, tierString(got), w)
		}
	}
	if hits := catHits(t); !slices.Equal(hits[1], []int64{br["news"]}) || !slices.Equal(hits[0], []int64{engine.NoCategory}) {
		t.Errorf("hits = %v, want 1 and 2 in news, 0 on No category", hits)
	}
}
