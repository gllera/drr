package mod

import (
	"reflect"
	"testing"
	"time"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

func TestWordsAcrossTableCellsAndLists(t *testing.T) {
	body := parseBodyHTML(`<table><tr><td>a</td><td>b</td></tr></table>`)
	if got := NodeText(body); got != "a b" || Words(got) != 2 {
		t.Fatalf("table: %q", got)
	}
	if bs := Blocks(body); len(bs) != 1 || bs[0].Text != "a b" {
		t.Fatalf("table block: %+v", bs)
	}
	if got := NodeText(parseBodyHTML(`<ul><li>x</li></ul>y`)); got != "x y" {
		t.Fatalf("list: %q", got)
	}
	// D174: an outer li whose nested li holds the text keeps its own run.
	if got, want := blockTexts(Blocks(parseBodyHTML(`<ul><li>x<ul><li>y</li></ul></li></ul>`))), []string{"x", "y"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("nested list: %q, want %q", got, want)
	}
}

func TestBlocksBrAndScriptAndAlt(t *testing.T) {
	bs := Blocks(parseBodyHTML(`<p>one<br>two<script>bad bad</script></p><p><img src="x.png"></p>`))
	if len(bs) != 2 || bs[0].Text != "one two" || Words(bs[0].Text) != 2 {
		t.Fatalf("br/script: %+v", bs)
	}
	if bs[1].Text != "" || !reflect.DeepEqual(bs[1].Images, []string{""}) {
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
	body := parseBodyHTML(`<div><p>a b</p><p>c</p></div><p>d <a href="https://ads.example.com/x"><img alt="Ad"></a></p>`)
	bs := Blocks(body)
	if got, want := blockTexts(bs), []string{"a b", "c", "d"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("texts = %q, want %q", got, want)
	}
	if !reflect.DeepEqual(bs[2].Images, []string{"Ad"}) || !reflect.DeepEqual(bs[2].Hosts, []string{"ads.example.com"}) {
		t.Fatalf("last block = %+v", bs[2])
	}
	if bs[0].Node == nil || bs[0].Node.Data != "p" {
		t.Fatalf("node = %+v", bs[0].Node)
	}
}

func TestBlocksLooseText(t *testing.T) {
	if got, want := blockTexts(Blocks(parseBodyHTML(`text<p>p</p>`))), []string{"text", "p"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
	// Text on both sides of a child block: each run is its own block, in order (D174).
	if got, want := blockTexts(Blocks(parseBodyHTML(`<div>x<p>y</p>z</div>`))), []string{"x", "y", "z"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
	// An inline wrapper around blocks is transparent; inline runs join.
	if got, want := blockTexts(Blocks(parseBodyHTML(`a <b>b</b> c<a href="/x"><div>d</div></a>`))), []string{"a b c", "d"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestBlocksHostsOnlyAbsolute(t *testing.T) {
	bs := Blocks(parseBodyHTML(`<p><a href="/rel">x</a><a href="https://h.example.com:8080/p">y</a><a href="http://[bad">z</a></p>`))
	if len(bs) != 1 || !reflect.DeepEqual(bs[0].Hosts, []string{"h.example.com"}) {
		t.Fatalf("got %+v", bs)
	}
}

func TestBlocksEmptyAndNil(t *testing.T) {
	if got := Blocks(nil); len(got) != 0 {
		t.Fatalf("nil: %v", got)
	}
	if got := Blocks(parseBodyHTML(`<div><p> </p></div><p></p>`)); len(got) != 0 {
		t.Fatalf("empty: %v", got)
	}
}

func TestWords(t *testing.T) {
	if got := Words("  one two\nthree "); got != 3 {
		t.Fatalf("got %d", got)
	}
}

func TestNodeTextSkipsScript(t *testing.T) {
	body := parseBodyHTML(`<p>a</p><script>x y z</script><style>q</style><noscript>n</noscript><p>b <i>c</i></p>`)
	if got, want := NodeText(body), "a b c"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	if got := Words(NodeText(body)); got != 3 {
		t.Fatalf("words %d", got)
	}
}
