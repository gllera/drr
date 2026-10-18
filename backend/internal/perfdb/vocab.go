package perfdb

import (
	"fmt"
	"math"
	"sort"
	"strings"
)

// The synthetic vocabulary and the title generator (design §7.1). No word
// comes from any real title (D40): the filler is made by a seeded syllable
// generator, and only the gated tokens' SHARES come from the real sample
// (design §11.3).

// The gated tokens' exact rates. A placement is the whole word 60 % of the
// time, else the word plus a synthetic suffix, so the prefix queries also
// match words that are not the token itself.
const (
	rateDe       = 0.341
	rateLa       = 0.159 // every la title also has de
	rateDeLaCon  = 0.036
	rateCon      = 0.192
	rateConDeNoL = 0.226 // con given de ∧ ¬la
	rateDes      = 0.065 // independent of the others
	rateWhole    = 0.6
	rateDense    = 0.305 // the dense rule's marker: ≥ 30 % of LIVE rows (spec §8) after the expiry history
	rateSparse   = 0.01  // the sparse rule's marker, kept only in the read prefix
	vocabSize    = 20_000
	denseMarker  = "zdense"
	sparseMarker = "zsparse"
)

// The joint (de, la, con) table as cumulative cells of one uniform, so every
// joint rate is exact: de∧la∧con, de∧la∧¬con, de∧¬la∧con, de∧¬la∧¬con,
// ¬de∧con, ¬de∧¬con.
var jointCells = func() [5]float64 {
	deNoLa := rateDe - rateLa
	deNoLaCon := deNoLa * rateConDeNoL
	noDeCon := rateCon - rateDeLaCon - deNoLaCon
	c := [5]float64{rateDeLaCon, rateLa, rateLa + deNoLaCon, rateDe, rateDe + noDeCon}
	return c
}()

// TitlePlan is which gated tokens one article's title carries.
type TitlePlan struct {
	De, La, Con, Des   bool
	ConWhole, DesWhole bool // the whole word, else the word plus a suffix
	Dense              bool // the dense rule's marker
	Sparse             bool // the sparse rule's marker (the builder keeps it only in the read prefix)
}

// weyl is the id-th term of a Weyl sequence, frac(offset + id·alpha): for an
// irrational alpha its terms are equidistributed with discrepancy
// O(log n / n), so a threshold hits its rate exactly to within a few parts
// per million over 1M ids — which a hash cannot (its binomial spread is
// ±0.2 % relative at 1M, straddling the search budget). The alphas are
// square roots of distinct square-free numbers, less integers: rationally
// independent, so the tokens are independent (no alpha is an integer
// combination of another, as √5−2 = 2(φ−1)−1 was).
func weyl(id int64, seed uint64, alpha float64, salt uint64) float64 {
	offset := float64(mix(seed^salt)>>11) / (1 << 53)
	_, f := math.Modf(offset + float64(id)*alpha)
	return f
}

var (
	alphaJoint = math.Sqrt2 - 1
	alphaDes   = math.Sqrt(3) - 1
	alphaWhole = math.Sqrt(13) - 3
	alphaDense = math.Phi - 1
	alphaSpars = math.Sqrt(7) - 2
	alphaDesW  = math.Sqrt(11) - 3
)

// Placement is pure: which gated tokens article id's title carries.
func Placement(id int64, seed uint64) TitlePlan {
	var p TitlePlan
	u := weyl(id, seed, alphaJoint, 1)
	switch {
	case u < jointCells[0]:
		p.De, p.La, p.Con = true, true, true
	case u < jointCells[1]:
		p.De, p.La = true, true
	case u < jointCells[2]:
		p.De, p.Con = true, true
	case u < jointCells[3]:
		p.De = true
	case u < jointCells[4]:
		p.Con = true
	}
	p.Des = weyl(id, seed, alphaDes, 2) < rateDes
	p.ConWhole = weyl(id, seed, alphaWhole, 3) < rateWhole
	p.DesWhole = weyl(id, seed, alphaDesW, 4) < rateWhole
	p.Dense = weyl(id, seed, alphaDense, 5) < rateDense
	p.Sparse = weyl(id, seed, alphaSpars, 6) < rateSparse
	return p
}

// mix is splitmix64's finalizer: the per-id hash for everything that need
// not be exact (feed choice, lengths, filler words, bodies).
func mix(x uint64) uint64 {
	x += 0x9e3779b97f4a7c15
	x = (x ^ (x >> 30)) * 0xbf58476d1ce4e5b9
	x = (x ^ (x >> 27)) * 0x94d049bb133111eb
	return x ^ (x >> 31)
}

// draw is a hash of (seed, id, salt).
func draw(seed uint64, id int64, salt uint64) uint64 {
	return mix(mix(seed^salt*0x632be59bd9b4e019) ^ uint64(id)) //nolint:gosec // G115: ids are non-negative
}

// unitDraw is draw as a uniform in [0, 1).
func unitDraw(seed uint64, id int64, salt uint64) float64 {
	return float64(draw(seed, id, salt)>>11) / (1 << 53)
}

// vocab is the filler: vocabSize distinct syllable words (no z, so the rule
// markers stay unique; no de, la, con… or des…, so the gated rates are the
// placed ones), with a Zipf (s = 1) cumulative weight table.
type vocab struct {
	words []string
	cum   []float64
}

var (
	consonants = []string{"b", "c", "d", "f", "g", "h", "j", "k", "l", "m", "n", "p", "r", "s", "t", "v", "ch", "br", "tr", "pl"}
	vowels     = []string{"a", "e", "i", "o", "u", "ai", "ou"}
	codas      = []string{"", "", "", "n", "r", "s", "l"}
)

func syllable(h uint64) string {
	return consonants[h%uint64(len(consonants))] + vowels[(h>>8)%uint64(len(vowels))] + codas[(h>>16)%uint64(len(codas))]
}

// gated reports whether w would collide with a gated token.
func gated(w string) bool {
	return w == "de" || w == "la" || strings.HasPrefix(w, "con") || strings.HasPrefix(w, "des")
}

func newVocab(seed uint64) *vocab {
	v := &vocab{}
	seen := map[string]bool{}
	for i := uint64(0); len(v.words) < vocabSize; i++ {
		h := mix(seed ^ (i * 0x9e3779b97f4a7c15))
		var b strings.Builder
		for s := range 1 + h%4 {
			b.WriteString(syllable(mix(h + s)))
		}
		w := b.String()
		if seen[w] || gated(w) {
			continue
		}
		seen[w] = true
		v.words = append(v.words, w)
	}
	v.cum = make([]float64, len(v.words))
	total := 0.0
	for i := range v.words {
		total += 1 / float64(i+1)
		v.cum[i] = total
	}
	for i := range v.cum {
		v.cum[i] /= total
	}
	return v
}

// pick is a Zipf draw for u in [0, 1).
func (v *vocab) pick(u float64) string {
	return v.words[min(sort.SearchFloat64s(v.cum, u), len(v.words)-1)]
}

// suffix is a synthetic ending for a gated prefix placement.
func suffix(h uint64) string { return syllable(h) }

// Title builds article id's title: 6–20 words (mean 13), the gated tokens of
// its Placement at hashed positions among Zipf filler. sparse says whether
// the sparse marker may appear (the caught-up read prefix only).
func (v *vocab) Title(id int64, seed uint64, sparse bool) string {
	p := Placement(id, seed)
	var gatedWords []string
	if p.De {
		gatedWords = append(gatedWords, "de")
	}
	if p.La {
		gatedWords = append(gatedWords, "la")
	}
	if p.Con {
		w := "con"
		if !p.ConWhole {
			w += suffix(draw(seed, id, 11))
		}
		gatedWords = append(gatedWords, w)
	}
	if p.Des {
		w := "des"
		if !p.DesWhole {
			w += suffix(draw(seed, id, 12))
		}
		gatedWords = append(gatedWords, w)
	}
	if p.Dense {
		gatedWords = append(gatedWords, denseMarker)
	}
	if p.Sparse && sparse {
		gatedWords = append(gatedWords, sparseMarker)
	}
	n := max(6+int(draw(seed, id, 13)%15), len(gatedWords))
	words := make([]string, 0, n)
	for i := range n - len(gatedWords) {
		words = append(words, v.pick(unitDraw(seed, id, 100+uint64(i)))) //nolint:gosec // G115: i ≥ 0
	}
	for i, g := range gatedWords {
		at := int(draw(seed, id, 200+uint64(i)) % uint64(len(words)+1)) //nolint:gosec // G115: small
		words = append(words[:at], append([]string{g}, words[at:]...)...)
	}
	// A capital first letter, except on a rule marker: the rules match case
	// sensitively (title=/zdense/), and "Zdense" would miss.
	if w := words[0]; w != denseMarker && w != sparseMarker {
		words[0] = strings.ToUpper(w[:1]) + w[1:]
	}
	return strings.Join(words, " ")
}

// bodyQuantiles is the production store's body sizes, length(body) (the
// stored gzip member), at fixed quantiles: 110,530 rows measured 2026-10-18,
// mean 2,915 B, 23.5 % over 4,000 B. As with the gated tokens, only the
// sizes come from the real store; the prose is synthetic.
var bodyQuantiles = []struct{ q, size float64 }{
	{0, 112}, {0.001, 170}, {0.01, 211}, {0.05, 278}, {0.1, 355}, {0.15, 490}, {0.2, 751},
	{0.25, 1179}, {0.3, 1408}, {0.4, 1791}, {0.5, 2282}, {0.6, 2865}, {0.7, 3488}, {0.8, 4338},
	{0.85, 4936}, {0.9, 5741}, {0.95, 7217}, {0.975, 9128}, {0.99, 12709}, {0.995, 16010},
	{0.999, 34409}, {0.9999, 96853}, {1, 279047},
}

// bodyTarget is article id's compressed body size in bytes: an inverse-CDF
// draw from bodyQuantiles, log-linear between knots, so a store's
// length(body) follows production's (a mean of about 2.9 KB; a maximum near
// 279 KB at 1M rows).
func bodyTarget(id int64, seed uint64) int {
	u := unitDraw(seed, id, 25)
	k := sort.Search(len(bodyQuantiles), func(i int) bool { return bodyQuantiles[i].q > u }) // 1 ≤ k < len: u is in [0, 1)
	lo, hi := bodyQuantiles[k-1], bodyQuantiles[k]
	return int(math.Round(lo.size * math.Pow(hi.size/lo.size, (u-lo.q)/(hi.q-lo.q))))
}

// paraWords is a Body paragraph's length in words.
const paraWords = 45

// Body is article id's content: words Zipf words of prose (at least one) in
// paragraphs of paraWords, then, on the asset-referencing rows (refs), 0–3
// references into the shared asset keys. The builder sizes words so the
// stored member lands on bodyTarget.
func (v *vocab) Body(id int64, seed uint64, words int, refs bool, keys int) string {
	words = max(words, 1)
	var b strings.Builder
	b.Grow(words*9 + 128)
	b.WriteString("<p>")
	for i := range words {
		switch {
		case i == 0:
		case i%paraWords == 0:
			b.WriteString("</p><p>")
		default:
			b.WriteByte(' ')
		}
		b.WriteString(v.pick(unitDraw(seed, id, 1000+uint64(i)))) //nolint:gosec // G115: i ≥ 0
	}
	b.WriteString("</p>")
	if refs {
		for r := range draw(seed, id, 14) % 4 {
			fmt.Fprintf(&b, `<img src="%s">`, AssetKey(int(draw(seed, id, 15+r)%uint64(keys)))) //nolint:gosec // G115: keys > 0
		}
	}
	return b.String()
}

// AssetKey is the k-th shared perf asset's key.
func AssetKey(k int) string {
	return fmt.Sprintf("assets/%02x/%016x.webp", k%256, mix(uint64(k))) //nolint:gosec // G115: k ≥ 0
}
