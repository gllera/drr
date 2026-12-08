import * as data from "./data"
import { emptyStateEl } from "./empty-state"
import { timeAgo, stampSrc, dayLabelCtx, dayLabelWith, countBadge, el, type DayLabelCtx } from "./fmt"
import type { ICardWire } from "./format.gen"
import { setPullRefresh, setRowSwipe } from "./gestures"
import { prefersReducedMotion, restartAnimation } from "./motion"
import * as nav from "./nav"
import type { LaneView } from "./nav/window"
import * as model from "./model"
// Named, NOT `import * as refresh`: this module exports its own refresh(), and a
// namespace binding of that name is shadowed by the local function declaration —
// silently, since the collision only shows up when the callback below runs.
import { refreshNow } from "./refresh"
// The ★ Saved set as the model holds it (state.saved with the outbox's pending
// saved ops replayed, another tab's included), memoized and untracked: list
// code runs inside effect surfaces.
import { savedNow } from "./saved"
// The fold-aware term matcher (RDR8). Taken from ./search rather than
// reimplemented here: a highlight computed on anything but search.ts's own fold
// would disagree with the match that put the row on screen (spec §4.3: the
// index, the query and the highlighting share one folding). search.ts stays
// DOM-free — it hands back raw-string ranges and the element building lives
// below.
import { matchSpans } from "./search"
import { untracked } from "./signals"
import { tierDots } from "./tier"
import { windowScroller, type Scroller } from "./scroller"
import { isSplit } from "./split"

// The list surface — the app's home: a scannable feed of headlines under the
// current lane, source-keyed with read/unread weighting. Tapping a row opens the
// reader (app wires that via setup's `open`). The list owns no lane state of its
// own: every row is a card of the lane window nav opened for the view (spec
// §5.2, "The lane window"; step-5 design §6) — the window the reader steps
// through too — so the lane, Show-read, ★ Saved and search semantics are the
// reader's by construction. A row's read weight is the window's effective flag:
// the card's own, unless the client knows better (a queued or acknowledged
// mark, design §5.1).
//
// Bidirectional infinite list, anchored where the view lands. On open the list
// anchors at nav.listAnchor() — the article the reader sits on when the view
// holds it, else the view's landing: an ordered lane's oldest unread card, else
// its newest; ★ Saved's earliest unread save, else its earliest save; a search's
// newest match (spec §5.2; design §6.4; D87, D88). The anchored article is CENTERED in the
// viewport and highlighted (.srr-row-current) on every arrival — reader return,
// lane switch, boot — so you land back on it with context above and below;
// returning from the reader commits that scroll immediately, a cold build lands
// it once after layout settles. A seed at the very top of its lane has nothing
// above it to center against and opens at the top instead. Display order is the
// window's, top → bottom: an ordered lane and a search put the newest card on
// top, ★ Saved the last save. Both directions page lazily off
// IntersectionObserver sentinels.
//
// The rendered rows ARE a persisted, expandable navigation list: returning from
// the reader to an article that's already a rendered row (the common case — you
// stepped a few within the loaded window) re-anchors by scrolling to it with NO
// request and NO rebuild (see show()). Only a lane change or an article outside
// the rendered rows triggers a rebuild, and that rebuild paints from the cards
// the window already holds.

// Rows painted per batch in either direction (spec §5.3: cards arrive in pages
// of 100 and are painted 30 at a time). A paint-budget knob: a batch is drawn
// from the window's resident cards, and a page is requested only when the
// painted rows reach the edge of what the window holds.
const BATCH = 30

// Start fetching the next batch this far beyond the fold (a scroll runway so
// rows are ready before they're scrolled into view), in either direction.
const ROOT_MARGIN = "800px"

// Per-row save star. Tapping it toggles nav.toggleSaved without opening the
// reader; the row carries .srr-row-saved for the filled look.
// Parsed ONCE and cloned per row: rowEl runs for up to 60 rows on a render and 30
// more on every page-in, and an innerHTML assignment is a full HTML parse where
// cloning a two-node subtree is not.
const STAR_SVG = (() => {
   const t = document.createElement("template")
   t.innerHTML =
      '<svg viewBox="0 0 24 24" aria-hidden="true"><path d="M12 3.4l2.6 5.3 5.8.8-4.2 4.1 1 5.8-5.2-2.7-5.2 2.7 1-5.8-4.2-4.1 5.8-.8z"/></svg>'
   return t.content.firstElementChild as SVGElement
})()
// The per-row read toggle's icon: a ring, with a check inside it on an unread
// row (the act on offer is "mark read": check it off) and bare on a read one
// ("mark unread": the ring to fill back). styles.css shows the check by the
// row's srr-row-unread class. The ACTION, on purpose: the reader's Keep unread
// draws the same ring for the article's STATE (the check while it is read).
const READ_SVG = (() => {
   const t = document.createElement("template")
   t.innerHTML =
      '<svg viewBox="0 0 24 24" aria-hidden="true"><circle cx="12" cy="12" r="8"/><path class="srr-row-read-check" d="M8.5 12.2l2.4 2.4 4.6-4.8"/></svg>'
   return t.content.firstElementChild as SVGElement
})()

let container: HTMLElement
let rowsEl: HTMLElement | null = null
let topSentinel: HTMLElement
let bottomSentinel: HTMLElement
let onOpen: (id: number) => void = () => {}
// The gesture layer's two baseline resyncs (gestures.resetScroll and
// rebaseScroll, for the list). Every scroll the list writes goes through
// moveTo, which rebases (D147): a write left unsynced queues a
// scroll event the gesture layer reads as a downward scroll, and on a phone it
// shrinks the floating controls with no user scroll at all. A JUMP (the anchor
// positioning, the land-once commit, the reuse path, the arrivals pill, a
// keyboard selection) moves what is on screen, so it also restores the
// controls: notifyScroll's reset, after its moveTo. Every other write keeps the
// controls as the user's scroll left them: a COMPENSATION (a trim's or a
// prepend's bracket, compensateAround, the top terminus's, a reopen's keep)
// keeps the viewport still, and an anchored build's settle (its follow, a
// skeleton fill's re-assert) keeps its row where the jump put it. A steady
// scroll down a long list meets a compensation on every page-in once the DOM
// window is full.
export interface ScrollSync {
   reset(): void
   rebase(): void
}
let scrollSync: ScrollSync | null = null
// Surfaces a scroll-paging failure (a page request that failed during fetchOlder/
// fetchNewer). The initial render reports errors through its awaited show() chain;
// the incremental paging fired off the IntersectionObserver has no such caller, so
// without this its rejection would be an unhandled promise — the list would just
// stop growing with no feedback. app wires this to its retry-able error popup.
let onError: (e: unknown) => void = () => {}

// The scroll seam (split view): window below the breakpoint, the pane element
// in split. Swapped by app.ts via setScroller on init and on every breakpoint
// crossing (which also invalidates + re-renders, so the IO root is re-read).
let sc: Scroller = windowScroller()
export function setScroller(s: Scroller): void {
   sc = s
}

// The one writer of the list's scroll position (D147): the
// scroller moves, and the controls' baseline follows it (ScrollSync).
function moveTo(y: number, smooth = false): void {
   if (smooth) sc.smoothTo(y)
   else sc.to(y)
   scrollSync?.rebase()
}

// A jump's restore of the controls, after its moveTo (ScrollSync).
function notifyScroll(): void {
   scrollSync?.reset()
}

// "Is a LIVE reader holding the shared cursor?" — layout.ts's readerLive, injected by app.ts
// for the same reason the scroller is: this module sits below the controllers
// and cannot import one (reader.ts already imports this, so the edge would be a
// cycle). The default answers "no reader", which is the single-surface truth and
// the one a unit test gets for free.
let readerHoldsCursor: () => boolean = () => false
export function setCursorOwner(fn: () => boolean): void {
   readerHoldsCursor = fn
}

// Freshness token: a new render() reassigns it so any in-flight load (or pending
// observer callback) from the prior lane bails before touching the DOM — the
// same discipline as dropdown's fill tokens and nav's prefetch.
let tok: object = {}
// The view the current build's rows came from (nav.view() when render() seeded
// it). Every row, every page and every flag of this build is read from it, never
// from whatever view nav holds by the time a page lands.
let lv: LaneView | null = null
let newest = -1 // id of the topmost row rendered (-1 = none yet)
let oldest = -1 // id of the bottommost row rendered (-1 = none yet)
let exhaustedTop = false // the window says nothing lies above the top row
let exhaustedBottom = false // the window says nothing lies below the bottom row
let loadingTop = false // a newer-load is in flight (re-entry guard for fetchNewer)
let loadingBottom = false // an older-load is in flight (re-entry guard for fetchOlder)
let pumping = false // a downward viewport-fill loop is running (re-entry guard for pump)
let growing = false // an onStoreGrown reopen/rebuild is in flight (re-entry guard)
let builtKey: string | null = null // membershipKey() the current DOM was built for
let builtFor = -1 // the cursor id the current (or in-flight) build anchored on
let observer: IntersectionObserver | null = null
// Set by a genuine user scroll gesture (wheel/touch/key) during a render, so the
// post-fill anchor re-assert never yanks the page out from under the reader.
// Programmatic scrolls (sc.to) don't fire these, so they don't trip it.
let userScrolled = false

// ── "N new" arrivals pill (RDR-07) ───────────────────────────────────────────
// The unread lane members ABOVE THE VIEWPORT (step-5 design §6.5): the unread
// cards resident above the first visible row, in that row's range, plus that
// range's newer_unread — the unread members past the top of what the window
// holds — less this reader's own marks above it since that count was fetched.
// The window computes it (LaneView.arrivals, 0 for ★ Saved and a search, D88); the list only
// asks, from the row at the top of the viewport. So it keeps both halves of the
// signal: arrivals a gen adoption paged in silently above the fold (fetchNewer's
// compensation keeps them out of sight), and the unloaded rest newer_unread
// adds — the half srr's pill could not count.
//
//  - it is an OVERLAY (position:fixed, styles.css) — it takes no layout, so the
//    scroll-pinning contract stays exactly intact;
//  - it is recomputed, never accumulated: after a scroll (once per frame), a
//    build that has landed, and every refresh() (the listRows effect: a mark, a
//    page nav absorbed, an adopted state). A rebuild or a lane change drops it,
//    and a count of 0 hides it.
let pillEl: HTMLElement | null = null
let pillCount = 0 // the count the pill shows (0: no pill)
// The pending viewport scan's frame (scheduleScan): at most one per frame.
let scanFrame = 0

export function setup(
   el: HTMLElement,
   open: (id: number) => void,
   scroll?: ScrollSync,
   onPageError?: (e: unknown) => void,
): void {
   container = el
   onOpen = open
   // A lane's reopen (a category lane's, D136; a thresholded lane's,
   // D189) anchors at the list's top visible row while the list
   // holds the reader's position.
   nav.setListTop(topRow)
   scrollSync = scroll ?? null
   onError = onPageError ?? (() => {})
   container.addEventListener("click", (e) => {
      const target = e.target as HTMLElement
      const a = target.closest("a.srr-row") as HTMLElement | null
      if (!a) return
      // The row is a real <a href="#id"> for keyboard/semantics, but
      // <base target="_blank"> would open it in a new tab — intercept and
      // route in-SPA instead (covers a star tap too: the star lives inside <a>).
      e.preventDefault()
      const id = Number(a.dataset.chron)
      // A committed row swipe (RDR14) has already acted on this row; the
      // finger-lift's click must not ALSO open the reader. Engines differ on
      // whether a canceled touchmove sequence still synthesizes the click, so
      // the guard is here rather than assumed away.
      if (swipeClickGuard) {
         swipeClickGuard = false
         return
      }
      // The save star toggles in place; it does NOT open the reader. In the
      // Saved view, un-saving drops the row from the feed straight away.
      if (target.closest(".srr-row-star")) {
         toggleRowSave(a)
         return
      }
      // The read toggle, likewise in place: the mouse's "mark unread" on desktop
      // (the ← swipe is touch-only and `u` needs the keyboard).
      if (target.closest(".srr-row-read")) {
         toggleRowRead(a)
         return
      }
      onOpen(id)
   })
   // A genuine scroll gesture during a progressive render disables the post-fill
   // anchor re-assert (the user's position wins). A programmatic sc.to
   // fires "scroll" but NOT these, so it never trips the flag. Nor does an
   // event an owner claimed (D146): the lane capsule's horizontal
   // wheel burst and the lane sheet's page guard preventDefault theirs, which
   // scrolls nothing, and an owner's listener sits below the document (or on
   // its capture phase), so it has run by now.
   // (app.ts's keymap, registered on the document after this, is no owner
   // here: its keys still count.)
   const markScrolled = (e: Event) => {
      if (!e.defaultPrevented) userScrolled = true
   }
   container.ownerDocument.addEventListener("wheel", markScrolled, {
      passive: true,
   })
   container.ownerDocument.addEventListener("touchstart", markScrolled, {
      passive: true,
   })
   container.ownerDocument.addEventListener("keydown", markScrolled)
   // A new touch means the previous gesture's synthesized click can no longer
   // arrive, so the swipe's click guard has done its job (or was never needed —
   // engines differ on whether a canceled touchmove sequence still produces the
   // click). Clearing it HERE rather than on a timer is what keeps a swipe that
   // produced no click from swallowing the next genuine tap.
   container.ownerDocument.addEventListener(
      "touchstart",
      () => {
         swipeClickGuard = false
      },
      { passive: true },
   )
   // Pull to refresh (RDR11): an overscroll pull that STARTS on this container
   // runs one refresh cycle. The touch machine is gestures.ts's — one state
   // machine, so the pull axis-locks against the horizontal swipe and the
   // two-finger cycle instead of racing them — but the surface and the action
   // are the list's, so the registration lives here rather than in app.ts's
   // setupGestures call. refreshNow() is the SAME entry point the background
   // triggers use and carries app.ts's guardBg mutex inside it, so this adds a
   // trigger, never a second concurrency path.
   setPullRefresh(container, () => refreshNow())
   // Row swipe actions (RDR14): → toggles ★ Saved, ← toggles read. Same
   // registration story as the pull — the touch machine is gestures.ts's (one
   // machine, so the row swipe axis-locks against the pull and the reader's
   // prev/next instead of racing them), the rows and the actions are the list's.
   setRowSwipe(container, {
      row: (t) => (t instanceof Element ? t.closest<HTMLElement>("a.srr-row") : null),
      move: paintRowSwipe,
      end: endRowSwipe,
   })
   // The viewport scan follows every scroll — the window's below the breakpoint,
   // this container's in split. Registered once (the same listener is never
   // added twice); a scan with no rows or no view does nothing.
   window.addEventListener("scroll", scheduleScan, { passive: true })
   container.addEventListener("scroll", scheduleScan, { passive: true })
   // No compaction follows this container's scroll: gestures.ts's window
   // handler covers the phone list and the split reader, and under split the
   // pane's row, toggle · ···, never shrinks (D97 addendum).
}

// The viewport scan: ask the view what lies above the first visible row, and
// report that row as shown — "the newest card shown", mark-all-read's upto, is
// the top visible row, never a card only paged in above the fold (RDR-32; the
// window keeps the highest id it was told, so one wrong report outlives every
// right one). Two states show rows the reader is not looking at, and report
// nothing: a hidden list (the reader over it), and an anchored build that has
// not landed — land-once holds at the top of the list, with up to a batch of
// rows above the landing on screen, until its settle commits (the commit
// scans). The window's own view, never nav's: nav may hold the next lane's by
// now (plan 5g, 5g-i).
function scanViewport(): void {
   scanFrame = 0
   if (!rowsEl || lv === null || container.hidden || container.classList.contains(ANCHORING_CLASS)) return
   const row = firstVisibleRow()
   if (row === null) return
   const id = Number(row.dataset.chron)
   lv.noteShown(id)
   paintNewPill(lv.arrivals(id))
}

// One scan per frame however many scrolls, pages and refreshes ask for it. With
// no requestAnimationFrame (an environment without one) it runs at once.
function scheduleScan(): void {
   if (typeof requestAnimationFrame !== "function") return scanViewport()
   if (!scanFrame) scanFrame = requestAnimationFrame(scanViewport)
}

// Show `n` (the arrivals above the first visible row) on the pill, or hide it.
// The scan runs on every scrolled frame: a count that did not change leaves the
// pill exactly as it is.
function paintNewPill(n: number): void {
   if (n <= 0) {
      resetNewPill()
      return
   }
   if (n === pillCount && pillEl !== null) return
   pillCount = n
   if (!pillEl) {
      const b = document.createElement("button")
      b.type = "button"
      b.className = "srr-new-pill"
      // A real <button> (keyboard reachable, labelled), not decoration — and no
      // live region: its count follows the scroll position now (RDR-07), so a
      // polite region would speak on every scrolled frame. Its label is always
      // current (plan 5g, PROPOSED 5g-o).
      const arrow = el("span", "srr-new-pill-arrow")
      arrow.setAttribute("aria-hidden", "true")
      arrow.textContent = "↑"
      b.append(arrow, el("span", "srr-new-pill-label"))
      b.addEventListener("click", jumpToNew)
      pillEl = b
      // First child of the list container: the pill is the top-of-list control,
      // so DOM order matches where it paints (it is fixed, so this costs the
      // rows no layout either way).
      container.insertBefore(b, container.firstChild)
   }
   const badge = countBadge(n)
   pillEl.querySelector(".srr-new-pill-label")!.textContent = `${badge} new`
   const name = `${badge} new ${n === 1 ? "article" : "articles"} — jump to the top of the list`
   pillEl.setAttribute("aria-label", name)
   pillEl.title = name
}

// Tap/Enter on the pill: ride up to the top of the painted rows and drop the
// signal. Smooth, because the whole point is showing you the rows travel past —
// except under prefers-reduced-motion, where the same jump happens instantly
// (the CSS can't reach a scroll behavior, so this one check lives here). The
// scans that scroll triggers count again from the top: what lies above it still
// (newer_unread) brings the pill back while the top sentinel pages it in.
function jumpToNew(): void {
   resetNewPill()
   moveTo(0, !prefersReducedMotion())
   notifyScroll()
}

// Drop the pill. Every rebuild/collapse path goes through here, so a lane
// change can't leave a count that belongs to another view on screen.
function resetNewPill(): void {
   pillCount = 0
   pillEl?.remove()
   pillEl = null
}

// ── Row swipe actions (RDR14) ────────────────────────────────────────────────
// A one-finger horizontal swipe on a row acts on THAT row: → toggles ★ Saved
// (the star's own action, with the whole row as the target), ← toggles read, in
// every lane — ★ Saved, search and w: included, because read flags are global
// (spec §5.2). The touch state machine and the axis lock live in gestures.ts
// (one machine, or the row swipe could not lock against the pull and the
// reader's prev/next); what lives here is the row shape, the affordance, and
// the two actions.
//
// The affordance is a CSS custom property, not a class per state: the row's
// children translate by --swipe while the row box itself stays put, revealing a
// full-width action panel with a glyph at the edge the finger came from
// (styles.css). That division matters twice — the row keeps its layout box
// (pinHeights' measured intrinsic size stays exact, so a swipe can never shift
// the scroll) and the bump/edge animations that own `transform` on the row are
// untouched.
//
// The feel is Gmail's, in three motions. While the finger is down the content
// tracks it 1:1 (no damping: the panel it uncovers IS the progress). A release
// short of the trigger springs the content back under a CSS transition. A
// commit carries the content on to the edge, the action lands at once (the
// state is never held hostage to an animation), and the content slides back in
// from the same edge wearing its new state — the greyed title, the filled star.
// Each settle phase waits for the body's `transitionend` (with a timer as the
// fallback, for a transition the engine never ran), and the affordance comes
// off only once the last one has landed; under reduced motion every phase is
// skipped and the retract is instant, the state change its only confirmation.

// The settle transition's length (styles.css .srr-row-settle), and the slack
// the fallback timer adds before it concludes the engine ran no transition.
const SETTLE_MS = 200
const SETTLE_SLACK_MS = 100
// The haptic tick as the swipe arms (Android's Vibration API; engines without it
// — iOS, jsdom — simply get none). Short: a tick, not a buzz.
const HAPTIC_MS = 10

// A committed swipe suppresses the finger-lift's click on the row (which would
// otherwise open the reader — see setup's click handler).
let swipeClickGuard = false

interface RowAction {
   // Which edge the affordance reveals, and what it means (styles.css).
   kind: "read" | "save"
   // The OUTCOME of releasing now, not the current state.
   icon: string
   run: () => void
}

// What a swipe in `dir` would do to this row, or null when it would do nothing —
// which is also how the affordance learns to stay still (paintRowSwipe).
function swipeAction(row: HTMLElement, dir: -1 | 1): RowAction | null {
   const id = Number(row.dataset.chron)
   if (!Number.isFinite(id)) return null
   if (dir > 0) {
      // → ★ Saved. Addressed by id alone, so it works on a ★ Saved row whose
      // card is still being looked up, and in every lane (in the Saved view it
      // un-saves and the row leaves).
      const saved = nav.isSaved(id)
      return {
         kind: "save",
         icon: saved ? "☆" : "★",
         run: () => toggleRowSave(row),
      }
   }
   // ← the read toggle: this one article, through nav (design §7.4), which
   // applies it at once and queues it in the outbox — no other row moves. A
   // skeleton row (a ★ Saved card still being looked up) has no card, so no
   // flag, to flip yet.
   if (row.dataset.feed === undefined) return null
   const unread = !rowRead(id)
   return {
      kind: "read",
      icon: unread ? "✓" : "↺",
      run: () => nav.markRead(id, unread),
   }
}

// The resolved action for the gesture in flight. It is cached for two reasons:
// the affordance must not change its mind mid-drag, and there is no reason to
// re-derive it on every touchmove. Keyed on the row AND the direction, so a
// finger that crosses back over zero gets the other action honestly.
let swipeCache: {
   row: HTMLElement
   dir: -1 | 1
   act: RowAction | null
} | null = null

function actionFor(row: HTMLElement, dir: -1 | 1): RowAction | null {
   if (swipeCache && swipeCache.row === row && swipeCache.dir === dir) return swipeCache.act
   swipeCache = { row, dir, act: swipeAction(row, dir) }
   return swipeCache.act
}

function paintRowSwipe(row: HTMLElement, dx: number, armed: boolean): void {
   const act = actionFor(row, dx < 0 ? -1 : 1)
   // Nothing to do in this direction: the row simply doesn't move, which reads as
   // "there is nothing here" rather than promising an action that no-ops.
   if (!act) {
      clearRowSwipe(row)
      return
   }
   // A finger landing on a row still easing home takes it over live: the settle
   // is dropped (clearRowSwipe) and the content snaps under the finger.
   if (settling?.row === row) clearRowSwipe(row)
   const wasArmed = row.classList.contains("srr-row-armed")
   row.dataset.swipe = act.kind
   row.dataset.swipeIcon = act.icon
   row.classList.toggle("srr-row-armed", armed)
   // The tick marks the CROSSING: once as the swipe arms, again only after it
   // has disarmed and re-armed.
   if (armed && !wasArmed) navigator.vibrate?.(HAPTIC_MS)
   row.style.setProperty("--swipe", dx + "px")
}

function clearRowSwipe(row: HTMLElement): void {
   if (settling?.row === row) cancelSettle()
   delete row.dataset.swipe
   delete row.dataset.swipeIcon
   row.classList.remove("srr-row-armed", "srr-row-settle")
   row.style.removeProperty("--swipe")
}

// The settle in flight (one at a time: a second row's gesture ends the first's
// early, which is also what makes cancellation a single null check).
let settling: { row: HTMLElement; stop: () => void } | null = null

function cancelSettle(): void {
   const s = settling
   settling = null
   s?.stop()
}

// Ease the row's content home from wherever the finger left it — via the far
// edge first when `dir` is a commit (Gmail's exit-and-return), straight back
// when it is 0. Each phase is one transition on the row's body; the affordance
// comes off after the last.
function settleRowSwipe(row: HTMLElement, dir: -1 | 0 | 1): void {
   cancelSettle()
   // Nothing painted (an inert direction), nothing to ease. A row the action
   // removed from the list has no screen to ease across either.
   if (row.dataset.swipe === undefined || !row.isConnected || prefersReducedMotion()) {
      clearRowSwipe(row)
      return
   }
   const body = row.querySelector(".srr-row-body")
   // The phases left to run: exit to the far edge (a commit only), then return.
   const phases: string[] = []
   if (dir !== 0) phases.push(`${dir * (row.clientWidth || window.innerWidth)}px`)
   phases.push("0px")
   let timer = 0
   const onEnd = (e: Event) => {
      // The star translates alongside the body and ends its own transition:
      // only the body's counts, or the return phase would be cut short.
      if (e.target !== body || (e as TransitionEvent).propertyName !== "transform") return
      next()
   }
   const stop = () => {
      clearTimeout(timer)
      row.removeEventListener("transitionend", onEnd)
   }
   const next = () => {
      stop()
      const to = phases.shift()
      if (to === undefined) {
         settling = null
         clearRowSwipe(row)
         return
      }
      row.style.setProperty("--swipe", to)
      row.addEventListener("transitionend", onEnd)
      timer = window.setTimeout(next, SETTLE_MS + SETTLE_SLACK_MS)
   }
   settling = { row, stop }
   row.classList.add("srr-row-settle")
   next()
}

// The gesture ended (dir 0 = retracted or cancelled). The action lands first,
// then the content eases home over the row's new state.
function endRowSwipe(row: HTMLElement, dir: -1 | 0 | 1): void {
   const act = dir === 0 ? null : actionFor(row, dir)
   // gestures.ts calls end() for a commit AND for every retract/cancel, so this
   // is the one exit where the gesture's cached action can be dropped.
   swipeCache = null
   if (!act) {
      settleRowSwipe(row, 0)
      return
   }
   swipeClickGuard = true
   act.run()
   // Re-derive the rendered rows from live state instead of patching one row: a
   // save can drop the row (★ Saved), and the listRows effect that makes the
   // same pass is DEFERRED — while a command holds model.rendering (a landing in
   // flight beside the pane) it waits — and a swipe owes its feedback now.
   // Deliberately NOT a rebuild: the view is frozen (spec §5.2), so a row read
   // in an unread-only view stays, greyed, until the lane is entered again.
   refresh()
   settleRowSwipe(row, dir)
   // The badges and the other pane follow the mark/save the action made
   // (model.readRev / model.saved) — nothing to announce from here.
}

// The read toggle's tap: this one article, through nav (design §7.4), the same
// act as the ← swipe. A skeleton row (a ★ Saved card still being looked up) has
// no card, so no flag to flip yet. Painted here, not left to the deferred
// listRows effect: a tap owes its feedback now.
function toggleRowRead(a: HTMLElement): void {
   if (a.dataset.feed === undefined) return
   const id = Number(a.dataset.chron)
   nav.markRead(id, !rowRead(id))
   paintRead(a, rowRead(id))
}

// A row's effective flag, read from the view its row was painted from (lv),
// as refresh() paints it: right after a lane switch nav already holds the next
// lane's view, which may hold no card for the row (read as unread there).
function rowRead(id: number): boolean {
   return lv !== null ? lv.effectiveRead(id) : nav.isRead(id)
}

// The ★ Saved toggle, shared by the star tap and the → swipe so the two cannot
// drift — the swipe is the same action with the whole row as its target.
function toggleRowSave(a: HTMLElement): void {
   const id = Number(a.dataset.chron)
   const nowSaved = nav.toggleSaved(id)
   // Painted here, not left to the deferred listRows effect: a ★ tap owes its
   // feedback now, even while a command holds rendering.
   a.classList.toggle("srr-row-saved", nowSaved)
   a.querySelector(".srr-row-star")?.setAttribute("aria-pressed", String(nowSaved))
   if (savedView() && !nowSaved) {
      a.remove()
      syncEdges() // the removed row may have been the one paging continues from
      relabelDividers() // drop a day divider the removed row may have orphaned
      if (rowsEl && !rowsEl.querySelector("a.srr-row")) showEmptyState()
      else syncRovingTab() // the removed row may have held the lone Tab stop
   }
}

// Is the built view ★ Saved? Asked of the view the rows came from, not of the
// lane nav holds now, which may already be the next one.
function savedView(): boolean {
   return lv !== null && lv.spec.kind === "saved"
}

// One headline row: a source-colored rail + ("source · age" eyebrow over the
// title). Unread reads as full-ink weight + saturated rail, read as dimmed.
// Display fallbacks ("(untitled)", the "[DELETED]" feed tombstone) live here.
// Born complete from its card; with no card (`card` undefined — a ★ Saved row
// whose card is still being looked up, design §6.6) it is a height-reserved
// SKELETON that fillRow() populates in place once the card arrives. Id-derived
// bits (href, saved star, current highlight) are set up front; card-derived bits
// (source color/name, age, title, read weight, data-ts) come with the card.
//
// The row keeps srr's `data-chron` attribute name (the styles, the browser
// suite and the pager read it); its value is the article id.
export function rowEl(
   id: number,
   card: ICardWire | undefined,
   read: boolean,
   // One saved-set read per BATCH, threaded by the render/page passes (the
   // default covers direct one-off callers, e.g. tests).
   savedSet: ReadonlySet<number> = savedNow(),
): HTMLElement {
   const a = el("a", "srr-row")
   a.href = "#" + id + nav.tokensSuffix()
   a.dataset.chron = String(id)
   // Roving tabindex: every row defaults OUT of the Tab order; syncRovingTab puts
   // exactly one back in (the cursor, or the first row), so Tab lands on the
   // selection instead of stepping through every article.
   a.tabIndex = -1
   // The article currently in the reader (the one you were just reading) is
   // highlighted wherever it appears, so returning to the list lands you on it.
   if (id === nav.currentChron()) a.classList.add("srr-row-current")
   const saved = savedSet.has(id)
   if (saved) a.classList.add("srr-row-saved")
   const body = el("div", "srr-row-body")
   // Source-first head: the source name (the primary triage key) leads as a
   // colored mono eyebrow, with the age right-aligned beside it; the title
   // follows beneath.
   const head = el("div", "srr-row-head")
   const source = el("span", "srr-row-source")
   const age = el("time", "srr-row-age")
   // The tier's dots between the two (D189); hidden until a card says.
   head.append(source, rowTier(null), age)
   const title = el("div", "srr-row-title")
   // A headline takes its direction from its own first strong character, so an
   // Arabic or Hebrew title lines up right beside Latin ones instead of
   // inheriting the page's LTR (the reader's <h1> carries the same attribute).
   title.dir = "auto"
   body.append(head, title)
   const toggle = el("span", "srr-row-read")
   toggle.setAttribute("role", "button")
   toggle.appendChild(READ_SVG.cloneNode(true))
   const star = el("span", "srr-row-star")
   star.setAttribute("role", "button")
   star.setAttribute("aria-label", "Save article")
   star.setAttribute("aria-pressed", String(saved))
   star.appendChild(STAR_SVG.cloneNode(true))
   // The row's edge is a column of the two controls, the ★ on top and the read
   // toggle under it. refresh() and fillRow() read the row's shape by position:
   // the column is the row's LAST child, the star its first, the toggle its last.
   const tools = el("span", "srr-row-tools")
   tools.append(star, toggle)
   a.append(body, tools)
   paintRead(a, read)
   if (card !== undefined) fillRow(a, card, read)
   else a.classList.add("srr-row-skeleton")
   return a
}

// A row for `id` as the view holds it: its card (if resident) and its effective
// read flag, read at the moment the row is built — a mark that landed while the
// row's page was in flight is already in it.
function viewRow(v: LaneView, id: number, savedSet: ReadonlySet<number>): HTMLElement {
   return rowEl(id, v.card(id), v.effectiveRead(id), savedSet)
}

// Write a row title, marking the matched terms while a query is what put the row
// on screen (RDR8). Outside search mode this is exactly the textContent write it
// replaces — and INSIDE it, it is still element building plus text nodes: a
// title is untrusted feed content, so it never touches innerHTML, and the
// <mark>s are real elements the browser exposes to AT as emphasis.
//
// matchSpans returns RAW-string ranges (it owns the fold→raw mapping and returns
// nothing at all when that mapping can't be verified), so all that is left here
// is to walk them: text, mark, text, …
function paintTitle(host: Element, text: string): void {
   const q = nav.searchQuery() // "" outside search, and matchSpans answers [] for it
   const spans = q ? matchSpans(text, q) : []
   if (spans.length === 0) {
      host.textContent = text
      return
   }
   host.replaceChildren()
   let at = 0
   for (const [s, e] of spans) {
      if (s > at) host.append(text.slice(at, s))
      const m = document.createElement("mark")
      m.textContent = text.slice(s, e)
      host.append(m)
      at = e
   }
   if (at < text.length) host.append(text.slice(at))
}

// A row's tier dots (D189): tier.ts's glyph under the row's own class,
// hidden for an unscored card (null), dimmed on a read row by CSS.
function rowTier(tier: number | null): HTMLElement {
   const dots = tierDots(tier)
   dots.classList.add("srr-row-tier")
   return dots
}

// Populate a row's card-derived content in place: a skeleton once its card has
// been looked up, or rowEl's own content path when the card is present.
// Idempotent. `read` is the view's effective flag for the card.
export function fillRow(a: HTMLElement, card: ICardWire, read: boolean): void {
   // Stable per-source color slot (see styles.css [data-src]): the source-colored
   // left rail + eyebrow let the feed be triaged by origin.
   a.dataset.feed = String(card.f)
   stampSrc(a, card.f)
   // The article's own timestamp (published, else fetched) — relabelDividers
   // buckets rows into day strata by comparing the day label of consecutive rows.
   a.dataset.ts = String(card.w)
   paintRead(a, read)
   // rowEl builds every row as a.append(body, tools) / body.append(head, title) /
   // head.append(source, tier, age), and fillRow is only ever handed a row rowEl made
   // — so these are O(1) sibling reads rather than three descendant queries per
   // row, ~90 per scroll page-in. Same trade the star lookup in refresh() takes:
   // it couples this function to rowEl's shape, which is why they sit together.
   const body = a.firstElementChild!
   const head = body.firstElementChild!
   head.firstElementChild!.textContent = data.feedTitle(card.f) // .srr-row-source
   // Rows are recycled: the dots are rebuilt from this card, so an unscored one
   // hides what the previous card showed.
   head.firstElementChild!.nextElementSibling!.replaceWith(rowTier(card.tier ?? null)) // .srr-row-tier
   head.lastElementChild!.textContent = timeAgo(card.w) // .srr-row-age
   paintTitle(body.lastElementChild as HTMLElement, card.t || "(untitled)")
   a.classList.remove("srr-row-skeleton")
}

// A row's read flag as painted: the unread class (title weight, the rail) and
// the read toggle's label, which names the act it offers. The toggle is the
// tools column's last child (rowEl's shape, read by position as refresh() does).
function paintRead(a: HTMLElement, read: boolean): void {
   a.classList.toggle("srr-row-unread", !read)
   a.lastElementChild?.lastElementChild?.setAttribute("aria-label", read ? "Mark unread" : "Mark read")
}

// The list's DOM window: how many screens' worth of rows stay materialized,
// centered on the viewport (~3 above, ~3 below the visible one).
//
// Rows used to be kept forever, so a deep walk through a 50k+ [ALL] lane
// accumulated tens of thousands of nodes (content-visibility:auto caps PAINT,
// not memory) and every page-in walked ALL of them in pinHeights and
// relabelDividers — so paging got slower the further you scrolled. The DOM is
// bounded here; the cards stay resident in the lane window (spec §5.2), which
// is where a trimmed row comes back from.
const WINDOW_VIEWPORTS = 7

// Fallback budget where row heights aren't measurable (jsdom). Generous enough
// that no realistic viewport pages past it before the height-derived budget
// takes over in a real browser.
const MIN_WINDOW_ROWS = BATCH * 3

// The live row-count budget, derived from the MEASURED row height rather than
// fixed, so a dense phone list and a roomy desktop one keep the same SCROLL
// distance of buffer. That distance is the load-bearing part: it must comfortably
// exceed the IntersectionObserver's ROOT_MARGIN, or trimming an edge would put
// its sentinel straight back in range and re-trigger the paging that refills it.
function rowBudget(rows: HTMLElement[]): number {
   const sample = Math.min(rows.length, 10)
   let total = 0
   for (let i = 0; i < sample; i++) total += rows[i].offsetHeight
   const mean = sample ? total / sample : 0
   if (!mean) return MIN_WINDOW_ROWS // no layout (jsdom): fall back to a count
   return Math.max(MIN_WINDOW_ROWS, Math.ceil((WINDOW_VIEWPORTS * sc.viewportH()) / mean))
}

// Viewport-anchored scroll compensation — the ONE bracket trimWindow's removal
// and fetchNewer's prepend both run their mutation inside: record where `anchor`
// (a row actually reaching into the viewport) sits, mutate, and scroll by how
// far it moved. Never a scrollHeight delta, which folds in changes that aren't
// directly above the viewport and lurches it. A compensation is no jump: the
// controls' baseline is rebased (moveTo), never reset, so a list the user
// scrolls down stays compact across its page-ins (D97 follow-up).
function compensateAround(anchor: HTMLElement | null, mutate: () => void): void {
   const before = anchor ? anchor.getBoundingClientRect().top : 0
   mutate()
   const shift = anchor ? anchor.getBoundingClientRect().top - before : 0
   if (shift) moveTo(sc.y() + shift)
}

// Drop rows past the budget from the FAR side of the direction just paged.
//
// A trimmed edge is RE-PAGEABLE, never exhausted: the matching exhausted flag is
// cleared and its terminus removed, so scrolling back re-materializes those rows
// through the existing fetch paths — from the window's resident cards, with no
// request (spec §5.2: trimmed rows never come back from the server). The removal
// runs inside compensateAround, whose bracket is what keeps the viewport still.
function trimWindow(side: "top" | "bottom"): void {
   if (!rowsEl) return
   // Every budget rowBudget can return is at least MIN_WINDOW_ROWS, so a window
   // that small has no excess by construction — bail before materializing the
   // row list and before rowBudget's offsetHeight sample forces a layout (it
   // runs right after pinHeights dirtied it). childElementCount counts the
   // dividers and termini too, so it can only OVER-estimate the row count.
   if (rowsEl.childElementCount <= MIN_WINDOW_ROWS) return
   const rows = allRows()
   const excess = rows.length - rowBudget(rows)
   if (excess <= 0) return

   const victims = side === "top" ? rows.slice(0, excess) : rows.slice(rows.length - excess)
   const kept = side === "top" ? rows.slice(excess) : rows.slice(0, rows.length - excess)
   if (!kept.length) return // never trim the window away entirely

   // Anchor among the SURVIVORS, so a trim that reaches into the viewport still
   // measures against a row that is still in the document afterwards.
   const anchor = kept.find((r) => r.getBoundingClientRect().bottom > 0) ?? kept[0]
   compensateAround(anchor, () => {
      for (const r of victims) r.remove()

      // The window edge moved, so the paging cursor moves with it — and the edge
      // is open again by construction.
      if (side === "top") {
         newest = Number(kept[0].dataset.chron)
         exhaustedTop = false
         syncTopTerminus() // no compensate: the enclosing bracket covers this removal too
      } else {
         oldest = Number(kept[kept.length - 1].dataset.chron)
         exhaustedBottom = false
         syncBottomTerminus()
      }
      relabelDividers()
   })
}

// After rows left the list by hand (★ Saved un-saves), re-read its edges from
// the DOM: paging continues from the rows actually on screen. Left alone, an
// edge would name an article that is no longer a member, and the view has
// nothing to page beyond a non-member — the rows past it would never come.
function syncEdges(): void {
   if (!rowsEl) return
   const rows = allRows()
   if (!rows.length) return
   newest = Number(rows[0].dataset.chron)
   oldest = Number(rows[rows.length - 1].dataset.chron)
}

// The per-row chrome (padding + border) subtracted from every measured height.
// Identical for every .srr-row — .srr-row's box carries no media-query override —
// so it is sampled once per build instead of once per pinHeights call, which the
// land-once settle loop runs up to 20 times.
let rowChrome = -1

// Pin each row's REAL height as its content-visibility intrinsic size. Rows are
// virtualized with `content-visibility: auto; contain-intrinsic-size: auto 3.75rem`
// (styles.css). Every non-search row is one height (the title reserves two lines)
// and the placeholder is that height — but only at the default type size, zoom
// and fonts; anything else makes it wrong for every row. With the list's browser
// scroll anchoring off (overflow-anchor:none, for Safari parity), nothing
// absorbs a placeholder→real correction happening ABOVE the viewport: the
// moment a skipped row renders (scrolled into view, or swept past by a
// prepend's compensation scroll) its size jumps and shoves the viewport — the
// upward-scroll jump. Measuring each row once and pinning its true height
// makes the reserved space exact, so a row's size never changes when it later
// renders or skips, on any engine. Called at every
// insertion path so the invariant "every loaded row's intrinsic size is its real
// height" holds, keeping the fetchNewer prepend compensation exact. One forced
// layout per batch (the offsetHeight read); the rows stay virtualized afterward.
//
// `contain-intrinsic-size` sizes the CONTENT box, but offsetHeight is the
// border-box (box-sizing:border-box). Pinning offsetHeight directly makes a
// skipped row reserve offsetHeight + padding + border — ~19px too tall per row,
// which over-scrolls the prepend compensation. Subtract the row chrome (identical
// for every .srr-row) so the reserved border-box equals the real rendered height.
function pinHeights(rows: HTMLElement[]): void {
   if (!rows.length) return
   for (const r of rows) r.style.setProperty("content-visibility", "visible")
   const heights = rows.map((r) => r.offsetHeight) // single forced layout, then cached reads
   if (rowChrome < 0) {
      const cs = getComputedStyle(rows[0])
      const px = (v: string): number => parseFloat(v) || 0 // "" (jsdom) / "auto" → 0
      rowChrome = px(cs.paddingTop) + px(cs.paddingBottom) + px(cs.borderTopWidth) + px(cs.borderBottomWidth)
   }
   const chrome = rowChrome
   rows.forEach((r, i) => {
      r.style.setProperty("contain-intrinsic-size", `auto ${Math.max(0, heights[i] - chrome)}px`)
      r.style.removeProperty("content-visibility")
   })
}

// The rows of `rows` that carry their card: a skeleton's height is still the
// placeholder's, and it is pinned when its card fills it.
const filledRows = (rows: HTMLElement[]): HTMLElement[] => rows.filter((r) => r.dataset.feed !== undefined)

function emptyState(): void {
   container.appendChild(emptyStateEl())
}

// Collapse a now-empty list (the Saved view after un-saving the last row) to its
// empty state, dropping the observer so a stale sentinel can't keep firing.
function showEmptyState(): void {
   teardownObserver()
   resetNewPill() // nothing left above the fold to point at
   rowsEl = null
   container.replaceChildren()
   emptyState()
}

// "Nothing to show, and the surface is done": the exit render() takes from its
// no-rows branches (an empty store, an empty view). Paired on purpose — an
// empty render still has to release the caller's first-paint signal, and
// splitting the two is how a bail leaves the loading veil up forever.
function bailEmpty(onInteractive?: () => void): void {
   emptyState()
   onInteractive?.()
}

// The settle veil (see render). Every exit of the settle loop commits, which
// lifts it; the timeout is the backstop for the exits that never reach commit —
// a build superseded mid-settle, a card lookup that never answers, a fonts.ready
// that never resolves — so no failure can leave the pane blank.
const VEIL_CLASS = "srr-list-settling"
const VEIL_MAX_MS = 1500
let veilTimer = 0
function veil(my: object): void {
   container.classList.add(VEIL_CLASS)
   veilTimer = window.setTimeout(() => {
      if (my === tok) unveil()
   }, VEIL_MAX_MS)
}
function unveil(): void {
   clearTimeout(veilTimer)
   container.classList.remove(VEIL_CLASS)
}

// An anchored build whose settle has not committed yet (see render): the rows
// are painted, but land-once's single scroll is still to come, or the immediate
// anchor is still following its row. Unstyled — state, not presentation, and a
// wider window than the veil, which is the split pane's painted half of it and
// lifts on a timeout. It is how the browser e2e tells "filled" from "landed": a
// page driven in between has its open menu dismissed by the landing's scroll.
// Only commit and the next build clear it, so a settle that never commits
// leaves it.
const ANCHORING_CLASS = "srr-list-anchoring"

// Re-assert the anchor — `settled`, a build's anchored position (render) —
// after a fill changed row heights, unless the user has scrolled (then their
// position wins). Only meaningful for a mid-lane seed (rows above it can
// grow/shrink); a top seed is at scroll 0 and grows downward, so it never needs
// this.
function reassertAnchor(settled: () => number | null): void {
   if (userScrolled) return
   const y = settled()
   if (y !== null) moveTo(y)
}

// The day label memo. relabelDividers runs on every insertion path and again at
// both paging edges, each time walking the whole loaded window and allocating
// two Dates per row — for a label that is a pure function of (ts, ctx) and that
// consecutive rows repeat by definition. Keyed on the context's own local
// midnight, so it self-invalidates at the day boundary rather than going stale
// in a session left open overnight.
let dayMemo = new Map<number, string>()
let dayMemoAt = -1
function dayLabel(ts: number, ctx: DayLabelCtx): string {
   if (dayMemoAt !== ctx.midnightNow) {
      dayMemo = new Map()
      dayMemoAt = ctx.midnightNow
   }
   let label = dayMemo.get(ts)
   if (label === undefined) {
      label = dayLabelWith(ts, ctx)
      dayMemo.set(ts, label)
   }
   return label
}

// The list's TIME axis: rebuild the sticky day-strata dividers from scratch over
// the currently rendered rows (idempotent — drop the old ones, walk the rows
// top-down, and insert a divider before the first row of each new day). Cheap:
// the window is bounded, and the day label is unique per calendar day so a
// label change IS a day boundary. Callers run it inside any scroll-compensation
// bracket so the divider heights ride the same scrollHeight delta as the rows.
function relabelDividers(): void {
   if (!rowsEl) return
   rowsEl.querySelectorAll(".srr-day-divider").forEach((d) => d.remove())
   // The view decides (LaneView.dividers): an ordered lane, w: included
   // (RDR-22), and a search (newest first, paged like a lane, D88) walk down through the days.
   // ★ Saved (save order) is a cross-time set whose rows aren't in date
   // order, so day strata would repeat chaotically instead of marking a walk.
   // A rows container laid by hand (the test seam, no view) relabels as an
   // ordered lane would. Under the pinned search bar a stuck divider parks
   // below the bar, not under it (both are sticky; the bar's z-index wins).
   if (lv !== null && !lv.dividers) return
   let prev: string | null = null
   const ctx = dayLabelCtx() // hoisted: the pass walks every loaded row
   const top = stickyOffset()
   for (const row of allRows()) {
      if (row.dataset.ts === undefined) continue // skeleton: no timestamp yet
      const label = dayLabel(Number(row.dataset.ts), ctx)
      if (label !== prev) {
         const d = el("div", "srr-day-divider")
         d.textContent = label
         if (top > 0) d.style.top = `${top}px`
         rowsEl.insertBefore(d, row)
         prev = label
      }
   }
}

// The termini's copy. Every list ends the same way: LATEST on top, OLDEST at
// the bottom. A search pages like a lane (D88), so it has no cap and its last
// row is the oldest match, not a server limit.
function terminusLabel(end: "top" | "bottom"): string {
   return end === "top" ? "LATEST" : "OLDEST"
}

// The list's bottom terminus: once the window says nothing lies below the
// bottom row, cap the rows with a sign-off so scrolling to the bottom reads as a
// definite end. Idempotent (one terminus at most) and cleared on every rebuild
// via replaceChildren; rowSibling skips it, so it never intercepts cursor
// stepping.
function syncBottomTerminus(): void {
   if (!rowsEl) return
   const existing = rowsEl.querySelector(".srr-wire-end")
   if (!exhaustedBottom) {
      existing?.remove()
      return
   }
   if (existing) return
   const end = el("div", "srr-wire-end")
   const rule = el("div", "srr-wire-end-rule")
   rule.textContent = terminusLabel("bottom")
   end.append(rule)
   rowsEl.appendChild(end)
}

// The list's top terminus — the symmetric cap: once nothing lies above the top
// row, prepend a sign-off so scrolling up reads as a definite end. Same
// idempotent/cleared-on-rebuild/rowSibling-skipped contract as the bottom. When
// `compensate`, it keeps the viewport put across the prepend (the incremental
// fetchNewer path, which compensates its own prepended rows the same way), and
// rebases the controls' baseline as that compensation does; render passes false
// because it sets scroll explicitly right after.
function syncTopTerminus(compensate = false): void {
   if (!rowsEl) return
   const existing = rowsEl.querySelector(".srr-wire-top")
   if (exhaustedTop === !!existing) return // already in the desired state
   const before = compensate ? sc.extent() : 0
   if (!exhaustedTop) {
      existing!.remove()
   } else {
      const top = el("div", "srr-wire-top")
      const rule = el("div", "srr-wire-end-rule")
      rule.textContent = terminusLabel("top")
      top.append(rule)
      rowsEl.insertBefore(top, rowsEl.firstChild)
   }
   if (compensate) {
      const delta = sc.extent() - before
      if (delta) moveTo(sc.y() + delta)
   }
}

// The next rows beyond `from` on `side`, nearest first: the window's resident
// rows, else — at an edge the window says is open — what one page brings (a
// before=/after= of 100, design §6.3; one request per edge, shared with the
// reader's background paging). null when the lane ends there. [] when the page
// answered but brought nothing past `from`: a request shared with a page that
// was answered before a newer one changes nothing (design 5b-b); the next call
// asks again instead of calling it the end.
async function nextBatch(my: object, v: LaneView, from: number, side: "up" | "down"): Promise<number[] | null> {
   const ids = v.rows(from, side, BATCH)
   if (ids.length) return ids
   if (v.edge(from, side) === "end") return null
   await v.page(side, from)
   if (my !== tok) return []
   const more = v.rows(from, side, BATCH)
   if (more.length) return more
   return v.edge(from, side) === "end" ? null : []
}

// Mount a fresh row window: the sentinel/rows scaffold plus the post-mount
// syncs — the termini caps and the roving Tab stop (the seed/current row, or
// the first).
function mountRows(rows: HTMLElement[]): void {
   rowsEl = el("div", "srr-list-rows")
   topSentinel = el("div", "srr-list-sentinel")
   bottomSentinel = el("div", "srr-list-sentinel")
   const frag = document.createDocumentFragment()
   for (const r of rows) frag.appendChild(r)
   rowsEl.appendChild(frag)
   container.append(topSentinel, rowsEl, bottomSentinel)
   syncBottomTerminus() // cap the rows when the whole view fits one batch
   syncTopTerminus() // and cap the top when the seed is the lane's top
   syncRovingTab()
}

// Fill the skeleton rows among `ids` once their cards are resident. The view
// looks each one up (at=<id>&limit=1 on all, POOL_LIMIT at a time, RDR-14),
// shares a lookup already in flight, and never rejects: a lookup that fails
// leaves its skeleton, and the next refresh() asks again; one the server
// answered with no row is not asked again in this view (5b's SavedWindow), and
// its row stays a skeleton. `reassert`, an immediate anchor's settled position
// (render), is re-asserted after the heights changed.
async function fillSkeletons(
   my: object,
   v: LaneView,
   ids: readonly number[],
   reassert: (() => number | null) | null = null,
): Promise<void> {
   await v.fillCards(ids)
   if (my !== tok || !rowsEl) return
   const filled: HTMLElement[] = []
   for (const id of ids) {
      const c = v.card(id)
      const row = findRow(id)
      if (c === undefined || row === null || row.dataset.feed !== undefined) continue
      fillRow(row, c, v.effectiveRead(id))
      filled.push(row)
   }
   if (!filled.length) return
   pinHeights(filled)
   relabelDividers()
   if (reassert !== null) reassertAnchor(reassert)
}

// Full (re)build: clears the list, asks nav for the seed (the reader's article
// when the view holds it, else the view's landing), paints a batch from the
// seed down and — when the seed is mid-lane — a batch above it, then positions
// the seed CENTERED in the viewport (context above and below, the same
// mid-screen framing on every arrival). `anchorNow` (set when returning from
// the reader) commits that scroll immediately instead of the cold-build
// land-once below. The seed becomes the current selection (nav.select) when the
// build may claim the cursor, so the highlighted row tracks what the reader
// would open. Sets builtKey so show() can later refresh-vs-rebuild.
//
// May this REBUILD seed the shared cursor? model.cursor is one cursor for two
// surfaces, and under split the reader is on screen holding an article of its
// own: re-seeding from the list's anchor there would leave the pane highlighting
// one article while the reader shows another, and — worse — step the reader's
// arrows from the highlight rather than from what you are reading (a Show-read
// flip jumped 20 → 25; a search keystroke left the arrows dead). So a rebuild
// claims the cursor only when nothing holds it: the single-surface layout (the
// list IS the cursor there) or a split pane with no article open. Explicit
// navigation — a row tap, a picker lane pick, the arrows — still moves it.
//
// The test is "a live READER holds it", not "the cursor is set". `cursor >= 0` was
// the first cut and it is not the same thing: this module's own anchor seed sets
// the cursor at boot, so from the first paint onward the list could never re-seed
// ITSELF — pick a lane beside a resting pane and the rebuilt rows carried no
// .srr-row-current at all, the cursor still naming an article from the lane you
// had just left.
function mayClaimCursor(): boolean {
   return !isSplit() || !readerHoldsCursor()
}

// Seat the cursor on this build's seed, when the build may. Not once a landing
// moved the cursor since the build started (render() records it in builtFor):
// that landing is about to render ITS article, and a claim here would leave the
// reader showing it while the cursor — the star, the arrows, the highlight —
// named the seed. The feed comes from the seed's card; a seed with no card yet
// has no feed to select it with, and render claims it once its lookup fills it.
// True when it selected.
function claimCursor(my: object, v: LaneView, seed: number): boolean {
   if (my !== tok || nav.currentChron() !== builtFor || seed === builtFor || !mayClaimCursor()) return false
   const c = v.card(seed)
   if (c === undefined) return false
   nav.select(seed, c.f)
   return true
}

// What a built window is FOR: the view nav opens for this instance, these lane
// tokens, this Show-read mode and this lane-entry epoch (design §7.2) — the
// identity LaneView.key carries, read from the atoms that move it, so it answers
// before nav has opened the next view (it opens on the next listAnchor()). A
// mark, a page or a gen adoption moves none of them: the view is frozen for its
// lifetime (spec §5.2), and the listRows effect re-greys its rows in place.
// Read untracked: render() can run inside an effect's surface call.
function membershipKey(): string {
   return untracked(() =>
      [model.instance(), nav.filterKey(), model.unreadOnly() ? "u" : "r", model.laneEpoch()].join("\0"),
   )
}

// The listSurface effect's entry point: rebuild a window built for a membership
// that no longer holds. Returns the rebuild (the effect chains the search bar's
// re-sync and the error report onto it), or null when there is nothing to do —
// never built or invalidated (the next show() builds), already current, or a
// hidden single-surface list, which is invalidated for its return path instead:
// rebuilding a display:none list would pin zero row heights.
export function reconcile(mounted: boolean): Promise<void> | null {
   if (builtKey === null || builtKey === membershipKey()) return null
   if (!mounted) {
      invalidate()
      return null
   }
   return rerender()
}

export async function render(anchorNow = false, onInteractive?: () => void): Promise<void> {
   const my = (tok = {})
   // A rebuild over a reopened view (D136, D189) keeps
   // what is on screen: the rows there now, measured before they go.
   const place = !anchorNow && lv !== null && nav.reopenedFrom(lv) ? onScreen() : []
   teardownObserver()
   newest = oldest = -1
   exhaustedTop = exhaustedBottom = false
   loadingTop = loadingBottom = false
   pumping = false
   builtKey = membershipKey()
   builtFor = nav.currentChron()
   rowsEl = null
   lv = null
   // A rebuild lays a fresh window: the pill's count belongs to the old one.
   resetNewPill()
   dayMemo.clear() // bounded to one build's timestamps, not a whole archive walk's
   rowChrome = -1 // re-sample once per build (a zoom or font change between builds)
   unveil() // a superseded build's settle veil must not outlive it
   container.classList.remove(ANCHORING_CLASS) // nor its settle-pending mark
   container.replaceChildren()

   // An empty store reads as one in every lane, search included ("No
   // dispatches", spec §5.2: Σ feeds[].total); no view is opened for it.
   if (data.totalArticles() === 0) {
      bailEmpty(onInteractive)
      return
   }

   // The seed: nav opens the view's window when it is not open yet (its entry
   // page), then answers view.seed(cursor) for the lane as it is when the answer
   // comes — a lane replaced while the page was in flight (a search keystroke
   // aborts the previous query's request) gives way to the one that replaced it
   // (design §7.8). A newer build (tok) supersedes this one outright; any other
   // rejection is the entry page's failure, and app's error popup reports it.
   let seed: number
   try {
      seed = await nav.listAnchor()
   } catch (e) {
      if (my !== tok) return
      throw e
   }
   if (my !== tok) return
   // These rows are the view nav holds now: the membership it was opened for is
   // the build's, whatever moved during the await.
   builtKey = membershipKey()
   const v = (lv = nav.view())
   // nav answered for the view it held when the entry page landed, and this
   // continuation runs some microtasks later. An entry made in between (an
   // instance change, a Show-read flip) has replaced that view: its seed is no
   // member of the view in hand — and an empty lane's −1 meets nav's view over
   // nothing (lane.ts emptyView, key ""), since a view nav just answered for is
   // open. Painted, either would sit under a key that already reads as current,
   // so no reconcile would repair it. Build again, for the lane as it is now.
   if (seed >= 0 ? !v.isMember(seed) : v.key === "") return render(anchorNow, onInteractive)
   if (seed < 0) {
      bailEmpty(onInteractive)
      return
   }
   // The reopen's keep: the first row that was on screen and the reopened view
   // holds is the seed, put back at the offset it had. It claims no cursor: the
   // selection stays where the user left it.
   const kept = place.find((p) => v.isMember(p.id))
   if (kept !== undefined) seed = kept.id
   const keeping = kept !== undefined
   // A seed with rows above it — or an open edge above it — sits mid-lane: it
   // is centered, with the later rows above it. A seed at the very top of its
   // lane opens at the top, with nothing to land.
   const anchoredMid = v.edge(seed, "up") !== "end"

   // The seed is a specific article in every view (the landing, or the
   // reader's article; srr's "-1 = newest, leave it unselected" default went
   // with the frontier, design §6.4), so the build makes it the current
   // selection: the highlight tracks the article the reader would open.
   // Returning from the reader already holds it (no-op). A seed whose card is
   // not resident (a ★ Saved member past SAVED_CAP, or saved since the view
   // opened) is painted as a skeleton like any such row and claimed once its
   // lookup fills it (below): first paint never waits for a card lookup, which
   // has no deadline, while renderListSurface holds the list mutex until first
   // paint (D35; step-5 design §15 #10). A reopen's kept row is no selection.
   const seedCard = v.card(seed) !== undefined
   if (seedCard && !keeping) claimCursor(my, v, seed)

   // The batch below is [seed, ...below], the batch above (mid-lane only) the
   // rows nearest the seed upward; both come from the window's resident cards.
   // An edge the window says is open but holds nothing beyond yet is left to
   // the observer, which pages it in.
   const below = [seed, ...v.rows(seed, "down", BATCH - 1)]
   const above = anchoredMid ? v.rows(seed, "up", BATCH) : []
   oldest = below[below.length - 1]
   newest = above.length ? above[above.length - 1] : seed
   exhaustedBottom = v.edge(oldest, "down") === "end"
   exhaustedTop = v.edge(newest, "up") === "end"

   const ids = above.slice().reverse().concat(below) // top → bottom
   const savedSet = savedNow()
   const rows = ids.map((id) => viewRow(v, id, savedSet))
   // The immediate anchor (reader return, or a split pane's cold build beside an
   // open article — see the settle below), and a reopen's keep, which follows
   // its row the same way at the offset it had. landOnceMode is their anchored
   // complement: a FRESH anchor (boot/lane change) stays at the top during load
   // and lands ONCE, after layout settles (below): scrolling onto pre-font rows
   // and then correcting as they reflow taller is exactly the visible "bump". A
   // top seed is plain top.
   const immediate = keeping || (anchoredMid && anchorNow)
   const landOnceMode = anchoredMid && !immediate
   // A split pane built cold beside an open article (a reload of a `#pos` link)
   // takes the immediate anchor below, which scrolls onto rows whose heights are
   // still settling and follows the seed frame by frame — every one of those
   // scrolls painted is a flicker, the highlighted row swept out of the pane and
   // back. The pane is veiled (visibility:hidden: layout and measurement still
   // run, and it is not the `hidden` bail the settle loop reads) from the mount
   // until the settle commits, so it appears once, already on its row. The narrow
   // reader return keeps painting as it goes: there the list IS the page, and a
   // blank page reads worse than a settling one. A keep needs no veil: its rows
   // go back where the old ones were.
   if (immediate && !keeping && isSplit()) veil(my)
   // Every anchored mode ends in the settle below; marked from the mount, so no
   // frame shows these rows without it before the commit clears it.
   if (landOnceMode || immediate) container.classList.add(ANCHORING_CLASS)
   mountRows(rows)
   // The rows are born filled, so their strata and their real heights are laid
   // before anything is positioned (pinHeights: one forced layout).
   relabelDividers()
   pinHeights(filledRows(rows))

   // The cursor as land-once is ARMED. A normal boot never moves it again before
   // the deferred landing (the claim above already ran; a lane entry's placeholder
   // stays put), so the landing commits exactly as armed. Any reader open or
   // cursor step meanwhile moves it — and in SPLIT view the list stays visible,
   // so the container.hidden bail below never trips — leaving a landing computed
   // for the OLD anchor: it must yield to followCursor instead of overwriting it
   // (the checkpoints below compare against this). The one move it re-arms on is
   // this build's own late claim of its seed (below).
   let armedChron = nav.currentChron()
   // The anchor: where the seed settles — a keep's row back at the offset it
   // had, any other seed centered (null while its row is not mounted). Every
   // anchored position below is this one function's: the immediate anchor's
   // first scroll, the settle loop's measurement and its follow, land-once's
   // commit, the no-rAF settle and a skeleton fill's re-assert.
   const settled = (): number | null => (kept !== undefined ? keepTarget(seed, kept.off) : chronScrollTarget(seed))
   // Position the surface, then hand it over (interactive): the immediate
   // anchor at once (it re-asserts as heights settle), land-once and a top seed
   // at the top.
   const first = immediate ? settled() : 0
   if (first !== null) moveTo(first)
   // A keep moved nothing the user sees: a compensation, not a jump.
   if (!keeping) notifyScroll()
   userScrolled = false
   onInteractive?.()
   // Hold the infinite-scroll observer until the land-once scroll: at the top during
   // load its top sentinel would page newer rows in (a large lane could runaway)
   // before we've reached the seed. The centered/top paths observe right away.
   if (!landOnceMode) observe(my)

   // A ★ Saved row whose card is not resident (past SAVED_CAP, or saved since
   // the view opened) was born a skeleton: look the cards up now, the rows
   // nearest the seed first, and fill them in place before the settle measures.
   const missing = ids.filter((id) => v.card(id) === undefined)
   if (missing.length) {
      const at = ids.indexOf(seed)
      missing.sort((a, b) => Math.abs(ids.indexOf(a) - at) - Math.abs(ids.indexOf(b) - at))
      await fillSkeletons(my, v, missing, immediate ? settled : null)
      if (my !== tok) return
      // The seed's own card arrived: claim it now, on the claim's own rules (no
      // landing since the build started, nothing holding the cursor). The
      // highlight follows at once, and land-once re-arms on it: the cursor moved
      // by this build's hand, not a landing's.
      if (!seedCard && claimCursor(my, v, seed)) {
         refresh()
         armedChron = nav.currentChron()
      }
   }

   // Both anchored modes finish by CONVERGING THE MEASUREMENT over frames:
   // content-visibility rows paint taller and web fonts reflow AFTER the mount,
   // and an off-screen row reports the size the browser last REMEMBERED for it
   // (contain-intrinsic-size: auto) until the next rendering update — so a
   // centring measured in the mount's own task lands short, by hundreds of pixels
   // when the rows above are tall. Each frame re-pins every row's current true
   // height (so even off-screen rows reserve their real size) and computes where
   // the seed centres; once that target has held for two frames the layout has
   // settled. Bounded so a never-settling layout can't spin; abandoned if the
   // user scrolls first. No requestAnimationFrame (jsdom) → settle synchronously.
   //
   // - Land-once (a fresh anchor: boot/lane change) measures WITHOUT moving and
   //   scrolls a single time at the end: scrolling onto still-growing rows and
   //   then correcting is exactly the visible "bump". Only then does the observer
   //   start.
   // - The immediate anchor (anchorNow: returning from the reader, and a split
   //   view's cold build beside an open article) is already on screen, so it
   //   FOLLOWS the target each frame it moves, keeping the row in view.
   // Anything else (a top seed) has nothing to land: the observer is already
   // live (started above), so the first viewport scan is the whole of render's
   // tail.
   if (!landOnceMode && !immediate) {
      scheduleScan()
      return
   }
   const commit = (): void => {
      unveil()
      container.classList.remove(ANCHORING_CLASS)
      if (!landOnceMode) {
         scheduleScan() // landed: the viewport shows the build now
         return // the immediate anchor followed as it went; its observer is live
      }
      // The list and the reader share the window scroll. This scroll is DEFERRED
      // (fonts.ready + a settle loop), so a row opened meanwhile — layout.ts's effect
      // sets container.hidden (el.listView.hidden) once focus moves to the reader —
      // makes the reader the visible surface before we land. Centering the list's seed row now
      // would yank the article view off the top it just scrolled to. Skip the
      // scroll when we're no longer the visible surface; still start the observer
      // so infinite scroll is live when the list returns (its offscreen guard
      // no-ops paging while hidden). A moved cursor (armedChron) bails the same
      // way: split view keeps the list visible, so it is the only tell there.
      if (!container.hidden && !userScrolled && nav.currentChron() === armedChron) {
         const y = settled()
         if (y !== null) moveTo(y)
         notifyScroll()
         userScrolled = false
      }
      observe(my)
      scheduleScan() // landed: the scan's frame runs after the scroll above
   }
   if (typeof requestAnimationFrame === "function") {
      let lastTarget = -1
      let stable = 0
      let tries = 0
      const tick = (): void => {
         if (my !== tok) return
         // Stop the settle loop early once the reader has opened over us, or the
         // cursor has moved off the armed anchor (commit then skips the scroll
         // but still starts the observer).
         if (container.hidden || userScrolled || !rowsEl || nav.currentChron() !== armedChron) return commit()
         pinHeights(filledRows(allRows())) // re-measure true (post-paint/post-font) heights
         const to = settled() ?? -1
         if (to === lastTarget) stable++
         else {
            stable = 0
            lastTarget = to
            if (immediate && to >= 0) moveTo(to)
         }
         if (stable >= 2 || tries++ > 20) return commit()
         requestAnimationFrame(tick)
      }
      const fontsReady = document.fonts?.ready ?? Promise.resolve()
      void fontsReady.then(() => requestAnimationFrame(tick))
   } else {
      pinHeights(filledRows(allRows()))
      if (immediate) reassertAnchor(settled)
      commit()
   }
}

// Drop the built-window claim so the NEXT show() takes the rebuild path even
// under an unchanged membership key. For a list hidden behind the reader whose
// rows no longer fit (a breakpoint crossing re-lays the pane) — rebuilding the
// display:none list immediately would pin zero row heights, so invalidate now,
// rebuild on return.
export function invalidate(): void {
   builtKey = null
   // Also drop the live observer and the arrivals pill NOW, not at the next
   // render: a split→narrow crossing in the reader view re-routes without
   // rendering the list, so the pane-rooted IntersectionObserver and a count
   // that belongs to the old layout would otherwise outlive it until the list is
   // next shown. Strictly cleaner for every caller — the rebuild this claims
   // recreates both anyway.
   teardownObserver()
   resetNewPill()
}

// Re-show an already-built list (same lane). When the reader's article is
// already a rendered row — the common return path: you stepped a few articles
// within the loaded window — re-anchor by scrolling to it (centered, like every
// list anchor), with NO request and NO rebuild. A lane change, or an article
// outside the rendered rows (you jumped, or navigated past them), falls through
// to a rebuild. `anchorNow` (returning from the reader) only matters on that
// rebuild path: it makes render() commit the centered anchor immediately
// instead of land-once.
// The fast path re-derives nothing itself: the listRows effect refreshes a list
// whose flags, saved set or cursor moved, when this command's rendering hold
// ends. The one exception is geometry: in ★ Saved that refresh DROPS rows
// un-saved from the reader, and a dropped row above the anchor would shift it
// by its height after the centring scroll — so those rows go first.
export async function show(anchorNow = false, onInteractive?: () => void): Promise<void> {
   const pos = nav.currentChron()
   if (builtKey === membershipKey() && rowsEl && pos >= 0 && findRow(pos)) {
      if (savedView()) dropUnsavedRows(savedNow())
      scrollChronToView(pos)
      notifyScroll()
      onInteractive?.() // reuse path is already interactive
      return
   }
   await render(anchorNow, onInteractive)
}

// Split view: after a reader-pane step, bring the list along — re-derive the
// row highlight and nudge the cursor row into the pane's live band without
// re-centering on every keypress. A cursor that stepped outside the rendered
// rows falls back to show(true)'s rebuild (whose fast path is exactly this
// scroll when the row exists). Returns that rebuild (its failure already
// reported through onError), or null when none started — a pane built here
// still owes the search bar its sync, which the caller chains.
export function followCursor(): Promise<void> | null {
   const id = nav.currentChron()
   // A lane change that leaves no cursor (an empty lane lands nowhere) is still
   // a lane change. Picking such a lane (or cycling to one with W/S) from the
   // READER surface got here with nothing to follow and returned — leaving the
   // pane on the PREVIOUS lane's rows while the lane capsule and the hash
   // both named the new one. Below the breakpoint that staleness is invisible
   // and self-correcting (the list is display:none and rebuilds on return);
   // under split the pane is on screen, and "it re-derives on its next open" is
   // a promise about a surface that never closes. There is no row to anchor, so
   // rebuild unanchored rather than early-returning.
   if (id < 0) {
      return builtKey !== membershipKey() ? show(true).catch(onError) : null
   }
   // The same freshness gate show() applies, and for the same reason: a window
   // built for another lane — or invalidated (builtKey === null) — must
   // REBUILD, never merely be scrolled. Without this an invalidate() that is
   // NOT followed by a render lands here on the fast path over a stale row set
   // whose observer invalidate() just tore down, leaving the pane on screen with
   // infinite scroll permanently dead. The breakpoint crossing is exactly that
   // sequence: relayoutPane invalidates, then calls this directly.
   // A rebuild for this very membership and cursor is already in flight —
   // render() clears the rows synchronously and anchors on the cursor itself —
   // typically the listSurface effect's, in this same flush. A second show()
   // would only supersede it.
   if (!rowsEl && builtKey === membershipKey() && builtFor === id) return null
   const row = builtKey === membershipKey() ? findRow(id) : null
   if (!row) {
      // Report a failed rebuild instead of swallowing it. Under split this
      // fallback IS the pane's only build path for a reader-side step, so a
      // failed page left a permanently blank pane with no message and no
      // retry — the one place a silent catch costs a whole surface. onError is
      // the same seam a scroll-paging failure uses (app.ts: the popup, whose
      // retry re-renders the list).
      return show(true).catch(onError)
   }
   refresh()
   scrollRowIntoView(row)
   return null
}

// Re-derive read/unread weight + saved stars + the current-article highlight
// from live state (you may have read or saved some in the reader), and in the
// Saved view drop rows un-saved elsewhere. Does NOT move scroll — show() owns
// re-anchoring. The read weight is the build's view's effective flag: a mark
// the overlay holds greys its row here, and the row STAYS (spec §5.2: marks
// never reload the view; only an explicit entry collapses an unread-only list).
// It is also where a skeleton whose card lookup failed is asked for again: the
// listRows effect runs it on every state, page and mark.
export function refresh(): void {
   if (!rowsEl) return
   const v = lv
   const savedSet = savedNow()
   const current = nav.currentChron()
   allRows().forEach((a) => {
      const id = Number(a.dataset.chron)
      // A skeleton has no card, hence no flag, to show yet.
      if (v !== null && a.dataset.feed !== undefined) paintRead(a, v.effectiveRead(id))
      a.classList.toggle("srr-row-current", id === current)
      const saved = savedSet.has(id)
      a.classList.toggle("srr-row-saved", saved)
      // rowEl builds every row as `a.append(body, tools)` with the star the
      // column's first child — an O(1) read where the descendant query ran ~90
      // times per refresh(), and refresh() runs on every reader-pane step under split.
      a.lastElementChild?.firstElementChild?.setAttribute("aria-pressed", String(saved))
   })
   if (savedView()) dropUnsavedRows(savedSet)
   syncRovingTab() // the live current highlight (or a saved-view removal) may have moved the cursor
   scheduleScan() // the arrivals above the viewport follow the same marks and pages
   if (rowsEl === null || v === null) return
   const skeletons = [...rowsEl.querySelectorAll<HTMLElement>("a.srr-row-skeleton")].map((a) => Number(a.dataset.chron))
   if (skeletons.length) void fillSkeletons(tok, v, skeletons)
}

// In the Saved view, an article un-saved from the reader is gone from the feed —
// drop its row on the way back. Its own step because show()'s fast path must run
// it BEFORE centring the anchor (a removal above the anchor moves it).
function dropUnsavedRows(savedSet: ReadonlySet<number>): void {
   if (!rowsEl) return
   let removedAny = false
   allRows().forEach((a) => {
      if (savedSet.has(Number(a.dataset.chron))) return
      a.remove()
      removedAny = true
   })
   if (!removedAny) return
   syncEdges() // page on from the rows that remain, not from a removed one
   relabelDividers() // drop any day divider orphaned by the removed rows (#11)
   if (rowsEl && !rowsEl.querySelector("a.srr-row")) showEmptyState() // (#1)
}

// Force a rebuild regardless of builtKey: the same view repainted from the
// cards it holds (its membership key is unchanged, so show() would only scroll).
export function rerender(): Promise<void> {
   builtKey = null
   return render()
}

// After an adopted state brought new articles (a gen adoption): reopen the top
// of the list WITHOUT rebuilding or moving the viewport (the fully-silent
// contract). nav.onStoreRefreshed has already started the view's pageNewer —
// an after= page from the window's top range, or ★ Saved's refetch rule
// (design §3.3, §6.3) — which never reloads the view. Asking again shares that
// request, or pages after what it brought; either way the window answers
// whether anything now lies above the top row. When something does, the top
// reopens — its terminus comes off with the first batch, inside the prepend's
// compensation bracket (fetchNewer) — and the top sentinel resumes paging —
// parked at the very top the reopened runway pages in immediately (the prepend
// compensation pins the rows on screen, and the new ones take the terminus's
// place above them); away from the top it pages in
// when the sentinel next enters its rootMargin. When nothing does, the terminus
// stays (no flicker). An empty state (fresh store, all-caught-up, no rows)
// rebuilds instead: there is nothing on screen to disturb.
//
// A lane's reopen (D136; D189) is the exception to "already started":
// the state that moved cgen or tgen started no newer page, but a reopen, whose rebuild
// (listSurface, over the reopened view) discards the rows and the view these
// came from. So while one is out over the built view (nav.reopenPending, a
// newer state's included) the growth waits instead of paging that view newer
// or rebuilding it; once the reopen replaced it there is nothing left to do.
// One that fails keeps the view, and the growth goes on over it as it would
// have, its newer page shared with the one nav starts for the view then.
export async function onStoreGrown(): Promise<void> {
   if (growing) return
   growing = true
   try {
      const built = lv
      if (built !== null) {
         for (let p = nav.reopenPending(built); p !== null; p = nav.reopenPending(built)) await p
         if (lv !== built || nav.reopenedFrom(built)) return
      }
      if (!rowsEl || !rowsEl.querySelector("a.srr-row")) {
         // A view that was empty at entry gains its first cards through that same
         // pageNewer (an at=oldest page, design 5b-h): wait for it, so the
         // rebuild seeds from them instead of finding the view still empty.
         if (lv !== null) await lv.pageNewer().catch(() => 0)
         await rerender()
         return
      }
      refresh() // re-derive row state; cheap, covers flags the new state moved
      // refresh() can collapse a now-empty Saved view to its empty state
      // (showEmptyState nulls rowsEl) — nothing left to reopen.
      if (!rowsEl || lv === null) return
      if (!exhaustedTop || newest < 0) return
      const my = tok
      const v = lv
      await v.pageNewer().catch(() => 0)
      // Superseded by a rebuild, or nothing above the top row for this lane.
      if (my !== tok || !rowsEl || v.edge(newest, "up") === "end") return
      // Reopened; the terminus stays on screen until the batch that replaces it
      // takes it off inside its own bracket (fetchNewer). Taken off here, at
      // scroll 0 nothing above the viewport could absorb its height, so every
      // row moved up by it — and the prepend then re-added it, compensated.
      exhaustedTop = false
      // Kick the observer: IntersectionObserver only fires on intersection
      // CHANGES, and at the parked-at-scroll-0 position the top sentinel is
      // ALREADY intersecting — reopening the top doesn't change that, and
      // from scroll 0 there is no upward scroll left to create a re-entry edge.
      // Re-observing re-delivers the sentinel's CURRENT intersection state, so
      // the reopened runway pages in through the normal fetchNewer path.
      if (observer) {
         observer.unobserve(topSentinel)
         observer.observe(topSentinel)
      }
      // …and then page the first batch OURSELVES, because "parked at scroll 0"
      // is only one of the two resting positions. A list is anchored CENTERED on
      // the article being read, and re-delivering the sentinel's state is worth
      // nothing when that state is "a viewport and a half above the top edge",
      // outside ROOT_MARGIN: the arrivals never paged in and the pill that
      // exists to announce them never painted — measured under split (store
      // 31 → 34 while reading, pane stuck at 31 rows, no pill) where a centered
      // list is the NORMAL resting position, not an edge case. fetchNewer keeps
      // this exactly as silent as the observer path: same freshness token, same
      // loadingTop guard (so the kick above and this call cannot both prepend
      // the same batch), and its viewport-anchored scroll compensation means
      // nothing the user is looking at moves. The pill needs nothing from here:
      // it counts from the window, which holds these arrivals now (the page
      // bumped windowRev, and the listRows effect's refresh() rescans).
      await fetchNewer(my)
   } finally {
      growing = false
   }
}

function findRow(id: number): HTMLElement | null {
   return rowsEl ? rowsEl.querySelector<HTMLElement>(`a.srr-row[data-chron="${id}"]`) : null
}

// Every row of the list, document order; none without a mounted rows container.
function allRows(): HTMLElement[] {
   return rowsEl ? [...rowsEl.querySelectorAll<HTMLElement>("a.srr-row")] : []
}

// Scroll the row for `id` into view: its vertical midpoint lands at the
// center of the area below the sticky search bar — keep the anchored article in
// the middle, with context above and below, on every list arrival (reader
// return, lane change, boot). sc.to clamps to [0, maxScroll], so an
// anchor near the top or bottom of the lane lands as close to centered as the
// content allows. A no-op if the row isn't rendered (e.g. saved view dropped it
// on return) — the caller then keeps the current scroll.
function scrollChronToView(id: number): void {
   const target = chronScrollTarget(id)
   if (target !== null) moveTo(target)
}

// The clamped scrollY that would center `id`'s row — the pure computation
// behind scrollChronToView, also used by the land-once loop to detect when the
// target has stopped moving (layout settled) BEFORE committing a single scroll.
// null if the row isn't rendered. Centering parks the row mid-band, away from
// the sticky day divider, reserving only the bar (topInset stays the
// top-alignment inset for scrollRowIntoView / the cursor seed).
function chronScrollTarget(id: number): number | null {
   const row = findRow(id)
   if (!row) return null
   const rect = row.getBoundingClientRect()
   const top = sc.absTop(rect.top)
   return Math.max(0, top + rect.height / 2 - (sc.viewportH() + stickyOffset()) / 2)
}

// The scroll position that puts `id`'s row `off` below the top of the scrolled
// box (a reopen's keep); null if the row isn't rendered.
function keepTarget(id: number, off: number): number | null {
   const row = findRow(id)
   if (!row) return null
   return Math.max(0, sc.absTop(row.getBoundingClientRect().top) - off)
}

// The rows on screen, top first, each with its offset from the top of the
// scrolled box: what a lane's reopen keeps in place (D136, D189).
// None while the list is hidden, or has no layout (jsdom).
function onScreen(): Array<{ id: number; off: number }> {
   const out: Array<{ id: number; off: number }> = []
   if (!rowsEl || container.hidden) return out
   const top = topInset()
   for (const r of allRows()) {
      const rect = r.getBoundingClientRect()
      const off = sc.absTop(rect.top) - sc.y()
      if (off + rect.height <= top + 1) continue // above the live band
      if (off >= sc.viewportH()) break
      out.push({ id: Number(r.dataset.chron), off })
   }
   return out
}

// nav's reopen anchor (nav.setListTop): the top visible row while the list
// holds the reader's position, else −1 — a live reader holds the cursor, the
// list is hidden or empty, or a build is still landing its rows.
function topRow(): number {
   if (readerHoldsCursor() || container.classList.contains(ANCHORING_CLASS)) return -1
   return onScreen()[0]?.id ?? -1
}

function stickyOffset(): number {
   const bar = document.querySelector<HTMLElement>(".srr-searchbar")
   return bar && bar.getClientRects().length > 0 ? bar.offsetHeight : 0
}

// The day-strata dividers are sticky at the top of the list viewport
// (position:sticky; top:0), so a row aligned to just the sticky search bar would
// land hidden beneath the divider parked there. Any top-alignment must reserve a
// divider's height on top of stickyOffset. 0 in ★ Saved (dividers suppressed,
// none in the DOM) and before the first render — uniform height, so the first one
// stands in for whichever is currently stuck.
function dividerInset(): number {
   const d = rowsEl?.querySelector<HTMLElement>(".srr-day-divider")
   return d ? d.offsetHeight : 0
}

// Top of the live band: below the sticky search bar AND the day divider parked at
// top:0. The single inset every top-alignment measures against (scrollRowIntoView,
// the cursor seed in firstVisibleRow), so they all clear the same chrome.
function topInset(): number {
   return stickyOffset() + dividerInset()
}

// Paint the next batch below the bottom row and append it, from the window's
// resident cards — paging the window first only when the painted rows have
// reached the edge of what it holds (nextBatch). Guarded against re-entry;
// bails on a stale token without touching the DOM.
async function fetchOlder(my: object): Promise<void> {
   const v = lv
   if (my !== tok || exhaustedBottom || loadingBottom || !rowsEl || v === null) return
   loadingBottom = true
   try {
      const ids = await nextBatch(my, v, oldest, "down")
      if (my !== tok || !rowsEl) return
      if (ids === null) {
         exhaustedBottom = true
         return
      }
      // A page that brought nothing here yet: the next scroll (or pump round)
      // asks again rather than calling it the end.
      if (!ids.length) return
      // ★ Saved: cards not resident yet are looked up before the rows are drawn,
      // so a page-in is born filled like every other (no request otherwise). A
      // lookup that failed draws its row a skeleton, which refresh() asks again for.
      await v.fillCards(ids)
      if (my !== tok || !rowsEl) return
      // Read AFTER the awaits: a mark or a save that landed meanwhile is in the
      // flags and the set read here, and this page must not undo it.
      const savedSet = savedNow()
      oldest = ids[ids.length - 1]
      if (v.edge(oldest, "down") === "end") exhaustedBottom = true
      const frag = document.createDocumentFragment()
      const older: HTMLElement[] = []
      for (const id of ids) {
         const row = viewRow(v, id, savedSet)
         older.push(row)
         frag.appendChild(row)
      }
      rowsEl.appendChild(frag)
      relabelDividers()
      pinHeights(filledRows(older)) // keep the every-row-pinned invariant (see pinHeights)
      trimWindow("top") // paged down: recycle the far end above
   } finally {
      if (my === tok) {
         loadingBottom = false
         syncBottomTerminus() // append the terminus the moment the bottom is the lane's end
      }
   }
}

// Paint the next batch above the top row and PREPEND it, compensating window
// scroll so the viewport stays put (the content above the fold shifts down by
// the new rows' height). overflow-anchor:none on the list (see styles.css) keeps
// the browser from also adjusting — manual compensation is the sole adjuster, so
// it behaves the same on engines with and without scroll anchoring (Safari has
// none).
async function fetchNewer(my: object, retry = true): Promise<void> {
   const v = lv
   if (my !== tok || exhaustedTop || loadingTop || newest === -1 || !rowsEl || v === null) return
   loadingTop = true
   let empty = false
   try {
      const ids = await nextBatch(my, v, newest, "up") // nearest first: the rows just above
      if (my !== tok || !rowsEl) return
      if (ids === null) {
         exhaustedTop = true
         return
      }
      if (!ids.length) {
         empty = true
         return
      }
      await v.fillCards(ids)
      if (my !== tok || !rowsEl) return
      const savedSet = savedNow() // after the awaits, as in fetchOlder
      newest = ids[ids.length - 1]
      if (v.edge(newest, "up") === "end") exhaustedTop = true
      const frag = document.createDocumentFragment()
      // ids run nearest first (upward); prepend top-down so the block reads in
      // display order.
      const fresh: HTMLElement[] = []
      for (let k = ids.length - 1; k >= 0; k--) {
         const row = viewRow(v, ids[k], savedSet)
         fresh.push(row)
         frag.appendChild(row)
      }
      // Pick the compensation anchor — the first row reaching into the viewport
      // (bottom past the top edge) — BEFORE the insert (compensateAround's
      // bracket). Rows are never removed here, so the anchor survives the
      // mutation. Pinning the prepended rows to their real height inside the
      // bracket keeps their reserved space exact: the anchor measurement then
      // reflects the true inserted height, AND the rows never correct when
      // scrolled up into later.
      const host = rowsEl
      const rows = allRows()
      const anchor = rows.find((r) => r.getBoundingClientRect().bottom > 0) ?? rows[0] ?? null
      compensateAround(anchor, () => {
         // A terminus still on top is the one onStoreGrown's reopen left there: it
         // comes off with the rows that replace it, and goes back on top when
         // this batch reached the lane's end, so the bracket compensates only
         // the net shift.
         host.querySelector(".srr-wire-top")?.remove()
         host.insertBefore(frag, host.firstChild)
         relabelDividers()
         pinHeights(filledRows(fresh))
         syncTopTerminus()
      })
      // The compensation above is exactly what keeps these rows out of sight.
      // The pill already counts the unread among them: the window's count follows
      // what the window holds (a page it absorbs reaches refresh() through the
      // listRows effect), never what the list has painted.
      trimWindow("bottom") // paged up: recycle the far end below
   } finally {
      if (my === tok) {
         loadingTop = false
         // Prepend the terminus the moment the top is the lane's end. Never
         // take one off here: a stale one (onStoreGrown's reopen) leaves only
         // inside the prepend's bracket above, and a batch that came back
         // empty leaves it for the next one — off on its own at scroll 0, its
         // height would move every row on screen.
         if (exhaustedTop) syncTopTerminus(true)
         // …and nothing else asks again for that next one: at scroll 0 the top
         // sentinel never re-enters the viewport, and onStoreGrown returns on
         // an open top. So the batch that came back empty asks once more (the
         // retry does not: one shared, stale page is what an empty batch means,
         // design 5b-b, and the retry's own page settles the edge).
         else if (empty && retry && rowsEl?.querySelector(".srr-wire-top"))
            setTimeout(() => void fetchNewer(my, false).catch((err) => reportPageError(my, err)), 0)
      }
   }
}

// Public for the IntersectionObserver and tests: page one batch in either
// direction under the current freshness token. loadMore keeps its name (older
// paging) for back-compat; loadNewer pages upward.
export function loadMore(): Promise<void> {
   return fetchOlder(tok)
}
export function loadNewer(): Promise<void> {
   return fetchNewer(tok)
}

// Token-guarded paging-error sink: a fetchOlder/fetchNewer rejection from the
// fire-and-forget IO paths below surfaces through app's error popup — but only
// while still current, so a superseded render's late failure stays silent.
function reportPageError(my: object, e: unknown): void {
   if (my === tok) onError(e)
}

function observe(my: object): void {
   if (typeof IntersectionObserver === "undefined") return // jsdom: no layout/IO
   observer = new IntersectionObserver(
      (entries) => {
         if (my !== tok) return
         for (const e of entries) {
            if (!e.isIntersecting) continue
            if (e.target === topSentinel) fetchNewer(my).catch((err) => reportPageError(my, err))
            else pump(my).catch((err) => reportPageError(my, err))
         }
      },
      { rootMargin: ROOT_MARGIN, root: sc.root() },
   )
   observer.observe(topSentinel)
   observer.observe(bottomSentinel)
   // The batch below the anchor may not fill the viewport (tall screen / sparse
   // lane); pump until the bottom sentinel sits below the fold or the lane is
   // exhausted. The side above needs no initial pump — it's off-screen until the
   // user scrolls up, where the observer pages it in.
   pump(my).catch((err) => reportPageError(my, err))
}

async function pump(my: object): Promise<void> {
   if (pumping) return
   pumping = true
   try {
      while (my === tok && !exhaustedBottom && rowsEl) {
         // Offscreen guard. pump exists to FILL A VIEWPORT — with no viewport it
         // must not run. A hidden list (display:none behind the reader, via
         // el.listView.hidden = true) has no layout box, so getClientRects() is
         // empty and getBoundingClientRect() below returns all-zeros — making the
         // below-the-fold break (rect.top > …) never fire. pump would then page to
         // EXHAUSTION, requesting the whole lane page by page. A rebuild while
         // the list is hidden (a Show-read flip from the reader) is exactly that
         // case. Bailing loses nothing — the IntersectionObserver re-pumps when
         // the list is shown and the sentinel intersects.
         if (!bottomSentinel.getClientRects().length) break
         const rect = bottomSentinel.getBoundingClientRect()
         if (rect.top > sc.viewportH() + 800) break
         const before = rowsEl.childElementCount
         await fetchOlder(my)
         // No progress and not exhausted (a page that brought nothing yet) — stop
         // to avoid a busy spin; the next scroll/observer tick will retry.
         if (rowsEl && rowsEl.childElementCount === before && !exhaustedBottom) break
      }
   } finally {
      pumping = false
   }
}

function teardownObserver(): void {
   observer?.disconnect()
   observer = null
}

// ── Keyboard selection cursor ────────────────────────────────────────────────
// The list is a window over the SAME view the reader steps through, so its rows
// top→bottom are the view's display order. A/← select the row below and D/→ the
// row above — in an ordered lane the OLDER and the NEWER neighbour, mirroring
// the reader's left()/right() so the same key reaches the same article on either
// surface. The selected row carries .srr-row-current (the reader's highlight)
// and nav.select() tracks it in model.cursor, so opening it (tap) or
// re-anchoring the list later stays consistent. The neighbor is just the
// adjacent row, and the infinite list pages one batch when the neighbor isn't
// painted yet. Returns the now-selected id, or -1 when there's nowhere to move.
export async function moveSelection(dir: "older" | "newer"): Promise<number> {
   if (!rowsEl) return -1
   const my = tok
   const cur = rowsEl.querySelector<HTMLElement>("a.srr-row.srr-row-current")
   if (!cur) {
      // No cursor yet (the reader's article isn't a rendered row, or a live
      // reader kept the cursor under split): the first key just drops the
      // cursor on the topmost row in view, no step.
      const start = firstVisibleRow()
      if (!start) return -1
      selectRow(start)
      return Number(start.dataset.chron)
   }
   let target = rowSibling(cur, dir)
   if (!target) {
      // At the painted edge — page one batch that way (append below / prepend
      // above), then retry the sibling once. A stale token or an in-flight load
      // leaves target null and the keypress no-ops; the next press retries.
      await (dir === "older" ? fetchOlder(my) : fetchNewer(my))
      if (my !== tok || !rowsEl) return -1
      target = rowSibling(cur, dir)
   }
   if (!target) {
      // Still no neighbor. When the lane is genuinely exhausted that way we're at
      // the end/beginning of the list — bump the current row to make the boundary
      // clear. (A null target while NOT exhausted is a transient in-flight page;
      // no cue, since the next press will advance once it lands.)
      if (dir === "older" ? exhaustedBottom : exhaustedTop) bumpEdge(cur, dir)
      return -1
   }
   selectRow(target)
   return Number(target.dataset.chron)
}

// Nudge the current row toward the edge it can't pass and let it spring back — a
// localized "rubber-band" so a key press at the start/end of the list reads as a
// boundary, not a dropped input. Direction-aware (down at the bottom end, up at
// the top); the animation self-clears, and a remove+reflow restarts it on a
// rapid repeat. Honors prefers-reduced-motion via the CSS (animation: none).
function bumpEdge(row: HTMLElement, dir: "older" | "newer"): void {
   // Clear the OTHER direction's bump first; restartAnimation only knows its own.
   row.classList.remove(dir === "older" ? "srr-row-bump-up" : "srr-row-bump-down")
   restartAnimation(row, dir === "older" ? "srr-row-bump-down" : "srr-row-bump-up", 220) // > the 0.2s animation
}

// The adjacent row in `dir` (older = below / next sibling, newer = above /
// previous sibling), or null at the painted edge. Skips day-strata dividers,
// which sit between rows inside rowsEl.
function rowSibling(row: HTMLElement, dir: "older" | "newer"): HTMLElement | null {
   let sib = (dir === "older" ? row.nextElementSibling : row.previousElementSibling) as HTMLElement | null
   while (sib && !sib.classList.contains("srr-row")) {
      sib = (dir === "older" ? sib.nextElementSibling : sib.previousElementSibling) as HTMLElement | null
   }
   return sib
}

// Roving tabindex: keep exactly ONE row in the Tab order — the selected
// (.srr-row-current) row, or the first row when nothing is selected yet — so Tab
// lands on the cursor and then leaves the list, rather than stepping through every
// article. A/←·D/→ (moveSelection) move the cursor between rows; .focus() still
// works on the off-tab-order rows since tabindex -1 is programmatically focusable.
let lastTabbable: HTMLElement | null = null
function syncRovingTab(): void {
   if (!rowsEl) return
   const tabbable =
      rowsEl.querySelector<HTMLElement>("a.srr-row.srr-row-current") ?? rowsEl.querySelector<HTMLElement>("a.srr-row")
   if (tabbable === lastTabbable) return
   // Flip only the two affected rows — every row is born tabIndex -1 (rowEl),
   // so the previous tabbable is the one stray to clear. A rebuild replaces
   // the rows wholesale; the disconnected old ref is simply dropped (no reset
   // hook needed in every rebuild path).
   if (lastTabbable?.isConnected) lastTabbable.tabIndex = -1
   if (tabbable) tabbable.tabIndex = 0
   lastTabbable = tabbable
}

// Make `row` the cursor: move the highlight, sync model.cursor (so the selection IS
// the reader's "current article"), and scroll it into view. A jump, as render's
// positioning is: past moveTo's rebase, notifyScroll restores the controls
// (ScrollSync).
function selectRow(row: HTMLElement): void {
   if (!rowsEl) return
   rowsEl.querySelector(".srr-row-current")?.classList.remove("srr-row-current")
   row.classList.add("srr-row-current")
   syncRovingTab() // the cursor moved — it is now the one tabbable row
   // Move DOM focus to the row anchor so the keyboard selection is announced to
   // screen readers and the focus ring tracks the cursor; preventScroll leaves
   // positioning to scrollRowIntoView below (the visual highlight alone never
   // moves focus, so the cursor was invisible to assistive tech).
   row.focus({ preventScroll: true })
   const id = Number(row.dataset.chron)
   if (row.dataset.feed !== undefined) {
      nav.select(id, Number(row.dataset.feed))
   } else {
      // A ★ Saved row whose card is still being looked up has no feed yet —
      // Number(undefined) = NaN would poison the cursor's feed. Select it once
      // its card is resident, and only if the row is still the live cursor then:
      // refresh() can move the highlight meanwhile. A lookup that finds nothing
      // leaves the cursor where it was (fillCards never rejects).
      const v = lv
      if (v !== null)
         void v.fillCards([id]).then(() => {
            const c = v.card(id)
            if (c !== undefined && row.isConnected && row.classList.contains("srr-row-current")) nav.select(id, c.f)
         })
   }
   scrollRowIntoView(row)
   notifyScroll()
}

// The topmost row at least partly below the top chrome (sticky search bar + day
// divider) — where the cursor lands when none is set yet, so it appears where
// you're looking rather than at a fixed end, and clear of the divider like every
// scrolled-to row. Falls back to the last (bottom) row when geometry is
// unavailable (jsdom reports zero rects).
function firstVisibleRow(): HTMLElement | null {
   if (!rowsEl) return null
   const top = topInset()
   const rows = allRows()
   for (const r of rows) if (r.getBoundingClientRect().bottom > top + 1) return r
   return (rows[rows.length - 1] as HTMLElement | undefined) ?? null
}

// True when a same-day row sits directly above `row` (its previous sibling is a
// row, not the day divider) and is clipped by the pinned divider — straddling the
// divider's bottom edge at `inset`. Its empty lower edge would otherwise show as a
// gap above the selection, so scrollRowIntoView snaps flush past it. First-of-day
// rows (previous sibling IS the divider) have no same-day neighbour → false.
function clippedAbove(row: HTMLElement, inset: number): boolean {
   const prev = row.previousElementSibling as HTMLElement | null
   if (!prev || !prev.classList.contains("srr-row")) return false
   const r = prev.getBoundingClientRect()
   return r.top < inset && r.bottom > inset
}

// Bring the selected row fully into the live band — below the sticky search bar +
// day divider (top) and ABOVE the floating controls at the bottom of the
// viewport — but only when it isn't already there (a keyboard step shouldn't
// recenter on every press, unlike the return-from-reader centering). Without
// the bottom inset a row stepped downward parks flush against the viewport
// bottom, under the capsules (which selectRow's notifyScroll always restores
// full size). sc.to clamps to [0, maxScroll].
//
// Both ends land the row FLUSH against the chrome (no inner margin): the row's own
// padding already separates its text from the divider/capsules, and a top margin
// would reveal a clipped same-day row above (clippedAbove) as a gap. The
// clippedAbove probe is short-circuited — only measured when the row isn't already
// behind the top inset.
function scrollRowIntoView(row: HTMLElement): void {
   const rect = row.getBoundingClientRect()
   const top = topInset()
   const bottom = sc.viewportH() - controlsInset()
   const margin = 8 // snap tolerance: how close to the chrome before re-aligning flush
   if (rect.top < top + margin || clippedAbove(row, top)) moveTo(Math.max(0, sc.y() + rect.top - top))
   else if (rect.bottom > bottom - margin) moveTo(sc.y() + rect.bottom - bottom)
}

// The height the floating controls (D97) take OVER THE LIST: from their top
// edge to the viewport's bottom. In split the list's own segment
// (.srr-tb-pane) is a fixed row over the pane and has a box to measure; on the
// phone both segments are display:contents (no box, a zero rect) and the
// capsules sit in the bottom layer itself (.srr-toolbar), whose top edge is
// theirs — the layer carries no top padding, only the bottom one that holds
// env(safe-area-inset-bottom), so the measurement already includes the inset.
// Measured, not derived from tokens.css's --controls-h, because the capsules
// are what the row must clear. A rect with no height — jsdom, or no controls
// at all — reserves nothing. The compact state does not move the edge: the
// rows keep a 44px item (the Read pill, Next) and the split segments a 44px
// min-height, and selectRow restores them right after this anyway.
function controlsInset(): number {
   const seg = document.querySelector<HTMLElement>(".srr-tb-pane")
   const segRect = seg?.getBoundingClientRect()
   const r =
      segRect && segRect.height > 0
         ? segRect
         : document.querySelector<HTMLElement>(".srr-toolbar")?.getBoundingClientRect()
   if (!r || r.height <= 0) return 0
   return Math.max(0, window.innerHeight - r.top)
}

// ── test seams (jsdom drives module-private DOM state) ───────────────────────
export function __setRowsForTest(rows: HTMLElement | null): void {
   rowsEl = rows
}
export function __relabelDividersForTest(): void {
   relabelDividers()
}
