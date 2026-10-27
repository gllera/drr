package doctor

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"drr/mod"
)

// Tests for D173.

const day = 86400

// para is one paragraph of n words no other (art, p) pair shares.
func para(art, p, n int) string {
	var b strings.Builder
	for i := range n {
		fmt.Fprintf(&b, "w%dx%dx%d ", art, p, i)
	}
	return "<p>" + b.String() + "</p>"
}

func TestThin(t *testing.T) {
	mk := func(n, w int) []Article {
		var a []Article
		for i := range n {
			a = append(a, Article{ID: int64(i), Content: para(i, 0, w)})
		}
		return a
	}
	f := Thin(mk(10, 65))
	if f == nil || f.Check != "thin" || f.MedianWords != 65 || len(f.Samples) != 1 {
		t.Fatalf("thin finding = %+v", f)
	}
	if Thin(mk(10, 400)) != nil {
		t.Error("400 words must not be thin")
	}
	if Thin(mk(2, 10)) != nil {
		t.Error("two articles are below MinSample")
	}
}

// D176: an even sample's median is the mean of its two middles, as
// LowCoverage takes it, not the upper one.
func TestThinEvenMedian(t *testing.T) {
	mk := func(words ...int) []Article {
		var a []Article
		for i, w := range words {
			a = append(a, Article{ID: int64(i), Content: para(i, 0, w)})
		}
		return a
	}
	// Middles 110 and 125: the upper middle passed, the mean 117.5 is thin.
	f := Thin(mk(200, 110, 125, 100))
	if f == nil || f.MedianWords != 117 || f.Samples[0] != 1 {
		t.Fatalf("thin finding = %+v, want median 117 (117.5 rounded down) and the first of the two samples nearest it", f)
	}
	// Middles 115 and 125: the mean is 120, not under the threshold.
	if f := Thin(mk(200, 115, 125, 100)); f != nil {
		t.Fatalf("median 120 reported thin: %+v", f)
	}
	// An odd sample keeps its middle.
	if f := Thin(mk(100, 119, 300)); f == nil || f.MedianWords != 119 {
		t.Fatalf("odd sample = %+v", f)
	}
	for _, tc := range []struct {
		v    []float64
		want float64
	}{{nil, 0}, {[]float64{0.5}, 0.5}, {[]float64{0.9, 0.1}, 0.5}, {[]float64{0.3, 0.1, 0.2}, 0.2}} {
		if got := median(tc.v); got != tc.want {
			t.Errorf("median(%v) = %v, want %v", tc.v, got, tc.want)
		}
	}
}

func TestRepeatedCreditLine(t *testing.T) {
	var arts []Article
	for i := range 10 {
		// Each article has its own title and link text, with words no other
		// article shares: without the removal the blocks fall under Similar.
		title := fmt.Sprintf("Alpha%[1]d Beta%[1]d Gamma%[1]d Delta%[1]d", i)
		c := para(i, 0, 40) + para(i, 1, 40) + para(i, 2, 40) +
			fmt.Sprintf(`<hr><p>La noticia <a href="https://news.example.com/n">Link%[1]d Text%[1]d Words%[1]d</a> fue publicada originalmente en News.example por Author%[1]d Name%[2]d.</p>`, i, i*7)
		arts = append(arts, Article{ID: int64(i), Title: title, Content: c})
	}
	fs := Repeated(bg, arts)
	if len(fs) != 1 {
		t.Fatalf("findings = %+v", fs)
	}
	f := fs[0]
	if f.Check != "repeated" || f.Count != 10 || f.Of != 10 || f.Where != "end" ||
		!strings.Contains(f.Block, "fue publicada originalmente") {
		t.Fatalf("finding = %+v", f)
	}
}

func TestRepeatedTitleRemovalIsWholeTokens(t *testing.T) {
	// The link text "here" must not cut "there" or "where" in the block; the
	// title "es" must not cut "estas". Distinct per-article link texts would
	// otherwise leave "t", "w" stubs that differ across articles.
	var arts []Article
	for i := range 10 {
		c := para(i, 0, 40) + para(i, 1, 40) +
			`<p>Read there and where it ends: <a href="https://news.example.com/n">here</a> estas notas fueron escritas para ustedes.</p>`
		arts = append(arts, Article{ID: int64(i), Title: "es", Content: c})
	}
	fs := Repeated(bg, arts)
	if len(fs) != 1 || fs[0].Count != 10 {
		t.Fatalf("findings = %+v", fs)
	}
	toks := occurrences(arts[0])
	last := toks[len(toks)-1].tokens
	for _, w := range []string{"there", "where", "estas"} {
		if _, ok := last[w]; !ok {
			t.Errorf("token %q was cut: %v", w, last)
		}
	}
	if _, ok := last["here"]; ok {
		t.Error("link text token survived")
	}
}

func TestRepeatedCountsAnArticleOnce(t *testing.T) {
	var arts []Article
	for i := range 10 {
		c := para(i, 0, 40)
		if i < 4 {
			c += `<p>Follow us on social networks today</p><p>Follow us on social networks today</p>`
		}
		arts = append(arts, Article{ID: int64(i), Content: c})
	}
	// 4 articles with the block twice: 4 < 6, and 8 occurrences must not count.
	if fs := Repeated(bg, arts); len(fs) != 0 {
		t.Fatalf("findings = %+v", fs)
	}
	// 6 articles reach the threshold; Count is 6, not 12.
	for i := 4; i < 6; i++ {
		arts[i].Content += `<p>Follow us on social networks today</p><p>Follow us on social networks today</p>`
	}
	fs := Repeated(bg, arts)
	if len(fs) != 1 || fs[0].Count != 6 {
		t.Fatalf("findings = %+v", fs)
	}
}

func TestRepeatedSimilarity(t *testing.T) {
	// 10 tokens each; one word drifts per article: Jaccard 9/11 = 0.82.
	var arts []Article
	for i := range 10 {
		c := para(i, 0, 40) + fmt.Sprintf(`<p>subscribe to our weekly newsletter for more great stories every single morning drift%d</p>`, i)
		arts = append(arts, Article{ID: int64(i), Content: c})
	}
	fs := Repeated(bg, arts)
	if len(fs) != 1 || fs[0].Count != 10 {
		t.Fatalf("near duplicates: %+v", fs)
	}
	// Half the tokens differ: Jaccard well under 0.6, so no cluster forms.
	arts = arts[:0]
	for i := range 10 {
		c := para(i, 0, 40) + fmt.Sprintf(`<p>subscribe to our weekly newsletter x%[1]da x%[1]db x%[1]dc x%[1]dd x%[1]de x%[1]df</p>`, i)
		arts = append(arts, Article{ID: int64(i), Content: c})
	}
	if fs := Repeated(bg, arts); len(fs) != 0 {
		t.Fatalf("dissimilar: %+v", fs)
	}
}

func TestRepeatedBelowMinSample(t *testing.T) {
	a := Article{ID: 1, Content: `<p>same block of words here</p>`}
	if fs := Repeated(bg, []Article{a, a}); fs != nil {
		t.Fatalf("findings = %+v", fs)
	}
}

func TestOrderIsStable(t *testing.T) {
	mk := func(rev bool) []Article {
		var arts []Article
		for i := range 10 {
			c := para(i, 0, 40) + `<p>first shared line of boilerplate text here</p>` + para(i, 1, 40) +
				`<p>second shared sentence appears at the very end too</p>`
			arts = append(arts, Article{ID: int64(i), Content: c})
		}
		if rev {
			slices.Reverse(arts)
		}
		return arts
	}
	a, b := Repeated(bg, mk(false)), Repeated(bg, mk(true))
	if len(a) != 2 || len(b) != 2 {
		t.Fatalf("findings = %+v / %+v", a, b)
	}
	for i := range a {
		if a[i].Block != b[i].Block || a[i].Where != b[i].Where {
			t.Errorf("order differs at %d: %+v vs %+v", i, a[i], b[i])
		}
	}
	now := int64(100 * day)
	ts := []Title{
		{ID: 1, Title: "Zeta Zeta Zeta", FetchedAt: now}, {ID: 2, Title: "Zeta Zeta Zeta", FetchedAt: now},
		{ID: 3, Title: "Alpha Alpha Alpha", FetchedAt: now}, {ID: 4, Title: "Alpha Alpha Alpha", FetchedAt: now},
	}
	d1 := Duplicates(ts)
	slices.Reverse(ts)
	d2 := Duplicates(ts)
	if len(d1) != 2 || !reflect.DeepEqual(d1, d2) || d1[0].Samples[0] != 1 {
		t.Fatalf("duplicates order: %+v vs %+v", d1, d2)
	}
}

func bannerArts(withBanner int) []Article {
	var arts []Article
	for i := range 10 {
		c := para(i, 0, 30) + para(i, 1, 30)
		if i < withBanner {
			c += `<p><a href="https://ads.example.com/a"><img alt="Banner"></a></p>`
		}
		c += para(i, 2, 30) + para(i, 3, 30)
		arts = append(arts, Article{ID: int64(i), Content: c})
	}
	return arts
}

func TestRepeatedBannerSignature(t *testing.T) {
	fs := Repeated(bg, bannerArts(7))
	if len(fs) != 1 || fs[0].Count != 7 || fs[0].Where != "middle" || fs[0].Of != 10 {
		t.Fatalf("findings = %+v", fs)
	}
	if fs := Repeated(bg, bannerArts(5)); len(fs) != 0 {
		t.Fatalf("five of ten: %+v", fs)
	}
}

func TestRepeatedIgnoresAltlessImages(t *testing.T) {
	// mod.Blocks reports Images [""] for an <img> without alt; the "" is
	// dropped before the signature, so six of ten is no repeated block.
	var arts []Article
	for i := range 10 {
		c := para(i, 0, 30)
		if i < 6 {
			c += `<p><img src="https://example.com/x.png"></p>`
		}
		arts = append(arts, Article{ID: int64(i), Content: c})
	}
	if fs := Repeated(bg, arts); len(fs) != 0 {
		t.Fatalf("alt-less images: %+v", fs)
	}
}

func TestRepeatedIgnoresDistinctParagraphs(t *testing.T) {
	var arts []Article
	for i := range 10 {
		arts = append(arts, Article{ID: int64(i), Content: para(i, 0, 50) + para(i, 1, 50)})
	}
	if fs := Repeated(bg, arts); len(fs) != 0 {
		t.Fatalf("findings = %+v", fs)
	}
}

func TestDuplicates(t *testing.T) {
	now := int64(100 * day)
	fs := Duplicates([]Title{
		{ID: 5, Title: "GPU Unlock Released", FetchedAt: now},
		{ID: 9, Title: "GPU Unlock Released", FetchedAt: now - 3*day},
		{ID: 12, Title: "gpu unlock released!", FetchedAt: now - 40*day},
		{ID: 13, Title: "Other", FetchedAt: now},
		{ID: 14, Title: "", FetchedAt: now},
		{ID: 15, Title: "", FetchedAt: now},
	})
	if len(fs) != 1 || fs[0].Check != "duplicates" || !reflect.DeepEqual(fs[0].Samples, []int64{5, 9}) {
		t.Fatalf("findings = %+v", fs)
	}
}

func TestFallbacks(t *testing.T) {
	notes := make([][]mod.Note, 12)
	for i := range 4 {
		notes[i] = []mod.Note{{Step: "#readability", Kind: mod.NoteExcerpt, Reason: "HTTP 403"}}
	}
	// One item whose note is of another kind: it joins no finding.
	notes[4] = []mod.Note{{Step: "#readability", Kind: mod.NoteTruncated, Reason: "timeout"}}
	notes[5] = []mod.Note{{Step: "#ai", Kind: mod.NoteAIFailed, Reason: "x"}}
	notes[6] = []mod.Note{{Step: "#ai", Kind: mod.NoteAIFailed, Reason: "x"}}
	fs := Fallbacks(noteSamples(notes), len(notes))
	if len(fs) != 1 {
		t.Fatalf("findings = %+v", fs)
	}
	f := fs[0]
	if f.Check != "excerpt" || f.Count != 4 || f.Of != 12 || !reflect.DeepEqual(f.Reasons, map[string]int{"HTTP 403": 4}) {
		t.Fatalf("finding = %+v", f)
	}
}

func TestFallbacksGroupReasons(t *testing.T) {
	notes := make([][]mod.Note, 6)
	for i := range 4 {
		notes[i] = []mod.Note{{Kind: mod.NoteExcerpt, Reason: "HTTP 403"}}
	}
	notes[4] = []mod.Note{{Kind: mod.NoteExcerpt, Reason: "timeout"}}
	// Two notes of one kind on one item count the item once.
	notes[5] = []mod.Note{{Step: "a", Kind: mod.NoteExcerpt, Reason: "timeout"}, {Step: "b", Kind: mod.NoteExcerpt, Reason: "timeout"}}
	fs := Fallbacks(noteSamples(notes), len(notes))
	if len(fs) != 1 || fs[0].Count != 6 || !reflect.DeepEqual(fs[0].Reasons, map[string]int{"HTTP 403": 4, "timeout": 2}) {
		t.Fatalf("findings = %+v", fs)
	}
}

// D176: the finding counts out of every item looked at, not only the
// noted ones handed in ("4 of 12"), and never out of fewer than it was given.
func TestFallbacksCountOutOfEveryItem(t *testing.T) {
	notes := make([][]mod.Note, 4)
	for i := range notes {
		notes[i] = []mod.Note{{Kind: mod.NoteExcerpt, Reason: "HTTP 403"}}
	}
	if fs := Fallbacks(noteSamples(notes), 12); len(fs) != 1 || fs[0].Count != 4 || fs[0].Of != 12 || fs[0].Text != "Fallback excerpt: 4 of 12 recorded items" {
		t.Fatalf("findings = %+v, want 4 of 12", fs)
	}
	if fs := Fallbacks(noteSamples(notes), 0); len(fs) != 1 || fs[0].Of != 4 {
		t.Fatalf("findings = %+v, want of raised to the 4 items given", fs)
	}
}

func TestContentOrder(t *testing.T) {
	var arts []Article
	for i := range 10 {
		arts = append(arts, Article{ID: int64(i), Content: para(i, 0, 20),
			Notes: []mod.Note{{Kind: mod.NoteTruncated, Reason: "r"}}})
	}
	fs := Content(bg, arts)
	if len(fs) != 2 || fs[0].Check != "thin" || fs[1].Check != "truncated" {
		t.Fatalf("findings = %+v", fs)
	}
	if got := ThinText("<p>a <b>b</b></p><p>c</p>"); got != "a b c" {
		t.Errorf("ThinText = %q", got)
	}
}

// repeatedWith is ten articles of which n end in the block credit.
func repeatedWith(n int, credit string) []Article {
	var arts []Article
	for i := range 10 {
		c := para(i, 0, 60)
		if i < n {
			c += "<p>" + credit + "</p>"
		}
		arts = append(arts, Article{ID: int64(i), Title: fmt.Sprintf("Alpha%d Beta%d Gamma%d", i, i, i), Content: c})
	}
	return arts
}

// D173: the corpus run found 1-3-token headings and labels in most
// false repeated findings; every real boilerplate block had 6 tokens or more.
func TestRepeatedTokenFloor(t *testing.T) {
	if fs := Repeated(bg, repeatedWith(10, "Leer más")); len(fs) != 0 {
		t.Fatalf("a 2-token block in 10 of 10: %+v", fs)
	}
	if fs := Repeated(bg, repeatedWith(6, "Follow us on social")); len(fs) != 1 || fs[0].Count != 6 {
		t.Fatalf("a 4-token block in 6 of 10: %+v", fs)
	}
	var arts []Article
	for i := range 10 {
		title := fmt.Sprintf("Gamma%d Delta%d", i, i)
		arts = append(arts, Article{ID: int64(i), Title: title, Content: para(i, 0, 60) + "<p>Figura 1: " + title + "</p>"})
	}
	if fs := Repeated(bg, arts); len(fs) != 0 {
		t.Fatalf("a caption that is the title: %+v", fs)
	}
}

// D173: a lead image linking to the article's own post is no banner.
func TestRepeatedSignatureSkipsOwnHost(t *testing.T) {
	mk := func(host string) []Article {
		var arts []Article
		for i := range 10 {
			c := para(i, 0, 60) + `<p><a href="https://` + host + `/x"><img src="https://img.example.com/a.png"></a></p>`
			arts = append(arts, Article{ID: int64(i), Link: fmt.Sprintf("https://news.example.com/p%d", i), Content: c})
		}
		return arts
	}
	if fs := Repeated(bg, mk("news.example.com")); len(fs) != 0 {
		t.Fatalf("own host: %+v", fs)
	}
	if fs := Repeated(bg, mk("sponsor.example.com")); len(fs) != 1 || fs[0].Count != 10 {
		t.Fatalf("foreign host: %+v", fs)
	}
}

// D173: short titles such as dev.to's "[Boost]" are shared by
// different articles.
func TestDuplicatesNeedThreeTokens(t *testing.T) {
	now := int64(100 * day)
	if fs := Duplicates([]Title{{ID: 1, Title: "[Boost]", FetchedAt: now}, {ID: 2, Title: "[Boost]", FetchedAt: now}}); len(fs) != 0 {
		t.Fatalf("one token: %+v", fs)
	}
	if fs := Duplicates([]Title{{ID: 1, Title: "Rust Async Guide", FetchedAt: now}, {ID: 2, Title: "Rust async guide", FetchedAt: now}}); len(fs) != 1 {
		t.Fatalf("three tokens: %+v", fs)
	}
}

// D173: the floor counts a block's tokens before its link texts go, so
// a label plus a per-article link (a "keep reading" or "previous article"
// block) is judged by its label's length; its similarity still ignores links.
func TestRepeatedFloorCountsLinkTexts(t *testing.T) {
	mk := func(block func(i int) string) []Article {
		var arts []Article
		for i := range 10 {
			arts = append(arts, Article{ID: int64(i), Title: fmt.Sprintf("Own%d Name%d Here%d", i, i, i), Content: para(i, 0, 60) + block(i)})
		}
		return arts
	}
	seguir := mk(func(i int) string {
		return fmt.Sprintf(`<p>Seguir leyendo: <a href="https://news.example.com/s%[1]d">Alfa%[1]d bravo%[1]d charlie%[1]d delta%[1]d eco%[1]d</a></p>`, i)
	})
	if fs := Repeated(bg, seguir); len(fs) != 1 || fs[0].Count != 10 {
		t.Errorf("Seguir leyendo + link: %+v", fs)
	}
	prev := mk(func(i int) string {
		return fmt.Sprintf(`<p>Previous article: <a href="https://news.example.com/p%[1]d">Fox%[1]d golf%[1]d hotel%[1]d</a> Index</p>`, i)
	})
	if fs := Repeated(bg, prev); len(fs) != 1 || fs[0].Count != 10 {
		t.Errorf("Previous article nav: %+v", fs)
	}
	more := mk(func(int) string { return `<p><a href="https://news.example.com/m">Read more</a></p>` })
	if fs := Repeated(bg, more); len(fs) != 0 {
		t.Fatalf("a link-only heading: %+v", fs)
	}
}

var bg = context.Background()

// noteSamples wraps bare notes as samples of no stored article.
func noteSamples(notes [][]mod.Note) []NoteSample {
	out := make([]NoteSample, len(notes))
	for i, n := range notes {
		out[i] = NoteSample{Notes: n}
	}
	return out
}

// Checkup M9: loose text, link-only blocks and generic alts.
func m9Articles(mkContent func(i int, body string) string) []Article {
	stories := []string{"El Gobierno aprueba la nueva ley de vivienda", "La bolsa cae por tercera jornada consecutiva", "Un estudio revela el impacto del calor extremo",
		"Nueva misión espacial rumbo a Marte este año", "El precio de la luz sube un diez por ciento", "Los sindicatos convocan huelga general en marzo",
		"Récord de turistas internacionales en verano", "La inflación se modera por segundo mes", "Descubren un fósil de dinosaurio en Teruel", "El paro baja en todas las comunidades"}
	var arts []Article
	for i := range 10 {
		body := "<p>" + strings.Repeat(fmt.Sprintf("texto%d ", i), 200) + "</p>"
		arts = append(arts, Article{ID: int64(i), Title: stories[i], Link: fmt.Sprintf("https://news.example.com/s%d", i), Content: mkContent(i, body)})
	}
	return arts
}

func TestRepeatedLooseLinkLine(t *testing.T) {
	// The link text varies by non-numeric words (all-digit tokens are dropped
	// anyway), so only removing it makes the lines alike.
	line := func(i int) string {
		return fmt.Sprintf(`Seguir leyendo: <a href="https://news.example.com/s%d">Zx%dq Wy%dq Vu%dq Tt%dq</a>`, i+1, i, i, i, i)
	}
	for name, mk := range map[string]func(i int, body string) string{
		"body level": func(i int, body string) string { return body + line(i) },
		"after a block with a link": func(i int, body string) string {
			return body + fmt.Sprintf(`<p>nota <a href="https://news.example.com/o%d">otro%dq</a></p>`, i, i) + line(i)
		},
	} {
		t.Run(name, func(t *testing.T) {
			if fs := Repeated(bg, m9Articles(mk)); len(fs) != 1 || fs[0].Count != 10 {
				t.Fatalf("findings = %+v", fs)
			}
		})
	}
}

func TestRepeatedShareBarOfTextLinks(t *testing.T) {
	arts := m9Articles(func(i int, body string) string {
		return body + fmt.Sprintf(`<p><a href="https://twitter.com/intent/tweet?u=%d">Twitter</a> <a href="https://www.facebook.com/sharer?u=%d">Facebook</a> <a href="https://www.linkedin.com/share?u=%d">LinkedIn</a> <a href="https://wa.me/?text=%d">WhatsApp</a></p>`, i, i, i, i)
	})
	if fs := Repeated(bg, arts); len(fs) != 1 || fs[0].Count != 10 {
		t.Fatalf("findings = %+v", fs)
	}
}

func TestRepeatedGenericLeadAlt(t *testing.T) {
	arts := m9Articles(func(i int, body string) string {
		return `<p><img src="https://news.example.com/img` + fmt.Sprint(i) + `.jpg" alt="Imagen destacada"></p>` + body
	})
	if fs := Repeated(bg, arts); len(fs) != 0 {
		t.Fatalf("findings = %+v", fs)
	}
}

func TestRepeatedStopsWhenCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(bg)
	cancel()
	if fs := Repeated(ctx, bannerArts(7)); fs != nil {
		t.Fatalf("findings = %+v", fs)
	}
}

// Checkup M10: the time a long feed's preview takes.
func TestRepeatedTime(t *testing.T) {
	if raceEnabled {
		t.Skip("timing bounds skip under -race")
	}
	for _, c := range []struct{ n, paras int }{{10, 1000}, {100, 60}} {
		arts := make([]Article, c.n)
		for i := range arts {
			var b strings.Builder
			for p := range c.paras {
				b.WriteString(para(i, p, 12))
			}
			arts[i] = Article{ID: int64(i), Title: fmt.Sprint("t", i), Content: b.String()}
		}
		start := time.Now()
		Repeated(bg, arts)
		if d := time.Since(start); d > time.Second {
			t.Errorf("%d x %d paragraphs took %v", c.n, c.paras, d)
		}
	}
}
