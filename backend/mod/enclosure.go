package mod

import (
	"context"
	"net/url"
	"strings"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// #enclosure — surface media that rides outside the article body.
//
// Many feeds carry their only image or player payload in item metadata the
// body never mentions: an RSS <enclosure> (podcasts), an Atom
// <link rel="enclosure">, Media RSS <media:content>/<media:thumbnail>
// (directly or inside <media:group> — YouTube's layout), or an
// <itunes:image>. The pipeline works on Content, so those articles render
// as bare text. This step reads the parsed feed entry (RawItem.Raw) and
// prepends the missing media to the content: the best image (largest
// declared full image, thumbnails only as fallback), the first video, and
// the first audio, each in its own <p> — <video>/<audio> with controls.
//
// A candidate already visible in the body is skipped: exact URL containment,
// plus the same file-identity normalization #dedupmedia uses (a WordPress
// size variant of the enclosure image counts as present). Candidates
// without a usable kind (MIME type, medium attribute, or URL extension) or
// a non-http(s) URL are ignored — YouTube's x-shockwave-flash content entry
// falls out here while its thumbnail survives.
//
// Takes no parameters. No-ops on items without a parsed feed entry (external
// ingest strategies). Pure CPU, never fails an item; an untouched item
// returns verbatim. Place it BEFORE #sanitize and #dedupmedia (e.g.
// ["#enclosure", "#dedupmedia", "#default"]) so the injected media is
// clamped and cross-checked like body media.

func init() {
	RegisterDOM("enclosure", func(p Params) (DOMProcessor, error) {
		if err := p.only(); err != nil {
			return nil, err
		}
		return func(_ context.Context, i *RawItem, body *html.Node) (bool, error) {
			raw, ok := i.Raw.(RawFeedItem)
			if !ok {
				return false, nil
			}
			return prependEnclosures(raw, body), nil
		}, nil
	})
}

// enclosureCand is one out-of-body media reference found in the feed entry.
type enclosureCand struct {
	url   string
	kind  string // "image", "audio", "video"
	area  int    // declared width*height — image ranking
	thumb bool   // media:thumbnail / itunes:image — image fallback tier
}

// enclosureExtKinds classifies a candidate by URL extension when the entry
// declares no usable MIME type or medium.
var enclosureExtKinds = map[string]string{
	"jpg": "image", "jpeg": "image", "png": "image", "gif": "image", "webp": "image", "avif": "image",
	"mp3": "audio", "m4a": "audio", "aac": "audio", "ogg": "audio", "oga": "audio", "opus": "audio", "flac": "audio", "wav": "audio",
	"mp4": "video", "m4v": "video", "webm": "video", "mov": "video",
}

// prependEnclosures prepends the entry's out-of-body media to the content DOM,
// reporting whether it added anything — false leaves the session's content
// string untouched.
func prependEnclosures(raw RawFeedItem, body *html.Node) bool {
	cands := collectEnclosureCands(raw)
	if len(cands) == 0 {
		return false
	}
	refs, present := scanContent(body)
	// Which candidates refs names, in one pass over it: a strings.Contains
	// per candidate cost their number times the article's length, 11 s for
	// 20,000 enclosures over 1.7 MB of text full of their URLs' prefix.
	index := make(map[string]int, len(cands))
	urls := make([]string, 0, len(cands))
	for _, c := range cands {
		if _, ok := index[c.url]; !ok {
			index[c.url] = len(urls)
			urls = append(urls, c.url)
		}
	}
	named := newMarkerScan(urls)
	named.scan(refs)
	fresh := func(u string) bool {
		return !named.found(index[u]) && !present[mediaFileID(u)]
	}

	var img, vid, aud *enclosureCand
	for idx := range cands {
		c := &cands[idx]
		if !fresh(c.url) {
			continue
		}
		switch c.kind {
		case "image":
			if img == nil || betterEnclosureImage(c, img) {
				img = c
			}
		case "video":
			if vid == nil {
				vid = c
			}
		case "audio":
			if aud == nil {
				aud = c
			}
		}
	}

	block := newElem(atom.Body)
	wrap := func(el *html.Node) {
		p := newElem(atom.P)
		p.AppendChild(el)
		block.AppendChild(p)
	}
	if img != nil {
		wrap(newElem(atom.Img, html.Attribute{Key: "src", Val: img.url}))
	}
	if vid != nil {
		wrap(newElem(atom.Video, html.Attribute{Key: "controls", Val: ""}, html.Attribute{Key: "src", Val: vid.url}))
	}
	if aud != nil {
		wrap(newElem(atom.Audio, html.Attribute{Key: "controls", Val: ""}, html.Attribute{Key: "src", Val: aud.url}))
	}
	if block.FirstChild == nil {
		return false
	}
	// Move the blocks in front of the existing content (InsertBefore appends
	// when the reference child is nil, i.e. when the body is empty).
	first := body.FirstChild
	for block.FirstChild != nil {
		c := block.FirstChild
		block.RemoveChild(c)
		body.InsertBefore(c, first)
	}
	return true
}

// collectEnclosureCands gathers media references from every place feeds
// stash them, in document-ish order. Only http(s) URLs qualify — anything
// else would be stripped by the sanitizer anyway.
func collectEnclosureCands(raw RawFeedItem) []enclosureCand {
	var out []enclosureCand
	add := func(f RawField, thumbTier bool) {
		u := strings.TrimSpace(f.Attr["url"])
		if u == "" {
			u = strings.TrimSpace(f.Attr["href"])
		}
		if !hasHTTPScheme(u) {
			return
		}
		kind := enclosureKind(f.Attr["type"], f.Attr["medium"], u)
		if thumbTier {
			if kind != "" && kind != "image" {
				return
			}
			kind = "image" // a thumbnail is an image by definition
		}
		if kind == "" {
			return
		}
		out = append(out, enclosureCand{
			url:   u,
			kind:  kind,
			area:  pxDim(f.Attr["width"]) * pxDim(f.Attr["height"]),
			thumb: thumbTier,
		})
	}

	for _, f := range raw["enclosure"] { // RSS <enclosure url type>
		add(f, false)
	}
	for _, f := range raw["link"] { // Atom <link rel="enclosure" href type>
		if strings.EqualFold(strings.TrimSpace(f.Attr["rel"]), "enclosure") {
			add(f, false)
		}
	}
	// media:content — only url-attr-bearing entries; a text <content> body
	// element shares the local name but never carries url.
	for _, f := range raw["content"] {
		if f.Attr["url"] != "" {
			add(f, false)
		}
	}
	for _, g := range raw["group"] { // <media:group> (YouTube's layout)
		for _, f := range g.Chld["content"] {
			if f.Attr["url"] != "" {
				add(f, false)
			}
		}
		for _, f := range g.Chld["thumbnail"] {
			add(f, true)
		}
	}
	for _, f := range raw["thumbnail"] { // <media:thumbnail url>
		add(f, true)
	}
	for _, f := range raw["image"] { // <itunes:image href>
		if f.Attr["href"] != "" {
			add(f, true)
		}
	}
	return out
}

// enclosureKind classifies a candidate: MIME type prefix first, then the
// Media RSS medium attribute, then the URL extension. An undeclarable kind
// ("" — e.g. application/x-shockwave-flash) is skipped by the caller.
func enclosureKind(typ, medium, u string) string {
	typ = strings.ToLower(strings.TrimSpace(typ))
	for _, k := range []string{"image", "audio", "video"} {
		if strings.HasPrefix(typ, k+"/") {
			return k
		}
	}
	if typ != "" && typ != "application/octet-stream" {
		return ""
	}
	if kind := strings.ToLower(strings.TrimSpace(medium)); kind == "image" || kind == "audio" || kind == "video" {
		return kind
	}
	if uu, err := url.Parse(u); err == nil {
		if _, ext, ok := strings.CutLast(uu.Path, "."); ok {
			return enclosureExtKinds[strings.ToLower(ext)]
		}
	}
	return ""
}

// betterEnclosureImage reports whether a beats b: a full image beats a
// thumbnail, then larger declared area; earlier candidates win ties.
func betterEnclosureImage(a, b *enclosureCand) bool {
	if a.thumb != b.thumb {
		return !a.thumb
	}
	return a.area > b.area
}

// scanContent answers both halves of "does the article already show this?" in
// ONE descent, since both were full walks of the same body back to back.
//
// refs concatenates every place a candidate URL could be named — each attribute
// value, each text and comment node — so the test stays the plain substring
// search the string-form version ran. DOM values are UNESCAPED, which is why
// one search covers what used to need a second pass over html.EscapeString(u):
// an &amp;-carrying URL in the markup reads back here as the URL itself.
//
// mediaIDs is the same question at file identity (mediaFileID), which catches a
// resized or proxied copy of the enclosure that refs cannot.
func scanContent(body *html.Node) (refs string, mediaIDs map[string]bool) {
	var b strings.Builder
	ids := map[string]bool{}
	for n := range descend(body) {
		switch n.Type {
		case html.TextNode, html.CommentNode:
			b.WriteString(n.Data)
			b.WriteByte('\n')
		case html.ElementNode:
			for _, a := range n.Attr {
				b.WriteString(a.Val)
				b.WriteByte('\n')
			}
			if mediaTags[n.Data] {
				if src := strings.TrimSpace(mediaAttr(n, "src")); src != "" {
					ids[mediaFileID(src)] = true
				}
			}
		}
	}
	return b.String(), ids
}
