// manage/config-doors.test.ts — what a click on the configuration text opens (D215): one case per
// row of the doors table (config-doors.ts's header), over the document of D214's value box tests with
// a comment line, a `tags: []` key, a tag item and a bool and a fixed choice added.
import { describe, expect, it } from "vitest"

import { doorAt, doorOfLine, entryName, headOf, isDash, samePath, words, type Door } from "./config-doors"
import { FoldModel } from "./config-fold"
import type { SchemaNode } from "./config-schema"
import { scan } from "./config-syntax"
import { DOC } from "../testkit/config-doc"
import { SCHEMA } from "../testkit/config-schema"

const TEXT = [
   "version: 1", // 0
   "# a top note", // 1
   "transforms:", // 2
   "  deals: |", // 3
   "    use: rewrite",
   "    prompt: |", // 5
   "      Read the post.",
   "      List the offers.",
   "    fields:",
   "      product: text",
   "    template: |", // 10
   "      <p>{{.product}}</p>",
   "relevance_profile: I read about AI.", // 12
   "categories:", // 13
   "  - id: 3", // 14
   "    path: AI/Agents",
   "    description: Agents that act.",
   "    closed: true", // 17
   "    tier: must", // 18
   "    tags: []", // 19
   "  - id: 4", // 20
   "    path: Other",
   "    tags:", // 22
   "      - ai", // 23
   "feeds:", // 24
   "  - id: 0", // 25
   "    title: Alpha", // 26
   "    url: https://a.example.com/feed",
   "    pipe:", // 28
   "    - '#strip'", // 29
   "    - '#readability source=content'",
   "  - id: 12", // 31
   "    title: Foo",
   "    url: https://b.example.com/rss",
   "  - title: Gamma", // 34
   "    url: https://g.example.com/rss # where",
   "",
].join("\n")

const syn = scan(TEXT, SCHEMA)
const region = new FoldModel(TEXT)
const regionEnd = (l: number): number => region.regionEnd(l)
const lineStart = (l: number): number => TEXT.split("\n").slice(0, l).join("\n").length + (l > 0 ? 1 : 0)
// The position of `needle` on line l, plus `at` (a column offset into it).
const at = (l: number, needle: string, off = 0): number => lineStart(l) + TEXT.split("\n")[l].indexOf(needle) + off
const door = (l: number, needle: string, off = 0): Door | null => doorAt(syn, SCHEMA, at(l, needle, off), regionEnd)
const lineDoor = (l: number, needle: string): Door | null => doorOfLine(syn, SCHEMA, at(l, needle), regionEnd)
const span = (d: Door | null): string => TEXT.slice(d!.from, d!.to)

describe("doorAt (D215)", () => {
   it("a key that heads a region is a section door, spanning the key", () => {
      const d = door(24, "feeds")
      expect(d).toMatchObject({ kind: "section", path: ["feeds"], line: 24 })
      expect(span(d)).toBe("feeds")
   })

   it("a text key is a value door, spanning the key", () => {
      const d = door(26, "title")
      expect(d).toMatchObject({ kind: "value", path: ["feeds", 0, "title"], sc: { value: "Alpha" } })
      expect(span(d)).toBe("title")
   })

   it("an int key is a select door", () => {
      const d = door(25, "id")
      expect(d?.kind).toBe("select")
      expect(span(d)).toBe("id")
   })

   it("a bool and a fixed choice are select doors", () => {
      expect(door(17, "closed")?.kind).toBe("select")
      expect(door(18, "tier")).toMatchObject({ kind: "select", sc: { value: "must" } })
   })

   it("the dash of `- id: 0` and its column 0 are the item's section door from the line start", () => {
      for (const p of [at(25, "-"), lineStart(25)]) {
         const d = doorAt(syn, SCHEMA, p, regionEnd)
         expect(d).toMatchObject({ kind: "section", path: ["feeds", 0], from: lineStart(25) })
         expect(span(d)).toBe("  -")
      }
   })

   it("a pipe step's dash is a value door with the step's text", () => {
      const d = door(29, "-")
      expect(d).toMatchObject({ kind: "value", path: ["feeds", 0, "pipe", 0], sc: { value: "#strip" } })
      expect(span(d)).toBe("    -")
   })

   it("a tag item's dash is a value door", () => {
      expect(door(23, "-")).toMatchObject({ kind: "value", sc: { value: "ai" } })
   })

   it("a prose key is a value door whose node is prose", () => {
      const d = door(12, "relevance_profile")
      expect(d?.kind).toBe("value")
      expect(d?.kind === "value" && d.node?.prose).toBe(true)
   })

   it("a transform's key is a value door whose node holds yaml", () => {
      const d = door(3, "deals")
      expect(d?.kind).toBe("value")
      expect(d?.kind === "value" && d.node?.yaml).toBeDefined()
   })

   it("a key inside a block scalar opens nothing", () => {
      expect(door(5, "prompt")).toBeNull()
      expect(door(4, "use")).toBeNull()
   })

   it("a comment, a value's own text and a key with a flow value open nothing", () => {
      expect(door(1, "top")).toBeNull()
      expect(door(26, "Alpha", 2)).toBeNull()
      expect(door(19, "tags")).toBeNull()
      expect(door(26, ":", 1)).toBeNull()
   })

   it("a key's last character is a door, the colon after it is not", () => {
      expect(door(26, "title", 4)?.kind).toBe("value")
      expect(door(26, "title", 5)).toBeNull()
      expect(door(26, "Alpha", -1)).toBeNull()
   })

   it("a key that heads a list is a section door", () => {
      expect(door(22, "tags")).toMatchObject({ kind: "section", path: ["categories", 1, "tags"] })
   })
})

describe("doorOfLine (D215)", () => {
   it("on a value's text is the door of its name", () => {
      const d = lineDoor(26, "Alpha")
      expect(d).toMatchObject({ kind: "value", sc: { value: "Alpha" } })
      expect(span(d)).toBe("title")
   })

   it("on a step's text is its dash door", () => {
      const d = lineDoor(29, "strip")
      expect(d).toMatchObject({ kind: "value", sc: { value: "#strip" } })
      expect(span(d)).toBe("    -")
   })

   it("is doorAt where that is a door, and null on a line that continues a value", () => {
      expect(lineDoor(24, "feeds")).toEqual(door(24, "feeds"))
      expect(lineDoor(6, "Read")).toBeNull()
      expect(lineDoor(1, "top")).toBeNull()
   })
})

describe("words (D215)", () => {
   it("names a list item by its label members, `new` without the first", () => {
      expect(words(syn, SCHEMA, ["feeds", 1])).toEqual(["feeds", "12 Foo"])
      expect(words(syn, SCHEMA, ["feeds", 2, "title"])).toEqual(["feeds", "new Gamma", "title"])
      expect(words(syn, SCHEMA, ["feeds", 0, "pipe", 1])).toEqual(["feeds", "0 Alpha", "pipe", "2"])
   })
})

describe("isDash and samePath (D215)", () => {
   it("a dash is a one-character `-` punctuation token: not a number, a text, an error or a marker", () => {
      const t = "a: -5\nb:\n  - x\n  - -y\n  - - z\n  -\n---\nc: -\nd: [-]\nf: '-'\n"
      const s = scan(t, SCHEMA)
      expect(s.lines.map((L) => L.tokens.map((k) => isDash(t, k)))).toEqual([
         [false, false, false],
         [false, false],
         [true, false],
         [true, false],
         [true, true, false],
         [true],
         [false],
         [false, false, false], // `-` an error token
         [false, false, false, false, false], // `-` a text in a flow list
         [false, false, false, false, false], // a quoted `-`
         [],
      ])
   })

   it("two paths are the same when every segment is", () => {
      expect(samePath([], [])).toBe(true)
      expect(samePath(["feeds", 0], ["feeds", 0])).toBe(true)
      expect(samePath(["feeds", 0], ["feeds"])).toBe(false)
      expect(samePath(["feeds"], ["feeds", 0])).toBe(false)
      expect(samePath(["feeds", 0], ["feeds", 1])).toBe(false)
      expect(samePath(["feeds", 0], ["feeds", "0"])).toBe(false)
   })
})

describe("headOf (D215)", () => {
   it("is the line a path starts on", () => {
      expect(headOf(syn, ["feeds", 0])).toBe(25)
      expect(headOf(syn, ["feeds"])).toBe(24)
      expect(headOf(syn, ["feeds", 2])).toBe(34)
   })

   it("is -1 for the root and for an absent path", () => {
      expect(headOf(syn, [])).toBe(-1)
      expect(headOf(syn, ["nope"])).toBe(-1)
      expect(headOf(syn, ["feeds", 9])).toBe(-1)
   })
})

// A document of dash lines of every shape, over its own schema.
describe("dash doors (D215)", () => {
   const schema: SchemaNode = {
      kind: "record",
      fields: {
         ints: { kind: "list", item: { kind: "int" } },
         picks: { kind: "list", item: { kind: "text", values: ["a", "b"] } },
         flows: { kind: "list", item: { kind: "text" } },
         items: { kind: "list", item: { kind: "record", fields: { a: { kind: "text" } } } },
      },
   }
   const text = [
      "ints:", // 0
      "  - 7", // 1
      "picks:", // 2
      "  - b", // 3
      "flows:", // 4
      "  - [x, y]", // 5
      "items:", // 6
      "  -", // 7
      "    a: z", // 8
      "  -", // 9
      "",
   ].join("\n")
   const s = scan(text, schema)
   const fold = new FoldModel(text)
   const end = (l: number): number => fold.regionEnd(l)
   const starts = text.split("\n").map((_, i) => text.split("\n").slice(0, i).join("\n").length + (i > 0 ? 1 : 0))
   const dash = (l: number): number => starts[l] + text.split("\n")[l].indexOf("-")

   it("a bare dash that heads a region is a section door through the dash", () => {
      const d = doorAt(s, schema, dash(7), (l) => end(l))
      expect(d).toMatchObject({ kind: "section", path: ["items", 0], from: starts[7] })
      expect(text.slice(d!.from, d!.to)).toBe("  -")
   })

   it("a bare dash that heads no region opens nothing", () => {
      expect(doorAt(s, schema, dash(9), (l) => end(l))).toBeNull()
   })

   it("a dash before a number or a fixed choice is a select door", () => {
      expect(doorAt(s, schema, dash(1), (l) => end(l))).toMatchObject({ kind: "select", sc: { value: "7" } })
      expect(doorAt(s, schema, dash(3), (l) => end(l))).toMatchObject({ kind: "select", sc: { value: "b" } })
   })

   it("a dash before a flow collection opens nothing", () => {
      expect(doorAt(s, schema, dash(5), (l) => end(l))).toBeNull()
   })

   it("doorOfLine on a number's text is its dash's select door", () => {
      const d = doorOfLine(s, schema, starts[1] + 5, (l) => end(l))
      expect(d).toMatchObject({ kind: "select", from: starts[1] })
      expect(text.slice(d!.from, d!.to)).toBe("  -")
   })
})

// D209: a folded entry's ⋯ hint names it by its last label member (a feed's title, a category's path).
describe("entryName (D209)", () => {
   const name = (text: string, l: number): string =>
      entryName(scan(text, SCHEMA), SCHEMA, l, new FoldModel(text).regionEnd(l))
   it("names a list entry by its last label member, read as the codec reads it", () => {
      expect(name(DOC, 30)).toBe("Alpha")
      expect(name(DOC, 36)).toBe('Beta "B"')
      expect(name(DOC, 20)).toBe("AI/Agents")
      // The dash line holds the member itself: the folded line shows it.
      expect(name(DOC, 39)).toBe("")
      expect(name(DOC, 22)).toBe("")
      // No list entry.
      expect(name(DOC, 5)).toBe("")
      expect(name(DOC, 11)).toBe("")
   })
   it("a comment is no part of the name; a block value and an empty one give none", () => {
      expect(name("feeds:\n  - id: 1\n    title: Alpha # note\n", 1)).toBe("Alpha")
      expect(name("feeds:\n  - id: 1\n    title: |\n      Alpha\n", 1)).toBe("")
      expect(name("feeds:\n  - id: 1\n    title:\n    url: u\n", 1)).toBe("")
   })
})
