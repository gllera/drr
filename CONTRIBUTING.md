# Contributing

drr is a monorepo: `backend/` (the Go binary: the fetch pipeline, the SQLite store, the APIs,
the CLI) and `frontend/` (TypeScript: the reader, its management dialogs included, embedded in the binary).

## Before you open a change

```bash
make verify          # lint, format, typecheck, unit tests, builds, the API contract suite, the docs gate
make test-browser    # the browser suite: the built reader against a real drr serve
make perf            # the read API's performance gate (Linux; pins four cores)
make gate            # verify, the browser and race suites in parallel, then perf when backend/,
                     # scripts/, the Makefile or go.* changed since main (PERF=1 forces it)
```

- The read API's wire types are generated, never hand-mirrored: change the Go declarations in
  `backend/api_dto.go` and run `make generate`; `make verify` fails if
  `frontend/src/js/format.gen.ts` is stale.
- [`docs/DRR-DESIGN.md`](docs/DRR-DESIGN.md) is the design record, frozen in October 2026: read its
  storage engine (§3) and API (§4) sections before touching the write path, a query or a route.
- Commit messages follow the conventional-prefix style in `git log`.

## Scope

Bug reports and focused fixes are welcome. For a schema, API or architecture change, open an issue
first: the store carries invariants (permanent ids, the append protocol, the counters) that a change
must not break, and the design explains why.
