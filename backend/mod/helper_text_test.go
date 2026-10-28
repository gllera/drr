package mod

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// subtreeText is the collapsed text of n's subtree, without script, style,
// noscript and template, as subtreeWords counts it: block elements, <br>,
// table parts and lists separate words.
func subtreeText(n *html.Node) string {
	var b strings.Builder
	writeText(&b, n)
	return strings.Join(strings.Fields(b.String()), " ")
}

func TestWordsAcrossTableCellsAndLists(t *testing.T) {
	body := ParseBodyHTML(`<table><tr><td>a</td><td>b</td></tr></table>`)
	if got := subtreeText(body); got != "a b" || Words(got) != 2 {
		t.Fatalf("table: %q", got)
	}
	if bs := Blocks(body); len(bs) != 1 || bs[0].Text != "a b" {
		t.Fatalf("table block: %+v", bs)
	}
	if got := subtreeText(ParseBodyHTML(`<ul><li>x</li></ul>y`)); got != "x y" {
		t.Fatalf("list: %q", got)
	}
	// D174: an outer li whose nested li holds the text keeps its own run.
	if got, want := blockTexts(Blocks(ParseBodyHTML(`<ul><li>x<ul><li>y</li></ul></li></ul>`))), []string{"x", "y"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("nested list: %q, want %q", got, want)
	}
}

func TestBlocksBrAndScriptAndAlt(t *testing.T) {
	bs := Blocks(ParseBodyHTML(`<p>one<br>two<script>bad bad</script></p><p><img src="x.png"></p>`))
	if len(bs) != 2 || bs[0].Text != "one two" || Words(bs[0].Text) != 2 {
		t.Fatalf("br/script: %+v", bs)
	}
	if bs[1].Text != "" || bs[1].Images != 1 {
		t.Fatalf("no alt: %+v", bs[1])
	}
}

func TestBlocksDeepNestingIsLinear(t *testing.T) {
	const depth = 5000
	// The HTML parser itself keeps at most 512 open elements (a 511-deep
	// nest of divs already parses to nothing), so the deep tree is built by
	// hand: Blocks must stay linear on any tree it is handed.
	body := newElem(atom.Body)
	cur := body
	for range depth {
		d := newElem(atom.Div)
		cur.AppendChild(d)
		cur = d
	}
	p := newElem(atom.P)
	p.AppendChild(&html.Node{Type: html.TextNode, Data: "deep text"})
	cur.AppendChild(p)
	start := time.Now()
	bs := Blocks(body)
	took := time.Since(start)
	if len(bs) != 1 || bs[0].Text != "deep text" || bs[0].Node.Data != "p" {
		t.Fatalf("got %d blocks", len(bs))
	}
	if took > time.Second {
		t.Fatalf("Blocks took %v on %d nested divs", took, depth)
	}
	t.Logf("depth %d: %v", depth, took)
}

func blockTexts(bs []Block) []string {
	out := []string{}
	for _, b := range bs {
		out = append(out, b.Text)
	}
	return out
}

func TestBlocksInnermost(t *testing.T) {
	body := ParseBodyHTML(`<div><p>a b</p><p>c</p></div><p>d <a href="https://ads.example.com/x"><img alt="Ad"></a></p>`)
	bs := Blocks(body)
	if got, want := blockTexts(bs), []string{"a b", "c", "d"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("texts = %q, want %q", got, want)
	}
	if bs[2].Images != 1 {
		t.Fatalf("last block = %+v", bs[2])
	}
	if bs[0].Node == nil || bs[0].Node.Data != "p" {
		t.Fatalf("node = %+v", bs[0].Node)
	}
}

func TestBlocksLooseText(t *testing.T) {
	if got, want := blockTexts(Blocks(ParseBodyHTML(`text<p>p</p>`))), []string{"text", "p"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
	// Text on both sides of a child block: each run is its own block, in order (D174).
	if got, want := blockTexts(Blocks(ParseBodyHTML(`<div>x<p>y</p>z</div>`))), []string{"x", "y", "z"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
	// An inline wrapper around blocks is transparent; inline runs join.
	if got, want := blockTexts(Blocks(ParseBodyHTML(`a <b>b</b> c<a href="/x"><div>d</div></a>`))), []string{"a b c", "d"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestBlocksEmptyAndNil(t *testing.T) {
	if got := Blocks(nil); len(got) != 0 {
		t.Fatalf("nil: %v", got)
	}
	if got := Blocks(ParseBodyHTML(`<div><p> </p></div><p></p>`)); len(got) != 0 {
		t.Fatalf("empty: %v", got)
	}
}

func TestWords(t *testing.T) {
	if got := Words("  one two\nthree "); got != 3 {
		t.Fatalf("got %d", got)
	}
}

func TestNodeTextSkipsScript(t *testing.T) {
	body := ParseBodyHTML(`<p>a</p><script>x y z</script><style>q</style><noscript>n</noscript><p>b <i>c</i></p>`)
	if got, want := subtreeText(body), "a b c"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	if got := subtreeWords(body); got != 3 {
		t.Fatalf("words %d", got)
	}
}
