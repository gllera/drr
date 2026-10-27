// Command drr is the whole of drr: the CLI, `drr serve` (the reader, the read
// and admin APIs, /assets/ and, with --interval, the fetch loop), the MCP
// tools and the fetch cycle, over the store session (db.go) the commands use
// to reach the engine. This comment is the main package's tour; each symbol's
// own comment has its rules, and backend/CLAUDE.md the invariants and the
// file map.
//
// # The CLI
//
// main.go holds the CLI struct (kong), Globals and config resolution, and the
// exit codes exitCodeFor maps: 1 generic; 3 busy, the store's write lock
// (os.ErrExist); 4 errValidation, an inconsistency store check found; 5
// store I/O. Two more come from elsewhere: the engine's onFatal exits 70 when
// drr.db changed under the process (another schema version, or the file
// replaced), and kong exits 80 on a usage error. flags.go holds the scoped
// fetch-cycle and network flag groups, and each command group is a cmd_*.go.
//
// With per-feed sessions (D75), a `drr fetch` that exits 3 had at least one
// session of its cycle, a feed's or the cycle end's, fail to commit; its
// "fetch complete" line says how many feeds did (committed=, errored=,
// cancelled=) and carries duration_s and child_cpu_s, the reaped children's
// CPU over the cycle. A feed whose own subprocesses spent slowFeedChildCPU or
// more gets an INFO "slow feed" line (fetch_rusage.go, D105).
//
// # Store sessions
//
// A DB (db.go) is the process store plus one SQLite transaction, and each
// write names what it writes (D74): SaveFeed diffs a feed against the clone
// taken before the edit and writes exactly the changed columns, for an
// operator's edit and a fetch session alike. A URL change keeps the feed's
// seen rows, window and pool; setFeedURL resets only the fetch state (D92,
// decision C). Reads query the transaction on every call (the write path's
// feedForWrite skips the saved-count join the display reads make, D76),
// except Recipes, read once per session and re-read after the session's own
// PutRecipe or DeleteRecipe.
//
// Only openStoreMigrate (serve startup) and `store migrate` create a store;
// openStore opens Mode Existing, which refuses a missing or empty drr.db
// (exit 5, naming `store migrate`, D101). withDB and withDBCtx run one
// session, which commits when its function returns nil; errRollback rolls it
// back and answers nil (the dry runs). A committed write that requested a
// sweep or zeroed an asset reference runs one asset sweep after it (D47).
// mergeFTSRounds (D78) runs the FTS5 merge rounds after a committed cycle
// end, after the session that finishes a feed deletion (removeFeed) and after
// a committed `store check --repair`; sweepStoreLeftovers sweeps stale asset
// temp files at serve start and at the first cycle end of each UTC day in the
// loop (D78, D89). art.go, watch.go, seen.go and recipes.go are the listing,
// the watch rules, the dedup pool and the recipe resolution over the session.
//
// # The fetch cycle
//
// runFetch (fetch_loop.go) is the cycle, in three steps (D75): a snapshot read
// whose fetched_at seeds the cycle's stamp floor (D1); the fan-out, one worker
// per feed behind the host gate (2 feeds a host; 1 slot per external ingest
// command and grant, D103), which fetches its feed with no transaction open
// (feed.go's ingest, processing.go's pipeline, assets.go's uploads and, for a
// feed with Summarize ticked, summarize.go's best-effort summaries of its new
// articles with its gate slot given back, D156) and then commits it at
// once in its own short write session (fetch_commit.go's commitFeed, whose
// applyFetched guards discard a whole record, D92's window fingerprint among
// them, and which stores read a deal another feed stored, fetch_dedup.go,
// D184); and closeCycle, the cycle-end session (stamp, seen
// eviction, one budgeted expiry and dedup-row prune), its one asset sweep, the removal of the cache sources the
// cycle's committed records consumed (removeCycleSources, fetch_cache.go,
// D90), then the merge rounds and the daily sweeps (D89).
// fetch_select.go picks the feeds and cmd_fetch.go holds the command.
//
// A fetch the cycle's cancellation cut (Feed.cut) records nothing and is
// counted cancelled= (D102). A committed session's alert is handed off after
// its worker gives back its slots (fetchResults.handOff, notify.go), and
// runFetch returns once the alerts are out. runCycleSafe recovers a panic in
// the cycle, a feed's session and an alert's delivery, runFeedFetch one in a
// feed's fetch, and mod.Session.Process one in a pipeline step (D125: the item
// is dropped, not the feed). --interval loops the cycle with per-feed backoff.
//
// One cycle runs at a time per process (fetchCycles, D104): fetchLoop and
// onDemandCycle (the reader's Fetch now and Fetch all, drr_fetch) hold its
// one slot for a whole cycle, and runFetch takes none, so the tests that run
// two runFetch at once stand in for two processes. An on-demand caller that
// has to wait is told (the fetch stream's waiting frame, msgMCPFetchWaited),
// and its context bounds only that wait: the cycle runs under the loop's
// detached cycleContext, cancelled shutdownGrace after the shutdown context
// that serve and mcp install (setStop), and both wait for it (drain) before
// main closes the store. progress.go is the status line.
//
// # HTTP
//
// cmd_serve.go builds the mux: /api/ (the API with its headers, the fetch-only
// guard and the remote-caller mark of command_authority.go, D114), /assets/,
// / (the shell), hostGuard around everything, and the admin routes.
// serve_reader.go, serve_list.go, serve_article.go and serve_marks.go are the
// read API; serve_assets.go is /assets/* (the fixed type table);
// serve_shell.go and shell_mime.go serve the embedded reader. serve_mcp.go is
// /mcp (bearer check, stateless JSON Streamable HTTP) and serve_mcp_token.go
// loads its token file, both only with --mcp-token-file (D91).
// serve_feeds.go, serve_recipes.go, serve_tools.go, serve_overview.go and
// serve_fetch.go are the admin API. api_dto.go is the read API's wire
// contract; cmd_gents.go emits it into the reader's format.gen.ts with the
// constants the reader shares: the API's bounds, mod.URLSchemes and
// mcp_health.go's thresholds (D115).
//
// # MCP
//
// 19 tools over stdio (`drr mcp`, cmd_mcp.go) and HTTP (/mcp, D91), each
// wrapping the function the CLI and the reader's dialogs call (mcp.go has the
// registry and the stdout rule). Reading (mcp_tools.go, mcp_marks.go,
// mcp_article.go with htmltext.go; D93, D94): drr_list_articles,
// drr_get_article (plain text from x/net/html's tokenizer alone, linear in the
// body, D111; never marks read), drr_mark_read, drr_mark_lane_read and
// drr_save, the marks one write session each, so rgen moves. Feeds:
// drr_overview, drr_feed_health (mcp_health.go, the reader's grading, D85),
// drr_preview_feed, drr_resolve_feed, drr_add_feed, drr_update_feed (alone in
// merging on absent fields) and drr_fetch (a cycle that fails after feeds
// reported returns an error result that still carries the per-feed report,
// D75). Rules and recipes (mcp_config.go, D93): drr_list_watch_rules,
// drr_set_watch_rule, drr_remove_watch_rule, drr_set_recipe,
// drr_remove_recipe. Checkpoints (mcp_checkpoint.go, D94): drr_get_checkpoint
// and drr_set_checkpoint, named article ids in settings that bump neither gen
// nor rgen, whose descriptions state the one workflow that skips nothing.
// Every tool states all its annotations (TestEveryMCPToolStatesItsHints).
package main
