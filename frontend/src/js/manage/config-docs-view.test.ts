// manage/config-docs-view.test.ts — the configuration editor's documentation card (D214), over the
// real folding editor, paint and suggestion popup in a real dialog (dialog.ts), with fake timers, as config.ts
// mounts them: resting the pointer 500 ms on a field's key shows its card (name, kind, doc, values), on a
// step its doc; moving off the word, a key pressed, a press, an edit or the pointer leaving the box hides it;
// Ctrl+Shift+Space shows the card at the caret, until the caret leaves the word; Escape on either card hides
// it and goes no further, and with none it reaches the dialog as before; the box's aria-describedby
// holds the card's id beside its description while it shows; an unknown key, a map's own key, a value, the
// margin, a folded line's ⋯ hint and the space past a line's end show none; beside the open popup, the
// highlighted offer's card (a field's or a step's; a value has none) follows the highlight. jsdom lays
// nothing out: the box's geometry is given (sized) so posAt reads the pointer by it, and the card's place is
// config-docs.e2e.test.ts's.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest"

import { closeDialog, openDialog } from "../dialog"
import { foldEditor, type FoldEditor } from "./config-editor"
import { docsView } from "./config-docs-view"
import { paintLayer, type Paint } from "./config-paint"
import { kindLabel, nodeAt } from "./config-schema"
import { suggestView } from "./config-suggest-view"
import { SCHEMA, STEPS } from "../testkit/config-schema"
import { shimDialog } from "../testkit/dialog"
import { key, paste, typeText } from "../testkit/textarea"

const LINES = [
   "version: 1",
   "recipes:",
   "  default:",
   "    pipe:",
   "      - '#strip'",
   "categories:",
   "  - id: 3",
   "    path: AI",
   "    tier: must",
   "feeds:",
   "  - id: 0",
   "    title: Alpha",
   "    url: https://a.example.com/rss",
   "    expire_days: 30",
   "    bogus: 1",
   "    pipe:",
   "    - '#strip max=30'",
   "",
]
const DOC = LINES.join("\n")

shimDialog()
let ed: FoldEditor
let paint: Paint
let suggestions: ReturnType<typeof suggestView>
let view: ReturnType<typeof docsView>
let dlg: HTMLDialogElement

// The box's geometry where nothing is laid out: rows 20 px from 4 px down, characters 8 px from 6 px in,
// the box's client area at the viewport's origin (config-editor.test.ts's sized).
function sized(): void {
   Object.defineProperty(ed.box, "clientHeight", { configurable: true, get: () => 400 })
   Object.defineProperty(ed.box, "clientWidth", { configurable: true, get: () => 300 })
   ed.box.style.lineHeight = "20px"
   ed.box.style.paddingTop = "4px"
   ed.box.style.paddingLeft = "6px"
   const probe = ed.el.querySelector<HTMLElement>(".srr-config-probe")!
   probe.getBoundingClientRect = () => ({ width: 64 * 8 }) as DOMRect
}

beforeEach(() => {
   vi.useFakeTimers()
   ed = foldEditor()
   ed.load(DOC)
   dlg = openDialog("srr-mdlg", [ed.el])
   sized()
   paint = paintLayer(ed, SCHEMA)
   suggestions = suggestView(ed, paint, SCHEMA, STEPS)
   view = docsView(ed, paint, SCHEMA, STEPS)
   suggestions.onHighlight(view.show)
   ed.expandAll()
   ed.focus()
})
afterEach(() => {
   suggestions.dispose()
   view.dispose()
   paint.dispose()
   ed.dispose()
   closeDialog(dlg)
   dlg.remove()
   vi.useRealTimers()
})

const card = () => ed.overlay.querySelector<HTMLElement>(".srr-config-card")
const shown = () => card() !== null && !card()!.hidden
const part = (cls: string) => card()!.querySelector(`.srr-config-card-${cls}`)?.textContent ?? null
const described = () => ed.box.getAttribute("aria-describedby")!.split(" ")
const desc = () => ed.el.querySelector(".srr-config-desc")!.id

// The viewport point over character `at` of the first `word` on line l (every line shown, none scrolled).
const over = (l: number, word: string, at = 0): [number, number] => {
   const c = LINES[l].indexOf(word)
   if (c < 0) throw new Error(`line ${l} has no "${word}"`)
   return [6 + (c + at + 0.5) * 8, 4 + l * 20 + 10]
}
const move = ([x, y]: [number, number], on: Element = ed.box): boolean =>
   on.dispatchEvent(new PointerEvent("pointermove", { bubbles: true, clientX: x, clientY: y, pointerType: "mouse" }))
// The pointer moved to p and left resting there for ms.
const rest = (p: [number, number], ms = 500): void => {
   move(p)
   vi.advanceTimersByTime(ms)
}
const press = (k: string, more: KeyboardEventInit = {}) => key(ed.box, { key: k, code: k, ...more })
const chord = () => key(ed.box, { key: " ", code: "Space", ctrlKey: true, shiftKey: true })
// The caret at offset c of line l, as a key moves it (the editor's keyup says it may have moved).
const caretAt = (l: number, c: number): void => {
   const o = LINES.slice(0, l).join("\n").length + (l > 0 ? 1 : 0) + c
   ed.box.setSelectionRange(o, o)
   ed.box.dispatchEvent(new KeyboardEvent("keyup", { bubbles: true, key: "ArrowRight" }))
}
const feedField = (k: string) => nodeAt(SCHEMA, ["feeds", 0, k])!

describe("hover", () => {
   it("resting 500 ms on a key shows its card: the name, the kind, the doc and the values", () => {
      expect(card()!.getAttribute("role")).toBe("tooltip")
      expect(card()!.parentElement).toBe(ed.overlay)
      expect(shown()).toBe(false)
      rest(over(8, "tier"), 499)
      expect(shown()).toBe(false)
      vi.advanceTimersByTime(1)
      expect(shown()).toBe(true)
      const tier = nodeAt(SCHEMA, ["categories", 0, "tier"])!
      expect(part("name")).toBe("tier")
      expect(part("kind")).toBe(kindLabel(tier))
      expect(part("doc")).toBe(tier.doc)
      expect(part("values")).toBe("Values: skip, maybe, read, must, none")
      expect(card()!.querySelector(".srr-config-card-values .srr-config-card-label")?.textContent).toBe("Values:")

      // Another key: its own card, with no values line where the member has none.
      rest(over(13, "expire_days"))
      expect(part("name")).toBe("expire_days")
      expect(part("kind")).toBe("whole number")
      expect(part("doc")).toBe(feedField("expire_days").doc)
      expect(part("values")).toBeNull()
   })

   it("a member's labelled lines, in order, each its label and value (D218)", () => {
      rest(over(13, "expire_days"))
      expect([...card()!.children].map((c) => c.className.replace("srr-config-card-", ""))).toEqual([
         "head",
         "doc",
         "default",
         "limits",
      ])
      expect(part("default")).toBe("Default: 0, kept forever")
      expect(part("limits")).toBe("Limits: 0–36500 days")
      expect(part("doc")).toBe("Days an article is kept. Lowering it deletes older ones.")
   })

   it("a step's Params and Example; Example in code (D218)", () => {
      rest(over(16, "#strip", 2))
      expect(part("params")).toBe("Params: select=<CSS selectors>, block=/regex/, max=25")
      expect(card()!.querySelector(".srr-config-card-example code")?.textContent).toBe("'#strip max=30'")
      expect(card()!.querySelector(".srr-config-card-example code")?.className).toBe("srr-config-card-code")
   })

   it("required shows beside the kind (D218)", () => {
      rest(over(11, "title"))
      expect(part("kind")).toBe("text, required")
      rest(over(8, "tier"))
      expect(part("kind")).toBe("text")
   })

   it("a card with no lines is today's (D218)", () => {
      rest(over(0, "version"))
      expect([...card()!.children].map((c) => c.className)).toEqual(["srr-config-card-head", "srr-config-card-doc"])
   })

   it("where it fits nowhere, the last lines go first (D218)", () => {
      ed.load("feeds:\n  - id: 0\n    expire_days: 30\n")
      ed.expandAll()
      const size = (h: number): void => {
         Object.defineProperty(ed.overlay, "clientWidth", { configurable: true, get: () => 300 })
         Object.defineProperty(ed.overlay, "clientHeight", { configurable: true, get: () => h })
         card()!.getBoundingClientRect = () => ({ width: 200, height: 20 * card()!.children.length }) as DOMRect
      }
      // Row 2 is at y 44: over it, nothing fits; under it, from y 64, 80 px need H 144, 60 px need 124.
      size(130)
      rest([6 + 4.5 * 8, 4 + 2 * 20 + 10])
      expect(shown()).toBe(true)
      expect(part("default")).not.toBeNull()
      expect(part("limits")).toBeNull()
      // Even head and doc (40 px) need 104.
      size(100)
      rest([6 + 4.5 * 8, 4 + 2 * 20 + 10], 0)
      move([6 + 4.5 * 8, 4 + 1 * 20 + 10])
      rest([6 + 4.5 * 8, 4 + 2 * 20 + 10])
      expect(shown()).toBe(false)
      expect(ed.box.getAttribute("aria-describedby") ?? "").not.toContain(card()!.id)
   })

   it("on a step, the step's doc", () => {
      rest(over(16, "#strip", 2))
      expect(shown()).toBe(true)
      expect(part("name")).toBe("#strip")
      expect(part("doc")).toBe(STEPS.find((d) => d.name === "#strip")!.doc)
      // The step's arguments are not the step.
      rest(over(16, "max=30"))
      expect(shown()).toBe(false)
   })

   it("moving off the word hides it; on the same word it stays", () => {
      rest(over(13, "expire_days"))
      expect(shown()).toBe(true)
      move(over(13, "expire_days", 8))
      expect(shown()).toBe(true)
      // Its value is not the word.
      move(over(13, "30"))
      expect(shown()).toBe(false)
      vi.advanceTimersByTime(1000)
      expect(shown()).toBe(false)
      // A rest cut short by a move to another word shows nothing until it rests there.
      move(over(11, "title"))
      vi.advanceTimersByTime(300)
      rest(over(12, "url"), 300)
      expect(shown()).toBe(false)
      vi.advanceTimersByTime(200)
      expect(part("name")).toBe("url")
      // The pointer leaving the box hides it.
      ed.box.dispatchEvent(new PointerEvent("pointerleave", { pointerType: "mouse" }))
      expect(shown()).toBe(false)
   })

   it("a key pressed, a press or an edit hides it, and cancels one coming", () => {
      rest(over(13, "expire_days"))
      expect(shown()).toBe(true)
      expect(press("ArrowDown")).toBe(true) // not claimed: the box's as ever
      expect(shown()).toBe(false)
      move(over(12, "url"))
      vi.advanceTimersByTime(300)
      press("a")
      vi.advanceTimersByTime(1000)
      expect(shown()).toBe(false)

      // Even a key the popup claims first: Ctrl+Space where nothing is offered.
      caretAt(11, LINES[11].length)
      rest(over(13, "expire_days"))
      expect(shown()).toBe(true)
      key(ed.box, { key: " ", code: "Space", ctrlKey: true })
      expect(shown()).toBe(false)

      rest(over(13, "expire_days"))
      expect(shown()).toBe(true)
      ed.box.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true, pointerType: "mouse" }))
      expect(shown()).toBe(false)

      rest(over(13, "expire_days"))
      expect(shown()).toBe(true)
      ed.replace(0, 0, "# a note\n")
      expect(shown()).toBe(false)
   })

   it("an unknown key, a map's own key, the margin, a ⋯ hint and past a line's end show nothing", () => {
      // A known key beside them shows.
      rest(over(13, "expire_days"))
      expect(shown()).toBe(true)
      rest(over(14, "bogus"), 1000)
      expect(shown()).toBe(false)
      // A recipe's name is the operator's, with no doc.
      rest(over(2, "default"), 1000)
      expect(shown()).toBe(false)
      // Right of "version: 1" by more than half a character.
      rest([6 + 11 * 8, 4 + 10], 1000)
      expect(shown()).toBe(false)
      // The margin, left of the box.
      move([-3, 4 + 10], ed.margin)
      vi.advanceTimersByTime(1000)
      expect(shown()).toBe(false)
      // A folded line's ⋯ hint, which takes the pointer itself.
      ed.collapseAll()
      const hint = ed.overlay.querySelector<HTMLElement>(".srr-config-fold-hint")!
      expect(hint).not.toBeNull()
      move([6 + 20 * 8, 4 + Number(hint.dataset.row) * 20 + 10], hint)
      vi.advanceTimersByTime(1000)
      expect(shown()).toBe(false)
   })

   it("the box's aria-describedby holds the card's id beside its description while it shows", () => {
      expect(described()).toEqual([desc()])
      rest(over(8, "tier"))
      expect(described()).toEqual([desc(), card()!.id])
      expect(card()!.id).toMatch(/^srr-config-card-\d+$/)
      move(over(8, "must"))
      expect(described()).toEqual([desc()])
   })
})

describe("Ctrl+Shift+Space", () => {
   it("shows the card of the field or step at the caret, at once, until the caret leaves the word", () => {
      caretAt(13, 6) // inside expire_days
      expect(chord()).toBe(false) // claimed
      expect(shown()).toBe(true)
      expect(part("name")).toBe("expire_days")
      expect(described()).toEqual([desc(), card()!.id])
      // The chord's own key-ups keep it; the caret still on the word keeps it.
      ed.box.dispatchEvent(new KeyboardEvent("keyup", { bubbles: true, key: " ", code: "Space" }))
      caretAt(13, 15) // the key's end, before its colon
      expect(shown()).toBe(true)
      caretAt(13, 17)
      expect(shown()).toBe(false)
      expect(described()).toEqual([desc()])

      // Right after a key, before its colon.
      caretAt(8, 8)
      chord()
      expect(part("name")).toBe("tier")
      // A step.
      caretAt(16, 9)
      chord()
      expect(part("name")).toBe("#strip")
      expect(part("doc")).toBe(STEPS.find((d) => d.name === "#strip")!.doc)
      // An edit hides it.
      ed.replace(0, 0, "\n")
      expect(shown()).toBe(false)
   })

   it("a list item's first key, after its dash, and a key inside a transform's spec (D214)", () => {
      // The item's first key, on its dash's line.
      caretAt(10, 5) // in "  - id: 0"
      chord()
      expect(part("name")).toBe("id")
      expect(part("doc")).toBe(feedField("id").doc)
      rest(over(10, "id", 1))
      expect(part("name")).toBe("id")
      // A transform's spec, read as YAML inside its block: its keys have the spec's cards.
      const spec = ["transforms:", "  deals: |", "    use: rewrite", "    prompt: |", "      Read the post.", ""]
      ed.load(spec.join("\n"))
      ed.expandAll()
      const at = spec.slice(0, 3).join("\n").length + 1 + "    pro".length
      ed.box.setSelectionRange(at, at)
      ed.box.dispatchEvent(new KeyboardEvent("keyup", { bubbles: true, key: "ArrowRight" }))
      expect(chord()).toBe(false)
      expect(part("name")).toBe("prompt")
      expect(part("doc")).toBe(nodeAt(SCHEMA, ["transforms", "deals", "prompt"])!.doc)
      expect(part("kind")).toBe("text, required")
      // The prompt's own text is not a key.
      const inText = spec.slice(0, 4).join("\n").length + 1 + "      Re".length
      ed.box.setSelectionRange(inText, inText)
      ed.box.dispatchEvent(new KeyboardEvent("keyup", { bubbles: true, key: "ArrowRight" }))
      chord()
      expect(shown()).toBe(false)
   })

   it("shows nothing on a value, an unknown key or a blank", () => {
      caretAt(13, 18) // in 30
      expect(chord()).toBe(false)
      expect(shown()).toBe(false)
      caretAt(14, 6) // in bogus
      chord()
      expect(shown()).toBe(false)
      caretAt(17, 0)
      chord()
      expect(shown()).toBe(false)
   })
})

describe("Escape", () => {
   it("on a hover or keyboard card hides it and goes no further; with none it is the page's", () => {
      // What reaches the box (after the editor's capture listeners), and whether it came prevented.
      const reached: boolean[] = []
      ed.box.addEventListener("keydown", (e) => reached.push(e.defaultPrevented))
      rest(over(13, "expire_days"))
      expect(shown()).toBe(true)
      expect(press("Escape")).toBe(false)
      expect(shown()).toBe(false)
      expect(dlg.open).toBe(true)
      caretAt(13, 6)
      chord()
      expect(shown()).toBe(true)
      expect(press("Escape")).toBe(false)
      expect(shown()).toBe(false)
      expect(dlg.open).toBe(true)
      expect(reached).toEqual([])
      // No card: Escape goes on unprevented, and the dialog takes it as before.
      press("Escape")
      expect(reached).toEqual([false])
      expect(dlg.open).toBe(false)
   })
})

describe("beside the popup", () => {
   const popup = () => ed.overlay.querySelector<HTMLElement>(".srr-config-suggest")!
   const activeLabel = () =>
      popup().querySelector('[aria-selected="true"] .srr-config-suggest-label')?.textContent ?? null

   it("the highlighted offer's card follows the highlight, and goes with the popup", () => {
      caretAt(11, LINES[11].length)
      typeText(ed.box, "\n    e")
      expect(popup().hidden).toBe(false)
      const first = activeLabel()!
      expect(shown()).toBe(true)
      expect(part("name")).toBe(first)
      expect(part("doc")).toBe(feedField(first).doc)
      expect(described()).toEqual([desc(), card()!.id])
      press("ArrowDown")
      const second = activeLabel()!
      expect(second).not.toBe(first)
      expect(part("name")).toBe(second)
      expect(part("doc")).toBe(feedField(second).doc)
      // Resting on a key while the popup shows leaves the offer's card.
      rest(over(8, "tier"), 1000)
      expect(part("name")).toBe(second)
      press("Escape")
      expect(popup().hidden).toBe(true)
      expect(shown()).toBe(false)
      expect(described()).toEqual([desc()])
      // The popup hid the overlay's other children while it showed, and gave them back.
      expect(card()!.hasAttribute("aria-hidden")).toBe(false)
   })

   it("typing that keeps the highlighted offer at the same place leaves its card as it is", () => {
      caretAt(16, LINES[16].length)
      typeText(ed.box, "\n    - #")
      expect(activeLabel()).toBe("#ai")
      const head = card()!.firstElementChild
      typeText(ed.box, "a")
      expect(activeLabel()).toBe("#ai")
      expect(part("name")).toBe("#ai")
      expect(card()!.firstElementChild).toBe(head)
   })

   it("a popup with no highlighted offer (a new name typed) shows no card, and the pointer rests on nothing", () => {
      // A new feed's tag, typed where the document's tags match: no offer is active.
      caretAt(16, LINES[16].length)
      paste(ed.box, "\n  - title: Beta\n    tag: english\n  - tag: ")
      typeText(ed.box, "e")
      expect(popup().hidden).toBe(false)
      expect(popup().querySelector('[aria-selected="true"]')).toBeNull()
      expect(shown()).toBe(false)
      rest(over(8, "tier"), 1000)
      expect(shown()).toBe(false)
      press("Escape")
      expect(popup().hidden).toBe(true)
      rest(over(8, "tier"))
      expect(part("name")).toBe("tier")
   })

   it("a step offer's card is the step's; a value offer has none", () => {
      caretAt(16, LINES[16].length)
      typeText(ed.box, "\n    - #")
      expect(activeLabel()).toBe("#ai")
      expect(part("name")).toBe("#ai")
      expect(part("doc")).toBe(STEPS.find((d) => d.name === "#ai")!.doc)

      press("Escape")
      caretAt(8, "    tier: ".length)
      key(ed.box, { key: " ", code: "Space", ctrlKey: true })
      expect(popup().hidden).toBe(false)
      expect(activeLabel()).toBe("skip")
      expect(shown()).toBe(false)
   })
})

describe("dispose", () => {
   it("takes the card, its id and its keys away", () => {
      rest(over(8, "tier"))
      expect(shown()).toBe(true)
      view.dispose()
      expect(card()).toBeNull()
      expect(described()).toEqual([desc()])
      caretAt(13, 6)
      expect(chord()).toBe(true)
      rest(over(13, "expire_days"))
      expect(card()).toBeNull()
   })
})
