# CLAUDE.md

## Project

**drr frontend** — the reader and the admin page. Zero runtime dependencies: TypeScript, Parcel,
plain CSS. Both are built into `dist/drrf/` and embedded in the `drr` binary, which serves them with
the API from one origin. The reader talks only to drr's read API (spec §4, §5 of
[`docs/DRR-DESIGN.md`](../docs/DRR-DESIGN.md)); there is no static store to read.

## Commands

From the repository root (`make`), or `npm run <script>` inside `frontend/`:

- `make test-fe` — vitest (jsdom). `make typecheck-fe` — `tsc -p tsconfig.check.json`, the only
  gate that reads types (Parcel strips them, vitest transpiles, ESLint is not type-aware); it
  covers `src/js` and `src/sw.ts`, not the tests. `make lint-fe`, `make format-fe`,
  `make format-check-fe`.
- `make build-fe` — `dist/drrf/` (the reader, then the admin page, as two Parcel builds).
  `make smoke-fe` — `e2e/boot-smoke.mjs`, a Chrome-free check of the built bundle. Both run in
  `make verify-fe`.
- `make test-browser` — the browser suite (`e2e/browser/`): headless Chrome against a real
  `drr serve` per test file. Part of the merge gate, outside `make verify`.
- `make dev-fe [DRR_DATA=<data dir>]` — Parcel's dev server on `:1234`, proxying `/api/` and
  `/assets/` to a `drr serve` (started on `DRR_DATA` when given, else expected at
  `DRR_SERVE_ADDR`, default `127.0.0.1:8089`) through `.proxyrc.js`.
- `make design-fixture` / `make design` / `make design-shots` — the design harness: build the
  curated fixture data dir, serve `/design.html` over it, screenshot every state. `design.html`
  is a dev-only page (never embedded); its states come from the generated, git-ignored
  `frontend/e2e/fixtures/design-store/design.json`, beside the fixture's `drr.db`.

## Architecture

Entry: `src/index.html` → `src/styles.css` + `src/js/app.ts`. The admin page is `src/admin.html` →
`src/js/admin/main.ts`: hash-addressed tabs (`#feeds`, `#recipes`, `#tools`) plus a feed segment,
`#feeds/<id>` (that feed's edit modal once the snapshot is loaded, its row flashed) and `#feeds/new`
(the add modal), parsed by `parseAdminHash` in `admin/store.ts` and consumed on arrival (the hash is
rewritten to `#feeds`, so a reload or a tab click does not reopen it). Its header's "Reader" link goes
to `./`, or to `./#!<id>` when admin was opened from that feed's card (`state.arrivedFrom`), and every
feed row links to its lane the same way; the reader's feed card links back with `admin.html#feeds/<id>`
and fetches the feed in place (D80). Links are resolved against the page, never root-absolute. The
service worker is `src/sw.ts`. The build's version label is substituted
by `parcel/transformer-define.js`. `src/js/format.gen.ts` is **generated** (`make
generate` from `backend/api_dto.go`): the API's wire interfaces and constants. Never edit it.

### The client core (no DOM)

| Module | Role |
|---|---|
| `timing.ts` | Every time bound the mutex depends on (`API_TIMEOUT_MS`, `DRAIN_WAIT_MS`, `LANDING_BUDGET_MS`, `BUSY_STUCK_MS`, `COMMIT_WAIT_MS`, `IDLE_FLUSH_MS`); `timing.test.ts` pins their inequalities (D35) |
| `api-url.ts` | The one canonical spelling of a request URL (`canonicalUrl`, `articleUrl`), shared with the service worker |
| `api.ts` | `apiGet`/`apiPost`: one timer per request over request and body, the caller's abort, and the error classes (`http`, `session`, `timeout`, `network`, `abort`, `json`); a redirected or non-JSON answer is an expired session. `apiStream`: a POST answered by an SSE body, the timer over the headers only, the caller's signal over the stream; a redirect, a 401 or a non-`text/event-stream` 2xx is an expired session |
| `sse.ts` | The SSE frame parser leaf (`readSSE(body, onEvent)`, `SSEEvent`; no imports): frames split on blank lines, `event:` and `data:` lines, `data` JSON-parsed or `null`. Shared by admin's `streamSSE` (`admin/api.ts`, which keeps its own fetch and errors) and the reader's feed card (`picker.ts`, "Fetch now") |
| `core-types.ts` | The request and window types (`PageReq`, `Page`, `LaneSpec`, `WindowDeps`), so the window builds without the modules wired into it |
| `state.ts` | The resident `/api/state`, its adoption rules (a higher `gen` or a new `instance` replaces it; a lower `gen` is a restored database), `countsRgen`, boot, and the request wrappers |
| `outbox.ts` | `drr-outbox`: marks and saves made locally, flushed on idle, on `pagehide` and on reconnect; which failures keep an entry is `api.ts`'s `keepsQueued` |
| `readstate.ts` | The read-flag overlay (an id's flag with the `rgen` it is valid for) and the badges: the server's counts plus the queued marks |
| `saved.ts` | ★ Saved: the server's set plus the outbox's queued saves |
| `data.ts` | The facade every surface imports: projections of the resident state (`Feed`, the totals, `lastId`) |
| `nav.ts`, `nav/` | Lanes and landings. `nav/window.ts` is the lane window (resident cards, disjoint id ranges with their own edge flags, the pills, the lookahead); `lane.ts` and `make-lane.ts` turn hash tokens into a lane, `lane-search.ts` holds the search lane's request discipline and `lane-saved.ts` ★ Saved's unsave-of-current ghost |
| `route.ts` | The URL hash grammar (`laneOf`, the lane tokens, `#pos`) |
| `refresh.ts` | The state poll and what a new `gen` starts |
| `prefetch.ts` | Neighbour article and media prefetch |
| `search.ts` | The search leaf: `fold`, `queryWords`, `shortQuery`, `matchSpans`, `truncationNote`. The fold matches the backend's byte for byte (`fold.vectors.test.ts`) |

### The surfaces

`app.ts` (boot, the command mutex `guard`, the session prompt), `effects.ts` (every paint that
projects `model.ts` atoms), `list.ts` and `empty-state.ts`, `reader.ts` and `article-view.ts`,
`menus.ts` and `dropdown.ts`, `picker.ts`, `search-ui.ts`, `pager.ts`, `pin-ui.ts` and `pin.ts`
(★ Saved articles' assets kept offline), `player.ts` and `player/` (the audio and video player),
`lightbox.ts`, `profile.ts` (the preferences backup, downloaded as drr-profile.json), and the layout modules
`layout.ts`, `pane.ts`, `split.ts`, `scroller.ts`, `gestures.ts`. Leaves: `model.ts` and
`signals.ts` (the reactive store), `keys.ts` (every storage key), `storage.ts`, `cache.ts`,
`fmt.ts` (sanitizing and routing article HTML), `urlish.ts`, `asset-key.ts`, `base.ts`,
`schema.ts`, `els.ts`, `motion.ts`.
The deep-dives of the layout, gesture, formatting and reactive modules are in
[`frontend/docs/ARCHITECTURE.md`](docs/ARCHITECTURE.md); read a module's section before editing it.

### How the reader works

- **Boot** sends `GET /api/state`, the landing list and the landing article concurrently when an
  instance is remembered; `index.html` preloads `/api/state`. The first `route()` consumes those
  requests unchanged (they are memoized by canonical URL).
- **Read state** is the server's flags, plus the overlay, plus the outbox. Cards are immutable: a
  card's effective flag is the overlay's when the card is older than the overlay entry. An
  acknowledgement lowers an entry to the response's `rgen` unless its id was marked again since
  (that mark stays queued); a dropped entry restores the previous value. Marks made offline wait
  in the outbox; a 401 or an expired session keeps them and asks for a reload (RDR-11).
- **Landings** all mark: an article is marked read the moment its body is shown (D79, spec §5.2).
  A lane entry from the reader lands on the not-started placeholder (cursor −1, Next armed with the
  backlog); the split view's resting pane is that placeholder and never lands on its own.
- **The lane window** answers ←/→, the next and arrivals pills, the prefetch targets and the
  pager preview synchronously. A page is requested only within 5 cards of an edge, and ranges merge
  only where the incoming page's own coverage reaches them. ★ Saved and search are the same
  interface over a save-ordered and a rank-ordered set.
- **Time budget** (D35): every nav landing carries one 45 s deadline; each request's timer is
  `min(30 s, deadline − now)`. The poll awaits only the outbox flush and one state request.
- **An instance change** (a new database behind the same origin) clears or re-keys everything
  keyed by article id; media state is keyed `${instance}:${id}`.
- **Search** needs a word of 3+ letters (`SEARCH_MIN_RUNES`), ranks on the server and shows a
  truncation note past `SEARCH_CAP` (`SEARCH_RANK_WINDOW` decides its wording).
- **Content URLs** (spec §2.6 item 4): a URL in an article that resolves to this origin is kept only
  when it is exactly `/assets/<key>`; `ping` and `background` are dropped. Third-party media loads
  directly.

### The service worker (light offline)

`sw.ts` over the pure, unit-tested `sw-policy.ts`, with five caches: `drr-shell-v1` (the app shell),
`drr-api-v1` (state and list responses), `drr-articles-<instance>`, `drr-assets-v1` (an LRU of 500
entries) and `drr-pinned-v1` (★ Saved articles' assets, exempt from the LRU). It never caches a
redirected or non-JSON `/api/*` response, never an `/api/export` navigation, and prunes only after a
successful state. `sw-grammar.ts` holds the asset and hashed-shell patterns.

## Tests

- **Unit** (vitest, jsdom): one `<module>.test.ts` beside each module. nav, list, data, outbox and
  readstate run the real transport over **the fake server** (`src/js/testkit/fake-server.ts`):
  spec §4.2 over a plain slice, with fault injection. `fake-server.vectors.test.ts` replays
  `backend/testdata/api-vectors.json`, which the backend writes from its real handlers, so the fake
  cannot drift from the server; `search.vectors.test.ts` and `fold.vectors.test.ts` do the same for
  search and folding.
- **`model.test.ts`** scans the source: each atom has exactly one writer, spelled
  `model.<atom>.set(` / `.update(` through `import * as model`.
- **Browser** (`e2e/browser/`, `make test-browser`): `e2e/drr-serve.ts` gives each test file its own
  data dir, its own `drr serve` (started before the first CLI write) and a fault-injecting proxy
  (`fail`, `hold`, `down`): Puppeteer's interception never sees what the service worker forwards,
  so faults and offline live in the proxy (D38, RDR-16).
- **Boot smoke** (`e2e/boot-smoke.mjs`): the built bundle boots, with no unreplaced define.

## Conventions

- Prettier: 3-space indent, no semicolons, 120 columns. ESLint's config is `eslint.config.mjs`.
- Ids are never tested for truthiness: id 0 is the first article and the first feed (D5, D42).
- Storage keys inherited from srr keep their `srr-` names (RDR-17); keys new in drr start `drr-`.
  CSS classes keep the `srr-` prefix.
- The reader's user-visible name is "drr".
- No production identifiers in code, tests or fixtures (D40): `example.com`-style hosts only.
