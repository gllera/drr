// nav/lane-search.ts: one controller per search view (step-5 design §9); its
// signal rides on every page of that view (D88).
import { describe, expect, it } from "vitest"
import type { PageReq, WindowDeps } from "../core-types"
import { abortSearch, openSearchLane, reopenSearchLane, searchSignal } from "./lane-search"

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

// A category lane's reopen (D136) opens the search shown a second
// time, beside it: the shown view keeps paging until nav swaps the new one in.
describe("reopenSearchLane", () => {
   const spec = { kind: "search", token: "search", q: "story", scope: "c:0" } as const

   it("leaves the shown search's signal alone; adopt aborts it and makes the reopen the current search", async () => {
      const signals: AbortSignal[] = []
      const d = deps(signals)
      const shown = openSearchLane(d, spec)
      const r = reopenSearchLane(d, spec, 7)
      expect(signals.map((x) => x.aborted)).toEqual([false, false])
      expect(searchSignal()).toBe(signals[0])
      r.adopt()
      expect(signals.map((x) => x.aborted)).toEqual([true, false])
      expect(searchSignal()).toBe(signals[1])
      await expect(shown).rejects.toBeDefined()
      abortSearch()
      await expect(r.view).rejects.toBeDefined()
   })

   it("drop aborts the reopen and keeps the shown search current", async () => {
      const signals: AbortSignal[] = []
      const d = deps(signals)
      void openSearchLane(d, spec).catch(() => {})
      const r = reopenSearchLane(d, spec, 7)
      r.drop()
      await expect(r.view).rejects.toBeDefined()
      expect(signals.map((x) => x.aborted)).toEqual([false, true])
      expect(searchSignal()).toBe(signals[0])
      abortSearch()
   })

   it("the next query, a newer reopen and leaving search each abort a reopen still out", async () => {
      const signals: AbortSignal[] = []
      const d = deps(signals)
      void openSearchLane(d, spec).catch(() => {})
      const first = reopenSearchLane(d, spec, 7)
      const second = reopenSearchLane(d, spec, 7)
      await expect(first.view).rejects.toBeDefined()
      expect(signals.map((x) => x.aborted)).toEqual([false, true, false])
      void openSearchLane(d, { ...spec, q: "stories" }).catch(() => {})
      await expect(second.view).rejects.toBeDefined()
      const third = reopenSearchLane(d, spec, 7)
      abortSearch()
      await expect(third.view).rejects.toBeDefined()
      expect(signals.every((x) => x.aborted)).toBe(true)
   })
})
