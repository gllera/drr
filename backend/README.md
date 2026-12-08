# drr backend

The `drr` binary: it fetches RSS/Atom/RDF feeds through a configurable processing pipeline into a
local data dir (one SQLite database, each article's body a gzip member in its own `bodies` row, and the
self-hosted media beside it), and serves the reader, its read and admin APIs and the media
from that same dir. One process, `drr serve`, is the whole runtime; the other commands open the
same database directly. The design is [`docs/DRR-DESIGN.md`](../docs/DRR-DESIGN.md); deploying it
behind a reverse proxy is [`docs/SELF-HOSTING.md`](../docs/SELF-HOSTING.md).

A `D<n>` in these docs cites the maintainer's private decision log; the sentence beside it states
the rule, so no lookup is needed. drr is a fork of srr, and the names it exports to external
commands keep srr's `SRR_` spelling (`SRR_ASSET_DIR`, `SRR_NOTIFY_*`, a secret's own name) so srr's
toolbox steps and hooks run unchanged; configuration inputs are `DRR_*`.

## Build

drr has no published release yet. Build it from the repository root:

```bash
make build-be          # dist/drr, with the reader embedded (needs Go and Node)
make release-bins      # dist/drr-<os>-<arch> for linux and darwin, amd64 and arm64
```

It needs Go 1.21 or later (which fetches the toolchain `go.mod` names, unless
`GOTOOLCHAIN=local`), Node 26 or later with npm, GNU make and bash. The Makefile is written for
Linux and GNU coreutils; the binaries it cross-compiles run on macOS too. The first build downloads
the Go modules and the frontend's packages, and with those the Chrome its browser tests drive: set
`PUPPETEER_SKIP_DOWNLOAD=1` to leave the browser out.

An untagged `cd backend && go build .` also works, without Node, but serves a one-page stub
instead of the reader.

## The data dir

`-o/--store` (default `/srv/drr`, env `DRR_STORE`) names a local directory:

```
drr.db, drr.db-wal, drr.db-shm   SQLite in WAL mode: feeds, recipes, watch rules, articles with their bodies, read state
assets/<2hex>/<16hex><ext>        self-hosted media, content-addressed
traces.db, traces.db-wal, -shm    the flight recorder's own store, written by drr serve; disposable
```

Only `drr serve` at startup and `drr store migrate` create a data dir, with a fresh `drr.db`, when
it is missing; every other command refuses a missing `drr.db` (exit 5, naming `drr store migrate`),
so a mistyped `-o` cannot conjure an empty store. A `drr.db` from an older drr is migrated by
`drr serve` at startup or by `drr store migrate`; every other command refuses it until then. The
oldest schema this drr opens is version 5: a `drr.db` below it (a backup from before schema 5) is
refused by every command; a drr built from the tag `drr-schema-chain-final` migrates it with
`drr store migrate`, and this drr opens the result. `drr version` prints the schema this binary
reads and writes; `drr serve` and `drr store migrate` move any store from schema 5 up to it.
SQLite's write lock is the only writer exclusion: `drr serve`, a CLI command and `drr mcp` can
share one data dir, and a write that cannot get the lock in time fails with "store busy" (exit 3,
HTTP 409).

## Usage

```
drr <command> [flags]
```

| Command | Description |
|---|---|
| `serve` | The runtime: the reader, its read and admin APIs, `/assets/*`; `--interval` also runs the fetch loop; `--mcp-token-file` also serves the MCP tools at `/mcp` behind that bearer token |
| `fetch` | Run one fetch cycle (`--interval` loops it) |
| `art` | List stored articles (feed, tag, category, title query, time window, cursor) |
| `feed add` / `upd` / `rm` / `ls` / `show` / `edit` / `apply` | Manage feeds (one feed = one URL; `rm` refuses a feed with articles unless `--force`) |
| `feed import` / `export` | OPML in and out |
| `recipe set` / `ls` / `show` / `rm` | Named `{ingest, pipe, secrets}` processing recipes |
| `watch set` / `ls` / `show` / `rm` | Keyword watch rules (a per-article match; the reader shows each as a lane) |
| `category ls` / `add` / `set` / `rm` / `sources` / `profile` / `sort` | The topic tree `drr serve` sorts articles into with the Claude API, the tags and feeds it claims, and the relevance profile the tiers are scored against ([`docs/SELF-HOSTING.md`](../docs/SELF-HOSTING.md) section 9) |
| `transform ls` / `show` / `set` / `rm` | AI transforms: the stored specs an `#ai` pipe step, a feed's summaries and the daily digest run ([`docs/SELF-HOSTING.md`](../docs/SELF-HOSTING.md) "AI transforms") |
| `trace ls` / `show` / `replay` / `keep` / `export` / `stats` | The flight recorder: what `drr serve`'s fetches took in, replayed through a candidate pipe with no request ([`docs/SELF-HOSTING.md`](../docs/SELF-HOSTING.md) section 13) |
| `store edit` | Edit the whole configuration as one YAML document in `$VISUAL`/`$EDITOR`; every change is listed, deletions with their cost, and applied only once confirmed (`--resume FILE` reopens a kept edit; [`docs/SELF-HOSTING.md`](../docs/SELF-HOSTING.md) section 5) |
| `store export` / `import` | The whole configuration as JSON, or YAML with `-f yaml` (`import` reads either): feeds, recipes, watch rules, AI transforms, the category tree with its sources and the relevance profile, the default duplicate window |
| `store dedup` | Print or set the store-wide default duplicate window |
| `store migrate` | Create or migrate `drr.db` to this binary's schema |
| `store check` | Check `drr.db`'s integrity, the title index, every counter and asset reference; `--repair` rewrites what a recount can fix |
| `store backup DIR` | Write a consistent copy of `drr.db` into `DIR` while drr runs; `--assets` also links the assets it references |
| `store vacuum` | Rebuild `drr.db` without its free pages and print its size before and after |
| `asset heal` | Overwrite one `assets/` object in place |
| `preview` | Run a URL through the pipeline and show the result in a browser (on a headless server, forward the port: `ssh -L 8080:localhost:8080 host`) |
| `mcp` | The MCP tools over stdio: read, mark and save articles; feed health; feeds, watch rules, recipes, categories and transforms; checkpoints; the flight recorder ([the root README](../README.md#mcp) lists them) |
| `config` | Print the resolved configuration (secrets masked) |
| `version` | Print the version and the `drr.db` schema version it reads and writes (`Version:`, `Schema:`; `scripts/drr-deploy` reads both) |

Aliases: `f` (feed), `a` (art), `p` (preview), `c` (config). Exit codes:

| Code | Meaning |
|---|---|
| 0 | ok |
| 1 | any other error |
| 3 | the store is busy: another writer holds `drr.db`'s lock past the wait |
| 4 | `drr store check` found an inconsistency, or the command refused an invalid input (a transform spec, a category edit, a preview `--day`) |
| 5 | the store could not be read or written (missing, or permission denied) |
| 70 | `drr.db` changed under the running process (another schema version, or the file was replaced): it exits at its next write |
| 80 | a usage error (an unknown command or flag) |

### Examples

`example.com` is a placeholder here and below: `feed add` and `preview` fetch the URL, so use a
real feed's.

```bash
# Add a feed (it uses the 'default' recipe)
drr feed add -t "Tech News" -u https://example.com/feed.xml -g tech/news

# Create a recipe and assign it to a feed
drr recipe set readability -p "#readability" -p "#default"
drr feed add -t "Blog" -u https://example.com/rss -r readability

# Feed-level overrides on top of the recipe; -p "" / -i "" clear them again
drr feed upd 1 -p "#default" -p "#selfhost"
drr feed upd 1 -i "myfetch --token=\$TOK"

# Check a feed at most every 6 hours in any --interval loop, filtered or not
# (minutes, 0 = drr decides, max 1440; Fetch all, a one-shot `drr fetch` and
# Fetch now ignore it) (D135)
drr feed upd 1 --check-minutes 360

# Repoint a feed at a new URL (resets its fetch state, keeps its dedup memory)
drr feed upd 1 -u https://example.com/new-feed.xml

# List the feeds with a tag, as JSON (the tag as given: tech alone lists nothing here)
drr feed ls -g tech/news -f json

# Fetch every feed once, or loop every 30 minutes
drr fetch
drr fetch --interval 30m

# Import from OPML, selectively, as a dry run
drr feed import feeds.opml -i 1 -i 2.3 -r readability -n

# A watch rule: English articles whose title mentions golang
drr watch set golang 'title=/golang/i' lang=en

# Serve on the default loopback address and fetch every 30 minutes
drr -o /srv/drr serve --interval 30m

# Preview a feed through a recipe, or an ad-hoc pipe
drr preview https://example.com/feed.xml -r readability
drr preview https://example.com/feed.xml -p "#readability" -p "#default"
```

## Flags

Three flags are global: `-o/--store` (the data dir), `-w/--workers` (concurrent downloads,
default the CPU count) and `-d/--debug`.

The fetch-cycle and network knobs are declared only on the commands that read them: the
**fetch-cycle** group on `fetch`, `serve`, `mcp` and `config`, the **network** group on those and
on `preview` and `feed add`/`upd`/`import`.

| Flag | Default | Description |
|---|---|---|
| `-m, --max-feed-size` | 5000 | Max feed download size (KB) |
| `--max-asset-size` | 25000 | Max self-hosted asset size (KB), enforced **at download** by `#selfhost` and passed to ingest commands as `max_asset_size`: an over-cap asset is skipped and keeps its remote URL. Only the `--asset-process` output is re-checked, fail-soft, at the same size. |
| `--asset-process` | (none) | Command run on every self-hosted asset just before upload, to transcode or shrink it (`webify -m 720`, or `conv -i {input} -o {output}`). The cache file's path replaces each `{input}` (or is appended). With an `{output}` token the command writes its result there and prints a `{mimetype,extension}` JSON to stdout; without it, the processed bytes are read from stdout. `/assets/` serves an asset as the type its key's extension names and never with a Content-Encoding, so the result must be plain bytes in the format the key's extension says (see `--asset-peek`). A non-zero exit or empty output keeps the original, keyed by its own type (the extension its bytes' signature names, else the source's), never by the processed format's; a source already stored under its key is never reprocessed. stderr is captured, and its tail rides the warning on failure. |
| `--asset-peek` | (none) | Command run on every self-hosted asset, before the dedup check, to identify it: it gets the cache file's path and prints a `{mimetype,extension,supported}` JSON. The extension becomes the key's extension (so a transcoded asset carries its output's extension, while dedup still keys on the source bytes; an original whose `--asset-process` failed keeps its own type's instead); `supported:false` hosts the original and skips `--asset-process`; a peek that identifies nothing in a media-named file declines it as corrupt. A failing peek falls back to the source extension. |
| `--asset-workers` | CPU count | Assets peeked, processed and uploaded concurrently, across all feeds. |
| `--asset-process-timeout` | 0 (unlimited) | Bound on one `--asset-process` or `--asset-peek` run (Go duration); `0` means only run cancellation stops it. |
| `--cache-dir` | `$XDG_CACHE_HOME/drr` | The download cache for self-hosted media (`asset_dir` of the ingest protocol). |
| `--cache-max-age` | 72h | Cache files unused for longer are swept once a day in the `--interval` loop (at the first cycle end of each UTC day), at every run otherwise; 0 disables the sweep. |
| `--fetch-backoff-max` | 1h | Loop only: the cap on a dormant feed's adaptive poll interval; 0 polls every feed every cycle. A feed's own `--check-minutes` gap still applies when it is 0, in any `--interval` loop (D135). |
| `--fetch-retry-max` | 1h | Loop only: the cap on a failing feed's retry interval (the loop interval doubles per consecutive failure up to it), separate from `--fetch-backoff-max`. `24h` suits long-dead feeds; it needs backoff on (`--fetch-backoff-max` above 0). |
| `--notify` | (none) | Command run when a feed crosses `--notify-after` consecutive failures, and when it recovers. It gets `SRR_NOTIFY_EVENT` (`fail`/`recover`), `SRR_NOTIFY_FEED`, `_FEED_ID`, `_URL`, `_ERROR` and `_STREAK`, plus every secret scope. |
| `--notify-after` | 5 | Consecutive failures before `--notify` fires. |
| `--cmd-timeout` | 0 (unlimited) | Bound on one external ingest or mod command (Go duration); it never bounds asset commands. |
| `--allow-private-fetch` | false | Disable the SSRF guard (fetch feeds and media from private or loopback addresses). The guard covers drr's own requests only: external ingest commands, external mods and `--asset-process`/`--asset-peek` commands fetch on their own, so a command that fetches URLs must refuse private addresses itself. |

Four more groups configure the optional AI features, each beside its feature in
[`docs/SELF-HOSTING.md`](../docs/SELF-HOSTING.md): `--categorize-*` (the category sorter and the
relevance tiers, section 9; on `serve`, `category sort` and `config`), `--ai-*` (the `#ai` step,
"AI transforms"), `--summary-*` ("Article summaries") and `--digest-*` (section 12), those three on
`fetch`, `serve`, `mcp`, `preview` and `config`. Without a key file (`--categorize-key-file`,
`--ai-key-file`) none of them calls anything.

A feed's own settings are flags of `feed add` and `feed upd`: `-e/--expire-days` (delete its
articles after N days; 0 keeps them), `--dedup-days` (its duplicate window; 0 is the store's default,
-1 turns it off), `--dedup-title` (also dedup by title, for a post served again under a new
GUID), `--check-minutes` and `--summarize`.

`fetch` and `serve` also take `-g/--tag` and `-i/--feed` (fetch only those feeds) and
`--exclude-tag` / `--exclude-feed`; `mcp` takes the two exclusions. An exclusion binds every fetch
the process runs — the loop, the reader's Fetch now and Fetch all, MCP's `drr_fetch` — and naming an excluded
feed explicitly is an error (in an `--interval` loop, a warning each cycle).

## Configuration

Every flag whose `--help` line shows a `$DRR_…` name can also come from that environment variable
(`DRR_` plus the long flag name for a global or scoped flag, e.g. `DRR_WORKERS`,
`DRR_CMD_TIMEOUT`; the command's name too for a command's own, e.g. `DRR_SERVE_ADDR`) or from a
YAML file: `$DRR_CONFIG_INLINE` (the YAML itself), else
the file at `$DRR_CONFIG`, else `$XDG_CONFIG_HOME/drr/drr.yaml`. Precedence: CLI > env > YAML >
default. Global and scoped flags are top-level keys; a command's own flags nest under its path:

```yaml
store: /srv/drr
workers: 4
max-feed-size: 8000        # a scoped flag is still a top-level key
fetch:
  interval: 30m            # fetch --interval   (DRR_FETCH_INTERVAL)
serve:
  addr: 127.0.0.1:8089     # serve --addr       (DRR_SERVE_ADDR)
  interval: 30m            # serve --interval   (DRR_SERVE_INTERVAL)
  mcp-token-file: /etc/drr/mcp-token  # serve --mcp-token-file (DRR_SERVE_MCP_TOKEN_FILE)
preview:
  addr: localhost:8080     # preview --addr     (DRR_PREVIEW_ADDR)
```

`drr config` prints the resolved global and scoped values and the secrets, masked (a command's own
flags, such as `serve --addr`, are not listed); a value's env var is shown in brackets only when it
is not the conventional `DRR_<FIELD>`.

A key no flag reads (a misspelling such as `intervall`, or a scoped flag nested under a command)
sets nothing: every command WARNs it on stderr at startup and runs on. `secrets:` is never warned.

### Secrets

A top-level `secrets:` section in `drr.yaml` defines **named scopes** of extra environment
variables for **external ingest commands and external (shell) mods**, so a credential never has to
be exported into the shell or the service unit. It does not reach `--asset-process` or
`--asset-peek`.

```yaml
secrets:
  telegram:
    TG_API_ID: "12345"
    TG_API_HASH: "abcdef0123..."
  github:
    GH_PAT: "ghp_..."
```

A scope reaches a command's environment only when the feed **grants** it: through its recipe
(`drr recipe set telegram --secrets telegram …`) or a feed-level override (`drr feed upd 3
--secrets telegram`), resolved like the ingest and pipe axes (feed, else recipe, else the `default`
recipe; no grant anywhere means no secrets). A scope `drr.yaml` does not define is a fetch-time
warning and contributes nothing. The `--notify` hook alone gets every scope. A granted secret
overrides an ambient variable of the same name. No command drr runs gets `$DRR_CONFIG_INLINE`: a
configuration given there is the whole document, every scope in it, so it reaches commands only by
grant, as the file's does. Values are plaintext in `drr.yaml` (restrict the
file to its owner); `drr config secrets[.<scope>[.<NAME>]]` lists them masked. Secrets are read
once at startup, so restart a running `serve` or `fetch --interval` after editing them. The secret
names are passed through verbatim (an `SRR_TG_*` name stays `SRR_TG_*`).

## Ingest Strategies

An *ingest strategy* is the I/O + parse step that turns a subscription URL into a list of articles, before the [pipe pipeline](#pipe-pipeline) transforms them. The default strategy, `#feed`, fetches the URL over HTTP and parses RSS/Atom/RDF. If the URL returns an HTML page instead of a feed, `#feed` auto-discovers the feed via `<link rel="alternate">` in the HTML `<head>` and retries from that URL (one-hop guard — no loops); on success the feed's stored URL is updated to the discovered one. Sources that aren't feeds — a private API, a site that needs scraping, anything bespoke — are handled by an **external command** that speaks a small JSON protocol. No rebuild is required, and nothing source-specific lives in this repo.

**Auto-discovery runs at subscribe time, too.** For `#feed` feeds, `drr feed add`, `drr feed upd -u` (when the URL changes), and `drr feed import` resolve the URL the moment you subscribe — paste a site's homepage and drr stores its actual feed URL. `add`/`upd -u` **hard-fail** if no feed can be found at the URL (nothing is stored); `import` is **partial-success** — it imports every feed it can resolve and reports the rest (so one dead URL in a large OPML doesn't block the batch). These commands therefore make a network request; `feed apply`/`feed edit` stay offline. The same discovery still runs at fetch time as a fallback, so a feed URL that later starts redirecting to a homepage self-heals.

### Selecting a strategy

The effective strategy is resolved per feed. Each feed names one recipe (`-r/--recipe` at add/upd/import time; empty or absent ⇒ `default`) and may carry its own feed-level override (`-i/--ingest` on `feed add`/`upd`; `-i ""` clears it). First non-empty wins: the feed's own `ingest`, then its recipe's, then the `default` recipe's; if all are empty, the built-in `#feed` is used. Recipes are managed with `drr recipe`.

Built-in strategy names start with `#`: `#feed`, and `#digest`, the daily digest's ([`docs/SELF-HOSTING.md`](../docs/SELF-HOSTING.md) section 12). **Any value that does not start with `#` is run as a shell command** via `/bin/sh -c`. Only a local process — the CLI or stdio `drr mcp` — can introduce one: over HTTP (the reader's Settings page, the admin API, `/mcp`) a write or a preview may only use an ingest or pipe step the store already holds verbatim on a feed or recipe, and a new one is refused (D114), and a command runs only with the secret scopes the store already pairs it with (D200), on a host a stored feed already fetches with that command and scope (D202).

```bash
# Create a recipe that uses an external ingest command
drr recipe set mytelegram -i "myfetch --token=\$TOK"   # \$: stored as written, expanded when the command runs

# Route one feed through it
drr feed add -t "My source" -u "https://example.com/x" -r mytelegram

# Make an external command the default for every feed
drr recipe set default -i "myfetch"

# Or override just one feed, without touching any recipe
drr feed upd 1 -i "myfetch --token=\$TOK"

# Preview with an ad-hoc ingest override (does not require a saved recipe)
drr preview "https://example.com/x" -i "myfetch --token=\$TOK"
```

### External command protocol

The SSRF guard is a hook inside drr's own HTTP client, so it does not reach a command: an external ingest command fetches on its own, and one that fetches the feed's URL (or any URL taken from feed content) must refuse private, loopback and link-local addresses itself.

The command receives a JSON **request** on `stdin` and must print a JSON **response** on `stdout`. `stderr` is passed through to the terminal — use it for logging; when the command fails, its last non-empty stderr line (about 300 bytes at most) is appended to the fetch error as `; stderr: <line>` (D106). The process environment is inherited, so `DRR_*` and any credentials already in the environment are available to the command, except `$DRR_CONFIG_INLINE`, which may hold every secret scope (see [Secrets](#secrets)); the `drr.yaml` [`secrets:`](#secrets) scopes the feed's recipe/override **grants** are merged in too (overriding any ambient value of the same name).

**Request** (stdin):

| Field | Type | Description |
|---|---|---|
| `url` | string | The subscription URL (the feed's URL). |
| `etag` | string | The `etag` your command returned last run (empty on first call). |
| `last_modified` | string | The `last_modified` your command returned last run. |
| `max_size` | int | Advisory cap (bytes) on what the command should buffer/return. |
| `max_asset_size` | int | Size cap (bytes) for any single file you self-host via a `#`-marker. **Honor it at download**: skip an over-cap file and leave its remote URL — the caller's upload step trusts the marker and no longer re-checks size. Absent/0 = no asset cap. |
| `asset_dir` | string | Persistent download cache for self-hosting files, shared by all feeds (see below). The command also **runs with this as its working directory**. Absent when self-hosting is off (e.g. `drr preview`). |

**Response** (stdout):

| Field | Type | Description |
|---|---|---|
| `not_modified` | bool | `true` if nothing changed since `etag`/`last_modified`; `items` is then ignored. |
| `etag` | string | Opaque cursor echoed back on the next request (optional). |
| `last_modified` | string | Opaque cursor echoed back on the next request (optional). |
| `items` | array | The articles (each item below). |
| `title` | string | The feed's own channel-level title (optional). Read by the reader's feed editor probe (`POST /api/resolve`) to pre-fill the title; the fetch loop ignores it — a stored feed's title is operator-owned. |
| `lang` | string | The feed's own declared language (optional), e.g. what `<language>`/`xml:lang` says. Applied to every item as the **lowest-priority** language source: an item's own `lang` and drr's auto-detection both win, so this only fills the short items detection abstains on. Region subtags and case are folded (`en-US` → `en`); a tag drr doesn't recognize stamps nothing. |

**Item:**

| Field | Type | Description |
|---|---|---|
| `guid` | uint32 | Stable per-item dedup key — an **FNV-1a 32-bit hash** (see below). |
| `title` | string | Article title. |
| `content` | string | Article HTML (then runs through the pipe pipeline). |
| `link` | string | Canonical article URL. |
| `published` | string \| null | RFC 3339 timestamp, or `null`/absent for dateless items. |

**The `guid` contract.** drr dedups and watermarks on `guid`, a 32-bit FNV-1a hash. Pick any *stable* per-item string (an upstream id, the permalink, …) and hash its UTF-8 bytes with FNV-1a — offset basis `2166136261`, prime `16777619`. The same input must always produce the same `guid` so a re-presented item dedups instead of duplicating.

**Example exchange.** drr writes exactly one request object to the command's stdin (one line, no trailing input):

```json
{"url":"https://example.com/x","etag":"","last_modified":"","max_size":5119999,"max_asset_size":25600000,"asset_dir":"/home/you/.cache/drr"}
```

The command reads it, fetches its source, and prints exactly one response object to stdout (whitespace is ignored; pretty-printed here):

```json
{
  "etag": "W/\"a1b2c3\"",
  "items": [
    {
      "guid": 3542072042,
      "title": "Hello world",
      "content": "<p>First post.</p>",
      "link": "https://example.com/123",
      "published": "2024-03-01T12:00:00Z"
    }
  ]
}
```

`guid` here is `fnv1a32("post-123")`. On the next run drr echoes `"etag":"W/\"a1b2c3\""` back in the request; reply `{"not_modified":true}` to report nothing changed, or `{"items":[]}` if the source is genuinely empty (both preserve dedup state).

**Behavior contract.**

- A **non-zero exit code** fails the fetch for that feed only (the error is recorded in the feed's `ferr`); all other feeds still fetch and commit.
- **Empty stdout is an error** — emit at least `{"items":[]}` (or `{"not_modified":true}`).
- stdout is capped at 64 MiB; exceeding it fails the fetch.
- The command is **unbounded by default** — no time budget; it runs until it exits or the whole run is cancelled (SIGINT/SIGTERM). The `--cmd-timeout` flag / `DRR_CMD_TIMEOUT` env (a Go duration; ≤ 0 = unlimited) opts into a budget, after which the command is killed and the fetch fails for that feed. The command must not block waiting for more stdin after consuming the single request object.
- `not_modified: true` (or a response with zero `items`) **preserves** the feed's dedup state, so a transient empty response won't drop it.

### Self-hosting files

For files drr can't fetch itself — images, video, or linked documents behind authentication, say — the command downloads the bytes and lets drr mirror them into the store. drr owns the store key and the upload, so the command needs no store credentials.

`asset_dir` is a **persistent directory shared by all feeds** that drr creates and never deletes (the files in it are another matter: see below), and **runs the command in** (its working directory) — so the command reads and writes files with relative paths, choosing its own layout inside (namespace as needed, since every feed shares the dir). The command:

1. Downloads a file into the working directory (checking first — if it already exists, skip the download). Do not expect a file you referenced in a *previous* run to still be there: drr removes a file once an article that referenced it is committed and the fetch cycle has ended (see below). The check-first rule still holds within a run, and after a run whose items drr did not store (a failed commit, a discarded result), where the files stay for the retry.
2. References it in item `content` with a **`#`-prefixed relative path**: a value that starts with `#` and names the downloaded file, e.g. `<img src="#/photo.jpg">`, `<video src="#/clip.mp4" poster="#/clip.jpg">`, or `<a href="#/report.pdf">`. (A plain `#fragment` that doesn't name a real downloaded file — an ordinary in-page anchor — is left alone.)

After the pipe pipeline runs, drr's automatic final step scans each item's `content` for the markers it honours (next paragraph) in `<img src>` / `<video src>` / `<audio src>` / `<video poster>` / `<a href>`, hashes the referenced file, uploads it under `assets/<2-hex>/<16-hex><ext>` — a 2-char shard directory, the first 16 hex chars (64-bit prefix) of the file's sha256, plus the original extension (e.g. `assets/ab/abcdef0123456789.jpg`) — **only if not already present**, and rewrites the marker to that key. Identical bytes dedup to one stored object across feeds and runs. A marker pointing at a missing file is left as-is (a broken reference, never a failed fetch).

**Which markers drr honours (D201).** A marker is a claim on a cache file, and drr uploads and then removes the file at the cycle's end, so it adopts only a marker whose producer was handed the asset dir:

- **An external ingest**: every marker in its items.
- **An external pipe step**: only a marker its output carries that no string of the item it read held (content, title, link, the raw entry), raw or with HTML character references decoded. A marker the step passed through, moved to another attribute or built from text it was given is the feed's, not the step's.
- **`#selfhost`**: the markers of the media it downloaded.

A marker in feed content, in a page `#readability` fetched, in content an external step passed through, or added by any other built-in step is left alone: never uploaded, never deleted. It must also sit where the upload step looks: `<img>`/`<video>`/`<audio>` `src`, `<video poster>` or `<a href>`. A `#`-value in `<source>`, `srcset` or a `data-*` attribute is never adopted, even if a later built-in step (`#unlazy`, say) moves it into a walked attribute. A marker whose remainder is over 4096 bytes is never adopted.

drr cannot tell a command's own markers from HTML it copied in or values it built from feed text, so it trusts them whole: a page the command fetched, an API's HTML body, a third-party page it puts in place of the content, or an anchor it composes from `#` and feed text (a table of contents' `<a href="#{id}">`, where a heading with `id="tg/chan/1.jpg"` makes the marker `#tg/chan/1.jpg`) all count as the command's claim. **A command that copies HTML it did not write, or builds a `#`-value from feed text, must strip or rewrite such values in those attributes.** A decoding the step does itself (percent-decoding, a second HTML decoding, case folding, base64) is not seen, so a marker produced that way counts as the step's own.

> **Asset processing.** If the operator configured `--asset-process` / `DRR_ASSET_PROCESS` (e.g. `webify -m 720`), every asset is piped through that command to transcode/shrink its bytes just before upload — so a file you self-host may be re-encoded (and the size cap applies to the processed output). It runs only when the asset's key is not stored yet (an asset already stored under its key is never re-processed) and is fail-soft: a command error keeps the original bytes, keyed by their own type (the extension their signature names, else the source extension), never by the processed format's (with `--asset-peek`, that key stays free, so a later run that references the source processes it again). By default the stored key keeps the *source* extension even if the format changes, and `/assets/` serves an asset as the type its key's extension names — so when processing changes the format, configure `--asset-peek`: its `extension` becomes the key's extension (and its `supported:false` skips processing). The dedup key always hashes the *source* bytes, so peek runs on every asset, and processing runs only while the key it decides is absent from the store.

Two dedup layers result: the **cache** (yours) avoids re-downloading; the **content hash** (drr's) avoids re-uploading. The cache root defaults to `$XDG_CACHE_HOME/drr` — override with `--cache-dir` / `DRR_CACHE_DIR`. It is disposable (the store is the source of truth), and the directory itself is never deleted. A file a committed article's marker consumed is removed at the end of its fetch cycle (one drr process runs one cycle at a time: the reader's fetch button and `drr_fetch` wait for the `--interval` loop's cycle, and it for theirs). A file referenced by a feed whose result drr discarded, or whose commit failed, stays for that feed's retry, even when another feed's committed article consumed it too — within that cycle: if a later cycle's committed article consumes it again before the retry runs, it goes, and the retry downloads it again. A result discarded because another fetch of the same feed stored it first has no retry, so its files wait for the age sweep. Everything else — a dropped item's media, an interrupted download, a declined corrupt asset, a kept file no retry used again — is swept when unused for longer than `--cache-max-age` (default 72h), by a sweep that runs once a day in the `--interval` loop (at the first cycle end of each UTC day) and at every run otherwise.

One exception: two drr *processes* sharing a cache dir (a `drr fetch` from the CLI, or the stdio `drr mcp`'s `drr_fetch`, beside `drr serve`) do not see each other's cycles, so one may remove a file the other's feed found and had not uploaded yet, and that article keeps its `#` marker instead of the file. Give a fetch run beside the service its own `--cache-dir`.

### Reference implementation

A minimal Python command. Replace the marked block with your real source; everything else is protocol boilerplate.

```python
#!/usr/bin/env python3
import os, sys, json, hashlib, urllib.request

def fnv1a32(s: str) -> int:
    h = 0x811C9DC5
    for b in s.encode("utf-8"):
        h = ((h ^ b) * 0x01000193) & 0xFFFFFFFF
    return h

req = json.load(sys.stdin)          # {"url", "etag", "last_modified", "max_size", "max_asset_size", "asset_dir"}
cache = req.get("asset_dir")        # None when self-hosting is off; else the cwd

def host(media_url: str) -> str:
    """Download media_url into the cache dir (the cwd) once; return its marker."""
    if not cache:
        return media_url            # no self-hosting: keep the original URL
    name = hashlib.sha256(media_url.encode()).hexdigest() + ".jpg"
    if not os.path.exists(name):    # cwd is the cache dir; relative path is fine
        urllib.request.urlretrieve(media_url, name)
    return "#/" + name              # drr uploads the file and rewrites this to assets/<hash>

# --- your source: produce rows of (id, title, html, link, iso_date | None) ---
img = host("https://example.com/photo.jpg")
rows = [("post-123", "Hello", f'<p>Hi</p><img src="{img}">', "https://example.com/123", "2024-03-01T12:00:00Z")]
# ------------------------------------------------------------------------------

items = [{
    "guid": fnv1a32(rid or link),   # any stable string -> uint32
    "title": title,
    "content": html,
    "link": link,
    "published": date,              # RFC 3339 string, or None
} for (rid, title, html, link, date) in rows]

json.dump({"items": items}, sys.stdout)
```

## Pipe Pipeline

Articles pass through a chain of mods during fetch. The pipe is defined per recipe and feeds reference a recipe by name (`-r/--recipe`); a feed may also carry its own feed-level pipe (`-p` on `feed add`/`upd`, repeatable; a lone `-p ""` clears it) which replaces its recipe's. The reserved `default` recipe seeds `["#sanitize","#minify"]`. The `#default` token expands inline to the next pipe down the chain: in a recipe's pipe, the `default` recipe's pipe (forbidden inside `default` itself); in a feed's pipe, the feed's effective recipe pipe.

Nothing requires `#sanitize`, and a pipe without one stores the feed's markup as fetched (the reader still sanitizes it on render). So does an external step placed after `#sanitize` (or after `#default`, which carries the inherited pipe's `#sanitize`): its output replaces the item, content included; and `#readability` placed there, whose fetched page replaces the content. All are accepted with a WARN, `pipe stores content #sanitize has not passed`, at the write that stores the pipe and once per process when a fetch cycle loads it (D115).

Before the first step, an item whose HTML could make the parser's tree explode (many distinct formatting elements left open, as a broken CMS can write them) is defused with a WARN: its formatting tags go, its text and links stay (D110). `#readability` likewise refuses such a page and keeps the item's content.

A pipe is compiled before any item runs through it (D125): an unknown built-in or a bad built-in parameter is refused by the write that stores it, and fails a fetch or preview that meets it, never an item. A built-in step that fails on an item, a crash (Go panic) included, drops that item with a WARN, as an external mod's failure does.

**Built-in mods:**

- `#sanitize` — HTML sanitization (bluemonday)
- `#minify` — HTML minification (tdewolff/minify)
- `#readability` — fetches an item's `Link` and replaces `Content` with the extracted article body (for teaser-only feeds; fail-open); with `source=content` it extracts from the page an earlier step put in `Content` and fetches nothing
- `#filter` — content-based item dropping (see [below](#filter))
- `#dedupmedia` — removes duplicate copies of the same image/video/audio within an article (WordPress featured-image-in-feed dupes, `-WxH` size variants, wp.com Photon proxies), keeping the richest copy and pruning emptied wrappers; inline emoji/spacer glyphs are exempt; place before `#sanitize` (e.g. `["#dedupmedia", "#default"]`) so its glyph heuristics see class/style attributes
- `#unlazy` — recovers lazy-loaded images before the sanitizer discards them: promotes `data-src`-style attributes to `src` on `<img>`/`<video>`/`<audio>`, fills a missing/placeholder `src` from the best `srcset` candidate, and unwraps `<noscript>` image fallbacks (dropping redundant ones); place before `#sanitize`, essential in pipes using `#readability`
- `#embed` — rewrites known-provider `<iframe>` embeds (YouTube incl. shorts/nocookie, Vimeo, Dailymotion, Spotify, TikTok, Twitch incl. clips, SoundCloud, Streamable, Bandcamp) into a linked thumbnail (when derivable — YouTube and Dailymotion only) plus a labelled text link, so the post's video survives sanitization as a link instead of vanishing; TikTok and Bandcamp link the normalized player page, the only target derivable from an embed URL that names no author/artist; unknown iframes are left for `#sanitize` to strip; place before `#sanitize`
- `#enclosure` — prepends media that rides outside the article body (RSS `<enclosure>`, Atom `<link rel="enclosure">`, `media:content`/`media:thumbnail` incl. `media:group`, `itunes:image`) as leading `<img>`/`<video controls>`/`<audio controls>` blocks; skips media already visible in the body; no-ops for external-ingest items; place before `#sanitize` (and before `#dedupmedia` if used)
- `#untrack` — strips tracking freight: beacon images (known endpoints or ≤2px declared), `utm_*`/`fbclid`-class query parameters from links and media URLs (other params preserved verbatim), and the trailing WordPress footer ("The post … appeared first on …", or the Spanish "La entrada … aparece primero en …" / "se publicó primero en …" / "La noticia … fue publicada originalmente en … por …") as the article's last block, also inside the elements that wrap it, with an `<hr>` it leaves last; place before `#sanitize` and after `#unlazy`
- `#strip` — removes boilerplate: `select="<CSS selector group>"` cuts what it matches, `block="/regex/"` a block whose whole text matches, and a guard keeps the article whole when a rule would remove too much of it (`max=<percent>`, default 25); a pipe holds at most one ([`docs/SELF-HOSTING.md`](../docs/SELF-HOSTING.md) section 13)
- `#ai name=<transform>` — rewrites the article through the Claude API into the card a stored transform declares; any failure leaves the article as it came, and a process with no `--ai-key-file` skips the feeds that use it ([`docs/SELF-HOSTING.md`](../docs/SELF-HOSTING.md) "AI transforms")
- `#selfhost` — downloads remote `<img>`/`<video>`/`<audio>` media → `#`-marker → existing upload step converts (`DRR_ASSET_PROCESS`) and self-hosts to `assets/`; network-bound + fail-open per asset; place after `#default` so only sanitizer-approved media is downloaded (e.g. `["#default", "#selfhost"]`)

**Custom mods** — any shell command that reads/writes JSON via stdin/stdout (see [External mod protocol](#external-mod-protocol)):

```bash
drr recipe set lower -p "jq '.content |= ascii_downcase'" -p "#default"
drr feed add -t "Feed" -u https://example.com/rss -r lower
```

The custom step comes before `#default` so that `#sanitize` still passes over what it writes; after
it, the write is accepted with the WARN above.

### External mod protocol

The SSRF guard does not cover an external mod either: a mod that fetches URLs must refuse private addresses itself.

A pipeline step whose first word is not a built-in `#`-token is run as an external mod (a new one is added from the CLI, as an [ingest command](#selecting-a-strategy) is): `/bin/sh -c <step>` is invoked **once per item**, with the process environment inherited, less `$DRR_CONFIG_INLINE` (plus the `drr.yaml` [`secrets:`](#secrets) scopes the feed's recipe/override grants, which override any ambient value of the same name) and `stderr` passed through to the terminal (use it for logging; on failure its last non-empty line, about 300 bytes at most, is appended to the error as `; stderr: <line>`, D106).

On the fetch path, an external mod gets `SRR_ASSET_DIR` pointing at the run's shared asset cache dir — so a mod may download or place a file there and reference it in `content` with a `#`-prefixed relative path, like an external ingest command ([above](#self-hosting-files)), except that a step owns only the markers its input did not already hold (D201); the automatic end-of-pipeline upload step then ships it to the store. Markers are resolved by name against that directory, so the environment variable is the whole contract: unlike external *ingest*, a mod's **working directory is always inherited** from drr's own process, on every path — a mod invoked by a relative path (`./mods/<name>.sh`) keeps working. `drr preview` leaves `SRR_ASSET_DIR` unset — a mod that places assets must detect that and pass items through untouched rather than writing markers nothing will ever upload.

**stdin** is the full item as a single JSON object (HTML-escaping disabled, so `<`/`>`/`&` are emitted verbatim):

| Field | Type | Description |
|---|---|---|
| `guid` | uint32 | The dedup key. **Immutable** — must be echoed back unchanged. |
| `title` | string | Article title. |
| `content` | string | Article HTML — the field most mods rewrite. |
| `link` | string | Canonical article URL. |
| `published` | string \| null | RFC 3339 timestamp, or `null` for dateless items. **Immutable.** |
| `raw` | object | The parsed feed entry, keyed by element name; each value carries the short keys `@` (text), `$` (attributes), `+` (children). Restored by drr after the round-trip, so a mod need not preserve it. |
| `lang` | string | Optional ISO 639-1 language hint (see below) — auto-detected **before** the pipeline runs (or declared by the ingest strategy, or falling back to the feed's own declared language), so a mod sees it filled for any article whose language was confidently detected *or* whose feed declares one. Absent when detection was uncertain (short text, low confidence) and the feed declared nothing usable. |

**stdout** is either the same JSON object back (with `title`/`content`/`link` optionally changed) **or** empty/whitespace — an empty result is a **no-op** that leaves the item unchanged (the opposite of an external ingest command, where empty stdout is an error). `guid` and `published` must be returned unchanged, and `raw` is restored by drr regardless of what the mod emits.

To **drop** an item (prevent it from being stored), emit `{"drop":true}` — or include it alongside other fields, e.g. `{"drop":true,"guid":…}`. A dropped item is silently discarded and its GUID is retained in the feed's seen window (D92) so it is not re-evaluated on the next fetch. Dropping is not an error; subsequent pipeline steps are skipped for a dropped item.

A mod (or ingest strategy) may also override the article's language by emitting `lang` with an ISO 639-1 code, e.g. `{"lang":"es"}`. The field rides the pipeline (readable by later mods — `#filter keep_lang` decides from it) and is stored with the article (`g` in its member). drr detects it automatically **before** the pipeline runs (unless the ingest strategy declared one — a declared value is never overwritten), with one re-attempt after the pipeline for items whose content a step like `#readability` grew past the detection gate. Where detection abstains — its gate is deliberately conservative, so short microblog-style posts routinely go unstamped — the **feed's own declared language** fills in as a last resort (RSS `<language>`, Atom `xml:lang`, or `lang` from an external ingest strategy), region subtags folded and unrecognized tags ignored. Precedence, strictly: an item's declared `lang` > a confident detection > the feed's declaration; a stored article's `lang` is therefore empty only when all three stayed silent.

**Example.** For one item from a `#feed` source, drr writes this object to the mod's stdin (pretty-printed). `raw` mirrors the parsed feed entry — element name → list of occurrences, each `{@: text, $: attributes, +: children}`; it is `null` for items from an external ingest command, which don't populate it:

```json
{
  "guid": 3542072042,
  "title": "Hello world",
  "content": "<p>First post.</p>",
  "link": "https://example.com/123",
  "published": "2024-03-01T12:00:00Z",
  "raw": {
    "title": [{ "@": "Hello world" }],
    "link": [{ "@": "https://example.com/123" }],
    "guid": [{ "@": "post-123", "$": { "isPermaLink": "false" } }],
    "description": [{ "@": "<p>First post.</p>" }],
    "pubDate": [{ "@": "Fri, 01 Mar 2024 12:00:00 GMT" }],
    "category": [{ "@": "tech" }, { "@": "news" }]
  }
}
```

To uppercase the title, the mod prints the same object back with only `title` changed — it may drop `raw` (drr restores it) but must echo `guid` and `published` unchanged:

```json
{"guid":3542072042,"title":"HELLO WORLD","content":"<p>First post.</p>","link":"https://example.com/123","published":"2024-03-01T12:00:00Z"}
```

Printing nothing (or only whitespace) leaves the item exactly as received.

**Behavior contract.**

- stdout is capped at 64 MiB; exceeding it errors.
- The command is **unbounded by default** — no time budget; it runs until it exits or the whole run is cancelled (SIGINT/SIGTERM). The `--cmd-timeout` flag / `DRR_CMD_TIMEOUT` env (a Go duration; ≤ 0 = unlimited) opts into a budget, after which the command is killed.
- A **non-zero exit code**, an **unmarshalable** stdout, or a mod that **changes `guid` or `published`** does *not* fail the feed: drr logs a WARN and **drops just that one item**, then continues with the rest of the batch.

A minimal reference mod — lowercase every title — using `jq`:

```bash
drr recipe set lower -p "jq -c '.title |= ascii_downcase'" -p "#default"
drr feed add -t "Feed" -u https://example.com/rss -r lower
```

### #filter

`#filter` drops items that match (or fail to match) configurable predicates. A dropped item is never stored, but its GUID is retained in the feed's seen window (D92) so it is not re-evaluated on subsequent fetches.

**Parameters** (all optional; an item is dropped if it satisfies **any** active condition):

| Parameter | Form | Effect |
|---|---|---|
| `drop_title` | `/regex/[i]` | Drop when title matches the regex |
| `keep_title` | `/regex/[i]` | Drop when title does **not** match the regex |
| `drop_content` | `/regex/[i]` | Drop when content matches the regex |
| `keep_content` | `/regex/[i]` | Drop when content does **not** match the regex |
| `drop_link` | `/regex/[i]` | Drop when the item's link matches the regex (an empty link is kept) |
| `keep_link` | `/regex/[i]` | Drop when the item's link does **not** match the regex (an empty link is dropped) |
| `min_words` | integer | Drop when plain-text word count of content is below N |
| `keep_lang` | ISO 639-1 codes | Drop when the item's `lang` is set and **not** in the list |

Regex syntax: `/pattern/` or `/pattern/i` (flag `i` = case-insensitive). A malformed regex or unknown parameter is a hard configuration error. The word-count check (`min_words`) runs against the raw content string including any HTML tags. Parameters are split on whitespace, but the split is quote-aware: a double-quoted span keeps its spaces and the quotes are removed. So a regex with a literal space is written with the value quoted, `drop_title="/breaking news/"`, or with a whitespace metacharacter, `drop_title=/breaking\s+news/` or `drop_title=/breaking[ ]news/`; unquoted, `drop_title=/breaking news/` splits in two and is refused. For the same reason a literal double quote `"` cannot appear in a regex value: a balanced pair is removed, not refused (`drop_title=/"best"/` is the regex `/best/`), and an unbalanced one is refused as "unterminated quote in parameters"; write it as `\x22`: `drop_title=/\x22best\x22/`. The link regexes see the link exactly as the feed gave it.

`keep_lang` does no detection of its own: it reads the item's backend-internal `lang` field — auto-detected before the pipeline runs, declared by the ingest strategy or an earlier mod, or inherited from the feed's own declared language when detection abstained (see the external mod protocol above). **Fail-open**: an item whose `lang` is empty (short post, uncertain detection, feed declaring nothing) always passes — the failure mode is a stray foreign article surviving, never a wanted article lost. Because the decision reads `lang`, a declared value is authoritative even when it contradicts the text, and content fetched mid-pipe (`#readability`) does not influence it. Codes are ISO 639-1 (`en,es`), matched case-insensitively and ignoring any region subtag — `EN`, `en-US` and `en` all mean the same thing, on both sides of the comparison, so a strategy that copies an RSS `<language>` verbatim still matches. A macrolanguage code admits every variety detection reports under it: `keep_lang=no` keeps Norwegian in both `nb` (Bokmål) and `nn` (Nynorsk). An unknown code is a hard configuration error, caught when the pipe is saved.

```bash
# Create a recipe that filters sponsored posts and low-word articles
drr recipe set filtered -p "#filter drop_title=/^(sponsored|ad):?/i min_words=100" -p "#default"
drr feed upd 3 -r filtered

# Create a recipe that keeps only golang articles
drr recipe set golang -p "#filter keep_title=/golang/i" -p "#default"
drr feed upd 5 -r golang

# Keep only English and Spanish articles
drr recipe set eng-es -p "#filter keep_lang=en,es" -p "#default"
drr feed upd 7 -r eng-es
```

**Recipe model.** Processing config lives in named `{ingest, pipe}` recipes (`drr recipe set/ls/show/rm`). Feeds reference one by name (`-r/--recipe`); empty or absent ⇒ `default`. Each axis (ingest, pipe) falls back to the `default` recipe independently. The `#default` token in a recipe's pipe expands inline to the `default` recipe's pipe (forbidden inside `default` itself).

For example, with `default` pipe `[#sanitize, #minify]` and a recipe `[#default, #selfhost]`, feeds using that recipe run `#sanitize → #minify → #selfhost`.

**Default recipe.** The `default` recipe is always present (seeded `["#sanitize","#minify"]` on a fresh store). Update it via `drr recipe set default -p "#sanitize" -p "#minify"`. To extend it, create a named recipe that uses `#default`: `drr recipe set heavy -p "#readability" -p "#default"`. To opt a feed into a completely different pipeline without touching `default`, assign a recipe with the desired pipe and no `#default`.

## Serving

`drr serve` listens on `127.0.0.1:8089` (`-a/--addr`, `DRR_SERVE_ADDR`) and answers:

- `/` and the hashed bundle files: the embedded reader (`index.html`);
- `/api/*`: the read API (`GET /api/state`, `/api/list`, `/api/article/{id}`; `POST /api/read`,
  `/api/read/lane`, `/api/saved`) and the admin API the reader's Settings page calls;
- `/assets/<key>`: the self-hosted media, with a Content-Type from a fixed extension table, a
  `sandbox` CSP and immutable caching.

Every route requires a loopback `Host`, so a reverse proxy must rewrite it
(`header_up Host localhost:8089`), and `/api/*` answers only `fetch()`-shaped requests. drr has no
authentication of its own: put it behind an authenticating reverse proxy, as
[`docs/SELF-HOSTING.md`](../docs/SELF-HOSTING.md) describes. The routes, statuses and headers are
spec §4 and §2.6.

## Store maintenance

- `drr store check` reads `drr.db`'s integrity, every article body's gzip framing against its
  recorded uncompressed length, the title index, every counter, every asset reference count against
  the articles that reference the key, `ab` and the watch hits, in one read transaction of SQL only
  (no body is inflated), and exits 4 on an inconsistency; it also lists `assets/` for the
  atomic-write leftovers a killed process stranded (`<key>.tmp.<pid>.<n>`), each a warning.
  `--repair` rewrites, in one write transaction, every counter, the watch hits' read flags, every
  existing asset reference count and the title index, and deletes orphan watch hits and orphan
  article asset rows; then it sweeps unreferenced assets and the leftovers older than 24 h, checks
  again, and merges the rebuilt title index. It refuses, writing nothing, when the integrity check
  fails or a body is damaged.
- `drr store backup DIR [--assets]` writes `DIR/drr.db`, one consistent snapshot of the database
  (SQLite's `VACUUM INTO`, without its free pages), while drr serves and fetches. The file appears
  only complete (written under a temporary name, fsynced, then hard-linked or renamed into place),
  and a `DIR` that already holds a `drr.db` is refused. `--assets` hard-links (or, across filesystems, copies)
  every asset the snapshot references into `DIR/assets/`; a referenced file already gone is a
  warning on stderr, and the command still exits 0. The copy is a new instance (D99): readers
  adopt a restore of it as a replacement, dropping their caches and queued marks. Restore `drr.db`
  and `assets/` from the same `DIR`; [`docs/SELF-HOSTING.md`](../docs/SELF-HOSTING.md) §7 has a
  daily cron line and the restore.
- `drr store vacuum` rebuilds `drr.db` without its free pages (SQLite's `VACUUM`, then a WAL
  checkpoint) and prints `drr.db: <before> → <after> bytes`: the one way the file shrinks after a
  large deletion, and drr never runs it on its own. It holds the write lock for the whole run
  (seconds per 100,000 articles) and needs about twice the file free: run it with drr stopped or at
  a quiet moment.
- `drr asset heal <key> <file>` overwrites one `assets/` object in place (the one write that reuses
  an asset key) and books its new size; `--create` allows a key that does not exist,
  `-n/--dry-run` reports the old and new size and the type `/assets/` serves it as. Readers that
  already cached the old bytes keep them until their cache drops the entry.
- `drr store export` / `drr store import` are the configuration backup, as JSON or (`-f yaml`, the
  form `drr store edit` writes; `import` reads either): feeds (matched by URL on
  import), recipes, watch rules, AI transforms, the category tree with its sources and the
  relevance profile, and the default duplicate window — no articles, fetch state or read state
  (`drr store backup` copies those). An srr export imports too; its syndication slots are ignored
  with a warning.
- `drr feed rm` refuses a feed that still has articles unless `--force`, because its articles,
  ★ Saved ones included, go with it; `-n/--dry-run` reports both counts.
