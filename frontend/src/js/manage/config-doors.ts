// manage/config-doors.ts — what a click on the configuration text opens (D215): a DOM-free
// classifier over the line reader (config-syntax.ts), the schema (config-schema.ts) and the scalar codec
// (config-scalar.ts). It names no member of the document: what a value is comes from the schema.
//
// doorAt(syn, schema, pos, regionEnd) is the door at a document position, or null. regionEnd(line) is the
// fold model's (config-fold.ts): >= 0 for a line that opens a foldable region (a section), -1 for none. A
// Door says what opens: a `section` (the part of the document a key or a list item heads), a `value` (a
// text opened raw in the box's place) or a `select` (a number, a yes/no or a fixed choice: its value is
// selected in the text, so typing replaces it, and the suggestions offer its choices as the operator types
// or presses Ctrl+Space). Its [from, to) is the door itself, for the hover underline: the key token, or for
// a dash door [line start, dash + 1); a value or select door reached through a key has the key's span,
// through a dash the dash area's. `line` is the 0-based line of pos. The rules, for pos on line L:
//   1. A line that continues a value opens nothing: readScalar(text, L.start) is a scalar that starts
//      before L.start (the lines of a block, such as a spec's keys inside the outer document).
//   2. The dash area is L's own first `-` (a dash token: followed by a blank or the line's end) with the
//      blanks before it, L.start <= pos <= dash.
//        - A key token follows the dash on L, or nothing but a comment follows and regionEnd(L) >= 0: a
//          section door, its path pathAt(syn, dash).
//        - A scalar follows: a value door when it is a text (isText) whose node has no `values`, its path
//          pathAt(syn, scalar.from); else (a number, a yes/no, a fixed choice) a select door.
//        - Anything else (an empty item that heads no region, a flow collection): null.
//   3. A key is L's own key: the first key token of L after any dashes (and a quoted key's quote), on a
//      line that opened it itself, so not a key inside a flow mapping and not one on a line that continues
//      a block scalar. It is under pos when key.from <= pos < key.to: the key's own characters (the colon is
//      not; F2's doorOfLine still reaches the key from a caret just after the name). Its path is pathAt(syn, key.from).
//        - When L's value scalar starts after the key: a value door (a text with no `values`), else a
//          select door.
//        - With no scalar, regionEnd(L) >= 0 and nothing after the colon but a comment: a section door.
//        - Anything else (an empty value, a flow `[]` or `{}`, an anchor, an error): null.
//   4. Any other position is null: a comment, a value's own text, a flow mapping's key, the blanks after
//      a key.
// doorOfLine(syn, schema, pos, regionEnd) is F2's door: doorAt(pos) when that is a door, else the door
// of L's own key when L has one, else the door of L's dash area, so F2 on a value's text acts as a click
// on its name.
//
// headOf(syn, path) is the first line whose path starts with `path` (the line that heads a section; -1
// for [] or when no line does). isText, words, memberValue and samePath come from D214's value box
// unchanged: a path in words names a key as itself and a list item by the values of its node's `label`
// members (`new` in place of the first when the item has none), else by its 1-based index.
//
// isDash(text, tok) is whether a token is a dash: a one-character `-` punctuation token (a list item's, not
// a number's sign or a document marker); samePath(a, b) whether two paths are segment for segment the same.
// The navigation (config-nav.ts) reads a section's head and its steps with them.

import { readScalar, type Scalar } from "./config-scalar"
import { nodeAt, type SchemaNode } from "./config-schema"
import { lineAt, pathAt, tokenAt, type Seg, type Syntax, type Tok } from "./config-syntax"

export type Door =
   | { kind: "section"; from: number; to: number; line: number; path: Seg[] }
   | { kind: "value"; from: number; to: number; line: number; path: Seg[]; sc: Scalar; node: SchemaNode | null }
   | { kind: "select"; from: number; to: number; line: number; sc: Scalar }

const SP = 32
const TAB = 9
const CR = 13
const DASH = 45
const COLON = 58
const SQ = 39
const DQ = 34

const blank = (c: number): boolean => c === SP || c === TAB || c === CR

// What a line is made of, for the doors: its own dash and key, and its value scalar.
interface Shape {
   l: number
   start: number
   dash: Tok | null
   key: Tok | null
   sc: Scalar | null
}

// Whether a scalar is text: its node's kind, or with no node, how YAML reads it.
export function isText(syn: Syntax, sc: Scalar, node: SchemaNode | null): boolean {
   if (node !== null) return node.kind === "text"
   if (sc.style !== "plain") return true
   const k = tokenAt(syn, sc.from)?.kind
   return k === "string" || k === "step"
}

// Whether two paths are segment for segment the same.
export const samePath = (a: Seg[], b: Seg[]): boolean => a.length === b.length && a.every((s, i) => s === b[i])

// Whether token k of text is a dash: one `-` alone as punctuation.
export function isDash(text: string, k: Tok): boolean {
   return k.kind === "punct" && k.to === k.from + 1 && text.charCodeAt(k.from) === DASH
}

// The value of the member at `path` (a list item's member), read on the first line with that path (its
// key's line), or null when the item has none.
function memberValue(syn: Syntax, path: Seg[]): string | null {
   for (const L of syn.lines) if (samePath(L.path, path)) return readScalar(syn.text, L.start)?.value ?? null
   return null
}

// A path in words: a key as itself, a list item by its label members' values, else its 1-based index.
export function words(syn: Syntax, schema: SchemaNode, path: Seg[]): string[] {
   const out: string[] = []
   let n: SchemaNode | null = schema
   for (let i = 0; i < path.length; i++) {
      const seg = path[i]
      if (typeof seg === "string") out.push(seg)
      else {
         const list: SchemaNode | null = n?.yaml ?? n
         const label = list?.kind === "list" ? list.item?.label : undefined
         if (label === undefined || label.length === 0) out.push(String(seg + 1))
         else {
            const at = path.slice(0, i + 1)
            const vals = label.map((m) => memberValue(syn, [...at, m]))
            out.push([vals[0] ?? "new", ...vals.slice(1).filter((v) => v !== null)].join(" "))
         }
      }
      n = n === null ? null : nodeAt(n, [seg])
   }
   return out
}

// The first line whose path starts with `path`; -1 for [] or none.
export function headOf(syn: Syntax, path: Seg[]): number {
   if (path.length === 0) return -1
   return syn.lines.findIndex((L) => L.path.length >= path.length && path.every((s, i) => L.path[i] === s))
}

// Line l's own dash and key, and its value scalar; null when the line continues a value (rule 1).
function shape(syn: Syntax, l: number): Shape | null {
   const L = syn.lines[l]
   const t = syn.text
   const sc = readScalar(t, L.start)
   if (sc !== null && sc.from < L.start) return null
   let dash: Tok | null = null
   let key: Tok | null = null
   let dashes = 0
   for (const k of L.tokens) {
      const c = t.charCodeAt(k.from)
      if (isDash(t, k)) {
         if (dash === null) {
            const next = t.charCodeAt(k.to)
            if (k.to < t.length && !blank(next) && next !== 10) return { l, start: L.start, dash: null, key: null, sc }
            if (t.slice(L.start, k.from).trim() !== "") return { l, start: L.start, dash: null, key: null, sc }
            dash = k
         }
         dashes++
      } else if (k.kind === "key") {
         // Own only when the line opened it: its path records the dashes and the key it opened.
         if (L.own > dashes) key = k
         break
      } else if (k.kind === "punct" && (c === SQ || c === DQ)) continue
      else break
   }
   return { l, start: L.start, dash, key, sc }
}

// Whether nothing but a comment (and the colon's own punctuation) follows position `from` on the line.
function bare(syn: Syntax, l: number, from: number): boolean {
   const t = syn.text
   return syn.lines[l].tokens.every((k) => {
      if (k.from < from || k.kind === "comment") return true
      const c = t.charCodeAt(k.from)
      return k.kind === "punct" && (c === COLON || c === SQ || c === DQ)
   })
}

// A value or select door for the scalar `sc`, reached through [from, to).
function scalarDoor(syn: Syntax, schema: SchemaNode, s: Shape, sc: Scalar, from: number, to: number): Door {
   const path = pathAt(syn, sc.from)
   const node = nodeAt(schema, path)
   if (isText(syn, sc, node) && node?.values === undefined)
      return { kind: "value", from, to, line: s.l, path, sc, node }
   return { kind: "select", from, to, line: s.l, sc }
}

function keyDoor(syn: Syntax, schema: SchemaNode, s: Shape, regionEnd: (line: number) => number): Door | null {
   const key = s.key
   if (key === null) return null
   if (s.sc !== null && s.sc.from >= key.to) return scalarDoor(syn, schema, s, s.sc, key.from, key.to)
   if (s.sc === null && regionEnd(s.l) >= 0 && bare(syn, s.l, key.to))
      return { kind: "section", from: key.from, to: key.to, line: s.l, path: pathAt(syn, key.from) }
   return null
}

function dashDoor(syn: Syntax, schema: SchemaNode, s: Shape, regionEnd: (line: number) => number): Door | null {
   const dash = s.dash
   if (dash === null) return null
   const from = s.start
   const to = dash.to
   const section = (): Door => ({ kind: "section", from, to, line: s.l, path: pathAt(syn, dash.from) })
   if (s.key !== null) return section()
   if (s.sc !== null && s.sc.from > dash.from) return scalarDoor(syn, schema, s, s.sc, from, to)
   if (s.sc === null && regionEnd(s.l) >= 0 && bare(syn, s.l, dash.to)) return section()
   return null
}

export function doorAt(syn: Syntax, schema: SchemaNode, pos: number, regionEnd: (line: number) => number): Door | null {
   const s = shape(syn, lineAt(syn, pos))
   if (s === null) return null
   if (s.dash !== null && pos >= s.start && pos <= s.dash.from) return dashDoor(syn, schema, s, regionEnd)
   if (s.key !== null && pos >= s.key.from && pos < s.key.to) return keyDoor(syn, schema, s, regionEnd)
   return null
}

export function doorOfLine(
   syn: Syntax,
   schema: SchemaNode,
   pos: number,
   regionEnd: (line: number) => number,
): Door | null {
   const s = shape(syn, lineAt(syn, pos))
   if (s === null) return null
   return (
      doorAt(syn, schema, pos, regionEnd) ??
      (s.key !== null ? keyDoor(syn, schema, s, regionEnd) : dashDoor(syn, schema, s, regionEnd))
   )
}
