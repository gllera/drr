package trace

import (
	"database/sql"
	"errors"

	"drr/mod"
)

// FileName is the recorder's database inside a data dir.
const FileName = "traces.db"

// ApplicationID is the PRAGMA application_id of a traces.db ("drrt").
const ApplicationID = 0x64727274

// SchemaVersion is the PRAGMA user_version this binary reads and writes. The
// file is disposable, so there are no migrations: another version is set
// aside (D176).
const SchemaVersion = 1

var (
	// ErrNoTraces: a read-only open found no traces.db.
	ErrNoTraces = errors.New("no traces.db in the data dir")
	// ErrNotFound: the fetch or item asked for is not in the file.
	ErrNotFound = errors.New("not in traces.db")
	// ErrReadOnly: a write on a store opened read-only.
	ErrReadOnly = errors.New("traces.db opened read-only")
)

// Store is an open traces.db. open.go opens it, write.go changes it and
// read.go reads it.
type Store struct {
	db    *sql.DB
	path  string
	write bool
}

// Recording is what one fetch took in from outside, with the items it made.
type Recording struct {
	Feed      int
	At        int64
	Version   string
	URL       string
	Ingest    string
	Pipe      []string
	Lang      string
	Summarize bool
	Inputs    []Input
	Items     []ItemRec
}

// Input is one outside input of a fetch. Kind is http, ai, shell, ingest,
// selfhost or reference; GUID is set for a reference only.
type Input struct {
	Kind, Key string
	Meta      map[string]any
	Body      []byte
	GUID      uint32
}

// ItemRec is one item of a fetch: what drr built from the entry, its notes,
// whether a step dropped it, the post-pipe hash and why it is kept (Why: ”
// for the 7-day recording, sample, note or keep, whose Until is later).
type ItemRec struct {
	GUID          uint32
	Article       *int64
	Title, Link   string
	Item          []byte
	Notes         []mod.Note
	Stripped      []string // what #strip removed, document order (D177)
	Dropped, Hash string
	Why           string
	Until         int64
	Coverage      *float64
	Report        []byte
}

// ListQuery filters List: feeds (none means all), the fetch's at within
// [Since, Until) (Until 0 is open), a Why (empty means any) and a Limit
// (default 200).
type ListQuery struct {
	Feeds        []int
	Since, Until int64
	Why          string
	Limit        int
}

// ItemRow is a listing row: an item with its fetch's feed and time.
type ItemRow struct {
	FetchID      int64
	Feed         int
	At           int64
	GUID         uint32
	Article      *int64
	Title, Link  string
	Notes        []mod.Note
	Dropped, Why string
	Until        int64
	Coverage     *float64
}

// CoverageRow is a coverage report of a stored article; Report is inflated.
type CoverageRow struct {
	Article int64
	Share   float64
	Report  []byte
}

// NoteRow is a stored article's notes, or an unstored item's (Article nil).
type NoteRow struct {
	Article *int64
	Notes   []mod.Note
}

// StripRow is what #strip removed from a stored article (D177).
type StripRow struct {
	Article  int64
	Title    string
	Stripped []string
}

// Stats describes the file. Kept is the pending keep requests: the sum of
// keeps.n, the items still to be kept for `trace keep`. Oldest and Newest are the
// oldest and newest fetch's at, 0 when there is none.
type Stats struct {
	Bytes, Fetches, Items, Kept int64
	Oldest, Newest              int64
	DroppedByDay                map[string]int64
}
