#!/usr/bin/env bash
#
# drr-update.test.sh — drr-update's own test (the toolbox component).
#
# Builds a bare toolbox repo and a prefix on a throwaway directory and runs
# drr-update against them with no network: DRR_TOOLBOX_REPO is a file:// URL
# and DRR_UV the machine's uv. webify and uv downloads are not exercised.
#
# Usage: scripts/drr-update.test.sh   (no arguments; exits non-zero when an
# assertion fails)

set -euo pipefail

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
script="$here/drr-update"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

fails=0
check() {  # check <name> <command...>: PASS when the command succeeds
   local name=$1
   shift
   if "$@" >/dev/null 2>&1; then
      echo "PASS $name"
   else
      echo "FAIL $name"
      fails=$((fails + 1))
   fi
}

prefix=$work/prefix
bare=$work/toolbox.git
wc=$work/wc
export GIT_AUTHOR_NAME=t GIT_AUTHOR_EMAIL=t@example.com GIT_COMMITTER_NAME=t GIT_COMMITTER_EMAIL=t@example.com
export DRR_PREFIX=$prefix DRR_TOOLBOX_REPO=file://$bare DRR_UV
if ! DRR_UV=$(command -v uv); then
   echo "drr-update.test.sh: uv is not on PATH; install it (https://docs.astral.sh/uv/) and rerun" >&2
   exit 1
fi

git init -q --bare -b main "$bare"
git clone -q "$bare" "$wc" 2>/dev/null
mkdir "$wc/bin"
cat > "$wc/pyproject.toml" <<'PY'
[project]
name = "t"
version = "0"
requires-python = ">=3.9"
dependencies = []
PY
printf '#!/bin/sh\necho alpha\n' > "$wc/bin/alpha"
printf '#!/bin/sh\necho beta\n' > "$wc/bin/beta"
chmod +x "$wc/bin/alpha" "$wc/bin/beta"
(cd "$wc" && "$DRR_UV" lock -q)
git -C "$wc" add -A
git -C "$wc" commit -q -m init
git -C "$wc" push -q origin HEAD:main

mkdir -p "$prefix/bin"
echo drr > "$prefix/bin/drr"
ln -s /bin/true "$prefix/bin/foreign"

tb=$prefix/toolbox/bin
lnk() { [ -L "$prefix/bin/$1" ] && [ "$(readlink "$prefix/bin/$1")" = "$tb/$1" ]; }

# run 1
check "run1 exit 0" "$script" toolbox
check "run1 alpha linked" lnk alpha
check "run1 beta linked" lnk beta
check "run1 drr still a regular file" test -f "$prefix/bin/drr" -a ! -L "$prefix/bin/drr"
check "run1 foreign untouched" test "$(readlink "$prefix/bin/foreign")" = /bin/true

# run 2: nothing in bin/ may change
sleep 1
stamp=$work/stamp
touch "$stamp"
sleep 1
check "run2 exit 0" "$script" toolbox
check "run2 idempotent" test -z "$(find "$prefix/bin" -newer "$stamp")"

# run 3: a commit deleting beta
git -C "$wc" rm -q bin/beta
git -C "$wc" commit -q -m "drop beta"
git -C "$wc" push -q origin HEAD:main
check "run3 exit 0" "$script" toolbox
check "run3 beta gone" test ! -e "$prefix/bin/beta" -a ! -L "$prefix/bin/beta"
check "run3 alpha intact" lnk alpha
check "run3 drr intact" test -f "$prefix/bin/drr" -a ! -L "$prefix/bin/drr"
check "run3 foreign intact" test "$(readlink "$prefix/bin/foreign")" = /bin/true

# run 4: a regular file where a link would go
rm -f "$prefix/bin/alpha"
echo mine > "$prefix/bin/alpha"
err=$work/err
rc=0
"$script" toolbox >/dev/null 2>"$err" || rc=$?
check "run4 exit 0" test "$rc" -eq 0
check "run4 warns NOT linking alpha" grep -q "NOT linking alpha" "$err"
check "run4 file untouched" test "$(cat "$prefix/bin/alpha")" = mine -a ! -L "$prefix/bin/alpha"

# unknown component
rc=0
"$script" bogus >/dev/null 2>"$err" || rc=$?
check "bogus exit 1" test "$rc" -eq 1
check "bogus says unknown component" grep -q "unknown component" "$err"

# fresh prefix, toolbox with no uv anywhere: refused with a pointer
rc=0
DRR_PREFIX=$work/fresh DRR_UV=$work/fresh/bin/uv "$script" toolbox >/dev/null 2>"$err" || rc=$?
check "no-uv toolbox exit 1" test "$rc" -eq 1
check "no-uv toolbox names uv" grep -q "no uv at" "$err"
if [ "$fails" -ne 0 ]; then
   echo "$fails assertion(s) failed" >&2
   exit 1
fi
