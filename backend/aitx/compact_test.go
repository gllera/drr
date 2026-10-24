// D140: tests for Compact.
package aitx

import (
	"errors"
	"strings"
	"testing"
)

const dealHTML = `<h2>Oferta</h2><p>Antes <s>17,59€</s> ahora <b>10,83€</b> <a href="https://example.com/b">Ver</a></p><ul><li>uno</li></ul><img src="https://example.com/p.webp" alt="foto"><script>x</script>`

func TestCompactFormat(t *testing.T) {
	d, err := Compact("Luz LED por 10,83€", dealHTML, 10000)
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
<img src="https://example.com/p.png"><img src="https://example.com/p.png" alt="b"><img src="https://example.com/q.png">`, 10000)
	if err != nil {
		t.Fatal(err)
	}
	want := "t\n\n[x](l1) [y](l1) [link](l1) mail [z](l2)\n[image i1: ][image i1: b][image i2: ]"
	if d.Text != want {
		t.Fatalf("Text = %q\nwant   %q", d.Text, want)
	}
}

func TestCompactDropsAndNests(t *testing.T) {
	d, err := Compact("t", `<div>a<svg><svg>n</svg>still</svg>b<input value="v"><form>f</form>c</div><p>x<a href="https://example.com/u">one<br>two</a>`, 10000)
	if err != nil {
		t.Fatal(err)
	}
	if want := "t\n\nabc\nx[one two](l1)"; d.Text != want {
		t.Fatalf("Text = %q, want %q", d.Text, want)
	}
}

func TestCompactTooLarge(t *testing.T) {
	body := "<p>" + strings.Repeat("palabra ", 100) + "</p>"
	if _, err := Compact("t", body, 100); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("err = %v, want ErrTooLarge", err)
	}
	if _, err := Compact("t", body, 10000); err != nil {
		t.Fatal(err)
	}
}
