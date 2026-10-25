// sw-policy.ts — the service worker's pure half (spec §5.4, step-5 design
// §10.1): which bucket a request belongs to, which answers may be stored, and
// what a prune evicts. sw.ts only wires these rules to the worker's events and
// the Cache API, so every rule here is reachable from a unit test without a
// worker scope (sw-policy.test.ts).
import { articleUrl } from "./api-url"
import { isPosInt } from "./route"
import { RE_ASSET, RE_SHELL_HASHED } from "./sw-grammar"

export const SHELL = "drr-shell-v1" // the "/" navigation + the content-hashed bundles
export const API = "drr-api-v1" // GET /api/state (1 entry) + /api/list responses
export const ASSETS = "drr-assets-v1" // /assets/*, an approximate LRU
export const PINNED = "drr-pinned-v1" // D34: ★ Saved articles' assets, exempt from the asset bound
export const ARTICLES_PREFIX = "drr-articles-" // + instance: one articles cache per instance
export const LIST_KEEP = 200 // spec §5.4
export const ARTICLES_KEEP = 2000 // spec §5.4, plus every ★ Saved id
export const ASSETS_KEEP = 500 // D34

const BUCKETS: ReadonlySet<string> = new Set([SHELL, API, ASSETS, PINNED])

export function articlesCache(instance: string): string {
   return ARTICLES_PREFIX + instance
}

export type Route =
   | { kind: "navigate-shell" } // a navigation to "/" or "/index.html"
   | { kind: "navigate-other" } // any other navigation: passthrough (/api/export)
   | { kind: "shell" } // RE_SHELL_HASHED
   | { kind: "state"; conditional: boolean } // GET /api/state; conditional = has If-None-Match
   | { kind: "list" } // GET /api/list?…
   | { kind: "article"; id: number; i: string } // GET /api/article/<id>?i=<i>
   | { kind: "asset" } // GET /assets/<2hex>/<16hex><ext>
   | { kind: "pass" } // everything else, including every non-GET (the outbox's POSTs)

// The fields of a Request the routing reads (a Request satisfies it).
export interface RouteRequest {
   readonly method: string
   readonly mode: RequestMode
   readonly url: string
   readonly headers: Headers
}

// D57's id grammar (route.ts's isPosInt): canonical decimal in [0, 2^53 − 1].
function parseId(s: string): number | null {
   return isPosInt(s) ? Number(s) : null
}

const ARTICLE_PATH = /^\/api\/article\/([^/]+)$/

export function classify(req: RouteRequest, origin: string): Route {
   const url = new URL(req.url)
   if (req.method !== "GET" || url.origin !== origin) return { kind: "pass" }
   const path = url.pathname
   if (req.mode === "navigate") {
      // Only the reader's own document is cached; the /api/export download
      // (spec §2.6 item 1) is never stored.
      return path === "/" || path === "/index.html" ? { kind: "navigate-shell" } : { kind: "navigate-other" }
   }
   if (path === "/api/state") return { kind: "state", conditional: req.headers.has("If-None-Match") }
   if (path === "/api/list") return { kind: "list" }
   const article = ARTICLE_PATH.exec(path)
   if (article) {
      // Exactly api-url's articleUrl(id, i), character for character: a
      // canonical id, `i` as the only parameter, spelled the way articleUrl
      // spells it. Any other spelling (?i=%41, ?i=a+b, a trailing &, a
      // fragment) would be a second cache entry for one body.
      const id = parseId(article[1])
      const i = url.searchParams.get("i")
      return id !== null && i && url.href === new URL(articleUrl(id, i), origin).href
         ? { kind: "article", id, i }
         : { kind: "pass" }
   }
   if (path.startsWith("/api/")) return { kind: "pass" }
   // drr serves assets at its root (RDR-18): the key must be the whole path.
   if (RE_ASSET.exec(path)?.index === 0) return { kind: "asset" }
   if (RE_SHELL_HASHED.test(path)) return { kind: "shell" }
   return { kind: "pass" }
}

// A shell or asset answer worth keeping: a plain 200. A redirected 200 is the
// auth proxy's login page (spec §5.4); the Cache API refuses a 206 (a media
// Range answer); an opaque or opaque-redirect answer has status 0.
export function cacheableShell(res: Response): boolean {
   return res.status === 200 && !res.redirected
}

// An /api/* answer worth keeping is also JSON: a non-JSON 200 is a login page
// served without a redirect. A 304, an error or a redirect never is.
export function cacheableApi(res: Response): boolean {
   return cacheableShell(res) && /^application\/json\s*(?:;|$)/i.test(res.headers.get("Content-Type") ?? "")
}

// An article body worth keeping: an API answer whose Cache-Control, when it
// has one, says immutable. A body served while its summary is queued
// (no-cache, D158) is fetched again next time.
export function cacheableArticle(res: Response): boolean {
   const cc = res.headers.get("Cache-Control")
   return cacheableApi(res) && (cc === null || /(?:^|,)\s*immutable\s*(?:,|$)/i.test(cc))
}

export interface StateInfo {
   instance: string
   saved: number[]
}

const isId = (v: unknown): v is number => typeof v === "number" && Number.isSafeInteger(v) && v >= 0

// The two fields of a /api/state body the worker needs: the instance names the
// current articles cache, and the ★ Saved ids are exempt from its bound and
// pre-cached. Anything that is not a state is null and is never stored.
export function stateInfo(body: unknown): StateInfo | null {
   if (typeof body !== "object" || body === null) return null
   const { instance, saved } = body as { instance?: unknown; saved?: unknown }
   if (typeof instance !== "string" || instance === "" || !Array.isArray(saved)) return null
   return { instance, saved: saved.filter(isId) }
}

function articleIdOf(url: string): number | null {
   const m = ARTICLE_PATH.exec(new URL(url).pathname)
   return m ? parseId(m[1]) : null
}

// The articles bound (spec §5.4): every ★ Saved id plus the newest `keep`
// entries in stored (Cache.keys()) order — a union, so a saved article inside
// the window does not widen it. An entry that is no article URL goes.
export function articlesToEvict(urls: readonly string[], saved: ReadonlySet<number>, keep: number): string[] {
   const cut = urls.length - keep
   return urls.filter((url, k) => {
      const id = articleIdOf(url)
      return id === null || (!saved.has(id) && k < cut)
   })
}

// The list bound (spec §5.4): every /api/list entry of another instance, then
// all but this instance's newest `keep`. The state entry is never a candidate.
export function listsToEvict(urls: readonly string[], instance: string, keep: number): string[] {
   const lists = urls.map((u) => new URL(u)).filter((u) => u.pathname === "/api/list")
   const other = lists.filter((u) => u.searchParams.get("i") !== instance).map((u) => u.href)
   const own = lists.filter((u) => u.searchParams.get("i") === instance).map((u) => u.href)
   return [...other, ...lruToEvict(own, keep)]
}

// The asset bound (D34): all but the newest `keep` in stored order. sw.ts
// re-stores a hit once per worker lifetime, which makes this an approximate LRU.
export function lruToEvict(urls: readonly string[], keep: number): string[] {
   return urls.slice(0, Math.max(0, urls.length - keep))
}

// Caches to delete. `instance === null` (activate): everything but the four
// buckets and the articles caches. After a state of `instance`: also every
// other instance's articles cache (spec §5.4).
export function obsoleteCaches(names: readonly string[], instance: string | null): string[] {
   const current = instance === null ? null : articlesCache(instance)
   return names.filter(
      (n) => !BUCKETS.has(n) && (!n.startsWith(ARTICLES_PREFIX) || (current !== null && n !== current)),
   )
}

// The ★ Saved pre-cache: the absolute URL of each saved article not yet in
// `cached`, built by api-url's articleUrl — the page's own builder — so a
// later cache-first lookup by the page finds it (Review Focus #11).
export function precacheUrls(saved: readonly number[], cached: readonly string[], i: string, origin: string): string[] {
   const have = new Set(cached)
   const out: string[] = []
   for (const id of saved) {
      const url = new URL(articleUrl(id, i), origin).href
      if (!have.has(url)) {
         have.add(url)
         out.push(url)
      }
   }
   return out
}

// The page's pin message names ★ Saved articles' asset keys and the base it
// resolves them against (pin-ui.ts). Only a name that resolves to one of this
// origin's /assets/ keys, spelled as origin + path alone, may enter PINNED: an
// empty "?" or "#" (which leave search and hash empty) or a userinfo part would
// be a second spelling of the key. The cache-key surface stays closed whatever
// the message says.
export function pinUrls(names: unknown, base: unknown, origin: string): string[] {
   if (!Array.isArray(names)) return []
   let root: URL
   try {
      root = new URL(typeof base === "string" ? base : "/", origin)
   } catch {
      return []
   }
   const out = new Set<string>()
   for (const name of names) {
      if (typeof name !== "string") continue
      let url: URL
      try {
         url = new URL(name, root)
      } catch {
         continue
      }
      const req = { method: "GET", mode: "cors" as const, url: url.href, headers: new Headers() }
      if (url.href === url.origin + url.pathname && classify(req, origin).kind === "asset") out.add(url.href)
   }
   return [...out]
}
