// nav/window.ts — the lane window (step-5 design §6; spec §5.2, "The lane
// window"). A view is one lane opened once, and it owns one window that the
// list and the reader share. Every card the view receives stays resident and is
// never replaced by a later page: that is what keeps an unread-only view frozen
// for its lifetime. An ordered view holds its cards in disjoint, id-sorted
// ranges, each with its own more_older / more_newer / newer_unread. ←/→,
// has-left/right and the list's rows read them synchronously, and a page is
// requested only at a range edge, or within EDGE_MARGIN cards of one ahead of
// time.
//
// The window does no I/O of its own and imports none of state, readstate,
// outbox or saved (design §2.2). nav passes them in as WindowDeps, so this
// module builds and tests over the fake server before they exist.
import { makeLRU, POOL_LIMIT, runPool, type LRU } from "../cache"
import type { Anchor, Cursor, LaneSpec, Page, PageReq, WindowDeps } from "../core-types"
import { SAVED_CAP, type ICardWire } from "../format.gen"
import * as model from "../model"
import { shortQuery } from "../search"
import { onChange } from "../signals"
import { shownAt } from "../tier"

// A page is requested when fewer resident cards than this remain between the
// cursor and its range's edge in the direction of travel (spec §5.2: "about 5").
export const EDGE_MARGIN = 5

// The module card cache (§6.6): the last cards any window absorbed, for this
// instance. A source a ★ Saved view copies from, never the store a view reads.
// Each view keeps the cache that was current when it opened, so a page an old
// view absorbs after an instance change never reaches the next one (§15 #21).
export const CARD_CACHE_SIZE = 5_000

// D57: a q of more UTF-8 bytes than this answers 400, so it is never sent.
export const MAX_QUERY_BYTES = 1_024

// Why a search query is never sent — over MAX_QUERY_BYTES, or below the
// 3-letter rule (spec §4.3) — or null when it is. The one spelling of the rule:
// openSearch's empty view and the boot landing's request both ask it.
export function unsentNote(q: string): "long" | "short" | null {
   if (new TextEncoder().encode(q).length > MAX_QUERY_BYTES) return "long"
   if (shortQuery(q)) return "short"
   return null
}

// A card as the view holds it: the wire card plus the rgen of the page that
// delivered it, which is what readstate.effectiveRead compares (§5.1).
export type WindowCard = ICardWire & { rgen: number }

// Reading order. Ordered: back = lower id. ★ Saved: back = the earlier save.
// Search: back = the newer match — a search reads down its newest-first list
// (spec §5.3; D31, D87), over id-ordered pages since D88. Forward is the
// opposite.
export type Dir = "back" | "forward"

// Display order, top → bottom: "up" is toward the top of the list. Ordered and
// search lists show the newest card on top (D87); ★ Saved, the last save.
export type Side = "up" | "down"

// What lies past a row in one display direction: more resident rows, a page to
// fetch first, or the lane's end.
export type Edge = "resident" | "more" | "end"

// Why a search view is empty (§6.6, §9); "" for every other view. A search
// pages like a lane (D88), so no answer is ever partial: no "truncated".
export type SearchNote = "" | "short" | "long" | "timeout"

export interface LaneView {
   readonly spec: LaneSpec
   readonly unread: boolean // the filter this view was opened with, frozen for its lifetime
   // The relevance threshold it was opened with, frozen too (D189):
   // 1..3 lists only the tiers at or above it, 0 every article; ★ Saved's is 0.
   readonly tier: number
   readonly key: string // instance, token, unread, tier, epoch, q, scope — joined by NUL
   readonly dividers: boolean // day dividers: ordered lanes, w: included (RDR-22), and search (D87); not ★ Saved
   readonly note: SearchNote

   // The card the view knows for `id`: a member's, or a search's non-match
   // at-card, which no row holds (operator decision 2026-10-20, amending D88).
   card(id: number): WindowCard | undefined
   isMember(id: number): boolean // resident in this view's order (an ordered lane's inserted at-card counts)
   effectiveRead(id: number): boolean // deps.effectiveRead over the card and its page's rgen

   // The highest id the view holds as a member, −1 when none: a search's newest
   // resident match, which nav steps to from outside it (operator decision
   // 2026-10-20, amending D88).
   highestMember(): number
   // The resident neighbour in reading order; −1 = the lane's end; null = a page
   // is needed first (an open edge, or another range beyond whose distance is
   // unknown). An ordered view, a search's included (D88), answers null for an
   // id it does not hold: one at=<id> page places an ordered lane's (nav's
   // admit); nav answers a search's non-member itself (stepFrom).
   back(id: number): number | null
   forward(id: number): number | null
   // The neighbour, paging as needed (one request per edge, shared); −1 at the
   // end. An ordered view rejects with a RangeError for an id it does not hold:
   // every ordered landing is resident (landing, jump, step).
   step(id: number, dir: Dir, o?: { deadline?: number }): Promise<number>
   compare(a: number, b: number): number // > 0 when a is LATER than b in reading order (§7.3)
   // Makes `id` resident: an at=<id> page absorbed into this view (a #pos,
   // goTo or the player's jump-back on an id the window does not hold). True
   // when `id` is resident afterwards; false when no row has it — or, in a
   // search, when it is no match (its card is known then, never a row).
   jump(id: number, o?: { deadline?: number }): Promise<boolean>
   landing(): number // where an entry lands (§6.4); −1 = empty
   // The next pill (§6.5); from a non-member of a set lane, the whole set. A
   // search's counts down its list, as ★ Saved's does (D88).
   ahead(id: number): number
   lookahead(id: number, dir: Dir, n: number): number[] // resident prefetch targets, nearest first (§6.7)
   // The lane test the pills' subtraction and mark-all-read's `covers` share:
   // by feed for all, f: and t:; by window membership for w:, c: and search (a
   // feed cannot say whether an article is a watch hit, in a branch or a
   // match); membership for ★ Saved. Under a threshold, membership with a
   // shown tier in every lane: a feed cannot say an article's tier either
   // (D189).
   inLane(id: number, feed: number): boolean

   // "The newest card shown" (spec §5.2), mark-all-read's upto (D66-rdr-32): the
   // list reports its top visible row and nav every reader landing; the window
   // keeps the maximum of the ids it holds. A card only paged in never counts.
   noteShown(id: number): void
   newestShown(): number // ordered views; −1 until something was shown, and always for a set lane

   // The list. rows: the resident ids strictly beyond `from` within its range,
   // nearest first. edge: what lies past `from` on that side. page: fetch past
   // the resident edge of `from`'s range; resolves to the number of cards that
   // became resident. pageNewer: an after= page from the top range (gen
   // adoption, pull-to-refresh, the arrivals reopen; spec §5.2).
   seed(cursor: number): number // the cursor when it is a member, else landing()
   rows(from: number, side: Side, max: number): number[]
   edge(from: number, side: Side): Edge
   page(side: Side, from: number): Promise<number>
   arrivals(firstVisible: number): number // the list's arrivals pill (§6.5, RDR-07); 0 for ★ Saved and search
   pageNewer(): Promise<number>

   // Edge-triggered background paging (§6.3): nav calls it after every landing.
   ensureMargin(id: number, dir: Dir): void
   // Makes these ids' cards resident (a ★ Saved row past SAVED_CAP, or saved
   // from a window since closed; §6.6); resolves to how many became resident.
   // Ordered and search views hold every card they order, and answer 0.
   fillCards(ids: readonly number[]): Promise<number>
   // Every card the view holds, in no order: mark-all-read flips the resident
   // ones at once and keeps them on screen as read (D32; nav, 5f.5).
   resident(): readonly WindowCard[]
}

let cache: LRU<WindowCard> = makeLRU<WindowCard>(CARD_CACHE_SIZE)

// An instance change starts an empty card cache for the views opened from now
// on (5b-r): ids are per instance, and a restore or a swapped data dir reuses
// them for other articles (§4.3, D99). Nothing else does: under one instance an
// id is never reused (D130).
onChange(
   () => model.instance(),
   () => {
      cache = makeLRU<WindowCard>(CARD_CACHE_SIZE)
   },
)

// The module card cache's card for `id`, leaving its recency alone: the last
// card any window absorbed for it under this instance. nav's fallback for the
// article on screen when the active view holds no card for it (nav.isShownRead).
export function peekCard(id: number): WindowCard | undefined {
   return cache.peek(id)
}

// One card a view received, stamped with its page's rgen: it goes to the view's
// card cache, and becomes resident unless the view holds it already — a card is
// never replaced, the frozen view (spec §5.2). True when it became resident.
function takeCard(c: ICardWire, rgen: number, cards: Map<number, WindowCard>, cardCache: LRU<WindowCard>): boolean {
   const w = { ...c, rgen }
   cardCache.put(c.id, w)
   if (cards.has(c.id)) return false
   cards.set(c.id, w)
   return true
}

// ── Ranges ────────────────────────────────────────────────────────────────────

// A run of resident ids the window knows to be contiguous in the lane: every
// member between ids[last] and ids[0] was delivered by a page that proved it
// (§6.2).
interface Range {
   ids: number[] // resident ids, DESCENDING (newest first); never empty
   moreOlder: boolean // a member lay strictly below ids[last] when that was decided
   moreNewer: boolean // … strictly above ids[0]
   newerUnread: number // unread members strictly above ids[0], ≤ NEWER_UNREAD_CAP (spec §4.2)
   newerAt: number // deps.clock() when newerUnread was requested (the pills' subtraction, §6.5)
   gen: number // the newest page gen absorbed into it: every id it holds existed by then (coverage)
   olderGen: number // the gen of the page moreOlder came from (insert's tie)
   newerGen: number // … of the page moreNewer, newerUnread and newerAt came from
}

// The id interval a page proves it holds every member of, at the moment it was
// answered: inclusive; −Infinity where a false more_older widens it.
interface Cov {
   lo: number
   hi: number
}

const lowest = (r: Range): number => r.ids[r.ids.length - 1]
const highest = (r: Range): number => r.ids[0]

// The index of `id` in a DESCENDING array, or −1.
function indexDesc(ids: readonly number[], id: number): number {
   let a = 0
   let b = ids.length - 1
   while (a <= b) {
      const m = (a + b) >> 1
      if (ids[m] === id) return m
      if (ids[m] > id) a = m + 1
      else b = m - 1
   }
   return -1
}

// The union of descending id lists, descending, without duplicates. Lists whose
// spans do not overlap (a page extending an edge) just concatenate.
function unionDesc(lists: number[][]): number[] {
   const ls = lists.filter((l) => l.length > 0).sort((x, y) => y[0] - x[0])
   if (ls.every((l, k) => k === 0 || l[0] < ls[k - 1][ls[k - 1].length - 1])) return ls.flat()
   return [...new Set(ls.flat())].sort((x, y) => y - x)
}

function viewKey(spec: LaneSpec, unread: boolean, tier: number): string {
   return [model.instance(), spec.token, unread ? 1 : 0, tier, model.laneEpoch(), spec.q ?? "", spec.scope ?? ""].join(
      "\0",
   )
}

// An ordered view's page request (spec §4.2): its lane token, and for a search
// lane=search with the query and its scope (D88), with the view's threshold
// above 0 (D189). The one spelling the window's pages and nav's
// lane-end request share.
export function pageReq(spec: LaneSpec, unread: boolean, cursor: Cursor, tier = 0): PageReq {
   const r: PageReq = { lane: spec.token, unread, cursor }
   if (tier > 0) r.tier = tier
   if (spec.kind === "search") r.search = { q: spec.q ?? "", scope: spec.scope ?? null }
   return r
}

// The number of ids in a DESCENDING array strictly below `id`.
function belowDesc(ids: readonly number[], id: number): number {
   let a = 0
   let b = ids.length
   while (a < b) {
      const m = (a + b) >> 1
      if (ids[m] < id) b = m
      else a = m + 1
   }
   return ids.length - a
}

// Up to n resident ids beyond `id` in reading order, nearest first: it stops at
// the lane's end and at an edge a page would have to cross.
function lookahead(v: LaneView, id: number, dir: Dir, n: number): number[] {
   const out: number[] = []
   for (let x = id; out.length < n; ) {
      const y = dir === "back" ? v.back(x) : v.forward(x)
      if (y === null || y < 0) break
      out.push(y)
      x = y
   }
   return out
}

// ── The ordered window (all, f:, t:, w:, and search) ──────────────────────────

// Which way a step runs in id order.
type Way = "older" | "newer"

// A search is an ordered window over its matches (D88): the server pages them
// by keyset on id like a lane's members, so the ranges, coverage and edges
// below hold for it unchanged. It READS as its list shows it, newest first
// (spec §5.3: ←/→ and the next pill follow the newest-first order; D31, D87):
// forward is the next OLDER match, paging before=<lowest> past the resident
// bottom; back the next newer one, paging after=<highest> past the top (rows
// there only after a refresh). Its landing is the entry page's newest card and
// its next pill counts down the list. It lists only its matches: an at=<id>
// page's non-match is no row (operator decision 2026-10-20, amending D88). An
// ordered lane reads up its list: forward is the next newer id.
class OrderedWindow implements LaneView {
   readonly spec: LaneSpec
   readonly unread: boolean
   readonly tier: number
   readonly key: string
   readonly dividers = true
   readonly note: SearchNote
   private readonly deps: WindowDeps
   private readonly down: boolean // a search: reading order runs down the list (D88)
   private readonly cards = new Map<number, WindowCard>() // every member's card received (spec §5.2)
   // A search's non-match at-cards: known for the reader's pane — its feed, its
   // flag, its tombstone — never a row, a count or a neighbour (operator
   // decision 2026-10-20, amending D88).
   private readonly outside = new Map<number, WindowCard>()
   private ranges: Range[] = [] // by highest id, descending; spans pairwise disjoint
   private readonly rangeOf = new Map<number, Range>()
   private readonly inflight = new Map<string, Promise<number>>() // one request per cursor
   private readonly cardCache = cache // the module card cache when this view opened
   private entry = -1 // the entry page's newest card, else its at-card; −1 = nothing (§6.4)
   private shown = -1
   private signal: AbortSignal | undefined // a search's (lane-search.ts): every page carries it

   constructor(deps: WindowDeps, spec: LaneSpec, unread: boolean, note: SearchNote = "", tier = 0) {
      this.deps = deps
      this.spec = spec
      this.unread = unread
      this.tier = tier
      this.note = note
      this.down = spec.kind === "search"
      this.key = viewKey(spec, unread, tier)
   }

   card(id: number): WindowCard | undefined {
      return this.cards.get(id) ?? this.outside.get(id)
   }

   isMember(id: number): boolean {
      return this.rangeOf.has(id)
   }

   highestMember(): number {
      const top = this.ranges[0]
      return top === undefined ? -1 : highest(top)
   }

   effectiveRead(id: number): boolean {
      const c = this.card(id)
      return c !== undefined && this.deps.effectiveRead(c, c.rgen)
   }

   back(id: number): number | null {
      return this.neighbour(id, "back")
   }

   forward(id: number): number | null {
      return this.neighbour(id, "forward")
   }

   // Each round either adds members, merges two ranges or closes the edge, so
   // the walk ends (§6.2). A page this step sent that does none of these is an
   // answer the window cannot use, and it is an error rather than an endless
   // loop. A page it only shared (another caller's request at the same cursor)
   // may have been answered before a newer page was absorbed, and so prove
   // nothing new (PROPOSED 5b-b): the next round sends its own.
   async step(id: number, dir: Dir, o?: { deadline?: number }): Promise<number> {
      const way = this.way(dir)
      for (;;) {
         const n = this.neighbour(id, dir)
         if (n !== null) return n
         const r = this.rangeOf.get(id)
         if (r === undefined) throw new RangeError(`lane window: ${id} is not resident in ${this.spec.token}`)
         const cursor: Cursor = way === "older" ? { before: lowest(r) } : { after: highest(r) }
         const own = !this.inflight.has(JSON.stringify(cursor))
         const before = this.progress(id, way)
         await this.fetch(cursor, o)
         if (own && this.progress(id, way) === before)
            throw new Error(`lane window: a page past ${id} in ${this.spec.token} changed nothing`)
      }
   }

   // Id order; reversed in a search, where a later match lies further down its
   // list (D31, D88).
   compare(a: number, b: number): number {
      return this.down ? b - a : a - b
   }

   async jump(id: number, o?: { deadline?: number }): Promise<boolean> {
      if (this.rangeOf.has(id)) return true
      await this.fetch({ at: id }, o)
      return this.rangeOf.has(id)
   }

   // The first card in ascending id order, over the range the entry page made,
   // whose effective flag is unread; else the entry page's newest card. Online
   // with a drained outbox that is the server's first_unread; with queued marks
   // or a stale page it applies the client's knowledge on top (§6.4). A lane
   // that was empty at entry lands in the lowest range a later page brought.
   // A search lands on its entry page's newest card, read or not — the top of
   // its list (D31, D87, D88); one empty at entry, on the newest match a later
   // page brought.
   landing(): number {
      const own = this.rangeOf.get(this.entry)
      if (this.down) return own !== undefined ? this.entry : this.ranges.length > 0 ? highest(this.ranges[0]) : -1
      const r = own ?? this.ranges[this.ranges.length - 1]
      if (r === undefined) return -1
      for (let i = r.ids.length - 1; i >= 0; i--) if (!this.effectiveRead(r.ids[i])) return r.ids[i]
      return own !== undefined ? this.entry : highest(r)
   }

   // The unread cards resident above `id` in its range, plus that range's
   // newer_unread less this reader's own marks above it since it was fetched
   // (§6.5). A range above, if any, is part of newer_unread, never added twice.
   // A search counts down its list instead (D87's countdown, read or not): the
   // resident matches below `id`. That is a count of RESIDENT rows, which grows
   // as older pages load: no total is known (D88 removed the cap, and nothing
   // counts the matches).
   ahead(id: number): number {
      if (this.down) return this.ranges.reduce((n, r) => n + belowDesc(r.ids, id), 0)
      const r = this.rangeOf.get(id)
      if (r === undefined) return 0
      let n = 0
      for (let i = indexDesc(r.ids, id) - 1; i >= 0; i--) if (!this.effectiveRead(r.ids[i])) n++
      return n + Math.max(0, r.newerUnread - this.deps.ownMarksAbove(highest(r), r.newerAt, this.inLane))
   }

   lookahead(id: number, dir: Dir, n: number): number[] {
      return lookahead(this, id, dir, n)
   }

   readonly inLane = (id: number, feed: number): boolean => {
      if (this.tier > 0) {
         // A card can say whether its tier shows; a feed cannot (D189).
         const c = this.cards.get(id)
         return c !== undefined && shownAt(c.tier, this.tier)
      }
      if (this.down) return this.isMember(id) // a feed cannot say whether an article matches (D88)
      const t = this.spec.token
      if (t === "all") return true
      if (t.startsWith("f:")) return feed === Number(t.slice(2))
      if (t.startsWith("t:")) return this.deps.feedTag(feed) === t.slice(2)
      return this.isMember(id)
   }

   noteShown(id: number): void {
      if (this.rangeOf.has(id) && id > this.shown) this.shown = id
   }

   newestShown(): number {
      return this.shown
   }

   seed(cursor: number): number {
      return this.rangeOf.has(cursor) ? cursor : this.landing()
   }

   rows(from: number, side: Side, max: number): number[] {
      const r = this.rangeOf.get(from)
      if (r === undefined || max <= 0) return []
      const i = indexDesc(r.ids, from)
      return side === "down" ? r.ids.slice(i + 1, i + 1 + max) : r.ids.slice(Math.max(0, i - max), i).reverse()
   }

   edge(from: number, side: Side): Edge {
      const r = this.rangeOf.get(from)
      if (r === undefined) return "end"
      const i = indexDesc(r.ids, from)
      if (side === "down" ? i < r.ids.length - 1 : i > 0) return "resident"
      return this.open(r, side === "down" ? "older" : "newer") ? "more" : "end"
   }

   page(side: Side, from: number): Promise<number> {
      const r = this.rangeOf.get(from)
      if (r === undefined) return Promise.resolve(0)
      return this.fetch(side === "down" ? { before: lowest(r) } : { after: highest(r) })
   }

   // Unread lane members above the viewport (RDR-07): the next pill's count,
   // from the top visible row. That keeps both halves of srr's signal: the
   // arrivals paged in silently above the fold, and the unloaded rest that
   // newer_unread adds. A search has none (§6.5): its pill counts down its list.
   arrivals(firstVisible: number): number {
      return this.down ? 0 : this.ahead(firstVisible)
   }

   // An empty window (the lane was empty at entry) asks for the lane's oldest
   // page: at=oldest is the after=−1 that the grammar cannot spell (D57). A
   // search pages newer like any ordered lane (D88).
   pageNewer(): Promise<number> {
      const top = this.ranges[0]
      return this.fetch(top === undefined ? { at: "oldest" } : { after: highest(top) })
   }

   ensureMargin(id: number, dir: Dir): void {
      const r = this.rangeOf.get(id)
      if (r === undefined) return
      const way = this.way(dir)
      const i = indexDesc(r.ids, id)
      const left = way === "older" ? r.ids.length - 1 - i : i
      if (left >= EDGE_MARGIN || !this.open(r, way)) return
      // Background: a failure here is retried by the step that reaches the edge.
      this.fetch(way === "older" ? { before: lowest(r) } : { after: highest(r) }).catch(() => {})
   }

   fillCards(): Promise<number> {
      return Promise.resolve(0)
   }

   // Every member's card received joins a range (absorb), so the cards are the
   // members; a search's non-match at-cards are not among them.
   resident(): readonly WindowCard[] {
      return [...this.cards.values()]
   }

   // The entry page (openOrdered). A search's signal stays with the view, so
   // that the next keystroke's abort reaches every page it still has out
   // (lane-search.ts, D88).
   async enter(anchor: Anchor, o?: { deadline?: number; signal?: AbortSignal }): Promise<void> {
      this.signal = o?.signal
      const cursor: Cursor = { at: anchor }
      const since = this.deps.clock()
      const page = await this.deps.listPage(pageReq(this.spec, this.unread, cursor, this.tier), o)
      this.unlessAborted()
      this.absorb(page, cursor, since)
      this.entry = page.cards[0]?.id ?? ("at" in page && page.at !== null ? page.at.id : -1)
   }

   // ── internals ──────────────────────────────────────────────────────────────

   // A reading direction as a direction in id order: back is older in an
   // ordered lane, newer in a search (spec §5.3, D88).
   private way(dir: Dir): Way {
      return (dir === "back") !== this.down ? "older" : "newer"
   }

   private neighbour(id: number, dir: Dir): number | null {
      const r = this.rangeOf.get(id)
      if (r === undefined) return null
      const way = this.way(dir)
      const j = indexDesc(r.ids, id) + (way === "older" ? 1 : -1)
      if (j >= 0 && j < r.ids.length) return r.ids[j]
      return this.open(r, way) ? null : -1
   }

   // An edge is open when its flag says a member lies beyond it, or when another
   // range lies beyond it: that range's distance is unknown, never proof of an
   // end (§6.2).
   private open(r: Range, way: Way): boolean {
      const k = this.ranges.indexOf(r)
      return way === "older" ? r.moreOlder || k < this.ranges.length - 1 : r.moreNewer || k > 0
   }

   private progress(id: number, way: Way): string {
      const r = this.rangeOf.get(id)
      const flag = r === undefined ? "-" : way === "older" ? r.moreOlder : r.moreNewer
      return `${this.cards.size}:${this.ranges.length}:${flag}`
   }

   // A page answered after the view's signal aborted is never absorbed: its
   // query was superseded, and an answer can outrun the abort — the boot's
   // memoized request carries no signal (Review Focus 3, D88). It rejects with
   // the abort's reason. nav turns a rejection of a landing whose lane a newer
   // entry replaced into SupersededLanding (nav.ts ofLanding), which app's
   // guard drops; a background page's (ensureMargin, pageNewer) is caught.
   private unlessAborted(): void {
      if (this.signal?.aborted) throw this.signal.reason
   }

   // One request per cursor at a time: a step that reaches an edge awaits the
   // background page ensureMargin started there. That page carries no deadline,
   // and its own API_TIMEOUT_MS fits inside the landing budget (§3.3). A view
   // with a note sends nothing: an unsent query, or a search whose entry page
   // timed out, holds no card, and its note is its answer until the query is
   // entered again (D88). A later page's 503 is a page error like any lane's,
   // and the next step or scroll retries it.
   private fetch(cursor: Cursor, o?: { deadline?: number }): Promise<number> {
      if (this.note !== "") return Promise.resolve(0)
      const k = JSON.stringify(cursor)
      let p = this.inflight.get(k)
      if (p === undefined) {
         const since = this.deps.clock()
         const q = this.deps
            .listPage(
               pageReq(this.spec, this.unread, cursor, this.tier),
               this.signal === undefined ? o : { ...o, signal: this.signal },
            )
            .then((page) => {
               this.unlessAborted()
               return this.absorb(page, cursor, since)
            })
         const drop = (): void => {
            if (this.inflight.get(k) === q) this.inflight.delete(k)
         }
         q.then(drop, drop)
         this.inflight.set(k, q)
         p = q
      }
      return p
   }

   // The coverage of one page (§6.2, D66-rdr-28 as amended by PROPOSED 5b-b):
   // at= proves [min, max] of its member cards, before=x proves [min, x − 1] and
   // after=x proves [x + 1, max]. A false more_older widens an at= or before=
   // page down to −∞: no id is ever allocated below an existing one. A false
   // more_newer widens an at= or after= page up only to the highest id it can
   // prove existed when it was answered — its own cards, the at-card, the
   // after= cursor, and the top of every range no newer than its gen — never to
   // +∞: pages can arrive out of answer order, and an id allocated after this
   // page was answered is not covered by it. A category lane also gains and
   // loses members below what a page covered, and so does a lane under a
   // relevance threshold; nav reopens its view when the server's cgen (D136)
   // or tgen (D189) says so.
   private coverage(page: Page, cursor: Cursor): Cov {
      const ids = page.cards.map((c) => c.id)
      const min = ids.length > 0 ? Math.min(...ids) : Infinity
      const max = ids.length > 0 ? Math.max(...ids) : -Infinity
      if ("before" in cursor)
         return { lo: page.more_older ? Math.min(min, cursor.before) : -Infinity, hi: cursor.before - 1 }
      const after = "after" in cursor ? cursor.after : null
      const lo = after !== null ? after + 1 : page.more_older ? min : -Infinity
      let hi = after !== null ? Math.max(max, after) : max
      if (!page.more_newer) {
         hi = Math.max(hi, "at" in page && page.at !== null ? page.at.id : -Infinity)
         for (const r of this.ranges) if (r.gen <= page.gen) hi = Math.max(hi, highest(r))
      }
      return { lo, hi }
   }

   // Absorbs one page (§6.2) and returns how many cards became resident.
   private absorb(page: Page, cursor: Cursor, since: number): number {
      let added = 0
      const take = (c: ICardWire): void => {
         if (takeCard(c, page.rgen, this.cards, this.cardCache)) added++
      }
      for (const c of page.cards) take(c)
      const cov = this.coverage(page, cursor)
      const run: Range = {
         ids: page.cards.map((c) => c.id),
         moreOlder: page.more_older,
         moreNewer: page.more_newer,
         newerUnread: page.newer_unread ?? 0, // before= carries none, and never reaches highest
         newerAt: since,
         gen: page.gen,
         olderGen: page.gen,
         newerGen: page.gen,
      }
      // The at-card: the anchor article's own card, member or not (spec §4.2).
      // An ordered lane inserts a non-member's at its id position; outside the
      // coverage (possible only with a limit of 1) it proves nothing but itself.
      // A search lists only its matches (operator decision 2026-10-20, amending
      // D88): a member anchor is among the page's cards, so an at-card that is
      // not is a non-match, kept outside the rows — never listed, never counted
      // by ahead, never a neighbour — and never replaced, as a card never is.
      const at = "at" in page ? page.at : null
      let alone: Range | null = null
      if (at !== null && !run.ids.includes(at.id)) {
         if (this.down) takeCard(at, page.rgen, this.outside, this.cardCache)
         else {
            take(at)
            if (at.id >= cov.lo && at.id <= cov.hi) run.ids = unionDesc([run.ids, [at.id]])
            else alone = { ...run, ids: [at.id], moreOlder: true, moreNewer: true, newerUnread: 0 }
         }
      }
      this.insert(run, cov)
      if (alone !== null) this.insert(alone, { lo: alone.ids[0], hi: alone.ids[0] })
      model.windowRev.update((n) => n + 1)
      return added
   }

   // Merges `run`, whose ids lie inside `cov`, with every range that coverage
   // reaches: a span that meets it or touches it (integer ids: nothing lies
   // between x and x + 1). Only the incoming page's coverage merges; a resident
   // range's own flags never do, because ids grow after it was fetched
   // (D66-rdr-28). The merged range takes moreOlder from whichever input reaches
   // lowest, and moreNewer, newerUnread, newerAt from whichever reaches highest:
   // the run up to its coverage, a resident range up to its own span. A tie
   // compares the gen of the page each input's flag came from (olderGen,
   // newerGen), never the range's own gen, which a page that did not reach that
   // edge can raise; it goes to the newer page, and to the run on an equal gen.
   // Pages are absorbed out of answer order (PROPOSED 5b-b), so a late page must
   // not overrule an edge that a newer page decided.
   private insert(run: Range, cov: Cov): void {
      const reached = this.ranges.filter((r) => lowest(r) <= cov.hi + 1 && highest(r) >= cov.lo - 1)
      if (run.ids.length === 0 && reached.length === 0) return
      let low: Range = run
      let lowAt = cov.lo
      let high: Range = run
      let highAt = cov.hi
      for (const r of reached) {
         if (lowest(r) < lowAt || (lowest(r) === lowAt && r.olderGen > low.olderGen)) [low, lowAt] = [r, lowest(r)]
         if (highest(r) > highAt || (highest(r) === highAt && r.newerGen > high.newerGen))
            [high, highAt] = [r, highest(r)]
      }
      const merged: Range = {
         ids: unionDesc([run.ids, ...reached.map((r) => r.ids)]),
         moreOlder: low.moreOlder,
         moreNewer: high.moreNewer,
         newerUnread: high.newerUnread,
         newerAt: high.newerAt,
         gen: Math.max(run.gen, ...reached.map((r) => r.gen)),
         olderGen: low.olderGen,
         newerGen: high.newerGen,
      }
      this.ranges = [...this.ranges.filter((r) => !reached.includes(r)), merged].sort((x, y) => highest(y) - highest(x))
      for (const id of merged.ids) this.rangeOf.set(id, merged)
   }
}

// Opens an ordered view (all, f:, t:, w:, or a search: D88) at `anchor`:
// first_unread for a lane entry, newest for a search's (which never filters by
// unread), an id for a #pos (§6.4). The anchor page is its first range; a
// search's signal goes with it to every later page, and the relevance
// threshold `tier` with every page too (D189).
export async function openOrdered(
   deps: WindowDeps,
   spec: LaneSpec,
   unread: boolean,
   anchor: Anchor,
   o?: { deadline?: number; signal?: AbortSignal },
   tier = 0,
): Promise<LaneView> {
   if (spec.kind !== "ordered" && spec.kind !== "search")
      throw new TypeError(`openOrdered: ${spec.kind} is not an ordered lane`)
   const w = new OrderedWindow(deps, spec, unread, "", tier)
   await w.enter(anchor, o)
   return w
}

// ── The set window: ★ Saved (§6.6) ────────────────────────────────────────────

// Reading order over a live list (★ Saved, model.saved): ★ Saved's alone since a
// search became an ordered window (D88). Nothing pages; the cards a view holds
// stay resident for its lifetime. From a non-member — an article the set does
// not hold, which has no place in save order — forward is the landing and back
// the end.
abstract class SetWindow implements LaneView {
   readonly unread = false
   readonly tier = 0 // ★ Saved ignores the threshold (D189)
   readonly dividers = false // save order is cross-time
   readonly note: SearchNote = ""
   readonly spec: LaneSpec
   readonly key: string
   protected readonly deps: WindowDeps
   protected readonly cards = new Map<number, WindowCard>()
   protected readonly cardCache = cache // the module card cache when this view opened
   private memo: { order: readonly number[]; at: Map<number, number> } | null = null

   constructor(deps: WindowDeps, spec: LaneSpec) {
      this.deps = deps
      this.spec = spec
      this.key = viewKey(spec, false, 0)
   }

   protected abstract order(): readonly number[]
   abstract landing(): number
   abstract ensureMargin(id: number, dir: Dir): void
   abstract fillCards(ids: readonly number[]): Promise<number>

   card(id: number): WindowCard | undefined {
      return this.cards.get(id)
   }

   resident(): readonly WindowCard[] {
      return [...this.cards.values()]
   }

   isMember(id: number): boolean {
      return this.index(id) >= 0
   }

   highestMember(): number {
      return this.order().reduce((m, id) => Math.max(m, id), -1)
   }

   effectiveRead(id: number): boolean {
      const c = this.card(id)
      return c !== undefined && this.deps.effectiveRead(c, c.rgen)
   }

   back(id: number): number {
      const i = this.index(id)
      return i <= 0 ? -1 : this.order()[i - 1]
   }

   forward(id: number): number {
      const i = this.index(id)
      if (i < 0) return this.landing()
      const o = this.order()
      return i + 1 < o.length ? o[i + 1] : -1
   }

   step(id: number, dir: Dir): Promise<number> {
      return Promise.resolve(dir === "back" ? this.back(id) : this.forward(id))
   }

   // Save order: a later save is a later member. 0 when either id is not a
   // member: neither is later.
   compare(a: number, b: number): number {
      const [i, j] = [this.index(a), this.index(b)]
      return i < 0 || j < 0 ? 0 : i - j
   }

   async jump(id: number): Promise<boolean> {
      if (!this.isMember(id)) return false
      await this.fillCards([id])
      return true
   }

   // srr's countdown (saved.ts savedAhead): the members after `id`, read or not.
   ahead(id: number): number {
      const i = this.index(id)
      const n = this.order().length
      return i < 0 ? n : n - 1 - i
   }

   lookahead(id: number, dir: Dir, n: number): number[] {
      return lookahead(this, id, dir, n)
   }

   readonly inLane = (id: number): boolean => this.isMember(id)

   noteShown(): void {}

   newestShown(): number {
      return -1
   }

   seed(cursor: number): number {
      return this.isMember(cursor) ? cursor : this.landing()
   }

   rows(from: number, side: Side, max: number): number[] {
      const i = this.index(from)
      if (i < 0 || max <= 0) return []
      const o = this.order()
      // The list's top is the last save.
      return side === "up" ? o.slice(i + 1, i + 1 + max) : o.slice(Math.max(0, i - max), i).reverse()
   }

   edge(from: number, side: Side): Edge {
      return this.rows(from, side, 1).length > 0 ? "resident" : "end"
   }

   page(): Promise<number> {
      return Promise.resolve(0)
   }

   arrivals(): number {
      return 0
   }

   pageNewer(): Promise<number> {
      return Promise.resolve(0)
   }

   protected index(id: number): number {
      const order = this.order()
      if (this.memo?.order !== order) this.memo = { order, at: new Map(order.map((x, i) => [x, i])) }
      return this.memo.at.get(id) ?? -1
   }

   // Every card is resident for the view's lifetime, never replaced, and goes
   // to the view's card cache as well. Bumps model.windowRev.
   protected absorb(cards: readonly ICardWire[], rgen: number): number {
      let added = 0
      for (const c of cards) if (takeCard(c, rgen, this.cards, this.cardCache)) added++
      model.windowRev.update((n) => n + 1)
      return added
   }
}

// ★ Saved: its order is model.saved (state.saved with the outbox's pending
// saved ops replayed, saved.ts), read live, so the view follows the set; only
// its cards are frozen. The window reads the atom rather than saved.ts, which
// it does not import (§2.2). A scoped saved lane (D84, spec.scope = f:<id> |
// t:<tag>) reads the same set filtered to the ids whose feed is in scope: the
// feed comes through deps.savedFeed (−1 = unknown until the next state, never
// in scope), a tag's test through deps.feedTag. Its cards come from the
// unscoped saved list and the per-id lookups exactly as the plain queue's.
class SavedWindow extends SetWindow {
   private listing: Promise<number> | null = null
   private readonly lookups = new Map<number, Promise<void>>()
   private readonly noRow = new Set<number>() // a lookup answered at: null; not asked again in this view
   // One filter per published set AND per adopted state: model.saved dedupes
   // by content, so a state that teaches a save's feed (its `sf`, after an ack
   // carried −1) leaves the array as it was, and only stateRev says it moved.
   private scoped: { of: readonly number[]; rev: number; ids: readonly number[] } | null = null

   protected order(): readonly number[] {
      const all = model.saved()
      const scope = this.spec.scope
      if (scope === null || scope === undefined) return all
      const rev = model.stateRev()
      if (this.scoped?.of !== all || this.scoped.rev !== rev)
         this.scoped = { of: all, rev, ids: all.filter((id) => this.inScope(id, scope)) }
      return this.scoped.ids
   }

   private inScope(id: number, scope: string): boolean {
      const feed = this.deps.savedFeed(id)
      if (feed < 0) return false
      if (scope.startsWith("f:")) return scope === `f:${feed}`
      const tag = this.deps.feedTag(feed)
      return tag !== undefined && scope === `t:${tag}`
   }

   // The view's own card, else its card cache's, copied into the view with no
   // request: from then on it is the view's and survives eviction (§6.6).
   override card(id: number): WindowCard | undefined {
      let c = this.cards.get(id)
      if (c === undefined) {
         c = this.cardCache.peek(id)
         if (c !== undefined) this.cards.set(id, c)
      }
      return c
   }

   // The earliest save whose card is unread, else the earliest save (spec
   // §5.2): srr's queue front.
   landing(): number {
      const o = this.order()
      for (const id of o) {
         const c = this.card(id)
         if (c !== undefined && !this.deps.effectiveRead(c, c.rgen)) return id
      }
      return o[0] ?? -1
   }

   // The refetch rule (spec §5.3): the saved list again only when one of the
   // first SAVED_CAP saves has no card in the view (a save from another device,
   // adopted with a state). nav starts it in the background, like pageNewer.
   // The list answers the SET's first SAVED_CAP saves, so a scoped view asks
   // only for its members among those: a scoped save further down the queue is
   // the per-id lookup's (fillCards), and no list could bring it.
   override pageNewer(): Promise<number> {
      const listed = new Set(model.saved().slice(0, SAVED_CAP))
      const missing = this.order().some((id) => listed.has(id) && this.card(id) === undefined)
      return missing ? this.list() : Promise.resolve(0)
   }

   ensureMargin(id: number, dir: Dir): void {
      void this.fillCards(this.lookahead(id, dir, EDGE_MARGIN))
   }

   // Past SAVED_CAP, or saved from a window since closed: one card lookup per id,
   // at=<id>&limit=1 on all, which answers the card as `at` (D66-rdr-14), at
   // most POOL_LIMIT at a time and once per id. It never rejects.
   async fillCards(ids: readonly number[]): Promise<number> {
      const want = ids.filter((id) => this.card(id) === undefined && !this.noRow.has(id))
      await runPool(want, POOL_LIMIT, (id) => this.lookup(id))
      return want.filter((id) => this.cards.has(id)).length
   }

   // The saved list: on entry, and by the refetch rule. One request at a time.
   list(o?: { deadline?: number }): Promise<number> {
      if (this.listing === null) {
         const p = this.deps.listSaved(o).then((r) => this.absorb(r.cards, r.rgen))
         const done = (): void => {
            if (this.listing === p) this.listing = null
         }
         p.then(done, done)
         this.listing = p
      }
      return this.listing
   }

   private lookup(id: number): Promise<void> {
      let p = this.lookups.get(id)
      if (p === undefined) {
         p = this.deps
            .listPage({ lane: "all", unread: false, cursor: { at: id }, limit: 1 })
            .then((page) => {
               const at = "at" in page ? page.at : null
               if (at !== null && at.id === id) this.absorb([at], page.rgen)
               else this.noRow.add(id)
            })
            .catch(() => {}) // the row stays a skeleton; the next paint asks again
            .finally(() => this.lookups.delete(id))
         this.lookups.set(id, p)
      }
      return p
   }
}

// Opens ★ Saved: the saved list (its first SAVED_CAP cards), in save order —
// the plain queue, or the set scoped to spec.scope's feed or tag (D84); the
// request is the unscoped list either way.
export async function openSaved(deps: WindowDeps, spec: LaneSpec, o?: { deadline?: number }): Promise<LaneView> {
   if (spec.kind !== "saved") throw new TypeError(`openSaved: ${spec.kind} is not the saved lane`)
   const w = new SavedWindow(deps, spec)
   await w.list(o)
   return w
}

// Opens a search view (D88): the ordered window over its matches, at its newest
// match or at a #pos's id, every page carrying the query's signal
// (lane-search.ts). Below the 3-letter rule or over MAX_QUERY_BYTES nothing is
// sent, and the view is empty with its note. The entry page's 503 timeout
// becomes an empty view with the "timeout" note, never a rejection, so it never
// reaches the error popup; a later page's is a page error like any lane's. An
// abort rejects with the transport's own error (or the signal's reason, for an
// answer that outran it), which nav swallows as a superseded landing. `tier`
// is the relevance threshold its pages carry (D189).
export async function openSearch(
   deps: WindowDeps,
   spec: LaneSpec,
   signal: AbortSignal,
   anchor: Anchor = "newest",
   tier = 0,
): Promise<LaneView> {
   if (spec.kind !== "search") throw new TypeError(`openSearch: ${spec.kind} is not a search`)
   const unsent = unsentNote(spec.q ?? "")
   if (unsent !== null) return new OrderedWindow(deps, spec, false, unsent, tier)
   try {
      return await openOrdered(deps, spec, false, anchor, { signal }, tier)
   } catch (e) {
      if (!signal.aborted && isSearchTimeout(e)) return new OrderedWindow(deps, spec, false, "timeout", tier)
      throw e
   }
}

// 503 {"error":"timeout"} (spec §4.3, D55) as api.ts's ApiError carries it: its
// status and its {error} field. Read structurally: the window imports no
// transport.
function isSearchTimeout(e: unknown): boolean {
   if (typeof e !== "object" || e === null) return false
   const x = e as { status?: unknown; error?: unknown }
   return x.status === 503 && x.error === "timeout"
}
