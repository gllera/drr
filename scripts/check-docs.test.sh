#!/usr/bin/env bash
#
# check-docs.test.sh — the docs gate's own test.
#
# check-docs.sh is a gate, and a gate that cannot fail is worse than no gate:
# it would report "ok" over docs that cite deleted files. Each kind of cited
# path gets a case that must FAIL and a case that must PASS, on a throwaway
# git repository, plus the design record's exemption, srr's names as prose
# (D118) and the usage error.
#
# Usage: scripts/check-docs.test.sh   (no arguments; exits non-zero when a
# case fails, printing what it expected)

set -euo pipefail

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
script="$here/check-docs.sh"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

fails=0

# repo <file>=<content>... : a fresh git repository holding those files,
# all tracked except what .gitignore (when given) ignores.
# untracked <file>=<content> : one more file, left untracked.
repo() {
   rm -rf "$work/r"
   mkdir -p "$work/r"
   git -C "$work/r" init -q
   for spec in "$@"; do
      f=${spec%%=*}
      mkdir -p "$work/r/$(dirname "$f")"
      printf '%s\n' "${spec#*=}" > "$work/r/$f"
   done
   git -C "$work/r" add -A
}

untracked() {
   f=${1%%=*}
   mkdir -p "$work/r/$(dirname "$f")"
   printf '%s\n' "${1#*=}" > "$work/r/$f"
}

run() { # run [env assignments...] : sets $out and $rc
   set +e
   out=$(env "$@" "$script" "$work/r" 2>&1)
   rc=$?
   set -e
}

check() { # check <name> <want-rc> [<substring the output must contain>]
   local name=$1 want=$2 needle=${3:-}
   if [ "$rc" != "$want" ]; then
      echo "FAIL: $name — exit $rc, want $want"
      echo "$out" | sed 's/^/    /'
      fails=$((fails + 1))
      return
   fi
   if [ -n "$needle" ] && ! grep -qF -- "$needle" <<< "$out"; then
      echo "FAIL: $name — output does not mention '$needle'"
      echo "$out" | sed 's/^/    /'
      fails=$((fails + 1))
      return
   fi
   echo "ok: $name"
}

# --- a clean tree passes ------------------------------------------------------
repo 'backend/a.go=package a' 'docs/guide.md=See `backend/a.go` and [a](../backend/a.go).'
run
check "a clean tree passes" 0 "check-docs: ok"

# --- cited paths -----------------------------------------------------------------
repo 'backend/a.go=package a' 'docs/guide.md=See `backend/gone.go`.'
run
check "a backticked path that is not tracked fails" 1 "docs/guide.md:1: path: backend/gone.go"

repo 'backend/a.go=package a' 'docs/guide.md=See `backend/a.go:12`, `backend/a.go:3-9` and the `backend/` package.'
run
check "line suffixes and directories resolve" 0 "check-docs: ok"

repo '.gitignore=/backend/webui/dist/' 'backend/webui/fs.go=package webui' 'docs/guide.md=The build writes `backend/webui/dist/`.'
run
check "a gitignored build output may be cited" 0 "check-docs: ok"

# docs/ and .claude/ are gitignored apart from their published files (drr's
# own ignore shape), so an ignored path there is no build output: a deleted
# spec or agent must still be reported, by backticked path and by link.
repo '.gitignore=/docs/*
!/docs/DRR-DESIGN.md
/.claude/' 'docs/DRR-DESIGN.md=the design' 'backend/a.go=package a' \
   'backend/guide.md=See `docs/GONE.md`, `.claude/agents/gone.md` and [x](../docs/GONE.md).
The design is `docs/DRR-DESIGN.md`; the agent is `.claude/agents/kept.md`.'
untracked '.claude/agents/kept.md=an agent'
git -C "$work/r" add -f .claude/agents/kept.md
run
check "an ignored path under docs/ or .claude/ must exist" 1 "backend/guide.md:1: path: docs/GONE.md"
for want in "backend/guide.md:1: path: .claude/agents/gone.md" "backend/guide.md:1: path: ../docs/GONE.md"; do
   if ! grep -qF "$want" <<< "$out"; then
      echo "FAIL: the deleted spec or agent is not reported as $want"
      echo "$out" | sed 's/^/    /'
      fails=$((fails + 1))
   fi
done
if grep -q 'backend/guide.md:2:' <<< "$out"; then
   echo "FAIL: a published doc or a tracked agent was reported"
   echo "$out" | sed 's/^/    /'
   fails=$((fails + 1))
fi

# The one ignored place a guide may cite: the local planning docs, which a
# worktree never has.
repo '.gitignore=/docs/*
!/docs/DRR-DESIGN.md
/.claude/' 'backend/guide.md=The decision log is `docs/superpowers/plans/x.md`, under `docs/superpowers/`.'
run
check "the local planning docs may be cited" 0 "check-docs: ok"

repo 'docs/guide.md=Patterns such as `backend/*_test.go` and `frontend/src/js/<module>.ts` are not paths.'
run
check "globs and placeholders are not checked" 0 "check-docs: ok"

# A guide names a module the way its readers do: bare (`lane.ts`), from the
# guide's own directory (`src/js/nav/lane.ts`), or by any tail of its path.
# Each must still be the tail of some file's path; a ./ or ../ name resolves
# against the guide's directory, strictly.
repo 'frontend/src/js/nav/lane.ts=export {}' 'frontend/e2e/browser/kit.ts=export {}' 'backend/a.go=package a' \
   'frontend/CLAUDE.md=`lane.ts`, `nav/lane.ts`, `src/js/nav/lane.ts:4`, `e2e/browser/kit.ts`, `./src/js/nav/lane.ts`, `a.go`, `../backend/a.go`.
Not module names: `*.e2e.test.ts`, `sw.<hash>.js`, `.ts` files, `_test.go`, `/admin.html`, `/srv/drr/x.json`, `https://example.com/x.js`.' \
   '.design-sync/NOTES.md=The bundle is `tokens/tokens.css` and `components.css`, built from `frontend/src/js/nav/lane.ts`.'
run
check "module names that are a file's tail resolve" 0 "check-docs: ok"

repo 'frontend/src/js/nav/lane.ts=export {}' \
   'frontend/CLAUDE.md=`mounts-gone.ts` and `src/js/nope.ts`.
`e2e/browser/nope.e2e.test.ts` and `./src/js/lane.ts`.' \
   '.design-sync/NOTES.md=Built from `frontend/src/gone.css`.'
run
check "a module name no file's path ends in fails" 1 "frontend/CLAUDE.md:1: path: mounts-gone.ts"
for want in "frontend/CLAUDE.md:1: path: src/js/nope.ts" "frontend/CLAUDE.md:2: path: e2e/browser/nope.e2e.test.ts" \
   "frontend/CLAUDE.md:2: path: ./src/js/lane.ts" ".design-sync/NOTES.md:1: path: frontend/src/gone.css"; do
   if ! grep -qF "$want" <<< "$out"; then
      echo "FAIL: the dead module name is not reported as $want"
      echo "$out" | sed 's/^/    /'
      fails=$((fails + 1))
   fi
done

repo 'backend/a.go=package a' 'docs/guide.md=[ok](../backend/a.go#L3) [gone](missing.md) [web](https://example.com/x) [anchor](#top)'
run
check "a relative link to nothing fails" 1 "docs/guide.md:1: path: missing.md"
if grep -qE 'a\.go|example\.com|#top' <<< "$out"; then
   echo "FAIL: only the dead link is reported"
   echo "$out" | sed 's/^/    /'
   fails=$((fails + 1))
fi

# A task's gate runs before its commit: a new file it cites, and a new doc it
# writes, count as they stand in the work tree. A deleted file does not.
repo 'docs/old.md=old'
untracked 'scripts/new.sh=#!/bin/sh'
untracked 'docs/guide.md=See `scripts/new.sh` and `docs/old.md`.'
rm "$work/r/docs/old.md"
run
check "untracked files count, deleted ones do not" 1 "docs/guide.md:1: path: docs/old.md"
if grep -q 'scripts/new.sh' <<< "$out"; then
   echo "FAIL: an untracked file a doc cites was reported missing"
   fails=$((fails + 1))
fi

# The design record cites srr's files and the build's history on purpose.
repo 'backend/a.go=package a' 'docs/DRR-DESIGN.md=srr kept its decoders in `backend/internal/srrimport/`.'
run
check "the design record is not checked" 0 "check-docs: ok"

# --- srr's names are prose ---------------------------------------------------------
# srr, its static engine and the importer are gone (D118): a guide that spells
# an srr command, names a static-engine file or a document step 6 deleted, without
# citing it as a path, is not the gate's business.
repo 'docs/guide.md=Start it with `srr serve`, as docs/MANIFEST-SPEC.md says.
The root `db.gz` names the manifest.'
run
check "srr's names and terms are prose" 0 "check-docs: ok"

# --- usage -----------------------------------------------------------------------
rm -rf "$work/r" && mkdir -p "$work/r"
run
check "a directory that is not a git work tree exits 2" 2 "not a git work tree"

if [ "$fails" != 0 ]; then
   echo "check-docs.test.sh: $fails case(s) failed"
   exit 1
fi
echo "check-docs.test.sh: all cases passed"
