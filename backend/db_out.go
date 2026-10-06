package main

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"hash/fnv"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"

	"drr/mod"
	"drr/store"

	"golang.org/x/net/html"
)

// SyncOutFeeds writes out/<name>.<ext> for every managed (non-External)
// OutFeed entry, collecting the newest-Limit articles whose feed id is in the
// union of tag-matched and explicitly-listed feed ids. External entries are
// push-updated slots this cycle must never write (see `srr syndicate push`) —
// they are skipped entirely. Called after SyncMeta and before Commit in the
// fetch cycle; warn-only — a syndication failure must NOT discard the article
// batch.
//
// Prerequisites: SRR_CDN_URL must be set (globals.CdnURL); without it the step
// is skipped with a warning (never a hard error) — unless there is nothing to
// generate, in which case the CDN check is skipped too (an all-external store
// needs no SRR_CDN_URL). Off by default: no managed out entries is a no-op.
func (o *DB) SyncOutFeeds(ctx context.Context) error {
	managed := o.managedOut()
	if len(managed) == 0 {
		// Nothing to generate. Deliberately BEFORE the CDN check: a store with
		// only external slots needs no SRR_CDN_URL and must not warn about it.
		return nil
	}
	cdn := globals.CdnURL
	if cdn == "" {
		slog.Warn("syndication enabled but SRR_CDN_URL unset; skipping out/* feeds")
		return nil
	}

	// Resolve every output's selection first, then fill all of them with ONE
	// walk over the union of their tail windows: walkArticles reads and decodes
	// the tail data pack per call, so N managed outputs used to read it N times
	// per dirty cycle. The per-output fallback, serialization and write follow.
	var plans []*outPlan
	for _, of := range managed {
		if p := o.planOutFeed(of); p != nil {
			plans = append(plans, p)
		}
	}
	if err := o.collectOutMatches(ctx, plans); err != nil {
		// One walk serves every output, so its failure is every output's.
		slog.Warn("sync out feeds", "error", err)
		return fmt.Errorf("%d of %d syndication output(s) failed: %w", len(plans), len(managed), err)
	}
	failed := 0
	for _, p := range plans {
		if err := o.writeOutFeed(ctx, p, cdn); err != nil {
			slog.Warn("sync out feed", "name", p.of.Name, "error", err)
			failed++
		}
	}
	// Report partial failure so the caller can leave lastOutSig unadvanced and
	// retry next cycle, instead of skipping the failed output until the signature
	// next changes. Still warn-only at the call site — the durable article batch
	// is never at risk.
	if failed > 0 {
		return fmt.Errorf("%d of %d syndication output(s) failed", failed, len(managed))
	}
	return nil
}

// outFeedsSig is a cheap, deterministic signature of the inputs that determine
// syndication output: the managed (non-External) out-feed config plus every
// feed's tag (a feed's tag change can alter which feeds a tag-scoped out feed
// includes) and AddIdx (an expiration-driven bump removes articles from the
// output, so it must un-gate the rewrite — a quiet store would otherwise serve
// expired items, pointing at deleted assets, forever). External entries are
// excluded — SyncOutFeeds never writes them, so their config edits must never
// un-gate a managed rewrite. cmd_fetch uses it to skip the SyncOutFeeds walk on
// a truly-idle cycle — no new articles AND an unchanged signature — without
// skipping config/tag edits made during the lock-free --interval sleep. Empty
// when no managed out feeds are configured.
func (o *DB) outFeedsSig() string {
	managed := o.managedOut()
	if len(managed) == 0 {
		return ""
	}
	var b strings.Builder
	_ = json.NewEncoder(&b).Encode(managed)
	for _, id := range slices.Sorted(maps.Keys(o.core.Feeds)) {
		fmt.Fprintf(&b, "%d=%s@%d;", id, o.core.Feeds[id].Tag, o.core.Feeds[id].AddIdx)
	}
	return b.String()
}

// managedOut returns the entries SyncOutFeeds generates — every non-External
// one. External entries are push-updated slots the fetch cycle must never
// write (see `srr syndicate push`); they are also excluded from outFeedsSig,
// so their config edits never un-gate a managed rewrite.
func (o *DB) managedOut() []OutFeed {
	var m []OutFeed
	for _, of := range o.core.Out {
		if !of.External {
			m = append(m, of)
		}
	}
	return m
}

// outPlan is one managed output's resolved selection: what to include, how
// many to emit, and the tail window [from, TotalArticles) its first pass scans.
// matches fills oldest→newest from the shared walk (collectOutMatches).
type outPlan struct {
	of      OutFeed
	include map[int]bool
	limit   int
	from    int
	matches []ArticleData
}

// planOutFeed resolves one managed output's selection, or nil when the entry
// is skipped: an unsafe name, or a selector that matches no feed.
func (o *DB) planOutFeed(of OutFeed) *outPlan {
	// Defense-in-depth: reject unsafe names that bypassed the command gate
	// (e.g. a hand-edited or corrupted db.gz). The command gate uses validOutName
	// too, but a name stored in core.Out is deserialized directly and could
	// carry path components like "../../db" that would traverse out of out/ on
	// local or SFTP backends.
	if !validOutName(of.Name) {
		slog.Warn("skipping syndication output with unsafe name", "name", of.Name)
		return nil
	}

	// Build the set of feed ids to include.
	include := make(map[int]bool)
	for _, id := range of.Feeds {
		include[id] = true
	}
	for id, ch := range o.core.Feeds {
		for _, tag := range of.Tags {
			if tag == "" {
				continue // an empty tag would match every untagged feed
			}
			if ch.Tag == tag {
				include[id] = true
			}
		}
	}
	if len(include) == 0 {
		slog.Warn("syndication output has no matching feeds; skipping", "name", of.Name)
		return nil
	}

	limit := of.Limit
	if limit <= 0 {
		limit = outDefaultLimit
	}

	// The first pass walks a tail window K = limit * scanMultiple (capped to
	// TotalArticles) to avoid a full store scan in the common case while still
	// filling the window even if only a fraction of articles match the filter.
	const scanMultiple = 10
	total := o.core.TotalArticles
	k := min(limit*scanMultiple, total)
	return &outPlan{of: of, include: include, limit: limit, from: total - k}
}

// collectOutMatches fills every plan's matches with one walk over the union of
// their tail windows. Each plan takes exactly the chrons its own window covers,
// in walk order (oldest→newest), so its list is what a walk of its own window
// would have produced. Besides the selector the walk skips expired articles —
// chron < the feed's AddIdx (retention bumped past them and deleted their
// assets, so emitting one would syndicate 404s). The Feeds lookup is nil-safe
// for a deleted feed (already excluded by every selector anyway).
func (o *DB) collectOutMatches(ctx context.Context, plans []*outPlan) error {
	if len(plans) == 0 {
		return nil
	}
	total := o.core.TotalArticles
	from := total
	for _, p := range plans {
		from = min(from, p.from)
	}
	return o.walkArticles(ctx, from, total, func(chron int, ad *ArticleData) error {
		if ch := o.core.Feeds[ad.FeedID]; ch != nil && chron < ch.AddIdx {
			return nil
		}
		for _, p := range plans {
			if chron >= p.from && p.include[ad.FeedID] {
				p.matches = append(p.matches, *ad)
			}
		}
		return nil
	})
}

// writeOutFeed turns one plan's matches into its syndication output file.
func (o *DB) writeOutFeed(ctx context.Context, p *outPlan, cdn string) error {
	of, matches, limit := p.of, p.matches, p.limit

	// The tail window didn't fill the limit — a sparse output. Resolve the rest
	// from the IDX series rather than re-scanning the whole data series: a
	// sparse output would otherwise re-read every data pack in the store on
	// essentially every dirty cycle, forever (the largest unbounded read
	// amplification left in the writer).
	if len(matches) < limit && p.from > 0 {
		var err error
		if matches, err = o.resolveOutWindow(ctx, p.include, limit); err != nil {
			return fmt.Errorf("resolve window for %q: %w", of.Name, err)
		}
	}

	// Take the newest `limit` items from the collected matches (matches is
	// already in oldest→newest order from walkArticles).
	if len(matches) > limit {
		matches = matches[len(matches)-limit:]
	}
	// Reverse to newest-first.
	slices.Reverse(matches)

	// Rewrite relative asset refs → absolute CDN URLs in each item's content.
	for i := range matches {
		rewritten, err := rewriteAssetURLs(matches[i].Content, cdn)
		if err != nil {
			slog.Warn("rewrite asset URLs", "name", of.Name, "err", err)
			// leave content as-is on error; don't fail the whole feed
		} else {
			matches[i].Content = rewritten
		}
	}

	// Serialize.
	var buf bytes.Buffer
	switch of.Format {
	case "json":
		if err := marshalJSONFeed(&buf, of, matches, cdn); err != nil {
			return fmt.Errorf("marshal JSON feed %q: %w", of.Name, err)
		}
	default: // "rss"
		if err := marshalRSS(&buf, of, matches, cdn); err != nil {
			return fmt.Errorf("marshal RSS feed %q: %w", of.Name, err)
		}
	}

	key := outFileKey(of)
	// AtomicPut (temp-then-rename) so a CDN reader never sees a truncated/half-
	// written feed — out/* is a mutable served object, like db.gz.
	if err := o.AtomicPut(ctx, key, &buf, store.ObjectMeta{ContentType: outContentType(of)}); err != nil {
		return fmt.Errorf("put %s: %w", key, err)
	}
	return nil
}

// rssChannelXML is the XML structure for an RSS 2.0 channel element.
// We use a custom CDATA wrapper for item descriptions so HTML is preserved.
type rssChannelXML struct {
	XMLName  xml.Name     `xml:"channel"`
	Title    string       `xml:"title"`
	Link     string       `xml:"link"`
	AtomSelf rssAtomLink  `xml:"http://www.w3.org/2005/Atom link"`
	Desc     string       `xml:"description"`
	Items    []rssItemXML `xml:"item"`
}

type rssAtomLink struct {
	Href string `xml:"href,attr"`
	Rel  string `xml:"rel,attr"`
	Type string `xml:"type,attr"`
}

// rssGUID is an RSS 2.0 <guid> with its isPermaLink attribute. A synthetic id
// (urn:srr:… for a linkless article) must set isPermaLink="false" so aggregators
// don't treat it as a clickable URL.
type rssGUID struct {
	Value       string `xml:",chardata"`
	IsPermaLink string `xml:"isPermaLink,attr"`
}

// rssItemXML holds one RSS 2.0 <item>.
type rssItemXML struct {
	Title   string      `xml:"title"`
	Link    string      `xml:"link,omitempty"`
	GUID    rssGUID     `xml:"guid"`
	PubDate string      `xml:"pubDate"`
	Desc    cdataString `xml:"description"`
}

// cdataString wraps a string in a CDATA section for XML serialization so HTML
// content is transmitted verbatim without entity-encoding.
type cdataString struct {
	Value string
}

func (c cdataString) MarshalXML(e *xml.Encoder, start xml.StartElement) error {
	// encoding/xml's ,cdata directive already splits any "]]>" terminator in the
	// value so the CDATA section stays well-formed. Pre-escaping it here too would
	// double-escape and corrupt content containing "]]>".
	return e.EncodeElement(struct {
		Value string `xml:",cdata"`
	}{c.Value}, start)
}

func marshalRSS(buf *bytes.Buffer, of OutFeed, items []ArticleData, cdn string) error {
	selfURL := joinURL(cdn, outFileKey(of))
	ch := rssChannelXML{
		Title:    outTitle(of),
		Link:     cdn,
		AtomSelf: rssAtomLink{Href: selfURL, Rel: "self", Type: "application/rss+xml"},
		Desc:     outTitle(of),
	}
	for _, ad := range items {
		ts := time.Unix(ad.DisplayTime(), 0).UTC().Format(time.RFC1123Z)

		guid := rssGUID{Value: ad.Link, IsPermaLink: "true"}
		if ad.Link == "" {
			// Synthetic stable id (FeedID+Published, FNV-32a) — not a URL.
			guid = rssGUID{Value: stableGUID(ad), IsPermaLink: "false"}
		}

		ch.Items = append(ch.Items, rssItemXML{
			Title:   ad.Title,
			Link:    ad.Link,
			GUID:    guid,
			PubDate: ts,
			Desc:    cdataString{ad.Content},
		})
	}

	rss := struct {
		XMLName xml.Name `xml:"rss"`
		Version string   `xml:"version,attr"`
		Channel rssChannelXML
	}{
		Version: "2.0",
		Channel: ch,
	}

	buf.WriteString(xml.Header)
	enc := xml.NewEncoder(buf)
	enc.Indent("", "  ")
	if err := enc.Encode(rss); err != nil {
		return err
	}
	return enc.Flush()
}

// jsonFeedDoc is the JSON Feed 1.1 document shape.
type jsonFeedDoc struct {
	Version     string         `json:"version"`
	Title       string         `json:"title"`
	HomePageURL string         `json:"home_page_url,omitempty"`
	FeedURL     string         `json:"feed_url"`
	Items       []jsonFeedItem `json:"items"`
}

type jsonFeedItem struct {
	ID          string `json:"id"`
	URL         string `json:"url,omitempty"`
	Title       string `json:"title,omitempty"`
	ContentHTML string `json:"content_html"`
	DatePub     string `json:"date_published"`
}

func marshalJSONFeed(buf *bytes.Buffer, of OutFeed, items []ArticleData, cdn string) error {
	doc := jsonFeedDoc{
		Version:     "https://jsonfeed.org/version/1.1",
		Title:       outTitle(of),
		HomePageURL: cdn,
		FeedURL:     joinURL(cdn, outFileKey(of)),
		Items:       []jsonFeedItem{},
	}
	for _, ad := range items {
		ts := time.Unix(ad.DisplayTime(), 0).UTC().Format(time.RFC3339)

		id := ad.Link
		if id == "" {
			id = stableGUID(ad)
		}

		doc.Items = append(doc.Items, jsonFeedItem{
			ID:          id,
			URL:         ad.Link,
			Title:       ad.Title,
			ContentHTML: ad.Content,
			DatePub:     ts,
		})
	}

	enc := json.NewEncoder(buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	return enc.Encode(doc)
}

// stableGUID derives a stable string identifier for an article that has no
// Link: FNV-32a over "feedID:published:title".
func stableGUID(ad ArticleData) string {
	h := fnv.New32a()
	fmt.Fprintf(h, "%d:%d:%s", ad.FeedID, ad.Published, ad.Title)
	return fmt.Sprintf("urn:srr:%08x", h.Sum32())
}

// The fragment parse and the asset-attribute walk live in mod/helper_assets.go
// beside the upload step's own table, so the element/attribute set harvested
// here can never drift from what the sanitizer keeps and the upload rewrites.
// Aliased for rewriteAssetURLs (CDN-prefixing), their last user in this
// package: expiration's harvest (engine.AssetKeys) and absolutizeContent
// (processing.go) call mod directly.
var (
	parseBodyFragment = mod.ParseBodyFragment
	visitAssetAttrs   = mod.VisitAssetAttrs
)

// rewriteAssetURLs rewrites relative attribute values (those not starting with
// a URL scheme or "//") in img/video src/poster and a href to absolute CDN
// URLs. Absolute values are left untouched. Returns original content on parse
// failure (unparseable HTML) — never an error in that case.
func rewriteAssetURLs(content, cdn string) (string, error) {
	if content == "" {
		return content, nil
	}
	// Fast path: no relative asset refs. We check for common relative prefixes.
	if !strings.Contains(content, assetPrefix) {
		return content, nil
	}
	nodes, err := parseBodyFragment(content)
	if err != nil {
		// Unparseable: leave untouched.
		return content, nil
	}
	changed := false
	visitAssetAttrs(nodes, func(a *html.Attribute) {
		// Only CDN-prefix self-hosted asset keys (flat
		// assets/<hex>/<hex>.ext) — never arbitrary relative URLs, or a
		// real relative <a href> would be repointed to the CDN host.
		if strings.HasPrefix(a.Val, assetPrefix) {
			a.Val = joinURL(cdn, a.Val)
			changed = true
		}
	})
	if !changed {
		return content, nil
	}
	var b strings.Builder
	for _, n := range nodes {
		if err := html.Render(&b, n); err != nil {
			return "", fmt.Errorf("render: %w", err)
		}
	}
	return b.String(), nil
}

// resolveOutWindow returns the newest `limit` articles matching include, in
// oldest→newest order (the shape the caller's newest-first reverse expects).
//
// It resolves the window from the idx series instead of scanning data/: idx
// entries are 2 bytes each (~2 MB at 1M articles) while the data series is
// hundreds of MB, and the old widen-to-full-store branch re-read ALL of it —
// fetch, gunzip and JSON-decode every pack — on essentially every dirty cycle,
// forever, for any output matching fewer than `limit` articles in the newest
// 500. Only the data packs actually holding a match are read here.
func (o *DB) resolveOutWindow(ctx context.Context, include map[int]bool, limit int) ([]ArticleData, error) {
	c := &o.core
	total := c.TotalArticles
	if total == 0 || limit <= 0 {
		return nil, nil
	}
	tc := tailCovered(c)
	slots := feedSlots(c)

	// An article counts when it belongs to the selection AND has not expired —
	// chron < the feed's AddIdx means retention bumped past it and deleted its
	// assets, so syndicating it would serve 404s. Nil-safe for a deleted feed
	// (already excluded by the selector anyway).
	live := func(chron, feedID int) bool {
		if !include[feedID] {
			return false
		}
		ch := c.Feeds[feedID]
		return ch == nil || chron >= ch.AddIdx
	}

	var out []ArticleData // newest→oldest while collecting

	// The delta region is resident (the chain is parsed once per cycle and
	// memoized), so it costs no extra store round-trip.
	if total > tc {
		deltas, err := o.loadDeltaArticles(ctx)
		if err != nil {
			return nil, err
		}
		for i := total - 1; i >= tc && len(out) < limit; i-- {
			if ad := deltas[i-tc]; live(i, ad.FeedID) {
				out = append(out, ad)
			}
		}
	}

	skip := o.outPackSkipper(ctx, include)

	// One data pack held open at a time (dataPackCursor): the walk descends
	// through chrons, so data pack ids descend monotonically and the
	// single-slot cache hits nearly always.
	cur := newDataPackCursor(o)
	article := func(pack *idxPack, chron int) (ArticleData, error) {
		packID, off := pack.getPackRef(chron)
		ad, err := cur.at(ctx, chron, packID, off)
		if err != nil {
			return ArticleData{}, err
		}
		return *ad, nil
	}

	for p := (tc - 1) / idxPackSize; p >= 0 && len(out) < limit; p-- {
		if tc == 0 {
			break
		}
		if skip(p) {
			continue
		}
		pack, err := loadIdxPack(o.fetcher(ctx), c, p, slots)
		if err != nil {
			return nil, err
		}
		base := p * idxPackSize
		for i := min(pack.packSize, tc-base) - 1; i >= 0 && len(out) < limit; i-- {
			chron := base + i
			if !live(chron, int(pack.feedIDs[i])) {
				continue
			}
			ad, err := article(pack, chron)
			if err != nil {
				return nil, err
			}
			out = append(out, ad)
		}
	}

	slices.Reverse(out) // → oldest→newest
	return out, nil
}

// outPackSkipper reports which finalized idx packs hold ZERO entries of the
// selected feeds and so need no fetch at all. It reads the header summary
// (idx/h<N>.gz) — the same per-pack cumulative counts the reader uses to skip
// packs during filtered navigation — plus the latest pack's header to close the
// last delta.
//
// The counts are all-time (writeIdxHeader sources them from the immutable
// per-feed totals), so a nonzero count does not prove an entry is still live —
// which is exactly why the skip is only ever taken on ZERO. Any problem reading
// the summary degrades to "never skip", never to a wrong answer.
func (o *DB) outPackSkipper(ctx context.Context, include map[int]bool) func(p int) bool {
	never := func(int) bool { return false }
	// The cums are include-INDEPENDENT, so one summary read serves every
	// sparse output of a cycle: memoized per handle, one attempt (a degraded
	// read is not retried per output).
	if !o.outCumsBuilt {
		o.outCumsBuilt = true
		o.outCums = o.loadOutCums(ctx)
	}
	cums := o.outCums
	if cums == nil {
		return never
	}
	n := len(cums) - 1
	return func(p int) bool {
		if p < 0 || p >= n {
			return false // the latest pack is always walked
		}
		for id := range include {
			if cums[p+1].feedCount(id) != cums[p].feedCount(id) {
				return false
			}
		}
		return true
	}
}

// loadOutCums reads and parses the idx header summary plus the latest pack's
// header into the per-pack cumulative counts the skip predicate compares. nil
// on any problem — the callers degrade to never-skip, never to a wrong answer.
func (o *DB) loadOutCums(ctx context.Context) []*idxPack {
	c := &o.core
	n := c.hdrPacks()
	if n == 0 || n != numFinalizedIdx(c.TotalArticles) {
		return nil // no summary, or it lags the finalized packs
	}

	cums := make([]*idxPack, n+1)
	buf, err := o.readGz(ctx, c.Names.hsumKey())
	if err != nil {
		slog.Debug("out-feed pack skip unavailable", "error", err)
		return nil
	}
	if _, err := eachSummaryHeader(buf, n, func(k int, hdr *idxPack, perr error) error {
		if perr != nil {
			return perr
		}
		cums[k] = hdr
		return nil
	}); err != nil {
		return nil
	}
	// The cumulative counts AFTER the last finalized pack live in the latest
	// pack's header, which the summary (finalized packs only) does not carry.
	tailKey, _, err := idxKeyAndSize(c, n)
	if err != nil {
		slog.Debug("out-feed pack skip unavailable", "error", err)
		return nil
	}
	hbuf, err := o.readIdxHeader(ctx, tailKey)
	if err != nil {
		slog.Debug("out-feed pack skip unavailable", "error", err)
		return nil
	}
	latest, err := parseIdxPack(hbuf, n, 0, 0)
	if err != nil {
		return nil
	}
	cums[n] = latest
	return cums
}
