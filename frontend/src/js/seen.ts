// The seen frontier — persistence, the explicit gestures, one step of undo, and
// every unread tally derived from it. Split out of nav.ts (finding ENG3): nav
// owns the filter state machine and calls in here, never the reverse, so the
// module graph stays acyclic. Nothing in this file reads nav state; the two
// facts the frontier writes need — is this a PEEK mode, and which feeds are the
// active filter's members — arrive as an explicit `FrontierScope`.
//
// A feed's seen position is its read high-water: recordSeen only RAISES it,
// markUnreadFrom is the one explicit rewind, and every write goes through
// persistSeen so no mutation ships without its per-key ordering stamp.
import * as data from "./data-static"
import { seenKey, seenTsKey } from "./keys"
import * as model from "./model"
import { feedIdOf } from "./route"
import { onChange } from "./signals"
import { readNumMap, stampTsMap } from "./storage"
import * as sync from "./sync"

// The seen map's key grammar, owned HERE with the shape it indexes: one
// spelling of "feed:<id>" for this module and every consumer that indexes the
// returned map (nav, list, picker) — the same single-owner move keys.ts made
// for the storage key names.
const FEED_PREFIX = "feed:"
export function feedKey(id: number): string {
   return FEED_PREFIX + id
}

// Per-store keys (docs/MULTI-STORE-SPEC.md §4.2): namespaced by the ACTIVE
// store's mid, the lane nav is reading. For the home store (mid "0") these
// resolve to the bare legacy names (srr-seen / srr-seen-ts), so a single-store
// user's state is unchanged.
const seenK = () => seenKey(data.activeStore().mid)
const seenTsK = () => seenTsKey(data.activeStore().mid)

// What the frontier writes need to know about the ACTIVE FILTER, passed in by
// nav rather than read from it:
//   • `peek` — ★ Saved / search, the modes that never touch a frontier at all.
//   • `members` — the feed ids of the filter's membership (filter.feeds keys),
//     the "navigation list" a raise applies across. Iterated exactly once.
export interface FrontierScope {
   peek: boolean
   members: Iterable<number>
}

export function readSeen(): Record<string, number> {
   return readSeenFor(data.activeStore().mid)
}

// One mount's parsed seen map by id — the peer-store variant of readSeen (the
// picker's store rollup tallies a NON-active store's frontier). This module
// owns the localStorage shape, so the parse lives here, never at a caller.
export function readSeenFor(mid: string): Record<string, number> {
   return readNumMap(seenKey(mid))
}

// Persist a mutated seen map and stamp the per-key ordering timestamps
// (srr-seen-ts, profile.ts's `st`) for the keys this mutation touched — the
// unix-second that lets sync order a key's latest local action (raise or
// explicit rewind) against other devices. Every seen write goes through here
// so no mutation ships unordered.
function persistSeen(seen: Record<string, number>, touched: string[]): void {
   localStorage.setItem(seenK(), JSON.stringify(seen))
   stampTsMap(seenTsK(), touched)
}

// Publish a map just persisted — a COPY: callers keep the map they wrote
// (recordSeen hands it to pendingRight), and the atom's value must never change
// under its readers. Every writer calls this LAST, outside its try: the flush it
// triggers runs every effect over the seen map, and a throwing one must neither
// skip the writer's bookkeeping nor be swallowed as "nothing moved".
function publishMap(seen: Record<string, number>): void {
   model.seen.set({ ...seen })
}

// Another tab wrote this store's map while this one was hidden (the storage
// listener below): the model is behind localStorage until the next publish.
let staleFromOtherTab = false

// Publish the ACTIVE store's seen map as stored — for a write that bypassed
// persistSeen (a profile merge wrote localStorage itself) and for the first
// publish after boot. The only other writer of model.seen is publishMap.
export function publishSeen(): void {
   staleFromOtherTab = false
   model.seen.set(readSeen())
}

// model.seen names the ACTIVE store's map as stored, so a store switch and a
// profile merge (S14) republish it. The first run only subscribes: at import
// time the data layer may not have booted, and app.ts publishes once after
// data.init().
onChange(
   () => [model.activeMid(), model.profileRev()] as const,
   ([, merge], [, prevMerge]) => {
      // A merge may have brought keys for feeds this store no longer has.
      if (merge !== prevMerge) pruneSeen()
      publishSeen()
   },
)

// Another tab wrote this store's seen map (the event fires in every OTHER tab;
// a null key is a clear()): republish, so this tab's rows, badge and pill follow
// — the list reads the model, never localStorage. A HIDDEN tab only notes it:
// every republish re-runs the unread tally, the chrome probe and the row pass,
// once per article the other tab steps through, for a surface nobody sees. It
// catches up once, on becoming visible (staleFromOtherTab, cleared by every
// publish). Nothing is lost meanwhile — this tab's own writes read localStorage
// fresh and publish the whole map.
window.addEventListener("storage", (e) => {
   if (e.key !== null && e.key !== seenK()) return
   if (document.hidden) staleFromOtherTab = true
   else publishSeen()
})
document.addEventListener("visibilitychange", () => {
   if (!document.hidden && staleFromOtherTab) publishSeen()
})

// The parsed seen map (feed key → last-viewed chronIdx) under its list-surface
// name — one function, two exports, so the list's per-row read/unread dot and
// nav's own reads are visibly the same map.
export { readSeen as getSeenMap }

// A row is unread when its feed was never seen on this device, or the row's
// chronIdx is strictly after the feed's seen high-water — the same rule
// unreadCount/feedUnread count by (never-seen = all unread).
export function isRowUnread(chronIdx: number, feedId: number, seenMap: Record<string, number>): boolean {
   const s = seenMap[feedKey(feedId)]
   return s === undefined || chronIdx > s
}

// A feed stores its own seen position — its read high-water (the newest chron
// ever marked seen for it; recordSeen only raises it, markUnreadFrom is the
// explicit rewind). A tag has no position of its own: it resumes from the oldest seen
// position (min seen chronIdx) among its member feeds, so opening the tag
// drops you at the least-recently-read member and no member's unread (each of
// which sits at or after that member's own seen position) is skipped to the
// left. Reading on still advances the tag, since the min only rises once that
// furthest-behind member is read on. undefined === never seen on this device
// (feed) / no member feed seen yet (tag).
export function getSeen(token: string): number | undefined {
   const seen = readSeen()
   const id = feedIdOf(token)
   if (id !== null) return seen[feedKey(id)]
   let min: number | undefined
   for (const ch of Object.values(data.db.feeds))
      if (ch.tag === token) {
         const s = seen[feedKey(ch.id)]
         if (s !== undefined && (min === undefined || s < min)) min = s
      }
   return min
}

// One member's unread given its seen index: its articles strictly after that
// position, or — when the feed was NEVER seen on this device (undefined) —
// its full backlog (countAll). A never-seen feed counts as fully unread so
// its row badge matches its tag header (tagUnreadFromCounts) and the
// unseen-only nav that would walk its whole history; a fresh device thus
// shows a count on every feed, not a blank. Both terms come from the same idx
// counting (countAll − countLeft) so db.gz total_art drift can't skew it, and
// the boundary pack is the resident latest pack whenever seen is recent (zero
// fetches; the never-seen branch is sync countAll — no fetch at all). Shared
// by unreadCounts and (through tallyWith's rare fallback) pendingRight.
//
// Accounted on ENTER, not on leave: the article you open is marked seen on
// ARRIVAL (recordSeen), so it drops out of this count the instant you read it —
// there is no "current article" pad holding it as still-unread until you step
// away. The badge is the plain true unread — and the reader's pending pill is
// these same counts with each frontier floored at the cursor (pendingRight),
// identical on every recorded landing. It also agrees with the list's
// per-row read/unread dots (isRowUnread), which already treat the current
// article as read. Switching filters lands on an already-seen resume article
// and records nothing (switchFilter resolves record:false), so a switch never
// moves this count — only reading forward does.
async function feedUnread(ch: IFeed, seenIdx: number | undefined): Promise<number> {
   const map = new Map([[ch.id, ch.add_idx ?? 0]])
   if (seenIdx === undefined) return data.countAll(map)
   const upTo = Math.min(seenIdx + 1, data.db.total_art)
   return Math.max(0, data.countAll(map) - (await data.countLeft(upTo, map)))
}

// The one tally body shared by the badges and the pill: the batched latest-tail
// pass (data.unreadTally) with the per-feed feedUnread oracle as the `rare`
// fallback, parameterized on the seen accessor so pendingRight can floor each
// frontier at the cursor while unreadCounts reads the map verbatim. Keeping
// both callers on one body is what makes badge↔pill drift structurally
// impossible — they can only differ by the seenOf they pass.
export async function tallyWith(
   chs: IFeed[],
   seenOf: (id: number) => number | undefined,
): Promise<Map<number, number>> {
   const { counts, rare } = data.unreadTally(chs, seenOf)
   await Promise.all(rare.map(async (ch) => counts.set(ch.id, await feedUnread(ch, seenOf(ch.id)))))
   return counts
}

// Batched per-feed unread: reads the seen map once and tallies EVERY feed in
// one synchronous latest-tail pass (data.unreadTally — the old path re-scanned
// the same resident pack once per feed, O(feeds × tail) on every lane-cycle
// keypress in unread-only mode and every picker open). Feeds whose seen
// frontier predates the latest pack come back in `rare` and fall back to the
// per-feed feedUnread oracle — the exact formula the pass mirrors, kept as
// the in-code source of truth (and the differential test's anchor) so the
// badge↔pill agreement can't drift. Maps feed id → unread (a never-seen feed
// maps to its full backlog).
export function unreadCounts(chs: IFeed[]): Promise<Map<number, number>> {
   const seenMap = readSeen()
   return tallyWith(chs, (id) => seenMap[feedKey(id)])
}

// The tag-header aggregate the dropdown displays as the tag badge: the sum of
// its members' per-feed unread, read straight from the `unreadCounts` map
// already computed for the row badges (no recount — the previous async
// tagUnreadCount re-ran feedUnread for every tag member, so tagged feeds were
// scanned twice per menu open). feedUnread already counts a never-seen member as
// its full backlog and (in unseen-only mode) the unread article you're sitting
// on as still-unread, so the badge is a plain sum and the row badges beneath the
// header add up to it. A tag has no count of its own; this derives it from its
// members. Synchronous: the counts are already resolved. Returns ≥ 0 (0 =
// nothing unseen). The Math.max guards any stray negative / a member missing
// from the map down to 0.
export function tagUnreadFromCounts(group: IFeed[], counts: Map<number, number>): number {
   return group.reduce((sum, ch) => sum + Math.max(0, counts.get(ch.id) ?? 0), 0)
}

// Returns the parsed (and, when anything moved, persisted) seen map so the caller
// (resolve → showFeed → pendingRight) can reuse it without re-reading srr-seen in
// the same tick; undefined when nothing was read (a peek mode or an unknown feed)
// or the read threw, in which case pendingRight falls back to a fresh read.
// `feedId` is the opened article's own feed — all this needs of the article.
export function recordSeen(feedId: number, pos: number, scope: FrontierScope): Record<string, number> | undefined {
   // Peek modes never touch the seen frontier. Search (q:) jumps to hits, not a
   // contiguous read-through — advancing here would mark everything up to the
   // hit as seen. ★ Saved is the same shape: re-reading an archived item is not
   // resuming its feed. A saved/search article you peek at stays unread until
   // you actually read it in its feed.
   if (scope.peek) return
   const ch = data.db.feeds[feedId]
   if (!ch) return
   // Opening an article marks every OLDER article in the navigation list as
   // seen: for the article's own feed AND each other feed in the active
   // filter (the list you're reading), raise its seen frontier to pos so
   // all of its articles at-or-below pos read as seen — the chronological
   // "everything before here is caught up" the reader expects. A one-way
   // raise for EVERY feed, the current one included: stepping back to an
   // older article re-reads it without un-marking anything — read progress
   // only rewinds through the explicit markUnreadFrom gesture. (The own feed
   // is raised outside the loop because a deep-linked article's feed can
   // sit outside the filter membership.) Search and saved both returned
   // above, so this only fires for feed/tag/[ALL] navigation — the
   // contiguous read-throughs where a "previous = seen" frontier across
   // feeds is meaningful.
   let moved: Record<string, number | undefined> = {}
   return writeSeen(
      (seen) => {
         moved = {}
         const raise = (id: number) => writeFrontier(seen, moved, id, (prev) => prev === undefined || prev < pos, pos)
         raise(feedId)
         for (const id of scope.members) if (id !== feedId) raise(id)
         return Object.keys(moved)
      },
      () => snapshotRaise(moved, pos),
   )?.seen
}

// The one frame every frontier write shares: read the map, let `mutate` move
// what it moves and name the keys it touched, then — only when something moved
// — persist those keys, run `afterPersist` (the undo snapshot), queue the sync
// push and publish the map. Storage that throws anywhere answers null with
// nothing published (the in-memory map is dropped with it); a mutation that
// moved nothing answers the map read, unpublished, for a caller that reuses it.
function writeSeen(
   mutate: (seen: Record<string, number>) => string[],
   afterPersist?: () => void,
): { seen: Record<string, number>; written: boolean } | null {
   let seen: Record<string, number>
   let touched: string[]
   try {
      seen = readSeen()
      touched = mutate(seen)
      if (touched.length > 0) {
         persistSeen(seen, touched)
         afterPersist?.()
         sync.pushSoon()
      }
   } catch {
      return null
   }
   if (touched.length > 0) publishMap(seen)
   return { seen, written: touched.length > 0 }
}

// RDR1/RDR2 — reversibility for the frontier RAISES.
//
// The frontier model is deliberate and stays: opening an article marks
// everything older across the filter as read, because that is what "I'm caught
// up to here" means. What erodes trust in the unread numbers is that the big
// version of it — tapping the newest headline on [ALL], or Mark all read —
// is silent AND irreversible: a backlog you meant to keep is gone with no
// signal that anything happened and no way back.
//
// So a raise snapshots the frontiers it moved. Nothing else changes: no
// per-article read set, no confirm dialog in the way of the common case. The
// caller (app.ts) asks how many articles the move actually consumed and, past a
// threshold, offers one Undo.
export interface FrontierUndo {
   // The MOUNT the raise happened on — the first thing every consumer checks.
   //
   // The reader mounts N stores and every per-store piece of device state is
   // namespaced by a mount id, because chronIdx AND feed id are only unique
   // WITHIN a mount: `feed:7` in store A is a different feed from `feed:7` in
   // store B, and `seenK()` resolves the ACTIVE store's key lazily, at the
   // moment of the write. A snapshot outlives its own offer by design (the
   // snackbar answers seconds later, ./menus), and nothing invalidates it
   // across a store switch — switchMount, a mount pick in the filter picker
   // and a back/forward setActive all leave the snackbar up and clickable. So
   // without this field, replaying a snapshot after a switch would write store
   // A's frontiers into `srr-seen@<B>`, and it would not self-heal: persistSeen
   // stamps every touched key at NOW and sync.pushSoon() publishes, so
   // profile.ts's per-key LWW would propagate the wrong frontier fleet-wide —
   // lowering one re-floods a lane, raising one eats an unread backlog.
   //
   // (list.ts's row-swipe record carries the same stamp for the same reason,
   // and compares it first for the same reason. This is that argument for the
   // shared path the reader itself uses.)
   mid: string
   // Previous value per touched key; undefined = the key did not exist. Only
   // touched keys are here — an untouched member's unread is identical before
   // and after, so it cannot contribute to the size of the move.
   prev: Record<string, number | undefined>
   // Where those frontiers were moved TO, so the size can be measured after the
   // fact without having counted anything on the hot path.
   to: number
}

let lastRaise: FrontierUndo | null = null
// Whether the caller has already had its chance to offer lastRaise. The
// snapshot OUTLIVES the offer — the snackbar's Undo fires seconds later, and
// undoFrontierMove still has to work then — so "offered" is a second bit rather
// than just clearing the snapshot.
let raiseOffered = false

// The raise still WAITING to be offered, if any — asked once per raise.
//
// It has to be once, because the caller asks on every render: a render that
// moved no frontier of its own (stepping BACKWARDS, a filter switch, any read
// in the peek modes, which never raise at all) leaves the previous snapshot in
// place, and without this bit each of those would re-measure and re-announce a
// jump that happened long ago. Reading still does not CONSUME the snapshot —
// markFrontierUndoOffered does — so the offer's own Undo can act on it after.
// A snapshot taken on another mount is not pending HERE: the offer names a
// number of articles in a store the user is no longer looking at, and its keys
// address that store's feeds. It is refused rather than cleared — the snapshot
// stays valid for its own lane, and a switch back finds it exactly as it was.
export function pendingFrontierUndo(): FrontierUndo | null {
   if (raiseOffered || !lastRaise) return null
   return lastRaise.mid === data.activeStore().mid ? lastRaise : null
}

// The caller has now had its chance at the pending raise: don't offer it again.
// Called whether or not the offer was actually shown — a move too small to
// mention is still a move already considered, and re-measuring it on every
// subsequent render is the same waste for none of the value.
export function markFrontierUndoOffered(): void {
   raiseOffered = true
}

// How many articles a raise actually consumed: the filter's unread before the
// move minus its unread after. Both sides go through the same tally the badges
// use, so the number the snackbar reports is the number the badges just lost.
// Async and deliberately OFF the navigation path — recordSeen stays a couple of
// localStorage writes.
export async function frontierUndoSize(u: FrontierUndo): Promise<number> {
   // Mount first, before `data.db.feeds` is even touched: those keys name the
   // OTHER store's feed ids, so every feed they happen to resolve to here is a
   // different publication and the measurement would be fiction — a plausible
   // number for a move that never happened in this lane.
   if (u.mid !== data.activeStore().mid) return 0
   const chs = Object.keys(u.prev)
      .map((k) => data.db.feeds[Number(k.slice(FEED_PREFIX.length))])
      .filter(Boolean)
   if (chs.length === 0) return 0
   const before = await tallyWith(chs, (id) => u.prev[feedKey(id)])
   const after = await tallyWith(chs, () => u.to)
   let n = 0
   for (const ch of chs) n += Math.max(0, (before.get(ch.id) ?? 0) - (after.get(ch.id) ?? 0))
   return n
}

// Put the snapshotted frontiers back. It writes through persistSeen like every
// other mutation, so the per-key `st` stamps are refreshed to NOW — an undo is
// itself the newest thing that happened to those keys, and only a newer stamp
// makes profile.ts's per-key LWW propagate a lowering instead of letting another
// device's stale raise win. (That is also why a key that did not exist is
// restored as -1 rather than deleted: markUnreadFrom's precedent — -1 reads as
// never-seen everywhere, and keeping the key keeps its stamp.)
//
// The snapshot is the CALLER'S, passed in rather than read from lastRaise: the
// offer is shown at one moment and answered at another, and a raise landing in
// between must not silently re-point the button. "Undo" undoes the move whose
// size it announced, or nothing.
//
// Either way it clears the pending state: those frontiers have just been
// rewritten, so any snapshot still waiting describes a store state that no
// longer exists, and replaying it would only raise them back.
//
// A REFUSAL is not that, which is why both refusals sit ABOVE the clear: this
// writes through `seenK()`, the ACTIVE store's key, so a snapshot from another
// mount would land its keys in the wrong store's map (see FrontierUndo.mid).
// Declining it must leave THIS store's own pending offer alone — clearing first
// would let a stray foreign Undo silently consume the offer belonging to the
// lane the user is actually reading.
export function undoFrontierMove(u: FrontierUndo): boolean {
   if (!u || u.mid !== data.activeStore().mid) return false
   lastRaise = null
   raiseOffered = false
   return (
      writeSeen((seen) => {
         const touched: string[] = []
         for (const [key, prev] of Object.entries(u.prev)) {
            const want = prev ?? -1
            if (seen[key] === want) continue
            seen[key] = want
            touched.push(key)
         }
         return touched
      })?.written ?? false
   )
}

// Drop the pending offer outright. Any newer raise replaces it anyway, so this
// exists for the callers that need a known-empty slot rather than for the normal
// lifecycle: the tests' per-case isolation, and any future caller that wants to
// abandon a raise instead of offering it (markFrontierUndoOffered is the
// "offered, don't repeat" half).
export function clearFrontierUndo(): void {
   lastRaise = null
   raiseOffered = false
}

// Record a raise as undoable, keeping only the keys it actually moved. Called
// after the write lands, so a failed write leaves no offer behind. A newer raise
// always replaces an older pending one: the offer is for the last thing that
// happened, and stacking them would let one Undo skip a step.
//
// The mount is stamped HERE, at the write, rather than read back at the undo —
// that is the whole point: by the time the snackbar is answered, the active
// store may be a different one.
function snapshotRaise(prev: Record<string, number | undefined>, to: number): void {
   lastRaise = { mid: data.activeStore().mid, prev, to }
   raiseOffered = false
}

// One feed's seen-frontier write: set seen[key]=value when shouldMove(prev)
// holds, recording the key's PRE-MOVE value in `moved`. The shared primitive
// behind BOTH recordSeen's per-feed raise and the two explicit frontier
// gestures below, so the seen-write discipline (key shape, undo bookkeeping)
// lives in one place — and the undo record is written by the only code that
// knows a move happened, rather than assembled beside it from a parallel map
// of every key CONSIDERED plus a list of the ones that moved.
function writeFrontier(
   seen: Record<string, number>,
   moved: Record<string, number | undefined>,
   feedId: number,
   shouldMove: (prev: number | undefined) => boolean,
   value: number,
): void {
   const key = feedKey(feedId)
   const prev = seen[key]
   if (shouldMove(prev)) {
      seen[key] = value
      moved[key] = prev
   }
}

// The loop-and-commit body shared by markAllRead/markUnreadFrom: move every
// filter member's frontier to `value` where shouldMove(prev) holds, then persist
// + push. Peek modes (saved/search) have no frontier to move. Returns whether
// anything actually changed (the caller only rebuilds / re-counts when it did).
// `undoable` is set for the RAISES only. The rewind (markUnreadFrom) is already
// the explicit, deliberate gesture — it is what an undo would be — so offering
// to undo it would just be a second way to spend the same intent, and it would
// overwrite the raise snapshot the user actually wants back.
function moveFrontier(
   shouldMove: (prev: number | undefined) => boolean,
   value: number,
   undoable: boolean,
   scope: FrontierScope,
): boolean {
   if (scope.peek) return false
   let moved: Record<string, number | undefined> = {}
   return (
      writeSeen(
         (seen) => {
            moved = {}
            for (const feedId of scope.members) writeFrontier(seen, moved, feedId, shouldMove, value)
            return Object.keys(moved)
         },
         () => {
            if (undoable) snapshotRaise(moved, value)
         },
      )?.written ?? false
   )
}

// Mark the whole current feed/tag/[ALL] selection read: raise every filter
// member's seen frontier to the newest chron in the store — the same one-way
// high-water recordSeen writes for "other" feeds, so a foreign chron as the
// frontier is the established shape. Pure raise ⇒ trivially compatible with
// sync's merge. Peek modes (saved/search) have no frontier to move and return
// untouched. Returns whether anything actually changed (the caller only
// rebuilds the list / re-counts when it did).
export function markAllRead(scope: FrontierScope): boolean {
   if (data.db.total_art === 0) return false
   const top = data.db.total_art - 1
   return moveFrontier((prev) => prev === undefined || prev < top, top, true, scope)
}

// The explicit unread rewind — the ONLY path that lowers a seen frontier:
// mark everything from `chron` (inclusive) to the latest article unread under
// the current selection, by lowering every filter member's frontier to
// chron−1 (members already below stay put — their older unread is untouched).
// −1 (chron 0) is stored, not deleted: a stored −1 reads exactly like
// never-seen everywhere, and keeping the key preserves the per-key timestamp
// that lets this rewind outrank older raises on other devices (persistSeen
// stamps it; profile.ts's per-key LWW propagates it). Peek modes are exempt,
// mirroring recordSeen. Returns whether anything changed.
export function markUnreadFrom(chron: number, scope: FrontierScope): boolean {
   if (chron < 0) return false
   const floor = chron - 1
   return moveFrontier((prev) => prev !== undefined && prev > floor, floor, false, scope)
}

export function pruneSeen() {
   let pruned = null as Record<string, number> | null
   try {
      const seen = readSeen()
      let changed = false
      for (const key of Object.keys(seen)) {
         // tag: entries are legacy — a tag's position now derives from its
         // member feeds, so any stored tag: key is dead weight. A feed: key
         // for a deleted feed goes too.
         const stale =
            key.startsWith("tag:") ||
            (key.startsWith(FEED_PREFIX) && !data.db.feeds[Number(key.slice(FEED_PREFIX.length))])
         if (stale) {
            delete seen[key]
            changed = true
         }
      }
      if (changed) {
         localStorage.setItem(seenK(), JSON.stringify(seen))
         pruned = seen
      }
      // The per-key ordering timestamps shadow the seen map — any st key whose
      // seen entry is gone (pruned above, or never existed) is dead weight too.
      const st = readNumMap(seenTsK())
      let stChanged = false
      for (const key of Object.keys(st))
         if (seen[key] === undefined) {
            delete st[key]
            stChanged = true
         }
      if (stChanged) localStorage.setItem(seenTsK(), JSON.stringify(st))
   } catch {}
   if (pruned) publishMap(pruned)
}
