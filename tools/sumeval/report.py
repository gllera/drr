"""Report a judging (D158): per variant, coverage of the key questions,
main-point coverage, how often the lead states the main point, unsupported and
overstated statements, and the summaries' length and size.

  report.py --run DIR JUDGED VARIANT...

Coverage counts yes as 1, partial as 0.5 and no as 0 over every question.
Tokens are an estimate (characters / 4 of the summary text), since the preview
does not report them; judge noise is about 4 points, so compare variants only
within one judging."""
import argparse, html, json, os, re, statistics as st

ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
ap.add_argument("--run", required=True, help="run directory")
ap.add_argument("--price-in", type=float, default=4.0, help="$ per million input tokens of the Claude model that asked and judged (default %(default)s)")
ap.add_argument("--price-out", type=float, default=20.0, help="$ per million output tokens of it (default %(default)s)")
ap.add_argument("judged", metavar="JUDGED", help="judgment file from judge.py")
ap.add_argument("variants", metavar="VARIANT", nargs="+")
a = ap.parse_args()


def load(name):
    with open(os.path.join(a.run, name)) as f:
        return json.load(f)


arts = load("arts.json")
qs = load("questions.json")
jd = {j["title"]: j for j in load(a.judged)}
V = a.variants
sums = {v: {x["title"]: x["summary"] for x in load(f"{v}.json")["result"]["structuredContent"]["articles"]} for v in V}
clean = lambda s: re.sub(r"\s+", " ", html.unescape(re.sub(r"<[^>]+>", " ", s))).strip()
words = lambda s: len(clean(s).split())
SCORE = {"yes": 1, "partial": .5, "no": 0}


def parts(h):
    lead = re.search(r'(?s)<p data-drr="lead">(.*?)</p>', h)
    return (clean(lead.group(1)) if lead else ""), [clean(p) for p in re.findall(r"(?s)<li>(.*?)</li>", h)], "<img" in h


cost = lambda us: sum(u["usage"]["in"] * a.price_in / 1e6 + u["usage"]["out"] * a.price_out / 1e6 for u in us if "usage" in u)
qcost, jcost = cost(qs), cost(jd.values())
print(f"Questions and judging cost: questions ${qcost:.2f}, judge ${jcost:.2f}, total ${qcost + jcost:.2f}")

per = {}
for v in V:
    cov = nq = main = lead_ok = longlead = longpt = img = over = 0
    unsupported, overstated, pct, npts, size = [], [], [], [], []
    per[v] = []
    for x in arts:
        j = jd.get(x["title"])
        if not j or "grades" not in j or v not in j["grades"]:
            per[v].append(None)
            continue
        g = j["grades"][v]
        ans = {y["question"]: SCORE[y["verdict"]] for y in g["answers"]}
        s = sum(ans.get(k + 1, 0) for k in range(j["nq"]))
        cov += s
        nq += j["nq"]
        main += ans.get(1, 0)
        lead_ok += g["lead_has_main_point"]
        unsupported += [(x["title"][:50], u) for u in g["unsupported"]]
        overstated += [(x["title"][:50], u) for u in g.get("overstated", [])]
        h = sums[v].get(x["title"], "")
        lead, pts, im = parts(h)
        pct.append(words(h) / max(1, len(x["text"].split())) * 100)
        size.append(len(clean(h)))
        npts.append(len(pts))
        over += len(pts) > 5
        img += im
        longlead += words(lead) > 30
        longpt += sum(words(p) > 25 for p in pts)
        per[v].append(s / j["nq"])
    n = len(pct)
    if not n:
        print(f"\n{v}: no graded article")
        continue
    print(f"\n{v}: coverage {cov / nq * 100:.0f}%  main-point {main / n * 100:.0f}%  lead states it {lead_ok}/{n}  "
          f"unsupported {len(unsupported)}  overstated {len(overstated)}")
    print(f"   length median {st.median(pct):.1f}% of article, mean words {st.mean(words(sums[v].get(x['title'], '')) for x in arts):.0f}, "
          f"mean tokens ~{st.mean(size) / 4:.0f}; points mean {st.mean(npts):.1f}, >5 in {over}; leads >30w {longlead}; "
          f"points >25w {longpt}; image {img}")
    for t, u in unsupported:
        print(f"     ! [{t}] {u}")
    for t, u in overstated:
        print(f"     ~ [{t}] {u}")

print(f"\nper-article coverage ({' '.join(V)}):")
for i, x in enumerate(arts):
    r = [per[v][i] for v in V]
    if any(c is None for c in r):
        continue
    flag = " <<" if max(r) - min(r) >= .3 else ""
    print("  " + " ".join(f"{c:.2f}" for c in r) + f"  {x['title'][:60]}{flag}")
