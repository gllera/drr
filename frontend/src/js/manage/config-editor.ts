// manage/config-editor.ts — the folding configuration editor's view (D209): one text box
// that folds the YAML document by indentation, as VS Code does, over the DOM-free model
// (config-fold.ts) and its own undo history (config-history.ts).
//
// The DOM:
//   div.srr-config-editor
//     div.srr-config-margin[aria-hidden] > div.srr-config-rows (translated by -scrollTop)
//       div.srr-config-row[data-row][data-line]: span.srr-config-mark[title] on a marked line (setMarks),
//         span.srr-config-num, span.srr-config-arrow[data-line]
//     div.srr-config-main
//       textarea.srr-config-text[wrap=off][aria-describedby=srr-config-desc-<n>]
//       div.srr-config-overlay[aria-hidden] > div.srr-config-hints (translated by both scrolls)
//         span.srr-config-fold-line: span.srr-config-fold-text (the folded line's text, hidden),
//           span.srr-config-fold-hint[data-row][data-line]: "⋯" and its span.srr-config-fold-name (a
//             folded top-level section's entry count, the model's hint; else a list entry's name, the
//             owner's entryName option; cut to 80 code points); .srr-config-marked[title] when a line
//             its fold hides is marked
//       (in the overlay too: span.srr-config-probe, the measure below, and the ruler
//       span.srr-config-fold-line.srr-config-ruler, hidden and empty but while the hooks use it)
//     p.srr-config-desc#srr-config-desc-<n>: the box's description, visually hidden (n counts the
//       editors): that list entries are folded, Expand all, and the fold keys, which nothing a
//       screen reader reads says otherwise (the margin and the overlay are aria-hidden), then the
//       owner's sentence (describe)
// data-line is the 1-based document line, data-row the 0-based box row; the end row (the empty row
// under a hidden last line: the document's, or under a scope the span's) has no number, arrow or
// hint. Rows sit at padTop + row × lineHeight, and a hint's line at padLeft: there the layout ends
// the hidden copy of the text where the box ends the line, whatever its glyphs' widths (a
// code-point count overlapped a wide CJK glyph or an emoji), and the hint starts one ch after it.
// The line height and the character width (the caret's column when a fold scrolls it into view) are
// measured on a hidden 64-character span in the box's font: the line height as the layout snaps it
// (Chrome: 1.45 × the font size to 1/64 px), since the computed line-height would put the rows 7 px
// off the box's lines by its 1,000th (the computed value is the fallback, as in jsdom). The span's
// box is read in viewport pixels, so the measure assumes no ancestor transform (a scale would scale
// every row). They are measured at every render (a load, a fold, an undo, a scope move) and when the
// box or the span changes size (a resize, a font load: the ResizeObserver watches both), not on a
// keystroke that leaves the box as typed, which only draws.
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
// The events (the folding design §4–§5). `prev` is the box value last seen or written; `pending` what the last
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
//   - Added rule (D209, extending the folding design §4's anti-goal): an input from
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
//     it. Enter, Tab, Ctrl/Cmd+/ and Alt+arrows are the editing keys' (config-keys.ts,
//     D216), written through edit() below; with them unmounted Tab moves the focus.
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
// horizontal scroll (the folding design §3: the box does not jump); when the operation hides that line, the row
// now holding it goes on top. A selection end a fold hides collapses to the end of the fold's first
// line, and a caret so moved that was in view is scrolled back into view; a caret out of view stays
// there, so an arrow click never jumps to it. An error anchor unfolds down to its line, centres its
// row and scrolls back to the line's start (scrollLeft 0, set after the focus, since a browser may
// scroll a box it focuses to the selection's end). An undo or redo opens the folds hiding its
// selection's ends and scrolls the caret's row into view; an end on the end row is hidden by none,
// so it stays there and its fold stays folded (D216).
//
// The hooks (D214): the assists (colors, live errors, suggestions and the documentation cards), the
// navigation (config-nav.ts, D215) and the editing keys (config-keys.ts, D216) are views
// over the editor, built on these alone. Lines are 0-based and offsets the document's (text()),
// never the box's.
//   - The elements: main (holding the box), the overlay (over the box's client area, clipped to it:
//     what goes in it takes the pointer only where it says so) and the margin. layer(el) puts a
//     layer under the box (in main, before it) and places it as the overlay is placed: over the box's
//     client area, sized at every draw, put back unscrolled at every placement; its removal is
//     returned. geometry() is the last measure (the line height, the padding, the
//     character width); drawnRows() the box rows drawn, and rowLine(row) the line a row shows (-1
//     for the end row and past the rows), so a layer draws the margin's rows at its places.
//   - The events, each on…(fn) returning its unsubscribe, dispose() dropping them all (and every
//     track(), which reads -1 from then on, and every anchor, which falls back to its line number); a listener that throws is reported (reportError) and
//     stops neither the editor nor the others. onDraw after every draw, onPlace at every placement
//     (the box's scroll; every draw places), so a layer follows the scroll as the margin does.
//     onChange after each document change (an edit, an undo, a redo, a replace, a load), never for
//     a refused input or a fold; onCaret after the selection may have moved (those, a fold, an
//     error anchor, a select, a keyup, a pointerup, a scope set or cleared); onScope after a scope
//     is set or cleared (below); onComposition(true) at compositionstart and (false) once
//     compositionend is handled, composing() true between the two, so a view reads it instead of
//     keeping its own copy. Each comes once the box is the model's projection again. The
//     orders: within a draw, onPlace comes before onDraw; after an edit, onDraw (inside its render)
//     comes before onChange, then onCaret, so a view that reads the text redraws on onChange too.
//   - caret() is the selection's end, in the document; caretBox() its row's top, its x where the
//     layout puts it (the ruler: the row's text laid out as a hint's line, a collapsed range's box
//     read at the caret), and the line height, in .srr-config-main's pixels as on screen (the
//     scroll taken off). posAt(x, y), a viewport point, is the offset of the character under it:
//     null off the box's client area, on the end row or below the last row, and more than half a
//     character left of a line's start or right of its end (within that: the start or the end). Its
//     row is the geometry's; within it the ruler, laid on the row and hit-testable for the call, is
//     resolved at the point itself (a row half scrolled out has its middle off the box) by
//     caretPositionFromPoint (or caretRangeFromPoint), and the character before or after that
//     caret whose box holds the point is the one, wide glyphs and emoji included. With no layout
//     (jsdom) both fall back to code points × the character width. posAt's answer is kept for the
//     same point, the box where it was, until the next draw, placement or change, so the views that
//     ask it for one pointermove (the navigation's hover, the card) share one reading.
//   - replace(from, to, text) is the operator's explicit replacement (an opened value written back,
//     config-value-view.ts; a suggestion taken): the one input that may replace a span holding hidden
//     lines (D209's rule binds what the box sends, not this). Its line breaks are written "\n", as a load
//     writes them.
//     It goes through the model (a fold it touches opens, as an edit through a fold), as one
//     "other" step whose undo closes again the folds the write touched, sat next to or opened
//     (each fold before it whose run the change touched or abutted, refolded or not, and each
//     the write or its selection opened; a redo's, those the redo did), leaving every other fold
//     as it is then; the caret goes after the text, its fold opened if it would hide it, and is
//     scrolled into view. Nothing while read-only or during a composition, nor for the text
//     already there: it answers whether it wrote.
//   - selection() is the selection in the document, [start, end]; doc() a DOM-free snapshot of the
//     text, that selection, the folded lines (0-based), the regions and the scope's span, which
//     config-keys.ts's keyEdit reads. edit(from, to, text, {sel,
//     fold}) is the editing keys' write (D216) and ＋ New entry's, and replace's step: its
//     text as given, then the lines `fold` (numbered after it) folded again and sel selected, its
//     folds opened if they would hide it. Its undo closes the same folds again as replace's, and
//     an end on the end row opens none (above), so an undo gives the folds back as they were,
//     but for one case: an undo that drops the scope (D215) judges the end row against the whole
//     document, so a selection that ended on a section's end row opens the section's last fold.
//     A redo folds the same lines again and selects sel. Nothing while read-only or during a
//     composition, nor for the text already there: it answers whether it wrote.
//   - track(line) follows a line through every change: an insertion at its start keeps it on its
//     text, a removal of its line break before it joins it to the line above; its line() reads -1
//     once a change removes all its text and a line break beside it, after a load, and once it is
//     released (release(): it stops costing the edits at once). The editor keeps every followed
//     position in one set, weakly held, a dropped one costing the edits until it is collected: the
//     tracked lines' starts, and the error anchors' (anchor(n)), which never die and move as
//     config-fold.ts's mapPos moves an offset (one inside a removal goes to its start) until a load.
//   - setMarks(marks) takes the live check's marks (the paint's setMarks passes them on): each
//     marked line, 0-based, and its messages. A drawn row whose line is marked gets
//     span.srr-config-mark in its margin row, its title the line's messages, one per line; a drawn
//     hint whose fold hides marked lines (the lines between its row's line and the next row's: it is
//     their outermost fold) gets the class srr-config-marked and their messages in its title, in line
//     order. Every draw draws them with the rows; setMarks moves them on the rows and hints drawn, in
//     place. A line not drawn, outside the scope's span or past the text marks nothing.
//   - describe(extra) puts its owner's sentence after the box's description (the keys of the
//     assists it mounted, which this module does not name), in place of the one put there before;
//     "" leaves the folding's alone. describedBy(id, on) is how a view names an element in the box's
//     aria-describedby: its id put after the ids there (moved last when it is there already), or
//     taken out, the others left alone; the attribute goes when it is empty.
//   - The scope (D215; the model's rules are config-fold.ts's): the box shows one section
//     alone, the span of a head line and its region. enter(line, sel) scopes the model (a line out of
//     range: nothing), puts the caret at the span's start with the box scrolled to the top and the
//     left, or, given a selection sel the span holds, selects sel as select() does (from there: the
//     folds hiding its ends opened, its end scrolled into view) in the same render, and emits
//     onScope, then one onCaret, never onChange: no text changed. leave() shows the
//     whole document again, the head folded again when its entry unfolded it and nothing inside the
//     span changed since, an undo or a redo there included (config-fold.ts's rule, as for an
//     enter() of another line): the selection kept (an end a fold hides collapsed, as folding does,
//     that refold's included), the head line on top of the view (the row now holding it, when a
//     fold hides it), the sideways scroll kept; onScope, then onCaret. A change the model drops
//     the scope for (an undo, a redo or a replace whose change is not inside the
//     span, and every load) emits onScope after its onChange and before its onCaret. An edit
//     through the box never drops it: the box holds the span alone, so Backspace at its start and
//     Delete at its end have nothing to remove. An error anchor's go on a line outside the span
//     leaves first, then does what it does at the root. scope() is the span and its head line,
//     lineOf(from); regionEnd(line) the model's (a span line's ends within the span). select(from,
//     to) selects document offsets: it leaves first when an end lies outside the span, opens the
//     folds hiding either end, scrolls the selection's end into view and emits onCaret. enter,
//     leave and select do nothing during a composition. The margin's numbers stay the document's.

import { FoldModel, columns, diffText, lastAtMost, mapPos, nextColumn, type Bias } from "./config-fold"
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
   // The hooks (D214); lines are 0-based, offsets the document's (text()).
   main: HTMLElement // .srr-config-main, holding the box
   layer(el: HTMLElement): () => void // a layer under the box, placed as the overlay; returns its removal
   overlay: HTMLElement // .srr-config-overlay: over the box's client area
   margin: HTMLElement // .srr-config-margin
   geometry(): { lh: number; padTop: number; padLeft: number; cw: number }
   drawnRows(): [number, number] // the first and last box row drawn
   rowLine(row: number): number // the line a box row shows; -1 for the end row and past the rows
   onDraw(fn: () => void): () => void // after every draw; each on… returns its unsubscribe
   onPlace(fn: (top: number, left: number) => void): () => void // every placement: the box's scroll
   onChange(fn: () => void): () => void // after an edit, an undo, a redo, a load, a replace
   onCaret(fn: () => void): () => void // after the selection may have moved
   onComposition(fn: (on: boolean) => void): () => void
   composing(): boolean // from compositionstart until onComposition(false)
   caret(): number // the selection's end
   caretBox(): CaretBox // in .srr-config-main's pixels, as on screen
   posAt(clientX: number, clientY: number): number | null // the character under a viewport point
   replace(from: number, to: number, text: string): boolean // edit's step, the caret after the text; false: nothing written
   selection(): [number, number] // the selection, start <= end
   // one "other" step, hidden lines included, then o.sel selected (offsets after it) and the lines
   // o.fold folded again; false when nothing was written (read-only, composing, the text already there)
   edit(from: number, to: number, text: string, o: { sel: [number, number]; fold?: number[] }): boolean
   track(line: number): Tracked // a line followed through every change
   setMarks(marks: ReadonlyMap<number, readonly string[]>): void // the marked lines' messages
   describe(extra: string): void // the owner's sentence after the description's, in place of the last
   describedBy(id: string, on: boolean): void // an element's id put in the box's aria-describedby, or taken out
   // The scope (D215): the box shows one section alone.
   enter(line: number, sel?: [number, number]): void // show line and its region alone, sel selected if inside
   leave(): void // show the whole document again
   scope(): { from: number; to: number; line: number } | null // the span shown, and its head line
   onScope(fn: () => void): () => void // after the scope is set, cleared or dropped
   regionEnd(line: number): number // the last line of the region a line starts; -1 for none
   select(from: number, to: number): void // select document offsets, shown
   doc(): Snapshot // the document as a DOM-free reader takes it (config-keys.ts's keyEdit)
}

// The caret's box: its x, its row's top and the line height, in .srr-config-main's pixels (caretBox).
export interface CaretBox {
   x: number
   y: number
   h: number
}

// A snapshot of the document for a DOM-free reader (doc(): config-keys.ts's keyEdit).
export interface Snapshot {
   text: string
   sel: [number, number] // document offsets, start <= end
   folded: number[] // the folded lines, 0-based
   regionEnd(line: number): number // the last line of the region a line starts; -1 for none
   span: { from: number; to: number } | null // the section on show (D215), null at the root
}

const AROUND = 50
const PROBE = 64
// A hint's name is cut to this many code points, "…" its last.
const MAX_HINT = 80
const DESCRIPTION =
   "List entries are folded. Expand all shows every line. " +
   "Ctrl+Shift+] unfolds the block at the cursor, Ctrl+Shift+[ folds it."
// Each editor's description takes its own id.
let editors = 0

// macOS (or iOS), as the browser reports its platform: there Ctrl+Y is the text system's yank, and
// config-keys.ts takes its Mac keys from here too.
export function onMac(): boolean {
   const n = navigator as Navigator & { userAgentData?: { platform?: string } }
   return /mac|iphone|ipad|ipod/i.test(n.userAgentData?.platform || n.platform || "")
}

// The keyboard tests the views share, so each reads a key as the others do: a key or a press with
// any modifier held (Shift too); the letter a key types, else, where the layout types none, the
// letter of its place (KeyZ: z); and Space by its place or its character.
export const modified = (e: MouseEvent | KeyboardEvent): boolean => e.altKey || e.ctrlKey || e.metaKey || e.shiftKey
export function letterOf(e: KeyboardEvent): string {
   if (/^[a-z]$/i.test(e.key)) return e.key.toLowerCase()
   const m = /^Key([A-Z])$/.exec(e.code)
   return m === null ? "" : m[1].toLowerCase()
}
export const isSpace = (e: KeyboardEvent): boolean => e.code === "Space" || e.key === " "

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
// The box's client area in .srr-config-main's pixels.
interface Area {
   left: number
   top: number
   width: number
   height: number
}
type Dir = "forward" | "backward" | "none"
// A write's record (replace's, edit's), its history step's meta: the lines it folds again after its
// change, and the lines before it whose folds its undo closes again.
interface Written {
   fold: number[]
   close: number[]
}
// A line track() follows: line() is the line now, -1 once deleted, after a load or once released.
export interface Tracked {
   line(): number
   release(): void
}
// A position the editor keeps through every change (a tracked line's start, an error anchor's): -1
// once gone. A tracked line's dies with its line and stays on line starts; an anchor's never dies
// (mapPos: one inside a removal goes to its start). ref is its entry in the set.
interface Kept {
   pos: number
   dies: boolean
   ref: WeakRef<Kept>
}
// The caret APIs that resolve a point to a text offset (Chrome has both, jsdom neither).
type Hit = Document & {
   caretPositionFromPoint?: (x: number, y: number) => { offsetNode: Node; offset: number } | null
   caretRangeFromPoint?: (x: number, y: number) => Range | null
}

// The listeners of one hook: a listener that throws is reported, and neither the editor nor the
// other listeners stop. add returns the listener's unsubscribe. The views' own hooks use it too.
export class Listeners<A extends unknown[]> {
   #fns = new Set<(...a: A) => void>()
   add(fn: (...a: A) => void): () => void {
      this.#fns.add(fn)
      return () => void this.#fns.delete(fn)
   }
   emit(...a: A): void {
      for (const fn of [...this.#fns]) {
         try {
            fn(...a)
         } catch (e) {
            reportError(e)
         }
      }
   }
   clear(): void {
      this.#fns.clear()
   }
}

// The length of the code point before offset o of s (1, or 2 for a surrogate pair), and of the one at o.
const cpBefore = (s: string, o: number): number =>
   o >= 2 && /[\udc00-\udfff]/.test(s[o - 1]) && /[\ud800-\udbff]/.test(s[o - 2]) ? 2 : 1
const cpAt = (s: string, o: number): number => ((s.codePointAt(o) ?? 0) > 0xffff ? 2 : 1)

// Whether the layout gives a Range its box (jsdom does not); each editor and paint asks once.
export const rangeRects = (): boolean =>
   typeof Range !== "undefined" && typeof Range.prototype.getBoundingClientRect === "function"
// The viewport box of [a, b) of a text node.
function rectOf(t: Text, a: number, b: number): DOMRect {
   const r = document.createRange()
   r.setStart(t, a)
   r.setEnd(t, b)
   return r.getBoundingClientRect()
}
// The viewport x of the caret at offset off of a text node, where the layout puts it: a collapsed
// range's box, else (a collapsed range with no box) the edge of the character beside it; null with
// none (no layout). The editor's ruler and the paint's rows are read with it.
export function caretLeft(t: Text, off: number): number | null {
   const at = rectOf(t, off, off)
   if (at.height > 0) return at.left
   if (off > 0) {
      const b = rectOf(t, off - 1, off)
      if (b.height > 0) return b.right
   }
   if (off < t.length) {
      const b = rectOf(t, off, off + 1)
      if (b.height > 0) return b.left
   }
   return null
}

// A name cut to MAX_HINT code points.
function cut(s: string): string {
   const cs = Array.from(s)
   return cs.length > MAX_HINT ? cs.slice(0, MAX_HINT - 1).join("") + "…" : s
}

// o.now is the history's clock; o.entryName(line) a folded list entry's name for its hint (the owner's,
// which reads the schema: config-doors.ts's entryName), "" for none.
export function foldEditor(o: { now?: () => number; entryName?: (line: number) => string } = {}): FoldEditor {
   const now = o.now ?? (() => performance.now())
   const model = new FoldModel()
   const history = new History<Written>()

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
   // A row's text laid out as a hint's line is (caretBox, posAt); empty between two uses.
   const ruler = h("span", { class: "srr-config-fold-line srr-config-ruler" })
   ruler.style.visibility = "hidden"
   const overlay = h("div", { class: "srr-config-overlay", "aria-hidden": "true" }, hintsEl, probe, ruler)
   const main = h("div", { class: "srr-config-main" }, box, overlay)
   const el = h("div", { class: "srr-config-editor" }, margin, main, desc)

   let prev = ""
   let pending: Pending | null = null
   let composing = false
   // The composition as the views see it (composing()): raised with composing, lowered only once
   // compositionend is handled, with onComposition(false), so the composed change's own hooks still
   // see it.
   let composition = false
   let compSel: Sel | null = null
   let compAt: Scroll | null = null
   // The metrics (measured at each render and resize) and the rows drawn.
   let lh = 16
   let padTop = 0
   let padLeft = 0
   let cw = 0
   let drawn: [number, number] = [0, -1]
   // The layers under the box (layer()), placed as the overlay is.
   const layers = new Set<HTMLElement>()
   // posAt's last answer, for the same point with the box where it was and scrolled as it was, until
   // the next draw, placement or change (each moves epoch on): the navigation's hover and the card
   // both ask it for every pointermove.
   let epoch = 0
   let lastAt: { epoch: number; key: string; pos: number | null } | null = null
   // The marks (setMarks): each marked line's messages, in line order.
   let marks: ReadonlyMap<number, readonly string[]> = new Map()
   // It redraws the rows when the box's size changes (one with no height draws none, see draw).
   const ro = typeof ResizeObserver === "undefined" ? null : new ResizeObserver(() => redraw())
   // The hooks' listeners, and the positions kept (weakly: a reader dropped costs the edits nothing
   // once collected; one released, at once).
   const hooks = {
      draw: new Listeners<[]>(),
      place: new Listeners<[number, number]>(),
      change: new Listeners<[]>(),
      caret: new Listeners<[]>(),
      composition: new Listeners<[boolean]>(),
      scope: new Listeners<[]>(),
   }
   const kept = new Set<WeakRef<Kept>>()
   function keep(pos: number, dies: boolean): Kept {
      const k = { pos, dies } as Kept
      k.ref = new WeakRef(k)
      kept.add(k.ref)
      return k
   }
   const release = (k: Kept): void => {
      k.pos = -1
      kept.delete(k.ref)
   }
   // Every position kept is gone from now on: a track() reads -1, an anchor its line number.
   const untrack = (): void => {
      for (const ref of kept) {
         const k = ref.deref()
         if (k !== undefined) k.pos = -1
      }
      kept.clear()
   }
   // Whether a scope was last reported (onScope): a change that drops it reports it after its
   // onChange.
   let scoped = false
   const edited = (): void => {
      hooks.change.emit()
      if (scoped && model.scope() === null) {
         scoped = false
         hooks.scope.emit()
      }
      hooks.caret.emit()
   }

   const boxSel = (): Sel => ({ start: box.selectionStart, end: box.selectionEnd })
   const toDoc = (s: Sel): Sel => ({ start: model.boxToDoc(s.start), end: model.boxToDoc(s.end) })
   const collapsed = (s: Sel): boolean => s.start === s.end
   // A document position no row shows: mapped to the box and back, it lands elsewhere.
   const hidden = (pos: number): boolean => model.boxToDoc(model.docToBox(pos)) !== pos
   const scroll = (): Scroll => ({ top: box.scrollTop, left: box.scrollLeft })
   // A document position outside the scope's span (never, with no scope).
   const outside = (pos: number): boolean => {
      const s = model.scope()
      return s !== null && (pos < s.from || pos > s.to)
   }
   // A document offset on the end row (the row under a hidden last line shown, D209): the end of
   // the text the box shows, the span's under a scope, while a fold hides the line holding it. No
   // fold hides the end row: its box offset is the projection's end.
   const onEndRow = (pos: number): boolean => {
      if (pos !== (model.scope()?.to ?? model.text.length)) return false
      const rows = model.rows()
      return rows[rows.length - 1] < 0
   }
   const toBox = (pos: number): number => (onEndRow(pos) ? model.projection().length : model.docToBox(pos))
   // sel, or, when a fold hides an end of it, the caret at the end of that fold's first line.
   const shown = (sel: Sel): Sel => {
      const lost = hidden(sel.start) ? sel.start : hidden(sel.end) ? sel.end : -1
      if (lost < 0) return sel
      const c = model.boxToDoc(model.docToBox(lost))
      return { start: c, end: c }
   }

   // The row showing a document position (a hidden one: its fold's first line).
   function rowOfDoc(pos: number): number {
      const rows = model.rows()
      // The end row (-1) is no line's.
      const n = rows[rows.length - 1] < 0 ? rows.length - 1 : rows.length
      return lastAtMost(n, (i) => rows[i], model.lineOf(pos))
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

   // The box's client area in .srr-config-main's pixels, read before the writes that place on it.
   const clientArea = (): Area => ({
      left: box.offsetLeft + box.clientLeft,
      top: box.offsetTop + box.clientTop,
      width: box.clientWidth,
      height: box.clientHeight,
   })
   // An element over the box's client area a, as the overlay and the layers are (CSSOM).
   function cover(e: HTMLElement, a: Area): void {
      e.style.left = `${a.left}px`
      e.style.top = `${a.top}px`
      e.style.width = `${a.width}px`
      e.style.height = `${a.height}px`
   }
   // An element put back unscrolled (a browser's find may scroll an overflow: hidden box).
   function unscroll(e: HTMLElement): void {
      if (e.scrollTop !== 0) e.scrollTop = 0
      if (e.scrollLeft !== 0) e.scrollLeft = 0
   }

   // place puts the margin's and the hints' rows at the box's scroll s (the box's client area's top
   // at top), every element over it put back unscrolled first (draw does that before its own
   // writes: unscrolled), and emits onPlace. Every read comes before the first write.
   function place(s: Scroll = scroll(), top = box.offsetTop + box.clientTop, unscrolled = false): void {
      epoch++
      if (!unscrolled) for (const e of [margin, overlay, ...layers]) unscroll(e)
      rowsEl.style.transform = `translateY(${top - s.top}px)`
      hintsEl.style.transform = `translate(${-s.left}px, ${-s.top}px)`
      hooks.place.emit(s.top, s.left)
   }

   // A margin row's mark: span.srr-config-mark, its line's messages in its title; "" for a line not
   // marked.
   const markOf = (line: number): HTMLElement | "" => {
      const msgs = marks.get(line)
      return msgs === undefined ? "" : h("span", { class: "srr-config-mark", title: msgs.join("\n") })
   }
   // A folded row's hint marked with the messages of the lines its fold hides, the lines up to the next
   // row's (past the last row: up to the last line shown), in line order; unmarked for none.
   function markHint(hint: HTMLElement, r: number): void {
      const out: string[] = []
      if (marks.size > 0) {
         const rows = model.rows()
         const next = r + 1 < rows.length && rows[r + 1] >= 0 ? rows[r + 1] : lastLine() + 1
         for (const [l, msgs] of marks) if (l > rows[r] && l < next) out.push(...msgs)
      }
      hint.classList.toggle("srr-config-marked", out.length > 0)
      if (out.length > 0) hint.title = out.join("\n")
      else hint.removeAttribute("title")
   }
   // The last line the box shows from: the span's under a scope, else the text's.
   function lastLine(): number {
      const s = model.scope()
      return s === null ? model.lineCount() - 1 : model.lineOf(s.to)
   }

   // draw draws the rows in view and around them, and says whether it did. It reads the box (its
   // client area, its scroll, the rows in view) and puts the elements over it back unscrolled before
   // it writes anything, so its writes force no layout of their own.
   function draw(): boolean {
      epoch++
      const area = clientArea()
      const all = area.height <= 0
      if (all && ro !== null) return false
      const at = scroll()
      for (const e of [margin, overlay, ...layers]) unscroll(e)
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
            markOf(line),
            h("span", { class: "srr-config-num" }, num),
            h("span", { class: "srr-config-arrow", "data-line": num }, glyph),
         )
         row.style.top = top
         rowFrag.append(row)
         if (!folded) continue
         const name = model.hint(line) || cut(o.entryName?.(line) ?? "")
         const hint = h(
            "span",
            { class: "srr-config-fold-hint", "data-row": r, "data-line": num },
            name === "" ? "⋯" : "⋯ ",
            name === "" ? "" : h("span", { class: "srr-config-fold-name" }, name),
         )
         markHint(hint, r)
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
      for (const e of [overlay, ...layers]) cover(e, area)
      place(at, area.top, true)
      hooks.draw.emit()
      return true
   }

   function redraw(): void {
      measure()
      draw()
   }

   // A scroll out of the rows drawn draws them anew (which places them); any other only places them.
   function onScroll(): void {
      const [a, b] = inView()
      if ((a < drawn[0] || b > drawn[1]) && draw()) return
      place()
   }

   // Scroll the row (and, sideways, the column: code points × the character width) of a document
   // position into view.
   function reveal(pos: number, sideways = true): void {
      const ch = box.clientHeight
      if (ch <= 0) return
      const end = onEndRow(pos)
      const at = model.boxToDoc(model.docToBox(pos))
      const y = padTop + (end ? model.rows().length - 1 : rowOfDoc(at)) * lh
      if (y < box.scrollTop) box.scrollTop = Math.max(0, y - padTop)
      else if (y + lh > box.scrollTop + ch) box.scrollTop = y + lh + padTop - ch
      if (!sideways || cw <= 0) return
      const x = padLeft + (end ? 0 : columns(model.text.slice(model.lineStart(model.lineOf(at)), at)) * cw)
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
      box.setSelectionRange(toBox(sel.start), toBox(sel.end), dir)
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
      const sel = toDoc(boxSel())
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
      const kept = shown(sel)
      if (topLine >= 0) {
         const s = model.lineStart(topLine)
         top = padTop + rowOfDoc(s) * lh + (hidden(s) ? 0 : within)
      }
      render(kept, { top, left }, dir, kept !== sel && seen)
      hooks.caret.emit()
   }

   // unscope shows the whole document again, if a scope is set: the selection kept (an end a fold
   // hides collapsed, as folding does), the head line's row on top of the view, the sideways scroll
   // kept; onScope then, and the caller's onCaret.
   function unscope(): void {
      const span = model.scope()
      if (span === null) return
      const dir = box.selectionDirection
      const sel = toDoc(boxSel())
      model.clearScope()
      pending = null
      // The head line starts the span; with no text changed, it starts there still.
      const top = padTop + rowOfDoc(span.from) * lh
      render(shown(sel), { top, left: box.scrollLeft }, dir)
      scoped = false
      hooks.scope.emit()
   }

   // apply applies a document change to the model and moves the positions kept through it (mapPos).
   // A tracked line is deleted when the change removes all its text and a line break beside it; one
   // whose line break before it goes, its text kept, joins the line above; one that gets an insertion
   // at its start keeps its text, after the insertion.
   function apply(c: Change): Change {
      epoch++
      const old = model.text
      const inverse = model.apply(c)
      for (const ref of kept) {
         const k = ref.deref()
         if (k === undefined) {
            kept.delete(ref)
            continue
         }
         const s = k.pos
         if (k.dies && c.from <= s && s <= c.to) {
            const nl = old.indexOf("\n", s)
            const e = nl < 0 ? old.length : nl
            if (c.to > e || (c.from < s && c.to >= e)) {
               release(k)
               continue
            }
         }
         const p = mapPos(s, c)
         k.pos = k.dies ? model.lineStart(model.lineOf(p)) : p
      }
      return inverse
   }

   function commit(c: Change, kind: StepKind, before: Sel): void {
      const inverse = apply(c)
      const at = c.from + c.text.length
      const after = { start: at, end: at }
      history.push(c, inverse, kind, before, after, now())
      if (model.projection() !== box.value) render(after, null)
      else {
         // The metrics stay: a resize or a font load re-measures (the ResizeObserver).
         prev = box.value
         draw()
      }
      edited()
   }

   // Opens the folds hiding sel's ends; an end on the end row is hidden by none (an undo of Enter
   // there leaves the last line folded).
   function unhide(sel: Sel): void {
      for (const p of [sel.start, sel.end]) if (!onEndRow(p)) model.unfoldHiding(model.lineOf(p))
   }

   function travel(sel: Sel): void {
      unhide(sel)
      render(sel, null)
   }

   // The end of a line's text: a fold's first line's end, S1 in config-fold.ts.
   const textEnd = (l: number): number => model.lineStart(l) + model.lineText(l).length

   // applyWrite applies a write's change (replace's, edit's), folds again its lines `fold`
   // (numbered after it), then opens the folds hiding sel, its selection after. Recorded for its
   // undo are the folds it opened, in the lines before it: each fold before it whose run the
   // change touches or abuts ([S1, E] meets [from, to]: apply opens those it touches, and the
   // undo's inverse may open one it abuts, Enter's line after a run that ends the text), whether
   // or not it folds again after, and each other fold before it that is not folded after (one
   // apply opened because its region no longer ends where its run did, Tab pulling the next line
   // into it; one the selection opened). A fold still folded after, outside the text written, has
   // its first line's end before the change, where it stays, or at or past its end, where it
   // moves by the length the change adds; so it maps back to the one it was.
   function applyWrite(c: Change, fold: readonly number[], sel: Sel): [Change, Written] {
      const was = new Map<number, number>()
      const close: number[] = []
      for (const l of model.foldedLines()) {
         const s1 = textEnd(l)
         const last = model.regionEnd(l)
         const e = last + 1 < model.lineCount() ? model.lineStart(last + 1) : model.text.length
         was.set(s1, l)
         if (s1 <= c.to && c.from <= e) close.push(l)
      }
      const inverse = apply(c)
      for (const l of fold) model.fold(l)
      unhide(sel)
      // Each fold still folded maps back to the one it was; the rest were opened (by apply, which
      // also opens a fold whose region no longer ends where its run did, or by the selection).
      const delta = c.text.length - (c.to - c.from)
      for (const l of model.foldedLines()) {
         const e = textEnd(l)
         if (e >= c.from && e < c.from + c.text.length) continue
         was.delete(e < c.from ? e : e - delta)
      }
      for (const b of was.values()) if (!close.includes(b)) close.push(b)
      return [inverse, { fold: [...fold], close }]
   }

   // write is replace's and edit's step: the change through applyWrite, one "other" step from the
   // box's selection to sel, the box rendered with sel selected and its end scrolled into view.
   function write(c: Change, sel: Sel, fold: readonly number[]): void {
      const before = toDoc(boxSel())
      const [inverse, w] = applyWrite(c, fold, sel)
      pending = null
      history.push(c, inverse, "other", before, sel, now(), w)
      render(sel, null)
      edited()
   }

   // An undo of a write also closes again the folds it opened, each that is still a fold; every
   // other fold stays as it is.
   function undo(): void {
      const s = history.undo()
      if (s === null) return
      for (let i = s.inverses.length - 1; i >= 0; i--) apply(s.inverses[i])
      if (s.meta !== undefined) for (const l of s.meta.close) model.fold(l)
      travel(s.before)
      edited()
   }

   // A redo of a write folds its lines again and records the folds it opens itself, for the next
   // undo.
   function redo(): void {
      const s = history.redo()
      if (s === null) return
      if (s.meta !== undefined) s.meta = applyWrite(s.changes[0], s.meta.fold, s.after)[1]
      else for (const c of s.changes) apply(c)
      travel(s.after)
      edited()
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
      hooks.caret.emit()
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
      composition = true
      compSel = boxSel()
      compAt = scroll()
      pending = null
      hooks.composition.emit(true)
   })

   box.addEventListener("compositionend", () => {
      if (!composing) return
      composing = false
      try {
         composed()
      } finally {
         composition = false
         hooks.composition.emit(false)
      }
   })

   function composed(): void {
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
   }

   box.addEventListener("keydown", (e) => {
      if (composing || e.isComposing) return
      const letter = letterOf(e)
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
   margin.addEventListener("scroll", () => place())
   overlay.addEventListener("scroll", () => place())
   // The selection may have moved (a key, a pointer, a selection made); changes say it themselves.
   for (const type of ["select", "keyup", "pointerup"]) box.addEventListener(type, () => hooks.caret.emit())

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

   // A font load changes the probe's size: the metrics are measured again.
   ro?.observe(box)
   ro?.observe(probe)

   // A write's span must lie in the text.
   function inText(what: string, from: number, to: number): void {
      if (!(Number.isInteger(from) && Number.isInteger(to) && 0 <= from && from <= to && to <= model.text.length))
         throw new RangeError(`${what} [${from}, ${to}) outside the text [0, ${model.text.length}]`)
   }

   // A line, 1-based, clamped to the text now; 0-based out.
   const lineIn = (n: number): number => Math.max(1, Math.min(n, model.lineCount())) - 1

   // The ruler holding a row's text, laid out on box row `row` as the box lays the row (in the
   // overlay, which covers the box's client area), for the length of use, then emptied again.
   function measured<T>(text: string, row: number, use: (t: Text) => T): T {
      const left = `${padLeft - box.scrollLeft}px`
      const top = `${padTop + row * lh - box.scrollTop}px`
      ruler.textContent = text
      ruler.style.left = left
      ruler.style.top = top
      try {
         return use(ruler.firstChild as Text)
      } finally {
         ruler.textContent = ""
      }
   }
   const rects = rangeRects()
   // The distance from a row's text start to the caret at its offset col: where the layout puts it,
   // else code points × the character width (no layout: jsdom).
   function widthTo(text: string, row: number, col: number): number {
      if (col <= 0) return 0
      const est = columns(text.slice(0, col)) * cw
      if (!rects) return est
      return measured(text, row, (t) => {
         const x = caretLeft(t, col)
         return x === null ? est : x - ruler.getBoundingClientRect().left
      })
   }

   // The offset in a row's text of the character under a viewport point on that row (x: its offset
   // from the text's start); the text's end within half a character right of it, and its start
   // within half a character left of it; null further out. The layout says it when it can: the
   // ruler, briefly hit-testable, resolves the point to a caret offset (caretPositionFromPoint, or
   // caretRangeFromPoint) at the point's own height, and the character there or before it whose box
   // holds the point is the one. Else the geometry: code points × the character width, tabs to
   // their stops.
   function colAt(text: string, row: number, x: number, clientX: number, clientY: number): number | null {
      const half = cw / 2
      const hit = document as Hit
      if (text !== "" && rects && (hit.caretPositionFromPoint || hit.caretRangeFromPoint)) {
         const col = measured(text, row, (t): number | null | undefined => {
            const r = ruler.getBoundingClientRect()
            if (r.width <= 0) return undefined
            if (clientX >= r.right) return clientX - r.right <= half ? text.length : null
            if (clientX < r.left) return r.left - clientX <= half ? 0 : null
            // At the point's own height (on the box: a row half scrolled out has its middle off it),
            // held inside the ruler's box.
            const y = Math.min(Math.max(clientY, r.top), r.bottom - 0.5)
            const s = ruler.style
            s.visibility = "visible"
            s.color = "transparent"
            s.pointerEvents = "auto"
            let o = -1
            try {
               if (hit.caretPositionFromPoint) {
                  const p = hit.caretPositionFromPoint(clientX, y)
                  if (p?.offsetNode === t) o = p.offset
               } else {
                  const p = hit.caretRangeFromPoint!(clientX, y)
                  if (p?.startContainer === t) o = p.startOffset
               }
            } finally {
               s.visibility = "hidden"
               s.color = ""
               s.pointerEvents = ""
            }
            if (o < 0) return undefined
            const holds = (a: number, b: number): boolean => {
               const q = rectOf(t, a, b)
               return q.left <= clientX && clientX < q.right
            }
            if (o < text.length && holds(o, o + cpAt(text, o))) return o
            if (o > 0 && holds(o - cpBefore(text, o), o)) return o - cpBefore(text, o)
            return o
         })
         if (col !== undefined) return col
      }
      if (cw <= 0) return null
      const c = x / cw
      if (c < 0) return c >= -0.5 ? 0 : null
      let at = 0
      let i = 0
      for (const ch of text) {
         at = nextColumn(at, ch)
         if (c < at) return i
         i += ch.length
      }
      return c - at <= 0.5 ? text.length : null
   }

   // The editing keys' write (config-keys.ts), ＋ New entry's (config-nav.ts) and replace's: [from, to)
   // of the document becomes text, whatever folds it crosses, as one "other" step whose undo closes
   // again the folds the write touched, sat next to or opened; then sel selected (offsets after it,
   // clamped to the text) and the lines `fold` folded again. Nothing, and false, while read-only or
   // during a composition, and for the text already there; a span outside the text throws.
   function edit(from: number, to: number, text: string, o: { sel: [number, number]; fold?: number[] }): boolean {
      if (box.readOnly || composing) return false
      inText("edit", from, to)
      if (model.text.slice(from, to) === text) return false
      const n = model.text.length + text.length - (to - from)
      const clamp = (p: number): number => Math.max(0, Math.min(p, n))
      const sel = { start: clamp(Math.min(...o.sel)), end: clamp(Math.max(...o.sel)) }
      write({ from, to, text }, sel, o.fold ?? [])
      return true
   }

   // posAt's answer, b the box's viewport rect.
   function posIn(b: DOMRect, clientX: number, clientY: number): number | null {
      const x = clientX - b.left - box.clientLeft
      const y = clientY - b.top - box.clientTop
      if (x < 0 || y < 0 || x >= box.clientWidth || y >= box.clientHeight || lh <= 0) return null
      const rows = model.rows()
      const row = Math.floor((y + box.scrollTop - padTop) / lh)
      const line = row >= 0 && row < rows.length ? rows[row] : -1
      if (line < 0) return null
      const col = colAt(model.lineText(line), row, x + box.scrollLeft - padLeft, clientX, clientY)
      return col === null ? null : model.lineStart(line) + col
   }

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
         // No line of the old text is a line of the new one.
         untrack()
         render({ start: 0, end: 0 }, { top: 0, left: 0 })
         edited()
      },
      setReadOnly(on: boolean): void {
         box.readOnly = on
      },
      expandAll: () => refold(() => model.unfoldAll()),
      collapseAll: () => refold(() => model.foldAll()),
      openNotes: (isNote) => refold(() => model.unfoldNotes(isNote)),
      anchor(n: number): (select: boolean) => void {
         const a = keep(model.lineStart(lineIn(n)), false)
         return (select) => {
            if (composing) return
            const line = a.pos >= 0 ? model.lineOf(a.pos) : lineIn(n)
            if (outside(model.lineStart(line))) unscope()
            model.unfoldHiding(line)
            const s = model.lineStart(line)
            render({ start: s, end: select ? s + model.lineText(line).length : s }, { top: box.scrollTop, left: 0 })
            // After the focus, which may scroll the box to the selection's end (a long line selected).
            box.focus()
            box.scrollTop = rowOfDoc(s) * lh - box.clientHeight / 2
            box.scrollLeft = 0
            onScroll()
            hooks.caret.emit()
         }
      },
      focus: () => box.focus(),
      dispose(): void {
         ro?.disconnect()
         for (const l of Object.values(hooks)) l.clear()
         untrack()
      },

      main,
      overlay,
      margin,
      layer(el: HTMLElement): () => void {
         main.insertBefore(el, box)
         layers.add(el)
         cover(el, clientArea())
         unscroll(el)
         return () => {
            layers.delete(el)
            el.remove()
         }
      },
      geometry: () => ({ lh, padTop, padLeft, cw }),
      drawnRows: () => [drawn[0], drawn[1]],
      rowLine(row: number): number {
         const rows = model.rows()
         return row >= 0 && row < rows.length ? rows[row] : -1
      },
      onDraw: (fn) => hooks.draw.add(fn),
      onPlace: (fn) => hooks.place.add(fn),
      onChange: (fn) => hooks.change.add(fn),
      onCaret: (fn) => hooks.caret.add(fn),
      onComposition: (fn) => hooks.composition.add(fn),
      composing: () => composition,
      caret: () => model.boxToDoc(box.selectionEnd),
      caretBox(): CaretBox {
         // The box read before the ruler is written.
         const a = clientArea()
         const s = scroll()
         const p = box.selectionEnd
         const v = box.value
         const start = v.lastIndexOf("\n", p - 1) + 1
         const end = v.indexOf("\n", p)
         const row = model.rowAt(p)
         const w = widthTo(v.slice(start, end < 0 ? v.length : end), row, p - start)
         return { x: a.left + padLeft + w - s.left, y: a.top + padTop + row * lh - s.top, h: lh }
      },
      posAt(clientX: number, clientY: number): number | null {
         const b = box.getBoundingClientRect()
         const key = `${clientX} ${clientY} ${b.left} ${b.top} ${box.scrollLeft} ${box.scrollTop}`
         if (lastAt !== null && lastAt.epoch === epoch && lastAt.key === key) return lastAt.pos
         const pos = posIn(b, clientX, clientY)
         lastAt = { epoch, key, pos }
         return pos
      },
      // The operator's explicit replacement (an opened value written back, a suggestion taken): edit's
      // step, its line breaks written "\n", the caret after the text.
      replace(from: number, to: number, text: string): boolean {
         const t = text.replace(/\r\n?/g, "\n")
         const at = from + t.length
         return edit(from, to, t, { sel: [at, at] })
      },
      selection(): [number, number] {
         const s = toDoc(boxSel())
         return [s.start, s.end]
      },
      edit,
      track(line: number): Tracked {
         const k: Kept | null = line >= 0 && line < model.lineCount() ? keep(model.lineStart(line), true) : null
         return {
            line: () => (k === null || k.pos < 0 ? -1 : model.lineOf(k.pos)),
            release(): void {
               if (k !== null) release(k)
            },
         }
      },
      setMarks(m: ReadonlyMap<number, readonly string[]>): void {
         marks = new Map([...m].sort((p, q) => p[0] - q[0]))
         // In place: no row is drawn again.
         for (const row of rowsEl.querySelectorAll<HTMLElement>(".srr-config-row")) {
            row.querySelector(".srr-config-mark")?.remove()
            const mark = markOf(Number(row.dataset.line) - 1)
            if (mark !== "") row.prepend(mark)
         }
         for (const hint of hintsEl.querySelectorAll<HTMLElement>(".srr-config-fold-hint"))
            markHint(hint, Number(hint.dataset.row))
      },
      describe(extra: string): void {
         desc.textContent = extra === "" ? DESCRIPTION : `${DESCRIPTION} ${extra}`
      },
      describedBy(id: string, on: boolean): void {
         const ids = (box.getAttribute("aria-describedby") ?? "").split(/\s+/).filter((t) => t !== "" && t !== id)
         if (on) ids.push(id)
         if (ids.length > 0) box.setAttribute("aria-describedby", ids.join(" "))
         else box.removeAttribute("aria-describedby")
      },

      enter(line: number, sel?: [number, number]): void {
         if (composing || !(Number.isInteger(line) && line >= 0 && line < model.lineCount())) return
         model.setScope(line)
         pending = null
         const span = model.scope()!
         const s = sel === undefined ? null : { start: Math.min(...sel), end: Math.max(...sel) }
         if (s !== null && span.from <= s.start && s.end <= span.to) {
            // Selected as select() selects it, from the box at the top and the left.
            unhide(s)
            render(s, { top: 0, left: 0 }, "none", true)
         } else render({ start: span.from, end: span.from }, { top: 0, left: 0 })
         scoped = true
         hooks.scope.emit()
         hooks.caret.emit()
      },
      leave(): void {
         if (composing || model.scope() === null) return
         unscope()
         hooks.caret.emit()
      },
      scope(): { from: number; to: number; line: number } | null {
         const s = model.scope()
         return s === null ? null : { from: s.from, to: s.to, line: model.lineOf(s.from) }
      },
      onScope: (fn) => hooks.scope.add(fn),
      regionEnd: (line) => model.regionEnd(line),
      select(from: number, to: number): void {
         if (composing) return
         const clamp = (p: number): number => Math.max(0, Math.min(p, model.text.length))
         const sel = { start: clamp(Math.min(from, to)), end: clamp(Math.max(from, to)) }
         if (outside(sel.start) || outside(sel.end)) unscope()
         travel(sel)
         hooks.caret.emit()
      },
      doc(): Snapshot {
         const s = toDoc(boxSel())
         const span = model.scope()
         return {
            text: model.text,
            sel: [s.start, s.end],
            folded: model.foldedLines(),
            regionEnd: (l) => model.regionEnd(l),
            span: span === null ? null : { from: span.from, to: span.to },
         }
      },
   }
}
