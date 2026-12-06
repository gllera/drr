// manage/config-suggest.ts — what the configuration editor suggests at a position (D214),
// DOM-free: suggest() reads the place from the line reader's tokens and paths (config-syntax.ts) and says
// what may go there from the schema (config-schema.ts); filter() narrows the offers to what is typed. The
// popup and its keys are config-suggest-view.ts's. Nothing here names a member of the document: what a
// place offers comes from the schema's kinds and hints, and the names a reference may point at from the
// document itself, where the schema marks their source.
//
// The word: the key, scalar or step token the caret is in or ends (or one starting at the caret), else
// the empty word at the caret; an Ask's [from, to) is that word, replaced on accept (an unquoted step's
// arguments with it, see below). What comes before the word on its line says the place:
//   - nothing but the item dashes: a key position when the word is a key, or the line holds nothing else
//     (a typed word where a key goes is error text to the reader). Under a dash, the list's item says it:
//     a record's members, else its item's values. Without a dash, a scalar token is a value's later line
//     (a plain, quoted or block scalar going on, and a block's blank lines, which take its path):
//     nothing, but a flow collection's later line, whose path is the collection's (the reader's pathAt
//     gives a multi-line flow's collection, not its item), offers its item's values.
//   - a key's colon: that key's values; an opening quote after a colon, a dash, [ or a comma: quoted
//     values; [ or a comma: a flow item's values.
//   - anything else (a scalar already closed, a step's arguments, a block header): nothing.
// A comment holds nothing, nor does a block scalar's text (a key position's record is never a text).
//
// What a place offers:
//   - a key position: the record's members not yet present in it (lines elsewhere whose path is the
//     record's plus one key; the caret's own line aside, so a key being edited is offered too), in the
//     schema's order, each with its doc. A text holding YAML (a transform's spec) offers its YAML's
//     members. A map's keys and a list's own column offer nothing: their names are the operator's.
//   - a value: a node's `values`, a yes/no's true and false, or a `ref`'s names: read from the document
//     where a node is marked `source` of that kind, a map's keys or a text's values (each with its list
//     item's `label` members' values as detail, unless the source is itself a `ref` of its kind: a name
//     items share, not the item's own), deduplicated and sorted, the caret's line aside (it holds the
//     word being typed). A text written plain that would read as another type, or not as one
//     scalar, is single-quoted. Where the node is the source of its own ref kind (it may introduce a
//     name, a new tag say), the Ask is `free`: what the document holds is a choice there, not the
//     only right answer, and the popup lets Enter be a line break until one is picked.
//   - a step (a node with `step`): the steps; a list's item those whose StepDoc flag says they are not
//     a member's own value, a member's own value those it says are; after a step whose StepDoc has an
//     `arg` (a parameter naming an entry, generated: #ai's name=), the step with that parameter for
//     each name of its ref kind the document holds (`#ai name=<t>`, a transform's). A step is written
//     quoted, since a bare # starts a YAML comment:
//     `'#strip '` with the caret before the closing quote. Inside a quote typed already, the name, a
//     blank and that closing quote when none follows.
// Typing (explicit false) asks less: a key or a value needs a typed word, but right after `key: ` (the
// blank typed) a value needs none; a step needs its # typed. Ctrl+Space (explicit) asks anywhere.
//
// filter keeps the offers whose label holds the typed text, ignoring case: those that start with it
// first, then the rest, then a value offer whose detail holds it (a feed found by its title: the detail
// names the item; a key's or a step's detail is its doc, never searched), each group in the offers' order.

import { nodeAt, type RefKind, type SchemaNode, type StepDoc } from "./config-schema"
import { lineAt, pathAt, scan, type Kind, type LineSyntax, type Seg, type Syntax, type Tok } from "./config-syntax"

export interface Offer {
   label: string
   insert: string
   caret: number // the caret's offset in insert once accepted
   detail: string
   byDetail: boolean // typing finds it by its detail too: a value's, which names its item (never a doc)
   node: SchemaNode | null // the member a key offer names, or the node a value offer fills
   step: StepDoc | null
}

export interface Ask {
   from: number // [from, to): the word typed so far, replaced on accept
   to: number
   offers: Offer[]
   free: boolean // the place may take a name the document does not hold yet: the offers are a choice
}

const WORDS = new Set<Kind>(["key", "string", "number", "bool", "error", "step"])
// A map of text: the reader reads `k: <v>` as a member and its value, to ask whether v reads as text.
const PLAIN: SchemaNode = { kind: "map", item: { kind: "text" } }

export function suggest(s: Syntax, pos: number, explicit: boolean, schema: SchemaNode, steps: StepDoc[]): Ask | null {
   const t = s.text
   const li = lineAt(s, pos)
   const toks = s.lines[li].tokens
   const text = (k: Tok | undefined): string => (k === undefined ? "" : t.slice(k.from, k.to))
   const punct = (k: Tok | undefined, c: string): boolean => k?.kind === "punct" && text(k) === c
   const quote = (k: Tok | undefined): string => (punct(k, "'") ? "'" : punct(k, '"') ? '"' : "")

   let i = toks.findIndex((k) => k.from < pos && pos <= k.to)
   if (i >= 0 && toks[i].kind === "comment") return null
   if (i < 0 || !WORDS.has(toks[i].kind)) {
      i = toks.findIndex((k) => k.from === pos)
      if (i >= 0 && !WORDS.has(toks[i].kind)) i = -1
   }
   const word = i >= 0 ? toks[i] : null
   const from = word ? word.from : pos
   let to = word ? word.to : pos
   const typed = pos > from
   const before = word ? toks.slice(0, i) : toks.filter((k) => k.to <= pos)
   const after = toks.filter((k) => k.from >= to)
   let dashes = 0
   while (dashes < before.length && punct(before[dashes], "-")) dashes++
   const last = before.at(-1)

   const ask = (offers: Offer[], free = false): Ask | null => (offers.length ? { from, to, offers, free } : null)

   // A key position in the record at path at.
   function keys(at: Seg[]): Ask | null {
      if (!explicit && !typed) return null
      const keyed = word?.kind === "key"
      if (!keyed && after.some((k) => k.kind !== "comment")) return null
      let rec = nodeAt(schema, at)
      if (rec?.yaml) rec = rec.yaml
      if (rec?.kind !== "record" || !rec.fields) return null
      const present = new Set<string>()
      s.lines.forEach((L, n) => {
         const seg = L.path[at.length]
         if (n !== li && L.path.length === at.length + 1 && typeof seg === "string" && prefixed(L.path, at))
            present.add(seg)
      })
      return ask(
         Object.entries(rec.fields)
            .filter(([k]) => !present.has(k))
            .map(([k, node]) => {
               const insert = keyed ? k : `${k}: `
               return {
                  label: k,
                  insert,
                  caret: insert.length,
                  detail: node.doc ?? "",
                  byDetail: false,
                  node,
                  step: null,
               }
            }),
      )
   }

   // A value of node (a list's item when inList), inside quote q ("" for none), in a flow collection.
   function value(node: SchemaNode | null, inList: boolean, q: string, flow: boolean): Ask | null {
      if (!node || node.yaml || (word !== null && word.kind === "error")) return null
      if (node.step) return step(inList, q)
      const colon = punct(last, ":") && !q
      if (!explicit && !typed && !(colon && last!.to < pos)) return null
      const choices: { label: string; detail: string }[] | null = node.values
         ? node.values.map((v) => ({ label: v, detail: "" }))
         : node.kind === "bool"
           ? ["true", "false"].map((v) => ({ label: v, detail: "" }))
           : node.ref
             ? refs(s, schema, node.ref, li)
             : null
      if (!choices) return null
      // A node that is the source of its own ref kind may introduce a name: the ones there are a choice.
      const free = node.ref !== undefined && node.source === node.ref
      return ask(
         choices.map(({ label, detail }) => {
            let insert: string
            if (q)
               insert =
                  (q === "'" ? label.replaceAll("'", "''") : label.replace(/["\\]/g, "\\$&")) + (t[to] === q ? "" : q)
            else {
               insert = node.kind === "text" && !readsAsText(label, flow) ? `'${label.replaceAll("'", "''")}'` : label
               if (colon && last!.to === from) insert = " " + insert
            }
            return { label, insert, caret: insert.length, detail, byDetail: true, node, step: null }
         }),
         free,
      )
   }

   // The steps, written quoted.
   function step(inList: boolean, q: string): Ask | null {
      if (!explicit && !(typed && t[from] === "#")) return null
      let rest = ""
      const next = after[0]
      if (!q && next?.kind === "string" && next.from === to) {
         // An unquoted step's arguments go inside the quotes with it.
         rest = text(next).replaceAll("'", "''")
         to = next.to
      }
      const offers: Offer[] = []
      for (const d of steps) {
         if (d.ingest === inList) continue
         // A parameter naming an entry (the generated arg): the step again with each name of its kind.
         const a = d.arg
         const named = a ? refs(s, schema, a.ref, li).map((r) => `${d.name} ${a.name}=${r.label}`) : []
         for (const label of [d.name, ...named]) {
            let insert: string
            let caret: number
            if (!q) {
               insert = `'${label}${rest || " "}'`
               caret = insert.length - 1
            } else if (t[to] === q) {
               insert = label + " "
               caret = insert.length
            } else if (to < t.length && /[ \t]/.test(t[to])) {
               insert = label
               caret = insert.length
            } else {
               insert = label + " " + q
               caret = label.length + 1
            }
            offers.push({ label, insert, caret, detail: d.doc, byDetail: false, node: null, step: d })
         }
      }
      return ask(offers)
   }

   if (dashes === before.length) {
      if (word?.kind === "key") return keys(pathAt(s, pos).slice(0, -1))
      const at = pathAt(s, pos)
      const node = nodeAt(schema, at)
      if (dashes === 0) {
         if (word === null || word.kind === "error") return keys(at)
         // A scalar's later line: a flow collection's offers its item's values, any other nothing.
         return node?.kind === "list" && node.item ? value(node.item, true, "", true) : null
      }
      if ((node?.yaml ?? node)?.kind === "record") return keys(at)
      return value(node, true, "", false)
   }
   if (punct(last, ":")) return value(nodeAt(schema, pathAt(s, pos)), false, "", false)
   const q = quote(last)
   const prev = before.at(-2)
   if (q && punct(prev, ":")) return value(nodeAt(schema, pathAt(s, pos)), false, q, false)
   if (q && dashes === before.length - 1) return value(nodeAt(schema, pathAt(s, pos)), true, q, false)
   const opener = q ? prev : last
   if (punct(opener, "[") || punct(opener, ",") || (q && opener === undefined)) {
      // A flow item; on a multi-line flow's later line the path is the collection's.
      const node = nodeAt(schema, pathAt(s, pos))
      if (node?.kind === "list") return value(node.item ?? null, true, q, true)
      return opener === undefined ? null : value(node, true, q, true)
   }
   return null
}

export function filter(offers: Offer[], typed: string): Offer[] {
   const q = typed.toLowerCase()
   const head: Offer[] = []
   const mid: Offer[] = []
   const tail: Offer[] = []
   for (const o of offers) {
      const l = o.label.toLowerCase()
      if (l.startsWith(q)) head.push(o)
      else if (l.includes(q)) mid.push(o)
      else if (o.byDetail && o.detail.toLowerCase().includes(q)) tail.push(o)
   }
   return [...head, ...mid, ...tail]
}

function prefixed(path: Seg[], at: (Seg | null)[]): boolean {
   for (let k = 0; k < at.length; k++) if (at[k] !== null && at[k] !== path[k]) return false
   return true
}

// Whether v, written plain as a value, reads back as that one text: the line reader's own reading of
// `k: v`, one string token from the value's start to its end. In a flow collection an indicator ends it.
function readsAsText(v: string, flow: boolean): boolean {
   if (v === "" || /[\n\r]/.test(v) || (flow && /[,[\]{}]/.test(v))) return false
   const toks = scan(`k: ${v}`, PLAIN).lines[0].tokens
   const k = toks[2]
   return toks.length === 3 && k.kind === "string" && k.from === 3 && k.to === 3 + v.length
}

// A source of a ref kind: the path pattern of the node marked with it (null for any list index or map
// key), and the label of the list item that holds it (the depth of the item's path, its members).
interface Source {
   at: (Seg | null)[]
   node: SchemaNode
   label: { depth: number; members: string[] } | null
}

function sources(schema: SchemaNode, kind: RefKind): Source[] {
   const out: Source[] = []
   const walk = (n: SchemaNode, at: (Seg | null)[], label: Source["label"]): void => {
      // A source that is itself a reference of its kind holds a name its item shares, not the item's
      // identity: the item's label is not its detail.
      if (n.source === kind) out.push({ at, node: n, label: n.ref === kind ? null : label })
      if (n.yaml) walk(n.yaml, at, label)
      for (const [k, f] of Object.entries(n.fields ?? {})) walk(f, [...at, k], label)
      if (n.item) {
         const deeper = [...at, null]
         walk(n.item, deeper, n.item.label ? { depth: deeper.length, members: n.item.label } : label)
      }
   }
   walk(schema, [], null)
   return out
}

// The names of a ref kind the document holds (the line skip aside), with their details, deduplicated and
// sorted.
function refs(s: Syntax, schema: SchemaNode, kind: RefKind, skip: number): { label: string; detail: string }[] {
   const found = new Map<string, string>()
   for (const src of sources(schema, kind)) {
      const n = src.at.length
      const vals: { v: string; item: string | null }[] = []
      const labels = new Map<string, Map<string, string>>()
      const lb = src.label
      s.lines.forEach((L, li) => {
         if (li === skip) return
         // A label member of an item that holds the source: the item's detail.
         const member = lb ? L.path[lb.depth] : undefined
         if (lb && L.path.length === lb.depth + 1 && typeof member === "string" && lb.members.includes(member)) {
            const v = lineValue(s.text, L)
            const item = JSON.stringify(L.path.slice(0, lb.depth))
            if (v && !labels.get(item)?.has(member)) labels.set(item, (labels.get(item) ?? new Map()).set(member, v))
         }
         if (!prefixed(L.path, src.at)) return
         if (src.node.kind === "map") {
            const key = L.path[n]
            if (L.path.length === n + 1 && typeof key === "string") vals.push({ v: key, item: null })
         } else if (L.path.length === n) {
            const v = lineValue(s.text, L)
            if (v) vals.push({ v, item: lb ? JSON.stringify(L.path.slice(0, lb.depth)) : null })
         }
      })
      for (const { v, item } of vals) {
         if (found.has(v)) continue
         const got = item === null ? undefined : labels.get(item)
         found.set(v, got ? src.label!.members.flatMap((m) => got.get(m) ?? []).join(" · ") : "")
      }
   }
   return [...found].sort(([a], [b]) => (a < b ? -1 : a > b ? 1 : 0)).map(([label, detail]) => ({ label, detail }))
}

// The scalar a line opens: after its dashes, its key and colon (or its dashes alone), unquoted; null on a
// line that opens nothing (a value's later line).
function lineValue(t: string, L: LineSyntax): string | null {
   const toks = L.tokens
   const is = (k: Tok | undefined, c: string): boolean => k?.kind === "punct" && t.slice(k.from, k.to) === c
   const quoted = (k: Tok | undefined): boolean => is(k, "'") || is(k, '"')
   let i = 0
   while (is(toks[i], "-")) i++
   const key = toks[i]?.kind === "key" ? 1 : quoted(toks[i]) && toks[i + 1]?.kind === "key" ? 3 : 0
   if (key > 0) {
      i += key
      if (!is(toks[i], ":")) return null
      i++
   } else if (i === 0) return null
   const k = toks[i] as Tok | undefined
   if (k !== undefined && quoted(k)) {
      const q = t[k.from]
      const inner = toks[i + 1]
      if (inner?.kind !== "string") return ""
      const v = t.slice(inner.from, inner.to)
      return q === "'" ? v.replaceAll("''", "'") : v.replace(/\\(.)/g, "$1")
   }
   return k && WORDS.has(k.kind) && k.kind !== "error" && k.kind !== "key" ? t.slice(k.from, k.to) : null
}
