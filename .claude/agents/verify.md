---
name: verify
description: Run all project checks (lint, format, tests, build, cross-compile) — equivalent to `make verify` (`verify-fe verify-be`) — and stop on first failure. Use before committing or to confirm the project is clean.
---

Run all project checks — equivalent to `make verify` (`verify-fe verify-be`). Stop on first failure.

## Steps

1. Run `make verify-fe` and `make verify-be` **in parallel** (two separate shell sessions). Each runs its pipeline sequentially and stops on first failure.

If any step in either track fails, stop and report the failure clearly with the relevant output.

If both tracks pass, confirm that everything is clean in a single summary line.

## Known gap

`make verify` has no end-to-end layer. The static jsdom contract and stress layers were deleted with srr's static engine. The browser layer (`make test-browser`) is not in `make verify` either: since step 5e.1 its harness starts one `drr serve` per test file (`frontend/e2e/drr-serve.ts`), and CI runs it as the `browser` job beside `verify`, `race` and `coverage`. `make perf` (the read API's performance gate, step 3) is not part of `make verify` either: the integrator runs `make verify && make release-bins && make perf && make test-browser` before every merge, and reports any perf breach to the operator. Until the reader boots on the read API (step 5h) the browser layer covers its harness and the admin page only: when a change touches the reader UI or the service worker, say so in the summary.
