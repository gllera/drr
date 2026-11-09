// testkit/fake-server.ts — spec §4.2 over plain arrays: the server every
// client-core unit test talks to (step-5 design §13.1). No SQL, no indexes, no
// early exits: a brute-force model, pinned to the real handlers by
// backend/testdata/api-vectors.json (5a.2b), presence rules and statuses
// included. It imports no vitest, so tsconfig.check.json typechecks every DTO
// it builds against format.gen.ts; no bundle entry reaches it.
//
// Two ways in: the typed entry points (list, saved, markRead,
// markLane, setSaved) answer without HTTP, and `fetch` is a fetch the tests
// install with vi.stubGlobal, so api.ts is real in every test that uses it.
import type { Cursor, Page, PageReq } from "../core-types"
import {
   API_VERSION,
   MAX_PAGE_LIMIT,
   NEWER_UNREAD_CAP,
   SAVED_CAP,
   type IArticleWire,
   type ICardWire,
   type ICategoryStateWire,
   type IListAtWire,
   type IListPageWire,
   type IMarkWire,
   type ISavedWire,
   type ISetLaneWire,
   type IStateFeedWire,
   type IStateWire,
   type IWatchStateWire,
} from "../format.gen"
import { fold, queryWords, shortQuery } from "../search"

export const MAX_ID = 2 ** 53 - 1 // D57: the largest id a cursor may name (engine.MaxCursorID)
const MAX_BODY = 8 << 20 // decodeJSON's cap (cmd_serve.go maxRequestBody)
const MAX_Q_BYTES = 1024 // D57
const IMMUTABLE = "private, max-age=31536000, immutable" // D59

export interface FakeArticle {
   id: number
   f: number
   w: number // published, else fetched_at
   t: string
   read: boolean
   saved: number | null // the save sequence; null = not saved
   tier: number | null // the relevance tier 0..3; null = unscored (D189)
   hits: string[] // the watch rules this article hits
   // The category branches it sits in, ancestors included; [−1] = "No
   // category" (sorted into none); [] = never sorted, in no category lane
   // (D136).
   cats: number[]
   body?: IArticleWire // what GET /api/article answers; built from the card when absent
}

// A branch's tree fields; total, unread and its buckets are counted from the
// articles.
export type FakeCategory = Omit<ICategoryStateWire, "total" | "unread" | "ut">

// "No category": the sentinel branch id in `cats`, a mark's `cat` and c:none.
const NO_CATEGORY = -1

// A new article for commit(): every field but the feed has a default.
export type NewArticle = Partial<Omit<FakeArticle, "id">> & { f: number }

// A feed's reader-facing fields; total, unread and its buckets are counted
// from the articles.
export type FakeFeed = Omit<IStateFeedWire, "total" | "unread" | "ut">

// Unread counts by tier bucket: unscored, then each tier 0..3 (D189).
type Buckets = [number, number, number, number, number]

export interface FakeFault {
   status?: number
   contentType?: string // default application/json
   body?: string
   redirected?: boolean
   network?: boolean // fetch rejects
   hang?: boolean // headers, then a body that never arrives and errors when the request aborts
}

// The store a vectors file carries (backend/api_vectors_test.go writes it).
export interface ApiVectorsStore {
   instance: string
   gen: number
   rgen: number
   fetched_at: number
   last_id: number
   feeds: Record<string, FakeFeed>
   watch: Record<string, { since: number }>
   categories: Record<string, FakeCategory & { tier?: number }> // a branch's fixed tier, which the fake never reads
   articles: Array<Omit<FakeArticle, "cats"> & { cats?: number[] }> // no cats: never sorted
}

export interface FakeRequest {
   method: string
   url: string // path + query, as the page sent it
   body?: unknown // a POST's parsed JSON (the raw string when it does not parse)
   keepalive?: boolean
   ifNoneMatch?: string // the poll's validator, as sent
}

interface Answer {
   status: number
   headers: Headers
   body: string
}

type Lane =
   | { kind: "all" }
   | { kind: "f"; id: number }
   | { kind: "t"; tag: string }
   | { kind: "w"; rule: string }
   | { kind: "c"; id: number } // NO_CATEGORY for c:none
   | { kind: "saved" }
   | { kind: "search" }
type Ordered = Exclude<Lane, { kind: "saved" } | { kind: "search" }>

const CANONICAL = /^(0|[1-9][0-9]*)$/

// D57's id grammar: canonical decimal in [0, 2^53 − 1].
export function parseId(s: string): number | null {
   if (!CANONICAL.test(s)) return null
   const n = Number(s)
   return n <= MAX_ID ? n : null
}

// Spec §4.2's token grammar (engine.ParseLane): a token naming nothing is
// valid (an empty lane); only a malformed one is null. "No category" is
// spelled c:none, never c:-1.
function parseLane(tok: string): Lane | null {
   if (tok === "all" || tok === "saved" || tok === "search") return { kind: tok }
   if (tok.startsWith("f:")) {
      const id = parseId(tok.slice(2))
      return id === null ? null : { kind: "f", id }
   }
   if (tok.startsWith("t:") && tok.length > 2) return { kind: "t", tag: tok.slice(2) }
   if (tok.startsWith("w:") && tok.length > 2) return { kind: "w", rule: tok.slice(2) }
   if (tok === "c:none") return { kind: "c", id: NO_CATEGORY }
   if (tok.startsWith("c:")) {
      const id = parseId(tok.slice(2))
      return id === null ? null : { kind: "c", id }
   }
   return null
}

const ordered = (l: Lane | null): l is Ordered => l !== null && l.kind !== "saved" && l.kind !== "search"

// engine.BuildMatch's semantics (spec §4.3), through the search leaf's own
// rule rather than a restatement of it (5c's handoff): null for a query with
// no long word (shortQuery), else its folded words, the last one a prefix only
// when it is long itself.
export function buildMatch(q: string): { words: string[]; prefix: boolean } | null {
   if (shortQuery(q)) return null
   const words = [...queryWords(q)]
   return { words, prefix: !shortQuery(words[words.length - 1]) }
}

const card = (a: FakeArticle): ICardWire => ({ id: a.id, f: a.f, w: a.w, t: a.t, read: a.read, tier: a.tier })

const TIER_MUST = 3

// GET /api/list's tier= (D189): 0..3 in canonical decimal, absent 0.
const TIER = /^[0-3]$/
const tierError = (v: unknown): string => `tier must be 0 to ${TIER_MUST}, not ${JSON.stringify(String(v))}`

// Whether a is shown under the threshold `tier`: 0 shows every article; 1..3
// only those scored at or above it, never an unscored one.
const shownAt = (tier: number, a: FakeArticle): boolean => tier === 0 || (a.tier !== null && a.tier >= tier)

// The unread buckets of rows: [unscored, skip, maybe, read, must].
function buckets(rows: readonly FakeArticle[]): Buckets {
   const b: Buckets = [0, 0, 0, 0, 0]
   for (const a of rows) if (!a.read) b[a.tier === null ? 0 : a.tier + 1]++
   return b
}

const emptyFeed = (): FakeFeed => ({
   title: "",
   url: "",
   tag: "",
   nt: false,
   exp: 0,
   wm: 0,
   ferr: "",
   last_ok: 0,
   fail_streak: 0,
   last_new: 0,
   cb: 0,
   ab: 0,
})

function answer(status: number, body: string, headers: Record<string, string>): Answer {
   return { status, headers: new Headers(headers), body }
}
const json = (status: number, value: unknown, cache?: string): Answer =>
   answer(status, JSON.stringify(value), {
      "Content-Type": "application/json",
      ...(cache === undefined ? {} : { "Cache-Control": cache }),
   })
const fail = (status: number, error: string, cache?: string): Answer => json(status, { error }, cache)
const text = (status: number, body: string): Answer =>
   answer(status, body, { "Content-Type": "text/plain; charset=utf-8" })

// RFC 9110 weak comparison (D60): `*`, a comma list, W/ stripped on both sides.
function etagMatches(header: string | null, etag: string): boolean {
   if (header === null) return false
   const bare = (t: string): string => t.trim().replace(/^W\//, "")
   return header.split(",").some((t) => t.trim() === "*" || bare(t) === bare(etag))
}

const abortReason = (s: AbortSignal): unknown =>
   s.reason ?? new DOMException("The operation was aborted.", "AbortError")
const nullBodyStatus = (s: number): boolean => s === 101 || s === 204 || s === 205 || s === 304

export class FakeServer {
   instance = "inst-1"
   gen = 1
   rgen = 1
   fetchedAt = 1_700_000_000
   lastId = -1
   feeds = new Map<number, FakeFeed>()
   watch = new Map<string, { since: number }>()
   categories = new Map<number, FakeCategory>() // the live branches
   csort = false // GET /api/state's csort: a sorter runs
   cgen = 0 // the category-membership generation (sort)
   tgen = 0 // the tier generation (sort's tiers, D189)
   private profile = "" // the relevance profile (setProfile); the state's rprof says whether one is set (D189)
   articles: FakeArticle[] = [] // id ascending; ids may skip (gaps)
   requests: FakeRequest[] = []
   private faults: Array<{ route: RegExp; fault: FakeFault; times: number }> = []
   private holds: Array<{ route: RegExp; released: boolean; waiting: Array<() => void> }> = []
   private reimports = 1

   static fromDump(d: ApiVectorsStore): FakeServer {
      const s = new FakeServer()
      s.instance = d.instance
      s.gen = d.gen
      s.rgen = d.rgen
      s.fetchedAt = d.fetched_at
      s.lastId = d.last_id
      for (const [id, f] of Object.entries(d.feeds)) s.feeds.set(Number(id), { ...f })
      for (const [name, r] of Object.entries(d.watch)) s.watch.set(name, { since: r.since })
      for (const [id, c] of Object.entries(d.categories))
         s.categories.set(Number(id), { name: c.name, parent: c.parent, pos: c.pos })
      s.articles = d.articles
         .map((a) => ({ ...a, hits: [...a.hits], cats: [...(a.cats ?? [])] }))
         .sort((x, y) => x.id - y.id)
      return s
   }

   // ── Seeding (no gen bump: the store a test starts from) ─────────────────────
   feed(id: number, f: Partial<FakeFeed> = {}): this {
      this.feeds.set(id, { ...emptyFeed(), url: `https://feed${id}.example/rss`, title: `Feed ${id}`, ...f })
      return this
   }

   rule(name: string, since = this.fetchedAt): this {
      this.watch.set(name, { since })
      return this
   }

   // A live branch: `parent` −1 is the top level, `pos` its place among its
   // siblings.
   category(id: number, name: string, parent = NO_CATEGORY, pos = 0): this {
      this.categories.set(id, { name, parent, pos })
      return this
   }

   // ── Writes the tests stage between requests ────────────────────────────────
   // A fetch commit: the next ids (the store's first is 0, D42), gen and
   // fetched_at bumped once.
   commit(cards: readonly NewArticle[]): number[] {
      this.gen++
      this.fetchedAt++
      return cards.map((c) => {
         const a: FakeArticle = {
            t: "",
            w: this.fetchedAt,
            read: false,
            saved: null,
            tier: null,
            hits: [],
            cats: [],
            ...c,
            id: ++this.lastId,
         }
         this.articles.push(a)
         return a.id
      })
   }

   // Expiry: the rows go (a later GET answers 410), gen bumped.
   delete(ids: readonly number[]): void {
      const gone = new Set(ids)
      this.articles = this.articles.filter((a) => !gone.has(a.id))
      this.gen++
   }

   // A sorting write (engine.ApplySorts): each article's hits become the named
   // branches the fake lists, with their ancestors, or "No category" when
   // none is left, and its tier becomes the verdict's when it carries one
   // (none leaves it as it is, D189); an id with no row is
   // skipped. gen moves when any article's hits or tier changed; cgen when a
   // changed hit set's article id is at or below the highest id holding any
   // hit when the write starts (D136: the reader's lane window sees a change
   // above that by paging newer); tgen when any tier changed, at any id (a
   // thresholded lane's members change wherever the article sits).
   sort(verdicts: ReadonlyArray<{ id: number; cats: readonly number[]; tier?: number }>): void {
      const held = this.articles.filter((a) => a.cats.length > 0).map((a) => a.id)
      const top = held.length > 0 ? Math.max(...held) : null
      let changed = false
      let reached = false
      let retiered = false
      for (const v of verdicts) {
         const a = this.articles.find((x) => x.id === v.id)
         if (a === undefined) continue
         const cats = new Set<number>()
         for (const c of v.cats)
            for (let up = c; this.categories.has(up) && !cats.has(up); up = this.categories.get(up)!.parent)
               cats.add(up)
         const next = cats.size > 0 ? [...cats].sort((x, y) => x - y) : [NO_CATEGORY]
         if (next.length !== a.cats.length || next.some((c, k) => c !== a.cats[k])) {
            a.cats = next
            changed = true
            if (top !== null && a.id <= top) reached = true
         }
         if (v.tier !== undefined && v.tier !== a.tier) {
            a.tier = v.tier
            changed = true
            retiered = true
         }
      }
      if (changed) this.gen++
      if (reached) this.cgen++
      if (retiered) this.tgen++
   }

   // The relevance profile (engine.SetProfile): trimmed, "" clears it. Any
   // change moves gen, setting (a tree edit) and clearing (rprof flips)
   // alike, so the state's ETag moves with rprof as the real handler's does;
   // the same value moves nothing (D189).
   setProfile(v: string): void {
      const next = v.trim()
      if (next === this.profile) return
      this.profile = next
      this.gen++
   }

   // A new instance over the same ids, as a restore or a swapped data dir is;
   // the fake restarts its counters.
   reimport(): void {
      this.instance = `inst-${++this.reimports}`
      this.gen = 1
      this.rgen = 1
   }

   failNext(route: RegExp, fault: FakeFault, times = 1): void {
      this.faults.push({ route, fault, times })
   }

   // Holds every request matching `route` (tested against "METHOD /path?query")
   // until release(); each is answered at release time, from the store as it is
   // then — a page answered after a commit.
   hold(route: RegExp): { release(): void } {
      const h = { route, released: false, waiting: [] as Array<() => void> }
      this.holds.push(h)
      return {
         release: () => {
            h.released = true
            for (const w of h.waiting.splice(0)) w()
         },
      }
   }

   // ── The typed entry points (no HTTP, no `i`) ───────────────────────────────
   state(): IStateWire {
      const feeds: Record<number, IStateFeedWire> = {}
      for (const [id, f] of this.feeds) {
         const own = this.articles.filter((a) => a.f === id)
         feeds[id] = { ...f, total: own.length, unread: own.filter((a) => !a.read).length, ut: buckets(own) }
      }
      const watch: Record<string, IWatchStateWire> = {}
      for (const [name, r] of this.watch) {
         const hits = this.articles.filter((a) => a.hits.includes(name))
         watch[name] = {
            total: hits.length,
            unread: hits.filter((a) => !a.read).length,
            ut: buckets(hits),
            since: r.since,
         }
      }
      const counts = (id: number) => {
         const members = this.articles.filter((a) => a.cats.includes(id))
         return { total: members.length, unread: members.filter((a) => !a.read).length, ut: buckets(members) }
      }
      const categories: Record<number, ICategoryStateWire> = {}
      for (const [id, c] of this.categories) categories[id] = { ...c, ...counts(id) }
      return {
         v: API_VERSION,
         instance: this.instance,
         gen: this.gen,
         rgen: this.rgen,
         fetched_at: this.fetchedAt,
         last_id: this.lastId,
         feeds,
         saved: this.savedRows().map((a) => a.id),
         sf: this.savedRows().map((a) => a.f),
         watch,
         categories,
         uncategorized: counts(NO_CATEGORY),
         csort: this.csort,
         cgen: this.cgen,
         tgen: this.tgen,
         rprof: this.profile !== "",
      }
   }

   // The real handler's tag: instance, gen, rgen, fetched_at and whether a
   // sorter runs (csort, D136). The reader treats it as opaque. rprof moves
   // it through gen (setProfile), as on the real server, whose tag has no
   // rprof part: the vectors compare the two tags byte for byte.
   etag(): string {
      return `"${this.instance}.${this.gen}.${this.rgen}.${this.fetchedAt}.${this.csort ? 1 : 0}"`
   }

   // A PageReq, or any limit 1..MAX_PAGE_LIMIT (the client only ever sends 1).
   // A search is a page request of lane=search (D88): the page algorithm over
   // the scope's members that match, newest first like any lane. `tier` is the
   // threshold, 0 (or absent) none (D189).
   list(r: Omit<PageReq, "limit"> & { limit?: number; tier?: number }): Page {
      const limit = r.limit ?? MAX_PAGE_LIMIT
      const tier = r.tier ?? 0
      if (r.lane === "search") {
         if (r.search === undefined) throw new Error("a search page request carries its search")
         const m = new TextEncoder().encode(r.search.q).length > MAX_Q_BYTES ? null : buildMatch(r.search.q)
         if (m === null) throw new Error("a search needs a word of 3 or more letters, in at most 1,024 bytes")
         if ("at" in r.cursor && r.cursor.at === "first_unread") throw new Error("a search has no first_unread anchor")
         const scope = parseLane(r.search.scope ?? "all")
         if (!ordered(scope)) throw new Error(`not an ordered scope: ${r.search.scope}`)
         return this.page(scope, false, tier, r.cursor, limit, this.matcher(m))
      }
      const lane = parseLane(r.lane)
      if (!ordered(lane)) throw new Error(`not an ordered lane token: ${r.lane}`)
      return this.page(lane, r.unread, tier, r.cursor, limit)
   }

   saved(): ISetLaneWire {
      const rows = this.savedRows()
      return {
         gen: this.gen,
         rgen: this.rgen,
         cards: rows.slice(0, SAVED_CAP).map(card),
         truncated: rows.length > SAVED_CAP,
      }
   }

   // POST /api/read (D52, D64): unknown ids ignored; rgen bumped even when
   // nothing flips; the counts of every feed, rule and live branch owning or
   // holding a named id that has a row, "No category" included.
   markRead(ids: readonly number[], read: boolean): IMarkWire {
      const named = new Set(ids)
      const rows = this.articles.filter((a) => named.has(a.id))
      const changed = rows.filter((a) => a.read !== read).map((a) => a.id)
      for (const a of rows) a.read = read
      this.rgen++
      return this.marked(
         changed,
         new Set(rows.map((a) => a.f)),
         new Set(rows.flatMap((a) => a.hits)),
         new Set(rows.flatMap((a) => a.cats)),
      )
   }

   // POST /api/read/lane (spec §4.2, D64): every unread member ≤ upto; every
   // feed's, rule's and live branch's count, and "No category"'s. A token
   // naming nothing is a no-op. Under a threshold, tier 1..3, only the
   // members at or above it are marked: what the lane shows (D189).
   markLane(token: string, upto: number, tier = 0): IMarkWire {
      const lane = parseLane(token)
      if (!ordered(lane)) throw new Error(`not an ordered lane token: ${token}`)
      const changed: number[] = []
      for (const a of this.articles)
         if (a.id <= upto && !a.read && this.member(lane, a) && shownAt(tier, a)) {
            a.read = true
            changed.push(a.id)
         }
      this.rgen++
      return this.marked(
         changed,
         new Set(this.feeds.keys()),
         new Set(this.watch.keys()),
         new Set([NO_CATEGORY, ...this.categories.keys()]),
      )
   }

   // POST /api/saved: null when `saved: true` names an id with no row (the
   // 404, which writes nothing). Re-saving keeps the place; unsaving an unsaved
   // or unknown id is a no-op that still bumps rgen.
   setSaved(id: number, saved: boolean): ISavedWire | null {
      const row = this.articles.find((a) => a.id === id)
      if (saved && row === undefined) return null
      if (row !== undefined) {
         if (!saved) row.saved = null
         else if (row.saved === null) row.saved = Math.max(0, ...this.articles.map((a) => a.saved ?? 0)) + 1
      }
      this.rgen++
      return { rgen: this.rgen }
   }

   // ── HTTP ───────────────────────────────────────────────────────────────────
   // The real mux's order: method (405) → `i` (400/412) → the JSON body
   // (415/413/400) → the handler. `body` is the raw request body.
   handle(method: string, url: URL, body: string | null, headers: Headers): Answer {
      const path = url.pathname
      const q = url.searchParams
      if (path === "/api/state") {
         if (method !== "GET") return text(405, "Method Not Allowed\n")
         const tag = this.etag()
         if (etagMatches(headers.get("If-None-Match"), tag))
            return answer(304, "", { ETag: tag, "Cache-Control": "no-cache" })
         return answer(200, JSON.stringify(this.state()), {
            "Content-Type": "application/json",
            "Cache-Control": "no-cache",
            ETag: tag,
         })
      }
      const article = /^\/api\/article\/([^/]+)$/.exec(path)
      const route =
         path === "/api/list"
            ? "GET"
            : article !== null
              ? "GET"
              : path === "/api/read" || path === "/api/read/lane" || path === "/api/saved"
                ? "POST"
                : null
      if (route === null) return text(404, "404 page not found\n")
      if (method !== route) return text(405, "Method Not Allowed\n")
      const i = q.get("i") ?? ""
      if (i === "") return fail(400, "missing i")
      if (i !== this.instance) return fail(412, "instance")
      if (route === "GET") return article !== null ? this.getArticle(article[1]) : this.getList(q)
      const ct = (headers.get("Content-Type") ?? "").split(";")[0].trim().toLowerCase()
      if (ct !== "application/json") return fail(415, "request body must be Content-Type: application/json")
      const raw = body ?? ""
      if (new TextEncoder().encode(raw).length > MAX_BODY) return fail(413, "request body over 8 MiB")
      let v: unknown
      try {
         v = JSON.parse(raw)
      } catch {
         return fail(400, "decode request body")
      }
      const o = (v !== null && typeof v === "object" ? v : {}) as Record<string, unknown>
      if (path === "/api/read") {
         if (!Array.isArray(o.ids) || !o.ids.every((n) => Number.isInteger(n)) || typeof o.read !== "boolean")
            return fail(400, "ids and read are required")
         return json(200, this.markRead(o.ids as number[], o.read), "no-store")
      }
      if (path === "/api/read/lane") {
         const lane = typeof o.lane === "string" ? parseLane(o.lane) : null
         if (!ordered(lane) || !Number.isInteger(o.upto)) return fail(400, "an ordered lane and upto are required")
         const tier = o.tier ?? 0
         if (!Number.isInteger(tier)) return fail(400, "decode request body")
         if ((tier as number) < 0 || (tier as number) > TIER_MUST) return fail(400, tierError(tier))
         return json(200, this.markLane(o.lane as string, o.upto as number, tier as number), "no-store")
      }
      if (!Number.isInteger(o.id) || typeof o.saved !== "boolean") return fail(400, "id and saved are required")
      const r = this.setSaved(o.id as number, o.saved)
      return r === null ? fail(404, "not found", "no-store") : json(200, r, "no-store")
   }

   // The fetch adapter. The quirks of the test environment's undici Response:
   // `redirected` and `url` are read-only (set with defineProperty); a 304 has a
   // null body; a relative URL resolves against location.href.
   fetch: typeof fetch = async (input, init) => {
      const raw = typeof input === "string" ? input : input instanceof URL ? input.href : input.url
      const url = new URL(raw, typeof location === "undefined" ? "http://localhost/" : location.href)
      const method = (init?.method ?? "GET").toUpperCase()
      const headers = new Headers(init?.headers)
      const body = typeof init?.body === "string" ? init.body : null
      const signal = init?.signal ?? undefined
      const path = url.pathname + url.search
      const req: FakeRequest = { method, url: path }
      if (body !== null) {
         try {
            req.body = JSON.parse(body)
         } catch {
            req.body = body
         }
      }
      if (init?.keepalive) req.keepalive = true
      const inm = headers.get("If-None-Match")
      if (inm !== null) req.ifNoneMatch = inm
      this.requests.push(req)
      if (signal?.aborted) throw abortReason(signal)
      const key = `${method} ${path}`
      const held = this.holds.find((h) => !h.released && h.route.test(key))
      if (held !== undefined)
         await new Promise<void>((resolve, reject) => {
            held.waiting.push(resolve)
            signal?.addEventListener("abort", () => reject(abortReason(signal)))
         })
      const fault = this.takeFault(key)
      if (fault?.network) throw new TypeError("Failed to fetch")
      if (fault?.hang) return hanging(signal)
      const a =
         fault?.status !== undefined
            ? answer(fault.status, fault.body ?? "", { "Content-Type": fault.contentType ?? "application/json" })
            : this.handle(method, url, body, headers)
      const res = new Response(nullBodyStatus(a.status) ? null : a.body, { status: a.status, headers: a.headers })
      if (fault?.redirected) {
         Object.defineProperty(res, "redirected", { value: true })
         Object.defineProperty(res, "url", { value: new URL("/login", url).href })
      }
      return res
   }

   // ── internals ──────────────────────────────────────────────────────────────
   private takeFault(key: string): FakeFault | undefined {
      const k = this.faults.findIndex((f) => f.route.test(key))
      if (k < 0) return undefined
      const f = this.faults[k]
      if (--f.times <= 0) this.faults.splice(k, 1)
      return f.fault
   }

   private savedRows(): FakeArticle[] {
      return this.articles.filter((a) => a.saved !== null).sort((x, y) => (x.saved ?? 0) - (y.saved ?? 0))
   }

   private member(l: Ordered, a: FakeArticle): boolean {
      switch (l.kind) {
         case "all":
            return true
         case "f":
            return a.f === l.id
         case "t":
            return this.feeds.get(a.f)?.tag === l.tag
         case "w":
            return this.watch.has(l.rule) && a.hits.includes(l.rule)
         case "c":
            return this.exists(l) && a.cats.includes(l.id)
      }
   }

   private exists(l: Ordered): boolean {
      switch (l.kind) {
         case "all":
            return true
         case "f":
            return this.feeds.has(l.id)
         case "t":
            return [...this.feeds.values()].some((f) => f.tag === l.tag)
         case "w":
            return this.watch.has(l.rule)
         case "c":
            return l.id === NO_CATEGORY || this.categories.has(l.id)
      }
   }

   // A mark's answer: rgen, the flips, and the unread count and its buckets
   // (D189) of each feed, live rule and live branch or "No
   // category" named.
   private marked(changed: number[], feeds: Set<number>, rules: Set<string>, cats: Set<number>): IMarkWire {
      const out: IMarkWire = { rgen: this.rgen, changed, unread: {}, ut: {}, watch: {}, wut: {}, cat: {}, cut: {} }
      for (const id of feeds) {
         const own = this.articles.filter((a) => a.f === id)
         out.unread[id] = own.filter((a) => !a.read).length
         out.ut[id] = buckets(own)
      }
      for (const r of rules) {
         if (!this.watch.has(r)) continue
         const hits = this.articles.filter((a) => a.hits.includes(r))
         out.watch[r] = hits.filter((a) => !a.read).length
         out.wut[r] = buckets(hits)
      }
      for (const id of cats) {
         if (!this.exists({ kind: "c", id })) continue
         const members = this.articles.filter((a) => a.cats.includes(id))
         out.cat[id] = members.filter((a) => !a.read).length
         out.cut[id] = buckets(members)
      }
      return out
   }

   // engine.BuildMatch's title test: every word a whole token, the last a prefix
   // when it is long itself (spec §4.3).
   private matcher(m: { words: string[]; prefix: boolean }): (a: FakeArticle) => boolean {
      const last = m.words.length - 1
      return (a) => {
         const tokens = fold(a.t).split(" ")
         return m.words.every((w, k) => tokens.some((t) => t === w || (k === last && m.prefix && t.startsWith(w))))
      }
   }

   // The page algorithm (step-3 design §3.3), over the lane's members in id
   // order; `inSet` narrows them to a search's matches (D88), and `tier` to
   // those shown under the threshold (D189), for every count and
   // flag of the page alike.
   private page(
      lane: Ordered,
      unread: boolean,
      tier: number,
      cursor: Cursor,
      L: number,
      inSet: (a: FakeArticle) => boolean = () => true,
   ): Page {
      const shown = (a: FakeArticle): boolean => this.member(lane, a) && inSet(a) && shownAt(tier, a)
      const m = this.articles.filter((a) => shown(a) && (!unread || !a.read))
      const below = (x: number, n: number): FakeArticle[] =>
         m
            .filter((a) => a.id < x)
            .reverse()
            .slice(0, n)
      const above = (x: number, n: number): FakeArticle[] => m.filter((a) => a.id > x).slice(0, n)
      // Unread shown members above `id` whatever the request's unread filter,
      // capped.
      const newerUnread = (id: number): number =>
         Math.min(NEWER_UNREAD_CAP, this.articles.filter((a) => a.id > id && !a.read && shown(a)).length)
      const { gen, rgen } = this
      const before = (x: number): IListPageWire => {
         const B = below(x, L + 1)
         const cards = B.slice(0, L)
         return {
            gen,
            rgen,
            cards: cards.map(card),
            more_older: B.length > L,
            more_newer: cards.length > 0 && above(cards[0].id, 1).length > 0,
         }
      }
      const after = (x: number): IListPageWire & { newer_unread: number } => {
         const A = above(x, L + 1)
         const cards = A.slice(0, L).reverse()
         return {
            gen,
            rgen,
            cards: cards.map(card),
            more_older: cards.length > 0 && below(cards[cards.length - 1].id, 1).length > 0,
            more_newer: A.length > L,
            newer_unread: cards.length > 0 ? newerUnread(cards[0].id) : 0,
         }
      }
      if ("before" in cursor) return before(cursor.before)
      if ("after" in cursor) return after(cursor.after)
      const newest = (): IListAtWire => {
         const p = before(MAX_ID + 1)
         return { ...p, at: p.cards[0] ?? null, newer_unread: 0 }
      }
      let a: number
      if (cursor.at === "newest") return newest()
      if (cursor.at === "oldest") {
         const p = after(-1)
         return { ...p, at: p.cards[p.cards.length - 1] ?? null }
      }
      if (cursor.at === "first_unread") {
         const first = this.articles.find((x) => !x.read && shown(x))
         if (first === undefined) return newest()
         a = first.id
      } else a = cursor.at
      // "Up to ceil(limit/2) at or below the anchor and the rest above; when one
      // side has fewer, the other side fills the shortfall" (spec §4.2).
      const B = below(a + 1, L + 1)
      const A = above(a, L + 1)
      const nb = Math.min(B.length, Math.max(Math.ceil(L / 2), L - A.length))
      const na = Math.min(A.length, L - nb)
      const cards = [...A.slice(0, na).reverse(), ...B.slice(0, nb)]
      let at: ICardWire | null
      if (B.length > 0 && B[0].id === a) at = card(B[0])
      else if (B.length === 0 && A.length === 0 && !this.exists(lane)) at = null
      else {
         const row = this.articles.find((x) => x.id === a)
         at = row === undefined ? null : card(row)
      }
      return {
         gen,
         rgen,
         cards: cards.map(card),
         at,
         more_older: B.length > nb,
         more_newer: A.length > na,
         newer_unread: cards.length > 0 ? newerUnread(cards[0].id) : 0,
      }
   }

   private getList(q: URLSearchParams): Answer {
      const lane = parseLane(q.get("lane") ?? "")
      if (lane === null) return fail(400, "invalid lane")
      if (lane.kind === "saved")
         return q.has("tier") ? fail(400, "the saved lane takes no tier") : json(200, this.saved(), "no-store")
      let inSet: ((a: FakeArticle) => boolean) | undefined
      let scoped: Ordered | undefined
      if (lane.kind === "search") {
         const query = q.get("q")
         const m = query === null || new TextEncoder().encode(query).length > MAX_Q_BYTES ? null : buildMatch(query)
         if (m === null) return fail(400, "a search needs a word of 3 or more letters")
         const scope = parseLane(q.get("scope") || "all")
         if (!ordered(scope)) return fail(400, "invalid scope")
         inSet = this.matcher(m)
         scoped = scope
      }
      const u = q.get("unread")
      if (u !== null && u !== "0" && u !== "1") return fail(400, "unread must be 0 or 1")
      const tv = q.get("tier")
      if (tv !== null && !TIER.test(tv)) return fail(400, tierError(tv))
      const tier = tv === null ? 0 : Number(tv)
      if (inSet !== undefined && u === "1") return fail(400, "a search ignores unread")
      const named = (["at", "before", "after"] as const).filter((k) => q.has(k))
      if (named.length !== 1) return fail(400, "exactly one of at, before, after")
      const v = q.get(named[0]) ?? ""
      let cursor: Cursor
      if (named[0] === "at" && (v === "newest" || v === "oldest" || v === "first_unread")) cursor = { at: v }
      else {
         const id = parseId(v)
         if (id === null) return fail(400, `invalid ${named[0]}`)
         cursor = named[0] === "at" ? { at: id } : named[0] === "before" ? { before: id } : { after: id }
      }
      const l = q.get("limit")
      const limit = l === null ? MAX_PAGE_LIMIT : /^[0-9]+$/.test(l) ? Number(l) : 0
      if (limit < 1 || limit > MAX_PAGE_LIMIT) return fail(400, "limit outside 1..100")
      if (inSet !== undefined && scoped !== undefined) {
         if ("at" in cursor && cursor.at === "first_unread") return fail(400, "a search has no first_unread anchor")
         return json(200, this.page(scoped, false, tier, cursor, limit, inSet), "no-store")
      }
      if (!ordered(lane)) return fail(400, "invalid lane")
      return json(200, this.page(lane, u === "1", tier, cursor, limit), "no-store")
   }

   private getArticle(seg: string): Answer {
      const id = parseId(seg)
      if (id === null) return fail(400, "invalid article id")
      const row = this.articles.find((a) => a.id === id)
      if (row === undefined)
         return id <= this.lastId ? fail(410, "gone", "no-store") : fail(404, "not found", "no-store")
      const body: IArticleWire = row.body ?? { f: row.f, a: row.w, ...(row.t === "" ? {} : { t: row.t }), c: "" }
      return json(200, body, IMMUTABLE)
   }
}

// Headers now, then a body that never arrives and errors once the request is
// aborted: the transport's "timer armed over the body" rule is exercised.
function hanging(signal?: AbortSignal): Response {
   const stream = new ReadableStream<Uint8Array>({
      start(c) {
         signal?.addEventListener("abort", () => c.error(abortReason(signal)))
      },
   })
   return new Response(stream, { status: 200, headers: { "Content-Type": "application/json" } })
}
