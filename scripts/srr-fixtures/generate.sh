#!/usr/bin/env bash
# Regenerates the srr stores drr's importer is tested against (step-4 design
# §7): TestChaosStore seeds 12345, 7, 99 and 2026, a fifth chaos store that
# ends on a live delta chain, and the CLI-scripted small store. All of them are
# written by srr itself, built from a temporary git worktree at the
# drr-fork-point tag. Go only: the tag's backend builds without the frontend,
# so this never creates or links a node_modules.
#
# Usage: generate.sh <out-dir>   (make srr-fixtures)
# Needs the tag's module graph: a warm module cache, or the network.
set -euo pipefail
[ $# -eq 1 ] || {
	echo "usage: generate.sh <out-dir>" >&2
	exit 2
}
fx=$(cd "$(dirname "$0")" && pwd)
repo=$(git -C "$fx" rev-parse --show-toplevel)
mkdir -p "$1"
out=$(cd "$1" && pwd)
if [ -n "$(ls -A "$out")" ] && [ ! -f "$out/PROVENANCE" ]; then
	echo "generate.sh: $out is not empty and holds no PROVENANCE; refusing to replace it" >&2
	exit 2
fi
# srr reads SRR_* from the environment; none of the operator's may leak in.
while IFS= read -r v; do unset "$v"; done < <(compgen -e | grep '^SRR_' || true)

tmp=$(mktemp -d)
wt="$tmp/srr-tag"
cleanup() {
	git -C "$repo" worktree remove --force "$wt" 2>/dev/null || true
	git -C "$repo" worktree prune
	rm -rf "$tmp"
}
trap cleanup EXIT
git -C "$repo" worktree add --quiet --detach "$wt" drr-fork-point
rm -rf "$out"
mkdir -p "$out"

cp "$fx/livechain_fixture_test.go" "$wt/backend/zz_livechain_fixture_test.go"
cd "$wt/backend"
go build -o "$tmp/srr" .
for seed in 12345 7 99 2026; do
	SRR_CHAOS=1 SRR_CHAOS_SEED=$seed SRR_CHAOS_OUT="$out/chaos-$seed" \
		go test -run '^TestChaosStore$' -count=1 .
done
SRR_CHAOS_OUT="$out/chaos-livechain" go test -run '^TestChaosLiveChainFixture$' -count=1 .
bash "$fx/small.sh" "$tmp/srr" "$fx" "$out/small"
python3 -I "$fx/srrstore.py" missing "$out/small" "$fx/media/aonly.png"

# Round 4 is never part of a fixture: it is the input of the importer's
# first-fetch test (plan 4c.1). Prove with srr itself, on a scratch copy, that
# it holds exactly one genuinely new item and that feed A's request carries
# the etag/last_modified the fixture stored.
cp -r "$out/small" "$tmp/round4"
mkdir "$tmp/rec"
SRR_CONFIG_INLINE='{}' SRR_CACHE_DIR="$tmp/cache4" FIXTURE_DIR="$fx" FIXTURE_ROUND=4 FIXTURE_RECORD="$tmp/rec" \
	"$tmp/srr" -o "$tmp/round4" fetch
python3 -I "$fx/srrstore.py" round4 "$out/small" "$tmp/round4" "$tmp/rec"

# srr's own validator over every store, on a scratch copy so nothing it does
# can touch a fixture. Exit 0 is clean and exit 4 lists issues in the JSON;
# srrstore.py fails unless every issue is an expected unknown-feeds one.
cp -r "$out" "$tmp/validate"
for s in chaos-12345 chaos-7 chaos-99 chaos-2026 chaos-livechain small; do
	rc=0
	SRR_CONFIG_INLINE='{}' SRR_CACHE_DIR="$tmp/cachev" "$tmp/srr" -o "$tmp/validate/$s" inspect --validate --json \
		>"$tmp/validate/$s.json" 2>"$tmp/validate/$s.err" || rc=$?
	if [ "$rc" -ne 0 ] && [ "$rc" -ne 4 ]; then
		cat "$tmp/validate/$s.err" >&2
		echo "generate.sh: srr inspect --validate $s exited $rc" >&2
		exit 1
	fi
done
verdicts=$(python3 -I "$fx/srrstore.py" validate "$tmp/validate")
echo "srr inspect --validate:"
printf '%s\n' "$verdicts"

{
	echo "srr stores for drr's importer tests (step-4 design §7). Generated: do not edit."
	echo "Regenerate with \`make srr-fixtures\` (scripts/srr-fixtures/generate.sh <out>), then"
	echo "review the diff and re-record the importer's golden dump."
	echo
	echo "tag        drr-fork-point = $(git -C "$repo" rev-parse 'drr-fork-point^{commit}')"
	echo "go         $(go env GOVERSION)"
	echo "generated  $(date -u +%F)"
	echo
	echo "commands (<repo> = the drr checkout, <tmp> = the generator's mktemp dir, <out> = this dir):"
	echo "  git -C <repo> worktree add --detach <tmp>/srr-tag drr-fork-point"
	echo "  cp <repo>/scripts/srr-fixtures/livechain_fixture_test.go <tmp>/srr-tag/backend/zz_livechain_fixture_test.go"
	echo "  cd <tmp>/srr-tag/backend && go build -o <tmp>/srr ."
	echo "  for seed in 12345 7 99 2026: SRR_CHAOS=1 SRR_CHAOS_SEED=\$seed SRR_CHAOS_OUT=<out>/chaos-\$seed go test -run '^TestChaosStore\$' -count=1 ."
	echo "  SRR_CHAOS_OUT=<out>/chaos-livechain go test -run '^TestChaosLiveChainFixture\$' -count=1 ."
	echo "  bash <repo>/scripts/srr-fixtures/small.sh <tmp>/srr <repo>/scripts/srr-fixtures <out>/small"
	echo "  cp -r <out> <tmp>/validate; for each store s: SRR_CONFIG_INLINE='{}' <tmp>/srr -o <tmp>/validate/s inspect --validate --json"
	echo
	echo "stores (db.gz: v, m, t; its manifest: total_art, na, nd = live delta segments):"
	python3 -I "$fx/srrstore.py" summary "$out"
	echo
	echo "srr inspect --validate (srr's own checker, run on a scratch copy of each store):"
	printf '%s\n' "$verdicts"
	echo
	echo "notes:"
	echo "  chaos-12345, chaos-7, chaos-99, chaos-2026: chaos-oracle.json is TestChaosStore's"
	echo "    record of every live chron (f, t, l, p)."
	echo "  chaos-livechain: chaos-oracle.json is TestChaosLiveChainFixture's, written by the"
	echo "    same writeChaosOracle."
	echo "  chaos-*: full stores, not pruned: the objects no manifest names are decoys for a"
	echo "    walk that lists a directory instead of following names."
	echo "  small: one referenced asset key (aonly.png's content hash) is deleted on purpose."
	echo "  unknown-feeds (chaos-2026, small): a removed feed's lines, which srr keeps by"
	echo "    design. Expected, and the only issue the generator accepts."
	echo "  toolchain: srr rolls a data pack when its gzip writer's flushed size reaches"
	echo "    PackSize, so compress/flate decides where packs split. After regenerating with a"
	echo "    different Go toolchain, re-derive fixtures_test.go's fixtureWants name-table"
	echo "    values (dataKeys, firstData, lastData, deltaKeys, seenKey) from the new manifests."
} >"$out/PROVENANCE"
echo "generate.sh: wrote $(find "$out" -type f | wc -l) files under $out"
