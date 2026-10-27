package doctor

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"math"
	"net/url"
	"slices"
	"strings"
	"unicode"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"

	"drr/engine"
	"drr/mod"
)

// The initial thresholds (D173); the corpus run sets the final ones.
const (
	ThinMedianWords = 120
	RepeatedShare   = 0.6
	MinSample       = 3
	DuplicateDays   = 30
	FallbackMin     = 3
	Similar         = 0.6 // token Jaccard of two text blocks

	// MinRepeatedTokens is the fewest tokens a text block has, with the
	// article's own title and its numbers removed but its link texts still
	// in, to count as repeated: on the corpus run about 25 of 55 findings
	// were 1-3-token headings and labels ("Code", "Intro", "Credits"), and
	// every real boilerplate block had 6 or more; counting after the link
	// texts went hid "Seguir leyendo: <link>" and "Previous article: <link>"
	// blocks. Similarity still compares the link-free tokens.
	MinRepeatedTokens = 4
	// MinDuplicateTokens is the fewest tokens a title has to be compared:
	// dev.to's "[Boost]" posts share a title and are different articles.
	MinDuplicateTokens = 3

	// StripDriftMinWords is the fewest words a removed block has, link texts
	// not counted, to be taken for story text when no other sample's removals
	// share it (D177). A byline or a tag list is shorter or all
	// links. "Shared with any other sample" is provisional until production
	// removals exist.
	StripDriftMinWords = 12
	// StripDriftMaxSample is the most samples check 6 reads: a feed's newest
	// (trace.Store.StrippedSince's limit). StripDrift compares each sample's
	// removals with every other's, and a busy feed's 7 days (4,900 samples)
	// took 27 s (D177, final Minor 1).
	StripDriftMaxSample = 500

	// maxEdgeBlocks bounds the blocks Repeated reads of one article: its
	// first and its last, where boilerplate sits (D173, checkup M10).
	maxEdgeBlocks = 100

	maxBlockRunes = 200
)

// Article is one sampled article: its content (not its summary) and the
// processing notes of its fetch, when known. ID is -1 for an article stored
// nowhere (a previewed one, a replayed one its fetch did not store): no
// finding names it as a sample, since 0 is a valid id (D173).
type Article struct {
	ID        int64
	Title     string
	Link      string // the article's own link: its own host is no sponsor
	Content   string
	FetchedAt int64 // Unix seconds
	Notes     []mod.Note
	Stripped  []string // what #strip removed, each fragment as kept (mod.RawItem.Stripped): the stripped check's input
}

// Title is one article's title row, for the duplicate check.
type Title struct {
	ID        int64
	Title     string
	FetchedAt int64 // Unix seconds
}

// Finding is one problem a check found.
type Finding struct {
	Check        string         `json:"check" jsonschema:"Which check: thin, repeated, duplicates, a note kind (excerpt, truncated, ai-failed, strip-held, selfhost-kept) or coverage."`
	Text         string         `json:"text" jsonschema:"The finding as one plain sentence."`
	Count        int            `json:"count,omitzero" jsonschema:"How many articles or items show it."`
	Of           int            `json:"of,omitzero" jsonschema:"Out of how many articles or items were looked at."`
	MedianWords  int            `json:"median_words,omitzero" jsonschema:"Thin check: the sample's median word count."`
	Block        string         `json:"block,omitempty" jsonschema:"Repeated check: the repeated block's text (cut to 200 characters), or its image and link signature."`
	Where        string         `json:"where,omitempty" jsonschema:"Repeated check: where the block sits in an article: start, middle or end."`
	Samples      []int64        `json:"samples,omitempty" jsonschema:"Ids of articles that show the finding."`
	Reasons      map[string]int `json:"reasons,omitempty" jsonschema:"Fallback checks: how many items carry each note reason."`
	Reason       string         `json:"reason,omitempty" jsonschema:"Fallback checks: the reason most of those items carry; absent when none has one."`
	Cause        string         `json:"cause,omitempty" jsonschema:"Fallback checks: that reason's likely cause (for excerpt and truncated notes), e.g. blocked from the server for HTTP 403; absent when no cause is known."`
	Next         string         `json:"next,omitempty" jsonschema:"Fallback checks: the next step for that cause; absent with no cause."`
	CauseCount   int            `json:"cause_count,omitzero" jsonschema:"Fallback checks: how many items carry a reason with that cause (HTTP 404 and 410 alike are the page gone); absent with no cause."`
	Acknowledged bool           `json:"acknowledged,omitzero" jsonschema:"True when a checkup feed's ok list names this finding."`
}

// body parses content into a body element; nil when it cannot be parsed.
func body(content string) *html.Node {
	nodes, err := mod.ParseBodyFragment(content)
	if err != nil {
		return nil
	}
	b := &html.Node{Type: html.ElementNode, DataAtom: atom.Body, Data: "body"}
	for _, n := range nodes {
		b.AppendChild(n)
	}
	return b
}

// ThinText is the plain text a check counts: the parsed content's text.
func ThinText(content string) string {
	b := body(content)
	if b == nil {
		return ""
	}
	return mod.NodeText(b)
}

// median is v's middle value, the mean of the two middle ones for an even
// count, as checks 1 and 5 both take it (D176); v is left as it is,
// and an empty v is 0.
func median[T int | float64](v []T) float64 {
	if len(v) == 0 {
		return 0
	}
	s := slices.Clone(v)
	slices.Sort(s)
	m := float64(s[len(s)/2])
	if len(s)%2 == 0 {
		m = (float64(s[len(s)/2-1]) + m) / 2
	}
	return m
}

// Thin reports a sample whose median word count is below ThinMedianWords.
// MedianWords is the median rounded down, so a reported median is always
// under the threshold it failed (119.5 is 119).
func Thin(arts []Article) *Finding {
	if len(arts) < MinSample {
		return nil
	}
	counts := make([]int, len(arts))
	for i, a := range arts {
		counts[i] = mod.Words(ThinText(a.Content))
	}
	m := median(counts)
	if m >= ThinMedianWords {
		return nil
	}
	// The stored sample article nearest the median; none is named when no
	// article is stored.
	best := -1
	for i, c := range counts {
		if arts[i].ID != -1 && (best == -1 || math.Abs(float64(c)-m) < math.Abs(float64(counts[best])-m)) {
			best = i
		}
	}
	words := int(math.Floor(m))
	f := &Finding{
		Check: "thin", Count: len(arts), Of: len(arts), MedianWords: words,
		Text: fmt.Sprintf("Thin: %d words median over the last %d articles", words, len(arts)),
	}
	if best != -1 {
		f.Samples = []int64{arts[best].ID}
	}
	return f
}

// occurrence is one normalized block of one article.
type occurrence struct {
	tokens map[string]struct{}
	sig    string // set for a text-less block
	text   string // for the finding
	pos    float64
}

type cluster struct {
	rep    occurrence
	arts   map[int]struct{}
	ids    []int64
	ratios []float64
}

func (c *cluster) matches(o occurrence) bool { return alike(c.rep, o) }

// alike is whether two blocks are one: the same signature, or text tokens
// with a Jaccard of at least Similar.
func alike(a, b occurrence) bool {
	if a.sig != "" || b.sig != "" {
		return a.sig == b.sig
	}
	return jaccard(a.tokens, b.tokens) >= Similar
}

// tokenize splits folded text into a token set without the all-digit tokens.
func tokenize(s string) map[string]struct{} {
	t := map[string]struct{}{}
	for _, w := range strings.Fields(s) {
		if strings.IndexFunc(w, func(r rune) bool { return !unicode.IsNumber(r) }) < 0 {
			continue
		}
		t[w] = struct{}{}
	}
	return t
}

func jaccard(a, b map[string]struct{}) float64 {
	n := 0
	for k := range a {
		if _, ok := b[k]; ok {
			n++
		}
	}
	u := len(a) + len(b) - n
	if u == 0 {
		return 0
	}
	return float64(n) / float64(u)
}

func uniqSorted(v []string) []string {
	s := slices.Clone(v)
	slices.Sort(s)
	return slices.Compact(s)
}

// linkTexts is the folded text of each <a> the block itself holds: under its
// node, or, for a loose block (text between its siblings' blocks, its node
// the parent), under its own parts, never other blocks' anchors (checkup M9).
func linkTexts(bl mod.Block) []string {
	roots := []*html.Node{bl.Node}
	if bl.Loose {
		roots = bl.Parts
	}
	var out []string
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode && n.DataAtom == atom.A {
			if t := engine.Fold(mod.NodeText(n)); t != "" {
				out = append(out, t)
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	for _, r := range roots {
		if r != nil {
			walk(r)
		}
	}
	return out
}

// removeRun deletes every occurrence of the token run from toks, whole
// tokens only: a short phrase never cuts into a longer word (D173).
func removeRun(toks, run []string) []string {
	if len(run) == 0 {
		return toks
	}
	out := toks[:0:0]
	for i := 0; i < len(toks); {
		if i+len(run) <= len(toks) && slices.Equal(toks[i:i+len(run)], run) {
			i += len(run)
			continue
		}
		out = append(out, toks[i])
		i++
	}
	return out
}

// sign normalizes one block as Repeated compares it: the article's own title,
// its link texts and its numbers removed. ok is false for a block that signs
// nothing. words counts the tokens of text left (numbers included), which
// StripDrift measures a removal by.
func sign(bl mod.Block, title, own string) (o occurrence, words int, ok bool) {
	toks := strings.Fields(engine.Fold(bl.Text))
	toks = removeRun(toks, strings.Fields(title))
	// The floor counts the block before its link texts go: a label plus
	// a per-article link ("Seguir leyendo: <story>") is judged by both.
	wide := len(tokenize(strings.Join(toks, " ")))
	for _, l := range linkTexts(bl) {
		toks = removeRun(toks, strings.Fields(l))
	}
	words = len(toks)
	o = occurrence{tokens: tokenize(strings.Join(toks, " ")), text: bl.Text}
	if len(o.tokens) == 0 {
		// A block with no text left is a banner only by where it points:
		// a link to the article's own host (a lead image linking to its own
		// post) says nothing, and alt text alone never makes one. A block of
		// links only is judged by the floor too, as a text block is.
		foreign := slices.DeleteFunc(slices.Clone(bl.Hosts), func(h string) bool { return h == own })
		if len(foreign) == 0 || (len(bl.Images) == 0 && wide < MinRepeatedTokens) {
			return o, words, false
		}
		o.sig = strings.Join(uniqSorted(bl.Images), "\x00") + "|" + strings.Join(uniqSorted(foreign), "\x00")
		o.text = o.sig
	} else if wide < MinRepeatedTokens {
		return o, words, false
	}
	return o, words, true
}

// ownHost is the host of an article's own link.
func ownHost(link string) string {
	if u, err := url.Parse(link); err == nil {
		return u.Hostname()
	}
	return ""
}

// occurrences signs an article's first and last maxEdgeBlocks blocks.
func occurrences(a Article) []occurrence {
	blocks := mod.Blocks(body(a.Content))
	title := engine.Fold(a.Title)
	own := ownHost(a.Link)
	var out []occurrence
	for i, bl := range blocks {
		if i >= maxEdgeBlocks && i < len(blocks)-maxEdgeBlocks {
			continue
		}
		o, _, ok := sign(bl, title, own)
		if !ok {
			continue
		}
		o.pos = (float64(i) + 0.5) / float64(len(blocks))
		out = append(out, o)
	}
	return out
}

func cut(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}

// clusterIndex finds the first cluster an occurrence matches without
// comparing it with every cluster (checkup M10). Two token sets with a Jaccard
// of at least Similar share at least ceil(Similar × the probe's size) tokens,
// so by the prefix filter the postings of the probe's rarest
// size-need+1 tokens hold every match.
type clusterIndex struct {
	all     []*cluster
	posting map[string][]int
	sigs    map[string]int
}

func newClusterIndex() *clusterIndex {
	return &clusterIndex{posting: map[string][]int{}, sigs: map[string]int{}}
}

func (x *clusterIndex) find(o occurrence) *cluster {
	if o.sig != "" {
		if i, ok := x.sigs[o.sig]; ok {
			return x.all[i]
		}
		return nil
	}
	n := len(o.tokens)
	need := int(math.Ceil(Similar * float64(n)))
	toks := slices.Collect(maps.Keys(o.tokens))
	slices.SortFunc(toks, func(a, b string) int {
		return cmp.Or(cmp.Compare(len(x.posting[a]), len(x.posting[b])), cmp.Compare(a, b))
	})
	seen := map[int]struct{}{}
	var cands []int
	for _, t := range toks[:n-need+1] {
		for _, i := range x.posting[t] {
			if _, ok := seen[i]; !ok {
				seen[i] = struct{}{}
				cands = append(cands, i)
			}
		}
	}
	slices.Sort(cands) // the first match in creation order, as a linear scan
	for _, i := range cands {
		if x.all[i].matches(o) {
			return x.all[i]
		}
	}
	return nil
}

func (x *clusterIndex) add(o occurrence) *cluster {
	c := &cluster{rep: o, arts: map[int]struct{}{}}
	i := len(x.all)
	x.all = append(x.all, c)
	if o.sig != "" {
		x.sigs[o.sig] = i
		return c
	}
	for t := range o.tokens {
		x.posting[t] = append(x.posting[t], i)
	}
	return c
}

// Repeated reports blocks held, once normalized, by at least
// ceil(RepeatedShare × n) of the n articles. It reads each article's first and
// last maxEdgeBlocks blocks and stops, with nothing, when ctx is done.
func Repeated(ctx context.Context, arts []Article) []Finding {
	n := len(arts)
	if n < MinSample {
		return nil
	}
	idx := newClusterIndex()
	for ai, a := range arts {
		if ctx.Err() != nil {
			return nil
		}
		for _, o := range occurrences(a) {
			c := idx.find(o)
			if c == nil {
				c = idx.add(o)
			}
			if _, held := c.arts[ai]; held {
				continue
			}
			c.arts[ai] = struct{}{}
			c.ratios = append(c.ratios, o.pos)
			if a.ID != -1 {
				c.ids = append(c.ids, a.ID)
			}
		}
	}
	clusters := idx.all
	need := int(math.Ceil(RepeatedShare * float64(n)))
	var out []Finding
	for _, c := range clusters {
		if len(c.arts) < need {
			continue
		}
		slices.Sort(c.ratios)
		where := "middle"
		switch m := c.ratios[len(c.ratios)/2]; {
		case m < 1.0/3:
			where = "start"
		case m > 2.0/3:
			where = "end"
		}
		slices.Sort(c.ids)
		out = append(out, Finding{
			Check: "repeated", Count: len(c.arts), Of: n, Block: cut(strings.ReplaceAll(c.rep.text, "\x00", ", "), maxBlockRunes),
			Where: where, Samples: c.ids[:min(3, len(c.ids))],
			Text: fmt.Sprintf("Repeated: one block in %d of the last %d articles (%s)", len(c.arts), n, where),
		})
	}
	// Stable whatever the article order: the biggest first, then by text.
	slices.SortFunc(out, func(a, b Finding) int {
		return cmp.Or(cmp.Compare(b.Count, a.Count), cmp.Compare(a.Block, b.Block))
	})
	return out
}

// Duplicates reports titles that fold alike on two articles within
// DuplicateDays of each other.
func Duplicates(titles []Title) []Finding {
	groups := map[string][]Title{}
	var order []string
	for _, t := range titles {
		k := engine.Fold(t.Title)
		if len(strings.Fields(k)) < MinDuplicateTokens {
			continue
		}
		if _, ok := groups[k]; !ok {
			order = append(order, k)
		}
		groups[k] = append(groups[k], t)
	}
	const window = int64(DuplicateDays) * 86400
	var out []Finding
	for _, k := range order {
		g := groups[k]
		var ids []int64
		for i, a := range g {
			for j, b := range g {
				if i != j && abs64(a.FetchedAt-b.FetchedAt) <= window {
					ids = append(ids, a.ID)
					break
				}
			}
		}
		if len(ids) < 2 {
			continue
		}
		slices.Sort(ids)
		out = append(out, Finding{
			Check: "duplicates", Count: len(ids), Samples: ids,
			Text: fmt.Sprintf("Duplicate titles: %d articles within %d days share a title; the feed's dedup_title would drop them", len(ids), DuplicateDays),
		})
	}
	slices.SortFunc(out, func(a, b Finding) int { return cmp.Compare(a.Samples[0], b.Samples[0]) })
	return out
}

func abs64(n int64) int64 {
	if n < 0 {
		return -n
	}
	return n
}

// NoteSample is one recorded item's notes and the stored article it became,
// nil for an item with none (D176; doctor cannot import trace).
type NoteSample struct {
	Article *int64
	Notes   []mod.Note
}

// Fallbacks reports each note kind carried by at least FallbackMin of the
// items. An item counts once per kind, under its first note of that kind.
// Each finding names its top reason (TopReason) and that reason's likely
// cause and next step (FallbackCause), and up to two articles whose items
// carry that reason (checkup M2).
// notes holds the items' notes (an item with none may be left out); of is how
// many items were looked at, noted or not, which the finding counts out of
// (spec §4: "4 of 12"), never fewer than len(notes) (D176).
func Fallbacks(notes []NoteSample, of int) []Finding {
	of = max(of, len(notes))
	counts := map[string]int{}
	reasons := map[string]map[string]int{}
	for _, item := range notes {
		seen := map[string]bool{}
		for _, n := range item.Notes {
			if seen[n.Kind] {
				continue
			}
			seen[n.Kind] = true
			counts[n.Kind]++
			if reasons[n.Kind] == nil {
				reasons[n.Kind] = map[string]int{}
			}
			reasons[n.Kind][n.Reason]++
		}
	}
	var out []Finding
	for _, k := range slices.SortedFunc(maps.Keys(counts), cmp.Compare[string]) {
		if counts[k] < FallbackMin {
			continue
		}
		top := TopReason(reasons[k])
		cause, next := FallbackCause(k, top)
		f := Finding{
			Check: k, Count: counts[k], Of: of, Reasons: reasons[k], Reason: top, Cause: cause, Next: next,
			Text: fmt.Sprintf("Fallback %s: %d of %d recorded items", k, counts[k], of),
		}
		if cause != "" {
			_, f.CauseCount = f.CauseReasons()
		}
		for _, item := range notes {
			if len(f.Samples) == 2 {
				break
			}
			// The item's first note of the kind, which is what was counted.
			i := slices.IndexFunc(item.Notes, func(n mod.Note) bool { return n.Kind == k })
			if item.Article != nil && i >= 0 && item.Notes[i].Reason == top {
				f.Samples = append(f.Samples, *item.Article)
			}
		}
		out = append(out, f)
	}
	return out
}

// Content runs checks 1, 2 and 4 and the stripped check over a sample: what a
// preview and a replay report. A finding's samples are the stored articles
// among them (an ID of -1 is named nowhere). The stripped check reads the
// articles #strip removed something from, as the checkup reads the recorded
// ones (D177).
func Content(ctx context.Context, arts []Article) []Finding {
	var out []Finding
	if f := Thin(arts); f != nil {
		out = append(out, *f)
	}
	out = append(out, Repeated(ctx, arts)...)
	if ctx.Err() != nil {
		return out
	}
	notes := make([]NoteSample, len(arts))
	var strips []StripSample
	for i, a := range arts {
		notes[i] = NoteSample{Notes: a.Notes}
		if a.ID != -1 {
			notes[i].Article = &arts[i].ID
		}
		if len(a.Stripped) > 0 {
			strips = append(strips, StripSample{Article: a.ID, Title: a.Title, Stripped: a.Stripped})
		}
	}
	out = append(out, Fallbacks(notes, len(arts))...)
	return append(out, StripDrift(strips)...)
}

// CoverageMin is the median coverage under which check 5 reports (D176).
const CoverageMin = 0.8

// CoverageSample is one sampled article's coverage against its page: Missing
// is the first sentence block the stored article lacks.
type CoverageSample struct {
	Article int64
	Share   float64
	Missing string
}

// LowCoverage reports a feed whose median coverage over at least MinSample
// samples is below CoverageMin; Samples is the worst article, Block its
// missing block.
func LowCoverage(s []CoverageSample) []Finding {
	if len(s) < MinSample {
		return nil
	}
	shares := make([]float64, len(s))
	worst := 0
	for i, c := range s {
		shares[i] = c.Share
		if c.Share < s[worst].Share {
			worst = i
		}
	}
	m := median(shares)
	if m >= CoverageMin {
		return nil
	}
	return []Finding{{
		Check: "coverage", Count: len(s), Of: len(s), Samples: []int64{s[worst].Article},
		Block: cut(s[worst].Missing, maxBlockRunes),
		Text:  fmt.Sprintf("Low coverage: the stored articles keep %d%% of their pages (median over %d sampled articles)", int(math.Round(m*100)), len(s)),
	}}
}
