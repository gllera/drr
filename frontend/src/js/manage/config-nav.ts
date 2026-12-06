// manage/config-nav.ts — the configuration editor's navigation (D215): the folding editor
// (config-editor.ts, D209) moves through the YAML document like a directory. A click on a field's name, or
// on a list entry's dash, shows that section alone (the editor's scope) or opens that value raw in the
// editor's place (config-value-view.ts); a path above names the place and climbs back; F2 and Escape
// drive it from the keyboard. What a position opens is config-doors.ts's; this module acts on it.
//
// The DOM: nav.srr-config-path[aria-label="Configuration path"] holds the steps (below), and
// div.srr-config-field the levels' elements, the document editor's first; only the top level's shows, the
// ones below it stay mounted, hidden, so a value's way back finds its editor as it left it.
//
// The levels, a stack. Level 0 is the document's editor, with a section path ([] at its root). Opening a
// value pushes a level: a ValueView over the level below, which it writes into when it is left. A view of
// a `yaml` node (a transform's spec) holds a nested editor, which is an editor level of its own: doors on
// its box, its own section path, over the node's `yaml` schema, and its description naming its keys
// (NESTED_KEYS). Every editor level runs the same code (mount): the doors, the hover, the keys and the
// hooks below. The scroll of the level below is saved when a value opens over it, since a hidden box
// loses its scroll in a browser. Given o.keys (config.ts: config-keys.ts's mount, D216),
// a nested editor gets the editing keys too, with the document's Tab mode, unmounted with its
// level, and its description names them after NESTED_KEYS (keysSentence).
//
// Doors. A click on an editor level's box acts when it is a plain click: detail 1 (a double click's first
// click only), button 0, no Shift, Alt, Ctrl or Meta, the box neither composing nor read-only, its
// selection collapsed, and the preceding mousedown's posAt the same offset as the click's (a drag, or a
// press and release on two characters, is not one). That offset goes through doorAt: a section door
// enters its line (the editor's enter), a value door opens a value level, a select door selects its
// scalar (select(sc.from, sc.to)), so typing replaces it. The browser's own caret placement on the press
// is left alone, so a drag, Shift+click and Alt+click are the browser's, and a click off a door only
// places the caret.
//
// Hover. A pointermove over an editor level's box with no button and no modifier (Shift, Alt, Ctrl, Meta)
// held, not composing and not read-only puts the door under posAt on the paint (setDoor: its underline)
// and the class srr-config-on-door on the editor's element (the pointer cursor, manage.css). Both clear
// when no door is under the pointer, on pointerleave, on every change, every scope move and every
// placement (onPlace: a scroll, a redraw, which move the text from under a pointer at rest) of that
// editor, on a composition, and on a modifier's keydown anywhere in the document (a modified click is
// not a door's: Alt+click is the caret's).
//
// Keys, from a bubble-phase keydown on the level's element, with no modifier and not composing (the
// assists claim theirs in the capture phase on the editor's element, so a popup's or a card's Escape never
// reaches this one). Claiming is preventDefault and stopPropagation. A nested editor's editing keys
// listen on its element, inside the level's, so they hear a key first; they claim neither F2 nor
// Escape.
//   - F2: on an editor level, the door of the caret's line (doorOfLine: the click's door of its key or
//     its dash area, so F2 on a value's text opens its field); nothing, unclaimed, for none or while
//     read-only. On a raw value level it leaves the value.
//   - Escape: a raw value leaves. An editor level in a section climbs to the parent path, the section's
//     path less its last segment: the nearest place at or above it whose head line (headOf) heads a
//     region is entered (placeAbove: a head with no region, a hand-written compact list's key, would show
//     its line alone, so it is passed over), or for none the root (leave). The caret then goes back to
//     the start of the section it left, the line the operator came from, scrolled into view (the editor's
//     select, which keeps the scope and opens no fold over that line), when the place entered holds it. A
//     nested editor at its root leaves its value (the spec). Level 0 at its root does not claim it: the
//     page's Escape.
//
// Leaving a value (Escape, F2 in a raw value, a path step, closeValues) runs its commit() when it is
// pending (an unchanged value has nothing to write, and one holding a carriage return opens read-only and
// would refuse for good). "refused" stays, the view's message under the field, and the move stops there.
// Otherwise the view is disposed and the level popped: the level below shows again, its box focused when
// the focus was in the value, then its saved scroll put back (after the focus, which may scroll a box to
// its selection), and the caret where the write left it (replace's: after the written value) or where it
// was. A write not inside the section's span drops the editor's scope (a kept block, `|+`, whose trailing
// blank lines run past the region's last non-blank line): the section the value was opened from is then
// entered again (placeAbove) before the scroll is put back, the caret where the write left it, or at the
// section's nearest end when that lies outside it.
//
// The path. Its steps are o.root, then the words (config-doors.ts's words: a key as itself, a list item
// by its label members, else its 1-based index) of level 0's shown path, then, for each value level, of
// the path shown inside it. Each step is a pair: a level, and a path prefix in that level's document;
// the value itself is its own level's []. A level's shown path is its section path, or, while a value is
// open over it, the value's full path in its document (whose earlier segments are this level's places,
// its last the value's own step). Every step but the last is a button.srr-config-step[type=button]; the
// last a span.srr-config-step[aria-current=location]; between two, span.srr-config-sep[aria-hidden]
// holding ›. A value's words are read when it opens (the document under it does not change while it is
// open); a section's on every draw, so an edited label shows. The steps are drawn again only when they
// change. Clicking a step closes the value levels above its level, innermost first, stopping at a refusal
// (the refused view keeps the focus); then, at its level, the place already on show (the one a value was
// opened from) shows again as Escape leaves it, its box focused, then its saved scroll put back and its
// caret where it was; the parent of the section on show is climbed to as Escape climbs; any other is
// entered (placeAbove(prefix)), or left for [] (or no place above), and that box focused. A step up more
// than one level puts the caret on the head line of the entry on the way (the shortest place on the old
// path below the one entered that heads a region, else the old section: where repeated Escapes would
// leave it), scrolled into view, every entry left folded, as `cd ../..` marks the folder it came through.
//
// The hooks of each editor level. onChange: the hover clears; when the change is not a value's own write
// (commit) and values are open over this level, the text under them moved (a load, a merged text, Apply's
// redraw) and they are disposed unwritten (their commit would write nothing: config-value-view.ts), a
// move: when the change drops this level's scope too (every load does), the onScope the editor emits next
// reports it, so one load is one move; an emptied scope (from === to: Select all, then Delete) climbs as
// Escape does; otherwise the section path is read again from the head line (pathAt at its own dash,
// isDash, or else its key) and the path redrawn. onScope: an emptied scope climbs; otherwise the section
// path is read again ([] once the scope is gone: a load, an undo or a redo outside the span, an error
// link outside it, leave), and that is a move. onPlace: the hover clears.
//
// The box's accessible name. Level 0's is the editor's own (Configuration document (YAML)) at the root,
// and `<root>: ` followed by its section path in words, joined by ` › `, in a section. A value's label
// is its full path in words (the outer values' and its own, the root's step left out), joined by ` › `:
// a raw value's field's, and a nested editor's box's at its root; in a section that box's is the label
// followed by the section's words. A draw sets a name only when it differs from the box's.
//
// ＋ New entry (D216). While the level on show is an editor level whose section is a
// list or a map (nodeAt: any depth, an opened spec's too), the path row ends with
// button.srr-config-new, `＋ New entry`, its aria-label `New entry in ` and the place in words. A
// click asks config-template.ts's newEntry for the entry at the section's end and writes it with
// one edit (whose redo selects the same), then enters the new entry as a door enters a section
// (its head line has a region, or a key after its dash; a scalar entry stays in the list) and
// selects the Insert's selection, the box focused. Until the next scope change, a change that takes
// the entry ＋ entered away (its undo) drops that scope: the section ＋ was pressed in is entered
// again when its head line, followed (track), still heads a region, the selection the change left
// kept when the section holds it. The button is disabled while locked (lock(on): config.ts locks
// it with the fold buttons) or while the box on show is read-only (each draw reads it), and acts on
// nothing while composing.
//
// The API: editor() is the editor on show (null for a raw value); pending() whether an open value differs
// from what it opened with; closeValues() leaves every open value, innermost first, and is false (that
// value staying open) at a refusal; focus() focuses the box of the level on show: an open value's field
// (a spec's nested editor) or the editor's; onMove(fn) runs fn synchronously after every move (a section
// entered or left, a value opened or closed), once per action however many levels it crossed; dispose()
// disposes every value level unwritten, shows the whole document again (leave) with its box's own name,
// and stops listening.
//
// No member of the document is named here: what a place is comes from the schema passed in.

import { doorAt, doorOfLine, headOf, isDash, samePath, words, type Door } from "./config-doors"
import type { FoldEditor } from "./config-editor"
import { keysSentence } from "./config-keys"
import type { Paint } from "./config-paint"
import { nodeAt, type SchemaNode, type StepDoc } from "./config-schema"
import { pathAt, type Seg } from "./config-syntax"
import { newEntry } from "./config-template"
import { valueView, type Commit, type ValueView } from "./config-value-view"
import { h } from "./kit"

export interface Nav {
   el: HTMLElement // nav.srr-config-path[aria-label="Configuration path"]
   field: HTMLElement // div.srr-config-field: the document editor's el, an opened value's el in its place
   editor(): FoldEditor | null // the editor on show (the document's, or an opened spec's); null for a raw value
   pending(): boolean // an open value differs from what it opened with
   closeValues(): boolean // commit and close every open value, innermost first; false, and stays, at a refusal
   focus(): void // the focus to the box on show: an open value's field, or the editor's
   onMove(fn: () => void): () => void // after every move: a section entered or left, a value opened or closed
   lock(on: boolean): void // disables ＋ New entry while on (the view's lock, config.ts)
   dispose(): void
}

const SEP = " › "
// The modifier keys: one held shows no door, since a modified click is not a door's.
const MODIFIERS = new Set(["Alt", "Control", "Meta", "Shift"])
// A nested editor's keys, after the folding's in its box's description: its doors, Escape and its cards
// (it has no suggestions); then the editing keys' sentence, when o.keys mounts them.
const NESTED_KEYS =
   "Click a field's name to open it; Alt+click places the cursor. F2 opens what is at the cursor and Escape " +
   "goes back up; Ctrl+Shift+Space says what the field at the cursor does."

// An editor level's editor, its paint, its document's schema, whether it is composing, whether its editor
// last reported a scope (onScope: a change that drops it reports that next), and the door the hover
// underlines.
interface Edit {
   ed: FoldEditor
   paint: Paint
   schema: SchemaNode
   composing: boolean
   entered: boolean
   hover: { from: number; to: number } | null
}

// One level of the stack: level 0 the document's editor, each one above a value opened from the one below.
interface Level {
   el: HTMLElement // what shows in the field
   edit: Edit | null // null for a raw value
   view: ValueView | null // null for level 0
   path: Seg[] // an editor level's section path, [] at its root
   at: Seg[] // a value level: its path in the level below's document
   own: string[] // that path in words
   full: string[] // its full path in words, the outer values' first ([] for level 0)
   scroll: { top: number; left: number } // its box's, saved when a value opens over it
   ac: AbortController // its listeners
   off: (() => void)[] // its hooks
}

// A step of the path: a place (a path prefix) in one level's document, and its words.
interface Step {
   level: number
   prefix: Seg[]
   text: string
}

type ValueDoor = Extract<Door, { kind: "value" }>

const modified = (ev: MouseEvent | KeyboardEvent): boolean => ev.altKey || ev.ctrlKey || ev.metaKey || ev.shiftKey

export interface NavOptions {
   schema: SchemaNode
   steps: StepDoc[]
   root: string
   // The editing keys (config-keys.ts's mount) for an opened spec's nested editor; returns their
   // unmount.
   keys?: (ed: FoldEditor) => () => void
}

export function navigate(ed: FoldEditor, paint: Paint, o: NavOptions): Nav {
   const el = h("nav", { class: "srr-config-path", "aria-label": "Configuration path" })
   const field = h("div", { class: "srr-config-field" }, ed.el)
   const rootLabel = ed.box.getAttribute("aria-label") ?? ""
   const levels: Level[] = []
   const moves = new Set<() => void>()
   const ac = new AbortController()
   // A value's commit in flight: the change it writes below is the navigation's own.
   let writing = false
   // The actions in flight (batch), and a move one of them owes its end.
   let depth = 0
   let owed = false
   // The steps drawn.
   let drawn = ""
   let disposed = false
   // ＋ New entry (D216): the button, which draw shows for a list or a map section, and
   // the lock.
   let locked = false
   const add = h("button", { class: "srr-config-new", type: "button", onclick: () => newEntryHere() }, "＋ New entry")
   // The entry ＋ last entered, until the next scope change: its editor level, and the head line of
   // the section ＋ was pressed in, followed through the edits.
   let made: { e: Edit; head: () => number } | null = null

   const top = (): Level => levels[levels.length - 1]
   // ＋ takes no click while locked, or while the box on show is read-only (a spec holding a
   // carriage return opens so).
   const addOff = (): boolean => locked || top().edit?.ed.box.readOnly === true

   // fn as one action: the moves it makes are drawn and reported once, at its end.
   function batch<T>(fn: () => T): T {
      depth++
      try {
         return fn()
      } finally {
         depth--
         if (depth === 0 && owed) {
            owed = false
            draw()
            emit()
         }
      }
   }
   function moved(): void {
      if (depth > 0) owed = true
      else {
         draw()
         emit()
      }
   }
   function emit(): void {
      for (const fn of [...moves]) {
         try {
            fn()
         } catch (e) {
            reportError(e)
         }
      }
   }

   function unhover(e: Edit): void {
      if (e.hover === null) return
      e.hover = null
      e.paint.setDoor(null)
      e.ed.el.classList.remove("srr-config-on-door")
   }

   // An editor level's section path: [] at its root, else read at its head line's own dash, or its key.
   function sectionPath(e: Edit): Seg[] {
      const sc = e.ed.scope()
      if (sc === null) return []
      const syn = e.paint.syntax()
      const L = syn.lines[sc.line]
      const k = L.tokens.find((t) => t.kind === "key" || isDash(syn.text, t))
      return k === undefined ? L.path : pathAt(syn, k.from)
   }

   const doorOf = (e: Edit, pos: number): Door | null =>
      doorAt(e.paint.syntax(), e.schema, pos, (l) => e.ed.regionEnd(l))

   function push(lv: Level): void {
      levels.push(lv)
      lv.el.addEventListener("keydown", (ev) => onKey(lv, ev), { signal: lv.ac.signal })
      if (lv.edit !== null) mount(lv, lv.edit)
   }

   // An editor level's doors, hover and hooks.
   function mount(lv: Level, e: Edit): void {
      const box = e.ed.box
      const signal = lv.ac.signal
      // The offset the last primary press landed on, for the click that ends it.
      let down: number | null = null
      box.addEventListener(
         "mousedown",
         (ev) => {
            down = ev.button === 0 ? e.ed.posAt(ev.clientX, ev.clientY) : null
         },
         { signal },
      )
      box.addEventListener(
         "click",
         (ev) => {
            const at = down
            down = null
            if (ev.detail !== 1 || ev.button !== 0 || modified(ev)) return
            if (lv !== top() || e.composing || box.readOnly || box.selectionStart !== box.selectionEnd) return
            const pos = e.ed.posAt(ev.clientX, ev.clientY)
            if (pos === null || pos !== at) return
            const d = doorOf(e, pos)
            if (d !== null) batch(() => go(lv, e, d))
         },
         { signal },
      )
      box.addEventListener(
         "pointermove",
         (ev) => {
            const pos =
               ev.buttons !== 0 || modified(ev) || e.composing || box.readOnly
                  ? null
                  : e.ed.posAt(ev.clientX, ev.clientY)
            const d = pos === null ? null : doorOf(e, pos)
            if (d === null) unhover(e)
            else if (e.hover === null || e.hover.from !== d.from || e.hover.to !== d.to) {
               e.hover = { from: d.from, to: d.to }
               e.paint.setDoor(e.hover)
               e.ed.el.classList.add("srr-config-on-door")
            }
         },
         { signal },
      )
      box.addEventListener("pointerleave", () => unhover(e), { signal })
      lv.off.push(
         e.ed.onChange(() => changed(lv, e)),
         e.ed.onScope(() => scoped(lv, e)),
         // A placement (a scroll, a redraw) moves the text from under a pointer at rest.
         e.ed.onPlace(() => unhover(e)),
         e.ed.onComposition((on) => {
            e.composing = on
            if (on) unhover(e)
         }),
      )
   }

   function onKey(lv: Level, ev: KeyboardEvent): void {
      if (ev.defaultPrevented || ev.isComposing || modified(ev)) return
      if (lv !== top() || lv.edit?.composing === true) return
      const claimed = ev.key === "Escape" ? batch(() => escape(lv)) : ev.key === "F2" ? batch(() => f2(lv)) : false
      if (!claimed) return
      ev.preventDefault()
      ev.stopPropagation()
   }

   // Escape: a section climbs; a value (a raw one, a spec at its root) is left; the document's root is the
   // page's.
   function escape(lv: Level): boolean {
      const e = lv.edit
      if (e !== null && e.ed.scope() !== null) {
         climb(lv, e)
         return true
      }
      if (lv.view === null) return false
      leaveTop()
      return true
   }

   // F2: a raw value is left; an editor level acts on its caret line's door.
   function f2(lv: Level): boolean {
      const e = lv.edit
      if (e === null) {
         leaveTop()
         return true
      }
      if (e.ed.box.readOnly) return false
      const d = doorOfLine(e.paint.syntax(), e.schema, e.ed.caret(), (l) => e.ed.regionEnd(l))
      if (d === null) return false
      go(lv, e, d)
      return true
   }

   function go(lv: Level, e: Edit, d: Door): void {
      if (d.kind === "section") e.ed.enter(d.line)
      else if (d.kind === "select") e.ed.select(d.sc.from, d.sc.to)
      else open(lv, e, d)
   }

   // The nearest place at or above path that heads a region, and its head line: path's own, else its
   // parent's, and so on; [] and -1 for the root. A head with no region (a hand-written compact list's
   // key, its items at its own indentation) would show its line alone, so it is passed over.
   function placeAbove(e: Edit, path: Seg[]): { path: Seg[]; line: number } {
      for (let p = path; p.length > 0; p = p.slice(0, -1)) {
         const line = headOf(e.paint.syntax(), p)
         if (line >= 0 && e.ed.regionEnd(line) >= 0) return { path: p, line }
      }
      return { path: [], line: -1 }
   }

   // Climbs a section to its parent path in the document: the nearest place above that heads a region
   // entered (placeAbove), or the root. The caret goes back to where the section started, the line the
   // operator came from, scrolled into view, when the place entered holds it (select keeps the scope
   // and opens no fold over that line: the heads passed over have none).
   function climb(lv: Level, e: Edit): void {
      const from = e.ed.scope()?.from ?? -1
      const up = placeAbove(e, lv.path.slice(0, -1))
      // Held before entering, so a parent whose scope comes out empty climbs on from it.
      lv.path = up.path
      if (up.line < 0) {
         e.ed.leave()
         return
      }
      e.ed.enter(up.line)
      const sc = e.ed.scope()
      if (from >= 0 && sc !== null && sc.from <= from && from <= sc.to) e.ed.select(from, from)
   }

   // Opens the value a door names, over the level it is on.
   function open(lv: Level, e: Edit, d: ValueDoor): void {
      const own = words(e.paint.syntax(), e.schema, d.path)
      const full = [...lv.full, ...own]
      const view = valueView(
         e.ed,
         { text: e.ed.text(), sc: d.sc, node: d.node },
         { label: full.join(SEP), steps: o.steps },
      )
      lv.scroll = { top: e.ed.box.scrollTop, left: e.ed.box.scrollLeft }
      unhover(e)
      lv.el.hidden = true
      field.append(view.el)
      const yaml = d.node?.yaml
      let edit: Edit | null = null
      if (view.editor !== null && view.paint !== null && yaml !== undefined) {
         edit = { ed: view.editor, paint: view.paint, schema: yaml, composing: false, entered: false, hover: null }
         edit.ed.describe(o.keys === undefined ? NESTED_KEYS : `${NESTED_KEYS} ${keysSentence()}`)
      }
      const scroll = { top: 0, left: 0 }
      push({ el: view.el, edit, view, path: [], at: d.path, own, full, scroll, ac: new AbortController(), off: [] })
      // The editing keys, unmounted with the level's hooks, before its view is disposed.
      if (edit !== null && o.keys !== undefined) top().off.push(o.keys(edit.ed))
      view.focus()
      moved()
   }

   // Leaves the top value: commit() writes it back, or nothing. At a refusal it stays (its message shown)
   // and the answer is false. Else it goes, and the level below shows again (reshow), its box focused when
   // the value had the focus. An unchanged value has nothing to write and skips commit(), which refuses
   // one holding a carriage return (read-only, so never changed) and would keep it open for good.
   function leaveTop(): boolean {
      const lv = top()
      if (lv.view === null) return true
      // The section the value was opened from, read before the write may drop it.
      const opened = levels[levels.length - 2].path
      let r: Commit = "unchanged"
      if (lv.view.pending()) {
         writing = true
         try {
            r = lv.view.commit()
         } finally {
            writing = false
         }
      }
      if (r === "refused") return false
      const focused = lv.el.contains(document.activeElement)
      drop(lv)
      const below = top()
      below.el.hidden = false
      if (r === "written" && below.edit !== null && opened.length > 0 && below.edit.ed.scope() === null)
         reenter(below.edit, opened)
      reshow(below, focused)
      moved()
      return true
   }

   // A write not inside the section's span (a kept block's trailing blank lines run past the region's
   // last non-blank line) drops the scope: the section the value was opened from is entered again
   // (placeAbove), and the caret put back where the write left it, or at the nearest end of the
   // section when the write left it outside.
   function reenter(e: Edit, path: Seg[]): void {
      const caret = e.ed.caret()
      const { line } = placeAbove(e, path)
      if (line < 0) return
      e.ed.enter(line)
      const sc = e.ed.scope()
      if (sc === null) return
      const at = Math.max(sc.from, Math.min(caret, sc.to))
      e.ed.select(at, at)
   }

   // An editor level's box as a value found it: focused when asked, then its saved scroll put back (after
   // the focus, which may scroll a box to its selection).
   function reshow(lv: Level, focus: boolean): void {
      const box = lv.edit?.ed.box
      if (box === undefined) return
      if (focus) box.focus()
      box.scrollTop = lv.scroll.top
      box.scrollLeft = lv.scroll.left
   }

   // Takes the top level away, unwritten: its listeners, its hover, its view and its element.
   function drop(lv: Level): void {
      levels.pop()
      lv.ac.abort()
      for (const f of lv.off) f()
      if (lv.edit !== null) unhover(lv.edit)
      lv.view?.dispose()
      lv.el.remove()
   }

   function focusTop(): void {
      const lv = top()
      if (lv.view !== null) lv.view.focus()
      else lv.edit?.ed.focus()
   }

   function toStep(s: Step): void {
      batch(() => {
         while (levels.length - 1 > s.level) {
            if (leaveTop()) continue
            focusTop()
            return
         }
         // A button's level is an editor's: a raw value's own step is always the last, never a button.
         const lv = levels[s.level]
         const e = lv.edit
         if (e === null) return
         if (samePath(s.prefix, lv.path)) {
            // The place on show, the one a value was opened from: back to it as Escape goes, scroll and caret kept.
            reshow(lv, true)
            return
         }
         if (lv.path.length > 0 && samePath(s.prefix, lv.path.slice(0, -1))) climb(lv, e)
         else {
            const was = lv.path
            const up = placeAbove(e, s.prefix)
            if (up.line < 0) e.ed.leave()
            else {
               e.ed.enter(up.line)
               if (was.length > up.path.length && samePath(up.path, was.slice(0, up.path.length)))
                  onWay(e, up.path, was)
            }
         }
         e.ed.focus()
      })
   }

   // After a step up more than one level, from the section at `was` to the place at `to`: the caret on
   // the head line of the entry on the way, the shortest place on `was` below `to` that heads a region
   // (else `was` itself), where repeated Escapes would leave it, scrolled into view. Every entry stays
   // folded: select opens no fold over that line (`to`'s head is open, and the heads passed over have no
   // region).
   function onWay(e: Edit, to: Seg[], was: Seg[]): void {
      const syn = e.paint.syntax()
      let line = -1
      for (let k = to.length + 1; k <= was.length && line < 0; k++) {
         const l = headOf(syn, was.slice(0, k))
         if (l >= 0 && (k === was.length || e.ed.regionEnd(l) >= 0)) line = l
      }
      const sc = e.ed.scope()
      if (line < 0 || sc === null) return
      const at = syn.lines[line].start
      if (sc.from <= at && at <= sc.to) e.ed.select(at, at)
   }

   function changed(lv: Level, e: Edit): void {
      unhover(e)
      // A change (an undo of ＋, a redo) that took the entry ＋ entered away drops its scope: the
      // section ＋ was pressed in shows again, when its head line is still there.
      if (made?.e === e && !writing && lv === top() && e.ed.scope() === null) {
         const line = made.head()
         made = null
         if (line >= 0 && e.ed.regionEnd(line) >= 0) batch(() => back(e, line))
      }
      const i = levels.indexOf(lv)
      if (!writing && i >= 0 && i < levels.length - 1) {
         // The text under the open values moved (a load): they are stale, and go unwritten. When the change
         // drops this level's scope too (every load does), the onScope that follows reports the move, so
         // one load is one move.
         while (levels.length > i + 1) drop(top())
         lv.el.hidden = false
         lv.path = sectionPath(e)
         if (e.entered && e.ed.scope() === null) draw()
         else moved()
         return
      }
      const sc = e.ed.scope()
      if (sc !== null && sc.from === sc.to) {
         climb(lv, e)
         return
      }
      lv.path = sectionPath(e)
      draw()
   }

   function scoped(lv: Level, e: Edit): void {
      unhover(e)
      made = null
      const sc = e.ed.scope()
      e.entered = sc !== null
      if (sc !== null && sc.from === sc.to) {
         climb(lv, e)
         return
      }
      lv.path = sectionPath(e)
      moved()
   }

   // Level i's box's accessible name, w its section path in words: the document's own name at level 0's
   // root, else the place in words.
   function nameOf(lv: Level, i: number, w: string[]): string {
      if (i > 0) return [...lv.full, ...w].join(SEP)
      if (lv.path.length === 0) return rootLabel
      return `${o.root}: ${w.join(SEP)}`
   }

   // ＋ New entry: the section on show gets an entry from the schema (config-template.ts) as one
   // write (edit: its redo selects the same), then the new entry is entered, as a door enters it (a
   // scalar entry has no region: the list stays on show), and its caret or key selected.
   function newEntryHere(): void {
      const lv = top()
      const e = lv.edit
      if (locked || e === null || e.composing || e.ed.box.readOnly) return
      const ins = newEntry(e.paint.syntax(), e.schema, lv.path, e.ed.text(), (l) => e.ed.regionEnd(l))
      if (ins === null) return
      const section = e.ed.scope()
      batch(() => {
         const head = section === null ? null : e.ed.track(section.line)
         e.ed.edit(ins.at, ins.at, ins.text, { sel: ins.sel })
         const syn = e.paint.syntax()
         const L = syn.lines[ins.head]
         const door = L === undefined ? null : doorOf(e, L.start + L.indent)
         const entered = door?.kind === "section" || e.ed.regionEnd(ins.head) >= 0
         if (entered) e.ed.enter(ins.head)
         e.ed.select(ins.sel[0], ins.sel[1])
         e.ed.focus()
         // Held after the enter, whose onScope clears it.
         if (entered && head !== null) made = { e, head }
      })
   }

   // The section ＋ was pressed in, entered again after the change that took its entry away, the
   // selection that change left kept when the section holds it.
   function back(e: Edit, line: number): void {
      const [a, b] = e.ed.selection()
      e.ed.enter(line)
      const sc = e.ed.scope()
      if (sc !== null && sc.from <= a && b <= sc.to) e.ed.select(a, b)
   }

   // The editor levels' boxes named, and the path drawn when its steps changed.
   function draw(): void {
      if (disposed) return
      const all: Step[] = [{ level: 0, prefix: [], text: o.root }]
      levels.forEach((lv, i) => {
         const e = lv.edit
         const above = levels[i + 1]
         const w = e === null ? [] : words(e.paint.syntax(), e.schema, lv.path)
         if (e !== null) {
            const name = nameOf(lv, i, w)
            if (e.ed.box.getAttribute("aria-label") !== name) e.ed.box.setAttribute("aria-label", name)
         }
         if (above !== undefined) {
            // The value open over this level: its earlier segments are places here, its last the value.
            const n = above.at.length
            for (let k = 0; k + 1 < n; k++) all.push({ level: i, prefix: above.at.slice(0, k + 1), text: above.own[k] })
            all.push({ level: i + 1, prefix: [], text: above.own[n - 1] ?? "" })
         } else
            for (let k = 0; k < lv.path.length; k++) all.push({ level: i, prefix: lv.path.slice(0, k + 1), text: w[k] })
      })
      const lv = top()
      const node = lv.edit === null || lv.path.length === 0 ? null : nodeAt(lv.edit.schema, lv.path)
      const listed = node !== null && (node.kind === "list" || node.kind === "map")
      add.disabled = addOff()
      if (listed)
         add.setAttribute(
            "aria-label",
            `New entry in ${[...lv.full, ...words(lv.edit!.paint.syntax(), lv.edit!.schema, lv.path)].join(SEP)}`,
         )
      const key = JSON.stringify([all, listed])
      if (key === drawn) return
      drawn = key
      el.replaceChildren(
         ...all.flatMap((s, i) => {
            const step =
               i === all.length - 1
                  ? h("span", { class: "srr-config-step", "aria-current": "location" }, s.text)
                  : h("button", { class: "srr-config-step", type: "button", onclick: () => toStep(s) }, s.text)
            return i === 0 ? [step] : [h("span", { class: "srr-config-sep", "aria-hidden": "true" }, "›"), step]
         }),
         ...(listed ? [add] : []),
      )
   }

   push({
      el: ed.el,
      edit: { ed, paint, schema: o.schema, composing: false, entered: ed.scope() !== null, hover: null },
      view: null,
      path: [],
      at: [],
      own: [],
      full: [],
      scroll: { top: 0, left: 0 },
      ac: new AbortController(),
      off: [],
   })
   levels[0].path = sectionPath(levels[0].edit!)
   // A modifier pressed hides the door: a modified click is not a door's (Alt+click is the caret's).
   document.addEventListener(
      "keydown",
      (ev) => {
         if (!MODIFIERS.has(ev.key) && !modified(ev)) return
         for (const lv of levels) if (lv.edit !== null) unhover(lv.edit)
      },
      { capture: true, signal: ac.signal },
   )
   draw()

   return {
      el,
      field,
      editor: () => top().edit?.ed ?? null,
      pending: () => levels.some((lv) => lv.view?.pending() === true),
      closeValues: () =>
         batch(() => {
            while (levels.length > 1) if (!leaveTop()) return false
            return true
         }),
      focus: focusTop,
      lock(on: boolean): void {
         locked = on
         add.disabled = addOff()
      },
      onMove(fn: () => void): () => void {
         moves.add(fn)
         return () => void moves.delete(fn)
      },
      dispose(): void {
         if (disposed) return
         disposed = true
         while (levels.length > 1) drop(top())
         const lv = levels[0]
         lv.el.hidden = false
         lv.ac.abort()
         for (const f of lv.off) f()
         unhover(lv.edit!)
         ed.leave()
         ed.box.setAttribute("aria-label", rootLabel)
         ac.abort()
         moves.clear()
         el.replaceChildren()
      },
   }
}
