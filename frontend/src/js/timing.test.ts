import { readFileSync } from "node:fs"
import { dirname, join } from "node:path"
import { fileURLToPath } from "node:url"
import { describe, expect, it } from "vitest"
import {
   API_TIMEOUT_MS,
   BUSY_STUCK_MS,
   COMMIT_WAIT_MS,
   DRAIN_WAIT_MS,
   IDLE_FLUSH_MS,
   LANDING_BUDGET_MS,
} from "./timing"

const here = dirname(fileURLToPath(import.meta.url))
const source = (name: string): string => readFileSync(join(here, name), "utf8")

// D35 / RDR-03: the inequalities app.ts's stale-mutex reclaim rests on. A hold
// older than BUSY_STUCK_MS is reclaimed, so every chain a holder may await must
// end before it.
describe("the mutex budget", () => {
   it("a landing's outbox wait plus one request fits its budget, and the budget fits under the reclaim", () => {
      expect(DRAIN_WAIT_MS + API_TIMEOUT_MS).toBeLessThanOrEqual(LANDING_BUDGET_MS)
      expect(LANDING_BUDGET_MS).toBeLessThan(BUSY_STUCK_MS)
   })

   it("the poll's whole chain (one flush wait, one state request) fits under the reclaim", () => {
      expect(DRAIN_WAIT_MS + API_TIMEOUT_MS).toBeLessThan(BUSY_STUCK_MS)
   })

   it("the pager's parked commit fits under the reclaim", () => {
      expect(COMMIT_WAIT_MS).toBeLessThan(BUSY_STUCK_MS)
   })

   it("keeps the values the spec names", () => {
      expect(API_TIMEOUT_MS).toBe(30_000) // spec §5.1
      expect(IDLE_FLUSH_MS).toBe(1_000) // spec §5.4
      expect(DRAIN_WAIT_MS).toBe(10_000) // D35's example bound
   })

   it("is a leaf, and app.ts and pager.ts import their bounds instead of redeclaring them", () => {
      const imports = (file: string, name: string): boolean =>
         new RegExp(`import \\{[^}]*\\b${name}\\b[^}]*\\} from "\\./timing"`).test(source(file))
      const declares = (file: string, name: string): boolean => new RegExp(`\\bconst ${name}\\b`).test(source(file))
      expect(/^import\b/m.test(source("timing.ts"))).toBe(false)
      expect({ declares: declares("app.ts", "BUSY_STUCK_MS"), imports: imports("app.ts", "BUSY_STUCK_MS") }).toEqual({
         declares: false,
         imports: true,
      })
      expect({
         declares: declares("pager.ts", "COMMIT_WAIT_MS"),
         imports: imports("pager.ts", "COMMIT_WAIT_MS"),
      }).toEqual({ declares: false, imports: true })
   })
})
