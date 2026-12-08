package main

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alecthomas/kong"
	kongyaml "github.com/alecthomas/kong-yaml"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	xhtml "golang.org/x/net/html"
	"gopkg.in/yaml.v3"

	"drr/aitx"
	"drr/engine"
	"drr/internal/jsonx"
	"drr/mod"
)

// D140: the #ai step in the fetch cycle and in preview, through whole
// cycles over a real store, real feed servers and an httptest.Server standing
// in for the Claude API (tests never reach the real one); and the keyless
// process, which skips every #ai feed with no fetch state moved (the AI-transforms design §5.5).

// aiTestSpec is an invented deals transform: one card per offer, with its
// price and its buy link.
const aiTestSpec = `prompt: |
  Find the offers in the post.
fields:
  offers:
    list:
      product: text
      price: verbatim
      link: link?
template: |
  {{range .offers}}<section data-drr="card"><p data-drr="product">{{.product}}</p><p data-drr="prices"><span data-drr="price">{{.price}}</span></p>{{with .link}}<a data-drr="buy" href="{{.}}">Buy</a>{{end}}</section>{{end}}
`

// The posts the feed servers serve. The lamp post is an offer, the notes
// post and the plain post are not.
const (
	lampItem  = `<item><title>Lamp LED por 10,83€</title><link>https://e.example/lamp</link><guid>https://e.example/lamp</guid><pubDate>Tue, 21 Oct 2025 10:00:00 GMT</pubDate><description>&lt;p&gt;Lamp LED at &lt;a href="https://shop.example.com/lamp"&gt;the shop&lt;/a&gt; for 10,83€.&lt;/p&gt;</description></item>`
	notesItem = `<item><title>Notes on lighting</title><link>https://e.example/notes</link><guid>https://e.example/notes</guid><pubDate>Mon, 20 Oct 2025 10:00:00 GMT</pubDate><description>&lt;p&gt;Some notes on lighting.&lt;/p&gt;</description></item>`
	lamp2Item = `<item><title>Lamp LED twin por 10,83€</title><link>https://e.example/lamp2</link><guid>https://e.example/lamp2</guid><pubDate>Wed, 22 Oct 2025 10:00:00 GMT</pubDate><description>&lt;p&gt;Lamp LED twin at &lt;a href="https://shop.example.com/lamp"&gt;the shop&lt;/a&gt; for 10,83€.&lt;/p&gt;</description></item>`
	plainItem = `<item><title>Plain post</title><link>https://e.example/plain</link><guid>https://e.example/plain</guid><pubDate>Mon, 20 Oct 2025 11:00:00 GMT</pubDate><description>&lt;p&gt;Nothing to sell.&lt;/p&gt;</description></item>`
)

func rssOf(items ...string) string {
	return `<?xml version="1.0"?><rss version="2.0"><channel><title>Deals</title>` + strings.Join(items, "") + `</channel></rss>`
}

// The fake Messages API's answers: one offer for the lamp post, keep for
// every other post.
const (
	answerLamp = `{"keep":false,"offers":[{"product":"Lamp LED","price":"10,83€","link":"l1"}]}`
	answerKeep = `{"keep":true,"offers":[]}`
)

func dealsAnswers(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	answer := answerKeep
	if bytes.Contains(body, []byte("Lamp LED")) {
		answer = answerLamp
	}
	replyMessage("end_turn", answer)(w, r)
}

// aiFeeds serves an RSS document per path, which a test may change between
// cycles, with an ETag of its own, and counts the requests per path.
type aiFeeds struct {
	srv  *httptest.Server
	mu   sync.Mutex
	docs map[string]string
	hits map[string]int
}

func newAIFeeds(t *testing.T) *aiFeeds {
	t.Helper()
	f := &aiFeeds{docs: map[string]string{}, hits: map[string]int{}}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.hits[r.URL.Path]++
		doc, ok := f.docs[r.URL.Path]
		f.mu.Unlock()
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("ETag", fmt.Sprintf(`"%d"`, len(doc)))
		w.Header().Set("Content-Type", "application/rss+xml")
		io.WriteString(w, doc)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *aiFeeds) set(path, doc string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.docs[path] = doc
}

func (f *aiFeeds) count(path string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.hits[path]
}

func (f *aiFeeds) url(path string) string { return f.srv.URL + path }

// putTransform stores a transform through setTransform, as `drr transform
// set` does.
func putTransform(t *testing.T, name, spec string) {
	t.Helper()
	if err := withDB(true, func(ctx context.Context, db *DB) error {
		return setTransform(ctx, db, name, []byte(spec))
	}); err != nil {
		t.Fatalf("set transform %s: %v", name, err)
	}
}

// testAIFlags are the AI flags at their defaults, with a key file and the
// fake API's base URL.
func testAIFlags(t *testing.T, baseURL string) aiFlags {
	t.Helper()
	return aiFlags{
		AiKeyFile: writeTokenFile(t, testAPIKey+"\n", 0o600),
		AiModel:   "claude-haiku-5-5", AiEffort: "low", AiThinking: "off",
		AiTimeout: time.Minute, AiDailyTokens: 4000000, AiMaxInput: 40000,
		AiBaseURL: baseURL,
	}
}

// useAIKey installs the process's AI engine against the fake API at baseURL,
// as a command started with an ai-key-file does, until the test ends.
func useAIKey(t *testing.T, baseURL string) {
	t.Helper()
	if err := installAI(testAIFlags(t, baseURL)); err != nil {
		t.Fatalf("installAI: %v", err)
	}
	t.Cleanup(func() { procAI = nil })
}

// runAICycle runs one whole fetch cycle over every feed.
func runAICycle(t *testing.T) {
	t.Helper()
	if _, err := (&FetchCmd{}).runFetch(ctx, newFetchClient(2), nil); err != nil {
		t.Fatalf("fetch cycle: %v", err)
	}
}

// articlesByFeed is the stored articles, by feed id and link.
func articlesByFeed(t *testing.T) map[int]map[string]engine.ArticleData {
	t.Helper()
	out := map[int]map[string]engine.ArticleData{}
	for _, a := range storedArticles(t) {
		if out[a.FeedID] == nil {
			out[a.FeedID] = map[string]engine.ArticleData{}
		}
		out[a.FeedID][a.Link] = a
	}
	return out
}

// drrHooks parses content and lists its data-drr hooks in document order,
// as `<tag> data-drr="<value>"`, followed by ": <text>" when the element has
// text of its own.
func drrHooks(t *testing.T, content string) []string {
	t.Helper()
	doc, err := xhtml.Parse(strings.NewReader(content))
	if err != nil {
		t.Fatalf("parse %q: %v", content, err)
	}
	var out []string
	for n := range doc.Descendants() {
		if n.Type != xhtml.ElementNode {
			continue
		}
		for _, a := range n.Attr {
			if a.Key != "data-drr" {
				continue
			}
			hook := fmt.Sprintf("%s data-drr=%q", n.Data, a.Val)
			if c := n.FirstChild; c != nil && c.Type == xhtml.TextNode {
				hook += ": " + c.Data
			}
			out = append(out, hook)
		}
	}
	return out
}

// logLine is the first captured log line that holds every part.
func logLine(logs *bytes.Buffer, parts ...string) string {
	sc := bufio.NewScanner(strings.NewReader(logs.String()))
	sc.Buffer(nil, 1<<20)
	for sc.Scan() {
		ok := true
		for _, p := range parts {
			ok = ok && strings.Contains(sc.Text(), p)
		}
		if ok {
			return sc.Text()
		}
	}
	return ""
}

// The step turns an offer into its card and leaves a post the model keeps as
// it was: the lamp post is stored as the card (its price, its buy link, the
// section; the original text gone, the title untouched), the notes post
// exactly as a feed without #ai stores it. Only the #ai feed's posts reach the
// API, one call each, and the process's usage counts them.
func TestAIFetchRewritesItems(t *testing.T) {
	db, _ := setupTestDB(t)
	allowLoopback(t)
	putTransform(t, "deals", aiTestSpec)
	api := newFakeMessages(t, dealsAnswers)
	useAIKey(t, api.srv.URL)
	feeds := newAIFeeds(t)
	feeds.set("/a", rssOf(lampItem, notesItem))
	feeds.set("/c", rssOf(lampItem, notesItem))
	a := &Feed{Title: "A", URL: feeds.url("/a"), Pipe: []string{"#ai name=deals", "#default"}}
	c := &Feed{Title: "Control", URL: feeds.url("/c")}
	seedFeed(t, db, a)
	seedFeed(t, db, c)

	runAICycle(t)

	got := articlesByFeed(t)
	lamp := got[a.id]["https://e.example/lamp"]
	// #default's minifier drops the attribute quotes: the href is matched by
	// its URL, beside the card's buy text.
	for _, want := range []string{"<section", "10,83€", "https://shop.example.com/lamp", ">Buy</a>"} {
		if !strings.Contains(lamp.Content, want) {
			t.Errorf("the lamp post's stored body lacks %q: %s", want, lamp.Content)
		}
	}
	if strings.Contains(lamp.Content, "the shop") {
		t.Errorf("the lamp post kept its original body: %s", lamp.Content)
	}
	// The card's hooks survive #default's #sanitize (the data-drr
	// allowlist) and its minifier, which drops the quotes: parsed, the body
	// holds the card, its price and its buy link on their elements.
	hooks := drrHooks(t, lamp.Content)
	for _, want := range []string{`section data-drr="card"`, `span data-drr="price": 10,83€`, `a data-drr="buy": Buy`} {
		if !slices.Contains(hooks, want) {
			t.Errorf("the stored card's hooks %q lack %q: %s", hooks, want, lamp.Content)
		}
	}
	if lamp.Title != "Lamp LED por 10,83€" {
		t.Errorf("the lamp post's title = %q, want it untouched", lamp.Title)
	}
	notes, plain := got[a.id]["https://e.example/notes"], got[c.id]["https://e.example/notes"]
	if notes.Content == "" || notes.Content != plain.Content {
		t.Errorf("the kept notes post = %q, want it stored as the control feed stored it, %q", notes.Content, plain.Content)
	}
	if n := len(api.requests()); n != 2 {
		t.Errorf("the API got %d calls, want 2: one per post of the #ai feed, none for the control feed", n)
	}

	logs := captureLogs(t)
	logAIUsage()
	if logLine(logs, `msg="ai usage"`, "transform=deals", "calls=2", "rewritten=1", "kept=1") == "" {
		t.Errorf("the usage line does not count the two calls:\n%s", logs)
	}
}

// A transform's title template titles the stored article (D151):
// the lamp post, one offer, is stored as its product; the kept notes post
// keeps the feed's title.
func TestAIFetchTitlesItems(t *testing.T) {
	db, _ := setupTestDB(t)
	allowLoopback(t)
	putTransform(t, "deals", aiTestSpec+"title: '{{if eq (len .offers) 1}}{{(index .offers 0).product}}{{end}}'\n")
	api := newFakeMessages(t, dealsAnswers)
	useAIKey(t, api.srv.URL)
	feeds := newAIFeeds(t)
	feeds.set("/a", rssOf(lampItem, notesItem))
	a := &Feed{Title: "A", URL: feeds.url("/a"), Pipe: []string{"#ai name=deals", "#default"}}
	seedFeed(t, db, a)

	runAICycle(t)

	got := articlesByFeed(t)[a.id]
	if lamp := got["https://e.example/lamp"]; lamp.Title != "Lamp LED" || !strings.Contains(lamp.Content, "<section") {
		t.Errorf("the lamp post = title %q, body %q; want the product as its title over its card", lamp.Title, lamp.Content)
	}
	if notes := got["https://e.example/notes"]; notes.Title != "Notes on lighting" {
		t.Errorf("the kept notes post's title = %q, want the feed's", notes.Title)
	}
}

// A failed call keeps the post (the AI-transforms design §5.4): with the API answering 500, both
// posts are stored exactly as a feed without #ai stores them, none dropped,
// and the WARN names the feed, the post's link, the transform and "api".
func TestAIFetchFailureKeepsItem(t *testing.T) {
	db, _ := setupTestDB(t)
	allowLoopback(t)
	putTransform(t, "deals", aiTestSpec)
	api := newFakeMessages(t, replyAPIError(http.StatusInternalServerError, "api_error", "boom"))
	useAIKey(t, api.srv.URL)
	feeds := newAIFeeds(t)
	feeds.set("/a", rssOf(lampItem, notesItem))
	feeds.set("/c", rssOf(lampItem, notesItem))
	a := &Feed{Title: "A", URL: feeds.url("/a"), Pipe: []string{"#ai name=deals", "#default"}}
	c := &Feed{Title: "Control", URL: feeds.url("/c")}
	seedFeed(t, db, a)
	seedFeed(t, db, c)
	logs := captureLogs(t)

	runAICycle(t)

	got := articlesByFeed(t)
	if len(got[a.id]) != 2 {
		t.Fatalf("the #ai feed stored %d posts, want both: a failed call never drops one", len(got[a.id]))
	}
	for link, ad := range got[a.id] {
		if ad.Content != got[c.id][link].Content {
			t.Errorf("post %s stored as %q, want the body a feed without #ai stores, %q", link, ad.Content, got[c.id][link].Content)
		}
	}
	if logLine(logs, "level=WARN", `msg="ai transform kept the article"`, fmt.Sprintf("feed.id=%d", a.id),
		"link=https://e.example/lamp", "transform=deals", "reason=api") == "" {
		t.Errorf("no WARN names the feed, the link, the transform and the reason:\n%s", logs)
	}
}

// A process with no ai-key-file never fetches an #ai feed and moves none of
// its fetch state (the AI-transforms design §5.5): feed A, fetched once with the key, then with a
// new post on its server, is skipped by a keyless cycle — its server sees no
// request, and its validators, watermark, streak, error, seen rows and
// articles are exactly as before — while the plain feed B is fetched; the
// next cycle with the key ingests A's new post as a card.
func TestNoKeySkipsAIFeed(t *testing.T) {
	db, _ := setupTestDB(t)
	allowLoopback(t)
	putTransform(t, "deals", aiTestSpec)
	api := newFakeMessages(t, dealsAnswers)
	feeds := newAIFeeds(t)
	feeds.set("/a", rssOf(notesItem))
	feeds.set("/b", rssOf(plainItem))
	a := &Feed{Title: "A", URL: feeds.url("/a"), Pipe: []string{"#ai name=deals", "#default"}}
	b := &Feed{Title: "B", URL: feeds.url("/b")}
	seedFeed(t, db, a)
	seedFeed(t, db, b)
	useAIKey(t, api.srv.URL)
	runAICycle(t)
	before := reopenDB(t).Feeds()[a.id]
	if before.Total != 1 || before.ETag == "" || before.Watermark == 0 || before.LastOK == 0 {
		t.Fatalf("feed A after the keyed cycle: %+v; want its post, validators and watermark", before)
	}
	seenBefore := seenRows(t, a.id)[a.id]
	hitsA, hitsB := feeds.count("/a"), feeds.count("/b")

	if err := installAI(aiFlags{}); err != nil || procAI != nil {
		t.Fatalf("installAI with no key file = %v, engine %v; want none", err, procAI)
	}
	feeds.set("/a", rssOf(lampItem, notesItem))
	logs := captureLogs(t)
	runAICycle(t)

	if n := feeds.count("/a") - hitsA; n != 0 {
		t.Errorf("feed A's server got %d requests from the keyless cycle, want none", n)
	}
	if n := feeds.count("/b") - hitsB; n != 1 {
		t.Errorf("feed B's server got %d requests, want 1: the plain feed is fetched", n)
	}
	after := reopenDB(t).Feeds()[a.id]
	if after.FetchState != before.FetchState || after.Total != before.Total {
		t.Errorf("feed A after the keyless cycle: state %+v, %d articles; want %+v, %d",
			after.FetchState, after.Total, before.FetchState, before.Total)
	}
	if rows := seenRows(t, a.id)[a.id]; !maps.Equal(rows, seenBefore) {
		t.Errorf("feed A's seen rows = %v, want %v", rows, seenBefore)
	}
	if logLine(logs, "level=WARN", `msg="skipping feeds that use #ai: no ai-key-file"`, fmt.Sprintf("feeds=[%d]", a.id)) == "" {
		t.Errorf("no WARN names the skipped feed:\n%s", logs)
	}
	if logLine(logs, `msg="fetch complete"`, "fetched=1", "skipped_ai=1") == "" {
		t.Errorf("the cycle summary does not count the skip:\n%s", logs)
	}
	// Spec §5.5, "once per run": the next keyless cycle skips A again and
	// says nothing new.
	runAICycle(t)
	if n := strings.Count(logs.String(), "skipping feeds that use #ai"); n != 1 || feeds.count("/a") != hitsA {
		t.Errorf("after a second keyless cycle: %d skip WARNs (want 1), %d requests to A (want %d):\n%s", n, feeds.count("/a"), hitsA, logs)
	}

	useAIKey(t, api.srv.URL)
	runAICycle(t)
	lamp := articlesByFeed(t)[a.id]["https://e.example/lamp"]
	if !strings.Contains(lamp.Content, "<section") || !strings.Contains(lamp.Content, "10,83€") {
		t.Fatalf("the keyed cycle stored the skipped post as %q, want its card", lamp.Content)
	}
}

// The skip WARN is said once per process for a reason and a set of feeds
// (the AI-transforms design §5.5, "once per run"): the same pair again is silent, a changed set
// or reason is said again (D140).
func TestAISkipWarnsOncePerReasonAndSet(t *testing.T) {
	testGlobals(t, Globals{})
	logs := captureLogs(t)
	for _, c := range []struct {
		why  string
		ids  []int
		says bool
	}{
		{aiOffNoKey, []int{0, 3}, true},
		{aiOffNoKey, []int{0, 3}, false},
		{aiOffNoKey, []int{3}, true},
		{aiOffStopped, []int{3}, true},
		{aiOffStopped, []int{3}, false},
	} {
		logs.Reset()
		warnAISkip(c.why, c.ids)
		if said := strings.Contains(logs.String(), "skipping feeds that use #ai: "+c.why); said != c.says {
			t.Errorf("warnAISkip(%q, %v) said %v, want %v:\n%s", c.why, c.ids, said, c.says, logs)
		}
	}
}

// D140: a configuration error stops the engine for the life of the
// process. The cycle where it happens keeps its posts unchanged, as any failed
// call does, and the stop is logged once across the failing calls; from the
// next cycle on the #ai feeds are skipped as without a key (no request, no
// fetch state or seen row moved), reported so, while the plain feed is
// fetched, and a preview shows why; a process with a working key then stores
// the skipped feed's new post as its card.
func TestAIConfigErrorSkipsUntilRestart(t *testing.T) {
	db, _ := setupTestDB(t)
	allowLoopback(t)
	globals.Workers = max(globals.Workers, 3)
	putTransform(t, "deals", aiTestSpec)
	denied := newFakeMessages(t, replyAPIError(http.StatusUnauthorized, "authentication_error", "invalid x-api-key"))
	useAIKey(t, denied.srv.URL)
	feeds := newAIFeeds(t)
	feeds.set("/a", rssOf(lampItem, notesItem))
	feeds.set("/a2", rssOf(lampItem))
	feeds.set("/b", rssOf(plainItem))
	a := &Feed{Title: "A", URL: feeds.url("/a"), Pipe: []string{"#ai name=deals", "#default"}}
	a2 := &Feed{Title: "A2", URL: feeds.url("/a2"), Pipe: []string{"#ai name=deals", "#default"}}
	b := &Feed{Title: "B", URL: feeds.url("/b")}
	seedFeed(t, db, a)
	seedFeed(t, db, a2)
	seedFeed(t, db, b)
	logs := captureLogs(t)

	runAICycle(t)
	got := articlesByFeed(t)
	if len(got[a.id]) != 2 || len(got[a2.id]) != 1 || strings.Contains(got[a.id]["https://e.example/lamp"].Content, "<section") {
		t.Fatalf("the failing cycle stored A %d and A2 %d posts, lamp %q; want every post, unchanged",
			len(got[a.id]), len(got[a2.id]), got[a.id]["https://e.example/lamp"].Content)
	}
	if !procAI.Stopped() {
		t.Fatal("a 401 left the engine running")
	}
	if n := strings.Count(logs.String(), "reason=config"); n != 3 {
		t.Errorf("%d posts kept for reason config, want 3:\n%s", n, logs)
	}
	before := reopenDB(t).Feeds()
	seenBefore := seenRows(t, a.id, a2.id)
	hitsA, hitsA2, hitsB := feeds.count("/a"), feeds.count("/a2"), feeds.count("/b")

	feeds.set("/a", rssOf(lamp2Item, lampItem, notesItem))
	runAICycle(t)

	if na, na2, nb := feeds.count("/a")-hitsA, feeds.count("/a2")-hitsA2, feeds.count("/b")-hitsB; na != 0 || na2 != 0 || nb != 1 {
		t.Errorf("the cycle after the stop requested A %d, A2 %d, B %d times; want 0, 0, 1", na, na2, nb)
	}
	after := reopenDB(t).Feeds()
	for _, f := range []*Feed{a, a2} {
		if after[f.id].FetchState != before[f.id].FetchState || after[f.id].Total != before[f.id].Total {
			t.Errorf("feed %s after the stop: state %+v, %d articles; want %+v, %d", f.Title,
				after[f.id].FetchState, after[f.id].Total, before[f.id].FetchState, before[f.id].Total)
		}
	}
	if rows := seenRows(t, a.id, a2.id); !reflect.DeepEqual(rows, seenBefore) {
		t.Errorf("seen rows after the stop = %v, want %v", rows, seenBefore)
	}
	if logLine(logs, "level=WARN", `msg="skipping feeds that use #ai: AI engine stopped by a configuration error"`,
		fmt.Sprintf(`feeds="[%d %d]"`, a.id, a2.id)) == "" {
		t.Errorf("no WARN names the skipped feeds and the stop:\n%s", logs)
	}
	if logLine(logs, `msg="fetch complete"`, "fetched=1", "skipped_ai=2") == "" {
		t.Errorf("the cycle summary does not count the skips:\n%s", logs)
	}
	if n := strings.Count(logs.String(), `msg="ai transforms stopped until drr restarts; fix the configuration"`); n != 1 {
		t.Errorf("the stop was logged %d times, want once:\n%s", n, logs)
	}
	page, err := previewPageOf(ctx, "default", []string{"#ai name=deals", "#default"}, "", nil, feeds.url("/a2"), false, 0)
	if err != nil {
		t.Fatal(err)
	}
	if body := previewBody(t, page); page.AIOff != aiOffStopped || !strings.Contains(body, "AI transforms are off: "+aiOffStopped) {
		t.Errorf("preview with the stopped engine: AIOff %q, page:\n%s", page.AIOff, body)
	}

	working := newFakeMessages(t, dealsAnswers)
	useAIKey(t, working.srv.URL)
	runAICycle(t)
	lamp2 := articlesByFeed(t)[a.id]["https://e.example/lamp2"]
	if !slices.Contains(drrHooks(t, lamp2.Content), `section data-drr="card"`) {
		t.Fatalf("the restarted engine stored the skipped post as %q, want its card", lamp2.Content)
	}
}

// A feed whose own pipe is empty and whose recipe has #ai is
// skipped the same way.
func TestNoKeySkipsAIFeedViaRecipe(t *testing.T) {
	db, _ := setupTestDB(t)
	allowLoopback(t)
	putTransform(t, "deals", aiTestSpec)
	if err := withDB(true, func(ctx context.Context, db *DB) error {
		return db.PutRecipe(ctx, "offers", Recipe{Pipe: []string{"#ai name=deals", "#default"}})
	}); err != nil {
		t.Fatal(err)
	}
	feeds := newAIFeeds(t)
	feeds.set("/a", rssOf(lampItem))
	feeds.set("/b", rssOf(plainItem))
	a := &Feed{Title: "A", URL: feeds.url("/a"), Recipe: "offers"}
	b := &Feed{Title: "B", URL: feeds.url("/b")}
	seedFeed(t, db, a)
	seedFeed(t, db, b)
	before := reopenDB(t).Feeds()[a.id]
	logs := captureLogs(t)

	runAICycle(t)

	if n := feeds.count("/a"); n != 0 {
		t.Errorf("feed A's server got %d requests, want none", n)
	}
	got := reopenDB(t).Feeds()
	if got[a.id].FetchState != before.FetchState || got[a.id].Total != 0 {
		t.Errorf("feed A: state %+v, %d articles; want %+v and none", got[a.id].FetchState, got[a.id].Total, before.FetchState)
	}
	if rows := seenRows(t, a.id)[a.id]; len(rows) != 0 {
		t.Errorf("feed A's seen rows = %v, want none", rows)
	}
	if got[b.id].Total != 1 {
		t.Errorf("feed B stored %d articles, want 1", got[b.id].Total)
	}
	if logLine(logs, `msg="skipping feeds that use #ai: no ai-key-file"`, fmt.Sprintf("feeds=[%d]", a.id)) == "" {
		t.Errorf("no WARN names the skipped feed:\n%s", logs)
	}
}

// drr_fetch naming a feed a keyless process skips reports it as skipped, not
// fetched, and is no error (the AI-transforms design §5.5).
func TestNoKeyExplicitFetchReportsSkip(t *testing.T) {
	db, _ := setupTestDB(t)
	allowLoopback(t)
	putTransform(t, "deals", aiTestSpec)
	feeds := newAIFeeds(t)
	feeds.set("/a", rssOf(lampItem))
	feeds.set("/b", rssOf(plainItem))
	a := &Feed{Title: "A", URL: feeds.url("/a"), Pipe: []string{"#ai name=deals", "#default"}}
	b := &Feed{Title: "B", URL: feeds.url("/b")}
	seedFeed(t, db, a)
	seedFeed(t, db, b)

	res, err := mcpSession(t).CallTool(ctx, &mcp.CallToolParams{Name: "drr_fetch", Arguments: map[string]any{"feed_ids": []int{a.id}}})
	if err != nil {
		t.Fatalf("CallTool: %v", err)
	}
	if res.IsError {
		t.Fatalf("drr_fetch = error %s, want a report", rawJSON(t, res.Content))
	}
	var out fetchOut
	if err := jsonx.Unmarshal([]byte(rawJSON(t, res.StructuredContent)), &out); err != nil {
		t.Fatalf("decode structured content: %v", err)
	}
	if len(out.Skipped) != 1 || out.Skipped[0] != a.id || out.Fetched != 0 || out.Failed != 0 || len(out.Feeds) != 0 {
		t.Fatalf("report = %+v, want feed %d skipped and nothing fetched", out, a.id)
	}
	if na, nb := feeds.count("/a"), feeds.count("/b"); na != 0 || nb != 0 {
		t.Fatalf("feed servers got %d and %d requests, want none", na, nb)
	}
}

// The reader's Fetch now of an #ai feed in a keyless serve (the AI-transforms design §5.5):
// POST /api/fetch?id=A requests nothing, streams no feed frame and ends with
// a done frame naming A in skipped; a stream that skipped nothing has a done
// frame without skipped.
func TestFetchSSEReportsASkippedAIFeed(t *testing.T) {
	db, _ := setupTestDB(t)
	allowLoopback(t)
	putTransform(t, "deals", aiTestSpec)
	feeds := newAIFeeds(t)
	feeds.set("/a", rssOf(lampItem))
	feeds.set("/b", rssOf(plainItem))
	a := &Feed{Title: "A", URL: feeds.url("/a"), Pipe: []string{"#ai name=deals", "#default"}}
	b := &Feed{Title: "B", URL: feeds.url("/b")}
	seedFeed(t, db, a)
	seedFeed(t, db, b)
	srv := httptest.NewServer(newMux())
	t.Cleanup(srv.Close)
	stream := func(id int) string {
		t.Helper()
		res, err := http.Post(fmt.Sprintf("%s/api/fetch?id=%d", srv.URL, id), "", nil)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		body, err := io.ReadAll(res.Body)
		if err != nil {
			t.Fatal(err)
		}
		return string(body)
	}

	s := stream(a.id)
	if want := fmt.Sprintf("event: done\ndata: {\"status\":\"ok\",\"skipped\":[%d]}\n\n", a.id); strings.Contains(s, "event: feed") || !strings.HasSuffix(s, want) {
		t.Errorf("keyless Fetch now of feed A streamed:\n%s\nwant no feed frame and a done frame ending it: %q", s, want)
	}
	if n := feeds.count("/a"); n != 0 {
		t.Errorf("feed A's server got %d requests, want none", n)
	}
	s = stream(b.id)
	if want := "event: done\ndata: {\"status\":\"ok\"}\n\n"; !strings.Contains(s, "event: feed") || !strings.HasSuffix(s, want) {
		t.Errorf("Fetch now of feed B streamed:\n%s\nwant its feed frame and a done frame without skipped: %q", s, want)
	}
}

// A pipe naming a transform the store no longer holds, or holds but cannot
// parse, fails its feed as a configuration error before any request; the
// other feeds are fetched as usual.
func TestUnknownTransformFailsFeed(t *testing.T) {
	db, _ := setupTestDB(t)
	allowLoopback(t)
	putTransform(t, "x", aiTestSpec)
	api := newFakeMessages(t, dealsAnswers)
	useAIKey(t, api.srv.URL)
	feeds := newAIFeeds(t)
	for _, p := range []string{"/a", "/b", "/c"} {
		feeds.set(p, rssOf(lampItem))
	}
	a := &Feed{Title: "A", URL: feeds.url("/a"), Pipe: []string{"#ai name=x", "#default"}}
	b := &Feed{Title: "B", URL: feeds.url("/b")}
	c := &Feed{Title: "C", URL: feeds.url("/c"), Pipe: []string{"#ai name=y", "#default"}}
	seedFeed(t, db, a)
	seedFeed(t, db, b)
	seedFeed(t, db, c)
	// Out of band: x deleted under feed A's pipe, y stored with a spec that
	// does not parse (raw writes; drr transform refuses both).
	if err := withDB(true, func(ctx context.Context, db *DB) error {
		if err := db.DeleteTransform(ctx, "x"); err != nil {
			return err
		}
		_, err := db.PutTransform(ctx, "y", "prompt: [not, a, transform")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	logs := captureLogs(t)

	runAICycle(t)

	got := reopenDB(t).Feeds()
	for _, w := range []struct {
		f    *Feed
		name string
	}{{a, "x"}, {c, "y"}} {
		f := got[w.f.id]
		if want := fmt.Sprintf("unknown AI transform %q", w.name); f.FetchError != want || f.FailStreak != 1 || f.Total != 0 {
			t.Errorf("feed %s: error %q, streak %d, %d articles; want %q, 1, none", f.Title, f.FetchError, f.FailStreak, f.Total, want)
		}
	}
	if na, nc := feeds.count("/a"), feeds.count("/c"); na != 0 || nc != 0 {
		t.Errorf("the failed feeds' servers got %d and %d requests, want none", na, nc)
	}
	if got[b.id].Total != 1 || got[b.id].FetchError != "" {
		t.Errorf("feed B: %d articles, error %q; want its post", got[b.id].Total, got[b.id].FetchError)
	}
	if n := len(api.requests()); n != 0 {
		t.Errorf("the API got %d calls, want none", n)
	}
	if logLine(logs, "level=ERROR", "transform=y") == "" {
		t.Errorf("no ERROR names the stored transform that does not parse:\n%s", logs)
	}
}

// A shutdown during a call cuts the feed (D102). The API
// holds the call until the cycle's context is cancelled (the shutdown's grace
// running out); the feed is counted cancelled, nothing of it is stored, not
// even without its card, and no "kept the article" WARN is logged.
func TestAIStepCancelledCutsFeed(t *testing.T) {
	db, _ := setupTestDB(t)
	allowLoopback(t)
	orig := shutdownGrace
	shutdownGrace = 20 * time.Millisecond
	t.Cleanup(func() { shutdownGrace = orig })
	shutdownCtx, shutdown := context.WithCancel(ctx)
	defer shutdown()
	fetchCycles.setStop(shutdownCtx)
	t.Cleanup(func() { fetchCycles.setStop(context.Background()) })
	putTransform(t, "deals", aiTestSpec)
	arrived := make(chan struct{})
	var once sync.Once
	api := newFakeMessages(t, func(_ http.ResponseWriter, r *http.Request) {
		once.Do(func() { close(arrived) })
		<-r.Context().Done()
	})
	useAIKey(t, api.srv.URL)
	feeds := newAIFeeds(t)
	feeds.set("/a", rssOf(lampItem))
	a := &Feed{Title: "A", URL: feeds.url("/a"), Pipe: []string{"#ai name=deals", "#default"}}
	seedFeed(t, db, a)
	before := reopenDB(t).Feeds()[a.id]
	logs := captureLogs(t)

	done := make(chan error, 1)
	go func() { done <- runOnDemandCycle(ctx, []int{a.id}, nil, nil) }()
	stop := sync.OnceValue(func() error {
		shutdown()
		select {
		case err := <-done:
			return err
		case <-time.After(15 * time.Second):
			t.Error("the cycle never finished")
			return nil
		}
	})
	t.Cleanup(func() { _ = stop() })
	select {
	case <-arrived:
	case <-time.After(15 * time.Second):
		t.Fatal("the #ai step never called the API")
	}
	if err := stop(); err != nil {
		t.Fatalf("cycle = %v, want nil: a cut feed is no failure", err)
	}

	if logLine(logs, `msg="fetch complete"`, "fetched=0 failed=0 cancelled=1 committed=0") == "" {
		t.Errorf("the cycle summary does not count the feed cancelled:\n%s", logs)
	}
	got := reopenDB(t).Feeds()[a.id]
	if got.Total != 0 || got.FetchState != before.FetchState {
		t.Errorf("feed A after the cut: %d articles, state %+v; want nothing written (it had %+v)", got.Total, got.FetchState, before.FetchState)
	}
	if rows := seenRows(t, a.id)[a.id]; len(rows) != 0 {
		t.Errorf("feed A's seen rows after the cut = %v, want none", rows)
	}
	if line := logLine(logs, "ai transform kept the article"); line != "" {
		t.Errorf("a cancelled call logged %s", line)
	}
}

// parseWithConfig parses args with main()'s kong options and drr.yaml src,
// restoring the process globals once parsed.
func parseWithConfig(t *testing.T, src string, args ...string) *CLI {
	t.Helper()
	inner, err := kongyaml.Loader(strings.NewReader(src))
	if err != nil {
		t.Fatal(err)
	}
	var root map[string]any
	if err := yaml.Unmarshal([]byte(src), &root); err != nil {
		t.Fatal(err)
	}
	saved := globals
	defer func() { globals = saved }()
	var cli CLI
	globals = &cli.Globals
	parser, err := kong.New(&cli, kongOptions(configResolver(inner, root))...)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := parser.Parse(args); err != nil {
		t.Fatalf("parse %v: %v", args, err)
	}
	return &cli
}

// The AI flags are top-level drr.yaml keys read by every command that runs a
// pipe (the AI-transforms design §6), printed by drr config under their kebab names; a key file
// others can read fails drr fetch at startup.
func TestAIFlagsReachEveryPipeCommand(t *testing.T) {
	for _, env := range []string{"DRR_AI_KEY_FILE", "DRR_AI_MODEL", "DRR_AI_EFFORT", "DRR_AI_THINKING", "DRR_AI_TIMEOUT",
		"DRR_AI_DAILY_TOKENS", "DRR_AI_MAX_INPUT", "DRR_AI_BASE_URL"} {
		if v, ok := os.LookupEnv(env); ok {
			os.Unsetenv(env)
			t.Cleanup(func() { os.Setenv(env, v) })
		}
	}
	testGlobals(t, Globals{})
	const src = "ai-key-file: /x/ai-key\nai-model: claude-test-model\n"
	want := aiFlags{AiKeyFile: "/x/ai-key", AiModel: "claude-test-model", AiEffort: "low", AiThinking: "off",
		AiTimeout: time.Minute, AiDailyTokens: 4000000, AiMaxInput: 40000}
	for _, c := range []struct {
		args []string
		ai   func(*CLI) aiFlags
	}{
		{[]string{"serve"}, func(c *CLI) aiFlags { return c.Serve.AI }},
		{[]string{"fetch"}, func(c *CLI) aiFlags { return c.Fetch.AI }},
		{[]string{"mcp"}, func(c *CLI) aiFlags { return c.Mcp.AI }},
		{[]string{"preview", "https://e.example/feed"}, func(c *CLI) aiFlags { return c.Preview.AI }},
		{[]string{"config"}, func(c *CLI) aiFlags { return c.Config.AI }},
	} {
		if got := c.ai(parseWithConfig(t, src, c.args...)); got != want {
			t.Errorf("drr %s: AI flags %+v, want %+v", c.args[0], got, want)
		}
	}

	cli := parseWithConfig(t, src, "config", "ai-key-file")
	if out := captureStdout(t, func() { _ = cli.Config.Run() }); out != "/x/ai-key\n" {
		t.Errorf("drr config ai-key-file printed %q", out)
	}
	cli = parseWithConfig(t, src, "config")
	out := captureStdout(t, func() { _ = cli.Config.Run() })
	if !strings.Contains(out, "\nai-model: claude-test-model\n") || strings.Contains(out, "aimodel") {
		t.Errorf("drr config lists the AI flags wrongly:\n%s", out)
	}

	open := writeTokenFile(t, testAPIKey, 0o644)
	cli = parseWithConfig(t, "ai-key-file: "+open+"\n", "fetch")
	err := cli.Fetch.Run()
	if err == nil || !strings.Contains(err.Error(), "ai key file "+open+": readable or writable by others") {
		t.Fatalf("drr fetch with a world-readable key file = %v, want the key file refused", err)
	}
	if procAI != nil {
		t.Fatal("a refused key file installed an engine")
	}
}

// previewBody renders the CLI preview page of page.
func previewBody(t *testing.T, page previewPage) string {
	t.Helper()
	rec := httptest.NewRecorder()
	previewHandler(page).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	return rec.Body.String()
}

// drr preview without a key runs #ai as a no-op and says so on its page; a
// pipe without #ai shows no banner; a transform the store does not hold is
// refused as with a key.
func TestPreviewBannerWithoutKey(t *testing.T) {
	setupTestDB(t)
	allowLoopback(t)
	putTransform(t, "deals", aiTestSpec)
	feeds := newAIFeeds(t)
	feeds.set("/a", rssOf(lampItem))
	const banner = "AI transforms are off: no ai-key-file"

	page, err := previewPageOf(ctx, "default", []string{"#ai name=deals", "#default"}, "", nil, feeds.url("/a"), false, 0)
	if err != nil {
		t.Fatal(err)
	}
	body := previewBody(t, page)
	if page.AIOff != aiOffNoKey || !strings.Contains(body, banner) || !strings.Contains(body, "the shop") {
		t.Errorf("preview page (AIOff %q) lacks the banner or the post kept as it was:\n%s", page.AIOff, body)
	}
	page, err = previewPageOf(ctx, "default", nil, "", nil, feeds.url("/a"), false, 0)
	if err != nil {
		t.Fatal(err)
	}
	if body := previewBody(t, page); page.AIOff != "" || strings.Contains(body, banner) {
		t.Errorf("a pipe without #ai shows the banner:\n%s", body)
	}
	// A transform name the store does not hold is refused without a key too.
	if _, err := previewPageOf(ctx, "default", []string{"#ai name=deal", "#default"}, "", nil, feeds.url("/a"), false, 0); err == nil ||
		!strings.Contains(err.Error(), `unknown AI transform "deal"`) {
		t.Errorf("keyless preview of a mistyped transform = %v, want it refused", err)
	}
}

// drr preview with a key runs the transform on the posts; a transform the
// store does not hold is refused, as a fetch refuses it.
func TestPreviewRewritesWithKey(t *testing.T) {
	setupTestDB(t)
	allowLoopback(t)
	putTransform(t, "deals", aiTestSpec)
	api := newFakeMessages(t, dealsAnswers)
	useAIKey(t, api.srv.URL)
	feeds := newAIFeeds(t)
	feeds.set("/a", rssOf(lampItem))

	page, err := previewPageOf(ctx, "default", []string{"#ai name=deals", "#default"}, "", nil, feeds.url("/a"), false, 0)
	if err != nil {
		t.Fatal(err)
	}
	if page.AIOff != "" || len(page.Items) != 1 || !strings.Contains(page.Items[0].Content, "<section") {
		t.Fatalf("preview with a key = %+v, want the lamp post as its card", page)
	}
	if _, err := previewPageOf(ctx, "default", []string{"#ai name=nope", "#default"}, "", nil, feeds.url("/a"), false, 0); err == nil ||
		!strings.Contains(err.Error(), `unknown AI transform "nope"`) {
		t.Fatalf("preview of an unknown transform = %v, want it refused", err)
	}
}

// summaryTestSpec is an invented summary-use transform (D156).
const summaryTestSpec = `use: summary
prompt: |
  Summarize the article.
fields:
  lead: text
template: |
  <p data-drr="lead">{{.lead}}</p>
`

// D156: #ai runs only rewrite transforms. A pipe whose #ai step names
// a summary-use transform is refused where a pipe is written (a feed, a
// recipe, over HTTP) and, when one is in the store anyway, where it runs: the
// fetch fails that feed before any request, and a preview is refused, each
// naming the transform and its use. A rewrite transform passes the same
// writes and runs beside it.
func TestAIStepRefusesSummaryTransform(t *testing.T) {
	db, _ := setupTestDB(t)
	stubPassthroughResolve(t)
	allowLoopback(t)
	putTransform(t, "summary", summaryTestSpec)
	putTransform(t, "deals", aiTestSpec)
	api := newFakeMessages(t, dealsAnswers)
	useAIKey(t, api.srv.URL)
	feeds := newAIFeeds(t)
	feeds.set("/a", rssOf(lampItem))
	feeds.set("/b", rssOf(lampItem))

	const writeErr = `pipe step "#ai name=summary": transform "summary" has use "summary"; #ai runs only rewrite transforms`
	if err := (&AddCmd{Title: "S", URL: "https://s.example.com/feed", Pipe: []string{"#ai name=summary", "#sanitize"}}).Run(); err == nil || !strings.Contains(err.Error(), writeErr) {
		t.Fatalf("feed add: err = %v, want %q", err, writeErr)
	}
	if err := (&RecipeSetCmd{Name: "r", Pipe: []string{"#sanitize", "#ai name=deals", "#ai name=summary", "#sanitize"}}).Run(); err == nil || !strings.Contains(err.Error(), writeErr) {
		t.Fatalf("recipe set: err = %v, want %q", err, writeErr)
	}
	rec := doReq(t, newMux(), "PUT", "/api/recipes/r", `{"pipe":["#ai name=summary","#sanitize"]}`)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `transform \"summary\" has use \"summary\"`) {
		t.Fatalf("PUT /api/recipes/r = %d %s, want 400 naming the transform and its use", rec.Code, rec.Body)
	}
	if err := (&RecipeSetCmd{Name: "r", Pipe: []string{"#ai name=deals", "#sanitize"}}).Run(); err != nil {
		t.Fatalf("recipe set with the rewrite transform: %v", err)
	}

	// Below the write check, as a store written by an older drr may hold it.
	a := &Feed{Title: "A", URL: feeds.url("/a"), Pipe: []string{"#ai name=summary", "#default"}}
	b := &Feed{Title: "B", URL: feeds.url("/b"), Pipe: []string{"#ai name=deals", "#default"}}
	seedFeed(t, db, a)
	seedFeed(t, db, b)
	logs := captureLogs(t)

	runAICycle(t)

	const runErr = `AI transform "summary" has use "summary"; #ai runs only rewrite transforms`
	got := reopenDB(t).Feeds()
	if f := got[a.id]; f.FetchError != runErr || f.FailStreak != 1 || f.Total != 0 {
		t.Errorf("feed A: error %q, streak %d, %d articles; want %q, 1, none", f.FetchError, f.FailStreak, f.Total, runErr)
	}
	if n := feeds.count("/a"); n != 0 {
		t.Errorf("feed A's server got %d requests, want none", n)
	}
	if f := got[b.id]; f.FetchError != "" || f.Total != 1 {
		t.Errorf("feed B: error %q, %d articles; want its card", f.FetchError, f.Total)
	}
	if n := len(api.requests()); n != 1 {
		t.Errorf("the API got %d calls, want feed B's one", n)
	}
	if logLine(logs, "level=ERROR", "feed pipeline invalid", `has use \"summary\"`) == "" {
		t.Errorf("no ERROR names the refused transform:\n%s", logs)
	}
	if _, err := previewPageOf(ctx, "default", []string{"#ai name=summary", "#default"}, "", nil, feeds.url("/a"), false, 0); err == nil || err.Error() != runErr {
		t.Fatalf("preview: err = %v, want %q", err, runErr)
	}
}

// D172: a failed #ai call and an unknown transform are noted on the
// item; a kept answer is not a failure and adds nothing.
func TestAIFailureNotesTheItem(t *testing.T) {
	setupTestDB(t)
	putTransform(t, "deals", aiTestSpec)
	var transforms map[string]*aitx.Transform
	if err := withDB(false, func(ctx context.Context, db *DB) (err error) {
		transforms, err = loadTransforms(ctx, db)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	rewrite := func(reply http.HandlerFunc, name string) []mod.Note {
		t.Helper()
		api := newFakeMessages(t, reply)
		useAIKey(t, api.srv.URL)
		r := feedRewriter{run: &aiRun{engine: procAI, transforms: transforms}, feed: "u"}
		item := &mod.RawItem{Title: "Lamp LED", Content: "<p>Lamp LED for 10,83€</p>"}
		r.Rewrite(ctx, name, item)
		return item.Notes
	}

	want := []mod.Note{{Step: "#ai", Kind: "ai-failed", Reason: "api"}}
	if got := rewrite(replyAPIError(http.StatusInternalServerError, "api_error", "boom"), "deals"); !reflect.DeepEqual(got, want) {
		t.Errorf("API 500: notes = %v, want %v", got, want)
	}
	want = []mod.Note{{Step: "#ai", Kind: "ai-failed", Reason: "no-transform"}}
	if got := rewrite(replyMessage("end_turn", answerKeep), "nope"); !reflect.DeepEqual(got, want) {
		t.Errorf("unknown transform: notes = %v, want %v", got, want)
	}
	if got := rewrite(replyMessage("end_turn", answerKeep), "deals"); len(got) != 0 {
		t.Errorf("kept answer: notes = %v, want none", got)
	}
}
