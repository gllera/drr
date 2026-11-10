import { afterEach, beforeEach, describe, expect, it, vi } from "vitest"
import type { PageReq } from "./core-types"
import { API_VERSION } from "./format.gen"
import { FakeServer, type NewArticle } from "./testkit/fake-server"
import { refreshVia } from "./testkit/refresh"

// Every test gets fresh modules (state.ts holds module state) and a fake
// server behind the real transport (step-5 design §13.1).
let s: FakeServer
let state: typeof import("./state")
let api: typeof import("./api")
let model: typeof import("./model")

// Feeds 0 (tag "news") and 1; ids 0..7, feed id % 2; 1 and 6 read (so each
// feed has 3 unread); 2 hits "apple"; 3 is ★ Saved.
function fixture(): FakeServer {
   const f = new FakeServer().feed(0, { tag: "news" }).feed(1).rule("apple")
   const cards: NewArticle[] = []
   for (let id = 0; id < 8; id++)
      cards.push({ f: id % 2, t: `Story ${id}`, read: id === 1 || id === 6, hits: id === 2 ? ["apple"] : [] })
   f.commit(cards)
   f.setSaved(3, true)
   f.requests.length = 0
   return f
}

const FIRST_UNREAD: PageReq = { lane: "all", unread: false, cursor: { at: "first_unread" } }
const urls = (): string[] => s.requests.map((r) => r.url)

beforeEach(async () => {
   vi.resetModules()
   localStorage.clear()
   s = fixture()
   vi.stubGlobal("fetch", s.fetch)
   state = await import("./state")
   api = await import("./api")
   model = await import("./model")
})

afterEach(() => {
   vi.useRealTimers()
   vi.unstubAllGlobals()
})

async function boot(landing: import("./state").BootLanding = {}): Promise<void> {
   await state.init(landing)
   state.bootDone()
   s.requests.length = 0
}

describe("boot (§4.4)", () => {
   it("without a persisted instance sends only the state, installs it and persists the instance", async () => {
      await state.init({ list: FIRST_UNREAD, article: 3 })
      expect(s.requests).toEqual([{ method: "GET", url: "/api/state" }]) // no validator: it matches the preload
      expect(state.db.instance).toBe("inst-1")
      expect(state.db.feeds[0]).toMatchObject({ id: 0, tag: "news", total: 4, unread: 3 })
      expect(state.db.feeds[1]).toMatchObject({ id: 1, total: 4, unread: 3 })
      expect(state.instance()).toBe("inst-1")
      expect(state.countsRgen()).toBe(s.rgen)
      expect(localStorage.getItem("drr-instance")).toBe("inst-1")
      expect(model.instance()).toBe("inst-1")
      expect(model.stateRev()).toBe(1)
      expect(api.apiUrl("/api/list")).toBe("/api/list?i=inst-1")
   })

   it("with a persisted instance sends the landing list and article beside the state; the first route consumes them once", async () => {
      localStorage.setItem("drr-instance", "inst-1")
      const held = s.hold(/^GET \/api\/state/)
      const done = state.init({ list: FIRST_UNREAD, article: 3 })
      await vi.waitFor(() => expect(s.requests).toHaveLength(3))
      expect(urls()).toEqual([
         "/api/state",
         "/api/list?lane=all&unread=0&at=first_unread&i=inst-1",
         "/api/article/3?i=inst-1",
      ])
      held.release()
      await done
      const page = await state.listPage(FIRST_UNREAD)
      expect(page).toMatchObject({ at: { id: 0 } })
      await expect(state.loadArticle(3)).resolves.toMatchObject({ f: 1, t: "Story 3" })
      expect(s.requests).toHaveLength(3)
      await state.listPage(FIRST_UNREAD)
      expect(s.requests).toHaveLength(4)
   })

   it("memoizes a saved landing by its canonical URL", async () => {
      localStorage.setItem("drr-instance", "inst-1")
      await state.init({ list: { saved: true } })
      expect(urls()).toEqual(["/api/state", "/api/list?lane=saved&i=inst-1"])
      await state.listSaved()
      expect(s.requests).toHaveLength(2)
   })

   it("boots a search lane with one at=newest page (D88)", async () => {
      localStorage.setItem("drr-instance", "inst-1")
      const req: PageReq = {
         lane: "search",
         search: { q: "story", scope: null },
         unread: false,
         cursor: { at: "newest" },
      }
      await state.init({ list: req })
      expect(urls()).toEqual(["/api/state", "/api/list?lane=search&q=story&unread=0&at=newest&i=inst-1"])
      const p = (await state.listPage(req)) as { cards: Array<{ id: number }> }
      expect(s.requests).toHaveLength(2)
      expect(p.cards.length).toBeGreaterThan(0)
   })

   it("sends an at=first_unread landing only once listAfter (the outbox drain) settles", async () => {
      localStorage.setItem("drr-instance", "inst-1")
      let drained!: (v: boolean) => void
      const done = state.init({ list: FIRST_UNREAD, listAfter: new Promise<boolean>((r) => (drained = r)) })
      await vi.waitFor(() => expect(state.db.instance).toBe("inst-1"))
      expect(urls()).toEqual(["/api/state"])
      drained(false)
      await done
      expect(urls()).toEqual(["/api/state", "/api/list?lane=all&unread=0&at=first_unread&i=inst-1"])
   })

   it("drops the memo when the persisted instance was replaced, and the first route refetches with the new one", async () => {
      localStorage.setItem("drr-instance", "old")
      await state.init({ list: FIRST_UNREAD })
      await state.listPage(FIRST_UNREAD)
      expect(urls()).toEqual([
         "/api/state",
         "/api/list?lane=all&unread=0&at=first_unread&i=old",
         "/api/list?lane=all&unread=0&at=first_unread&i=inst-1",
      ])
      expect(localStorage.getItem("drr-instance")).toBe("inst-1")
   })

   it("keeps a memoized 404 or 410 (the server's answer) and refetches a memoized network failure", async () => {
      localStorage.setItem("drr-instance", "inst-1")
      s.delete([5])
      s.failNext(/article\/4\?/, { network: true })
      for (const id of [5, 99, 4]) {
         vi.resetModules()
         state = await import("./state")
         s.requests.length = 0
         await state.init({ article: id })
         expect(s.requests).toHaveLength(2)
      }
      await expect(state.loadArticle(4)).resolves.toMatchObject({ t: "Story 4" })
      expect(s.requests).toHaveLength(3) // the network failure was refetched

      vi.resetModules()
      state = await import("./state")
      s.requests.length = 0
      await state.init({ article: 5 })
      await expect(state.loadArticle(5)).rejects.toBeInstanceOf(state.GoneError)
      expect(s.requests).toHaveLength(2) // the 410 was consumed from the memo

      vi.resetModules()
      state = await import("./state")
      s.requests.length = 0
      await state.init({ article: 99 })
      await expect(state.loadArticle(99)).rejects.toMatchObject({ kind: "http", status: 404 })
      expect(s.requests).toHaveLength(2)
   })

   it("refetches a memoized transient answer: a 503 is no answer (RDR-04)", async () => {
      localStorage.setItem("drr-instance", "inst-1")
      s.failNext(/article\/4\?/, { status: 503, body: '{"error":"timeout"}' })
      await state.init({ article: 4 })
      expect(s.requests).toHaveLength(2)
      await expect(state.loadArticle(4)).resolves.toMatchObject({ t: "Story 4" })
      expect(s.requests).toHaveLength(3)
   })

   it("bootDone drops what the first route did not consume", async () => {
      localStorage.setItem("drr-instance", "inst-1")
      await state.init({ article: 3 })
      state.bootDone()
      await state.loadArticle(3)
      expect(urls()).toEqual(["/api/state", "/api/article/3?i=inst-1", "/api/article/3?i=inst-1"])
   })

   it("raises TooNewError on a state whose v is above API_VERSION, installing nothing", async () => {
      s.failNext(/state/, { status: 200, body: JSON.stringify({ ...s.state(), v: API_VERSION + 1 }) })
      const e = await state.init({}).catch((x: unknown) => x)
      expect(e).toBeInstanceOf(state.TooNewError)
      expect((e as Error).message).toBe(
         `This reader is older than the server (API v${API_VERSION + 1}, supported v${API_VERSION}) — reload to update.`,
      )
      expect(state.db.instance).toBe("")
   })
})

describe("adoption (§4.2)", () => {
   it("the poll sends the ETag it holds; a 304 is unchanged and writes nothing", async () => {
      await boot()
      const rev = model.stateRev()
      const tag = s.etag()
      await expect(refreshVia(state)).resolves.toBe("unchanged")
      expect(s.requests).toEqual([{ method: "GET", url: "/api/state", ifNoneMatch: tag }])
      expect(model.stateRev()).toBe(rev)
   })

   // D122: the poll is a fetch that adopts nothing, then a synchronous adopt
   // (refresh.ts batches the adopt with nav's reconciliation).
   it("fetchState adopts nothing and answers null for a 304; adoptState installs what it fetched", async () => {
      await boot()
      const before = state.db
      const rev = model.stateRev()
      s.commit([{ f: 0 }])
      const polled = await state.fetchState()
      expect([state.db, model.stateRev(), state.db.last_id]).toEqual([before, rev, 7])
      expect(state.adoptState(polled)).toBe("replaced")
      expect([state.db === before, model.stateRev(), state.db.last_id]).toEqual([false, rev + 1, 8])
      await expect(state.fetchState()).resolves.toBeNull()
      expect(state.adoptState(null)).toBe("unchanged")
      expect(model.stateRev()).toBe(rev + 1)
   })

   it("a polled state whose v is above API_VERSION raises TooNewError and adopts nothing", async () => {
      await boot()
      const before = state.db
      s.commit([{ f: 0 }])
      s.failNext(/state/, { status: 200, body: JSON.stringify({ ...s.state(), v: API_VERSION + 1 }) })
      await expect(refreshVia(state)).rejects.toBeInstanceOf(state.TooNewError)
      expect(state.db).toBe(before)
      expect(state.db.last_id).toBe(7)
   })

   it("a new instance replaces everything and resets countsRgen to the incoming rgen", async () => {
      await boot()
      state.applyCounts("mark", 40, {}, {})
      const old = state.db
      s.reimport()
      await expect(refreshVia(state)).resolves.toBe("instance")
      expect(state.db).not.toBe(old)
      expect([state.db.instance, state.countsRgen(), model.instance()]).toEqual(["inst-2", 1, "inst-2"])
      expect(localStorage.getItem("drr-instance")).toBe("inst-2")
      await state.listPage(FIRST_UNREAD)
      expect(s.requests.at(-1)?.url).toBe("/api/list?lane=all&unread=0&at=first_unread&i=inst-2")
   })

   it("a higher gen at rgen ≥ countsRgen replaces the object, counts included", async () => {
      await boot()
      const old = state.db
      s.commit([{ f: 0 }])
      s.markRead([0], true)
      await expect(refreshVia(state)).resolves.toBe("replaced")
      expect(state.db).not.toBe(old)
      expect(state.db.feeds[0]).toMatchObject({ total: 5, unread: 3 })
      expect(state.db.last_id).toBe(8)
      expect(state.countsRgen()).toBe(s.rgen)
   })

   it("a higher gen below countsRgen keeps the resident read state of feeds and rules both hold", async () => {
      await boot()
      state.applyCounts("mark", 99, { 0: 0 }, { apple: 0 })
      state.applySavedOp(0, true, 99)
      s.feed(2, { title: "New" })
      s.commit([{ f: 2 }, { f: 0 }])
      s.feeds.set(0, { ...s.feeds.get(0)!, title: "Renamed" })
      await expect(refreshVia(state)).resolves.toBe("replaced")
      expect(state.db.feeds[0]).toMatchObject({ title: "Renamed", total: 5, unread: 0 })
      expect(state.db.feeds[2]).toMatchObject({ title: "New", total: 1, unread: 1 })
      expect(state.db.watch.apple).toMatchObject({ unread: 0, total: 1 })
      expect(state.db.saved).toEqual([3, 0])
      expect(state.countsRgen()).toBe(99)
   })

   it("an rgen or fetched_at move at the same gen updates in place: counts, saved and health", async () => {
      await boot()
      const old = state.db
      s.markRead([0], true)
      s.setSaved(2, true)
      s.feeds.set(0, { ...s.feeds.get(0)!, ferr: "boom", fail_streak: 2, title: "ignored until the next gen" })
      await expect(refreshVia(state)).resolves.toBe("inplace")
      expect(state.db).toBe(old)
      expect(state.db.feeds[0]).toMatchObject({ unread: 2, ferr: "boom", fail_streak: 2, title: "Feed 0" })
      expect(state.db.saved).toEqual([3, 2])
      expect(state.countsRgen()).toBe(s.rgen)
   })

   it("in place below countsRgen still applies health and fetched_at, but not counts or saved", async () => {
      await boot()
      state.applyCounts("mark", 99, { 0: 42 }, {})
      s.markRead([0], true)
      s.setSaved(2, true)
      s.fetchedAt++
      s.feeds.set(0, { ...s.feeds.get(0)!, ferr: "x" })
      await expect(refreshVia(state)).resolves.toBe("inplace")
      expect(state.db.feeds[0]).toMatchObject({ unread: 42, ferr: "x" })
      expect(state.db.saved).toEqual([3])
      expect(state.db.fetched_at).toBe(s.fetchedAt)
      expect(state.countsRgen()).toBe(99)
   })
})

// The category counts (D136) follow every adoption rule the feeds'
// and the rules' do: branch -1 is "No category", state's `uncategorized`.
describe("category counts", () => {
   function sorted(): FakeServer {
      const f = fixture().category(0, "offers").category(1, "shoes", 0)
      f.sort([
         { id: 0, cats: [1] },
         { id: 2, cats: [0] },
         { id: 4, cats: [] },
      ])
      f.requests.length = 0
      return f
   }

   beforeEach(() => {
      s = sorted()
      vi.stubGlobal("fetch", s.fetch)
   })

   it("installs the tree, No category, csort and cgen with the state", async () => {
      s.csort = true
      s.cgen = 3
      await boot()
      expect(state.db.categories).toEqual({
         0: { name: "offers", parent: -1, pos: 0, total: 2, unread: 2, ut: [2, 0, 0, 0, 0] },
         1: { name: "shoes", parent: 0, pos: 0, total: 1, unread: 1, ut: [1, 0, 0, 0, 0] },
      })
      expect([state.db.uncategorized, state.db.csort, state.db.cgen]).toEqual([
         { total: 1, unread: 1, ut: [1, 0, 0, 0, 0] },
         true,
         3,
      ])
   })

   it("a mark response's cat moves the branches it names and No category; one the state lists not, nothing", async () => {
      await boot()
      const h = state.countsRgen()
      expect(state.applyCounts("mark", h + 1, {}, {}, { 0: 1, [-1]: 0, 7: 5 })).toBe(true)
      expect([state.db.categories[0].unread, state.db.categories[1].unread, state.db.uncategorized.unread]).toEqual([
         1, 1, 0,
      ])
      expect(state.db.categories[7]).toBeUndefined()
      expect(state.applyCounts("mark", h + 1, {}, {}, { 0: 0 })).toBe(false) // not above countsRgen
      expect(state.db.categories[0].unread).toBe(1)
   })

   it("in place at rgen ≥ countsRgen takes the state's category counts, csort and cgen", async () => {
      await boot()
      const old = state.db
      s.markRead([0, 4], true)
      s.csort = true
      await expect(refreshVia(state)).resolves.toBe("inplace")
      expect(state.db).toBe(old)
      expect([state.db.categories[0].unread, state.db.categories[1].unread, state.db.uncategorized.unread]).toEqual([
         1, 0, 0,
      ])
      expect(state.db.csort).toBe(true)
   })

   it("a replacement below countsRgen keeps the resident category counts of every branch both hold", async () => {
      await boot()
      const none: [number, number, number, number, number] = [0, 0, 0, 0, 0]
      state.applyCounts("mark", 99, {}, {}, { 0: 0, [-1]: 0 }, { cut: { 0: none, [-1]: none } })
      s.category(2, "music")
      s.sort([{ id: 6, cats: [2] }])
      await expect(refreshVia(state)).resolves.toBe("replaced")
      expect(state.db.categories[0]).toMatchObject({ total: 2, unread: 0, ut: none })
      expect(state.db.categories[1]).toMatchObject({ total: 1, unread: 1, ut: [1, 0, 0, 0, 0] })
      expect(state.db.categories[2]).toMatchObject({ name: "music", total: 1, unread: 0 }) // 6 is read
      // The buckets ride with the unread count they sum to (D189).
      expect(state.db.uncategorized).toEqual({ total: 1, unread: 0, ut: none })
   })

   it("a server older than this reader's API minor reads as an empty tree", async () => {
      const old: Record<string, unknown> = { ...s.state() }
      for (const k of ["categories", "uncategorized", "csort", "cgen", "rprof"]) delete old[k]
      s.failNext(/state/, { status: 200, body: JSON.stringify(old) })
      await boot()
      expect([state.db.categories, state.db.uncategorized, state.db.csort, state.db.cgen, state.db.rprof]).toEqual([
         {},
         { total: 0, unread: 0, ut: [0, 0, 0, 0, 0] },
         false,
         0,
         false, // no profile: relevance is off (D189)
      ])
      expect(state.applyCounts("mark", state.countsRgen() + 1, {}, {})).toBe(true) // a response with no cat
   })
})

describe("counts and saved", () => {
   it("a state applies at rgen ≥ countsRgen, a mark response only at rgen > countsRgen", async () => {
      await boot()
      const h = state.countsRgen()
      expect(state.applyCounts("mark", h, { 0: 1 }, {})).toBe(false)
      expect(state.applyCounts("state", h, { 0: 2 }, {})).toBe(true)
      expect(state.db.feeds[0].unread).toBe(2)
      expect(state.applyCounts("mark", h + 1, { 0: 3 }, { apple: 0 })).toBe(true)
      expect([state.db.feeds[0].unread, state.db.watch.apple.unread, state.countsRgen()]).toEqual([3, 0, h + 1])
      expect(state.applyCounts("state", h, { 0: 9 }, {})).toBe(false)
   })

   it("a saved ack lands at once, raises countsRgen, and an older state cannot drop the star", async () => {
      await boot()
      const rev = model.stateRev()
      state.applySavedOp(4, true, 50)
      state.applySavedOp(4, true, 50)
      expect(state.db.saved).toEqual([3, 4])
      expect(model.stateRev()).toBe(rev + 2)
      s.commit([{ f: 1 }])
      await refreshVia(state)
      expect(state.db.saved).toEqual([3, 4])
      state.applySavedOp(3, false, 51)
      expect(state.db.saved).toEqual([4])
   })
})

// The relevance tiers (D189): the threshold rides every list
// request after unread, and the per-tier unread buckets (`ut`, [unscored,
// skip, maybe, read, must]) follow every rule the unread counts follow.
describe("relevance tiers", () => {
   type UT = [number, number, number, number, number]
   // Tier id % 4: 0 skip, 1 maybe, 2 read, 3 must, then again. Feed 0's
   // unread are 0, 2 and 4 (tiers 0, 2, 0); feed 1's 3, 5 and 7 (3, 1, 3);
   // "apple"'s, 2 (tier 2).
   function tiered(): void {
      for (const a of s.articles) a.tier = a.id % 4
   }

   it("spells tier= after unread when the threshold is above 0, and nothing at 0", async () => {
      await boot()
      await state.listPage({ lane: "all", unread: true, tier: 2, cursor: { at: "newest" } })
      await state.listPage({ lane: "all", unread: false, tier: 0, cursor: { at: "newest" } })
      await state.listPage({
         lane: "search",
         search: { q: "story", scope: "t:news" },
         unread: false,
         tier: 3,
         cursor: { before: 7 },
      })
      expect(urls()).toEqual([
         "/api/list?lane=all&unread=1&tier=2&at=newest&i=inst-1",
         "/api/list?lane=all&unread=0&at=newest&i=inst-1",
         "/api/list?lane=search&q=story&scope=t%3Anews&unread=0&tier=3&before=7&i=inst-1",
      ])
   })

   it("installs rprof and the buckets; a mark's ut, wut and cut replace those of the keys they name", async () => {
      s.setProfile("I follow example things")
      tiered()
      s.category(0, "offers").sort([{ id: 2, cats: [0] }])
      await boot()
      expect(state.db.rprof).toBe(true)
      expect([state.db.feeds[0].ut, state.db.feeds[1].ut, state.db.watch.apple.ut]).toEqual([
         [0, 2, 0, 1, 0],
         [0, 0, 1, 0, 2],
         [0, 0, 0, 1, 0],
      ])
      expect([state.db.categories[0].ut, state.db.uncategorized.ut]).toEqual([
         [0, 0, 0, 1, 0],
         [0, 0, 0, 0, 0],
      ])
      const zero: UT = [0, 0, 0, 0, 0]
      const ok = state.applyCounts(
         "mark",
         state.countsRgen() + 1,
         { 0: 2 },
         { apple: 0 },
         { 0: 0 },
         {
            ut: { 0: [0, 2, 0, 0, 0], 9: [1, 0, 0, 0, 0] },
            wut: { apple: zero },
            cut: { 0: zero, [-1]: [0, 1, 0, 0, 0] },
         },
      )
      expect(ok).toBe(true)
      expect([state.db.feeds[0].ut, state.db.feeds[1].ut, state.db.feeds[9]]).toEqual([
         [0, 2, 0, 0, 0],
         [0, 0, 1, 0, 2], // not named: kept
         undefined, // a feed the state lists not: nothing
      ])
      expect([state.db.watch.apple.ut, state.db.categories[0].ut, state.db.uncategorized.ut]).toEqual([
         zero,
         zero,
         [0, 1, 0, 0, 0], // −1 is No category
      ])
      // A mark that does not apply (not above countsRgen) moves no bucket either.
      expect(state.applyCounts("mark", state.countsRgen(), {}, {}, {}, { ut: { 1: zero } })).toBe(false)
      expect(state.db.feeds[1].ut).toEqual([0, 0, 1, 0, 2])
   })

   it("a profile set or cleared moves gen, so a replacement takes rprof; an in-place adoption takes the buckets", async () => {
      await boot()
      expect(state.db.rprof).toBe(false)
      s.setProfile("I follow example things")
      await expect(refreshVia(state)).resolves.toBe("replaced")
      expect(state.db.rprof).toBe(true)
      const old = state.db
      tiered()
      s.markRead([2], true)
      await expect(refreshVia(state)).resolves.toBe("inplace")
      expect(state.db).toBe(old)
      expect(state.db.rprof).toBe(true)
      expect(state.db.feeds[0]).toMatchObject({ unread: 2, ut: [0, 2, 0, 0, 0] })
      expect(state.db.watch.apple).toMatchObject({ unread: 0, ut: [0, 0, 0, 0, 0] })
      s.setProfile("")
      await expect(refreshVia(state)).resolves.toBe("replaced")
      expect(state.db.rprof).toBe(false)
   })

   it("a replacement below countsRgen keeps each feed's and rule's resident buckets with its unread", async () => {
      await boot()
      const kept: UT = [0, 0, 0, 0, 0]
      state.applyCounts("mark", 99, { 0: 0 }, { apple: 0 }, {}, { ut: { 0: kept }, wut: { apple: kept } })
      s.commit([{ f: 1 }])
      await expect(refreshVia(state)).resolves.toBe("replaced")
      expect(state.db.feeds[0]).toMatchObject({ unread: 0, ut: kept })
      expect(state.db.watch.apple).toMatchObject({ unread: 0, ut: kept })
      expect(state.db.feeds[1]).toMatchObject({ unread: 3, ut: [3, 0, 0, 0, 0] }) // 8 is new, but 99 > its rgen
   })
})

describe("the request wrappers", () => {
   it("spell every request canonically, i last", async () => {
      await boot()
      await state.listPage({ lane: "t:news", unread: true, cursor: { before: 5 } })
      await state.listPage({ lane: "all", unread: false, cursor: { at: 3 }, limit: 1 })
      await state.listPage({ lane: "w:apple", unread: false, cursor: { after: 0 } })
      await state.listSaved()
      await state.listPage({
         lane: "search",
         search: { q: "story 2", scope: "t:news" },
         unread: false,
         cursor: { before: 7 },
         limit: 1,
      })
      expect(urls()).toEqual([
         "/api/list?lane=t%3Anews&unread=1&before=5&i=inst-1",
         "/api/list?lane=all&unread=0&at=3&limit=1&i=inst-1",
         "/api/list?lane=w%3Aapple&unread=0&after=0&i=inst-1",
         "/api/list?lane=saved&i=inst-1",
         "/api/list?lane=search&q=story%202&scope=t%3Anews&unread=0&before=7&limit=1&i=inst-1",
      ])
   })

   it("a 412 rejects with InstanceChangedError and asks for a refresh", async () => {
      await boot()
      const want = vi.fn()
      state.onRefreshWanted(want)
      s.reimport()
      await expect(state.listPage(FIRST_UNREAD)).rejects.toBeInstanceOf(state.InstanceChangedError)
      await expect(state.loadArticle(0)).rejects.toBeInstanceOf(state.InstanceChangedError)
      expect(want).toHaveBeenCalledTimes(2)
   })

   it("a 410 rejects with GoneError carrying the id; a 404 stays an http error", async () => {
      await boot()
      s.delete([0])
      const e = await state.loadArticle(0).catch((x: unknown) => x)
      expect(e).toBeInstanceOf(state.GoneError)
      expect((e as InstanceType<typeof state.GoneError>).id).toBe(0)
      await expect(state.loadArticle(8)).rejects.toMatchObject({ kind: "http", status: 404 })
   })

   it("a page, saved or search answer naming a gen above ours asks for a refresh", async () => {
      await boot()
      const want = vi.fn()
      state.onRefreshWanted(want)
      await state.listPage(FIRST_UNREAD)
      expect(want).not.toHaveBeenCalled()
      s.commit([{ f: 0 }])
      await state.listPage(FIRST_UNREAD)
      await state.listSaved()
      await state.listPage({
         lane: "search",
         search: { q: "story", scope: null },
         unread: false,
         cursor: { at: "newest" },
      })
      expect(want).toHaveBeenCalledTimes(3)
   })

   it("keeps 32 parsed articles; prefetch warms them; an instance change clears them", async () => {
      await boot()
      state.prefetchArticles([0, 1])
      await vi.waitFor(() => expect(s.requests).toHaveLength(2))
      await state.loadArticle(0)
      await state.loadArticle(1)
      expect(s.requests).toHaveLength(2)
      s.reimport()
      await refreshVia(state)
      await state.loadArticle(0)
      expect(s.requests.at(-1)?.url).toBe("/api/article/0?i=inst-2")
   })

   it("times a wrapped request against the caller's deadline", async () => {
      await boot()
      vi.useFakeTimers()
      s.failNext(/list/, { hang: true })
      const p = state.listPage(FIRST_UNREAD, { deadline: Date.now() + 1_000 }).catch((x: unknown) => x)
      await vi.advanceTimersByTimeAsync(1_000)
      expect(await p).toMatchObject({ kind: "timeout" })
   })

   it("bounds a load that joins a slot already in flight by the caller's own deadline", async () => {
      await boot()
      vi.useFakeTimers()
      s.failNext(/article\/0\?/, { hang: true })
      state.prefetchArticles([0]) // armed with the full API_TIMEOUT_MS
      await vi.advanceTimersByTimeAsync(20_000)
      let settled = false
      const p = state
         .loadArticle(0, { deadline: Date.now() + 1_000 })
         .catch((x: unknown) => x)
         .finally(() => (settled = true))
      await vi.advanceTimersByTimeAsync(999)
      expect(settled).toBe(false)
      await vi.advanceTimersByTimeAsync(1)
      expect(settled).toBe(true)
      expect(await p).toMatchObject({ kind: "timeout" })
      await expect(state.loadArticle(0, { deadline: Date.now() })).rejects.toMatchObject({ kind: "timeout" })
      expect(s.requests).toHaveLength(1) // both joined the prefetch's request
   })
})

describe("the saved/sf pair (D84)", () => {
   it("keeps sf beside saved from boot on, and savedFeedOf zips them", async () => {
      await boot()
      expect([state.db.saved, state.db.sf]).toEqual([[3], [1]]) // 3 is on feed 1
      expect([state.savedFeedOf(3), state.savedFeedOf(0), state.savedFeedOf(99)]).toEqual([1, -1, -1])
   })

   it("a saved ack appends −1 (the feed is unknown until the next state); an unsave removes the matching slot", async () => {
      await boot()
      state.applySavedOp(4, true, 50)
      expect([state.db.saved, state.db.sf, state.savedFeedOf(4)]).toEqual([[3, 4], [1, -1], -1])
      state.applySavedOp(4, true, 50) // a repeat changes nothing
      expect(state.db.sf).toEqual([1, -1])
      state.applySavedOp(3, false, 51)
      expect([state.db.saved, state.db.sf, state.savedFeedOf(3), state.savedFeedOf(4)]).toEqual([[4], [-1], -1, -1])
   })

   it("an in-place state carries the pair, and a replacement older than counts keeps the resident pair", async () => {
      await boot()
      s.setSaved(2, true) // feed 0
      await expect(refreshVia(state)).resolves.toBe("inplace")
      expect([state.db.saved, state.db.sf, state.savedFeedOf(2)]).toEqual([[3, 2], [1, 0], 0])
      state.applyCounts("mark", 99, {}, {})
      s.commit([{ f: 1 }]) // a new gen, below the counts we hold
      s.setSaved(0, true)
      await expect(refreshVia(state)).resolves.toBe("replaced")
      expect([state.db.saved, state.db.sf]).toEqual([
         [3, 2],
         [1, 0],
      ])
   })

   it("a state whose sf is shorter than saved, or absent, adopts without throwing: −1 past the shorter array", async () => {
      await boot()
      s.setSaved(2, true)
      s.setSaved(0, true)
      const body = s.state()
      s.failNext(/state/, { status: 200, body: JSON.stringify({ ...body, sf: body.sf.slice(0, 1) }) })
      await expect(refreshVia(state)).resolves.toBe("inplace")
      expect(state.db.saved).toEqual([3, 2, 0])
      expect([state.savedFeedOf(3), state.savedFeedOf(2), state.savedFeedOf(0)]).toEqual([1, -1, -1])
      const noSf: Partial<ReturnType<typeof s.state>> = { ...s.state(), rgen: body.rgen + 1 }
      delete noSf.sf
      s.failNext(/state/, { status: 200, body: JSON.stringify(noSf) })
      await expect(refreshVia(state)).resolves.toBe("inplace")
      expect([state.db.sf, state.savedFeedOf(3)]).toEqual([[], -1])
      s.reimport()
      s.setSaved(5, true)
      const next = s.state()
      s.failNext(/state/, { status: 200, body: JSON.stringify({ ...next, sf: undefined }) })
      await expect(refreshVia(state)).resolves.toBe("instance")
      expect([state.db.saved, state.db.sf, state.savedFeedOf(5)]).toEqual([[3, 2, 0, 5], [], -1])
   })
})
