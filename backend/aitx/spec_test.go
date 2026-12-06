// D140: tests for parsing a transform and building its schema.
package aitx

import (
	"crypto/sha256"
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

// D157 (the summary cache): Digest is the sha256 of the spec
// Parse read, the same for the same bytes and another for any edit.
func TestParseDigest(t *testing.T) {
	const spec = "use: summary\nprompt: p\nfields:\n  a: text\ntemplate: '{{.a}}'\n"
	digest := func(spec string) [sha256.Size]byte {
		t.Helper()
		tr, err := Parse("summary", []byte(spec))
		if err != nil {
			t.Fatal(err)
		}
		return tr.Digest()
	}
	if d := digest(spec); d != sha256.Sum256([]byte(spec)) || d != digest(spec) {
		t.Fatalf("Digest = %x, want the spec's sha256", d)
	}
	if digest(spec) == digest(strings.Replace(spec, "prompt: p", "prompt: q", 1)) {
		t.Fatal("an edited prompt has the same Digest")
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
	if !reflect.DeepEqual(schemaJSON(t, tr.Schema()), schemaJSON(t, buildSchema(tr.Fields, false))) {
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

// summarySpec is a summary-use transform (D156): a lead, the steps of
// a how-to with their code, and the links.
const summarySpec = `use: summary
prompt: |
  Summarize the article.
fields:
  lead: text
  steps:
    list:
      step: text
      code: code?
  links:
    list:
      link: link
template: |
  <p data-drr="lead">{{.lead}}</p>{{range .steps}}<p>{{.step}}</p>{{with .code}}<pre>{{.}}</pre>{{end}}{{end}}
`

// D156: a transform's optional use: key says what its card is for.
// Absent, it is a rewrite (every transform stored before it); summary is
// the summarizer, whose card never replaces the article, so it has no title
// template; any other value is refused.
func TestParseUse(t *testing.T) {
	const base = "prompt: p\nfields:\n  a: text\ntemplate: '{{.a}}'\n"
	for _, c := range []struct {
		spec string
		want Use
	}{
		{base, UseRewrite},
		{"use: rewrite\n" + base, UseRewrite},
		{"use: summary\n" + base, UseSummary},
		{summarySpec, UseSummary},
	} {
		tr, err := Parse("t", []byte(c.spec))
		if err != nil {
			t.Fatalf("%q: %v", c.spec, err)
		}
		if tr.Use != c.want {
			t.Fatalf("%q: use %q, want %q", c.spec, tr.Use, c.want)
		}
	}
	tr, err := Parse("deals", []byte(dealsSpec))
	if err != nil || tr.Use != UseRewrite {
		t.Fatalf("the deals spec: use %q, err %v; want rewrite", tr.Use, err)
	}
	for _, c := range []struct{ name, spec, want string }{
		{"unknown", "use: report\n" + base, `use "report": want rewrite, summary or digest`},
		{"empty", "use: ''\n" + base, `use "": want rewrite, summary or digest`},
		{"not text", "use: [summary]\n" + base, "use must be rewrite, summary or digest"},
		{"twice", "use: summary\nuse: summary\n" + base, `key "use" is given twice`},
		{"summary with a title", "use: summary\n" + base + "title: '{{.a}}'\n", "a summary keeps the article's title"},
	} {
		t.Run(c.name, func(t *testing.T) {
			_, err := Parse("t", []byte(c.spec))
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v, want %q", err, c.want)
			}
		})
	}
	// A rewrite keeps its title template (D151).
	if _, err := Parse("t", []byte("use: rewrite\n"+base+"title: '{{.a}}'\n")); err != nil {
		t.Fatalf("a rewrite with a title: %v", err)
	}
}

// rewritePreamble is the rewrite preamble as D140 wrote it: a summary
// transform gets its own, and this one does not move by a byte
// (D156).
const rewritePreamble = `You rewrite one article for a feed reader. The user message is the article: its title on the
first line, then its body as plain text. In the body every link is written [text](lN) and every
image [image iN: alt], where lN and iN are ids. Answer only with JSON that matches the schema.
Set keep to true, and every other field to null or an empty list, when the instructions say the
article should stay as it is. A link or image field takes one of the article's ids, never a URL.
A verbatim field copies text exactly as it appears in the article.

Instructions:
`

// D156: the summary preamble says the model summarizes (it never
// rewrites), keeps the id and verbatim rules, adds the code rule, and makes
// keep mean "no summary".
func TestSummarySystemPrompt(t *testing.T) {
	const want = `You summarize one article for a feed reader. The user message is the article: its title on the
first line, then its body as plain text. In the body every link is written [text](lN) and every
image [image iN: alt], where lN and iN are ids; code blocks keep their lines, and inside one a
link is plain text and an image is dropped. Answer only with JSON that matches the schema. Set keep
to true only when the article should have no summary, and then set every other field to null or an
empty list; whenever the answer holds a summary, keep is false. A link or image field
takes one of the article's ids, never a URL. A verbatim field copies text exactly as it appears in the article;
a code field copies it with its exact spacing and line breaks.

Instructions:
`
	tr, err := Parse("summary", []byte(summarySpec))
	if err != nil {
		t.Fatal(err)
	}
	sys := tr.System()
	if sys != want+tr.Prompt {
		t.Fatalf("System() =\n%s\nwant\n%s", sys, want+tr.Prompt)
	}
	pre := strings.TrimSuffix(sys, tr.Prompt)
	for _, s := range []string{"You summarize one article", "takes one of the article's ids", "A verbatim field copies text", "a code field copies it", "Set keep", "should have no summary"} {
		if !strings.Contains(pre, s) {
			t.Errorf("the summary preamble lacks %q", s)
		}
	}
	if strings.Contains(pre, "rewrite") {
		t.Error("the summary preamble says rewrite")
	}
	if got := deals(t).System(); got != rewritePreamble+deals(t).Prompt {
		t.Fatalf("the rewrite preamble moved:\n%s", got)
	}
}

// D156: code is a scalar type like verbatim, optional with ?, at the
// top or in a list; its schema is a string.
func TestParseCodeField(t *testing.T) {
	tr, err := Parse("s", []byte(`use: summary
prompt: p
fields:
  cmd: code
  extra: code?
  steps:
    list:
      step: text
      code: code?
template: '{{.cmd}}'
`))
	if err != nil {
		t.Fatal(err)
	}
	if f := tr.Fields[0]; f.Type != Code || f.Optional {
		t.Fatalf("cmd = %+v", f)
	}
	if f := tr.Fields[1]; f.Type != Code || !f.Optional {
		t.Fatalf("extra = %+v", f)
	}
	wantSchema(t, `{"type":"object","additionalProperties":false,
     "required":["keep","cmd","extra","steps"],
     "properties":{"keep":{"type":"boolean"},
       "cmd":{"type":["string","null"]},"extra":{"type":["string","null"]},
       "steps":{"type":"array","items":{"type":"object","additionalProperties":false,
         "required":["step","code"],"properties":{"step":{"type":"string"},"code":{"type":["string","null"]}}}}}}`, tr)
	if _, err := Parse("s", []byte("prompt: p\nfields:\n  a: number\ntemplate: x\n")); err == nil || !strings.Contains(err.Error(), "code") {
		t.Fatalf("the unknown-type error does not list code: %v", err)
	}
}

// D156: a code field is a summary's. A rewrite's check of it would refuse
// every article whose code spans lines (a rewrite compacts every <pre> onto
// one line), so Parse refuses it there, at the top or in a list, whichever
// key comes first, and names the field.
func TestParseRefusesCodeInARewrite(t *testing.T) {
	for name, spec := range map[string]string{
		"top":              "prompt: p\nfields:\n  lead: text\n  cmd: code\ntemplate: x\n",
		"optional":         "use: rewrite\nprompt: p\nfields:\n  cmd: code?\ntemplate: x\n",
		"in a list":        "prompt: p\nfields:\n  steps:\n    list:\n      step: text\n      cmd: code?\ntemplate: x\n",
		"use after fields": "prompt: p\nfields:\n  cmd: code\ntemplate: x\nuse: rewrite\n",
	} {
		_, err := Parse("t", []byte(spec))
		if err == nil || !strings.Contains(err.Error(), `field "cmd"`) || !strings.Contains(err.Error(), "use: summary") {
			t.Errorf("%s: err = %v, want the field named and code kept to use: summary", name, err)
		}
	}
	if _, err := Parse("t", []byte("prompt: p\nfields:\n  lead: text\n  cmd: code\ntemplate: x\nuse: summary\n")); err != nil {
		t.Fatalf("a summary with use after fields: %v", err)
	}
}

// D158: the preamble says a summary's keep is false.
func TestSummaryPreambleKeepWording(t *testing.T) {
	tr, err := Parse("summary", []byte(summarySpec))
	if err != nil {
		t.Fatal(err)
	}
	sys := tr.System()
	if !strings.Contains(sys, "keep is false") || strings.Contains(sys, "Set keep to true, and every other field") {
		t.Fatalf("System() = %s", sys)
	}
}

// digestSpec is a digest-use transform (D159): a headline and
// the stories, each a claim and the ref of the article it rests on.
const digestSpec = `use: digest
prompt: |
  Write the digest.
fields:
  top: text
  stories:
    list:
      claim: text
      ref: ref
template: |
  <p>{{.top}}</p>{{range .stories}}<a href="{{.ref.href}}">{{.ref.title}}</a>{{end}}
title: '{{.date}} ({{.count}})'
`

// digestPreambleWant is the digest preamble, pinned byte for byte.
const digestPreambleWant = `You write one edition of a daily digest for a personal RSS reader. The user message opens with a
header (the output language, the edition's date, the article count, the period the window covers
and, when there is one, the previous edition), then lists the window's articles, each starting
with its number in brackets, then its feed and title, then a short text. A field of type ref
takes the number of one listed article, never a URL or a title. Write every text field in the
output language the user message names, headings and labels included.
The header names the period the window covers: speak of it by its real length (a day is the
day), never as a week. When the header carries the previous edition, an article reporting the
same event as one of its stories is a repeat: leave it out unless it adds a real new
development, and then tell that development and say what changed. Only the same event counts: a
different event on the same subject (another report, incident, product or company move) is new
and is told as usual. Answer only through the given schema.
`

// D164: every digest transform's system prompt carries the rule
// that a live test on the operator's store settled: the period by its real
// length, and a repeat of the previous edition left out unless it brings a
// real new development, where only the same event is a repeat. A first
// wording ("same subject") dropped a different event on the same subject;
// this one, word for word, did not.
func TestDigestPreambleRepeatRule(t *testing.T) {
	const rule = "The header names the period the window covers: speak of it by its real length " +
		"(a day is the day), never as a week. When the header carries the previous edition, an article " +
		"reporting the same event as one of its stories is a repeat: leave it out unless it adds a real " +
		"new development, and then tell that development and say what changed. Only the same event " +
		"counts: a different event on the same subject (another report, incident, product or company " +
		"move) is new and is told as usual."
	tr, err := Parse("digest", []byte(digestSpec))
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(strings.Fields(tr.System()), " "); !strings.Contains(got, rule) {
		t.Fatalf("the digest system prompt lacks the repeat rule:\n%s", tr.System())
	}
	for _, other := range []string{systemPreamble, summaryPreamble} {
		if strings.Contains(other, "previous edition") {
			t.Errorf("a non-digest preamble carries the digest's rule:\n%s", other)
		}
	}
}

func TestParseDigestUse(t *testing.T) {
	tr, err := Parse("digest", []byte(digestSpec))
	if err != nil {
		t.Fatal(err)
	}
	if tr.Use != UseDigest || !tr.IsDigest() {
		t.Fatalf("use %q, IsDigest %v", tr.Use, tr.IsDigest())
	}
	if tr.System() != digestPreambleWant+"Write the digest.\n" || !strings.HasPrefix(tr.System(), digestPreamble) {
		t.Fatalf("System() = %q", tr.System())
	}
	if tr.Fields[1].Items[1].Type != Ref {
		t.Fatalf("stories.ref type %q, want ref", tr.Fields[1].Items[1].Type)
	}
	rw, _ := Parse("rw", []byte("prompt: p\nfields:\n  a: text\ntemplate: x\n"))
	if rw.IsDigest() {
		t.Fatal("a rewrite is not a digest")
	}
	// Optional forms and bools are allowed; a title template is optional.
	const ok = "use: digest\nprompt: p\nfields:\n  a: text?\n  b: bool\n  r: ref?\n  l:\n    list:\n      x: bool?\n      y: ref?\ntemplate: '{{.a}}'\n"
	if _, err := Parse("d", []byte(ok)); err != nil {
		t.Fatalf("optional forms: %v", err)
	}
}

func TestParseDigestRefusesArticleTypes(t *testing.T) {
	for _, typ := range []string{"verbatim", "code", "link", "image"} {
		for _, where := range []string{"top", "in a list"} {
			fields := "  f: " + typ + "\n"
			if where == "in a list" {
				fields = "  l:\n    list:\n      f: " + typ + "\n"
			}
			spec := "use: digest\nprompt: p\nfields:\n" + fields + "template: x\n"
			_, err := Parse("d", []byte(spec))
			want := `field "f": type ` + typ + " is not available in a digest"
			if err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("%s %s: err = %v, want %q", typ, where, err, want)
			}
		}
	}
}

func TestParseRefOutsideDigest(t *testing.T) {
	for _, use := range []string{"", "use: rewrite\n", "use: summary\n"} {
		for _, fields := range []string{"  f: ref\n", "  f: ref?\n", "  l:\n    list:\n      f: ref\n"} {
			spec := use + "prompt: p\nfields:\n" + fields + "template: x\n"
			_, err := Parse("t", []byte(spec))
			if err == nil || !strings.Contains(err.Error(), `field "f": type ref is only for use: digest`) {
				t.Errorf("%q %q: err = %v", use, fields, err)
			}
		}
	}
	// use after fields still decides.
	if _, err := Parse("t", []byte("prompt: p\nfields:\n  f: ref\ntemplate: x\nuse: digest\n")); err != nil {
		t.Fatalf("use: digest after fields: %v", err)
	}
}

func TestParseDigestReservedNames(t *testing.T) {
	for _, name := range []string{"date", "count", "keep"} {
		spec := "use: digest\nprompt: p\nfields:\n  " + name + ": text\ntemplate: x\n"
		_, err := Parse("d", []byte(spec))
		if err == nil || !strings.Contains(err.Error(), `field "`+name+`" is reserved`) {
			t.Errorf("%s: err = %v, want reserved", name, err)
		}
	}
	// Inside a list the names are free, and outside a digest date/count are free.
	for _, spec := range []string{
		"use: digest\nprompt: p\nfields:\n  l:\n    list:\n      date: text\n      count: text\ntemplate: x\n",
		"prompt: p\nfields:\n  date: text\n  count: text\ntemplate: x\n",
	} {
		if _, err := Parse("d", []byte(spec)); err != nil {
			t.Errorf("%q: %v", spec, err)
		}
	}
}

func TestDigestSchema(t *testing.T) {
	tr, err := Parse("digest", []byte(`use: digest
prompt: p
fields:
  top: text
  pick: ref?
  must: ref
  stories:
    list:
      claim: text
      ref: ref
      also: ref?
template: x
`))
	if err != nil {
		t.Fatal(err)
	}
	wantSchema(t, `{"type":"object","additionalProperties":false,
     "required":["top","pick","must","stories"],
     "properties":{
       "top":{"type":["string","null"]},
       "pick":{"type":["integer","null"]},
       "must":{"type":["integer","null"]},
       "stories":{"type":"array","items":{"type":"object","additionalProperties":false,
         "required":["claim","ref","also"],"properties":{"claim":{"type":"string"},
           "ref":{"type":"integer"},"also":{"type":["integer","null"]}}}}}}`, tr)
}

func TestDigestDryRunRendersRefs(t *testing.T) {
	const head = "use: digest\nprompt: p\nfields:\n  r: ref\ntemplate: "
	for name, spec := range map[string]string{
		"template": head + `'<a href="{{.r.href}}">{{.r.title}}</a> {{.r.feed}} {{.r.link}}'` + "\n",
		"title":    head + "x\ntitle: '{{.date}} ({{.count}}) {{.r.title}}'\n",
	} {
		if _, err := Parse("d", []byte(spec)); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	for name, spec := range map[string]string{
		"template": head + "'{{.r.nope}}'\n",
		"title":    head + "x\ntitle: '{{.nope}}'\n",
	} {
		if _, err := Parse("d", []byte(spec)); err == nil {
			t.Errorf("%s: a template naming a missing key passed its dry run", name)
		}
	}
	// A rewrite's title template keeps its data: date is not there.
	if _, err := Parse("t", []byte("prompt: p\nfields:\n  a: text\ntemplate: x\ntitle: '{{.date}}'\n")); err == nil {
		t.Error("a rewrite's title template saw .date")
	}
}

// D214: SpecKeys are the keys Parse reads, which the configuration editor's schema
// documents: a spec holding each of them, with a valid value, parses and has each one's effect,
// and a key outside them is refused. Parse refuses any key SpecKeys does not list, so a key added
// to its switch alone fails its own test until it is listed here too.
func TestSpecKeysAreParsed(t *testing.T) {
	valid := map[string]string{
		"use":      "use: rewrite\n",
		"prompt":   "prompt: Pick the deal.\n",
		"fields":   "fields:\n  product: text\n",
		"template": "template: '<p>{{.product}}</p>'\n",
		"title":    "title: '{{.product}}'\n",
		"dedup":    "dedup: [product]\n",
	}
	var spec strings.Builder
	for _, k := range SpecKeys {
		v, ok := valid[k]
		if !ok {
			t.Fatalf("SpecKeys lists %q, which this test has no valid value for", k)
		}
		spec.WriteString(v)
	}
	if len(valid) != len(SpecKeys) {
		t.Fatalf("SpecKeys = %q, want the %d keys of the spec", SpecKeys, len(valid))
	}
	tr, err := Parse("deals", []byte(spec.String()))
	if err != nil {
		t.Fatalf("a spec with every key of SpecKeys: %v", err)
	}
	if tr.Use != UseRewrite || tr.Prompt != "Pick the deal." || len(tr.Fields) != 1 || tr.template == "" ||
		tr.title == "" || len(tr.dedup) != 1 {
		t.Fatalf("a key of SpecKeys had no effect: %+v", tr)
	}
	_, err = Parse("deals", []byte(spec.String()+"notes: x\n"))
	if err == nil || !strings.Contains(err.Error(), `unknown key "notes" (only use, prompt, fields, template, title and dedup)`) {
		t.Fatalf("an unknown key: %v", err)
	}
}
