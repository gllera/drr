# CLAUDE.md

## Project

**drr backend** — one Go binary, `drr`: the fetch pipeline, the store (one SQLite database, each
article's body a gzip member in its `bodies` row, plus the `assets/` tree), the read and admin APIs,
the embedded reader, the CLI and the MCP tools. The Go module is `drr`, rooted at `backend/`. The
design record is [`docs/DRR-DESIGN.md`](../docs/DRR-DESIGN.md), frozen in October 2026: §2 (shape,
SQLite and writer exclusion, the security baseline), §3 (storage engine), §4 (the API), §8 (the
gates). Later decisions are in the maintainer's private decision log, which is not in the repository
(the root `CLAUDE.md` says where the maintainer's checkout keeps it). Where the design and the code
disagree, the code, its tests and the CLAUDE.md files are the current truth; where the log and the
design disagree, the log is the later word.

This file keeps the commands, the file map, the invariants and the conventions. The deep-dives are
the package docs — `doc.go` (main), `engine/doc.go`, `mod/doc.go`, `ingest/main.go` — and each
symbol's own comment; the tests that pin a decision cite it (see Tests).

## Commands

The root `Makefile` is the entry point; prefer it over raw `go` commands.

- `make build-be` — `dist/drr` with the real reader embedded (`-tags webui`, so it builds the
  frontend first), then the tagged test that the embed is the bundle, not the stub.
- `make test-be`, `make vet-be` — `go test ./...` with the coverage ratchet (D119: a set-mode
  profile, then `scripts/check-coverage.sh` against `scripts/coverage-floors.tsv`), `go vet ./...`
  (untagged: the stub shell, no Node needed). `test-be` and `test-race-be` set `TMPDIR` to the
  fixed per-user tmpfs dir `/dev/shm/drr-test-<uid>` where `/dev/shm` exists (D116; `TEST_TMPDIR=`
  turns it off): a raw `go test` puts every test store on the disk `/tmp`, at production fsyncs.
- `make lint-be` — golangci-lint, gate-clean (`backend/.golangci.yml` says why each rule is on or
  off). `make format-be` / `make format-check-be` — gofmt.
- `make generate` / `make generate-check` — rewrite / freshness-check
  `frontend/src/js/format.gen.ts` from the wire declarations and
  `frontend/src/js/config-schema.gen.ts` from `config_schema.go` (`drr gen-ts`, hidden; an untagged
  `go run` with `DRR_CONFIG_INLINE='{}'`).
- `make verify-be` — vet, gofmt, lint, build, tests, generate-check, the script gates
  (`check-coverage-test`, `drr-update-test`, `drr-deploy-test`, `check-docs`) and `release-bins`.
- Outside `verify`: `make test-race-be` (`-race -shuffle=on`, without `internal/perfdb`, D112; a
  lane of `make gate`), `make fuzz-be` (`FUZZTIME` per target; the nightly `fuzz.yml` runs it at
  5m), `make bench-be` and `make perf` (the read API's performance gate, see Tests).
- `make release VERSION=…` — the gated cross-compile; `make release-bins` — the ungated one
  `release.yml` runs (linux/darwin, amd64/arm64; `CGO_ENABLED=0`). It ends with
  `scripts/third-party-notices.sh`, which writes `dist/drr-THIRD-PARTY-NOTICES.txt` (the licence
  texts of everything linked in) and fails on a linked module with no licence text: a module
  version that ships none keeps its text under `licenses/modules/<module path>/`.

Inside `backend/`: `go test ./engine`, `go test -run TestName .`, `go build -o /tmp/drr .` (an
untagged binary serves the stub page instead of the reader), `go doc ./engine` for a package's tour.

## Packages

| Package | What it owns |
|---|---|
| `.` (main) | The CLI (kong), `drr serve` and its routes, the MCP server, the fetch cycle, and the store session (`db.go`) the commands use over the engine. Tour: `doc.go` |
| `engine/` | The whole storage layer (D74): `drr.db` and every SQL statement, the write protocol, the read side, read state, expiry, asset accounting and the `assets/` tree, `store check`/`--repair`, FTS5's merge rounds, backup and vacuum. The schema is `backend/engine/testdata/schema.sql` (D100). Tour: `engine/doc.go` |
| `aitx/` | The AI transform engine (D140): parses a transform's YAML spec into a JSON schema and a checked template, compacts an article to text with link and image ids, calls the Claude API, holds the daily token cap and the counters, checks the answer and renders the card. No store access. Tour: `aitx/doc.go` |
| `mod/` | The content pipeline: the built-in modules, compiled once per fetch into stateless steps (D125), external steps, the subprocess environment and secret scopes, and the HTML parse guard (`amplify.go`, D110), the processing notes of the steps that fall back (`notes.go`, D172), and the `Holder` a step holds an item under (`hold.go`, D186). Tour: `mod/doc.go` |
| `ingest/` | Ingest strategies: the built-in `#feed` parser and discovery, and the external-command protocol |
| `doctor/` | `CoverageOf` (D176): a stored article against the story readability extracts from its page, for the flight recorder's coverage reports and a replay's. Pure: no store, no network. Tour: `doctor/doc.go` |
| `trace/` | `traces.db`, the flight recorder's own disposable store (D176): what a fetch took in from outside (HTTP exchanges through a recording or replaying transport, AI answers, shell and ingest stdout, `#selfhost` outcomes, items with their notes), retention and reads. Own schema, never in `drr.db`. Tour: `trace/doc.go` |
| `internal/jsonx/` | encoding/json/v2 set to behave as encoding/json did (D96): `Marshal`, `MarshalIndent` and `Encode` write v1's bytes, `Unmarshal` and `NewDecoder` read with v1's leniency; `jsonx_test.go` pins both against v1's captured output |
| `internal/secretfile/` | The one read of a key or token file (D91): a file others may read or write is refused and the value trimmed; each caller (`aitx.LoadKey`, `loadMCPToken`) checks the value's shape |
| `internal/perfdb/` | The 1M-article perf stores and the per-CPU calibration behind `make perf`; never imported by the binary; its cache drops entries unused for 14 days (D117) |
| `webui/` | The embedded shell: `embed_real.go` (`-tags webui`, `backend/webui/dist/` copied from `dist/drrf/`) or the committed stub |

The catalogs of the `mod/` modules and the `ingest/` strategies, and the asset uploader's detail,
are in [`backend/docs/ARCHITECTURE.md`](docs/ARCHITECTURE.md). Read the section before editing one.

## The main package, by file

- **CLI** — `main.go` (the `CLI` struct, `Globals`, config resolution, `exitCodeFor`'s exit codes:
  1 generic, 3 busy, 4 `errValidation`, 5 store I/O; the engine's `onFatal` exits 70 and kong 80),
  `flags.go` (the scoped fetch-cycle and network flag groups), one `cmd_*.go` per command group,
  `secrets.go` (drr.yaml's `secrets:` scopes, parsed at startup and handed to `mod`), `opml.go`
  (the OPML types `feed export` writes, and the parser behind `feed import` and the admin API's
  import) and `utils.go` (the config printer's reflection helpers and `jsonEncode`).
- **The sanitizer boundary on the config side** — `sanitize_boundary.go` (D115): a pipe that
  leaves `#sanitize` out is accepted and WARNed about at each write that stores it, and once per
  process when a fetch cycle loads it.
- **Store sessions** — `db.go` (a `DB` is the process store plus one transaction; `withDB`,
  `withDBCtx`, `errRollback`, `mergeFTSRounds`, `sweepStoreLeftovers`), and over it `art.go`,
  `watch.go`, `seen.go` (the dedup pool) and `recipes.go`.
- **The fetch cycle** — `fetch_loop.go` (`runFetch`, `fetchCycles`, the host gate),
  `fetch_select.go` (`filterDue`, one due test for the backoff and, under `gapActive`, a feed's
  `check_minutes` gap, D135), `fetch_commit.go` (`commitFeed`, `applyFetched`, `closeCycle`),
  `fetch_cache.go`, `fetch_rusage.go`, `feed.go`, `processing.go`, `assets.go`, `notify.go`,
  `progress.go`, `cmd_fetch.go`, `fetch_hold.go` (serve's hold budget, D186).
- **HTTP** — `cmd_serve.go` (the mux, `hostGuard`, the admin routes), `command_authority.go` (D114, D200, D202);
  the read API `serve_reader.go`, `serve_list.go`, `serve_article.go`, `serve_marks.go`;
  `serve_assets.go`; `serve_shell.go` and `shell_mime.go`; `/mcp` in `serve_mcp.go` and
  `serve_mcp_token.go` (D91); the admin API `serve_feeds.go`, `serve_recipes.go`, `serve_tools.go`,
  `serve_overview.go`, `serve_fetch.go`, `serve_categories.go` (the tree's admin routes), `serve_config.go` (the configuration editor's `GET /api/config`, `POST /api/config/plan` and `/apply`, D204; each document at most 1 MiB, `maxEditDoc`, D223). `api_dto.go` is the read API's wire contract, which
  `cmd_gents.go` emits into `format.gen.ts` with the constants the reader shares (D115).
- **MCP** — `mcp.go` (the registry and the stdout rule), `mcp_tools.go`, `mcp_marks.go`,
  `mcp_article.go` with `htmltext.go`, `mcp_health.go`, `mcp_config.go`, `mcp_checkpoint.go`,
  `mcp_categories.go`, `mcp_traces.go` (D176: `drr_list_traces`, `drr_get_trace`, `drr_replay`, `drr_keep_traces`, sharing their reads with `cmd_trace.go`), `cmd_mcp.go`: 31 tools over stdio and `/mcp`, each wrapping the function the
  CLI and the reader's dialogs call.
- **AI transforms** (D140) — `ai.go` (`aiFlags`, the process's engine `procAI`, `installAI`,
  `loadTransforms`, `feedRewriter`, the one `mod.Rewriter` a fetch or preview runs), `transforms.go`
  (the checked writes and `validateTransformRefs`), `cmd_transform.go` (`drr transform
  ls|show|set|rm`), `mod/ai.go` (the `#ai` step); the fetch cycle's half is `skipAIFeeds` and the
  snapshot's `engine`/`transforms` in `fetch_loop.go`, the preview's is `previewPageOf`, and the
  engine's `engine/transforms.go` is the `ai_transforms` table (schema 9). The cross-feed dedup
  (D184; schema 13): `aitx/dedup.go` (the `dedup:` paths and the card's key),
  `RawItem.DedupKey` set by `mod/ai.go`, `fetch_dedup.go` (`recordDedup` in `commitFeed`'s
  session, `logCopies`), `PruneDedupKeys` in `closeCycle`, and `engine/dedup.go` (`dedup_keys`,
  `addDedupKeys`).
- **Article summaries** (D156) — `summarize.go` (`summaryRun`, run by the feed worker's
  `work` after `runFeedFetch`: the calls, the per-feed deadline and breaker, the process's
  breaker `summaryTrip`, the warn-once reasons, the `"s"` sanitized by `mod.Sanitize`), the
  `summary-*` flags, `procSummary` and `procSummaryTrip` in `ai.go`, `aitx` `use: summary` (`UseSummary`, `summaryPreamble`, the `code` field type, `Compact`'s
  summary mode), `feeds.sm` (`addSummarize`, schema 11), `summary_queue` and `ai_batches` (`addSummaryQueue`, schema 12, `summaries.go`; D158) and `ArticleData.Summary` (`"s"`) in `engine/`.
  Batch mode (D158): `summary_batch.go` (serve's batcher: send, track, receive, requeue),
  `summary_usage.go` (the persisted day's tokens, `syncSummaryUsage`), `engine/summaries.go` (the
  queue and ledger statements) and `aitx/batch.go` (the Message Batches calls, `ErrBatchGone`).
- **The daily digest** (D159) — `digest_source.go` (the `digest:` URL and its
  parameters, the due instant and the window rules, the `#digest`/`use: digest` validation),
  `digest_preview.go` (`previewDigest`: the live call of `drr preview` and `drr_preview_feed`, which
  writes nothing, and `drr preview --day`'s replay of a past edition, `withDigestDay`; its span is
  `digest_source.go`'s `replaySpan`), `aitx/window.go` (`Header.Compose`: the numbered window the model reads, under its header) and `aitx/digest.go`
  (`ApplyDigest`'s strict answer check, the `ref` field resolved to `{title, feed, link, href}`, the
  batch request and the live call), `digestFlags`, `procDigest` and `procDigestServe` in `ai.go`
  (`digest-*`), `summary_usage.go`'s `AddDayTokens("digest", …)`, `digest_fetch.go` (`fetchDigest`:
  the first fetch's seed, the batch lifecycle, the ledger's orphan sweep, the edition item,
  `markEdition`, which gives it its window's ids before `commitFeed` prepares it (D167),
  `commitDigest` inside `commitFeed`'s session, and `skipDigestFeeds`, which `fetch_loop.go`'s
  snapshot calls) and `engine/digest.go` (the attempts row and the seed's `LastIDFetchedBy`). The
  reader half is the `./#<id>` route link in `frontend/src/js/sanitize.ts`.
- **`#strip`** (D174) — `mod/strip.go` (linear time, its prune and edge `<hr>` trim
  included; it keeps its most-worded removals on `RawItem.Stripped`, `keepRemoved`, which a replay
  lists as `stripped`). Operator's guide: `docs/SELF-HOSTING.md` section 13.
- **The flight recorder** (D176) — `trace_capture.go` (the per-fetch capture: the recording
  transport and the `mod.Recorder` on the fetch's context, the item outcomes and hashes, handed over
  only after the feed's commit), `trace_writer.go` (the serve-owned writer goroutine: a queue that
  drops and counts when full, the keep/note/sample retention, reference pages, coverage at write,
  the hourly tick and daily prune), `trace_replay.go` (`replayFetch`: a recording through the
  recorded pipe or a candidate, answered by a `mod.Tape`), `linediff.go` (the bounded step diffs),
  `mcp_traces.go` and `cmd_trace.go` (`drr trace ls|show|replay|keep|export|stats`). The writer sets a damaged file aside at runtime and starts a fresh one
  (`trace.Corrupt`, `QuickCheck`), keeps the newest `traces.db.broken-*` set only, drops and
  counts a capture or a reference page that panics (backstops no test reaches), holds at most
  256 MiB of queued bodies (`maxQueuedBytes`) and WARNs a store that fails otherwise at most
  hourly (`warn`). A reference page is kept and scored when `mod.IsPage`, `#readability`'s own
  decision, takes it for a page. Coverage is scored by one guarded `scoreCoverage`
  that the writer and replay share: a panic there leaves the item without a coverage
  (`testHookCoverage` is its test seam). The seams live in `mod/tape.go` (`WithHTTPClient`, `Recorder`, `Tape`) and
  `mod/notes.go` (`WithLogLevel`). Operator's guide: `docs/SELF-HOSTING.md` section 13.
- **Categories** (D136) — `category.go` (the tree and the sorting state in the store
  session), `cmd_category.go` (`drr category ls|add|set|rm|sort|sources|profile`), `categorize.go` (the Claude API
  classifier: `categorizeFlags`, the cached system prompt, the schema-held answer, the key file,
  `errCategorizeConfig` and `errCategorizeTransient`) and `sorter.go` (the rounds `drr serve` runs
  after startup and every fetch cycle, `kickSorter`, probe-first isolation, the `--again` scope);
  `category_scope.go` (D137: the scope index and a scope's subtree); the engine's half is
  `engine/categories.go` (the tree and its sources) and `engine/sorting.go` (`ApplySorts`,
  `RecordMisses`, the hits and counters, `SortSources`, `ClaimedFeeds`, the release batches).
- **Relevance tiers** (D189; schema 14, `addRelevance`: `articles.tier`, `categories.tier`,
  the `ut0..ut4` unread-per-tier counters; schema 15, `addTierIndexes`: the hits' `tier` and the
  tiered twins, D203) — `engine/tier.go` (`NoTier`, `TierSkip..TierMust`,
  `TierBuckets`, `TierBucket`, `Buckets.AtOrAbove`, `TierName`, `ParseTierName`, `EffectiveTier`,
  `Tx.Profile` and `Tx.SetProfile`), `engine/tier_breakdown.go` (`TierBreakdown`, the 7-day shares
  `/api/overview` carries as `relevance`); the sorter asks for a tier only with a profile
  (`categorize.go`, `answerTier`). Surfaces: `PUT /api/relevance-profile` and `tier` on
  `PUT/POST /api/categories` (`serve_categories.go`), `drr category profile` and `add|set --tier`
  (`cmd_category.go`), `drr_set_relevance_profile`, `drr_set_category` `tier` and
  `drr_list_articles` `min_tier` (`mcp_categories.go`, `mcp_tools.go`), the config export's
  `relevance_profile` and branch `tier`, and the digest window's `[must]` labels
  (`digest_source.go`).
- **The config editor** (D204) — `cmd_config_export.go` (`configDoc`, the document;
  `drr store export`, `-f yaml` too, and `store import`, which reads JSON or YAML and never
  deletes), `config_yaml.go` (the YAML codec: `docToYAML`, which writes a long description or
  profile as a folded `>-` block within 100 columns and reads it back to prove the value unchanged
  (D210) and writes characters above U+FFFF as themselves, through private-use placeholders
  proved by a read-back (D213), `docFromYAML`, which refuses aliases,
  anchors, merge keys, non-string keys and nesting past 64 levels before anything expands, and
  `yamlLineOf`), `config_merge.go` (`mergeDocs`, the three-way merge by item and field, which also
  returns what it took from the store alone, and `diffDocs`), `config_validate.go`
  (`validateEndState`: every error of the end state as `configErrors`), `config_grants.go`
  (D224: the runs a document's store makes and what the store holds of them,
  `setGrants`, which names on each change the grants the store does not hold, and
  `grantConflicts`, a local plan's conflict on a field only the store changed that a new run
  rides), `config_plan.go` (`planConfigEdit`, each removal's cost, the side effects and the
  fingerprint, `renderPlan` and the list's words it writes (`listChange`, `conflictText`, which the
  plan route sends with each change and conflict for the dialog to show), `mergedYAML`,
  `decodeEditDoc`, `lineOfError`), `config_apply.go`
  (`applyConfigPlan`: the check, the batched feed and branch deletions, one write session,
  `errPlanMoved`) and `cmd_store_edit.go` (`drr store edit`: the editor loop, the error block, the
  prompt, a kept file and its `.base`, `--resume`; `stdinIsTerminal` and `editAnswers` are its
  test seams, as the stdlib has no pty). `config_schema.go` (D214) is the document's
  schema the editor's assists read, which `drr gen-ts` writes into
  `frontend/src/js/config-schema.gen.ts`: the members and their kinds by reflection over
  `configDoc` (a transform's spec's keys from `aitx.SpecKeys`), each member's one-line doc, its Default, Limits and Example lines and its
  hints (`values`, `ref`/`source`, `prose`, `step`, `label`) from `fieldDocs`, each built-in
  step's doc, Params and Example from `stepDocs`, and `schemaAt`, through which `yamlProsePath` reads `prose`. Adding
  a member to the document: add the Go field; run the tests, which fail naming its path; write its
  doc (and any hint) in `fieldDocs`; run `make generate`. A member whose JSON its Go type does not
  show (a `time.Time`, a `[]byte`) fails until its entry gives its kind. A new built-in step
  (`mod.Builtins()`, `ingest.Builtins()`) needs its `stepDocs` line the same way, and a `stepArgs`
  entry when a parameter of it names an entry of the document (`#ai`'s `name=`, a transform: the
  editor offers the step with each such name).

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
- **`#strip` keeps the article whole** (D174, D181): when a removal of words exceeds the guard (the cap's 25 % is `max=<N>`; the 20-word floor does not apply while media remains) it adds
  the `strip-held` note and changes nothing, and a pipe holds one `#strip` (refused when a feed or
  recipe is written, with "a pipe holds at most one #strip"). `#readability` reads only a web page
  (D172): a non-page answer or a challenge page keeps the feed's text with an excerpt note, and two
  `#readability` in a pipe are accepted. The recorder is read by `drr trace` and the MCP trace tools
  only; an unreadable, empty or stopped recorder answers without it, never as a finding.
- **Only serve records, after the feed's commit, never waiting** (D176): the CLI, MCP, the
  on-demand fetch, previews and `#digest` feeds carry no recorder; a capture is handed
  to the writer only once the feed's session committed, `submit` never blocks (a full queue drops
  and counts), and a recorder that fails to open leaves serve running without it. `traces.db` is
  disposable and never read by anything that must work without it.
- **Replay makes no request and runs no command** (D176): under a `mod.Tape` every network
  client refuses (an unrecorded input ends that item as `not recorded: …`), no shell or ingest
  command runs, and nothing is written; only `--ai live` may reach the API. `Same` is claimed only
  for the recorded pipe on the same binary, with no live AI answer and no `#readability` under
  other request settings. A candidate resolves against the feed's current config as
  `drr_update_feed` would apply it, and an ingest the recording did not run is `not recorded:
  ingest …`.
- **Every write transaction checks its preconditions** right after `BEGIN IMMEDIATE`: the schema
  version is the compiled one and `drr.db`'s `(dev, ino)` is the one opened; otherwise it rolls
  back and the process exits. Nothing opens `drr.db`, `-wal` or `-shm` except through SQLite.
- **Only serve startup and `store migrate` create a store** (D101): every other open refuses a
  missing or empty `drr.db` (exit 5, naming `store migrate`).
- **The body row is written and deleted with the article row; one COMMIT is the crash argument**
  (D74, D77): an article's row (with its `isize`), its `bodies` row (the gzip member), FTS entry,
  watch hits, `article_assets` rows, asset references and counter deltas are written in one
  transaction, so there is no file to order against it and no recovery step. `article_assets`
  carries the keys a delete releases: expiry and feed deletion release them by SQL, in set
  statements over the deleted ids (D76), and never decode a body under the write lock. Feed
  deletion runs in budgeted write sessions (`Tx.DeleteFeedBatch`; `removeFeed` runs its own
  sessions, callers hold none), counters exact after each, so an interrupted deletion is finished
  by the next delete (D77).
- **FTS5's automerge stays off** (D78): the baseline writes `automerge=0` and `crisismerge=32`
  into every fresh store, and a Migrate-mode `Open` (serve startup, `store migrate`) puts them back
  (`ensureFTSConfig`, D100); a write never does, and an Existing-mode `Open`, which every
  read-only command uses, writes nothing. Merging is `MergeFTS`'s budgeted rounds, never
  `optimize`, which rewrites the whole index in one transaction. Changing `ftsMergePages` or
  `ftsCrisismerge` changes the perf stores: bump `perfdb.GeneratorVersion`. `store check` opens a
  cursor on `articles_fts` before `integrity_check`, so FTS5 drops a structure cached before
  another connection's merge.
- **Counters move by relative SQL only**, and a read-dependent quantity is computed in the
  statement that changes rows (`DELETE … RETURNING`). No column is written from a value read
  before its own `BEGIN IMMEDIATE`; `SaveFeed` writes exactly the columns an edit changed (spec
  §3.4 rule (c)).
- **Ids are permanent and start at 0** (D5, D42): allocated inside the write transaction, never
  reused; id 0 is a valid feed and article everywhere, so never test an id for truthiness.
  `fetched_at` is non-decreasing in id (D1).
- **Two change counters**: `gen` for articles, feeds' reader-facing fields and watch rules; `rgen`
  for read state, bumped by every read-state transaction, including one that changes nothing
  (D52). Checkpoints bump neither (D94).
- **Assets**: a key is written by temp file + fsync + rename and never changed in place, except
  by `drr asset heal`; a file is unlinked only by the sweep, after the durable commit that left
  `n = 0`. A fetch cycle sweeps only after its cycle-end session, never after a feed's session: a
  slower feed's uploader may have found a zero-reference file on disk and skipped its upload (spec
  §3.3, D75). A `<key>.tmp.<pid>.<n>` leftover is removed only once older than 24 h: a young one
  may be another process's write in flight (D78). `/assets/` serves the type its key's extension
  names and nothing else (spec §3.6).
- **One fetch cycle at a time per process** (D104): every cycle runner but `runFetch`
  (`fetchLoop`, `onDemandCycle`) holds `fetchCycles`' slot for the whole cycle and gives it
  back on every path; no cycle starts once the installed shutdown context is done.
- **A consumed ingest-cache file goes only at its cycle's end** (D90): never at a feed's commit,
  and never one a discarded or failed record of the cycle kept; every other cache file is the age
  sweep's.
- **The fetch pipeline's guards stay exact** (spec §2.4): a record is discarded, never partially
  applied. A feed's failed session writes nothing of that feed and costs no other (D11, D75). A
  fetch the cycle's cancellation cut records nothing (D102). The one exception is a `#digest`
  feed's ledger (D159): a batch the API accepted is paid for, so it is recorded under
  `WithoutCancel` (or cancelled, its estimate and an attempt counted), and the ledger, attempts and
  seed writes run in short sessions of their own, before the feed's, so they stand when its record
  is discarded or cut.
- **A back-dated post is stored only when no copy stored under its GUID can exist**
  (D185): with the seen pool on, an unseen item dated below Watermark is a candidate
  when its pub is within the horizon, on a UTC day after the feed's oldest seen row
  (`seenPool.oldestDay`) and before the pub of an item of the same response that a row remembers
  (`newestSeen`), and it never moves Watermark; with the pool off none is. The proof rests on the
  rows: every eviction of a live feed's unflagged rows (the age pass, the pool-disabled purge, the
  flood cap) deletes with `RETURNING day` and raises the feed's window rows to the newest day it
  deleted (`engine.Tx.evictUnflagged`), so no row of a live feed goes whose day is later than a
  row it keeps (for evictions since that was deployed). The rows say nothing of a post served
  under a new GUID. When every GUID changes and `dedup_title` is off, the response holds no
  remembered item, so the remembered-newer bound admits nothing below Watermark (with it on, a
  post whose title it remembers is seen, and may admit an older one whose title changed too or
  that has none). One post whose GUID alone changed (a link-derived GUID after a slug edit),
  served beside a remembered newer post, is stored again unless `dedup_title` remembers its
  title. The bound also leaves a back-dated post beside no remembered newer one lost, as before.
  A new `DELETE` of `seen` rows of a live feed goes through `evictUnflagged`.
- **A held item leaves the record whole** (D186): only `drr serve`'s scheduled loop
  carries a hold budget (`FetchCmd.holds`, `procHolds`: 3 holds per feed and GUID, all within
  6 h of the first, after which every ask is refused; process memory only), so the CLI, MCP, the
  on-demand fetch, previews and `#digest`
  feeds hold nothing. Under it a fetching `#readability` whose page failed for a reason that may
  pass (`readabilityFailure`) marks the item `Held` and its pipe stops; `fetchURL` then stores
  nothing of it, takes its GUID out of the window and its stamps out of the pool, and sets the
  Watermark to the newest of the prior Watermark and the other candidates (one second past it on
  a pool-off feed), capped at the held item's pub. It also keeps the prior validators: it
  neither saves this response's (a 304 would hide the item) nor clears them (an external ingest
  keeps its cursor), except that a partial response, from any ingest, or one auto-discovery
  fetched from another URL clears them. So the next fetch takes the item in again, if it is
  still in the feed. Only a dateless item or one dated at or above the prior Watermark is offered
  a hold (a back-dated one stores its fallback). On a pool-off feed a dated item must be strictly
  above the prior Watermark and every other candidate, so after each hold cycle every post stored
  before or beside the held one is strictly below the Watermark there. A replay holds exactly
  what its recording held (`held`).
- **A feed's alerts follow its commits** (D12, D104): only a session that committed owes its
  alert, delivered after the worker has given back its slots, and `runFetch` returns once its
  alerts are out, so with one cycle at a time a feed's next cycle cannot overtake them. Alerts of
  different feeds are unordered. Nothing that holds a fetch slot waits on a hook.
- **The security baseline** (spec §2.6): every route requires a loopback `Host`; `/api/*` accepts
  only `fetch()`-shaped requests (the one exception is a `document` navigation to
  `GET /api/export`); no GET has a side effect; JSON bodies must be `application/json` and exactly
  one value. The Origin rule takes a loopback Origin on any port, so `hostGuard` also refuses a
  write whose `Sec-Fetch-Site` is `same-site` or `cross-site` (D227), and
  `POST /api/import`, the one write with a body that is not JSON, takes only `application/xml` or
  `text/xml` (415; 413 over the cap). `decodeJSON` reads them with `encoding/json/v2` (D95): a member named twice or invalid
  UTF-8 is a 400, and names match their fields exactly; an unknown member is ignored unless the
  route passes `json.RejectUnknownMembers(true)`, as `putCategory` does (D139);
  `drr feed apply` and `feed edit` decode their documents the same way. Every other read and write
  goes through `drr/internal/jsonx` (D96), which keeps encoding/json's bytes (the API vectors pin
  them). Over HTTP, `/api/*` and `/mcp`, a write or a probe may name a shell command only when the
  store already holds it verbatim on a feed or recipe (`command_authority.go`'s `refuseNewCommands`,
  D114), and a command runs only with the secret scopes the store already pairs it with (D200), on a host a stored feed already fetches with that command and scope (`hostOf`: the scheme and host, or the whole URL when it has no host or holds a space or control character; a recipe's own run adds no host, so the first feed on a host goes through the CLI, D202); a context without the remote mark is local (the CLI, stdio `drr mcp`) and may add one. The
  srr fix's attack corpus in `cmd_serve_test.go` stays byte-identical (3b-d); new reader-route cases
  go in `serve_contract_test.go`.
- **AI transforms** (D140; schema 9): `#ai` never returns a run-time error and never drops
  an item: every failure (`Result.Reason`: `too-large`, `daily-cap`, `config`, `api`, `timeout`, `refusal`, `max-tokens`, `bad-answer`, `unknown-id`, `verbatim`, `template`, `empty`, `no-transform`) leaves `RawItem.Content` and `Title` as they
  were and WARNs once; the only error is `ctx.Err()`, which cuts the feed (D102), so a shutdown
  mid-call stores nothing of it. The API call runs in the feed worker's pipeline, never inside a
  write transaction. **A process with no `ai-key-file`, or whose engine a configuration error
  stopped, skips every feed whose effective pipe
  (its own or its recipe's) has `#ai`** (`skipAIFeeds`), before anything else of it is read, so no
  fetch state moves; `drr preview` keeps the articles and says so. A transform still named by a
  feed's or recipe's pipe is never removed, and a pipe naming an unknown one is refused at write.
  **The AI settings are configuration only** (`drr.yaml` top level, `DRR_AI_*`, `--ai-*`; Kong
  fields are `Ai…`, since `toKebab` would print `AI…` as `aikey-file`): never in the store and
  never settable over `/api/*` or `/mcp`. `GET /api/overview` reports each engine's model
  (`ai.model`, `ai.summary.model`, `ai.digest.model`) and daily cap, and `drr_overview` blanks
  the models over MCP (`blankModels`), as it does `sorting.model`; no surface reads the key.
  The key comes from the key file only (`option.WithoutEnvironmentDefaults()`).
  The cap and the counters are in memory per process and exact under concurrency. A live call
  (`Rewrite`, a preview's `Digest`) holds its estimate against the cap from its admission until
  its usage, or on a failure what the rules count, replaces it, in one step (D234).
- **Article summaries** (D156; schema 12 since D158, which adds the queue `summary_queue` and the ledger `ai_batches`; `feeds.sm` is schema 11): a feed with `Summarize` has its new items
  summarized after the pipe and the seen-pool dedup, before `prepareFeed`, so the calls are outside
  the write session and the summary rides in the member as `"s"` (the `articles` row gets no
  column; search never sees it). **Best effort, the opposite of `#ai`:** every failure (no key,
  no `summary` transform, `api`, `timeout`, `refusal`, `max-tokens`, `bad-answer`, the model's
  `keep`, too short or too large, `daily-cap`, the feed's budget, the breaker, a panic) stores the
  article without `"s"`, counts it and logs once; nothing is retried or backfilled, and no process
  skips the feed (`skipAIFeeds` is `#ai`'s). A summary a fetch made is kept in process
  (`procSummaryCache`: feed id, GUID hash, and the sha256 of the item's title and content and of
  the transform's spec, 2 h, 2,000 entries) and reused with no call when a
  guard discarded its record and the next cycle fetches the article again (D157). The
  feed's gate and worker slots are released (`sync.OnceFunc`s) before the calls, and its write
  session after them holds no fetch slot
  (D157); the calls are bounded by `summary-calls` per feed and `summary-max-calls` per
  process (`procSummaryCalls`), one `summary-timeout` from the first call and three consecutive
  `api`/`timeout` failures. In a summary-use transform a failing value is
  dropped, not the answer (an optional field becomes null, a list item with a failing required
  field or a blank required text goes; an empty `lead` is no summary); only a summary declares a
  `code` field, whose value must occur whitespace-exact apart from surrounding line breaks and
  no-break spaces, and only `<pre>` keeps its layout in the compact text (its links as their
  text, no image). The `summary-*` settings are configuration only like `ai-*` (own cap, same
  key); opus-5-5, sonnet-5-5, fable-5 and mythos-5 (by prefix, so their -5-1 and dated ids too)
  with thinking `off` start their engine stopped, never fail startup (D157). The
  rendered card goes through `mod.Sanitize` (the `data-drr` hooks `summary`, `lead`, `points`,
  `figures`, `steps`, `step`, `code`, `links` also on `ul`, `ol`, `li`, `table`, `tr`, `th`, `td`,
  `pre`, `code`, `div`). A preview summarizes only on `--summarize` / MCP `summarize: true`, never
  from a stored feed's setting or `POST /api/preview`. `/api/overview` gains `ai.summary`.
  **"Nothing is retried or backfilled" is the live mode's rule.** **Batch mode** (`summary-batch`,
  D158) queues instead: the queue row (`summary_queue`) is written in the article's own
  COMMIT, from the feed's session, and any process queues; only `drr serve`'s batcher
  (`summary_batch.go`, `procSummaryBatcher`) sends (one batch of the unsent rows, recorded in
  `ai_batches` with the spec and its token reservation, only those rows it read marked) and receives.
  A row is sent at most `summaryMaxSends` (2) times, whatever sent it back; unsent rows older than
  `summaryQueueMaxAge` are pruned, and an open batch not received that long after its send is
  cancelled and closed, its rows dropped. Every batch's spend reaches the day's count: its answers' usage, applied or
  not (`Engine.CountUsage`; `Answer` counts before it compacts), else its reservation
  (`CountEstimate`). A send that fails, or that the ledger cannot record (then cancelled), counts
  its estimate and one send on each of its rows (`Tx.CountFailedSend`); a send a shutdown cut
  counts nothing. A late summary is written by `SetSummary` in a short session of
  its own, never inside a feed's session, with the member built outside the transaction; it moves
  the article's `isize` and its feed's `cb` by relative SQL and touches no `gen` or counter. While a
  row is queued or in a batch, `GET /api/article/{id}` is `private, no-cache`, not `immutable`. The
  day's tokens persist in the store (`summary_usage.go`, `AddDayTokens(prefix, …)`, which the
  digest engine shares as `digest_day`/`digest_tokens`, D159): the cap counts the stored day
  plus the engine's `Reserved` for open batches, and a restart or a new UTC day keeps the
  reservations. `ai.summary.batch` in the overview is `SummaryQueueStats` plus the batcher's `status()`;
  it is also there with no key, as `{"enabled":false,"batch":{…}}`.
- **The daily digest** (D159; no schema change): a feed whose effective ingest is `#digest`
  and whose URL is `digest:[<tag or feed id>[,…]]?lang=…[&at=HH:MM][&transform=…]` (defaults
  `07:00` and `digest`; the registry matches an ingest name exactly, so the parameters ride in
  the URL, which is unique per feed and keeps its seen rows when changed, D92) writes one edition
  a day. `at` is UTC, with no zone parameter (D160). The edition day D is the UTC date of
  the latest `at` at or before now; D is published
  once the checkpoint `digest-<feed id>` has an `at` at or after D's due instant (its `id` is the
  window's upper bound, the store's `LastID` at the send). **A feed with no checkpoint sends
  nothing**: its first fetch in serve seeds it in a short write session of its own (`seedDigest`:
  `id` the newest article fetched by D's due instant, `LastIDFetchedBy`, else -1; `at` that
  instant), so a new or converted feed's first edition is the next due instant after its first
  fetch, and a preview shows one at once. Set by hand (`drr_set_checkpoint`), it is the cutover.
  The window is the articles of feeds tagged with one of the URL's tags or listed in it by id
  (D161; D162: an all-digit item is a feed id, no tag being all digits; an empty list is
  every feed; an id that names no feed is skipped) with id
  in `(C, L]` (`L` the store's `LastID` read first) and `fetched_at` within 72 h, without feeds
  tagged `digest` or ingested by `#digest`; a preview's is the last 24 h, whatever the checkpoint,
  and `drr preview --day D`'s (D165; the CLI only, never MCP or `/api`) is D's edition
  replayed: due at D's `at`, ids in `(LastIDFetchedBy(due − 24 h), LastIDFetchedBy(due)]`, dated D,
  refused as `errValidation` for another ingest, a bad date or a due instant to come; oldest first,
  numbered from 1, more than 5,000 is an error. Per-article text is the summary cut to 400 runes,
  else the content to 600, on a word boundary with `…`. The window's header (`aitx.Header`,
  D164) names its period (a send's from the checkpoint's `at`, floored at 72 h, to the
  send; a preview's the last 24 h; never starting after the oldest listed article's
  `fetched_at`, which a checkpoint set by hand can leave before its `at`) and the feed's previous
  edition: its newest article fetched within 72 h (a preview's: the stored feed with that URL,
  none for a URL alone; a replay's: at or before its due instant), rendered bare
  (`htmlTextBare`: htmlText's lines, a link as its text only, no image) and cut to 12,000
  runes on a word (D166: a whole edition), read in the window's session, counted in
  `digest-max-input`; `digestPreamble` carries the rule for both, so every digest transform gets
  it. **Only the `drr serve` process
  (`procDigestServe`) sends or receives digest batches**; any other process leaves `#digest` feeds
  out of its fetch cycles (`skipDigestFeeds`; MCP `drr_fetch` names them in `skipped_digest`), so
  none of their state moves, and previews call live in any: a call cut once it is on its way
  (`aitx.OnItsWay`), by its caller or by `digest-timeout`, still counts the request's estimate
  (`Engine.Digest`). The batch is one request recorded in `ai_batches` with its
  reservation (the day count is `digest_day`/`digest_tokens`), resumed from the ledger after a
  restart; it is polled before its age is judged, so one that ended while serve was away is still
  received, as its own day's edition. Every digest fetch also sweeps the ledger's orphans (batches
  of a feed gone or no longer `#digest`, or a spec that does not decode): closed once ended with
  the usage counted, or cancelled 25 h after the send with the reservation counted, never an
  attempt. At most 2 paid attempts per feed per edition day (the settings row
  `digest_attempts:<feed id>`, JSON `{"day","n"}`): a failed send (its estimate counted, as is a
  send a shutdown cut once on its way), a batch that errors, expires, is
  cancelled or gone, an answer that fails its checks, a send the ledger cannot record (its estimate
  counted), or a batch not ended 25 h after its send; a batch closed unread because its transform
  changed or was removed is not one. Summarize is refused on a `#digest` feed. Spent attempts make every cycle until the next
  due instant an error that spends nothing, so the fail streak reaches `notify-after`. The edition
  item: GUID `ingest.Hash("drr-digest:<feed id>:<D>:<batch id>")`, published at D's due instant,
  no link, the transform's title else `Digest — <D>`. **The edition records its window**
  (D167): its member's `dw` (`ArticleData.DigestWindow`) is every id of the spec's `Arts`,
  cited or not, in the window's order, which the reader marks read in one action. The ids ride
  `digestDone`, never the item through the pipe: `commitFeed` gives them to the item whose GUID is
  the edition's (no step may change a GUID) before it prepares the members, so no external step
  can drop or forge them, and no other article has one; an edition stored before has none. A `ref` (`ref`/`ref?`, digest transforms
  only) is the number of a window article: 0, above N, negative or a string rejects the whole answer
  (`unknown-id`) and counts an attempt; the story renders from the metadata recorded at send, so
  an article that expired meanwhile still renders, its `href` the usual `./#<id>`. The `digest-*`
  settings are configuration only (`digest-model`, `-effort`, `-thinking` default `adaptive` since
  opus-5-5 rejects `off`, `-timeout` previews only, `-daily-tokens`, `-max-input`, hidden
  `-base-url`), never settable over `/api/*` or `/mcp` (the model is the overview's
  `ai.digest.model`, blanked over MCP); the key is `ai-key-file`'s. No network call runs
  inside a write transaction.
- **A deal another feed stored is stored read** (D184; schema 13, `dedup_keys`): a
  rewrite transform's optional `dedup:` names answer fields (top-level, or through one list, whose
  answer must hold exactly one item); the card's key (`RawItem.DedupKey`, hidden from the wire, so
  no external step forges it) is the first 8 bytes of the SHA-256 of the transform's name and the
  values, a price as its cents (the currency ignored), other text folded; a null value, a kept
  article or another item count gives none. A keyed article's row is written in its own COMMIT and deleted
  with it (`dropArticles`); in the same session an article whose hash a row of **another** feed
  holds with `fetched_at` within `engine.DedupWindow` (7 days), and no row of **its own** feed
  holds within it, is stored read through `MarkRead` (relative counters, `rgen`), so the first copy
  stays unread and a feed's own repost within the window is never marked, even when another feed
  has the deal. Every copy is stored, one INFO line per mark; the cycle end prunes rows past the
  window, `ExpireBudget` at a time. Nothing changes for a transform without `dedup:`.
- **Tiers are never tested for truthiness** (D189): tier 0 is `skip` and a NULL
  (`*int` nil) is unscored, a different thing; compare against `NoTier` or nil, and keep
  `ParseTierName("none")` (`NoTier`) distinct from a tier. The fixed tier of a branch overrides the
  model's; an unscored article is never inside a threshold. `tgen`, the tier generation, moves
  with every write that changes an article's tier, at any id (`writeVerdicts`; never at an
  article's store, the digest edition's tier included), and always with `gen`: a lane shown under
  a threshold changes below its top, and the reader reopens it when `tgen` moves.
  **A threshold walks the scored members alone** (D203; schema 15): every lane index
  has a tiered twin (`tierTwinsDDL`: its keys then `tier`, partial on `tier IS NOT NULL`), which
  the T statements of `pages.go`, the tiered mark lane and the search's tier probe name, so an
  unscored member is never read. A `watch_hits` or `category_hits` row's `tier` mirrors its
  article's as its `read` does: written at the hit's insert and by every tier write
  (`writeTier`, read hits too), reported by `store check` and re-mirrored by `--repair` (moving
  `tgen`). A new writer of a hit or of `articles.tier` writes both.
- **Categories** (D136; schema 10): a sorted article holds a `category_hits` row per
  answered branch **and per live ancestor of one**, rolled up at write, so a lane is one range
  scan and counts need no tree walk; an empty answer is one hit on the sentinel `NoCategory` = -1,
  a real row of `categories` that is the root and "No category", and an unsortable article holds
  none. The tree's version is the setting `ctv`: every change of a name, description, `closed` flag or
  the set of branches moves it, and `ApplySorts`/`RecordMisses` compare the version the answer was made under
  with `ctv` inside their own transaction and write nothing when it moved. They also skip an
  article whose feed no source claims any more, read once per feed in their transaction (not when
  the store holds no source), since a retag moves no `ctv`. **A sorting round never
  runs inside a transaction and never holds a fetch slot**: it reads, calls the API with no session
  open, then writes one short session (code placements: sessions of at most `sortBatch` verdicts, never inside a call's). `cgen` moves only when a write adds or removes a hit of an
  article at or below the highest `category_hits` article id at its start (a re-sort, a tree
  edit's re-sort; a normal round's articles are all above it); expiry and feed
  deletion release hits and move `gen`, not `cgen`. Every write that changes hits or counters
  bumps `gen`. Categories' API settings (key, model, effort) are configuration only: neither
  `/api/*` nor MCP can set them; `GET /api/overview` reports `sorting.model`, which `drr_overview`
  blanks over MCP, and no surface reads the key or the effort.
  **Sources** (D137, D138; `category_sources`, one row per claimed tag or feed, claimed by at
  most one holder: a branch, or the tree itself as the sentinel row -1, up to 256 sources against a
  branch's 32): an article's scope is the holder of its feed's claim, else the holder of its feed's
  tag claim, else none. **Categorizing is opt-in: an article with no scope is never a candidate**
  (candidates are selected over `ClaimedFeeds`, so a window of unclaimed articles starves no claimed
  one): it is never sent, holds no hit and no sorts row, and is in no counter. A tree-scoped article
  sees the whole tree (D136's call, an empty answer is No category); a branch-scoped one is placed
  only within the scope's subtree (a leaf scope by code with no call, an empty answer in a scoped
  call is the scope itself) and never becomes unsortable (the miss limit places it on its scope).
  **Closed branches** (D141; `categories.closed`, never the sentinel's): a closed branch and
  its subtree are in a call's tree, prompt lines and enum only when the call's scope is that branch or
  inside it (`callableTree`), so a whole-tree call, another branch's call and an ancestor's call never
  offer it; leaf placement is judged on that callable tree, and a tree-scoped article whose callable
  tree is empty (every top-level branch closed) is placed on No category by code, with no call. A
  change of `closed` moves `ctv` and `gen`, and the same value moves neither.
  A change of any holder's sources moves `ctv` and `gen`; deleting a branch or a feed releases its
  sources; a feed's tag change sets `crel` (a release) and moves no `ctv`. **The release:** removing a claim
  (a sources edit that drops one, a branch deletion that held sources) sets the setting `crel`; each
  round first runs `ReleaseUnclaimedBatch` (whole articles, about 5,000 hits a batch, newest first,
  resuming at `crelpos`) deleting the hits and sorts rows of articles claimed nowhere, with relative
  counter SQL, until a batch finds nothing and clears `crel`. A missing `crel` row reads as pending
  (a store from before the change releases once); no release runs while a configuration error
  stops the sorter.
- **Nothing under the MCP surface writes to stdout**: stdio `drr mcp` speaks JSON-RPC there
  (`mcp.go`).
- **Exported names keep srr's spelling** (D24): `SRR_ASSET_DIR` for external pipe steps,
  `SRR_NOTIFY_*` for the notify hook, and secret names inside `secrets:` scopes.
  `TestExportedEnvNamesKeepSRRPrefix` pins all three. Every configuration *input* is `DRR_*`.
- **Processing notes** (D172): `#readability`, `#ai` and `#selfhost` note their fallbacks on the item
  (`mod.Note`, `RawItem.AddNote`, hidden from the wire); a preview returns them and the recorder
  saves them, and they are never stored in `drr.db`.
- **No production identifiers** (D40): tests and fixtures use `example.com`-style hosts.

## Configuration

`$DRR_CONFIG_INLINE` (raw YAML) wins over `$DRR_CONFIG` (a path), which defaults to
`$XDG_CONFIG_HOME/drr/drr.yaml`. Global and scoped flags read top-level YAML keys named after the
long flag; per-command flags nest under the command path (`serve: { addr: … }`). Precedence: CLI >
env > YAML > default. The `secrets:` section is scoped (`secrets → <scope> → <NAME> → <value>`); a
feed's resolved grant (feed, else recipe, else `default`) decides which scopes reach its external
commands, and no grant means none (SEC5). No command drr runs gets `$DRR_CONFIG_INLINE`, which may
hold every scope (`mod.baseEnv`, D232). `drr config` prints the resolved values with
secrets masked. A key no flag reads is WARNed at startup on stderr, never refused (`unknownConfigKeys`
replays the resolver's lookups, D226).

## Tests

- **Where they are.** Engine: `oracle_test.go` and `oracle_concurrent_test.go` check every query
  and mark against a brute-force model over a slice; `plan_test.go`, `plan_lanes_test.go` and the
  `TestPlan*` case beside each statement family are the plan gate (spec §8's table);
  `property_test.go` checks the counters against a recount after random operations;
  `schema_test.go` pins a fresh store to `backend/engine/testdata/schema.sql` (`go test ./engine
  -run TestSchemaGolden -update` rewrites it). Main: `serve_contract_test.go` is the read API's
  contract suite and `cmd_serve_test.go` the guard and attack corpus; `api_vectors_test.go` writes
  `backend/testdata/api-vectors.json` from the real handlers (`-update-api-vectors`), which the
  frontend's fake server is checked against, as it is against
  `backend/engine/testdata/search-vectors.json` and `fold-vectors.json`; `fetch_perfeed_test.go`
  (whole cycles through `runFetch`) and `fetch_commit_test.go` (`commitFeed` and `closeCycle`
  driven directly) are the fetch cycle; `serve_imported_shape_test.go` builds the shape
  `drr import srr` left in the production store and serves it end to end (D118).
- **Summary batches** (D158): `summary_batch_test.go` runs the batcher against an
  `httptest` stand-in for the Batches API with real SQLite (send, receive, resume, requeue, the
  cap); `engine/summaries_test.go` is the queue and ledger statements.
- **A test that pins a decision cites it**, in its comment or its file's header, so
  `git grep -nw D92 -- '*_test.go'` inside `backend/` lists D92's pins. Cite a new one the same
  way; do not list tests in this file.
- **Real conditions, no I/O seam.** A failure a test needs is a real one: a shard dir without
  search permission (D11), a deferred foreign key that fails a COMMIT (`commitTrap`,
  `commitTrapWhen`, `cycleEndCommitTrap`), a planted `n = 0` row (D47), a commit hook, a read-only
  shard, a closed read pool (D50), a trigger on an article delete (D90). The hard link is the
  exception: no portable real condition refuses one, so `hardLink` and `sameDevice` (main) and
  `linkFile` (engine) are vars a test swaps, as are `summaryCall` and `summaryText` (the summarizer's
  model call and text extraction, D156) and `testHookCoverage` (`scoreCoverage`, the coverage
  score the recorder's writer and replay share, which no real input is known to make panic;
  `FuzzCoverageOf` looks for one, D176), and `stdinIsTerminal` and `editAnswers` (`drr store edit`'s
  terminal check and the answers it reads: the standard library has no pty, so no portable real
  condition makes a test's stdin a terminal, D204). No mocking
  frameworks: real SQLite, real files, real subprocesses. The fetch cycle's tests synchronise on
  channels, gate files, the server's request order and polls of the store, never on a fixed sleep.
- **Parallel and race.** A seam-free engine test of about 0.1 s or more calls `t.Parallel`, as do
  the oracle's seeds; one that swaps a seam stays serial (`engine/testutil_test.go` names them,
  D116). Under `-race` the sequential oracle and brute walks skip themselves (D112), and so do
  the allocation bounds (`race_test.go`, `mod/race_test.go`).
- **Helpers.** `testhelpers_test.go` (`testGlobals`, which also uninstalls the on-demand cycles'
  shutdown context and fails a test that leaves a cycle holding the slot, D104; `setupTestDB`,
  `captureCmdStdout`, `getOptional`); `seam_test.go` (the store-touching helpers:
  `openDB`/`reopenDB`'s snapshot, `editFeed`/`editIn`, `putArticles`, `holdStoreLock`,
  `refuseMissingStores`; tests open Mode Migrate through `resetStoreForTest`); `session_test.go`
  (the session-level store tests). The fetch cycle's: `holdWriterUntil`, the commit traps,
  `startCycle` and `startCycleWith` (a cycle on a goroutine that never outlives the test),
  `heldFeed`, `feedGates`, `requestOrder`, `tapLog`/`tapNotify`. A `mod` test registers its own
  steps with `registerStep`/`registerDOMStep`, which remove them on cleanup.
- **Performance.** `make perf` builds or reuses two 1M-article stores (`~/.cache/drr-perf`,
  flock-guarded; the cache key moves with the schema and generator versions), calibrates each
  pinned CPU (a spread over 15 % refuses to measure), then gates spec §8's p95 budgets and D61's
  write ceilings through the real handlers on 4 pinned cores. The search rows WARN, never FAIL:
  informational by the maintainer's decision (D77 (4)) until the maintainer's production store
  passes about 500,000 articles. A breach goes to the maintainer (an outside contributor reports it
  in the pull request); no implementer loosens a budget.
- **AI transforms.** `aitx/*_test.go` (spec, schema, compaction, apply, render, the engine and its cap
  against an `httptest.Server` standing in for the Claude API: tests never reach the real one),
  `mod/ai_test.go`, `cmd_transform_test.go`, `fetch_ai_test.go` (a fetch with and without a key),
  `engine/transforms_test.go`, `mcp_config_test.go`, `serve_overview_test.go`.
- **Categories.** `engine/categories_test.go` and `sorting_test.go` (tree, hits, counters, `cgen`),
  `sorter_test.go` (rounds, isolation and outages against an `httptest.Server` standing in for
  the Claude API: tests never reach the real one), `categorize_test.go`, `cmd_category_test.go`,
  `category_scope_test.go`, `category_sources_surfaces_test.go`, `serve_categories_test.go`, `mcp_categories_test.go`; the plan gate and `perfdb` cover the
  category statements and write ceilings.
- **Probes.** `TestFTSMergeProbe` (`DRR_FTS_PROBE`), `TestHTMLAmplifyProbe` (`DRR_HTML_PROBE`)
  measure over a copy of a data dir and are skipped without their variable: measurements, never
  gates.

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
  srr's static engine as drr's. In the maintainer's sessions, a decision made in a change is cited
  `DNEW-<ID>` until the integrator numbers it at landing; an outside contribution cites no id and
  describes the decision in its pull request (root `CLAUDE.md`).
