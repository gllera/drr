// manage/config-outline-view.test.ts — the configuration outline's DOM view
// (D205): closed blocks, lazy boxes, edits that replace no node,
// the open state across a load, and reveal.
import { describe, expect, it, vi } from "vitest"
import { outlineView } from "./config-outline-view"

const DOC = [
   "# drr configuration",
   "# edited with `drr store edit`",
   "# one document",
   "",
   "version: 1",
   "recipes:",
   "  default:",
   "    ingest: rss",
   '    pipe: ""',
   "  X:",
   "    ingest: rss",
   "transforms:",
   "  deals: |",
   "    # Output",
   "    - one",
   "    key: value",
   "categories:",
   "  - id: 3",
   "    path: AI/Agents",
   "  - path: Science",
   "# was: 'old profile'",
   "relevance_profile: 'It''s me'",
   "category_sources:",
   "  tags:",
   "    - ai",
   "  feeds:",
   "    - 1",
   "feeds:",
   "  - id: 0",
   "    title: Alpha",
   "    url: https://a.example.com/feed",
   "  # was: Beta old",
   "  - id: 12",
   '    title: "Beta \\"B\\""',
   "  - title: Gamma",
   "    url: https://g.example.com/rss",
   "",
].join("\n")

function mount(text = DOC) {
   const onInput = vi.fn()
   const v = outlineView(onInput)
   v.load(text)
   document.body.append(v.el)
   return { v, onInput }
}
const secs = (v: { el: HTMLElement }) => [...v.el.querySelectorAll<HTMLDetailsElement>("details.srr-config-sec")]
const sec = (v: { el: HTMLElement }, key: string) =>
   v.el.querySelector<HTMLDetailsElement>(`details.srr-config-sec[data-key="${key}"]`)!
const entry = (v: { el: HTMLElement }, key: string) =>
   sec(v, key.split("/")[0]).querySelector<HTMLDetailsElement>(
      `details.srr-config-entry[data-key="${key.split("/")[1]}"]`,
   )!
const sumText = (d: HTMLElement) => d.querySelector(":scope > summary")!.textContent
function open(d: HTMLDetailsElement) {
   d.open = true
   d.dispatchEvent(new Event("toggle"))
}
function type(box: HTMLTextAreaElement, value: string) {
   box.value = value
   box.dispatchEvent(new Event("input"))
}

describe("outline view", () => {
   it("renders closed sections with their summaries, and no box before a block opens", () => {
      const { v } = mount()
      expect(secs(v).map((s) => s.dataset.key)).toEqual([
         "#about",
         "version",
         "recipes",
         "transforms",
         "categories",
         "relevance_profile",
         "category_sources",
         "feeds",
      ])
      expect(secs(v).every((s) => !s.open)).toBe(true)
      expect(sumText(sec(v, "feeds"))).toBe("feeds (3)")
      expect(sumText(sec(v, "#about"))).toBe("About this document")
      expect(v.el.querySelector("pre.srr-config-head")!.textContent).toContain("recipes:")
      expect(v.el.querySelectorAll("textarea").length).toBe(0)
      const e = entry(v, "feeds/id:0")
      expect(e.querySelector("summary > span.label")!.textContent).toBe("0 Alpha")
      expect(e.querySelector("summary > span.detail")!.textContent).toBe("https://a.example.com/feed")
   })

   it("text() is the loaded text, byte for byte, and follows an edit in a box", () => {
      const { v, onInput } = mount()
      expect(v.text()).toBe(DOC)
      const e = entry(v, "feeds/id:0")
      open(e)
      const box = e.querySelector("textarea")!
      expect(box.value).toContain("title: Alpha")
      type(box, box.value.replace("Alpha", "Alpha2"))
      expect(v.text()).toBe(DOC.replace("title: Alpha\n", "title: Alpha2\n"))
      expect(e.querySelector("span.label")!.textContent).toBe("0 Alpha2")
      expect(onInput).toHaveBeenCalledTimes(1)
   })

   it("typing replaces no node and re-splits nothing", () => {
      const big =
         DOC.replace(/feeds:[\s\S]*$/, "feeds:\n") +
         Array.from(
            { length: 3400 },
            (_, i) => `  - id: ${i}\n    title: T${i}\n    url: https://e.example.com/${i}\n`,
         ).join("")
      const { v } = mount(big)
      expect(big.split("\n").length).toBeGreaterThan(10000)
      v.expandAll()
      const boxes = [...v.el.querySelectorAll("textarea")]
      const count = secs(v).length
      const nodes = v.el.querySelectorAll("*").length
      const b = boxes[boxes.length - 5]
      type(b, "zzz: 1\n" + b.value)
      expect(boxes.every((x) => x.isConnected)).toBe(true)
      expect(secs(v).length).toBe(count)
      expect(v.el.querySelectorAll("*").length).toBe(nodes)
      expect(v.text()).toContain("zzz: 1\n")
   })

   it("rows follow the line count", () => {
      const { v } = mount()
      const e = entry(v, "feeds/id:0")
      open(e)
      const box = e.querySelector("textarea")!
      const rows = box.rows
      expect(rows).toBe(4) // three lines and the empty one after the final newline
      type(box, box.value + "\n\n")
      expect(box.rows).toBe(rows + 2)
      type(box, "a\nb\n")
      expect(box.rows).toBe(3)
   })

   it("load keeps the open state by key across a re-split", () => {
      const { v } = mount()
      open(sec(v, "feeds"))
      open(entry(v, "feeds/id:12"))
      v.load(v.text() + "  - title: New\n")
      expect(sec(v, "feeds").open).toBe(true)
      expect(entry(v, "feeds/id:12").open).toBe(true)
      expect(entry(v, "feeds/id:12").querySelector("textarea")).not.toBeNull()
      expect(entry(v, "feeds/id:0").open).toBe(false)
      expect(sumText(sec(v, "feeds"))).toBe("feeds (4)")
   })

   it("expandAll and collapseAll open and close every block", () => {
      const { v } = mount()
      v.expandAll()
      const all = [...v.el.querySelectorAll<HTMLDetailsElement>("details")]
      expect(all.every((d) => d.open)).toBe(true)
      expect(v.el.querySelectorAll("textarea").length).toBeGreaterThan(8)
      v.collapseAll()
      expect(all.every((d) => !d.open)).toBe(true)
      v.load(v.text())
      expect(all.length && [...v.el.querySelectorAll<HTMLDetailsElement>("details")].every((d) => !d.open)).toBe(true)
   })

   it("reveal opens the entry and selects the line; a head line opens the section; out of range is false", () => {
      const { v } = mount()
      const line = DOC.split("\n").indexOf("    title: Alpha") + 1
      expect(v.reveal(line)).toBe(true)
      const e = entry(v, "feeds/id:0")
      expect(sec(v, "feeds").open).toBe(true)
      expect(e.open).toBe(true)
      const box = e.querySelector("textarea")!
      expect(box.value.slice(box.selectionStart, box.selectionEnd)).toBe("    title: Alpha")

      const head = DOC.split("\n").indexOf("recipes:") + 1
      expect(v.reveal(head)).toBe(true)
      expect(sec(v, "recipes").open).toBe(true)

      const about = v.reveal(2)
      expect(about).toBe(true)
      const ab = sec(v, "#about").querySelector("textarea")!
      expect(ab.value.slice(ab.selectionStart, ab.selectionEnd)).toBe("# edited with `drr store edit`")

      expect(v.reveal(0)).toBe(false)
      expect(v.reveal(100000)).toBe(false)
   })

   it("reveal focuses without scrolling and centres the line in the outline", () => {
      const { v } = mount()
      const line = DOC.split("\n").indexOf("    title: Alpha") + 1
      v.reveal(line) // creates and opens the box
      const e = entry(v, "feeds/id:0")
      const box = e.querySelector("textarea")!
      const focus = vi.spyOn(box, "focus")
      vi.spyOn(box, "getBoundingClientRect").mockReturnValue({ top: 1000 } as DOMRect)
      vi.spyOn(v.el, "getBoundingClientRect").mockReturnValue({ top: 100 } as DOMRect)
      Object.defineProperty(v.el, "clientHeight", { configurable: true, value: 400 })
      const cs = vi
         .spyOn(window, "getComputedStyle")
         .mockReturnValue({ lineHeight: "20px", paddingTop: "5px" } as CSSStyleDeclaration)
      v.el.scrollTop = 0
      v.reveal(line) // line 2 of the entry
      cs.mockRestore()
      expect(focus).toHaveBeenCalledWith({ preventScroll: true })
      // 1000 - 100 + 0 + 5 + 1 * 20 - 400 / 2 = 725
      expect(v.el.scrollTop).toBe(725)
   })

   it("an emptied box reads (empty) and leaves its section's count at once", () => {
      const { v } = mount()
      const e = entry(v, "feeds/id:12")
      open(e)
      type(e.querySelector("textarea")!, "  \n")
      expect(e.querySelector("summary > span.label")!.textContent).toBe("(empty)")
      expect(e.querySelector("summary > span.detail")!.textContent).toBe("")
      expect(sumText(sec(v, "feeds"))).toBe("feeds (2)")
   })

   it("each box is named by its section and its summary, and the name follows an edit", () => {
      const { v } = mount()
      const e = entry(v, "feeds/id:0")
      open(e)
      const box = e.querySelector("textarea")!
      expect(box.getAttribute("aria-label")).toBe("feeds: 0 Alpha")
      type(box, box.value.replace("Alpha", "Alpha2"))
      expect(box.getAttribute("aria-label")).toBe("feeds: 0 Alpha2")
      open(sec(v, "version"))
      const ver = sec(v, "version").querySelector("textarea")!
      expect(ver.getAttribute("aria-label")).toBe("version: 1")
      type(ver, "version: 2\n")
      expect(ver.getAttribute("aria-label")).toBe("version: 2")
      open(sec(v, "#about"))
      expect(sec(v, "#about").querySelector("textarea")!.getAttribute("aria-label")).toBe("About this document")
   })

   it("an anchor stays on its entry's line after an edit elsewhere; after a re-split it takes the document's line", () => {
      const { v } = mount()
      const rows = DOC.split("\n")
      const n = rows.indexOf('    title: "Beta \\"B\\""') + 1
      const go = v.anchor(n)!
      expect(go).not.toBeNull()
      expect(v.anchor(0)).toBeNull()
      expect(v.anchor(100000)).toBeNull()
      const a = entry(v, "feeds/id:0")
      open(sec(v, "feeds"))
      open(a)
      const ab = a.querySelector("textarea")!
      type(ab, ab.value.replace("    title: Alpha\n", "    title: Alpha\n    tags: [x]\n"))
      go(true)
      const b = entry(v, "feeds/id:12").querySelector("textarea")!
      expect(document.activeElement).toBe(b)
      expect(b.value.slice(b.selectionStart, b.selectionEnd)).toBe('    title: "Beta \\"B\\""')
      go(false)
      expect(b.selectionStart).toBe(b.value.indexOf("    title"))
      expect(b.selectionEnd).toBe(b.selectionStart)
      // A re-split drops the anchored entry: the anchor goes to line n of the text now, as reveal does.
      v.load(v.text())
      go(true)
      const b2 = entry(v, "feeds/id:12").querySelector("textarea")!
      expect(b2.value.slice(b2.selectionStart, b2.selectionEnd)).toBe("  - id: 12")
   })

   it("reveal with select false puts a collapsed caret at the line's start", () => {
      const { v } = mount()
      const line = DOC.split("\n").indexOf("    title: Alpha") + 1
      expect(v.reveal(line, false)).toBe(true)
      const box = entry(v, "feeds/id:0").querySelector("textarea")!
      expect(box.selectionStart).toBe(box.value.indexOf("    title: Alpha"))
      expect(box.selectionEnd).toBe(box.selectionStart)
   })

   it("openWhere opens each block whose text matches, with its section, and leaves the others", () => {
      const { v } = mount()
      open(sec(v, "recipes"))
      v.openWhere((t) => t.includes("Beta") || t.includes("edited with") || t.startsWith("category_sources:"))
      expect(sec(v, "feeds").open).toBe(true)
      expect(entry(v, "feeds/id:12").open).toBe(true)
      expect(entry(v, "feeds/id:12").querySelector("textarea")).not.toBeNull()
      expect(entry(v, "feeds/id:0").open).toBe(false)
      expect(sec(v, "#about").open).toBe(true)
      expect(sec(v, "category_sources").open).toBe(true) // its head matched
      expect(entry(v, "category_sources/tags").open).toBe(false)
      expect(sec(v, "recipes").open).toBe(true)
      expect(sec(v, "transforms").open).toBe(false)
      v.load(v.text())
      expect(entry(v, "feeds/id:12").open).toBe(true) // kept by key, as a click keeps it
   })

   it("setReadOnly applies to boxes that exist and boxes created later", () => {
      const { v } = mount()
      open(entry(v, "feeds/id:0"))
      v.setReadOnly(true)
      expect(entry(v, "feeds/id:0").querySelector("textarea")!.readOnly).toBe(true)
      open(entry(v, "feeds/id:12"))
      expect(entry(v, "feeds/id:12").querySelector("textarea")!.readOnly).toBe(true)
      v.setReadOnly(false)
      expect(entry(v, "feeds/id:12").querySelector("textarea")!.readOnly).toBe(false)
   })

   it("focus goes to the first open box, else the first section's summary", () => {
      const { v } = mount()
      v.focus()
      expect(document.activeElement).toBe(secs(v)[0].querySelector("summary"))
      open(entry(v, "feeds/id:12"))
      open(sec(v, "feeds"))
      v.focus()
      expect(document.activeElement).toBe(entry(v, "feeds/id:12").querySelector("textarea"))
   })
})
