/// <reference lib="webworker" />
// Service worker: offline-capable cache for the SRR reader.
//
// Three buckets, split by how mutable each resource is:
//
//   assets (srr-assets-vN)  content-hash `assets/<2hex>/<16hex><ext>` — immutable
//                           (the hash is the sha256 of the bytes). Cache-first;
//                           a hit can never be stale. Bounded to ASSET_KEEP
//                           entries, oldest-cached evicted first.
//   packs  (srr-packs-vN)   the CDN store: every object name is write-once —
//      a stem is drawn from a per-series counter that is NEVER reused
//      (docs/MANIFEST-SPEC.md §4.5), so a cached name can never hold different
//      bytes later → cache-first, unconditionally. Only `db.gz` is mutable →
//      network-first (offline → last cached). The article series are bounded
//      per series (enforceCacheBounds), lowest-stem (oldest) evicted first;
//      everything else is reconciled against the manifest (adoptManifest).
//   shell  (srr-shell-vN)   the app itself: the `/…/` navigation + content-hashed
//                           JS/CSS. Runtime-cached (no build-time manifest — keeps
//                           this SW hand-written and zero-dep). Hashed JS/CSS are
//                           immutable → cache-first; the navigation/index.html is the
//                           version pointer → network-first so a fresh deploy wins
//                           online and the cached shell serves offline.
//   meta   (srr-meta-vN)    two synthetic entries: the last-adopted generation
//                           counter `m` (db.gz's only moving field) and the SET of
//                           object names that generation listed. On adopting a new
//                           manifest the SW evicts every cached object named by
//                           neither it nor the previous one — exact, rather than the
//                           four approximate window formulas the cutover retired.
//
// Offline correctness is structural: a cached db.gz names one manifest, that
// manifest names one set of objects, and every one of those names is write-once.
// The snapshot can never disagree with itself, even across a mid-load network
// blip. All of it was cached on the last online visit; offline serves it.
// That invariant is a CONSTRAINT on everything below, not just a description:
// anything that advances the cached root must first cache the objects the new
// root's generation needs (see the periodic warm), or the next offline launch
// boots a root whose packs were never fetched.
//
// Best-effort throughout: every miss/failure falls through to the network, so a
// browser without SW support (or an insecure-context LAN deploy) just runs straight
// off the network, exactly as before. Self-contained: no SRR_CDN_URL, so it works
// under any cdn-url prefix.
import { cachedPromise, makeLRU, POOL_LIMIT, runPool } from "./js/cache"
import { type IDBWire, type IManifestWire } from "./js/format.legacy"
import { bootWarmNames, gunzipJson, listedNames, manifestNames, type StoreNames } from "./js/names"
import { parsePackName, RE_ASSET, RE_DB, RE_SHELL_HASHED } from "./js/sw-grammar"

const sw = self as unknown as ServiceWorkerGlobalScope

// Bump a suffix to invalidate that bucket on the next activate.
const ASSETS = "srr-assets-v1"
// vN marks format changes of the cache itself. v3→v4 is the generation-manifest
// cutover: names became opaque stems, so entries cached under the retired
// kind-lettered names (idx/L7.gz, data/d9.gz, idx/h2.gz) can never be requested
// again and would sit in the bucket forever — this bucket rename drops them in
// one go. There is no store-rebuild invalidation any more: a rebuild writes NEW
// names, which is exactly what retired `gen` and its purge.
const PACKS = "srr-packs-v4"
const SHELL = "srr-shell-v1"
// Tiny bucket holding the last-seen store generation + latest-pack
// generation (a Cache is the only storage a SW shares across restarts
// without IndexedDB).
const META = "srr-meta-v1"
// Eviction-exempt offline-pin bucket. Populated via the "pin" message from the
// page (per packNamesForFilter) and consulted before PACKS in the pack fetch
// branch. Unlike PACKS it is never touched by enforceCacheBounds — pinned packs
// survive the rolling-window eviction so an offline-pinned filter stays fully
// readable — and never by the manifest reconciliation either: a pin is a
// snapshot of write-once names, valid until the page unpins it.
const PINNED = "srr-pinned-v1"
const KEEP = new Set([ASSETS, PACKS, SHELL, META, PINNED])

// One memoized handle per bucket. Every store request opens at least two caches
// (PINNED, then the rolling bucket) and an article with 300+ images pays that per
// asset, so the un-memoized form costs hundreds of CacheStorage round-trips per
// render. Safe because the ONLY caches.delete here is the activate sweep of
// buckets NOT in KEEP — a handle we hand out can never be deleted underneath us.
// Every name opened is a KEEP bucket, so an LRU sized to KEEP never evicts; a
// rejected open drops its slot (cachedPromise) so the next call retries.
const cacheHandles = makeLRU<Promise<Cache>, string>(KEEP.size)
const openCache = (name: string): Promise<Cache> => cachedPromise(cacheHandles, name, () => caches.open(name))

// §5.2, stated once: never cache an opaque response. A cross-origin mount
// without CORS yields status-0 unreadable bytes, and caching one would serve a
// broken hit forever. `res.ok` is already false for opaque; the explicit `type`
// half is what documents the multi-store requirement, and dropping it is
// invisible until someone mounts a peer without CORS.
const isCacheable = (res: Response): boolean => res.ok && res.type !== "opaque"

// The last-adopted generation + the object-name set it listed persist as
// synthetic META entries, PER ROOT (§5.4): a peer's generation change must never
// purge the home store's packs. The URLs are never fetched — just cache keys.
const metaManKey = (mid: string): string => `https://srr.invalid/${mid}/manifest`
const metaNamesKey = (mid: string): string => `https://srr.invalid/${mid}/names`

// Deployment root, e.g. "/srr/" or "/srr.tmp/" (or "/" in e2e) — so we never touch
// a sibling deployment sharing the origin.
const SCOPE = new URL(sw.registration.scope).pathname

// --- multi-store roots (docs/MULTI-STORE-SPEC.md §5) ----------------------
//
// The reader mounts N store roots at once; the deployed reader's own home base
// (the pack CDN) is CROSS-ORIGIN to its shell origin (the reader host), so the old
// `url.origin !== sw.location.origin` early-out never cached a single pack in
// production (finding PWA0). The fix: route by the set of mounted roots, not by
// origin equality. The page posts {type:"mounts", roots} on boot and on every
// mount-table change; we persist it (a synthetic META entry) so a worker
// restarted before any page speaks to it still knows its roots.
interface Root {
   mid: string
   base: string // full href, trailing "/"
   cred: RequestCredentials
   role: string
}

// In-memory roots, hydrated from the META cache and refreshed by the "mounts"
// message. `null` = not hydrated this worker lifetime yet.
let roots: Root[] | null = null

// The synthetic META entry the roots list persists under.
const ROOTS_KEY = "https://srr.invalid/roots"

// The cold-start fallback (§5.1): with no known roots, behave exactly as the
// pre-multi-store worker did — own origin under our scope. For the self-hosted
// layout the home base equals this, so the posted roots agree; for a
// cross-origin home the page's "mounts" post (fired early in app boot) replaces
// it. A cold worker is thus never worse than the single-origin behavior.
// Built once: matchRoot() calls effectiveRoots() per cached entry, so re-parsing
// the URL and re-allocating the record here cost one pass per prune.
const FALLBACK_HOME: Root[] = [
   { mid: "0", base: new URL(SCOPE, sw.location.origin).href, cred: "same-origin", role: "home" },
]

function effectiveRoots(): Root[] {
   return roots && roots.length ? roots : FALLBACK_HOME
}

// The mounted root a URL belongs to: the LONGEST base that is a prefix of the
// URL (§5.1). Longest-prefix keeps two stores on one origin under different path
// prefixes from bleeding into each other, and keeps a sibling deployment / the
// image proxy (no root a prefix) out entirely.
function matchRoot(url: URL): Root | null {
   let best: Root | null = null
   for (const r of effectiveRoots()) {
      if (url.href.startsWith(r.base) && (!best || r.base.length > best.base.length)) best = r
   }
   return best
}

function coerceRoots(raw: unknown): Root[] {
   if (!Array.isArray(raw)) return []
   const out: Root[] = []
   for (const r of raw) {
      if (!r || typeof r !== "object") continue
      const o = r as Record<string, unknown>
      if (typeof o.mid !== "string" || typeof o.base !== "string") continue
      let base = o.base
      if (!base.endsWith("/")) base += "/"
      out.push({
         mid: o.mid,
         base,
         cred: o.cred === "include" ? "include" : "same-origin",
         role: o.role === "peer" ? "peer" : "home",
      })
   }
   return out
}

async function persistRoots(rs: Root[]): Promise<void> {
   try {
      const cache = await openCache(META)
      await cache.put(ROOTS_KEY, new Response(JSON.stringify(rs)))
   } catch {
      // best-effort
   }
}

// Fire-and-forget hydration at module load: a worker restarted mid-session (its
// in-memory `roots` lost) re-learns the mounted roots from the META cache
// BEFORE the page re-posts them, so a cross-origin pack fetch that races the
// re-post is still routed. Never clobbers a "mounts" message that already ran.
async function hydrateRoots(): Promise<void> {
   if (roots !== null) return
   try {
      const cache = await openCache(META)
      const hit = await cache.match(ROOTS_KEY)
      const stored = hit ? coerceRoots(await hit.json()) : []
      if (roots === null) roots = stored
   } catch {
      if (roots === null) roots = []
   }
}
void hydrateRoots()

// The pack-name grammar (RE_ASSET / RE_PACK / RE_DB / RE_SHELL_HASHED +
// parsePackName) lives in ./js/sw-grammar so it can be unit-tested without the
// worker global scope. The fetch route, the cache bound, and the manifest
// prunes all consume that one grammar.

sw.addEventListener("install", () => {
   // A fresh worker is useful immediately; nothing to pre-cache.
   sw.skipWaiting()
})

sw.addEventListener("activate", (event) => {
   // Drop caches left by older versions, enable navigation preload, then
   // control open clients right away.
   event.waitUntil(
      caches
         .keys()
         .then((keys) => Promise.all(keys.filter((k) => !KEEP.has(k)).map((k) => caches.delete(k))))
         // Navigation preload: without it, a cold start pays for BOOTING this
         // worker before the shell request even leaves — the worker is on the
         // critical path of the navigation it exists to speed up. With it the
         // browser issues that request in parallel and hands us the response
         // (see navigationResponse). Feature-detected: Safari only shipped it in
         // 17, and its absence just restores today's serial behaviour.
         .then(() => sw.registration.navigationPreload?.enable().catch(() => {}))
         // Periodic background sync (PWA5): ask once here, and again on the
         // page's "mounts" post — activation happens long before an install,
         // which is when the permission this needs can first be granted.
         .then(() => ensurePeriodicSync())
         .then(() => sw.clients.claim()),
   )
})

// A pinnable name is either a write-once pack name (parsePackName) or a
// content-hash asset key (RE_ASSET): the page's packNamesForFilter enumerates
// both so a pinned scope renders its self-hosted images offline. Names are
// store-relative (e.g. "idx/0.gz"); the leading "/" anchors the suffix grammar.
// Validating here keeps the cache-key surface closed — no arbitrary injection.
function isPinnableName(n: unknown): n is string {
   if (typeof n !== "string") return false
   const p = `/${n}`
   return parsePackName(p) !== null || RE_ASSET.test(p)
}

// Message handler — protocol between the page and the SW:
//
//   { type: "mounts", roots: [{mid, base, cred, role}] }
//     The mounted store table (§5.1). Refreshes the in-memory routing set and
//     persists it (a synthetic META entry) so a restarted worker re-learns it.
//     It doubles as the periodic-sync registration retry (PWA5) — a page boot
//     is the cheapest recurring "the app may be installed now" signal there is.
//
//   { type: "pin", names: string[], base?: string, port?: MessagePort }
//     Caches each name into the eviction-exempt PINNED bucket. Names MUST pass
//     isPinnableName validation (a write-once pack name OR a content-hash asset
//     key) — anything else is silently dropped (no arbitrary cache-key
//     injection). `base` is the ACTIVE store's base (the cdn-url each name
//     resolves against when the page fetches); pin caches at those exact URLs so
//     a later page fetch is a hit. Only URLs under a MOUNTED ROOT are pinned
//     (§5.5) — a cross-origin peer store is now legitimate, but a URL under no
//     mounted root (a malicious base, the image proxy) is rejected. The matched
//     root's `cred` is honored so a credentialed mount's pin carries cookies.
//     Asset keys let a pinned scope render its self-hosted images offline;
//     pinnedCacheFirst consults PINNED first for both. Each name is
//     fetched with cache:"no-cache" so fresh bytes are always written. Per-name
//     errors (404 on GC'd latest packs, quota) are caught and skipped; progress
//     is reported via the provided MessagePort or e.source.
//     Progress message: { type: "pin-progress", done: number, total: number,
//                         error?: string }
//
//   { type: "unpin", names: string[], base?: string }
//     Removes specific entries from the PINNED bucket (base as in "pin").
sw.addEventListener("message", (event) => {
   const msg = event.data as { type: string; names?: string[]; base?: string; roots?: unknown }
   if (!msg || typeof msg.type !== "string") return

   if (msg.type === "mounts") {
      roots = coerceRoots(msg.roots)
      // The bound is applied per root, so a changed mount table can make an
      // already-cached set over-budget with no new put behind it (an unmounted
      // store's packs fall to the tighter unmatched budget).
      cachePutSincePrune = true
      event.waitUntil(persistRoots(roots))
      // A page just booted — the cheapest recurring signal that the app may
      // have been INSTALLED since this worker started, which is what makes the
      // periodic-sync permission grantable. Idempotent and once per lifetime.
      event.waitUntil(ensurePeriodicSync())
      return
   }

   // The page resolves pack names against the active store's base (the cdn-url)
   // when it fetches; pin must cache at those SAME URLs. Fall back to the SW
   // scope (self-hosted layout, base===scope).
   const packBase = typeof msg.base === "string" ? msg.base : sw.registration.scope

   const port: MessagePort | null = event.ports?.[0] ?? null
   const reply = (data: unknown) => {
      if (port) port.postMessage(data)
      else event.source?.postMessage(data)
   }

   // Validate every name as a pinnable pack OR asset key — reject anything else.
   // This filter is what closes the cache-key surface, so it is applied once here
   // rather than restated per branch.
   const validNames = (Array.isArray(msg.names) ? msg.names : []).filter(isPinnableName)
   // Either message below can change whether PINNED holds anything, and
   // this handler is the bucket's only writer — drop the emptiness memo here
   // rather than at each branch, so a new branch cannot forget it.
   pinnedEmpty = null

   if (msg.type === "pin") {
      const total = validNames.length
      let done = 0
      event.waitUntil(
         (async () => {
            await hydrateRoots()
            const pinned = await openCache(PINNED)
            let cached = 0
            // A bounded pool, not one fetch at a time: a large pin is thousands
            // of names, and the pin is a foreground explicit action with a
            // progress toast — unlike warmRoot's deliberately serial background
            // warm. The worker catches its own errors, so the pool always
            // completes; per-name progress replies are unchanged.
            await runPool(validNames, POOL_LIMIT, async (name) => {
               try {
                  // The exact URL the page will later fetch (name resolved against
                  // the page's pack base). Only pin a URL under a mounted root
                  // (§5.5) — this admits a cross-origin peer store while rejecting
                  // a malicious base. Carry the root's credentials.
                  const url = new URL(name, packBase)
                  const hit = matchRoot(url)
                  if (hit) {
                     const res = await fetch(new Request(url.href, { cache: "no-cache", credentials: hit.cred }))
                     if (isCacheable(res)) {
                        await pinned.put(new Request(url.href), res)
                        cached++
                     }
                  }
               } catch (err) {
                  // 404 from GC'd latest packs, quota error, network error — skip.
                  reply({
                     type: "pin-progress",
                     done,
                     total,
                     cached,
                     error: String(err),
                  })
               }
               done++
               reply({ type: "pin-progress", done, total, cached })
            })
         })(),
      )
      return
   }

   if (msg.type === "unpin") {
      event.waitUntil(
         (async () => {
            const pinned = await openCache(PINNED)
            await Promise.all(
               validNames.map(async (name) => {
                  const url = new URL(name, packBase).href
                  await pinned.delete(new Request(url))
               }),
            )
         })(),
      )
      return
   }
})

// Is PINNED known to hold nothing? A miss against an empty bucket is still a
// CacheStorage round-trip, and pinnedCacheFirst runs for EVERY asset and every
// pack — 300+ on an image-heavy article — while the bucket is populated only by
// an explicit "Download for offline" that most sessions never make. Resolved
// once per worker lifetime and dropped by the pin/unpin messages, which are the
// only writers: the worker is the sole author of this bucket, so the flag
// cannot go stale behind its back. Errors read as non-empty, i.e. as today.
let pinnedEmpty: Promise<boolean> | null = null
function pinnedIsEmpty(): Promise<boolean> {
   pinnedEmpty ??= openCache(PINNED)
      .then((c) => c.keys())
      .then((k) => k.length === 0)
      .catch(() => false)
   return pinnedEmpty
}

// Serve the cached copy if present, else fetch and cache a genuine success.
//
// Unconditionally cache-first: the `revalidate` flag this used to carry existed
// solely because an in-place rebuild could reuse a finalized pack name with new
// bytes. It cannot any more — a stem is never reused (§4.5) — so a hit can
// never be stale, for packs exactly as for content-hashed assets and bundles.
async function cacheFirst(req: Request, name: string): Promise<Response> {
   const cache = await openCache(name)
   const hit = await cache.match(req)
   if (hit) return hit
   const res = await fetch(req)
   if (isCacheable(res)) {
      cache.put(req, res.clone())
      cachePutSincePrune = true
   }
   return res
}

// Pack/asset cache-first: check the eviction-exempt PINNED bucket first — a
// pinned filter scope caches its packs AND the assets/ images its articles
// reference there (via the "pin" message) — then fall through to the rolling
// bucket. A PINNED hit survives PACKS/ASSETS eviction and stays readable
// offline.
async function pinnedCacheFirst(req: Request, name: string): Promise<Response> {
   if (!(await pinnedIsEmpty())) {
      const pinned = await openCache(PINNED)
      const pinnedHit = await pinned.match(req)
      if (pinnedHit) return pinnedHit
   }
   return cacheFirst(req, name)
}

// The app shell: prefer the network (refreshing the cache), fall back to cache
// only when the network is unreachable — a 4xx/5xx is a real answer, not an
// outage, and is returned as-is rather than masked by a stale hit.
//
// It takes the browser's PRELOADED navigation response when there is one.
// Preload is not an optimization we can decline to consume: once enabled, the
// browser issues that request for every navigation, so ignoring it would waste a
// full round-trip rather than save one. A preload that rejects (offline) falls
// through to the same cache path as a failed fetch.
async function navigationResponse(req: Request, event: FetchEvent): Promise<Response> {
   const cache = await openCache(SHELL)
   try {
      const preloaded = (await event.preloadResponse) as Response | undefined
      const res = preloaded ?? (await fetch(req))
      if (isCacheable(res)) cache.put(req, res.clone())
      return res
   } catch (err) {
      const hit = await cache.match(req)
      if (hit) return hit
      throw err
   }
}

// Cache-size backstop: the store grows forever, a device shouldn't. Stems are
// handed out in write order, so a series' higher stems are its newer objects
// and reading skews to the tail: each article series keeps its budgeted
// highest-stem entries and evicts the rest — no access-time bookkeeping.
// Evicting a pack someone is still reading just costs one CDN refetch on the
// next miss. Assets are content-hashed (no order in the name), so that bucket
// prunes oldest-cached-first: Cache.keys() returns insertion order and
// cacheFirst never re-puts on a hit. Runs only after a successful ONLINE db.gz
// fetch — an offline reader must never lose a cached object it cannot refetch.
const ASSET_KEEP = 500 // self-hosted images/files: order of ~100 MB at typical sizes

// Only the ARTICLE series are rolling-window bounded, and each carries BOTH its
// budgets in one row: a series absent from this table is owned by adoptManifest
// instead (`manifest` and `seen` are reconciled against what the adopted
// generation names — the `seen` sidecar is never fetched by the reader at all,
// its series exists here only so the route grammar knows it). One table rather
// than a home one beside a peer one, because two tables must carry identical key
// sets forever: add a bounded series to one, forget the other, and that role goes
// unbounded — indistinguishable, at the lookup below, from the deliberate case.
// Peers are browsed less and N mounts would otherwise multiply the footprint (§5.3).
const SERIES_KEEP: Record<string, { home: number; peer: number }> = {
   idx: { home: 100, peer: 40 }, // ~5 MB of idx packs at the home budget
   data: { home: 100, peer: 40 }, // ~20 MB of data packs
   meta: { home: 80, peer: 30 }, // shards run ~200 KB each — tighter for the same idea
}

// Cache keys are absolute URLs so two roots never collide, but the BOUND must be
// per-root (§5.3): otherwise a peer store's archive walk evicts the home store's
// packs. Group cached keys by matched root first, then series, then apply the
// series budget WITHIN each group — home keeps the roomy budget, peers a tighter
// one. Assets stay one global content-hashed bound (shared-by-accident across
// stores is harmless). Runs only after a successful ONLINE db.gz fetch — an
// offline reader must never lose a cached object it cannot refetch.
// Have any BOUNDED entries been added since the last prune? enforceCacheBounds
// enumerates the whole packs + assets buckets (~800 Request objects, a URL parse
// and a regex per pack), and it rides the db.gz response — which refresh.ts
// re-fetches every 5 minutes for as long as a tab is open. On an idle tab that
// is a full re-walk, every five minutes, to delete nothing. Only a put can push
// a bucket over its budget, and cacheFirst is the sole writer of both; a mounts
// change also re-opens the question, because the per-root grouping the budgets
// are applied within is what changed. Starts true so a fresh worker prunes once
// (a previous lifetime may have grown the bucket).
let cachePutSincePrune = true

async function enforceCacheBounds(): Promise<void> {
   if (!cachePutSincePrune) return
   cachePutSincePrune = false
   try {
      await hydrateRoots()
      const packs = await openCache(PACKS)
      // group[mid][series] = entries; keep the role for the budget choice.
      const group = new Map<string, { role: string; series: Record<string, { req: Request; n: number }[]> }>()
      for (const req of await packs.keys()) {
         const url = new URL(req.url)
         const p = parsePackName(url.pathname)
         if (!p) continue
         const hit = matchRoot(url)
         const mid = hit?.mid ?? "?" // an unmatched cached pack (a since-unmounted root) still gets bounded
         let g = group.get(mid)
         if (!g) {
            g = { role: hit?.role ?? "peer", series: {} }
            group.set(mid, g)
         }
         ;(g.series[p.series] ??= []).push({ req, n: p.n })
      }
      const deletes: Promise<boolean>[] = []
      for (const { role, series } of group.values()) {
         for (const [name, list] of Object.entries(series)) {
            const keep = SERIES_KEEP[name]?.[role === "home" ? "home" : "peer"]
            if (keep === undefined) continue
            for (const e of list.sort((a, b) => b.n - a.n).slice(keep)) deletes.push(packs.delete(e.req))
         }
      }
      const assets = await openCache(ASSETS)
      const assetKeys = await assets.keys()
      for (const req of assetKeys.slice(0, Math.max(0, assetKeys.length - ASSET_KEEP))) deletes.push(assets.delete(req))
      await Promise.all(deletes)
   } catch {
      // best-effort — a failed prune never affects serving
   }
}

async function readMetaNumber(key: string): Promise<number> {
   const cache = await openCache(META)
   const hit = await cache.match(key)
   return hit ? Number(await hit.text()) || 0 : 0
}

async function readMetaNames(key: string): Promise<string[]> {
   const cache = await openCache(META)
   const hit = await cache.match(key)
   if (!hit) return []
   try {
      return (await hit.json()) as string[]
   } catch {
      return []
   }
}

// Best-effort cache reconciliation, and the whole of it (docs/MANIFEST-SPEC.md
// §8.3): gunzip the db.gz body (raw gzip bytes, no Content-Encoding — the same
// manual decompression as data.ts), read the ONE field a v2 root carries that
// moves, and if it moved, adopt the manifest it names:
//
//   evict every cached pack object named by NEITHER the new manifest NOR the
//   previously-adopted one.
//
// One generation of overlap covers a tab mid-swap. This is EXACT — it evicts
// what the store no longer serves and keeps what it does — where the retired
// scheme needed four separate window formulas (a gen purge, a gcs mirror for
// L/d, and LATEST_KEEP cutoffs for h/s) and still had to know the writer's
// runtime --max-deltas. Any failure is swallowed: a malformed root or an
// unreachable manifest must still let db.gz be served.

// The two halves of that reconciliation, split so the periodic warm can put
// work BETWEEN them (cache the new generation's objects before adopting it).
// The fetch path (dbNetworkFirst) runs them back to back, the write half off
// the response the page is waiting on.
interface Adoptable {
   m: number
   // Lazy: only the 12-hourly periodic warm resolves this. The fetch path adopts
   // on every generation change (~5 min with a live tab) and reads `listed`
   // alone, so expanding the full per-series name table there was thousands of
   // string allocations on the db.gz response path for nothing.
   names: () => StoreNames
   listed: string[]
}

// Read half: what this root would adopt, or null when there is genuinely
// NOTHING to adopt (an empty store, or a generation this root already adopted).
// Anything else — an unreachable manifest, one that disagrees with the root
// that named it — THROWS: "nothing to do" and "could not find out" are the same
// non-event to the fetch path (whose catch swallows both), but they are
// opposites to the periodic warm, which must not flip the cached root onto a
// generation it could not read. Caches the manifest as a side effect — work the
// page is about to do anyway.
async function readAdoptable(dbRes: Response, root: Root): Promise<Adoptable | null> {
   const rootDoc = await gunzipJson<Pick<IDBWire, "m">>(dbRes.clone())
   const m = rootDoc.m ?? 0
   // Per-root record (§5.4): a peer's generation change must not touch the
   // home store's adopted-generation number or its cached packs.
   if (m === 0 || m === (await readMetaNumber(metaManKey(root.mid)))) return null

   // Resolve against the ROOT's base (dbRes.url is the db.gz URL, so a
   // same-directory resolve works either way).
   const url = new URL(`manifest/${m}.gz`, dbRes.url)
   const res = await cacheFirst(new Request(url.href, { credentials: root.cred }), PACKS)
   if (!res.ok) throw new Error(`manifest ${m}: ${res.status}`)
   const man = await gunzipJson<IManifestWire>(res.clone())
   if (man.m !== m) throw new Error(`manifest ${m}: names itself ${man.m}`)

   // Every name the generation lists, derived from the names map rather than
   // spelled out per series (see names.ts listedNames): this is the keep-set
   // the eviction below subtracts from, so a series missing here is a series
   // whose objects get thrown away on every adoption. listedNames only ever
   // pushes non-empty strings, so there is nothing to filter out.
   const listed = listedNames(man)
   listed.push(`manifest/${m}.gz`)
   return { m, names: () => manifestNames(man), listed }
}

// Write half: evict what the generation does not name, then record it as
// adopted. Both caches move together — the eviction is what the recorded name
// set describes, so nothing between them may fail.
async function adoptManifest(root: Root, a: Adoptable): Promise<void> {
   // Keep = this generation ∪ the PREVIOUSLY-ADOPTED one. Exactly one
   // generation of overlap, which is what covers a tab mid-swap; the stored
   // set is this generation's alone, or the kept set would only ever grow.
   const keep = new Set<string>([...a.listed, ...(await readMetaNames(metaNamesKey(root.mid)))])

   const packs = await openCache(PACKS)
   await Promise.all(
      (await packs.keys()).map((req) => {
         const reqUrl = new URL(req.url)
         const path = reqUrl.pathname
         if (!parsePackName(path)) return undefined
         // Evict only THIS root's objects: a cached pack under a different
         // mounted root must survive this root's generation change (§5.4).
         // Attributed through matchRoot, the module's one owner of "which root
         // does this URL belong to" — and LONGEST-prefix, which a bare
         // startsWith is not: with a peer mounted under the home root's path
         // (§5.1 allows it), every one of the peer's packs is also a prefix
         // match for home, so home's routine generation change emptied the
         // peer's cache. enforceCacheBounds already attributes them this way.
         const hit = matchRoot(reqUrl)
         if (!hit || hit.mid !== root.mid) return undefined
         // Names are store-relative <series>/<stem>.gz; a cached URL carries
         // whatever prefix the cdn-url adds, so strip the root's own base
         // (§5.1's rule) rather than assuming a two-segment tail.
         if (keep.has(reqUrl.href.slice(hit.base.length))) return undefined
         return packs.delete(req)
      }),
   )

   const meta = await openCache(META)
   await Promise.all([
      meta.put(metaManKey(root.mid), new Response(String(a.m))),
      meta.put(metaNamesKey(root.mid), new Response(JSON.stringify(a.listed))),
   ])
}

// db.gz gets its own network-first variant, which splits the reconciliation
// around its response. The READ half is awaited, so manifest/<m>.gz is cached
// before the page — which asks for it next — gets db.gz. The WRITE half
// (adoptManifest's PACKS walk, evictions and META record) runs after the
// response, under waitUntil: every name is write-once, so it deletes only
// objects named by neither the new generation nor the previous one, and the
// page reading the new generation requests none of those; a put landing after
// its keys() snapshot is never deleted either. (Awaiting it dates from names
// reused with new bytes, when a purge had to land before the page's fetches.)
// Offline (fetch threw) there is nothing to reconcile — no new generation to
// discover, and the cached db.gz/pack pair stays mutually consistent.
//
// validator: an unchanged ETag/Last-Modified against the cached copy means
// unchanged bytes — the same root pointer `m` — so the common no-change load
// skips the gunzip+parse (and the redundant cache.put) on the boot critical
// path; the await stays a cheap header compare. No validator (or a changed
// one) falls through to the full check. The reconciliation is best-effort
// anyway, so trusting the validator weakens nothing.
function validator(r: Response): string | null {
   return r.headers.get("etag") ?? r.headers.get("last-modified")
}

async function dbNetworkFirst(req: Request, event: FetchEvent, root: Root): Promise<Response> {
   const cache = await openCache(PACKS)
   try {
      const res = await fetch(req)
      if (isCacheable(res)) {
         const v = validator(res)
         const prev = v ? await cache.match(req) : undefined
         let a: Adoptable | null = null
         if (!prev || validator(prev) !== v) {
            cache.put(req, res.clone())
            // Best-effort: a failed read leaves the caches as they are.
            a = await readAdoptable(res, root).catch(() => null)
         }
         // The adoption (see above), then the size backstop, which rides the
         // same online-db.gz signal (the packs bucket grows from archive
         // navigation even when db.gz is unchanged) and likewise never deletes
         // a put made after its keys() snapshot. waitUntil keeps the worker
         // alive for both.
         event.waitUntil((a ? adoptManifest(root, a) : Promise.resolve()).catch(() => {}).then(enforceCacheBounds))
      }
      return res
   } catch (err) {
      const hit = await cache.match(req)
      if (hit) return hit
      throw err
   }
}

// --- periodic background sync (PWA5) --------------------------------------
//
// Everything above only runs while a page is running. An installed PWA is
// launched cold — often offline, often hours after the last session — and until
// its first successful online fetch it shows whatever the last session cached.
// `periodicsync` is the one hook a browser offers a CLOSED app: it wakes the
// worker on the browser's own schedule, which is exactly enough to run the
// db.gz path the boot already runs, so the next launch opens on the newest
// generation instead of yesterday's.
//
// Progressive enhancement, end to end. The API is Chromium-only and its
// `periodic-background-sync` permission is granted only to installed apps, so
// an absent API, an absent permission and a rejected registration are all
// silent no-ops — nothing here can fail a boot, and every other engine keeps
// exactly today's behaviour.

// TypeScript ships no lib types for the draft Periodic Background Sync API.
// Declare the two shapes actually touched, narrowly, rather than widening the
// registration to `any` and losing every other check on it.
interface PeriodicSyncManager {
   getTags(): Promise<string[]>
   register(tag: string, options?: { minInterval?: number }): Promise<void>
}
interface PeriodicSyncRegistration extends ServiceWorkerRegistration {
   readonly periodicSync?: PeriodicSyncManager
}
interface PeriodicSyncEvent extends ExtendableEvent {
   readonly tag: string
}

const PERIODIC_TAG = "srr-db-warm"

// 12 hours — a FLOOR, not a schedule. The browser fires these entirely at its
// own discretion (Chromium weighs site engagement and lands a small number of
// wakes a day at best); a minInterval is only a promise not to ask for more.
//
// It is tempting to chase the store's 5-minute commit loop, but this is not
// chasing the store, it is chasing the next LAUNCH: what the warm buys is that
// a cold offline open finds a generation from hours rather than days ago, and
// 1 h would not buy more of that than 12 h does. What it would cost is real —
// a radio wake on a device that may be on battery or a metered link, with no
// user present to want it. A VISIBLE tab already refreshes on focus, on
// reconnect and on a 5-minute heartbeat (refresh.ts); this covers only the
// window where none of those can run, and it should be as cheap as that window
// is long.
const PERIODIC_MIN_INTERVAL = 12 * 60 * 60 * 1000

// Registered from the WORKER, not the page: `periodicSync` hangs off the same
// ServiceWorkerRegistration in both scopes, and registering here keeps the
// whole feature inside the module that implements it. Once per worker lifetime
// — the flag is set before the awaits, so a denied attempt does not repeat
// within this lifetime, while the next worker start retries it. That cadence is
// the point: the permission is granted at INSTALL time, which usually happens
// long after the worker that first activated, and a worker start is the
// cheapest recurring moment at which to notice.
let periodicChecked = false

async function ensurePeriodicSync(): Promise<void> {
   if (periodicChecked) return
   periodicChecked = true
   try {
      const mgr = (sw.registration as PeriodicSyncRegistration).periodicSync
      if (!mgr) return // not Chromium — the feature simply does not exist here
      // Registrations persist across worker restarts, so re-registering an
      // existing tag would only rewrite what is already there.
      if ((await mgr.getTags()).includes(PERIODIC_TAG)) return
      await mgr.register(PERIODIC_TAG, { minInterval: PERIODIC_MIN_INTERVAL })
   } catch {
      // Not installed, permission denied, disabled by policy, storage gone:
      // every one of them means "no background wakes", which is the state this
      // worker was in before. Never a boot error.
   }
}

// One warm of one root, and the ONE place that advances a cached root outside a
// fetch event — so it is the one place that has to honor the header's structural
// invariant by hand. It does that by running the store's own commit discipline
// (docs/MANIFEST-SPEC.md §6.1) on the client: publish the OBJECTS first, flip
// the ROOT last. Concretely:
//
//   fetch db.gz → resolve what it would adopt → cache that generation's
//   boot objects → adopt (evict + record) → cache db.gz → bound the caches
//
// Any failure before the last two steps leaves the cached root exactly where it
// was, pointing at a generation whose objects are still cached and still named
// by the recorded set — i.e. an offline launch is never worse for having tried.
// That is also why the warm must never be "just fetch db.gz": caching a newer
// root alone would leave the next offline launch booting a generation whose idx
// tail it has never seen.
//
// An offline wake (the common case for a device that woke on a timer with no
// connectivity) throws at the first fetch, before anything is written — which is
// what keeps `adoptManifest`'s eviction and `enforceCacheBounds` on their
// documented "successful ONLINE db.gz fetch" trigger.
async function warmRoot(root: Root): Promise<void> {
   const req = new Request(new URL("db.gz", root.base).href, { cache: "no-cache", credentials: root.cred })
   const res = await fetch(req)
   // Same guard the fetch path applies: an opaque (no-CORS) response is
   // unreadable bytes, and caching one would serve a broken hit forever.
   if (!isCacheable(res)) return

   const a = await readAdoptable(res, root)
   if (a) {
      // Sequential on purpose: a background wake has no latency budget, and one
      // request at a time is the politest shape for someone else's radio. The
      // set is a handful of objects (bootWarmNames), and a name already cached
      // costs nothing at all — cacheFirst answers from the bucket.
      for (const name of bootWarmNames(a.names())) {
         const hit = await cacheFirst(new Request(new URL(name, root.base).href, { credentials: root.cred }), PACKS)
         // A 404 mid-warm means this generation is already being swept, or the
         // manifest and the store disagree. Either way: abandon the warm with
         // the root un-flipped rather than adopt a generation we cannot serve.
         if (!hit.ok) throw new Error(`warm: ${name} is not servable`)
      }
      await adoptManifest(root, a)
   }
   // The root flip, last. `a === null` reaches here too — an empty store, or a
   // generation already adopted, both of which have nothing to publish first.
   const cache = await openCache(PACKS)
   await cache.put(req, res)
   await enforceCacheBounds()
}

// Warming is HOME-ONLY, deliberately. The mount table the page posts carries
// roles, not which store is active (§5.1), and a cold launch resolves to the
// home root — so home is the one store a wake can know the next open will want.
// Warming every mount would multiply an unattended wake's cost by N for stores
// the user only reaches by an explicit foreground act; if that ever proves
// wrong, the fix is one more field on the "mounts" message, not a different
// design here. A worker that has never heard from a page falls back to its own
// scope (effectiveRoots), which is the home root of a self-hosted deployment.
async function warmHome(): Promise<void> {
   try {
      await hydrateRoots()
      const home = effectiveRoots().find((r) => r.role === "home")
      if (home) await warmRoot(home)
   } catch {
      // best-effort, like every other cache path here: offline, a 404 mid-warm,
      // a quota error. The store is left as it was and the next wake retries.
   }
}

sw.addEventListener("periodicsync", (event) => {
   const e = event as PeriodicSyncEvent
   if (e.tag !== PERIODIC_TAG) return
   // waitUntil keeps the worker alive for the warm — without it the browser is
   // free to kill it the moment this handler returns.
   e.waitUntil(warmHome())
})

sw.addEventListener("fetch", (event) => {
   const req = event.request
   if (req.method !== "GET") return

   const url = new URL(req.url)

   // The app SHELL always lives at the SW's own origin under its scope,
   // independent of any store root (a peer store never serves the shell).
   const ownScope = url.origin === sw.location.origin && url.pathname.startsWith(SCOPE)
   if (req.mode === "navigate") {
      // A navigation is only ours when it is same-origin under our scope; a
      // cross-origin navigation (opening a peer store's root in a tab) is not.
      if (ownScope) event.respondWith(navigationResponse(req, event))
      return
   }
   if (ownScope && RE_SHELL_HASHED.test(url.pathname)) {
      event.respondWith(cacheFirst(req, SHELL))
      return
   }

   // Store objects: route by the mounted root the URL belongs to (§5.1). This
   // REPLACES the old `url.origin !== sw.location.origin` early-out — the fix for
   // PWA0: the deployed reader's home base (the pack CDN) is cross-origin to its
   // shell origin, so origin-equality never cached a single production pack.
   const hit = matchRoot(url)
   if (!hit) return // under no mounted root — the image proxy, a sibling deploy — untouched

   const path = url.pathname
   if (RE_ASSET.test(path)) event.respondWith(pinnedCacheFirst(req, ASSETS))
   else if (RE_DB.test(path)) event.respondWith(dbNetworkFirst(req, event, hit))
   else if (parsePackName(path)) event.respondWith(pinnedCacheFirst(req, PACKS))
   // everything else (favicon, sourcemaps) under a root → passthrough
})
