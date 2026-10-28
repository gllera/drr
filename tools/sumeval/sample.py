"""Sample articles for the summary eval (D158).

Reads a store only through the drr binary's `art` command (JSON on stdout, read
only), never by opening drr.db. Writes RUN/arts.json: for each tag, TAG_COUNT
articles in a deterministic shuffle, at most PER_FEED per feed, with a text
length in [MIN_CHARS, MAX_CHARS]."""
import argparse, html, json, os, random, re, subprocess, sys


def text(h):
    h = re.sub(r"(?s)<pre[^>]*>(.*?)</pre>", lambda m: "\n```\n" + re.sub(r"<[^>]+>", "", m.group(1)) + "\n```\n", h or "")
    h = re.sub(r"<(p|li|h[1-6]|br|div|tr|blockquote)[^>]*>", "\n", h)
    t = html.unescape(re.sub(r"<[^>]+>", " ", h))
    return re.sub(r"\n\s*\n+", "\n\n", re.sub(r"[ \t]+", " ", t)).strip()


def read_tag(a, tag):
    """All articles of one tag in the --since window, paged with `art -b`."""
    cmd = a.as_user_prefix + [a.drr, "-o", a.data_dir, "art", "-g", tag, "-l", str(a.page)]
    if a.since:
        cmd += ["-s", a.since]
    out, before = [], None
    while True:
        r = subprocess.run(cmd + (["-b", str(before)] if before is not None else []),
                           capture_output=True, text=True)
        if r.returncode:
            sys.exit(f"drr art failed: {r.stderr.strip()}")
        d = json.loads(r.stdout)
        out += d["articles"]
        before = d.get("next_cursor")
        if before is None or len(out) >= a.max_read:
            return out


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--drr", required=True, help="the drr binary")
    ap.add_argument("--data-dir", required=True, help="the store to sample from (read only)")
    ap.add_argument("--run", required=True, help="run directory; arts.json is written here")
    ap.add_argument("--as-user", help="run drr through `sudo -u USER` (off by default)")
    ap.add_argument("--tags", nargs="+", default=["spanish", "english"], help="tags to sample (default %(default)s)")
    ap.add_argument("--tag-count", type=int, default=15, help="articles per tag (default %(default)s)")
    ap.add_argument("--per-feed", type=int, default=2, help="most articles from one feed (default %(default)s)")
    ap.add_argument("--feed-cap", action="append", default=[], metavar="ID=N",
                    help="a different per-feed cap for one feed id, repeatable (the 2026-10-25 run used 32=4)")
    ap.add_argument("--min-chars", type=int, default=1000, help="shortest article text (default %(default)s)")
    ap.add_argument("--max-chars", type=int, default=25000, help="longest article text (default %(default)s)")
    ap.add_argument("--seed", type=int, default=20261025, help="shuffle seed (default %(default)s)")
    ap.add_argument("--since", default="30d", help="only articles fetched since this (drr art -s; default %(default)s; '' for all)")
    ap.add_argument("--page", type=int, default=500, help="articles per drr art call (default %(default)s)")
    ap.add_argument("--max-read", type=int, default=5000, help="most articles read per tag (default %(default)s)")
    a = ap.parse_args()
    a.as_user_prefix = ["sudo", "-u", a.as_user] if a.as_user else []
    caps = {int(k): int(v) for k, v in (x.split("=") for x in a.feed_cap)}
    rng = random.Random(a.seed)
    picked, titles = [], set()
    for tag in a.tags:
        arts = read_tag(a, tag)
        rng.shuffle(arts)
        per, got = {}, 0
        for x in arts:
            if per.get(x["f"], 0) >= caps.get(x["f"], a.per_feed) or x.get("t") in titles:
                continue
            t = text(x["c"])
            if not (a.min_chars <= len(t) <= a.max_chars):
                continue
            per[x["f"]] = per.get(x["f"], 0) + 1
            picked.append({"feed": x["f"], "tag": tag, "title": x["t"], "link": x["l"], "html": x["c"], "text": t})
            titles.add(x["t"])
            got += 1
            if got == a.tag_count:
                break
        if got < a.tag_count:
            print(f"warning: tag {tag}: only {got} of {a.tag_count} articles qualify", file=sys.stderr)
    os.makedirs(a.run, exist_ok=True)
    with open(os.path.join(a.run, "arts.json"), "w") as f:
        json.dump(picked, f, ensure_ascii=False)
    for x in picked:
        print(x["feed"], len(x["text"]), x["title"][:70])


main()
