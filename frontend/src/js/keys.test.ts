// @vitest-environment node
//
// keys.ts after the multi-store builders went (step-5 design §8.5): one plain
// constant per persisted key. The two per-store keys collapse onto the home
// store's spelling, which is what every single-store device already holds, so
// pins and the player's episode survive the cleanup (RDR-17). (A third,
// `srr-favorites`, went with the picker's Favorites lane.)
import { describe, expect, it } from "vitest"
import * as keys from "./keys"

describe("keys", () => {
   it("collapses the per-store builders onto the home store's spelling", () => {
      expect([keys.PINS_KEY, keys.PLAYER_KEY]).toEqual(["srr-pins", "srr-player"])
   })

   it("exports constants only: no per-store builder, no multi-store or sync key", () => {
      for (const [name, value] of Object.entries(keys)) expect([name, typeof value]).toEqual([name, "string"])
      for (const gone of [
         "HOME_MID",
         "seenKey",
         "seenTsKey",
         "savedKey",
         "savedTsKey",
         "pinsKey",
         "profileTsKey",
         "playerStateKey",
         "favoritesKey",
         "FAVORITES_KEY",
         "PER_STORE_KEYS",
         "SYNC_URL_KEY",
         "MOUNTS_KEY",
         "RELOAD_GUARD_KEY",
      ])
         expect(gone in keys).toBe(false)
   })

   it("names every key once, each with the reader's own prefix", () => {
      const values = Object.values(keys) as string[]
      expect(new Set(values).size).toBe(values.length)
      for (const v of values) expect(v).toMatch(/^(srr|drr)-[a-z-]+$/)
   })
})
