// manage/config-paint.ts — the configuration editor's colors (D214): a paint layer under
// the folding editor's box (config-editor.ts, D209) that draws the box's text in color by token kind,
// while the box stays the only thing edited. The box's own text is transparent over the layer (CSS:
// manage.css), so the caret, the selection, the IME and every editing behaviour are the textarea's;
// the layer only shows the same glyphs, in the same font, at the same places, in color.
//
// The DOM, in the editor's .srr-config-main before the box:
//   div.srr-config-paint[aria-hidden][inert] (over the box's client area, clipped to it)
//     div.srr-config-paint-rows (translated by both of the box's scrolls)
//       div.srr-config-paint-row[data-row][data-line] (data-line 1-based, as the margin's): the
//         line's indentation in span.srr-config-lead, the rest of it one text node, and a comment,
//         which ends its line, in span.srr-syn-comment
// so a row's text is exactly its line's. The colors are not elements: each token of the line reader
// (config-syntax.ts), with the blanks after it, is a range in the highlight of its kind,
// srr-syn-<kind> (the CSS Custom Highlight API; the indentation's is punct), which manage.css colors
// with ::highlight(); the highlights are the document's, shared by every paint, each adding its rows'
// ranges and taking them back. One text node and not a span per token: the browser rounds each
// inline box's width up to its layout unit (Chrome: 1/64 px), so a span per token puts the glyphs
// after it that much right of the box's, whose line is one text node: 2 px by the end of a 500-column
// flow of short tokens. The lead and the comment's span add one rounding each; the lead keeps the
// indentation out of a mark's range (Marks), and the span makes a comment italic (an italic glyph
// keeps a monospace cell's advance). Without the API (no Highlight) there are no colors: the editor
// gets srr-config-plain at mount and keeps it.
// A row is drawn for each box row the editor draws (drawnRows: the rows in view and 50 around them)
// that shows a line, at padTop + row × lh and padLeft (the editor's geometry: the margin's places),
// a folded row with its first line (the ⋯ hint stays on the editor's overlay). Inert keeps the copy
// out of the browser's find (the box's text is found there) and out of the pointer's way;
// aria-hidden out of the accessibility tree (the box is what a screen reader reads).
//
// When: the document is read (scan) once per change. A draw (onDraw: every redraw, scroll out of the
// rows drawn, fold, edit, resize) repaints the rows from the scan of the text now: after an edit the
// editor draws before it announces the change (onDraw before onChange), so a draw that finds the scan
// stale reads the text first, and the change that follows finds it fresh; a change with no draw (the
// box with no height: the pane hidden during a Review) reads and repaints itself. A placement
// (onPlace: the box's scroll) moves the rows only. syntax() is that scan, always the text's now, for
// the assists that read tokens and paths.
//
// A composition (onComposition) hides the layer and shows the box's own text (the class
// srr-config-composing on the editor): what the IME composes is in the box alone until it commits,
// and is never invisible. At its end the editor's change has repainted the rows.
//
// The self-check: at mount (the first size the box gets), on every resize of the box and once the
// document's fonts are ready, two probes compare the layer with the editor's own reading of the box.
// The caret: its place as the editor computes it (caretBox, in .srr-config-main's pixels: its ruler,
// a span laid out as the box's line) against the same offset in its painted row, on both axes; at
// mount the caret is at the origin, so this holds the layer's place. A column: the longest run of
// printable ASCII that starts a drawn row, k characters, its end as painted against the box's text
// start plus k × cw (geometry: the editor's probe, 64 characters in the box's font), so a layer
// whose characters are wider or narrower than the box's shows over the run though its origin
// agrees. Neither writes to the box. Either more than half a pixel out and the editor gets
// srr-config-plain: the layer hides and the box shows its own text, as before colors (a layer
// placed, sized or styled off the editor's geometry gets the plain editor rather than colors that
// mislead); both within it, colors are on again. What the probes do not see, a glyph outside ASCII
// (a wide one, an emoji) or a tab laid out otherwise than the box lays it, and that the box lays its
// text out as a span does, is what the browser suite checks, glyph by glyph, in Chrome: a click half
// a pixel either side of each painted glyph's middle puts the box's caret before it and after it.
// A probe needs a layout and its row painted: with no Range boxes (jsdom), no box height or a
// composition in flight (the box holds text the document has not yet), neither decides, and the
// caret's row outside the rows drawn, or no drawn row starting with ASCII, leaves the other to
// decide; with neither deciding the state stays.
//
// Marks (setMarks, fed by the live check): a mark is a 0-based document line and a message. A shown
// line's paint row gets the class srr-config-marked (a hook) and a range, from its first token to its
// end, in the highlight srr-config-marked: its wavy underline (manage.css), a highlight of its own,
// above the kinds' and with only the decoration, since a highlight that sets a color paints the
// decorations of the text in its ranges in that color (an underline of the row would take the token
// colors); each paint keeps its own ranges there, as for the kinds. Its margin row gets a
// span.srr-config-mark whose title holds the line's messages, one per line; a line a fold hides
// marks the ⋯ hint of that fold (hintOf: the outermost fold's, drawn), its title the messages too.
// setMarks moves the classes, the titles and the ranges on the rows and hints drawn, in place: no
// row is drawn again. Every draw replaces the margin's rows and the hints, so the marks are put back
// on every draw; a line not drawn, or past the text, marks nothing until it is.
//
// The door (setDoor, fed by the navigation's hover, config-nav.ts; D215): one span [from, to)
// of document offsets on one line, a field's name or a list entry's dash area, put as one range on that
// line's paint row (across the indentation's span and the row's text node as it falls) in the highlight
// srr-config-door, its underline (manage.css): a highlight of its own, shared document-wide and above the
// kinds' as the marks' is, each paint keeping its own range there. Every draw replaces the rows, so the
// range is put back on every draw; a line not drawn (folded away, outside a section, out of the rows
// drawn) has none until it is. null takes it away.
//
// The paint never writes to the box (its value, its selection, its scroll) and names no member of the
// document: the kinds come from the reader, which reads the schema passed in.

import type { FoldEditor } from "./config-editor"
import type { SchemaNode } from "./config-schema"
import { lineAt, scan, type Syntax } from "./config-syntax"
import { h } from "./kit"

export interface Mark {
   line: number // 0-based document line
   message: string
}

export interface Paint {
   syntax(): Syntax
   setMarks(marks: Mark[]): void
   setDoor(span: { from: number; to: number } | null): void // the door under the pointer, underlined
   dispose(): void
}

// Half a pixel: the self-check's tolerance between the caret and its painted place.
const SLACK = 0.5

function span(cls: string, text: string): HTMLSpanElement {
   const s = document.createElement("span")
   s.className = cls
   s.textContent = text
   return s
}

// The Custom Highlight API's registry, the document's: one highlight per kind, named srr-syn-<kind>
// (manage.css colors each), and the marks' (MARKED, the underline), shared by every paint of the
// document. Null without the API.
const highlights = (): HighlightRegistry | null =>
   typeof Highlight === "function" && typeof StaticRange === "function" && typeof CSS !== "undefined"
      ? (CSS.highlights ?? null)
      : null

function highlightOf(reg: HighlightRegistry, name: string, priority = 0): Highlight {
   let hl = reg.get(name)
   if (hl === undefined) {
      hl = new Highlight()
      reg.set(name, hl)
   }
   hl.priority = priority
   return hl
}

// The marks' highlight: only a decoration, above the kinds (a highlight that sets a color paints the
// decorations of the text in its ranges in that color, a row's own underline included).
const MARKED = "srr-config-marked"
// The door's highlight: its underline, above the kinds as the marks' is (D215).
const DOOR = "srr-config-door"

// A marked row's range for the marks' highlight: from its first token to its end, the indentation
// (the lead's text) left out; null for a row with nothing after it.
function markRange(row: HTMLElement): StaticRange | null {
   const nodes: Text[] = []
   const walk = document.createTreeWalker(row, NodeFilter.SHOW_TEXT)
   for (let n = walk.nextNode() as Text | null; n !== null; n = walk.nextNode() as Text | null)
      if (!n.parentElement!.classList.contains("srr-config-lead")) nodes.push(n)
   if (nodes.length === 0) return null
   const last = nodes[nodes.length - 1]
   return new StaticRange({ startContainer: nodes[0], startOffset: 0, endContainer: last, endOffset: last.length })
}

// A token's run in a row: its kind, and [a, b) of one of the row's text nodes.
type Run = [kind: string, node: Text, a: number, b: number]

// Line `line` of the scan s as a paint row's content: the indentation in span.srr-config-lead (out of
// a mark's range: markRange), the rest as one text node, and a comment, which ends
// its line, in span.srr-syn-comment (italic); with the run of every token, [its start, the next
// token's), and of the indentation (punct), for the highlights.
function rowContent(s: Syntax, line: number, into: HTMLElement): Run[] {
   const L = s.lines[line]
   const t = s.text
   const end = line + 1 < s.lines.length ? s.lines[line + 1].start - 1 : t.length
   const toks = L.tokens
   const first = toks.length > 0 ? toks[0].from : end
   const c = toks.findIndex((k) => k.kind === "comment")
   const cut = c < 0 ? end : toks[c].from
   const runs: Run[] = []
   // A part of the row, [from, to) of the text, appended in a span of class cls (bare with none):
   // its start in the document and its text node; null when empty.
   const part = (from: number, to: number, cls: string | null): [number, Text] | null => {
      if (to <= from) return null
      const text = t.slice(from, to)
      if (cls === null) {
         const n = document.createTextNode(text)
         into.append(n)
         return [from, n]
      }
      const e = span(cls, text)
      into.append(e)
      return [from, e.firstChild as Text]
   }
   const lead = part(L.start, first, "srr-config-lead")
   const body = part(first, cut, null)
   const comment = part(cut, end, "srr-syn-comment")
   if (lead !== null) runs.push(["punct", lead[1], 0, first - L.start])
   for (let i = 0; i < toks.length; i++) {
      const k = toks[i]
      const to = i + 1 < toks.length ? toks[i + 1].from : end
      // A token before the comment ends by its start: in the body; the comment's, in its span.
      const [at, node] = k.from < cut ? body! : comment!
      runs.push([k.kind, node, k.from - at, to - at])
   }
   return runs
}

// The text node of a painted row holding offset col of its text, and the offset in it; null past its end.
function pointIn(row: HTMLElement, col: number): [Text, number] | null {
   if (col < 0) return null
   let off = 0
   const walk = document.createTreeWalker(row, NodeFilter.SHOW_TEXT)
   for (let tn = walk.nextNode() as Text | null; tn !== null; tn = walk.nextNode() as Text | null) {
      if (col <= off + tn.length) return [tn, col - off]
      off += tn.length
   }
   return null
}

// The viewport x of the caret at offset col of a painted row's text, or null without a layout.
function caretX(row: HTMLElement, col: number): number | null {
   const p = pointIn(row, col)
   if (p === null) {
      const r = row.getBoundingClientRect()
      return col === 0 && r.height > 0 ? r.left : null
   }
   const [node, off] = p
   const r = document.createRange()
   r.setStart(node, off)
   r.setEnd(node, off)
   const at = r.getBoundingClientRect()
   if (at.height > 0) return at.left
   // A collapsed range with no box: the edge of the character beside it.
   if (off > 0) {
      r.setStart(node, off - 1)
      const b = r.getBoundingClientRect()
      if (b.height > 0) return b.right
   }
   if (off < node.length) {
      r.setStart(node, off)
      r.setEnd(node, off + 1)
      const b = r.getBoundingClientRect()
      if (b.height > 0) return b.left
   }
   return null
}

export function paintLayer(ed: FoldEditor, schema: SchemaNode): Paint {
   const rowsEl = h("div", { class: "srr-config-paint-rows" })
   const el = h("div", { class: "srr-config-paint", "aria-hidden": "true", inert: "" }, rowsEl)
   ed.main.insertBefore(el, ed.box)

   const registry = highlights()
   let syn = scan(ed.text(), schema)
   // The marks' messages by line.
   let marks = new Map<number, string[]>()
   let disposed = false
   // A composition in flight: the box holds text the document has not (the self-check waits).
   let composing = false

   // The scan of the text now, read again when the text moved on.
   function fresh(): Syntax {
      const t = ed.text()
      if (syn.text !== t) syn = scan(t, schema)
      return syn
   }

   // This paint's ranges in the kinds' highlights: the rows drawn now, the last draw's taken back.
   let ranges: [Highlight, StaticRange][] = []
   function highlight(runs: Run[]): void {
      for (const [hl, r] of ranges) hl.delete(r)
      ranges = []
      if (registry === null) return
      for (const [kind, node, a, b] of runs) {
         const hl = highlightOf(registry, `srr-syn-${kind}`)
         const r = new StaticRange({ startContainer: node, startOffset: a, endContainer: node, endOffset: b })
         hl.add(r)
         ranges.push([hl, r])
      }
   }

   // This paint's ranges in the marks' highlight.
   let marked: StaticRange[] = []
   // The marks put on the drawn rows, the margin's rows and the hints, in place (no row is drawn
   // again): every mark taken off first, then each line's on the paint row (its class, and its range
   // in the marks' highlight) and the margin row that show it, else on the hint of the fold that
   // hides it.
   function applyMarks(): void {
      const hl = registry === null ? null : highlightOf(registry, MARKED, 1)
      for (const r of marked) hl?.delete(r)
      marked = []
      for (const m of ed.margin.querySelectorAll(".srr-config-mark")) m.remove()
      for (const e of [
         ...rowsEl.querySelectorAll<HTMLElement>(".srr-config-marked"),
         ...ed.overlay.querySelectorAll<HTMLElement>(".srr-config-fold-hint.srr-config-marked"),
      ]) {
         e.classList.remove("srr-config-marked")
         if (e.classList.contains("srr-config-fold-hint")) e.removeAttribute("title")
      }
      for (const [line, msgs] of marks) {
         const row = rowsEl.querySelector<HTMLElement>(`.srr-config-paint-row[data-line="${line + 1}"]`)
         if (row !== null) {
            row.classList.add("srr-config-marked")
            const r = hl === null ? null : markRange(row)
            if (r !== null) {
               hl!.add(r)
               marked.push(r)
            }
            const m = ed.margin.querySelector(`.srr-config-row[data-row="${row.dataset.row}"]`)
            m?.prepend(h("span", { class: "srr-config-mark", title: msgs.join("\n") }))
            continue
         }
         const hint = ed.hintOf(line)
         if (hint === null) continue
         hint.classList.add("srr-config-marked")
         // A fold hiding two marked lines: every message, in line order.
         hint.title = hint.title === "" ? msgs.join("\n") : `${hint.title}\n${msgs.join("\n")}`
      }
   }

   // The door (setDoor), and this paint's range for it in the door's highlight.
   let door: { from: number; to: number } | null = null
   let doorRange: StaticRange | null = null
   // The door's range put on the drawn row that shows its line, the last one taken back first; none
   // while that line is not drawn.
   function applyDoor(): void {
      const hl = registry === null ? null : highlightOf(registry, DOOR, 1)
      if (doorRange !== null) hl?.delete(doorRange)
      doorRange = null
      if (door === null || hl === null) return
      const s = fresh()
      const line = lineAt(s, door.from)
      const row = rowsEl.querySelector<HTMLElement>(`.srr-config-paint-row[data-line="${line + 1}"]`)
      if (row === null) return
      const a = pointIn(row, door.from - s.lines[line].start)
      const b = pointIn(row, door.to - s.lines[line].start)
      if (a === null || b === null) return
      doorRange = new StaticRange({ startContainer: a[0], startOffset: a[1], endContainer: b[0], endOffset: b[1] })
      hl.add(doorRange)
   }

   function draw(): void {
      const s = fresh()
      const { lh, padTop, padLeft } = ed.geometry()
      const [a, b] = ed.drawnRows()
      const frag = document.createDocumentFragment()
      const runs: Run[] = []
      for (let r = a; r <= b; r++) {
         const line = ed.rowLine(r)
         if (line < 0 || line >= s.lines.length) continue
         const row = h("div", { class: "srr-config-paint-row", "data-row": r, "data-line": line + 1 })
         row.style.top = `${padTop + r * lh}px`
         row.style.left = `${padLeft}px`
         for (const run of rowContent(s, line, row)) runs.push(run)
         frag.append(row)
      }
      rowsEl.replaceChildren(frag)
      highlight(runs)
      applyMarks()
      applyDoor()
      const box = ed.box
      el.style.left = `${box.offsetLeft + box.clientLeft}px`
      el.style.top = `${box.offsetTop + box.clientTop}px`
      el.style.width = `${box.clientWidth}px`
      el.style.height = `${box.clientHeight}px`
   }

   function place(top: number, left: number): void {
      rowsEl.style.transform = `translate(${-left}px, ${-top}px)`
      if (el.scrollTop !== 0) el.scrollTop = 0
      if (el.scrollLeft !== 0) el.scrollLeft = 0
   }

   // The self-check (header): true when the paint is off the box's text, false when on it, null when
   // it cannot tell. Two probes, each true, false or null: the caret's place, and a column.
   const rangeRects = typeof Range !== "undefined" && typeof Range.prototype.getBoundingClientRect === "function"
   function off(): boolean | null {
      if (!rangeRects || composing || ed.box.clientHeight <= 0) return null
      const at = caretOff()
      const col = columnOff()
      return at === null && col === null ? null : at === true || col === true
   }
   // The caret: its place as the editor computes it (caretBox) against the same offset painted.
   function caretOff(): boolean | null {
      const s = fresh()
      const pos = ed.caret()
      const line = lineAt(s, pos)
      const row = rowsEl.querySelector<HTMLElement>(`.srr-config-paint-row[data-line="${line + 1}"]`)
      if (row === null) return null
      const x = caretX(row, pos - s.lines[line].start)
      if (x === null) return null
      const y = row.getBoundingClientRect().top
      const m = ed.main.getBoundingClientRect()
      const at = ed.caretBox()
      const dx = x - m.left - ed.main.clientLeft - at.x
      const dy = y - m.top - ed.main.clientTop - at.y
      return Math.abs(dx) > SLACK || Math.abs(dy) > SLACK
   }
   // A column: the longest run of printable ASCII that starts a drawn row, k characters, its end as
   // painted against the box's text start plus k × cw, the editor's own measure of the box's
   // character width. The box writes nothing for it, and a run that long holds a difference in
   // width the origin cannot show.
   function columnOff(): boolean | null {
      const { padLeft, cw } = ed.geometry()
      if (cw <= 0) return null
      let best: HTMLElement | null = null
      let k = 0
      for (const row of rowsEl.children) {
         const t = row.textContent ?? ""
         let n = 0
         while (n < t.length && t.charCodeAt(n) >= 0x20 && t.charCodeAt(n) <= 0x7e) n++
         if (n > k) {
            k = n
            best = row as HTMLElement
         }
      }
      if (best === null) return null
      const x = caretX(best, k)
      if (x === null) return null
      const box = ed.box
      const want = box.getBoundingClientRect().left + box.clientLeft + padLeft - box.scrollLeft + k * cw
      return Math.abs(x - want) > SLACK
   }
   function check(): void {
      if (disposed || registry === null) return
      const plain = off()
      if (plain !== null) ed.el.classList.toggle("srr-config-plain", plain)
   }

   const offs = [
      ed.onDraw(draw),
      ed.onPlace(place),
      ed.onChange(() => {
         if (syn.text !== ed.text()) draw()
      }),
      ed.onComposition((on) => {
         composing = on
         ed.el.classList.toggle("srr-config-composing", on)
      }),
   ]
   // Created after the editor's own observer, so its callback comes after the editor's redraw.
   const ro = typeof ResizeObserver === "undefined" ? null : new ResizeObserver(check)
   ro?.observe(ed.box)
   void document.fonts?.ready.then(check)
   draw()
   place(ed.box.scrollTop, ed.box.scrollLeft)
   // No highlights, no colors: the box shows its own text, for good.
   if (registry === null) ed.el.classList.add("srr-config-plain")

   return {
      syntax: fresh,
      setMarks(list: Mark[]): void {
         marks = new Map()
         for (const m of list) {
            const msgs = marks.get(m.line)
            if (msgs === undefined) marks.set(m.line, [m.message])
            else msgs.push(m.message)
         }
         // A fold's hint lists its lines' messages in line order.
         marks = new Map([...marks].sort((p, q) => p[0] - q[0]))
         applyMarks()
      },
      setDoor(span: { from: number; to: number } | null): void {
         door = span === null ? null : { from: span.from, to: span.to }
         applyDoor()
      },
      dispose(): void {
         disposed = true
         for (const f of offs) f()
         ro?.disconnect()
         marks = new Map()
         applyMarks()
         door = null
         applyDoor()
         highlight([])
         el.remove()
         ed.el.classList.remove("srr-config-plain", "srr-config-composing")
      },
   }
}
