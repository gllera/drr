// nav/lane-search.ts — the search lane's request discipline (step-5 design
// §9, RDR-21). A query is a lane of its own, and each keystroke is a new one,
// so opening the next query aborts what the last one still has out: one
// AbortController per search view, whose signal rides on every page of that
// view, not only its first (D88: a search pages like a lane). The view itself is
// nav/window.ts's OrderedWindow over the matches, opened by openSearch.
import type { Anchor, LaneSpec, WindowDeps } from "../core-types"
import { openSearch, type LaneView } from "./window"

let current: AbortController | null = null
// A second open of the search shown, still out (reopenSearchLane).
let beside: AbortController | null = null

// Opens a search view at its newest match, or at a #pos's id (D88),
// superseding the one still loading, and a reopen still out. An aborted
// request rejects with the transport's own error (api.isAbort), which nav
// follows to the lane that replaced it. `tier` is the view's relevance
// threshold (D189).
export function openSearchLane(
   deps: WindowDeps,
   spec: LaneSpec,
   anchor: Anchor = "newest",
   tier = 0,
): Promise<LaneView> {
   current?.abort()
   beside?.abort()
   beside = null
   const mine = new AbortController()
   current = mine
   return openSearch(deps, spec, mine.signal, anchor, tier)
}

// A search opened again beside the one shown (nav's reopen of a search scoped
// to a category lane, D136), under a controller of its own, so the
// shown view keeps paging while it is out and after it failed. `adopt` makes
// it the current search, aborting the shown view's pages; `drop` aborts it
// and leaves the shown one current. The next query, a newer reopen and
// leaving search abort it too.
export interface Reopened {
   readonly view: Promise<LaneView>
   adopt(): void
   drop(): void
}

export function reopenSearchLane(deps: WindowDeps, spec: LaneSpec, anchor: Anchor, tier = 0): Reopened {
   beside?.abort()
   const mine = new AbortController()
   beside = mine
   return {
      view: openSearch(deps, spec, mine.signal, anchor, tier),
      adopt: () => {
         if (beside === mine) beside = null
         if (current !== mine) current?.abort()
         current = mine
      },
      drop: () => {
         if (beside === mine) beside = null
         mine.abort()
      },
   }
}

// The signal of the search view opened last — the active one while a search
// lane is shown — for a request nav sends for that view itself (laneEnd's
// at=newest / at=oldest, D88), so the next keystroke aborts it too.
export function searchSignal(): AbortSignal | undefined {
   return current?.signal
}

// Leaving search: nothing may still be out for a query nobody shows.
export function abortSearch(): void {
   current?.abort()
   current = null
   beside?.abort()
   beside = null
}
