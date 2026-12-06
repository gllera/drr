// manage/config-schema.ts — the configuration document's schema as the editor's assists read it
// (D214): the types of the tree that says what each member of the document is, and the walk
// over it. No DOM.
//
// The tree is generated from the Go types of the document (config-schema.gen.ts, `make generate`), with
// each member's one-line doc, its Default, Limits and Example lines and its hints from one Go table, so everything field-specific comes from
// here: no module of the editor names a member of the document. A node is a text, a whole number, a
// yes/no, a list (its `item`), a map from names to its `item`, or a record (its `fields`, in document
// order). The hints say what a member's values are: fixed choices (`values`), choices read from the open
// document (`ref`: what the nodes marked `source` of the same kind hold, a map's keys or a text's
// values), prose the box wraps (`prose`), a pipe or ingest step (`step`), the members that name a list's
// item (`label`, also a `source` value's detail), or a text that holds YAML of its own (`yaml`: a
// transform's spec), whose members the walk goes on into, and which of a record's members are
// `required` (the validator refuses them empty in a new entry). A member's `default`, `limits` and
// `example`, and a step's `params` and `example`, are labelled lines the docs card shows.
//
// A new kind of hint or of ref is a new member of these unions, so the compiler points at every place
// that must handle it; the generated data must satisfy these types (the typecheck holds it to them).
//
// nodeAt walks a path (Seg: a mapping key or a 0-based list index, config-syntax.ts) from a node: a
// string segment through a record's fields, a number through a list's item, any segment through a map's
// item, and on into a node's yaml when the path goes on past it. A segment the node does not take, or a
// member it does not have (inherited object members included), gives null.

import type { Seg } from "./config-syntax"

export type NodeKind = "text" | "int" | "bool" | "list" | "map" | "record"
export type RefKind = "recipe" | "transform" | "tag" | "feed"

export interface SchemaNode {
   kind: NodeKind
   doc?: string // the member's one-line doc (absent on the root, a list's item, a map's entry)
   values?: string[] // fixed choices
   default?: string // what an absent, empty or 0 value means (a labelled line of the card; no closing period)
   limits?: string // ranges, lengths, counts, the characters a name takes (a labelled line)
   example?: string // the value as the document holds it, in YAML (a labelled line)
   ref?: RefKind // choices from the open document: what the nodes marked source of that kind hold
   // supplies that kind's choices: a map's keys, or a text's values (each with its list item's `label`
   // values as detail)
   source?: RefKind
   prose?: true // wrapped in the box, folded >- by the server
   step?: true // a pipe or ingest step (`#name args`)
   // a record's member the validator refuses empty in a new entry (D216): ＋ New entry
   // writes it, empty, for the operator to fill (config-template.ts)
   required?: true
   yaml?: SchemaNode // a text holding YAML: the schema of what it holds
   label?: string[] // on a list's item: the members that name it
   item?: SchemaNode // a list's item, a map's entry value
   fields?: Record<string, SchemaNode> // a record's members, in document order
}

// A built-in step: its name (`#strip`), its one-line doc, whether it is an ingest step, and the parameter
// of it that names an entry of the document, with that entry's ref kind (#ai's `name=`, a transform).
export interface StepDoc {
   name: string
   doc: string
   params?: string // each parameter as `name=default`, or `name=<what>` where there is none (a labelled line)
   example?: string // the step as the document writes it (a labelled line)
   ingest: boolean
   arg?: { name: string; ref: RefKind }
}

export function nodeAt(root: SchemaNode, path: Seg[]): SchemaNode | null {
   let n = root
   for (const seg of path) {
      if (n.yaml) n = n.yaml
      let next: SchemaNode | undefined
      if (n.kind === "record") {
         if (typeof seg === "string" && n.fields && Object.hasOwn(n.fields, seg)) next = n.fields[seg]
      } else if (n.kind === "map" || (n.kind === "list" && typeof seg === "number")) next = n.item
      if (!next) return null
      n = next
   }
   return n
}

const LABELS: Record<NodeKind, string> = {
   text: "text",
   int: "whole number",
   bool: "yes/no",
   list: "list",
   map: "map",
   record: "record",
}

export function kindLabel(n: SchemaNode): string {
   return n.kind === "list" && n.item?.kind === "text" ? "list of text" : LABELS[n.kind]
}

// A doc's first sentence: up to and including the first period followed by whitespace, or the doc whole
// (D218).
export function firstSentence(doc: string): string {
   const m = /\.\s/.exec(doc)
   return m === null ? doc : doc.slice(0, m.index + 1)
}
