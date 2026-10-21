# drr — a server-read fork of SRR

**Status:** design approved section by section on 2026-10-05; this document is the written spec. Revised
the same day twice: after a three-lens adversarial review (code facts, gaps, feasibility), then after a
six-lens simplification/optimization review whose 28 accepted changes and three operator answers are
folded in. Amended 2026-10-18 for D74: the article bodies moved from packs into their SQLite rows
(schema version 2), and the storage text of §2.3, §2.4, §3, §4.1, §6 and §8 describes drr as built;
the pack-era decisions and measurements it replaces are kept as history where they explain a choice.
Amended again the same day for D75: a fetch cycle commits each feed in its own short write
transaction as soon as that feed is ready, and a cycle-end session stamps `fetched_at`, evicts,
expires and sweeps (§2.3, §2.4, §3.3–§3.5, §8); the single write phase this replaces is kept as
history. Amended for D77: schema version 4 keeps each body in its own `bodies` row, written and
deleted in the transaction of its article row (§2.3, §2.4, §3.2–§3.5, §8). Amended for D78: FTS5
merges its segments in budgeted rounds of their own after the cycle end, `drr store backup` and
`drr store vacuum` are new, and stranded asset temp files are swept store-wide (§2.3, §2.4,
§3.3, §3.5, §3.6, §11). Amended for D92: schema version 5 moves each feed's boundary-GUID snapshot
(`feeds.bg`) into the `seen` table as a `window` bit (§2.4, §3.3, §3.4, §6, §8).
**Repo:** `~/ws/drr` (new). This file lives in srr's git-ignored `docs/superpowers/specs/` until the
drr repo exists, then becomes drr's first commit.

## 1. Purpose and decisions

SRR keeps its read path static on purpose (`docs/STATIC-ENGINE-DECISION.md`). drr is the fork that
takes the other branch of that decision: **the reader talks only to drr's own API** for store data.
The operator wants all four of:

- **Simplicity**: delete the static engine (binary idx mirror, meta blooms, delta tail, manifests,
  GC, service-worker cache reconciliation, the static e2e contract layers).
- **New capabilities**: server-side title search, read state held on the server and shared by every
  device, server-side filtering.
- **A faster reader**: one request per view, not per pack.
- **Privacy / a single gate**: no publicly addressable store objects; every read goes through one
  authenticated API.

Decisions taken by the operator:

| Topic | Decision |
|---|---|
| Fork model | Hard fork, new repo `~/ws/drr`, diverges freely; no upstream merges expected |
| Name | `drr`: binary, Go module, configuration env prefix `DRR_`, unit, data dir |
| Data | One-shot importer from an srr store; drr runs **beside** srr; srr untouched |
| State import | **None**: no read positions, ★ Saved or preferences are imported |
| Users / auth | Single user; auth at the reverse proxy (Caddy + Authelia); drr binds loopback |
| Storage | **SQLite** for config + metadata + read state; article bodies as **one gzip member per article**, in **packs of concatenated gzip members** until D74 moved each member into its SQLite row (D77: into its own `bodies` row) |
| Titles | Stored in SQLite (the list's covering data; search needs them); ~80 B each, ~8 MB for the 98k-article archive |
| Search | SQLite FTS5 over **titles only**, `unicode61` tokenizer (**words + prefix**), matches listed newest first (fetch order, D87); **a query needs a word of 3+ letters** |
| Read state | **Per-article read flags** + a server-side ★ Saved set |
| Landings | **Every landing marks read on landing; a lane entry shows the not-started placeholder** (2026-10-19, D79, §5.2). Until then a resume class — a lane switch's landing, a restored `#pos`, the player's jump-back, the split pane's follow-up — never marked on landing and was marked when the next reading landing in the same view landed on a later member |
| Offline | **Light**: app shell, responses already viewed, the ★ Saved queue; marks made offline queue and replay |
| Media | **Store reads only** go through the API; third-party feed media keeps loading directly |
| Dropped | Multi-store mounts; S3/SFTP/HTTP backends + inbox producers; separate shell release (`srrf.tar.gz`, `srr frontend update`); syndication `out/` |
| Approach | **Evolve the existing reader**: swap the engine underneath the fetch pipeline, make `data.ts` an API facade, rewrite read state and lanes around server flags, delete the static machinery |

Decisions taken while writing this spec (§11 lists them with their reasons): Windows builds are
dropped; read flags are global; a watch badge counts unread hits; ★ Saved keeps srr's queue order,
its articles never expire, and deleting a feed deletes its saved articles; mark-all-read is not
offered for ★ Saved or search; search ignores Show-read; frontier-only conveniences are removed; the
importer copies assets; v1 has no compaction.

Out of scope: replacing srr / cutover, multi-user, SSE push, a media proxy, full-text search over
article bodies, importing device state, syndication, remote storage backends, inbox producers,
multi-store, Windows.

## 2. Shape of drr

### 2.1 Repository and names

- Created by `git clone ~/ws/srr ~/ws/drr` **after** the 2026-10-05 srr security fix (§9) is on srr's
  local main, so drr inherits it; the fork commit is tagged `drr-fork-point`. Full history is kept. No
  GitHub repo is created and nothing is pushed until the operator decides (visibility included).
- Renamed so nothing collides with srr on the same box: Go module `srr` → `drr` (69 import sites;
  `scripts/coverage-floors.tsv` area regexes match `^srr/…`), binary `drr`, kong app name, config
  `$XDG_CONFIG_HOME/drr/drr.yaml` and `/etc/drr`, cache dir, default data dir `/srv/drr`, default
  listen address `127.0.0.1:8089`, README.
- **Configuration inputs** get the `DRR_` prefix: every kong `env:` tag, `backend/flags.go`'s env
  lookups and `SRR_CONFIG*`. **Not renamed**, and pinned by a test: the names drr *exports* to child
  processes — `SRR_ASSET_DIR` for external pipe steps (`mod/main.go`), `SRR_NOTIFY_*` for the notify
  hook (`notify.go`) — and secret names inside `secrets:` scopes (e.g. `SRR_TG_*`), which are user
  data passed through verbatim. srr-toolbox scripts read these.
- HTTP User-Agents: `main.go`'s `SetUserAgent` default and `ingest/main.go`'s (both carry
  `+https://github.com/gllera/srr`; pinned by `ingest/feed_test.go`), plus `mod/selfhost.go`'s and
  `mod/readability.go`'s `SRR/1.0`. They become `drr`; the contact URL is decided with the repo.
- Release `PLATFORMS` becomes `linux/amd64 linux/arm64 darwin/amd64 darwin/arm64`. Windows is
  dropped: pack rotation fsynced a directory (§3.3, until D74 removed the packs) and ingest/pipe
  commands run through `/bin/sh -c`.

### 2.2 One process, embedded reader

`drr serve` is the whole runtime: the read API, the admin API, the reader, `/assets/*` and the fetch
loop (`--interval`). CLI commands and `drr mcp` (stdio) open the same database directly; with
`--mcp-token-file`, `drr serve` also answers the MCP tools at `/mcp` (D91).

The reader is the one document (D81). srr's admin console (`admin.html`, three hash-addressed tabs:
Feeds, Recipes, Tools) is retired; its surfaces live inside the reader, each opened from where its
subject already is. Part A of the admin integration (D80) had kept the two documents and linked them
(admin's `#feeds/<id>`, its "Reader" link, the feed card's "Manage in Admin…"); Part B folded the
console in, and because its phases shipped as one change set nothing ever linked to `admin.html`,
there is no redirect and the reader's hash grammar (§5.3) did not grow.

- **Feeds** are the picker's **Manage face** (D82). The picker has two faces that share only the list
  container and the close chevron. The **Filter face** is the reader's: the title `Feeds ×N` (the
  store-wide unread count; a tap picks the All lane), ★ (a modifier on the lane, pressed while
  the lane is a saved lane, the panel staying open: from All the plain ★ Saved queue, from a feed
  or tag lane that lane's saved set, from a saved lane back to its scope — the plain queue to
  All — and from a watch lane or a search the plain queue; absent while nothing is saved, D83,
  D84) and Show read in the header, the "Filter feeds…" box, then the tag groups, the watch
  rules and the feeds with their unread counts — no All or ★ Saved row (D83) — a row tap
  picking the filter (the Info row mode, its ⓘ toggle, the feed info card, the watch-rule card and
  the ★ Favorites row mode with its lane are gone). While the lane is a saved lane the Filter face
  is its **saved face** (D84): the title's count is the saved total (its tap the plain queue), the
  rows are only the feeds with a saved article, badged with their saved counts (a tag's the sum of
  its kept feeds, every group open), there is no WATCH group and Show read is hidden (the set
  ignores it), the scope's row wears the active tint (the title when there is none), and a row tap
  opens that feed's or tag's saved set, ★ staying pressed. The
  **Manage face** is the operator's: `Manage feeds` (the title, a tap opening the store card) and
  "Add feed…" in the header, a "Find a feed…" box, then every feed exactly once under plain tag
  captions (a caption tap opens that tag's rollup card; "Untagged" is a caption with no card), each
  row with its source dot, title and host, an unhealthy feed's title tinted by grade (its sentence in
  the tooltip, the feed card's status line carrying the detail). No counts, no scope chips, no
  WATCH, and independent of "Show read" (never-fetched and fully read feeds are
  listed). Its only entry is the settings menu's **Manage feeds…**; closing the panel leaves it, and
  the toolbar's filter button always opens the Filter face. A feed row tap opens the **feed card**,
  the one feed dialog: admin's fields (title, URL + probe, tag, recipe, no-title, expiry, dedup
  days/title, the Advanced fold: ingest, pipe steps, secret scopes; Tag and Recipe side by side),
  then the status and content lines (§5.3), Save, Delete (confirmed; the question states how many of the feed's articles are
  in ★ Saved) and Preview. Of admin's health board only the store pulse survives, on the store card
  (§5.3); the grade-filter toggles are gone, the picker's grade tints and type-to-filter covering them.
- **Recipes…** and **Maintenance…** are two items of the settings menu, each a dialog; **Manage feeds…**
  beside them opens the picker on its Manage face (`picker.openManage()`, the face's only door). The
  menu reads in four groups by scope — this lane, this device, the server, help — separated by rules.
  Recipes holds
  the table, the recipe editor and the preview panel (the sandboxed `srcdoc` iframe admin used, inert
  under the reader CSP too). Maintenance holds "Fetch all" with its per-feed log, OPML import (the
  dry-run review sheet, then `/api/feeds/apply`) and export, the config export, the dedup pool, the
  generation readout, the store check and the server and reader versions; the two exports are the
  only navigations a management surface makes.
- The surfaces read `GET /api/overview` **lazily**, when they open, through one snapshot module
  (`frontend/src/js/manage/overview.ts`: one in-flight read shared by concurrent callers), and write
  through the reader's own transport (`api.ts` grows `apiRequest`; it stays `model.sessionExpired`'s
  one writer, so a redirect or a 401 during a save raises the session prompt). They never write
  `model.*`: every mutation ends in `refresh.requestRefresh()` and a re-read of the snapshot, which is
  how the picker learns of a renamed or added feed, with no reload.
- The dialogs are native `<dialog>` elements opened with `showModal()`
  (`frontend/src/js/manage/kit.ts`; built per open, removed on close), not the reader's `.srr-dialog`
  overlay: they stack (a confirm over the editor, a preview over Recipes), the browser traps focus and
  the rest of the page is inert. Their Escape is claimed, so the reader's keymap stands down and the
  picker beneath stays open; every other key stops at the dialog. Their CSS is admin's, ported under
  the scope `dialog.srr-mdlg` (`frontend/src/manage.css`) with its class names and its own tokens;
  nothing in it matches outside a management dialog.

Embedding (the Go module root is `backend/`, and `go:embed` cannot reach outside it):

- `build-fe` writes `dist/drrf/`. A make step copies `dist/drrf/*` except `*.map` into
  `backend/webui/dist/` (git-ignored).
- `backend/webui/embed_real.go` (`//go:build webui`, `//go:embed all:dist`) and
  `backend/webui/embed_stub.go` (`//go:build !webui`, a committed one-page stub).
- Untagged builds — vet, test, race, coverage, fuzz, golangci-lint, `gen-ts`, `generate-check` — use
  the stub and need no Node toolchain. `build-be` and `release-bins` pass `-tags webui` and depend on
  `build-fe`; `release.yml` runs `build-fe` before `release-bins`. A `-tags webui` test, run by
  `build-be` right after it builds, asserts that the embedded `index.html` is not the stub and
  references a hashed `frontend.*.js`.

### 2.3 SQLite and writer exclusion

- **Driver**: `modernc.org/sqlite` (pure Go, FTS5 compiled in), so every target builds with
  `CGO_ENABLED=0`. At open, drr creates a temporary `fts5` table with the production tokenizer and
  refuses to start if that fails; a unit test does the same.
- **Pragmas** on every connection (with modernc, the DSN `_pragma=`): `journal_mode=WAL`,
  `busy_timeout=15000`, `synchronous=FULL`, `foreign_keys=ON`, `journal_size_limit=16777216`. The WAL
  may grow to the size of the largest single transaction while it runs; the limit trims it at the
  next WAL reset, and closing the last connection deletes it. Measured and rejected under D76, each
  against the 1M store with no gain worth its cost: another page size, `cache_size`, `mmap_size`,
  `synchronous=NORMAL`, `ANALYZE`/`optimize` and a statement cache. (A bodies side table, rejected
  then too, became schema version 4 under D77, §3.4: the lane mark it speeds up had to come back
  under its ceiling.)
- **Reads** use a pool of `GOMAXPROCS` connections, each request in its own read transaction.
- **Writes** use a pool of exactly one connection (`SetMaxOpenConns(1)`, which is the in-process
  queue) and always `BEGIN IMMEDIATE` (a deferred read→write upgrade fails with
  `SQLITE_BUSY_SNAPSHOT`, which `busy_timeout` does not retry).
- **SQLite's write lock is the only writer exclusion**, in-process and across processes (serve, CLI,
  `drr mcp`); `busy_timeout` is the cross-process wait. `SQLITE_BUSY` or the request context's
  deadline answers 409 / "store busy" on every write route, read-state routes included. There is no
  lock file, flock, mutex, lease or global `--force`; the kernel releases SQLite's locks when a
  process dies. Every write, the article bodies included (D74), is one SQLite transaction, so its
  `COMMIT` is the whole crash argument (§3.3).
- Right after `BEGIN IMMEDIATE`, every write transaction checks that `PRAGMA user_version` equals the
  compiled schema version and that `stat(<data>/drr.db)` still has the `(dev, ino)` recorded at open;
  on a mismatch it rolls back and the process exits non-zero.
- **Invariants**:
  - No write transaction does network I/O or runs ingest, pipe or asset commands; members are
    compressed and asset keys collected before `BEGIN`.
  - No code opens `drr.db`, `-wal` or `-shm` except through SQLite (POSIX locks drop when any fd on
    the file closes).
  - Write transactions stay short against `busy_timeout`: a fetch cycle writes one transaction per
    feed, holding that feed's batch only (D75), and its expiry deletes at most 5,000 rows in total,
    in the cycle-end session, feeds taken in id order (a feed the cap did not reach waits for the
    next cycle; until D75 the budget was per write phase). A feed deletion runs in sessions of at
    most 5,000 rows each, the feed row going with the last (§3.5, D77). FTS5 merges its segments in
    rounds of their own, each one short transaction of about 256 leaf pages (§3.3 step 6, D78).
    `store check --repair`, `drr store vacuum` (D78) and a `POST /api/read/lane` over a large
    backlog are the long write transactions. The first two are operator actions; marks made
    meanwhile 409 and are retried by the outbox (§5.4).
- **Read-state writes** (`POST /api/read`, `/api/read/lane`, `/api/saved`) are ordinary write
  transactions touching only SQLite rows. Behind a fetch commit they wait for its transaction (about
  80 ms for a 5,000-article batch, measured when the bodies were still pack writes; since D75 a
  fetch commit holds one feed's batch); a mark alone takes about 0.4–2.4 ms.
- The fetch fan-out copies the feed rows and seen entries it needs, then **ends its read
  transaction before any network I/O** (a read transaction held across minutes of fetching would pin
  the WAL and block checkpoints).

### 2.4 Kept, re-plumbed onto SQLite

- **The fetch pipeline** (`feed.go`, `ingest/`, `mod/`, `processing.go`) and its FET5 shape: the
  network fan-out runs lock-free against copied rows, then **each feed's own short write
  transaction** re-reads its row and folds its results back, as soon as that feed is ready (D75,
  §3.3; until D75 one write transaction after the whole fan-out did this for every feed).
  `applyFetched`'s guards are kept: discard when the feed was deleted, its URL changed, or
  another fetch advanced its fetch state (`wm`, `etag`, `last_modified` and the health
  fields) or moved its dedup window since the snapshot. The window is no longer fetch state (D92):
  the guard compares it up to its fingerprint (the count, the sum and the sum of hi16·lo16 products
  of the feed's `window = 1` hashes), since two fetches in one second (`last_ok` is a unix second)
  can leave the fetch state as they found it. Their helpers (`inboxState`, `fetchState`, `applyTo`, `equal`) move
  from `inbox.go` into `cmd_fetch.go` before `inbox.go` goes.
  srr's relative `ab` charge (`priorAssetBytes`) is replaced by §3.4's `asset_refs.size` rule.
- Recipes and scoped secrets (SEC5), the dedup seen pool (`dd`/`dt`, the `window` bit, flood cap, eviction),
  per-feed expiry, watch rules, OPML import/export and `feed apply`, the notify hook, the admin
  console, the MCP tools (19, stdio and `/mcp` in `serve`, D93, D94), `store export/import` (minus the syndication member).
- **`drr art`** keeps srr's flags (`-i -g -l -b -q -s -u`) and JSON shape
  (`{articles:[{x,f,a,p,t,l,c,g}], total, next_cursor}`), reimplemented on SQLite; it and MCP
  `srr_list_articles` keep **substring** title matching via `foldSearchText` (the reader's search
  is separate, §4.3).

CLI and flag changes:

- `frontend` and `syndicate` are gone; `store compact` is removed; `drr import srr` (§6) and
  `drr store migrate` (§3.4) are new; `gen-ts` emits API DTOs (§5.1). `drr store backup DIR
  [--assets]` and `drr store vacuum` are new too (D78): the backup is an online snapshot of
  `drr.db` by `VACUUM INTO`, which reads one snapshot and takes no write lock, written under a
  temporary name in `DIR`, fsynced and only then hard-linked to `DIR/drr.db`, or renamed to it after
  a second check where hard links fail (no crash leaves a partial one; neither replaces an existing
  file, but for the rename's window of two system calls); the copy gets a new `instance` before it
  is published (D99), so a restore is adopted as a replacement (§4.4) and an id it hands out
  again is never served from a reader's cache of the old instance; and with `--assets` every asset key the
  snapshot's `asset_refs` references (`n > 0`) is hard-linked into `DIR/assets/` (copied only across filesystems; a link failing on one is an
  error, D98); a
  referenced file already swept is a warning, the only report of it (`store check` stats no asset
  file). The vacuum is SQLite's `VACUUM` on the write connection, then a WAL checkpoint, and prints
  the file's size before and after (§3.5).
- `inspect` becomes **`drr store check`**, SQL only (plus a listing of `assets/` for stranded temp
  files, §3.6) and all in **one read transaction** (D74):
  `PRAGMA integrity_check`; each article's body: an article without a `bodies` row has lost it,
  and its framing is read as `length(body)`, its first two bytes and its last four: a body under 18
  bytes or not starting `1f 8b` is not a gzip member, and a member whose little-endian ISIZE trailer
  differs from the row's `isize` is damaged; a `bodies` row whose article does not exist; the FTS
  rowid set against `articles.id`, both ways; per feed `total`, `unread` and `cb` against `count(*)`,
  `sum(read = 0)` and `sum(isize)` over its rows, and `ab` against
  `SELECT owner_feed, SUM(size) FROM asset_refs WHERE n > 0 GROUP BY owner_feed`; per watch rule
  `total`/`unread` against its hits; hits naming a rule or an article that does not exist, and hits
  whose `read` disagrees with `articles.read`; an `asset_refs` row whose key is not an asset key, or
  whose `n` differs from the count of live articles' `article_assets` rows for the key; an
  `article_assets` row whose article does not exist. A referenced key with no `asset_refs` row is
  reported, not an error (§3.5). No body is inflated: a body is written in the same transaction as
  the row it describes, so the pairing, its framing and `isize` are what can disagree, and
  page-level damage is `integrity_check`'s. **`--repair`** refuses, writing nothing, when
  `integrity_check` fails, a body is damaged or an article has no body (nothing can recreate a
  body, and the `cb` it recounts sums `isize`, which a damaged or missing body leaves unverified);
  otherwise it is one write transaction that rewrites every counter and every hit's `read`, deletes
  orphan hits, orphan `article_assets` rows and orphan `bodies` rows, sets every existing
  `asset_refs.n` to its live count (it creates no `asset_refs` row) and rebuilds `articles_fts`
  (DELETE, then reinsert
  `foldSearchText(title)`; D54), then sweeps and checks again; it is an operator action
  (`POST /api/store/check` runs the check only). (Before D74 the check also compared every row with
  its member in the packs and reported an in-flight append's bytes as crash residue.)
- `fetch` loses `--spool`, `--spool-name`, `--inbox-producers`; the global `--force` goes; `-o` takes
  a local data directory only (no `s3://`, `sftp://`, `http(s)://` or `stores:` aliases);
  `--keep-manifests`, `--max-deltas`, `--max-delta-bytes` and `--pack-size` go. `store import` of an
  srr export carrying an `out` member ignores it with a warning.

### 2.5 Deleted

- Static engine: `idx/`, `meta/` and its blooms and summaries, the delta tail, manifests and
  `names`, `root.go` and the v1 migration, the K-manifest GC, `idx_layout*`, the binary decoders in
  `format.gen.ts`, `cmd_inspect*`, `cmd_compact.go`, `lock.go`.
- Dropped features: `store/s3.go`, `store/sftp.go`, `store/http.go` (only the local filesystem
  remains), `inbox.go` (after its fetch-state helpers move, §2.4), `cmd_syndicate.go` and
  `db_out.go`'s syndication, `cmd_frontend.go`, multi-store (`mounts.ts`, peer refresh, SW
  multi-root), `/sync` (`serve_sync.go`, `sync.ts`).
- Tests that exist only for the static contract: `e2e/contract`, the static parts of `e2e/browser`,
  `e2e/stress`, the pack chaos/crash harnesses, idx fuzzers. Each is deleted in the §10 step that
  makes it unrunnable, and its §8 counterpart lands no later than the step that builds what it tests
  (§10 names both).

### 2.6 Security baseline

Inherited from the srr fix and kept as invariants:

0. **Every route** requires a loopback `Host` (`localhost` / `127.0.0.1` / `::1`), and a request
   carrying an `Origin` without `Sec-Fetch-Site: same-origin` must have a loopback `Origin`
   (srr's DNS-rebinding/CSRF guard, unchanged).
1. **`/api/*` only** accepts `fetch()`-shaped requests: `Sec-Fetch-Dest` absent, or `empty` with
   `Sec-Fetch-Mode` `cors`/`same-origin` (or absent). The single exception is a `GET`/`HEAD`
   `document` navigation to exactly `/api/export`.
2. **Non-API routes** — the shell (`/`, `/index.html`, hashed `*.js`/`*.css`, `sw.<hash>.js`,
   `manifest.webmanifest`, icons) and `/assets/*` — are `GET`/`HEAD` only (405
   otherwise) and side-effect-free; the fetch-only rule does not apply to them.
3. No GET route has a side effect; writes are POST/PUT/DELETE. JSON request bodies must declare
   `application/json` (415 otherwise) and contain exactly one JSON value (400 on trailing content),
   in valid UTF-8 and with no object member named twice (400 otherwise); a member's name matches
   its field exactly (D95).
4. The reader keeps a content URL that resolves to the page's or its store's server **only** if it is
   exactly `base + <asset key>` (`assets/<2hex>/<16hex><ext>`); `ping`/`background` are dropped and
   `track`/`input` removed.
5. Response headers (rules that live in Caddy for srr move into tested Go code):
   - API responses: the strict CSP (`default-src 'self'`, …; the admin page's once, kept as defense
     in depth after that page's retirement, D81), `nosniff`, `Referrer-Policy: no-referrer`,
     `X-Frame-Options: DENY`.
   - `index.html` and `/`: the reader CSP header — the page's meta policy plus `frame-ancestors
     'none'`, a directive a meta cannot carry — and `X-Frame-Options: DENY`: the reader hosts the
     management dialogs, so it refuses framing as admin did (D81). The dev server sends no header,
     so the reader's own `refuseIfFramed` (`frontend/src/js/frame.ts`) replaces a framed document
     with "drr refuses to run inside a frame. Open it directly." before anything else runs.
     `index.html`, `/`, `manifest.webmanifest` and `sw.<hash>.js`: `Cache-Control: no-cache,
     must-revalidate`.
   - Hashed bundle files: `Cache-Control: public, max-age=31536000, immutable`.
   - `manifest.webmanifest`: `Content-Type: application/manifest+json`.
   - `/assets/*`: `Content-Security-Policy: sandbox`, `nosniff`, `Content-Type` from a fixed in-code
     extension table (§3.6), immutable caching.
6. **`/mcp`** (D91) exists only when `serve` has a token file (`--mcp-token-file`). It requires
   `Authorization: Bearer` with that token (`401 unauthorized`, `WWW-Authenticate: Bearer`
   otherwise), sits inside item 0's guard, carries item 5's API header set, and is exempt from item
   1: that rule exists because the reader's API is authenticated by an ambient cookie, and a bearer
   token is never ambient. The token is a capability to run shell commands (`drr_preview_feed`'s
   `ingest` and `pipe`), so drr checks it itself and does not rest on the proxy alone. The file is
   read once at startup, before the store opens: trimmed, at least 32 characters, no whitespace
   inside, and refused when others can read or write it; only its SHA-256 stays in memory.

## 3. Storage engine

### 3.1 Layout

```
/srv/drr/
  drr.db, drr.db-wal, drr.db-shm   SQLite (WAL), the article bodies included (§3.2)
  assets/<2hex>/<16hex><ext>        content-addressed self-hosted media (unchanged grammar)
```

Until D74 the bodies lived in `packs/<n>.gz` (append-only, rotated at 64 MiB). A data dir migrated
from schema version 1 still holds that directory: migration 2 reads it once (§3.4), and nothing
reads or writes it afterwards.

### 3.2 Bodies

An article's body is one gzip member holding **the article's full record**: the JSON object
`{f,a,p,t,l,c,g}` (srr's `ArticleData` keys: feed id, fetched_at, published, title, link, content,
lang; `p`/`t`/`l`/`g` omitted when empty), encoded with srr's `jsonEncode` (`SetEscapeHTML(false)`,
trailing newline trimmed) and compressed at the stdlib default level, with a zero header, for its
whole life. The member is stored byte for byte in the article's `bodies` row, keyed by the article
id, and the article's row keeps `isize`, the length of the JSON it inflates to (§3.4). Holding the
full record — title included, duplicated from the row's columns — makes the body the source of truth
for the article: every other article column is derivable from it. v1 ships only the check (§2.4); a
rebuild tool is out of scope.

Until D74 the members were concatenated into packs (valid multi-member gzip files), written beside
the SQLite transaction; schema version 2 moved each member into its row unchanged, and schema
version 4 (D77) moved it on, unchanged again, into a `bodies` row of its own, so the rows a mark,
count or scan reads hold no body.

Measured basis (82,435 real articles, 420.5 MB raw → 151.8 MB of members): level 9 saves 0.17 %,
zopfli 2.65 % at ~260 ms CPU per article, level 1 costs +10.3 %; dropping `f/a/p/t/g` from members
would save 3.3 %; gzip framing is 23 B per member. One member per article costs +16.6 % against
srr's batch-compressed packs (130.2 MB for the same articles); a trained zstd dictionary would save
22.8 % but cannot be served as a plain `Content-Encoding`. Nothing checks or relies on member bytes
being identical to srr's data lines.

`GET /api/article/{id}` reads the article's `bodies` row inside its read transaction and writes the
member bytes **unchanged** with `Content-Encoding: gzip` and `Content-Type: application/json`; the
browser decodes it. A client that does not accept gzip gets it decompressed server-side. Both forms
carry `Vary: Accept-Encoding`.

### 3.3 Write protocol and crash safety

A fetch cycle writes **one write transaction per feed** (since D75): each fan-out worker opens its
feed's own as soon as the feed's fetch returns, success or failure (a failed feed still saves its
error and streak). Once every worker is done, one **cycle-end session** closes the cycle. A feed's
transaction:

1. Before `BEGIN`, in the feed's worker: stable-sort the feed's new items by `published` (dateless
   items first; there is no sort across feeds), match each against the watch rules the cycle's
   snapshot read (D77: the verdicts ride the item, each with its rule's name and spec), pick the
   stamp `max(now, the cycle's floor)` — the floor starts at the snapshot's `fetched_at`, and every
   feed commit raises it to its own stamp — compress each candidate member with it (one pooled
   `gzip.Writer` per worker, `Reset`) and collect its asset keys. If another feed's commit raised
   the floor past the stamp meanwhile, the worker re-stamps and re-compresses once, still before
   `BEGIN`.
2. `BEGIN IMMEDIATE`. Re-read the feed's row and apply `applyFetched`'s guards. If the record
   survives, stat every asset key its own uploads produced (D3). If any file is missing, discard
   the record exactly like the guards — no members, rows, seen entries or fetch state;
   `etag`/`last_modified` not advanced — and log the key. The next cycle's fan-out re-uploads it
   lock-free.
3. *(No file write: until D74 this step `pwrite`d the members into the current pack, rotated it at
   64 MiB and `fsync`ed it, all before the rows. The members now go into their `bodies` rows in
   step 4.)*
4. Fold the fetch state. **Only when the feed has new items**, insert the article rows with their
   `isize`, each followed by its `bodies` row (the member), their FTS entries, watch hits (for each
   rule live in the transaction, the step-1 verdict when one has the rule's name and spec, else a
   match now), `article_assets` rows (one per asset key the article's content references) and
   asset-ref changes; that insert also sets `settings.fetched_at` to the stamp (D1: raised to the
   stored value if a peer process committed later, re-encoding the members it changes, CPU only).
   Stamp the feed's seen entries (`StampSeen`), set its window when it is not the snapshot's
   (`SetSeenWindow`: the response's GUID hashes get `window = 1`, the feed's other flagged rows lose
   the bit, D92; a response whose GUIDs are exactly the snapshot's window writes nothing, and the
   guard keeps the live window equal to the snapshot's up to its fingerprint), and apply its own flood cap, `EvictSeenCap`
   when either wrote (the cap trims `window = 0` rows only, and applies only
   to the feeds stamped in the evicting transaction; the age, dead-feed and disabled-feed passes
   walk the whole pool and are the cycle end's). Apply relative counter deltas; bump `gen` if any
   article was inserted or a reader-facing feed field changed; take the feed's notify turn if it
   owes an alert (D12); `COMMIT` (durable, since `synchronous=FULL`).

A feed's transaction only adds asset references, so it never requests the sweep. The
**cycle-end session** then inserts nothing at the stamp `max(now, the floor)`, which sets
`settings.fetched_at` — so a quiet cycle, every feed answering 304, still moves it, and a stamp
equal to the stored one bumps `gen` (D43) — evicts the seen pool by age and purges a pool-disabled feed's entries, both over `window = 0` rows
only, and purges a dead feed's every row (D92; `EvictSeen`, the one full pass, run by the first cycle end of each UTC
day of the stamp and recorded in `settings.seen_evicted_day`, D77: entries age only when the day
changes), runs expiry (§3.5) and `COMMIT`s, and is followed by:

5. **Asset sweep**, in a follow-up `BEGIN IMMEDIATE`: select `asset_refs` rows with `n = 0`, unlink
   each file (ignoring `ENOENT`), delete those rows, `COMMIT`. If a crash lands between the commit
   that reached `n = 0` and the unlink, the row is still there and the next sweep retries it. A
   fetch cycle sweeps once, after its cycle-end session (expiry is what can zero a reference), and
   never after a feed's transaction: that sweep could unlink a zero-reference file a slower feed's
   uploader found on disk and did not upload again, and fail that feed's step-2 stat. At the cycle
   end no upload of the cycle is in flight. (An admin's feed deletion during a cycle sweeps as it always has: after
   a session that zeroed an asset reference (D47), not after every commit; since D77 a deletion is
   one commit per session.)
6. **FTS5 merge rounds** (D78), after a committed cycle end only. FTS5's `automerge` is off
   (`automerge=0`, and `crisismerge=32`, stored in `articles_fts_config` by the first write of a
   process that finds other values; a read-only command never writes them), so a feed transaction
   or the cycle-end session merges index segments inside its `COMMIT` only at the `crisismerge`
   bound (below): each transaction that indexes a title flushes one small segment, and deletions
   leave tombstones. Instead up to 32 rounds of
   `INSERT INTO articles_fts(articles_fts, rank) VALUES('merge', 256)`, each its own
   `BEGIN IMMEDIATE` writing about 256 leaf pages, merge them until a round does no work (FTS5's
   own signal: `total_changes()` moves by less than two). What the cap leaves, the next cycle end
   continues; a failed round is logged and retried there. The same rounds follow the session that
   finishes a feed deletion (§3.5), a committed `store check --repair` (its rebuild tombstones
   every old segment) and `drr import srr`. A round in flight always commits, but a caller that
   stops (a shutdown past its grace period, a client that left, ^C) stops the rounds after it.
   `crisismerge` is the bound when no round runs: a level that reaches 32 segments is merged
   inside the `COMMIT` that filled it. Never `optimize`, which rewrites the whole index in one
   transaction. (Until D78, FTS5's default automerge ran inside every such `COMMIT`; deletions
   count toward its work quanta, so a 5,000-row deletion or expiry paid 140–320 ms of merging in
   its `COMMIT`.)

A feed whose members fail to compress, or whose transaction fails (a lock wait past the deadline,
an I/O error, a failed `COMMIT`), writes nothing of itself — no rows, seen entries or fetch state;
its validators do not advance (D11) — and retries next cycle. The other feeds are unaffected, the
cycle end runs, and the cycle returns the first such error, joined with the cycle end's own. On a
graceful stop (the loop cancels the cycle once its grace period runs out) a feed already fetched
commits, a fetch the cancellation cuts short records nothing, a feed not yet started is not
fetched, and the cycle end runs; every transaction runs under a context the caller cannot cancel
(D50).

Until D75 the fan-out was followed by one **write phase**: a single transaction ran steps 2–4 for
every fetched feed, with expiry in it, and every write phase swept. A write phase with nothing to
append ran the same transaction without step 1; the cycle-end session's empty insert keeps that
rule.

A crash before `COMMIT` leaves nothing a reader can see: SQLite rolls the whole transaction back,
the bodies included, and readers read only committed rows. There is no recovery step; each
transaction's one `COMMIT` is the whole crash argument. (Before D74, a crash could leave bytes past
`pack_size` or an orphan next pack, which the next append trimmed or emptied.)

### 3.4 Schema (version 5)

```sql
feeds(
  id INTEGER PRIMARY KEY AUTOINCREMENT,          -- never reused
  url TEXT NOT NULL UNIQUE,
  title, tag, nt INTEGER, exp INTEGER,           -- reader-facing
  recipe, ingest, pipe JSON, secrets JSON, dd INTEGER, dt INTEGER,   -- config
  etag, last_modified,                           -- fetch state
  wm, ferr, last_ok, fail_streak, last_new,      -- health
  cb INTEGER NOT NULL DEFAULT 0,                 -- Σ isize of live articles
  ab INTEGER NOT NULL DEFAULT 0,                 -- Σ asset_refs.size owned, n > 0
  total INTEGER NOT NULL DEFAULT 0,              -- live article rows (counter)
  unread INTEGER NOT NULL DEFAULT 0,             -- live unread rows (counter)
  created_at INTEGER)

articles(
  id INTEGER PRIMARY KEY AUTOINCREMENT,          -- the article's permanent id ("chron")
  feed_id INTEGER NOT NULL REFERENCES feeds(id),
  fetched_at INTEGER NOT NULL, published INTEGER, title TEXT, lang TEXT,
  read INTEGER NOT NULL DEFAULT 0,
  saved INTEGER,                                 -- ★ Saved sequence; NULL = not saved
  isize INTEGER NOT NULL DEFAULT 0)              -- the JSON length its body inflates to
CREATE INDEX articles_feed      ON articles(feed_id, id);
CREATE INDEX articles_unread    ON articles(feed_id, id) WHERE read = 0;
CREATE INDEX articles_unread_id ON articles(id) WHERE read = 0;
CREATE INDEX articles_saved     ON articles(saved) WHERE saved IS NOT NULL;
-- Version 3 (D76): two covering indexes, so a statement needing only these columns reads no row.
CREATE INDEX articles_feed_fetched ON articles(feed_id, fetched_at);  -- the expiry probe, `drr art`'s window
CREATE INDEX articles_id_feed      ON articles(id, feed_id);

-- Version 4 (D77): each article's body, 1:1 with its row and written and deleted in its
-- transaction; no foreign key (the engine keeps the two in step, `drr store check` audits it).
bodies(id INTEGER PRIMARY KEY,                   -- the article's id
       body BLOB NOT NULL)                       -- the gzip member (§3.2), byte for byte

-- Title search: the FOLDED title (foldSearchText), contentless, written by Go code inside the
-- commit transaction (no triggers); rowid = article id.
CREATE VIRTUAL TABLE articles_fts USING fts5(
  tf, content='', contentless_delete=1, detail=full,
  tokenize='unicode61 remove_diacritics 0', prefix='3');

recipes(name TEXT PRIMARY KEY, ingest, pipe JSON, secrets JSON)
watch_rules(name TEXT PRIMARY KEY, spec TEXT NOT NULL, since INTEGER NOT NULL,
            total INTEGER NOT NULL DEFAULT 0, unread INTEGER NOT NULL DEFAULT 0)
watch_hits(article_id INTEGER, rule TEXT, read INTEGER NOT NULL DEFAULT 0,
           PRIMARY KEY(article_id, rule)) WITHOUT ROWID
CREATE INDEX watch_rule   ON watch_hits(rule, article_id);
CREATE INDEX watch_unread ON watch_hits(rule, article_id) WHERE read = 0;
seen(feed_id INTEGER, hash INTEGER, day INTEGER,
     window INTEGER NOT NULL DEFAULT 0,        -- 1: in the feed's last non-empty response (D92)
     PRIMARY KEY(feed_id, hash)) WITHOUT ROWID
asset_refs(key TEXT PRIMARY KEY, n INTEGER NOT NULL, owner_feed INTEGER,
           size INTEGER NOT NULL) WITHOUT ROWID
article_assets(article_id INTEGER NOT NULL, key TEXT NOT NULL,   -- the asset keys each live
               PRIMARY KEY(article_id, key)) WITHOUT ROWID       -- article's content references
settings(key TEXT PRIMARY KEY, value)
  -- instance (random 128-bit, set when the database is created and drawn again in every
  -- `store backup` copy, D99), dd (store dedup default),
  -- gen, rgen, fetched_at, seen_evicted_day (the UTC day of the seen pool's last age pass),
  -- checkpoint:<name> (D94: JSON {"id":N,"at":unix}, N from -1 to the newest article id;
  -- name 1-32 of a-z, 0-9, _ and -, starting with a letter or digit; written by MCP alone,
  -- bumps neither gen nor rgen)
```

**Migrations.** The schema version is `PRAGMA user_version`. Migration k runs in one `BEGIN
IMMEDIATE`: re-read `user_version`, apply its DDL/DML, set `PRAGMA user_version = k`, `COMMIT`. A
migration that rebuilds a table sets `PRAGMA foreign_keys=OFF` on the write connection *before*
`BEGIN`, runs `PRAGMA foreign_key_check` before `COMMIT` (aborting on any row), and restores
`foreign_keys=ON` after. Migrations run only at `drr serve` startup, from `drr store migrate`, or on
creating a fresh database. Any other process refuses a lower version ("run `drr store migrate` or
restart drr.service") or a higher one.

**Migration 2** (D74) moves the bodies into the rows, in that one `BEGIN IMMEDIATE`: it reads every
row's `(id, pack, off, len)` in `(pack, off)` order; drops `pack`, `off` and `len` while the rows
are still small (a `DROP COLUMN` rewrites every row, so after the bodies it would copy each one
again); adds `isize INTEGER NOT NULL DEFAULT 0`, then `body BLOB NOT NULL DEFAULT x''` (SQLite
reads a row's columns in order, so a column after the blob would walk its overflow chain), and
`article_assets`; then, with one body in memory at a time, it reads each row's member from
`packs/<pack>.gz` at `[off, off+len)` (a range past the file's end is refused before it is read),
inflates it exactly once, stores the bytes as `body` and the inflated length as `isize`, and
inserts one `article_assets` row per asset key of its content, logging its progress every 10,000
articles and at the last one; last, it deletes the `pack` and `pack_size` settings. A member that
cannot be read or inflated fails the migration with an error naming the article; the transaction
rolls back and the store stays at version 1, pack columns and all. After the `COMMIT` it logs once
that `packs/` is no longer used and may be removed once a backup exists; it never deletes it. A
fresh database runs migration 1, then 2, on empty tables, without the `migrating drr.db` line that
starts each step on an existing store. On a 110,000-article store it takes about 13 s and leaves
next to no free space: a `VACUUM` after it reclaims under 1 MB.

**Migration 4** (D77) is a table rebuild, so it runs under `foreign_keys=OFF` and checks
`foreign_key_check` before its `COMMIT`, in that one `BEGIN IMMEDIATE`: it reads the `articles`
sequence and the ids; drops the six `articles` indexes; copies every column but `body` into
`articles_new`; creates `bodies` and moves the bodies into it in id slices of 10,000, each slice one
`INSERT … SELECT` over its rowid range followed by the `DELETE` of that range from the old table, so
the next slice reuses the pages it freed (progress logged per slice, as migration 2 does); drops the
old table, renames `articles_new` to `articles`, recreates the six indexes exactly, and writes the
`articles` sequence back to its old value (the drop deletes its row and the copy's row holds
`max(id)`, below the old value when the newest articles were deleted; ids are never reused). A
failure rolls it all back, and the store stays at version 3. Measured on a 110,530-article copy of
production (400 MiB) with the file in cache: 2.4–2.6 s, the WAL peaking at 392 MiB (it holds every
page the transaction writes, so its peak is the bodies' size whatever the order), and `drr.db`
growing to 436 MiB, about one slice of free pages (copying every body before dropping the old table
would have left it at 782 MiB); drr.db and its WAL together peaked at 828 MiB. A fresh database
runs it on empty tables.

**Migration 5** (D92) is not a rebuild, in one `BEGIN IMMEDIATE`: it adds `seen.window INTEGER NOT
NULL DEFAULT 0`, upserts each feed's `bg` hashes into `seen` with `window = 1` (a hash without a row
gets a new one at `day = 0`, an existing row keeps its day), then runs `ALTER TABLE feeds DROP COLUMN
bg`. A `bg` whose length is not a multiple of 4 is a warning naming the feed and its length, and that
feed gets no window rows: refusing the migration would leave the new binary unable to open the store.
A fresh database runs it on empty tables.

Rules the schema encodes:

- **Article ids** are allocated at commit, one global monotone sequence across feeds, never reused
  (`AUTOINCREMENT`). Within one commit batch — since D75 one feed's — articles are stable-sorted by
  `published` ascending, dateless ones first, and all carry that commit's `fetched_at` (srr's
  `commitPhase` order); across feeds, ids follow commit order, whatever the dates. Gaps are allowed:
  the server, not the client, reports where a list ends.
- **`fetched_at` is non-decreasing in id**: each commit stamps `max(now, settings.fetched_at)`; the
  importer sets `settings.fetched_at` to srr's root `t`.
- **Feed ids** are never reused. Deleting a feed deletes each article with its watch hits in the
  same transaction (§3.5); there are no `add_idx`/`xp` orphan semantics.
- **Two change counters.** `gen` increases in every transaction that adds or deletes articles, adds or
  removes a feed, edits a feed's `title`, `url`, `tag`, `nt` or `exp`, or changes a watch rule. `rgen`
  increases in every read-state transaction (read flags, ★ Saved). Fetch state, health (`wm`, `ferr`,
  `last_ok`, `fail_streak`, `last_new`) and `cb`/`ab` change without either counter: they change in
  a feed's fetch transaction, which sets `settings.fetched_at` only when it inserts articles, and
  every cycle ends with a session that always sets it (§3.3, D75; until D75 the one write phase
  did), so the state `ETag` still changes, at the latest when the cycle ends, and the reader
  applies them in place (§5.1).
- **Counters, not scans.** `feeds.total/unread/cb/ab` and `watch_rules.total/unread` are maintained
  in the transactions that change them, always with relative SQL (`unread = unread + ?`), so
  `/api/state` reads no index. `drr store check` recomputes and compares them; `--repair` rewrites
  them.
- **Read state moves under every writer.** A fan-out snapshot predates its write transaction, and
  marks and saves commit in between. So: (a) counters change only by relative SQL; (b) every
  read-dependent quantity is evaluated inside the statement that changes rows (expiry and feed
  deletion use `DELETE … RETURNING feed_id, read, …`; expiry's saved exemption is a WHERE clause of
  that DELETE); (c) no column is written from a value read before its own `BEGIN IMMEDIATE`: feed
  UPDATEs name the columns they change, and the snapshot feeds only `applyFetched`'s guard
  comparisons.
- **★ Saved** is `articles.saved`: a save sets `max(saved) + 1` (via `articles_saved`) inside its
  transaction, an unsave sets NULL; the ★ Saved queue is ordered by it. Saving an already-saved
  article keeps its place.
- **`watch_hits.read` mirrors `articles.read`**: copied at insert and updated by every mark in the
  same transaction, through the `article_id` key.
- **Watch rules** are apply-forward-only, as in srr. Hits are computed at ingest by `mod.ParseMatch`
  over title, content and lang, as the rules stand inside the commit: matched before `BEGIN` against
  the cycle's snapshot of the rules, and again inside the commit only for a rule added or changed
  since (D77). `watch set` with an unchanged spec is a no-op (no hit deletion, no `since` change, no
  `gen` bump); a changed spec deletes the rule's hits, subtracts their count from `total` and their
  unread count from `unread` (leaving both 0), sets `since` = now and bumps `gen`, in one
  transaction; `watch rm` deletes the hits and the row. Nothing backfills.
- **Dedup**: `seen` keeps srr's semantics (per-feed horizon `dd`, store default in `settings`,
  `dd = -1` off, `dt` title axis, the 4096 flood cap on unflagged rows, dead-feed purge); its
  `window` bit keeps the last response's GUID hashes un-aged (D92, formerly the `bg` snapshot).
  Eviction touches `window = 0` rows only, so a window is never aged, never trimmed by the cap and
  survives a 304 or a disabled pool; title-axis hashes never carry the bit. A URL change keeps every
  `seen` row of the feed, window and pool, whoever makes it: an operator (`feed upd`, `feed apply`,
  the admin API, MCP, the reader's feed dialog) or a fetch adopting its own auto-discovered URL;
  an operator's change resets only the fetch state (`etag`, `last_modified`, `wm` and the health
  fields), which belongs to the URL (D92, decision C). Most repoints are the same source (http to
  https, feedburner to the origin, a moved feed, a `feed apply` putting a homepage URL back over the
  discovered feed URL) and re-ingest nothing; a new source's first non-empty response replaces the
  window and the old pool rows age out by the feed's horizon. Accepted consequence: a new source
  whose GUIDs collide with the old one's skips those items.
- **`cb`** = Σ of the live articles' `isize`, the uncompressed JSON length of each member (taken
  when the member is encoded; schema 1 read it from the member's gzip ISIZE trailer): + at insert,
  − at deletion — the feed's *live* content bytes, not srr's never-decreasing count.
- **`article_assets`** holds, per live article, the asset keys its content references, written with
  the row; a delete releases its keys from it (§3.5), so no body is decoded under the write lock.
- **`bodies`** holds each live article's body, inserted right after its row and deleted with it, in
  the same transaction, so one `COMMIT` still covers both (§3.3). It has no foreign key: the engine
  keeps the two in step, and `drr store check` reports an article without its body or a body
  without its article (§2.4).
- **`ab`**: when a commit creates an `asset_refs` row or raises it from `n = 0`, it sets `size` (from
  §3.3 step 2's stat) and `owner_feed` (the committing article's feed) and adds `size` to that feed's
  `ab`. When `n` reaches 0 it subtracts `size` from `owner_feed`'s `ab` (a no-op if the feed is gone).
  `asset heal` updates `size` and applies the delta. Bytes uploaded for a discarded record are
  charged to no feed. A commit that stats a key whose existing row has `size` 0 (imported while its
  file was missing, §6) sets `size` and adds it to `owner_feed`'s `ab`.

### 3.5 Expiry and deletion

Inside each fetch cycle's cycle-end session (§3.3; until D75, inside each write phase's
transaction), for each feed with `exp > 0` in id order until the cycle's 5,000-row budget is spent
(§2.3), it runs
`SELECT id FROM articles WHERE feed_id=? AND fetched_at>=:cutoff ORDER BY id LIMIT 1`, then
`DELETE FROM articles WHERE id IN (SELECT id FROM articles WHERE feed_id=? AND id<:first AND saved IS
NULL ORDER BY id LIMIT :remaining) RETURNING id, feed_id, isize, read` (with no `id<` bound
when the probe finds nothing). Every deleted row precedes a young row, so a violated `fetched_at` invariant
only delays expiry. **A saved article is never expired**; it becomes eligible the cycle after it is
unsaved.

Deleting article rows (one feed's expiry batch, or a feed deletion) deletes their `bodies` rows
(D77), FTS entries and hits by set statements over the deleted ids (D76:
`DELETE FROM watch_hits WHERE article_id IN (SELECT value FROM json_each(?)) RETURNING rule, read`)
and applies relative deltas from the RETURNING values: per row `total −1`; `unread −1` if unread;
`cb −` its `isize`; for each hit, its rule's `total −1`, and `unread −1` if the hit was unread. It
deletes the articles' `article_assets` rows (`DELETE FROM article_assets WHERE article_id IN (…)
RETURNING key`) and releases each returned key, once per article that held it; no body is read or
decoded under the write lock (D74). Deleting a feed deletes all its articles, saved ones included
(the admin confirmation states how many are saved), in budgeted write sessions (D77): each runs
`DELETE FROM articles WHERE id IN (SELECT id FROM articles WHERE feed_id=? ORDER BY id LIMIT
5000) RETURNING …, saved IS NOT NULL`, which carries the batch's counts, and then
`SELECT 1 FROM articles WHERE feed_id=? LIMIT 1`; when that finds nothing, the same transaction
deletes the feed's `seen` rows and its row. `gen` moves per session, so the reader sees the feed
shrink, lowest ids first, then vanish. An article a fetch appends between two sessions is taken by
a later one, never orphaned; a deletion interrupted between sessions (a crash, a cancelled request,
a 409) leaves the feed with fewer articles and exact counters, and the next deletion finishes it.
The session that finishes a deletion is followed by the FTS5 merge rounds of §3.3 step 6 (D78):
a deletion's tombstones are the index's largest merge source, and its sessions merge nothing.

Assets: a file is unlinked only by the asset sweep (§3.3 step 5), after the durable commit that left
`n = 0`; a fetch cycle sweeps once, after its cycle-end session. Releasing a key with no row is a
logged no-op; a referenced key with no row is kept, never unlinked.

`GET /api/article/{id}` answers **410 Gone** for any id at or below the highest allocated id
(`sqlite_sequence`) that has no row; ids above it answer 404. A deleted article's body goes with its
row, its `bodies` row deleted in the same transaction: SQLite reuses the freed pages for later
inserts, and `drr store vacuum` (SQLite's `VACUUM`, an operator action drr never runs on its own,
D78) returns them to the filesystem. (Before D74, dead member bytes stayed in their packs and v1
had no compaction: the real store produces ~3.3 MB of members a day, so even total expiry left at
most ~1.2 GB a year unreclaimed, against a 193 G disk.)

### 3.6 Assets

Files stay content-addressed under `assets/` with srr's key grammar and upload path
(`assetFetcher.UploadCacheRef`, the `#selfhost` mod, the ingest-cache markers); new files are always
written by temp file + rename, never changed in place. drr serves them through `http.ServeContent`
(Range support), but **sets `Content-Type` itself first** from a fixed in-code table — srr's Caddy
allowlist (avif, webp, png, jpe?g, gif, svg, ico, bmp, tiff?, heic, mp4, m4v, webm, mov, mkv, mp3,
m4a, aac, ogg, oga, opus, wav, flac, pdf, html?, xml, txt, vtt), matched case-insensitively, anything
else `application/octet-stream` — so neither the host's mime database nor content sniffing ever
picks a type (the `x.es` → `text/javascript` trap). Tests serve `x.es`, `x.JS` and an extensionless
HTML-looking file.

A hard kill between a temp file's create and its rename strands a `<key>.tmp.<pid>.<n>` file that
nothing overwrites. Every shard is swept for those older than 24 hours when `drr serve` starts and at
the first fetch cycle end of each UTC day (every run outside the `--interval` loop); `store check` lists every one of any age as a warning,
and `store check --repair` sweeps the stale ones too.

## 4. The API

### 4.1 Routes

`/api/*` is behind the full guard of §2.6 items 0–1; the shell and `/assets/*` are behind items 0
and 2 only. Every reader route except `/api/state` requires the query parameter `i` (§4.4).

| Route | Request | Response |
|---|---|---|
| `GET /api/state` | `If-None-Match` | `{v, instance, gen, rgen, fetched_at, last_id, feeds: {id: {title, url, tag, nt, exp, wm, ferr, last_ok, fail_streak, last_new, cb, ab, total, unread}}, saved: [id, …], sf: [feed, …], watch: {rule: {total, unread, since}}}`; `sf` is `saved`'s parallel array: each saved article's feed id (D84); `ETag: "<instance>.<gen>.<rgen>.<fetched_at>"`; `Cache-Control: no-cache`; 304 when unchanged |
| `GET /api/list` (`all`, `f:`, `t:`, `w:`) | `i`, `lane`, `unread=0\|1`, exactly one of `at` / `before` / `after`, `limit≤100` | `{gen, rgen, cards: [{id, f, w, t, read}], at?: {id, f, w, t, read} \| null, more_older, more_newer, newer_unread?}` |
| `GET /api/list?lane=saved` | `i` | `{gen, rgen, cards, truncated}` |
| `GET /api/list?lane=search` | `i`, `q`, optional `scope`, `unread=0`, exactly one of `at=newest\|oldest\|<id>` / `before` / `after`, `limit≤100` | the ordered page shape above (§4.3) |
| `GET /api/article/{id}` | `i` | the article's body, its gzip member (§3.2); `Cache-Control: private, max-age=31536000, immutable`; 410 / 404 per §3.5 |
| `POST /api/read` | `i`; `{ids, read}` | `{rgen, changed, unread: {feed_id: n}, watch: {rule: n}}` |
| `POST /api/read/lane` | `i`; `{lane, upto}` | same as `POST /api/read` |
| `POST /api/saved` | `i`; `{id, saved}` | `{rgen}`; 404 when `saved: true` names an id with no row |
| `GET /assets/<2hex>/<16hex><ext>` | Range | bytes, §2.6 item 5 headers |

Field notes: `last_id` is the highest article id ever allocated (`sqlite_sequence`); `saved` is the
complete ★ Saved set in save order; `w` is `published`, else `fetched_at`; `since` is the unix time
the rule's spec was set; mark responses carry the new counts of the feeds and rules the mark touched;
`more_older` / `more_newer` say whether a member (under the request's `unread` filter) exists
strictly below the oldest / above the newest card returned, and both are false on an empty page.

### 4.2 Lanes and paging

- **Lane tokens**: *ordered lanes* `all`, `f:<id>`, `t:<tag>`, `w:<rule>`; the *set lane* `saved`
alone. `search` is an ordered lane whose members are the matches of `(q, scope)` (§4.3), paged
  like the others except that `unread` is 0 or absent and `at=first_unread` does not exist. Every lane
  lists existing article rows only.
- **Ordered lanes** page by keyset on article id, with no snapshot pinning (ids only grow and are
  never reused). Each request carries one cursor:
  - `at=newest|oldest|first_unread|<id>`: up to `ceil(limit/2)` members at or below the anchor and the
    rest above it; when one side has fewer, the other side fills the shortfall, so a page holds
    `min(limit, lane size)` cards; a member anchor is included. `first_unread` is the lowest unread member, else
    `newest`. The `at` field always carries the anchor article's own card (`null` if no row exists),
    member or not, and an ordered lane's client inserts it at its id position (a `#pos` deep link, an
    article that left the unread view); a search's client shows a non-member without listing it (§5.3).
  - `before=<id>` / `after=<id>`: the `limit` members strictly below / above `id`.

  Cards are newest-first. `unread=1` restricts to `read = 0` at request time.
- **`newer_unread`** (on `at` and `after` responses) is the count of unread members strictly above
  the newest card returned, capped at 1000.
- **The set lane** `saved` returns its whole set and ignores `at`/`before`/`after`, `unread` and
  `limit`: the first 1,000 saves in save order (the queue front), with `truncated` when there
  are more. **A scoped saved set** (★ Saved narrowed to one feed or
  tag, D84) is not a lane of the API: the reader filters `state.saved` by `state.sf` (§4.1, each
  saved article's feed) and reads its cards from the one `lane=saved` page and the per-id lookups,
  so there is no `lane=saved&scope=` and no request a scope adds.
- A lane token naming no feed, tag or rule is an empty lane (200, no cards, `at: null`), never an
  error.
- **Marks**: `changed` lists the ids whose flag actually flipped; undo is `POST /api/read` with those
  ids and the opposite flag. `POST /api/read` ignores ids with no row (they never appear in `changed`)
  and never answers 410. `POST /api/read/lane {lane, upto}` marks read every member ≤ `upto`, for
  ordered lanes only (400 for `saved` and `search`: a search has no lane mark). `POST /api/saved`
  with `saved: true` on an already-saved id is a no-op that keeps its place; `saved: false` on an
  unsaved id is a no-op.

### 4.3 Search

`GET /api/list?lane=search&q=…[&scope=<token>]&unread=0` plus one cursor (`at`, `before` or `after`)
and `limit≤100` pages like §4.2's ordered lanes, by keyset on article id: the matches are the lane's
members, listed **newest first** — fetch order, id descending, which is `fetched_at` order under
§3.4's invariant (D87) — and a page has a lane's shape (`more_older`, `more_newer`, the `at` card,
`newer_unread`). There is no cap and no `truncated`: the reader asks for the newest page
(`at=newest`) and pages older as the list scrolls (D88). `unread` must be 0 or absent (a search
ignores Show-read) and `at` takes no `first_unread`; `unread=1` and `at=first_unread` are 400, as is
a request with no cursor or with two, and a `scope` that is not an ordered-lane token (`saved`).

The **server** builds the FTS5 expression from `foldSearchText(q)` split on spaces:

- A query runs only if it contains **at least one word of 3 or more characters** — Unicode code
  points of the folded word, the unit FTS5's `prefix='3'` counts, never bytes or UTF-16 units;
  otherwise the server answers 400 and the reader shows "Type at least 3 letters" without sending a
  request.
- Every word becomes a double-quoted FTS5 string, joined with spaces (implicit AND). The **last**
  word gets `*` (prefix match) only when it has 3 or more characters, counted the same way; shorter
  words always match as whole words.
- `scope` (an ordered-lane token) is applied inside the same statement as the MATCH, before the
  cut. Its test reads indexes only (`articles_feed` for a feed, `articles_id_feed` for a tag, the
  `watch_hits` key for a rule), so FTS5 walks the in-scope matches newest first (`ORDER BY rowid
  DESC`, the order FTS5 itself consumes, so the scan stops at the page's last match) without reading
  an article row, and only the page's kept rows are read for the cards (D76; the cut is a
  co-routine joined `CROSS JOIN articles NOT INDEXED`, D88). That is the cut's cost alone:
  `newer_unread` (§4.2, on `at=` and `after=` pages; `at=newest` has nothing above it, `before=`
  never counts) needs each match's `read` flag, so it reads one article row per match above the
  page's newest card until 1,000 unread are counted — on a mostly-read store a long walk of the
  matches above the page. A search page keeps it, exactly as a lane page (operator decision
  2026-10-20, D88): the walk measured 58–82 ms p95 on the 1M store for `"con"*`, and a keystroke
  sends `at=newest` (nothing above it), so it is paid only by a navigation that names an id (a `#pos`
  deep link, the player's jump-back), the `e` key (`at=oldest`) and an `after=` page after a store
  refresh. `make perf` measures it in two information rows, `"con"* at=oldest
  (newer_unread walk)` and `"con"* at=<id> (newer_unread walk)` (D88). An orphan FTS row (corruption only)
  still takes a slot of the cut's inner `LIMIT` (the page's `limit` plus one row, which answers
  `more_older` / `more_newer`) and is never listed, so a page can come one card short and
  `more_older` be false early.

Execution runs under the request context's 2 s deadline; past it the server answers
`503 {"error":"timeout"}`, and search-ui aborts the superseded request on each debounced keystroke.
`prefix='3'` and `detail=full` are load-bearing. Because the index stores the same fold, the index,
the query and the reader's highlighting share one folding by construction.

History: until 2026-10-20 the hits were ordered by exact BM25 rank, ties newest first, and this
section carried a documented remedy for a §8 breach — rank only the newest 20,000 matches, the
scope inside that bound (13.4 ms against 77.0 ms for `"con"*` in C SQLite on x86), with the
truncation note then naming the window; decided on 2026-10-18 (D77 (4)): exact ranking stays, the
perf gate's search rows informational until the production store passes about 500,000 articles.
D87 (2026-10-20, the operator: "article search results should be sorted by fetch date") replaced
the ranking with the newest-first order above, which needs no window: the FTS5 scan stops at the
501st match. D88 (2026-10-20, the operator: "why not making that max dynamically to fetch less at
first but increase it while looking for more?") removed the 500 cap and its note: the same statement
now pages by keyset like a lane. The search rows stay informational per D77 (4) and measure
`at=newest` pages, plus, as information, `newer_unread`'s walk on an `at=oldest` and an `at=<id>`
page. D88 also raised `state.v` to 2 (§4.4): a shell from before it sends a cursor-less
search, now a 400. A tab opened before the deploy runs that shell: its next poll meets `TooNewError`
(a line in the settings footer, no prompt) and it stops adopting state, while its searches keep
answering 400 until it reloads; a reload or a new tab gets the new reader (the shell is
network-first). From that reader on, a poll that meets a newer version shows the Reload prompt as
the boot does (operator decision 2026-10-20: `v` stays 2).

### 4.4 Consistency, instance, live updates, versioning, errors

- **Instance.** Only `/api/state` carries `instance`. Every other reader route requires the query
  parameter `i` (one middleware): missing → 400; ≠ `settings.instance` → `412 {"error":"instance"}`,
  before anything is read or written. A 2xx therefore proves the instance matched.
- **Change signals.** State and list responses carry `gen` and `rgen`; mark responses carry `rgen`;
  `/api/article` carries neither (its URL holds `i`). The reader refetches `/api/state` on a `gen`
  above its own and on any 412. A state with a different `instance` is always adopted as a
  replacement: it resets the `gen`, `rgen` and `countsRgen` high-water marks, drops lane windows,
  frozen views and identity caches, and empties the outbox (its entries name the old instance and
  would 412); the next entry recorded sets the outbox's `i` to the new instance.
- **Ordering of counts.** A state's counts apply only if `state.rgen ≥ countsRgen`; a mark response's
  feed and watch counts apply only if `resp.rgen > countsRgen`; both go through one apply function. A
  feed badge = the applied counts ± the pending outbox `read` entries for that feed. A watch badge =
  the applied counts only, because neither a card nor an outbox entry carries an article's hits; it
  moves with the mark response or the next state. A card from a page whose `rgen` is below an
  applied mark response's `rgen` takes the client's flag for that id.
- **Live updates**: polling `/api/state` with `If-None-Match` on srr's existing triggers
  (`refresh.ts`: `visibilitychange` → visible with its 60 s throttle, `online` unthrottled, the 300 s
  heartbeat while visible, pull-to-refresh; a tick is skipped while the app's mutex is busy). A poll
  awaits an in-flight outbox flush before sending. No SSE.
- **Versioning**: `state.v` is the API version. The only skew left is a service-worker-cached old
  shell; a `v` above what the shell supports raises the existing `TooNewError` (`data.ts`) with its
  reload-to-update message, reworded for the API version: at boot it opens the Reload prompt, and
  from D88's reader on a poll that meets a newer `v` shows the same prompt once per page load (a
  dismissed one is not raised again; the settings footer's refresh error stays). A change an older
  shell cannot speak (a route's grammar or its response) raises `v`: it is 2 since D88 (§4.3); a
  shell that predates the rule only gets the footer line on a poll. The "Reader updated"
  snackbar remains the SW `controllerchange` notice.
- **Compression**: JSON through the reverse proxy's `encode`; article bodies are already gzip.
- **Errors**: handlers answer `{error}` JSON (400 / 404 / 409 / 410 / 412 / 415 / 5xx); `hostGuard`'s
  403 and the mux's 405 are `text/plain`; the reader treats any non-2xx as an error whatever the body.

### 4.5 Admin routes

As in srr, except:

- removed: `PUT/DELETE /api/syndicate/{name}` (and the admin Syndicate tab), `GET /api/inspect`
  (and the Tools tab's from-hash control),
  `GET/PUT /sync/{name}`;
- added: `POST /api/store/check` (the Tools tab's validate control, replacing inspect; check only,
  never `--repair`);
- changed: `GET /api/overview` and MCP `srr_overview` drop `out`, `cdn_url` and `m` (replaced by
  `gen`); feed rows drop `expired`, gain `saved` (how many of the feed's articles are in ★ Saved,
  which the delete confirmation states, §3.5), and `total_art` becomes the live count `total`; the
  `/api/preview` and `/api/resolve` probes stay POST-only;
- called from the reader's management surfaces (D80, D81): with `admin.html` retired these routes
  have no page of their own; the picker's Manage face and the feed card, the Recipes and Maintenance
  dialogs and the store card (§2.2, §5.3) call them through the reader's own `api.ts`, which sends
  the request (no `i`: the management routes are instance-free) and classifies the answer the way its
  other calls are classified (a redirect, a 401 or a 2xx whose body is not what the route promised —
  JSON, or `text/event-stream` for a fetch — is an expired session; any other non-2xx the reader's
  error, a 409 shown as the loop holding the store lock). The routes do not change. The SSE stream of
  `POST /api/fetch` (`feed`, `error`, `done` frames, the `FeedProgress` payload) has two readers: the
  feed card's "Fetch now" (`?id=<id>`, §5.3) and the one fetch runner (`frontend/src/js/manage/fetch.ts`)
  behind "Fetch all" on the store card and in Maintenance, one cycle at a time, a second request
  refused in place. Every opened stream ends by asking for a refresh. The frame parser is one shared
  leaf, `frontend/src/js/sse.ts`.

## 5. The reader

### 5.1 The seam and boot

- `data.ts` keeps the exports its surviving importers use (`db`, `activeStore`, `init`, `refresh`,
  `feedTitle`, `lastFetchedAt`, `groupFeedsByTag`, `watchRules`, `loadArticle`), and drops the static
  and multi-store ones (`fetchPackBytes`, `storeNames`, `tailCovered`, `deltaArticles`,
  `numFinalizedIdx/Meta`, `idxSummaryDegraded`, `parseJsonl`, `metaReady`, `loadMeta`,
  `loadMetaPack`, `loadWatchPlane`, `packNamesForFilter`, the mount APIs, `getFeedId`, `countLeft`,
  `findLeft`, `findRight`, `unreadTally`), each removal paired with its importers' rewrite. Every
  former `loadMeta` caller maps chrons to cards and takes them from the lane window (§5.2).
- One `apiGet`/`apiPost` helper owns transport: the `i` parameter, the 30 s abort over request and
  body (the bound `app.ts`'s 60 s stuck-mutex reclaim depends on), a JSON content-type check, and
  classification of a non-JSON 200 (the Authelia login page after session expiry) as "session
  expired" → a reload prompt.
- `data.db` becomes the resident `/api/state` object, **replaced** (never mutated) when a new `gen` or
  `instance` is adopted. A same-instance replacement whose `rgen` is below `countsRgen` keeps the
  current counts and `saved` instead of its own (§4.4). An `rgen`-only or `fetched_at`-only change
  updates in place: the counts, `saved`, `fetched_at` and each feed's `wm`, `ferr`, `last_ok`,
  `fail_streak`, `last_new`, `cb` and `ab`. nav's parked neighbour probes (`probeKey`, `nextFor`) go
  with the per-step probe, because the lane window answers ←/→ (§5.2), and `watchLaneCount` reads
  `state.watch[rule].unread` instead of walking planes, so neither survives as a cache keyed on
  `data.db`'s identity.
- `drr gen-ts` emits the API DTOs from their Go declarations into `format.gen.ts`;
  `make generate-check` keeps them fresh.
- **Boot.** When a last-seen instance is persisted in `localStorage`, `GET /api/state` and the landing
  `GET /api/list` (lane from the hash; for an ordered lane, `unread` from the Show-read preference
  and `at=first_unread` or `at=<pos>`; for a `q:` hash, `lane=search&q=…[&scope=…]&unread=0&at=newest`,
  or `at=<pos>` for a `#<pos>!q:` hash (D88), while one below §4.3's 3-letter rule sends no list and
  opens the search UI with its note; `i` = the persisted instance) are sent concurrently, plus `GET /api/article/<pos>?i=…`
  when the hash carries a `pos`. Without a persisted instance the list follows state; an
  `at=first_unread` list waits for a pending outbox to drain (§5.4). Render once both settle: check
  `state.v` (`TooNewError`), then require the `i` sent to equal `state.instance` (else refetch; a 412
  does the same); a dead lane falls back to `all`. `/api/state` embeds no first page.
  `parcel/optimizer-preload-db.js` is retargeted to `<link rel=preload href=/api/state as=fetch
  crossorigin>` (`crossorigin` is required: without it Chrome sends `Sec-Fetch-Mode: no-cors`, which
  §2.6 item 1 rejects, and fetches it twice).

### 5.2 Read-state UX

- **Shown means read** (2026-10-19, D79): showing an article's body in the reader marks it read at
  once — opening a list row, ←/→, the pager or carousel, `q`/`e`, next-unread, a restored `#pos`,
  the player's jump-back, Next from the placeholder. A target whose effective flag is already read
  marks nothing (a re-read never queues; `u` on the current article sticks until a landing shows it
  again), and a tombstone (410) is never marked. **Entering a lane shows no article**: a lane entry
  from the reader (the picker, W/S, the two-finger cycle, `reenterLane`), a hash with no pos or one
  the lane cannot hold, the `goTo`/`goToArticle` fallbacks and the split pane after a list-side pick
  show the **not-started placeholder** — cursor −1, no body, the Next arrow armed with the lane's
  unread backlog, the landing's body prefetched, the lane's list hash — and the first article is
  marked when Next shows it. Moving the list's cursor without showing a body (the keyboard
  selection, cursor seeding at the lane anchor, a split crossing) marks nothing. This replaced the
  resume class of landings and its forward-read marking (RDR-08: a lane switch's landing, a restored
  `#pos` and the player's jump-back showed the article unmarked until a later reading landing in the
  same view landed on a later member) on 2026-10-19 (D79).
- A mark is applied locally at once and sent through the outbox (§5.4). Online, an
  `at=first_unread` request is sent only after the outbox drains (at most the 30 s abort). Offline, on
  an SW-served page, the reader lands on the first card in lane order (id order; save order in
  ★ Saved) that is still unread once the outbox's queued marks are applied, else on the page's newest
  card.
- Read flags are global. The ← swipe toggles read in every lane, and so does **the row's read
  toggle** (2026-10-19, D86): a hover control under the ★ on every list row, the mouse's path on
  a desktop, where the swipe is touch input — a ring with a check on an unread row ("Mark read"),
  bare on a read one ("Mark unread"); absent where the primary pointer is a finger. Each article
  has **mark unread** (the `u` key and the menu item act on the current article only). **Mark all read** exists for
  `all`, `f:`, `t:` and `w:` lanes, up to the newest card shown, with an undo snackbar (`changed`
  ids); it is the only mark that offers undo.
- **The lane window.** Each view keeps one client-side window, shared by the list and the reader.
  Every card received stays resident; DOM rows trimmed by windowing re-materialize from it, never
  from the server. A server page never replaces a resident card, and after jumps the window may hold
  disjoint ranges. ←/→, has-left/has-right, the prefetch target, the pager preview and the pills are
  computed from it. A `before`/`after` request (limit 100) is made only when a step comes within
  about 5 cards of a range edge. Bodies are prefetched about 3 ahead in the direction of travel;
  media for the next article only. This is what keeps the unread-only view **frozen for its
  lifetime**. Explicit lane entry reloads it (picker, W/S, back/forward, a Show-read flip, a new
  instance); adopting a `gen`, pull-to-refresh and the arrivals reopen only page in newer cards.
- A lane opens at `at=first_unread` (its oldest unread card), else its newest: the view's entry page
  and anchor; the reader shows the placeholder there, not the card (D79). ★ Saved opens at its
  earliest-saved unread card, else its earliest save (srr's queue front).
- **Pills**: arrivals pill = the top range's `newer_unread`, less the client's own marks above it.
  Next pill = the resident unread cards after the cursor in its range, plus that range's top-edge
  `newer_unread`. In ★ Saved, the remaining resident set; no request. In a search, the resident matches after
  the cursor in reading order, read or not (D87's countdown; no total is known, so it grows as older
  pages load); from an article that is not a match, every resident match.
- **Badges** come from `state.feeds[].unread` and `state.watch[].unread` with §4.4's ordering rule. A
  watch lane's badge is its unread hits (a change from srr's total hit count); the watch-rule card
  that showed Matches = `total` and Coverage = `since` → now went with the picker's Info mode (D82),
  so a rule has no card. The empty/caught-up states use Σ `feeds[].total` and
  the lane's counts; list growth detection compares `last_id`.
- **Removed with the frontier model**: "Mark unread from here", the landing-jump "Marked N read —
  Undo" offer, srr's unread-only "not started" placeholder and `startFeed` (D79's not-started
  placeholder above is lane entry's, with no frontier behind it), per-feed and per-tag resume
  positions, the "Search unavailable while the index rebuilds" and "Optimizing for faster loading…"
  status rows, and the Sync status rows.

### 5.3 Lanes, list, search

- `list.ts` keeps windowing, day dividers, swipes and pull-to-refresh; its cards come from the lane
  window, filled by pages of 100 and painted 30 at a time. Ordered `nav/lane-*.ts` shrink to a lane
  token plus window cursor; the synchronous `matches`, the watch-plane walks and every
  `total_art − 1` clamp are removed. `lane-saved.ts` and `saved.ts`
  (`savedNeighbor`, `savedAhead`, `savedGhost`, `isSaved`) keep walking their resident sets locally,
  with `model.saved` = `state.saved` with the outbox's pending saved ops replayed over it in record
  order, re-applied after every state adoption; the client refetches the saved lane only on lane
  entry or when one of the first 1,000 ids of `state.saved` has no resident card.
- The URL hash grammar (`route.ts`) is srr's with one more form (D84) and `pos` is the article id.
  The reader maps a bare id → `f:<id>`, a bare tag → `t:<tag>`, `~saved` → `saved`, `w:<rule>` →
  `w:<rule>`, and `q:<query>` plus at most one scope token → `lane=search&q=&scope=`. `~saved` plus
  one bare id or tag (`#!~saved+<id>`, `#!~saved+<tag>`) is the saved set scoped to that feed or
  tag — the `saved` lane with a client-side scope (§4.2); `~saved` with a watch token or a token
  naming nothing is the plain queue (a rule's hits are not told apart among the saves). Any
  saved lane keys as `~saved`, so what holds for ★ Saved (no mark-all-read, the unsave ghost, ★
  pressed) holds for its scoped forms; the readout reads `★ <scope>` ("★ Sport"), the plain queue
  "★ Saved". A multi-token union hash falls back to `all`.
- `search-ui.ts` stays and drives `lane=search`, sending the raw query. A search is an ordered
  window like a lane's (D88): it opens with `at=newest` and its landing is that page's newest card,
  it pages `before=<lowest resident>` as the list scrolls older and `after=<highest>` on a refresh,
  its top terminus reads LATEST and its bottom OLDEST, and the list draws its day dividers as in an
  ordered lane. ←/→ and the next pill follow the response's order, newest first (D87): → is the
  next older match, ← the next newer (D31 kept). A search lists only its matches (operator decision
  2026-10-20, D88): the article on screen when a query is typed stays in the pane but is never a
  row, no request is sent for it on a keystroke, and from it ← has nothing and → is the newest match
  (`at=newest`, as the `q` key). Only a navigation that names an id (a `#pos` hash, the player's
  jump-back, `goTo`) sends `at=<id>`: a match becomes a resident row with its neighbours and keeps
  its place, a non-match is shown without a row, and an id with no row lands on the placeholder. A superseded request is aborted on each debounced keystroke, and
  a page that resolves after its abort is dropped. Below the 3-letter rule (§4.3) — counted in code
  points, `[...word].length`, over the same `fold()` — it shows "Type at least 3 letters" and sends
  nothing. There is no truncation note (the 500 cap and its note went with D88); only the entry
  page's 503 shows the "timeout" note, and a later page's 503 is a retryable page error as in any
  lane; the short-word note is deleted. `matchSpans` highlights over the same `fold()`: non-last words and a
  short last word as whole words, a last word of 3+ letters as a prefix.
- The **feed card** is the feed editor (§2.2), a native `<dialog>` opened from a Manage-face row
  (D82). In edit mode its head carries two compact readouts (D85): the **status block**,
  right-aligned on the title's own row — the "fetched <age>" / "never fetched" age and the health
  chip as a button (`● Healthy`, `● Stale`, `● Error ×N` with the failure streak) whose tooltip and
  tap-open detail panel hold Last fetched, Last new article, Latest published and Failed attempts
  (when any) — and, under that row, the **content line** — `N articles · U unread · <bytes> stored`,
  `· <bytes> assets` when any — followed by the fetch notes (the error box, the "N new articles"
  line), all built by `frontend/src/js/manage/feed-health.ts` from the resident `state.feeds` row;
  add mode has none of them. **Fetch now** is a footer button beside Preview: it sends
  `POST /api/fetch?id=<id>` (§4.5), reads "Fetching…" while the stream runs, and rewrites the head's
  own nodes from the feed's frame: the healthy chip and age, "Last fetched" now and, with new
  articles, "N new articles"; on a failure the error text and a bumped `×N`. Only the card's DOM
  moves: `state.feeds` is never written from the stream, the refresh the stream's end asks for
  (`refresh.requestRefresh()`) is the truth, and the open card keeps its streamed rows until it is
  closed and reopened. A transport failure takes the reader's usual error path (an expired session
  raises the session prompt) and leaves the card usable; closing the card aborts the request.
  A renamed feed re-titles
  its picker row after the refresh the save asked for, with no reload (D81). The store card (the
  Manage face's "Manage feeds" title, on the reader's overlay, where nothing stacks above it) opens with a
  **Store** section — "Last fetch" with a pulse chip (ok under 6 h, warn
  past 6 h, crit past 24 h or never fetched while feeds exist) and, when the pulse is not ok, the line
  "last fetch <when> — fetch loop may be down" — and ends in its own actions row: **Fetch all** (the
  one fetch runner's button, reading "Cancel" while the cycle runs, with the readout "Fetching… N
  feeds, K new" per frame and "Fetched N feeds, K new" at the end, ", F failed" when any; closing the
  card aborts it; a second cycle is refused in place, never queued) and **Maintenance…** (the dialog,
  which carries the same button with the per-feed log). The tag card (a Manage-face caption, on the
  same overlay) has no actions row.

### 5.4 Light offline

The service worker shrinks from ~870 to ~150 lines:

- shell: cache-first (hashed assets), as today;
- `/api/state`: network-first; the cached copy answers only a request without `If-None-Match` (a cold
  boot); a failed poll gets the network error;
- `/api/list`: network-first, falling back to the last cached response for that URL; it caches only
  2xx JSON and keeps the newest 200 URLs (in `Cache.keys()` order);
- `/api/article/{id}?i=…`: cache-first in `drr-articles-<i>`, storing only 2xx responses and only for
  the SW's current instance; bounded to the ★ Saved ids plus the 2,000 most recently stored entries
  (in `Cache.keys()` order); viewed articles
  are cached on view and the ★ Saved queue is pre-cached in the background; when the instance
  changes, every other `drr-articles-*` cache is deleted;
- `/assets/*`: cache-first with a size-bounded LRU;
- never caches a redirected response or a non-JSON response on `/api/*`; pruning runs only after a
  successful online `/api/state`.

**The outbox.** Read and saved marks, online and offline, go through one outbox with exactly one
request in flight. It is a single `localStorage` key, `drr-outbox`, written via `storage.ts`:
`{i, read: {id: [read, feed, wasRead]}, saved: [[id, saved], …], lane: [{lane, upto}, …]}`. `saved`
and `lane` keep record order; re-recording an id moves it to the end; recording a lane op deletes the
pending `read` entries it covers. Flush triggers: 1 s idle, `pagehide`/`visibilitychange` (with
`keepalive: true`), and `refresh.ts`'s triggers. Flush order: lane ops, then one `POST /api/read` per
flag value, then saved ops. A 2xx JSON clears the sent entries if they are unchanged, and its counts
are applied in the same step (§4.4). 408, 409, 429, 5xx, a network error or a non-JSON 200 keep them
(the session-expired case shows the reload prompt and keeps the queue); any other 4xx, including 412,
drops them. There is no backoff timer. Offline mark-all-read applies locally to resident cards; its
undo removes the lane op if it has not been sent. Two tabs marking at once can lose an entry, which
then shows as read until the next state. drr runs on its own hostname, so there are no srr caches or
`localStorage` keys to migrate.

### 5.5 Deleted from the reader

`data.ts`'s pack internals (~1,000 lines), `idx.ts` (its `lowerBound` moves first;
`nav/lane-search.ts` imports it), `names.ts`, the binary decoders, `search.ts`'s bloom/shard engine,
`watch-plane.ts`, the frontier model in `seen.ts`, `sync.ts`, most of `profile.ts` (backup keeps UI
preferences only), `mounts.ts`, filter pins in `pin-ui.ts` (saved-asset pinning stays, with
`pin.ts`), most of `sw.ts`, `parcel/resolve-store.js`, the `servep` dev script (`make dev-fe` and
`make design` run Parcel beside `drr serve`, proxied by `.proxyrc.js`). Kept: the pager, split view,
player (keyed by article id), lightbox, design harness (served by `drr serve` over a fixture
database; `design.json` moves next to the fixture) and the admin console (folded into the reader on
2026-10-19, D81; §2.2).

## 6. Importer

`drr import srr --from <srr dir> -o <dir>` — one-shot, read-only on the source, run while srr keeps
running. `<dir>` must exist, be writable, and hold nothing but a failed run's leftovers (`.import/`,
plus `assets/` beside it when `drr.db` is absent, from a run interrupted between its renames),
which are deleted. Everything is built in `<dir>/.import/`: a fresh `drr.db`, the bodies in its
rows, and `assets/`. After verification the importer closes the database and asserts that no
`drr.db-wal` remains, then calls `syncfs`, renames `assets/` into `<dir>`, renames `drr.db` last
with `RENAME_NOREPLACE`, then removes the empty `.import/`. (Until D74 it also staged and renamed
`packs/`.) A failed import leaves nothing a re-run cannot clear. It runs as `drr` with the `caddy`
group (§7). `drr import srr` is Linux-only: its `syncfs`/`renameat2` calls sit in a `//go:build
linux` file, and on darwin the command fails with "drr import srr requires Linux".

- **Snapshot**: read `db.gz` → `manifest/<m>.gz` and the data objects it names (immutable for 32
  generations, ~2.5 h at a 5-min loop, which bounds the import's duration), plus `config.gz` once
  (read `db.gz` before and after it; restart if any feed id→url pair changed). Config entries for
  feeds absent from `m` are ignored; a watch pattern without a floor in `m`, or a floor without a
  pattern, is dropped with a warning.
- **Frozen decoders** (`internal/srrimport`, copied from the `drr-fork-point` tag): JSON structs for
  `db.gz`, the manifest and `config.gz`, plus srr's `parseSeen`/`readLenPrefixed` (`seen.go`). No idx,
  `idx_layout.gen`, watch-plane or aref decoder. They read the local filesystem directly and import
  nothing from `drr/mod` or `drr/ingest`; the package is excluded from coverage floors.
- **Articles**: walk `m`'s `names.data` in positional order, then `names.deltas`. Chron = the line's
  ordinal; feed = the line's `f`. A line is imported iff `feeds[f]` ∈ `m` and chron ≥ `add_idx`
  (skipping removed feeds, expired rows, id-reuse orphans and compaction tombstones, which leaves
  gaps). Its body is the line's article encoded per §3.2, inserted with its row. The articles
  sequence is set to srr's `total_art − 1`; the feeds sequence to the highest imported feed id;
  `settings.fetched_at` to srr's root `t`. **Every imported article and hit starts read**; articles
  drr fetches later start unread. Each imported row gets its `articles_fts` entry
  (`foldSearchText(title)`) and its `article_assets` rows; `total`/`unread`/`cb` (Σ `isize`) are
  computed from the imported rows, and each rule's `total` from its imported hits (`unread` 0).
- **Everything else**: feeds keep their ids, config, health and `etag`/`last_modified` (so the
  first drr fetch is incremental, not a re-ingest); recipes; the seen pool, srr's per-feed `bg`
  becoming `window = 1` rows (`SetSeenWindow(feed, bg, 0)`, D92); the `dd` default.
- **Watch rules**: each rule's hits are computed by evaluating its spec (`mod.ParseMatch`) over every
  imported article with id ≥ `wf[r]` — a one-time import pass, not a backfill, which also fills srr's
  `[wc, total_art)` sync gap. `since` = the `fetched_at` of the first imported article with
  id ≥ `wf[r]`, else the import time.
- **Asset references** are recomputed from the imported bodies (srr's `collectAssetRefs` over every
  imported article's content): `n` = imported articles referencing the key; `owner_feed` = the feed of
  the lowest-id referencing article; `size` = the copied file's size; `ab[owner] = Σ size`. srr's aref
  sidecar is not read. A key no imported article references is neither copied nor counted. A
  referenced key whose file is missing at copy time still gets its row — `n` and `owner_feed` as
  usual, `size` 0, nothing added to `ab` — which keeps the refcount exact if a later fetch re-uploads
  it (§3.4); the key is reported per article.
- **Assets** are **copied** (temp file + rename) from the srr store; a key missing at copy time (srr's
  expiry deletes outside the K window) is reported per article. srr writes assets only by temp file +
  rename, so copying while srr runs is safe.
- **No state import**: no read positions, ★ Saved or preferences.
- **Verification** (fails the import loudly on any mismatch): the walk yields exactly
  `m.total_art` lines and the deltas exactly `m.na`; each feed's row count equals
  srr's `total_art − xp` for that feed; a random sample of the built rows' bodies decodes to the srr
  lines' articles.
  A decrease of `a` along the walk is counted and reported as a warning, not a failure (drr tolerates
  it, §3.5, and srr stamps `time.Now()` without a `max`). Running `srr inspect --validate` on the
  source first is recommended.
- `settings.instance` is generated when the database is created, so every import has a new one.

## 7. Running beside srr (operator-run)

**2026-10-18:** the beside-srr period ended — srr was retired and drr runs alone, and the two
Telegram guards below were lifted (`drr.yaml` now carries the `telegram` scope, nothing excludes
those feeds, and drr is the session's only client); what follows records the deployment as it ran.

Every step on dmz or bastion is an operator action; it is prepared, then executed only with the
operator's go-ahead.

- `/opt/drr/bin/drr`, system user `drr`, a hardened `drr.service` copied from `srr.service`'s
  sandboxing (`MemoryDenyWriteExecute=yes` is compatible with the pure-Go driver), `/srv/drr`,
  `/etc/drr/drr.yaml` (its own copy of the secrets, minus the `telegram` scope — below),
  `127.0.0.1:8089`.
- **Import / re-import**: `install -d -o drr -g drr -m 0750 /srv/drr.new`;
  `sudo setpriv --reuid=drr --regid=drr --groups=caddy -- /opt/drr/bin/drr import srr --from /srv/srr
  -o /srv/drr.new`; stop `drr.service` and every `drr mcp`/CLI session;
  `mv /srv/drr /srv/drr.old && mv /srv/drr.new /srv/drr`; start; delete `drr.old` after the soak. The
  first install imports directly into `/srv/drr`. Copying assets costs ~4.4 GB more disk (dmz goes
  from about 11 % to 13 %).
- **Load on the 4-core box**: `DRR_ASSET_WORKERS=1`, `CPUWeight=50` (srr keeps 100), its own cache
  dir. drr re-downloads and re-transcodes media srr already holds; that is accepted for the soak.
- **Stateful ingests**: srr-telegram's Telethon session cannot be shared between two processes
  (Telegram may invalidate a duplicated auth key, breaking srr's production ingestion). Two guards
  are in place before the first `systemctl start drr`: `drr.yaml` omits the `telegram` secret scope
  (SEC5 fails closed; those feeds get no `SRR_TG_*` on any path — loop, admin fetch, CLI, MCP), and
  `drr.service` excludes those feeds from the loop (`DRR_FETCH_EXCLUDE_FEED`/`_TAG`). Both stay until
  the operator authorizes a second Telegram session for drr.
- **Digest**: srr-digest-gen keeps running against srr (it needs `srr art` and `srr syndicate`);
  drr receives the digest only by fetching its feed (`cdn.example.com/out/digest.rss`) like any other.
- **Caddy**: `/etc/caddy/sites/drr.caddy` for `drr.example.com` (resolved by the `*.example.com`
  wildcard): `@portal path /auth /auth/*` → Authelia `127.0.0.1:9091` ahead of the gate;
  `forward_auth` on every path except the portal and `^/sw\.[0-9a-f]{8,}\.js$` (browsers fetch the
  SW script without cookies) — a third Authelia `access_control` rule and its own session cookie;
  the fetch-only matchers on `path /api/*` only; `reverse_proxy 127.0.0.1:8089 { header_up Host
  localhost:8089 }` for everything else. Validated as the caddy user before reload.
- **CLI and MCP** run as `sudo -u drr`.
- **Watchdog**: `ep_drr` (the Authelia 302 at the front door) plus a read-API probe that runs on dmz
  over loopback — `ssh dmz curl -s -H 'Host: localhost:8089' http://127.0.0.1:8089/api/state` — and
  checks that `fetched_at` is younger than 3× `--interval`.
- A `drr serve` restart is a reader outage while Caddy stays up (the trade the static decision record
  describes); `Restart=always` and a startup that does no work beyond opening the database and
  applying any pending migration (§3.4) keep it short; there is no recovery step.

## 8. Testing and gates

- **Engine (Go)**: migration 2 over a schema-1 data dir written by hand, `packs/` included: every
  member lands in its row byte for byte with its `isize` and `article_assets` rows, `packs/` is left
  byte-identical, and the note is logged once; a truncated pack, a range past its pack's end, a
  member that does not inflate or a missing pack fails the whole migration and leaves version 1. A
  body reads back byte for byte, and an id without one is gone or missing per §3.5. Migration 4 over
  hand-built schema-2 and schema-3 stores moves every body into `bodies` byte for byte, keeps the
  `articles` sequence and recreates the six indexes exactly, and a foreign-key violation rolls it
  back whole; a failed body insert leaves no article row, and a delete leaves no body row. The SQL
  check finds each drift §2.4 lists, a damaged body's framing, an article without its body and a
  body without its article included; `--repair` fixes the repairable ones (an orphan body is
  deleted), refuses on a failing `integrity_check` or a damaged or missing body, and finishes its
  sweep and re-check after the caller goes away (D50). A failure a test needs is a real condition,
  not an I/O seam (D74): a shard dir without search permission, a deferred foreign key that fails
  the COMMIT, a read-only shard under the sweep. (Until D74 an in-process stop-after-k seam refused
  every pack mutation and COMMIT past k, and pack rotation had its own tests.) One subprocess test:
  a second process's `BEGIN IMMEDIATE` waits, then answers 409, and a holder killed with `kill -9`
  releases the lock. Expiry skips saved rows, and expiry and feed deletion release keys through
  `article_assets` without reading a body; the asset-vanished discard; a mark committed between the
  snapshot and a feed's write transaction leaves counters equal to a recount; a stale `user_version`
  or a swapped `drr.db` aborts a write; a table-rebuild migration runs under `foreign_keys=OFF`; the
  FTS5 availability check.
- **The fetch cycle (Go, D75)**, end to end through `runFetch` against local servers: a feed held at
  its server does not keep another feed's articles or `gen` from the reader, and `fetched_at` stays
  non-decreasing in id across their commits (`TestFetchCommitsEachFeedAsItFinishes`); a feed's batch
  takes ids in publication order, dateless items first, and the feeds take theirs in commit order
  whatever their dates (`TestFetchWithinFeedOrderDatelessFirstNoCrossFeedSort`); a feed whose
  `COMMIT` fails writes nothing of itself, fetch state included, while the others commit and the
  cycle end still stamps and expires (`TestFetchFailedFeedCommitIsIsolated`), and the cycle returns
  that error joined with a failed cycle end's (`TestFetchReturnsTheFeedErrorAndTheCycleEndError`); a
  guard discard costs its feed alone (`TestFetchGuardDiscardLeavesTheOthersCommitted`); a graceful
  stop commits the feed already fetched, never starts the next and runs the cycle end
  (`TestFetchShutdownCommitsReadyFeeds`); a zero-reference asset a slower feed finds on disk
  survives a faster feed's commit and is referenced by the slower one's, because only the cycle end
  sweeps (`TestFetchSweepsOnlyAtTheCycleEnd`); a cycle where every feed answers 304 still moves
  `fetched_at`, or `gen` within the same second (`TestFetchQuietCycleStillStamps`); alerts follow
  feed commit order, and a feed whose `COMMIT` fails fires none and hands its turn on without
  holding a slot (`TestFetchAlertsFollowFeedCommitOrder`); a blocked notify hook holds no fetch slot
  and the cycle returns only once its alerts are out (`TestFetchBlockedNotifyHookHoldsNoSlot`); a
  panic in an alert's delivery is recovered and strands no later turn
  (`TestFetchAlertHandOffRecoversAPanic`).
- **Query semantics (Go)**: `list` (every cursor, the `at` card and its fill rule, `more_*`, members
  and non-members, unknown lane tokens), `first_unread`, `newer_unread`, `search` (fold, quoting, the
  3-letter rule counted in code points, whole-word matching of words under 3 characters including a
  short last word, the `*` only on a last word of 3+, scope, the keyset pages and their cursors, the 503 timeout), saved
  operations, `watch_hits.read` and the mark operations against a **brute-force oracle
  over a plain slice** (the shape `nav.test.ts:3-58` already uses for `findLeft`/`countLeft`); keyset
  paging under concurrent commits; counters equal recomputed counts after every operation. The plan
  gate asserts the named index for each query shape:

  | Query shape | Index the plan must use |
  |---|---|
  | `all` with `unread=1`, `first_unread`, `newer_unread`; `POST /api/read/lane` on `all` | `articles_unread_id` |
  | `f:`/`t:` with `unread=1`, `first_unread`, `newer_unread`; `POST /api/read/lane` on `f:`/`t:` | `articles_unread` |
  | `f:`/`t:` | `articles_feed` |
  | `w:` | `watch_rule` |
  | `w:` with `unread=1`, `first_unread`, `newer_unread`; `POST /api/read/lane` on `w:` | `watch_unread` |
  | Per-article hit delete and update | the `watch_hits` primary key |
  | Expiry probe | `articles_feed_fetched` |
  | Expiry ranged delete | `articles_feed` |
  | Saved lane | `articles_saved` |

  A temp b-tree is allowed only where a plan row says `.withTemp()`: the `t:` IN-list
  (`feed_id IN (SELECT id FROM feeds WHERE tag=?) [AND read=0] AND id<? ORDER BY id DESC LIMIT n`),
  the expiry probe (which sorts the feed's young `(feed_id, fetched_at)` index entries by id, index-only),
  the listing's ranged page ids and needle scan, and the search's card join.
- **API contract**: Go `httptest` over every route — statuses, 304s, 400 (missing `i`), 405, 410,
  412, 415, trailing-JSON 400, the guard tables (API fetch-only; shell and assets allowed per
  destination; loopback Host), the per-route headers, the asset Content-Type table, `Vary`, and the
  srr fix's attack corpus unchanged. `data.ts`, `nav` and `list` get TS unit tests over a fake
  `apiGet`: a slice-backed fake server implementing §4.2 for list, mark and saved flows (the shape of
  `nav.test.ts:3-40`), plus canned DTO-typed 409, 412, 5xx, a 30 s abort and a non-JSON 200. There is
  no separate TS contract layer.
- **Browser e2e** (headless Chrome against the real `drr serve` with the embedded reader): boot
  (concurrent requests, a persisted instance), paging, shown-means-read landings and the lane-entry
  placeholder (D79; reading vs resume landings and the forward-read mark until 2026-10-19), the
  frozen unread view, a commit landing between two page requests (gen adoption
  mid-scroll), mark-all-read + undo, search (the 3-letter rule, a whole-word highlight for a short
  word and a prefix highlight for a 3+ last word), ★ Saved, offline (a cached
  article; outbox replay after reconnect; a 409 keeps the op queued), a re-import changing `instance`,
  the management surfaces (the picker's Manage face, the feed card with its status and content
  lines, Recipes, Maintenance), the framing refusal, the
  reader attack corpus.
- **Importer**: fixtures are generated from a worktree at tag `drr-fork-point`: (a) `TestChaosStore`
  seeds 12345, 7, 99 and 2026, plus one store ending on a live delta chain, each checked against its
  own `chaos-oracle.json`; (b) one small store scripted with srr's CLI over local feeds: two watch
  rules (one created mid-history), assets shared by two feeds plus one referenced key deleted from
  disk, a non-default recipe with feed overrides and a secrets grant, `etag`/`last_modified` on a
  feed, a `bg` snapshot (read back as window rows), and seen entries with `dd`/`dt`; its expectation is a recorded dump of the imported rows.
- **Performance gate** (`make perf`): a 1M-row drr database built by bulk SQL with bodies whose
  stored gzip members follow the production store's sizes (median ≈ 2.3 KB, p95 ≈ 7.2 KB, ≈ 23 %
  over 4 KB, max ≈ 280 KB), so its rows have production's density, and cached per schema version,
  with two read distributions — *caught up* (a ~96 % read prefix, an unread
  tail, one old unread article) and *backlog* (~20 % unread) — anchors `newest`, `oldest`,
  `first_unread` and a deep id, a tag containing the largest feed, a caught-up watch rule and a dense
  rule (≥ 30 % of rows), and a search mix of `at=newest` pages including `"con"*`, `"des"*`, a short-word query
  `"de" "la" "con"*` and a scoped `t:<small tag> "con"*`, plus, as information, `"con"*`'s
  `newer_unread` walk at `oldest` and at the deep id (§4.3). Each run also measures one mark, one lane
  mark of the *backlog* distribution's `all` lane, and one expiry cycle. Measured on gateway
  pinned to 4 cores (`taskset -c 0-3`, `GOMAXPROCS=4`) with p95 budgets: `state` ≤ 50 ms, `list` ≤
  30 ms, `article` ≤ 10 ms, `search` ≤ 150 ms; re-measured once on dmz before §7. It replaces the
  static stress layer.
- **Docs and tooling reset**: drr gets a new concise `CLAUDE.md` describing its own architecture.
  srr's static-contract text — the Data Contract, the `MANIFEST`/`DELTA-TAIL`/`MULTI-STORE`/
  `STATIC-ENGINE`/`INBOX`/`STORE-VISIBILITY` docs, `.claude/agents/idx-format-reviewer.md` and
  `pack-inspector.md`, the pre-edit hook's `packs/` guard — is deleted from drr.
- **Gates**: `make verify` = lint + format + typecheck + Go and TS unit tests + build +
  `generate-check` + the Go httptest API layer; `release-bins` joins `verify-be`, so a platform break
  fails the gate rather than the deploy. **Until drr has a remote, the merge gate is local** and grows
  with §10: `make verify && make release-bins` from step 1, plus `make perf` from step 3, plus
  `make test-browser` from step 5. The static browser suite is not run in steps 2–4, because the
  reader it drives no longer has a store. The integrator runs the gate before every merge to drr's
  main; once a remote exists, `ci.yml` runs the full gate and the browser job is required. Coverage
  floors are re-targeted to drr's packages.

## 9. Prerequisite: the srr security fix

The coupling map behind this design surfaced a zero-click shell execution in srr (feed content →
reader `<img>` → same-origin `GET /api/preview?ingest=<cmd>` → `/bin/sh -c`), verified locally on
2026-10-05. A Caddy stopgap is live on dmz; the code fix (fetch-only `hostGuard`, POST-only probes,
JSON content-type and single-value bodies, the reader's resolved-origin asset-key rule, content
judged against the store it came from) is integrated on srr's local main (`0176f24..99d5150`, 18
commits; `make verify` and `make test-browser` green), not yet released. drr is cloned from that
main, and §2.6 makes its rules permanent invariants.

## 10. Suggested build order (input to the implementation plan)

1. Clone; tag the fork commit `drr-fork-point`; rename (§2.1); embed the reader (§2.2); SQLite open,
   pragmas, schema v1 and migrations.
2. Writer: the commit protocol (§3.3), then feeds/recipes/watch/dedup/expiry/assets onto SQLite; the
   fetch pipeline's write transaction; CLI and MCP re-plumbed; `store check`; the engine tests (§8).
   This step deletes `e2e/contract`, `e2e/stress`, the pack chaos/crash harnesses and the idx
   fuzzers, which the SQLite writer makes unrunnable.
3. Read API (§4) with its Go httptest contract tests, the brute-force oracle, the plan gate and
   `make perf`.
4. Importer (§6): copy `internal/srrimport` from the tag; generate the fixtures from a worktree at the
   tag; a first real import of a scratch copy of `~/public/srr.tmp/packs` migrated to v3 by the tagged
   binary (`srr -o <copy> store dedup --days 30`), with its `assets/`.
5. Reader: the `data.ts` facade and boot, the lane window and read-state UX, lanes/list, search, then
   the light-offline service worker and the outbox; the TS unit tests over a fake `apiGet` and the
   drr browser suite, replacing the static parts of `e2e/browser`.
6. Delete the static machinery and the docs reset (§2.5, §8), each deletion paired with its
   replacement gate.
7. Deployment beside srr (§7), operator-run.

## 11. Decisions taken while writing this spec

Confirmed by the operator: the forward-read marking of a resume-landed article (§5.2; replaced
2026-10-19, D79) and the 3-letter search rule with exact ranking (§4.3; the ranking replaced by
newest-first order on 2026-10-20, D87). The rest follow from the
operator's answers and stand unless the operator objects:

1. **Windows builds are dropped** — pack rotation fsynced a directory (until D74) and ingest/pipe
   commands run through `/bin/sh -c` (§2.1).
2. **Read flags are global**, including in ★ Saved, search and watch lanes (§5.2).
3. **A watch lane's badge counts unread hits** instead of all hits (§5.2).
4. **★ Saved keeps srr's queue order** and opens at its front (§4.2, §5.2).
5. **Saved articles never expire**, restoring srr's "a saved article stays loadable"; deleting a feed
   deletes its saved articles, and the confirmation says how many (§3.5).
6. **Mark-all-read is not offered for ★ Saved or search** (§4.2).
7. **The search lane ignores the Show-read toggle**, as srr's does (§4.3).
8. **Frontier-only conveniences are removed**: "mark unread from here", the landing-jump undo offer,
   per-feed resume positions, srr's not-started placeholder (§5.2; D79 brought a lane-entry
   placeholder of its own on 2026-10-19).
9. **The importer copies assets** (~4.4 GB) instead of hardlinking them, so it never needs root and
   never shares an inode with srr (§6, §7).
10. **No compaction in v1** (§3.5); since D74 a deleted body's pages are SQLite's to reuse, and
    since D78 `drr store vacuum`, an operator action, returns them to the filesystem.
