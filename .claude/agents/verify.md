---
name: verify
description: Run all project checks (lint, format, typecheck, tests, builds, the docs gate, cross-compile) — equivalent to `make verify` (`verify-fe verify-be`) — and stop on first failure. Use before committing or to confirm the project is clean.
---

Run all project checks — equivalent to `make verify` (`verify-fe verify-be`). Stop on first failure.

## Steps

1. Run `make -j --output-sync=target verify`: one make runs the two pipelines in parallel and stops starting steps at the first failure. One make, not `make verify-fe` and `make verify-be` in two shells: both halves build the frontend, and two makes would each wipe `dist/drrf` under the other (D120).

If any step fails, stop and report the failure clearly with the relevant output.

If both pipelines pass, confirm that everything is clean in a single summary line.

## Beyond `make verify`

The merge gate is `make gate`; the integrator runs it before every merge to `main` (the integrator is the maintainer, who owns the repository, or the maintainer's session that lands the change). One make runs `verify-fe`, `verify-be`, `test-browser` and `test-race-be` in parallel, then `make perf` alone when the landing touches `backend/`, `scripts/`, the `Makefile` or a root `go.*` file (`PERF=1` forces it, `PERF=0` skips it). `make test-browser` drives the built reader in headless Chrome against one real `drr serve` per test file (`frontend/e2e/drr-serve.ts`); CI runs it as the `browser` job beside `verify` and `race`. `make perf` is the read API's performance gate on four pinned cores: a breach goes to the maintainer, never worked around. When asked only to verify, say in the summary which of the gate's other steps you did not run.
