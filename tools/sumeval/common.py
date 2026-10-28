"""Shared reads of the summary eval (D158): a run directory's JSON files,
run.py's output for a variant, and the summary card's lead and points."""
import html, json, os, re


def load(run, name):
    """The JSON file NAME in the run directory RUN."""
    with open(os.path.join(run, name)) as f:
        return json.load(f)


def variant_articles(run, variant):
    """The articles of RUN/VARIANT.json, run.py's drr_preview_feed answer."""
    return load(run, f"{variant}.json")["result"]["structuredContent"]["articles"]


def html_text(s, sep):
    """S as one line of text: each tag replaced with SEP, entities decoded,
    whitespace folded."""
    return re.sub(r"\s+", " ", html.unescape(re.sub(r"<[^>]+>", sep, s))).strip()


def lead_points(h):
    """The HTML inside the card's lead paragraph (None without one) and inside
    each of its list items."""
    lead = re.search(r'(?s)<p data-drr="lead">(.*?)</p>', h)
    return (lead.group(1) if lead else None), re.findall(r"(?s)<li>(.*?)</li>", h)
