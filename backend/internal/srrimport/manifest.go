package srrimport

import (
	"fmt"

	"drr/internal/jsonx"
)

// manifestSeries is the series the generation manifests live in.
// tag:manifest.go:76
const manifestSeries = "manifest"

// ManifestKey names generation manifest m. tag:manifest.go:81-83 (manifestKey)
func ManifestKey(m int) string {
	return PackKey(manifestSeries, m)
}

// Manifest is one generation manifest: the fields the importer reads.
// tag:manifest.go:95-104, without ManifestWriterState (edit 2)
type Manifest struct {
	Version int `json:"v"`
	Num     int `json:"m"`
	ManifestState
	// Names lists every live object, explicitly, per series.
	Names *Names `json:"names"`
	// Feeds is the reader-facing projection of the store's feeds, keyed by id.
	Feeds map[int]FeedPublic `json:"feeds"`
}

// ManifestState is the manifest's reader-visible state. tag:db.go:432-490,
// without mt, head and hb (edit 2)
type ManifestState struct {
	FetchedAt     int64 `json:"fetched_at"`
	TotalArticles int   `json:"total_art"`
	// DeltaArticles is the total article count across the live deltas.
	DeltaArticles int `json:"na,omitzero"`
	// WatchFrom is the watch-rule roster: rule name → the first chron its
	// bitmap plane describes.
	WatchFrom map[string]int `json:"wf,omitempty"`
	// WatchCovered is the exclusive upper end of that coverage.
	WatchCovered int `json:"wc,omitzero"`
}

// DecodeManifest decodes a gunzipped manifest/<m>.gz, the one a root's m
// names. tag:root.go:339-373 (parseStoreRoot, the manifest half). srr's merge
// of the root's t into fetched_at (tag:root.go:357-361) is not copied: the
// importer stamps max(t, fetched_at, the highest imported a) itself (IMP-k).
func DecodeManifest(data []byte, m int) (*Manifest, error) {
	key := ManifestKey(m)
	var man Manifest
	if err := jsonx.Unmarshal(data, &man); err != nil {
		return nil, fmt.Errorf("decode %s: %w", key, err)
	}
	if man.Num != m {
		return nil, fmt.Errorf("%s declares generation %d but %s names %d", key, man.Num, RootKey, m)
	}
	if err := checkVersion(key, man.Version); err != nil {
		return nil, err
	}
	if man.Names == nil {
		man.Names = newNames()
	}
	if err := validate(&man); err != nil {
		return nil, err
	}
	return &man, nil
}

// ReadManifest reads and decodes <dir>/manifest/<m>.gz. Edit 4:
// tag:root.go:334-338 (parseStoreRoot's fetch of the manifest), reading
// through ReadGz instead of a store.Backend.
func ReadManifest(dir string, m int) (*Manifest, error) {
	data, err := ReadGz(dir, ManifestKey(m))
	if err != nil {
		return nil, err
	}
	return DecodeManifest(data, m)
}

// validate range-checks the integers that address objects, so corrupt state
// fails with a clear decode error. tag:root.go:379-405 (validateCore), without
// the next_pid, pack_off and gcm checks (edit 2)
func validate(c *Manifest) error {
	switch {
	case c.TotalArticles < 0:
		return fmt.Errorf("decode %s: total_art %d is negative", RootKey, c.TotalArticles)
	case c.Num < 0:
		return fmt.Errorf("decode %s: m %d is negative", RootKey, c.Num)
	case c.DeltaArticles < 0 || c.DeltaArticles > c.TotalArticles:
		return fmt.Errorf("decode %s: na %d out of range [0, total_art=%d]", RootKey, c.DeltaArticles, c.TotalArticles)
	case (c.numDeltas() == 0) != (c.DeltaArticles == 0):
		return fmt.Errorf("decode %s: %d delta segment(s) named for %d delta article(s)", RootKey, c.numDeltas(), c.DeltaArticles)
	}
	for id := range c.Feeds {
		if id < 0 || id >= feedIDCeiling {
			return fmt.Errorf("decode %s: feed id %d out of range [0, %d]", RootKey, id, feedIDCeiling-1)
		}
	}
	return nil
}

// numDeltas is the live delta chain's length. tag:names.go:475
func (c *Manifest) numDeltas() int { return len(c.Names.Deltas.Stems) }
