// D140: spec.go parses a transform's YAML spec (spec §4.1, §4.3), its use
// included (D156).
package aitx

import (
	"crypto/sha256"
	"fmt"
	"html/template"
	"regexp"
	"strings"
	texttemplate "text/template"

	"gopkg.in/yaml.v3"
)

// The caps keep a transform small enough to read in one screen and to send on
// every call (D140, spec §4.3).
const (
	maxSpecBytes     = 64 << 10
	maxPromptBytes   = 16 << 10
	maxTemplateBytes = 16 << 10
	maxFields        = 32
	// The title template and its output (D151): a headline is one
	// short line, so a longer render keeps the article's own title.
	maxTitleTemplateBytes = 4 << 10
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

// Use is what a transform's card is for (D156).
type Use string

// The uses. A rewrite's card replaces the article (the #ai step, D140); a
// summary's is stored beside it and the article is untouched, so it has no
// title template.
const (
	UseRewrite Use = "rewrite"
	UseSummary Use = "summary"
)

var (
	nameRe      = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,63}$`)
	fieldNameRe = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)
)

// FieldType is a declared field's type.
type FieldType string

// The field types. Link and Image answer with an id from the article; Verbatim
// must appear in it, loosely (D143); Code must appear in it with its
// whitespace exact, and only a summary declares one (D156).
const (
	Text     FieldType = "text"
	Verbatim FieldType = "verbatim"
	Code     FieldType = "code"
	Link     FieldType = "link"
	Image    FieldType = "image"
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
	// digest is the sha256 of the spec Parse read (Digest).
	digest [sha256.Size]byte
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
	if t.Use == UseSummary {
		return summaryPreamble + t.Prompt
	}
	return systemPreamble + t.Prompt
}

// Parse reads a transform's YAML spec: the keys prompt, fields and template,
// each required, and title (D151) and use (D156; rewrite when
// absent), optional; no other. Fields keep the file's order.
func Parse(name string, spec []byte) (*Transform, error) {
	if err := ValidName(name); err != nil {
		return nil, err
	}
	if len(spec) > maxSpecBytes {
		return nil, fmt.Errorf("transform %q: spec is %d bytes, over the %d byte cap", name, len(spec), maxSpecBytes)
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(spec, &doc); err != nil {
		return nil, fmt.Errorf("transform %q: spec: %w", name, err)
	}
	if doc.Kind != yaml.DocumentNode || len(doc.Content) != 1 || doc.Content[0].Kind != yaml.MappingNode {
		return nil, fmt.Errorf("transform %q: spec must be a mapping with prompt, fields and template", name)
	}
	t := &Transform{Name: name, Use: UseRewrite, digest: sha256.Sum256(spec)}
	var fieldsNode *yaml.Node
	seen := map[string]bool{}
	top := doc.Content[0]
	for i := 0; i+1 < len(top.Content); i += 2 {
		k, v := top.Content[i].Value, top.Content[i+1]
		if seen[k] {
			return nil, fmt.Errorf("transform %q: key %q is given twice", name, k)
		}
		seen[k] = true
		switch k {
		case "prompt":
			s, err := textValue(k, v, maxPromptBytes)
			if err != nil {
				return nil, fmt.Errorf("transform %q: %w", name, err)
			}
			t.Prompt = s
		case "template":
			s, err := textValue(k, v, maxTemplateBytes)
			if err != nil {
				return nil, fmt.Errorf("transform %q: %w", name, err)
			}
			t.template = s
		case "title":
			s, err := textValue(k, v, maxTitleTemplateBytes)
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
		default:
			return nil, fmt.Errorf("transform %q: unknown key %q (only use, prompt, fields, template and title)", name, k)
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
	// A code field is a summary's (D156): a rewrite compacts every
	// <pre> onto one line, so its check would refuse any code that spans
	// lines, and with it the article's whole card.
	if c := codeField(fields); c != "" && t.Use != UseSummary {
		return nil, fmt.Errorf("transform %q: field %q: code fields are for summaries (use: summary)", name, c)
	}
	t.Fields = fields
	t.schema = buildSchema(fields)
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

// useValue reads the use key: rewrite or summary, nothing else.
func useValue(n *yaml.Node) (Use, error) {
	if n.Kind != yaml.ScalarNode || n.Tag != "!!str" {
		return "", fmt.Errorf("use must be %s or %s", UseRewrite, UseSummary)
	}
	switch u := Use(n.Value); u {
	case UseRewrite, UseSummary:
		return u, nil
	}
	return "", fmt.Errorf("use %q: want %s or %s", n.Value, UseRewrite, UseSummary)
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
			case Text, Verbatim, Code, Link, Image, Bool:
			case List:
				return nil, fmt.Errorf("field %q: a list is written as {list: {name: type}} and is never optional", name)
			default:
				return nil, fmt.Errorf("field %q: unknown type %q (text, verbatim, code, link, image, bool, each optionally with ?, or a list)", name, v.Value)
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
