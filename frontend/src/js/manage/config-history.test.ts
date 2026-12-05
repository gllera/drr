// manage/config-history.ts: the grouping rules of the configuration editor's undo history
// (D209).

import { describe, expect, it } from "vitest"
import { GROUP_MS, HISTORY_MAX, History, type Change, type Sel, type StepKind } from "./config-history"

const sel = (n: number): Sel => ({ start: n, end: n })
// ins builds the insertion of s at `at` and its inverse; del the deletion of [from, to) of the
// document text `was`, and its inverse.
const ins = (at: number, s: string): [Change, Change] => [
   { from: at, to: at, text: s },
   { from: at, to: at + s.length, text: "" },
]
const del = (from: number, to: number, was = "x".repeat(to - from)): [Change, Change] => [
   { from, to, text: "" },
   { from, to: from, text: was },
]

function type(h: History, at: number, s: string, now: number, kind: StepKind = "type"): void {
   const [c, i] = ins(at, s)
   h.push(c, i, kind, sel(at), sel(at + s.length), now)
}

function count(h: History): number {
   let n = 0
   while (h.undo() !== null) n++
   return n
}

describe("History", () => {
   it("typing in one place within GROUP_MS is one step", () => {
      const h = new History()
      type(h, 0, "a", 0)
      type(h, 1, "b", 100)
      type(h, 2, "c", 200)
      const s = h.undo()
      expect(s?.changes).toHaveLength(3)
      expect(s?.inverses).toHaveLength(3)
      expect(s?.before).toEqual(sel(0))
      expect(s?.after).toEqual(sel(3))
      expect(h.undo()).toBeNull()
   })

   it("a pause over GROUP_MS starts a new step, and GROUP_MS itself does not", () => {
      const a = new History()
      type(a, 0, "a", 0)
      type(a, 1, "b", 1500)
      expect(count(a)).toBe(2)
      const b = new History()
      type(b, 0, "a", 0)
      type(b, 1, "b", GROUP_MS)
      expect(count(b)).toBe(1)
   })

   it("a caret move elsewhere starts a new step", () => {
      const h = new History()
      type(h, 0, "a", 0)
      type(h, 7, "b", 10)
      expect(count(h)).toBe(2)
   })

   it("a newline starts a new step", () => {
      const h = new History()
      type(h, 0, "a", 0)
      type(h, 1, "\n", 10)
      type(h, 2, "b", 20)
      expect(count(h)).toBe(3)
   })

   it("a multi-character insertion without a newline merges", () => {
      const h = new History()
      type(h, 0, "ab", 0)
      type(h, 2, "cd", 10)
      expect(count(h)).toBe(1)
   })

   it("a replacement (from != to) never merges as typing", () => {
      const h = new History()
      type(h, 0, "a", 0)
      h.push({ from: 1, to: 2, text: "b" }, { from: 1, to: 2, text: "q" }, "type", sel(1), sel(2), 10)
      expect(count(h)).toBe(2)
   })

   it("Backspaces group, and so do Deletes", () => {
      const back = new History()
      for (const [i, to] of [5, 4, 3].entries()) {
         const [c, inv] = del(to - 1, to)
         back.push(c, inv, "delBack", sel(to), sel(to - 1), i * 10)
      }
      const s = back.undo()
      expect(s?.changes).toHaveLength(3)
      expect(back.undo()).toBeNull()

      const fwd = new History()
      for (let i = 0; i < 3; i++) {
         const [c, inv] = del(3, 4)
         fwd.push(c, inv, "delFwd", sel(3), sel(3), i * 10)
      }
      expect(count(fwd)).toBe(1)
   })

   it("a delBack after a delFwd is a new step", () => {
      const h = new History()
      const [c, inv] = del(3, 4)
      h.push(c, inv, "delFwd", sel(3), sel(3), 0)
      const [c2, inv2] = del(2, 3)
      h.push(c2, inv2, "delBack", sel(3), sel(2), 10)
      expect(count(h)).toBe(2)
   })

   it("a Backspace that is not at the previous caret starts a new step", () => {
      const h = new History()
      const [c, inv] = del(4, 5)
      h.push(c, inv, "delBack", sel(5), sel(4), 0)
      const [c2, inv2] = del(1, 2)
      h.push(c2, inv2, "delBack", sel(2), sel(1), 10)
      expect(count(h)).toBe(2)
   })

   it("other never merges", () => {
      const h = new History()
      type(h, 0, "a", 0, "other")
      type(h, 1, "b", 10, "other")
      expect(count(h)).toBe(2)
   })

   it("redo gives back the step undone; a push after undo drops redo and does not merge below", () => {
      const h = new History()
      type(h, 0, "a", 0)
      type(h, 1, "b", 10)
      const u = h.undo()
      expect(u?.changes).toHaveLength(2)
      expect(h.redo()).toBe(u)
      expect(h.undo()).toBe(u)
      type(h, 0, "x", 20)
      expect(h.redo()).toBeNull()
      const s = h.undo()
      expect(s?.changes).toEqual([{ from: 0, to: 0, text: "x" }])
      expect(h.undo()).toBeNull()
   })

   it("a push after redo starts a new step", () => {
      const h = new History()
      type(h, 0, "a", 0)
      h.undo()
      h.redo()
      type(h, 1, "b", 10)
      expect(count(h)).toBe(2)
   })

   it("undo and redo on an empty history are null", () => {
      const h = new History()
      expect(h.undo()).toBeNull()
      expect(h.redo()).toBeNull()
   })

   it("keeps at most HISTORY_MAX steps", () => {
      const h = new History()
      for (let i = 0; i < HISTORY_MAX + 5; i++) type(h, 0, "a", i * 10, "other")
      expect(count(h)).toBe(HISTORY_MAX)
   })

   it("clear empties both stacks", () => {
      const h = new History()
      type(h, 0, "a", 0, "other")
      type(h, 0, "b", 10, "other")
      h.undo()
      h.clear()
      expect(h.undo()).toBeNull()
      expect(h.redo()).toBeNull()
      type(h, 0, "c", 20)
      expect(count(h)).toBe(1)
   })
})
