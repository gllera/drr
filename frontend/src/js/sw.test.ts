// @vitest-environment node
// sw.ts over a fake worker scope: an in-memory Cache API, a scripted network and
// hand-dispatched events. sw-policy.test.ts pins the rules; this suite pins the
// wiring — which strategy each route takes, what reaches which cache, and when a
// prune runs (step-5 design §10.2). The browser proves the rest in 5k.5.
import { readFileSync } from "node:fs"
import { dirname, join } from "node:path"
import { fileURLToPath } from "node:url"
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest"

import { articleUrl } from "./api-url"

const ORIGIN = "https://drr.example"
const abs = (path: string): string => new URL(path, ORIGIN).href

function keyOf(key: RequestInfo | URL): string {
   return typeof key === "string" ? abs(key) : key instanceof URL ? key.href : key.url
}

// One cache: entries in stored order, a re-put moves an entry to the end (the
// Cache API's put replaces, then appends). A URL in `putFails` fails its next
// put, as a full quota does.
class FakeCache {
   readonly entries = new Map<string, { body: ArrayBuffer; init: ResponseInit }>()
   async match(key: RequestInfo | URL): Promise<Response | undefined> {
      const e = this.entries.get(keyOf(key))
      return e && new Response(e.body.slice(0), e.init)
   }
   async put(key: RequestInfo | URL, res: Response): Promise<void> {
      if (putFails.delete(keyOf(key))) throw new DOMException("quota exceeded", "QuotaExceededError")
      const body = await res.arrayBuffer()
      this.entries.delete(keyOf(key))
      this.entries.set(keyOf(key), { body, init: { status: res.status, headers: [...res.headers] } })
   }
   async delete(key: RequestInfo | URL): Promise<boolean> {
      return this.entries.delete(keyOf(key))
   }
   async keys(): Promise<Request[]> {
      return [...this.entries.keys()].map((url) => new Request(url))
   }
}

// `broken` is a CacheStorage that will not open: corrupt storage, some private modes.
class FakeCacheStorage {
   readonly caches = new Map<string, FakeCache>()
   broken = false
   async open(name: string): Promise<FakeCache> {
      if (this.broken) throw new DOMException("the operation is insecure", "SecurityError")
      const cache = this.caches.get(name) ?? new FakeCache()
      this.caches.set(name, cache)
      return cache
   }
   async delete(name: string): Promise<boolean> {
      return this.caches.delete(name)
   }
   async keys(): Promise<string[]> {
      return [...this.caches.keys()]
   }
   names(): string[] {
      return [...this.caches.keys()]
   }
   urls(name: string): string[] {
      return [...(this.caches.get(name)?.entries.keys() ?? [])]
   }
}

type Listener = (event: unknown) => void
let listeners: Map<string, Listener>
let pending: Promise<unknown>[]
let storage: FakeCacheStorage
let online: boolean
let routes: Map<string, () => Response | Promise<Response>> // a Promise holds the answer back
let log: string[]
let aborted: string[] // requests an AbortSignal cut short
let putFails: Set<string>
const preload = { enable: vi.fn(async () => {}) }
const clients = { claim: vi.fn(async () => {}) }
const skipWaiting = vi.fn(async () => {})

// fetch: an aborted signal fails the request before it leaves, and an abort
// while it waits fails it at once, as the browser's fetch does.
async function network(input: RequestInfo | URL, init?: RequestInit): Promise<Response> {
   const req = input instanceof Request ? input : new Request(keyOf(input))
   const signal = init?.signal
   signal?.throwIfAborted()
   const url = new URL(req.url)
   const where = url.pathname + url.search
   log.push(req.headers.has("If-None-Match") ? `${where} (conditional)` : where)
   if (!online) throw new TypeError("Failed to fetch")
   const answer = routes.get(where)
   const res = answer ? answer() : new Response("not found", { status: 404 })
   if (!signal) return res
   return new Promise<Response>((resolve, reject) => {
      signal.addEventListener("abort", () => {
         aborted.push(where)
         reject(signal.reason)
      })
      Promise.resolve(res).then(resolve, reject)
   })
}

// A worker start: a fresh module over the same caches, as after the browser
// stopped the worker.
async function startWorker(): Promise<void> {
   listeners = new Map()
   vi.resetModules()
   vi.stubGlobal("self", {
      location: new URL(abs("/sw.0123abcd.js")),
      registration: { scope: abs("/"), navigationPreload: preload },
      clients,
      skipWaiting,
      addEventListener: (type: string, fn: Listener) => listeners.set(type, fn),
   })
   await import("../sw")
}

async function settle(): Promise<void> {
   while (pending.length > 0) await Promise.allSettled(pending.splice(0))
}

// Turns of the event loop, for work nothing awaits: a Response body resolves
// across turns, not only in microtasks.
async function ticks(n: number): Promise<void> {
   for (let k = 0; k < n; k++) await new Promise((resolve) => setTimeout(resolve, 0))
}

async function until(cond: () => boolean): Promise<void> {
   for (let k = 0; k < 200 && !cond(); k++) await ticks(1)
   expect(cond()).toBe(true)
}

function dispatch(type: string, event: object): void {
   const fn = listeners.get(type)
   if (!fn) throw new Error(`no ${type} listener`)
   fn({ ...event, waitUntil: (p: Promise<unknown>) => pending.push(p) })
}

interface Outcome {
   handled: boolean
   res?: Response
   err?: unknown
}

// The page's answer only: the work the event keeps alive may still be running.
async function respond(req: Request, preloaded?: Response): Promise<Outcome> {
   const box: { p?: Promise<Response> } = {}
   dispatch("fetch", {
      request: req,
      preloadResponse: Promise.resolve(preloaded),
      respondWith: (p: Response | Promise<Response>) => (box.p = Promise.resolve(p)),
   })
   const out: Outcome = { handled: box.p !== undefined }
   if (box.p)
      await box.p.then(
         (res) => (out.res = res),
         (err: unknown) => (out.err = err),
      )
   return out
}

// The answer, once everything the event kept alive has finished.
async function request(req: Request, preloaded?: Response): Promise<Outcome> {
   const out = await respond(req, preloaded)
   await settle()
   return out
}

// An answer the test releases by hand.
function held(answer: () => Response): { route: () => Promise<Response>; release: () => void } {
   let release = (): void => {}
   const gate = new Promise<void>((resolve) => (release = resolve))
   return { route: () => gate.then(answer), release: () => release() }
}

const get = (path: string, headers?: Record<string, string>): Request => new Request(abs(path), { headers })
function navigation(path: string): Request {
   const req = new Request(abs(path))
   Object.defineProperty(req, "mode", { value: "navigate" })
   return req
}
const json = (body: unknown, status = 200): Response =>
   new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } })
const jsonCC = (body: unknown, cacheControl: string): Response =>
   new Response(JSON.stringify(body), {
      headers: { "Content-Type": "application/json", "Cache-Control": cacheControl },
   })
const html = (text: string): Response => new Response(text, { headers: { "Content-Type": "text/html" } })
function redirected(res: Response): Response {
   Object.defineProperty(res, "redirected", { value: true })
   return res
}
const state = (instance: string, saved: number[] = []) => ({
   v: 1,
   instance,
   gen: 1,
   rgen: 1,
   fetched_at: 0,
   last_id: 9,
   feeds: {},
   saved,
   watch: {},
})
const INM = { "If-None-Match": '"A.1.1.0"' }

beforeEach(async () => {
   pending = []
   storage = new FakeCacheStorage()
   online = true
   routes = new Map()
   log = []
   aborted = []
   putFails = new Set()
   vi.clearAllMocks()
   vi.stubGlobal("caches", storage)
   vi.stubGlobal("fetch", network)
   await startWorker()
})

afterEach(() => {
   vi.unstubAllGlobals()
})

describe("sw.ts", () => {
   it("imports only the cache helpers and the policy", () => {
      const src = readFileSync(join(dirname(fileURLToPath(import.meta.url)), "..", "sw.ts"), "utf8")
      expect([...src.matchAll(/^import\b[^"]*"([^"]+)"/gm)].map((m) => m[1]).sort()).toEqual([
         "./js/cache",
         "./js/sw-policy",
      ])
   })
})

describe("install and activate", () => {
   it("activates at once, drops every cache but the buckets and the articles caches, preloads and claims", async () => {
      dispatch("install", {})
      expect(skipWaiting).toHaveBeenCalledTimes(1)
      for (const name of ["srr-packs-v4", "drr-shell-v1", "srr-meta-v1", "drr-articles-A", "drr-pinned-v1"])
         await storage.open(name)
      dispatch("activate", {})
      await settle()
      expect(storage.names()).toEqual(["drr-shell-v1", "drr-articles-A", "drr-pinned-v1"])
      expect(preload.enable).toHaveBeenCalledTimes(1)
      expect(clients.claim).toHaveBeenCalledTimes(1)
   })
})

describe("GET /api/state", () => {
   it("is network-first; offline, the cached copy answers only an unconditional request", async () => {
      routes.set("/api/state", () => json(state("A")))
      expect((await request(get("/api/state"))).res?.status).toBe(200)
      expect(storage.urls("drr-api-v1")).toEqual([abs("/api/state")])
      online = false
      expect(await (await request(get("/api/state"))).res?.json()).toMatchObject({ instance: "A" })
      const poll = await request(get("/api/state", INM))
      expect(poll.handled).toBe(true)
      expect(poll.err).toBeInstanceOf(TypeError) // a failed poll gets the network error (spec §5.4)
   })

   it("passes a conditional poll's 304 through unstored, and stores its 200", async () => {
      routes.set("/api/state", () => new Response(null, { status: 304 }))
      expect((await request(get("/api/state", INM))).res?.status).toBe(304)
      expect(storage.urls("drr-api-v1")).toEqual([])
      routes.set("/api/state", () => json(state("A")))
      await request(get("/api/state", INM))
      expect(storage.urls("drr-api-v1")).toEqual([abs("/api/state")])
      expect(log).toEqual(["/api/state (conditional)", "/api/state (conditional)"])
   })

   it("never stores a login page, an error or a body that is not a state, and prunes nothing on one", async () => {
      const listX = abs("/api/list?lane=all&unread=0&at=newest&limit=100&i=X")
      await storage.open("drr-articles-X")
      await (await storage.open("drr-api-v1")).put(listX, json({}))
      for (const answer of [
         () => redirected(json(state("A"))),
         () => html("<form>sign in</form>"),
         () => json({ error: "busy" }, 503),
         () => json({ hello: "world" }),
      ]) {
         routes.set("/api/state", answer)
         expect((await request(get("/api/state"))).handled).toBe(true)
      }
      expect(storage.urls("drr-api-v1")).toEqual([listX]) // no state, and another instance's list kept
      expect(storage.names()).toContain("drr-articles-X")
   })
})

describe("GET /api/list", () => {
   const url = "/api/list?lane=all&unread=0&at=newest&limit=100&i=A"
   const page = { gen: 1, rgen: 1, cards: [], at: null, more_older: false, more_newer: false, newer_unread: 0 }

   it("is network-first under its exact URL; offline, only that URL answers", async () => {
      routes.set(url, () => json(page))
      await request(get(url))
      expect(storage.urls("drr-api-v1")).toEqual([abs(url)])
      online = false
      expect(await (await request(get(url))).res?.json()).toEqual(page)
      expect((await request(get(url.replace("newest", "oldest")))).err).toBeInstanceOf(TypeError)
   })

   it("returns a login page, a redirect, a 409 or a 503 as it is, never the cached copy, and stores none", async () => {
      routes.set(url, () => json(page))
      await request(get(url))
      const answers = [
         () => html("sign in"),
         () => redirected(json({ login: true })),
         () => json({ error: "busy" }, 409),
         () => json({ error: "down" }, 503),
      ]
      for (const answer of answers) {
         routes.set(url, answer)
         const res = (await request(get(url))).res
         const want = answer()
         expect(res?.status).toBe(want.status)
         expect(await res?.text()).toBe(await want.text())
      }
      expect(storage.urls("drr-api-v1")).toEqual([abs(url)])
      expect(await (await (await storage.open("drr-api-v1")).match(abs(url)))?.json()).toEqual(page)
   })
})

describe("GET /api/article/<id>", () => {
   const body = { f: 0, a: 1, t: "zero", c: "<p>0</p>" }

   it("is cache-first in drr-articles-<i> for the cached state's instance, id 0 included", async () => {
      routes.set("/api/state", () => json(state("A")))
      routes.set(articleUrl(0, "A"), () => json(body))
      await request(get("/api/state"))
      await request(get(articleUrl(0, "A")))
      expect(storage.urls("drr-articles-A")).toEqual([abs(articleUrl(0, "A"))])
      log = []
      expect(await (await request(get(articleUrl(0, "A")))).res?.json()).toEqual(body)
      expect(log).toEqual([]) // no request: the cached body answered
   })

   it("does not keep a body served no-cache (its summary is queued), and keeps it once immutable (D158)", async () => {
      let cc = "private, no-cache"
      routes.set("/api/state", () => json(state("A")))
      routes.set(articleUrl(0, "A"), () => jsonCC(body, cc))
      await request(get("/api/state"))
      await request(get(articleUrl(0, "A")))
      expect(storage.urls("drr-articles-A")).toEqual([])
      log = []
      await request(get(articleUrl(0, "A")))
      expect(log).toEqual([articleUrl(0, "A")]) // the second request went to the network
      cc = "private, max-age=31536000, immutable"
      await request(get(articleUrl(0, "A")))
      expect(storage.urls("drr-articles-A")).toEqual([abs(articleUrl(0, "A"))])
   })

   it("reads the instance back from the cached state after a worker restart", async () => {
      routes.set("/api/state", () => json(state("A")))
      routes.set(articleUrl(0, "A"), () => json(body))
      await request(get("/api/state"))
      await request(get(articleUrl(0, "A")))
      await startWorker()
      online = false
      expect(await (await request(get(articleUrl(0, "A")))).res?.json()).toEqual(body)
   })

   it("passes another instance's article, or one with no known instance, through unstored", async () => {
      routes.set(articleUrl(1, "A"), () => json(body))
      expect((await request(get(articleUrl(1, "A")))).res?.status).toBe(200) // no state cached yet
      routes.set("/api/state", () => json(state("B")))
      await request(get("/api/state"))
      expect((await request(get(articleUrl(1, "A")))).res?.status).toBe(200)
      expect(storage.names().filter((n) => n.startsWith("drr-articles-"))).toEqual(["drr-articles-B"])
      expect(storage.urls("drr-articles-B")).toEqual([])
      online = false
      expect((await request(get(articleUrl(1, "A")))).err).toBeInstanceOf(TypeError)
   })

   it("follows each new state's instance: after A then B, A's articles pass through", async () => {
      routes.set(articleUrl(1, "A"), () => json(body))
      routes.set(articleUrl(2, "A"), () => json(body))
      routes.set("/api/state", () => json(state("A")))
      await request(get("/api/state"))
      await request(get(articleUrl(1, "A")))
      expect(storage.urls("drr-articles-A")).toEqual([abs(articleUrl(1, "A"))])
      routes.set("/api/state", () => json(state("B")))
      await request(get("/api/state"))
      await request(get(articleUrl(2, "A")))
      expect(storage.names()).not.toContain("drr-articles-A") // the prune dropped it, and nothing reopened it
   })

   it("never stores a login page, a redirect, a 410 or a 404", async () => {
      routes.set("/api/state", () => json(state("A")))
      routes.set(articleUrl(5, "A"), () => json({ error: "gone" }, 410))
      routes.set(articleUrl(7, "A"), () => html("<form>sign in</form>")) // a login page served without a redirect
      routes.set(articleUrl(8, "A"), () => redirected(json(body)))
      await request(get("/api/state"))
      expect((await request(get(articleUrl(5, "A")))).res?.status).toBe(410)
      expect((await request(get(articleUrl(6, "A")))).res?.status).toBe(404)
      expect(await (await request(get(articleUrl(7, "A")))).res?.text()).toBe("<form>sign in</form>")
      expect((await request(get(articleUrl(8, "A")))).res?.redirected).toBe(true)
      expect(storage.urls("drr-articles-A")).toEqual([])
   })

   it("reopens a pruned articles cache instead of writing through the deleted one", async () => {
      routes.set(articleUrl(0, "A"), () => json(body))
      for (const instance of ["A", "B", "A"]) {
         routes.set("/api/state", () => json(state(instance)))
         await request(get("/api/state"))
         await request(get(articleUrl(0, "A")))
      }
      expect(storage.urls("drr-articles-A")).toEqual([abs(articleUrl(0, "A"))])
   })
})

describe("a state 200 prunes, and nothing else does", () => {
   it("drops other instances' articles caches and lists, then pre-caches the ★ Saved bodies the page will ask for", async () => {
      await (await storage.open("drr-articles-A")).put(abs(articleUrl(3, "A")), json({}))
      const listA = "/api/list?lane=saved&i=A"
      const listB = "/api/list?lane=saved&i=B"
      const api = await storage.open("drr-api-v1")
      await api.put(abs(listA), json({}))
      await api.put(abs(listB), json({}))
      await (await storage.open("drr-articles-B")).put(abs(articleUrl(0, "B")), json({ c: "zero" }))
      routes.set("/api/state", () => json(state("B", [0, 7, 8, 9])))
      routes.set(articleUrl(7, "B"), () => json({ c: "seven" }))
      routes.set(articleUrl(8, "B"), () => json({ error: "gone" }, 410))
      routes.set(articleUrl(9, "B"), () => html("<form>sign in</form>")) // a login page served without a redirect
      await request(get("/api/state"))
      expect(storage.names()).not.toContain("drr-articles-A")
      expect(storage.urls("drr-api-v1")).toEqual([abs(listB), abs("/api/state")])
      expect(storage.urls("drr-articles-B")).toEqual([abs(articleUrl(0, "B")), abs(articleUrl(7, "B"))])
      // 0 was stored already; 8 is gone and 9 a login page, so neither is kept.
      expect(log).toEqual(["/api/state", articleUrl(7, "B"), articleUrl(8, "B"), articleUrl(9, "B")])
      online = false
      expect(await (await request(get(articleUrl(7, "B")))).res?.json()).toEqual({ c: "seven" })
   })

   it("pre-caches no ★ Saved body served no-cache (D158)", async () => {
      routes.set("/api/state", () => json(state("A", [4, 5])))
      routes.set(articleUrl(4, "A"), () => jsonCC({ c: "four" }, "private, no-cache"))
      routes.set(articleUrl(5, "A"), () => jsonCC({ c: "five" }, "private, max-age=31536000, immutable"))
      await request(get("/api/state"))
      expect(storage.urls("drr-articles-A")).toEqual([abs(articleUrl(5, "A"))])
   })

   it("applies the three bounds: 2,000 articles plus ★ Saved, 200 lists, 500 assets", async () => {
      const articles = await storage.open("drr-articles-A")
      for (let id = 0; id < 2002; id++) await articles.put(abs(articleUrl(id, "A")), json({}))
      const api = await storage.open("drr-api-v1")
      for (let n = 0; n < 201; n++)
         await api.put(abs(`/api/list?lane=all&unread=0&before=${n}&limit=100&i=A`), json({}))
      const assets = await storage.open("drr-assets-v1")
      for (let n = 0; n < 501; n++) await assets.put(abs(`/assets/ab/${n.toString(16).padStart(16, "0")}`), json({}))
      routes.set("/api/state", () => json(state("A", [0])))
      await request(get("/api/state"))
      const kept = storage.urls("drr-articles-A")
      expect(kept).toHaveLength(2001)
      expect(kept[0]).toBe(abs(articleUrl(0, "A"))) // ★ Saved: exempt
      expect(kept[1]).toBe(abs(articleUrl(2, "A"))) // 1 was the oldest unsaved
      expect(storage.urls("drr-api-v1").filter((u) => u.includes("/api/list"))).toHaveLength(200)
      expect(storage.urls("drr-api-v1")).not.toContain(abs("/api/list?lane=all&unread=0&before=0&limit=100&i=A"))
      expect(storage.urls("drr-assets-v1")).toHaveLength(500)
      expect(storage.urls("drr-assets-v1")).not.toContain(abs("/assets/ab/0000000000000000"))
   })

   it("prunes nothing on an offline state, a 304 or an error, and returns each as it came", async () => {
      await storage.open("drr-articles-A")
      await (await storage.open("drr-api-v1")).put(abs("/api/state"), json(state("B")))
      online = false
      expect(await (await request(get("/api/state"))).res?.json()).toMatchObject({ instance: "B" }) // the cached copy
      online = true
      routes.set("/api/state", () => new Response(null, { status: 304 }))
      expect((await request(get("/api/state", INM))).res?.status).toBe(304)
      routes.set("/api/state", () => json({ error: "x" }, 503))
      expect((await request(get("/api/state"))).res?.status).toBe(503) // not the cached copy
      expect(storage.names()).toContain("drr-articles-A")
   })

   it("adopts one state at a time; the next aborts the last one's ★ Saved pre-cache instead of waiting", async () => {
      const seven = held(() => json({ c: "seven" }))
      routes.set(articleUrl(7, "A"), seven.route)
      routes.set(articleUrl(9, "B"), () => json({ c: "nine" }))
      routes.set("/api/state", () => json(state("A", [7])))
      await respond(get("/api/state"))
      await until(() => log.includes(articleUrl(7, "A"))) // A's pre-cache waits on a stalled fetch
      const orphan = storage.caches.get("drr-articles-A")
      routes.set("/api/state", () => json(state("B", [9])))
      expect((await respond(get("/api/state"))).res?.status).toBe(200)
      await until(() => storage.urls("drr-articles-B").length === 1) // B is adopted while 7 still stalls
      expect(aborted).toEqual([articleUrl(7, "A")])
      expect(storage.names().filter((n) => n.startsWith("drr-articles-"))).toEqual(["drr-articles-B"])
      seven.release()
      await settle()
      expect(orphan?.entries.size).toBe(0) // nothing was written into the cache B's prune dropped
      expect(storage.names().filter((n) => n.startsWith("drr-articles-"))).toEqual(["drr-articles-B"])
      expect(log).toEqual(["/api/state", articleUrl(7, "A"), "/api/state", articleUrl(9, "B")])
   })

   it("adopts the next state after one whose adoption failed", async () => {
      putFails.add(abs("/api/state")) // the quota refuses the first state
      routes.set("/api/state", () => json(state("A")))
      expect((await request(get("/api/state"))).res?.status).toBe(200)
      expect(storage.urls("drr-api-v1")).toEqual([])
      routes.set("/api/state", () => json(state("B")))
      await request(get("/api/state"))
      const cached = await (await storage.open("drr-api-v1")).match(abs("/api/state"))
      expect(await cached?.json()).toMatchObject({ instance: "B" })
   })

   it("pre-caches every other ★ Saved body when one fetch fails", async () => {
      const saved = [1, 2, 3, 4, 5, 6, 7, 8] // more than the pool's six lanes
      routes.set("/api/state", () => json(state("A", saved)))
      routes.set(articleUrl(1, "A"), () => {
         throw new TypeError("Failed to fetch")
      })
      for (const id of saved.slice(1)) routes.set(articleUrl(id, "A"), () => json({ id }))
      await request(get("/api/state"))
      expect(storage.urls("drr-articles-A").sort()).toEqual(saved.slice(1).map((id) => abs(articleUrl(id, "A"))))
   })

   it("adopts a state only if it was asked for after the last one adopted", async () => {
      const slowA = held(() => json(state("A")))
      routes.set("/api/state", slowA.route)
      const tab1 = respond(get("/api/state")) // asked first, answered last
      await until(() => log.length === 1)
      routes.set("/api/state", () => json(state("B")))
      await request(get("/api/state")) // another tab's poll
      slowA.release()
      expect(await (await tab1).res?.json()).toMatchObject({ instance: "A" }) // its page still gets the answer
      await settle()
      expect(storage.names().filter((n) => n.startsWith("drr-articles-"))).toEqual(["drr-articles-B"])
      const cached = await (await storage.open("drr-api-v1")).match(abs("/api/state"))
      expect(await cached?.json()).toMatchObject({ instance: "B" })
   })
})

describe("the shell", () => {
   it("takes the preloaded navigation, stores it under / whatever its URL, and answers any shell navigation offline", async () => {
      await request(navigation("/"), html("<!doctype html>shell 1"))
      expect(log).toEqual([]) // the preload answered
      expect(storage.urls("drr-shell-v1")).toEqual([abs("/")])
      online = false
      expect(await (await request(navigation("/index.html"))).res?.text()).toBe("<!doctype html>shell 1")
      online = true
      routes.set("/index.html", () => html("<!doctype html>shell 2"))
      await request(navigation("/index.html"))
      expect(storage.urls("drr-shell-v1")).toEqual([abs("/")]) // one key: the newer copy replaced the older
      online = false
      expect(await (await request(navigation("/?utm=x"))).res?.text()).toBe("<!doctype html>shell 2")
   })

   it("never stores a login page the navigation was redirected to", async () => {
      await request(navigation("/"), redirected(html("sign in")))
      routes.set("/", () => redirected(html("sign in")))
      await request(navigation("/"))
      expect(storage.urls("drr-shell-v1")).toEqual([])
   })

   it("leaves every other navigation to the browser", async () => {
      expect((await request(navigation("/other.html"))).handled).toBe(false)
      expect((await request(navigation("/api/export"))).handled).toBe(false)
   })

   it("serves the content-hashed bundles cache-first", async () => {
      routes.set("/frontend.0123abcd.js", () => new Response("js"))
      await request(get("/frontend.0123abcd.js"))
      online = false
      expect(await (await request(get("/frontend.0123abcd.js"))).res?.text()).toBe("js")
   })
})

describe("assets", () => {
   const a = "/assets/aa/0123456789abcdef.png"
   const b = "/assets/bb/0123456789abcdef.png"

   it("are cache-first, and a hit moves to the end once per worker lifetime", async () => {
      routes.set(a, () => new Response("A"))
      routes.set(b, () => new Response("B"))
      await request(get(a))
      await request(get(b))
      expect(storage.urls("drr-assets-v1")).toEqual([abs(a), abs(b)])
      await request(get(a))
      expect(storage.urls("drr-assets-v1")).toEqual([abs(b), abs(a)])
      await request(get(b))
      await request(get(a)) // a second hit: not re-stored
      expect(storage.urls("drr-assets-v1")).toEqual([abs(a), abs(b)])
      expect(log).toEqual([a, b])
   })

   it("pins only this origin's asset keys, serves the pinned copy first, and unpins", async () => {
      const key = "assets/cc/0123456789abcdef.webp"
      const missing = "assets/dd/0123456789abcdef.webp" // answers 404: never stored
      routes.set("/" + key, () => new Response("pinned"))
      const names = [key, missing, "data/1.gz", "https://evil.example/" + key]
      dispatch("message", { data: { type: "pin", names, base: abs("/") } })
      await settle()
      expect(storage.urls("drr-pinned-v1")).toEqual([abs("/" + key)])
      expect(log).toEqual(["/" + key, "/" + missing])
      online = false
      expect(await (await request(get("/" + key))).res?.text()).toBe("pinned")
      dispatch("message", { data: { type: "unpin", names: [key], base: abs("/") } })
      dispatch("message", { data: { type: "mounts", roots: [] } }) // srr's multi-store message: ignored
      dispatch("message", { data: null })
      await settle()
      expect(storage.urls("drr-pinned-v1")).toEqual([])
   })

   it("pins every other key when one fetch fails", async () => {
      const keys = [1, 2, 3, 4, 5, 6, 7, 8].map((n) => `assets/ab/${n.toString(16).padStart(16, "0")}`)
      routes.set("/" + keys[0], () => {
         throw new TypeError("Failed to fetch")
      })
      for (const key of keys.slice(1)) routes.set("/" + key, () => new Response(key))
      dispatch("message", { data: { type: "pin", names: keys, base: abs("/") } })
      await settle()
      expect(storage.urls("drr-pinned-v1").sort()).toEqual(keys.slice(1).map((key) => abs("/" + key)))
   })
})

describe("what the worker never intercepts", () => {
   it("a POST, an /api/ route it does not own, and another origin", async () => {
      for (const req of [
         new Request(abs("/api/read?i=A"), { method: "POST", body: "{}" }),
         get("/api/overview"),
         get("/api/export"),
         new Request("https://cdn.example/assets/aa/0123456789abcdef.png"),
      ])
         expect((await request(req)).handled, req.url).toBe(false)
   })
})

describe("a CacheStorage that will not open", () => {
   it("is no cache: every route the worker owns still gets the network's answer", async () => {
      storage.broken = true
      const list = "/api/list?lane=all&unread=0&at=newest&limit=100&i=A"
      const asset = "/assets/aa/0123456789abcdef.png"
      for (const path of ["/api/state", list, articleUrl(0, "A"), asset, "/frontend.0123abcd.js", "/"])
         routes.set(path, () => (path === "/api/state" ? json(state("A")) : json({ path })))
      for (const req of [
         get("/api/state"),
         get(list),
         get(articleUrl(0, "A")),
         get(asset),
         get("/frontend.0123abcd.js"),
         navigation("/"),
      ])
         expect((await request(req)).res?.status, req.url).toBe(200)
      expect(storage.names()).toEqual([])
   })
})
