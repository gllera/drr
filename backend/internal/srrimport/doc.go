// Package srrimport holds the frozen decoders of srr's v3 store format, the
// format srr wrote at the drr-fork-point tag: the root (db.gz), the generation
// manifest and its name table, the config.gz sidecar, the data-pack lines and
// the seen sidecar. `drr import srr` (package importer) reads an srr store
// through it and through nothing else.
//
// FROZEN CODE. Every declaration is either copied from the tag or added by
// one of the edits below, and each says which: a `tag:<file>:<lines>` comment
// names the source (read it with `git show drr-fork-point:backend/<file>`),
// and "edit N" names the edit that added or changed it. The bodies are
// verbatim (decode logic, bounds checks, error text) except for these edits,
// and only these (step-4 design §1.3, decision IMP-b):
//
//  1. Package and identifier renames, including exporting names.
//  2. Dropping writer-only methods and the fields nothing here reads: the
//     manifest's head, hb, mt, pack_off, next_pid, dby, gcm and inbox, with
//     validateCore's checks on them, and the name table's pre-cutover override
//     map. The config sidecar's out slots decode as raw JSON, kept only so
//     their presence can be reported.
//  3. A plain result (Seen, SeenEntry) instead of srr's in-memory seen pool.
//  4. Reading from a store root directory instead of a store.Backend (ReadGz,
//     and ReadRoot, ReadManifest and ReadConfig over it): the key must match
//     the grammar before any path join, and the final component is opened
//     O_NOFOLLOW|O_NONBLOCK, then fstat'ed as a regular file. Intermediate
//     directories may be symlinks.
//  5. The version gate (FormatError): the root and the manifest must be at
//     FormatVersion. A root at v ≤ 1 is ErrLegacyFormat; a root at v == 2 or
//     v > 3, and a manifest at any other v, is ErrUnsupportedFormat (srr wrote
//     no manifest before its cutover, so a manifest is never legacy). There is
//     no legacy-root decoder. config.gz keeps srr's own gate (only a newer v
//     is refused).
//  6. Lines' tombstone probe: each line is decoded a second time into a
//     json.RawMessage `c`, and a line whose c key is absent is a compaction
//     tombstone ("c":null is not one). A decode error names the line's
//     1-based number in the object.
//
// Do not improve this package and do not sync it to drr's own code: it reads
// what srr wrote, and srr's format does not move. A reviewer diffs each body
// against the tag, and every difference must be one of the edits above. The
// package imports only the standard library (TestImportsOnlyTheStandardLibrary),
// so nothing of drr's (engine, mod, ingest) can change how an srr store
// decodes. Plan 4b.6 excludes it from the coverage floors (design §1.4).
package srrimport
