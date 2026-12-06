// manage/config-template.test.ts — the new entry of a list or a map (D216): what ＋ New
// entry writes from the schema, over the document of config-doors.test.ts's shape.
import { describe, expect, it } from "vitest"

import { FoldModel } from "./config-fold"
import { scan } from "./config-syntax"
import { newEntry, type Insert } from "./config-template"
import { SCHEMA } from "../testkit/config-schema"
import type { Seg } from "./config-syntax"

const TEXT = [
   "version: 1", // 0
   "watch:", // 1
   "  new: title=/a/", // 2
   "  new-2: title=/b/", // 3
   "transforms:", // 4
   "  deals: |", // 5
   "    prompt: Read.", // 6
   "    fields:", // 7
   "      product: text", // 8
   "    template: <p></p>", // 9
   "recipes:", // 10
   "  read:", // 11
   "    pipe:", // 12
   "      - '#strip'", // 13
   "  bare:", // 14
   "    pipe:", // 15
   "categories:", // 16
   "  - path: AI", // 17
   "feeds:", // 18
   "  - id: 0", // 19
   "    title: Alpha", // 20
   "    url: https://a.example.com/feed", // 21
   "    pipe:", // 22
   "    - '#strip'", // 23
   "  - title: Gamma", // 24
   "    url: https://g.example.com/rss", // 25
   "",
].join("\n")

const syn = scan(TEXT, SCHEMA)
const model = new FoldModel(TEXT)
const regionEnd = (l: number): number => model.regionEnd(l)
const make = (path: Seg[]): Insert | null => newEntry(syn, SCHEMA, path, TEXT, regionEnd)
const endOf = (line: number): number =>
   TEXT.split("\n")
      .slice(0, line + 1)
      .join("\n").length
// TEXT with the insert applied.
const applied = (i: Insert): string => TEXT.slice(0, i.at) + i.text + TEXT.slice(i.at)

describe("newEntry (D216)", () => {
   it("adds a feed with its required members", () => {
      const i = make(["feeds"])!
      expect(i.at).toBe(endOf(25))
      expect(i.text).toBe("\n  - title: \n    url: ")
      expect(i.head).toBe(26)
      const after = applied(i)
      expect(after.slice(i.sel[0], i.sel[1])).toBe("")
      expect(after.slice(0, i.sel[0]).endsWith("  - title: ")).toBe(true)
      expect(i.sel[0]).toBe(i.sel[1])
   })

   it("adds a step to a pipe", () => {
      const i = make(["feeds", 0, "pipe"])!
      expect(i.at).toBe(endOf(23))
      expect(i.text).toBe("\n    - ")
      expect(i.head).toBe(24)
      expect(applied(i).slice(0, i.sel[0]).endsWith("    - ")).toBe(true)
      expect(i.sel[0]).toBe(i.sel[1])
   })

   it("names a map entry by a free placeholder", () => {
      const i = make(["watch"])!
      expect(i.text).toBe("\n  new-3:")
      expect(applied(i).slice(i.sel[0], i.sel[1])).toBe("new-3")
      expect(i.head).toBe(4)
   })

   it("takes the first free placeholder, new when none holds it", () => {
      const i = make(["recipes"])!
      expect(i.text).toBe("\n  new:")
      expect(applied(i).slice(i.sel[0], i.sel[1])).toBe("new")
   })

   it("a transform's spec gets a block with its required members", () => {
      const i = make(["transforms"])!
      expect(i.text).toBe("\n  new: |-\n    prompt: \n    fields: \n    template: ")
      expect(applied(i).slice(i.sel[0], i.sel[1])).toBe("new")
      expect(i.head).toBe(10)
   })

   it("a spec's map gets a free key under it", () => {
      const i = make(["transforms", "deals", "fields"])!
      expect(i.text).toBe("\n      new:")
      expect(i.head).toBe(9)
   })

   it("a spec without required members is a block holding one empty line", () => {
      const schema = structuredClone(SCHEMA)
      for (const f of Object.values(schema.fields!.transforms.item!.yaml!.fields!)) delete f.required
      const i = newEntry(syn, schema, ["transforms"], TEXT, regionEnd)!
      expect(i.text).toBe("\n  new: |-\n    ")
      expect(applied(i).slice(i.sel[0], i.sel[1])).toBe("new")
   })

   it("a record map entry gets its required members one level deeper", () => {
      const schema = structuredClone(SCHEMA)
      schema.fields!.recipes.item!.fields!.ingest.required = true
      const i = newEntry(syn, schema, ["recipes"], TEXT, regionEnd)!
      expect(i.text).toBe("\n  new:\n    ingest: ")
   })

   it("adds a category with its path", () => {
      const i = make(["categories"])!
      expect(i.text).toBe("\n  - path: ")
      expect(i.head).toBe(18)
   })

   it("a list of records without a required member is a dash", () => {
      const schema = structuredClone(SCHEMA)
      for (const f of Object.values(schema.fields!.categories.item!.fields!)) delete f.required
      const i = newEntry(syn, schema, ["categories"], TEXT, regionEnd)!
      expect(i.text).toBe("\n  - ")
      expect(applied(i).slice(0, i.sel[0]).endsWith("  - ")).toBe(true)
   })

   it("an empty list gets the head's indentation plus 2", () => {
      const i = make(["recipes", "bare", "pipe"])!
      expect(i.at).toBe(endOf(15))
      expect(i.text).toBe("\n      - ")
   })

   it("returns null for a record or a scalar", () => {
      expect(make(["feeds", 0])).toBeNull()
      expect(make(["feeds", 0, "title"])).toBeNull()
      expect(make(["category_sources"])).toBeNull()
      expect(make([])).toBeNull()
      expect(make(["nope"])).toBeNull()
   })

   it("returns null for a head with a flow value", () => {
      const flow = "feeds:\n  - title: A\n    url: u\n    pipe: []\n"
      const s = scan(flow, SCHEMA)
      const m = new FoldModel(flow)
      expect(newEntry(s, SCHEMA, ["feeds", 0, "pipe"], flow, (l) => m.regionEnd(l))).toBeNull()
   })
})
