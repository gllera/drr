---
name: test
description: Write or update tests for either half of the monorepo — frontend vitest suites (frontend/src/js/*.test.ts), the browser suite (frontend/e2e/browser/*.e2e.test.ts) or backend Go tests (backend/**/*_test.go). Use when asked to add tests, fix tests, or create test files.
---

Write or update tests following the established patterns of whichever half you are testing. Do NOT
rely on a memorized inventory of test files — the suite grows constantly. Discover it fresh:

- Frontend: `ls frontend/src/js/*.test.ts frontend/src/js/*/*.test.ts`
- Backend: `ls backend/*_test.go backend/*/*_test.go`

## Before writing any tests

1. Find the test file closest to what you are testing (same module, or the nearest sibling) and
   read it in full — it is the authoritative pattern, not this document.
2. Read the source file being tested to understand every code path.
3. Read the module's header comment (for a Go package, its `doc.go`), its line in the file map
   and the invariants of `frontend/CLAUDE.md` or `backend/CLAUDE.md`, and the matching
   `frontend/docs/ARCHITECTURE.md` or `backend/docs/ARCHITECTURE.md` section when it has one.
4. A test that pins a decision cites it (`D<n>`, or in the maintainer's sessions `DNEW-<ID>`
   before landing) in its comment or its file's header, never in a list in a guide:
   `git grep -nw D<n>` is how its pins are found. The maintainer's checkout is the one where the
   private decision log exists; the root `CLAUDE.md` gives the command. In an outside contribution a new decision has no
   id yet: describe it in the pull request, and the maintainer numbers it at landing.

## Frontend conventions

- vitest with jsdom (`make test-fe`, or `npx vitest run src/js/<module>.test.ts` inside
  `frontend/`). A pure suite starts with `// @vitest-environment node`.
- Prettier: 3-space indent, no semicolons, 120 columns. `describe` groups related tests; `it`
  descriptions are lowercase, concise and behavioral.
- **Talk to the fake server, not to mocks of the core.** `src/js/testkit/fake-server.ts`
  implements the read API (spec §4.2) over a plain slice, with fault injection; nav, list, data,
  outbox and readstate suites run the real transport (`api.ts`) over its `fetch`. The fake is
  pinned to the backend's real handlers by `fake-server.vectors.test.ts`, so never patch it to make
  a test pass: if it disagrees with the backend, the vectors test says where.
- **The reactive model**: after `vi.resetModules()`, import `./model` and `./signals` with
  `await import(...)` in the SAME registry as the module under test; a static
  `import * as model` then names another instance. Seed state through `model.<atom>.set(...)`.
  `model.test.ts` fails on any atom written outside its owner.
- Ids are never tested for truthiness: id 0 is the first article and the first feed. Fixtures use
  `*.example` hosts.
- Hash checks: spy on `history.pushState`/`replaceState`.

## Backend conventions

- `make test-be` (on tmpfs, D116), or inside `backend/`: `go test ./...`,
  `go test -run TestName ./engine`. An engine test of about 0.1 s or more calls `t.Parallel`
  unless it swaps a seam (`engine/testutil_test.go` lists them).
- Table-driven tests with `t.Run`; helpers call `t.Helper()`; `t.TempDir()` and `t.Cleanup()` for
  temp state; `t.Errorf` for soft failures, `t.Fatalf` for hard stops; messages read
  `"got X, want Y"`.
- No mocking frameworks and no I/O seam: a real SQLite database in a temp data dir, real files,
  real subprocesses; a failure is a real condition (a chmod'd shard dir, a deferred foreign key
  that fails the COMMIT). In package `main`, `testGlobals(t, Globals{…})` and `setupTestDB(t)`
  (`testhelpers_test.go`) give each test its own data dir; `seam_test.go` holds the store-touching
  helpers (`openDB`/`reopenDB`'s snapshot, `editFeed`, `putArticles`, `holdStoreLock`).
- Engine tests use `engine/testutil_test.go` (`openT`, `phase`, `recountSQL`, `requireClean`). A new
  statement needs its plan case (`EXPLAIN QUERY PLAN`, `plan_test.go`), and a new query or mark
  belongs in the brute-force oracle (`oracle_test.go`), not only in hand-picked cases.
- The read API's contract cases go in `serve_contract_test.go`; `cmd_serve_test.go`'s attack
  corpus stays byte-identical. A wire change re-runs
  `go test -run TestAPIVectors -update-api-vectors` and reviews the diff of
  `backend/testdata/api-vectors.json`.

## Browser conventions

- `make test-browser` builds `dist/drr` and runs `frontend/e2e/browser/*.e2e.test.ts`: one
  `startDrr()` per file (`frontend/e2e/drr-serve.ts`), CLI writes through `d.drr(...)`.
- Faults and "offline" go through the proxy (`d.proxy.fail`, `hold`, `down`), never through
  Puppeteer's request interception or `setOfflineMode`: the service worker's requests never reach
  the page's interceptor. Call `d.proxy.reset()` in `afterEach` when a file arms faults.
- Assert marks on the server (`kit.ts`: `api(d)`, `waitFlag`), not only in the DOM, and open pages
  with `kit.ts`'s `openPage`, whose `close()` drains the outbox before the next case.
  `frontend/e2e/README.md` is the layer's guide.

## Adding tests

- **Existing file**: add `describe`/`it` blocks or table rows within its structure, reusing its
  factories and helpers.
- **New module**: frontend — `<module>.test.ts` beside it; backend — `<module>_test.go` in the same
  package.
- Run the relevant command and confirm everything passes before reporting done.
