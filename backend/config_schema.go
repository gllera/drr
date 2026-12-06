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
	"version": {Doc: "The document's format version; leave it at 1.",
		Limits: "a higher number is refused",
	},
	"dedup_days": {Doc: "Days drr remembers an article after its feed last listed it, so a repost is not stored again; feeds with their own dedup_days ignore it.",
		Default: "30 (written as 0 or left out)",
		Limits:  "0–36500 days",
	},
	"recipes": {Source: "recipe",
		Doc: "Named sets of ingest, pipe and secrets that feeds share: a feed without a recipe uses the default recipe, and what a recipe leaves empty comes from the default recipe. The recipe named default always exists, and a recipe a feed names cannot be removed.",
	},
	"recipes.*.ingest": {Step: true,
		Doc:     "How the recipe's feeds are fetched: #feed, #digest (for digest: urls) or a shell command that prints the articles as JSON.",
		Default: "the default recipe's ingest; for the default recipe, #feed",
		Limits:  "in the reader, only a shell command the store already holds",
	},
	"recipes.*.pipe": {Doc: "The steps each new article goes through, in order, built-in steps or shell commands; stored articles are never processed again. In another recipe #default stands for the default recipe's steps, and the default recipe's own pipe should keep #sanitize.",
		Default: "the default recipe's pipe; for the default recipe, no steps at all",
		Limits:  "one #strip in the expanded pipe; in the reader, only shell commands the store already holds",
		Example: "['#readability', '#default']",
	},
	"recipes.*.pipe.*": {Step: true},
	"recipes.*.secrets": {Doc: "The secret scopes of drr.yaml whose values reach the recipe's shell commands as environment variables; a list replaces the default recipe's instead of adding to it.",
		Default: "the default recipe's scopes; for the default recipe, none",
		Limits:  "a scope name has no dot; in the reader, only grants the store already holds",
		Example: "[telegram]",
	},
	"watch": {Doc: "Keyword watch rules, each a lane in the reader: a name, then the conditions an article must all meet: title=, content= or any=/regex/ (/regex/i ignores case, \\s matches a space), lang=en,es and min_words=N. A rule matches only articles fetched after it is set or changed.",
		Limits:  "name 1–64 bytes, no spaces or quotes",
		Example: "cve: title=/CVE-\\d{4}/i lang=en",
	},
	"transforms": {Source: "transform",
		Doc:    "AI transforms: a name, then its spec in YAML. An #ai name= step runs a rewrite transform, the one named summary writes the summaries of feeds with summarize on, and a #digest feed runs the one its url names.",
		Limits: "name 1–64 characters of a–z, 0–9, _ and -, not starting with _ or -; spec at most 64 KiB",
	},
	"transforms.*.use": {Kind: kindText,
		Values:  []string{string(aitx.UseRewrite), string(aitx.UseSummary), string(aitx.UseDigest)},
		Doc:     "What the transform is for: rewrite (run by an #ai name= step), summary (run only under the name summary) or digest (run by a #digest feed). A transform that an #ai step or a digest url names cannot change its use.",
		Default: "rewrite",
	},
	"transforms.*.prompt": {Kind: kindText,
		Prose:    true,
		Required: true,
		Doc:      "The instructions the model follows, in plain words, after a fixed preamble drr adds for the use. The model sees only each field's name and type, so say what each holds and, outside a digest, when to answer keep.",
		Limits:   "at most 16 KiB, not blank",
	},
	"transforms.*.fields": {Kind: kindMap,
		Required: true,
		Doc:      "The answer's fields: a name, then text, verbatim (copied from the article), link or image (one of the article's), bool, code (summaries only) or ref (digests only), with ? when it may be empty, or {list: {…}} of such fields. A digest takes no verbatim, code, link or image.",
		Limits:   "32 fields per level; names start with a–z, then a–z, 0–9 or _, up to 32 characters; lists only at the top level, never with ?; keep is reserved, and date and count in a digest",
		Example:  "offers: {list: {product: text, price: verbatim, link: link?}}",
	},
	"transforms.*.template": {Kind: kindText,
		Required: true,
		Doc:      "A Go html/template the answer renders into: each field is {{.name}}, a list is walked with {{range .name}}…{{end}}, a link or image gives its URL, a ref gives .title, .feed, .link and .href, and a digest also has .date and .count. Saving tries it on sample answers.",
		Limits:   "at most 16 KiB",
		Example:  "{{range .offers}}<p data-drr=product>{{.product}}</p>{{end}}",
	},
	"transforms.*.title": {Kind: kindText,
		Doc:     "A Go text/template over the same data as the template, for the article's new title; an output that is empty or over 200 characters keeps the article's own. A summary takes none.",
		Default: "the article's own title; a digest edition's is Digest — <date>",
		Limits:  "at most 4 KiB",
		Example: "{{(index .offers 0).product}}",
	},
	"transforms.*.dedup": {Kind: kindList,
		Doc:     "Rewrites only: the answer's fields that identify a card, so a card another feed stored in the last 7 days is stored read, unless its own feed stored it too.",
		Limits:  "each <field> or <list>.<field>, all through one list; matches only an answer whose list holds one item",
		Example: "[offers.key, offers.price]",
	},
	"categories": {Doc: "The topic tree the sorting model files claimed articles into, each branch after its parent; nothing is sorted without categorize-key-file in drr.yaml. Adding, removing or changing a branch re-sorts the last 7 days of claimed articles (paid Claude API calls).",
		Limits: "at most 200 branches",
	},
	"categories.*":    {Label: []string{"id", "path"}},
	"categories.*.id": {Doc: "The branch's id, which keeps a renamed branch the same branch. A new branch has none; a stored branch whose id is removed is deleted and added again as new."},
	"categories.*.path": {Required: true,
		Doc:     "The branch's place in the tree: its parents' names, then its own, joined by /. A branch cannot move to another parent: only its own name can change.",
		Limits:  "each name 1–64 bytes, without / or control characters or a space at either end, unique among its siblings ignoring case",
		Example: "science/space",
	},
	"categories.*.description": {Prose: true,
		Doc:    "What belongs in the branch, in plain words: the instructions the sorting model follows. Empty leaves the model only the branch's path to go by.",
		Limits: "at most 600 characters, trimmed",
	},
	"categories.*.tags": {Doc: "Tags the branch claims: the articles of their feeds are filed only in this branch or its sub-branches, never in No category. A branch without sub-branches takes them with no call, so the model gives them no tier.",
		Limits: "32 tags and feeds together; a tag has one holder, a branch or category_sources",
	},
	"categories.*.tags.*": {Ref: "tag"},
	"categories.*.feeds": {Doc: "Feeds, by url, that the branch claims: their articles are filed only in this branch or its sub-branches, even when another holder claims their tag.",
		Limits: "32 tags and feeds together; each url a feed of this document, with one holder",
	},
	"categories.*.feeds.*": {Ref: "feed"},
	"categories.*.closed": {Doc: "When true, the branch and its sub-branches take only the articles of their own tags and feeds; no other article is filed there.",
		Default: "false",
	},
	"categories.*.tier": {Values: tierValues(),
		Doc:     "A fixed relevance tier, in place of the model's, for the articles filed in this branch and in its sub-branches without their own; an article in several such branches takes the highest. The reader filters by tier only while relevance_profile is set.",
		Default: "none, the model's tier",
	},
	"relevance_profile": {Prose: true,
		Doc:     "What you want to read, in plain words: each article the sorting model files with a call is also scored skip, maybe, read or must against it, and one filed without a call stays unscored. Setting or changing it re-sorts the last 7 days (paid Claude API calls).",
		Default: "none, no scoring; emptying it keeps the tiers already given",
		Limits:  "at most 2000 characters, trimmed",
	},
	"category_sources": {Doc: "The tags and feeds whose articles are sorted over the whole tree, an article that fits no branch going to No category. Nothing is sorted until a tag or feed is claimed here or by a branch.",
		Limits: "256 tags and feeds together; each has one holder, here or a branch",
	},
	"category_sources.tags":   {Doc: "Tags whose feeds' articles are sorted over the whole tree."},
	"category_sources.tags.*": {Ref: "tag"},
	"category_sources.feeds": {Doc: "Feeds, by url, whose articles are sorted over the whole tree, even when a branch claims their tag.",
		Limits: "each url a feed of this document",
	},
	"category_sources.feeds.*": {Ref: "feed"},
	"feeds":                    {Doc: "Every feed, each a source of articles with its own settings. Removing an entry deletes the feed with all its articles, saved ones too."},
	"feeds.*":                  {Label: []string{"id", "title"}},
	"feeds.*.id":               {Doc: "The feed's id, which keeps the feed the same when its URL changes. A new feed has none."},
	"feeds.*.title":            {Required: true, Doc: "The feed's name in the reader."},
	"feeds.*.url": {Source: "feed",
		Required: true,
		Doc:      "The address the feed's ingest fetches, unique among feeds. A #digest feed's is digest:<tags and feed ids, none for every feed>?lang=<the edition's language>, with &at=HH:MM in UTC (default 07:00) and &transform=<name> (default digest) optional.",
		Limits:   "a digest url's lang 1–32 characters, at most 256 feed ids",
		Example:  "digest:news,tech,12?lang=English&at=06:00",
	},
	"feeds.*.tag": {Source: "tag",
		Ref:     "tag",
		Doc:     "The tag the reader groups the feed under, which digests and category sources also name. A feed tagged digest is left out of every digest, even one that lists it by id.",
		Limits:  "a–z, 0–9 and _, in parts joined by /; no part empty or all digits",
		Example: "news/tech",
	},
	"feeds.*.recipe": {Ref: "recipe",
		Doc:     "The recipe the feed uses.",
		Default: "the default recipe",
	},
	"feeds.*.ingest": {Step: true,
		Doc:     "Overrides the recipe's ingest: #feed, #digest (for a digest: url) or a shell command that prints the articles as JSON.",
		Default: "the recipe's ingest",
		Limits:  "in the reader, only a shell command the store already holds",
	},
	"feeds.*.pipe": {Doc: "Overrides the recipe's pipe with these steps, in order; #default stands for the recipe's steps, so a pipe without it drops the recipe's #sanitize. Stored articles are never processed again.",
		Default: "the recipe's pipe",
		Limits:  "one #strip in the expanded pipe; in the reader, only shell commands the store already holds",
		Example: "['#readability', '#default']",
	},
	"feeds.*.pipe.*": {Step: true},
	"feeds.*.secrets": {Doc: "Secret scopes whose values reach the feed's shell commands as environment variables, in place of the recipe's.",
		Default: "the recipe's scopes",
		Limits:  "a scope name has no dot; in the reader, only grants the store already holds",
	},
	"feeds.*.no_title": {Doc: "Hides the article's heading in the reader, for sources whose title repeats " +
		"the text's first line."},
	"feeds.*.expire_days": {Doc: "Days an article is kept after it was fetched, read or not; a saved article is never expired. Lowering it deletes the older articles at the next fetch, for good.",
		Default: "0, kept forever",
		Limits:  "0–36500 days",
	},
	"feeds.*.dedup_days": {Doc: "Days drr remembers an article after the feed last listed it, so a repost is not stored again.",
		Default: "0, the top-level dedup_days",
		Limits:  "-1 to 36500 days; -1 remembers only the feed's latest response",
	},
	"feeds.*.dedup_title": {Doc: "Also counts an article as a repost when the feed listed the same title within dedup_days (case and accents ignored), for feeds that repost under a new GUID; it does nothing with no_title or dedup_days -1. A new post with a recurring title, such as a weekly thread, is dropped too."},
	"feeds.*.check_minutes": {Doc: "The least time between two scheduled checks of the feed; Fetch now and the other manual fetches ignore it.",
		Default: "0, every fetch cycle, less often while the feed is quiet or failing",
		Limits:  "0–1440 minutes",
		Example: "360",
	},
	"feeds.*.summarize": {Doc: "Writes an AI summary of each new article, one paid Claude API call each, through the transform named summary and ai-key-file; without them the article is stored as it came. Stored articles are never summarized, and a #digest feed cannot use it.",
		Limits: "articles under summary-min-chars (800 by default) are not summarized",
	},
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
	"#ai": {Doc: "Rewrites each new article with a stored rewrite transform, one paid Claude API call each, keeping the article as fetched when a call fails. It needs ai-key-file, without which the feed is not fetched at all; place it before #sanitize.",
		Params:  "name=<transform>, required",
		Example: "'#ai name=deals'",
	},
	"#dedupmedia": {Doc: "Removes repeated copies of a picture, video or audio file, size variants and image proxies included, keeping the best one; emoji and small icons are left alone. Place it before #sanitize."},
	"#embed":      {Doc: "Replaces the players of YouTube, Vimeo and other known services with a link, and a thumbnail where there is one, since #sanitize removes every embed. Place it before #sanitize."},
	"#enclosure":  {Doc: "Adds at the top of the article the media a feed attaches to an item outside its text (enclosures, Media RSS, podcast images), skipping any it already shows; #feed items only. Place it before #dedupmedia and #sanitize."},
	"#filter": {Doc: "Drops a new article for good when any of its conditions fires: a regex that matches (drop_) or fails to match (keep_) its title, content or link, fewer than min_words words, or a language outside keep_lang.",
		Params:  "drop_title=, keep_title=, drop_content=, keep_content=, drop_link=, keep_link= (each /regex/ or /regex/i, \\s for a space), min_words=N, keep_lang=en,es",
		Example: "'#filter drop_title=/sponsored/i keep_lang=en,es'",
	},
	"#minify": {Doc: "Minifies the article's HTML."},
	"#readability": {Doc: "Replaces each new article's text with the article read from its web page, one page fetch each, keeping the feed's text when the read fails. Place it before #sanitize.",
		Params:  "selector=<CSS selectors> (the parts to keep, instead of the heuristic), source=link (content reads the feed's own text as the page), timeout=20s, maxbody=8MiB, ua=<User-Agent>",
		Example: "'#readability selector=div.entry-content'",
	},
	"#sanitize": {Doc: "Cleans the article's HTML down to safe elements and attributes. A pipe without it, or with a shell step, #readability or #ai after it, is saved with a warning in drr's log."},
	"#selfhost": {Doc: "Downloads each new article's pictures, videos and audio into drr's data dir and serves them from there; a file that fails or is too large keeps its remote address. Place it after #sanitize.",
		Params: "timeout=10m, maxbody=128MiB (capped by drr's max-asset-size)",
	},
	"#strip": {Doc: "Removes boilerplate: the elements a CSS selector matches (select=) or the blocks whose whole text a regex matches (block=), keeping the article whole when that would take too much. One per pipe; place it before #sanitize.",
		Params:  "select=<CSS selectors>, block=/regex/ or /regex/i, max=25 (the percent of the words it may take, 1–100)",
		Example: "'#strip block=/^the post .* first appeared on .*$/i'",
	},
	"#unlazy":  {Doc: "Recovers lazy-loaded pictures, videos and audio, taking their real address from data- attributes, srcset, source elements or noscript fallbacks. Place it before #sanitize, which removes those."},
	"#untrack": {Doc: "Removes tracking pixels, tracking parameters such as utm_ from links and media, and the WordPress footer saying where a post appeared first. Place it after #unlazy and before #sanitize."},
	"#feed":    {Doc: "Fetches the url as an RSS, Atom or RDF feed (not JSON Feed); given a web page, it finds the page's feed and stores that URL in the page's place. Used when no ingest is set."},
	"#digest": {Doc: "Makes the feed a daily digest: at the url's at= time, drr serve sends the articles of the tags and feeds the url names to Claude as one paid batch and stores the answer as one edition. It needs ai-key-file and a use: digest transform.",
		Params:  "in the url, digest:<tags and feed ids>?lang=<language>&at=07:00&transform=digest",
		Example: "digest:news,tech,12?lang=English&at=06:00",
	},
	pipeDefault: {Doc: "Stands for the recipe's steps, so the feed's own steps run before or after them; in a recipe's pipe it stands for the default recipe's steps, which cannot use it. It takes no parameters."},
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
	case !member && (d.Doc != "" || d.Default != "" || d.Limits != "" || d.Example != ""):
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

// tsTab is the tab width of frontend/.prettierrc.
const tsTab = 3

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
			w.WriteString("      " + w.member("      ", "params", s.Params) + ",\n")
		}
		if s.Example != "" {
			w.WriteString("      " + w.member("      ", "example", s.Example) + ",\n")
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

// member is the property key: "text" of an object literal written at indent ind, which prettier
// breaks after the colon when the line, comma included, passes tsWidth. Only a key of at least
// twice prettier's tab width (6 characters, as the repo's prettier does: limits, default, example)
// breaks; a shorter one (doc, values, label) stays on its line, however long the string.
func (w *tsWriter) member(ind, key, text string) string {
	q := w.str(text)
	if len(key) >= 2*tsTab && utf8.RuneCountInString(ind+key+": "+q+",") > tsWidth {
		return key + ":\n" + ind + "   " + q
	}
	return key + ": " + q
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
	in := ind + "   "
	flat := []string{"kind: " + w.str(n.Kind)} // in SchemaNode's order
	if n.Doc != "" {
		flat = append(flat, "doc: "+w.str(n.Doc))
	}
	if len(n.Values) > 0 {
		flat = append(flat, "values: "+w.strs(n.Values))
	}
	for _, l := range [...]struct{ key, text string }{{"default", n.Default}, {"limits", n.Limits}, {"example", n.Example}} {
		if l.text != "" {
			flat = append(flat, w.member(in, l.key, l.text))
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
