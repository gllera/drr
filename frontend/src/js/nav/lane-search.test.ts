// nav/lane-search.ts: one controller per search view (step-5 design §9); its
// signal rides on every page of that view (D88).
import { describe, expect, it } from "vitest"
import type { PageReq, WindowDeps } from "../core-types"
import { abortSearch, openSearchLane } from "./lane-search"

// A transport that answers nothing and rejects on its caller's abort, as api.ts does.
function deps(signals: AbortSignal[], reqs: PageReq[] = []): WindowDeps {
   const never = (): Promise<never> => new Promise(() => {})
   return {
      listPage: (r, o) => {
         reqs.push(r)
         const s = o?.signal
         if (s === undefined) return never()
         signals.push(s)
         return new Promise((_, reject) => s.addEventListener("abort", () => reject(s.reason)))
      },
      listSaved: never,
      effectiveRead: () => false,
      ownMarksAbove: () => 0,
      clock: () => 0,
      feedTag: () => undefined,
      savedFeed: () => -1,
   }
}

describe("openSearchLane", () => {
   it("aborts the request the previous query still has out", async () => {
      const signals: AbortSignal[] = []
      const d = deps(signals)
      const first = openSearchLane(d, { kind: "search", token: "search", q: "story", scope: null })
      const second = openSearchLane(d, { kind: "search", token: "search", q: "stories", scope: null })
      await expect(first).rejects.toBeDefined()
      expect(signals.map((x) => x.aborted)).toEqual([true, false])
      abortSearch()
      await expect(second).rejects.toBeDefined()
      expect(signals[1].aborted).toBe(true)
   })

   it("opens at the newest match, or at a #pos's id (D88)", async () => {
      const reqs: PageReq[] = []
      const d = deps([], reqs)
      const spec = { kind: "search", token: "search", q: "story", scope: "t:news" } as const
      const a = openSearchLane(d, spec)
      const b = openSearchLane(d, spec, 7)
      abortSearch()
      await Promise.allSettled([a, b])
      const want = (at: "newest" | number): PageReq => ({
         lane: "search",
         search: { q: "story", scope: "t:news" },
         unread: false,
         cursor: { at },
      })
      expect(reqs).toEqual([want("newest"), want(7)])
   })

   it("sends nothing for a query below the 3-letter rule", async () => {
      const signals: AbortSignal[] = []
      const v = await openSearchLane(deps(signals), { kind: "search", token: "search", q: "ab", scope: null })
      expect([signals.length, v.note, v.landing()]).toEqual([0, "short", -1])
   })
})
