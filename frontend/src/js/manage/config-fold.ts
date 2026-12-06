// manage/config-fold.ts — the folding editor's model (D209): a pure,
// DOM-free view of the configuration document with some of its blocks folded.
//
// The model holds the document text and a set of folded lines, each named by the
// line it starts on. It never changes the text: folding is a view. Its
// projection is the document minus every line a fold hides, which is what the
// editor's one text box shows. The invariant the editor keeps: the box's value
// equals projection(), and the text changes only through load() and apply().
//
// Regions (what can fold) are by indentation, as VS Code folds YAML, in one
// linear pass with a stack over the non-blank lines. A line of indent i closes
// every stacked line of indent >= i; a closed line's region ends at the last
// non-blank line before the closer (so trailing blank lines stay out). A comment
// closes regions by its indent but never starts one. No YAML is parsed: the
// server is the only parser. A fold stays folded while an outer fold hides it.
//
// Positions: a "box offset" is an offset into projection(), a "document offset"
// one into the text. A folded run sits at one box position, the start of the
// visible line after it. That position maps to the document offset after the
// run, or with bias "before" to the run's start. A hidden document position maps
// to the end of the text of the outermost fold's first line. When the document's
// last line is hidden (no final newline) the box ends with an empty end row,
// which rows() lists as -1 and which maps to the end of the text.
//
// Edits through folds (spec §4). diffText finds the box change an input made: the
// common prefix and suffix of the old and new box values, bounded by the selection
// the input replaced; a backward deletion takes the suffix first, so a repeated
// character goes where the caret was. boxChange maps it to a document change:
// its start with bias "after", its end with endBias (default "after"), so a change
// that starts at a run's box position starts after the run, and a selection that
// ends there holds the run (the folded line's block goes with it). A view that
// could not cancel a lone Backspace or Delete beside a fold passes endBias
// "before": only the line break goes, and the fold opens. Text typed on the end
// row gets a leading line break, so it goes on a new line after the hidden one.
//
// apply(c) changes the text, returns the inverse change, and keeps the folds
// that still hide the same lines. For a fold f, S1 is the offset of the line break
// ending f's line and E the offset after its hidden run. A change touches f when
// it removes text and from < E && to > S1, or inserts only with S1 < from < E; a
// touched fold opens (so an undo or redo that changes folded lines shows them).
// An untouched fold keeps S1 and the end of its run's last line (E less its line
// break; the text's end when the run ends the document), both moved by the
// change's delta when the change lies before S1 (to <= S1). It survives, named by
// the line now holding S1, only when that line starts a region whose last line
// ends where the run's did; any other fold opens (Enter at a folded line's end,
// a next line indented into the region). Measuring the run's end before its line
// break keeps a fold whose run gained one, as text typed on the end row does.
// Each apply rebuilds the line starts and the regions in one linear pass each.
//
// Anchors are document offsets moved through every apply: one before the change
// stays, one at or after its end moves by the delta (an insertion at the anchor
// moves it after the inserted text), one inside a removal goes to its start.
// load() kills them all (live becomes false; a dead anchor never moves again).
//
// Lines are 0-based here. The caches (hidden lines, rows, row starts, the
// projection) are rebuilt lazily after a fold, a load or an apply.

import type { Change } from "./config-history"

export type Bias = "after" | "before"

// A document offset the model keeps through every change (an error link's line, spec §7).
export interface Anchor {
   pos: number
   live: boolean
}

const MAX_HINT = 80
const SECTION = /^[^\s#:-][^:]*:[ \t]*(#.*)?$/
const NAME_FIELD = /^[ \t]*(title|path|name):[ \t]*(.*?)\s*$/
const OWN_FIELD = /^(title|path|name):/
const BLOCK = /^[|>][+\-\d]{0,2}$/

const indentOf = (l: string): number => l.length - l.replace(/^[ \t]+/, "").length
const isBlank = (l: string): boolean => l.trim() === ""
const isComment = (l: string): boolean => l.trim().startsWith("#")

// D205's unquote: single quotes with '' as one quote, double quotes with \" as one.
function unquote(s: string): string {
   const t = s.trim()
   if (t.length >= 2 && t.startsWith("'") && t.endsWith("'")) return t.slice(1, -1).replaceAll("''", "'")
   if (t.length >= 2 && t.startsWith('"') && t.endsWith('"')) return t.slice(1, -1).replaceAll('\\"', '"')
   return t
}

function cut(s: string): string {
   const cs = Array.from(s)
   return cs.length > MAX_HINT ? cs.slice(0, MAX_HINT - 1).join("") + "…" : s
}

// Display columns: code points, tab stops of 2.
export function columns(line: string): number {
   let c = 0
   for (const ch of line) c = ch === "\t" ? (Math.floor(c / 2) + 1) * 2 : c + 1
   return c
}

interface View {
   hidden: Uint8Array
   hiddenBy: Int32Array // the outermost fold hiding each hidden line
   rows: number[]
   rowStarts: number[] // box offset of each row, the end row included
   rowOfLine: Int32Array // -1 for a hidden line
   projection: string
}

export class FoldModel {
   #text = ""
   #starts: number[] = [0]
   #end: Int32Array = new Int32Array(1).fill(-1)
   #indent: number[] = [0]
   #folded = new Set<number>()
   #view: View | null = null
   #anchors: Anchor[] = []

   constructor(text = "") {
      this.load(text)
   }

   get text(): string {
      return this.#text
   }

   load(text: string): void {
      this.#folded = new Set()
      for (const a of this.#anchors) a.live = false
      this.#anchors = []
      this.#setText(text)
   }

   #setText(text: string): void {
      this.#text = text
      this.#view = null
      const starts = [0]
      for (let i = text.indexOf("\n"); i >= 0; i = text.indexOf("\n", i + 1)) starts.push(i + 1)
      this.#starts = starts
      this.#computeRegions()
   }

   #computeRegions(): void {
      const n = this.#starts.length
      const end = new Int32Array(n).fill(-1)
      const indent: number[] = new Array<number>(n)
      const stack: number[] = []
      let prev = -1 // the previous non-blank line
      const close = (): void => {
         const s = stack.pop() as number
         if (!isComment(this.lineText(s)) && prev > s) end[s] = prev
      }
      for (let l = 0; l < n; l++) {
         const t = this.lineText(l)
         indent[l] = indentOf(t)
         if (isBlank(t)) continue
         while (stack.length && indent[stack[stack.length - 1]] >= indent[l]) close()
         stack.push(l)
         prev = l
      }
      while (stack.length) close()
      this.#end = end
      this.#indent = indent
   }

   lineCount(): number {
      return this.#starts.length
   }

   lineStart(line: number): number {
      return this.#starts[line]
   }

   lineOf(pos: number): number {
      let lo = 0
      let hi = this.#starts.length - 1
      while (lo < hi) {
         const mid = (lo + hi + 1) >> 1
         if (this.#starts[mid] <= pos) lo = mid
         else hi = mid - 1
      }
      return lo
   }

   lineText(line: number): string {
      const s = this.#starts[line]
      const e = line + 1 < this.#starts.length ? this.#starts[line + 1] - 1 : this.#text.length
      return this.#text.slice(s, e)
   }

   regionEnd(line: number): number {
      return line >= 0 && line < this.#end.length ? this.#end[line] : -1
   }

   folded(line: number): boolean {
      return this.#folded.has(line)
   }

   foldedLines(): number[] {
      return [...this.#folded].sort((a, b) => a - b)
   }

   #set(lines: Iterable<number>): void {
      this.#folded = new Set(lines)
      this.#view = null
   }

   fold(line: number): boolean {
      if (this.regionEnd(line) < 0) return false
      if (!this.#folded.has(line)) {
         this.#folded.add(line)
         this.#view = null
      }
      return true
   }

   unfold(line: number): void {
      if (this.#folded.delete(line)) this.#view = null
   }

   foldAll(): void {
      const all: number[] = []
      for (let l = 0; l < this.#end.length; l++) if (this.#end[l] >= 0) all.push(l)
      this.#set(all)
   }

   unfoldAll(): void {
      this.#set([])
   }

   // The open state (spec §3 "On open"): every region starting at the first
   // indent inside a top-level section.
   foldEntries(): void {
      const out: number[] = []
      for (let l = 0; l < this.#end.length; l++) {
         if (this.#end[l] < 0 || this.#indent[l] !== 0) continue
         const first = this.#firstContent(l + 1, this.#end[l])
         if (first < 0) continue
         for (let k = l + 1; k <= this.#end[l]; k++)
            if (this.#end[k] >= 0 && this.#indent[k] === this.#indent[first]) out.push(k)
      }
      this.#set(out)
   }

   // The first non-blank, non-comment line in [from, to], or -1.
   #firstContent(from: number, to: number): number {
      for (let k = from; k <= to && k < this.#end.length; k++) {
         const t = this.lineText(k)
         if (!isBlank(t) && !isComment(t)) return k
      }
      return -1
   }

   unfoldHiding(line: number): void {
      for (const f of [...this.#folded]) if (f < line && line <= this.#end[f]) this.#folded.delete(f)
      this.#view = null
   }

   unfoldNotes(isNote: (lineText: string) => boolean): void {
      const n = this.lineCount()
      for (let l = 0; l < n; l++) {
         if (!isNote(this.lineText(l))) continue
         this.unfoldHiding(l)
         const next = this.#firstContent(l + 1, n - 1)
         if (next >= 0) this.unfold(next)
      }
   }

   innermostUnfolded(line: number): number {
      for (let s = Math.min(line, this.#end.length - 1); s >= 0; s--) {
         if (this.#end[s] >= line && !this.#folded.has(s)) return s
      }
      return -1
   }

   #build(): View {
      if (this.#view) return this.#view
      const n = this.#starts.length
      const hidden = new Uint8Array(n)
      const hiddenBy = new Int32Array(n).fill(-1)
      let covered = -1
      for (const f of this.foldedLines()) {
         for (let l = Math.max(f + 1, covered + 1); l <= this.#end[f]; l++) {
            hidden[l] = 1
            hiddenBy[l] = f
         }
         covered = Math.max(covered, this.#end[f])
      }
      const rows: number[] = []
      const rowStarts: number[] = []
      const rowOfLine = new Int32Array(n).fill(-1)
      const parts: string[] = []
      let off = 0
      for (let l = 0; l < n; l++) {
         if (hidden[l]) continue
         rowOfLine[l] = rows.length
         rows.push(l)
         rowStarts.push(off)
         const e = l + 1 < n ? this.#starts[l + 1] : this.#text.length
         parts.push(this.#text.slice(this.#starts[l], e))
         off += e - this.#starts[l]
      }
      if (hidden[n - 1]) {
         rows.push(-1)
         rowStarts.push(off)
      }
      return (this.#view = { hidden, hiddenBy, rows, rowStarts, rowOfLine, projection: parts.join("") })
   }

   projection(): string {
      return this.#build().projection
   }

   rows(): readonly number[] {
      return this.#build().rows
   }

   // The last row whose start is <= p.
   #rowAt(v: View, p: number): number {
      let lo = 0
      let hi = v.rowStarts.length - 1
      while (lo < hi) {
         const mid = (lo + hi + 1) >> 1
         if (v.rowStarts[mid] <= p) lo = mid
         else hi = mid - 1
      }
      return lo
   }

   // The row holding box offset p: the end row for an offset on it, where the document offset it maps
   // to (the text's end) lies on the hidden last line, whose row is its fold's.
   rowAt(p: number): number {
      const v = this.#build()
      return this.#rowAt(v, Math.max(0, Math.min(p, v.projection.length)))
   }

   boxToDoc(p: number, bias: Bias = "after"): number {
      const v = this.#build()
      p = Math.max(0, Math.min(p, v.projection.length))
      const r = this.#rowAt(v, p)
      const line = v.rows[r]
      if (bias === "before" && r > 0 && p === v.rowStarts[r]) {
         const after = v.rows[r - 1] + 1
         if (line < 0 ? after < this.lineCount() : after < line) return this.#starts[after]
      }
      return line < 0 ? this.#text.length : this.#starts[line] + (p - v.rowStarts[r])
   }

   docToBox(pos: number): number {
      const v = this.#build()
      pos = Math.max(0, Math.min(pos, this.#text.length))
      const line = this.lineOf(pos)
      if (!v.hidden[line]) return v.rowStarts[v.rowOfLine[line]] + (pos - this.#starts[line])
      const f = v.hiddenBy[line]
      return v.rowStarts[v.rowOfLine[f]] + this.lineText(f).length
   }

   // The fold whose hidden run ends right before box offset p, else -1.
   runBefore(p: number): number {
      const v = this.#build()
      const r = this.#rowAt(v, p)
      if (r === 0 || p !== v.rowStarts[r]) return -1
      const prev = v.rows[r - 1]
      const line = v.rows[r]
      const hiddenNext = line < 0 ? prev + 1 < this.lineCount() : line > prev + 1
      return hiddenNext ? prev : -1
   }

   // The fold whose first line's text ends at box offset p, else -1.
   lineEndFold(p: number): number {
      const v = this.#build()
      const r = this.#rowAt(v, p)
      const line = v.rows[r]
      if (line < 0 || !this.#folded.has(line)) return -1
      return v.rowStarts[r] + this.lineText(line).length === p ? line : -1
   }

   hint(line: number): string {
      const end = this.regionEnd(line)
      if (end < 0) return ""
      const text = this.lineText(line).replace(/\r$/, "")
      if (this.#indent[line] === 0 && this.#folded.has(line) && SECTION.test(text)) {
         const first = this.#firstContent(line + 1, end)
         if (first < 0) return ""
         const ind = this.#indent[first]
         const items = this.lineText(first).trim().startsWith("- ")
         let n = 0
         for (let k = first; k <= end; k++) {
            const t = this.lineText(k)
            if (isBlank(t) || isComment(t) || this.#indent[k] !== ind) continue
            if (!items || t.trim().startsWith("- ")) n++
         }
         return `(${n})`
      }
      if (!text.trim().startsWith("- ")) return ""
      const dash = this.#indent[line]
      let fieldIndent = dash + 1
      while (text[fieldIndent] === " " || text[fieldIndent] === "\t") fieldIndent++
      if (OWN_FIELD.test(text.slice(fieldIndent))) return ""
      for (let k = line + 1; k <= end; k++) {
         if (this.#indent[k] !== fieldIndent) continue
         const m = NAME_FIELD.exec(this.lineText(k).replace(/\r$/, ""))
         if (!m) continue
         if (m[2] === "" || BLOCK.test(m[2])) return ""
         return cut(unquote(m[2]))
      }
      return ""
   }

   // The document change a box change makes: box [from, to) becomes text.
   boxChange(from: number, to: number, text: string, endBias: Bias = "after"): Change {
      const v = this.#build()
      const docFrom = this.boxToDoc(from)
      const docTo = to === from ? docFrom : this.boxToDoc(to, endBias)
      const last = v.rows.length - 1
      const atEndRow = v.rows[last] === -1 && Math.min(from, v.projection.length) === v.rowStarts[last]
      if (atEndRow && text !== "" && !this.#text.endsWith("\n")) text = "\n" + text
      return { from: docFrom, to: docTo, text }
   }

   // Where fold f's hidden run ends: the offset after it (E), or with closed false the end of its
   // last line's text (E less the line break that closes the run; the text's end when none does).
   #runEnd(f: number, closed = true): number {
      const after = this.#end[f] + 1
      if (after >= this.#starts.length) return this.#text.length
      return this.#starts[after] - (closed ? 0 : 1)
   }

   apply(c: Change): Change {
      const { from, to, text } = c
      const old = this.#text
      if (!(Number.isInteger(from) && Number.isInteger(to) && 0 <= from && from <= to && to <= old.length))
         throw new RangeError(`change [${from}, ${to}) outside the text [0, ${old.length}]`)
      const delta = text.length - (to - from)
      const kept: [number, number][] = []
      for (const f of this.#folded) {
         const s1 = this.#starts[f + 1] - 1
         const e = this.#runEnd(f)
         const touched = to > from ? from < e && to > s1 : text !== "" && s1 < from && from < e
         if (touched) continue
         const shift = to <= s1 ? delta : 0
         kept.push([s1 + shift, this.#runEnd(f, false) + shift])
      }
      this.#setText(old.slice(0, from) + text + old.slice(to))
      const folded = new Set<number>()
      for (const [s1, e] of kept) {
         const l = this.lineOf(s1)
         if (this.#end[l] >= 0 && this.#runEnd(l, false) === e) folded.add(l)
      }
      this.#folded = folded
      for (const a of this.#anchors) a.pos = a.pos < from ? a.pos : a.pos >= to ? a.pos + delta : from
      return { from, to: from + text.length, text: old.slice(from, to) }
   }

   anchor(pos: number): Anchor {
      const a = { pos: Math.max(0, Math.min(pos, this.#text.length)), live: true }
      this.#anchors.push(a)
      return a
   }
}

// The change from prev to cur in box offsets: prev's [from, to) became text. The common prefix
// a and suffix b never overlap (a + b <= min of the lengths); a selection bounds them (a <=
// sel.start, b <= prev.length - sel.end), and a backward deletion takes the suffix first, so a
// repeated character lands where the caret was.
export function diffText(
   prev: string,
   cur: string,
   sel?: { start: number; end: number },
   backward = false,
): { from: number; to: number; text: string } {
   const max = Math.min(prev.length, cur.length)
   const aMax = sel ? Math.max(0, Math.min(max, sel.start)) : max
   const bMax = sel ? Math.max(0, Math.min(max, prev.length - sel.end)) : max
   const prefix = (lim: number): number => {
      let a = 0
      while (a < lim && prev.charCodeAt(a) === cur.charCodeAt(a)) a++
      return a
   }
   const suffix = (lim: number): number => {
      let b = 0
      while (b < lim && prev.charCodeAt(prev.length - 1 - b) === cur.charCodeAt(cur.length - 1 - b)) b++
      return b
   }
   let a: number
   let b: number
   if (backward) {
      b = suffix(bMax)
      a = prefix(Math.min(aMax, max - b))
   } else {
      a = prefix(aMax)
      b = suffix(Math.min(bMax, max - a))
   }
   return { from: a, to: prev.length - b, text: cur.slice(a, cur.length - b) }
}
