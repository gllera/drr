// manage/config-keys.ts — the configuration editor's editing keys (D216): Enter, Tab and
// Shift+Tab, Ctrl+/ and Alt+Up and Alt+Down, as a code editor has them, over the folding editor
// (config-editor.ts, D209). keyEdit says, DOM-free, what a key writes; editingKeys listens for the
// keys on the editor and writes each edit as one undoable step through the editor's edit().
//
// keyEdit(key, doc). The document is its text, the selection in its offsets, its folded lines, the
// editor's indentation regions (regionEnd, config-fold.ts's: no YAML parse) and the section on show
// (D215's span, null at the root). Lines are 0-based. The edit is [from, to) of the text becoming
// text, the selection after it (offsets in the new text) and the lines to fold again after it
// (numbered in the new text). null means the key writes nothing (no neighbour, an edge, nothing to
// outdent): the key is still claimed. Every edit stays inside the span, so the editor keeps the
// section on show, and touches no line a fold hides but with that fold's own line: a folded line
// takes its hidden lines, its region, with it. Indentation is 2 spaces a level, and no tab
// character is ever written.
//   - Enter. At the end of a line heading an open region (unfolded, not empty: an expanded entry's
//     head), the new line is a new member, at the region's first member's indentation, no dash.
//     At another line's end: after a key opening a block (`key:`, nothing after it but a block
//     scalar's header or a comment) the new line is one level deeper than the key; on a list entry
//     (`- …`) it continues the list, `- ` at the dash's indentation; on a lone dash it ends the
//     list, the line left at one level less, the dash gone. At a folded line's end the new line
//     goes after its hidden lines, as its next sibling (its indentation, its dash), and the line
//     folds again. The end row (the empty row under a hidden last line) is a line after the text:
//     Enter starts one more, as the box's own line break does there. Inside a line (the ruling of
//     D216), Enter splits it, replacing a selection: the moved text goes on a new line
//     at the indentation before the caret, no dash continued and no block opened.
//   - Tab. A selection over more than one line, or over a whole line, indents each line it touches
//     by 2 spaces (a blank one gains nothing); its start at a line's start stays there, so the
//     selection grows over the new indentation, and its end follows its character. Otherwise Tab
//     puts spaces up to the next 2-column stop in place of the selection (a caret's, a part of one
//     line). On the end row, the spaces go on a line of their own.
//   - Shift+Tab outdents each line the selection touches, the caret's line for none, by up to 2
//     spaces; on the end row it writes nothing.
//   - Ctrl+/. The lines the selection touches (the caret's line for none), but the blank ones: when
//     every one is a comment, each loses its `# ` (or `#`); else each gets `# ` at their least
//     indentation, so a second Ctrl+/ gives the text back byte for byte.
//   - The lines a selection touches are those of its two ends, but a line its end is at the start
//     of when the selection spans lines; each folded line among them adds its hidden lines.
//   - Alt+Up and Alt+Down move the entries the selection touches past the neighbouring sibling
//     entry. An entry is a content line (not blank, not a comment), its region, and the comments
//     right above it at its indentation or less, with no blank line between. A key line with
//     nothing after its colon also holds the list entries right after it at its own indentation (an
//     indentless sequence, as the exported document writes some lists), and such an entry's
//     neighbours are only the other entries of that list. A sibling has the same indentation and is
//     a list entry when the entry is one; a line of less indentation between them is the parent's
//     edge, and nothing passes it. The lines between the two (blank ones, a comment neither takes)
//     stay between them. The moved folds stay folded, and the selection follows the entries moved.
//
// editingKeys(ed) mounts a keydown listener in the bubble phase on the editor's element, after the
// navigation's (config.ts mounts it after config-nav.ts), so the suggestion list (Enter, Tab and
// the arrows while it shows), the documentation card and the navigation (F2, Escape) claim their
// keys first: a key already claimed (defaultPrevented) is left alone, and so is every key while the
// box is read-only or composing. mount(other) puts the same keys on another editor and returns its
// unmount, dispose() unmounting them all: the navigation mounts them on an opened spec's nested
// editor (config.ts passes it mount), whose element is inside the navigation's level, so there the
// keys hear a key before the navigation, which claims none of them. The keys: Enter (no modifier);
// Tab and Shift+Tab while Tab indents; Ctrl+/ (Cmd+/ on macOS); Alt+Up and Alt+Down (Option on
// macOS); and Ctrl+M (Ctrl+Shift+M on macOS, VS Code's Toggle Tab Key Moves Focus), which switches
// Tab between indenting and moving the focus, the browser's own (WCAG 2.1.2: Escape is the
// navigation's, so this is the box's way out). A key it acts on is claimed (preventDefault,
// stopPropagation). The mode is the device's, one for every editor mounted: CONFIG_TAB_KEY holds
// "focus" while Tab moves the focus, and nothing otherwise. note, the one note for all of them, is
// a span.srr-config-tabnote holding span.srr-config-tabnote-text ("Tab moves focus (Ctrl+M)",
// hidden while Tab indents) and a visually hidden polite live region that announces each switch.
// While Tab moves the focus, every mounted box's aria-describedby names the note's text too (by its
// id, srr-config-tabnote-<n>), so its description says so. keysSentence() names the keys in the
// box's description (config.ts, and the navigation's for a spec), the Mac's on macOS, as the note
// does.
//
// No member of the document is named here.

import { columns } from "./config-fold"
import { onMac, type FoldEditor } from "./config-editor"
import { h } from "./kit"
import { CONFIG_TAB_KEY } from "../keys"
import { lsGet, lsSet } from "../storage"

export type EditKey = "enter" | "indent" | "outdent" | "comment" | "up" | "down"

export interface Doc {
   text: string
   sel: [number, number] // document offsets, start <= end
   folded: number[] // the folded lines, 0-based
   regionEnd(line: number): number // the last line of the region a line starts; -1 for none
   span: { from: number; to: number } | null // the section on show (D215), null at the root
}

export interface Edit {
   from: number
   to: number
   text: string
   sel: [number, number] // in the new text
   fold: number[] // the lines to fold again, numbered in the new text
}

const UNIT = 2
// A list entry: a dash, then a space or nothing.
const DASH = /^ *-(?: |$)/
const LONE_DASH = /^ *- *$/
// A key and its colon: a plain key (no blank, `#` or quote first; a colon in it only before a
// non-blank) after the indentation and any dashes.
const KEY = String.raw`[^\s#:'"-](?:[^#:]|:(?=\S))*:`
const COMMENT_TAIL = String.raw`(?: +#.*)?`
// A key opening a block: nothing after its colon but a block scalar's header or a comment. Group 1
// is what is before the key.
const OPENER = new RegExp(String.raw`^( *(?:- +)*)${KEY}(?: +[|>][-+0-9]*)?${COMMENT_TAIL} *$`)
// A key line with nothing after its colon, no dash: an indentless sequence's key, its entries after
// it.
const BARE_KEY = new RegExp(String.raw`^ *${KEY}${COMMENT_TAIL} *$`)

const indentOf = (s: string): number => s.length - s.replace(/^ */, "").length
const isBlank = (s: string): boolean => s.trim() === ""
const isComment = (s: string): boolean => s.trimStart().startsWith("#")

// A document's lines, and what keyEdit reads of it: the span's first and last lines, and its folded
// lines inside them, in order.
class Ctx {
   readonly starts: number[] = [0]
   readonly first: number
   readonly last: number
   readonly folded: number[]
   constructor(readonly d: Doc) {
      const t = d.text
      for (let i = t.indexOf("\n"); i >= 0; i = t.indexOf("\n", i + 1)) this.starts.push(i + 1)
      this.first = d.span === null ? 0 : this.of(d.span.from)
      this.last = d.span === null ? this.starts.length - 1 : this.of(d.span.to)
      this.folded = d.folded.filter((f) => f >= this.first && f <= this.last).sort((a, b) => a - b)
   }
   of(pos: number): number {
      let lo = 0
      let hi = this.starts.length - 1
      while (lo < hi) {
         const mid = (lo + hi + 1) >> 1
         if (this.starts[mid] <= pos) lo = mid
         else hi = mid - 1
      }
      return lo
   }
   start(l: number): number {
      return this.starts[l]
   }
   end(l: number): number {
      return l + 1 < this.starts.length ? this.starts[l + 1] - 1 : this.d.text.length
   }
   text(l: number): string {
      return this.d.text.slice(this.start(l), this.end(l))
   }
   isFolded(l: number): boolean {
      return this.folded.includes(l)
   }
   // A line a fold hides: the caret's only on the end row.
   hidden(l: number): boolean {
      return this.folded.some((f) => f < l && l <= this.d.regionEnd(f))
   }
   // The last line of a line's region, or the line itself.
   regionLast(l: number): number {
      return Math.min(this.last, Math.max(l, this.d.regionEnd(l)))
   }
}

export function keyEdit(key: EditKey, d: Doc): Edit | null {
   const c = new Ctx(d)
   switch (key) {
      case "enter":
         return enter(c)
      case "indent":
         return indent(c)
      case "outdent":
         // On the end row there is no line to outdent: the line above it is hidden.
         if (d.sel[0] === d.sel[1] && c.hidden(c.of(d.sel[0]))) return null
         return lineEdit(c, touched(c), (s) => {
            const n = Math.min(UNIT, indentOf(s))
            return n > 0 ? { col: 0, del: n, ins: "" } : null
         })
      case "comment":
         return comment(c)
      case "up":
      case "down":
         return move(c, key)
   }
}

// An insertion at pos, the caret after it.
function insert(pos: number, text: string, fold: number[] = []): Edit {
   const at = pos + text.length
   return { from: pos, to: pos, text, sel: [at, at], fold }
}

function enter(c: Ctx): Edit | null {
   const [a, b] = c.d.sel
   const l = c.of(a)
   if (a === b && c.hidden(l)) return insert(b, "\n\n")
   const before = c.d.text.slice(c.start(l), a)
   const atEnd = b === c.end(c.of(b))
   const ind = " ".repeat(indentOf(before))
   const dash = DASH.test(before) ? "- " : ""
   if (a === b && atEnd && c.isFolded(l)) return insert(c.end(c.regionLast(l)), "\n" + ind + dash, [l])
   // The head of an open region (an expanded entry's): a new member, at its first member's
   // indentation, no dash.
   const member = atEnd ? firstMember(c, c.of(b)) : -1
   if (member >= 0) {
      const text = "\n" + " ".repeat(indentOf(c.text(member)))
      return { from: a, to: b, text, sel: [a + text.length, a + text.length], fold: [] }
   }
   if (a === b && atEnd && LONE_DASH.test(before)) {
      const s = c.start(l)
      const t = " ".repeat(Math.max(0, ind.length - UNIT))
      return { from: s, to: b, text: t, sel: [s + t.length, s + t.length], fold: [] }
   }
   let text = "\n" + ind
   if (atEnd) {
      const m = OPENER.exec(before)
      if (m !== null) text = "\n" + " ".repeat(m[1].length + UNIT)
      else text += dash
   }
   const at = a + text.length
   return { from: a, to: b, text, sel: [at, at], fold: [] }
}

// The first content line (not blank, not a comment) of the open region a line heads; -1 for a
// folded line, a line heading no region, or a region of comments.
function firstMember(c: Ctx, l: number): number {
   if (c.isFolded(l)) return -1
   for (let k = l + 1; k <= c.regionLast(l); k++) if (!isBlank(c.text(k)) && !isComment(c.text(k))) return k
   return -1
}

// The lines the selection touches, first and last, each folded line among them taking its hidden
// lines.
function touched(c: Ctx): [number, number] {
   const [a, b] = c.d.sel
   const first = c.of(a)
   let last = c.of(b)
   if (b > a && last > first && b === c.start(last)) last--
   for (const f of c.folded) if (f >= first && f <= last) last = Math.max(last, c.regionLast(f))
   return [first, Math.min(last, c.last)]
}

function indent(c: Ctx): Edit | null {
   const [a, b] = c.d.sel
   const la = c.of(a)
   const lb = c.of(b)
   const whole = a < b && a === c.start(la) && b === c.end(la)
   if (lb === la && !whole) {
      // The end row: its spaces go on a line of their own after the hidden last line.
      if (a === b && c.hidden(la)) return insert(b, "\n" + " ".repeat(UNIT))
      const col = columns(c.d.text.slice(c.start(la), a))
      const text = " ".repeat(UNIT - (col % UNIT))
      return { from: a, to: b, text, sel: [a + text.length, a + text.length], fold: [] }
   }
   return lineEdit(c, touched(c), (s) => (isBlank(s) ? null : { col: 0, del: 0, ins: " ".repeat(UNIT) }))
}

function comment(c: Ctx): Edit | null {
   const [first, last] = touched(c)
   if (c.hidden(first)) return null
   const lines: number[] = []
   for (let l = first; l <= last; l++) if (!isBlank(c.text(l))) lines.push(l)
   if (lines.length === 0) return null
   if (lines.every((l) => isComment(c.text(l))))
      return lineEdit(c, [first, last], (s) => {
         if (isBlank(s)) return null
         const i = indentOf(s)
         return { col: i, del: s.startsWith("# ", i) ? 2 : 1, ins: "" }
      })
   const m = Math.min(...lines.map((l) => indentOf(c.text(l))))
   return lineEdit(c, [first, last], (s) => (isBlank(s) ? null : { col: m, del: 0, ins: "# " }))
}

// A change at one column of a line: del characters removed there, ins put in their place.
interface LineOp {
   col: number
   del: number
   ins: string
}

// lineEdit applies op to each of lines [first, last] as one edit: the selection's ends follow their
// characters (an end inside removed text goes to where it was), and the start of a selection that
// starts where text is put stays before it, so the selection grows over it. The folds among the
// lines fold again (no line is added or removed).
function lineEdit(c: Ctx, [first, last]: [number, number], op: (line: string) => LineOp | null): Edit | null {
   const ops: [number, LineOp][] = []
   for (let l = first; l <= last; l++) {
      const o = op(c.text(l))
      if (o !== null && (o.del > 0 || o.ins !== "")) ops.push([c.start(l) + o.col, o])
   }
   if (ops.length === 0) return null
   const from = c.start(first)
   const to = c.end(last)
   let text = ""
   let at = from
   for (const [p, o] of ops) {
      text += c.d.text.slice(at, p) + o.ins
      at = p + o.del
   }
   text += c.d.text.slice(at, to)
   const map = (p: number, before: boolean): number => {
      let shift = 0
      for (const [q, o] of ops) {
         if (p < q || (p === q && before && o.del === 0)) break
         if (p < q + o.del) return q + shift
         shift += o.ins.length - o.del
      }
      return p + shift
   }
   const [a, b] = c.d.sel
   const fold = c.folded.filter((f) => f >= first && f <= last)
   return { from, to, text, sel: [map(a, a < b), map(b, false)], fold }
}

// The last line of the entry a content line heads: its region, and for a key with nothing after its
// colon the list entries right after it at its own indentation (an indentless sequence).
function entryEnd(c: Ctx, l: number): number {
   let e = c.regionLast(l)
   if (!BARE_KEY.test(c.text(l))) return e
   const i = indentOf(c.text(l))
   for (let k = e + 1; k <= c.last; k++) {
      const s = c.text(k)
      if (isBlank(s) || isComment(s)) continue
      if (indentOf(s) !== i || !DASH.test(s)) break
      e = c.regionLast(k)
      k = e
   }
   return e
}

// The first line of the entry a content line heads: the comments right above it at its indentation
// or less, with no blank line between.
function entryTop(c: Ctx, l: number): number {
   const i = indentOf(c.text(l))
   let top = l
   while (top - 1 >= c.first) {
      const s = c.text(top - 1)
      if (isBlank(s) || !isComment(s) || indentOf(s) > i) break
      top--
   }
   return top
}

// The content line whose entry a line is part of as a move's head: itself, or for a comment the
// line its run of comments sits on when the comments are that line's; -1 for none.
function headOf(c: Ctx, l: number): number {
   const s = c.text(l)
   if (isBlank(s)) return -1
   if (!isComment(s)) return l
   let k = l + 1
   while (k <= c.last && isComment(c.text(k)) && !isBlank(c.text(k))) k++
   if (k > c.last || isBlank(c.text(k))) return -1
   return entryTop(c, k) <= l ? k : -1
}

// The sibling entry before the one whose head is l and whose first line is top, [first, last]; null
// at the parent's edge. A key's indentless entries are passed over, to the key.
function prevEntry(c: Ctx, top: number, l: number): [number, number] | null {
   const i = indentOf(c.text(l))
   const dash = DASH.test(c.text(l))
   for (let k = top - 1; k >= c.first; k--) {
      const s = c.text(k)
      if (isBlank(s) || isComment(s) || indentOf(s) > i) continue
      if (!dash && indentOf(s) === i && DASH.test(s)) continue
      if (indentOf(s) < i || DASH.test(s) !== dash) return null
      const e = entryEnd(c, k)
      return e < top ? [entryTop(c, k), e] : null
   }
   return null
}

// The sibling entry after one ending at line bottom whose head is l, [first, last]; null at the
// parent's edge.
function nextEntry(c: Ctx, bottom: number, l: number): [number, number] | null {
   const i = indentOf(c.text(l))
   const dash = DASH.test(c.text(l))
   for (let k = bottom + 1; k <= c.last; k++) {
      const s = c.text(k)
      if (isBlank(s) || isComment(s)) continue
      if (indentOf(s) !== i || DASH.test(s) !== dash) return null
      return [Math.max(bottom + 1, entryTop(c, k)), entryEnd(c, k)]
   }
   return null
}

function move(c: Ctx, dir: "up" | "down"): Edit | null {
   const [a, b] = c.d.sel
   let first = c.of(a)
   let lastLine = c.of(b)
   if (b > a && lastLine > first && b === c.start(lastLine)) lastLine--
   if (c.hidden(first)) return null
   while (first < lastLine && isBlank(c.text(first))) first++
   const l = headOf(c, first)
   if (l < 0) return null
   // The entries the selection touches: the first's, then each next sibling that starts within it.
   const top = entryTop(c, l)
   let bottom = entryEnd(c, l)
   for (let n = nextEntry(c, bottom, l); n !== null && n[0] <= lastLine; n = nextEntry(c, bottom, l)) bottom = n[1]
   const other = dir === "up" ? prevEntry(c, top, l) : nextEntry(c, bottom, l)
   if (other === null) return null
   // x above y, the gap between them: y, the gap, then x.
   const [x0, x1, y0, y1] = dir === "up" ? [other[0], other[1], top, bottom] : [top, bottom, other[0], other[1]]
   const slice = (p: number, q: number): string[] => {
      const out: string[] = []
      for (let k = p; k <= q; k++) out.push(c.text(k))
      return out
   }
   const from = c.start(x0)
   const to = c.end(y1)
   const nx = x1 - x0 + 1
   const ng = y0 - x1 - 1
   const ny = y1 - y0 + 1
   const text = [...slice(y0, y1), ...slice(x1 + 1, y0 - 1), ...slice(x0, x1)].join("\n")
   // The entries moved, and where their first line goes.
   const [m0, m1] = dir === "up" ? [y0, y1] : [x0, x1]
   const target = dir === "up" ? from : from + (to - c.start(x1 + 1)) + 1
   const shift = target - c.start(m0)
   const len = c.d.text.length + text.length - (to - from)
   const follow = (p: number): number => Math.min(len, Math.max(c.start(m0), Math.min(p, c.end(m1) + 1)) + shift)
   const fold = c.folded
      .filter((f) => f >= x0 && f <= y1)
      .map((f) => (f <= x1 ? f + ny + ng : f >= y0 ? f - nx - ng : f + ny - nx))
   return { from, to, text, sel: [follow(a), follow(b)], fold }
}

// The keys that differ on macOS: the mode's switch, the comment key and the move keys' modifier.
const modeKey = (mac: boolean): string => (mac ? "Ctrl+Shift+M" : "Ctrl+M")
const commentKey = (mac: boolean): string => (mac ? "Cmd+/" : "Ctrl+/")
const altKey = (mac: boolean): string => (mac ? "Option" : "Alt")

// The editing keys' sentence in the box's description (config.ts), with this platform's keys.
export function keysSentence(): string {
   const mac = onMac()
   return (
      `Tab and Shift+Tab indent and outdent lines; ${modeKey(mac)} switches Tab to moving the focus and ` +
      `back. ${commentKey(mac)} comments lines out or back in, and ${altKey(mac)}+Up and ` +
      `${altKey(mac)}+Down move an entry past its neighbour.`
   )
}

// The key a keydown is, the mode's switch, or null for none of them.
function keyOf(e: KeyboardEvent, mac: boolean, focus: boolean): EditKey | "mode" | null {
   const { ctrlKey: ctrl, shiftKey: shift, altKey: alt, metaKey: meta } = e
   switch (e.key) {
      case "Enter":
         return ctrl || shift || alt || meta ? null : "enter"
      case "Tab":
         return ctrl || alt || meta || focus ? null : shift ? "outdent" : "indent"
      case "ArrowUp":
      case "ArrowDown":
         return alt && !ctrl && !meta && !shift ? (e.key === "ArrowUp" ? "up" : "down") : null
   }
   // A letter as typed, or by its key's place where the layout types none (as config-editor.ts
   // reads Z).
   const letter = /^[a-z]$/i.test(e.key) ? e.key.toLowerCase() : e.code === "KeyM" ? "m" : ""
   if (letter === "m" && ctrl && !alt && !meta && shift === mac) return "mode"
   const cmd = mac ? meta && !ctrl : ctrl && !meta
   if (cmd && !alt && (e.key === "/" || (e.code === "Slash" && !shift))) return "comment"
   return null
}

export interface EditingKeys {
   note: HTMLElement // span.srr-config-tabnote: the Tab mode's note and its live region
   // The same keys on another editor (an opened spec's), with the one Tab mode and note; returns
   // its unmount.
   mount(ed: FoldEditor): () => void
   dispose(): void // unmounts every editor
}

// Each note's text takes its own id, which a box's description names while Tab moves the focus.
let notes = 0

export function editingKeys(ed: FoldEditor): EditingKeys {
   const mac = onMac()
   const noteId = `srr-config-tabnote-${++notes}`
   const label = h("span", { class: "srr-config-tabnote-text", id: noteId }, `Tab moves focus (${modeKey(mac)})`)
   const said = h("span", { class: "srr-config-announce", "aria-live": "polite" })
   const note = h("span", { class: "srr-config-tabnote" }, label, said)
   let focus = lsGet(CONFIG_TAB_KEY) === "focus"
   label.hidden = !focus
   // The boxes mounted, and each one's unmount.
   const mounted = new Map<HTMLTextAreaElement, () => void>()

   // A box's description names the note while Tab moves the focus, and not otherwise: a hidden
   // element a description names is still read.
   function describe(box: HTMLTextAreaElement, on: boolean): void {
      const ids = (box.getAttribute("aria-describedby") ?? "").split(/\s+/).filter((t) => t !== "" && t !== noteId)
      if (on) ids.push(noteId)
      if (ids.length > 0) box.setAttribute("aria-describedby", ids.join(" "))
      else box.removeAttribute("aria-describedby")
   }

   function mount(ed: FoldEditor): () => void {
      const box = ed.box
      mounted.get(box)?.()
      let composing = false
      const off = ed.onComposition((on) => (composing = on))
      const ac = new AbortController()
      ed.el.addEventListener(
         "keydown",
         (e) => {
            if (e.defaultPrevented || e.target !== box || composing || e.isComposing || box.readOnly) return
            const k = keyOf(e, mac, focus)
            if (k === null) return
            e.preventDefault()
            e.stopPropagation()
            if (k === "mode") {
               focus = !focus
               lsSet(CONFIG_TAB_KEY, focus ? "focus" : null)
               label.hidden = !focus
               for (const b of mounted.keys()) describe(b, focus)
               said.textContent = focus ? "Tab moves the focus" : "Tab indents"
               return
            }
            const sc = ed.scope()
            const r = keyEdit(k, {
               text: ed.text(),
               sel: ed.selection(),
               folded: ed.folded().map((l) => l - 1),
               regionEnd: (l) => ed.regionEnd(l),
               span: sc === null ? null : { from: sc.from, to: sc.to },
            })
            if (r !== null) ed.edit(r.from, r.to, r.text, { sel: r.sel, fold: r.fold })
         },
         { signal: ac.signal },
      )
      describe(box, focus)
      const unmount = (): void => {
         if (mounted.get(box) !== unmount) return
         mounted.delete(box)
         ac.abort()
         off()
         describe(box, false)
      }
      mounted.set(box, unmount)
      return unmount
   }

   mount(ed)
   return {
      note,
      mount,
      dispose(): void {
         for (const unmount of [...mounted.values()]) unmount()
      },
   }
}
