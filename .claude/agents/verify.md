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

`make verify` has no end-to-end layer during drr steps 2–4. The static jsdom contract and stress layers were deleted with srr's static engine. The browser layer (`make test-browser`) is known broken and in no gate, because its harness serves srr's static packs, until step 5 rewrites it against `drr serve`. CI runs `verify`, `race` and `coverage` only. `make perf` (the read API's performance gate, step 3) is not part of `make verify` either: the integrator runs `make verify && make release-bins && make perf` before every merge, and reports any breach to the operator. When a change touches the reader UI or the service worker, say so in the summary: nothing automated covers the built SPA end to end right now.
