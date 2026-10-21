// @vitest-environment node
// D19: the asset-key grammar lives in a leaf with no imports, so no generated
// file can break the reader's load; sanitize.ts, data.ts and sw-grammar.ts all build
// their RegExps from this one source string.

import { readFileSync } from "node:fs"
import { describe, expect, it } from "vitest"
import { ASSET_KEY_SRC } from "./asset-key"
import { RE_ASSET } from "./sw-grammar"

describe("ASSET_KEY_SRC", () => {
   const whole = new RegExp(`^${ASSET_KEY_SRC}$`)

   it("matches a content-hash key with and without an extension", () => {
      expect(whole.test("assets/ab/0123456789abcdef.jpg")).toBe(true)
      expect(whole.test("assets/ab/0123456789abcdef")).toBe(true)
   })

   it("rejects keys outside the grammar", () => {
      for (const bad of [
         "assets/AB/0123456789abcdef.jpg",
         "assets/ab/0123456789abcde.jpg",
         "data/1.gz",
         "assets/ab/0123456789abcdefg",
      ]) {
         expect(whole.test(bad), bad).toBe(false)
      }
   })

   it("is the grammar the service worker's asset route matches", () => {
      expect(RE_ASSET.test("/store/assets/ab/0123456789abcdef.png")).toBe(true)
      expect(RE_ASSET.test("/store/assets/ab/0123456789abcde.png")).toBe(false)
   })

   it("lives in a leaf module with no imports", () => {
      const src = readFileSync(new URL("./asset-key.ts", import.meta.url), "utf8")
      expect(src).not.toMatch(/^\s*import\b/m)
   })
})
