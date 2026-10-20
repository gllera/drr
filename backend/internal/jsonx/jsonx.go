// Package jsonx is encoding/json/v2 set to behave as encoding/json did (D96):
// the bytes drr serves, stores and hands to external commands, and the
// leniency it reads stored, imported and third-party JSON with. drr imports
// no encoding/json; the strict reads of request bodies and feed documents
// (D95) call encoding/json/v2 directly.
//
// Two v1 behaviours have no v2 option outside encoding/json: `omitempty` on
// a number or a bool (v2 omits only an empty JSON value, so those fields say
// `omitzero`, which both versions honour), and null into a field that holds
// a value, which v2 zeroes where v1 left it.
package jsonx

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"io"
)

var (
	// write is v1's output short of HTML escaping: map keys sorted, nil
	// slices and maps as null, U+2028 and U+2029 escaped, invalid UTF-8
	// written as U+FFFD.
	write = json.JoinOptions(
		json.Deterministic(true),
		json.FormatNilSliceAsNull(true),
		json.FormatNilMapAsNull(true),
		jsontext.EscapeForJS(true),
		jsontext.AllowInvalidUTF8(true),
	)
	// writeHTML adds json.Marshal's escaping of <, > and &, which v1's
	// Encoder dropped under SetEscapeHTML(false).
	writeHTML = json.JoinOptions(write, jsontext.EscapeForHTML(true))
	// read is v1's leniency: the last of a duplicated member wins, a name
	// matches its field case-insensitively, and invalid UTF-8 or a lone
	// surrogate reads as U+FFFD.
	read = json.JoinOptions(
		jsontext.AllowDuplicateNames(true),
		jsontext.AllowInvalidUTF8(true),
		json.MatchCaseInsensitiveNames(true),
	)
)

// Marshal returns what v1's json.Marshal did.
func Marshal(v any) ([]byte, error) { return json.Marshal(v, writeHTML) }

// MarshalIndent returns what v1's json.MarshalIndent did.
func MarshalIndent(v any, prefix, indent string) ([]byte, error) {
	return json.Marshal(v, writeHTML, jsontext.WithIndentPrefix(prefix), jsontext.WithIndent(indent))
}

// Encode writes v and a newline to w, as v1's Encoder did after
// SetEscapeHTML(false): how drr writes a response, a stored member, the
// CLI's output and an external command's stdin.
func Encode(w io.Writer, v any) error {
	return json.MarshalEncode(jsontext.NewEncoder(w, write), v)
}

// Unmarshal reads data into v as v1's json.Unmarshal did.
func Unmarshal(data []byte, v any) error { return json.Unmarshal(data, v, read) }

// NewDecoder reads r token by token with Unmarshal's leniency.
func NewDecoder(r io.Reader) *jsontext.Decoder { return jsontext.NewDecoder(r, read) }
