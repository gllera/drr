// The data.ts facade over the real state.ts and transport, against the fake
// server (step-5 design §4.5, §13.2: data tests use the fake server, never a
// mock of the module under test). Fresh modules per test: state.ts holds the
// resident state.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest"
import { FakeServer, type NewArticle } from "./testkit/fake-server"
import { refreshVia } from "./testkit/refresh"

let s: FakeServer
let data: typeof import("./data")
let state: typeof import("./state")

// Feeds 0 ("Zeta", tag "news"), 1 ("Alpha", tag "news"), 2 ("Mid", untagged)
// and 3 (no articles, tag "empty"); ids 0..5 on feeds 0, 1, 2 in turn; 1 is
// read; 4 hits "apple". Feed 0 and id 0 exist: no id is ever tested for truth.
function fixture(): FakeServer {
   const f = new FakeServer()
      .feed(0, { title: "Zeta", tag: "news" })
      .feed(1, { title: "Alpha", tag: "news" })
      .feed(2, { title: "Mid" })
      .feed(3, { title: "Quiet", tag: "empty" })
      .rule("apple")
   const cards: NewArticle[] = []
   for (let id = 0; id < 6; id++)
      cards.push({ f: id % 3, t: `Story ${id}`, read: id === 1, hits: id === 4 ? ["apple"] : [] })
   f.commit(cards)
   f.requests.length = 0
   return f
}

beforeEach(async () => {
   vi.resetModules()
   localStorage.clear()
   s = fixture()
   vi.stubGlobal("fetch", s.fetch)
   data = await import("./data")
   state = await import("./state")
})

afterEach(() => {
   vi.unstubAllGlobals()
})

async function boot(): Promise<void> {
   await data.init({})
   data.bootDone()
}

describe("the facade re-exports state.ts (§4.5)", () => {
   it("is state.ts's own functions and classes, and db is live across a replacement", async () => {
      expect(data.init).toBe(state.init)
      expect(data.bootDone).toBe(state.bootDone)
      expect(data.fetchState).toBe(state.fetchState)
      expect(data.adoptState).toBe(state.adoptState)
      expect(data.onRefreshWanted).toBe(state.onRefreshWanted)
      expect(data.instance).toBe(state.instance)
      expect(data.loadArticle).toBe(state.loadArticle)
      expect(data.TooNewError).toBe(state.TooNewError)
      expect(data.GoneError).toBe(state.GoneError)
      expect(data.InstanceChangedError).toBe(state.InstanceChangedError)
      await boot()
      const before = data.db
      expect(before).toBe(state.db)
      s.commit([{ f: 0, t: "New" }])
      await expect(refreshVia(data)).resolves.toBe("replaced")
      expect(data.db).not.toBe(before)
      expect(data.db).toBe(state.db)
      expect(data.instance()).toBe("inst-1")
   })
})

describe("projections over the resident state", () => {
   it("answers from the empty state before boot: no feed, no article, last_id −1", () => {
      expect(data.feedTitle(0)).toBe("[DELETED]")
      expect(data.lastFetchedAt()).toBe(0)
      expect(data.lastId()).toBe(-1)
      expect(data.totalArticles()).toBe(0)
      expect(data.hasLane("all")).toBe(true)
      expect(data.hasLane("f:0")).toBe(false)
      expect(data.watchRules()).toEqual({})
      expect(data.groupFeedsByTag()).toEqual({ tagged: new Map(), sortedTags: [], untagged: [] })
   })

   it("feedTitle, lastFetchedAt, lastId and totalArticles; a deleted feed reads [DELETED]", async () => {
      await boot()
      expect(data.feedTitle(0)).toBe("Zeta")
      expect(data.feedTitle(2)).toBe("Mid")
      expect(data.feedTitle(9)).toBe("[DELETED]")
      expect(data.lastFetchedAt()).toBe(s.fetchedAt)
      expect(data.lastId()).toBe(5)
      expect(data.totalArticles()).toBe(6)
      s.delete([0, 3])
      await refreshVia(data)
      expect(data.totalArticles()).toBe(4) // live articles, not last_id + 1
      expect(data.lastId()).toBe(5)
   })

   it("an empty store: last_id −1 and no articles, every feed still a lane", async () => {
      s = new FakeServer().feed(0, { title: "Zeta" })
      vi.stubGlobal("fetch", s.fetch)
      await boot()
      expect(data.lastId()).toBe(-1)
      expect(data.totalArticles()).toBe(0)
      expect(data.hasLane("f:0")).toBe(true)
   })

   it("hasLane: all, a listed feed (id 0 included, articles or not), a tag naming a feed, a listed rule", async () => {
      await boot()
      expect(data.hasLane("all")).toBe(true)
      expect(data.hasLane("f:0")).toBe(true)
      expect(data.hasLane("f:3")).toBe(true) // known but empty: still its own lane (§7.1)
      expect(data.hasLane("f:9")).toBe(false)
      expect(data.hasLane("f:00")).toBe(false) // not canonical (D57)
      expect(data.hasLane("f:-1")).toBe(false)
      expect(data.hasLane("t:news")).toBe(true)
      expect(data.hasLane("t:empty")).toBe(true)
      expect(data.hasLane("t:gone")).toBe(false)
      expect(data.hasLane("t:")).toBe(false)
      expect(data.hasLane("w:apple")).toBe(true)
      expect(data.hasLane("w:pear")).toBe(false)
      expect(data.hasLane("saved")).toBe(false) // a set lane is not an ordered token
      expect(data.hasLane("news")).toBe(false)
      expect(data.hasLane("")).toBe(false)
   })

   it("watchRules is the state's watch map", async () => {
      await boot()
      expect(data.watchRules()).toEqual({
         apple: { total: 1, unread: 1, ut: [1, 0, 0, 0, 0], since: s.watch.get("apple")!.since },
      })
   })
})

describe("groupFeedsByTag", () => {
   it("groups by tag, sorts tags and titles, and leaves out feeds with no articles", async () => {
      await boot()
      const g = data.groupFeedsByTag()
      expect(g.sortedTags).toEqual(["news"])
      expect(g.tagged.get("news")!.map((f) => f.title)).toEqual(["Alpha", "Zeta"])
      expect(g.untagged.map((f) => f.id)).toEqual([2])
      const all = data.groupFeedsByTag(true)
      expect(all.sortedTags).toEqual(["empty", "news"])
      expect(all.tagged.get("empty")!.map((f) => f.id)).toEqual([3])
   })

   it("is memoized on the state object: kept by an in-place adoption, recomputed after a replacement", async () => {
      await boot()
      const g = data.groupFeedsByTag()
      expect(data.groupFeedsByTag()).toBe(g)
      s.markRead([0], true) // rgen moves, gen does not: an in-place adoption
      await expect(refreshVia(data)).resolves.toBe("inplace")
      expect(data.groupFeedsByTag()).toBe(g)
      s.feed(1, { title: "Beta", tag: "news" })
      s.commit([{ f: 2 }])
      await expect(refreshVia(data)).resolves.toBe("replaced")
      const h = data.groupFeedsByTag()
      expect(h).not.toBe(g)
      expect(h.tagged.get("news")!.map((f) => f.title)).toEqual(["Beta", "Zeta"])
   })
})

// The category tree (D136): offers (0) holds clothes (1, holding
// shoes 4) and home (2); automations (3) holds another home (5). Siblings list
// by position, then id; the two homes are the categories plan's Review Focus 2.
describe("categories (D136)", () => {
   function tree(): FakeServer {
      const f = new FakeServer()
         .feed(0, { title: "Zeta" })
         .category(0, "offers")
         .category(2, "home", 0, 1)
         .category(1, "clothes", 0, 0)
         .category(4, "shoes", 1)
         .category(3, "automations", -1, 1)
         .category(5, "home", 3)
      f.commit([
         { f: 0, cats: [0, 1, 4] },
         { f: 0, cats: [-1] },
         { f: 0, cats: [3, 5], read: true },
         { f: 0 }, // never sorted: in no category lane, No category included
      ])
      return f
   }

   it("answers from the empty state before boot: no branch, nothing uncategorized, no sorter, cgen 0", () => {
      expect(data.categories()).toEqual([])
      expect(data.categoryLabel(0)).toBe("[DELETED]")
      expect(data.categoryLabel(-1)).toBe("No category")
      expect(data.db.uncategorized).toEqual({ total: 0, unread: 0, ut: [0, 0, 0, 0, 0] })
      expect([data.categorySorting(), data.categoryGen()]).toEqual([false, 0])
      expect(data.hasLane("c:0")).toBe(false)
   })

   it("lists the tree depth first, siblings by position, each node with its depth", async () => {
      s = tree()
      vi.stubGlobal("fetch", s.fetch)
      await boot()
      expect(data.categories()).toEqual([
         { id: 0, name: "offers", depth: 0 },
         { id: 1, name: "clothes", depth: 1 },
         { id: 4, name: "shoes", depth: 2 },
         { id: 2, name: "home", depth: 1 },
         { id: 3, name: "automations", depth: 0 },
         { id: 5, name: "home", depth: 1 },
      ])
   })

   it("labels a top-level branch by its name, a deeper one by its parent's and its own, −1 as No category", async () => {
      s = tree()
      vi.stubGlobal("fetch", s.fetch)
      await boot()
      expect(data.categoryLabel(2)).toBe("offers › home")
      expect(data.categoryLabel(5)).toBe("automations › home") // the same name, another lane (Review Focus 2)
      expect(data.categoryLabel(0)).toBe("offers") // id 0 is a branch
      expect(data.categoryLabel(4)).toBe("clothes › shoes")
      expect(data.categoryLabel(-1)).toBe("No category")
      expect(data.categoryLabel(9)).toBe("[DELETED]")
   })

   it("uncategorized, categorySorting and categoryGen read the state", async () => {
      s = tree()
      s.csort = true
      s.cgen = 4
      vi.stubGlobal("fetch", s.fetch)
      await boot()
      expect(data.db.uncategorized).toEqual({ total: 1, unread: 1, ut: [1, 0, 0, 0, 0] })
      expect([data.categorySorting(), data.categoryGen()]).toEqual([true, 4])
   })

   it("hasLane: a live branch (id 0 included) and c:none; never a deleted, non-canonical or empty id", async () => {
      s = tree()
      vi.stubGlobal("fetch", s.fetch)
      await boot()
      for (const t of ["c:0", "c:4", "c:5", "c:none"]) expect(data.hasLane(t), t).toBe(true)
      for (const t of ["c:9", "c:00", "c:-1", "c:", "c:NONE", "c:offers"]) expect(data.hasLane(t), t).toBe(false)
   })

   it("is memoized on the state object: kept by an in-place adoption, recomputed after a replacement", async () => {
      s = tree()
      vi.stubGlobal("fetch", s.fetch)
      await boot()
      const c = data.categories()
      s.markRead([0], true)
      await expect(refreshVia(data)).resolves.toBe("inplace")
      expect(data.categories()).toBe(c)
      s.category(6, "music", -1, 2)
      s.commit([{ f: 0 }])
      await expect(refreshVia(data)).resolves.toBe("replaced")
      expect(data.categories().map((n) => n.id)).toEqual([0, 1, 4, 2, 3, 5, 6])
   })
})
