// ★ Saved — the server's saved list with this device's queued saved ops
// replayed on top (spec §5.3; step-5 design §5.4), and the queue arithmetic
// over it. The list is state.db.saved, in save order (queue front → back); the
// pending ops are outbox.pendingSaved(); their replay is published as
// model.saved, the one value every reader of the set reads. nav owns the MODE
// (★ Saved is a lane); this module owns the SET, its order, the
// unsave-of-current ghost and every count derived from them. Nothing here reads
// nav state: the two facts it needs (is ★ Saved the active mode, which article
// is on screen) arrive as arguments, so the module graph stays acyclic.
import * as model from "./model"
import * as outbox from "./outbox"
import { SAVED_TOKEN } from "./route"
import { batch, onChange, untracked } from "./signals"
import * as state from "./state"

// The hash token of the ★ Saved lane (route.ts owns the grammar).
export { SAVED_TOKEN }

// The saved list after the queued ops (spec §5.3): saving an id the list lacks
// appends it, saving one already there keeps its place (spec §4.2), unsaving
// removes it. Pure.
export function replaySaved(base: readonly number[], ops: ReadonlyArray<readonly [number, boolean]>): number[] {
   const out = [...base]
   for (const [id, on] of ops) {
      const i = out.indexOf(id)
      if (on && i < 0) out.push(id)
      else if (!on && i >= 0) out.splice(i, 1)
   }
   return out
}

// Republish the set: on every adoption or count application (model.stateRev:
// a saved ack lands on state.db.saved there, §4.2), on an instance change, and
// on every outbox change (a toggle, an ack, a drop, another tab's write).
export function publishSaved(): void {
   model.saved.set(replaySaved(state.db.saved, outbox.pendingSaved()))
}

onChange(() => [model.stateRev(), model.instance()] as const, publishSaved)
outbox.onChange(publishSaved)

// Save order: the ★ Saved queue read front to back. Read untracked, as srr's
// storage read was: a caller inside an effect declares model.saved itself.
export function savedOrder(): readonly number[] {
   return untracked(() => model.saved())
}

// The membership set, untracked like savedOrder. isSaved runs per list row and
// the list takes it once per row pass, so it is rebuilt only when the published
// array changes; a set handed out is never mutated, so it stays the snapshot of
// its moment.
let setOf: readonly number[] | null = null
let set = new Set<number>()
export function savedNow(): ReadonlySet<number> {
   const order = savedOrder()
   if (order !== setOf) {
      set = new Set(order)
      setOf = order
   }
   return set
}

export function isSaved(id: number): boolean {
   return savedNow().has(id)
}

export function savedCount(): number {
   return savedOrder().length
}

// The slot a member holds in save order: its save-index neighbours ("older" =
// the earlier save, "newer" = the later one, −1 at the ends) and the saves
// still ahead of it. null when `id` is not in `order`; the ghost below is a
// frozen copy of one.
interface QueueSlot {
   older: number
   newer: number
   ahead: number
}
function queueSlot(order: readonly number[], id: number): QueueSlot | null {
   const i = order.indexOf(id)
   return i < 0 ? null : { older: order[i - 1] ?? -1, newer: order[i + 1] ?? -1, ahead: order.length - 1 - i }
}

// The unsave-of-current ghost. Unsaving the article on screen in ★ Saved drops
// it from the queue but leaves it in the reader (a state flip, not a
// navigation), so its save-index neighbours would vanish and ←/→ dead-end.
// Remember the slot it held until the reader lands elsewhere (nav calls
// clearSavedGhost on every landing). null = none.
let ghost: (QueueSlot & { id: number }) | null = null

// `id`'s slot in the live queue, else the ghost's copy when `id` is the
// article just unsaved on screen, else null.
function slotOf(id: number): QueueSlot | null {
   return queueSlot(savedOrder(), id) ?? (ghost?.id === id ? ghost : null)
}

export function clearSavedGhost(): void {
   ghost = null
}

// Save-order neighbour of member `id`: "older" = the earlier save, "newer" =
// the later one; −1 at the ends or when `id` is neither saved nor the ghost.
export function savedNeighbor(id: number, dir: "older" | "newer"): number {
   return slotOf(id)?.[dir] ?? -1
}

// The saves still AHEAD of `id` — a front-to-back countdown by save index. An
// `id` that just left the set answers from the ghost's captured count.
export function savedAhead(id: number): number {
   return slotOf(id)?.ahead ?? 0
}

// Toggle one article's saved state; returns the new state. The op goes to the
// outbox (applied locally at once, sent with the next flush), and the set is
// republished beside model.savedToggle in one flush: pin-ui answers a toggle,
// never a wholesale republish.
export function toggleSaved(id: number, ctx: { savedMode: boolean; pos: number }): boolean {
   const order = savedOrder()
   const nowSaved = !order.includes(id)
   if (!nowSaved && ctx.savedMode && id === ctx.pos) ghost = { id, ...queueSlot(order, id)! }
   else if (ghost?.id === id) ghost = null
   batch(() => {
      outbox.recordSaved(id, nowSaved)
      publishSaved()
      model.savedToggle.set({ chron: id, on: nowSaved })
   })
   return nowSaved
}
