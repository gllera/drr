import { describe, expect, it } from "vitest"
import { firstSentence, kindLabel, nodeAt, type SchemaNode } from "./config-schema"
import { SCHEMA } from "../testkit/config-schema"

// D214: the walk over the configuration document's schema.

const field = (n: SchemaNode | null | undefined, name: string): SchemaNode | undefined => n?.fields?.[name]

describe("nodeAt", () => {
   it("follows a record's fields and a list's item", () => {
      const step = field(field(SCHEMA, "feeds")?.item, "pipe")?.item
      expect(step?.step).toBe(true)
      expect(nodeAt(SCHEMA, ["feeds", 3, "pipe", 0])).toBe(step)
      expect(nodeAt(SCHEMA, [])).toBe(SCHEMA)
   })
   it("follows a map's entry, whatever its key", () => {
      const recipe = field(SCHEMA, "recipes")?.item
      expect(nodeAt(SCHEMA, ["recipes", "default"])).toBe(recipe)
      expect(nodeAt(SCHEMA, ["recipes", 12])).toBe(recipe)
      expect(nodeAt(SCHEMA, ["recipes", "default", "pipe", 2])?.step).toBe(true)
   })
   it("goes into a text's YAML when the path goes past it", () => {
      const spec = field(SCHEMA, "transforms")?.item
      expect(spec?.yaml).toBeDefined()
      expect(nodeAt(SCHEMA, ["transforms", "deals"])).toBe(spec)
      expect(nodeAt(SCHEMA, ["transforms", "deals", "prompt"])).toBe(field(spec?.yaml, "prompt"))
      expect(nodeAt(SCHEMA, ["transforms", "deals", "nope"])).toBeNull()
   })
   it("is null off the schema", () => {
      expect(nodeAt(SCHEMA, ["nope"])).toBeNull()
      expect(nodeAt(SCHEMA, ["feeds", "x"])).toBeNull() // a key on a list
      expect(nodeAt(SCHEMA, ["feeds", 0, 1])).toBeNull() // an index on a record
      expect(nodeAt(SCHEMA, [0])).toBeNull()
      expect(nodeAt(SCHEMA, ["version", "x"])).toBeNull() // under a scalar
      expect(nodeAt(SCHEMA, ["version", 0])).toBeNull()
   })
   it("never reads an object's inherited members", () => {
      expect(nodeAt(SCHEMA, ["toString"])).toBeNull()
      expect(nodeAt(SCHEMA, ["feeds", 0, "__proto__"])).toBeNull()
      expect(nodeAt(SCHEMA, ["feeds", 0, "constructor"])).toBeNull()
   })
})

describe("the fixture's choice hints", () => {
   // Every node with a `source` or a `ref`, by path (`*` an item or an entry), through fields, item and yaml.
   const hints = (n: SchemaNode, at: string, out: string[]): string[] => {
      if (n.source) out.push(`${at} source ${n.source}`)
      if (n.ref) out.push(`${at} ref ${n.ref}`)
      if (n.yaml) hints(n.yaml, at, out)
      if (n.item) hints(n.item, `${at}/*`, out)
      for (const [k, f] of Object.entries(n.fields ?? {})) hints(f, `${at}/${k}`, out)
      return out
   }
   it("marks the source of each ref kind, and the members that pick from it", () => {
      expect(hints(SCHEMA, "", []).sort()).toEqual(
         [
            "/recipes source recipe",
            "/transforms source transform",
            "/feeds/*/url source feed",
            "/feeds/*/tag source tag",
            "/feeds/*/tag ref tag",
            "/feeds/*/recipe ref recipe",
            "/categories/*/tags/* ref tag",
            "/categories/*/feeds/* ref feed",
            "/category_sources/tags/* ref tag",
            "/category_sources/feeds/* ref feed",
         ].sort(),
      )
   })
})

describe("kindLabel", () => {
   it("names each kind in words", () => {
      expect(kindLabel({ kind: "text" })).toBe("text")
      expect(kindLabel({ kind: "int" })).toBe("whole number")
      expect(kindLabel({ kind: "bool" })).toBe("yes/no")
      expect(kindLabel({ kind: "list", item: { kind: "text" } })).toBe("list of text")
      expect(kindLabel({ kind: "list", item: { kind: "record", fields: {} } })).toBe("list")
      expect(kindLabel({ kind: "list" })).toBe("list")
      expect(kindLabel({ kind: "map", item: { kind: "text" } })).toBe("map")
      expect(kindLabel({ kind: "record", fields: {} })).toBe("record")
   })
   it("names the fixture's members", () => {
      expect(kindLabel(nodeAt(SCHEMA, ["feeds", 0, "expire_days"])!)).toBe("whole number")
      expect(kindLabel(nodeAt(SCHEMA, ["feeds", 0, "pipe"])!)).toBe("list of text")
      expect(kindLabel(nodeAt(SCHEMA, ["feeds"])!)).toBe("list")
      expect(kindLabel(nodeAt(SCHEMA, ["categories", 0, "closed"])!)).toBe("yes/no")
   })
})

describe("firstSentence (D218)", () => {
   it("stops at the first period followed by whitespace, or keeps the doc whole", () => {
      expect(firstSentence("One. Two.")).toBe("One.")
      expect(firstSentence("No period")).toBe("No period")
      expect(firstSentence("Ends.")).toBe("Ends.")
      expect(firstSentence("Each field is {{.name}} here. More.")).toBe("Each field is {{.name}} here.")
      expect(firstSentence("A ref gives .title, .feed and .href. More.")).toBe("A ref gives .title, .feed and .href.")
      expect(firstSentence("Without categorize-key-file in drr.yaml. Next.")).toBe(
         "Without categorize-key-file in drr.yaml.",
      )
      expect(firstSentence("Titled Digest — <date> here. Next.")).toBe("Titled Digest — <date> here.")
   })
})
