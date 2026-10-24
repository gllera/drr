// testkit/refresh.ts — the poll, adopted at once, for the suites that drive
// the state module directly. The reader itself never does this: refresh.ts
// fetches with fetchState and adopts inside the view's reconciliation batch
// (D122), so state.ts has no combined call. The suites reset modules and
// import `data`/`state` dynamically, so the helper takes the module it polls
// through (either exports both functions).
import type { RefreshResult } from "../state"

export function refreshVia(m: {
   fetchState(o?: { deadline?: number }): Promise<unknown>
   adoptState(p: never): RefreshResult
}): Promise<RefreshResult> {
   return m.fetchState().then((p) => m.adoptState(p as never))
}
