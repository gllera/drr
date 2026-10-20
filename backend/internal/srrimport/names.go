package srrimport

import (
	"encoding/json/jsontext"
	"fmt"

	"drr/internal/jsonx"
)

// PackKey formats the write-once key of one series object. tag:store/main.go:133-135
func PackKey(series string, stem int) string {
	return fmt.Sprintf("%s/%d.gz", series, stem)
}

// dataSeries is the data pack series. tag:names.go:196
const dataSeries = "data"

// SeriesNames is one pack series' positional name list: entry i names the
// object holding the series' i-th stride region, dense from Base.
// tag:names.go:44-57
type SeriesNames struct {
	// Base is the positional index of the first listed entry: 0 for idx/meta,
	// 1 for data.
	Base int
	// Stems holds one stem per position, starting at Base.
	Stems []int
	// Tail is the positional index of the write-once tail entry, -1 when the
	// series has none.
	Tail int
}

// seriesNamesWire is the on-the-wire shape: {b, r, l}. tag:names.go:62-66
type seriesNamesWire struct {
	Base int      `json:"b,omitzero"`
	Runs [][2]int `json:"r,omitempty"`
	Tail *int     `json:"l,omitzero"`
}

// UnmarshalJSON expands the run-length encoded stems. tag:names.go:77-98
func (s *SeriesNames) UnmarshalJSON(data []byte) error {
	var w seriesNamesWire
	if err := jsonx.Unmarshal(data, &w); err != nil {
		return err
	}
	*s = SeriesNames{Base: w.Base, Tail: -1}
	for _, r := range w.Runs {
		if r[1] < 0 {
			return fmt.Errorf("negative run length %d", r[1])
		}
		for i := range r[1] {
			s.Stems = append(s.Stems, r[0]+i)
		}
	}
	if w.Tail != nil {
		s.Tail = *w.Tail
		if s.Tail < s.Base || s.Tail >= s.Base+len(s.Stems) {
			return fmt.Errorf("tail position %d outside the listed range [%d, %d)", s.Tail, s.Base, s.Base+len(s.Stems))
		}
	}
	return nil
}

// StemRef names one singleton object: its series plus its stem.
// tag:names.go:117-122
type StemRef struct {
	Series string `json:"s"`
	Stem   int    `json:"stem"`
}

// Key is the object's store key. tag:names.go:122
func (r StemRef) Key() string { return PackKey(r.Series, r.Stem) }

// SummaryName is a derived summary object plus the count of finalized packs
// it covers. tag:names.go:129-135
type SummaryName struct {
	Series string `json:"s"`
	Stem   int    `json:"stem"`
	Covers int    `json:"covers"`
}

// Key is the object's store key. tag:names.go:135
func (s SummaryName) Key() string { return PackKey(s.Series, s.Stem) }

// DeltaNames is the ordered live delta chain: stems in the data series,
// oldest first. tag:names.go:139-150
type DeltaNames struct {
	Series string `json:"s"`
	Stems  []int  `json:"r"`
}

// Keys lists the chain's store keys, oldest first. tag:names.go:144-150
func (d DeltaNames) Keys() []string {
	out := make([]string, len(d.Stems))
	for i, s := range d.Stems {
		out[i] = PackKey(d.Series, s)
	}
	return out
}

// Names is a manifest's `names` object: every live object of the store,
// listed. tag:names.go:153-184, without the pre-cutover overrides map (edit 2:
// a v3 store has none)
type Names struct {
	Series map[string]*SeriesNames
	// Deltas is the live delta chain.
	Deltas DeltaNames
	// Seen names the dedup sidecar object; nil when the store has none.
	Seen *StemRef
	// ARef names the asset reference sidecar; nil when the store has none.
	ARef *StemRef
	// HSum / SSum are the idx header summary and the meta bloom summary.
	HSum *SummaryName
	SSum *SummaryName
	// Next is the per-series stem counter.
	Next map[string]int
}

// newNames is an empty table. tag:names.go:186-192 (newManifestNames)
func newNames() *Names {
	return &Names{
		Series: map[string]*SeriesNames{},
		Deltas: DeltaNames{Series: dataSeries},
		Next:   map[string]int{},
	}
}

// UnmarshalJSON decodes the table: the singleton keys by name, anything else
// as a series. tag:names.go:230-267
func (n *Names) UnmarshalJSON(data []byte) error {
	var raw map[string]jsontext.Value
	if err := jsonx.Unmarshal(data, &raw); err != nil {
		return err
	}
	*n = *newNames()
	for key, val := range raw {
		var err error
		switch key {
		case "deltas":
			err = jsonx.Unmarshal(val, &n.Deltas)
		case "seen":
			err = jsonx.Unmarshal(val, &n.Seen)
		case "aref":
			err = jsonx.Unmarshal(val, &n.ARef)
		case "hsum":
			err = jsonx.Unmarshal(val, &n.HSum)
		case "ssum":
			err = jsonx.Unmarshal(val, &n.SSum)
		case "next":
			err = jsonx.Unmarshal(val, &n.Next)
		default:
			// Anything else is a series. Deliberately open: a future merged
			// idx+meta series (ARC6) parses here with no code change.
			var s SeriesNames
			if err = jsonx.Unmarshal(val, &s); err == nil {
				n.Series[key] = &s
			}
		}
		if err != nil {
			return fmt.Errorf("manifest names %q: %w", key, err)
		}
	}
	if n.Deltas.Series == "" {
		n.Deltas.Series = dataSeries
	}
	return nil
}

// DataKeys lists the data series' objects in positional order (Base first):
// srr's key(data, p) for every listed position p (tag:names.go:294-302),
// without the override map. Nil when the manifest names no data series (an
// all-delta or an empty store).
func (n *Names) DataKeys() []string {
	s := n.Series[dataSeries]
	if s == nil {
		return nil
	}
	out := make([]string, len(s.Stems))
	for i, stem := range s.Stems {
		out[i] = PackKey(dataSeries, stem)
	}
	return out
}

// DeltaKeys lists the live delta chain's keys, oldest first.
// tag:names.go:306-312 (deltaKeys), without the override map
func (n *Names) DeltaKeys() []string {
	return n.Deltas.Keys()
}

// SeenKey is the seen sidecar's key, "" when the store names none.
// tag:names.go:316-323 (seenKey), without the override map
func (n *Names) SeenKey() string {
	if n.Seen == nil {
		return ""
	}
	return n.Seen.Key()
}
