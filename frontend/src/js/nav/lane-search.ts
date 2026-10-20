// nav/lane-search.ts — the search lane's request discipline (step-5 design
// §9, RDR-21). A query is a lane of its own, and each keystroke is a new one,
// so opening the next query aborts the request still out for the last: one
// AbortController per search view. The view itself (the server's order, the notes,
// immutable once answered) is nav/window.ts's SearchWindow.
import type { LaneSpec, WindowDeps } from "../core-types"
import { openSearch, type LaneView } from "./window"

let current: AbortController | null = null

// Opens a search view, superseding the one still loading. An aborted request
// rejects with the transport's own error (api.isAbort), which nav follows to
// the lane that replaced it.
export function openSearchLane(deps: WindowDeps, spec: LaneSpec): Promise<LaneView> {
   current?.abort()
   const mine = new AbortController()
   current = mine
   return openSearch(deps, spec, mine.signal)
}

// Leaving search: nothing may still be out for a query nobody shows.
export function abortSearch(): void {
   current?.abort()
   current = null
}
