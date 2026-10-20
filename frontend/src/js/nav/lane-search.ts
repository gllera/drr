// nav/lane-search.ts — the search lane's request discipline (step-5 design
// §9, RDR-21). A query is a lane of its own, and each keystroke is a new one,
// so opening the next query aborts what the last one still has out: one
// AbortController per search view, whose signal rides on every page of that
// view, not only its first (D88: a search pages like a lane). The view itself is
// nav/window.ts's OrderedWindow over the matches, opened by openSearch.
import type { Anchor, LaneSpec, WindowDeps } from "../core-types"
import { openSearch, type LaneView } from "./window"

let current: AbortController | null = null

// Opens a search view at its newest match, or at a #pos's id (D88),
// superseding the one still loading. An aborted request rejects with the
// transport's own error (api.isAbort), which nav follows to the lane that
// replaced it.
export function openSearchLane(deps: WindowDeps, spec: LaneSpec, anchor: Anchor = "newest"): Promise<LaneView> {
   current?.abort()
   const mine = new AbortController()
   current = mine
   return openSearch(deps, spec, mine.signal, anchor)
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
}
