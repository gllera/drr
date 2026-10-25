# drr

A self-hosted RSS reader with a server-read API. One binary fetches RSS/Atom/RDF feeds through a
configurable processing pipeline, stores them in a local data dir, and serves the reader from the
same process: read state lives on the server and is shared by every device, title search runs
on the server, and every read goes through one API behind your reverse proxy's login.

## How it works

```
  feeds ──> drr fetch / serve --interval ──> /srv/drr: drr.db (SQLite) + assets/
                                                   │
  browser ── reverse proxy (TLS, login) ──> drr serve: reader, /api/*, /assets/*
```

1. **The fetch pipeline** polls each feed, runs its items through a recipe (sanitize, minify,
   readability, filters, media self-hosting, or any shell command), and commits each feed's new
   articles in one SQLite transaction of their own as soon as that feed is ready: a row each, with
   its body as one gzip member in its own `bodies` row.
2. **`drr serve`** answers the reader and its read API: the state (feeds, unread counts), a lane's
   page of cards, one article, and the marks (read, unread, ★ Saved). The reader is a small
   single-page app embedded in the binary; it keeps a light offline copy of what you have viewed.

drr is a fork of srr, which served the same reader from static files; it ran beside srr, on a
store imported from srr's, until srr was retired.

## Quick start

```bash
make build-be                                   # dist/drr, with the reader embedded
dist/drr -o /tmp/drr store migrate              # creates the store: only this and `serve` do
dist/drr -o /tmp/drr feed add -t "My feed" -u https://example.com/feed.xml   # any real feed URL
dist/drr -o /tmp/drr fetch
dist/drr -o /tmp/drr serve --interval 30m       # http://127.0.0.1:8089/
```

`drr serve` accepts only loopback `Host` headers and has no login of its own. To use it from
anywhere but the machine itself, put it behind a reverse proxy that authenticates:
[`docs/SELF-HOSTING.md`](docs/SELF-HOSTING.md) is a worked Caddy + Authelia setup, with the systemd
unit, the backups and their restore. The CLI is documented in
[`backend/README.md`](backend/README.md).

## MCP

`drr` exposes its store to MCP clients (Claude Code, Claude Desktop, …) as a small tool set, so an
assistant can read the store and manage subscriptions without shelling out. The tools wrap the
same functions the CLI and the reader's management dialogs call, so the three surfaces cannot drift.

| Tool | What it does | Network | Store |
|---|---|---|---|
| `drr_list_articles` | Stored articles, newest first, with feed/tag, title-query, `since`/`until`, `unread_only` and `saved_only` filters, `after` an article id, `exclude_feed_ids` and `exclude_tags`, and cursor pagination; each article carries its `read` and `saved` flags; content only with `include_content`, or a short plain-text `excerpt` with `excerpt_chars` (the page then stays near 48 KiB). | no | read |
| `drr_get_article` | One article by id, as plain text (default) or the stored HTML, cut at `max_chars`. Carries the feed's AI summary beside the content when it has one. Never marks it read. | no | read |
| `drr_mark_read` | Mark 1 to 1000 articles read or unread, as the reader does; every reader sees it on its next poll. | no | write |
| `drr_mark_lane_read` | Mark a lane read (`all`, `f:<id>`, `t:<tag>`, `w:<rule>`) up to an article id, as the reader's mark-all does. | no | write |
| `drr_save` | Save or unsave an article, as the reader's save button does. | no | write |
| `drr_overview` | Whole-store snapshot: every feed with its config and health, the tags, the recipes, the store counters. Start here. | no | read |
| `drr_feed_health` | The feeds that are failing or stale, graded like the reader's feed manager (`include_healthy` lists all), with counts per status and the count of articles the category sorter gave up on. | no | read |
| `drr_preview_feed` | Dry-run a URL through the ingest and processing pipeline; nothing is stored. With `summarize`, also writes the summary each article would get, which spends AI API calls (one per article past the minimum length). | yes | read |
| `drr_resolve_feed` | Probe a URL for its canonical feed URL, title and item count. | yes | none |
| `drr_add_feed` | Subscribe to a new feed (a homepage folds to the feed it advertises). | yes | write |
| `drr_update_feed` | Change a feed's settings. **Merge semantics**: only the fields you supply change. | on `url` change | write |
| `drr_fetch` | Run one fetch cycle now, optionally for some feed ids. | yes | write |
| `drr_list_watch_rules` | The keyword watch rules: name, match, and when each lane starts. | no | read |
| `drr_set_watch_rule` | Add or replace a watch rule; a new rule's lane starts now, nothing is backfilled. | no | write |
| `drr_remove_watch_rule` | Remove a watch rule and its lane. | no | write |
| `drr_set_recipe` | Add or replace a processing recipe. A step or ingest not starting with `#` is a shell command that runs on every fetch of every feed using it; over `/mcp` it must be one the store already holds (D114). | no | write |
| `drr_remove_recipe` | Remove a recipe; refuses `default` and one a feed still uses. | no | write |
| `drr_get_checkpoint` | The named checkpoints (an article id each, where a summary left off) and the newest article id. | no | read |
| `drr_set_checkpoint` | Set or move a named checkpoint to an article id, or -1 for nothing covered yet: a summary sets it last, to the `last_id` it read first. The reader does not show it. | no | write |

MCP has two transports. **stdio:** the client spawns the process (`drr mcp`). **HTTPS:** `drr serve`
answers the same tools at `/mcp` when started with `--mcp-token-file`, behind a bearer token drr
checks itself ([`docs/SELF-HOSTING.md`](docs/SELF-HOSTING.md) §6). Over HTTPS, as in the reader's
management dialogs, a tool may use a shell command (an ingest or pipe step not starting with `#`)
only when the store already holds it; stdio, like the CLI, may add a new one (D114).

```bash
claude mcp add drr -- drr -o /srv/drr mcp
```

Remotely, over SSH to the box that holds the store (a non-interactive `ssh` has no login PATH, so
spell the binary's full path):

```bash
claude mcp add drr -- ssh <host> /opt/drr/bin/drr -o /srv/drr mcp
```

- **`drr_fetch` can run for minutes** and replies once, at the end; raise the client's tool timeout
  for a whole-store fetch (`MCP_TOOL_TIMEOUT=600000`, in ms). One drr process runs one fetch cycle
  at a time: a call made while another runs waits for it first, and its result says so.
- **Writes can meet a busy store.** A write that cannot get SQLite's lock in time returns
  "store busy" — the same 409 the reader reports. Retry; do not change the arguments.
  `drr_fetch` commits each feed on its own, so its error result still lists every feed (as JSON in a second text block, and as structured
  content): the ones reported without an error are stored.
- **`drr_list_articles`' exact total with `query`** reads every title in the window: pair `query`
  with `since` on a large store.

## Project structure

| Component | Stack | Details |
|---|---|---|
| [`backend/`](backend/) | Go, SQLite (pure-Go driver), kong | The binary: pipeline, store, APIs, CLI, MCP |
| [`frontend/`](frontend/) | TypeScript, Parcel, plain CSS | The reader, its management dialogs included; zero runtime dependencies |
| [`docs/`](docs/) | | The design record and the deployment guide |

## Development

```bash
make verify          # lint, format, typecheck, tests, builds, the docs gate
make test-browser    # the browser suite
make perf            # the read API's performance gate (Linux, four pinned cores)
make gate            # the merge gate: verify, the browser and race suites in parallel, then perf for a backend change
make dev-fe DRR_DATA=/tmp/drr   # the reader's dev server over a local data dir
```

See [`CONTRIBUTING.md`](CONTRIBUTING.md), [`backend/README.md`](backend/README.md) and
[`frontend/README.md`](frontend/README.md).

## CI

| Workflow | Trigger | What it runs |
|---|---|---|
| `ci.yml` | push to `main`, pull requests | `make verify`, `make test-browser`, and the race run, as parallel jobs (the coverage ratchet runs inside `make test-be`, hence in `make verify`) |
| `release.yml` | a `v*.*.*` tag | `make verify` and the browser suite, then the release binaries |
| `fuzz.yml` | nightly | `make fuzz-be` with a 5-minute budget per target |

drr's GitHub remote receives no pushes yet, so these run nowhere today; the merge gate is local
(`CLAUDE.md`).

## License

[MIT](LICENSE)
