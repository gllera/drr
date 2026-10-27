package trace

import (
	"reflect"
	"testing"
	"time"

	"drr/mod"
)

// D176: the item is kept as built from the feed entry.

func TestEncodeItemKeepsNamespaces(t *testing.T) {
	const mrss = "http://search.yahoo.com/mrss/"
	pub := time.Date(2026, 10, 1, 2, 3, 4, 0, time.UTC)
	in := &mod.RawItem{
		GUID: 7, Title: "T", Content: "<p>c</p>", Link: "https://example.com/a", Published: &pub, Lang: "en",
		Raw: mod.RawFeedItem{
			"title": {{Txt: "T"}, {Txt: "undeclared", NS: "media"}},
			"group": {{Attr: map[string]string{"url": "u"}, NS: mrss, Chld: mod.RawFeedItem{
				"title": {{Txt: "M", NS: mrss}},
			}}},
		},
	}
	b, err := EncodeItem(in)
	if err != nil {
		t.Fatal(err)
	}
	out, err := DecodeItem(b)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(in, out) {
		t.Errorf("round trip:\n got %#v\nwant %#v", out, in)
	}
}

func TestEncodeItemNotes(t *testing.T) {
	b, err := EncodeItem(&mod.RawItem{Title: "x", Notes: []mod.Note{{}}})
	if err != nil {
		t.Fatal(err)
	}
	out, err := DecodeItem(b)
	if err != nil || out.Notes != nil {
		t.Errorf("out = %#v, %v: an item is encoded as built, before any step", out, err)
	}
}

func TestEncodeItemKeepsEmptyRaw(t *testing.T) {
	for _, raw := range []any{mod.RawFeedItem{}, map[string]any{}, []any{}, ""} {
		b, err := EncodeItem(&mod.RawItem{Title: "x", Raw: raw})
		if err != nil {
			t.Fatal(err)
		}
		out, err := DecodeItem(b)
		if err != nil || !reflect.DeepEqual(out.Raw, raw) {
			t.Errorf("Raw %#v came back %#v, %v", raw, out.Raw, err)
		}
	}
}

func TestEncodeItemOtherRaw(t *testing.T) {
	b, err := EncodeItem(&mod.RawItem{Title: "x", Raw: map[string]any{"a": "b"}})
	if err != nil {
		t.Fatal(err)
	}
	out, err := DecodeItem(b)
	if err != nil || !reflect.DeepEqual(out.Raw, map[string]any{"a": "b"}) {
		t.Errorf("out = %#v, %v", out, err)
	}
}
