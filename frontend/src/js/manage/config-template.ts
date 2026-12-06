// manage/config-template.ts — the new entry of a list or a map (D216): a DOM-free
// writer of what the navigation's ＋ New entry (config-nav.ts) puts at the end of the section on
// show. It names no member of the document: what an entry holds comes from the schema
// (config-schema.ts), and the members a new entry must have are the ones the schema marks
// `required` (the validator refuses them empty).
//
// newEntry(syn, schema, path, text, regionEnd) is the Insert for the node at `path`, or null when
// the node is not a list or a map, has no head line (headOf), or its head line holds a value of its
// own (a flow `[]`, a scalar): there is no block to add to. `text` is the document's,
// `regionEnd(line)` the fold model's (config-fold.ts: the last line of the region a line heads, -1
// for none). An Insert is the text to write and where: `at` the document offset (the end of the
// head's region's last line, trailing blank lines left after the entry), `text` starting with the
// line break, `head` the new entry's head line once written, `sel` the selection to leave, in
// document offsets after the write.
//
// The entry's indentation is its siblings': the least indentation among the region's lines that
// are neither blank nor comments, else the head's key column plus 2. A list written compactly (its
// dashes at its key's column) counts its dashes as the region, since no fold model gives it one.
//   - A list of records: `- ` then the item's required members in schema order, each `name: `
//     with an empty value, the first on the dash's line; the caret goes after the first one's
//     `: `. With none, `- ` with the caret after it.
//   - A list of anything else: `- `, the caret after it.
//   - A map: the first free key of `new`, `new-2`, `new-3`, … among the map's keys, then `:` (the
//     key selected, so typing names the entry). A record value then has its required members one
//     level deeper; a text holding YAML (`yaml`: a transform's spec) has ` |-` and the spec's
//     required members one level deeper, or with none one empty indented line; any other value
//     stays empty.
// Filled in, a template's empty required values are all Review asks for, but for a map's
// placeholder key that the map's own names refuse (a spec's `fields` takes no `new-2`): the key is
// selected, to be renamed. An indentation level is 2 spaces; no tab is written.

import { isDash, headOf } from "./config-doors"
import { nodeAt, type SchemaNode } from "./config-schema"
import type { Seg, Syntax } from "./config-syntax"

export interface Insert {
   at: number // the document offset where `text` goes
   text: string
   head: number // the new entry's head line, after the insert
   sel: [number, number] // document offsets, after the insert
}

const STEP = 2

// An item's required members' names, in schema order.
function required(n: SchemaNode | undefined): string[] {
   return Object.entries(n?.fields ?? {})
      .filter(([, f]) => f.required === true)
      .map(([name]) => name)
}

// The first of `new`, `new-2`, … that the map at `path` holds no key named.
function freeKey(syn: Syntax, path: Seg[]): string {
   const held = new Set<Seg>()
   for (const L of syn.lines)
      if (L.path.length > path.length && path.every((s, i) => L.path[i] === s)) held.add(L.path[path.length])
   for (let n = 1; ; n++) {
      const key = n === 1 ? "new" : `new-${n}`
      if (!held.has(key)) return key
   }
}

export function newEntry(
   syn: Syntax,
   schema: SchemaNode,
   path: Seg[],
   text: string,
   regionEnd: (line: number) => number,
): Insert | null {
   const node = nodeAt(schema, path)
   if (node === null || (node.kind !== "list" && node.kind !== "map") || node.item === undefined) return null
   const head = headOf(syn, path)
   if (head < 0) return null
   const H = syn.lines[head]
   // The head's key (after any dashes it opened): nothing but its colon and a comment may follow
   // it.
   const key = H.tokens.find((t) => t.kind === "key")
   if (key === undefined) return null
   if (H.tokens.some((t) => t.from > key.to && t.kind !== "comment" && !(t.kind === "punct" && text[t.from] === ":")))
      return null
   const col = key.from - H.start

   // The region's last line.
   let last = regionEnd(head) >= 0 ? regionEnd(head) : head
   if (regionEnd(head) < 0 && node.kind === "list") {
      // A compact list: its dashes at the key's column belong to it.
      for (let l = head + 1; l < syn.lines.length; l++) {
         const L = syn.lines[l]
         const blank = L.tokens.length === 0
         const dash = L.indent === col && L.tokens.length > 0 && isDash(text, L.tokens[0])
         if (blank || !(dash || L.indent > col)) break
         last = l
      }
   }
   while (last > head && syn.lines[last].tokens.length === 0) last--

   let indent = col + STEP
   const sibling = syn.lines
      .slice(head + 1, last + 1)
      .filter((L) => L.tokens.length > 0 && L.tokens.some((t) => t.kind !== "comment"))
      .map((L) => L.indent)
   if (sibling.length > 0) indent = Math.min(...sibling)

   const at = last + 1 < syn.lines.length ? syn.lines[last + 1].start - 1 : text.length
   const pad = (n: number): string => " ".repeat(n)
   // The item's required members as lines, the first one starting with `first`, the others `rest`.
   const members = (item: SchemaNode | undefined, first: string, rest: string): string[] =>
      required(item).map((n, i) => (i === 0 ? first : rest) + n + ": ")
   const body = (lines: string[]): string => "\n" + lines.join("\n")

   if (node.kind === "list") {
      const item = node.item
      const named = item.kind === "record" ? members(item, pad(indent) + "- ", pad(indent + STEP)) : []
      const lines = named.length > 0 ? named : [pad(indent) + "- "]
      // The caret ends the first line.
      const caret = at + 1 + lines[0].length
      return { at, text: body(lines), head: last + 1, sel: [caret, caret] }
   }

   const name = freeKey(syn, path)
   const item = node.item
   const first = pad(indent) + name
   const inner = pad(indent + STEP)
   let lines = [first + ":"]
   if (item.yaml !== undefined) {
      const spec = members(item.yaml, inner, inner)
      lines = [first + ": |-", ...(spec.length > 0 ? spec : [inner])]
   } else if (item.kind === "record") lines = [first + ":", ...members(item, inner, inner)]
   const from = at + 1 + indent
   return { at, text: body(lines), head: last + 1, sel: [from, from + name.length] }
}
