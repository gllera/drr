# CLAUDE.md

## Project

**drr frontend** — the reader and its Settings page (every setting but the lane sheet's three list filters in one full-page view: Feeds, Categories,
Recipes, Store & data, Configuration, Reading, Shortcuts); there is no admin page (D81). Zero runtime dependencies: TypeScript, Parcel, plain CSS. One
Parcel build into `dist/drrf/`, embedded in the `drr` binary, which serves it with the API from one origin.
The reader talks only to drr's read API (spec §4, §5 of [`docs/DRR-DESIGN.md`](../docs/DRR-DESIGN.md))
and, from its dialogs, the admin API; there is no static store to read.

This file keeps the commands, the file map, the rules and the conventions. Each module's header
comment is its deep-dive, and [`frontend/docs/ARCHITECTURE.md`](docs/ARCHITECTURE.md) has the
layout, gesture, sanitizer, reactive, dialog and management sections: read a module's header and
section before editing it.

## Commands

From the repository root (`make`), or `npm run <script>` inside `frontend/`:

- `make test-fe` — vitest (jsdom). `make typecheck-fe` — `tsc -p tsconfig.check.json`, the only
  gate that reads types (Parcel strips them, vitest transpiles, ESLint is not type-aware); it
  covers `src/js` and `src/sw.ts`, not the tests. `make lint-fe`, `make format-fe`,
  `make format-check-fe`.
- `make build-fe` — `dist/drrf/` (one Parcel build: the reader, its Settings page in the same
  bundle). `make smoke-fe` — `e2e/boot-smoke.mjs`, a Chrome-free check of the built bundle (it
  boots, with no unreplaced define). Both run in `make verify-fe`.
- `make test-browser` — the browser suite (`e2e/browser/`): headless Chrome against a real
  `drr serve` per test file, four files at a time unless `DRR_BROWSER_WORKERS` says otherwise. Part
  of the merge gate (`make gate`), outside `make verify`.
- `make dev-fe [DRR_DATA=<data dir>]` — Parcel's dev server on `127.0.0.1:1234`, serving `index.html` and
  `design.html` and proxying `/api/` and `/assets/` to a `drr serve` (started on `DRR_DATA` when
  given, else expected at `DRR_SERVE_ADDR`, default `127.0.0.1:8089`) through `.proxyrc.js`. It
  listens on `DEV_HOST`, loopback by default (D192): the proxy forwards with a loopback
  `Host`, so a dev server other machines reach gives them the admin API with no login.
- `make design-fixture` / `make design` / `make design-shots` — the design harness: build the
  curated fixture data dir, serve `/design.html` over it, screenshot every state. `design.html`
  is a dev-only page (never embedded); its states come from the generated, git-ignored
  `frontend/e2e/fixtures/design-store/design.json`. Its skeleton is `index.html`'s marked region,
  spliced in at build time by `parcel/transformer-skeleton.js` (D128), so edit `index.html`
  only; the harness's own CSS is `src/design.css`, never the shipped stylesheet.

## File map

Entry: `src/index.html` → `src/styles.css` + `src/js/app.ts`. The service worker is `src/sw.ts`;
the build's version label is substituted by `parcel/transformer-define.js`. `src/js/format.gen.ts`
is **generated** (`make generate` from `backend/api_dto.go` and the backend's constants: the API's
wire interfaces and bounds, `#sanitize`'s URL schemes, `drr_feed_health`'s thresholds), and so is
`src/js/config-schema.gen.ts` (from `backend/config_schema.go`: the configuration document's schema
and the built-in steps' docs, with the parameter of a step that names an entry, typed by
`manage/config-schema.ts`, D214). Never edit either.

### The client core (no DOM)

| Module | Role |
|---|---|
| `timing.ts` | Every time bound the mutex depends on; `timing.test.ts` pins their inequalities (D35) |
| `api-url.ts` | The one canonical spelling of a request URL, shared with the service worker |
| `api.ts` | The transport: `apiGet`/`apiPost`, `apiRequest` (the Settings page's any-method form) and `apiStream` (an SSE body), one timer per request and the error classes; a redirected or non-JSON answer is an expired session |
| `sse.ts` | The SSE frame parser leaf (`readSSE`), read by `manage/feed-health.ts` and `manage/fetch.ts` |
| `core-types.ts` | The request and window types, so the window builds without the modules wired into it |
| `state.ts` | The resident `/api/state`, its adoption rules (a new `instance` or another `gen` replaces it), boot, and the request wrappers |
| `outbox.ts` | `drr-outbox`: marks and saves made locally, flushed on idle, on `pagehide` and on reconnect |
| `readstate.ts` | The read-flag overlay and the badges: the server's counts plus the queued marks |
| `saved.ts` | ★ Saved: the server's set plus the outbox's queued saves (D84) |
| `data.ts` | The facade every surface imports: projections of the resident state |
| `nav.ts`, `nav/` | Lanes and landings: `nav/window.ts` the lane window, `lane.ts` and `make-lane.ts` hash tokens to a lane, `lane-search.ts` the search lane, `lane-saved.ts` ★ Saved's ghost; `nav.minTier`, `setMinTier` and `cycleMinTier` hold the per-device relevance threshold (`drr-min-tier`, D189) |
| `tier.ts` | The relevance tiers (D189): `TIER_NAMES`, `tierLabel`, `thresholdLabel`, `tierDots` (the card's, the byline's and the lane sheet's threshold button's dots) |
| `route.ts` | The URL hash grammar (`laneOf`, the lane tokens, `#pos`, and the reserved `#settings[/<section>[/<sub>]]` addresses, `settingsOf` / `settingsHash`) |
| `refresh.ts` | The state poll and what a new `gen` starts |
| `prefetch.ts` | Neighbour article and media prefetch |
| `search.ts` | The search leaf; its fold matches the backend's byte for byte (`fold.vectors.test.ts`) |

### The surfaces

`app.ts` (boot, the command mutex `guard`, the session prompt), `effects.ts` (every paint that
projects `model.ts` atoms), `list.ts` and `empty-state.ts`, `reader.ts` and `article-view.ts` (an article with a summary, `s` in its member, opens on
its summary pane, `summarizedContent`; the byline's Summary toggle and `r` flip it, D156),
`digest-read.ts` (a digest edition's "Mark the N articles of this digest read" after its body, `dw` in
its member: its done state and Undo, over the outbox's id-set op, D167),
`menus.ts` and `dropdown.ts` (the settings and mark menus, whose Settings… item opens the Settings page; dropdown.ts also
builds Settings › Reading's `segmented` choices, its text fieldsets and image proxy editor, and the Shortcuts listing), `dialog.ts` (the
one modal mechanism, D127), `picker.ts` (the lane sheet: All, the three list filters — the Show read eye, the relevance
threshold and the tags|tree list switch, D207 — ★, search and the lane rows, D82–D84, D97, D152, D189)
with `row-parts.ts` (the row parts it shares with Settings › Feeds' list: `link`, `rowTitle`, `stampMatch` /
`rowMatches`, `srcChip`, `markGrade` and `staleNote`),
`lane-swipe.ts`, `search-ui.ts`, `pager.ts`, `pin-ui.ts` and `pin.ts` (★ Saved articles' assets
kept offline), `player.ts` and `player/`, `lightbox.ts`, the layout modules `layout.ts`, `pane.ts`,
`split.ts`, `scroller.ts`, `gestures.ts`, and `frame.ts` (the framing refusal, first thing in
`init()`).

The Settings page is `settings/` (D206; the one door to every setting but the lane sheet's list filters): `types.ts` (the contract
between the page and its sections: the host, `SectionCtx`'s `go` / `open` / `closer` / `settle`, `SectionView`'s
`show` / `dispose` / `leaveCheck`), `sections.ts` (the section list, in display order), `page.ts` (the full-page
`dialog.srr-mdlg.srr-settings` on `dialog.ts`: the header, the section list, the moves and the leave check, the
address and history handling), one module per section (`reading.ts`, `shortcuts.ts`, `feeds.ts`, `categories.ts`,
`recipes.ts`, `store.ts`, `config.ts`), and `feed-list.ts` (the Feeds list's rows, over `row-parts.ts`). A section's address is
`#settings/<section>[/<sub>]` (`route.ts`). Its CSS is `src/settings.css`. The sections mount the content builders of
`manage/`.

The management content is `manage/` (D81), mounted by the Settings sections and by the dialogs that stay over the
page (confirmations, previews, the OPML import review): `feed-editor.ts` (the feed editor, with
`feed-health.ts`'s readouts), `group-card.ts` (the store and tag rollups), `recipes.ts`,
`categories.ts` (the topic tree's editor and the sorter's status line, D136; the relevance profile box `#srr-cat-profile`, the branch's Tier select `#srr-cat-tier` and the tier breakdown on the status line, D189), `maintenance.ts` (Store & data's panels), `config.ts` (the whole configuration as one YAML document, its change list (in the words the plan sends, the terminal's) and apply over `/api/config`, D204; a 400's errors and a 409's new list ride `ApiError.body`; it opens in `config-editor.ts`'s folding editor (one textarea showing the document minus its folded lines, a margin of line numbers and fold arrows, an overlay of the `⋯` hints, its own undo history; D209) over `config-fold.ts` (the DOM-free model: indentation regions, the folds, the projection and its offset mapping, edits through folds; no YAML parse) and `config-history.ts` (the undo steps and their grouping); the editor's assists (D214), its navigation (D215) and its editing keys (D216), whose doors and keys (F2, Escape, Ctrl+Space, Ctrl+Shift+Space, then the editing keys) `config.ts` names in the box's description after the fold keys (the editor's `describe`), read the document through `config-syntax.ts` (the DOM-free line reader: each line's tokens by kind and its path, a transform's spec read again as YAML; tolerant, never a parse) and `config-schema.ts` (the types of the schema tree that says what each member is, its hints included, and its walk `nodeAt` and `kindLabel`), neither naming a member of the document, so a new field needs no frontend change; `config-paint.ts` draws the box's text in color by token kind, a layer under the box, whose own text is transparent over it (each row one text node, colored through the CSS Custom Highlight API, so its glyphs stay on the box's), that also carries the marks on lines, and turns colors off when it finds itself off the text; `config-suggest.ts` says, DOM-free, what a place offers (a record's members not yet there, a node's values, the names a reference may point at read from the document by the schema's `source` hints, the steps written quoted) and filters it (by name, then by a value's detail: a feed by its title), and `config-suggest-view.ts` shows it in a listbox at the caret on typing or Ctrl+Space, its keys claimed only while it shows (where the schema lets a new name go, a node that is the `source` of its own `ref` kind, a list typing opened has no active offer, so Enter and Tab stay the editor's until ↑ or ↓ picks one), an accepted offer one `replace`; `config-docs-view.ts` shows a field's or a step's card (its name, its kind marked required where the schema says so, its doc and its Values, Default, Limits, Params and Example lines, read from the schema; lines dropped from the end where it would not fit) on hover, on Ctrl+Shift+Space and beside the popup's highlighted offer, inside the box and never over the caret's line; `config-doors.ts` says, DOM-free, what a position opens: a field's name or a list entry's dash is a door to a section, a text value, or a number, a yes/no or a fixed choice to select; `config-nav.ts` moves through the document like a directory: a plain click on a door, or F2 on its line, shows that section alone (the editor's scope) or opens that value in the box's place, a path above the box names the place and its steps go back, Escape climbs a level, Alt+click places the caret instead, and in a list or a map section the path row's ＋ New entry adds an entry from `config-template.ts` (D216: DOM-free; a list's `- ` or a map's free placeholder key, with the members the schema marks `required`, empty) and enters it, an undo of it showing the section again; `config-keys.ts` gives the box, and an opened spec's (`mount`, one Tab mode for both), a code editor's editing keys (D216): Enter keeps the indentation and continues a list, Tab and Shift+Tab indent and outdent the lines (Ctrl+M, Ctrl+Shift+M on a Mac, switches Tab to moving the focus, kept per device as `drr-config-tab`, with a note left of the check's status line), Ctrl+/ (Cmd+/ on a Mac) comments, Alt+Up and Alt+Down (Option on a Mac) move an entry past its sibling, and `keysSentence` names this platform's keys in the box's description, which also carries the Tab note while Tab moves the focus; `keyEdit` says, DOM-free and by indentation alone, what each writes, and each write is one undoable `edit` that keeps the folds and the section on show; `config-value-view.ts` is an opened value, raw in a textarea (a transform's spec in a nested folding editor with its own colors, cards, doors and editing keys, no suggestions), written back as one undoable step when it is left (an unchanged value writes nothing; when the written value would not read back as typed, it writes nothing, says so and stays open; a value holding a carriage return, which the field would turn into a line break, opens read-only and is never written) through `config-scalar.ts` (the DOM-free YAML scalar codec: it reads a value in any of the five styles and writes one that yaml.v3 reads back as the same string, pinned by `backend/testdata/config-scalar-vectors.json` and `config-scalar-written.json`); `config-check.ts` checks the text while it is edited: 800 ms after a change it posts it to the review route as Review does, one check at a time and held while a Review or an Apply runs, marks the errors' lines on the paint (they follow their lines through later edits) and says what it found on a status line left of Review, announcing only a change in the error count), over the kit `kit.ts` and `overview.ts` (the lazy `GET /api/overview`
snapshot), `api.ts` (`mapi`, `errText`), `fetch.ts` (the one "Fetch all" runner), `health.ts`,
`preview.ts` and `types.ts`; their CSS is `src/manage.css`, scoped under `dialog.srr-mdlg` (the Settings page is one), bar the Categories rules at its end.

Leaves: `model.ts` and `signals.ts` (the reactive store), `keys.ts` (every storage key),
`storage.ts`, `cache.ts`, `sanitize.ts` (sanitizing and routing article HTML), `fmt.ts`,
`urlish.ts`, `asset-key.ts`, `base.ts`, `els.ts`, `motion.ts`.

## Rules

- **Read state** is the server's flags, plus the overlay, plus the outbox. The outbox's lane queue
  holds mark all read's lane ops and a digest's id-set ops (`{ids}`, sent alone as `POST /api/read`,
  D167), both undone from their answer's `changed`; an op one of whose attempts lost its answer (a
  kept failure the server may have applied) is `lost`, and its Undo says some articles may stay
  read (D230). Cards are immutable: a
  card's effective flag is the overlay's when the card is older than the overlay entry. An
  acknowledgement lowers an entry to the response's `rgen` unless its id was marked again since;
  a dropped entry restores the previous value. Marks made offline wait in the outbox; a 401 or an
  expired session keeps them and asks for a reload (RDR-11). Which failures keep an entry is
  `api.ts`'s `keepsQueued`.
- **Category mode** (D136) is a per-device setting (`drr-category-mode`, written only by
  `nav.ts`; set by the lane sheet's tags|tree list switch, D152): the lane sheet and the lane rotation list the tree instead of tags and feeds, plus a "No
  category" row (`c:none`); a category lane is `c:<id>`. `cgen` is the state's
  membership generation: a poll that sees it move reopens an open category lane, anchored where
  the user is looking. Counts come from the state's `categories` and `uncategorized`, and a mark
  response's `cat` moves them.
- **Relevance threshold** (D189) is a per-device setting (`drr-min-tier`, `MIN_TIER_KEY`,
  written only by `nav.ts`): none, or 1 maybe, 2 read, 3 must. The lane sheet's `.srr-picker-tier`
  button right of the Show read eye steps it, and so does the `t` key, while `1`–`4` set it, most
  relevant first (`1` must … `4` none; all listed in Settings › Shortcuts); the button is hidden and
  the keys inert while `rprof` is false. It adds `tier=` to the lane's list requests,
  counts come from the `ut` buckets at or above it (± the queued marks at or above it: each outbox
  read entry keeps its card's tier), mark lane read sends it as `tier` so only the shown
  articles are marked, and an unscored article is hidden under any threshold. The saved lane ignores
  it. `tgen` is the state's tier generation: a poll that sees it move reopens a lane open under a
  threshold, as `cgen` reopens a category lane, since a sort's tier write changes it below its top.
  Cards show `tierDots` between source and age; the article's byline shows its filled dots alone
  right after the date, so a skip shows none there (D225).
- **Boot** sends `GET /api/state`, the landing list and the landing article concurrently when an
  instance is remembered (`index.html` preloads `/api/state`); the first `route()` consumes those
  requests unchanged, memoized by canonical URL.
- **Landings all mark**: an article is marked read the moment its body is shown (D79, spec §5.2).
  A lane entry (a pick, a W/S cycle, the lane swipe) shows no body: it lands on the not-started
  placeholder (cursor −1, Next armed with the backlog) and marks nothing, and the split view's
  resting pane is that placeholder and never lands on its own.
- **The lane window answers synchronously** (←/→, the pills, the prefetch targets, the pager
  preview); a page is requested only within 5 cards of an edge. A search is an ordered window over
  its matches (D88); ★ Saved alone is the set window.
- **Time budget** (D35): every nav landing carries one 45 s deadline; each request's timer is
  `min(30 s, deadline − now)`. The poll awaits only the outbox flush and one state request.
- **An instance change** (a new database behind the same origin) clears or re-keys everything
  keyed by article id; media state is keyed `${instance}:${id}`.
- **Each atom has one writer** (`model.test.ts`'s scan), and **management never writes the
  reader's state**: nothing under `manage/` writes a `model.*` atom, and a save, a delete, an
  applied import or a fetch cycle ends in `manage/overview.ts`'s `mutated()` —
  `refresh.requestRefresh()`, then a re-read of the snapshot.
- **Every dialog opens through `dialog.ts`** (D127): a native `<dialog>` shown modal, so the
  last one opened is on top and its keys never reach the picker or `app.ts`'s keymap. The Settings
  page is one (full-page, `srr-settings`); nothing under `settings/` writes a `model.*` atom either,
  so it takes no reader hooks from `app.ts`.
- **The three list filters live on the lane sheet; every other setting in Settings** (D206,
  D207): Show read, the relevance threshold and the tags|tree list switch act on the list
  being read, so they are the lane sheet's strip's alone (picker.ts, reconciled by `app.ts`'s
  `keepingSheet`), and Settings never draws them. Every other setting is Settings': the `···` menu's
  Settings… opens it, `?` opens it at Shortcuts, and none lives on the player or a card. A section never
  moves itself but through its `ctx`; an editor drawn in place leaves through `ctx.closer()`; an action
  sub-view acts only on its section's own in-page ask, never on an address alone (D221), and
  calls `ctx.settle()` once it has acted. The page keeps the reader's `srr-hash` out of its
  addresses.
- **The headline is text**: the reader's masthead row `div.srr-title-row` (kicker, `<h1>` and
  byline) holds no link or button. The article's permalink is the ↗ `a.srr-open-original` beside
  Keep unread and ★ on the kicker line (D97 addendum 2, D132), and the Summary toggle is laid over
  the byline's end from outside the row (D225), so a tap that misses an action lands on
  text, never on a link that leaves the app.
- **Content URLs** (spec §2.6 item 4): a URL in an article that resolves to this origin is kept only
  when it is exactly `/assets/<key>`, or, on an `<a>`/`<area>` href only, exactly the article route
  `/#<id>` (no path, query or `!tokens`; a digest's story link, kept with `target="_self"` and
  opened in place by `handleRouteClick`, D159); `ping` and `background` are dropped.
  Third-party media loads directly.
- **The service worker** (`sw.ts` over the pure `sw-policy.ts`; `sw-grammar.ts` holds the patterns)
  never caches a redirected or non-JSON `/api/*` response, never an article body served without
  `immutable` (its summary is queued, D158), never an `/api/export` navigation, and
  prunes only after a successful state.

## Tests

- **Unit** (vitest, jsdom): one `<module>.test.ts` beside each module. nav, list, data, outbox and
  readstate run the real transport over **the fake server** (`src/js/testkit/fake-server.ts`):
  spec §4.2 over a plain slice, with fault injection. `fake-server.vectors.test.ts` replays
  `backend/testdata/api-vectors.json`, which the backend writes from its real handlers, so the fake
  cannot drift from the server; `search.vectors.test.ts` and `fold.vectors.test.ts` do the same for
  search and folding. Every dialog test (the Settings page's included) opens real dialogs over `testkit/dialog.ts`'s `shimDialog`
  (jsdom has `<dialog>` but neither `showModal` nor `close`).
- **`model.test.ts`** scans the source: each atom has exactly one writer, spelled
  `model.<atom>.set(` / `.update(` through `import * as model`.
- **Browser** (`e2e/browser/`, `make test-browser`): `e2e/drr-serve.ts` gives each test file its own
  data dir, its own `drr serve` (started before the first CLI write) and a fault-injecting proxy
  (`fail`, `hold`, `down`): Puppeteer's interception never sees what the service worker forwards,
  so faults and offline live in the proxy (D38, RDR-16). Each file's header says what it drives.
- **A test that pins a decision cites it** (`git grep -nw D97 -- src e2e` inside `frontend/`).

## Conventions

- Prettier: 3-space indent, no semicolons, 120 columns. ESLint's config is `eslint.config.mjs`.
- Ids are never tested for truthiness: id 0 is the first article and the first feed (D5, D42).
- Tiers are never tested for truthiness either: tier 0 is `skip`, and `null` is unscored (D189).
- Storage keys inherited from srr keep their `srr-` names (RDR-17); keys new in drr start `drr-`.
  CSS classes keep the `srr-` prefix, and so does every id the reader creates, the Settings forms'
  included: the sanitizer refuses that prefix to article ids, so no article's id can take over a
  label's or an aria reference's target.
- The reader's user-visible name is "drr".
- No production identifiers in code, tests or fixtures (D40): `example.com`-style hosts only.
