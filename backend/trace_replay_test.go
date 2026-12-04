package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"drr/aitx"
	"drr/internal/jsonx"
	"drr/mod"
	"drr/trace"
)

// D176: replay. Every recording here is made the real way, by a
// scheduled cycle of the serve loop with a fake sink (trace_capture_test.go),
// and every httptest server is closed before the replay, so a replay that
// reached for the network would fail and show it. The fixture's items are in
// the seen pool once recorded: a replay picks them by GUID all the same.

type replayPost struct{ title, path, desc string }

// The fixture feed's posts: an offer whose page the #ai transform rewrites, a
// post whose page it keeps, and a post whose page is gone, so #readability
// keeps its excerpt, which carries a boilerplate block.
var replayPosts = []replayPost{
	{"Lamp LED por 10,83€", "/page/lamp", "<p>A lamp offer.</p>"},
	{"Notes on lighting", "/page/notes", "<p>Some notes on lighting.</p>"},
	{"Gone post", "/gone/2", goneExcerpt},
}

const goneExcerpt = `<p>The gone post keeps the excerpt the feed carried, since its page answers with a not found status every time it is asked for the article in full.</p>` +
	`<p><img src="/img/gone.png" alt="A photo"></p>` +
	`<p>The second paragraph of the excerpt adds a few more words so the strip guard has text enough to judge a removal fairly.</p>` +
	`<div class="note-b">Note B: this block is boilerplate the candidate strips.</div>`

const (
	lampPage = `<html><head><title>Lamp</title></head><body><nav><a href="/">Home</a></nav><article><h1>Lamp LED por 10,83€</h1>` +
		`<p>The Lamp LED is down to 10,83€ at the shop this week, a bright and simple lamp for any desk at home.</p>` +
		`<p><img src="/img/lamp.png" alt="The lamp"></p>` +
		`<p>It ships in two days and comes with a two year warranty from its maker, who has sold it for years.</p></article></body></html>`
	notesPage = `<html><head><title>Notes</title></head><body><nav><a href="/">Home</a></nav><article><h1>Notes on lighting</h1>` +
		`<p>Lighting a room well takes more than one light: a ceiling light, a reading light and some warm light near the sofa.</p>` +
		`<p><img src="/img/notes.png" alt="A room"></p>` +
		`<p>Warm bulbs at night and daylight bulbs at the desk make the difference most people notice first.</p></article></body></html>`
)

// hashPipe is the brief's pipe: a page fetch, media, an AI call and a shell
// step, each an outside input the replay answers from the recording.
var hashPipe = []string{"#readability", "#selfhost", "#ai name=deals", "cat", "#default"}

// replayAIAnswer gives each of the three outcomes a recording holds: the lamp
// offer is rewritten into a card, the gone post's answer lacks a declared
// member (failed, bad-answer) and every other post is kept.
func replayAIAnswer(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	switch s := string(body); {
	case strings.Contains(s, "Lamp LED"):
		replyMessage("end_turn", `{"keep":false,"offers":[{"product":"Lamp LED","price":"10,83€","link":null}]}`)(w, r)
	case strings.Contains(s, "gone post"):
		replyMessage("end_turn", `{"keep":true}`)(w, r)
	default:
		replyMessage("end_turn", `{"keep":true,"offers":[]}`)(w, r)
	}
}

type replayFixture struct {
	db    *testDB
	srv   *httptest.Server
	hits  atomic.Int64
	items []replayPost
	api   *fakeMessages
	feed  *Feed
	sink  *fakeSink
	cap   *fetchCapture
	rec   trace.Recording
}

func (f *replayFixture) serve(w http.ResponseWriter, r *http.Request) {
	f.hits.Add(1)
	switch p := r.URL.Path; {
	case p == "/feed":
		var b strings.Builder
		b.WriteString(`<?xml version="1.0"?><rss version="2.0"><channel><title>Replay</title>`)
		for n, it := range f.items {
			fmt.Fprintf(&b, `<item><title>%s</title><link>%s%s</link><guid>replay-%d</guid><pubDate>Tue, 21 Oct 2025 1%d:00:00 GMT</pubDate><description><![CDATA[%s]]></description></item>`,
				it.title, f.srv.URL, it.path, n, n, it.desc)
		}
		b.WriteString(`</channel></rss>`)
		w.Header().Set("Content-Type", "application/rss+xml")
		io.WriteString(w, b.String())
	case strings.HasPrefix(p, "/page/lamp"): // /page/lamp2 too
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		io.WriteString(w, lampPage)
	case p == "/page/notes":
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		io.WriteString(w, notesPage)
	case strings.HasPrefix(p, "/img/"):
		w.Header().Set("Content-Type", "image/png")
		io.WriteString(w, pngBytes)
	case strings.HasPrefix(p, "/slow/"):
		<-r.Context().Done() // until the client gives up
	default:
		http.NotFound(w, r)
	}
}

// recordReplay records one scheduled cycle of a feed serving items under
// pipe, with the fake Claude API and the deals transform when ai is set.
func recordReplay(t *testing.T, pipe []string, items []replayPost, ai bool) *replayFixture {
	t.Helper()
	return recordReplayWith(t, pipe, items, ai, replayAIAnswer, nil)
}

// recordReplayWith is recordReplay with the fake API's handler and a change
// to the feed before it is seeded.
func recordReplayWith(t *testing.T, pipe []string, items []replayPost, ai bool, answer http.HandlerFunc, edit func(*Feed)) *replayFixture {
	t.Helper()
	db, _ := setupTestDB(t)
	allowLoopback(t)
	f := &replayFixture{db: db, items: items, sink: useFakeSink(t)}
	if ai {
		putTransform(t, "deals", aiTestSpec)
		f.api = newFakeMessages(t, answer)
		useAIKey(t, f.api.srv.URL)
	}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	f.feed = &Feed{Title: "Replay", URL: f.srv.URL + "/feed", Pipe: pipe}
	if edit != nil {
		edit(f.feed)
	}
	seedFeed(t, db, f.feed)

	runRecordedCycle(t)

	caps := f.sink.recs()
	if len(caps) != 1 {
		t.Fatalf("recordings = %d, want 1", len(caps))
	}
	f.cap, f.rec = caps[0], caps[0].rec
	if len(f.rec.Items) != len(items) {
		t.Fatalf("recorded items = %d, want %d", len(f.rec.Items), len(items))
	}
	return f
}

func (f *replayFixture) closeServers() {
	f.srv.Close()
	if f.api != nil {
		f.api.srv.Close()
	}
}

// recItem is the recorded item of guid.
func recItem(t *testing.T, rec *trace.Recording, guid uint32) trace.ItemRec {
	t.Helper()
	for _, it := range rec.Items {
		if it.GUID == guid {
			return it
		}
	}
	t.Fatalf("no recorded item %d", guid)
	return trace.ItemRec{}
}

// byTitle indexes results by their recorded item's title.
func byTitle(t *testing.T, rec *trace.Recording, res []replayResult) map[string]replayResult {
	t.Helper()
	out := map[string]replayResult{}
	for _, r := range res {
		out[recItem(t, rec, r.GUID).Title] = r
	}
	return out
}

// replayWith replays rec as the CLI and MCP callers do: the store's recipes and
// transforms read first, in a read session that closes before the replay.
func replayWith(rec *trace.Recording, cand replayCandidate, ai string, guids []uint32) ([]replayResult, error) {
	var recipes map[string]Recipe
	var transforms map[string]*aitx.Transform
	if err := withDBCtx(ctx, false, func(ctx context.Context, db *DB) error {
		var err error
		if recipes, err = db.Recipes(ctx); err != nil {
			return err
		}
		transforms, err = loadTransforms(ctx, db)
		return err
	}); err != nil {
		return nil, err
	}
	return replayFetch(ctx, rec, 7, cand, recipes, transforms, ai, guids)
}

func replayRec(t *testing.T, rec *trace.Recording, cand replayCandidate, ai string, guids ...uint32) []replayResult {
	t.Helper()
	res, err := replayWith(rec, cand, ai, guids)
	if err != nil {
		t.Fatalf("replay: %v", err)
	}
	return res
}

// openTraces is a traces.db of its own for the test.
func openTraces(t *testing.T) *trace.Store {
	t.Helper()
	st, err := trace.Open(ctx, t.TempDir(), true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

// throughTracesDB is rec as traces.db gives it back: written, then read.
func throughTracesDB(t *testing.T, rec *trace.Recording) *trace.Recording {
	t.Helper()
	st := openTraces(t)
	id, err := st.Write(ctx, rec)
	if err != nil {
		t.Fatal(err)
	}
	got, err := st.Get(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func storedDiff(t *testing.T, r *replayResult) string {
	t.Helper()
	var diff string
	if err := withDBCtx(ctx, false, func(ctx context.Context, db *DB) error {
		var err error
		diff, err = replayStored(ctx, db, r)
		return err
	}); err != nil {
		t.Fatalf("replayStored: %v", err)
	}
	return diff
}

func dirNames(t *testing.T, dir string) []string {
	t.Helper()
	var names []string
	err := filepath.WalkDir(dir, func(p string, _ os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		names = append(names, p)
		return nil
	})
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return names
}

// Review Focus 1: on the same binary, the recorded pipe over the recorded
// inputs reproduces every item's post-pipe hash, its notes and its drop, with
// every server closed; and the recording as traces.db gives it back replays
// the same.
func TestReplayReproducesTheRecordedHash(t *testing.T) {
	f := recordReplay(t, hashPipe, replayPosts, true)
	rec := f.rec
	for kind, want := range map[string]int{"selfhost": 3, "ai": 3, "shell": 3} {
		if n := countKind(rec, kind); n != want {
			t.Fatalf("recorded %s inputs = %d, want %d: %+v", kind, n, want, rec.Inputs)
		}
	}
	f.closeServers()
	articles, captures := articleTotal(t), len(f.sink.recs())
	cache := dirNames(t, globals.CacheDir)

	for name, r := range map[string]*trace.Recording{"in memory": &rec, "from traces.db": throughTracesDB(t, &rec)} {
		res := replayRec(t, r, replayCandidate{}, "")
		if len(res) != len(replayPosts) {
			t.Fatalf("%s: results = %d, want %d", name, len(res), len(replayPosts))
		}
		for _, x := range res {
			want := recItem(t, r, x.GUID)
			if x.Err != "" || len(x.Unrecorded) > 0 {
				t.Errorf("%s: %q: err %q, unrecorded %v", name, want.Title, x.Err, x.Unrecorded)
			}
			if x.Same == nil || !*x.Same || x.Hash != want.Hash || x.Dropped != want.Dropped {
				t.Errorf("%s: %q: same %v, hash %s dropped %q; recorded %s %q", name, want.Title, x.Same, x.Hash, x.Dropped, want.Hash, want.Dropped)
			}
			if !slices.Equal(x.Notes, want.Notes) {
				t.Errorf("%s: %q: notes %+v, recorded %+v", name, want.Title, x.Notes, want.Notes)
			}
			if x.FetchID != 7 || x.Article == nil || want.Article == nil || *x.Article != *want.Article {
				t.Errorf("%s: %q: fetch %d article %v, recorded %v", name, want.Title, x.FetchID, x.Article, want.Article)
			}
		}
		// What each item went through (#minify leaves attributes unquoted):
		// a rewritten card, a kept page with its media self-hosted, and the
		// feed's excerpt after a 404 and a failed AI answer.
		got := byTitle(t, r, res)
		if lamp := got["Lamp LED por 10,83€"]; !strings.Contains(lamp.Content, `data-drr=card`) || strings.Contains(lamp.Content, "warranty") {
			t.Errorf("%s: the lamp is not the recorded card: %q", name, lamp.Content)
		}
		if notes := got["Notes on lighting"]; !strings.Contains(notes.Content, `src=#`) || !strings.Contains(notes.Content, "daylight bulbs") ||
			len(notes.Notes) != 0 {
			t.Errorf("%s: the notes post lacks its page or its self-hosted image, or has notes: %+v", name, notes)
		} else if notes.Coverage == nil || notes.Coverage.Share < 0.9 {
			t.Errorf("%s: the notes post's coverage against its recorded page = %+v, want it whole", name, notes.Coverage)
		}
		gone := got["Gone post"]
		if !slices.Equal(gone.Notes, []mod.Note{{Step: "#readability", Kind: mod.NoteExcerpt, Reason: "HTTP 404"}, {Step: mod.AIStep, Kind: mod.NoteAIFailed, Reason: "bad-answer"}}) ||
			!strings.Contains(gone.Content, "Note B") || !strings.Contains(gone.Content, `src=#`) || gone.Coverage != nil {
			t.Errorf("%s: the gone post = %+v", name, gone)
		}
	}
	// A replay writes nothing: no article, no recording, no cache file.
	if n := articleTotal(t); n != articles {
		t.Errorf("articles = %d after the replays, want %d", n, articles)
	}
	if n := len(f.sink.recs()); n != captures {
		t.Errorf("recordings = %d after the replays, want %d", n, captures)
	}
	if after := dirNames(t, globals.CacheDir); !slices.Equal(after, cache) {
		t.Errorf("cache dir changed: %v → %v", cache, after)
	}
}

func TestReplayCandidatePipe(t *testing.T) {
	f := recordReplay(t, hashPipe, replayPosts, true)
	f.closeServers()
	// Before #default's #sanitize, which drops the class #strip selects by.
	cand := replayCandidate{Set: true, Pipe: []string{"#readability", "#selfhost", "#ai name=deals", "cat", "#strip select=div.note-b", "#default"}}

	res := replayRec(t, &f.rec, cand, "")

	got := byTitle(t, &f.rec, res)
	for title, x := range got {
		if x.Err != "" || x.Same != nil {
			t.Errorf("%q: err %q, same %v; want no error and no comparison for a candidate", title, x.Err, x.Same)
		}
	}
	gone := got["Gone post"]
	if strings.Contains(gone.Content, "Note B") || !strings.Contains(gone.Content, "strip guard") {
		t.Errorf("gone post content = %q, want it without the note block", gone.Content)
	}
	if gone.Hash == recItem(t, &f.rec, gone.GUID).Hash {
		t.Error("the stripped post hashes as recorded")
	}
	// #readability had already dropped the class on the pages: the strip
	// matches nothing there, and the AI and shell inputs stay recorded.
	for _, title := range []string{"Lamp LED por 10,83€", "Notes on lighting"} {
		if x := got[title]; x.Hash != recItem(t, &f.rec, x.GUID).Hash {
			t.Errorf("%q changed under a strip that matches nothing", title)
		}
	}
	diff := storedDiff(t, &gone)
	added := slices.ContainsFunc(strings.Split(diff, "\n"), func(l string) bool {
		return strings.HasPrefix(l, "+") && !strings.HasPrefix(l, "+++ ")
	})
	if !strings.Contains(diff, "\n-Note B: this block is boilerplate the candidate strips.\n") || added {
		t.Errorf("diff against the stored article =\n%s", diff)
	}
	if d := storedDiff(t, new(got["Notes on lighting"])); d != "" {
		t.Errorf("an unchanged post differs from its stored article:\n%s", d)
	}
	b, err := jsonx.MarshalIndent(gone, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("replayResult:\n%s\ndiff:\n%s", b, diff)
}

func TestReplayNotRecorded(t *testing.T) {
	f := recordReplay(t, []string{"#default"}, replayPosts[:2], false)
	f.closeServers()

	res := replayRec(t, &f.rec, replayCandidate{Set: true, Pipe: []string{"#readability", "#default"}}, "")

	if len(res) != 2 {
		t.Fatalf("results = %d, want 2", len(res))
	}
	for _, x := range res {
		link := recItem(t, &f.rec, x.GUID).Link
		if want := "not recorded: request " + link; x.Err != want {
			t.Errorf("err = %q, want %q", x.Err, want)
		}
		if x.Same != nil || x.Content != "" || x.Hash != "" {
			t.Errorf("an item the replay could not finish: %+v", x)
		}
	}
}

func TestReplayAIRecordedStops(t *testing.T) {
	f := recordReplay(t, hashPipe, replayPosts, true)
	f.srv.Close() // the feed's server only: the live replay calls the API
	calls := len(f.api.requests())
	// The strip before #ai changes only the gone post's input (the pages
	// lost the class to #readability).
	cand := replayCandidate{Set: true, Pipe: []string{"#readability", "#selfhost", "#strip select=div.note-b", "#ai name=deals", "#default"}}

	got := byTitle(t, &f.rec, replayRec(t, &f.rec, cand, "recorded"))
	if x := got["Gone post"]; x.Err != "not recorded: ai deals" || x.Same != nil {
		t.Errorf("gone post = %+v, want not recorded: ai deals", x)
	}
	for _, title := range []string{"Lamp LED por 10,83€", "Notes on lighting"} {
		if x := got[title]; x.Err != "" {
			t.Errorf("%q: %q, want its recorded answer", title, x.Err)
		}
	}
	if n := len(f.api.requests()); n != calls {
		t.Fatalf("API calls = %d after a recorded replay, want %d", n, calls)
	}

	got = byTitle(t, &f.rec, replayRec(t, &f.rec, cand, "live"))
	if n := len(f.api.requests()); n != calls+1 {
		t.Errorf("API calls = %d after a live replay, want %d (one: the gone post)", n, calls+1)
	}
	for title, x := range got {
		if x.Err != "" {
			t.Errorf("live: %q: %q", title, x.Err)
		}
	}
	if x := got["Gone post"]; strings.Contains(x.Content, "Note B") || x.Content == "" {
		t.Errorf("live gone post = %q", x.Content)
	}
}

// Review Focus 5: the feed is deleted while its recording lives. Listing and
// replay work from traces.db alone; the stored-article diff says the article
// is gone.
func TestReplayAfterFeedDeleted(t *testing.T) {
	f := recordReplay(t, []string{"#default"}, replayPosts[:2], false)
	f.closeServers()
	st := openTraces(t)
	id, err := st.Write(ctx, &f.rec)
	if err != nil {
		t.Fatal(err)
	}
	rec, err := st.Get(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	for _, x := range replayRec(t, rec, replayCandidate{}, "") {
		if d := storedDiff(t, &x); d != "" {
			t.Errorf("before the delete, %q differs from its stored article:\n%s", x.Title, d)
		}
	}

	if err := f.db.RemoveFeed(ctx, f.feed.id); err != nil {
		t.Fatal(err)
	}

	rows, err := st.List(ctx, trace.ListQuery{Feeds: []int{f.feed.id}})
	if err != nil || len(rows) != 2 || rows[0].FetchID != id {
		t.Fatalf("listing after the delete = %+v, %v", rows, err)
	}
	rec, err = st.Get(ctx, rows[0].FetchID)
	if err != nil {
		t.Fatal(err)
	}
	res := replayRec(t, rec, replayCandidate{}, "")
	if len(res) != 2 {
		t.Fatalf("results = %d, want 2", len(res))
	}
	for _, x := range res {
		if x.Err != "" || x.Same == nil || !*x.Same {
			t.Errorf("replay after the delete = %+v", x)
		}
		if d := storedDiff(t, &x); d != replayGone {
			t.Errorf("diff = %q, want %q", d, replayGone)
		}
	}
}

// A candidate that adds #selfhost meets media the recording has no outcome
// for: they stay remote and are reported, and the item is not an error.
func TestReplayUnrecordedSelfhostStaysRemote(t *testing.T) {
	f := recordReplay(t, []string{"#readability", "#default"}, replayPosts[:1], false)
	f.closeServers()
	img := f.srv.URL + "/img/lamp.png"

	res := replayRec(t, &f.rec, replayCandidate{Set: true, Pipe: []string{"#readability", "#selfhost", "#default"}}, "")

	x := res[0]
	if x.Err != "" || !slices.Equal(x.Unrecorded, []string{"selfhost " + img}) {
		t.Errorf("err %q, unrecorded %v; want no error and the image reported", x.Err, x.Unrecorded)
	}
	if !strings.Contains(x.Content, "src="+img) {
		t.Errorf("content = %q, want the image remote", x.Content)
	}
}

// A shell step the recording never ran ends the item, and no process runs:
// the step would create a file and fail.
func TestReplayUnrecordedShellStepRunsNothing(t *testing.T) {
	f := recordReplay(t, []string{"#default"}, replayPosts[:1], false)
	f.closeServers()
	ran := filepath.Join(t.TempDir(), "ran")
	token := "touch " + ran + "; exit 7"

	res := replayRec(t, &f.rec, replayCandidate{Set: true, Pipe: []string{token, "#default"}}, "")

	if want := "not recorded: shell step " + token; res[0].Err != want {
		t.Errorf("err = %q, want %q", res[0].Err, want)
	}
	if _, err := os.Stat(ran); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the step ran: %v", err)
	}
}

// Another binary's recording replays, but its hash is not compared.
func TestReplayOtherVersion(t *testing.T) {
	f := recordReplay(t, []string{"#default"}, replayPosts[:1], false)
	f.closeServers()
	rec := f.rec
	rec.Version = "other"

	x := replayRec(t, &rec, replayCandidate{}, "")[0]

	if x.Err != "" || x.Same != nil {
		t.Errorf("err %q, same %v; want no comparison", x.Err, x.Same)
	}
	if x.Hash != rec.Items[0].Hash {
		t.Errorf("hash %s, recorded %s", x.Hash, rec.Items[0].Hash)
	}
}

// A page request that timed out replays as a timeout: the same excerpt
// note, with the same reason.
func TestReplayTimeoutNote(t *testing.T) {
	items := []replayPost{{"Slow post", "/slow/0", "<p>The excerpt of the slow post.</p>"}}
	f := recordReplay(t, []string{"#readability timeout=200ms", "#default"}, items, false)
	want := f.rec.Items[0].Notes
	if excerptReason(want) != "timeout" {
		t.Fatalf("recorded notes = %+v, want an excerpt note for a timeout", want)
	}
	f.closeServers()

	x := replayRec(t, &f.rec, replayCandidate{}, "")[0]

	if !slices.Equal(x.Notes, want) || x.Err != "" || x.Same == nil || !*x.Same {
		t.Errorf("replay = %+v, want the notes %+v and the recorded hash", x, want)
	}
}

// Replay M1 (D176): an exchange is keyed by method and URL alone, so a
// candidate #readability that asks with another ua or timeout than the
// recorded one at the same position (its n-th #readability against the
// recording's n-th) is answered with the answer to the old request: each page
// it reads is reported unrecorded, "the page under other request settings:
// ‹url›", and nothing is compared. The same settings, at another index of the
// pipe, or a maxbody change (partialPageTransport's), are no such report.
func TestReplayRequestSettingsChanged(t *testing.T) {
	posts := []replayPost{
		{"Slow post", "/slow/1", "<p>The slow post keeps its excerpt.</p>"},
		{"Gone post", "/gone/2", "<p>The gone post keeps its excerpt.</p>"},
	}
	f := recordReplay(t, []string{"#readability timeout=200ms", "#default"}, posts, false)
	f.closeServers()
	for _, it := range f.rec.Items {
		if excerptReason(it.Notes) == "" {
			t.Fatalf("recorded %q notes %+v, want an excerpt note", it.Title, it.Notes)
		}
	}
	for _, x := range replayRec(t, &f.rec, replayCandidate{}, "") {
		if x.Err != "" || len(x.Unrecorded) != 0 || x.Same == nil || !*x.Same {
			t.Errorf("recorded pipe: %+v, want it replayed as it ran", x)
		}
	}

	for _, pipe := range [][]string{
		{`#readability timeout=60s ua="Mozilla/5.0 (X11)"`, "#default"},
		{"#readability timeout=60s", "#default"},
		{`#readability timeout=200ms ua="Mozilla/5.0 (X11)"`, "#default"},
		{"#unlazy", "#readability", "#default"},
	} {
		for _, x := range replayRec(t, &f.rec, replayCandidate{Set: true, Pipe: pipe}, "") {
			want := []string{"the page under other request settings: " + recItem(t, &f.rec, x.GUID).Link}
			if x.Err != "" || !slices.Equal(x.Unrecorded, want) || x.Same != nil {
				t.Errorf("%q: err %q, unrecorded %q, same %v; want %q", pipe, x.Err, x.Unrecorded, x.Same, want)
			}
		}
	}
	for _, pipe := range [][]string{
		{"#unlazy", "#readability timeout=200ms", "#default"},
		{"#readability maxbody=1MiB timeout=200ms", "#default"},
	} {
		for _, x := range replayRec(t, &f.rec, replayCandidate{Set: true, Pipe: pipe}, "") {
			if x.Err != "" || len(x.Unrecorded) != 0 {
				t.Errorf("%q: err %q, unrecorded %q; want the recorded settings, no report", pipe, x.Err, x.Unrecorded)
			}
		}
	}
}

// Every parameter #readability takes is classified (D176, replay M1):
// one that changes the request is compared (readabilityRequest), any other
// says why not. A parameter added to the step later fails here until it is
// placed.
func TestReplayComparesEveryReadabilityRequestSetting(t *testing.T) {
	params := map[string]struct {
		value    string // other than the step's default
		compared bool
	}{
		"timeout": {"60s", true},
		"ua":      {`"Mozilla/5.0 (X11)"`, true},
		// The exchange holds the body as the fetch read it: a smaller maxbody
		// reads less of it, as the fetch would, and a read past a recorded
		// cut is partialPages' report.
		"maxbody": {"1MiB", false},
		// It picks from the page; the request is the same.
		"selector": {"div.post", false},
		// It reads the item's content and asks for no page (D179).
		"source": {"content", false},
	}
	if got, want := slices.Sorted(slices.Values(mod.ReadabilityParams())), slices.Sorted(maps.Keys(params)); !slices.Equal(got, want) {
		t.Fatalf("#readability takes %q, the replay classifies %q: say whether the new parameter changes the request", got, want)
	}
	for name, p := range params {
		cand := []string{"#readability " + name + "=" + p.value, "#sanitize"}
		if _, err := mod.Compile(cand); err != nil {
			t.Fatalf("%q: %v", cand, err)
		}
		if got := readabilityAsksOtherwise(cand, []string{"#readability", "#sanitize"}); got != p.compared {
			t.Errorf("%s=%s: compared %t, want %t", name, p.value, got, p.compared)
		}
	}
}

// D179: a #readability with source=content asks for no page, so
// the comparison pairs the steps that do: the candidate's first fetching
// step is the recording's first, whatever reads the content before it.
func TestReplayComparesOnlyTheStepsThatFetch(t *testing.T) {
	recorded := []string{`#readability ua="Mozilla/5.0 (X11)"`, "#sanitize"}
	same := []string{"#readability source=content", `#readability ua="Mozilla/5.0 (X11)"`, "#sanitize"}
	if readabilityAsksOtherwise(same, recorded) {
		t.Errorf("%q against %q: compared the content step with the fetching one", same, recorded)
	}
	other := []string{"#readability source=content", "#readability", "#sanitize"}
	if !readabilityAsksOtherwise(other, recorded) {
		t.Errorf("%q against %q: the fetching step's other ua went unseen", other, recorded)
	}
}

// Replay M4 (D176): a replay of the recorded pipe under ai live calls
// the API for an input with no recorded answer, and an item whose answer came
// that way claims no Same: the live answer is not the recorded one, so a
// mismatch would be no bug. An item answered from the recording still
// compares.
func TestReplayLiveAnswerClaimsNoSame(t *testing.T) {
	f := recordReplay(t, hashPipe, replayPosts, true)
	f.srv.Close() // the feed's server only: a live replay calls the API
	calls := len(f.api.requests())

	for _, x := range replayRec(t, &f.rec, replayCandidate{}, replayAILive) {
		if x.Err != "" || x.Same == nil || !*x.Same {
			t.Errorf("every answer recorded: %+v, want the recorded hash", x)
		}
	}
	if n := len(f.api.requests()); n != calls {
		t.Fatalf("API calls = %d with every answer recorded, want %d", n, calls)
	}

	rec := f.rec
	rec.Inputs = slices.DeleteFunc(slices.Clone(rec.Inputs), func(in trace.Input) bool { return in.Kind == "ai" })
	res := replayRec(t, &rec, replayCandidate{}, replayAILive)
	if n := len(f.api.requests()); n != calls+len(replayPosts) {
		t.Fatalf("API calls = %d, want %d: one live answer per item", n, calls+len(replayPosts))
	}
	for _, x := range res {
		if x.Err != "" || x.Same != nil {
			t.Errorf("%q answered live: err %q, same %v; want no comparison", recItem(t, &rec, x.GUID).Title, x.Err, x.Same)
		}
	}
}

// Ruling 3: an ingest command's stdout answers only the command that was
// run; another command is not recorded, and every item ends so (replay I1).
func TestReplayIngestCommand(t *testing.T) {
	db, _ := setupTestDB(t)
	sink := useFakeSink(t)
	cmd := `echo '{"items":[{"guid":11,"title":"Ext","content":"<p>From a command.</p>","link":"https://example.com/ext"}]}'`
	seedFeed(t, db, &Feed{Title: "Ext", URL: "https://example.com/ext-feed", Ingest: cmd, Pipe: []string{"#default"}})
	runRecordedCycle(t)
	caps := sink.recs()
	if len(caps) != 1 || countKind(caps[0].rec, "ingest") != 1 {
		t.Fatalf("recordings = %d", len(caps))
	}
	rec := caps[0].rec

	res := replayRec(t, &rec, replayCandidate{}, "")
	if len(res) != 1 || res[0].Same == nil || !*res[0].Same || !strings.Contains(res[0].Content, "From a command.") {
		t.Errorf("replay = %+v", res)
	}

	other := `echo '{"items":[]}'`
	res, err := replayWith(&rec, replayCandidate{Set: true, Ingest: other}, "", nil)
	if err != nil || len(res) != 1 || res[0].Err != "not recorded: ingest "+other || res[0].Content != "" || res[0].Title != "Ext" {
		t.Errorf("another ingest command: %+v, %v; want the item not recorded", res, err)
	}
}

// A recording of a feed drr.db no longer holds keeps its recorded ingest
// under a candidate that names neither an ingest nor a recipe (D176):
// no update can apply to the feed, so resolving it over default's #feed would
// end every item of an old command feed not recorded. A candidate that names
// an ingest still runs it, and one that names a recipe runs the recipe's
// ingest, else default's, as for any feed: a recipe carrying the recorded
// command replays, any other is not recorded.
func TestReplayDeletedFeedKeepsTheRecordedIngest(t *testing.T) {
	db, _ := setupTestDB(t)
	sink := useFakeSink(t)
	cmd := `echo '{"items":[{"guid":11,"title":"Ext","content":"<p>From a command.</p>","link":"https://example.com/ext"}]}'`
	other := `echo '{"items":[]}'`
	if err := withDB(true, func(ctx context.Context, db *DB) error {
		for name, r := range map[string]Recipe{"same": {Ingest: cmd}, "other": {Ingest: other}, "plain": {Pipe: []string{"#sanitize"}}} {
			if err := db.PutRecipe(ctx, name, r); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	seedFeed(t, db, &Feed{Title: "Ext", URL: "https://example.com/ext-feed", Ingest: cmd, Pipe: []string{"#default"}})
	runRecordedCycle(t)
	caps := sink.recs()
	if len(caps) != 1 {
		t.Fatalf("recordings = %d", len(caps))
	}
	rec := caps[0].rec
	gone := map[int]replayFeed{} // the feed is no longer in drr.db
	replays := func(t *testing.T, name string, cand replayCandidate) {
		t.Helper()
		res := replayRec(t, &rec, cand.forFeed(gone, rec.Feed), "")
		if len(res) != 1 || res[0].Err != "" || !strings.Contains(res[0].Content, "From a command.") {
			t.Errorf("%s over a deleted feed: %+v, want the recorded command replayed", name, res)
		}
	}
	notRecorded := func(t *testing.T, name string, cand replayCandidate, ingest string) {
		t.Helper()
		res := replayRec(t, &rec, cand.forFeed(gone, rec.Feed), "")
		if len(res) != 1 || res[0].Err != "not recorded: ingest "+ingest {
			t.Errorf("%s over a deleted feed: %+v, want not recorded: ingest %s", name, res, ingest)
		}
	}

	replays(t, "a pipe", replayCandidate{Set: true, Pipe: []string{"#sanitize"}})
	notRecorded(t, "a named ingest", replayCandidate{Set: true, Ingest: "#feed"}, "#feed")
	replays(t, "a recipe carrying the recorded command", candidateOf(new("same"), nil, nil))
	notRecorded(t, "a recipe carrying another command", candidateOf(new("other"), nil, nil), other)
	notRecorded(t, "a recipe without an ingest", candidateOf(new("plain"), nil, nil), "#feed")
	notRecorded(t, `recipe ""`, candidateOf(new(""), nil, nil), "#feed")
}

// Ruling 8: a #digest ingest reads the store, and replays nothing.
func TestReplayRefusesStoreIngests(t *testing.T) {
	setupTestDB(t)
	for _, tc := range []struct {
		rec  trace.Recording
		cand replayCandidate
	}{
		{trace.Recording{Ingest: "#digest", URL: "digest:?lang=English"}, replayCandidate{}},
		{trace.Recording{Ingest: "#feed", URL: "https://example.com/feed"}, replayCandidate{Set: true, Ingest: "#digest"}},
	} {
		if _, err := replayWith(&tc.rec, tc.cand, "", nil); !errors.Is(err, errValidation) {
			t.Errorf("ingest %q, candidate %q: err = %v, want a refusal", tc.rec.Ingest, tc.cand.Ingest, err)
		}
	}
	rec := trace.Recording{Ingest: "#feed", URL: "https://example.com/feed"}
	if _, err := replayWith(&rec, replayCandidate{}, "maybe", nil); !errors.Is(err, errValidation) {
		t.Errorf("ai maybe: err = %v, want a refusal", err)
	}
}

// Rule 7: items are chosen by GUID; one the recording does not hold is
// reported, not skipped.
func TestReplaySelectsByGUID(t *testing.T) {
	f := recordReplay(t, []string{"#default"}, replayPosts[:2], false)
	f.closeServers()
	pick := f.rec.Items[1].GUID

	res := replayRec(t, &f.rec, replayCandidate{}, "", pick, 12345)

	if len(res) != 2 || res[0].GUID != pick || res[0].Err != "" || res[1].GUID != 12345 || res[1].Err == "" {
		t.Errorf("results = %+v, want the picked item and an error for the unknown one", res)
	}
}

// An item the pipe failed on replays to the same failure: the recorded shell
// stdout changes the GUID again, so the drop, the empty hash and Same agree,
// and the fetch stored no article to diff against.
func TestReplayPipeErrorItem(t *testing.T) {
	f := recordReplay(t, []string{`sed 's/"guid":[0-9]*/"guid":7/'`}, replayPosts[:1], false)
	f.closeServers()
	want := f.rec.Items[0]
	if !strings.Contains(want.Dropped, "changed GUID") {
		t.Fatalf("recorded item = %+v, want a GUID error", want)
	}

	x := replayRec(t, &f.rec, replayCandidate{}, "")[0]

	if x.Dropped != want.Dropped || x.Hash != "" || x.Content != "" || x.Same == nil || !*x.Same ||
		x.Err != strings.TrimPrefix(want.Dropped, "error: ") {
		t.Errorf("replay = %+v, want the recorded failure %q", x, want.Dropped)
	}
	if d := storedDiff(t, &x); d != replayNotStored {
		t.Errorf("diff = %q, want %q", d, replayNotStored)
	}
}

// With no page exchange, coverage is scored against the item's reference
// page, which the writer adds to a recording (the flight-recorder design §9.4).
func TestReplayCoverageFromReferencePage(t *testing.T) {
	teaser := []replayPost{{"Lamp teaser", "/page/lamp", "<p>The Lamp LED is down to 10,83€ at the shop this week, a bright and simple lamp for any desk at home.</p>"}}
	f := recordReplay(t, []string{"#default"}, teaser, false)
	f.closeServers()
	rec := f.rec
	it := rec.Items[0]
	rec.Inputs = append(slices.Clone(rec.Inputs), trace.Input{Kind: "reference", Key: "GET " + it.Link, GUID: it.GUID,
		Meta: map[string]any{"status": 200.0, "type": "text/html; charset=utf-8"}, Body: []byte(lampPage)})

	x := replayRec(t, &rec, replayCandidate{}, "")[0]

	// The feed's teaser is the page's first paragraph only.
	if x.Coverage == nil || x.Coverage.Share <= 0 || x.Coverage.Share >= 1 || len(x.Coverage.Missing) == 0 {
		t.Errorf("coverage = %+v, want the teaser scored against the reference page", x.Coverage)
	}
	if y := replayRec(t, &f.rec, replayCandidate{}, "")[0]; y.Coverage != nil {
		t.Errorf("coverage with no page = %+v, want none", y.Coverage)
	}
}

// A page a step cut is not scored (D176): the recorded fetch's
// #readability noted "truncated", so its exchange holds only what it read, or
// the replay's own #readability stops at a smaller maxbody.
func TestReplayCoverageSkipsAPageTheStepCut(t *testing.T) {
	f := recordReplay(t, []string{"#readability", "#default"}, replayPosts[1:2], false)
	f.closeServers()
	if x := replayRec(t, &f.rec, replayCandidate{}, "")[0]; x.Err != "" || x.Coverage == nil {
		t.Fatalf("recorded pipe: %+v, want the page scored", x)
	}

	rec := f.rec
	rec.Items = slices.Clone(rec.Items)
	rec.Items[0].Notes = []mod.Note{{Step: "#readability", Kind: mod.NoteTruncated, Reason: "page longer than maxbody"}}
	if x := replayRec(t, &rec, replayCandidate{}, "")[0]; x.Err != "" || x.Coverage != nil {
		t.Errorf("recording cut by its step: %+v, want no coverage", x)
	}

	cand := replayCandidate{Set: true, Pipe: []string{"#readability maxbody=200", "#default"}}
	x := replayRec(t, &f.rec, cand, "")[0]
	if !slices.ContainsFunc(x.Notes, func(n mod.Note) bool { return n.Kind == mod.NoteTruncated }) || x.Coverage != nil {
		t.Errorf("candidate cutting the page: notes %+v, coverage %+v; want truncated and no coverage", x.Notes, x.Coverage)
	}
}

// A page the recorded #readability read only in part (a truncated note: the
// exchange holds the maxbody+1 bytes it read) cannot show what a larger
// maxbody would read (D176): a candidate that reads past those bytes
// reports "the page past ‹N› bytes: ‹url›" as unrecorded, while the recorded
// pipe, which stops at its own limit, replays as it ran, Same claimed. A
// second fetch of the page that the recording holds whole is served as it
// is, read to its end without a report.
func TestReplayReportsAPageReadPastItsRecordedPart(t *testing.T) {
	for _, tc := range []struct {
		name string
		pipe []string
	}{
		{"one fetch", []string{"#readability maxbody=300", "#default"}},
		{"fetched again whole", []string{"#readability maxbody=300", "#readability", "#default"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := recordReplay(t, tc.pipe, replayPosts[1:2], false)
			f.closeServers()
			ri := f.rec.Items[0]
			if !pageCutByStep(ri.Notes) {
				t.Fatalf("recorded notes %+v, want truncated", ri.Notes)
			}
			page, ok := pageExchange(f.rec.Inputs, ri.Link)
			if !ok || len(page.Body) != 301 || page.Meta["cut"] != nil {
				t.Fatalf("recorded page: %d bytes, cut %v (found %v); want the 301 read, unflagged", len(page.Body), page.Meta["cut"], ok)
			}

			x := replayRec(t, &f.rec, replayCandidate{}, "")[0]
			if x.Err != "" || len(x.Unrecorded) != 0 || x.Same == nil || !*x.Same {
				t.Errorf("recorded pipe: %+v, want it replayed as it ran", x)
			}

			want := []string{"the page past 301 bytes: " + ri.Link}
			for _, pipe := range [][]string{{"#readability", "#default"}, {"#readability maxbody=1MiB", "#default"}} {
				y := replayRec(t, &f.rec, replayCandidate{Set: true, Pipe: pipe}, "")[0]
				if y.Err != "" || !slices.Equal(y.Unrecorded, want) || y.Same != nil {
					t.Errorf("%q: err %q, unrecorded %q, same %v; want %q and no same", pipe, y.Err, y.Unrecorded, y.Same, want)
				}
			}
			// A smaller limit stops inside the recorded part.
			z := replayRec(t, &f.rec, replayCandidate{Set: true, Pipe: []string{"#readability maxbody=100", "#default"}}, "")[0]
			if len(z.Unrecorded) != 0 {
				t.Errorf("a smaller maxbody: unrecorded %q, want none", z.Unrecorded)
			}
		})
	}
}

// A candidate resolves as drr_update_feed with the same fields would apply it
// to the feed as drr.db holds it now (D176, replay I1): its recipe,
// own pipe and own ingest where set, else the feed's (FeedRecipe, FeedPipe,
// FeedIngest), and effectiveRecipe over them, so #default expands against the
// recipe the update leaves, a recipe alone runs under the feed's own pipe and
// the ingest is the feed's own, else the recipe's, else default's. Only a
// replay of the recorded pipe (not Set) runs the recording's ingest and pipe.
func TestReplayCandidateResolves(t *testing.T) {
	rec := &trace.Recording{Ingest: "my-ingest", Pipe: []string{"#readability", "#sanitize"}}
	recipes := map[string]Recipe{
		defaultRecipeName: {Ingest: "#feed", Pipe: []string{"#sanitize", "#minify"}},
		"full":            {Pipe: []string{"#readability", "#default"}},
		"toolbox":         {Ingest: "cat items.json"},
	}
	defPipe := []string{"#sanitize", "#minify"}
	for _, tc := range []struct {
		name string
		cand replayCandidate
		want Recipe
	}{
		{"none", replayCandidate{FeedIngest: "other"}, Recipe{Ingest: "my-ingest", Pipe: rec.Pipe}},
		{"pipe", replayCandidate{Set: true, Pipe: []string{"#strip select=p", "#default"}, FeedIngest: "my-ingest"},
			Recipe{Ingest: "my-ingest", Pipe: []string{"#strip select=p", "#sanitize", "#minify"}}},
		{"pipe over the feed's recipe", replayCandidate{Set: true, Pipe: []string{"#strip select=p", "#default"}, FeedRecipe: "full"},
			Recipe{Ingest: "#feed", Pipe: []string{"#strip select=p", "#readability", "#sanitize", "#minify"}}},
		{"pipe over a recipe since deleted", replayCandidate{Set: true, Pipe: []string{"#strip select=p", "#default"}, FeedRecipe: "gone"},
			Recipe{Ingest: "#feed", Pipe: []string{"#strip select=p", "#sanitize", "#minify"}}},
		{"a named recipe wins over the feed's", replayCandidate{Set: true, Recipe: defaultRecipeName, Pipe: []string{"#default"}, FeedRecipe: "full"},
			Recipe{Ingest: "#feed", Pipe: defPipe}},
		{"recipe", replayCandidate{Set: true, Recipe: "full"},
			Recipe{Ingest: "#feed", Pipe: []string{"#readability", "#sanitize", "#minify"}}},
		{"recipe under the feed's own pipe", replayCandidate{Set: true, Recipe: "full", FeedPipe: []string{"#embed", "#enclosure", "#default"}},
			Recipe{Ingest: "#feed", Pipe: []string{"#embed", "#enclosure", "#readability", "#sanitize", "#minify"}}},
		{"recipe under an own pipe without #default", replayCandidate{Set: true, Recipe: "full", FeedPipe: []string{"#sanitize"}},
			Recipe{Ingest: "#feed", Pipe: []string{"#sanitize"}}},
		{"recipe and pipe, as given", replayCandidate{Set: true, Recipe: "full", Pipe: []string{"#unlazy", "#default"}, FeedPipe: []string{"#sanitize"}},
			Recipe{Ingest: "#feed", Pipe: []string{"#unlazy", "#readability", "#sanitize", "#minify"}}},
		{"a recipe carrying an ingest", replayCandidate{Set: true, Recipe: "toolbox"}, Recipe{Ingest: "cat items.json", Pipe: defPipe}},
		{"a recipe dropping the feed's recipe's ingest", replayCandidate{Set: true, Recipe: "full", FeedRecipe: "toolbox"},
			Recipe{Ingest: "#feed", Pipe: []string{"#readability", "#sanitize", "#minify"}}},
		{"the feed's own ingest wins over the recipe's", replayCandidate{Set: true, Recipe: "toolbox", FeedIngest: "own"},
			Recipe{Ingest: "own", Pipe: defPipe}},
		{"ingest, over the feed's recipe and own pipe", replayCandidate{Set: true, Ingest: "#feed", FeedRecipe: "full", FeedPipe: []string{"#embed", "#default"}, FeedIngest: "my-ingest"},
			Recipe{Ingest: "#feed", Pipe: []string{"#embed", "#readability", "#sanitize", "#minify"}}},
		{"empty: the feed as it is now", replayCandidate{Set: true, FeedRecipe: "full", FeedIngest: "my-ingest"},
			Recipe{Ingest: "my-ingest", Pipe: []string{"#readability", "#sanitize", "#minify"}}},
		{"default recipe", replayCandidate{Set: true, Recipe: defaultRecipeName, FeedIngest: "my-ingest"},
			Recipe{Ingest: "my-ingest", Pipe: defPipe}},
		// A feed deleted since replays its recorded ingest unless the candidate
		// names an ingest or a recipe; a named recipe's ingest applies as for
		// any feed, else default's (D176).
		{"a deleted feed keeps the recorded ingest", replayCandidate{Set: true, Pipe: []string{"#sanitize"}, FeedGone: true},
			Recipe{Ingest: "my-ingest", Pipe: []string{"#sanitize"}}},
		{"a deleted feed, an ingest named", replayCandidate{Set: true, Ingest: "#feed", FeedGone: true}, Recipe{Ingest: "#feed", Pipe: defPipe}},
		{"a deleted feed, ingest \"\"", replayCandidate{Set: true, ClearIngest: true, FeedGone: true}, Recipe{Ingest: "#feed", Pipe: defPipe}},
		{"a deleted feed, a recipe carrying an ingest", replayCandidate{Set: true, Recipe: "toolbox", FeedGone: true},
			Recipe{Ingest: "cat items.json", Pipe: defPipe}},
		{"a deleted feed, a recipe without one", replayCandidate{Set: true, Recipe: "full", FeedGone: true},
			Recipe{Ingest: "#feed", Pipe: []string{"#readability", "#sanitize", "#minify"}}},
		{"a deleted feed, recipe \"\"", replayCandidate{Set: true, ClearRecipe: true, FeedGone: true}, Recipe{Ingest: "#feed", Pipe: defPipe}},
	} {
		got, err := tc.cand.effective(rec, recipes)
		if err != nil || got.Ingest != tc.want.Ingest || !slices.Equal(got.Pipe, tc.want.Pipe) {
			t.Errorf("%s: %+v, %v; want %+v", tc.name, got, err, tc.want)
		}
	}
	if _, err := (replayCandidate{Set: true, Recipe: "nope"}).effective(rec, recipes); !errors.Is(err, errValidation) {
		t.Errorf("unknown recipe: err = %v", err)
	}
	// forFeed takes the recording's feed's recipe, own pipe and own ingest; a
	// feed deleted since has none.
	fr := map[int]replayFeed{3: {Recipe: "full", Pipe: []string{"#sanitize"}, Ingest: "own"}}
	if c := (replayCandidate{Set: true}).forFeed(fr, 3); c.FeedRecipe != "full" || !slices.Equal(c.FeedPipe, []string{"#sanitize"}) || c.FeedIngest != "own" {
		t.Errorf("forFeed(3) = %+v", c)
	}
	if c := (replayCandidate{Set: true, FeedRecipe: "x", FeedPipe: []string{"x"}, FeedIngest: "x"}).forFeed(fr, 4); c.FeedRecipe != "" || c.FeedPipe != nil || c.FeedIngest != "" {
		t.Errorf("forFeed(deleted) = %+v", c)
	}
}

// checkCandidate refuses exactly what the run would (D176): over a
// feed drr.db holds and one it no longer does, every candidate the up-front
// check refuses is refused by prepareReplay over a real recording with the
// same message, and every one it accepts the run accepts. A deleted feed's
// ingest resolves as the run resolves it: a pipe alone keeps the recorded
// #feed though default's ingest reads the store, and a named recipe's ingest
// applies as for any feed, so the recipe's #digest is refused by both.
func TestReplayCheckRefusesWhatTheRunRefuses(t *testing.T) {
	rec := &trace.Recording{Ingest: "#feed", URL: "https://example.com/feed", Pipe: []string{"#sanitize"}}
	recipes := map[string]Recipe{
		defaultRecipeName: {Ingest: "#digest", Pipe: []string{"#sanitize"}},
		"digest":          {Ingest: "#digest"},
		"cmd":             {Ingest: "cat items.json"},
		"rss":             {Ingest: "#feed"},
	}
	feeds := map[string]replayFeed{"live": {Recipe: "rss"}, "deleted": {Gone: true}}
	cands := map[string]replayCandidate{
		"pipe":           candidateOf(nil, &[]string{"#sanitize"}, nil),
		"recipe digest":  candidateOf(new("digest"), nil, nil),
		"recipe cmd":     candidateOf(new("cmd"), nil, nil),
		"recipe rss":     candidateOf(new("rss"), nil, nil),
		`recipe ""`:      candidateOf(new(""), nil, nil),
		"ingest #feed":   candidateOf(nil, nil, new("#feed")),
		"ingest #digest": candidateOf(nil, nil, new("#digest")),
		`ingest ""`:      candidateOf(nil, nil, new("")),
	}
	refused := 0
	for fn, f := range feeds {
		for cn, c := range cands {
			check := checkCandidate(c, []replayFeed{f}, recipes, nil, "")
			_, run := prepareReplay(rec, 7, c.over(f), recipes, nil, "")
			if fmt.Sprint(check) != fmt.Sprint(run) {
				t.Errorf("%s over the %s feed: the check says %v, the run %v", cn, fn, check, run)
			}
			if run != nil {
				refused++
			}
		}
	}
	if refused == 0 || refused == len(feeds)*len(cands) {
		t.Fatalf("the run refused %d of %d: the table tells nothing apart", refused, len(feeds)*len(cands))
	}
}

// toolboxJSON writes the items file a toolbox-style ingest command reads, one
// full article with a boilerplate line, and returns that command.
func toolboxJSON(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "items.json")
	if err := os.WriteFile(path, []byte(`{"items":[{"guid":11,"title":"Toolbox story","content":"<p>The whole toolbox story is here, with every paragraph the source carries in full, and then some more words.</p><p>A second paragraph of the toolbox story adds a few more words to it.</p><p>Boilerplate: follow us on the example network for more.</p>","link":"https://example.com/a1","published":"2025-10-21T10:00:00Z"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	return "cat " + path
}

// Replay I1 (D176, Review Focus 4): an ingest the recording did not
// run is never answered with the recording's input. A recipe candidate takes
// the recipe's ingest as drr_update_feed {recipe} would (B1: a recipe without
// one moves a toolbox feed to #feed; B2: a recipe with a command moves an RSS
// feed to it), an ingest-only candidate is the feed's own ingest, and a feed
// whose ingest changed since the recording runs its current one: each time
// every item ends "not recorded: ingest ‹ingest›". An ingest-only candidate
// that names the recorded ingest runs the feed's current pipe.
func TestReplayCandidateWithAnotherIngestIsNotRecorded(t *testing.T) {
	notRecorded := func(t *testing.T, m decoded, ingest string) {
		t.Helper()
		arts := arr(m, "articles")
		if len(arts) == 0 || len(arr(m, "failed")) != 0 {
			t.Fatalf("replay = %v, want articles", m)
		}
		for _, a := range arts {
			a := a.(decoded)
			if a["error"] != "not recorded: ingest "+ingest || a["content"] != nil || a["title"] == nil {
				t.Errorf("article = %v, want not recorded: ingest %s, no content and its recorded title", a, ingest)
			}
		}
	}
	t.Run("B1 a recipe without an ingest on a toolbox feed", func(t *testing.T) {
		var cmd string
		f := recordReplayWith(t, nil, replayPosts[:1], false, nil, func(f *Feed) {
			cmd = toolboxJSON(t)
			if err := withDB(true, func(ctx context.Context, db *DB) error {
				if err := db.PutRecipe(ctx, "toolbox", Recipe{Ingest: cmd}); err != nil {
					return err
				}
				return db.PutRecipe(ctx, "clean", Recipe{Pipe: []string{`#strip block="/^Boilerplate: .*$/"`, "#default"}})
			}); err != nil {
				t.Fatal(err)
			}
			f.Recipe = "toolbox"
		})
		if f.rec.Ingest != cmd {
			t.Fatalf("recorded ingest %q, want %q", f.rec.Ingest, cmd)
		}
		id := recordTraces(t, f)
		c := cpCaller{t, mcpSessionWith(t, addTraceTools)}
		notRecorded(t, c.ok("drr_replay", map[string]any{"fetch_ids": []int64{id}, "recipe": "clean"}), "#feed")
	})
	t.Run("B2 a recipe with a command on an RSS feed", func(t *testing.T) {
		var cmd string
		f := recordReplayWith(t, []string{"#default"}, replayPosts[:2], false, nil, func(*Feed) {
			cmd = toolboxJSON(t)
			if err := withDB(true, func(ctx context.Context, db *DB) error {
				return db.PutRecipe(ctx, "cmd", Recipe{Ingest: cmd})
			}); err != nil {
				t.Fatal(err)
			}
		})
		id := recordTraces(t, f)
		c := cpCaller{t, mcpSessionWith(t, addTraceTools, addMCPTools)}
		notRecorded(t, c.ok("drr_replay", map[string]any{"fetch_ids": []int64{id}, "recipe": "cmd"}), cmd)
		// The ingest alone, as the feed's own.
		notRecorded(t, c.ok("drr_replay", map[string]any{"fetch_ids": []int64{id}, "ingest": cmd}), cmd)
		// The feed's ingest changed since the recording: a pipe candidate runs
		// the feed's current ingest, not the recorded RSS.
		c.ok("drr_update_feed", map[string]any{"id": f.rec.Feed, "ingest": cmd})
		notRecorded(t, c.ok("drr_replay", map[string]any{"fetch_ids": []int64{id}, "pipe": []string{"#sanitize"}}), cmd)
		// Named back, the recorded ingest replays.
		m := c.ok("drr_replay", map[string]any{"fetch_ids": []int64{id}, "ingest": "#feed"})
		for _, a := range arr(m, "articles") {
			if a.(decoded)["error"] != nil || a.(decoded)["content"] == nil {
				t.Errorf("the recorded ingest named = %v, want it replayed", a)
			}
		}
	})
	t.Run("an ingest-only candidate runs the feed's current pipe", func(t *testing.T) {
		f := recordReplay(t, []string{"#default"}, replayPosts, false)
		id := recordTraces(t, f)
		c := cpCaller{t, mcpSessionWith(t, addTraceTools, addMCPTools)}
		c.ok("drr_update_feed", map[string]any{"id": f.rec.Feed, "pipe": []string{"#strip select=div.note-b", "#default"}})
		m := c.ok("drr_replay", map[string]any{"fetch_ids": []int64{id}, "ingest": "#feed"})
		var gone decoded
		for _, a := range arr(m, "articles") {
			if a.(decoded)["title"] == "Gone post" {
				gone = a.(decoded)
			}
		}
		if content, _ := gone["content"].(string); gone["error"] != nil || strings.Contains(content, "Note B") || !strings.Contains(content, "strip guard") {
			t.Errorf("gone post = %v, want it through the feed's current pipe, without the note", gone)
		}
	})
}

// An item the replay drops has no article to diff: its content is what the
// dropping step saw, before the normalization a stored article went through.
func TestReplayStoredDropped(t *testing.T) {
	f := recordReplay(t, []string{"#default"}, replayPosts[:2], false)
	f.closeServers()

	got := byTitle(t, &f.rec, replayRec(t, &f.rec, replayCandidate{Set: true, Pipe: []string{"#filter drop_title=/Notes/", "#default"}}, ""))

	notes := got["Notes on lighting"]
	if notes.Dropped != "filter" || notes.Err != "" || notes.Article == nil {
		t.Fatalf("notes post = %+v, want a stored article the filter drops", notes)
	}
	if d := storedDiff(t, &notes); d != "the replay drops this item (by filter)" {
		t.Errorf("diff = %q", d)
	}
	if d := storedDiff(t, new(got["Lamp LED por 10,83€"])); d != "" {
		t.Errorf("the post the filter keeps differs from its article:\n%s", d)
	}
}

// The controller's ruling: a sampled item's reference page answers a
// replayed GET of its link, which a Summarize feed without #readability never
// recorded, so a candidate adding #readability can be tried on the item. An
// item the writer did not sample, and one whose reference is media, stay not
// recorded.
func TestReplayReadabilityFromReferencePage(t *testing.T) {
	posts := []replayPost{
		{"Lamp LED por 10,83€", "/page/lamp", "<p>A lamp offer.</p>"},
		{"Notes on lighting", "/page/notes", "<p>Some notes on lighting.</p>"},
		{"A photo", "/img/photo.png", "<p>A photo of the day.</p>"},
	}
	f := recordReplayWith(t, []string{"#default"}, posts, false, nil, func(c *Feed) { c.Summarize = true })
	if !f.rec.Summarize {
		t.Fatal("the recording is not a Summarize feed's")
	}
	// The real writer takes the references: the first item spends a keep, so
	// it is not sampled, and the other two are. The file covers a week of
	// the feed (its fetch of 8 days ago, out of the week's count), so a
	// 3-item batch draws min(1, 7/3) (recorder M5).
	tw := newTW(t)
	tw.w.refBase = http.DefaultTransport
	if err := tw.w.st.Keep(ctx, f.feed.id, 1); err != nil {
		t.Fatal(err)
	}
	week := mkCap(f.feed.id, tw.at()-8*86400, false, nil, nil, tcItem{guid: 1})
	week.rec.Items[0].Until = tw.at() + 86400
	if _, err := tw.w.st.Write(ctx, &week.rec); err != nil {
		t.Fatal(err)
	}
	tw.start(t)
	tw.w.submit(f.cap)
	tw.flush(t)
	rows := tw.rows(t, f.feed.id, "")
	if len(rows) != len(posts)+1 || rows[0].At != f.cap.rec.At {
		t.Fatalf("written items = %+v", rows)
	}
	rec, err := tw.w.st.Get(ctx, rows[0].FetchID)
	if err != nil {
		t.Fatal(err)
	}
	if n := countKind(*rec, "reference"); n != 2 {
		t.Fatalf("reference inputs = %d, want the two samples': %+v", n, rec.Inputs)
	}
	f.closeServers()

	got := byTitle(t, rec, replayRec(t, rec, replayCandidate{Set: true, Pipe: []string{"#readability", "#default"}}, ""))

	notes := got["Notes on lighting"]
	if notes.Err != "" || !notes.Reference || notes.Same != nil || !strings.Contains(notes.Content, "daylight bulbs") || len(notes.Notes) != 0 {
		t.Errorf("sampled post = %+v, want its full article from the reference page", notes)
	}
	if notes.Coverage == nil || notes.Coverage.Share < 0.9 {
		t.Errorf("sampled post's coverage = %+v, want it whole", notes.Coverage)
	}
	for _, title := range []string{"Lamp LED por 10,83€", "A photo"} {
		x := got[title]
		if want := "not recorded: request " + recItem(t, rec, x.GUID).Link; x.Err != want || x.Reference {
			t.Errorf("%q: err %q, reference %v; want %q", title, x.Err, x.Reference, want)
		}
	}

	// The rule apart from any candidate: a recording whose own pipe asked for
	// the page (made up here, since the writer takes references only for a
	// pipe without #readability) compares nothing for the item a reference
	// page answered.
	made := *rec
	made.Pipe = append([]string{"#readability"}, rec.Pipe...) // a recording holds the pipe expanded
	got = byTitle(t, &made, replayRec(t, &made, replayCandidate{}, ""))
	if x := got["Notes on lighting"]; x.Err != "" || !x.Reference || x.Same != nil {
		t.Errorf("recorded pipe, referenced item = %+v, want no comparison", x)
	}
	if x := got["Lamp LED por 10,83€"]; x.Same != nil || x.Err == "" {
		t.Errorf("recorded pipe, unsampled item = %+v, want not recorded", x)
	}
}

// Two items the #ai step saw alike (title and content) each get their own
// recorded answer, in the order recorded.
func TestReplayAIAnswersInOrder(t *testing.T) {
	var calls atomic.Int64
	answer := func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			replyMessage("end_turn", `{"keep":false,"offers":[{"product":"Lamp LED","price":"10,83€","link":null}]}`)(w, r)
			return
		}
		replyMessage("end_turn", `{"keep":true,"offers":[]}`)(w, r)
	}
	twins := []replayPost{
		{"Lamp LED por 10,83€", "/page/lamp", "<p>A lamp offer.</p>"},
		{"Lamp LED por 10,83€", "/page/lamp2", "<p>A lamp offer.</p>"},
	}
	f := recordReplayWith(t, []string{"#ai name=deals", "#default"}, twins, true, answer, nil)
	f.closeServers()
	keys := map[string]int{}
	for _, in := range f.rec.Inputs {
		if in.Kind == "ai" {
			keys[in.Key]++
		}
	}
	if len(keys) != 1 || f.rec.Items[0].Hash == f.rec.Items[1].Hash {
		t.Fatalf("ai keys %v, hashes %s %s: want one key answered two ways", keys, f.rec.Items[0].Hash, f.rec.Items[1].Hash)
	}

	for _, x := range replayRec(t, &f.rec, replayCandidate{}, "") {
		if x.Err != "" || x.Same == nil || !*x.Same {
			t.Errorf("twin %d = %+v, want its own recorded answer", x.GUID, x)
		}
	}
}

// A transform the store no longer holds is refused before anything is
// replayed, in recorded mode as in live, as a fetch and a preview refuse it.
func TestReplayRefusesUnknownTransform(t *testing.T) {
	f := recordReplay(t, hashPipe, replayPosts[:1], true)
	f.closeServers()
	for _, ai := range []string{replayAIRecorded, replayAILive} {
		_, err := replayFetch(ctx, &f.rec, 7, replayCandidate{}, nil, nil, ai, nil)
		if !errors.Is(err, errValidation) || !strings.Contains(err.Error(), `unknown AI transform "deals"`) {
			t.Errorf("ai %s, no transforms: err = %v, want a refusal", ai, err)
		}
	}
	_, err := replayWith(&f.rec, replayCandidate{Set: true, Pipe: []string{"#ai name=nope", "#default"}}, "", nil)
	if !errors.Is(err, errValidation) || !strings.Contains(err.Error(), `unknown AI transform "nope"`) {
		t.Errorf("a candidate naming an unknown transform: err = %v, want a refusal", err)
	}
}

// A recorded shell step is answered from its recorded stdout, so its side
// effect does not happen again.
func TestReplayRecordedShellStepRunsNothing(t *testing.T) {
	ran := filepath.Join(t.TempDir(), "ran")
	token := "touch " + ran + "; cat"
	f := recordReplay(t, []string{token, "#default"}, replayPosts[:1], false)
	f.closeServers()
	if _, err := os.Stat(ran); err != nil {
		t.Fatalf("the recorded fetch did not run the step: %v", err)
	}
	if err := os.Remove(ran); err != nil {
		t.Fatal(err)
	}

	x := replayRec(t, &f.rec, replayCandidate{}, "")[0]

	if x.Err != "" || x.Same == nil || !*x.Same {
		t.Errorf("replay = %+v, want the recorded stdout", x)
	}
	if _, err := os.Stat(ran); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the step ran again: %v", err)
	}
}

type replayLogLine struct {
	level     slog.Level
	msg, feed string
}

// replayLogTap keeps every log record, DEBUG included.
type replayLogTap struct {
	mu    *sync.Mutex
	lines *[]replayLogLine
}

func (replayLogTap) Enabled(context.Context, slog.Level) bool { return true }

func (h replayLogTap) Handle(_ context.Context, r slog.Record) error {
	l := replayLogLine{level: r.Level, msg: r.Message}
	r.Attrs(func(a slog.Attr) bool {
		if a.Key == "feed" {
			l.feed = a.Value.String()
		}
		return true
	})
	h.mu.Lock()
	*h.lines = append(*h.lines, l)
	h.mu.Unlock()
	return nil
}

func (h replayLogTap) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h replayLogTap) WithGroup(string) slog.Handler      { return h }

// A replay's fallbacks are the recording's, not news for the operator: no
// WARN, and DEBUG lines under the replay's label.
func TestReplayLogsAtDebug(t *testing.T) {
	f := recordReplay(t, hashPipe, replayPosts, true)
	f.closeServers()
	var mu sync.Mutex
	var lines []replayLogLine
	prev := slog.Default()
	slog.SetDefault(slog.New(replayLogTap{&mu, &lines}))
	t.Cleanup(func() { slog.SetDefault(prev) })

	replayRec(t, &f.rec, replayCandidate{}, "")

	mu.Lock()
	defer mu.Unlock()
	debug := map[string]bool{}
	for _, l := range lines {
		if l.level >= slog.LevelWarn {
			t.Errorf("the replay logged %v %q (feed %q)", l.level, l.msg, l.feed)
		}
		if l.level == slog.LevelDebug && l.feed == "replay of fetch 7" {
			debug[l.msg] = true
		}
	}
	for _, msg := range []string{"readability extraction failed; keeping original content", "ai transform kept the article"} {
		if !debug[msg] {
			t.Errorf("no DEBUG %q under the replay's label in %+v", msg, lines)
		}
	}
}

// excerptReason is the reason of the first excerpt note, "" when there is none.
func excerptReason(notes []mod.Note) string {
	for _, n := range notes {
		if n.Kind == mod.NoteExcerpt {
			return n.Reason
		}
	}
	return ""
}
