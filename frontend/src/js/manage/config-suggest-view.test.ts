// manage/config-suggest-view.test.ts — the configuration editor's suggestion popup (D214),
// over the real folding editor and paint in a real dialog (dialog.ts): it opens on typing at a key, a
// value after `key: ` and a step's #, never on a paste or during a composition; ↑/↓ move the active
// option; Enter, Tab and a click accept with one replace, the caret where the offer puts it; Escape
// closes it and stays inside; Ctrl+Space opens it wherever there is something to offer; with it closed,
// Enter, Tab and Escape are left to the editor and the page. jsdom lays nothing out: the placement and
// the row limit are config-suggest.e2e.test.ts's.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest"

import { closeDialog, openDialog } from "../dialog"
import { foldEditor, type FoldEditor } from "./config-editor"
import { paintLayer, type Paint } from "./config-paint"
import type { Offer } from "./config-suggest"
import { suggestView } from "./config-suggest-view"
import { SCHEMA, STEPS } from "../testkit/config-schema"
import { shimDialog } from "../testkit/dialog"
import { backspace, compose, key, paste, typeText } from "../testkit/textarea"

const DOC = [
   "version: 1",
   "recipes:",
   "  default:",
   "    pipe:",
   "      - '#strip'",
   "categories:",
   "  - id: 3",
   "    path: AI",
   "    description: >-",
   "      Articles about AI.",
   "feeds:",
   "  - id: 0",
   "    title: Alpha",
   "    url: https://a.example.com/rss",
   "    tag: english",
   "    pipe:",
   "    - '#strip'",
   "  # a note",
   "",
].join("\n")

shimDialog()
let ed: FoldEditor
let paint: Paint
let view: ReturnType<typeof suggestView>
let dlg: HTMLDialogElement

beforeEach(() => {
   ed = foldEditor()
   ed.load(DOC)
   dlg = openDialog("srr-mdlg", [ed.el])
   paint = paintLayer(ed, SCHEMA)
   view = suggestView(ed, paint, SCHEMA, STEPS)
   ed.expandAll()
   ed.focus()
})
afterEach(() => {
   view.dispose()
   paint.dispose()
   ed.dispose()
   closeDialog(dlg)
   dlg.remove()
})

const popup = () => ed.overlay.querySelector<HTMLElement>(".srr-config-suggest")
const isOpen = () => popup()?.hidden === false
const options = () => [...popup()!.querySelectorAll<HTMLElement>('[role="option"]')]
const labels = () => options().map((o) => o.querySelector(".srr-config-suggest-label")!.textContent)
const active = () => ed.box.getAttribute("aria-activedescendant")
// The caret at the end of the box's first line that is `line`.
const endOf = (line: string): void => {
   const v = ed.box.value
   const i = ("\n" + v).indexOf("\n" + line + "\n")
   if (i < 0) throw new Error(`no line "${line}"`)
   ed.box.setSelectionRange(i + line.length, i + line.length)
}
// The box's line at the caret, with the caret marked ‸.
const caretLine = (): string => {
   const v = ed.box.value
   const p = ed.box.selectionEnd
   const a = v.lastIndexOf("\n", p - 1) + 1
   const b = v.indexOf("\n", p)
   return v.slice(a, p) + "‸" + v.slice(p, b < 0 ? v.length : b)
}
const press = (k: string, more: KeyboardEventInit = {}) => key(ed.box, { key: k, code: k, ...more })
const ctrlSpace = () => key(ed.box, { key: " ", code: "Space", ctrlKey: true })

describe("opens", () => {
   it("on typing at a key position, after key: and at a step's #", () => {
      endOf("    tag: english")
      typeText(ed.box, "\n    ")
      expect(isOpen()).toBe(false) // an indent is not a word
      typeText(ed.box, "re")
      expect(isOpen()).toBe(true)
      // Filtered as typed: the prefix first, then the substring.
      expect(labels()).toEqual(["recipe", "secrets", "expire_days"])
      const list = popup()!
      expect(list.getAttribute("role")).toBe("listbox")
      expect(list.parentElement).toBe(ed.overlay)
      expect(ed.box.getAttribute("aria-expanded")).toBe("true")
      expect(ed.box.getAttribute("aria-controls")).toBe(list.id)
      expect(ed.box.getAttribute("aria-autocomplete")).toBe("list")
      // The key typed whole, then `: `: the recipe names the document holds.
      typeText(ed.box, "cipe: ")
      expect(labels()).toEqual(["default"])
      typeText(ed.box, "x")
      expect(isOpen()).toBe(false)

      endOf("    path: AI")
      typeText(ed.box, "\n    closed: ")
      expect(labels()).toEqual(["true", "false"])

      endOf("    - '#strip'")
      typeText(ed.box, "\n    - ")
      expect(isOpen()).toBe(false)
      typeText(ed.box, "#")
      expect(labels()).toEqual(["#ai", "#embed", "#readability", "#strip"])
      typeText(ed.box, "r")
      expect(labels()).toEqual(["#readability"])
      // Backspace filters again, and a blank ends the word.
      backspace(ed.box)
      expect(labels()).toEqual(["#ai", "#embed", "#readability", "#strip"])
      typeText(ed.box, " ")
      expect(isOpen()).toBe(false)
      expect(ed.box.getAttribute("aria-expanded")).toBe("false")
      expect(ed.box.hasAttribute("aria-activedescendant")).toBe(false)
   })

   it("not on a paste, nor in a comment or a block scalar's text", () => {
      endOf("    tag: english")
      paste(ed.box, "\n    re")
      expect(isOpen()).toBe(false)
      endOf("  # a note")
      typeText(ed.box, " re")
      expect(isOpen()).toBe(false)
      endOf("      Articles about AI.")
      typeText(ed.box, " re")
      expect(isOpen()).toBe(false)
   })

   it("never during a composition, and a composition closes it", () => {
      endOf("    tag: english")
      typeText(ed.box, "\n    ")
      compose(ed.box, "re")
      expect(isOpen()).toBe(false)
      expect(ed.box.value).toContain("\n    re\n")
      typeText(ed.box, "c")
      expect(isOpen()).toBe(true)
      ed.box.dispatchEvent(new CompositionEvent("compositionstart", { bubbles: true, data: "" }))
      expect(isOpen()).toBe(false)
      // Keys during it are the IME's.
      expect(ctrlSpace()).toBe(true)
      expect(isOpen()).toBe(false)
      ed.box.dispatchEvent(new CompositionEvent("compositionend", { bubbles: true, data: "" }))
   })

   it("not for a word with nothing left to offer, nor for the value already there", () => {
      endOf("    path: AI")
      typeText(ed.box, "\n    tier: must")
      expect(isOpen()).toBe(false)
      typeText(ed.box, "\n    zz")
      expect(isOpen()).toBe(false)
   })
})

describe("rows (D217)", () => {
   // A row's parts: the visible detail and the doc kept for a screen reader, null where it has none.
   const parts = (o: HTMLElement) => ({
      detail: o.querySelector(".srr-config-suggest-detail")?.textContent ?? null,
      doc: o.querySelector(".srr-config-suggest-doc")?.textContent ?? null,
   })

   it("a key's or a step's doc is the card's, kept in the row for a screen reader; a value's detail shows", () => {
      endOf("    tag: english")
      typeText(ed.box, "\n    reci")
      expect(labels()).toEqual(["recipe"])
      expect(parts(options()[0])).toEqual({ detail: null, doc: "The recipe the feed uses." })
      // The option's text, a screen reader's name for it, still holds the doc.
      expect(options()[0].textContent).toContain("The recipe the feed uses.")
      press("Escape")

      endOf("      - '#strip'")
      typeText(ed.box, "\n      - #st")
      const strip = STEPS.find((s) => s.name === "#strip")!
      expect(parts(options()[labels().indexOf("#strip")])).toEqual({ detail: null, doc: strip.doc })
      press("Escape")

      // A category's feed, by URL: its detail names the feed, and shows.
      endOf("      Articles about AI.")
      typeText(ed.box, "\n    feeds:\n      - http")
      expect(labels()).toEqual(["https://a.example.com/rss"])
      expect(parts(options()[0])).toEqual({ detail: "0 · Alpha", doc: null })
   })

   it("a row reads the doc's first sentence only (D218)", () => {
      endOf("    tag: english")
      typeText(ed.box, "\n    expire_d")
      expect(labels()).toEqual(["expire_days"])
      expect(parts(options()[0]).doc).toBe("Days an article is kept.")
   })
})

describe("keys", () => {
   // The popup open on a pipe's `- #`: the four steps.
   const openSteps = (): void => {
      endOf("    - '#strip'")
      typeText(ed.box, "\n    - #")
      expect(labels()).toHaveLength(4)
   }

   it("↑/↓ move aria-activedescendant, wrapping, and leave the caret", () => {
      openSteps()
      const ids = options().map((o) => o.id)
      expect(new Set(ids).size).toBe(4)
      expect(active()).toBe(ids[0])
      expect(options()[0].getAttribute("aria-selected")).toBe("true")
      const at = ed.box.selectionEnd
      expect(press("ArrowDown")).toBe(false)
      expect(active()).toBe(ids[1])
      expect(options().map((o) => o.getAttribute("aria-selected"))).toEqual(["false", "true", "false", "false"])
      press("ArrowDown")
      press("ArrowUp")
      expect(active()).toBe(ids[1])
      press("ArrowUp")
      press("ArrowUp")
      expect(active()).toBe(ids[3])
      press("ArrowDown")
      expect(active()).toBe(ids[0])
      expect(ed.box.selectionEnd).toBe(at)
   })

   it("Enter accepts with one replace, the caret before the closing quote; one undo takes it back", () => {
      openSteps()
      typeText(ed.box, "st")
      const spy = vi.spyOn(ed, "replace")
      expect(press("Enter")).toBe(false)
      expect(spy).toHaveBeenCalledTimes(1)
      expect(caretLine()).toBe("    - '#strip ‸'")
      expect(isOpen()).toBe(false)
      expect(ed.text()).toContain("    - '#strip'\n    - '#strip '\n  # a note")
      key(ed.box, { key: "z", code: "KeyZ", ctrlKey: true })
      expect(ed.text()).toContain("    - '#strip'\n    - #st\n  # a note")
      expect(isOpen()).toBe(false)
   })

   it("Tab accepts the active offer", () => {
      openSteps()
      press("ArrowDown")
      const spy = vi.spyOn(ed, "replace")
      expect(press("Tab")).toBe(false)
      expect(spy).toHaveBeenCalledTimes(1)
      expect(caretLine()).toBe("    - '#embed ‸'")
   })

   it("a click on a row accepts it, the focus kept in the box", () => {
      openSteps()
      const row = options()[3]
      expect(row.dispatchEvent(new MouseEvent("mousedown", { bubbles: true, cancelable: true }))).toBe(false)
      row.dispatchEvent(new MouseEvent("click", { bubbles: true }))
      expect(caretLine()).toBe("    - '#strip ‸'")
      expect(document.activeElement).toBe(ed.box)
   })

   it("Escape closes it and does not reach the dialog; closed, Escape is the dialog's", () => {
      openSteps()
      expect(press("Escape")).toBe(false)
      expect(isOpen()).toBe(false)
      expect(dlg.open).toBe(true)
      expect(ed.box.value).toContain("\n    - #\n")
      // Closed: Enter and Tab are the editor's and the browser's, Escape the dialog's.
      expect(press("Enter")).toBe(true)
      expect(press("Tab")).toBe(true)
      press("Escape")
      expect(dlg.open).toBe(false)
   })

   it("Ctrl+Space opens wherever there is an ask, and nowhere else", () => {
      endOf("    tag: english")
      typeText(ed.box, "\n    ")
      expect(isOpen()).toBe(false)
      expect(ctrlSpace()).toBe(false)
      expect(labels()).toEqual([
         "recipe",
         "ingest",
         "secrets",
         "no_title",
         "expire_days",
         "dedup_days",
         "dedup_title",
         "check_minutes",
         "summarize",
      ])
      // Typing after it filters, as it does after an opening by typing.
      typeText(ed.box, "s")
      expect(labels()).toEqual(["secrets", "summarize", "ingest", "expire_days", "dedup_days", "check_minutes"])
      press("Escape")
      // A pipe item with nothing typed: the steps.
      endOf("    - '#strip'")
      typeText(ed.box, "\n    - ")
      ctrlSpace()
      expect(labels()).toHaveLength(4)
      press("Escape")
      // In a comment, or the box read-only: nothing.
      endOf("  # a note")
      ctrlSpace()
      expect(isOpen()).toBe(false)
      endOf("    - ")
      ed.setReadOnly(true)
      ctrlSpace()
      expect(isOpen()).toBe(false)
   })

   it("a caret moved off the word closes it; one moved along it filters", () => {
      openSteps()
      typeText(ed.box, "s")
      expect(labels()).toEqual(["#strip"])
      ed.box.setSelectionRange(ed.box.selectionEnd - 1, ed.box.selectionEnd - 1)
      ed.box.dispatchEvent(new Event("select"))
      expect(labels()).toHaveLength(4)
      endOf("version: 1")
      ed.box.dispatchEvent(new Event("select"))
      expect(isOpen()).toBe(false)
   })

   it("a caret moved into another word closes it: Enter there is the editor's, the key stays", () => {
      endOf("    url: https://a.example.com/rss")
      paste(ed.box, "\n    dedup_days: 3")
      expect(isOpen()).toBe(false)
      openSteps()
      // Into dedup_|days: a key a typed dedup_ would be offered at (dedup_title), not the step's word.
      const at = ed.box.value.indexOf("    dedup_days: 3") + "    dedup_".length
      ed.box.setSelectionRange(at, at)
      ed.box.dispatchEvent(new Event("select"))
      expect(isOpen()).toBe(false)
      expect(ed.box.getAttribute("aria-expanded")).toBe("false")
      expect(press("Enter")).toBe(true)
      expect(caretLine()).toBe("    dedup_‸days: 3")
   })

   it("a blur closes it", () => {
      openSteps()
      ed.box.blur()
      expect(isOpen()).toBe(false)
   })
})

// A place that may take a name the document does not hold yet (its node the source of its own ref
// kind: a feed's tag) offers the names there as a choice, never a correction (D214).
describe("a place that may take a new name", () => {
   // A new feed after two others tagged ai/agents and email, its tag being typed.
   const newTag = (): void => {
      endOf("    - '#strip'")
      paste(
         ed.box,
         "\n  - title: Beta\n    tag: ai/agents\n  - title: Gamma\n    tag: email\n  - title: Delta\n    tag: ",
      )
   }

   it("typed: no active offer, and Enter is a line break with the typed name kept", () => {
      newTag()
      typeText(ed.box, "ai")
      expect(isOpen()).toBe(true)
      expect(labels()).toEqual(["ai/agents", "email"])
      expect(active()).toBeNull()
      expect(options().map((o) => o.getAttribute("aria-selected"))).toEqual(["false", "false"])
      const spy = vi.spyOn(ed, "replace")
      // Enter and Tab are the editor's and the browser's: not claimed, nothing taken.
      expect(press("Enter")).toBe(true)
      expect(press("Tab")).toBe(true)
      expect(spy).not.toHaveBeenCalled()
      typeText(ed.box, "\n") // the browser's line break
      expect(isOpen()).toBe(false)
      expect(ed.text()).toContain("    tag: ai\n\n  # a note")
   })

   it("↓ or ↑ picks one, which Enter or Tab then takes; typing on keeps it while it is listed", () => {
      newTag()
      typeText(ed.box, "ai")
      expect(press("ArrowDown")).toBe(false)
      expect(active()).toBe(options()[0].id)
      typeText(ed.box, "/") // still listed: still active
      expect(labels()).toEqual(["ai/agents"])
      expect(active()).toBe(options()[0].id)
      expect(press("Enter")).toBe(false)
      expect(caretLine()).toBe("    tag: ai/agents‸")
      // ↑ from none picks the last.
      endOf("    tag: email")
      paste(ed.box, "\n  - title: Epsilon\n    tag: ")
      typeText(ed.box, "ai")
      press("ArrowUp")
      expect(active()).toBe(options()[1].id)
      expect(press("Tab")).toBe(false)
      expect(caretLine()).toBe("    tag: email‸")
   })

   it("Ctrl+Space there, and any other place typed, keep the first offer active", () => {
      newTag()
      expect(ctrlSpace()).toBe(false)
      expect(labels()).toEqual(["ai/agents", "email", "english"])
      expect(active()).toBe(options()[0].id)
      expect(press("Enter")).toBe(false)
      expect(caretLine()).toBe("    tag: ai/agents‸")
      // A reference that must name what the document holds (a recipe): typed, the first is active.
      typeText(ed.box, "\n    recipe: d")
      expect(labels()).toEqual(["default"])
      expect(active()).toBe(options()[0].id)
   })
})

describe("onHighlight", () => {
   it("gets the highlighted offer and its row's box on each change, then null on close", () => {
      const seen: [string | null, boolean][] = []
      view.onHighlight((o: Offer | null, at: DOMRect | null) => seen.push([o && o.label, typeof at?.top === "number"]))
      endOf("    - '#strip'")
      typeText(ed.box, "\n    - #")
      press("ArrowDown")
      press("Escape")
      expect(seen[0]).toEqual(["#ai", true])
      expect(seen).toContainEqual(["#embed", true])
      expect(seen.at(-1)).toEqual([null, false])
      expect(seen.filter(([l]) => l === null)).toHaveLength(1)
   })
})

describe("dispose", () => {
   it("takes the popup, the box's attributes and the keys away", () => {
      endOf("    - '#strip'")
      typeText(ed.box, "\n    - #")
      view.dispose()
      expect(popup()).toBeNull()
      for (const a of ["aria-autocomplete", "aria-expanded", "aria-controls", "aria-activedescendant"])
         expect(ed.box.hasAttribute(a), a).toBe(false)
      expect(ed.overlay.getAttribute("aria-hidden")).toBe("true")
      expect(ctrlSpace()).toBe(true)
   })
})
