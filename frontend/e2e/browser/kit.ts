// The drr browser suite's shared kit (plan 5k, Decision 5k-a): what every
// scenario file needs beside drr-serve.ts and helpers.ts.
//
//   - the read API seen from the TEST process: the state, a lane page, the read
//     flags and ★ Saved as the server holds them. A scenario asserts a mark on
//     the server, never in localStorage: drr's read state lives in drr.db (spec
//     §5.2), and the outbox only queues it.
//   - reset(): every live article unread and nothing saved. One file shares one
//     data dir (D38), and reading an article marks it read ON THE SERVER, so a
//     case that opens one changes what the next case starts from. srr's fresh
//     incognito context per case was enough there; here a case resets.
//   - the proxy log, queried by route since a mark: every request the page or
//     its service worker made reaches the proxy (RDR-16).
//   - openPage(): a fresh incognito context whose close() first drains the
//     page's outbox, so a mark the case made cannot reach the server after the
//     next case's reset (a pagehide keepalive flush otherwise could).
//
// The test process's own API calls go through the proxy too (DrrServe exposes
// no other address), so they appear in `d.proxy.log`: a case that counts
// requests counts from a mark taken after its own calls, or filters by route.
import type { Browser, Page } from "puppeteer"

import type { DrrServe, ProxyLogEntry } from "../drr-serve"

// ── The read API, from the test process ─────────────────────────────────────

export interface StateFeedLike {
   title: string
   tag: string
   nt: boolean
   total: number
   unread: number
}
export interface WatchLike {
   total: number
   unread: number
   since: number
}
export interface StateLike {
   v: number
   instance: string
   gen: number
   rgen: number
   fetched_at: number
   last_id: number
   feeds: Record<string, StateFeedLike>
   saved: number[]
   watch: Record<string, WatchLike>
}
export interface CardLike {
   id: number
   f: number
   w: number
   t: string
   read: boolean
}
export interface PageLike {
   gen: number
   rgen: number
   cards: CardLike[]
   at?: CardLike | null
   more_older?: boolean
   more_newer?: boolean
   newer_unread?: number
   truncated?: boolean
}
export interface MarkLike {
   rgen: number
   changed: number[]
   unread: Record<string, number>
   watch: Record<string, number>
}

export interface Api {
   state(): Promise<StateLike>
   // GET /api/list with `params` in the given order and the current `i` last.
   list(params: ReadonlyArray<readonly [string, string | number]>): Promise<PageLike>
   // GET /api/article/{id}?i=…: the status and the parsed body (null when not JSON).
   article(id: number): Promise<{ status: number; body: unknown }>
   read(ids: readonly number[], read: boolean): Promise<MarkLike>
   save(id: number, saved: boolean): Promise<void>
   // Every live article's card, ascending by id (lane all, read or not).
   cards(): Promise<CardLike[]>
   // Every live article's read flag, by id.
   flags(): Promise<Map<number, boolean>>
   // The id of the live article titled `title`; throws when there is none.
   idOf(title: string): Promise<number>
   // Every live article unread, and ★ Saved empty.
   reset(): Promise<void>
}

const MAX_IDS = 10_000 // the outbox's MAX_IDS_PER_POST: far under decodeJSON's 8 MiB

export function api(d: DrrServe): Api {
   const url = (path: string) => new URL(path, d.baseUrl).href
   const qs = (pairs: ReadonlyArray<readonly [string, string | number]>) =>
      pairs.map(([k, v]) => `${encodeURIComponent(k)}=${encodeURIComponent(String(v))}`).join("&")
   async function getJson<T>(path: string): Promise<T> {
      const r = await fetch(url(path))
      const text = await r.text()
      if (r.status !== 200) throw new Error(`GET ${path}: ${r.status} ${text}`)
      return JSON.parse(text) as T
   }
   async function post<T>(path: string, body: unknown): Promise<T> {
      const r = await fetch(url(path), {
         method: "POST",
         headers: { "Content-Type": "application/json" },
         body: JSON.stringify(body),
      })
      const text = await r.text()
      if (r.status !== 200) throw new Error(`POST ${path}: ${r.status} ${text}`)
      return JSON.parse(text) as T
   }
   const instance = async () => (await getJson<StateLike>("api/state")).instance

   const self: Api = {
      state: () => getJson<StateLike>("api/state"),
      async list(params) {
         return getJson<PageLike>(`api/list?${qs([...params, ["i", await instance()]])}`)
      },
      async article(id) {
         const r = await fetch(url(`api/article/${id}?${qs([["i", await instance()]])}`))
         const text = await r.text()
         let body: unknown = null
         try {
            body = JSON.parse(text)
         } catch {
            /* not JSON */
         }
         return { status: r.status, body }
      },
      async read(ids, read) {
         const path = `api/read?${qs([["i", await instance()]])}`
         let last = await post<MarkLike>(path, { ids: ids.slice(0, MAX_IDS), read })
         for (let k = MAX_IDS; k < ids.length; k += MAX_IDS)
            last = await post<MarkLike>(path, { ids: ids.slice(k, k + MAX_IDS), read })
         return last
      },
      async save(id, saved) {
         await post(`api/saved?${qs([["i", await instance()]])}`, { id, saved })
      },
      async cards() {
         const out: CardLike[] = []
         let p = await self.list([
            ["lane", "all"],
            ["unread", 0],
            ["at", "oldest"],
         ])
         for (;;) {
            const asc = [...p.cards].sort((a, b) => a.id - b.id)
            for (const c of asc) if (out.length === 0 || c.id > out[out.length - 1].id) out.push(c)
            if (!p.more_newer || asc.length === 0) return out
            p = await self.list([
               ["lane", "all"],
               ["unread", 0],
               ["after", asc[asc.length - 1].id],
            ])
         }
      },
      async flags() {
         return new Map((await self.cards()).map((c) => [c.id, c.read]))
      },
      async idOf(title) {
         const c = (await self.cards()).find((x) => x.t === title)
         if (c === undefined) throw new Error(`no live article is titled ${JSON.stringify(title)}`)
         return c.id
      },
      async reset() {
         const read = (await self.cards()).filter((c) => c.read).map((c) => c.id)
         if (read.length > 0) await self.read(read, false)
         for (const id of (await self.state()).saved) await self.save(id, false)
      },
   }
   return self
}

// Poll the server until `id`'s read flag is `read` (a mark travels through the
// outbox's 1 s idle flush first). Throws with the flag it last saw.
export async function waitFlag(d: DrrServe, id: number, read: boolean, timeout = 15_000): Promise<void> {
   const end = Date.now() + timeout
   let seen: boolean | undefined
   for (;;) {
      seen = (await api(d).flags()).get(id)
      if (seen === read) return
      if (Date.now() > end) throw new Error(`article ${id}: read=${seen} on the server, want ${read}`)
      await sleep(150)
   }
}

// Poll the server's state until `ok` holds on it (a mark travels through the
// outbox's idle flush first, a sort through serve's sorter). `S` is the state
// with the fields the suite reads beyond StateLike's. Throws with `dump` of
// the last state, its feeds unless the suite names a part.
export async function waitState<S extends StateLike = StateLike>(
   d: DrrServe,
   what: string,
   ok: (s: S) => boolean,
   dump: (s: S) => unknown = (s) => s.feeds,
   timeout = 20_000,
): Promise<void> {
   const end = Date.now() + timeout
   for (;;) {
      const s = (await api(d).state()) as S
      if (ok(s)) return
      if (Date.now() > end) throw new Error(`state never ${what}: ${JSON.stringify(dump(s) ?? null)}`)
      await sleep(100)
   }
}

// ── The proxy log ───────────────────────────────────────────────────────────

// The log position now: what a case counts from.
export const mark = (d: DrrServe): number => d.proxy.log.length

// The entries after `at` whose "METHOD /path?query" matches `route` (all of
// them when no route is given), in arrival order.
export function since(d: DrrServe, at: number, route?: RegExp): ProxyLogEntry[] {
   return d.proxy.log.slice(at).filter((e) => {
      if (route === undefined) return true
      route.lastIndex = 0
      return route.test(`${e.method} ${e.url}`)
   })
}

// Until at least `n` entries after `at` match `route`; returns them.
export async function waitLogged(
   d: DrrServe,
   at: number,
   route: RegExp,
   n = 1,
   timeout = 20_000,
): Promise<ProxyLogEntry[]> {
   const end = Date.now() + timeout
   for (;;) {
      const hits = since(d, at, route)
      if (hits.length >= n) return hits
      if (Date.now() > end) throw new Error(`timed out waiting for ${n} × ${route} (saw ${hits.length})`)
      await sleep(25)
   }
}

// Until every request the proxy has received has finished (none is held or in
// flight): the proxy's own "network idle", below the service worker.
export async function quiet(d: DrrServe, timeout = 20_000): Promise<void> {
   const end = Date.now() + timeout
   while (d.proxy.log.some((e) => Number.isNaN(e.end))) {
      if (Date.now() > end) throw new Error("timed out waiting for the proxy to go quiet")
      await sleep(25)
   }
}

// ── Pages ───────────────────────────────────────────────────────────────────

export interface OpenOptions {
   viewport?: { width: number; height: number; hasTouch?: boolean }
   // localStorage entries written before the app's first script runs, on the
   // FIRST document only: a reload keeps whatever the app wrote since.
   storage?: Record<string, string>
   // What "booted" means for this case (helpers.waitList, waitReader, …).
   wait?: (p: Page) => Promise<unknown>
   // The navigation's own wait. "domcontentloaded" when the case holds
   // GET /api/state: the shell's <link rel=preload> of it delays "load".
   until?: "load" | "domcontentloaded"
}

// A fresh incognito context (its own localStorage, caches and service worker)
// on `url`. close() delivers the page's outbox first, best effort, then
// closes. It fires `online` (a queue a failed round kept has no timer of its
// own, and would otherwise go out with the context's pagehide, after the next
// case's reset) and does not wait for the poll that starts: the page is going.
export async function openPage(
   browser: Browser,
   url: string,
   o: OpenOptions = {},
): Promise<[Page, () => Promise<void>]> {
   const ctx = await browser.createBrowserContext()
   const page = await ctx.newPage()
   if (o.viewport) await page.setViewport(o.viewport)
   if (o.storage)
      await page.evaluateOnNewDocument((entries: Record<string, string>) => {
         if (sessionStorage.getItem("__kitSeeded") !== null) return
         sessionStorage.setItem("__kitSeeded", "1")
         for (const [k, v] of Object.entries(entries)) localStorage.setItem(k, v)
      }, o.storage)
   await page.goto(url, { waitUntil: o.until ?? "load" })
   if (o.wait) await o.wait(page)
   return [
      page,
      async () => {
         await page.evaluate(() => window.dispatchEvent(new Event("online"))).catch(() => undefined)
         await drain(page).catch(() => undefined)
         await ctx.close()
      },
   ]
}

export interface DrainOptions {
   timeout?: number // default 15 s
   kick?: boolean // fire `online` first, for a queue a failed round kept (below)
}

// Wait until the page's outbox has delivered everything it queued: drr-outbox
// is gone (persist() removes the key) only once every mark has been answered.
// It fires nothing. A queued mark goes out on the outbox's own idle flush
// (IDLE_FLUSH_MS after it was recorded), and no refresh poll starts: a poll
// holds the app's navigation mutex until it has taken its GET /api/state
// answer (guardBg, design §3.3), raises no loading veil while it does, and
// app.ts's guard() drops a key or a click that meets it. A drain that fired
// `online` made the next input race that poll (the 5k triage: landings' D33
// case failed 3 runs in 4 under load).
//
// { kick: true } is for a queue the last round KEPT (a 409, a network error,
// the proxy down): nothing resends it until a trigger, so it fires `online`,
// as the browser does on regained connectivity — the outbox's trigger, and
// refresh.ts's, whose poll starts too. It then waits until the page has had
// no request in flight for 100 ms: the poll has its answer and has let go.
export async function drain(p: Page, o: number | DrainOptions = {}): Promise<void> {
   const { timeout = 15_000, kick = false } = typeof o === "number" ? { timeout: o } : o
   if (kick) await p.evaluate(() => window.dispatchEvent(new Event("online")))
   await p.waitForFunction(() => localStorage.getItem("drr-outbox") === null, { timeout })
   if (kick) await p.waitForNetworkIdle({ idleTime: 100, timeout })
}

// The page's queued outbox, as drr-outbox stores it (spec §5.4), or null.
export const $outbox = (p: Page) =>
   p.evaluate(() => {
      const raw = localStorage.getItem("drr-outbox")
      return raw === null
         ? null
         : (JSON.parse(raw) as {
              i: string
              read: Record<string, [boolean, number, boolean]>
              saved: Array<[number, boolean]>
              lane: Array<{ lane: string; upto: number }>
           })
   })

// A landing holds the app's navigation mutex until after its render, and a key
// pressed before it lets go is dropped as busy: the loading veil is up for
// exactly that span of a landing. The mutex's other holder, refresh.ts's poll,
// raises no veil, so settled() cannot see it: drain() starts none, and
// drain({ kick: true }) waits out the one it starts.
export const settled = (p: Page) =>
   p.waitForFunction(() => !document.body.classList.contains("srr-loading"), { timeout: 20_000 })

export const frames = (p: Page, n = 3) =>
   p.evaluate(
      (k) =>
         new Promise<void>((r) => {
            const step = (i: number) => (i <= 0 ? r() : requestAnimationFrame(() => step(i - 1)))
            step(k)
         }),
      n,
   )

// The service worker controls the page (every load after the first).
export const waitController = (p: Page) =>
   p.waitForFunction(() => navigator.serviceWorker?.controller != null, { timeout: 20_000 })

// The reader's next pill (its count) and the list rows' ids, newest first.
export const $pill = (p: Page) => p.$eval(".srr-next-count", (e) => e.textContent ?? "")
export const waitPill = (p: Page, want: string) =>
   p.waitForFunction((w) => document.querySelector(".srr-next-count")?.textContent === w, { timeout: 20_000 }, want)
export const $rowIds = (p: Page) =>
   p.$$eval(".srr-list a.srr-row", (els) => els.map((e) => Number((e as HTMLElement).dataset.chron)))
export const $unreadRows = (p: Page) =>
   p.$$eval(".srr-list a.srr-row", (els) =>
      els.filter((e) => e.classList.contains("srr-row-unread")).map((e) => Number((e as HTMLElement).dataset.chron)),
   )
// Click the open context menu's item labelled `label`; false when none is.
export const clickMenuItem = (p: Page, label: string) =>
   p.evaluate((l) => {
      const btn = [...document.querySelectorAll<HTMLElement>(".srr-ctxmenu-item")].find((b) => b.textContent === l)
      btn?.click()
      return btn !== undefined
   }, label)

// Open the Settings page the way the operator does (D206): ··· →
// Settings…, then, when `section` is named (a section id: "feeds",
// "config", …), its row in the section list, once that section is up. Settings
// already open (a reload on a settings address reopens it, over the reader's
// ··· menu) skips the menu, and a section already on screen is not clicked
// again.
export async function openSettings(p: Page, section?: string): Promise<void> {
   if ((await p.$("dialog.srr-settings[open]")) === null) {
      await p.click(".srr-settings")
      await p.waitForSelector(".srr-ctxmenu")
      if (!(await clickMenuItem(p, "Settings…"))) throw new Error("the ··· menu has no Settings…")
      await p.waitForSelector("dialog.srr-settings[open]")
   }
   if (section === undefined) return
   if ((await p.$(settingsAt(section))) !== null) return
   await p.click(`dialog.srr-settings .srr-settings-row[data-section="${section}"]`)
   await p.waitForSelector(settingsAt(section))
}

// The open Settings page's host for `section`, and a wait for Settings to be
// open there with its address in the URL (a reload on `#settings/<section>`
// reopens it there, D206).
const settingsAt = (section: string) => `dialog.srr-settings[open] .srr-settings-section[data-section="${section}"]`
export async function waitSettingsAt(p: Page, section: string): Promise<void> {
   await p.waitForSelector(settingsAt(section))
   await p.waitForFunction((s) => location.hash === `#settings/${s}`, { timeout: 20_000 }, section)
}

// The snackbar's text once it shows `text`, and its action button's click.
export const waitSnackbar = (p: Page, text: string) =>
   p.waitForFunction(
      (t) => {
         const bar = document.querySelector<HTMLElement>(".srr-snackbar")
         return !!bar && !bar.hidden && bar.querySelector(".srr-snackbar-text")?.textContent === t
      },
      { timeout: 20_000 },
      text,
   )
export const clickSnackbarAction = (p: Page) =>
   p.evaluate(() => (document.querySelector(".srr-snackbar .srr-snackbar-action") as HTMLElement | null)?.click())

// ── The floating controls and the lane sheet (D97) ──────────────────────────

// The lane sheet is up and has stopped moving: shown, at `detent` when one is
// named, and its rise (the scrim's fade, the panel's lift) and any detent
// change played out. A finished CSS animation or transition is no longer in
// getAnimations(), so an empty list on both is "still". Wait for this before a
// coordinate click (a row mid-rise is up to 1rem below where it settles), a
// geometry read or an axe pass (the panel fades in from opacity 0, which axe's
// colour-contrast reads as faded text).
export const waitSheet = (p: Page, detent?: "half" | "full") =>
   p.waitForFunction(
      (want) => {
         const root = document.querySelector<HTMLElement>(".srr-picker")
         const sheet = root?.querySelector<HTMLElement>(".srr-picker-sheet")
         if (!root || !sheet || root.hidden) return false
         if (want !== null && root.dataset.detent !== want) return false
         return root.getAnimations().length === 0 && sheet.getAnimations().length === 0
      },
      { timeout: 20_000 },
      detent ?? null,
   )
export const waitSheetClosed = (p: Page) =>
   p.waitForFunction(() => document.querySelector<HTMLElement>(".srr-picker")?.hidden === true, { timeout: 20_000 })
// Tap the lane capsule's name: the Filter face, at half height.
export async function openLaneSheet(p: Page): Promise<void> {
   await p.click(".srr-lane-name")
   await waitSheet(p, "half")
}

// The floating controls have stopped moving: no transition or animation left
// anywhere in the layer (the compact collapse and its restore are 0.2s
// transitions on the capsules and the lane's name). Wait for the compact class
// you expect first (present or absent), then for this, before measuring a
// capsule or the content's clearance of it.
export const waitControlsStill = (p: Page) =>
   p.waitForFunction(() => document.querySelector(".srr-toolbar")?.getAnimations({ subtree: true }).length === 0, {
      timeout: 20_000,
   })

// The capsules the floating controls float (every button the layer holds, and
// the lane capsule as one box). The layer itself is invisible and spans the
// window, and below the split breakpoint its two segments are display:contents
// (no box at all), so an edge of the controls is an edge of these.
export const CAPSULES =
   ".srr-toolbar :is(.srr-pane-toggle, .srr-settings, .srr-lane, .srr-open-reader, .srr-back, .srr-prev, .srr-next)"

// The top edge of the capsules on screen under `scope` (the whole layer by
// default; ".srr-tb-pane" or ".srr-tb-reader" for one split pane's row), in
// viewport px: what content must scroll clear of. A capsule that takes no
// room — display:none, a compact collapse (a faded 1px sliver), the touch
// phone's visually-hidden ‹ (1px) — is not on screen. Infinity when none is.
export const $controlsTop = (p: Page, scope = ".srr-toolbar") =>
   p.evaluate(
      (all, s) => {
         let top = Infinity
         for (const e of document.querySelectorAll<HTMLElement>(all)) {
            if (!e.closest(s)) continue
            const r = e.getBoundingClientRect()
            if (r.width <= 1 || r.height <= 1 || getComputedStyle(e).visibility === "hidden") continue
            top = Math.min(top, r.top)
         }
         return top
      },
      CAPSULES,
      scope,
   )

// A horizontal swipe on the row titled `title`, in four steps. The row trigger
// is 35% of the list's width (floored at 64px), so on the suites' 500px
// viewport a committing `dx` is past 175px; the steps land fast enough that a
// shorter one may still commit as a flick — pick the distance for the outcome.
export async function swipeRow(p: Page, title: string, dx: number): Promise<void> {
   const at = await p.evaluate((t) => {
      const row = [...document.querySelectorAll<HTMLElement>(".srr-list a.srr-row")].find(
         (e) => e.querySelector(".srr-row-title")?.textContent === t,
      )
      if (!row) throw new Error(`no list row is titled ${t}`)
      row.scrollIntoView({ block: "center" })
      const r = row.getBoundingClientRect()
      return { x: r.x + r.width / 2, y: r.y + r.height / 2 }
   }, title)
   const touch = await p.touchscreen.touchStart(at.x, at.y)
   for (const step of [0.2, 0.5, 0.8, 1]) await touch.move(at.x + dx * step, at.y)
   await touch.end()
}

export const sleep = (ms: number) => new Promise<void>((r) => setTimeout(r, ms))

// ── Seeding ─────────────────────────────────────────────────────────────────

// Fetch feeds 0..count-1 one at a time, in id order, each in a process of its own. One cycle commits
// each feed as it is ready, with no promised order across feeds (D75), so a fixture whose comment
// says "news ids 0,1 · sport ids 2,3" must seed its feeds in turn. Fetch order is what allocates ids.
export async function fetchInTurn(d: DrrServe, count: number): Promise<void> {
   for (let id = 0; id < count; id++) await d.drr("fetch", "-i", String(id))
}
