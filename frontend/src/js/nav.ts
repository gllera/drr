// nav.ts — navigation over the lane window (step-5 design §7). nav owns WHICH
// lane is active, the view it is opened over, the cursor, and the landing
// rules. The view (nav/window.ts) answers every ordering question
// synchronously and pages at its edges; state.ts sends every request;
// readstate.ts knows every read flag; saved.ts owns the ★ Saved set; route.ts
// the hash grammar. nav is DOM-free: the one DOM-touching concern, the media
// prefetch, is prefetch.ts's.
//
// Every export is design §7.8's, window-backed. The static reader's compat
// shims, which kept every surface compiling until its own rewrite, are gone.
import { isAbort } from "./api"
import type { Anchor, LaneSpec, WindowDeps } from "./core-types"
import * as data from "./data"
import type { IArticleWire } from "./format.gen"
import { CATEGORY_MODE_KEY, MIN_TIER_KEY, UNREAD_ONLY_KEY } from "./keys"
import * as model from "./model"
import {
   CATEGORY_PREFIX,
   categoryIdOf,
   emptyView,
   isCategoryKey,
   isWatchKey,
   labelFor,
   SEARCH_PREFIX,
   WATCH_PREFIX,
   type Lane,
} from "./nav/lane"
import { ghostAhead, ghostNeighbour } from "./nav/lane-saved"
import { abortSearch, openSearchLane, reopenSearchLane, searchSignal } from "./nav/lane-search"
import { makeLane, sameLane } from "./nav/make-lane"
import {
   openOrdered,
   openSaved,
   pageReq,
   peekCard,
   unsentNote,
   type Dir,
   type LaneView,
   type WindowCard,
} from "./nav/window"
import * as outbox from "./outbox"
import { abortPrefetch, prefetchTarget, releasePrefetch, schedulePrefetch } from "./prefetch"
import * as readstate from "./readstate"
import {
   feedIdOf,
   hashPos,
   isPosInt,
   laneOf,
   parseHashTokens,
   tokensSuffix as encodeTokens,
   updateHash as writeHash,
} from "./route"
import {
   clearSavedGhost,
   isSaved,
   SAVED_TOKEN,
   savedCount,
   savedCountOf,
   savedFeed,
   toggleSaved as toggleSavedSet,
} from "./saved"
import { batch, onChange, untracked } from "./signals"
import * as state from "./state"
import { lsGet, lsSet } from "./storage"
import { effectiveThreshold, shownAt, TIER_MUST } from "./tier"
import { DRAIN_WAIT_MS, LANDING_BUDGET_MS } from "./timing"

export { CATEGORY_PREFIX, isCategoryKey, isWatchKey, SEARCH_PREFIX, WATCH_PREFIX } from "./nav/lane"
export { publishSaved } from "./saved"
export { feedIdOf, hashPos, isPosInt, isSaved, parseHashTokens, SAVED_TOKEN, savedCount, savedCountOf }
// The badges (spec §4.4): the applied counts ± the queued read entries;
// watch and category badges are applied counts only.
export { allUnread, categoryUnread, feedUnread, tagUnread, watchUnread } from "./readstate"
export type { LaneView } from "./nav/window"

// ── The cursor ───────────────────────────────────────────────────────────────
// The article on screen and its feed (−1 = none), in model.cursor, written only
// here. Read UNTRACKED: nav runs inside effects (chromeOf, the badges), and
// a nav read must never subscribe the effect that called it.
function cursorChron(): number {
   return untracked(() => model.cursor()).chron
}

// Unread-only: a device-local preference (model.unreadOnly, written only
// here). An ordered view is opened with it and keeps it for its lifetime: the
// frozen view (spec §5.2).
model.unreadOnly.set(lsGet(UNREAD_ONLY_KEY) === "1")

export function isUnreadOnly(): boolean {
   return untracked(() => model.unreadOnly())
}
export function setUnreadOnly(on: boolean) {
   // Both states persist explicitly ("1"/"0"): an absent key means "never
   // chosen", which app.ts reads as the unread-only default on first run.
   lsSet(UNREAD_ONLY_KEY, on ? "1" : "0")
   model.unreadOnly.set(on)
}

// Category mode (D136): a device-local preference like unread-only
// (model.categoryMode, written only here). It changes which lanes the sheet
// lists and the rotation visits, never the lane on screen.
model.categoryMode.set(lsGet(CATEGORY_MODE_KEY) === "1")

export function isCategoryMode(): boolean {
   return untracked(() => model.categoryMode())
}
export function setCategoryMode(on: boolean) {
   lsSet(CATEGORY_MODE_KEY, on ? "1" : "0")
   model.categoryMode.set(on)
}

// The relevance threshold (D189): a device-local preference like
// unread-only (model.minTier, written only here), 0..3 where 0 shows every
// article. It takes effect only while the state says a profile is set
// (readstate.threshold), and the stored value survives a profile cleared and
// set again. An ordered view and a search are opened with the effective one and
// keep it for their lifetime, as they keep the unread filter; ★ Saved ignores it.
model.minTier.set(storedTier(lsGet(MIN_TIER_KEY)))

function storedTier(v: string | null): number {
   return v !== null && /^[0-3]$/.test(v) ? Number(v) : 0
}

// The effective threshold: the stored one with a profile set, else 0.
export function minTier(): number {
   return readstate.threshold()
}
// A non-integer is no threshold and changes nothing; an integer is clamped
// to 0..3 (D189).
export function setMinTier(t: number) {
   if (!Number.isInteger(t)) return
   const n = Math.min(Math.max(t, 0), TIER_MUST)
   lsSet(MIN_TIER_KEY, String(n))
   model.minTier.set(n)
}
// The lane sheet's button, strictest first (D194): All → Must read →
// Worth reading → Maybe → All.
export function cycleMinTier() {
   setMinTier((untracked(() => model.minTier()) + TIER_MUST) % (TIER_MUST + 1))
}

// ── The active lane and its view ─────────────────────────────────────────────
// One record per explicit entry (§7.2): the lane, the filter it was entered
// with, the laneEpoch it bumped, and its view once a command opened it. A
// record is replaced, never reused, so `a !== active` is "superseded"; a
// category lane's or a thresholded lane's reopen (onStoreRefreshed) is no entry, and swaps the view
// inside its record. `placing` is the id chromeOf asked the view to place (an
// at=<id> page, so it asks once per id), null for none. `cgen` is the
// category-membership generation the view was opened under, `reopening` the
// reopen out, null for none, and `replaced` every view a reopen replaced in
// this record (D136). `tier` is the effective relevance threshold it was
// entered with, and `tgen` the tier generation the view was opened under
// (D189).
interface Active {
   readonly lane: Lane
   readonly unread: boolean
   readonly tier: number
   epoch: number
   view: LaneView | null
   opening: Promise<LaneView> | null
   placing: number | null
   cgen: number
   tgen: number
   reopening: Reopening | null
   readonly replaced: WeakSet<LaneView>
}

// A lane's reopen out (reopen): the adopted state it is out for, and
// its settling — once it replaced the view, failed, or gave way to a newer
// one; a failed open settles it too, without a rejection.
interface Reopening {
   readonly of: data.State
   readonly done: Promise<void>
}

// The requests a view sends, wired to the real core (design §6.1): the window
// imports none of state, readstate or outbox.
const deps: WindowDeps = {
   listPage: (r, o) => state.listPage(r, o),
   listSaved: (o) => state.listSaved(o),
   effectiveRead: (card, rgen) => readstate.effectiveRead(card, rgen),
   ownMarksAbove: (id, since, inLane) => readstate.ownMarksAbove(id, since, inLane),
   clock: () => outbox.clock(),
   feedTag: (f) => data.db.feeds[f]?.tag,
   savedFeed: (id) => savedFeed(id),
}

// The boot lane is an EMPTY all until a route resolves the real one: the state
// is not installed when this module evaluates.
let active: Active = record(makeLane([]), 0)

function record(lane: Lane, epoch: number): Active {
   return {
      lane,
      unread: isUnreadOnly(),
      tier: minTier(),
      epoch,
      view: null,
      opening: null,
      placing: null,
      cgen: 0,
      tgen: 0,
      reopening: null,
      replaced: new WeakSet(),
   }
}

// An explicit entry (§7.2): a pick, a cycle, a back/forward step onto ANOTHER
// lane, a Show-read flip, a search keystroke, an instance change. It bumps
// model.laneEpoch (which every view's key carries) and starts a record with no
// view: the next command opens one.
function enter(lane: Lane): Active {
   if (active.lane.spec.kind === "search") abortSearch()
   const epoch = untracked(() => model.laneEpoch()) + 1
   // The record first: an effect the atoms below wake reads the new lane.
   active = record(lane, epoch)
   batch(() => {
      model.laneEpoch.set(epoch)
      model.laneTokens.set([...lane.tokens])
   })
   return active
}

// A landing whose lane was superseded while it awaited (a newer entry, an
// instance change). It commits nothing; app.ts's guard drops it silently
// (isStaleLanding).
class SupersededLanding extends Error {
   constructor() {
      super("the lane changed while this landing was in flight")
      this.name = "SupersededLanding"
   }
}

// What app.ts's guard drops silently: a landing a newer entry superseded, a
// request that named a replaced instance (the instance hook re-routes, §8.2),
// and an abort (api.isAbort): the next keystroke or a lane change aborts every
// page a search has out (D88), and a list page that rejects so while the list's
// token is still current (the list unmounted behind the reader) reaches the
// same popup path. An abort is the reader's own decision, never an error.
export function isStaleLanding(e: unknown): boolean {
   return e instanceof SupersededLanding || e instanceof data.InstanceChangedError || isAbort(e)
}

// A reading step with no member beyond the cursor in its direction: the
// lane's end (design §6.1). It is no failure: a chrome armed before the end
// was known (chromeOf's fallback while a placing page is out, or after it
// failed) steps into it. app.ts's guard answers it as a disabled arrow does,
// with the margin bell (laneEndSide), never the error popup.
class LaneEnd extends Error {
   readonly side: "prev" | "next"
   constructor(side: "prev" | "next") {
      super(`no ${side === "prev" ? "left" : "right"} match`)
      this.name = "LaneEnd"
      this.side = side
   }
}

// The side whose end a step ran into, or null for any other rejection.
export function laneEndSide(e: unknown): "prev" | "next" | null {
   return e instanceof LaneEnd ? e.side : null
}

// One nav command's whole network chain shares one deadline (D35, §3.3).
function budget(): number {
   return Date.now() + LANDING_BUDGET_MS
}

// A lane's view, opened: an ordered lane at first_unread after the outbox
// drained (§5.3), or at the anchor a #pos asks for; ★ Saved with its saved
// list; search with its query, at its newest match or the #pos's anchor (D88).
// Both ordered kinds carry the record's threshold; ★ Saved none (D189).
async function openLane(a: Active, o: { deadline: number; anchor?: Anchor }): Promise<LaneView> {
   const spec = a.lane.spec
   const anchor = o.anchor ?? "first_unread"
   if (spec.kind === "saved") return openSaved(deps, spec, { deadline: o.deadline })
   if (spec.kind === "search") return openSearchLane(deps, spec, o.anchor ?? "newest", a.tier)
   if (anchor === "first_unread") await outbox.drained(Math.min(DRAIN_WAIT_MS, o.deadline - Date.now()))
   return openOrdered(deps, spec, a.unread, anchor, { deadline: o.deadline }, a.tier)
}

// Open `a`'s view, or share the open already under way. It records the
// category-membership generation (D136) and the tier generation
// (D189) the open starts under.
// Holding the active lane's view moves model.viewOpened: nav.view() answers
// from it from then on (D126).
function openView(a: Active, o: { deadline: number; anchor?: Anchor }): Promise<LaneView> {
   if (a.view !== null) return Promise.resolve(a.view)
   if (a.opening === null) {
      a.cgen = data.categoryGen()
      a.tgen = data.tierGen()
      const p = openLane(a, o)
      a.opening = p
      p.then(
         (v) => {
            if (a.opening !== p) return
            a.view = v
            if (a === active) model.viewOpened.update((n) => n + 1)
         },
         () => {
            if (a.opening === p) a.opening = null
         },
      )
   }
   return a.opening
}

// One await of `a`'s landing: a rejection after a newer entry replaced `a` is
// SupersededLanding. The next keystroke aborts every page a query's view has
// out — its entry page, a step's, an admit's, an e's (D88) — and a page that
// answered after the abort rejects too (window.ts unlessAborted): that is the
// newer entry's doing, not an error of this landing's (§6.6), and app's guard
// drops it silently.
async function ofLanding<T>(a: Active, p: Promise<T>): Promise<T> {
   try {
      return await p
   } catch (e) {
      if (a !== active) throw new SupersededLanding()
      throw e
   }
}

// A landing's view: `a`'s, or SupersededLanding when a newer entry replaced
// `a` while it opened, whether the open resolved or rejected meanwhile.
async function viewOf(a: Active, o: { deadline: number; anchor?: Anchor }): Promise<LaneView> {
   const v = await ofLanding(a, openView(a, o))
   if (a !== active) throw new SupersededLanding()
   return v
}

// The current lane's view for the surfaces that follow the lane rather than
// land in it (the list's anchor, the chrome): a lane replaced mid-open, or a
// superseded query's aborted request, gives way to the lane that replaced it.
async function currentView(): Promise<LaneView> {
   for (;;) {
      const a = active
      try {
         const v = await openView(a, { deadline: budget() })
         if (a === active) return v
      } catch (e) {
         if (a === active) throw e
      }
   }
}

// The active view, or a view over nothing while none is open (boot, right
// after an explicit entry). Synchronous: the list rows, the pager's preview and
// the pills read it.
export function view(): LaneView {
   return active.view ?? emptyView(active.lane.spec)
}

export function isOrderedLane(): boolean {
   return active.lane.spec.kind === "ordered"
}
// The lane's API token: all | f:<id> | t:<tag> | w:<rule> | c:<id> | c:none |
// saved | search.
export function laneToken(): string {
   return active.lane.spec.token
}

// Whether one at=<id> page places an id the view does not hold: the ordered
// lanes and a search, both ordered windows (D88; spec §4.2: `at` carries the
// article's own card, member or not). An ordered lane inserts that card at its
// id position, so any id it is asked about gets a row there. A search lists
// only its matches (operator decision 2026-10-20, amending D88): only a match
// becomes a row, and an id is asked about only when a navigation names it — a
// #pos, goTo, the player's jump-back, the q/e ends — never for the cursor's
// step or chrome (outsideSearch). ★ Saved answers its own non-members (§6.1).
function byId(spec: LaneSpec): boolean {
   return spec.kind !== "saved"
}

// A cursor a search does not list: a non-match (the pane a query left in
// place, §7.5; a #pos's; the player's), or a match deeper than the resident
// pages, which the reader does not ask about. It is shown, never stepped
// from: ← has nothing and → is the newest match, as D87's Next went to the top
// result (operator decision 2026-10-20, amending D88).
function outsideSearch(v: LaneView, id: number): boolean {
   return v.spec.kind === "search" && !v.isMember(id)
}

// A search's newest match when the view holds it: the top resident match with
// nothing newer beyond it. −1 when the view holds no match (the search has
// none); null when a newer one may lie past the resident top (a view entered at
// a #pos's id), which laneEnd's at=newest finds.
function newestMatch(v: LaneView): number | null {
   const top = v.highestMember()
   if (top === -1) return -1
   return v.back(top) === -1 ? top : null
}

// ── Reading order over a view ────────────────────────────────────────────────
// `id`'s neighbour: the ★ Saved ghost first (lane-saved.ts), then the view.
// null = a page is needed — which is also an ordered view's answer for an id it
// does not hold (§7.7: a null counts as a neighbour), since one at=<id> page
// places it (stepFrom). A set view answers its own non-members (§6.1), and nav
// a search's: no ←, → the newest match (outsideSearch).
function neighbour(v: LaneView, id: number, dir: Dir): number | null {
   const g = ghostNeighbour(v, id, dir)
   if (g !== null) return g
   if (outsideSearch(v, id)) return dir === "back" ? -1 : newestMatch(v)
   return dir === "back" ? v.back(id) : v.forward(id)
}

// The neighbour, paging when the view needs a page (one per edge, shared).
//
// An ordered view's non-member is still an article with an id position in the
// lane: one read since this unread view opened (a Show-read flip under split
// keeps the pane's article), a #pos's, a pane left by another lane. Its at-card
// places it there (spec §4.2, §6.2), and the step goes on in reading order
// (§6.1) — never to the lane's landing, which sent → from a read article back
// to the first unread. Only an id no row has falls back: forward is the
// landing, back the end, as a set view answers its own non-members.
//
// A search's non-member is no step target and asks nothing about itself
// (operator decision 2026-10-20, amending D88): → is the newest match, fetched
// as q fetches it (laneEnd "first") when the view does not hold it — a view
// entered at a #pos's id — and ← the end (neighbour).
async function stepFrom(v: LaneView, id: number, dir: Dir, deadline?: number): Promise<number> {
   const n = neighbour(v, id, dir)
   if (n !== null) return n
   if (outsideSearch(v, id)) return laneEnd(v, "first", deadline)
   if (v.spec.kind === "ordered" && !v.isMember(id)) {
      if (!(await admit(v, id, deadline))) return dir === "back" ? -1 : v.landing()
      const m = neighbour(v, id, dir)
      if (m !== null) return m
   }
   return v.step(id, dir, { deadline })
}

// The next pill's count: the ghost's countdown, else the view's (§6.5). From
// outside a search, → is its newest resident match, so the pill counts it and
// every match below it — every resident match, as a set view counts its whole
// set from a non-member (operator decision 2026-10-20, amending D88).
function aheadOf(v: LaneView, id: number): number {
   if (outsideSearch(v, id)) {
      const top = v.highestMember()
      return top === -1 ? 0 : 1 + v.ahead(top)
   }
   return ghostAhead(v, id) ?? v.ahead(id)
}

// The bodies a landing on `id` warms, nearest first: the view's lookahead in
// the direction of travel (§6.7). From outside a search the view holds no
// neighbour of `id`, so it warms Next's target — the newest match — and on from
// there, as D87's set view warmed its landing (operator decision 2026-10-20).
function lookaheadOf(v: LaneView, id: number, dir: Dir, n: number): number[] {
   if (!outsideSearch(v, id)) return v.lookahead(id, dir, n)
   const first = neighbour(v, id, dir)
   return first === null || first < 0 ? [] : [first, ...v.lookahead(first, dir, n - 1)]
}

// The reader chrome, synchronously over the view (§7.7): has-left/right from
// the neighbours (a null counts: a page will answer), the pill from the view.
function chromeFor(v: LaneView, id: number): IChrome {
   return {
      has_left: neighbour(v, id, "back") !== -1,
      has_right: neighbour(v, id, "forward") !== -1,
      right_count: aheadOf(v, id),
   }
}

function showFeed(article: IArticleWire, v: LaneView, id: number): IShowFeed {
   return { article, ...chromeFor(v, id) }
}

// ── Landings ──────────────────────────────────────────────────────────────────
// One rule for the marks (spec 2026-10-19, D79): every landing that shows an
// article's body marks it read at once — a list row, ←/→, the pager, q/e, a
// restored #pos, the player's jump-back, Next from the placeholder. There is
// no landing class that shows without marking. A lane entry shows no article:
// it lands on the not-started placeholder (cursor −1, Next armed with the
// backlog), and so does every fallback for a target the view cannot hold.
// `replace` writes the hash with replaceState.
export interface Landing {
   replace?: boolean
}

// The internal half of a landing: its record, its view, its deadline, the
// hash mode and the direction of travel (prefetch and paging look ahead).
interface Committed {
   a: Active
   v: LaneView
   deadline: number
   replace: boolean
   dir: Dir
}

// A 410 on an article the view holds (spec §3.5: the row existed and is
// gone): the card still knows its feed, date and title. `c` is absent at
// runtime, as srr's compaction tombstone's was, which article-view renders as
// "This article is no longer stored" (RDR-10). IArticleWire.c is typed
// string; the cast is deliberate.
function tombstone(card: WindowCard): IArticleWire {
   return { f: card.f, a: card.w, t: card.t, c: undefined as unknown as string }
}

// Only a tombstone lacks `c`: the API sends every field (D56).
function isTombstone(article: IArticleWire): boolean {
   return (article.c as string | undefined) === undefined
}

// The article a landing shows is marked read, now (§7.3). Only an article
// whose effective flag is unread is recorded: re-reading never queues, so a
// restored #pos of an article shown before costs nothing, and `u` on the
// article on screen sticks until a landing shows it again. An id the view
// holds no card for (a ★ Saved row past SAVED_CAP, a save adopted with a
// state) is recorded as unread, as markRead records it (feed −1: no badge
// moves until the next state): effectiveRead is false there. The card's tier
// rides the mark, for the badges under a threshold (D189).
function markShown(v: LaneView, id: number): void {
   const card = v.card(id)
   readstate.mark([{ id, f: card?.f ?? -1, tier: card?.tier, read: v.effectiveRead(id) }], true)
}

// The article for a landing: its body, or its tombstone when it answered 410
// and the view holds its card. Without a card a 410 is the caller's: every
// landing target is a card the view holds (§7.6).
async function articleOf(v: LaneView, id: number, deadline?: number): Promise<IArticleWire> {
   try {
      return await data.loadArticle(id, { deadline })
   } catch (e) {
      const card = v.card(id)
      if (!(e instanceof data.GoneError) || card === undefined) throw e
      return tombstone(card)
   }
}

async function resolve(target: number, c: Committed): Promise<IShowFeed> {
   // Load first; the cursor commits only on success, so a retry replays it.
   const article = await articleOf(c.v, target, c.deadline)
   if (c.a !== active) throw new SupersededLanding()
   // One landing is ONE flush: the cursor, the hash and the read mark.
   batch(() => {
      model.cursor.set({ chron: target, feedId: article.f })
      // Any real landing moves off the just-unsaved ghost.
      clearSavedGhost()
      // Arriving at the article being prefetched keeps its loads: the rendered
      // content attaches to them. Any other landing aborts them.
      if (prefetchTarget() === target) releasePrefetch()
      else abortPrefetch()
      updateHash(c.replace)
      // The read mark (§7.3), in the landing's flush: the row and the badge
      // move with the cursor. A tombstone (410) is never marked.
      if (!isTombstone(article)) markShown(c.v, target)
   })
   // "The newest card shown" (spec §5.2), and the background page a step close
   // to the range's edge will need (§6.3).
   c.v.noteShown(target)
   c.v.ensureMargin(target, c.dir)
   // Bodies about 3 ahead in the direction of travel, and the next one's media
   // (§6.7; spec §5.2).
   const ahead = lookaheadOf(c.v, target, c.dir, 3)
   state.prefetchArticles(ahead)
   if (ahead.length > 0) schedulePrefetch(ahead[0])
   return showFeed(article, c.v, target)
}

// The one placeholder shape for every "no article on the surface" state: the
// reader's no-article landing and the split view's resting pane (spec
// 2026-10-19 §5). No body (the empty article; the surfaces hide the title
// row), no ←. Next is armed when the lane has a landing, and the pill counts
// what lies from it on: the landing itself unless it is read (an ordered lane
// with Show read on and nothing unread lands on its newest card), plus what
// is ahead of it — the lane's unread backlog. ★ Saved and a search count the
// landing whatever its flag: their pills are countdowns, read or not (D87,
// D88). `v` is null while no view can be opened (the resting pane before boot,
// a lane whose open failed).
function placeholderOf(v: LaneView | null): IShowFeed {
   const at = v?.landing() ?? -1
   let count = 0
   if (v !== null && at !== -1) count = (v.spec.kind === "ordered" && v.effectiveRead(at) ? 0 : 1) + v.ahead(at)
   return {
      article: { f: 0, a: 0, p: 0, t: "", l: "", c: "" },
      has_left: false,
      has_right: at !== -1,
      right_count: count,
      placeholder: true,
   }
}

// Land on the placeholder: a lane entry, a target the view cannot hold, an
// empty lane, a caught-up unread view, an empty store. It clears the cursor
// and writes the lane's list hash (`#!tokens`), so a reload lands on the
// list. The landing article's body is prefetched (not its media) so the first
// step is as fast as the entry landing was; a prefetch that fails (offline, a
// 410) is nobody's error, the step itself answers it.
function resolveNoMatch(a: Active, v: LaneView, replace: boolean): IShowFeed {
   if (a !== active) throw new SupersededLanding()
   batch(() => {
      model.cursor.set({ chron: -1, feedId: -1 })
      clearSavedGhost()
      abortPrefetch()
      updateHash(replace)
   })
   const at = v.landing()
   if (at !== -1) state.prefetchArticles([at])
   return placeholderOf(v)
}

// Land on `target`, or on the placeholder when it is −1.
function land(target: number, c: Committed): Promise<IShowFeed> {
   return target === -1 ? Promise.resolve(resolveNoMatch(c.a, c.v, c.replace)) : resolve(target, c)
}

// One reading step in reading order (design §6.1): ← back, → forward.
async function step(dir: "left" | "right"): Promise<IShowFeed> {
   const deadline = budget()
   const a = active
   const v = await viewOf(a, { deadline })
   const d: Dir = dir === "left" ? "back" : "forward"
   const target = await ofLanding(a, stepFrom(v, cursorChron(), d, deadline))
   if (a !== active) throw new SupersededLanding()
   if (target === -1) throw new LaneEnd(dir === "left" ? "prev" : "next")
   return resolve(target, { a, v, deadline, replace: false, dir: d })
}

export function left(): Promise<IShowFeed> {
   return step("left")
}

export function right(): Promise<IShowFeed> {
   return step("right")
}

// The lane's first or last member in reading order (q / e). ★ Saved walks its
// order, and so does a search with a note (it holds nothing and sends nothing);
// an ordered view asks the server for the lane's end (at=oldest / at=newest)
// and absorbs it with an at=<id> page. A search reads down its newest-first
// list (spec §5.3, D88), so its first member is at=newest and its last
// at=oldest, past the pages resident; the request rides on the query's signal,
// as the view's own pages do. → from outside a search reaches its first member
// the same way (stepFrom).
async function laneEnd(v: LaneView, end: "first" | "last", deadline?: number): Promise<number> {
   if (!byId(v.spec) || v.note !== "") {
      const dir: Dir = end === "first" ? "back" : "forward"
      let id = v.landing()
      for (let n = id === -1 ? -1 : v[dir](id); n !== null && n !== -1; n = v[dir](n)) id = n
      return id
   }
   const oldest = (end === "first") !== (v.spec.kind === "search")
   const signal = v.spec.kind === "search" ? searchSignal() : undefined
   const page = await state.listPage(pageReq(v.spec, v.unread, { at: oldest ? "oldest" : "newest" }, v.tier), {
      deadline,
      signal,
   })
   const at = "at" in page ? page.at : null
   if (at === null) return -1
   return (await v.jump(at.id, { deadline })) ? at.id : -1
}

async function edgeLanding(end: "first" | "last", o: Landing): Promise<IShowFeed> {
   const deadline = budget()
   const a = active
   const v = await viewOf(a, { deadline })
   const target = await ofLanding(a, laneEnd(v, end, deadline))
   if (a !== active) throw new SupersededLanding()
   const dir: Dir = end === "first" ? "forward" : "back"
   return land(target, { a, v, deadline, replace: o.replace ?? false, dir })
}

export function first(o: Landing = {}): Promise<IShowFeed> {
   return edgeLanding("first", o)
}

export function last(o: Landing = {}): Promise<IShowFeed> {
   return edgeLanding("last", o)
}

// Make `id` resident in `v` when it can be: a member already, or — in an
// ordered lane — the at-card of an at=<id> page (spec §4.2: a #pos to an
// article this view does not list still shows at its id position). A search
// sends the same page (D88) and answers true only when the id became a
// resident match: a non-match is shown but never listed (operator decision
// 2026-10-20), its card kept outside the rows (holds).
async function admit(v: LaneView, id: number, deadline?: number): Promise<boolean> {
   if (v.isMember(id)) return true
   if (!byId(v.spec) || !Number.isSafeInteger(id) || id < 0) return false
   return v.jump(id, { deadline })
}

// Whether a landing may show `id` with what `v` holds: a member, or a search's
// non-match whose own card an at=<id> page carried — shown in the reader, never
// listed (operator decision 2026-10-20, amending D88). An id no row has is
// neither.
function holds(v: LaneView, id: number): boolean {
   return v.isMember(id) || (v.spec.kind === "search" && v.card(id) !== undefined)
}

// An explicit navigation's test (goTo, a #pos, the player's jump-back): admit
// `id` unless `v` holds it already, then whether it does.
async function shows(v: LaneView, id: number, deadline?: number): Promise<boolean> {
   if (!holds(v, id)) await admit(v, id, deadline)
   return holds(v, id)
}

// Land on an exact article, shown and marked: opening a list row, Escape and
// the open-reader button from the list, the split view's first step from the
// placeholder. An id the view cannot hold (§7.6: a set lane's non-member, an
// id no row has) lands on the placeholder: showing an article nobody asked
// for is exactly what a landing must not do. A search's non-match whose row
// exists is shown, never listed (shows).
export async function goTo(idx: number, o: Landing = {}): Promise<IShowFeed> {
   const deadline = budget()
   const a = active
   const v = await viewOf(a, { deadline })
   const ok = await ofLanding(a, shows(v, idx, deadline))
   if (a !== active) throw new SupersededLanding()
   const c: Committed = { a, v, deadline, replace: o.replace ?? false, dir: "forward" }
   return ok ? resolve(idx, c) : land(-1, c)
}

// A landing's record and view, and whether the view holds its target.
interface Opened {
   a: Active
   v: LaneView
   ok: boolean
}

// Enter `lane` with its view opened AT `id` (§6.4: a #pos into another lane,
// the player's fallback to all), so one page both places `id` and says whether
// it has a row; a view opened there is never jumped to it again (5f-f). A
// search's non-match is shown from that view, which lists the matches around
// it and no row for it (operator decision 2026-10-20, amending D88). When no
// row has it (an expired id, one above last_id: §7.6) that page's landing is
// not the lane's — it is the first unread among the cards around `id`, a
// search's newest card among them — so the lane is entered again at its own
// landing: one more list request, and none for the article (RDR-10). An id
// that is no position at all asks nothing about it.
async function enterAt(lane: Lane, id: number, deadline: number): Promise<Opened> {
   if (Number.isSafeInteger(id) && id >= 0) {
      const a = enter(lane)
      const v = await viewOf(a, { deadline, anchor: id })
      if (holds(v, id)) return { a, v, ok: true }
   }
   const a = enter(lane)
   return { a, v: await viewOf(a, { deadline }), ok: false }
}

// The view the player's jump-back lands in: an ordered lane keeps the article
// (its at-card), and so does a search (D88) — a match as a row, a non-match
// shown only (operator decision 2026-10-20); ★ Saved, when it lacks it, falls
// back to all, the lane a bare #pos resolves under (§7.6).
async function playerView(id: number, deadline: number): Promise<Opened> {
   const a = active
   const v = await viewOf(a, { deadline })
   if (byId(v.spec) || v.isMember(id)) return { a, v, ok: await ofLanding(a, shows(v, id, deadline)) }
   return enterAt(makeLane([]), id, deadline)
}

// The mini-player's "go to the episode": the exact article that owns the
// media, shown and marked; else the placeholder of the lane it fell back to.
export async function goToArticle(id: number): Promise<IShowFeed> {
   const deadline = budget()
   const { a, v, ok } = await playerView(id, deadline)
   if (a !== active) throw new SupersededLanding()
   const c: Committed = { a, v, deadline, replace: false, dir: "forward" }
   return ok ? resolve(id, c) : land(-1, c)
}

// The view a restored hash lands in. A back/forward step onto the lane already
// shown keeps its view (RDR-27); nav re-enters on every Show-read flip (the
// onChange below), so a view still open was opened under the filter shown. Any
// other lane is an explicit entry, an ordered one or a search (D88) opened at
// the pos itself. A search's pos that is a match is a row with its neighbours,
// so a reload keeps the reader's place; a non-match is shown, never listed
// (operator decision 2026-10-20, amending D88).
async function hashView(lane: Lane, pos: number, deadline: number): Promise<Opened> {
   const kept = sameLane(lane, active.lane) && active.view !== null
   if (!kept && pos >= 0 && byId(lane.spec)) return enterAt(lane, pos, deadline)
   const a = kept ? active : enter(lane)
   const v = await viewOf(a, { deadline })
   return { a, v, ok: pos >= 0 && (await ofLanding(a, shows(v, pos, deadline))) }
}

// Restore a `#pos!tokens` hash: boot, a reload, back/forward into the reader.
// A pos names an article that was on screen, so it is shown again — and
// marked, a no-op in the common case (it was read when shown). A hash with no
// canonical pos, or a pos its lane cannot hold, lands on the placeholder.
export async function fromHash(hash: string): Promise<IShowFeed> {
   const deadline = budget()
   if (data.totalArticles() === 0) throw new Error("no articles")
   const posStr = hashPos(hash)
   const pos = isPosInt(posStr) ? Number(posStr) : -1
   const { a, v, ok } = await hashView(makeLane(parseHashTokens(hash)), pos, deadline)
   if (a !== active) throw new SupersededLanding()
   const c: Committed = { a, v, deadline, replace: true, dir: "forward" }
   return ok ? resolve(pos, c) : land(-1, c)
}

// A lane switch: an explicit entry, through the picker and W/S cycling from
// the reader. It shows no article: the view opens at the lane's landing
// (§6.4), the reader shows the placeholder there, and Next opens the landing.
export function switchFilter(token: string): Promise<IShowFeed> {
   return enterLane(token === "" ? [] : [token])
}

// The same entry from a token list: the scoped saved lane (`[~saved, <feed |
// tag>]`, D84) and every other spelling app.ts composes for the reader.
export function switchTokens(tokens: readonly string[]): Promise<IShowFeed> {
   return enterLane(tokens)
}

// Re-enter the ACTIVE lane through its own entry: a reader placeholder
// re-derived after the mode moved (app.ts rerunPlaceholder).
export function reenterLane(): Promise<IShowFeed> {
   return enterLane([...active.lane.tokens])
}

async function enterLane(tokens: readonly string[]): Promise<IShowFeed> {
   const deadline = budget()
   const a = enter(makeLane(tokens))
   const v = await viewOf(a, { deadline })
   return land(-1, { a, v, deadline, replace: false, dir: "forward" })
}

// Move the cursor to a list row without landing (the list's keyboard
// selection): no load, no hash, nothing marked.
export function select(chron: number, feedId: number): void {
   abortPrefetch()
   // Last: the write runs every effect over the cursor (signals semantic 7).
   model.cursor.set({ chron, feedId })
}

// Publish the CURRENT cursor + lane into the fragment without navigating: the
// split view's focus-only re-entry (app.ts openArticle).
export function publishHash(): void {
   updateHash(false)
}

function updateHash(replace = false) {
   writeHash(cursorChron(), active.lane.tokens, replace)
}

// ── The list and the chrome ──────────────────────────────────────────────────
// Where the list anchors when (re)built: the article on screen while the view
// holds it, else the lane's landing (§6.4). Opens the view when none is open.
export async function listAnchor(): Promise<number> {
   return (await currentView()).seed(cursorChron())
}

// The reader chrome for the article on screen (§7.7), synchronously over the
// active view: the readerChrome effect's projection (D126), re-derived on
// every input it counts without re-rendering the article. null with nothing on
// screen. It reads no article, so a 410's tombstone is never fetched for it.
//
// What it cannot answer yet it starts, and meanwhile it answers with the
// pill's digits hidden (right_count −1); what it started moves an atom the
// effect re-runs on:
//   - No view is open: an explicit entry (a Show-read flip) leaves none, and
//     in the single-surface reader nothing else opens it — the list is hidden.
//     It opens the view, both arrows off until model.viewOpened moves.
//   - The ordered view does not list the cursor (the pane's article after a
//     Show-read flip): it places it with the at=<id> page its step would send,
//     which the step shares (admit). Until that page lands (model.windowRev)
//     it answers what the step would do without it, stepFrom's fallback: no ←,
//     and → toward the lane's landing. So it answers for an id no row has any
//     more, whose page is not asked again; a page that failed is asked again
//     on the next re-derivation.
// A search asks nothing about a cursor it does not list (the pane a query left
// in place, §7.5): its chrome is neighbour's, no ← and → while the search has
// a match (operator decision 2026-10-20, amending D88).
export function chromeOf(): IChrome | null {
   const id = cursorChron()
   if (id < 0) return null
   const a = active
   const v = a.view
   if (v === null) {
      void currentView().catch(() => {})
      return { has_left: false, has_right: false, right_count: -1 }
   }
   if (v.spec.kind !== "ordered" || v.isMember(id)) return chromeFor(v, id)
   if (a.placing !== id) {
      a.placing = id
      void admit(v, id, budget()).catch(() => {
         if (a.placing === id) a.placing = null
      })
   }
   return { has_left: false, has_right: v.landing() !== -1, right_count: -1 }
}

// The split view's resting pane (§7.5): exactly what the reader's placeholder
// landing shows for the current lane, without landing — no cursor move, no
// hash, no prefetch. It opens the view when none is open; a lane whose open
// fails rests on the bare placeholder (nothing ahead).
export async function restingState(): Promise<IShowFeed> {
   return placeholderOf(await currentView().catch(() => null))
}

// The placeholder's count, synchronously over the active view, for the
// not-started copy (empty-state.ts): null while the lane has no landing (no
// view open yet, an empty lane, a caught-up unread view), else the Next
// pill's number — the lane's unread backlog, 0 with Show read on and nothing
// unread.
export function startBacklog(): number | null {
   const v = view()
   return v.landing() === -1 ? null : placeholderOf(v).right_count
}

// The list reports the top visible row: "the newest card shown" (spec §5.2).
export function noteShown(id: number): void {
   view().noteShown(id)
}

// The effective read flag of an article in the active view (spec §4.4).
export function isRead(id: number): boolean {
   return view().effectiveRead(id)
}

// The card the reader knows for `id`: the active view's, else the module card
// cache's (nav/window.ts). Under split the pane keeps its article while the
// list's lane changes under it (§7.5), and the view entered then may hold no
// card for it: a search never asks about a non-match (outsideSearch), and a
// view an entry opened is the view over nothing until nav holds it (D126). The
// cache still has the card the earlier view absorbed.
function knownCard(id: number): WindowCard | undefined {
   return view().card(id) ?? peekCard(id)
}

// The effective read flag of the article on screen, whatever the active view
// holds (spec §4.4): the kicker's Keep unread paints and presses from it, so a
// view without the article's card never reads a read article as kept unread.
// With no card anywhere, the overlay's flag — a card defaulted to read, older
// than every page, takes whatever the overlay knows — else read: an article on
// screen was marked read when it was shown (D79).
export function isShownRead(id: number): boolean {
   const card = knownCard(id) ?? { id, read: true, rgen: -Infinity }
   return readstate.effectiveRead(card, card.rgen)
}

// Whether the active view holds `id` (an ordered lane's inserted at-card
// counts; a search's non-match never does, operator decision 2026-10-20): the
// split pane asks it of the article it shows when the list's lane changes.
export function isMember(id: number): boolean {
   return view().isMember(id)
}

// The relevance tier of the article the reader opened, null when unscored or
// when no card is known (D189): the kicker's dots read it.
export function cardTier(id: number): number | null {
   return knownCard(id)?.tier ?? null
}

// The feed of a card the active view holds, −1 when it holds none: what a
// cursor seat needs beside the id (nav.select takes the pair).
export function cardFeed(id: number): number {
   return view().card(id)?.f ?? -1
}

// ── The marks (§7.4) ─────────────────────────────────────────────────────────
// One article read or unread: the list's ← swipe in every lane, the reader's
// mark unread. Applied locally at once and sent through the outbox. A mark
// unread of the article on screen sticks until a landing shows it again
// (§7.3): no later landing elsewhere touches it.
export function markRead(id: number, read: boolean): void {
   // The card cache stands in for a view without the card (knownCard), so the
   // pane's article under a search that does not list it still moves its
   // feed's badge. An article no card is known for is recorded whatever its
   // flag (feed −1: no badge moves until the next state).
   const card = knownCard(id)
   const now = card === undefined ? !read : readstate.effectiveRead(card, card.rgen)
   readstate.mark([{ id, f: card?.f ?? -1, tier: card?.tier, read: now }], read)
}

// The `u` key, the menu item and the kicker's Keep unread: the article on
// screen only.
export function markCurrentUnread(): boolean {
   const id = cursorChron()
   if (id < 0) return false
   markRead(id, false)
   return true
}

// Mark all read is offered on an ordered lane (w: and c: included) once its view
// has shown a card; never in ★ Saved or search (spec §11.6).
export function canMarkLaneRead(): boolean {
   const v = view()
   return v.spec.kind === "ordered" && v.newestShown() >= 0
}

// Mark the lane read up to the newest card shown (RDR-32): never last_id,
// never a card only paged in, so arrivals above the viewport stay unread.
// The resident cards up to it flip at once and stay on screen as read (D32);
// the handle's undo restores the rendering the lane had before (D66-rdr-13).
// readstate keeps both the flip and the covered queued marks to ids ≤ upto;
// the lane test is the view's (by feed; by membership for w: and c:). Under a
// threshold the op carries it, so the server marks only the tiers shown, and
// only the cards shown flip (D189).
export function markLaneRead(): readstate.MarkLaneHandle | null {
   if (!canMarkLaneRead()) return null
   const v = view()
   const resident = v
      .resident()
      .filter((c) => shownAt(c.tier, v.tier))
      .map((c) => ({ id: c.id, f: c.f, tier: c.tier, read: v.effectiveRead(c.id) }))
   return readstate.markLane(v.spec.token, v.newestShown(), resident, (id, feed) => v.inLane(id, feed), v.tier)
}

// A digest edition's window read in one op (D167): every id it covered,
// whatever lane is open. The cards the reader knows (knownCard: the active
// view's, else the card cache's) flip at once from their effective flags and
// carry their feeds; the rest move with the answer's `changed`.
export function markIdsRead(ids: readonly number[]): readstate.MarkIdsHandle {
   const known: readstate.MarkCard[] = []
   for (const id of ids) {
      const card = knownCard(id)
      if (card !== undefined)
         known.push({ id, f: card.f, tier: card.tier, read: readstate.effectiveRead(card, card.rgen) })
   }
   return readstate.markIds(ids, known)
}

// After a refresh adopted a new gen (refresh.ts, outside the mutex): starts the
// view's paging and returns at once (D35, §3.3). An ordered view pages newer
// from its top range, a search's like any ordered lane's (D88: an after= page
// adds the newer matches above and moves no resident row); ★ Saved refetches by
// the refetch rule. A dead lane keeps its view: its cards stay resident. The
// gen only grows under one instance: a restore from a `store backup` copy is a
// new instance (D99), so the views never see a lower one (D130). A category
// lane, or a search scoped to one, whose view was opened under another cgen
// is reopened instead (reopen), and so is a view shown under a relevance
// threshold that was opened under another tgen (D189).
export function onStoreRefreshed(): void {
   abortPrefetch()
   const a = active
   const v = a.view
   if (v === null) return
   const moved =
      (inCategory(v.spec) && v.note === "" && a.cgen !== data.categoryGen()) ||
      (v.tier > 0 && v.note === "" && a.tgen !== data.tierGen())
   if (moved) reopen(a, v)
   else void v.pageNewer().catch(() => {})
}

// A category lane (D136), or a search scoped to one.
function inCategory(spec: LaneSpec): boolean {
   const t = spec.kind === "search" ? spec.scope : spec.kind === "ordered" ? spec.token : null
   return typeof t === "string" && t.startsWith(CATEGORY_PREFIX)
}

// The list surface's current top visible row, which list.ts registers at its
// setup: −1 while the list does not hold the reader's position (hidden, empty,
// still landing a build, or a live reader holds the cursor). nav is DOM-free,
// so the list answers for itself.
let listTop: () => number = () => -1
export function setListTop(fn: () => number): void {
   listTop = fn
}

// Every other lane gains members only above its newest one, so a newer page is
// all a refresh needs; a category lane also gains and loses them below its top
// (a backlog sorted newest first over several writes, a retried article, a
// re-sort), which the server signals by moving cgen (D136), and so does any
// lane shown under a relevance threshold when a sort writes a tier (a backlog
// scored over several calls, a profile or fixed-tier edit's re-score, a
// retried miss), which it signals by moving tgen (D189). So the
// lane is opened again where the reader stands: on the list surface at its
// top visible row (never the selected row, which a scrolled list has left),
// else at the article on screen (the cursor), else at the lane's own entry
// anchor. The view still held answers every synchronous question, and pages,
// until the new one has opened; nav then holds the new one in the same record
// (no entry: a landing in flight goes on) with the newest card shown carried
// over (mark-all-read's upto, never an anchor), and moves laneEpoch, so the
// list rebuilds over it (keeping what is on screen in place, reopenedFrom),
// and viewOpened, so the chrome re-derives. It is no landing: no body is
// loaded, the cursor and the hash stay, nothing is marked (D79); the article on
// screen keeps its row, its at-card's, even when the sort took it out of the
// lane. A search is opened beside the one shown (lane-search.ts
// reopenSearchLane), which keeps its pages until the swap. A reopen that fails,
// or a search that answers with a note (a timeout's empty view), keeps the old
// view and its recorded cgen and tgen, so the next adopted state tries again; one of a
// newer state supersedes one still out. While one is out, the list's growth
// waits for it (reopenPending) instead of paging the old view newer: a reopen
// that fails pages it then, as an adopted state pages any other lane.
function reopen(a: Active, v: LaneView): void {
   const of = data.db
   if (a.reopening?.of === of) return
   const cgen = data.categoryGen()
   const tgen = data.tierGen()
   const shown = v.newestShown()
   const top = listTop()
   const cursor = cursorChron()
   const anchor = top >= 0 ? top : cursor >= 0 ? cursor : undefined
   const spec = a.lane.spec
   const opened =
      spec.kind === "search"
         ? reopenSearchLane(deps, spec, anchor ?? "newest", a.tier)
         : { view: openLane(a, { deadline: budget(), anchor }), adopt: () => {}, drop: () => {} }
   const failed = (): void => {
      opened.drop()
      if (a.reopening !== r) return
      a.reopening = null
      if (a === active) void v.pageNewer().catch(() => {})
   }
   const r: Reopening = {
      of,
      done: opened.view.then((next) => {
         if (a !== active || a.reopening !== r) return opened.drop()
         if (next.note !== "") return failed()
         opened.adopt()
         next.noteShown(shown)
         a.replaced.add(v)
         a.view = next
         a.opening = Promise.resolve(next)
         a.placing = null
         a.cgen = cgen
         a.tgen = tgen
         a.reopening = null
         a.epoch = untracked(() => model.laneEpoch()) + 1
         batch(() => {
            model.laneEpoch.set(a.epoch)
            model.viewOpened.update((n) => n + 1)
         })
      }, failed),
   }
   a.reopening = r
}

// The reopen out over `v`, the active view (D136): its settling, or null when
// none is out. The list's growth waits it out (list.ts onStoreGrown): the
// rebuild over the reopened view discards a newer page of `v`, and a rebuild
// of it.
export function reopenPending(v: LaneView): Promise<void> | null {
   const r = active.reopening
   return active.view === v && r !== null ? r.done : null
}

// Whether the active view replaced `v` in a reopen (D136, D189), once or
// more (two may land before the list rebuilds): the list's rebuild over it
// keeps the rows on screen where they are (list.ts render).
export function reopenedFrom(v: LaneView): boolean {
   return active.view !== null && active.replaced.has(v)
}

// What the boot hash asks for (§4.4): data.init sends it beside the state when
// an instance is persisted, and the first route consumes it unchanged. Every
// lane counts as known here (the state is not installed yet): a dead lane's
// request simply goes unused. A query the window would not send (below the
// 3-letter rule, or over D57's byte cap) asks for nothing; one it would is a
// page of lane=search, at=newest or at the pos hashView opens it at (D88).
// The state is not installed either, so the threshold is the stored one: when
// the state turns out to have no profile, the first route opens the lane
// without it and this request goes unused (D189).
export function bootLanding(hash: string): data.BootLanding {
   const spec = laneOf(parseHashTokens(hash), () => true)
   const posStr = hashPos(hash)
   const pos = isPosInt(posStr) ? Number(posStr) : -1
   const tier = untracked(() => model.minTier())
   const out: data.BootLanding = {}
   if (pos >= 0) out.article = pos
   if (spec.kind === "saved") out.list = { saved: true }
   else if (spec.kind === "search") {
      const q = spec.q ?? ""
      if (unsentNote(q) === null) out.list = pageReq(spec, false, { at: pos >= 0 ? pos : "newest" }, tier)
   } else {
      out.list = pageReq(spec, isUnreadOnly(), { at: pos >= 0 ? pos : "first_unread" }, tier)
      if (pos < 0) out.listAfter = outbox.drained(DRAIN_WAIT_MS)
   }
   return out
}

// ── Lanes, keys and labels ───────────────────────────────────────────────────
// Set the active lane from tokens WITHOUT landing: the list surface owns its
// own position. A back/forward step onto the lane already shown keeps its view
// (RDR-27; a Show-read flip has re-entered it already, below); `enter` forces an
// explicit entry (a pick of the lane already shown).
export function applyFilter(tokens: string[], o: { enter?: boolean } = {}): void {
   const lane = makeLane(tokens)
   if (!o.enter && sameLane(lane, active.lane)) return
   enter(lane)
}

// Re-enter the active lane from its own tokens: an explicit entry, a fresh view.
export function reapplyLane(): void {
   enter(makeLane([...active.lane.tokens]))
}

// Toggle one article's saved state; returns the new state (saved.ts owns the
// set). The mode and the article on screen are the ghost's two inputs; the
// card's feed (the view's card, else the cursor's own feed when it is the
// article on screen, else −1) is what the save counts under until the next
// state (D84).
export function toggleSaved(chron: number): boolean {
   let feed = cardFeed(chron)
   if (feed < 0) {
      const cur = untracked(() => model.cursor())
      if (cur.chron === chron) feed = cur.feedId
   }
   return toggleSavedSet(chron, { savedMode: active.lane.spec.kind === "saved", pos: cursorChron(), feed })
}

export function currentChron(): number {
   return cursorChron()
}

export function getFilterEntries(): string[] {
   const entries = [""]
   // ★ Saved joins the rotation right after [ALL] once anything is saved.
   if (savedCount() > 0) entries.push(SAVED_TOKEN)
   // Category mode: the branches depth first, as the sheet lists them, then
   // "No category", which, as on the sheet, needs a branch: an empty tree has
   // sorted nothing (D136).
   if (isCategoryMode()) {
      const cats = data.categories()
      for (const c of cats) entries.push(CATEGORY_PREFIX + c.id)
      if (cats.length > 0) entries.push(CATEGORY_PREFIX + "none")
      return entries
   }
   const { sortedTags, untagged } = data.groupFeedsByTag()
   for (const tag of sortedTags) entries.push(tag)
   for (const f of untagged) entries.push(String(f.id))
   return entries
}

// A stable key for the active tokens ("" = [ALL]).
export function filterKey(): string {
   return active.lane.tokens.join(" ")
}

// The `!tokens` hash suffix for the active lane ("" for [ALL]).
export function tokensSuffix(): string {
   return encodeTokens(active.lane.tokens)
}

// The filter key in getFilterEntries() format ("" | tag | feed id | ~saved | q:…).
export function getCurrentFilterKey(): string {
   return active.lane.key
}

// A key's label; SAVED_TOKEN reads as the ACTIVE saved lane's: `★ <scope>`
// ("★ Sport") while it is scoped, "★ Saved" for the plain queue (D84).
export function filterLabel(key: string): string {
   if (key === SAVED_TOKEN) {
      const scope = savedScope()
      if (scope !== "") return `★ ${labelFor(scope)}`
   }
   return labelFor(key)
}

export function isSavedFilter(): boolean {
   return active.lane.spec.kind === "saved"
}

// The hash token the saved lane is scoped to — a feed id or a tag — "" for the
// plain queue, or any other lane (D84; searchScope's twin).
export function savedScope(): string {
   const spec = active.lane.spec
   if (spec.kind !== "saved" || spec.scope === null || spec.scope === undefined) return ""
   return active.lane.tokens.find((t) => t !== SAVED_TOKEN) ?? ""
}
// True when a lane other than [ALL] is active.
export function isFilterActive(): boolean {
   return active.lane.tokens.length > 0
}

// The cycle origin: like getCurrentFilterKey, but a single feed that has a tag
// resolves to its tag (getFilterEntries lists tagged feeds only by tag).
export function cycleOriginKey(): string {
   let current = getCurrentFilterKey()
   if (current !== "" && active.lane.tokens.length === 1) {
      const id = feedIdOf(current)
      if (id !== null) {
         const tag = data.db.feeds[id]?.tag
         if (tag) current = tag
      }
   }
   return current
}

// The lanes W/S cycling may land on: ★ Saved never (a deliberate pick), [ALL]
// always, and under unread-only only a tag or feed with an unread badge.
function cyclableLanes(entries: string[]): Set<string> {
   const keep = new Set(entries)
   keep.delete(SAVED_TOKEN)
   if (!isUnreadOnly()) return keep
   for (const e of entries) {
      if (e === "" || e === SAVED_TOKEN) continue
      if (laneCount(e) === 0) keep.delete(e)
   }
   return keep
}

// The token cycling lands on stepping `dir` from cycleOriginKey, wrapping, or
// null when that is the origin itself (nothing else is cyclable). Synchronous
// (the unread badges are idx-derived), so the lane capsule can paint the
// neighbour while a finger is still dragging toward it. An origin the rotation
// does not list (a search or a watch rule, say) steps from [ALL]'s slot, and
// then [ALL] itself is a candidate too, reached last. A scoped search is one
// of those although its key is [ALL]'s "": its tokens say it is not [ALL].
// Null too while the rotation lists [ALL] alone (an empty store), where
// app.ts's onCycle takes no step at all.
export function peekLane(dir: 1 | -1): string | null {
   const entries = getFilterEntries()
   const n = entries.length
   if (n <= 1) return null
   const origin = cycleOriginKey()
   const found = origin === "" && isFilterActive() ? -1 : entries.indexOf(origin)
   const idx = found === -1 ? 0 : found
   const keep = cyclableLanes(entries)
   const steps = found === -1 ? n : n - 1
   for (let s = 1; s <= steps; s++) {
      const cand = entries[(((idx + dir * s) % n) + n) % n]
      if (keep.has(cand)) return cand
   }
   return null
}

// The token cycling lands on stepping `dir`; the origin itself when no other
// lane qualifies. Synchronous, as peekLane is.
export function cycleToken(dir: number): string {
   const d = dir < 0 ? -1 : 1
   const peeked = peekLane(d)
   if (peeked !== null) return peeked
   const entries = getFilterEntries()
   const idx = entries.indexOf(cycleOriginKey())
   return entries[idx === -1 ? 0 : idx]
}

// The unread badge of a lane key: [ALL], a feed, a tag, a watch rule or a
// category; null for ★ Saved, a search or a multi-token lane, which carry no
// badge.
export function laneCount(key: string): number | null {
   if (key === "") return readstate.allUnread()
   if (key === SAVED_TOKEN || key.startsWith(SEARCH_PREFIX) || key.includes(" ")) return null
   if (isWatchKey(key)) return readstate.watchUnread(key.slice(WATCH_PREFIX.length))
   if (isCategoryKey(key)) return readstate.categoryUnread(categoryIdOf(key))
   const id = feedIdOf(key)
   return id !== null ? readstate.feedUnread(id) : readstate.tagUnread(key)
}

export async function cycleFilter(dir: number): Promise<IShowFeed> {
   return switchFilter(cycleToken(dir))
}

// ── Search ────────────────────────────────────────────────────────────────────
export function isSearchFilter(): boolean {
   return active.lane.spec.kind === "search"
}
export function searchQuery(): string {
   return active.lane.spec.q ?? ""
}
// The hash token a query is scoped to ("" when it searches everything).
export function searchScope(): string {
   const spec = active.lane.spec
   if (spec.kind !== "search" || spec.scope === null || spec.scope === undefined) return ""
   return active.lane.tokens.find((t) => !t.startsWith(SEARCH_PREFIX)) ?? ""
}
// Why the search view is empty (§6.6): "short", "long", "timeout", or "". A
// search pages (D88): no answer is partial.
export function searchNote(): string {
   return view().note
}
// The view's note decides (§6.6): the server's 3-letter rule, not the query's length here.
export function searchShort(): boolean {
   return searchNote() === "short"
}

// ── Preferences and resets ───────────────────────────────────────────────────
// A Show-read flip is an explicit entry (§7.2): the view was opened under the
// other filter.
onChange(
   () => model.unreadOnly(),
   () => reapplyLane(),
)

// So is a move of the effective threshold (D189): the stored one
// changed while a profile is set, or a profile appeared or went (an adopted
// state, so stateRev). An instance change re-enters the lane on its own, below.
onChange(
   () => {
      model.stateRev()
      return { inst: model.instance(), t: effectiveThreshold(state.db.rprof, model.minTier()) }
   },
   (now, prev) => {
      if (now.inst === prev.inst) reapplyLane()
   },
   (a, b) => a.t === b.t && a.inst === b.inst,
)

// An instance change (§4.3): ids name other articles now, so nothing under the
// cursor survives, and the lane is entered afresh (app.ts re-routes the hash).
onChange(
   () => model.instance(),
   () => {
      reapplyLane()
      model.cursor.set({ chron: -1, feedId: -1 })
      clearSavedGhost()
      abortPrefetch()
   },
)

// The ★ Saved set changed (a toggle, an ack, another tab, a state): the saved
// view's refetch rule decides whether a card is missing (spec §5.3, 5b-e).
onChange(
   () => model.saved(),
   () => {
      const v = active.view
      if (v !== null && v.spec.kind === "saved") void v.pageNewer().catch(() => {})
   },
)

// ── The pager's neighbours (design §7.8) ─────────────────────────────────────
// One step in READING order from an article, paging as needed: the pager
// previews the target before the landing (pager.ts fillPage).
export async function neighborOlder(chron: number): Promise<number> {
   return stepFrom(await currentView(), chron, "back")
}
export async function neighborNewer(chron: number): Promise<number> {
   return stepFrom(await currentView(), chron, "forward")
}
