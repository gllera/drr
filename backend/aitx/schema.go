// D140: schema.go builds the strict JSON schema from the declaration
// (the AI-transforms design §4.2).
package aitx

// Schema is the answer's JSON schema, a fresh copy each call so a caller
// outside the package may edit it. The package itself reads t.schema: the
// request only marshals it and the size is measured once at parse.
func (t *Transform) Schema() map[string]any { return cloneJSON(t.schema).(map[string]any) }

// buildSchema keeps to the subset structured outputs accepts: an object per
// level, additionalProperties false, every field required. Top-level scalars
// are always nullable so a keep=true answer can null them; whether an optional
// one may be null when keep is false is the engine's rule, not the schema's.
// Inside a list "?" is the nullable type. A digest's root has no keep
// (D159): an edition is always written.
func buildSchema(fields []Field, digest bool) map[string]any {
	var required []string
	props := map[string]any{}
	if !digest {
		required = append(required, "keep")
		props["keep"] = map[string]any{"type": "boolean"}
	}
	for _, f := range fields {
		required = append(required, f.Name)
		props[f.Name] = fieldSchema(f, true)
	}
	return objectSchema(required, props)
}

func objectSchema(required []string, props map[string]any) map[string]any {
	return map[string]any{
		"type":                 "object",
		"additionalProperties": false,
		"required":             required,
		"properties":           props,
	}
}

func fieldSchema(f Field, top bool) map[string]any {
	if f.Type == List {
		var req []string
		props := map[string]any{}
		for _, it := range f.Items {
			req = append(req, it.Name)
			props[it.Name] = fieldSchema(it, false)
		}
		return map[string]any{"type": "array", "items": objectSchema(req, props)}
	}
	base := "string"
	switch f.Type {
	case Bool:
		base = "boolean"
	case Ref:
		base = "integer"
	}
	out := map[string]any{"type": base}
	if top || f.Optional {
		out["type"] = []string{base, "null"}
	}
	// A ref is a bare integer: structured outputs refuse "minimum" on one (a
	// 400 for the whole request, D163), and ApplyDigest refuses 0,
	// a negative number and one above the window's size anyway (unknown-id).
	return out
}

func cloneJSON(v any) any {
	switch x := v.(type) {
	case map[string]any:
		m := make(map[string]any, len(x))
		for k, e := range x {
			m[k] = cloneJSON(e)
		}
		return m
	case []string:
		return append([]string(nil), x...)
	case []any:
		s := make([]any, len(x))
		for i, e := range x {
			s[i] = cloneJSON(e)
		}
		return s
	}
	return v
}
