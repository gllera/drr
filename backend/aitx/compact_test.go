// D140: tests for Compact.
package aitx

import (
	"errors"
	"strings"
	"testing"

	"drr/internal/jsonx"
)

const dealHTML = `<h2>Oferta</h2><p>Antes <s>17,59€</s> ahora <b>10,83€</b> <a href="https://example.com/b">Ver</a></p><ul><li>uno</li></ul><img src="https://example.com/p.webp" alt="foto"><script>x</script>`

func TestCompactFormat(t *testing.T) {
	d, err := Compact("Luz LED por 10,83€", dealHTML, 10000, false)
	if err != nil {
		t.Fatal(err)
	}
	want := "Luz LED por 10,83€\n\n## Oferta\nAntes 17,59€ ahora 10,83€ [Ver](l1)\n- uno\n[image i1: foto]"
	if d.Text != want {
		t.Fatalf("Text = %q\nwant   %q", d.Text, want)
	}
}

func TestCompactDedupesURLs(t *testing.T) {
	d, err := Compact("t", `<p><a href="https://example.com/a">x</a> <a href="https://example.com/a">y</a> <a href="https://example.com/a"></a>
<a href="mailto:a@example.com">mail</a> <a href="https://example.com/z">z</a></p>
<img src="https://example.com/p.png"><img src="https://example.com/p.png" alt="b"><img src="https://example.com/q.png">`, 10000, false)
	if err != nil {
		t.Fatal(err)
	}
	want := "t\n\n[x](l1) [y](l1) [link](l1) mail [z](l2)\n[image i1: ][image i1: b][image i2: ]"
	if d.Text != want {
		t.Fatalf("Text = %q\nwant   %q", d.Text, want)
	}
}

func TestCompactDropsAndNests(t *testing.T) {
	d, err := Compact("t", `<div>a<svg><svg>n</svg>still</svg>b<input value="v"><form>f</form>c</div><p>x<a href="https://example.com/u">one<br>two</a>`, 10000, false)
	if err != nil {
		t.Fatal(err)
	}
	if want := "t\n\nabc\nx[one two](l1)"; d.Text != want {
		t.Fatalf("Text = %q, want %q", d.Text, want)
	}
}

func TestCompactTooLarge(t *testing.T) {
	body := "<p>" + strings.Repeat("palabra ", 100) + "</p>"
	if _, err := Compact("t", body, 100, false); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("err = %v, want ErrTooLarge", err)
	}
	if _, err := Compact("t", body, 10000, false); err != nil {
		t.Fatal(err)
	}
}

// D156: compacting for a summary, a <pre> block keeps its lines and
// their indentation (line endings read as \n, trailing spaces and the blank
// lines around the block dropped), so the summarizer sees a code block as
// code; for a rewrite the output is byte for byte what it was (D140).
func TestCompactKeepsPre(t *testing.T) {
	const body = "<p>a  b</p><pre>if x:\n    y()\n</pre>"
	d, err := Compact("T", body, 0, true)
	if err != nil {
		t.Fatal(err)
	}
	if want := "T\n\na b\nif x:\n    y()"; d.Text != want {
		t.Fatalf("summary: Text = %q\nwant %q", d.Text, want)
	}
	d, err = Compact("T", body, 0, false)
	if err != nil {
		t.Fatal(err)
	}
	if want := "T\n\na b\nif x: y()"; d.Text != want {
		t.Fatalf("rewrite: Text = %q\nwant %q", d.Text, want)
	}

	for _, c := range []struct{ name, body, want string }{
		{"crlf and cr", "<pre>a\r\n  b\rc</pre>", "a\n  b\nc"},
		{"blank lines around, inner kept", "<pre>\n\n  a\n\n  b  \n   \n</pre>", "  a\n\n  b"},
		{"tabs kept", "<pre>\tx\t= 1</pre>", "\tx\t= 1"},
		// A no-break space is a space (D156): pages indent code with &nbsp;.
		{"no-break spaces", "<pre>&nbsp;&nbsp;npm install\n\u202fa\u00a0=\u00a01</pre>", "  npm install\n a = 1"},
		{"code inside pre", `<pre><code class="language-sh">rm -rf /tmp/x
ls  -l</code></pre>`, "rm -rf /tmp/x\nls  -l"},
		{"spans inside pre", "<pre><span>if</span> <b>x</b>:\n    <i>y</i>()</pre>", "if x:\n    y()"},
		{"br and line divs", "<pre><div>a</div><div>  b</div>c<br>d<br><br>e</pre>", "a\n  b\nc\nd\n\ne"},
		{"text around", "<p>one</p>x<pre>  k</pre>y<p>two</p>", "one\nx\n  k\ny\ntwo"},
		// A block inside a <pre> starts and ends a line, as a browser shows it.
		{"nested pre", "<pre>a\n<pre>  b</pre>\n  c</pre>", "a\n  b\n\n  c"},
		{"escaped cr", "<pre>a&#13;\n  b&#13;c</pre>", "a\n  b\nc"},
		{"unclosed pre", "<p>p</p><pre>  a\n    b", "p\n  a\n    b"},
		// A link inside the block is its text, as it is laid out, and an
		// image nothing (TestCompactPreIsTheArticlesCode).
		{"link inside pre", `<pre>see <a href="https://example.com/d">the  docs</a>
  done</pre>`, "see the  docs\n  done"},
		{"image inside pre", `<pre>  a<img src="https://example.com/p.png" alt="x">b</pre>`, "  ab"},
		{"script dropped", "<pre>a<script>b\n c</script>\n  d</pre>", "a\n  d"},
		{"empty pre", "<p>a</p><pre> \n </pre><p>b</p>", "a\nb"},
		{"heading after pre", "<pre>  a</pre><h2>H</h2>", "  a\n## H"},
		{"list item with pre", "<ul><li>step<pre>  a\n  b</pre></li></ul>", "- step\n  a\n  b"},
	} {
		t.Run(c.name, func(t *testing.T) {
			d, err := Compact("T", c.body, 0, true)
			if err != nil {
				t.Fatal(err)
			}
			if want := "T\n\n" + c.want; d.Text != want {
				t.Fatalf("Text = %q\nwant %q", d.Text, want)
			}
		})
	}
}

// D156: a <pre> block counts against the cap like any line.
func TestCompactKeepsPreTooLarge(t *testing.T) {
	body := "<pre>" + strings.Repeat("    x = 1\n", 50) + "</pre>"
	if _, err := Compact("t", body, 100, true); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("err = %v, want ErrTooLarge", err)
	}
	if _, err := Compact("t", body, 10000, true); err != nil {
		t.Fatal(err)
	}
}

// selfHostedHTML has one stored asset key among relative srcs that are not
// one.
const selfHostedHTML = `<p>x</p><img src="assets/ab/0123456789abcdef.webp" alt="pic">` +
	`<img src="assets/../drr.db" alt="a"><img src="/assets/ab/0123456789abcdef.webp" alt="b">` +
	`<img src="assets/ab/0123456789abcdeF.webp" alt="c"><img src="pic.png" alt="d">`

// D156: a fetch summarizes after its uploads, so a self-hosting
// feed's pictures are stored asset keys by then (engine.AssetKeyRe's
// grammar): compacting for a summary, such a src is an image id like a web
// URL, so a summary can show the article's own picture. Any other relative
// src is still left out.
func TestCompactSelfHostedImage(t *testing.T) {
	d, err := Compact("t", selfHostedHTML, 10000, true)
	if err != nil {
		t.Fatal(err)
	}
	if want := "t\n\nx\n[image i1: pic]"; d.Text != want {
		t.Fatalf("Text = %q, want %q", d.Text, want)
	}
	if len(d.images) != 1 || d.images[0] != "assets/ab/0123456789abcdef.webp" {
		t.Fatalf("images = %q, want the asset key", d.images)
	}
}

// D156: a rewrite (#ai) compacts as D140 did, byte for byte: an asset key is no
// image id there, so the article with a self-hosted picture reads as its text
// alone and names no image.
func TestCompactRewriteIgnoresAssetKeys(t *testing.T) {
	d, err := Compact("t", selfHostedHTML, 10000, false)
	if err != nil {
		t.Fatal(err)
	}
	if want := "t\n\nx"; d.Text != want {
		t.Fatalf("Text = %q, want D140's %q", d.Text, want)
	}
	if len(d.images) != 0 {
		t.Fatalf("images = %q, want none", d.images)
	}
}

// D156: inside a kept <pre> block a link is its text and an image is
// nothing, so the block the model reads and the code check reads is the
// article's code: godoc's and rustdoc's linked identifiers compact to
// "func Foo(x Bar)", never "func [Foo](l2)(x [Bar](l3))", and a code value
// that copies the code passes. A link outside the block keeps its id, and a
// rewrite compacts as D140 did (D156).
func TestCompactPreIsTheArticlesCode(t *testing.T) {
	const body = `<p>See <a href="https://example.com/doc">the docs</a>.</p>` +
		`<pre>func <a href="https://example.com/doc#Foo">Foo</a>(x <a href="https://example.com/doc#Bar">Bar</a>) {}` +
		`<img src="https://example.com/i.png" alt="pic"></pre>`
	d, err := Compact("T", body, 0, true)
	if err != nil {
		t.Fatal(err)
	}
	if want := "T\n\nSee [the docs](l1).\nfunc Foo(x Bar) {}"; d.Text != want {
		t.Fatalf("Text = %q\nwant %q", d.Text, want)
	}
	if len(d.links) != 1 || d.links[0] != "https://example.com/doc" || len(d.images) != 0 {
		t.Fatalf("links %q, images %q; want only the link outside the block", d.links, d.images)
	}
	tr, err := Parse("s", []byte("use: summary\nprompt: p\nfields:\n  lead: text\n  cmd: code?\ntemplate: '{{.lead}}{{.cmd}}'\n"))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		cmd     string
		dropped int
	}{{"func Foo(x Bar) {}", 0}, {"func [Foo](l2)(x [Bar](l3)) {}", 1}} {
		answer, err := jsonx.Marshal(map[string]any{"keep": false, "lead": "l", "cmd": c.cmd})
		if err != nil {
			t.Fatal(err)
		}
		if card, _, err := tr.Apply(d, answer); err != nil || card.Dropped != c.dropped {
			t.Errorf("code %q: card %+v err %v, want %d dropped", c.cmd, card, err, c.dropped)
		}
	}

	d, err = Compact("T", body, 0, false)
	if err != nil {
		t.Fatal(err)
	}
	if want := "T\n\nSee [the docs](l1).\nfunc [Foo](l2)(x [Bar](l3)) {}[image i1: pic]"; d.Text != want {
		t.Fatalf("rewrite: Text = %q\nwant D140's %q", d.Text, want)
	}
}
