// D140: tests for Apply.
package aitx

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"drr/internal/jsonx"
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
	d, err := Compact("Luz LED por 10,83€", dealHTML, 10000, false)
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
		t.Fatalf("got %+v keep=%v err=%v", got, keep, err)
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
				t.Fatalf("got %+v keep=%v err=%v, want reason %s", got, keep, err, c.reason)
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
	d, _ := Compact("t", "<p>x</p>", 1000, false)
	if _, _, err := tr.Apply(d, []byte(`{"keep":false,"name":null,"note":null}`)); reason(err) != "bad-answer" {
		t.Fatalf("err = %v, want bad-answer", err)
	}
	if got, _, err := tr.Apply(d, []byte(`{"keep":false,"name":"n","note":null}`)); err != nil || got.Content != "<p>n</p>" {
		t.Fatalf("got %+v err=%v", got, err)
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
	d, err := Compact("Cafetera por sólo 10,83€ (-38%)", "<p>Ahora 27,96\u00a0€ en Amazon y 12,5\u202f€ y <b>11,00</b>  €</p><p><span>\u221247%</span> y \u201310 €</p>", 1000, false)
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
	d, err := Compact("Luz LED por 10,83€", "<p>10,83€ y 5,00€</p>", 1000, false)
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

// D156: a code value must be in the article with its whitespace
// exact, after NFC; only line endings are forgiven (\r\n and \r read as \n),
// no-break spaces (read as spaces on both sides), and the line breaks around
// the value, which Compact drops around a block.
// It is never folded as a verbatim value is: "rm -rf / tmp/x" is another
// command. A verbatim field beside it keeps D143's loose check.
func TestApplyCodeExact(t *testing.T) {
	tr, err := Parse("s", []byte(`use: summary
prompt: p
fields:
  cmd: code
  quote: verbatim?
  steps:
    list:
      step: text
      code: code?
template: '<pre>{{.cmd}}</pre>{{range .steps}}{{.step}}{{end}}'
`))
	if err != nil {
		t.Fatal(err)
	}
	const body = "<p>Run this:</p><pre>rm -rf /tmp/x\nif x:\n    y()\n</pre><p>Ten  euros \u2014 ok</p><pre>caf\u00e9\tbar</pre>"
	keepPre, err := Compact("Clean up", body, 0, true)
	if err != nil {
		t.Fatal(err)
	}
	collapsed, err := Compact("Clean up", body, 0, false)
	if err != nil {
		t.Fatal(err)
	}
	crlf, err := Compact("Clean up", "<pre>if x:\r\n    y()\r\n</pre>", 0, true)
	if err != nil {
		t.Fatal(err)
	}
	nbsp, err := Compact("Install", "<pre>&nbsp;&nbsp;npm install\n&#8239;go\u00a0build</pre>", 0, true)
	if err != nil {
		t.Fatal(err)
	}
	applyCard := func(d *Doc, cmd, quote any, steps []any) (Card, error) {
		answer, err := jsonx.Marshal(map[string]any{"keep": false, "cmd": cmd, "quote": quote, "steps": steps})
		if err != nil {
			t.Fatal(err)
		}
		card, _, err := tr.Apply(d, answer)
		return card, err
	}
	apply := func(d *Doc, cmd, quote any, steps []any) error {
		_, err := applyCard(d, cmd, quote, steps)
		return err
	}
	for _, c := range []struct {
		name string
		doc  *Doc
		cmd  string
		ok   bool
	}{
		{"exact", keepPre, "rm -rf /tmp/x", true},
		{"exact, collapsed doc", collapsed, "rm -rf /tmp/x", true},
		{"space moved", keepPre, "rm -rf / tmp/x", false},
		{"space moved, collapsed doc", collapsed, "rm -rf / tmp/x", false},
		{"space doubled", keepPre, "rm  -rf /tmp/x", false},
		{"spaces dropped", keepPre, "rm-rf/tmp/x", false},
		{"trailing space", keepPre, "rm -rf /tmp/x ", false},
		{"dash not folded", keepPre, "rm \u2014rf /tmp/x", false},
		{"lines", keepPre, "if x:\n    y()", true},
		{"crlf value", keepPre, "if x:\r\n    y()", true},
		{"cr value", keepPre, "if x:\r    y()", true},
		{"crlf article", crlf, "if x:\n    y()", true},
		{"indent changed", keepPre, "if x:\n  y()", false},
		{"trailing line break, block ends the article", crlf, "if x:\n    y()\n", true},
		{"line breaks around", keepPre, "\r\nif x:\r\n    y()\r\n\n", true},
		{"leading break, indent kept", keepPre, "\n    y()", true},
		{"blank line inserted", keepPre, "if x:\n\n    y()", false},
		{"trailing space", keepPre, "if x:\n    y() \n", false},
		{"lines collapsed", keepPre, "if x: y()", false},
		{"lines collapsed, collapsed doc", collapsed, "if x: y()", true},
		{"tab", keepPre, "caf\u00e9\tbar", true},
		{"tab as space", keepPre, "caf\u00e9 bar", false},
		{"NFD", keepPre, "cafe\u0301\tbar", true},
		// U+00A0 and U+202F are spaces on either side; other whitespace
		// stays exact.
		{"no-break spaces in the article", nbsp, "  npm install", true},
		{"no-break spaces in both", nbsp, "\u00a0\u00a0npm install", true},
		{"no-break spaces in the value", nbsp, "\u202fgo\u00a0build", true},
		{"space doubled, no-break article", nbsp, "npm  install", false},
		{"tab for a no-break space", nbsp, "\tnpm install", false},
		{"empty", keepPre, "", false},
		{"blank", keepPre, " \n ", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			err := apply(c.doc, c.cmd, nil, []any{})
			if c.ok && err != nil || !c.ok && reason(err) != "verbatim" {
				t.Fatalf("code %q: err = %v, want ok=%v", c.cmd, err, c.ok)
			}
		})
	}
	// The template gets the value without the line breaks around it.
	if card, err := applyCard(keepPre, "if x:\r\n    y()\r\n", nil, []any{}); err != nil || card.Content != "<pre>if x:\n    y()</pre>" {
		t.Fatalf("card %+v err %v, want the code without its trailing line break", card, err)
	}
	// In a list, an optional code that fails is dropped, not the step or
	// the summary (the AI-transforms design §4.3).
	t.Run("in a list", func(t *testing.T) {
		step := func(code any) []any { return []any{map[string]any{"step": "s", "code": code}} }
		if card, err := applyCard(keepPre, "rm -rf /tmp/x", nil, step("if x:\n    y()")); err != nil || card.Dropped != 0 {
			t.Fatalf("card %+v err %v", card, err)
		}
		if card, err := applyCard(keepPre, "rm -rf /tmp/x", nil, step(nil)); err != nil || card.Dropped != 0 {
			t.Fatalf("a null optional code: card %+v err %v", card, err)
		}
		card, err := applyCard(keepPre, "rm -rf /tmp/x", nil, step("if x: y()"))
		if err != nil || card.Dropped != 1 || card.Content != "<pre>rm -rf /tmp/x</pre>s" {
			t.Fatalf("a code not in the article: card %+v err %v, want the step kept without it", card, err)
		}
	})
	// D143 stays for verbatim: whitespace ignored, dashes folded.
	for _, quote := range []string{"Ten euros - ok", "Teneuros\u2014ok", "rm -rf / tmp/x"} {
		if err := apply(keepPre, "rm -rf /tmp/x", quote, []any{}); err != nil {
			t.Errorf("verbatim %q: %v", quote, err)
		}
	}
	err = apply(keepPre, "rm -rf / tmp/x", nil, []any{})
	if err == nil || !strings.Contains(err.Error(), `field "cmd"`) || !strings.Contains(err.Error(), `"rm -rf / tmp/x"`) {
		t.Fatalf("the failure names neither the field nor the value: %v", err)
	}
}

// dropSpec is a summary's shape (the AI-transforms design §4.3) with a checked value of every
// kind, optional and required, at the top and in lists; %s is its use.
const dropSpec = `use: %s
prompt: p
fields:
  lead: text
  source: verbatim
  quote: verbatim?
  image: image?
  figures:
    list:
      label: text
      value: verbatim
  steps:
    list:
      step: text
      code: code?
  links:
    list:
      link: link
      note: verbatim?
template: |
  <p>{{.lead}}</p><cite>{{.source}}</cite>{{with .quote}}<q>{{.}}</q>{{end}}{{with .image}}<img src="{{.}}">{{end}}{{range .figures}}<dt>{{.label}}</dt><dd>{{.value}}</dd>{{end}}{{range .steps}}<li>{{.step}}{{with .code}}<pre>{{.}}</pre>{{end}}</li>{{end}}{{range .links}}<a href="{{.link}}">{{with .note}}{{.}}{{end}}</a>{{end}}
`

const dropBody = `<p>Five steps, 5 minutes, 8 euros.</p><p>"Fast and cheap", says the author.</p><img src="https://example.com/p.png" alt="photo"><pre>make build</pre><p><a href="https://example.com/a">docs</a></p>`

// dropAnswer is an answer whose every value passes its check.
func dropAnswer() map[string]any {
	return map[string]any{
		"keep": false, "lead": "Five steps in five minutes.", "source": "says the author",
		"quote": "Fast and cheap", "image": "i1",
		"figures": []any{map[string]any{"label": "Time", "value": "5 minutes"}},
		"steps":   []any{map[string]any{"step": "Build", "code": "make build"}},
		"links":   []any{map[string]any{"link": "l1", "note": "docs"}},
	}
}

// D156 (the AI-transforms design §4.3): a summary drops a value whose link, image,
// verbatim or code check fails, not the summary: an optional value is
// nulled, a required one takes its list item with it, and Dropped counts
// each. A required top-level value that fails, or an empty lead, is no
// summary; a wrong shape fails the answer. A rewrite fails the whole
// answer on any of them, as D140 has it.
func TestApplySummaryDropsFailingValues(t *testing.T) {
	parse := func(use string) *Transform {
		spec := fmt.Sprintf(dropSpec, use)
		if use == "rewrite" { // a code field is a summary's: the rewrite's is verbatim
			spec = strings.Replace(spec, "code: code?", "code: verbatim?", 1)
		}
		tr, err := Parse("t", []byte(spec))
		if err != nil {
			t.Fatal(err)
		}
		return tr
	}
	summary, rewrite := parse("summary"), parse("rewrite")
	d, err := Compact("T", dropBody, 0, true)
	if err != nil {
		t.Fatal(err)
	}
	apply := func(tr *Transform, a map[string]any) (Card, error) {
		b, err := jsonx.Marshal(a)
		if err != nil {
			t.Fatal(err)
		}
		card, keep, err := tr.Apply(d, b)
		if keep {
			t.Fatal("kept")
		}
		return card, err
	}
	with := func(k string, v any) map[string]any {
		a := dropAnswer()
		a[k] = v
		return a
	}
	if card, err := apply(summary, dropAnswer()); err != nil || card.Dropped != 0 {
		t.Fatalf("a clean answer: card %+v err %v", card, err)
	}

	for _, c := range []struct {
		name    string
		answer  map[string]any
		lacks   string // what the summary's card no longer shows
		rewrite string // the rewrite's failure
	}{
		{"optional top verbatim", with("quote", "Slow and dear"), "<q>", "verbatim"},
		{"optional top image", with("image", "i9"), "<img", "unknown-id"},
		{"required item verbatim", with("figures", []any{
			map[string]any{"label": "Time", "value": "5 minutes"},
			map[string]any{"label": "Steps", "value": "cinco"},
		}), "Steps", "verbatim"},
		{"every item dropped", with("figures", []any{map[string]any{"label": "Cost", "value": "8 €"}}), "<dt>", "verbatim"},
		{"optional item code", with("steps", []any{map[string]any{"step": "Build", "code": "make test"}}), "<pre>", "verbatim"},
		{"required item link", with("links", []any{map[string]any{"link": "l7", "note": "docs"}}), "<a", "unknown-id"},
		{"optional item verbatim", with("links", []any{map[string]any{"link": "l1", "note": "nope"}}), ">docs<", "verbatim"},
	} {
		t.Run(c.name, func(t *testing.T) {
			card, err := apply(summary, c.answer)
			if err != nil || card.Dropped != 1 || card.Content == "" || strings.Contains(card.Content, c.lacks) {
				t.Fatalf("summary: card %+v err %v, want one value dropped and no %q", card, err, c.lacks)
			}
			if card, err := apply(rewrite, c.answer); reason(err) != c.rewrite || card != (Card{}) {
				t.Fatalf("rewrite: card %+v err %v, want the failure %s", card, err, c.rewrite)
			}
		})
	}

	// Every drop at once: each counts one.
	a := dropAnswer()
	a["quote"], a["image"] = "Slow and dear", "i9"
	a["figures"] = []any{
		map[string]any{"label": "Time", "value": "5 minutes"},
		map[string]any{"label": "Cost", "value": "8 €"},
		map[string]any{"label": "Steps", "value": "cinco"},
	}
	a["steps"] = []any{map[string]any{"step": "Build", "code": "make  build"}, map[string]any{"step": "Run", "code": "make build\n"}}
	a["links"] = []any{
		map[string]any{"link": "l1", "note": "docs"},
		map[string]any{"link": "l7", "note": nil},
		map[string]any{"link": "l1", "note": "nope"},
	}
	card, err := apply(summary, a)
	want := `<p>Five steps in five minutes.</p><cite>says the author</cite><dt>Time</dt><dd>5 minutes</dd>` +
		`<li>Build</li><li>Run<pre>make build</pre></li><a href="https://example.com/a">docs</a><a href="https://example.com/a"></a>`
	if err != nil || card.Dropped != 7 || card.Content != want {
		t.Fatalf("card %+v err %v\nwant %q with 7 dropped", card, err, want)
	}

	for _, c := range []struct {
		name   string
		answer map[string]any
		want   string // the summary's failure
	}{
		{"required top verbatim", with("source", "says the editor"), "verbatim"},
		{"empty lead", with("lead", ""), "empty"},
		{"blank lead", with("lead", " \n "), "empty"},
		{"item value not text", with("figures", []any{map[string]any{"label": "Time", "value": 5}}), "bad-answer"},
		{"item value null", with("figures", []any{map[string]any{"label": "Time", "value": nil}}), "bad-answer"},
		{"item member missing", with("figures", []any{map[string]any{"label": "Time"}}), "bad-answer"},
		{"shape fails after a drop", with("links", []any{
			map[string]any{"link": "l7", "note": nil},
			map[string]any{"link": "l1", "note": 3},
		}), "bad-answer"},
		{"top value not text", with("quote", 5), "bad-answer"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if card, err := apply(summary, c.answer); reason(err) != c.want || card != (Card{}) {
				t.Fatalf("summary: card %+v err %v, want the failure %s", card, err, c.want)
			}
		})
	}
	// An empty lead is the summary's rule only: a rewrite renders it.
	if card, err := apply(rewrite, with("lead", "")); err != nil || !strings.HasPrefix(card.Content, "<p></p>") {
		t.Fatalf("rewrite with an empty text: card %+v err %v", card, err)
	}
	if _, err := apply(summary, with("lead", "")); err == nil || !strings.Contains(err.Error(), `field "lead" is empty`) {
		t.Fatalf("the empty-lead failure does not name the field: %v", err)
	}
}

// D156 (D157, emptiness on text): emptiness is judged on text. A
// summary's list item whose required text is empty or blank is dropped and
// counted, as an empty lead is no summary, so the card never shows an empty
// bullet; an optional text may be empty, and a rewrite renders an empty text as
// D140 does.
func TestApplySummaryDropsBlankItems(t *testing.T) {
	const spec = `use: %s
prompt: p
fields:
  lead: text
  points:
    list:
      point: text
      note: text?
template: '<p>{{.lead}}</p>{{with .points}}<ul>{{range .}}<li>{{.point}}{{with .note}} ({{.}}){{end}}</li>{{end}}</ul>{{end}}'
`
	answer, err := jsonx.Marshal(map[string]any{"keep": false, "lead": "Cheap.", "points": []any{
		map[string]any{"point": "", "note": nil},
		map[string]any{"point": "Price 9.99", "note": ""},
		map[string]any{"point": " \n ", "note": "x"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	d, err := Compact("T", "<p>Price 9.99</p>", 0, true)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		use, want string
		dropped   int
	}{
		{"summary", "<p>Cheap.</p><ul><li>Price 9.99</li></ul>", 2},
		{"rewrite", "<p>Cheap.</p><ul><li></li><li>Price 9.99</li><li> \n  (x)</li></ul>", 0},
	} {
		tr, err := Parse("t", fmt.Appendf(nil, spec, c.use))
		if err != nil {
			t.Fatal(err)
		}
		if card, _, err := tr.Apply(d, answer); err != nil || card.Content != c.want || card.Dropped != c.dropped {
			t.Errorf("%s: card %+v err %v\nwant %q with %d dropped", c.use, card, err, c.want, c.dropped)
		}
	}
}

// keepSpec is the summary example's shape in SELF-HOSTING.md.
const keepSpec = `use: %s
prompt: p
fields:
  lead: text
  points:
    list:
      point: text
  image: image?
template: |
  <p>{{.lead}}</p>{{range .points}}<li>{{.point}}</li>{{end}}
`

func keepTransform(t *testing.T, use string) *Transform {
	t.Helper()
	tr, err := Parse("t", []byte(fmt.Sprintf(keepSpec, use)))
	if err != nil {
		t.Fatal(err)
	}
	return tr
}

// D158: a summary answer with keep true and a written lead is a
// summary.
func TestApplySummaryKeepWithLeadIsSummary(t *testing.T) {
	d, err := Compact("T", "<p>Body.</p>", 0, true)
	if err != nil {
		t.Fatal(err)
	}
	card, keep, err := keepTransform(t, "summary").Apply(d, []byte(`{"keep":true,"lead":"Main finding.","points":[{"point":"A."}],"image":null}`))
	if err != nil || keep {
		t.Fatalf("keep=%v err=%v", keep, err)
	}
	if !strings.Contains(card.Content, "Main finding.") {
		t.Fatalf("content %q", card.Content)
	}
}

func TestApplySummaryKeepWithoutLeadKeeps(t *testing.T) {
	d, err := Compact("T", "<p>Body.</p>", 0, true)
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range []string{
		`{"keep":true,"lead":null,"points":[],"image":null}`,
		`{"keep":true,"lead":"  ","points":[],"image":null}`,
	} {
		if _, keep, err := keepTransform(t, "summary").Apply(d, []byte(a)); err != nil || !keep {
			t.Errorf("%s: keep=%v err=%v", a, keep, err)
		}
	}
}

func TestApplyRewriteKeepUnchanged(t *testing.T) {
	d, err := Compact("T", "<p>Body.</p>", 0, false)
	if err != nil {
		t.Fatal(err)
	}
	_, keep, err := keepTransform(t, "rewrite").Apply(d, []byte(`{"keep":true,"lead":"Main finding.","points":[{"point":"A."}],"image":null}`))
	if err != nil || !keep {
		t.Fatalf("keep=%v err=%v", keep, err)
	}
}
