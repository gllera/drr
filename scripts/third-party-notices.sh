#!/usr/bin/env bash
# third-party-notices.sh OUT
#
# Writes the licence texts a drr binary must be distributed with: Go's own
# (the runtime and standard library are linked in), every Go module the binary
# links on any release platform, and the Feather icons and the libyaml scanner
# port the embedded reader carries. `make release-bins` runs it, so the file
# ships beside the binaries.
#
# A module's texts are the LICENSE*, COPYING*, NOTICE* and UNLICENSE* files at
# its root. A module version that ships none (its licence was added upstream
# after the tag) takes them from licenses/modules/<module path>/ instead, and
# one with neither fails the run: a new dependency is not released unlicensed.
set -euo pipefail

out=${1:?usage: third-party-notices.sh OUT}
root=$(cd "$(dirname "$0")/.." && pwd)
case $out in /*) ;; *) out=$PWD/$out ;; esac

# The release platforms: the Makefile's PLATFORMS when it runs this.
platforms=${PLATFORMS:-linux/amd64 linux/arm64 darwin/amd64 darwin/arm64}

# Path, version and directory of every linked module, the union over the
# release platforms (a module can be linked on one and not on another).
mods=$(
   cd "$root/backend"
   for p in $platforms; do
      CGO_ENABLED=0 GOOS=${p%/*} GOARCH=${p#*/} go list -deps \
         -f '{{with .Module}}{{if not .Main}}{{.Path}} {{.Version}} {{.Dir}}{{end}}{{end}}' .
   done | LC_ALL=C sort -u
)
if [ -z "$mods" ]; then
   echo "third-party-notices: go list named no module" >&2
   exit 1
fi

# The licence files at the root of a directory, one per line, sorted.
texts() {
   find "$1" -maxdepth 1 -type f \
      \( -iname 'licen[sc]e*' -o -iname 'copying*' -o -iname 'notice*' -o -iname 'unlicense*' \) | LC_ALL=C sort
}

section() {
   printf '\n%s\n' "$1"
   printf '%s\n\n' "$1" | sed 's/./=/g'
}

tmp=$(mktemp)
trap 'rm -f "$tmp"' EXIT
missing=0
{
   echo "drr: third-party notices"
   echo
   echo "drr is distributed under the MIT licence (LICENSE in its repository). Its"
   echo "binaries also contain the software below, each under its own licence."

   section "Go (the runtime and the standard library)"
   goroot=$(cd "$root/backend" && go env GOROOT)
   if [ -f "$goroot/LICENSE" ]; then
      cat "$goroot/LICENSE"
   else
      echo "BSD 3-Clause; the text is at https://go.dev/LICENSE"
   fi

   section "Feather icons (in the embedded reader)"
   cat "$root/licenses/feather-icons.txt"

   section "libyaml (ported into the embedded reader)"
   cat "$root/licenses/libyaml.txt"

   while read -r path version dir; do
      files=$(texts "$dir")
      if [ -z "$files" ] && [ -d "$root/licenses/modules/$path" ]; then
         files=$(texts "$root/licenses/modules/$path")
      fi
      if [ -z "$files" ]; then
         echo "third-party-notices: $path $version ships no licence file; add its text under licenses/modules/$path/" >&2
         missing=1
         continue
      fi
      section "$path $version"
      while read -r f; do
         printf -- '--- %s ---\n\n' "$(basename "$f")"
         cat "$f"
         echo
      done <<<"$files"
   done <<<"$mods"
} >"$tmp"
if [ "$missing" -ne 0 ]; then
   exit 1
fi

mkdir -p "$(dirname "$out")"
mv "$tmp" "$out"
trap - EXIT
chmod 0644 "$out"
echo "third-party-notices: $(wc -l <<<"$mods") modules -> ${out#"$root"/}"
