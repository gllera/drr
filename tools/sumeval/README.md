# sumeval: the summary eval

A maintainer's evaluation tool, outside the gates. It compares article-summary setups (a `summary` transform, a model, an effort, thinking) on real
articles from a store (D158). Articles are sampled through the drr binary, each setup
summarizes them through `drr mcp`'s `drr_preview_feed`, a Claude model writes the key questions
of each article once, and the same model grades every setup's summary against them.

Run every script with `uv run --with anthropic python3 tools/sumeval/<script>.py`. The key is
read from `--key-file` and never printed. Every path, the binary and every model are arguments.
`--as-user USER` (off by default) runs the drr commands through `sudo -u USER`.

## Scripts

| Script | What it does |
|---|---|
| `sample.py` | Reads articles per tag with `drr art` (JSON on stdout, read only; the store's `drr.db` is never opened) and writes the run dir's arts.json. Options: `--tags` (required: your store's tags), `--tag-count` (15), `--per-feed` (2), `--feed-cap ID=N` (a different cap for one feed), `--min-chars` / `--max-chars` (1000 / 25000), `--seed` (20261025), `--since` (30d). The other defaults reproduce the maintainer's 2026-10-25 run, which, with the two tags it was run on, sampled about 30 articles; the sample scales with `--tags` (about 15 per tag at the defaults). |
| `feed.py` | Writes `RUN/feed.xml` from arts.json. |
| `run.py` | One variant: `--variant NAME --transform FILE [-- drr mcp flags]`. Creates a throwaway data dir (`store migrate`, `transform set summary -f FILE`), serves `feed.xml` on `127.0.0.1`, starts `drr mcp --ai-key-file KEY --allow-private-fetch` and makes one `drr_preview_feed` call with `summarize: true`. Writes RUN/NAME.json. |
| `questions.py` | Writes RUN/questions.json: 3 to 5 key questions per article with reference answers. Run once per sample and reuse the file. |
| `judge.py OUT VARIANT...` | One call per article grades every variant's summary under shuffled labels (coverage per question, whether the lead states the main point, `unsupported` and `overstated` statements). Writes `RUN/OUT`. |
| `report.py JUDGED VARIANT...` | Per variant: coverage, main-point coverage, lead, unsupported and overstated, summary length and size, and the per-article spread. |
| `claude.py` | The shared call (structured output, key from the file). It pins the beta header `server-side-fallback-2026-07-01` and sends the refusal fallback as `extra_body={"fallbacks": "default"}`, a field the SDK's typed parameters may not have; if the beta is renamed or retired, the call fails until both are updated there. |
| `common.py` | The shared reads of `judge.py` and `report.py`: a run dir's JSON files, a variant's articles in run.py's output, and the summary card's lead and points. |

## A comparison

```sh
RUN=/tmp/sumeval; DRR=/path/to/drr; KEY=/path/to/key-file
E="uv run --with anthropic python3 tools/sumeval"
mkdir -p $RUN
$E/sample.py --drr $DRR --data-dir /path/to/store --run $RUN --tags your-tag
$E/feed.py --run $RUN
$E/questions.py --run $RUN --key-file $KEY
$E/run.py --drr $DRR --run $RUN --key-file $KEY --variant haiku --transform summary.yaml
$E/run.py --drr $DRR --run $RUN --key-file $KEY --variant sonnet --transform summary.yaml \
    -- --summary-model claude-sonnet-5-5 --summary-effort medium
$E/judge.py --run $RUN --key-file $KEY judged.json haiku sonnet
$E/report.py --run $RUN judged.json haiku sonnet
```

`summary.yaml` is a transform spec as in `docs/SELF-HOSTING.md` ("Article summaries"); to compare
prompts, give each variant its own file. The flags after `--` are `drr mcp`'s `--summary-*`
flags. Read the store from the binary's own data dir (`--data-dir`); use a copy or a dir the
binary may read, and with `--as-user` make the run dir writable by that user.

## Cost and noise

Measured once, on 2026-10-25 (Opus 5.5 asks and grades; the summaries use the model under test):

- questions: about $0.60 once per sample;
- summaries: about $0.06 per Haiku variant and about $0.50 per Sonnet variant;
- judging: about $0.80 for 3 to 4 variants;
- so about $1 to 2 per comparison.

Judge noise is about 4 points of coverage: compare variants only within one judging, never across
two. Reusing questions.json skips the questions' cost and keeps the comparisons on one
yardstick; `report.py`'s token figures are an estimate (characters / 4 of the summary).
