// D140: apply.go checks a model's answer against the declared fields and
// renders it (spec §5.3).
package aitx

import (
	"fmt"
	"strings"

	"drr/internal/jsonx"
)

// Failure is why an answer was not applied. Reason is one of the spec's
// strings (bad-answer, unknown-id, verbatim, template, empty).
type Failure struct {
	Reason string
	Err    error
}

func (f *Failure) Error() string {
	if f.Err == nil {
		return "aitx: " + f.Reason
	}
	return "aitx: " + f.Reason + ": " + f.Err.Error()
}

func (f *Failure) Unwrap() error { return f.Err }

func fail(reason, format string, a ...any) *Failure {
	return &Failure{Reason: reason, Err: fmt.Errorf(format, a...)}
}

// Card is an applied answer: the rendered template, and the title template's
// output (D151), which is empty when the transform has none, or it
// rendered nothing or over maxTitleRunes runes: the article keeps its own
// title then.
type Card struct {
	Content string
	Title   string
}

// Apply checks answer (the model's JSON) against the transform's fields and
// the article d, and renders the template. keep reports that the model left
// the article as it was; the card is then empty. err is always a *Failure. An
// answer that renders to nothing is the failure "empty", never a blank body.
func (t *Transform) Apply(d *Doc, answer []byte) (card Card, keep bool, err error) {
	var data map[string]any
	if e := jsonx.Unmarshal(answer, &data); e != nil {
		return Card{}, false, &Failure{Reason: "bad-answer", Err: fmt.Errorf("not a JSON object: %w", e)}
	}
	if data == nil {
		return Card{}, false, fail("bad-answer", "the answer is null")
	}
	k, ok := data["keep"].(bool)
	if !ok {
		return Card{}, false, fail("bad-answer", `"keep" is missing or not a boolean`)
	}
	delete(data, "keep")
	if len(data) != len(t.Fields) {
		return Card{}, false, fail("bad-answer", "members do not match the declared fields")
	}
	for _, f := range t.Fields {
		v, present := data[f.Name]
		if !present {
			return Card{}, false, fail("bad-answer", "field %q is missing", f.Name)
		}
		if k {
			continue // keep: the other values are not read
		}
		if f.Type == List {
			if err := checkList(d, f, v, k); err != nil {
				return Card{}, false, err
			}
			continue
		}
		nv, err := checkScalar(d, f, v, k || f.Optional)
		if err != nil {
			return Card{}, false, err
		}
		data[f.Name] = nv
	}
	if k {
		return Card{}, true, nil
	}
	out, e := t.render(data)
	if e != nil {
		return Card{}, false, &Failure{Reason: "template", Err: e}
	}
	if out = strings.TrimSpace(out); out == "" {
		return Card{}, false, fail("empty", "the template rendered nothing")
	}
	title, e := t.renderTitle(data)
	if e != nil {
		return Card{}, false, &Failure{Reason: "template", Err: fmt.Errorf("title: %w", e)}
	}
	return Card{Content: out, Title: title}, false, nil
}

func checkList(d *Doc, f Field, v any, keep bool) *Failure {
	if v == nil && keep {
		return nil
	}
	rows, ok := v.([]any)
	if !ok {
		return fail("bad-answer", "field %q is not a list", f.Name)
	}
	for _, r := range rows {
		row, ok := r.(map[string]any)
		if !ok || len(row) != len(f.Items) {
			return fail("bad-answer", "field %q: an item does not match the declared fields", f.Name)
		}
		for _, it := range f.Items {
			iv, present := row[it.Name]
			if !present {
				return fail("bad-answer", "field %q: item field %q is missing", f.Name, it.Name)
			}
			nv, err := checkScalar(d, it, iv, it.Optional)
			if err != nil {
				return err
			}
			row[it.Name] = nv
		}
	}
	return nil
}

// checkScalar validates one value and returns what the template gets: the URL
// for a link or image id, the value itself otherwise.
func checkScalar(d *Doc, f Field, v any, nullable bool) (any, *Failure) {
	if v == nil {
		if nullable {
			return nil, nil
		}
		return nil, fail("bad-answer", "field %q is null but not optional", f.Name)
	}
	if f.Type == Bool {
		if _, ok := v.(bool); !ok {
			return nil, fail("bad-answer", "field %q is not a boolean", f.Name)
		}
		return v, nil
	}
	s, ok := v.(string)
	if !ok {
		return nil, fail("bad-answer", "field %q is not text", f.Name)
	}
	switch f.Type {
	case Link:
		return resolve(d.links, "l", s, f.Name)
	case Image:
		return resolve(d.images, "i", s, f.Name)
	case Verbatim:
		if n := normalize(s); n == "" || !strings.Contains(d.norm, n) {
			return nil, fail("verbatim", "field %q: %q is not in the article", f.Name, clip(s, 200))
		}
	}
	return s, nil
}

// clip cuts s to its first n runes, an ellipsis marking the cut: the model's
// text, which is unbounded, goes into a failure that a WARN carries.
func clip(s string, n int) string {
	i := 0
	for j := range s {
		if i == n {
			return s[:j] + "…"
		}
		i++
	}
	return s
}

func resolve(urls []string, kind, id, name string) (any, *Failure) {
	if rest, ok := strings.CutPrefix(id, kind); ok && rest != "" && rest[0] != '0' && len(rest) < 9 {
		n := 0
		for _, c := range rest {
			if c < '0' || c > '9' {
				n = 0
				break
			}
			n = n*10 + int(c-'0')
		}
		if n >= 1 && n <= len(urls) {
			return urls[n-1], nil
		}
	}
	return nil, fail("unknown-id", "field %q: %q is not an id of this article", name, id)
}
