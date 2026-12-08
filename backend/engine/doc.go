// Package engine is drr's whole storage layer (spec §3, D74): drr.db and
// every SQL statement over it, and the assets/ tree beside it. It has no
// globals, no network and no ingest or pipe execution; the main package's
// store session (db.go) is how commands use it.
//
// By concern:
//
//   - The connection layer: engine.go (Open, Store.Read and Store.Write, each
//     one transaction), sqldb.go (the mandatory pragmas, the read pool, the
//     one-connection write pool and the per-write preconditions: the compiled
//     schema version and drr.db's (dev, ino)) and schema.go (the migrations).
//     One baseline creates schema 5, its DDL verbatim the text the retired
//     chain of migrations 1–5 left and pinned by testdata/schema.sql
//     (TestSchemaGolden), to which a fresh store then adds migration 6
//     (feeds.cm) and the later ones, so the golden is the latest schema,
//     SchemaVersion (15); a store below 5 is refused with the tag
//     drr-schema-chain-final named (D100).
//   - The bodies: member.go encodes an article's body as one gzip member, kept
//     in its own bodies row, written and deleted with the article row (D77).
//   - The write protocol: append.go (Append, the members prepared before
//     BEGIN with the watch verdicts pre-matched on Prepared.Watch, re-matched
//     live only for a rule changed since, D77), feeds.go, recipes.go, watch.go,
//     seen.go (the dedup pool; its window bit is a feed's boundary snapshot,
//     D92), checkpoint.go (D94) and settings.go.
//   - The read side: state.go (/api/state's feeds, counts and rules, the saved
//     set), pages.go and lanes.go (a lane's pages), search.go (FTS5 over the
//     folded title, fold.go's Fold, which the reader shares byte for byte) and
//     articles.go (drr art's listing and a body read).
//   - Read state: readstate.go's MarkRead, MarkLane and SetSaved, each in the
//     caller's write transaction, so rgen moves (D52). dedup.go's
//     RecordDedupKeys (D184, schema 13) writes a feed session's
//     dedup rows and marks read, through MarkRead in the same COMMIT, a new
//     article whose key another feed stored within DedupWindow and its own
//     feed did not;
//     PruneDedupKeys is the cycle end's budgeted prune past it.
//   - Expiry and deletion: delete.go. Both release asset keys through
//     article_assets, and watch and category hits, sorts rows, summary queue rows and dedup rows (and a feed's category source), in set
//     statements over the deleted ids and never decode a body under the write
//     lock (D76); a feed is deleted in budgeted batches (DeleteFeedBatch,
//     D77), and so is a category branch (categories.go's
//     DeleteCategoryBatch, D136). Categorizing is opt-in (D138): sorting.go's
//     candidates are the articles of ClaimedFeeds only, ApplySorts and
//     RecordMisses skip an article whose feed no source claims any more,
//     and ReleaseUnclaimedBatch (setting crel) deletes the hits and sorts
//     rows of articles a removed claim left unclaimed.
//   - Assets: the references move with the rows that hold them (append.go,
//     delete.go); assets.go is the sweep, which unlinks a file only after the
//     durable commit that left n = 0, and SetAssetSize (`drr asset heal`);
//     assetkeys.go is AssetKeys, the keys a body references; assetstore.go is
//     the tree's five Asset* methods and SweepTempLeftovers, the store-wide
//     sweep of stale <key>.tmp.<pid>.<n> leftovers (D78).
//   - store check and --repair: check.go. SQL only, each body's gzip framing
//     against its isize, an article without a body row and a body row without
//     an article included, the category counters, hits and sorts rows
//     (D136; the tree's own sources, row -1, are a live holder, D138), then a listing of assets/ whose stranded leftovers
//     are warnings (D78), as an interrupted branch deletion is. A repair
//     deletes an orphan body and refuses over a failing integrity_check, a
//     damaged body or a bodiless article.
//   - FTS5's merge policy: ftsmerge.go (D78). ensureFTSConfig writes
//     automerge=0 and crisismerge=32; MergeFTS runs one budgeted merge round
//     per write transaction.
//   - drr.db's whole-file operations: backup.go (D78). BackupTo is VACUUM INTO
//     a temporary name, a new instance written into the copy (D99), fsynced,
//     then hard-linked or renamed into place; Vacuum is VACUUM on the write
//     connection, then a TRUNCATE checkpoint; ReferencedAssetKeys reads a
//     snapshot.
//
// The rules an edit must keep are the backend guide's invariants
// (backend/CLAUDE.md) and spec §2.3, §3.3–§3.5.
package engine
