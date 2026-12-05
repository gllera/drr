// manage/fetch.ts — the one "Fetch all" runner: Settings › Store & data's
// Fetch panel (maintenance.ts's fetchPanel) carries the button and the
// per-feed log, and drives this. POST
// /api/fetch through the reader's apiStream (the session classification is
// its: a redirect or a 401 raises the prompt there) and sse.ts's readSSE. One
// cycle at a time: a second call while one runs is refused in place, never
// queued. Every stream that OPENED ends — clean, failed or cancelled — by
// asking the reader for a refresh (the cycle moved feed health and counts;
// the picker adopts the new gen through its own writer) and dropping the
// overview snapshot. fetchAllEnded() is the end of the cycle running now: a
// Fetch panel drawn while one runs (the stream of a visit the operator left is
// still read to its end) offers Fetch all again once it resolves. This module
// writes no model atom.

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

// The cycle running now, resolved when its stream ends; null when none runs.
let running: Promise<void> | null = null

export function fetchAllRunning(): boolean {
   return running !== null
}

// fetchAllEnded resolves once the cycle running now has ended (at once when
// none runs).
export function fetchAllEnded(): Promise<void> {
   return running ?? Promise.resolve()
}

export async function fetchAll(hd: FetchAllHandlers, signal?: AbortSignal): Promise<FetchAllResult> {
   if (running !== null) throw new Error("a fetch is already running")
   let ended!: () => void
   running = new Promise<void>((r) => (ended = r))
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
      running = null
      ended()
      if (opened) {
         refresh.requestRefresh()
         invalidate()
      }
   }
   return r
}
