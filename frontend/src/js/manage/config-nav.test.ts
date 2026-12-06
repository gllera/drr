// manage/config-nav.test.ts — the configuration editor's navigation (D215), over the real folding
// editor, paint, suggestion popup and cards, mounted as config.ts mounts them: a plain click on a door (a
// field's name, a list entry's dash) enters a section, opens a value in the field's place or selects a
// value; a modified click, a double click's second, a drag, a click off a door, a read-only box and a
// composition leave the click to the browser; the path above names the place and its steps go back there;
// Escape climbs and F2 opens from the keyboard; an opened value is written back when it is left, as one
// undo step, and a value that would not read back stays open with its message; a transform's spec opens
// as a nested editor whose own fields are doors; an emptied section, an undo outside it and a load move the
// view; the hover underlines the door under the pointer. jsdom lays nothing out: the box's geometry is
// given (sized) so posAt reads a point by it, and the helpers play the browser's caret placement on a
// press; the real mouse in Chrome is the browser suite's.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest"

import { docsView } from "./config-docs-view"
import { foldEditor, type FoldEditor } from "./config-editor"
import { navigate, type Nav } from "./config-nav"
import { paintLayer, type Paint } from "./config-paint"
import { readScalar } from "./config-scalar"
import { suggestView } from "./config-suggest-view"
import { SCHEMA, STEPS } from "../testkit/config-schema"
import { del, key, selectAll, typeText } from "../testkit/textarea"

// D214's value box tests' document, with a key holding an empty flow list (`tags: []`).
const TEXT = [
   "version: 1", // 0
   "transforms:", // 1
   "  deals: |", // 2
   "    use: rewrite",
   "    prompt: |", // 4
   "      Read the post.",
   "      List the offers.",
   "    fields:", // 7
   "      product: text",
   "    template: |", // 9
   "      <p>{{.product}}</p>",
   "relevance_profile: I read about AI.", // 11
   "categories:", // 12
   "  - id: 3",
   "    path: AI/Agents",
   "    description: Agents that act.", // 15
   "    tags: []", // 16
   "feeds:", // 17
   "  - id: 0", // 18
   "    title: Alpha", // 19
   "    url: https://a.example.com/feed", // 20
   "    pipe:",
   "    - '#strip'",
   "    - '#readability source=content'", // 23
   "  # a note", // 24
   "  - id: 12", // 25
   "    title: Foo",
   "    url: https://b.example.com/rss",
   "  - title: Gamma", // 28
   "    url: https://g.example.com/rss # where",
   "",
].join("\n")
// Three levels of sections: a feed's pipe is a list on the lines below its key.
const DEEP = [
   "feeds:", // 0
   "  - id: 0", // 1
   "    title: Alpha",
   "    pipe:", // 3
   "      - '#strip'",
   "      - '#default'", // 5
   "  - id: 1", // 6
   "    title: Beta",
   "    pipe:", // 8
   "      - '#strip'",
   "",
].join("\n")
// A hand-written compact list: `pipe:` with its items at its own indentation heads no region.
const COMPACT = [
   "feeds:", // 0
   "  - id: 0", // 1
   "    title: Alpha",
   "    pipe:", // 3
   "    - name: x", // 4
   "      arg: y",
   "    - '#b'",
   "  - id: 1", // 7
   "",
].join("\n")
// A value that cannot be written back as `a\nb`: a block before a line whose indentation holds a tab.
const TABBED = "k: x\n  \t# note\nz: end\n"
const DECLINED = "This value cannot be written here as typed. Edit it in the text instead."
const NESTED_KEYS =
   "Click a field's name to open it; Alt+click places the cursor. F2 opens what is at the cursor and Escape " +
   "goes back up; Ctrl+Shift+Space says what the field at the cursor does."

// The highlights the paints fill: a stand-in for the CSS Custom Highlight API, which jsdom lacks.
class FakeHighlight extends Set<AbstractRange> {
   priority = 0
}
let registry: Map<string, FakeHighlight>
let ed: FoldEditor
let paint: Paint
let suggestions: ReturnType<typeof suggestView>
let docs: ReturnType<typeof docsView>
let nav: Nav

// The box's geometry where nothing is laid out: rows 20 px from 4 px down, characters 8 px from 6 px in,
// the box's client area at the viewport's origin (config-docs-view.test.ts's sized); the next draw
// measures it.
function sized(e: FoldEditor): void {
   Object.defineProperty(e.box, "clientHeight", { configurable: true, get: () => 800 })
   Object.defineProperty(e.box, "clientWidth", { configurable: true, get: () => 600 })
   e.box.style.lineHeight = "20px"
   e.box.style.paddingTop = "4px"
   e.box.style.paddingLeft = "6px"
   e.el.querySelector<HTMLElement>(".srr-config-probe")!.getBoundingClientRect = () => ({ width: 64 * 8 }) as DOMRect
}

beforeEach(() => {
   registry = new Map()
   vi.stubGlobal("Highlight", FakeHighlight)
   vi.stubGlobal("CSS", { highlights: registry })
   ed = foldEditor()
   ed.load(TEXT)
   paint = paintLayer(ed, SCHEMA)
   suggestions = suggestView(ed, paint, SCHEMA, STEPS)
   docs = docsView(ed, paint, SCHEMA, STEPS)
   suggestions.onHighlight(docs.show)
   nav = navigate(ed, paint, { schema: SCHEMA, steps: STEPS, root: "Configuration" })
   document.body.append(nav.el, nav.field)
   sized(ed)
   ed.expandAll()
   ed.focus()
})
afterEach(() => {
   nav.dispose()
   suggestions.dispose()
   docs.dispose()
   paint.dispose()
   ed.dispose()
   document.body.replaceChildren()
   vi.unstubAllGlobals()
})

// The document offset of `needle` on 0-based line l of e's text, plus off.
const at = (l: number, needle: string, off = 0, e: FoldEditor = ed): number => {
   const ls = e.text().split("\n")
   const c = ls[l].indexOf(needle)
   if (c < 0) throw new Error(`line ${l} has no "${needle}"`)
   return ls.slice(0, l).join("\n").length + (l > 0 ? 1 : 0) + c + off
}
const lineStart = (l: number, e: FoldEditor = ed): number =>
   e.text().split("\n").slice(0, l).join("\n").length + (l > 0 ? 1 : 0)
const lineEnd = (l: number, e: FoldEditor = ed): number => lineStart(l, e) + e.text().split("\n")[l].length
// The box offset of a document offset, nothing folded in the view: the box starts at the span's start.
const boxOf = (e: FoldEditor, pos: number): number => pos - (e.scope()?.from ?? 0)
// The viewport point over the character at a document offset, where the box shows it.
const point = (e: FoldEditor, pos: number): [number, number] => {
   const b = boxOf(e, pos)
   const v = e.box.value
   const row = v.slice(0, b).split("\n").length - 1
   const col = b - (v.lastIndexOf("\n", b - 1) + 1)
   return [6 + (col + 0.5) * 8 - e.box.scrollLeft, 4 + row * 20 + 10 - e.box.scrollTop]
}
const mouse = (type: string, e: FoldEditor, pos: number, more: MouseEventInit): boolean => {
   const [x, y] = point(e, pos)
   const init = { bubbles: true, cancelable: true, button: 0, detail: 1, clientX: x, clientY: y, ...more }
   return e.box.dispatchEvent(new MouseEvent(type, init))
}
const press = (pos: number, more: MouseEventInit = {}, e: FoldEditor = ed) => mouse("mousedown", e, pos, more)
const release = (pos: number, more: MouseEventInit = {}, e: FoldEditor = ed) => mouse("click", e, pos, more)
const caret = (pos: number, e: FoldEditor = ed): void => e.box.setSelectionRange(boxOf(e, pos), boxOf(e, pos))
// A click at a document offset as the browser plays it: the press, the caret it puts there, the click.
const click = (pos: number, more: MouseEventInit = {}, e: FoldEditor = ed): boolean => {
   press(pos, more, e)
   caret(pos, e)
   return release(pos, more, e)
}
const hover = (pos: number, more: PointerEventInit = {}, e: FoldEditor = ed): void => {
   const [x, y] = point(e, pos)
   e.box.dispatchEvent(
      new PointerEvent("pointermove", { bubbles: true, clientX: x, clientY: y, pointerType: "mouse", ...more }),
   )
}

const steps = () => [...nav.el.querySelectorAll(".srr-config-step")].map((s) => s.textContent)
const step = (name: string): HTMLButtonElement => {
   const b = [...nav.el.querySelectorAll<HTMLButtonElement>("button.srr-config-step")].find(
      (s) => s.textContent === name,
   )
   if (b === undefined) throw new Error(`no step button "${name}"`)
   return b
}
const area = () => nav.field.querySelector<HTMLTextAreaElement>("textarea.srr-config-value-text")
const message = () => nav.field.querySelector<HTMLElement>(".srr-config-value-err")?.textContent ?? null
const setValue = (v: string): void => {
   const ta = area()!
   ta.value = v
   ta.dispatchEvent(new Event("input", { bubbles: true }))
}
// The field's children on show.
const shown = () => [...nav.field.children].filter((c) => !(c as HTMLElement).hidden)
// keydown on el: true when it was not claimed.
const esc = (el: HTMLTextAreaElement) => key(el, { key: "Escape", code: "Escape" })
const f2 = (el: HTMLTextAreaElement) => key(el, { key: "F2", code: "F2" })
const undo = () => key(ed.box, { key: "z", code: "KeyZ", ctrlKey: true })
const redo = () => key(ed.box, { key: "Z", code: "KeyZ", ctrlKey: true, shiftKey: true })
const selected = (e: FoldEditor = ed) => e.box.value.slice(e.box.selectionStart, e.box.selectionEnd)
// Nothing moved: the document whole, no value open, the root's path.
const atRoot = (): void => {
   expect(ed.scope()).toBeNull()
   expect(area()).toBeNull()
   expect(nav.editor()).toBe(ed)
   expect(ed.el.hidden).toBe(false)
   expect(steps()).toEqual(["Configuration"])
}

describe("the doors", () => {
   it("clicking a section's name shows the section, and the path names it (D215)", () => {
      expect(nav.el.matches('nav.srr-config-path[aria-label="Configuration path"]')).toBe(true)
      expect(nav.field.matches("div.srr-config-field")).toBe(true)
      expect(ed.el.parentElement).toBe(nav.field)
      expect(steps()).toEqual(["Configuration"])
      expect(nav.el.querySelector('[aria-current="location"]')!.textContent).toBe("Configuration")
      expect(ed.box.getAttribute("aria-label")).toBe("Configuration document (YAML)")

      click(at(17, "feeds", 2))
      expect(ed.scope()?.line).toBe(17)
      expect(ed.box.value.startsWith("feeds:\n  - id: 0\n")).toBe(true)
      expect(ed.box.value.endsWith("    url: https://g.example.com/rss # where")).toBe(true)
      expect(steps()).toEqual(["Configuration", "feeds"])
      const current = nav.el.querySelector('[aria-current="location"]')!
      expect(current.matches("span.srr-config-step")).toBe(true)
      expect(current.textContent).toBe("feeds")
      expect(ed.box.getAttribute("aria-label")).toBe("Configuration: feeds")
      expect(nav.editor()).toBe(ed)
      expect(ed.text()).toBe(TEXT)
   })

   it("clicking a list entry's dash, or the blanks before it, enters the entry (D215)", () => {
      click(at(18, "-"))
      expect(ed.scope()?.line).toBe(18)
      expect(steps()).toEqual(["Configuration", "feeds", "0 Alpha"])
      expect(ed.box.getAttribute("aria-label")).toBe("Configuration: feeds › 0 Alpha")
      const seps = [...nav.el.querySelectorAll('span.srr-config-sep[aria-hidden="true"]')]
      expect(seps.map((s) => s.textContent)).toEqual(["›", "›"])
      ed.leave()
      click(lineStart(28))
      expect(ed.scope()?.line).toBe(28)
      expect(steps()).toEqual(["Configuration", "feeds", "new Gamma"])
   })

   it("clicking a text field's name opens its value in the field's place (D215)", () => {
      click(at(19, "title", 1))
      const ta = area()!
      expect(ta.value).toBe("Alpha")
      expect(ed.el.hidden).toBe(true)
      expect(ed.el.parentElement).toBe(nav.field)
      expect(shown()).toEqual([ta.closest(".srr-config-value")])
      expect(document.activeElement).toBe(ta)
      expect(ta.getAttribute("aria-label")).toBe("feeds › 0 Alpha › title")
      expect(steps()).toEqual(["Configuration", "feeds", "0 Alpha", "title"])
      expect(nav.editor()).toBeNull()
      expect(ed.text()).toBe(TEXT)
   })

   it("clicking a number field's name selects its value (D215)", () => {
      click(at(18, "id"))
      expect(selected()).toBe("0")
      expect(ed.scope()).toBeNull()
      expect(area()).toBeNull()
      expect(steps()).toEqual(["Configuration"])
   })

   it("a comment, a value's text and a key holding an inline value keep the browser's caret (D215)", () => {
      for (const pos of [at(24, "note"), at(19, "Alpha", 2), at(16, "tags", 1)]) {
         click(pos)
         expect(ed.box.selectionStart).toBe(pos)
         expect(ed.box.selectionEnd).toBe(pos)
         atRoot()
      }
      expect(ed.text()).toBe(TEXT)
   })
})

describe("clicks that do not act", () => {
   it("Alt+click and Shift+click (D215)", () => {
      const feeds = at(17, "feeds", 1)
      click(feeds, { altKey: true })
      expect(ed.box.selectionStart).toBe(feeds)
      atRoot()
      click(feeds, { shiftKey: true })
      click(feeds, { ctrlKey: true })
      click(feeds, { metaKey: true })
      atRoot()
   })

   it("a double click's second click (D215)", () => {
      click(at(17, "feeds", 1), { detail: 2 })
      atRoot()
      click(at(19, "title", 1), { detail: 3 })
      atRoot()
   })

   it("a press and a release on different offsets, and a release with text selected (D215)", () => {
      // A drag from a field's name: the browser selects, and the name opens nothing.
      press(at(17, "feeds"))
      ed.box.setSelectionRange(at(17, "feeds"), at(17, "feeds", 3))
      release(at(17, "feeds", 3))
      expect(selected()).toBe("fee")
      atRoot()
      // The release's door is not the press's: neither acts.
      press(at(17, "feeds", 1))
      caret(at(0, "version"))
      release(at(0, "version"))
      expect(selected()).toBe("")
      atRoot()
      // On the same character, but with text selected (Shift's extension, a drag that came back).
      press(at(17, "feeds", 1))
      ed.box.setSelectionRange(at(17, "feeds"), at(17, "feeds", 3))
      release(at(17, "feeds", 1))
      atRoot()
   })

   it("a click while read-only or composing, or with another button (D215)", () => {
      const title = at(19, "title", 1)
      ed.setReadOnly(true)
      click(title)
      atRoot()
      ed.setReadOnly(false)
      ed.box.dispatchEvent(new CompositionEvent("compositionstart", { bubbles: true, data: "" }))
      click(title)
      atRoot()
      ed.box.dispatchEvent(new CompositionEvent("compositionend", { bubbles: true, data: "" }))
      // A click of another button, and a primary click whose press was another button's.
      press(title)
      caret(title)
      release(title, { button: 1 })
      atRoot()
      press(title, { button: 2 })
      caret(title)
      release(title)
      atRoot()
      click(title)
      expect(area()!.value).toBe("Alpha")
   })
})

describe("the path steps", () => {
   it("every step but the last is a button (D215)", () => {
      click(at(18, "-"))
      click(at(19, "title"))
      expect(steps()).toEqual(["Configuration", "feeds", "0 Alpha", "title"])
      const parts = [...nav.el.children]
      expect(parts.map((p) => p.className)).toEqual([
         "srr-config-step",
         "srr-config-sep",
         "srr-config-step",
         "srr-config-sep",
         "srr-config-step",
         "srr-config-sep",
         "srr-config-step",
      ])
      for (const s of parts.filter((p) => p.matches(".srr-config-step")).slice(0, -1)) {
         expect(s.matches('button[type="button"]')).toBe(true)
         expect(s.hasAttribute("aria-current")).toBe(false)
      }
      expect(parts.at(-1)!.matches('span[aria-current="location"]')).toBe(true)
   })

   it("clicking `feeds` from feed 0 enters `feeds` (D215)", () => {
      click(at(18, "-"))
      step("feeds").click()
      expect(ed.scope()?.line).toBe(17)
      expect(steps()).toEqual(["Configuration", "feeds"])
      expect(document.activeElement).toBe(ed.box)
      // As Escape climbs: the caret on the entry it came from.
      expect(ed.box.selectionStart).toBe(boxOf(ed, lineStart(18)))
      expect(ed.box.selectionEnd).toBe(boxOf(ed, lineStart(18)))
      step("Configuration").click()
      atRoot()
      expect(ed.text()).toBe(TEXT)
   })

   // A step more than one level up: the caret on the head line of the entry on the way (the target's
   // child that held the old place, where repeated Escapes would leave it), scrolled into view, every
   // entry left folded, as `cd ../..` highlights the folder it came through.
   it("clicking `feeds` from a feed's pipe puts the caret on that feed, still folded (D215)", () => {
      ed.load(DEEP)
      const root = ed.box.value
      const folds = ed.folded()
      click(at(0, "feeds", 1))
      click(at(1, "-"))
      click(at(3, "pipe", 1))
      expect(steps()).toEqual(["Configuration", "feeds", "0 Alpha", "pipe"])
      // A box one row high: in `feeds` the first feed's row, 1, at 4 + 1 × 20, is below the fold until
      // the box scrolls to it.
      Object.defineProperty(ed.box, "clientHeight", { configurable: true, get: () => 30 })
      step("feeds").click()
      expect(ed.scope()?.line).toBe(0)
      expect(steps()).toEqual(["Configuration", "feeds"])
      expect(ed.caret()).toBe(lineStart(1))
      expect(ed.box.selectionStart).toBe(ed.box.selectionEnd)
      expect(ed.box.value).toBe("feeds:\n  - id: 0\n  - id: 1\n")
      expect(ed.folded()).toEqual(folds)
      const y = 4 + 1 * 20
      expect(ed.box.scrollTop).toBeGreaterThan(0)
      expect(ed.box.scrollTop).toBeLessThanOrEqual(y)
      expect(ed.box.scrollTop + 30).toBeGreaterThanOrEqual(y + 20)
      expect(document.activeElement).toBe(ed.box)
      // A step to the root shows the whole document as leave does: as it was.
      Object.defineProperty(ed.box, "clientHeight", { configurable: true, get: () => 800 })
      click(at(1, "-"))
      click(at(3, "pipe", 1))
      step("Configuration").click()
      atRoot()
      expect(ed.box.value).toBe(root)
      expect(ed.folded()).toEqual(folds)
      expect(ed.text()).toBe(DEEP)
   })

   it("clicking the place a value was opened from goes back as Escape does (D215)", () => {
      click(at(18, "-"))
      ed.box.scrollTop = 20
      const title = at(19, "title", 1)
      click(title)
      expect(area()!.value).toBe("Alpha")
      // Hidden, the box loses its scroll in a browser; a click on a step focuses the step.
      ed.box.scrollTop = 0
      const back = step("0 Alpha")
      back.focus()
      back.click()
      expect(area()).toBeNull()
      expect(ed.scope()?.line).toBe(18)
      expect(steps()).toEqual(["Configuration", "feeds", "0 Alpha"])
      expect(ed.box.scrollTop).toBe(20)
      expect(ed.box.selectionStart).toBe(boxOf(ed, title))
      expect(ed.box.selectionEnd).toBe(boxOf(ed, title))
      expect(document.activeElement).toBe(ed.box)
      expect(ed.text()).toBe(TEXT)
   })

   it("clicking `Configuration` from an open value with an edit writes it, then shows the root (D215)", () => {
      click(at(18, "-"))
      click(at(19, "title"))
      setValue("Alpha 🔥")
      step("Configuration").click()
      atRoot()
      expect(ed.text()).toBe(TEXT.replace("    title: Alpha\n", "    title: Alpha 🔥\n"))
      expect(document.activeElement).toBe(ed.box)
      undo()
      expect(ed.text()).toBe(TEXT)
   })
})

describe("Escape", () => {
   it("an open value goes back to where it was opened from, its scroll restored (D215)", () => {
      ed.box.scrollTop = 40
      click(at(19, "title"))
      expect(area()).not.toBeNull()
      // Hidden, the box loses its scroll in a browser.
      ed.box.scrollTop = 0
      expect(esc(area()!)).toBe(false)
      atRoot()
      expect(ed.box.scrollTop).toBe(40)
      expect(document.activeElement).toBe(ed.box)
      // From a section, back to that section.
      click(at(18, "-"))
      click(at(19, "title"))
      expect(esc(area()!)).toBe(false)
      expect(area()).toBeNull()
      expect(ed.scope()?.line).toBe(18)
      expect(steps()).toEqual(["Configuration", "feeds", "0 Alpha"])
      expect(ed.text()).toBe(TEXT)
   })

   it("in feed 0, Escape climbs to `feeds`, then to the root (D215)", () => {
      click(at(18, "-"))
      expect(esc(ed.box)).toBe(false)
      expect(ed.scope()?.line).toBe(17)
      expect(steps()).toEqual(["Configuration", "feeds"])
      expect(esc(ed.box)).toBe(false)
      atRoot()
   })

   it("from an entry, the caret goes to the entry's line, scrolled into view (D215)", () => {
      click(at(28, "-"))
      expect(ed.scope()?.line).toBe(28)
      // A short box: in `feeds` (lines 17–29) the third feed's row, 11, at 4 + 11 × 20, is below the
      // fold until the box scrolls to it.
      Object.defineProperty(ed.box, "clientHeight", { configurable: true, get: () => 100 })
      expect(esc(ed.box)).toBe(false)
      expect(ed.scope()?.line).toBe(17)
      expect(steps()).toEqual(["Configuration", "feeds"])
      expect(ed.box.selectionStart).toBe(boxOf(ed, lineStart(28)))
      expect(ed.box.selectionEnd).toBe(boxOf(ed, lineStart(28)))
      const y = 4 + 11 * 20
      expect(ed.box.scrollTop).toBeGreaterThan(0)
      expect(ed.box.scrollTop).toBeLessThanOrEqual(y)
      expect(ed.box.scrollTop + 100).toBeGreaterThanOrEqual(y + 20)
      // With the entries folded, as the document opens: the entry left is folded again, the caret on it.
      ed.load(TEXT)
      ed.enter(28)
      expect(esc(ed.box)).toBe(false)
      expect(ed.scope()?.line).toBe(17)
      expect(ed.caret()).toBe(lineStart(28))
      expect(ed.folded()).toContain(29)
      expect(ed.box.value).not.toContain("g.example.com")
   })

   it("climbing back from three levels down gives the root back as it was (D215)", () => {
      ed.load(DEEP)
      ed.collapseAll()
      const root = ed.box.value
      const folds = ed.folded()
      click(at(0, "feeds", 1))
      click(at(1, "-"))
      click(at(3, "pipe", 1))
      expect(steps()).toEqual(["Configuration", "feeds", "0 Alpha", "pipe"])
      expect(esc(ed.box)).toBe(false)
      expect(ed.scope()?.line).toBe(1)
      expect(ed.caret()).toBe(lineStart(3))
      expect(ed.folded()).toContain(4)
      expect(esc(ed.box)).toBe(false)
      expect(ed.scope()?.line).toBe(0)
      expect(ed.caret()).toBe(lineStart(1))
      expect(esc(ed.box)).toBe(false)
      atRoot()
      // Every head the climb passed folds again: the outer folds the caret's lines sat under were not
      // opened to show it.
      expect(ed.folded()).toEqual(folds)
      expect(ed.box.value).toBe(root)
      expect(ed.text()).toBe(DEEP)
   })

   it("at the root it is not claimed (D215)", () => {
      const e = new KeyboardEvent("keydown", { key: "Escape", code: "Escape", bubbles: true, cancelable: true })
      ed.box.dispatchEvent(e)
      expect(e.defaultPrevented).toBe(false)
      atRoot()
   })

   it("with the suggestion popup open, Escape only closes the popup (D215)", () => {
      const popup = () => ed.overlay.querySelector<HTMLElement>(".srr-config-suggest")!
      click(at(18, "-"))
      caret(lineEnd(20))
      typeText(ed.box, "\n    re")
      expect(popup().hidden).toBe(false)
      expect(esc(ed.box)).toBe(false)
      expect(popup().hidden).toBe(true)
      expect(ed.scope()?.line).toBe(18)
      expect(steps()).toEqual(["Configuration", "feeds", "0 Alpha"])
      expect(esc(ed.box)).toBe(false)
      expect(ed.scope()?.line).toBe(17)
   })

   it("with a field's card open, Escape only hides the card (D215)", () => {
      const card = () => ed.overlay.querySelector<HTMLElement>(".srr-config-card")
      click(at(18, "-"))
      caret(at(19, "title", 2))
      expect(key(ed.box, { key: " ", code: "Space", ctrlKey: true, shiftKey: true })).toBe(false)
      expect(card()!.hidden).toBe(false)
      expect(esc(ed.box)).toBe(false)
      expect(card()!.hidden).toBe(true)
      expect(ed.scope()?.line).toBe(18)
      expect(steps()).toEqual(["Configuration", "feeds", "0 Alpha"])
      expect(esc(ed.box)).toBe(false)
      expect(ed.scope()?.line).toBe(17)
   })
})

describe("F2", () => {
   it("on a value's text opens its field (D215)", () => {
      caret(at(19, "Alpha", 2))
      expect(f2(ed.box)).toBe(false)
      expect(area()!.value).toBe("Alpha")
   })

   it("on a dash enters its entry (D215)", () => {
      caret(at(25, "-"))
      expect(f2(ed.box)).toBe(false)
      expect(ed.scope()?.line).toBe(25)
      expect(steps()).toEqual(["Configuration", "feeds", "12 Foo"])
   })

   it("on a comment line does nothing (D215)", () => {
      caret(at(24, "note"))
      expect(f2(ed.box)).toBe(true)
      atRoot()
   })

   it("while the box is read-only does nothing (D215)", () => {
      ed.box.readOnly = true
      caret(at(19, "Alpha", 2))
      expect(f2(ed.box)).toBe(true)
      atRoot()
      ed.box.readOnly = false
      expect(f2(ed.box)).toBe(false)
      expect(area()!.value).toBe("Alpha")
   })

   it("in a raw value leaves it, writing it (D215)", () => {
      click(at(19, "title"))
      setValue("Beta")
      expect(f2(area()!)).toBe(false)
      atRoot()
      expect(ed.text()).toBe(TEXT.replace("    title: Alpha\n", "    title: Beta\n"))
   })
})

describe("a refused commit", () => {
   it("stays on Escape and on a step click, with the message, writing nothing (D215)", () => {
      ed.load(TABBED)
      click(at(0, "k"))
      expect(area()!.value).toBe("x")
      setValue("a\nb")
      expect(esc(area()!)).toBe(false)
      expect(area()).not.toBeNull()
      expect(message()).toBe(DECLINED)
      expect(ed.text()).toBe(TABBED)
      expect(steps()).toEqual(["Configuration", "k"])
      step("Configuration").click()
      expect(area()).not.toBeNull()
      expect(message()).toBe(DECLINED)
      expect(ed.el.hidden).toBe(true)
      expect(ed.text()).toBe(TABBED)
      // A value that reads back is written on the next try.
      setValue("fine")
      expect(message()).toBe("")
      expect(esc(area()!)).toBe(false)
      atRoot()
      expect(ed.text()).toBe("k: fine\n  \t# note\nz: end\n")
   })
})

describe("a value holding a carriage return", () => {
   it("opens read-only, and is left unwritten (D215)", () => {
      const doc = 'k: "a\\rb"\nz: end\n'
      ed.load(doc)
      click(at(0, "k"))
      expect(area()!.readOnly).toBe(true)
      expect(message()).toContain("carriage return")
      expect(esc(area()!)).toBe(false)
      atRoot()
      click(at(0, "k"))
      expect(nav.closeValues()).toBe(true)
      atRoot()
      click(at(0, "k"))
      step("Configuration").click()
      atRoot()
      expect(ed.text()).toBe(doc)
   })
})

describe("the spec", () => {
   it("opens in a nested editor whose fields open too; leaving writes it as one undo step (D215)", () => {
      click(at(2, "deals", 1))
      const spec = nav.editor()!
      expect(spec).not.toBe(ed)
      expect(shown()).toEqual([spec.el.closest(".srr-config-value")])
      expect(ed.el.hidden).toBe(true)
      expect(spec.box.getAttribute("aria-label")).toBe("transforms › deals")
      expect(spec.el.querySelector(".srr-config-desc")!.textContent).toContain(NESTED_KEYS)
      expect(steps()).toEqual(["Configuration", "transforms", "deals"])
      sized(spec)
      spec.expandAll()
      expect(spec.text().split("\n")[1]).toBe("prompt: |")

      click(at(1, "prompt", 1, spec), {}, spec)
      expect(area()!.value).toBe("Read the post.\nList the offers.\n")
      expect(area()!.getAttribute("aria-label")).toBe("transforms › deals › prompt")
      expect(steps()).toEqual(["Configuration", "transforms", "deals", "prompt"])
      expect(nav.editor()).toBeNull()
      setValue("Read the post twice.")
      expect(nav.pending()).toBe(true)

      expect(esc(area()!)).toBe(false)
      expect(nav.editor()).toBe(spec)
      expect(document.activeElement).toBe(spec.box)
      expect(readScalar(spec.text(), at(1, "prompt", 0, spec))?.value).toBe("Read the post twice.")
      expect(ed.text()).toBe(TEXT) // written into the spec only, so far
      expect(steps()).toEqual(["Configuration", "transforms", "deals"])

      expect(esc(spec.box)).toBe(false)
      atRoot()
      const t = ed.text()
      const deals = readScalar(t, at(2, "deals"))!.value
      expect(readScalar(deals, deals.indexOf("prompt"))?.value).toBe("Read the post twice.")
      const tail = (s: string) => s.slice(s.indexOf("relevance_profile:"))
      expect(t.startsWith("version: 1\ntransforms:\n  deals: |\n    use: rewrite\n")).toBe(true)
      expect(tail(t)).toBe(tail(TEXT))
      undo()
      expect(ed.text()).toBe(TEXT)
   })

   it("its sections show alone, Escape climbs out of them, and an unchanged spec writes nothing (D215)", () => {
      click(at(2, "deals", 1))
      const spec = nav.editor()!
      sized(spec)
      spec.expandAll()
      click(at(4, "fields", 1, spec), {}, spec)
      expect(spec.scope()?.line).toBe(4)
      expect(spec.box.value).toBe("fields:\n  product: text")
      expect(steps()).toEqual(["Configuration", "transforms", "deals", "fields"])
      expect(spec.box.getAttribute("aria-label")).toBe("transforms › deals › fields")
      // The value's own step goes back to the spec's root.
      step("deals").click()
      expect(spec.scope()).toBeNull()
      expect(nav.editor()).toBe(spec)
      expect(steps()).toEqual(["Configuration", "transforms", "deals"])
      click(at(4, "fields", 1, spec), {}, spec)
      expect(esc(spec.box)).toBe(false)
      expect(spec.scope()).toBeNull()
      expect(spec.box.getAttribute("aria-label")).toBe("transforms › deals")
      expect(esc(spec.box)).toBe(false)
      atRoot()
      expect(ed.text()).toBe(TEXT)
   })
})

// D216: ＋ New entry, in the path row of a section that is a list or a map.
describe("＋ New entry", () => {
   const add = (): HTMLButtonElement | null => nav.el.querySelector<HTMLButtonElement>("button.srr-config-new")
   const adds = (): number => nav.el.querySelectorAll("button.srr-config-new").length

   it("shows ＋ in a list or map section only", () => {
      expect(adds()).toBe(0)
      click(at(17, "feeds", 2))
      expect(adds()).toBe(1)
      expect(add()!.textContent).toBe("＋ New entry")
      expect(add()!.type).toBe("button")
      expect(add()!.getAttribute("aria-label")).toBe("New entry in feeds")
      click(at(18, "-", 0)) // feed 0: a record
      expect(steps()).toEqual(["Configuration", "feeds", "0 Alpha"])
      expect(adds()).toBe(0)
      nav.el.querySelectorAll("button.srr-config-step")[0].dispatchEvent(new MouseEvent("click", { bubbles: true }))
      expect(adds()).toBe(0)
      ed.load(DEEP)
      ed.expandAll()
      click(at(0, "feeds", 2))
      click(at(1, "-", 0))
      click(at(3, "pipe", 1))
      expect(steps()).toEqual(["Configuration", "feeds", "0 Alpha", "pipe"])
      expect(adds()).toBe(1)
      expect(add()!.getAttribute("aria-label")).toBe("New entry in feeds › 0 Alpha › pipe")
   })

   it("＋ adds a feed and opens it, the caret after the first required member (D216)", () => {
      click(at(17, "feeds", 2))
      add()!.click()
      const t = ed.text()
      expect(t).toBe(TEXT.replace("# where\n", "# where\n  - title: \n    url: \n"))
      expect(ed.scope()?.line).toBe(30)
      expect(steps()).toEqual(["Configuration", "feeds", "new"])
      expect(ed.box.value).toBe("  - title: \n    url: ")
      expect(selected()).toBe("")
      expect(ed.box.value.slice(0, ed.box.selectionStart).endsWith("- title: ")).toBe(true)
      expect(add()).toBeNull()
   })

   it("a map entry has its key selected (D216)", () => {
      click(at(1, "transforms", 2))
      expect(add()!.getAttribute("aria-label")).toBe("New entry in transforms")
      add()!.click()
      expect(ed.text()).toContain("  new: |-\n    prompt: \n    fields: \n    template: ")
      expect(selected()).toBe("new")
   })

   it("one undo removes the entry (D216)", () => {
      click(at(17, "feeds", 2))
      add()!.click()
      expect(ed.text()).not.toBe(TEXT)
      undo()
      expect(ed.text()).toBe(TEXT)
   })

   it("disables ＋ while locked (D216)", () => {
      click(at(17, "feeds", 2))
      nav.lock(true)
      expect(add()!.disabled).toBe(true)
      add()!.click()
      expect(ed.text()).toBe(TEXT)
      nav.lock(false)
      expect(add()!.disabled).toBe(false)
      nav.lock(true)
      click(at(17, "feeds", 2))
      nav.lock(false)
   })

   it("does nothing while the box is read-only (D216)", () => {
      click(at(17, "feeds", 2))
      ed.setReadOnly(true)
      add()!.click()
      expect(ed.text()).toBe(TEXT)
   })

   it("works inside an opened spec (D216)", () => {
      click(at(2, "deals", 1))
      const spec = nav.editor()!
      sized(spec)
      spec.expandAll()
      expect(adds()).toBe(0)
      click(at(4, "fields", 1, spec), {}, spec)
      expect(adds()).toBe(1)
      expect(add()!.getAttribute("aria-label")).toBe("New entry in transforms › deals › fields")
      add()!.click()
      expect(spec.text()).toContain("  product: text\n  new:")
      expect(selected(spec)).toBe("new")
      expect(ed.text()).toBe(TEXT)
   })

   // The final review's F2: the undo removes the entry ＋ entered, which drops that scope; the
   // section ＋ was pressed in shows again, as it was.
   it("an undo of ＋ shows the section it was pressed in again, its folds as they were (D216)", () => {
      click(at(17, "feeds", 2))
      ed.collapseAll()
      const folds = ed.folded()
      const view = ed.box.value
      expect(folds.length).toBeGreaterThan(0)
      add()!.click()
      expect(steps()).toEqual(["Configuration", "feeds", "new"])
      undo()
      expect(ed.text()).toBe(TEXT)
      expect(steps()).toEqual(["Configuration", "feeds"])
      expect(ed.scope()?.line).toBe(17)
      expect(ed.folded()).toEqual(folds)
      expect(ed.box.value).toBe(view)
      // The redo brings the entry back in the section, the folds before it kept.
      redo()
      expect(ed.text()).toBe(TEXT.replace("# where\n", "# where\n  - title: \n    url: \n"))
      expect(steps()).toEqual(["Configuration", "feeds"])
      for (const f of folds) expect(ed.folded()).toContain(f)
   })

   // The final review's F3: ＋ writes through edit(), so its redo puts the caret where ＋ did.
   it("a redo of ＋ puts the caret after the first required member again (D216)", () => {
      click(at(17, "feeds", 2))
      add()!.click()
      const caret = TEXT.length + "  - title: ".length
      expect(ed.selection()).toEqual([caret, caret])
      undo()
      redo()
      expect(ed.selection()).toEqual([caret, caret])
   })

   // The final review's F5: a box that takes no write (a spec holding a carriage return opens
   // read-only) shows ＋ disabled, whatever the lock says.
   it("disables ＋ while the box on show is read-only (D216)", () => {
      ed.load('transforms:\n  deals: "prompt: a\\rb\\nfields:\\n  product: text\\n"\n')
      click(at(1, "deals", 1))
      const spec = nav.editor()!
      expect(spec).not.toBe(ed)
      expect(spec.box.readOnly).toBe(true)
      const fields = spec.text().split("\n").indexOf("fields:")
      expect(fields).toBeGreaterThan(0)
      spec.enter(fields)
      expect(steps()).toEqual(["Configuration", "transforms", "deals", "fields"])
      expect(add()!.disabled).toBe(true)
      nav.lock(true)
      nav.lock(false)
      expect(add()!.disabled).toBe(true)
      // The document's box, read-only (as during a Review), shows it disabled too; writable, not.
      expect(esc(spec.box)).toBe(false)
      expect(esc(spec.box)).toBe(false)
      atRoot()
      ed.load(TEXT)
      ed.setReadOnly(true)
      ed.enter(17)
      expect(add()!.disabled).toBe(true)
      ed.setReadOnly(false)
      ed.leave()
      ed.enter(17)
      expect(add()!.disabled).toBe(false)
   })
})

describe("what else moves the view", () => {
   it("an emptied section climbs to its parent (D215)", () => {
      click(at(18, "-"))
      selectAll(ed.box)
      del(ed.box)
      expect(ed.scope()?.line).toBe(17)
      expect(steps()).toEqual(["Configuration", "feeds"])
      const ls = TEXT.split("\n")
      expect(ed.text()).toBe([...ls.slice(0, 18), "", ...ls.slice(24)].join("\n"))
   })

   it("inside a section, an undo of a change made at the root goes to the root (D215)", () => {
      caret(lineEnd(0))
      typeText(ed.box, "0")
      click(at(17, "feeds", 1))
      expect(ed.scope()?.line).toBe(17)
      undo()
      atRoot()
      expect(ed.text()).toBe(TEXT)
      expect(ed.box.getAttribute("aria-label")).toBe("Configuration document (YAML)")
   })

   it("a load closes the open values unwritten and shows the root (D215)", () => {
      click(at(2, "deals", 1))
      const spec = nav.editor()!
      sized(spec)
      spec.expandAll()
      click(at(1, "prompt", 1, spec), {}, spec)
      setValue("changed")
      ed.load(TABBED)
      atRoot()
      expect(nav.field.children).toHaveLength(1)
      expect(nav.pending()).toBe(false)
      expect(ed.text()).toBe(TABBED)
   })

   it("a load under a value opened in a section is one move, as one opened at the root (D215)", () => {
      const moves: string[] = []
      nav.onMove(() => moves.push(steps().join(" › ")))
      click(at(18, "-"))
      click(at(19, "title"))
      moves.length = 0
      ed.load(TEXT)
      atRoot()
      expect(moves).toEqual(["Configuration"])
      ed.expandAll()
      click(at(19, "title"))
      moves.length = 0
      ed.load(TEXT)
      atRoot()
      expect(moves).toEqual(["Configuration"])
   })

   it("climbing and a path step skip a head with no region: a compact list's key (D215)", () => {
      ed.load(COMPACT)
      ed.expandAll()
      click(at(4, "-"))
      expect(ed.scope()?.line).toBe(4)
      expect(steps()).toEqual(["Configuration", "feeds", "0 Alpha", "pipe", "1"])
      // `pipe:` would show its own line alone: the climb goes on to the feed, the caret on the item.
      expect(esc(ed.box)).toBe(false)
      expect(ed.scope()?.line).toBe(1)
      expect(steps()).toEqual(["Configuration", "feeds", "0 Alpha"])
      expect(ed.caret()).toBe(lineStart(4))
      // Its step, from the item, as Escape.
      click(at(4, "-"))
      step("pipe").click()
      expect(ed.scope()?.line).toBe(1)
      expect(steps()).toEqual(["Configuration", "feeds", "0 Alpha"])
      // Two steps up, from the item: the feed. The entry on the way is the item itself, as an Escape
      // that passes `pipe:` over leaves it, so the caret goes on the item's line.
      click(at(4, "-"))
      step("0 Alpha").click()
      expect(ed.scope()?.line).toBe(1)
      expect(ed.caret()).toBe(lineStart(4))
      // Three: `feeds`, the caret on the feed's line.
      click(at(4, "-"))
      step("feeds").click()
      expect(ed.scope()?.line).toBe(0)
      expect(ed.caret()).toBe(lineStart(1))
      // Its step, from a value opened at the root under it: the feed again.
      step("Configuration").click()
      click(at(5, "arg"))
      expect(area()!.value).toBe("y")
      expect(steps()).toEqual(["Configuration", "feeds", "0 Alpha", "pipe", "1", "arg"])
      step("pipe").click()
      expect(area()).toBeNull()
      expect(ed.scope()?.line).toBe(1)
      expect(steps()).toEqual(["Configuration", "feeds", "0 Alpha"])
      expect(ed.text()).toBe(COMPACT)
   })

   it("a value written past its section's last line keeps the section, its scroll and the caret (D215)", () => {
      // A kept block (`|+`) whose blank line ends the entry: the scalar runs past the region's last
      // non-blank line, so its write is not inside the span, and the editor drops the scope.
      const keep = [
         "categories:", // 0
         "  - id: 3", // 1
         "    path: AI/Agents",
         "    description: |+", // 3
         "      Agents that act.", // 4
         "",
         "feeds:", // 6
         "  - id: 0",
         "    title: Alpha",
         "",
      ].join("\n")
      ed.load(keep)
      ed.expandAll()
      click(at(1, "-"))
      expect(ed.scope()?.line).toBe(1)
      const path = steps()
      ed.box.scrollTop = 20
      click(at(3, "description"))
      expect(area()!.value).toBe("Agents that act.\n\n")
      // Hidden, the box loses its scroll in a browser.
      ed.box.scrollTop = 0
      setValue("Agents that act now.\n\n")
      expect(esc(area()!)).toBe(false)
      expect(area()).toBeNull()
      expect(ed.text()).toBe(keep.replace("Agents that act.", "Agents that act now."))
      expect(ed.scope()?.line).toBe(1)
      expect(steps()).toEqual(path)
      expect(ed.box.scrollTop).toBe(20)
      expect(document.activeElement).toBe(ed.box)
      // The write left the caret after the value, past the section's last line: it goes to the
      // nearest place the section holds, that line's end.
      expect(ed.caret()).toBe(lineEnd(4))
      undo()
      expect(ed.text()).toBe(keep)
   })

   it("the label follows edits: a feed's title edited in its section renames its step (D215)", () => {
      click(at(18, "-"))
      caret(at(19, "Alpha", 5))
      typeText(ed.box, "bet")
      expect(steps()).toEqual(["Configuration", "feeds", "0 Alphabet"])
      expect(ed.box.getAttribute("aria-label")).toBe("Configuration: feeds › 0 Alphabet")
      // The section's own key renamed: its path is read again from its head line.
      step("feeds").click()
      caret(at(17, "feeds", 5))
      typeText(ed.box, "x")
      expect(ed.scope()?.line).toBe(17)
      expect(steps()).toEqual(["Configuration", "feedsx"])
      expect(ed.box.getAttribute("aria-label")).toBe("Configuration: feedsx")
   })
})

describe("hover", () => {
   // The door's highlight: the text of each range in it.
   const doors = () =>
      [...(registry.get("srr-config-door") ?? [])].map((r) => {
         const range = document.createRange()
         range.setStart(r.startContainer, r.startOffset)
         range.setEnd(r.endContainer, r.endOffset)
         return range.toString()
      })
   const onDoor = () => ed.el.classList.contains("srr-config-on-door")

   it("underlines the door under the pointer and gives it the pointer, until it leaves the door (D215)", () => {
      hover(at(19, "title", 2))
      expect(doors()).toEqual(["title"])
      expect(onDoor()).toBe(true)
      hover(at(19, "Alpha", 1))
      expect(doors()).toEqual([])
      expect(onDoor()).toBe(false)
      hover(at(18, "-"))
      expect(doors()).toEqual(["  -"])
      hover(lineStart(18))
      expect(doors()).toEqual(["  -"])
      // Alt (the browser's caret) and a button held (a drag) show none.
      hover(at(17, "feeds"), { altKey: true })
      expect(doors()).toEqual([])
      expect(onDoor()).toBe(false)
      hover(at(17, "feeds"), { buttons: 1 })
      expect(doors()).toEqual([])
      // Nor any other modifier: such a click is not a door's.
      for (const mod of ["ctrlKey", "metaKey", "shiftKey"] as const) {
         hover(at(17, "feeds"))
         expect(doors()).toEqual(["feeds"])
         hover(at(17, "feeds"), { [mod]: true })
         expect(doors()).toEqual([])
         expect(onDoor()).toBe(false)
      }
      // The pointer leaving, Alt pressed and a change clear it.
      hover(at(17, "feeds"))
      expect(doors()).toEqual(["feeds"])
      ed.box.dispatchEvent(new PointerEvent("pointerleave", { pointerType: "mouse" }))
      expect(doors()).toEqual([])
      expect(onDoor()).toBe(false)
      hover(at(17, "feeds"))
      key(ed.box, { key: "Alt", code: "AltLeft", altKey: true })
      expect(doors()).toEqual([])
      expect(onDoor()).toBe(false)
      for (const [k, code, mod] of [
         ["Control", "ControlLeft", "ctrlKey"],
         ["Meta", "MetaLeft", "metaKey"],
         ["Shift", "ShiftLeft", "shiftKey"],
      ] as const) {
         hover(at(17, "feeds"))
         expect(doors()).toEqual(["feeds"])
         key(ed.box, { key: k, code, [mod]: true })
         expect(doors()).toEqual([])
         expect(onDoor()).toBe(false)
      }
      hover(at(17, "feeds"))
      caret(lineEnd(0))
      typeText(ed.box, "0")
      expect(doors()).toEqual([])
      expect(onDoor()).toBe(false)
   })

   it("a placement clears it: a scroll moves the text from under a resting pointer (D215)", () => {
      hover(at(17, "feeds"))
      expect(doors()).toEqual(["feeds"])
      expect(onDoor()).toBe(true)
      ed.box.scrollTop = 20
      ed.box.dispatchEvent(new Event("scroll"))
      expect(doors()).toEqual([])
      expect(onDoor()).toBe(false)
   })
})

describe("the API", () => {
   it("pending, closeValues and onMove (D215)", () => {
      const moves: string[] = []
      const off = nav.onMove(() => moves.push(steps().join(" › ")))
      expect(nav.pending()).toBe(false)
      expect(nav.closeValues()).toBe(true) // none open
      expect(moves).toEqual([])

      click(at(18, "-"))
      click(at(19, "title"))
      expect(moves).toEqual(["Configuration › feeds › 0 Alpha", "Configuration › feeds › 0 Alpha › title"])
      expect(nav.pending()).toBe(false)
      setValue("Beta")
      expect(nav.pending()).toBe(true)
      expect(nav.closeValues()).toBe(true)
      expect(area()).toBeNull()
      expect(nav.pending()).toBe(false)
      expect(nav.editor()).toBe(ed)
      expect(ed.text()).toBe(TEXT.replace("    title: Alpha\n", "    title: Beta\n"))
      expect(moves.at(-1)).toBe("Configuration › feeds › 0 Beta")
      expect(moves).toHaveLength(3)

      // A refusal: false, and the value stays.
      ed.load(TABBED)
      click(at(0, "k"))
      setValue("a\nb")
      expect(nav.closeValues()).toBe(false)
      expect(area()).not.toBeNull()
      expect(message()).toBe(DECLINED)
      expect(nav.pending()).toBe(true)
      setValue("fine")
      expect(nav.closeValues()).toBe(true)
      expect(ed.text()).toBe("k: fine\n  \t# note\nz: end\n")

      // One action that crosses several levels is one move: a value left and a section entered.
      ed.load(TEXT)
      ed.expandAll()
      click(at(18, "-"))
      click(at(19, "title"))
      moves.length = 0
      step("feeds").click()
      expect(moves).toEqual(["Configuration › feeds"])

      // Unsubscribed, it hears no more.
      const n = moves.length
      off()
      click(at(19, "title"))
      expect(area()).not.toBeNull()
      expect(moves).toHaveLength(n)
   })

   it("focus gives the focus to the box on show: the editor's, an open value's, a spec's nested editor (D215)", () => {
      const outside = document.body.appendChild(document.createElement("button"))
      outside.focus()
      nav.focus()
      expect(document.activeElement).toBe(ed.box)

      click(at(19, "title"))
      outside.focus()
      nav.focus()
      expect(document.activeElement).toBe(area())
      expect(esc(area()!)).toBe(false)

      click(at(2, "deals", 1))
      const spec = nav.editor()!
      expect(spec).not.toBe(ed)
      outside.focus()
      nav.focus()
      expect(document.activeElement).toBe(spec.box)
      expect(ed.text()).toBe(TEXT)
   })

   it("closeValues with the focus outside the value leaves the focus there (D215)", () => {
      const outside = document.body.appendChild(document.createElement("button"))
      ed.box.scrollTop = 40
      click(at(19, "title"))
      setValue("Beta")
      ed.box.scrollTop = 0
      outside.focus()
      expect(nav.closeValues()).toBe(true)
      atRoot()
      expect(document.activeElement).toBe(outside)
      expect(ed.box.scrollTop).toBe(40)
      expect(ed.text()).toBe(TEXT.replace("    title: Alpha\n", "    title: Beta\n"))
   })

   it("an edit that leaves the box's name as it was does not set it again (D215)", () => {
      click(at(18, "-"))
      expect(ed.box.getAttribute("aria-label")).toBe("Configuration: feeds › 0 Alpha")
      const set = vi.spyOn(ed.box, "setAttribute")
      caret(lineEnd(20))
      typeText(ed.box, "x")
      expect(ed.text()).toContain("    url: https://a.example.com/feedx\n")
      expect(set.mock.calls.filter(([name]) => name === "aria-label")).toEqual([])
      // One that renames it does.
      caret(lineEnd(19))
      typeText(ed.box, "!")
      expect(set.mock.calls.filter(([name]) => name === "aria-label")).toEqual([
         ["aria-label", "Configuration: feeds › 0 Alpha!"],
      ])
   })

   it("dispose closes the values unwritten, shows the whole document and stops acting (D215)", () => {
      click(at(18, "-"))
      click(at(19, "title"))
      setValue("Beta")
      nav.dispose()
      expect(nav.field.children).toHaveLength(1)
      expect(ed.el.hidden).toBe(false)
      expect(ed.scope()).toBeNull()
      expect(ed.text()).toBe(TEXT)
      expect(ed.box.getAttribute("aria-label")).toBe("Configuration document (YAML)")
      click(at(17, "feeds", 1))
      expect(ed.scope()).toBeNull()
      expect(() => nav.dispose()).not.toThrow()
   })
})
