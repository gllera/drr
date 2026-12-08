// outbox.ts — drr-outbox: every read and saved mark, online and offline, goes
// through one queue with exactly one request in flight (spec §5.4; step-5
// design §5.3). The in-memory queue is authoritative; localStorage is a
// best-effort copy (RDR-12).
import { apiPost, ApiError, keepsQueued } from "./api"
import type { IMarkWire, ISavedWire } from "./format.gen"
import { OUTBOX_KEY } from "./keys"
import * as model from "./model"
import * as signals from "./signals"
import * as state from "./state"
import { lsJson, lsSet } from "./storage"
import { TIER_MUST } from "./tier"
import { IDLE_FLUSH_MS } from "./timing"

export interface ReadEntry {
   read: boolean
   feed: number // −1 = unknown (excluded from the badge arithmetic)
   wasRead: boolean
   // The article's relevance tier when it was marked, 0..3, so the badges
   // under a threshold count the entry at once when its tier shows
   // (D189). Absent when unscored or unknown, so an untiered
   // entry keeps the shape it had.
   tier?: number
}

export interface LaneOp {
   lane: string // an ordered API token
   upto: number
   // The relevance threshold the mark was made under, 1..3: rows under it
   // are not marked (D189). Absent at 0, so an untiered op keeps
   // the shape it had.
   tier?: number
}

// An id-set op (D167): mark exactly these ids read, a digest
// edition's window. It rides the lane queue and is sent alone, as
// POST /api/read {ids, read: true}, so its answer's `changed` is its own,
// and its undo works from it as a lane op's does. The ids are unique and
// ascending.
export interface IdsOp {
   ids: number[]
}

// What the lane queue holds: a lane op or an id-set op, in record order.
export type QueuedOp = LaneOp | IdsOp

// The drr-outbox value: spec §5.4's, its `lane` array also holding id-set
// ops as {ids} (D167), which a build without them skips on load, and a read
// entry's tier as a fourth element when it has one (D189), which a
// build without tiers ignores.
export interface OutboxShape {
   i: string
   read: Record<string, [boolean, number, boolean] | [boolean, number, boolean, number]>
   saved: Array<[number, boolean]>
   lane: QueuedOp[]
}

export const MAX_IDS_PER_POST = 10_000 // step-3 design §8: far below decodeJSON's 8 MiB, whose 413 would drop
export const KEEPALIVE_BODY_MAX = 60_000 // under the 64 KiB in-flight keepalive quota

export interface LaneRecord {
   readonly op: QueuedOp
   readonly covered: ReadonlyMap<number, ReadEntry> // the queued read entries this op superseded (not persisted)
   // An attempt of this op ended in a kept failure the server may have
   // applied (mayHaveApplied: a timeout, say) with its answer lost: the answer
   // it settles with then names only what the last attempt flipped
   // (D230).
   readonly lost: boolean
   settled(): Promise<IMarkWire | null> // the response; null when the op was dropped or cancelled
}

export type Sent =
   | { kind: "lane"; op: QueuedOp; record: LaneRecord }
   | { kind: "read"; ids: number[]; read: boolean }
   | { kind: "saved"; id: number; saved: boolean }

class Lane implements LaneRecord {
   readonly op: QueuedOp
   readonly covered = new Map<number, ReadEntry>()
   lost = false
   private done = false
   private resolve: (r: IMarkWire | null) => void = () => {}
   private readonly answer = new Promise<IMarkWire | null>((r) => (this.resolve = r))

   constructor(op: QueuedOp) {
      this.op = op
   }

   settled(): Promise<IMarkWire | null> {
      return this.answer
   }

   settle(r: IMarkWire | null): void {
      if (this.done) return
      this.done = true
      this.resolve(r)
   }
}

interface Queue {
   i: string
   read: Map<number, ReadEntry>
   saved: Array<[number, boolean]>
   lane: Lane[]
}

type Batch =
   | { kind: "lane"; lane: Lane }
   | { kind: "read"; read: boolean; ids: number[]; entries: Map<number, ReadEntry> }
   | { kind: "saved"; id: number; saved: boolean }

// "empty": the queue is empty; "kept": a kept error stopped the round;
// "stopped": a keepalive round sent its one request.
type Outcome = "empty" | "kept" | "stopped"

const fresh = (i: string): Queue => ({ i, read: new Map(), saved: [], lane: [] })

let q: Queue = fresh("")
let tick = 0 // clock(): bumped on every record
const rev = signals.signal(0) // revision(): bumped on every queue change
let unpersisted = false // the last write did not land: memory is ahead of storage
let running: Promise<Outcome> | null = null
let sending: { batch: Batch; i: string } | null = null // the request in flight and the instance it names
let idle: ReturnType<typeof setTimeout> | undefined
const settledCbs = new Set<(sent: Sent, resp: IMarkWire | ISavedWire, cleared: readonly number[]) => void>()
const droppedCbs = new Set<(sent: Sent, status: number, removed: readonly number[]) => void>()

const empty = (): boolean => q.read.size === 0 && q.saved.length === 0 && q.lane.length === 0
const same = (a: ReadEntry, b: ReadEntry): boolean =>
   a.read === b.read && a.feed === b.feed && a.wasRead === b.wasRead && a.tier === b.tier
const isIds = (op: QueuedOp): op is IdsOp => "ids" in op
// Two queued ops are one when they name the same lane and bound, or the same ids.
function sameOp(a: QueuedOp, b: QueuedOp): boolean {
   if (isIds(a) || isIds(b))
      return isIds(a) && isIds(b) && a.ids.length === b.ids.length && a.ids.every((id, k) => id === b.ids[k])
   return a.lane === b.lane && a.upto === b.upto && (a.tier ?? 0) === (b.tier ?? 0)
}

// A tier as a read entry keeps it: 0..3, else none (unscored or unknown).
const isTier = (t: unknown): t is number => Number.isInteger(t) && (t as number) >= 0 && (t as number) <= TIER_MUST

// A read entry: its tier only when it has one.
function readEntry(read: boolean, feed: number, wasRead: boolean, tier: unknown): ReadEntry {
   return isTier(tier) ? { read, feed, wasRead, tier } : { read, feed, wasRead }
}

// A lane op as the queue keeps it: the tier only when it is a threshold.
function laneOp(lane: string, upto: number, tier: unknown): LaneOp {
   return Number.isInteger(tier) && (tier as number) >= 1 && (tier as number) <= TIER_MUST
      ? { lane, upto, tier: tier as number }
      : { lane, upto }
}
// An id-set op's ids as the queue keeps them: unique, ascending.
const idSet = (ids: Iterable<number>): number[] => [...new Set(ids)].sort((a, b) => a - b)

// ── Persistence ───────────────────────────────────────────────────────────────
// A refused write removes the stored copy, so storage never holds a queue older
// than memory: a reload would resend marks memory has since superseded (RDR-12
// may lose marks on a reload; it never resurrects them).
function persist(): void {
   let ok: boolean
   if (empty()) ok = lsSet(OUTBOX_KEY, null)
   else {
      const read: OutboxShape["read"] = {}
      for (const [id, e] of q.read)
         read[id] = e.tier === undefined ? [e.read, e.feed, e.wasRead] : [e.read, e.feed, e.wasRead, e.tier]
      const v: OutboxShape = { i: q.i, read, saved: q.saved.map(([id, s]) => [id, s]), lane: q.lane.map((l) => l.op) }
      ok = lsSet(OUTBOX_KEY, JSON.stringify(v))
   }
   if (!ok) lsSet(OUTBOX_KEY, null)
   unpersisted = !ok
}

// Every queue change moves revision(). A transition is one signals.batch with
// its outcome's own listeners (onSettled, onDropped) and the counts it applies,
// so revision()'s subscribers run once, when it closes, and see it settled
// (D122).
function changed(): void {
   rev.update((n) => n + 1)
}

// A stored queue, or null when it is absent or not the spec's shape. Entries
// that do not parse are skipped, never thrown on.
function parse(v: unknown): Queue | null {
   if (v === null || typeof v !== "object") return null
   const o = v as Partial<OutboxShape>
   if (typeof o.i !== "string" || typeof o.read !== "object" || o.read === null) return null
   if (!Array.isArray(o.saved) || !Array.isArray(o.lane)) return null
   const out = fresh(o.i)
   for (const [k, e] of Object.entries(o.read)) {
      const id = Number(k)
      if (!Number.isInteger(id) || id < 0 || !Array.isArray(e)) continue
      if (typeof e[0] !== "boolean" || !Number.isInteger(e[1]) || typeof e[2] !== "boolean") continue
      out.read.set(id, readEntry(e[0], e[1], e[2], e[3]))
   }
   for (const x of o.saved as unknown[])
      if (Array.isArray(x) && Number.isInteger(x[0]) && typeof x[1] === "boolean") out.saved.push([x[0], x[1]])
   for (const x of o.lane as unknown[]) {
      const op = x as Partial<LaneOp & IdsOp> | null
      if (op === null || typeof op !== "object") continue
      if (typeof op.lane === "string" && Number.isInteger(op.upto))
         out.lane.push(new Lane(laneOp(op.lane, op.upto as number, op.tier)))
      else if (
         Array.isArray(op.ids) &&
         op.ids.length > 0 &&
         op.ids.every((id: unknown) => Number.isInteger(id) && (id as number) >= 0)
      )
         out.lane.push(new Lane({ ids: idSet(op.ids) }))
   }
   return out
}

// Take what another tab wrote (spec §5.4 "Two tabs"), keeping our records'
// identity (their covered entries and waiters) and the batch in flight when it
// names the same instance. Never while memory is ahead of storage (storage
// would lose entries), and never a queue written under an instance other than
// `live`: its entries would answer 412, and the overlay would show them as
// marks of this instance (§4.3). True when the queue was replaced.
function reload(live = state.instance()): boolean {
   if (unpersisted) return false
   const raw = lsJson(OUTBOX_KEY)
   const next = raw === undefined ? fresh(q.i) : parse(raw)
   if (next === null || (live !== "" && next.i !== live)) return false
   const flying = sending?.i === next.i ? sending.batch : null
   const pool = [...q.lane]
   next.lane = next.lane.map((l) => {
      const k = pool.findIndex((r) => sameOp(r.op, l.op))
      return k < 0 ? l : pool.splice(k, 1)[0]
   })
   for (const r of pool) {
      if (flying?.kind === "lane" && flying.lane === r) next.lane.unshift(r)
      else r.settle(null)
   }
   // The read batch in flight keeps its entries queued until its answer,
   // except an entry a pending lane or id-set op has covered since: the op
   // took it over, and an entry put back would go out again after the op on a
   // kept failure, undoing the op's read on the server (D167).
   if (flying?.kind === "read")
      for (const [id, e] of flying.entries)
         if (!next.read.has(id) && !next.lane.some((r) => r.covered.has(id))) next.read.set(id, e)
   if (flying?.kind === "saved" && !next.saved.some(([id]) => id === flying.id))
      next.saved.unshift([flying.id, flying.saved])
   q = next
   return true
}

// ── Recording ─────────────────────────────────────────────────────────────────
// Every record re-reads storage first (reload), so a record another tab made
// since survives this one's write.
function recorded(): void {
   tick++
   persist()
   changed()
   clearTimeout(idle)
   idle = setTimeout(() => {
      idle = undefined
      void flush()
   }, IDLE_FLUSH_MS)
}

// Re-recording an id replaces read and feed but keeps the ORIGINAL wasRead: a
// read then an unread before a flush contributes 0 to the badge, not +1. The
// tier is the latest known: a re-record without one keeps the old.
export function recordRead(
   entries: ReadonlyArray<{ id: number; feed: number; wasRead: boolean; tier?: number | null }>,
   read: boolean,
): void {
   reload()
   for (const e of entries) {
      const old = q.read.get(e.id)
      q.read.delete(e.id)
      const tier = isTier(e.tier) ? e.tier : old?.tier
      q.read.set(e.id, readEntry(read, e.feed, old === undefined ? e.wasRead : old.wasRead, tier))
   }
   recorded()
}

// A lane op deletes every queued read entry it covers — read and unread
// alike, only ids ≤ upto — and keeps them on its record: lane ops flush first,
// so a covered "mark unread" left queued would run after the op that
// supersedes it.
export function recordLane(op: LaneOp, covers: (id: number, feed: number) => boolean): LaneRecord {
   return recordOp(laneOp(op.lane, op.upto, op.tier), (id, feed) => id <= op.upto && covers(id, feed))
}

// An id-set op (D167) covers the queued entries of its ids, as a lane
// op covers its lane's.
export function recordIds(ids: readonly number[]): LaneRecord {
   const op = { ids: idSet(ids) }
   const named = new Set(op.ids)
   return recordOp(op, (id) => named.has(id))
}

function recordOp(op: QueuedOp, covers: (id: number, feed: number) => boolean): LaneRecord {
   reload()
   const rec = new Lane(op)
   for (const [id, e] of q.read) if (covers(id, e.feed)) rec.covered.set(id, e)
   for (const id of rec.covered.keys()) q.read.delete(id)
   q.lane.push(rec)
   recorded()
   return rec
}

// The covered entries come back, except where a newer entry was recorded since.
function restoreCovered(r: Lane): void {
   for (const [id, e] of r.covered) if (!q.read.has(id)) q.read.set(id, e)
}

// Undo of an unsent lane op: true when it was still queued and not in flight.
export function cancelLane(r: LaneRecord): boolean {
   const k = q.lane.indexOf(r as Lane)
   const flying = sending?.batch
   if (k < 0 || (flying?.kind === "lane" && flying.lane === r)) return false
   signals.batch(() => {
      q.lane.splice(k, 1)
      restoreCovered(r as Lane)
      persist()
      changed()
      ;(r as Lane).settle(null)
   })
   return true
}

export function recordSaved(id: number, saved: boolean): void {
   reload()
   q.saved = q.saved.filter(([x]) => x !== id)
   q.saved.push([id, saved])
   recorded()
}

export function pendingRead(): ReadonlyMap<number, ReadEntry> {
   return q.read
}

export function pendingLaneRecords(): readonly LaneRecord[] {
   return q.lane
}

export function pendingSaved(): ReadonlyArray<readonly [number, boolean]> {
   return q.saved
}

export function clock(): number {
   return tick
}

// A signal read: an effect that reads it runs again on every queue change (a
// record, an ack, a drop, a cancel, an instance adopted, another tab's write
// taken). It is the one signal that covers what the per-outcome listeners
// cannot see: another tab's marks. readstate's overlay and saved.ts's set
// follow it.
export function revision(): number {
   return rev()
}

export function onSettled(
   cb: (sent: Sent, resp: IMarkWire | ISavedWire, cleared: readonly number[]) => void,
): () => void {
   settledCbs.add(cb)
   return () => {
      settledCbs.delete(cb)
   }
}

// `removed` = the sent ids whose entry was still value-equal and so left the
// queue ([] for a lane op: its record carries what it covered).
export function onDropped(cb: (sent: Sent, status: number, removed: readonly number[]) => void): () => void {
   droppedCbs.add(cb)
   return () => {
      droppedCbs.delete(cb)
   }
}

function emit<A extends unknown[]>(cbs: Set<(...a: A) => void>, ...a: A): void {
   for (const cb of [...cbs])
      try {
         cb(...a)
      } catch (e) {
         console.error(e) // a listener's bug must not stop the round
      }
}

// ── Flushing ──────────────────────────────────────────────────────────────────
// The next batch, in spec §5.4's order: lane ops (id-set ops among them, in
// record order), then one POST /api/read per flag value (read first,
// ≤ MAX_IDS_PER_POST ids in id order), then saved ops.
function next(keepalive: boolean): Batch | null {
   if (q.lane.length > 0) return { kind: "lane", lane: q.lane[0] }
   for (const read of [true, false]) {
      const ids = [...q.read]
         .filter(([, e]) => e.read === read)
         .map(([id]) => id)
         .sort((a, b) => a - b)
      if (ids.length === 0) continue
      let n = Math.min(ids.length, MAX_IDS_PER_POST)
      if (keepalive) {
         // {"ids":[a,b,…],"read":true} within KEEPALIVE_BODY_MAX
         let size = JSON.stringify({ ids: [], read }).length
         let k = 0
         for (; k < n; k++) {
            const add = String(ids[k]).length + (k > 0 ? 1 : 0)
            if (size + add > KEEPALIVE_BODY_MAX) break
            size += add
         }
         n = Math.max(k, 1)
      }
      const chosen = ids.slice(0, n)
      const entries = new Map<number, ReadEntry>()
      for (const id of chosen) {
         const e = q.read.get(id)
         if (e !== undefined) entries.set(id, e)
      }
      return { kind: "read", read, ids: chosen, entries }
   }
   if (q.saved.length > 0) return { kind: "saved", id: q.saved[0][0], saved: q.saved[0][1] }
   return null
}

function sentOf(b: Batch): Sent {
   if (b.kind === "lane") return { kind: "lane", op: b.lane.op, record: b.lane }
   if (b.kind === "read") return { kind: "read", ids: b.ids, read: b.read }
   return { kind: "saved", id: b.id, saved: b.saved }
}

// A queued op's request: a lane op's lane mark, an id-set op's read mark.
function sendOp(op: QueuedOp, o: { i: string; keepalive: boolean }) {
   return isIds(op)
      ? apiPost<IMarkWire>("/api/read", { ids: op.ids, read: true }, o)
      : apiPost<IMarkWire>("/api/read/lane", laneOp(op.lane, op.upto, op.tier), o)
}

function send(b: Batch, i: string, keepalive: boolean): Promise<IMarkWire | ISavedWire> {
   const o = { i, keepalive }
   const r =
      b.kind === "lane"
         ? sendOp(b.lane.op, o)
         : b.kind === "read"
           ? apiPost<IMarkWire>("/api/read", { ids: b.ids, read: b.read }, o)
           : apiPost<ISavedWire>("/api/saved", { id: b.id, saved: b.saved }, o)
   return r.then((x) => x.body as IMarkWire | ISavedWire)
}

// The sent read/saved entries that are still value-equal leave the queue; a
// re-record made while the request was in flight survives.
function clearSent(b: Batch): number[] {
   const out: number[] = []
   if (b.kind === "read") {
      for (const [id, e] of b.entries) {
         const now = q.read.get(id)
         if (now !== undefined && same(now, e)) {
            q.read.delete(id)
            out.push(id)
         }
      }
   } else if (b.kind === "saved") {
      const k = q.saved.findIndex(([id]) => id === b.id)
      if (k >= 0 && q.saved[k][1] === b.saved) {
         q.saved.splice(k, 1)
         out.push(b.id)
      }
   }
   return out
}

// A 2xx: clear, apply the response in the same step, persist, notify; one
// batch, so the counts, the listeners and the queue flush once.
function ack(b: Batch, resp: IMarkWire | ISavedWire): void {
   signals.batch(() => {
      if (b.kind === "lane") {
         const k = q.lane.indexOf(b.lane)
         if (k >= 0) q.lane.splice(k, 1)
      }
      const cleared = clearSent(b)
      if (b.kind === "saved") state.applySavedOp(b.id, b.saved, resp.rgen)
      else {
         const m = resp as IMarkWire
         state.applyCounts("mark", m.rgen, m.unread, m.watch, m.cat, m)
      }
      persist()
      emit(settledCbs, sentOf(b), resp, cleared)
      if (b.kind === "lane") b.lane.settle(resp as IMarkWire)
      changed()
   })
}

// Any other 4xx: the sent entries go. A dropped lane op re-inserts what it
// covered — their intent is still valid — unless the instance changed (412).
function drop(b: Batch, status: number): void {
   signals.batch(() => {
      let removed: number[] = []
      if (b.kind === "lane") {
         const k = q.lane.indexOf(b.lane)
         if (k >= 0) {
            q.lane.splice(k, 1)
            if (status !== 412) restoreCovered(b.lane)
         }
      } else removed = clearSent(b)
      persist()
      emit(droppedCbs, sentOf(b), status, removed)
      if (b.kind === "lane") b.lane.settle(null)
      changed()
   })
   if (status === 412) state.wantRefresh()
}

// The queue's entries name another instance: they would 412. Nothing to undo
// on screen — the overlay resets with the instance.
function dropAll(): void {
   for (const r of q.lane) r.settle(null)
   q = fresh(q.i)
}

// A kept failure after which the server may have applied the request: it
// may have reached drr (our timer fired, the connection broke while online, a
// front proxy's 5xx) or did (a 2xx whose body did not parse). A refusal (408,
// 409, 429), an expired session and a fetch that failed offline never reached
// it (D230).
function mayHaveApplied(e: unknown): boolean {
   if (!(e instanceof ApiError)) return true
   if (e.kind === "timeout" || e.kind === "json") return true
   if (e.kind === "network") return navigator.onLine
   return e.kind === "http" && e.status >= 500
}

async function round(keepalive: boolean): Promise<Outcome> {
   for (;;) {
      // Before the boot state arrives, the queue is sent under its own i: a
      // replaced instance answers 412, which drops it.
      const b = next(keepalive)
      if (b === null) return "empty"
      const i = q.i
      sending = { batch: b, i }
      let resp: IMarkWire | ISavedWire
      try {
         resp = await send(b, i, keepalive)
      } catch (e) {
         sending = null
         if (keepsQueued(e)) {
            if (b.kind === "lane" && mayHaveApplied(e)) b.lane.lost = true
            return "kept"
         }
         // An instance adopted meanwhile already emptied what this answer is about.
         if (q.i === i) drop(b, e instanceof ApiError ? e.status : 0)
         if (keepalive) return "stopped"
         continue
      }
      sending = null
      if (q.i === i) ack(b, resp) // an instance adopted meanwhile owns the counts now
      if (keepalive) return "stopped"
   }
}

function start(keepalive: boolean): Promise<Outcome> {
   if (running !== null) return running
   if (empty()) return Promise.resolve("empty")
   const r: Promise<Outcome> = round(keepalive)
      .catch((e: unknown): Outcome => {
         console.error(e)
         return "kept"
      })
      .finally(() => {
         if (running === r) running = null
      })
   running = r
   return r
}

export function flush(o: { keepalive?: boolean } = {}): Promise<void> {
   return start(o.keepalive ?? false).then(() => undefined)
}

export function inFlight(): Promise<void> | null {
   return running === null ? null : running.then(() => undefined)
}

// Starts a flush round, then resolves true once the queue is empty; false as
// soon as that round stops on a kept error, at once when offline, or at
// timeoutMs. A queue held after a network error or a 409 costs a lane entry one
// failed round trip, not the whole wait (§5.3).
export function drained(timeoutMs: number): Promise<boolean> {
   if (empty()) return Promise.resolve(true)
   if (!navigator.onLine || timeoutMs <= 0) return Promise.resolve(false)
   const go = (): Promise<Outcome> => start(false).then((o) => (o === "stopped" ? go() : o))
   return new Promise((resolve) => {
      const t = setTimeout(() => resolve(false), timeoutMs)
      void go().then((o) => {
         clearTimeout(t)
         resolve(o === "empty" && empty())
      })
   })
}

// §4.3: a queue persisted under another instance is emptied before anything
// reads it; then the outbox takes the instance, together with any queue
// another tab already wrote under it, which it must not erase. Idempotent.
export function adoptInstance(i: string): void {
   if (q.i === i) return
   signals.batch(() => {
      if (!empty()) dropAll()
      q.i = i
      if (!reload(i)) persist()
      changed()
   })
}

// Load drr-outbox and wire the triggers: pagehide and hidden (keepalive),
// online, and another tab's write. Starts a flush when anything is queued.
// Returns the teardown (tests run many outboxes against one window).
export function init(): () => void {
   const loaded = parse(lsJson(OUTBOX_KEY) ?? null)
   if (loaded !== null) {
      q = loaded
      changed()
   }
   const onHidden = (): void => {
      if (document.visibilityState === "hidden") void flush({ keepalive: true })
   }
   const onPageHide = (): void => void flush({ keepalive: true })
   const onOnline = (): void => void flush()
   const onStorage = (e: StorageEvent): void => {
      if (e.key === OUTBOX_KEY)
         signals.batch(() => {
            if (reload()) changed()
         })
   }
   document.addEventListener("visibilitychange", onHidden)
   window.addEventListener("pagehide", onPageHide)
   window.addEventListener("online", onOnline)
   window.addEventListener("storage", onStorage)
   if (!empty()) void flush()
   return () => {
      document.removeEventListener("visibilitychange", onHidden)
      window.removeEventListener("pagehide", onPageHide)
      window.removeEventListener("online", onOnline)
      window.removeEventListener("storage", onStorage)
      clearTimeout(idle)
   }
}

signals.onChange(
   () => model.instance(),
   (now) => adoptInstance(now),
)
