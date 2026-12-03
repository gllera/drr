#!/usr/bin/env bash
#
# drr-update.test.sh — drr-update's own test (the toolbox component).
#
# Builds a bare toolbox repo and a prefix on a throwaway directory and runs
# drr-update against them with no network: DRR_TOOLBOX_REPO is a file:// URL
# and DRR_UV the machine's uv. The webify and uv downloads go through a stub
# curl that serves fixtures from a directory (no network).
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
# toolbox ref pin (D197): the pinned tag is checked out, not main's head
git -C "$wc" tag pin1
git -C "$wc" push -q origin pin1
printf '#!/bin/sh\necho gamma\n' > "$wc/bin/gamma"
chmod +x "$wc/bin/gamma"
git -C "$wc" add -A
git -C "$wc" commit -q -m "add gamma"
git -C "$wc" push -q origin HEAD:main
pinned=$work/pinned
rc=0
DRR_PREFIX=$pinned DRR_TOOLBOX_REF=pin1 "$script" toolbox >/dev/null 2>&1 || rc=$?
check "pin exit 0" test "$rc" -eq 0
check "pin checks out the tag" test "$(git -C "$pinned/toolbox" rev-parse HEAD)" = "$(git -C "$wc" rev-parse pin1)"
check "pin leaves gamma out" test ! -e "$pinned/bin/gamma" -a ! -L "$pinned/bin/gamma"
rc=0
DRR_PREFIX=$pinned DRR_TOOLBOX_REF=pin1 "$script" toolbox >/dev/null 2>&1 || rc=$?
check "pin rerun on a detached clone exit 0" test "$rc" -eq 0
rc=0
DRR_PREFIX=$pinned DRR_TOOLBOX_REF=no-such-ref "$script" toolbox >/dev/null 2>"$err" || rc=$?
check "bad ref exit 1" test "$rc" -eq 1
check "bad ref is named" grep -q "no-such-ref" "$err"
rc=0
DRR_PREFIX=$pinned "$script" toolbox >/dev/null 2>&1 || rc=$?
check "unpinned follows main again" test "$rc" -eq 0 -a "$(git -C "$pinned/toolbox" rev-parse HEAD)" = "$(git -C "$wc" rev-parse HEAD)"
check "unpinned links gamma" test "$(readlink "$pinned/bin/gamma")" = "$pinned/toolbox/bin/gamma"

# release downloads: a stub curl serves fixtures, stub id/runuser record the probe's user
case "$(uname -m)" in
   x86_64)  arch=amd64; triple=x86_64-unknown-linux-gnu ;;
   aarch64) arch=arm64; triple=aarch64-unknown-linux-gnu ;;
   *)       echo "drr-update.test.sh: unsupported arch '$(uname -m)'" >&2; exit 1 ;;
esac
fixt=$work/fixt stubs=$work/stubs rel=$work/rel
mkdir -p "$fixt" "$stubs" "$rel/webify" "$rel/uv-$triple"
cat > "$stubs/curl" <<'STUB'
#!/usr/bin/env bash
# Serves $FIXT/<basename of the URL>; 404 when absent. /releases/latest resolves to tag vTEST.
out= wfmt= url=
while [ $# -gt 0 ]; do
   case "$1" in
      -o) out=$2; shift ;;
      -w) wfmt=$2; shift ;;
      http*) url=$1 ;;
   esac
   shift
done
case "$url" in
   */releases/latest) printf '%s' "${url%/latest}/tag/vTEST"; exit 0 ;;
esac
f=$FIXT/${url##*/}
if [ -f "$f" ]; then
   cp "$f" "$out"
   [ -z "$wfmt" ] || printf 200
else
   [ -n "$wfmt" ] || exit 22
   : > "$out"
   printf 404
fi
STUB
cat > "$stubs/id" <<'STUB'
#!/bin/sh
[ "$1" = -u ] && [ $# -eq 1 ] && { echo 0; exit 0; }
exec /usr/bin/id "$@"
STUB
cat > "$stubs/runuser" <<'STUB'
#!/bin/sh
# runuser -u USER -- CMD...: records USER, runs CMD
[ "$1" = -u ] && [ "$3" = -- ] || exit 2
echo "$2" >> "$RUNUSER_LOG"
shift 3
exec "$@"
STUB
chmod +x "$stubs/curl" "$stubs/id" "$stubs/runuser"
printf '#!/bin/sh\necho webify new\n' > "$rel/webify/webify"
printf '#!/bin/sh\necho uv 9\n' > "$rel/uv-$triple/uv"
chmod +x "$rel/webify/webify" "$rel/uv-$triple/uv"
tar -C "$rel/webify" -czf "$fixt/webify-linux-$arch.tar.gz" webify
tar -C "$rel" -czf "$fixt/uv-$triple.tar.gz" "uv-$triple"
good=$(sha256sum < "$fixt/uv-$triple.tar.gz" | cut -d' ' -f1)
rel_prefix=$work/relprefix
mkdir -p "$rel_prefix/bin"
printf '#!/bin/sh\necho old\n' > "$rel_prefix/bin/uv"
printf '#!/bin/sh\necho old\n' > "$rel_prefix/bin/webify"
chmod +x "$rel_prefix/bin/uv" "$rel_prefix/bin/webify"
export FIXT=$fixt RUNUSER_LOG=$work/runuser.log
: > "$RUNUSER_LOG"
upd() { PATH=$stubs:$PATH DRR_PREFIX=$rel_prefix "$script" "$@"; }

# uv: a mismatching checksum refuses and leaves the old binary
echo "$(printf '0%.0s' $(seq 64))  uv-$triple.tar.gz" > "$fixt/uv-$triple.tar.gz.sha256"
rc=0
upd uv >/dev/null 2>"$err" || rc=$?
check "uv mismatch exit 1" test "$rc" -eq 1
check "uv mismatch says so" grep -q "does not match" "$err"
check "uv mismatch keeps the old binary" test "$("$rel_prefix/bin/uv")" = old

# uv: no checksum published is refused (it always publishes one)
rm "$fixt/uv-$triple.tar.gz.sha256"
rc=0
upd uv >/dev/null 2>"$err" || rc=$?
check "uv without checksum exit 1" test "$rc" -eq 1
check "uv without checksum keeps the old binary" test "$("$rel_prefix/bin/uv")" = old

# uv: a matching checksum installs, and the probe ran as the service user
echo "$good  uv-$triple.tar.gz" > "$fixt/uv-$triple.tar.gz.sha256"
rc=0
upd uv >"$work/out" 2>&1 || rc=$?
check "uv match exit 0" test "$rc" -eq 0
check "uv match installs" test "$("$rel_prefix/bin/uv")" = "uv 9"
check "uv probe ran as drr" grep -qx drr "$RUNUSER_LOG"
: > "$RUNUSER_LOG"
rc=0
DRR_SERVICE_USER=svc upd uv >/dev/null 2>&1 || rc=$?
check "service user is configurable" grep -qx svc "$RUNUSER_LOG"

# webify: no checksum published installs, and says so
rc=0
upd webify >"$work/out" 2>&1 || rc=$?
check "webify unverified exit 0" test "$rc" -eq 0
check "webify unverified is announced" grep -q "UNVERIFIED" "$work/out"
check "webify unverified installs" test "$("$rel_prefix/bin/webify")" = "webify new"

# webify: a published checksum is enforced
printf '#!/bin/sh\necho old\n' > "$rel_prefix/bin/webify"
echo "$(printf 'f%.0s' $(seq 64))  webify-linux-$arch.tar.gz" > "$fixt/webify-linux-$arch.tar.gz.sha256"
rc=0
upd webify >/dev/null 2>"$err" || rc=$?
check "webify mismatch exit 1" test "$rc" -eq 1
check "webify mismatch keeps the old binary" test "$("$rel_prefix/bin/webify")" = old
echo "$(sha256sum < "$fixt/webify-linux-$arch.tar.gz" | cut -d' ' -f1)  webify-linux-$arch.tar.gz" > "$fixt/webify-linux-$arch.tar.gz.sha256"
rc=0
upd webify >"$work/out" 2>&1 || rc=$?
check "webify match exit 0" test "$rc" -eq 0
check "webify match is verified" grep -q "sha256 verified" "$work/out"

if [ "$fails" -ne 0 ]; then
   echo "$fails assertion(s) failed" >&2
   exit 1
fi
