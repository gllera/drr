// base.ts reads no build-time base (step-5 design §2.1, §11; D66-rdr-18): the
// pack base is the page origin's root, wherever the page was opened — a value
// no build, environment or config file can point at another origin.
import { afterEach, describe, expect, it, vi } from "vitest"

afterEach(() => {
   history.replaceState(null, "", "/")
})

describe("base", () => {
   it("PACK_BASE is the origin's root even when the page sits deeper, with a query and a hash", async () => {
      history.replaceState(null, "", "/deep/path/index.html?q=1#7!news")
      vi.resetModules()
      const { PACK_BASE } = await import("./base")
      expect(PACK_BASE.href).toBe(`${location.origin}/`)
   })

   it("an article's asset key resolves under the root's /assets/ (RDR-18)", async () => {
      // A page one level down: a base taken from the page ("." rather than "/")
      // would put the key under /deep/assets/.
      history.replaceState(null, "", "/deep/x.html")
      vi.resetModules()
      const { PACK_BASE } = await import("./base")
      expect(new URL("assets/ab/0123456789abcdef.jpg", PACK_BASE).href).toBe(
         `${location.origin}/assets/ab/0123456789abcdef.jpg`,
      )
   })

   it("VERSION is the build's label (vitest.shared.mts defines it as test)", async () => {
      vi.resetModules()
      const { VERSION } = await import("./base")
      expect(VERSION).toBe("test")
   })
})
