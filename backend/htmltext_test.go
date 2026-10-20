package main

import (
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
