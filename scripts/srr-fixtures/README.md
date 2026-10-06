# srr fixtures

The srr stores that drr's importer (`drr import srr`) is tested against, and the
scripts that regenerate them (step-4 design §7). The stores are committed under
`backend/internal/srrimport/testdata/srr/`, and `PROVENANCE` there records the
tag, the Go toolchain and every command. Regenerate them with
`make srr-fixtures`, which is never part of `make verify`: it needs the
`drr-fork-point` tag and the tag's module graph (a warm module cache or the
network), and it takes about 30 seconds.

| File | What it is |
|---|---|
| `generate.sh` | Creates a temporary git worktree at the tag (Go only), builds srr there, writes the six stores, checks them (srr's own `inspect --validate` included), writes `PROVENANCE`, and removes the worktree. It refuses to replace a non-empty directory that holds no `PROVENANCE`. |
| `livechain_fixture_test.go` | Copied into that worktree: seed 12345's chaos plan plus two delta cycles and no final drain, the one store that ends on a live delta chain. drr never compiles it. |
| `small.sh` | The small store, scripted with the tagged srr CLI. |
| `ingest.sh` | The srr external-ingest command `small.sh`'s feeds use, so nothing touches a network. |
| `items/<feed>-<round>.json` | The items `ingest.sh` serves. Round 4 is never generated into a store: it is the input of the importer's first-fetch test (plan 4c.1), and `generate.sh` checks it with srr itself. |
| `media/*.png` | Three 1×1 PNGs: one shared by feeds A and B, one for each feed. |
| `srrstore.py` | Read-only helpers for `generate.sh`: the `PROVENANCE` summary, the missing-asset and round-4 checks, and the verdicts of srr's own `inspect --validate`. |

Rules:

- Only `example.com` and `example.org` hosts, no local paths and no symlinks,
  anywhere here or in the stores (decision D40).
  `TestFixturesCarryNoProductionIdentifiers` enforces it.
- The chaos stores regenerate byte-identically with the same Go toolchain. With
  another one they may not: srr rolls a data pack when its gzip writer's flushed
  size reaches `PackSize`, so `compress/flate` decides where packs split. The
  decoded articles do not move, but the object names can, so after regenerating
  with a different toolchain re-derive `fixtureWants` in
  `backend/internal/srrimport/fixtures_test.go` (`dataKeys`, `firstData`,
  `lastData`, `deltaKeys`, `seenKey`) from the new manifests.
- The small store never regenerates byte-identically (srr stamps `fetched_at`
  with the clock): after regenerating, re-record the importer's golden dump
  (`go test ./importer -run TestImportSmallStore -update`) and review the diff.
- Do not change these inputs without regenerating: the committed stores and the
  importer's tests depend on them, round 4 and `ingest.sh` included.
- If `generate.sh` is interrupted, `git worktree prune` clears the stale
  worktree registration.
