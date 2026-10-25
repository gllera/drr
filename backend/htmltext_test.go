package main

import (
	"cmp"
	"fmt"
	"runtime"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"golang.org/x/net/html"
)

// htmlText and htmlExcerpt (D93, D94): the plain-text rules, foreign content,
// depth and adversarial input, the byte budget, the excerpt and its token
// fallback, a full document, bare mode, and the render's linear cost on the
// shapes that amplify html.Parse (D111; the allocation bounds skip under
// -race, race_test.go).

func TestHTMLText(t *testing.T) {
	cases := []struct{ name, in, want string }{
		{"empty", "", ""},
		{"paragraphs", "<p>one</p><p>two</p>", "one\n\ntwo"},
		{"br", "<p>a<br>b<br/>c</p>", "a\nb\nc"},
		{"whitespace collapses", "<p>  a \n  b\t c  </p>", "a b c"},
		{"headings", "<h1>T</h1><p>x</p>", "T\n\nx"},
		{"ul", "<ul><li>a</li><li>b</li></ul>", "- a\n- b"},
		{"ol", "<ol><li>a</li><li>b</li></ol>", "- a\n- b"},
		{"nested lists", "<ul><li>a<ul><li>b</li></ul></li><li>c</li></ul>", "- a\n  - b\n- c"},
		{"link differing", `<a href="https://example.com/x">here</a>`, "here (https://example.com/x)"},
		{"link same", `<a href="https://example.com/x">https://example.com/x</a>`, "https://example.com/x"},
		{"link relative", `<a href="/x">here</a>`, "here"},
		{"link mailto", `<a href="mailto:a@example.com">mail</a>`, "mail"},
		{"link in text", `<p>see <a href="http://example.com/">this</a> now</p>`, "see this (http://example.com/) now"},
		{"img alt", `<img src="a.png" alt="A cat">`, "[image: A cat]"},
		{"img no alt", `<img src="a.png">`, "[image]"},
		{"script style", "<p>a</p><script>var x=1;</script><style>p{}</style><noscript>n</noscript><template>t</template><p>b</p>", "a\n\nb"},
		{"pre", "<pre>  x\n    y</pre>", "  x\n    y"},
		{"entities", "<p>a &amp; b&nbsp;c</p>", "a & b c"},
		{"blank lines collapse", "<p>a</p><br><br><br><p>b</p>", "a\n\nb"},
		{"trim", "<br><p>a</p><br>", "a"},
		{"bare text", "just text", "just text"},
		{"div lines", "<div>a</div><div>b</div>", "a\nb"},
		{"blockquote", "<blockquote>q</blockquote><p>r</p>", "q\n\nr"},
		{"script nested", "<div><p>a<script>SECRET()</script>b</p></div>", "ab"},
		{"unclosed script", "<p>a</p><script>SECRET(", "a"},
		{"javascript href", `<a href="javascript:alert(1)">click</a>`, "click"},
		{"data href", `<a href="data:text/html,<b>x</b>">click</a>`, "click"},
		{"empty link text", `<a href="https://example.com/x"></a>`, "https://example.com/x"},
		{"inline stays inline", "<p>a<b>b</b><i>c</i> d</p>", "abc d"},
		// One link open at a time: an <a> inside another closes it first.
		{"link inside a link", `<p><a href="https://example.com/1">one<a href="https://example.com/2">two</a></a> end</p>`,
			"one (https://example.com/1)two (https://example.com/2) end"},
		// The end of the body closes a link left open.
		{"link left open", `<p>see <a href="https://example.com/x">here`, "see here (https://example.com/x)"},
		// A duplicate attribute is dropped, as a browser drops it.
		{"duplicate href", `<a href="https://example.com/1" href="https://example.com/2">first</a>`, "first (https://example.com/1)"},
		{"list indent clamps", strings.Repeat("<ul><li>", 12) + "x", strings.Repeat("  ", maxListIndent) + "- x"},
		// The tags are read as they come: a div inside a p ends a line, where
		// a browser would end the paragraph and leave a blank line (D111).
		{"div inside a p", "<p>a<div>b</div>c</p>", "a\nb\nc"},
		// A template inside a template is dropped with it: the skip counts
		// the nesting, as the tree's document fragments did.
		{"nested template", "<p>a</p><template><template>x</template>y</template><p>b</p>", "a\n\nb"},
		// A browser ignores the self-closing flag on these elements: <script/>
		// still opens a script (the tokenizer reads its text raw), and a
		// <template/> inside a template still nests.
		{"self-closing script", "<p>a</p><script/>SECRET()</script><p>b</p>", "a\n\nb"},
		{"self-closing nested template", "<template><template/>x</template>y</template><p>b</p>", "b"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got, stopped := htmlText(c.in, 0); got != c.want || stopped {
				t.Errorf("htmlText(%q) = %q, %v, want %q, false", c.in, got, stopped, c.want)
			}
		})
	}
}

// Foreign content, the inside of an svg or a math element: there the parser
// lets no element read its text raw and honours a self-closing tag, so an
// svg's <title/> or <style/> closes at once and the markup after it renders,
// as html.Parse's tree rendered it. A script keeps its skip wherever it
// stands: its text never renders. HTML that breaks out of an svg, the svg's
// end and an integration point (foreignObject, desc, MathML's mi and its kin,
// whose content is HTML) leave foreign content, where a self-closing dropped
// tag opens its element again. Each case renders alike through htmlExcerpt.
func TestHTMLTextForeignContent(t *testing.T) {
	for _, c := range []struct{ name, in, want string }{
		{"svg self-closing title", "<p>a</p><svg><title/></svg><p>more text</p>", "a\n\nmore text"},
		{"svg self-closing style", "<p>a</p><svg><style/></svg><p>more text</p>", "a\n\nmore text"},
		{"svg self-closing title, nothing before", "<svg><title/></svg><p>more text</p>", "more text"},
		{"in an svg group, a later style dropped", "<svg><g><title/></g></svg><p>more text</p><style>p{}</style><p>end</p>", "more text\n\nend"},
		{"svg inside an svg", "<svg><svg><title/></svg><title/></svg><p>end</p>", "end"},
		{"an svg's textarea reads as markup", "<svg><textarea>x<b>y</b></textarea></svg><p>end</p>", "xy\n\nend"},
		{"math self-closing style", "<math><mi>x</mi><style/></math><p>end</p>", "x\n\nend"},
		{"svg font with no attribute", "<svg><font>x</font><style/></svg><p>end</p>", "x\n\nend"},
		{"svg self-closing script", "<svg><script/>SECRET()</script></svg><p>b</p>", "b"},
		{"svg script", "<svg><script>SECRET()</script></svg><p>b</p>", "b"},
		{"after the svg", "<svg></svg><style/>CSS</style><p>end</p>", "end"},
		{"after a self-closing svg", "<svg/><style/>CSS</style><p>end</p>", "end"},
		{"a breakout start tag", "<svg><p>x</p><style/>CSS</style><p>end</p>", "x\n\nend"},
		{"a breakout start tag, script", "<svg><p>x</p><script/>SECRET()</script><p>end</p>", "x\n\nend"},
		{"a font with a color breaks out", `<svg><font color="red">x</font><style/>CSS</style><p>end</p>`, "x\n\nend"},
		{"a breakout end tag", "<div><svg></div><style/>CSS</style><p>end</p>", "end"},
		{"a breakout end tag, script", "<div><svg></div><script/>SECRET()</script><p>end</p>", "end"},
		{"foreignObject", "<svg><foreignObject><style/>CSS</style></foreignObject></svg><p>end</p>", "end"},
		{"foreignObject, script", "<svg><foreignObject><script/>SECRET()</script></foreignObject></svg><p>end</p>", "end"},
		{"an svg inside a foreignObject", "<svg><foreignObject><svg><title/></svg></foreignObject></svg><p>end</p>", "end"},
		{"desc", "<svg><desc><b>d</b></desc><title/></svg><p>end</p>", "d\n\nend"},
		{"math mi", "<math><mi><style/>CSS</style></mi></math><p>end</p>", "end"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got, stopped := htmlText(c.in, 0); got != c.want || stopped {
				t.Errorf("htmlText(%q) = %q, %v, want %q, false", c.in, got, stopped, c.want)
			}
			want := strings.Join(strings.Fields(c.want), " ")
			if got, trun := htmlExcerpt(c.in, 100); got != want || trun {
				t.Errorf("htmlExcerpt(%q) = %q, %v, want %q, false", c.in, got, trun, want)
			}
		})
	}
}

// A body nested past html.Parse's open-element limit renders like any other
// (the tokens have no depth limit): script text dropped, no markup handed
// back.
func TestHTMLTextBeyondParserDepth(t *testing.T) {
	deep := strings.Repeat("<div>", 600) + `x<script>SECRET()</script><style>p{}</style>` +
		`<a href="https://example.com/y">go</a><ul><li>i</li></ul><img alt="pic">` + strings.Repeat("</div>", 600)
	got, _ := htmlText(deep, 0)
	if strings.Contains(got, "SECRET") || strings.Contains(got, "p{}") || strings.ContainsAny(got, "<>") {
		t.Errorf("markup or dropped content leaked: %q", got)
	}
	want := "xgo (https://example.com/y)\n\n- i\n\n[image: pic]"
	if got != want {
		t.Errorf("htmlText = %q, want %q", got, want)
	}
	unclosed := strings.Repeat("<div>", 600) + "x<script>SECRET("
	if got, _ := htmlText(unclosed, 0); got != "x" {
		t.Errorf("unclosed script: %q, want x", got)
	}
}

// The shapes that made the render quadratic (D93 final review): every li of a
// deep nest wrote its whole indent, every unclosed <a> kept its capture open
// and took each later text run, and a link nested across table cells was
// copied into every enclosing capture. Each renders in linear size and time,
// and stops at the budget.
func TestHTMLTextBoundsAdversarialInput(t *testing.T) {
	budget := articleTextBudget(mcpDefaultArticleChars)
	shapes := []struct{ name, in string }{
		{"ul/li x20000", strings.Repeat("<ul><li>x", 20000)},
		{"ul/li x5000", strings.Repeat("<ul><li>x", 5000)},
		{"unclosed links", strings.Repeat("<div>", 600) + strings.Repeat(`<a href="https://example.com/">y`, 20000)},
		{"items at depth", strings.Repeat("<ul><li>", 250) + strings.Repeat("<li>x</li>", 20000)},
		{"links nested across cells", strings.Repeat(`<a href="https://example.com/">t<table><tr><td>`, 100) + strings.Repeat("y", 600000)},
	}
	for _, sh := range shapes {
		t.Run(sh.name, func(t *testing.T) {
			start := time.Now()
			_, _ = html.Parse(strings.NewReader(sh.in))
			parse := time.Since(start)
			start = time.Now()
			whole, _ := htmlText(sh.in, 0)
			cut, stopped := htmlText(sh.in, budget)
			// Two renders, each one linear token pass: html.Parse's time
			// on the same input, a heavier pass, scales the bound to the
			// machine and to -race.
			if d, bound := time.Since(start), time.Second+4*parse; d > bound {
				t.Errorf("rendered in %v, want under %v", d, bound)
			}
			if len(whole) > 3*len(sh.in) {
				t.Errorf("whole render is %d bytes from %d, want at most 3x the input", len(whole), len(sh.in))
			}
			if len(cut) > budget+1 || !strings.HasPrefix(whole, cut) || !stopped {
				t.Errorf("budgeted render is %d bytes (budget %d), prefix of the whole %v, stopped %v",
					len(cut), budget, strings.HasPrefix(whole, cut), stopped)
			}
		})
	}
}

func TestHTMLTextBudget(t *testing.T) {
	if got, stopped := htmlText("<p>hello world</p><p>more</p>", 5); got != "hello" || !stopped {
		t.Errorf("budget 5 = %q, %v, want hello, stopped", got, stopped)
	}
	if got, stopped := htmlText("<p>héllo</p>", 2); got != "h" || !stopped {
		t.Errorf("budget 2 = %q, %v, want h (never mid-character), stopped", got, stopped)
	}
	// A stop inside a pre trims the carriage returns its line end would
	// have, so the cut stays a prefix of the whole render.
	pre := "<pre>x" + strings.Repeat("&#13;", 100) + "\nmore</pre>"
	whole, _ := htmlText(pre, 0)
	if got, stopped := htmlText(pre, 50); got != "x" || !stopped || !strings.HasPrefix(whole, got) {
		t.Errorf("pre stop: %q, %v, want x, stopped, a prefix of %q", got, stopped, whole)
	}
	doc := `<h1>Title</h1><p>Some <a href="https://example.com/a">linked</a> text, 世界 and 🙂.</p>` +
		`<ul><li>one</li><li>two<ul><li>nested</li></ul></li><li><a href="https://example.com/b">世界</a></li></ul>` +
		"<pre>  code\n    more</pre><p>after <img alt=\"pic\"> the image<br>and a line</p>"
	whole, _ = htmlText(doc, 0)
	// A cut render is the start of the whole one at every budget, it reports
	// a stop exactly when it left text out, and a budget the whole render
	// fits in changes nothing.
	for limit := 1; limit <= len(whole)+1; limit++ {
		got, stopped := htmlText(doc, limit)
		if !strings.HasPrefix(whole, got) || !utf8.ValidString(got) || len(got) > limit+1 {
			t.Fatalf("budget %d: %q, want a valid prefix of %q of at most %d bytes", limit, got, whole, limit+1)
		}
		if stopped != (got != whole) {
			t.Fatalf("budget %d: %q stopped %v, want a stop exactly when it is short of %q", limit, got, stopped, whole)
		}
		if limit > len(whole) && got != whole {
			t.Fatalf("budget %d: %q, want the whole %q", limit, got, whole)
		}
	}
	// drr_get_article's budget never changes its cut, down to 4-byte
	// characters on every line.
	for _, long := range []string{strings.Repeat(doc, 2000), strings.Repeat("<p>🙂🙂🙂🙂</p>", 50000)} {
		all, _ := htmlText(long, 0)
		for _, n := range []int{1, 1000, 20000, 60000} {
			want, wantCut := truncateRunes(all, n)
			text, stopped := htmlText(long, articleTextBudget(n))
			got, gotCut := truncateRunes(text, n)
			if gotCut = gotCut || stopped; got != want || gotCut != wantCut {
				t.Errorf("max_chars %d: cut %v (%d bytes), want %v (%d bytes)", n, gotCut, len(got), wantCut, len(want))
			}
		}
	}
}

func TestHTMLExcerpt(t *testing.T) {
	tests := []struct {
		name string
		src  string
		max  int
		want string
		trun bool
	}{
		{"link keeps text only", `<p>Hola <a href="https://example.com/x">mundo</a></p><p>dos</p>`, 100, "Hola mundo dos", false},
		{"image dropped", `<img src="https://example.com/i.png" alt="foto"><p>texto</p>`, 100, "texto", false},
		{"image only", `<img src="https://example.com/i.png" alt="foto">`, 100, "", false},
		{"empty link", `<a href="https://example.com/x"></a>`, 100, "", false},
		{"list", `<ul><li>a</li><li>b</li></ul>`, 100, "- a - b", false},
		{"script dropped", `<script>evil()</script><p>ok</p>`, 100, "ok", false},
		{"char cut", "<p>" + strings.Repeat("x", 50) + "</p>", 10, strings.Repeat("x", 10), true},
		{"multibyte cut", "<p>ñ😀ñ😀ñ</p>", 3, "ñ😀ñ", true},
		{"source cut before text", strings.Repeat("<div></div>", 40<<10/11+1) + "<p>late</p>", 100, "", true},
		{"char cut after a space", "<p>abc def</p>", 4, "abc", true},
		// Whitespace inside pre fills the render's byte budget
		// (articleTextBudget(10) = 4136) but collapses away: only the
		// budget's stop cut "tail" off.
		{"budget stop alone", "<p>lead</p><pre>" + strings.Repeat(" ", 5000) + "tail</pre>", 10, "lead", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, trun := htmlExcerpt(tt.src, tt.max)
			if got != tt.want || trun != tt.trun {
				t.Fatalf("htmlExcerpt = %q, %v; want %q, %v", got, trun, tt.want, tt.trun)
			}
		})
	}

	t.Run("source cut mid-character", func(t *testing.T) {
		got, trun := htmlExcerpt("<p>"+strings.Repeat("é", 33<<10)+"</p>", 2000)
		if !trun || !utf8.ValidString(got) || strings.ContainsRune(got, utf8.RuneError) ||
			got == "" || !strings.HasSuffix(got, "é") || strings.Trim(got, "é") != "" {
			t.Fatalf("got %d bytes, truncated %v, valid %v", len(got), trun, utf8.ValidString(got))
		}
	})
}

func TestHTMLExcerptTokenFallback(t *testing.T) {
	src := strings.Repeat("<div>", 600) + `<a href="https://example.com/y">t</a><img alt="z">`
	got, trun := htmlExcerpt(src, 100)
	if got != "t" || trun {
		t.Fatalf("htmlExcerpt = %q, %v; want %q, false", got, trun, "t")
	}
}

// A full document renders its body: its head holds no text but a title,
// which is dropped like a script, and a head left open (no </head>,
// unsanitized input) ends at the first content a head cannot hold, as the
// parser ends it, instead of hiding the body after it (D111; D94 parked
// it).
func TestHTMLTextRendersAFullDocument(t *testing.T) {
	for _, c := range []struct{ name, in, want string }{
		{"closed head", `<!DOCTYPE html><html><head><meta charset="utf-8"><title>T</title><style>p{}</style></head>` +
			`<body><p>x</p><p>y</p></body></html>`, "x\n\ny"},
		{"head left open", `<!DOCTYPE html><html><head><meta charset="utf-8"><title>T</title>` +
			`<link rel="stylesheet" href="s.css"><body><p>x</p><p>y</p></body></html>`, "x\n\ny"},
		{"head left open, no body tag", `<html><head><title>T</title><p>x</p><p>y</p>`, "x\n\ny"},
		{"title without a head", `<html><title>T</title><body><p>x</p><p>y</p>`, "x\n\ny"},
		{"stray head in the body", `<p>x</p><head><p>y</p>`, "x\n\ny"},
	} {
		if got, stopped := htmlText(c.in, 0); got != c.want || stopped {
			t.Errorf("%s: htmlText = %q, %v; want %q", c.name, got, stopped, c.want)
		}
		if got, trun := htmlExcerpt(c.in, 100); got != "x y" || trun {
			t.Errorf("%s: htmlExcerpt = %q, %v; want %q", c.name, got, trun, "x y")
		}
	}
}

// D164: htmlTextBare is htmlText's line structure with
// htmlExcerpt's bare rendering: a link keeps its text only, whatever its
// href, and an image renders nothing, alt text included. The digest's
// previous edition is read this way, so its source URLs do not spend the
// window's budget. The byte budget holds as htmlText's does.
func TestHTMLTextBare(t *testing.T) {
	const src = `<h3>Tech</h3><p><strong><a href="https://example.com/story">Claim one</a></strong> — Text one. ` +
		`<img src="https://example.com/i.png" alt="A chart"></p><p>Plain <a href="http://example.com/">http://example.com/</a> tail<br>next</p>` +
		`<ul><li><a href="./#7">Minor</a> (Feed)</li><li><img alt="only an image"></li><li>Last</li></ul>`
	got, stopped := htmlTextBare(src, 0)
	const want = "Tech\n\nClaim one — Text one.\n\nPlain http://example.com/ tail\nnext\n\n- Minor (Feed)\n- Last"
	if got != want || stopped {
		t.Fatalf("htmlTextBare =\n%q, %v\nwant\n%q", got, stopped, want)
	}
	full, _ := htmlText(src, 0)
	if !strings.Contains(full, "Claim one (https://example.com/story)") || !strings.Contains(full, "[image: A chart]") {
		t.Fatalf("htmlText lost its hrefs or images:\n%s", full)
	}
	cut, stopped := htmlTextBare(src, 20)
	if !stopped || len(cut) > 20 || !strings.HasPrefix(want, cut) {
		t.Fatalf("htmlTextBare under a 20-byte budget = %q, %v; want a stopped prefix of the whole", cut, stopped)
	}
}

func TestHTMLTextUnchangedByBareMode(t *testing.T) {
	got, stopped := htmlText(`<p><a href="https://example.com/x">hi</a> <img alt="pic"></p>`, 0)
	if want := "hi (https://example.com/x) [image: pic]"; got != want || stopped {
		t.Fatalf("htmlText = %q, %v; want %q", got, stopped, want)
	}
}

// hostileBody is the final review's shape (D94 R5, R6): n formatting
// elements with distinct ids (so the Noah's Ark clause never merges them)
// opened inside a <div> whose end pops them off html.Parse's stack of open
// elements but leaves them in its list of active formatting elements, then
// cycle repeated up to size bytes. The text of every cycle makes the parser
// re-create all n, so its tree grows as n times the cycles: 1.65M nodes and
// ~260 MB from 32 KiB of <b id> tags and <p>x</p>.
func hostileBody(n, size int, open, cycle string) string {
	var b strings.Builder
	b.WriteString("<div>")
	for i := range n {
		fmt.Fprintf(&b, open, i)
	}
	b.WriteString("</div>")
	for b.Len()+len(cycle) <= size {
		b.WriteString(cycle)
	}
	return b.String()
}

// bytesAllocated is what f allocates, after a GC so earlier garbage is not
// counted.
func bytesAllocated(f func()) int64 {
	var m0, m1 runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&m0)
	f()
	runtime.ReadMemStats(&m1)
	return int64(m1.TotalAlloc - m0.TotalAlloc)
}

// tokenAllocBound is the most the token renderer may allocate for a hostile
// body, as a multiple of the body's length. Measured (Go 1.27.3, x/net
// v0.61.0): 2.1x to 4.8x (32 KiB of <p><img></p>) through htmlText, 2.2x to
// 4.7x through htmlExcerpt; the raw bodies make html.Parse allocate ~8,000x.
// The race detector's own allocations void it, so it is not checked under
// -race (raceEnabled).
const tokenAllocBound int64 = 6

// htmlExcerpt renders from the tokens alone (R5), so the hostile body costs
// a few times its length instead of html.Parse's ~260 MB.
func TestHTMLExcerptLinearOnHostileInput(t *testing.T) {
	for _, cycle := range []string{"<p>x</p>", "<p><img></p>"} {
		src := hostileBody(500, excerptSourceBytes, `<b id="a%d">`, cycle)
		var got string
		var truncated bool
		n := bytesAllocated(func() { got, truncated = htmlExcerpt(src, mcpMaxExcerptChars) })
		t.Logf("%s: %d KB allocated for a %d KB body", cycle, n>>10, len(src)>>10)
		if !raceEnabled && n > tokenAllocBound*int64(len(src)) {
			t.Errorf("%s: allocated %d KB for a %d KB body, want at most %dx", cycle, n>>10, len(src)>>10, tokenAllocBound)
		}
		if want := cycle == "<p>x</p>"; strings.HasPrefix(got, "x x x") != want || truncated != want {
			t.Errorf("%s: excerpt %.20q, truncated %v", cycle, got, truncated)
		}
	}
}

// attributeHeavyLink is the re-review's shape A (D94 R8): one a whose
// attributes fill half of size bytes, inside a <div> whose end left it in
// html.Parse's list of active formatting elements, then <p>x</p> cycles,
// each of which made the parser re-create the a with all its attributes.
func attributeHeavyLink(size int) string {
	var b strings.Builder
	b.WriteString(`<div><a href="https://example.com/"`)
	for i := 0; b.Len() < size/2; i++ {
		fmt.Fprintf(&b, " x%d", i)
	}
	b.WriteString("></div>")
	for b.Len()+len("<p>x</p>") <= size {
		b.WriteString("<p>x</p>")
	}
	return b.String()
}

// htmlText renders from the tokens alone (D111), so no body grows a tree:
// the shapes D94 found against html.Parse (R6, R8, R9; 182 MB to 1.1 GB from
// 32-64 KiB, and gigabytes from the ~1 MB one) each cost a few times their
// length.
func TestHTMLTextLinearOnHostileInput(t *testing.T) {
	nine, close9 := strings.Repeat("<div>", 9), strings.Repeat("</div>", 9)
	for _, sh := range []struct {
		name, src string
		bound     int64 // the most htmlText may allocate, a multiple of len(src); 0: tokenAllocBound
	}{
		{"open formatting", hostileBody(500, 32<<10, `<b id="a%d">`, "<p>x</p>"), 0},
		{"open formatting, images", hostileBody(500, 32<<10, `<b id="a%d">`, "<p><img></p>"), 0},
		{"open formatting, 1 MiB", hostileBody(500, 1<<20, `<b id="a%d">`, "<p>x</p>"), 0},
		{"self-closing", hostileBody(500, 32<<10, `<b id="a%d"/>`, "<p>x</p>"), 0},
		{"end tag in a cell", hostileBody(500, 64<<10, `<b id="a%d"><table><tr><td></b></td></tr></table>`, "<p>x</p>"), 0},
		{"adoption agency's eight rounds", hostileBody(300, 64<<10, `<b id="a%d">`+nine+"</b>"+close9, "<p>x</p>"), 0},
		{"raw text the parser reads as markup", hostileBody(500, 64<<10, `<svg><style><b id="a%d"></style></svg>`, "<p>x</p>"), 0},
		// x/net/html's tokenizer clones and maps every attribute name to
		// drop duplicates, about 22x this shape's length (measured); the
		// render adds nothing per attribute.
		{"attribute-heavy link", attributeHeavyLink(64 << 10), 32},
		{"repeated html and body tags", strings.Repeat("<html a><body b>", 4<<10), 0},
		{"text split by stray end tags", strings.Repeat("x</h1>", 11<<10), 0},
	} {
		var got string
		n := bytesAllocated(func() { got, _ = htmlText(sh.src, 0) })
		t.Logf("%s: %d KB allocated for a %d KB body", sh.name, n>>10, len(sh.src)>>10)
		if bound := cmp.Or(sh.bound, tokenAllocBound); !raceEnabled && n > bound*int64(len(sh.src)) {
			t.Errorf("%s: allocated %d KB for a %d KB body, want at most %dx", sh.name, n>>10, len(sh.src)>>10, bound)
		}
		if strings.HasSuffix(sh.src, "x</p>") && !strings.HasPrefix(got, "x\n\nx") {
			t.Errorf("%s: render = %.20q, want the cycles' text", sh.name, got)
		}
	}
}
