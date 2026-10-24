// D140: tests for Apply.
package aitx

import (
	"errors"
	"strings"
	"testing"
)

func deals(t *testing.T) *Transform {
	t.Helper()
	tr, err := Parse("deals", []byte(dealsSpec))
	if err != nil {
		t.Fatal(err)
	}
	return tr
}

func dealsDoc(t *testing.T) *Doc {
	t.Helper()
	d, err := Compact("Luz LED por 10,83€", dealHTML, 10000)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// offer builds an answer with one offer, the price and link replaceable.
func offer(price, link string) string {
	return `{"keep":false,"offers":[{"product":"Luz LED","image":"i1","price":` + price +
		`,"old_price":"17,59€","discount":null,"store":"Amazon","link":` + link +
		`,"where":null,"steps_in_original":false}]}`
}

func TestApplyRewrites(t *testing.T) {
	answer := `{"keep":false,"offers":[{"product":"Luz LED","image":"i1","price":"10,83€","old_price":"17,59€","discount":null,"store":"Amazon","link":"l1","where":null,"steps_in_original":false}]}`
	card, keep, err := deals(t).Apply(dealsDoc(t), []byte(answer))
	if err != nil || keep {
		t.Fatalf("keep=%v err=%v", keep, err)
	}
	got := card.Content
	for _, want := range []string{`href="https://example.com/b"`, `src="https://example.com/p.webp"`, `10,83€`, `-38%`, `Comprar en Amazon`} {
		if !strings.Contains(got, want) {
			t.Errorf("content lacks %q:\n%s", want, got)
		}
	}
}

func TestApplyKeep(t *testing.T) {
	got, keep, err := deals(t).Apply(dealsDoc(t), []byte(`{"keep":true,"offers":[]}`))
	if err != nil || !keep || got != (Card{}) {
		t.Fatalf("got %q keep=%v err=%v", got, keep, err)
	}
	if _, keep, err := deals(t).Apply(dealsDoc(t), []byte(`{"keep":true,"offers":[{"price":"junk"}]}`)); err != nil || !keep {
		t.Fatalf("junk values with keep: keep=%v err=%v", keep, err)
	}
	if _, keep, err := deals(t).Apply(dealsDoc(t), []byte(`{"keep":true,"offers":null}`)); err != nil || !keep {
		t.Fatalf("null list with keep: keep=%v err=%v", keep, err)
	}
}

func reason(err error) string {
	var f *Failure
	if errors.As(err, &f) {
		return f.Reason
	}
	return "not a *Failure: " + err.Error()
}

func TestApplyEmptyRenderKeeps(t *testing.T) {
	_, keep, err := deals(t).Apply(dealsDoc(t), []byte(`{"keep":false,"offers":[]}`))
	if keep || reason(err) != "empty" {
		t.Fatalf("keep=%v err=%v, want failure empty", keep, err)
	}
}

func TestApplyRejects(t *testing.T) {
	cases := []struct{ name, answer, reason string }{
		{"not json", `nope`, "bad-answer"},
		{"not an object", `[]`, "bad-answer"},
		{"missing keep", `{"offers":[]}`, "bad-answer"},
		{"keep not bool", `{"keep":"no","offers":[]}`, "bad-answer"},
		{"extra member", `{"keep":false,"offers":[],"x":1}`, "bad-answer"},
		{"missing field", `{"keep":false}`, "bad-answer"},
		{"list not array", `{"keep":false,"offers":{}}`, "bad-answer"},
		{"null list not keep", `{"keep":false,"offers":null}`, "bad-answer"},
		{"required item field null", `{"keep":false,"offers":[{"product":null,"image":"i1","price":"10,83€","old_price":null,"discount":null,"store":null,"link":null,"where":null,"steps_in_original":false}]}`, "bad-answer"},
		{"item extra member", `{"keep":false,"offers":[{"product":"a","price":"10,83€","old_price":null,"discount":null,"store":null,"link":null,"where":null,"steps_in_original":false}]}`, "bad-answer"},
		{"bool as text", `{"keep":false,"offers":[{"product":"a","image":null,"price":"10,83€","old_price":null,"discount":null,"store":null,"link":null,"where":null,"steps_in_original":"no"}]}`, "bad-answer"},
		{"unknown link id", offer(`"10,83€"`, `"l9"`), "unknown-id"},
		{"link is a URL", offer(`"10,83€"`, `"https://evil.example.com"`), "unknown-id"},
		{"image id of the wrong kind", strings.Replace(offer(`"10,83€"`, `"l1"`), `"i1"`, `"l1"`, 1), "unknown-id"},
		{"id negative link", offer(`"10,83€"`, `"l-1"`), "unknown-id"},
		{"id negative image", strings.Replace(offer(`"10,83€"`, `"l1"`), `"i1"`, `"i-1"`, 1), "unknown-id"},
		{"id plus", offer(`"10,83€"`, `"l+1"`), "unknown-id"},
		{"id space", offer(`"10,83€"`, `"l 1"`), "unknown-id"},
		{"id decimal", offer(`"10,83€"`, `"l1.0"`), "unknown-id"},
		{"empty verbatim", offer(`""`, `"l1"`), "verbatim"},
		{"blank verbatim", offer(`"   "`, `"l1"`), "verbatim"},
		{"id zero", offer(`"10,83€"`, `"l0"`), "unknown-id"},
		{"id padded", offer(`"10,83€"`, `"l01"`), "unknown-id"},
		{"price not in doc", offer(`"9,99€"`, `"l1"`), "verbatim"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, keep, err := deals(t).Apply(dealsDoc(t), []byte(c.answer))
			if got != (Card{}) || keep || reason(err) != c.reason {
				t.Fatalf("got %q keep=%v err=%v, want reason %s", got, keep, err, c.reason)
			}
		})
	}
}

// A verbatim value the article does not hold is quoted in the failure, which
// a WARN carries, cut to 200 runes (D140): the model's text is unbounded.
func TestVerbatimFailureClipsTheValue(t *testing.T) {
	long := strings.Repeat("é", 1000)
	_, _, err := deals(t).Apply(dealsDoc(t), []byte(offer(`"`+long+`"`, `"l1"`)))
	if reason(err) != "verbatim" {
		t.Fatalf("err = %v, want verbatim", err)
	}
	msg := err.Error()
	if !strings.Contains(msg, strings.Repeat("é", 200)+"…") || strings.Contains(msg, strings.Repeat("é", 201)) {
		t.Fatalf("the failure quotes %d runes of the value, want 200 and an ellipsis: %s", strings.Count(msg, "é"), msg)
	}
	_, _, err = deals(t).Apply(dealsDoc(t), []byte(offer(`"9,99€"`, `"l1"`)))
	if !strings.Contains(err.Error(), `"9,99€" is not in the article`) {
		t.Fatalf("a short value is quoted whole: %v", err)
	}
}

func TestRequiredTopLevelFieldNullWhenNotKept(t *testing.T) {
	tr, err := Parse("t", []byte("prompt: p\nfields:\n  name: text\n  note: text?\ntemplate: '<p>{{.name}}{{with .note}}{{.}}{{end}}</p>'\n"))
	if err != nil {
		t.Fatal(err)
	}
	d, _ := Compact("t", "<p>x</p>", 1000)
	if _, _, err := tr.Apply(d, []byte(`{"keep":false,"name":null,"note":null}`)); reason(err) != "bad-answer" {
		t.Fatalf("err = %v, want bad-answer", err)
	}
	if got, _, err := tr.Apply(d, []byte(`{"keep":false,"name":"n","note":null}`)); err != nil || got.Content != "<p>n</p>" {
		t.Fatalf("got %q err=%v", got, err)
	}
	if _, keep, err := tr.Apply(d, []byte(`{"keep":true,"name":null,"note":null}`)); err != nil || !keep {
		t.Fatalf("keep=%v err=%v", keep, err)
	}
}

// The comparison ignores whitespace and reads every dash as a hyphen
// (D143): the model wrote "-47%" for an article's "−47%" (U+2212) and
// "72,99€" for its "72,99 €", and lost the whole card over one character.
func TestVerbatimMatchesTitleAndNormalisesSpaces(t *testing.T) {
	tr, err := Parse("v", []byte("prompt: p\nfields:\n  price: verbatim\n  shop: verbatim?\ntemplate: '<p>{{.price}}</p>'\n"))
	if err != nil {
		t.Fatal(err)
	}
	d, err := Compact("Cafetera por sólo 10,83€ (-38%)", "<p>Ahora 27,96\u00a0€ en Amazon y 12,5\u202f€ y <b>11,00</b>  €</p><p><span>\u221247%</span> y \u201310 €</p>", 1000)
	if err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		price string
		ok    bool
	}{
		{"10,83€", true},       // only in the title
		{"27,96 €", true},      // plain space in the answer, no-break space in the doc
		{"27,96\u00a0€", true}, // same as the doc
		{"12,5 €", true},       // narrow no-break space in the doc
		{"27,96€", true},       // no space at all in the answer
		{"amazon", false},      // case is kept
		{"Amazon", true},
		{"11,00 €", true},   // whitespace inside a line collapses
		{"-47%", true},      // hyphen in the answer, minus sign in the doc
		{"\u221238%", true}, // minus sign in the answer, hyphen in the doc
		{"\u201447%", true}, // em dash in the answer
		{"-10 €", true},     // en dash in the doc
		{"-48%", false},
		{"+47%", false},   // a plus is not a dash
		{"\u00a0", false}, // nothing but whitespace
	}
	for _, c := range cases {
		_, _, err := tr.Apply(d, []byte(`{"keep":false,"price":"`+c.price+`","shop":null}`))
		if c.ok && err != nil || !c.ok && reason(err) != "verbatim" {
			t.Errorf("price %q: err = %v, want ok=%v", c.price, err, c.ok)
		}
	}
}

// A transform's optional title template renders the article's new title
// from the checked answer (D151): plain text, its whitespace folded
// to one line, and empty, which keeps the article's own title, when it
// renders nothing or more than maxTitleRunes runes. Without one, or when the
// model keeps the article, the card has no title.
func TestApplyTitle(t *testing.T) {
	tr, err := Parse("t", []byte(`prompt: p
fields:
  offers:
    list:
      product: text
      price: verbatim
template: '{{range .offers}}<p>{{.product}}</p>{{end}}'
title: '{{if eq (len .offers) 1}}{{(index .offers 0).product}}{{end}}'
`))
	if err != nil {
		t.Fatal(err)
	}
	d, err := Compact("Luz LED por 10,83€", "<p>10,83€ y 5,00€</p>", 1000)
	if err != nil {
		t.Fatal(err)
	}
	one := func(product string) string {
		return `{"keep":false,"offers":[{"product":"` + product + `","price":"10,83€"}]}`
	}
	cases := []struct{ name, answer, title string }{
		{"one offer", one("Luz LED"), "Luz LED"},
		{"two offers", `{"keep":false,"offers":[{"product":"A","price":"10,83€"},{"product":"B","price":"5,00€"}]}`, ""},
		{"whitespace folded", one(`  Luz\n LED\t E27 `), "Luz LED E27"},
		{"plain text", one(`Tom & Jerry <3>`), "Tom & Jerry <3>"},
		{"at the cap", one(strings.Repeat("é", 200)), strings.Repeat("é", 200)},
		{"over the cap", one(strings.Repeat("é", 201)), ""},
		{"only whitespace", one(" "), ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			card, keep, err := tr.Apply(d, []byte(c.answer))
			if err != nil || keep || card.Content == "" {
				t.Fatalf("card %+v keep=%v err=%v", card, keep, err)
			}
			if card.Title != c.title {
				t.Fatalf("title = %q, want %q", card.Title, c.title)
			}
		})
	}
	if card, keep, err := tr.Apply(d, []byte(`{"keep":true,"offers":[]}`)); err != nil || !keep || card.Title != "" {
		t.Fatalf("keep: card %+v keep=%v err=%v", card, keep, err)
	}
	card, _, err := deals(t).Apply(dealsDoc(t), []byte(offer(`"10,83€"`, `"l1"`)))
	if err != nil || card.Content == "" || card.Title != "" {
		t.Fatalf("no title template: card %+v err=%v", card, err)
	}
}

func TestFailureUnwrap(t *testing.T) {
	_, _, err := deals(t).Apply(dealsDoc(t), []byte(`nope`))
	var f *Failure
	if !errors.As(err, &f) || f.Unwrap() == nil || !strings.Contains(err.Error(), "bad-answer") {
		t.Fatalf("err = %v", err)
	}
}
