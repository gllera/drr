// manage/group-card.ts: the Manage face's store and tag rollup cards (D82),
// read-only dialogs on dialog.ts's mechanism (D127). Every value on a card
// is the resident state's, read when the card opens; the store card alone
// acts (Fetch all, Maintenance…). The picker opens them (picker.test.ts pins
// which tap opens which); here they are opened directly.

import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest"
import type { Feed } from "../data"
import { shimDialog } from "../testkit/dialog"

const data = vi.hoisted(() => ({
   db: { feeds: {} as Record<number, Feed> },
   groupFeedsByTag: vi.fn(() => ({
      tagged: new Map<string, Feed[]>(),
      sortedTags: [] as string[],
      untagged: [] as Feed[],
   })),
   lastFetchedAt: vi.fn(() => 0),
}))
vi.mock("../data", () => data)

const nav = vi.hoisted(() => ({
   savedCount: vi.fn(() => 0),
   tagUnread: vi.fn<(tag: string) => number>(() => 0),
   allUnread: vi.fn<() => number>(() => 0),
}))
vi.mock("../nav", () => nav)

// Deterministic pure-fn stand-ins so the rows are stable; the element factory
// is the real one.
vi.mock("../fmt", async (importOriginal) => ({
   el: (await importOriginal<typeof import("../fmt")>()).el,
   formatDate: (t: number) => `D${t}`,
   timeAgoProse: (t: number) => `ago${t}`,
   formatBytes: (n: number) => `${n}B`,
   // The real body — feedGrade's age arithmetic is what the census asserts.
   ageSince: (unix: number) => Math.max(0, Math.floor(Date.now() / 1000) - unix),
}))
vi.mock("../refresh", () => ({ requestRefresh: vi.fn() }))

// The one "Fetch all" runner and the Maintenance dialog, mocked at the
// boundary: what the card asks for is the assertion.
const manageFetch = vi.hoisted(() => ({
   fetchAll: vi.fn<typeof import("./fetch").fetchAll>(async () => ({ feeds: 0, failed: 0, fresh: 0, error: "" })),
   fetchAllRunning: vi.fn(() => false),
}))
vi.mock("./fetch", () => manageFetch)
const maintenance = vi.hoisted(() => ({ showMaintenanceDialog: vi.fn<() => Promise<void>>(async () => {}) }))
vi.mock("./maintenance", () => maintenance)
const config = vi.hoisted(() => ({ showConfigDialog: vi.fn<() => Promise<void>>(async () => {}) }))
vi.mock("./config", () => config)

const overviewMod = vi.hoisted(() => ({
   overview: vi.fn<() => unknown>(() => null),
   loadOverview: vi.fn<() => Promise<unknown>>(async () => null),
}))
vi.mock("./overview", () => overviewMod)

import { closeDialog } from "../dialog"
import { openStoreCard, openTagCard } from "./group-card"

// A feed as /api/state lists it: healthy, one live article, nothing unread,
// no stored bytes.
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

const $ = <T extends HTMLElement>(sel: string) => document.querySelector<T>(sel)!
const $$ = <T extends HTMLElement>(sel: string) => [...document.querySelectorAll<T>(sel)]
const key = (el: EventTarget, k: string) =>
   el.dispatchEvent(new KeyboardEvent("keydown", { key: k, bubbles: true, cancelable: true }))
const press = (el: Element) => {
   el.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true, cancelable: true }))
   el.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true }))
}
const tick = () => new Promise((r) => setTimeout(r, 0))
const settle = async () => {
   for (let i = 0; i < 10; i++) await tick()
}
// The card's rows, label → value.
const infoRows = () =>
   new Map($$(".srr-info-grid dt").map((dt) => [dt.textContent, dt.nextElementSibling!.textContent]))
const card = () => document.querySelector<HTMLDialogElement>("dialog.srr-info-dialog")

// One tagged feed, one untagged (id 0).
const seedStore = () => {
   const a = feed({ id: 1, title: "A", tag: "news" })
   const z = feed({ id: 0, title: "Zero" })
   data.db.feeds = { 1: a, 0: z }
   data.groupFeedsByTag.mockReturnValue({ tagged: new Map([["news", [a]]]), sortedTags: ["news"], untagged: [z] })
}

beforeAll(shimDialog)

beforeEach(() => {
   vi.clearAllMocks()
   document.body.replaceChildren()
   data.db.feeds = {}
   data.groupFeedsByTag.mockReturnValue({ tagged: new Map(), sortedTags: [], untagged: [] })
   data.lastFetchedAt.mockReturnValue(0)
   nav.savedCount.mockReturnValue(0)
   nav.tagUnread.mockReturnValue(0)
   nav.allUnread.mockReturnValue(0)
})

afterEach(() => {
   const d = card()
   if (d) closeDialog(d)
})

describe("the store card's Sorting line", () => {
   const sorting = (over: object) => ({
      enabled: true,
      last_ok: 0,
      failures: 0,
      last_error: "",
      config_error: "",
      unsortable: 0,
      ...over,
   })
   const open = async (s: object | null, treeTags = ["tech"]) => {
      overviewMod.overview.mockReturnValue(
         s && { sorting: s, categories: [], tree_sources: { tags: treeTags, feeds: [] } },
      )
      seedStore()
      openStoreCard()
      await settle()
      return infoRows().get("Sorting")
   }
   it("reads off without a sorter", async () => {
      expect(await open(sorting({ enabled: false }))).toBe("off")
   })
   it("reads off · no sources with a sorter and nothing claimed (D138)", async () => {
      expect(await open(sorting({}), [])).toBe("off · no sources")
   })
   it("reads ok with the last success's age", async () => {
      expect(await open(sorting({ last_ok: Math.floor(Date.now() / 1000) - 7200 }))).toBe("ok · last sorted 2h ago")
   })
   it("reads the last error with the unsortable count", async () => {
      expect(await open(sorting({ failures: 2, last_error: "overloaded", unsortable: 3 }))).toBe(
         "overloaded · 3 unsortable",
      )
   })
   it("has no Sorting row when the overview cannot be read", async () => {
      overviewMod.loadOverview.mockRejectedValueOnce(new Error("down"))
      expect(await open(null)).toBeUndefined()
   })
})

describe("the card dialog", () => {
   it("is a native <dialog> on the reader's shell, named by its title, focus on its ✕", () => {
      seedStore()
      const modal = vi.spyOn(HTMLDialogElement.prototype, "showModal")
      const d = openStoreCard()
      expect(d.tagName).toBe("DIALOG")
      expect(d.classList.contains("srr-dialog")).toBe(true)
      expect(d.open).toBe(true)
      expect(modal.mock.contexts).toEqual([d])
      expect(d.getAttribute("aria-label")).toBe("All feeds")
      expect(d.querySelector(".srr-dialog-card .srr-info-head .srr-info-title")!.textContent).toBe("All feeds")
      expect(document.activeElement).toBe(d.querySelector(".srr-info-close"))
      modal.mockRestore()
   })

   it("closes on its ✕, on Escape and on a press outside the card, and is removed", () => {
      seedStore()
      openStoreCard()
      $(".srr-info-close").click()
      expect(card()).toBeNull()
      openStoreCard()
      key($(".srr-info-close"), "Escape")
      expect(card()).toBeNull()
      const d = openStoreCard()
      press($(".srr-info-card")) // inside the card: stays open
      expect(d.open).toBe(true)
      press(d) // on the shell, outside the card
      expect(card()).toBeNull()
   })

   it("hands focus back to its opener", () => {
      seedStore()
      const opener = document.createElement("button")
      document.body.append(opener)
      opener.focus()
      openStoreCard()
      key($(".srr-info-close"), "Escape")
      expect(document.activeElement).toBe(opener)
   })
})

describe("the tag card", () => {
   it("rolls up the tag's members only — no store-wide rows, no actions", () => {
      const a = feed({ id: 1, title: "A", tag: "news", total: 8, cb: 1_000, ab: 500 })
      const b = feed({ id: 2, title: "B", tag: "news", ferr: "boom", cb: 234 })
      const other = feed({ id: 3, title: "C" })
      data.db.feeds = { 1: a, 2: b, 3: other }
      data.groupFeedsByTag.mockReturnValue({
         tagged: new Map([["news", [a, b]]]),
         sortedTags: ["news"],
         untagged: [other],
      })
      nav.tagUnread.mockImplementation((tag) => (tag === "news" ? 5 : 0))
      openTagCard("news")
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
      expect($$(".srr-info-actions")).toHaveLength(0) // the store card alone acts
   })

   it("describes the feeds the Manage face lists: every member, empty ones too", () => {
      const a = feed({ id: 1, title: "A", tag: "news", total: 3 })
      const empty = feed({ id: 2, title: "Never fetched", tag: "news", total: 0 })
      data.db.feeds = { 1: a, 2: empty }
      data.groupFeedsByTag.mockReturnValue({
         tagged: new Map([["news", [a, empty]]]),
         sortedTags: ["news"],
         untagged: [],
      })
      openTagCard("news")
      expect(data.groupFeedsByTag).toHaveBeenCalledWith(true)
      expect(infoRows().get("Feeds")).toBe("2")
   })

   it("opens no card for a tag with no member", () => {
      expect(openTagCard("gone")).toBeNull()
      expect(card()).toBeNull()
   })
})

describe("the store card", () => {
   it("rolls up every feed — inventory, health census, live unread", () => {
      const a = feed({ id: 1, title: "A", tag: "news", total: 8, cb: 1_000_000, ab: 500_000 })
      const b = feed({ id: 2, title: "B", ferr: "boom", cb: 234_000 }) // crit; total 1
      data.db.feeds = { 1: a, 2: b }
      nav.savedCount.mockReturnValue(3)
      nav.allUnread.mockReturnValue(5)
      openStoreCard()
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
   })

   it("shows a Stale census row", () => {
      const lastOk = Math.floor(Date.now() / 1000) - 7 * 86400
      data.db.feeds = { 3: feed({ id: 3, title: "Weekly", last_ok: lastOk }) } // warn, no ferr
      openStoreCard()
      const rows = infoRows()
      expect(rows.get("Healthy")).toBe("0")
      expect(rows.get("Stale")).toBe("1") // one warn feed → census "Stale" row
      expect(rows.has("Error")).toBe(false) // no crit feed → the Error row stays absent
   })

   it("acts (Fetch all, Maintenance…, Configuration…) and carries no per-feed Fetch now", () => {
      seedStore()
      openStoreCard()
      expect($$(".srr-info-actions button").map((b) => b.textContent)).toEqual([
         "Fetch all",
         "Maintenance…",
         "Configuration…",
      ])
      expect($(".srr-info-actions")).toBe($(".srr-info-body").lastElementChild)
      expect($$(".srr-info-fetch")).toHaveLength(0)
      expect($$(".srr-info-actions a")).toHaveLength(0) // admin.html is gone (design §4.4)
   })

   it("shows Last fetch and, past 6 h, the pulse alert", () => {
      seedStore()
      const t = Math.floor(Date.now() / 1000) - 7 * 3600
      data.lastFetchedAt.mockReturnValue(t)
      openStoreCard()
      // The Store section comes first, then the rollup.
      expect($$(".srr-info-sec-title").map((h) => h.textContent)).toEqual(["Store", "Content", "Health"])
      expect(infoRows().get("Last fetch")).toBe(`D${t} (ago${t}) Stale`)
      expect($(".srr-info-health").dataset.grade).toBe("warn")
      expect($(".srr-info-error").textContent).toMatch(/^last fetch 7h ago — fetch loop may be down$/)
   })

   it("a fresh store shows no alert; a never-fetched store with feeds is overdue", () => {
      seedStore()
      const t = Math.floor(Date.now() / 1000) - 60
      data.lastFetchedAt.mockReturnValue(t)
      openStoreCard()
      expect(infoRows().get("Last fetch")).toBe(`D${t} (ago${t}) Fresh`)
      expect($(".srr-info-health").dataset.grade).toBeUndefined()
      expect($$(".srr-info-error")).toHaveLength(0)
      $(".srr-info-close").click()
      data.lastFetchedAt.mockReturnValue(0)
      openStoreCard()
      expect(infoRows().get("Last fetch")).toBe("Never Overdue")
      expect($(".srr-info-health").dataset.grade).toBe("crit")
      expect($(".srr-info-error").textContent).toBe("store never fetched — fetch loop may be down")
   })
})

describe("Fetch all on the store card", () => {
   const fetchAllBtn = () => $<HTMLButtonElement>(".srr-info-fetchall")
   const openStore = () => {
      seedStore()
      data.lastFetchedAt.mockReturnValue(Math.floor(Date.now() / 1000))
      return openStoreCard()
   }

   it("streams, and the readout counts", async () => {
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
      openStore()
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

   // The cycle runs under the server's fetch loop, not the request (D104):
   // Cancel only stops this stream, and the readout says the cycle runs on.
   it("Cancel while running aborts the stream's signal and says the cycle runs on", async () => {
      manageFetch.fetchAll.mockImplementationOnce(async (hd, s) => {
         hd.onFeed?.({ id: 1, title: "A", new: 1 })
         await new Promise<void>((r) => s?.addEventListener("abort", () => r()))
         return { feeds: 1, failed: 0, fresh: 1, error: "cancelled" }
      })
      openStore()
      const btn = fetchAllBtn()
      btn.click()
      await tick()
      expect(btn.textContent).toBe("Cancel")
      btn.click() // cancels; no second cycle starts
      await settle()
      expect(manageFetch.fetchAll).toHaveBeenCalledTimes(1)
      expect($(".srr-info-new").textContent).toBe(
         "Stopped watching after 1 feeds, 1 new: the cycle runs on to its end on the server",
      )
      expect(btn.textContent).toBe("Fetch all")
   })

   it("a refused Fetch all (a cycle already running) shows the error in place and stays usable", async () => {
      manageFetch.fetchAll.mockRejectedValueOnce(new Error("a fetch is already running"))
      const d = openStore()
      fetchAllBtn().click()
      await settle()
      expect($(".srr-info-error").textContent).toBe("a fetch is already running")
      expect($$(".srr-info-new")).toHaveLength(0)
      expect(fetchAllBtn().textContent).toBe("Fetch all")
      expect(d.open).toBe(true)
   })

   it("a cycle-level error rides the readout's result and an error box", async () => {
      manageFetch.fetchAll.mockResolvedValueOnce({ feeds: 3, failed: 0, fresh: 4, error: "the fetch failed" })
      openStore()
      fetchAllBtn().click()
      await settle()
      expect($(".srr-info-new").textContent).toBe("Fetched 3 feeds, 4 new")
      expect($(".srr-info-error").textContent).toBe("the fetch failed")
   })

   it("closing the card mid-cycle stops the stream and paints nothing after", async () => {
      let signal: AbortSignal | undefined
      manageFetch.fetchAll.mockImplementationOnce(async (_hd, s) => {
         signal = s
         await new Promise<void>((r) => s?.addEventListener("abort", () => r()))
         return { feeds: 0, failed: 0, fresh: 0, error: "cancelled" }
      })
      const d = openStore()
      const line = () => d.querySelector(".srr-info-new")
      fetchAllBtn().click()
      await tick()
      expect(signal?.aborted).toBe(false)
      $(".srr-info-close").click()
      expect(signal?.aborted).toBe(true)
      expect(d.isConnected).toBe(false)
      await settle()
      expect(line()!.textContent).toBe("Fetching…") // the result never painted
   })

   it("Maintenance… closes the card and opens the dialog", () => {
      openStore()
      $(".srr-info-maint").click()
      expect(card()).toBeNull()
      expect(maintenance.showMaintenanceDialog).toHaveBeenCalledTimes(1)
   })

   // D204: the whole configuration's editor, closing the card for
   // the reason Maintenance… does (its numbers would go stale beneath it).
   it("Configuration… closes the card and opens the dialog", () => {
      openStore()
      $(".srr-info-config").click()
      expect(card()).toBeNull()
      expect(config.showConfigDialog).toHaveBeenCalledTimes(1)
      expect(maintenance.showMaintenanceDialog).not.toHaveBeenCalled()
   })
})
