package doctor

import (
	"cmp"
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

	maxBlockRunes = 200
)

// Article is one sampled article: its content (not its summary) and the
// processing notes of its fetch, when known.
type Article struct {
	ID        int64
	Title     string
	Link      string // the article's own link: its own host is no sponsor
	Content   string
	FetchedAt int64 // Unix seconds
	Notes     []mod.Note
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

// Thin reports a sample whose median word count is below ThinMedianWords.
func Thin(arts []Article) *Finding {
	if len(arts) < MinSample {
		return nil
	}
	counts := make([]int, len(arts))
	for i, a := range arts {
		counts[i] = mod.Words(ThinText(a.Content))
	}
	sorted := slices.Clone(counts)
	slices.Sort(sorted)
	m := sorted[len(sorted)/2]
	if m >= ThinMedianWords {
		return nil
	}
	// The sample article nearest the median.
	best := 0
	for i, c := range counts {
		if abs(c-m) < abs(counts[best]-m) {
			best = i
		}
	}
	return &Finding{
		Check: "thin", Count: len(arts), Of: len(arts), MedianWords: m,
		Samples: []int64{arts[best].ID},
		Text:    fmt.Sprintf("Thin: %d words median over the last %d articles", m, len(arts)),
	}
}

func abs(n int) int {
	if n < 0 {
		return -n
	}
	return n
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

func (c *cluster) matches(o occurrence) bool {
	if o.sig != "" || c.rep.sig != "" {
		return o.sig == c.rep.sig
	}
	return jaccard(o.tokens, c.rep.tokens) >= Similar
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

// linkTexts is the folded text of each <a> under a block's node. A block
// whose node is the body (loose text) owns none: the anchors are other blocks'.
func linkTexts(n *html.Node) []string {
	if n == nil || n.Parent == nil {
		return nil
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
	walk(n)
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

func occurrences(a Article) []occurrence {
	blocks := mod.Blocks(body(a.Content))
	title := engine.Fold(a.Title)
	own := ""
	if u, err := url.Parse(a.Link); err == nil {
		own = u.Hostname()
	}
	var out []occurrence
	for i, bl := range blocks {
		toks := strings.Fields(engine.Fold(bl.Text))
		toks = removeRun(toks, strings.Fields(title))
		// The floor counts the block before its link texts go: a label plus
		// a per-article link ("Seguir leyendo: <story>") is judged by both.
		wide := len(tokenize(strings.Join(toks, " ")))
		for _, l := range linkTexts(bl.Node) {
			toks = removeRun(toks, strings.Fields(l))
		}
		o := occurrence{tokens: tokenize(strings.Join(toks, " ")), text: bl.Text, pos: (float64(i) + 0.5) / float64(len(blocks))}
		if len(o.tokens) == 0 {
			if len(bl.Images) == 0 {
				continue
			}
			// A link to the article's own host (a lead image linking to its
			// own post) says nothing about a banner.
			foreign := slices.DeleteFunc(slices.Clone(bl.Hosts), func(h string) bool { return h == own })
			alts, hosts := strings.Join(uniqSorted(bl.Images), "\x00"), strings.Join(uniqSorted(foreign), "\x00")
			if alts == "" && hosts == "" {
				continue // alt-less images with no link: no signature
			}
			o.sig = alts + "|" + hosts
			o.text = o.sig
		} else if wide < MinRepeatedTokens {
			continue
		}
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

// Repeated reports blocks held, once normalized, by at least
// ceil(RepeatedShare × n) of the n articles.
func Repeated(arts []Article) []Finding {
	n := len(arts)
	if n < MinSample {
		return nil
	}
	var clusters []*cluster
	for ai, a := range arts {
		for _, o := range occurrences(a) {
			var c *cluster
			for _, cand := range clusters {
				if cand.matches(o) {
					c = cand
					break
				}
			}
			if c == nil {
				c = &cluster{rep: o, arts: map[int]struct{}{}}
				clusters = append(clusters, c)
			}
			if _, held := c.arts[ai]; held {
				continue
			}
			c.arts[ai] = struct{}{}
			c.ratios = append(c.ratios, o.pos)
			c.ids = append(c.ids, a.ID)
		}
	}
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

// Fallbacks reports each note kind carried by at least FallbackMin of the
// items. An item counts once per kind, under its first note of that kind.
func Fallbacks(notes [][]mod.Note) []Finding {
	counts := map[string]int{}
	reasons := map[string]map[string]int{}
	for _, item := range notes {
		seen := map[string]bool{}
		for _, n := range item {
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
		out = append(out, Finding{
			Check: k, Count: counts[k], Of: len(notes), Reasons: reasons[k],
			Text: fmt.Sprintf("Fallback %s: %d of %d recorded items", k, counts[k], len(notes)),
		})
	}
	return out
}

// Content runs checks 1, 2 and 4 over a sample: what a preview and a replay
// report.
func Content(arts []Article) []Finding {
	var out []Finding
	if f := Thin(arts); f != nil {
		out = append(out, *f)
	}
	out = append(out, Repeated(arts)...)
	notes := make([][]mod.Note, len(arts))
	for i, a := range arts {
		notes[i] = a.Notes
	}
	return append(out, Fallbacks(notes)...)
}
