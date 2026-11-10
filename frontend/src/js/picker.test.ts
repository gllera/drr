import { readFileSync } from "node:fs"
import { dirname, join } from "node:path"
import { fileURLToPath } from "node:url"

import { describe, it, expect, vi, afterEach, beforeEach } from "vitest"
import type { Feed } from "./data"
import type { IWatchStateWire } from "./format.gen"

// picker.ts owns the feed picker, a bottom sheet over a scrim (D97) — its
// Filter face (feed / tag / rule rows) and its Manage face (every feed under
// captions, the store and tag cards) — and the renderStatus builder the
// settings menu borrows for its footer. It reads DOM refs inside setup(), so the skeleton is seeded first; the
// module holds per-instance state (focus restore, scroll memory), so each test
// gets a fresh instance via vi.resetModules() + dynamic import.
//
// Since 5i.1 every number it paints comes from the resident /api/state, read
// synchronously: the data facade's db/groupFeedsByTag/watchRules, and nav's
// read-state accessors (step-5 design §7.8), which already fold the outbox's
// queued marks into the applied counts. Nothing fills in later.
const data = vi.hoisted(() => ({
   // rprof: whether the state has a relevance profile (D189).
   db: { feeds: {} as Record<number, Feed>, rprof: false },
   groupFeedsByTag: vi.fn(() => ({
      tagged: new Map<string, Feed[]>(),
      sortedTags: [] as string[],
      untagged: [] as Feed[],
   })),
   lastFetchedAt: vi.fn(() => 0),
   // The keyword-watchlist roster, state.watch: "no rules" by default.
   watchRules: vi.fn<() => Record<string, IWatchStateWire>>(() => ({})),
   // The category tree, depth first (data.categories), and whether sorting has
   // an API key (the state's csort).
   categories: vi.fn<() => Array<{ id: number; name: string; depth: number }>>(() => []),
   categorySorting: vi.fn(() => true),
   categoryLabel: (id: number) => (id === -1 ? "No category" : `branch ${id}`),
}))
vi.mock("./data", () => data)

const nav = vi.hoisted(() => ({
   getCurrentFilterKey: vi.fn(() => ""),
   savedCount: vi.fn(() => 0),
   // The saved face's sources (D84): the saved lane's scope token ("" for the
   // plain queue) and a feed's saved count, this session's toggles included.
   savedScope: vi.fn(() => ""),
   savedCountOf: vi.fn<(feed: number) => number>(() => 0),
   switchTokens: vi.fn(),
   SAVED_TOKEN: "~saved",
   WATCH_PREFIX: "w:",
   CATEGORY_PREFIX: "c:",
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
   // Category mode (design §6.3): the device setting, and the badge of a lane
   // key (`c:<id>`, `c:none`).
   isCategoryMode: vi.fn(() => false),
   setCategoryMode: vi.fn<(on: boolean) => void>(),
   laneCount: vi.fn<(key: string) => number | null>(() => 0),
   // The effective relevance threshold, 0..3 (D189).
   minTier: vi.fn(() => 0),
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
   // The real body — feedGrade's age arithmetic is what these cases assert.
   ageSince: (unix: number) => Math.max(0, Math.floor(Date.now() / 1000) - unix),
}))
import { isStale } from "./fmt"

// picker.ts reads refresh.lastRefreshError() in renderStatus; the live content
// refresh itself is app.ts's wiring, so the status source is all picker needs.
// A vi.fn so a test can surface a failure string (default empty = healthy).
const refresh = vi.hoisted(() => ({ lastRefreshError: vi.fn(() => ""), requestRefresh: vi.fn() }))
vi.mock("./refresh", () => refresh)

// The management surfaces the picker opens (admin-integration design §4.6):
// the feed editor (the Manage face's feed row tap, "Add feed…") and the store
// and tag cards (its title, a tag caption). Mocked at the boundary: what the
// picker asks for is the assertion, the dialogs themselves are their own
// modules' tests (manage/feed-editor.test.ts, manage/group-card.test.ts).
const feedEditor = vi.hoisted(() => ({
   editFeed: vi.fn<(id: number) => Promise<void>>(async () => {}),
   addFeed: vi.fn<() => Promise<void>>(async () => {}),
}))
vi.mock("./manage/feed-editor", () => feedEditor)
const groupCard = vi.hoisted(() => ({
   openStoreCard: vi.fn(),
   openTagCard: vi.fn<(tag: string) => void>(),
}))
vi.mock("./manage/group-card", () => groupCard)

type Picker = typeof import("./picker")

// The sheet's skeleton (D97): the section is the scrim, the sheet its panel —
// the grip row (handle + ⌄), the list's scroller, then the controls strip.
const SKELETON =
   `<section class="srr-picker" role="dialog" aria-modal="true" hidden>` +
   `<div class="srr-picker-sheet">` +
   `<div class="srr-picker-grip"><span class="srr-picker-handle"></span>` +
   `<button class="srr-picker-close"></button></div>` +
   `<div class="srr-picker-scroll" role="group" aria-label="Feeds and tags"><div class="srr-picker-filter"></div></div>` +
   `<header class="srr-picker-head"><h2 class="srr-picker-title">` +
   `<button class="srr-picker-all" type="button">All<span class="srr-picker-all-count"></span></button>` +
   `<button class="srr-picker-title-manage" type="button" hidden>Manage feeds</button></h2>` +
   `<button class="srr-picker-add" hidden>Add feed…</button>` +
   `<button class="srr-picker-showread" aria-pressed="false"></button>` +
   `<button class="srr-picker-tier" aria-pressed="false" aria-label="Relevance: all articles" title="Relevance" hidden></button>` +
   `<button class="srr-picker-saved" aria-pressed="false" hidden></button>` +
   `<div class="srr-picker-mode"><button class="srr-picker-mode-tags" aria-pressed="true"></button>` +
   `<button class="srr-picker-mode-cats" aria-pressed="false"></button></div>` +
   `<div class="srr-picker-search">` +
   `<input type="search" class="srr-picker-search-input" />` +
   `<button class="srr-picker-search-clear" hidden></button>` +
   `</div></header>` +
   `</div></section>`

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
const click = () => new MouseEvent("click", { bubbles: true, cancelable: true })

const hooks = {
   onSelect: vi.fn(),
   onClose: vi.fn(),
   onToggleShowRead: vi.fn(),
   onToggleSaved: vi.fn(),
   onCycleTier: vi.fn(),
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
   localStorage.clear()
   data.db.feeds = {} // plain shared state, not a mock — reset by hand
   data.db.rprof = false
   nav.minTier.mockReturnValue(0)
   nav.getCurrentFilterKey.mockReturnValue("")
   nav.savedCount.mockReturnValue(0)
   nav.savedScope.mockReturnValue("")
   nav.savedCountOf.mockImplementation(() => 0)
   nav.isUnreadOnly.mockReturnValue(false)
   seedUnread({})
   nav.watchUnread.mockReturnValue(0)
   data.groupFeedsByTag.mockReturnValue({
      tagged: new Map(),
      sortedTags: [],
      untagged: [],
   })
   data.watchRules.mockReturnValue({})
   data.categories.mockReturnValue([])
   data.categorySorting.mockReturnValue(true)
   nav.isCategoryMode.mockReturnValue(false)
   nav.laneCount.mockReturnValue(0)
   data.lastFetchedAt.mockReturnValue(0)
   ;(isStale as ReturnType<typeof vi.fn>).mockReturnValue(false)
   refresh.lastRefreshError.mockReturnValue("")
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

   it("open focuses the list's scroller (no fine pointer: jsdom has no matchMedia); close restores the opener", async () => {
      const picker = await mount()
      // Simulate the lane capsule that opened the sheet.
      const opener = document.createElement("button")
      document.body.appendChild(opener)
      opener.focus()
      picker.open()
      // Container focus (not a row, not the search) — Escape lands in the
      // picker without painting a filter row pre-selected or raising a
      // keyboard, and the scrolling keys scroll the list, not the page.
      expect(document.activeElement).toBe($(".srr-picker-scroll"))
      expect($(".srr-picker-scroll").tabIndex).toBe(-1)
      picker.close()
      expect(document.activeElement).toBe(opener)
   })
})

// The bottom sheet (D97, spec §3.5): the section is the scrim, the sheet its
// panel at a half or full detent, its controls on its bottom edge.
describe("the sheet (D97)", () => {
   const sheet = () => $(".srr-picker-sheet")
   const scroller = () => $(".srr-picker-scroll")
   const detent = () => $(".srr-picker").dataset.detent
   // jsdom has a PointerEvent but no layout and no pointer capture: the drag is
   // its events alone.
   const ptr = (target: Element, type: string, clientY: number) =>
      target.dispatchEvent(
         new PointerEvent(type, { bubbles: true, cancelable: true, button: 0, pointerId: 1, clientY }),
      )
   const drag = (target: Element, from: number, to: number) => {
      ptr(target, "pointerdown", from)
      ptr(target, "pointermove", (from + to) / 2)
      ptr(target, "pointermove", to)
      ptr(target, "pointerup", to)
   }

   it("opens at half height; the Manage face opens at full height", async () => {
      const picker = await mount()
      picker.open()
      expect(detent()).toBe("half")
      picker.close()
      picker.openManage()
      expect(detent()).toBe("full")
      picker.close()
      picker.open() // every open starts from its face's detent
      expect(detent()).toBe("half")
   })

   it("the scrim closes: a tap on the section itself, never one inside the sheet", async () => {
      const picker = await mount()
      picker.open()
      const tap = (target: Element) => {
         ptr(target, "pointerdown", 10)
         target.dispatchEvent(click())
      }
      tap(sheet())
      tap($(".srr-picker-scroll"))
      tap($(".srr-picker-head"))
      expect(hooks.onClose).not.toHaveBeenCalled()
      tap($(".srr-picker"))
      expect(hooks.onClose).toHaveBeenCalledTimes(1)
   })

   it("a press that started inside the sheet and ended on the scrim is no scrim tap", async () => {
      const picker = await mount()
      picker.open()
      ptr($(".srr-picker-scroll"), "pointerdown", 300)
      // The browser targets the click at the common ancestor: the section.
      $(".srr-picker").dispatchEvent(click())
      expect(hooks.onClose).not.toHaveBeenCalled()
   })

   it("the grip drags between the detents: up to full, down to half, down again closes", async () => {
      const picker = await mount()
      picker.open()
      const grip = $(".srr-picker-grip")
      drag(grip, 500, 300) // 200 px up
      expect(detent()).toBe("full")
      drag(grip, 300, 550) // 250 px down from full: one detent, not a close
      expect(detent()).toBe("half")
      expect(hooks.onClose).not.toHaveBeenCalled()
      drag(grip, 400, 520) // 120 px down from half
      expect(hooks.onClose).toHaveBeenCalledTimes(1)
   })

   it("on a short viewport, where half is as tall as full, a drag down from full closes", async () => {
      // jsdom has no matchMedia (pager.test.ts's idiom: the patch is undone after).
      const real = Object.getOwnPropertyDescriptor(window, "matchMedia")
      Object.defineProperty(window, "matchMedia", {
         value: (q: string) => ({ matches: q === "(max-height: 32rem)" }) as MediaQueryList,
         configurable: true,
      })
      try {
         const picker = await mount()
         picker.openManage()
         drag($(".srr-picker-grip"), 300, 550)
         expect(hooks.onClose).toHaveBeenCalledTimes(1)
      } finally {
         if (real) Object.defineProperty(window, "matchMedia", real)
         else Reflect.deleteProperty(window, "matchMedia")
      }
   })

   it("a short grip drag springs back, and the sheet follows the finger only while it drags", async () => {
      const picker = await mount()
      picker.open()
      const grip = $(".srr-picker-grip")
      ptr(grip, "pointerdown", 500)
      ptr(grip, "pointermove", 560)
      // The live offset rides a custom property; the stylesheet turns it into height.
      expect(sheet().style.getPropertyValue("--sheet-drag")).toBe("60px")
      expect($(".srr-picker").classList.contains("srr-picker-dragging")).toBe(true)
      ptr(grip, "pointerup", 560) // 60 px: under the threshold
      expect(detent()).toBe("half")
      expect(hooks.onClose).not.toHaveBeenCalled()
      expect(sheet().style.getPropertyValue("--sheet-drag")).toBe("")
      expect($(".srr-picker").classList.contains("srr-picker-dragging")).toBe(false)
      // A cancelled drag (the browser took the pointer) commits nothing, however far.
      ptr(grip, "pointerdown", 500)
      ptr(grip, "pointermove", 100)
      grip.dispatchEvent(new PointerEvent("pointercancel", { bubbles: true, pointerId: 1 }))
      expect(detent()).toBe("half")
      expect(sheet().style.getPropertyValue("--sheet-drag")).toBe("")
   })

   it("a close mid-drag (Escape) leaves no drag behind for the next open", async () => {
      const picker = await mount()
      picker.open()
      const grip = $(".srr-picker-grip")
      ptr(grip, "pointerdown", 500)
      ptr(grip, "pointermove", 200)
      picker.close()
      picker.open()
      expect($(".srr-picker").classList.contains("srr-picker-dragging")).toBe(false)
      expect(sheet().style.getPropertyValue("--sheet-drag")).toBe("")
      ptr(grip, "pointerup", 200) // the stale gesture's lift commits nothing
      expect(detent()).toBe("half")
   })

   it("the close button in the grip row is a tap, never the start of a drag", async () => {
      const picker = await mount()
      picker.open()
      const close = $(".srr-picker-close")
      ptr(close, "pointerdown", 500)
      expect($(".srr-picker").classList.contains("srr-picker-dragging")).toBe(false)
      close.click()
      expect(hooks.onClose).toHaveBeenCalledTimes(1)
   })

   it("list drag does not move the sheet: only the grip row drags", async () => {
      const picker = await mount()
      picker.open()
      drag(scroller(), 500, 300)
      expect(detent()).toBe("half")
      drag(scroller(), 300, 600)
      drag($(".srr-picker-head"), 300, 600)
      expect(detent()).toBe("half")
      expect(hooks.onClose).not.toHaveBeenCalled()
      expect(sheet().style.getPropertyValue("--sheet-drag")).toBe("")
   })

   describe("opens scrolled to the current lane", () => {
      // jsdom has no layout: the active row sits at 900–940 in the list, the
      // scroller shows 400 px of it.
      const spies: { mockRestore(): void }[] = []
      beforeEach(() => {
         const at = (v: number) =>
            function (this: HTMLElement) {
               return this.classList.contains("srr-active") ? v : 0
            }
         spies.push(
            vi.spyOn(HTMLElement.prototype, "offsetTop", "get").mockImplementation(at(900)),
            vi.spyOn(HTMLElement.prototype, "offsetHeight", "get").mockImplementation(at(40)),
         )
      })
      afterEach(() => {
         for (const s of spies.splice(0)) s.mockRestore()
      })
      const mountList = async () => {
         data.groupFeedsByTag.mockReturnValue({
            tagged: new Map(),
            sortedTags: [],
            untagged: [feed({ id: 1, title: "A" }), feed({ id: 5, title: "Five" })],
         })
         const picker = await mount()
         Object.defineProperty(scroller(), "clientHeight", { value: 400, configurable: true })
         return picker
      }

      it("the current lane's row lands with its bottom at the scroller's bottom", async () => {
         nav.getCurrentFilterKey.mockReturnValue("5")
         const picker = await mountList()
         picker.open()
         expect(scroller().scrollTop).toBe(900 + 40 - 400)
      })

      it("the saved face places the scope's row the same way", async () => {
         nav.getCurrentFilterKey.mockReturnValue(nav.SAVED_TOKEN)
         nav.savedScope.mockReturnValue("5")
         nav.savedCountOf.mockImplementation((id: number) => (id === 5 ? 1 : 0))
         nav.savedCount.mockReturnValue(1)
         const picker = await mountList()
         picker.open()
         expect($(".srr-picker-filter .srr-active").dataset.value).toBe("5")
         expect(scroller().scrollTop).toBe(540)
      })

      it("All (the title, already on the scroller's bottom edge) opens the list at its top", async () => {
         const picker = await mountList()
         picker.open()
         scroller().scrollTop = 300
         picker.close()
         picker.open()
         expect(scroller().scrollTop).toBe(0)
      })

      it("a row near the top never scrolls past the list's start", async () => {
         nav.getCurrentFilterKey.mockReturnValue("5")
         const picker = await mountList()
         Object.defineProperty(scroller(), "clientHeight", { value: 2000, configurable: true })
         picker.open()
         expect(scroller().scrollTop).toBe(0)
      })
   })

   it("the controls come after the list, in the real markup (Tab reaches the rows, then the controls)", () => {
      const html = readFileSync(join(dirname(fileURLToPath(import.meta.url)), "..", "index.html"), "utf8")
      const doc = new DOMParser().parseFromString(html, "text/html")
      const root = doc.querySelector("section.srr-picker")!
      expect(root.getAttribute("role")).toBe("dialog")
      expect(root.getAttribute("aria-modal")).toBe("true")
      const sheetEl = root.querySelector(":scope > .srr-picker-sheet")!
      expect([...sheetEl.children].map((c) => c.className)).toEqual([
         "srr-picker-grip",
         "srr-picker-scroll",
         "srr-picker-head",
      ])
      expect(sheetEl.querySelector(".srr-picker-grip > .srr-picker-handle")).not.toBeNull()
      expect(sheetEl.querySelector(".srr-picker-grip > .srr-picker-close")).not.toBeNull()
      expect(sheetEl.querySelector(".srr-picker-scroll > .srr-picker-filter")).not.toBeNull()
      // A coarse pointer's open focuses the scroller: a named group, never a bare div.
      const scrollEl = sheetEl.querySelector(".srr-picker-scroll")!
      expect([scrollEl.getAttribute("role"), scrollEl.getAttribute("aria-label")]).toEqual(["group", "Feeds and tags"])
      // The strip in visual order: the title, then Add feed… / Show read, the
      // relevance threshold right of it (D189), ★ and the list switch
      // (D152) at the far end (D154), the search.
      const strip = [...sheetEl.querySelector(".srr-picker-head")!.children].map((c) => c.className)
      expect(strip).toEqual([
         "srr-picker-title",
         "srr-picker-add",
         "srr-picker-showread",
         "srr-picker-tier",
         "srr-picker-saved",
         "srr-picker-mode",
         "srr-picker-search",
      ])
      // The switch's halves are icons, so each carries its name; the pair is a named group.
      const mode = sheetEl.querySelector(".srr-picker-mode")!
      expect([mode.getAttribute("role"), mode.getAttribute("aria-label")]).toEqual(["group", "List by"])
      expect([...mode.querySelectorAll("button")].map((b) => [b.className, b.getAttribute("aria-label")])).toEqual([
         ["srr-picker-mode-tags", "Feeds and tags"],
         ["srr-picker-mode-cats", "Categories"],
      ])
      // Show read is a symbol too, like ★ and the switch's halves: an eye, named by its label.
      const showRead = sheetEl.querySelector(".srr-picker-showread")!
      expect([showRead.getAttribute("aria-label"), showRead.textContent!.trim()]).toEqual(["Show read articles", ""])
      expect(
         [...sheetEl.querySelectorAll(".srr-picker-mode svg, .srr-picker-showread svg")].map((i) =>
            i.getAttribute("class"),
         ),
      ).toEqual(["srr-picker-icon", "srr-picker-icon", "srr-picker-icon"])
      // The threshold is named too, and hidden until a render knows the state has a profile.
      const tier = sheetEl.querySelector<HTMLButtonElement>(".srr-picker-tier")!
      expect([tier.getAttribute("aria-label"), tier.getAttribute("aria-pressed"), tier.hidden]).toEqual([
         "Relevance: all articles",
         "false",
         true,
      ])
   })

   describe("focus on open", () => {
      // pager.test.ts's idiom: jsdom defines no matchMedia, so a patch is deleted afterwards.
      const realMatchMedia = Object.getOwnPropertyDescriptor(window, "matchMedia")
      afterEach(() => {
         if (realMatchMedia) Object.defineProperty(window, "matchMedia", realMatchMedia)
         else Reflect.deleteProperty(window, "matchMedia")
      })
      const pointer = (fine: boolean) =>
         Object.defineProperty(window, "matchMedia", {
            value: (q: string) => ({ matches: q === "(pointer: fine)" && fine }) as MediaQueryList,
            configurable: true,
         })

      it("a fine pointer focuses the search (type to filter at once); close restores the opener", async () => {
         pointer(true)
         const picker = await mount()
         const opener = document.createElement("button")
         document.body.appendChild(opener)
         opener.focus()
         picker.open()
         expect(document.activeElement).toBe($(".srr-picker-search-input"))
         picker.close()
         expect(document.activeElement).toBe(opener)
      })

      it("a coarse pointer focuses the list's scroller, not the search (the keyboard would cover the list)", async () => {
         pointer(false)
         const picker = await mount()
         const opener = document.createElement("button")
         document.body.appendChild(opener)
         opener.focus()
         picker.open()
         expect(document.activeElement).toBe($(".srr-picker-scroll"))
         // What a screen reader announces there: the group's name, per face.
         expect($(".srr-picker-scroll").getAttribute("aria-label")).toBe("Feeds and tags")
         picker.close()
         expect(document.activeElement).toBe(opener)
         picker.openManage()
         expect(document.activeElement).toBe($(".srr-picker-scroll"))
         expect($(".srr-picker-scroll").getAttribute("aria-label")).toBe("Manage feeds")
         picker.close()
         picker.open()
         expect($(".srr-picker-scroll").getAttribute("aria-label")).toBe("Feeds and tags")
      })
   })

   // The page underneath keeps its scroll position: nothing but the list's own
   // scroller may take a wheel or a scrolling key (review fix 1).
   describe("the page underneath never scrolls", () => {
      const wheel = (target: Element, init: WheelEventInit = {}) => {
         const e = new WheelEvent("wheel", { bubbles: true, cancelable: true, deltaY: 100, ...init })
         target.dispatchEvent(e)
         return e.defaultPrevented
      }
      const press = (target: Element, k: string) => {
         const e = new KeyboardEvent("keydown", { key: k, bubbles: true, cancelable: true })
         target.dispatchEvent(e)
         return e.defaultPrevented
      }
      // jsdom has no layout: say whether the list overflows its scroller.
      const overflows = (yes: boolean) => {
         Object.defineProperty(scroller(), "clientHeight", { value: 400, configurable: true })
         Object.defineProperty(scroller(), "scrollHeight", { value: yes ? 1200 : 300, configurable: true })
      }
      const mountRows = async () => {
         data.groupFeedsByTag.mockReturnValue({
            tagged: new Map(),
            sortedTags: [],
            untagged: [feed({ id: 1, title: "A" }), feed({ id: 2, title: "B" })],
         })
         const picker = await mount()
         picker.open()
         return picker
      }
      const row = () => $('.srr-picker-filter a[data-value="1"]')

      it("a wheel over the scrim, the grip or the strip is stopped", async () => {
         await mountRows()
         overflows(true)
         expect(wheel($(".srr-picker"))).toBe(true)
         expect(wheel($(".srr-picker-grip"))).toBe(true)
         expect(wheel($(".srr-picker-head"))).toBe(true)
         expect(wheel($(".srr-picker-search-input"))).toBe(true)
      })

      it("a wheel over a list that can scroll is the list's; over a list too short to scroll it is stopped", async () => {
         await mountRows()
         overflows(true)
         expect(wheel(row())).toBe(false)
         expect(wheel(scroller())).toBe(false)
         overflows(false)
         expect(wheel(row())).toBe(true)
      })

      it("a ctrl+wheel stays the browser's zoom", async () => {
         await mountRows()
         overflows(false)
         expect(wheel($(".srr-picker"), { ctrlKey: true })).toBe(false)
      })

      it("a scrolling key from the strip or ⌄ is stopped; from the list or the search it is not", async () => {
         await mountRows()
         overflows(true)
         for (const k of ["ArrowDown", "ArrowUp", "PageDown", "PageUp", "Home", "End"]) {
            expect(press($(".srr-picker-showread"), k)).toBe(true)
            expect(press($(".srr-picker-close"), k)).toBe(true)
            expect(press(row(), k)).toBe(false)
            expect(press(scroller(), k)).toBe(false)
            expect(press($(".srr-picker-search-input"), k)).toBe(false) // the caret's keys
         }
         // Space scrolls a focused list (a row is a link) and presses a button:
         // the list keeps it, a button keeps it.
         expect(press(row(), " ")).toBe(false)
         expect(press($(".srr-picker-showread"), " ")).toBe(false)
         // A list too short to scroll would pass its keys on to the page.
         overflows(false)
         expect(press(scroller(), "PageDown")).toBe(true)
         expect(press(row(), " ")).toBe(true)
         // Other keys are none of this guard's business.
         expect(press($(".srr-picker-showread"), "a")).toBe(false)
      })
   })

   // aria-modal: Tab and Shift+Tab cycle inside the sheet (review fix 3).
   describe("the Tab trap", () => {
      const mountOpen = async () => {
         data.groupFeedsByTag.mockReturnValue({
            tagged: new Map(),
            sortedTags: [],
            untagged: [feed({ id: 1, title: "A" })],
         })
         const picker = await mount()
         picker.open()
         return picker
      }

      it("Tab from the last control wraps to ⌄, Shift+Tab from ⌄ to the last control", async () => {
         await mountOpen()
         const input = $<HTMLInputElement>(".srr-picker-search-input")
         input.focus()
         key(input, "Tab")
         expect(document.activeElement).toBe($(".srr-picker-close"))
         key($(".srr-picker-close"), "Tab", true)
         expect(document.activeElement).toBe(input)
      })

      it("the last control is the search's ✕ while it shows", async () => {
         await mountOpen()
         const input = $<HTMLInputElement>(".srr-picker-search-input")
         input.value = "a"
         input.dispatchEvent(new Event("input", { bubbles: true }))
         const clear = $(".srr-picker-search-clear")
         expect(clear.hidden).toBe(false)
         input.focus()
         expect(key(input, "Tab")).toBe(true) // not the last any more: the browser's own order, on to ✕
         expect(document.activeElement).toBe(input)
         clear.focus()
         key(clear, "Tab")
         expect(document.activeElement).toBe($(".srr-picker-close"))
         key($(".srr-picker-close"), "Tab", true)
         expect(document.activeElement).toBe(clear)
      })

      it("a Tab between the two ends is left to the browser", async () => {
         await mountOpen()
         const row = $('.srr-picker-filter a[data-value="1"]')
         row.focus()
         expect(key(row, "Tab")).toBe(true) // dispatchEvent answers true: not prevented
         expect(key(row, "Tab", true)).toBe(true)
         expect(document.activeElement).toBe(row)
      })
   })

   // The stylesheet's half of the sheet, read from the real styles.css through
   // jsdom's CSSOM: jsdom lays nothing out, so these pin the declarations the
   // geometry rests on, not the geometry itself (the browser suite owns that).
   describe("the stylesheet contract", () => {
      let style: HTMLStyleElement
      beforeEach(() => {
         style = document.createElement("style")
         style.textContent = readFileSync(join(dirname(fileURLToPath(import.meta.url)), "..", "styles.css"), "utf8")
         document.head.appendChild(style)
      })
      afterEach(() => style.remove())
      const topRules = () => [...(style.sheet as CSSStyleSheet).cssRules]
      const px = (v: string) => (v.endsWith("rem") ? parseFloat(v) * 16 : parseFloat(v || "0"))

      // The title takes the row's free space, so whichever of Show read, ★ and the
      // list switch (D152) show sit together at the far end (D154), as
      // Add feed… does on the Manage face: no control of the group opens it.
      it("the title takes the strip's free space; Show read, ★ and the list switch close up at the end", async () => {
         data.categories.mockReturnValue([{ id: 1, parent: -1, name: "news", depth: 0 }])
         nav.savedCount.mockReturnValue(2)
         const picker = await mount()
         picker.open()
         expect($(".srr-picker-saved").hidden).toBe(false)
         expect(getComputedStyle($(".srr-picker-title")).marginRight).toBe("auto")
         const ends = [
            ".srr-picker-add",
            ".srr-picker-showread",
            ".srr-picker-tier",
            ".srr-picker-saved",
            ".srr-picker-mode",
         ]
         expect(ends.filter((s) => getComputedStyle($(s)).marginLeft === "auto")).toEqual([])
         // With no switch shown, it takes no room: the hidden property wins over its display.
         data.categories.mockReturnValue([])
         picker.render()
         expect($(".srr-picker-mode").hidden).toBe(true)
         expect(getComputedStyle($(".srr-picker-mode")).display).toBe("none")
      })

      it("a short list sits on the strip: the scroller is a column and the list's top margin takes the slack", async () => {
         await mount()
         const sc = getComputedStyle(scroller())
         expect(sc.display).toBe("flex")
         expect(sc.flexDirection).toBe("column")
         expect(sc.overflowY).toBe("auto")
         expect(getComputedStyle($(".srr-picker-filter")).marginTop).toBe("auto")
      })

      it("⌄'s coarse-pointer hit area grows upward only, never over the list", () => {
         const grip = topRules().find(
            (r): r is CSSStyleRule => r instanceof CSSStyleRule && r.selectorText === ".srr-picker-grip",
         )!
         const close = topRules()
            .filter((r): r is CSSMediaRule => r instanceof CSSMediaRule && r.conditionText === "(pointer: coarse)")
            .flatMap((r) => [...r.cssRules] as CSSStyleRule[])
            .find((r) => r.selectorText === ".srr-picker-grip .srr-picker-close")!
         const rowH = px(grip.style.height)
         const h = px(close.style.height)
         const top = px(close.style.marginTop)
         const bottom = px(close.style.marginBottom)
         expect(h).toBeGreaterThanOrEqual(44) // the touch target
         expect(bottom).toBeGreaterThanOrEqual(0) // nothing below the row …
         expect(h + top + bottom).toBeLessThanOrEqual(rowH) // … so the box ends on the row's bottom edge
         expect(px(close.style.paddingTop)).toBe(-top) // and the chevron stays centred on the row
      })
   })
})

describe("filter list", () => {
   it("renders feed rows and no All row; a row pick and the title's All each fire onSelect", async () => {
      data.groupFeedsByTag.mockReturnValue({
         tagged: new Map(),
         sortedTags: [],
         untagged: [feed({ id: 5, title: "Feed5" })],
      })
      const picker = await mount()
      picker.open()
      expect($$('.srr-picker-filter a[data-value=""]')).toHaveLength(0)
      expect($$(".srr-picker-filter .srr-picker-scope")).toHaveLength(0)
      $<HTMLAnchorElement>('.srr-picker-filter a[data-value="5"]').dispatchEvent(
         new MouseEvent("click", { bubbles: true, cancelable: true }),
      )
      expect(hooks.onSelect).toHaveBeenCalledWith("5")
      const all = $<HTMLButtonElement>(".srr-picker-all")
      expect(all.textContent).toBe("All")
      all.click()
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

   it("shows the header's ★ only when something is saved; it toggles the lane, with no count and no row", async () => {
      const picker = await mount()
      picker.open()
      const star = $<HTMLButtonElement>(".srr-picker-saved")
      expect(star.hidden).toBe(true)
      expect($$('.srr-picker-filter a[data-value="~saved"]')).toHaveLength(0)
      nav.savedCount.mockReturnValue(4)
      picker.render()
      expect(star.hidden).toBe(false)
      expect(star.textContent).not.toContain("4")
      expect(star.getAttribute("aria-pressed")).toBe("false")
      expect($$('.srr-picker-filter a[data-value="~saved"]')).toHaveLength(0)
      star.click()
      expect(hooks.onToggleSaved).toHaveBeenCalledTimes(1)
      expect(hooks.onSelect).not.toHaveBeenCalled()
      // Pressed while the lane is ★ Saved (the lane moves through app.ts; the
      // pickerRows effect re-renders).
      nav.getCurrentFilterKey.mockReturnValue(nav.SAVED_TOKEN)
      picker.render()
      expect(star.getAttribute("aria-pressed")).toBe("true")
      expect(picker.isOpen()).toBe(true)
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
      // A repaint of the open sheet keeps the fold; a fresh open folds by the rule.
      picker.render()
      expect($(".srr-picker-filter .srr-tag-group").classList.contains("srr-tag-collapsed")).toBe(false)
      picker.close()
      picker.open()
      expect($(".srr-picker-filter .srr-tag-group").classList.contains("srr-tag-collapsed")).toBe(true)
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
      expect($(".srr-picker-all-count").textContent).toBe("×7") // the title carries the store-wide total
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

   it("badges the title with nav's store-wide total, not a sum over the rows", async () => {
      data.groupFeedsByTag.mockReturnValue({
         tagged: new Map([["news", [feed({ id: 1, title: "A", tag: "news" })]]]),
         sortedTags: ["news"],
         untagged: [feed({ id: 2, title: "B" })],
      })
      seedUnread({ 1: 3, 2: 4 })
      nav.allUnread.mockReturnValue(11) // e.g. a feed this mode does not list
      const picker = await mount()
      picker.open()
      expect($(".srr-picker-all-count").textContent).toBe("×11")
   })

   it("leaves the title unnumbered when everything is read (badge only above zero)", async () => {
      data.groupFeedsByTag.mockReturnValue({
         tagged: new Map(),
         sortedTags: [],
         untagged: [feed({ id: 1, title: "A" })],
      })
      seedUnread({ 1: 0 })
      const picker = await mount()
      picker.open()
      expect($(".srr-picker-all-count").textContent).toBe("")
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

   it("leaves a healthy feed untinted (no data-grade)", async () => {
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

   it("tints exactly the active filter with srr-active, following the current key — the title for All", async () => {
      nav.savedCount.mockReturnValue(3)
      data.groupFeedsByTag.mockReturnValue({
         tagged: new Map(),
         sortedTags: [],
         untagged: [feed({ id: 5, title: "Five" })],
      })
      const picker = await mount()
      picker.open()
      const active = () => $$(".srr-picker-filter .srr-active").map((e) => e.getAttribute("data-value"))
      const title = () => $(".srr-picker-all").classList.contains("srr-active")
      // Default current key "" → the title wears the tint, no row does.
      expect(active()).toEqual([])
      expect(title()).toBe(true)
      // Feed 5 active → the tint moves to its row (and off the title).
      nav.getCurrentFilterKey.mockReturnValue("5")
      picker.render()
      expect(active()).toEqual(["5"])
      expect(title()).toBe(false)
      // ★ Saved active, the plain queue → the header's ★ is pressed and the
      // title (the queue's control on the saved face, D84) wears the tint; no row.
      nav.getCurrentFilterKey.mockReturnValue(nav.SAVED_TOKEN)
      picker.render()
      expect(active()).toEqual([])
      expect(title()).toBe(true)
      expect($(".srr-picker-saved").getAttribute("aria-pressed")).toBe("true")
   })
})

// The Filter face while a saved lane is shown (D84): the feeds with saved
// articles and their saved counts, nothing else.
describe("the saved face (D84)", () => {
   // Feed 0 (tagged "news", 2 saves), feed 1 ("news", none), feed 2 ("sport",
   // none — so the whole tag drops), feed 3 (untagged, 1 save), feed 4
   // (untagged, none). Saved total 3.
   const seedSaved = () => {
      const a = feed({ id: 0, title: "Zero", tag: "news", total: 0 }) // never fetched, still listed
      const b = feed({ id: 1, title: "One", tag: "news" })
      const c = feed({ id: 2, title: "Two", tag: "sport" })
      const d = feed({ id: 3, title: "Three" })
      const e = feed({ id: 4, title: "Four" })
      data.db.feeds = { 0: a, 1: b, 2: c, 3: d, 4: e }
      data.groupFeedsByTag.mockReturnValue({
         tagged: new Map([
            ["news", [a, b]],
            ["sport", [c]],
         ]),
         sortedTags: ["news", "sport"],
         untagged: [d, e],
      })
      data.watchRules.mockReturnValue({ hot: rule({ total: 5, unread: 3 }) })
      seedUnread({ 1: 7, 2: 2, 4: 1 }, { news: [0, 1], sport: [2] })
      const saved: Record<number, number> = { 0: 2, 3: 1 }
      nav.savedCountOf.mockImplementation((id: number) => saved[id] ?? 0)
      nav.savedCount.mockReturnValue(3)
      nav.getCurrentFilterKey.mockReturnValue(nav.SAVED_TOKEN)
   }
   const rows = () => $$<HTMLAnchorElement>(".srr-picker-filter a[data-value]").map((a) => a.dataset.value)
   // A row's badge text; "" for no badge or no such row.
   const badge = (sel: string) => document.querySelector(sel)?.querySelector(":scope > .srr-unread")?.textContent ?? ""

   it("lists only the feeds with saved articles, feed 0 included, with saved counts; empty tags drop", async () => {
      seedSaved()
      const picker = await mount()
      picker.open()
      // "sport" kept no feed, so it is gone; "news" keeps feed 0 alone; feed 4 is gone.
      expect(rows()).toEqual(["news", "0", "3"])
      expect(badge('.srr-picker-filter a[data-value="0"]')).toBe("×2") // the saved count, not the unread (0)
      expect(badge('.srr-picker-filter a[data-value="1"]')).toBe("") // not rendered
      expect(badge('.srr-picker-filter a[data-value="3"]')).toBe("×1")
      expect(badge('.srr-picker-filter a[data-value="news"]')).toBe("×2") // the tag's sum over its kept feeds
      expect(nav.feedUnread).not.toHaveBeenCalled()
      expect(nav.tagUnread).not.toHaveBeenCalled()
      // The whole roster is asked for (never-fetched feed 0 may hold a save), whatever the mode.
      expect(data.groupFeedsByTag).toHaveBeenCalledWith(true)
      // The separator still divides the tag groups from the untagged rows that remain.
      expect($$(".srr-picker-filter .srr-tag-sep")).toHaveLength(1)
   })

   it("shows no WATCH group, every tag group open, and hides nothing for the view mode", async () => {
      seedSaved()
      nav.isUnreadOnly.mockReturnValue(true)
      const picker = await mount()
      picker.open()
      expect($$(".srr-picker-filter .srr-watch-group")).toHaveLength(0)
      expect(rows()).not.toContain("w:hot")
      const group = $(".srr-picker-filter .srr-tag-group")
      expect(group.classList.contains("srr-tag-collapsed")).toBe(false)
      expect($$(".srr-picker-filter .srr-hidden")).toHaveLength(0)
      expect(data.groupFeedsByTag).toHaveBeenCalledWith(true)
   })

   it("the header: the saved total in the title, ★ pressed, Show read hidden — and back off the face", async () => {
      seedSaved()
      const picker = await mount()
      picker.open()
      expect($(".srr-picker-all-count").textContent).toBe("×3")
      expect($(".srr-picker-saved").getAttribute("aria-pressed")).toBe("true")
      expect($<HTMLButtonElement>(".srr-picker-showread").hidden).toBe(true)
      // Off the saved face everything is as before: unread counts, Show read back.
      nav.getCurrentFilterKey.mockReturnValue("")
      picker.render()
      expect($(".srr-picker-all-count").textContent).toBe("×10")
      expect($<HTMLButtonElement>(".srr-picker-showread").hidden).toBe(false)
      expect(rows()).toEqual(["news", "0", "1", "sport", "2", "w:hot", "3", "4"])
      expect(badge('.srr-picker-filter a[data-value="1"]')).toBe("×7")
   })

   it("tints the scope's row, or the title for the plain queue", async () => {
      seedSaved()
      const picker = await mount()
      picker.open()
      const active = () => $$(".srr-picker-filter .srr-active").map((e) => e.dataset.value)
      const title = () => $(".srr-picker-all").classList.contains("srr-active")
      expect(active()).toEqual([])
      expect(title()).toBe(true)
      nav.savedScope.mockReturnValue("0")
      picker.render()
      expect(active()).toEqual(["0"])
      expect(title()).toBe(false)
      nav.savedScope.mockReturnValue("news")
      picker.render()
      expect(active()).toEqual(["news"])
      expect(title()).toBe(false)
   })

   it("a row tap fires onSelect with the row's token, the title tap with ''", async () => {
      seedSaved()
      const picker = await mount()
      picker.open()
      $('.srr-picker-filter a[data-value="3"]').dispatchEvent(click())
      expect(hooks.onSelect).toHaveBeenLastCalledWith("3")
      $('.srr-picker-filter a[data-value="news"]').dispatchEvent(click())
      expect(hooks.onSelect).toHaveBeenLastCalledWith("news")
      $(".srr-picker-all").dispatchEvent(click())
      expect(hooks.onSelect).toHaveBeenLastCalledWith("")
      expect(hooks.onSelect).toHaveBeenCalledTimes(3)
   })

   it("a session save counts at once: the face follows savedCountOf, not the state's own number", async () => {
      seedSaved()
      const picker = await mount()
      picker.open()
      expect(rows()).toEqual(["news", "0", "3"])
      // saved.ts counts this session's toggle in savedCountOf; the pickerRows
      // effect re-renders. Feed 1 appears with its count, "news" sums both.
      nav.savedCountOf.mockImplementation((id: number) => ({ 0: 2, 1: 1, 3: 1 })[id] ?? 0)
      nav.savedCount.mockReturnValue(4)
      picker.render()
      expect(rows()).toEqual(["news", "0", "1", "3"])
      expect(badge('.srr-picker-filter a[data-value="1"]')).toBe("×1")
      expect(badge('.srr-picker-filter a[data-value="news"]')).toBe("×3")
      expect($(".srr-picker-all-count").textContent).toBe("×4")
   })

   it("neither the saved face nor the Filter face restores a remembered offset (D97)", async () => {
      seedSaved()
      // One feed with saves only, so the two faces list the same single token.
      nav.savedCountOf.mockImplementation((id: number) => (id === 3 ? 1 : 0))
      data.groupFeedsByTag.mockReturnValue({ tagged: new Map(), sortedTags: [], untagged: [data.db.feeds[3]] })
      data.watchRules.mockReturnValue({})
      const picker = await mount()
      const scroller = $(".srr-picker-scroll")
      picker.open()
      expect(rows()).toEqual(["3"])
      scroller.scrollTop = 40
      picker.close()
      picker.open() // the same face, the same rows: still placed by the lane, not the memo
      expect(scroller.scrollTop).toBe(0)
      scroller.scrollTop = 40
      picker.close()
      nav.getCurrentFilterKey.mockReturnValue("") // the Filter face lists the same row …
      picker.open()
      expect(rows()).toEqual(["3"])
      expect(scroller.scrollTop).toBe(0) // … and opens at its lane too (All: the top)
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

// The relevance threshold (D189): one pill right of Show read, its
// glyph the threshold's dots (three hollow at All), pressed above All, a tap
// cycling All → Maybe → Read → Must through app.ts (onCycleTier, as Show read's
// onToggleShowRead) with the sheet staying open. Hidden on the Manage and saved
// faces, and whenever the state has no profile.
describe("the relevance threshold button (D189)", () => {
   const btn = () => $<HTMLButtonElement>(".srr-picker-tier")
   const glyph = () => [
      btn().querySelectorAll(".srr-tier > i").length,
      btn().querySelectorAll(".srr-tier > i.on").length,
   ]
   const state = () => [btn().hidden, btn().getAttribute("aria-pressed"), btn().getAttribute("aria-label")]

   it("is hidden while the state has no profile, whatever the threshold", async () => {
      nav.minTier.mockReturnValue(2)
      const picker = await mount()
      picker.open()
      expect(btn().hidden).toBe(true)
   })

   it("at All shows three hollow dots, not pressed, named for every article", async () => {
      data.db.rprof = true
      const picker = await mount()
      picker.open()
      expect(state()).toEqual([false, "false", "Relevance: all articles"])
      expect(glyph()).toEqual([3, 0])
      expect(btn().title).toBe("Relevance")
   })

   it("above All is pressed, shows the threshold's dots and names its level and above", async () => {
      data.db.rprof = true
      nav.minTier.mockReturnValue(2)
      const picker = await mount()
      picker.open()
      expect(state()).toEqual([false, "true", "Relevance: Worth reading and above"])
      expect(glyph()).toEqual([3, 2])
      nav.minTier.mockReturnValue(3)
      picker.render()
      expect(state()).toEqual([false, "true", "Relevance: Must read and above"])
      expect(glyph()).toEqual([3, 3])
      expect(btn().querySelectorAll(".srr-tier")).toHaveLength(1) // a render replaces the glyph
   })

   it("hides on the saved face and on the Manage face", async () => {
      data.db.rprof = true
      const picker = await mount()
      picker.openManage()
      expect(btn().hidden).toBe(true)
      nav.getCurrentFilterKey.mockReturnValue(nav.SAVED_TOKEN)
      nav.savedCount.mockReturnValue(1)
      picker.open()
      expect(btn().hidden).toBe(true)
      nav.getCurrentFilterKey.mockReturnValue("")
      picker.render()
      expect(btn().hidden).toBe(false)
   })

   it("a tap fires onCycleTier, and the sheet stays open", async () => {
      data.db.rprof = true
      const picker = await mount()
      picker.open()
      btn().click()
      expect(hooks.onCycleTier).toHaveBeenCalledTimes(1)
      expect(picker.isOpen()).toBe(true)
   })
})

// The list switch (D152): the device's category mode, which was the
// settings menu's "Categories instead of tags" row, as two halves of one pill
// in the strip — feeds and tags, or the category tree. A tap on the other half
// flips the mode through nav; the pickerRows effect re-renders the rows, which
// these tests stand in for with render().
describe("the list switch (D152)", () => {
   const TREE = [{ id: 4, parent: -1, name: "sport", depth: 0 }]
   const tags = () => $(".srr-picker-mode-tags")
   const cats = () => $(".srr-picker-mode-cats")
   const pressed = () => [tags().getAttribute("aria-pressed"), cats().getAttribute("aria-pressed")]
   beforeEach(() => data.categories.mockReturnValue(TREE))

   it("presses the half the list shows", async () => {
      const picker = await mount()
      picker.open()
      expect(pressed()).toEqual(["true", "false"])
      nav.isCategoryMode.mockReturnValue(true)
      picker.render()
      expect(pressed()).toEqual(["false", "true"])
   })

   it("a tap on the other half sets the mode; a tap on the pressed half does nothing", async () => {
      const picker = await mount()
      picker.open()
      tags().click()
      expect(nav.setCategoryMode).not.toHaveBeenCalled()
      cats().click()
      expect(nav.setCategoryMode).toHaveBeenCalledExactlyOnceWith(true)
      nav.isCategoryMode.mockReturnValue(true)
      picker.render()
      cats().click()
      tags().click()
      expect(nav.setCategoryMode.mock.calls).toEqual([[true], [false]])
      expect(picker.isOpen()).toBe(true) // the sheet stays open, as for Show read
   })

   it("shows on the Filter and saved faces, never on the Manage face", async () => {
      const picker = await mount()
      picker.open()
      expect($(".srr-picker-mode").hidden).toBe(false)
      picker.openManage()
      expect($(".srr-picker-mode").hidden).toBe(true)
      // The saved face lists no rows in category mode: the switch is the way back.
      nav.getCurrentFilterKey.mockReturnValue(nav.SAVED_TOKEN)
      nav.savedCount.mockReturnValue(1)
      nav.isCategoryMode.mockReturnValue(true)
      picker.open()
      expect($(".srr-picker-mode").hidden).toBe(false)
   })

   it("with no tree it hides while the mode is off, and stays while it is on (the way back)", async () => {
      data.categories.mockReturnValue([])
      const picker = await mount()
      picker.open()
      expect($(".srr-picker-mode").hidden).toBe(true)
      nav.isCategoryMode.mockReturnValue(true)
      picker.render()
      expect($(".srr-picker-mode").hidden).toBe(false)
   })

   describe("a flip on an open sheet places the list at the current lane", () => {
      // jsdom has no layout: the active row sits at 900–940 in the list, the
      // scroller shows 400 px of it (as "opens scrolled to the current lane").
      const spies: { mockRestore(): void }[] = []
      beforeEach(() => {
         const at = (v: number) =>
            function (this: HTMLElement) {
               return this.classList.contains("srr-active") ? v : 0
            }
         spies.push(
            vi.spyOn(HTMLElement.prototype, "offsetTop", "get").mockImplementation(at(900)),
            vi.spyOn(HTMLElement.prototype, "offsetHeight", "get").mockImplementation(at(40)),
         )
      })
      afterEach(() => {
         for (const s of spies.splice(0)) s.mockRestore()
      })

      it("re-places the scroll when the rows change face, and only then", async () => {
         nav.getCurrentFilterKey.mockReturnValue("c:4") // a branch lane: no row on the tag face
         const picker = await mount()
         Object.defineProperty($(".srr-picker-scroll"), "clientHeight", { value: 400, configurable: true })
         picker.open()
         expect($(".srr-picker-scroll").scrollTop).toBe(0)
         $(".srr-picker-scroll").scrollTop = 100
         nav.isCategoryMode.mockReturnValue(true)
         picker.render() // the pickerRows effect, after the flip
         expect($(".srr-picker-filter .srr-active").dataset.value).toBe("c:4")
         expect($(".srr-picker-scroll").scrollTop).toBe(900 + 40 - 400)
         // A re-render on the same face (a count moved) leaves the scroll alone.
         $(".srr-picker-scroll").scrollTop = 120
         picker.render()
         expect($(".srr-picker-scroll").scrollTop).toBe(120)
      })
   })
})

// The store and tag rollup cards (D82) are manage/group-card.ts's dialogs
// (manage/group-card.test.ts); the Manage face opens them — the strip's
// "Manage feeds" title the store card, a tag caption that tag's — and the
// Filter face never does. The feed card is the editor's
// (manage/feed-editor.test.ts, manage/feed-health.test.ts), not a card here.
describe("the store and tag cards (from the Manage face)", () => {
   const allBtn = () => $<HTMLButtonElement>(".srr-picker-all") // the Filter face's title = All
   const storeBtn = () => $(".srr-picker-title-manage") // the Manage face's title = the store card
   const caption = (tag: string) => $(`.srr-picker-filter a.srr-manage-caption[data-value="${tag}"]`)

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
      picker.openManage()
      caption("w:x").dispatchEvent(click())
      expect(groupCard.openTagCard).toHaveBeenCalledWith("w:x")
   })

   it("a tag caption opens that tag's card, never a pick or the editor", async () => {
      const a = feed({ id: 1, title: "A", tag: "news" })
      data.db.feeds = { 1: a }
      data.groupFeedsByTag.mockReturnValue({ tagged: new Map([["news", [a]]]), sortedTags: ["news"], untagged: [] })
      const picker = await mount()
      picker.openManage()
      caption("news").dispatchEvent(click())
      expect(groupCard.openTagCard).toHaveBeenCalledWith("news")
      expect(groupCard.openStoreCard).not.toHaveBeenCalled()
      expect(hooks.onSelect).not.toHaveBeenCalled()
      expect(feedEditor.editFeed).not.toHaveBeenCalled()
   })

   it("the header's Manage-feeds title opens the store card", async () => {
      const a = feed({ id: 1, title: "A", tag: "news" })
      data.db.feeds = { 1: a }
      data.groupFeedsByTag.mockReturnValue({ tagged: new Map([["news", [a]]]), sortedTags: ["news"], untagged: [] })
      const picker = await mount()
      picker.openManage()
      storeBtn().click()
      expect(groupCard.openStoreCard).toHaveBeenCalledTimes(1)
      expect(hooks.onSelect).not.toHaveBeenCalled() // a Manage-face tap never selects
      expect(feedEditor.editFeed).not.toHaveBeenCalled()
   })

   it("the Filter face opens no card: the Manage title is hidden there, the title's All and a tag header pick", async () => {
      const a = feed({ id: 1, title: "A", tag: "news" })
      data.db.feeds = { 1: a }
      data.groupFeedsByTag.mockReturnValue({ tagged: new Map([["news", [a]]]), sortedTags: ["news"], untagged: [] })
      const picker = await mount()
      picker.open()
      expect($$(".srr-manage-caption")).toHaveLength(0)
      expect(storeBtn().hidden).toBe(true)
      allBtn().click()
      expect(hooks.onSelect).toHaveBeenCalledWith("")
      $(".srr-picker-filter .srr-tag-header").dispatchEvent(click())
      expect(hooks.onSelect).toHaveBeenCalledWith("news")
      expect(groupCard.openStoreCard).not.toHaveBeenCalled()
      expect(groupCard.openTagCard).not.toHaveBeenCalled()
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
      expect(visible()).toEqual(["news", "1", "2", "3"])
      // Diacritic-insensitive, case-insensitive — the search fold, not a
      // hand-rolled toLowerCase.
      type("ambito")
      expect(visible()).toEqual(["2"])
      type("")
      expect(visible()).toEqual(["news", "1", "2", "3"])
   })

   it("a query matching no row shows the empty note; a tag header match shows (and expands) its whole group", async () => {
      threeFeeds()
      nav.savedCount.mockReturnValue(2) // the header's ★ is not a row, so "saved" matches nothing
      const picker = await mount()
      picker.open()
      type("saved")
      expect(visible()).toEqual([])
      expect($<HTMLElement>(".srr-picker-empty").hidden).toBe(false)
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
         expect(visible()).toEqual(["news", "1", "2", "3"])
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
      expect(visible()).toEqual(["news", "1", "2", "3"])
   })

   it("re-applies the live query to rows a re-render rebuilt", async () => {
      threeFeeds()
      const picker = await mount()
      picker.open()
      type("ambito")
      picker.render() // e.g. the Show-read flip or a count change
      expect(visible()).toEqual(["2"])
   })
})

// RDR9's remembered offset is the Manage face's alone since D97: the Filter
// and saved faces open at the current lane instead ("the sheet" above).
describe("scroll memory (RDR9, the Manage face)", () => {
   const rows = (extra: Feed[] = []) =>
      data.groupFeedsByTag.mockReturnValue({
         tagged: new Map(),
         sortedTags: [],
         untagged: [feed({ id: 1, title: "A" }), feed({ id: 2, title: "B" }), ...extra],
      })
   const el = () => $(".srr-picker-scroll")

   it("restores the last offset when the row set is unchanged", async () => {
      rows()
      const picker = await mount()
      picker.openManage()
      expect(el().scrollTop).toBe(0) // nothing remembered yet → land at top
      el().scrollTop = 120
      picker.close()
      picker.openManage()
      expect(el().scrollTop).toBe(120)
   })

   it("survives the Filter face opened and closed in between (spec §3.5)", async () => {
      rows()
      const picker = await mount()
      picker.openManage()
      el().scrollTop = 120
      picker.close()
      picker.open()
      el().scrollTop = 40 // the Filter face scrolled, then closed
      picker.close()
      picker.openManage()
      expect(el().scrollTop).toBe(120)
   })

   it("lands at the top when the row set changed under it", async () => {
      rows()
      const picker = await mount()
      picker.openManage()
      el().scrollTop = 120
      picker.close()
      rows([feed({ id: 3, title: "C" })]) // a store refresh added a feed
      picker.openManage()
      expect(el().scrollTop).toBe(0)
   })

   it("lands at the top when the view mode moved between two opens", async () => {
      // The face lists every feed whatever the mode, but the row signature
      // carries the mode (deliberately coarse): a flip lands at the top, the
      // safe side.
      rows()
      nav.isUnreadOnly.mockReturnValue(false)
      const picker = await mount()
      picker.openManage()
      el().scrollTop = 120
      picker.close()
      nav.isUnreadOnly.mockReturnValue(true)
      picker.openManage()
      expect(el().scrollTop).toBe(0)
   })

   it("never remembers an offset measured through a query", async () => {
      rows()
      const picker = await mount()
      picker.openManage()
      el().scrollTop = 120
      const input = $<HTMLInputElement>(".srr-picker-search-input")
      input.value = "a"
      input.dispatchEvent(new Event("input", { bubbles: true }))
      expect(el().scrollTop).toBe(0) // narrowing parks you at the top …
      el().scrollTop = 40 // … and this offset is into the NARROWED list
      picker.close()
      picker.openManage()
      expect(el().scrollTop).toBe(0)
   })

   it("clearing the query puts the list back where it was", async () => {
      rows()
      const picker = await mount()
      picker.openManage()
      el().scrollTop = 120
      const input = $<HTMLInputElement>(".srr-picker-search-input")
      input.value = "a"
      input.dispatchEvent(new Event("input", { bubbles: true }))
      expect(el().scrollTop).toBe(0)
      $(".srr-picker-search-clear").click()
      expect(el().scrollTop).toBe(120)
   })
})

// The keyword-watchlist lanes. In drr a rule is an ordered lane (RDR-22): its
// badge is its UNREAD hits — applied counts only (spec §4.4). The rule card
// went with the Info row mode (D82): a rule row is a lane and nothing more.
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

   it("a rule row has no card: the Manage face lists no WATCH group", async () => {
      data.watchRules.mockReturnValue({ hot: rule({ total: 5, unread: 3, since: 1000 }) })
      const picker = await mount()
      picker.openManage()
      expect($$(".srr-watch-group")).toHaveLength(0)
      expect($$("[data-value='w:hot']")).toHaveLength(0)
   })
})

// The Manage face (admin-integration design §4.6, D82): entered only through
// openManage(), left by closing the panel. Its own row set over the shared
// list container — every feed once under plain captions, the store card behind the header's "Manage feeds" title —
// with the header, the search box and the scroll memory swapped with it.
describe("the Manage face", () => {
   // The visible title: the All button on the Filter face, the plain span on Manage.
   const title = () => {
      const all = $<HTMLButtonElement>(".srr-picker-all")
      return all.hidden ? $(".srr-picker-title-manage").textContent : all.firstChild!.textContent
   }
   const input = () => $<HTMLInputElement>(".srr-picker-search-input")
   const rows = () => $$<HTMLAnchorElement>(".srr-picker-filter a.srr-manage-row")
   const captions = () => $$(".srr-picker-filter .srr-manage-caption")

   // One tagged feed, one untagged (id 0), something saved: every row kind the
   // Filter face has, so what the Manage face leaves out is visible.
   const mountRows = async () => {
      const a = feed({ id: 1, title: "A", tag: "news", url: "https://news.example.com/feed.xml" })
      const z = feed({ id: 0, title: "Zero", url: "http://zero.example.org/rss" })
      data.db.feeds = { 1: a, 0: z }
      data.groupFeedsByTag.mockReturnValue({ tagged: new Map([["news", [a]]]), sortedTags: ["news"], untagged: [z] })
      nav.savedCount.mockReturnValue(1)
      const picker = await mount()
      picker.openManage()
      return picker
   }

   it("openManage() shows the Manage header: title, Add feed…, no Show read, Find a feed…", async () => {
      const picker = await mountRows()
      expect(picker.isOpen()).toBe(true)
      expect(title()).toBe("Manage feeds")
      expect($(".srr-picker").classList.contains("srr-picker-managemode")).toBe(true)
      expect($<HTMLButtonElement>(".srr-picker-add").hidden).toBe(false)
      expect($<HTMLButtonElement>(".srr-picker-showread").hidden).toBe(true)
      expect($<HTMLButtonElement>(".srr-picker-saved").hidden).toBe(true) // something is saved, still hidden here
      expect($<HTMLButtonElement>(".srr-picker-all").hidden).toBe(true)
      expect($(".srr-picker-all-count").textContent).toBe("")
      expect(input().placeholder).toBe("Find a feed…")
   })

   it("open() after openManage() is the Filter face again (Review Focus 5)", async () => {
      const picker = await mountRows()
      picker.close()
      picker.open()
      expect(title()).toBe("All")
      expect($(".srr-picker").classList.contains("srr-picker-managemode")).toBe(false)
      expect($<HTMLButtonElement>(".srr-picker-add").hidden).toBe(true)
      expect($<HTMLButtonElement>(".srr-picker-showread").hidden).toBe(false)
      expect($<HTMLButtonElement>(".srr-picker-saved").hidden).toBe(false)
      expect($<HTMLButtonElement>(".srr-picker-all").hidden).toBe(false)
      expect(input().placeholder).toBe("Filter feeds…")
      // The Filter face's rows are back: the tag group with its toggle, no
      // captions or manage rows (All and ★ Saved live in the header).
      expect($$(".srr-picker-filter .srr-scope-chip")).toHaveLength(0)
      expect($$(".srr-picker-filter .srr-tag-toggle")).toHaveLength(1)
      expect(rows()).toHaveLength(0)
      expect(captions()).toHaveLength(0)
      // And a row tap picks again.
      $('.srr-picker-filter a[data-value="1"]').dispatchEvent(click())
      expect(hooks.onSelect).toHaveBeenCalledWith("1")
      expect(feedEditor.editFeed).not.toHaveBeenCalled()
   })

   it("lists captions and every feed once — no All-feeds row, scope chips, lanes, WATCH or counts", async () => {
      data.watchRules.mockReturnValue({ hot: rule({ total: 5, unread: 3 }) })
      seedUnread({ 1: 4, 0: 2 }, { news: [1] })
      await mountRows()
      expect($$('.srr-picker-filter a[data-value=""]')).toHaveLength(0)
      expect($$(".srr-picker-filter .srr-picker-scope")).toHaveLength(0)
      expect($(".srr-picker-filter").firstElementChild!.classList.contains("srr-tag-group")).toBe(true)
      expect($$('.srr-picker-filter a[data-value="~saved"]')).toHaveLength(0)
      expect($$(".srr-picker-filter .srr-watch-group")).toHaveLength(0)
      expect($$(".srr-picker-filter .srr-unread")).toHaveLength(0)
      expect($$(".srr-picker-filter .srr-tag-toggle")).toHaveLength(0)
      // Every feed exactly once, in render order: the tagged under its caption,
      // the untagged under "Untagged".
      expect(rows().map((r) => r.dataset.value)).toEqual(["1", "0"])
      expect($$('.srr-picker-filter a[data-value="1"]')).toHaveLength(1)
      // The captions: the tag's is a link with data-value, "Untagged" an inert div.
      const caps = captions()
      expect(caps.map((c) => c.textContent)).toEqual(["news", "Untagged"])
      expect(caps[0].tagName).toBe("A")
      expect(caps[0].dataset.value).toBe("news")
      expect(caps[0].classList.contains("srr-tag-header")).toBe(true)
      expect(caps[0].parentElement!.classList.contains("srr-tag-group")).toBe(true)
      expect(caps[1].tagName).toBe("DIV")
      expect(caps[1].dataset.value).toBeUndefined()
      // The tagged row is indented as a group member; the untagged one is not.
      expect(rows()[0].classList.contains("srr-tag-item")).toBe(true)
      expect(rows()[1].classList.contains("srr-tag-item")).toBe(false)
   })

   it("a feed row carries the source chip, the title and the URL's host; the raw URL when it does not parse", async () => {
      await mountRows()
      const [a, z] = rows()
      expect(a.querySelector(".srr-src-chip")).not.toBeNull()
      expect(a.querySelector(".srr-row-title")!.textContent).toBe("A")
      expect(a.querySelector(".srr-row-host")!.textContent).toBe("news.example.com")
      expect(z.querySelector(".srr-row-host")!.textContent).toBe("zero.example.org")
      expect(a.classList.contains("srr-feed-row")).toBe(true)
      expect(a.dataset.grade).toBeUndefined()
      expect(a.title).toBe("") // healthy: no tooltip, no aria cue
      // A URL that is not one: the host falls back to the raw string.
      const odd = feed({ id: 7, title: "Odd", url: "not a url" })
      data.db.feeds = { 7: odd }
      data.groupFeedsByTag.mockReturnValue({ tagged: new Map(), sortedTags: [], untagged: [odd] })
      const picker = await mount()
      picker.openManage()
      expect($(".srr-row-host").textContent).toBe("not a url")
   })

   it("a graded feed row wears the grade tint; its sentence rides the tooltip and the accessible name, not a line", async () => {
      const now = Math.floor(Date.now() / 1000)
      const broken = feed({ id: 1, title: "Broken", ferr: "boom 503" })
      const stale = feed({ id: 2, title: "Weekly", last_ok: now - 7 * 86400 })
      const dead = feed({ id: 3, title: "Gone", last_ok: now - 20 * 86400 })
      data.db.feeds = { 1: broken, 2: stale, 3: dead }
      data.groupFeedsByTag.mockReturnValue({ tagged: new Map(), sortedTags: [], untagged: [broken, stale, dead] })
      const picker = await mount()
      picker.openManage()
      const [b, s, d] = rows()
      expect(b.dataset.grade).toBe("crit")
      expect(b.title).toBe("boom 503")
      expect(b.getAttribute("aria-label")).toBe("Broken — feed error: boom 503")
      expect(s.dataset.grade).toBe("warn")
      expect(s.title).toBe("feed may be stale")
      expect(s.getAttribute("aria-label")).toBe("Weekly — feed may be stale")
      expect(d.dataset.grade).toBe("crit")
      expect(d.title).toBe("feed may be unavailable")
      expect(d.getAttribute("aria-label")).toBe("Gone — feed may be unavailable")
      for (const r of [b, s, d]) expect(r.querySelector(".srr-row-note")).toBeNull() // no line of its own
   })

   it("a feed row tap calls editFeed(id), not onSelect — feed 0 included; the header's title opens the store card", async () => {
      await mountRows()
      $('.srr-picker-filter a[data-value="1"]').dispatchEvent(click())
      expect(feedEditor.editFeed).toHaveBeenCalledWith(1)
      $('.srr-picker-filter a[data-value="0"]').dispatchEvent(click())
      expect(feedEditor.editFeed).toHaveBeenCalledWith(0)
      expect(feedEditor.editFeed).toHaveBeenCalledTimes(2)
      expect(hooks.onSelect).not.toHaveBeenCalled()
      expect(groupCard.openTagCard).not.toHaveBeenCalled() // no card for a feed
      expect(groupCard.openStoreCard).not.toHaveBeenCalled()
      expect($<HTMLButtonElement>(".srr-picker-title-manage").hidden).toBe(false)
      $(".srr-picker-title-manage").click()
      expect(groupCard.openStoreCard).toHaveBeenCalledTimes(1)
      expect(feedEditor.editFeed).toHaveBeenCalledTimes(2)
   })

   it("a tag caption tap opens the tag card; the Untagged caption is inert", async () => {
      await mountRows()
      captions()[1].dispatchEvent(click())
      expect(groupCard.openTagCard).not.toHaveBeenCalled()
      captions()[0].dispatchEvent(click())
      expect(groupCard.openTagCard).toHaveBeenCalledWith("news")
      expect(feedEditor.editFeed).not.toHaveBeenCalled()
      expect(hooks.onSelect).not.toHaveBeenCalled()
   })

   it("Add feed… calls addFeed", async () => {
      await mountRows()
      $(".srr-picker-add").click()
      expect(feedEditor.addFeed).toHaveBeenCalledTimes(1)
   })

   it("captions follow the grouping: none for an empty tag, Untagged only beside a tag (Review Focus 3)", async () => {
      // Only untagged feeds: no caption at all.
      const z = feed({ id: 0, title: "Zero" })
      data.db.feeds = { 0: z }
      data.groupFeedsByTag.mockReturnValue({ tagged: new Map(), sortedTags: [], untagged: [z] })
      let picker = await mount()
      picker.openManage()
      expect(captions()).toHaveLength(0)
      expect(rows().map((r) => r.dataset.value)).toEqual(["0"])
      // Only tagged feeds: the tag's caption, no "Untagged".
      const a = feed({ id: 1, title: "A", tag: "news" })
      data.db.feeds = { 1: a }
      data.groupFeedsByTag.mockReturnValue({ tagged: new Map([["news", [a]]]), sortedTags: ["news"], untagged: [] })
      picker = await mount()
      picker.openManage()
      expect(captions().map((c) => c.textContent)).toEqual(["news"])
      // A tag the grouping lists with no members never renders a caption.
      data.groupFeedsByTag.mockReturnValue({
         tagged: new Map([
            ["empty", []],
            ["news", [a]],
         ]),
         sortedTags: ["empty", "news"],
         untagged: [z],
      })
      picker = await mount()
      picker.openManage()
      expect(captions().map((c) => c.textContent)).toEqual(["news", "Untagged"])
   })

   it("lists a feed with no articles while unread-only is ON (Review Focus 1)", async () => {
      const empty = feed({ id: 4, title: "Never fetched", total: 0 })
      const read = feed({ id: 5, title: "All read", total: 3 })
      data.db.feeds = { 4: empty, 5: read }
      // The real groupFeedsByTag(false) would drop `empty`; the mock keeps
      // every feed, so the assertion is on the argument the face asked with.
      data.groupFeedsByTag.mockReturnValue({ tagged: new Map(), sortedTags: [], untagged: [empty, read] })
      nav.isUnreadOnly.mockReturnValue(true)
      seedUnread({}) // nothing unread anywhere
      const picker = await mount()
      picker.open()
      // The Filter face hides the fully-read row …
      expect($('.srr-picker-filter a[data-value="5"]').classList.contains("srr-hidden")).toBe(true)
      expect(data.groupFeedsByTag).toHaveBeenLastCalledWith(false)
      picker.close()
      picker.openManage()
      // … the Manage face asks for every feed and hides none of them.
      expect(data.groupFeedsByTag).toHaveBeenLastCalledWith(true)
      const listed = rows()
      expect(listed.map((r) => r.dataset.value)).toEqual(["4", "5"])
      for (const r of listed) expect(r.classList.contains("srr-hidden")).toBe(false)
      expect($$(".srr-picker-filter .srr-unread")).toHaveLength(0)
   })

   it("a Show-read flip while the face is up re-renders it unchanged (the mode never applies)", async () => {
      const picker = await mountRows()
      nav.isUnreadOnly.mockReturnValue(true)
      picker.render() // the pickerRows effect's repaint
      expect(title()).toBe("Manage feeds")
      expect(rows().map((r) => r.dataset.value)).toEqual(["1", "0"])
      for (const r of rows()) expect(r.classList.contains("srr-hidden")).toBe(false)
   })

   it("finds a feed by title, host or tag; the Untagged caption goes with its last row", async () => {
      await mountRows()
      const type = (v: string) => {
         input().value = v
         input().dispatchEvent(new Event("input", { bubbles: true }))
      }
      const shown = () =>
         rows()
            .filter((r) => !r.classList.contains("srr-qhidden"))
            .map((r) => r.dataset.value)
      type("zero.example") // the host
      expect(shown()).toEqual(["0"])
      expect(captions()[0].closest(".srr-tag-group")!.classList.contains("srr-qhidden")).toBe(true)
      expect(captions()[1].classList.contains("srr-qhidden")).toBe(false)
      type("news") // the tag: the caption matches, its whole group shows
      expect(shown()).toEqual(["1"])
      expect(captions()[0].closest(".srr-tag-group")!.classList.contains("srr-qhidden")).toBe(false)
      expect(captions()[1].classList.contains("srr-qhidden")).toBe(true) // no untagged row left under it
      type("nothing here")
      expect(shown()).toEqual([])
      expect($<HTMLElement>(".srr-picker-empty").hidden).toBe(false)
      type("")
      expect(shown()).toEqual(["1", "0"])
      expect(captions()[1].classList.contains("srr-qhidden")).toBe(false)
   })

   it("the scroll memo never crosses faces, and a Filter-face visit keeps the Manage offset", async () => {
      const picker = await mountRows()
      const el = $(".srr-picker-scroll")
      el.scrollTop = 120
      picker.close()
      picker.open() // the Filter face opens at its lane (All: the top), never at a memo
      expect(el.scrollTop).toBe(0)
      el.scrollTop = 80
      picker.close()
      picker.openManage() // and back: the Filter offset does not apply here, and did not overwrite this face's
      expect(el.scrollTop).toBe(120)
      el.scrollTop = 60
      picker.close()
      picker.openManage() // the same face, the same rows: restored
      expect(el.scrollTop).toBe(60)
   })
})

// The category face (design §6.4, D136): with the device's mode on,
// the Filter face lists the topic tree instead of the tags and feeds.
describe("the category face", () => {
   // news (1) ⊃ spain (2), world (3); sport (4); No category is c:none.
   const TREE = [
      { id: 1, name: "news", depth: 0 },
      { id: 2, name: "spain", depth: 1 },
      { id: 3, name: "world", depth: 1 },
      { id: 4, name: "sport", depth: 0 },
   ]
   const counts: Record<string, number> = { "c:1": 5, "c:2": 3, "c:3": 2, "c:4": 0, "c:none": 1 }
   beforeEach(() => {
      nav.isCategoryMode.mockReturnValue(true)
      data.categories.mockReturnValue(TREE)
      nav.laneCount.mockImplementation((k) => counts[k] ?? 0)
      // A feed and a tag the tag face would show: the category face has neither.
      const f = feed({ id: 1, title: "Alpha", tag: "news" })
      data.db.feeds = { 1: f }
      data.groupFeedsByTag.mockReturnValue({ tagged: new Map([["news", [f]]]), sortedTags: ["news"], untagged: [] })
   })
   const values = () => $$("[data-value]").map((a) => a.dataset.value)
   const text = (v: string) => $(`[data-value="${v}"]`).querySelector(".srr-row-title")!.textContent

   it("lists the branches depth first, each branch with children folding, then No category; no tag, no feed", async () => {
      const picker = await mount()
      picker.open()
      expect(values()).toEqual(["c:1", "c:2", "c:3", "c:4", "c:none"])
      expect($$(".srr-tag-group")).toHaveLength(1) // sport has no children: a plain row
      expect($$(".srr-tag-group")[0].querySelectorAll(".srr-tag-item")).toHaveLength(2)
      expect($$(".srr-feed-row")).toHaveLength(0)
      expect(text("c:1")).toBe("news")
      expect(text("c:2")).toBe("spain") // the tree gives the context, not "news › spain"
      expect(text("c:none")).toBe("No category")
      expect($(`[data-value="c:1"]`).querySelector(".srr-unread")!.textContent).toBe("×5")
      expect($(`[data-value="c:2"]`).querySelector(".srr-unread")!.textContent).toBe("×3")
      expect($(`[data-value="c:4"]`).querySelector(".srr-unread")).toBeNull() // zero shows no badge
      expect($(`[data-value="c:none"]`).querySelector(".srr-unread")!.textContent).toBe("×1")
      expect($(".srr-picker-filter").lastElementChild!.className).toBe("srr-picker-empty") // the query's note
      expect([...$(".srr-picker-filter").children].filter((n) => n.matches("a")).at(-1)).toBe(
         $(`[data-value="c:none"]`),
      )
   })

   it("a branch tap picks its lane; groups fold, and open on the branch holding the active lane", async () => {
      const picker = await mount()
      picker.open()
      expect($$(".srr-tag-group")[0].classList.contains("srr-tag-collapsed")).toBe(true)
      $(`[data-value="c:4"]`).dispatchEvent(click())
      expect(hooks.onSelect).toHaveBeenCalledWith("c:4")
      $$(".srr-tag-toggle")[0].dispatchEvent(click())
      expect($$(".srr-tag-group")[0].classList.contains("srr-tag-collapsed")).toBe(false)
      nav.getCurrentFilterKey.mockReturnValue("c:3")
      picker.render()
      expect($$(".srr-tag-group")[0].classList.contains("srr-tag-collapsed")).toBe(false)
      expect($(`[data-value="c:3"]`).classList.contains("srr-active")).toBe(true)
   })

   it("with Show read off a fully read branch hides unless it is or holds the active lane", async () => {
      nav.isUnreadOnly.mockReturnValue(true)
      const picker = await mount()
      picker.open()
      expect($(`[data-value="c:4"]`).classList.contains("srr-hidden")).toBe(true)
      expect($(`[data-value="c:none"]`).classList.contains("srr-hidden")).toBe(false)
      counts["c:3"] = 0
      picker.render()
      expect($(`[data-value="c:3"]`).classList.contains("srr-hidden")).toBe(true)
      nav.getCurrentFilterKey.mockReturnValue("c:3")
      picker.render()
      expect($(`[data-value="c:3"]`).classList.contains("srr-hidden")).toBe(false)
      nav.getCurrentFilterKey.mockReturnValue("c:4")
      picker.render()
      expect($(`[data-value="c:4"]`).classList.contains("srr-hidden")).toBe(false)
      counts["c:3"] = 2
   })

   // offers ⊃ clothes ⊃ shoes, shirts; offers ⊃ home; the mockup's shape.
   describe("nested branches", () => {
      const DEEP = [
         { id: 10, name: "offers", depth: 0 },
         { id: 11, name: "clothes", depth: 1 },
         { id: 12, name: "shoes", depth: 2 },
         { id: 13, name: "shirts", depth: 2 },
         { id: 14, name: "home", depth: 1 },
      ]
      const group = (v: string) => $(`[data-value="${v}"]`).closest<HTMLElement>(".srr-tag-group")!
      const collapsed = (v: string) => group(v).classList.contains("srr-tag-collapsed")
      // Display is CSS's; the tree says what hides: a collapsed ancestor.
      const visible = (v: string) => {
         const a = $(`[data-value="${v}"]`)
         return !a.classList.contains("srr-hidden") && !a.closest(".srr-tag-collapsed > *:not(.srr-tag-header)")
      }
      beforeEach(() => {
         data.categories.mockReturnValue(DEEP)
         Object.assign(counts, { "c:10": 6, "c:11": 4, "c:12": 3, "c:13": 1, "c:14": 2 })
      })

      it("every branch with children folds at its own level, collapsed unless it holds the active lane", async () => {
         const picker = await mount()
         picker.open()
         expect($$(".srr-tag-group")).toHaveLength(2) // offers, clothes; home and the leaves are rows
         expect($$(".srr-tag-toggle")).toHaveLength(2)
         expect([collapsed("c:10"), collapsed("c:11")]).toEqual([true, true])
         expect(visible("c:11")).toBe(false)
         $(`[data-value="c:10"] .srr-tag-toggle`).dispatchEvent(click())
         expect([collapsed("c:10"), collapsed("c:11"), visible("c:11"), visible("c:12")]).toEqual([
            false,
            true,
            true,
            false,
         ])
         $(`[data-value="c:11"] .srr-tag-toggle`).dispatchEvent(click())
         expect([collapsed("c:11"), visible("c:12")]).toEqual([false, true])
         // Collapsing clothes leaves offers open and hides shoes.
         $(`[data-value="c:11"] .srr-tag-toggle`).dispatchEvent(click())
         expect([collapsed("c:10"), collapsed("c:11"), visible("c:14"), visible("c:12")]).toEqual([
            false,
            true,
            true,
            false,
         ])
         // The active lane opens every ancestor, not the branch itself.
         nav.getCurrentFilterKey.mockReturnValue("c:12")
         picker.render()
         expect([collapsed("c:10"), collapsed("c:11"), visible("c:12")]).toEqual([false, false, true])
         nav.getCurrentFilterKey.mockReturnValue("c:11")
         picker.render()
         expect([collapsed("c:10"), collapsed("c:11")]).toEqual([false, true])
      })

      // A repaint of the open sheet (the pickerRows effect: a threshold step, a
      // Show-read flip, a count change) rebuilds the rows; the folds made on it
      // survive the rebuild, as the saved face's open groups do. A lane moved
      // under the open sheet (★) and a fresh open start from the rule again.
      it("a repaint keeps the folds made on the open sheet; a moved lane and a fresh open start from the rule", async () => {
         const picker = await mount()
         picker.open()
         $(`[data-value="c:10"] .srr-tag-toggle`).dispatchEvent(click())
         expect(collapsed("c:10")).toBe(false)
         picker.render() // the same lane: a repaint
         expect([collapsed("c:10"), collapsed("c:11")]).toEqual([false, true])
         // The branch holding the active lane opens by the rule, and a fold made
         // over it holds through the repaints too.
         nav.getCurrentFilterKey.mockReturnValue("c:12")
         picker.render()
         expect([collapsed("c:10"), collapsed("c:11")]).toEqual([false, false])
         $(`[data-value="c:11"] .srr-tag-toggle`).dispatchEvent(click())
         picker.render()
         expect([collapsed("c:10"), collapsed("c:11")]).toEqual([false, true])
         // A fresh open: the rule's folds, the active lane's ancestors open.
         picker.close()
         picker.open()
         expect([collapsed("c:10"), collapsed("c:11")]).toEqual([false, false])
      })

      it("Show read off hides a fully read node with its subtree, unless it is or holds the active lane", async () => {
         nav.isUnreadOnly.mockReturnValue(true)
         Object.assign(counts, { "c:11": 0, "c:12": 0, "c:13": 0 })
         const picker = await mount()
         picker.open()
         expect(group("c:11").classList.contains("srr-hidden")).toBe(true)
         expect(group("c:10").classList.contains("srr-hidden")).toBe(false)
         nav.getCurrentFilterKey.mockReturnValue("c:12")
         picker.render()
         expect(group("c:11").classList.contains("srr-hidden")).toBe(false)
         expect($(`[data-value="c:12"]`).classList.contains("srr-hidden")).toBe(false)
         expect($(`[data-value="c:13"]`).classList.contains("srr-hidden")).toBe(true)
         Object.assign(counts, { "c:10": 0, "c:14": 0 })
         nav.getCurrentFilterKey.mockReturnValue("")
         picker.render()
         expect(group("c:10").classList.contains("srr-hidden")).toBe(true) // and its subtree with it
      })

      it("the row search finds a nested row and expands its ancestors while filtering", async () => {
         const picker = await mount()
         picker.open()
         const input = $<HTMLInputElement>(".srr-picker-search-input")
         input.value = "shoes"
         input.dispatchEvent(new Event("input"))
         const shown = $$("[data-value]").filter((a) => !a.closest(".srr-qhidden"))
         expect(shown.map((a) => a.dataset.value)).toEqual(["c:10", "c:11", "c:12"])
         expect([group("c:10"), group("c:11")].map((g) => g.classList.contains("srr-qexpand"))).toEqual([true, true])
         // A matching header shows its whole subtree.
         input.value = "clothes"
         input.dispatchEvent(new Event("input"))
         expect(
            $$("[data-value]")
               .filter((a) => !a.closest(".srr-qhidden"))
               .map((a) => a.dataset.value),
         ).toEqual(["c:10", "c:11", "c:12", "c:13"])
      })
   })

   it("the Watch group follows the tree and No category closes the list", async () => {
      data.watchRules.mockReturnValue({ apple: rule({ unread: 1 }) })
      nav.watchUnread.mockReturnValue(1)
      const picker = await mount()
      picker.open()
      expect(values()).toEqual(["c:1", "c:2", "c:3", "c:4", "w:apple", "c:none"])
   })

   it("a flat tree (no branch has children) still lists No category after its categories", async () => {
      data.categories.mockReturnValue([
         { id: 1, name: "news", depth: 0 },
         { id: 4, name: "sport", depth: 0 },
      ])
      const picker = await mount()
      picker.open()
      expect(values()).toEqual(["c:1", "c:4", "c:none"])
      expect(text("c:none")).toBe("No category")
   })

   it("an empty tree shows the pointer to Categories…, or says sorting is off without a key", async () => {
      data.categories.mockReturnValue([])
      const picker = await mount()
      picker.open()
      expect($(".srr-picker-note").textContent).toBe("No categories yet. Add them in Categories…")
      expect(values()).toEqual([])
      data.categorySorting.mockReturnValue(false)
      picker.render()
      expect($(".srr-picker-note").textContent).toBe("Sorting is off: drr has no API key configured.")
   })

   it("sorting off shows its note above the tree's rows, branches and No category still listed", async () => {
      data.categorySorting.mockReturnValue(false)
      const picker = await mount()
      picker.open()
      const note = $(".srr-picker-note")
      expect(note.textContent).toBe("Sorting is off: drr has no API key configured.")
      expect(values()).toEqual(["c:1", "c:2", "c:3", "c:4", "c:none"])
      const first = $(`[data-value="c:1"]`)
      expect(note.compareDocumentPosition(first) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
      data.categorySorting.mockReturnValue(true)
      picker.render()
      expect($(".srr-picker-note")).toBeNull()
   })

   it("the row search filters the tree's rows", async () => {
      const picker = await mount()
      picker.open()
      const input = $<HTMLInputElement>(".srr-picker-search-input")
      input.value = "spa"
      input.dispatchEvent(new Event("input"))
      const shown = $$("[data-value]").filter((a) => !a.closest(".srr-qhidden"))
      // The group stays on its matching member; its header is just the group's label.
      expect(shown.map((a) => a.dataset.value)).toEqual(["c:1", "c:2"])
      expect($(`[data-value="c:3"]`).classList.contains("srr-qhidden")).toBe(true)
   })

   it("the saved face lists no rows in category mode", async () => {
      nav.getCurrentFilterKey.mockReturnValue(nav.SAVED_TOKEN)
      nav.savedCount.mockReturnValue(2)
      data.watchRules.mockReturnValue({ apple: rule() })
      const picker = await mount()
      picker.open()
      expect(values()).toEqual([])
      expect($(".srr-picker-note")).toBeNull()
   })

   it("the Manage face is unchanged, and the mode off renders the tags again", async () => {
      const picker = await mount()
      picker.openManage()
      expect(values()).toEqual(["news", "1"])
      nav.isCategoryMode.mockReturnValue(false)
      picker.open()
      expect(values()).toEqual(["news", "1"])
   })
})
