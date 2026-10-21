#!/usr/bin/env bash
#
# check-docs.sh — the docs gate (spec §8's docs and tooling reset).
#
# drr inherited srr's documentation, most of which described srr's static
# engine. Step 6 deleted that and rewrote the rest; this gate keeps what is
# left citing what exists:
#
#   path: every repo path a checked markdown file cites exists in the work
#      tree, or is a gitignored build output (backend/webui/dist/, say). Not
#      under docs/ or .claude/: both are gitignored apart from their published
#      files, so a path there must exist (a deleted spec or agent does not),
#      except the local planning docs under docs/superpowers/, which a guide
#      may cite though a worktree never has them. A cited path is a relative
#      markdown link; a backticked path under backend/, frontend/, scripts/,
#      docs/, .claude/ or .github/, read from the repo root; or a backticked
#      file name with a source extension (.ts, .mjs, .js, .go, .json, .css,
#      .html, .sh) under no such root, the way a guide names a module
#      (`nav.ts`, `src/js/nav.ts`, `browser/kit.ts`): that one must be the
#      tail of some file's path, and a ./ or ../ name resolves against the
#      doc's own directory. Not names: an absolute path (`/admin.html`,
#      `/srv/drr/x.json`: a URL or a host path), a suffix pattern (`_test.go`,
#      `.e2e.test.ts`), and the bare names in the OTHER_PROJECT docs, which
#      describe another project's files.
#
# Until D118 it also refused the names of the documents step 6 deleted,
# srr's spelling of drr's commands and config, and srr's static-engine terms
# on a line that does not name srr. With srr retired and its importer
# deleted, those guarded nothing that still exists.
#
# "Files" are the work tree's tracked and untracked-but-not-ignored files, so
# a task's gate sees what it is about to commit. "Checked markdown" is every
# such *.md except docs/DRR-DESIGN.md, the design record, which cites srr's
# files and the build's history on purpose.
#
# Usage: scripts/check-docs.sh [repo root]   (default: this script's repo)
# Exit 0 clean; 1 with each finding printed as `<doc>:<line>: path: <cited
# path>`; 2 when the root is not a git work tree.

set -uo pipefail

root=${1:-$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)}
if ! git -C "$root" rev-parse --is-inside-work-tree >/dev/null 2>&1; then
   echo "check-docs: $root is not a git work tree" >&2
   exit 2
fi

PATHROOT='^(backend|frontend|scripts|docs|\.claude|\.github)/'
SRCEXT='\.(ts|mjs|js|go|json|css|html|sh)$'
# Docs that describe another project's files by bare name: .design-sync is the
# recipe for the Claude Design project's bundle (ds-bundle/, built and uploaded
# elsewhere). The gate still checks their repo paths and links.
OTHER_PROJECT=(.design-sync/)

exclude=(':(exclude)docs/DRR-DESIGN.md')

found=0
report() { # report <path:line> <rule> <text>
   printf '%s: %s: %s\n' "$1" "$2" "$3"
   found=1
}

# The work tree's files (tracked, or new and not ignored, so a task's gate
# sees what it is about to commit) and every directory that holds one: what a
# cited path may name. suffix holds every proper tail of a file's path
# (frontend/src/js/nav.ts gives src/js/nav.ts, js/nav.ts and nav.ts): what a
# module name a guide cites without its root may name.
declare -A tracked=() suffix=()
while IFS= read -r f; do
   [[ -e $root/$f ]] || continue
   tracked[$f]=1
   s=$f
   while [[ $s == */* ]]; do
      s=${s#*/}
      suffix[$s]=1
   done
   d=$f
   while [[ $d == */* ]]; do
      d=${d%/*}
      [[ -n ${tracked[$d]:-} ]] && break
      tracked[$d]=1
   done
done < <(git -C "$root" ls-files --cached --others --exclude-standard)

exists() { # exists <repo-relative path>
   [[ -n ${tracked[$1]:-} ]] && return 0
   case $1 in
      # The local planning docs (the decision log, plans, maps): git-ignored
      # working material a guide may cite, though a worktree never has it.
      docs/superpowers | docs/superpowers/*) return 0 ;;
      # docs/ and .claude/ are git-ignored apart from their published files,
      # so the ignore rule below would accept any name there, a deleted spec
      # or agent included: a path under them must be in the work tree.
      docs/* | .claude/*) return 1 ;;
   esac
   # A build output is usually absent from a fresh tree, so git cannot tell a
   # directory pattern (`/backend/webui/dist/`) applies: ask with a slash too.
   git -C "$root" check-ignore -q --no-index -- "$1" || git -C "$root" check-ignore -q --no-index -- "$1/"
}

# --- the checked markdown's cited paths ----------------------------------------
while IFS= read -r md; do
   file="$root/$md"
   # Backticked repo paths and module names, then relative markdown links.
   dir=$(dirname "$md")
   names=1
   for p in "${OTHER_PROJECT[@]}"; do
      [[ $md == "$p"* ]] && names=0
   done
   while IFS= read -r hit; do
      n=${hit%%:*}
      tok=${hit#*:}
      tok=${tok#\`}
      tok=${tok%\`}
      [[ $tok =~ [[:space:]\<\>\*\{\}\$] ]] && continue
      [[ $tok =~ ^(.*):[0-9]+(-[0-9]+)?$ ]] && tok=${BASH_REMATCH[1]}
      tok=${tok%/}
      if [[ $tok =~ $PATHROOT ]]; then
         exists "$tok" || report "$md:$n" path "$tok"
      elif [[ $names == 1 && $tok =~ $SRCEXT && ! $tok =~ ^[a-z]+: && $tok != /* ]]; then
         if [[ $tok == ./* || $tok == ../* ]]; then
            exists "$(realpath -m --relative-to="$root" "$root/$dir/$tok")" || report "$md:$n" path "$tok"
         elif [[ $tok == [._]* ]]; then
            continue # a suffix pattern (`_test.go`, `.ts`), not a name
         elif [[ -z ${tracked[$tok]:-} && -z ${suffix[$tok]:-} ]]; then
            report "$md:$n" path "$tok"
         fi
      fi
   done < <(grep -noE '`[^`]+`' "$file")
   while IFS= read -r hit; do
      n=${hit%%:*}
      link=${hit#*:}
      link=${link#](}
      link=${link%)}
      link=${link%%#*}
      [[ -z $link || $link =~ ^[a-z]+: || $link == /* ]] && continue
      target=$(realpath -m --relative-to="$root" "$root/$dir/$link")
      exists "$target" || report "$md:$n" path "$link"
   done < <(grep -noE '\]\([^)]+\)' "$file")
done < <(git -C "$root" ls-files --cached --others --exclude-standard --deduplicate -- '*.md' "${exclude[@]}" | while IFS= read -r f; do [[ -e $root/$f ]] && printf '%s\n' "$f"; done)

if [ "$found" = 0 ]; then
   echo "check-docs: ok"
fi
exit "$found"
