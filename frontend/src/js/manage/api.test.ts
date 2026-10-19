// manage/api.ts: mapi is apiRequest's body (or the reader's ApiError), and
// errText is the one place a failure becomes the sentence a dialog shows —
// the 409 lock affordance admin/api.ts's errorMessage carried, and the
// session wording the reload prompt pairs with.

import { afterEach, describe, expect, it, vi } from "vitest"
import { ApiError } from "../api"
import { errText, mapi } from "./api"

const json = (status: number, body: unknown): Response =>
   new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } })

afterEach(() => {
   vi.unstubAllGlobals()
})

describe("mapi", () => {
   it("returns the parsed body of a JSON answer, sending the JSON body it is given", async () => {
      const f = vi.fn(async () => json(200, { id: 0, title: "Zero" }))
      vi.stubGlobal("fetch", f)
      await expect(mapi<{ id: number }>("PUT", "/api/feeds/0", { title: "Zero" })).resolves.toEqual({
         id: 0,
         title: "Zero",
      })
      const [url, init] = f.mock.calls[0] as unknown as [string, RequestInit]
      expect(url).toBe("/api/feeds/0")
      expect(init.method).toBe("PUT")
      expect(init.headers).toEqual({ "Content-Type": "application/json" })
      expect(init.body).toBe('{"title":"Zero"}')
   })

   it("sends a raw body under the given content type", async () => {
      const f = vi.fn(async () => json(200, { feeds: [] }))
      vi.stubGlobal("fetch", f)
      await mapi("POST", "/api/import?dry_run=1", "<opml/>", "text/xml")
      const [url, init] = f.mock.calls[0] as unknown as [string, RequestInit]
      expect(url).toBe("/api/import?dry_run=1")
      expect(init.headers).toEqual({ "Content-Type": "text/xml" })
      expect(init.body).toBe("<opml/>")
   })

   it("throws the reader's ApiError on a non-2xx", async () => {
      vi.stubGlobal(
         "fetch",
         vi.fn(async () => json(404, { error: "no such feed" })),
      )
      const e = await mapi("GET", "/api/feeds/99").catch((x: unknown) => x)
      expect(e).toBeInstanceOf(ApiError)
      expect(e).toMatchObject({ kind: "http", status: 404, error: "no such feed" })
   })
})

describe("errText", () => {
   it("tags a 409 whose text does not name the lock with the lock affordance", () => {
      expect(errText(new ApiError("http", 409, "PUT /api/feeds/1: 409 store busy", "store busy"))).toBe(
         "the fetch loop holds the store lock — retry (store busy)",
      )
   })

   it("leaves a 409 that already names the lock unchanged", () => {
      const msg = "the store is locked by the fetch loop"
      expect(errText(new ApiError("http", 409, `DELETE /api/feeds/1: 409 ${msg}`, msg))).toBe(msg)
   })

   it("says the session expired for a session error", () => {
      expect(errText(new ApiError("session", 401, "PUT /api/feeds/1: the session expired"))).toBe(
         "the session expired: reload the page",
      )
   })

   it("prefers the {error} field, falls back to the message, and reads any other error's message", () => {
      expect(errText(new ApiError("http", 400, "POST /api/feeds: 400 bad url", "bad url"))).toBe("bad url")
      expect(errText(new ApiError("http", 403, "GET /api/overview: 403"))).toBe("GET /api/overview: 403")
      expect(errText(new ApiError("timeout", 0, "GET /api/overview: timed out"))).toBe("GET /api/overview: timed out")
      expect(errText(new Error("boom"))).toBe("boom")
      expect(errText("plain")).toBe("plain")
   })
})
