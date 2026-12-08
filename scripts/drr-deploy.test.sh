#!/usr/bin/env bash
#
# drr-deploy.test.sh — the binary deploy's own test: scripts/drr-deploy on the
# build box and drr-update's drr component on the host.
#
# Never a real host: ssh, scp, sudo, systemctl and curl are PATH shims over a
# throwaway directory. ssh runs its command locally, through a shell as sshd
# would; systemctl "runs" a copy of the installed binary; curl answers the two
# health routes as that copy, and only with a loopback Host header. The drr
# builds are stand-in scripts that print `drr version` and log the store
# commands they are given. The checkout is a tagged throwaway repo carrying the
# two scripts under test, so its `git describe` is known.
#
# Usage: scripts/drr-deploy.test.sh   (no arguments; exits non-zero when an
# assertion fails)

set -euo pipefail

here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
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

shims=$work/shims
export DRR_FAKE=$work/fake   # the shims' state: log, running, broken, migrate-fails, migrate-moves, ssh-down
mkdir -p "$shims"

cat > "$shims/ssh" <<'EOF'
#!/usr/bin/env bash
tty=
while [ $# -gt 0 ]; do
   case $1 in
   -t | -tt) tty=" -t"; shift ;;
   -o | -p | -i | -l | -F | -J) shift 2 ;;
   -*) shift ;;
   *) break ;;
   esac
done
host=$1
shift
[ ! -e "$DRR_FAKE/ssh-down" ] || exit 255   # the host stopped answering
# A transport failure (255) on the next N health calls, as a dropped connection gives.
if [ -s "$DRR_FAKE/ssh-drops" ] && [[ $* == *" health "* ]]; then
   n=$(<"$DRR_FAKE/ssh-drops")
   echo $((n - 1)) > "$DRR_FAKE/ssh-drops"
   [ "$n" -le 1 ] && rm -f "$DRR_FAKE/ssh-drops"
   exit 255
fi
echo "ssh$tty $host: $*" >> "$DRR_FAKE/log"
exec bash -c "$*"
EOF
cat > "$shims/scp" <<'EOF'
#!/usr/bin/env bash
args=()
for a; do case $a in -*) ;; *) args+=("$a") ;; esac; done
echo "scp ${args[*]}" >> "$DRR_FAKE/log"
cp "${args[0]#*:}" "${args[1]#*:}"
EOF
cat > "$shims/sudo" <<'EOF'
#!/usr/bin/env bash
echo "sudo $*" >> "$DRR_FAKE/log"
while [ $# -gt 0 ]; do
   case $1 in
   -u | -g) shift 2 ;;
   -n | -E | -H) shift ;;
   *) break ;;
   esac
done
exec "$@"
EOF
cat > "$shims/systemctl" <<'EOF'
#!/usr/bin/env bash
echo "systemctl $*" >> "$DRR_FAKE/log"
case $1 in
start | restart) cp "$DRR_FAKE_EXEC" "$DRR_FAKE/running" ;;
stop) rm -f "$DRR_FAKE/running" ;;
esac
EOF
cat > "$shims/curl" <<'EOF'
#!/usr/bin/env bash
url= out= host=
while [ $# -gt 0 ]; do
   case $1 in
   -o) out=$2; shift 2 ;;
   -H) case $2 in Host:\ localhost:*) host=1 ;; esac; shift 2 ;;
   -m | -w) shift 2 ;;
   http://*) url=$1; shift ;;
   *) shift ;;
   esac
done
echo "curl $url" >> "$DRR_FAKE/log"
[ -n "$host" ] || exit 22                       # drr refuses a non-loopback Host
[ -e "$DRR_FAKE/running" ] || exit 7            # nothing listening
v=$("$DRR_FAKE/running" version | sed -n 's/^Version: //p')
! grep -qxF "$v" "$DRR_FAKE/broken" 2>/dev/null || exit 7   # started, never listens
case $url in
*/api/overview) body="{\"feeds\":[{\"title\":\"a \\\"version\\\":\\\"x\\\" title\"}],\"version\":\"$v\"}" ;;
*/api/state) body='{"feeds":[]}' ;;
*) exit 22 ;;
esac
if [ -n "$out" ]; then printf '%s' "$body" > "$out"; else printf '%s' "$body"; fi
EOF
chmod +x "$shims"/*
export PATH=$shims:$PATH

mkdrr() {  # mkdrr <path> <version> [schema]: a stand-in drr build; no schema = one from before `drr version` printed it
   mkdir -p "$(dirname "$1")"
   sed -e "s/@VERSION@/$2/" -e "s/@SCHEMA@/${3:-}/" > "$1" <<'EOF'
#!/usr/bin/env bash
version='@VERSION@' schema='@SCHEMA@'
if [ "$1" = version ]; then
   echo "Version: $version"
   [ -z "$schema" ] || echo "Schema: $schema"
   exit 0
fi
[ "$1" = -o ] || exit 2
store=$2
shift 2
echo "drr $version: $*" >> "$DRR_FAKE/log"
case "$1 $2" in
"store backup") mkdir -p "${!#}" && cp "$store/drr.db" "${!#}/drr.db" ;;
"store dedup")   # a read: like every command but migrate, it opens only its own schema
   at=$(sed -n 's/^schema //p' "$store/drr.db")
   if [ "$at" != "${schema:-5}" ]; then
      echo "ERROR drr.db schema version mismatch: $store/drr.db is at version $at, newer than this drr (${schema:-5})" >&2
      exit 1
   fi
   echo 30 ;;
"store migrate")
   # Each step commits on its own: migrate-moves holds the schema the steps
   # that committed reached before one failed; migrate-drops-ssh, the session
   # dropping then (the host answers no more ssh).
   if [ -s "$DRR_FAKE/migrate-moves" ]; then
      echo "schema $(<"$DRR_FAKE/migrate-moves")" > "$store/drr.db"
      [ ! -e "$DRR_FAKE/migrate-drops-ssh" ] || touch "$DRR_FAKE/ssh-down"
   fi
   if [ -e "$DRR_FAKE/migrate-fails" ] || [ -s "$DRR_FAKE/migrate-moves" ]; then
      echo "migrate: article 7: unreadable body" >&2
      exit 1
   fi
   echo "schema $schema" > "$store/drr.db" ;;
*) exit 2 ;;
esac
EOF
   chmod 0755 "$1"
}
sha() { sha256sum < "$1" | cut -d' ' -f1; }
same() { [ "$(sha "$1")" = "$(sha "$2")" ]; }
logged() { grep -qF -- "$1" "$DRR_FAKE/log"; }
running() { [ "$("$DRR_FAKE/running" version | sed -n 's/^Version: //p')" = "$1" ]; }
before() {  # before <a> <b>: the first log line holding <a> comes before the first holding <b>
   local a b
   a=$(grep -nF -- "$1" "$DRR_FAKE/log" | head -1 | cut -d: -f1)
   b=$(grep -nF -- "$2" "$DRR_FAKE/log" | head -1 | cut -d: -f1)
   [ -n "$a" ] && [ -n "$b" ] && [ "$a" -lt "$b" ]
}
out=$work/out
err=$work/err

# ---- drr-update drr --from FILE (the host side) ----------------------------

update="$here/drr-update"
dp=$work/dprefix
export DRR_FAKE_EXEC=$dp/bin/drr DRR_HEALTH_TIMEOUT=1
up() {  # up <args...>: run drr-update against the fake prefix; rc in $rc
   rc=0
   : > "$DRR_FAKE/log"
   DRR_PREFIX=$dp "$update" "$@" >"$out" 2>"$err" || rc=$?
}

mkdir -p "$DRR_FAKE"
mkdrr "$dp/bin/drr" vA 5
touch -d '2 hours ago' "$dp/bin/drr"   # installed earlier: the oldest build kept
cp "$dp/bin/drr" "$DRR_FAKE/running"
for v in vB vC vD; do mkdrr "$work/builds/$v" "$v" 5; done
mkdrr "$work/builds/vE" vE 5
mkdrr "$work/builds/v6" v6 6
echo 'not a binary' > "$work/builds/junk"

up drr --from "$work/builds/vB"
check "update: exit 0" test "$rc" -eq 0
check "update: installs FILE" same "$dp/bin/drr" "$work/builds/vB"
check "update: keeps the replaced binary as drr.prev" grep -q "version='vA'" "$dp/bin/drr.prev"
check "update: keeps both builds by version" test -f "$dp/versions/vA" -a -f "$dp/versions/vB"
check "update: restarts the unit" logged "systemctl restart drr"
check "update: polls with a loopback Host" logged "curl http://127.0.0.1:8089/api/overview"
check "update: the unit runs FILE" running vB

up drr --from "$work/builds/vB"
check "update same build: exit 0" test "$rc" -eq 0
check "update same build: says so" grep -q "already" "$out"
check "update same build: no restart" test ! -s "$DRR_FAKE/log"

up drr --from "$work/builds/vC"
up drr --from "$work/builds/vD"
check "update keep-3: exit 0" test "$rc" -eq 0
check "update keep-3: three builds kept" test "$(find "$dp/versions" -type f | wc -l)" -eq 3
check "update keep-3: the oldest pruned" test ! -e "$dp/versions/vA"
check "update keep-3: the newest three" test -f "$dp/versions/vB" -a -f "$dp/versions/vC" -a -f "$dp/versions/vD"

up drr --from "$work/builds/v6"
check "update schema change: exit 1" test "$rc" -eq 1
check "update schema change: names both schemas" grep -q "schema 5 -> 6" "$err"
check "update schema change: points at drr-deploy" grep -q "drr-deploy" "$err"
check "update schema change: live binary untouched" same "$dp/bin/drr" "$work/builds/vD"
check "update schema change: no restart" test ! -s "$DRR_FAKE/log"

echo vE > "$DRR_FAKE/broken"
up drr --from "$work/builds/vE"
check "update failed health: exit 1" test "$rc" -eq 1
check "update failed health: says rolled back" grep -q "rolled back to vD" "$err"
check "update failed health: previous binary back" same "$dp/bin/drr" "$work/builds/vD"
check "update failed health: the unit runs it" running vD
check "update failed health: the failed build is not kept" test ! -e "$dp/versions/vE"
check "update failed health: restarted twice" test "$(grep -c 'systemctl restart' "$DRR_FAKE/log")" -eq 2
check "update failed health: the three kept builds stay" test "$(find "$dp/versions" -type f | wc -l)" -eq 3 -a -f "$dp/versions/vB"
# A by-hand rollback (docs/SELF-HOSTING.md, section 8) points --from at a kept
# build; when that build does not come up either, it stays kept.
echo vC > "$DRR_FAKE/broken"
up drr --from "$dp/versions/vC"
check "update kept build failed health: rolled back" grep -q "rolled back to vD" "$err"
check "update kept build failed health: the build it was pointed at stays" test -f "$dp/versions/vC"
rm -f "$DRR_FAKE/broken"

up drr --from "$work/builds/junk"
check "update not a drr: exit 1" test "$rc" -eq 1
check "update not a drr: says version fails" grep -q "fails 'version'" "$err"

up drr --from "$work/builds/missing"
check "update missing FILE: exit 1" test "$rc" -eq 1

up drr
check "update drr without --from: exit 1" test "$rc" -eq 1
check "update drr without --from: usage" grep -q "drr --from FILE" "$err"

up health vD
check "update health: exit 0 when the unit answers as VERSION" test "$rc" -eq 0
check "update health: polls the state route" logged "curl http://127.0.0.1:8089/api/state"
check "update health: installs and restarts nothing" bash -c "! grep -q systemctl '$DRR_FAKE/log'"
up health vC
check "update health other version: exit 1" test "$rc" -eq 1
check "update health other version: prints what it answered" test "$(cat "$out")" = vD
rm -f "$DRR_FAKE/running"
up health vD
check "update health unit down: exit 1" test "$rc" -eq 1
check "update health unit down: prints nothing answered" test "$(cat "$out")" = nothing
cp "$dp/bin/drr" "$DRR_FAKE/running"
up health
check "update health without VERSION: usage" grep -q "usage: drr-update health VERSION" "$err"

mkdrr "$dp/bin/drr" vOld
up drr --from "$work/builds/vB"
check "update from a schema-less binary: exit 1" test "$rc" -eq 1
check "update from a schema-less binary: points at drr-deploy" grep -q "drr-deploy" "$err"
check "update from a schema-less binary: untouched" grep -q "version='vOld'" "$dp/bin/drr"

# ---- scripts/drr-deploy <target> (the build box) ----------------------------

export GIT_AUTHOR_NAME=t GIT_AUTHOR_EMAIL=t@example.com GIT_COMMITTER_NAME=t GIT_COMMITTER_EMAIL=t@example.com
repo=$work/repo
mkdir -p "$repo/scripts"
cp "$here/drr-deploy" "$here/drr-update" "$repo/scripts/"
echo readme > "$repo/README"
echo node_modules/ > "$repo/.gitignore"
mkdir -p "$repo/backend"
echo 'package main' > "$repo/backend/main.go"
git -C "$repo" init -q -b main
git -C "$repo" add -A
git -C "$repo" commit -q -m init
git -C "$repo" tag v1
case $(uname -m) in x86_64) arch=amd64 ;; aarch64) arch=arm64 ;; *) echo "SKIP drr-deploy: arch $(uname -m)"; exit 0 ;; esac
artifact=$repo/dist/drr-linux-$arch

remote=$work/remote
prefix=$remote/opt/drr
store=$remote/srv/drr
export DRR_DEPLOY_PREFIX=$prefix DRR_DEPLOY_STORE=$store DRR_DEPLOY_BACKUPS=$remote/srv/drr-backup \
   DRR_DEPLOY_CONFIG=$remote/etc/drr/drr.yaml DRR_DEPLOY_TIMEOUT=1 DRR_FAKE_EXEC=$prefix/bin/drr
unset DRR_HEALTH_TIMEOUT
target=drr.example.com

host_at() {  # host_at <version> <schema>: a fresh target running that build on a store at that schema
   rm -rf "$remote" "$DRR_FAKE" "$work/tmp"
   mkdir -p "$DRR_FAKE" "$store" "$remote/srv/drr-backup" "$work/tmp"
   mkdrr "$prefix/bin/drr" "$1" "$2"
   echo "schema ${2:-5}" > "$store/drr.db"
   cp "$prefix/bin/drr" "$DRR_FAKE/running"
   cp "$prefix/bin/drr" "$work/live-before"
   : > "$DRR_FAKE/log"
}
deploy() {  # deploy [args...]: run the checkout's drr-deploy; rc in $rc
   rc=0
   TMPDIR=$work/tmp "$repo/scripts/drr-deploy" "$@" >"$out" 2>"$err" || rc=$?
}
untouched() {  # nothing on the target changed: its binary, its unit, its store
   same "$prefix/bin/drr" "$work/live-before" && ! logged systemctl && ! logged "store " && [ ! -e "$prefix/bin/drr.prev" ]
}
clean_stage() { [ -z "$(ls -A "$work/tmp")" ]; }

deploy
check "deploy without a target: exit 1" test "$rc" -eq 1
check "deploy without a target: usage" grep -q "usage" "$err"

host_at v0 5
mkdrr "$artifact" v0-1-gdeadbee 5
deploy "$target"
check "deploy stale artifact: exit 1" test "$rc" -eq 1
check "deploy stale artifact: names both versions" grep -q "v0-1-gdeadbee.*v1" "$err"
check "deploy stale artifact: target untouched" untouched
check "deploy stale artifact: staging removed" clean_stage

host_at v0 5
echo edit >> "$repo/README"
mkdrr "$artifact" v1-dirty 5
deploy "$target"
check "deploy dirty checkout: exit 1" test "$rc" -eq 1
check "deploy dirty checkout: says uncommitted" grep -q "uncommitted" "$err"
check "deploy dirty checkout: never reaches the target" test ! -s "$DRR_FAKE/log"
git -C "$repo" checkout -q README

# D228: --dirty ignores an untracked file, which a build
# compiles in all the same; an ignored one is no source and does not count.
host_at v0 5
mkdrr "$artifact" v1 5
echo 'package main' > "$repo/backend/foo.go"
deploy "$target"
check "deploy untracked source: exit 1" test "$rc" -eq 1
check "deploy untracked source: names the file" grep -q "untracked.*backend/foo.go" "$err"
check "deploy untracked source: never reaches the target" test ! -s "$DRR_FAKE/log"
# The Makefile's VERSION, which release-bins stamps, sees it too, so a build
# made while it was there is refused once it is gone.
stamp() {  # the VERSION the repository's Makefile gives the test checkout
   # shellcheck disable=SC2016 # $(VERSION) is make's to expand
   env -u MAKEFLAGS -u MFLAGS -u MAKELEVEL -u VERSION \
      make -s -C "$repo" -f "$here/../Makefile" --eval 'drr-test-version: ; @echo $(VERSION)' drr-test-version
}
check "Makefile VERSION: an untracked source adds -dirty" test "$(stamp)" = v1-dirty
mkdrr "$artifact" "$(stamp)" 5
rm -f "$repo/backend/foo.go"
check "Makefile VERSION: no untracked source, no -dirty" test "$(stamp)" = v1
deploy "$target"
check "deploy a build made beside a since-deleted untracked source: exit 1" test "$rc" -eq 1
check "deploy a build made beside a since-deleted untracked source: target untouched" untouched
host_at v0 5
mkdrr "$artifact" v1 5
mkdir -p "$repo/frontend/node_modules"
echo x > "$repo/frontend/node_modules/x.js"
deploy "$target"
check "deploy ignored file under frontend: exit 0" test "$rc" -eq 0
check "deploy ignored file under frontend: the unit runs v1" running v1
rm -rf "$repo/frontend"

host_at v0 5
rm -f "$artifact"
deploy "$target"
check "deploy no artifact: exit 1" test "$rc" -eq 1
check "deploy no artifact: points at release-bins" grep -q "make release-bins" "$err"
check "deploy no artifact: target untouched" untouched

host_at v0 5
mkdrr "$artifact" v1 5
deploy "$target"
check "deploy same schema: exit 0" test "$rc" -eq 0
check "deploy same schema: installs the artifact" same "$prefix/bin/drr" "$artifact"
check "deploy same schema: drr.prev is the old binary" same "$prefix/bin/drr.prev" "$work/live-before"
check "deploy same schema: builds kept by version" test -f "$prefix/versions/v0" -a -f "$prefix/versions/v1"
check "deploy same schema: via the checkout's drr-update" logged "drr-update drr --from"
check "deploy same schema: restart, no stop" bash -c "grep -q 'systemctl restart drr' '$DRR_FAKE/log' && ! grep -q 'systemctl stop' '$DRR_FAKE/log'"
check "deploy same schema: no backup or migrate" test -z "$(grep 'store ' "$DRR_FAKE/log")"
check "deploy same schema: the unit runs v1" running v1
check "deploy same schema: the target is the argument" logged "ssh $target:"
check "deploy same schema: staging removed" clean_stage

: > "$DRR_FAKE/log"
deploy "$target"
check "deploy again: exit 0" test "$rc" -eq 0
check "deploy again: already deployed" grep -q "already runs v1" "$out"
check "deploy again: no restart, no artifact copy" bash -c "! grep -qE 'systemctl|^scp .*drr-linux' '$DRR_FAKE/log'"
check "deploy again: health through the staged drr-update" logged "drr-update health v1"
check "deploy again: staging removed" clean_stage

# A dropped ssh during the poll is retried, not a failed deploy.
host_at v0 5
mkdrr "$artifact" v1 5
echo 2 > "$DRR_FAKE/ssh-drops"
DRR_DEPLOY_TIMEOUT=10 deploy "$target"
check "deploy dropped ssh in the poll: exit 0" test "$rc" -eq 0
check "deploy dropped ssh in the poll: both drops were hit, then it answered" bash -c "[ ! -e '$DRR_FAKE/ssh-drops' ] && grep -q 'drr-update.* health v1' '$DRR_FAKE/log'"
check "deploy dropped ssh in the poll: the unit runs v1" running v1
check "deploy dropped ssh in the poll: no rollback" bash -c "! grep -q 'rolled back' '$err'"

host_at v0 5
mkdrr "$artifact" v1 5
echo v1 > "$DRR_FAKE/broken"
deploy "$target"
check "deploy failed health: exit 1" test "$rc" -eq 1
check "deploy failed health: rolled back" grep -q "rolled back to v0" "$err"
check "deploy failed health: the old binary is back" same "$prefix/bin/drr" "$work/live-before"
check "deploy failed health: the unit runs v0" running v0

# The target's unit never answers as the artifact and no rollback exists
# (the binary is already there): drr-update's health says what it saw.
host_at v1 5
mkdrr "$artifact" v1 5
rm -f "$DRR_FAKE/running"
deploy "$target"
check "deploy already-deployed, unit down: exit 1" test "$rc" -eq 1
check "deploy already-deployed, unit down: the exact line" grep -qxF "drr-deploy: drr on $target answers as nothing, not v1, after 1s" "$err"
check "deploy already-deployed, unit down: points at the journal" grep -q "journalctl -u drr" "$err"

host_at v0 5
mkdrr "$artifact" v1 6
deploy "$target"
check "deploy schema bump: exit 0" test "$rc" -eq 0
check "deploy schema bump: backup with the running binary" logged "drr v0: store backup --assets $remote/srv/drr-backup/"
check "deploy schema bump: the backup holds the old store" grep -qx "schema 5" "$(find "$remote/srv/drr-backup" -name drr.db)"
check "deploy schema bump: backup before stop" before "store backup" "systemctl stop drr"
check "deploy schema bump: stop before migrate" before "systemctl stop drr" "store migrate"
check "deploy schema bump: migrate with the new binary" logged "drr v1: store migrate"
check "deploy schema bump: migrate over ssh -t" grep -q "^ssh -t $target: .*store migrate" "$DRR_FAKE/log"
check "deploy schema bump: migrate before start" before "store migrate" "systemctl start drr"
check "deploy schema bump: the store migrated" grep -qx "schema 6" "$store/drr.db"
check "deploy schema bump: installs the artifact" same "$prefix/bin/drr" "$artifact"
check "deploy schema bump: drr.prev is the old binary" same "$prefix/bin/drr.prev" "$work/live-before"
check "deploy schema bump: the unit runs v1" running v1
check "deploy schema bump: staging removed" clean_stage

host_at v0 ''
mkdrr "$artifact" v1 5
deploy "$target"
check "deploy from a schema-less binary: exit 0" test "$rc" -eq 0
check "deploy from a schema-less binary: takes the migration path" bash -c "grep -q 'drr v0: store backup' '$DRR_FAKE/log' && grep -q 'drr v1: store migrate' '$DRR_FAKE/log'"
check "deploy from a schema-less binary: the unit runs v1" running v1

host_at v0 5
mkdrr "$artifact" v1 6
touch "$DRR_FAKE/migrate-fails"
deploy "$target"
check "deploy refused migration: exit 1" test "$rc" -eq 1
check "deploy refused migration: says so" grep -q "store migrate refused" "$err"
check "deploy refused migration: the old binary is back" same "$prefix/bin/drr" "$work/live-before"
check "deploy refused migration: the unit runs v0" running v0
check "deploy refused migration: the store unchanged" grep -qx "schema 5" "$store/drr.db"
check "deploy refused migration: the previous binary was asked first" before "drr v0: store dedup" "systemctl start drr"
check "deploy refused migration: names the backup" grep -q "backup is $remote/srv/drr-backup/.*-pre-v1" "$err"

# D229: each migration step commits on its own, so a
# failed migrate can leave the store past what the previous binary opens:
# putting it back would crash-loop the unit. The new binary stays, the unit
# stays stopped, and the message says what to run and names the backup.
host_at v0 13
mkdrr "$artifact" v1 15
echo 14 > "$DRR_FAKE/migrate-moves"
deploy "$target"
check "deploy partial migration: exit 1" test "$rc" -eq 1
check "deploy partial migration: the previous binary was asked" logged "drr v0: store dedup"
check "deploy partial migration: says why, in its words" grep -q "v0 no longer opens the store (.*is at version 14, newer than this drr (13))" "$err"
check "deploy partial migration: the new binary stays" same "$prefix/bin/drr" "$artifact"
check "deploy partial migration: drr.prev is the old binary" same "$prefix/bin/drr.prev" "$work/live-before"
check "deploy partial migration: the unit stays stopped" bash -c "[ ! -e '$DRR_FAKE/running' ] && ! grep -q 'systemctl start' '$DRR_FAKE/log'"
check "deploy partial migration: the store as the migrate left it" grep -qx "schema 14" "$store/drr.db"
check "deploy partial migration: says what to run" grep -qF "sudo -u drr env DRR_CONFIG=$remote/etc/drr/drr.yaml $prefix/bin/drr -o $store store migrate && sudo systemctl start drr" "$err"
check "deploy partial migration: names the backup" grep -q "the backup $remote/srv/drr-backup/.*-pre-v1 and $prefix/bin/drr.prev" "$err"
check "deploy partial migration: staging removed" clean_stage

# The session drops in the migrate, and the host answers no more: nothing can
# be asked, so nothing more is changed, and the message holds either way.
host_at v0 13
mkdrr "$artifact" v1 15
echo 14 > "$DRR_FAKE/migrate-moves"
touch "$DRR_FAKE/migrate-drops-ssh"
deploy "$target"
check "deploy migration lost with the host: exit 1" test "$rc" -eq 1
check "deploy migration lost with the host: says it cannot tell" grep -q "does not answer over ssh" "$err"
check "deploy migration lost with the host: the new binary stays" same "$prefix/bin/drr" "$artifact"
check "deploy migration lost with the host: says what to run" grep -qF "$prefix/bin/drr -o $store store migrate && sudo systemctl start drr" "$err"
check "deploy migration lost with the host: names the backup" grep -q "the backup $remote/srv/drr-backup/.*-pre-v1" "$err"

host_at v0 6
mkdrr "$artifact" v1 5
deploy "$target"
check "deploy lower schema: exit 1" test "$rc" -eq 1
check "deploy lower schema: says no way down" grep -q "schema 6" "$err"
check "deploy lower schema: target untouched" untouched
check "deploy lower schema: staging removed" clean_stage

# D198: with no release tag (v[0-9]*) the description is the bare short sha, a
# milestone tag never names the build, and deploy compares the same pattern.
repo=$work/repo-untagged
mkdir -p "$repo/scripts"
cp "$here/drr-deploy" "$here/drr-update" "$repo/scripts/"
git -C "$repo" init -q -b main
git -C "$repo" add -A
git -C "$repo" commit -q -m init
git -C "$repo" tag milestone-1
artifact=$repo/dist/drr-linux-$arch
sha_id=$(git -C "$repo" rev-parse --short HEAD)
host_at v0 5
mkdrr "$artifact" "$sha_id" 5
deploy "$target"
check "deploy untagged checkout: exit 0" test "$rc" -eq 0
check "deploy untagged checkout: the unit runs the bare sha" running "$sha_id"
host_at v0 5
mkdrr "$artifact" "milestone-1" 5
deploy "$target"
check "deploy untagged checkout: a milestone-named build is refused" test "$rc" -eq 1

if [ "$fails" -ne 0 ]; then
   echo "$fails assertion(s) failed" >&2
   exit 1
fi
