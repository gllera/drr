package main

import (
	"fmt"
	"runtime"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"golang.org/x/net/html"
)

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
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got, stopped := htmlText(c.in, 0); got != c.want || stopped {
				t.Errorf("htmlText(%q) = %q, %v, want %q, false", c.in, got, stopped, c.want)
			}
		})
	}
}

// Past the parser's open-element limit html.Parse errors; the fallback must
// still drop script text and never hand back markup.
func TestHTMLTextBeyondParserDepth(t *testing.T) {
	deep := strings.Repeat("<div>", 600) + `x<script>SECRET()</script><style>p{}</style>` +
		`<a href="https://example.com/y">go</a><ul><li>i</li></ul><img alt="pic">` + strings.Repeat("</div>", 600)
	if _, err := html.Parse(strings.NewReader(deep)); err == nil {
		t.Fatal("test input no longer exceeds the parser's depth limit")
	}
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
// deep nest wrote its whole indent, the token fallback kept every unclosed
// <a>'s capture open and wrote each later text run into all of them, and a
// link nested across table cells is copied into every enclosing capture. Each
// now renders in linear size and time, and stops at the budget.
func TestHTMLTextBoundsAdversarialInput(t *testing.T) {
	budget := articleTextBudget(mcpDefaultArticleChars)
	shapes := []struct {
		name     string
		in       string
		fallback bool // past the parser's depth: rendered from the tokens
	}{
		{"ul/li x20000", strings.Repeat("<ul><li>x", 20000), true},
		{"ul/li x5000", strings.Repeat("<ul><li>x", 5000), true},
		{"unclosed links", strings.Repeat("<div>", 600) + strings.Repeat(`<a href="https://example.com/">y`, 20000), true},
		{"items at depth", strings.Repeat("<ul><li>", 250) + strings.Repeat("<li>x</li>", 20000), false},
		{"links nested across cells", strings.Repeat(`<a href="https://example.com/">t<table><tr><td>`, 100) + strings.Repeat("y", 600000), false},
	}
	for _, sh := range shapes {
		t.Run(sh.name, func(t *testing.T) {
			start := time.Now()
			_, err := html.Parse(strings.NewReader(sh.in))
			parse := time.Since(start)
			if (err != nil) != sh.fallback {
				t.Fatalf("parse error %v, want the fallback %v", err, sh.fallback)
			}
			start = time.Now()
			whole, _ := htmlText(sh.in, 0)
			cut, stopped := htmlText(sh.in, budget)
			// Two renders, each at most one parse and a linear walk: the
			// parser's own time on the input scales the bound to the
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

// Every capture past the first is charged (links nest across table cells),
// so text copied into a hundred nested links stops at the budget instead of
// growing a hundred captures to it. Measured on a hundred nested links
// holding 2 MB of image alts, at the largest budget drr_get_article passes:
// the render allocates about 3 MB beyond its parse with the charge and about
// 400 MB without it, so the bound sits at 40 MB.
func TestHTMLTextBudgetChargesNestedLinkCopies(t *testing.T) {
	in := strings.Repeat(`<a href="https://example.com/">t<table><tr><td>`, 100) +
		strings.Repeat(`<img alt="`+strings.Repeat("A", 1000)+`">`, 2000)
	budget := articleTextBudget(mcpMaxArticleChars)
	allocated := func(f func()) int64 {
		var m0, m1 runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&m0)
		f()
		runtime.ReadMemStats(&m1)
		return int64(m1.TotalAlloc - m0.TotalAlloc)
	}
	parse := allocated(func() {
		if _, err := html.Parse(strings.NewReader(in)); err != nil {
			t.Fatalf("the shape must take the tree path: %v", err)
		}
	})
	var out string
	var stopped bool
	render := allocated(func() { out, stopped = htmlText(in, budget) })
	t.Logf("render allocated %d KB beyond its %d KB parse", (render-parse)>>10, parse>>10)
	if extra := render - parse; extra > 40<<20 {
		t.Errorf("render allocated %d MB beyond its %d MB parse, want under 40 MB", extra>>20, parse>>20)
	}
	if !stopped || len(out) > budget {
		t.Errorf("render: %d bytes, stopped %v; want at most the budget and stopped", len(out), stopped)
	}
}

// The token fallback renders like the tree: an <a> opening inside another
// closes it, and both clamp the list indent at maxListIndent levels.
func TestHTMLTextFallbackMatchesTree(t *testing.T) {
	cases := []struct{ in, want string }{
		{
			`<p><a href="https://example.com/1">one<a href="https://example.com/2">two</a></a> end</p>`,
			"one (https://example.com/1)two (https://example.com/2) end",
		},
		{strings.Repeat("<ul><li>", 12) + "x", strings.Repeat("  ", maxListIndent) + "- x"},
	}
	deep := strings.Repeat("<div>", 600)
	for _, c := range cases {
		if got, _ := htmlText(c.in, 0); got != c.want {
			t.Errorf("tree: htmlText(%q) = %q, want %q", c.in, got, c.want)
		}
		if got, _ := htmlText(deep+c.in, 0); got != c.want {
			t.Errorf("tokens: htmlText(%q) = %q, want %q", c.in, got, c.want)
		}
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
	// have, on both paths, so the cut stays a prefix of the whole render.
	pre := "<pre>x" + strings.Repeat("&#13;", 100) + "\nmore</pre>"
	for _, in := range []string{pre, strings.Repeat("<div>", 600) + pre} {
		whole, _ := htmlText(in, 0)
		if got, stopped := htmlText(in, 50); got != "x" || !stopped || !strings.HasPrefix(whole, got) {
			t.Errorf("pre stop: %q, %v, want x, stopped, a prefix of %q", got, stopped, whole)
		}
	}
	doc := `<h1>Title</h1><p>Some <a href="https://example.com/a">linked</a> text, 世界 and 🙂.</p>` +
		`<ul><li>one</li><li>two<ul><li>nested</li></ul></li><li><a href="https://example.com/b">世界</a></li></ul>` +
		"<pre>  code\n    more</pre><p>after <img alt=\"pic\"> the image<br>and a line</p>"
	whole, _ := htmlText(doc, 0)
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
// body, as a multiple of the body's length. Measured: 1.9x (1 MB) to 4.0x
// (32 KiB of <p><img></p>) through htmlText, 3.0x through htmlExcerpt; the
// raw bodies make html.Parse allocate ~8,000x.
const tokenAllocBound = 6

// treeAllocBound is the most htmlText may allocate for the four shapes of
// TestHTMLTextTreeInputDefusesFormatting (32-64 KiB, rendered from the tree
// of treeInput's copy), as a multiple of the body's length. It bounds those
// shapes only: the tree path's cost in general is bounded by treeSourceBytes
// (TestHTMLTextTreeCapBoundsTextMerging). html.Parse alone allocates about
// 15x an ordinary 32 KiB article's length, and these tag-dense bodies cost
// 20x-26x through the copy (measured); the raw bodies make html.Parse
// allocate 2,800x-7,900x.
const treeAllocBound = 40

// htmlExcerpt renders from the tokens alone (R5), so the hostile body costs
// a few times its length instead of html.Parse's ~260 MB.
func TestHTMLExcerptLinearOnHostileInput(t *testing.T) {
	for _, cycle := range []string{"<p>x</p>", "<p><img></p>"} {
		src := hostileBody(500, excerptSourceBytes, `<b id="a%d">`, cycle)
		var got string
		var truncated bool
		n := bytesAllocated(func() { got, truncated = htmlExcerpt(src, mcpMaxExcerptChars) })
		t.Logf("%s: %d KB allocated for a %d KB body", cycle, n>>10, len(src)>>10)
		if n > tokenAllocBound*int64(len(src)) {
			t.Errorf("%s: allocated %d KB for a %d KB body, want at most %dx", cycle, n>>10, len(src)>>10, tokenAllocBound)
		}
		if want := cycle == "<p>x</p>"; strings.HasPrefix(got, "x x x") != want || truncated != want {
			t.Errorf("%s: excerpt %.20q, truncated %v", cycle, got, truncated)
		}
	}
}

// htmlText takes the tokens when the scan finds the hostile body's open
// formatting elements and when a body passes treeSourceBytes (R6): the ~1 MB
// one would cost html.Parse gigabytes, its tree growing as the square of the
// body's size.
func TestHTMLTextLinearOnHostileInput(t *testing.T) {
	for _, src := range []string{
		hostileBody(500, 32<<10, `<b id="a%d">`, "<p>x</p>"),
		hostileBody(500, 32<<10, `<b id="a%d">`, "<p><img></p>"),
		hostileBody(500, 1<<20, `<b id="a%d">`, "<p>x</p>"),
	} {
		if parseTree(src) != nil {
			t.Fatalf("%d-byte body: parseTree took the tree", len(src))
		}
		var got string
		n := bytesAllocated(func() { got, _ = htmlText(src, 0) })
		t.Logf("%d KB allocated for a %d KB body", n>>10, len(src)>>10)
		if n > tokenAllocBound*int64(len(src)) {
			t.Errorf("allocated %d KB for a %d KB body, want at most %dx", n>>10, len(src)>>10, tokenAllocBound)
		}
		if strings.HasSuffix(src, "x</p>") && !strings.HasPrefix(got, "x\n\nx") {
			t.Errorf("render = %.20q, want the cycles' text", got)
		}
	}
}

// The open-formatting count is a heuristic: html.Parse keeps formatting
// elements open past end tags the count subtracts, and opens tags the count
// skips or cannot see. Each shape below leaves at most one formatting
// element open by the count, so it takes the tree, and treeInput's copy is
// what keeps that tree's size proportional to the body's. From the raw bodies html.Parse built 1.17M to
// 2.90M nodes (182-452 MB, measured 2026-10-20), and the first three pass
// the default #sanitize unchanged.
func TestHTMLTextTreeInputDefusesFormatting(t *testing.T) {
	nine, close9 := strings.Repeat("<div>", 9), strings.Repeat("</div>", 9)
	for _, sh := range []struct {
		name, open string
		n, size    int
	}{
		// The parser opens a self-closing <b/>; the count ignores it.
		{"self-closing", `<b id="a%d"/>`, 500, 32 << 10},
		// Inside a cell the </b> cannot reach the b opened before it.
		{"end tag in a cell", `<b id="a%d"><table><tr><td></b></td></tr></table>`, 500, 64 << 10},
		// Around nine blocks the adoption agency's eight rounds leave a copy.
		{"adoption agency's eight rounds", `<b id="a%d">` + nine + "</b>" + close9, 300, 64 << 10},
		// The tokenizer reads a style as raw text; inside svg the parser
		// reads it as markup, and a <b> breaks out into the HTML.
		{"raw text the parser reads as markup", `<svg><style><b id="a%d"></style></svg>`, 500, 64 << 10},
	} {
		src := hostileBody(sh.n, sh.size, sh.open, "<p>x</p>")
		if parseTree(src) == nil {
			t.Fatalf("%s: want the tree path", sh.name)
		}
		var got string
		n := bytesAllocated(func() { got, _ = htmlText(src, 0) })
		t.Logf("%s: %d KB allocated for a %d KB body", sh.name, n>>10, len(src)>>10)
		if n > treeAllocBound*int64(len(src)) {
			t.Errorf("%s: allocated %d KB for a %d KB body, want at most %dx", sh.name, n>>10, len(src)>>10, treeAllocBound)
		}
		if !strings.HasPrefix(got, "x\n\nx") {
			t.Errorf("%s: render = %.20q, want the cycles' text", sh.name, got)
		}
	}
}

// attributeHeavyLink is the re-review's shape A (D94 R8): one a whose
// attributes fill half of size bytes, inside a <div> whose end leaves it in
// the parser's list of active formatting elements, then <p>x</p> cycles,
// each of which makes the parser re-create the a with all its attributes.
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

// repeatedRootTags is the re-review's shape B (D94 R8): <html> and <body>
// start tags each carrying a new attribute, up to size bytes. The parser
// merges every one into its html and body elements through a map of the
// attributes they already hold, which is quadratic in the body's length.
func repeatedRootTags(size int) string {
	var b strings.Builder
	for i := 0; ; i++ {
		tags := fmt.Sprintf("<html a%d><body a%d>", i, i)
		if b.Len()+len(tags) > size {
			return b.String()
		}
		b.WriteString(tags)
	}
}

// treeInput keeps an a's first href and nothing else, and no attribute of html
// or body (D94 R8), so neither shape can grow the parser's work. Measured
// before, at 64 KiB: shape A allocated 1.12 GB (1.11 GB of it live at once)
// in 0.60 s and shape B 1.02 GB in 0.51 s; shape B at 255 KiB cost 28 GB and
// 14.4 s (re-review). After: A 4.0 MB (63x: each cycle still re-creates the
// a, which renders "x (https://example.com/)" through url.Parse), B 100 KB
// at 64 KiB and under 400 KB at 255 KiB.
func TestHTMLTextTreeInputDropsAttributes(t *testing.T) {
	for _, sh := range []struct {
		name  string
		src   string
		tree  bool  // the body takes the tree path
		bound int64 // the most htmlText may allocate, a multiple of len(src)
	}{
		{"attribute-heavy link, 64 KiB", attributeHeavyLink(64 << 10), true, 100},
		{"repeated html and body tags, 64 KiB", repeatedRootTags(64 << 10), true, 8},
		{"repeated html and body tags, 255 KiB", repeatedRootTags(255 << 10), parseTree(repeatedRootTags(255<<10)) != nil, 8},
	} {
		if got := parseTree(sh.src) != nil; got != sh.tree {
			t.Fatalf("%s: tree %v, want %v", sh.name, got, sh.tree)
		}
		var got string
		n := bytesAllocated(func() { got, _ = htmlText(sh.src, 0) })
		t.Logf("%s: %d KB allocated for a %d KB body", sh.name, n>>10, len(sh.src)>>10)
		if n > sh.bound*int64(len(sh.src)) {
			t.Errorf("%s: allocated %d KB for a %d KB body, want at most %dx", sh.name, n>>10, len(sh.src)>>10, sh.bound)
		}
		if cycle := "\n\nx (https://example.com/)"; strings.HasSuffix(sh.src, "x</p>") && !strings.HasSuffix(got, cycle+cycle) {
			t.Errorf("%s: render ends %q, want the cycles' linked text", sh.name, got[max(len(got)-60, 0):])
		}
	}
}

// treeMergeAllocBound is the most htmlText may allocate for the longest tree
// body of x</h1>: x/net/html appends each text run to the one before by
// string concatenation, quadratically. Measured 62 MB at 64 KiB (245 MB at
// 128 KiB, 1.0 GB at 255 KiB under the old 256 KiB cap).
const treeMergeAllocBound = 80 << 20

// The tree path is bounded by its cap, not linear (D94 R9): text split by end
// tags the parser ignores makes it merge quadratically. The longest tree body
// stays under the measured bound, and one six bytes longer takes the tokens.
func TestHTMLTextTreeCapBoundsTextMerging(t *testing.T) {
	under := strings.Repeat("x</h1>", treeSourceBytes/6)
	over := under + "x</h1>"
	if parseTree(under) == nil || parseTree(over) != nil {
		t.Fatalf("%d bytes: tree %v; %d bytes: tree %v; want the tree, then the tokens",
			len(under), parseTree(under) != nil, len(over), parseTree(over) != nil)
	}
	for _, c := range []struct {
		src   string
		bound int64
	}{
		{under, treeMergeAllocBound},
		{over, tokenAllocBound * int64(len(over))},
	} {
		var got string
		n := bytesAllocated(func() { got, _ = htmlText(c.src, 0) })
		t.Logf("%d bytes: %d KB allocated", len(c.src), n>>10)
		if n > c.bound {
			t.Errorf("%d bytes: allocated %d KB, want at most %d KB", len(c.src), n>>10, c.bound>>10)
		}
		// The tree ignores the stray end tags (one line); the tokens break a
		// paragraph at each.
		if strings.Count(got, "x") != len(c.src)/6 || strings.Contains(got, "\n") != (c.src == over) {
			t.Errorf("%d bytes: render of %d bytes holds %d x's, want %d", len(c.src), len(got), strings.Count(got, "x"), len(c.src)/6)
		}
	}
}

// R6's choice: the tokens for a body longer than treeSourceBytes, one holding
// more than maxOpenFormatting formatting elements open at once (start minus
// end tags per name, each floored at 0, self-closing tags ignored) or one
// the parser refuses; the tree otherwise.
func TestParseTreeChoosesTheTokens(t *testing.T) {
	rep := strings.Repeat
	for _, c := range []struct {
		name, src string
		tree      bool
	}{
		{"ordinary", `<p>a <b>b</b> <i>c</i> <a href="https://example.com/">d</a></p>`, true},
		{"eight open", rep("<b>", maxOpenFormatting) + "x", true},
		{"nine open", rep("<b>", maxOpenFormatting+1) + "x", false},
		{"open across names", rep("<b>", 5) + rep("<i>", 4) + "x", false},
		{"links count", rep(`<a href="https://example.com/">`, 9) + "x", false},
		{"closed ones do not count", rep("<b>x</b>", 100) + rep("<em>", 8), true},
		{"stray end tags bank nothing", rep("</b>", 5) + rep("<b>", 9), false},
		{"self-closing ignored", rep("<b/>", 9) + "x", true},
		{"other tags ignored", rep("<span>", 20) + "x", true},
		{"the longest tree body", "<p>" + rep("x", treeSourceBytes-7) + "</p>", true},
		{"one byte longer", "<p>" + rep("x", treeSourceBytes-6) + "</p>", false},
		{"past the parser's depth", rep("<div>", 600) + "x", false},
	} {
		if got := parseTree(c.src) != nil; got != c.tree {
			t.Errorf("%s: tree %v, want %v", c.name, got, c.tree)
		}
	}
}

// Ordinary HTML still renders from html.Parse's tree (R6). Only the tree
// knows that a <div> inside a <p> closes the paragraph and that text loose in
// a <table> goes before it, so these bodies tell the paths apart.
func TestHTMLTextTakesTheTreeForOrdinaryHTML(t *testing.T) {
	for _, c := range []struct{ in, tree, tokens string }{
		{"<p>a<div>b</div>c</p>", "a\n\nb\nc", "a\nb\nc"},
		{"<table>x<tr><td>y</td></tr></table>", "x\n\ny", "x\ny"},
	} {
		w := &textWriter{}
		w.tokens(c.in)
		w.endLine()
		if got := w.out.String(); got != c.tokens {
			t.Fatalf("tokens(%q) = %q, want %q", c.in, got, c.tokens)
		}
		if got, _ := htmlText(c.in, 0); got != c.tree {
			t.Errorf("htmlText(%q) = %q, want the tree's %q", c.in, got, c.tree)
		}
	}
}

// treeInput's copy renders like the body itself: the formatting elements it
// drops render as their children, the '<' it escapes in text and RCDATA
// decodes back, and the attributes it drops are ones the render never reads. Two shapes differ, by design: a link a misnested formatting
// element splits in the raw tree stays whole, and a '<' inside xmp, iframe,
// noembed, noframes or plaintext stays "&lt;".
func TestTreeInputRendersLikeTheBody(t *testing.T) {
	render := func(src string) string {
		doc, err := html.Parse(strings.NewReader(src))
		if err != nil {
			t.Fatalf("parse %q: %v", src, err)
		}
		w := &textWriter{}
		w.walk(doc)
		w.endLine()
		return w.out.String()
	}
	for _, src := range []string{
		"<p>a<b>b</b><i>c</i> d</p>",
		"<b>a<p>b</b>c</p>",
		"<p><i>a</p>b</i> c",
		"<table><b>x</b><tr><td><em>y</em></td></tr></table>z",
		`<b><a href="https://example.com/x">T</b></a> after`,
		`<p>see <strong><a href="https://example.com/">this</a></strong> now</p>`,
		"<ul><li><b>a</b><ul><li><i>b</i></li></ul></li><li>c</li></ul>",
		"<pre>  <code>x\n    y</code></pre>",
		"<p>a &amp; b&nbsp;c &lt; d < e</p>",
		"<textarea>a<b>c</b></textarea><title>t<i></title>",
		"<p>a</p><script>if (a<b) {}</script><style>p{}</style><p>b</p>",
		"<!DOCTYPE html><p>a<table><tr><td>b</td></tr></table>",
		"<p><font color=red>x</font><u>y</u><s>z</s><nobr>n</nobr><big>B</big><small>s</small><tt>t</tt><strike>k</strike><code>c</code></p>",
		`<p>a<!-- <b>comment</b> -->b</p>`,
		`<a href="https://example.com/1">one<a href="https://example.com/2">two</a></a>`,
		`<p><a title="t" href="https://example.com/x?a=1&amp;b=&quot;2&quot;" rel="r">x</a></p>`,
		`<a href="https://example.com/1" href="https://example.com/2">first href</a>`,
		`<a name="n">no href</a> <a href="https://example.com/s"/>self-closing`,
		`<html lang="en"><body class="c"><p>a</p><body id="b"><p>b</p></body></html>`,
	} {
		in, ok := treeInput(src)
		if !ok {
			t.Fatalf("treeInput(%q) refused", src)
		}
		if got, want := render(in), render(src); got != want {
			t.Errorf("%q: the copy renders %q, the body %q", src, got, want)
		}
	}
}
