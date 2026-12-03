// state.ts — the resident /api/state, its adoption rules, the one count-apply
// rule, boot, and the request wrappers every read goes through (spec §4.4,
// §5.1; step-5 design §4). It fetches nothing at import (map-data §0.2), and
// imports neither outbox nor readstate: they import it.
import { apiGet, ApiError, keepsQueued, setInstance, type ApiResponse, type Query } from "./api"
import { canonicalUrl } from "./api-url"
import { cachedPromise, makeLRU, type LRU } from "./cache"
import type { Page, PageReq } from "./core-types"
import { API_VERSION, type IArticleWire, type ISetLaneWire, type IStateFeedWire, type IStateWire } from "./format.gen"
import { INSTANCE_KEY } from "./keys"
import * as model from "./model"
import { batch } from "./signals"
import { lsGet, lsSet } from "./storage"

export type { Anchor, Cursor, Page, PageReq } from "./core-types"

// A state feed stamped with its own id (data.ts:445's rule). New code imports
// these explicitly; no ambient type is added (RDR-01).
export type Feed = IStateFeedWire & { id: number }
export interface State extends Omit<IStateWire, "feeds"> {
   readonly feeds: Readonly<Record<number, Feed>>
}

export class TooNewError extends Error {
   readonly v: number
   constructor(v: number) {
      super(`This reader is older than the server (API v${v}, supported v${API_VERSION}) — reload to update.`)
      this.name = "TooNewError"
      this.v = v
   }
}

// A 410 (spec §3.5): the row existed and is gone.
export class GoneError extends Error {
   readonly id: number
   constructor(id: number) {
      super(`article ${id} is no longer stored`)
      this.name = "GoneError"
      this.id = id
   }
}

// A 412: the request named a replaced instance. A refresh is already requested.
export class InstanceChangedError extends Error {
   constructor(what: string) {
      super(`${what}: the server's instance changed`)
      this.name = "InstanceChangedError"
   }
}

// What the boot hash asks for (§4.4); nav.bootLanding(hash) builds it.
export interface BootLanding {
   list?: PageReq | { saved: true }
   listAfter?: Promise<unknown> // an at=first_unread list waits on outbox.drained(DRAIN_WAIT_MS)
   article?: number
}

export type RefreshResult = "unchanged" | "inplace" | "replaced" | "instance"

type Mutable = Omit<IStateWire, "feeds"> & { feeds: Record<number, Feed> }

const ARTICLE_LRU = 32 // parsed articles in memory; the HTTP cache and the SW hold the rest (§16 Q14)

const empty = (): Mutable => ({
   v: API_VERSION,
   instance: "",
   gen: 0,
   rgen: 0,
   fetched_at: 0,
   last_id: -1,
   feeds: {},
   saved: [],
   sf: [],
   watch: {},
   categories: {},
   uncategorized: { total: 0, unread: 0, ut: [0, 0, 0, 0, 0] },
   csort: false,
   cgen: 0,
   tgen: 0,
   rprof: false,
})

let cur: Mutable = empty()
// The resident state: EMPTY until init resolves. Replaced (a new object) on
// another gen or a new instance; updated in place otherwise (§4.2). A restore
// from a `store backup` copy is a new instance (D99), so no drr operation
// lowers gen under one: there is no rollback rule (D130). A copy restored
// any other way keeps the instance and is unsupported (SELF-HOSTING §7).
export let db: State = cur
// countsRgen: the rgen of the counts and `saved` held now. One high-water mark
// orders states, mark responses and saved responses (RDR-05).
let high = 0
let etag: string | null = null
// The boot memo: requests boot sent beside the state, by canonical URL,
// consumed once by the first route (§4.4).
const memo = new Map<string, Promise<unknown>>()
let articles: LRU<Promise<IArticleWire>> = makeLRU(ARTICLE_LRU)
const wanted = new Set<() => void>()

export function instance(): string {
   return cur.instance
}

export function countsRgen(): number {
   return high
}

// ── Requests ──────────────────────────────────────────────────────────────────
// The canonical pair order (D57, D88): lane, q, scope (a search only), unread,
// tier (above 0 only, D189), at|before|after, limit.
function pageQuery(r: PageReq): Query {
   const q: Array<readonly [string, string | number]> = [["lane", r.lane]]
   if (r.search !== undefined) {
      q.push(["q", r.search.q])
      if (r.search.scope !== null) q.push(["scope", r.search.scope])
   }
   q.push(["unread", r.unread ? 1 : 0])
   if (r.tier !== undefined && r.tier > 0) q.push(["tier", r.tier])
   const c = r.cursor
   if ("at" in c) q.push(["at", c.at])
   else if ("before" in c) q.push(["before", c.before])
   else q.push(["after", c.after])
   if (r.limit !== undefined) q.push(["limit", r.limit])
   return q
}

const SAVED: Query = [["lane", "saved"]]

// One GET, with a 412 normalized: a refresh is requested and the caller gets
// InstanceChangedError. `i` undefined = the current instance.
async function get<T>(
   path: string,
   query: Query,
   i: string | undefined,
   o: { deadline?: number; signal?: AbortSignal },
): Promise<T> {
   try {
      return (await apiGet<T>(path, query, { i, deadline: o.deadline, signal: o.signal })).body as T
   } catch (e) {
      if (e instanceof ApiError && e.kind === "http" && e.status === 412) {
         wantRefresh()
         throw new InstanceChangedError(`GET ${path}`)
      }
      throw e
   }
}

async function getArticle(id: number, i: string | undefined, o: { deadline?: number }): Promise<IArticleWire> {
   try {
      return await get<IArticleWire>(`/api/article/${id}`, [], i, o)
   } catch (e) {
      if (e instanceof ApiError && e.kind === "http" && e.status === 410) throw new GoneError(id)
      throw e
   }
}

// A memoized boot request for this URL, consumed once; else a fresh one.
function memoized<T>(path: string, query: Query, make: () => Promise<T>): Promise<T> {
   const key = canonicalUrl(path, query, cur.instance === "" ? null : cur.instance)
   const hit = memo.get(key)
   if (hit === undefined) return make()
   memo.delete(key)
   return hit as Promise<T>
}

// A page, saved or search answer naming a gen above ours: refresh (spec §4.4).
function noteGen(gen: number): void {
   if (cur.instance !== "" && gen > cur.gen) wantRefresh()
}

// One /api/list answer: the boot request when it is memoized, and a gen above
// ours noted.
async function list<T extends { gen: number }>(q: Query, o: { deadline?: number; signal?: AbortSignal }): Promise<T> {
   const p = await memoized("/api/list", q, () => get<T>("/api/list", q, undefined, o))
   noteGen(p.gen)
   return p
}

export async function listPage(r: PageReq, o: { deadline?: number; signal?: AbortSignal } = {}): Promise<Page> {
   return list<Page>(pageQuery(r), o)
}

export async function listSaved(o: { deadline?: number } = {}): Promise<ISetLaneWire> {
   return list<ISetLaneWire>(SAVED, o)
}

// One caller's wait on a shared promise, bounded by its own deadline (D35): a
// timeout when the deadline passes first, at once when it already has (a
// promise that has already settled still wins). The shared promise runs on for
// its other holders.
function within<T>(p: Promise<T>, deadline: number, what: string): Promise<T> {
   let timer: ReturnType<typeof setTimeout> | undefined
   const budget = deadline - Date.now()
   const late =
      budget <= 0
         ? Promise.reject(new ApiError("timeout", 0, `${what}: the deadline had passed`))
         : new Promise<never>((_, reject) => {
              timer = setTimeout(() => reject(new ApiError("timeout", 0, `${what}: timed out`)), budget)
           })
   return Promise.race([p, late]).finally(() => clearTimeout(timer))
}

// The article, from a 32-entry LRU of parsed articles (cleared on an instance
// change: ids are per instance). The browser decodes Content-Encoding: gzip.
// A slot already in flight was armed with its first caller's budget, the full
// API_TIMEOUT_MS for a prefetch, so a caller with a deadline joins it bounded.
export function loadArticle(id: number, o: { deadline?: number } = {}): Promise<IArticleWire> {
   const path = `/api/article/${id}`
   const p = cachedPromise(articles, id, () => memoized(path, [], () => getArticle(id, undefined, o)))
   return o.deadline === undefined ? p : within(p, o.deadline, `GET ${path}`)
}

// Fire-and-forget warm of the article LRU (spec §5.2: bodies ~3 ahead).
export function prefetchArticles(ids: readonly number[]): void {
   for (const id of ids) loadArticle(id).catch(() => {})
}

// ── Change signals ────────────────────────────────────────────────────────────
export function onRefreshWanted(cb: () => void): () => void {
   wanted.add(cb)
   return () => {
      wanted.delete(cb)
   }
}

// Ask refresh.ts for a poll: a gen above ours, or a 412 (here or the outbox's).
export function wantRefresh(): void {
   for (const cb of [...wanted]) cb()
}

// ── Counts ────────────────────────────────────────────────────────────────────
// The one ordering rule (spec §4.4): a state applies when its rgen ≥
// countsRgen, a mark response when its rgen > countsRgen.
function applies(source: "state" | "mark", rgen: number): boolean {
   return source === "state" ? rgen >= high : rgen > high
}

// "No category" in a mark response's `cat` (D136): the sentinel
// branch id, whose counts the state carries as `uncategorized`.
const NO_CATEGORY = -1

// The per-tier unread buckets [unscored, skip, maybe, read, must] of a feed,
// rule or branch (D189).
export type Buckets = IStateFeedWire["ut"]

// A mark response's buckets beside its counts (D189): `ut` by feed,
// `wut` by rule, `cut` by branch (−1 "No category").
export interface MarkBuckets {
   ut?: Readonly<Record<number, Buckets>>
   wut?: Readonly<Record<string, Buckets>>
   cut?: Readonly<Record<number, Buckets>>
}

// The branch a mark response's `cat`/`cut` key names, or undefined.
function branchOf(id: string): { unread: number; ut: Buckets } | undefined {
   return Number(id) === NO_CATEGORY ? cur.uncategorized : cur.categories[Number(id)]
}

// `cat` is a mark response's (D136): branch id → unread, −1 for
// "No category"; a response without it (an older server) moves no branch.
// `b` carries its buckets (D189), each replacing those of the key
// it names under the same rule.
export function applyCounts(
   source: "state" | "mark",
   rgen: number,
   unread: Readonly<Record<number, number>>,
   watch: Readonly<Record<string, number>>,
   cat: Readonly<Record<number, number>> = {},
   b: MarkBuckets = {},
): boolean {
   if (!applies(source, rgen)) return false
   for (const [id, n] of Object.entries(unread)) {
      const f = cur.feeds[Number(id)]
      if (f !== undefined) f.unread = n
   }
   for (const [rule, n] of Object.entries(watch)) {
      const w = cur.watch[rule]
      if (w !== undefined) w.unread = n
   }
   for (const [id, n] of Object.entries(cat)) {
      const c = branchOf(id)
      if (c !== undefined) c.unread = n
   }
   for (const [id, ut] of Object.entries(b.ut ?? {})) {
      const f = cur.feeds[Number(id)]
      if (f !== undefined) f.ut = [...ut]
   }
   for (const [rule, ut] of Object.entries(b.wut ?? {})) {
      const w = cur.watch[rule]
      if (w !== undefined) w.ut = [...ut]
   }
   for (const [id, ut] of Object.entries(b.cut ?? {})) {
      const c = branchOf(id)
      if (c !== undefined) c.ut = [...ut]
   }
   high = rgen
   model.stateRev.update((n) => n + 1)
   return true
}

// A 2xx POST /api/saved: the op lands on db.saved at once and raises
// countsRgen, so a state older than the write cannot drop the star (RDR-05).
// `sf` stays `saved`'s parallel (D84): a save appends −1 (the feed is unknown
// until the next state; saved.ts knows it from the toggle), an unsave removes
// the matching slot.
export function applySavedOp(id: number, saved: boolean, rgen: number): void {
   const i = cur.saved.indexOf(id)
   if (saved && i < 0) {
      cur.saved = [...cur.saved, id]
      cur.sf = [...cur.sf, -1]
   } else if (!saved && i >= 0) {
      cur.saved = cur.saved.filter((_, k) => k !== i)
      cur.sf = cur.sf.filter((_, k) => k !== i)
   }
   high = Math.max(high, rgen)
   model.stateRev.update((n) => n + 1)
}

// The feed of a saved article, from the wire's saved/sf pair (D84): −1 when
// `id` is not saved, or past the shorter array (a server whose sf does not
// pair up with saved must not break the reader), or the slot is no feed id.
export function savedFeedOf(id: number): number {
   const i = cur.saved.indexOf(id)
   if (i < 0 || i >= cur.sf.length) return -1
   const f = cur.sf[i]
   return Number.isSafeInteger(f) && f >= 0 ? f : -1
}

// ── Adoption (§4.2) ───────────────────────────────────────────────────────────
// The category fields (D136) of a server older than this reader's
// API minor read as an empty tree with nothing sorted and no sorter, and a
// server without rprof or tgen as one with no relevance profile and no tier
// written (D189).
function withCategories(s: IStateWire): IStateWire {
   return {
      ...s,
      categories: s.categories ?? {},
      uncategorized: s.uncategorized ?? { total: 0, unread: 0, ut: [0, 0, 0, 0, 0] },
      csort: s.csort ?? false,
      cgen: s.cgen ?? 0,
      tgen: s.tgen ?? 0,
      rprof: s.rprof ?? false,
   }
}

// `sf` is `saved`'s parallel array (D84); a server without it (older than
// this reader's API minor) gives an empty one, so every feed reads as unknown.
function stamp(s: IStateWire): Mutable {
   const feeds: Record<number, Feed> = {}
   for (const [id, f] of Object.entries(s.feeds)) feeds[Number(id)] = { ...f, id: Number(id) }
   return { ...s, feeds, sf: s.sf ?? [] }
}

function replace(next: Mutable): void {
   cur = next
   db = next
}

const HEALTH = ["wm", "ferr", "last_ok", "fail_streak", "last_new", "cb", "ab"] as const

// An unread count and the buckets it sums (D189).
type Unread = { unread: number; ut: Buckets }

// Gives every feed, rule or branch in `dst` the unread count and buckets `src`
// holds for it; one `src` does not hold keeps its own.
function takeUnread(dst: Record<PropertyKey, Unread>, src: Record<PropertyKey, Unread>): void {
   for (const [k, d] of Object.entries(dst)) {
      const from = src[k]
      if (from !== undefined) takeCounts(d, from)
   }
}

// A server older than the buckets sends none: the count moves alone.
function takeCounts(d: Unread, from: Unread): void {
   d.unread = from.unread
   if (from.ut !== undefined) d.ut = [...from.ut]
}

// Gives `dst` the read state `src` holds: every unread count and the saved
// set with its feeds (spec §5.1). A `src` straight off the wire may lack `sf`.
function takeReadState(dst: Mutable, src: IStateWire): void {
   takeUnread(dst.feeds, src.feeds)
   takeUnread(dst.watch, src.watch)
   takeUnread(dst.categories, src.categories)
   takeCounts(dst.uncategorized, src.uncategorized)
   dst.saved = [...src.saved]
   dst.sf = [...(src.sf ?? [])]
}

function adopt(wire: IStateWire, tag: string | null): RefreshResult {
   const s = withCategories(wire)
   etag = tag
   const prev = cur
   if (prev.instance === "" || s.instance !== prev.instance) {
      // Boot, or an instance replacement: everything restarts from this state.
      high = s.rgen
      replace(stamp(s))
      setInstance(s.instance)
      lsSet(INSTANCE_KEY, s.instance)
      if (prev.instance !== "") memo.clear()
      articles = makeLRU(ARTICLE_LRU)
      batch(() => {
         model.instance.set(s.instance)
         model.stateRev.update((n) => n + 1)
      })
      return "instance"
   }
   if (s.gen !== prev.gen) {
      const next = stamp(s)
      if (applies("state", s.rgen)) high = s.rgen
      else {
         // A replacement older than counts we hold keeps the resident read
         // state of every feed, rule and branch both objects hold (spec §5.1).
         takeReadState(next, prev)
      }
      replace(next)
      model.stateRev.update((n) => n + 1)
      return "replaced"
   }
   if (s.rgen === prev.rgen && s.fetched_at === prev.fetched_at) return "unchanged"
   if (applies("state", s.rgen)) {
      takeReadState(prev, s)
      high = s.rgen
   }
   prev.rgen = s.rgen
   prev.fetched_at = s.fetched_at
   prev.csort = s.csort
   prev.cgen = s.cgen
   prev.tgen = s.tgen
   prev.rprof = s.rprof
   for (const [id, f] of Object.entries(prev.feeds)) {
      const inc = s.feeds[Number(id)]
      if (inc === undefined) continue
      const live = f as unknown as Record<string, unknown>
      for (const k of HEALTH) live[k] = inc[k]
   }
   model.stateRev.update((n) => n + 1)
   return "inplace"
}

// A polled state and its ETag, not adopted yet.
export interface Polled {
   readonly body: IStateWire
   readonly etag: string | null
}

// One conditional poll (spec §4.4), adopting nothing: null for a 304.
export async function fetchState(o: { deadline?: number } = {}): Promise<Polled | null> {
   const r = await apiGet<IStateWire>("/api/state", [], {
      i: null,
      ifNoneMatch: etag ?? undefined,
      deadline: o.deadline,
   })
   if (r.body === null) return null
   if (r.body.v > API_VERSION) throw new TooNewError(r.body.v)
   return { body: r.body, etag: r.etag }
}

// Adopts what fetchState answered, synchronously; null is "unchanged". A caller
// with a view to reconcile runs it in one signals.batch with the reconciliation
// (refresh.ts), so no effect sees the state before the view does (D122).
export function adoptState(p: Polled | null): RefreshResult {
   return p === null ? "unchanged" : adopt(p.body, p.etag)
}

// ── Boot (§4.4) ───────────────────────────────────────────────────────────────
// A definitive rejection stays memoized (the first route consumes it without
// asking again): a 410, or an http status the outbox's rule would drop (404,
// 400). Everything else is refetched (RDR-04): a transport failure, a session
// error, a 412, and a 408/409/429/5xx, which is transient by the same rule.
const isAnswer = (e: unknown): boolean =>
   e instanceof GoneError || (e instanceof ApiError && e.kind === "http" && !keepsQueued(e))

function remember(path: string, query: Query, i: string, p: Promise<unknown>): void {
   p.catch(() => {}) // an entry nobody consumes is not an unhandled rejection
   memo.set(canonicalUrl(path, query, i), p)
}

export async function init(landing: BootLanding): Promise<void> {
   const persisted = lsGet(INSTANCE_KEY)
   // No extra header or option: this request matches the shell's preload.
   const statePromise: Promise<ApiResponse<IStateWire>> = apiGet<IStateWire>("/api/state", [], { i: null })
   if (persisted !== "") {
      const l = landing.list
      if (l !== undefined) {
         if ("saved" in l) remember("/api/list", SAVED, persisted, get("/api/list", SAVED, persisted, {}))
         else {
            const q = pageQuery(l)
            const send = (): Promise<Page> => get<Page>("/api/list", q, persisted, {})
            const after = landing.listAfter
            remember("/api/list", q, persisted, after === undefined ? send() : after.then(send, send))
         }
      }
      if (landing.article !== undefined)
         remember(`/api/article/${landing.article}`, [], persisted, getArticle(landing.article, persisted, {}))
   }
   let r: ApiResponse<IStateWire>
   try {
      r = await statePromise
   } catch (e) {
      memo.clear()
      throw e
   }
   const s = r.body as IStateWire
   if (s.v > API_VERSION) {
      memo.clear()
      throw new TooNewError(s.v)
   }
   // Requests naming another instance answer 412 (spec §5.1): drop them.
   if (s.instance !== persisted) memo.clear()
   adopt(s, r.etag)
   const entries = [...memo]
   const results = await Promise.allSettled(entries.map(([, p]) => p))
   results.forEach((res, k) => {
      if (res.status === "rejected" && !isAnswer(res.reason)) memo.delete(entries[k][0])
   })
}

// The first route ran: whatever it did not consume is stale now.
export function bootDone(): void {
   memo.clear()
}
