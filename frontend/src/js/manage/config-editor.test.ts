// manage/config-editor.test.ts — the folding configuration editor's view (D209): the
// margin's numbers and arrows, the hints, the keys, copy and cut, Backspace and Delete beside a
// fold (cancelled and not), undo and redo across folds, IME input, the error anchor, read-only and
// load. After every action the box shows the projection of the document by the folds (inv).
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest"
import { entryName } from "./config-doors"
import { foldEditor, type FoldEditor } from "./config-editor"
import { scan, type Syntax } from "./config-syntax"
import { DOC, ENTRY_FOLDS, ENTRY_ROWS, bigDoc, naiveProjection } from "../testkit/config-doc"
import { SCHEMA } from "../testkit/config-schema"
import { backspace, clip, compose, del, input, key, paste, selectAll, typeText } from "../testkit/textarea"

let clock = 0
let ed: FoldEditor
// A folded entry's name, as config.ts names it: by the schema's label, on a scan of the text now.
let syn: Syntax | null = null
const names = (l: number): string => {
   const t = ed.text()
   if (syn?.text !== t) syn = scan(t, SCHEMA)
   return entryName(syn, SCHEMA, l, ed.regionEnd(l))
}

beforeEach(() => {
   clock = 0
   ed = foldEditor({ now: () => clock, entryName: names })
   ed.load(DOC)
   document.body.append(ed.el)
})
afterEach(() => {
   ed.dispose()
   ed.el.remove()
})

const inv = (): void =>
   expect(ed.box.value).toBe(
      naiveProjection(
         ed.text(),
         ed.folded().map((l) => l - 1),
      ),
   )
const nums = (): string[] => [...ed.el.querySelectorAll(".srr-config-row .srr-config-num")].map((e) => e.textContent!)
const arrow = (line: number) => ed.el.querySelector<HTMLElement>(`.srr-config-arrow[data-line="${line}"]`)!
const hint = (line: number) => ed.el.querySelector<HTMLElement>(`.srr-config-fold-hint[data-line="${line}"]`)
// The drawn ⋯ hint a mark on a line (0-based) puts on, null for none; the mark taken off again.
const markedHint = (line: number): HTMLElement | null => {
   ed.setMarks(new Map([[line, ["m"]]]))
   const hs = [...ed.overlay.querySelectorAll<HTMLElement>(".srr-config-fold-hint.srr-config-marked")]
   ed.setMarks(new Map())
   expect(hs.length).toBeLessThanOrEqual(1)
   return hs[0] ?? null
}
const lines = DOC.split("\n")
// The document offset where 0-based line l starts, in text t.
const lineStart = (l: number, t = DOC): number => t.split("\n").slice(0, l).join("\n").length + (l > 0 ? 1 : 0)
// Box offsets of row r's start and of the end of its text.
const rowStart = (r: number): number => {
   let off = 0
   for (let i = 0; i < r; i++) off = ed.box.value.indexOf("\n", off) + 1
   return off
}
const rowEnd = (r: number): number => {
   const e = ed.box.value.indexOf("\n", rowStart(r))
   return e < 0 ? ed.box.value.length : e
}
const caret = (p: number): void => ed.box.setSelectionRange(p, p)
const selected = (): string => ed.box.value.slice(ed.box.selectionStart, ed.box.selectionEnd)
// The document offset of box offset p, read through the margin: the row's data-line and the column.
const toDoc = (p: number): number => {
   const v = ed.box.value
   const row = v.slice(0, p).split("\n").length - 1
   const col = p - (v.lastIndexOf("\n", p - 1) + 1)
   const el = ed.el.querySelector(`.srr-config-row[data-row="${row}"]`)!
   return lineStart(Number(el.getAttribute("data-line")) - 1, ed.text()) + col
}
const ctrl = (k: string, more: KeyboardEventInit = {}) =>
   key(ed.box, { key: k, code: "Key" + k.toUpperCase(), ctrlKey: true, ...more })
const fold = (more: KeyboardEventInit = { ctrlKey: true, shiftKey: true }) =>
   key(ed.box, { key: "[", code: "BracketLeft", ...more })
const unfold = (more: KeyboardEventInit = { ctrlKey: true, shiftKey: true }) =>
   key(ed.box, { key: "]", code: "BracketRight", ...more })
const mousedown = (el: HTMLElement): boolean =>
   el.dispatchEvent(new MouseEvent("mousedown", { bubbles: true, cancelable: true }))
// The five lines of the feed with id 0 (0-based 30–34), each with its "\n".
const FEED0 = lines.slice(30, 35).join("\n") + "\n"

describe("the view", () => {
   it("builds the box, the margin and the overlay", () => {
      expect(ed.el.matches("div.srr-config-editor")).toBe(true)
      expect(ed.box.matches("div.srr-config-main > textarea.srr-config-text")).toBe(true)
      expect(ed.box.getAttribute("wrap")).toBe("off")
      expect(ed.box.getAttribute("aria-label")).toBe("Configuration document (YAML)")
      expect(ed.box.getAttribute("spellcheck")).toBe("false")
      expect(ed.box.getAttribute("autocapitalize")).toBe("off")
      expect(ed.box.getAttribute("autocomplete")).toBe("off")
      const margin = ed.el.querySelector(".srr-config-margin")!
      expect(margin.getAttribute("aria-hidden")).toBe("true")
      expect(margin.querySelector(".srr-config-rows")).not.toBeNull()
      const overlay = ed.el.querySelector(".srr-config-main > .srr-config-overlay")!
      expect(overlay.getAttribute("aria-hidden")).toBe("true")
      expect(overlay.querySelector(".srr-config-hints")).not.toBeNull()
   })

   it("opens with every entry folded", () => {
      expect(ed.folded()).toEqual(ENTRY_FOLDS.map((l) => l + 1))
      expect(nums()).toEqual(ENTRY_ROWS.map((l) => String(l + 1)))
      const rows = [...ed.el.querySelectorAll<HTMLElement>(".srr-config-row")]
      expect(rows.map((r) => r.dataset.row)).toEqual(ENTRY_ROWS.map((_, i) => String(i)))
      expect(arrow(31).textContent).toBe("▸")
      expect(arrow(30).textContent).toBe("▾")
      expect(arrow(4).textContent).toBe("")
      inv()
   })

   it("a folded entry shows ⋯ and its title; a folded section its entry count", () => {
      expect(hint(31)!.textContent).toBe("⋯ Alpha")
      expect(hint(31)!.querySelector(".srr-config-fold-name")!.textContent).toBe("Alpha")
      expect(hint(31)!.dataset.row).toBe("16")
      expect(hint(37)!.textContent).toBe('⋯ Beta "B"')
      expect(hint(40)!.textContent).toBe("⋯")
      expect(hint(40)!.querySelector(".srr-config-fold-name")).toBeNull()
      // Only folded rows carry a hint.
      expect(hint(30)).toBeNull()
      expect(ed.el.querySelectorAll(".srr-config-fold-hint").length).toBe(ENTRY_FOLDS.length)
      ed.collapseAll()
      expect(hint(30)!.textContent).toBe("⋯ (3)")
      inv()
   })

   it("cuts a long name", () => {
      ed.load(`feeds:\n  - id: 1\n    title: ${"x".repeat(100)}\n`)
      expect(hint(2)!.querySelector(".srr-config-fold-name")!.textContent).toBe("x".repeat(79) + "…")
   })

   // Final review I3 (D209): the margin and the overlay are aria-hidden, so a screen
   // reader learns that lines are hidden, and the keys, from the box's description.
   it("the box is described by a visually hidden note on the folding and its keys, one id per editor", () => {
      const id = ed.box.getAttribute("aria-describedby")!
      expect(id).toMatch(/^srr-config-desc-\d+$/)
      const desc = document.getElementById(id)!
      expect(ed.el.contains(desc)).toBe(true)
      expect(desc.closest("[aria-hidden]")).toBeNull()
      expect(desc.classList.contains("srr-config-desc")).toBe(true)
      expect(desc.textContent).toBe(
         "List entries are folded. Expand all shows every line. Ctrl+Shift+] unfolds the block at the cursor, Ctrl+Shift+[ folds it.",
      )
      const other = foldEditor()
      expect(other.box.getAttribute("aria-describedby")).not.toBe(id)
      expect(other.el.querySelector(".srr-config-desc")!.id).toBe(other.box.getAttribute("aria-describedby"))
      other.dispose()
   })

   // D214: the assists' keys are their owner's to name, after the folding's.
   it("describe(extra) adds its owner's sentence after the folding's, in place of the one before", () => {
      const desc = ed.el.querySelector(".srr-config-desc")!
      const folding = desc.textContent
      ed.describe("F2 edits the value at the cursor in a box.")
      expect(desc.textContent).toBe(`${folding} F2 edits the value at the cursor in a box.`)
      ed.describe("Another.")
      expect(desc.textContent).toBe(`${folding} Another.`)
      ed.describe("")
      expect(desc.textContent).toBe(folding)
   })

   it("the end row has no number, no arrow and no hint", () => {
      ed.load("a:\n  b")
      ed.collapseAll()
      expect(ed.box.value).toBe("a:\n")
      expect(nums()).toEqual(["1"])
      expect(ed.el.querySelectorAll(".srr-config-arrow").length).toBe(1)
      expect(ed.el.querySelectorAll(".srr-config-fold-hint").length).toBe(1)
      inv()
   })
})

describe("folding", () => {
   it("an arrow click unfolds and folds back, keeping the caret's place in the document", () => {
      caret(rowStart(19))
      const at = toDoc(ed.box.selectionStart)
      expect(at).toBe(lineStart(39))
      expect(mousedown(arrow(31))).toBe(false)
      arrow(31).click()
      expect(ed.box.value).toContain("    title: Alpha\n")
      expect(arrow(31).textContent).toBe("▾")
      expect(ed.box.selectionEnd).toBe(ed.box.selectionStart)
      expect(toDoc(ed.box.selectionStart)).toBe(at)
      inv()
      arrow(31).click()
      expect(arrow(31).textContent).toBe("▸")
      expect(toDoc(ed.box.selectionStart)).toBe(at)
      expect(ed.text()).toBe(DOC)
      inv()
   })

   it("an arrow click keeps the scroll position", () => {
      ed.box.scrollTop = 40
      ed.box.scrollLeft = 7
      arrow(31).click()
      expect(ed.box.scrollTop).toBe(40)
      expect(ed.box.scrollLeft).toBe(7)
   })

   it("a hint click unfolds", () => {
      expect(mousedown(hint(37)!)).toBe(false)
      hint(37)!.click()
      expect(ed.folded()).not.toContain(37)
      expect(ed.folded()).toContain(40)
      inv()
   })

   // A mouse press and release, as a browser sends them: the release acts, and the click after it
   // (detail 1, a mouse's) does not act again.
   const press = (el: Element, type: "mousedown" | "mouseup" | "click"): boolean =>
      el.dispatchEvent(new MouseEvent(type, { bubbles: true, cancelable: true, button: 0, detail: 1 }))
   const mouseClick = (el: Element): void => {
      press(el, "mousedown")
      press(el, "mouseup")
      press(el, "click")
   }

   it("a mouse click on an arrow or a hint acts once, on the release", () => {
      expect(press(arrow(31), "mousedown")).toBe(false)
      expect(ed.folded()).toContain(31)
      press(arrow(31), "mouseup")
      expect(ed.folded()).not.toContain(31)
      press(arrow(31), "click")
      expect(ed.folded()).not.toContain(31)
      mouseClick(arrow(31))
      expect(ed.folded()).toContain(31)
      mouseClick(hint(37)!)
      expect(ed.folded()).not.toContain(37)
      inv()
   })

   // Parked follow-up of D209: draw() replaces every arrow and hint, and a browser fires no click
   // when the element pressed is gone by the release. The release over the same line's new arrow acts.
   it("an arrow or a hint pressed before a redraw acts on its release over the new one", () => {
      const old = arrow(31)
      expect(press(old, "mousedown")).toBe(false)
      // A redraw lands mid-click (here an edit's, on another line): every arrow is a new element.
      caret(rowEnd(3))
      typeText(ed.box, "x")
      expect(arrow(31)).not.toBe(old)
      expect(old.isConnected).toBe(false)
      press(arrow(31), "mouseup")
      expect(ed.folded()).not.toContain(31)
      // No click follows (the press target is gone); one on an ancestor would not act either.
      press(ed.el.querySelector(".srr-config-rows")!, "click")
      expect(ed.folded()).not.toContain(31)
      inv()
      // The same for a hint.
      const h37 = hint(37)!
      expect(press(h37, "mousedown")).toBe(false)
      typeText(ed.box, "y")
      expect(hint(37)).not.toBe(h37)
      press(hint(37)!, "mouseup")
      expect(ed.folded()).not.toContain(37)
      expect(ed.text()).toBe(DOC.replace("version: 1", "version: 1xy"))
      inv()
   })

   it("a release over another line's arrow, or after the press left the margin, does nothing", () => {
      press(arrow(31), "mousedown")
      press(arrow(37), "mouseup")
      expect(ed.folded()).toContain(31)
      expect(ed.folded()).toContain(37)
      const margin = ed.el.querySelector(".srr-config-margin")!
      press(arrow(31), "mousedown")
      margin.dispatchEvent(new MouseEvent("mouseleave"))
      press(arrow(31), "mouseup")
      expect(ed.folded()).toContain(31)
      // Another button's press does nothing, and still leaves the focus in the box.
      expect(arrow(31).dispatchEvent(new MouseEvent("mousedown", { bubbles: true, cancelable: true, button: 2 }))).toBe(
         false,
      )
      arrow(31).dispatchEvent(new MouseEvent("mouseup", { bubbles: true, button: 2 }))
      expect(ed.folded()).toContain(31)
      inv()
   })

   it("folding a region holding the selection moves the caret to the end of its first line", () => {
      arrow(31).click()
      const t = ed.box.value.indexOf("title: Alpha")
      ed.box.setSelectionRange(rowStart(3), t)
      arrow(31).click()
      const end = ed.box.value.indexOf("  - id: 0") + "  - id: 0".length
      expect([ed.box.selectionStart, ed.box.selectionEnd]).toEqual([end, end])
      inv()
   })

   it("Ctrl+Shift+[ folds the innermost open region at the caret and Ctrl+Shift+] unfolds the caret's line; Cmd+Alt too", () => {
      arrow(31).click()
      caret(ed.box.value.indexOf("    title: Alpha") + 6)
      expect(fold()).toBe(false)
      expect(ed.folded()).toContain(31)
      const end = ed.box.value.indexOf("  - id: 0") + "  - id: 0".length
      expect([ed.box.selectionStart, ed.box.selectionEnd]).toEqual([end, end])
      inv()
      expect(unfold({ metaKey: true, altKey: true })).toBe(false)
      expect(ed.folded()).not.toContain(31)
      inv()
      expect(fold({ metaKey: true, altKey: true })).toBe(false)
      expect(ed.folded()).toContain(31)
      expect(unfold()).toBe(false)
      expect(ed.folded()).not.toContain(31)
      // A plain bracket is typing, not a key of the editor's.
      expect(key(ed.box, { key: "[", code: "BracketLeft" })).toBe(true)
      expect(ed.text()).toBe(DOC)
      inv()
   })

   it("Expand all and Collapse all, and the conflict notes", () => {
      ed.expandAll()
      expect(ed.folded()).toEqual([])
      expect(ed.box.value).toBe(DOC)
      expect(nums().length).toBe(lines.length)
      ed.collapseAll()
      expect(ed.folded()).toEqual([5, 6, 8, 10, 11, 12, 17, 20, 21, 23, 25, 26, 28, 30, 31, 37, 40])
      inv()
      ed.load(DOC)
      ed.openNotes((l) => l.trim().startsWith("# conflict:"))
      expect(ed.folded()).not.toContain(37)
      expect(ed.folded()).toContain(31)
      inv()
      expect(ed.text()).toBe(DOC)
   })
})

describe("editing through folds", () => {
   it("Backspace at the start of the line after a fold opens it and deletes nothing; Delete at the end of a folded line too", () => {
      caret(rowStart(17))
      expect(backspace(ed.box)).toBe(false)
      expect(ed.text()).toBe(DOC)
      expect(ed.folded()).not.toContain(31)
      expect(toDoc(ed.box.selectionStart)).toBe(lineStart(35))
      inv()
      ed.load(DOC)
      caret(rowEnd(16))
      expect(del(ed.box)).toBe(false)
      expect(ed.text()).toBe(DOC)
      expect(ed.folded()).not.toContain(31)
      inv()
   })

   it("a Backspace that cannot be cancelled deletes only the line break, and the fold opens", () => {
      const joined = DOC.slice(0, lineStart(31) - 1) + DOC.slice(lineStart(31))
      caret(rowStart(17))
      expect(backspace(ed.box, { cancelable: false })).toBe(true)
      expect(ed.text()).toBe(joined)
      expect(ed.folded()).not.toContain(31)
      inv()
      // A Delete that cannot be cancelled, at the folded line's end, the same.
      ed.load(DOC)
      caret(rowEnd(16))
      expect(del(ed.box, { cancelable: false })).toBe(true)
      expect(ed.text()).toBe(joined)
      inv()
      // An input with no beforeinput before it, removing the line break after a folded line.
      ed.load(DOC)
      const p = rowEnd(16)
      ed.box.setRangeText("", p, p + 1, "end")
      ed.box.dispatchEvent(new InputEvent("input", { inputType: "deleteContentForward", bubbles: true }))
      expect(ed.text()).toBe(joined)
      inv()
   })

   // The controller's rule (D209, extending spec §4): a word or line deletion from a
   // collapsed caret never crosses a fold. The browser's range is unknown at beforeinput (a
   // textarea's getTargetRanges() is empty), so the input is undone from the model instead.
   for (const cancelable of [true, false]) {
      it(`a word deletion from a collapsed caret never crosses a fold (cancelable ${cancelable})`, () => {
         // Backward, from inside the indentation of the line after feed 0's fold ("  |# conflict"):
         // the browser takes the folded line's "0", its line break and the indentation.
         const from = rowEnd(16) - 1
         const back = rowStart(17) + 2
         caret(back)
         expect(input(ed.box, from, back, "", "deleteWordBackward", { cancelable })).toBe(true)
         expect(ed.text()).toBe(DOC)
         expect(ed.folded()).not.toContain(31)
         expect(ed.box.selectionStart).toBe(ed.box.selectionEnd)
         expect(toDoc(ed.box.selectionStart)).toBe(lineStart(35) + 2)
         inv()
         expect(ctrl("z")).toBe(false)
         expect(ed.text()).toBe(DOC)
         inv()
         // Forward, from inside the folded line's text ("  - id: |0"): the "0", the line break
         // and the next line's indentation.
         ed.load(DOC)
         caret(from)
         expect(input(ed.box, from, back, "", "deleteWordForward", { cancelable })).toBe(true)
         expect(ed.text()).toBe(DOC)
         expect(ed.folded()).not.toContain(31)
         expect(toDoc(ed.box.selectionStart)).toBe(lineStart(30) + "  - id: ".length)
         inv()
         expect(ctrl("z")).toBe(false)
         expect(ed.text()).toBe(DOC)
         // A word deletion that stays on one side of the fold is an ordinary edit.
         ed.load(DOC)
         caret(rowStart(17) + 4)
         expect(input(ed.box, rowStart(17) + 2, rowStart(17) + 4, "", "deleteWordBackward", { cancelable })).toBe(true)
         expect(ed.text()).toBe(DOC.replace("  # conflict", "  conflict"))
         expect(ed.folded()).toContain(31)
         inv()
      })
   }

   // Final review I1 (D209): an input from a collapsed caret never removes a hidden run,
   // whatever its inputType. Nothing is applied or recorded: the box is rendered back from the model,
   // the caret stays, and the crossed fold opens. typedBefore leaves one step in the history, so a
   // single undo after the refused input proves it recorded nothing.
   const typedBefore = (): string => {
      caret(rowEnd(3))
      typeText(ed.box, "x")
      clock += 5000
      return ed.text()
   }
   for (const cancelable of [true, false]) {
      it(`a transpose beside a fold never takes its folded lines (cancelable ${cancelable})`, () => {
         // At the start of the line after feed 0's fold: macOS's Ctrl+T swaps the folded line's line
         // break with the next character.
         const x = typedBefore()
         const c = rowStart(17)
         caret(c)
         expect(input(ed.box, c - 1, c + 1, " \n", "insertTranspose", { cancelable })).toBe(true)
         expect(ed.text()).toBe(x)
         expect(ed.folded()).not.toContain(31)
         expect(ed.box.selectionStart).toBe(ed.box.selectionEnd)
         expect(toDoc(ed.box.selectionStart)).toBe(lineStart(35, x))
         inv()
         expect(ctrl("z")).toBe(false)
         expect(ed.text()).toBe(DOC)
         inv()
         // At the end of the folded line: its last character and its line break, whose box range ends
         // at the run position.
         ed.load(DOC)
         const e = rowEnd(16)
         caret(e)
         expect(input(ed.box, e - 1, e + 1, "\n0", "insertTranspose", { cancelable })).toBe(true)
         expect(ed.text()).toBe(DOC)
         expect(ed.folded()).not.toContain(31)
         expect(toDoc(ed.box.selectionStart)).toBe(lineStart(31) - 1)
         inv()
         expect(ctrl("z")).toBe(false)
         expect(ed.text()).toBe(DOC)
      })
   }

   it("a replacement from a collapsed caret never takes folded lines; one on a line is an edit", () => {
      // A correction whose range runs from feed 0's folded line over its line break into the next
      // line, while the caret stayed collapsed inside the line's "0".
      const x = typedBefore()
      const c = rowEnd(16) - 1
      caret(c)
      expect(input(ed.box, c, rowStart(17) + 2, "1", "insertReplacementText")).toBe(true)
      expect(ed.text()).toBe(x)
      expect(ed.folded()).not.toContain(31)
      expect(toDoc(ed.box.selectionStart)).toBe(lineStart(30, x) + "  - id: ".length)
      inv()
      expect(ctrl("z")).toBe(false)
      expect(ed.text()).toBe(DOC)
      inv()
      // The same correction inside one line is applied.
      ed.load(DOC)
      const t = rowStart(17) + 4
      caret(t)
      expect(input(ed.box, t, t + "conflict".length, "Conflict", "insertReplacementText")).toBe(true)
      expect(ed.text()).toBe(DOC.replace("# conflict", "# Conflict"))
      expect(ed.folded()).toContain(31)
      inv()
   })

   // An IME composition from a collapsed caret whose text replaces box [from, to): an IME's own
   // Backspace can take the line break before the caret.
   function composeOver(from: number, to: number, s: string): void {
      const init = { inputType: "insertCompositionText", data: s, bubbles: true }
      ed.box.dispatchEvent(new CompositionEvent("compositionstart", { bubbles: true, data: "" }))
      ed.box.dispatchEvent(new InputEvent("beforeinput", { ...init, cancelable: false }))
      ed.box.setRangeText(s, from, to, "end")
      ed.box.dispatchEvent(new InputEvent("input", { ...init, isComposing: true }))
      ed.box.dispatchEvent(new CompositionEvent("compositionend", { bubbles: true, data: s }))
   }

   it("a composition that takes the line break at a run position keeps the folded lines", () => {
      const x = typedBefore()
      const c = rowStart(17)
      caret(c)
      composeOver(c - 1, c, "한")
      // Only the folded line's line break went, as an uncancellable Backspace takes it; the composed
      // text survives in its place and the fold opens.
      const nl = lineStart(31, x) - 1
      expect(ed.text()).toBe(x.slice(0, nl) + "한" + x.slice(nl + 1))
      expect(ed.text()).toContain("    title: Alpha\n")
      expect(ed.folded()).not.toContain(31)
      inv()
      expect(ctrl("z")).toBe(false)
      expect(ed.text()).toBe(x)
      inv()
      expect(ctrl("z")).toBe(false)
      expect(ed.text()).toBe(DOC)
   })

   it("a composition across a run is not applied, and the fold opens", () => {
      const x = typedBefore()
      const c = rowStart(17) + 2
      caret(c)
      composeOver(rowEnd(16) - 1, c, "한")
      expect(ed.text()).toBe(x)
      expect(ed.folded()).not.toContain(31)
      expect(ed.box.selectionStart).toBe(ed.box.selectionEnd)
      expect(toDoc(ed.box.selectionStart)).toBe(lineStart(35, x) + 2)
      inv()
      expect(ctrl("z")).toBe(false)
      expect(ed.text()).toBe(DOC)
      inv()
   })

   it("typing over a selection that holds a folded entry replaces the block", () => {
      ed.box.setSelectionRange(rowStart(16), rowStart(17))
      expect(typeText(ed.box, "x")).toBe(true)
      expect(ed.text()).not.toContain("title: Alpha")
      expect(ed.text()).toContain("x  # conflict")
      inv()
   })

   it("text typed or pasted at the start of the line after a fold goes after the folded lines", () => {
      caret(rowStart(17))
      expect(typeText(ed.box, "y")).toBe(true)
      expect(ed.text()).toBe(DOC.replace("  # conflict", "y  # conflict"))
      expect(ed.folded()).toContain(31)
      inv()
      expect(paste(ed.box, "  - id: 99\n    title: New\n")).toBe(true)
      expect(ed.text()).toContain("    - '#strip'\ny  - id: 99\n    title: New\n  # conflict")
      expect(ed.folded()).toContain(31)
      inv()
   })

   it("Enter at the end of a folded line opens its fold", () => {
      caret(rowEnd(16))
      expect(typeText(ed.box, "\n")).toBe(true)
      expect(ed.text()).toBe(DOC.slice(0, lineStart(31) - 1) + "\n" + DOC.slice(lineStart(31) - 1))
      expect(ed.folded()).not.toContain(31)
      expect(toDoc(ed.box.selectionStart)).toBe(lineStart(31))
      inv()
   })

   it("copy carries the folded lines; cut removes them as one undo step", () => {
      ed.box.setSelectionRange(rowStart(16), rowStart(17))
      expect(clip(ed.box, "copy")).toBe(FEED0)
      expect(ed.text()).toBe(DOC)
      expect(clip(ed.box, "cut")).toBe(FEED0)
      expect(ed.text()).toBe(DOC.replace(FEED0, ""))
      inv()
      expect(ctrl("z")).toBe(false)
      expect(ed.text()).toBe(DOC)
      inv()
      // An empty selection is left to the browser.
      caret(0)
      expect(clip(ed.box, "copy")).toBeNull()
   })

   it("select all carries the whole document; typing over it replaces it", () => {
      selectAll(ed.box)
      expect(clip(ed.box, "copy")).toBe(DOC)
      expect(typeText(ed.box, "x")).toBe(true)
      expect(ed.text()).toBe("x")
      expect(ed.folded()).toEqual([])
      inv()
   })

   // Fix round 1 (D209): a forward deletion whose removal ends exactly at a run position
   // (the next visible line starts at column 0) crosses the fold too.
   for (const cancelable of [true, false]) {
      it(`a forward word deletion ending at a run position never crosses the fold (cancelable ${cancelable})`, () => {
         // Row 11 "  - path: Science" is folded, row 12 "category_sources:" starts at column 0.
         const c = rowStart(11) + "  - path: ".length
         caret(c)
         expect(input(ed.box, c, rowStart(12), "", "deleteWordForward", { cancelable })).toBe(true)
         expect(ed.text()).toBe(DOC)
         expect(ed.folded()).not.toContain(23)
         expect(ed.box.selectionStart).toBe(ed.box.selectionEnd)
         expect(toDoc(ed.box.selectionStart)).toBe(lineStart(22) + "  - path: ".length)
         inv()
         expect(ctrl("z")).toBe(false)
         expect(ed.text()).toBe(DOC)
         inv()
      })
   }

   it("an undo or redo the browser runs anyway is diffed without the selection: nothing folded is lost", () => {
      // "x" typed at the end of row 3 needs no render, so it stays on the browser's own stack.
      caret(rowEnd(3))
      typeText(ed.box, "x")
      const q = rowEnd(3) - 1
      // The caret moves away, then an undo that cannot be cancelled removes the "x" where it was.
      caret(rowStart(17))
      expect(input(ed.box, q, q + 1, "", "historyUndo", { cancelable: false })).toBe(true)
      expect(ed.text()).toBe(DOC)
      expect(ed.folded()).toEqual(ENTRY_FOLDS.map((l) => l + 1))
      inv()
      caret(rowStart(17))
      expect(input(ed.box, q, q, "x", "historyRedo", { cancelable: false })).toBe(true)
      expect(ed.text()).toBe(DOC.replace("version: 1", "version: 1x"))
      expect(ed.folded()).toEqual(ENTRY_FOLDS.map((l) => l + 1))
      inv()
      // Each was recorded as an ordinary edit of the editor's: its undo takes the last one back.
      expect(ctrl("z")).toBe(false)
      expect(ed.text()).toBe(DOC)
      inv()
   })

   it("a drop is diffed without the selection: a stale one cannot stretch the change over a fold", () => {
      // The selection the drop's beforeinput sees is the old caret, at 0; the text lands in row 17.
      caret(0)
      const at = rowStart(17) + 2
      expect(input(ed.box, at, at, "x", "insertFromDrop")).toBe(true)
      expect(ed.text()).toBe(DOC.replace("  # conflict", "  x# conflict"))
      expect(ed.folded()).toContain(31)
      inv()
   })

   it("a drag of a selection holding folded lines is refused, one without is not", () => {
      const drag = (): boolean => ed.box.dispatchEvent(new Event("dragstart", { bubbles: true, cancelable: true }))
      ed.box.setSelectionRange(rowStart(16), rowStart(17))
      expect(drag()).toBe(false)
      ed.box.setSelectionRange(rowStart(17), rowEnd(17))
      expect(drag()).toBe(true)
   })

   it("a composition is applied once, at its end, as one step", () => {
      caret(rowStart(17))
      expect(compose(ed.box, "漢字")).toBe(true)
      expect(ed.text()).toContain("    - '#strip'\n漢字  # conflict")
      expect(ed.folded()).toContain(31)
      inv()
      expect(ctrl("z")).toBe(false)
      expect(ed.text()).toBe(DOC)
      inv()
   })

   it("no input, fold or render touches the box during a composition", () => {
      caret(rowEnd(3))
      ed.box.dispatchEvent(new CompositionEvent("compositionstart", { bubbles: true }))
      ed.box.setRangeText("k", rowEnd(3), rowEnd(3), "end")
      ed.box.dispatchEvent(
         new InputEvent("input", { inputType: "insertCompositionText", isComposing: true, bubbles: true }),
      )
      const during = ed.box.value
      expect(ed.text()).toBe(DOC)
      arrow(31).click()
      expect(fold()).toBe(true)
      expect(ed.box.value).toBe(during)
      expect(ed.folded()).toContain(31)
      ed.box.dispatchEvent(new CompositionEvent("compositionend", { bubbles: true, data: "k" }))
      expect(ed.text()).toBe(DOC.replace("version: 1", "version: 1k"))
      inv()
   })
})

describe("undo and redo", () => {
   it("are the editor's, grouped by a second", () => {
      caret(rowEnd(3))
      typeText(ed.box, "a")
      clock = 100
      typeText(ed.box, "b")
      clock = 200
      typeText(ed.box, "c")
      const abc = DOC.replace("version: 1", "version: 1abc")
      expect(ed.text()).toBe(abc)
      clock = 2000
      typeText(ed.box, "d")
      expect(ctrl("z")).toBe(false)
      expect(ed.text()).toBe(abc)
      inv()
      expect(ctrl("z")).toBe(false)
      expect(ed.text()).toBe(DOC)
      expect(ed.box.selectionStart).toBe(rowEnd(3))
      inv()
      expect(ctrl("z", { shiftKey: true })).toBe(false)
      expect(ed.text()).toBe(abc)
      inv()
      expect(key(ed.box, { key: "z", code: "KeyZ", metaKey: true })).toBe(false)
      expect(ed.text()).toBe(DOC)
      expect(ctrl("y")).toBe(false)
      expect(ed.text()).toBe(abc)
      const undoEv = new InputEvent("beforeinput", { inputType: "historyUndo", bubbles: true, cancelable: true })
      expect(ed.box.dispatchEvent(undoEv)).toBe(false)
      expect(ed.text()).toBe(DOC)
      const redoEv = new InputEvent("beforeinput", { inputType: "historyRedo", bubbles: true, cancelable: true })
      expect(ed.box.dispatchEvent(redoEv)).toBe(false)
      expect(ed.text()).toBe(abc)
      inv()
   })

   it("Backspaces group as one step", () => {
      caret(rowEnd(3))
      backspace(ed.box)
      backspace(ed.box)
      expect(ed.text()).toBe(DOC.replace("version: 1", "version:"))
      expect(ctrl("z")).toBe(false)
      expect(ed.text()).toBe(DOC)
      inv()
   })

   it("an undo that touches a folded entry unfolds it and returns the selection, other folds kept", () => {
      arrow(31).click()
      const t = ed.box.value.indexOf("title: Alpha") + "title: ".length
      caret(t)
      const at = toDoc(t)
      expect(typeText(ed.box, "Z")).toBe(true)
      expect(ed.text()).toContain("title: ZAlpha")
      expect(fold()).toBe(false)
      expect(ed.folded()).toContain(31)
      inv()
      expect(ctrl("z")).toBe(false)
      expect(ed.folded()).not.toContain(31)
      expect(ed.text()).toBe(DOC)
      expect(ed.box.selectionStart).toBe(ed.box.selectionEnd)
      expect(toDoc(ed.box.selectionStart)).toBe(at)
      expect(ed.folded()).toContain(37)
      expect(ed.folded()).toContain(40)
      inv()
      // The redo shows the change too.
      expect(fold()).toBe(false)
      expect(ctrl("z", { shiftKey: true })).toBe(false)
      expect(ed.text()).toContain("title: ZAlpha")
      expect(ed.folded()).not.toContain(31)
      inv()
   })

   // Final review M8 (D209): on macOS Ctrl+Y is the text system's yank, so it is redo off
   // macOS only; Cmd+Shift+Z redoes there.
   it("Ctrl+Y redoes off macOS only; on a Mac it is left to the browser, and Cmd+Shift+Z redoes", () => {
      caret(rowEnd(3))
      typeText(ed.box, "a")
      const a = ed.text()
      Object.defineProperty(navigator, "platform", { configurable: true, get: () => "MacIntel" })
      try {
         expect(ctrl("z")).toBe(false)
         expect(ed.text()).toBe(DOC)
         expect(ctrl("y")).toBe(true)
         expect(ed.text()).toBe(DOC)
         expect(key(ed.box, { key: "z", code: "KeyZ", metaKey: true, shiftKey: true })).toBe(false)
         expect(ed.text()).toBe(a)
         expect(ctrl("z")).toBe(false)
      } finally {
         delete (navigator as { platform?: string }).platform
      }
      expect(navigator.platform).not.toBe("MacIntel")
      expect(ctrl("y")).toBe(false)
      expect(ed.text()).toBe(a)
      inv()
   })
})

describe("the error anchor", () => {
   it("follows its line, unfolds down to it, and selects it or puts the caret at its start", () => {
      const go = ed.anchor(39)
      caret(0)
      typeText(ed.box, "# top")
      typeText(ed.box, "\n")
      go(true)
      expect(ed.folded()).not.toContain(38)
      expect(selected()).toBe("    url: https://b.example.com/rss")
      expect(document.activeElement).toBe(ed.box)
      inv()
      go(false)
      expect(ed.box.selectionStart).toBe(ed.box.selectionEnd)
      expect(ed.box.value.slice(ed.box.selectionStart)).toMatch(/^ {4}url: https:\/\/b\.example\.com\/rss\n/)
      inv()
   })

   it("a dead anchor uses its line in the text now; a line out of range is clamped", () => {
      const go = ed.anchor(39)
      ed.load(DOC)
      go(true)
      expect(selected()).toBe("    url: https://b.example.com/rss")
      ed.anchor(999)(true)
      expect(ed.box.selectionStart).toBe(ed.box.value.length)
      ed.anchor(0)(true)
      expect(selected()).toBe(lines[0])
      inv()
   })

   // Final review M7 (D209): the line's start is in view, whatever the sideways scroll.
   it("scrolls back to the line's start: the horizontal scroll goes to 0", () => {
      ed.box.scrollLeft = 50
      ed.anchor(39)(true)
      expect(selected()).toBe("    url: https://b.example.com/rss")
      expect(ed.box.scrollLeft).toBe(0)
      ed.box.scrollLeft = 50
      ed.anchor(39)(false)
      expect(ed.box.scrollLeft).toBe(0)
   })

   // A browser may scroll the box it focuses to the selection's end (a long line selected); the
   // scroll back to the line's start comes after the focus, so it wins.
   it("goes back to column 0 after the focus, even when the focus scrolls the box sideways", () => {
      const focus = vi.spyOn(ed.box, "focus").mockImplementation(() => {
         ed.box.scrollLeft = 80
      })
      try {
         ed.anchor(39)(true)
         expect(focus).toHaveBeenCalledOnce()
         expect(selected()).toBe("    url: https://b.example.com/rss")
         expect(ed.box.scrollLeft).toBe(0)
      } finally {
         focus.mockRestore()
      }
   })
})

describe("read-only, load", () => {
   it("read-only: typing, undo and cut change nothing; folding still works", () => {
      caret(rowEnd(3))
      typeText(ed.box, "q")
      const q = ed.text()
      ed.setReadOnly(true)
      expect(ed.box.readOnly).toBe(true)
      expect(typeText(ed.box, "x")).toBe(false)
      expect(ctrl("z")).toBe(false)
      expect(ed.text()).toBe(q)
      ed.box.setSelectionRange(rowStart(16), rowStart(17))
      expect(clip(ed.box, "cut")).toBe(FEED0)
      expect(ed.text()).toBe(q)
      arrow(31).click()
      expect(ed.folded()).not.toContain(31)
      ed.collapseAll()
      inv()
      ed.setReadOnly(false)
      expect(ctrl("z")).toBe(false)
      expect(ed.text()).toBe(DOC)
      inv()
   })

   it("load normalizes CR LF, refolds, and clears the history", () => {
      caret(rowEnd(3))
      typeText(ed.box, "x")
      ed.expandAll()
      ed.box.scrollTop = 50
      ed.load(DOC.replaceAll("\n", "\r\n"))
      expect(ed.text()).toBe(DOC)
      expect(ed.folded()).toEqual(ENTRY_FOLDS.map((l) => l + 1))
      expect([ed.box.selectionStart, ed.box.selectionEnd]).toEqual([0, 0])
      expect(ed.box.scrollTop).toBe(0)
      expect(ctrl("z")).toBe(false)
      expect(ed.text()).toBe(DOC)
      inv()
      ed.load("a:\r  b\r")
      expect(ed.text()).toBe("a:\n  b\n")
      inv()
   })
})

// jsdom has no layout: give the box a size, a line height, a padding and a character width.
function sized(h: number): void {
   Object.defineProperty(ed.box, "clientHeight", { configurable: true, get: () => h })
   Object.defineProperty(ed.box, "clientWidth", { configurable: true, get: () => 300 })
   ed.box.style.lineHeight = "20px"
   ed.box.style.paddingTop = "4px"
   ed.box.style.paddingLeft = "6px"
   const probe = ed.el.querySelector<HTMLElement>(".srr-config-probe")!
   expect(probe.textContent!.length).toBe(64)
   probe.getBoundingClientRect = () => ({ width: 64 * 8 }) as DOMRect
}

describe("layout", () => {
   it("places rows and hints on the box's lines, and moves them with its scroll", () => {
      sized(200)
      ed.expandAll()
      ed.collapseAll()
      // "feeds:" is row 9 with every region folded.
      const row = ed.el.querySelector<HTMLElement>('.srr-config-row[data-line="30"]')!
      expect(row.dataset.row).toBe("9")
      expect(row.style.top).toBe(`${4 + 9 * 20}px`)
      // The hint's line starts at the box's left padding with a hidden copy of the line's text, so the
      // layout puts the hint after the line's real end (jsdom has none: the browser case measures it).
      const line30 = hint(30)!.parentElement!
      expect(line30.matches(".srr-config-hints > span.srr-config-fold-line")).toBe(true)
      expect(line30.style.top).toBe(`${4 + 9 * 20}px`)
      expect(line30.style.left).toBe("6px")
      expect([...line30.children].map((c) => c.className)).toEqual(["srr-config-fold-text", "srr-config-fold-hint"])
      expect(line30.firstElementChild!.textContent).toBe("feeds:")
      const overlay = ed.el.querySelector<HTMLElement>(".srr-config-overlay")!
      expect(overlay.style.height).toBe("200px")
      expect(overlay.style.width).toBe("300px")
      ed.box.scrollTop = 30
      ed.box.scrollLeft = 5
      ed.box.dispatchEvent(new Event("scroll"))
      expect(ed.el.querySelector<HTMLElement>(".srr-config-rows")!.style.transform).toBe("translateY(-30px)")
      expect(ed.el.querySelector<HTMLElement>(".srr-config-hints")!.style.transform).toBe("translate(-5px, -30px)")
   })

   it("places rows at the height the probe line is laid out at, before the computed line-height", () => {
      sized(200)
      // The layout snaps the line height (Chrome: to 1/64 px); the probe's box reports it.
      const probe = ed.el.querySelector<HTMLElement>(".srr-config-probe")!
      probe.getBoundingClientRect = () => ({ width: 64 * 8, height: 20.125 }) as DOMRect
      ed.expandAll()
      ed.collapseAll()
      const row = ed.el.querySelector<HTMLElement>('.srr-config-row[data-line="30"]')!
      expect(row.dataset.row).toBe("9")
      expect(row.style.top).toBe(`${4 + 9 * 20.125}px`)
      expect(hint(30)!.parentElement!.style.top).toBe(`${4 + 9 * 20.125}px`)
   })

   it("draws only the rows in view and 50 around them", () => {
      ed.load(bigDoc(200))
      ed.expandAll()
      sized(200)
      ed.box.dispatchEvent(new Event("scroll"))
      ed.expandAll()
      // Rows 0..9 in view (200 px of 20 px rows under a 4 px padding), plus 50 below.
      expect(nums()[0]).toBe("1")
      expect(nums().length).toBe(60)
      // Scrolled to 10000 px: rows 499..509 in view, so 449..559 drawn (lines 450..560).
      ed.box.scrollTop = 20 * 500
      ed.box.dispatchEvent(new Event("scroll"))
      const shown = nums().map(Number)
      expect(shown[0]).toBe(450)
      expect(shown[shown.length - 1]).toBe(560)
      expect(shown.length).toBe(111)
      inv()
   })

   // Final review I2 (D209, spec §3 "the box does not jump"): a fold operation keeps
   // the document line on top of the view, not the pixel scroll.
   // The document line (1-based) of the row on top of the view, read through the margin.
   const topLine = (): number => {
      const r = Math.floor((ed.box.scrollTop - 4) / 20)
      return Number(ed.el.querySelector<HTMLElement>(`.srr-config-row[data-row="${r}"]`)!.dataset.line)
   }
   const scrollTo = (top: number): void => {
      ed.box.scrollTop = top
      ed.box.dispatchEvent(new Event("scroll"))
   }

   it("Collapse all and Expand all from mid-document keep the top document line on top", () => {
      // 100 top-level sections of three lines: "s50:" is line 150 open, row 50 with all folded.
      ed.load(Array.from({ length: 100 }, (_, i) => `s${i}:\n  a: 1\n  b: 2\n`).join(""))
      sized(200)
      ed.expandAll()
      // "s50:" on top, 7 px into its row; the caret stays at 0, out of view.
      scrollTo(4 + 150 * 20 + 7)
      expect(topLine()).toBe(151)
      ed.collapseAll()
      expect(ed.box.scrollTop).toBe(4 + 50 * 20 + 7)
      expect(topLine()).toBe(151)
      inv()
      // An arrow click on the top row keeps it there too.
      arrow(151).click()
      expect(ed.box.scrollTop).toBe(4 + 50 * 20 + 7)
      arrow(151).click()
      ed.expandAll()
      expect(ed.box.scrollTop).toBe(4 + 150 * 20 + 7)
      expect(topLine()).toBe(151)
      inv()
      // A top line the operation hides ("  a: 1" of s50): the row now holding it goes on top.
      scrollTo(4 + 151 * 20 + 7)
      expect(topLine()).toBe(152)
      ed.collapseAll()
      expect(ed.box.scrollTop).toBe(4 + 50 * 20)
      expect(topLine()).toBe(151)
      expect([ed.box.selectionStart, ed.box.selectionEnd]).toEqual([0, 0])
      inv()
   })

   // Parked follow-up of D209: an input at a collapsed caret that opens a fold and edits nothing (a
   // refused input, a Backspace or Delete beside a fold cancelled) keeps the caret's row where it
   // was on screen, from the scroll the input began at: the lines opened above it move the view.
   // With DOC's entries folded, feed 0's "  - id: 0" is row 16 and hides 4 lines, and the next
   // line, "  # conflict", is row 17: 133 px down a view scrolled to 211 px.
   describe("an input that opens a fold keeps the caret's row on screen", () => {
      const caretY = (): number => {
         const row = ed.box.value.slice(0, ed.box.selectionEnd).split("\n").length - 1
         return 4 + row * 20 - ed.box.scrollTop
      }
      beforeEach(() => {
         sized(200)
         ed.load(DOC)
         scrollTo(211)
      })

      for (const cancelable of [true, false]) {
         it(`a word deletion refused across a fold (cancelable ${cancelable})`, () => {
            const back = rowStart(17) + 2
            caret(back)
            expect(caretY()).toBe(133)
            expect(input(ed.box, rowEnd(16) - 1, back, "", "deleteWordBackward", { cancelable })).toBe(true)
            expect(ed.text()).toBe(DOC)
            expect(ed.folded()).not.toContain(31)
            expect(toDoc(ed.box.selectionStart)).toBe(lineStart(35) + 2)
            expect(ed.box.scrollTop).toBe(211 + 4 * 20)
            expect(caretY()).toBe(133)
            inv()
         })
      }

      it("a Backspace cancelled at the start of the line after a fold; a Delete at the folded line's end", () => {
         caret(rowStart(17))
         expect(backspace(ed.box)).toBe(false)
         expect(ed.folded()).not.toContain(31)
         expect(toDoc(ed.box.selectionStart)).toBe(lineStart(35))
         expect(ed.box.scrollTop).toBe(211 + 4 * 20)
         expect(caretY()).toBe(133)
         inv()
         // The fold opens below a caret on its first line: nothing moves.
         ed.load(DOC)
         scrollTo(211)
         caret(rowEnd(16))
         expect(caretY()).toBe(113)
         expect(del(ed.box)).toBe(false)
         expect(ed.folded()).not.toContain(31)
         expect(ed.box.scrollTop).toBe(211)
         expect(caretY()).toBe(113)
         inv()
      })

      // Not openAt's: a Backspace beside a fold that cannot be cancelled (an Android keyboard's), or
      // an IME's, is an edit. Only the folded line's line break goes: the folded line takes its first
      // hidden line, and the caret goes up to the join, on the folded line's row (16, 113 px down),
      // which stays where it was; the fold opens below it.
      it("a Backspace that cannot be cancelled, or an IME's, joins the folded line, whose row stays", () => {
         const nl = lineStart(31) - 1
         caret(rowStart(17))
         expect(caretY()).toBe(133)
         expect(backspace(ed.box, { cancelable: false })).toBe(true)
         expect(ed.text()).toBe(DOC.slice(0, nl) + DOC.slice(nl + 1))
         expect(ed.folded()).not.toContain(31)
         expect(ed.box.value.slice(rowStart(16), ed.box.selectionStart)).toBe("  - id: 0")
         expect(ed.box.scrollTop).toBe(211)
         expect(caretY()).toBe(113)
         inv()
         ed.load(DOC)
         scrollTo(211)
         caret(rowStart(17))
         const init = { inputType: "insertCompositionText", data: "한", bubbles: true }
         ed.box.dispatchEvent(new CompositionEvent("compositionstart", { bubbles: true, data: "" }))
         ed.box.dispatchEvent(new InputEvent("beforeinput", { ...init, cancelable: false }))
         ed.box.setRangeText("한", rowStart(17) - 1, rowStart(17), "end")
         ed.box.dispatchEvent(new InputEvent("input", { ...init, isComposing: true }))
         ed.box.dispatchEvent(new CompositionEvent("compositionend", { bubbles: true, data: "한" }))
         expect(ed.text()).toBe(DOC.slice(0, nl) + "한" + DOC.slice(nl + 1))
         expect(ed.box.value.slice(rowStart(16), ed.box.selectionStart)).toBe("  - id: 0한")
         expect(ed.box.scrollTop).toBe(211)
         expect(caretY()).toBe(113)
         inv()
      })

      it("a composition refused across a fold, from the scroll at its start", () => {
         const back = rowStart(17) + 2
         caret(back)
         const init = { inputType: "insertCompositionText", data: "한", bubbles: true }
         ed.box.dispatchEvent(new CompositionEvent("compositionstart", { bubbles: true, data: "" }))
         ed.box.dispatchEvent(new InputEvent("beforeinput", { ...init, cancelable: false }))
         ed.box.setRangeText("한", rowEnd(16) - 1, back, "end")
         ed.box.dispatchEvent(new InputEvent("input", { ...init, isComposing: true }))
         ed.box.scrollTop = 230 // the composition scrolled the box
         ed.box.dispatchEvent(new CompositionEvent("compositionend", { bubbles: true, data: "한" }))
         expect(ed.text()).toBe(DOC)
         expect(ed.folded()).not.toContain(31)
         expect(ed.box.scrollTop).toBe(211 + 4 * 20)
         expect(caretY()).toBe(133)
         inv()
      })

      it("a caret out of view is scrolled into view", () => {
         scrollTo(0)
         caret(rowStart(17))
         expect(caretY()).toBeGreaterThan(200)
         expect(backspace(ed.box)).toBe(false)
         expect(ed.folded()).not.toContain(31)
         expect(caretY()).toBeGreaterThanOrEqual(0)
         expect(caretY() + 20).toBeLessThanOrEqual(200)
         inv()
      })

      // A fold hiding the document's last line (no final newline) leaves an empty end row under it,
      // a row of its own though its document offset (the text's end) lies on the fold's row.
      for (const how of ["a Backspace cancelled", "a transpose refused"] as const) {
         it(`from the end row under a hidden last line: ${how}`, () => {
            const head = Array.from({ length: 30 }, (_, i) => `k${i}: 1\n`).join("")
            const doc = head + "a:\n" + Array.from({ length: 5 }, (_, i) => `  b${i}: 1`).join("\n")
            ed.load(doc)
            ed.collapseAll()
            expect(ed.box.value).toBe(head + "a:\n")
            scrollTo(500)
            const end = ed.box.value.length
            caret(end)
            // The end row is row 31: 124 px down the view.
            expect(caretY()).toBe(4 + 31 * 20 - 500)
            if (how === "a Backspace cancelled") expect(backspace(ed.box)).toBe(false)
            // macOS's Ctrl+T at the text's end swaps the folded line's ":" and its line break.
            else expect(input(ed.box, end - 2, end, "\n:", "insertTranspose")).toBe(true)
            expect(ed.text()).toBe(doc)
            expect(ed.folded()).toEqual([])
            expect(ed.box.selectionStart).toBe(doc.length)
            // The caret is on "  b4: 1", row 35: four rows down, and the view four rows down too.
            expect(ed.box.scrollTop).toBe(500 + 4 * 20)
            expect(caretY()).toBe(124)
            inv()
         })
      }

      it("keeps the sideways scroll: the caret's column is not estimated from code points", () => {
         // A folded line of 60 wide glyphs, about 790 px in a browser: a caret at its end is in a view
         // scrolled 600 px sideways, where 62 code points × 8 px would put it left of the view.
         const wide = "k" + "漢".repeat(60) + ":"
         ed.load(`${wide}\n  a: 1\n  b: 2\n`)
         ed.collapseAll()
         ed.box.scrollLeft = 600
         caret(wide.length)
         expect(del(ed.box)).toBe(false)
         expect(ed.folded()).toEqual([])
         expect(ed.box.selectionStart).toBe(wide.length)
         expect(ed.box.scrollLeft).toBe(600)
         inv()
      })
   })

   it("a fold key on a region whose first line is above the view brings the caret into view", () => {
      // A block scalar of 100 lines under "  p: |" (line 1, row 1).
      ed.load("t:\n  p: |\n" + Array.from({ length: 100 }, (_, i) => `    line ${i}\n`).join(""))
      sized(200)
      ed.expandAll()
      scrollTo(4 + 50 * 20)
      ed.box.scrollLeft = 200
      caret(rowStart(55) + 4)
      expect(fold()).toBe(false)
      expect(ed.folded()).toContain(2)
      // The caret moved to the end of "  p: |", and its row and column are in view.
      expect(ed.box.selectionStart).toBe(rowEnd(1))
      const y = 4 + 1 * 20
      expect(y).toBeGreaterThanOrEqual(ed.box.scrollTop)
      expect(y + 20).toBeLessThanOrEqual(ed.box.scrollTop + 200)
      const x = 6 + "  p: |".length * 8
      expect(x).toBeGreaterThanOrEqual(ed.box.scrollLeft)
      expect(x + 8).toBeLessThanOrEqual(ed.box.scrollLeft + 300)
      inv()
   })

   // Final review M5 (D209): a browser's find may scroll the margin or the overlay; each
   // placement puts them back.
   it("keeps the margin and the overlay unscrolled", () => {
      const margin = ed.el.querySelector<HTMLElement>(".srr-config-margin")!
      const overlay = ed.el.querySelector<HTMLElement>(".srr-config-overlay")!
      margin.scrollTop = 30
      overlay.scrollTop = 30
      overlay.scrollLeft = 12
      expect(margin.scrollTop).toBe(30)
      ed.box.dispatchEvent(new Event("scroll"))
      expect([margin.scrollTop, overlay.scrollTop, overlay.scrollLeft]).toEqual([0, 0, 0])
      // Scrolled on their own, with the box still, they go back at once.
      margin.scrollTop = 30
      margin.dispatchEvent(new Event("scroll"))
      expect(margin.scrollTop).toBe(0)
      overlay.scrollTop = 30
      overlay.dispatchEvent(new Event("scroll"))
      expect(overlay.scrollTop).toBe(0)
   })

   // Final review M4 (D209): a hidden box (the edit pane during a Review) draws no row,
   // where it used to draw every one; the ResizeObserver redraws when the box gets its size back.
   it("draws no row while the box has no height under a ResizeObserver, and redraws at its size", () => {
      let resized = (): void => {}
      vi.stubGlobal(
         "ResizeObserver",
         class {
            constructor(cb: () => void) {
               resized = cb
            }
            observe(): void {}
            disconnect(): void {}
         },
      )
      const e = foldEditor()
      document.body.append(e.el)
      try {
         e.load(bigDoc(200))
         e.expandAll()
         expect(e.el.querySelectorAll(".srr-config-row").length).toBe(0)
         expect(e.el.querySelectorAll(".srr-config-fold-hint").length).toBe(0)
         Object.defineProperty(e.box, "clientHeight", { configurable: true, get: () => 200 })
         e.box.style.lineHeight = "20px"
         resized()
         // Rows 0..9 in view (200 px of 20 px rows), plus 50 below.
         expect(e.el.querySelectorAll(".srr-config-row").length).toBe(60)
      } finally {
         vi.unstubAllGlobals()
         e.dispose()
         e.el.remove()
      }
   })

   it("centres an anchor's row", () => {
      ed.load(bigDoc(200))
      sized(200)
      // Line 707 is feed 100's title, hidden in its fold: the fold opens and the line is row
      // 5 + 100 + 1, centred in the 200 px box.
      ed.anchor(707)(false)
      expect(ed.folded()).not.toContain(706)
      expect(ed.box.scrollTop).toBe(106 * 20 - 100)
      expect(ed.box.value.slice(ed.box.selectionStart)).toMatch(/^ {4}title: Feed 100\n/)
   })
})

// D214: the hooks the editor's assists (colors, live errors, suggestions, the documentation cards)
// and its navigation (D215) are views over, so none of them edits the editor itself.
// D209's invariants hold through them: only replace, the operator's explicit action, replaces a span
// holding hidden lines, as one undo step.
describe("the hooks (D214)", () => {
   it("exposes the main, the overlay and the margin", () => {
      expect(ed.main.matches(".srr-config-editor > div.srr-config-main")).toBe(true)
      expect(ed.main.contains(ed.box)).toBe(true)
      expect(ed.overlay.matches(".srr-config-main > div.srr-config-overlay")).toBe(true)
      expect(ed.margin.matches(".srr-config-editor > div.srr-config-margin")).toBe(true)
   })

   it("replace through a fold: one step, whose undo restores the document byte for byte and the folds it opened", () => {
      arrow(10).click() // "transforms:" folded over "  deals:", itself folded
      const folds = ed.folded()
      expect(folds).toContain(10)
      expect(folds).toContain(11)
      let changes = 0
      ed.onChange(() => changes++)
      // deals' block (lines 11–17, hidden) replaced by a literal block.
      const from = lineStart(10) + "  deals:".length
      const to = lineStart(17) + lines[17].length
      const block = " |\n    prompt: |\n      # Output\n      - two\n    template: |\n      <p>{{title}}</p>"
      const want = DOC.slice(0, from) + block + DOC.slice(to)
      ed.replace(from, to, block)
      expect(ed.text()).toBe(want)
      expect(changes).toBe(1)
      // The caret after the inserted text, shown.
      expect(ed.box.selectionStart).toBe(ed.box.selectionEnd)
      expect(toDoc(ed.box.selectionStart)).toBe(from + block.length)
      expect(ed.caret()).toBe(from + block.length)
      // It opened the two folds it crossed; the folds below it moved up two lines.
      expect(ed.folded()).toEqual(folds.filter((l) => l < 10).concat(folds.filter((l) => l > 11).map((l) => l - 2)))
      inv()
      expect(ctrl("z")).toBe(false)
      expect(ed.text()).toBe(DOC)
      expect(ed.folded()).toEqual(folds)
      expect(changes).toBe(2)
      inv()
      expect(ctrl("z", { shiftKey: true })).toBe(false)
      expect(ed.text()).toBe(want)
      expect(changes).toBe(3)
      inv()
      // A fold change since the replace (Expand all) stays: the undo closes only the two it opened.
      ed.expandAll()
      expect(ctrl("z")).toBe(false)
      expect(ed.text()).toBe(DOC)
      expect(ed.folded()).toEqual([10, 11])
      expect(changes).toBe(4)
      inv()
      // A redo records what it opens itself: with "transforms:" open, only "  deals:".
      arrow(10).click()
      expect(ed.folded()).toEqual([11])
      expect(ctrl("z", { shiftKey: true })).toBe(false)
      expect(ed.text()).toBe(want)
      expect(ed.folded()).toEqual([])
      expect(ctrl("z")).toBe(false)
      expect(ed.text()).toBe(DOC)
      expect(ed.folded()).toEqual([11])
      inv()
      // One step: one undo takes it all back, and there is nothing before it.
      expect(ctrl("z")).toBe(false)
      expect(ed.text()).toBe(DOC)
      expect(changes).toBe(6)
   })

   it("replace writes its line breaks as \\n, so a text that differs from the span only by them is no change", () => {
      let changes = 0
      ed.onChange(() => changes++)
      const v = lineStart(3)
      // "version: 1\n" is lines[3] and its break.
      ed.replace(v, lineStart(4), "version: 1\r\n")
      expect(ed.text()).toBe(DOC)
      expect(changes).toBe(0)
      ed.replace(v, lineStart(4), "version: 2\r\nlabel: a\rnote: b\n")
      expect(ed.text()).toBe(DOC.replace("version: 1\n", "version: 2\nlabel: a\nnote: b\n"))
      expect(ed.text()).not.toContain("\r")
      expect(ed.caret()).toBe(v + "version: 2\nlabel: a\nnote: b\n".length)
      expect(changes).toBe(1)
      inv()
   })

   it("replace is refused while read-only and during a composition, and writes nothing for the same text", () => {
      let changes = 0
      ed.onChange(() => changes++)
      const v = lineStart(3) + "version: ".length
      ed.setReadOnly(true)
      ed.replace(v, v + 1, "2")
      expect(ed.text()).toBe(DOC)
      ed.setReadOnly(false)
      ed.replace(v, v + 1, "1")
      expect(ed.text()).toBe(DOC)
      ed.box.dispatchEvent(new CompositionEvent("compositionstart", { bubbles: true, data: "" }))
      const during = ed.box.value
      ed.replace(v, v + 1, "2")
      expect(ed.box.value).toBe(during)
      ed.box.dispatchEvent(new CompositionEvent("compositionend", { bubbles: true, data: "" }))
      expect(ed.text()).toBe(DOC)
      expect(changes).toBe(0)
      // Nothing recorded either.
      caret(rowEnd(3))
      typeText(ed.box, "x")
      expect(ctrl("z")).toBe(false)
      expect(ctrl("z")).toBe(false)
      expect(ed.text()).toBe(DOC)
      inv()
   })

   // D216: the editing keys' primitives.
   it("selection reads document offsets", () => {
      // Feed 0 (line 30, folded over 31–34) on row 16, the conflict note (35) on row 17.
      const sel = (a: number, b: number): [number, number] => {
         ed.box.setSelectionRange(a, b)
         return ed.selection()
      }
      expect(sel(rowStart(17) + 2, rowEnd(19))).toEqual([toDoc(rowStart(17) + 2), toDoc(rowEnd(19))])
      expect(sel(rowStart(17) + 2, rowEnd(19))).toEqual([lineStart(35) + 2, lineStart(39) + lines[39].length])
      // A selection ending at the start of the row after a fold holds the folded lines.
      expect(sel(rowStart(16), rowStart(17))).toEqual([lineStart(30), lineStart(35)])
      // A caret at a folded line's end is at the end of its text.
      expect(sel(rowEnd(16), rowEnd(16))).toEqual([lineStart(30) + lines[30].length, lineStart(30) + lines[30].length])
   })

   it("edit sets the selection and re-folds as one step", () => {
      let changes = 0
      ed.onChange(() => changes++)
      const folds = ed.folded()
      expect(folds).toContain(31) // feed 0, 0-based line 30
      // The caret at feed 0's folded line's end; a line written after its hidden lines, the line
      // folded again (fold is 0-based, as the hooks' lines are; folded() is 1-based).
      caret(rowEnd(16))
      const before = ed.selection()
      const at = lineStart(34) + lines[34].length
      const want = DOC.slice(0, at) + "\n  - " + DOC.slice(at)
      ed.edit(at, at, "\n  - ", { sel: [at + 5, at + 5], fold: [30] })
      expect(ed.text()).toBe(want)
      expect(changes).toBe(1)
      expect(ed.folded()).toContain(31)
      expect(ed.selection()).toEqual([at + 5, at + 5])
      // The new line shows right under the folded entry, the caret at its end.
      expect(ed.box.value.split("\n")[17]).toBe("  - ")
      inv()
      // One undo: the text, the folds and the selection before.
      expect(ctrl("z")).toBe(false)
      expect(ed.text()).toBe(DOC)
      expect(ed.folded()).toEqual(folds)
      expect(ed.selection()).toEqual(before)
      inv()
      // A redo: the text, the fold and the selection after.
      expect(ctrl("z", { shiftKey: true })).toBe(false)
      expect(ed.text()).toBe(want)
      expect(ed.folded()).toContain(31)
      expect(ed.selection()).toEqual([at + 5, at + 5])
      inv()
      expect(changes).toBe(3)

      // Two folded entries swapped (feed 12, 36–38, and Gamma, 39–40) stay folded where they went,
      // and the undo folds them where they were.
      ed.load(DOC)
      const folds2 = ed.folded()
      const [from, to] = [lineStart(36), lineStart(40) + lines[40].length]
      const swapped = [...lines.slice(39, 41), ...lines.slice(36, 39)].join("\n")
      ed.edit(from, to, swapped, { sel: [from, from], fold: [36, 38] })
      expect(ed.text()).toBe(DOC.slice(0, from) + swapped + DOC.slice(to))
      expect(ed.folded()).toEqual(folds2.filter((l) => l < 37).concat([37, 39]))
      inv()
      expect(ctrl("z")).toBe(false)
      expect(ed.text()).toBe(DOC)
      expect(ed.folded()).toEqual(folds2)
      inv()
   })

   it("edit does nothing while read-only", () => {
      let changes = 0
      ed.onChange(() => changes++)
      const v = lineStart(3) + "version: ".length
      caret(rowStart(3))
      ed.setReadOnly(true)
      ed.edit(v, v + 1, "2", { sel: [v, v + 1] })
      expect(ed.text()).toBe(DOC)
      expect(ed.selection()).toEqual([lineStart(3), lineStart(3)])
      ed.setReadOnly(false)
      // Nor during a composition.
      ed.box.dispatchEvent(new CompositionEvent("compositionstart", { bubbles: true, data: "" }))
      const during = ed.box.value
      ed.edit(v, v + 1, "2", { sel: [v, v + 1] })
      expect(ed.box.value).toBe(during)
      ed.box.dispatchEvent(new CompositionEvent("compositionend", { bubbles: true, data: "" }))
      expect(ed.text()).toBe(DOC)
      expect(changes).toBe(0)
      // Nothing recorded either.
      expect(ctrl("z")).toBe(false)
      expect(ed.text()).toBe(DOC)
      inv()
   })

   // Review I2 (D216): apply also opens a fold whose region no longer ends where its run
   // did, here Tab pulling the line after a blank into it; the undo closes it again.
   it("edit's undo closes a fold the change opened past its run", () => {
      const t = "a:\n  x: 1\n\nb: 2\n"
      ed.load(t)
      ed.expandAll()
      caret(0)
      expect(fold()).toBe(false)
      expect(ed.folded()).toEqual([1])
      const b = lineStart(3, t)
      ed.edit(b, b, "  ", { sel: [b + 2, b + 2] })
      const pulled = "a:\n  x: 1\n\n  b: 2\n"
      expect(ed.text()).toBe(pulled)
      expect(ed.folded()).toEqual([])
      expect(ctrl("z")).toBe(false)
      expect(ed.text()).toBe(t)
      expect(ed.folded()).toEqual([1])
      inv()
      expect(ctrl("z", { shiftKey: true })).toBe(false)
      expect(ed.text()).toBe(pulled)
      inv()
   })

   it("track follows a line through edits, undo and redo; -1 once deleted, and after a load", () => {
      const at = ed.track(35) // "  # conflict: the store removed this entry", after feed 0's fold
      const version = ed.track(3)
      expect(at.line()).toBe(35)
      // Two lines pasted above it, at its start (after the fold's run).
      caret(rowStart(17))
      expect(paste(ed.box, "a\nb\n")).toBe(true)
      expect(ed.text().split("\n")[37]).toBe(lines[35])
      expect(at.line()).toBe(37)
      expect(version.line()).toBe(3)
      expect(ctrl("z")).toBe(false)
      expect(at.line()).toBe(35)
      expect(ctrl("z", { shiftKey: true })).toBe(false)
      expect(at.line()).toBe(37)
      // The line deleted with its line break: its row selected whole, then Backspace.
      const r = ed.box.value.split("\n").indexOf(lines[35])
      ed.box.setSelectionRange(rowStart(r), rowStart(r + 1))
      expect(backspace(ed.box)).toBe(true)
      expect(ed.text()).not.toContain(lines[35])
      expect(at.line()).toBe(-1)
      // Undone, the line is back; a deleted line stays deleted.
      expect(ctrl("z")).toBe(false)
      expect(ed.text()).toContain(lines[35])
      expect(at.line()).toBe(-1)
      expect(version.line()).toBe(3)
      ed.load(DOC)
      expect(version.line()).toBe(-1)
   })

   it("track: a line joined to the one above follows its text; a line emptied stays", () => {
      const url = ed.track(32) // "    url: https://a.example.com/feed", hidden in feed 0's fold
      const title = ed.track(31)
      // Its line break before it removed (through replace, the folded lines included): it joins line 31.
      ed.replace(lineStart(32) - 1, lineStart(32), " ")
      expect(url.line()).toBe(31)
      expect(title.line()).toBe(31)
      ed.load(DOC)
      const t = ed.track(31)
      // Its text removed, its line breaks kept: the line is still there.
      ed.replace(lineStart(31), lineStart(32) - 1, "")
      expect(t.line()).toBe(31)
      // A replace over a block deletes the lines inside it, not the line it starts on.
      ed.load(DOC)
      const deals = ed.track(10)
      const prompt = ed.track(11)
      const tail = ed.track(18)
      ed.replace(lineStart(10) + "  deals:".length, lineStart(17) + lines[17].length, " x")
      expect([deals.line(), prompt.line(), tail.line()]).toEqual([10, -1, 11])
   })

   it("caret and rowLine: the caret's document offset, and the line each box row shows", () => {
      ed.expandAll()
      arrow(5).click() // "recipes:" (line 4) folded: lines 5–8 hidden
      expect(ed.folded()).toEqual([5])
      const p = ed.box.value.indexOf(lines[12]) + 3
      caret(p)
      expect(ed.caret()).toBe(lineStart(12) + 3)
      const row = ed.box.value.slice(0, p).split("\n").length - 1
      expect(row).toBe(8)
      expect(ed.rowLine(row)).toBe(12)
      expect(ed.rowLine(4)).toBe(4)
      expect(ed.rowLine(5)).toBe(9)
      // The selection's end, whatever its direction.
      ed.box.setSelectionRange(0, p, "backward")
      expect(ed.caret()).toBe(lineStart(12) + 3)
      // The end row under a hidden last line shows no line, nor does a row past the box's.
      ed.load("a:\n  b")
      ed.collapseAll()
      expect([ed.rowLine(0), ed.rowLine(1), ed.rowLine(2), ed.rowLine(-1)]).toEqual([0, -1, -1, -1])
   })

   it("onDraw and onPlace fire on load, on scroll and on a resize; each returns its unsubscribe", () => {
      const draws: [number, number][] = []
      const places: [number, number][] = []
      ed.onDraw(() => draws.push(ed.drawnRows()))
      const off = ed.onPlace((top, left) => places.push([top, left]))
      // With no size and no ResizeObserver (jsdom) every row is drawn.
      ed.load(bigDoc(200))
      ed.expandAll()
      expect(draws.at(-1)).toEqual([0, 5 + 200 * 7])
      expect(places.at(-1)).toEqual([0, 0])
      sized(200)
      ed.expandAll() // drawn at its size: rows 0–59
      draws.length = 0
      places.length = 0
      // A scroll out of the rows drawn draws them anew; one inside them only places them.
      ed.box.scrollTop = 20 * 500
      ed.box.scrollLeft = 7
      ed.box.dispatchEvent(new Event("scroll"))
      expect(draws).toEqual([[449, 559]])
      expect(places).toEqual([[10000, 7]])
      ed.box.scrollTop = 20 * 501
      ed.box.dispatchEvent(new Event("scroll"))
      expect(draws.length).toBe(1)
      expect(places).toEqual([
         [10000, 7],
         [10020, 7],
      ])
      off()
      ed.box.dispatchEvent(new Event("scroll"))
      expect(places.length).toBe(2)
      // On a resize: the ResizeObserver's redraw.
      let resized = (): void => {}
      vi.stubGlobal(
         "ResizeObserver",
         class {
            constructor(cb: () => void) {
               resized = cb
            }
            observe(): void {}
            disconnect(): void {}
         },
      )
      const e = foldEditor()
      document.body.append(e.el)
      try {
         const seen: string[] = []
         e.onDraw(() => seen.push(`draw ${e.drawnRows().join("-")}`))
         e.onPlace((top) => seen.push(`place ${top}`))
         e.load(bigDoc(200))
         e.expandAll()
         expect(seen).toEqual([]) // no height: nothing drawn
         Object.defineProperty(e.box, "clientHeight", { configurable: true, get: () => 200 })
         e.box.style.lineHeight = "20px"
         resized()
         expect(seen).toEqual(["place 0", "draw 0-59"])
      } finally {
         vi.unstubAllGlobals()
         e.dispose()
         e.el.remove()
      }
   })

   it("setMarks marks the drawn ⋯ hint of the fold hiding a line, its outermost; none for a line shown or a hint not drawn", () => {
      ed.expandAll()
      arrow(5).click() // lines 5–8 hidden by the fold of line 4
      expect(markedHint(6)).toBe(hint(5))
      expect(markedHint(8)).toBe(hint(5))
      expect(markedHint(4)).toBeNull() // the folded line itself shows
      expect(markedHint(2)).toBeNull()
      expect(markedHint(-1)).toBeNull()
      expect(markedHint(999)).toBeNull()
      // Folds inside folds: the outermost's hint, the one drawn.
      ed.load(DOC)
      expect(markedHint(32)).toBe(hint(31))
      arrow(30).click() // "feeds:" folded over feed 0's fold
      expect(markedHint(32)).toBe(hint(30))
      // A hint redrawn is the new element.
      const was = markedHint(32)
      ed.box.scrollTop = 0
      ed.expandAll()
      ed.collapseAll()
      expect(markedHint(32)).not.toBe(was)
      expect(markedHint(32)).toBe(hint(30))
      // Only the rows in view and 50 around them are drawn: feed i is row 5 + i, its line 5 + 7i.
      sized(200)
      ed.load(bigDoc(200))
      const feed = (i: number): number => 5 + 7 * i
      expect(markedHint(feed(1) + 1)).toBe(hint(feed(1) + 1))
      expect(hint(feed(150) + 1)).toBeNull()
      expect(markedHint(feed(150) + 1)).toBeNull()
   })

   it("geometry, caretBox and posAt by the geometry where nothing is laid out (jsdom)", () => {
      sized(400)
      ed.expandAll()
      expect(ed.geometry()).toEqual({ lh: 20, padTop: 4, padLeft: 6, cw: 8 })
      // The caret at column 6 of line 12 ("      # Output"), row 12 with nothing folded.
      caret(rowStart(12) + 6)
      ed.box.scrollTop = 30
      ed.box.scrollLeft = 5
      ed.box.dispatchEvent(new Event("scroll"))
      expect(ed.caretBox()).toEqual({ x: 6 + 6 * 8 - 5, y: 4 + 12 * 20 - 30, h: 20 })
      // A client point: the box's client area is at 0, 0 in jsdom.
      const at = (row: number, col: number): [number, number] => [6 + col * 8 - 5, 4 + row * 20 + 10 - 30]
      expect(ed.posAt(...at(12, 8.5))).toBe(lineStart(12) + 8)
      expect(ed.posAt(...at(12, 0.2))).toBe(lineStart(12))
      // Line 3 is "version: 1": right of its end by less than half a character, its end; more, null.
      expect(ed.posAt(...at(3, 10.4))).toBe(lineStart(3) + 10)
      expect(ed.posAt(...at(3, 10.6))).toBeNull()
      // Left of the box (the margin) and above or below its client area.
      expect(ed.posAt(-3, 50)).toBeNull()
      expect(ed.posAt(50, -3)).toBeNull()
      expect(ed.posAt(50, 400)).toBeNull()
      // Below the last line.
      ed.load("a: 1\nb: 2")
      expect(ed.posAt(6 + 8 * 0.5, 4 + 20 * 1.5)).toBe(lineStart(1, "a: 1\nb: 2"))
      expect(ed.posAt(6 + 8 * 0.5, 4 + 20 * 2.5)).toBeNull()
      // Through folds: the row's line.
      ed.load(DOC)
      const r = ENTRY_ROWS.indexOf(35)
      expect(ed.posAt(6 + 8 * 4.5, 4 + 20 * r + 10)).toBe(lineStart(35) + 4)
   })

   it("onChange after each document change, onCaret after the selection may have moved, onComposition around one", () => {
      const log: string[] = []
      ed.onChange(() => log.push("change"))
      ed.onCaret(() => log.push("caret"))
      ed.onComposition((on) => log.push(on ? "composing" : "composed"))
      const take = (): string[] => log.splice(0)
      caret(rowEnd(3))
      typeText(ed.box, "x")
      expect(take()).toEqual(["change", "caret"])
      ctrl("z")
      expect(take()).toEqual(["change", "caret"])
      ctrl("z", { shiftKey: true })
      expect(take()).toEqual(["change", "caret"])
      compose(ed.box, "漢字")
      expect(take()).toEqual(["composing", "change", "caret", "composed"])
      // The selection moved by a key, a pointer or a selection: a caret event, no change.
      ed.box.dispatchEvent(new KeyboardEvent("keyup", { bubbles: true, key: "ArrowLeft" }))
      ed.box.dispatchEvent(new Event("pointerup", { bubbles: true }))
      ed.box.dispatchEvent(new Event("select", { bubbles: true }))
      expect(take()).toEqual(["caret", "caret", "caret"])
      // A fold moves the selection's box offsets.
      arrow(31).click()
      expect(take()).toEqual(["caret"])
      // A refused input changes nothing.
      ed.load(DOC)
      take()
      const back = rowStart(17) + 2
      caret(back)
      input(ed.box, rowEnd(16) - 1, back, "", "deleteWordBackward")
      expect(take()).toEqual(["caret"])
      expect(ed.text()).toBe(DOC)
      // A replace and a load: each draws (onPlace, then onDraw) before its onChange.
      ed.onDraw(() => log.push("draw"))
      ed.onPlace(() => log.push("place"))
      ed.replace(0, 1, "%")
      expect(take()).toEqual(["place", "draw", "change", "caret"])
      ed.load(DOC)
      expect(take()).toEqual(["place", "draw", "change", "caret"])
   })

   it("an unsubscribe drops its listener, dispose every one; a listener that throws stops neither the editor nor the others", () => {
      const log: string[] = []
      const offs = [
         ed.onChange(() => log.push("change")),
         ed.onCaret(() => log.push("caret")),
         ed.onDraw(() => log.push("draw")),
         ed.onPlace(() => log.push("place")),
         ed.onComposition(() => log.push("composition")),
      ]
      offs.forEach((off) => off())
      caret(rowEnd(3))
      typeText(ed.box, "x")
      compose(ed.box, "k")
      ed.box.dispatchEvent(new Event("scroll"))
      expect(log).toEqual([])
      // A listener's error is reported (reportError), not thrown through the editor.
      const errors: unknown[] = []
      const report = (e: ErrorEvent): void => {
         e.preventDefault()
         errors.push(e.error)
      }
      window.addEventListener("error", report)
      try {
         ed.onChange(() => {
            throw new Error("boom")
         })
         ed.onChange(() => log.push("change"))
         typeText(ed.box, "y")
         expect(ed.text()).toBe(DOC.replace("version: 1", "version: 1xky"))
         expect(log).toEqual(["change"])
         inv()
         expect(errors.map((e) => (e as Error).message)).toEqual(["boom"])
      } finally {
         window.removeEventListener("error", report)
      }
      // Disposed: no listener is called any more, and no line is followed.
      ed.onCaret(() => log.push("caret"))
      const at = ed.track(4)
      ed.dispose()
      expect(at.line()).toBe(-1)
      log.length = 0
      typeText(ed.box, "z")
      expect(at.line()).toBe(-1)
      ed.load(DOC)
      expect(log).toEqual([])
   })
})

// D215: the scope, one section of the document shown alone in the box.
describe("the scope", () => {
   // The box under a scope: the projection of the span read as a document, by the folds of its lines.
   const sinv = (): void => {
      const s = ed.scope()!
      const last = s.line + ed.text().slice(s.from, s.to).split("\n").length - 1
      const folds = ed
         .folded()
         .map((l) => l - 1)
         .filter((l) => s.line <= l && l <= last)
      expect(ed.box.value).toBe(
         naiveProjection(
            ed.text().slice(s.from, s.to),
            folds.map((l) => l - s.line),
         ),
      )
   }
   // The feed with id 0, lines 30–34, as the box shows it entered: no line break after its last line.
   const FEED0_BOX = lines.slice(30, 35).join("\n")
   const FEED0_END = lineStart(34) + lines[34].length
   // The folds outside the feeds: section (1-based), which no operation on it moves.
   const OUTSIDE = ENTRY_FOLDS.filter((l) => l < 29).map((l) => l + 1)
   const listen = (): string[] => {
      const log: string[] = []
      ed.onChange(() => log.push("change"))
      ed.onScope(() => log.push("scope"))
      ed.onCaret(() => log.push("caret"))
      return log
   }

   it("enter shows one section and leave the whole document, the selection kept", () => {
      const log = listen()
      ed.box.scrollTop = 40
      ed.box.scrollLeft = 7
      ed.enter(30)
      expect(ed.box.value).toBe(FEED0_BOX)
      expect(nums()).toEqual(["31", "32", "33", "34", "35"])
      expect(ed.scope()).toEqual({ from: lineStart(30), to: FEED0_END, line: 30 })
      expect(ed.regionEnd(30)).toBe(34)
      expect([ed.box.selectionStart, ed.box.selectionEnd]).toEqual([0, 0])
      expect([ed.box.scrollTop, ed.box.scrollLeft]).toEqual([0, 0])
      expect(log.splice(0)).toEqual(["scope", "caret"])
      expect(ed.text()).toBe(DOC)
      sinv()
      const t = ed.box.value.indexOf("id: 0")
      ed.box.setSelectionRange(t, t + 5)
      const at = toDoc(t)
      ed.leave()
      expect(ed.scope()).toBeNull()
      expect(log.splice(0)).toEqual(["scope", "caret"])
      expect(selected()).toBe("id: 0")
      expect(toDoc(ed.box.selectionStart)).toBe(at)
      // The entered line, which its entry unfolded, folds again: every fold is as it was.
      expect(ed.folded()).toEqual(ENTRY_FOLDS.map((l) => l + 1))
      inv()
      // Nothing to leave, a line out of range: nothing happens.
      ed.leave()
      ed.enter(99)
      expect(ed.scope()).toBeNull()
      expect(log).toEqual([])
   })

   it("leave keeps the selection, collapsing an end a fold hides, and puts the head on top", () => {
      sized(200)
      ed.enter(36)
      let t = ed.box.value.indexOf("id: 12")
      ed.box.setSelectionRange(t, t + 6)
      ed.box.scrollLeft = 9
      ed.leave()
      inv()
      expect(selected()).toBe("id: 12")
      // The head's row (18 with the entries folded) on top of the view; the sideways scroll kept.
      expect(ed.el.querySelector<HTMLElement>('.srr-config-row[data-line="37"]')!.dataset.row).toBe("18")
      expect(ed.box.scrollTop).toBe(4 + 18 * 20)
      expect(ed.box.scrollLeft).toBe(9)
      // A fold outside the section that holds it (feeds:, folded with every region) hides the
      // selection at the root: its ends collapse to the end of the fold's first line, whose row,
      // now holding the head, goes on top.
      ed.collapseAll()
      ed.enter(36)
      t = ed.box.value.indexOf("b.example.com")
      ed.box.setSelectionRange(t, t + 13)
      ed.leave()
      inv()
      expect(selected()).toBe("")
      expect(toDoc(ed.box.selectionStart)).toBe(lineStart(29) + "feeds:".length)
      expect(ed.el.querySelector<HTMLElement>('.srr-config-row[data-line="30"]')!.dataset.row).toBe("9")
      expect(ed.box.scrollTop).toBe(4 + 9 * 20)
   })

   // Leaving folds again the head line its entry unfolded (D215): the view returns as it
   // was, and a selection end the fold hides collapses as folding does.
   it("enter then leave gives the root back as it was, the entered entry folded again", () => {
      const root = ed.box.value
      ed.enter(30)
      ed.leave()
      expect(ed.box.value).toBe(root)
      // Through a parent entered from the entry, as Escape climbs: the entry folds again when its
      // scope goes, the parent (open at the root) stays open.
      ed.enter(30)
      ed.enter(29)
      expect(ed.box.value).toBe(["feeds:", "  - id: 0", lines[35], "  - id: 12", "  - title: Gamma", ""].join("\n"))
      ed.leave()
      expect(ed.box.value).toBe(root)
      // A selection inside the entry collapses to the end of its first line.
      ed.enter(30)
      const t = ed.box.value.indexOf("Alpha")
      ed.box.setSelectionRange(t, t + 5)
      ed.leave()
      expect(ed.box.value).toBe(root)
      expect(selected()).toBe("")
      expect(toDoc(ed.box.selectionStart)).toBe(lineStart(30) + lines[30].length)
      inv()
   })

   // An edit in the entry itself keeps it open on leaving, as one a level deeper does (D209's touched
   // rule opens the fold holding it), and so does its undo: only an entry looked at folds again
   // (D215).
   it("leave after an edit in the section keeps the entry open, its undo included", () => {
      const root = ed.box.value
      ed.enter(30)
      const t = ed.box.value.indexOf("Alpha")
      caret(t + 5)
      typeText(ed.box, "x")
      ed.leave()
      expect(ed.folded()).not.toContain(31)
      expect(ed.box.value).toContain("    title: Alphax\n")
      inv()
      // Entered again, the edit undone inside it: still a change, so still open.
      ed.enter(30)
      key(ed.box, { key: "z", code: "KeyZ", ctrlKey: true })
      expect(ed.text()).toBe(DOC)
      expect(ed.scope()?.line).toBe(30)
      ed.leave()
      expect(ed.folded()).not.toContain(31)
      // Loaded again, every entry folded, and entered with no change: it folds again as it went.
      ed.load(DOC)
      expect(ed.box.value).toBe(root)
      ed.enter(30)
      ed.leave()
      expect(ed.box.value).toBe(root)
      inv()
   })

   it("Enter at a section's last line keeps the new line in view", () => {
      ed.enter(30)
      caret(ed.box.value.length)
      typeText(ed.box, "\n")
      typeText(ed.box, "x")
      expect(ed.box.value.endsWith("\nx")).toBe(true)
      expect(ed.box.value).toBe(FEED0_BOX + "\nx")
      expect(ed.text()).toBe(DOC.slice(0, FEED0_END) + "\nx" + DOC.slice(FEED0_END))
      expect(ed.scope()!.to).toBe(FEED0_END + 2)
      sinv()
   })

   it("select all and Delete in a section removes the span alone", () => {
      ed.enter(30)
      const { from, to } = ed.scope()!
      selectAll(ed.box)
      expect(del(ed.box)).toBe(true)
      expect(ed.text()).toBe(DOC.slice(0, from) + DOC.slice(to))
      expect(ed.box.value).toBe("")
      expect(ed.scope()).toEqual({ from, to: from, line: 30 })
      expect(ctrl("z")).toBe(false)
      expect(ed.text()).toBe(DOC)
      expect(ed.box.value).toBe(FEED0_BOX)
      sinv()
      // A section whose last line a fold hides: the whole box is still the whole span.
      ed.enter(29)
      ed.collapseAll()
      const s = ed.scope()!
      selectAll(ed.box)
      del(ed.box)
      expect(ed.text()).toBe(DOC.slice(0, s.from) + DOC.slice(s.to))
      expect(ctrl("z")).toBe(false)
      expect(ed.text()).toBe(DOC)
   })

   it("Backspace at a section's start and Delete at its end change nothing", () => {
      ed.enter(30)
      caret(0)
      expect(backspace(ed.box)).toBe(false)
      caret(ed.box.value.length)
      expect(del(ed.box)).toBe(false)
      expect(ed.text()).toBe(DOC)
      expect(ed.box.value).toBe(FEED0_BOX)
      // A section whose last line a fold hides ends on an end row, as the document does: a
      // Backspace there opens the fold and deletes nothing.
      ed.enter(29)
      ed.collapseAll()
      caret(ed.box.value.length)
      expect(backspace(ed.box)).toBe(false)
      expect(ed.text()).toBe(DOC)
      expect(ed.folded()).not.toContain(40)
      sinv()
   })

   it("an undo of a change outside the section leaves it", () => {
      caret(rowEnd(3))
      typeText(ed.box, "9")
      ed.enter(30)
      const log = listen()
      expect(ctrl("z")).toBe(false)
      expect(ed.text()).toBe(DOC)
      expect(ed.scope()).toBeNull()
      expect(log).toEqual(["change", "scope", "caret"])
      expect(ed.box.value).toContain("\nversion: 1\n")
      inv()
   })

   it("an anchor outside the section leaves it first", () => {
      const inside = ed.anchor(32)
      const go = ed.anchor(39)
      ed.enter(30)
      const log = listen()
      inside(true)
      expect(ed.scope()).not.toBeNull()
      expect(selected()).toBe("    title: Alpha")
      expect(log.splice(0)).toEqual(["caret"])
      go(true)
      expect(ed.scope()).toBeNull()
      expect(selected()).toBe("    url: https://b.example.com/rss")
      expect(log).toEqual(["scope", "caret"])
      inv()
   })

   it("Expand all and Collapse all act within the section", () => {
      ed.enter(29)
      expect(ed.folded()).toEqual([...OUTSIDE, 31, 37, 40])
      ed.expandAll()
      expect(ed.folded()).toEqual(OUTSIDE)
      expect(ed.box.value).toBe(lines.slice(29, 41).join("\n"))
      sinv()
      ed.collapseAll()
      // Every region but the head's.
      expect(ed.folded()).toEqual([...OUTSIDE, 31, 37, 40])
      expect(ed.box.value).toBe(["feeds:", "  - id: 0", lines[35], "  - id: 12", "  - title: Gamma", ""].join("\n"))
      expect(nums()).toEqual(["30", "31", "36", "37", "40"])
      sinv()
      // A line the scope hides has no hint: no fold hides it.
      expect(markedHint(40)!.textContent).toBe("⋯")
      expect(markedHint(41)).toBeNull()
      expect(markedHint(0)).toBeNull()
      ed.leave()
      expect(ed.folded()).toEqual([...OUTSIDE, 31, 37, 40])
      inv()
   })

   it("select(from, to) selects document offsets", () => {
      const log = listen()
      const alpha = DOC.indexOf("Alpha")
      ed.select(alpha, alpha + 5)
      expect(selected()).toBe(ed.text().slice(alpha, alpha + 5))
      expect(ed.folded()).not.toContain(31)
      expect(log.splice(0)).toEqual(["caret"])
      inv()
      // At a scope, a range inside stays in it; one with an end outside leaves first.
      ed.enter(36)
      log.length = 0
      const b = DOC.indexOf("b.example.com")
      ed.select(b, b + 13)
      expect(ed.scope()).not.toBeNull()
      expect(selected()).toBe("b.example.com")
      expect(log.splice(0)).toEqual(["caret"])
      ed.select(alpha, alpha + 5)
      expect(ed.scope()).toBeNull()
      expect(selected()).toBe("Alpha")
      expect(log).toEqual(["scope", "caret"])
      inv()
   })

   it("onScope order: after the change that drops the scope, before its onCaret", () => {
      const log = listen()
      caret(rowEnd(3))
      typeText(ed.box, "9")
      ed.enter(30)
      expect(log.splice(0)).toEqual(["change", "caret", "scope", "caret"])
      // An edit inside keeps it.
      caret(2)
      typeText(ed.box, "q")
      expect(log.splice(0)).toEqual(["change", "caret"])
      ctrl("z")
      expect(ed.scope()).not.toBeNull()
      expect(log.splice(0)).toEqual(["change", "caret"])
      // An undo, a redo, a replace or a load that drops it.
      ctrl("z")
      expect(ed.scope()).toBeNull()
      expect(log.splice(0)).toEqual(["change", "scope", "caret"])
      ed.enter(30)
      log.length = 0
      ctrl("z", { shiftKey: true })
      expect(ed.scope()).toBeNull()
      expect(log.splice(0)).toEqual(["change", "scope", "caret"])
      ed.enter(30)
      log.length = 0
      ed.replace(0, 1, "%")
      expect(ed.scope()).toBeNull()
      expect(log.splice(0)).toEqual(["change", "scope", "caret"])
      ed.enter(30)
      log.length = 0
      ed.load(DOC)
      expect(ed.scope()).toBeNull()
      expect(log.splice(0)).toEqual(["change", "scope", "caret"])
   })

   it("enter, leave and select do nothing during a composition", () => {
      const start = (): boolean => ed.box.dispatchEvent(new CompositionEvent("compositionstart", { bubbles: true }))
      const end = (): boolean => ed.box.dispatchEvent(new CompositionEvent("compositionend", { bubbles: true }))
      start()
      ed.enter(30)
      expect(ed.scope()).toBeNull()
      end()
      ed.enter(30)
      start()
      ed.leave()
      ed.select(0, 3)
      expect(ed.scope()).not.toBeNull()
      expect([ed.box.selectionStart, ed.box.selectionEnd]).toEqual([0, 0])
      end()
      expect(ed.box.value).toBe(FEED0_BOX)
   })
})
