// Package trace is traces.db, the flight recorder's own store (D176,
// the flight-recorder design §9.3): what a fetch took in from outside, kept
// so the fetch can be replayed.
//
// The file is disposable, but drr serve's writer holds it open: start over by
// stopping serve, deleting it with its -wal and -shm, and starting serve
// again (a file deleted under a running serve is written to until it
// restarts, and lost then; docs/SELF-HOSTING.md). It is never part of drr.db, has
// its own schema and version, and is outside store backup, store check, vacuum
// and the perf gate; nothing writes it inside a drr.db write transaction. It
// is written by drr serve's recorder and by `trace keep` (SQLite's lock
// serialises the two) and read by any process.
//
// A write open sets a file aside (renamed traces.db.broken-<unix>, with its
// -wal and -shm, and a WARN) and starts a fresh one when SQLite says it is not
// a database or is corrupt, or when it carries another application id or a
// version other than this binary's. Any other failure (permissions, I/O, a
// lock) is returned and the file is left alone; serve then runs without the
// recorder. An open reads only the header and page 1, so serve's writer also
// runs QuickCheck once at its start and starts the file over (StartOver) when
// that check, or any of its statements later, finds the file damaged
// (Corrupt); at its start it keeps only the newest set-aside set
// (PruneBroken). A read-only open never creates the database and never sets
// anything aside; like engine's precheck, on a cleanly closed WAL file it may
// create SQLite's own empty -wal and -shm.
//
// The files: open.go (open, judge, set aside, the damage checks, start over),
// write.go (Write, AddReference, Prune, the keep requests, the dropped
// counts), read.go (List, Get and the queries) and store.go (the types).
package trace
