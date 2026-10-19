// @vitest-environment node
// No DOM: this suite is pure logic, so it skips jsdom construction (~0.7s/file).
import { describe, expect, it } from "vitest"

import * as grammar from "./sw-grammar"
import { RE_ASSET, RE_SHELL_HASHED } from "./sw-grammar"

describe("the service worker's request grammar", () => {
   it("is the asset and shell grammar only: the pack grammar went with the static store", () => {
      expect(Object.keys(grammar).sort()).toEqual(["RE_ASSET", "RE_SHELL_HASHED"])
   })

   it("matches a content-hash asset key at the end of a path", () => {
      expect(RE_ASSET.test("/assets/ab/0123456789abcdef.webp")).toBe(true)
      expect(RE_ASSET.test("/assets/ab/0123456789abcdef")).toBe(true) // extension optional
      expect(RE_ASSET.test("/assets/AB/0123456789ABCDEF.WEBP")).toBe(true) // case-insensitive
      expect(RE_ASSET.test("/assets/ab/0123.webp")).toBe(false) // hash too short
      expect(RE_ASSET.test("/api/article/1")).toBe(false)
   })

   it("matches Parcel's content-hashed bundles", () => {
      expect(RE_SHELL_HASHED.test("/frontend.019034b2.js")).toBe(true)
      expect(RE_SHELL_HASHED.test("/extra.019034b2.css")).toBe(true)
      expect(RE_SHELL_HASHED.test("/frontend.css")).toBe(false)
      expect(RE_SHELL_HASHED.test("/manifest.webmanifest")).toBe(false)
   })
})
