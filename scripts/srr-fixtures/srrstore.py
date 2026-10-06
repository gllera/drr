"""Read-only helpers generate.sh runs over the srr stores it writes.

  python3 -I srrstore.py summary <out>               one PROVENANCE line per store
  python3 -I srrstore.py missing <store> <png>        exactly <png>'s asset key is missing
  python3 -I srrstore.py round4 <small> <copy> <rec>  the round-4 self-check
  python3 -I srrstore.py validate <dir>               srr's validator verdicts, one per store

A store is read the way srr reads it: db.gz names manifest/<m>.gz, whose
`names` lists the data objects (runs of stems) and the delta chain. This file
only reads; it never writes into a store.
"""

import gzip
import hashlib
import json
import os
import re
import sys


def read_json(store, key):
    with gzip.open(os.path.join(store, key)) as f:
        return json.load(f)


def load(store):
    root = read_json(store, "db.gz")
    man = read_json(store, "manifest/%d.gz" % root["m"])
    names = man.get("names") or {}
    keys = []
    for first, count in (names.get("data") or {}).get("r") or []:
        keys += ["data/%d.gz" % (first + i) for i in range(count)]
    deltas = names.get("deltas") or {}
    keys += ["%s/%d.gz" % (deltas.get("s", "data"), s) for s in deltas.get("r") or []]
    lines = []
    for k in keys:
        with gzip.open(os.path.join(store, k)) as f:
            lines += [json.loads(line) for line in f.read().splitlines()]
    return root, man, lines


def summary(out):
    for name in sorted(os.listdir(out)):
        store = os.path.join(out, name)
        if not os.path.isfile(os.path.join(store, "db.gz")):
            continue
        root, man, lines = load(store)
        nd = len(((man.get("names") or {}).get("deltas") or {}).get("r") or [])
        if len(lines) != man["total_art"]:
            sys.exit("%s: %d lines for total_art %d" % (name, len(lines), man["total_art"]))
        print("  %-16s v=%d m=%d t=%d total_art=%d na=%d nd=%d" % (
            name, root["v"], root["m"], root.get("t", 0), man["total_art"], man.get("na", 0), nd))


def missing(store, png):
    """Exactly one referenced asset key may be missing: png's content-hash key."""
    with open(png, "rb") as f:
        h = hashlib.sha256(f.read()).hexdigest()[:16]
    want = ["assets/%s/%s.png" % (h[:2], h)]
    _, _, lines = load(store)
    refs = sorted({k for a in lines for k in re.findall(r"assets/[0-9a-f]{2}/[0-9a-f]{16}\.[a-z0-9]+", a.get("c", ""))})
    gone = [k for k in refs if not os.path.isfile(os.path.join(store, k))]
    if gone != want:
        sys.exit("missing assets: want exactly %r, got %r of %d referenced keys" % (want, gone, len(refs)))
    print("asset check: %d referenced keys, missing exactly %s" % (len(refs), want[0]))


def round4(small, copy, rec):
    _, before, _ = load(small)
    _, _, lines = load(copy)
    new = lines[before["total_art"]:]
    got = [(a["f"], a.get("l")) for a in new]
    if got != [(1, "https://feeds.example.com/b/4")]:
        sys.exit("round 4: want exactly feed 1's https://feeds.example.com/b/4, got %r" % got)
    with open(os.path.join(rec, "a.json")) as f:
        req = json.load(f)
    want = ('"a-3"', "Mon, 05 Oct 2026 12:00:00 GMT")
    if (req.get("etag"), req.get("last_modified")) != want:
        sys.exit("round 4: feed A's request carried %r, want %r" % (req, want))
    print("round-4 check: 1 new article (feed 1, guid 204); feed A sent etag %s" % want[0])


def validate(vdir):
    """srr's own `inspect --validate --json` report per store (<dir>/<store>.json).
    Only the unknown-feed-ids check may report issues: a removed feed's lines,
    which srr keeps by design. Any other issue fails the generation."""
    reports = sorted(n for n in os.listdir(vdir) if n.endswith(".json"))
    if not reports:
        sys.exit("validate: no reports in %s" % vdir)
    for name in reports:
        with open(os.path.join(vdir, name)) as f:
            rep = json.load(f)
        bad = [c for c in rep["issues"] if c["issues"]]
        other = [c["check"] for c in bad if c["check"] != "unknown-feed-ids"]
        if other or rep["ok"] != (not bad):
            sys.exit("srr inspect --validate %s: ok=%r, unexpected issues in %r" % (name[:-5], rep["ok"], other))
        # The detail's tail (" \u2014 frontend renders ...") is srr's UI note; keep the fact.
        verdict = "; ".join(c["detail"].split(" \u2014 ")[0] for c in bad) or "OK: all checks passed"
        print("  %-16s %s" % (name[:-5], verdict))


if __name__ == "__main__":
    if sys.argv[1:2] == ["summary"] and len(sys.argv) == 3:
        summary(sys.argv[2])
    elif sys.argv[1:2] == ["missing"] and len(sys.argv) == 4:
        missing(*sys.argv[2:])
    elif sys.argv[1:2] == ["round4"] and len(sys.argv) == 5:
        round4(*sys.argv[2:])
    elif sys.argv[1:2] == ["validate"] and len(sys.argv) == 3:
        validate(sys.argv[2])
    else:
        sys.exit(__doc__)
