package mod

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/andybalholm/cascadia"
	"github.com/gogs/chardet"
	"golang.org/x/net/html"
	"golang.org/x/net/html/charset"
	"golang.org/x/text/encoding/charmap"
	"golang.org/x/text/encoding/unicode"
)

// A page with real article structure wrapped in nav/footer chrome so the
// extractor has something to distinguish: the <article> body should survive,
// the menu/footer should not.
var readabilityArticleHTML = `<!DOCTYPE html>
<html><head><title>Full Article</title></head>
<body>
<header><nav>HOME ABOUT navigation chrome that is not article content</nav></header>
<article>
<h1>The Real Headline</h1>
<p>` + strings.Repeat("This is the first substantial paragraph of the genuine article body that the extractor should retain in full. ", 6) + `</p>
<p>` + strings.Repeat("A second meaty paragraph continues the story with plenty of additional sentences to keep readability confident. ", 6) + `</p>
<p>` + strings.Repeat("And a closing paragraph wraps things up with even more words for good measure and density. ", 6) + `</p>
</article>
<footer>site-wide copyright boilerplate footer junk</footer>
</body></html>`

func TestReadabilityReplacesTruncatedContent(t *testing.T) {
	allowPrivateForTest(t) // test server is on loopback; opt out of the SSRF guard
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(readabilityArticleHTML))
	}))
	defer srv.Close()

	now := time.Now()
	item := &RawItem{
		GUID:      1,
		Title:     "Truncated",
		Content:   "<p>Teaser only. Read more&hellip;</p>",
		Link:      srv.URL + "/post/1",
		Published: &now,
	}
	if err := Process(context.Background(), "#readability", item); err != nil {
		t.Fatalf("Process: %v", err)
	}
	if !strings.Contains(item.Content, "substantial paragraph") {
		t.Errorf("expected extracted article body, got %q", item.Content)
	}
	if strings.Contains(item.Content, "navigation chrome") || strings.Contains(item.Content, "copyright boilerplate") {
		t.Errorf("readability should have dropped nav/footer, got %q", item.Content)
	}
	// D172: a page that was read whole leaves no note.
	if len(item.Notes) != 0 {
		t.Errorf("a successful extraction wrote notes: %v", item.Notes)
	}
}

// modRoundTripFunc adapts a function to http.RoundTripper for tests.
type modRoundTripFunc func(*http.Request) (*http.Response, error)

func (f modRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// TestFetchReadableNonHTTPLinkFailOpen pins the non-http(s) Link fail-open:
// fetchReadable returns ("", nil) before building any request, so #readability
// keeps the original content and issues NO network call.
func TestFetchReadableNonHTTPLinkFailOpen(t *testing.T) {
	client := &http.Client{Transport: modRoundTripFunc(func(r *http.Request) (*http.Response, error) {
		t.Fatalf("no request should be issued for a non-http link, got %s", r.URL)
		return nil, nil
	})}
	for _, link := range []string{"ftp://x/y", "mailto:a@b.c", "://nohost", ""} {
		got, _, err := fetchReadable(context.Background(), client, link, 1<<20, "ua", nil)
		if !errors.Is(err, errNoLink) {
			t.Errorf("fetchReadable(%q) err = %v, want errNoLink", link, err)
		}
		if got != "" {
			t.Errorf("fetchReadable(%q) = %q, want empty (nothing to extract)", link, got)
		}
	}
}

func TestReadabilityEmptyLinkIsNoop(t *testing.T) {
	now := time.Now()
	item := &RawItem{GUID: 2, Title: "T", Content: "<p>original</p>", Link: "", Published: &now}
	if err := Process(context.Background(), "#readability", item); err != nil {
		t.Fatalf("Process: %v", err)
	}
	if item.Content != "<p>original</p>" {
		t.Errorf("empty link should be a no-op, got %q", item.Content)
	}
}

func TestReadabilityFailsOpenOnHTTPError(t *testing.T) {
	allowPrivateForTest(t) // test server is on loopback; opt out of the SSRF guard
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "boom", http.StatusInternalServerError)
	}))
	defer srv.Close()

	now := time.Now()
	item := &RawItem{GUID: 3, Title: "T", Content: "<p>keep me</p>", Link: srv.URL, Published: &now}
	if err := Process(context.Background(), "#readability", item); err != nil {
		t.Fatalf("Process should fail open, got err: %v", err)
	}
	if item.Content != "<p>keep me</p>" {
		t.Errorf("content should be preserved on fetch error, got %q", item.Content)
	}
}

func TestReadabilityTimeoutParamFailsOpen(t *testing.T) {
	// Handler stalls well past the configured timeout so the request context
	// deadline trips first; the module must keep the original content.
	allowPrivateForTest(t) // test server is on loopback; opt out of the SSRF guard
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		time.Sleep(200 * time.Millisecond)
		_, _ = w.Write([]byte(readabilityArticleHTML))
	}))
	defer srv.Close()

	now := time.Now()
	item := &RawItem{GUID: 1, Title: "T", Content: "<p>keep me</p>", Link: srv.URL, Published: &now}
	if err := Process(context.Background(), "#readability timeout=1ms", item); err != nil {
		t.Fatalf("Process should fail open on timeout, got err: %v", err)
	}
	if item.Content != "<p>keep me</p>" {
		t.Errorf("content should be preserved when the fetch times out, got %q", item.Content)
	}
}

func TestReadabilityMaxBodyParamTruncates(t *testing.T) {
	allowPrivateForTest(t) // test server is on loopback; opt out of the SSRF guard
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(readabilityArticleHTML))
	}))
	defer srv.Close()

	now := time.Now()
	item := &RawItem{GUID: 1, Title: "T", Content: "<p>teaser</p>", Link: srv.URL, Published: &now}
	// A 10-byte cap truncates the document before the <article> body, so there
	// is nothing to extract and the original content survives — proving maxbody
	// is wired (the default cap replaces it, see TestReadabilityReplaces...).
	if err := Process(context.Background(), "#readability maxbody=10", item); err != nil {
		t.Fatalf("Process: %v", err)
	}
	if strings.Contains(item.Content, "substantial paragraph") {
		t.Errorf("maxbody=10 should have prevented extraction, got %q", item.Content)
	}
}

func TestReadabilityUAParam(t *testing.T) {
	// Some WAFs 406 on UA keywords (a production deals site blocks "extractor"), so
	// ua= overrides the request User-Agent per pipeline position. The value is
	// quoted because real UAs contain spaces — this also exercises the
	// quote-aware param tokenizer end-to-end through Process.
	allowPrivateForTest(t) // test server is on loopback; opt out of the SSRF guard
	var mu sync.Mutex
	var agents []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		agents = append(agents, r.Header.Get("User-Agent"))
		mu.Unlock()
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(readabilityArticleHTML))
	}))
	defer srv.Close()

	now := time.Now()

	item := &RawItem{GUID: 1, Title: "T", Content: "<p>teaser</p>", Link: srv.URL, Published: &now}
	if err := Process(context.Background(), `#readability ua="Custom Agent/2.0 (Test)"`, item); err != nil {
		t.Fatalf("Process with ua=: %v", err)
	}
	if !strings.Contains(item.Content, "substantial paragraph") {
		t.Errorf("quoted ua= token should still extract, got %q", item.Content)
	}

	item2 := &RawItem{GUID: 2, Title: "T", Content: "<p>teaser</p>", Link: srv.URL, Published: &now}
	if err := Process(context.Background(), "#readability", item2); err != nil {
		t.Fatalf("Process without ua=: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(agents) != 2 {
		t.Fatalf("expected 2 requests, got %d", len(agents))
	}
	if agents[0] != "Custom Agent/2.0 (Test)" {
		t.Errorf("ua= override not sent: got %q", agents[0])
	}
	if agents[1] != readabilityUserAgent {
		t.Errorf("absent ua= should keep the default identity: got %q", agents[1])
	}
}

// A page whose genuine article body is short while sidebar/widget chrome is
// text-dense — the readability heuristic picks the wrong block on such pages
// (deal blogs), which is what selector= exists to override.
var readabilityShortBodyHTML = `<!DOCTYPE html>
<html><head><title>Deal</title></head>
<body>
<div class="widget"><h3>MOST VIEWED</h3>
<p>` + strings.Repeat("Dense sidebar widget text that out-scores a two-sentence deal body in the readability candidate ranking. ", 12) + `</p>
</div>
<div class="pic"><img src="x.jpg"></div>
<div class="entry-content"><div class="inner"><p>The gadget drops to 1,89&euro; on Amazon, 21% off its usual price.</p><p>Deal body second sentence.</p></div></div>
<footer>copyright</footer>
</body></html>`

func TestReadabilitySelectorParam(t *testing.T) {
	allowPrivateForTest(t) // test server is on loopback; opt out of the SSRF guard
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(readabilityShortBodyHTML))
	}))
	defer srv.Close()

	now := time.Now()
	item := &RawItem{GUID: 1, Title: "T", Content: "<p>teaser</p>", Link: srv.URL, Published: &now}
	if err := Process(context.Background(), "#readability selector=div.entry-content", item); err != nil {
		t.Fatalf("Process: %v", err)
	}
	if !strings.Contains(item.Content, "drops to 1,89") || !strings.Contains(item.Content, "second sentence") {
		t.Errorf("selector should extract the entry-content body, got %q", item.Content)
	}
	if strings.Contains(item.Content, "Dense sidebar widget") {
		t.Errorf("selector must bypass the heuristic entirely, got %q", item.Content)
	}
}

func TestReadabilitySelectorUnionConcatenatesMatches(t *testing.T) {
	// selector= concatenates EVERY match in document order — how disjoint
	// blocks (hero image + article body) become one article. A production deals
	// site keeps its product image outside the articleBody block, which is the
	// real-world case behind this.
	allowPrivateForTest(t) // test server is on loopback; opt out of the SSRF guard
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(readabilityShortBodyHTML))
	}))
	defer srv.Close()

	now := time.Now()
	item := &RawItem{GUID: 1, Title: "T", Content: "<p>teaser</p>", Link: srv.URL, Published: &now}
	if err := Process(context.Background(), "#readability selector=div.pic,div.entry-content", item); err != nil {
		t.Fatalf("Process: %v", err)
	}
	img := strings.Index(item.Content, `img src="`+srv.URL+`/x.jpg"`)
	body := strings.Index(item.Content, "drops to 1,89")
	if img < 0 || body < 0 {
		t.Fatalf("expected image and body, got %q", item.Content)
	}
	if img > body {
		t.Errorf("blocks must keep document order (image first), got %q", item.Content)
	}
	if strings.Contains(item.Content, "Dense sidebar widget") {
		t.Errorf("union must not pull unselected blocks, got %q", item.Content)
	}
}

func TestReadabilitySelectorNestedMatchFoldsIntoAncestor(t *testing.T) {
	// A match inside an already-matched block is that block's content — it
	// must not render a second copy.
	allowPrivateForTest(t) // test server is on loopback; opt out of the SSRF guard
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(readabilityShortBodyHTML))
	}))
	defer srv.Close()

	now := time.Now()
	item := &RawItem{GUID: 1, Title: "T", Content: "<p>teaser</p>", Link: srv.URL, Published: &now}
	if err := Process(context.Background(), "#readability selector=div.entry-content,div.inner", item); err != nil {
		t.Fatalf("Process: %v", err)
	}
	if got := strings.Count(item.Content, "second sentence"); got != 1 {
		t.Errorf("nested match duplicated content %d times: %q", got, item.Content)
	}
}

func TestReadabilitySelectorChildlessMatchRendersElement(t *testing.T) {
	// A matched void/childless element (<img>) has no inner HTML — the
	// element itself is the content.
	allowPrivateForTest(t) // test server is on loopback; opt out of the SSRF guard
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(readabilityShortBodyHTML))
	}))
	defer srv.Close()

	now := time.Now()
	item := &RawItem{GUID: 1, Title: "T", Content: "<p>teaser</p>", Link: srv.URL, Published: &now}
	if err := Process(context.Background(), "#readability selector=img", item); err != nil {
		t.Fatalf("Process: %v", err)
	}
	if !strings.Contains(item.Content, `img src="`+srv.URL+`/x.jpg"`) {
		t.Errorf("childless match should render the element itself, got %q", item.Content)
	}
}

// D182: a match renders whole, so a group of siblings keeps its
// wrappers, a link its href, a quote its class.
func TestReadabilitySelectorKeepsTheMatchedElements(t *testing.T) {
	page := `<!DOCTYPE html><html><head><title>T</title></head><body>
<div class="entry-content"><p>First para.</p><figure><img src="a.jpg"></figure>
<blockquote class="twitter-tweet"><p>Quoted.</p></blockquote><div class="ad">Ad</div></div>
<a class="buy" href="/go">Buy now</a><s class="old">9 EUR</s>
</body></html>`
	cases := []struct {
		name, sel string
		want      []string
		not       []string
	}{
		{"siblings keep their wrappers", "div.entry-content > p, div.entry-content > figure, div.entry-content > blockquote",
			[]string{"<p>First para.</p>", "<figure>", `<blockquote class="twitter-tweet"><p>Quoted.</p></blockquote>`}, []string{"Ad", `class="entry-content"`}},
		{"a link keeps its href", "a.buy", []string{`<a class="buy" href="`, `/go">Buy now</a>`}, nil},
		{"a strikethrough survives", "s.old", []string{`<s class="old">9 EUR</s>`}, nil},
		{"a container keeps its own element", "div.entry-content", []string{`<div class="entry-content"><p>First para.</p>`, `<div class="ad">Ad</div></div>`}, nil},
		{"a nested match is not repeated", "div.entry-content, p, blockquote", nil, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			doc, err := html.Parse(strings.NewReader(page))
			if err != nil {
				t.Fatal(err)
			}
			sel, err := cascadia.ParseGroup(c.sel)
			if err != nil {
				t.Fatal(err)
			}
			got, err := extractSelector(doc, sel)
			if err != nil {
				t.Fatal(err)
			}
			for _, w := range c.want {
				if !strings.Contains(got, w) {
					t.Errorf("%q lacks %q", got, w)
				}
			}
			for _, n := range c.not {
				if strings.Contains(got, n) {
					t.Errorf("%q holds %q", got, n)
				}
			}
			if c.name == "a nested match is not repeated" {
				if n := strings.Count(got, "First para."); n != 1 {
					t.Errorf("First para. x%d in %q", n, got)
				}
				if !strings.HasPrefix(got, `<div class="entry-content">`) {
					t.Errorf("got %q, want the container whole", got)
				}
			}
		})
	}
}

// D182: a match renders whole, so a blank one is not empty HTML;
// matches that hold neither text nor media (script, style and comments count
// as nothing, as for #strip) are no article, while one media element is
// content, and a blank match beside a full one is kept with it.
func TestReadabilitySelectorBlankMatchIsNoArticle(t *testing.T) {
	cases := []struct {
		name, body, sel string
		want            string // "" = errNoArticle
	}{
		{"blank container", "<div id=\"c\">\n   \n</div>", "div#c", ""},
		{"empty wrappers, a rule and a break", `<div id="c"><div><p> </p></div><br><hr></div>`, "div#c", ""},
		{"comment, script and style", `<div id="c"><!-- x --><script>var a = "text";</script><style>p{}</style></div>`, "div#c", ""},
		{"two blank matches", `<div class="c"> </div><div class="c"><span></span></div>`, "div.c", ""},
		{"an image only", `<div id="c"><figure><img src="https://example.com/a.jpg"></figure></div>`, "div#c", `<img src="https://example.com/a.jpg"/>`},
		{"a blank match beside a full one", `<div id="c"> </div><div id="d"><p>Story.</p></div>`, "div#c, div#d", "<p>Story.</p>"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			doc, err := html.Parse(strings.NewReader("<html><body>" + c.body + "</body></html>"))
			if err != nil {
				t.Fatal(err)
			}
			sel, err := cascadia.ParseGroup(c.sel)
			if err != nil {
				t.Fatal(err)
			}
			got, err := extractSelector(doc, sel)
			if c.want == "" {
				if !errors.Is(err, errNoArticle) {
					t.Errorf("got %q, %v; want errNoArticle", got, err)
				}
				return
			}
			if err != nil || !strings.Contains(got, c.want) {
				t.Errorf("got %q, %v; want it to hold %q", got, err, c.want)
			}
		})
	}
}

func TestReadabilitySelectorNoMatchKeepsOriginal(t *testing.T) {
	allowPrivateForTest(t) // test server is on loopback; opt out of the SSRF guard
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(readabilityShortBodyHTML))
	}))
	defer srv.Close()

	now := time.Now()
	item := &RawItem{GUID: 1, Title: "T", Content: "<p>keep me</p>", Link: srv.URL, Published: &now}
	// No fallback to the heuristic on a selector miss: a typo'd selector must
	// surface as "content never changes" (plus a WARN), not as silently
	// different extraction behavior.
	if err := Process(context.Background(), "#readability selector=div.nope", item); err != nil {
		t.Fatalf("Process should fail open on selector miss, got err: %v", err)
	}
	if item.Content != "<p>keep me</p>" {
		t.Errorf("selector miss should keep original content, got %q", item.Content)
	}
}

func TestReadabilityDefaultUAAvoidsScraperKeywords(t *testing.T) {
	// Keyword-scanning WAFs block scraper-sounding UA tokens with a 406
	// (a production deals site rejects any UA containing "extractor"), so the
	// default identity must stay keyword-free while still honestly naming
	// drr. TestReadabilityUAParam pins that this constant is what actually
	// rides the wire when ua= is absent.
	for _, kw := range []string{"extractor", "scraper", "crawler", "spider"} {
		if strings.Contains(strings.ToLower(readabilityUserAgent), kw) {
			t.Errorf("default UA contains WAF-trigger keyword %q: %q", kw, readabilityUserAgent)
		}
	}
	if !strings.Contains(readabilityUserAgent, "drr/") {
		t.Errorf("default UA should still identify drr: %q", readabilityUserAgent)
	}
}

func TestReadabilityRejectsBadParams(t *testing.T) {
	now := time.Now()
	for _, token := range []string{
		"#readability foo=bar",      // unknown key
		"#readability timeout=abc",  // unparseable duration
		"#readability maxbody=12xb", // unparseable size
		"#readability timeout",      // bare flag where a duration is required
		"#readability ua=",          // explicitly empty UA
		`#readability ua="x`,        // unterminated quote
		"#readability selector=[",   // unparseable CSS selector
	} {
		item := &RawItem{GUID: 1, Title: "T", Content: "<p>x</p>", Link: "http://example.com", Published: &now}
		if err := Process(context.Background(), token, item); err == nil {
			t.Errorf("token %q: expected a configuration error", token)
		}
	}
}

func TestReadabilityPreservesGUIDAndPublished(t *testing.T) {
	allowPrivateForTest(t) // test server is on loopback; opt out of the SSRF guard
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(readabilityArticleHTML))
	}))
	defer srv.Close()

	now := time.Now()
	item := &RawItem{GUID: 42, Title: "T", Content: "<p>teaser</p>", Link: srv.URL, Published: &now}
	if err := Process(context.Background(), "#readability", item); err != nil {
		t.Fatalf("Process: %v", err)
	}
	if item.GUID != 42 {
		t.Errorf("GUID changed: got %d", item.GUID)
	}
	if item.Published == nil || !item.Published.Equal(now) {
		t.Errorf("Published changed: got %v", item.Published)
	}
}

// redirectedPage serves page at /articles/2026/deal on one server and returns
// a link on ANOTHER server that redirects there, so a reference resolved
// against the link instead of the page names the wrong host.
func redirectedPage(t *testing.T, page []byte, contentType string) (link, final string) {
	t.Helper()
	allowPrivateForTest(t) // test servers are on loopback; opt out of the SSRF guard
	dst := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/articles/2026/deal" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", contentType)
		_, _ = w.Write(page)
	}))
	t.Cleanup(dst.Close)
	src := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, dst.URL+"/articles/2026/deal", http.StatusMovedPermanently)
	}))
	t.Cleanup(src.Close)
	return src.URL + "/post/1", dst.URL
}

// The selected region of a deals page publishes its most useful references
// root-relative: the outbound deal link, the store logo, a lazy image and a
// srcset. The reader drops a same-origin URL and the always-on absolutizer ran
// before #readability replaced the content, so selector= must resolve them
// itself — against the page it fetched, after redirects, not the feed's link.
func TestReadabilitySelectorAbsolutizesAgainstFinalURL(t *testing.T) {
	page := `<!DOCTYPE html><html><head><title>Deal</title></head><body>
<div class="entry-content"><p>Deal body.</p>
<a href="/salir/123">Go to the deal</a> <a href="more/details">details</a> <a href="#comments">comments</a>
<img src="/logos/store.png">
<img src="data:image/gif;base64,R0lGOD" data-src="/img/lazy.jpg">
<img srcset="/img/a-320.jpg 320w, /img/a-640.jpg 640w">
</div></body></html>`
	link, final := redirectedPage(t, []byte(page), "text/html; charset=utf-8")

	item := &RawItem{GUID: 1, Title: "T", Content: "<p>teaser</p>", Link: link}
	if err := Process(context.Background(), "#readability selector=div.entry-content", item); err != nil {
		t.Fatalf("Process: %v", err)
	}
	for _, want := range []string{
		`href="` + final + `/salir/123"`,
		`href="` + final + `/articles/2026/more/details"`, // path-relative: the final URL's directory
		`href="#comments"`,
		`src="` + final + `/logos/store.png"`,
		`data-src="` + final + `/img/lazy.jpg"`,
		`srcset="` + final + `/img/a-320.jpg 320w, ` + final + `/img/a-640.jpg 640w"`,
	} {
		if !strings.Contains(item.Content, want) {
			t.Errorf("missing %s in %q", want, item.Content)
		}
	}
	if strings.Contains(item.Content, strings.TrimSuffix(link, "/post/1")) {
		t.Errorf("a reference resolved against the pre-redirect link: %q", item.Content)
	}
}

// A lazy image's <noscript> fallback (the usual WordPress lazy-load markup)
// names its file root-relative too. The parser keeps a noscript payload as raw
// text, so a walk over elements never reaches it: unless page mode resolves
// inside it, #unlazy compares the promoted absolute data-src with a relative
// fallback, sees two files and unwraps a duplicate the reader cannot load —
// captioned with its alt, forever, in an article that is never rewritten. A
// fallback that is the only source of its image is unwrapped resolved.
func TestReadabilitySelectorResolvesNoscriptFallbacks(t *testing.T) {
	page := `<!DOCTYPE html><html><head><title>Deal</title></head><body><div class="c">` +
		`<img src="data:image/gif;base64,R0lGOD" data-src="/img/x.jpg" alt="Store logo">` +
		`<noscript><img src="/img/x.jpg" alt="Store logo"></noscript>` +
		`<p><img src="data:image/gif;base64,R0lGOD" class="lazyload"></p>` +
		`<noscript><img src="/img/only.jpg" alt="Only here"></noscript>` +
		`</div></body></html>`
	link, final := redirectedPage(t, []byte(page), "text/html; charset=utf-8")

	item := &RawItem{GUID: 1, Title: "T", Content: "<p>teaser</p>", Link: link}
	s := NewSession(item)
	runAll(t, s, "#readability selector=div.c", "#unlazy")
	s.Close()
	if n := strings.Count(item.Content, "/img/x.jpg"); n != 2 { // the promoted src and the data-src it came from
		t.Errorf("want one <img> naming x.jpg (src + data-src), got %d mentions in %q", n, item.Content)
	}
	for _, want := range []string{
		`src="` + final + `/img/x.jpg"`,
		`<img src="` + final + `/img/only.jpg" alt="Only here"/>`,
	} {
		if !strings.Contains(item.Content, want) {
			t.Errorf("missing %s in %q", want, item.Content)
		}
	}
	if strings.Contains(item.Content, `src="/`) || strings.Contains(item.Content, "<noscript") {
		t.Errorf("a relative fallback survived: %q", item.Content)
	}
}

// The heuristic path resolves against the final URL too, lazy-load attributes
// included (go-readability resolves src/href/srcset itself, but against the
// URL it is handed and never a data-src #unlazy later promotes).
func TestReadabilityHeuristicAbsolutizesAgainstFinalURL(t *testing.T) {
	page := strings.Replace(readabilityArticleHTML, "<h1>The Real Headline</h1>",
		`<h1>The Real Headline</h1><p><a href="/salir/9">deal</a> <img src="/img/hero.jpg"> `+
			`<img src="/img/spacer.gif" data-src="/img/lazy.jpg"></p>`, 1)
	link, final := redirectedPage(t, []byte(page), "text/html; charset=utf-8")

	item := &RawItem{GUID: 1, Title: "T", Content: "<p>teaser</p>", Link: link}
	if err := Process(context.Background(), "#readability", item); err != nil {
		t.Fatalf("Process: %v", err)
	}
	if !strings.Contains(item.Content, "substantial paragraph") {
		t.Fatalf("expected the extracted body, got %q", item.Content)
	}
	for _, want := range []string{
		`href="` + final + `/salir/9"`,
		`src="` + final + `/img/hero.jpg"`,
		`data-src="` + final + `/img/lazy.jpg"`,
	} {
		if !strings.Contains(item.Content, want) {
			t.Errorf("missing %s in %q", want, item.Content)
		}
	}
	if strings.Contains(item.Content, strings.TrimSuffix(link, "/post/1")) {
		t.Errorf("a reference resolved against the pre-redirect link: %q", item.Content)
	}
}

// selector= parses with the heuristic path's charset detection: a Latin-1
// page's accented text arrives as UTF-8, not as invalid bytes.
func TestReadabilitySelectorDetectsCharset(t *testing.T) {
	page := `<!DOCTYPE html><html><head><meta charset="iso-8859-1"><title>Oferta</title></head><body>` +
		`<div class="entry-content"><p>` +
		strings.Repeat("El teléfono baja de precio: está rebajado, además el envío es gratis en España. ", 8) +
		`</p></div></body></html>`
	latin1, err := charmap.ISO8859_1.NewEncoder().String(page)
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	link, _ := redirectedPage(t, []byte(latin1), "text/html")

	item := &RawItem{GUID: 1, Title: "T", Content: "<p>teaser</p>", Link: link}
	if err := Process(context.Background(), "#readability selector=div.entry-content", item); err != nil {
		t.Fatalf("Process: %v", err)
	}
	if !utf8.ValidString(item.Content) || !strings.Contains(item.Content, "El teléfono baja de precio") {
		t.Errorf("Latin-1 text not decoded: %q", item.Content)
	}
}

// A RoundTripper that leaves Response.Request unset (http.Transport always
// sets it) gives no final URL: the page then resolves against the link.
func TestFetchReadableWithoutResponseRequestUsesTheLink(t *testing.T) {
	client := &http.Client{Transport: modRoundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     http.Header{"Content-Type": {"text/html; charset=utf-8"}},
			Body:       io.NopCloser(strings.NewReader(`<div class="c"><a href="/salir/1">deal</a></div>`)),
		}, nil
	})}
	sel, err := cascadia.ParseGroup("div.c")
	if err != nil {
		t.Fatal(err)
	}
	got, _, err := fetchReadable(context.Background(), client, "https://example.com/post/1", 1<<20, "ua", sel)
	if err != nil {
		t.Fatalf("fetchReadable: %v", err)
	}
	if want := `<div class="c"><a href="https://example.com/salir/1">deal</a></div>`; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

// A done context is not a failed extraction: the step returns ctx.Err() so the
// cycle records nothing instead of storing the teaser (D102).
func TestReadabilityCancelledContextReturnsErr(t *testing.T) {
	allowPrivateForTest(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(readabilityArticleHTML))
	}))
	defer srv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	item := &RawItem{GUID: 4, Content: "<p>teaser</p>", Link: srv.URL}
	if err := Process(ctx, "#readability", item); !errors.Is(err, context.Canceled) {
		t.Fatalf("Process err = %v, want context.Canceled", err)
	}
}

// amplifyingPages are pages whose tree could amplify (D110): as their bytes
// show, and only once ParsePage has decoded them in the charset it picks,
// removed their soft hyphens and normalized them, which turns a '<', U+00AD,
// 'b' into a tag. All but the first are viewsOnly: a scan of their bytes
// passes them. The single-byte and EUC-KR pages declare their charset: left
// to the guess, their bytes read as Big5 and Shift_JIS, where they hold no tag
// (D188).
func amplifyingPages(t *testing.T) map[string][]byte {
	t.Helper()
	page := func(body string) string {
		return "<!DOCTYPE html><html><head><title>T</title></head><body><article>" + body + "</article></body></html>"
	}
	declared := func(label, body string) string {
		return strings.Replace(page(body), "<head>", `<head><meta charset="`+label+`">`, 1)
	}
	utf16, err := unicode.UTF16(unicode.LittleEndian, unicode.UseBOM).NewEncoder().String(page(pile(500, 32<<10, boldID)))
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	return map[string][]byte{
		"500 distinct b": []byte(page(pile(500, 64<<10, boldID))),
		"500 distinct b behind soft hyphens": []byte(page(pile(500, 64<<10, func(i int) string {
			return fmt.Sprintf("<\u00adb id=\"%d\">", i)
		}))),
		"500 distinct b in UTF-16": []byte(utf16),
		// Two JIS X 0208 characters read as "<!--" by a scan of the bytes,
		// whose comment would swallow the tags after them.
		"500 distinct b behind ISO-2022-JP": []byte(page("\x1b$B<!--\x1b(B" + pile(500, 32<<10, boldID))),
		// The single-byte charsets' soft hyphen, and EUC-KR's.
		"500 distinct b behind Latin-1 soft hyphens": []byte(declared("iso-8859-1", pile(500, 64<<10, func(i int) string {
			return fmt.Sprintf("<\xadb id=\"%d\">", i)
		}))),
		"500 distinct b behind EUC-KR soft hyphens": []byte(declared("euc-kr", pile(500, 64<<10, func(i int) string {
			return fmt.Sprintf("<\xa1\xa9b id=\"%d\">", i)
		}))),
	}
}

// viewsOnly are the amplifyingPages a scan of their bytes passes.
var viewsOnly = []string{
	"500 distinct b behind soft hyphens", "500 distinct b in UTF-16",
	"500 distinct b behind ISO-2022-JP", "500 distinct b behind Latin-1 soft hyphens",
	"500 distinct b behind EUC-KR soft hyphens",
}

// TestReadabilityRefusesAnAmplifyingPage (D110): #readability refuses such a
// page before its tree is built, keeping the item's content, at a cost linear
// in the page.
func TestReadabilityRefusesAnAmplifyingPage(t *testing.T) {
	for name, page := range amplifyingPages(t) {
		t.Run(name, func(t *testing.T) {
			link, _ := redirectedPage(t, page, "text/html")
			item := &RawItem{GUID: 1, Title: "T", Content: "<p>teaser</p>", Link: link}
			var err error
			got := allocated(func() { err = Process(context.Background(), "#readability", item) })
			if err != nil {
				t.Fatalf("Process: %v", err)
			}
			if item.Content != "<p>teaser</p>" {
				t.Errorf("content replaced: %.200q", item.Content)
			}
			if bound := 2 * linearAlloc * uint64(len(page)); !raceEnabled && got > bound {
				t.Errorf("allocated %d bytes from a %d-byte page, want at most %d", got, len(page), bound)
			}
		})
	}
}

// TestParsePageRefusesAnAmplifyingPage (D110, D188): ParsePage
// picks one reading of the page and scans exactly the text it then parses, so
// neither caller scans first. The viewsOnly pages pass a scan of their bytes,
// so only their decoded text flags them; ordinary pages in other encodings
// parse.
func TestParsePageRefusesAnAmplifyingPage(t *testing.T) {
	pages := amplifyingPages(t)
	for name, page := range pages {
		if doc, err := ParsePage(page, "text/html"); !errors.Is(err, ErrAmplifies) || doc != nil {
			t.Errorf("%s: ParsePage = %v, %v; want ErrAmplifies", name, doc != nil, err)
		}
	}
	for _, name := range viewsOnly {
		if page := pages[name]; scanTree(bytes.NewReader(page), len(page)).reason != "" {
			t.Errorf("%s: its bytes alone flag it, so it no longer tests a decoded reading", name)
		}
	}
	latin1, err := charmap.ISO8859_1.NewEncoder().String(readabilityArticleHTML + "<p>Teléfono rebajado, envío gratis.\u00ad</p>")
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	for name, page := range map[string]string{
		"utf-8":  readabilityArticleHTML + "<p>日本語のテキスト、Teléfono\u00ad.</p>",
		"latin1": latin1,
		"ascii":  readabilityArticleHTML,
	} {
		if _, err := ParsePage([]byte(page), "text/html"); err != nil {
			t.Errorf("%s: an ordinary page refused: %v", name, err)
		}
	}
}

// TestParsePageScansTheHeaderDecodedText (D110, D176): a charset named
// by the header is a reading no scan of the bytes makes. 40 distinct <b id> in
// UTF-16LE without a byte order mark pass a scan of the bytes, yet decode to
// markup that amplifies: ParsePage scans the decoded text and refuses it. The
// same page without the tags parses.
func TestParsePageScansTheHeaderDecodedText(t *testing.T) {
	const ctype = "text/html; charset=utf-16le"
	enc := func(markup string) []byte {
		b, err := unicode.UTF16(unicode.LittleEndian, unicode.IgnoreBOM).NewEncoder().Bytes([]byte(markup))
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	var bold strings.Builder
	for i := range 40 {
		fmt.Fprintf(&bold, `<b id="%d">`, i)
	}
	markup := "<html><body><p>A story sentence long enough to count.</p>" + bold.String() + "</body></html>"
	page := enc(markup)
	if bytesFlag := scanTree(bytes.NewReader(page), len(page)).reason != ""; !Amplifies(markup) || bytesFlag {
		t.Fatalf("probe: Amplifies(markup) = %v, a scan of the bytes flags = %v; want true, false", Amplifies(markup), bytesFlag)
	}
	if doc, err := ParsePage(page, ctype); !errors.Is(err, ErrAmplifies) || doc != nil {
		t.Fatalf("ParsePage = %v, %v; want ErrAmplifies", doc, err)
	}
	doc, err := ParsePage(enc("<html><body><p>A story sentence long enough to count.</p></body></html>"), ctype)
	if err != nil || !strings.Contains(subtreeText(doc), "A story sentence") {
		t.Fatalf("ordinary UTF-16LE page: %v", err)
	}
}

// TestParsePageLatin1HeaderGivesWayToUTF8 (D176, replay M3; D188):
// a charset WHATWG reads as windows-1252, named by the header or a meta,
// over bytes that are mostly UTF-8 above 0x7F is contradicted by them and
// gives way to the next source; Latin-1 is a common server default. A meta
// counts as Chrome reads it: any in the first 1024 bytes, past them only in
// the head. Bytes that are not mostly UTF-8 keep the header's reading, as
// does every other header charset.
func TestParsePageLatin1HeaderGivesWayToUTF8(t *testing.T) {
	const story = "<p>El Banco de España publicó el informe.</p>"
	const utf8Text, latin1Text = "El Banco de España publicó", "El Banco de EspaÃ±a publicÃ³"
	latin1 := func(s string) string { // every rune of s is below U+0100
		out := make([]byte, 0, len(s))
		for _, r := range s {
			out = append(out, byte(r))
		}
		return string(out)
	}
	for _, tc := range []struct {
		name, page, ctype, want string
	}{
		{"meta charset", `<html><head><meta charset="utf-8"></head><body>` + story, "text/html; charset=ISO-8859-1", utf8Text},
		{"http-equiv", `<html><head><meta http-equiv="Content-Type" content="text/html; charset=UTF-8"></head><body>` + story,
			"text/html; charset=windows-1252", utf8Text},
		{"a latin1 label", `<html><head><meta charset="utf8"></head><body>` + story, "text/html; charset=latin1", utf8Text},
		{"no meta", `<html><head><title>x</title></head><body>` + story, "text/html; charset=ISO-8859-1", utf8Text},
		// D188: a meta that names windows-1252 too is contradicted
		// by the bytes as the header is.
		{"meta windows-1252", `<html><head><meta charset="windows-1252"></head><body>` + story, "text/html; charset=ISO-8859-1", utf8Text},
		{"a meta in the body", `<html><body><meta charset="windows-1252">` + story, "text/html; charset=ISO-8859-1", utf8Text},
		// D188: a stray byte does not make UTF-8 text Latin-1.
		{"a stray byte", `<html><head></head><body>` + story + "<p>\x93cita</p>", "text/html; charset=ISO-8859-1", utf8Text},
		{"Latin-1 bytes", latin1(`<html><head><meta charset="utf-8"></head><body>` + story), "text/html; charset=ISO-8859-1", utf8Text},
		// D188: only windows-1252 gives way to UTF-8 text; a few
		// ISO-8859-2 letters can pair into valid UTF-8.
		{"another header charset", `<html><head><meta charset="utf-8"></head><body>` + story, "text/html; charset=iso-8859-2", "El Banco de EspaĂąa"},
		{"ISO-8859-2 letters that pair as UTF-8", "<p>G\xd3\xa3KA</p>", "text/html; charset=iso-8859-2", "GÓŁKA"},
		{"Latin-1 bytes with a Latin-1 meta", latin1(`<html><head><meta charset="windows-1252"></head><body>` + story), "text/html; charset=ISO-8859-1", utf8Text},
	} {
		doc, err := ParsePage([]byte(tc.page), tc.ctype)
		if err != nil || !strings.Contains(subtreeText(doc), tc.want) {
			t.Errorf("%s: %q, %v; want %q", tc.name, subtreeText(doc), err, tc.want)
		}
	}
}

// TestParsePageReadsTheDeclaredCharset (D187, D188): a page is
// decoded in the charset pageCharset picks: its byte order mark, else the
// header's charset, else its meta's as Chrome reads one, a label the bytes
// contradict skipped, else UTF-8 for UTF-8 text and an escape-free 7-bit page,
// else the guess, else windows-1252. The guess alone read a short UTF-8 page
// with three accented letters as Latin-1.
func TestParsePageReadsTheDeclaredCharset(t *testing.T) {
	const story = "<p>El Banco de España publicó el informe anual sobre la economía.</p>"
	const storyText = "El Banco de España publicó el informe anual sobre la economía."
	const deal = "<p>Precio: 44,99 € y “envío” gratis — oferta de hoy.</p>"
	const dealText = "Precio: 44,99 € y “envío” gratis — oferta de hoy."
	cp1252 := func(s string) string {
		out, err := charmap.Windows1252.NewEncoder().String(s)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	// The guess misreads a short Czech page; its meta must decide.
	const czech = "Příliš žluťoučký kůň úpěl ďábelské ódy."
	cp1250 := func(s string) string {
		out, err := charmap.Windows1250.NewEncoder().String(s)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	// The guess finds no charset at all in a short Polish page.
	const polishText = "Zażółć gęślą jaźń."
	latin2 := func(s string) string {
		out, err := charmap.ISO8859_2.NewEncoder().String(s)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	polish := latin2("<html><body><p>" + polishText + "</p></body></html>")
	polishAs1252, err := charmap.Windows1252.NewDecoder().String(latin2(polishText))
	if err != nil {
		t.Fatal(err)
	}
	long := "<p>" + strings.Repeat("El teléfono baja de precio: está rebajado, además el envío es gratis en España. ", 8) + "</p>"
	for _, tc := range []struct {
		name, page, ctype, want string
	}{
		{"the header", "<html><body>" + story, "text/html; charset=utf-8", storyText},
		{"meta charset", `<html><head><meta charset="utf-8"></head><body>` + story, "text/html", storyText},
		{"http-equiv", `<html><head><meta http-equiv="Content-Type" content="text/html; charset=UTF-8"></head><body>` + story, "", storyText},
		{"undeclared valid UTF-8", "<html><head></head><body><div>" + story + "</div></body></html>", "text/html", storyText},
		{"a byte order mark before the header", "\ufeff<html><body>" + story, "text/html; charset=windows-1252", storyText},
		{"meta windows-1252", cp1252(`<html><head><meta charset="windows-1252"></head><body>` + deal), "text/html", dealText},
		{"header windows-1252", cp1252("<html><body>" + deal), "text/html; charset=windows-1252", dealText},
		{"the header before the meta", cp1252(`<html><head><meta charset="utf-8"></head><body>` + deal), "text/html; charset=windows-1252", dealText},
		{"a meta's UTF-16 is UTF-8", `<html><head><meta charset="utf-16le"></head><body>` + story, "text/html", storyText},
		{"an unknown meta label is skipped", `<html><head><meta charset="bogus"><meta charset="windows-1252"></head><body>` + cp1252(deal), "text/html", dealText},
		{"an unknown header label is skipped", `<html><head><meta charset="windows-1252"></head><body>` + cp1252(deal), "text/html; charset=bogus", dealText},
		{"a body meta past 1024 bytes is not read", cp1252("<html><body>" + long + long + "<meta charset=\"utf-8\">" + long), "text/html", "El teléfono baja de precio"},
		{"undeclared Latin-1 is guessed", cp1252("<html><body>" + long), "text/html", "El teléfono baja de precio"},
		{"a page cut inside a character", "<html><body>" + story + "<p>€"[:len("<p>€")-1], "text/html", storyText},
		// D188: a label WHATWG maps to its replacement encoding
		// decodes the whole page to one U+FFFD, so it counts as no label.
		{"a replacement meta is skipped", `<html><head><meta charset="iso-2022-kr"></head><body><div>` + story + "</div></body></html>", "text/html", storyText},
		{"a replacement header is skipped", "<html><head></head><body><div>" + story + "</div></body></html>", "text/html; charset=hz-gb-2312", storyText},
		// D188: UTF-8 is assumed only over a byte above 0x7F; a
		// 7-bit page, ISO-2022-JP's escapes say, is the guess's.
		{"undeclared ISO-2022-JP is guessed", "<html><body><p>\x1b$B$3$s$K$A$O\x1b(B</p></body></html>", "text/html", "こんにちは"},
		// D188: a meta's content is read as a browser reads it.
		{"http-equiv without a type", cp1250(`<html><head><meta http-equiv="content-type" content="charset=windows-1250"></head><body>` + "<p>" + czech + "</p>"), "text/html", czech},
		{"http-equiv single-quoted", cp1250(`<html><head><meta http-equiv="Content-Type" content="text/html; charset='windows-1250'"></head><body>` + "<p>" + czech + "</p>"), "text/html", czech},
		{"http-equiv with a double semicolon", cp1250(`<html><head><meta http-equiv="Content-Type" content="text/html;; charset=windows-1250"></head><body>` + "<p>" + czech + "</p>"), "text/html", czech},
		{"http-equiv with a parameter after", cp1250(`<html><head><meta http-equiv="Content-Type" content="text/html; charset=windows-1250; foo"></head><body>` + "<p>" + czech + "</p>"), "text/html", czech},
		// D188: the head ends where the parser ends it, at a tag or
		// text that belongs to the body, not only at </head> or <body>.
		{"a title before the meta", cp1252(`<html><head><title>Oferta</title><meta charset="windows-1252"></head><body>` + deal), "text/html", dealText},
		{"a meta past 1024 bytes after the head ended", "<html><p>Hola</p>" + strings.Repeat(story, 15) + `<meta charset="windows-1252">`, "text/html", storyText},
		// D188: as Chrome reads a meta, any meta in the first 1024
		// bytes counts, wherever it stands.
		{"a meta after a stray tag", latin2(`<html><head><img src="/px.gif"><meta charset="iso-8859-2"></head><body><p>` + polishText + "</p>"), "text/html", polishText},
		// D188: the header's charset is read as a browser reads it.
		{"a header with a bare parameter", cp1250("<html><body><p>" + czech + "</p></body></html>"), "text/html; foo; charset=windows-1250", czech},
		// D188: a utf-8 header over bytes that are not UTF-8 gives
		// way to a meta that names another charset.
		{"a utf-8 header over Latin-1 bytes", cp1252(`<html><head><meta charset="iso-8859-1"></head><body>` + story), "text/html; charset=utf-8", storyText},
		// D188: a page the guess cannot place is windows-1252, never
		// an error (dom.Parse failed it "Charset not detected").
		{"an undetectable page is windows-1252", polish, "text/html", polishAs1252},
		// D188: a UTF-8 label the bytes contradict gives way to the
		// next source, and a stray byte does not contradict it.
		{"a stray byte keeps a utf-8 header", `<html><head><meta charset="iso-8859-1"></head><body>` + story + "<p>\x93cita</p>", "text/html; charset=utf-8", storyText},
		{"a utf-8 header over Latin-1 bytes, no meta", cp1252("<html><body>" + long), "text/html; charset=utf-8", "El teléfono baja de precio"},
		{"a utf-8 meta over Latin-1 bytes", cp1252(`<html><head><meta charset="utf-8"></head><body>` + long), "text/html", "El teléfono baja de precio"},
		{"a windows-1252 meta over UTF-8 text", `<html><head><meta charset="windows-1252"></head><body>` + story, "text/html", storyText},
		// D188: the header's parameters are parsed as WHATWG parses
		// a MIME type's.
		{"charset inside another parameter's name", polish, "text/html; x-charset=koi8-r; bad; charset=iso-8859-2", polishText},
		{"an unterminated quoted header charset", polish, `text/html; charset="iso-8859-2`, polishText},
		{"a quoted header charset with an escape", polish, `text/html; charset="iso\-8859-2"`, polishText},
		// D188: as Chrome reads a meta's attributes, the first of
		// charset and content that names a charset decides.
		{"the first of two metas", cp1250(`<html><head><meta charset="windows-1250"><meta charset="iso-8859-2"></head><body><p>` + czech + "</p>"), "text/html", czech},
		// D188: a meta the bytes contradict gives way to the next.
		{"a contradicted meta, then the page's", cp1250(`<html><head><meta charset="utf-8"><meta http-equiv="Content-Type" content="text/html; charset=windows-1250"></head><body><p>` + czech + "</p>"), "text/html", czech},
		// D188: a meta's attributes as Chrome reads them: the first
		// of each name, and a charset attribute of spaces is a charset.
		{"a duplicate http-equiv", cp1250(`<html><head><meta http-equiv="refresh" http-equiv="Content-Type" content="text/html; charset=koi8-r"><meta charset="windows-1250"></head><body><p>` + czech + "</p>"), "text/html", czech},
		{"a charset attribute of spaces", cp1250(`<html><head><meta charset=" " content="text/html; charset=koi8-r" http-equiv="Content-Type"><meta charset="windows-1250"></head><body><p>` + czech + "</p>"), "text/html", czech},
		// D188: the parameter's name is compared in ASCII.
		{"a parameter named with a long s", polish, "text/html; char\u017fet=koi8-r; charset=iso-8859-2", polishText},
		{"a meta's content before its charset", cp1250(`<html><head><meta content="text/html; charset=windows-1250" charset="koi8-r" http-equiv="Content-Type"></head><body><p>` + czech + "</p>"), "text/html", czech},
	} {
		doc, err := ParsePage([]byte(tc.page), tc.ctype)
		if err != nil {
			t.Errorf("%s: %v", tc.name, err)
			continue
		}
		if text := subtreeText(doc); !strings.Contains(text, tc.want) || strings.ContainsRune(text, '\ufeff') {
			t.Errorf("%s: %q; want %q", tc.name, text, tc.want)
		}
	}
}

// TestPageCharsetReadsATieTheSameWay (D188): chardet rates this
// short Czech page windows-1252 and windows-1250 alike, and its DetectBest
// answered either from one call to the next; pageCharset answers windows-1252
// every time.
func TestPageCharsetReadsATieTheSameWay(t *testing.T) {
	page, err := charmap.Windows1250.NewEncoder().String("<html><head><img src=\"/px.gif\"></head><body><p>Příliš žluťoučký kůň úpěl ďábelské ódy.</p>")
	if err != nil {
		t.Fatal(err)
	}
	for range 50 {
		if got, _ := pageCharset([]byte(page), "text/html"); got != "windows-1252" {
			t.Fatalf("pageCharset = %q, want windows-1252", got)
		}
	}
}

// TestBestGuess (D188): the guess is chardet's most confident
// answer drr decodes, whatever order the answers come in; a tie goes to
// windows-1252, then to the first name, and an answer of confidence 10 or
// less, chardet's "probably not ours", is no evidence.
func TestBestGuess(t *testing.T) {
	for _, tc := range []struct {
		results []chardet.Result
		want    string
	}{
		{[]chardet.Result{{Charset: "windows-1250", Confidence: 30}, {Charset: "ISO-8859-1", Confidence: 30}}, "windows-1252"},
		{[]chardet.Result{{Charset: "Shift_JIS", Confidence: 40}, {Charset: "Big5", Confidence: 40}}, "big5"},
		{[]chardet.Result{{Charset: "ISO-2022-KR", Confidence: 100}, {Charset: "ISO-8859-2", Confidence: 50}}, "iso-8859-2"},
		{[]chardet.Result{{Charset: "Shift_JIS", Confidence: 10}, {Charset: "Big5", Confidence: 10}, {Charset: "GB18030", Confidence: 10}}, ""},
		{[]chardet.Result{{Charset: "UTF-32LE", Confidence: 100}}, ""},
		{nil, ""},
	} {
		for range 2 {
			if got := bestGuess(tc.results); got != tc.want {
				t.Errorf("bestGuess(%v) = %q, want %q", tc.results, got, tc.want)
			}
			slices.Reverse(tc.results)
		}
	}
}

// TestUsableCharsetFiltersTheGuess (D188): of the charsets
// chardet can answer, those with no WHATWG decoder (UTF-32, the EBCDIC ones) and
// those WHATWG maps to its replacement encoding, which decodes a whole page to
// one U+FFFD, are unusable, so the guess falls back to windows-1252; every
// usable answer is a name charset.Lookup takes.
func TestUsableCharsetFiltersTheGuess(t *testing.T) {
	// D188: as WHATWG's "get an encoding", ASCII spaces only.
	if got := usableCharset(" UTF-8\t"); got != "utf-8" {
		t.Errorf("usableCharset(%q) = %q, want utf-8", " UTF-8\t", got)
	}
	for _, name := range []string{"ISO-2022-KR", "ISO-2022-CN", "UTF-32BE", "UTF-32LE", "IBM420_ltr", "IBM420_rtl", "IBM424_ltr", "IBM424_rtl", "", "bogus", "utf-8\u00a0", "\u212aoi8-r"} {
		if got := usableCharset(name); got != "" {
			t.Errorf("usableCharset(%q) = %q, want none", name, got)
		}
	}
	for _, name := range []string{"Big5", "EUC-JP", "EUC-KR", "GB18030", "ISO-2022-JP", "ISO-8859-1", "ISO-8859-2", "ISO-8859-5",
		"ISO-8859-6", "ISO-8859-7", "ISO-8859-8", "ISO-8859-8-I", "ISO-8859-9", "KOI8-R", "Shift_JIS", "UTF-16BE", "UTF-16LE", "UTF-8",
		"windows-1250", "windows-1251", "windows-1252", "windows-1253", "windows-1254", "windows-1255", "windows-1256"} {
		got := usableCharset(name)
		if e, _ := charset.Lookup(got); got == "" || e == nil {
			t.Errorf("usableCharset(%q) = %q, want a name charset.Lookup takes", name, got)
		}
	}
}

// TestReadabilityReadsTheDeclaredCharset (D187): #readability decodes
// the page it fetched as ParsePage does, so a short UTF-8 page that says so is
// not guessed Latin-1, and a header's UTF-16 reading, which no scan of the bytes
// makes, is scanned by the parser guard before the tree is built (D110).
func TestReadabilityReadsTheDeclaredCharset(t *testing.T) {
	page := `<html><head><meta charset="utf-8"></head><body><div class="entry-content">` +
		"<p>El Banco de España publicó el informe anual sobre la economía.</p></div></body></html>"
	for _, ctype := range []string{"text/html; charset=utf-8", "text/html"} {
		link, _ := redirectedPage(t, []byte(page), ctype)
		item := &RawItem{GUID: 1, Title: "T", Content: "<p>teaser</p>", Link: link}
		if err := Process(context.Background(), "#readability selector=div.entry-content", item); err != nil {
			t.Fatalf("Process: %v", err)
		}
		if !strings.Contains(item.Content, "El Banco de España publicó") {
			t.Errorf("%s: %q", ctype, item.Content)
		}
	}

	// The heuristic path, under a replacement label (D188): the
	// label is skipped, never an article of one U+FFFD.
	article := strings.Replace(readabilityArticleHTML, "<head>", `<head><meta charset="iso-2022-kr">`, 1)
	for _, ctype := range []string{"text/html", "text/html; charset=hz-gb-2312"} {
		link, _ := redirectedPage(t, []byte(article), ctype)
		item := &RawItem{GUID: 3, Title: "T", Content: "<p>teaser</p>", Link: link}
		if err := Process(context.Background(), "#readability", item); err != nil {
			t.Fatalf("Process: %v", err)
		}
		if !strings.Contains(item.Content, "substantial paragraph") || strings.ContainsRune(item.Content, '\ufffd') {
			t.Errorf("replacement label under %q: %.200q", ctype, item.Content)
		}
	}

	var bold strings.Builder
	for i := range 40 {
		fmt.Fprintf(&bold, `<b id="%d">`, i)
	}
	utf16, err := unicode.UTF16(unicode.LittleEndian, unicode.IgnoreBOM).NewEncoder().Bytes(
		[]byte(`<html><body><div class="c"><p>A story sentence long enough to count.</p>` + bold.String() + "</div></body></html>"))
	if err != nil {
		t.Fatal(err)
	}
	link, _ := redirectedPage(t, utf16, "text/html; charset=utf-16le")
	item := &RawItem{GUID: 2, Title: "T", Content: "<p>teaser</p>", Link: link}
	if err := Process(context.Background(), "#readability selector=div.c", item); err != nil {
		t.Fatalf("Process: %v", err)
	}
	want := []Note{{"#readability", NoteExcerpt, "page refused by the parser guard"}}
	if item.Content != "<p>teaser</p>" || !reflect.DeepEqual(item.Notes, want) {
		t.Errorf("UTF-16LE page: content %q, notes %v; want the teaser and %v", item.Content, item.Notes, want)
	}
}

// D172: every fallback to the feed's own text leaves one note with a
// fixed reason, and the content rules do not change.
func TestReadabilityNotesTheReason(t *testing.T) {
	status := func(code int) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "x", code) }
	}
	page := func(body string) http.HandlerFunc {
		return func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(body))
		}
	}
	tests := []struct {
		name    string
		token   string
		handler http.HandlerFunc // nil: no server
		link    string           // "" = the server's URL, "-" = an empty link
		private bool             // allowPrivateForTest
		want    string
	}{
		{"403", "#readability", status(403), "", true, "HTTP 403"},
		{"404", "#readability", status(404), "", true, "HTTP 404"},
		{"timeout", "#readability timeout=50ms", nil, "", true, "timeout"},
		{"selector miss", "#readability selector=div.nope", page(readabilityArticleHTML), "", true, "selector matched nothing"},
		{"empty link", "#readability", nil, "-", true, "no link"},
		{"ftp link", "#readability", nil, "ftp://example.com/x", true, "no link"},
		{"no article", "#readability", page("<html><body></body></html>"), "", true, "no article found"},
		{"blocked address", "#readability", page(readabilityArticleHTML), "", false, "blocked address"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if tc.private {
				allowPrivateForTest(t)
			}
			link := tc.link
			handler := tc.handler
			if tc.name == "timeout" {
				done := make(chan struct{})
				handler = func(w http.ResponseWriter, r *http.Request) {
					select {
					case <-done:
					case <-r.Context().Done():
					}
				}
				defer close(done) // runs before srv.Close below
			}
			if handler != nil {
				srv := httptest.NewServer(handler)
				defer srv.Close()
				if link == "" {
					link = srv.URL
				}
			}
			if link == "-" {
				link = ""
			}
			item := &RawItem{GUID: 1, Content: "<p>teaser</p>", Link: link}
			if err := Process(context.Background(), tc.token, item); err != nil {
				t.Fatalf("Process: %v", err)
			}
			if item.Content != "<p>teaser</p>" {
				t.Errorf("content = %q, want the feed's text", item.Content)
			}
			want := []Note{{"#readability", NoteExcerpt, tc.want}}
			if !reflect.DeepEqual(item.Notes, want) {
				t.Errorf("notes = %v, want %v", item.Notes, want)
			}
		})
	}
}

func TestReadabilityReasonNeverHoldsTheURL(t *testing.T) {
	err := &url.Error{Op: "Get", URL: "https://example.com/a?token=s3cret", Err: errors.New("connection reset")}
	if got := readabilityReason(err); got != "network error" {
		t.Errorf("reason = %q, want network error", got)
	}
}

func TestReadabilityNotesTruncation(t *testing.T) {
	allowPrivateForTest(t)
	kib := (len(readabilityArticleHTML) + 1023) / 1024
	padded := readabilityArticleHTML + strings.Repeat("<!-- x -->", (64<<10)/10+1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(padded))
	}))
	defer srv.Close()

	item := &RawItem{GUID: 1, Content: "<p>teaser</p>", Link: srv.URL}
	if err := Process(context.Background(), fmt.Sprintf("#readability maxbody=%dKiB", kib), item); err != nil {
		t.Fatalf("Process: %v", err)
	}
	if !strings.Contains(item.Content, "substantial paragraph") {
		t.Errorf("content = %q, want the extracted article", item.Content)
	}
	want := []Note{{"#readability", NoteTruncated, "page longer than maxbody"}}
	if !reflect.DeepEqual(item.Notes, want) {
		t.Errorf("notes = %v, want %v", item.Notes, want)
	}

	// The default cap holds the page whole: no note.
	item = &RawItem{GUID: 2, Content: "<p>teaser</p>", Link: srv.URL}
	if err := Process(context.Background(), "#readability", item); err != nil {
		t.Fatalf("Process: %v", err)
	}
	if len(item.Notes) != 0 {
		t.Errorf("default-size page wrote notes: %v", item.Notes)
	}
}

// pageServer answers every request with body under contentType (none when
// empty), in 4 KiB flushed writes.
func pageServer(t *testing.T, contentType string, body []byte) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if contentType == "" {
			w.Header()["Content-Type"] = nil // suppress the server's own sniffing
		} else {
			w.Header().Set("Content-Type", contentType)
		}
		for off := 0; off < len(body); off += 4096 {
			if _, err := w.Write(body[off:min(off+4096, len(body))]); err != nil {
				return
			}
			w.(http.Flusher).Flush()
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// countingBody counts what the step reads from a response body.
type countingBody struct {
	io.ReadCloser
	n *int64
}

func (b countingBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	atomic.AddInt64(b.n, int64(n))
	return n, err
}

type countingTransport struct {
	base http.RoundTripper
	n    *int64
}

func (c countingTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := c.base.RoundTrip(r)
	if resp != nil {
		resp.Body = countingBody{resp.Body, c.n}
	}
	return resp, err
}

// readCounting is a context whose page client (SafeClient's, so the SSRF
// guard stays) counts the body bytes the step reads. That is the step's own
// measure: what a server manages to write past the client's close is the
// kernel's socket buffers (megabytes on loopback), not the step's reading.
func readCounting(t *testing.T) (context.Context, *int64) {
	t.Helper()
	var n int64
	c := *SafeClient() // a copy: SafeClient's client is shared
	c.Transport = countingTransport{c.Transport, &n}
	return WithHTTPClient(context.Background(), &c), &n
}

// D172: a video, a PDF or an image is not a page; it is never stored as
// the article, and the step stops reading after at most 512 bytes.
func TestReadabilityRefusesNonPages(t *testing.T) {
	allowPrivateForTest(t)
	media := bytes.Repeat([]byte{0, 0, 0, 0x18, 'f', 't', 'y', 'p', 'm', 'p', '4', '2'}, 1<<20) // 12 MiB
	for _, ct := range []string{"video/mp4", "application/pdf", "image/jpeg"} {
		t.Run(ct, func(t *testing.T) {
			srv := pageServer(t, ct, media)
			ctx, read := readCounting(t)
			item := &RawItem{GUID: 1, Content: "<p>teaser</p>", Link: srv.URL}
			if err := Process(ctx, "#readability", item); err != nil {
				t.Fatalf("Process: %v", err)
			}
			if item.Content != "<p>teaser</p>" {
				t.Errorf("content = %.60q, want the feed's text", item.Content)
			}
			if want := []Note{{"#readability", NoteExcerpt, "not a web page"}}; !reflect.DeepEqual(item.Notes, want) {
				t.Errorf("notes = %v, want %v", item.Notes, want)
			}
			if n := atomic.LoadInt64(read); n > sniffLen {
				t.Errorf("the step read %d of %d bytes, want at most %d", n, len(media), sniffLen)
			}
		})
	}
}

// D172: an HTML page with no usable type is still a page.
func TestReadabilitySniffsUntypedHTML(t *testing.T) {
	allowPrivateForTest(t)
	for _, ct := range []string{"", "text/plain", "application/octet-stream", "application/xhtml+xml", "text/html; charset=utf-8", "text/html"} {
		t.Run(ct, func(t *testing.T) {
			srv := pageServer(t, ct, []byte(readabilityArticleHTML))
			item := &RawItem{GUID: 1, Content: "<p>teaser</p>", Link: srv.URL}
			if err := Process(context.Background(), "#readability", item); err != nil {
				t.Fatalf("Process: %v", err)
			}
			if !strings.Contains(item.Content, "substantial paragraph") || len(item.Notes) != 0 {
				t.Errorf("content = %.80q notes = %v, want the extracted article", item.Content, item.Notes)
			}
		})
	}
	// A BOM or an XML declaration in front of an html root is still a page.
	for name, body := range map[string]string{
		"bom":               "\xef\xbb\xbf" + readabilityArticleHTML,
		"xml declaration":   `<?xml version="1.0" encoding="utf-8"?>` + "\n" + readabilityArticleHTML,
		"xml then DOCTYPE":  "  <?xml version=\"1.0\"?>\n<!DOCTYPE html>" + strings.TrimPrefix(readabilityArticleHTML, "<!DOCTYPE html>"),
		"bom and xml upper": "\xef\xbb\xbf<?xml version=\"1.0\"?><HTML><body>" + strings.Repeat("<p>"+strings.Repeat("A substantial sentence with commas, for scoring. ", 8)+"</p>", 4) + "</body></HTML>",
	} {
		for _, ct := range []string{"", "text/plain", "application/octet-stream"} {
			t.Run(name+"/"+ct, func(t *testing.T) {
				srv := pageServer(t, ct, []byte(body))
				item := &RawItem{GUID: 1, Content: "<p>teaser</p>", Link: srv.URL}
				_ = Process(context.Background(), "#readability", item)
				for _, n := range item.Notes {
					if n.Reason == "not a web page" {
						t.Fatalf("a page was refused: %v", item.Notes)
					}
				}
			})
		}
	}
	t.Run("xml with another root", func(t *testing.T) {
		srv := pageServer(t, "text/plain", []byte(`<?xml version="1.0"?><rss version="2.0"><channel><title>x</title></channel></rss>`))
		item := &RawItem{GUID: 1, Content: "<p>teaser</p>", Link: srv.URL}
		_ = Process(context.Background(), "#readability", item)
		if want := []Note{{"#readability", NoteExcerpt, "not a web page"}}; !reflect.DeepEqual(item.Notes, want) {
			t.Errorf("notes = %v, want %v", item.Notes, want)
		}
	})
	t.Run("untyped binary", func(t *testing.T) {
		srv := pageServer(t, "application/octet-stream", append([]byte("%PDF-1.7\n"), bytes.Repeat([]byte{1, 2, 3}, 1000)...))
		item := &RawItem{GUID: 1, Content: "<p>teaser</p>", Link: srv.URL}
		_ = Process(context.Background(), "#readability", item)
		if want := []Note{{"#readability", NoteExcerpt, "not a web page"}}; !reflect.DeepEqual(item.Notes, want) {
			t.Errorf("notes = %v, want %v", item.Notes, want)
		}
	})
}

// D176 (final Minor 5): IsPage is #readability's decision for a
// caller holding the whole body, the recorder's reference pages: an HTML type
// is a page whatever the body, another type never is, and an untyped body is
// judged by its first 512 bytes only, as #readability reads no more before
// it decides.
func TestIsPage(t *testing.T) {
	late := []byte(`<?xml version="1.0"?>` + strings.Repeat(" ", 600) + "<html><body><p>x</p></body></html>")
	for _, c := range []struct {
		ctype string
		body  []byte
		want  bool
	}{
		{"text/html; charset=utf-8", nil, true},
		{"application/xhtml+xml", []byte("anything"), true},
		{"image/png", []byte(readabilityArticleHTML), false},
		{"", []byte(readabilityArticleHTML), true},
		{"text/plain", []byte(readabilityArticleHTML), true},
		{"application/octet-stream", []byte("%PDF-1.7\n"), false},
		{"text/plain", []byte("just a line of text"), false},
		{"", late, false},
	} {
		if got := IsPage(c.ctype, c.body); got != c.want {
			t.Errorf("IsPage(%q, %.30q) = %v, want %v", c.ctype, c.body, got, c.want)
		}
	}
}

// D172: Cloudflare's interstitial answers 200 with a page that is not the
// article.
func TestReadabilityChallengePage(t *testing.T) {
	allowPrivateForTest(t)
	body := `<!DOCTYPE html><html><head><title>Just a moment...</title></head><body>
<p>` + strings.Repeat("Checking your browser before accessing the site, this takes a few seconds, please wait. ", 20) + `</p>
<script src="/cdn-cgi/challenge-platform/h/b/orchestrate/chl_page/v1"></script></body></html>`
	srv := pageServer(t, "text/html; charset=utf-8", []byte(body))
	item := &RawItem{GUID: 1, Content: "<p>teaser</p>", Link: srv.URL}
	if err := Process(context.Background(), "#readability", item); err != nil {
		t.Fatalf("Process: %v", err)
	}
	if item.Content != "<p>teaser</p>" {
		t.Errorf("content = %.60q, want the feed's text", item.Content)
	}
	if want := []Note{{"#readability", NoteExcerpt, "challenge page"}}; !reflect.DeepEqual(item.Notes, want) {
		t.Errorf("notes = %v, want %v", item.Notes, want)
	}
	// A real article that says "just a moment" in its title is kept.
	srv2 := pageServer(t, "text/html", []byte(strings.Replace(readabilityArticleHTML, "Full Article", "Just a moment...", 1)))
	item = &RawItem{GUID: 1, Content: "<p>teaser</p>", Link: srv2.URL}
	_ = Process(context.Background(), "#readability", item)
	if !strings.Contains(item.Content, "substantial paragraph") {
		t.Errorf("a page without challenge markers was refused: %v", item.Notes)
	}
}

// contentPage is a whole page as a step before #readability put it in the
// item (a proxy's answer): relative references, chrome around the story.
var contentPage = strings.Replace(readabilityArticleHTML, "<h1>The Real Headline</h1>",
	`<h1>The Real Headline</h1><p><a href="/other">other</a> <img src="pic.jpg"></p>`, 1)

// noFetch is an origin that fails the test when anything asks it for a page.
func noFetch(t *testing.T) string {
	t.Helper()
	allowPrivateForTest(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("source=content fetched %s", r.URL)
		http.Error(w, "x", http.StatusTeapot)
	}))
	t.Cleanup(srv.Close)
	return srv.URL
}

// D179: source=content extracts from the item's own content, the
// page a step before put there, and asks the origin for nothing.
func TestReadabilitySourceContentExtractsWithoutFetching(t *testing.T) {
	link := noFetch(t) + "/post/1"
	item := &RawItem{GUID: 1, Content: contentPage, Link: link}
	if err := Process(context.Background(), "#readability source=content", item); err != nil {
		t.Fatalf("Process: %v", err)
	}
	if !strings.Contains(item.Content, "substantial paragraph") || strings.Contains(item.Content, "navigation chrome") {
		t.Errorf("content = %.300q, want the story alone", item.Content)
	}
	if len(item.Notes) != 0 {
		t.Errorf("notes = %v, want none", item.Notes)
	}
}

// D179: selector= picks from the content, whose references
// resolve against the item's link, as a fetched page's do against its URL.
func TestReadabilitySourceContentSelectorAbsolutizesAgainstTheLink(t *testing.T) {
	item := &RawItem{GUID: 1, Content: contentPage, Link: noFetch(t) + "/a/post"}
	if err := Process(context.Background(), "#readability source=content selector=article", item); err != nil {
		t.Fatalf("Process: %v", err)
	}
	base := strings.TrimSuffix(item.Link, "/a/post")
	for _, want := range []string{`href="` + base + `/other"`, `src="` + base + `/a/pic.jpg"`, "The Real Headline"} {
		if !strings.Contains(item.Content, want) {
			t.Errorf("content lacks %q: %.400q", want, item.Content)
		}
	}
	// D182: the matched element itself is kept, the chrome beside it is not.
	if !strings.HasPrefix(item.Content, "<article") || strings.Contains(item.Content, "navigation chrome") {
		t.Errorf("content = %.300q, want the article element whole, not the navigation", item.Content)
	}
}

// D179: the fallbacks keep the content as the step before left it
// and note why, as a fetch's do.
func TestReadabilitySourceContentNotesTheReason(t *testing.T) {
	challenge := `<!DOCTYPE html><html><head><title>Just a moment...</title></head><body><p>` +
		strings.Repeat("Checking your browser before accessing the site. ", 20) +
		`</p><script src="/cdn-cgi/challenge-platform/h/b/orchestrate/chl_page/v1"></script></body></html>`
	amplifying := string(amplifyingPages(t)["500 distinct b"])
	tests := []struct {
		name, token, content, link, want string
	}{
		{"selector miss", "#readability source=content selector=div.nope", contentPage, "https://example.com/a", "selector matched nothing"},
		{"no article", "#readability source=content", "<html><body></body></html>", "https://example.com/a", "no article found"},
		{"blank selector match", "#readability source=content selector=article", "<html><body><article> </article></body></html>", "https://example.com/a", "no article found"},
		{"no link", "#readability source=content", contentPage, "", "no link"},
		{"ftp link", "#readability source=content", contentPage, "ftp://example.com/a", "no link"},
		{"challenge", "#readability source=content", challenge, "https://example.com/a", "challenge page"},
		{"amplifying", "#readability source=content", amplifying, "https://example.com/a", "page refused by the parser guard"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			item := &RawItem{GUID: 1, Content: tc.content, Link: tc.link}
			if err := Process(context.Background(), tc.token, item); err != nil {
				t.Fatalf("Process: %v", err)
			}
			if item.Content != tc.content {
				t.Errorf("content = %.120q, want it as it came", item.Content)
			}
			if want := []Note{{"#readability", NoteExcerpt, tc.want}}; !reflect.DeepEqual(item.Notes, want) {
				t.Errorf("notes = %v, want %v", item.Notes, want)
			}
		})
	}
}

// D179: source takes link (the default) or content, and the
// fetch's own parameters have no meaning beside content: a configuration
// error, not a silent no-op.
func TestReadabilitySourceParam(t *testing.T) {
	for _, token := range []string{
		"#readability source=",
		"#readability source=page",
		"#readability source=content timeout=5s",
		"#readability source=content maxbody=1MiB",
		`#readability source=content ua="Mozilla/5.0 (X11)"`,
	} {
		if _, err := Compile([]string{token}); err == nil {
			t.Errorf("%q compiled, want a configuration error", token)
		}
	}
	for _, token := range []string{
		"#readability source=link timeout=5s",
		"#readability source=content",
		"#readability source=content selector=article",
	} {
		if _, err := Compile([]string{token}); err != nil {
			t.Errorf("%q: %v", token, err)
		}
	}
}

// D179: an explicit source=link fetches the page as the default does.
func TestReadabilitySourceLinkFetches(t *testing.T) {
	allowPrivateForTest(t)
	srv := pageServer(t, "text/html; charset=utf-8", []byte(readabilityArticleHTML))
	item := &RawItem{GUID: 1, Content: "<p>teaser</p>", Link: srv.URL}
	if err := Process(context.Background(), "#readability source=link", item); err != nil {
		t.Fatalf("Process: %v", err)
	}
	if !strings.Contains(item.Content, "substantial paragraph") {
		t.Errorf("content = %.120q, want the fetched story", item.Content)
	}
}

// D179: ReadsLink tells a step that fetches its item's page from
// one that reads the content; a token that does not parse reads nothing.
func TestReadabilityReadsLink(t *testing.T) {
	for token, want := range map[string]bool{
		"#readability":                           true,
		"#readability source=link":               true,
		"#readability selector=article":          true,
		"#readability source=content":            false,
		"#readability source=content selector=a": false,
		"#strip select=a":                        false,
		"#readability source=":                   false,
		"srr-gtproxy":                            false,
	} {
		if got := ReadabilityReadsLink(token); got != want {
			t.Errorf("ReadabilityReadsLink(%q) = %t, want %t", token, got, want)
		}
	}
}
