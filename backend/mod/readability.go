package mod

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/andybalholm/cascadia"
	"github.com/go-shiori/dom"
	readability "github.com/go-shiori/go-readability"
	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
	"golang.org/x/net/html/charset"
	"golang.org/x/text/runes"
	"golang.org/x/text/transform"
	"golang.org/x/text/unicode/norm"
)

// #readability fetches an item's Link and replaces Content with the article's
// main body extracted via readability. It exists for feeds that syndicate
// only a teaser/summary; placing "#readability" before "#sanitize" (e.g. a
// recipe pipe of "#readability #default") expands the body, then the usual
// sanitize/minify steps clamp the fetched HTML to the allowed element set.
//
// The module is fail-open: any problem (no link, unreachable origin,
// non-2xx, parse failure, empty extraction) leaves the original Content
// untouched and returns nil, so one bad article never fails the fetch.
// GUID/Published are not touched, satisfying the pipeline immutability rule.
// The one exception is a failure that may pass, under a Holder
// (D186): when the page fetch fails on a network error, a
// timeout, HTTP 429 or 5xx, an empty page or one with no article
// (readabilityFailure) and the Holder holds the item, the step marks it
// Held, notes it NoteHeld and the pipe stops there, for the next fetch to
// try again. source=content fetches nothing and never holds.
//
// Four parameters tune the fetch per pipeline position (defaults below apply
// when omitted): "timeout" (Go duration, e.g. "30s"), "maxbody" (byte size,
// e.g. "16MiB"), "ua" (the request User-Agent — quote it, real UAs have
// spaces; the escape hatch for origins that block even the keyword-free
// default identity below), and "selector"
// (a CSS selector group; when set the matches' HTML, each match whole with
// its own element (D182) — every match, document
// order, nested matches folded into their ancestor — replaces the readability
// heuristic entirely: the per-site escape hatch for pages whose genuine body
// is short while sidebar/widget chrome is text-dense, where the heuristic
// picks the wrong block, and via comma groups also for stitching disjoint
// blocks (hero image + body) into one article; a selector that matches
// nothing keeps the original content, it never falls back to the heuristic,
// and matches that hold neither text nor media are no article found). A
// malformed or unknown parameter is a hard error — unlike the fail-open
// network path, a misconfigured pipe should surface immediately.
//   #readability timeout=30s ua="Mozilla/5.0 (compatible; drr/1.0)" selector=div.entry-content
//
// Both paths parse the page with dom.Parse, which detects its charset, and
// resolve its relative references against the page's FINAL URL, after any
// redirect, before extracting (AbsolutizeNodes with page=true, D109): the
// always-on absolutizer ran on the feed's markup before this step replaced it,
// and the reader drops a reference left same-origin — a deal page's outbound
// link and its images are typically root-relative. A page whose tree could
// amplify (pageAmplifies, D110) is refused before dom.Parse builds it, and
// the item keeps its content.
//
// "source" names where the page comes from: "link" (the default) fetches it,
// "content" reads the item's content instead, the page a step before put
// there (D179): an external step that reads a page drr's client is
// refused, through a proxy say, hands the whole page on, and this step
// extracts the article from it with the same selector or heuristic. Nothing
// is fetched, so timeout=, maxbody= and ua= are refused beside it; the
// references resolve against the item's link, so a content without one keeps
// as it is, noted "no link". The content is a string, already decoded, so it
// is parsed with html.Parse behind Amplifies, not dom.Parse's charset guess
// behind pageAmplifies. A fallback keeps the content as the step before left
// it: after a step that returns the whole page, the whole page.
//   ["srr-gtproxy", "#readability source=content selector=article.post", "#default"]

const (
	// readabilityTimeout is the default per-article fetch budget (override with
	// timeout=). Feed downloads use 10s; article pages (redirects, ads, slow
	// CMSes) need more headroom.
	readabilityTimeout = 20 * time.Second
	// readabilityMaxBody is the default downloaded-HTML cap (override with
	// maxbody=). readability only needs the document; an unbounded read would
	// let one page balloon worker memory.
	readabilityMaxBody = 8 << 20
	// readabilityUserAgent identifies the fetcher; some origins 403 the default
	// Go user agent, and keyword-scanning WAFs 406 scraper-sounding tokens
	// (a production deals site blocks any UA containing "extractor" — the previous
	// "+full-text-extractor" suffix), so the identity stays honest but
	// keyword-free. Override per pipe with ua= for origins that block this too.
	readabilityUserAgent = "Mozilla/5.0 (compatible; drr/1.0)"
)

// #readability's fetch defaults, exported for the flight recorder's reference
// pages, which fetch a page the way #readability would (D176).
const (
	ReadabilityTimeout   = readabilityTimeout
	ReadabilityMaxBody   = readabilityMaxBody
	ReadabilityUserAgent = readabilityUserAgent
	ReadabilityAccept    = "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8"
)

// ReadabilityParams is every parameter #readability takes, the set its
// constructor accepts: the flight recorder's replay says of each whether it
// changes the request (D176), and its test fails on one it has not
// classified.
func ReadabilityParams() []string { return []string{"timeout", "maxbody", "ua", "selector", "source"} }

// ReadabilityReadsLink reports whether a pipe token is a #readability that
// fetches its item's link, not one that reads the content a step before left
// (source=content, D179). The flight recorder asks it: only such a
// step records the item's page, and only its request settings are compared
// in a replay. A token that does not compile reads nothing.
func ReadabilityReadsLink(token string) bool {
	name, p, err := ParseStep(token)
	if err != nil || name != "#readability" {
		return false
	}
	source, err := p.String("source", "link")
	return err == nil && source == "link"
}

func init() {
	RegisterRemoteMarkup("readability", func(p Params) (Processor, error) {
		timeout, err := p.Duration("timeout", readabilityTimeout)
		if err != nil {
			return nil, err
		}
		maxBody, err := p.Bytes("maxbody", readabilityMaxBody)
		if err != nil {
			return nil, err
		}
		ua, err := p.String("ua", readabilityUserAgent)
		if err != nil {
			return nil, err
		}
		var sel cascadia.SelectorGroup
		if s, ok := p["selector"]; ok {
			if sel, err = cascadia.ParseGroup(s); err != nil {
				return nil, fmt.Errorf("parameter selector=%q: %w", s, err)
			}
		}
		if err := p.only(ReadabilityParams()...); err != nil {
			return nil, err
		}
		source, err := p.String("source", "link")
		if err != nil {
			return nil, err
		}
		// keep is a fallback: the item keeps its content, noted.
		keep := func(ctx context.Context, i *RawItem, err error) error {
			// A done fetch context (shutdown, abort) is not a failed
			// extraction: stop, so the cycle records nothing (D102). The
			// step's own timeout is not that and still warns and keeps.
			if cerr := ctx.Err(); cerr != nil {
				return cerr
			}
			i.AddNote("#readability", NoteExcerpt, readabilityReason(err))
			// No link, no article, not a page and an empty page are the
			// quiet cases: a note, no WARN.
			if !errors.Is(err, errNoLink) && !errors.Is(err, errNoArticle) && !errors.Is(err, errNotPage) && !errors.Is(err, errEmptyPage) {
				slog.Log(ctx, LogLevel(ctx), "readability extraction failed; keeping original content",
					"link", i.Link, "err", err, "feed", logFeed(ctx))
			}
			return nil
		}
		switch source {
		case "link":
		case "content":
			for _, k := range []string{"timeout", "maxbody", "ua"} {
				if _, ok := p[k]; ok {
					return nil, fmt.Errorf("parameter %s has no effect with source=content, which fetches nothing", k)
				}
			}
			return func(ctx context.Context, i *RawItem) error {
				content, err := readableContent(i.Content, i.Link, sel)
				if err != nil {
					return keep(ctx, i, err)
				}
				i.Content = content
				return nil
			}, nil
		default:
			return nil, fmt.Errorf("parameter source=%q: want link or content", source)
		}
		// The process's one SSRF-guarded client (safeClient): the Link comes
		// from attacker-controlled feed content, so dials to
		// private/loopback/link-local addresses are refused. The per-call
		// timeout is enforced via the request context rather than
		// client.Timeout, so it can vary per pipeline position. A recording or a
		// replay swaps the client through the context (httpClientFrom,
		// D176); this one is the default.
		client := safeClient()
		return func(ctx context.Context, i *RawItem) error {
			tctx, cancel := context.WithTimeout(ctx, timeout)
			defer cancel()
			content, truncated, err := fetchReadable(tctx, httpClientFrom(ctx, client), i.Link, maxBody, ua, sel)
			if err != nil {
				if cerr := ctx.Err(); cerr != nil {
					return cerr // a cut fetch counts no hold (D102)
				}
				if reason, transient := readabilityFailure(err); transient && hold(ctx, i) {
					i.Held = true
					i.AddNote("#readability", NoteHeld, reason)
					slog.Log(ctx, min(LogLevel(ctx), slog.LevelInfo), "readability fetch failed; holding the item for the next fetch",
						"link", i.Link, "err", err, "feed", logFeed(ctx))
					return nil
				}
				return keep(ctx, i, err)
			}
			i.Content = content
			if truncated {
				i.AddNote("#readability", NoteTruncated, "page longer than maxbody")
			}
			return nil
		}, nil
	})
}

// What fetchReadable reports besides a network or parse error (D172);
// readabilityReason turns each into the note's fixed phrase.
var (
	errNoLink       = errors.New("no link")
	errNoArticle    = errors.New("no article found")
	errSelectorMiss = errors.New("selector matched nothing")
	errNotPage      = errors.New("not a web page")
	errChallenge    = errors.New("challenge page")
	// errEmptyPage is a 2xx page with a blank body, which is no page yet
	// rather than a non-page (D186): a page type, or no usable type
	// with a body shorter than the sniff.
	errEmptyPage = errors.New("empty page")
)

// statusError is a non-2xx answer; its text is the WARN's.
type statusError int

func (e statusError) Error() string { return fmt.Sprintf("unexpected status %d", int(e)) }

// readabilityReason is the fixed, safe phrase a note carries for err: never a
// URL (a *url.Error's text holds one), a query or a raw error text.
func readabilityReason(err error) string {
	reason, _ := readabilityFailure(err)
	return reason
}

// readabilityFailure classifies one failure of the step: its note's phrase
// (readabilityReason), and whether it may pass by the next fetch
// (D186), which a Holder may hold the item for. A network error
// (a body cut short included), a timeout, HTTP 429 or 5xx, an empty page and
// a page with no article may pass; anything else is the page's own answer
// and would come back the same: every other status (403, 404, 410), not a
// web page, a challenge page, a selector that matched nothing, no link, a
// blocked address, a page the parser guard refused, one that does not parse.
func readabilityFailure(err error) (reason string, transient bool) {
	var se statusError
	var ne net.Error
	var ue *url.Error
	var oe *net.OpError
	switch {
	case errors.Is(err, errEmptyPage):
		return errEmptyPage.Error(), true
	case errors.Is(err, errNoArticle):
		return errNoArticle.Error(), true
	case errors.Is(err, errNoLink), errors.Is(err, errSelectorMiss),
		errors.Is(err, errNotPage), errors.Is(err, errChallenge):
		for _, e := range []error{errNoLink, errSelectorMiss, errNotPage, errChallenge} {
			if errors.Is(err, e) {
				return e.Error(), false
			}
		}
	case errors.As(err, &se):
		return fmt.Sprintf("HTTP %d", int(se)), se == http.StatusTooManyRequests || se >= 500
	case errors.Is(err, ErrSSRFGuard):
		return "blocked address", false
	case errors.Is(err, ErrAmplifies):
		return "page refused by the parser guard", false
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &ne) && ne.Timeout():
		return "timeout", true
	case errors.As(err, &ue), errors.As(err, &oe), errors.Is(err, io.ErrUnexpectedEOF):
		return "network error", true
	}
	return "unreadable page", false
}

// fetchReadable downloads link and returns the extracted article HTML — the
// sel matches' concatenated HTML when sel is non-nil, the readability
// heuristic otherwise — and whether the page was longer than maxBody and cut
// there. Nothing to extract is an error too (errNoLink, errNoArticle,
// errSelectorMiss), so the caller notes why it kept the feed's text.
func fetchReadable(ctx context.Context, client *http.Client, link string, maxBody int64, ua string, sel cascadia.SelectorGroup) (content string, truncated bool, err error) {
	if link == "" {
		return "", false, errNoLink
	}
	u, ok := ParseHTTPURL(link)
	if !ok {
		return "", false, errNoLink
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, link, nil)
	if err != nil {
		return "", false, err
	}
	req.Header.Set("User-Agent", ua)
	req.Header.Set("Accept", ReadabilityAccept)

	resp, err := client.Do(req)
	if err != nil {
		return "", false, err
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", false, statusError(resp.StatusCode)
	}
	// Decide from the type before reading the body: a video or a PDF is never
	// the article, and reading it would store its bytes (D172). A page
	// with no usable type is sniffed from its first bytes, like a browser.
	ctype := resp.Header.Get("Content-Type")
	var head []byte
	if _, sniff := pageByType(ctype); sniff {
		head = make([]byte, sniffLen)
		n, rerr := io.ReadFull(resp.Body, head)
		if rerr != nil && rerr != io.EOF && rerr != io.ErrUnexpectedEOF {
			return "", false, rerr
		}
		head = head[:n]
		// The whole body, and blank: an empty answer, not a non-page.
		if n < sniffLen && len(bytes.TrimSpace(head)) == 0 {
			return "", false, errEmptyPage
		}
	}
	if !IsPage(ctype, head) {
		return "", false, errNotPage
	}
	page, err := io.ReadAll(io.LimitReader(io.MultiReader(bytes.NewReader(head), resp.Body), maxBody+1))
	if err != nil {
		return "", false, err
	}
	if len(bytes.TrimSpace(page)) == 0 {
		return "", false, errEmptyPage
	}
	if int64(len(page)) > maxBody {
		page, truncated = page[:maxBody], true
	}
	if pageAmplifies(page) {
		return "", false, fmt.Errorf("page refused: %w", ErrAmplifies)
	}
	doc, err := dom.Parse(bytes.NewReader(page))
	if err != nil {
		return "", false, err
	}
	// The page's references are relative to where its bytes came from: the
	// last hop of the redirect chain, which the transport records as
	// resp.Request. Only a RoundTripper that leaves it unset falls back to
	// the link.
	base := u
	if resp.Request != nil && resp.Request.URL != nil {
		base = resp.Request.URL
	}
	if content, err = extractReadable(doc, page, base, sel); err != nil {
		return "", false, err
	}
	return content, truncated, nil
}

// readableContent is source=content's extraction (D179): the
// article of the page content holds, its references resolved against link.
// content is text already, so it is parsed as it stands, once Amplifies has
// passed it (D110).
func readableContent(content, link string, sel cascadia.SelectorGroup) (string, error) {
	base, ok := ParseHTTPURL(link)
	if !ok {
		return "", errNoLink
	}
	if Amplifies(content) {
		return "", fmt.Errorf("content refused: %w", ErrAmplifies)
	}
	doc, err := html.Parse(strings.NewReader(content))
	if err != nil {
		return "", err
	}
	return extractReadable(doc, []byte(content), base, sel)
}

// extractReadable is the extraction both sources share over doc, the parsed
// page, whose references resolve against base (D109): a challenge page is
// refused, then sel's matches or the heuristic are the article, and an empty
// one is errNoArticle.
func extractReadable(doc *html.Node, page []byte, base *url.URL, sel cascadia.SelectorGroup) (content string, err error) {
	AbsolutizeNodes([]*html.Node{doc}, base, true)
	if isChallenge(doc, page) {
		return "", errChallenge
	}
	if sel != nil {
		content, err = extractSelector(doc, sel)
	} else {
		var article readability.Article
		if article, err = readability.FromDocument(doc, base); err == nil {
			content = strings.TrimSpace(article.Content)
		}
	}
	if err != nil {
		return "", err
	}
	if content == "" {
		return "", errNoArticle
	}
	return content, nil
}

// sniffLen is how much of an untyped body http.DetectContentType reads.
const sniffLen = 512

// IsPage reports whether a response with this Content-Type, whose body starts
// with head, is a web page as #readability reads one (D172): an HTML or
// XHTML type is; no usable type, text/plain or application/octet-stream is
// when its first sniffLen bytes sniff as HTML, as a browser does; any other
// type is not. head may be the whole body. The flight recorder's reference
// pages are judged by it too (D176, final Minor 5).
func IsPage(ctype string, head []byte) bool {
	page, sniff := pageByType(ctype)
	return page || sniff && sniffsHTML(head[:min(len(head), sniffLen)])
}

// pageByType is what a Content-Type alone says for IsPage: a page, or a
// response whose first bytes decide (sniff).
func pageByType(ctype string) (page, sniff bool) {
	mt, _, err := mime.ParseMediaType(ctype)
	switch {
	case err == nil && (mt == "text/html" || mt == "application/xhtml+xml"):
		return true, false
	case err != nil || mt == "text/plain" || mt == "application/octet-stream":
		return false, true
	}
	return false, false
}

// sniffsHTML reports whether the first bytes of an untyped body are an HTML
// page. A UTF-8 byte order mark is dropped first, and an XML declaration
// followed by an html root (XHTML served untyped) counts too, both of which
// http.DetectContentType reads as text/plain or text/xml (D172).
func sniffsHTML(head []byte) bool {
	head = bytes.TrimPrefix(head, []byte("\xef\xbb\xbf"))
	if strings.HasPrefix(http.DetectContentType(head), "text/html") {
		return true
	}
	t := bytes.TrimLeft(head, " \t\r\n")
	if !bytes.HasPrefix(t, []byte("<?xml")) {
		return false
	}
	end := bytes.Index(t, []byte("?>"))
	if end < 0 {
		return false
	}
	rest := bytes.ToLower(bytes.TrimLeft(t[end+2:], " \t\r\n"))
	return bytes.HasPrefix(rest, []byte("<html")) || bytes.HasPrefix(rest, []byte("<!doctype html"))
}

// isChallenge reports a bot-check interstitial served with a 200: a page
// titled "Just a moment..." that carries Cloudflare's challenge script
// (D172). Both signs are required, so an article that merely says so
// in its title is kept.
func isChallenge(doc *html.Node, page []byte) bool {
	t := dom.QuerySelector(doc, "title")
	if t == nil {
		return false
	}
	title := strings.ToLower(strings.Join(strings.Fields(dom.TextContent(t)), " "))
	return title == "just a moment..." &&
		(bytes.Contains(page, []byte("challenge-platform")) || bytes.Contains(page, []byte("cf-chl")))
}

// extractSelector returns the concatenated HTML of every node of doc
// matching sel, in document order — so a comma group can pull
// disjoint blocks (hero image + article body) into one article. Each match
// contributes the element itself, outer HTML (D182): a group of
// sibling paragraphs keeps its <p>s, a link its href, a quote its class. Until
// then it was the children only, with no recorded reason — the first version
// wrote it and a void match (<img>) needed a special case. A match
// nested inside an earlier match is already part of that block's content and
// is skipped, which also keeps fallback-style groups (two selectors naming
// the same node) emitting a single copy. A miss is an error (worth a WARN —
// it usually means a typo'd selector or a site redesign), never a fallback to
// the heuristic: selector= pins extraction precisely because the heuristic
// picks the wrong block on that site. Matches that hold neither text nor
// media (hasContent, #strip's notion: a container the page has not filled
// yet) are errNoArticle, as an empty extraction was before the whole match
// was kept: rendered, a blank container is not empty HTML, and would replace
// the feed's text with nothing.
func extractSelector(doc *html.Node, sel cascadia.SelectorGroup) (string, error) {
	matches := cascadia.QueryAll(doc, sel) // pre-order walk: document order
	if len(matches) == 0 {
		return "", errSelectorMiss
	}
	var b strings.Builder
	accepted := make(map[*html.Node]bool, len(matches))
	content := false
	for _, n := range matches {
		nested := false
		for p := n.Parent; p != nil; p = p.Parent {
			if accepted[p] {
				nested = true
				break
			}
		}
		if nested {
			continue
		}
		accepted[n] = true
		content = content || hasContent(n, nil)
		if err := html.Render(&b, n); err != nil {
			return "", err
		}
	}
	if !content {
		return "", errNoArticle
	}
	return strings.TrimSpace(b.String()), nil
}

// ParsePage parses a fetched page for the coverage report (D176). A
// charset in contentType (the HTTP header) decodes the page first, as a browser
// does, unless the page's own meta overrides it (headerCharset); without one
// the page goes through dom.Parse, exactly as #readability reads it (BOM, meta
// charset or a guess). The caller has refused a page
// PageAmplifies flags, which covers dom.Parse's readings; a header's charset
// is a reading that scan never made (UTF-16 without a byte order mark, say),
// so the decoded text is scanned itself before html.Parse builds it, and a
// text that could amplify is refused with ErrAmplifies (D110).
func ParsePage(page []byte, contentType string) (*html.Node, error) {
	if _, params, err := mime.ParseMediaType(contentType); err == nil && params["charset"] != "" {
		if e, _ := charset.Lookup(headerCharset(page, params["charset"])); e != nil {
			out, _, err := transform.Bytes(transform.Chain(e.NewDecoder(), runes.Remove(runes.In(softHyphen)), norm.NFC), page)
			if err == nil {
				if scanTree(bytes.NewReader(out), len(out)).reason != "" {
					return nil, fmt.Errorf("page refused: %w", ErrAmplifies)
				}
				return html.Parse(bytes.NewReader(out))
			}
		}
	}
	return dom.Parse(bytes.NewReader(page))
}

// headerCharset is the header's charset label for page, save that a label
// WHATWG reads as windows-1252 (ISO-8859-1, latin1, windows-1252 …) over bytes
// that are valid UTF-8 and whose meta declares utf-8 gives way to utf-8
// (D176, replay M3): Latin-1 is a common server default, not the
// page's encoding, and #readability, which reads no header, gets the page
// right. Bytes that are not UTF-8, and a page whose meta declares nothing or
// another charset, keep the header's reading.
func headerCharset(page []byte, label string) string {
	if _, name := charset.Lookup(label); name == "windows-1252" && utf8.Valid(page) && metaDeclaresUTF8(page) {
		return "utf-8"
	}
	return label
}

// metaDeclaresUTF8 reports whether the first charset a meta tag of the page's
// head declares, as <meta charset> or in <meta http-equiv="Content-Type"
// content>, is utf-8. The scan ends at the head's end or the body's start.
func metaDeclaresUTF8(page []byte) bool {
	z := html.NewTokenizer(bytes.NewReader(page))
	for {
		switch z.Next() {
		case html.ErrorToken:
			return false
		case html.EndTagToken:
			if name, _ := z.TagName(); atom.Lookup(name) == atom.Head {
				return false
			}
		case html.StartTagToken, html.SelfClosingTagToken:
			name, more := z.TagName()
			switch atom.Lookup(name) {
			case atom.Body:
				return false
			case atom.Meta:
				if label := metaCharset(z, more); label != "" {
					_, enc := charset.Lookup(label)
					return enc == "utf-8"
				}
			}
		}
	}
}

// metaCharset is the charset label the meta tag z is on declares, "" when
// it declares none.
func metaCharset(z *html.Tokenizer, more bool) string {
	var label, equiv, content string
	for more {
		var k, v []byte
		k, v, more = z.TagAttr()
		switch string(k) {
		case "charset":
			label = strings.TrimSpace(string(v))
		case "http-equiv":
			equiv = strings.ToLower(strings.TrimSpace(string(v)))
		case "content":
			content = string(v)
		}
	}
	if label == "" && equiv == "content-type" {
		if _, params, err := mime.ParseMediaType(content); err == nil {
			label = params["charset"]
		}
	}
	return label
}

// PageAmplifies is pageAmplifies for callers outside the package
// (D176): the coverage report refuses the pages #readability refuses.
func PageAmplifies(page []byte) bool { return pageAmplifies(page) }

// pageAmplifies is Amplifies over a fetched page as dom.Parse reads it
// (D110). dom.Parse does not parse the page's bytes: it guesses their
// charset (chardet), decodes them, removes soft hyphens and NFC-normalizes the
// text, and each step can make markup the bytes do not show: '<', U+00AD, 'b'
// is a tag once the soft hyphen goes, U+0338 after '<', '>' or '=' composes
// it away, U+212A (KELVIN SIGN) becomes 'K', and a UTF-16 or ISO-2022-JP page
// shows no tag to a scan of its bytes. The guess cannot be had without
// chardet, so the page is scanned as its bytes and as each reading the guess
// could give it that moves its markup; any flag refuses the page.
//
// The other decodings chardet can pick are ASCII-compatible and stateless: a
// byte below 0x80 decodes as itself, and a multibyte character can swallow
// only a letter or '@[\]^_`{|}~' after its lead byte, never a delimiter. Their
// markup is the bytes' or less, save for those three runes, and the only one
// any of them yields is the soft hyphen: byte 0xAD in the single-byte ones,
// which one view without those bytes covers, and A1 A9 in EUC-KR.
func pageAmplifies(page []byte) bool {
	views := [][]byte{page}
	if bytes.IndexByte(page, 0xad) >= 0 {
		views = append(views, bytes.ReplaceAll(page, []byte{0xad}, nil))
	}
	for _, d := range pageDecodings {
		if !d.applies(page) {
			continue
		}
		e, _ := charset.Lookup(d.label)
		// A decoding error ends what the parser reads: scan the text before it.
		view, _, _ := transform.Bytes(transform.Chain(e.NewDecoder(), norm.NFD, runes.Remove(runes.In(softHyphen)), norm.NFC), page)
		views = append(views, view)
	}
	for _, v := range views {
		if scanTree(bytes.NewReader(v), len(v)).reason != "" {
			return true
		}
	}
	return false
}

// softHyphen is U+00AD alone, the character dom.Parse removes.
var softHyphen = &unicode.RangeTable{R16: []unicode.Range16{{Lo: 0xad, Hi: 0xad, Stride: 1}}}

// pageDecodings are the readings pageAmplifies decodes in full, each where
// its trigger shows in the bytes: UTF-8 behind the soft hyphen, U+0338 or
// U+212A, UTF-16 behind its byte order mark (the only way chardet picks it),
// ISO-2022-JP behind an escape, EUC-KR behind its soft hyphen.
var pageDecodings = []struct {
	label   string
	applies func(page []byte) bool
}{
	{"UTF-8", func(p []byte) bool {
		return bytes.Contains(p, []byte("\u00ad")) || bytes.Contains(p, []byte("\u0338")) || bytes.Contains(p, []byte("\u212a"))
	}},
	{"UTF-16BE", func(p []byte) bool { return bytes.HasPrefix(p, []byte{0xfe, 0xff}) }},
	{"UTF-16LE", func(p []byte) bool { return bytes.HasPrefix(p, []byte{0xff, 0xfe}) }},
	{"ISO-2022-JP", func(p []byte) bool { return bytes.IndexByte(p, 0x1b) >= 0 }},
	{"EUC-KR", func(p []byte) bool { return bytes.Contains(p, []byte{0xa1, 0xa9}) }},
}
