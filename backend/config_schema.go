package main

// The configuration document's schema (D214): the tree the configuration editor's
// assists (colors, an opened value (`config-value-view.ts`), suggestions, documentation cards) read to
// know what each member of the document is, written into frontend/src/js/config-schema.gen.ts by drr
// gen-ts.
//
// The members and their kinds come from the Go types of the document by reflection: configDoc and
// every type it holds, by their JSON names, in document order, an embedded struct's members inlined
// as the encoder writes them. A member's one-line doc and its hints come from fieldDocs, keyed by
// dotted path with * for a list's item or a map's entry, with its Default, Limits and Example lines
// when it has them (D218). configSchemaOf refuses a member with no doc, a line or a doc on
// an item or entry, an entry that names nothing and a hint its node cannot take, naming each path,
// so the tests catch them. A transform's spec is one text that aitx.Parse reads in a switch, not a struct, so its
// members are aitx.SpecKeys and their kinds come from the table as well. So does the kind of a
// member whose JSON its Go type does not show (opaqueType): it fails, naming its path, until its
// entry gives one, rather than get a wrong kind.
//
// Adding a member to the document: add the Go field, run the tests (they fail, naming its path),
// write its doc in fieldDocs with any hint and lines, run `make generate`. A new built-in step (mod's, the
// ingest's or a pipe token) needs its entry in stepDocs the same way (its doc, and its Params and Example lines), and an entry in stepArgs when a
// parameter of it names an entry of the document (#ai's name=, a transform). Only a new kind of hint
// or of ref needs frontend code: the unions of frontend/src/js/manage/config-schema.ts, which the
// typecheck holds the generated file to.
//
// D210's fold reads the schema's prose (yamlProsePath), so what the server folds and what the
// editor's box wraps cannot disagree.

import (
	"encoding"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"sync"
	"unicode/utf8"

	"drr/aitx"
	"drr/engine"
	"drr/ingest"
	"drr/mod"
)

// The node kinds, frontend/src/js/manage/config-schema.ts's NodeKind.
const (
	kindText   = "text"
	kindInt    = "int"
	kindBool   = "bool"
	kindList   = "list"
	kindMap    = "map"
	kindRecord = "record"
)

// refKinds are config-schema.ts's RefKind: the kinds of choices a ref takes from the open
// document, from the nodes marked source of the same kind.
var refKinds = []string{"recipe", "transform", "tag", "feed"}

// specPath is the transforms' entry, a text holding a spec in YAML: its node's yaml is the spec's
// schema.
const specPath = "transforms.*"

// schemaNode is one node of the schema, emitted as config-schema.ts's SchemaNode: its kind, its
// doc and its Default, Limits and Example lines (a member's only), its hints, and its yaml (a text holding YAML), item (a list's item or a
// map's entry) or fields (a record's members, in document order).
type schemaNode struct {
	Kind, Doc   string
	Values      []string
	Default     string
	Limits      string
	Example     string
	Ref, Source string
	Prose, Step bool
	Required    bool
	YAML        *schemaNode
	Label       []string
	Item        *schemaNode
	Fields      []schemaField
}

type schemaField struct {
	Name string
	Node *schemaNode
}

// field is n's member named name, nil without one.
func (n *schemaNode) field(name string) *schemaNode {
	for _, f := range n.Fields {
		if f.Name == name {
			return f.Node
		}
	}
	return nil
}

// fieldDoc is one entry of fieldDocs, copied onto its node: a member's one-line doc (required on
// a member, refused on an item or entry), its Default, Limits and Example lines (a member's only,
// each optional) and its hints. Values are fixed choices; Ref takes its
// choices from the nodes whose Source is of the same kind (a map's keys or a text's values); Prose
// is wrapped by the box and folded by the server; Step is a pipe or ingest step; Required marks a
// member the validator refuses empty in a new entry (D216: the editor's ＋ New entry
// writes it, empty; TestConfigSchemaRequiredMatchesValidator holds each mark to the validator, a
// spec key's to aitx.Parse); Label names the members that name a list's item. Kind is given only
// where the Go type cannot tell it: a spec's keys, whose list or map holds text, and a member
// whose JSON is not its Go type's shape (a time.Time, say: text, int or bool), which fails until
// its entry gives one.
//
// Writing rules (D218), the mechanical ones held by checkDoc and checkLine in the tests:
//   - Doc: one or two plain sentences, what the member does and then its trap (a deletion, a paid
//     call, a silent no-op, an interaction); one line, ending with a period, with no double quote;
//     its first sentence alone says what it does. "Optional:" is not written: the card says which
//     members are required.
//   - Default: what an absent, empty or 0 value means, only where that is not obvious; inheritance
//     goes here ("the recipe's pipe"), not in the prose.
//   - Limits: ranges with units, lengths, counts, the characters a name takes, and where the reader
//     refuses what the CLI accepts.
//   - Example: the value exactly as the document holds it, in YAML, with example.com for any host.
//   - Each line is a fragment: one line, no closing period, no double quote, not blank when present.
//   - Wording: "the default recipe" in prose, default only for the name itself; cost as "one paid
//     Claude API call each"; placement as the closing sentence "Place it before #sanitize." or
//     "Place it after #sanitize."; "each new article" wherever a step costs per article.
type fieldDoc struct {
	Kind, Doc   string
	Default     string
	Limits      string
	Example     string
	Values      []string
	Ref, Source string
	Prose, Step bool
	Required    bool
	Label       []string
}

// fieldDocs is what the editor's cards say of each member: its doc, its Default, Limits and Example
// lines, and its hints. A doc is one plain sentence or two, for the person editing the document:
// what the member does, then its trap; a unit, default or range goes on its labelled line. The
// rules are on fieldDoc.
var fieldDocs = map[string]fieldDoc{
	"version":    {Doc: "The document's format version; leave it at 1."},
	"dedup_days": {Doc: "Days a seen article is remembered so a repost is not stored again, for every feed without its own; 0 means 30."},
	"recipes": {Source: "recipe", Doc: "Named sets of ingest, pipe and secrets that feeds share. " +
		"A feed without a recipe uses default, and what a recipe leaves empty comes from default."},
	"recipes.*.ingest": {Step: true, Doc: "How the recipe's feeds are fetched: #feed, #digest or a shell command; empty uses default's."},
	"recipes.*.pipe": {Doc: "The steps each new article goes through, in order: built-in steps or shell commands. " +
		"Empty uses default's; in any other recipe, #default stands for default's steps."},
	"recipes.*.pipe.*":  {Step: true},
	"recipes.*.secrets": {Doc: "The secret scopes of drr.yaml whose values the recipe's commands may read; empty uses default's."},
	"watch": {Doc: "Keyword watch rules, each a lane in the reader: a name, then the conditions an article must all meet " +
		"(title=/re/, content=/re/, any=/re/, lang=en,es, min_words=N)."},
	"transforms": {Source: "transform", Doc: "AI transforms: a name, then its spec in YAML. " +
		"#ai name=<name> rewrites articles with one, the one named summary (use: summary) writes the feeds' summaries, " +
		"and digests use theirs."},
	"transforms.*.use": {Kind: kindText, Values: []string{string(aitx.UseRewrite), string(aitx.UseSummary), string(aitx.UseDigest)},
		Doc: "What the transform is for: rewrite (the #ai step, the default), summary or digest."},
	"transforms.*.prompt": {Kind: kindText, Prose: true, Required: true, Doc: "The instructions the model follows, in plain words."},
	"transforms.*.fields": {Kind: kindMap, Required: true, Doc: "The answer's fields: a name, then its type (text, verbatim, code, link, image, ref or bool, " +
		"with ? when optional) or {list: {…}} of such fields."},
	"transforms.*.template": {Kind: kindText, Required: true, Doc: "The HTML the answer is rendered into, with each field as {{.name}}."},
	"transforms.*.title": {Kind: kindText, Doc: "Optional: a template for the article's new title, with each field as {{.name}}. " +
		"A summary takes none."},
	"transforms.*.dedup": {Kind: kindList, Doc: "Optional, rewrites only: the answer's fields that identify a deal, " +
		"so a copy another feed stored in the last 7 days is stored read."},
	"categories":        {Doc: "The category tree, each branch after its parent: the topics an AI model sorts articles into."},
	"categories.*":      {Label: []string{"id", "path"}},
	"categories.*.id":   {Doc: "The branch's id, which keeps a renamed branch the same branch. A new branch has none."},
	"categories.*.path": {Required: true, Doc: "The branch's place in the tree: its parents' names and its own, joined by /."},
	"categories.*.description": {Prose: true, Doc: "What belongs in the branch, in plain words: the instructions the sorting model follows, " +
		"at most 600 characters."},
	"categories.*.tags":    {Doc: "Tags whose feeds' articles are sorted only within this branch and its sub-branches."},
	"categories.*.tags.*":  {Ref: "tag"},
	"categories.*.feeds":   {Doc: "Feeds, by URL, whose articles are sorted only within this branch and its sub-branches."},
	"categories.*.feeds.*": {Ref: "feed"},
	"categories.*.closed": {Doc: "When true, only the articles of the branch's own tags and feeds, " +
		"and of its sub-branches', are filed in it."},
	"categories.*.tier": {Values: tierValues(), Doc: "A fixed relevance tier for the branch's articles, in place of the model's score " +
		"and inherited by its sub-branches; none clears it."},
	"relevance_profile": {Prose: true, Doc: "What you want to read, in plain words: each sorted article is scored skip, maybe, read or must " +
		"against it. At most 2,000 characters."},
	"category_sources": {Doc: "The tags and feeds whose articles are sorted over the whole tree. " +
		"Nothing is sorted until a tag or feed is claimed here or by a branch."},
	"category_sources.tags":    {Doc: "Tags whose feeds' articles are sorted over the whole tree."},
	"category_sources.tags.*":  {Ref: "tag"},
	"category_sources.feeds":   {Doc: "Feeds, by URL, whose articles are sorted over the whole tree."},
	"category_sources.feeds.*": {Ref: "feed"},
	"feeds":                    {Doc: "Every feed, each a source of articles with its own settings."},
	"feeds.*":                  {Label: []string{"id", "title"}},
	"feeds.*.id":               {Doc: "The feed's id, which keeps the feed the same when its URL changes. A new feed has none."},
	"feeds.*.title":            {Required: true, Doc: "The feed's name in the reader."},
	"feeds.*.url": {Source: "feed", Required: true, Doc: "The address the feed's ingest fetches; " +
		"a #digest feed's is digest:<tags>?lang=<language>."},
	"feeds.*.tag": {Source: "tag", Ref: "tag", Doc: "The tag the reader groups the feed under, which digests and category sources " +
		"also name: lowercase letters, digits, _ and /."},
	"feeds.*.recipe": {Ref: "recipe", Doc: "The recipe the feed uses; empty uses default."},
	"feeds.*.ingest": {Step: true, Doc: "Overrides the recipe's ingest: #feed, #digest or a shell command; empty uses the recipe's."},
	"feeds.*.pipe": {Doc: "Overrides the recipe's pipe with these steps, in order; " +
		"#default stands for the recipe's steps, and empty uses them as they are."},
	"feeds.*.pipe.*":  {Step: true},
	"feeds.*.secrets": {Doc: "Secret scopes granted to the feed's commands in place of the recipe's; empty uses the recipe's."},
	"feeds.*.no_title": {Doc: "Hides the article's heading in the reader, for sources whose title repeats " +
		"the text's first line."},
	"feeds.*.expire_days": {Doc: "Days an article is kept after it is fetched; 0 keeps it forever, and a saved article is never expired."},
	"feeds.*.dedup_days": {Doc: "Days a seen article is remembered so a repost is not stored again; " +
		"0 uses the document's dedup_days, -1 turns it off."},
	"feeds.*.dedup_title": {Doc: "Also counts an article as a repost when its title was seen before, " +
		"for feeds that repost under a new id; no effect with no_title or with dedup_days -1."},
	"feeds.*.check_minutes": {Doc: "The least gap between two checks of the feed, in minutes, at most 1440; 0 lets drr decide."},
	"feeds.*.summarize": {Doc: "Writes an AI summary of each new article; it needs an AI key (ai-key-file) " +
		"and a stored transform named summary (use: summary)."},
}

// tierValues are a branch's tier choices: the engine's tier names, then none, which clears it.
func tierValues() []string {
	var v []string
	for t := engine.TierSkip; t <= engine.TierMust; t++ {
		v = append(v, engine.TierName(t))
	}
	return append(v, "none")
}

// stepText is one entry of stepDocs: a step's doc and its Params and Example lines, written by
// fieldDoc's rules (Params: each parameter as name=default, or name=<what> where there is none).
type stepText struct{ Doc, Params, Example string }

// stepDocs is the text of each built-in step: mod.Builtins(), #default (pipeDefault, the one pipe
// token that is not a module) and ingest.Builtins(). Its doc and lines follow the writing rules on
// fieldDoc (D218).
var stepDocs = map[string]stepText{
	"#ai":          {Doc: "Rewrites the article with a stored AI transform: #ai name=<transform>."},
	"#dedupmedia":  {Doc: "Removes repeated pictures, videos and audio from the article, keeping the best copy of each."},
	"#embed":       {Doc: "Turns embedded players (YouTube, Vimeo and others) into links, which the sanitizer would remove."},
	"#enclosure":   {Doc: "Adds the media a feed attaches to an item (enclosures, Media RSS, podcast images) at the top of the article."},
	"#filter":      {Doc: "Drops articles by title, content or link pattern, word count or language: drop_title=/re/, keep_lang=en,es and others."},
	"#minify":      {Doc: "Minifies the article's HTML."},
	"#readability": {Doc: "Replaces a teaser with the whole article read from its web page; selector= picks the parts to keep."},
	"#sanitize":    {Doc: "Cleans the article's HTML down to safe elements and attributes; a pipe without it is accepted with a warning."},
	"#selfhost":    {Doc: "Downloads the article's pictures, videos and audio and serves them from drr; place it after #sanitize."},
	"#strip": {Doc: "Removes boilerplate by selector (select=) or by a pattern a whole block matches (block=), " +
		"and keeps the article whole when that would remove too much."},
	"#unlazy":  {Doc: "Recovers lazy-loaded pictures and media by moving their real address into src."},
	"#untrack": {Doc: "Removes tracking pixels, the tracking parameters of links and the WordPress footer saying where a post appeared first."},
	"#feed":    {Doc: "Fetches the URL as an RSS, Atom or RDF feed, finding the feed of a web page; the default ingest."},
	"#digest":  {Doc: "Writes one digest edition a day over the articles of the tags and feeds its digest: URL names."},
	pipeDefault: {Doc: "Runs the recipe's steps in its place, so the feed's own steps go before or after them; " +
		"in a recipe's pipe it stands for the default recipe's steps, and the default recipe cannot use it."},
}

// stepArg is a built-in step's parameter that names an entry of the document: the parameter's
// name and the ref kind (refKinds) of what it names, emitted as config-schema.ts's StepDoc.arg. The
// editor offers the step once more with it for each name of that kind the document holds
// (D214).
type stepArg struct {
	Name, Ref string
}

// stepArgs are the built-in steps' parameters that name an entry of the document, by step;
// TestConfigStepArgs holds each to stepDocs, the schema's sources and the step's own reading.
var stepArgs = map[string]stepArg{
	mod.AIStep: {Name: "name", Ref: "transform"},
}

// stepDoc is one built-in step, emitted as config-schema.ts's StepDoc: Arg is its stepArgs entry,
// nil without one.
type stepDoc struct {
	Name, Doc, Params, Example string
	Ingest                     bool
	Arg                        *stepArg
}

// configSteps are the built-in steps of stepDocs, sorted by name; an ingest names an Ingest one, a
// pipe the others. TestConfigSchemaCoversEveryStep holds stepDocs to the registries: a test
// binary's also hold the steps its tests register.
func configSteps() []stepDoc {
	ingests := ingest.Builtins()
	var out []stepDoc
	for _, name := range slices.Sorted(maps.Keys(stepDocs)) {
		t := stepDocs[name]
		s := stepDoc{Name: name, Doc: t.Doc, Params: t.Params, Example: t.Example, Ingest: slices.Contains(ingests, name)}
		if a, ok := stepArgs[name]; ok {
			s.Arg = &a
		}
		out = append(out, s)
	}
	return out
}

// configSchema is the document's schema, configSchemaOf over configDoc with fieldDocs, built once.
// An incomplete table panics at the first use, which TestConfigSchemaCoversEveryMember reaches
// first.
var configSchema = sync.OnceValue(func() *schemaNode {
	n, err := configSchemaOf(reflect.TypeFor[configDoc](), fieldDocs)
	if err != nil {
		panic(err)
	}
	return n
})

// configSchemaOf is the schema of the document of type t, with docs' docs and hints: an error
// names every member without a doc, every entry that names nothing and every hint its node
// cannot take.
func configSchemaOf(t reflect.Type, docs map[string]fieldDoc) (*schemaNode, error) {
	b := schemaBuild{docs: docs, used: map[string]bool{}}
	root := b.node(t, "", false)
	for _, k := range slices.Sorted(maps.Keys(docs)) {
		if !b.used[k] {
			b.fail(k, "names no member, item or entry of the document")
		}
	}
	if len(b.errs) > 0 {
		slices.Sort(b.errs)
		return nil, fmt.Errorf("the configuration schema (fieldDocs, config_schema.go):\n  %s", strings.Join(b.errs, "\n  "))
	}
	return root, nil
}

type schemaBuild struct {
	docs map[string]fieldDoc
	used map[string]bool
	errs []string
}

func (b *schemaBuild) fail(path, msg string) { b.errs = append(b.errs, path+": "+msg) }

func schemaPath(path, seg string) string {
	if path == "" {
		return seg
	}
	return path + "." + seg
}

// node is the node of a value of type t at path; a member's node needs a doc.
func (b *schemaBuild) node(t reflect.Type, path string, member bool) *schemaNode {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if why := opaqueType(t); why != "" {
		// Its JSON is not its Go type's shape: only the table can say what the operator writes.
		n := &schemaNode{Kind: b.docs[path].Kind}
		switch n.Kind {
		case kindText, kindInt, kindBool:
		case "":
			b.fail(path, why+": give its kind (text, int or bool) in fieldDocs")
		default:
			b.fail(path, why+": its kind in fieldDocs is text, int or bool")
		}
		b.apply(n, path, member, true)
		return n
	}
	n := &schemaNode{}
	switch t.Kind() {
	case reflect.String:
		n.Kind = kindText
	case reflect.Bool:
		n.Kind = kindBool
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		n.Kind = kindInt
	case reflect.Slice:
		if t == reflect.TypeFor[jsontext.Value]() {
			b.fail(path, "a raw JSON value has no kind (only the root's out is left out)")
			break
		}
		n.Kind, n.Item = kindList, b.node(t.Elem(), schemaPath(path, "*"), false)
	case reflect.Map:
		if t.Key().Kind() != reflect.String {
			b.fail(path, "a map's keys must be text")
		}
		n.Kind, n.Item = kindMap, b.node(t.Elem(), schemaPath(path, "*"), false)
	case reflect.Struct:
		n.Kind = kindRecord
		b.fields(n, t, path)
	default:
		b.fail(path, fmt.Sprintf("a %s has no kind in the schema", t))
	}
	if path == specPath {
		if n.Kind != kindText {
			b.fail(path, "a transform's spec is a text")
		}
		n.YAML = b.spec()
	}
	b.apply(n, path, member, false)
	return n
}

// opaqueInterfaces are the encoder's hooks: a type that has one writes or reads JSON of its own
// shape, whatever its Go type.
var opaqueInterfaces = []reflect.Type{
	reflect.TypeFor[json.Marshaler](), reflect.TypeFor[json.MarshalerTo](),
	reflect.TypeFor[json.Unmarshaler](), reflect.TypeFor[json.UnmarshalerFrom](),
	reflect.TypeFor[encoding.TextMarshaler](), reflect.TypeFor[encoding.TextAppender](),
	reflect.TypeFor[encoding.TextUnmarshaler](),
}

// opaqueType says why t's JSON cannot be read from its Go type ("" when it can): a type with
// its own JSON or text encoding (a time.Time), a []byte (base64 text), or a struct with no
// member the encoder writes. Such a member would otherwise get a wrong kind silently.
func opaqueType(t reflect.Type) string {
	for _, i := range opaqueInterfaces {
		if t.Implements(i) || reflect.PointerTo(t).Implements(i) {
			return fmt.Sprintf("a %s has its own JSON (%s)", t, i)
		}
	}
	switch {
	case t.Kind() == reflect.Slice && t.Elem().Kind() == reflect.Uint8:
		return fmt.Sprintf("a %s is written as base64 text", t)
	case t.Kind() == reflect.Struct && !slices.ContainsFunc(slices.Collect(t.Fields()), func(f reflect.StructField) bool {
		return f.IsExported() || f.Anonymous
	}):
		return fmt.Sprintf("a %s has no member the encoder writes", t)
	}
	return ""
}

// fields adds t's members to n, inlining an embedded struct's as the encoder writes them.
func (b *schemaBuild) fields(n *schemaNode, t reflect.Type, path string) {
	for f := range t.Fields() {
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		if et := f.Type; f.Anonymous && name == "" {
			for et.Kind() == reflect.Pointer {
				et = et.Elem()
			}
			if et.Kind() == reflect.Struct {
				b.fields(n, et, path)
				continue
			}
		}
		if !f.IsExported() || name == "-" {
			continue
		}
		if name == "" {
			name = f.Name
		}
		p := schemaPath(path, name)
		if p == "out" && f.Type == reflect.TypeFor[jsontext.Value]() {
			continue // srr's syndication, which drr never writes (configDoc.Out)
		}
		if n.field(name) != nil {
			b.fail(p, "the member is declared twice")
			continue
		}
		n.Fields = append(n.Fields, schemaField{Name: name, Node: b.node(f.Type, p, true)})
	}
}

// spec is a transform spec's schema: a record of aitx.SpecKeys, each one's kind from fieldDocs,
// since aitx.Parse reads them in a switch and no Go type holds them; a list or a map holds text.
func (b *schemaBuild) spec() *schemaNode {
	n := &schemaNode{Kind: kindRecord}
	for _, k := range aitx.SpecKeys {
		p := schemaPath(specPath, k)
		f := &schemaNode{Kind: b.docs[p].Kind}
		switch f.Kind {
		case kindList, kindMap:
			f.Item = &schemaNode{Kind: kindText}
			b.apply(f.Item, schemaPath(p, "*"), false, false)
		case kindText, kindInt, kindBool:
		default:
			b.fail(p, fmt.Sprintf("kind %q: a spec key's kind is text, int, bool, list or map", f.Kind))
		}
		b.apply(f, p, true, true)
		n.Fields = append(n.Fields, schemaField{Name: k, Node: f})
	}
	return n
}

// apply copies path's entry onto n, refusing what n cannot take. With tableKind (a spec key, an
// opaque type) n's kind came from the entry; any other node's comes from its Go type.
func (b *schemaBuild) apply(n *schemaNode, path string, member, tableKind bool) {
	d, ok := b.docs[path]
	if ok {
		b.used[path] = true
	}
	switch {
	case member && d.Doc == "":
		b.fail(path, "no doc: write its one-line doc in fieldDocs")
	case !member && d.Doc != "":
		b.fail(path, "a list's item or a map's entry takes no doc or lines")
	case !member && (d.Default != "" || d.Limits != "" || d.Example != ""):
		b.fail(path, "a list's item or a map's entry takes no doc or lines")
	}
	if d.Kind != "" && !tableKind {
		b.fail(path, "the kind comes from the Go type")
	}
	n.Doc, n.Values, n.Ref, n.Source, n.Prose, n.Step, n.Label = d.Doc, d.Values, d.Ref, d.Source, d.Prose, d.Step, d.Label
	n.Default, n.Limits, n.Example = d.Default, d.Limits, d.Example
	n.Required = d.Required
	if n.Required && !member {
		b.fail(path, "only a member is required, not a list's item or a map's entry")
	}
	text := n.Kind == kindText
	if (len(n.Values) > 0 || n.Prose || n.Step) && !text {
		b.fail(path, "values, prose and step are a text's hints")
	}
	if n.Ref != "" && (!text || !slices.Contains(refKinds, n.Ref)) {
		b.fail(path, fmt.Sprintf("ref %q: a text's ref is one of %s", n.Ref, strings.Join(refKinds, ", ")))
	}
	if n.Source != "" && (!text && n.Kind != kindMap || !slices.Contains(refKinds, n.Source)) {
		b.fail(path, fmt.Sprintf("source %q: a text's or a map's source is one of %s", n.Source, strings.Join(refKinds, ", ")))
	}
	for _, l := range n.Label {
		if n.field(l) == nil {
			b.fail(path, fmt.Sprintf("label %q names no member of the item", l))
		}
	}
}

// schemaAt is the node at path (member names, sequence indexes and map keys from the root, as
// yamlPair spells them; * matches an index or a key), through records' fields and items only:
// never into a text's yaml, since a spec is one text to the server. nil off the schema.
func schemaAt(path []string) *schemaNode {
	n := configSchema()
	for _, seg := range path {
		switch {
		case n.Kind == kindRecord:
			n = n.field(seg)
		case n.Kind == kindMap, n.Kind == kindList && (seg == "*" || seg != "" && strings.Trim(seg, "0123456789") == ""):
			n = n.Item
		default:
			return nil
		}
		if n == nil {
			return nil
		}
	}
	return n
}

// tsWidth is the line width prettier keeps the generated file within (frontend/.prettierrc).
const tsWidth = 120

// configSchemaTS is config-schema.gen.ts: the schema and the built-in steps as TypeScript literals
// typed by manage/config-schema.ts's SchemaNode and StepDoc, members in document order, laid out as
// prettier (format-check-fe) keeps them. A node with a doc, a yaml, an item, fields or a label is
// written one member a line, any other on one line; a false flag, an empty list and an empty doc
// are left out, so each literal satisfies SchemaNode's optional `true` members. A step's arg, when
// it has one, is written on one line after its ingest flag.
func configSchemaTS() ([]byte, error) {
	root, err := configSchemaOf(reflect.TypeFor[configDoc](), fieldDocs)
	if err != nil {
		return nil, err
	}
	var w tsWriter
	w.WriteString(`// Code generated by drr gen-ts (backend/config_schema.go); DO NOT EDIT.
//
// The configuration document's schema, which the configuration editor's assists read: each
// member's kind from the Go types of the document, its doc, Default, Limits and Example lines and
// hints from fieldDocs, and the built-in steps' docs, Params and Example lines from stepDocs, with
// the parameter that names an entry from stepArgs.
// Regenerate with ` + "`make generate`; `make verify`" + ` fails when this file is stale.

import type { SchemaNode, StepDoc } from "./manage/config-schema"

`)
	const head = "export const CONFIG_SCHEMA: SchemaNode = "
	w.WriteString(head)
	w.node(root, "", len(head))
	w.WriteString("\n\nexport const CONFIG_STEPS: StepDoc[] = [\n")
	for _, s := range configSteps() {
		fmt.Fprintf(&w, "   {\n      name: %s,\n      doc: %s,\n", w.str(s.Name), w.str(s.Doc))
		if s.Params != "" {
			fmt.Fprintf(&w, "      params: %s,\n", w.str(s.Params))
		}
		if s.Example != "" {
			fmt.Fprintf(&w, "      example: %s,\n", w.str(s.Example))
		}
		fmt.Fprintf(&w, "      ingest: %t,\n", s.Ingest)
		if s.Arg != nil {
			fmt.Fprintf(&w, "      arg: { name: %s, ref: %s },\n", w.str(s.Arg.Name), w.str(s.Arg.Ref))
		}
		w.WriteString("   },\n")
	}
	w.WriteString("]\n")
	if w.err != nil {
		return nil, w.err
	}
	return []byte(w.String()), nil
}

// tsWriter writes the generated file and keeps its first error: a string that is not UTF-8.
type tsWriter struct {
	strings.Builder
	err error
}

// str is s as a double-quoted string literal (JSON's, which is TypeScript's).
func (w *tsWriter) str(s string) string {
	q, err := jsontext.AppendQuote(nil, s)
	if err != nil && w.err == nil {
		w.err = fmt.Errorf("config schema: %q: %w", s, err)
	}
	return string(q)
}

// strs is ss as an array literal on one line.
func (w *tsWriter) strs(ss []string) string {
	q := make([]string, len(ss))
	for i, s := range ss {
		q[i] = w.str(s)
	}
	return "[" + strings.Join(q, ", ") + "]"
}

// node writes n as an object literal starting at column col of a line indented by ind.
func (w *tsWriter) node(n *schemaNode, ind string, col int) {
	flat := []string{"kind: " + w.str(n.Kind)} // in SchemaNode's order
	if n.Doc != "" {
		flat = append(flat, "doc: "+w.str(n.Doc))
	}
	if len(n.Values) > 0 {
		flat = append(flat, "values: "+w.strs(n.Values))
	}
	for _, l := range [...]struct{ key, text string }{{"default", n.Default}, {"limits", n.Limits}, {"example", n.Example}} {
		if l.text != "" {
			flat = append(flat, l.key+": "+w.str(l.text))
		}
	}
	if n.Ref != "" {
		flat = append(flat, "ref: "+w.str(n.Ref))
	}
	if n.Source != "" {
		flat = append(flat, "source: "+w.str(n.Source))
	}
	if n.Prose {
		flat = append(flat, "prose: true")
	}
	if n.Step {
		flat = append(flat, "step: true")
	}
	if n.Required {
		flat = append(flat, "required: true")
	}
	if n.Doc == "" && n.YAML == nil && len(n.Label) == 0 && n.Item == nil && len(n.Fields) == 0 {
		if one := "{ " + strings.Join(flat, ", ") + " }"; col+utf8.RuneCountInString(one+",") <= tsWidth {
			w.WriteString(one)
			return
		}
	}
	in := ind + "   "
	w.WriteString("{\n")
	for _, m := range flat {
		w.WriteString(in + m + ",\n")
	}
	if n.YAML != nil {
		w.WriteString(in + "yaml: ")
		w.node(n.YAML, in, len(in+"yaml: "))
		w.WriteString(",\n")
	}
	if len(n.Label) > 0 {
		w.WriteString(in + "label: " + w.strs(n.Label) + ",\n")
	}
	if n.Item != nil {
		w.WriteString(in + "item: ")
		w.node(n.Item, in, len(in+"item: "))
		w.WriteString(",\n")
	}
	if len(n.Fields) > 0 {
		w.WriteString(in + "fields: {\n")
		fin := in + "   "
		for _, f := range n.Fields {
			key := f.Name
			if !tsIdent(key) {
				key = w.str(key)
			}
			w.WriteString(fin + key + ": ")
			w.node(f.Node, fin, utf8.RuneCountInString(fin+key+": "))
			w.WriteString(",\n")
		}
		w.WriteString(in + "},\n")
	}
	w.WriteString(ind + "}")
}

// tsIdent reports whether s can be an object literal's key unquoted, which prettier then wants.
func tsIdent(s string) bool {
	for i, r := range s {
		if ok := r == '_' || r == '$' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || i > 0 && r >= '0' && r <= '9'; !ok {
			return false
		}
	}
	return s != ""
}
