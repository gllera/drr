package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"drr/aitx"
	"drr/engine"
	"drr/mod"
)

// D156 (spec §4.2): a fetch summarizes the new articles of the feeds
// with Summarize ticked, best effort, through whole cycles over a real store,
// real feed servers and an httptest.Server standing in for the Claude API
// (the hidden summary-base-url; tests never reach the real one).

// summarizeSpec is an invented summary transform. Its template carries an
// onclick the sanitizer takes out, so a stored "s" shows it was sanitized.
const summarizeSpec = `use: summary
prompt: |
  Summarize the article.
fields:
  lead: text
  image: image?
template: |
  <section data-drr="summary" onclick="steal()"><p data-drr="lead">{{.lead}}</p>{{with .image}}<img src="{{.}}" alt="">{{end}}</section>
`

// The fake API's answer and the stored "s" it gives: the card without the
// onclick (mod.Sanitize).
const (
	answerSummary = `{"keep":false,"lead":"The main fact.","image":null}`
	storedSummary = `<section data-drr="summary"><p data-drr="lead">The main fact.</p></section>`
)

func summaryAnswers(w http.ResponseWriter, r *http.Request) {
	replyMessage("end_turn", answerSummary)(w, r)
}

// sumItem is an RSS item titled "<word> post" whose body is one paragraph of
// n characters of text, the word repeated; its link is
// https://e.example/<word>.
func sumItem(word string, n, hour int) string {
	text := strings.TrimSpace(strings.Repeat(word+" ", n/(len(word)+1)+1)[:n+1])
	return fmt.Sprintf(`<item><title>%s post</title><link>https://e.example/%s</link><guid>https://e.example/%s</guid>`+
		`<pubDate>Tue, 21 Oct 2025 %02d:00:00 GMT</pubDate><description>&lt;p&gt;%s&lt;/p&gt;</description></item>`,
		word, word, word, hour, text)
}

// useSummaryWith installs the AI and summary engines against the fake API at
// baseURL, the summary flags as edit leaves them, until the test ends.
func useSummaryWith(t *testing.T, baseURL string, edit func(*summaryFlags)) {
	t.Helper()
	useAIKey(t, baseURL)
	s := testSummaryFlags(baseURL)
	if edit != nil {
		edit(&s)
	}
	if err := installSummary(testAIFlags(t, baseURL), s); err != nil {
		t.Fatalf("installSummary: %v", err)
	}
	t.Cleanup(resetSummaryProc)
}

// requestsWith counts the API requests whose body holds s.
func requestsWith(api *fakeMessages, s string) int {
	n := 0
	for _, r := range api.requests() {
		if bytes.Contains(r.body, []byte(s)) {
			n++
		}
	}
	return n
}

// A ticked feed's three new articles are each stored with the sanitized card
// as their "s", one call each, and their bodies as an unticked feed stores
// them; that feed, with the same posts, stores no "s" and costs no call. The
// feed's INFO line counts the three, and the one value a check dropped (the
// Gamma answer's image id, which the article was never given).
func TestFetchSummarizesTickedFeed(t *testing.T) {
	db, _ := setupTestDB(t)
	allowLoopback(t)
	putTransform(t, "summary", summarizeSpec)
	api := newFakeMessages(t, func(w http.ResponseWriter, r *http.Request) {
		body := new(bytes.Buffer)
		_, _ = body.ReadFrom(r.Body)
		if bytes.Contains(body.Bytes(), []byte("Gamma post")) {
			replyMessage("end_turn", `{"keep":false,"lead":"The main fact.","image":"i9"}`)(w, r)
			return
		}
		summaryAnswers(w, r)
	})
	useSummaryWith(t, api.srv.URL, nil)
	feeds := newAIFeeds(t)
	doc := rssOf(sumItem("Alpha", 1000, 10), sumItem("Beta", 1000, 11), sumItem("Gamma", 1000, 12))
	feeds.set("/t", doc)
	feeds.set("/u", doc)
	ticked := &Feed{Title: "Ticked", URL: feeds.url("/t"), Summarize: true}
	plain := &Feed{Title: "Plain", URL: feeds.url("/u")}
	seedFeed(t, db, ticked)
	seedFeed(t, db, plain)
	logs := captureLogs(t)

	runAICycle(t)

	got := articlesByFeed(t)
	if len(got[ticked.id]) != 3 || len(got[plain.id]) != 3 {
		t.Fatalf("stored %d and %d articles, want 3 each", len(got[ticked.id]), len(got[plain.id]))
	}
	for link, a := range got[ticked.id] {
		if a.Summary != storedSummary {
			t.Errorf("%s: s = %q, want the sanitized card %q", link, a.Summary, storedSummary)
		}
		if a.Content != got[plain.id][link].Content {
			t.Errorf("%s: the body changed: %q, want %q", link, a.Content, got[plain.id][link].Content)
		}
	}
	for link, a := range got[plain.id] {
		if a.Summary != "" {
			t.Errorf("the unticked feed's %s has s %q", link, a.Summary)
		}
	}
	if n := len(api.requests()); n != 3 {
		t.Errorf("the API got %d calls, want 3: one per article of the ticked feed", n)
	}
	if logLine(logs, "level=INFO", `msg="feed summaries"`, fmt.Sprintf("feed.id=%d", ticked.id),
		"summarized=3", "kept=0", "short=0", "failed=0", "dropped=1") == "" {
		t.Errorf("no INFO line counts the ticked feed's summaries:\n%s", logs)
	}
	if line := logLine(logs, `msg="feed summaries"`, fmt.Sprintf("feed.id=%d", plain.id)); line != "" {
		t.Errorf("the unticked feed logged %s", line)
	}
	if n := len(queuedRows(t)); n != 0 {
		t.Errorf("live mode queued %d rows", n)
	}
}

// D156 (D157, emptiness on text): a summary is judged empty on its
// card's text, not its HTML. An answer that leaves the card no text (an
// optional lead nulled, or a lead of zero-width characters that TrimSpace
// keeps) renders the template's wrapper markup around nothing: the article is
// stored without "s", counted as failed for "empty", and the reader never opens
// it on a blank Summary pane.
func TestSummaryBlankCardNotStored(t *testing.T) {
	const wrapperSpec = `use: summary
prompt: |
  Summarize the article.
fields:
  lead: text?
template: |
  <div data-drr="summary"><p data-drr="lead">{{.lead}}</p></div>
`
	for _, c := range []struct{ name, spec, answer string }{
		{"null optional lead", wrapperSpec, `{"keep":false,"lead":null}`},
		{"zero-width lead", summarizeSpec, "{\"keep\":false,\"lead\":\"\\u200b\\u200b\\ufeff\",\"image\":null}"},
	} {
		t.Run(c.name, func(t *testing.T) {
			db, _ := setupTestDB(t)
			allowLoopback(t)
			putTransform(t, "summary", c.spec)
			api := newFakeMessages(t, func(w http.ResponseWriter, r *http.Request) {
				replyMessage("end_turn", c.answer)(w, r)
			})
			useSummaryWith(t, api.srv.URL, nil)
			feeds := newAIFeeds(t)
			feeds.set("/t", rssOf(sumItem("Alpha", 1000, 10)))
			ticked := &Feed{Title: "Ticked", URL: feeds.url("/t"), Summarize: true}
			seedFeed(t, db, ticked)
			logs := captureLogs(t)

			runAICycle(t)

			a, ok := articlesByFeed(t)[ticked.id]["https://e.example/Alpha"]
			if !ok {
				t.Fatal("the article was not stored")
			}
			if a.Summary != "" {
				t.Errorf("s = %q, want none: the card has no text", a.Summary)
			}
			if n := len(api.requests()); n != 1 {
				t.Errorf("the API got %d calls, want 1", n)
			}
			if logLine(logs, `msg="feed summaries"`, "summarized=0", "failed=1", "failed_by=empty:1") == "" {
				t.Errorf("the INFO line does not count the blank card as empty:\n%s", logs)
			}
		})
	}
}

// An article with less plain text than summary-min-chars (800) is stored
// without "s" and costs no call; the long one beside it is summarized.
func TestSummarySkipsShortArticles(t *testing.T) {
	db, _ := setupTestDB(t)
	allowLoopback(t)
	putTransform(t, "summary", summarizeSpec)
	api := newFakeMessages(t, summaryAnswers)
	useSummaryWith(t, api.srv.URL, nil)
	feeds := newAIFeeds(t)
	feeds.set("/t", rssOf(sumItem("Short", 300, 10), sumItem("Long", 1000, 11)))
	ticked := &Feed{Title: "Ticked", URL: feeds.url("/t"), Summarize: true}
	seedFeed(t, db, ticked)
	logs := captureLogs(t)

	runAICycle(t)

	got := articlesByFeed(t)[ticked.id]
	if s := got["https://e.example/Short"].Summary; s != "" {
		t.Errorf("the short article has s %q", s)
	}
	if s := got["https://e.example/Long"].Summary; s != storedSummary {
		t.Errorf("the long article has s %q, want %q", s, storedSummary)
	}
	if n, short := len(api.requests()), requestsWith(api, "Short post"); n != 1 || short != 0 {
		t.Errorf("the API got %d calls, %d for the short article; want 1, none for it", n, short)
	}
	if logLine(logs, `msg="feed summaries"`, "summarized=1", "short=1") == "" {
		t.Errorf("the INFO line does not count the short article:\n%s", logs)
	}
}

// Best effort (spec §4.2): the API failing for one article stores that
// article without "s", as does the model keeping another (no summary), and
// the others with it; the feed's fetch did not fail.
func TestSummaryBestEffort(t *testing.T) {
	db, _ := setupTestDB(t)
	allowLoopback(t)
	putTransform(t, "summary", summarizeSpec)
	failing := replyAPIError(http.StatusInternalServerError, "api_error", "boom")
	api := newFakeMessages(t, func(w http.ResponseWriter, r *http.Request) {
		body := new(bytes.Buffer)
		_, _ = body.ReadFrom(r.Body)
		switch {
		case bytes.Contains(body.Bytes(), []byte("Beta post")):
			failing(w, r)
		case bytes.Contains(body.Bytes(), []byte("Delta post")):
			replyMessage("end_turn", `{"keep":true,"lead":null,"image":null}`)(w, r)
		default:
			summaryAnswers(w, r)
		}
	})
	useSummaryWith(t, api.srv.URL, nil)
	feeds := newAIFeeds(t)
	feeds.set("/t", rssOf(sumItem("Alpha", 1000, 10), sumItem("Beta", 1000, 11), sumItem("Gamma", 1000, 12), sumItem("Delta", 1000, 13)))
	ticked := &Feed{Title: "Ticked", URL: feeds.url("/t"), Summarize: true}
	seedFeed(t, db, ticked)
	logs := captureLogs(t)

	runAICycle(t)

	got := articlesByFeed(t)[ticked.id]
	if len(got) != 4 {
		t.Fatalf("stored %d articles, want 4", len(got))
	}
	for _, w := range []string{"Alpha", "Gamma"} {
		if s := got["https://e.example/"+w].Summary; s != storedSummary {
			t.Errorf("%s: s = %q, want %q", w, s, storedSummary)
		}
	}
	for _, w := range []string{"Beta", "Delta"} {
		if s := got["https://e.example/"+w].Summary; s != "" {
			t.Errorf("%s, failed or kept, has s %q", w, s)
		}
	}
	if f := reopenDB(t).Feeds()[ticked.id]; f.FetchError != "" || f.FailStreak != 0 || f.LastOK == 0 {
		t.Errorf("feed after a failed summary: error %q, streak %d, last ok %d; want a clean fetch", f.FetchError, f.FailStreak, f.LastOK)
	}
	if logLine(logs, `msg="feed summaries"`, "summarized=2", "kept=1", "failed=1", "failed_by=api:1") == "" {
		t.Errorf("the INFO line does not count the failure by its reason:\n%s", logs)
	}
}

// The summarizer needs only its own engine: in a process whose #ai engine is
// unusable (here absent; in production one a configuration error stopped,
// while the summary engine runs), the snapshot still reads the transforms for
// it and the ticked feed is summarized.
func TestSummaryWithoutAIEngine(t *testing.T) {
	db, _ := setupTestDB(t)
	allowLoopback(t)
	putTransform(t, "summary", summarizeSpec)
	api := newFakeMessages(t, summaryAnswers)
	useSummaryWith(t, api.srv.URL, nil)
	procAI = nil
	feeds := newAIFeeds(t)
	feeds.set("/t", rssOf(sumItem("Alpha", 1000, 10)))
	ticked := &Feed{Title: "Ticked", URL: feeds.url("/t"), Summarize: true}
	seedFeed(t, db, ticked)

	runAICycle(t)

	if s := articlesByFeed(t)[ticked.id]["https://e.example/Alpha"].Summary; s != storedSummary {
		t.Errorf("s = %q, want %q", s, storedSummary)
	}
}

// Review Focus 1: a ticked feed with nothing to summarize with (no
// ai-key-file, no stored "summary" transform, or a "summary" that is a
// rewrite transform) is fetched and stored as an unticked one, with no call
// and no fetch error, and the cycle says why in exactly one WARN, however
// many ticked feeds and articles it has. The next cycle, with the same
// reason and feeds, says nothing new (D156, the WARN is said once).
func TestSummaryNothingToSummarizeWith(t *testing.T) {
	for _, c := range []struct {
		name, why string
		setup     func(t *testing.T, baseURL string)
	}{
		{"no key", aiOffNoKey, func(*testing.T, string) {}},
		{"no transform", `no stored transform \"summary\"`, func(t *testing.T, baseURL string) {
			useSummaryWith(t, baseURL, nil)
		}},
		{"rewrite transform", `transform \"summary\" has use \"rewrite\"`, func(t *testing.T, baseURL string) {
			// Written past setTransform, which now refuses it (D218
			// B2): a store from before that check may hold one.
			if err := withDB(true, func(ctx context.Context, db *DB) error {
				_, err := db.PutTransform(ctx, "summary", strings.Replace(summarizeSpec, "use: summary", "use: rewrite", 1))
				return err
			}); err != nil {
				t.Fatalf("put transform summary: %v", err)
			}
			useSummaryWith(t, baseURL, nil)
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			db, _ := setupTestDB(t)
			allowLoopback(t)
			api := newFakeMessages(t, summaryAnswers)
			c.setup(t, api.srv.URL)
			feeds := newAIFeeds(t)
			feeds.set("/a", rssOf(sumItem("Alpha", 1000, 10), sumItem("Beta", 1000, 11)))
			feeds.set("/b", rssOf(sumItem("Gamma", 1000, 12)))
			a := &Feed{Title: "A", URL: feeds.url("/a"), Summarize: true}
			b := &Feed{Title: "B", URL: feeds.url("/b"), Summarize: true}
			seedFeed(t, db, a)
			seedFeed(t, db, b)
			logs := captureLogs(t)

			runAICycle(t)

			got := articlesByFeed(t)
			if len(got[a.id]) != 2 || len(got[b.id]) != 1 {
				t.Fatalf("stored %d and %d articles, want 2 and 1", len(got[a.id]), len(got[b.id]))
			}
			for _, arts := range got {
				for link, art := range arts {
					if art.Summary != "" {
						t.Errorf("%s has s %q", link, art.Summary)
					}
				}
			}
			if n := len(api.requests()); n != 0 {
				t.Errorf("the API got %d calls, want none", n)
			}
			for id, f := range reopenDB(t).Feeds() {
				if f.FetchError != "" {
					t.Errorf("feed %d: fetch error %q", id, f.FetchError)
				}
			}
			if n := strings.Count(logs.String(), "level=WARN"); n != 1 {
				t.Errorf("%d WARNs, want exactly one for the cycle:\n%s", n, logs)
			}
			if logLine(logs, "level=WARN", `msg="ticked feeds are not summarized: `+c.why,
				fmt.Sprintf(`feeds="[%d %d]"`, a.id, b.id)) == "" {
				t.Errorf("no WARN names the reason and the ticked feeds:\n%s", logs)
			}

			runAICycle(t)
			if feeds.count("/a") != 2 || feeds.count("/b") != 2 {
				t.Fatalf("the second cycle fetched A %d and B %d times in all, want 2 each", feeds.count("/a"), feeds.count("/b"))
			}
			if n := strings.Count(logs.String(), "level=WARN"); n != 1 {
				t.Errorf("%d WARNs after a second cycle, want still one:\n%s", n, logs)
			}
		})
	}
}

// D157 (the WARN's key, which held the feed set under D156): the
// "not summarized" WARN is said once for a reason, whatever ticked feeds each
// cycle has due: the loop's due sets come and go ({3,5}, {5}, {3,5}) while the
// reason stands, so a key holding the set said it every few cycles. A cycle
// with no ticked feed says nothing and keeps the key, a changed reason is said
// again, and a cycle that can summarize forgets it, so the condition coming
// back is said again. The line still names the cycle's ticked feeds.
func TestSummaryOffWarnsOncePerReason(t *testing.T) {
	testGlobals(t, Globals{})
	logs := captureLogs(t)
	ticked := func(ids ...int) []*Feed {
		out := []*Feed{{id: 9}} // an unticked feed, never named
		for _, id := range ids {
			out = append(out, &Feed{id: id, Summarize: true})
		}
		return out
	}
	working := &summaryRun{transform: &aitx.Transform{}}
	for i, c := range []struct {
		run   *summaryRun
		feeds []*Feed
		says  string
	}{
		{&summaryRun{off: "x"}, ticked(5, 3), `x" feeds="[3 5]"`},
		{&summaryRun{off: "x"}, ticked(5), ""},
		{&summaryRun{off: "x"}, ticked(3, 5), ""},
		{&summaryRun{off: "x"}, ticked(), ""},
		{&summaryRun{off: "x"}, ticked(0), ""},
		{&summaryRun{off: "y"}, ticked(3), `y" feeds=[3]`},
		{&summaryRun{off: "y"}, ticked(3, 5), ""},
		{working, ticked(3), ""},
		{&summaryRun{off: "y"}, ticked(5), `y" feeds=[5]`},
	} {
		logs.Reset()
		c.run.warnOff(c.feeds)
		got := ""
		if line := logLine(logs, "level=WARN"); line != "" {
			got = line[strings.Index(line, "summarized: ")+len("summarized: "):]
		}
		if !strings.Contains(got, c.says) || (c.says == "") != (got == "") {
			t.Errorf("step %d: said %q, want %q", i, got, c.says)
		}
	}
}

// Review Focus 2: the cycle cancelled during a feed's summaries (a
// shutdown, a closed fetch card) starts no further call, and the articles
// the fetch already got still go to the feed's write session, the ones not
// summarized without "s": the feed is not cut. With one call at a time, the
// first article's call answers, and the cycle is cancelled as the second's
// arrives.
func TestSummaryCancelledMidFeed(t *testing.T) {
	db, _ := setupTestDB(t)
	allowLoopback(t)
	putTransform(t, "summary", summarizeSpec)
	cctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var (
		mu sync.Mutex
		n  int
	)
	api := newFakeMessages(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		n++
		first := n == 1
		mu.Unlock()
		if first {
			summaryAnswers(w, r)
			return
		}
		cancel()
		<-r.Context().Done()
	})
	useSummaryWith(t, api.srv.URL, func(s *summaryFlags) { s.SummaryCalls = 1 })
	feeds := newAIFeeds(t)
	feeds.set("/t", rssOf(sumItem("Alpha", 1000, 10), sumItem("Beta", 1000, 11), sumItem("Gamma", 1000, 12)))
	ticked := &Feed{Title: "Ticked", URL: feeds.url("/t"), Summarize: true}
	seedFeed(t, db, ticked)
	logs := captureLogs(t)

	if _, err := (&FetchCmd{}).runFetch(cctx, newFetchClient(2), nil); err != nil {
		t.Fatalf("fetch cycle: %v", err)
	}

	got := articlesByFeed(t)[ticked.id]
	if len(got) != 3 {
		t.Fatalf("stored %d articles, want all 3: the feed is not cut", len(got))
	}
	if s := got["https://e.example/Alpha"].Summary; s != storedSummary {
		t.Errorf("Alpha, answered before the cancel, has s %q, want %q", s, storedSummary)
	}
	for _, w := range []string{"Beta", "Gamma"} {
		if s := got["https://e.example/"+w].Summary; s != "" {
			t.Errorf("%s has s %q, want none", w, s)
		}
	}
	if n := len(api.requests()); n != 2 {
		t.Errorf("the API got %d calls, want 2: none started after the cancel", n)
	}
	if f := reopenDB(t).Feeds()[ticked.id]; f.FetchError != "" || f.LastOK == 0 {
		t.Errorf("feed after the cancel: error %q, last ok %d; want a clean fetch", f.FetchError, f.LastOK)
	}
	if logLine(logs, `msg="fetch complete"`, "fetched=1 failed=0 cancelled=0 committed=1") == "" {
		t.Errorf("the cycle summary does not count the feed fetched and committed:\n%s", logs)
	}
	if logLine(logs, `msg="feed summaries"`, "summarized=1", "failed=0", "cancelled=2") == "" {
		t.Errorf("the INFO line does not count the two articles the cancel left:\n%s", logs)
	}
}

// Review Focus 3: the daily cap reached mid-feed stores the later articles
// without "s", with no call, and counts daily-cap in the feed's line instead
// of logging each article. Each fake answer spends 1,708 tokens, so a 1,000
// token cap lets only the first call through; one call at a time keeps the
// order.
func TestSummaryDailyCapMidFeed(t *testing.T) {
	db, _ := setupTestDB(t)
	allowLoopback(t)
	putTransform(t, "summary", summarizeSpec)
	api := newFakeMessages(t, summaryAnswers)
	useSummaryWith(t, api.srv.URL, func(s *summaryFlags) { s.SummaryCalls, s.SummaryDailyTokens = 1, 1000 })
	feeds := newAIFeeds(t)
	feeds.set("/t", rssOf(sumItem("Alpha", 1000, 10), sumItem("Beta", 1000, 11), sumItem("Gamma", 1000, 12)))
	ticked := &Feed{Title: "Ticked", URL: feeds.url("/t"), Summarize: true}
	seedFeed(t, db, ticked)
	logs := captureLogs(t)

	runAICycle(t)

	got := articlesByFeed(t)[ticked.id]
	if s := got["https://e.example/Alpha"].Summary; s != storedSummary {
		t.Errorf("Alpha has s %q, want %q", s, storedSummary)
	}
	for _, w := range []string{"Beta", "Gamma"} {
		if s := got["https://e.example/"+w].Summary; s != "" {
			t.Errorf("%s, past the cap, has s %q", w, s)
		}
	}
	if n := len(api.requests()); n != 1 {
		t.Errorf("the API got %d calls, want 1", n)
	}
	if logLine(logs, `msg="feed summaries"`, "summarized=1", "failed=2", "failed_by=daily-cap:2") == "" {
		t.Errorf("the INFO line does not count the cap:\n%s", logs)
	}
	if n := strings.Count(logs.String(), "daily-cap"); n != 1 {
		t.Errorf("daily-cap is in %d log lines, want only the feed's line:\n%s", n, logs)
	}
}

// summary-calls bounds the calls in flight for one feed: with 2, the fake
// API never holds more than 2 at once, and it does hold 2. Each call waits
// for a second one to be in flight (or for every call to have arrived), then
// the pair is held for a moment, and each leaves the count before its answer
// is written, so the count never runs ahead of the client's.
func TestSummaryConcurrencyBound(t *testing.T) {
	db, _ := setupTestDB(t)
	allowLoopback(t)
	putTransform(t, "summary", summarizeSpec)
	words := []string{"Alpha", "Beta", "Gamma", "Delta", "Epsilon", "Zeta"}
	var (
		mu                      sync.Mutex
		cond                    = sync.NewCond(&mu)
		inFlight, most, arrived int
		gaveUp                  bool
	)
	api := newFakeMessages(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		inFlight++
		arrived++
		most = max(most, inFlight)
		cond.Broadcast()
		// A bound on the wait, not a synchronisation: an implementation that
		// never overlaps two calls fails below instead of hanging here.
		giveUp := time.AfterFunc(5*time.Second, func() {
			mu.Lock()
			defer mu.Unlock()
			gaveUp = true
			cond.Broadcast()
		})
		for inFlight < 2 && arrived < len(words) && !gaveUp {
			cond.Wait()
		}
		giveUp.Stop()
		mu.Unlock()
		// A detection window, not a synchronisation: a client within the
		// bound sends no other call before an answer, whatever the timing,
		// so the test passes however long this is; one past the bound has
		// its other calls already on the way, and they arrive in it.
		time.Sleep(50 * time.Millisecond)
		mu.Lock()
		inFlight--
		mu.Unlock()
		summaryAnswers(w, r)
	})
	useSummaryWith(t, api.srv.URL, func(s *summaryFlags) { s.SummaryCalls = 2 })
	feeds := newAIFeeds(t)
	var items []string
	for i, w := range words {
		items = append(items, sumItem(w, 1000, 10+i))
	}
	feeds.set("/t", rssOf(items...))
	ticked := &Feed{Title: "Ticked", URL: feeds.url("/t"), Summarize: true}
	seedFeed(t, db, ticked)

	runAICycle(t)

	mu.Lock()
	defer mu.Unlock()
	if most != 2 {
		t.Errorf("the API held at most %d calls at once, want 2 (summary-calls)", most)
	}
	got := articlesByFeed(t)[ticked.id]
	for _, w := range words {
		if s := got["https://e.example/"+w].Summary; s != storedSummary {
			t.Errorf("%s has s %q, want %q", w, s, storedSummary)
		}
	}
}

// Review Focus 5: a feed that self-hosts its pictures has them as asset keys
// by the time its articles are summarized (after the uploads), and a summary
// that shows the article's picture takes that key: its "s" references only
// keys of the article's own content, so the member's keys (AssetKeys of the
// content, what article_assets counts) cover it, and the store checks clean.
func TestSummaryImageUsesArticleAsset(t *testing.T) {
	db, _ := setupTestDB(t)
	allowLoopback(t)
	putTransform(t, "summary", summarizeSpec)
	api := newFakeMessages(t, func(w http.ResponseWriter, r *http.Request) {
		answer := answerSummary
		body := new(bytes.Buffer)
		_, _ = body.ReadFrom(r.Body)
		if bytes.Contains(body.Bytes(), []byte("[image i1: pic]")) {
			answer = `{"keep":false,"lead":"The main fact.","image":"i1"}`
		}
		replyMessage("end_turn", answer)(w, r)
	})
	useSummaryWith(t, api.srv.URL, nil)
	media := &Feed{Title: "Media", URL: "stub://media", Ingest: "#test-asset-stub", Summarize: true}
	seedFeed(t, db, media)
	writeCacheFile(t, globals.CacheDir, "pic.jpg", jpegBytes)
	key := contentHashKey(".jpg", sha256.Sum256([]byte(jpegBytes)))
	pub := time.Unix(1_700_000_000, 0)
	assetStubItems = []*mod.RawItem{{GUID: 7, Title: "pic", Link: "https://x.example/7", Published: &pub,
		Content: `<p>` + strings.Repeat("Words about the picture. ", 50) + `</p><p><img src="#/pic.jpg" alt="pic"></p>`}}
	t.Cleanup(func() { assetStubItems = nil })

	runAICycle(t)

	arts := articlesByFeed(t)[media.id]
	a, ok := arts["https://x.example/7"]
	if !ok {
		t.Fatalf("the article was not stored: %v", arts)
	}
	if !strings.Contains(a.Content, key) {
		t.Fatalf("the body does not reference the uploaded key %s: %q", key, a.Content)
	}
	if want := `<img src="` + key + `" alt="">`; !strings.Contains(a.Summary, want) {
		t.Errorf("s = %q, want the article's own picture, %s", a.Summary, want)
	}
	p, err := engine.Prepare(a, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(p.Keys, []string{key}) || !slices.Equal(engine.AssetKeys(a.Summary), p.Keys) {
		t.Errorf("member keys %q, summary keys %q; want both [%s]", p.Keys, engine.AssetKeys(a.Summary), key)
	}
	assertStoreClean(t)
}

// D156 (the gate slot is given back; spec §4.2, "a feed that does not summarize
// never waits on them"): a feed gives its gate slot back before its summaries,
// so a feed of the same host fetches while they run. Ticked T1 and T2 and
// unticked U share one feed server, so one host and its 2 slots (perHostConns).
// U's response waits until both ticked feeds' summary calls are in flight, and
// those calls wait until U is served: with the slots held through the
// summaries, U could never be fetched, whichever feed took a slot first, and
// the waits' bounds would run out.
func TestSummaryGivesBackGateSlot(t *testing.T) {
	db, _ := setupTestDB(t)
	allowLoopback(t)
	globals.Workers = max(globals.Workers, 3)
	putTransform(t, "summary", summarizeSpec)
	var (
		summaryIn = make(chan struct{}, 4)
		uServed   = make(chan struct{})
		served    sync.Once
		mu        sync.Mutex
		ranOut    []string
	)
	// A bound on each wait, not a synchronisation: it only turns a deadlock
	// into a failure.
	wait := func(c <-chan struct{}, what string) {
		select {
		case <-c:
		case <-time.After(5 * time.Second):
			mu.Lock()
			ranOut = append(ranOut, what)
			mu.Unlock()
		}
	}
	docs := map[string]string{
		"/t1": rssOf(sumItem("Alpha", 1000, 10)),
		"/t2": rssOf(sumItem("Beta", 1000, 11)),
		"/u":  rssOf(sumItem("Gamma", 1000, 12)),
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/u" {
			wait(summaryIn, "U waiting for the first summary call")
			wait(summaryIn, "U waiting for the second summary call")
			served.Do(func() { close(uServed) })
		}
		w.Header().Set("Content-Type", "application/rss+xml")
		io.WriteString(w, docs[r.URL.Path])
	}))
	t.Cleanup(srv.Close)
	api := newFakeMessages(t, func(w http.ResponseWriter, r *http.Request) {
		summaryIn <- struct{}{}
		wait(uServed, "a summary call waiting for U")
		summaryAnswers(w, r)
	})
	useSummaryWith(t, api.srv.URL, nil)
	t1 := &Feed{Title: "T1", URL: srv.URL + "/t1", Summarize: true}
	t2 := &Feed{Title: "T2", URL: srv.URL + "/t2", Summarize: true}
	u := &Feed{Title: "U", URL: srv.URL + "/u"}
	seedFeed(t, db, t1)
	seedFeed(t, db, t2)
	seedFeed(t, db, u)

	runAICycle(t)

	mu.Lock()
	defer mu.Unlock()
	if len(ranOut) > 0 {
		t.Errorf("waits ran out: %q; a summarizing feed kept its gate slot", ranOut)
	}
	got := articlesByFeed(t)
	if len(got[u.id]) != 1 {
		t.Errorf("U stored %d articles, want 1", len(got[u.id]))
	}
	for _, f := range []*Feed{t1, t2} {
		for link, a := range got[f.id] {
			if a.Summary != storedSummary {
				t.Errorf("%s: s = %q, want %q", link, a.Summary, storedSummary)
			}
		}
	}
}

// D157 (the worker slot is given back; spec §4.2, "a feed that does
// not summarize never waits on them"): a feed gives its worker slot back before
// its summaries too, and its write session needs none, so with every worker
// taken by feeds whose calls hang an unticked feed still fetches and commits in
// its own time. --workers 2; ticked T1 and T2 and unticked U. U's response
// waits until both ticked feeds' summary calls are in flight, and those calls
// hang until U's commit is reported. With the worker slot held through the
// summaries, the two ticked feeds would hold both workers (or U one and T1 the
// other, so T2 could never fetch), and the waits' bounds would run out.
func TestSummaryGivesBackWorkerSlot(t *testing.T) {
	db, _ := setupTestDB(t)
	allowLoopback(t)
	globals.Workers = 2
	putTransform(t, "summary", summarizeSpec)
	var (
		summaryIn = make(chan struct{}, 4)
		uDone     = make(chan struct{})
		done      sync.Once
		mu        sync.Mutex
		ranOut    []string
	)
	// A bound on each wait, not a synchronisation: it only turns a deadlock
	// into a failure.
	wait := func(c <-chan struct{}, what string) {
		select {
		case <-c:
		case <-time.After(5 * time.Second):
			mu.Lock()
			ranOut = append(ranOut, what)
			mu.Unlock()
		}
	}
	docs := map[string]string{
		"/t1": rssOf(sumItem("Alpha", 1000, 10)),
		"/t2": rssOf(sumItem("Beta", 1000, 11)),
		"/u":  rssOf(sumItem("Gamma", 1000, 12)),
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/u" {
			wait(summaryIn, "U waiting for the first summary call")
			wait(summaryIn, "U waiting for the second summary call")
		}
		w.Header().Set("Content-Type", "application/rss+xml")
		io.WriteString(w, docs[r.URL.Path])
	}))
	t.Cleanup(srv.Close)
	api := newFakeMessages(t, func(w http.ResponseWriter, r *http.Request) {
		summaryIn <- struct{}{}
		wait(uDone, "a summary call waiting for U's commit")
		summaryAnswers(w, r)
	})
	useSummaryWith(t, api.srv.URL, nil)
	t1 := &Feed{Title: "T1", URL: srv.URL + "/t1", Summarize: true}
	t2 := &Feed{Title: "T2", URL: srv.URL + "/t2", Summarize: true}
	u := &Feed{Title: "U", URL: srv.URL + "/u"}
	seedFeed(t, db, t1)
	seedFeed(t, db, t2)
	seedFeed(t, db, u)
	onFeed := func(p feedProgress) {
		if p.ID == u.id {
			done.Do(func() { close(uDone) })
		}
	}

	if _, err := (&FetchCmd{}).runFetch(ctx, newFetchClient(2), onFeed); err != nil {
		t.Fatalf("fetch cycle: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(ranOut) > 0 {
		t.Errorf("waits ran out: %q; a summarizing feed kept its worker slot", ranOut)
	}
	got := articlesByFeed(t)
	if len(got[u.id]) != 1 {
		t.Errorf("U stored %d articles, want 1", len(got[u.id]))
	}
	for _, f := range []*Feed{t1, t2} {
		if len(got[f.id]) != 1 {
			t.Errorf("%s stored %d articles, want 1", f.Title, len(got[f.id]))
		}
		for link, a := range got[f.id] {
			if a.Summary != storedSummary {
				t.Errorf("%s: s = %q, want %q", link, a.Summary, storedSummary)
			}
		}
	}
}

// D157 (the process's call slots): summary-max-calls bounds the
// calls in flight across the process, every feed's together, beside each feed's
// summary-calls. Two ticked feeds of three articles each, four calls a feed and
// two for the process: the fake API never holds more than 2 at once, and it
// does hold 2. Each call waits for a second one to be in flight (or for every
// call to have arrived), then the pair is held for a moment, and each leaves
// the count before its answer is written.
func TestSummaryProcessCallBound(t *testing.T) {
	db, _ := setupTestDB(t)
	allowLoopback(t)
	globals.Workers = max(globals.Workers, 2)
	putTransform(t, "summary", summarizeSpec)
	var (
		mu                      sync.Mutex
		cond                    = sync.NewCond(&mu)
		inFlight, most, arrived int
		gaveUp                  bool
	)
	const calls = 6
	api := newFakeMessages(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		inFlight++
		arrived++
		most = max(most, inFlight)
		cond.Broadcast()
		// A bound on the wait, not a synchronisation: an implementation that
		// never overlaps two calls fails below instead of hanging here.
		giveUp := time.AfterFunc(5*time.Second, func() {
			mu.Lock()
			defer mu.Unlock()
			gaveUp = true
			cond.Broadcast()
		})
		for inFlight < 2 && arrived < calls && !gaveUp {
			cond.Wait()
		}
		giveUp.Stop()
		mu.Unlock()
		// A detection window, not a synchronisation (as in
		// TestSummaryConcurrencyBound).
		time.Sleep(50 * time.Millisecond)
		mu.Lock()
		inFlight--
		mu.Unlock()
		summaryAnswers(w, r)
	})
	useSummaryWith(t, api.srv.URL, func(s *summaryFlags) { s.SummaryCalls, s.SummaryMaxCalls = 4, 2 })
	feeds := newAIFeeds(t)
	feeds.set("/a", rssOf(sumItem("Alpha", 1000, 10), sumItem("Beta", 1000, 11), sumItem("Gamma", 1000, 12)))
	feeds.set("/b", rssOf(sumItem("Delta", 1000, 13), sumItem("Epsilon", 1000, 14), sumItem("Zeta", 1000, 15)))
	a := &Feed{Title: "A", URL: feeds.url("/a"), Summarize: true}
	b := &Feed{Title: "B", URL: feeds.url("/b"), Summarize: true}
	seedFeed(t, db, a)
	seedFeed(t, db, b)

	runAICycle(t)

	mu.Lock()
	defer mu.Unlock()
	if most != 2 {
		t.Errorf("the API held at most %d calls at once, want 2 (summary-max-calls)", most)
	}
	for _, f := range []*Feed{a, b} {
		for link, art := range articlesByFeed(t)[f.id] {
			if art.Summary != storedSummary {
				t.Errorf("%s: s = %q, want %q", link, art.Summary, storedSummary)
			}
		}
	}
}

// D156 (the feed's time budget): a feed's summaries take a bounded time. No
// call starts once one summary-timeout has passed since the feed's first: with
// one call at a time and a 300 ms timeout, the first call runs into it, and the
// two articles after it are stored without "s", with no call, counted as
// skipped for time.
func TestSummaryFeedTimeBudget(t *testing.T) {
	db, _ := setupTestDB(t)
	allowLoopback(t)
	putTransform(t, "summary", summarizeSpec)
	api := newFakeMessages(t, func(_ http.ResponseWriter, r *http.Request) {
		<-r.Context().Done() // held until the call's timeout cuts it
	})
	useSummaryWith(t, api.srv.URL, func(s *summaryFlags) {
		s.SummaryCalls, s.SummaryTimeout = 1, 300*time.Millisecond
	})
	feeds := newAIFeeds(t)
	feeds.set("/t", rssOf(sumItem("Alpha", 1000, 10), sumItem("Beta", 1000, 11), sumItem("Gamma", 1000, 12)))
	ticked := &Feed{Title: "Ticked", URL: feeds.url("/t"), Summarize: true}
	seedFeed(t, db, ticked)
	logs := captureLogs(t)

	runAICycle(t)

	got := articlesByFeed(t)[ticked.id]
	if len(got) != 3 {
		t.Fatalf("stored %d articles, want 3", len(got))
	}
	for link, a := range got {
		if a.Summary != "" {
			t.Errorf("%s has s %q", link, a.Summary)
		}
	}
	if n, later := len(api.requests()), requestsWith(api, "Beta post")+requestsWith(api, "Gamma post"); n != 1 || later != 0 {
		t.Errorf("the API got %d calls, %d after the first; want 1, none", n, later)
	}
	if logLine(logs, `msg="feed summaries"`, "failed=1", "failed_by=timeout:1", "skipped=2", "skipped_by=time:2") == "" {
		t.Errorf("the INFO line does not count the skips for time:\n%s", logs)
	}
	if f := reopenDB(t).Feeds()[ticked.id]; f.FetchError != "" {
		t.Errorf("fetch error %q", f.FetchError)
	}
}

// D156 (the feed's breaker): summaryBreaker (3) api or timeout failures in a
// row stop the feed's calls; any other answer resets the count. One call at a
// time: two failures, a summary, three failures, and the seventh article gets
// no call.
func TestSummaryBreaker(t *testing.T) {
	db, _ := setupTestDB(t)
	allowLoopback(t)
	putTransform(t, "summary", summarizeSpec)
	failing := replyAPIError(http.StatusInternalServerError, "api_error", "boom")
	api := newFakeMessages(t, func(w http.ResponseWriter, r *http.Request) {
		body := new(bytes.Buffer)
		_, _ = body.ReadFrom(r.Body)
		if bytes.Contains(body.Bytes(), []byte("Gamma post")) || bytes.Contains(body.Bytes(), []byte("Eta post")) {
			summaryAnswers(w, r)
			return
		}
		failing(w, r)
	})
	useSummaryWith(t, api.srv.URL, func(s *summaryFlags) { s.SummaryCalls = 1 })
	words := []string{"Alpha", "Beta", "Gamma", "Delta", "Epsilon", "Zeta", "Eta"}
	var items []string
	for i, w := range words {
		items = append(items, sumItem(w, 1000, 10+i))
	}
	feeds := newAIFeeds(t)
	feeds.set("/t", rssOf(items...))
	ticked := &Feed{Title: "Ticked", URL: feeds.url("/t"), Summarize: true}
	seedFeed(t, db, ticked)
	logs := captureLogs(t)

	runAICycle(t)

	got := articlesByFeed(t)[ticked.id]
	if len(got) != len(words) {
		t.Fatalf("stored %d articles, want %d", len(got), len(words))
	}
	for _, w := range words {
		want := ""
		if w == "Gamma" {
			want = storedSummary
		}
		if s := got["https://e.example/"+w].Summary; s != want {
			t.Errorf("%s: s = %q, want %q", w, s, want)
		}
	}
	if n := requestsWith(api, "Eta post"); n != 0 {
		t.Errorf("Eta got %d calls after the breaker, want none", n)
	}
	if logLine(logs, `msg="feed summaries"`, "summarized=1", "failed=5", "failed_by=api:5", "skipped=1", "skipped_by=breaker:1") == "" {
		t.Errorf("the INFO line does not count the breaker:\n%s", logs)
	}
}

// testClock is a settable clock for summaryTrip.now: it stands still until
// the test moves it.
type testClock struct {
	mu sync.Mutex
	t  time.Time
}

func newTestClock() *testClock {
	return &testClock{t: time.Date(2026, 10, 25, 12, 0, 0, 0, time.UTC)}
}

func (c *testClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *testClock) set(d time.Duration, from time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = from.Add(d)
}

// D156: the process's breaker trips on summaryBreaker (3) struggling calls in a
// row, from any feed; an answer resets the count, and so nothing trips on two
// failures, an answer and two more; a call cut by the cancellation or failed
// before any request (signalNone) neither counts nor resets. Once tripped no
// call starts for summaryCooldown, the calls ending meanwhile are not counted,
// and after it the count starts from zero. Notes from many goroutines at once
// are race-free and count each one.
func TestSummaryTripStreak(t *testing.T) {
	clock := newTestClock()
	t0 := clock.now()
	b := newSummaryTrip()
	b.now = clock.now
	fail, answer, none := signalStruggling, signalAnswered, signalNone

	for _, s := range []apiSignal{fail, fail, answer, fail, none, fail} {
		b.note(s)
	}
	if b.tripped() {
		t.Fatal("tripped on fail, fail, answer, fail, none, fail: an answer must reset the count")
	}
	logs := captureLogs(t)
	b.note(fail)
	if !b.tripped() {
		t.Fatal("not tripped on the third failure in a row")
	}
	if logLine(logs, "level=WARN", `msg="summaries paused: the Claude API failed or timed out on the last calls in a row"`,
		"calls=3", "until=2026-10-25T12:10:00Z") == "" {
		t.Errorf("no WARN says the summaries paused and until when:\n%s", logs)
	}

	// Calls that started before the trip end while it stands: not counted,
	// and the trip is not extended.
	clock.set(5*time.Minute, t0)
	for range 5 {
		b.note(fail)
	}
	b.note(answer)
	clock.set(summaryCooldown-time.Nanosecond, t0)
	if !b.tripped() {
		t.Fatal("the breaker lifted before its cooldown")
	}
	if n := strings.Count(logs.String(), "summaries paused"); n != 1 {
		t.Errorf("%d pause WARNs, want 1: calls ending during the cooldown must not trip it again", n)
	}
	clock.set(summaryCooldown, t0)
	if b.tripped() {
		t.Fatal("still tripped once the cooldown has passed")
	}
	b.note(fail)
	b.note(fail)
	if b.tripped() {
		t.Fatal("tripped on two failures after the cooldown: the count must start from zero")
	}
	b.note(fail)
	if !b.tripped() {
		t.Fatal("not tripped on the third failure after the cooldown")
	}

	// Concurrent: summaryBreaker failures noted at once from as many
	// goroutines trip it, while others read it.
	b = newSummaryTrip()
	b.now = clock.now
	var wg sync.WaitGroup
	for range summaryBreaker {
		wg.Go(func() { b.note(fail) })
		wg.Go(func() { _ = b.tripped() })
	}
	wg.Wait()
	if !b.tripped() {
		t.Error("summaryBreaker concurrent failures did not trip the breaker")
	}
}

// signalOf: what a result says about the API. An api or timeout failure is
// struggling; any answer, a failed check or a refusal included, is an
// answer; a call cut by the cancellation, and an article that failed before
// any request, say nothing.
func TestSummarySignalOf(t *testing.T) {
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	for _, c := range []struct {
		ctx  context.Context
		res  aitx.Result
		want apiSignal
	}{
		{ctx, aitx.Result{Outcome: aitx.Failed, Reason: "api"}, signalStruggling},
		{ctx, aitx.Result{Outcome: aitx.Failed, Reason: "timeout"}, signalStruggling},
		{ctx, aitx.Result{Outcome: aitx.Rewritten}, signalAnswered},
		{ctx, aitx.Result{Outcome: aitx.Kept}, signalAnswered},
		{ctx, aitx.Result{Outcome: aitx.Failed, Reason: "refusal"}, signalAnswered},
		{ctx, aitx.Result{Outcome: aitx.Failed, Reason: "bad-answer"}, signalAnswered},
		{ctx, aitx.Result{Outcome: aitx.Failed, Reason: "too-large"}, signalNone},
		{ctx, aitx.Result{Outcome: aitx.Failed, Reason: "daily-cap"}, signalNone},
		{ctx, aitx.Result{Outcome: aitx.Failed, Reason: "config"}, signalNone},
		{cancelled, aitx.Result{Outcome: aitx.Failed, Reason: "api"}, signalNone},
	} {
		if got := signalOf(c.ctx, c.res); got != c.want {
			t.Errorf("signalOf(%v, %q) = %d, want %d", c.res.Outcome, c.res.Reason, got, c.want)
		}
	}
}

// D156 (the process breaker): an API that hangs instead of failing stops every
// feed's summaries, not only the feed that met it. Two ticked feeds of four
// articles each, one call at a time each, against an API that holds every call
// until its timeout: each feed's own breaker would let it make three calls (six
// in all), but the third timeout in a row, whichever feed's, trips the
// process's breaker, so at most one more call (the other feed's, already in
// flight) runs and both feeds skip the rest for "breaker". The clock stands
// still, so no feed's time budget runs out. The next cycle, nine minutes on,
// starts no call either; once the cooldown has passed the calls start again and
// the new articles are summarized.
func TestSummaryProcessBreaker(t *testing.T) {
	db, _ := setupTestDB(t)
	allowLoopback(t)
	globals.Workers = max(globals.Workers, 2)
	putTransform(t, "summary", summarizeSpec)
	var answer atomic.Bool
	api := newFakeMessages(t, func(w http.ResponseWriter, r *http.Request) {
		if answer.Load() {
			summaryAnswers(w, r)
			return
		}
		<-r.Context().Done() // held until the call's timeout cuts it
	})
	useSummaryWith(t, api.srv.URL, func(s *summaryFlags) {
		s.SummaryCalls, s.SummaryTimeout = 1, 300*time.Millisecond
	})
	clock := newTestClock()
	t0 := clock.now()
	procSummaryTrip.now = clock.now
	feeds := newAIFeeds(t)
	posts := func(prefix string, n int) []string {
		var out []string
		for i := range n {
			out = append(out, sumItem(fmt.Sprintf("%s%d", prefix, i), 1000, 10+i))
		}
		return out
	}
	feeds.set("/a", rssOf(posts("Alpha", 4)...))
	feeds.set("/b", rssOf(posts("Beta", 4)...))
	a := &Feed{Title: "A", URL: feeds.url("/a"), Summarize: true}
	b := &Feed{Title: "B", URL: feeds.url("/b"), Summarize: true}
	seedFeed(t, db, a)
	seedFeed(t, db, b)
	// skippedForBreaker is the feed's skipped_by=breaker count in logs' INFO
	// line, and that its failures were all timeouts.
	skippedForBreaker := func(logs *bytes.Buffer, f *Feed) int {
		t.Helper()
		line := logLine(logs, `msg="feed summaries"`, fmt.Sprintf("feed.id=%d", f.id))
		if line == "" {
			t.Fatalf("no INFO line for feed %d:\n%s", f.id, logs)
		}
		var n int
		if i := strings.Index(line, "skipped_by=breaker:"); i >= 0 {
			fmt.Sscanf(line[i+len("skipped_by=breaker:"):], "%d", &n)
		}
		if strings.Contains(line, "failed_by=") && !strings.Contains(line, "failed_by=timeout:") {
			t.Errorf("feed %d failed for another reason than the timeout: %s", f.id, line)
		}
		return n
	}

	logs := captureLogs(t)
	runAICycle(t)

	calls := len(api.requests())
	if calls < summaryBreaker || calls > summaryBreaker+1 {
		t.Errorf("the API got %d calls, want %d or %d: the trip stops both feeds (each feed's own breaker would allow 6)",
			calls, summaryBreaker, summaryBreaker+1)
	}
	sa, sb := skippedForBreaker(logs, a), skippedForBreaker(logs, b)
	if sa == 0 || sb == 0 || sa+sb != 8-calls {
		t.Errorf("skipped for breaker: A %d, B %d; want each at least 1 and %d in all", sa, sb, 8-calls)
	}
	if n := strings.Count(logs.String(), `msg="summaries paused`); n != 1 {
		t.Errorf("%d pause WARNs, want 1:\n%s", n, logs)
	}
	for _, arts := range articlesByFeed(t) {
		for link, art := range arts {
			if art.Summary != "" {
				t.Errorf("%s has s %q", link, art.Summary)
			}
		}
	}

	// The next cycle, inside the cooldown: no call, the new articles skipped.
	clock.set(9*time.Minute, t0)
	feeds.set("/a", rssOf(append(posts("Alpha", 4), sumItem("Gamma", 1000, 20))...))
	feeds.set("/b", rssOf(append(posts("Beta", 4), sumItem("Delta", 1000, 21))...))
	logs = captureLogs(t)
	runAICycle(t)
	if n := len(api.requests()); n != calls {
		t.Errorf("the API got %d calls inside the cooldown, want none", n-calls)
	}
	for _, f := range []*Feed{a, b} {
		if logLine(logs, `msg="feed summaries"`, fmt.Sprintf("feed.id=%d", f.id), "summarized=0", "failed=0",
			"skipped=1", "skipped_by=breaker:1") == "" {
			t.Errorf("feed %d: no INFO line skips its new article for breaker:\n%s", f.id, logs)
		}
	}

	// Once the cooldown has passed the calls start again.
	clock.set(summaryCooldown, t0)
	answer.Store(true)
	feeds.set("/a", rssOf(append(posts("Alpha", 4), sumItem("Gamma", 1000, 20), sumItem("Epsilon", 1000, 22))...))
	feeds.set("/b", rssOf(append(posts("Beta", 4), sumItem("Delta", 1000, 21), sumItem("Zeta", 1000, 23))...))
	runAICycle(t)
	if n := len(api.requests()) - calls; n != 2 {
		t.Errorf("the API got %d calls after the cooldown, want 2", n)
	}
	got := articlesByFeed(t)
	if s := got[a.id]["https://e.example/Epsilon"].Summary; s != storedSummary {
		t.Errorf("Epsilon: s = %q, want %q", s, storedSummary)
	}
	if s := got[b.id]["https://e.example/Zeta"].Summary; s != storedSummary {
		t.Errorf("Zeta: s = %q, want %q", s, storedSummary)
	}
}

// D157 (the summary cache): a record a guard discards after its
// summaries were paid for does not pay again. While the ticked feed's one
// call runs, another writer commits the feed first (a CLI drr fetch, here an
// edit of its fetch state), so applyFetched discards the cycle's record. The
// next cycle fetches the same article again, finds its summary in the
// process's cache (the same feed, GUID, content and transform), makes no
// call and stores it, counted as cached.
func TestSummaryCacheReusesDiscardedRecord(t *testing.T) {
	db, _ := setupTestDB(t)
	allowLoopback(t)
	putTransform(t, "summary", summarizeSpec)
	feeds := newAIFeeds(t)
	feeds.set("/t", rssOf(sumItem("Alpha", 1000, 10)))
	ticked := &Feed{Title: "Ticked", URL: feeds.url("/t"), Summarize: true}
	seedFeed(t, db, ticked)
	var peer sync.Once
	api := newFakeMessages(t, func(w http.ResponseWriter, r *http.Request) {
		peer.Do(func() { editFeed(t, ticked.id, func(f *Feed) { f.ETag = `"peer"` }) })
		summaryAnswers(w, r)
	})
	useSummaryWith(t, api.srv.URL, nil)
	logs := captureLogs(t)

	runAICycle(t)
	if !strings.Contains(logs.String(), "another fetch advanced this feed during the fan-out") {
		t.Fatalf("the first cycle's record was not discarded:\n%s", logs)
	}
	if got := articlesByFeed(t)[ticked.id]; len(got) != 0 {
		t.Fatalf("the discarded record stored %d articles", len(got))
	}
	if n := len(api.requests()); n != 1 {
		t.Fatalf("the API got %d calls in the first cycle, want 1", n)
	}

	logs.Reset()
	runAICycle(t)

	if s := articlesByFeed(t)[ticked.id]["https://e.example/Alpha"].Summary; s != storedSummary {
		t.Errorf("the refetched article has s %q, want the cached %q", s, storedSummary)
	}
	if n := len(api.requests()); n != 1 {
		t.Errorf("the API got %d calls in all, want 1: the refetch costs none", n)
	}
	if logLine(logs, `msg="feed summaries"`, "summarized=0", "failed=0", "cached=1") == "" {
		t.Errorf("the INFO line does not count the cached summary:\n%s", logs)
	}
}

// D157: the summary cache keeps an entry for
// summaryCacheTTL (2 h) and at most summaryCacheMax (2,000) entries, the
// oldest evicted first; the same GUID hash of another feed is another
// entry.
func TestSummaryCacheBounds(t *testing.T) {
	clock := newTestClock()
	t0 := clock.now()
	c := newSummaryCache()
	c.now = clock.now
	c.put(summaryKey{feed: 0, guid: 7}, "zero")
	c.put(summaryKey{feed: 1, guid: 7}, "one")
	for k, want := range map[summaryKey]string{{feed: 0, guid: 7}: "zero", {feed: 1, guid: 7}: "one"} {
		if got, ok := c.get(k); !ok || got != want {
			t.Errorf("get(%v) = %q, %v; want %q", k, got, ok, want)
		}
	}
	if _, ok := c.get(summaryKey{feed: 2, guid: 7}); ok {
		t.Error("a key never put is found")
	}
	clock.set(summaryCacheTTL-time.Nanosecond, t0)
	if _, ok := c.get(summaryKey{feed: 0, guid: 7}); !ok {
		t.Error("an entry is gone before its TTL")
	}
	clock.set(summaryCacheTTL, t0)
	if _, ok := c.get(summaryKey{feed: 0, guid: 7}); ok {
		t.Error("an entry is found once its TTL has passed")
	}

	c = newSummaryCache()
	c.now = clock.now
	for i := range summaryCacheMax + 1 {
		c.put(summaryKey{feed: 3, guid: uint32(i)}, fmt.Sprint(i))
	}
	if _, ok := c.get(summaryKey{feed: 3, guid: 0}); ok {
		t.Error("the oldest entry was kept past summaryCacheMax")
	}
	for _, i := range []int{1, summaryCacheMax} {
		if got, ok := c.get(summaryKey{feed: 3, guid: uint32(i)}); !ok || got != fmt.Sprint(i) {
			t.Errorf("entry %d: %q, %v; want kept", i, got, ok)
		}
	}
	if n := c.len(); n != summaryCacheMax {
		t.Errorf("the cache holds %d entries, want %d", n, summaryCacheMax)
	}
}

// D157 (the summary cache): a cached card is reused only for the
// same article sent the same, under the same transform. The same item again
// is a hit with no call; the same GUID with changed content is a miss and a
// new call, and so is the unchanged item once the summary transform's spec is
// edited. Each is a key of its own: the first card still answers the first
// content under the first spec.
func TestSummaryCacheKeyHoldsContentAndTransform(t *testing.T) {
	var calls atomic.Int32
	orig := summaryCall
	summaryCall = func(_ *aitx.Engine, _ context.Context, _ *aitx.Transform, _, content string) aitx.Result {
		n := calls.Add(1)
		return aitx.Result{Outcome: aitx.Rewritten, Content: fmt.Sprintf("<p>card %d, %d bytes</p>", n, len(content))}
	}
	t.Cleanup(func() { summaryCall = orig })
	parse := func(spec string) *aitx.Transform {
		t.Helper()
		tr, err := aitx.Parse(summaryTransform, []byte(spec))
		if err != nil {
			t.Fatal(err)
		}
		return tr
	}
	cache := newSummaryCache()
	v1 := &summaryRun{trip: newSummaryTrip(), cache: cache, transform: parse(summarizeSpec), calls: 1}
	v2 := &summaryRun{trip: newSummaryTrip(), cache: cache, calls: 1,
		transform: parse(strings.Replace(summarizeSpec, "Summarize the article.", "Summarize the article briefly.", 1))}
	feed := &Feed{id: 4}
	body := "<p>" + strings.Repeat("word ", 40) + "</p>"
	edited := "<p>" + strings.Repeat("word ", 41) + "</p>"
	for _, c := range []struct {
		name    string
		run     *summaryRun
		content string
		calls   int32 // the calls in all, after the step
		want    string
	}{
		{"first fetch", v1, body, 1, "<p>card 1, 207 bytes</p>"},
		{"unchanged refetch", v1, body, 1, "<p>card 1, 207 bytes</p>"},
		{"same GUID, changed content", v1, edited, 2, "<p>card 2, 212 bytes</p>"},
		{"edited transform", v2, body, 3, "<p>card 3, 207 bytes</p>"},
		{"edited transform, refetch", v2, body, 3, "<p>card 3, 207 bytes</p>"},
		{"first spec and content again", v1, body, 3, "<p>card 1, 207 bytes</p>"},
	} {
		it := &Item{Feed: feed, guid: 9, Title: "Alpha post", Link: "https://example.com/a", Content: c.content}
		st := c.run.summarize(t.Context(), feed, []*Item{it})
		if n := calls.Load(); n != c.calls || it.Summary != c.want {
			t.Errorf("%s: %d calls in all, summary %q (cached %d); want %d, %q", c.name, n, it.Summary, st.cached, c.calls, c.want)
		}
	}
	if n := cache.len(); n != 3 {
		t.Errorf("the cache holds %d entries, want 3", n)
	}
}

// A panic in a summary call costs that article's summary, never the process
// or the fetch (D125's rule for a step's panic): the worker recovers it, logs
// it at ERROR with its stack, counts it and goes on to the next article.
func TestSummaryCallPanicRecovered(t *testing.T) {
	db, _ := setupTestDB(t)
	allowLoopback(t)
	putTransform(t, "summary", summarizeSpec)
	api := newFakeMessages(t, summaryAnswers)
	useSummaryWith(t, api.srv.URL, func(s *summaryFlags) { s.SummaryCalls = 1 })
	orig := summaryCall
	summaryCall = func(e *aitx.Engine, ctx context.Context, tr *aitx.Transform, title, content string) aitx.Result {
		if strings.HasPrefix(title, "Beta") {
			panic("summary stub")
		}
		return orig(e, ctx, tr, title, content)
	}
	t.Cleanup(func() { summaryCall = orig })
	feeds := newAIFeeds(t)
	feeds.set("/t", rssOf(sumItem("Alpha", 1000, 10), sumItem("Beta", 1000, 11), sumItem("Gamma", 1000, 12)))
	ticked := &Feed{Title: "Ticked", URL: feeds.url("/t"), Summarize: true}
	seedFeed(t, db, ticked)
	logs := captureLogs(t)

	runAICycle(t)

	got := articlesByFeed(t)[ticked.id]
	for w, want := range map[string]string{"Alpha": storedSummary, "Beta": "", "Gamma": storedSummary} {
		if s := got["https://e.example/"+w].Summary; s != want {
			t.Errorf("%s: s = %q, want %q", w, s, want)
		}
	}
	if logLine(logs, "level=ERROR", `msg="article summary panicked; recovered"`, "link=https://e.example/Beta",
		"panic=\"summary stub\"", "stack=") == "" {
		t.Errorf("no ERROR names the panic, the article and the stack:\n%s", logs)
	}
	if logLine(logs, `msg="feed summaries"`, "summarized=2", "failed=1", "failed_by=panic:1") == "" {
		t.Errorf("the INFO line does not count the panic:\n%s", logs)
	}
	if f := reopenDB(t).Feeds()[ticked.id]; f.FetchError != "" || f.Total != 3 {
		t.Errorf("feed: error %q, %d articles; want a clean fetch of 3", f.FetchError, f.Total)
	}
}

// A panic in the summaries outside a call (here the plain-text render that
// finds the short articles) is recovered around the whole feed's summaries:
// its articles are stored without "s", the fetch does not fail, and the ERROR
// names the feed and the stack.
func TestSummaryPanicOutsideCallsRecovered(t *testing.T) {
	db, _ := setupTestDB(t)
	allowLoopback(t)
	putTransform(t, "summary", summarizeSpec)
	api := newFakeMessages(t, summaryAnswers)
	useSummaryWith(t, api.srv.URL, nil)
	orig := summaryText
	summaryText = func(string, int) (string, bool) { panic("text stub") }
	t.Cleanup(func() { summaryText = orig })
	feeds := newAIFeeds(t)
	feeds.set("/t", rssOf(sumItem("Alpha", 1000, 10), sumItem("Beta", 1000, 11)))
	ticked := &Feed{Title: "Ticked", URL: feeds.url("/t"), Summarize: true}
	seedFeed(t, db, ticked)
	logs := captureLogs(t)

	runAICycle(t)

	got := articlesByFeed(t)[ticked.id]
	if len(got) != 2 {
		t.Fatalf("stored %d articles, want 2", len(got))
	}
	for link, a := range got {
		if a.Summary != "" {
			t.Errorf("%s has s %q", link, a.Summary)
		}
	}
	if n := len(api.requests()); n != 0 {
		t.Errorf("the API got %d calls, want none", n)
	}
	if logLine(logs, "level=ERROR", `msg="feed summaries panicked; its articles are stored as they are"`,
		fmt.Sprintf("feed.id=%d", ticked.id), "panic=\"text stub\"", "stack=") == "" {
		t.Errorf("no ERROR names the feed's panic and its stack:\n%s", logs)
	}
	if f := reopenDB(t).Feeds()[ticked.id]; f.FetchError != "" || f.FailStreak != 0 {
		t.Errorf("feed: error %q, streak %d; want a clean fetch", f.FetchError, f.FailStreak)
	}
}

// D157: a feed whose summaries are stopped (here: its breaker
// stands) lets its callers exit without a turn on the process's call
// semaphore. Another feed holds every slot for the whole test, so a caller
// that waited for one would hang; a feed with its queue used up is the same
// path (wanted is false once next == len(queue)).
func TestSummaryStoppedFeedTakesNoSlot(t *testing.T) {
	trip := newSummaryTrip()
	for range summaryBreaker {
		trip.note(signalStruggling)
	}
	slots := make(chan struct{}, 1)
	slots <- struct{}{} // held by another feed
	r := &summaryRun{trip: trip, slots: slots, transform: &aitx.Transform{}, calls: 3, minChars: 1}
	items := []*Item{
		{Title: "a", Link: "https://example.com/a", Content: "<p>" + strings.Repeat("word ", 40) + "</p>"},
		{Title: "b", Link: "https://example.com/b", Content: "<p>" + strings.Repeat("text ", 40) + "</p>"},
	}
	done := make(chan summaryStats, 1)
	go func() { done <- r.summarize(t.Context(), 1, items) }()
	select {
	case st := <-done:
		if st.skipped["breaker"] != 2 {
			t.Errorf("skipped = %v, want 2 for the breaker", st.skipped)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a stopped feed waited for a process call slot")
	}
}

// D157 (a call holds a slot): a caller the pre-slot check turned
// away never starts a call, even when the checks would pass a moment later.
// The process's breaker stands at the check and its pause ends right after:
// the clock reads the paused time for the check's two readings (its own and
// the breaker's) and the cooldown's end from then on. Another feed holds the
// only process slot for the whole test, so a call that started anyway ran
// with no slot held, past summary-max-calls; the stub then cancels the run,
// so such a caller's later wait for a slot ends. Run before the fix, the
// check's "no" was forgotten, take found the pause over and handed out the
// article, and the stub was called.
func TestSummaryTurnedAwayCallerStartsNoCall(t *testing.T) {
	trip := newSummaryTrip()
	clock := newTestClock()
	t0 := clock.now()
	trip.now = clock.now
	for range summaryBreaker {
		trip.note(signalStruggling)
	}
	var reads atomic.Int32
	trip.now = func() time.Time {
		if reads.Add(1) <= 2 {
			return t0
		}
		return t0.Add(summaryCooldown)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var calls atomic.Int32
	orig := summaryCall
	summaryCall = func(*aitx.Engine, context.Context, *aitx.Transform, string, string) aitx.Result {
		calls.Add(1)
		cancel()
		return aitx.Result{Outcome: aitx.Kept}
	}
	t.Cleanup(func() { summaryCall = orig })
	slots := make(chan struct{}, 1)
	slots <- struct{}{} // held by another feed
	r := &summaryRun{trip: trip, slots: slots, transform: &aitx.Transform{}, calls: 1}
	items := []*Item{
		{Title: "a", Link: "https://example.com/a", Content: "<p>" + strings.Repeat("word ", 40) + "</p>"},
		{Title: "b", Link: "https://example.com/b", Content: "<p>" + strings.Repeat("text ", 40) + "</p>"},
	}
	done := make(chan summaryStats, 1)
	go func() { done <- r.summarize(ctx, 1, items) }()
	select {
	case st := <-done:
		if n := calls.Load(); n != 0 {
			t.Fatalf("%d calls started with every process slot held, want none", n)
		}
		if st.skipped["breaker"] != 2 {
			t.Errorf("skipped = %v, want 2 for the breaker", st.skipped)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("summarize did not return")
	}
}
