// manage/group-card.ts: a feed group's rollup (D82), the store's (Settings ›
// Store & data) and a tag's (Settings › Feeds, sub tag:<tag>),
// D206. Every value is the resident state's, read when the
// rollup is drawn; the sections that draw it are settings/store.test.ts's and
// settings/feeds.test.ts's. Here it is drawn directly into the document.

import { beforeEach, describe, expect, it, vi } from "vitest"
import type { Feed } from "../data"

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

const overviewMod = vi.hoisted(() => ({
   overview: vi.fn<() => unknown>(() => null),
   loadOverview: vi.fn<() => Promise<unknown>>(async () => null),
}))
vi.mock("./overview", () => overviewMod)

import { buildGroupInfo } from "./group-card"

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
const tick = () => new Promise((r) => setTimeout(r, 0))
const settle = async () => {
   for (let i = 0; i < 10; i++) await tick()
}
// The rollup's rows, label → value.
const infoRows = () =>
   new Map($$(".srr-info-grid dt").map((dt) => [dt.textContent, dt.nextElementSibling!.textContent]))
// Draw a rollup in place of whatever the document held: the store's (every
// feed in the resident state, its unread nav.allUnread()), as Settings ›
// Store & data draws it, or a tag's members.
const drawStore = () => {
   document.body.replaceChildren(buildGroupInfo(Object.values(data.db.feeds), true, nav.allUnread()))
}
const drawTag = (members: Feed[], unread: number) => {
   document.body.replaceChildren(buildGroupInfo(members, false, unread))
}

// One tagged feed, one untagged (id 0).
const seedStore = () => {
   const a = feed({ id: 1, title: "A", tag: "news" })
   const z = feed({ id: 0, title: "Zero" })
   data.db.feeds = { 1: a, 0: z }
   data.groupFeedsByTag.mockReturnValue({ tagged: new Map([["news", [a]]]), sortedTags: ["news"], untagged: [z] })
}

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

describe("the store rollup's Sorting line", () => {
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
      drawStore()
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

describe("a tag's rollup", () => {
   it("rolls up the tag's members only — no store-wide rows", () => {
      const a = feed({ id: 1, title: "A", tag: "news", total: 8, cb: 1_000, ab: 500 })
      const b = feed({ id: 2, title: "B", tag: "news", ferr: "boom", cb: 234 })
      const other = feed({ id: 3, title: "C" })
      data.db.feeds = { 1: a, 2: b, 3: other }
      data.groupFeedsByTag.mockReturnValue({
         tagged: new Map([["news", [a, b]]]),
         sortedTags: ["news"],
         untagged: [other],
      })
      drawTag([a, b], 5)
      const rows = infoRows()
      expect(rows.get("Feeds")).toBe("2") // the tag's members, not the whole store
      expect(rows.get("Articles")).toBe("9") // live totals: 8 + 1
      expect(rows.get("Stored content")).toBe("1234B")
      expect(rows.get("Stored assets")).toBe("500B")
      expect(rows.get("Healthy")).toBe("1")
      expect(rows.get("Error")).toBe("1")
      // Store-wide-only rows stay off a tag's rollup.
      expect(rows.has("Tags")).toBe(false)
      expect(rows.has("Saved")).toBe(false)
      expect(rows.has("Last fetch")).toBe(false)
      expect(rows.get("Unread")).toBe("5") // the number it is given, at once
   })

   it("counts every member it is given, a feed with no articles too", () => {
      const a = feed({ id: 1, title: "A", tag: "news", total: 3 })
      const empty = feed({ id: 2, title: "Never fetched", tag: "news", total: 0 })
      drawTag([a, empty], 0)
      expect(infoRows().get("Feeds")).toBe("2")
      expect(infoRows().get("Articles")).toBe("3")
   })
})

describe("the store rollup", () => {
   it("rolls up every feed — inventory, health census, live unread", () => {
      const a = feed({ id: 1, title: "A", tag: "news", total: 8, cb: 1_000_000, ab: 500_000 })
      const b = feed({ id: 2, title: "B", ferr: "boom", cb: 234_000 }) // crit; total 1
      data.db.feeds = { 1: a, 2: b }
      nav.savedCount.mockReturnValue(3)
      nav.allUnread.mockReturnValue(5)
      drawStore()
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
      // Engine internals stay off the reader-facing rollup.
      expect(rows.has("Generation")).toBe(false)
      expect(rows.has("Latest packs")).toBe(false)
      expect(rows.has("Search index")).toBe(false)
      expect(rows.get("Unread")).toBe("5") // nav.allUnread(), at once
   })

   it("shows a Stale census row", () => {
      const lastOk = Math.floor(Date.now() / 1000) - 7 * 86400
      data.db.feeds = { 3: feed({ id: 3, title: "Weekly", last_ok: lastOk }) } // warn, no ferr
      drawStore()
      const rows = infoRows()
      expect(rows.get("Healthy")).toBe("0")
      expect(rows.get("Stale")).toBe("1") // one warn feed → census "Stale" row
      expect(rows.has("Error")).toBe(false) // no crit feed → the Error row stays absent
   })

   it("carries no action: no Fetch all, no per-feed Fetch now, no link", () => {
      seedStore()
      drawStore()
      expect($$("button")).toHaveLength(0)
      expect($$("a")).toHaveLength(0) // admin.html is gone (design §4.4)
   })

   it("shows Last fetch and, past 6 h, the pulse alert", () => {
      seedStore()
      const t = Math.floor(Date.now() / 1000) - 7 * 3600
      data.lastFetchedAt.mockReturnValue(t)
      drawStore()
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
      drawStore()
      expect(infoRows().get("Last fetch")).toBe(`D${t} (ago${t}) Fresh`)
      expect($(".srr-info-health").dataset.grade).toBeUndefined()
      expect($$(".srr-info-error")).toHaveLength(0)
      data.lastFetchedAt.mockReturnValue(0)
      drawStore()
      expect(infoRows().get("Last fetch")).toBe("Never Overdue")
      expect($(".srr-info-health").dataset.grade).toBe("crit")
      expect($(".srr-info-error").textContent).toBe("store never fetched — fetch loop may be down")
   })
})
