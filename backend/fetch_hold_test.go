package main

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"drr/ingest"
	"drr/internal/jsonx"
	"drr/mod"
)

// D186: in drr serve's scheduled cycles (a FetchCmd with a hold
// budget) an item whose #readability page fetch failed for a reason that may
// pass is held: not stored, not remembered, the Watermark kept at or below
// it and the prior validators kept, so the next cycle takes it in again; the
// budget runs out into the fallback. Whole cycles through fetchLoop over
// real SQLite, against a site of real httptest servers.

// holdSite serves /feed, an RSS of the posts it shows with an ETag and a
// Last-Modified per distinct copy, answering 304 to the copy's own ETag, and
// /page/<name>, each post's article page, answering the status set for it
// (200 by default). /old serves the same RSS until moved, then an HTML page
// whose alternate link is /feed, for auto-discovery.
type holdSite struct {
	srv      *httptest.Server
	mu       sync.Mutex
	items    map[string]string // each post's RSS item, by name
	shown    []string          // the posts /feed serves, in order
	pages    map[string]string // each post's article page, by name
	status   map[string]int
	versions map[string]int // each distinct copy's index, by ETag
	asked    []validators   // per /feed request: the validators it carried
	pageHits map[string]int
	moved    bool // /old serves the HTML page
}

// validators are a request's If-None-Match and If-Modified-Since.
type validators struct{ etag, lastModified string }

func newHoldSite(t *testing.T) *holdSite {
	t.Helper()
	s := &holdSite{items: map[string]string{}, pages: map[string]string{}, status: map[string]int{}, versions: map[string]int{}, pageHits: map[string]int{}}
	s.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		switch name, ok := strings.CutPrefix(r.URL.Path, "/page/"); {
		case ok:
			s.pageHits[name]++
			page, known := s.pages[name]
			if code := s.status[name]; !known || (code != 0 && code != http.StatusOK) {
				http.Error(w, "x", cmp.Or(code, http.StatusNotFound))
				return
			}
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			io.WriteString(w, page)
		case r.URL.Path == "/old" && s.moved:
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			io.WriteString(w, `<html><head><link rel="alternate" type="application/rss+xml" href="/feed"></head><body>Home</body></html>`)
		case r.URL.Path == "/feed" || r.URL.Path == "/old":
			var posts []string
			for _, name := range s.shown {
				posts = append(posts, s.items[name])
			}
			doc := rssOf(posts...)
			sum := sha256.Sum256([]byte(doc))
			etag := `"` + hex.EncodeToString(sum[:8]) + `"`
			v, seen := s.versions[etag]
			if !seen {
				v = len(s.versions)
				s.versions[etag] = v
			}
			inm := r.Header.Get("If-None-Match")
			s.asked = append(s.asked, validators{inm, r.Header.Get("If-Modified-Since")})
			w.Header().Set("ETag", etag)
			w.Header().Set("Last-Modified", time.Unix(1_700_000_000+int64(v)*3600, 0).UTC().Format(http.TimeFormat))
			if inm == etag {
				w.WriteHeader(http.StatusNotModified)
				return
			}
			w.Header().Set("Content-Type", "application/rss+xml")
			fmt.Fprint(w, doc)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(s.srv.Close)
	return s
}

// holdPage is post name's article page.
func holdPage(name string) string {
	return `<html><head><title>` + name + `</title></head><body><nav><a href="/">Home</a></nav><article><h1>` + name + `</h1>` +
		`<p>The full story of ` + name + ` starts here, with enough words in the first paragraph for the reader to take it in.</p>` +
		`<p>The second paragraph of the story of ` + name + ` goes on to say what happened next and why it matters to anyone.</p>` +
		`<p>The third paragraph ends the story of ` + name + ` with a short note on what comes after this and where to read more.</p>` +
		`</article></body></html>`
}

// post adds an item named name, dated pub, linking to its page, to the
// posts the feed shows.
func (s *holdSite) post(name string, pub time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pages[name] = holdPage(name)
	s.items[name] = fmt.Sprintf(`<item><title>%s</title><link>%s/page/%s</link><guid>%s</guid><pubDate>%s</pubDate><description>&lt;p&gt;Teaser of %s&lt;/p&gt;</description></item>`,
		name, s.srv.URL, name, name, pub.UTC().Format(time.RFC1123Z), name)
	s.shown = append(s.shown, name)
}

// postDateless adds an item named name with no date.
func (s *holdSite) postDateless(name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pages[name] = holdPage(name)
	s.items[name] = fmt.Sprintf(`<item><title>%s</title><link>%s/page/%s</link><guid>%s</guid><description>&lt;p&gt;Teaser of %s&lt;/p&gt;</description></item>`,
		name, s.srv.URL, name, name, name)
	s.shown = append(s.shown, name)
}

// show makes the feed serve exactly these posts, in this order.
func (s *holdSite) show(names ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.shown = names
}

func (s *holdSite) setStatus(name string, code int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.status[name] = code
}

func (s *holdSite) hits(name string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.pageHits[name]
}

// feedRequests says, per /feed request, whether it carried If-None-Match.
func (s *holdSite) feedRequests() []bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]bool, len(s.asked))
	for k, v := range s.asked {
		out[k] = v.etag != ""
	}
	return out
}

// lastAsked is the validators the last /feed request carried.
func (s *holdSite) lastAsked() validators {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.asked[len(s.asked)-1]
}

// newHoldFeed seeds a #readability feed against a fresh site.
func newHoldFeed(t *testing.T, f *Feed) *holdSite {
	t.Helper()
	db, _ := setupTestDB(t)
	allowLoopback(t)
	s := newHoldSite(t)
	f.Title, f.URL = "Site", s.srv.URL+"/feed"
	if f.Pipe == nil {
		f.Pipe = []string{"#readability", "#default"}
	}
	seedFeed(t, db, f)
	return s
}

// holdCycle runs one whole cycle as drr serve's loop does, under budget b;
// a nil b is any other cycle's, which holds nothing.
func holdCycle(t *testing.T, b *holdBudget) {
	t.Helper()
	if err := (&FetchCmd{holds: b}).fetchLoop(ctx, newFetchClient(1)); err != nil {
		t.Fatalf("fetchLoop: %v", err)
	}
}

// storedContent is the feed's stored content by post name.
func storedContent(t *testing.T, f *Feed) map[string]string {
	t.Helper()
	out := map[string]string{}
	for link, a := range articlesByFeed(t)[f.id] {
		out[link[strings.LastIndex(link, "/")+1:]] = a.Content
	}
	return out
}

func isWhole(content, name string) bool {
	return strings.Contains(content, "full story of "+name) && !strings.Contains(content, "Teaser")
}

func isTeaser(content, name string) bool {
	return strings.Contains(content, "Teaser of "+name) && !strings.Contains(content, "full story")
}

// A 503 holds the post: nothing of it is stored or remembered, and the next
// cycle stores it whole.
func TestHeldPostIsStoredWholeNextCycle(t *testing.T) {
	f := &Feed{}
	site := newHoldFeed(t, f)
	site.post("a", time.Now().Add(-time.Hour))
	site.setStatus("a", http.StatusServiceUnavailable)
	b := newHoldBudget()

	holdCycle(t, b)
	if got := storedContent(t, f); len(got) != 0 {
		t.Fatalf("cycle 1 stored %v, want the post held", got)
	}
	if _, ok := seenDays(t, f)[ingest.Hash("a")]; ok {
		t.Error("the held post has a seen row: the next fetch would skip it")
	}
	live := liveFeed(t, f)
	if live.ETag != "" || live.LastModified != "" || live.LastOK == 0 || live.FetchError != "" {
		t.Errorf("after the hold: validators %q %q, last_ok %d, error %q; want the prior ones (none) and a good fetch", live.ETag, live.LastModified, live.LastOK, live.FetchError)
	}

	site.setStatus("a", http.StatusOK)
	holdCycle(t, b)
	if got := storedContent(t, f); len(got) != 1 || !isWhole(got["a"], "a") {
		t.Errorf("cycle 2 stored %v, want a whole", got)
	}
	if _, ok := seenDays(t, f)[ingest.Hash("a")]; !ok {
		t.Error("the stored post has no seen row")
	}
}

// A selector whose match holds neither text nor media (a page whose story
// has not filled its container yet) is no article, which may pass: the post
// is held, not stored as an empty container, and the next cycle stores it
// whole (D182, D186).
func TestBlankSelectorMatchIsHeld(t *testing.T) {
	f := &Feed{Pipe: []string{"#readability selector=article", "#default"}}
	site := newHoldFeed(t, f)
	site.post("a", time.Now().Add(-time.Hour))
	site.mu.Lock()
	site.pages["a"] = "<html><head><title>a</title></head><body><nav><a href=\"/\">Home</a></nav><article>\n  \n</article></body></html>"
	site.mu.Unlock()
	b := newHoldBudget()

	holdCycle(t, b)
	if got := storedContent(t, f); len(got) != 0 {
		t.Fatalf("cycle 1 stored %q, want the post held", got)
	}
	if _, ok := seenDays(t, f)[ingest.Hash("a")]; ok {
		t.Error("the held post has a seen row: the next fetch would skip it")
	}

	site.mu.Lock()
	site.pages["a"] = holdPage("a")
	site.mu.Unlock()
	holdCycle(t, b)
	if got := storedContent(t, f); len(got) != 1 || !isWhole(got["a"], "a") {
		t.Errorf("cycle 2 stored %q, want a whole", got)
	}
}

// Three holds, then the fallback: the fourth cycle stores the teaser.
func TestHoldBudgetRunsOutIntoTheFallback(t *testing.T) {
	f := &Feed{}
	site := newHoldFeed(t, f)
	site.post("a", time.Now().Add(-time.Hour))
	site.setStatus("a", http.StatusBadGateway)
	b := newHoldBudget()

	for n := 1; n <= holdMax; n++ {
		holdCycle(t, b)
		if got := articleTotal(t); got != 0 {
			t.Fatalf("cycle %d stored %d articles, want the post held", n, got)
		}
	}
	holdCycle(t, b)
	if got := storedContent(t, f); len(got) != 1 || !isTeaser(got["a"], "a") {
		t.Errorf("cycle %d stored %v, want a's teaser", holdMax+1, got)
	}
	if got := site.hits("a"); got != holdMax+1 {
		t.Errorf("page requests = %d, want %d", got, holdMax+1)
	}
	holdCycle(t, b)
	if got := articleTotal(t); got != 1 {
		t.Errorf("articleTotal = %d after one more cycle, want 1", got)
	}
}

// A page's own answer is not held: a 404 stores the teaser at once, as do
// a cycle with no budget (the CLI's, MCP's, the reader's button) and a
// budget-less cycle facing a 503.
func TestFallbackIsStoredAtOnceWithoutAHold(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		budget bool
	}{
		{"404 under a budget", http.StatusNotFound, true},
		{"410 under a budget", http.StatusGone, true},
		{"503 with no budget", http.StatusServiceUnavailable, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &Feed{}
			site := newHoldFeed(t, f)
			site.post("a", time.Now().Add(-time.Hour))
			site.setStatus("a", tc.status)
			var b *holdBudget
			if tc.budget {
				b = newHoldBudget()
			}
			holdCycle(t, b)
			if got := storedContent(t, f); len(got) != 1 || !isTeaser(got["a"], "a") {
				t.Errorf("stored %v, want a's teaser", got)
			}
		})
	}
}

// The site answers 304 to its own ETag: a cycle that held a post saves none
// of the response's validators and keeps the prior ones, none on a first
// fetch, so the next one asks unconditionally and gets the post again.
func TestHeldPostSurvivesTheValidators(t *testing.T) {
	f := &Feed{}
	site := newHoldFeed(t, f)
	site.post("a", time.Now().Add(-time.Hour))
	site.setStatus("a", http.StatusTooManyRequests)
	b := newHoldBudget()

	holdCycle(t, b)
	site.setStatus("a", http.StatusOK)
	holdCycle(t, b)
	if got := storedContent(t, f); len(got) != 1 || !isWhole(got["a"], "a") {
		t.Errorf("cycle 2 stored %v, want a whole", got)
	}
	holdCycle(t, b) // nothing held: the validators are kept, and the site 304s
	if got := site.feedRequests(); len(got) != 3 || got[0] || got[1] || !got[2] {
		t.Errorf("conditional feed requests = %v, want [false false true]", got)
	}
	if got := articleTotal(t); got != 1 {
		t.Errorf("articleTotal = %d, want 1", got)
	}
}

// A held post never lets the Watermark pass it: a newer post stored beside
// it would otherwise put it below the Watermark, where a pool-off feed never
// looks and a pool-on feed, on its first day, does not yet (D185's
// oldest-row bound). The Watermark is the newest post stored beside it,
// capped at the held post's pub; pool off, one second past that post, since
// the window is that feed's only memory and must not reach a stored post, so
// only a post dated strictly after every other one is offered a hold there:
// one older than another, or at the same second, stores its fallback.
func TestHeldPostKeepsTheWatermarkAtItsPub(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	for _, tc := range []struct {
		name string
		dd   int
		a, h time.Time // the pubs of the post that reads and the one that fails
		held bool
	}{
		{"pool on, failing post older", 0, now.Add(-time.Hour), now.Add(-2 * time.Hour), true},
		{"pool on, failing post newest", 0, now.Add(-2 * time.Hour), now.Add(-time.Hour), true},
		{"pool off, failing post newest", dedupDisabled, now.Add(-2 * time.Hour), now.Add(-time.Hour), true},
		{"pool off, failing post older", dedupDisabled, now.Add(-time.Hour), now.Add(-2 * time.Hour), false},
		{"pool off, failing post at another's pub", dedupDisabled, now.Add(-time.Hour), now.Add(-time.Hour), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &Feed{DedupDays: tc.dd}
			site := newHoldFeed(t, f)
			site.post("a", tc.a)
			site.post("h", tc.h)
			site.setStatus("h", http.StatusInternalServerError)
			b := newHoldBudget()

			holdCycle(t, b)
			got := storedContent(t, f)
			watermark := max(tc.a.Unix(), tc.h.Unix())
			if tc.held {
				past := tc.a.Unix()
				if tc.dd == dedupDisabled {
					past++
				}
				watermark = min(tc.h.Unix(), past)
				if len(got) != 1 || !isWhole(got["a"], "a") {
					t.Fatalf("cycle 1 stored %v, want a alone", got)
				}
			} else if len(got) != 2 || !isWhole(got["a"], "a") || !isTeaser(got["h"], "h") {
				t.Fatalf("cycle 1 stored %v, want a whole and h's teaser", got)
			}
			if got := liveFeed(t, f).Watermark; got != watermark {
				t.Errorf("Watermark = %d, want %d", got, watermark)
			}
			site.setStatus("h", http.StatusOK)
			holdCycle(t, b)
			if got := storedContent(t, f); len(got) != 2 || isWhole(got["h"], "h") != tc.held {
				t.Errorf("cycle 2 stored %v, want a, and h whole only if it was held", got)
			}
			holdCycle(t, b)
			if got := articleTotal(t); got != 2 {
				t.Errorf("articleTotal = %d after a third cycle, want 2", got)
			}
		})
	}
}

// A pool-off feed's window is its only memory, so a hold must not lower the
// Watermark below a post stored beside it: a stale copy of the feed without
// that post would then pass the stale-response guard and become the window,
// and the fresh copy after it would store the post again.
func TestPoolOffHoldSurvivesAStaleCopy(t *testing.T) {
	f := &Feed{DedupDays: dedupDisabled}
	site := newHoldFeed(t, f)
	now := time.Now()
	site.post("x", now.Add(-time.Hour))
	site.post("h", now.Add(-2*time.Hour))
	site.setStatus("h", http.StatusServiceUnavailable)
	b := newHoldBudget()

	holdCycle(t, b) // x whole; h, older than x, is offered no hold
	site.setStatus("h", http.StatusOK)
	site.show("h") // a stale copy without x
	holdCycle(t, b)
	site.show("x", "h") // the fresh copy
	holdCycle(t, b)
	if got := articleTotal(t); got != 2 {
		t.Errorf("articleTotal = %d, want 2: x stored once", got)
	}
}

// The re-review's sequence (D186): pool off, the newest post h
// fails at every fetch until the last, and a copy without the stored post x
// comes between, so x leaves the window. The Watermark sits one second past
// x, so the fresh copy's x is skipped: three articles, as without a hold.
// Stored beside the hold or in an earlier fetch with nothing stored beside
// the hold, x is below the Watermark either way.
func TestPoolOffHoldAcrossACopyWithoutAStoredPost(t *testing.T) {
	for _, before := range []bool{false, true} {
		name := "stored beside the hold"
		if before {
			name = "stored in an earlier fetch"
		}
		t.Run(name, func(t *testing.T) {
			f := &Feed{DedupDays: dedupDisabled}
			site := newHoldFeed(t, f)
			now := time.Now()
			b := newHoldBudget()
			site.post("x", now.Add(-2*time.Hour))
			site.post("w", now.Add(-3*time.Hour))
			if before {
				holdCycle(t, b) // x and w whole, the Watermark x's pub
			}
			site.post("h", now.Add(-time.Hour))
			site.setStatus("h", http.StatusServiceUnavailable)

			holdCycle(t, b) // h held; x and w stored (now or before)
			if got := storedContent(t, f); len(got) != 2 {
				t.Fatalf("stored %v, want x and w, h held", got)
			}
			if got, want := liveFeed(t, f).Watermark, now.Add(-2*time.Hour).Unix()+1; got != want {
				t.Errorf("Watermark = %d, want %d: one second past x", got, want)
			}
			site.show("h", "w") // a copy without x; h fails again: held
			holdCycle(t, b)
			site.setStatus("h", http.StatusOK)
			site.show("h", "x", "w")
			holdCycle(t, b)
			got := storedContent(t, f)
			if n := articleTotal(t); n != 3 || !isWhole(got["h"], "h") {
				t.Errorf("articleTotal = %d, stored %v; want 3 with h whole: x stored once", n, got)
			}
		})
	}
}

// Pool on, a hold sets the Watermark to the newest stored post, not past it
// (D186): that post keeps its own seen row. A dateless post held
// for three cycles leaves the Watermark at x's pub each time, and a post
// that comes later dated at x's second is stored, as without a hold.
func TestPoolOnDatelessHoldKeepsTheWatermark(t *testing.T) {
	f := &Feed{}
	site := newHoldFeed(t, f)
	x := time.Now().Add(-time.Hour).Truncate(time.Second)
	b := newHoldBudget()
	site.post("x", x)
	holdCycle(t, b)
	site.postDateless("d")
	site.setStatus("d", http.StatusServiceUnavailable)
	for n := 1; n <= holdMax; n++ {
		holdCycle(t, b)
		if got := liveFeed(t, f).Watermark; got != x.Unix() {
			t.Fatalf("after hold %d: Watermark = %d, want x's pub %d", n, got, x.Unix())
		}
	}
	if got := articleTotal(t); got != 1 {
		t.Fatalf("articleTotal = %d, want x alone, d held", got)
	}
	site.setStatus("d", http.StatusOK)
	site.post("y", x)
	holdCycle(t, b)
	if got := storedContent(t, f); len(got) != 3 || !isWhole(got["y"], "y") || !isWhole(got["d"], "d") {
		t.Errorf("stored %v, want x, d and y whole", got)
	}
}

// Pool off, a post dated at the prior Watermark's second is not offered a
// hold: the Watermark could not stay at or below it and still above the post
// stored there before.
func TestPoolOffHoldNeedsAPubAboveTheWatermark(t *testing.T) {
	f := &Feed{DedupDays: dedupDisabled}
	site := newHoldFeed(t, f)
	pub := time.Now().Add(-time.Hour)
	b := newHoldBudget()
	site.post("x", pub)
	holdCycle(t, b)
	site.post("h", pub)
	site.setStatus("h", http.StatusServiceUnavailable)
	holdCycle(t, b)
	if got := storedContent(t, f); len(got) != 2 || !isTeaser(got["h"], "h") {
		t.Errorf("stored %v, want x and h's teaser", got)
	}
	if n := len(b.m); n != 0 {
		t.Errorf("budget entries = %d, want 0: h asks for no hold", n)
	}
}

// A hold keeps the prior validators (D186): this response's are
// not saved, so no 304 hides the held post, and none are cleared, so the
// next request is the conditional one the fetch before it would have made.
// The site answers it 200, the post being new since that copy; an external
// ingest gets its prior cursor back in the request's etag. Two holds clear
// them instead: one in a response auto-discovery fetched from another URL,
// whose validators the prior ones are not, and one in a partial response,
// from any ingest, whose cursor would pass the held post.
func TestHoldKeepsThePriorValidators(t *testing.T) {
	t.Run("http", func(t *testing.T) {
		f := &Feed{}
		site := newHoldFeed(t, f)
		now := time.Now()
		b := newHoldBudget()
		site.post("x", now.Add(-2*time.Hour))
		holdCycle(t, b)
		prior := liveFeed(t, f)
		if prior.ETag == "" || prior.LastModified == "" {
			t.Fatalf("cycle 1 saved validators %q %q, want both", prior.ETag, prior.LastModified)
		}

		site.post("h", now.Add(-time.Hour))
		site.setStatus("h", http.StatusServiceUnavailable)
		holdCycle(t, b)
		if live := liveFeed(t, f); live.ETag != prior.ETag || live.LastModified != prior.LastModified {
			t.Errorf("after the hold: validators %q %q, want the prior %q %q", live.ETag, live.LastModified, prior.ETag, prior.LastModified)
		}
		site.setStatus("h", http.StatusOK)
		holdCycle(t, b)
		if got, want := site.lastAsked(), (validators{prior.ETag, prior.LastModified}); got != want {
			t.Errorf("the request after the hold carried %+v, want %+v", got, want)
		}
		if got := storedContent(t, f); len(got) != 2 || !isWhole(got["h"], "h") {
			t.Errorf("stored %v, want x and h whole", got)
		}
		if live := liveFeed(t, f); live.ETag == prior.ETag {
			t.Errorf("after storing h: etag %q, want the new copy's", live.ETag)
		}
	})

	t.Run("auto-discovered URL", func(t *testing.T) {
		f := &Feed{}
		site := newHoldFeed(t, f)
		editFeed(t, f.id, func(f *Feed) { f.URL = site.srv.URL + "/old" })
		now := time.Now()
		b := newHoldBudget()
		site.post("x", now.Add(-2*time.Hour))
		holdCycle(t, b)
		if prior := liveFeed(t, f); prior.ETag == "" {
			t.Fatalf("cycle 1 saved no etag for /old")
		}

		site.mu.Lock()
		site.moved = true
		site.mu.Unlock()
		site.post("h", now.Add(-time.Hour))
		site.setStatus("h", http.StatusServiceUnavailable)
		holdCycle(t, b) // /old is a page now: discovery fetches /feed, and h is held
		live := liveFeed(t, f)
		if !strings.HasSuffix(live.URL, "/feed") || live.ETag != "" || live.LastModified != "" {
			t.Errorf("after the hold: url %q, validators %q %q; want /feed and none", live.URL, live.ETag, live.LastModified)
		}
		site.setStatus("h", http.StatusOK)
		holdCycle(t, b)
		if got := site.lastAsked(); got != (validators{}) {
			t.Errorf("the request to /feed carried %+v, want none: they were /old's", got)
		}
		if got := storedContent(t, f); len(got) != 2 || !isWhole(got["h"], "h") {
			t.Errorf("stored %v, want x and h whole", got)
		}
	})

	t.Run("external ingest", func(t *testing.T) {
		dir := t.TempDir()
		reqs, answer := filepath.Join(dir, "requests"), filepath.Join(dir, "answer.json")
		f := &Feed{Ingest: fmt.Sprintf("{ cat; echo; } >> %s; cat %s", reqs, answer)}
		site := newHoldFeed(t, f)
		now := time.Now()
		b := newHoldBudget()
		site.mu.Lock()
		site.pages["x"], site.pages["h"], site.pages["z"] = holdPage("x"), holdPage("h"), holdPage("z")
		site.mu.Unlock()
		pubs := map[string]time.Time{"x": now.Add(-2 * time.Hour), "h": now.Add(-time.Hour), "z": now.Add(-30 * time.Minute)}
		guids := map[string]int{"x": 1, "h": 2, "z": 3}
		partial := false
		reply := func(cursor string, names ...string) {
			t.Helper()
			var items []string
			for _, name := range names {
				items = append(items, fmt.Sprintf(`{"guid":%d,"title":%q,"link":"%s/page/%s","content":"<p>Teaser of %s</p>","published":%q}`,
					guids[name], name, site.srv.URL, name, name, pubs[name].UTC().Format(time.RFC3339)))
			}
			doc := fmt.Sprintf(`{"etag":%q,"partial":%t,"items":[%s]}`, cursor, partial, strings.Join(items, ","))
			if err := os.WriteFile(answer, []byte(doc), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		cursors := func() []string {
			t.Helper()
			raw, err := os.ReadFile(reqs)
			if err != nil {
				t.Fatal(err)
			}
			var out []string
			for line := range strings.Lines(string(raw)) {
				if strings.TrimSpace(line) == "" {
					continue
				}
				var req ingest.Request
				if err := jsonx.Unmarshal([]byte(line), &req); err != nil {
					t.Fatalf("request %q: %v", line, err)
				}
				out = append(out, req.ETag)
			}
			return out
		}

		reply("c1", "x")
		holdCycle(t, b)
		site.setStatus("h", http.StatusServiceUnavailable)
		reply("c2", "h")
		holdCycle(t, b)
		if got := liveFeed(t, f).ETag; got != "c1" {
			t.Errorf("after the hold: etag %q, want the prior cursor c1", got)
		}
		site.setStatus("h", http.StatusOK)
		reply("c3", "h")
		holdCycle(t, b)
		if got, want := cursors(), []string{"", "c1", "c1"}; !slices.Equal(got, want) {
			t.Errorf("request cursors = %q, want %q", got, want)
		}
		if got := storedContent(t, f); len(got) != 2 || !isWhole(got["h"], "h") {
			t.Errorf("stored %v, want x and h whole", got)
		}
		if got := liveFeed(t, f).ETag; got != "c3" {
			t.Errorf("after storing h: etag %q, want c3", got)
		}

		// A partial answer that holds z: its cursor c4 would pass z, and the
		// prior c3 is not kept either, so the next request starts over.
		partial = true
		site.setStatus("z", http.StatusServiceUnavailable)
		reply("c4", "h", "z")
		holdCycle(t, b)
		if got := liveFeed(t, f).ETag; got != "" {
			t.Errorf("after a partial hold: etag %q, want none", got)
		}
		partial = false
		site.setStatus("z", http.StatusOK)
		reply("c5", "h", "z")
		holdCycle(t, b)
		if got := cursors(); len(got) != 5 || got[4] != "" {
			t.Errorf("request cursors = %q, want the fifth empty", got)
		}
		if got := storedContent(t, f); len(got) != 3 || !isWhole(got["z"], "z") {
			t.Errorf("stored %v, want x, h and z whole", got)
		}
	})
}

// The pipe stops at the step that held the post: the #ai step after it
// spends nothing until the page reads.
func TestHeldPostSpendsNothingDownThePipe(t *testing.T) {
	f := &Feed{Pipe: []string{"#readability", "#ai name=deals", "#default"}}
	site := newHoldFeed(t, f)
	putTransform(t, "deals", aiTestSpec)
	api := newFakeMessages(t, dealsAnswers)
	useAIKey(t, api.srv.URL)
	site.post("a", time.Now().Add(-time.Hour))
	site.setStatus("a", http.StatusServiceUnavailable)
	b := newHoldBudget()

	holdCycle(t, b)
	if n := len(api.requests()); n != 0 || articleTotal(t) != 0 {
		t.Fatalf("cycle 1: %d API calls, %d articles; want the post held before #ai", n, articleTotal(t))
	}
	site.setStatus("a", http.StatusOK)
	holdCycle(t, b)
	if n := len(api.requests()); n != 1 || articleTotal(t) != 1 {
		t.Errorf("cycle 2: %d API calls, %d articles; want 1 and 1", n, articleTotal(t))
	}
}

// A held deal of a feed whose transform declares dedup: gets no key while it
// is held, and the cycle that stores it records its key (D186,
// D184): the pipe stops before #ai, which sets the key, and the
// record leaves the held item out whole, so no key row stands for an article
// that is not there.
func TestHeldDealIsStoredWithItsKey(t *testing.T) {
	f := &Feed{Pipe: []string{"#readability selector=article", "#ai name=deals", "#default"}}
	site := newHoldFeed(t, f)
	putTransform(t, "deals", dedupTestSpec)
	// An ASCII price: dom.Parse guesses a page's charset from its bytes, and
	// takes a short page holding one € for a single-byte one.
	api := newFakeMessages(t, replyMessage("end_turn", `{"keep":false,"offers":[{"product":"Lamp LED","price":"10,83 EUR","link":"l1"}]}`))
	useAIKey(t, api.srv.URL)
	site.post("lamp", time.Now().Add(-time.Hour))
	site.mu.Lock()
	site.pages["lamp"] = `<html><head><title>Lamp</title></head><body><article><h1>Lamp LED</h1>` +
		`<p>Lamp LED at <a href="https://shop.example.com/lamp">the shop</a> for 10,83 EUR.</p></article></body></html>`
	site.mu.Unlock()
	site.setStatus("lamp", http.StatusServiceUnavailable)
	b := newHoldBudget()

	holdCycle(t, b)
	if n, rows := articleTotal(t), dedupRows(t); n != 0 || len(rows) != 0 || len(api.requests()) != 0 {
		t.Fatalf("cycle 1: %d articles, dedup rows %v, %d API calls; want the deal held, no key", n, rows, len(api.requests()))
	}
	site.setStatus("lamp", http.StatusOK)
	holdCycle(t, b)
	lamp, ok := listedByFeed(t)[f.id][site.srv.URL+"/page/lamp"]
	if !ok || !slices.Contains(drrHooks(t, lamp.Content), `section data-drr="card"`) {
		t.Fatalf("cycle 2 stored %v (content %.200q), want the lamp's card", ok, lamp.Content)
	}
	if rows := dedupRows(t); !slices.Equal(rows, []int64{lamp.ID}) {
		t.Errorf("dedup rows %v, want the lamp's %d", rows, lamp.ID)
	}
}

// A back-dated post (D185) is not held: the horizon and the oldest
// row's day move under it, so the next fetch might not take it in again. It
// stores the fallback at once.
func TestBackdatedPostIsNotHeld(t *testing.T) {
	now := time.Now()
	f := &Feed{}
	site := newHoldFeed(t, f)
	site.post("a", now.Add(-time.Hour))
	b := newHoldBudget()
	holdCycle(t, b)
	stampHistory(t, f, now.Unix()/86400-10, "older")

	site.post("b", now.Add(-24*time.Hour))
	site.setStatus("b", http.StatusServiceUnavailable)
	holdCycle(t, b)
	if got := storedContent(t, f); len(got) != 2 || !isTeaser(got["b"], "b") {
		t.Errorf("stored %v, want a and b's teaser", got)
	}
	if n := len(b.m); n != 0 {
		t.Errorf("budget entries = %d, want 0: a back-dated post asks for no hold", n)
	}
}

// The recorder keeps a held post's outcome, "held", with its note and no
// article; a replay of the recorded pipe reproduces it.
func TestRecorderKeepsAHeldPost(t *testing.T) {
	f := &Feed{}
	site := newHoldFeed(t, f)
	sink := useFakeSink(t)
	site.post("a", time.Now().Add(-time.Hour))
	site.setStatus("a", http.StatusServiceUnavailable)
	if err := (&FetchCmd{record: true, holds: newHoldBudget()}).fetchLoop(ctx, newFetchClient(1)); err != nil {
		t.Fatalf("fetchLoop: %v", err)
	}
	caps := sink.recs()
	if len(caps) != 1 || len(caps[0].rec.Items) != 1 {
		t.Fatalf("recordings = %d, want 1 of one item", len(caps))
	}
	rec := caps[0].rec
	it := rec.Items[0]
	if it.Dropped != heldOutcome || it.Article != nil || it.Hash == "" {
		t.Errorf("recorded item: dropped %q, article %v, hash %q; want held, none, a hash", it.Dropped, it.Article, it.Hash)
	}
	if want := []mod.Note{{Step: "#readability", Kind: mod.NoteHeld, Reason: "HTTP 503"}}; len(it.Notes) != 1 || it.Notes[0] != want[0] {
		t.Errorf("recorded notes = %v, want %v", it.Notes, want)
	}

	site.srv.Close() // the replay answers from the recording alone
	res := replayRec(t, &rec, replayCandidate{}, "")
	if len(res) != 1 {
		t.Fatalf("replay results = %d, want 1", len(res))
	}
	if r := res[0]; r.Same == nil || !*r.Same || r.Dropped != heldOutcome || r.Hash != it.Hash {
		t.Errorf("replay: same %v, dropped %q, hash %s; want the recorded held %s", r.Same, r.Dropped, r.Hash, it.Hash)
	}
	// A replay holds only what its recording held, so a held item changes
	// into kept, dropped or failed, or stays held with another hash.
	for _, c := range []struct {
		dropped, want string
	}{
		{"", "was held, now kept"},
		{heldOutcome, "content changed"},
		{"#filter", "now dropped by #filter"},
		{"error: x", "now fails (error: x)"},
	} {
		i := replayedItem{replayResult: replayResult{Dropped: c.dropped}, RecordedDropped: heldOutcome}
		if got := changeText(i); got != c.want {
			t.Errorf("changeText, held then %q = %q, want %q", c.dropped, got, c.want)
		}
	}
}

// The budget: holdMax holds per feed and GUID, all within holdWindow of the
// first; once the window has passed every later ask is refused, and no new
// entry is made while the map is full of live ones.
func TestHoldBudget(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	b := newHoldBudget()
	b.now = func() time.Time { return now }
	for n := 1; n <= holdMax; n++ {
		if !b.take(1, 7) {
			t.Fatalf("hold %d refused", n)
		}
		now = now.Add(time.Hour)
	}
	if b.take(1, 7) {
		t.Fatalf("hold %d granted, want the budget spent", holdMax+1)
	}
	if !b.take(2, 7) || !b.take(1, 8) {
		t.Error("another feed's or another item's hold refused")
	}
	second := now // the first hold of (2, 7) and (1, 8)
	now = time.Unix(1_800_000_000, 0).Add(holdWindow)
	if b.take(1, 7) {
		t.Error("a hold granted after the window passed")
	}
	now = second.Add(holdWindow)
	if b.take(1, 8) || b.take(2, 7) {
		t.Error("a second hold granted holdWindow after the first: the window does not start over")
	}
	now = now.Add(48 * time.Hour)
	if b.take(1, 8) {
		t.Error("a hold granted two days after the window passed")
	}

	b = newHoldBudget()
	b.now = func() time.Time { return now }
	for g := range uint32(holdEntries) {
		b.take(1, g)
	}
	if b.take(1, holdEntries) {
		t.Error("a new entry granted with the map full of live ones")
	}
	if !b.take(1, 0) {
		t.Error("an existing entry's second hold refused with the map full")
	}
	now = now.Add(holdWindow)
	if b.take(1, 0) {
		t.Error("a spent entry's hold granted after the window passed")
	}
	if !b.take(1, holdEntries) || len(b.m) != 1 {
		t.Errorf("after the window: new entry refused or %d entries kept, want the spent ones pruned", len(b.m))
	}
}

// A feed checked hours apart: the post is held at its first fetch and two
// hours later, and the first fetch holdWindow after its first hold stores
// the fallback, however few holds came before.
func TestHoldEndsAtTheWindow(t *testing.T) {
	f := &Feed{}
	site := newHoldFeed(t, f)
	site.post("a", time.Now().Add(-time.Hour))
	site.setStatus("a", http.StatusServiceUnavailable)
	now := time.Now()
	b := newHoldBudget()
	b.now = func() time.Time { return now }

	holdCycle(t, b)
	now = now.Add(2 * time.Hour)
	holdCycle(t, b)
	if got := articleTotal(t); got != 0 {
		t.Fatalf("stored %d articles in two cycles, want the post held", got)
	}
	now = now.Add(holdWindow - 2*time.Hour)
	holdCycle(t, b)
	if got := storedContent(t, f); len(got) != 1 || !isTeaser(got["a"], "a") {
		t.Errorf("the cycle holdWindow after the first hold stored %v, want a's teaser", got)
	}
	if got := site.hits("a"); got != 3 {
		t.Errorf("page requests = %d, want 3", got)
	}
}
