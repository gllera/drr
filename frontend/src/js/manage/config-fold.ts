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
// linear pass with a stack over the non-blank lines (and a second over a scope's
// lines, below). A line of indent i closes every stacked line of indent >= i; a
// closed line's region ends at the last non-blank line before the closer (so
// trailing blank lines stay out). A comment closes regions by its indent but never
// starts one. No YAML is parsed: the server is the only parser. A fold stays
// folded while an outer fold hides it.
//
// The scope (D215): the box may show one section alone, a span [from, to) of whole lines.
// setScope(line) sets it from the line's start to the end of the text of its last line,
// max(line, regionEnd(line)), that region read before any scope, and unfolds the line (the head),
// keeping whether it was folded. clearScope() and load() drop it. When the scope goes, by
// clearScope() or a setScope() of another line (the same line again keeps what was kept), the head
// (the line holding the span's start) folds again if setScope unfolded it, nothing inside the span
// changed since (any change apply keeps inside it, an undo or a redo included, clears the record),
// and, the scope gone, it still starts a region. So leaving a section only looked at gives the view
// back as it was, and leaving one edited keeps the edit in view, as an edit a level deeper does
// (the touched rule below opens the fold holding it). A scope a change drops (an edit, an undo, a
// redo, a replace or a load not inside the span) folds nothing again either, so the change shows.
// Under a scope the model is, to the box, a document that is the span: the projection
// is the span's text minus the lines that folds of the span's lines hide. The regions of the span's
// lines are read as if the text ended at its last line, so none passes it and a line whose clipped
// region would hold no line after it starts none. The lines outside keep their regions, and their
// folds hide nothing while the scope lasts and stay folded for when it goes, unless an edit touches
// their run: one that holds the span opens on an edit inside it (apply's rule below), so the edited
// lines show once the scope goes. A fold whose region a scope's coming or going moves opens, as
// apply opens one whose run moved. foldAll() folds every region of the span's lines but the head's,
// unfoldAll() and unfoldHiding() open the span's folds alone, and innermostUnfolded looks no higher
// than the head.
//
// Positions: a "box offset" is an offset into projection(), a "document offset" one into the text.
// A folded run sits at one box position, the start of the visible line after it. That position
// maps to the document offset after the run, or with bias "before" to the run's start. A hidden
// document position maps to the end of the text of the outermost fold's first line. When the last
// line shown (the document's, or the span's) is hidden, the box ends with an empty end row, which
// rows() lists as -1 and which maps to the end of the text (the span's end under a scope). Under a
// scope the box has no row outside the span: it ends with the span's last line, without the line
// break after it (or with that end row), boxToDoc maps [0, projection.length] into [from, to], and
// docToBox clamps an offset before the span to 0 and one after it to projection.length.
//
// Edits through folds (the folding design §4). diffText finds the box change an input made: the
// common prefix and suffix of the old and new box values, bounded by the selection
// the input replaced; a backward deletion takes the suffix first, so a repeated
// character goes where the caret was. boxChange maps it to a document change:
// its start with bias "after", its end with endBias (default "after"), so a change
// that starts at a run's box position starts after the run, and a selection that
// ends there holds the run (the folded line's block goes with it). A view that
// could not cancel a lone Backspace or Delete beside a fold passes endBias
// "before": only the line break goes, and the fold opens. Text typed on the end
// row gets a leading line break, so it goes on a new line after the hidden one.
// Under a scope rows(), rowAt, runBefore, lineEndFold, boxChange and hint read
// the span as the document: a box change is a change inside the span, a
// selection of the whole box takes the whole span, and the box's two ends
// have nothing beyond them to take.
//
// apply(c) changes the text, returns the inverse change, and keeps the folds
// that still hide the same lines. For a fold f, S1 is the offset of the line break
// ending f's line and E the offset after its hidden run. A change touches f when
// it removes text and from < E && to > S1, or inserts only with S1 < from < E; a
// touched fold opens (so an undo or redo that changes folded lines shows them).
// An untouched fold keeps S1 and the end of its run's last line (E less its line
// break; the text's end when the run ends the document, and the span's end, which
// is E too, when it ends a scope's span), both moved by the change's delta when
// the change lies before S1 (to <= S1). It survives, named by the line now holding
// S1, only when that line starts a region whose last line ends where the run's
// did; any other fold opens (Enter at a folded line's end, a next line indented
// into the region). Measuring the run's end before its line break keeps a fold
// whose run gained one, as text typed on the end row does.
// Under a scope, a change inside the span (from <= c.from && c.to <= to) keeps
// it: the start stays (an insertion at it lands inside) and the end moves by the
// delta (an insertion at it lands inside too); one that changes the text clears
// the head's record, so it no longer folds again. The span may become empty (from
// === to): it stays, a scope of one empty row. The span moves before the regions
// are read again, so they are the new span's. Any other change drops the scope
// first, as clearScope() does, and then meets the folds as with no scope: a run
// that ends the span ends at the span's end only for a change inside it.
// Each apply rebuilds the line starts and the regions in one linear pass each.
//
// mapPos moves a document offset through a change: one before the change stays,
// one at or after its end moves by the delta (an insertion at the offset moves it
// after the inserted text), one inside a removal goes to its start. The editor
// keeps its followed positions (an error link's line, the folding design §7) with it.
//
// Lines are 0-based here. The caches (hidden lines, rows, row starts, the
// projection) are rebuilt lazily after a fold, a load, an apply or a scope set or
// cleared.

import type { Change } from "./config-history"
import { HASH, SP, TAB } from "./config-scalar"

export type Bias = "after" | "before"

// The scope's span of the text (D215): [from, to), whole lines.
export interface Span {
   from: number
   to: number
}

const SECTION = /^[^\s#:-][^:]*:[ \t]*(#.*)?$/

// A line of blanks only; a comment line (its first non-blank a #). The editing keys read lines with them too.
export const isBlank = (l: string): boolean => l.trim() === ""
export const isComment = (l: string): boolean => l.trim().startsWith("#")

// The offset each line of text starts at: 0, then each one after a "\n".
export function lineStarts(text: string): number[] {
   const starts = [0]
   for (let i = text.indexOf("\n"); i >= 0; i = text.indexOf("\n", i + 1)) starts.push(i + 1)
   return starts
}

// The last index i < n whose value at(i) is at most x, over values that ascend (0 when none is): the
// line holding an offset, the row holding a box offset or a line. Every such search is this one.
export function lastAtMost(n: number, at: (i: number) => number, x: number): number {
   let lo = 0
   let hi = n - 1
   while (lo < hi) {
      const mid = (lo + hi + 1) >> 1
      if (at(mid) <= x) lo = mid
      else hi = mid - 1
   }
   return lo
}

// The display column after character ch at column c: one on, a tab to the next stop of 2.
export const nextColumn = (c: number, ch: string): number => (ch === "\t" ? (Math.floor(c / 2) + 1) * 2 : c + 1)

// Display columns: code points, tab stops of 2.
export function columns(line: string): number {
   let c = 0
   for (const ch of line) c = nextColumn(c, ch)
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
   #scope: Span | null = null
   // Whether setScope unfolded the scope's head line, which folds again when the scope goes; a change
   // inside the span clears it.
   #headUnfolded = false

   constructor(text = "") {
      this.load(text)
   }

   get text(): string {
      return this.#text
   }

   load(text: string): void {
      this.#folded = new Set()
      this.#scope = null
      this.#headUnfolded = false
      this.#setText(text)
   }

   #setText(text: string): void {
      this.#text = text
      this.#view = null
      this.#starts = lineStarts(text)
      this.#computeRegions()
   }

   // The regions of every line, then, under a scope, those of the span's lines again, as if the
   // text ended at the span's last line.
   #computeRegions(): void {
      const n = this.#starts.length
      this.#end = new Int32Array(n).fill(-1)
      this.#indent = new Array<number>(n)
      this.#regions(0, n - 1)
      if (this.#scope !== null) this.#regions(...this.#lines())
   }

   // The regions of lines [a, b] as if they were the whole text, and their indents. One pass over
   // the characters, no line sliced: a line's indent is its leading spaces and tabs, and the first
   // character after them says whether it is blank or a comment (isBlank's and isComment's answer,
   // which the rare character outside printable ASCII there asks for).
   #regions(a: number, b: number): void {
      const end = this.#end
      const indent = this.#indent
      const t = this.#text
      const starts = this.#starts
      const stack: number[] = []
      let prev = -1 // the previous non-blank line
      const close = (): void => {
         const s = stack.pop() as number
         if (prev <= s) return
         const c = t.charCodeAt(starts[s] + indent[s])
         const comment = c === HASH || ((c <= SP || c >= 0x7f) && isComment(this.lineText(s)))
         if (!comment) end[s] = prev
      }
      for (let l = a; l <= b; l++) {
         end[l] = -1
         const s = starts[l]
         const e = l + 1 < starts.length ? starts[l + 1] - 1 : t.length
         let i = s
         while (i < e && (t.charCodeAt(i) === SP || t.charCodeAt(i) === TAB)) i++
         indent[l] = i - s
         const c = t.charCodeAt(i)
         if (i === e || ((c <= SP || c >= 0x7f) && isBlank(t.slice(i, e)))) continue
         while (stack.length && indent[stack[stack.length - 1]] >= indent[l]) close()
         stack.push(l)
         prev = l
      }
      while (stack.length) close()
   }

   // The lines the box shows from, first and last: the span's under a scope, else the text's.
   #lines(): [number, number] {
      const s = this.#scope
      return s === null ? [0, this.#starts.length - 1] : [this.lineOf(s.from), this.lineOf(s.to)]
   }

   // Where the box's text ends in the document: the span's end under a scope, else the text's.
   #viewEnd(): number {
      return this.#scope === null ? this.#text.length : this.#scope.to
   }

   // The box shows span alone (null: the whole text). A fold whose region this moves opens.
   #rescope(span: Span | null): void {
      const was = this.#end
      this.#scope = span
      this.#computeRegions()
      for (const f of [...this.#folded]) if (this.#end[f] !== was[f]) this.#folded.delete(f)
      this.#view = null
   }

   // The scope goes (clearScope, or setScope of another line): its head, the line holding the
   // span's start, folds again when setScope unfolded it, no change inside the span cleared that
   // record since, and, the scope gone, it still starts a region.
   #endScope(): void {
      const s = this.#scope
      if (s === null) return
      const refold = this.#headUnfolded
      this.#headUnfolded = false
      this.#rescope(null)
      if (refold) this.fold(this.lineOf(s.from))
   }

   // The box shows line and its region alone: the span from the line's start to the end of the text
   // of the region's last line, the region read over the whole text. The line unfolds, and whether
   // it was folded is kept for when the scope goes; the same line again keeps what was kept. A line
   // out of range changes nothing.
   setScope(line: number): void {
      if (!(Number.isInteger(line) && line >= 0 && line < this.lineCount())) return
      const same = this.#scope !== null && this.lineOf(this.#scope.from) === line
      if (same) this.#rescope(null)
      else this.#endScope()
      const last = Math.max(line, this.#end[line])
      if (!same) this.#headUnfolded = this.#folded.has(line)
      this.#rescope({ from: this.#starts[line], to: this.#starts[last] + this.lineText(last).length })
      this.unfold(line)
   }

   clearScope(): void {
      this.#endScope()
   }

   scope(): Span | null {
      return this.#scope === null ? null : { ...this.#scope }
   }

   lineCount(): number {
      return this.#starts.length
   }

   lineStart(line: number): number {
      return this.#starts[line]
   }

   lineOf(pos: number): number {
      const starts = this.#starts
      return lastAtMost(starts.length, (i) => starts[i], pos)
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

   // Every region of the lines shown folds; under a scope, all but the head line's.
   foldAll(): void {
      const [a, b] = this.#lines()
      const out = this.#foldsOutside(a, b)
      for (let l = this.#scope === null ? a : a + 1; l <= b; l++) if (this.#end[l] >= 0) out.push(l)
      this.#set(out)
   }

   unfoldAll(): void {
      this.#set(this.#foldsOutside(...this.#lines()))
   }

   // The folds of the lines outside [a, b], which stay folded for when the scope goes.
   #foldsOutside(a: number, b: number): number[] {
      return [...this.#folded].filter((l) => l < a || l > b)
   }

   // The open state (the folding design §3 "On open"): every region starting at the first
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

   // Opens every fold hiding a line; under a scope, the span's alone: a fold outside it hides nothing
   // while the scope lasts and stays folded for when it goes.
   unfoldHiding(line: number): void {
      const [a] = this.#lines()
      for (const f of [...this.#folded]) if (a <= f && f < line && line <= this.#end[f]) this.#folded.delete(f)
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

   // The innermost unfolded region holding a line, starting no higher than the scope's head.
   innermostUnfolded(line: number): number {
      const [a] = this.#lines()
      for (let s = Math.min(line, this.#end.length - 1); s >= a; s--) {
         if (this.#end[s] >= line && !this.#folded.has(s)) return s
      }
      return -1
   }

   #build(): View {
      if (this.#view) return this.#view
      const n = this.#starts.length
      const [a, b] = this.#lines()
      const hidden = new Uint8Array(n)
      const hiddenBy = new Int32Array(n).fill(-1)
      let covered = -1
      for (const f of this.foldedLines()) {
         if (f < a || f > b) continue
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
      for (let l = a; l <= b; l++) {
         if (hidden[l]) continue
         rowOfLine[l] = rows.length
         rows.push(l)
         rowStarts.push(off)
         const e = l < b ? this.#starts[l + 1] : this.#viewEnd()
         parts.push(this.#text.slice(this.#starts[l], e))
         off += e - this.#starts[l]
      }
      if (hidden[b]) {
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
      return lastAtMost(v.rowStarts.length, (i) => v.rowStarts[i], p)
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
      return line < 0 ? this.#viewEnd() : this.#starts[line] + (p - v.rowStarts[r])
   }

   docToBox(pos: number): number {
      const v = this.#build()
      const s = this.#scope
      if (s !== null && (pos < s.from || pos > s.to)) return pos < s.from ? 0 : v.projection.length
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

   // A folded top-level section's hint: its entry count, "(n)"; "" for any other line (a list entry's
   // name is the editor's owner's, which reads the schema: config-editor.ts's entryName).
   hint(line: number): string {
      const end = this.regionEnd(line)
      if (end < 0) return ""
      const text = this.lineText(line).replace(/\r$/, "")
      if (this.#indent[line] !== 0 || !this.#folded.has(line) || !SECTION.test(text)) return ""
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

   // The document change a box change makes: box [from, to) becomes text.
   boxChange(from: number, to: number, text: string, endBias: Bias = "after"): Change {
      const v = this.#build()
      const docFrom = this.boxToDoc(from)
      const docTo = to === from ? docFrom : this.boxToDoc(to, endBias)
      const last = v.rows.length - 1
      const atEndRow = v.rows[last] === -1 && Math.min(from, v.projection.length) === v.rowStarts[last]
      if (atEndRow && text !== "" && this.#text.charCodeAt(this.#viewEnd() - 1) !== 10) text = "\n" + text
      return { from: docFrom, to: docTo, text }
   }

   // Where fold f's hidden run ends: the offset after it (E), or with closed false the end of its
   // last line's text (E less the line break that closes the run; the text's end when none does,
   // and the span's end when the run ends a scope's span).
   #runEnd(f: number, closed = true): number {
      const [a, b] = this.#lines()
      const last = this.#end[f]
      if (last === b && a <= f) return this.#viewEnd()
      if (last + 1 >= this.#starts.length) return this.#text.length
      return this.#starts[last + 1] - (closed ? 0 : 1)
   }

   apply(c: Change): Change {
      const { from, to, text } = c
      const old = this.#text
      if (!(Number.isInteger(from) && Number.isInteger(to) && 0 <= from && from <= to && to <= old.length))
         throw new RangeError(`change [${from}, ${to}) outside the text [0, ${old.length}]`)
      const delta = text.length - (to - from)
      // A change outside the span drops the scope first, as clearScope() does, so the folds meet it
      // as with no scope: a run's end is read over the whole text, never at the span's end.
      const s = this.#scope
      const inside = s !== null && s.from <= from && to <= s.to
      if (s !== null && !inside) {
         // Dropped by a change, the scope folds nothing again: the change must show.
         this.#headUnfolded = false
         this.#rescope(null)
      }
      const kept: [number, number][] = []
      for (const f of this.#folded) {
         const s1 = this.#starts[f + 1] - 1
         const e = this.#runEnd(f)
         const touched = to > from ? from < e && to > s1 : text !== "" && s1 < from && from < e
         if (touched) continue
         const shift = to <= s1 ? delta : 0
         kept.push([s1 + shift, this.#runEnd(f, false) + shift])
      }
      // The span keeps a change inside it (its start stays, its end moves by the delta), before the
      // regions are read again. One that changes the text means the head no longer folds again when
      // the scope goes: the change must show.
      if (s !== null && inside) {
         this.#scope = { from: s.from, to: s.to + delta }
         if (to > from || text !== "") this.#headUnfolded = false
      }
      this.#setText(old.slice(0, from) + text + old.slice(to))
      const folded = new Set<number>()
      for (const [s1, e] of kept) {
         const l = this.lineOf(s1)
         if (this.#end[l] >= 0 && this.#runEnd(l, false) === e) folded.add(l)
      }
      this.#folded = folded
      return { from, to: from + text.length, text: old.slice(from, to) }
   }
}

// A document offset moved through change c: one before it stays, one at or after its end moves by the
// length c adds, one inside its removal goes to its start.
export function mapPos(pos: number, c: Change): number {
   return pos < c.from ? pos : pos >= c.to ? pos + c.text.length - (c.to - c.from) : c.from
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
