// manage/config-editor.ts — the folding configuration editor's view (D209): one text box
// that folds the YAML document by indentation, as VS Code does, over the DOM-free model
// (config-fold.ts) and its own undo history (config-history.ts).
//
// The DOM:
//   div.srr-config-editor
//     div.srr-config-margin[aria-hidden] > div.srr-config-rows (translated by -scrollTop)
//       div.srr-config-row[data-row][data-line]: span.srr-config-num, span.srr-config-arrow[data-line]
//     div.srr-config-main
//       textarea.srr-config-text[wrap=off][aria-describedby=srr-config-desc-<n>]
//       div.srr-config-overlay[aria-hidden] > div.srr-config-hints (translated by both scrolls)
//         span.srr-config-fold-line: span.srr-config-fold-text (the folded line's text, hidden),
//           span.srr-config-fold-hint[data-row][data-line]: "⋯" and its span.srr-config-fold-name
//     p.srr-config-desc#srr-config-desc-<n>: the box's description, visually hidden (n counts the
//       editors): that list entries are folded, Expand all, and the fold keys, which nothing a
//       screen reader reads says otherwise (the margin and the overlay are aria-hidden)
// data-line is the 1-based document line, data-row the 0-based box row; the end row (the empty row
// under a hidden last line) has no number, arrow or hint. Rows sit at padTop + row × lineHeight, and
// a hint's line at padLeft: there the layout ends the hidden copy of the text where the box ends
// the line, whatever its glyphs' widths (a code-point count overlapped a wide CJK glyph or an emoji),
// and the hint starts one ch after it. The line height and the character width (the caret's column
// when a fold scrolls it into view) are measured on a hidden 64-character span in the box's font:
// the line height as the layout snaps it (Chrome: 1.45 × the font size to 1/64 px), since the
// computed line-height would put the rows 7 px off the box's lines by its 1,000th (the computed
// value is the fallback, as in jsdom). The span's box is read in viewport pixels, so the measure
// assumes no ancestor transform (a scale would scale every row).
// Only the rows in view and 50 around them are drawn. A box with no height draws none under a
// ResizeObserver (the edit pane hidden during a Review), which redraws it when it gets its size
// back; with no ResizeObserver (jsdom) it draws every row. The overlay covers the box's client area
// only, so the scrollbars stay reachable, and only the hints in it take the pointer. The margin and
// the overlay clip their content (overflow: clip) and are put back unscrolled at every placement
// and whenever they scroll, since a browser's find may scroll an overflow: hidden box to a match.
// Every position is set through CSSOM (CSP style-src 'self').
//
// The invariant: after every event the editor handles, the box's value is the model's projection,
// and the document has changed only by a mapped edit, an undo or a redo. The one exception is a
// composition: from compositionstart to compositionend no input, fold or render touches the box.
//
// The events (spec §4–§5). `prev` is the box value last seen or written; `pending` what the last
// beforeinput saw (the box selection, the inputType, `safe`, and the scroll).
//   - beforeinput (ignored while read-only): historyUndo/historyRedo are cancelled and run by the
//     editor (when they cannot be cancelled, the browser's step is an ordinary input). A
//     delete…Backward from a collapsed caret at a run's box position, or a delete…Forward from one
//     at a folded line's end, is cancelled and opens that fold, the caret's row kept where it is on
//     screen (openAt: the lines opened above the caret move the view, not the caret); when it
//     cannot be cancelled it is marked safe instead. Anything else is recorded.
//   - input: the change is diffText(prev, box) bounded by the pending selection. A drop's and a
//     browser history step's selection is not where their change is, so those are diffed
//     unbounded: a misplaced selection would stretch the change over every fold up to it. It is
//     mapped by boxChange with the end bias "before" when safe, or when no beforeinput came and a
//     delete… removed just the line break beside a fold; else "after". It is applied and pushed to
//     the history ("type", "delBack", "delFwd" or "other"), and the box re-rendered when the
//     projection moved (a fold opened), at the scroll it has, the caret's row and column scrolled
//     into view. That is an edit's render, not openAt's: a safe deletion (a Backspace or Delete
//     beside a fold that could not be cancelled, as an Android keyboard's) and an IME's Backspace at
//     a run position (compositionend, below) remove only the folded line's line break, so the
//     folded line takes its first hidden line, the fold opens below it, and the caret goes to the
//     join, on the folded line's row, which stays where it was on screen. From a Backspace the
//     caret goes up a row, as when a Backspace joins two lines; the line it left moves down.
//   - Rule added by the controller (D209, extending spec §4's anti-goal): an input from
//     a collapsed caret never removes a hidden run, whatever its inputType (a word or line
//     deletion, a transpose, a replacement from a stale caret); a browser history step is the
//     exception, an ordinary edit diffed unbounded. When its box removal holds a run position
//     inside, or at its end (which the end bias "after" would take; the safe deletion at a folded
//     line's end maps "before" instead and removes only the line break), nothing is applied or
//     recorded: the box is rendered back from the unchanged model, with the caret where it was,
//     its row where it was on screen when the input began (openAt), and every fold so crossed
//     opens. A textarea's getTargetRanges() is empty, so beforeinput cannot see that range coming.
//   - compositionstart records the selection and the scroll; compositionend applies the composed
//     change as one "other" step. From a collapsed selection (or none known: a load() during the
//     composition dropped it) the same rule holds, kinder to the composed text: a removal ending at
//     a run position (an IME's Backspace taking the line break before the caret) maps its end
//     "before", so only that line break goes and the fold opens; a removal with a run inside is not
//     applied, its composed text lost, the box rendered back (the caret's row where it was on screen
//     at compositionstart) and the fold opened.
//   - keydown: Ctrl/Cmd+Z undo, with Shift redo, and Ctrl+Y redo off macOS, where it is the text
//     system's yank and left to it (nothing while read-only); BracketLeft with Ctrl+Shift or
//     Cmd+Alt folds the innermost open region at the caret's line, BracketRight unfolds the fold on
//     it. Tab is left alone: it moves the focus.
//   - copy and cut of a non-empty selection carry the document's text, folded lines included; a cut
//     then deletes it as one "other" step (not while read-only). During a composition both are the
//     browser's own: a copy then carries the visible text only. A drag of a selection holding
//     folded lines is refused.
//   - load() during a composition replaces the model and the box's text at once, as a replaced
//     text must; the composition's selection is dropped, and its compositionend is diffed
//     unbounded against the new projection, as from an unknown caret (above).
// An arrow or a hint acts on the release of a press on it over the arrow or hint of the same line,
// never on the click, which a redraw between the press and the release would lose (pressable).
// Folding (the arrows, the hints, the keys, Expand all, Collapse all, openNotes) keeps the selection
// in document offsets and the document line on top of the view, at its offset in its row, and the
// horizontal scroll (spec §3: the box does not jump); when the operation hides that line, the row
// now holding it goes on top. A selection end a fold hides collapses to the end of the fold's first
// line, and a caret so moved that was in view is scrolled back into view; a caret out of view stays
// there, so an arrow click never jumps to it. An error anchor unfolds down to its line, centres its
// row and scrolls back to the line's start (scrollLeft 0, set after the focus, since a browser may
// scroll a box it focuses to the selection's end). An undo or redo opens the folds hiding its
// selection's ends and scrolls the caret's row into view.

import { FoldModel, columns, diffText, type Anchor, type Bias } from "./config-fold"
import { History, type Change, type Sel, type StepKind } from "./config-history"
import { h } from "./kit"

export interface FoldEditor {
   el: HTMLElement
   box: HTMLTextAreaElement
   text(): string
   folded(): number[]
   load(text: string): void
   setReadOnly(on: boolean): void
   expandAll(): void
   collapseAll(): void
   openNotes(isNote: (line: string) => boolean): void
   anchor(line: number): (select: boolean) => void
   focus(): void
   dispose(): void
}

const AROUND = 50
const PROBE = 64
const DESCRIPTION =
   "List entries are folded. Expand all shows every line. " +
   "Ctrl+Shift+] unfolds the block at the cursor, Ctrl+Shift+[ folds it."
// Each editor's description takes its own id.
let editors = 0

// macOS (or iOS), as the browser reports its platform: there Ctrl+Y is the text system's yank.
function onMac(): boolean {
   const n = navigator as Navigator & { userAgentData?: { platform?: string } }
   return /mac|iphone|ipad|ipod/i.test(n.userAgentData?.platform || n.platform || "")
}

interface Pending {
   sel: Sel
   inputType: string
   safe: boolean
   at: Scroll
}
interface Scroll {
   top: number
   left: number
}
type Dir = "forward" | "backward" | "none"

export function foldEditor(o: { now?: () => number } = {}): FoldEditor {
   const now = o.now ?? (() => performance.now())
   const model = new FoldModel()
   const history = new History()

   const descId = `srr-config-desc-${++editors}`
   const desc = h("p", { class: "srr-config-desc", id: descId }, DESCRIPTION)
   const box = h("textarea", {
      class: "srr-config-text",
      wrap: "off",
      spellcheck: "false",
      autocapitalize: "off",
      autocomplete: "off",
      "aria-label": "Configuration document (YAML)",
      "aria-describedby": descId,
   })
   const rowsEl = h("div", { class: "srr-config-rows" })
   const margin = h("div", { class: "srr-config-margin", "aria-hidden": "true" }, rowsEl)
   const hintsEl = h("div", { class: "srr-config-hints" })
   const probe = h("span", { class: "srr-config-probe" }, "0".repeat(PROBE))
   const overlay = h("div", { class: "srr-config-overlay", "aria-hidden": "true" }, hintsEl, probe)
   const main = h("div", { class: "srr-config-main" }, box, overlay)
   const el = h("div", { class: "srr-config-editor" }, margin, main, desc)

   let prev = ""
   let pending: Pending | null = null
   let composing = false
   let compSel: Sel | null = null
   let compAt: Scroll | null = null
   // The metrics (measured at each redraw) and the rows drawn.
   let lh = 16
   let padTop = 0
   let padLeft = 0
   let cw = 0
   let drawn: [number, number] = [0, -1]
   // It redraws the rows when the box's size changes (one with no height draws none, see draw).
   const ro = typeof ResizeObserver === "undefined" ? null : new ResizeObserver(() => redraw())

   const boxSel = (): Sel => ({ start: box.selectionStart, end: box.selectionEnd })
   const toDoc = (s: Sel): Sel => ({ start: model.boxToDoc(s.start), end: model.boxToDoc(s.end) })
   const collapsed = (s: Sel): boolean => s.start === s.end
   // A document position no row shows: mapped to the box and back, it lands elsewhere.
   const hidden = (pos: number): boolean => model.boxToDoc(model.docToBox(pos)) !== pos
   const scroll = (): Scroll => ({ top: box.scrollTop, left: box.scrollLeft })

   // The row showing a document position (a hidden one: its fold's first line).
   function rowOfDoc(pos: number): number {
      const line = model.lineOf(pos)
      const rows = model.rows()
      let lo = 0
      let hi = rows[rows.length - 1] < 0 ? rows.length - 2 : rows.length - 1
      while (lo < hi) {
         const mid = (lo + hi + 1) >> 1
         if (rows[mid] <= line) lo = mid
         else hi = mid - 1
      }
      return lo
   }

   function measure(): void {
      const cs = getComputedStyle(box)
      const raw = cs.lineHeight
      const fs = parseFloat(cs.fontSize)
      const at = probe.getBoundingClientRect()
      // The probe's laid-out height before the computed line-height: the layout snaps the line
      // height (Chrome to 1/64 px), and rows placed at the computed one drift off the box's lines.
      lh =
         at.height > 0
            ? at.height
            : raw.endsWith("px") && parseFloat(raw) > 0
              ? parseFloat(raw)
              : fs > 0
                ? fs * 1.45
                : 16
      padTop = parseFloat(cs.paddingTop) || 0
      padLeft = parseFloat(cs.paddingLeft) || 0
      cw = at.width / PROBE
   }

   // The rows in view, first and last.
   function inView(): [number, number] {
      const n = model.rows().length
      const ch = box.clientHeight
      if (ch <= 0) return [0, n - 1]
      const top = box.scrollTop - padTop
      const clamp = (r: number): number => Math.max(0, Math.min(n - 1, r))
      return [clamp(Math.floor(top / lh)), clamp(Math.ceil((top + ch) / lh) - 1)]
   }

   function place(): void {
      rowsEl.style.transform = `translateY(${box.offsetTop + box.clientTop - box.scrollTop}px)`
      hintsEl.style.transform = `translate(${-box.scrollLeft}px, ${-box.scrollTop}px)`
      for (const e of [margin, overlay]) {
         if (e.scrollTop !== 0) e.scrollTop = 0
         if (e.scrollLeft !== 0) e.scrollLeft = 0
      }
   }

   function draw(): void {
      const all = box.clientHeight <= 0
      if (all && ro !== null) return
      const rows = model.rows()
      const [a, b] = inView()
      drawn = all ? [0, rows.length - 1] : [Math.max(0, a - AROUND), Math.min(rows.length - 1, b + AROUND)]
      const rowFrag = document.createDocumentFragment()
      const hintFrag = document.createDocumentFragment()
      for (let r = drawn[0]; r <= drawn[1]; r++) {
         const line = rows[r]
         if (line < 0) continue
         const num = String(line + 1)
         const top = `${padTop + r * lh}px`
         const folded = model.folded(line)
         const glyph = model.regionEnd(line) < 0 ? "" : folded ? "▸" : "▾"
         const row = h(
            "div",
            { class: "srr-config-row", "data-row": r, "data-line": num },
            h("span", { class: "srr-config-num" }, num),
            h("span", { class: "srr-config-arrow", "data-line": num }, glyph),
         )
         row.style.top = top
         rowFrag.append(row)
         if (!folded) continue
         const name = model.hint(line)
         const hint = h(
            "span",
            { class: "srr-config-fold-hint", "data-row": r, "data-line": num },
            name === "" ? "⋯" : "⋯ ",
            name === "" ? "" : h("span", { class: "srr-config-fold-name" }, name),
         )
         // After a hidden copy of the line's text, the layout starts the hint where the box's line
         // ends, whatever its glyphs' widths (a wide CJK glyph, an emoji from a fallback font).
         const at = h(
            "span",
            { class: "srr-config-fold-line" },
            h("span", { class: "srr-config-fold-text" }, model.lineText(line)),
            hint,
         )
         at.style.top = top
         at.style.left = `${padLeft}px`
         hintFrag.append(at)
      }
      rowsEl.replaceChildren(rowFrag)
      hintsEl.replaceChildren(hintFrag)
      margin.style.setProperty("--digits", String(String(model.lineCount()).length))
      overlay.style.left = `${box.offsetLeft + box.clientLeft}px`
      overlay.style.top = `${box.offsetTop + box.clientTop}px`
      overlay.style.width = `${box.clientWidth}px`
      overlay.style.height = `${box.clientHeight}px`
      place()
   }

   function redraw(): void {
      measure()
      draw()
   }

   function onScroll(): void {
      place()
      const [a, b] = inView()
      if (a < drawn[0] || b > drawn[1]) draw()
   }

   // Scroll the row (and, sideways, the column: code points × the character width) of a document
   // position into view.
   function reveal(pos: number, sideways = true): void {
      const ch = box.clientHeight
      if (ch <= 0) return
      const at = model.boxToDoc(model.docToBox(pos))
      const y = padTop + rowOfDoc(at) * lh
      if (y < box.scrollTop) box.scrollTop = Math.max(0, y - padTop)
      else if (y + lh > box.scrollTop + ch) box.scrollTop = y + lh + padTop - ch
      if (!sideways || cw <= 0) return
      const x = padLeft + columns(model.text.slice(model.lineStart(model.lineOf(at)), at)) * cw
      if (x < box.scrollLeft) box.scrollLeft = Math.max(0, x - padLeft)
      else if (x + cw > box.scrollLeft + box.clientWidth) box.scrollLeft = x + cw + padLeft - box.clientWidth
   }

   // render: the box shows the projection with sel (document offsets) selected, at the kept
   // scroll, or with the caret's row and column scrolled into view (show; by default when no scroll
   // is kept), or its row alone (show "row").
   function render(sel: Sel, keep: Scroll | null, dir: Dir = "none", show: boolean | "row" = keep === null): void {
      const at = keep ?? scroll()
      box.value = model.projection()
      prev = box.value
      box.setSelectionRange(model.docToBox(sel.start), model.docToBox(sel.end), dir)
      box.scrollTop = at.top
      box.scrollLeft = at.left
      measure()
      if (show !== false) reveal(dir === "backward" ? sel.start : sel.end, show === true)
      draw()
   }

   // refold runs a fold operation, keeping the selection and the document line on top of the view
   // (its row's offset too while it stays shown; the row now holding it when it is hidden). A caret
   // in view that the operation moved (a fold hid it) is scrolled back into view.
   function refold(op: () => void): void {
      if (composing) return
      const dir = box.selectionDirection
      let sel = toDoc(boxSel())
      const left = box.scrollLeft
      let top = box.scrollTop
      const rows = model.rows()
      const topRow = Math.max(0, Math.min(rows.length - 1, Math.floor((top - padTop) / lh)))
      const topLine = rows[topRow]
      const within = top - (padTop + topRow * lh)
      const [a, b] = inView()
      const caretRow = rowOfDoc(dir === "backward" ? sel.start : sel.end)
      const seen = a <= caretRow && caretRow <= b
      op()
      const lost = hidden(sel.start) ? sel.start : hidden(sel.end) ? sel.end : -1
      if (lost >= 0) {
         const c = model.boxToDoc(model.docToBox(lost))
         sel = { start: c, end: c }
      }
      if (topLine >= 0) {
         const s = model.lineStart(topLine)
         top = padTop + rowOfDoc(s) * lh + (hidden(s) ? 0 : within)
      }
      render(sel, { top, left }, dir, lost >= 0 && seen)
   }

   function commit(c: Change, kind: StepKind, before: Sel): void {
      const inverse = model.apply(c)
      const at = c.from + c.text.length
      const after = { start: at, end: at }
      history.push(c, inverse, kind, before, after, now())
      if (model.projection() !== box.value) render(after, null)
      else {
         prev = box.value
         redraw()
      }
   }

   function travel(sel: Sel): void {
      model.unfoldHiding(model.lineOf(sel.start))
      model.unfoldHiding(model.lineOf(sel.end))
      render(sel, null)
   }

   function undo(): void {
      const s = history.undo()
      if (s === null) return
      for (let i = s.inverses.length - 1; i >= 0; i--) model.apply(s.inverses[i])
      travel(s.before)
   }

   function redo(): void {
      const s = history.redo()
      if (s === null) return
      for (const c of s.changes) model.apply(c)
      travel(s.after)
   }

   // The folds whose run position lies inside the box removal [from, to) of prev (after from),
   // or at its end too when atEnd.
   function runsInside(from: number, to: number, atEnd: boolean): number[] {
      const out: number[] = []
      const last = atEnd ? to : to - 1
      for (let i = prev.indexOf("\n", from); i >= 0 && i + 1 <= last; i = prev.indexOf("\n", i + 1)) {
         const f = model.runBefore(i + 1)
         if (f >= 0) out.push(f)
      }
      return out
   }

   // openAt opens folds for an input at a collapsed caret that edits nothing (a refused input, a
   // Backspace or Delete beside a fold cancelled): the caret at caret (a box offset of prev), its row
   // kept where it was on screen at the scroll at, the box's when the input began. The lines that
   // open above the caret move the view, not the caret; a caret then out of view has its row
   // scrolled in. The rows counted are the box's, before and after: the end row (under a hidden last
   // line) is a row of its own, though its document offset lies on its fold's row. The sideways
   // scroll stays at.left: the caret keeps its line and its column, and a column's position is not
   // estimated from code points (wide glyphs would put it off).
   function openAt(op: () => void, caret: number, at: Scroll): void {
      const was = model.rowAt(caret)
      const c = model.boxToDoc(caret)
      op()
      const top = at.top + (model.rowAt(model.docToBox(c)) - was) * lh
      render({ start: c, end: c }, { top, left: at.left }, "none", "row")
   }

   // refuse leaves an input that would remove a hidden run unapplied and unrecorded: the box is
   // rendered back from the model, with the caret at caret (a box offset of prev) where it was on
   // screen at at, and the folds crossed open.
   function refuse(crossed: number[], caret: number, at: Scroll): void {
      openAt(() => crossed.forEach((f) => model.unfold(f)), caret, at)
   }

   box.addEventListener("beforeinput", (e) => {
      if (box.readOnly || composing) return
      const t = e.inputType
      if ((t === "historyUndo" || t === "historyRedo") && e.cancelable) {
         e.preventDefault()
         pending = null
         if (t === "historyUndo") undo()
         else redo()
         return
      }
      const sel = boxSel()
      let f = -1
      if (collapsed(sel) && t.startsWith("delete")) {
         if (t.endsWith("Backward")) f = model.runBefore(sel.start)
         else if (t.endsWith("Forward")) f = model.lineEndFold(sel.start)
      }
      if (f >= 0 && e.cancelable) {
         e.preventDefault()
         pending = null
         openAt(() => model.unfold(f), sel.start, scroll())
         return
      }
      pending = { sel, inputType: t, safe: f >= 0, at: scroll() }
   })

   box.addEventListener("input", (e) => {
      if (composing) return
      const p = pending
      pending = null
      const t = (e as InputEvent).inputType || p?.inputType || ""
      // A drop and a history step the browser ran anyway change the text away from the selection
      // (D209): diffed unbounded, their change cannot stretch over a fold.
      const bound = t === "insertFromDrop" || t.startsWith("history") ? undefined : p?.sel
      const d = diffText(prev, box.value, bound, t.endsWith("Backward"))
      if (d.from === d.to && d.text === "") return
      if (p !== null && collapsed(p.sel) && !t.startsWith("history")) {
         // An input from a collapsed caret never removes a hidden run (D209): not a run
         // inside its removal, nor one at its end, which the end bias "after" would take; the safe
         // deletion, from the folded line's end, maps its end before the run instead.
         const crossed = runsInside(d.from, d.to, !p.safe)
         if (crossed.length > 0) return refuse(crossed, p.sel.start, p.at)
      }
      let bias: Bias = "after"
      if (p?.safe) bias = "before"
      else if (
         p === null &&
         t.startsWith("delete") &&
         d.text === "" &&
         prev.slice(d.from, d.to) === "\n" &&
         (model.lineEndFold(d.from) >= 0 || model.runBefore(d.to) >= 0)
      )
         bias = "before"
      const before = p === null ? null : toDoc(p.sel)
      const c = model.boxChange(d.from, d.to, d.text, bias)
      const caret = p !== null && collapsed(p.sel)
      const kind: StepKind =
         t === "insertText" && !c.text.includes("\n")
            ? "type"
            : caret && t === "deleteContentBackward"
              ? "delBack"
              : caret && t === "deleteContentForward"
                ? "delFwd"
                : "other"
      commit(c, kind, before ?? { start: c.from, end: c.to })
   })

   box.addEventListener("compositionstart", () => {
      composing = true
      compSel = boxSel()
      compAt = scroll()
      pending = null
   })

   box.addEventListener("compositionend", () => {
      if (!composing) return
      composing = false
      const sel = compSel
      const at = compAt ?? scroll()
      compSel = null
      compAt = null
      pending = null
      const d = diffText(prev, box.value, sel ?? undefined)
      if (d.from === d.to && d.text === "") return
      let bias: Bias = "after"
      if (sel === null || collapsed(sel)) {
         // From a collapsed caret (or an unknown one, after a load) a composition removes no hidden
         // run either (D209): one inside its removal leaves it unapplied, its text lost;
         // one at its end stays, the removal's end mapped before it, as an uncancellable Backspace's.
         const crossed = runsInside(d.from, d.to, false)
         if (crossed.length > 0) return refuse(crossed, sel === null ? d.from : sel.start, at)
         if (d.to > d.from && model.runBefore(d.to) >= 0) bias = "before"
      }
      const c = model.boxChange(d.from, d.to, d.text, bias)
      commit(c, "other", sel === null ? { start: c.from, end: c.to } : toDoc(sel))
   })

   box.addEventListener("keydown", (e) => {
      if (composing || e.isComposing) return
      const letter = /^[a-z]$/i.test(e.key)
         ? e.key.toLowerCase()
         : e.code === "KeyZ"
           ? "z"
           : e.code === "KeyY"
             ? "y"
             : ""
      const redoY = letter === "y" && e.ctrlKey && !e.shiftKey && !onMac()
      if ((e.ctrlKey || e.metaKey) && !e.altKey && (letter === "z" || redoY)) {
         e.preventDefault()
         if (box.readOnly) return
         if (letter === "z" && !e.shiftKey) undo()
         else redo()
         return
      }
      if (!((e.ctrlKey && e.shiftKey) || (e.metaKey && e.altKey))) return
      if (e.code !== "BracketLeft" && e.code !== "BracketRight") return
      e.preventDefault()
      const caretPos = box.selectionDirection === "backward" ? box.selectionStart : box.selectionEnd
      const line = model.lineOf(model.boxToDoc(caretPos))
      if (e.code === "BracketLeft") {
         const s = model.innermostUnfolded(line)
         if (s >= 0) refold(() => model.fold(s))
      } else if (model.folded(line)) refold(() => model.unfold(line))
   })

   const onClip = (e: ClipboardEvent): void => {
      const sel = boxSel()
      if (composing || collapsed(sel) || !e.clipboardData) return
      const c = model.boxChange(sel.start, sel.end, "")
      e.preventDefault()
      e.clipboardData.setData("text/plain", model.text.slice(c.from, c.to))
      if (e.type === "cut" && !box.readOnly) commit(c, "other", { start: c.from, end: c.to })
   }
   box.addEventListener("copy", onClip)
   box.addEventListener("cut", onClip)

   box.addEventListener("dragstart", (e) => {
      const sel = boxSel()
      const doc = toDoc(sel)
      if (doc.end - doc.start !== sel.end - sel.start) e.preventDefault()
   })

   box.addEventListener("scroll", onScroll)
   margin.addEventListener("scroll", place)
   overlay.addEventListener("scroll", place)

   // pressable makes the elements matching selector in container (the arrows in the margin, the
   // hints in the overlay) act on their line (data-line, 0-based out). A press on one leaves the
   // focus and the selection in the box, and the release of the main button over the one of the
   // same line acts. Not the click: draw() replaces every arrow and hint, and a click whose press
   // target a redraw replaced never fires (Chrome fires none), so the container, which outlives the
   // redraws, follows the press by its line, as VS Code's gutter does. A press that leaves the
   // container is dropped. A click no press made (detail 0: a script's) acts at once.
   function pressable(container: HTMLElement, selector: string, act: (line: number) => void): void {
      let pressed = -1
      const lineAt = (e: Event): number => {
         const t = e.target instanceof Element ? e.target.closest<HTMLElement>(selector) : null
         return t === null ? -1 : Number(t.dataset.line) - 1
      }
      container.addEventListener("mousedown", (e) => {
         const line = lineAt(e)
         if (line >= 0) e.preventDefault()
         pressed = e.button === 0 ? line : -1
      })
      container.addEventListener("mouseup", (e) => {
         const line = pressed
         pressed = -1
         if (line >= 0 && e.button === 0 && lineAt(e) === line) act(line)
      })
      container.addEventListener("mouseleave", () => (pressed = -1))
      container.addEventListener("click", (e) => {
         const line = e.detail === 0 ? lineAt(e) : -1
         if (line >= 0) act(line)
      })
   }
   pressable(margin, ".srr-config-arrow", (line) => {
      if (model.regionEnd(line) >= 0) refold(() => (model.folded(line) ? model.unfold(line) : model.fold(line)))
   })
   pressable(overlay, ".srr-config-fold-hint", (line) => refold(() => model.unfold(line)))

   ro?.observe(box)

   // A line, 1-based, clamped to the text now; 0-based out.
   const lineIn = (n: number): number => Math.max(1, Math.min(n, model.lineCount())) - 1

   return {
      el,
      box,
      text: () => model.text,
      folded: () => model.foldedLines().map((l) => l + 1),
      load(text: string): void {
         model.load(text.replace(/\r\n?/g, "\n"))
         model.foldEntries()
         history.clear()
         pending = null
         // A composition in flight ends against the new text: unbounded, its diff is the minimal one.
         compSel = null
         compAt = null
         render({ start: 0, end: 0 }, { top: 0, left: 0 })
      },
      setReadOnly(on: boolean): void {
         box.readOnly = on
      },
      expandAll: () => refold(() => model.unfoldAll()),
      collapseAll: () => refold(() => model.foldAll()),
      openNotes: (isNote) => refold(() => model.unfoldNotes(isNote)),
      anchor(n: number): (select: boolean) => void {
         const a: Anchor = model.anchor(model.lineStart(lineIn(n)))
         return (select) => {
            if (composing) return
            const line = a.live ? model.lineOf(a.pos) : lineIn(n)
            model.unfoldHiding(line)
            const s = model.lineStart(line)
            render({ start: s, end: select ? s + model.lineText(line).length : s }, { top: box.scrollTop, left: 0 })
            // After the focus, which may scroll the box to the selection's end (a long line selected).
            box.focus()
            box.scrollTop = rowOfDoc(s) * lh - box.clientHeight / 2
            box.scrollLeft = 0
            onScroll()
         }
      },
      focus: () => box.focus(),
      dispose: () => ro?.disconnect(),
   }
}
