package main

import (
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"drr/aitx"
	"drr/ingest"
	"drr/internal/jsonx"
	"drr/mod"
	"drr/trace"
)

// D176: the capture in the fetch. A fake sink stands in for Task 6's
// writer: it keeps what it is given, and the tests assert on cap.rec.

type fakeSink struct {
	mu     sync.Mutex
	caps   []*fetchCapture
	stored [][]storedItem
}

func (s *fakeSink) submit(cp *fetchCapture, stored []storedItem) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.caps = append(s.caps, cp)
	s.stored = append(s.stored, stored)
}

func (s *fakeSink) recs() []*fetchCapture {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]*fetchCapture(nil), s.caps...)
}

// runRecordedCycle is one scheduled cycle of the serve loop: the only kind
// that records.
func runRecordedCycle(t *testing.T) {
	t.Helper()
	if _, err := (&FetchCmd{record: true}).runFetch(ctx, newFetchClient(2), nil); err != nil {
		t.Fatalf("fetch cycle: %v", err)
	}
}

func useFakeSink(t *testing.T) *fakeSink {
	t.Helper()
	s := &fakeSink{}
	procTraces = s
	t.Cleanup(func() { procTraces = nil })
	return s
}

const tracePage = `<html><head><title>The page</title></head><body><article><h1>The page</h1><p>The first paragraph of the page, long enough to read.</p><p>The second paragraph of the page says more of the story.</p></article></body></html>`

// traceFeed serves /feed (an RSS of the items given, each linking to its
// own /page/<n>), /page/<n> and counts the requests. fail makes /feed answer 500.
type traceFeed struct {
	srv      *httptest.Server
	mu       sync.Mutex
	items    []string // titles
	fail     bool
	onGet    func()
	authSeen bool // a request carried an Authorization header
}

func newTraceFeed(t *testing.T, titles ...string) *traceFeed {
	t.Helper()
	f := &traceFeed{items: titles}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		items, fail, onGet := f.items, f.fail, f.onGet
		if r.Header.Get("Authorization") != "" {
			f.authSeen = true
		}
		f.mu.Unlock()
		switch {
		case strings.HasPrefix(r.URL.Path, "/gone/"):
			http.NotFound(w, r)
		case strings.HasPrefix(r.URL.Path, "/page/"):
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			io.WriteString(w, tracePage)
		case r.URL.Path == "/feed":
			if onGet != nil {
				onGet()
			}
			if fail {
				http.Error(w, "boom", http.StatusInternalServerError)
				return
			}
			var b strings.Builder
			b.WriteString(`<?xml version="1.0"?><rss version="2.0"><channel><title>T</title>`)
			for n, title := range items {
				dir := "page"
				if strings.HasPrefix(title, "Gone") {
					dir = "gone"
				}
				fmt.Fprintf(&b, `<item><title>%s</title><link>%s/%s/%d</link><guid>g-%s</guid><pubDate>Tue, 21 Oct 2025 10:00:00 GMT</pubDate><description>&lt;p&gt;Excerpt of %s&lt;/p&gt;</description></item>`,
					title, f.srv.URL, dir, n, title, title)
			}
			b.WriteString(`</channel></rss>`)
			w.Header().Set("Content-Type", "application/rss+xml")
			io.WriteString(w, b.String())
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *traceFeed) url() string { return f.srv.URL + "/feed" }

func inputOf(rec trace.Recording, kind, key string) *trace.Input {
	for i := range rec.Inputs {
		if rec.Inputs[i].Kind == kind && (key == "" || rec.Inputs[i].Key == key) {
			return &rec.Inputs[i]
		}
	}
	return nil
}

func TestCaptureRecordsAFetch(t *testing.T) {
	db, _ := setupTestDB(t)
	allowLoopback(t)
	sink := useFakeSink(t)
	f := newTraceFeed(t, "Alpha")
	c := &Feed{Title: "A", URL: f.url(), Pipe: []string{"#readability", "#default"}}
	seedFeed(t, db, c)

	runRecordedCycle(t)

	caps := sink.recs()
	if len(caps) != 1 {
		t.Fatalf("recordings = %d, want 1", len(caps))
	}
	rec := caps[0].rec
	if rec.Feed != c.id || rec.URL != f.url() || rec.Version != version || rec.At == 0 ||
		len(rec.Pipe) == 0 || rec.Pipe[0] != "#readability" {
		t.Errorf("recording header = %+v", rec)
	}
	if in := inputOf(rec, "http", "GET "+f.url()); in == nil || !strings.Contains(string(in.Body), "Excerpt of Alpha") {
		t.Errorf("no feed response among the inputs: %+v", rec.Inputs)
	}
	page := inputOf(rec, "http", "GET "+f.srv.URL+"/page/0")
	if page == nil || !strings.Contains(string(page.Body), "second paragraph") || page.Meta["type"] == nil {
		t.Fatalf("no page exchange among the inputs: %+v", rec.Inputs)
	}
	if len(rec.Items) != 1 {
		t.Fatalf("items = %d, want 1", len(rec.Items))
	}
	it := rec.Items[0]
	if it.GUID == 0 || it.Title != "Alpha" || it.Link != f.srv.URL+"/page/0" || len(it.Item) == 0 || it.Dropped != "" {
		t.Errorf("item = %+v", it)
	}
	if len(it.Hash) != 64 {
		t.Errorf("hash = %q, want a hex sha256", it.Hash)
	}
	stored := articlesByFeed(t)[c.id][it.Link]
	if it.Article == nil || stored.Content == "" {
		t.Fatalf("item article = %v, stored = %+v; want the stored article's id", it.Article, stored)
	}
	if got := sink.stored[0]; len(got) != 1 || got[0].guid != it.GUID || got[0].id != *it.Article {
		t.Errorf("stored = %+v, article = %d", got, *it.Article)
	}
	if content, link, ok := caps[0].content(it.GUID); !ok || link != it.Link || !strings.Contains(content, "second paragraph") {
		t.Errorf("in-memory content = %q, %q, %v", content, link, ok)
	}
	if it.Why != "" || it.Until != 0 || it.Coverage != nil || it.Report != nil {
		t.Errorf("Task 6's fields set: %+v", it)
	}
	dumpForReport(t, rec)
}

// dumpForReport prints the recording as JSON with bodies cut, under -v.
func dumpForReport(t *testing.T, rec trace.Recording) {
	t.Helper()
	cut := rec
	cut.Inputs = nil
	for _, in := range rec.Inputs {
		if len(in.Body) > 80 {
			in.Body = append(in.Body[:80:80], "…"...)
		}
		cut.Inputs = append(cut.Inputs, in)
	}
	b, _ := jsonx.MarshalIndent(cut, "", "  ")
	t.Logf("recording:\n%s", b)
}

func TestCaptureNothingWithoutNewItems(t *testing.T) {
	db, _ := setupTestDB(t)
	allowLoopback(t)
	sink := useFakeSink(t)
	f := newTraceFeed(t, "Alpha")
	seedFeed(t, db, &Feed{Title: "A", URL: f.url(), Pipe: []string{"#default"}})

	runRecordedCycle(t)
	if n := len(sink.recs()); n != 1 {
		t.Fatalf("first cycle recordings = %d, want 1", n)
	}
	runRecordedCycle(t)
	if n := len(sink.recs()); n != 1 {
		t.Errorf("recordings after a cycle with nothing new = %d, want still 1", n)
	}
}

// A fetch run with no sink, as a CLI fetch does, sets up no capture.
func TestCaptureNotWithoutASink(t *testing.T) {
	setupTestDB(t)
	allowLoopback(t)
	procTraces = nil
	f := newTraceFeed(t, "Alpha")
	probe := &Feed{Title: "P", URL: f.url(), Pipe: []string{"#default"}}
	run := &fetchRun{fetchedAt: 4_102_444_800, client: newFetchClient(1), record: true, recipes: map[string]Recipe{defaultRecipeName: {Ingest: "#feed"}}}
	probe.Fetch(ctx, run, make([]byte, 1<<20))
	if probe.trace != nil {
		t.Errorf("a process with no sink captured: %+v", probe.trace)
	}
}

// An on-demand cycle (drr_fetch, the reader's button) runs in serve but
// never records (spec 9.3).
func TestCaptureNotInOnDemandCycle(t *testing.T) {
	db, _ := setupTestDB(t)
	allowLoopback(t)
	sink := useFakeSink(t)
	f := newTraceFeed(t, "Alpha")
	seedFeed(t, db, &Feed{Title: "A", URL: f.url(), Pipe: []string{"#default"}})

	if err := runOnDemandCycle(ctx, nil, nil, nil); err != nil {
		t.Fatalf("on-demand cycle: %v", err)
	}

	if n := articleTotal(t); n != 1 {
		t.Fatalf("articles = %d, want the cycle to have fetched", n)
	}
	if n := len(sink.recs()); n != 0 {
		t.Errorf("recordings from an on-demand cycle = %d, want 0", n)
	}
}

func TestCaptureNotInPreview(t *testing.T) {
	setupTestDB(t)
	allowLoopback(t)
	useFakeSink(t)
	f := newTraceFeed(t, "Alpha")
	probe := &Feed{Title: "P", URL: f.url(), Pipe: []string{"#default"}}
	run := &fetchRun{fetchedAt: 4_102_444_800, client: newFetchClient(1), preview: true, record: true, recipes: map[string]Recipe{defaultRecipeName: {Ingest: "#feed"}}}
	probe.Fetch(ctx, run, make([]byte, 1<<20))
	if probe.trace != nil {
		t.Errorf("a preview captured: %+v", probe.trace)
	}
}

func TestCaptureDroppedItem(t *testing.T) {
	db, _ := setupTestDB(t)
	allowLoopback(t)
	sink := useFakeSink(t)
	f := newTraceFeed(t, "Keep", "Xdrop", "Shdrop")
	shell := `if grep -q Shdrop; then printf '{"drop":true}'; fi`
	c := &Feed{Title: "A", URL: f.url(), Pipe: []string{"#filter drop_title=/X/", shell, "#default"}}
	seedFeed(t, db, c)

	runRecordedCycle(t)

	caps := sink.recs()
	if len(caps) != 1 {
		t.Fatalf("recordings = %d, want 1", len(caps))
	}
	byTitle := map[string]trace.ItemRec{}
	for _, it := range caps[0].rec.Items {
		byTitle[it.Title] = it
	}
	if d := byTitle["Xdrop"]; d.Dropped != "filter" || d.Article != nil {
		t.Errorf("filter-dropped item = %+v, want dropped = filter and no article", d)
	}
	if d := byTitle["Shdrop"]; d.Dropped != shell || d.Article != nil {
		t.Errorf("shell-dropped item = %+v, want dropped = the shell token", d)
	}
	if k := byTitle["Keep"]; k.Dropped != "" || k.Article == nil {
		t.Errorf("kept item = %+v", k)
	}
}

// A step that changes the GUID fails the item, and the record is kept under
// the GUID the item had before the pipe.
func TestCaptureGUIDChangingStep(t *testing.T) {
	db, _ := setupTestDB(t)
	allowLoopback(t)
	sink := useFakeSink(t)
	f := newTraceFeed(t, "Alpha")
	seedFeed(t, db, &Feed{Title: "A", URL: f.url(), Pipe: []string{`sed 's/"guid":[0-9]*/"guid":7/'`}})

	runRecordedCycle(t)

	caps := sink.recs()
	if len(caps) != 1 || len(caps[0].rec.Items) != 1 {
		t.Fatalf("recordings = %d", len(caps))
	}
	it := caps[0].rec.Items[0]
	if !strings.Contains(it.Dropped, "changed GUID") || it.GUID == 7 {
		t.Errorf("item = %+v, want the GUID error under the original GUID", it)
	}
}

// A page that 404s under #readability leaves the excerpt note on the item's
// record.
func TestCaptureRecordsNotes(t *testing.T) {
	db, _ := setupTestDB(t)
	allowLoopback(t)
	sink := useFakeSink(t)
	f := newTraceFeed(t, "Gone one")
	seedFeed(t, db, &Feed{Title: "A", URL: f.url(), Pipe: []string{"#readability", "#default"}})

	runRecordedCycle(t)

	caps := sink.recs()
	if len(caps) != 1 {
		t.Fatalf("recordings = %d, want 1", len(caps))
	}
	var found bool
	for _, n := range caps[0].rec.Items[0].Notes {
		found = found || n.Kind == mod.NoteExcerpt
	}
	if !found {
		t.Errorf("notes = %+v, want an excerpt note", caps[0].rec.Items[0].Notes)
	}
}

// A fetch whose items are all dropped is still recorded: the drop is what the
// recording is for.
func TestCaptureAllDropped(t *testing.T) {
	db, _ := setupTestDB(t)
	allowLoopback(t)
	sink := useFakeSink(t)
	f := newTraceFeed(t, "Xone")
	seedFeed(t, db, &Feed{Title: "A", URL: f.url(), Pipe: []string{"#filter drop_title=/X/", "#default"}})

	runRecordedCycle(t)

	if caps := sink.recs(); len(caps) != 1 || caps[0].rec.Items[0].Dropped != "filter" {
		t.Errorf("recordings = %d", len(caps))
	}
}

func TestCaptureShellErrorItem(t *testing.T) {
	db, _ := setupTestDB(t)
	allowLoopback(t)
	sink := useFakeSink(t)
	f := newTraceFeed(t, "Alpha")
	seedFeed(t, db, &Feed{Title: "A", URL: f.url(), Pipe: []string{"echo oops-$((1+1)) >&2; exit 3"}})

	runRecordedCycle(t)

	caps := sink.recs()
	if len(caps) != 1 {
		t.Fatalf("recordings = %d, want 1", len(caps))
	}
	it := caps[0].rec.Items[0]
	if !strings.HasPrefix(it.Dropped, "error: ") || it.Article != nil {
		t.Errorf("item = %+v, want an error drop and no article", it)
	}
	if strings.Contains(it.Dropped, "oops-2") {
		t.Errorf("the drop holds the step's stderr: %q", it.Dropped)
	}
}

func TestCaptureNothingFromAFailedFetch(t *testing.T) {
	db, _ := setupTestDB(t)
	allowLoopback(t)
	sink := useFakeSink(t)
	f := newTraceFeed(t, "Alpha")
	f.fail = true
	seedFeed(t, db, &Feed{Title: "A", URL: f.url(), Pipe: []string{"#default"}})

	runRecordedCycle(t)

	if n := len(sink.recs()); n != 0 {
		t.Errorf("recordings after a 500 = %d, want 0", n)
	}
}

func TestCaptureNothingFromADiscardedCommit(t *testing.T) {
	db, _ := setupTestDB(t)
	allowLoopback(t)
	sink := useFakeSink(t)
	f := newTraceFeed(t, "Alpha")
	c := &Feed{Title: "A", URL: f.url(), Pipe: []string{"#default"}}
	seedFeed(t, db, c)
	// The feed is removed while its request is being answered.
	f.onGet = func() {
		f.mu.Lock()
		f.onGet = nil
		f.mu.Unlock()
		if err := db.RemoveFeed(ctx, c.id); err != nil {
			t.Errorf("remove feed: %v", err)
		}
	}

	runRecordedCycle(t)

	if n := len(sink.recs()); n != 0 {
		t.Errorf("recordings after a discarded record = %d, want 0", n)
	}
}

// Two feeds fetched concurrently each get a capture of their own.
func TestCaptureConcurrentFeeds(t *testing.T) {
	db, _ := setupTestDB(t)
	allowLoopback(t)
	globals.Workers = max(globals.Workers, 4)
	sink := useFakeSink(t)
	fa := newTraceFeed(t, "Alpha1", "Alpha2")
	fb := newTraceFeed(t, "Beta1", "Beta2")
	a := &Feed{Title: "A", URL: fa.url(), Pipe: []string{"#readability", "#default"}}
	b := &Feed{Title: "B", URL: fb.url(), Pipe: []string{"#readability", "#default"}}
	seedFeed(t, db, a)
	seedFeed(t, db, b)

	runRecordedCycle(t)

	caps := sink.recs()
	if len(caps) != 2 {
		t.Fatalf("recordings = %d, want 2", len(caps))
	}
	for _, cp := range caps {
		want, other := fa, fb
		if cp.rec.Feed == b.id {
			want, other = fb, fa
		}
		if cp.rec.URL != want.url() || len(cp.rec.Items) != 2 {
			t.Errorf("recording of feed %d = %+v", cp.rec.Feed, cp.rec)
		}
		for _, in := range cp.rec.Inputs {
			if strings.Contains(in.Key, other.srv.URL) {
				t.Errorf("feed %d's recording holds the other feed's exchange %q", cp.rec.Feed, in.Key)
			}
		}
		if n := countKind(cp.rec, "http"); n != 3 {
			t.Errorf("feed %d: http inputs = %d, want the feed and two pages", cp.rec.Feed, n)
		}
	}
}

// recordingText is everything a recording holds as text, bodies decoded:
// the JSON dump (where a body is base64) and each body and raw item as is.
func recordingText(t *testing.T, rec trace.Recording) string {
	t.Helper()
	dump, err := jsonx.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	b.Write(dump)
	for _, in := range rec.Inputs {
		b.Write(in.Body)
	}
	for _, it := range rec.Items {
		b.Write(it.Item)
		b.Write(it.Report)
	}
	return b.String()
}

func countKind(rec trace.Recording, kind string) (n int) {
	for _, in := range rec.Inputs {
		if in.Kind == kind {
			n++
		}
	}
	return n
}

// Shell, ingest and selfhost inputs keep the formats Task 7 reads.
func TestCaptureRecorderInputFormats(t *testing.T) {
	cp := &fetchCapture{rec: trace.Recording{Ingest: "my-ingest"}, items: map[uint32]*capturedItem{}}
	var h [32]byte
	h[0] = 0xab
	cp.Shell("cat", h, []byte("out"))
	cp.IngestStdout([]byte("{}"))
	cp.Selfhost("https://example.com/a.png", "#k1", "")
	cp.Selfhost("https://example.com/b.png", "", "too-large")
	in := cp.rec.Inputs
	if len(in) != 4 {
		t.Fatalf("inputs = %+v", in)
	}
	if in[0].Kind != "shell" || in[0].Key != "cat ab"+strings.Repeat("00", 31) || string(in[0].Body) != "out" || in[0].Meta != nil {
		t.Errorf("shell = %+v", in[0])
	}
	if in[1].Kind != "ingest" || in[1].Key != "my-ingest" || string(in[1].Body) != "{}" {
		t.Errorf("ingest = %+v", in[1])
	}
	if in[2].Kind != "selfhost" || in[2].Key != "https://example.com/a.png" || in[2].Meta["marker"] != "#k1" || in[2].Body != nil {
		t.Errorf("selfhost hit = %+v", in[2])
	}
	if in[3].Meta["miss"] != "too-large" || in[3].Meta["marker"] != nil {
		t.Errorf("selfhost miss = %+v", in[3])
	}
}

// Never recorded: a shell step's stderr, a secret in its environment, the AI
// key, a request header, a password in the feed's URL.
func TestRecordingHoldsNoSecret(t *testing.T) {
	db, _ := setupTestDB(t)
	allowLoopback(t)
	mod.SetSecrets(map[string]map[string]string{"tg": {"SECRET_X": "s3cret"}})
	t.Cleanup(func() { mod.SetSecrets(nil) })
	putTransform(t, "deals", aiTestSpec)
	api := newFakeMessages(t, func(w http.ResponseWriter, r *http.Request) {
		replyMessage("end_turn", `{"keep":false,"offers":[{"product":"Lamp LED","price":"10,83€","link":null}]}`)(w, r)
	})
	useAIKey(t, api.srv.URL)
	sink := useFakeSink(t)
	f := newTraceFeed(t, "Lamp LED por 10,83€")
	userURL := strings.Replace(f.url(), "http://", "http://u:pw-s3cret@", 1)
	c := &Feed{Title: "A", URL: userURL, Secrets: []string{"tg"},
		Pipe: []string{"#ai name=deals", `echo "$SECRET_X" >&2; cat`, "#default"}}
	seedFeed(t, db, c)

	runRecordedCycle(t)

	f.mu.Lock()
	sent := f.authSeen
	f.mu.Unlock()
	if !sent {
		t.Fatal("the server never saw an Authorization header: the control does not hold")
	}
	caps := sink.recs()
	if len(caps) != 1 {
		t.Fatalf("recordings = %d, want 1", len(caps))
	}
	rec := caps[0].rec
	if countKind(rec, "shell") != 1 || countKind(rec, "ai") != 1 {
		t.Fatalf("inputs = %+v, want one shell and one ai input", rec.Inputs)
	}
	if ai := inputOf(rec, "ai", ""); ai.Meta["outcome"] != "rewritten" || !strings.Contains(string(ai.Body), "Lamp LED") {
		t.Errorf("ai input = %+v, want a rewritten answer", ai)
	}
	text := recordingText(t, rec)
	basic := base64.StdEncoding.EncodeToString([]byte("u:pw-s3cret"))
	for _, secret := range []string{"s3cret", testAPIKey, "Authorization", "authorization", basic, "Basic "} {
		if strings.Contains(text, secret) {
			t.Errorf("the recording holds %q", secret)
		}
	}
	if !strings.Contains(rec.URL, "u:xxxxx@") {
		t.Errorf("recording URL = %q, want the password hidden", rec.URL)
	}
	// An http input's meta names response facts only.
	for _, in := range rec.Inputs {
		if in.Kind != "http" {
			continue
		}
		for k := range in.Meta {
			switch k {
			case "status", "type", "location", "cut", "error", "class", "bodyerror", "bodyclass":
			default:
				t.Errorf("http meta %q of %s", k, in.Key)
			}
		}
	}
}

// The positive control of the test above: the scope grant does reach the
// step, so a secret the step prints to STDOUT is in the recording (a shell
// step's stdout is an input), where its stderr is not.
func TestRecordingHoldsWhatAStepPrintsToStdout(t *testing.T) {
	db, _ := setupTestDB(t)
	allowLoopback(t)
	mod.SetSecrets(map[string]map[string]string{"tg": {"SECRET_X": "s3cret"}})
	t.Cleanup(func() { mod.SetSecrets(nil) })
	sink := useFakeSink(t)
	f := newTraceFeed(t, "Alpha")
	seedFeed(t, db, &Feed{Title: "A", URL: f.url(), Secrets: []string{"tg"},
		Pipe: []string{`printf '{"content":"%s"}' "$SECRET_X"`, "#default"}})

	runRecordedCycle(t)

	caps := sink.recs()
	if len(caps) != 1 {
		t.Fatalf("recordings = %d, want 1", len(caps))
	}
	if !strings.Contains(recordingText(t, caps[0].rec), "s3cret") {
		t.Error("the step's stdout, which held the secret, is not in the recording: the grant never reached the step")
	}
}

// aiInputHash is the bytes summaryKeyOf has always hashed: the title's length
// as 8 big-endian bytes, the title, the content.
func TestAIInputHashIsTheSummaryKeys(t *testing.T) {
	want := sha256.Sum256([]byte("\x00\x00\x00\x00\x00\x00\x00\x02abc"))
	if got := aiInputHash("ab", "c"); got != want {
		t.Errorf("aiInputHash(ab, c) = %x, want %x", got, want)
	}
	if aiInputHash("ab", "c") == aiInputHash("a", "bc") {
		t.Error("title and content split another way hash alike")
	}
	tr, err := aitx.Parse("deals", []byte(aiTestSpec))
	if err != nil {
		t.Fatal(err)
	}
	it := &Item{Feed: &Feed{}, Title: "ab", Content: "c"}
	if got := summaryKeyOf(it, tr).input; got != want {
		t.Errorf("summaryKeyOf input = %x, want aiInputHash's %x", got, want)
	}
}

// D177: what #strip removed from the item travels to its record.
func TestCaptureRecordsStripped(t *testing.T) {
	cp := &fetchCapture{items: map[uint32]*capturedItem{}}
	i := &mod.RawItem{GUID: 1, Title: "t", Content: "c", Stripped: []string{"<p>cut</p>"}}
	ci := cp.before(i)
	cp.after(ci, i, "", nil)
	i.Stripped[0] = "changed"
	if got := cp.rec.Items[0].Stripped; len(got) != 1 || got[0] != "<p>cut</p>" {
		t.Fatalf("stripped = %q", got)
	}
}

// D176 (final Minor 9): what #strip removed (up to StripKeepMax ×
// StripKeepBytes, 32 KB an item) is held in memory with the capture, so the
// writer's queue budget counts it.
func TestHeldBytesCountsStripped(t *testing.T) {
	held := func(stripped []string) int64 {
		cp := &fetchCapture{items: map[uint32]*capturedItem{}}
		i := &mod.RawItem{GUID: 1, Title: "t", Content: "c", Stripped: stripped}
		cp.after(cp.before(i), i, "", nil)
		return cp.heldBytes()
	}
	if d := held([]string{strings.Repeat("a", 3000), strings.Repeat("b", 1000)}) - held(nil); d != 4000 {
		t.Fatalf("Stripped adds %d held bytes, want 4000", d)
	}
}

// D176 (recorder M2): the recording transport is one net/http does
// not know, for which a client's Timeout takes another path. A feed request
// that times out, awaiting headers or reading the body, fails with the same
// text recorded or not, so one outage stores one FetchError, and the
// recording classes it a timeout as a replay must.
func TestRecordedFeedErrorTextUnchanged(t *testing.T) {
	allowLoopback(t)
	stop := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/body" { // the headers and the start of the body, then nothing
			w.Header().Set("Content-Type", "application/rss+xml")
			_, _ = io.WriteString(w, `<?xml version="1.0"?><rss version="2.0"><channel><title>T</title>`)
			w.(http.Flusher).Flush()
		}
		select {
		case <-r.Context().Done():
		case <-stop:
		}
	}))
	defer srv.Close()
	defer close(stop)
	// The fetch fan-out's client (newFetchClient), with a shorter Timeout.
	client := &http.Client{Timeout: 200 * time.Millisecond, Transport: mod.SafeTransport()}
	fetch := func(c *http.Client, path string) string {
		t.Helper()
		buf := make([]byte, 1<<16)
		_, err := ingest.Fetch(ctx, ingest.Builtin, c, buf, ingest.Request{URL: srv.URL + path, MaxSize: len(buf) - 1})
		if err == nil {
			t.Fatalf("%s: the fetch did not time out", path)
		}
		return err.Error()
	}
	for _, c := range []struct{ path, says, class string }{
		{"/headers", "Client.Timeout exceeded while awaiting headers", "class"},
		{"/body", "while reading body", "bodyclass"},
	} {
		plain := fetch(client, c.path)
		if !strings.Contains(plain, c.says) {
			t.Fatalf("%s: %q is not the client's timeout", c.path, plain)
		}
		cp := &fetchCapture{items: map[uint32]*capturedItem{}}
		if recorded := fetch(tracedClient(client, cp), c.path); recorded != plain {
			t.Errorf("%s: recorded %q, unrecorded %q", c.path, recorded, plain)
		}
		in := inputOf(cp.rec, "http", "GET "+srv.URL+c.path)
		if in == nil || in.Meta[c.class] != "timeout" {
			t.Errorf("%s: recorded exchange = %+v, want %s timeout", c.path, in, c.class)
		}
	}
}
