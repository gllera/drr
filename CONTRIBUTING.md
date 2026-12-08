# Contributing

drr is a monorepo: `backend/` (the Go binary: the fetch pipeline, the SQLite store, the APIs,
the CLI) and `frontend/` (TypeScript: the reader, with its Settings page, embedded in the binary).

The CLAUDE.md files are the code maps, for people as well as coding agents: the commands, the file
maps and the invariants a change must keep. Start at [`CLAUDE.md`](CLAUDE.md), then
[`backend/CLAUDE.md`](backend/CLAUDE.md) or [`frontend/CLAUDE.md`](frontend/CLAUDE.md) for the half
you change.

## What you need

- Linux, GNU make and bash; Go 1.21 or later (it fetches the toolchain `backend/go.mod` names) and
  Node 26 or later with npm. [`backend/README.md`](backend/README.md) has the build.
- For `make verify`: [golangci-lint](https://golangci-lint.run/) at the version in
  `.golangci-version`, and [`uv`](https://docs.astral.sh/uv/), which one of the script tests runs.
- For `make test-browser`: the Chrome that `npm ci` downloads for Puppeteer.

## Before you open a change

```bash
make verify          # lint, format, typecheck, unit tests, builds, the API contract suite, the docs gate
make test-browser    # the browser suite: the built reader against a real drr serve
make perf            # the read API's performance gate (Linux; pins four cores)
make gate            # verify, the browser and race suites in parallel, then perf when backend/,
                     # scripts/, the Makefile or go.* changed since main (PERF=1 forces it)
```

`make perf` runs on no shared runner: it builds two stores of a million articles each under
`~/.cache/drr-perf` (tens of GB, and a long first run) and measures on four quiet pinned cores, so a
contributor is not expected to run it. `make gate PERF=0` is the rest of the merge gate in one
command.

- The read API's wire types are generated, never hand-mirrored: change the Go declarations in
  `backend/api_dto.go` (the wire types) or `backend/config_schema.go` (the configuration editor's
  schema) and run `make generate`; `make verify` fails if `frontend/src/js/format.gen.ts` or
  `frontend/src/js/config-schema.gen.ts` is stale.
- [`docs/DRR-DESIGN.md`](docs/DRR-DESIGN.md) is the design record, frozen in October 2026: read its
  storage engine (§3) and API (§4) sections before touching the write path, a query or a route.
  "Spec §n" in the docs and in code comments is its section n, unless it follows a feature's
  `D<n>`, when it names that feature's own design.
- A `D<n>` in the docs and in code comments names an entry of the maintainer's decision log; an
  `RDR-<n>`, a `SEC<n>` or another review id a finding of an earlier review; and a step or feature
  design (`step-5 design §8.5`, `the categories design`) or a path under `docs/superpowers/` one of
  the maintainer's planning documents. None of these records is part of the repository. The
  sentence that cites one states the rule, so you do not need the record to follow it; the
  maintainer numbers a change's decisions when it lands.
- Commit messages follow the conventional-prefix style in `git log`.

## Sending a change

1. Fork the repository and branch from `main`.
2. Make the change with its tests, and run `make verify` and `make test-browser` (or
   `make gate PERF=0`, which runs both and the race suite).
3. Push the branch to your fork and open a pull request against `main`. Describe what the change
   does and why, and any decision it makes, without numbering it (no new `D<n>` or `DNEW-…` id).
   CI runs `make verify`, the browser suite and the race suite on every pull request.
4. The maintainer runs the full gate and lands the change on `main`, and may squash or reword
   commits to fit the history.

Questions and ideas: open an issue.

## Scope

Bug reports and focused fixes are welcome. For a schema, API or architecture change, open an issue
first: the store carries invariants (permanent ids, the append protocol, the counters) that a change
must not break, and the design explains why.

A vulnerability is not a public issue: [`SECURITY.md`](SECURITY.md) says how to report one.
