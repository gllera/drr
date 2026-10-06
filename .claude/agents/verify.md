---
name: verify
description: Run all project checks (lint, format, typecheck, tests, builds, the docs gate, cross-compile) — equivalent to `make verify` (`verify-fe verify-be`) — and stop on first failure. Use before committing or to confirm the project is clean.
---

Run all project checks — equivalent to `make verify` (`verify-fe verify-be`). Stop on first failure.

## Steps

1. Run `make verify-fe` and `make verify-be` **in parallel** (two separate shell sessions). Each runs its pipeline sequentially and stops on first failure.

If any step in either track fails, stop and report the failure clearly with the relevant output.

If both tracks pass, confirm that everything is clean in a single summary line.

## Beyond `make verify`

The merge gate is `make verify && make release-bins && make perf && make test-browser`; the integrator runs it before every merge to `main`. `make test-browser` drives the built reader in headless Chrome against one real `drr serve` per test file (`frontend/e2e/drr-serve.ts`); CI runs it as the `browser` job beside `verify`, `race` and `coverage`. `make perf` is the read API's performance gate on four pinned cores: a breach goes to the operator, never worked around. When asked only to verify, say in the summary which of these two you did not run.
