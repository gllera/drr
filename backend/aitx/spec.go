// D140: spec.go parses a transform's YAML spec (the AI-transforms design §4.1, §4.3), its use
// included (D156).
package aitx

import (
	"crypto/sha256"
	"fmt"
	"html/template"
	"regexp"
	"slices"
	"strings"
	texttemplate "text/template"

	"gopkg.in/yaml.v3"

	"drr/internal/jsonx"
)

// The caps keep a transform small enough to read in one screen and to send on
// every call (D140, the AI-transforms design §4.3). The byte caps are exported: the configuration cards
// state them and a test holds each card to its constant (D218).
const (
	MaxSpecBytes     = 64 << 10
	MaxPromptBytes   = 16 << 10
	MaxTemplateBytes = 16 << 10
	maxFields        = 32
	// The title template and its output (D151): a headline is one
	// short line, so a longer render keeps the article's own title.
	MaxTitleTemplateBytes = 4 << 10
	maxTitleRunes         = 200
)

// systemPreamble leads a rewrite's system prompt; the operator's prompt
// follows it.
const systemPreamble = `You rewrite one article for a feed reader. The user message is the article: its title on the
first line, then its body as plain text. In the body every link is written [text](lN) and every
image [image iN: alt], where lN and iN are ids. Answer only with JSON that matches the schema.
Set keep to true, and every other field to null or an empty list, when the instructions say the
article should stay as it is. A link or image field takes one of the article's ids, never a URL.
A verbatim field copies text exactly as it appears in the article.

Instructions:
`

// summaryPreamble leads a summary's system prompt in its place
// (D156): the model summarizes, keep means no summary, and a code
// field copies a code block as it is laid out.
const summaryPreamble = `You summarize one article for a feed reader. The user message is the article: its title on the
first line, then its body as plain text. In the body every link is written [text](lN) and every
image [image iN: alt], where lN and iN are ids; code blocks keep their lines, and inside one a
link is plain text and an image is dropped. Answer only with JSON that matches the schema. Set keep
to true only when the article should have no summary, and then set every other field to null or an
empty list; whenever the answer holds a summary, keep is false. A link or image field
takes one of the article's ids, never a URL. A verbatim field copies text exactly as it appears in the article;
a code field copies it with its exact spacing and line breaks.

Instructions:
`

// digestPreamble leads a digest's system prompt (D159): the
// model writes one edition over a numbered window, and a ref field
// takes an article's number. Its second paragraph is the rule for the
// header's period and previous edition (D164), in the wording a live
// test on the operator's store settled: "same subject" dropped a different
// event on the same subject, "same event" did not.
const digestPreamble = `You write one edition of a daily digest for a personal RSS reader. The user message opens with a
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

// Use is what a transform's card is for (D156).
type Use string

// The uses. A rewrite's card replaces the article (the #ai step, D140); a
// summary's is stored beside it and the article is untouched, so it has no
// title template; a digest's (D159) is a whole edition written over a
// window of articles, with no article of its own and no keep.
const (
	UseRewrite Use = "rewrite"
	UseSummary Use = "summary"
	UseDigest  Use = "digest"
)

var (
	nameRe      = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)
	fieldNameRe = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)
)

// FieldType is a declared field's type.
type FieldType string

// The field types. Link and Image answer with an id from the article; Verbatim
// must appear in it, loosely (D143); Code must appear in it with its
// whitespace exact, and only a summary declares one (D156). Ref answers with
// the number of one article of a digest's window, and only a digest declares
// one (D159).
const (
	Text     FieldType = "text"
	Verbatim FieldType = "verbatim"
	Code     FieldType = "code"
	Link     FieldType = "link"
	Image    FieldType = "image"
	Ref      FieldType = "ref"
	Bool     FieldType = "bool"
	List     FieldType = "list"
)

// Field is one declared answer field. Items is set only for List.
type Field struct {
	Name     string
	Type     FieldType
	Optional bool
	Items    []Field
}

// Transform is a parsed, validated transform.
type Transform struct {
	Name     string
	Use      Use
	Prompt   string
	Fields   []Field
	schema   map[string]any
	template string
	tmpl     *template.Template
	// title is the optional title template (D151), plain text:
	// the reader sets a title as text, so html/template's escaping would
	// show up in it. titleTmpl is nil without one.
	title     string
	titleTmpl *texttemplate.Template
	// dedup is the dedup: paths in their order (D184), nil
	// without the key: the answer fields a card's dedup key is made of.
	dedup []dedupPath
	// digest is the sha256 of the spec Parse read (Digest).
	digest [sha256.Size]byte
	// schemaSize is the schema's length marshalled, its share of a batch
	// request's size (batchRequest): measured once, as the schema never
	// changes after Parse.
	schemaSize int
}

// Digest is the sha256 of the spec t was parsed from, the zero array for a
// Transform no Parse built: the process's summary cache keys a card by it,
// so an edit of the summary transform makes every card it holds a miss
// (D157, the summary cache).
func (t *Transform) Digest() [sha256.Size]byte { return t.digest }

// ValidName reports whether name can name a transform.
func ValidName(name string) error {
	if !nameRe.MatchString(name) {
		return fmt.Errorf("transform name %q: must match %s", name, nameRe)
	}
	return nil
}

// System is the system prompt: the use's fixed preamble, then the operator's
// prompt.
func (t *Transform) System() string {
	switch t.Use {
	case UseSummary:
		return summaryPreamble + t.Prompt
	case UseDigest:
		return digestPreamble + t.Prompt
	}
	return systemPreamble + t.Prompt
}

// IsDigest reports whether t is a digest transform (D159).
func (t *Transform) IsDigest() bool { return t.Use == UseDigest }

// SpecKeys are the keys a spec may hold, in the order the spec's documentation gives them
// (D214): the configuration editor's schema documents each, so Parse refuses any key
// they do not list, and TestSpecKeysAreParsed holds each to a case of Parse's switch.
var SpecKeys = []string{"use", "prompt", "fields", "template", "title", "dedup"}

// Parse reads a transform's YAML spec: the keys prompt, fields and template,
// each required, and title (D151), use (D156; rewrite when
// absent) and dedup (D184; a rewrite's only), optional; no
// other (SpecKeys). Fields keep the file's order.
func Parse(name string, spec []byte) (*Transform, error) {
	if err := ValidName(name); err != nil {
		return nil, err
	}
	if len(spec) > MaxSpecBytes {
		return nil, fmt.Errorf("transform %q: spec is %d bytes, over the %d byte cap", name, len(spec), MaxSpecBytes)
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(spec, &doc); err != nil {
		return nil, fmt.Errorf("transform %q: spec: %w", name, err)
	}
	if doc.Kind != yaml.DocumentNode || len(doc.Content) != 1 || doc.Content[0].Kind != yaml.MappingNode {
		return nil, fmt.Errorf("transform %q: spec must be a mapping with prompt, fields and template", name)
	}
	t := &Transform{Name: name, Use: UseRewrite, digest: sha256.Sum256(spec)}
	var fieldsNode, dedupNode *yaml.Node
	seen := map[string]bool{}
	top := doc.Content[0]
	for i := 0; i+1 < len(top.Content); i += 2 {
		k, v := top.Content[i].Value, top.Content[i+1]
		if seen[k] {
			return nil, fmt.Errorf("transform %q: key %q is given twice", name, k)
		}
		seen[k] = true
		if !slices.Contains(SpecKeys, k) {
			last := len(SpecKeys) - 1
			return nil, fmt.Errorf("transform %q: unknown key %q (only %s and %s)", name, k, strings.Join(SpecKeys[:last], ", "), SpecKeys[last])
		}
		switch k {
		case "prompt":
			s, err := textValue(k, v, MaxPromptBytes)
			if err != nil {
				return nil, fmt.Errorf("transform %q: %w", name, err)
			}
			t.Prompt = s
		case "template":
			s, err := textValue(k, v, MaxTemplateBytes)
			if err != nil {
				return nil, fmt.Errorf("transform %q: %w", name, err)
			}
			t.template = s
		case "title":
			s, err := textValue(k, v, MaxTitleTemplateBytes)
			if err != nil {
				return nil, fmt.Errorf("transform %q: %w", name, err)
			}
			t.title = s
		case "fields":
			fieldsNode = v
		case "use":
			u, err := useValue(v)
			if err != nil {
				return nil, fmt.Errorf("transform %q: %w", name, err)
			}
			t.Use = u
		case "dedup":
			dedupNode = v
		default: // a key of SpecKeys no case reads, which TestSpecKeysAreParsed finds
			return nil, fmt.Errorf("transform %q: key %q is not read", name, k)
		}
	}
	if t.Use == UseSummary && t.title != "" {
		return nil, fmt.Errorf("transform %q: title: a summary keeps the article's title", name)
	}
	for _, k := range []string{"prompt", "fields", "template"} {
		if !seen[k] {
			return nil, fmt.Errorf("transform %q: key %q is required", name, k)
		}
	}
	fields, err := parseFields(fieldsNode, "fields", true)
	if err != nil {
		return nil, fmt.Errorf("transform %q: %w", name, err)
	}
	if err := checkUseFields(t.Use, fields); err != nil {
		return nil, fmt.Errorf("transform %q: %w", name, err)
	}
	// A code field is a summary's (D156): a rewrite compacts every
	// <pre> onto one line, so its check would refuse any code that spans
	// lines, and with it the article's whole card.
	if c := codeField(fields); c != "" && t.Use != UseSummary {
		return nil, fmt.Errorf("transform %q: field %q: code fields are for summaries (use: summary)", name, c)
	}
	if dedupNode != nil {
		if t.dedup, err = parseDedup(t.Use, dedupNode, fields); err != nil {
			return nil, fmt.Errorf("transform %q: %w", name, err)
		}
	}
	t.Fields = fields
	t.schema = buildSchema(fields, t.IsDigest())
	b, _ := jsonx.Marshal(t.schema) // maps, strings, bools and lists always marshal
	t.schemaSize = len(b)
	if err := t.compile(); err != nil {
		return nil, fmt.Errorf("transform %q: %w", name, err)
	}
	return t, nil
}

// codeField is the name of the first code field in fields, a list's items
// included, or "" without one.
func codeField(fields []Field) string {
	for _, f := range fields {
		if f.Type == Code {
			return f.Name
		}
		if c := codeField(f.Items); c != "" {
			return c
		}
	}
	return ""
}

// checkUseFields refuses the field types a use does not take (D159):
// ref belongs to a digest alone, and a digest, which has no article, takes
// neither the article's ids nor its text (verbatim, code, link, image); its
// top-level date and count are the templates' own.
func checkUseFields(u Use, fields []Field) error {
	var walk func(fs []Field, top bool) error
	walk = func(fs []Field, top bool) error {
		for _, f := range fs {
			switch {
			case f.Type == Ref && u != UseDigest:
				return fmt.Errorf("field %q: type ref is only for use: digest", f.Name)
			case u == UseDigest && (f.Type == Verbatim || f.Type == Code || f.Type == Link || f.Type == Image):
				return fmt.Errorf("field %q: type %s is not available in a digest", f.Name, f.Type)
			case u == UseDigest && top && (f.Name == "date" || f.Name == "count"):
				return fmt.Errorf("field %q is reserved: a digest's templates get it", f.Name)
			}
			if err := walk(f.Items, false); err != nil {
				return err
			}
		}
		return nil
	}
	return walk(fields, true)
}

// useValue reads the use key: rewrite, summary or digest, nothing else.
func useValue(n *yaml.Node) (Use, error) {
	if n.Kind != yaml.ScalarNode || n.Tag != "!!str" {
		return "", fmt.Errorf("use must be %s, %s or %s", UseRewrite, UseSummary, UseDigest)
	}
	switch u := Use(n.Value); u {
	case UseRewrite, UseSummary, UseDigest:
		return u, nil
	}
	return "", fmt.Errorf("use %q: want %s, %s or %s", n.Value, UseRewrite, UseSummary, UseDigest)
}

// textValue reads a required non-blank string key within its byte cap.
func textValue(key string, n *yaml.Node, limit int) (string, error) {
	if n.Kind != yaml.ScalarNode || n.Tag != "!!str" {
		return "", fmt.Errorf("%s must be text", key)
	}
	if strings.TrimSpace(n.Value) == "" {
		return "", fmt.Errorf("%s is empty", key)
	}
	if len(n.Value) > limit {
		return "", fmt.Errorf("%s is %d bytes, over the %d byte cap", key, len(n.Value), limit)
	}
	return n.Value, nil
}

// parseFields reads one level of the declaration. Lists are allowed only at
// the top, and only there is "keep" reserved (the root's own field).
func parseFields(n *yaml.Node, where string, top bool) ([]Field, error) {
	if n.Kind != yaml.MappingNode || len(n.Content) == 0 {
		return nil, fmt.Errorf("%s must be a non-empty mapping of name to type", where)
	}
	if len(n.Content)/2 > maxFields {
		return nil, fmt.Errorf("%s has %d fields, over the cap of %d", where, len(n.Content)/2, maxFields)
	}
	var out []Field
	seen := map[string]bool{}
	for i := 0; i+1 < len(n.Content); i += 2 {
		name, v := n.Content[i].Value, n.Content[i+1]
		switch {
		case top && name == "keep":
			return nil, fmt.Errorf("field %q is reserved: drr adds it to the schema itself", name)
		case !fieldNameRe.MatchString(name):
			return nil, fmt.Errorf("field %q: name must match %s", name, fieldNameRe)
		case seen[name]:
			return nil, fmt.Errorf("field %q is declared twice", name)
		}
		seen[name] = true
		f := Field{Name: name}
		switch {
		case v.Kind == yaml.ScalarNode:
			typ := v.Value
			if base, ok := strings.CutSuffix(typ, "?"); ok {
				f.Optional, typ = true, base
			}
			f.Type = FieldType(typ)
			switch f.Type {
			case Text, Verbatim, Code, Link, Image, Ref, Bool:
			case List:
				return nil, fmt.Errorf("field %q: a list is written as {list: {name: type}} and is never optional", name)
			default:
				return nil, fmt.Errorf("field %q: unknown type %q (text, verbatim, code, link, image, ref, bool, each optionally with ?, or a list)", name, v.Value)
			}
		case v.Kind == yaml.MappingNode && len(v.Content) == 2 && v.Content[0].Value == "list":
			if !top {
				return nil, fmt.Errorf("field %q: lists do not nest", name)
			}
			items, err := parseFields(v.Content[1], "field "+name+" list", false)
			if err != nil {
				return nil, err
			}
			f.Type, f.Items = List, items
		default:
			return nil, fmt.Errorf("field %q: a type or {list: {name: type}} is expected", name)
		}
		out = append(out, f)
	}
	return out, nil
}
