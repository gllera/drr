// manage/config-syntax.ts — the configuration editor's line reader (D214): a tolerant,
// DOM-free reading of the YAML document that gives every line its tokens and its path. It is not a
// parser and judges nothing: the server reads the document (Review, Apply, the live check), and this
// only says what each character is, for the colors, the navigation, the suggestions and the cards.
//
// scan(text, schema) reads the whole text in one pass, line by line (a line ends at "\n"; a "\r" before
// it is a blank). Each line gets its tokens {from, to, kind} in document offsets, in order and never
// overlapping, and every character but a blank (space, tab, "\r") lies in exactly one of them:
//   key      a mapping key (a quoted key's quotes are punct)
//   string   a scalar YAML reads as text, a block scalar's line, a quoted scalar's inside
//   number   a plain scalar YAML reads as a number (yaml.v3's ints, floats, .inf, .nan)
//   bool     a plain true, false or null (~), in YAML's three spellings
//   comment  from a # after a blank (or at the line's start) to the line's end
//   punct    -, :, the quotes, a block header (| or > with its indicators), [ ] { } , and --- or ...
//   step     the #name at the start of a value whose schema node has `step`, quoted or not, a flow
//            collection's item included; the rest of the value is one string token, its leading blank
//            included ('#strip max=30' is punct, step "#strip", string " max=30", punct). The # must be
//            followed by a non-blank or end the value: a lone `- #` is a step being typed, `- # off` and
//            `ingest: # note` are comments. Unquoted (`- #strip`, as typed before a suggestion quotes
//            it) YAML reads a comment, which the server judges; the editor shows the step meant.
//            Anywhere else a # after a blank starts a comment.
//   error    each run of non-blanks the reader cannot place (a tab in the indentation, a stray ] or },
//            a scalar where a key belongs, text after a closed value, an anchor, an alias or a tag)
// The reader never throws: whatever no rule takes is left to fill(), which makes each uncovered run an
// error token, so the cover holds by construction.
//
// A line's path is the keys and list indexes (Seg, 0-based) from the root to the deepest node the line
// opens: a key line's ends with the key, a `- ` line's with the item's index, `- k: v`'s with k. A
// block scalar's lines, a quoted or flow value's lines after its first, and a plain value's
// continuation lines have their value's path. A comment, an error and a blank line have the path of
// the container at their column (a blank line's column is its count of spaces): a blank line in a block
// scalar followed by more of it is the block's, and the blank lines after a block's last line are the
// container's at their column, where the next member is typed (after a spec's last line, at or past its
// indentation, the spec's container: its nested reader settles them). pathAt refines a line's path to a
// position: on the line's own dashes and key (a line records how many segments it opened), and inside
// a one-line flow collection (its item's index, a flow mapping's key).
//
// The structure is by indentation, with a stack of entries (column, Seg): a `- ` at column c is the
// next item of a list at c (an "indentless" list may sit at its key's column, as `k:\n- x`), a key
// at c a member of the mapping at c; a line pops every entry deeper than it. An entry records what
// follows it on its line: nothing yet (open: its children may follow), a plain scalar (lines indented
// under it go on with it), a block scalar, or a closed value (a quoted or flow one: nothing may be
// indented under it, so such a line is error text). A quoted scalar or a flow collection left open at
// the line's end goes on over the lines indented under its entry; the first line that is not ends it.
//
// The schema decides two things, never a member's name: a value's node with `step` gets its step token,
// and a block scalar whose node has `yaml` (a transform's spec) is read again as YAML by a nested
// reader at its own indentation, with the block's path as its prefix and the `yaml` node as its schema,
// so the spec's keys, values, comments and inner blocks are colored as the document's are. Any other
// block scalar's lines are one string token each. An entry's node is nodeAt from the entry above it,
// and a flow item's from its collection's.
//
// Cost: one pass with char-code loops, no per-character allocation, and per line its tokens and one
// path; a 1,000-line document reads in about a millisecond.

import { nodeAt, type SchemaNode } from "./config-schema"

export type Kind = "key" | "string" | "number" | "bool" | "comment" | "punct" | "step" | "error"

// Offsets in the document.
export interface Tok {
   from: number
   to: number
   kind: Kind
}

// A mapping key, or a list index (0-based).
export type Seg = string | number

export interface LineSyntax {
   start: number
   indent: number
   tokens: Tok[]
   path: Seg[]
   own: number // how many segments of its path the line opened: its dashes and its key (pathAt's)
}

export interface Syntax {
   text: string
   lines: LineSyntax[]
}

// What follows an entry's indicator on its line (see the header).
type Value = "open" | "plain" | "closed" | "block"

interface Entry {
   indent: number
   seg: Seg
   dash: boolean
   value: Value
   node: SchemaNode | null
}

// A block scalar: its entry's column, its content's indentation (-1 until its first line sets it), its
// path, and the nested reader of a `yaml` node's block.
interface Block {
   col: number
   indent: number
   path: Seg[]
   entry: Entry
   inner: Reader | null
}

// An unclosed flow collection: its closing bracket, its node, and a flow mapping's current value's node.
interface Frame {
   close: number
   node: SchemaNode | null
   value: SchemaNode | null
}

// A quoted scalar (quote: its char code) or a flow collection (open: its unclosed frames) left open at
// a line's end, going on over the lines indented deeper than col.
interface Cont {
   col: number
   path: Seg[]
   quote: number
   open: Frame[]
}

interface Key {
   to: number // the key's end (a quoted key's closing quote)
   colon: number
   seg: string
   quoted: boolean
}

const SP = 32
const TAB = 9
const CR = 13
const HASH = 35
const DASH = 45
const COLON = 58
const COMMA = 44
const SQ = 39
const DQ = 34
const BSL = 92
const PIPE = 124
const GT = 62
const LBRACK = 91
const RBRACK = 93
const LBRACE = 123
const RBRACE = 125

// The characters that cannot start a plain scalar (YAML's c-indicator; - ? : can, before a non-blank).
const INDICATORS = ",[]{}#&*!|>'\"%@`"
const WORDS = new Set(["true", "True", "TRUE", "false", "False", "FALSE", "null", "Null", "NULL", "~"])
const NUMBER =
   /^[-+]?(?:0x[\da-fA-F_]+|0o[0-7_]+|0b[01_]+|(?:\.\d[\d_]*|\d[\d_]*(?:\.[\d_]*)?)(?:[eE][-+]?\d+)?|\.(?:inf|Inf|INF))$|^\.(?:nan|NaN|NAN)$/

const isWs = (c: number): boolean => c === SP || c === TAB
const isBlank = (c: number): boolean => c === SP || c === TAB || c === CR
const isFlow = (c: number): boolean => c === COMMA || c === LBRACK || c === RBRACK || c === LBRACE || c === RBRACE
const wsOrEnd = (t: string, j: number, end: number): boolean => j >= end || isWs(t.charCodeAt(j))
const flowSep = (t: string, j: number, end: number): boolean => wsOrEnd(t, j, end) || isFlow(t.charCodeAt(j))
const marker = (t: string, i: number, end: number): boolean =>
   (t.startsWith("---", i) || t.startsWith("...", i)) && wsOrEnd(t, i + 3, end) // a document's start or end

// Whether the # at i starts a step where a step node's value belongs: a non-blank follows it, or it
// ends the value (a half-typed `- #`). `# note` is a comment there too, as YAML reads it.
const stepHash = (t: string, i: number, end: number): boolean =>
   t.charCodeAt(i) === HASH && (i + 1 >= end || !isBlank(t.charCodeAt(i + 1)))

function skipWs(t: string, j: number, end: number): number {
   while (j < end && isWs(t.charCodeAt(j))) j++
   return j
}

function trimEnd(t: string, from: number, to: number): number {
   while (to > from && isWs(t.charCodeAt(to - 1))) to--
   return to
}

function plainStart(t: string, i: number, end: number): boolean {
   const c = t.charCodeAt(i)
   if (c === DASH || c === COLON || c === 63) return !wsOrEnd(t, i + 1, end) // 63 is "?"
   return !INDICATORS.includes(t[i])
}

// The closing quote of a quoted scalar whose inside starts at from, or -1 when the line ends first:
// "\x" escapes in double quotes, '' is one quote in single ones.
function closeQuote(t: string, from: number, end: number, q: number): number {
   for (let j = from; j < end; j++) {
      const c = t.charCodeAt(j)
      if (q === DQ && c === BSL) j++
      else if (c === q) {
         if (q === SQ && j + 1 < end && t.charCodeAt(j + 1) === SQ) j++
         else return j
      }
   }
   return -1
}

function unquote(s: string, q: number): string {
   return q === SQ ? s.replaceAll("''", "'") : s.replace(/\\(.)/g, "$1")
}

function scalarKind(t: string, from: number, to: number): Kind {
   const c = t.charCodeAt(from)
   if (to - from <= 5 && WORDS.has(t.slice(from, to))) return "bool"
   if ((c >= 48 && c <= 57) || c === 43 || c === DASH || c === 46) {
      if (NUMBER.test(t.slice(from, to))) return "number"
   }
   return "string"
}

// The node of a flow collection's current item.
const itemNode = (f: Frame): SchemaNode | null => (f.close === RBRACK ? f.node && nodeAt(f.node, [0]) : f.value)

function emit(L: LineSyntax, from: number, to: number, kind: Kind): void {
   const last = L.tokens[L.tokens.length - 1]
   if (last && from < last.to) from = last.to
   if (to > from) L.tokens.push({ from, to, kind })
}

// Every run of non-blanks no token holds becomes an error token: what the reader could not place.
function fill(t: string, L: LineSyntax, end: number): void {
   const toks = L.tokens
   let out: Tok[] | null = null
   let pos = L.start
   for (let k = 0; k <= toks.length; k++) {
      const stop = k < toks.length ? toks[k].from : end
      for (let j = pos; j < stop;) {
         if (isBlank(t.charCodeAt(j))) {
            j++
            continue
         }
         let r = j + 1
         while (r < stop && !isBlank(t.charCodeAt(r))) r++
         out ??= toks.slice(0, k)
         out.push({ from: j, to: r, kind: "error" })
         j = r
      }
      if (k < toks.length) {
         out?.push(toks[k])
         pos = toks[k].to
      }
   }
   if (out) L.tokens = out
}

class Reader {
   private stack: Entry[] = []
   private pending: LineSyntax[] = [] // blank lines whose path the next line settles
   private block: Block | null = null
   private cont: Cont | null = null
   private here: Seg[] | null = null // the line's path once its last entry is placed
   private readonly t: string
   private readonly prefix: Seg[]
   private readonly schema: SchemaNode

   constructor(t: string, prefix: Seg[], schema: SchemaNode) {
      this.t = t
      this.prefix = prefix
      this.schema = schema
   }

   blank(L: LineSyntax): void {
      this.pending.push(L)
   }

   // A line with a non-blank; end is the end of its last one.
   line(L: LineSyntax, end: number): void {
      const t = this.t
      const col = L.indent
      const b = this.block
      if (b) {
         if (b.indent < 0 && col > b.col) b.indent = col
         if (b.indent >= 0 && col >= b.indent) {
            if (b.inner) {
               for (const p of this.pending) b.inner.blank(p)
               this.pending = []
               b.inner.line(L, end)
            } else {
               this.settle(b.path)
               L.path = b.path.slice()
               emit(L, skipWs(t, L.start + col, end), end, "string")
            }
            return
         }
         this.endBlock(b)
      }
      const first = skipWs(t, L.start + col, end)
      this.here = null
      const c = this.cont
      if (c) {
         this.cont = null
         if (col > c.col) {
            this.settle(c.path)
            L.path = this.here = c.path.slice()
            if (c.quote) this.quoteBody(L, first, end, c.quote, null, c.col)
            else this.flow(L, first, end, c.open, c.col, null)
            return
         }
      }
      this.settle(null)
      if (first === L.start && marker(t, first, end)) {
         emit(L, first, first + 3, "punct")
         this.after(L, first + 3, end)
         this.stack = []
         L.path = this.prefix.slice()
         return
      }
      if (t.charCodeAt(first) === HASH) emit(L, first, end, "comment")
      else if (first === L.start + col) {
         // (else a tab in the indentation: error text)
         const o = this.owner(col)
         if (!o || o.value === "open") {
            this.content(L, first, end)
            if (L.own) {
               L.path = this.here ?? this.path()
               return
            }
         } else if (o.value === "plain") this.plain(L, first, end, null, false) // the plain value goes on
         // (else under a closed value: error text)
      }
      L.path = this.containerPath(col)
   }

   end(): void {
      if (this.block) this.endBlock(this.block)
      this.settle(null)
   }

   // Ends the block scalar b. A nested reader's region takes the pending blank lines at or past the
   // block's indentation and settles them with its own entries, so a blank line after a spec's last
   // line has the spec's path at its column; the shallower ones stay pending here.
   private endBlock(b: Block): void {
      b.entry.value = "closed"
      this.block = null
      const inner = b.inner
      if (!inner) return
      if (b.indent >= 0) {
         const keep: LineSyntax[] = []
         for (const p of this.pending) {
            if (p.indent >= b.indent) inner.blank(p)
            else keep.push(p)
         }
         this.pending = keep
      }
      inner.end()
   }

   // Gives the pending blank lines their path: path, or the container's at each one's column.
   private settle(path: Seg[] | null): void {
      for (const p of this.pending) p.path = path ? path.slice() : this.containerPath(p.indent)
      this.pending = []
   }

   private path(n = this.stack.length): Seg[] {
      const out = this.prefix.slice()
      for (let k = 0; k < n; k++) out.push(this.stack[k].seg)
      return out
   }

   private containerPath(col: number): Seg[] {
      let n = 0
      while (n < this.stack.length && this.stack[n].indent < col) n++
      return this.path(n)
   }

   // The path of a line whose entries are all placed.
   private linePath(): Seg[] {
      return (this.here ??= this.path())
   }

   private owner(col: number): Entry | undefined {
      for (let k = this.stack.length - 1; k >= 0; k--) if (this.stack[k].indent < col) return this.stack[k]
      return undefined
   }

   // The content from i: its `- ` items, one loop step each (a line may hold thousands), then a key, or
   // after a dash a value.
   private content(L: LineSyntax, i: number, end: number): void {
      const t = this.t
      let item = false
      while (t.charCodeAt(i) === DASH && wsOrEnd(t, i + 1, end)) {
         if (!this.place(L, i - L.start, true, 0)) return
         emit(L, i, i + 1, "punct")
         i = skipWs(t, i + 1, end)
         if (i >= end) return
         item = true
      }
      const k = this.keyAt(i, end)
      if (k) {
         if (!this.place(L, i - L.start, false, k.seg)) return
         if (k.quoted) {
            emit(L, i, i + 1, "punct")
            emit(L, i + 1, k.to, "key")
            emit(L, k.to, k.to + 1, "punct")
         } else emit(L, i, k.to, "key")
         emit(L, k.colon, k.colon + 1, "punct")
         const e = this.stack[this.stack.length - 1]
         e.value = this.value(L, skipWs(t, k.colon + 1, end), end, e)
         return
      }
      if (item) {
         const e = this.stack[this.stack.length - 1]
         e.value = this.value(L, i, end, e)
      }
      // (else a scalar where a key or an item belongs: error text)
   }

   // Pushes the entry a dash or a key at col opens; false when nothing can be opened there.
   private place(L: LineSyntax, col: number, dash: boolean, seg: Seg): boolean {
      const st = this.stack
      while (st.length && st[st.length - 1].indent > col) st.pop()
      let top = st.at(-1)
      if (top && top.indent === col) {
         if (dash && top.dash) {
            top.seg = (top.seg as number) + 1
            top.value = "open"
            L.own++
            return true
         }
         if (!dash) {
            if (top.dash) st.pop() // a key at an indentless list's column ends the list
            top = st.at(-1)
            if (top && top.indent === col) st.pop() // the mapping's previous member
            top = st.at(-1)
         }
      }
      if (top && top.value !== "open") return false
      const s = dash ? 0 : seg
      const parent = top ? top.node : this.schema
      st.push({ indent: col, seg: s, dash, value: "open", node: parent && nodeAt(parent, [s]) })
      L.own++
      return true
   }

   // The key at i ending at a ": " (or ":" at the line's end), plain or quoted; null when there is none.
   private keyAt(i: number, end: number): Key | null {
      const t = this.t
      const q = t.charCodeAt(i)
      if (q === SQ || q === DQ) {
         const close = closeQuote(t, i + 1, end, q)
         if (close < 0) return null
         const colon = skipWs(t, close + 1, end)
         if (t.charCodeAt(colon) !== COLON || !wsOrEnd(t, colon + 1, end)) return null
         return { to: close, colon, seg: unquote(t.slice(i + 1, close), q), quoted: true }
      }
      if (!plainStart(t, i, end)) return null
      for (let j = i; j < end; j++) {
         const c = t.charCodeAt(j)
         if (c === COLON && wsOrEnd(t, j + 1, end)) {
            const to = trimEnd(t, i, j)
            return { to, colon: j, seg: t.slice(i, to), quoted: false }
         }
         if (c === HASH && isWs(t.charCodeAt(j - 1))) return null
      }
      return null
   }

   // The value at i of the entry e; what follows the entry.
   private value(L: LineSyntax, i: number, end: number, e: Entry): Value {
      const t = this.t
      if (i >= end) return "open"
      const c = t.charCodeAt(i)
      if (c === HASH && !(e.node?.step && stepHash(t, i, end))) {
         emit(L, i, end, "comment")
         return "open"
      }
      if (c === PIPE || c === GT) return this.header(L, i, end, e)
      if (c === SQ || c === DQ) {
         emit(L, i, i + 1, "punct")
         this.quoteBody(L, i + 1, end, c, e.node, e.indent)
         return "closed"
      }
      if (c === LBRACK || c === LBRACE) {
         this.flow(L, i, end, [], e.indent, e.node)
         return "closed"
      }
      // An anchor, an alias, a tag or a stray indicator is error text. A #name a step node holds is its
      // step though YAML reads a comment there: the server judges it, the editor shows what was meant.
      if (c !== HASH && !plainStart(t, i, end)) return "closed"
      return this.plain(L, i, end, e.node, true) ? "plain" : "closed"
   }

   // A block scalar's header: | or >, then a chomping and an indentation indicator in either order.
   private header(L: LineSyntax, i: number, end: number, e: Entry): Value {
      const t = this.t
      let j = i + 1
      let digit = 0
      let chomp = false
      for (let n = 0; n < 2 && j < end; n++) {
         const c = t.charCodeAt(j)
         if (c >= 49 && c <= 57 && !digit) digit = c - 48
         else if ((c === 43 || c === DASH) && !chomp) chomp = true
         else break
         j++
      }
      if (!wsOrEnd(t, j, end)) return "closed"
      emit(L, i, j, "punct")
      this.after(L, j, end)
      const path = this.linePath()
      const yaml = e.node?.yaml
      this.block = {
         col: e.indent,
         indent: digit ? e.indent + digit : -1,
         path,
         entry: e,
         inner: yaml ? new Reader(t, path, yaml) : null,
      }
      return "block"
   }

   // A quoted scalar's inside from `from` (after its opening quote, or a continuation line's start).
   private quoteBody(L: LineSyntax, from: number, end: number, q: number, node: SchemaNode | null, col: number): void {
      const close = closeQuote(this.t, from, end, q)
      if (close < 0) {
         this.text(L, from, end, node, false)
         this.cont = { col, path: this.linePath(), quote: q, open: [] }
         return
      }
      this.text(L, from, close, node, false)
      emit(L, close, close + 1, "punct")
      this.after(L, close + 1, end)
   }

   // A plain scalar from i to a " #" or the line's end; false (and no token) when it holds a ": ".
   private plain(L: LineSyntax, i: number, end: number, node: SchemaNode | null, typed: boolean): boolean {
      const t = this.t
      let stop = end
      for (let j = i; j < end; j++) {
         const c = t.charCodeAt(j)
         if (c === HASH && j > i && isWs(t.charCodeAt(j - 1))) {
            stop = j
            break
         }
         if (c === COLON && wsOrEnd(t, j + 1, end)) return false
      }
      this.text(L, i, trimEnd(t, i, stop), node, typed)
      if (stop < end) emit(L, stop, end, "comment")
      return true
   }

   // A scalar's text: its step and the rest when its node has `step`, else one token of its kind.
   private text(L: LineSyntax, from: number, to: number, node: SchemaNode | null, typed: boolean): void {
      const t = this.t
      if (from >= to) return
      if (node?.step && stepHash(t, from, to)) {
         let j = from + 1
         while (j < to && !isWs(t.charCodeAt(j))) j++
         emit(L, from, j, "step")
         emit(L, j, to, "string")
      } else emit(L, from, to, typed ? scalarKind(t, from, to) : "string")
   }

   // A flow collection's text from i, with its unclosed frames in open (node: the node of the collection
   // opened at i, when open is empty); past its close, after().
   private flow(L: LineSyntax, i: number, end: number, open: Frame[], col: number, node: SchemaNode | null): void {
      const t = this.t
      let j = i
      while (j < end) {
         const c = t.charCodeAt(j)
         const f = open.at(-1)
         const step = f !== undefined && stepHash(t, j, end) && itemNode(f)?.step === true // as in value()
         if (isWs(c)) {
            j++
         } else if (c === HASH && !step && (j === L.start || isWs(t.charCodeAt(j - 1)))) {
            emit(L, j, end, "comment")
            break
         } else if (c === LBRACK || c === LBRACE) {
            open.push({ close: c === LBRACK ? RBRACK : RBRACE, node: f ? itemNode(f) : node, value: null })
            emit(L, j, ++j, "punct")
         } else if (c === RBRACK || c === RBRACE) {
            if (f?.close !== c) {
               j++ // closes nothing: error text
               continue
            }
            open.pop()
            emit(L, j, ++j, "punct")
            if (!open.length) {
               this.after(L, j, end)
               return
            }
         } else if (c === COMMA || (c === COLON && flowSep(t, j + 1, end))) {
            if (f && c === COMMA) f.value = null
            emit(L, j, ++j, "punct")
         } else if (c === SQ || c === DQ || step || plainStart(t, j, end)) {
            const quoted = c === SQ || c === DQ
            let from = j
            let to: number
            if (quoted) {
               const close = closeQuote(t, j + 1, end, c)
               emit(L, j, j + 1, "punct")
               from = j + 1
               to = close < 0 ? end : close
               j = close < 0 ? end : close + 1
            } else {
               j++ // the first character is the scalar's, even a step's #
               while (j < end) {
                  const d = t.charCodeAt(j)
                  if (isFlow(d) || (d === COLON && flowSep(t, j + 1, end)) || (d === HASH && isWs(t.charCodeAt(j - 1))))
                     break
                  j++
               }
               to = trimEnd(t, from, j)
            }
            if (this.flowKey(j, end)) {
               emit(L, from, to, "key")
               if (f) {
                  const key = quoted ? unquote(t.slice(from, to), c) : t.slice(from, to)
                  f.value = f.node && nodeAt(f.node, [key])
               }
            } else this.text(L, from, to, f ? itemNode(f) : null, !quoted)
            if (quoted && to < j) emit(L, to, to + 1, "punct")
         } else {
            j++ // cannot start a scalar: error text
         }
      }
      if (open.length) this.cont = { col, path: this.linePath(), quote: 0, open }
   }

   // Whether a ": " (or ":" before a flow indicator) follows j's blanks: the scalar before j is a key.
   private flowKey(j: number, end: number): boolean {
      const k = skipWs(this.t, j, end)
      return k < end && this.t.charCodeAt(k) === COLON && flowSep(this.t, k + 1, end)
   }

   // After a closed value: a comment, else error text.
   private after(L: LineSyntax, j: number, end: number): void {
      const k = skipWs(this.t, j, end)
      if (k < end && k > j && this.t.charCodeAt(k) === HASH) emit(L, k, end, "comment")
   }
}

export function scan(text: string, schema: SchemaNode): Syntax {
   const lines: LineSyntax[] = []
   const reader = new Reader(text, [], schema)
   for (let start = 0; ;) {
      let eol = text.indexOf("\n", start)
      if (eol < 0) eol = text.length
      let indent = 0
      while (text.charCodeAt(start + indent) === SP) indent++
      let end = eol
      while (end > start + indent && isBlank(text.charCodeAt(end - 1))) end--
      const L: LineSyntax = { start, indent, tokens: [], path: [], own: 0 }
      lines.push(L)
      if (skipWs(text, start + indent, end) >= end) reader.blank(L)
      else {
         reader.line(L, end)
         fill(text, L, eol)
      }
      if (eol === text.length) break
      start = eol + 1
   }
   reader.end()
   return { text, lines }
}

export function lineAt(s: Syntax, pos: number): number {
   let lo = 0
   let hi = s.lines.length - 1
   while (lo < hi) {
      const mid = (lo + hi + 1) >> 1
      if (s.lines[mid].start <= pos) lo = mid
      else hi = mid - 1
   }
   return lo
}

export function tokenAt(s: Syntax, pos: number): Tok | null {
   let ending: Tok | null = null
   for (const k of s.lines[lineAt(s, pos)].tokens) {
      if (k.from > pos) break
      if (pos < k.to) return k
      if (k.to === pos) ending = k
   }
   return ending
}

export function pathAt(s: Syntax, pos: number): Seg[] {
   const L = s.lines[lineAt(s, pos)]
   const t = s.text
   const own = L.own
   let open = L.path.length - own
   let seen = 0
   const frames: { seq: boolean; i: number; key: string | null }[] = []
   for (const k of L.tokens) {
      if (k.from > pos) break
      const c = t.charCodeAt(k.from)
      if (seen < own && (k.kind === "key" || (k.kind === "punct" && c === DASH))) {
         seen++
         open++
      } else if (k.kind === "key") {
         const f = frames.at(-1)
         if (f) f.key = t.slice(k.from, k.to)
      } else if (k.kind === "punct" && k.from < pos) {
         if (c === LBRACK || c === LBRACE) frames.push({ seq: c === LBRACK, i: 0, key: null })
         else if (c === RBRACK || c === RBRACE) frames.pop()
         else if (c === COMMA) {
            const f = frames.at(-1)
            if (f) {
               f.i++
               f.key = null
            }
         }
      }
   }
   const out = L.path.slice(0, open)
   for (const f of frames) {
      if (f.seq) out.push(f.i)
      else if (f.key !== null) out.push(f.key)
      else break
   }
   return out
}
