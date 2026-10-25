// @vitest-environment node
// No DOM: the policy is pure. Request, Response and Headers are Node's own.
import { describe, expect, it } from "vitest"

import { articleUrl } from "./api-url"
import {
   API,
   ARTICLES_KEEP,
   ARTICLES_PREFIX,
   articlesCache,
   articlesToEvict,
   ASSETS,
   ASSETS_KEEP,
   cacheableApi,
   cacheableArticle,
   cacheableShell,
   classify,
   LIST_KEEP,
   listsToEvict,
   lruToEvict,
   obsoleteCaches,
   PINNED,
   pinUrls,
   precacheUrls,
   SHELL,
   stateInfo,
} from "./sw-policy"

const ORIGIN = "https://drr.example"

interface ReqOpts {
   method?: string
   mode?: RequestMode
   headers?: Record<string, string>
}
const route = (path: string, o: ReqOpts = {}) =>
   classify(
      {
         method: o.method ?? "GET",
         mode: o.mode ?? "cors",
         url: new URL(path, ORIGIN).href,
         headers: new Headers(o.headers),
      },
      ORIGIN,
   )
const abs = (path: string): string => new URL(path, ORIGIN).href
const art = (id: number, i = "A"): string => abs(articleUrl(id, i))
const list = (query: string, i: string): string => abs(`/api/list?${query}&i=${i}`)

function res(status: number, type: string | null, redirected = false, cacheControl?: string): Response {
   const headers: Record<string, string> = type === null ? {} : { "Content-Type": type }
   if (cacheControl !== undefined) headers["Cache-Control"] = cacheControl
   const r = new Response(status === 204 || status === 304 ? null : "{}", { status, headers })
   if (redirected) Object.defineProperty(r, "redirected", { value: true })
   return r
}

describe("the buckets (RDR-25)", () => {
   it("names the four buckets, the per-instance articles cache and the bounds", () => {
      expect([SHELL, API, ASSETS, PINNED]).toEqual(["drr-shell-v1", "drr-api-v1", "drr-assets-v1", "drr-pinned-v1"])
      expect(ARTICLES_PREFIX).toBe("drr-articles-")
      expect(articlesCache("a1b2")).toBe("drr-articles-a1b2")
      expect([LIST_KEEP, ARTICLES_KEEP, ASSETS_KEEP]).toEqual([200, 2000, 500])
   })
})

describe("classify", () => {
   it("takes only the / and /index.html navigations; every other navigation passes", () => {
      expect(route("/", { mode: "navigate" })).toEqual({ kind: "navigate-shell" })
      expect(route("/index.html", { mode: "navigate" })).toEqual({ kind: "navigate-shell" })
      expect(route("/?utm=x", { mode: "navigate" })).toEqual({ kind: "navigate-shell" })
      expect(route("/other.html", { mode: "navigate" })).toEqual({ kind: "navigate-other" })
      expect(route("/api/export", { mode: "navigate" })).toEqual({ kind: "navigate-other" })
      expect(route("/api/state", { mode: "navigate" })).toEqual({ kind: "navigate-other" })
   })

   it("routes the state, conditional when it carries If-None-Match", () => {
      expect(route("/api/state")).toEqual({ kind: "state", conditional: false })
      expect(route("/api/state", { headers: { "If-None-Match": '"a.1.2.3"' } })).toEqual({
         kind: "state",
         conditional: true,
      })
   })

   it("routes every list by its path", () => {
      expect(route("/api/list?lane=all&unread=1&at=first_unread&limit=100&i=A")).toEqual({ kind: "list" })
      expect(route("/api/list?lane=saved&i=A")).toEqual({ kind: "list" })
      expect(route("/api/list?lane=search&q=con&i=A")).toEqual({ kind: "list" })
   })

   it("routes the page's article URL, id 0 included, and nothing else under /api/article", () => {
      expect(route(articleUrl(0, "A"))).toEqual({ kind: "article", id: 0, i: "A" })
      expect(route(articleUrl(2 ** 53 - 1, "a b/c"))).toEqual({ kind: "article", id: 2 ** 53 - 1, i: "a b/c" })
      for (const path of [
         "/api/article/5", // no i
         "/api/article/5?i=", // an empty i
         "/api/article/05?i=A", // not canonical decimal (D57)
         "/api/article/-1?i=A",
         "/api/article/1e3?i=A",
         "/api/article/9007199254740992?i=A", // 2^53: past the id range
         "/api/article/5?i=A&i=B",
         "/api/article/5?x=1&i=A", // a second parameter would be a second spelling
         "/api/article/5?i=%41", // "A" spelled another way: articleUrl spells it once
         "/api/article/5?i=a+b", // "a b", which articleUrl spells a%20b
         "/api/article/5?i=A&", // a trailing separator
         "/api/article/5?i=A#x", // a fragment
         "/api/article/5/x?i=A",
      ])
         expect(route(path), path).toEqual({ kind: "pass" })
   })

   it("passes every other /api/ route, every non-GET and every other origin", () => {
      expect(route("/api/overview")).toEqual({ kind: "pass" })
      expect(route("/api/export")).toEqual({ kind: "pass" })
      expect(route("/api/feeds/3?i=A")).toEqual({ kind: "pass" })
      expect(route("/api/frontend.019034b2.js")).toEqual({ kind: "pass" }) // never the shell grammar
      expect(route("/api/read?i=A", { method: "POST" })).toEqual({ kind: "pass" })
      expect(route("/api/state", { method: "HEAD" })).toEqual({ kind: "pass" })
      expect(route("https://cdn.example/assets/ab/0123456789abcdef.png")).toEqual({ kind: "pass" })
      expect(route("https://drr.example.evil.example/api/state")).toEqual({ kind: "pass" })
   })

   it("routes an asset only when the whole path is drr's /assets/ key", () => {
      expect(route("/assets/ab/0123456789abcdef.webp")).toEqual({ kind: "asset" })
      expect(route("/assets/AB/0123456789ABCDEF.PNG")).toEqual({ kind: "asset" })
      expect(route("/assets/ab/0123456789abcdef")).toEqual({ kind: "asset" })
      expect(route("/x/assets/ab/0123456789abcdef.png")).toEqual({ kind: "pass" })
      expect(route("/assets/x/assets/ab/0123456789abcdef.png")).toEqual({ kind: "pass" })
      expect(route("/assets/ab/0123.png")).toEqual({ kind: "pass" })
   })

   it("routes the content-hashed bundles to the shell, and nothing else", () => {
      expect(route("/frontend.019034b2.js")).toEqual({ kind: "shell" })
      expect(route("/admin.0a1b2c3d.css")).toEqual({ kind: "shell" })
      expect(route("/frontend.css")).toEqual({ kind: "pass" })
      expect(route("/manifest.webmanifest")).toEqual({ kind: "pass" })
      expect(route("/icon.0a1b2c3d.svg")).toEqual({ kind: "pass" })
   })
})

describe("an article body worth keeping (D158)", () => {
   it("keeps only an immutable answer, or one with no Cache-Control", () => {
      const json = "application/json"
      expect(cacheableArticle(res(200, json, false, "private, max-age=31536000, immutable"))).toBe(true)
      expect(cacheableArticle(res(200, json))).toBe(true)
      expect(cacheableArticle(res(200, json, false, "private, no-cache"))).toBe(false)
      expect(cacheableArticle(res(200, "text/html", false, "private, max-age=31536000, immutable"))).toBe(false)
      expect(cacheableArticle(res(200, null))).toBe(false)
      expect(cacheableArticle(res(410, json, false, "no-store"))).toBe(false)
   })
})

describe("what may be stored (spec §5.4: never a redirect, a non-JSON /api/* answer, a 304 or an error)", () => {
   it("keeps a shell or asset answer only when it is a plain 200", () => {
      expect(cacheableShell(res(200, "text/html"))).toBe(true)
      expect(cacheableShell(res(200, "text/html", true))).toBe(false) // the auth proxy's login page
      expect(cacheableShell(res(206, "video/mp4"))).toBe(false) // a Range answer: Cache.put refuses it
      for (const status of [204, 304, 404, 500])
         expect(cacheableShell(res(status, "text/html")), `${status}`).toBe(false)
   })

   it("keeps an API answer only when it is a plain JSON 200", () => {
      expect(cacheableApi(res(200, "application/json"))).toBe(true)
      expect(cacheableApi(res(200, "application/json; charset=utf-8"))).toBe(true)
      expect(cacheableApi(res(200, "Application/JSON"))).toBe(true)
      expect(cacheableApi(res(200, "text/html"))).toBe(false) // a login page served without a redirect
      expect(cacheableApi(res(200, "application/jsonp"))).toBe(false)
      expect(cacheableApi(res(200, null))).toBe(false)
      expect(cacheableApi(res(200, "application/json", true))).toBe(false)
      for (const status of [304, 404, 409, 410, 412, 503])
         expect(cacheableApi(res(status, "application/json")), `${status}`).toBe(false)
   })
})

describe("stateInfo", () => {
   it("reads the instance and the ★ Saved ids of a state body", () => {
      expect(stateInfo({ v: 1, instance: "A", gen: 3, rgen: 9, saved: [5, 0, 9] })).toEqual({
         instance: "A",
         saved: [5, 0, 9],
      })
      expect(stateInfo({ instance: "A", saved: [] })).toEqual({ instance: "A", saved: [] })
   })

   it("refuses a body that is not a state, and drops ids outside D57's grammar", () => {
      for (const body of [
         null,
         "A",
         3,
         [],
         {},
         { instance: "", saved: [] },
         { instance: 7, saved: [] },
         { instance: "A" },
      ])
         expect(stateInfo(body), JSON.stringify(body)).toBeNull()
      expect(stateInfo({ instance: "A", saved: null })).toBeNull()
      expect(stateInfo({ instance: "A", saved: [1, -1, 1.5, "2", 2 ** 53, 3] })?.saved).toEqual([1, 3])
   })
})

describe("eviction", () => {
   it("keeps every ★ Saved article plus the newest `keep` entries, in stored order", () => {
      const urls = [art(0), art(1), art(2), art(3), art(4)]
      expect(articlesToEvict(urls, new Set([0]), 2)).toEqual([art(1), art(2)])
      expect(articlesToEvict(urls, new Set([4]), 1)).toEqual([art(0), art(1), art(2), art(3)]) // a union, not a wider window
      expect(articlesToEvict(urls, new Set(), 5)).toEqual([])
      expect(articlesToEvict(urls, new Set([0, 1, 2, 3, 4]), 0)).toEqual([])
      expect(articlesToEvict(urls, new Set(), 0)).toEqual(urls)
   })

   it("evicts an articles-cache entry that is not an article URL", () => {
      expect(articlesToEvict([abs("/api/state"), art(1)], new Set(), 5)).toEqual([abs("/api/state")])
   })

   it("evicts other instances' lists first, then all but this instance's newest `keep`, never the state", () => {
      const urls = [
         abs("/api/state"),
         list("lane=all&unread=0&at=newest&limit=100", "A"),
         list("lane=all&unread=0&at=newest&limit=100", "B"),
         list("lane=saved", "B"),
         abs("/api/list?lane=all"), // no i: no instance owns it
         list("lane=f%3A0&unread=0&before=7&limit=100", "B"),
         list("lane=t%3Anews&unread=0&at=newest&limit=100", "A"),
      ]
      expect(listsToEvict(urls, "B", 1)).toEqual([urls[1], urls[4], urls[6], urls[2], urls[3]])
      expect(listsToEvict(urls, "B", 4)).toEqual([urls[1], urls[4], urls[6]]) // own lists < keep < 2 × own lists
      expect(listsToEvict(urls, "B", 200)).toEqual([urls[1], urls[4], urls[6]])
   })

   it("bounds the assets oldest-stored first", () => {
      expect(lruToEvict(["a", "b", "c"], 2)).toEqual(["a"])
      expect(lruToEvict(["a", "b", "c"], 3)).toEqual([])
      expect(lruToEvict(["a", "b", "c"], 4)).toEqual([]) // len < keep < 2 × len: still nothing
      expect(lruToEvict(["a", "b", "c"], 0)).toEqual(["a", "b", "c"])
   })

   it("activate keeps the four buckets and every articles cache; a state also drops the other instances'", () => {
      const names = [
         SHELL,
         API,
         ASSETS,
         PINNED,
         "drr-articles-A",
         "drr-articles-B",
         "srr-packs-v4",
         "drr-shell-v0",
         "x",
      ]
      expect(obsoleteCaches(names, null)).toEqual(["srr-packs-v4", "drr-shell-v0", "x"])
      expect(obsoleteCaches(names, "B")).toEqual(["drr-articles-A", "srr-packs-v4", "drr-shell-v0", "x"])
   })
})

describe("the ★ Saved pre-cache (Review Focus #11)", () => {
   it("builds the page's own article URL for each saved id not yet stored, once", () => {
      const urls = precacheUrls([7, 0, 7, 3], [abs(articleUrl(3, "a b"))], "a b", ORIGIN)
      expect(urls).toEqual([abs(articleUrl(7, "a b")), abs(articleUrl(0, "a b"))])
      // …and the fetch handler routes each one to the articles cache it was stored in.
      for (const url of urls)
         expect(classify({ method: "GET", mode: "cors", url, headers: new Headers() }, ORIGIN)).toMatchObject({
            kind: "article",
            i: "a b",
         })
   })
})

describe("pinUrls (the page's pin message)", () => {
   const key = "assets/ab/0123456789abcdef.webp"
   it("pins only same-origin /assets/ keys, resolved against the page's base", () => {
      expect(
         pinUrls(
            [key, "data/1.gz", "idx/0.gz", "../api/state", "/assets/cd/0123456789abcdef.png", 7, key],
            abs("/"),
            ORIGIN,
         ),
      ).toEqual([abs("/" + key), abs("/assets/cd/0123456789abcdef.png")])
      expect(pinUrls([key], undefined, ORIGIN)).toEqual([abs("/" + key)]) // no base: the origin's root
   })

   it("refuses another origin, another directory, a query and a malformed message", () => {
      expect(pinUrls([key], "https://evil.example/", ORIGIN)).toEqual([])
      expect(pinUrls(["https://evil.example/" + key], abs("/"), ORIGIN)).toEqual([])
      expect(pinUrls([key], abs("/sub/"), ORIGIN)).toEqual([])
      expect(pinUrls([key + "?x=1", key + "#x"], abs("/"), ORIGIN)).toEqual([])
      // An empty query or fragment, or a userinfo part, is a second spelling of the key.
      expect(pinUrls([key + "?", key + "#", "//u@drr.example/" + key], abs("/"), ORIGIN)).toEqual([])
      expect(pinUrls(key, abs("/"), ORIGIN)).toEqual([])
      expect(pinUrls(undefined, abs("/"), ORIGIN)).toEqual([])
      expect(pinUrls({}, abs("/"), ORIGIN)).toEqual([])
      expect(pinUrls([key], "http://[bad", ORIGIN)).toEqual([])
   })
})
