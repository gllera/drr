import { describe, it, expect, vi, afterEach, beforeEach } from "vitest"
import type { Feed } from "./data"
import type { IWatchStateWire } from "./format.gen"

// picker.ts owns the filter-picker overlay (feed / tag / rule rows + info
// dialogs) and the renderStatus builder the settings menu borrows for its
// footer. It reads DOM refs inside setup(), so the skeleton is seeded first; the
// module holds per-instance state (focus restore, scroll memory), so each test
// gets a fresh instance via vi.resetModules() + dynamic import.
//
// Since 5i.1 every number it paints comes from the resident /api/state, read
// synchronously: the data facade's db/groupFeedsByTag/watchRules, and nav's
// read-state accessors (step-5 design §7.8), which already fold the outbox's
// queued marks into the applied counts. Nothing fills in later.
const data = vi.hoisted(() => ({
   db: { feeds: {} as Record<number, Feed> },
   groupFeedsByTag: vi.fn(() => ({
      tagged: new Map<string, Feed[]>(),
      sortedTags: [] as string[],
      untagged: [] as Feed[],
   })),
   lastFetchedAt: vi.fn(() => 0),
   // The keyword-watchlist roster, state.watch: "no rules" by default.
   watchRules: vi.fn<() => Record<string, IWatchStateWire>>(() => ({})),
}))
vi.mock("./data", () => data)

const nav = vi.hoisted(() => ({
   getCurrentFilterKey: vi.fn(() => ""),
   savedCount: vi.fn(() => 0),
   SAVED_TOKEN: "~saved",
   WATCH_PREFIX: "w:",
   // The real rule (nav/lane.ts): a `w:` key names a lane only while the store
   // lists that rule, so a TAG spelled `w:x` stays a tag.
   isWatchKey: vi.fn((k: string) => k.startsWith("w:") && Object.hasOwn(data.watchRules(), k.slice(2))),
   feedIdOf: (token: string) => (/^\d+$/.test(token) ? Number(token) : null),
   isUnreadOnly: vi.fn(() => false),
   setUnreadOnly: vi.fn<(on: boolean) => void>(),
   // The read-state accessors. Zero everywhere by default; seedUnread below
   // fills them the way nav derives them.
   feedUnread: vi.fn<(feed: number) => number>(() => 0),
   tagUnread: vi.fn<(tag: string) => number>(() => 0),
   allUnread: vi.fn<() => number>(() => 0),
   watchUnread: vi.fn<(rule: string) => number>(() => 0),
}))
vi.mock("./nav", () => nav)

// Deterministic pure-fn stand-ins so the status assertions are stable; the
// element factory is the real one.
vi.mock("./fmt", async (importOriginal) => ({
   el: (await importOriginal<typeof import("./fmt")>()).el,
   srcColorIndex: (id: number) => id % 8,
   stampSrc: (n: HTMLElement, id: number) => (n.dataset.src = String(id % 8)),
   formatDate: (t: number) => `D${t}`,
   timeAgoProse: (t: number) => `ago${t}`,
   countBadge: (n: number) => (n > 999 ? "999+" : String(n)),
   formatBytes: (n: number) => `${n}B`,
   isStale: vi.fn(() => false),
   STALE_AFTER_SEC: 3 * 86400,
   // The real body — feedGrade's age arithmetic is what these cases assert.
   ageSince: (unix: number) => Math.max(0, Math.floor(Date.now() / 1000) - unix),
}))
import { isStale } from "./fmt"

// picker.ts reads refresh.lastRefreshError() in renderStatus; the live content
// refresh itself is app.ts's wiring, so the status source is all picker needs.
// A vi.fn so a test can surface a failure string (default empty = healthy).
const refresh = vi.hoisted(() => ({ lastRefreshError: vi.fn(() => ""), requestRefresh: vi.fn() }))
vi.mock("./refresh", () => refresh)

// The management surfaces the picker opens (admin-integration design §4.1):
// the feed editor (manage mode's row tap, "Add feed…", the card's "Edit
// feed…"), the one "Fetch all" runner and the Maintenance dialog. Mocked at
// the boundary: what the picker asks for is the assertion, the dialogs
// themselves are their own modules' tests.
const feedEditor = vi.hoisted(() => ({
   editFeed: vi.fn<(id: number) => Promise<void>>(async () => {}),
   addFeed: vi.fn<() => Promise<void>>(async () => {}),
}))
vi.mock("./manage/feed-editor", () => feedEditor)
const manageFetch = vi.hoisted(() => ({
   fetchAll: vi.fn<typeof import("./manage/fetch").fetchAll>(async () => ({
      feeds: 0,
      failed: 0,
      fresh: 0,
      error: "",
   })),
   fetchAllRunning: vi.fn(() => false),
}))
vi.mock("./manage/fetch", () => manageFetch)
const maintenance = vi.hoisted(() => ({ showMaintenanceDialog: vi.fn<() => Promise<void>>(async () => {}) }))
vi.mock("./manage/maintenance", () => maintenance)

type Picker = typeof import("./picker")

const SKELETON =
   `<section class="srr-picker" hidden>` +
   `<header class="srr-picker-head"><h2 class="srr-picker-title">Feeds</h2>` +
   `<button class="srr-picker-fav" aria-pressed="false"></button>` +
   `<button class="srr-picker-info" aria-pressed="false"></button>` +
   `<button class="srr-picker-manage" aria-pressed="false"></button>` +
   `<button class="srr-picker-add" hidden>Add feed…</button>` +
   `<button class="srr-picker-showread" aria-pressed="false"></button>` +
   `<button class="srr-picker-close"></button>` +
   `<div class="srr-picker-search">` +
   `<input type="search" class="srr-picker-search-input" />` +
   `<button class="srr-picker-search-clear" hidden></button>` +
   `</div></header>` +
   `<div class="srr-picker-filter"></div>` +
   `</section>` +
   `<div class="srr-info-dialog">` +
   `<div class="srr-info-card"><header class="srr-info-head">` +
   `<h2 class="srr-info-title"></h2><button class="srr-info-close"></button></header>` +
   `<div class="srr-info-body"></div></div></div>`

// A feed as /api/state lists it (IStateFeedWire + its id): healthy, one live
// article, nothing unread, no stored bytes.
const feed = (over: Partial<Feed> & { id: number }): Feed => ({
   title: "Test",
   url: "http://x",
   tag: "",
   nt: false,
   exp: 0,
   wm: 0,
   ferr: "",
   last_ok: 0,
   fail_streak: 0,
   last_new: 0,
   cb: 0,
   ab: 0,
   total: 1,
   unread: 0,
   ...over,
})
const rule = (over: Partial<IWatchStateWire> = {}): IWatchStateWire => ({
   total: 0,
   unread: 0,
   since: 0,
   ...over,
})

// Seed nav's accessors the way nav derives them (step-5 design §5.1): a tag's
// count is the sum over its feeds (`tags` names each tag's member ids) and
// [ALL]'s the sum over every feed.
function seedUnread(feeds: Record<number, number>, tags: Record<string, number[]> = {}): void {
   const of = (id: number): number => feeds[id] ?? 0
   nav.feedUnread.mockImplementation(of)
   nav.tagUnread.mockImplementation((tag: string) => (tags[tag] ?? []).reduce((sum, id) => sum + of(id), 0))
   nav.allUnread.mockReturnValue(Object.values(feeds).reduce((sum, n) => sum + n, 0))
}

const $ = <T extends HTMLElement>(sel: string) => document.querySelector<T>(sel)!
const $$ = <T extends HTMLElement>(sel: string) => [...document.querySelectorAll<T>(sel)]
const key = (el: EventTarget, k: string, shiftKey = false) =>
   el.dispatchEvent(
      new KeyboardEvent("keydown", {
         key: k,
         shiftKey,
         bubbles: true,
         cancelable: true,
      }),
   )
const md = () => new MouseEvent("mousedown", { bubbles: true, cancelable: true })
const click = () => new MouseEvent("click", { bubbles: true, cancelable: true })
// The info card's rows, label → value.
const infoRows = () =>
   new Map($$(".srr-info-grid dt").map((dt) => [dt.textContent, dt.nextElementSibling!.textContent]))

const hooks = {
   onSelect: vi.fn(),
   onClose: vi.fn(),
   onToggleShowRead: vi.fn(),
}

async function mount(): Promise<Picker> {
   document.body.innerHTML = SKELETON
   vi.resetModules()
   const picker = await import("./picker")
   picker.setup($(".srr-picker"), hooks)
   return picker
}

beforeEach(() => {
   vi.clearAllMocks()
   localStorage.clear() // the favorites lane (RDR9) persists through keys.ts
   data.db.feeds = {} // plain shared state, not a mock — reset by hand
   nav.getCurrentFilterKey.mockReturnValue("")
   nav.savedCount.mockReturnValue(0)
   nav.isUnreadOnly.mockReturnValue(false)
   seedUnread({})
   nav.watchUnread.mockReturnValue(0)
   data.groupFeedsByTag.mockReturnValue({
      tagged: new Map(),
      sortedTags: [],
      untagged: [],
   })
   data.watchRules.mockReturnValue({})
   data.lastFetchedAt.mockReturnValue(0)
   ;(isStale as ReturnType<typeof vi.fn>).mockReturnValue(false)
   refresh.lastRefreshError.mockReturnValue("")
})

// The info dialog installs a CAPTURE-phase Escape trap on `document`, which a
// case that leaves a card open leaks into the next case — where it would
// swallow the picker's own Escape before the overlay ever sees it (the
// type-to-filter cases below are the ones that noticed). Close what's open.
afterEach(() => {
   document.querySelector<HTMLElement>(".srr-info-dialog.srr-open .srr-info-close")?.click()
})

describe("open / close", () => {
   it("open reveals the overlay and close hides it", async () => {
      const picker = await mount()
      expect($(".srr-picker").hidden).toBe(true)
      picker.open()
      expect($(".srr-picker").hidden).toBe(false)
      expect(picker.isOpen()).toBe(true)
      picker.close()
      expect($(".srr-picker").hidden).toBe(true)
      expect(picker.isOpen()).toBe(false)
   })

   it("the close button fires onClose", async () => {
      const picker = await mount()
      picker.open()
      $(".srr-picker-close").click()
      expect(hooks.onClose).toHaveBeenCalledTimes(1)
   })

   it("open focuses the overlay container; close restores focus to the opener", async () => {
      const picker = await mount()
      // Simulate the toolbar readout that opened the overlay.
      const opener = document.createElement("button")
      document.body.appendChild(opener)
      opener.focus()
      picker.open()
      // Container focus (not a row) — Escape lands in the picker without
      // painting a filter row pre-selected.
      expect(document.activeElement).toBe($(".srr-picker"))
      picker.close()
      expect(document.activeElement).toBe(opener)
   })
})

describe("filter list", () => {
   it("renders [ALL] and feed rows; picking one fires onSelect with its token", async () => {
      data.groupFeedsByTag.mockReturnValue({
         tagged: new Map(),
         sortedTags: [],
         untagged: [feed({ id: 5, title: "Feed5" })],
      })
      const picker = await mount()
      picker.open()
      const all = $<HTMLAnchorElement>('.srr-picker-filter a[data-value=""]')
      expect(all.textContent).toContain("[ALL]")
      $<HTMLAnchorElement>('.srr-picker-filter a[data-value="5"]').dispatchEvent(
         new MouseEvent("click", { bubbles: true, cancelable: true }),
      )
      expect(hooks.onSelect).toHaveBeenCalledWith("5")
      all.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true }))
      expect(hooks.onSelect).toHaveBeenCalledWith("")
   })

   it("lists empty feeds (includeEmpty) only when read items are shown (unread-only off)", async () => {
      nav.isUnreadOnly.mockReturnValue(false) // read items shown → empty feeds too
      const picker = await mount()
      picker.open()
      expect(data.groupFeedsByTag).toHaveBeenCalledWith(true)

      data.groupFeedsByTag.mockClear()
      nav.isUnreadOnly.mockReturnValue(true) // unread-only → feeds with articles only
      picker.render()
      expect(data.groupFeedsByTag).toHaveBeenCalledWith(false)
   })

   it("shows a ★ Saved row only when something is saved", async () => {
      const picker = await mount()
      picker.open()
      expect($(".srr-picker-filter").querySelector('a[data-value="~saved"]')).toBeNull()
      nav.savedCount.mockReturnValue(4)
      picker.render()
      const saved = $<HTMLAnchorElement>('.srr-picker-filter a[data-value="~saved"]')
      expect(saved.textContent).toContain("★ Saved")
      // The saved count reads as the same inline "×N" phrase as the unread counts.
      expect(saved.querySelector(".srr-saved-num")!.textContent).toBe("×4")
   })

   it("groups tagged feeds and a tag-toggle click expands/collapses without selecting", async () => {
      data.groupFeedsByTag.mockReturnValue({
         tagged: new Map([["news", [feed({ id: 1, title: "A", tag: "news" })]]]),
         sortedTags: ["news"],
         untagged: [],
      })
      const picker = await mount()
      picker.open()
      const group = $(".srr-picker-filter .srr-tag-group")
      expect(group.classList.contains("srr-tag-collapsed")).toBe(true) // not the active tag
      $(".srr-picker-filter .srr-tag-toggle").dispatchEvent(
         new MouseEvent("click", { bubbles: true, cancelable: true }),
      )
      expect(group.classList.contains("srr-tag-collapsed")).toBe(false)
      expect(hooks.onSelect).not.toHaveBeenCalled() // toggling is not a selection
   })

   it("badges feeds with unread and hides fully-read rows in unread-only mode", async () => {
      data.groupFeedsByTag.mockReturnValue({
         tagged: new Map(),
         sortedTags: [],
         untagged: [feed({ id: 1, title: "Has" }), feed({ id: 2, title: "None" })],
      })
      nav.isUnreadOnly.mockReturnValue(true)
      seedUnread({ 1: 3, 2: 0 })
      const picker = await mount()
      picker.open()
      const has = $<HTMLAnchorElement>('.srr-picker-filter a[data-value="1"]')
      const none = $<HTMLAnchorElement>('.srr-picker-filter a[data-value="2"]')
      expect(has.querySelector(".srr-unread")!.textContent).toBe("×3")
      expect(none.classList.contains("srr-hidden")).toBe(true) // 0 unread, hidden in unread-only
   })

   it("paints every badge with the rows — open() returns a numbered panel, with nothing left to fill in", async () => {
      data.groupFeedsByTag.mockReturnValue({
         tagged: new Map([["news", [feed({ id: 1, title: "A", tag: "news" })]]]),
         sortedTags: ["news"],
         untagged: [feed({ id: 2, title: "B" })],
      })
      data.watchRules.mockReturnValue({ hot: rule({ total: 9, unread: 2 }) })
      seedUnread({ 1: 3, 2: 4 }, { news: [1] })
      nav.watchUnread.mockImplementation((r: string) => (r === "hot" ? 2 : 0))
      const picker = await mount()
      picker.open() // no await, no flush: the counts are the resident state's
      const badge = (sel: string) => $(sel).querySelector(".srr-unread")?.textContent
      expect(badge('.srr-picker-filter a[data-value=""]')).toBe("×7")
      expect(badge(".srr-picker-filter .srr-tag-header")).toBe("×3")
      expect(badge('.srr-picker-filter a[data-value="1"]')).toBe("×3")
      expect(badge('.srr-picker-filter a[data-value="2"]')).toBe("×4")
      expect(badge(".srr-watch-group [data-value='w:hot']")).toBe("×2")
   })

   it("a render reads the counts again: a mark that moved them shows on the next render", async () => {
      data.groupFeedsByTag.mockReturnValue({
         tagged: new Map(),
         sortedTags: [],
         untagged: [feed({ id: 1, title: "A" })],
      })
      seedUnread({ 1: 3 })
      const picker = await mount()
      picker.open()
      expect($('.srr-picker-filter a[data-value="1"]').querySelector(".srr-unread")!.textContent).toBe("×3")
      seedUnread({ 1: 2 }) // the pickerRows effect re-renders on model.readRev / stateRev
      picker.render()
      expect($$('.srr-picker-filter a[data-value="1"] .srr-unread').map((e) => e.textContent)).toEqual(["×2"])
   })

   it("badges [ALL] with nav's store-wide total, not a sum over the rows", async () => {
      data.groupFeedsByTag.mockReturnValue({
         tagged: new Map([["news", [feed({ id: 1, title: "A", tag: "news" })]]]),
         sortedTags: ["news"],
         untagged: [feed({ id: 2, title: "B" })],
      })
      seedUnread({ 1: 3, 2: 4 })
      nav.allUnread.mockReturnValue(11) // e.g. a feed this mode does not list
      const picker = await mount()
      picker.open()
      const all = $<HTMLAnchorElement>('.srr-picker-filter a[data-value=""]')
      expect(all.querySelector(".srr-unread")!.textContent).toBe("×11")
   })

   it("leaves [ALL] unnumbered when everything is read (badge only above zero)", async () => {
      data.groupFeedsByTag.mockReturnValue({
         tagged: new Map(),
         sortedTags: [],
         untagged: [feed({ id: 1, title: "A" })],
      })
      seedUnread({ 1: 0 })
      const picker = await mount()
      picker.open()
      expect($<HTMLAnchorElement>('.srr-picker-filter a[data-value=""]').querySelector(".srr-unread")).toBeNull()
   })

   it("a feed with id 0 is a row like any other: listed, badged and picked (D5)", async () => {
      // Id 0 is a valid feed id (D5): it must be listed, badged and pickable.
      const zero = feed({ id: 0, title: "Zero", tag: "news" })
      data.groupFeedsByTag.mockReturnValue({
         tagged: new Map([["news", [zero]]]),
         sortedTags: ["news"],
         untagged: [],
      })
      seedUnread({ 0: 2 }, { news: [0] })
      const picker = await mount()
      picker.open()
      const row = $<HTMLAnchorElement>('.srr-picker-filter a[data-value="0"]')
      expect(row.querySelector(".srr-unread")!.textContent).toBe("×2")
      expect(nav.feedUnread).toHaveBeenCalledWith(0)
      row.dispatchEvent(click())
      expect(hooks.onSelect).toHaveBeenCalledWith("0")
   })

   it("marks a feed with a fetch error by tinting its label, no leading dot", async () => {
      data.groupFeedsByTag.mockReturnValue({
         tagged: new Map(),
         sortedTags: [],
         untagged: [feed({ id: 9, title: "Broken", ferr: "boom" })],
      })
      const picker = await mount()
      picker.open()
      const row = $<HTMLAnchorElement>('.srr-picker-filter a[data-value="9"]')
      // Health rides on data-grade (CSS tints the label and ⓘ button); no leading
      // dot that would shift the title rightward and misalign the list.
      expect(row.dataset.grade).toBe("crit")
      expect(row.querySelector(".srr-err-dot")).toBeNull()
      expect(row.title).toBe("boom")
   })

   it("adds a non-color title/aria cue to a stale-by-age feed (no ferr)", async () => {
      // last_ok in the warn window (STALE_WARN_SEC ≤ age < STALE_CRIT_SEC) and no
      // ferr → the feed genuinely grades "warn". Title has NO "Stale" in it, so the
      // aria assertion proves the grade's copy, not the feed name (the old bug).
      const lastOk = Math.floor(Date.now() / 1000) - 7 * 86400
      data.groupFeedsByTag.mockReturnValue({
         tagged: new Map(),
         sortedTags: [],
         untagged: [feed({ id: 7, title: "Weekly digest", last_ok: lastOk })],
      })
      const picker = await mount()
      picker.open()
      const row = $<HTMLAnchorElement>('.srr-picker-filter a[data-value="7"]')
      expect(row.dataset.grade).toBe("warn")
      // No ferr, but the row still exposes a non-color text cue tied to the grade.
      expect(row.title).toBe("feed may be stale")
      expect(row.getAttribute("aria-label")).toMatch(/feed may be stale/)
   })

   it("grades a 7-day-stale feed as warn", async () => {
      // The warn window (3–14 days) — the middle grade no crit/ferr test reaches.
      const lastOk = Math.floor(Date.now() / 1000) - 7 * 86400
      const stale = feed({
         id: 3,
         title: "Weekly",
         tag: "news",
         last_ok: lastOk,
      })
      data.groupFeedsByTag.mockReturnValue({
         tagged: new Map([["news", [stale]]]),
         sortedTags: ["news"],
         untagged: [],
      })
      const picker = await mount()
      picker.open()
      // The feed row grades warn (amber), not crit …
      expect($<HTMLAnchorElement>('.srr-picker-filter a[data-value="3"]').dataset.grade).toBe("warn")
      // … and its tag header inherits the warn grade + the stale (not unavailable) copy.
      const header = $<HTMLAnchorElement>(".srr-picker-filter .srr-tag-header")
      expect(header.dataset.grade).toBe("warn")
      expect(header.title).toBe("a feed in this tag may be stale")
   })

   it("tints a tag header by its worst member's grade", async () => {
      data.groupFeedsByTag.mockReturnValue({
         tagged: new Map([
            [
               "news",
               [feed({ id: 1, title: "A", tag: "news" }), feed({ id: 2, title: "B", tag: "news", ferr: "boom" })],
            ],
         ]),
         sortedTags: ["news"],
         untagged: [],
      })
      const picker = await mount()
      picker.open()
      expect($<HTMLAnchorElement>(".srr-picker-filter .srr-tag-header").dataset.grade).toBe("crit")
   })

   it("leaves a healthy feed untinted (no data-grade, untinted ⓘ)", async () => {
      data.groupFeedsByTag.mockReturnValue({
         tagged: new Map(),
         sortedTags: [],
         untagged: [feed({ id: 9, title: "Fine" })],
      })
      const picker = await mount()
      picker.open()
      const row = $<HTMLAnchorElement>('.srr-picker-filter a[data-value="9"]')
      expect(row.dataset.grade).toBeUndefined()
   })

   it("hides a fully-read tag group in unread-only, except the active lane's", async () => {
      data.groupFeedsByTag.mockReturnValue({
         tagged: new Map([["news", [feed({ id: 1, title: "A", tag: "news" })]]]),
         sortedTags: ["news"],
         untagged: [],
      })
      nav.isUnreadOnly.mockReturnValue(true)
      seedUnread({ 1: 0 }, { news: [1] }) // whole group fully read
      const picker = await mount()
      picker.open()
      expect($(".srr-picker-filter .srr-tag-group").classList.contains("srr-hidden")).toBe(true)
      // The active tag's own group stays visible even fully read.
      nav.getCurrentFilterKey.mockReturnValue("news")
      picker.render()
      expect($(".srr-picker-filter .srr-tag-group").classList.contains("srr-hidden")).toBe(false)
   })

   it("badges a tag header with nav.tagUnread, the tag's own count", async () => {
      data.groupFeedsByTag.mockReturnValue({
         tagged: new Map([["news", [feed({ id: 1, title: "A", tag: "news" })]]]),
         sortedTags: ["news"],
         untagged: [],
      })
      seedUnread({ 1: 2 })
      nav.tagUnread.mockReturnValue(5) // the tag's feeds as the state lists them
      const picker = await mount()
      picker.open()
      expect(nav.tagUnread).toHaveBeenCalledWith("news")
      expect($(".srr-picker-filter .srr-tag-header").querySelector(".srr-unread")!.textContent).toBe("×5")
   })

   it("auto-expands the active single-feed filter's tag group", async () => {
      const a = feed({ id: 1, title: "A", tag: "news" })
      data.db.feeds = { 1: a } // activeTag() reads the feed's tag from here
      data.groupFeedsByTag.mockReturnValue({
         tagged: new Map([["news", [a]]]),
         sortedTags: ["news"],
         untagged: [],
      })
      nav.getCurrentFilterKey.mockReturnValue("1") // feed 1 active → expand its "news" group
      const picker = await mount()
      picker.open()
      expect($(".srr-picker-filter .srr-tag-group").classList.contains("srr-tag-collapsed")).toBe(false)
   })

   it("tints exactly the active filter row with srr-active, following the current key", async () => {
      nav.savedCount.mockReturnValue(3) // so the ★ Saved scope chip renders alongside [ALL]
      data.groupFeedsByTag.mockReturnValue({
         tagged: new Map(),
         sortedTags: [],
         untagged: [feed({ id: 5, title: "Five" })],
      })
      const picker = await mount()
      picker.open()
      const active = () => $$(".srr-picker-filter .srr-active").map((e) => e.getAttribute("data-value"))
      // Default current key "" → [ALL] wears the tint alone.
      expect(active()).toEqual([""])
      // Feed 5 active → the tint moves to its row (and off [ALL]).
      nav.getCurrentFilterKey.mockReturnValue("5")
      picker.render()
      expect(active()).toEqual(["5"])
      // ★ Saved active → the scope chip wears it.
      nav.getCurrentFilterKey.mockReturnValue(nav.SAVED_TOKEN)
      picker.render()
      expect(active()).toEqual([nav.SAVED_TOKEN])
   })
})

describe("show-read toggle (picker header)", () => {
   it("reflects unread-only as aria-pressed — pressed means read articles are shown", async () => {
      nav.isUnreadOnly.mockReturnValue(false) // read shown → pressed
      const picker = await mount()
      picker.open()
      expect($(".srr-picker-showread").getAttribute("aria-pressed")).toBe("true")

      nav.isUnreadOnly.mockReturnValue(true) // unread-only → not pressed
      picker.render()
      expect($(".srr-picker-showread").getAttribute("aria-pressed")).toBe("false")
   })

   it("clicking it calls onToggleShowRead and re-renders the rows for the new mode", async () => {
      nav.isUnreadOnly.mockReturnValue(false)
      const picker = await mount()
      picker.open()
      expect(data.groupFeedsByTag).toHaveBeenLastCalledWith(true) // read shown → empty feeds listed
      // app.ts's hook flips the nav mode; simulate that flip so render() sees it.
      // …and the pickerRows effect re-renders the rows, which this suite stands in for.
      hooks.onToggleShowRead.mockImplementation(() => {
         nav.isUnreadOnly.mockReturnValue(true)
         picker.render()
      })
      data.groupFeedsByTag.mockClear()
      $(".srr-picker-showread").click()
      expect(hooks.onToggleShowRead).toHaveBeenCalledTimes(1)
      expect(data.groupFeedsByTag).toHaveBeenCalledWith(false) // re-rendered in unread-only mode
      expect($(".srr-picker-showread").getAttribute("aria-pressed")).toBe("false")
      hooks.onToggleShowRead.mockReset()
   })
})

// The stats-mode dialogs: while the header Info toggle is pressed, tapping a
// row opens its detail card instead of filtering (the per-row ⓘ buttons this
// replaced are gone). Every value on a card is the resident state's, read when
// the card opens.
describe("info dialog", () => {
   const statsOn = () => $(".srr-picker-info").click()

   it("renders no per-row ⓘ buttons — stats mode replaced them", async () => {
      nav.savedCount.mockReturnValue(1)
      data.groupFeedsByTag.mockReturnValue({
         tagged: new Map([["news", [feed({ id: 1, title: "A", tag: "news" })]]]),
         sortedTags: ["news"],
         untagged: [feed({ id: 5, title: "Feed5" })],
      })
      const picker = await mount()
      picker.open()
      expect($$(".srr-picker-filter .srr-info-btn")).toHaveLength(0)
   })

   it("the Info toggle tracks aria-pressed and open() resets it off", async () => {
      const picker = await mount()
      picker.open()
      expect($(".srr-picker-info").getAttribute("aria-pressed")).toBe("false")
      statsOn()
      expect($(".srr-picker-info").getAttribute("aria-pressed")).toBe("true")
      expect($(".srr-picker").classList.contains("srr-picker-statsmode")).toBe(true)
      statsOn() // second click toggles back off
      expect($(".srr-picker-info").getAttribute("aria-pressed")).toBe("false")
      statsOn()
      picker.close()
      picker.open() // a fresh open always starts in picking mode
      expect($(".srr-picker-info").getAttribute("aria-pressed")).toBe("false")
      expect($(".srr-picker").classList.contains("srr-picker-statsmode")).toBe(false)
   })

   it("without stats mode a row click selects; with it the same click opens the card", async () => {
      const f = feed({ id: 5, title: "Feed5" })
      data.db.feeds = { 5: f } // openRowInfo resolves the tapped feed from here
      data.groupFeedsByTag.mockReturnValue({
         tagged: new Map(),
         sortedTags: [],
         untagged: [f],
      })
      const picker = await mount()
      picker.open()
      const row = $<HTMLAnchorElement>('.srr-picker-filter a[data-value="5"]')
      row.dispatchEvent(click())
      expect(hooks.onSelect).toHaveBeenCalledWith("5")
      expect($(".srr-info-dialog").classList.contains("srr-open")).toBe(false)
      hooks.onSelect.mockClear()
      statsOn()
      row.dispatchEvent(click())
      expect(hooks.onSelect).not.toHaveBeenCalled() // stats mode never selects
      expect($(".srr-info-dialog").classList.contains("srr-open")).toBe(true)
      expect($(".srr-info-title").textContent).toBe("Feed5")
   })

   it("a tag spelled like a watch key opens its tag card when the store lists no such rule", async () => {
      const a = feed({ id: 1, title: "A", tag: "w:x" })
      data.db.feeds = { 1: a }
      data.groupFeedsByTag.mockReturnValue({
         tagged: new Map([["w:x", [a]]]),
         sortedTags: ["w:x"],
         untagged: [],
      })
      data.watchRules.mockReturnValue({ hot: rule() }) // a roster that does not list "x"
      const picker = await mount()
      picker.open()
      statsOn()
      $(".srr-picker-filter .srr-tag-header").dispatchEvent(click())
      expect($(".srr-info-dialog").classList.contains("srr-open")).toBe(true)
      expect($(".srr-info-title").textContent).toBe("w:x")
   })

   it("in stats mode ★ Saved is inert — no card of its own, no selection", async () => {
      nav.savedCount.mockReturnValue(3)
      const picker = await mount()
      picker.open()
      statsOn()
      $('.srr-picker-filter a[data-value="~saved"]').dispatchEvent(click())
      expect(hooks.onSelect).not.toHaveBeenCalled()
      expect($(".srr-info-dialog").classList.contains("srr-open")).toBe(false)
   })

   it("opens a tag rollup card from a tag header — members only, no store-wide rows", async () => {
      const a = feed({
         id: 1,
         title: "A",
         tag: "news",
         total: 8,
         cb: 1_000,
         ab: 500,
      })
      const b = feed({ id: 2, title: "B", tag: "news", ferr: "boom", cb: 234 })
      const other = feed({ id: 3, title: "C" })
      data.db.feeds = { 1: a, 2: b, 3: other }
      data.groupFeedsByTag.mockReturnValue({
         tagged: new Map([["news", [a, b]]]),
         sortedTags: ["news"],
         untagged: [other],
      })
      seedUnread({ 1: 4, 2: 1, 3: 9 }, { news: [1, 2] })
      const picker = await mount()
      picker.open()
      statsOn()
      $(".srr-picker-filter .srr-tag-header").dispatchEvent(click())
      expect(hooks.onSelect).not.toHaveBeenCalled()
      expect($(".srr-info-title").textContent).toBe("news")
      const rows = infoRows()
      expect(rows.get("Feeds")).toBe("2") // the tag's members, not the whole store
      expect(rows.get("Articles")).toBe("9") // live totals: 8 + 1
      expect(rows.get("Stored content")).toBe("1234B")
      expect(rows.get("Stored assets")).toBe("500B")
      expect(rows.get("Healthy")).toBe("1")
      expect(rows.get("Error")).toBe("1")
      // Store-wide-only rows stay off the tag card.
      expect(rows.has("Tags")).toBe(false)
      expect(rows.has("Saved")).toBe(false)
      expect(rows.get("Unread")).toBe("5") // nav.tagUnread("news"), at once
   })

   it("opens the store-wide card from [ALL] — inventory, health census, live unread", async () => {
      const a = feed({
         id: 1,
         title: "A",
         tag: "news",
         total: 8,
         cb: 1_000_000,
         ab: 500_000,
      })
      const b = feed({ id: 2, title: "B", ferr: "boom", cb: 234_000 }) // crit; total 1
      data.db.feeds = { 1: a, 2: b }
      data.groupFeedsByTag.mockReturnValue({
         tagged: new Map([["news", [a]]]),
         sortedTags: ["news"],
         untagged: [b],
      })
      nav.savedCount.mockReturnValue(3)
      seedUnread({ 1: 4, 2: 1 })
      const picker = await mount()
      picker.open()
      statsOn()
      $('.srr-picker-filter a[data-value=""]').dispatchEvent(click())
      expect($(".srr-info-title").textContent).toBe("All feeds")
      const rows = infoRows()
      expect(rows.get("Feeds")).toBe("2")
      expect(rows.get("Tags")).toBe("1")
      expect(rows.get("Articles")).toBe("9") // live totals: 8 + 1
      expect(rows.get("Saved")).toBe("3")
      expect(rows.get("Stored content")).toBe("1234000B") // cb summed across feeds
      expect(rows.get("Stored assets")).toBe("500000B") // ab summed; only a has any
      expect(rows.get("Healthy")).toBe("1")
      expect(rows.get("Error")).toBe("1")
      expect(rows.has("Stale")).toBe(false) // zero problem rows stay absent
      // Engine internals stay off the reader-facing card.
      expect(rows.has("Generation")).toBe(false)
      expect(rows.has("Latest packs")).toBe(false)
      expect(rows.has("Search index")).toBe(false)
      expect(rows.get("Unread")).toBe("5") // nav.allUnread(), at once
      expect(hooks.onSelect).not.toHaveBeenCalled() // a stats-mode tap never selects
   })

   it("opens a feed detail card with its fields and live unread, without selecting the row", async () => {
      const f = feed({
         id: 5,
         title: "Feed5",
         url: "http://example.com/rss",
         total: 12,
         cb: 1_234_567,
         ab: 89_000_000,
         exp: 30,
      })
      data.db.feeds = { 5: f }
      data.groupFeedsByTag.mockReturnValue({
         tagged: new Map(),
         sortedTags: [],
         untagged: [f],
      })
      seedUnread({ 5: 7 })
      const picker = await mount()
      picker.open()
      statsOn()
      $('.srr-picker-filter a[data-value="5"]').dispatchEvent(click())
      expect(hooks.onSelect).not.toHaveBeenCalled() // a stats-mode tap is not a selection
      expect($(".srr-info-dialog").classList.contains("srr-open")).toBe(true)
      expect($(".srr-info-title").textContent).toBe("Feed5")
      expect($(".srr-info-body").textContent).toContain("http://example.com/rss")
      // Internal bookkeeping stays off the reader-facing card: no feed id,
      // processing recipe, HTTP validators, or dedup/pack state.
      const dts = $$(".srr-info-grid dt").map((dt) => dt.textContent)
      for (const label of ["Feed ID", "Recipe", "ETag", "Last-Modified", "Dedup cache", "Start index"]) {
         expect(dts).not.toContain(label)
      }
      // Storage + retention rows wired to cb / ab / exp (formatBytes stubbed).
      const rows = infoRows()
      expect(rows.get("Articles")).toBe("12")
      expect(rows.get("Stored content")).toBe("1234567B")
      expect(rows.get("Stored assets")).toBe("89000000B")
      expect(rows.get("Retention")).toBe("30 days")
      expect(rows.get("Unread")).toBe("7") // nav.feedUnread(5), at once
      $(".srr-info-close").click()
      expect($(".srr-info-dialog").classList.contains("srr-open")).toBe(false)
   })

   it("shows the live article count — the state's total, expired articles already gone", async () => {
      const f = feed({
         id: 5,
         title: "Feed5",
         url: "http://example.com/rss",
         total: 6,
      })
      data.db.feeds = { 5: f }
      data.groupFeedsByTag.mockReturnValue({
         tagged: new Map(),
         sortedTags: [],
         untagged: [f],
      })
      const picker = await mount()
      picker.open()
      statsOn()
      $('.srr-picker-filter a[data-value="5"]').dispatchEvent(click())
      // dt "Articles" and dd "6" concatenate in textContent.
      expect($(".srr-info-body").textContent).toContain("Articles6")
      // A feed with no stored bytes: zero stored content, no assets row (nothing
      // to report), retention defaults to Forever (exp 0 == keep).
      const rows = infoRows()
      expect(rows.get("Stored content")).toBe("0B")
      expect(rows.has("Stored assets")).toBe(false)
      expect(rows.get("Retention")).toBe("Forever")
      expect(rows.get("Unread")).toBe("0")
   })

   it("feed info card shows Status/Failed-attempts/error for an unhealthy feed", async () => {
      const f = feed({ id: 9, title: "Broken", ferr: "boom", fail_streak: 4 })
      data.db.feeds = { 9: f }
      data.groupFeedsByTag.mockReturnValue({
         tagged: new Map(),
         sortedTags: [],
         untagged: [f],
      })
      const picker = await mount()
      picker.open()
      statsOn()
      $('.srr-picker-filter a[data-value="9"]').dispatchEvent(click())
      // The Status chip reads "Error" tinted crit (ferr present).
      const chip = $(".srr-info-health")
      expect(chip.textContent).toBe("Error")
      expect(chip.dataset.grade).toBe("crit")
      // The fail-streak row and the raw error text both surface.
      expect(infoRows().get("Failed attempts")).toBe("4")
      expect($(".srr-info-error").textContent).toBe("boom")
   })

   it("store info shows a Stale census row", async () => {
      const lastOk = Math.floor(Date.now() / 1000) - 7 * 86400
      const stale = feed({ id: 3, title: "Weekly", last_ok: lastOk }) // warn, no ferr
      data.db.feeds = { 3: stale }
      data.groupFeedsByTag.mockReturnValue({
         tagged: new Map(),
         sortedTags: [],
         untagged: [stale],
      })
      const picker = await mount()
      picker.open()
      statsOn()
      $('.srr-picker-filter a[data-value=""]').dispatchEvent(click())
      const rows = infoRows()
      expect(rows.get("Healthy")).toBe("0")
      expect(rows.get("Stale")).toBe("1") // one warn feed → census "Stale" row
      expect(rows.has("Error")).toBe(false) // no crit feed → the Error row stays absent
   })

   it("the tag collapse toggle still expands/collapses in stats mode, opening no card", async () => {
      data.groupFeedsByTag.mockReturnValue({
         tagged: new Map([["news", [feed({ id: 1, title: "A", tag: "news" })]]]),
         sortedTags: ["news"],
         untagged: [],
      })
      const picker = await mount()
      picker.open()
      statsOn()
      const group = $(".srr-picker-filter .srr-tag-group")
      $(".srr-picker-filter .srr-tag-toggle").dispatchEvent(click())
      expect(group.classList.contains("srr-tag-collapsed")).toBe(false)
      expect($(".srr-info-dialog").classList.contains("srr-open")).toBe(false)
      expect(hooks.onSelect).not.toHaveBeenCalled()
   })
})

// The feed card's actions row (admin-integration design §3.2, §4.1): "Fetch
// now" POSTs /api/fetch?id= through api.ts's apiStream and rewrites the card's
// Health rows from the SSE stream; "Edit feed…" closes the card and opens the
// feed's editor. The tag and watch cards have no row; the store card's own
// row (Fetch all, Maintenance…) is the last describe's.
describe("feed card actions", () => {
   type Init = RequestInit & { signal: AbortSignal }
   const calls: Array<{ url: string; init: Init }> = []
   let answer: (url: string, init: Init) => Promise<Response>
   const enc = new TextEncoder()

   // An event stream whose frames arrive one per read; `hold` keeps the stream
   // open until the test ends it, and `signal` (the fetch's) errors it on abort
   // the way a real fetch's body does.
   function sse(frames: string[], hold = false, signal?: AbortSignal): { res: Response; end: () => void } {
      let ctl!: ReadableStreamDefaultController<Uint8Array>
      const stream = new ReadableStream<Uint8Array>({
         start(c) {
            ctl = c
            for (const f of frames) c.enqueue(enc.encode(f))
            if (!hold) c.close()
            signal?.addEventListener("abort", () => c.error(signal.reason))
         },
      })
      return {
         res: new Response(stream, { status: 200, headers: { "Content-Type": "text/event-stream" } }),
         end: () => ctl.close(),
      }
   }
   const frame = (event: string, data: unknown) => `event: ${event}\ndata: ${JSON.stringify(data)}\n\n`
   const tick = () => new Promise((r) => setTimeout(r, 0))
   // Let the click's awaits (fetch, the reads, the finally) all settle.
   const settle = async () => {
      for (let i = 0; i < 10; i++) await tick()
   }

   // mount() resets the module registry, so the model the picker's api.ts
   // writes is the instance imported AFTER it — not a static import here.
   let model: typeof import("./model")

   beforeEach(() => {
      calls.length = 0
      answer = async () => sse([frame("done", { status: "ok" })]).res
      vi.stubGlobal("fetch", (url: string, init: Init) => {
         calls.push({ url, init })
         return answer(url, init)
      })
   })
   afterEach(() => {
      vi.unstubAllGlobals()
   })

   const openCard = async (over: Partial<Feed> = {}) => {
      const f = feed({ id: 5, title: "Feed5", url: "http://example.com/rss", ...over })
      data.db.feeds = { 5: f }
      data.groupFeedsByTag.mockReturnValue({ tagged: new Map(), sortedTags: [], untagged: [f] })
      const picker = await mount()
      model = await import("./model")
      model.sessionExpired.set(false)
      picker.open()
      $(".srr-picker-info").click()
      $('.srr-picker-filter a[data-value="5"]').dispatchEvent(click())
      return picker
   }
   const fetchBtn = () => $<HTMLButtonElement>(".srr-info-actions .srr-info-fetch")

   it("the feed card's actions row carries Edit feed… and no admin link", async () => {
      await openCard()
      const row = $(".srr-info-actions")
      expect(row.parentElement).toBe($(".srr-info-body")) // at the card's bottom, after the sections
      expect(row).toBe($(".srr-info-body").lastElementChild)
      expect($$(".srr-info-actions button").map((b) => b.textContent)).toEqual(["Fetch now", "Edit feed…"])
      expect($$(".srr-info-actions a")).toHaveLength(0) // admin.html is gone (design §4.4)
      expect($(".srr-info-edit").textContent).toBe("Edit feed…")
   })

   it("Edit feed… closes the card and calls editFeed(id)", async () => {
      await openCard()
      $(".srr-info-edit").click()
      expect($(".srr-info-dialog").classList.contains("srr-open")).toBe(false) // closed first: the editor stacks above the picker, not the card
      expect(feedEditor.editFeed).toHaveBeenCalledWith(5)
      expect(hooks.onSelect).not.toHaveBeenCalled()
   })

   it("feed id 0 edits feed 0 and fetches id=0", async () => {
      const f = feed({ id: 0, title: "Zero" })
      data.db.feeds = { 0: f }
      data.groupFeedsByTag.mockReturnValue({ tagged: new Map(), sortedTags: [], untagged: [f] })
      const picker = await mount()
      picker.open()
      $(".srr-picker-info").click()
      $('.srr-picker-filter a[data-value="0"]').dispatchEvent(click())
      fetchBtn().click()
      await settle()
      expect(calls[0].url).toMatch(/^\/api\/fetch\?id=0(&|$)/)
      $(".srr-info-edit").click()
      expect(feedEditor.editFeed).toHaveBeenCalledWith(0)
   })

   it("the store card acts (Fetch all, Maintenance…); the tag and watch cards have no actions row", async () => {
      const a = feed({ id: 1, title: "A", tag: "news" })
      data.db.feeds = { 1: a }
      data.groupFeedsByTag.mockReturnValue({ tagged: new Map([["news", [a]]]), sortedTags: ["news"], untagged: [] })
      data.watchRules.mockReturnValue({ hot: rule() })
      const picker = await mount()
      picker.open()
      $(".srr-picker-info").click()
      $('.srr-picker-filter a[data-value=""]').dispatchEvent(click())
      expect($(".srr-info-title").textContent).toBe("All feeds")
      expect($$(".srr-info-actions button").map((b) => b.textContent)).toEqual(["Fetch all", "Maintenance…"])
      expect($(".srr-info-actions")).toBe($(".srr-info-body").lastElementChild)
      expect($$(".srr-info-fetch")).toHaveLength(0) // no per-feed Fetch now on the store card
      $(".srr-info-close").click()
      $(".srr-picker-filter .srr-tag-header").dispatchEvent(click())
      expect($(".srr-info-title").textContent).toBe("news")
      expect($$(".srr-info-actions")).toHaveLength(0)
      $(".srr-info-close").click()
      $('.srr-picker-filter a[data-value="w:hot"]').dispatchEvent(click())
      expect($(".srr-info-title").textContent).toBe("hot")
      expect($$(".srr-info-actions")).toHaveLength(0)
   })

   it("Fetch now streams the feed's result into the Health rows and asks for a refresh once", async () => {
      const held = sse([frame("feed", { id: 5, title: "Feed5", new: 2 }), frame("done", { status: "ok" })], true)
      answer = async () => held.res
      await openCard({ last_ok: 0, last_new: 0 })
      expect(infoRows().get("Last fetched")).toBe("Never")
      const btn = fetchBtn()
      btn.click()
      expect(btn.disabled).toBe(true)
      expect(btn.textContent).toBe("Fetching…")
      await settle()
      expect(calls).toHaveLength(1)
      expect(calls[0].url).toMatch(/^\/api\/fetch\?id=5(&|$)/)
      expect(calls[0].init.method).toBe("POST")
      // The frames are in: the rows moved while the stream is still open.
      const now = Math.floor(Date.now() / 1000)
      const rows = infoRows()
      const chip = $(".srr-info-health")
      expect(chip.textContent).toBe("Healthy")
      expect(chip.dataset.grade).toBeUndefined()
      const lastFetched = rows.get("Last fetched")!
      expect(lastFetched.startsWith("D")).toBe(true)
      expect(Math.abs(Number(/^D(\d+)/.exec(lastFetched)![1]) - now)).toBeLessThanOrEqual(2)
      expect(rows.get("Last new article")!.startsWith("D")).toBe(true)
      expect($(".srr-info-new").textContent).toBe("2 new articles")
      // The refresh waits for the stream's END, not the done frame: a body that
      // dies after `done` would otherwise be refreshed twice, one before it
      // never at all.
      expect(refresh.requestRefresh).not.toHaveBeenCalled()
      expect(btn.disabled).toBe(true)
      held.end()
      await settle()
      expect(btn.disabled).toBe(false)
      expect(btn.textContent).toBe("Fetch now")
      expect(refresh.requestRefresh).toHaveBeenCalledTimes(1)
      // The card's DOM moved; the resident state did not.
      expect(data.db.feeds[5].last_ok).toBe(0)
   })

   it("one new article reads singular, and a quiet fetch adds no line", async () => {
      answer = async () => sse([frame("feed", { id: 5, title: "Feed5", new: 1 }), frame("done", { status: "ok" })]).res
      await openCard()
      fetchBtn().click()
      await settle()
      expect($(".srr-info-new").textContent).toBe("1 new article")
      expect(infoRows().get("Last new article")!.startsWith("D")).toBe(true)

      answer = async () => sse([frame("feed", { id: 5, title: "Feed5", new: 0 }), frame("done", { status: "ok" })]).res
      await openCard({ last_new: 0 })
      fetchBtn().click()
      await settle()
      expect($$(".srr-info-new")).toHaveLength(0)
      expect(infoRows().get("Last new article")).toBe("—") // untouched when nothing is new
   })

   it("a frame for another feed leaves the card alone", async () => {
      answer = async () => sse([frame("feed", { id: 7, title: "Other", new: 9 }), frame("done", { status: "ok" })]).res
      await openCard()
      fetchBtn().click()
      await settle()
      expect(infoRows().get("Last fetched")).toBe("Never")
      expect($$(".srr-info-new")).toHaveLength(0)
      expect(refresh.requestRefresh).toHaveBeenCalledTimes(1)
   })

   it("an error frame lands in the card's error box with its text and bumps Failed attempts", async () => {
      // A failed feed fetch: its feed frame carries the error, and the cycle
      // ends with an in-band error frame naming it (serve_fetch.go).
      answer = async () =>
         sse([
            frame("feed", { id: 5, title: "Feed5", error: "boom: 503", new: 0 }),
            frame("error", { error: "boom: 503" }),
         ]).res
      await openCard({ fail_streak: 2 })
      expect($$(".srr-info-error")).toHaveLength(0)
      fetchBtn().click()
      await settle()
      expect($(".srr-info-error").textContent).toBe("boom: 503")
      expect($$(".srr-info-error")).toHaveLength(1) // the error frame reuses the box
      expect(infoRows().get("Failed attempts")).toBe("3")
      const chip = $(".srr-info-health")
      expect(chip.textContent).toBe("Error")
      expect(chip.dataset.grade).toBe("crit")
      expect(infoRows().get("Last fetched")).toBe("Never") // a failure is not a fetch
      expect(refresh.requestRefresh).toHaveBeenCalledTimes(1) // on error, once
      expect(fetchBtn().disabled).toBe(false)
      expect(fetchBtn().textContent).toBe("Fetch now")
   })

   it("a first failure creates the Failed attempts row; a later success clears it and the box", async () => {
      answer = async () =>
         sse([frame("feed", { id: 5, title: "Feed5", error: "boom", new: 0 }), frame("error", { error: "boom" })]).res
      await openCard()
      expect(infoRows().has("Failed attempts")).toBe(false)
      fetchBtn().click()
      await settle()
      expect(infoRows().get("Failed attempts")).toBe("1")
      answer = async () => sse([frame("feed", { id: 5, title: "Feed5", new: 0 }), frame("done", { status: "ok" })]).res
      fetchBtn().click()
      await settle()
      expect(infoRows().has("Failed attempts")).toBe(false)
      expect($$(".srr-info-error")).toHaveLength(0)
      expect($(".srr-info-health").textContent).toBe("Healthy")
   })

   it("a pre-stream 409 shows its message and re-enables the button", async () => {
      answer = async () =>
         new Response(JSON.stringify({ error: "store busy: the fetch loop holds the lock" }), {
            status: 409,
            headers: { "Content-Type": "application/json" },
         })
      await openCard()
      const btn = fetchBtn()
      btn.click()
      expect(btn.textContent).toBe("Fetching…")
      await settle()
      expect($(".srr-info-error").textContent).toBe("store busy: the fetch loop holds the lock")
      expect(btn.disabled).toBe(false)
      expect(btn.textContent).toBe("Fetch now")
      expect(refresh.requestRefresh).not.toHaveBeenCalled()
      expect(model.sessionExpired()).toBe(false)
      expect($(".srr-info-dialog").classList.contains("srr-open")).toBe(true) // the card stays usable
   })

   it("a login redirect before the stream raises the session prompt and re-enables the button", async () => {
      answer = async () => {
         const r = new Response("<html>login</html>", { status: 200, headers: { "Content-Type": "text/html" } })
         Object.defineProperty(r, "redirected", { value: true })
         return r
      }
      await openCard()
      const btn = fetchBtn()
      btn.click()
      await settle()
      expect(model.sessionExpired()).toBe(true) // api.ts set it, the one writer
      expect(btn.disabled).toBe(false)
      expect(btn.textContent).toBe("Fetch now")
      expect($$(".srr-info-error")).toHaveLength(0) // the prompt is the model's, not the card's
      expect(refresh.requestRefresh).not.toHaveBeenCalled()
   })

   it("closing the card mid-stream aborts the request", async () => {
      answer = async (_u, init) => sse([frame("feed", { id: 5, title: "Feed5", new: 1 })], true, init.signal).res
      await openCard()
      fetchBtn().click()
      await settle()
      const signal = calls[0].init.signal
      expect(signal.aborted).toBe(false)
      expect($(".srr-info-new").textContent).toBe("1 new article")
      $(".srr-info-close").click()
      expect(signal.aborted).toBe(true)
      await settle()
      expect(refresh.requestRefresh).not.toHaveBeenCalled() // the stream never reached done
      expect($(".srr-info-body").childElementCount).toBe(0) // nothing was painted into the closed card
   })

   it("a transport failure during the stream shows the error and re-enables the button", async () => {
      let ctl!: ReadableStreamDefaultController<Uint8Array>
      answer = async () =>
         new Response(
            new ReadableStream<Uint8Array>({
               start(c) {
                  ctl = c
               },
            }),
            { status: 200, headers: { "Content-Type": "text/event-stream" } },
         )
      await openCard()
      const btn = fetchBtn()
      btn.click()
      await settle()
      ctl.error(new TypeError("network error"))
      await settle()
      expect($(".srr-info-error").textContent).toContain("network error")
      expect(btn.disabled).toBe(false)
      expect(btn.textContent).toBe("Fetch now")
      // The stream had opened: feeds may have been committed before it died, so
      // the refresh is still asked for, once.
      expect(refresh.requestRefresh).toHaveBeenCalledTimes(1)
   })

   it("a stream that ends without a done frame still asks for one refresh", async () => {
      answer = async () => sse([frame("feed", { id: 5, title: "Feed5", new: 1 })]).res
      await openCard()
      fetchBtn().click()
      await settle()
      expect($(".srr-info-new").textContent).toBe("1 new article")
      expect(refresh.requestRefresh).toHaveBeenCalledTimes(1)
   })

   it("a second fetch on the same card clears the last run's new-articles line", async () => {
      let n = 0
      answer = async () =>
         sse([frame("feed", { id: 5, title: "Feed5", new: n++ === 0 ? 2 : 0 }), frame("done", { status: "ok" })]).res
      await openCard()
      fetchBtn().click()
      await settle()
      expect($(".srr-info-new").textContent).toBe("2 new articles")
      fetchBtn().click()
      await settle()
      expect($$(".srr-info-new")).toHaveLength(0) // a quiet run stands on its own
      expect(refresh.requestRefresh).toHaveBeenCalledTimes(2)
   })
})

// The info dialog on dropdown.ts's shared modal shell (openInfoDialog):
// capture-phase Escape/Tab trap, backdrop-vs-card mousedown, focus restore, and
// no-stacking on a second open.
describe("info dialog modal shell", () => {
   const openFeedInfo = async (over: Partial<Feed> = {}) => {
      const f = feed({
         id: 5,
         title: "Feed5",
         url: "http://example.com/rss",
         ...over,
      })
      data.db.feeds = { 5: f }
      data.groupFeedsByTag.mockReturnValue({
         tagged: new Map(),
         sortedTags: [],
         untagged: [f],
      })
      const picker = await mount()
      picker.open()
      $(".srr-picker-info").click() // stats mode: a row tap opens the card
      const btn = $('.srr-picker-filter a[data-value="5"]')
      btn.focus() // so openInfoDialog captures it as the focus-restore target
      btn.dispatchEvent(click())
      return { picker, btn }
   }

   it("info dialog closes on Escape and restores focus", async () => {
      const { btn } = await openFeedInfo()
      expect($(".srr-info-dialog").classList.contains("srr-open")).toBe(true)
      key($(".srr-info-close"), "Escape")
      expect($(".srr-info-dialog").classList.contains("srr-open")).toBe(false)
      expect(document.activeElement).toBe(btn)
   })

   it("info dialog traps Tab — last wraps to first, Shift+Tab first wraps to last", async () => {
      await openFeedInfo()
      // Focusables in DOM order: the ✕ close button, the Source URL link, then
      // the actions row's Fetch now button and its "Edit feed…" button, the last.
      const closeBtn = $(".srr-info-close")
      const edit = $(".srr-info-edit")
      edit.focus()
      key(edit, "Tab") // forward from the last → wraps to the first
      expect(document.activeElement).toBe(closeBtn)
      closeBtn.focus()
      key(closeBtn, "Tab", true) // Shift+Tab from the first → wraps to the last
      expect(document.activeElement).toBe(edit)
   })

   it("info dialog closes on a backdrop mousedown but not a card mousedown", async () => {
      await openFeedInfo()
      const dialog = $(".srr-info-dialog")
      $(".srr-info-card").dispatchEvent(md()) // inside the card → stays open
      expect(dialog.classList.contains("srr-open")).toBe(true)
      dialog.dispatchEvent(md()) // on the backdrop itself → closes
      expect(dialog.classList.contains("srr-open")).toBe(false)
   })

   it("info dialog does not stack — a second stats-mode tap replaces the first", async () => {
      const f5 = feed({ id: 5, title: "Feed5" })
      const f6 = feed({ id: 6, title: "Feed6" })
      data.db.feeds = { 5: f5, 6: f6 }
      data.groupFeedsByTag.mockReturnValue({
         tagged: new Map(),
         sortedTags: [],
         untagged: [f5, f6],
      })
      const picker = await mount()
      picker.open()
      $(".srr-picker-info").click()
      $('.srr-picker-filter a[data-value="5"]').dispatchEvent(click())
      $('.srr-picker-filter a[data-value="6"]').dispatchEvent(click())
      expect($$(".srr-info-dialog.srr-open")).toHaveLength(1) // exactly one open
      expect($(".srr-info-title").textContent).toBe("Feed6") // the second took over
   })
})

describe("renderStatus (the settings menu's footer)", () => {
   // renderStatus fills a caller-owned node — app.ts builds the footer div per
   // menu open and hands it to showContextMenu.
   let box: HTMLElement
   const render = async () => {
      const picker = await mount()
      box = document.createElement("div")
      picker.renderStatus(box)
      return picker
   }
   const flagText = () => [...box.querySelectorAll(".srr-status-flag")].map((f) => f.textContent)

   it("shows the freshness line relative-only when healthy (no flag, no absolute date)", async () => {
      data.lastFetchedAt.mockReturnValue(100)
      await render()
      // Relative time only — the absolute date would crowd a menu footer.
      expect(box.querySelector(".srr-status-fresh")!.textContent).toBe("Updated ago100")
      expect(box.textContent).not.toContain("D100")
      expect(flagText()).toHaveLength(0)
   })

   it("flags a stale fetch in user-facing terms (no 'backend')", async () => {
      data.lastFetchedAt.mockReturnValue(100)
      ;(isStale as ReturnType<typeof vi.fn>).mockReturnValue(true)
      await render()
      expect(flagText()).toContain("Feed updates may have paused")
      expect(box.textContent).not.toContain("backend")
   })

   it("has none of the static engine's rows: no search-index, optimizing or sync line (spec §5.2)", async () => {
      data.lastFetchedAt.mockReturnValue(100)
      await render()
      expect([...box.children].map((c) => c.className)).toEqual(["srr-status-fresh", "srr-status-version"])
      for (const gone of ["Search unavailable", "Optimizing", "Sync"]) expect(box.textContent).not.toContain(gone)
   })

   it("renderStatus surfaces a refresh failure", async () => {
      data.lastFetchedAt.mockReturnValue(100)
      refresh.lastRefreshError.mockReturnValue("HTTP 500")
      await render()
      expect(flagText()).toContain("Refresh failed — HTTP 500")
   })

   it("always shows the build version, under drr's name, even before anything is fetched", async () => {
      // DRR_VERSION is a build-time define; vitest.shared.ts pins it to "test".
      data.lastFetchedAt.mockReturnValue(0)
      await render()
      expect(box.querySelector(".srr-status-version")!.textContent).toBe("drr test")
      // …and it is the ONLY status content on an empty store.
      expect(box.textContent).toBe("drr test")
   })
})

// RDR9 — type-to-filter. The query narrows the rows ALREADY in the DOM (a
// visibility pass), so the unread badges survive it; matching folds through
// search.ts's `fold`, the same normalizer the article index uses.
describe("type-to-filter (RDR9)", () => {
   const type = (v: string) => {
      const input = $<HTMLInputElement>(".srr-picker-search-input")
      input.value = v
      input.dispatchEvent(new Event("input", { bubbles: true }))
   }
   // Every row token still on screen: a row is out either by its own hide class
   // or by the group's (a tag group drops as a whole when nothing under it
   // matches), so this walks ancestors rather than the row's own classList.
   const visible = () =>
      $$(".srr-picker-filter a[data-value]")
         .filter((a) => a.closest(".srr-qhidden") === null)
         .map((a) => a.dataset.value)

   const threeFeeds = () =>
      data.groupFeedsByTag.mockReturnValue({
         tagged: new Map([["news", [feed({ id: 1, title: "Le Monde", tag: "news" })]]]),
         sortedTags: ["news"],
         untagged: [feed({ id: 2, title: "Ámbito Financiero" }), feed({ id: 3, title: "Hacker News" })],
      })

   it("narrows feeds by folded substring and restores the full list when cleared", async () => {
      threeFeeds()
      const picker = await mount()
      picker.open()
      expect(visible()).toEqual(["", "news", "1", "2", "3"])
      // Diacritic-insensitive, case-insensitive — the search fold, not a
      // hand-rolled toLowerCase.
      type("ambito")
      expect(visible()).toEqual(["2"])
      type("")
      expect(visible()).toEqual(["", "news", "1", "2", "3"])
   })

   it("filters the scope chips too, and a tag header match shows (and expands) its whole group", async () => {
      threeFeeds()
      nav.savedCount.mockReturnValue(2) // so ★ Saved renders beside [ALL]
      const picker = await mount()
      picker.open()
      // "saved" hits the ★ Saved chip alone — [ALL] and every feed drop out.
      type("saved")
      expect(visible()).toEqual(["~saved"])
      // A tag header match carries its members, and the group is force-expanded
      // so the query doesn't answer with a collapsed (empty-looking) group.
      type("news")
      expect(visible()).toEqual(["news", "1", "3"]) // the tag + its member, and "Hacker News"
      expect($(".srr-picker-filter .srr-tag-group").classList.contains("srr-qexpand")).toBe(true)
   })

   it("keeps the unread badges through a keystroke (narrowing never re-renders)", async () => {
      threeFeeds()
      seedUnread({ 1: 3, 2: 5, 3: 0 })
      const picker = await mount()
      picker.open()
      data.groupFeedsByTag.mockClear()
      type("ambito")
      // Same node, same badge — and no rebuild was asked for.
      expect($<HTMLElement>('.srr-picker-filter a[data-value="2"]').querySelector(".srr-unread")!.textContent).toBe(
         "×5",
      )
      expect(data.groupFeedsByTag).not.toHaveBeenCalled()
   })

   it("never matches a row by its badge: a number finds no feed whose count it is", async () => {
      threeFeeds()
      seedUnread({ 2: 5 })
      const picker = await mount()
      picker.open()
      type("5")
      expect(visible()).toEqual([])
   })

   it("counts only rows the mode shows: a query that matches only fully-read rows says nothing matches", async () => {
      threeFeeds()
      nav.isUnreadOnly.mockReturnValue(true)
      seedUnread({ 1: 1, 2: 0, 3: 0 }, { news: [1] })
      const picker = await mount()
      picker.open() // the badges, and the rows they hide, land with the render
      type("ambito")
      expect($(".srr-picker-empty").hidden).toBe(false)
   })

   it("says so when nothing matches, and stops saying it once the query clears", async () => {
      threeFeeds()
      const picker = await mount()
      picker.open()
      expect($(".srr-picker-empty").hidden).toBe(true)
      type("zzz")
      expect(visible()).toEqual([])
      expect($(".srr-picker-empty").hidden).toBe(false)
      expect($(".srr-picker-empty").textContent).toContain("zzz")
      type("le")
      expect($(".srr-picker-empty").hidden).toBe(true)
   })

   it("Escape clears a non-empty query and keeps the overlay; a second Escape reaches app.ts", async () => {
      threeFeeds()
      const picker = await mount()
      picker.open()
      // app.ts's global handler is a document listener that stands down for a
      // defaultPrevented key — the picker claiming the Escape IS "handled, don't close".
      const claimed: boolean[] = []
      const global = (e: KeyboardEvent) => claimed.push(e.defaultPrevented)
      document.addEventListener("keydown", global)
      try {
         type("ambito")
         key($(".srr-picker-search-input"), "Escape")
         expect($<HTMLInputElement>(".srr-picker-search-input").value).toBe("")
         expect(visible()).toEqual(["", "news", "1", "2", "3"])
         expect(claimed).toEqual([true]) // the overlay stays open
         expect(picker.isOpen()).toBe(true)
         // Query already empty → not ours; app.ts sees it and closes the overlay.
         key($(".srr-picker-search-input"), "Escape")
         expect(claimed).toEqual([true, false])
      } finally {
         document.removeEventListener("keydown", global)
      }
   })

   it("a fresh open comes up unfiltered (a narrowed panel would read as missing feeds)", async () => {
      threeFeeds()
      const picker = await mount()
      picker.open()
      type("ambito")
      picker.close()
      picker.open()
      expect($<HTMLInputElement>(".srr-picker-search-input").value).toBe("")
      expect(visible()).toEqual(["", "news", "1", "2", "3"])
   })

   it("re-applies the live query to rows a re-render rebuilt", async () => {
      threeFeeds()
      const picker = await mount()
      picker.open()
      type("ambito")
      picker.render() // e.g. the Show-read flip, a favorite mark or a count change
      expect(visible()).toEqual(["2"])
   })
})

describe("scroll memory (RDR9)", () => {
   const rows = (extra: Feed[] = []) =>
      data.groupFeedsByTag.mockReturnValue({
         tagged: new Map(),
         sortedTags: [],
         untagged: [feed({ id: 1, title: "A" }), feed({ id: 2, title: "B" }), ...extra],
      })
   const el = () => $(".srr-picker")

   it("restores the last offset when the row set is unchanged", async () => {
      rows()
      const picker = await mount()
      picker.open()
      expect(el().scrollTop).toBe(0) // nothing remembered yet → land at top
      el().scrollTop = 120
      picker.close()
      picker.open()
      expect(el().scrollTop).toBe(120)
   })

   it("lands at the top when the row set changed under it", async () => {
      rows()
      const picker = await mount()
      picker.open()
      el().scrollTop = 120
      picker.close()
      rows([feed({ id: 3, title: "C" })]) // a store refresh added a feed
      picker.open()
      expect(el().scrollTop).toBe(0)
   })

   it("lands at the top when a Show-read flip changed which rows apply", async () => {
      rows()
      nav.isUnreadOnly.mockReturnValue(false)
      const picker = await mount()
      picker.open()
      el().scrollTop = 120
      picker.close()
      nav.isUnreadOnly.mockReturnValue(true)
      picker.open()
      expect(el().scrollTop).toBe(0)
   })

   it("never remembers an offset measured through a query", async () => {
      rows()
      const picker = await mount()
      picker.open()
      el().scrollTop = 120
      const input = $<HTMLInputElement>(".srr-picker-search-input")
      input.value = "a"
      input.dispatchEvent(new Event("input", { bubbles: true }))
      expect(el().scrollTop).toBe(0) // narrowing parks you at the top …
      el().scrollTop = 40 // … and this offset is into the NARROWED list
      picker.close()
      picker.open()
      expect(el().scrollTop).toBe(0)
   })
})

// RDR9 — the ★ Favorites lane above the tag groups, marked through a third
// header row-mode (the same idiom the per-row ⓘ buttons were replaced by).
describe("favorites lane (RDR9)", () => {
   const FAV_KEY = "srr-favorites" // keys.ts FAVORITES_KEY: the home store's spelling (RDR-17)
   const twoFeeds = () =>
      data.groupFeedsByTag.mockReturnValue({
         tagged: new Map([["news", [feed({ id: 1, title: "A", tag: "news" })]]]),
         sortedTags: ["news"],
         untagged: [feed({ id: 2, title: "B" })],
      })
   const favMode = () => $(".srr-picker-fav").click()
   const laneValues = () =>
      $$(".srr-picker-filter .srr-fav-group a[data-value]").map((a) => (a as HTMLElement).dataset.value)

   it("marks a feed in favorites mode, persists it, and renders the lane above the tags", async () => {
      twoFeeds()
      const picker = await mount()
      picker.open()
      expect($(".srr-picker-filter").querySelector(".srr-fav-group")).toBeNull()
      favMode()
      $('.srr-picker-filter a[data-value="2"]').dispatchEvent(click())
      expect(hooks.onSelect).not.toHaveBeenCalled() // marking is not picking
      expect($(".srr-info-dialog").classList.contains("srr-open")).toBe(false)
      expect(JSON.parse(localStorage.getItem(FAV_KEY)!)).toEqual([2])
      expect(laneValues()).toEqual(["2"])
      // The lane is the FIRST group in the panel, above the tag groups …
      const groups = $$(".srr-picker-filter .srr-tag-group")
      expect(groups[0].classList.contains("srr-fav-group")).toBe(true)
      // … and the feed keeps its normal row too (a favorite is a shortcut, not
      // a re-filing), so it renders twice.
      expect($$('.srr-picker-filter a[data-value="2"]')).toHaveLength(2)
      // Tapping it again in favorites mode un-marks it.
      $('.srr-picker-filter .srr-fav-group a[data-value="2"]').dispatchEvent(click())
      expect(JSON.parse(localStorage.getItem(FAV_KEY)!)).toEqual([])
      expect($(".srr-picker-filter").querySelector(".srr-fav-group")).toBeNull()
   })

   it("round-trips a stored lane on a fresh mount, dropping ids the store no longer has", async () => {
      localStorage.setItem(FAV_KEY, JSON.stringify([2, 99]))
      twoFeeds()
      const picker = await mount()
      picker.open()
      expect(laneValues()).toEqual(["2"]) // 99 is gone from the store — not rendered
      expect($$('.srr-picker-filter a[data-fav="1"]')).toHaveLength(2) // both copies wear the mark
   })

   it("survives a corrupt stored value instead of breaking the panel", async () => {
      localStorage.setItem(FAV_KEY, "{not json")
      twoFeeds()
      const picker = await mount()
      picker.open()
      expect($(".srr-picker-filter").querySelector(".srr-fav-group")).toBeNull()
      expect($$(".srr-picker-filter a[data-value]").length).toBeGreaterThan(0)
   })

   it("counts a favorite ONCE in [ALL] though its row renders twice; the lane header sums its members", async () => {
      localStorage.setItem(FAV_KEY, JSON.stringify([1]))
      twoFeeds()
      seedUnread({ 1: 3, 2: 4 }, { news: [1] })
      const picker = await mount()
      picker.open()
      expect($('.srr-picker-filter a[data-value=""]').querySelector(".srr-unread")!.textContent).toBe("×7")
      // Both copies of the favorite still carry their own badge.
      expect($$('.srr-picker-filter a[data-value="1"] .srr-unread').map((e) => e.textContent)).toEqual(["×3", "×3"])
      // The ★ Favorites header is not a tag: its badge is the sum over the lane.
      expect($(".srr-picker-filter .srr-fav-header").querySelector(".srr-unread")!.textContent).toBe("×3")
   })

   it("is inert on rows that have no favorite — tags and the scope chips", async () => {
      twoFeeds()
      nav.savedCount.mockReturnValue(1)
      const picker = await mount()
      picker.open()
      favMode()
      $(".srr-picker-filter .srr-tag-header").dispatchEvent(click())
      $('.srr-picker-filter a[data-value=""]').dispatchEvent(click())
      $('.srr-picker-filter a[data-value="~saved"]').dispatchEvent(click())
      expect(localStorage.getItem(FAV_KEY)).toBeNull()
      expect(hooks.onSelect).not.toHaveBeenCalled()
   })

   it("the two row modes are mutually exclusive and open() resets both", async () => {
      twoFeeds()
      const picker = await mount()
      picker.open()
      favMode()
      expect($(".srr-picker-fav").getAttribute("aria-pressed")).toBe("true")
      expect($(".srr-picker").classList.contains("srr-picker-favmode")).toBe(true)
      $(".srr-picker-info").click() // entering Info leaves favorites mode
      expect($(".srr-picker-fav").getAttribute("aria-pressed")).toBe("false")
      expect($(".srr-picker-info").getAttribute("aria-pressed")).toBe("true")
      favMode()
      picker.close()
      picker.open()
      expect($(".srr-picker-fav").getAttribute("aria-pressed")).toBe("false")
      expect($(".srr-picker").classList.contains("srr-picker-favmode")).toBe(false)
   })
})

// The keyword-watchlist lanes. In drr a rule is an ordered lane (RDR-22): its
// badge is its UNREAD hits — applied counts only (spec §4.4) — and its card
// reads the state's total and since.
describe("the Watch group (keyword-watchlist lanes)", () => {
   it("renders nothing when the store lists no rules", async () => {
      const picker = await mount()
      picker.open()
      expect($$(".srr-watch-group")).toHaveLength(0)
   })

   it("lists one row per rule, sorted, picked like any lane, badged with its unread hits", async () => {
      data.watchRules.mockReturnValue({
         hot: rule({ total: 5, unread: 3 }),
         cve: rule({ total: 2 }),
      })
      nav.watchUnread.mockImplementation((r: string) => (r === "hot" ? 3 : 0))
      const picker = await mount()
      picker.open()
      expect($(".srr-watch-header").textContent).toContain("Watch")
      const rows = $$<HTMLAnchorElement>(".srr-watch-group [data-value]")
      expect(rows.map((r) => r.dataset.value)).toEqual(["w:cve", "w:hot"])
      expect(rows[1].querySelector(".srr-unread")!.textContent).toBe("×3") // unread, not the 5 matches
      expect(rows[0].querySelector(".srr-unread")).toBeNull() // 2 matches, none unread
      rows[1].dispatchEvent(click())
      expect(hooks.onSelect).toHaveBeenCalledWith("w:hot")
   })

   it("marks the active rule, and unread-only never hides a rule row, however read", async () => {
      data.watchRules.mockReturnValue({ hot: rule({ total: 4 }) })
      nav.getCurrentFilterKey.mockReturnValue("w:hot")
      nav.isUnreadOnly.mockReturnValue(true)
      const picker = await mount()
      picker.open()
      const row = $<HTMLAnchorElement>(".srr-watch-group [data-value='w:hot']")
      expect(row.classList.contains("srr-active")).toBe(true)
      expect(row.classList.contains("srr-hidden")).toBe(false)
      // Not the active lane either: still listed.
      nav.getCurrentFilterKey.mockReturnValue("")
      picker.render()
      expect($(".srr-watch-group [data-value='w:hot']").classList.contains("srr-hidden")).toBe(false)
   })

   it("in Info mode a rule row opens its card: coverage from `since` to now, and its total matches", async () => {
      data.watchRules.mockReturnValue({
         hot: rule({ total: 5, unread: 3, since: 1000 }),
      })
      const picker = await mount()
      picker.open()
      $(".srr-picker-info").click()
      $(".srr-watch-group [data-value='w:hot']").dispatchEvent(click())
      expect($(".srr-info-title").textContent).toBe("hot")
      const rows = infoRows()
      expect(rows.get("Rule")).toBe("hot")
      expect(rows.get("Coverage")).toBe("D1000 – now") // formatDate(since), no card load
      expect(rows.get("Matches")).toBe("5") // total, not the 3 unread
   })

   it("a rule with no recorded since reads its coverage as unknown", async () => {
      data.watchRules.mockReturnValue({ hot: rule({ total: 1, since: 0 }) })
      const picker = await mount()
      picker.open()
      $(".srr-picker-info").click()
      $(".srr-watch-group [data-value='w:hot']").dispatchEvent(click())
      expect(infoRows().get("Coverage")).toBe("—")
   })
})

describe("manage mode and the store card (admin-integration design §4.1)", () => {
   const manageOn = () => $(".srr-picker-manage").click()
   const tick = () => new Promise((r) => setTimeout(r, 0))
   const settle = async () => {
      for (let i = 0; i < 10; i++) await tick()
   }

   // One tagged feed, one untagged, something saved: every row kind on the panel.
   const mountRows = async () => {
      const a = feed({ id: 1, title: "A", tag: "news" })
      const z = feed({ id: 0, title: "Zero" })
      data.db.feeds = { 1: a, 0: z }
      data.groupFeedsByTag.mockReturnValue({ tagged: new Map([["news", [a]]]), sortedTags: ["news"], untagged: [z] })
      nav.savedCount.mockReturnValue(1)
      const picker = await mount()
      picker.open()
      return picker
   }

   it("the Manage toggle tracks aria-pressed, reveals Add feed…, and open() resets it off", async () => {
      const picker = await mountRows()
      const add = $<HTMLButtonElement>(".srr-picker-add")
      expect($(".srr-picker-manage").getAttribute("aria-pressed")).toBe("false")
      expect(add.hidden).toBe(true)
      manageOn()
      expect($(".srr-picker-manage").getAttribute("aria-pressed")).toBe("true")
      expect($(".srr-picker").classList.contains("srr-picker-managemode")).toBe(true)
      expect(add.hidden).toBe(false)
      manageOn() // second click toggles back off
      expect($(".srr-picker-manage").getAttribute("aria-pressed")).toBe("false")
      expect(add.hidden).toBe(true)
      manageOn()
      picker.close()
      picker.open() // a fresh open always starts in picking mode
      expect($(".srr-picker-manage").getAttribute("aria-pressed")).toBe("false")
      expect($(".srr-picker").classList.contains("srr-picker-managemode")).toBe(false)
      expect(add.hidden).toBe(true)
   })

   it("openManage() opens the panel with Manage already pressed; the next open() is picking again", async () => {
      const picker = await mountRows()
      picker.close()
      picker.openManage()
      expect(picker.isOpen()).toBe(true)
      expect($(".srr-picker-manage").getAttribute("aria-pressed")).toBe("true")
      expect($(".srr-picker").classList.contains("srr-picker-managemode")).toBe(true)
      expect($<HTMLButtonElement>(".srr-picker-add").hidden).toBe(false)
      picker.close()
      picker.open()
      expect($(".srr-picker-manage").getAttribute("aria-pressed")).toBe("false")
   })

   it("the row modes are mutually exclusive: Manage leaves Info and ★, and they leave it", async () => {
      await mountRows()
      $(".srr-picker-info").click()
      manageOn()
      expect($(".srr-picker-info").getAttribute("aria-pressed")).toBe("false")
      expect($(".srr-picker-manage").getAttribute("aria-pressed")).toBe("true")
      expect($(".srr-picker").classList.contains("srr-picker-statsmode")).toBe(false)
      $(".srr-picker-fav").click()
      expect($(".srr-picker-manage").getAttribute("aria-pressed")).toBe("false")
      expect($(".srr-picker").classList.contains("srr-picker-managemode")).toBe(false)
      expect($<HTMLButtonElement>(".srr-picker-add").hidden).toBe(true)
   })

   it("in manage mode a feed row tap calls editFeed, not onSelect — feed 0 included", async () => {
      await mountRows()
      manageOn()
      $('.srr-picker-filter a[data-value="1"]').dispatchEvent(click())
      expect(feedEditor.editFeed).toHaveBeenCalledWith(1)
      $('.srr-picker-filter a[data-value="0"]').dispatchEvent(click())
      expect(feedEditor.editFeed).toHaveBeenCalledWith(0)
      expect(feedEditor.editFeed).toHaveBeenCalledTimes(2)
      expect(hooks.onSelect).not.toHaveBeenCalled()
      expect($(".srr-info-dialog").classList.contains("srr-open")).toBe(false) // no card either
   })

   it("in manage mode [ALL], ★ Saved and a tag header are inert", async () => {
      await mountRows()
      manageOn()
      $('.srr-picker-filter a[data-value=""]').dispatchEvent(click())
      $('.srr-picker-filter a[data-value="~saved"]').dispatchEvent(click())
      $(".srr-picker-filter .srr-tag-header").dispatchEvent(click())
      expect(feedEditor.editFeed).not.toHaveBeenCalled()
      expect(hooks.onSelect).not.toHaveBeenCalled()
      expect($(".srr-info-dialog").classList.contains("srr-open")).toBe(false)
   })

   it("Add feed… calls addFeed", async () => {
      await mountRows()
      manageOn()
      $(".srr-picker-add").click()
      expect(feedEditor.addFeed).toHaveBeenCalledTimes(1)
   })

   // The store card, opened from [ALL] in Info mode.
   const openStore = async (fetchedAt: number) => {
      data.lastFetchedAt.mockReturnValue(fetchedAt)
      const picker = await mountRows()
      $(".srr-picker-info").click()
      $('.srr-picker-filter a[data-value=""]').dispatchEvent(click())
      expect($(".srr-info-title").textContent).toBe("All feeds")
      return picker
   }
   const fetchAllBtn = () => $<HTMLButtonElement>(".srr-info-fetchall")

   it("the store card shows Last fetch and, past 6 h, the pulse alert with Fetch all", async () => {
      const t = Math.floor(Date.now() / 1000) - 7 * 3600
      await openStore(t)
      // The Store section comes first, then the rollup.
      expect($$(".srr-info-sec-title").map((h) => h.textContent)).toEqual(["Store", "Content", "Health"])
      expect(infoRows().get("Last fetch")).toBe(`D${t} (ago${t}) Stale`)
      expect($(".srr-info-health").dataset.grade).toBe("warn")
      expect($(".srr-info-error").textContent).toMatch(/^last fetch 7h ago — fetch loop may be down$/)
      expect(fetchAllBtn().textContent).toBe("Fetch all")
   })

   it("a fresh store card shows no alert; a never-fetched store with feeds is overdue", async () => {
      const t = Math.floor(Date.now() / 1000) - 60
      await openStore(t)
      expect(infoRows().get("Last fetch")).toBe(`D${t} (ago${t}) Fresh`)
      expect($(".srr-info-health").dataset.grade).toBeUndefined()
      expect($$(".srr-info-error")).toHaveLength(0)
      $(".srr-info-close").click()
      await openStore(0)
      expect(infoRows().get("Last fetch")).toBe("Never Overdue")
      expect($(".srr-info-health").dataset.grade).toBe("crit")
      expect($(".srr-info-error").textContent).toBe("store never fetched — fetch loop may be down")
   })

   it("Fetch all on the store card streams and the readout counts", async () => {
      let finish!: () => void
      const done = new Promise<void>((r) => (finish = r))
      let signal: AbortSignal | undefined
      manageFetch.fetchAll.mockImplementationOnce(async (hd, s) => {
         signal = s
         hd.onFeed?.({ id: 1, title: "A", new: 2 })
         hd.onFeed?.({ id: 0, title: "Zero", error: "boom", new: 0 })
         await done
         return { feeds: 2, failed: 1, fresh: 2, error: "" }
      })
      await openStore(Math.floor(Date.now() / 1000))
      const btn = fetchAllBtn()
      btn.click()
      await tick()
      expect(btn.textContent).toBe("Cancel") // the running cycle's one control
      expect($(".srr-info-new").textContent).toBe("Fetching… 2 feeds, 2 new")
      expect($(".srr-info-new").nextElementSibling).toBe($(".srr-info-actions")) // the readout sits above the row
      expect(signal?.aborted).toBe(false)
      finish()
      await settle()
      expect($(".srr-info-new").textContent).toBe("Fetched 2 feeds, 2 new, 1 failed")
      expect(btn.textContent).toBe("Fetch all")
      expect($$(".srr-info-error")).toHaveLength(0)
      expect(manageFetch.fetchAll).toHaveBeenCalledTimes(1)
   })

   it("Cancel while running aborts the cycle's signal and says so", async () => {
      manageFetch.fetchAll.mockImplementationOnce(async (hd, s) => {
         hd.onFeed?.({ id: 1, title: "A", new: 1 })
         await new Promise<void>((r) => s?.addEventListener("abort", () => r()))
         return { feeds: 1, failed: 0, fresh: 1, error: "cancelled" }
      })
      await openStore(Math.floor(Date.now() / 1000))
      const btn = fetchAllBtn()
      btn.click()
      await tick()
      expect(btn.textContent).toBe("Cancel")
      btn.click() // cancels; no second cycle starts
      await settle()
      expect(manageFetch.fetchAll).toHaveBeenCalledTimes(1)
      expect($(".srr-info-new").textContent).toBe("Cancelled after 1 feeds, 1 new")
      expect(btn.textContent).toBe("Fetch all")
   })

   it("a refused Fetch all (a cycle already running) shows the error in place and stays usable", async () => {
      manageFetch.fetchAll.mockRejectedValueOnce(new Error("a fetch is already running"))
      await openStore(Math.floor(Date.now() / 1000))
      fetchAllBtn().click()
      await settle()
      expect($(".srr-info-error").textContent).toBe("a fetch is already running")
      expect($$(".srr-info-new")).toHaveLength(0)
      expect(fetchAllBtn().textContent).toBe("Fetch all")
      expect($(".srr-info-dialog").classList.contains("srr-open")).toBe(true)
   })

   it("a cycle-level error rides the readout's result and an error box", async () => {
      manageFetch.fetchAll.mockResolvedValueOnce({ feeds: 3, failed: 0, fresh: 4, error: "the fetch failed" })
      await openStore(Math.floor(Date.now() / 1000))
      fetchAllBtn().click()
      await settle()
      expect($(".srr-info-new").textContent).toBe("Fetched 3 feeds, 4 new")
      expect($(".srr-info-error").textContent).toBe("the fetch failed")
   })

   it("closing the store card mid-cycle aborts it and paints nothing after", async () => {
      let signal: AbortSignal | undefined
      manageFetch.fetchAll.mockImplementationOnce(async (_hd, s) => {
         signal = s
         await new Promise<void>((r) => s?.addEventListener("abort", () => r()))
         return { feeds: 0, failed: 0, fresh: 0, error: "cancelled" }
      })
      await openStore(Math.floor(Date.now() / 1000))
      fetchAllBtn().click()
      await tick()
      expect(signal?.aborted).toBe(false)
      $(".srr-info-close").click()
      expect(signal?.aborted).toBe(true)
      await settle()
      expect($(".srr-info-body").childElementCount).toBe(0)
   })

   it("Maintenance… closes the card and opens the dialog", async () => {
      await openStore(Math.floor(Date.now() / 1000))
      $(".srr-info-maint").click()
      expect($(".srr-info-dialog").classList.contains("srr-open")).toBe(false)
      expect(maintenance.showMaintenanceDialog).toHaveBeenCalledTimes(1)
   })
})
