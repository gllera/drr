// refresh.ts — live content sync: an open tab adopts the server's newer state
// (spec §5.1, §5.4; step-5 design §8.2). It owns the TRIGGERS and the poll's
// shape only: the fetch, the swap and its adoption rules are data.fetchState()
// and data.adoptState() (state.ts), the reconciliation is nav.onStoreRefreshed(),
// and the re-route after an instance change is app.ts's (the hook init() takes).
//
// Every poll is one conditional GET /api/state (a 304 when nothing moved), so
// the cadence is cheap by design. It runs under app's mutex (`exclusive`), so
// the swap never interleaves with a navigation; a busy mutex SKIPS the tick —
// the next trigger retries — rather than queueing.
//
// The mutex budget (D35, design §3.3). Under the mutex the poll awaits at most
// DRAIN_WAIT_MS for an outbox flush already in flight, then ONE state request
// (≤ API_TIMEOUT_MS): 40 s, under BUSY_STUCK_MS. What a new gen starts — the
// open view's newer page, a saved refetch — starts in the adoption's batch
// (nav.onStoreRefreshed(), or nav's ★ Saved set follower as the batch closes)
// and is not returned, so nothing under the mutex waits for it. Do not add an
// await after data.fetchState() here: refresh.test.ts's hung-poll cases are what
// pin this, not a comment.
import * as data from "./data"
import * as model from "./model"
import * as nav from "./nav"
import * as outbox from "./outbox"
import { batch, untracked } from "./signals"
import { DRAIN_WAIT_MS } from "./timing"

const FOCUS_MIN_INTERVAL_MS = 60_000 // at most one check per minute on re-focus
const POLL_INTERVAL_MS = 300_000 // plus a 5-minute heartbeat while visible
const WANTED_RETRY_MS = 1_000 // a refresh the core asked for retries this often while the mutex is busy

let lastAttempt = 0 // ms; attempt-based, so failures aren't hammered
// Fails CLOSED until init() wires the real guard: a pre-init trigger acts busy
// and skips.
let runExclusive: (fn: () => Promise<void>) => Promise<boolean> = async () => false
// app.ts's re-route after an instance change (design §4.3). Called once the
// mutex is released: it routes through guard(), which a held mutex would skip.
let onInstance: () => void = () => {}
// A refresh the core asked for (a page naming a newer gen, a 412) and that has
// not run yet: retried every WANTED_RETRY_MS until the mutex frees. One asked
// for before init() (during the boot) waits for it.
let wanted = false
let wantedTimer: ReturnType<typeof setTimeout> | undefined
let started = false

// The last cycle's failure ("" = healthy): the settings footer reads it.
export function lastRefreshError(): string {
   return untracked(() => model.refreshError())
}

// Announce an adopted state to the model (D2). Only ever called AFTER
// nav.onStoreRefreshed() reconciled to it, in the adoption's batch (cycle()):
// effects flush once that batch closes, so none runs against the old window.
// `grown` = last_id rose (D36): the reader's arrivals pulse keys on
// storeGrown, the list's growth on snapshot (S21).
export function publishSnapshot(grown: boolean): void {
   batch(() => {
      model.snapshot.update((n) => n + 1)
      if (grown) model.storeGrown.update((n) => n + 1)
   })
}

// p, or nothing after ms — whichever settles first; the timer never outlives it.
function within(p: Promise<void>, ms: number): Promise<void> {
   let t: ReturnType<typeof setTimeout> | undefined
   return Promise.race([p, new Promise<void>((r) => (t = setTimeout(r, ms)))]).finally(() => clearTimeout(t))
}

// One poll. `ran` = the mutex was acquired; `error` = "" or the message.
async function cycle(): Promise<{ ran: boolean; error: string }> {
   // spec §5.4: refresh's triggers flush the outbox — a busy-skipped tick too,
   // since the flush does not touch the surfaces.
   void outbox.flush()
   let error = ""
   let instanceChanged = false
   const ran = await runExclusive(async () => {
      // Stamped only once the guard is acquired: a busy-skipped tick must not
      // consume the throttle window.
      lastAttempt = Date.now()
      wanted = false
      // The state the poll adopts should be the one the server answered after
      // this tab's marks (spec §5.1): wait — bounded — for the flush in flight.
      const flushing = outbox.inFlight()
      if (flushing !== null) await within(flushing, DRAIN_WAIT_MS)
      try {
         const before = data.lastId()
         const polled = await data.fetchState()
         // The adoption, the reconciliation and the publish are one batch: the
         // effects flush once, after all three (D2, D122).
         batch(() => {
            const r = data.adoptState(polled)
            if (r === "instance") instanceChanged = true
            if (r !== "replaced") return // "inplace" bumped stateRev; "unchanged" moved nothing
            try {
               // Synchronous: reconciles the lane and STARTS the view's newer
               // page; that page is nobody's await under this mutex (D35).
               nav.onStoreRefreshed()
            } finally {
               // The swap already happened: publish even when the reconciliation
               // threw (its error still reaches the catch below, once the batch
               // flushed), or the next cycle answers "unchanged" and the
               // surfaces never catch up.
               publishSnapshot(data.lastId() > before)
            }
         })
         model.refreshError.set("")
      } catch (e) {
         // Offline failures stay silent: the service worker makes offline
         // reading a supported state.
         if (navigator.onLine !== false) {
            error = e instanceof Error ? e.message : String(e)
            model.refreshError.set(error)
            // A newer API version: the boot's Reload prompt, once (D88, operator
            // decision 2026-10-20). app.ts shows it; this module cannot import app.
            if (e instanceof data.TooNewError && untracked(() => model.readerOutdated()) === "")
               model.readerOutdated.set(error)
         }
      }
   })
   if (instanceChanged) onInstance()
   return { ran, error }
}

// One refresh cycle, for the triggers and pull-to-refresh (list.ts). Resolves
// to "" on success or a skipped (busy) tick, else the error message.
export async function refreshNow(): Promise<string> {
   return (await cycle()).error
}

// data.onRefreshWanted's subscriber: run now, or as soon as the mutex frees.
// Not throttled — the core asks only when it has seen the state move.
export function requestRefresh(): void {
   wanted = true
   if (started) void attemptWanted()
}
// Subscribed at module load, not in init(): the boot's own requests (a landing
// page naming a newer gen, a 412 during the first route) come before app.ts
// wires the mutex, and a request nobody heard would wait for the next trigger —
// up to the 5-minute heartbeat.
data.onRefreshWanted(requestRefresh)

async function attemptWanted(): Promise<void> {
   clearTimeout(wantedTimer)
   wantedTimer = undefined
   if (!wanted) return
   const { ran } = await cycle()
   if (!ran && wanted && wantedTimer === undefined)
      wantedTimer = setTimeout(() => void attemptWanted(), WANTED_RETRY_MS)
}

function due(): boolean {
   return Date.now() - lastAttempt >= FOCUS_MIN_INTERVAL_MS
}

// Wire the lifecycle: a throttled re-check on tab re-focus, an immediate one on
// regained connectivity, a slow heartbeat while visible, and every refresh the
// core asks for. `exclusive` = app's background guard (false = busy, skip);
// `instanceChanged` = app's re-route, run after the mutex is released.
export function init(
   exclusive: (fn: () => Promise<void>) => Promise<boolean>,
   instanceChanged: () => void = () => {},
): void {
   runExclusive = exclusive
   onInstance = instanceChanged
   started = true
   document.addEventListener("visibilitychange", () => {
      if (document.visibilityState === "visible" && due()) void refreshNow()
   })
   window.addEventListener("online", () => void refreshNow())
   setInterval(() => {
      if (document.visibilityState === "visible" && due()) void refreshNow()
   }, POLL_INTERVAL_MS)
   // A request the boot made before the mutex existed runs now.
   if (wanted) void attemptWanted()
}
