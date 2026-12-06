import { describe, expect, it } from "vitest"
import { CONFIG_SCHEMA, CONFIG_STEPS } from "./config-schema.gen"
import { nodeAt, type SchemaNode } from "./manage/config-schema"
import { SCHEMA, STEPS } from "./testkit/config-schema"

// D214: the schema drr gen-ts writes from the Go types (backend/config_schema.go) is the
// tree the editor's assists walk; the typecheck holds its literals to SchemaNode and StepDoc.

const hints = ["kind", "values", "ref", "source", "prose", "step", "label"] as const

// unlike lists where the fixture's node at path is not the generated one: a member, item or yaml the
// generated tree lacks, or a kind or hint of its own. The generated tree may hold more (a member the Go
// types gained), so a documented new field needs no edit here or in the fixture.
const unlike = (fix: SchemaNode, gen: SchemaNode | undefined, path: string): string[] => {
   if (!gen) return [`${path}: not in the generated schema`]
   const out: string[] = []
   for (const h of hints) {
      const [f, g] = [JSON.stringify(fix[h]), JSON.stringify(gen[h])]
      if (f !== g) out.push(`${path}: ${h} is ${f} in the fixture, ${g} generated`)
   }
   if (!fix.yaml !== !gen.yaml) out.push(`${path}: yaml in one schema only`)
   if (fix.yaml) out.push(...unlike(fix.yaml, gen.yaml, `${path} (yaml)`))
   if (fix.item) out.push(...unlike(fix.item, gen.item, `${path}.*`))
   for (const [k, f] of Object.entries(fix.fields ?? {}))
      out.push(...unlike(f, gen.fields?.[k], path ? `${path}.${k}` : k))
   return out
}

describe("config-schema.gen", () => {
   it("the generated schema walks", () => {
      expect(nodeAt(CONFIG_SCHEMA, ["feeds", 0, "pipe", 0])?.step).toBe(true)
      expect(nodeAt(CONFIG_SCHEMA, ["transforms", "deals", "prompt"])?.prose).toBe(true)
      expect(CONFIG_STEPS.length).toBeGreaterThan(0)
      for (const s of CONFIG_STEPS) expect(s.doc, s.name).not.toBe("")
      const names = CONFIG_STEPS.map((s) => s.name)
      expect(names).toEqual([...names].sort())
   })
   it("holds the fixture the assists' tests run over, member for member", () => {
      expect(unlike(SCHEMA, CONFIG_SCHEMA, "")).toEqual([])
      for (const s of STEPS) {
         const g = CONFIG_STEPS.find((x) => x.name === s.name)
         expect(g?.ingest, s.name).toBe(s.ingest)
         // The parameter that names an entry: the fixture's steps are the generated ones' (a new step,
         // with an arg or not, needs no edit here or in the fixture).
         expect(g?.arg, s.name).toEqual(s.arg)
      }
   })
   it("admits a member the fixture lacks and names one the generated schema lacks", () => {
      const grown: SchemaNode = {
         ...CONFIG_SCHEMA,
         fields: { ...CONFIG_SCHEMA.fields, x_new: { kind: "int", doc: "New." } },
      }
      expect(unlike(SCHEMA, grown, "")).toEqual([])
      const shrunk: SchemaNode = { ...CONFIG_SCHEMA, fields: { ...CONFIG_SCHEMA.fields } }
      delete shrunk.fields?.version
      expect(unlike(SCHEMA, shrunk, "")).toEqual(["version: not in the generated schema"])
      const prose: SchemaNode = {
         ...CONFIG_SCHEMA,
         fields: { ...CONFIG_SCHEMA.fields, version: { kind: "int", prose: true } },
      }
      expect(unlike(SCHEMA, prose, "")).toEqual(["version: prose is undefined in the fixture, true generated"])
   })
})
