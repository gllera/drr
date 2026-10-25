"""Write the key questions for each sampled article (D158): run once per
sample, reuse RUN/questions.json for every comparison after. Reads RUN/arts.json."""
import argparse, concurrent.futures as cf, json, os
from claude import call, add_args

SYSTEM = """You write the comprehension check for summaries of one article. Read the article and write the 3 to 5 questions a reader must be able to answer to have understood its key points, most important first.
Question 1 is always the article's main point: its news, finding, answer or claim. The others cover the evidence or numbers that point rests on, and what the reader should do or take away, when the article has them.
Leave out what a good summary may skip: background, anecdotes, examples, asides.
For each question give the answer as the article states it, in one sentence.
Write questions and answers in English, whatever the article's language."""
SCHEMA = {"type": "object", "additionalProperties": False, "required": ["questions"], "properties": {
    "questions": {"type": "array", "items": {"type": "object", "additionalProperties": False,
                  "required": ["question", "answer"],
                  "properties": {"question": {"type": "string"}, "answer": {"type": "string"}}}}}}

ap = argparse.ArgumentParser(description=__doc__)
ap.add_argument("--run", required=True, help="run directory holding arts.json; questions.json is written here")
add_args(ap)
a = ap.parse_args()
with open(os.path.join(a.run, "arts.json")) as f:
    arts = json.load(f)


def one(i):
    x = arts[i]
    data, usage, stop = call(a.key_file, a.model, SYSTEM, f"Title: {x['title']}\n\n{x['text']}", SCHEMA, a.effort)
    return {"title": x["title"], "questions": (data or {}).get("questions", []), "usage": usage, "stop": stop}


with cf.ThreadPoolExecutor(a.workers) as ex:
    out = list(ex.map(one, range(len(arts))))
with open(os.path.join(a.run, "questions.json"), "w") as f:
    json.dump(out, f, ensure_ascii=False, indent=1)
for q in out:
    print(len(q["questions"]), q["stop"], q["usage"]["model"], q["title"][:60])
