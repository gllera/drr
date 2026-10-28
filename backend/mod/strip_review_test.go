package mod

import (
	"fmt"
	"math"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// Review fixes of #strip: linear time, whole-text matching, what it removes
// and what it keeps (D174).

func TestStripLinearTime(t *testing.T) {
	if raceEnabled {
		t.Skip("timing bound")
	}
	var a strings.Builder
	a.WriteString("<div>")
	for range 40000 {
		a.WriteString("x<p></p>")
	}
	a.WriteString("<p>y</p></div>")
	var b strings.Builder
	for range 20000 {
		b.WriteString("seven words in a long enough line of text <i class=x>ad</i>")
	}
	var held strings.Builder // the brief's input: 33 % removal, held on the fast path
	for range 20000 {
		held.WriteString("seven words <i class=x>ad</i>")
	}
	for _, c := range []struct{ tok, in string }{
		{`#strip block=/y/`, a.String()},
		{`#strip select="i.x"`, b.String()},
		{`#strip select="i.x"`, held.String()},
	} {
		start := time.Now()
		stripItem(t, c.tok, c.in)
		if d := time.Since(start); d > time.Second {
			t.Errorf("%s took %v", c.tok, d)
		}
	}

	// D174 (final review I1): the prune and the edge <hr> trim after a
	// removal are linear too. A shape's time at 8n is under 20x its time at
	// n, n grown until n takes 20 ms: a quadratic step takes about 64x. A
	// linear one measures 8-10x, more on a busy machine (the gate runs its
	// lanes at once), so a pair over the bound is measured again, up to three
	// times: a quadratic step fails every one.
	ad := `<img class="ad" src="https://example.com/ad.gif">`
	for _, c := range []struct {
		name  string
		build func(n int) string
	}{
		// n <hr>s on each side of the story, inside its wrapper, after a
		// zero-word match.
		{"edge hr", func(n int) string {
			hrs := strings.Repeat("<hr>\n", n)
			return "<div>" + hrs + "<p>" + words(100) + "</p>" + hrs + "</div>" + ad
		}},
		// n wrappers a removal empties, beside the story in one parent.
		{"prune", func(n int) string {
			return "<div>" + strings.Repeat("<span>"+ad+"</span>", n) + "<p>" + words(100) + "</p></div>"
		}},
	} {
		n := 1000
		for stripTime(t, c.build(n)) < 20*time.Millisecond {
			n *= 2
		}
		small, large := c.build(n), c.build(8*n)
		var base, d time.Duration
		for range 3 {
			base, d = stripTime(t, small), stripTime(t, large)
			t.Logf("%s: %v at n=%d, %v at 8n (%.1fx)", c.name, base, n, d, float64(d)/float64(base))
			if d <= 20*base {
				break
			}
		}
		if d > 20*base {
			t.Errorf("%s: %v at n=%d, %v at 8n: not linear", c.name, base, n, d)
		}
	}
}

// stripTime is the best of three runs of #strip select="img.ad" over in.
func stripTime(t *testing.T, in string) time.Duration {
	t.Helper()
	best := time.Duration(math.MaxInt64)
	for range 3 {
		runtime.GC() // a collection the last run left due is no time of this one
		start := time.Now()
		stripItem(t, `#strip select="img.ad"`, in)
		best = min(best, time.Since(start))
	}
	return best
}

// D174 (final review I1): the linear edge trim removes what the
// earlier one did: an <hr> first or last, through blank text and comments,
// down single wrappers, a trim at one end that leaves a wrapper the only
// content letting the other end's go too; never past text, a second content
// element, or out of a list item.
func TestStripEdgeHrShapes(t *testing.T) {
	story := "<p>" + words(100) + "</p>"
	ad := `<img class="ad" src="https://example.com/ad.gif">`
	for _, c := range []struct{ in, want string }{
		{story + "<hr>\n<hr> <!-- c --> <hr>\n" + ad, story + "\n <!-- c --> \n"},
		{"<hr>\n<hr>" + story + ad, "\n" + story},
		{"<div><div><hr>" + story + "</div><hr></div>" + ad, "<div><div>" + story + "</div></div>"},
		{"<div>\n<hr>\n" + story + "\n<hr>\n</div>" + ad, "<div>\n\n" + story + "\n\n</div>"},
		{"<div><hr><span></span></div>" + story + ad, "<div><hr/><span></span></div>" + story},
		{"<div>" + story + "<hr><span></span></div>" + ad, "<div>" + story + "<hr/><span></span></div>"},
		{"<ul><li><hr></li></ul>" + story + ad, "<ul><li><hr/></li></ul>" + story},
		{"<div>text<hr></div>" + ad + story, "<div>text<hr/></div>" + story},
		{"<div><hr>text</div>" + ad + story, "<div><hr/>text</div>" + story},
		{"<div><div><hr>" + story + "<hr></div><hr>tail</div>" + ad, "<div><div><hr/>" + story + "<hr/></div><hr/>tail</div>"},
		{"<div><div><div><hr></div>" + story + "</div></div>" + ad, "<div><div><div><hr/></div>" + story + "</div></div>"},
		{"<div><script>x</script><hr>" + story + "</div>" + ad, "<div><script>x</script><hr/>" + story + "</div>"},
	} {
		if _, got := stripItem(t, `#strip select="img.ad"`, c.in); got != c.want {
			t.Errorf("%q:\n got %q\nwant %q", c.in, got, c.want)
		}
	}
}

func TestStripBlockRegexIsWholeText(t *testing.T) {
	story := "<p>" + words(100) + "</p>"
	_, got := stripItem(t, `#strip block="/Follow us|Follow us on X/"`, story+"<p>Follow us on X</p>")
	if got != story {
		t.Errorf("alternation: got %q", got)
	}
	_, got = stripItem(t, `#strip block="/^The post .* first appeared on .*?/"`, story+"<p>The post A first appeared on B</p>")
	if got != story {
		t.Errorf("lazy: got %q", got)
	}
	keep := "<p>Please Follow us on X for more news today.</p>"
	_, got = stripItem(t, `#strip block="/Follow us|Follow us on X/"`, story+keep)
	if got != story+keep {
		t.Errorf("a sentence holding the phrase went: %q", got)
	}
}

func TestStripHoldsAnEmptyingRemoval(t *testing.T) {
	in := `<p><img src="https://example.com/a.png"></p><img src="https://example.com/b.png">`
	_, want := stripItem(t, `#strip select=span.none`, in)
	item, got := stripTaped(t, `#strip select="img"`, in)
	if got != want || len(item.Notes) != 1 || item.Notes[0].Kind != NoteStripHeld || item.Stripped != nil {
		t.Fatalf("got %q notes %+v", got, item.Notes)
	}
}

func TestStripKeepsTableCells(t *testing.T) {
	story := "<p>" + words(100) + "</p>"
	in := story + `<table><tr><td><p>Source: X</p></td><td>Value</td></tr></table>`
	_, got := stripItem(t, `#strip block="/^Source: .*/"`, in)
	if strings.Count(got, "<td>") != 2 || !strings.Contains(got, "<td></td><td>Value</td>") || strings.Contains(got, "Source") {
		t.Fatalf("got %q", got)
	}
}

func TestStripTrimsEdgeHrInsideWrappers(t *testing.T) {
	story := "<p>" + words(100) + "</p>"
	in := `<div id="readability-page-1"><article>` + story + `<hr/><p>Credit line</p></article></div>`
	_, got := stripItem(t, `#strip block="/^Credit line$/"`, in)
	if strings.Contains(got, "<hr") || !strings.Contains(got, story) {
		t.Errorf("wrapped: got %q", got)
	}
	in = story + `<hr/>closing words here<p class="c">credit</p>`
	_, got = stripItem(t, `#strip select=p.c`, in)
	if !strings.Contains(got, "<hr/>closing words here") {
		t.Errorf("hr before loose text: got %q", got)
	}
	in = `<hr/>` + story + `<p class="c">credit</p>`
	_, got = stripItem(t, `#strip select=p.c`, in)
	if got != story {
		t.Errorf("leading hr: got %q", got)
	}
}

func TestStripRemovesALooseRun(t *testing.T) {
	a, b := "<p>"+words(100)+"</p>", "<p>"+words(100)+"</p>"
	in := a + b + "Leer <b>más</b> noticias de X cada mañana."
	item, got := stripItem(t, `#strip block="/^Leer más.*/"`, in)
	if got != a+b || len(item.Notes) != 0 {
		t.Fatalf("got %q notes %+v", got, item.Notes)
	}
	// The same guard: a loose run that is most of the article is held.
	in = "<p>" + words(10) + "</p>Leer más " + words(60)
	item, got = stripItem(t, `#strip block="/^Leer más.*/"`, in)
	if len(item.Notes) != 1 || item.Notes[0].Kind != NoteStripHeld || !strings.Contains(got, "Leer") {
		t.Fatalf("held: got %q notes %+v", got, item.Notes)
	}
}

func TestStripRecordsRemovedHTML(t *testing.T) {
	story := "<p>" + words(300) + "</p>"
	// A kept removal carries no attribute a check does not read (final
	// review I2): the class goes.
	footer := `<footer class="f">` + words(10) + `</footer>`
	item, _ := stripTaped(t, `#strip select=footer.f`, story+footer)
	if !reflect.DeepEqual(item.Stripped, []string{"<footer>" + words(10) + "</footer>"}) {
		t.Errorf("one removal: %q", item.Stripped)
	}
	if item, _ = stripItem(t, `#strip select=footer.f`, story+footer); item.Stripped != nil {
		t.Errorf("a fetch, with no tape: %q", item.Stripped)
	}

	item, _ = stripTaped(t, `#strip select=div.b`, "<p>"+words(15)+`</p><div class="b">`+words(45)+"</div>")
	if item.Stripped != nil {
		t.Errorf("held: %q", item.Stripped)
	}

	item, _ = stripTaped(t, `#strip select=img.ad`, story+`<img class="ad" src="https://example.com/ad.gif">`)
	if item.Stripped != nil {
		t.Errorf("zero words: %q", item.Stripped)
	}

	in := story
	for i := range 10 {
		in += `<p class="x">n` + string(rune('0'+i)) + `</p>`
	}
	item, _ = stripTaped(t, `#strip select=p.x`, in)
	if len(item.Stripped) != StripKeepMax || item.Stripped[0] != `<p>n0</p>` || item.Stripped[7] != `<p>n7</p>` { // a tie: the first 8
		t.Errorf("10 removals: %q", item.Stripped)
	}

	// select= and block= together: Stripped follows the document, not the lists.
	first, second := `<p>Follow us now</p>`, "<footer>"+words(5)+"</footer>"
	item, _ = stripTaped(t, `#strip select=footer.f block="/^Follow us.*/"`, story+first+"<p>"+words(50)+`</p><footer class="f">`+words(5)+"</footer>")
	if !reflect.DeepEqual(item.Stripped, []string{first, second}) {
		t.Errorf("combined order: %q", item.Stripped)
	}

	big := `<div class="b">` + strings.Repeat("日本語 ", 1100) + "</div>"
	item, _ = stripTaped(t, `#strip select=div.b`, "<p>"+words(10000)+"</p>"+big)
	if len(item.Stripped) != 1 || len(item.Stripped[0]) > StripKeepBytes || len(item.Stripped[0]) < StripKeepBytes-3 || !utf8.ValidString(item.Stripped[0]) {
		t.Errorf("10 kB removal: %d entries, %q", len(item.Stripped), item.Stripped)
	}
}

// adLabelsAndBox is a story with nine one-word "Publicidad" labels before a
// 40-word key-facts box, all of them asides: a rule meant for the labels that
// also takes the box. n makes the box's words its own.
func adLabelsAndBox(n int) (in, box string) {
	var b strings.Builder
	for k := range 40 {
		fmt.Fprintf(&b, "dato%dx%d ", n, k)
	}
	box = `<aside class="facts">` + strings.TrimSpace(b.String()) + "</aside>"
	return "<p>" + words(300) + "</p>" + strings.Repeat(`<aside class="ad">Publicidad</aside>`, 9) + box, box
}

// D177 (final review I2): Stripped keeps the StripKeepMax
// removals with the most words, ties in document order, in document order:
// the removal that holds story text is never crowded out by short labels before it.
func TestStripKeepsTheMostWordedRemovals(t *testing.T) {
	in, _ := adLabelsAndBox(0)
	item, _ := stripTaped(t, `#strip select="aside"`, in)
	if len(item.Stripped) != StripKeepMax {
		t.Fatalf("%d kept, want %d: %q", len(item.Stripped), StripKeepMax, item.Stripped)
	}
	for k, s := range item.Stripped[:StripKeepMax-1] {
		if s != "<aside>Publicidad</aside>" {
			t.Errorf("kept %d = %q, want a label", k, s)
		}
	}
	if last := item.Stripped[StripKeepMax-1]; !strings.HasPrefix(last, "<aside>dato0x0 ") || !strings.Contains(last, "dato0x39</aside>") {
		t.Errorf("last kept = %q, want the 40-word box, after the labels", last)
	}
}

// D177 (final review I2): a kept removal is rendered without the
// subtrees no check reads (inline SVG, script, style, noscript, template)
// and without attributes but a link's href and an image's alt, so the text
// past a 5.6 KB inline SVG fits in StripKeepBytes.
func TestStripKeepsTextPastInlineSVG(t *testing.T) {
	svg := `<svg viewBox="0 0 10 10">` + strings.Repeat(`<path d="M0 0L10 10"></path>`, 200) + "</svg>"
	text := "<p>" + words(30) + "</p>"
	in := "<p>" + words(300) + "</p>" + `<div class="promo">` + svg + text + "</div>"
	if len(svg) < 5600 {
		t.Fatalf("svg is %d bytes", len(svg))
	}
	item, _ := stripTaped(t, `#strip select="div.promo"`, in)
	if want := []string{"<div>" + text + "</div>"}; !reflect.DeepEqual(item.Stripped, want) {
		t.Fatalf("Stripped = %q, want %q", item.Stripped, want)
	}

	in = "<p>" + words(300) + "</p>" + `<div class="promo" style="color:red" data-x="1"><script>var a = 1;</script><style>p{}</style>` +
		`<noscript>no</noscript><template><p>t</p></template><a class="l" href="https://example.com/x" rel="nofollow">Read more today</a>` +
		`<img class="i" src="https://example.com/a.png" alt="a chart"></div>`
	item, _ = stripTaped(t, `#strip select="div.promo"`, in)
	if want := []string{`<div><a href="https://example.com/x">Read more today</a><img alt="a chart"/></div>`}; !reflect.DeepEqual(item.Stripped, want) {
		t.Fatalf("Stripped = %q, want %q", item.Stripped, want)
	}
}
