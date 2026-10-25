"""Grade every variant's summary of each article against that article's key
questions (D158), in one call per article with the variants under
shuffled labels, so no variant is graded in a different light from another.

  judge.py --run DIR --key-file KEY OUT VARIANT...

Each VARIANT is RUN/VARIANT.json (run.py's output); OUT is written in RUN.
Judge noise is about 4 points of coverage: compare variants only within one
judging, never across two."""
import argparse, concurrent.futures as cf, html, json, os, random, re
from claude import call, add_args

SYSTEM = """You grade summaries for a feed reader whose reader wants to skip the article and read only the summary. You get the article, its key questions with reference answers, and several summaries labelled S1, S2 and so on.
For every summary, and for every question:
- "yes" when a reader of that summary alone could answer the question as the reference answer does;
- "partial" when they would get only part of the answer, or only vaguely;
- "no" otherwise.
Judge only what the summary states, never what a reader could guess or know already.
lead_has_main_point: true when the summary's first sentence itself states the answer to question 1; false when it only names the topic or describes the article.
unsupported: each statement in the summary that the article does not support or that contradicts it (a wrong number, name or claim, an invented detail), quoted briefly; an empty list when there is none.
overstated: each statement in the summary that gives as certain or as fact what the article gives as possible, expected, planned, claimed by someone or the author's own view, quoted briefly; an empty list when there is none. A statement listed here is not also listed under unsupported.
Grade each summary on its own."""


def schema(n):
    labels = [f"S{i + 1}" for i in range(n)]
    return {"type": "object", "additionalProperties": False, "required": ["grades"], "properties": {
        "grades": {"type": "array", "items": {"type": "object", "additionalProperties": False,
                   "required": ["label", "answers", "lead_has_main_point", "unsupported", "overstated"], "properties": {
            "label": {"type": "string", "enum": labels},
            "answers": {"type": "array", "items": {"type": "object", "additionalProperties": False,
                        "required": ["question", "verdict"], "properties": {
                            "question": {"type": "integer"},
                            "verdict": {"type": "string", "enum": ["yes", "partial", "no"]}}}},
            "lead_has_main_point": {"type": "boolean"},
            "unsupported": {"type": "array", "items": {"type": "string"}},
            "overstated": {"type": "array", "items": {"type": "string"}}}}}}}


def summary_text(h):
    lead = re.search(r'(?s)<p data-drr="lead">(.*?)</p>', h or "")
    pts = re.findall(r"(?s)<li>(.*?)</li>", h or "")
    clean = lambda s: re.sub(r"\s+", " ", html.unescape(re.sub(r"<[^>]+>", "", s))).strip()
    return "\n".join([clean(lead.group(1)) if lead else ""] + ["- " + clean(p) for p in pts])


ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
ap.add_argument("--run", required=True, help="run directory (arts.json, questions.json, VARIANT.json)")
add_args(ap)
ap.add_argument("out", metavar="OUT", help="judgment file, written in the run directory")
ap.add_argument("variants", metavar="VARIANT", nargs="+", help="variants to grade together")
a = ap.parse_args()
VARIANTS = a.variants


def load(name):
    with open(os.path.join(a.run, name)) as f:
        return json.load(f)


arts = load("arts.json")
qs = {q["title"]: q for q in load("questions.json")}
sums = {v: {x["title"]: x.get("summary", "") for x in load(f"{v}.json")["result"]["structuredContent"]["articles"]}
        for v in VARIANTS}


def one(i):
    x = arts[i]
    q = qs[x["title"]]
    if not q["questions"]:
        return {"title": x["title"], "skipped": "no questions"}
    order = VARIANTS[:]
    random.Random(i).shuffle(order)
    label = {v: f"S{k + 1}" for k, v in enumerate(order)}
    qtext = "\n".join(f"{k + 1}. {y['question']}\n   Reference answer: {y['answer']}" for k, y in enumerate(q["questions"]))
    stext = "\n\n".join(f"{label[v]}:\n{summary_text(sums[v].get(x['title'], ''))}" for v in order)
    user = f"ARTICLE\nTitle: {x['title']}\n\n{x['text']}\n\nKEY QUESTIONS\n{qtext}\n\nSUMMARIES\n{stext}"
    data, usage, stop = call(a.key_file, a.model, SYSTEM, user, schema(len(order)), a.effort)
    back = {l: v for v, l in label.items()}
    grades = {back[g["label"]]: g for g in (data or {}).get("grades", [])}
    return {"title": x["title"], "nq": len(q["questions"]), "grades": grades, "usage": usage, "stop": stop}


with cf.ThreadPoolExecutor(a.workers) as ex:
    out = list(ex.map(one, range(len(arts))))
with open(os.path.join(a.run, a.out), "w") as f:
    json.dump(out, f, ensure_ascii=False, indent=1)
for j in out:
    print(j.get("stop"), sorted(j.get("grades", {})), j["title"][:60])
