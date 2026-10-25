// D140: render.go compiles a transform's template and its title template
// (D151), dry-runs them and renders an answer (spec §4.1, §4.3).
package aitx

import (
	"fmt"
	"html/template"
	"math"
	"strconv"
	"strings"
	texttemplate "text/template"
	"unicode/utf8"
)

// compile parses the templates and dry-runs them three times against sample
// answers of the declared shape (every field set; every optional null and the
// lists empty; one list item with every optional null), so a template that
// cannot run on a valid answer is refused at save time.
func (t *Transform) compile() error {
	tm, err := template.New(t.Name).Option("missingkey=error").
		Funcs(template.FuncMap{"pct": pct}).Parse(t.template)
	if err != nil {
		return fmt.Errorf("template: %w", err)
	}
	t.tmpl = tm
	if t.title != "" {
		tt, err := texttemplate.New(t.Name + ".title").Option("missingkey=error").
			Funcs(texttemplate.FuncMap{"pct": pct}).Parse(t.title)
		if err != nil {
			return fmt.Errorf("title template: %w", err)
		}
		t.titleTmpl = tt
	}
	for _, p := range []struct {
		pass sample
		desc string
	}{
		{sampleFull, "every field set"},
		{sampleNulls, "every optional field null and lists empty"},
		{sampleNullItems, "one list item with every optional field null"},
	} {
		data := sampleAnswer(t.Fields, p.pass)
		if t.IsDigest() {
			// A digest's templates also see the edition's day and article
			// count, as ApplyDigest gives them (D159).
			data["date"], data["count"] = "2026-01-02", 3
		}
		if _, err := t.render(data); err != nil {
			return fmt.Errorf("template fails its dry run with %s: %w", p.desc, err)
		}
		if _, err := t.renderTitle(data); err != nil {
			return fmt.Errorf("title template fails its dry run with %s: %w", p.desc, err)
		}
	}
	return nil
}

// render executes the template over an answer.
func (t *Transform) render(data map[string]any) (string, error) {
	var b strings.Builder
	if err := t.tmpl.Execute(&b, data); err != nil {
		return "", err
	}
	return b.String(), nil
}

// renderTitle executes the title template over an answer: its output with
// every run of whitespace as one space, trimmed, or "" without a title
// template or over maxTitleRunes runes (D151).
func (t *Transform) renderTitle(data map[string]any) (string, error) {
	if t.titleTmpl == nil {
		return "", nil
	}
	var b strings.Builder
	if err := t.titleTmpl.Execute(&b, data); err != nil {
		return "", err
	}
	title := strings.Join(strings.Fields(b.String()), " ")
	if utf8.RuneCountInString(title) > maxTitleRunes {
		return "", nil
	}
	return title, nil
}

// sample picks which sample answer a dry-run pass builds.
type sample int

const (
	sampleFull      sample = iota // every field set, one item per list
	sampleNulls                   // optionals null, lists empty
	sampleNullItems               // top-level as sampleNulls, one item per list with its optionals null
)

func sampleAnswer(fields []Field, s sample) map[string]any {
	m := make(map[string]any, len(fields))
	for _, f := range fields {
		switch {
		case f.Type == List:
			if s == sampleNulls {
				m[f.Name] = []any{}
			} else {
				m[f.Name] = []any{sampleAnswer(f.Items, s)}
			}
		case f.Optional && s != sampleFull:
			m[f.Name] = nil
		case f.Type == Bool:
			m[f.Name] = true
		case f.Type == Ref:
			m[f.Name] = map[string]any{"title": "x", "feed": "x", "link": "https://example.com/x", "href": "./#1"}
		case f.Type == Link || f.Type == Image:
			m[f.Name] = "https://example.com/x"
		default:
			m[f.Name] = "x"
		}
	}
	return m
}

// pct is the template's percent-off helper: two price strings in, "-38%" out,
// or "" when either does not parse or the price is not below the old one.
func pct(price, old any) string {
	ps, ok1 := price.(string)
	os, ok2 := old.(string)
	if !ok1 || !ok2 {
		return ""
	}
	p, ok1 := parsePrice(ps)
	o, ok2 := parsePrice(os)
	if !ok1 || !ok2 || p <= 0 || p >= o {
		return ""
	}
	return fmt.Sprintf("-%d%%", int(math.Round((1-p/o)*100)))
}

// parsePrice reads the first run of digits and separators in s. With both
// separators the last is the decimal mark; a lone "," is decimal; a lone "."
// is decimal when 1 or 2 digits end the run, else a thousands mark. A
// separator repeated is always a thousands mark.
func parsePrice(s string) (float64, bool) {
	start := strings.IndexFunc(s, func(r rune) bool { return r >= '0' && r <= '9' })
	if start < 0 {
		return 0, false
	}
	end := start
	for end < len(s) && (s[end] >= '0' && s[end] <= '9' || s[end] == '.' || s[end] == ',') {
		end++
	}
	run := strings.TrimRight(s[start:end], ".,")
	dot, comma := strings.Count(run, "."), strings.Count(run, ",")
	decimal := byte(0)
	switch {
	case dot > 0 && comma > 0:
		decimal = run[strings.LastIndexAny(run, ".,")]
	case comma == 1:
		decimal = ','
	case dot == 1:
		if i := strings.IndexByte(run, '.'); len(run)-i-1 <= 2 {
			decimal = '.'
		}
	}
	var b strings.Builder
	for i := 0; i < len(run); i++ {
		switch c := run[i]; {
		case c >= '0' && c <= '9':
			b.WriteByte(c)
		case c == decimal:
			b.WriteByte('.')
		}
	}
	v, err := strconv.ParseFloat(b.String(), 64)
	return v, err == nil
}
