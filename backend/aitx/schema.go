// D140: schema.go builds the strict JSON schema from the declaration
// (spec §4.2).
package aitx

// Schema is the answer's JSON schema, a fresh copy each call so a caller may
// edit it.
func (t *Transform) Schema() map[string]any { return cloneJSON(t.schema).(map[string]any) }

// buildSchema keeps to the subset structured outputs accepts: an object per
// level, additionalProperties false, every field required. Top-level scalars
// are always nullable so a keep=true answer can null them; whether an optional
// one may be null when keep is false is the engine's rule, not the schema's.
// Inside a list "?" is the nullable type.
func buildSchema(fields []Field) map[string]any {
	required := []string{"keep"}
	props := map[string]any{"keep": map[string]any{"type": "boolean"}}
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
	if f.Type == Bool {
		base = "boolean"
	}
	if top || f.Optional {
		return map[string]any{"type": []string{base, "null"}}
	}
	return map[string]any{"type": base}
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
