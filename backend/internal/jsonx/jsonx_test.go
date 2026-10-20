package jsonx

import (
	"bytes"
	"encoding/json/jsontext"
	"slices"
	"testing"
)

// Every expectation below is what encoding/json wrote or read for the same
// input, captured before drr dropped it (D96): these pin that jsonx keeps
// v1's bytes and v1's leniency.

type pinChild struct {
	A string `json:"a,omitempty"`
}

type pinEmbedded struct {
	X int    `json:"x"`
	S string `json:"s"` // shadowed by pin.S, as in v1
}

type pin struct {
	S   string         `json:"s"`
	N   int            `json:"n,omitzero"`
	B   bool           `json:"b,omitzero"`
	P   *int           `json:"p,omitzero"`
	L   []string       `json:"l"`
	E   []string       `json:"e,omitempty"`
	M   map[int]int    `json:"m"`
	NM  map[string]int `json:"nm"`
	Raw jsontext.Value `json:"raw,omitzero"`
	F   float64        `json:"f"`
	F2  float64        `json:"f2"`
	BS  []byte         `json:"bs"`
	C   pinChild       `json:"+"`
	Any any            `json:"any"`
	pinEmbedded
}

func pinValue() pin {
	zero := 0
	return pin{
		S: "a <b> & c \u2028 \xff end", P: &zero, M: map[int]int{7: 1, 12: 2, 3: 3}, F: 1e21, F2: 0.000001,
		Raw: jsontext.Value(`{ "k" : [1, 2] }`), Any: map[string]any{"z": 1, "a": []any{}},
		pinEmbedded: pinEmbedded{X: 5, S: "hidden"},
	}
}

// Marshal is v1's json.Marshal: map keys sorted, nil slices and maps null,
// <, > and & escaped, U+2028 escaped, invalid UTF-8 written as U+FFFD, a raw
// value compacted, an empty struct kept.
func TestMarshalWritesV1sBytes(t *testing.T) {
	got, err := Marshal(pinValue())
	want := "{\"s\":\"a \\u003cb\\u003e \\u0026 c \\u2028 \ufffd end\",\"p\":0,\"l\":null,\"m\":{\"12\":2,\"3\":3,\"7\":1},\"nm\":null,\"raw\":{\"k\":[1,2]},\"f\":1e+21,\"f2\":0.000001,\"bs\":null,\"+\":{},\"any\":{\"a\":[],\"z\":1},\"x\":5}"
	if err != nil || string(got) != want {
		t.Errorf("Marshal = %q, %v\nwant      %q", got, err, want)
	}
}

// Encode is v1's Encoder after SetEscapeHTML(false): <, > and & as they are,
// U+2028 still escaped, a newline after the value.
func TestEncodeWritesV1sEncoderBytes(t *testing.T) {
	var b bytes.Buffer
	err := Encode(&b, pinValue())
	want := "{\"s\":\"a <b> & c \\u2028 \ufffd end\",\"p\":0,\"l\":null,\"m\":{\"12\":2,\"3\":3,\"7\":1},\"nm\":null,\"raw\":{\"k\":[1,2]},\"f\":1e+21,\"f2\":0.000001,\"bs\":null,\"+\":{},\"any\":{\"a\":[],\"z\":1},\"x\":5}\n"
	if err != nil || b.String() != want {
		t.Errorf("Encode = %q, %v\nwant     %q", b.String(), err, want)
	}
}

func TestMarshalIndentWritesV1sBytes(t *testing.T) {
	got, err := MarshalIndent(map[string]any{"b": []int{}, "a": map[string]int{}, "c": []string{"x <y>"}}, "", "  ")
	want := "{\n  \"a\": {},\n  \"b\": [],\n  \"c\": [\n    \"x \\u003cy\\u003e\"\n  ]\n}"
	if err != nil || string(got) != want {
		t.Errorf("MarshalIndent = %q, %v\nwant            %q", got, err, want)
	}
}

// Unmarshal is v1's json.Unmarshal: the last of a duplicated member wins,
// names match their fields case-insensitively, invalid UTF-8 and a lone
// surrogate read as U+FFFD, and a raw value is kept byte for byte.
func TestUnmarshalIsV1sLenientRead(t *testing.T) {
	var got pin
	err := Unmarshal([]byte("{\"S\":\"dup\",\"s\":\"bad \xff \\ud83d\",\"N\":3,\"n\":4,\"L\":[\"a\"],\"l\":[\"b\"],\"raw\": { \"k\" :  1 }}"), &got)
	if err != nil {
		t.Fatal(err)
	}
	if got.S != "bad \ufffd \ufffd" || got.N != 4 || !slices.Equal(got.L, []string{"b"}) || string(got.Raw) != `{ "k" :  1 }` {
		t.Errorf("Unmarshal = S %q, N %d, L %q, Raw %q; want v1's \"bad \\ufffd \\ufffd\", 4, [b], the raw bytes", got.S, got.N, got.L, got.Raw)
	}
}

// The one read v1 did differently: null into a field that already holds a
// value. v1 left a string, number, bool or struct as it was; v2 zeroes it
// (D96). drr decodes into a live value only at a pipe step's reply.
func TestUnmarshalNullZeroesAPopulatedField(t *testing.T) {
	got := pin{S: "kept", N: 9}
	if err := Unmarshal([]byte(`{"s":null,"n":null}`), &got); err != nil {
		t.Fatal(err)
	}
	if got.S != "" || got.N != 0 {
		t.Errorf("null into a populated field = S %q, N %d; want both zeroed", got.S, got.N)
	}
}
