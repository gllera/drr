// D140: tests for parsing a transform and building its schema.
package aitx

import (
	"reflect"
	"strings"
	"testing"

	"drr/internal/jsonx"
)

const dealsSpec = `prompt: |
  You turn one post from a Spanish deals blog into deal cards.
fields:
  offers:
    list:
      product: text
      image: image?
      price: verbatim
      old_price: verbatim?
      discount: verbatim?
      store: text?
      link: link?
      where: text?
      steps_in_original: bool
template: |
  {{range $i, $o := .offers}}{{if $i}}<hr data-drr="sep">{{end}}
  <section data-drr="card">
    {{with $o.image}}<img data-drr="photo" src="{{.}}" alt="">{{end}}
    <p data-drr="product">{{$o.product}}</p>
    <p data-drr="prices"><span data-drr="price">{{$o.price}}</span>
      {{with $o.old_price}}<s data-drr="old">{{.}}</s>{{end}}
      {{with (or $o.discount (pct $o.price $o.old_price))}}<span data-drr="discount">{{.}}</span>{{end}}</p>
    {{if $o.steps_in_original}}<p data-drr="note">(Los pasos están en el artículo original)</p>{{end}}
    {{with $o.where}}<p data-drr="where">{{.}}</p>{{end}}
    {{with $o.link}}<a data-drr="buy" href="{{.}}">Comprar{{with $o.store}} en {{.}}{{end}}</a>{{end}}
  </section>{{end}}
`

// schemaJSON normalises a schema through JSON so the comparison does not
// depend on the Go types the builder used.
func schemaJSON(t *testing.T, v any) any {
	t.Helper()
	b, err := jsonx.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var out any
	if err := jsonx.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func wantSchema(t *testing.T, want string, tr *Transform) {
	t.Helper()
	var w any
	if err := jsonx.Unmarshal([]byte(want), &w); err != nil {
		t.Fatal(err)
	}
	if got := schemaJSON(t, tr.Schema()); !reflect.DeepEqual(got, w) {
		gb, _ := jsonx.Marshal(got)
		t.Fatalf("schema\n got %s\nwant %s", gb, want)
	}
}

func TestParseDealsShapedSpec(t *testing.T) {
	tr, err := Parse("deals", []byte(dealsSpec))
	if err != nil {
		t.Fatal(err)
	}
	if len(tr.Fields) != 1 || tr.Fields[0].Name != "offers" || tr.Fields[0].Type != List {
		t.Fatalf("fields = %+v", tr.Fields)
	}
	var names []string
	for _, f := range tr.Fields[0].Items {
		names = append(names, f.Name)
	}
	if got := strings.Join(names, ","); got != "product,image,price,old_price,discount,store,link,where,steps_in_original" {
		t.Fatalf("item order = %s", got)
	}
	if !tr.Fields[0].Items[1].Optional || tr.Fields[0].Items[2].Optional {
		t.Fatalf("optional flags wrong: %+v", tr.Fields[0].Items)
	}
	wantSchema(t, `{"type":"object","additionalProperties":false,
	 "required":["keep","offers"],
	 "properties":{"keep":{"type":"boolean"},
	  "offers":{"type":"array","items":{"type":"object","additionalProperties":false,
	   "required":["product","image","price","old_price","discount","store","link","where","steps_in_original"],
	   "properties":{"product":{"type":"string"},"image":{"type":["string","null"]},
	    "price":{"type":"string"},"old_price":{"type":["string","null"]},
	    "discount":{"type":["string","null"]},"store":{"type":["string","null"]},
	    "link":{"type":["string","null"]},"where":{"type":["string","null"]},
	    "steps_in_original":{"type":"boolean"}}}}}}`, tr)
	if !strings.HasPrefix(tr.System(), systemPreamble) || !strings.HasSuffix(tr.System(), tr.Prompt) {
		t.Fatal("System is not preamble + prompt")
	}
}

func TestSchemaIsACopy(t *testing.T) {
	tr, err := Parse("x", []byte("prompt: p\nfields:\n  a: text\ntemplate: '{{.a}}'\n"))
	if err != nil {
		t.Fatal(err)
	}
	s := tr.Schema()
	s["required"].([]string)[0] = "mutated"
	delete(s["properties"].(map[string]any), "a")
	if !reflect.DeepEqual(schemaJSON(t, tr.Schema()), schemaJSON(t, buildSchema(tr.Fields))) {
		t.Fatal("Schema() shares state with the transform")
	}
}

func TestParseRejects(t *testing.T) {
	with := func(fields, tmpl string) string {
		return "prompt: p\nfields:\n" + fields + "template: '" + tmpl + "'\n"
	}
	var many strings.Builder
	for i := 0; i < 33; i++ {
		many.WriteString("  f" + strings.Repeat("a", i%3) + string(rune('a'+i/3)) + ": text\n")
	}
	cases := []struct{ name, spec, want string }{
		{"missing prompt", "fields:\n  a: text\ntemplate: x\n", `"prompt"`},
		{"extra key", "name: x\nprompt: p\nfields:\n  a: text\ntemplate: x\n", `"name"`},
		{"unknown type", with("  a: number\n", "x"), `"a"`},
		{"optional list", with("  a: list?\n", "x"), `"a"`},
		{"nested list", with("  a:\n    list:\n      b:\n        list:\n          c: text\n", "x"), `"b"`},
		{"keep", with("  keep: bool\n", "x"), `"keep"`},
		{"bad name", with("  Bad-Name: text\n", "x"), `"Bad-Name"`},
		{"33 fields", with(many.String(), "x"), "over the cap"},
		{"dry run null item optional", with("  offers:\n    list:\n      old_price: verbatim?\n", "{{range .offers}}{{len .old_price}}{{end}}"), "null"},
		{"dry run top", with("  a: text\n", "{{.nope}}"), "dry run"},
		{"dry run item", with("  a:\n    list:\n      b: text\n", "{{range .a}}{{.missing}}{{end}}"), "missing"},
		{"unparseable", with("  a: text\n", "{{.a"), "template"},
		{"too big", "prompt: " + strings.Repeat("a", 65<<10) + "\nfields:\n  a: text\ntemplate: x\n", "spec"},
		{"no fields key", "prompt: p\ntemplate: x\n", `"fields"`},
		{"no template", "prompt: p\nfields:\n  a: text\n", `"template"`},
		{"title not text", with("  a: text\n", "x") + "title: [a]\n", "title must be text"},
		{"title empty", with("  a: text\n", "x") + "title: ' '\n", "title is empty"},
		{"title too big", with("  a: text\n", "x") + "title: " + strings.Repeat("a", 5<<10) + "\n", "title is"},
		{"title unparseable", with("  a: text\n", "x") + "title: '{{.a'\n", "title template"},
		{"title dry run", with("  a: text\n", "x") + "title: '{{.nope}}'\n", "title template fails its dry run"},
		{"title dry run item", with("  a:\n    list:\n      b: text?\n", "x") + "title: '{{range .a}}{{len .b}}{{end}}'\n", "title template fails its dry run"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := Parse("t", []byte(c.spec))
			if err == nil {
				t.Fatal("accepted")
			}
			if !strings.Contains(err.Error(), c.want) {
				t.Fatalf("error %q does not name %s", err, c.want)
			}
		})
	}
}

func TestValidName(t *testing.T) {
	for _, n := range []string{"deals", "a", "x_1-y", strings.Repeat("a", 64)} {
		if err := ValidName(n); err != nil {
			t.Errorf("%q: %v", n, err)
		}
	}
	for _, n := range []string{"", "Deals", "-x", strings.Repeat("a", 65), "a b"} {
		if err := ValidName(n); err == nil || !strings.Contains(err.Error(), "transform name") {
			t.Errorf("%q: %v", n, err)
		}
	}
}

func TestSchemaShape(t *testing.T) {
	tr, err := Parse("s", []byte(`prompt: p
fields:
  title: text
  flag: bool?
  items:
    list:
      a: verbatim
      b: link?
template: '{{.title}}{{range .items}}{{.a}}{{end}}'
`))
	if err != nil {
		t.Fatal(err)
	}
	wantSchema(t, `{"type":"object","additionalProperties":false,
     "required":["keep","title","flag","items"],
     "properties":{"keep":{"type":"boolean"},
       "title":{"type":["string","null"]},"flag":{"type":["boolean","null"]},
       "items":{"type":"array","items":{"type":"object","additionalProperties":false,
         "required":["a","b"],"properties":{"a":{"type":"string"},"b":{"type":["string","null"]}}}}}}`, tr)
}
