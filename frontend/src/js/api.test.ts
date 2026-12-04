import { afterEach, beforeEach, describe, expect, it, vi } from "vitest"
import { apiGet, apiPost, apiRequest, apiStream, apiUrl, ApiError, isAbort, keepsQueued, setInstance } from "./api"
import { articleUrl, canonicalUrl } from "./api-url"
import * as model from "./model"
import { API_TIMEOUT_MS } from "./timing"

// A canned fetch: each test says what the next call answers. The fake server
// (testkit/fake-server.ts, 5a.2a) drives the transport in every later test;
// these cases are the transport's own contract.
type Init = RequestInit & { signal: AbortSignal }
const calls: Array<{ url: string; init: Init }> = []
let answer: (url: string, init: Init) => Promise<Response>

const json = (status: number, body: unknown, headers: Record<string, string> = {}): Response =>
   new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json", ...headers } })

// Headers now, then a body that never arrives and errors once the request is
// aborted: the "timer armed over the body" case.
function stalledBody(signal: AbortSignal, status = 200): Response {
   const stream = new ReadableStream<Uint8Array>({
      start(c) {
         signal.addEventListener("abort", () => c.error(signal.reason))
      },
   })
   return new Response(stream, { status, headers: { "Content-Type": "application/json" } })
}

// No headers at all until the request is aborted.
const hung = (init: Init): Promise<Response> =>
   new Promise((_, reject) => init.signal.addEventListener("abort", () => reject(init.signal.reason)))

function settled<T>(p: Promise<T>): { done: () => boolean; error: () => unknown } {
   let done = false
   let error: unknown
   p.then(
      () => (done = true),
      (e: unknown) => {
         done = true
         error = e
      },
   )
   return { done: () => done, error: () => error }
}

beforeEach(() => {
   calls.length = 0
   answer = async () => json(200, {})
   vi.stubGlobal("fetch", (url: string, init: Init) => {
      calls.push({ url, init })
      return answer(url, init)
   })
   setInstance("inst")
   model.sessionExpired.set(false)
})

afterEach(() => {
   vi.useRealTimers()
   vi.unstubAllGlobals()
   setInstance(null)
})

describe("canonical URLs (api-url.ts)", () => {
   it("keeps the caller's pair order and puts i last", () => {
      expect(
         canonicalUrl(
            "/api/list",
            [
               ["lane", "t:news & more"],
               ["unread", 1],
               ["at", "first_unread"],
            ],
            "a/b",
         ),
      ).toBe("/api/list?lane=t%3Anews%20%26%20more&unread=1&at=first_unread&i=a%2Fb")
   })

   it("sends no i when it is null, and no ? when nothing is sent", () => {
      expect(canonicalUrl("/api/state", [], null)).toBe("/api/state")
      expect(canonicalUrl("/api/list", [["lane", "saved"]], null)).toBe("/api/list?lane=saved")
   })

   it("prints ids in canonical decimal, id 0 included", () => {
      expect(articleUrl(0, "x")).toBe("/api/article/0?i=x")
      expect(articleUrl(2 ** 53 - 1, "x")).toBe("/api/article/9007199254740991?i=x")
   })

   it("apiUrl takes the current instance unless the caller names one or none", () => {
      expect(apiUrl("/api/list", [["lane", "all"]])).toBe("/api/list?lane=all&i=inst")
      expect(apiUrl("/api/list", [["lane", "all"]], "other")).toBe("/api/list?lane=all&i=other")
      expect(apiUrl("/api/state", [], null)).toBe("/api/state")
   })
})

describe("requests", () => {
   it("a GET sends no Content-Type, same-origin credentials and the current instance", async () => {
      answer = async () => json(200, { ok: 1 }, { ETag: '"e1"' })
      const r = await apiGet<{ ok: number }>("/api/list", [["lane", "all"]])
      expect(r).toEqual({ status: 200, etag: '"e1"', body: { ok: 1 } })
      expect(calls[0].url).toBe("/api/list?lane=all&i=inst")
      expect(calls[0].init.method).toBe("GET")
      expect(calls[0].init.credentials).toBe("same-origin")
      expect(calls[0].init.headers).toEqual({})
      expect(calls[0].init.body).toBeUndefined()
      expect(calls[0].init.keepalive).toBe(false)
   })

   it("a POST sends one JSON value labelled application/json, keepalive when asked", async () => {
      await apiPost("/api/read", { ids: [0, 3], read: true }, { keepalive: true })
      expect(calls[0].url).toBe("/api/read?i=inst")
      expect(calls[0].init.method).toBe("POST")
      expect(calls[0].init.headers).toEqual({ "Content-Type": "application/json" })
      expect(calls[0].init.body).toBe('{"ids":[0,3],"read":true}')
      expect(calls[0].init.keepalive).toBe(true)
   })

   it("a conditional state poll resolves a 304 with a null body", async () => {
      answer = async () => new Response(null, { status: 304, headers: { ETag: '"e1"' } })
      const r = await apiGet("/api/state", [], { i: null, ifNoneMatch: '"e1"' })
      expect(calls[0].url).toBe("/api/state")
      expect(calls[0].init.headers).toEqual({ "If-None-Match": '"e1"' })
      expect(r).toEqual({ status: 304, etag: '"e1"', body: null })
   })

   it("a 304 nobody asked for is an http error", async () => {
      answer = async () => new Response(null, { status: 304 })
      await expect(apiGet("/api/state", [], { i: null })).rejects.toMatchObject({ kind: "http", status: 304 })
   })
})

describe("classification and the outbox's keep rule (spec §5.4)", () => {
   const cases: Array<[number, boolean]> = [
      [400, false],
      [404, false],
      [410, false],
      [412, false],
      [413, false],
      [415, false],
      [408, true],
      [409, true],
      [429, true],
      [500, true],
      [503, true],
   ]
   it.each(cases)("http %i → keepsQueued %s", async (status, keep) => {
      answer = async () => json(status, { error: `e${status}` })
      const e = await apiPost("/api/read", { ids: [], read: true }).catch((x: unknown) => x)
      expect(e).toBeInstanceOf(ApiError)
      expect(e).toMatchObject({ kind: "http", status, error: `e${status}` })
      expect(keepsQueued(e)).toBe(keep)
      expect(model.sessionExpired()).toBe(false)
   })

   it("a text/plain error (the guard's 403, the mux's 405) is an http error without an error field", async () => {
      answer = async () => new Response("forbidden", { status: 403, headers: { "Content-Type": "text/plain" } })
      const e = await apiGet("/api/list").catch((x: unknown) => x)
      expect(e).toMatchObject({ kind: "http", status: 403 })
      expect((e as ApiError).error).toBeUndefined()
      expect(keepsQueued(e)).toBe(false)
   })

   it("a non-JSON 200 (the auth proxy's login page) is session-expired: kept, and the prompt is raised", async () => {
      answer = async () => new Response("<html>login</html>", { status: 200, headers: { "Content-Type": "text/html" } })
      const e = await apiPost("/api/read", { ids: [1], read: true }).catch((x: unknown) => x)
      expect(e).toMatchObject({ kind: "session", status: 200 })
      expect(keepsQueued(e)).toBe(true)
      expect(model.sessionExpired()).toBe(true)
   })

   it("a redirected 200 is session-expired even when it is JSON", async () => {
      answer = async () => {
         const r = json(200, {})
         Object.defineProperty(r, "redirected", { value: true })
         return r
      }
      const e = await apiGet("/api/list").catch((x: unknown) => x)
      expect(e).toMatchObject({ kind: "session" })
      expect(keepsQueued(e)).toBe(true)
      expect(model.sessionExpired()).toBe(true)
   })

   it("a 401 is session-expired (RDR-11): kept, and the prompt is raised", async () => {
      answer = async () => json(401, { error: "unauthorized" })
      const e = await apiPost("/api/saved", { id: 1, saved: true }).catch((x: unknown) => x)
      expect(e).toMatchObject({ kind: "session", status: 401 })
      expect(keepsQueued(e)).toBe(true)
      expect(model.sessionExpired()).toBe(true)
   })

   it("a rejected fetch is a network error, kept", async () => {
      answer = async () => {
         throw new TypeError("Failed to fetch")
      }
      const e = await apiGet("/api/list").catch((x: unknown) => x)
      expect(e).toMatchObject({ kind: "network", status: 0 })
      expect(keepsQueued(e)).toBe(true)
   })

   it("a 2xx JSON body that does not parse is a json error, kept", async () => {
      answer = async () => new Response("{nope", { status: 200, headers: { "Content-Type": "application/json" } })
      const e = await apiGet("/api/list").catch((x: unknown) => x)
      expect(e).toMatchObject({ kind: "json", status: 200 })
      expect(keepsQueued(e)).toBe(true)
   })

   it("a charset parameter on the JSON type is still JSON", async () => {
      answer = async () =>
         new Response('{"a":1}', { status: 200, headers: { "Content-Type": "application/json; charset=utf-8" } })
      await expect(apiGet("/api/list")).resolves.toMatchObject({ body: { a: 1 } })
   })

   it("anything that is not an ApiError keeps: losing a mark to a bug is the worse failure", () => {
      expect(keepsQueued(new Error("bug"))).toBe(true)
      expect(isAbort(new Error("x"))).toBe(false)
      // A signal's own reason rethrown is an abort too (D88); a timeout is not.
      expect(isAbort(new DOMException("aborted", "AbortError"))).toBe(true)
      expect(isAbort(new DOMException("late", "TimeoutError"))).toBe(false)
      expect(isAbort(new ApiError("timeout", 0, "GET /api/list: timed out"))).toBe(false)
   })
})

describe("timers and aborts", () => {
   it("aborts a request whose headers never arrive at API_TIMEOUT_MS", async () => {
      vi.useFakeTimers()
      answer = (_u, init) => hung(init)
      const s = settled(apiGet("/api/list"))
      await vi.advanceTimersByTimeAsync(API_TIMEOUT_MS - 1)
      expect(s.done()).toBe(false)
      await vi.advanceTimersByTimeAsync(1)
      expect(s.error()).toMatchObject({ kind: "timeout" })
      expect(keepsQueued(s.error())).toBe(true)
   })

   it("keeps the timer armed over the body: headers then a stalled body still time out", async () => {
      vi.useFakeTimers()
      answer = async (_u, init) => stalledBody(init.signal)
      const s = settled(apiGet("/api/list"))
      await vi.advanceTimersByTimeAsync(API_TIMEOUT_MS - 1)
      expect(s.done()).toBe(false)
      await vi.advanceTimersByTimeAsync(1)
      expect(s.error()).toMatchObject({ kind: "timeout" })
   })

   it("keeps it armed over an error body too: a 503 whose JSON body stalls is a timeout", async () => {
      vi.useFakeTimers()
      answer = async (_u, init) => stalledBody(init.signal, 503)
      const s = settled(apiGet("/api/list"))
      await vi.advanceTimersByTimeAsync(API_TIMEOUT_MS)
      expect(s.error()).toMatchObject({ kind: "timeout", status: 503 })
   })

   it("times a request at min(API_TIMEOUT_MS, deadline − now)", async () => {
      vi.useFakeTimers()
      answer = (_u, init) => hung(init)
      const s = settled(apiGet("/api/list", [], { deadline: Date.now() + 5_000 }))
      await vi.advanceTimersByTimeAsync(4_999)
      expect(s.done()).toBe(false)
      await vi.advanceTimersByTimeAsync(1)
      expect(s.error()).toMatchObject({ kind: "timeout" })
   })

   it("rejects at once, sending nothing, when the deadline has passed", async () => {
      await expect(apiGet("/api/list", [], { deadline: Date.now() - 1 })).rejects.toMatchObject({ kind: "timeout" })
      expect(calls).toHaveLength(0)
   })

   it("the caller's abort rejects with kind abort, before and during the request", async () => {
      const pre = new AbortController()
      pre.abort()
      const e1 = await apiGet("/api/list", [], { signal: pre.signal }).catch((x: unknown) => x)
      expect(isAbort(e1)).toBe(true)
      expect(calls).toHaveLength(0)

      answer = (_u, init) => hung(init)
      const ctrl = new AbortController()
      const p = apiGet("/api/list", [], { signal: ctrl.signal }).catch((x: unknown) => x)
      ctrl.abort()
      expect(isAbort(await p)).toBe(true)
   })
})

// apiStream: the feed card's POST /api/fetch?id= (admin-integration design
// §3.2). The timer covers the headers only — the stream is unbounded and the
// caller's signal is what ends it — and the answer is classified like send()'s.
describe("apiStream", () => {
   const sse = (text: string, status = 200, headers: Record<string, string> = {}): Response =>
      new Response(text, { status, headers: { "Content-Type": "text/event-stream", ...headers } })

   it("POSTs with no body, asks for text/event-stream, and resolves with the body stream", async () => {
      answer = async () => sse("event: done\ndata: {}\n\n")
      const stream = await apiStream("/api/fetch", [["id", "5"]])
      expect(calls[0].url).toBe("/api/fetch?id=5&i=inst")
      expect(calls[0].init.method).toBe("POST")
      expect(calls[0].init.body).toBeUndefined()
      expect(calls[0].init.credentials).toBe("same-origin")
      expect(calls[0].init.headers).toEqual({ Accept: "text/event-stream" })
      expect(stream).toBeInstanceOf(ReadableStream)
      expect(await new Response(stream).text()).toBe("event: done\ndata: {}\n\n")
   })

   it("a charset parameter on the event-stream type is still a stream", async () => {
      answer = async () => sse("", 200, { "Content-Type": "text/event-stream; charset=utf-8" })
      await expect(apiStream("/api/fetch")).resolves.toBeInstanceOf(ReadableStream)
   })

   it("a redirected answer is session-expired and raises the prompt", async () => {
      answer = async () => {
         const r = sse("")
         Object.defineProperty(r, "redirected", { value: true })
         return r
      }
      const e = await apiStream("/api/fetch", [["id", "5"]]).catch((x: unknown) => x)
      expect(e).toMatchObject({ kind: "session" })
      expect(model.sessionExpired()).toBe(true)
   })

   it("a 401 is session-expired", async () => {
      answer = async () => json(401, { error: "unauthorized" })
      const e = await apiStream("/api/fetch").catch((x: unknown) => x)
      expect(e).toMatchObject({ kind: "session", status: 401 })
      expect(model.sessionExpired()).toBe(true)
   })

   it("a 2xx that is not an event stream (the auth proxy's login page) is session-expired", async () => {
      answer = async () => new Response("<html>login</html>", { status: 200, headers: { "Content-Type": "text/html" } })
      const e = await apiStream("/api/fetch").catch((x: unknown) => x)
      expect(e).toMatchObject({ kind: "session", status: 200 })
      expect(model.sessionExpired()).toBe(true)
   })

   it("any other non-2xx is an http error whose message is the unwrapped {error}", async () => {
      answer = async () => json(409, { error: "store locked" })
      const e = await apiStream("/api/fetch", [["id", "5"]]).catch((x: unknown) => x)
      expect(e).toBeInstanceOf(ApiError)
      expect(e).toMatchObject({ kind: "http", status: 409, error: "store locked", message: "store locked" })
      expect(model.sessionExpired()).toBe(false)
   })

   it("a non-JSON error body is the message as text", async () => {
      answer = async () => new Response("forbidden\n", { status: 403, headers: { "Content-Type": "text/plain" } })
      const e = await apiStream("/api/fetch").catch((x: unknown) => x)
      expect(e).toMatchObject({ kind: "http", status: 403, message: "forbidden" })
      expect((e as ApiError).error).toBeUndefined()
   })

   it("a rejected fetch is a network error", async () => {
      answer = async () => {
         throw new TypeError("Failed to fetch")
      }
      await expect(apiStream("/api/fetch")).rejects.toMatchObject({ kind: "network", status: 0 })
   })

   it("times out when the headers never arrive, but not while the stream runs", async () => {
      vi.useFakeTimers()
      answer = (_u, init) => hung(init)
      const s = settled(apiStream("/api/fetch"))
      await vi.advanceTimersByTimeAsync(API_TIMEOUT_MS)
      expect(s.error()).toMatchObject({ kind: "timeout" })

      // Headers at once, a body that stays open: no timer ends it.
      let ctl!: ReadableStreamDefaultController<Uint8Array>
      answer = async () =>
         new Response(
            new ReadableStream<Uint8Array>({
               start(c) {
                  ctl = c
               },
            }),
            { status: 200, headers: { "Content-Type": "text/event-stream" } },
         )
      const stream = await apiStream("/api/fetch")
      const reader = stream.getReader()
      await vi.advanceTimersByTimeAsync(API_TIMEOUT_MS * 3)
      ctl.enqueue(new TextEncoder().encode("x"))
      const { value, done } = await reader.read()
      expect(done).toBe(false)
      expect(new TextDecoder().decode(value)).toBe("x")
   })

   it("the caller's signal aborts before the headers and, later, the stream itself", async () => {
      const pre = new AbortController()
      pre.abort()
      const e1 = await apiStream("/api/fetch", [], { signal: pre.signal }).catch((x: unknown) => x)
      expect(isAbort(e1)).toBe(true)
      expect(calls).toHaveLength(0)

      answer = (_u, init) => hung(init)
      const ctrl = new AbortController()
      const p = apiStream("/api/fetch", [], { signal: ctrl.signal }).catch((x: unknown) => x)
      ctrl.abort()
      expect(isAbort(await p)).toBe(true)

      // After the headers: the fetch's own signal is what the caller's abort
      // reaches, so the body read fails once the caller aborts.
      answer = async (_u, init) => stalledBody(init.signal)
      const live = new AbortController()
      // stalledBody labels itself JSON; relabel for the stream check.
      answer = async (_u, init) => {
         const r = stalledBody(init.signal)
         return new Response(r.body, { status: 200, headers: { "Content-Type": "text/event-stream" } })
      }
      const stream = await apiStream("/api/fetch", [], { signal: live.signal })
      const reading = stream.getReader().read()
      live.abort()
      await expect(reading).rejects.toBeDefined()
   })
})

// apiRequest: the management dialogs' transport (admin-integration design
// §4.2). Any method, an optional raw body under the
// caller's content type, no `i` unless the caller names one (the management
// routes are instance-free) — and send()'s classification, so a redirect or a
// 401 during a save raises the session prompt from this module, nowhere else.
describe("apiRequest", () => {
   it("sends a raw body under its contentType and no `i`", async () => {
      answer = async () => json(200, { feeds: [] })
      const r = await apiRequest<{ feeds: unknown[] }>("POST", "/api/import?dry_run=1", "<opml/>", {
         contentType: "text/xml",
      })
      expect(r).toEqual({ status: 200, etag: null, body: { feeds: [] } })
      expect(calls[0].url).toBe("/api/import?dry_run=1")
      expect(calls[0].init.method).toBe("POST")
      expect(calls[0].init.headers).toEqual({ "Content-Type": "text/xml" })
      expect(calls[0].init.body).toBe("<opml/>")
      expect(calls[0].init.credentials).toBe("same-origin")
   })

   it("PUT sends JSON under application/json", async () => {
      await apiRequest("PUT", "/api/feeds/0", { title: "Zero" })
      expect(calls[0].url).toBe("/api/feeds/0")
      expect(calls[0].init.method).toBe("PUT")
      expect(calls[0].init.headers).toEqual({ "Content-Type": "application/json" })
      expect(calls[0].init.body).toBe('{"title":"Zero"}')
   })

   it("DELETE and GET send no body and no Content-Type; `i` only when named", async () => {
      await apiRequest("DELETE", "/api/feeds/0")
      expect(calls[0].init.method).toBe("DELETE")
      expect(calls[0].init.headers).toEqual({})
      expect(calls[0].init.body).toBeUndefined()
      await apiRequest("GET", "/api/overview", undefined, { i: "other" })
      expect(calls[1].url).toBe("/api/overview?i=other")
   })

   it("classifies a 401 as session", async () => {
      answer = async () => json(401, { error: "unauthorized" })
      const e = await apiRequest("PUT", "/api/feeds/3", { title: "x" }).catch((x: unknown) => x)
      expect(e).toMatchObject({ kind: "session", status: 401 })
      expect(model.sessionExpired()).toBe(true)
   })

   it("classifies a redirect and a non-JSON 2xx as session, and any other non-2xx as http with its error", async () => {
      answer = async () => {
         const r = json(200, {})
         Object.defineProperty(r, "redirected", { value: true })
         return r
      }
      await expect(apiRequest("POST", "/api/feeds", {})).rejects.toMatchObject({ kind: "session" })
      expect(model.sessionExpired()).toBe(true)
      model.sessionExpired.set(false)
      answer = async () => new Response("<html>login</html>", { status: 200, headers: { "Content-Type": "text/html" } })
      await expect(apiRequest("GET", "/api/overview")).rejects.toMatchObject({ kind: "session", status: 200 })
      expect(model.sessionExpired()).toBe(true)
      model.sessionExpired.set(false)
      answer = async () => json(409, { error: "store busy" })
      await expect(apiRequest("DELETE", "/api/feeds/0")).rejects.toMatchObject({
         kind: "http",
         status: 409,
         error: "store busy",
      })
      expect(model.sessionExpired()).toBe(false)
   })

   // The Configuration dialog's 400 carries every error with its line, and its
   // 409 the new change list (D204): a non-2xx JSON body rides the
   // error whole, beside the {error} it is named by.
   it("keeps a non-2xx JSON body whole on the error; a non-JSON one leaves it undefined", async () => {
      const body = { error: "line 4: bad", errors: [{ line: 4, message: "bad" }] }
      answer = async () => json(400, body)
      const e = await apiRequest("POST", "/api/config/plan", {}).catch((x: unknown) => x)
      expect(e).toMatchObject({ kind: "http", status: 400, error: "line 4: bad", body })
      answer = async () => new Response("forbidden", { status: 403, headers: { "Content-Type": "text/plain" } })
      const t = await apiRequest("POST", "/api/config/plan", {}).catch((x: unknown) => x)
      expect((t as ApiError).body).toBeUndefined()
   })
})
