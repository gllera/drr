// nav/lane-saved.ts: the unsave-of-current ghost in front of a ★ Saved view
// (step-5 design §6.6). The view is a stand-in over model.saved; saved.ts is
// real, so its ghost is too.
import { beforeEach, describe, expect, it, vi } from "vitest"
import type { LaneSpec } from "../core-types"

let ls: typeof import("./lane-saved")
let saved: typeof import("../saved")
let model: typeof import("../model")
let lane: typeof import("./lane")

const SAVED: LaneSpec = { kind: "saved", token: "saved" }

beforeEach(async () => {
   vi.resetModules()
   localStorage.clear()
   ls = await import("./lane-saved")
   saved = await import("../saved")
   model = await import("../model")
   lane = await import("./lane")
   model.saved.set([4, 1, 3]) // what saved.ts publishes: save order
})

const view = (spec = SAVED) => ({ ...lane.emptyView(spec), isMember: (id: number) => model.saved().includes(id) })

describe("ghostNeighbour and ghostAhead", () => {
   it("answer for the article just unsaved on screen, from the slot it held", () => {
      saved.toggleSaved(1, { savedMode: true, pos: 1 })
      expect([ls.ghostNeighbour(view(), 1, "back"), ls.ghostNeighbour(view(), 1, "forward")]).toEqual([4, 3])
      expect(ls.ghostAhead(view(), 1)).toBe(1)
   })

   it("leave a member, a non-ghost, and every lane but ★ Saved to the view (null)", () => {
      expect(ls.ghostNeighbour(view(), 4, "forward")).toBe(null)
      expect(ls.ghostNeighbour(view(), 9, "back")).toBe(null)
      expect(ls.ghostAhead(view(), 9)).toBe(null)
      saved.toggleSaved(1, { savedMode: true, pos: 1 })
      const ordered = view({ kind: "ordered", token: "all" })
      expect([ls.ghostNeighbour(ordered, 1, "back"), ls.ghostAhead(ordered, 1)]).toEqual([null, null])
   })

   it("stop answering once a landing cleared the ghost", () => {
      saved.toggleSaved(1, { savedMode: true, pos: 1 })
      saved.clearSavedGhost()
      expect([ls.ghostNeighbour(view(), 1, "forward"), ls.ghostAhead(view(), 1)]).toEqual([null, null])
   })
})
