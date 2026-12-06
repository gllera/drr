package ingest

import (
	"bytes"
	"iter"
	"net/url"
	"strings"

	"golang.org/x/net/html"
)

// discoverFeedLink scans htmlData for a <link rel="alternate"> element whose
// type is a recognised feed MIME type (RSS or Atom; JSON Feed is refused on purpose, see isFeedType). It returns
// the first match's href resolved to an absolute URL against baseURL, and
// true on success. Returns ("", false) when no qualifying link is found.
//
// Uses golang.org/x/net/html.NewTokenizer for robustness against malformed
// and partial HTML (already in go.mod via x/net).
func discoverFeedLink(htmlData []byte, baseURL string) (string, bool) {
	// An unparseable baseURL leaves base nil (url.Parse returns nil on error);
	// an absolute href is still returned.
	base, _ := url.Parse(baseURL)
	// A <base href> in the document overrides baseURL for relative resolution
	// (HTML spec). First one wins; resolved against the page URL if itself relative.
	baseSeen := false

	z := html.NewTokenizer(bytes.NewReader(htmlData))
	for {
		tt := z.Next()
		switch tt {
		case html.ErrorToken:
			// EOF or error — stop scanning.
			return "", false

		case html.StartTagToken, html.SelfClosingTagToken:
			name, hasAttr := z.TagName()
			if !hasAttr {
				continue
			}
			switch string(name) {
			case "base":
				for k, v := range tagAttrs(z) {
					if baseSeen || !strings.EqualFold(string(k), "href") {
						continue
					}
					if h := strings.TrimSpace(string(v)); h != "" {
						if u, err := url.Parse(h); err == nil {
							if base != nil {
								u = base.ResolveReference(u)
							}
							base, baseSeen = u, true
						}
					}
				}
			case "link":
				// Collect all attributes of this <link> tag.
				var rel, typ, href string
				for k, v := range tagAttrs(z) {
					switch strings.ToLower(string(k)) {
					case "rel":
						rel = string(v)
					case "type":
						typ = string(v)
					case "href":
						href = string(v)
					}
				}
				href = strings.TrimSpace(href)
				if href == "" || !isAlternateRel(rel) || !isFeedType(typ) {
					continue
				}
				resolved := resolveHref(href, base)
				if resolved == "" {
					continue
				}
				return resolved, true
			}
		}
	}
}

// isAlternateRel reports whether the rel attribute value (possibly
// space-separated and any case) contains "alternate".
func isAlternateRel(rel string) bool {
	for token := range strings.FieldsSeq(rel) {
		if strings.EqualFold(token, "alternate") {
			return true
		}
	}
	return false
}

// isFeedType reports whether the MIME type is a recognised feed type.
func isFeedType(typ string) bool {
	// Strip any MIME parameter (e.g. "; charset=utf-8") before matching.
	if i := strings.IndexByte(typ, ';'); i >= 0 {
		typ = typ[:i]
	}
	switch strings.ToLower(strings.TrimSpace(typ)) {
	// JSON Feed (application/feed+json) is deliberately NOT discoverable: the
	// built-in #feed parser (ParseFeed) reads only XML roots (RSS/Atom/RDF), so
	// auto-discovering a JSON-only feed would repoint to a URL #feed can't parse —
	// hard-failing the add/import or wedging the feed. Report "no feed" instead.
	case "application/rss+xml", "application/atom+xml":
		return true
	}
	return false
}

// resolveHref resolves href against base. If base is nil or href is already
// absolute, it is returned as-is (after parsing). Returns "" on error.
func resolveHref(href string, base *url.URL) string {
	ref, err := url.Parse(href)
	if err != nil {
		return ""
	}
	if base != nil {
		return base.ResolveReference(ref).String()
	}
	return ref.String()
}

// tagAttrs iterates the current tag's attributes. html.Tokenizer.TagAttr is a
// "call until it says there are no more" API, which every caller then wrapped in
// the same bare for/break — the loop shape it needs is a range, so this states
// the termination rule once. The yielded slices are the tokenizer's, valid only
// until the next call, exactly as TagAttr's are.
func tagAttrs(z *html.Tokenizer) iter.Seq2[[]byte, []byte] {
	return func(yield func([]byte, []byte) bool) {
		for {
			k, v, more := z.TagAttr()
			if !yield(k, v) || !more {
				return
			}
		}
	}
}
