package main

import (
	"context"
	"io"
	"log/slog"
	"maps"
	"math/rand/v2"
	"net/http"
	"net/url"
	"runtime/debug"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"drr/doctor"
	"drr/internal/jsonx"
	"drr/mod"
	"drr/trace"
)

// The flight recorder's writer (D176, the flight-recorder design §9): the
// process's traceSink. It decides which items of a committed fetch to keep
// and for how long, scores each against its page, fetches reference pages for
// some samples, writes to traces.db and prunes, all off the fetch's path. It
// never touches drr.db. Its goroutine alone uses the file, so it alone may
// start a damaged one over (recorder I1).

const (
	traceQueueCap = 64
	// maxQueuedBytes bounds what the queued captures hold, besides their
	// count (recorder M7): each holds every exchange body of its fetch (up
	// to trace.MaxBody apiece), its items and their contents, so 64 of them
	// could hold gigabytes for a writer stuck on a slow disk.
	maxQueuedBytes  = 256 << 20
	traceRefCap     = 16
	traceDay        = 24 * time.Hour
	traceShort      = 7 * traceDay  // every recording
	traceLong       = 30 * traceDay // a sample, a note, a keep
	traceNoteCap    = 3             // noted items kept per feed per UTC day
	tracePruneBatch = 500
)

// testHookCoverage runs before each coverage score (scoreCoverage). It does
// nothing: it is a var only so a test can make the score panic
// (TestWriterRecoversFromAPanic, TestTracesReplaySurvivesAPanickingScore) or
// count the scores (TestTracesStepScoresNoCoverage). No real input is known to
// panic it: doctor's FuzzCoverageOf, which make fuzz-be runs, looks for one.
// A recover no test reaches is worse than a seam.
var testHookCoverage = func() {}

// scoreCoverage is doctor.CoverageOf for the writer, its reference pages and
// replay: the one place a coverage is scored (D176). It parses third
// parties' pages, go-readability's extraction included, on goroutines nothing
// else guards: the writer's, and the MCP library's, which runs a tool handler
// with no recover, so a panic there would end drr serve (recorder M3). A
// panic is no coverage (ok false), logged once with its stack.
func scoreCoverage(page []byte, ctype, link, content string) (cov doctor.Coverage, ok bool) {
	defer func() {
		if r := recover(); r != nil {
			slog.Warn("coverage score panicked; no coverage", "link", trace.Redact(link), "panic", r, "stack", string(debug.Stack()))
			cov, ok = doctor.Coverage{}, false
		}
	}()
	testHookCoverage()
	return doctor.CoverageOf(page, ctype, link, content)
}

// coverageReport is what the recorder stores of a scored item: the page's
// coverage share and the whole doctor.Coverage as its report (jsonx, the
// bytes drr_get_trace and drr trace show return), or nil and nil when the
// score panicked (scoreCoverage) or the report does not marshal.
func coverageReport(page []byte, ctype, link, content string) (*float64, []byte) {
	cov, ok := scoreCoverage(page, ctype, link, content)
	if !ok {
		return nil, nil
	}
	rep, err := jsonx.Marshal(cov)
	if err != nil {
		return nil, nil
	}
	return &cov.Share, rep
}

// queuedCapture is a capture in the queue with the bytes it holds.
type queuedCapture struct {
	cp    *fetchCapture
	bytes int64
}

type refJob struct {
	gen     int // the file the fetch was written to (traceWriter.gen)
	fetchID int64
	guid    uint32
	link    string
	content string
}

// fetchedRef is a fetched and scored reference page, which the reference
// goroutine hands to the writer goroutine to store.
type fetchedRef struct {
	job    refJob
	in     trace.Input
	cov    *float64
	report []byte
}

type traceWriter struct {
	q       chan queuedCapture
	queued  atomic.Int64 // the bytes the queued captures hold (maxQueuedBytes)
	dropped atomic.Int64
	dir     string
	// st and gen belong to the writer goroutine. st is nil once a damaged
	// file could not be started over (the recorder is then off); gen counts
	// the start-overs, so a reference page of a fetch in a set-aside file is
	// dropped instead of added to the fresh file's fetch of the same id.
	st     *trace.Store
	gen    int
	refs   chan refJob
	refOut chan fetchedRef
	flushq chan chan struct{}
	refWG  sync.WaitGroup
	noRefs atomic.Bool

	// Test seams. now and rng are used by the writer goroutine only; refBase
	// replaces the reference fetch's SSRF-guarded transport (httptest is on
	// loopback).
	now     func() time.Time
	rng     *rand.Rand
	refBase http.RoundTripper
	day     string // the UTC day the dropped count belongs to

	// The writer goroutine's WARN limit (warn): the last WARN of a run of
	// failures, zero after a write that succeeded, and the failures since.
	warnedAt time.Time
	failures int
}

// newTraceWriter opens traces.db in dataDir for writing.
func newTraceWriter(ctx context.Context, dataDir string) (*traceWriter, error) {
	st, err := trace.Open(ctx, dataDir, true)
	if err != nil {
		return nil, err
	}
	// An existing read-only file opens fine and fails at its first write:
	// find out now (taking the lock, changing nothing), so serve starts with
	// no recorder instead of a failing one.
	if err := st.CheckWritable(ctx); err != nil {
		_ = st.Close()
		return nil, err
	}
	now := time.Now
	return &traceWriter{
		q:      make(chan queuedCapture, traceQueueCap),
		dir:    dataDir,
		st:     st,
		refs:   make(chan refJob, traceRefCap),
		refOut: make(chan fetchedRef),
		flushq: make(chan chan struct{}),
		now:    now,
		rng:    rand.New(rand.NewPCG(uint64(now().UnixNano()), 0x7472616365)), //nolint:gosec // G404: sampling, not security
		day:    now().UTC().Format(time.DateOnly),
	}, nil
}

// startTraceWriter is serve's start: an error WARNs and returns nil, so serve
// runs with no recorder. The open runs under openCtx; the writer runs on wg
// until runCtx ends.
func startTraceWriter(openCtx, runCtx context.Context, dataDir string, wg *sync.WaitGroup) traceSink {
	w, err := newTraceWriter(openCtx, dataDir)
	if err != nil {
		slog.Warn("flight recorder off: cannot open traces.db", "err", err)
		return nil
	}
	if wg != nil {
		wg.Go(func() { w.run(runCtx) })
	}
	return w
}

// submit never blocks: a full queue drops the capture and counts it, as does
// one whose captures hold maxQueuedBytes (recorder M7). Adding before the
// test keeps concurrent submits under the budget.
func (w *traceWriter) submit(cp *fetchCapture) {
	n := cp.heldBytes()
	if w.queued.Add(n) > maxQueuedBytes {
		w.queued.Add(-n)
		w.dropped.Add(1)
		return
	}
	select {
	case w.q <- queuedCapture{cp: cp, bytes: n}:
	default:
		w.queued.Add(-n)
		w.dropped.Add(1)
	}
}

// flush returns once everything submitted before it is written and every
// queued reference fetch is done (tests).
func (w *traceWriter) flush(ctx context.Context) error {
	ack := make(chan struct{})
	select {
	case w.flushq <- ack:
	case <-ctx.Done():
		return ctx.Err()
	}
	select {
	case <-ack:
	case <-ctx.Done():
		return ctx.Err()
	}
	done := make(chan struct{})
	go func() { w.refWG.Wait(); close(done) }()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// run is the writer goroutine; it returns, closing the store, once ctx ends.
// Captures still queued then are written under a short deadline; a reference
// fetch in flight is abandoned.
func (w *traceWriter) run(ctx context.Context) {
	w.checkAtStart(ctx)
	refDone := make(chan struct{})
	go func() { defer close(refDone); w.refLoop(ctx) }()
	tick := time.NewTicker(time.Hour)
	defer tick.Stop()
	w.maintain(ctx, true)
	for {
		select {
		case qc := <-w.q:
			w.handle(ctx, qc)
		case p := <-w.refOut:
			w.addReference(ctx, p)
		case ack := <-w.flushq:
			w.drain(ctx)
			w.maintain(ctx, false)
			close(ack)
		case <-tick.C:
			w.maintain(ctx, false)
		case <-ctx.Done():
			w.noRefs.Store(true)
			<-refDone
			dctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
			w.drain(dctx)
			if n := w.dropped.Swap(0); n > 0 && w.st != nil {
				_ = w.st.AddDropped(dctx, w.day, n)
			}
			cancel()
			if w.st != nil {
				_ = w.st.Close()
			}
			return
		}
	}
}

// checkAtStart makes the checks an open does not, off the fetch's path: a
// QuickCheck, since an open reads only the file's header and page 1, so a
// file damaged past them opens and would fail every write (recorder I1), then
// the removal of every set-aside copy but the newest (recorder M6).
func (w *traceWriter) checkAtStart(ctx context.Context) {
	if err := w.st.QuickCheck(ctx); err != nil && ctx.Err() == nil && !w.startOver(ctx, err) {
		w.warn("quick check", err)
	}
	w.pruneBroken()
}

// startOver replaces the file when err says it is damaged (trace.Corrupt,
// recorder I1): it closes the store, sets the file aside with its -wal and
// -shm (one WARN) and opens a fresh one; when that fails the recorder is
// off, with one WARN. It reports whether err was such damage.
func (w *traceWriter) startOver(ctx context.Context, err error) bool {
	if w.st == nil || !trace.Corrupt(err) {
		return false
	}
	_ = w.st.Close()
	w.gen++
	st, oerr := trace.StartOver(ctx, w.dir, err)
	w.st = st // nil when oerr is set
	if oerr != nil {
		slog.Warn("flight recorder off: traces.db could not be started over", "err", oerr)
		return true
	}
	w.pruneBroken()
	return true
}

func (w *traceWriter) pruneBroken() {
	removed, err := trace.PruneBroken(w.dir)
	if len(removed) > 0 {
		slog.Info("flight recorder: older set-aside copies of traces.db removed", "files", removed)
	}
	if err != nil {
		slog.Warn("flight recorder: an older set-aside copy of traces.db could not be removed", "err", err)
	}
}

func (w *traceWriter) drain(ctx context.Context) {
	for {
		select {
		case qc := <-w.q:
			w.handle(ctx, qc)
		default:
			return
		}
	}
}

// maintain records the finished day's drops and prunes when the UTC day has
// turned (and once at start).
func (w *traceWriter) maintain(ctx context.Context, start bool) {
	now := w.now().UTC()
	day := now.Format(time.DateOnly)
	if day == w.day && !start {
		return
	}
	if day != w.day {
		if n := w.dropped.Swap(0); n > 0 && w.st != nil {
			if err := w.st.AddDropped(ctx, w.day, n); err != nil && !w.startOver(ctx, err) {
				slog.Warn("flight recorder: dropped count not stored", "err", err)
			}
		}
		w.day = day
	}
	if w.st == nil {
		return
	}
	if _, err := w.st.Prune(ctx, now.Unix(), tracePruneBatch); err != nil && ctx.Err() == nil && !w.startOver(ctx, err) {
		slog.Warn("flight recorder: prune failed", "err", err)
	}
}

// handle records one capture. When the file turns out damaged on the way it
// is started over and the capture written to the fresh file, once (recorder
// I1). The coverage that parses third parties' pages is scoreCoverage's,
// which recovers a panic (recorder M3). Any other panic drops the capture and
// counts it: a backstop no test reaches, since the recorder must never end
// drr serve and nothing else guards this goroutine (D176).
func (w *traceWriter) handle(ctx context.Context, qc queuedCapture) {
	w.queued.Add(-qc.bytes)
	cp := qc.cp
	cp.mu.Lock()
	rec := cp.rec
	rec.Items = slices.Clone(cp.rec.Items)
	rec.Inputs = slices.Clone(cp.rec.Inputs)
	cp.mu.Unlock()
	if len(rec.Items) == 0 {
		return
	}
	defer func() {
		if p := recover(); p != nil {
			w.dropped.Add(1)
			slog.Warn("flight recorder: a capture panicked; dropped", "feed", rec.Feed, "panic", p, "stack", string(debug.Stack()))
		}
	}()
	for retried := false; w.st != nil; retried = true {
		err := w.record(ctx, cp, rec)
		if err == nil {
			w.wrote()
			return
		}
		if ctx.Err() != nil {
			return
		}
		if retried || !w.startOver(ctx, err) {
			w.warn("capture", err)
			return
		}
	}
}

// record decides, scores and writes one capture to w.st. Its error is the
// statement's that stopped it. A keep request it cannot spend is WARNed and
// the capture written all the same, unless that error says the file is
// damaged: a failing store is logged per capture, not per item, and at most
// hourly (warn).
func (w *traceWriter) record(ctx context.Context, cp *fetchCapture, rec trace.Recording) error {
	st := w.st
	rec.Items = slices.Clone(rec.Items) // a retry starts from the capture as it came
	now := w.now().UTC()
	dayStart := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC).Unix()
	week, err := st.CountSince(ctx, rec.Feed, now.Add(-traceShort).Unix(), "")
	if err != nil {
		return err
	}
	notes, err := st.CountSince(ctx, rec.Feed, dayStart, "note")
	if err != nil {
		return err
	}
	first, seen, err := st.FirstFetch(ctx, rec.Feed)
	if err != nil {
		return err
	}
	chance := sampleChance(now, first, seen, week+len(rec.Items))
	// The feed's keep requests are read once: a capture spends at most that
	// many, so a feed with none spends no statement on them.
	pending, keepErr := st.PendingKeeps(ctx, rec.Feed)
	keepOK := keepErr == nil
	at := time.Unix(rec.At, 0)
	contents := make([]string, len(rec.Items))
	for i := range rec.Items {
		it := &rec.Items[i]
		if content, ok := cp.content(it.GUID); ok {
			contents[i] = content
		}
		// Precedence (D176): keep, then note, then sample.
		switch {
		case keepOK && pending > 0 && w.takeKeep(ctx, rec.Feed, &keepOK, &keepErr):
			it.Why = "keep"
			pending--
		case len(it.Notes) > 0 && notes < traceNoteCap:
			it.Why = "note"
			notes++
		case w.rng.Float64() < chance:
			it.Why = "sample"
		}
		it.Until = at.Add(traceShort).Unix()
		if it.Why != "" {
			it.Until = at.Add(traceLong).Unix()
		}
		if contents[i] != "" && !pageCutByStep(it.Notes) {
			if page, ctype, found := pageFor(rec.Inputs, it.Link); found {
				it.Coverage, it.Report = coverageReport(page, ctype, it.Link, contents[i])
			}
		}
	}
	if trace.Corrupt(keepErr) {
		return keepErr
	}
	fetchID, err := st.Write(ctx, &rec)
	if err != nil {
		return err
	}
	if keepErr != nil && ctx.Err() == nil {
		w.warn("keep request", keepErr)
	}
	if !rec.Summarize || hasReadability(rec.Pipe) {
		return nil
	}
	for i, it := range rec.Items {
		// A reference is for a stored article (recorder M4, the
		// flight-recorder design §9.2): a sample a step dropped or the
		// session did not store is none, and its page would cost the site a
		// request for nothing.
		if it.Why == "sample" && it.Article != nil && it.Dropped == "" && contents[i] != "" && isHTTPLink(it.Link) {
			w.enqueueRef(refJob{gen: w.gen, fetchID: fetchID, guid: it.GUID, link: it.Link, content: contents[i]})
		}
	}
	return nil
}

// sampleChance is each item's draw of a batch (recorder M5): about one
// sample per feed per day the file covers of that feed, so neither a fresh
// or set-aside file nor a feed new to an old file oversamples its first week
// (a first batch of 20 would otherwise sample about 7 and send as many
// reference requests at once). It is min(1, d/n): d is now minus the feed's
// first fetch in the file (seen false for none) in days, clamped to [1, 7]
// (1 for none); n is the feed's items in the file over the last 7 days, the
// batch included.
func sampleChance(now time.Time, first int64, seen bool, n int) float64 {
	days := 1.0
	if seen {
		days = min(max(now.Sub(time.Unix(first, 0)).Hours()/24, 1), traceShort.Hours()/24)
	}
	return min(1, days/float64(max(1, n)))
}

// takeKeep spends a keep request. An error ends the capture's keep attempts
// (keepOK) and is kept for the one WARN.
func (w *traceWriter) takeKeep(ctx context.Context, feed int, keepOK *bool, failed *error) bool {
	ok, err := w.st.TakeKeep(ctx, feed)
	if err != nil {
		*keepOK = false
		if *failed == nil {
			*failed = err
		}
	}
	return ok
}

// warn logs a failure of the store that is not damage (startOver handles
// that): a full disk, a read-only file system or EIO fails every capture
// alike, and a WARN per capture would flood the log for as long as it lasts
// (D176, recorder M9). The first failure WARNs, then at most one an
// hour, with the failures since the last WARN, this one included; a write
// that succeeds (wrote) starts that over.
func (w *traceWriter) warn(what string, err error) {
	now := w.now()
	w.failures++
	if !w.warnedAt.IsZero() && now.Sub(w.warnedAt) < time.Hour {
		return
	}
	slog.Warn("flight recorder: "+what+" failed", "err", err, "failures", w.failures)
	w.warnedAt, w.failures = now, 0
}

// wrote records a write that succeeded: the next failure WARNs at once.
func (w *traceWriter) wrote() { w.warnedAt, w.failures = time.Time{}, 0 }

// hasReadability reports whether pipe fetches its items' pages itself: a
// #readability that reads the content a step before left records no page,
// so its samples get a reference page too (D179).
func hasReadability(pipe []string) bool {
	return slices.ContainsFunc(pipe, mod.ReadabilityReadsLink)
}

func isHTTPLink(link string) bool {
	_, ok := mod.ParseHTTPURL(link)
	return ok
}

// pageFor is the body and Content-Type of the 2xx page the fetch read for
// link (pageExchange). A cut page would score falsely low, so it counts as
// none.
func pageFor(inputs []trace.Input, link string) ([]byte, string, bool) {
	in, ok := pageExchange(inputs, link)
	if !ok || !wholeBody(in.Meta) {
		return nil, "", false
	}
	ctype, _ := in.Meta["type"].(string)
	return in.Body, ctype, true
}

// pageExchange is the 2xx exchange the fetch read for link: its own, or the
// last hop of a redirect chain from it.
func pageExchange(inputs []trace.Input, link string) (trace.Input, bool) {
	u, err := url.Parse(link)
	if err != nil || link == "" {
		return trace.Input{}, false
	}
	for range 10 {
		key := trace.GetKey(u)
		idx := slices.IndexFunc(inputs, func(in trace.Input) bool { return in.Kind == "http" && in.Key == key })
		if idx < 0 {
			return trace.Input{}, false
		}
		in := inputs[idx]
		status := int(trace.MetaNumber(in.Meta["status"]))
		switch {
		case status >= 200 && status < 300:
			return in, true
		case status >= 300 && status < 400:
			loc, _ := in.Meta["location"].(string)
			next, err := u.Parse(loc)
			if loc == "" || err != nil {
				return trace.Input{}, false
			}
			u = next
		default:
			return trace.Input{}, false
		}
	}
	return trace.Input{}, false
}

// pageCutByStep reports whether a step stopped reading the item's page at a
// limit of its own (#readability's maxbody notes "truncated", D176):
// the exchange then holds only the bytes the step read, maxbody+1, which is
// under trace.MaxBody and so not flagged cut, and a coverage against it would
// score the article against part of its page.
func pageCutByStep(notes []mod.Note) bool {
	return slices.ContainsFunc(notes, func(n mod.Note) bool { return n.Kind == mod.NoteTruncated })
}

// referencePage is a reference input's page when a coverage may be scored
// against it: fetched without error, 2xx, a page as #readability reads one
// (mod.IsPage: an HTML type, or no usable type and a body that sniffs as
// HTML) and whole. A body longer than mod.ReadabilityMaxBody is
// fetchReferencePage stopping at that limit, not the page's end (D176).
func referencePage(in trace.Input) ([]byte, string, bool) {
	ctype, _ := in.Meta["type"].(string)
	status := int(trace.MetaNumber(in.Meta["status"]))
	if in.Meta["error"] != nil || status < 200 || status >= 300 || !mod.IsPage(ctype, in.Body) || !wholeBody(in.Meta) ||
		len(in.Body) > mod.ReadabilityMaxBody {
		return nil, "", false
	}
	return in.Body, ctype, true
}

// wholeBody: the exchange's body is not cut at MaxBody and did not fail
// midway, so a coverage against it would not score falsely low.
func wholeBody(meta map[string]any) bool {
	cut, _ := meta["cut"].(bool)
	return !cut && meta["bodyerror"] == nil
}

func (w *traceWriter) enqueueRef(j refJob) {
	if w.noRefs.Load() {
		return
	}
	w.refWG.Add(1)
	select {
	case w.refs <- j:
	default:
		w.refWG.Done() // the queue is bounded: a reference page is optional
	}
}

// refLoop is the one reference goroutine, off the writer's transactions: it
// fetches and scores each page and hands it to the writer goroutine, which
// stores it (addReference) and marks it done. It never touches the file.
func (w *traceWriter) refLoop(ctx context.Context) {
	for {
		select {
		case j := <-w.refs:
			p, ok := w.reference(ctx, j)
			if !ok {
				w.refWG.Done()
				continue
			}
			select {
			case w.refOut <- p:
			case <-ctx.Done(): // the writer is waiting for this goroutine to end
				w.refWG.Done()
			}
		case <-ctx.Done():
			for {
				select {
				case <-w.refs:
					w.refWG.Done()
				default:
					return
				}
			}
		}
	}
}

// reference fetches the page the way #readability would and scores the
// stored article against it, for the writer to store as the item's
// reference. ok is false once ctx has ended. A score that panicked
// (recorder M3: no pipe step parsed this third party's page first) leaves the
// reference without a coverage (scoreCoverage). Any other panic drops the
// reference (ok false) and leaves this goroutine running: a backstop no test
// reaches, as in handle (D176).
func (w *traceWriter) reference(ctx context.Context, j refJob) (p fetchedRef, ok bool) {
	defer func() {
		if r := recover(); r != nil {
			slog.Warn("flight recorder: a reference page panicked; dropped", "link", trace.Redact(j.link), "panic", r, "stack", string(debug.Stack()))
			p, ok = fetchedRef{}, false
		}
	}()
	var mu sync.Mutex
	var got []trace.Input
	client := *mod.SafeClient()
	base := client.Transport
	if w.refBase != nil {
		base = w.refBase
	}
	client.Transport = trace.RecordingTransport(base, func(in trace.Input) {
		mu.Lock()
		got = append(got, in)
		mu.Unlock()
	})
	rctx, cancel := context.WithTimeout(ctx, mod.ReadabilityTimeout)
	defer cancel()
	ferr := fetchReferencePage(rctx, &client, j.link)
	if ctx.Err() != nil {
		return fetchedRef{}, false
	}
	mu.Lock()
	defer mu.Unlock()
	var in trace.Input
	if n := len(got); n > 0 {
		in = got[n-1]
	} else {
		in = trace.Input{Key: trace.LinkKey(j.link), Meta: map[string]any{}}
	}
	if ferr != nil && in.Meta["error"] == nil {
		meta := maps.Clone(in.Meta)
		meta["error"] = ferr.Error()
		in.Meta = meta
	}
	in.Kind, in.GUID = "reference", j.guid
	if ctype, _ := in.Meta["type"].(string); !mod.IsPage(ctype, in.Body) {
		in.Body = nil // media bytes are never recorded: the exchange's meta only
	}
	var cov *float64
	var report []byte
	// ferr is in the meta by now, so referencePage sees it.
	if page, ctype, ok := referencePage(in); ok {
		cov, report = coverageReport(page, ctype, j.link, j.content)
	}
	return fetchedRef{job: j, in: in, cov: cov, report: report}, true
}

// addReference stores a reference page the reference goroutine fetched,
// unless its fetch is in a file since set aside, and marks it done.
func (w *traceWriter) addReference(ctx context.Context, p fetchedRef) {
	defer w.refWG.Done()
	if w.st == nil || p.job.gen != w.gen {
		return
	}
	switch err := w.st.AddReference(ctx, p.job.fetchID, p.job.guid, p.in, p.cov, p.report); {
	case err == nil:
		w.wrote()
	case ctx.Err() == nil && !w.startOver(ctx, err):
		w.warn("reference", err)
	}
}

func fetchReferencePage(ctx context.Context, client *http.Client, link string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, link, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", mod.ReadabilityUserAgent)
	req.Header.Set("Accept", mod.ReadabilityAccept)
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, err = io.Copy(io.Discard, io.LimitReader(resp.Body, mod.ReadabilityMaxBody+1))
	return err
}
