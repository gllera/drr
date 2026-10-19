// manage/fetch.ts — the one "Fetch all" runner (Part B plan, call 3): the
// store card carries the button and a one-line readout, the Maintenance
// dialog the same button with the per-feed log, and both drive this. POST
// /api/fetch through the reader's apiStream (the session classification is
// its: a redirect or a 401 raises the prompt there) and sse.ts's readSSE. One
// cycle at a time: a second call while one runs is refused in place, never
// queued. Every stream that OPENED ends — clean, failed or cancelled — by
// asking the reader for a refresh (the cycle moved feed health and counts;
// the picker adopts the new gen through its own writer) and dropping the
// overview snapshot. This module writes no model atom.

import { apiStream } from "../api"
import * as refresh from "../refresh"
import { readSSE } from "../sse"
import { invalidate } from "./overview"
import type { FeedProgress } from "./types"

export interface FetchAllHandlers {
   onFeed?: (p: FeedProgress) => void // one call per `feed` frame, as it streams
   onError?: (msg: string) => void // the cycle-level error: the server's `error` frame, a failed read, "cancelled"
}

export interface FetchAllResult {
   feeds: number // feeds the cycle reported
   failed: number // of them, those reporting an error
   fresh: number // new articles across the rest
   error: string // "" when clean, "cancelled" on abort, else the cycle-level error
}

let running = false

export function fetchAllRunning(): boolean {
   return running
}

export async function fetchAll(hd: FetchAllHandlers, signal?: AbortSignal): Promise<FetchAllResult> {
   if (running) throw new Error("a fetch is already running")
   running = true
   const r: FetchAllResult = { feeds: 0, failed: 0, fresh: 0, error: "" }
   let opened = false
   try {
      // A pre-stream failure (an ApiError: the lock's 409, a session) rejects
      // as it is; the caller shows errText.
      const body = await apiStream("/api/fetch", [], { signal })
      opened = true
      await readSSE(body, (ev) => {
         if (ev.event === "feed") {
            const p = ev.data as FeedProgress | null
            if (p === null || typeof p !== "object") return
            r.feeds++
            if (p.error) r.failed++
            else r.fresh += p.new
            hd.onFeed?.(p)
         } else if (ev.event === "error") {
            const d = ev.data as { error?: unknown } | null
            r.error = d !== null && typeof d?.error === "string" ? d.error : "the fetch failed"
            hd.onError?.(r.error)
         }
      })
   } catch (e) {
      if (!opened) throw e
      r.error = signal?.aborted ? "cancelled" : e instanceof Error ? e.message : String(e)
      hd.onError?.(r.error)
   } finally {
      running = false
      if (opened) {
         refresh.requestRefresh()
         invalidate()
      }
   }
   return r
}
