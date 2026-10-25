"""Summarize the sample with one variant (D158).

Creates a throwaway data dir RUN/variants/NAME/data (`store migrate`, then
`transform set summary -f TRANSFORM`), serves RUN/feed.xml on 127.0.0.1, starts
`drr mcp` on that dir and makes one drr_preview_feed call with summarize: true.
The response goes to RUN/NAME.json. Flags after `--` go to `drr mcp`
(for example --summary-model claude-sonnet-5-5 --summary-effort medium).

  run.py --drr BIN --run DIR --key-file KEY --variant haiku --transform summary.yaml
  run.py ... --variant sonnet --transform summary.yaml -- --summary-model claude-sonnet-5-5

With --as-user USER every drr command runs through `sudo -u USER`; the data dir
must then be writable by that user."""
import argparse, functools, http.server, json, os, shutil, socket, subprocess, sys, tempfile, threading, time


class QuietHandler(http.server.SimpleHTTPRequestHandler):
    """Serves feed.xml without a log line per request."""

    def log_message(self, *args):
        pass


def sh(cmd):
    r = subprocess.run(cmd, capture_output=True, text=True)
    if r.returncode:
        sys.exit(f"{' '.join(cmd[:6])} failed: {r.stderr.strip() or r.stdout.strip()}")


def main():
    argv = sys.argv[1:]
    extra = []
    if "--" in argv:
        i = argv.index("--")
        argv, extra = argv[:i], argv[i + 1:]
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--drr", required=True, help="the drr binary")
    ap.add_argument("--run", required=True, help="run directory (feed.xml in, NAME.json out)")
    ap.add_argument("--key-file", required=True, help="file holding the Claude API key, given to drr mcp --ai-key-file")
    ap.add_argument("--variant", required=True, help="variant name; the output is RUN/NAME.json")
    ap.add_argument("--transform", required=True, help="YAML spec stored as the `summary` transform")
    ap.add_argument("--as-user", help="run drr through `sudo -u USER` (off by default)")
    ap.add_argument("--limit", type=int, default=40, help="most articles in the preview (default %(default)s)")
    ap.add_argument("--port", type=int, default=0, help="port for feed.xml on 127.0.0.1 (default: a free one)")
    a = ap.parse_args(argv)
    pre = ["sudo", "-u", a.as_user] if a.as_user else []
    run = os.path.abspath(a.run)
    data = os.path.join(run, "variants", a.variant, "data")
    shutil.rmtree(os.path.dirname(data), ignore_errors=True)
    os.makedirs(data, exist_ok=True)
    if a.as_user:
        os.chmod(data, 0o777)
    sh(pre + [a.drr, "-o", data, "store", "migrate"])
    sh(pre + [a.drr, "-o", data, "transform", "set", "summary", "-f", os.path.abspath(a.transform)])

    # Serve a copy of feed.xml alone, so nothing else in the run dir is exposed.
    web = tempfile.mkdtemp(prefix="sumeval-feed-")
    shutil.copy(os.path.join(run, "feed.xml"), web)
    handler = functools.partial(QuietHandler, directory=web)
    srv = http.server.ThreadingHTTPServer(("127.0.0.1", a.port), handler)
    threading.Thread(target=srv.serve_forever, daemon=True).start()
    url = f"http://127.0.0.1:{srv.server_address[1]}/feed.xml"

    p = subprocess.Popen(pre + [a.drr, "-o", data, "mcp", "--ai-key-file", a.key_file, "--allow-private-fetch"] + extra,
                         stdin=subprocess.PIPE, stdout=subprocess.PIPE, text=True)

    def send(m):
        p.stdin.write(json.dumps(m) + "\n")
        p.stdin.flush()

    def recv(want):
        while True:
            line = p.stdout.readline()
            if not line:
                sys.exit("drr mcp closed its output")
            m = json.loads(line)
            if m.get("id") == want:
                return m

    try:
        send({"jsonrpc": "2.0", "id": 1, "method": "initialize", "params": {
            "protocolVersion": "2025-06-18", "capabilities": {},
            "clientInfo": {"name": "sumeval", "version": "0"}}})
        recv(1)
        send({"jsonrpc": "2.0", "method": "notifications/initialized"})
        t0 = time.monotonic()
        send({"jsonrpc": "2.0", "id": 2, "method": "tools/call", "params": {
            "name": "drr_preview_feed", "arguments": {
                "url": url, "pipe": ["#sanitize"], "summarize": True,
                "limit": a.limit, "max_content_chars": 1}}})
        r = recv(2)
        r["elapsed_s"] = round(time.monotonic() - t0, 1)
    finally:
        p.stdin.close()
        try:
            p.wait(timeout=30)
        except subprocess.TimeoutExpired:
            p.kill()
        srv.shutdown()
        shutil.rmtree(web, ignore_errors=True)
    out = os.path.join(run, a.variant + ".json")
    with open(out, "w") as f:
        json.dump(r, f, ensure_ascii=False, indent=1)
    print("done", a.variant, r["elapsed_s"], "s", "error" in r, "->", out)


main()
