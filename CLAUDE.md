# CLAUDE.md

## Working in this repository

The maintainer is the person who owns the repository. Who you work for decides the workflow:

- **An outside contributor** works in a fork, on a branch made from `main`; runs `make verify` and
  `make test-browser` (or `make gate PERF=0`, which runs both and the race suite); pushes the branch
  to the fork and opens a pull request against `main`. A decision the change makes is described in
  the pull request: never cite a `DNEW-…` id or pick a `D<n>`. The decision log is private; a `D<n>`
  in the tree cites it, and the sentence around it states the rule. The maintainer runs the full
  gate, lands the change and numbers its decisions.
- **The maintainer's own sessions** commit on local `main`, never push, and cite a new decision as
  `DNEW-<ID>` until the integrator numbers it (Conventions). The integrator is the maintainer, or
  the maintainer's session, that lands a change on `main`.

You work as the maintainer only when the private decision log exists: test for
`$(git rev-parse --path-format=absolute --git-common-dir)/../docs/superpowers/plans/00-decisions.md`
(it is in the main checkout and in every worktree of it, and never in a clone from GitHub). When it
exists, never push and never open a pull request; without it, follow the outside-contributor
workflow, but push a branch or open a pull request only when the user asks for it: in a
self-hoster's clone, a session's work stays local until then.

Every other rule here binds both. In drr's docs, "the operator" is whoever runs a drr instance.

## Project

**drr** — a self-hosted RSS reader with a server-read API. One Go binary fetches feeds through a
configurable processing pipeline into a local data dir (one SQLite database for config, metadata,
read state and the article bodies, each body one gzip member in its own `bodies` row; the self-hosted media
beside it) and serves the reader, its read and admin APIs and the media from that dir, behind
an authenticating reverse proxy. Read state lives on the server and is shared by every device.

- **`backend/`** — the Go module `drr`: the fetch pipeline, the store, the HTTP routes, the CLI and
  the MCP tools. Guide: [`backend/CLAUDE.md`](backend/CLAUDE.md).
- **`frontend/`** — the reader, Settings page included (TypeScript, Parcel, plain CSS,
  zero runtime dependencies), embedded in the binary. Guide: [`frontend/CLAUDE.md`](frontend/CLAUDE.md).

drr is a hard fork of srr, a static RSS reader, taken at the tag `drr-fork-point`; srr's static
engine and its documents are in the history at that tag, and `drr import srr`, which built drr's
first store from srr's, at the tag `drr-import-srr-final` (retired, D118). The design record is
[`docs/DRR-DESIGN.md`](docs/DRR-DESIGN.md), frozen as the October 2026 record and not amended
(D131). The implementation decisions that refine it (D1 onward, with the per-step
ratifications) are in the maintainer's private decision log, which is not in the repository: the
maintainer's main checkout keeps it, git-ignored, as `docs/superpowers/plans/00-decisions.md`, which
a worktree reads at
`$(git rev-parse --path-format=absolute --git-common-dir)/../docs/superpowers/plans/00-decisions.md`.
The step plans and specs sit beside it under `docs/superpowers/`. A `D<n>` in tracked text names an
entry of that log (there is no tracked copy). Where the frozen design and the code disagree, the
code, its tests and the CLAUDE.md files are the current truth; where the log and the design
disagree, the log is the later word.

## Commands

All from the repository root:

| Command | What it does |
|---|---|
| `make gate [PERF=0\|1]` | The merge gate (below) |
| `make verify` | `verify-fe` + `verify-be`: lint, format, typecheck, unit tests, builds, the API contract suite, `generate-check`, the script gates (`check-coverage-test`, `drr-update-test`, `drr-deploy-test`, `check-docs`) and the release cross-compile |
| `make verify-fe` / `make verify-be` | One half's pipeline |
| `make test-fe` / `make test-be` | Unit tests |
| `make test-browser` | The browser suite: the built reader in headless Chrome against a real `drr serve` per test file |
| `make perf` | The read API's performance gate (spec §8): p95 budgets and write ceilings on four pinned cores |
| `make typecheck-fe`, `make lint-fe`, `make lint-be`, `make format-fe`, `make format-be` | One check or fixer each (`format-check-*` check only) |
| `make build-fe` / `make build-be` | `dist/drrf/` / `dist/drr` with the reader embedded |
| `make dev-fe [DRR_DATA=<dir>]` | Parcel's dev server on loopback (`DEV_HOST`), proxying `/api/` and `/assets/` to a `drr serve` |
| `make generate` / `make generate-check` | Rewrite / freshness-check `frontend/src/js/format.gen.ts` from `backend/api_dto.go`, and `frontend/src/js/config-schema.gen.ts` (the configuration editor's schema) from `backend/config_schema.go` |
| `make check-docs` | The docs gate (`scripts/check-docs.sh`, with its own test first) |
| `make design-fixture` / `make design` / `make design-shots` | The design harness (`frontend/CLAUDE.md`) |
| `make test-race-be` | `-race -shuffle=on`: a lane of `make gate`, outside `make verify` (`backend/CLAUDE.md`) |
| `make fuzz-be`, `make bench-be` | Outside every gate (`backend/CLAUDE.md`) |
| `make release VERSION=…` / `make release-bins` | The cross-compile (linux, darwin; amd64, arm64) and the binaries' third-party notices (`scripts/third-party-notices.sh`) |

**The merge gate** is `make gate` (D120): one make runs `verify-fe`, `verify-be`, `test-browser`
and `test-race-be` in parallel, then `make perf` alone, and only when the landing's commits
(`git diff --name-only $(git merge-base HEAD main)..HEAD`) touch `backend/`, `scripts/`, the
`Makefile` or a root `go.*` file (D121); `PERF=1` forces perf, `PERF=0` skips it. It is
local: the integrator runs it before every merge to `main`, a pull request's included. CI on GitHub
(`ci.yml`: verify, the browser suite and the race run; never perf) sees only pull requests and
what the maintainer pushes, since the maintainer's sessions never push (see Conventions), so it
confirms a change and never replaces the gate. A `make perf` breach goes to the maintainer, never
worked around (D61). `make perf`'s search rows warn instead of failing: informational by the
maintainer's decision (D77 (4)) until the store passes ~500k articles.

## The system in one page

- **One process.** `drr serve` (default `127.0.0.1:8089`) is the whole runtime: the reader at `/`
  (feed management and every setting but the lane sheet's three list filters are the full-page Settings view; there is no admin page), the read and admin APIs under
  `/api/`, the media under `/assets/`, and with `--interval` the fetch loop. The CLI and `drr mcp` (stdio) open the same data dir;
  SQLite's write lock is the only writer exclusion. With `--mcp-token-file`, `serve` also answers the MCP
  tools at `/mcp`, behind a bearer token drr checks itself (D91).
- **The data dir** (`-o`, default `/srv/drr`): `drr.db` and `assets/<2hex>/<16hex><ext>`. An
  article is one `articles` row whose body is its gzip member, one row of `bodies` (schema 4, D77); its id is permanent and never reused,
  and id 0 is valid. Spec §3 is the storage engine.
- **Categories** (D136; schema 10): an operator-defined topic tree (`drr category`, the
  reader's Settings › Categories, MCP) that `drr serve` fills in the background by sorting recent
  articles with the Claude API (`--categorize-key-file`; without it nothing is sorted). A branch is
  a lane (`c:<id>`, `c:none` for "No category"), shown in the reader instead of tags when the
  device's category mode is on; hits roll up to ancestors at write. A branch may claim tags and feeds
  as sources (D137): their articles are sorted only within its subtree, and a closed branch takes no
  other article (D141). Categorizing is opt-in
  (D138): the tree itself claims tags and feeds too (sorted over the whole tree), and an
  article no source claims is never sent, holds no hit and is in no counter; with no source anywhere
  nothing is sorted. The state carries the counts, `csort` and `cgen`. Setup: `docs/SELF-HOSTING.md` §9.
- **Relevance tiers** (D189; schema 14): the same sorter call also scores each article
  `skip` 0, `maybe` 1, `read` 2 or `must` 3 against an operator-written **profile** (a settings
  row of at most 2,000 code points, set by `PUT /api/relevance-profile`, `drr category profile`,
  `drr_set_relevance_profile` or Settings › Categories); an unscored article has a NULL tier, which
  is not a tier. A branch may carry a fixed tier (`--tier`, inherited down the tree) that replaces the
  model's; with no profile only fixed tiers are written, and setting or changing the profile, or a tier edit, re-scores the last
  7 days. The reader's per-device threshold (`drr-min-tier`, the lane sheet's threshold button and the
  `t` key, which step it, and `1`–`4`, which set it, most relevant first; hidden without a profile)
  filters the lanes, their counts (`ut` buckets) and mark lane read to articles at or above it, and
  hides the unscored; the saved lane ignores it, and a lane under it reads its index's tiered twin,
  which holds the scored members alone (D203; schema 15: each hit mirrors its article's tier). The state's `tgen`
  moves with every tier write, and the reader reopens a lane open under a threshold when it does.
  The digest's window lines carry the tier and its edition is stored `must`. Setup: `docs/SELF-HOSTING.md` §9.
- **AI transforms** (D140; schema 9): a pipe step `#ai name=<transform>` rewrites an article
  at fetch time through the Claude API (`--ai-key-file`): a stored transform (`drr transform`, MCP;
  prompt, field declaration, template) answers in a schema, drr checks the ids and verbatim
  values, and the template renders the card (`data-drr` hooks the reader styles) and an optional title
  template its new title (D151). Failure leaves the
  article as it was; a process without the key skips the feeds that use `#ai` and moves none of
  their state. A transform's `dedup:` fields key its card (D184; schema 13), and an
  article whose key another feed stored in the last 7 days, and its own feed did not, is stored
  read, so a lane shows each deal once. Settings are configuration only. Setup: `docs/SELF-HOSTING.md` "AI transforms".
- **Article summaries** (D156; schema 12, which adds the summary queue and the batch ledger, D158; `feeds.sm` is schema 11): a per-feed Summarize setting (`feeds.sm`; the
  feed editor (Settings › Feeds), `drr feed add|upd --summarize`, MCP, config export) makes the fetch write an AI
  summary of each new article through the stored `summary` transform (`use: summary`) and the
  `summary-*` engine (same `ai-key-file`, own settings and daily cap), stored as `"s"` in the
  body member (the `articles` row and search are unchanged). Best effort: any failure stores the
  article as it came, and any process fetches the feed. The reader opens such an article on its
  summary, with a Summary toggle on the byline under the headline (`r`); MCP returns and excerpts the summary. With `summary-batch`
  a fetch only queues the article and `drr serve` sends the queue as half-price batches and adds each
  summary when its batch ends, within hours (D158). Setup:
  `docs/SELF-HOSTING.md` "Article summaries".
- **The daily digest** (D159): a feed with ingest `#digest` and a `digest:<tags>?lang=…`
  URL (tags and feed ids, none for every feed; `at`, in UTC, and `transform` too) writes one edition a day: `drr serve` alone sends one Message
  Batches request at the due time over a window of the tagged and listed feeds' articles (numbered, with
  their summaries or text), through a stored `use: digest` transform, and stores the answer as
  one article when the batch ends. A story is a `ref` field, the number of a window article that
  drr resolves, so its link is `./#<id>` and the reader opens that article in place. The edition's
  member records its window's ids (`dw`), which the reader marks read in one action (D167). The `digest-*`
  settings are configuration only (own cap and model, same `ai-key-file`); at most 2 paid
  attempts a day per feed, failures through the fail streak and `notify-after`; previews are live
  calls. Setup: `docs/SELF-HOSTING.md` section 12.
- **`#strip` and the flight recorder** (D172, D174, D176): the `#strip` step removes
  boilerplate from an article's content, with a guard that keeps the article whole when a rule
  would remove too much. `#readability` reads only a web page, and a pipe holds one `#strip`.
  **The flight recorder** is `traces.db` beside `drr.db`: `drr serve`'s scheduled cycles record what
  each fetch took in from outside, and `drr trace` and the `drr_*_trace*`/`drr_replay` tools replay
  it through a candidate with no request. Disposable: a damaged file is set aside at runtime;
  `docs/SELF-HOSTING.md` section 13.
- **The read API** (spec §4): `GET /api/state` (feeds, counts, watch rules, `instance`, `gen`,
  `rgen`), `GET /api/list` (a lane's page, by `before=`/`after=`/`at=`, or the saved set;
  a search is an ordered lane of the same pages, D88; `tier=1..3` keeps the articles at or above it, D189, and cards carry `tier`), `GET /api/article/{id}` (the row's member, gzip passed through; 410 once gone),
  `POST /api/read`, `/api/read/lane`, `/api/saved`. Its wire types are `backend/api_dto.go`,
  generated into `frontend/src/js/format.gen.ts`; the frontend's fake server is pinned to the real
  handlers by `backend/testdata/api-vectors.json`.
- **The security baseline** (spec §2.6): a loopback `Host` on every route, `fetch()`-only `/api/*`,
  no side effect on a GET, no write from another site's page (`Sec-Fetch-Site`), strict CSPs and
  headers set by drr itself, `/assets/*` sandboxed with a fixed type table, and the reader's rule
  for article URLs that resolve to its own origin. Over
  HTTP (`/api/*`, `/mcp`) a write or a probe may only name a shell command the store already holds,
  and a command runs only with the secret scopes the store already pairs it with, on a host a
  stored feed already fetches with them; only the CLI and stdio `drr mcp` add one (D114, D200,
  D202).
  Authentication is the reverse proxy's ([`docs/SELF-HOSTING.md`](docs/SELF-HOSTING.md)).

## Conventions

- Configuration inputs are `DRR_*`; the names drr *exports* keep srr's spelling: `SRR_ASSET_DIR`
  for external pipe steps, `SRR_NOTIFY_*` for the notify hook, and secret names inside `secrets:`
  scopes (D24).
- No production hostnames or domains in tracked content, commit messages or fixtures:
  `example.com` placeholders only (D40).
- Commits: conventional subjects (`feat(backend): …`, `fix: …`, `test(frontend): …`). The
  maintainer's sessions commit on local `main` only and never push: drr's `origin` on GitHub is the
  maintainer's to push to. An outside contributor commits on a branch of a fork and pushes it there
  for the pull request.
- Ids are never tested for truthiness, in Go or TypeScript (D5, D42).
- **Decisions are numbered at landing** (D131). In the maintainer's sessions, a change that makes a
  decision cites it as `DNEW-<ID>` (its task's or proposal's id) in code, tests, commits and docs,
  and writes the proposed entry in its report. The integrator assigns the next `D<n>` when the
  change lands on `main`, appends the entry to the log and rewrites the `DNEW-<ID>` citations in
  tracked text; nobody else numbers a decision or edits the log, since two parallel sessions would
  take the same number (D92 was first written as a second D88). An outside contribution cites no
  id: its pull request describes the decision, and the integrator numbers it at landing.
- The CLAUDE.md files keep the commands, the file map, the invariants and the conventions; a
  module's deep-dive is its header comment or its package's `doc.go`, and a test that pins a
  decision cites it there, never in a list in a guide (D131).
- `make check-docs` keeps the docs honest: a cited path must exist.
  `.claude/agents/update-claude-md.md` is the doc-maintenance procedure.
