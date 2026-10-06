package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"reflect"
	"strings"

	"drr/store"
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

// maskSecret renders a `secret:"true"`-tagged field's value so `drr config`
// never prints credentials in cleartext: a fixed placeholder when set, empty
// when unset.
func maskSecret(v any) any {
	switch t := v.(type) {
	case string:
		if t == "" {
			return ""
		}
	case map[string]string:
		if len(t) == 0 {
			return ""
		}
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

// getOptional reads key, returning (nil, nil) when the store genuinely does
// not have it. For the objects whose ABSENCE IS A LEGAL STATE — no root yet on
// a fresh store, no config sidecar, no lock marker, an empty inbox slot.
//
// This is NOT the retired Get(ignoreMissing) flag wearing a hat. That flag
// lived inside the backends, so each of four implementations decided for itself
// what counted as absence and answered (nil, nil) — a shape in which a timeout
// and a 404 are the same value and no caller can tell them apart. Absence is
// now one fact the backend states truthfully (fs.ErrNotExist) and exactly one
// place converts it to a nil reader; every other error still propagates.
// Callers wanting the fact rather than the reader ask errors.Is directly.
func getOptional(ctx context.Context, b store.Backend, key string) (io.ReadCloser, error) {
	rc, err := b.Get(ctx, key)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	return rc, err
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
