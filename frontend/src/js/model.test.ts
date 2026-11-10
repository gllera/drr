import { readdirSync, readFileSync, statSync } from "node:fs"
import { dirname, join, relative } from "node:path"
import { fileURLToPath } from "node:url"
import { describe, expect, it, vi } from "vitest"
import * as model from "./model"
import { effect } from "./signals"

// The ownership table (docs/superpowers/plans/2026-09-15-frontend-architecture-trio-index.md
// §3, plus the print override): the ONLY module allowed to write each atom. A write from
// anywhere else is a review finding, and this test is that review. Owners are paths under
// src/js, so admin/api.ts is not api.ts and player/state.ts is not state.ts.
const OWNERS: Record<string, string> = {
   cursor: "nav.ts",
   laneTokens: "nav.ts",
   unreadOnly: "nav.ts",
   categoryMode: "nav.ts",
   minTier: "nav.ts", // D189
   saved: "saved.ts",
   savedToggle: "saved.ts",
   snapshot: "refresh.ts",
   storeGrown: "refresh.ts",
   refreshError: "refresh.ts",
   readerOutdated: "refresh.ts",
   rendering: "app.ts",
   focus: "app.ts",
   split: "split.ts",
   printSplit: "split.ts",
   paneHidden: "pane.ts",
   readerPainted: "reader.ts",
   // The read API's client core (step-5 design §8.4), all added in 5a.1.
   instance: "state.ts",
   stateRev: "state.ts",
   readRev: "readstate.ts",
   windowRev: "nav/window.ts",
   laneEpoch: "nav.ts",
   viewOpened: "nav.ts", // D126
   sessionExpired: "api.ts",
}

const here = dirname(fileURLToPath(import.meta.url))

function sources(dir: string): string[] {
   const out: string[] = []
   for (const name of readdirSync(dir)) {
      const p = join(dir, name)
      if (statSync(p).isDirectory()) out.push(...sources(p))
      else if (name.endsWith(".ts") && !name.endsWith(".test.ts") && !name.endsWith(".d.ts")) out.push(p)
   }
   return out
}

describe("model", () => {
   it("declares exactly the atoms in the ownership table", () => {
      const atoms = Object.entries(model)
         .filter(([, v]) => typeof v === "function" && "set" in (v as object))
         .map(([k]) => k)
         .sort()
      expect(atoms).toEqual(Object.keys(OWNERS).sort())
   })

   it("starts from the documented initial values", () => {
      expect(model.cursor()).toEqual({ chron: -1, feedId: -1 })
      expect(model.laneTokens()).toEqual([])
      expect(model.unreadOnly()).toBe(false)
      expect(model.categoryMode()).toBe(false)
      expect(model.minTier()).toBe(0)
      expect(model.saved()).toEqual([])
      expect(model.refreshError()).toBe("")
      expect(model.focus()).toBe("list")
      for (const n of [model.snapshot, model.storeGrown]) expect(n()).toBe(0)
      for (const b of [model.rendering, model.split, model.paneHidden, model.readerPainted]) expect(b()).toBe(false)
      expect(model.printSplit()).toBe(null)
      expect(model.instance()).toBe("")
      for (const n of [model.stateRev, model.readRev, model.windowRev, model.laneEpoch, model.viewOpened])
         expect(n()).toBe(0)
      expect(model.sessionExpired()).toBe(false)
   })

   it("cursor, laneTokens and saved ignore structurally equal writes", () => {
      const runs = vi.fn()
      const stop = effect(() => void runs(model.cursor(), model.laneTokens(), model.saved()))
      model.cursor.set({ chron: -1, feedId: -1 })
      model.laneTokens.set([])
      model.saved.set([]) // a fresh array, content-equal to the default
      expect(runs).toHaveBeenCalledTimes(1)
      model.laneTokens.set(["news"]) // a genuine change still gets through
      expect(runs).toHaveBeenCalledTimes(2)
      model.saved.set([1, 2])
      expect(runs).toHaveBeenCalledTimes(3)
      model.saved.set([1, 2]) // a fresh array, same content as just written
      expect(runs).toHaveBeenCalledTimes(3)
      stop()
      model.laneTokens.set([])
      model.saved.set([])
   })

   it("every model write in the shipped app comes from the atom's owner", () => {
      const write = /\bmodel\.(\w+)\.(?:set|update)\(/g
      const offenders: string[] = []
      for (const file of sources(here)) {
         const path = relative(here, file).split(/[\\/]/).join("/")
         for (const m of readFileSync(file, "utf8").matchAll(write)) {
            const owner = OWNERS[m[1]]
            if (owner === undefined) offenders.push(`${relative(here, file)}: unknown atom model.${m[1]}`)
            else if (owner !== path) offenders.push(`${relative(here, file)} writes model.${m[1]} (owner: ${owner})`)
         }
      }
      expect(offenders).toEqual([])
   })

   it("every module imports the model as a namespace — the ownership scan only sees `model.<atom>`", () => {
      const named = /import\s+(?!type\b)\{[^}]*\}\s+from\s+["'](?:\.\.?\/)+model["']/g
      const offenders: string[] = []
      for (const file of sources(here))
         for (const m of readFileSync(file, "utf8").matchAll(named)) offenders.push(`${relative(here, file)}: ${m[0]}`)
      expect(offenders).toEqual([])
   })
})
