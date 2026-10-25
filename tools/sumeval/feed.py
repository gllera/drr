"""Write RUN/feed.xml from RUN/arts.json (D158): an RSS feed of the sampled
articles, which run.py serves on 127.0.0.1 to `drr_preview_feed`."""
import argparse, html, json, os

ap = argparse.ArgumentParser(description=__doc__)
ap.add_argument("--run", required=True, help="run directory holding arts.json")
a = ap.parse_args()
with open(os.path.join(a.run, "arts.json")) as f:
    arts = json.load(f)
items = "".join(
    f"<item><title>{html.escape(x['title'])}</title><link>{html.escape(x['link'])}</link>"
    f"<guid>{html.escape(x['link'])}</guid><description><![CDATA[{x['html'].replace(']]>', ']]]]><![CDATA[>')}]]></description></item>"
    for x in arts)
with open(os.path.join(a.run, "feed.xml"), "w") as f:
    f.write('<?xml version="1.0" encoding="utf-8"?><rss version="2.0"><channel><title>eval</title>'
            '<link>https://example.com/</link><description>eval</description>' + items + "</channel></rss>")
print(f"{len(arts)} items -> {os.path.join(a.run, 'feed.xml')}")
