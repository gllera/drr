#!/usr/bin/env bash
# Fixture (b), the small store (step-4 design §7.3), scripted with the tagged
# srr CLI. No network and no HTTP server: every feed ingests through ingest.sh
# (srr's external-ingest protocol). Not deterministic: srr stamps fetched_at
# with the clock, so regenerating it means re-recording the importer's golden
# dump. Usage: small.sh <srr-binary> <scripts/srr-fixtures dir> <out-store>
set -euo pipefail
[ $# -eq 3 ] || {
	echo "usage: small.sh <srr-binary> <fixtures-dir> <out-store>" >&2
	exit 2
}
srr=$1 fx=$2 D=$3
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
# An empty inline config and a private cache: no operator configuration
# (store aliases, secret scopes) can reach the fixture.
export SRR_CONFIG_INLINE='{}' SRR_CACHE_DIR="$work/cache" FIXTURE_DIR="$fx"
unset FIXTURE_RECORD
rm -rf "$D"
mkdir -p "$D"
run() { "$srr" -o "$D" "$@"; }

run store dedup --days 45                  # store dd != the built-in 30, so its import is visible
run watch set early 'title=/alpha/i'       # wf[early] = 0
run recipe set clip -p '#sanitize' --secrets demo
# The literal $FIXTURE_DIR (single quotes): srr runs the command through
# /bin/sh, which expands it at fetch time, so no local path lands in config.gz.
ING='sh "$FIXTURE_DIR/ingest.sh"'
run feed add -t 'Feed A' -u https://feeds.example.com/a -g news -i "$ING" --dedup-days 7 --dedup-title
run feed add -t 'Feed B' -u https://feeds.example.com/b -g news -r clip -i "$ING" -p '#default' -p '#minify' --secrets other -e 365
run feed add -t 'Feed C' -u https://feeds.example.org/c -i "$ING"
FIXTURE_ROUND=1 run fetch
run watch set late 'content=/beta/'        # mid-history: wf[late] = 5
FIXTURE_ROUND=2 run fetch --max-deltas 0   # consolidates: data/ gets a tail
run --force feed rm 2                      # a removed feed; srr's guard wants the global --force
FIXTURE_ROUND=3 run fetch                  # ends on a live delta chain: na = 1

# Delete one referenced asset (aonly.png's content-hash key): the importer's
# missing-asset case. A wrongly derived key must fail here, never yield a
# fixture with nothing missing.
h=$(sha256sum "$fx/media/aonly.png" | cut -c1-16)
k="$D/assets/${h:0:2}/$h.png"
test -f "$k" || {
	echo "small.sh: derived key $k does not exist" >&2
	exit 1
}
rm "$k"
