/// <reference lib="webworker" />
// Service worker: drr's light offline (spec §5.4, step-5 design §10). Every
// rule — the routes, what may be stored, what a prune evicts — is a pure
// function in js/sw-policy.ts; this file wires them to the worker's events and
// the Cache API (js/sw.test.ts runs it over a fake worker scope).
//
//   drr-shell-v1      the "/" navigation (network-first, preload-aware) and the
//                     content-hashed bundles (cache-first: immutable)
//   drr-api-v1        GET /api/state (one entry) and the /api/list answers,
//                     network-first; a conditional state poll is network-only
//   drr-articles-<i>  instance <i>'s article bodies, cache-first (immutable)
//   drr-assets-v1     /assets/*, cache-first, an approximate LRU of 500
//   drr-pinned-v1     ★ Saved articles' assets (the page's "pin" message),
//                     exempt from the asset bound (D34)
//
// The current instance is the one in the cached state, so a restarted worker
// knows its articles cache without a META bucket. Pruning runs only after an
// online state 200: an offline reader never loses a copy it cannot refetch.
import { cachedPromise, makeLRU, POOL_LIMIT, runPool } from "./js/cache"
import {
   API,
   ARTICLES_KEEP,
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
   type StateInfo,
} from "./js/sw-policy"

const sw = self as unknown as ServiceWorkerGlobalScope
const ORIGIN = sw.location.origin
const STATE_KEY = `${ORIGIN}/api/state`
const SHELL_KEY = `${ORIGIN}/` // "/" and "/index.html" are one document

// One memoized handle per cache: the four buckets plus two articles caches (the
// current instance's and the one it replaced). Deleting a cache drops its
// handle, so nothing is written through a handle to a deleted cache.
const handles = makeLRU<Promise<Cache>, string>(6)
const openCache = (name: string): Promise<Cache> => cachedPromise(handles, name, () => caches.open(name))
function dropCache(name: string): Promise<boolean> {
   handles.drop(name)
   return caches.delete(name)
}
// A cache that will not open (corrupt storage, some private modes) is no cache:
// the request goes to the network as if the worker held nothing.
const tryOpen = (name: string): Promise<Cache | null> => openCache(name).catch(() => null)

// Work that outlives a response: kept alive by its event, never failing it.
const later = (event: ExtendableEvent, work: Promise<unknown>): void => event.waitUntil(work.catch(() => {}))

// The cached state's instance, read once per worker start; a state 200 replaces it.
let instance: Promise<string | null> | null = null
function currentInstance(): Promise<string | null> {
   instance ??= openCache(API)
      .then((cache) => cache.match(STATE_KEY))
      .then(async (hit) => (hit ? (stateInfo(await hit.json())?.instance ?? null) : null))
      .catch(() => null)
   return instance
}

sw.addEventListener("install", () => void sw.skipWaiting())

sw.addEventListener("activate", (event) => {
   event.waitUntil(
      caches
         .keys()
         .then((names) => Promise.all(obsoleteCaches(names, null).map(dropCache)))
         // Navigation preload: the shell request leaves while this worker boots.
         .then(() => sw.registration.navigationPreload?.enable().catch(() => {}))
         .then(() => sw.clients.claim()),
   )
})

// The page's half is pin-ui.ts: {type: "pin" | "unpin", names, base}. Only this
// origin's /assets/ keys are honoured (sw-policy.pinUrls); nothing is replied.
sw.addEventListener("message", (event) => {
   const msg = event.data as { type?: unknown; names?: unknown; base?: unknown } | null
   if (msg?.type !== "pin" && msg?.type !== "unpin") return
   later(event, pinWork(msg.type === "pin", pinUrls(msg.names, msg.base, ORIGIN)))
})

async function pinWork(pin: boolean, urls: string[]): Promise<void> {
   const pinned = await openCache(PINNED)
   if (pin) await runPool(urls, POOL_LIMIT, (url) => store(pinned, url, cacheableShell))
   else await Promise.all(urls.map((url) => pinned.delete(url)))
}

// Fetch `url` as the worker's own same-origin request and keep a cacheable
// answer. A failure or an abort skips the URL; it never fails a pool.
async function store(cache: Cache, url: string, ok: (res: Response) => boolean, signal?: AbortSignal): Promise<void> {
   try {
      const res = await fetch(url, { signal })
      if (ok(res)) await cache.put(url, res)
   } catch {}
}

// A cache and its copy of `url`: the lookup cacheFirst starts with, which a
// caller can start early (assetResponse).
type Lookup = { cache: Cache | null; hit: Response | undefined }
async function lookup(name: string, url: string): Promise<Lookup> {
   const cache = await tryOpen(name)
   return { cache, hit: await cache?.match(url) }
}

// Cache-first: every name served this way is immutable, so a hit is final. A
// miss fetches and keeps a cacheable answer. `touch` re-stores a hit once per
// worker lifetime, which moves it to the end of the asset bound's order.
const touched = new Set<string>()
async function cacheFirst(
   event: FetchEvent,
   name: string,
   ok: (r: Response) => boolean,
   touch = false,
   found: Promise<Lookup> = lookup(name, event.request.url),
) {
   const url = event.request.url
   const { cache, hit } = await found
   if (!cache) return fetch(event.request)
   if (hit) {
      if (touch && !touched.has(url)) {
         touched.add(url)
         later(event, cache.put(url, hit.clone()))
      }
      return hit
   }
   const res = await fetch(event.request)
   if (ok(res)) later(event, cache.put(url, res.clone()))
   return res
}

// Network-first in drr-api-v1 under `key`. A cacheable answer goes to `keep`;
// any other answer is returned as it is (a 5xx is an answer, not an outage).
// Only a network failure falls back to the cached copy, and only if `fallback`.
type Keep = (cache: Cache, res: Response) => Promise<unknown>
async function networkFirst(event: FetchEvent, key: string, fallback: boolean, keep: Keep): Promise<Response> {
   const cache = await tryOpen(API)
   try {
      const res = await fetch(event.request)
      if (cache && cacheableApi(res)) later(event, keep(cache, res.clone()))
      return res
   } catch (err) {
      const hit = fallback ? await cache?.match(key) : undefined
      if (hit) return hit
      throw err
   }
}

// A state 200 is adopted if it is a state and was asked for after the last one
// adopted: tabs poll through one worker, and an answer that arrives late must
// not undo a newer one. Adopting — storing it, taking its instance, pruning
// (spec §5.4: the one trigger) — runs one state at a time, and one that fails
// never stops the next. Its ★ Saved pre-cache runs after it, off that chain,
// so a stalled fetch holds back no later state: the next adoption aborts it,
// and waits for it to stop before pruning the cache it writes to.
let asked = 0 // state requests seen
let adopted = 0 // the newest one adopted
let adopting: Promise<unknown> = Promise.resolve()
let precaching: { abort: AbortController; done: Promise<void> } | null = null
async function adoptState(cache: Cache, res: Response, seq: number): Promise<void> {
   const info = stateInfo(await res.clone().json())
   if (!info) return
   const adoption = adopting.then(() => adopt(cache, res, seq, info))
   adopting = adoption.catch(() => {})
   const precache = await adoption
   await precache?.done // the event lives until this state's own pre-cache ends
}

async function adopt(cache: Cache, res: Response, seq: number, info: StateInfo): Promise<typeof precaching> {
   if (seq < adopted) return null
   adopted = seq
   if (precaching) {
      precaching.abort.abort()
      await precaching.done
   }
   await cache.put(STATE_KEY, res)
   instance = Promise.resolve(info.instance)
   const { articles, missing } = await prune(info)
   // The ★ Saved pre-cache, at the page's own article URLs (spec §2.6 items 0–1
   // admit the worker's same-origin fetch). store() never fails, so neither does it.
   const abort = new AbortController()
   const done = runPool(missing, POOL_LIMIT, (url) => store(articles, url, cacheableArticle, abort.signal))
   precaching = { abort, done }
   return precaching
}

async function evict(cache: Cache, pick: (urls: string[]) => string[]): Promise<void> {
   const urls = (await cache.keys()).map((req) => req.url)
   await Promise.all(pick(urls).map((url) => cache.delete(url)))
}

// Prunes; returns the current articles cache and the ★ Saved bodies it lacks.
async function prune(info: StateInfo): Promise<{ articles: Cache; missing: string[] }> {
   await Promise.all(obsoleteCaches(await caches.keys(), info.instance).map(dropCache))
   const articles = await openCache(articlesCache(info.instance))
   await evict(articles, (urls) => articlesToEvict(urls, new Set(info.saved), ARTICLES_KEEP))
   await evict(await openCache(API), (urls) => listsToEvict(urls, info.instance, LIST_KEEP))
   await evict(await openCache(ASSETS), (urls) => lruToEvict(urls, ASSETS_KEEP))
   const cached = (await articles.keys()).map((req) => req.url)
   return { articles, missing: precacheUrls(info.saved, cached, info.instance, ORIGIN) }
}

// Only the current instance's bodies are cached (spec §5.4). Any other `i` goes
// to the network: its answer is a 412 the page acts on, or a body the next
// state's prune would orphan.
async function articleResponse(event: FetchEvent, i: string): Promise<Response> {
   if ((await currentInstance()) !== i) return fetch(event.request)
   return cacheFirst(event, articlesCache(i), cacheableArticle)
}

// The pinned copy first, else the asset bound's. Both lookups start together;
// the bound's is acted on (touched, or filled from the network) only when the
// pinned cache has no copy, and is dropped unread when it has one.
async function assetResponse(event: FetchEvent): Promise<Response> {
   const assets = lookup(ASSETS, event.request.url)
   assets.catch(() => {}) // left unread when PINNED answers: never an unhandled rejection
   const pinned = (await lookup(PINNED, event.request.url)).hit
   return pinned ?? cacheFirst(event, ASSETS, cacheableShell, true, assets)
}

// The shell document: the browser's preloaded answer, else the network, kept
// when it is a plain 200 (never the login page a redirect lands on); offline,
// the last kept copy.
async function navigationResponse(event: FetchEvent): Promise<Response> {
   const cache = await tryOpen(SHELL)
   try {
      const res = ((await event.preloadResponse) as Response | undefined) ?? (await fetch(event.request))
      if (cache && cacheableShell(res)) later(event, cache.put(SHELL_KEY, res.clone()))
      return res
   } catch (err) {
      const hit = await cache?.match(SHELL_KEY)
      if (hit) return hit
      throw err
   }
}

sw.addEventListener("fetch", (event) => {
   const route = classify(event.request, ORIGIN)
   const url = event.request.url
   switch (route.kind) {
      case "navigate-shell":
         return event.respondWith(navigationResponse(event))
      case "shell":
         return event.respondWith(cacheFirst(event, SHELL, cacheableShell))
      case "state": {
         const seq = ++asked
         const adopt: Keep = (cache, res) => adoptState(cache, res, seq)
         return event.respondWith(networkFirst(event, STATE_KEY, !route.conditional, adopt))
      }
      case "list":
         return event.respondWith(networkFirst(event, url, true, (cache, res) => cache.put(url, res)))
      case "article":
         return event.respondWith(articleResponse(event, route.i))
      case "asset":
         return event.respondWith(assetResponse(event))
   }
   // navigate-other and pass: not intercepted, so the browser fetches as usual.
})
