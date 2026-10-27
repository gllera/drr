// D184: tests for the dedup: key, its paths and the key an answer
// makes.
package aitx

import (
	"strings"
	"testing"
)

// dedupSpec is dealsSpec with a top-level brand field and a second list, so
// the paths can name a top-level field, a list's field and another list.
func dedupSpec(dedup string) string {
	return `prompt: |
  Find the offers in the post.
fields:
  brand: text?
  offers:
    list:
      product: text
      price: text?
      link: link?
      image: image?
      steps_in_original: bool
  extras:
    list:
      name: text
template: |
  {{range .offers}}<section data-drr="card"><p data-drr="product">{{.product}}</p></section>{{end}}
` + dedup
}

func TestParseDedupPaths(t *testing.T) {
	for _, c := range []struct {
		dedup string
		want  string
	}{
		{"dedup: [offers.product, offers.price]\n", "offers.product,offers.price"},
		{"dedup: [brand]\n", "brand"},
		{"dedup: [brand, offers.price, offers.steps_in_original, offers.link, offers.image]\n", "brand,offers.price,offers.steps_in_original,offers.link,offers.image"},
		{"dedup:\n  - extras.name\n", "extras.name"},
	} {
		tr, err := Parse("deals", []byte(dedupSpec(c.dedup)))
		if err != nil {
			t.Errorf("%q: %v", c.dedup, err)
			continue
		}
		var got []string
		for _, p := range tr.dedup {
			got = append(got, p.String())
		}
		if strings.Join(got, ",") != c.want {
			t.Errorf("%q: paths %v, want %s", c.dedup, got, c.want)
		}
	}
	if tr, err := Parse("deals", []byte(dedupSpec(""))); err != nil || tr.dedup != nil {
		t.Errorf("no dedup: = %v, %v; want no paths", tr, err)
	}
}

func TestParseDedupRejects(t *testing.T) {
	for _, c := range []struct {
		name, dedup, want string
	}{
		{"unknown top field", "dedup: [nope]\n", `no field "nope" is declared`},
		{"unknown list field", "dedup: [offers.nope]\n", `the offers list declares no field "nope"`},
		{"a list", "dedup: [offers]\n", "names a list, not a scalar field"},
		{"a scalar as a list", "dedup: [brand.x]\n", `field "brand" is not a list`},
		{"a nested path", "dedup: [offers.product.x]\n", "lists do not nest"},
		{"two lists", "dedup: [offers.product, extras.name]\n", "two lists, offers and extras"},
		{"a path twice", "dedup: [offers.price, offers.price]\n", `"offers.price" is given twice`},
		{"empty", "dedup: []\n", "non-empty list"},
		{"a mapping", "dedup: {offers: price}\n", "non-empty list"},
		{"a scalar", "dedup: offers.price\n", "non-empty list"},
		{"a non-text path", "dedup: [[offers.price]]\n", "each path is text"},
		{"a number", "dedup: [1]\n", "each path is text"},
	} {
		_, err := Parse("deals", []byte(dedupSpec(c.dedup)))
		if err == nil || !strings.Contains(err.Error(), c.want) || !strings.Contains(err.Error(), `transform "deals"`) {
			t.Errorf("%s: err = %v, want one naming the transform and %q", c.name, err, c.want)
		}
	}
}

// Only a rewrite takes dedup: (D184); the use's key may come
// before or after it.
func TestParseDedupOnlyOnRewrite(t *testing.T) {
	summary := `use: summary
prompt: Summarize.
fields:
  lead: text
template: '<p data-drr="lead">{{.lead}}</p>'
dedup: [lead]
`
	if _, err := Parse("summary", []byte(summary)); err == nil || !strings.Contains(err.Error(), "only a rewrite transform takes one, not use: summary") {
		t.Errorf("summary: err = %v", err)
	}
	digest := `dedup: [headline]
use: digest
prompt: Write the edition.
fields:
  headline: text
template: '<p>{{.headline}}</p>'
`
	if _, err := Parse("digest", []byte(digest)); err == nil || !strings.Contains(err.Error(), "not use: digest") {
		t.Errorf("digest: err = %v", err)
	}
	if _, err := Parse("deals", []byte("use: rewrite\n"+dedupSpec("dedup: [offers.product]\n"))); err != nil {
		t.Errorf("use: rewrite: %v", err)
	}
}

// A price's cents ignore its currency (every deal feed is in euros): one
// price in euros, in dollars or with no sign reads as the same cents.
func TestPriceCents(t *testing.T) {
	for _, c := range []struct {
		in   string
		want int64
	}{
		{"44,99 €", 4499}, {"44.99€", 4499}, {"44,99", 4499}, {"€44.99", 4499}, {"44,99 €", 4499},
		{"  44,99 EUR ", 4499}, {"44.99 euros", 4499}, {"Euro 44", 4400}, {"$ 44.99", 4499},
		{"44.99 $", 4499}, {"44.99 USD", 4499}, {"£44.99", 4499}, {"44 gbp", 4400},
		{"1.299 €", 129900}, {"1299,00 €", 129900}, {"1.299,00", 129900}, {"1,299.00", 129900},
		{"1299", 129900}, {"1.299.999", 129999900}, {"1.299.999,5", 129999950}, {"1,5", 150},
		{"0,99", 99}, {"007", 700}, {"1,500", 150000},
	} {
		got, ok := priceCents(c.in)
		if !ok || got != c.want {
			t.Errorf("priceCents(%q) = %d, %v; want %d", c.in, got, ok, c.want)
		}
	}
	for _, in := range []string{
		"", "€", "eur", "Lamp", "-20%", "44,99 € (antes 59,99 €)", "desde 44,99 €", "1.2.34", "12.34.56",
		"1299.000", "1.2999", "12345,678", "1.299,999", ".99", "99.", "1,,99", "1.299.99", "1,299,99",
		"44,99 €€", "€ 44,99 EUR", "1 299 €", "9999999999999999", "2x1", "44,99 $ USD",
	} {
		if got, ok := priceCents(in); ok {
			t.Errorf("priceCents(%q) = %d, want no price", in, got)
		}
	}
}

func TestKeyValue(t *testing.T) {
	for _, c := range []struct {
		in   any
		want string
	}{
		{"Lámpara LED", "lamparaled"},
		{"lampara-led", "lamparaled"},
		{"  ΣΟΦΟΣ ", "σοφοσ"},
		{"44,99 €", "#4499"},
		{"44.99 $", "#4499"}, // the currency is ignored
		{"44,99", "#4499"},
		{"12-99", "1299"}, // not a price: its digits, never a price's "#…"
		{"—", ""},
		{"", ""},
		{true, "true"},
		{false, "false"},
		{nil, ""},
		{3.0, ""}, // never a checked value: no key from it
	} {
		if got := keyValue(c.in); got != c.want {
			t.Errorf("keyValue(%#v) = %q, want %q", c.in, got, c.want)
		}
	}
}

// keyOf applies answer under spec and returns the card's key.
func keyOf(t *testing.T, name, spec, answer string) *int64 {
	t.Helper()
	tr, err := Parse(name, []byte(spec))
	if err != nil {
		t.Fatal(err)
	}
	card, keep, err := tr.Apply(dealsDoc(t), []byte(answer))
	if err != nil {
		t.Fatalf("apply %s: %v", answer, err)
	}
	if keep {
		return nil
	}
	return card.DedupKey
}

// The key is the transform's name and the paths' normalized values: the
// price forms of one price (its currency ignored) and the folds of one
// product agree, another price, product or transform name does not, and an
// answer with no one deal (a null value, several offers, a kept article, a
// value with no letter or digit) has no key.
func TestDedupKey(t *testing.T) {
	spec := dedupSpec("dedup: [offers.product, offers.price]\n")
	answer := func(product, price string) string {
		return `{"keep":false,"brand":null,"offers":[{"product":` + product + `,"price":` + price +
			`,"link":null,"image":null,"steps_in_original":false}],"extras":[]}`
	}
	base := keyOf(t, "deals", spec, answer(`"Lámpara LED"`, `"44,99 €"`))
	if base == nil {
		t.Fatal("one offer with a product and a price made no key")
	}
	for _, same := range [][2]string{
		{`"lampara led"`, `"44.99€"`},
		{`"LÁMPARA-LED"`, `"44,99"`},
		{`"lampara led"`, `"44.99 $"`}, // the currency is ignored
		{`" Lampara  LED "`, `"€ 44.99"`},
	} {
		if k := keyOf(t, "deals", spec, answer(same[0], same[1])); k == nil || *k != *base {
			t.Errorf("%s at %s: key %v, want %d", same[0], same[1], k, *base)
		}
	}
	for _, other := range [][2]string{
		{`"Lámpara LED"`, `"45,99 €"`},
		{`"Lámpara LED 2"`, `"44,99 €"`},
	} {
		if k := keyOf(t, "deals", spec, answer(other[0], other[1])); k == nil || *k == *base {
			t.Errorf("%s at %s: key %v, want another key than %d", other[0], other[1], k, *base)
		}
	}
	if k := keyOf(t, "offers", spec, answer(`"Lámpara LED"`, `"44,99 €"`)); k == nil || *k == *base {
		t.Errorf("another transform's key %v, want another key than %d", k, *base)
	}
	big := keyOf(t, "deals", spec, answer(`"Lámpara LED"`, `"1.299 €"`))
	if k := keyOf(t, "deals", spec, answer(`"Lámpara LED"`, `"1299,00 €"`)); big == nil || k == nil || *k != *big {
		t.Errorf("1.299 € and 1299,00 €: keys %v and %v, want one", big, k)
	}

	two := `{"keep":false,"brand":null,"offers":[` +
		`{"product":"A","price":"1 €","link":null,"image":null,"steps_in_original":false},` +
		`{"product":"B","price":"2 €","link":null,"image":null,"steps_in_original":false}],"extras":[]}`
	for name, a := range map[string]string{
		"a null price":   answer(`"Lámpara LED"`, `null`),
		"a blank price":  answer(`"Lámpara LED"`, `"—"`),
		"several offers": two,
		"kept":           `{"keep":true,"brand":null,"offers":[],"extras":[]}`,
	} {
		if k := keyOf(t, "deals", spec, a); k != nil {
			t.Errorf("%s: key %d, want none", name, *k)
		}
	}
	if k := keyOf(t, "deals", dedupSpec(""), answer(`"Lámpara LED"`, `"44,99 €"`)); k != nil {
		t.Errorf("no dedup: key %d, want none", *k)
	}

	// A top-level path reads the answer's own field; a bool and an
	// image's URL are values like any other.
	top := dedupSpec("dedup: [brand, offers.steps_in_original, offers.image]\n")
	withBrand := `{"keep":false,"brand":"Acme","offers":[{"product":"A","price":null,"link":null,"image":"i1","steps_in_original":true}],"extras":[]}`
	if k := keyOf(t, "deals", top, withBrand); k == nil {
		t.Error("a brand, a bool and an image made no key")
	}
	if k := keyOf(t, "deals", top, strings.Replace(withBrand, `"Acme"`, "null", 1)); k != nil {
		t.Errorf("a null brand: key %d, want none", *k)
	}
}
