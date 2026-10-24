// D140: tests for the template helper and rendering.
package aitx

import (
	"strings"
	"testing"
)

func TestPct(t *testing.T) {
	cases := []struct {
		price, old any
		want       string
	}{
		{"10,83€", "17,59€", "-38%"},
		{"12.2€", "15€", "-19%"},
		{"1.299,00 €", "1.599,00 €", "-19%"},
		{"27,96 €", "68,00 €", "-59%"},
		{"399€", "439€", "-9%"},
		{"1.299€", "1.599€", "-19%"},
		{"10€", nil, ""},
		{"10€", "9€", ""},
		{"abc", "10€", ""},
		{nil, nil, ""},
	}
	for _, c := range cases {
		if got := pct(c.price, c.old); got != c.want {
			t.Errorf("pct(%v, %v) = %q, want %q", c.price, c.old, got, c.want)
		}
	}
}

func TestRenderEscapesModelText(t *testing.T) {
	tr, err := Parse("e", []byte(`prompt: p
fields:
  title: text
  link: link
template: '<p data-drr="product">{{.title}}</p><a href="{{.link}}">x</a>'
`))
	if err != nil {
		t.Fatal(err)
	}
	out, err := tr.render(map[string]any{"title": "<script>alert(1)</script>", "link": "javascript:alert(1)"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "<script") || strings.Contains(out, "javascript:") {
		t.Fatalf("unescaped model text: %s", out)
	}
}

func TestRenderDeals(t *testing.T) {
	tr, err := Parse("deals", []byte(dealsSpec))
	if err != nil {
		t.Fatal(err)
	}
	out, err := tr.render(map[string]any{"offers": []any{map[string]any{
		"product": "Mouse", "image": nil, "price": "10,83€", "old_price": "17,59€",
		"discount": nil, "store": "Amazon", "link": "https://example.com/b", "where": nil,
		"steps_in_original": false,
	}}})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`data-drr="card"`, "-38%", "Comprar en Amazon", `href="https://example.com/b"`} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in %s", want, out)
		}
	}
}
