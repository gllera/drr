// D184: dedup.go reads a rewrite transform's dedup: paths and
// makes an answer's dedup key, which the fetch stores with the article so
// that a copy another feed already stored arrives read.
package aitx

import (
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"strconv"
	"strings"
	"unicode"

	"golang.org/x/text/unicode/norm"
	"gopkg.in/yaml.v3"
)

// dedupPath is one dedup: path: a top-level scalar field (list empty) or a
// scalar field of the list list's items.
type dedupPath struct{ list, field string }

func (p dedupPath) String() string {
	if p.list == "" {
		return p.field
	}
	return p.list + "." + p.field
}

// parseDedup reads the dedup: key against the declared fields: a non-empty
// list of distinct paths, each naming a declared scalar field, at the top or
// as <list>.<field>, all the list paths through the same list. Only a
// rewrite takes one: a summary's card is stored beside its article and a
// digest has no article of its own, so neither has a copy to find.
func parseDedup(u Use, n *yaml.Node, fields []Field) ([]dedupPath, error) {
	if u != UseRewrite {
		return nil, fmt.Errorf("dedup: only a rewrite transform takes one, not use: %s", u)
	}
	if n.Kind != yaml.SequenceNode || len(n.Content) == 0 {
		return nil, fmt.Errorf("dedup must be a non-empty list of field paths, such as [offers.product, offers.price]")
	}
	var (
		out  []dedupPath
		list string
		seen = map[string]bool{}
	)
	for _, v := range n.Content {
		if v.Kind != yaml.ScalarNode || v.Tag != "!!str" {
			return nil, fmt.Errorf("dedup: each path is text, such as offers.price")
		}
		if seen[v.Value] {
			return nil, fmt.Errorf("dedup: path %q is given twice", v.Value)
		}
		seen[v.Value] = true
		p, err := dedupField(v.Value, fields)
		if err != nil {
			return nil, err
		}
		if p.list != "" {
			if list != "" && list != p.list {
				return nil, fmt.Errorf("dedup: paths go through two lists, %s and %s; a key reads one list's item", list, p.list)
			}
			list = p.list
		}
		out = append(out, p)
	}
	return out, nil
}

// dedupField resolves one path against the declared fields.
func dedupField(path string, fields []Field) (dedupPath, error) {
	parts := strings.Split(path, ".")
	if len(parts) > 2 {
		return dedupPath{}, fmt.Errorf("dedup: path %q: a path is <field> or <list>.<field>; lists do not nest", path)
	}
	top := findField(fields, parts[0])
	if top == nil {
		return dedupPath{}, fmt.Errorf("dedup: path %q: no field %q is declared", path, parts[0])
	}
	if len(parts) == 1 {
		if top.Type == List {
			return dedupPath{}, fmt.Errorf("dedup: path %q names a list, not a scalar field: name one of its fields, %s.<field>", path, path)
		}
		return dedupPath{field: top.Name}, nil
	}
	if top.Type != List {
		return dedupPath{}, fmt.Errorf("dedup: path %q: field %q is not a list", path, parts[0])
	}
	if findField(top.Items, parts[1]) == nil {
		return dedupPath{}, fmt.Errorf("dedup: path %q: the %s list declares no field %q", path, parts[0], parts[1])
	}
	return dedupPath{list: top.Name, field: parts[1]}, nil
}

func findField(fields []Field, name string) *Field {
	for i := range fields {
		if fields[i].Name == name {
			return &fields[i]
		}
	}
	return nil
}

// dedupKey is the dedup key of a checked answer (data, as the template gets
// it), or nil: the transform declares no dedup:, a path through a list whose
// answer holds other than exactly one item (a post with several offers, or
// none, has no one deal to match), or a value that is null or normalizes to
// nothing. The key is the first 8 bytes of the SHA-256 of the transform's
// name and each path's normalized value (keyValue), NUL-separated in the
// dedup: order, read big-endian as a signed int64, the type SQLite's INTEGER
// holds. The name is part of it, so only articles of the same transform
// match.
func (t *Transform) dedupKey(data map[string]any) *int64 {
	if len(t.dedup) == 0 {
		return nil
	}
	h := sha256.New()
	h.Write([]byte(t.Name))
	for _, p := range t.dedup {
		src := data
		if p.list != "" {
			rows, _ := data[p.list].([]any)
			if len(rows) != 1 {
				return nil
			}
			if src, _ = rows[0].(map[string]any); src == nil {
				return nil
			}
		}
		v := keyValue(src[p.field])
		if v == "" {
			return nil
		}
		h.Write([]byte{0})
		h.Write([]byte(v))
	}
	var sum [sha256.Size]byte
	h.Sum(sum[:0])
	k := int64(binary.BigEndian.Uint64(sum[:8])) //nolint:gosec // G115: the hash's bits, read as SQLite's signed INTEGER
	return &k
}

// keyValue is one value's normalized form, "" for none (a null, or text with
// no letter or digit): a price (priceCents) is "#" and its cents, the
// currency ignored (every deal feed is in euros, and a bare "44,99" beside a
// "44,99 €" is likelier than a dollar price), so "44,99 €", "44.99€",
// "44,99" and "44.99 $" agree; any other text is folded as the store folds
// a title (engine.Fold: NFD, no combining marks, lowercase) with everything
// but letters and digits dropped, so no folded text is ever "#…"; a bool is
// true or false.
func keyValue(v any) string {
	switch v := v.(type) {
	case bool:
		return strconv.FormatBool(v)
	case string:
		if c, ok := priceCents(v); ok {
			return "#" + strconv.FormatInt(c, 10)
		}
		return foldKey(v)
	}
	return ""
}

// foldKey is engine.Fold with every space dropped, which aitx does not import
// (it has no store access, as assetKey copies the engine's pattern): NFD, no
// nonspacing mark, lowercase, final sigma as sigma, and only letters and
// digits kept. foldkey_test.go (TestFoldKeyIsTheEnginesFold) pins it against
// engine.Fold.
func foldKey(s string) string {
	var b strings.Builder
	for _, r := range norm.NFD.String(s) {
		if unicode.Is(unicode.Mn, r) {
			continue
		}
		r = unicode.ToLower(r)
		if r == 'ς' {
			r = 'σ'
		}
		if unicode.IsLetter(r) || unicode.IsNumber(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// currencies are the signs and words a price may carry before or after its
// number, matched without regard to case and the longest word first; the
// price's key ignores which one it was.
var currencies = []string{"euros", "euro", "eur", "€", "usd", "$", "gbp", "£"}

// maxPriceDigits bounds a price's digits, so its cents fit an int64.
const maxPriceDigits = 15

// priceCents reads s as a price: digits with "." or "," separators, and at
// most one currency sign or word before or after them, spaces around it
// allowed, and ignored. A separator followed by one or two digits, the last
// one, is the decimal point; one followed by exactly three digits is a thousands
// separator, so "1.299 €" is 1299 euros and "1.299,00" the same; every
// thousands separator is the same character, not the decimal point's, and
// the first group has at most three digits before one. Anything else, a
// last group of four or more digits included, is not a price.
func priceCents(s string) (int64, bool) {
	s = strings.TrimFunc(s, unicode.IsSpace)
	for _, c := range currencies {
		if len(s) > len(c) && strings.EqualFold(s[:len(c)], c) {
			s = s[len(c):]
			break
		}
		if len(s) > len(c) && strings.EqualFold(s[len(s)-len(c):], c) {
			s = s[:len(s)-len(c)]
			break
		}
	}
	s = strings.TrimFunc(s, unicode.IsSpace)
	var (
		groups []string
		seps   []byte
		start  int
	)
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case c >= '0' && c <= '9':
		case c == '.' || c == ',':
			if i == start {
				return 0, false // a leading or doubled separator
			}
			groups, seps, start = append(groups, s[start:i]), append(seps, c), i+1
		default:
			return 0, false
		}
	}
	if start == len(s) {
		return 0, false // empty, or a trailing separator
	}
	groups = append(groups, s[start:])
	last := groups[len(groups)-1]
	whole, frac := groups, ""
	if n := len(seps); n > 0 && len(last) <= 2 {
		whole, frac = groups[:n], last
		if !thousands(whole, seps[:n-1], seps[n-1]) {
			return 0, false
		}
	} else if !thousands(groups, seps, 0) {
		return 0, false
	}
	digits := strings.Join(whole, "")
	if len(digits) > maxPriceDigits {
		return 0, false
	}
	units, err := strconv.ParseInt(digits, 10, 64)
	if err != nil {
		return 0, false
	}
	cents := units * 100
	switch len(frac) {
	case 1:
		cents += int64(frac[0]-'0') * 10
	case 2:
		cents += int64(frac[0]-'0')*10 + int64(frac[1]-'0')
	}
	return cents, true
}

// thousands reports whether groups, joined by seps, are thousands groups: no
// separator, or the same one throughout (not decimal), the first group of
// one to three digits and every later one of exactly three.
func thousands(groups []string, seps []byte, decimal byte) bool {
	if len(seps) == 0 {
		return true
	}
	if len(groups[0]) > 3 {
		return false
	}
	for i, c := range seps {
		if c != seps[0] || c == decimal || len(groups[i+1]) != 3 {
			return false
		}
	}
	return true
}
