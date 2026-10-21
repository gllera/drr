# CLAUDE.md

## Project

**drr** — a self-hosted RSS reader with a server-read API. One Go binary fetches feeds through a
configurable processing pipeline into a local data dir (one SQLite database for config, metadata,
read state and the article bodies, each body one gzip member in its own `bodies` row; the self-hosted media
beside it) and serves the reader, its read and admin APIs and the media from that dir, behind
an authenticating reverse proxy. Read state lives on the server and is shared by every device.

- **`backend/`** — the Go module `drr`: the fetch pipeline, the store, the HTTP routes, the CLI and
  the MCP tools. Guide: [`backend/CLAUDE.md`](backend/CLAUDE.md).
- **`frontend/`** — the reader, its management dialogs included (TypeScript, Parcel, plain CSS,
  zero runtime dependencies), embedded in the binary. Guide: [`frontend/CLAUDE.md`](frontend/CLAUDE.md).

drr is a hard fork of srr, a static RSS reader, taken at the tag `drr-fork-point`; srr's static
engine and its documents are in the history at that tag, and `drr import srr`, which built drr's
first store from srr's, at the tag `drr-import-srr-final` (retired, D118). The design is
[`docs/DRR-DESIGN.md`](docs/DRR-DESIGN.md). The implementation decisions that refine it (D1–D96
and the per-step ratifications) and the step plans are local, git-ignored working material under
`docs/superpowers/`; where the decision log and the design disagree, the decision log is the later
word.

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
| `make dev-fe [DRR_DATA=<dir>]` | Parcel's dev server, proxying `/api/` and `/assets/` to a `drr serve` |
| `make generate` / `make generate-check` | Rewrite / freshness-check `frontend/src/js/format.gen.ts` from `backend/api_dto.go` |
| `make check-docs` | The docs gate (`scripts/check-docs.sh`, with its own test first) |
| `make design-fixture` / `make design` / `make design-shots` | The design harness (`frontend/CLAUDE.md`) |
| `make test-race-be` | `-race -shuffle=on`: a lane of `make gate`, outside `make verify` (`backend/CLAUDE.md`) |
| `make fuzz-be`, `make bench-be` | Outside every gate (`backend/CLAUDE.md`) |
| `make release VERSION=…` / `make release-bins` | The cross-compile (linux, darwin; amd64, arm64) |

**The merge gate** is `make gate` (D120): one make runs `verify-fe`, `verify-be`, `test-browser`
and `test-race-be` in parallel, then `make perf` alone, and only when the landing's commits
(`git diff --name-only $(git merge-base HEAD main)..HEAD`) touch `backend/`, `scripts/`, the
`Makefile` or a root `go.*` file (D121); `PERF=1` forces perf, `PERF=0` skips it. It is
local: the integrator runs it before every merge to `main` (sessions never push, so no CI runs
it; see Conventions). A `make perf`
breach goes to the operator, never worked around (D61). `make perf`'s search rows warn instead of
failing: informational by the operator's decision (D77 (4)) until the store passes ~500k articles.

## The system in one page

- **One process.** `drr serve` (default `127.0.0.1:8089`) is the whole runtime: the reader at `/`
  (feed management is its own dialogs; there is no admin page), the read and admin APIs under
  `/api/`, the media under `/assets/`, and with `--interval` the fetch loop. The CLI and `drr mcp` (stdio) open the same data dir;
  SQLite's write lock is the only writer exclusion. With `--mcp-token-file`, `serve` also answers the MCP
  tools at `/mcp`, behind a bearer token drr checks itself (D91).
- **The data dir** (`-o`, default `/srv/drr`): `drr.db` and `assets/<2hex>/<16hex><ext>`. An
  article is one `articles` row whose body is its gzip member, one row of `bodies` (schema 4, D77); its id is permanent and never reused,
  and id 0 is valid. Spec §3 is the storage engine.
- **The read API** (spec §4): `GET /api/state` (feeds, counts, watch rules, `instance`, `gen`,
  `rgen`), `GET /api/list` (a lane's page, by `before=`/`after=`/`at=`, or the saved set;
  a search is an ordered lane of the same pages, D88), `GET /api/article/{id}` (the row's member, gzip passed through; 410 once gone),
  `POST /api/read`, `/api/read/lane`, `/api/saved`. Its wire types are `backend/api_dto.go`,
  generated into `frontend/src/js/format.gen.ts`; the frontend's fake server is pinned to the real
  handlers by `backend/testdata/api-vectors.json`.
- **The security baseline** (spec §2.6): a loopback `Host` on every route, `fetch()`-only `/api/*`,
  no side effect on a GET, strict CSPs and headers set by drr itself, `/assets/*` sandboxed with a
  fixed type table, and the reader's rule for article URLs that resolve to its own origin. Over
  HTTP (`/api/*`, `/mcp`) a write or a probe may only name a shell command the store already holds;
  only the CLI and stdio `drr mcp` add one (D114).
  Authentication is the reverse proxy's ([`docs/SELF-HOSTING.md`](docs/SELF-HOSTING.md)).

## Conventions

- Configuration inputs are `DRR_*`; the names drr *exports* keep srr's spelling: `SRR_ASSET_DIR`
  for external pipe steps, `SRR_NOTIFY_*` for the notify hook, and secret names inside `secrets:`
  scopes (D24).
- No production hostnames or domains in tracked content, commit messages or fixtures:
  `example.com` placeholders only (D40).
- Commits: conventional subjects (`feat(backend): …`, `fix: …`, `test(frontend): …`), on local
  `main` only. Never push: drr's `origin` on GitHub is the operator's to push to, and sessions
  never do (it lags local `main`).
- Ids are never tested for truthiness, in Go or TypeScript (D5, D42).
- `make check-docs` keeps the docs honest: a cited path must exist.
  `.claude/agents/update-claude-md.md` is the doc-maintenance procedure.
