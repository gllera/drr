// D140: apply.go checks a model's answer against the declared fields and
// renders it (the AI-transforms design §5.3); a code value is checked exactly, and a summary
// drops a value that fails its check instead of the answer (D156).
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
// title then. Dropped is how many values a summary's checks took out
// (D156): an optional value nulled counts one, and so does a list
// item dropped for a required one, failing or blank; a rewrite's is always 0.
// DedupKey is the card's dedup key (D184, Transform.dedupKey),
// nil when the transform declares no dedup: or the answer makes none.
type Card struct {
	Content  string
	Title    string
	Dropped  int
	DedupKey *int64
}

// Apply checks answer (the model's JSON) against the transform's fields and
// the article d, and renders the template. keep reports that the model left
// the article as it was; the card is then empty. err is always a *Failure. An
// answer that renders to nothing is the failure "empty", never a blank body.
//
// A rewrite fails on any value that fails its check (D140). A summary
// (D156, the AI-transforms design §4.3) loses only that value: one that fails its link,
// image, verbatim or code check is nulled when optional, and takes its list
// item with it when required, as a blank required text in an item does
// (D157, emptiness on text); only a required top-level value that
// fails, or a required top-level text that is blank (the lead), fails the
// answer, which is then no summary. A wrong shape (bad-answer) fails either.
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
	// D158: a model may read keep as "keep this summary" and send
	// true beside a written lead. A summary whose required top-level text
	// holds text is a summary; a blank lead keeps the article.
	if k && t.Use == UseSummary {
		for _, f := range t.Fields {
			if s, ok := data[f.Name].(string); ok && f.Type == Text && !f.Optional && strings.TrimSpace(s) != "" {
				k = false
				break
			}
		}
	}
	if len(data) != len(t.Fields) {
		return Card{}, false, fail("bad-answer", "members do not match the declared fields")
	}
	summary := t.Use == UseSummary
	dropped := 0
	for _, f := range t.Fields {
		v, present := data[f.Name]
		if !present {
			return Card{}, false, fail("bad-answer", "field %q is missing", f.Name)
		}
		if k {
			continue // keep: the other values are not read
		}
		if f.Type == List {
			rows, n, err := checkList(d, f, v, k, summary)
			if err != nil {
				return Card{}, false, err
			}
			data[f.Name] = rows
			dropped += n
			continue
		}
		nv, err := checkScalar(d, f, v, k || f.Optional)
		switch {
		case err != nil && summary && f.Optional && droppable(err):
			nv = nil
			dropped++
		case err != nil:
			return Card{}, false, err
		case summary && blankText(f, nv):
			return Card{}, false, fail("empty", "field %q is empty", f.Name)
		}
		data[f.Name] = nv
	}
	if k {
		return Card{}, true, nil // a kept article has no key (D184)
	}
	key := t.dedupKey(data)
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
	return Card{Content: out, Title: title, Dropped: dropped, DedupKey: key}, false, nil
}

// blankText reports a required text field whose value v (checked) is empty
// or only whitespace: a summary has no use for it (D156).
func blankText(f Field, v any) bool {
	return f.Type == Text && !f.Optional && strings.TrimSpace(v.(string)) == ""
}

// droppable reports whether a summary may drop the value err refused: its
// content failed a check against the article, its shape did not.
func droppable(err *Failure) bool { return err.Reason == "unknown-id" || err.Reason == "verbatim" }

// checkList checks a list's items and returns the ones the template gets. With
// drop (a summary, D156) an item's optional value that fails its
// check is nulled, and a required one that fails, or a required text that is
// blank, drops the item; n counts both. Every item is still checked whole, so
// a wrong shape anywhere fails the answer.
func checkList(d *Doc, f Field, v any, keep, drop bool) (kept []any, n int, err *Failure) {
	if v == nil && keep {
		return nil, 0, nil
	}
	rows, ok := v.([]any)
	if !ok {
		return nil, 0, fail("bad-answer", "field %q is not a list", f.Name)
	}
	kept = rows[:0]
	for _, r := range rows {
		row, ok := r.(map[string]any)
		if !ok || len(row) != len(f.Items) {
			return nil, 0, fail("bad-answer", "field %q: an item does not match the declared fields", f.Name)
		}
		lost, nulled := false, 0
		for _, it := range f.Items {
			iv, present := row[it.Name]
			if !present {
				return nil, 0, fail("bad-answer", "field %q: item field %q is missing", f.Name, it.Name)
			}
			nv, err := checkScalar(d, it, iv, it.Optional)
			switch {
			case err != nil && drop && droppable(err) && it.Optional:
				nv = nil
				nulled++
			case err != nil && drop && droppable(err):
				lost = true
			case err != nil:
				return nil, 0, err
			case drop && blankText(it, nv):
				lost = true // as an empty lead is no summary (D157)
			}
			row[it.Name] = nv
		}
		if lost {
			n++
			continue
		}
		n += nulled
		kept = append(kept, row)
	}
	return kept, n, nil
}

// checkScalar validates one value and returns what the template gets: the URL
// for a link or image id, a code value with its line endings read as \n and
// without the line breaks around it, the value itself otherwise.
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
		if n := normalize(s); n == "" || !strings.Contains(d.norm(), n) {
			return nil, fail("verbatim", "field %q: %q is not in the article", f.Name, clip(s, 200))
		}
	case Code:
		// D156: whitespace exact (a no-break space is a space,
		// exactForm), never D143's fold: a command copied with a space
		// moved is another command.
		// The line breaks around the value are not part of it: Compact
		// drops them around a block, and a model may add one.
		x := strings.Trim(exactForm(s), "\n")
		if strings.TrimSpace(x) == "" || !strings.Contains(d.exact(), x) {
			return nil, fail("verbatim", "field %q: %q is not in the article exactly", f.Name, clip(s, 200))
		}
		return strings.Trim(lf(s), "\n"), nil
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
