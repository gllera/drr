package main

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"reflect"
	"strings"
)

func toKebab(s string) string {
	var buf []byte
	for i := range s {
		c := s[i]
		if c >= 'A' && c <= 'Z' {
			if i > 0 && s[i-1] >= 'a' && s[i-1] <= 'z' {
				buf = append(buf, '-')
			}
			buf = append(buf, c+'a'-'A')
		} else {
			buf = append(buf, c)
		}
	}
	return string(buf)
}

func fieldName(f reflect.StructField) string {
	if tag, _, _ := strings.Cut(f.Tag.Get("yaml"), ","); tag != "" {
		return tag
	}
	return toKebab(f.Name)
}

// maskSecret renders a secret value (a `secret:"true"`-tagged field, or a
// value in drr.yaml's secrets: section) so `drr config` never prints it in
// cleartext: a fixed placeholder when set, empty when unset.
func maskSecret(v any) any {
	if s, ok := v.(string); ok && s == "" {
		return ""
	}
	return "********"
}

// printFieldNamed prints the single field displayed as name ("cache-dir"),
// reporting whether it was found. Note it does NOT mask
// secret-tagged values the way printFields does: the listing masks because it
// prints everything, whereas its caller (`drr config KEY`) prints exactly the
// one field the operator named.
func printFieldNamed(v reflect.Value, name string) bool {
	t := v.Type()
	for i := range t.NumField() {
		if fieldName(t.Field(i)) == name {
			fmt.Println(v.Field(i).Interface())
			return true
		}
	}
	return false
}

// printFields prints each field as "name: value", optionally annotated with the
// env var that sets it. envName derives that name per field (globalEnvName for
// the globals); pass nil to print values only, as the backend sections do.
func printFields(v reflect.Value, indent string, envName func(reflect.StructField) string) {
	t := v.Type()
	for i := range t.NumField() {
		f := t.Field(i)
		val := v.Field(i).Interface()
		if f.Tag.Get("secret") == "true" {
			val = maskSecret(val)
		}
		line := fmt.Sprintf("%s%s: %v", indent, fieldName(f), val)
		if envName != nil {
			if e := envName(f); e != "" {
				line += fmt.Sprintf("  [%s]", e)
			}
		}
		fmt.Println(line)
	}
}

// toSet returns the set of keys as a membership map.
func toSet(keys []string) map[string]bool {
	s := make(map[string]bool, len(keys))
	for _, k := range keys {
		s[k] = true
	}
	return s
}

func jsonEncode(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// gunzip decompresses a gzip stream into a single byte slice.
func gunzip(r io.Reader) ([]byte, error) {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return nil, err
	}
	defer gz.Close()
	return io.ReadAll(gz)
}
