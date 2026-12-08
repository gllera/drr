# drr

[![CI](https://github.com/gllera/drr/actions/workflows/ci.yml/badge.svg)](https://github.com/gllera/drr/actions/workflows/ci.yml)

A self-hosted, single-user RSS reader. One Go binary fetches RSS, Atom and RDF feeds through a
per-feed processing pipeline into one SQLite file, and serves a web reader (installable, with a
light offline mode) from the same process. Read state lives on the server, so every device shares
one reading position; title search runs on the server, and every read goes through one API behind
your reverse proxy's login.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/screenshots/reader-dark.png">
  <img alt="The drr reader: the article list on the left and an article open on the right, with its summary above the body" src="docs/screenshots/reader-light.png" width="800">
</picture>

## Is drr for you?

- One person, many devices: there are no accounts.
- It has no login of its own and expects an authenticating reverse proxy in front of it
  ([`docs/SELF-HOSTING.md`](docs/SELF-HOSTING.md) is a worked Caddy + Authelia setup).
- It serves its own reader only: there is no Fever or Google Reader API for third-party apps.
- It runs on Linux and macOS (amd64 and arm64) and is built from source; there is no Windows build
  and no published release yet.
- The AI features are optional and need an Anthropic API key. Without a key file none of them runs
  and nothing is sent to any API.
- One maintainer. A store opened by a newer drr cannot be opened by an older one (the older drr
  refuses it), so back up before upgrading.

A `D<n>` in the docs and in code comments (D114, say) names an entry of the maintainer's decision
log, and an `RDR-<n>` or `SEC<n>` a finding of an earlier review. Those records are not part of
the repository: the sentence that cites one states the rule, and the id only ties the places that
share it.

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

drr began as a fork of [srr](https://github.com/gllera/srr) (archived), which served its store as
static files; drr moved every read behind one server API.

## What it does

- **A pipeline per feed.** A recipe is an ingest and a pipe of steps: `#sanitize`, `#minify`,
  `#readability` (the whole article, for a feed that syndicates a teaser), `#filter`, `#strip`
  (boilerplate removal that keeps the article whole when a rule would take too much), media
  self-hosting, or any shell command. An ingest can be a shell command too, so anything that can
  print items is a feed.
- **One reading position on every device.** Read flags and ★ Saved live on the server. Lanes by
  feed, tag, keyword watch rule and title search; a split view, a swipe pager, an image lightbox,
  an audio and video player, dark mode, and a light offline copy of what you have viewed.
- **Optional AI, through the Claude API.** With a key file: a topic tree that sorts articles into
  categories, relevance tiers scored against a profile you write, `#ai` transforms that rewrite an
  article into a structured card, per-feed article summaries (live, or in half-price batches) and a
  daily digest. Without a key file none of it runs and nothing is sent to the API.
- **Made to be operated.** One binary, one SQLite file and an `assets/` tree. Consistent backups
  while it runs, an integrity check that repairs what a recount can, a notify hook for failing
  feeds, OPML and JSON import and export, and a flight recorder that replays a past fetch through a
  candidate pipe without making a request.
- **One configuration document.** Feeds, recipes, watch rules, transforms and the category tree as
  one YAML document, edited with `drr store edit` or in Settings › Configuration; every change is
  listed before it is applied.
- **Three surfaces, one implementation.** The CLI, the reader's Settings page and the MCP
  tools call the same functions.

[`docs/SELF-HOSTING.md`](docs/SELF-HOSTING.md) covers the setup of each.

Optional companions, neither needed by drr: [srr-toolbox](https://github.com/gllera/srr-toolbox)
adds ingest scripts for sources that are not feeds (YouTube, X, Telegram, sitemaps; its `srr-`
prefix is historical), and [webify](https://github.com/gllera/webify) converts media for
`--asset-process`.

## Quick start

You need Go 1.21 or later, Node 26 or later with npm, GNU make and bash, on Linux (the Makefile
assumes GNU coreutils). Any Go 1.21 or later downloads the toolchain `backend/go.mod` names
automatically; to build with your installed Go instead (`GOTOOLCHAIN=local`), it must be 1.27 or
later. The first build also downloads the Go modules and the frontend's packages.

```bash
PUPPETEER_SKIP_DOWNLOAD=1 make build-be         # dist/drr, with the reader embedded (the browser is only for the test suite)
dist/drr -o /tmp/drr store migrate              # creates the store: only this and `serve` do
dist/drr -o /tmp/drr feed add -t "My feed" -u https://example.com/feed.xml   # any real feed URL
dist/drr -o /tmp/drr fetch
dist/drr -o /tmp/drr serve --interval 30m       # http://127.0.0.1:8089/
```

On a server, forward the port first (`ssh -L 8089:127.0.0.1:8089 <server>`), then open
http://localhost:8089/.

`go install` is not supported: the reader is built by Parcel and embedded by `make`.

In the reader, the `···` menu's Settings… holds feed management (Settings › Feeds › Add feed…)
and every setting; `?` lists the keyboard shortcuts.

`drr serve` accepts only loopback `Host` headers and has no login of its own. To use it from
anywhere but the machine itself, put it behind a reverse proxy that authenticates:
[`docs/SELF-HOSTING.md`](docs/SELF-HOSTING.md) is a worked Caddy + Authelia setup, with the systemd
unit, the backups and their restore. The CLI is documented in
[`backend/README.md`](backend/README.md).

## MCP

`drr` exposes its store to MCP clients (Claude Code, Claude Desktop, …) as a set of tools, so an
assistant can read the store and manage subscriptions without shelling out. The tools wrap the
same functions the CLI and the reader's Settings page call, so the three surfaces cannot drift.

| Tool | What it does | Network | Store |
|---|---|---|---|
| `drr_list_articles` | Stored articles, newest first, with feed/tag, category (`category_id`), relevance (`min_tier`), title-query, `since`/`until`, `unread_only` and `saved_only` filters, `after` an article id, `exclude_feed_ids` and `exclude_tags`, and cursor pagination; each article carries its `read` and `saved` flags; content only with `include_content`, or a short plain-text `excerpt` with `excerpt_chars` (the page then stays near 48 KiB). | no | read |
| `drr_get_article` | One article by id, as plain text (default) or the stored HTML, cut at `max_chars`. Carries the feed's AI summary beside the content when it has one. Never marks it read. | no | read |
| `drr_mark_read` | Mark 1 to 1000 articles read or unread, as the reader does; every reader sees it on its next poll. | no | write |
| `drr_mark_lane_read` | Mark a lane read (`all`, `f:<id>`, `t:<tag>`, `w:<rule>`, `c:<category id>`, `c:none`) up to an article id, as the reader's mark-all does. | no | write |
| `drr_save` | Save or unsave an article, as the reader's save button does. | no | write |
| `drr_overview` | Whole-store snapshot: every feed with its config and health, the tags, the recipes, the store counters. Start here. | no | read |
| `drr_feed_health` | The feeds that are failing or stale, graded like the reader's Settings › Feeds (`include_healthy` lists all), with counts per status and the count of articles the category sorter gave up on. | no | read |
| `drr_preview_feed` | Dry-run a URL through the ingest and processing pipeline; nothing is stored. With `summarize`, also writes the summary each article would get, which spends AI API calls (one per article past the minimum length). | yes | read |
| `drr_resolve_feed` | Probe a URL for its canonical feed URL, title and item count. | yes | none |
| `drr_add_feed` | Subscribe to a new feed (a homepage folds to the feed it advertises). | yes | write |
| `drr_update_feed` | Change a feed's settings. **Merge semantics**: only the fields you supply change. | on `url` change | write |
| `drr_fetch` | Run one fetch cycle now, optionally for some feed ids. | yes | write |
| `drr_list_watch_rules` | The keyword watch rules: name, match, and when each lane starts. | no | read |
| `drr_set_watch_rule` | Add or replace a watch rule; a new rule's lane starts now, nothing is backfilled. | no | write |
| `drr_remove_watch_rule` | Remove a watch rule and its lane. | no | write |
| `drr_set_recipe` | Add or replace a processing recipe. A step or ingest not starting with `#` is a shell command that runs on every fetch of every feed using it; over `/mcp` it must be one the store already holds, with only the secret scopes the store already pairs it with, on the hosts its feeds already fetch with them (D114, D200, D202). | no | write |
| `drr_remove_recipe` | Remove a recipe; refuses `default` and one a feed still uses. | no | write |
| `drr_get_checkpoint` | The named checkpoints (an article id each, where a summary left off) and the newest article id. | no | read |
| `drr_set_checkpoint` | Set or move a named checkpoint to an article id, or -1 for nothing covered yet: a summary sets it last, to the `last_id` it read first. The reader does not show it. | no | write |
| `drr_list_categories` | The category tree, each branch with its article counts, then the No category bucket and the sorter's status. | no | read |
| `drr_set_category` | Add a branch, or change one: its name, its description (the instruction the sorter follows), its sources, `closed`, a fixed `tier`. A change makes the sorter judge again the articles filed under the old tree. | no | write |
| `drr_remove_category` | Delete a branch with its sub-branches; the articles stay. | no | write |
| `drr_set_tree_sources` | Set the tags and feeds the whole tree claims. Only an article of a claimed source is sorted. | no | write |
| `drr_set_relevance_profile` | Set or clear the relevance profile, your own words on what is worth reading, which the sorter scores each article against (`skip`, `maybe`, `read`, `must`). | no | write |
| `drr_list_transforms` | The stored AI transforms (name and YAML specification). | no | read |
| `drr_set_transform` | Add or replace an AI transform. No model is called until a pipe names it with `#ai name=<name>`. | no | write |
| `drr_remove_transform` | Remove an AI transform; refuses one a pipe still names. | no | write |
| `drr_list_traces` | The items the flight recorder kept from `drr serve`'s fetches, by feed, time and why each is kept. | no | read |
| `drr_get_trace` | One recorded item: its coverage report, notes and recorded inputs, or its content after the first N pipe steps with a diff against the step before. | no | read |
| `drr_replay` | Run recorded fetches again through a candidate recipe, pipe or ingest, every outside answer taken from the recording: no request, no command, nothing stored. | only with `ai: live` | read |
| `drr_keep_traces` | Ask the recorder to keep a feed's next items for 30 days. Refused over `/mcp`. | no | `traces.db` |

MCP has two transports. **stdio:** the client spawns the process (`drr mcp`). **HTTPS:** `drr serve`
answers the same tools at `/mcp` when started with `--mcp-token-file`, behind a bearer token drr
checks itself ([`docs/SELF-HOSTING.md`](docs/SELF-HOSTING.md) §5). Over HTTPS, as in the reader's
Settings page, a tool may use a shell command (an ingest or pipe step not starting with `#`)
only when the store already holds it, and it runs with only the secret scopes the store already pairs it with, on a host a stored feed already fetches with them; stdio, like the CLI, may add a new one (D114, D200, D202).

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
| [`frontend/`](frontend/) | TypeScript, Parcel, plain CSS | The reader, with its Settings page; zero runtime dependencies |
| [`docs/`](docs/) | | The design record and the deployment guide |
| [`scripts/`](scripts/) | bash | The deploy and update scripts of the deployment guide, and the gates' own scripts |
| [`tools/`](tools/) | Python | `sumeval`, the harness that compares summary prompts and models |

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
| `release.yml` | a `v*.*.*` tag | `make verify` and the browser suite, then the release binaries and their third-party notices |
| `fuzz.yml` | nightly | `make fuzz-be` with a 5-minute budget per target |

The merge gate is `make gate`, run locally before a change lands on `main`: it is the three CI jobs
plus the performance gate, which needs four quiet pinned cores and so runs on no shared runner.

## Security

`drr serve` has no login: it answers loopback `Host` headers only and expects an authenticating
reverse proxy in front of it. To report a vulnerability, see [`SECURITY.md`](SECURITY.md).

## License

[MIT](LICENSE). What drr carries and links under other licences is in
[`THIRD-PARTY-NOTICES.md`](THIRD-PARTY-NOTICES.md).
