package mod

import (
	"net/url"
	"slices"
	"strings"

	"golang.org/x/net/html"
)

// assetKeyPrefix is the data dir's tree for self-hosted media: a value under
// it is a key the reader resolves against its own origin. main.assetPrefix's
// twin, since mod cannot import main.
const assetKeyPrefix = "assets/"

// lazyMedia names the elements #unlazy promotes a lazySrcAttrs value on.
var lazyMedia = map[string]bool{"img": true, "video": true, "audio": true}

// AbsolutizeNodes resolves the relative URL references under nodes against
// base, in place, and reports whether it changed anything — false leaves the
// caller free to keep its content string verbatim. The reader resolves a
// relative reference against its own origin and drops a same-origin one that
// is not a self-hosted asset, and a stored article is never rewritten, so a
// reference left relative is lost for good.
//
// It always resolves the asset attributes (assetAttrs: <img src>, <video src
// poster>, <audio src>, <a href>), the set the always-on pass over feed content
// (main's processItem) has always resolved; that pass calls it with
// page=false, which keeps what a feed stores unchanged (D109). page=true is
// for a document fetched from base — #readability's — and adds what such a
// page hides its media in: the lazy-load attributes #unlazy promotes
// (lazySrcAttrs on <img>/<video>/<audio>, URL-shaped values only, so a
// data-original="true" never becomes a promotable URL), every <img> srcset
// and data-srcset candidate, and the same inside each <noscript> fallback
// (absolutizeNoscript, one level deep). A page holds no self-hosted keys, so there a
// path-relative "assets/…" is the publisher's own path and resolves like any
// other reference.
//
// A "#…" value is never resolved: in feed content it may be an ingest upload
// marker, and anywhere it is an in-page anchor. An absolute or unparseable
// value is left exactly as published.
func AbsolutizeNodes(nodes []*html.Node, base *url.URL, page bool) bool {
	return absolutizeNodes(nodes, base, page, page)
}

// absolutizeNodes is AbsolutizeNodes with the <noscript> descent its own
// switch: noscript re-parses each fallback's payload, and absolutizeNoscript
// turns it off for the payload itself.
func absolutizeNodes(nodes []*html.Node, base *url.URL, page, noscript bool) bool {
	changed := false
	for _, n := range nodes {
		for d := range descend(n) {
			if d.Type != html.ElementNode {
				continue
			}
			if noscript && d.Data == "noscript" && absolutizeNoscript(d, base) {
				changed = true
			}
			for i := range d.Attr {
				a := &d.Attr[i]
				var v string
				ok := false
				switch {
				case slices.Contains(assetAttrs[d.Data], a.Key):
					v, ok = absolutizeRef(base, a.Val, page)
				case page && lazyMedia[d.Data] && slices.Contains(lazySrcAttrs, a.Key) &&
					lazyURLRe.MatchString(strings.TrimSpace(a.Val)):
					v, ok = absolutizeRef(base, a.Val, page)
				case page && d.Data == "img" && (a.Key == "srcset" || a.Key == "data-srcset"):
					v, ok = absolutizeSrcset(base, a.Val)
				}
				if ok {
					a.Val = v
					changed = true
				}
			}
		}
	}
	return changed
}

// absolutizeNoscript resolves a page's <noscript> fallback in page mode. The
// parser keeps the payload as one raw text node (scripting on, as ParsePage
// and #unlazy both parse), so the element walk never reaches the <img> inside
// it. #unlazy matches a fallback against the image it duplicates by file
// identity, host included (mediaFileID), so a fallback left relative beside its
// resolved image reads as a second picture and is unwrapped as a broken
// duplicate. The payload is re-parsed, resolved, and written back only when
// something resolved, so a fallback with nothing relative keeps its exact text.
//
// One level only: a <noscript> nested in the payload is raw text again,
// running to the payload's end, and stays as published. Descending into it
// would re-parse ever-shorter suffixes of the page, each level's tree live
// until the walk unwinds, so a page of repeated unclosed <noscript> tags would
// cost time and memory quadratic in its size. #unlazy unwraps one level too
// (unwrapNoscript), so a deeper payload never becomes markup to resolve.
func absolutizeNoscript(ns *html.Node, base *url.URL) bool {
	t := ns.FirstChild
	if t == nil || t != ns.LastChild || t.Type != html.TextNode || !strings.Contains(t.Data, "<") {
		return false
	}
	frag := ParseBodyHTML(t.Data)
	if frag == nil || !absolutizeNodes([]*html.Node{frag}, base, true, false) {
		return false
	}
	out, ok := renderBodyHTML(frag)
	if !ok {
		return false
	}
	t.Data = out
	return true
}

// absolutizeRef is AbsolutizeNodes' rule for one value: the trimmed value
// resolved against base, or ok=false for an empty, "#…", absolute or
// unparseable value, and for an "assets/…" key in feed content (page=false).
func absolutizeRef(base *url.URL, v string, page bool) (string, bool) {
	v = strings.TrimSpace(v)
	if v == "" || strings.HasPrefix(v, "#") || (!page && strings.HasPrefix(v, assetKeyPrefix)) {
		return "", false
	}
	ref, err := url.Parse(v)
	if err != nil || ref.Scheme != "" {
		return "", false
	}
	return base.ResolveReference(ref).String(), true
}

// absolutizeSrcset resolves each candidate URL of a page's srcset value,
// keeping separators, spacing and descriptors exactly as published. A
// candidate's URL is its run of non-space characters (the HTML srcset
// grammar), so the commas inside a data: URI stay part of it, and commas
// trailing that run end a candidate that has no descriptor.
func absolutizeSrcset(base *url.URL, v string) (string, bool) {
	var b strings.Builder
	changed := false
	for i := 0; i < len(v); {
		// The separators before a candidate.
		j := i
		for j < len(v) && (isHTMLSpace(v[j]) || v[j] == ',') {
			j++
		}
		b.WriteString(v[i:j])
		// Its URL.
		i = j
		for j < len(v) && !isHTMLSpace(v[j]) {
			j++
		}
		run := v[i:j]
		u := strings.TrimRight(run, ",")
		if r, ok := absolutizeRef(base, u, true); ok {
			b.WriteString(r)
			changed = true
		} else {
			b.WriteString(u)
		}
		i += len(u)
		if len(u) < len(run) {
			continue // trailing commas: the next separator scan copies them
		}
		// Its descriptors, up to the next comma.
		for j < len(v) && v[j] != ',' {
			j++
		}
		b.WriteString(v[i:j])
		i = j
	}
	return b.String(), changed
}

// isHTMLSpace reports the ASCII whitespace the HTML spec splits a srcset on.
func isHTMLSpace(c byte) bool {
	return c == ' ' || c == '\t' || c == '\n' || c == '\f' || c == '\r'
}
