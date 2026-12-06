// manage/config-value-box.test.ts — the configuration editor's value box (D214): F2 or the
// ✎ on the caret's line opens a dialog holding a text value raw, titled with its path in words (a list
// item by its schema node's `label` members); Done writes the value back through the scalar codec as one
// undo step, Cancel and Escape write nothing, nor does an unchanged value; a prose node wraps and is
// written folded; a node holding YAML (a transform's spec) opens a nested folding editor, colored over
// that YAML's schema, with its own documentation cards (an Escape on one is the card's alone) and its own
// box. jsdom lays nothing out: the ✎'s place on screen and the box over a folded block in the real
// Settings page are config-box.e2e.test.ts's.
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest"

import { closeDialog } from "../dialog"
import { foldEditor, type FoldEditor } from "./config-editor"
import { paintLayer, type Paint } from "./config-paint"
import { readScalar } from "./config-scalar"
import { nodeAt } from "./config-schema"
import { valueBox } from "./config-value-box"
import { shimDialog } from "../testkit/dialog"
import { SCHEMA, STEPS } from "../testkit/config-schema"

const TEXT = [
   "version: 1", // 0
   "transforms:", // 1
   "  deals: |", // 2
   "    use: rewrite",
   "    prompt: |", // 4
   "      Read the post.",
   "      List the offers.",
   "    fields:",
   "      product: text",
   "    template: |", // 9
   "      <p>{{.product}}</p>",
   "relevance_profile: I read about AI.", // 11
   "categories:", // 12
   "  - id: 3",
   "    path: AI/Agents",
   "    description: Agents that act.", // 15
   "feeds:", // 16
   "  - id: 0", // 17
   "    title: Alpha",
   "    url: https://a.example.com/feed",
   "    pipe:", // 20
   "    - '#strip'",
   "    - '#readability source=content'", // 22
   "  # a note", // 23
   "  - id: 12", // 24
   "    title: Foo", // 25
   "    url: https://b.example.com/rss",
   "  - title: Gamma", // 27
   "    url: https://g.example.com/rss # where",
   "",
].join("\n")

let ed: FoldEditor
let paint: Paint
let box: { dispose(): void }
let changes: number
// The highlights the paints fill (the outer editor's and a nested one's): a stand-in for the CSS Custom
// Highlight API, which jsdom lacks, as config-paint.test.ts stands one in.
class FakeHighlight extends Set<AbstractRange> {
   priority = 0
}
let registry: Map<string, FakeHighlight>

beforeAll(() => shimDialog())
beforeEach(() => {
   registry = new Map()
   vi.stubGlobal("Highlight", FakeHighlight)
   vi.stubGlobal("CSS", { highlights: registry })
   ed = foldEditor()
   ed.load(TEXT)
   document.body.append(ed.el)
   paint = paintLayer(ed, SCHEMA)
   box = valueBox(ed, paint, SCHEMA, STEPS)
   ed.expandAll()
   changes = 0
   ed.onChange(() => changes++)
})
afterEach(() => {
   for (const d of [...document.querySelectorAll("dialog")].reverse()) closeDialog(d)
   box.dispose()
   paint.dispose()
   ed.dispose()
   document.body.replaceChildren()
   vi.unstubAllGlobals()
})

// A paint row's colored runs, in order: [kind, text] each, from the ranges of the kinds' highlights
// (srr-syn-<kind>) that lie in it.
const runs = (row: HTMLElement): [string, string][] => {
   const out: [number, string, string][] = []
   for (const [name, hl] of registry)
      for (const r of hl) {
         if (!name.startsWith("srr-syn-") || !row.contains(r.startContainer)) continue
         const before = document.createRange()
         before.setStart(row, 0)
         before.setEnd(r.startContainer, r.startOffset)
         const text = (r.startContainer as Text).data.slice(r.startOffset, r.endOffset)
         out.push([before.toString().length, name.slice(8), text])
      }
   return out.sort((p, q) => p[0] - q[0]).map(([, k, t]) => [k, t])
}

const lineStart = (t: string, l: number): number => t.split("\n").slice(0, l).join("\n").length + (l > 0 ? 1 : 0)
// The caret at column col of 0-based line l, the box showing every line (box offsets are the document's).
const caretAt = (l: number, col = 0, e: FoldEditor = ed): void => {
   const p = lineStart(e.text(), l) + col
   e.box.focus()
   e.box.setSelectionRange(p, p)
   e.box.dispatchEvent(new Event("select"))
}
const key = (el: HTMLElement, init: KeyboardEventInit): boolean =>
   el.dispatchEvent(new KeyboardEvent("keydown", { bubbles: true, cancelable: true, ...init }))
const f2 = (e: FoldEditor = ed): boolean => key(e.box, { key: "F2", code: "F2" })
const boxes = (): HTMLDialogElement[] => [...document.querySelectorAll<HTMLDialogElement>("dialog.srr-config-box")]
const top = (): HTMLDialogElement => {
   const all = boxes()
   expect(all.length).toBeGreaterThan(0)
   return all[all.length - 1]
}
const area = (d = top()) => d.querySelector<HTMLTextAreaElement>("textarea.srr-config-box-text")!
const button = (label: string, d = top()) =>
   [...d.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent === label)!
const setValue = (v: string, d = top()): void => {
   const ta = area(d)
   ta.value = v
   ta.dispatchEvent(new Event("input", { bubbles: true }))
}
const undo = (): boolean => key(ed.box, { key: "z", code: "KeyZ", ctrlKey: true })
const pen = () => ed.overlay.querySelector<HTMLElement>(".srr-config-pen-line")!

describe("opening", () => {
   it("F2 on a title opens a box titled with its path, holding the raw value", () => {
      caretAt(25, 6)
      expect(f2()).toBe(false) // claimed
      const d = top()
      expect(d.open).toBe(true)
      expect(d.matches("dialog.srr-mdlg.srr-config-box")).toBe(true)
      expect(d.getAttribute("aria-label")).toBe("feeds › 12 Foo › title")
      expect(d.querySelector("h3")!.textContent).toBe("feeds › 12 Foo › title")
      expect(area(d).value).toBe("Foo")
      expect(document.activeElement).toBe(area(d))
   })

   it("opens the value anywhere on its line, its key included, and the raw text of a quoted one", () => {
      ed.replace(lineStart(TEXT, 18) + 11, lineStart(TEXT, 18) + 16, `"Al\\"pha\\u00e9 \\U0001F525"`)
      caretAt(18, 2)
      f2()
      expect(area().value).toBe('Al"phaé 🔥')
   })

   it("F2 on a key that opens a collection, a comment, a number or a blank line opens nothing", () => {
      for (const [l, col] of [
         [16, 2], // feeds:
         [20, 6], // pipe:
         [23, 4], // # a note
         [24, 9], // - id: 12
         [0, 9], // version: 1
         [29, 0], // the empty last line
      ]) {
         caretAt(l, col)
         f2()
         expect(boxes(), `line ${l}`).toEqual([])
      }
   })

   it("names a list item by its label members, new without the first, else by its 1-based index", () => {
      const title = (l: number, col: number): string => {
         caretAt(l, col)
         f2()
         const t = top().getAttribute("aria-label")!
         closeDialog(top())
         return t
      }
      expect(title(18, 10)).toBe("feeds › 0 Alpha › title")
      expect(title(22, 8)).toBe("feeds › 0 Alpha › pipe › 2")
      expect(title(28, 10)).toBe("feeds › new Gamma › url")
      expect(title(15, 20)).toBe("categories › 3 AI/Agents › description")
      expect(title(11, 25)).toBe("relevance_profile")
   })

   it("opens nothing while the box is read-only", () => {
      ed.setReadOnly(true)
      caretAt(25, 6)
      f2()
      expect(boxes()).toEqual([])
   })
})

describe("writing back", () => {
   it("Done writes the value back as one undo step", () => {
      caretAt(25, 6)
      f2()
      setValue("Foo 🔥 bar")
      button("Done").click()
      expect(boxes()).toEqual([])
      expect(ed.text()).toBe(TEXT.replace("    title: Foo\n", "    title: Foo 🔥 bar\n"))
      expect(changes).toBe(1)
      expect(document.activeElement).toBe(ed.box)
      undo()
      expect(ed.text()).toBe(TEXT)
   })

   it("Ctrl+Enter and Cmd+Enter are Done", () => {
      for (const mod of [{ ctrlKey: true }, { metaKey: true }]) {
         caretAt(25, 6)
         f2()
         setValue("Bar")
         expect(key(area(), { key: "Enter", code: "Enter", ...mod })).toBe(false)
         expect(boxes()).toEqual([])
         expect(ed.text()).toContain("    title: Bar\n")
         undo()
      }
      expect(ed.text()).toBe(TEXT)
   })

   it("Escape and Cancel change nothing", () => {
      caretAt(25, 6)
      f2()
      setValue("Bar")
      key(area(), { key: "Escape", code: "Escape" })
      expect(boxes()).toEqual([])
      caretAt(25, 6)
      f2()
      setValue("Bar")
      button("Cancel").click()
      expect(boxes()).toEqual([])
      expect(ed.text()).toBe(TEXT)
      expect(changes).toBe(0)
   })

   it("writes nothing for an unchanged value", () => {
      caretAt(28, 6)
      f2()
      expect(area().value).toBe("https://g.example.com/rss")
      button("Done").click()
      expect(boxes()).toEqual([])
      expect(changes).toBe(0)
      expect(ed.text()).toBe(TEXT)
   })

   it("writes in the style the value needs, keeping the line's comment", () => {
      caretAt(28, 6)
      f2()
      setValue("two\nlines")
      button("Done").click()
      expect(ed.text()).toContain("  - title: Gamma\n    url: |- # where\n      two\n      lines\n")
      expect(readScalar(ed.text(), lineStart(ed.text(), 28))?.value).toBe("two\nlines")
      caretAt(21, 6)
      f2()
      expect(area().value).toBe("#strip")
      setValue("#strip max=30")
      button("Done").click()
      expect(ed.text()).toContain("    - '#strip max=30'\n")
   })

   it("wraps a prose value and writes it folded, any other on one line", () => {
      const long = Array.from({ length: 30 }, (_, i) => ["agents", "that", "act", "on", "their", "own"][i % 6]).join(
         " ",
      )
      caretAt(15, 20)
      f2()
      expect(area().getAttribute("wrap")).toBe("soft")
      expect(area().classList.contains("srr-config-box-prose")).toBe(true)
      setValue(long)
      button("Done").click()
      const t = ed.text()
      expect(t).toContain("    description: >-\n      agents that act")
      for (const l of t.split("\n")) expect([...l].length).toBeLessThanOrEqual(100)
      expect(readScalar(t, lineStart(t, 15))?.value).toBe(long)
      caretAt(t.split("\n").indexOf("    title: Foo"), 6) // below the folded lines
      f2()
      expect(area().getAttribute("wrap")).toBe("off")
      expect(area().classList.contains("srr-config-box-prose")).toBe(false)
      setValue(long)
      button("Done").click()
      expect(ed.text()).toContain(`    title: ${long}\n`)
   })
})

describe("a value that would not read back", () => {
   it("is declined: the box stays open with a message, the document byte for byte as it was", () => {
      // A line whose leading whitespace holds a tab, valid after a plain value only.
      const doc = "k: x\n  \t# note\nz: end\n"
      ed.load(doc)
      caretAt(0, 3)
      f2()
      const d = top()
      const msg = d.querySelector<HTMLElement>(".srr-config-box-err")!
      expect(msg.textContent).toBe("")
      setValue("a\nb")
      button("Done").click()
      expect(boxes()).toEqual([d])
      expect(d.open).toBe(true)
      expect(msg.textContent).toBe("This value cannot be written here as typed. Edit it in the text instead.")
      expect(msg.getAttribute("role")).toBe("alert")
      expect(ed.text()).toBe(doc)
      expect(changes).toBe(1) // the load's
      // A value that reads back is written, and the box closes.
      setValue("fine")
      button("Done").click()
      expect(boxes()).toEqual([])
      expect(ed.text()).toBe("k: fine\n  \t# note\nz: end\n")
   })
})

// A carriage return in a value (a double-quoted "\r") would come back a line break from the field: the box
// shows it, says so and writes nothing, so no text changes that the operator did not change.
describe("a value holding a carriage return", () => {
   const CR =
      "This value holds a carriage return, which the box would write as a line break. Edit it in the text instead."

   it("opens read-only with the message, and Done writes nothing, edited or not", () => {
      const doc = 'k: "a\\rb"\nz: end\n'
      ed.load(doc)
      caretAt(0, 4)
      f2()
      const d = top()
      const msg = d.querySelector<HTMLElement>(".srr-config-box-err")!
      expect(msg.textContent).toBe(CR)
      expect(area(d).readOnly).toBe(true)
      button("Done").click()
      expect(boxes()).toEqual([d])
      // Even a field changed by a script writes nothing: an edit elsewhere in it would lose the "\r".
      setValue("a\nb!")
      button("Done").click()
      expect(boxes()).toEqual([d])
      expect(msg.textContent).toBe(CR)
      expect(ed.text()).toBe(doc)
      expect(changes).toBe(1) // the load's
      button("Cancel").click()
      expect(boxes()).toEqual([])
      expect(ed.text()).toBe(doc)
   })

   it("a spec holding one opens its nested editor read-only, and Done writes nothing", () => {
      const doc = 'transforms:\n  deals: "use: rewrite\\rprompt: x"\n'
      ed.load(doc)
      ed.expandAll()
      caretAt(1, 4)
      f2()
      const d = top()
      const ta = d.querySelector<HTMLTextAreaElement>(".srr-config-editor textarea.srr-config-text")!
      expect(ta.readOnly).toBe(true)
      expect(d.querySelector(".srr-config-box-err")!.textContent).toBe(CR)
      button("Done", d).click()
      expect(boxes()).toEqual([d])
      expect(ed.text()).toBe(doc)
      button("Cancel", d).click()
   })
})

describe("the ✎", () => {
   it("shows at the caret's line end only on a text value", () => {
      caretAt(25, 2)
      const p = pen()
      expect(p.hidden).toBe(false)
      // At the line's end: the hidden copy of the line's text, then the ✎, on the line's row.
      expect(p.querySelector(".srr-config-fold-text")!.textContent).toBe("    title: Foo")
      expect(p.querySelector(".srr-config-pen")!.textContent).toBe("✎")
      const { lh, padTop } = ed.geometry()
      expect(p.style.top).toBe(`${padTop + 25 * lh}px`)
      for (const [l, col] of [
         [16, 0],
         [23, 3],
         [24, 4],
         [0, 0],
      ]) {
         caretAt(l, col)
         expect(pen().hidden, `line ${l}`).toBe(true)
      }
      caretAt(5, 3) // inside the spec's block: the transform's value
      expect(pen().hidden).toBe(false)
      expect(pen().querySelector(".srr-config-fold-text")!.textContent).toBe("      Read the post.")
   })

   it("follows an edit and opens the box", () => {
      caretAt(16, 0)
      expect(pen().hidden).toBe(true)
      ed.replace(lineStart(TEXT, 16), lineStart(TEXT, 16), "watch:\n  ai: agents\n")
      caretAt(17, 8)
      expect(pen().hidden).toBe(false)
      const at = pen().querySelector<HTMLElement>(".srr-config-pen")!
      expect(at.dispatchEvent(new MouseEvent("mousedown", { bubbles: true, cancelable: true }))).toBe(false)
      at.click()
      expect(top().getAttribute("aria-label")).toBe("watch › ai")
      expect(area().value).toBe("agents")
   })

   it("hides while read-only and goes with dispose", () => {
      caretAt(25, 6)
      expect(pen().hidden).toBe(false)
      ed.setReadOnly(true)
      caretAt(25, 7)
      expect(pen().hidden).toBe(true)
      box.dispose()
      expect(ed.overlay.querySelector(".srr-config-pen-line")).toBeNull()
      ed.setReadOnly(false)
      caretAt(25, 6)
      f2()
      expect(boxes()).toEqual([])
   })
})

describe("a value holding YAML", () => {
   const nestedEd = (d = top()) => d.querySelector<HTMLTextAreaElement>(".srr-config-editor textarea.srr-config-text")!
   // The spec, as the nested editor opens it (no entry of it holds a block to fold).
   const SPEC = TEXT.split("\n")
      .slice(3, 11)
      .map((l) => l.slice(4) + "\n")
      .join("")
   // The nested editor's caret at 0-based line l, column col.
   const nestedCaret = (l: number, col: number, d = top()): HTMLTextAreaElement => {
      const ta = nestedEd(d)
      const p = lineStart(ta.value, l) + col
      ta.focus()
      ta.setSelectionRange(p, p)
      ta.dispatchEvent(new Event("select"))
      return ta
   }

   it("opens a nested editor colored over its schema, whose boxes write back level by level", () => {
      caretAt(2, 4)
      f2()
      const outer = top()
      expect(outer.getAttribute("aria-label")).toBe("transforms › deals")
      expect(area(outer)).toBeNull()
      const ta = nestedEd(outer)
      expect(ta).not.toBeNull()
      expect(ta.value).toBe(SPEC)
      expect(document.activeElement).toBe(ta)
      expect(ta.getAttribute("aria-label")).toBe("transforms › deals")
      // Colored over the spec's schema: its keys are keys, its block's indicator punctuation.
      const row = outer.querySelector<HTMLElement>('.srr-config-paint-row[data-line="2"]')!
      expect(runs(row)).toEqual([
         ["key", "prompt"],
         ["punct", ": "],
         ["punct", "|"],
      ])
      // F2 inside it opens the prompt's box, over it.
      nestedCaret(1, 3)
      f2Nested(ta)
      expect(boxes().length).toBe(2)
      const inner = top()
      expect(inner.getAttribute("aria-label")).toBe("transforms › deals › prompt")
      expect(area(inner).value).toBe("Read the post.\nList the offers.\n")
      expect(area(inner).getAttribute("wrap")).toBe("soft") // the prompt is prose
      setValue("Read the post.\nList every offer.\n", inner)
      button("Done", inner).click()
      // The nested editor holds the new prompt; the document does not yet.
      expect(boxes()).toEqual([outer])
      expect(ta.value).toContain("  List every offer.\n")
      expect(ed.text()).toBe(TEXT)
      expect(changes).toBe(0)
      button("Done", outer).click()
      expect(boxes()).toEqual([])
      expect(ed.text()).toBe(TEXT.replace("      List the offers.\n", "      List every offer.\n"))
      expect(changes).toBe(1)
      undo()
      expect(ed.text()).toBe(TEXT)
   })

   it("Ctrl+Enter in the nested editor is its Done; Escape there is its Cancel", () => {
      caretAt(3, 4)
      f2()
      const ta = nestedEd()
      key(ta, { key: "Escape", code: "Escape" })
      expect(boxes()).toEqual([])
      caretAt(3, 4)
      f2()
      nestedCaret(0, 5)
      expect(key(nestedEd(), { key: "Enter", code: "Enter", ctrlKey: true })).toBe(false)
      expect(boxes()).toEqual([])
      expect(changes).toBe(0)
      expect(ed.text()).toBe(TEXT)
   })

   it("the nested editor's description names its keys: F2 and Ctrl+Shift+Space, no suggestions", () => {
      caretAt(2, 4)
      f2()
      const ta = nestedEd()
      const desc = document.getElementById(ta.getAttribute("aria-describedby")!.split(" ")[0])!
      expect(desc.classList.contains("srr-config-desc")).toBe(true)
      expect(desc.textContent).toMatch(
         /folds it\. F2 edits the value at the cursor in a box; Ctrl\+Shift\+Space says what the field at the cursor does\.$/,
      )
      expect(desc.textContent).not.toContain("Ctrl+Space")
   })

   it("the nested editor shows a spec key's card; Escape on the card hides it alone, the box kept", () => {
      caretAt(2, 4)
      f2()
      const outer = top()
      const card = () => outer.querySelector<HTMLElement>(".srr-config-editor .srr-config-card")
      expect(card()).not.toBeNull()
      expect(card()!.hidden).toBe(true)
      // Ctrl+Shift+Space on the spec's prompt key: its card, from the spec's schema.
      const ta = nestedCaret(1, 3)
      expect(key(ta, { key: " ", code: "Space", ctrlKey: true, shiftKey: true })).toBe(false)
      expect(card()!.hidden).toBe(false)
      expect(card()!.querySelector(".srr-config-card-name")!.textContent).toBe("prompt")
      expect(card()!.querySelector(".srr-config-card-doc")!.textContent).toBe(
         nodeAt(SCHEMA, ["transforms", "deals", "prompt"])!.doc,
      )
      expect(ta.getAttribute("aria-describedby")!.split(" ")).toContain(card()!.id)
      // Escape dismisses the card and only the card: the box stays open, nothing written.
      expect(key(ta, { key: "Escape", code: "Escape" })).toBe(false)
      expect(card()!.hidden).toBe(true)
      expect(boxes()).toEqual([outer])
      expect(outer.open).toBe(true)
      // With no card, Escape is the box's Cancel, and the card goes with the nested editor.
      key(ta, { key: "Escape", code: "Escape" })
      expect(boxes()).toEqual([])
      expect(document.querySelector(".srr-config-card")).toBeNull()
      expect(ed.text()).toBe(TEXT)
   })

   it("a nested box's Cancel leaves the nested editor as it was", () => {
      caretAt(2, 4)
      f2()
      const outer = top()
      const ta = nestedEd(outer)
      const before = ta.value
      nestedCaret(1, 3)
      f2Nested(ta)
      setValue("x", top())
      button("Cancel").click()
      expect(boxes()).toEqual([outer])
      expect(nestedEd(outer).value).toBe(before)
   })
})

function f2Nested(ta: HTMLTextAreaElement): void {
   expect(key(ta, { key: "F2", code: "F2" })).toBe(false)
}
