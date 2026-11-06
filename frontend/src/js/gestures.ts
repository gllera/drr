// What setupGestures needs from the app. The reader's touch prev/next is NOT
// here any more: a one-finger horizontal drag on the reader is the PAGER's (the
// spec registered through setPager below — a tracked drag that decides its own
// commit and calls back through app.ts's guarded step). The only reader action
// this interface still carries is the two-finger filter cycle. (The toolbar
// element it used to carry went with the bar's slide: the floating controls'
// shrink is two body classes, see "Scroll-driven compaction" below.)
export interface GestureDeps {
   // Two-finger vertical swipe = step the filter. The handler is surface-aware
   // (reader → cycle to next filter's article; list → re-filter the list), so
   // app.ts owns it rather than calling nav.cycleFilter directly.
   onCycle: (dir: number) => void
}

// The two surfaces whose controls compact on their own (D97, spec §4).
export type CompactSurface = "list" | "reader"

export interface Gestures {
   // Resync a scroll baseline after a programmatic scroll and restore that
   // surface's floating controls full size: "list" after the list's jumps (its
   // anchor positioning, the land-once commit, the reuse path, the arrivals
   // pill, a keyboard selection), "reader" after the reader's landing at the
   // top. Without this, the jump reads as a fast downward scroll and the
   // scroll handler compacts them. PER SURFACE under split, where a list-side
   // reset must not pop the reading group mid-scroll (the list pane's row never
   // compacts there); below the breakpoint one window scroll serves both surfaces,
   // so any reset is a full one — as is a reset that names no surface (the
   // breakpoint crossing, which swaps the list's scroller).
   resetScroll(surface?: CompactSurface): void
   // Resync the same baselines and leave every class as it is: a scroll that
   // keeps the viewport still is no jump — the list's compensation of a trim
   // or a prepend above the viewport, which a steady scroll down a long list
   // meets on every page-in. Its queued scroll event then reads zero delta,
   // which leaves the class alone too.
   rebaseScroll(surface?: CompactSurface): void
}

// ── Scroll-driven compaction (D97) ───────────────────────────────────────────
// Scrolling the content down shrinks the floating controls (iOS 26's
// minimising bars: the phone list keeps the compact lane capsule and the Read
// pill, the reader the compact lane capsule and Next, and under split the
// reading group the same; the split list pane's row, toggle · ···, keeps its
// shape, so nothing compacts off the pane's own scroll, D97 addendum);
// scrolling up, the top 50px and the last 80px of the surface restore them. The state is one body class per SURFACE —
// LIST_COMPACT, READER_COMPACT — and styles.css draws both shapes from it;
// nothing here measures or moves a control, so there is no inline transform
// to settle and no class on the bar itself. Body rather than the bar because
// the rules that read it (the lane capsule, the split segments) sit under
// different parents, and a class on <body> is the one place they all see.
const LIST_COMPACT = "srr-list-compact"
const READER_COMPACT = "srr-reader-compact"
// A downward scroll compacts only past this offset from the top, so the first
// flick on a page that barely scrolls never shrinks anything.
const COMPACT_AFTER = 50
// …and never through the last stretch of the surface: at the end of a list or
// an article the controls come back, as a page footer would.
const RESTORE_NEAR_END = 80

// A collapsed control stays focusable (it never leaves the accessibility tree),
// so one a MOUSE click left focused keeps that focus as it collapses: unseen,
// since a mouse focus does not match :focus-visible, the one thing that brings
// it back into the row, and a Space would press it unseen. Drop such a focus
// once the class is set. A keyboard focus matches :focus-visible, keeps its
// button in the row, and is left alone. Which controls collapse is CSS's alone:
// styles.css's compact rule (the phone list's ···, the phone reader's back and
// ‹, the split reading group's ‹) marks each with --srr-collapsed: 1, read
// here from the computed style once the new class has applied, so no copy of
// its selectors lives in this module.
function blurCollapsed(): void {
   const a = document.activeElement
   if (
      a instanceof HTMLElement &&
      a.closest(".srr-toolbar") !== null &&
      !a.matches(":focus-visible") &&
      getComputedStyle(a).getPropertyValue("--srr-collapsed").trim() === "1"
   )
      a.blur()
}

// Whether a scroll from `last` to `y` leaves the controls compact. `toEnd` is a
// thunk because measuring it reads scrollHeight — a document-wide layout flush
// (on the list, every virtualized row's intrinsic size) — at scroll frequency,
// so only a downward scroll past the top zone pays for it; an upward fling
// never does.
function compactAfter(y: number, last: number, toEnd: () => number): boolean {
   if (y <= last || y <= COMPACT_AFTER) return false
   return toEnd() >= RESTORE_NEAR_END
}

// ── Pull to refresh (RDR11) ──────────────────────────────────────────────────
// An overscroll pull on the LIST is the reader's only manual "check for new
// articles": refresh.ts owns the background triggers (re-focus, reconnect, a
// 5-minute heartbeat) and there is deliberately no button, so before this the
// only way to ASK was a full page reload. The gesture honours that decision
// rather than reopening it — it runs the same refresh.refreshNow() cycle, under
// the same app.ts guardBg mutex, and adds no second concurrency path.
//
// It arrives through a registration call instead of GestureDeps because the
// surface it belongs to is the LIST, and because of the one architectural
// property this module has: gestures.ts imports NOTHING. Reaching for
// refresh.ts from here would drag data.ts's module-load db.gz fetch into every
// test that touches gestures. So list.ts — which already owns the list
// container and may import refresh — hands both over, and the action stays a
// plain injected callback (which is also what makes it assertable in
// gestures.test.ts).
//
// The state below is module-level for the same reason: setPullRefresh has no
// gesture instance to hang on. setupGestures runs exactly once in the app, and
// the handlers of a second (test) instance would share this state rather than
// racing a second pull — see pullEnd's pullBusy guard.

// Finger travel before a gesture commits to an axis. Small enough that the
// browser hasn't started its own overscroll, big enough to survive a thumb roll.
//
// SHARED across all three horizontal/vertical clients below (the pull, the row
// swipe, the reader pager), and it has to be shared: every axis lock is the
// same comparison read in its own direction, so a different slop on any one
// side would leave a band of gestures that two machines both claim (or that
// none does). (The two-finger cycle in setupGestures reads it too — not for
// that interlock, since it runs in its own mode, but because "how far before
// the finger has said something" is one judgement, not four.)
const AXIS_SLOP = 8 // the element-local swipes lock at it too, through horizontalEngage below

// The axis lock's veto half, in one place for the same reason AXIS_SLOP is: a
// gesture that has committed to the VERTICAL axis belongs to the scroll for the
// rest of its life, and the row swipe (here), the reader pager (here) and the
// element-local drags (the lane capsule's and the player's queue rows', their
// own listeners) all have to answer that identically — through
// horizontalEngage below, since three copies of the comparison is one edit
// away from the overlapping-claim band the shared slop exists to prevent.
const verticalDominant = (dx: number, dy: number): boolean => Math.abs(dy) > AXIS_SLOP && Math.abs(dy) >= Math.abs(dx)

// The whole axis lock of a horizontal swipe, for its first moves (the row
// swipe's, the reader pager's and the element-local drags', bindHorizontalDrag
// below): "veto" once vertical-dominant past the slop (a scroll for the
// gesture's life), "drag" once past the slop otherwise — then the move is
// horizontal-dominant, since |dy| is within the slop or under |dx| — and
// "wait" until either says something.
const horizontalEngage = (dx: number, dy: number): "veto" | "wait" | "drag" =>
   verticalDominant(dx, dy) ? "veto" : Math.abs(dx) <= AXIS_SLOP ? "wait" : "drag"

// ── Element-local horizontal drags (D149) ─────────────────────────
// The one drag discipline of the swipes that keep their own listeners on their
// own element, outside the document machine below: the lane capsule's
// (lane-swipe.ts: it floats over every surface and inside none) and the
// player's queue rows' (player/view.ts: the scrubber guard declines every
// touch inside .srr-player). A one-finger touch on the element locks its axis
// by horizontalEngage on its first moves; an engaged drag owns the finger,
// every move preventDefaulted so nothing scrolls under it; a second finger
// anywhere ends the gesture (a pinch, not a swipe): an engaged drag as a
// cancel, one not yet engaged by never engaging, the same rule for the lane
// and the rows (D149); a touchcancel ends it as a cancel too; and
// it cancels its own LIFT. That last is what replaced these swipes' click
// guards: a touchend whose default is prevented makes no click in any
// browser, so nothing waits for one. (Chrome sends none after a drag past its
// tap slop anyway, so a guard armed for that click was left waiting, and ate
// the next keyboard or assistive-tech activation instead.) A touch that never
// engages is left alone, and a tap clicks as ever. A mouse drag is no touch
// and never comes here: a click guard stays only where one really makes a
// click (the lightbox's pan).
export interface HorizontalDrag {
   // Every touchstart on the element, whatever its finger count: reset, and
   // answer whether this touch may become a drag. A second finger declines it
   // whatever the answer. A second finger landing ON the element comes here,
   // not to cancel(), even mid-drag: so start() undoes an engaged drag's
   // visuals itself (the lane's clean() puts the name home at once, the rows'
   // settle() is their cancel), and nothing commits.
   start(e: TouchEvent): boolean
   // Each move of an engaged drag: `dx` is its signed travel from the start.
   move(dx: number): void
   // The lift of an engaged drag, its touchend already cancelled.
   end(dx: number): void
   // An engaged drag that ends without a lift: touchcancel, or a move that
   // carries a second finger down elsewhere.
   cancel(): void
}

// Bind `spec` to `el`'s touches; the answer unbinds.
export function bindHorizontalDrag(el: HTMLElement, spec: HorizontalDrag): () => void {
   let mode: "idle" | "drag" | "veto" = "veto"
   let x0 = 0
   let y0 = 0
   let dx = 0
   const onStart = (e: TouchEvent): void => {
      const may = spec.start(e)
      if (!may || e.touches.length !== 1) {
         mode = "veto"
         return
      }
      mode = "idle"
      dx = 0
      x0 = e.touches[0].clientX
      y0 = e.touches[0].clientY
   }
   const onMove = (e: TouchEvent): void => {
      if (mode === "veto") return
      // A second finger down elsewhere (one on the element came through
      // onStart): a pinch, never a swipe, engaged or not (D149).
      if (e.touches.length !== 1) {
         if (mode === "drag") spec.cancel()
         mode = "veto"
         return
      }
      dx = e.touches[0].clientX - x0
      if (mode === "idle") {
         const engage = horizontalEngage(dx, e.touches[0].clientY - y0)
         if (engage === "wait") return
         mode = engage
         if (mode === "veto") return
      }
      // An engaged drag owns the finger.
      e.preventDefault()
      spec.move(dx)
   }
   const onEnd = (e: TouchEvent): void => {
      if (mode !== "drag") return
      mode = "veto"
      // A drag is not a tap: no click comes of its lift (D149).
      e.preventDefault()
      spec.end(dx)
   }
   const onCancel = (): void => {
      if (mode === "drag") spec.cancel()
      mode = "veto"
   }
   el.addEventListener("touchstart", onStart, { passive: true })
   el.addEventListener("touchmove", onMove, { passive: false })
   el.addEventListener("touchend", onEnd, { passive: false })
   el.addEventListener("touchcancel", onCancel, { passive: true })
   return () => {
      el.removeEventListener("touchstart", onStart)
      el.removeEventListener("touchmove", onMove)
      el.removeEventListener("touchend", onEnd)
      el.removeEventListener("touchcancel", onCancel)
   }
}

// "This touch began inside a registered surface that is actually on screen" —
// the gating question all three single-finger machines ask, by the same
// argument as verticalDominant above: three spellings of one judgement is one
// edit away from a band of touches two machines both claim (or neither does).
// Widening it — a `visibility` test, getRootNode for a shadow target — then
// lands in one place instead of three.
const inSurface = (surface: HTMLElement | null, target: EventTarget | null): boolean =>
   !!surface && !surface.hidden && target instanceof Node && surface.contains(target)
// Downward travel that arms the refresh.
const PULL_TRIGGER = 72
// The badge follows at half the finger's distance (the rubber-band feel every
// pull-to-refresh has: the surface resists), capped so a long drag doesn't send
// it down the page.
const PULL_RESIST = 0.5
const PULL_MAX = 96
// Where it parks while the cycle runs.
const PULL_REST = 56
// Floor on how long the running state shows. A cycle answered from cache in
// 20ms would otherwise blink and read as "nothing happened".
const PULL_MIN_MS = 400
// Scroll positions this close to the document top still count as "at the top"
// (iOS rubber-band can report a negative scrollY, hence the one-sided test).
const PULL_TOP_EPS = 2

let pullSurface: HTMLElement | null = null
let pullRun: (() => Promise<unknown>) | null = null
let pullEl: HTMLElement | null = null
// This gesture began somewhere a pull could start (and hasn't been vetoed by
// the horizontal axis lock since).
let pullEligible = false
// The pull is ENGAGED: it owns the gesture, and the swipe can no longer have it.
let pulling = false
let pullArmed = false
// The gesture that just ended WAS a pull. Kept past the lift so pullEnd's answer
// is stable for the whole gesture: "was this a pull?" must read the same to
// every caller, and a lift that reported `true` once must never report `false`
// to a second one and be re-read as a swipe.
let pullConsumed = false
// A committed pull's cycle is still running — a second pull must not stack one.
let pullBusy = false
// Ownership token for that cycle (the freshness-token discipline nav's prefetch
// and list's `tok` use): a cycle that finally settles after a re-registration
// must not clear an affordance it no longer owns.
let pullCycle = 0
let pullStartX = 0
let pullAnchorY = 0

// Register the pull: `surface` is the element a pull must START inside, `run`
// the cycle a committed pull triggers. list.ts calls this from its setup().
//
// The surface is also the whole gating story, and it is deliberately ONE test
// rather than three: a touch that starts inside the (visible) list container is
// by construction not inside the filter picker, not inside the image lightbox —
// both are separate elements laid OVER the surface — and not in the reader,
// whose list container is `hidden`. That is the same exclusion the keymap
// spells out as picker.isOpen() / lightbox.isOpen(), reached without importing
// either module.
export function setPullRefresh(surface: HTMLElement, run: () => Promise<unknown>): void {
   pullSurface = surface
   pullRun = run
   // Re-registration means the surface this was tracking is gone; drop any live
   // gesture and any parked affordance with it, and orphan an in-flight cycle so
   // its settle can't reach back into the new one.
   pullBusy = false
   pullCycle++
   pullCancel()
}

function pullReady(target: EventTarget | null): boolean {
   return !!pullRun && !pullBusy && inSurface(pullSurface, target)
}

function pullStart(target: EventTarget | null, x: number, y: number): void {
   // Split view: pull-to-refresh is a phone gesture, and in split the window's
   // top belongs to the reader — a downward drag in the pane is a pane scroll.
   pullEligible = pullReady(target) && !document.body.classList.contains("srr-split")
   pulling = false
   pullArmed = false
   pullConsumed = false
   pullStartX = x
   pullAnchorY = y
}

function pullMove(e: Event, x: number, y: number): void {
   if (!pullEligible) return
   if (!pulling) {
      const dx = Math.abs(x - pullStartX)
      const dy = y - pullAnchorY
      // Axis lock, half one: a gesture that commits to the HORIZONTAL axis
      // belongs to the swipe for the rest of its life — the pull can never
      // claim it back mid-drag, whatever the finger does afterwards.
      if (dx > AXIS_SLOP && dx >= Math.abs(dy)) {
         pullEligible = false
         return
      }
      // Anywhere but the very top this is an ordinary scroll. Keep re-anchoring
      // so the pull measures from where the finger was when the list ran OUT of
      // scroll — otherwise a long swipe up from deep in the list would arrive at
      // the top already past the threshold.
      if (window.scrollY > PULL_TOP_EPS || dy <= 0) {
         pullAnchorY = y
         return
      }
      if (dy < AXIS_SLOP) return
      pulling = true
   } else if (y < pullAnchorY) {
      // Dragged back up past the anchor: the affordance retracts to zero instead
      // of sticking out, and a release there commits nothing.
      pullAnchorY = y
   }
   // Axis lock, half two: an engaged pull owns the gesture, which means owning
   // the scroll. preventDefault is what stops the native overscroll — Chrome
   // Android's own pull-to-reload above all — running the same finger a second
   // time; the overscroll-behavior-y rule in styles.css is the belt to this brace
   // (it covers the case where the browser claimed the scroll before we did).
   e.preventDefault()
   paintPull(y - pullAnchorY)
}

// The gesture ended. Returns true when it WAS a pull, in which case the caller
// must not also evaluate it as a horizontal swipe — the third face of the axis
// lock.
function pullEnd(): boolean {
   if (!pulling) {
      pullEligible = false
      return pullConsumed
   }
   pulling = false
   pullEligible = false
   pullConsumed = true
   const armed = pullArmed
   pullArmed = false
   // pullBusy: a cycle from an earlier pull is still running. refreshNow would
   // skip on the busy mutex anyway, but the affordance has one state to show and
   // stacking two would leave it parked after the first settles.
   if (!armed || !pullRun || pullBusy) {
      hidePull()
      return true
   }
   pullBusy = true
   const my = ++pullCycle
   const d = ensurePullEl()
   d.classList.remove("srr-pull-live", "srr-pull-armed")
   d.classList.add("srr-pull-busy")
   d.style.removeProperty("--pull") // the spinner replaces the arrow
   d.style.transform = `translate(-50%, ${PULL_REST}px)`
   d.style.opacity = "1"
   const settle = () => {
      if (my !== pullCycle) return
      pullBusy = false
      hidePull()
   }
   // The cycle reports its own failures through the settings-menu status line
   // (refresh.lastRefreshError) — the affordance only says "asked", so a
   // rejection lands on the same path as success.
   Promise.all([pullRun().catch(() => {}), new Promise((r) => setTimeout(r, PULL_MIN_MS))]).then(settle, settle)
   return true
}

function pullCancel(): void {
   pullEligible = false
   pulling = false
   pullArmed = false
   pullConsumed = false
   // A parked, running affordance is not this gesture's to clear.
   if (!pullBusy) hidePull()
}

// Built lazily and reused, never declared in index.html — the lightbox's
// precedent.
function ensurePullEl(): HTMLElement {
   // isConnected, not a bare null check: painting into a node something has
   // detached from <body> is a silent no-op, so rebuild instead.
   if (pullEl?.isConnected) return pullEl
   const d = document.createElement("div")
   d.className = "srr-pull"
   // Decorative: it mirrors a touch gesture back to the finger performing it.
   // The refresh it triggers is the same silent in-place adoption the background
   // triggers do, and that has never announced itself either.
   d.setAttribute("aria-hidden", "true")
   const icon = document.createElement("span")
   icon.className = "srr-pull-icon"
   icon.textContent = "↓"
   d.appendChild(icon)
   document.body.appendChild(d)
   pullEl = d
   return d
}

function paintPull(dist: number): void {
   const d = ensurePullEl()
   const progress = Math.min(1, dist / PULL_TRIGGER)
   const offset = Math.min(dist * PULL_RESIST, PULL_MAX)
   // srr-pull-live drops the CSS easing so the badge tracks the thumb 1:1 — an
   // eased transform would trail the finger it is reporting.
   d.classList.add("srr-pull-live")
   d.style.transform = `translate(-50%, ${offset}px)`
   d.style.opacity = String(0.25 + progress * 0.75)
   // The arrow turns WITH the pull (styles.css maps --pull to its rotation):
   // the flip the armed class completes is the end of a turn the finger watched.
   d.style.setProperty("--pull", String(progress))
   pullArmed = progress >= 1
   d.classList.toggle("srr-pull-armed", pullArmed)
}

function hidePull(): void {
   if (!pullEl) return
   pullEl.classList.remove("srr-pull-live", "srr-pull-armed", "srr-pull-busy")
   // Back to the stylesheet's parked-above-the-viewport transform, under the
   // transition srr-pull-live was suppressing.
   pullEl.style.transform = ""
   pullEl.style.opacity = ""
   pullEl.style.removeProperty("--pull")
}

// ── Row swipe actions (RDR14) ────────────────────────────────────────────────
// A one-finger HORIZONTAL swipe on a list ROW acts on that row (the surface
// decides what: → toggles ★ Saved, ← toggles read). It is the mirror image of
// the pull above and shares everything structural with it:
//
//  - ONE state machine. A second one could not axis-lock against this one —
//    each would only see its own gesture and both would fire.
//  - The same registration seam. gestures.ts imports nothing, so the ACTION
//    (and the row-shaped DOM it acts on) is injected by the surface that owns
//    the rows — list.ts — and stays a plain callback this module never inspects.
//  - The same one-test gating: the touch must START inside the registered,
//    visible surface, which by construction excludes the filter picker and the
//    image lightbox (elements laid OVER the list) and the reader (whose list
//    container is `hidden`) — the exclusion the keymap spells out as
//    picker.isOpen() / lightbox.isOpen(), without importing either.
//
// The axis lock has THREE faces here too, pointed the other way:
//   1. a gesture that commits to the VERTICAL axis can never become a row swipe
//      — it is a scroll, and at the top of the list it may be the pull;
//   2. an engaged row swipe preventDefaults every subsequent move, so the list
//      cannot scroll away under a finger that is dragging a row;
//   3. rowEnd() reports "this WAS a row swipe" so touchend skips the reader's
//      prev/next branch entirely — the same double-fire pullEnd() prevents.
// Faces 1 and 2 make the two machines mutually exclusive on the first move past
// the slop: the pull vetoes itself at dx >= |dy| and the row swipe engages only
// at |dx| > |dy| (with the tie going to neither), all measured against the one
// AXIS_SLOP above.
//
// The commit rule is Gmail's, and the pager's: a release past a SHARE of the
// surface's width (ROW_SWIPE_FRACTION, floored at ROW_SWIPE_TRIGGER), or a
// FLICK — a last-segment velocity in the drag's own direction past FLICK_VX
// — short of it. The distance half is decided on the last MOVE (what the
// affordance showed armed is what commits); the flick is the lift's alone.
//
// Module-level state for the pull's reason: setRowSwipe has no gesture instance
// to hang it on.

// Horizontal travel that ARMS the row action: Gmail's rule, a SHARE of the
// surface's width (ROW_SWIPE_FRACTION), so a wide phone asks the thumb for the
// same proportion of the row as a narrow one — with ROW_SWIPE_TRIGGER as the
// floor for a surface too narrow to measure (jsdom reports 0; the player's
// queue rows, which run their own swipe, read the floor as their whole rule).
// Exported because a second copy of either number would drift.
export const ROW_SWIPE_TRIGGER = 64
export const ROW_SWIPE_FRACTION = 0.35
// ...or a flick: last-segment velocity in the drag's own direction, px/ms. One
// number for the row swipe, the reader pager and the lane capsule
// (lane-swipe.ts): "how fast is a fling" is one judgement for every horizontal
// gesture on the page, isFlick's, so the number itself stays here.
const FLICK_VX = 0.5
// The judgement itself: the last-segment velocity points the drag's way and
// clears the floor. Callers add their own extra conditions (the pager's side,
// the lane capsule's staleness) around it.
export function isFlick(vx: number, dx: number): boolean {
   return Math.sign(vx) === Math.sign(dx) && Math.abs(vx) >= FLICK_VX
}

// What the surface that owns the rows hands over. gestures.ts never touches the
// row itself: it owns the geometry (which axis, how far, armed or not) and the
// surface owns the DOM and the meaning.
export interface RowSwipe {
   // The row a touch landed on, or null when it landed on something else (the
   // "N new" pill, a day divider, a terminus, the empty state) — the surface
   // resolves it because a row's shape is its business, not this module's.
   row(target: EventTarget | null): HTMLElement | null
   // Live affordance while the finger is down: `dx` is the signed horizontal
   // travel, `armed` is "releasing now commits". A direction the surface cannot
   // act on simply doesn't move — declining to paint is how availability is
   // expressed, which keeps the geometry here action-agnostic.
   move(row: HTMLElement, dx: number, armed: boolean): void
   // The gesture ended: -1 = swiped left, +1 = swiped right, 0 = retracted
   // without committing (short of the trigger, or cancelled). The surface clears
   // its own affordance in every case — this module painted nothing.
   end(row: HTMLElement, dir: -1 | 0 | 1): void
}

let rowSpec: RowSwipe | null = null
let rowSurface: HTMLElement | null = null
// The row this gesture landed on, while it may still become a swipe.
let rowNode: HTMLElement | null = null
// This gesture began on a row and hasn't been vetoed by the vertical axis lock.
let rowEligible = false
// The swipe is ENGAGED: it owns the gesture, and the scroll can no longer have it.
let rowSwiping = false
// Which way a release would commit right now (0 = not far enough).
let rowDir: -1 | 0 | 1 = 0
// The gesture that just ended WAS a row swipe — kept past the lift so rowEnd's
// answer is stable for every caller, exactly like pullConsumed.
let rowConsumed = false
let rowStartX = 0
let rowStartY = 0
// Last-segment velocity, the pager's measure (pagerVx): px/ms over the final
// move, so a fast drag that stops before the lift reads as a considered release.
let rowVx = 0
let rowLastX = 0
let rowLastT = 0
let rowDx = 0

// The distance a release must have travelled to commit, for the surface as it
// is NOW (its width is read per move: an orientation change mid-gesture is
// measured, not remembered).
function rowTrigger(): number {
   const width = rowSurface?.clientWidth || window.innerWidth
   return Math.max(ROW_SWIPE_TRIGGER, width * ROW_SWIPE_FRACTION)
}

// Register the row actions: `surface` is the element a swipe must START inside,
// `spec` the row resolver + affordance + action. list.ts calls this from setup().
export function setRowSwipe(surface: HTMLElement, spec: RowSwipe): void {
   // Cancel FIRST, against the outgoing spec: a row mid-swipe is that spec's DOM,
   // and it is the one that has to be told to retract the affordance.
   rowCancel()
   rowSurface = surface
   rowSpec = spec
}

function rowStart(target: EventTarget | null, x: number, y: number): void {
   rowNode = null
   rowEligible = false
   rowSwiping = false
   rowDir = 0
   rowConsumed = false
   rowStartX = x
   rowStartY = y
   rowVx = 0
   rowDx = 0
   rowLastX = x
   rowLastT = performance.now()
   if (!rowSpec || !inSurface(rowSurface, target)) return
   rowNode = rowSpec.row(target)
   rowEligible = !!rowNode
}

function rowMove(e: Event, x: number, y: number): void {
   if (!rowEligible || !rowSpec || !rowNode) return
   const dx = x - rowStartX
   const dy = y - rowStartY
   if (!rowSwiping) {
      // Axis lock, half one (mirrored): a gesture that commits to the VERTICAL
      // axis belongs to the scroll — or, at the top of the list, to the pull —
      // for the rest of its life. The row can never claim it back mid-drag.
      const engage = horizontalEngage(dx, dy)
      if (engage === "wait") return
      if (engage === "veto") {
         rowEligible = false
         rowNode = null
         return
      }
      rowSwiping = true
   }
   // Half two: an engaged swipe owns the gesture, which means owning the scroll
   // the finger would otherwise be doing. (touchmove is the non-passive
   // listener, for the pull's sake — see setupGestures.)
   e.preventDefault()
   const now = performance.now()
   const dt = now - rowLastT
   if (dt > 0) rowVx = (x - rowLastX) / dt
   rowLastX = x
   rowLastT = now
   rowDx = dx
   rowDir = Math.abs(dx) >= rowTrigger() ? (dx < 0 ? -1 : 1) : 0
   rowSpec.move(rowNode, dx, rowDir !== 0)
}

// The gesture ended. Returns true when it WAS a row swipe, in which case the
// caller must not also evaluate it as a reader prev/next swipe — the third face
// of the axis lock.
function rowEnd(): boolean {
   if (!rowSwiping) {
      rowEligible = false
      rowNode = null
      return rowConsumed
   }
   const row = rowNode
   // The distance decided at the last MOVE (what the affordance showed is what
   // commits), or a flick in the drag's own direction short of it.
   const flick = isFlick(rowVx, rowDx)
   const dir: -1 | 0 | 1 = rowDir !== 0 ? rowDir : flick && rowDx !== 0 ? (rowDx < 0 ? -1 : 1) : 0
   rowSwiping = false
   rowEligible = false
   rowConsumed = true
   rowNode = null
   rowDir = 0
   if (row && rowSpec) rowSpec.end(row, dir)
   return true
}

function rowCancel(): void {
   const row = rowNode
   const engaged = rowSwiping
   rowEligible = false
   rowSwiping = false
   rowConsumed = false
   rowNode = null
   rowDir = 0
   // The affordance is the surface's, so a cancellation has to be handed over —
   // otherwise a row stays parked mid-swipe with no gesture left to close it.
   if (engaged && row && rowSpec) rowSpec.end(row, 0)
}

// ── Reader pager (spec docs/superpowers/specs/2026-07-27-reader-swipe-pager-design.md) ──
// A one-finger HORIZONTAL drag on the READER surface pages prev/next with the
// article tracking the finger. Fourth client of the one state machine, and the
// same division of labor as the row swipe: this module owns the geometry (axis,
// distance, velocity, the commit decision), the surface module (pager.ts) owns
// the DOM and the meaning. Two faces of the axis lock are the row swipe's
// exactly: a vertical-dominant move vetoes for the gesture's life, and an
// engaged drag preventDefaults every move. The third — pagerEnd()'s "this WAS a
// pager drag" answer — has no reader here: the pager is evaluated LAST in
// touchend, so there is nothing left to skip. It is kept for symmetry with
// pullEnd/rowEnd, and so the lock is already closed if a fifth machine is ever
// added after it.

// Release past this fraction of the surface width commits the page turn. 0.20
// rather than 0.25: a quarter of a 390px phone is ~98px, a long pull for a thumb
// pivoting from the edge.
const PAGE_COMMIT_FRACTION = 0.2
// ...or a flick: FLICK_VX, the row swipe's, in the drag's own direction.

export type PagerSide = "prev" | "next"

export interface Pager {
   // How this drag behaves, decided at engage: "page" tracks toward a live
   // neighbor, "resist" is the damped dead-edge drag, "skip" declines FOR NOW
   // (a drag arriving while a prior commit is still animating/rendering — the
   // surface fast-forwards that commit when asked, so this module retries the
   // engage on later moves and the drag claims the surface the moment it rests).
   engage(side: PagerSide): "page" | "resist" | "skip"
   // Signed horizontal travel from the touch start; the surface clamps painting
   // to the engaged direction.
   move(dx: number): void
   // The finger lifted. commit is this module's call: "page" mode AND travel in
   // the engaged direction AND (past the fraction OR flicked). `vx` is the
   // last-segment velocity in px/ms, signed — the surface carries it into the
   // settle duration so a flick lands faster than a considered release.
   end(dx: number, commit: boolean, vx: number): void
   cancel(): void
   // Is `target` where a touch lands while the surface stands in for itself?
   // While a commit is in flight the surface is parked a full width off-screen
   // under the preview cover, and the cover is inert and pointer-events: none —
   // so a touch that starts then targets what lies BENEATH it (the surface's
   // host), never the surface. Answering true keeps that touch eligible, so the
   // skip → fast-forward → retry path in pagerMove can serve it; the surface
   // answers false at every other time and for every other target, so nothing
   // outside a commit's window changes.
   standsIn(target: EventTarget | null): boolean
}

let pagerSpec: Pager | null = null
let pagerSurface: HTMLElement | null = null
let pagerEligible = false
let pagerActive = false
// No pagerConsumed twin of pullConsumed/rowConsumed: that flag exists so a
// SECOND caller of pullEnd/rowEnd reads the same answer as the first, and the
// pager has no first caller to be consistent with (see pagerEnd).
let pagerSide: PagerSide = "next"
let pagerMode: "page" | "resist" = "page"
let pagerStartX = 0
let pagerStartY = 0
let pagerDx = 0
// Last-segment velocity (px/ms): the flick test reads the finger's speed at
// lift, not the drag's average — a drag that travels fast then STOPS before
// lifting is a considered release, not a flick.
let pagerVx = 0
let pagerLastX = 0
let pagerLastT = 0

// Register the pager: `surface` is the element a drag must START inside (the
// reader <article>, hidden when the list is showing, which is the whole
// view-gating story, like the pull's), `spec` the pane + commit half.
export function setPager(surface: HTMLElement, spec: Pager): void {
   pagerCancel() // against the outgoing spec, the row swipe's precedent
   pagerSurface = surface
   pagerSpec = spec
}

// A touch starting inside content that itself scrolls horizontally (a wide
// <pre>, a table) belongs to that element's own scrolling. This also fixes a
// pre-existing bug: the old blind swipe fired prev/next off a code-block pan.
function inHScrollable(target: EventTarget | null, stop: HTMLElement): boolean {
   let n = target instanceof Element ? target : null
   while (n && n !== stop) {
      if (n instanceof HTMLElement && n.scrollWidth > n.clientWidth + 1) return true
      n = n.parentElement
   }
   return false
}

function pagerStart(target: EventTarget | null, x: number, y: number): void {
   pagerEligible =
      // Split view: the drag stands down, like pull-to-refresh above. The
      // reader is in normal flow, so its drag transform paints in the
      // positioned layer ABOVE the z-auto fixed list pane with nothing to clip
      // it — the article would slide straight across the list, interleaving
      // prose with rows. Clipping it would need a wrapper element spanning the
      // reader area (body's padding box can't be clipped to), which is a
      // structural change; and split already has both toolbar arrows and the
      // keyboard for stepping, so the gesture buys nothing here.
      !document.body.classList.contains("srr-split") &&
      !!pagerSpec &&
      !!pagerSurface &&
      // ...inside the surface, or where the surface stands in for itself while
      // a commit holds it off-screen (Pager.standsIn). The stand-in path takes
      // no scrollable veto: its target is the surface's host, with nothing of
      // the article's between the finger and it — and a prev commit parks the
      // article a full width to the RIGHT, which is real horizontal overflow
      // on that host for exactly this window.
      ((inSurface(pagerSurface, target) && !inHScrollable(target, pagerSurface)) || pagerSpec.standsIn(target))
   pagerActive = false
   pagerStartX = x
   pagerStartY = y
}

function pagerMove(e: Event, x: number, y: number): void {
   if (!pagerEligible || !pagerSpec) return
   const dx = x - pagerStartX
   const dy = y - pagerStartY
   if (!pagerActive) {
      // Axis lock, half one: vertical-dominant past the slop = a scroll for the
      // rest of the gesture's life, measured against the ONE shared AXIS_SLOP.
      const engage = horizontalEngage(dx, dy)
      if (engage === "wait") return
      if (engage === "veto") {
         pagerEligible = false
         return
      }
      pagerSide = dx > 0 ? "prev" : "next"
      const mode = pagerSpec.engage(pagerSide)
      if (mode === "skip") {
         // A decline-for-now, not a veto: the surface answers "skip" while a
         // prior commit is mid-flight AND fast-forwards it on the ask, so the
         // gesture stays eligible and the NEXT move asks again. Ending the
         // gesture here instead would eat exactly the quick follow-up flick the
         // fast-forward exists to serve. (The reversal's skip below still ends
         // the gesture: mid-drag no commit can be in flight, so that answer is
         // kept as the hard decline it always was.)
         return
      }
      pagerMode = mode
      pagerActive = true
      pagerVx = 0
      pagerLastX = x
      pagerLastT = performance.now()
   }
   // Reversal: a finger that crosses back through the origin is asking for the
   // other neighbour, not for the article to sit at 0. Re-engage from scratch —
   // side, mode and the preview all have to be re-derived, and engage() is what
   // owns that. A "skip" answer ends the gesture, exactly as at first engage.
   //
   // This is the pager's alone and cannot leak into the other three clients:
   // they are separate state machines over the same touch stream, none of them
   // reads pagerSide, and the shared AXIS_SLOP is untouched — a drag that
   // reverses here was already horizontal-dominant, so the pull had vetoed
   // itself and the row swipe had claimed (or declined) the gesture on the very
   // first move past the slop, long before any sign change.
   const wantSide: PagerSide = dx > 0 ? "prev" : "next"
   if (pagerActive && dx !== 0 && wantSide !== pagerSide) {
      const mode = pagerSpec.engage(wantSide)
      if (mode === "skip") {
         pagerEligible = false
         pagerActive = false
         return
      }
      pagerSide = wantSide
      pagerMode = mode
   }
   // Half two: an engaged drag owns the gesture, which means owning the scroll.
   e.preventDefault()
   const now = performance.now()
   const dt = now - pagerLastT
   if (dt > 0) pagerVx = (x - pagerLastX) / dt
   pagerLastX = x
   pagerLastT = now
   pagerDx = dx
   pagerSpec.move(dx)
}

// The gesture ended. Returns true when it WAS a pager drag — the shape pullEnd
// and rowEnd have, kept deliberately even though NOTHING reads it today: the
// pager is evaluated last in touchend, so the axis lock's third face has
// nothing left to guard. It stays so the three machines read alike and so the
// answer is already correct if anything is ever added after this call.
function pagerEnd(): boolean {
   if (!pagerActive) {
      pagerEligible = false
      return false
   }
   const spec = pagerSpec
   const dx = pagerDx
   pagerActive = false
   pagerEligible = false
   // jsdom reports clientWidth 0; the viewport is the honest fallback.
   const width = pagerSurface?.clientWidth || window.innerWidth
   const dirOk = pagerSide === "prev" ? dx > 0 : dx < 0
   const flick = dirOk && isFlick(pagerVx, dx)
   const commit = pagerMode === "page" && dirOk && (Math.abs(dx) >= width * PAGE_COMMIT_FRACTION || flick)
   spec?.end(dx, commit, pagerVx)
   return true
}

function pagerCancel(): void {
   const engaged = pagerActive
   pagerEligible = false
   pagerActive = false
   if (engaged) pagerSpec?.cancel()
}

// setupGestures wires the touch machines (one-finger horizontal = a reader page
// turn on the reader surface, or a row action when it starts on a list row,
// one-finger downward overscroll on the list = pull to refresh, two-finger
// vertical = cycle filter) and the window scroll's compaction of the floating
// controls.
export function setupGestures(deps: GestureDeps): Gestures {
   let twoFingerStartY = 0
   let twoFingerStartDist = 0
   let twoFingerDy = 0
   // The two-finger machine's own axis lock, decided on the first DOMINANT move
   // and held for the gesture's life (the single-finger machines' rule): pinch
   // when the inter-finger distance change wins, cycling when the centroid's
   // vertical travel does. Deciding late was the v4.15 a11y bug: cancelling the
   // FIRST touchmove suppresses the browser's native scroll/zoom for the WHOLE
   // gesture, so a machine that preventDefaults before recognition kills native
   // pinch-zoom app-wide — its later "release" frees nothing. A gesture this
   // machine hasn't claimed must therefore never be touched at all.
   // One axis, three states — an undecided gesture is not "neither of two
   // booleans", which would also let both be set at once. Same idiom as the
   // single-finger `mode` below.
   let twoAxis: "none" | "pinch" | "cycle" = "none"
   // The tracked gesture, if any. The three single-finger machines below are
   // only moved and only settled when the gesture began as a single-finger one
   // ("single"), so a 3+-finger tap/lift ("none") can't drive or commit one.
   let mode: "none" | "single" | "two" = "none"

   // `target` is the node the touch STARTED on — the eligibility test for BOTH
   // surface-aware gestures (the pull and the row swipe). The two-finger→
   // one-finger re-seed passes null on purpose: a gesture that began with two
   // fingers is a cycle/pinch that lost a finger, never a pull or a row action.
   // A drag that STARTS on a media scrubber is a seek, never a swipe. Native
   // media controls are shadow DOM, so the event retargets to the <audio>/
   // <video> host — `closest` from there is the whole test.
   const onScrubber = (target: EventTarget | null): boolean =>
      target instanceof Element && target.closest("audio, video, .srr-player") !== null
   // A floating control (.srr-toolbar's capsules, D97) is never where a gesture
   // of this machine starts (spec §3.3): the lane capsule's swipe is its own
   // (lane-swipe.ts), and a finger on a button is a press. The single-finger
   // machines start only on their own surfaces, which no capsule is inside;
   // the two-finger cycle, which needs no surface, asks this.
   const onCapsule = (target: EventTarget | null | undefined): boolean =>
      target instanceof Element && target.closest(".srr-toolbar") !== null

   // Retract every single-finger machine — the shared reset behind a declined
   // scrubber touch, a second finger landing, a 3+-finger touch and touchcancel.
   // A fourth machine gets added HERE, not at four call sites.
   const cancelSingleMachines = () => {
      pullCancel()
      rowCancel()
      pagerCancel()
   }

   const trackSingle = (t: Touch, target: EventTarget | null) => {
      // Declining the gesture outright (rather than stopping propagation at one
      // element) is what makes this cover in-content media as well as the bar —
      // see the guard note below.
      if (onScrubber(target)) {
         mode = "none"
         cancelSingleMachines()
         return
      }
      mode = "single"
      pullStart(target, t.clientX, t.clientY)
      rowStart(target, t.clientX, t.clientY)
      pagerStart(target, t.clientX, t.clientY)
   }

   // Gesture guard (RDR16): a seek control is a horizontal drag, and the
   // touchstart/touchmove/touchend listeners below are bound to `document`
   // with no target filtering — an in-content scrubber sits INSIDE the pager's
   // own surface, so its horizontal drag would page the article instead of
   // seeking.
   //
   // This USED to be one `stopPropagation` listener on `.srr-player`, whose
   // comment claimed it covered the in-content `<audio controls>` scrubber
   // too. It did not, and could not: `fmt.ts` force-sets `controls` on content
   // audio (the #enclosure podcast case), and that element lives in
   // `.srr-content`, so its touches never passed through a listener bound to
   // the bar. Scrubbing a podcast inside the article navigated away from it —
   // the pointer twin of the keymap bug fixed alongside this, and hidden for
   // as long as it was because the comment asserted the opposite.
   //
   // The test now lives in `trackSingle` (`onScrubber`) instead, so it covers
   // the bar, in-content media, and any future scrubber, with no element to
   // remember to bind.

   document.addEventListener(
      "touchstart",
      (e) => {
         // Either finger on a capsule: the event's target is the finger that
         // just landed, each Touch's the element it started on.
         if (e.touches.length === 2 && [e.target, e.touches[0].target, e.touches[1].target].some(onCapsule)) {
            mode = "none"
            cancelSingleMachines()
         } else if (e.touches.length === 2) {
            mode = "two"
            twoFingerStartY = (e.touches[0].clientY + e.touches[1].clientY) / 2
            twoFingerStartDist = Math.hypot(
               e.touches[0].clientX - e.touches[1].clientX,
               e.touches[0].clientY - e.touches[1].clientY,
            )
            twoFingerDy = 0
            twoAxis = "none"
            // A second finger landing mid-pull (or mid-row-swipe) hands the
            // gesture to the cycle / pinch guard — retract the affordances rather
            // than leaving one hanging.
            cancelSingleMachines()
         } else if (e.touches.length === 1) {
            trackSingle(e.touches[0], e.target)
         } else {
            // 3+ fingers: not a gesture we handle.
            mode = "none"
            cancelSingleMachines()
         }
      },
      { passive: true },
   )
   document.addEventListener(
      "touchmove",
      (e) => {
         if (mode === "two" && e.touches.length === 2) {
            const dist = Math.hypot(
               e.touches[0].clientX - e.touches[1].clientX,
               e.touches[0].clientY - e.touches[1].clientY,
            )
            const dy = (e.touches[0].clientY + e.touches[1].clientY) / 2 - twoFingerStartY
            if (twoAxis === "none") {
               // A pinch-zoom is also a two-finger move, but it changes the
               // inter-finger distance; the filter-cycle pan keeps the fingers
               // parallel (distance ~constant) and moves their centroid. The
               // first move where either signal dominates past the slop decides
               // — and the tie goes to the pinch, because the safe mistake is
               // leaving a gesture to the browser, never taking one from it
               // (the viewport meta deliberately allows zoom, and a
               // wrongly-claimed pinch is exactly the app-wide zoom kill this
               // decision replaced).
               const dd = Math.abs(dist - twoFingerStartDist)
               if (dd > AXIS_SLOP && dd >= Math.abs(dy)) twoAxis = "pinch"
               else if (Math.abs(dy) > AXIS_SLOP && Math.abs(dy) > dd) twoAxis = "cycle"
            }
            if (twoAxis === "pinch") return
            twoFingerDy = dy
            // An unclaimed gesture is left entirely alone: cancelling even one
            // early move suppresses the browser's native scroll/zoom for the
            // whole gesture, which is why the shape this replaced —
            // preventDefault until a pinch is recognized — never actually
            // released a pinch to the zoom.
            if (twoAxis !== "cycle") return
            e.preventDefault()
         } else if (mode === "single" && e.touches.length === 1) {
            // The pull and the row swipe both track (and, once engaged,
            // preventDefault) here — which is why this listener is the
            // non-passive one. Neither touches anything before it engages, so
            // ordinary list scrolling is untouched; and the pull's horizontal
            // veto runs against the same AXIS_SLOP as the row swipe's engage
            // test, so at most one of them can ever claim a given gesture.
            pullMove(e, e.touches[0].clientX, e.touches[0].clientY)
            rowMove(e, e.touches[0].clientX, e.touches[0].clientY)
            pagerMove(e, e.touches[0].clientX, e.touches[0].clientY)
         }
      },
      { passive: false },
   )
   document.addEventListener(
      "touchend",
      (e) => {
         if (mode === "two") {
            if (e.touches.length === 0) {
               mode = "none"
               // Only a CLAIMED gesture cycles ("cycle", not merely "not
               // pinch"): the lock above means an unclaimed dy can never reach
               // 50, and stating the machine's own state here keeps that true
               // by construction rather than by arithmetic.
               if (twoAxis === "cycle" && Math.abs(twoFingerDy) >= 50) deps.onCycle(twoFingerDy < 0 ? -1 : 1)
            } else if (e.touches.length === 1) {
               // Fingers lifted one at a time: the two-finger gesture is over.
               // Re-seed the remaining finger as a fresh single-finger swipe
               // instead of staying in "two" (which would swallow it) or later
               // firing cycleFilter off a stale twoFingerDy.
               trackSingle(e.touches[0], null)
            }
            return
         }
         if (mode !== "single" || e.touches.length !== 0) return
         mode = "none"
         // An engaged pull consumed this gesture — it is vertical by definition,
         // so evaluating it as a swipe as well is exactly the double-fire the
         // axis lock exists to prevent.
         if (pullEnd()) return
         // Likewise a row swipe: it IS the horizontal gesture, aimed at one row
         // rather than at the article on screen, so the reader step must not also
         // fire. (app.ts's stepLeft/stepRight are view-gated and inert on the list
         // anyway — the lock belongs here, beside the other two faces, rather
         // than resting on a guard in another module.)
         if (rowEnd()) return
         // Finally the pager, which IS the reader's horizontal gesture: it
         // decided commit-or-snap at the lift itself. Its "this WAS a pager
         // drag" answer has no consumer here because nothing follows it — the
         // blind 50px swipe this used to guard is gone, replaced by the tracked
         // drag above — so the call is unconditional. The boolean it still
         // returns is symmetry with the two above, nothing more (its docblock
         // says so too).
         pagerEnd()
      },
      { passive: true },
   )
   document.addEventListener(
      "touchcancel",
      () => {
         mode = "none"
         cancelSingleMachines()
      },
      { passive: true },
   )

   // The window scrolls the reading surface under split (the list pane is its
   // own scroller, and its row never compacts, D97 addendum) and whichever
   // surface is showing below the breakpoint. Class checks, not imports: this
   // module imports nothing.
   let lastScrollY = 0
   window.addEventListener(
      "scroll",
      () => {
         const y = window.scrollY
         const last = lastScrollY
         lastScrollY = y
         const body = document.body.classList
         const split = body.contains("srr-split")
         const cls = split || !body.contains("srr-view-list") ? READER_COMPACT : LIST_COMPACT
         // Below the breakpoint one surface shows at a time: the other's class
         // must not outlive a switch (a list compacted before a row tap would
         // otherwise come back compact behind the reader's back button).
         if (!split) body.remove(cls === READER_COMPACT ? LIST_COMPACT : READER_COMPACT)
         // A zero-delta event (a compensation's, rebased; a jump's, reset) is
         // no scroll: the shown surface's class stays as it is.
         if (y === last) return
         const compact = compactAfter(y, last, () => {
            const scroller = document.scrollingElement ?? document.documentElement
            return scroller.scrollHeight - (y + window.innerHeight)
         })
         body.toggle(cls, compact)
         if (compact) blurCollapsed()
      },
      { passive: true },
   )

   // Sync the moved surface's baseline to the post-scroll position so the
   // queued scroll event from a programmatic scroll reads zero delta (no
   // spurious compaction), and answer that surface's classes. Under split the
   // window scrolls only the reader, and the list pane's own scroll compacts
   // nothing, so a list-side call has no baseline to move; below the
   // breakpoint the window is every surface's, so everything is rebased.
   const rebase = (surface?: CompactSurface): string[] => {
      const split = document.body.classList.contains("srr-split")
      const whole = surface === undefined || !split
      const classes = whole ? [LIST_COMPACT, READER_COMPACT] : [surface === "list" ? LIST_COMPACT : READER_COMPACT]
      if (whole || surface === "reader") lastScrollY = window.scrollY
      return classes
   }

   return {
      // A jump: rebased, and the surface's controls restored.
      resetScroll(surface?: CompactSurface) {
         document.body.classList.remove(...rebase(surface))
      },
      // A compensation: rebased, the controls left as they are.
      rebaseScroll(surface?: CompactSurface) {
         rebase(surface)
      },
   }
}

// ── Wheel deltas in pixels ───────────────────────────────────────────────────
// What one unit of a WheelEvent's deltas is worth in pixels, so a handler reads
// pixels whatever the wheel counts in: pixels (deltaMode 0, worth 1), lines (1:
// Firefox's notch, and its tilt and shift wheels) or pages (2: a wheel set to
// scroll by pages). A line and a page are the caller's to price (lane-swipe.ts:
// 16px and the capsule's width).
// The page is a thunk because measuring it may read layout (the capsule's
// offsetWidth), which only a page-counting wheel should pay for: the capsule
// sees every wheel event of a page scroll that passes over it.
export const wheelPx = (e: WheelEvent, linePx: number, pagePx: () => number): number =>
   e.deltaMode === WheelEvent.DOM_DELTA_LINE ? linePx : e.deltaMode === WheelEvent.DOM_DELTA_PAGE ? pagePx() : 1
