# CLAUDE.md

## Project

**drr backend** — one Go binary, `drr`: the fetch pipeline, the store (one SQLite database, each
article's body a gzip member in its `bodies` row, plus the `assets/` tree), the read and admin APIs, the
embedded reader, the CLI and the MCP tools. The Go module is `drr`, rooted at `backend/`. The
contract is the published design, [`docs/DRR-DESIGN.md`](../docs/DRR-DESIGN.md): §2 (shape,
SQLite and writer exclusion, the security baseline), §3 (storage engine), §4 (the API), §8
(tests and gates). Implementation decisions that refine it (D1–D96 and the
per-step ratifications) are in the local, git-ignored decision log
`docs/superpowers/plans/00-decisions.md`; where the two disagree, the decision log is the later
word.

## Commands

The root `Makefile` is the entry point; prefer it over raw `go` commands.

- `make build-be` — `dist/drr` with the real reader embedded (`-tags webui`, so it builds the
  frontend first), then the tagged test that the embed is the bundle, not the stub.
- `make test-be`, `make vet-be` — `go test ./...` with the coverage ratchet (D119: a set-mode profile, then
  `scripts/check-coverage.sh` against `scripts/coverage-floors.tsv`), `go vet ./...` (untagged: the stub shell, no
  Node needed). `test-be` and `test-race-be` set `TMPDIR` to the fixed per-user tmpfs
  dir `/dev/shm/drr-test-<uid>` where `/dev/shm` exists (D116; `TEST_TMPDIR=` turns it off): a
  raw `go test` puts every test store on the disk `/tmp`, at production fsyncs.
- `make lint-be` — golangci-lint, gate-clean (`backend/.golangci.yml` says why each rule is on or
  off). `make format-be` / `make format-check-be` — gofmt.
- `make generate` / `make generate-check` — rewrite / freshness-check
  `frontend/src/js/format.gen.ts` from the wire declarations (`drr gen-ts`, hidden; an untagged
  `go run` with `DRR_CONFIG_INLINE='{}'`).
- `make verify-be` — vet, gofmt, lint, build, tests, generate-check, the script gates
  (`check-coverage-test`, `drr-update-test`, `drr-deploy-test`, `check-docs`) and `release-bins`.
- Outside `verify`: `make test-race-be` (`-race -shuffle=on`, without `internal/perfdb`, D112; a lane of `make gate`), `make fuzz-be` (`FUZZTIME` per target; the nightly
  `fuzz.yml` runs it at 5m), `make bench-be` and `make perf` (the read API's performance gate,
  below).
- `make release VERSION=…` — the gated cross-compile; `make release-bins` — the ungated one
  `release.yml` runs (linux/darwin, amd64/arm64; `CGO_ENABLED=0`).

Inside `backend/`: `go test ./engine`, `go test -run TestName .`, `go build -o /tmp/drr .` (an
untagged binary serves the stub page instead of the reader).

## Packages

| Package | What it owns |
|---|---|
| `.` (main) | The CLI (kong), `drr serve` and its routes, the MCP server, the fetch cycle, and the store session (`db.go`) the commands use over the engine |
| `engine/` | The whole storage layer (D74): `drr.db` and every SQL statement, the article rows and their `bodies` rows (`member.go`: the member encoding), the write protocol, the read side (state, pages, search), read state, expiry, asset accounting, `store check`/`--repair` (SQL only, each body's gzip framing against its `isize` included, an article without a body row and a body row without an article, then a listing of `assets/` whose stranded atomic-write leftovers are warnings, D78; a repair deletes an orphan body and refuses over a failing `integrity_check`, a damaged body or a bodiless article), FTS5's merge policy (`ftsmerge.go`, D78: `ensureFTSConfig` and `MergeFTS`, one budgeted merge round per write transaction) and `drr.db`'s whole-file operations (`backup.go`, D78: `BackupTo`, `VACUUM INTO` a temporary name, a new `instance` written into it (D99), fsynced, then hard-linked or renamed into place; `Vacuum`, `VACUUM` on the write connection then a `TRUNCATE` checkpoint; `ReferencedAssetKeys` over a snapshot). It also holds `drr.db`'s connection layer (`sqldb.go`, `schema.go`: the mandatory pragmas, the read pool and the one-connection write pool, the migrations — one baseline creates schema 5, its DDL verbatim the text the retired 1–5 chain left and pinned by `backend/engine/testdata/schema.sql`, and a store below 5 is refused with the tag `drr-schema-chain-final` named (D100) — and the per-write preconditions) and the `assets/` tree's five `Asset*` methods on `*Store` plus `SweepTempLeftovers`, the store-wide sweep of stale `<key>.tmp.<pid>.<n>` leftovers (`assetstore.go`) |
| `mod/` | The content pipeline's modules (`#sanitize`, `#minify`, `#readability`, `#filter`, `#dedupmedia`, `#unlazy`, `#embed`, `#enclosure`, `#untrack`, `#selfhost`), compiled once per fetch into stateless steps (`Compile`, D125: a bad parameter fails the pipe there, a step's panic costs its item), external mods, the subprocess environment and secret scopes, and the HTML parser's amplification guard (`amplify.go`, D110: `ParseBodyFragment`, the write path's one parse, refuses content whose tree could amplify; `processItem` defuses such an item before the pipeline; `#readability` refuses such a page) |
| `ingest/` | Ingest strategies: the built-in `#feed` parser and discovery, and the external-command protocol |
| `internal/jsonx/` | encoding/json/v2 set to behave as encoding/json did (D96): `Marshal`, `MarshalIndent` and `Encode` write v1's bytes, `Unmarshal` and `NewDecoder` read with v1's leniency; `jsonx_test.go` pins both against v1's captured output |
| `internal/perfdb/` | The 1M-article perf stores and the per-CPU calibration behind `make perf`; never imported by the binary; its cache drops entries unused for 14 days (D117) |
| `webui/` | The embedded shell: `embed_real.go` (`-tags webui`, `backend/webui/dist/` copied from `dist/drrf/`) or the committed stub |

The catalogs of the `mod/` modules and the `ingest/` strategies, and the asset uploader's detail,
are in [`backend/docs/ARCHITECTURE.md`](docs/ARCHITECTURE.md). Read the section before editing one.

## The main package, by concern

- **CLI** — `main.go` (the `CLI` struct, `Globals`, config resolution, and the exit codes
  `exitCodeFor` maps: 1 generic; 3 busy, the store's write lock (`os.ErrExist`); 4
  `errValidation`, an inconsistency `store check` found; 5 store I/O. Two more come from
  elsewhere: the engine's `onFatal` exits 70 when `drr.db` changed under the process (another
  schema version, or the file replaced), and kong exits 80 on a usage error), `flags.go` (the
  scoped fetch-cycle and network flag groups), and one `cmd_*.go` per command group. With
  per-feed sessions (D75), a `drr fetch` that exits 3 ("store busy") had at least one session of
  its cycle, a feed's or the cycle end's, fail to commit, and the "fetch complete" line says how
  many feeds did (`committed=`, `errored=`). The line also carries `duration_s` and `child_cpu_s` (the
  process's reaped-children CPU over the cycle, asset jobs included), and a feed whose own
  subprocesses spent `slowFeedChildCPU` (`fetch_rusage.go`) or more gets an INFO `slow feed` line
  (`mod.WithCPUMeter`; asset leader jobs are charged to no feed) (D105).
- **Store sessions** — `db.go`: a `DB` is the process store plus one SQLite transaction, and each
  write names what it writes (D74): `SaveFeed` diffs a feed against the `clone` taken before the
  edit and writes exactly the changed columns (spec §3.4 rule (c)), for an operator's edit and a fetch session alike; a URL change keeps the feed's seen rows, window and pool, and `setFeedURL` resets only the fetch state (D92, decision C: a same-source repoint re-ingests nothing; a new source whose GUIDs collide with the old one's skips those items); beside `AddFeed`,
  `PutRecipe`, `SetDedupDays`; reads query the transaction on every call (the write path's feed read, `feedForWrite` over `engine.Tx.FeedRow`, skips the saved-count join the display reads `Feed`/`FeedByID` make, D76), except
  `Recipes`, read once per session and re-read after the session's own `PutRecipe` or
  `DeleteRecipe`. Only `openStoreMigrate` (serve startup) and `store migrate` create a store: `openStore` opens Mode
  Existing, which refuses a missing or empty `drr.db` (exit 5, naming `store migrate`; D101). Tests
  open with Mode Migrate (`resetStoreForTest`); `refuseMissingStores` restores production's zero options.
  `withDB`/`withDBCtx` run one session, which commits when its function returns nil;
  `errRollback` rolls it back and answers nil (the dry runs). A committed write that requested a
  sweep or zeroed an asset reference runs one asset sweep after it (D47). `mergeFTSRounds` (D78)
  runs FTS5 merge rounds of `ftsMergePages` (256) leaf pages, each its own write transaction, until
  one does no work or `ftsMergeMaxRounds` (32) have run: after a committed cycle end, after the
  session that finishes a feed deletion (`removeFeed`) and after a committed `store check
  --repair`. A round in flight finishes, the caller's context is
  checked before each, and a failed round is a warning the next call retries.
  `sweepStoreLeftovers` runs the store-wide leftover sweep at `drr serve` start and at the first
  cycle end of each UTC day in the loop (D78, D89). `art.go`, `watch.go`, `seen.go` and `recipes.go` are the
  listing, the watch rules, the dedup pool (its `window` bit is the per-feed boundary snapshot,
  D92) and the recipe resolution over it.
- **The fetch cycle** — `fetch_loop.go` (`runFetch`, D75; `fetch_select.go` picks the feeds, `fetch_commit.go` writes a feed's session, `fetch_cache.go` sweeps the asset cache, `cmd_fetch.go` holds the command): a snapshot read, whose `fetched_at`
  seeds the cycle's stamp floor; then the fan-out, one worker per feed behind the host gate (2 feeds a host; 1 slot per external ingest command and grant, D103), which
  fetches its feed with **no transaction open** (`feed.go`: ingest, `processing.go`'s pipeline,
  `assets.go`'s uploads) and then commits it at once in its own short write session
  (`fetch_commit.go`'s `commitFeed`): the feed's items sorted by published, their members
  prepared at `max(now, floor)` and the watch rules pre-matched (verdicts on `engine.Prepared.Watch`, carrying the rule's name and spec; the insert reuses one only when the live rule matches both, else matches live, D77) before `BEGIN`; inside it, `applyFetched` re-reads the feed's row
  and discards the record when the feed was deleted, its URL changed, another fetch advanced its
  fetch state or moved its window (D92: by the window's fingerprint, the count, the sum and the sum of
  hi16·lo16 products of its `window = 1` hashes, `SeenWindowSum` against the snapshot pool's), or an own asset file is missing; a surviving record saves its fetch state, `Append`s
  its articles only when it has any, and runs `StampSeen`, `SetSeenWindow` (the response's GUID hashes become the feed's `window = 1` rows, D92; skipped when they are exactly the snapshot's window, `Feed.seenWindowSame`) and
  `EvictSeenCap` (that feed's own flood cap over its `window = 0` rows, nothing else) when it stamped or set a window; a kept record whose session commits returns
  the alert it owes (a discarded or failed one owes none). A fetch the cycle's cancellation cut (`Feed.cut`:
  its fetch returned an error under the cancellation, or the cancellation reached its pipeline,
  D102) records nothing, runs no session and is counted `cancelled=`. The worker reports the
  feed (progress line, `onFeed`) with what its session left, both errors when the fetch and the
  session failed, then gives back its slots and hands the alert to a goroutine
  `runFetch` waits for
  (`fetchResults.handOff`); `runCycleSafe` recovers a panic in the cycle, in a feed's session and
  in an alert's delivery, naming which, `runFeedFetch` one in a feed's fetch, and
  `mod.Session.Process` one in a pipeline step (D125: the item is dropped, not the feed).
  After the last worker, `closeCycle` runs the cycle-end
  session (an empty `Append` that stamps `fetched_at`, `EvictSeen` — age, dead and disabled feeds; the age and disabled-feed passes leave
  `window = 1` rows alone, only a dead feed loses every row (D92) — once per UTC day, the cap every session, D77 — and one budgeted `Expire`) and the one asset
  sweep after its COMMIT; then, whatever that session's outcome and at every cycle end (never
  behind D89's daily gate), the cache sources its committed records consumed are removed
  (`removeCycleSources`, D90): `commitFeed` handed each record's `Feed.ownSources` to the cycle as
  consumed (committed and kept) or kept (discarded, failed), and the cycle end removes the consumed
  ones no record of the cycle kept — never at a feed's commit, since another feed of the cycle may
  have found the file and not uploaded it yet. Then the FTS5 merge rounds (after a committed session only, D78), the
  ingest-cache age sweep (what no committed record consumed) and the store-wide leftover sweep
  (both once per UTC day in the `--interval` loop, every run otherwise, D89; D78), then the "fetch
  complete" line.
  `runFetch` returns once the alerts are out, with the first feed error joined with the cycle
  end's. `--interval` loops it with per-feed backoff. One cycle runs at a time per process
  (`fetchCycles`, D104): `fetchLoop` and `runOnDemandCycle` (the reader's Fetch now and Fetch
  all, `drr_fetch`) hold its one slot for a whole cycle, and `runFetch` takes none, so the tests
  that run two `runFetch` at once stand in for two processes. An on-demand caller that has to
  wait is told (the fetch stream's `waiting` frame, `drr_fetch`'s note), and its context bounds
  only that wait: the cycle runs under the loop's detached context (`cycleContext`), cancelled
  `shutdownGrace` after the shutdown context `serve` and `mcp` install (`setStop`), and both
  wait for it (`drain`) before main closes the store. `notify.go` is the failure hook;
  `progress.go` the status line.
- **HTTP** — `cmd_serve.go` builds the mux (`/api/` → the API with its headers, the fetch-only
  guard and the remote-caller mark of `command_authority.go`, D114; `/assets/`; `/` → the shell;
  `hostGuard` around everything) and the admin routes.
  `serve_reader.go`, `serve_list.go`, `serve_article.go` and `serve_marks.go` are the read API;
  `serve_assets.go` is `/assets/*` (the fixed type table); `serve_shell.go` and `shell_mime.go`
  serve the embedded reader. `serve_mcp.go` is the `/mcp` route (bearer check, stateless JSON
  Streamable HTTP) and `serve_mcp_token.go` loads its token file, both only with `--mcp-token-file`
  (D91). `serve_feeds.go`, `serve_recipes.go`,
  `serve_tools.go`, `serve_overview.go` and `serve_fetch.go` are the admin API. `api_dto.go` is
  the read API's wire contract, and `cmd_gents.go` emits it into `format.gen.ts` with the
  constants the reader shares: the API's bounds, `mod.URLSchemes` and `mcp_health.go`'s thresholds
  (D115).
- **MCP** — `mcp.go`, `mcp_tools.go`, `mcp_marks.go`, `mcp_article.go` (with `htmltext.go`),
  `mcp_health.go`, `mcp_config.go`, `mcp_checkpoint.go`, `cmd_mcp.go`: 19 tools over stdio (`drr mcp`) and HTTP (`/mcp` in
  serve, D91), each wrapping the function the CLI and the reader's management dialogs call. Reading:
  `drr_list_articles` (with `unread_only`/`saved_only`, and `read`/`saved` on each article; `after`
  an article id, strictly above it and bounding `total` too; `exclude_feed_ids`/`exclude_tags`,
  refused when no feed has the id or carries the tag; `excerpt_chars` 1–1000, an `excerpt` and
  `excerpt_truncated` per article from `htmlExcerpt`, the first 32 KiB of the body rendered by
  `htmlText`'s renderer in bare mode, with the page held to about 48 KiB and the context checked
  before each article, D94),
  `drr_get_article` (plain text by default, never marks read; `htmlText` renders from
  `x/net/html`'s tokenizer alone, never `html.Parse`'s tree, so its cost is linear in the body and
  no body can grow a tree, D111), `drr_mark_read`, `drr_mark_lane_read`
  (the reader's lane tokens), `drr_save`. Feeds: `drr_overview`, `drr_feed_health` (the reader's
  grading, D85), `drr_preview_feed`, `drr_resolve_feed`, `drr_add_feed`, `drr_update_feed`,
  `drr_fetch` (`drr_update_feed` alone merges on absent fields; a `drr_fetch` cycle that fails after feeds reported returns an error result that still carries the per-feed report (D75), as the fetch stream the reader reads keeps its feed events before its in-band error; a call made while another cycle runs waits for it and its result says so, `msgMCPFetchWaited`, D104). Rules and recipes: `drr_list_watch_rules`, `drr_set_watch_rule`,
  `drr_remove_watch_rule`, `drr_set_recipe`, `drr_remove_recipe` (D93). Checkpoints (D94), where a summary left off: `drr_get_checkpoint`,
  `drr_set_checkpoint`, named article ids (−1 to the newest id) in `settings` under
  `checkpoint:<name>`, which bump neither `gen` nor `rgen`; their descriptions state the one
  workflow that skips nothing (R7): read `last_id` L first, list with `after` = the checkpoint and
  `before` = L+1 to each listing's end, then set the checkpoint to L. Every tool states all its
  annotations; the marks are `Tx.MarkRead`/`MarkLane`/`SetSaved` in one write session each, so `rgen`
  moves. Pinned by `TestMCPMarkReadFlipsAndLeavesOthers`, `TestMCPMarkLaneRead`,
  `TestMCPMarkLaneReadRefusesBadLanes`, `TestMCPSaveFlipsAndRefusesMissing`, `TestMCPGetArticle`,
  `TestMCPGetArticleMissingAndExpired`, `TestHTMLText`, `TestFeedStatus`, `TestFeedHealthReport`,
  `TestFeedHealthUnreadCount`, `TestMCPFeedHealth`, `TestMCPWatchRules`, `TestMCPRecipes` and
  `TestMCPConfigToolAnnotations`, `TestHTMLExcerpt`, `TestHTMLExcerptTokenFallback`,
  `TestHTMLTextRendersAFullDocument`, `TestHTMLTextUnchangedByBareMode`, `TestMCPListArticlesAfter`, `TestMCPListArticlesExclude`,
  `TestMCPListArticlesExcludeRefusesUnknown`, `TestMCPListArticlesExcerpt`,
  `TestMCPListArticlesExcerptPageBudget`, `TestMCPListArticlesWithoutExcerptUnchanged`,
  `TestMCPListPageStopsWhenTheClientGoesAway`, the `TestMCPCheckpoint*` tests (the R7 workflow end
  to end in `TestMCPCheckpointWorkflowSkipsNothing`), `TestMCPSetCheckpointRefusals` and
  `TestMCPSetCheckpointRefusesABadNameWhileBusy`; the render's linear cost on the shapes that
  amplify `html.Parse` by `TestHTMLExcerptLinearOnHostileInput` and
  `TestHTMLTextLinearOnHostileInput` (their allocation bounds skip under `-race`,
  `race_test.go`); the registry and the listing by `TestEveryMCPToolStatesItsHints`,
  `TestMCPListArticlesUnreadAndSaved` and `TestMCPMarkReadThenListUnreadRoundTrip`, and in the
  engine `TestListArticlesUnreadFilter`, `TestListArticlesSavedFilter`,
  `TestListArticlesCarriesReadAndSaved`, `TestListArticlesAfter`, the plan shapes in
  `TestListArticlesPlans` and, for checkpoints, `TestCheckpointNames`, `TestSetCheckpoint`,
  `TestCheckpointsListsSortedAndIgnoresOtherSettings`, `TestSetCheckpointNeedsAWriteTx`,
  `TestSetCheckpointBumpsNothing` and `TestCheckpointMalformedValue`.

## Invariants (preserve when editing)

Spec §2.3, §3.3–§3.5 and §2.6 have the reasons; these are the rules an ordinary edit can break.

- **SQLite's write lock is the only writer exclusion.** Writes go through the one-connection write
  pool and always `BEGIN IMMEDIATE`; there is no lock file, flock, lease or global `--force`.
  `SQLITE_BUSY`, `SQLITE_LOCKED` and a write-connection wait past 30 s are `engine.ErrBusy`,
  which wraps `os.ErrExist`: serve answers 409, MCP "store busy", the CLI exit 3 (D7).
- **No network I/O and no ingest, pipe or asset command inside a write transaction.** Members are
  compressed and asset keys collected before `BEGIN`, per feed, by its worker; the fan-out's read
  transaction ends before any request. Write transactions stay short: a fetch cycle commits each
  feed in a session of its own (D75), and expiry deletes at most 5,000 rows per cycle, in the
  cycle-end session; FTS5 merges in rounds of their own (`mergeFTSRounds`, D78), never inside a
  feed's or the cycle end's COMMIT. `store check --repair` and `drr store vacuum` are the
  operator's long writes.
- **Every write transaction checks its preconditions** right after `BEGIN IMMEDIATE`: the schema
  version is the compiled one and `drr.db`'s `(dev, ino)` is the one opened; otherwise it rolls
  back and the process exits. Nothing opens `drr.db`, `-wal` or `-shm` except through SQLite.
- **The body row is written and deleted with the article row; one COMMIT is the crash argument**
  (D74, D77): an article's row (with its `isize`), its `bodies` row (the gzip member), FTS entry, watch hits, `article_assets` rows, asset
  references and counter deltas are written in one transaction, so there is no file to order
  against it and no recovery step. `article_assets` carries the keys a delete releases: expiry and
  feed deletion release them by SQL, in set statements over the deleted ids (D76), and never decode
  a body under the write lock. Feed deletion runs in budgeted write sessions (`Tx.DeleteFeedBatch`,
  `ExpireBudget` rows each; the feed row and its seen rows go with the last batch; `removeFeed`
  runs its own sessions, callers hold none), counters exact after each, so an interrupted deletion
  is finished by the next delete (D77).
- **FTS5's automerge stays off** (D78): the baseline writes `automerge=0` and `crisismerge=32`
  into every fresh store, and a Migrate-mode `Open` (serve startup, `store migrate`) puts them back
  (`ensureFTSConfig`, D100); a write never does, and an Existing-mode `Open`, which every
  read-only command uses, writes nothing (`TestReadOnlyCommandsNeverWriteFTSConfig`).
  Merging is `MergeFTS`'s budgeted rounds, never `optimize`, which rewrites the whole index in one
  transaction. Changing `ftsMergePages` or `ftsCrisismerge` changes the perf stores: bump
  `perfdb.GeneratorVersion`. `store check` opens a cursor on `articles_fts` before
  `integrity_check`, so FTS5 drops a structure cached before another connection's merge
  (`TestCheckSeesAnotherConnectionsMerge`).
- **Counters move by relative SQL only**, and a read-dependent quantity is computed in the
  statement that changes rows (`DELETE … RETURNING`). No column is written from a value read
  before its own `BEGIN IMMEDIATE`.
- **Ids are permanent and start at 0** (D5, D42): allocated inside the write transaction, never
  reused; id 0 is a valid feed and article everywhere, so never test an id for truthiness.
  `fetched_at` is non-decreasing in id (D1).
- **Two change counters**: `gen` for articles, feeds' reader-facing fields and watch rules; `rgen`
  for read state, bumped by every read-state transaction, including one that changes nothing
  (D52).
- **Assets**: a key is written by temp file + fsync + rename and never changed in place, except
  by `drr asset heal`; a file is unlinked only by the sweep, after the durable commit that left
  `n = 0`. A fetch cycle sweeps only after its cycle-end session, never after a feed's session: a
  slower feed's uploader may have found a zero-reference file on disk and skipped its upload (spec
  §3.3, D75). A `<key>.tmp.<pid>.<n>` leftover is removed only once older than 24 h: a young one
  may be another process's write in flight (D78). `/assets/` serves the type its key's extension
  names and nothing else (spec §3.6).
- **One fetch cycle at a time per process** (D104): every cycle runner but `runFetch`
  (`fetchLoop`, `runOnDemandCycle`) holds `fetchCycles`' slot for the whole cycle and gives it
  back on every path; no cycle starts once the installed shutdown context is done.
- **A consumed ingest-cache file goes only at its cycle's end** (D90): never at a feed's commit,
  and never one a discarded or failed record of the cycle kept; every other cache file is the age
  sweep's.
- **The fetch pipeline's guards stay exact** (spec §2.4): a record is discarded, never partially
  applied. A feed's failed session writes nothing of that feed and costs no other (D11, D75).
- **A feed's alerts follow its commits** (D12, D104): only a session that committed owes its
  alert, delivered after the worker has given back its slots, and `runFetch` returns once its
  alerts are out, so with one cycle at a time a feed's next cycle cannot overtake them. Alerts of
  different feeds are unordered. Nothing that holds a fetch slot waits on a hook.
- **The security baseline** (spec §2.6): every route requires a loopback `Host`; `/api/*` accepts
  only `fetch()`-shaped requests (the one exception is a `document` navigation to `GET
  /api/export`); no GET has a side effect; JSON bodies must be `application/json` and exactly one
  value. `decodeJSON` reads them with `encoding/json/v2` (D95): a member named twice or invalid
  UTF-8 is a 400, and names match their fields exactly; `drr feed apply` and `feed edit` decode
  their documents the same way. Every other read and write goes through `drr/internal/jsonx`
  (D96), which keeps encoding/json's bytes (the API vectors pin them). Over HTTP, `/api/*` and
  `/mcp`, a write or a probe may name a shell command only when the store already holds it
  verbatim on a feed or recipe (`command_authority.go`'s `refuseNewCommands`, called by
  `setRecipe`, `upsertView`, `commitImportedFeeds`, `saveFeedTwoPhase`'s first phase and
  `probeRecipes`; D114); a context without the remote mark is local (the CLI, stdio `drr mcp`)
  and may add one. The srr fix's attack corpus in `cmd_serve_test.go` stays byte-identical
  (3b-d); new reader-route cases go in `serve_contract_test.go`.
- **Exported names keep srr's spelling** (D24): `SRR_ASSET_DIR` for external pipe steps,
  `SRR_NOTIFY_*` for the notify hook, and secret names inside `secrets:` scopes.
  `TestExportedEnvNamesKeepSRRPrefix` pins all three. Every configuration *input* is `DRR_*`.
- **No production identifiers** (D40): tests and fixtures use `example.com`-style hosts.

## Configuration

`$DRR_CONFIG_INLINE` (raw YAML) wins over `$DRR_CONFIG` (a path), which defaults to
`$XDG_CONFIG_HOME/drr/drr.yaml`. Global and scoped flags read top-level YAML keys named after the
long flag; per-command flags nest under the command path (`serve: { addr: … }`). Precedence: CLI >
env > YAML > default. The `secrets:` section is scoped (`secrets → <scope> → <NAME> → <value>`); a
feed's resolved grant (feed, else recipe, else `default`) decides which scopes reach its external
commands, and no grant means none (SEC5). `drr config` prints the resolved values with secrets
masked.

## Tests

- **Engine** — `oracle_test.go` and `oracle_concurrent_test.go` check every query and mark against
  a brute-force model over a slice; `plan_test.go`, `plan_lanes_test.go` and the `TestPlan*` case
  beside each statement family assert the index each statement uses (`EXPLAIN QUERY PLAN`, spec
  §8's table); `property_test.go` checks the counters against a recount after random operations.
  Under `-race` the sequential oracle and brute walks skip themselves (D112, amending D71); the concurrent oracle stays. A seam-free engine test of about 0.1 s or more
  calls `t.Parallel`, as do the oracle's seeds; one that swaps a seam stays serial
  (`testutil_test.go` names them, D116). `TestSchemaGolden` pins a fresh store's schema to
  `backend/engine/testdata/schema.sql` (`go test ./engine -run TestSchemaGolden -update` rewrites it) and
  `TestOpenRefusesASchemaBelowTheBaseline` the refusal of versions 1–4 (D100);
  `body_test.go` reads bodies back; `check_test.go` drifts each item of the SQL check by SQL, a
  damaged body included, and repairs it. D76's pins: `TestExpireExactUnderAFetchedAtDip`,
  `TestListArticlesExactUnderAFetchedAtDip`, `TestScopedSearchMatchesTheOldShape` (the scoped
  search pages against the pre-D76 statement's shape, under D88's keyset order),
  `TestDropArticlesReleasesSharedKeysOnce`,
  `TestSeenCapBoundaryIsExact`. D92's pins: `TestEvictSeenCapExemptsWindowRows`, `TestEvictSeenKeepsWindowRows`, `TestSetSeenWindowReplacesTheFeedsWindow`, `TestPlanSeenWindow`, `TestSeenWindowSumFingerprintsTheFeedsWindow`, and in the main package `TestFetchWindowHoldsGUIDsOnly`, `TestFetchDisabledPoolKeepsItsWindow`, `TestFetchLargeWindowDedupesWholly`, `TestFetchWindowFollowsTheResponse`, `TestSaveFeedURLChangeKeepsSeen`, `TestFeedUpdURLChangeKeepsSeen`, `TestFetchOperatorRepointToTheSameSourceIngestsNothing`, `TestFetchFeedApplyRevertOfADiscoveredURLIngestsNothing`, `TestFetchDiscoveryRepointKeepsTheSeenRows`, `TestCommitFeedSetsTheWindow`, `TestCommitFeedDiscardsARecordWhoseWindowAPeerMoved`, `TestFetchWritesTheWindowOnlyWhenItChanged`, `TestSeenPoolWindow`. D77's pins: `TestBodyRowIsDeletedWithItsArticle`,
  `TestRepairRefusesOverABodilessArticle`, `TestDeleteFeedBatchInterruptedThenFinished` and
  `TestRemoveFeedRunsBudgetedSessions` (budgeted deletion), `TestInsertRematchesARuleChangedSinceThePreMatch`
  and `TestFetchCycleMatchesARuleEditedDuringTheFanOutLive` (the pre-match),
  `TestEvictSeenAgePassRunsOncePerUTCDay` and `TestCycleEndAgesTheSeenPoolOncePerUTCDay`. D78's:
  `ftsmerge_test.go` (`TestFTSConfigAtCreateAndMigrateOpen`, `TestReadOnlyOpenNeverWritesFTSConfig`, the
  round's no-more-work signal in `TestMergeFTSReportsNoMoreWorkOnOneSegment` and
  `TestMergeFTSMergesALevelThenReportsNoMore`, `TestCheckSeesAnotherConnectionsMerge`,
  `TestCheckReportsADamagedFTSStructure`); D89's: `fetch_loop_test.go`
  (`TestFetchLoopCadenceCountsFromCycleStart`,
  `TestFetchLoopCycleLongerThanIntervalRunsNextAtOnce`),
  `TestCloseCycleSweepsLeftoversOncePerUTCDay`, `TestCloseCycleSweepsTheCacheOncePerUTCDay` and
  `TestCloseCycleFailedSessionDoesNotConsumeTheSweepDay`;
  `backup_test.go` (`TestBackupTo*`: every body, a new instance per copy, a snapshot under
  concurrent writes and under another process's write lock, refused targets, the rename where hard
  links fail, no file after a failure; `TestReferencedAssetKeysListsLiveKeysOnly`); `TestSweepTempLeftovers*`
  (`assetstore_test.go`), and `TestCheckWarnsAboutLeftovers` and `TestRepairSweepsStaleLeftovers`
  (`check_test.go`). `ftsmerge_probe_test.go`'s `TestFTSMergeProbe` is D78's measurement harness
  over a copy of the data dir `DRR_FTS_PROBE` names, skipped without it; a measurement, never a
  gate.
- **API** — `serve_contract_test.go` is the read API's contract suite; `cmd_serve_test.go` is the
  guard and attack corpus; `api_vectors_test.go` writes `backend/testdata/api-vectors.json` from
  the real handlers (`-update-api-vectors`), and the frontend's fake server is checked against it.
  `backend/engine/testdata/search-vectors.json` and `fold-vectors.json` are likewise shared with
  the frontend's tests.
- **The imported shape** — `serve_imported_shape_test.go` builds through the engine the shape
  `drr import srr` left in the production store (gapped feed and article ids from 0, `created_at`
  0, every article and hit read, a `fetched_at` dip, a size-0 asset row, the sequence above the
  highest live id) and serves it end to end (D118).
- **Performance** — `make perf` builds or reuses two 1M-article stores (`~/.cache/drr-perf`,
  flock-guarded; generator 5 draws every body from production's size quantiles,
  `TestPerfBodiesMatchProductionShape`, and ends the build with the cycle end's FTS5 merge rounds,
  `TestPerfStoreMergesInTheCycleEndsRounds`; the cache key moves with the schema and generator
  versions), calibrates each pinned CPU (a spread over 15 % refuses to measure), then gates
  spec §8's p95 budgets and D61's write ceilings through the real handlers on 4 pinned cores. The
  search rows (paged `at=newest` shapes and an adaptive-deadline interrupt row, D88) WARN,
  never FAIL: informational by the operator's decision (D77 (4)) until the production store passes about 500,000 articles; two information rows time a search's
  `newer_unread` walk (`"con"* at=oldest` and `at=<deep id>`, D88). A breach goes to the operator; no implementer
  loosens a budget.
- **Real conditions, no I/O seam** — a failure a test needs is a real one: a shard dir without
  search permission fails the D3 stat gate (D11, `TestFetchStatErrorAbortsThatFeedsSession`); a
  deferred foreign key fails a feed session's COMMIT (D12, `commitTrap`, or `commitTrapWhen` for
  one feed's row; `cycleEndCommitTrap` for a deferred key on the `settings` update that fails the cycle end's COMMIT, D89); a planted `n = 0` row witnesses that a write sweeps only after it zeroed a
  reference (D47, `TestSweepsOnceAfterAWriteThatZeroedARef`); a commit hook, a read-only shard and
  a closed read pool keep repair's sweep, re-check and list honest (D50,
  `TestRepairFinishesAfterTheCallerGoesAway` and its two siblings in `check_test.go`); a trigger on
  an article delete fails only the cycle end's COMMIT, its expiry being the one write that deletes
  articles (D90, `TestFetchFailedCycleEndStillRemovesConsumedSources`). The hard
  link is the exception: no portable real condition refuses one, so `hardLink` and `sameDevice`
  (main) and `linkFile` (engine) are vars a test swaps (`TestLinkOrCopy`: a link refused on one
  filesystem is an error, across two it falls back to a copy; `TestBackupToRenamesWhereHardLinksFail`).
- **The fetch cycle** — `fetch_perfeed_test.go` pins the per-feed commits of spec §3.3 end to end
  (D75): `TestFetchCommitsEachFeedAsItFinishes`,
  `TestFetchWithinFeedOrderDatelessFirstNoCrossFeedSort`, `TestFetchFailedFeedCommitIsIsolated`,
  `TestFetchReturnsTheFeedErrorAndTheCycleEndError`,
  `TestFetchGuardDiscardLeavesTheOthersCommitted`, `TestFetchShutdownCommitsReadyFeeds`,
  `TestFetchCutInItsPipelineCommitsNothing` (D102),
  `TestFetchSweepsOnlyAtTheCycleEnd`, `TestFetchQuietCycleStillStamps`,
  `TestFetchCycleEndAgesOutAQuietFeedsSeenRows`, `TestFetchBlockedNotifyHookHoldsNoSlot` (nor
  any other feed's alert), `TestFetchAlertHandOffRecoversAPanic`. They synchronise on channels, gate files, the server's
  request order and polls of the store, never on a fixed sleep; `fetch_commit_test.go` drives
  `commitFeed` and `closeCycle` directly (`commitIn`), and
  `TestFetchMarkDuringTheFanOutKeepsCountersExact` is the counter oracle across a cycle.
  D104's pins: `TestOnDemandCycleWaitsForTheLoopsCycle` (told once, nothing fetched until the
  loop's cycle ends), `TestCycleSlotRefusesALeftCallerAndAShutdown`,
  `TestOnDemandCycleOutlivesItsCaller`, `TestFetchSSESaysItWaits`, `TestMCPFetchSaysItWaited`,
  `TestServeShutdownWaitsForAnOnDemandCycle` (`serve_shutdown_linux_test.go`, a real SIGTERM),
  `TestFetchCycleFailedBeforeItsFanOutGivesTheSlotBack` and
  `TestNotifyAlertsFollowEachFeedsCommits` (a fail, then the next cycle's recover). D90's
  pins: `TestUploadAssetsRecordsOwnSourcesOnce` and
  `TestUploadAssetsDeclinedMarkersAreNotOwnSources` (what the upload step records),
  `TestRemoveConsumedSourcesToleratesMissing`, and through whole cycles
  `TestFetchRemovesConsumedSourcesAtCycleEnd`,
  `TestFetchFailedCommitKeepsConsumedSources`, `TestFetchSharedSourceServesEveryFeedBeforeRemoval`
  (one worker: the second feed fetches after the first commits),
  `TestFetchSourceSharedWithAnUncommittedRecordIsKept` (kept wins),
  `TestFetchFailedCycleEndStillRemovesConsumedSources`, and, driving `closeCycle` directly,
  `TestCloseCycleRemovesConsumedMinusKept` and
  `TestCloseCycleRemovesConsumedSourcesAtEveryCycleEnd` (a second cycle end of the same UTC day,
  past D89's spent sweep day, still removes its consumed sources).
- **Store operations (D78)** — the merge rounds' placement: `db_test.go`
  (`TestMergeRoundsConvergeWithinTheCap`, `TestMergeRoundsStopBetweenRoundsWhenCancelled`,
  `TestRemoveFeedMergesAfterDone`, `TestReadOnlyCommandsNeverWriteFTSConfig`),
  `TestCloseCycleMergesAfterTheSession` and `TestStoreCheckRepairMergesAfterItsCommit`.
  `cmd_store_backup_test.go` and `cmd_store_vacuum_test.go`
  drive the two commands (`TestStoreCommandsRefuseAMissingStore`: neither creates a store), and
  `serve_backup_test.go` serves a `store backup --assets` DIR through the read API as a restore
  would (`TestStoreBackupServesAsANewInstance`: the source's state, members and asset bytes under a
  new instance, the old one 412, D99);
  `leftover_sweep_test.go` (`TestCloseCycleSweepsStrandedLeftovers`) and
  `leftover_sweep_linux_test.go` (`TestServeStartupSweepsStrandedLeftovers`) the leftover sweep.
- **The write path's parse (D110)** — `mod/amplify_test.go`: `TestAmplifiesFlagsTheRepros`
  (the measured shapes and the ways around a plain count), `TestAmplifiesPassesOrdinaryHTML`, the
  allocation bounds (`TestParseBodyFragmentRefusesAmplifyingContent`,
  `TestSessionBoundsAmplifyingContent`, and `TestReadabilityRefusesAnAmplifyingPage` with
  `TestPageAmplifiesReadsThePageAsDomParseDoes` beside it), `Defuse` (`TestDefuse*`) and the model
  against the parser (`TestScanTreeChargesEveryClone`, and the fuzz target
  `FuzzPipelineBoundsTheTree`); `TestProcessItemDefusesAmplifyingContent` the pre-pipeline defuse.
  The allocation bounds skip under `-race` (`mod/race_test.go`). `amplify_probe_test.go`'s
  `TestHTMLAmplifyProbe` measured the limits over a data dir copy and `.body`/`.html` files
  `DRR_HTML_PROBE` names, skipped without it; a measurement, never a gate.
- **The compiled pipeline (D125)** — `mod/main_test.go`: `TestCompile` (the error texts its
  callers wrap), `TestCompileRejectsBadParamsPerBuiltin` (its table must name every built-in),
  `TestCompileParsesOnceAndRunsNothing`, `TestRegisterRefusesATakenName` and
  `TestCompiledPipelineIsSafeForConcurrentUse` (the race build checks it); a step's panic:
  `TestSessionContainsADOMStepPanic` and `TestSessionContainsAStringStepPanic`
  (`mod/session_test.go`), `TestProcessItemContainsAStepPanic` and
  `TestFeedFetchContainsAStepPanicToItsItem`. A `mod` test registers its own steps with
  `registerStep`/`registerDOMStep`, which remove them on cleanup.
- **Helpers** — `testhelpers_test.go` (`testGlobals`, which also uninstalls the on-demand cycles'
  shutdown context and fails a test that leaves a fetch cycle holding the cycle slot, D104;
  `setupTestDB`, `captureCmdStdout`, `getOptional`),
  `seam_test.go` (the store-touching helpers: `openDB`/`reopenDB`'s snapshot, `editFeed`/`editIn`,
  `putArticles`, `holdStoreLock`); `session_test.go` holds the session-level
  store tests. The fetch cycle's: `holdWriterUntil` (takes the write connection so an action lands
  between a feed's fetch and its session), `commitTrap`/`commitTrapWhen`/`cycleEndCommitTrap`, `startCycle` and
  `startCycleWith` (a cycle on a goroutine that never outlives the test), `heldFeed` (a feed held
  at its server), `feedGates`, `requestOrder` and `tapLog`/`tapNotify`. No
  mocking frameworks: real SQLite, real files, real subprocesses.

## Conventions

- Imports: stdlib, external, internal, blank-line separated.
- JSON: nothing imports encoding/json (D96). Request bodies and feed documents decode with plain
  encoding/json/v2, strictly (D95); everything else goes through `drr/internal/jsonx`. A number,
  bool, pointer or raw-value field tags `omitzero`, never `omitempty`: v2's `omitempty` keeps `0`
  and `false`. `omitempty` stays on strings, slices and maps, where the two agree.
- Errors: wrap with `fmt.Errorf("context: %w", err)`; classify with `errors.Is`. The sentinels are
  few on purpose (`engine.ErrBusy`, `ErrSchemaVersion`, `ErrReplaced`, `ErrNotDrr`,
  `errNotFeed`, `errNotAsset`, `errCorruptAsset`, `errValidation`, `errRollback`); do not add one
  without need.
- Comments say why, cite the spec section or decision that binds the code, and never describe
  srr's static engine as drr's.
