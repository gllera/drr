// manage/config-paint.test.ts — the configuration editor's colors (D214): the paint
// layer draws the editor's drawn rows, each one text node (and the indentation's and a comment's
// spans), its tokens ranges of the highlights of their kinds (over a stand-in registry: jsdom has no
// Custom Highlight API; without one the editor is plain), shared by two paints; follows every
// change, carries the marks (the paint row, the margin marker, the ⋯ hint of a fold hiding the
// line) and moves them in place, hides during a composition and goes with dispose, its ranges too;
// its self-check's column probe, over a stand-in layout, turns colors off for a character width off
// the editor's. jsdom lays nothing out: the alignment, the self-check in Chrome and the theme colors
// are config-paint.e2e.test.ts's.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest"
import { foldEditor, type FoldEditor } from "./config-editor"
import { paintLayer, type Paint } from "./config-paint"
import { scan } from "./config-syntax"
import { DOC } from "../testkit/config-doc"
import { SCHEMA } from "../testkit/config-schema"
import { typeText } from "../testkit/textarea"

const KINDS = ["key", "string", "number", "bool", "comment", "punct", "step", "error"]

let ed: FoldEditor
let paint: Paint
// The highlights the paint fills: a stand-in for the CSS Custom Highlight API, which jsdom lacks.
class FakeHighlight extends Set<AbstractRange> {
   priority = 0
}
let registry: Map<string, FakeHighlight>

beforeEach(() => {
   registry = new Map()
   vi.stubGlobal("Highlight", FakeHighlight)
   vi.stubGlobal("CSS", { highlights: registry })
   ed = foldEditor()
   ed.load(DOC)
   document.body.append(ed.el)
   paint = paintLayer(ed, SCHEMA)
})
afterEach(() => {
   paint.dispose()
   ed.dispose()
   ed.el.remove()
   vi.unstubAllGlobals()
   vi.restoreAllMocks()
})

const paintEl = () => ed.el.querySelector<HTMLElement>(".srr-config-paint")!
const paintRows = () => [...paintEl().querySelectorAll<HTMLElement>(".srr-config-paint-row")]
const paintRow = (line: number) =>
   paintEl().querySelector<HTMLElement>(`.srr-config-paint-row[data-line="${line + 1}"]`)
// A paint row's runs, in order: [kind, text] each, from the ranges of the highlights in it.
const runs = (row: HTMLElement): [string, string][] => {
   const base = new Map<Node, number>()
   let off = 0
   const walk = document.createTreeWalker(row, NodeFilter.SHOW_TEXT)
   for (let n = walk.nextNode(); n !== null; n = walk.nextNode()) {
      base.set(n, off)
      off += (n as Text).length
   }
   const out: [number, string, string][] = []
   for (const [name, hl] of kindHighlights())
      for (const r of hl) {
         const at = base.get(r.startContainer)
         if (at === undefined) continue
         expect(r.endContainer).toBe(r.startContainer)
         out.push([
            at + r.startOffset,
            name.slice(8),
            (r.startContainer as Text).data.slice(r.startOffset, r.endOffset),
         ])
      }
   return out.sort((p, q) => p[0] - q[0]).map(([, k, t]) => [k, t])
}
// The kinds' highlights (srr-syn-<kind>), and every range in them.
const kindHighlights = () => [...registry].filter(([name]) => name.startsWith("srr-syn-"))
const allRanges = () => kindHighlights().flatMap(([, hl]) => [...hl])
// The marks' highlight's ranges: [the row's data-line, the text it covers] each.
const markRuns = () =>
   [...(registry.get("srr-config-marked") ?? [])].map((r) => {
      const range = document.createRange()
      range.setStart(r.startContainer, r.startOffset)
      range.setEnd(r.endContainer, r.endOffset)
      return [
         r.startContainer.parentElement!.closest<HTMLElement>(".srr-config-paint-row")!.dataset.line,
         range.toString(),
      ]
   })
const lineText = (text: string, line: number) => text.split("\n")[line]
// The drawn box rows that show a line.
const drawnLines = () => {
   const [a, b] = ed.drawnRows()
   const out: [number, number][] = []
   for (let r = a; r <= b; r++) if (ed.rowLine(r) >= 0) out.push([r, ed.rowLine(r)])
   return out
}
const caret = (p: number): void => ed.box.setSelectionRange(p, p)

// Every drawn row is painted: one row per box row that shows a line, at the row's place, holding the
// line's text as its indentation's span, one text node and a comment's span (each there only when it
// has text), whose ranges in the highlights srr-syn-<kind>, in order, are the line; every token of the
// reader lies in one range of its kind; and the highlights hold the drawn rows' ranges alone.
function expectPainted(): void {
   const text = ed.text()
   const syn = scan(text, SCHEMA)
   const { padLeft } = ed.geometry()
   const want = drawnLines()
   expect(paintRows().map((r) => [Number(r.dataset.row), Number(r.dataset.line) - 1])).toEqual(want)
   for (const [r, line] of want) {
      const row = paintRow(line)!
      // At the margin's row's place.
      expect(row.style.top).toBe(ed.margin.querySelector<HTMLElement>(`.srr-config-row[data-row="${r}"]`)!.style.top)
      expect(row.style.left).toBe(`${padLeft}px`)
      // The indentation's span, one text node, the comment's span.
      const L = syn.lines[line]
      const shape = [...row.childNodes].map((n) =>
         n.nodeType === Node.TEXT_NODE ? "text" : (n as Element).matches("span.srr-config-lead") ? "lead" : "comment",
      )
      expect(["lead", "text", "comment"].filter((k) => shape.includes(k))).toEqual(shape)
      for (const n of row.children) expect(n.matches("span.srr-config-lead, span.srr-syn-comment")).toBe(true)
      expect(row.textContent).toBe(lineText(text, line))
      const lead = row.querySelector(".srr-config-lead")?.textContent ?? ""
      expect(lead).toMatch(/^ *$/)
      const comment = L.tokens.find((k) => k.kind === "comment")
      expect(row.querySelector(".srr-syn-comment")?.textContent ?? "").toBe(
         comment === undefined ? "" : text.slice(comment.from, L.start + lineText(text, line).length),
      )
      // The ranges, of the kinds, tile the line.
      for (const [kind] of runs(row)) expect(KINDS).toContain(kind)
      expect(
         runs(row)
            .map(([, t]) => t)
            .join(""),
      ).toBe(lineText(text, line))
      // Each token inside one range of its kind.
      const at: { from: number; to: number; kind: string }[] = []
      let pos = L.start
      for (const [kind, t] of runs(row)) {
         at.push({ from: pos, to: pos + t.length, kind })
         pos += t.length
      }
      for (const k of L.tokens)
         expect(
            at.some((s) => s.from <= k.from && k.to <= s.to && s.kind === k.kind),
            `${JSON.stringify(text.slice(k.from, k.to))} ${k.kind}`,
         ).toBe(true)
   }
   // The rows drawn now, no range of an earlier draw.
   expect(allRanges().filter((r) => ed.el.contains(r.startContainer))).toHaveLength(
      paintRows().reduce((n, r) => n + runs(r).length, 0),
   )
   for (const r of allRanges()) expect(r.startContainer.isConnected).toBe(true)
}

describe("the paint (D214)", () => {
   it("is a layer under the box, hidden from assistive technology and from find", () => {
      const el = paintEl()
      expect(el.matches(".srr-config-main > div.srr-config-paint")).toBe(true)
      expect(el.nextElementSibling).toBe(ed.box)
      expect(el.getAttribute("aria-hidden")).toBe("true")
      expect(el.hasAttribute("inert")).toBe(true)
      expect(el.querySelector(".srr-config-paint-rows")).not.toBeNull()
   })

   it("paints the drawn rows", () => {
      expectPainted()
      // A folded row paints its first line only: the feed entries open folded.
      expect(ed.folded()).toContain(31)
      expect(paintRow(30)!.textContent).toBe("  - id: 0")
      expect(paintRow(31)).toBeNull()
      expect(runs(paintRow(30)!)).toEqual([
         ["punct", "  "],
         ["punct", "- "],
         ["key", "id"],
         ["punct", ": "],
         ["number", "0"],
      ])
      ed.expandAll()
      expectPainted()
      expect(runs(paintRow(34)!)).toEqual([
         ["punct", "    "],
         ["punct", "- "],
         ["punct", "'"],
         ["step", "#strip"],
         ["punct", "'"],
      ])
      expect(runs(paintRow(0)!)).toEqual([["comment", DOC.split("\n")[0]]])
      expect(runs(paintRow(23)!)).toEqual([
         ["punct", "    "],
         ["key", "closed"],
         ["punct", ": "],
         ["bool", "true"],
      ])
      // A prompt's block scalar line is text, whatever it looks like.
      expect(runs(paintRow(12)!)).toEqual([
         ["punct", "      "],
         ["string", "# Output"],
      ])
      // An empty line paints an empty row.
      expect(paintRow(14)!.textContent).toBe("")
      expect(paintRow(14)!.childNodes).toHaveLength(0)
      // A comment's italics: its span, after the line's text before it.
      ed.load("a: 1 # one\n  # two\n")
      expectPainted()
      expect([...paintRow(0)!.childNodes].map((n) => [n.nodeName, n.textContent])).toEqual([
         ["#text", "a: 1 "],
         ["SPAN", "# one"],
      ])
      expect([...paintRow(1)!.childNodes].map((n) => [(n as Element).className, n.textContent])).toEqual([
         ["srr-config-lead", "  "],
         ["srr-syn-comment", "# two"],
      ])
      expect(runs(paintRow(0)!)).toEqual([
         ["key", "a"],
         ["punct", ": "],
         ["number", "1 "],
         ["comment", "# one"],
      ])
   })

   it("follows every change: an edit, an undo, a load", () => {
      ed.expandAll()
      const at = DOC.indexOf("Alpha") + "Alpha".length
      caret(at)
      typeText(ed.box, " 🔥 #2")
      expect(paintRow(31)!.textContent).toBe("    title: Alpha 🔥 #2")
      expectPainted()
      typeText(ed.box, "\n    x: 1")
      expect(paintRow(32)!.textContent).toBe("    x: 1")
      expectPainted()
      ed.box.dispatchEvent(new KeyboardEvent("keydown", { key: "z", code: "KeyZ", ctrlKey: true, cancelable: true }))
      expectPainted()
      ed.load("a: 1\nb: [x, 2]\n")
      expectPainted()
      expect(runs(paintRow(1)!)).toEqual([
         ["key", "b"],
         ["punct", ": "],
         ["punct", "["],
         ["string", "x"],
         ["punct", ", "],
         ["number", "2"],
         ["punct", "]"],
      ])
      expect(paintRows()).toHaveLength(3)
   })

   it("syntax() is the scan of the text now, read in a draw before the change is announced", () => {
      expect(paint.syntax()).toEqual(scan(DOC, SCHEMA))
      let seen = ""
      const off = ed.onDraw(() => (seen = paint.syntax().text))
      ed.expandAll()
      caret(0)
      typeText(ed.box, "x")
      expect(seen).toBe("x" + DOC)
      expect(paint.syntax()).toEqual(scan("x" + DOC, SCHEMA))
      off()
   })

   it("marks", () => {
      // Line 3 ("    title: Alpha") is inside the feed entry, which opens folded.
      ed.load("# feeds\nfeeds:\n  - id: 0\n    title: Alpha\n    url: https://a.example.com/feed\n")
      const hint = () => ed.el.querySelector<HTMLElement>('.srr-config-fold-hint[data-line="3"]')!
      const marker = () => ed.margin.querySelectorAll<HTMLElement>("span.srr-config-mark")
      const marked = () => [...ed.el.querySelectorAll(".srr-config-marked")]
      expect(ed.folded()).toEqual([3])
      paint.setMarks([{ line: 3, message: "bad" }])
      // Folded away: the ⋯ hint of its fold carries it, its message in its title.
      expect(hint().classList.contains("srr-config-marked")).toBe(true)
      expect(hint().title).toBe("bad")
      expect(marked()).toEqual([hint()])
      expect(marker()).toHaveLength(0)
      expect(markRuns()).toEqual([])
      // Shown: its paint row and a margin marker at its row, the message in the marker's title; its
      // underline a range of the marks' highlight from its first token to its end (the indentation
      // left out), above the kinds, whose colors would take a decoration of the row.
      ed.expandAll()
      expect(paintRow(3)!.classList.contains("srr-config-marked")).toBe(true)
      expect(marked()).toEqual([paintRow(3)])
      expect(markRuns()).toEqual([["4", "title: Alpha"]])
      const mark = registry.get("srr-config-marked")!
      for (const [name, hl] of kindHighlights()) expect(mark.priority, name).toBeGreaterThan(hl.priority)
      expect(marker()).toHaveLength(1)
      expect(marker()[0].title).toBe("bad")
      expect(marker()[0].closest(".srr-config-row")!.getAttribute("data-row")).toBe("3")
      // Folded again by its arrow: the new hint is marked (a draw replaces every hint).
      ed.margin.querySelector<HTMLElement>('.srr-config-arrow[data-line="3"]')!.click()
      expect(ed.folded()).toEqual([3])
      expect(hint().classList.contains("srr-config-marked")).toBe(true)
      expect(hint().title).toBe("bad")
      expect(marker()).toHaveLength(0)
      expect(markRuns()).toEqual([])
      // Under two folds, the outer fold's hint (the one drawn) carries it.
      ed.collapseAll()
      expect(ed.folded()).toEqual([2, 3])
      const outer = ed.el.querySelector<HTMLElement>('.srr-config-fold-hint[data-line="2"]')!
      expect(marked()).toEqual([outer])
      // Two messages on a line are both in the title; a mark on a shown line beside them.
      ed.expandAll()
      ed.margin.querySelector<HTMLElement>('.srr-config-arrow[data-line="3"]')!.click()
      paint.setMarks([
         { line: 3, message: "bad" },
         { line: 3, message: "worse" },
         { line: 1, message: "top" },
      ])
      expect(hint().title).toBe("bad\nworse")
      expect(paintRow(1)!.classList.contains("srr-config-marked")).toBe(true)
      expect(marker()).toHaveLength(1)
      expect(marker()[0].title).toBe("top")
      expect(marker()[0].closest(".srr-config-row")!.getAttribute("data-row")).toBe("1")
      expect(markRuns()).toEqual([["2", "feeds:"]])
      // A comment line's range is its comment's.
      paint.setMarks([{ line: 0, message: "c" }])
      expect(markRuns()).toEqual([["1", "# feeds"]])
      // A mark on a line past the text marks nothing.
      paint.setMarks([{ line: 40, message: "far" }])
      expect(marked()).toEqual([])
      expect(marker()).toHaveLength(0)
      expect(markRuns()).toEqual([])
      // None: every mark goes, the hint's title too.
      paint.setMarks([{ line: 3, message: "bad" }])
      expect(hint().title).toBe("bad")
      paint.setMarks([{ line: 2, message: "entry" }])
      paint.setMarks([])
      expect(marked()).toEqual([])
      expect(marker()).toHaveLength(0)
      expect(markRuns()).toEqual([])
      expect(hint().hasAttribute("title")).toBe(false)
   })

   it("setMarks moves the marks in place: the drawn rows, the margin and the hints stay the same nodes", () => {
      ed.load("# feeds\nfeeds:\n  - id: 0\n    title: Alpha\n    url: https://a.example.com/feed\n  - id: 1\n")
      // Line 3 is folded away (its entry opens folded), lines 0, 1, 2 and 5 are shown.
      expect(ed.folded()).toEqual([3])
      const nodes = () => [
         ...paintRows(),
         ...paintRows().flatMap((r) => [...r.children]),
         ...ed.margin.querySelectorAll(".srr-config-row"),
         ...ed.overlay.querySelectorAll(".srr-config-fold-hint"),
      ]
      const before = nodes()
      const html = paintRows().map((r) => r.innerHTML)
      const hint = ed.el.querySelector<HTMLElement>('.srr-config-fold-hint[data-line="3"]')!
      const marked = () => [...ed.el.querySelectorAll(".srr-config-marked")]
      const markers = () =>
         [...ed.margin.querySelectorAll<HTMLElement>("span.srr-config-mark")].map((m) => [
            m.closest(".srr-config-row")!.getAttribute("data-row"),
            m.title,
         ])
      const same = () => {
         const now = nodes()
         expect(now).toHaveLength(before.length)
         now.forEach((n, i) => expect(n).toBe(before[i]))
         expect(paintRows().map((r) => r.innerHTML)).toEqual(html)
      }
      paint.setMarks([
         { line: 1, message: "top" },
         { line: 3, message: "bad" },
      ])
      same()
      expect(marked()).toEqual([paintRow(1), hint])
      expect(markers()).toEqual([["1", "top"]])
      expect(markRuns()).toEqual([["2", "feeds:"]])
      expect(hint.title).toBe("bad")
      // Moved: the classes and titles follow, the nodes stay.
      paint.setMarks([{ line: 5, message: "last" }])
      same()
      expect(marked()).toEqual([paintRow(5)])
      expect(markers()).toEqual([[paintRow(5)!.dataset.row, "last"]])
      expect(markRuns()).toEqual([["6", "- id: 1"]])
      expect(hint.hasAttribute("title")).toBe(false)
      paint.setMarks([])
      same()
      expect(marked()).toEqual([])
      expect(markers()).toEqual([])
      expect(markRuns()).toEqual([])
      // A draw keeps putting them back: the margin's rows and the hints are new, the marks on them.
      paint.setMarks([
         { line: 1, message: "top" },
         { line: 3, message: "bad" },
      ])
      ed.collapseAll()
      ed.expandAll()
      ed.margin.querySelector<HTMLElement>('.srr-config-arrow[data-line="3"]')!.click()
      expect(marked()).toEqual([paintRow(1), ed.el.querySelector('.srr-config-fold-hint[data-line="3"]')])
      expect(markers()).toEqual([["1", "top"]])
      expect(markRuns()).toEqual([["2", "feeds:"]])
   })

   it("the self-check holds a column beyond the origin to the editor's character width", () => {
      // jsdom lays nothing out: a stand-in layout paints each character W px wide from the box's text
      // start (padLeft), the editor's caretBox agrees at the caret (offset 0, the origin), the
      // editor's measure says cw, and the box has a height. The paint is made again over them.
      const W = 7.25
      const { padLeft } = ed.geometry()
      paint.dispose()
      ed.load("a: 1\nname: a value of ascii words, all of them one column wide\nc: [x, 3]\n")
      caret(0)
      let fire = (): void => {}
      vi.stubGlobal(
         "ResizeObserver",
         class {
            constructor(cb: () => void) {
               fire = cb
            }
            observe(): void {}
            disconnect(): void {}
         },
      )
      Object.defineProperty(Range.prototype, "getBoundingClientRect", {
         configurable: true,
         value(this: Range) {
            // The offset's column in its row: the row's text before its node, and the offset.
            const node = this.startContainer
            const walk = document.createTreeWalker(
               node.parentElement!.closest(".srr-config-paint-row")!,
               NodeFilter.SHOW_TEXT,
            )
            let col = this.startOffset
            for (let n = walk.nextNode(); n !== null && n !== node; n = walk.nextNode()) col += (n as Text).length
            const x = padLeft + col * W
            const w = (this.endOffset - this.startOffset) * W
            return { left: x, right: x + w, top: 0, bottom: 10, width: w, height: 10, x, y: 0 }
         },
      })
      Object.defineProperty(ed.box, "clientHeight", { configurable: true, value: 400 })
      let cw = W
      const geometry = ed.geometry
      vi.spyOn(ed, "geometry").mockImplementation(() => ({ ...geometry(), cw }))
      vi.spyOn(ed, "caretBox").mockImplementation(() => ({ x: padLeft, y: 0, h: 10 }))
      try {
         paint = paintLayer(ed, SCHEMA)
         const plain = () => ed.el.classList.contains("srr-config-plain")
         // The longest run of ASCII that starts a drawn row: line 1, whole.
         const k = ed.text().split("\n")[1].length
         fire()
         expect(plain()).toBe(false)
         // Painted characters wider than the box's by 0.4 px over the run: within half a pixel.
         cw = W - 0.4 / k
         fire()
         expect(plain()).toBe(false)
         // By 0.6 px, though the origin agrees: off, colors off.
         cw = W - 0.6 / k
         fire()
         expect(plain()).toBe(true)
         // Narrower too.
         cw = W
         fire()
         expect(plain()).toBe(false)
         cw = W + 0.6 / k
         fire()
         expect(plain()).toBe(true)
         cw = W
         fire()
         expect(plain()).toBe(false)
      } finally {
         Reflect.deleteProperty(Range.prototype, "getBoundingClientRect")
         Reflect.deleteProperty(ed.box, "clientHeight")
      }
   })

   it("during a composition the editor shows the box's own text, and the paint comes back after it", () => {
      ed.expandAll()
      caret(0)
      ed.box.dispatchEvent(new CompositionEvent("compositionstart", { bubbles: true, data: "" }))
      expect(ed.el.classList.contains("srr-config-composing")).toBe(true)
      ed.box.setRangeText("日本", 0, 0, "end")
      ed.box.dispatchEvent(new InputEvent("input", { inputType: "insertCompositionText", data: "日本", bubbles: true }))
      ed.box.dispatchEvent(new CompositionEvent("compositionend", { bubbles: true, data: "日本" }))
      expect(ed.el.classList.contains("srr-config-composing")).toBe(false)
      expect(ed.text()).toBe("日本" + DOC)
      expect(paintRow(0)!.textContent).toBe("日本" + DOC.split("\n")[0])
      expectPainted()
   })

   it("never writes to the box", () => {
      ed.expandAll()
      caret(5)
      const value = ed.box.value
      paint.setMarks([{ line: 3, message: "bad" }])
      ed.collapseAll()
      ed.expandAll()
      expect(ed.box.value).toBe(value)
      expect([ed.box.selectionStart, ed.box.selectionEnd]).toEqual([5, 5])
   })

   it("without a layout (jsdom) colors stay on", () => {
      expect(ed.el.classList.contains("srr-config-plain")).toBe(false)
   })

   it("without the Custom Highlight API there are no colors: the editor is plain", () => {
      paint.dispose()
      vi.stubGlobal("Highlight", undefined)
      paint = paintLayer(ed, SCHEMA)
      expect(ed.el.classList.contains("srr-config-plain")).toBe(true)
      // The rows and the marks are drawn all the same.
      ed.expandAll()
      expect(paintRow(0)!.textContent).toBe(DOC.split("\n")[0])
      paint.setMarks([{ line: 0, message: "c" }])
      expect(paintRow(0)!.classList.contains("srr-config-marked")).toBe(true)
      expect(allRanges()).toHaveLength(0)
      expect(markRuns()).toEqual([])
      paint.dispose()
      expect(ed.el.classList.contains("srr-config-plain")).toBe(false)
      paint = paintLayer(ed, SCHEMA)
   })

   it("two paints share the highlights, each with its own ranges", () => {
      const other = foldEditor()
      other.load("a: 1\n")
      document.body.append(other.el)
      const second = paintLayer(other, SCHEMA)
      try {
         ed.expandAll()
         expectPainted()
         const mine = allRanges().filter((r) => ed.el.contains(r.startContainer))
         const theirs = allRanges().filter((r) => other.el.contains(r.startContainer))
         expect(mine.length + theirs.length).toBe(allRanges().length)
         expect(theirs.map((r) => (r.startContainer as Text).data.slice(r.startOffset, r.endOffset))).toEqual([
            "a",
            ": ",
            "1",
         ])
         // The marks too: each paint's range in the one highlight, the other's left alone.
         paint.setMarks([{ line: 0, message: "mine" }])
         second.setMarks([{ line: 0, message: "theirs" }])
         expect(markRuns()).toEqual([
            ["1", DOC.split("\n")[0]],
            ["1", "a: 1"],
         ])
         paint.setMarks([{ line: 1, message: "mine" }])
         expect(markRuns()).toEqual([
            ["1", "a: 1"],
            ["2", DOC.split("\n")[1].trimStart()],
         ])
         second.dispose()
         expect(allRanges()).toEqual(mine)
         expect(markRuns()).toEqual([["2", DOC.split("\n")[1].trimStart()]])
      } finally {
         second.dispose()
         other.dispose()
         other.el.remove()
      }
   })

   it("setDoor puts one range on its painted row in the door's highlight, put back on every draw (D215)", () => {
      const start = (l: number) => DOC.split("\n").slice(0, l).join("\n").length + 1
      // The door's highlight's ranges: [the row's data-line, the text it covers] each.
      const doorRuns = () =>
         [...(registry.get("srr-config-door") ?? [])].map((r) => {
            const range = document.createRange()
            range.setStart(r.startContainer, r.startOffset)
            range.setEnd(r.endContainer, r.endOffset)
            return [
               r.startContainer.parentElement!.closest<HTMLElement>(".srr-config-paint-row")!.dataset.line,
               range.toString(),
            ]
         })
      // A dash door, [line start, dash + 1): across the indentation's span and the row's text node.
      expect(paintRow(30)!.textContent).toBe("  - id: 0")
      paint.setDoor({ from: start(30), to: start(30) + 3 })
      expect(doorRuns()).toEqual([["31", "  -"]])
      // Another door replaces it: one range at a time, above the kinds as the marks' is.
      paint.setDoor({ from: start(5) + 2, to: start(5) + 9 })
      expect(doorRuns()).toEqual([["6", "default"]])
      const door = registry.get("srr-config-door")!
      for (const [name, hl] of kindHighlights()) expect(door.priority, name).toBeGreaterThan(hl.priority)
      // Every draw puts it back, on the row drawn now.
      const before = [...door][0]
      ed.expandAll()
      expect(doorRuns()).toEqual([["6", "default"]])
      expect([...door][0]).not.toBe(before)
      expect([...door][0].startContainer.isConnected).toBe(true)
      // A line not drawn (folded away) has none, until a draw shows it.
      ed.collapseAll()
      expect(paintRow(31)).toBeNull()
      paint.setDoor({ from: start(31) + 4, to: start(31) + 9 })
      expect(doorRuns()).toEqual([])
      ed.expandAll()
      expect(doorRuns()).toEqual([["32", "title"]])
      // The highlight is the document's: a second paint's door goes in the same one, each its own.
      const other = foldEditor()
      other.load("a: 1\n")
      document.body.append(other.el)
      const second = paintLayer(other, SCHEMA)
      try {
         second.setDoor({ from: 0, to: 1 })
         expect(doorRuns()).toEqual([
            ["32", "title"],
            ["1", "a"],
         ])
         second.dispose()
         expect(doorRuns()).toEqual([["32", "title"]])
      } finally {
         second.dispose()
         other.dispose()
         other.el.remove()
      }
      // null takes it away, and so does dispose.
      paint.setDoor(null)
      expect(doorRuns()).toEqual([])
      ed.expandAll()
      expect(doorRuns()).toEqual([])
      paint.setDoor({ from: start(5) + 2, to: start(5) + 9 })
      paint.dispose()
      expect(doorRuns()).toEqual([])
      paint = paintLayer(ed, SCHEMA)
   })

   it("dispose takes the paint, its marks and its classes away, and stops following the editor", () => {
      ed.expandAll()
      paint.setMarks([{ line: 3, message: "bad" }])
      ed.box.dispatchEvent(new CompositionEvent("compositionstart", { bubbles: true, data: "" }))
      expect(markRuns()).toHaveLength(1)
      paint.dispose()
      expect(ed.el.querySelector(".srr-config-paint")).toBeNull()
      expect(allRanges()).toHaveLength(0)
      expect(markRuns()).toEqual([])
      expect(ed.el.querySelector(".srr-config-mark, .srr-config-marked")).toBeNull()
      expect(ed.el.classList.contains("srr-config-composing")).toBe(false)
      ed.box.dispatchEvent(new CompositionEvent("compositionend", { bubbles: true, data: "" }))
      ed.collapseAll()
      ed.load("a: 1\n")
      expect(ed.el.querySelector(".srr-config-paint, .srr-config-mark, .srr-config-marked")).toBeNull()
      expect(ed.el.classList.contains("srr-config-composing")).toBe(false)
   })
})
