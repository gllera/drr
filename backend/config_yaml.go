package main

// The YAML codec of the configuration editor (D204). The store's `drr store export`
// document is JSON; the operator edits it as YAML, and this file converts both ways.
//
// Writing walks the JSON tokens into a yaml.Node tree, never through a map, so the members keep
// the export's order and the output is byte-stable. Every string is tagged !!str, which makes
// yaml.v3 quote whatever would otherwise read back as another type (yes, null, 1.0, 0x10, ...).
// A string with line breaks is a literal block; a long one-line description or profile is a folded
// block wrapped within yamlFoldWidth columns (yamlFold, D210), and the value never changes.
//
// yaml.v3 counts every character above U+FFFF (emoji, flags) as unprintable and double-quotes
// the scalar holding one with \UXXXXXXXX escapes, or a block collapses to a quoted line. So the
// writer swaps each such character for a free private-use placeholder before encoding and back
// after, keeps the result only when reading it back gives the document the plain encoding does,
// and falls back to that plain encoding otherwise (D213).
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
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
)

// yamlMaxDepth is the deepest nesting of mappings and sequences docFromYAML accepts.
const yamlMaxDepth = 64

// yamlFoldWidth is the column a long prose string is wrapped within (D210).
const yamlFoldWidth = 100

// yamlProsePath reports whether the value at path (member names and sequence indexes from the
// root) is prose an operator writes for a model to read: a member the configuration schema marks
// prose, the relevance profile or a category's description, which the editor's box wraps too
// (D214). Only these are folded (D210). Every other string is code or a name (pipe
// steps, selectors, patterns, URLs, commands, titles), where a line break reads as two things, so
// it keeps its one line however long. The position decides, not the name: a watch rule or a
// transform the operator names description is code like the rest, and a transform's spec is one
// text, whatever its prompt is to the box (schemaAt never enters its yaml).
func yamlProsePath(path []string) bool {
	n := schemaAt(path)
	return n != nil && n.Prose
}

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
// notes[pointer] the comment above that member. Characters above U+FFFF are written as themselves
// (yamlPlaceholders, D213).
func docToYAML(jsonDoc []byte, header []string, notes map[string][]string) ([]byte, error) {
	build := func() (*yaml.Node, error) {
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
		return root, nil
	}
	root, err := build()
	if err != nil {
		return nil, err
	}
	plain, err := yamlEncode(root)
	if err != nil {
		return nil, err
	}
	today := yamlFold(root, plain)

	comments := append([]string(nil), header...)
	for _, c := range notes {
		comments = append(comments, c...)
	}
	swap, ok := yamlPlaceholders(root, comments)
	if swap == nil || !ok {
		return today, nil
	}
	// yamlFold changed root's styles: the swapped tree is a fresh one.
	fresh, err := build()
	if err != nil {
		return today, nil
	}
	yamlSwap(fresh, swap)
	plain, err = yamlEncode(fresh)
	if err != nil {
		return today, nil
	}
	pairs := make([]string, 0, 2*len(swap))
	for real, ph := range swap {
		pairs = append(pairs, string(ph), string(real))
	}
	text := []byte(strings.NewReplacer(pairs...).Replace(string(yamlFold(fresh, plain))))
	// The proof: the text must read back as the very document the plain encoding does. A string that
	// starts with U+FEFF is a real input that fails it: yaml.v3 takes it for a byte order mark at any
	// place in the scalar and escapes every character of a double-quoted one, placeholders too.
	want, err := docFromYAML(today)
	if err != nil {
		return today, nil
	}
	if got, err := docFromYAML(text); err != nil || !bytes.Equal(got, want) {
		return today, nil
	}
	return text, nil
}

// yamlPlaceholders maps each distinct rune above U+FFFF in root's scalar values to a private-use
// rune (U+E000..U+F8FF), taken in order of first appearance (a depth-first walk, a key before its
// value), that appears in no scalar or comment of root and in none of comments, so
// swapping the text back cannot touch anything else. yaml.v3 writes such a rune only escaped (its
// is_printable stops at U+FFFF) and a private-use one as itself. It is nil, true when root holds
// none, and nil, false when the area has fewer free runes than there are distinct ones.
func yamlPlaceholders(root *yaml.Node, comments []string) (map[rune]rune, bool) {
	used := make(map[rune]bool)
	var wide []rune
	seen := make(map[rune]bool)
	note := func(s string, scalar bool) {
		for _, r := range s {
			switch {
			case r >= 0xE000 && r <= 0xF8FF:
				used[r] = true
			case scalar && r > 0xFFFF && !seen[r]:
				seen[r] = true
				wide = append(wide, r)
			}
		}
	}
	for _, c := range comments {
		note(c, false)
	}
	var walk func(n *yaml.Node)
	walk = func(n *yaml.Node) {
		if n.Kind == yaml.ScalarNode {
			note(n.Value, true)
		}
		note(n.HeadComment+n.LineComment+n.FootComment, false)
		for _, c := range n.Content {
			walk(c)
		}
	}
	walk(root)
	if len(wide) == 0 {
		return nil, true
	}
	swap := make(map[rune]rune, len(wide))
	next := rune(0xE000)
	for _, r := range wide {
		for next <= 0xF8FF && used[next] {
			next++
		}
		if next > 0xF8FF {
			return nil, false
		}
		swap[r] = next
		next++
	}
	return swap, true
}

// yamlSwap rewrites every scalar of root through swap. A string with line breaks had its block
// style decided on the real text, which yaml.v3 could not write as a block: it is decided again.
func yamlSwap(root *yaml.Node, swap map[rune]rune) {
	if root.Kind == yaml.ScalarNode {
		v := strings.Map(func(r rune) rune {
			if ph, ok := swap[r]; ok {
				return ph
			}
			return r
		}, root.Value)
		if v != root.Value {
			root.Value = v
			root.Style = yamlStrStyle(v)
		}
	}
	for _, c := range root.Content {
		yamlSwap(c, swap)
	}
}

func yamlEncode(root *yaml.Node) ([]byte, error) {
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

// yamlFold rewrites plain, root's encoding, with each long one-line string at a yamlProsePath as a
// folded block (`>-`) wrapped within yamlFoldWidth columns (D210). yaml.v3 has no line
// width to set and writes a folded scalar on one line, so drr wraps it: it reads plain back to find
// each foldable value whose line runs past the width, encodes again with those folded, reads that
// back to find each one's content line, and cuts the line at single spaces between non-spaces. A
// folded block joins its lines with one space, and each cut line is non-empty with no edge space
// (yamlFoldable, yamlWrap), so the value reads back unchanged. The whole result is read back once
// more, and plain is returned unless it is the same document.
func yamlFold(root *yaml.Node, plain []byte) []byte {
	got, err := yamlParse(plain)
	if err != nil {
		return plain
	}
	lines, _ := yamlLines(string(plain))
	folded := 0
	ok := yamlPair(root, got, nil, func(path []string, b, g *yaml.Node) bool {
		// yamlFoldable admits one-line strings with a space only: no number, bool or null.
		if yamlProsePath(path) && yamlFoldable(b.Value) && g.Line >= 1 && g.Line <= len(lines) &&
			utf8.RuneCountInString(lines[g.Line-1]) > yamlFoldWidth {
			b.Style = yaml.FoldedStyle
			folded++
		}
		return true
	})
	if !ok || folded == 0 {
		return plain
	}
	text, err := yamlEncode(root)
	if err != nil {
		return plain
	}
	if got, err = yamlParse(text); err != nil {
		return plain
	}
	lines, seps := yamlLines(string(text))
	wraps := make(map[int][]string, folded)
	ok = yamlPair(root, got, nil, func(_ []string, b, g *yaml.Node) bool {
		if b.Style != yaml.FoldedStyle {
			return true
		}
		// The header `>-` is on g.Line (1-based) and the one content line right below it.
		if g.Style != yaml.FoldedStyle || g.Line < 1 || g.Line >= len(lines) {
			return false
		}
		l := lines[g.Line]
		body := strings.TrimLeft(l, " ")
		pad := l[:len(l)-len(body)]
		if body != b.Value {
			return false
		}
		w := yamlWrap(body, yamlFoldWidth-len(pad))
		for i := range w {
			w[i] = pad + w[i]
		}
		wraps[g.Line] = w
		return true
	})
	if !ok {
		return plain
	}
	var res bytes.Buffer
	for i, l := range lines {
		if w, ok := wraps[i]; ok {
			l = strings.Join(w, "\n")
		}
		res.WriteString(l)
		res.WriteString(seps[i])
	}
	want, err := docFromYAML(plain)
	if err != nil {
		return plain
	}
	if back, err := docFromYAML(res.Bytes()); err != nil || !bytes.Equal(back, want) {
		return plain
	}
	return res.Bytes()
}

// yamlLines splits text into lines where yaml.v3's parser counts them, so that a node's Line n is
// lines[n-1]: at \n, \r\n, \r, U+0085, U+2028 and U+2029. The encoder writes U+2028 and U+2029
// as themselves inside a single-quoted string or a literal block (it escapes \r and U+0085 in a
// scalar), and a header or note comment may hold any of them. seps[i] is the break after lines[i],
// "" after the last.
func yamlLines(text string) (lines, seps []string) {
	from := 0
	for i := 0; i < len(text); {
		w := 0
		switch {
		case strings.HasPrefix(text[i:], "\r\n"):
			w = 2
		case text[i] == '\n' || text[i] == '\r':
			w = 1
		case strings.HasPrefix(text[i:], "\u0085"):
			w = len("\u0085")
		case strings.HasPrefix(text[i:], "\u2028") || strings.HasPrefix(text[i:], "\u2029"):
			w = len("\u2028")
		default:
			i++
			continue
		}
		lines, seps = append(lines, text[from:i]), append(seps, text[i:i+w])
		i += w
		from = i
	}
	return append(lines, text[from:]), append(seps, "")
}

// yamlPair walks built, the tree yamlBuild made, beside got, the tree read back from its encoding,
// and calls fn with each scalar mapping value: its path (yamlProsePath's), the value and the value's
// twin in got. It stops, false, when fn does or the two trees differ in shape.
func yamlPair(built, got *yaml.Node, path []string, fn func(path []string, b, g *yaml.Node) bool) bool {
	if built.Kind != got.Kind || len(built.Content) != len(got.Content) {
		return false
	}
	at := func(tok string) []string { return append(path[:len(path):len(path)], tok) }
	switch built.Kind {
	case yaml.MappingNode:
		for i := 0; i+1 < len(built.Content); i += 2 {
			b, g, p := built.Content[i+1], got.Content[i+1], at(built.Content[i].Value)
			if b.Kind == yaml.ScalarNode {
				if g.Kind != yaml.ScalarNode || !fn(p, b, g) {
					return false
				}
			} else if !yamlPair(b, g, p, fn) {
				return false
			}
		}
	case yaml.SequenceNode:
		for i, b := range built.Content {
			if b.Kind != yaml.ScalarNode && !yamlPair(b, got.Content[i], at(strconv.Itoa(i)), fn) {
				return false
			}
		}
	}
	return true
}

// yamlFoldable reports whether s can be a folded block cut at its spaces: one line, no edge space,
// at least one single space between two non-spaces, and every rune one yaml.v3 writes as itself
// in a block (it writes the others only escaped, in double quotes). The tab and the other line
// breaks (U+0085, U+2028, U+2029) are out: folding would read them differently.
func yamlFoldable(s string) bool {
	if s == "" || s[0] == ' ' || s[len(s)-1] == ' ' {
		return false
	}
	breakable := false
	for i, r := range s {
		switch {
		case r == ' ':
			breakable = breakable || (s[i-1] != ' ' && s[i+1] != ' ')
		case r > ' ' && r < 0x7f, r >= 0xa0 && r <= 0xd7ff && r != 0x2028 && r != 0x2029,
			r >= 0xe000 && r <= 0xfffd && r != 0xfeff:
		default:
			return false
		}
	}
	return breakable
}

// yamlWrap cuts s, which yamlFoldable accepts, at single spaces between two non-spaces into lines
// of at most width code points, greedily: each line takes as many words as fit, and a word longer
// than width is a line of its own.
func yamlWrap(s string, width int) []string {
	var words []string
	from := 0
	for i := 1; i+1 < len(s); i++ {
		if s[i] == ' ' && s[i-1] != ' ' && s[i+1] != ' ' {
			words = append(words, s[from:i])
			from = i + 1
		}
	}
	words = append(words, s[from:])
	var lines []string
	var line strings.Builder
	n := 0
	for _, w := range words {
		wn := utf8.RuneCountInString(w)
		if n > 0 && n+1+wn > width {
			lines = append(lines, line.String())
			line.Reset()
			n = 0
		}
		if n > 0 {
			line.WriteByte(' ')
			n++
		}
		line.WriteString(w)
		n += wn
	}
	return append(lines, line.String())
}

func yamlBuild(dec *jsontext.Decoder, ptr jsontext.Pointer, notes map[string][]string) (*yaml.Node, error) {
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
			cptr := ptr.AppendToken(name)
			if c, ok := notes[string(cptr)]; ok && len(c) > 0 {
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
			cptr := ptr.AppendToken(strconv.Itoa(i))
			el, err := yamlBuild(dec, cptr, notes)
			if err != nil {
				return nil, err
			}
			if c, ok := notes[string(cptr)]; ok && len(c) > 0 {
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
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Style: yamlStrStyle(s), Value: s}, nil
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

// yamlStrStyle is the style of the string s: a literal block when it has line breaks and yaml.v3
// writes it as one that reads back, double quotes when it cannot, and the default otherwise.
func yamlStrStyle(s string) yaml.Style {
	if !strings.Contains(s, "\n") {
		return 0
	}
	if literalHolds(s) {
		return yaml.LiteralStyle
	}
	return yaml.DoubleQuotedStyle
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
func yamlLineOf(yamlDoc []byte, pointer jsontext.Pointer) int {
	root, err := yamlParse(yamlDoc)
	if err != nil {
		return 0
	}
	toks := slices.Collect(pointer.Tokens())
	if line, depth := yamlFind(root, toks); depth == len(toks) {
		return line
	}
	return 0
}

// yamlFind follows toks, a JSON pointer's reference tokens, down from n, a parsed document, as
// far as they name members. It gives how many it followed and the 1-based line of the last member
// it reached (a mapping member's key, a sequence's item), n's own line when it followed none.
func yamlFind(n *yaml.Node, toks []string) (line, depth int) {
	line = n.Line
	for _, tok := range toks {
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
				return line, depth
			}
			n = next
		case yaml.SequenceNode:
			i, err := strconv.Atoi(tok)
			if err != nil || i < 0 || i >= len(n.Content) || strconv.Itoa(i) != tok {
				return line, depth
			}
			n = n.Content[i]
			line = n.Line
		default:
			return line, depth
		}
		depth++
	}
	return line, depth
}
