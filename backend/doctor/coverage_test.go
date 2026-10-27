package doctor

import (
	"fmt"
	"strings"
	"testing"

	"golang.org/x/text/encoding/unicode"

	"drr/mod"
)

// Tests for D176: the coverage report.

// covLink is the item link the pages are scored under.
const covLink = "https://example.com/2026/10/story"

// sentence is a distinct sentence of seven words.
func sentence(p, s int) string {
	return fmt.Sprintf("Paragraph%d sentence%d talks about the subject today.", p, s)
}

// paras renders the paragraphs from..to (1-based, inclusive) of a ten-paragraph story.
func paras(from, to int) string {
	var b strings.Builder
	for p := from; p <= to; p++ {
		fmt.Fprintf(&b, "<p>%s %s</p>", sentence(p, 1), sentence(p, 2))
	}
	return b.String()
}

func pageOf(inner string) []byte {
	return []byte("<html><body><nav>Home about contact us now please</nav><article>" + inner +
		"</article><footer>Copyright notice for the whole site</footer></body></html>")
}

func TestCoverageFull(t *testing.T) {
	c, ok := CoverageOf(pageOf(paras(1, 10)), "", covLink, paras(1, 10))
	if !ok {
		t.Fatal("no overlap")
	}
	if c.Share != 1 || len(c.Missing) != 0 || len(c.NotOnPage) != 0 {
		t.Fatalf("got %+v", c)
	}
	if c.SpanWords != 10*14 {
		t.Fatalf("span words %d", c.SpanWords)
	}
}

// A prefix teaser: the span is readability's story, the whole article
// (D176), so the eight paragraphs it left out are Missing.
func TestCoverageTeaser(t *testing.T) {
	c, ok := CoverageOf(pageOf(paras(1, 10)), "", covLink, paras(1, 2))
	if !ok {
		t.Fatal("no overlap")
	}
	if c.Share < 0.19 || c.Share > 0.21 || len(c.Missing) != 8 {
		t.Fatalf("got %+v", c)
	}
}

// Stored text holding the first and the last paragraph: the eight between
// are Missing, in page order.
func TestCoverageTeaserFirstAndLast(t *testing.T) {
	stored := paras(1, 1) + paras(10, 10)
	c, ok := CoverageOf(pageOf(paras(1, 10)), "", covLink, stored)
	if !ok {
		t.Fatal("no overlap")
	}
	if c.Share < 0.19 || c.Share > 0.21 || len(c.Missing) != 8 {
		t.Fatalf("got %+v", c)
	}
	if !strings.HasPrefix(c.Missing[0], "Paragraph2 ") || !strings.HasPrefix(c.Missing[7], "Paragraph9 ") {
		t.Fatalf("order: %v", c.Missing)
	}
}

func TestCoverageGarbage(t *testing.T) {
	credit := "The post X first appeared on Example."
	c, ok := CoverageOf(pageOf(paras(1, 10)), "", covLink, paras(1, 10)+"<p>"+credit+"</p>")
	if !ok || c.Share != 1 {
		t.Fatalf("got %+v %v", c, ok)
	}
	if len(c.NotOnPage) != 1 || c.NotOnPage[0] != credit {
		t.Fatalf("not on page: %v", c.NotOnPage)
	}
}

func TestCoverageNoOverlap(t *testing.T) {
	if _, ok := CoverageOf(pageOf(paras(1, 10)), "", covLink, "<p>Something else entirely different goes here.</p>"); ok {
		t.Fatal("want false")
	}
}

func TestCoverageRefusedPage(t *testing.T) {
	page := "<html><body>" + strings.Repeat("<b>", 5000) + paras(1, 3) + "</body></html>"
	if _, ok := CoverageOf([]byte(page), "", covLink, paras(1, 3)); ok {
		t.Fatal("an amplifying page must give false")
	}
}

// The header's charset is a reading PageAmplifies never makes (D110,
// D176): 40 distinct <b id> in UTF-16LE without a byte order mark pass
// a scan of the bytes, yet decode to markup that amplifies, so CoverageOf gives
// false; the same page without them is scored.
func TestCoverageRefusesAPageThatAmplifiesOnceDecoded(t *testing.T) {
	const ctype = "text/html; charset=utf-16le"
	enc := func(markup string) []byte {
		b, err := unicode.UTF16(unicode.LittleEndian, unicode.IgnoreBOM).NewEncoder().Bytes([]byte(markup))
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	var bold strings.Builder
	for i := range 40 {
		fmt.Fprintf(&bold, `<b id="%d">`, i)
	}
	markup := "<html><body><article>" + paras(1, 3) + "</article>" + bold.String() + "</body></html>"
	if !mod.Amplifies(markup) || mod.PageAmplifies(enc(markup)) {
		t.Fatal("probe: want the markup to amplify and its UTF-16LE bytes to pass PageAmplifies")
	}
	if c, ok := CoverageOf(enc(markup), ctype, covLink, paras(1, 3)); ok {
		t.Fatalf("CoverageOf = %+v, true; want false for a page that amplifies once decoded", c)
	}
	if c, ok := CoverageOf(enc("<html><body><article>"+paras(1, 3)+"</article></body></html>"), ctype, covLink, paras(1, 3)); !ok || c.Share != 1 {
		t.Fatalf("ordinary UTF-16LE page: %+v %v", c, ok)
	}
}

func TestCoverageShortSentencesOnly(t *testing.T) {
	stored := "<p>Too short. Still short. Very brief!</p>"
	if _, ok := CoverageOf([]byte("<html><body>"+stored+"</body></html>"), "", covLink, stored); ok {
		t.Fatal("want false")
	}
}

// The navigation before the story and the related links after it are outside
// the span; a share line inside the story is Missing (D176).
func TestCoverageSpanExcludesNavigation(t *testing.T) {
	nav := `<nav><a href="/">Home</a> <a href="/world">World news</a> <a href="/sport">Sport results</a> <a href="/about">About us</a></nav>`
	related := "<aside><p>Related links after the story ends right here.</p></aside>"
	page := []byte("<html><body>" + nav + "<div>" + paras(1, 6) + "</div>" + related + "</body></html>")
	c, ok := CoverageOf(page, "", covLink, paras(1, 6))
	if !ok || c.Share != 1 || len(c.Missing) != 0 {
		t.Fatalf("got %+v", c)
	}
	page = []byte("<html><body>" + nav + "<div>" + paras(1, 3) + "<p>Share this on every network you have.</p>" +
		paras(4, 6) + "</div>" + related + "</body></html>")
	c, ok = CoverageOf(page, "", covLink, paras(1, 6))
	if !ok || len(c.Missing) != 1 || !strings.HasPrefix(c.Missing[0], "Share this") {
		t.Fatalf("got %+v", c)
	}
}

func TestCoverageCutsLongBlocks(t *testing.T) {
	long := "<p>" + strings.Repeat("Another long sentence of filler words goes on and on. ", 20) + "</p>"
	page := []byte("<html><body>" + paras(1, 1) + long + paras(2, 2) + "</body></html>")
	c, _ := CoverageOf(page, "", covLink, paras(1, 2))
	if len(c.Missing) != 1 || len([]rune(c.Missing[0])) != 200 {
		t.Fatalf("got %d", len(c.Missing))
	}
}

func containerPage() []byte {
	long := "Related story with a long sentence about something else entirely."
	return []byte("<html><body><header><p>Standfirst sentence that summarises the whole story today.</p></header>" +
		`<div class="content">` + paras(1, 10) + "</div>" +
		"<footer><p>" + long + "</p></footer>" +
		`<div class="related"><p>` + long + " Another unrelated headline goes right here.</p></div></body></html>")
}

// The span is the content div readability extracts: a held standfirst in the
// header outside it counts for neither side, and the footer and related
// posts after it are never Missing (D176).
func TestCoverageSpanStopsAtContainer(t *testing.T) {
	standfirst := "<p>Standfirst sentence that summarises the whole story today.</p>"
	c, ok := CoverageOf(containerPage(), "", covLink, standfirst+paras(1, 10))
	if !ok || c.Share != 1 || len(c.Missing) != 0 || c.SpanWords != 10*14 {
		t.Fatalf("got %+v", c)
	}
	c, ok = CoverageOf(containerPage(), "", covLink, paras(1, 2))
	if !ok || c.Share < 0.19 || c.Share > 0.21 || len(c.Missing) != 8 {
		t.Fatalf("got %+v", c)
	}
	for _, m := range c.Missing {
		if strings.Contains(m, "Related") || strings.Contains(m, "Another") {
			t.Fatalf("outside text in Missing: %q", m)
		}
	}
}

func TestCoverageTeaserCutMidSentence(t *testing.T) {
	stored := paras(1, 1) + "<p>Paragraph2 sentence1 talks about</p>"
	c, ok := CoverageOf(pageOf(paras(1, 10)), "", covLink, stored)
	if !ok || len(c.Missing) != 9 || c.Share < 0.09 || c.Share > 0.11 {
		t.Fatalf("got %+v", c)
	}
}

// line is line n of a story told in <br>-separated lines.
func line(n int) string {
	return fmt.Sprintf("Line%d of the story talks about the subject today.", n)
}

// lines joins the lines from..to (inclusive) with sep.
func lines(from, to int, sep string) string {
	var ls []string
	for n := from; n <= to; n++ {
		ls = append(ls, line(n))
	}
	return strings.Join(ls, sep)
}

const relatedDiv = `<div class="related"><p>Related posts with a long sentence about other things.</p></div>`

// A story of loose <br>-separated lines: the twelve lines are one loose block
// of mod.Blocks, which the teaser's two lines hold, so nothing is Missing; the
// ten lines it left out are unheld words of that held block, so the teaser
// holds a sixth of the story's words. The related posts after the story are
// outside the span (its 108 words are the twelve lines').
func TestCoverageLooseTextContainer(t *testing.T) {
	page := []byte(`<html><body><div class="content">` + lines(1, 12, "<br>") + `</div>` + relatedDiv + `</body></html>`)
	c, ok := CoverageOf(page, "", covLink, "<p>"+lines(1, 2, " ")+"</p>")
	if !ok || len(c.Missing) != 0 || c.SpanWords != 12*9 || c.Share < 0.16 || c.Share > 0.17 {
		t.Fatalf("got %+v %v", c, ok)
	}
}

// latin1Story is latin1Page's body, as a stored article holds it (UTF-8).
const latin1Story = "<p>El niño pequeño comió después una manzana roja.</p><p>La señora también compró café fresco ayer mismo.</p>"

// latin1Page is an ISO-8859-1 page whose sentences hold n-tilde and e-acute.
func latin1Page(meta string) []byte {
	out := []byte("<html><head>" + meta + "</head><body>")
	for _, r := range latin1Story {
		out = append(out, byte(r)) // every rune here is below U+0100
	}
	return append(out, "</body></html>"...)
}

func TestCoverageCharsetFromContentType(t *testing.T) {
	stored := latin1Story
	c, ok := CoverageOf(latin1Page(""), "text/html; charset=ISO-8859-1", covLink, stored)
	if !ok || c.Share != 1 {
		t.Fatalf("got %+v %v", c, ok)
	}
}

// Loose lines followed by block children in the same container: the
// paragraphs after the loose run are the story too.
func TestCoverageLooseTextWithBlockChildren(t *testing.T) {
	page := []byte(`<html><body><div class="content">` + lines(1, 2, "<br>") + "<p>" + lines(3, 12, "</p><p>") +
		`</p></div>` + relatedDiv + `</body></html>`)
	c, ok := CoverageOf(page, "", covLink, "<p>"+lines(1, 2, " ")+"</p>")
	if !ok || len(c.Missing) != 10 || c.Share > 0.2 {
		t.Fatalf("got %+v %v", c, ok)
	}
	for _, m := range c.Missing {
		if strings.Contains(m, "Related") {
			t.Fatalf("related text in Missing: %q", m)
		}
	}
}

func TestCoverageCharsetFromMeta(t *testing.T) {
	stored := latin1Story
	c, ok := CoverageOf(latin1Page(`<meta charset="iso-8859-1">`), "text/html", covLink, stored)
	if !ok || c.Share != 1 {
		t.Fatalf("got %+v %v", c, ok)
	}
}

// storyPara is paragraph n of a probe story, about words words long, every
// sentence distinct (replay I3's probe shapes).
func storyPara(n, words int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Paragraph %d opens the point it makes.", n)
	for i := range words / 8 {
		fmt.Fprintf(&b, " Sentence %d of paragraph %d adds detail here.", i, n)
	}
	return b.String()
}

// coverageShape is a page, an article stored from it and the share it should
// score.
type coverageShape struct {
	name, page, stored string
	min, max           float64
}

// coverageShapes are replay I3's probe shapes, the pages the container
// heuristic scored far off both ways; stored is the first 2 of 10 paragraphs
// unless the case says otherwise. FuzzCoverageOf seeds from them too.
func coverageShapes() []coverageShape {
	var ps []string
	for i := 1; i <= 10; i++ {
		ps = append(ps, storyPara(i, 60))
	}
	wrap := func(open, close string, ps []string) string {
		var b strings.Builder
		for _, p := range ps {
			b.WriteString(open + p + close)
		}
		return b.String()
	}
	teaser := wrap("<p>", "</p>", ps[:2])
	full := wrap("<p>", "</p>", ps)
	keyPoints := `<ul><li>The first key point of the story is stated here.</li><li>The second key point of the story is stated here.</li></ul>`
	comments := `<h3>Related stories you may like</h3><ul>` +
		strings.Repeat(`<li><a href="/other">Another related story with a long enough title to count</a></li>`, 5) +
		`</ul><h3>12 comments on this story</h3>` +
		strings.Repeat(`<div class="comment"><p>`+storyPara(99, 80)+`</p></div>`, 12)
	ad := `<div class="ad">Advertisement</div>`

	return []coverageShape{
		{"paragraphs direct in one container",
			`<html><body><nav><a href="/">Home</a></nav><article><div class="body">` + full + `</div></article></body></html>`,
			teaser, 0, 0.25},
		{"each paragraph in its own div",
			`<html><body><article><div class="body">` + wrap(`<div class="para"><p>`, `</p></div>`, ps) + `</div></article></body></html>`,
			teaser, 0, 0.25},
		{"body split into chunks between ad slots",
			`<html><body><article><div class="chunk">` + wrap("<p>", "</p>", ps[:3]) + `</div>` + ad +
				`<div class="chunk">` + wrap("<p>", "</p>", ps[3:6]) + `</div>` + ad +
				`<div class="chunk">` + wrap("<p>", "</p>", ps[6:]) + `</div></article></body></html>`,
			teaser, 0, 0.25},
		{"intro and key points, the story continuing after",
			`<html><body><article><div class="body"><p>` + ps[0] + `</p>` + keyPoints + wrap("<p>", "</p>", ps[1:]) + `</div></article></body></html>`,
			`<p>` + ps[0] + `</p>` + keyPoints, 0, 0.25},
		{"whole story, the container also holding related links and comments",
			`<html><body><main><h1>Title of the story here</h1>` + full + comments + `</main></body></html>`,
			full, 0.9, 1},
		// Readability extracts nothing (the story is hidden until a script
		// shows it): the plain rule's span is the two held paragraphs.
		{"a page readability cannot extract",
			`<html><body><article><div style="display:none">` + full + `</div></article></body></html>`,
			teaser, 1, 1},
	}
}

// The story is readability's extraction of the page (D176, replay
// I3), whatever its layout.
func TestCoverageShapes(t *testing.T) {
	for _, c := range coverageShapes() {
		cov, ok := CoverageOf([]byte(c.page), "text/html; charset=utf-8", covLink, c.stored)
		if !ok || cov.Share < c.min || cov.Share > c.max {
			t.Errorf("%s: ok=%v share=%.2f span=%d missing=%d, want a share in [%.2f, %.2f]",
				c.name, ok, cov.Share, cov.SpanWords, len(cov.Missing), c.min, c.max)
		}
	}
}

// A page readability extracts nothing from (its story hidden until a script
// shows it) is scored by the spec's plain rule (D176): the span runs
// from the first to the last held block, so a prefix teaser holds all of it.
func TestCoverageUnextractablePageTakesThePlainSpan(t *testing.T) {
	page := []byte(`<html><body><div style="display:none">` + paras(1, 10) + `</div></body></html>`)
	c, ok := CoverageOf(page, "", covLink, paras(1, 2))
	if !ok || c.Share != 1 || len(c.Missing) != 0 || c.SpanWords != 2*14 {
		t.Fatalf("teaser: %+v %v, want the plain span of the two held paragraphs", c, ok)
	}
	c, ok = CoverageOf(page, "", covLink, paras(1, 1)+paras(10, 10))
	if !ok || c.Share < 0.19 || c.Share > 0.21 || len(c.Missing) != 8 {
		t.Fatalf("first and last: %+v %v, want the eight paragraphs between them missing", c, ok)
	}
}

// When nothing readability extracts is held (the stored text is a sidebar
// block the extraction leaves out), the plain rule scores the held blocks
// (D176) rather than a story the article has none of.
func TestCoverageNothingExtractedHeldTakesThePlainSpan(t *testing.T) {
	var story, side strings.Builder
	for i := 1; i <= 10; i++ {
		fmt.Fprintf(&story, "<p>%s</p>", storyPara(i, 60))
	}
	for i := 1; i <= 3; i++ {
		fmt.Fprintf(&side, "<p>%s</p>", storyPara(50+i, 16))
	}
	page := []byte(`<html><body><article>` + story.String() + `</article><aside class="sidebar">` + side.String() + `</aside></body></html>`)
	c, ok := CoverageOf(page, "", covLink, side.String())
	if !ok || c.Share != 1 || len(c.Missing) != 0 {
		t.Fatalf("got %+v %v, want the sidebar's own span, whole", c, ok)
	}
}

// m3Story is a story whose every sentence has a non-ASCII letter, so a page
// of it read in the wrong charset holds none of them (replay M3).
const m3Story = `<p>El Banco de España publicó el miércoles un informe sobre la evolución de los depósitos en otoño.</p>` +
	`<p>Según el documento, la rentabilidad media subió por tercer mes consecutivo en casi todas las entidades.</p>`

// m3Page is m3Story as a UTF-8 page with meta in its head.
func m3Page(meta string) []byte {
	return []byte(`<html><head>` + meta + `<title>Depósitos</title></head><body><article>` + m3Story + `</article></body></html>`)
}

// A UTF-8 page that says so in a meta tag, served under a Latin-1 header (a
// common server default): the header gives way (D176, replay M3), as
// #readability's own reading ignores it. A UTF-8 page whose meta says nothing
// or names another charset, and a page whose bytes are not UTF-8, keep the
// header's reading (mod.ParsePage's rule, TestParsePageHeaderCharsetGivesWayToAUTF8Meta).
func TestCoverageMetaUTF8UnderLatin1Header(t *testing.T) {
	for _, meta := range []string{`<meta charset="utf-8">`, `<meta http-equiv="Content-Type" content="text/html; charset=UTF-8">`} {
		for _, ct := range []string{"text/html; charset=ISO-8859-1", "text/html; charset=windows-1252"} {
			if c, ok := CoverageOf(m3Page(meta), ct, covLink, m3Story); !ok || c.Share != 1 {
				t.Errorf("%s under %q: %+v %v, want the whole page held", meta, ct, c, ok)
			}
		}
	}
	for _, meta := range []string{"", `<meta charset="windows-1252">`} {
		if c, ok := CoverageOf(m3Page(meta), "text/html; charset=ISO-8859-1", covLink, m3Story); ok {
			t.Errorf("UTF-8 bytes, meta %q, under ISO-8859-1: %+v, want the header's reading (no sentence held)", meta, c)
		}
	}
	if c, ok := CoverageOf(latin1Page(`<meta charset="utf-8">`), "text/html; charset=ISO-8859-1", covLink, latin1Story); !ok || c.Share != 1 {
		t.Errorf("Latin-1 bytes under a meta that says utf-8: %+v %v, want the header's reading", c, ok)
	}
}
