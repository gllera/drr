package main

import (
	"bytes"
	"context"
	"io"
	"math"
	"math/rand/v2"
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

	"drr/mod"
	"drr/trace"
)

// D176: the flight recorder's writer. Every test drives the writer
// with a fixed clock and a seeded source, over a real traces.db in a temp dir
// and httptest servers only.

var traceT0 = time.Date(2026, 10, 26, 12, 0, 0, 0, time.UTC)

type twFixture struct {
	dir string
	w   *traceWriter
	now atomic.Int64
}

func (f *twFixture) at() int64 { return f.now.Load() }

func newTW(t *testing.T) *twFixture {
	t.Helper()
	return newTWIn(t, t.TempDir())
}

// newTWIn is newTW over dir, which may already hold a traces.db.
func newTWIn(t *testing.T, dir string) *twFixture {
	t.Helper()
	w, err := newTraceWriter(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	f := &twFixture{w: w, dir: dir}
	f.now.Store(traceT0.Unix())
	w.now = func() time.Time { return time.Unix(f.now.Load(), 0).UTC() }
	w.rng = rand.New(rand.NewPCG(1, 4)) //nolint:gosec // G404: a seeded test source
	w.day = traceT0.Format("2006-01-02")
	return f
}

// start runs the writer until the test ends.
func (f *twFixture) start(t *testing.T) {
	t.Helper()
	rctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { defer close(done); f.w.run(rctx) }()
	t.Cleanup(func() { cancel(); <-done })
}

func (f *twFixture) flush(t *testing.T) {
	t.Helper()
	if err := f.w.flush(ctx); err != nil {
		t.Fatal(err)
	}
}

type tcItem struct {
	guid     uint32
	link     string
	content  string
	noted    bool
	notes    []mod.Note // the item's notes, over noted's
	dropped  string     // the step that dropped it: no article
	unstored bool       // the session stored no article for it
}

func mkCap(feed int, at int64, summarize bool, pipe []string, inputs []trace.Input, items ...tcItem) *fetchCapture {
	cp := &fetchCapture{
		rec: trace.Recording{Feed: feed, At: at, Version: "v1", URL: "https://example.com/feed", Ingest: "#feed",
			Pipe: pipe, Summarize: summarize, Inputs: inputs},
		items: map[uint32]*capturedItem{},
	}
	for _, it := range items {
		rec := trace.ItemRec{GUID: it.guid, Title: "t", Link: it.link, Item: []byte(`{"id":1}`), Hash: "h"}
		if it.noted {
			rec.Notes = []mod.Note{{Step: "#x", Kind: "k", Reason: "m"}}
		}
		if it.notes != nil {
			rec.Notes = it.notes
		}
		// An item is a stored article (its id the GUID) unless a step
		// dropped it or the session did not store it.
		rec.Dropped = it.dropped
		if it.dropped == "" && !it.unstored {
			rec.Article = new(int64(it.guid))
		}
		cp.items[it.guid] = &capturedItem{idx: len(cp.rec.Items), link: it.link, content: it.content}
		cp.rec.Items = append(cp.rec.Items, rec)
	}
	return cp
}

// rows lists a feed's items in the writer's current file; call it after a
// flush, which orders it after any start-over.
func (f *twFixture) rows(t *testing.T, feed int, why string) []trace.ItemRow {
	t.Helper()
	rows, err := f.w.st.List(ctx, trace.ListQuery{Feeds: []int{feed}, Why: why, Limit: 5000})
	if err != nil {
		t.Fatal(err)
	}
	return rows
}

func countWhy(rows []trace.ItemRow, why string) int {
	n := 0
	for _, r := range rows {
		if r.Why == why {
			n++
		}
	}
	return n
}

func TestFullQueueDropsWithoutBlocking(t *testing.T) {
	f := newTW(t) // no run: nothing drains the queue, as a writer stuck on a slow disk
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := range 65 {
			f.w.submit(mkCap(1, f.at(), false, nil, nil, tcItem{guid: uint32(i)}), nil)
		}
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("submit blocked")
	}
	if got := f.w.dropped.Load(); got < 1 {
		t.Fatalf("dropped = %d, want at least 1", got)
	}
	if got := len(f.w.q); got != 64 {
		t.Fatalf("queued = %d, want the capacity 64", got)
	}
}

func TestSamplingKeepsAboutOnePerDay(t *testing.T) {
	f := newTW(t)
	// 10 feeds the file covers for the week (each feed's first fetch 10 days
	// old), each with 600 items in it over the week, about 100 a day: a day's
	// 100 more, in fetches of 10, draw 7/(600+n) each, about one a feed
	// (recorder M5).
	const feeds = 10
	var hist []tcItem
	for i := range 600 {
		hist = append(hist, tcItem{guid: uint32(10_000 + i)})
	}
	var olds []*fetchCapture
	for feed := range feeds {
		olds = append(olds, mkCap(feed, f.at()-10*86400, false, nil, nil, tcItem{guid: 20_000}),
			mkCap(feed, f.at()-3*86400, false, nil, nil, hist...))
	}
	for _, old := range olds {
		for i := range old.rec.Items {
			old.rec.Items[i].Until = f.at() + 86400
		}
		if _, err := f.w.st.Write(ctx, &old.rec); err != nil {
			t.Fatal(err)
		}
	}
	f.start(t)
	for feed := range feeds {
		for c := range 10 {
			var items []tcItem
			for i := range 10 {
				items = append(items, tcItem{guid: uint32(10*c + i)})
			}
			f.w.submit(mkCap(feed, f.at(), false, nil, nil, items...), nil)
			f.flush(t) // one at a time: a full queue would drop
		}
	}
	got := 0
	for feed := range feeds {
		rows := f.rows(t, feed, "")
		today := 0
		for _, r := range rows {
			if r.At != f.at() {
				continue
			}
			today++
			if r.Why == "" && r.Until != f.at()+7*86400 {
				t.Fatalf("plain item until %d, want at+7d", r.Until)
			}
			if r.Why == "sample" && r.Until != f.at()+30*86400 {
				t.Fatalf("sample until %d, want at+30d", r.Until)
			}
		}
		if today != 100 {
			t.Fatalf("feed %d: today %d items, want 100", feed, today)
		}
		got += countWhy(rows, "sample")
	}
	if got < 4 || got > 20 {
		t.Fatalf("%d samples over %d feeds' day, want about one a feed", got, feeds)
	}
	// A feed with one item always samples it.
	f.w.submit(mkCap(50, f.at(), false, nil, nil, tcItem{guid: 1}), nil)
	f.flush(t)
	if rows := f.rows(t, 50, ""); len(rows) != 1 || rows[0].Why != "sample" {
		t.Fatalf("lone item rows = %+v", rows)
	}
}

func TestNotedCap(t *testing.T) {
	f := newTW(t)
	f.start(t)
	var items []tcItem
	for i := range 5 {
		items = append(items, tcItem{guid: uint32(i), noted: true})
	}
	f.w.submit(mkCap(1, f.at(), false, nil, nil, items...), nil)
	f.flush(t)
	if got := countWhy(f.rows(t, 1, ""), "note"); got != 3 {
		t.Fatalf("note items = %d, want 3", got)
	}
	// The day's cap holds across recordings.
	f.w.submit(mkCap(1, f.at()+60, false, nil, nil, tcItem{guid: 99, noted: true}), nil)
	f.flush(t)
	if got := countWhy(f.rows(t, 1, ""), "note"); got != 3 {
		t.Fatalf("note items after a second fetch = %d, want 3", got)
	}
}

func TestKeepNext(t *testing.T) {
	f := newTW(t)
	f.start(t)
	if err := f.w.st.Keep(ctx, 7, 2); err != nil {
		t.Fatal(err)
	}
	f.w.submit(mkCap(7, f.at(), false, nil, nil, tcItem{guid: 1, noted: true}, tcItem{guid: 2}, tcItem{guid: 3}), nil)
	f.flush(t)
	rows := f.rows(t, 7, "")
	if got := countWhy(rows, "keep"); got != 2 {
		t.Fatalf("keep items = %d, want 2 (rows %+v)", got, rows)
	}
	for _, r := range rows {
		if r.Why == "keep" && r.Until != f.at()+30*86400 {
			t.Fatalf("keep until %d, want at+30d", r.Until)
		}
	}
	// A keep precedes a note: the noted first item took one.
	if got := countWhy(rows, "note"); got != 0 {
		t.Fatalf("note items = %d, want 0", got)
	}
}

const refPage = `<html><body><article><h1>Head</h1><p>The first paragraph of the page, long enough to read.</p><p>The second paragraph of the page says more of the story.</p></article></body></html>`
const refStored = `<p>The first paragraph of the page, long enough to read.</p><p>The second paragraph of the page says more of the story.</p>`

func TestReferencePageFetched(t *testing.T) {
	var ua atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		ua.Store(r.Header.Get("User-Agent"))
		rw.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = rw.Write([]byte(refPage))
	}))
	defer srv.Close()
	f := newTW(t)
	f.w.refBase = http.DefaultTransport
	f.start(t)
	link := srv.URL + "/a"
	f.w.submit(mkCap(1, f.at(), true, []string{"#default"}, nil, tcItem{guid: 5, link: link, content: refStored}), nil)
	f.flush(t)
	rows := f.rows(t, 1, "sample")
	if len(rows) != 1 || rows[0].Coverage == nil {
		t.Fatalf("rows = %+v, want one sample with a coverage", rows)
	}
	rec, err := f.w.st.Get(ctx, rows[0].FetchID)
	if err != nil {
		t.Fatal(err)
	}
	var ref *trace.Input
	for i := range rec.Inputs {
		if rec.Inputs[i].Kind == "reference" {
			ref = &rec.Inputs[i]
		}
	}
	if ref == nil || ref.GUID != 5 || ref.Key != "GET "+link || len(ref.Body) == 0 {
		t.Fatalf("reference input = %+v", ref)
	}
	if got := ua.Load(); got != mod.ReadabilityUserAgent {
		t.Fatalf("User-Agent = %v", got)
	}

	// No reference for an item whose pipe reads the page itself, nor one outside Summarize.
	f.w.submit(mkCap(3, f.at(), true, []string{"#readability timeout=5s", "#default"}, nil, tcItem{guid: 1, link: link, content: refStored}), nil)
	f.w.submit(mkCap(4, f.at(), false, []string{"#default"}, nil, tcItem{guid: 1, link: link, content: refStored}), nil)
	f.flush(t)
	for _, feed := range []int{3, 4} {
		rows := f.rows(t, feed, "")
		rec, err := f.w.st.Get(ctx, rows[0].FetchID)
		if err != nil {
			t.Fatal(err)
		}
		for _, in := range rec.Inputs {
			if in.Kind == "reference" {
				t.Fatalf("feed %d has a reference input", feed)
			}
		}
	}
}

// D179: a #readability that reads the content a step before left
// fetches no page, so a sample of its feed gets a reference page, as one of a
// feed without #readability does.
func TestReferencePageForContentReadability(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) {
		rw.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = rw.Write([]byte(refPage))
	}))
	defer srv.Close()
	f := newTW(t)
	f.w.refBase = http.DefaultTransport
	f.start(t)
	pipe := []string{"#readability source=content selector=article", "#default"}
	f.w.submit(mkCap(1, f.at(), true, pipe, nil, tcItem{guid: 5, link: srv.URL + "/a", content: refStored}), nil)
	f.flush(t)
	if rows := f.rows(t, 1, "sample"); len(rows) != 1 || rows[0].Coverage == nil {
		t.Fatalf("rows = %+v, want one sample with a coverage", rows)
	}
}

func TestReferenceFailureRecorded(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	link := srv.URL + "/gone"
	srv.Close() // nothing listens any more
	f := newTW(t)
	f.w.refBase = http.DefaultTransport
	f.start(t)
	f.w.submit(mkCap(1, f.at(), true, []string{"#default"}, nil, tcItem{guid: 5, link: link, content: refStored}), nil)
	f.flush(t)
	rows := f.rows(t, 1, "sample")
	if len(rows) != 1 || rows[0].Coverage != nil {
		t.Fatalf("rows = %+v", rows)
	}
	rec, err := f.w.st.Get(ctx, rows[0].FetchID)
	if err != nil {
		t.Fatal(err)
	}
	for _, in := range rec.Inputs {
		if in.Kind == "reference" && in.GUID == 5 && in.Meta["error"] != nil {
			return
		}
	}
	t.Fatalf("no failed reference input in %+v", rec.Inputs)
}

func TestPruneDaily(t *testing.T) {
	f := newTW(t)
	// 2000 items of history keep the draw for a plain item at about 0.35 %.
	var hist []tcItem
	for i := range 2000 {
		hist = append(hist, tcItem{guid: uint32(10_000 + i)})
	}
	old := mkCap(1, f.at()-86400, false, nil, nil, hist...)
	for i := range old.rec.Items {
		old.rec.Items[i].Until = f.at() + 100*86400
	}
	if _, err := f.w.st.Write(ctx, &old.rec); err != nil {
		t.Fatal(err)
	}
	f.start(t)
	t0 := f.at()
	f.w.submit(mkCap(1, t0, false, nil, nil, tcItem{guid: 2}), nil)
	f.w.submit(mkCap(2, t0, false, nil, nil, tcItem{guid: 3}), nil) // a lone item of its feed: a sample
	f.flush(t)
	has := func(feed int, guid uint32) (trace.ItemRow, bool) {
		for _, r := range f.rows(t, feed, "") {
			if r.GUID == guid {
				return r, true
			}
		}
		return trace.ItemRow{}, false
	}
	plain, ok := has(1, 2)
	if !ok || plain.Why != "" || plain.Until != t0+7*86400 {
		t.Fatalf("plain item = %+v (found %v), want Why \"\" until at+7d", plain, ok)
	}
	if smp, ok := has(2, 3); !ok || smp.Why != "sample" || smp.Until != t0+30*86400 {
		t.Fatalf("sample item = %+v (found %v)", smp, ok)
	}
	// Days turn but nothing is past its until: both stay.
	f.now.Store(t0 + 6*86400)
	f.flush(t)
	if _, ok := has(1, 2); !ok {
		t.Fatal("plain item pruned before its until")
	}
	// Past the plain item's until, across a UTC day turn: it goes, the sample stays.
	f.now.Store(t0 + 7*86400 + 3600)
	f.flush(t)
	if _, ok := has(1, 2); ok {
		t.Fatal("plain item survived its until")
	}
	if _, ok := has(2, 3); !ok {
		t.Fatal("sample pruned before its 30 days")
	}
}

func TestDroppedCountedOnTheNextDay(t *testing.T) {
	f := newTW(t)
	f.start(t)
	f.w.dropped.Store(5)
	f.now.Add(86400)
	f.flush(t)
	st, err := f.w.st.Stats(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got := st.DroppedByDay[traceT0.Format("2006-01-02")]; got != 5 {
		t.Fatalf("dropped by day = %v", st.DroppedByDay)
	}
}

func pageInput(key string, status int, extra map[string]any) trace.Input {
	meta := map[string]any{"status": status, "type": "text/html; charset=utf-8"}
	for k, v := range extra {
		meta[k] = v
	}
	return trace.Input{Kind: "http", Key: key, Meta: meta, Body: []byte(refPage)}
}

func TestCoverageAtWrite(t *testing.T) {
	f := newTW(t)
	f.start(t)
	link := "https://example.com/a"
	truncated := []mod.Note{{Step: "#readability", Kind: mod.NoteTruncated, Reason: "page longer than maxbody"}}
	cases := []struct {
		name   string
		inputs []trace.Input
		want   bool
		notes  []mod.Note
	}{
		{"page", []trace.Input{pageInput("GET "+link, 200, nil)}, true, nil},
		// #readability stopped at its maxbody: the exchange holds what it read,
		// under trace.MaxBody and not flagged cut (D176).
		{"page the step cut", []trace.Input{pageInput("GET "+link, 200, nil)}, false, truncated},
		{"page with another note", []trace.Input{pageInput("GET "+link, 200, nil)}, true,
			[]mod.Note{{Step: "#ai", Kind: mod.NoteAIFailed, Reason: "api"}}},
		{"cut page", []trace.Input{pageInput("GET "+link, 200, map[string]any{"cut": true})}, false, nil},
		{"failed body", []trace.Input{pageInput("GET "+link, 200, map[string]any{"bodyerror": "unexpected EOF"})}, false, nil},
		{"no page", nil, false, nil},
		{"error page", []trace.Input{pageInput("GET "+link, 500, nil)}, false, nil},
		{"redirect", []trace.Input{
			pageInput("GET "+link, 301, map[string]any{"location": "/b"}),
			pageInput("GET https://example.com/b", 200, nil)}, true, nil},
		{"redirect to a cut page", []trace.Input{
			pageInput("GET "+link, 301, map[string]any{"location": "/b"}),
			pageInput("GET https://example.com/b", 200, map[string]any{"cut": true})}, false, nil},
	}
	for i, c := range cases {
		feed := 100 + i
		f.w.submit(mkCap(feed, f.at(), false, []string{"#readability"}, c.inputs, tcItem{guid: 1, link: link, content: refStored, notes: c.notes}), nil)
		f.flush(t)
		rows := f.rows(t, feed, "")
		if len(rows) != 1 {
			t.Fatalf("%s: rows %+v", c.name, rows)
		}
		if got := rows[0].Coverage != nil; got != c.want {
			t.Errorf("%s: coverage present = %v, want %v", c.name, got, c.want)
		}
	}
}

func TestShutdownDoesNotWaitForAReferenceFetch(t *testing.T) {
	release := make(chan struct{})
	entered := make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		select {
		case entered <- struct{}{}:
		default:
		}
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	defer srv.Close()
	defer close(release)
	f := newTW(t)
	f.w.refBase = http.DefaultTransport
	rctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { defer close(done); f.w.run(rctx) }()
	for i := range 20 {
		f.w.submit(mkCap(1, f.at(), true, []string{"#default"}, nil, tcItem{guid: uint32(i), link: srv.URL + "/slow", content: refStored}), nil)
	}
	select {
	case <-entered: // a reference fetch is now hanging on the server
	case <-time.After(10 * time.Second):
		t.Fatal("no reference fetch started")
	}
	start := time.Now()
	cancel()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("run did not return after its context ended")
	}
	if d := time.Since(start); d > 8*time.Second {
		t.Fatalf("shutdown took %v", d)
	}
}

func TestNewTraceWriterUnwritable(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes through 0444")
	}
	dir := t.TempDir()
	w, err := newTraceWriter(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	_ = w.st.Close()
	if err := os.Chmod(filepath.Join(dir, trace.FileName), 0o444); err != nil {
		t.Fatal(err)
	}
	if w, err := newTraceWriter(ctx, dir); err == nil {
		_ = w.st.Close()
		t.Fatal("newTraceWriter over a read-only traces.db returned no error")
	}
	// serve's rule: an error leaves the sink nil, and a nil sink records nothing.
	if sink := startTraceWriter(ctx, ctx, dir, nil); sink != nil {
		t.Fatal("startTraceWriter returned a sink for an unwritable store")
	}
}

// D176 (recorder M5): the draw is min(1, d/n), d the days the file
// covers of the feed (now minus its first fetch, clamped to [1, 7]; 1 for a
// feed the file does not hold) and n the feed's items in it over the last 7
// days, the batch included. A
// fresh file's 100-item batch samples about one, not the 7 of a week's rate
// nor the 25 that counting the batch item by item gave.
func TestSamplingOnAFreshFile(t *testing.T) {
	const day = 86400
	now := traceT0.Unix()
	for _, c := range []struct {
		name  string
		first int64
		seen  bool
		n     int
		want  float64
	}{
		{"a feed new to the file", 0, false, 100, 0.01},
		{"a feed of an hour", now - 3600, true, 50, 0.02},
		{"three days", now - 3*day, true, 300, 0.01},
		{"a month, clamped to the week", now - 30*day, true, 700, 0.01},
		{"a lone item", 0, false, 1, 1},
		{"a week of one item", now - 7*day, true, 1, 1},
	} {
		if got := sampleChance(traceT0, c.first, c.seen, c.n); math.Abs(got-c.want) > 1e-9 {
			t.Errorf("%s: sampleChance = %v, want %v", c.name, got, c.want)
		}
	}

	// 40 feeds, each a first fetch of 100 items into a fresh file.
	f := newTW(t)
	f.start(t)
	if samples := firstBatches(t, f, 40); samples < 20 || samples > 70 {
		t.Fatalf("%d samples over 40 batches of 100, want about one a batch", samples)
	}
}

// D176 (recorder M5): d is the days the file covers of the feed, not
// of the file. A feed new to a file that another feed has filled for 10 days
// draws 1/n on its first batch, as on a fresh file, not 7/n: 40 first batches
// of 100 items sample about one each, not seven (and send as many reference
// requests at once).
func TestSamplingANewFeedInAnOldFile(t *testing.T) {
	f := newTW(t)
	old := mkCap(99, f.at()-10*86400, false, nil, nil, tcItem{guid: 1})
	old.rec.Items[0].Until = f.at() + 86400
	if _, err := f.w.st.Write(ctx, &old.rec); err != nil {
		t.Fatal(err)
	}
	f.start(t)
	if samples := firstBatches(t, f, 40); samples < 20 || samples > 70 {
		t.Fatalf("%d samples over 40 first batches of 100 in a 10-day file, want about one a batch", samples)
	}
}

// firstBatches submits a first fetch of 100 items for each of feeds 0 to
// feeds-1, one at a time (a full queue would drop), and returns the samples
// they drew.
func firstBatches(t *testing.T, f *twFixture, feeds int) int {
	t.Helper()
	for feed := range feeds {
		var items []tcItem
		for i := range 100 {
			items = append(items, tcItem{guid: uint32(i)})
		}
		f.w.submit(mkCap(feed, f.at(), false, nil, nil, items...), nil)
		f.flush(t)
	}
	samples := 0
	for feed := range feeds {
		rows := f.rows(t, feed, "")
		if len(rows) != 100 {
			t.Fatalf("feed %d: %d rows, want 100", feed, len(rows))
		}
		samples += countWhy(rows, "sample")
	}
	return samples
}

// writeRecordings writes n recordings of feed 1 (a 200 KB page each) into
// dir's traces.db and closes it, folding the WAL into the main file
// (recorder I1's probe).
func writeRecordings(t *testing.T, dir string, n int) {
	t.Helper()
	st, err := trace.Open(ctx, dir, true)
	if err != nil {
		t.Fatal(err)
	}
	page := bytes.Repeat([]byte("abcdefghij"), 20000)
	for i := range n {
		in := trace.Input{Kind: "http", Key: "GET https://example.com/feed", Meta: map[string]any{"status": 200}, Body: append(page, byte(i))}
		rec := mkCap(1, traceT0.Unix()-int64(n-i)*60, false, nil, []trace.Input{in}, tcItem{guid: uint32(i)}).rec
		rec.Items[0].Until = traceT0.Add(traceDay).Unix()
		if _, err := st.Write(ctx, &rec); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
}

// damagePages overwrites pages from..to (1-based, SQLite's 4 KiB) of dir's
// traces.db with junk. Page 1, the header and the schema, stays sound.
func damagePages(t *testing.T, dir string, from, to int) {
	t.Helper()
	f, err := os.OpenFile(filepath.Join(dir, trace.FileName), os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	if _, err := f.WriteAt(bytes.Repeat([]byte{0xA5}, 4096*(to-from+1)), int64(4096*(from-1))); err != nil {
		t.Fatal(err)
	}
}

// brokenFiles is the names of dir's traces.db.broken-* files, sorted; sets
// keeps only the main files (one per set-aside).
func brokenFiles(t *testing.T, dir string, sets bool) []string {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(dir, trace.FileName+".broken-*"))
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, p := range paths {
		name := filepath.Base(p)
		if sets && (strings.HasSuffix(name, "-wal") || strings.HasSuffix(name, "-shm")) {
			continue
		}
		out = append(out, name)
	}
	slices.Sort(out)
	return out
}

// D176 (recorder I1): a file damaged while serve runs, with a CLI
// reader holding it open. The capture that meets the damage sets the file
// aside (one WARN) and is written to a fresh one; the reader errors or reads
// the old file, and the writer carries on.
func TestWriterSetsAsideACorruptStoreAtRuntime(t *testing.T) {
	logs := captureLogs(t)
	dir := t.TempDir()
	writeRecordings(t, dir, 20)
	f := newTWIn(t, dir)
	f.start(t)
	f.flush(t)                             // the start's QuickCheck has passed: the damage comes after it
	ro, err := trace.Open(ctx, dir, false) // `drr trace ls`
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ro.Close() }()
	if rows, err := ro.List(ctx, trace.ListQuery{}); err != nil || len(rows) != 20 {
		t.Fatalf("the reader before the damage: %d rows, %v", len(rows), err)
	}
	damagePages(t, dir, 2, 6)
	// The writer's page cache holds this small file whole, as it never holds a
	// real one: a write by another connection, as `drr trace keep` makes,
	// has it read the pages again.
	k, err := trace.OpenForKeep(ctx, dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := k.Keep(ctx, 99, 1); err != nil {
		t.Fatal(err)
	}
	_ = k.Close()

	f.w.submit(mkCap(2, f.at(), false, nil, nil, tcItem{guid: 7}), nil)
	f.flush(t)
	if sets := brokenFiles(t, dir, true); len(sets) != 1 {
		t.Fatalf("set-aside copies = %v, want one", sets)
	}
	if st, err := f.w.st.Stats(ctx); err != nil || st.Fetches != 1 {
		t.Fatalf("the fresh file: %+v %v, want the one capture", st, err)
	}
	if rows := f.rows(t, 2, ""); len(rows) != 1 || rows[0].GUID != 7 {
		t.Fatalf("the fresh file's rows = %+v, want the capture", rows)
	}
	// The reader still holds the old file: an error or its rows, no panic.
	if _, err := ro.List(ctx, trace.ListQuery{}); err != nil {
		t.Logf("the reader after the set-aside: %v", err)
	}
	out := logs.String()
	if n := strings.Count(out, "traces.db set aside"); n != 1 || strings.Contains(out, "capture failed") {
		t.Fatalf("logs = %s; want one set-aside WARN and no failed capture", out)
	}
	f.w.submit(mkCap(3, f.at(), false, nil, nil, tcItem{guid: 8}), nil)
	f.flush(t)
	if rows := f.rows(t, 3, ""); len(rows) != 1 {
		t.Fatalf("the next capture's rows = %+v", rows)
	}
}

// D176 (recorder I1): a file damaged before serve starts passes the
// open (its header is sound); the writer's QuickCheck sets it aside before
// the first write. The damage is to the inputs table and its key, which no
// statement the writer runs before such a write reads (the counts, Stats,
// Prune): only the check finds it.
func TestWriterQuickCheckAtStart(t *testing.T) {
	dir := t.TempDir()
	writeRecordings(t, dir, 20)
	damagePages(t, dir, 3, 4)
	f := newTWIn(t, dir)
	f.start(t)
	f.flush(t)
	if sets := brokenFiles(t, dir, true); len(sets) != 1 {
		t.Fatalf("set-aside copies = %v, want one at start", sets)
	}
	if st, err := f.w.st.Stats(ctx); err != nil || st.Fetches != 0 {
		t.Fatalf("the file after start: %+v %v, want a fresh one", st, err)
	}
	f.w.submit(mkCap(2, f.at(), false, nil, nil, tcItem{guid: 7}), nil)
	f.flush(t)
	if rows := f.rows(t, 2, ""); len(rows) != 1 {
		t.Fatalf("rows = %+v, want the capture in the fresh file", rows)
	}
}

// D176 (recorder M6): at start the writer deletes every set-aside set
// (traces.db.broken-<unix> with its -wal and -shm) but the newest, by its
// number; a name that is no set is left alone.
func TestWriterKeepsOnlyTheNewestBrokenSet(t *testing.T) {
	dir := t.TempDir()
	base := filepath.Join(dir, trace.FileName)
	for _, sfx := range []string{
		".broken-999", ".broken-999-wal", ".broken-999-shm",
		".broken-1000", ".broken-1000-wal", // the newest: 1000 > 999
		".broken-500-wal", // a set whose main file is gone
		".broken-notes",   // no set
	} {
		if err := os.WriteFile(base+sfx, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	f := newTWIn(t, dir)
	f.start(t)
	f.flush(t)
	want := []string{"traces.db.broken-1000", "traces.db.broken-1000-wal", "traces.db.broken-notes"}
	if got := brokenFiles(t, dir, false); !slices.Equal(got, want) {
		t.Fatalf("left %v, want %v", got, want)
	}
}

// D176 (recorder M3): a panic while the writer scores a capture's page
// or a reference page is that score's alone (scoreCoverage): the capture is
// written and the reference stored, each without a coverage, nothing is
// counted as dropped, and the writer goes on with the next. No real input is
// known to panic the score (doctor's FuzzCoverageOf), so testHookCoverage
// makes one.
func TestWriterRecoversFromAPanic(t *testing.T) {
	var panics atomic.Int64 // the hook panics while this is above zero
	prev := testHookCoverage
	testHookCoverage = func() {
		if panics.Add(-1) >= 0 {
			panic("a coverage parse that panics")
		}
	}
	t.Cleanup(func() { testHookCoverage = prev }) // after the writer stops (cleanups run last first)
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		rw.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(rw, refPage)
	}))
	defer srv.Close()
	f := newTW(t)
	f.w.refBase = http.DefaultTransport
	f.start(t)

	link := "https://example.com/a"
	page := []trace.Input{pageInput("GET "+link, 200, nil)}
	panics.Store(1)
	f.w.submit(mkCap(1, f.at(), false, []string{"#readability"}, page, tcItem{guid: 1, link: link, content: refStored}), nil)
	f.flush(t)
	if rows := f.rows(t, 1, ""); len(rows) != 1 || rows[0].Coverage != nil {
		t.Fatalf("the capture that panicked: rows %+v, want it written without a coverage", rows)
	}
	if got := f.w.dropped.Load(); got != 0 {
		t.Fatalf("dropped = %d, want none", got)
	}
	f.w.submit(mkCap(2, f.at(), false, []string{"#readability"}, page, tcItem{guid: 1, link: link, content: refStored}), nil)
	f.flush(t)
	if rows := f.rows(t, 2, ""); len(rows) != 1 || rows[0].Coverage == nil {
		t.Fatalf("the next capture's rows = %+v, want one with a coverage", rows)
	}

	// A reference page (a lone sampled article of a Summarize feed).
	panics.Store(1)
	for _, feed := range []int{3, 4} {
		f.w.submit(mkCap(feed, f.at(), true, []string{"#default"}, nil, tcItem{guid: 5, link: srv.URL + "/a", content: refStored}), nil)
		f.flush(t)
	}
	for feed, scored := range map[int]bool{3: false, 4: true} {
		rows := f.rows(t, feed, "sample")
		if len(rows) != 1 {
			t.Fatalf("feed %d rows = %+v", feed, rows)
		}
		rec, err := f.w.st.Get(ctx, rows[0].FetchID)
		if err != nil {
			t.Fatal(err)
		}
		if !slices.ContainsFunc(rec.Inputs, func(in trace.Input) bool { return in.Kind == "reference" }) {
			t.Errorf("feed %d: no reference stored", feed)
		}
		if got := rows[0].Coverage != nil; got != scored {
			t.Errorf("feed %d: a coverage = %v, want %v", feed, got, scored)
		}
	}
}

// D176 (recorder M7): the queue holds at most maxQueuedBytes of what
// its captures hold, besides traceQueueCap of them; a capture past it is
// dropped and counted, and a capture the writer takes off frees its share.
func TestQueueByteBudget(t *testing.T) {
	f := newTW(t)                // no run yet: the writer is held
	big := make([]byte, 100<<20) // one allocation every capture shares
	bigCap := func() *fetchCapture {
		// No item: the writer takes it off the queue and writes nothing.
		return mkCap(1, f.at(), false, nil, []trace.Input{{Kind: "http", Key: "GET https://example.com/feed", Body: big}})
	}
	for range 3 {
		f.w.submit(bigCap(), nil)
	}
	if got, q := f.w.dropped.Load(), len(f.w.q); got != 1 || q != 2 {
		t.Fatalf("dropped %d, queued %d; want the third 100 MiB capture dropped past %d MiB", got, q, maxQueuedBytes>>20)
	}
	f.w.submit(mkCap(1, f.at(), false, nil, nil, tcItem{guid: 1}), nil)
	if got, q := f.w.dropped.Load(), len(f.w.q); got != 1 || q != 3 {
		t.Fatalf("dropped %d, queued %d; want a small capture still queued", got, q)
	}
	f.start(t)
	f.flush(t)
	for range 2 {
		f.w.submit(bigCap(), nil)
	}
	if got := f.w.dropped.Load(); got != 1 {
		t.Fatalf("dropped = %d after the queue drained, want no more", got)
	}
}

// D176 (recorder M4): a reference page is fetched for a sampled
// article only: a sample a step dropped, or one the session did not store,
// costs the site no request.
func TestReferenceOnlyForStoredArticles(t *testing.T) {
	var mu sync.Mutex
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.URL.Path)
		mu.Unlock()
		rw.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(rw, refPage)
	}))
	defer srv.Close()
	f := newTW(t)
	f.w.refBase = http.DefaultTransport
	f.start(t)
	for feed, it := range []tcItem{
		{guid: 5, link: srv.URL + "/dropped", content: refStored, dropped: "filter"},
		{guid: 5, link: srv.URL + "/unstored", content: refStored, unstored: true},
		{guid: 5, link: srv.URL + "/stored", content: refStored},
	} {
		f.w.submit(mkCap(feed, f.at(), true, []string{"#filter title=x", "#default"}, nil, it), nil)
		f.flush(t)
		if rows := f.rows(t, feed, "sample"); len(rows) != 1 {
			t.Fatalf("feed %d rows = %+v, want its lone item sampled", feed, rows)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(paths, []string{"/stored"}) {
		t.Fatalf("reference requests = %v, want only the stored article's", paths)
	}
}

func TestReferenceKeepsOnlyPages(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		rw.Header().Set("Content-Type", "image/png")
		_, _ = rw.Write([]byte("\x89PNG not a page"))
	}))
	defer srv.Close()
	f := newTW(t)
	f.w.refBase = http.DefaultTransport
	f.start(t)
	f.w.submit(mkCap(1, f.at(), true, []string{"#default"}, nil, tcItem{guid: 5, link: srv.URL + "/a.png", content: refStored}), nil)
	f.flush(t)
	rows := f.rows(t, 1, "sample")
	if len(rows) != 1 || rows[0].Coverage != nil {
		t.Fatalf("rows = %+v", rows)
	}
	rec, err := f.w.st.Get(ctx, rows[0].FetchID)
	if err != nil {
		t.Fatal(err)
	}
	for _, in := range rec.Inputs {
		if in.Kind == "reference" {
			if len(in.Body) != 0 || in.Meta["type"] != "image/png" {
				t.Fatalf("reference = %+v, want its meta only", in)
			}
			return
		}
	}
	t.Fatal("no reference input")
}

// D176 (final Minor 5): a reference page served with no type,
// text/plain or application/octet-stream is a page when its first bytes sniff
// as HTML, as #readability reads it (mod.IsPage): kept and scored. Plain text
// so served is not, and keeps its meta only.
func TestReferenceSniffsAnUntypedPage(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		body := refPage
		switch r.URL.Path {
		case "/none":
			rw.Header()["Content-Type"] = nil // no type, and no sniffing by the server
		case "/plain":
			rw.Header().Set("Content-Type", "text/plain")
		case "/octet":
			rw.Header().Set("Content-Type", "application/octet-stream")
		case "/text":
			rw.Header().Set("Content-Type", "text/plain; charset=utf-8")
			body = "The first paragraph of the page, long enough to read."
		}
		_, _ = io.WriteString(rw, body)
	}))
	defer srv.Close()
	f := newTW(t)
	f.w.refBase = http.DefaultTransport
	f.start(t)
	for feed, c := range []struct {
		path string
		page bool
	}{{"/none", true}, {"/plain", true}, {"/octet", true}, {"/text", false}} {
		f.w.submit(mkCap(feed, f.at(), true, []string{"#default"}, nil, tcItem{guid: 5, link: srv.URL + c.path, content: refStored}), nil)
		f.flush(t)
		rows := f.rows(t, feed, "sample")
		if len(rows) != 1 {
			t.Fatalf("%s: rows = %+v", c.path, rows)
		}
		rec, err := f.w.st.Get(ctx, rows[0].FetchID)
		if err != nil {
			t.Fatal(err)
		}
		i := slices.IndexFunc(rec.Inputs, func(in trace.Input) bool { return in.Kind == "reference" })
		if i < 0 {
			t.Fatalf("%s: no reference input", c.path)
		}
		if kept, scored := len(rec.Inputs[i].Body) > 0, rows[0].Coverage != nil; kept != c.page || scored != c.page {
			t.Errorf("%s: body kept %v, scored %v; want %v", c.path, kept, scored, c.page)
		}
	}
}

// A page longer than #readability's default maxbody: the reference fetch
// stops at mod.ReadabilityMaxBody+1 bytes, which is what the recording holds,
// under trace.MaxBody and not flagged cut, so the reference is kept but not
// scored (D176). referencePage takes the limit itself, either side.
func TestReferenceLongerThanTheLimitIsNotScored(t *testing.T) {
	long := refPage + "<!--" + strings.Repeat("x", mod.ReadabilityMaxBody) + "-->"
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		rw.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(rw, long)
	}))
	defer srv.Close()
	f := newTW(t)
	f.w.refBase = http.DefaultTransport
	f.start(t)
	f.w.submit(mkCap(1, f.at(), true, []string{"#default"}, nil, tcItem{guid: 5, link: srv.URL + "/a", content: refStored}), nil)
	f.flush(t)
	rows := f.rows(t, 1, "sample")
	if len(rows) != 1 || rows[0].Coverage != nil {
		t.Fatalf("rows = %+v, want one sample without a coverage", rows)
	}
	rec, err := f.w.st.Get(ctx, rows[0].FetchID)
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(rec.Inputs, func(in trace.Input) bool { return in.Kind == "reference" })
	if i < 0 {
		t.Fatal("no reference input")
	}
	if ref := rec.Inputs[i]; len(ref.Body) != mod.ReadabilityMaxBody+1 || ref.Meta["cut"] != nil {
		t.Fatalf("reference body %d bytes, cut %v; want the %d bytes read, unflagged", len(ref.Body), ref.Meta["cut"], mod.ReadabilityMaxBody+1)
	}

	at := func(n int) trace.Input {
		return trace.Input{Kind: "reference", Meta: map[string]any{"status": 200.0, "type": "text/html"}, Body: []byte(long[:n])}
	}
	if _, _, ok := referencePage(at(mod.ReadabilityMaxBody)); !ok {
		t.Error("a page of exactly the limit is refused")
	}
	if _, _, ok := referencePage(at(mod.ReadabilityMaxBody + 1)); ok {
		t.Error("a page past the limit is scored")
	}
}

// The production path has no transport override: the SSRF guard refuses a
// loopback link, and the recording says why.
func TestReferenceBlockedByTheGuard(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("the guard let a loopback request through")
	}))
	defer srv.Close()
	f := newTW(t)
	f.start(t)
	f.w.submit(mkCap(1, f.at(), true, []string{"#default"}, nil, tcItem{guid: 5, link: srv.URL + "/a", content: refStored}), nil)
	f.flush(t)
	rows := f.rows(t, 1, "sample")
	if len(rows) != 1 {
		t.Fatalf("rows = %+v", rows)
	}
	rec, err := f.w.st.Get(ctx, rows[0].FetchID)
	if err != nil {
		t.Fatal(err)
	}
	for _, in := range rec.Inputs {
		if in.Kind == "reference" {
			if in.Meta["class"] != "blocked" || in.Meta["error"] == nil {
				t.Fatalf("reference meta = %v, want class blocked", in.Meta)
			}
			return
		}
	}
	t.Fatal("no reference input")
}

func TestNoReferenceForANonHTTPLink(t *testing.T) {
	f := newTW(t)
	f.w.refBase = http.DefaultTransport
	f.start(t)
	f.w.submit(mkCap(1, f.at(), true, []string{"#default"}, nil, tcItem{guid: 5, link: "ftp://example.com/a", content: refStored}), nil)
	f.flush(t)
	rows := f.rows(t, 1, "sample")
	if len(rows) != 1 {
		t.Fatalf("rows = %+v", rows)
	}
	rec, err := f.w.st.Get(ctx, rows[0].FetchID)
	if err != nil {
		t.Fatal(err)
	}
	for _, in := range rec.Inputs {
		if in.Kind == "reference" {
			t.Fatalf("reference input for a non-http link: %+v", in)
		}
	}
}

func TestDroppedCountStoredAtShutdown(t *testing.T) {
	f := newTW(t)
	rctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { defer close(done); f.w.run(rctx) }()
	f.w.dropped.Store(4)
	cancel()
	<-done
	st, err := trace.Open(ctx, f.dir, false)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	stats, err := st.Stats(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got := stats.DroppedByDay[traceT0.Format("2006-01-02")]; got != 4 {
		t.Fatalf("dropped by day = %v", stats.DroppedByDay)
	}
}

// D176 (recorder M9): a store that fails every write for a reason
// other than damage (a full disk, a read-only file system, EIO; here a
// closed store, "sql: database is closed") WARNs at its first failure, then
// at most once an hour with the failures since the last WARN; a write that
// succeeds starts that over. The writer's goroutine is the test's, and its
// clock the fixture's.
func TestWriterFailingStoreWarnsHourly(t *testing.T) {
	logs := captureLogs(t)
	f := newTW(t)
	good := f.w.st
	bad, err := trace.Open(ctx, f.dir, true)
	if err != nil {
		t.Fatal(err)
	}
	_ = bad.Close()
	capture := func() {
		f.w.handle(ctx, queuedCapture{cp: mkCap(1, f.at(), false, nil, nil, tcItem{guid: 1})})
	}
	warns := func() []string {
		var out []string
		for l := range strings.Lines(logs.String()) {
			if strings.Contains(l, "capture failed") {
				out = append(out, l)
			}
		}
		return out
	}

	f.w.st = bad
	capture()
	if w := warns(); len(w) != 1 || !strings.Contains(w[0], "database is closed") {
		t.Fatalf("first failure: %q, want one WARN", w)
	}
	for range 10 { // ten more within the hour
		f.now.Add(300)
		capture()
	}
	if w := warns(); len(w) != 1 {
		t.Fatalf("within the hour: %d WARNs, want still one:\n%s", len(w), logs)
	}
	f.now.Add(3600)
	capture()
	if w := warns(); len(w) != 2 || !strings.Contains(w[1], "failures=11") {
		t.Fatalf("an hour on: %q, want a second WARN counting 11 failures", w)
	}
	f.now.Add(60)
	capture()
	if w := warns(); len(w) != 2 {
		t.Fatalf("a minute after: %d WARNs, want still two", len(w))
	}

	f.w.st = good
	capture()
	f.w.st = bad
	capture()
	if w := warns(); len(w) != 3 || !strings.Contains(w[2], "failures=1") {
		t.Fatalf("after a write that succeeded: %q, want a WARN at once", w)
	}
	f.w.st = good
}
