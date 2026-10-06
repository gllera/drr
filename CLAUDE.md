> **drr transition — read first.** This repository is **drr**, a hard fork of srr being converted
> step by step into a server-read reader: SQLite for config, metadata and read state; append-only
> packs of per-article gzip members; one authenticated live API. The authoritative design is
> `docs/DRR-DESIGN.md`. The local implementation decision log is
> `docs/superpowers/plans/00-decisions.md` and the per-step plans sit beside it. **Since step 2 the
> writer is SQLite plus append-only packs of per-article gzip members**: `backend/engine` on
> `backend/sqlstore`, in a local data dir (`-o`, default `/srv/drr`: `drr.db`, `packs/`, `assets/`).
> srr's pack engine, manifests, idx/meta/delta tail, GC, `inspect` and `store compact` are deleted;
> `drr store check [--repair]` checks the store. `make verify` runs no contract layer any more (the
> static jsdom contract and stress layers are deleted; the browser suite, rebuilt on `drr serve` in
> step 5e.1, runs beside it in the merge gate below), and the embedded reader cannot read the new
> store until step 5 rebuilds it on the step-3 API. Until the step-6 docs reset, the text below (and in `README.md`, `backend/README.md`,
> `backend/CLAUDE.md`, `frontend/CLAUDE.md`, the `docs/*-SPEC.md` files and `.claude/agents/`) still
> describes **srr's static engine**: the data contract, manifests, idx/meta/delta tail, GC,
> multi-store, `/sync`, syndication, the S3/SFTP/HTTP backends, `srr frontend update` and srr's
> store flags (the global `--force`, `--keep-manifests`, `--pack-size`, the `./packs` default for
> `-o`). Where that text and `docs/DRR-DESIGN.md` disagree, the design wins. Names: binary and module `drr`; configuration inputs `DRR_*`. Exported names keep srr's
> spelling: `SRR_ASSET_DIR`, `SRR_NOTIFY_*`, and secret names inside `secrets:` scopes. Never push;
> drr has no remote yet.
>
> **Since step 3 the read API exists** (spec §4): `GET /api/state`, `GET /api/list`,
> `GET /api/article/{id}`, `POST /api/read`, `POST /api/read/lane`, `POST /api/saved` and
> `/assets/*`, in `backend/serve_{reader,list,article,marks,assets}.go` over the engine's read side.
> Their wire contract is `backend/api_dto.go`, emitted into `frontend/src/js/format.gen.ts` by
> `make generate`. The local merge gate is now `make verify && make release-bins && make perf &&
> make test-browser`: `make perf` measures spec §8's p95 budgets on gateway against the shared
> 1M-article stores in `~/.cache/drr-perf`, and a breach goes to the operator, never worked around
> (D61). `make test-browser` (since step 5e.1) builds `dist/drr` and drives its embedded reader in
> headless Chrome, one `drr serve` per test file (`frontend/e2e/drr-serve.ts`); until the reader
> boots on the read API (step 5h) it covers the harness and the admin page only.

# CLAUDE.md

## Project

**SRR** — Static RSS Reader. Monorepo with two subprojects:

- **`backend/`** — Backend. Go CLI that fetches RSS/Atom/RDF feeds into gzip-compressed pack series. Backends: local filesystem, S3, SFTP, HTTP.
- **`frontend/`** — Frontend. Single-page reader. Zero runtime deps. Parcel + TypeScript + plain CSS.

The backend additionally exposes an **MCP tool interface** — seven tools (`srr_overview`, `srr_list_articles`, `srr_preview_feed`, `srr_resolve_feed`, `srr_add_feed`, `srr_update_feed`, `srr_fetch`) served over stdio only: `srr mcp` locally, `ssh <host> srr mcp` remotely (a non-interactive ssh command lacks your login shell's PATH — use an absolute install path and pass the store, e.g. `ssh host 'SRR_STORE=/srv/srr ~/.local/bin/srr mcp'`) — there is no HTTP transport. Each tool wraps the function the CLI and admin page already call, so the three surfaces can't drift; `srr_update_feed` alone deviates, using merge-on-absent rather than the GUI's full replace. Backend-only — it is not part of the writer↔reader data contract below, and the reader never speaks it. Setup and caveats: root `README.md` → MCP; implementation: `backend/CLAUDE.md` → the `mcp.go` bullet.

## Commands

All commands run from the repo root via `make`:

| Command | What it does |
|---|---|
| `make verify` | Full check: lint + format + test + build (both projects) + e2e contract layer |
| `make verify-fe` | Frontend pipeline only |
| `make verify-be` | Backend pipeline only |
| `make test-fe` | Frontend unit tests |
| `make test-be` | Backend unit tests |
| `make test-contract` | E2e contract layer: real `srr` packs → real `idx.ts`/`data.ts`/`nav.ts` (jsdom, fast; in `verify`) |
| `make test-browser` | E2e browser layer: real built SPA in headless Chrome over real packs (Puppeteer; opt-in locally, but a required CI job — `ci.yml` runs it on every push/PR) |
| `make test-e2e` | Both e2e layers — the writer↔reader contract. Suite lives in `frontend/e2e/` |
| `make test-stress` | Large-store (>50k) stress/perf layer: real `srr` output → real `idx`/`data`/`nav`/`search`, measuring navigation/filtering/query at scale (jsdom; opt-in, NOT in `verify`; generates or reuses a synthetic store via `genbig_test.go`, tune with `SRR_STRESS_N`/`SRR_STRESS_STORE`). Suite in `frontend/e2e/stress/` |
| `make typecheck-fe` | `tsc` against the shipped app only (`frontend/tsconfig.check.json` — src/js + sw.ts, no tests); the ONLY gate that reads types, since Parcel strips them, vitest transpiles and ESLint isn't type-aware. Runs inside `verify-fe` |
| `make lint-fe` | ESLint |
| `make format-fe` | Prettier write |
| `make format-check-fe` | Prettier check only |
| `make dev-fe` | Frontend dev server |
| `make build-fe` | Production frontend build (auto `npm ci` if `node_modules` is stale) |
| `make smoke-fe` | Boot smoke-test of the built bundle (`frontend/e2e/boot-smoke.mjs`; runs inside `verify-fe`) |
| `make build-be` | Go build |
| `make vet-be` | Go vet |
| `make format-be` | `gofmt -w` the backend |
| `make format-check-be` | gofmt check only (fails on unformatted Go; runs inside `verify-be`) |
| `make lint-be` | golangci-lint (gate-clean; runs inside `verify-be`, config in `backend/.golangci.yml`) |
| `make generate` | Regenerate `frontend/src/js/format.gen.ts` from the backend Go declarations (`srr gen-ts`) |
| `make generate-check` | Fail if `format.gen.ts` is stale (runs inside `verify-be`) |
| `make release` | Cross-compile backend for all platforms (requires `VERSION=`), gated on `verify-be` |
| `make release-bins` | The same cross-compile without the gate (`release.yml` runs it after its `verify` job) |
| `make design-fixture` / `make design` / `make design-shots` | Design harness: build the curated store fixture / dev server on it (`/design.html`) / headless screenshots of every UI state (see `frontend/CLAUDE.md` → Design harness) |
| `make clean` | Remove build artifacts |

## Data Contract

Shared format between backend (writer) and frontend (reader).

**Single source of truth**: the Go declarations — the format constants in `backend/db.go` (`dbFormatVersion`, `idxPackSize`, `idxHeaderPrefix`, `idxEntrySize`, `idxBoundarySize`, `feedIDCeiling`, …), the write-once object-name grammar `store.PackSeries` in `backend/store/main.go` (one row per series, every stem an opaque digit run; builds the store's `packKeyRe` and, via the generated `PACK_SERIES_KINDS`, the service worker's route regex), and the JSON struct tags of `ArticleData`/`MetaEntry`/`FeedPublic`/`Manifest`/`RootState`. The TS side consumes them through the generated `frontend/src/js/format.gen.ts` (constants + grammar table + wire interfaces + the binary-layout decoders; emitted by the hidden `srr gen-ts` command, regenerated via `make generate`, freshness-checked by `make verify`). The **binary** idx layout is likewise declared once — `backend/idx_layout.go` (field, width, byte order, count source), from which `srr gen-ts` emits BOTH `backend/idx_layout.gen.go` (Go encode+decode) and format.gen.ts's decoders, so the writer (`db_pack.go`), the Go reader (`backend/idx_read.go`) and the TS reader (`frontend/src/js/idx.ts`) run one declaration instead of three hand-written mirrors. What each still owns by hand is the semantics above the bytes: the chron→data-pack bounds walk, the `ownFeedCounts` tally, the header-count shortcut and its bounds guards.

**The commit model is `docs/MANIFEST-SPEC.md`** (generation manifests, cut over 2026-07-21) — read it before touching the commit path, the object names, or the GC. In one paragraph: the root `db.gz` is a ~60-byte pointer `{v, m, t}`; every Commit publishes one immutable `manifest/<m>.gz` that LISTS every live object of every series explicitly; names are opaque per-series stems drawn from counters that are never reused; the operator's configuration lives in a backend-only `config.gz` sidecar no reader fetches. Everything else follows from that, including the ONE crash argument (§6.1) that replaced eight per-feature ordering proofs and the ONE GC rule (§7) that replaced four window formulas. The **delta-segment tail** (`docs/DELTA-TAIL-SPEC.md`) still describes the tail write path; its naming arithmetic is superseded by the manifest's explicit lists. **Why this contract exists at all**: `docs/STATIC-ENGINE-DECISION.md` records the settled fork (2026-07-20) — SRR is a small database engine on object storage and the read path stays static; SQLite behind the already-24/7 `srr serve` was considered and explicitly rejected, so nothing a reader needs may require an SRR process to be alive.

### `db.gz` — the root

```json
{"v":3,"m":1743,"t":1753027200}
```

| Field | Type | Description |
|---|---|---|
| `v` | int | Store format version (`dbFormatVersion`, currently **3**) — the `v` of the root AND of every manifest it names; they are one format, so there is one constant. **Three, not two**: the dual-write release stamped manifests `v:2` with a transitional `names` encoding, and the cutover replaced that encoding — so a reader from that release must stop at the ROOT with the version popup rather than misread the new `names` as an empty store. `NewDB` **hard-errors** on a store whose `v` exceeds this binary's, and `data.ts parseDb` rejects it through the error-popup path rather than misreading. A store at `v = 1` is the pre-cutover layout: it is READ (so the tools work on one no locked session has touched) and MIGRATED by the first locked session — `backend/root.go`. |
| `m` | int | The current manifest number: names `manifest/<m>.gz`. Monotone, +1 per publishing Commit, never reused (invariants M2/M3). This is the store's whole change signal — the reader's `refresh()` compares it, the service worker reconciles its cache on it. |
| `t` | int | `fetched_at` of the last cycle. Here as well as in the manifest, so a cycle that changed nothing else (a fully backoff-thinned poll, a zero-feed maintenance cycle) rewrites ~60 bytes and leaves `m` — and therefore every reader's cached manifest — untouched. |

Nothing else. In particular **not** `total_art`, `seq` or `gen`: any of them here would be a second source of truth for something the manifest owns. `no-cache, must-revalidate`, `application/gzip`, gzip-framed (so the reader's `DecompressionStream` path is uniform).

### `manifest/<m>.gz` — the generation manifest

Immutable, write-once, `CacheImmutable`, gzip JSON. One complete, self-contained description of one store state — which is why there is no separate snapshot series: restoring a store is writing `{"v":3,"m":<older>}` over `db.gz`.

```
{ v, m, fetched_at, total_art, mt?, na?, head?, hb?, pack_off, next_pid, dby?, gcm?, inbox?, names, feeds }
```

| Field | Type | Description |
|---|---|---|
| `fetched_at` | int | Unix timestamp of the cycle that published this generation. |
| `total_art` | int | Total article count across all packs. |
| `mt` | int | Entry count of the published meta tail. `SyncMeta` trusts a read-back tail only when its count matches, so a stale shard from a crash is rebuilt from data packs rather than extended. `omitempty`. |
| `na` | int | Article count across the live delta segments. `tailCovered = total_art − na` is the pack↔delta chron seam; cross-validated against the parsed chain on both sides (a mismatch fails loudly, never misaddresses). `omitempty`. |
| `head` | MetaEntry[] | Newest-glance projection: the newest `min(headMax, mt)` meta cards in chron order, `head[i]` == the card at chron `hb+i`. Maintained by `SyncMeta` from the tail lines it just wrote. The reader's `loadMeta` serves that chron window straight from the manifest, skipping the ~200 KB meta tail. **Reader-consumed**. `omitempty`. |
| `hb` | int | Chron of `head[0]`. Explicit — NOT derived from `total_art` — because `SyncMeta` is warn-only: a failed sync publishes a generation with a grown `total_art` and the previous cycle's `head`, and a derived base would misaddress every card by the batch size. `omitempty`. |
| `pack_off` | int | Writer cursor: the current offset in the tail data pack. |
| `next_pid` | int | Writer cursor: the POSITION the data series' tail occupies — the value every idx header's `packId_base` and every idx footer boundary is stated in. Deliberately redundant with the name list (which also implies it), like `na` and `mt`, and cross-checked by `srr inspect --validate` (M5). It is a position, never a name. |
| `dby` | int64 | Writer-only consolidation-trigger state: cumulative uncompressed JSONL bytes across the live deltas, reset at consolidation. `omitempty`. |
| `gcm` | int | Writer-only GC low-water mark: the highest generation the sweep has cleared. It clears `(gcm, m−K]` and advances only over generations actually cleared, so a missed or failed warn-only sweep can never permanently strand an object. `omitempty`. |
| `inbox` | object | Writer-only per-producer drained watermark (`map[string]int64`): the highest `cycle_id` of `inbox/<name>.gz` this store has folded in. It rides the manifest because it MUST become durable by the same atomic act as the batch it describes — the entire crash argument of `docs/INBOX-SPEC.md`. `omitempty`. |
| `wf` | object | Keyword-watchlist ROSTER and coverage floor (`map[string]int`, rule name → the first chron its bitmap plane describes). Reader-facing — the lane labels and where each lane legitimately starts — while the rules' PATTERNS stay in `config.gz`. **Apply-forward-only**: `srr watch set` stamps the store's current article count and nothing lowers it. `omitempty`. |
| `wc` | int | Exclusive upper end of that coverage: bits exist for every chron in `[wf[r], wc)` of every rule `r`. Advances only on a successful `SyncWatch` (warn-only, like `SyncMeta`), which is what turns a failed sync into an exactly self-healing gap. `omitempty`. |
| `names` | object | The object-name table (below). |
| `feeds` | object | Feeds keyed by id, **reader-facing fields only** (`FeedPublic`). |

**`names` — the object-name table.** Every live object, listed. There is NO computed-name fallback anywhere in the writer or the reader: two ways to learn a name means two truths that can disagree, and every disagreement is a 404 storm on live readers.

```json
"names": {
  "idx":  {"b":0, "r":[[0,20]], "l":19},
  "data": {"b":1, "r":[[1,3004]], "l":3003},
  "meta": {"b":0, "r":[[0,201]], "l":200},
  "deltas": {"s":"data", "r":[3005,3006,3007]},
  "seen":   {"s":"seen", "stem":441},
  "aref":   {"s":"seen", "stem":447},
  "hsum":   {"s":"idx",  "stem":88, "covers":20},
  "ssum":   {"s":"meta", "stem":91, "covers":200},
  "next":   {"idx":89, "data":3012, "meta":206, "seen":442}
}
```

- A series row is **positional**: entry `i` names the object holding that series' `i`-th stride region, dense from `b` (invariant M5 — that density is what lets `floor(chron/stride)` index the list). `r` run-length encodes the stems (`[[firstStem, count], …]`) — stems are handed out in write order, so a pristine store's list is one run and a 1M-article store's three lists total ~120 bytes. `l` is the positional index of the **tail** entry, absent when the series has none.
- **Stems are opaque.** `idx/812.gz` means "idx-series object #812" and nothing more; `next` carries the per-series counter it came from, which is monotone and never reused (M3). That is what makes a rebuild or a compaction write NEW names beside the old ones instead of over them — and what retired `gen`, `gen --bump`, the CDN-purge WARNs and the service worker's purge-on-gen-change.
- Singletons carry their OWN series (`s`), so nothing hard-codes which directory a summary or a delta segment lives in. `deltas` is the ordered live chain; `seen` the dedup sidecar; `aref` the asset reference sidecar (below); `hsum`/`ssum` the idx header summary and the meta bloom summary, each with the finalized-pack count it `covers` — coverage rides NEXT to the name instead of inside it, so "the summary lags → fall back to eager idx loading" is a comparison of two numbers rather than a name-vs-count handshake.
- Series live in a MAP, and nothing anywhere assumes there are exactly three of them, that `idx` and `meta` are distinct, or that a stride is a particular number. Merging them (ARC6) stays a manifest-shape change and nothing else. **Reject any patch that hard-codes the three-series shape into a manifest parser.**

### `config.gz` — the backend-only configuration sidecar

Mutable, `no-cache`, at the store root next to `db.gz`. **The frontend and the service worker never fetch it**, exactly like the seen sidecar, and it is deliberately NOT in `PackSeries`.

```json
{"v":2,"recipes":{…},"out":[…],"dd":30,"feeds":{"42":{"recipe":"x","pipe":[…],"secrets":["tg"],"dd":7,"dt":true}}}
```

- `recipes` — the named `{ingest, pipe, secrets}` bundles (below). Always contains the reserved `default` entry; `NewDB` re-seeds it if absent.
- `watch` — the keyword-watchlist rule set (`map[string]string`, rule name → `#filter`-syntax match spec). The PATTERNS live here — backend-only, never fetched by the reader — while the roster and per-rule coverage ride the manifest (`wf`/`wc`). Managed via `srr watch set/ls/show/rm`.
- `dd` — the store-wide default dedup horizon in days (fallback for a feed whose own `dd` is 0; absent/0 ⇒ `defaultDedupDays` 30). A negative store default is invalid config — a per-feed `dd = -1` is the off switch. Managed via `srr store dedup --days N`.
- `out` — the syndication slots (see CDN Layout → `out/`). Managed via `srr syndicate`.
- `feeds` — the per-feed config half (`FeedConfig`: `recipe`, `ingest`, `pipe`, `dd`, `dt`).

**Absence is legal**: a store with no `config.gz` behaves exactly as one whose configuration is all defaults. A PRESENT-but-corrupt one is a hard error — silently running a cycle with the default recipe when the operator configured something else would rewrite every article through the wrong pipeline. An entry for a feed the store does not have is **inert and ignored** (and swept at the next config write); that is what makes the two-object mutations safe without a distributed commit. It is written under its own advisory marker `.config.locked`, independent of the store-writer `.locked`, so config edits do not contend with a running fetch cycle (deadlock discipline: `.locked` first, `.config.locked` second, never the reverse).

### Feeds

**One feed = one source URL.** A feed SPLITS across the two objects, on one axis: **does the reader consume it?** — not "is it operator-authored" (`exp` is operator config and is nonetheless rendered by the reader's info card, so it stays public). `backend/feed_split.go` owns the split, and `TestFeedSplitCoversEveryWireField` fails if a field is missing from — or duplicated across — the two projections.

**Manifest half (`FeedPublic`, = the reader's `IFeedWire`)**: `{ title, url, wm?, ferr?, last_ok?, fail_streak?, last_new?, tag?, nt?, exp?, xp?, total_art, add_idx, cb?, ab? }`

`url` is the single source URL. `wm` (Watermark) is the max published unix-second ever seen — **reader-displayed** (the "Latest published" info card, `frontend/src/js/picker.ts`) and a partial dedup floor if the seen sidecar is ever lost. `ferr` is the last fetch error (empty when healthy); `last_ok`/`fail_streak`/`last_new` are the per-feed fetch-health vitals (unix-sec of the last successful fetch incl. 304 / consecutive-failure count / unix-sec of the last fetch that ingested a new article). `nt` (NoTitle) marks a titleless microblog-style feed — a reader-consumed contract flag (the frontend hides the article heading). Up to `feedIDCeiling` (65536) feeds — `feed_id` is a u16 in each idx entry.

`exp` (ExpireDays) is the per-feed retention window in days (0 = keep forever, max 36500) — each fetch cycle expires that feed's articles fetched longer ago: every `assets/…` object their content references is RELEASED in the asset reference sidecar and deleted once nothing references it (so a shared asset survives its first expiring referrer; the one region still deleted without a liveness check is the pre-sidecar backlog, which only drains — see `names.aref` above), and `add_idx` is bumped past them (logical deletion — packs and idx headers are immutable; entries below `add_idx` arise from expiration as well as feed id reuse). `xp` (Expired) is the cumulative expired-entry count: readers compute visible-before-pack-P as `header.feedCounts[f] − xp` once `add_idx < P.base` — per-feed `total_art` stays **all-time** because `writeIdxHeader` sources the immutable idx-header cumulative counts from it.

`cb` (ContentBytes) and `ab` (AssetBytes) are server-owned byte counters (the service worker ignores them; the reader only displays them): `cb` is the cumulative uncompressed JSONL bytes the feed's articles added to `data/` packs (bumped per article by `PutArticles`; never decreases — expiration is logical deletion, the pack bytes stay), `ab` is the live store footprint of the feed's self-hosted `assets/` objects — bumped by the stored payload size at the actual upload (content-hash dedup hits add nothing; a shared asset is charged to the feed whose fetch uploaded it first) and released, clamped at 0, when the object actually LEAVES the store, from the **owner the asset reference sidecar recorded** rather than from whichever feed happened to expire it. That is what makes it near-exact; **three** narrow residuals are stated in `db_expire.go` (an object uploaded during feed A's fetch but first stored in feed B's article is charged to A and released from B; `srr asset heal` can change an object's size under the counter; and two cycles concurrently uploading the same content hash, both missing the store-existence probe, charge one object twice). The third is the deliberate cost of `applyFetched` charging the delta **above** its discard guards: the fan-out's `assets/` Puts are durable whether or not the record's articles land, and a later cycle re-referencing those bytes takes `UploadCacheRef`'s 0-byte store-existence branch — so charging only on the apply path made every discarded upload a PERMANENT under-count that expiration then decremented against, driving `ab` toward 0 while the store really held the bytes. A bounded over-count is the right side of that trade. Surfaced read-only as `content_bytes`/`asset_bytes` in `feed ls/show/edit` and `GET /api/overview`, and as the reader info cards' "Stored content" / "Stored assets" rows.

**Config half (`FeedConfig`, in `config.gz`)**: `{ recipe?, ingest?, pipe?, secrets?, dd?, dt? }` — never reader-read. `recipe` is the name of the `{ingest, pipe, secrets}` recipe this feed uses (empty or absent ⇒ `default`); `ingest`/`pipe`/`secrets` are the optional feed-level overrides on top of it (each axis wins over the recipe when set — see Recipes; `secrets` lists the srr.yaml secret SCOPES whose env vars the feed's external commands may see — scope names only, values never leave srr.yaml, and publishing even the names would map what credentials exist). `dd` (DedupDays) / `dt` (DedupTitle) tune the persistent dedup pool per feed (`dd`: 0 inherits the store default, >0 sets the horizon in days, -1 disables the pool for this feed; `dt` adds a folded-title dedup axis, gated by `!nt`).

**Neither half (`json:"-"`)**: `etag`/`last_modified` (the incremental-fetch HTTP validators) and `bg` (BoundaryGUIDs, the FNV-32a hash array used for dedup, capped at 1024 entries — `maxBoundaryGUIDs` in `backend/feed.go` — so one misbehaving feed can't bloat the sidecar). All three live in the backend-only **seen sidecar** (CDN Layout below), hydrated onto the in-memory feed at load and written back after each fetch. ⚠ `bg` sharing that object with the seen pool does **not** make it redundant, and it must not be deleted as such (FMT3, verified 2026-07-26 — `backend/SEEN-POOL-PLAN.md` §11): the pool is age-bounded (a feed that 304s past its horizon keeps nothing, because the sweep runs every cycle over the whole pool) and gated per feed (`dd = -1` disables it), while `bg` is an un-aged, ungated snapshot of the last window — so on a dormant or opted-out **dateless** feed, where `wm` stays 0 and can never floor anything, `bg` is the only thing preventing the whole window re-ingesting.

That split is what `docs/STORE-VISIBILITY.md` called the "leak-shrinker", and the cutover took it: a public store still exposes the subscription list, per-feed health and the newest titles, but **no longer** exposes recipes, per-feed ingest/pipe commands, dedup tuning, or the syndication slot list.

### Recipes

Processing config lives in named `{ingest, pipe, secrets}` recipes in db.gz (`recipes` map),
referenced by feeds via the `recipe` field. The reserved `default` recipe (always
present, seeded `["#sanitize","#minify"]`) is the fallback.

- A feed with empty/absent `recipe` resolves to `default`.
- Each axis falls back to `default` independently: a recipe that sets only `ingest`
  uses its own ingest and `default`'s pipe; only `pipe` ⇒ its pipe and `default`'s ingest.
- A feed may additionally carry its own `ingest`/`pipe`/`secrets` overrides on top of its
  recipe, again per axis: set, the feed's value wins; empty, it inherits the recipe's.
- `secrets` is the **secret-scope grant** (SEC5): srr.yaml's `secrets:` section is
  scoped (`secrets → <scope> → <NAME> → <value>`), and only the scopes a feed's
  resolved grant names (`resolveSecrets`: feed > recipe > default, first non-empty)
  reach its external ingest/pipe commands' environment (`mod.SubprocessEnv`, ctx-carried).
  No grant anywhere ⇒ NO secrets — fail-closed; the operator-global `--notify` hook
  alone gets every scope. A granted scope srr.yaml does not define is a fetch-time
  warn (recipes live in the store, secrets per box) and contributes nothing.
- `#default` expands inline to the next pipe down the chain: inside a recipe's pipe,
  the `default` recipe's pipe; inside a feed's pipe, the feed's effective recipe pipe.
  The `default` recipe forbids `#default` (it is the default); a feed pipe always allows it.
- Built-in mods use `#` (`#sanitize`, `#minify`, `#readability`, `#filter`, `#dedupmedia`,
  `#unlazy`, `#embed`, `#enclosure`, `#untrack`, `#selfhost`); anything else is a shell
  command. Ingest: built-in `#feed`, or a shell command.
- Resolution: `pipe = resolvePipe(resolvePipe(default.Pipe, recipe.Pipe), feed.Pipe)`,
  `ingest = ingest.Select(feed.Ingest, recipe.Ingest, default.Ingest)` (first non-empty wins).
- Managed via `srr recipe set/ls/show/rm` (`--secrets` per scope); feed-level overrides via
  `srr feed add/upd -i/-p/--secrets`. Clean break, amended: a pre-recipes db.gz still drops its
  legacy root `pipe`/`ingest` on load, but the legacy feed-level keys are the same keys
  the overrides use today and revive as such (deliberate — same per-feed meaning).

`feeds` is a JSON object (`Record<number, IFeed>`) keyed by feed ID. Backend struct: `Feed` carries `URL` + its own fetch state directly. JSON uses short keys (`url`, `wm`, `ferr`, `dd`, `dt`, `recipe`, …) — see the `Feed`/`DBCore` struct tags. `ETag`/`LastModified`/`BoundaryGUIDs` are `json:"-"` (in-memory only; persisted in `seen.gz`, not db.gz).

### Pack Storage

Three gzip-compressed series (plus a fourth derived one), every object named by an opaque stem the manifest lists. The hot tail additionally rides **delta segments** — one per article-producing cycle, plain data-pack JSONL of that batch, drawn from the `data` series' own counter and listed under `names.deltas` — consolidated into fresh tail packs lazily (`docs/DELTA-TAIL-SPEC.md`):

| Series | Format | Split rule |
|---|---|---|
| `idx/` | Binary (see below) | Every 50,000 articles (`idxPackSize`) |
| `data/` | JSONL — one `ArticleData` object per line (`{f,a,p,t,l,c,g}`) | At `PackSize` (the tail's position is `next_pid`, its fill `pack_off`) |
| `meta/` | JSONL `{f,w,t}` cards (+ bloom header for finalized shards) — derived projection of `data/` | Every 5,000 articles (`metaPackSize`, a divisor of `idxPackSize`) |
| `watch/` | gzip JSON `{v,base,n,bits}` — one base64 bitmap plane per keyword-watchlist rule (below) | Every 50,000 articles (`watchPackSize` = `idxPackSize`); **absent entirely** on a store with no watch rules |

**idx/ format** — binary, little-endian. Each idx pack is `header ‖ entries ‖ footer`:
- Header: **variable-length** — a fixed `idxHeaderPrefix` (12 bytes = 3 × uint32: `packId_base`, `packOff_base`, `numSlots`), then `numSlots` cumulative-count uint32s (one per feed_id `0..numSlots-1`). `numSlots` = (max feed_id present in packs `[0, P)`) + 1 at the time pack P was written — dense up to the high-water id, ceiling-agnostic. A feed added after a finalized pack was written is simply absent from it, and every reader treats `feedCount[id]` for `id ≥ numSlots` as **0** (bounds-guarded — not native OOB).
- Entries (**2 bytes each**, after header): `feed_id:u16 LE` (low byte then high byte). `feed_id` is a uint16, so ids run [0, 65536) (`feedIDCeiling`).
- Footer (after the entries): the **data-pack boundary list** — a u16 LE (`idxBoundarySize`) for each local entry index at which the data packId advances by 1 (offset resets to 0). Ascending; its length is implicit (`bytes − header − packSize*2`). The reader rebuilds the chronIdx→data-pack `bounds` from `packId_base`/`packOff_base` + this list. (Pre-2026-06-17 the boundary rode a per-entry `delta_pack_id` bit alongside a now-removed `delta_fetched_at`; the footer is its replacement.)

**data/ format** — JSONL, each line: `{"f":feed_id,"a":fetched_at,"p":published,"t":"title","l":"link","c":"content","g":"lang"}`

Short keys: `f`=feed_id, `a`=fetched_at, `p`=published (unix seconds, omitted if 0), `t`=title (omitted if empty), `l`=link (omitted if empty), `c`=content, `g`=lang (ISO 639-1 code from the fetch pipeline, resolved in one order — a per-item value the ingest strategy declared, else fail-open detection, else the feed's own declared `<language>`/`xml:lang`; omitted if empty — absent means "unknown", including every article written before 2026-07-19). Contains all article info.

**meta/ format** — a derived projection of `data/` at a finer stride (5,000 entries vs data/'s byte-based split). A FINALIZED shard = `gzip(bloom[4096 bytes] ‖ JSONL)`; the TAIL shard (the last position, `names.meta.l`) = `gzip(JSONL only, no bloom)`. Each JSONL line is a `MetaEntry`: `{"f":feed_id,"w":when,"t":"title"}` where `w` is published falling back to fetched_at (precomputed for display), `t` is omitempty. Line position within the shard equals the chron offset within that shard (`chron mod metaPackSize`). Meta bloom: per-word rune trigrams of folded titles; FNV-1a-64 → double-hash `h1=low32, h2=high32|1`, 7 probes `(h1+i*h2) & (2^15-1)` (`searchBloomBytes`=4096 → 32768=2^15 bits), little-endian bit order. Folding (`foldSearchText`/`fold`): NFD → strip `Mn` marks → per-rune lowercase → ς→σ → non-letter/non-number = word separator, single-space joined; mirrored byte-for-byte between Go and TypeScript. The bloom **summary** (`names.ssum`) = gzip concatenation of the `covers` finalized blooms, for shard pruning. Format atoms exported to TS: `SEARCH_GRAM`=3, `SEARCH_BLOOM_BYTES`=4096, `SEARCH_BLOOM_K`=7, `META_PACK_SIZE`=5000. The meta/ series is built post-hoc by warn-only `SyncMeta` (identical philosophy to `SyncIdxSummary`); it is consumed by BOTH the home list (`data.ts loadMeta`, which falls back to reading `data/` when `metaReady()` is false) and search (`search.ts`), so a warn-only failure only degrades list-read performance (falls back to data/ packs) and disables search — it never corrupts or loses articles.

### CDN Layout / Pack Addressing

Store root: `db.gz` + `config.gz` + `manifest/` + `idx/` + `data/` + `meta/` + `seen/` (+ optional `watch/`, `assets/`, `out/`, `inbox/`).

**Store visibility — public OR private, the operator's choice** (`docs/STORE-VISIBILITY.md`): SRR supports both and the operator decides per deployment. **Public** means accepting that `curl db.gz` → `curl manifest/<m>.gz` exposes the subscription list, per-feed health, the `head` titles — and that object names are enumerable from the manifest by construction, so article content is readable by anyone who can read the root. It no longer exposes the processing config: recipes, ingest/pipe, dedup tuning and the syndication slots moved to `config.gz`, which no reader fetches (the leak-shrinker that document named, taken at the manifest cutover). **Private** means fronting the store origin with an auth layer — e.g. a forward-auth reverse proxy such as Caddy + Authelia (`docs/SELF-HOSTING.md`): the HTTP backend already carries credential headers, and the reader's sync layer demonstrates credentialed fetches. The production store stays **public by explicit choice**.

- **Cache-Control is what makes the immutable prefixes cache-forever**: `cacheControlForKey` stamps `idx/ data/ meta/ watch/ assets/ manifest/ seen/` with `max-age=31536000, immutable`, while `db.gz`/`config.gz`/`out/` get `no-cache, must-revalidate`. Any cache layer in front of the store — an S3-compatible provider's own edge cache, or a self-hosted reverse proxy — must respect (or mirror) origin Cache-Control rather than impose its own rule, and must NOT extend it to 404s: a negative-cache on a freshly-published pack name would make a reader miss an object that exists. A self-hosted deployment behind Caddy sets these headers explicitly (`docs/SELF-HOSTING.md`'s example `@immutable`/`@mutable` blocks) rather than relying on a CDN cache rule. ⚠ **Any such cache must cover `/manifest/` and `/seen/` alongside `/idx/ /data/ /meta/ /assets/`** — the manifest is the object every reader fetches on every change and the one caching now buys the most on.
  **There is no purge discipline any more.** It existed because a rebuild reused finalized names with new bytes; names are never reused now, so a rebuild writes fresh stems and the edge simply never holds a stale copy of anything. `gen`, `srr gen --bump`, both purge WARNs and the service worker's purge-on-gen-change are all gone with it. (`srr asset heal` still overwrites an `assets/` key in place and still warns — a deliberate exception: `assets/` keys are content-hash-addressed and NOT listed by the manifest, so a "fresh name" for a healed object would be a *different* content-hash key than the one immutable articles reference, i.e. the repair wouldn't take effect without also rewriting every referencing article's content. That is a content-rewrite generation on top of the compaction machinery below, deliberately unbuilt — the in-place heal + WARN stays the operator repair path.)

- **`manifest/`**: the immutable generation manifests (above). Write-once, `CacheImmutable`. The reader fetches exactly one per adopted generation, `force-cache`; the service worker caches them like any other listed object.
- **`seen/`**: the persistent-dedup + fetch-cache sidecar, one immutable object per dirty cycle, named by `names.seen`. Each gzip blob holds a binary dedup section (`(feed_id, guid_or_folded-title-hash) → when_seen` as unix-day, columnar so gzip RLEs the non-hash columns) plus a per-feed section carrying each feed's `etag`/`last_modified`/`bg` — the three fields kept out of the hot path. It catches **re-promotion duplicates** — a feed re-publishing an old item with a fresh `pubDate` but a stable `<guid>` that has aged out of the small `bg` snapshot, which neither `wm` (the re-dated pub sits above it) nor `bg` can suppress. `SyncSeen` writes a FRESH stem and records it; the manifest that names it is published by the same Commit as the article batch, so the batch and the dedup state that produced it become durable together — no flag, no slot arithmetic, no ping/pong (the pre-cutover mechanism, retired). A missing/corrupt object degrades to `wm`-only dedup for one cycle, never an article loss. Age-bounded (per-feed horizon `dd`, default 30d) with a per-feed flood cap (`seenFeedCap` 4096) and dead-feed purge in `evict`. The frontend/service-worker **never fetch it**. Per-feed knobs `srr feed add|upd --dedup-days N --dedup-title`; store default `srr store dedup --days N`. See `backend/SEEN-POOL-PLAN.md`.
- **The asset reference sidecar** (`names.aref`, `backend/asset_refs.go`, `docs/MANIFEST-SPEC.md` §4.7): the per-key live reference counts that let expiration prove an `assets/` object is dead before deleting it. Gzip JSON `{v, from, refs:{"assets/…":{n,o}}}` — `n` references, `o` the feed charged at upload — written under a FRESH stem by `SyncRefs` and published by the same Commit as the batch that changed it (fatal on failure, exactly like `SyncSeen`: a committed batch whose references went uncounted leaves every one of its keys undercounted). It rides the **`seen` series** rather than one of its own, because a manifest singleton carries its own series — so `PackSeries`, `PACK_SERIES_KINDS` and the service worker's routing are untouched, and the GC reaches it through the one rule. Backend-only; the frontend and the service worker never fetch it. `from` is the chron from which the counts are complete: at or above it the count governs and an unknown key is KEPT (a leaked object is reclaimable, wrongly-deleted shared media is not), below it the pre-refcount rule stands unchanged so an upgrading store keeps reclaiming its backlog. A sidecar the manifest names but that will not parse claims full coverage over an empty table — nothing is deleted until the counts rebuild — while a manifest naming none means no counting ever happened here.
- **The keyword-watchlist bitmaps** (`names.watch`, `backend/watch.go`, `docs/MANIFEST-SPEC.md` §4.8): the per-**article** classification axis (tags are per-feed only). A watch rule is a name plus a `#filter`-syntax predicate (`title=/re/[i] content=/re/[i] any=/re/[i] lang=en,es min_words=N`, all conditions AND-ed, compiled by the shared `mod.ParseMatch`) evaluated at ingest in `PutArticles`' accounting preamble; the answer is one bit. Bit `i` of the object at position `p` is chron `p*watchPackSize + i`, LSB-first — **chron-aligned, so invariant M8 carries it**: expiration is logical (chrons don't move, and a lane hides an expired bit for the same reason the list does) and `srr store compact` leaves `idx/` and this series untouched by construction, so alignment survives both with no code in either. Three pieces in three objects: the PATTERNS in `config.gz` (publishing what an operator watches for is the leak the store-visibility split closed), the ROSTER + coverage in the manifest (`wf`/`wc` — a lane needs a label), the BITS in the `watch` series. **Rule changes are apply-forward-only**: `srr watch set` stamps the coverage floor at the store's current article count in the same locked Commit that publishes the rule and nothing lowers it — a backfill would mean a full `data/` walk under `.locked`, which can approach the 15-min lease TTL that is a correctness bound; there is deliberately no backfill verb. `SyncWatch` is **warn-only** like `SyncMeta`, and `wc` advancing only on success is what makes a failed sync an exactly self-healing gap rather than a permanent hole. Absence is legal and free: no rules ⇒ no series row, no object, no manifest fields. **The reader lane** is `frontend/src/js/nav/lane-watch.ts`: token `w:<rule>`, a PEEK mode (no frontier moves, not cyclable, no day dividers), membership = bit set ∧ chron in `[wf[r], wc)` ∧ not expired; planes load through `data.loadWatchPlane` (decoded by the leaf `watch-plane.ts`), and the picker lists one row per `wf` key under a Watch group. The plumbing under it is unchanged: `names.ts` keeps the extra series, the SW routes `watch/<stem>.gz`, and `sw.ts`'s keep-set derives from the names map.
- **`inbox/`**: producer fetch spools — **a transient backend-only mutable class** (`docs/INBOX-SPEC.md`). The inbox pattern splits fetch **egress** from the single writer: a producer box runs `srr fetch --spool [--spool-name N] --tag X` with the DB open **read-only and no lock**, and publishes one cycle as `inbox/<name>.gz` (gzipped JSON envelope `{producer, cycle_id, feeds:[{id, url, state, stamps, items}]}`). A **single slot per producer** IS the backpressure: an undrained slot makes the producer skip its cycle, so its read-only dedup view is never more than one cycle stale. The lock-holding consolidator (`--inbox-producers`) drains present slots into its own batch, skipping any `cycle_id <= inbox[name]`, discarding records whose `url` no longer matches the live feed, and `Rm`-ing the slots **after** the root flip. The envelope carries item fields, **not** pre-encoded data lines, so the consolidator stamps its own `fetched_at` and the batch stays chron-monotone (what `ExpireArticles`' contiguous-prefix model and `art --since`'s binary search need). `no-cache` + `application/gzip`; deliberately NOT in `PackSeries` — never immutable, never reader-fetched.
- **`out/`**: syndication output feeds — a mutable object class. Each `out/<name>.rss` (RSS 2.0) or `out/<name>.json` (JSON Feed 1.1) is a rolling newest-N window overwritten on every fetch cycle. `no-cache`. Written by `SyncOutFeeds` (after `SyncMeta` and `ExpireArticles`, before the root flip; warn-only). Expired articles are excluded (the newest-N walk filters `chron < add_idx`) and an expiration advance alone rewrites the outputs (`outFeedsSig` includes each feed's `add_idx`) — the same cycle's syndication never re-serves what just expired. Requires `SRR_CDN_URL`; off by default. Asset/media refs in item content are rewritten to absolute CDN URLs. Not in `PackSeries` — never treated as immutable. Config lives in `config.gz`; managed via `srr syndicate`.
- **Self-hosted frontend shell (`srr frontend update`)**: the reader SPA can be hosted from the store root itself, so one static origin serves both the reader and the packs. `srr frontend update` downloads the latest `srrf.tar.gz` release asset from GitHub (`--repo`, default `gllera/srr`; `--tag` to pin) and uploads its flat files — `index.html`, content-hashed `frontend.<hash>.{js,css}`, `sw.<hash>.js`, icons, `manifest.webmanifest` — into the store root next to `db.gz`. A `sitemap.txt` manifest at the store root tracks the uploaded keys: it is written as a **superset** (old ∪ new) *before* any upload and rewritten to the live set (new ∪ failed-deletes) *after* cleanup, so the manifest is always a superset of the files actually present — a crash or error anywhere leaves **no dangling files**. Mutable Cache-Control like db.gz/out: `index.html`/`manifest.webmanifest`/`sitemap.txt` revalidate while the content-hashed assets are immutable (`cacheControlForKey`, S3 only). The published bundle is built with **no** `cdn-url`, so its pack base resolves **relative** to its own `index.html` (`PACK_BASE = new URL(".", location)`). Built + attached as `srrf.tar.gz` by `release.yml`. Backend-only; not part of the writer↔reader pack contract. ⚠ Note the name collision in the store root: `manifest.webmanifest` (the PWA manifest) is unrelated to the `manifest/` series.
- **`assets/`**: self-hosted files (images, video, linked documents). Keys are `assets/<2-hex>/<16-hex><ext>`, the hash being sha256 of the **file bytes**: an external ingest command downloads files into the run's shared ingest cache and marks them in content with a `#`-prefixed relative path; SRR's automatic end-of-pipeline step uploads them via `assetFetcher.UploadCacheRef` and rewrites the marker to the key. Article content stores the **relative** key; the frontend (`fmt.ts`) resolves `<img src>`/`<video src>`/`<video poster>`/`<audio src>`/`<a href>` against the pack base. The content hash is stable for given bytes ⇒ safe to cache. Not a manifest-named series — a content hash IS its own name; what the manifest DOES name is the sidecar counting references TO these keys (`names.aref`), which is what stops expiration deleting one out from under a live article. See `backend/CLAUDE.md` → Asset self-hosting and Ingest.
- **Every idx/data/meta object is immutable and write-once**, finalized and tail alike. A stem is drawn from a per-series monotone counter and never reused, so the reader fetches **every** one of them with `cache: "force-cache"`; only `db.gz` (and the backend-only `config.gz`/`out/`) is mutable. Finalized names are published with zopfli-grade deflate (`savePackFinal`/`gzipBest` in `db_pack.go`) — still plain RFC 1952 gzip to readers, just smaller; tail packs, summaries, manifests and the root use fast stdlib gzip.
- **GC is ONE rule**: delete what the last `K` manifests do not name (`--keep-manifests`, default 32). It replaced `GCLatest`, `GCSummaries`, `GCMetaSummaries`, the `db/` snapshot sweep and their four window formulas. The sweep has two shapes for the same set. On a backend that can **list** (local, SFTP, S3 — every store this actually runs on) it lists and subtracts, with the candidate set scoped strictly to the pack grammar (`store.ParsePackKey` + `manifest/`), so `assets/`, `out/`, `inbox/`, the roots and the frontend shell are never candidates whatever a listing shows; a stem at or above the oldest in-window manifest's `names.next` floor is left alone, which is what protects a mid-window reader's tail pack and a concurrent writer's in-flight objects. Where `List` reports `errors.ErrUnsupported` (plain HTTP) it stays a **low-water drain** on `gcm`: it clears `(gcm, m−K]` and advances only over generations actually cleared, so a missed or failed warn-only run strands nothing and the next run resumes exactly where it stopped (bounded per run by `gcMaxSweep`). The reachable set costs ONE extra manifest read, not K, because opaque stems make an object's liveness a CONTIGUOUS interval: anything a swept generation names that is still live must also be named by the OLDEST manifest in the window. A reader that 404s on a name it holds self-heals with one guarded reload (`data.ts assertPackOk`). The service worker mirrors the same rule exactly — on adopting manifest `m` it evicts every cached object named by neither `m` nor the previously-adopted generation — which is exact where the retired scheme was approximate and needed the writer's runtime `--max-deltas`.
- **`db/` snapshots are retired.** A manifest IS the snapshot, one per generation rather than one per consolidation, and reachable through K generations rather than a separate sweep window. **Restore = write `{"v":3,"m":<older>}` over `db.gz`** — a ~20-byte edit repointing the store at a known-good generation whose objects are guaranteed present (that is what K buys). Strictly better than the old `cp db/12.gz db.gz`, which could name objects the GC had already swept. There is deliberately no `srr restore` verb.
- **Positions, not names**: `numFinalizedIdx = total_art > 0 ? floor((total_art − 1) / 50000) : 0`, `numFinalizedMeta = total_art > 0 ? floor((total_art − 1) / 5000) : 0`, and the data tail sits at position `next_pid`. These are *chron → position* arithmetic and nothing more; they stopped being name generators at the cutover, and that distinction is the ARC6 door.

**chronIdx** — global 0-based article index across all idx packs:
- Finalized packs: `chronIdx = pack * 50000 + pos` (0-indexed); the tail pack: `numFinalized * 50000 + pos`
- Each finalized pack = exactly 50,000 entries; the tail = `total_art - numFinalized * 50000`
- Invalid chronIdx clamps to `total_art - 1` (last, not first)
- **chronIdx is a permanent address** (invariant M8): no generation may renumber chrons. Device-local state (`srr-seen` frontiers, the ★-Saved queue, shared `#pos` links, the cross-device sync blob) is keyed on it, so a rebuild or a compaction may re-encode any object under a new name but must never move an article. `srr inspect --validate` enforces M8 with a **chron-permanence** check across the last K manifests (`total_art`/`next_pid` and every same-URL feed's `total_art`/`add_idx`/`xp` only ever grow; a decrease is a renumbering and fails loudly).

- **Physical compaction (`srr store compact`)** — `docs/MANIFEST-SPEC.md` §9.2, the one op in the system that removes bytes, and it is **opt-in** (default off, never run by a fetch cycle). Every article below its feed's `add_idx` is already logically deleted (expiration, or an id-reuse orphan) but its idx entry, data line and meta card slot persist because packs are immutable and chronIdx is permanent. Compaction reclaims their payload WITHOUT renumbering: each `data/` pack holding an expired line is rewritten under a **fresh stem** with that line replaced by a **tombstone** keeping `f`/`a`/`p` and dropping `t`/`l`/`c`/`g` (the absent `c` is the reader's "no longer stored" sentinel, §9.3); each `meta/` shard is rewritten with the expired card reduced to `{f,w}` (title dropped, bloom rebuilt over survivors, `ssum` republished); `idx/` is left entirely untouched (so `numFinalizedIdx`, the header cumulative counts, `hsum` and every chron→pack mapping stay valid with ZERO device-state migration); the expired articles' `assets/` objects are deleted **through the same liveness gate expiration uses** (mostly a no-op — expiration deleted them already; it never decrements, since expiration already released those references). One manifest lists the new stems at the SAME positions and flips the root; the superseded objects stay reachable through the GC grace window for stale tabs, then §7's sweep reclaims them. `total_art`, every feed's counts, `next_pid`, `pack_off`, `fetched_at` monotonicity and the strides are unchanged by construction. The live delta region is left untouched (its newest articles are essentially never expired; a rare expired delta payload compacts on a later run once it consolidates). **Reader follow-up (§9.3, out of scope here):** the reader still renders a tombstone's absent `c` as literal "undefined" — `loadArticle` parses it and title/link are already `?? ""`-guarded, but `app.ts`'s `sanitizeFragment(o.article.c)` needs an "This article is no longer stored" state. Only reachable via a ★-Saved/deep-linked expired chron (normal nav filters `chron < add_idx`), so compaction is safe to run before it lands — but it should land before compacting a public prod store.

### File-Based Locking

Two independent advisory markers, both **LEASES** (`backend/lock.go`), both overridable with `--force`, both removed under `context.WithoutCancel` so a cancellation still releases them.

- `.locked` — the store writer. Held for a whole mutation (feed/recipe/syndicate command, GUI save) — except a fetch cycle, which since FET5 (2026-07-26) holds it only for its short **write phase**: the network fan-out runs lock-free on a read-only snapshot, and the locked phase re-loads the store and folds the results back per feed (`applyFetched`, discarding any feed the store advanced underneath). Contention answers `os.ErrExist`, which serve maps to a 409 and the MCP layer to "store busy"; a cycle also fail-fast probes a LIVE foreign lease before fetching (`checkStoreBusy`, advisory) so it doesn't burn a fan-out it cannot commit.
- `.config.locked` — `config.gz` alone. Separate on purpose: a fetch cycle READS config and never writes it, so writer↔editor exclusion is not needed for correctness and config edits stop 409ing a running cycle. It serializes editor↔editor only. **Deadlock discipline: a mutation touching both takes `.locked` FIRST and `.config.locked` SECOND, never the reverse.**

**The lease** is a tiny JSON payload `{owner, expires}` written on acquire (and so re-stamped every cycle, since every cycle opens the store afresh). It exists because a nil-payload marker cannot answer the only question that matters when one is found — *is its writer still alive?* — so the answer used to be "assume yes, forever", and a SIGKILL (OOM kill, host reboot, `docker stop` past its grace) wedged the 5-minute loop until a human passed `--force`. A found marker is now reclaimed when its `owner` is **this process instance** (the in-process `storeWriter` gate proves nothing here holds it), stolen when its `expires` has passed (`leaseTTL`, 15 min — comfortably above the longest single cycle), and otherwise still refused. A payload-less marker (an older srr, a corrupt write) is refused as before: its liveness is genuinely unknowable, and `--force` is the documented escape.

**What a wrong steal costs, exactly** — the TTL is chosen against it. A stolen store cannot be double-**committed**: `publishManifest` is an exclusive create and the root flip is a CAS on the root the handle read, so the loser aborts before publishing and neither generation is written over the other. That is the guarantee, and it is a guarantee about the ROOT, **not about the objects**. Two live writers reading the same manifest draw the same per-series stems from `names.next`, and every pack write is an `AtomicPut` — overwrite, deliberately, because a crashed cycle leaves an orphan at the stem the next cycle re-draws, so exclusive-create is impossible there. The loser can therefore overwrite the winner's `data/<stem>.gz` or `idx/<stem>.gz` on its way to aborting, leaving the winner's published manifest naming objects that hold the loser's bytes. So **`leaseTTL` exceeding the longest possible cycle is a correctness requirement, not headroom**: stealing from a writer that is merely slow rather than dead is the one case the design cannot make safe (`--force` carries the same caveat and always has). If a legitimate cycle can approach the bound — a first backfill self-hosting media through an external transcode is the realistic case — raise the bound; never lower it to unwedge faster.

**The root flip is a compare-and-swap.** `Backend` carries `Version(key)` / `PutIfVersion(key, …, want)` (`store/main.go`): S3/R2 implement it for real over ETag + `If-Match`/`If-None-Match` — the production store — local and SFTP best-effort (check-then-rename, narrowing the window to the rename itself on a store that is one filesystem on one host anyway), and plain HTTP declines with `errors.ErrUnsupported` rather than pretend, since a server may return an ETag and ignore `If-Match` with no way to tell. `Commit` conditions `db.gz` on the root it read, so a peer that advanced the store mid-cycle makes the flip fail LOUDLY (`store.ErrPreconditionFailed`) instead of silently publishing over their generation and adopting their manifest as its own; the retry is the next cycle, which re-reads and redoes the work. A backend that cannot version keeps the unconditional flip it always had.

### Operating the format cutover (2026-07-21)

**One-way door.** Once a store's root is v3, no earlier binary can open it — `NewDB` hard-errors on a higher `v` by design, because an old binary would silently drop every field it does not know on its next Commit. Binary rollback alone is therefore NOT a recovery path, and the retired `db/` snapshot series is not the artifact it used to be. What follows replaces it.

**Pre-flight, before the first v3 binary touches a store:**

1. Stop the writer (`systemctl --user stop srr-fetch` on the box that holds the lock) so nothing commits mid-capture.
2. Capture the pre-cutover root and its sidecars — this is the rollback artifact, and it is small:
   `aws s3 cp s3://<bucket>/db.gz ./rollback/db.gz` (plus `config.gz`, `seen.0.gz`, `seen.1.gz` if present). A local store: `cp db.gz config.gz seen.*.gz ./rollback/`.
   That legacy `db.gz` names the pre-cutover objects — the `L<g>` tails, the `d<g>` segments, the `h<N>`/`s<N>` summaries — and the migration does not delete any of them (it COPIES them to fresh stems), so it stays a complete description of a working store for as long as the GC's K-generation window keeps them.
3. Note the current `m` (`python3 -c "import gzip,json;print(json.load(gzip.open('db.gz'))['m'])"`). Manifests at or below it are the pre-cutover chain.
4. Deploy the reader FIRST. The self-hosted store-root shell (`srr frontend update`, installing the `srrf.tar.gz` release asset next to `db.gz` — see `docs/SELF-HOSTING.md`) is now the whole reader deploy, and **the operator runs that command, never an agent**. If more than one reader shell is installed anywhere for this store (e.g. a stale copy left over from an older deployment shape), every one of them must be updated first. A reader older than this release stops at the root with "This reader is older than the store (format v3, supported v2) — reload to update." That is the designed failure and it is legible, but it IS user-visible until every client reloads.

**Rolling back:**

- **Within the store, forward-safe (the normal case — a bad commit, not a bad release):** write a pointer at an older generation. `printf '{"v":3,"m":<older>}' | gzip -c > db.gz` and upload it. Every object that generation names is guaranteed present while it is inside the K window (`--keep-manifests`, default 32 ≈ 2.5 h at a 5-min loop), which is exactly what K buys. There is deliberately no `srr restore` verb.
- **Back to the pre-cutover binary:** restore the captured `db.gz` (+ `config.gz`, `seen.*.gz`) over the store's. The pre-cutover objects it names are still there, so the old binary resumes on them. Everything the v3 binary published after the cutover — the fresh-stem copies and every manifest above the noted `m` — becomes unreferenced garbage that the old GC will not sweep (it does not know those names); delete `manifest/` above the noted `m` by hand if the clutter matters. **This works only while the pre-cutover tails/segments still exist**, i.e. before K generations of v3 commits have passed and the new GC has reclaimed them. After that, rolling the binary back means rebuilding the store, not restoring it.
- The window above is the honest cost of the one-way door, and it is why the pre-flight capture and the reader-first deploy are not optional.
