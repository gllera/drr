package main

// The YAML codec of the configuration editor (D204). The store's `drr store export`
// document is JSON; the operator edits it as YAML, and this file converts both ways.
//
// Writing walks the JSON tokens into a yaml.Node tree, never through a map, so the members keep
// the export's order and the output is byte-stable. Every string is tagged !!str, which makes
// yaml.v3 quote whatever would otherwise read back as another type (yes, null, 1.0, 0x10, ...).
//
// Reading is the hostile side: the YAML arrives over HTTP too. The yaml.Node tree is checked
// before anything is expanded: aliases, anchors, merge keys, duplicate keys, non-string keys,
// a second document and nesting past yamlMaxDepth are refused, each with its line.

import (
	"bytes"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"
)

// yamlMaxDepth is the deepest nesting of mappings and sequences docFromYAML accepts.
const yamlMaxDepth = 64

// yamlError is a refusal of a YAML document, with the 1-based line it concerns (0 when none
// is known). It is errValidation: the operator's document is wrong (D204).
type yamlError struct {
	Line int
	Msg  string
}

func (e *yamlError) Error() string {
	if e.Line <= 0 {
		return e.Msg
	}
	return fmt.Sprintf("line %d: %s", e.Line, e.Msg)
}

func (*yamlError) Unwrap() error { return errValidation }

func yamlErrf(n *yaml.Node, format string, args ...any) *yamlError {
	line := 1
	if n != nil && n.Line > 0 {
		line = n.Line
	}
	return &yamlError{Line: line, Msg: fmt.Sprintf(format, args...)}
}

// pointerToken escapes one JSON pointer reference token (RFC 6901).
func pointerToken(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(s, "~", "~0"), "/", "~1")
}

func splitPointer(p string) []string {
	if p == "" {
		return nil
	}
	parts := strings.Split(p[1:], "/")
	for i, t := range parts {
		parts[i] = strings.ReplaceAll(strings.ReplaceAll(t, "~1", "/"), "~0", "~")
	}
	return parts
}

func commentBlock(lines []string) string {
	out := make([]string, len(lines))
	for i, l := range lines {
		if l == "" {
			out[i] = "#"
		} else {
			out[i] = "# " + l
		}
	}
	return strings.Join(out, "\n")
}

// docToYAML turns a JSON document into YAML. header becomes the head comment of the document and
// notes[pointer] the comment above that member.
func docToYAML(jsonDoc []byte, header []string, notes map[string][]string) ([]byte, error) {
	dec := jsontext.NewDecoder(bytes.NewReader(jsonDoc))
	root, err := yamlBuild(dec, "", notes)
	if err != nil {
		return nil, err
	}
	if _, err := dec.ReadToken(); !errors.Is(err, io.EOF) {
		return nil, errors.New("config yaml: trailing data after the JSON document")
	}
	if len(header) > 0 {
		root.HeadComment = commentBlock(header)
	}
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(&yaml.Node{Kind: yaml.DocumentNode, Content: []*yaml.Node{root}}); err != nil {
		return nil, err
	}
	if err := enc.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func yamlBuild(dec *jsontext.Decoder, ptr string, notes map[string][]string) (*yaml.Node, error) {
	tok, err := dec.ReadToken()
	if err != nil {
		return nil, err
	}
	switch tok.Kind() {
	case '{':
		n := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		for dec.PeekKind() != '}' {
			kt, err := dec.ReadToken()
			if err != nil {
				return nil, err
			}
			name := kt.String()
			key := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: name}
			cptr := ptr + "/" + pointerToken(name)
			if c, ok := notes[cptr]; ok && len(c) > 0 {
				key.HeadComment = commentBlock(c)
			}
			val, err := yamlBuild(dec, cptr, notes)
			if err != nil {
				return nil, err
			}
			n.Content = append(n.Content, key, val)
		}
		if _, err := dec.ReadToken(); err != nil {
			return nil, err
		}
		return n, nil
	case '[':
		n := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
		for i := 0; dec.PeekKind() != ']'; i++ {
			cptr := ptr + "/" + strconv.Itoa(i)
			el, err := yamlBuild(dec, cptr, notes)
			if err != nil {
				return nil, err
			}
			if c, ok := notes[cptr]; ok && len(c) > 0 {
				el.HeadComment = commentBlock(c)
			}
			n.Content = append(n.Content, el)
		}
		if _, err := dec.ReadToken(); err != nil {
			return nil, err
		}
		return n, nil
	case '"':
		s := tok.String()
		n := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: s}
		if strings.Contains(s, "\n") {
			n.Style = yaml.LiteralStyle
			if !literalHolds(s) {
				n.Style = yaml.DoubleQuotedStyle
			}
		}
		return n, nil
	case '0':
		raw := tok.String()
		if i, err := strconv.ParseInt(raw, 10, 64); err == nil {
			return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!int", Value: strconv.FormatInt(i, 10)}, nil
		}
		f, err := strconv.ParseFloat(raw, 64)
		if err != nil {
			return nil, fmt.Errorf("config yaml: number %s out of range", raw)
		}
		txt := strconv.FormatFloat(f, 'f', -1, 64)
		if !strings.ContainsAny(txt, ".") {
			txt += ".0"
		}
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!float", Value: txt}, nil
	case 't', 'f':
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!bool", Value: tok.String()}, nil
	default: // 'n'
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!null", Value: "null"}, nil
	}
}

// literalHolds reports whether yaml.v3 writes s as a literal block that reads back as s. It does not
// for some shapes (a value of newlines only, leading blank lines), which are quoted instead.
func literalHolds(s string) bool {
	b, err := yaml.Marshal(&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Style: yaml.LiteralStyle, Value: s})
	if err != nil {
		return false
	}
	var back string
	return yaml.Unmarshal(b, &back) == nil && back == s
}

var yamlLineRe = regexp.MustCompile(`line (\d+)`)

// yamlParse reads the one document of yamlDoc into a node tree, accepting a BOM and CRLF.
func yamlParse(yamlDoc []byte) (*yaml.Node, error) {
	yamlDoc = bytes.TrimPrefix(yamlDoc, []byte("\xef\xbb\xbf"))
	dec := yaml.NewDecoder(bytes.NewReader(yamlDoc))
	var doc yaml.Node
	if err := dec.Decode(&doc); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, &yamlError{Line: 1, Msg: "the document is empty"}
		}
		return nil, yamlWrapErr(err)
	}
	var extra yaml.Node
	switch err := dec.Decode(&extra); {
	case err == nil:
		// A hand-edited file may end with a bare `---`: an empty second document, which yaml.v3
		// reports as one plain null scalar with no text. Anything else is a real second document.
		if !yamlEmptyDoc(&extra) {
			return nil, yamlErrf(&extra, "only one document is allowed")
		}
		var more yaml.Node
		if err := dec.Decode(&more); !errors.Is(err, io.EOF) {
			if err != nil {
				return nil, yamlWrapErr(err)
			}
			return nil, yamlErrf(&more, "only one document is allowed")
		}
	case !errors.Is(err, io.EOF):
		return nil, yamlWrapErr(err)
	}
	if doc.Kind != yaml.DocumentNode || len(doc.Content) != 1 {
		return nil, &yamlError{Line: 1, Msg: "the document is empty"}
	}
	return doc.Content[0], nil
}

func yamlEmptyDoc(d *yaml.Node) bool {
	if d.Kind != yaml.DocumentNode || len(d.Content) != 1 {
		return false
	}
	c := d.Content[0]
	return c.Kind == yaml.ScalarNode && c.Tag == "!!null" && c.Value == "" && c.Anchor == "" && c.Style == 0
}

// yamlWrapErr is the parser's error at its line. The parser begins some
// messages with that line ("line 3: did not find …"), which is cut from the
// message: Error and the reader's errors view each add it once.
func yamlWrapErr(err error) *yamlError {
	msg := strings.TrimPrefix(err.Error(), "yaml: ")
	line := 1
	if m := yamlLineRe.FindStringSubmatch(msg); m != nil {
		line, _ = strconv.Atoi(m[1])
		msg = strings.TrimPrefix(msg, m[0]+": ")
	}
	return &yamlError{Line: line, Msg: msg}
}

// docFromYAML turns YAML into one compact JSON value.
func docFromYAML(yamlDoc []byte) ([]byte, error) {
	root, err := yamlParse(yamlDoc)
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	enc := jsontext.NewEncoder(&buf)
	if err := yamlEmit(enc, root, 0); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

func yamlEmit(enc *jsontext.Encoder, n *yaml.Node, depth int) error {
	if n.Kind == yaml.AliasNode {
		return yamlErrf(n, "aliases are not allowed")
	}
	if n.Anchor != "" {
		return yamlErrf(n, "anchors are not allowed")
	}
	switch n.Kind {
	case yaml.MappingNode:
		if depth+1 > yamlMaxDepth {
			return yamlErrf(n, "nesting deeper than %d levels", yamlMaxDepth)
		}
		if err := enc.WriteToken(jsontext.BeginObject); err != nil {
			return err
		}
		seen := make(map[string]bool, len(n.Content)/2)
		for i := 0; i+1 < len(n.Content); i += 2 {
			k, v := n.Content[i], n.Content[i+1]
			if k.Kind == yaml.AliasNode {
				return yamlErrf(k, "aliases are not allowed")
			}
			if k.Anchor != "" {
				return yamlErrf(k, "anchors are not allowed")
			}
			if k.Tag == "!!merge" {
				return yamlErrf(k, "merge keys (<<) are not allowed")
			}
			if k.Kind != yaml.ScalarNode || k.Tag != "!!str" {
				return yamlErrf(k, "keys must be strings")
			}
			if seen[k.Value] {
				return yamlErrf(k, "duplicate key %q", k.Value)
			}
			seen[k.Value] = true
			if err := enc.WriteToken(jsontext.String(k.Value)); err != nil {
				return err
			}
			if err := yamlEmit(enc, v, depth+1); err != nil {
				return err
			}
		}
		return enc.WriteToken(jsontext.EndObject)
	case yaml.SequenceNode:
		if depth+1 > yamlMaxDepth {
			return yamlErrf(n, "nesting deeper than %d levels", yamlMaxDepth)
		}
		if err := enc.WriteToken(jsontext.BeginArray); err != nil {
			return err
		}
		for _, c := range n.Content {
			if err := yamlEmit(enc, c, depth+1); err != nil {
				return err
			}
		}
		return enc.WriteToken(jsontext.EndArray)
	case yaml.ScalarNode:
		return yamlEmitScalar(enc, n)
	}
	return yamlErrf(n, "unsupported YAML node")
}

func yamlEmitScalar(enc *jsontext.Encoder, n *yaml.Node) error {
	switch n.Tag {
	case "!!str", "!!timestamp":
		return enc.WriteToken(jsontext.String(n.Value))
	case "!!null":
		return enc.WriteToken(jsontext.Null)
	case "!!bool":
		var b bool
		if err := n.Decode(&b); err != nil {
			return yamlErrf(n, "bad boolean %q", n.Value)
		}
		return enc.WriteToken(jsontext.Bool(b))
	case "!!int":
		var i int64
		if err := n.Decode(&i); err != nil {
			return yamlErrf(n, "integer %q is out of range", n.Value)
		}
		return enc.WriteToken(jsontext.Int(i))
	case "!!float":
		var f float64
		if err := n.Decode(&f); err != nil || f != f || f > 1.7976931348623157e308 || f < -1.7976931348623157e308 {
			return yamlErrf(n, "number %q cannot be written as JSON", n.Value)
		}
		return enc.WriteToken(jsontext.Float(f))
	}
	return yamlErrf(n, "unsupported tag %s", n.Tag)
}

// yamlLineOf gives the 1-based line of the member a JSON pointer names, or 0 when it names none.
func yamlLineOf(yamlDoc []byte, pointer string) int {
	n, err := yamlParse(yamlDoc)
	if err != nil {
		return 0
	}
	line := n.Line
	for _, tok := range splitPointer(pointer) {
		switch n.Kind {
		case yaml.MappingNode:
			var next *yaml.Node
			for i := 0; i+1 < len(n.Content); i += 2 {
				if n.Content[i].Value == tok {
					line, next = n.Content[i].Line, n.Content[i+1]
					break
				}
			}
			if next == nil {
				return 0
			}
			n = next
		case yaml.SequenceNode:
			i, err := strconv.Atoi(tok)
			if err != nil || i < 0 || i >= len(n.Content) || strconv.Itoa(i) != tok {
				return 0
			}
			n = n.Content[i]
			line = n.Line
		default:
			return 0
		}
	}
	return line
}
