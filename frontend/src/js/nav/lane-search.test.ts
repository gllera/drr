// nav/lane-search.ts: one request out per search lane (step-5 design §9).
import { describe, expect, it } from "vitest"
import type { WindowDeps } from "../core-types"
import { abortSearch, openSearchLane } from "./lane-search"

function deps(signals: AbortSignal[]): WindowDeps {
   const never = (): Promise<never> => new Promise(() => {})
   return {
      listPage: never,
      listSaved: never,
      search: (_q, _scope, o) => {
         signals.push(o.signal)
         return new Promise((_, reject) => o.signal.addEventListener("abort", () => reject(o.signal.reason)))
      },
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

   it("sends nothing for a query below the 3-letter rule", async () => {
      const signals: AbortSignal[] = []
      const v = await openSearchLane(deps(signals), { kind: "search", token: "search", q: "ab", scope: null })
      expect([signals.length, v.note, v.landing()]).toEqual([0, "short", -1])
   })
})
