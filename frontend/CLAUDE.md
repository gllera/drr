# CLAUDE.md

## Project

**drr frontend** — the reader and its management dialogs (the feed editor, Recipes, Maintenance);
there is no admin page (D81). Zero runtime dependencies: TypeScript, Parcel, plain CSS. One Parcel
build into `dist/drrf/`, embedded in the `drr` binary, which serves it with the API from one origin.
The reader talks only to drr's read API (spec §4, §5 of [`docs/DRR-DESIGN.md`](../docs/DRR-DESIGN.md))
and, from its dialogs, the admin API; there is no static store to read.

## Commands

From the repository root (`make`), or `npm run <script>` inside `frontend/`:

- `make test-fe` — vitest (jsdom). `make typecheck-fe` — `tsc -p tsconfig.check.json`, the only
  gate that reads types (Parcel strips them, vitest transpiles, ESLint is not type-aware); it
  covers `src/js` and `src/sw.ts`, not the tests. `make lint-fe`, `make format-fe`,
  `make format-check-fe`.
- `make build-fe` — `dist/drrf/` (one Parcel build: the reader, its management dialogs in the same
  bundle). `make smoke-fe` — `e2e/boot-smoke.mjs`, a Chrome-free check of the built bundle. Both run in
  `make verify-fe`.
- `make test-browser` — the browser suite (`e2e/browser/`): headless Chrome against a real
  `drr serve` per test file, four files at a time unless `DRR_BROWSER_WORKERS` says otherwise. Part
  of the merge gate (`make gate`), outside `make verify`.
- `make dev-fe [DRR_DATA=<data dir>]` — Parcel's dev server on `:1234`, serving `index.html` and
  `design.html` and proxying `/api/` and `/assets/` to a `drr serve` (started on `DRR_DATA` when
  given, else expected at `DRR_SERVE_ADDR`, default `127.0.0.1:8089`) through `.proxyrc.js`.
- `make design-fixture` / `make design` / `make design-shots` — the design harness: build the
  curated fixture data dir, serve `/design.html` over it, screenshot every state. `design.html`
  is a dev-only page (never embedded); its states come from the generated, git-ignored
  `frontend/e2e/fixtures/design-store/design.json`, beside the fixture's `drr.db`. Its skeleton is
  `index.html`'s, never a copy: `parcel/transformer-skeleton.js` (wired for `design.html` alone in
  `.parcelrc`) puts `index.html`'s marked region (`srr:skeleton:start` to `:end`) in place of
  `design.html`'s one placeholder at build time (D128), so an `index.html` edit needs no
  `design.html` edit. The harness's own CSS (its panel, its transients' class-only stand-ins) is
  `src/design.css`, never in the shipped stylesheet.

## Architecture

Entry: `src/index.html` → `src/styles.css` + `src/js/app.ts`. Management is in the same document
(design §4, D81), as `src/js/manage/`: the picker (`picker.ts`, the lane sheet: a bottom sheet over a scrim, D97) has two faces (D82) that share only
the list container and the sheet's chrome — the Filter face (the title `Feeds ×N` picks All, ★ is a modifier on the lane
with the panel open — the plain saved queue from All, a feed or tag lane's own saved set from that
lane, back to the scope from a saved lane (D84) — and Show read; then the tag groups, watch rules
and feeds with counts, a row tap picking the filter; no All or ★ Saved row, D83. While a saved lane
is shown it is the **saved face**: only the feeds with saved articles under their tags, badged with
saved counts, every group open, no watch group, Show read hidden, the scope's row tinted, a row tap
opening that feed's or tag's saved set) and the Manage face (`Manage feeds`, the title, a tap opening the store
card, "Add feed…", a "Find a feed…" box, every feed once under plain tag captions that open the tag
card, each row with its host, an unhealthy one tinted). On the Manage face a feed row tap opens the feed
card, the strip's "Add feed…" the empty one, and the store card carries the pulse, "Fetch all" and
"Maintenance…"; the store and tag cards are `manage/group-card.ts`'s reader cards. The feed
card is the feed editor, `manage/feed-editor.ts` (Tag and Recipe side by side; the tag is picked from
chips — "untagged", the store's tags, a bare "+" chip named "New tag" opening the name box), whose head in edit
mode carries the readouts built by `manage/feed-health.ts` (D85): the **status block** right-aligned
on the title's row — the "fetched 4 hours ago" age and the health chip as a button (`● Healthy`,
`● Stale`, `● Error ×N` with the failure streak) whose tooltip and tap-open detail panel hold Last
fetched, Last new article, Latest published and Failed attempts — then the **content line** under
that row (`1 article · 1 unread · 99 B stored`, `· … assets` when any) and the fetch notes (the
error box, "N new articles"); "Fetch now" is a footer button beside Preview, streaming into those
nodes. `feed-health.ts` is also home to `feedGrade` and the info-grid primitives the store and tag
cards import; the Recipes and Maintenance
dialogs (`manage/recipes.ts`, `manage/maintenance.ts`) open from the settings menu (`menus.ts`, anchored on the `.srr-settings` button),
whose "Manage feeds…" row is the Manage face's only entry (`picker.openManage()`; closing the panel
leaves it, and the lane capsule's name always opens the Filter face); the menu is four
rule-separated groups (this lane, this device, the server, help). They are
native `<dialog>`s built per open by `manage/kit.ts`'s `openDialog` over `dialog.ts`, the reader's one
modal mechanism (D127), which every dialog opens through — the management dialogs, the reader's
cards (the image-proxy, shortcuts and reading dialogs, the store and tag cards) and the error popup
with the session prompt it becomes: shown with `showModal` in the top layer, so the last one opened
is on top (an error over a feed editor included) and the page behind is inert; Escape is claimed and
every other key stops at the dialog, so the picker beneath and `app.ts`'s keymap never see them;
removed on close (the skeleton's popup is kept). They read `GET /api/overview` lazily through `manage/overview.ts`
(one snapshot, one in-flight read) and every mutation ends in its `mutated()`:
`refresh.requestRefresh()`, then a re-read; `manage/*` writes no `model.*` atom. Requests go through
`manage/api.ts`'s `mapi` over `api.ts`'s `apiRequest`, so a dead session raises the reload prompt
from the one writer, and `errText` turns a failure into the dialog's sentence (the 409 lock
affordance included). `manage/fetch.ts` is the one "Fetch all" runner, shared by the store card and
Maintenance (one cycle at a time); `manage/health.ts` grades the store pulse; `manage/preview.ts`
renders previews into a sandboxed `srcdoc` iframe. `frame.ts`'s `refuseIfFramed` runs first in
`init()`: production refuses framing by header, the Parcel dev server sends none. CSS: `src/manage.css`
(imported by `styles.css` right after `tokens.css`) nests every rule under `dialog.srr-mdlg`, where
admin's bare class names stay legal and nowhere else; the four icons are the sprite in `index.html`'s
skeleton (`#srr-i-edit`, `-delete`, `-fetch`, `-preview`). The service worker is `src/sw.ts`. The
build's version label is substituted by `parcel/transformer-define.js`. `src/js/format.gen.ts` is
**generated** (`make generate` from `backend/api_dto.go` and the backend's constants): the API's wire
interfaces and bounds, `#sanitize`'s URL schemes (`sanitize.ts` builds its anchor allowlist from them)
and `drr_feed_health`'s thresholds (`feedGrade`, `isStale`). Never edit it.

### The client core (no DOM)

| Module | Role |
|---|---|
| `timing.ts` | Every time bound the mutex depends on (`API_TIMEOUT_MS`, `DRAIN_WAIT_MS`, `LANDING_BUDGET_MS`, `BUSY_STUCK_MS`, `COMMIT_WAIT_MS`, `IDLE_FLUSH_MS`); `timing.test.ts` pins their inequalities (D35) |
| `api-url.ts` | The one canonical spelling of a request URL (`canonicalUrl`, `articleUrl`), shared with the service worker |
| `api.ts` | `apiGet`/`apiPost`: one timer per request over request and body, the caller's abort, and the error classes (`http`, `session`, `timeout`, `network`, `abort`, `json`); a redirected or non-JSON answer is an expired session. `apiRequest(method, path, body?, {contentType?})`: the management dialogs' any-method form — no `i` unless asked, a raw body under the given type or JSON, classified exactly as the two above (so `model.sessionExpired` keeps its one writer). `apiStream`: a POST answered by an SSE body, the timer over the headers only, the caller's signal over the stream; a redirect, a 401 or a non-`text/event-stream` 2xx is an expired session |
| `sse.ts` | The SSE frame parser leaf (`readSSE(body, onEvent)`, `SSEEvent`; no imports): frames split on blank lines, `event:` and `data:` lines, `data` JSON-parsed or `null`. Its two readers are the feed card's Health section (`manage/feed-health.ts`, "Fetch now") and the management runner (`manage/fetch.ts`, "Fetch all"); each owns its request and what a failed one means |
| `core-types.ts` | The request and window types (`PageReq`, `Page`, `LaneSpec`, `WindowDeps`), so the window builds without the modules wired into it |
| `state.ts` | The resident `/api/state`, its adoption rules (a new `instance` or another `gen` replaces it; a restore is a new instance, D99, so no drr operation lowers `gen` under one), `countsRgen`, boot, and the request wrappers; it keeps the wire's `saved`/`sf` pair parallel through the outbox's saved ops, and `savedFeedOf(id)` zips them (−1 when unknown, D84) |
| `outbox.ts` | `drr-outbox`: marks and saves made locally, flushed on idle, on `pagehide` and on reconnect; which failures keep an entry is `api.ts`'s `keepsQueued` |
| `readstate.ts` | The read-flag overlay (an id's flag with the `rgen` it is valid for) and the badges: the server's counts plus the queued marks |
| `saved.ts` | ★ Saved: the server's set plus the outbox's queued saves; `savedFeed(id)` (this session's toggles first, then the state's `sf`) and `savedCountOf(feed)`, which the picker's saved face and the scoped saved window read (D84) |
| `data.ts` | The facade every surface imports: projections of the resident state (`Feed`, the totals, `lastId`) |
| `nav.ts`, `nav/` | Lanes and landings. `nav/window.ts` is the lane window (resident cards, disjoint id ranges with their own edge flags, the pills, the lookahead); `lane.ts` and `make-lane.ts` turn hash tokens into a lane (`keyOf` answers `~saved` for any saved lane), `lane-search.ts` holds the search lane's request discipline and `lane-saved.ts` ★ Saved's unsave-of-current ghost; a scoped saved window filters `model.saved()` by `WindowDeps.savedFeed` (a feed, or a tag through `feedTag`), its cards from the unscoped saved page; `savedScope()` is the scope's hash token ("" when none), `switchTokens` enters a multi-token lane, `filterLabel` reads `★ <scope>` for a scoped saved lane |
| `route.ts` | The URL hash grammar (`laneOf`, the lane tokens, `#pos`); `~saved` plus one feed id or tag is the saved lane with `scope` `f:<id>` / `t:<tag>` (D84), `~saved` with a watch token or an unknown one the plain queue (`scope: null`) |
| `refresh.ts` | The state poll and what a new `gen` starts |
| `prefetch.ts` | Neighbour article and media prefetch |
| `search.ts` | The search leaf: `fold`, `queryWords`, `shortQuery`, `matchSpans`. The fold matches the backend's byte for byte (`fold.vectors.test.ts`) |

### The surfaces

`app.ts` (boot, the command mutex `guard`, the session prompt), `effects.ts` (every paint that
projects `model.ts` atoms), `list.ts` and `empty-state.ts`, `reader.ts` and `article-view.ts`,
`menus.ts` and `dropdown.ts` (the reader's cards and the anchored menus), `dialog.ts` (the one
modal mechanism), `picker.ts`, `lane-swipe.ts` (the lane capsule's swipe), `search-ui.ts`, `pager.ts`, `pin-ui.ts` and `pin.ts`
(★ Saved articles' assets kept offline), `player.ts` and `player/` (the audio and video player),
`lightbox.ts`, and the layout modules
`layout.ts`, `pane.ts`, `split.ts`, `scroller.ts`, `gestures.ts`; `frame.ts` (the framing refusal,
first thing in `init()`). The management dialogs are `manage/`: `feed-editor.ts` (with `feed-health.ts`,
the feed card's Health and Content sections, `feedGrade` and the info-grid primitives), `group-card.ts`
(the store and tag cards), `recipes.ts`,
`maintenance.ts` over the foundation `kit.ts`, `overview.ts`, `api.ts`, `fetch.ts`, `health.ts`,
`preview.ts` and `types.ts`. Leaves: `model.ts` and
`signals.ts` (the reactive store), `keys.ts` (every storage key), `storage.ts`, `cache.ts`,
`sanitize.ts` (sanitizing and routing article HTML), `fmt.ts` (the time, size and label formatters), `urlish.ts`, `asset-key.ts`, `base.ts`,
`els.ts`, `motion.ts`.
The deep-dives of the layout, gesture, sanitizer and reactive modules are in
[`frontend/docs/ARCHITECTURE.md`](docs/ARCHITECTURE.md); read a module's section before editing it.

### How the reader works

- **The controls float** (D97): no bar. `nav.srr-toolbar` is an invisible layer and only its capsules
  (the lane capsule, `···`, Read, back, ‹, Next, ★, the split pane toggle) take a touch. Scrolling
  down shrinks them (`body.srr-list-compact` / `body.srr-reader-compact`, `gestures.ts`), per
  surface under split. The lane capsule names the lane on both surfaces: a tap opens the lane
  sheet, a swipe on it steps the lane through `onCycle` (`lane-swipe.ts`, outside the document
  gesture machine), and its ‹ › edges do the same on a fine pointer.
- **Boot** sends `GET /api/state`, the landing list and the landing article concurrently when an
  instance is remembered; `index.html` preloads `/api/state`. The first `route()` consumes those
  requests unchanged (they are memoized by canonical URL).
- **One article's mark** has three paths to the same `nav.markRead`: the list row's ← swipe
  (touch), the row's read toggle under the ★ (`list.ts`'s `toggleRowRead`, a hover control on a
  pointer device, `display: none` under `(pointer: coarse)`, D86) and the `u` key / mark menu on the
  article open in the reader.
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
  only where the incoming page's own coverage reaches them. A search is an ordered window over its
  matches (`OrderedWindow`, D88): it lands on its newest match, reads down its list (→ the next
  older match) and pages `before=` as the list scrolls. It lists only its matches: an `at=<id>` card
  that is not one is kept in a side map, never a row, and from it ← has nothing and → is the newest
  match (operator decision 2026-10-20). ★ Saved alone is the set window over its
  save-ordered set.
- **Time budget** (D35): every nav landing carries one 45 s deadline; each request's timer is
  `min(30 s, deadline − now)`. The poll awaits only the outbox flush and one state request.
- **An instance change** (a new database behind the same origin) clears or re-keys everything
  keyed by article id; media state is keyed `${instance}:${id}`.
- **Search** needs a word of 3+ letters (`SEARCH_MIN_RUNES`), runs on the server, lists its
  matches newest first like a lane (day dividers included, D87), pages like a lane (no cap, no
  truncation note; the list ends OLDEST, D88) and says only why it is empty or unrun (the bar's note).
- **Management** never writes the reader's state. A save, a delete, an applied import or a fetch
  cycle ends in `manage/overview.ts`'s `mutated()` — `refresh.requestRefresh()`, then a re-read of
  the overview snapshot — and the picker learns of a renamed or added feed from that refresh, with
  no reload. A 409 while the fetch loop holds the lock stays in the dialog; an expired session during
  a save raises the reload prompt (from `api.ts`, as any request does) beside the dialog's message.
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
  search and folding. Every dialog test (`dialog.test.ts`, the reader's cards, the popup in
  `app.test.ts`, `manage/`) opens real dialogs over `testkit/dialog.ts`'s `shimDialog` (jsdom has
  `<dialog>` but neither `showModal` nor `close`).
- **`model.test.ts`** scans the source: each atom has exactly one writer, spelled
  `model.<atom>.set(` / `.update(` through `import * as model`.
- **Browser** (`e2e/browser/`, `make test-browser`): `e2e/drr-serve.ts` gives each test file its own
  data dir, its own `drr serve` (started before the first CLI write) and a fault-injecting proxy
  (`fail`, `hold`, `down`): Puppeteer's interception never sees what the service worker forwards,
  so faults and offline live in the proxy (D38, RDR-16). `manage.e2e.test.ts` drives the management
  surfaces end to end: the editor renaming a feed and the picker following, the Manage face (entered
  from the settings menu) adding a feed from its URL, the feed card carrying its status and content
  lines, the delete confirm, Recipes, Maintenance, the session prompt landing above an open dialog,
  and the reader refusing to be framed.
- **Boot smoke** (`e2e/boot-smoke.mjs`): the built bundle boots, with no unreplaced define.

## Conventions

- Prettier: 3-space indent, no semicolons, 120 columns. ESLint's config is `eslint.config.mjs`.
- Ids are never tested for truthiness: id 0 is the first article and the first feed (D5, D42).
- Storage keys inherited from srr keep their `srr-` names (RDR-17); keys new in drr start `drr-`.
  CSS classes keep the `srr-` prefix.
- The reader's user-visible name is "drr".
- No production identifiers in code, tests or fixtures (D40): `example.com`-style hosts only.
