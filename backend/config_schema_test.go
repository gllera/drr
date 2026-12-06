package main

// D214: the configuration document's schema, which drr gen-ts writes into
// frontend/src/js/config-schema.gen.ts for the editor's assists (colors, an opened value
// (`config-value-view.ts`), the suggestions, the documentation cards). Its members come from the Go types by reflection and
// their docs and hints from fieldDocs, so a member added to the document without a doc fails here,
// naming its path, and once documented `make generate` alone brings it to the editor.

import (
	"bytes"
	"encoding/json/jsontext"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"drr/aitx"
	"drr/engine"
	"drr/ingest"
	"drr/internal/jsonx"
	"drr/mod"
)

// schemaJoin appends seg to a dotted path.
func schemaJoin(path, seg string) string {
	if path == "" {
		return seg
	}
	return path + "." + seg
}

// schemaWalk calls fn with every node under n, through its fields, its item and its yaml, with
// the node's dotted path as fieldDocs spells it ("*" for a list's item or a map's entry; a text's
// yaml continues at the text's own path) and whether it is a record's member.
func schemaWalk(n *schemaNode, path string, fn func(path string, n *schemaNode, member bool)) {
	if n.Item != nil {
		fn(schemaJoin(path, "*"), n.Item, false)
		schemaWalk(n.Item, schemaJoin(path, "*"), fn)
	}
	for _, f := range n.Fields {
		fn(schemaJoin(path, f.Name), f.Node, true)
		schemaWalk(f.Node, schemaJoin(path, f.Name), fn)
	}
	if n.YAML != nil {
		schemaWalk(n.YAML, path, fn)
	}
}

// schemaIn is the node at a dotted path, entering a text's yaml as the editor's walk does.
func schemaIn(t *testing.T, n *schemaNode, path string) *schemaNode {
	t.Helper()
	for seg := range strings.SplitSeq(path, ".") {
		if n.YAML != nil {
			n = n.YAML
		}
		var next *schemaNode
		if seg == "*" {
			next = n.Item
		} else if i := slices.IndexFunc(n.Fields, func(f schemaField) bool { return f.Name == seg }); i >= 0 {
			next = n.Fields[i].Node
		}
		if next == nil {
			t.Fatalf("the schema has no %s (at %q)", path, seg)
		}
		n = next
	}
	return n
}

// fillDoc sets everything reachable from v to a value that is not zero, a map to the one key "*"
// and a list to one item, so the document's JSON holds every member it can hold, at the paths
// fieldDocs spells. A raw JSON value stays empty: the document never writes one (out).
func fillDoc(v reflect.Value) {
	switch v.Kind() {
	case reflect.Pointer:
		v.Set(reflect.New(v.Type().Elem()))
		fillDoc(v.Elem())
	case reflect.Struct:
		for i := range v.NumField() {
			// An embedded struct of an unexported type is promoted, so its exported fields are set.
			if f := v.Type().Field(i); f.IsExported() || f.Anonymous {
				fillDoc(v.Field(i))
			}
		}
	case reflect.Slice:
		if v.Type() != reflect.TypeFor[jsontext.Value]() {
			s := reflect.MakeSlice(v.Type(), 1, 1)
			fillDoc(s.Index(0))
			v.Set(s)
		}
	case reflect.Map:
		m := reflect.MakeMap(v.Type())
		e := reflect.New(v.Type().Elem()).Elem()
		fillDoc(e)
		m.SetMapIndex(reflect.ValueOf("*").Convert(v.Type().Key()), e)
		v.Set(m)
	case reflect.String:
		v.SetString("x")
	case reflect.Bool:
		v.SetBool(true)
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		v.SetInt(1)
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		v.SetUint(1)
	default:
		panic("fillDoc: the document holds a " + v.Type().String() + ", which this test cannot fill: teach fillDoc its kind")
	}
}

// docMemberPaths are the members of the document as drr writes it: a configDoc with every member
// set, through jsonx, each object member's dotted path ("*" for a list's item or a map's entry).
// The schema's reflection must find exactly these.
func docMemberPaths(t *testing.T) []string {
	t.Helper()
	var doc configDoc
	fillDoc(reflect.ValueOf(&doc).Elem())
	b, err := jsonx.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	var v any
	if err := jsonx.Unmarshal(b, &v); err != nil {
		t.Fatal(err)
	}
	var paths []string
	var walk func(v any, path string)
	walk = func(v any, path string) {
		switch v := v.(type) {
		case map[string]any:
			for k, e := range v {
				if k != "*" { // a map's entry, not a member
					paths = append(paths, schemaJoin(path, k))
				}
				walk(e, schemaJoin(path, k))
			}
		case []any:
			for _, e := range v {
				walk(e, schemaJoin(path, "*"))
			}
		}
	}
	walk(v, "")
	return paths
}

// checkDoc holds a doc to what a card shows and the generated file keeps: one line ending with a
// period, with no double quote (the file's strings are double-quoted, and prettier, which
// format-check-fe runs over the file, would requote a string that holds one).
func checkDoc(t *testing.T, what, doc string) {
	t.Helper()
	if doc == "" || strings.ContainsAny(doc, "\n\"") || !strings.HasSuffix(doc, ".") {
		t.Errorf("%s: doc %q is not one line ending with a period, without a double quote", what, doc)
	}
}

// lineProblem is what is wrong with a labelled line (Default, Limits, Example, Params), "" when
// nothing is: an empty line is absent, and a present one is one line, with no double quote, not
// ending with a period and not blank (D218).
func lineProblem(line string) string {
	switch {
	case line == "":
		return ""
	case strings.ContainsAny(line, "\n\""):
		return "holds a newline or a double quote"
	case strings.HasSuffix(line, "."):
		return "ends with a period"
	case strings.TrimSpace(line) == "":
		return "is blank"
	}
	return ""
}

// checkLine reports lineProblem for the labelled line what.
func checkLine(t *testing.T, what, line string) {
	t.Helper()
	if p := lineProblem(line); p != "" {
		t.Errorf("%s: line %q %s", what, line, p)
	}
}

func TestCheckLine(t *testing.T) {
	for _, c := range []struct {
		line string
		ok   bool
	}{
		{"", true}, {"0–36500 days", true},
		{"ends.", false}, {"a\nb", false}, {"say \"x\"", false}, {"  ", false},
	} {
		if got := lineProblem(c.line) == ""; got != c.ok {
			t.Errorf("lineProblem(%q) = %q, ok want %v", c.line, lineProblem(c.line), c.ok)
		}
	}
}

func TestConfigSchemaCoversEveryMember(t *testing.T) {
	root, err := configSchemaOf(reflect.TypeFor[configDoc](), fieldDocs)
	if err != nil {
		t.Fatal(err)
	}
	if root.Kind != "record" || root.Doc != "" {
		t.Fatalf("root = %s with doc %q, want an undocumented record", root.Kind, root.Doc)
	}
	var members, paths []string
	schemaWalk(root, "", func(path string, n *schemaNode, member bool) {
		paths = append(paths, path)
		switch {
		case !member && n.Doc != "":
			t.Errorf("%s: an item or entry has the doc %q", path, n.Doc)
		case member:
			members = append(members, path)
			if d := fieldDocs[path]; n.Doc != d.Doc {
				t.Errorf("%s: doc %q, fieldDocs has %q", path, n.Doc, d.Doc)
			}
			checkDoc(t, path, n.Doc)
			checkLine(t, path+" Default", n.Default)
			checkLine(t, path+" Limits", n.Limits)
			checkLine(t, path+" Example", n.Example)
		}
	})
	want := docMemberPaths(t)
	for _, k := range aitx.SpecKeys {
		want = append(want, "transforms.*."+k)
	}
	slices.Sort(want)
	slices.Sort(members)
	if !slices.Equal(members, want) {
		t.Fatalf("the schema's members\n%q\nthe document's members and the spec's keys\n%q", members, want)
	}
	for _, k := range slices.Sorted(maps.Keys(fieldDocs)) {
		if !slices.Contains(paths, k) {
			t.Errorf("fieldDocs[%q] names no member, item or entry of the document", k)
		}
	}
}

func TestConfigSchemaNewFieldNeedsDoc(t *testing.T) {
	typ := reflect.TypeOf(struct {
		configDoc
		X int `json:"x_new"`
	}{})
	if _, err := configSchemaOf(typ, fieldDocs); err == nil || !strings.Contains(err.Error(), "x_new") {
		t.Fatalf("a member with no doc: err = %v, want one naming x_new", err)
	}
	docs := maps.Clone(fieldDocs)
	docs["x_new"] = fieldDoc{Doc: "A member added to the document."}
	n, err := configSchemaOf(typ, docs)
	if err != nil {
		t.Fatal(err)
	}
	last := n.Fields[len(n.Fields)-1]
	if last.Name != "x_new" || last.Node.Kind != "int" || last.Node.Doc != docs["x_new"].Doc {
		t.Fatalf("the last member is %s %+v, want x_new, an int with its doc", last.Name, last.Node)
	}

	// The error names every path at fault, and refuses an entry that names nothing (a member
	// removed or misspelt) and a hint on a node that cannot take it.
	for _, c := range []struct {
		name string
		edit func(map[string]fieldDoc)
		want []string
	}{
		{"two undocumented", func(d map[string]fieldDoc) {
			delete(d, "feeds.*.expire_days")
			delete(d, "transforms.*.prompt")
		}, []string{"feeds.*.expire_days", "transforms.*.prompt"}},
		{"unknown", func(d map[string]fieldDoc) { d["feeds.*.expire_dayz"] = fieldDoc{Doc: "A typo."} }, []string{"feeds.*.expire_dayz"}},
		{"a doc on an item", func(d map[string]fieldDoc) { d["feeds.*"] = fieldDoc{Doc: "A feed.", Label: []string{"id"}} }, []string{"feeds.*"}},
		{"a kind on a Go member", func(d map[string]fieldDoc) {
			e := d["feeds.*.title"]
			e.Kind = "int"
			d["feeds.*.title"] = e
		}, []string{"feeds.*.title"}},
		{"a spec key with no kind", func(d map[string]fieldDoc) {
			e := d["transforms.*.title"]
			e.Kind = ""
			d["transforms.*.title"] = e
		}, []string{"transforms.*.title"}},
		{"prose on a number", func(d map[string]fieldDoc) {
			e := d["feeds.*.expire_days"]
			e.Prose = true
			d["feeds.*.expire_days"] = e
		}, []string{"feeds.*.expire_days"}},
		{"an unknown ref kind", func(d map[string]fieldDoc) { d["categories.*.tags.*"] = fieldDoc{Ref: "tags"} }, []string{"categories.*.tags.*"}},
		{"a label naming no member", func(d map[string]fieldDoc) { d["feeds.*"] = fieldDoc{Label: []string{"id", "name"}} }, []string{"feeds.*"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			docs := maps.Clone(fieldDocs)
			c.edit(docs)
			_, err := configSchemaOf(reflect.TypeFor[configDoc](), docs)
			for _, w := range c.want {
				if err == nil || !strings.Contains(err.Error(), w) {
					t.Errorf("err = %v, want one naming %s", err, w)
				}
			}
		})
	}
}

// opaqueJSON writes its own JSON, so its kind in the document cannot be read from its Go type.
type opaqueJSON struct{ V int }

func (o opaqueJSON) MarshalJSON() ([]byte, error) { return jsonx.Marshal(fmt.Sprint(o.V)) }

// A member whose JSON its Go type does not show (a marshaler, a struct with no exported field, a
// []byte written as base64 text) fails loudly, naming its path, rather than get a wrong kind;
// the table may then give its kind.
func TestConfigSchemaOpaqueTypeNeedsKind(t *testing.T) {
	for _, c := range []struct {
		name string
		typ  reflect.Type
	}{
		{"time.Time", reflect.TypeOf(struct {
			configDoc
			X time.Time `json:"x_new"`
		}{})},
		{"a json.Marshaler", reflect.TypeOf(struct {
			configDoc
			X *opaqueJSON `json:"x_new"`
		}{})},
		{"no exported field", reflect.TypeOf(struct {
			configDoc
			X struct{ _ int } `json:"x_new"`
		}{})},
		{"bytes", reflect.TypeOf(struct {
			configDoc
			X []byte `json:"x_new"`
		}{})},
	} {
		t.Run(c.name, func(t *testing.T) {
			docs := maps.Clone(fieldDocs)
			docs["x_new"] = fieldDoc{Doc: "A member added to the document."}
			if _, err := configSchemaOf(c.typ, docs); err == nil || !strings.Contains(err.Error(), "x_new") {
				t.Fatalf("err = %v, want one naming x_new", err)
			}
			docs["x_new"] = fieldDoc{Kind: kindText, Doc: "A member added to the document."}
			n, err := configSchemaOf(c.typ, docs)
			if err != nil {
				t.Fatal(err)
			}
			if x := n.field("x_new"); x == nil || x.Kind != kindText || x.Item != nil || len(x.Fields) > 0 {
				t.Fatalf("x_new = %+v, want the table's text", x)
			}
		})
	}
}

func TestConfigSchemaKinds(t *testing.T) {
	root := configSchema()
	kind := func(path, want string) *schemaNode {
		t.Helper()
		n := schemaIn(t, root, path)
		if n.Kind != want {
			t.Errorf("%s is a %s, want a %s", path, n.Kind, want)
		}
		return n
	}
	hints := func(path, ref, source string) {
		t.Helper()
		if n := schemaIn(t, root, path); n.Ref != ref || n.Source != source {
			t.Errorf("%s: ref %q source %q, want %q %q", path, n.Ref, n.Source, ref, source)
		}
	}
	kind("version", "int")
	kind("feeds.*.expire_days", "int")
	kind("feeds.*.id", "int")
	kind("categories.*.id", "int")
	kind("feeds.*.no_title", "bool")
	kind("categories.*.closed", "bool")
	for _, p := range []string{"feeds.*", "recipes.*"} {
		kind(p+".pipe", "list")
		if !kind(p+".pipe.*", "text").Step || !kind(p+".ingest", "text").Step {
			t.Errorf("%s: a pipe's items and the ingest are steps", p)
		}
		if kind(p+".secrets.*", "text").Step {
			t.Errorf("%s: a secret scope is not a step", p)
		}
	}
	kind("recipes", "map")
	kind("watch.*", "text")
	hints("feeds.*.recipe", "recipe", "")
	hints("recipes", "", "recipe")
	hints("transforms", "", "transform")
	hints("feeds.*.url", "", "feed")
	kind("feeds.*.tag", "text")
	hints("feeds.*.tag", "tag", "tag")
	hints("categories.*.tags.*", "tag", "")
	hints("category_sources.tags.*", "tag", "")
	hints("categories.*.feeds.*", "feed", "")
	hints("category_sources.feeds.*", "feed", "")

	// Every kind of ref has a node marked source of the same kind, where its choices come from.
	sources := map[string]bool{}
	var refs []string
	schemaWalk(root, "", func(path string, n *schemaNode, _ bool) {
		sources[n.Source] = true
		if n.Ref != "" {
			refs = append(refs, path)
		}
	})
	for _, p := range refs {
		if r := schemaIn(t, root, p).Ref; !sources[r] {
			t.Errorf("%s: ref %q, which no node is the source of", p, r)
		}
	}

	// A branch's tier is one of engine's tier names, or none, which clears it.
	tier := kind("categories.*.tier", "text")
	if want := []string{"skip", "maybe", "read", "must", "none"}; !slices.Equal(tier.Values, want) {
		t.Errorf("tier values %q, want %q", tier.Values, want)
	}
	for i, v := range tier.Values {
		got, ok := engine.ParseTierName(v)
		if !ok || (v == "none" && got != engine.NoTier) || (v != "none" && engine.TierName(got) != v) || (v != "none" && got != i) {
			t.Errorf("tier value %q parses as %d, %v", v, got, ok)
		}
	}

	for _, p := range []string{"categories.*.description", "relevance_profile"} {
		if !kind(p, "text").Prose {
			t.Errorf("%s is prose", p)
		}
	}
	if kind("categories.*.path", "text").Prose {
		t.Error("a branch's path is not prose")
	}

	// A transform's spec is a text holding YAML whose members are aitx.SpecKeys, in that order.
	spec := kind("transforms.*", "text")
	if spec.YAML == nil || spec.YAML.Kind != "record" {
		t.Fatalf("transforms.* holds no YAML record: %+v", spec)
	}
	var keys []string
	for _, f := range spec.YAML.Fields {
		keys = append(keys, f.Name)
	}
	if !slices.Equal(keys, aitx.SpecKeys) {
		t.Errorf("the spec's members %q, want aitx.SpecKeys %q", keys, aitx.SpecKeys)
	}
	if !kind("transforms.*.prompt", "text").Prose {
		t.Error("a spec's prompt is prose")
	}
	uses := []string{string(aitx.UseRewrite), string(aitx.UseSummary), string(aitx.UseDigest)}
	if got := kind("transforms.*.use", "text").Values; !slices.Equal(got, uses) {
		t.Errorf("use values %q, want %q", got, uses)
	}
	kind("transforms.*.fields", "map")
	kind("transforms.*.fields.*", "text")
	kind("transforms.*.dedup.*", "text")

	if got := kind("feeds.*", "record").Label; !slices.Equal(got, []string{"id", "title"}) {
		t.Errorf("a feed's label %q, want id, title", got)
	}
	if got := kind("categories.*", "record").Label; !slices.Equal(got, []string{"id", "path"}) {
		t.Errorf("a branch's label %q, want id, path", got)
	}
}

// registeredByTests is a step this test binary's tests register (processing_test.go's modules,
// feed_test.go's ingest strategies), named #test-*: drr has none.
func registeredByTests(name string) bool { return strings.HasPrefix(name, "#test-") }

// builtinIngests are drr's ingest built-ins, without the test binary's.
func builtinIngests() []string { return slices.DeleteFunc(ingest.Builtins(), registeredByTests) }

// Every built-in step has its line: mod's, the ingest's (a new one of either fails here until
// documented), and #default, the one pipe token that is not a module.
func TestConfigSchemaCoversEveryStep(t *testing.T) {
	ingests := builtinIngests()
	want := slices.DeleteFunc(mod.Builtins(), registeredByTests)
	want = append(want, pipeDefault)
	want = append(want, ingests...)
	for _, name := range want {
		checkDoc(t, name, stepDocs[name].Doc)
		checkLine(t, name+" Params", stepDocs[name].Params)
		checkLine(t, name+" Example", stepDocs[name].Example)
	}
	for name := range stepDocs {
		if !slices.Contains(want, name) {
			t.Errorf("stepDocs[%q] names no built-in step", name)
		}
	}
	steps := configSteps()
	if !slices.IsSortedFunc(steps, func(a, b stepDoc) int { return strings.Compare(a.Name, b.Name) }) || len(steps) != len(want) {
		t.Fatalf("configSteps is not every step sorted by name: %+v", steps)
	}
	for _, s := range steps {
		if s.Doc != stepDocs[s.Name].Doc || s.Ingest != slices.Contains(ingests, s.Name) {
			t.Errorf("step %+v: doc or ingest flag wrong", s)
		}
	}
	if i := slices.IndexFunc(steps, func(s stepDoc) bool { return s.Name == pipeDefault }); i < 0 || steps[i].Ingest {
		t.Errorf("%s is not a pipe step of configSteps", pipeDefault)
	}
}

// A built-in step's parameter that names an entry of the document is generated (stepArgs, emitted
// as StepDoc's arg), so the editor offers `#ai name=<transform>` from the schema with no step named
// in the frontend: each entry names a step of stepDocs, a parameter, and a ref kind some node of the
// schema is the source of; the #ai step reads its transform from that parameter; and configSteps
// carries it (D214).
func TestConfigStepArgs(t *testing.T) {
	if len(stepArgs) == 0 {
		t.Fatal("no step's parameter names an entry")
	}
	sources := map[string]bool{}
	schemaWalk(configSchema(), "", func(_ string, n *schemaNode, _ bool) {
		if n.Source != "" {
			sources[n.Source] = true
		}
	})
	for step, a := range stepArgs {
		if _, ok := stepDocs[step]; !ok {
			t.Errorf("stepArgs[%q] names no step of stepDocs", step)
		}
		if a.Name == "" || !slices.Contains(refKinds, a.Ref) || !sources[a.Ref] {
			t.Errorf("stepArgs[%q] = %+v: no parameter, or no ref kind the schema has a source of", step, a)
		}
	}
	ai, ok := stepArgs[mod.AIStep]
	if !ok || ai.Ref != "transform" {
		t.Fatalf("%s's parameter is not a transform's name: %+v", mod.AIStep, ai)
	}
	if got := mod.AITransforms([]string{mod.AIStep + " " + ai.Name + "=deals"}); !slices.Equal(got, []string{"deals"}) {
		t.Errorf("%s %s=deals names the transforms %q, not deals", mod.AIStep, ai.Name, got)
	}
	for _, s := range configSteps() {
		want, ok := stepArgs[s.Name]
		if (s.Arg != nil) != ok || (ok && *s.Arg != want) {
			t.Errorf("configSteps' %s has the arg %+v, stepArgs %+v", s.Name, s.Arg, want)
		}
	}
}

// D210 folds the prose the schema marks, the same two paths as before: yamlProsePath reads the
// schema's prose, so the server's folding and the editor's box cannot disagree. A spec's prompt is
// prose to the box, but a spec is one text the server never folds: schemaAt never enters yaml.
func TestConfigYAMLProseFromSchema(t *testing.T) {
	root := configSchema()
	var prose []string
	var walk func(n *schemaNode, path []string)
	walk = func(n *schemaNode, path []string) {
		if got := yamlProsePath(path); got != n.Prose {
			t.Errorf("yamlProsePath(%q) = %v, the schema's prose %v", path, got, n.Prose)
		}
		if n.Prose {
			prose = append(prose, strings.Join(path, "."))
		}
		at := func(seg string) []string { return append(path[:len(path):len(path)], seg) }
		switch n.Kind {
		case "list":
			walk(n.Item, at("3"))
		case "map":
			walk(n.Item, at("name"))
		}
		for _, f := range n.Fields {
			walk(f.Node, at(f.Name))
		}
	}
	walk(root, nil)
	if want := []string{"categories.3.description", "relevance_profile"}; !slices.Equal(prose, want) {
		t.Errorf("prose paths %q, want D210's %q", prose, want)
	}
	if !schemaIn(t, root, "transforms.*.prompt").Prose {
		t.Error("a spec's prompt is not prose")
	}
	if p := []string{"transforms", "deals", "prompt"}; schemaAt(p) != nil || yamlProsePath(p) {
		t.Errorf("schemaAt(%q) entered a spec's yaml", p)
	}
	if schemaAt([]string{"feeds", "x"}) != nil || schemaAt([]string{"nope"}) != nil || schemaAt([]string{"version", "0"}) != nil {
		t.Error("schemaAt found a node off the schema")
	}
	if n := schemaAt([]string{"feeds", "*", "pipe", "0"}); n == nil || !n.Step {
		t.Error("schemaAt does not take * for a list's index")
	}
}

func TestConfigSchemaTS(t *testing.T) {
	a, err := configSchemaTS()
	if err != nil {
		t.Fatal(err)
	}
	if b, err := configSchemaTS(); err != nil || !bytes.Equal(a, b) {
		t.Fatalf("two runs differ (%v)", err)
	}
	src := string(a)
	if !strings.HasPrefix(src, "// Code generated by drr gen-ts") {
		t.Errorf("no generated-code header:\n%s", src[:min(200, len(src))])
	}
	for _, line := range []string{
		`import type { SchemaNode, StepDoc } from "./manage/config-schema"`,
		"export const CONFIG_SCHEMA: SchemaNode = {",
		`   kind: "record",`,
		"   fields: {",
		`      version: {`,
		`         kind: "int",`,
		`item: { kind: "text", step: true },`,
		`label: ["id", "title"],`,
		`values: ["skip", "maybe", "read", "must", "none"],`,
		`source: "transform",`,
		`prose: true,`,
		`yaml: {`,
		"export const CONFIG_STEPS: StepDoc[] = [",
		`      name: "#strip",`,
		`      ingest: true,`,
		`      arg: { name: "name", ref: "transform" },`,
	} {
		if !strings.Contains(src, "\n"+line+"\n") && !strings.Contains(src, " "+line+"\n") {
			t.Errorf("the generated schema lacks the line %q", line)
		}
	}
	// A false flag, an empty list or an empty doc is never written, so the literals satisfy
	// SchemaNode's optional `true` members; a step's ingest flag is a boolean either way.
	for _, bad := range []string{"prose: false", "step: false", `doc: ""`, ": []", `ref: ""`, `source: ""`} {
		if strings.Contains(src, bad) {
			t.Errorf("the generated schema holds %q", bad)
		}
	}
	if strings.Count(src, "ingest: false") != len(stepDocs)-len(builtinIngests()) {
		t.Errorf("not every pipe step says ingest: false")
	}
	// A member name that is not an identifier would be quoted; every name the document has is one.
	for name, want := range map[string]bool{"x_new": true, "$a1": true, "": false, "1a": false, "a-b": false, "é": false} {
		if tsIdent(name) != want {
			t.Errorf("tsIdent(%q) = %v", name, !want)
		}
	}
}

// gen-ts writes both generated files, and --check fails when either is stale, naming it.
func TestGenTSWritesAndChecksTheSchema(t *testing.T) {
	dir := t.TempDir()
	cmd := GenTSCmd{Out: filepath.Join(dir, "format.gen.ts"), SchemaOut: filepath.Join(dir, "config-schema.gen.ts")}
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(cmd.SchemaOut)
	if err != nil {
		t.Fatal(err)
	}
	if want, _ := configSchemaTS(); !bytes.Equal(got, want) {
		t.Fatal("gen-ts wrote another schema than configSchemaTS")
	}
	cmd.Check = true
	if err := cmd.Run(); err != nil {
		t.Fatalf("--check over fresh files: %v", err)
	}
	if err := os.WriteFile(cmd.SchemaOut, append(got, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Run(); err == nil || !strings.Contains(err.Error(), "config-schema.gen.ts is stale") {
		t.Fatalf("--check over a stale schema: %v", err)
	}
}

// D216: a member marked Required is one the validator refuses empty in a new entry, and
// every such member is marked. The set of marks is pinned here, each to the validator that
// justifies it: a feed's title and url (checkFeeds), a branch's path (checkCategoryEntry) and a
// transform spec's prompt, fields and template (aitx.Parse).
func TestConfigSchemaRequiredMatchesValidator(t *testing.T) {
	var got []string
	schemaWalk(configSchema(), "", func(path string, n *schemaNode, member bool) {
		if n.Required {
			if !member {
				t.Errorf("%s: required on a list's item or a map's entry", path)
			}
			got = append(got, path)
		}
	})
	slices.Sort(got)
	want := []string{
		"categories.*.path", "feeds.*.title", "feeds.*.url",
		"transforms.*.fields", "transforms.*.prompt", "transforms.*.template",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("required members = %v, want %v", got, want)
	}

	// The record entries of the document, through the end state's validation.
	seedConfigFixture(t)
	feed := func(title, url string) func(*configDoc) {
		return func(d *configDoc) {
			d.Feeds = append(d.Feeds, docFeed{feedConfig: feedConfig{Title: title, URL: url}})
		}
	}
	branch := func(path string) func(*configDoc) {
		return func(d *configDoc) { d.Categories = append(d.Categories, categoryConfig{Path: path}) }
	}
	for _, c := range []struct {
		name  string
		edit  func(*configDoc) // adds the entry with its required members filled
		empty func(*configDoc) // the same with each required member empty in turn
		at    string           // the member's pointer, or its entry's, which the validator names
	}{
		{"feed", feed("New", "https://example.com/new.xml"), nil, ""},
		{"feed title", nil, feed("", "https://example.com/new.xml"), "/title"},
		{"feed url", nil, feed("New", ""), "/url"},
		{"branch", branch("Fresh"), nil, ""},
		{"branch path", nil, branch(""), "/path"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if c.edit != nil {
				if err := endState(t, false, c.edit); err != nil {
					t.Fatalf("an entry with its required members filled = %v", err)
				}
				return
			}
			err := endState(t, false, c.empty)
			ces := endErrors(t, err)
			var ok bool
			for _, e := range ces {
				// A branch's path is judged at its entry (checkCategoryEntry), a feed's at the member.
				ok = ok || strings.HasSuffix(e.Pointer, c.at) || strings.HasPrefix(e.Pointer, "/categories/")
			}
			if !ok {
				t.Errorf("an empty required member gave no error at %s:\n%s", c.at, errorsText(ces))
			}
		})
	}

	// A transform's spec: aitx.Parse names each required key when it is missing.
	full := map[string]string{"prompt": "p", "fields": "{a: text}", "template": "<p>{{.a}}</p>"}
	spec := func(skip string) []byte {
		var b strings.Builder
		for _, k := range []string{"prompt", "fields", "template"} {
			if k != skip {
				fmt.Fprintf(&b, "%s: %s\n", k, full[k])
			}
		}
		return []byte(b.String())
	}
	if _, err := aitx.Parse("fresh", spec("")); err != nil {
		t.Fatalf("a spec with its required keys = %v", err)
	}
	for _, k := range []string{"prompt", "fields", "template"} {
		if _, err := aitx.Parse("fresh", spec(k)); err == nil || !strings.Contains(err.Error(), fmt.Sprintf("%q is required", k)) {
			t.Errorf("a spec without %s = %v, want its required error", k, err)
		}
	}
}

func TestConfigSchemaEmitsRequired(t *testing.T) {
	b, err := configSchemaTS()
	if err != nil {
		t.Fatal(err)
	}
	src := string(b)
	i := strings.Index(src, "      feeds: {")
	if i < 0 {
		t.Fatal("no feeds member in the generated schema")
	}
	j := strings.Index(src[i:], "            title: {")
	if j < 0 || !strings.Contains(src[i+j:i+j+200], "required: true,") {
		t.Errorf("feeds' title has no required: true:\n%s", src[i+j:i+j+200])
	}
	if strings.Count(src, "required: true") != 6 {
		t.Errorf("required: true is written %d times, want 6 (one a mark)", strings.Count(src, "required: true"))
	}
	if strings.Contains(src, "required: false") {
		t.Error("a false required is written")
	}
}

// A labelled line belongs to a member: on a list's item or a map's entry the schema refuses it.
func TestConfigSchemaLinesOnlyOnMembers(t *testing.T) {
	docs := maps.Clone(fieldDocs)
	d := docs["feeds.*"]
	d.Default = "x"
	docs["feeds.*"] = d
	_, err := configSchemaOf(reflect.TypeFor[configDoc](), docs)
	if err == nil || !strings.Contains(err.Error(), "feeds.*") {
		t.Fatalf("a line on feeds.* gave %v, want an error naming feeds.*", err)
	}
}

// The generated file writes a member's lines after its values and a step's after its doc, and
// nothing for an entry without them (D218).
func TestConfigSchemaEmitsLines(t *testing.T) {
	oldField, oldStep := fieldDocs["version"], stepDocs["#minify"]
	t.Cleanup(func() { fieldDocs["version"], stepDocs["#minify"] = oldField, oldStep })
	f := oldField
	f.Default, f.Limits, f.Example = "1", "at most 1", "1"
	fieldDocs["version"] = f
	stepDocs["#minify"] = stepText{Doc: oldStep.Doc, Params: "none=1", Example: "'#minify'"}
	b, err := configSchemaTS()
	if err != nil {
		t.Fatal(err)
	}
	src := string(b)
	for _, want := range []string{
		"         doc: \"The document's format version; leave it at 1.\",\n         default: \"1\",\n         limits: \"at most 1\",\n         example: \"1\",\n",
		"      doc: \"Minifies the article's HTML.\",\n      params: \"none=1\",\n      example: \"'#minify'\",\n      ingest: false,\n",
	} {
		if !strings.Contains(src, want) {
			t.Errorf("the generated file lacks\n%s", want)
		}
	}
	// Entries that stay without lines write none: feeds.*.no_title, and the step #sanitize.
	for what, blk := range map[string]string{
		"no_title":  textFrom(src, "no_title: {", "\n"+strings.Repeat(" ", 15)+"},"),
		"#sanitize": textFrom(src, "name: \"#sanitize\"", "\n   },"),
	} {
		if blk == "" {
			t.Errorf("%s: no block in the generated file", what)
		}
		for _, k := range []string{"default:", "limits:", "example:", "params:"} {
			if strings.Contains(blk, k) {
				t.Errorf("%s holds %s", what, k)
			}
		}
	}
}

// textFrom is src from the first start to the next end after it, "" when either is absent.
func textFrom(src, start, end string) string {
	i := strings.Index(src, start)
	if i < 0 {
		return ""
	}
	j := strings.Index(src[i:], end)
	if j < 0 {
		return ""
	}
	return src[i : i+j]
}

// TestConfigDocsLimitsFollowTheCode holds each Limits line that states a number to the constant
// the validator uses, so a changed cap fails here instead of leaving a card that lies
// (D218).
func TestConfigDocsLimitsFollowTheCode(t *testing.T) {
	minChars := 0
	if f, ok := reflect.TypeFor[summaryFlags]().FieldByName("SummaryMinChars"); !ok {
		t.Fatal("summaryFlags has no SummaryMinChars")
	} else if v, err := strconv.Atoi(f.Tag.Get("default")); err != nil {
		t.Fatalf("SummaryMinChars default tag %q: %v", f.Tag.Get("default"), err)
	} else {
		minChars = v
	}
	for _, c := range []struct {
		path string
		n    int
		kib  bool
	}{
		{"dedup_days", maxDedupDays, false},
		{"feeds.*.expire_days", maxExpireDays, false},
		{"feeds.*.dedup_days", maxDedupDays, false},
		{"feeds.*.check_minutes", maxCheckMinutes, false},
		{"watch", watchNameMax, false},
		{"categories", engine.MaxCategories, false},
		{"categories.*.tags", engine.MaxCategorySources, false},
		{"categories.*.feeds", engine.MaxCategorySources, false},
		{"category_sources", engine.MaxTreeSources, false},
		{"categories.*.path", categoryNameMax, false},
		{"categories.*.description", categoryDescMax, false},
		{"relevance_profile", profileMax, false},
		{"feeds.*.url", digestMaxLang, false},
		{"feeds.*.url", digestMaxFeeds, false},
		{"transforms", aitx.MaxSpecBytes >> 10, true},
		{"transforms.*.prompt", aitx.MaxPromptBytes >> 10, true},
		{"transforms.*.template", aitx.MaxTemplateBytes >> 10, true},
		{"transforms.*.title", aitx.MaxTitleTemplateBytes >> 10, true},
		{"feeds.*.summarize", minChars, false},
	} {
		lim := fieldDocs[c.path].Limits
		num := strconv.Itoa(c.n)
		if c.kib {
			num += " KiB"
		}
		// A whole token: "2000" must not pass a cap of 200, nor "1–64 characters" a 64 KiB one.
		if !regexp.MustCompile(`(^|[^0-9])` + regexp.QuoteMeta(num) + `($|[^0-9])`).MatchString(lim) {
			t.Errorf("%s: Limits %q does not state %s", c.path, lim, num)
		}
	}
}

// TestCheckDedupDefaultCeiling: the editor and `drr store import` hold the store-wide dedup
// default to the same [0, maxDedupDays] as `drr store dedup` and PUT /api/dedup (B3).
func TestCheckDedupDefaultCeiling(t *testing.T) {
	if maxDedupDays != 36500 {
		t.Errorf("maxDedupDays = %d, the cards say 36500", maxDedupDays)
	}
	for _, c := range []struct {
		days int
		ok   bool
	}{{-1, false}, {0, true}, {maxDedupDays, true}, {maxDedupDays + 1, false}} {
		if err := checkDedupDefault(c.days); (err == nil) != c.ok {
			t.Errorf("checkDedupDefault(%d) = %v, ok want %v", c.days, err, c.ok)
		}
		if err := validateStoreDedupDays(c.days); (err == nil) != c.ok {
			t.Errorf("validateStoreDedupDays(%d) = %v, ok want %v", c.days, err, c.ok)
		}
	}
}

// TestTSMemberBreaksLikePrettier: a long Default, Limits, Example or Params line goes under its
// key, as prettier lays it out, while a key under twice the tab width (doc, values) never does.
func TestTSMemberBreaksLikePrettier(t *testing.T) {
	var w tsWriter
	long := strings.Repeat("x", tsWidth)
	if got := w.member("   ", "limits", long); got != "limits:\n      \""+long+"\"" {
		t.Errorf("a long limits line: %q", got)
	}
	// prettier breaks from a 6-character key: abcde stays, abcdef goes under its key.
	if got := w.member("   ", "abcde", long); got != "abcde: \""+long+"\"" {
		t.Errorf("a long 5-character key: %q", got)
	}
	if got := w.member("   ", "abcdef", long); got != "abcdef:\n      \""+long+"\"" {
		t.Errorf("a long 6-character key: %q", got)
	}
	if got := w.member("   ", "limits", "0–36500 days"); got != `limits: "0–36500 days"` {
		t.Errorf("a short limits line: %q", got)
	}
	if got := w.member("   ", "doc", long); got != `doc: "`+long+`"` {
		t.Errorf("a long doc: %q", got)
	}
}
