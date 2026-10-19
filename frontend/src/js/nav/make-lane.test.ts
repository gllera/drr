// nav/make-lane.ts over the real data facade, against the fake server: tokens
// to a lane through route.laneOf and data.hasLane (step-5 design §7.1).
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest"
import { FakeServer } from "../testkit/fake-server"

let ml: typeof import("./make-lane")

beforeEach(async () => {
   vi.resetModules()
   localStorage.clear()
   const s = new FakeServer().feed(0, { tag: "news" }).feed(3, { tag: "quiet" }).rule("apple")
   s.commit([{ f: 0 }])
   vi.stubGlobal("fetch", s.fetch)
   ml = await import("./make-lane")
   await (await import("../data")).init({})
})

afterEach(() => {
   vi.unstubAllGlobals()
})

describe("makeLane", () => {
   it("keeps the hash tokens of a lane the state lists, and spells all by no token", () => {
      expect(ml.makeLane([])).toEqual({ tokens: [], key: "", spec: { kind: "ordered", token: "all" } })
      expect(ml.makeLane(["0"])).toEqual({ tokens: ["0"], key: "0", spec: { kind: "ordered", token: "f:0" } })
      expect(ml.makeLane(["news"])).toMatchObject({ tokens: ["news"], spec: { token: "t:news" } })
      expect(ml.makeLane(["w:apple"])).toMatchObject({ tokens: ["w:apple"], spec: { token: "w:apple" } })
      expect(ml.makeLane(["~saved"])).toEqual({
         tokens: ["~saved"],
         key: "~saved",
         spec: { kind: "saved", token: "saved", scope: null },
      })
   })

   it("keeps a scoped saved lane's tokens verbatim under the ~saved key; a dead or watch companion is no scope (D84)", () => {
      expect(ml.makeLane(["~saved", "0"])).toEqual({
         tokens: ["~saved", "0"],
         key: "~saved",
         spec: { kind: "saved", token: "saved", scope: "f:0" },
      })
      expect(ml.makeLane(["~saved", "quiet"]).spec).toEqual({ kind: "saved", token: "saved", scope: "t:quiet" })
      expect(ml.makeLane(["~saved", "gone"])).toMatchObject({ tokens: ["~saved", "gone"], key: "~saved" })
      expect(ml.makeLane(["~saved", "w:apple"]).spec).toEqual({ kind: "saved", token: "saved", scope: null })
   })

   it("keeps a known feed or tag with no articles scoped to itself (its empty state)", () => {
      expect(ml.makeLane(["3"]).spec).toEqual({ kind: "ordered", token: "f:3" })
      expect(ml.makeLane(["quiet"]).spec).toEqual({ kind: "ordered", token: "t:quiet" })
   })

   it("maps a dead lane and a union to all, with no tokens", () => {
      for (const t of [["9"], ["gone"], ["w:pear"], ["news", "0"]])
         expect(ml.makeLane(t)).toEqual({ tokens: [], key: "", spec: { kind: "ordered", token: "all" } })
   })

   it("keeps a query's tokens verbatim; its scope is the companion when the state lists it", () => {
      expect(ml.makeLane(["q:x", "news"])).toEqual({
         tokens: ["q:x", "news"],
         key: "",
         spec: { kind: "search", token: "search", q: "x", scope: "t:news" },
      })
      expect(ml.makeLane(["q:x", "gone"]).spec).toMatchObject({ kind: "search", scope: null })
   })
})

describe("sameLane", () => {
   it("compares the hash spelling", () => {
      expect(ml.sameLane(ml.makeLane(["news"]), ml.makeLane(["news"]))).toBe(true)
      expect(ml.sameLane(ml.makeLane(["9"]), ml.makeLane([]))).toBe(true) // a dead lane is all
      expect(ml.sameLane(ml.makeLane(["news"]), ml.makeLane(["0"]))).toBe(false)
      expect(ml.sameLane(ml.makeLane(["q:x"]), ml.makeLane(["q:x", "news"]))).toBe(false)
   })
})
