# Security

## Reporting a vulnerability

Report it privately, through GitHub's private vulnerability reporting: on this repository's
**Security** tab, choose **Report a vulnerability**. Please do not open a public issue for it. If
the Security tab has no **Report a vulnerability** button, open an issue that asks for a private
contact, with no details of the problem.

Say what you did, what happened and what you expected, the version (`drr version`) and, if you can,
the smallest configuration that shows it. drr has one maintainer, so allow a few days for an answer.

## Supported versions

The latest `main`. Fixes land there and nowhere else.

## What counts

- **`drr serve` has no login.** It answers only requests with a loopback `Host` header and is meant
  to run behind a reverse proxy that authenticates every request
  ([`docs/SELF-HOSTING.md`](docs/SELF-HOSTING.md)); `/mcp` alone checks a bearer token of its own. An
  instance reachable without that proxy is a misconfiguration. A way past the `Host` check or the
  token is a vulnerability.
- **Feed content is untrusted.** The default pipe sanitizes it when it is stored, and the reader
  sanitizes it again and runs under a strict Content-Security-Policy; `/assets/*` is served
  sandboxed, from a fixed table of types. A way to run script in the reader's origin, to read or
  change a reader's state from another origin, or to make drr request a private address from feed
  content is a vulnerability. drr's guard against private and loopback addresses (off with
  `--allow-private-fetch`) covers only the requests drr makes itself: an external ingest command or
  external pipe step fetches on its own, outside the guard, so a command that fetches URLs must
  refuse private addresses itself.
- **Shell commands are the operator's.** A recipe may name one, and only the CLI and the stdio MCP
  server may add it: over HTTP (`/api/*`, `/mcp`) a write may only reuse a command the store already
  holds, and a command runs only with the secret scopes the store already pairs it with (D200), and
  only on a scheme and host a stored feed already fetches with that same command and scope
  (D202), each command, scope and host checked on its own, not the set of scopes a run
  hands the command. The first feed on a new host goes through the CLI. The CLI's `drr store edit`
  lists each grant it adds with its command, scope and host (a scope the store gives on a host
  counts as held only for a feed that keeps it there), and when a change made elsewhere while the
  editor was open would combine with the edit into a run the store does not hold, the plan stops
  on a conflict instead of merging it (D224). A way around any of these is a
  vulnerability. A command that sends a secret should still hard-code the host it sends it to
  rather than take it from its input (the feed URL or an item's link): the host check reads the URL
  as drr parses it, and a `#feed` feed's fetch may repoint it, with no write, to the URL its own
  page advertises, so a pipe step can reach that host. The notify hook runs with every secret scope
  and gets the failing feed's URL (`SRR_NOTIFY_URL`), and any HTTP caller can add a feed with no
  grant on any host, so a hook must never send a secret to that URL's host.
- **Asset markers belong to their producers** (D201). A `#<path>` value names a cache file that drr
  uploads and then removes, and drr adopts one only from an external ingest, an external pipe step
  (for markers absent from the item it read) or `#selfhost`; a marker in feed content is left alone.
  A command that copies HTML it did not write, or builds a `#`-value from feed text, must strip or
  rewrite such values, since drr trusts what a command emits.

The design record's security baseline is section 2.6 of
[`docs/DRR-DESIGN.md`](docs/DRR-DESIGN.md).
