import { afterEach, beforeEach, describe, expect, it, vi } from "vitest"
import { PACK_BASE } from "./base"

// The data facade is mocked: the article load and the resident instance are
// all the prefetch asks of it. fmt is the REAL module, because what this suite
// pins is which URLs the prefetch ends up assigning — the ones fmt's routing
// lets through against PACK_BASE, drr's one store root (RDR-18).
const data = vi.hoisted(() => ({
   loadArticle: vi.fn(),
   instance: vi.fn(() => "A"),
}))
vi.mock("./data", () => data)

const KEY = "assets/ab/0123456789abcdef.jpg"

import { abortPrefetch, prefetchTarget, schedulePrefetch } from "./prefetch"

describe("schedulePrefetch", () => {
   let assigned: string[]

   beforeEach(() => {
      assigned = []
      data.loadArticle.mockReset()
      data.instance.mockReturnValue("A")
      // Every src the prefetch hands an Image or a <video> — what the browser
      // would fetch, before the user has opened the article.
      for (const proto of [HTMLImageElement.prototype, HTMLMediaElement.prototype])
         vi.spyOn(proto, "src", "set").mockImplementation((v: string) => void assigned.push(v))
      vi.stubGlobal("requestIdleCallback", (run: () => void) => {
         run()
         return 0
      })
   })

   afterEach(() => {
      abortPrefetch()
      vi.restoreAllMocks()
      vi.unstubAllGlobals()
   })

   it("warms the neighbour's asset key at PACK_BASE and never a same-origin path a crafted ref spells", async () => {
      // The store root IS the page origin, which the admin API shares.
      expect(PACK_BASE.href).toBe(location.origin + "/")
      data.loadArticle.mockResolvedValue({
         c:
            '<img src="assets/../api/preview?url=x&ingest=y"><img src="/api/overview">' +
            '<video poster="api/preview" src="assets/ab/../../api/x"></video>' +
            `<img src="${KEY}">`,
      })
      schedulePrefetch(7)
      await vi.waitFor(() => expect(assigned.length).toBeGreaterThan(0))
      // One argument: an article id of the resident instance, nothing else.
      expect(data.loadArticle).toHaveBeenCalledWith(7)
      expect(assigned).toEqual([PACK_BASE.href + KEY])
   })

   it("never warms the page's own server, however the ref is spelled", async () => {
      expect(location.origin).toBe("http://localhost:3000")
      data.loadArticle.mockResolvedValue({
         c:
            '<img src="http://localhost:3000/api/preview?url=x&amp;ingest=y"><img src="https:/api/x">' +
            '<img src="HTTP:/api/x"><video src="https://localhost:3000/api/v"></video>' +
            `<img src="${KEY}">`,
      })
      schedulePrefetch(5)
      await vi.waitFor(() => expect(assigned.length).toBeGreaterThan(0))
      expect(assigned).toEqual([PACK_BASE.href + KEY])
   })

   it("warms article 0 — id 0 is an article like any other (D5)", async () => {
      data.loadArticle.mockResolvedValue({ c: `<img src="${KEY}">` })
      schedulePrefetch(0)
      expect(prefetchTarget()).toBe(0)
      await vi.waitFor(() => expect(assigned.length).toBeGreaterThan(0))
      expect(data.loadArticle).toHaveBeenCalledWith(0)
   })

   it("does nothing for -1, the lane's end", () => {
      schedulePrefetch(-1)
      expect(prefetchTarget()).toBeUndefined()
      expect(data.loadArticle).not.toHaveBeenCalled()
   })

   // The prefetch runs on an idle callback and awaits the article, so the
   // resident instance can change under it (a restored drr.db, a swapped data
   // dir). Ids are per instance (RDR-30): the same id names another article in
   // the new one, so a prefetch scheduled under the old instance warms nothing.
   describe("warms nothing once the instance it was scheduled under is gone", () => {
      const CONTENT = `<img src="${KEY}"><video src="${PACK_BASE.href}${KEY.replace(".jpg", ".mp4")}"></video>`

      it("when the instance changes while the article loads", async () => {
         let land!: (a: { c: string }) => void
         data.loadArticle.mockReturnValue(new Promise((r) => (land = r)))
         schedulePrefetch(9)
         await vi.waitFor(() => expect(data.loadArticle).toHaveBeenCalled())
         data.instance.mockReturnValue("B")
         land({ c: CONTENT })
         await new Promise((r) => setTimeout(r))
         expect(assigned).toEqual([])
      })

      it("when the instance changes before the idle callback runs", async () => {
         let idle!: () => void
         vi.stubGlobal("requestIdleCallback", (run: () => void) => {
            idle = run
            return 0
         })
         data.loadArticle.mockResolvedValue({ c: CONTENT })
         schedulePrefetch(9)
         data.instance.mockReturnValue("B")
         idle()
         await new Promise((r) => setTimeout(r))
         // Not even asked: id 9 of instance B is another article.
         expect(data.loadArticle).not.toHaveBeenCalled()
         expect(assigned).toEqual([])
      })

      it("and warms as usual while the instance holds", async () => {
         data.loadArticle.mockResolvedValue({ c: CONTENT })
         schedulePrefetch(9)
         await vi.waitFor(() => expect(assigned.length).toBe(2))
         expect(assigned).toEqual([PACK_BASE.href + KEY, PACK_BASE.href + KEY.replace(".jpg", ".mp4")])
      })
   })
})
