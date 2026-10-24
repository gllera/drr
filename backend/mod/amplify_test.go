package mod

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"runtime"
	"strings"
	"testing"

	"golang.org/x/net/html"
)

// The write path's parse guard (D110): Amplifies on the measured repro shapes,
// the ways around a plain count and ordinary HTML; the allocation bounds of
// ParseBodyFragment and of a session; a checked session's one scan; Defuse;
// and the scan's model against the parser (TestScanTreeChargesEveryClone). The fuzz target is in
// amplify_fuzz_test.go and the limits' measurement in amplify_probe_test.go;
// the allocation bounds skip under -race (race_test.go).

// pile is n formatting start tags made by tag behind an open <p>, then <p>
// blocks up to size bytes: each block closes the elements and its text makes
// the parser clone every one still active.
func pile(n, size int, tag func(i int) string) string {
	var b strings.Builder
	b.WriteString("<p>")
	for i := range n {
		b.WriteString(tag(i))
	}
	for b.Len() < size {
		b.WriteString("<p>x")
	}
	return b.String()
}

// popped is n constructs inside a <div> whose end tag pops what they left
// open, then <p> blocks up to size bytes: the constructs' formatting elements
// stay active only where the parser's end tags could not close them.
func popped(n, size int, construct func(i int) string) string {
	var b strings.Builder
	b.WriteString("<div>")
	for i := range n {
		b.WriteString(construct(i))
	}
	b.WriteString("</div>")
	for b.Len() < size {
		b.WriteString("<p>x")
	}
	return b.String()
}

func boldID(i int) string    { return fmt.Sprintf(`<b id="%d">`, i) }
func fontColor(i int) string { return fmt.Sprintf(`<font color="#%06x">`, i) }

// manyAttrs is a name start tag carrying n attributes.
func manyAttrs(name string, n int) string {
	var b strings.Builder
	b.WriteString("<" + name)
	for i := range n {
		fmt.Fprintf(&b, " x%d", i)
	}
	return b.String() + ">"
}

// linkPastForeignA is a link start tag, then an a inside root (svg or math),
// which the parser reads as root's own element and not as the end of the
// link, then the end of the paragraph the link is in: the link stays active,
// and every <p> block after it clones it, attributes and all.
func linkPastForeignA(link, root string) string {
	return link + "<" + root + "><a></a></" + root + "></p>"
}

// hostileBodies are the shapes D110 measured and the ways around a plain
// count; parsed as they are, each allocates 350 to 20,000 bytes per byte.
func hostileBodies() map[string]string {
	attrs := func(int) string { return manyAttrs("b", 2000) }
	plain := func(i int) string {
		names := []string{"a", "b", "big", "code", "em", "font", "i", "nobr", "s", "small", "strike", "strong", "tt", "u"}
		return "<" + names[i/3] + ">"
	}
	return map[string]string{
		"500 distinct b over p blocks, 64 KiB":          pile(500, 64<<10, boldID),
		"500 font colors, 32 KiB":                       pile(500, 32<<10, fontColor),
		"one b with 2,000 attributes, 64 KiB":           pile(1, 64<<10, attrs),
		"16 distinct b over 1 MiB of p blocks":          pile(16, 1<<20, boldID),
		"three of each formatting element, 256 KiB":     pile(14*3, 256<<10, plain),
		"500 distinct b closed by an end tag in a cell": popped(500, 64<<10, func(i int) string { return boldID(i) + "<table><tr><td></b></td></tr></table>" }),
		"500 distinct b closed past nine nested blocks": popped(500, 64<<10, func(i int) string {
			return boldID(i) + strings.Repeat("<div>", 9) + "x</b>" + strings.Repeat("</div>", 9)
		}),
		"500 distinct self-closing b":                     pile(500, 64<<10, func(i int) string { return fmt.Sprintf(`<b id="%d"/>`, i) }),
		"500 distinct b hidden in svg style":              pile(1, 64<<10, func(int) string { return "<svg><style>" + pile(500, 0, boldID) + "</style></svg>" }),
		"svg left open through foreignObject, then style": "<svg><foreignObject><div></foreignObject></svg></div></foreignObject><style>" + pile(500, 64<<10, boldID),
		"svg CDATA hiding end tags":                       pile(500, 64<<10, func(i int) string { return boldID(i) + "<svg><![CDATA[ > </svg></b> ]]>" }),
		"a link of 2,000 attributes past an svg a": pile(1, 64<<10, func(int) string {
			return linkPastForeignA(manyAttrs("a", 2000), "svg")
		}),
		"a link of 2,000 attributes past a math a": pile(1, 64<<10, func(int) string {
			return linkPastForeignA(manyAttrs("a", 2000), "math")
		}),
		"a share link of 20 attributes around an svg icon's a, 1 MiB": pile(1, 1<<20, func(int) string {
			return manyAttrs(`a href="https://example.com/share"`, 19) + `<svg viewBox="0 0 24 24"><title>Share</title>` +
				`<a href="#icon"><path d="M0 0h24v24H0z"/></a></svg></p>`
		}),
	}
}

// ordinaryBodies are shapes real feeds carry, sloppy ones included; none of
// them may be flagged.
func ordinaryBodies() map[string]string {
	article := `<p>An <strong>important</strong> story with <em>emphasis</em>, <a href="https://example.com/a" title="A" rel="nofollow">a link</a>
and <code>code()</code>.</p><figure><img src="https://example.com/i.jpg" alt="i"><figcaption><i>Caption</i></figcaption></figure>
<blockquote><p>Quoted <b>bold</b> text.</p></blockquote><ul><li>one<li>two <b>bold<li>three</b></ul>
<iframe src="https://example.com/embed"></iframe>`
	return map[string]string{
		"article":                     article,
		"article repeated to 512 KiB": strings.Repeat(article, (512<<10)/len(article)),
		"unclosed p and li":           `<p>one<p>two <b>bold<p>three</b><ul><li>a<li>b<li>c</ul>`,
		"formatting in table cells": `<table><tr><td><b>x</b><td><i>y<td><font color="red">z</table>` +
			strings.Repeat(`<p>after the table</p>`, 100),
		"identical fonts never closed": strings.Repeat(`<font face="Arial" size="2">text `, 200),
		"word-pasted bold":             strings.Repeat(`<b style="mso-bidi-font-weight:normal"><span lang="ES">Texto</span></b> `, 300),
		"svg icon then a script": `<a href="https://example.com/"><svg viewBox="0 0 24 24"><title>Share</title><desc>icon</desc>` +
			`<style>.a{fill:#fff}</style><path class="a" d="M0 0h24v24H0z"/><g><circle r="2"/></g></svg>Share</a>` +
			`<script>for (var i = 0; i<n; i++) { if (a<b) document.write("</div>"); }</script><p><b>after</b></p>`,
		"svg with CDATA style": `<svg><style type="text/css"><![CDATA[ .st0{fill:#e00} a<b ]]></style><path class="st0" d="M0 0"/></svg><p>text</p>`,
		"math":                 `<p><math><mi>x</mi><mo>=</mo><mfrac><mn>1</mn><mn>2</mn></mfrac></math> and <em>more</em></p>`,
		"unclosed links":       strings.Repeat(`<a href="https://example.com/x">link `, 50) + "<p>end</p>",
	}
}

// TestAmplifiesFlagsTheRepros pins D110's guard on each measured shape and
// on the ways around a plain count D94 R6 found: self-closing tags, an end
// tag a table cell keeps from its element, one past the adoption agency's
// rounds, markup the parser reads inside svg raw text, and the rest.
func TestAmplifiesFlagsTheRepros(t *testing.T) {
	for name, src := range hostileBodies() {
		if !Amplifies(src) {
			t.Errorf("%s: Amplifies = false, want true", name)
		}
	}
}

// TestAmplifiesPassesOrdinaryHTML: the shapes real feeds carry stay below
// both limits, inline svg and its raw text included.
func TestAmplifiesPassesOrdinaryHTML(t *testing.T) {
	for name, src := range ordinaryBodies() {
		if v := scanTree(strings.NewReader(src), len(src)); v.reason != "" {
			t.Errorf("%s: flagged (%s; %d active, clones %d of %d bytes)", name, v.reason, v.active, v.clones, len(src))
		}
	}
}

// linearAlloc is the most a guarded parse of a flagged body may allocate per
// byte: the tokenizer's own attribute bookkeeping is most of it on a tag
// dense with attributes.
const linearAlloc = 32

// TestMarkupInRawText: inside svg or math the parser reads a raw-text
// element's body as markup, so anything a tag, comment or declaration could
// start with is refused there; a '<' before anything else is text either way,
// and so is a CDATA section closed inside the body.
func TestMarkupInRawText(t *testing.T) {
	for body, want := range map[string]bool{
		"a < b":                    false,
		"for (i=0; i<10; i++)":     false,
		"x <":                      false,
		".a{fill:#fff}":            false,
		"<![CDATA[ a<b ]]> x":      false,
		"a<b":                      true,
		"</div>":                   true,
		"<!-- x":                   true,
		"<?xml":                    true,
		"<!x>":                     true,
		"<![CDATA[ a<b ]]> <b>":    true,
		"<![CDATA[ never closed <": true,
	} {
		if got := markupInRawText([]byte(body)); got != want {
			t.Errorf("markupInRawText(%q) = %v, want %v", body, got, want)
		}
	}
}

// allocated is how many bytes fn allocates.
func allocated(fn func()) uint64 {
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	fn()
	runtime.ReadMemStats(&after)
	return after.TotalAlloc - before.TotalAlloc
}

// TestParseBodyFragmentRefusesAmplifyingContent: the write path's one parse
// refuses a flagged body before building any tree, at a cost linear in the
// body (D110).
func TestParseBodyFragmentRefusesAmplifyingContent(t *testing.T) {
	for name, src := range hostileBodies() {
		var err error
		got := allocated(func() { _, err = ParseBodyFragment(src) })
		if !errors.Is(err, ErrAmplifies) {
			t.Errorf("%s: err = %v, want ErrAmplifies", name, err)
		}
		if bound := linearAlloc * uint64(len(src)); !raceEnabled && got > bound {
			t.Errorf("%s: allocated %d bytes from %d, want at most %d", name, got, len(src), bound)
		}
	}
	for name, src := range ordinaryBodies() {
		if _, err := ParseBodyFragment(src); err != nil {
			t.Errorf("%s: err = %v, want a parse", name, err)
		}
	}
}

// TestSessionBoundsAmplifyingContent drives the two measured repros through a
// content session and a DOM step, the fetch pipeline's parse: the session
// leaves them untouched, and the allocation stays linear in the body.
func TestSessionBoundsAmplifyingContent(t *testing.T) {
	bodies := hostileBodies()
	for _, name := range []string{"500 distinct b over p blocks, 64 KiB", "500 font colors, 32 KiB"} {
		src := bodies[name]
		item := &RawItem{Content: src}
		untrack := compiled(t, "#untrack")[0]
		var err error
		got := allocated(func() {
			sess := NewSession(item)
			err = sess.Process(context.Background(), untrack)
			sess.Close()
		})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if item.Content != src {
			t.Errorf("%s: content changed", name)
		}
		if bound := linearAlloc * uint64(len(src)); !raceEnabled && got > bound {
			t.Errorf("%s: allocated %d bytes from %d, want at most %d", name, got, len(src), bound)
		}
	}
}

// cheapFlagged is content Amplifies refuses outright (markup in an svg's raw
// text) whose parse costs next to nothing: a session that parses it ran no
// scan over it.
const cheapFlagged = `<svg><style><b>x</b></style></svg><p>after</p>`

// TestCheckedSessionScansOnce pins the guard's one scan of an item's content
// (D110): NewCheckedSession scans the content and records exactly the string
// that passed, DOM() parses that string without scanning it again, and every
// other string is scanned at its parse: content a step rewrote after the
// check, and whatever replaced content that failed it (processItem's Defuse,
// whose second copy is never re-checked).
func TestCheckedSessionScansOnce(t *testing.T) {
	if !Amplifies(cheapFlagged) {
		t.Fatal("cheapFlagged no longer flags: pick another")
	}

	t.Run("a checked, unchanged body skips the second scan", func(t *testing.T) {
		i := &RawItem{Content: `<p>an <b>ordinary</b> body</p>`}
		s, passed := NewCheckedSession(i)
		if !passed || !s.hasChecked || s.checked != i.Content {
			t.Fatalf("NewCheckedSession = passed %v, recorded %v %q; want the content recorded", passed, s.hasChecked, s.checked)
		}
		if body := s.DOM(); body == nil || body.FirstChild == nil {
			t.Fatal("the checked body did not parse")
		}
		// DOM() trusts the record: planted on a string the scan refuses, the
		// parse still happens, so no scan ran over the recorded string.
		planted := &RawItem{Content: cheapFlagged}
		s = NewSession(planted)
		s.checked, s.hasChecked = cheapFlagged, true
		if s.DOM() == nil {
			t.Fatal("DOM() scanned the string the session recorded as checked")
		}
	})

	t.Run("content a step changed after the check is scanned", func(t *testing.T) {
		registerStep(t, "#flagit", func(Params) (Processor, error) {
			return func(_ context.Context, i *RawItem) error {
				i.Content = cheapFlagged
				return nil
			}, nil
		})
		var seen []*html.Node
		probe(t, "#before", &seen, nil)
		probe(t, "#after", &seen, nil)
		i := &RawItem{Content: `<p>ordinary</p>`}
		s, passed := NewCheckedSession(i)
		if !passed {
			t.Fatal("ordinary content failed the check")
		}
		defer s.Close()
		runAll(t, s, "#before", "#flagit", "#after")
		if len(seen) != 1 {
			t.Fatalf("%d DOM steps ran, want #before alone: the rewritten content was parsed unscanned", len(seen))
		}
		if i.Content != cheapFlagged {
			t.Errorf("content = %q, want the step's rewrite untouched", i.Content)
		}
	})

	t.Run("the content replacing a failed check is scanned", func(t *testing.T) {
		i := &RawItem{Content: cheapFlagged}
		s, passed := NewCheckedSession(i)
		if passed || s.hasChecked {
			t.Fatalf("NewCheckedSession = passed %v, recorded %v; want a flagged content refused and nothing recorded", passed, s.hasChecked)
		}
		// A replacement that still flags, as Defuse's unchecked second copy
		// could, is refused at its parse, and so is the original string.
		for _, content := range []string{cheapFlagged + " ", cheapFlagged} {
			i.Content = content
			if s.DOM() != nil {
				t.Errorf("DOM() parsed %q unscanned", content)
			}
		}
		// The defused copy itself parses (scanned and passed).
		i.Content = Defuse(cheapFlagged)
		if s.DOM() == nil {
			t.Errorf("the defused copy %q did not parse", i.Content)
		}
	})
}

// TestDefuseYieldsContentTheGuardPasses: a defused body passes, keeps its
// text and its links' hrefs, and defusing it again changes nothing.
func TestDefuseYieldsContentTheGuardPasses(t *testing.T) {
	for name, src := range hostileBodies() {
		out := Defuse(src)
		if Amplifies(out) {
			t.Errorf("%s: Defuse's copy still amplifies", name)
		}
		if again := Defuse(out); again != out {
			t.Errorf("%s: Defuse is not idempotent", name)
		}
		if strings.Count(out, "p>x") != strings.Count(src, "p>x") {
			t.Errorf("%s: Defuse lost text", name)
		}
	}
	got := Defuse(`<!DOCTYPE html><p><b id="1">bold</b> <a href="https://example.com/a?b=1&amp;c=2" class="x" title="t">link</a> a < b<!-- note --><br/></p>`)
	want := `<!DOCTYPE html><p>bold <a href="https://example.com/a?b=1&amp;c=2">link</a> a &lt; b<br/></p>`
	if got != want {
		t.Errorf("Defuse = %q\nwant      %q", got, want)
	}
}

// TestDefuseDropsLinksWhenTheyAloneAmplify: links a table cell each keeps
// from closing the one before flag the first copy, so the second drops them,
// their text kept.
func TestDefuseDropsLinksWhenTheyAloneAmplify(t *testing.T) {
	src := pile(40, 16<<10, func(i int) string { return fmt.Sprintf(`<a href="/%d">%d<table><tr><td>`, i, i) })
	if !Amplifies(defuse(src, true)) {
		t.Fatal("the fixture's links no longer flag the first copy")
	}
	out := Defuse(src)
	if strings.Contains(out, "<a") {
		t.Errorf("Defuse kept links: %.200q", out)
	}
	if Amplifies(out) {
		t.Error("Defuse's copy still amplifies")
	}
}

// formattingUnits is what the formatting elements of nodes weigh in
// scanTree's units, one plus the attributes each; HTML ones only, as the
// parser's list holds.
func formattingUnits(nodes []*html.Node) int64 {
	var w int64
	for _, n := range nodes {
		for d := range descend(n) {
			if d.Type == html.ElementNode && d.Namespace == "" && formattingElement(d.DataAtom) {
				w += 1 + int64(len(d.Attr))
			}
		}
	}
	return w
}

// writtenUnits is what content's formatting start tags weigh in the same
// units: everything of its tree's formatting elements but the parser's
// clones, which every tag made one element at most.
func writtenUnits(content string) int64 {
	var w int64
	z := html.NewTokenizer(strings.NewReader(content))
	for {
		switch z.Next() {
		case html.ErrorToken:
			return w
		case html.StartTagToken, html.SelfClosingTagToken:
			if tok := z.Token(); formattingElement(tok.DataAtom) {
				w += 1 + int64(len(tok.Attr))
			}
		}
	}
}

// checkCharged fails t when content, which the guard passes, is refused by
// ParseBodyFragment or parses into more clones than scanTree charged it: its
// tree's formatting elements weigh more than the tags it wrote plus the
// charge. A tag the parser ignores hides as many clones, so the check can
// miss, never cry wolf.
func checkCharged(t *testing.T, what, content string) {
	t.Helper()
	nodes, err := ParseBodyFragment(content)
	switch {
	case errors.Is(err, ErrAmplifies):
		t.Fatalf("%s the guard passes was refused: %q", what, content)
	case err != nil:
		return // past the parser's 512 open elements: no tree
	}
	v := scanTree(strings.NewReader(content), len(content))
	if clones := formattingUnits(nodes) - writtenUnits(content); clones > v.clones {
		t.Fatalf("%s parsed into %d clone units, %d charged (%d active at most):\n%q",
			what, clones, v.clones, v.active, content)
	}
}

// checkBlockCharged fails t when one <p> block after markup makes the parser
// clone more than half what scanTree charges the block. The block's two
// tokens are each charged the weight the scan holds active, the most one
// reconstruction can clone, and the block reconstructs once: a block that
// clones more holds an element the scan stopped counting while the parser
// keeps it active, which checkCharged's totals miss whenever the markup
// charged enough besides. The fourth block is the one measured, the first
// ones having settled whatever markup left open.
func checkBlockCharged(t *testing.T, markup string) {
	t.Helper()
	var units, charge [2]int64
	for i, blocks := range []int{3, 4} {
		src := markup + strings.Repeat("<p>x", blocks)
		v := scanTree(strings.NewReader(src), len(src))
		if v.reason != "" {
			return // the guard refuses it: no tree
		}
		nodes, err := ParseBodyFragment(src)
		if err != nil {
			return // past the parser's 512 open elements: no tree
		}
		units[i], charge[i] = formattingUnits(nodes), v.clones
	}
	if clones, charged := units[1]-units[0], charge[1]-charge[0]; 2*clones > charged {
		t.Fatalf("a <p> block after markup cloned %d units, %d charged:\n%q", clones, charged, markup)
	}
}

// chargeTokens are the pieces TestScanTreeChargesEveryClone strings together:
// the formatting elements with and without attributes, many of them for the
// clones to outweigh the tokens, the end tags the parser may not honour, and
// the tables, cells, markers, svg and math integration points, raw text and
// CDATA scanTree models, and the a elements svg and math read as their own.
// %d takes a small number, so families repeat.
var chargeTokens = []string{
	"<b>", "</b>", "<b id=%d>", "<i class=%d>", "</i>", "<a href=%d>", "</a>", "<nobr>", "</nobr>",
	"<a href=%d x0 x1 x2 x3 x4 x5 x6 x7 x8 x9 x10 x11 x12 x13 x14 x15 x16 x17 x18 x19>",
	"<b id=%d x0 x1 x2 x3 x4 x5 x6 x7 x8 x9 x10 x11 x12 x13 x14 x15 x16 x17 x18 x19>",
	"<svg><a>", "<math><a>", "<svg><a></a></svg>", "<math><a></a></math>",
	"<font color=%d>", "</font>", "<s>", "</s>", "<u id=%d>", "</u>", "<em>", "</em>", "<strong>",
	"</strong>", "<code>", "</code>", "<tt>", "<small>", "<big>", "<strike>", "<b/>",
	"<p>", "</p>", "x", " ", "<div>", "</div>", "<p/>", "<div/>", "<h1>", "</h1>", "<li>", "<ul>",
	"</ul>", "<dd>", "<dt>", "<pre>", "<listing>", "<button>", "</button>", "<form>", "</form>",
	"<span>", "</span>", "<br>", "</br>", "<img>", "<image>", "<input>",
	"<table>", "</table>", "<tr>", "</tr>", "<td>", "</td>", "<th>", "<caption>", "</caption>",
	"<col>", "<colgroup>", "<tbody>", "<thead>", "<template>", "</template>", "<object>",
	"</object>", "<applet>", "</applet>", "<marquee>", "</marquee>", "<select>", "</select>",
	"<option>", "<svg>", "</svg>", "<svg/>", "<math>", "</math>", "<foreignObject>",
	"</foreignObject>", "<desc>", "</desc>", "<mi>", "</mi>", "<mtext>",
	"<annotation-xml encoding=text/html>", "</annotation-xml>", "<style>", "</style>", "<title>",
	"</title>", "<script>", "</script>", "<textarea>", "</textarea>", "<xmp>", "</xmp>",
	"<noscript>", "</noscript>", "<plaintext>", "<![CDATA[", "]]>", "<!--", "-->", "</html>",
	"<body>", "</body>", "<frameset>",
}

// TestScanTreeChargesEveryClone strings random pieces of tricky markup
// together and holds every result the guard passes to checkCharged, the
// parser never cloning more than scanTree charged, and every result to
// checkBlockCharged, a <p> block after it never cloning more than the weight
// the scan holds active. A random sweep of 1.5M such bodies found the parser
// spending at most half the charge, and no block cloning past the weight.
func TestScanTreeChargesEveryClone(t *testing.T) {
	// A link a table cell's marker hid from the one inside it is active
	// again once the cell closes: its clones are charged.
	checkCharged(t, "a link behind a closed cell",
		pile(1, 4<<10, func(int) string {
			return `<a href="/1" x1 x2 x3 x4 x5 x6 x7 x8><table><tr><td><a href="/2"></a></td></tr></table>`
		}))
	// An a inside svg or math is that element's own, not the end of the
	// link before it, which stays active: its clones are charged.
	for _, root := range []string{"svg", "math"} {
		link := func(int) string { return linkPastForeignA(manyAttrs("a", 40), root) }
		checkCharged(t, "a link past an a in "+root, pile(1, 2<<10, link))
		checkBlockCharged(t, pile(1, 0, link))
	}
	r := rand.New(rand.NewPCG(7, 17)) //nolint:gosec // G404: a fixed seed, a reproducible sweep
	for range 20000 {
		var b strings.Builder
		for range 10 + r.IntN(300) {
			tok := chargeTokens[r.IntN(len(chargeTokens))]
			if strings.Contains(tok, "%d") {
				tok = fmt.Sprintf(tok, r.IntN(20))
			}
			b.WriteString(tok)
		}
		src := b.String()
		if !Amplifies(src) {
			checkCharged(t, "markup", src)
		}
		checkBlockCharged(t, src)
	}
}
