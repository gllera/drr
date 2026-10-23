// nav/lane.ts over the real data facade, against the fake server: the key,
// the label and the empty view (step-5 design §7.1).
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest"
import type { LaneSpec } from "../core-types"
import { FakeServer } from "../testkit/fake-server"

let lane: typeof import("./lane")
let data: typeof import("../data")

beforeEach(async () => {
   vi.resetModules()
   localStorage.clear()
   const s = new FakeServer()
      .feed(0, { title: "Zeta", tag: "news" })
      .feed(7, { title: "Seven" })
      .rule("apple")
      .category(0, "offers")
      .category(2, "home", 0)
   s.commit([{ f: 0 }])
   vi.stubGlobal("fetch", s.fetch)
   lane = await import("./lane")
   data = await import("../data")
   await data.init({})
})

afterEach(() => {
   vi.unstubAllGlobals()
})

describe("keyOf", () => {
   it("is the one token, else empty", () => {
      expect(lane.keyOf([])).toBe("")
      expect(lane.keyOf(["news"])).toBe("news")
      expect(lane.keyOf(["q:x", "news"])).toBe("")
   })

   it("is ~saved for a scoped saved lane, whatever its companion (D84); never beside a query", () => {
      expect(lane.keyOf(["~saved"])).toBe("~saved")
      expect(lane.keyOf(["~saved", "7"])).toBe("~saved")
      expect(lane.keyOf(["news", "~saved"])).toBe("~saved")
      expect(lane.keyOf(["~saved", "w:apple"])).toBe("~saved") // the plain queue, keyed as it
      expect(lane.keyOf(["q:x", "~saved"])).toBe("") // a search (route.laneOf): no ★ pressed over it
      expect(lane.keyOf(["~saved", "7", "news"])).toBe("")
   })
})

describe("isWatchKey and labelFor", () => {
   it("names a watch lane only while the state lists its rule", () => {
      expect(lane.isWatchKey("w:apple")).toBe(true)
      expect(lane.isWatchKey("w:pear")).toBe(false)
      expect(lane.isWatchKey("apple")).toBe(false)
   })

   it("labels every key shape: never a raw feed id or a raw q: token", () => {
      expect(lane.labelFor("")).toBe("All")
      expect(lane.labelFor("~saved")).toBe("★ Saved")
      expect(lane.labelFor("q:climate")).toBe("Search: climate")
      expect(lane.labelFor("q:")).toBe("Search")
      expect(lane.labelFor("w:apple")).toBe("apple")
      expect(lane.labelFor("w:pear")).toBe("w:pear") // a dead rule is just a string
      expect(lane.labelFor("0")).toBe("Zeta") // id 0 is a feed
      expect(lane.labelFor("7")).toBe("Seven")
      expect(lane.labelFor("8")).toBe("[DELETED]")
      expect(lane.labelFor("news")).toBe("news")
   })

   // A category key (D136) is its API token, c:<id> or c:none.
   it("names a category lane only while the state lists its branch; c:none always", () => {
      expect(lane.isCategoryKey("c:0")).toBe(true) // id 0 is a branch
      expect(lane.isCategoryKey("c:2")).toBe(true)
      expect(lane.isCategoryKey("c:none")).toBe(true)
      expect(lane.isCategoryKey("c:9")).toBe(false)
      expect(lane.isCategoryKey("c:")).toBe(false)
      expect(lane.isCategoryKey("0")).toBe(false)
   })

   it("labels a category key as data.categoryLabel does; a deleted branch is just a string", () => {
      expect(lane.labelFor("c:0")).toBe("offers")
      expect(lane.labelFor("c:2")).toBe("offers › home")
      expect(lane.labelFor("c:none")).toBe("No category")
      expect(lane.labelFor("c:9")).toBe("c:9")
   })

   it("re-exports route's prefixes", () => {
      expect([lane.SEARCH_PREFIX, lane.WATCH_PREFIX, lane.CATEGORY_PREFIX]).toEqual(["q:", "w:", "c:"])
   })
})

describe("emptyView", () => {
   it("is a total view over nothing: no card, no member, no landing, no page", async () => {
      const spec: LaneSpec = { kind: "ordered", token: "f:7" }
      const v = lane.emptyView(spec)
      expect([v.spec, v.unread, v.dividers, v.note]).toEqual([spec, false, true, ""])
      expect([v.card(0), v.isMember(0), v.effectiveRead(0)]).toEqual([undefined, false, false])
      expect([v.back(0), v.forward(0), v.landing(), v.seed(0), v.newestShown()]).toEqual([-1, -1, -1, -1, -1])
      expect([v.compare(1, 0), v.ahead(0), v.arrivals(0), v.inLane(0, 0)]).toEqual([0, 0, 0, false])
      expect([v.lookahead(0, "forward", 3), v.rows(0, "down", 30), v.edge(0, "up")]).toEqual([[], [], "end"])
      await expect(v.step(0, "forward")).resolves.toBe(-1)
      await expect(v.jump(0)).resolves.toBe(false)
      await expect(v.page("down", 0)).resolves.toBe(0)
      await expect(v.pageNewer()).resolves.toBe(0)
      await expect(v.fillCards([0])).resolves.toBe(0)
      expect(lane.emptyView({ kind: "saved", token: "saved" }).dividers).toBe(false)
   })
})
