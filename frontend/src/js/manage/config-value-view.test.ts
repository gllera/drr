// manage/config-value-view.test.ts — the configuration editor's value view (D215): a text value
// opened in place, raw; commit() writes it back through the scalar codec as one undo step (D214's rules:
// an unchanged value writes nothing, a value that would not read back is refused with a message, a
// carriage return opens read-only); a prose node wraps and is written folded; a node holding YAML
// opens a nested folding editor colored over its schema, with its cards. jsdom lays nothing out.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest"

import { foldEditor, type FoldEditor } from "./config-editor"
import { readScalar } from "./config-scalar"
import { nodeAt } from "./config-schema"
import { pathAt, scan } from "./config-syntax"
import { valueView, type ValueView } from "./config-value-view"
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
   '  - title: "a \\"b\\""', // 29
   "",
].join("\n")

class FakeHighlight extends Set<AbstractRange> {
   priority = 0
}

let ed: FoldEditor
let view: ValueView | null
let changes: number

beforeEach(() => {
   vi.stubGlobal("Highlight", FakeHighlight)
   vi.stubGlobal("CSS", { highlights: new Map<string, FakeHighlight>() })
   ed = foldEditor()
   ed.load(TEXT)
   document.body.append(ed.el)
   ed.expandAll()
   view = null
   changes = 0
   ed.onChange(() => changes++)
})
afterEach(() => {
   view?.dispose()
   ed.dispose()
   document.body.replaceChildren()
   vi.unstubAllGlobals()
})

const lineStart = (t: string, l: number): number => t.split("\n").slice(0, l).join("\n").length + (l > 0 ? 1 : 0)
// Opens the view on the value of 0-based line l of the text now in `ed`, as the navigation would read it.
const open = (l: number, col = 6): ValueView => {
   const text = ed.text()
   const sc = readScalar(text, lineStart(text, l) + col)!
   expect(sc).not.toBeNull()
   const node = nodeAt(SCHEMA, pathAt(scan(text, SCHEMA), sc.from))
   view = valueView(ed, { text, sc, node }, { label: "path", steps: STEPS })
   document.body.append(view.el)
   return view
}
const area = (v: ValueView) => v.el.querySelector<HTMLTextAreaElement>("textarea.srr-config-value-text")!
const msg = (v: ValueView) => v.el.querySelector<HTMLElement>(".srr-config-value-err")!
const setValue = (v: ValueView, s: string): void => {
   const ta = area(v)
   ta.value = s
   ta.dispatchEvent(new Event("input", { bubbles: true }))
}
const undo = (): void => {
   ed.box.dispatchEvent(
      new KeyboardEvent("keydown", { key: "z", code: "KeyZ", ctrlKey: true, bubbles: true, cancelable: true }),
   )
}

describe("the field", () => {
   it("a text value opens raw (D215)", () => {
      const v = open(29)
      const ta = area(v)
      expect(ta.value).toBe('a "b"')
      expect(ta.wrap).toBe("off")
      expect(ta.getAttribute("aria-label")).toBe("path")
      expect(ta.getAttribute("spellcheck")).toBe("false")
      expect(ta.getAttribute("autocapitalize")).toBe("off")
      expect(ta.getAttribute("autocomplete")).toBe("off")
      expect(ta.hasAttribute("rows")).toBe(false)
      expect(v.editor).toBeNull()
      expect(v.paint).toBeNull()
      expect(v.el.matches("div.srr-config-value")).toBe(true)
      expect(msg(v).getAttribute("role")).toBe("alert")
      expect(msg(v).textContent).toBe("")
   })

   it("pending is true only after an edit (D215)", () => {
      const v = open(25)
      expect(v.pending()).toBe(false)
      setValue(v, "Bar")
      expect(v.pending()).toBe(true)
      setValue(v, "Foo")
      expect(v.pending()).toBe(false)
   })
})

describe("commit", () => {
   it("an unchanged value writes nothing (D215)", () => {
      const v = open(28)
      expect(area(v).value).toBe("https://g.example.com/rss")
      expect(v.commit()).toBe("unchanged")
      expect(ed.text()).toBe(TEXT)
      expect(changes).toBe(0)
      undo()
      expect(ed.text()).toBe(TEXT)
   })

   it("a changed value is one undo step (D215)", () => {
      const v = open(25)
      setValue(v, "Foo 🔥 bar")
      expect(v.commit()).toBe("written")
      expect(ed.text()).toBe(TEXT.replace("    title: Foo\n", "    title: Foo 🔥 bar\n"))
      expect(changes).toBe(1)
      expect(v.commit()).toBe("unchanged") // spent: never twice
      expect(changes).toBe(1)
      undo()
      expect(ed.text()).toBe(TEXT)
   })

   it("writes in the style the value needs, keeping the line's comment (D215)", () => {
      const v = open(28)
      setValue(v, "two\nlines")
      expect(v.commit()).toBe("written")
      expect(ed.text()).toContain("  - title: Gamma\n    url: |- # where\n      two\n      lines\n")
      expect(readScalar(ed.text(), lineStart(ed.text(), 28))?.value).toBe("two\nlines")
   })

   it("a prose value wraps and is written folded within 100 columns (D215)", () => {
      const long = Array.from({ length: 30 }, (_, i) => ["agents", "that", "act", "on", "their", "own"][i % 6]).join(
         " ",
      )
      const v = open(15, 20)
      const ta = area(v)
      expect(ta.wrap).toBe("soft")
      expect(ta.getAttribute("spellcheck")).toBe("true")
      expect(ta.classList.contains("srr-config-value-prose")).toBe(true)
      setValue(v, long)
      expect(v.commit()).toBe("written")
      const t = ed.text()
      expect(t).toContain("    description: >-\n      agents that act")
      for (const l of t.split("\n")) expect([...l].length).toBeLessThanOrEqual(100)
      expect(readScalar(t, lineStart(t, 15))?.value).toBe(long)
   })

   // replace writes nothing while the parent is read-only (a Review in flight) or composing: the value
   // is not written, so it stays, refused with a message, and is written once the parent takes it.
   it("a parent that cannot take the write now refuses it, the value kept (D215)", () => {
      const v = open(25)
      setValue(v, "Bar")
      ed.setReadOnly(true)
      expect(v.commit()).toBe("refused")
      expect(msg(v).textContent).toBe("This value could not be written now. Try again.")
      expect(ed.text()).toBe(TEXT)
      expect(changes).toBe(0)
      expect(v.pending()).toBe(true)
      ed.setReadOnly(false)
      expect(v.commit()).toBe("written")
      expect(ed.text()).toBe(TEXT.replace("    title: Foo\n", "    title: Bar\n"))
      expect(changes).toBe(1)
   })

   it("a parent that moved since the target was read is left alone (D215)", () => {
      const v = open(25)
      setValue(v, "Bar")
      ed.replace(0, 0, "# x\n")
      const moved = ed.text()
      expect(v.commit()).toBe("unchanged")
      expect(ed.text()).toBe(moved)
   })
})

describe("a value that would not read back", () => {
   it("is refused with the message, the text byte for byte as it was (D215)", () => {
      // A line whose leading whitespace holds a tab, valid after a plain value only.
      const doc = "k: x\n  \t# note\nz: end\n"
      ed.load(doc)
      const v = open(0, 3)
      setValue(v, "a\nb")
      expect(v.commit()).toBe("refused")
      expect(msg(v).textContent).toBe("This value cannot be written here as typed. Edit it in the text instead.")
      expect(ed.text()).toBe(doc)
      expect(changes).toBe(1) // the load's
      // The message clears on the next input; a value that reads back is written.
      setValue(v, "fine")
      expect(msg(v).textContent).toBe("")
      expect(v.commit()).toBe("written")
      expect(ed.text()).toBe("k: fine\n  \t# note\nz: end\n")
   })
})

describe("a value holding a carriage return", () => {
   const CR =
      "This value holds a carriage return, which the field would write as a line break. Edit it in the text instead."

   it("opens read-only and refuses (D215)", () => {
      const doc = 'k: "a\\rb"\nz: end\n'
      ed.load(doc)
      const v = open(0, 4)
      expect(msg(v).textContent).toBe(CR)
      expect(area(v).readOnly).toBe(true)
      expect(v.commit()).toBe("refused")
      // Even a field changed by a script writes nothing: an edit elsewhere in it would lose the "\r".
      setValue(v, "a\nb!")
      expect(msg(v).textContent).toBe("")
      expect(v.commit()).toBe("refused")
      expect(msg(v).textContent).toBe(CR)
      expect(ed.text()).toBe(doc)
      expect(changes).toBe(1) // the load's
   })

   it("a spec holding one opens its nested editor read-only (D215)", () => {
      const doc = 'transforms:\n  deals: "use: rewrite\\rprompt: x"\n'
      ed.load(doc)
      ed.expandAll()
      const v = open(1, 4)
      expect(v.editor!.box.readOnly).toBe(true)
      expect(msg(v).textContent).toBe(CR)
      expect(v.commit()).toBe("refused")
      expect(ed.text()).toBe(doc)
   })
})

describe("a value holding YAML", () => {
   it("opens a nested editor with colors and cards (D215)", () => {
      const v = open(2, 4)
      expect(area(v)).toBeNull()
      expect(v.editor).not.toBeNull()
      expect(v.paint).not.toBeNull()
      expect(v.el.querySelector(".srr-config-paint")).not.toBeNull()
      expect(v.el.querySelector(".srr-config-card")).not.toBeNull()
      const inner = v.editor!
      expect(inner.box.getAttribute("aria-label")).toBe("path")
      expect(inner.text()).toBe(
         TEXT.split("\n")
            .slice(3, 11)
            .map((l) => l.slice(4) + "\n")
            .join(""),
      )
      expect(v.pending()).toBe(false)
      expect(v.commit()).toBe("unchanged")
      expect(ed.text()).toBe(TEXT)
      // An edit: the spec is written as a literal block, no other byte changed.
      inner.replace(inner.text().length, inner.text().length, "extra: 1\n")
      expect(v.pending()).toBe(true)
      expect(v.commit()).toBe("written")
      expect(ed.text()).toBe(TEXT.replace("      <p>{{.product}}</p>\n", "      <p>{{.product}}</p>\n    extra: 1\n"))
      undo()
      expect(ed.text()).toBe(TEXT)
   })

   it("disposing twice releases the editor, paint and cards once (D215)", () => {
      const v = open(2, 4)
      const inner = vi.spyOn(v.editor!, "dispose")
      const paint = vi.spyOn(v.paint!, "dispose")
      expect(v.el.querySelector(".srr-config-card")).not.toBeNull()
      v.dispose()
      expect(() => v.dispose()).not.toThrow()
      expect(inner).toHaveBeenCalledTimes(1)
      expect(paint).toHaveBeenCalledTimes(1)
      expect(v.el.querySelector(".srr-config-card")).toBeNull()
      view = null // already disposed
   })
})
