package trace

import (
	"time"

	"drr/internal/jsonx"
	"drr/mod"
)

// The item as built from the feed entry (D176). RawItem's own JSON is
// the wire an external step sees and drops RawField.NS (`json:"-"`), which is
// what tells <title> from <media:title>; a recording needs it, so it has its
// own shape with the namespace under "ns".
//
// Notes are not kept: they are what steps did to the item, and this is the
// item before any step ran. A replay's steps make their own.

type itemWire struct {
	GUID      uint32                 `json:"guid"`
	Title     string                 `json:"title"`
	Content   string                 `json:"content"`
	Link      string                 `json:"link"`
	Published *time.Time             `json:"published"`
	Raw       map[string][]fieldWire `json:"raw,omitzero"`
	// Other is a Raw that is not a RawFeedItem (an ingest command's), kept as
	// plain JSON.
	Other any    `json:"other,omitzero"`
	Drop  bool   `json:"drop,omitzero"`
	Lang  string `json:"lang,omitempty"`
}

type fieldWire struct {
	Txt  string                 `json:"@,omitempty"`
	Attr map[string]string      `json:"$,omitempty"`
	Chld map[string][]fieldWire `json:"+,omitempty"`
	NS   string                 `json:"ns,omitempty"`
}

func toWire(r mod.RawFeedItem) map[string][]fieldWire {
	if r == nil {
		return nil
	}
	out := make(map[string][]fieldWire, len(r))
	for k, fs := range r {
		ws := make([]fieldWire, len(fs))
		for i, f := range fs {
			ws[i] = fieldWire{Txt: f.Txt, Attr: f.Attr, Chld: toWire(f.Chld), NS: f.NS}
		}
		out[k] = ws
	}
	return out
}

func fromWire(m map[string][]fieldWire) mod.RawFeedItem {
	if m == nil {
		return nil
	}
	out := make(mod.RawFeedItem, len(m))
	for k, ws := range m {
		fs := make([]mod.RawField, len(ws))
		for i, w := range ws {
			fs[i] = mod.RawField{Txt: w.Txt, Attr: w.Attr, Chld: fromWire(w.Chld), NS: w.NS}
		}
		out[k] = fs
	}
	return out
}

// EncodeItem encodes i as built from the feed entry, every RawField.NS kept.
func EncodeItem(i *mod.RawItem) ([]byte, error) {
	w := itemWire{GUID: i.GUID, Title: i.Title, Content: i.Content, Link: i.Link,
		Published: i.Published, Drop: i.Drop, Lang: i.Lang}
	switch r := i.Raw.(type) {
	case nil:
	case mod.RawFeedItem:
		w.Raw = toWire(r)
	default:
		w.Other = r
	}
	return jsonx.Marshal(w)
}

// DecodeItem is EncodeItem's inverse; Notes come back empty. It is for showing
// and diffing the recorded item: a replay re-runs the ingest on the recorded
// inputs and picks its items by GUID, and DecodeItem's output is never fed to
// processItem.
func DecodeItem(b []byte) (*mod.RawItem, error) {
	var w itemWire
	if err := jsonx.Unmarshal(b, &w); err != nil {
		return nil, err
	}
	i := &mod.RawItem{GUID: w.GUID, Title: w.Title, Content: w.Content, Link: w.Link,
		Published: w.Published, Drop: w.Drop, Lang: w.Lang}
	switch {
	case w.Raw != nil:
		i.Raw = fromWire(w.Raw)
	case w.Other != nil:
		i.Raw = w.Other
	}
	return i, nil
}
