package doctor

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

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
	fs := Repeated(arts)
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
	fs := Repeated(arts)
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
	if fs := Repeated(arts); len(fs) != 0 {
		t.Fatalf("findings = %+v", fs)
	}
	// 6 articles reach the threshold; Count is 6, not 12.
	for i := 4; i < 6; i++ {
		arts[i].Content += `<p>Follow us on social networks today</p><p>Follow us on social networks today</p>`
	}
	fs := Repeated(arts)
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
	fs := Repeated(arts)
	if len(fs) != 1 || fs[0].Count != 10 {
		t.Fatalf("near duplicates: %+v", fs)
	}
	// Half the tokens differ: Jaccard well under 0.6, so no cluster forms.
	arts = arts[:0]
	for i := range 10 {
		c := para(i, 0, 40) + fmt.Sprintf(`<p>subscribe to our weekly newsletter x%[1]da x%[1]db x%[1]dc x%[1]dd x%[1]de x%[1]df</p>`, i)
		arts = append(arts, Article{ID: int64(i), Content: c})
	}
	if fs := Repeated(arts); len(fs) != 0 {
		t.Fatalf("dissimilar: %+v", fs)
	}
}

func TestRepeatedBelowMinSample(t *testing.T) {
	a := Article{ID: 1, Content: `<p>same block of words here</p>`}
	if fs := Repeated([]Article{a, a}); fs != nil {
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
	a, b := Repeated(mk(false)), Repeated(mk(true))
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
	fs := Repeated(bannerArts(7))
	if len(fs) != 1 || fs[0].Count != 7 || fs[0].Where != "middle" || fs[0].Of != 10 {
		t.Fatalf("findings = %+v", fs)
	}
	if fs := Repeated(bannerArts(5)); len(fs) != 0 {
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
	if fs := Repeated(arts); len(fs) != 0 {
		t.Fatalf("alt-less images: %+v", fs)
	}
}

func TestRepeatedIgnoresDistinctParagraphs(t *testing.T) {
	var arts []Article
	for i := range 10 {
		arts = append(arts, Article{ID: int64(i), Content: para(i, 0, 50) + para(i, 1, 50)})
	}
	if fs := Repeated(arts); len(fs) != 0 {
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
	fs := Fallbacks(notes)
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
	fs := Fallbacks(notes)
	if len(fs) != 1 || fs[0].Count != 6 || !reflect.DeepEqual(fs[0].Reasons, map[string]int{"HTTP 403": 4, "timeout": 2}) {
		t.Fatalf("findings = %+v", fs)
	}
}

func TestContentOrder(t *testing.T) {
	var arts []Article
	for i := range 10 {
		arts = append(arts, Article{ID: int64(i), Content: para(i, 0, 20),
			Notes: []mod.Note{{Kind: mod.NoteTruncated, Reason: "r"}}})
	}
	fs := Content(arts)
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
	if fs := Repeated(repeatedWith(10, "Leer más")); len(fs) != 0 {
		t.Fatalf("a 2-token block in 10 of 10: %+v", fs)
	}
	if fs := Repeated(repeatedWith(6, "Follow us on social")); len(fs) != 1 || fs[0].Count != 6 {
		t.Fatalf("a 4-token block in 6 of 10: %+v", fs)
	}
	var arts []Article
	for i := range 10 {
		title := fmt.Sprintf("Gamma%d Delta%d", i, i)
		arts = append(arts, Article{ID: int64(i), Title: title, Content: para(i, 0, 60) + "<p>Figura 1: " + title + "</p>"})
	}
	if fs := Repeated(arts); len(fs) != 0 {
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
	if fs := Repeated(mk("news.example.com")); len(fs) != 0 {
		t.Fatalf("own host: %+v", fs)
	}
	if fs := Repeated(mk("sponsor.example.com")); len(fs) != 1 || fs[0].Count != 10 {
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
	if fs := Repeated(seguir); len(fs) != 1 || fs[0].Count != 10 {
		t.Errorf("Seguir leyendo + link: %+v", fs)
	}
	prev := mk(func(i int) string {
		return fmt.Sprintf(`<p>Previous article: <a href="https://news.example.com/p%[1]d">Fox%[1]d golf%[1]d hotel%[1]d</a> Index</p>`, i)
	})
	if fs := Repeated(prev); len(fs) != 1 || fs[0].Count != 10 {
		t.Errorf("Previous article nav: %+v", fs)
	}
	more := mk(func(int) string { return `<p><a href="https://news.example.com/m">Read more</a></p>` })
	if fs := Repeated(more); len(fs) != 0 {
		t.Fatalf("a link-only heading: %+v", fs)
	}
}
