package srrimport

import (
	"errors"
	"fmt"

	"drr/internal/jsonx"
)

const (
	// RootKey is srr's commit root. tag:db.go:26 (dbFileKey)
	RootKey = "db.gz"
	// FormatVersion is the srr store format this package reads: the `v` of the
	// root and of every manifest it names. tag:db.go:56 (dbFormatVersion)
	FormatVersion = 3
	// feedIDCeiling bounds srr's feed ids, [0, feedIDCeiling). tag:db.go:66
	feedIDCeiling = 65536
)

// Root is the db.gz document: a pointer to the current generation manifest.
// tag:root.go:32-44 (RootState)
type Root struct {
	// Version is the root format version.
	Version int `json:"v"`
	// ManifestNum names manifest/<m>.gz, the current generation.
	ManifestNum int `json:"m"`
	// FetchedAt is the last cycle's fetch timestamp (omitempty: it may be absent).
	FetchedAt int64 `json:"t,omitzero"`
}

var (
	// ErrLegacyFormat matches the FormatError of a root from before srr's
	// manifest cutover (v ≤ 1; a pre-cutover root often has no v at all). Only
	// a root can be legacy: that layout had no manifests. Edit 5.
	ErrLegacyFormat = errors.New("srr store predates the v3 manifest format")
	// ErrUnsupportedFormat matches every other FormatError: a root at v == 2
	// (an intermediate build of the cutover) or newer than FormatVersion, a
	// manifest at any v but FormatVersion, a config.gz newer than it. Edit 5.
	ErrUnsupportedFormat = errors.New("srr store format is not v3")
)

// FormatError is the version gate's refusal (edit 5): Key names the document
// and Version is its v. errors.Is matches it against ErrLegacyFormat (a root
// at v ≤ 1) or ErrUnsupportedFormat (anything else).
type FormatError struct {
	Key     string
	Version int
}

// Error states the refusal. Edit 5; the two messages it reuses from the tag
// cite their source.
func (e *FormatError) Error() string {
	switch {
	case e.Version > FormatVersion:
		// tag:root.go:274-276 (errFutureFormat)
		return fmt.Sprintf("%s was written by a newer srr (format v%d, this binary supports v%d)", e.Key, e.Version, FormatVersion)
	case e.Version == 2:
		// tag:root.go:315-316, minus "this binary reads v1": nothing here does.
		return fmt.Sprintf("%s is at format v%d, an intermediate build of the manifest cutover (this decoder reads v%d only)", e.Key, e.Version, FormatVersion)
	case e.Key == RootKey:
		return fmt.Sprintf("%s is at format v%d, the layout before srr's manifest cutover (this decoder reads v%d only)", e.Key, e.Version, FormatVersion)
	default:
		// The dual-write release stamped manifests v2 and the cutover v3; no
		// srr wrote a lower one, so this object is damaged, not old.
		return fmt.Sprintf("%s declares format v%d, which no srr manifest ever carried (this decoder reads v%d only)", e.Key, e.Version, FormatVersion)
	}
}

// Is matches the sentinel for the error's class. Edit 5.
func (e *FormatError) Is(target error) bool {
	if e.Key == RootKey && e.Version <= 1 {
		return target == ErrLegacyFormat
	}
	return target == ErrUnsupportedFormat
}

// checkVersion is edit 5, the gate the root and the manifest pass. srr itself
// read a v1 root (and migrated it), refused v2 and refused anything newer than
// FormatVersion (tag:root.go:304-317, tag:root.go:346-348); this package reads
// FormatVersion only.
func checkVersion(key string, v int) error {
	if v != FormatVersion {
		return &FormatError{Key: key, Version: v}
	}
	return nil
}

// DecodeRoot decodes a gunzipped db.gz. tag:root.go:296-333 (parseStoreRoot,
// the root half)
func DecodeRoot(data []byte) (Root, error) {
	var root Root
	if err := jsonx.Unmarshal(data, &root); err != nil {
		return Root{}, fmt.Errorf("decode %s: %w", RootKey, err)
	}
	if err := checkVersion(RootKey, root.Version); err != nil {
		return Root{}, err
	}
	if root.ManifestNum <= 0 {
		return Root{}, fmt.Errorf("decode %s: a v%d root must name a manifest (m=%d)", RootKey, FormatVersion, root.ManifestNum)
	}
	return root, nil
}

// ReadRoot reads and decodes <dir>/db.gz. Edit 4: tag:root.go:288-294
// (loadStore), reading through ReadGz instead of a store.Backend.
func ReadRoot(dir string) (Root, error) {
	data, err := ReadGz(dir, RootKey)
	if err != nil {
		return Root{}, err
	}
	return DecodeRoot(data)
}
