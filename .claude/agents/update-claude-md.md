---
name: update-claude-md
description: "Update the CLAUDE.md files (and the docs and .claude/agents/ definitions that embed the same facts) to reflect the current state of the codebase. Use after code changes to prevent documentation drift: architecture, commands, key patterns, package structure, dependencies, or build processes. Should be used proactively after significant code modifications."
model: sonnet
color: pink
---

Update the project's documentation to reflect the current state of the codebase. The documents:

- **Root `CLAUDE.md`** — the whole system: the commands, the merge gate, the data dir, the API's
  shape, the conventions, and where everything else is documented.
- **`backend/CLAUDE.md`** — the Go side: the commands, the packages and the main package by file,
  the invariants an edit must preserve, configuration, where the tests are and their rules. The
  packages' tours are their doc comments (`backend/doc.go`, `backend/engine/doc.go`,
  `backend/mod/doc.go`); the companion `backend/docs/ARCHITECTURE.md` holds the `mod/` and
  `ingest/` catalogs and the asset uploader.
- **`frontend/CLAUDE.md`** — the reader: the commands, the file map, the rules, the tests. Each
  module's header comment is its deep-dive; the companion `frontend/docs/ARCHITECTURE.md` holds the
  layout, gesture, sanitizer, reactive, dialog and management sections.
- **The READMEs** (`README.md`, `backend/README.md`, `frontend/README.md`, `frontend/e2e/README.md`)
  and **`docs/SELF-HOSTING.md`** — the user- and operator-facing docs.
- **`docs/DRR-DESIGN.md`** is the design record, frozen as the October 2026 record (D131): it
  is never amended. A departure goes to the maintainer's private decision log, which is not in the
  repository and lives only in the maintainer's main checkout
  (`docs/superpowers/plans/00-decisions.md` there; the root `CLAUDE.md` says how a worktree reads
  it), and only the integrator (the maintainer, or the maintainer's session, that lands a change on
  `main`) writes it, numbering each decision at landing. Where the design and the code disagree,
  the code, its tests and the CLAUDE.md files are the current truth.

## Process

1. Read the CLAUDE.md files and the companion of the half that changed.
2. Read the source that changed, and glob for files the docs do not mention:
   `backend/*.go`, `backend/*/*.go`, `frontend/src/js/*.ts`, `frontend/src/js/*/*.ts`.
3. Compare each section against the code and fix stale content.
4. Sweep `.claude/agents/*.md` for the same drift: agent definitions embed facts (file names,
   symbols, test patterns) that rot like the docs do. Prefer symbolic references over pinned line
   numbers and inventories.
5. Move what a guide should not hold: a test inventory or a module's deep-dive goes into the
   module's header comment or its package's `doc.go`, and a pinning test cites its decision where
   it is defined (`git grep -nw D<n>` finds it), so a decision touches the code and at most one
   guide.
6. Run `make check-docs`: it fails on a cited path that does not exist.

## Rules

- Keep descriptions concise and factual; match the existing terse style.
- Only modify sections that are actually wrong or incomplete; preserve structure and headings.
- Do not copy a table the code owns (the model atoms' owners are `model.test.ts`'s `OWNERS`, the
  wire types are `backend/api_dto.go`): point at it.
- Do not add speculative content — only document what you can verify in code.
- In the maintainer's sessions, a decision made in the change is cited `DNEW-<ID>` until the
  integrator numbers it at landing; an outside contribution cites no id and describes the decision
  in its pull request. The maintainer's checkout is the one where the private decision log exists;
  the root `CLAUDE.md` gives the command. Never pick a `D<n>` yourself.
- No production hostnames or domains in any tracked file: `example.com` placeholders only.
