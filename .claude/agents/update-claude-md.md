---
name: update-claude-md
description: "Update the CLAUDE.md files (and the docs and .claude/agents/ definitions that embed the same facts) to reflect the current state of the codebase. Use after code changes to prevent documentation drift: architecture, commands, key patterns, package structure, dependencies, or build processes. Should be used proactively after significant code modifications."
model: sonnet
color: pink
---

Update the project's documentation to reflect the current state of the codebase. The documents:

- **Root `CLAUDE.md`** — the whole system: the commands, the merge gate, the data dir, the API's
  shape, the conventions, and where everything else is documented.
- **`backend/CLAUDE.md`** — the Go side: packages, the main package by concern, the invariants an
  edit must preserve, configuration, tests. Its companion `backend/docs/ARCHITECTURE.md` holds the
  `mod/` and `ingest/` catalogs and the asset uploader.
- **`frontend/CLAUDE.md`** — the reader: the client core, the surfaces, how reading works, the
  service worker, tests. Its companion `frontend/docs/ARCHITECTURE.md` holds the deep-dives of the
  layout, gesture, formatting and reactive modules.
- **The READMEs** (`README.md`, `backend/README.md`, `frontend/README.md`, `frontend/e2e/README.md`)
  and **`docs/SELF-HOSTING.md`** — the user- and operator-facing docs.
- **`docs/DRR-DESIGN.md`** is the design record. It was amended in place for D74 (§2.3, §3, §4.1, §6, §8)
  and D75 (§2.3, §2.4, §3.3–§3.5, §8); later departures go to the local decision log
  (`docs/superpowers/plans/00-decisions.md`) unless a ruling says to amend.

## Process

1. Read the CLAUDE.md files and the companion of the half that changed.
2. Read the source that changed, and glob for files the docs do not mention:
   `backend/*.go`, `backend/*/*.go`, `frontend/src/js/*.ts`, `frontend/src/js/*/*.ts`.
3. Compare each section against the code and fix stale content.
4. Sweep `.claude/agents/*.md` for the same drift: agent definitions embed facts (file names,
   symbols, test patterns) that rot like the docs do. Prefer symbolic references over pinned line
   numbers and inventories.
5. Run `make check-docs`: it fails on a cited path that does not exist, on srr's spelling of
   drr's commands and config, and on srr's static-engine terms described as drr's.

## Rules

- Keep descriptions concise and factual; match the existing terse style.
- Only modify sections that are actually wrong or incomplete; preserve structure and headings.
- Do not copy a table the code owns (the model atoms' owners are `model.test.ts`'s `OWNERS`, the
  wire types are `backend/api_dto.go`): point at it.
- Do not add speculative content — only document what you can verify in code.
- No production hostnames or domains in any tracked file: `example.com` placeholders only.
