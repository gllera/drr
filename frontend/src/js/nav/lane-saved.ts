// nav/lane-saved.ts — ★ Saved's one rule the window cannot hold: the
// unsave-of-current ghost (saved.ts). A just-unsaved article on screen is no
// longer a member, so the view answers it as any non-member (forward = the
// landing, back = the end); while saved.ts still holds the slot it sat in, the
// reader steps from there instead (step-5 design §6.6).
import { savedAhead, savedNeighbor } from "../saved"
import type { Dir, LaneView } from "./window"

// saved.ts answers −1 on both sides for an id that is neither a member nor the
// ghost. A ghost with no neighbour on either side was the only save when it was
// unsaved, so the view's own non-member answer is the same, and null (ask the
// view) covers it too.
function ghostSlot(v: LaneView, id: number): { older: number; newer: number } | null {
   if (v.spec.kind !== "saved" || v.isMember(id)) return null
   const slot = { older: savedNeighbor(id, "older"), newer: savedNeighbor(id, "newer") }
   return slot.older === -1 && slot.newer === -1 ? null : slot
}

// The ghost's save-order neighbour in reading order, else null (ask the view).
export function ghostNeighbour(v: LaneView, id: number, dir: Dir): number | null {
   const slot = ghostSlot(v, id)
   return slot === null ? null : dir === "back" ? slot.older : slot.newer
}

// The saves still ahead of the ghost, else null (ask the view).
export function ghostAhead(v: LaneView, id: number): number | null {
   return ghostSlot(v, id) === null ? null : savedAhead(id)
}
