# drr end-to-end tests

The unit suites test each side alone: the backend's handlers with Go's `httptest`, the reader's
modules over a fake server pinned to those handlers (`src/js/testkit/fake-server.ts`, checked
against `backend/testdata/api-vectors.json`). The browser suite closes the gap: it builds the real
reader, runs the real `drr` binary, and drives the pair in headless Chrome.

## Layers

| Layer          | Where                                                           | Runner                               | Runs in                                                      |
| -------------- | --------------------------------------------------------------- | ------------------------------------ | ------------------------------------------------------------ |
| **browser**    | `browser/`                                                      | vitest + Puppeteer (headless Chrome) | `make test-browser` (the merge gate; CI's `browser` job)     |
| **boot smoke** | `boot-smoke.mjs`                                                | node, no browser                     | `make smoke-fe`, inside `make verify`                        |
| **design**     | `fixtures/design-store.gen.test.ts`, `design/shoot.e2e.test.ts` | vitest (+ Puppeteer for the shots)   | `make design-fixture`, `make design-shots` (never in a gate) |

## The browser layer

One data dir, one `drr serve` and one fault-injecting proxy **per test file** (D38):

```ts
const d = await startDrr() // beforeAll: a data dir, then serve, then the proxy
await d.drr("feed", "add", "-t", "News", "-u", feeds.url + "/news")
await d.drr("fetch") // CLI writes run as separate processes on the same drr.db
await page.goto(d.baseUrl) // the page only ever talks to the proxy
await d.stop() // afterAll
```

- `serve` starts first (it creates and migrates `drr.db`); the file's CLI writes follow. SQLite
  serializes them, and no suite deletes a data dir under a live serve.
- **Faults live in the proxy**, below the service worker, because Puppeteer's interception never
  sees the requests the worker forwards and `setOfflineMode` leaves the worker online (RDR-16):
  `d.proxy.fail(re, { status, body, redirectTo })` answers for serve, `d.proxy.hold(re)` parks a
  request until `release()`, `d.proxy.down(true)` takes the origin offline, and `d.proxy.log`
  records every request with its timing and whether it reached serve. `d.proxy.reset()` clears
  them (call it in `afterEach` when a file arms faults).
- `d.restart({ dir })` swaps the data dir under an open page (a new instance, as a restore is);
  `d.output()` is serve's output when it misbehaves.
- The harness strips the host's `DRR_*` variables and pins `DRR_CONFIG_INLINE={}`, so the host's
  `drr.yaml` cannot leak into a test; a case that needs a setting passes it as a CLI flag.
- `make test-browser` builds `dist/drr` first, with the production bundle embedded;
  `browser/setup.ts` refuses a binary the suite cannot test (the stub shell of an untagged build,
  or a development bundle, which never registers the service worker).

`$DRR_BIN` names the binary (the Makefile passes `../dist/drr`), and `$DRR_BROWSER_WORKERS` how many
files run at once (4 when unset, the size CI runs at; read by `vitest.browser.config.mts`). The layer
needs the Chromium that `puppeteer` installs under `~/.cache/puppeteer/`.

## Shared pieces

- `drr-serve.ts` — `startDrr()`, the per-file serve and its proxy (`FaultProxy`).
- `harness.ts` — `drr(dir, …args)` (run the binary hermetically), `makeDataDir()`, `drrBin()`,
  `feedServer(routes)` (canned feeds over HTTP at `url`, with `set` and `remove` to change a route
  between fetches; a `FeedRoute` serves a non-XML body, an image for `#selfhost` say),
  `await setSummary(dir, id, html)` (give a fetched article a summary card, `"s"` in its member,
  with its isize and its feed's cb kept in step: D156; before any page has asked for it;
  it loads `node:sqlite` on its first call) and `await setDigestWindow(dir, id, ids)` (make a
  fetched article a digest edition of the window `ids`, `"dw"` in its member, the same way:
  D167).
- `fixtures.ts` — RSS builders: `rssFeed`, `nItems(count, prefix, startIdx?)` (pass a distinct
  `startIdx` per feed so published times are disjoint), `HOSTILE_HTML` (the attack corpus's
  markup), `wavBytes` (a playable audio file).
- `static-serve.ts` — serves a built `design.html` for the screenshot run, proxying `/api/` and
  `/assets/` to the fixture's serve.
- `browser/helpers.ts` — the DOM helpers every suite shares (`open`, `withPage`, `waitList`,
  `waitReader`, `waitTitle`, `clickRow`, `$rowTitles`, `$rowTop`).
- `browser/kit.ts` — the read-API kit. A case asserts a mark **on the server**: `api(d)` reads
  serve's own state, lists and articles, and `waitFlag(d, id, read)` polls until the flag lands;
  the DOM alone proves nothing about the store. `mark(d)`, `since`, `waitLogged` and `quiet` read
  the proxy's log from a point on. `openPage(browser, url)` returns the page and a `close()` that
  first fires `online` and **drains** the outbox (`drain`: wait until `drr-outbox` is gone; it
  fires `online` itself only with `{ kick: true }`), so a mark one case made is on the server
  before the next case starts. For the floating controls and the lane sheet (D97):
  `openLaneSheet` (tap the lane capsule's name), `waitSheet(p, detent?)` (the sheet up, at that
  detent, its rise played out: wait for it before a coordinate click, a geometry read or an axe
  pass), `waitSheetClosed`, and `$controlsTop(p, scope?)`, the top edge of the capsules on screen
  (the layer itself is invisible, and its phone segments have no box).
- `browser/split-kit.ts` — the split view's store and helpers, shared by its two files
  (`split.e2e.test.ts`, `split-sync.e2e.test.ts`).

## Gotchas

- Headless Chrome reports `pointer: none` without touch emulation, and Puppeteer cannot emulate
  `pointer`: a page is never `(pointer: fine)` here. A `hasTouch` viewport (set before the load)
  is `(pointer: coarse)`. So the touch-only rules (the lane capsule's swipe, its hidden ‹ ›
  buttons, the phone reader's visually hidden ‹) need a `hasTouch` page, and the fine-pointer
  branches (the sheet's search focus on open) are the unit suite's to pin.
- An article response is a gzip member sent with `Content-Encoding: gzip`: the browser inflates
  it, and nothing in a test should decode it again.
- Every request must reach serve with a loopback `Host`; the proxy forwards the page's own
  (`127.0.0.1:<port>`), which serve accepts.
- The proxy and the feed server close their connections on teardown; a suite that opens its own
  server must too, or `close()` waits on Chrome's keep-alive sockets.
