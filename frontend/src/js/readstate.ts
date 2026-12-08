// readstate.ts — the read flags the client knows beyond the cards it holds,
// and the badges (spec §4.4, §5.2; step-5 design §5.1-5.2). Cards are
// immutable; a card's effective flag is the overlay's when the card's page is
// older than what the overlay knows.
import type { Flag } from "./core-types"
import type { IMarkWire } from "./format.gen"
import * as model from "./model"
import * as outbox from "./outbox"
import { batch, onChange, untracked } from "./signals"
import * as state from "./state"
import { atOrAbove, effectiveThreshold } from "./tier"

// An overlay entry: a Flag plus what the pills and the badges need — the
// outbox clock it was recorded at and the article's feed (−1 = unknown).
interface Entry extends Flag {
   at: number
   feed: number
   prev?: Entry
}

export interface MarkLaneHandle {
   readonly flipped: number // resident cards flipped locally
   // §5.3's three cases. Resolves once the undo is applied: true when it
   // restored all the op changed, false when an attempt of the op lost its
   // answer (outbox's `lost`), so the answer it worked from may not name
   // everything the op marked read and some of it may stay read
   // (D230). The caller says so: UNDO_LOST.
   undo(): Promise<boolean>
}

// What the reader says when an undo resolves false (D230).
export const UNDO_LOST = "Undo may have left some articles read: a reply was lost"

// A digest window's mark (D167) is a lane mark's handle that also says
// how the op ended: true once acknowledged, false when it was cancelled,
// dropped or let go, so its action can be offered again.
export interface MarkIdsHandle extends MarkLaneHandle {
   settled(): Promise<boolean>
}

const overlay = new Map<number, Entry>()
// A lane op's acknowledgement: every id its `changed` named, read as of rgen —
// one set per ack, not one entry per id (a backlog mark changes ~200k ids).
const laneAcks: Array<{ ids: ReadonlySet<number>; rgen: number }> = []
const handles = new Map<outbox.LaneRecord, LaneHandle>()
let deltaMemo: { rev: number; byFeed: Map<number, number[]> } | null = null
let seeded = "" // the instance the overlay belongs to; "" until the first install

const bump = (): void => model.readRev.update((n) => n + 1)

// One step: readstate's own call into the outbox and the overlay entries it
// writes. The queue change the call raises is followed (below) once the step
// closes, never mid-call, and the follow also takes whatever the call's reload
// of storage picked up (D122).
function step<T>(f: () => T): T {
   let out!: T
   batch(() => {
      out = f()
   })
   return out
}

// Record a queued flag for id. Its prev is the entry it replaces when that was
// finite; a queued entry's own prev carries over on a re-record.
function queue(id: number, read: boolean, feed: number, at: number): Entry {
   const old = overlay.get(id)
   const prev = old === undefined ? undefined : old.rgen === Infinity ? old.prev : old
   const e: Entry = { read, rgen: Infinity, at, feed, prev }
   overlay.set(id, e)
   return e
}

// §4.4: a card from a page whose rgen is below what the client knows takes the
// client's flag. A queued flag (Infinity) beats every page; a lane ack beats a
// page older than it.
export function effectiveRead(card: { id: number; read: boolean }, pageRgen: number): boolean {
   const e = overlay.get(card.id)
   const known = e !== undefined && e.rgen > pageRgen ? e : undefined
   const floor = Math.max(pageRgen, known?.rgen ?? -Infinity)
   for (let k = laneAcks.length - 1; k >= 0 && laneAcks[k].rgen > floor; k--)
      if (laneAcks[k].ids.has(card.id)) return true
   return known !== undefined ? known.read : card.read
}

// The queued overlay entries follow the outbox (spec §5.4 "Two tabs"). After
// another tab's write is taken, an entry the queue no longer holds falls back
// as a drop does, and a refresh fetches the counts of whoever sent it; one
// another tab queued joins; one whose flag another tab changed takes it. A
// pending lane op of ours holds its entries; one whose record left the queue
// unseen here lets them go. Nothing is followed before the overlay's install
// (§4.3): the install seeds it.
function follow(): void {
   if (seeded === "" || seeded !== state.instance()) return
   const pending = new Set(outbox.pendingLaneRecords())
   const held = new Set<Entry>()
   for (const [rec, h] of handles)
      if (pending.has(rec)) h.hold(held)
      else handles.delete(rec) // settled null by the reload that dropped it: its undo is a no-op
   const queued = outbox.pendingRead()
   const at = outbox.clock()
   let lost = false
   for (const [id, e] of overlay) {
      if (e.rgen !== Infinity || held.has(e)) continue
      const now = queued.get(id)
      if (now !== undefined) {
         if (now.read !== e.read) queue(id, now.read, now.feed, at)
      } else {
         lost = true
         if (e.prev === undefined) overlay.delete(id)
         else overlay.set(id, e.prev)
      }
   }
   for (const [id, n] of queued) if (overlay.get(id)?.rgen !== Infinity) queue(id, n.read, n.feed, at)
   if (lost) state.wantRefresh()
}

// A card as a mark names it: its feed (−1 unknown), its effective flag and
// its relevance tier (null or absent: unscored or unknown), which the queued
// entry keeps for the badges under a threshold (D189).
export interface MarkCard {
   id: number
   f: number
   read: boolean
   tier?: number | null
}

// Marks applied locally at once and sent through the outbox (spec §5.2). Only
// cards whose effective flag differs are recorded; returns how many flipped.
export function mark(cards: ReadonlyArray<MarkCard>, read: boolean): number {
   const flips = cards.filter((c) => c.read !== read)
   if (flips.length === 0) return 0
   step(() => {
      outbox.recordRead(
         flips.map((c) => ({ id: c.id, feed: c.f, wasRead: c.read, tier: c.tier })),
         read,
      )
      const at = outbox.clock()
      for (const c of flips) queue(c.id, read, c.f, at)
   })
   return flips.length
}

class LaneHandle implements MarkIdsHandle {
   readonly flipped: number
   private readonly rec: outbox.LaneRecord
   private readonly inst = state.instance() // the instance the op's ids belong to
   private readonly before: Map<number, Entry | undefined> // what the overlay held before the op
   private readonly ours: Map<number, Entry> // the entries the op wrote
   private readonly known: Map<number, MarkCard> // the cards the op was made over, by id
   private resp: IMarkWire | null | undefined // undefined until the op settles
   private undoing: Promise<boolean> | null = null

   constructor(
      rec: outbox.LaneRecord,
      flipped: number,
      before: Map<number, Entry | undefined>,
      ours: Map<number, Entry>,
      known: Map<number, MarkCard>,
   ) {
      this.rec = rec
      this.flipped = flipped
      this.before = before
      this.ours = ours
      this.known = known
   }

   settled(): Promise<boolean> {
      return this.rec.settled().then((r) => r !== null)
   }

   // While the op is pending, follow() leaves the entries it wrote alone.
   hold(into: Set<Entry>): void {
      for (const e of this.ours.values()) into.add(e)
   }

   // The op was acknowledged: what it flipped or covered is read as of the
   // response — unless a newer mark was queued for that id since.
   acked(resp: IMarkWire): void {
      this.resp = resp
      for (const [id, e] of this.ours)
         if (overlay.get(id) === e) overlay.set(id, { read: true, rgen: resp.rgen, at: e.at, feed: e.feed })
   }

   dropped(status: number): void {
      this.resp = null
      this.restore(status === 412)
   }

   // The rendering before the op comes back. On a 412 the covered entries are
   // not re-queued, so a queued entry falls back to its own prev.
   private restore(gone: boolean): void {
      for (const [id, e] of this.ours) {
         if (overlay.get(id) !== e) continue
         let b = this.before.get(id)
         if (gone && b !== undefined && b.rgen === Infinity) b = b.prev
         if (b === undefined) overlay.delete(id)
         else overlay.set(id, b)
      }
   }

   undo(): Promise<boolean> {
      this.undoing ??= this.startUndo()
      return this.undoing
   }

   private startUndo(): Promise<boolean> {
      const cancelled = step(() => {
         // 1. Not yet sent: the op goes, its covered entries come back.
         if (!outbox.cancelLane(this.rec)) return false
         handles.delete(this.rec)
         this.resp = null
         this.restore(false)
         return true
      })
      if (cancelled) return Promise.resolve(this.whole())
      if (this.resp !== undefined) {
         // 2. Settled. A drop (null) already restored everything.
         if (this.resp !== null) this.undoAcked(this.resp)
         return Promise.resolve(this.whole())
      }
      // 3. In flight: case 2 once it settles.
      return this.rec.settled().then((r) => {
         if (r !== null) this.undoAcked(r)
         return this.whole()
      })
   }

   // Whether the undo restored all the op changed: not when an attempt of it
   // lost its answer, which the server may have applied (D230).
   // A cancel or a drop after such an attempt restores the rendering, not
   // what that attempt marked. After an instance change nothing of the op's
   // is on screen to restore.
   private whole(): boolean {
      return !this.rec.lost || state.instance() !== this.inst
   }

   // Mark unread what the op flipped, except what the user had marked read
   // before it (the server flipped those only because that mark was still
   // queued), plus what the user had marked unread and the op superseded.
   private undoAcked(resp: IMarkWire): void {
      // After an instance change the op's ids name other articles (§15 #21).
      // Cases 1 and 3 need no check: the instance's install settled the record.
      if (state.instance() !== this.inst) return
      const covered = this.rec.covered
      const ids = new Set<number>()
      for (const id of resp.changed) if (covered.get(id)?.read !== true) ids.add(id)
      for (const [id, e] of covered) if (!e.read) ids.add(id)
      if (ids.size === 0) return
      const entries = [...ids]
         .sort((a, b) => a - b)
         .map((id) => {
            const e = covered.get(id)
            const c = this.known.get(id)
            return { id, feed: e?.feed ?? c?.f ?? -1, wasRead: true, tier: e?.tier ?? c?.tier }
         })
      step(() => {
         outbox.recordRead(entries, false)
         const at = outbox.clock()
         for (const e of entries) queue(e.id, false, e.feed, at)
      })
   }
}

// Mark all read (spec §5.2): the resident cards ≤ upto flip at once and stay
// on screen as read (D32); every queued entry the op covers turns read too.
// `covers` is the lane's membership test; the outbox applies id ≤ upto.
// `tier` is the threshold the lane shows (D189): the server marks
// nothing under it, so `resident` and `covers` name only what it shows.
export function markLane(
   lane: string,
   upto: number,
   resident: ReadonlyArray<MarkCard>,
   covers: (id: number, feed: number) => boolean,
   tier = 0,
): MarkLaneHandle {
   const flipped = resident.filter((c) => c.id <= upto && !c.read)
   return track(() => outbox.recordLane({ lane, upto, tier }, covers), flipped, resident)
}

// Mark a digest edition's window read (D167): one id-set op, queued
// and undone as a lane op is (undoAcked), from the server's answer of what
// it flipped. `known` is every card the reader holds with its
// effective flag; those of the ids that are unread flip at once, and the rest
// move with the answer's `changed`.
export function markIds(ids: readonly number[], known: ReadonlyArray<MarkCard>): MarkIdsHandle {
   const named = new Set(ids)
   const flipped = known.filter((c) => named.has(c.id) && !c.read)
   return track(() => outbox.recordIds(ids), flipped, known)
}

// A queued op's local half: the flipped cards and every queued entry it
// covered turn read now, held against follow() until the op settles.
function track(
   record: () => outbox.LaneRecord,
   flipped: ReadonlyArray<{ id: number; f: number }>,
   resident: ReadonlyArray<MarkCard>,
): LaneHandle {
   return step(() => {
      const rec = record()
      const at = outbox.clock()
      const before = new Map<number, Entry | undefined>()
      const ours = new Map<number, Entry>()
      const touch = (id: number, feed: number): void => {
         if (ours.has(id)) return
         before.set(id, overlay.get(id))
         ours.set(id, queue(id, true, feed, at))
      }
      for (const c of flipped) touch(c.id, c.f)
      for (const [id, e] of rec.covered) touch(id, e.feed)
      const h = new LaneHandle(rec, flipped.length, before, ours, new Map(resident.map((c) => [c.id, c])))
      handles.set(rec, h) // before the follow: the op's entries are held, not lost
      return h
   })
}

// The client's own read marks on ids above `id` recorded after `since` (the
// outbox clock when a range's newer_unread was fetched): the pills' subtraction.
export function ownMarksAbove(id: number, since: number, inLane: (id: number, feed: number) => boolean): number {
   let n = 0
   for (const [x, e] of overlay) if (x > id && e.read && e.at > since && inLane(x, e.feed)) n++
   return n
}

// ── Badges ────────────────────────────────────────────────────────────────────
// The relevance threshold the badges count at (D189): the device's
// (model.minTier, nav's) while the state has a profile, else 0. Above 0 a
// badge is the unread its threshold shows, the sum of the applied buckets at
// or above it (atOrAbove), ± the queued entries of the tiers it shows (each
// carries its card's tier; an unscored or unknown one counts at 0 only), so a
// mark moves the badge at once, online or offline (spec §4.4). At 0 it is the
// applied count ± the whole queue, as ever. Read untracked, like every nav
// read.
export function threshold(): number {
   return effectiveThreshold(
      state.db.rprof,
      untracked(() => model.minTier()),
   )
}

// Per feed, the queued read entries' effect plus that of every entry an
// unsettled lane op covered (so the badge never jumps up when mark-all-read
// supersedes individual marks), in the state's buckets [unscored, skip, maybe,
// read, must] by each entry's tier (D189). The op itself is not
// counted (§16 Q3). Keyed on the outbox's revision, which moves on every queue
// change; its clock moves on records only, and an ack must recompute. Read
// untracked: a memo key, not a dependency (readRev is the badges' signal).
function deltas(): Map<number, number[]> {
   const rev = untracked(() => outbox.revision())
   if (deltaMemo?.rev === rev) return deltaMemo.byFeed
   const byFeed = new Map<number, number[]>()
   const add = (e: outbox.ReadEntry): void => {
      const d = e.read && !e.wasRead ? -1 : !e.read && e.wasRead ? 1 : 0
      if (d === 0) return
      let b = byFeed.get(e.feed) // −1 (unknown) is no state feed
      if (b === undefined) byFeed.set(e.feed, (b = [0, 0, 0, 0, 0]))
      b[e.tier === undefined ? 0 : e.tier + 1] += d
   }
   for (const e of outbox.pendingRead().values()) add(e)
   for (const r of outbox.pendingLaneRecords()) for (const e of r.covered.values()) add(e)
   deltaMemo = { rev, byFeed }
   return byFeed
}

// The applied count ± the queued read entries for that feed (spec §4.4);
// above a threshold, the buckets and the entries at or above it.
export function feedUnread(feed: number): number {
   const f = state.db.feeds[feed]
   const t = threshold()
   const d = atOrAbove(deltas().get(feed), t)
   return Math.max(0, (t > 0 ? atOrAbove(f?.ut, t) : (f?.unread ?? 0)) + d)
}

// An applied count, or above a threshold its buckets at or above it.
function applied(c: { unread: number; ut: readonly number[] } | undefined): number {
   const t = threshold()
   return t > 0 ? atOrAbove(c?.ut, t) : (c?.unread ?? 0)
}

// Applied counts only: neither a card nor an outbox entry carries an article's
// hits (spec §4.4).
export function watchUnread(rule: string): number {
   return applied(state.db.watch[rule])
}

// A branch's badge, −1 for "No category" (D136): applied counts
// only, like a watch rule's, for the same reason; each mark response's `cat`
// moves them (state.applyCounts).
export function categoryUnread(id: number): number {
   return applied(id === -1 ? state.db.uncategorized : state.db.categories[id])
}

export function tagUnread(tag: string): number {
   let n = 0
   for (const f of Object.values(state.db.feeds)) if (f.tag === tag) n += feedUnread(f.id)
   return n
}

export function allUnread(): number {
   let n = 0
   for (const f of Object.values(state.db.feeds)) n += feedUnread(f.id)
   return n
}

// ── The outbox's outcomes ─────────────────────────────────────────────────────
// Each runs inside its transition's batch; the queue's follow below bumps
// readRev once the batch closes.
outbox.onSettled((sent, resp, cleared) => {
   if (sent.kind === "saved") return
   const m = resp as IMarkWire
   if (sent.kind === "read") {
      // Only the ids the outbox actually cleared take the response's rgen: one
      // re-recorded meanwhile is still queued and must beat every page.
      for (const id of cleared) {
         const e = overlay.get(id)
         if (e !== undefined && e.rgen === Infinity)
            overlay.set(id, { read: sent.read, rgen: m.rgen, at: e.at, feed: e.feed })
      }
   } else {
      if (m.changed.length > 0) laneAcks.push({ ids: new Set(m.changed), rgen: m.rgen })
      handles.get(sent.record)?.acked(m)
      handles.delete(sent.record)
   }
})

outbox.onDropped((sent, status, removed) => {
   if (sent.kind === "saved") return
   if (sent.kind === "read") {
      for (const id of removed) {
         const e = overlay.get(id)
         if (e === undefined || e.rgen !== Infinity) continue
         if (e.prev === undefined) overlay.delete(id)
         else overlay.set(id, e.prev)
      }
   } else {
      handles.get(sent.record)?.dropped(status)
      handles.delete(sent.record)
   }
})

// Every install and every queue change (another tab's write above all) moves
// the badges and may move the overlay: followed once per change, when its
// step or transition closes. §4.3: on every install, the outbox drops a queue
// persisted under another instance FIRST; only then does the overlay seed from
// what it kept. follow() seeds it, and lets every lane op of the old instance
// go. One effect for both, so an install that also empties the queue bumps
// readRev in one pass (D122).
onChange(
   () => [model.instance(), outbox.revision()] as const,
   ([now]) => {
      if (now !== seeded) {
         outbox.adoptInstance(now)
         seeded = now
         overlay.clear()
         laneAcks.length = 0
      }
      follow()
      bump()
   },
)
