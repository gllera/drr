// manage/config-history.ts: the undo and redo history of the configuration editor (D209).
//
// The editor keeps its own history of document changes, each step with the selection before and
// after, because the browser's is wiped every time the box's text is replaced. A step holds the
// changes in the order they were applied and their inverses in the same order (an undo applies the
// inverses in reverse). Offsets are document offsets.
//
// A step may carry its owner's record (meta: the editor's fold record of a write), given to push and
// read back from the step undo or redo returns; the owner may replace it there.
//
// Grouping, as a browser's does it. A push merges into the top step only when all of these hold:
//   - the top step was pushed, never undone or redone (a push after undo() or redo() starts a new
//     step);
//   - its kind equals the push's, and the kind is not "other" (a paste, a cut, a drop, a Backspace
//     that crossed a selection and an IME commit are "other": a step each);
//   - neither the top step nor the push carries a record (meta);
//   - at most GROUP_MS passed since the top's last push;
//   - the change continues the top step: "type" is a pure insertion at the step's caret holding no
//     newline (a step that holds a newline takes nothing more); "delBack" a deletion ending at the
//     step's selection start; "delFwd" a deletion starting there.
// A push clears the redo stack, and the history keeps at most HISTORY_MAX steps.
//
// Folding and unfolding are a view, never a step: this module knows nothing of them.

export interface Change {
   from: number
   to: number
   text: string
} // document offsets: [from, to) becomes text
export interface Sel {
   start: number
   end: number
} // document offsets, start <= end
export type StepKind = "type" | "delBack" | "delFwd" | "other"
export interface Step<M = undefined> {
   changes: Change[]
   inverses: Change[]
   before: Sel
   after: Sel
   meta?: M
}

export const GROUP_MS = 1000
export const HISTORY_MAX = 1000

export class History<M = undefined> {
   private undos: Step<M>[] = []
   private redos: Step<M>[] = []
   // Whether the top of undos was made by push and not moved through undo or redo since, its kind
   // and the time of its last push.
   private fresh = false
   private kind: StepKind = "other"
   private last = 0

   push(change: Change, inverse: Change, kind: StepKind, before: Sel, after: Sel, now: number, meta?: M): void {
      this.redos = []
      const top = this.undos[this.undos.length - 1]
      if (
         top !== undefined &&
         meta === undefined &&
         top.meta === undefined &&
         this.fresh &&
         kind !== "other" &&
         kind === this.kind &&
         now - this.last <= GROUP_MS &&
         continues(top, change, kind)
      ) {
         top.changes.push(change)
         top.inverses.push(inverse)
         top.after = after
         this.last = now
         return
      }
      this.undos.push({ changes: [change], inverses: [inverse], before, after, meta })
      if (this.undos.length > HISTORY_MAX) this.undos.shift()
      // A newline closes its step: what is typed after it is a step of its own.
      this.fresh = !change.text.includes("\n")
      this.kind = kind
      this.last = now
   }

   // undo returns the step to revert (apply its inverses in reverse order, then select `before`).
   undo(): Step<M> | null {
      const s = this.undos.pop()
      if (s === undefined) return null
      this.redos.push(s)
      this.fresh = false
      return s
   }

   // redo returns the step to redo (apply its changes in order, then select `after`).
   redo(): Step<M> | null {
      const s = this.redos.pop()
      if (s === undefined) return null
      this.undos.push(s)
      this.fresh = false
      return s
   }

   clear(): void {
      this.undos = []
      this.redos = []
      this.fresh = false
   }
}

function continues<M>(top: Step<M>, c: Change, kind: StepKind): boolean {
   switch (kind) {
      case "type":
         return c.from === c.to && c.from === top.after.end && !c.text.includes("\n")
      case "delBack":
         return c.text === "" && c.to === top.after.start
      case "delFwd":
         return c.text === "" && c.from === top.after.start
      default:
         return false
   }
}
