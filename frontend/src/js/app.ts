// app.ts — the orchestrator: the surface router (list ⇄ reader), the single
// navigation mutex every async action runs through, the error popup (a
// <dialog> on dialog.ts) and the session prompt it becomes, the transient
// snackbar, the unread badge / document.title readout, the keyboard
// map, the boot wiring, and the service-worker registration.
//
// The controllers it wires — reader.ts (the article surface), pin-ui.ts (the
// offline-pin + SW message protocol), search-ui.ts (title search), menus.ts
// (the settings + mark menus) and settings/page.ts (the full-page Settings
// view, D206) — never import this module. Whatever they need
// from here arrives through their setup() deps or as explicit arguments, which is
// what keeps the module graph acyclic; the shared DOM reference map lives in the
// leaf els.ts for the same reason.
import * as data from "./data"
import * as digestRead from "./digest-read"
import { closeDialog, showDialog, topDialog, type DialogOpts } from "./dialog"
import { closeMenu } from "./dropdown"
import { el } from "./els"
import { registerEffects } from "./effects"
import { countBadge } from "./fmt"
import { refuseIfFramed } from "./frame"
import { setupGestures, type Gestures } from "./gestures"
import { HASH_KEY, UNREAD_ONLY_KEY } from "./keys"
import { bindLaneSwipe } from "./lane-swipe"
import * as lightbox from "./lightbox"
import * as list from "./list"
import { setNotice } from "./manage/kit"
import * as menus from "./menus"
import * as model from "./model"
import { prefersReducedMotion } from "./motion"
import * as nav from "./nav"
import * as outbox from "./outbox"
import * as pager from "./pager"
import { initLayout, layout } from "./layout"
import { appliedPaneW, initPane, togglePane } from "./pane"
import { initReading, stepSize } from "./reading"
import * as picker from "./picker"
import * as pinUI from "./pin-ui"
import * as player from "./player"
import * as reader from "./reader"
import * as refresh from "./refresh"
import { settingsOf, type SettingsAddress } from "./route"
import { collapseBrokenMedia, handleFragmentClick, handleRouteClick } from "./sanitize"
import { elementScroller, windowScroller } from "./scroller"
import * as searchUI from "./search-ui"
import * as settings from "./settings/page"
import { initSplit, isSplit, onSplitChange } from "./split"
import { arrayEqual, effect, onChange } from "./signals"
import { lsGet, lsSet } from "./storage"
import { TIER_MUST } from "./tier"
import { BUSY_STUCK_MS } from "./timing"

// Which surface has the KEYBOARD is model.focus, written by showList /
// showReader below, and once directly by init() to seed the reader-boot
// chrome before the layout's first paint. Every visibility question reads
// layout.ts's record; the record's focus field is read at exactly the sites
// docs/ARCHITECTURE.md lists under "The layout record". (The filter picker
// is an overlay, not a surface: picker.isOpen() gates input while it is up.)
// Set once gestures are wired; the list calls it after a programmatic scroll so
// the controls' compaction baseline stays in sync (declared up here so
// list.setup, wired before setupGestures runs, can close over it).
let gestures: Gestures | null = null
// The single navigation mutex. Every reader action runs through guard()/guardBg()
// so a store swap can't interleave with a render. It self-heals: a mutex held far
// past any bounded operation (every request is abort-timed by api.ts, D35)
// means a wedged await that never settled, so it is treated as free rather than
// no-opping every swipe/arrow/button until the page is reloaded — the reported
// "swipe stops working until refresh". busyToken makes release() ownership-guarded
// so a stale owner that finally settles after being reclaimed can't clear the lock
// a newer holder now owns.
let busy = false
let busyToken = 0
let busyAt = 0
// BUSY_STUCK_MS (timing.ts) must stay ABOVE every chain a mutex holder awaits:
// a hold older than it cannot be live work, it is a wedged await. timing.ts
// holds every bound that relationship rests on, and timing.test.ts pins the
// inequalities (D35). It is a leaf no test mocks, so the value is real even in
// app.test.ts, which replaces ./data with a factory.

// Held by a LIVE owner? A stale hold (past BUSY_STUCK_MS) reads as free so the
// next caller reclaims it. Shared by acquire() and the pre-mutation bail-outs
// (goToList/selectFilter) so every busy check agrees on staleness.
function held(): boolean {
   return busy && Date.now() - busyAt < BUSY_STUCK_MS
}
// Take the mutex (reclaiming a stale one), returning an ownership token — or null
// when a live owner holds it and the caller must skip.
function acquire(): number | null {
   if (held()) return null
   // Reclaiming a STALE mutex (busy, but past BUSY_STUCK_MS): the wedged
   // owner's rendering holds will never be released, so drop them — every hold
   // taken before the mutex went stale. A hold taken since is live: the list
   // commands (route, selectTokens, selectFilter) take their outer
   // hold BEFORE acquiring, and dropping it would flip rendering false in the
   // middle of the reclaiming command. model.rendering is re-derived here too,
   // not left to the caller's begin/endRendering pair: guardBg() takes no hold,
   // so a reclaim it performs would otherwise leave rendering latched true.
   if (busy) {
      const staleSince = busyAt + BUSY_STUCK_MS
      for (const [hold, at] of renderingHolds) if (at < staleSince) renderingHolds.delete(hold)
      if (renderingHolds.size === 0) model.rendering.set(false)
   }
   busy = true
   busyAt = Date.now()
   return ++busyToken
}
function release(token: number): void {
   if (token === busyToken) busy = false
}
// model.rendering is held while a command that ends in a surface paint is in
// flight (D3, S16): guard()'s landing, and the list commands that write the lane
// (or the store) BEFORE their own list render — without the hold, the
// listSurface effect would rebuild the list inside applyFilter and the command
// would rebuild it again a moment later. One TOKEN per hold rather than a depth
// count: those commands nest (selectTokens' pane follow-up is a guard()), so an
// inner release must not drop the outer hold — and a command wedged past
// BUSY_STUCK_MS never reaches its finally, so acquire()'s stale reclaim clears
// every hold taken before the mutex went stale. A depth count could only leak
// there, stranding `rendering` true and silencing every effect that waits it
// out (the self-heal guard()'s render generation gave, kept for every holder).
const renderingHolds = new Map<symbol, number>() // hold → Date.now() when taken
function beginRendering(): symbol {
   const hold = Symbol("rendering")
   renderingHolds.set(hold, Date.now())
   model.rendering.set(true)
   return hold
}
function endRendering(hold: symbol): void {
   renderingHolds.delete(hold)
   if (renderingHolds.size === 0) model.rendering.set(false)
}
// Hold rendering across one synchronous run of writes — a list command's store,
// lane and hash writes made BEFORE its own render takes its hold (S16) — and
// hand back whatever the run started, so the caller awaits the render outside
// the hold. The render itself holds on its own synchronously, before its first
// await, so the release here leaves no gap.
function holdRendering<T>(fn: () => T): T {
   const hold = beginRendering()
   try {
      return fn()
   } finally {
      endRendering(hold)
   }
}
let retryFn: (() => void) | null = null

// The picker's ★ toggle (D83, D84) moves the lane, and its Show read and
// relevance threshold (D189) buttons re-enter it, with the overlay staying
// open — the lane changes that are not picks. showList and showReader close
// the picker on every other path (a reader landing renders through showReader
// too); this flag, set only around those navigations (keepingSheet), keeps it
// on both surfaces.
let pickerStays = false

async function keepingSheet(fn: () => Promise<void>): Promise<void> {
   pickerStays = true
   try {
      await fn()
   } finally {
      pickerStays = false
   }
}

function showReader() {
   model.focus.set("reader")
   if (!pickerStays) picker.close()
}

function showList() {
   model.focus.set("list")
   if (!pickerStays) picker.close()
}

// The ONE door to "put this article on the reader surface", shared by the row
// tap (list.setup) and enterReader below — two affordances for a single act,
// which under split answer it differently unless they share a body.
//
// Split view: the reader never left. When the pane is ALREADY mounted on the
// article being asked for, "opening" it is a focus change and nothing more —
// re-rendering would tear down the mounted DOM and scroll it back to its top,
// so glancing at the list and coming back (Escape, Escape), or clicking the row
// the pane is already showing, threw away your place in a long article that had
// been on screen the whole time. The test is the MOUNTED chron AND the cursor:
// the list moves that cursor too, so landing somewhere new — or on an article
// the pane holds but nav has since left behind — is a real navigation that must
// still render.
//
// The HASH still moves. It is the URL you would copy and the key a reload
// restores from, and a focus-only re-entry that skipped it left both naming the
// LIST: Escape, Escape, reload landed you on an empty resting pane instead of
// the article that had been on screen throughout, and a copied link shared the
// lane rather than what you were reading. pushState, not replace, mirroring
// nav.goTo — goToList pushed on the way out, so back still steps the pair.
function openArticle(chron: number): Promise<void> {
   if (isSplit() && chron >= 0 && nav.currentChron() === chron && reader.mountedArticle()?.chron === chron) {
      nav.publishHash()
      persistHash(location.hash)
      showReader()
      return Promise.resolve()
   }
   return guard(() => nav.goTo(chron))
}

// The shared "go to the article surface" resolver, reused by every → reader
// transition (Escape from the list, the list's Read pill, and under
// split the Next click and → from a pane holding no article — startOrStepRight).
// Opens the reader at the current reader/selected article when there is one,
// else the lane's landing (its first unread, the row the list highlights on a
// lane entry), else its newest. Every one of these shows a body and so marks it
// read (D79: shown means read).
async function enterReader() {
   const chron = nav.currentChron()
   if (chron >= 0) return openArticle(chron)
   const anchor = await nav.listAnchor() // oldest unseen, else -1 (newest)
   return anchor >= 0 ? guard(() => nav.goTo(anchor)) : guard(() => nav.last())
}

// srr-hash is the reader's position, which a Settings address never is
// (D206): a render under Settings, whose URL holds its address,
// stores nothing.
function persistHash(hash: string) {
   if (settingsOf(hash.substring(1)) !== null) return
   lsSet(HASH_KEY, hash)
}

// The error popup is the skeleton's <dialog class="srr-dialog srr-popup">,
// shown through dialog.ts like every other dialog (D127): modal, in the top
// layer above whatever is open — a management dialog included — so its
// buttons are always reachable, and kept in the document between shows. A
// dismiss (Escape, a press outside its card, the browser's cancel) is
// closePopup; focus goes back where it was when it opened.
const POPUP: DialogOpts = {
   keep: true,
   lightDismiss: true,
   dismiss: closePopup,
   // The session prompt is not dismissable, but the browser may still close
   // it (a cancel the close-watcher rules will not let us cancel): it comes
   // straight back.
   onClose: () => {
      if (!sessionLocked) return
      showDialog(el.popup, POPUP)
      el.popupRetry.focus()
   },
}

function showError(e: unknown, retry?: () => void, label = "Retry") {
   // The session prompt owns the popup until the page reloads: nothing behind
   // an expired session can succeed, so no later failure may replace it.
   if (sessionLocked) return
   // A landing that lost its premise — a newer entry superseded it, its
   // request named a replaced instance (a 412, design §4.1), or the reader
   // aborted its page itself (a superseded search's, D88) — committed nothing
   // a retry could fix: the refresh the 412 asked for installs the new instance,
   // and the instance hook (refresh.init, below) re-routes. Every path that
   // reports comes through here: guard(), the list build, a scroll page.
   if (nav.isStaleLanding(e)) return
   el.popupText.textContent = e instanceof Error ? e.message : String(e)
   retryFn = retry ?? null
   el.popupRetry.textContent = label
   el.popupRetry.classList.toggle("srr-hidden", !retry)
   // A popup already up is rewritten in place; showing it again is a no-op.
   showDialog(el.popup, POPUP)
   ;(retry ? el.popupRetry : el.popupClose).focus()
}

function closePopup() {
   if (sessionLocked) return
   closeDialog(el.popup)
}

// The session expired (api.ts sets model.sessionExpired on a redirected or
// non-JSON answer, or a 401 — RDR-11). Every request behind the auth proxy now
// fails, and the outbox keeps its queue, so the one useful act is a reload,
// which signs in again and then flushes it. Shown once, above any dialog that
// is open, and not dismissable: Close is hidden, and Escape, a press outside
// it and the browser's cancel are all inert (closePopup); a close the browser
// makes anyway re-shows it (POPUP's onClose).
let sessionLocked = false
function showSessionExpired(): void {
   showError(new Error("Your session expired — reload to sign in again"), () => location.reload(), "Reload")
   sessionLocked = true
   el.popupClose.classList.add("srr-hidden")
}

// The transient snackbar: one line about something that already happened, with
// at most one way to answer it. Unlike showError's dialog it takes no focus and
// blocks nothing — a notice you may ignore must not interrupt reading.
// Auto-dismissing, because an offer that outlives its moment is just clutter;
// the action is a shortcut, never the only way to get somewhere.
const SNACKBAR_MS = 8000
let snackbarTimer: ReturnType<typeof setTimeout> | undefined
let snackbarAction: (() => void) | null = null

function showSnackbar(text: string, action?: { label: string; run: () => void }) {
   clearTimeout(snackbarTimer)
   el.snackbarText.textContent = text
   snackbarAction = action?.run ?? null
   el.snackbarAction.textContent = action?.label ?? ""
   el.snackbarAction.classList.toggle("srr-hidden", !action)
   el.snackbar.hidden = false
   snackbarTimer = setTimeout(hideSnackbar, SNACKBAR_MS)
}

function hideSnackbar() {
   clearTimeout(snackbarTimer)
   el.snackbar.hidden = true
   snackbarAction = null
}

async function guard(fn: () => Promise<IShowFeed>) {
   const token = acquire()
   if (token === null) return
   const hold = beginRendering()
   // Two veil classes, one progress bar: `srr-loading` is the shared top-edge
   // bar, `srr-loading-reader` additionally dims the ARTICLE — which only this
   // path may do. renderListSurface takes the first alone, because under split
   // its list render happens beside a reader that is not loading at all.
   document.body.classList.add("srr-loading", "srr-loading-reader")
   try {
      const o = await fn()
      // If this op was reclaimed as stale mid-flight (see acquire), a newer holder
      // now owns the surface — don't paint our stale result / error over it.
      // The readerChrome effect re-projects the chrome once the hold ends
      // (D126), over whatever moved while fn() awaited.
      if (token === busyToken) reader.render(o)
   } catch (e) {
      // A step into the lane's end rings the margin bell, as a disabled arrow
      // does: the chrome armed it before the end was known (nav.laneEndSide).
      // showError drops a landing that lost its premise (nav.isStaleLanding):
      // superseded by a newer entry, or its request named a replaced instance.
      const end = nav.laneEndSide(e)
      if (token === busyToken) {
         if (end !== null) reader.bumpReaderEdge(end)
         else showError(e, () => guard(fn))
      }
   } finally {
      if (token === busyToken) document.body.classList.remove("srr-loading", "srr-loading-reader")
      // endRendering flushes the deferred paints; whatever one of them throws,
      // the mutex is released.
      try {
         endRendering(hold)
      } finally {
         release(token)
      }
   }
}

// The background variant of guard(): same busy mutex, no render/error popup — a
// caller that loses the race is skipped, not queued (its next trigger retries).
// Used by the store refresh so a state swap can't interleave with navigation.
async function guardBg(fn: () => Promise<void>): Promise<boolean> {
   const token = acquire()
   if (token === null) return false
   try {
      await fn()
      return true
   } finally {
      release(token)
   }
}

// Re-resolve a reader PLACEHOLDER after its lane's mode shifted (a Show-read
// flip). A real article needs nothing here — the readerChrome effect
// re-derives its arrows and pill. A placeholder has no article to derive them
// for — and the question is what the READER shows, not whether the cursor is
// set: under split the list pane claims the cursor beside a placeholder — so
// the lane is re-entered through its own entry decision (nav.reenterLane: the
// active lane as it is, a multi-token URL-only filter included). A command,
// never an effect (S17).
function rerunPlaceholder(): Promise<void> {
   // "The reader needs re-deriving" is a LAYOUT question under split: the pane
   // is on screen with its arrows and pending pill live even while the LIST has
   // focus, so a Show-read flip made from there left both stale — a next-count
   // that no longer matched the lane, arrows armed against a lane that had moved.
   if (!layout().readerSteppable) return Promise.resolve()
   if (reader.hasArticle()) return Promise.resolve()
   return guard(() => nav.reenterLane())
}

// Toggle the current article's saved state from the reader. A local state flip
// (localStorage + the button), not a navigation — it stays off the guard mutex.
function toggleSave() {
   const chron = nav.currentChron()
   if (chron < 0) return
   nav.toggleSaved(chron)
}

// The kicker's Keep unread toggle (D97 addendum 2), over the article on
// screen: a read article is kept unread (`u`'s act, sticking until a landing
// shows it again, D79), a kept-unread one is read again. The flag is the one
// the button is painted from (nav.isShownRead), so a press always does what
// it shows. A mark, not a navigation — off the guard mutex, as ★ is, and no
// landing: a released article stays where it is, read. The button repaints
// from the overlay the mark moves (effects.ts keepUnread).
function toggleKeepUnread() {
   const chron = nav.currentChron()
   if (chron < 0) return
   nav.markRead(chron, !nav.isShownRead(chron))
}

// RDR12 — the unread total, surfaced where an installed app is actually looked
// at: the launcher badge and the tab title.
//
// The tally already exists (it is what fills every picker badge); nothing was
// reading it outside the app's own chrome, so an installed reader gave no sign
// that anything had arrived until you opened it. Scope is the All lane —
// nav.allUnread, the same tally the lane sheet's title counts (`All ×N`,
// D83), so the two can never disagree.
let unreadTotal = -1
let titleBase = "drr"

// The single writer of document.title, so the count and the surface's own name
// can never get out of step. The count LEADS: a tab title is truncated from the
// right, and a number nobody can see is not a notification.
function setTitle(base: string): void {
   titleBase = base
   document.title = unreadTotal > 0 ? `(${countBadge(unreadTotal)}) ${base}` : base
}

// The titleAndBadge effect's writer. The -1 seed above makes the FIRST total
// always write through: an app badge outlives the session that set it, so a
// launch that finds everything read is exactly when clearAppBadge must run.
function applyUnreadTotal(total: number): void {
   if (total === unreadTotal) return
   unreadTotal = total
   setTitle(titleBase)
   // Feature-detected on both sides: no Badging API (Firefox, iOS Safari) just
   // leaves the title readout, and a rejection is not worth telling anyone about.
   const badging = navigator as Navigator & {
      setAppBadge?: (n?: number) => Promise<void>
      clearAppBadge?: () => Promise<void>
   }
   void (async () => {
      try {
         if (total > 0) await badging.setAppBadge?.(total)
         else await badging.clearAppBadge?.()
      } catch {
         // An unsupported badge call must never surface as an error.
      }
   })()
}

function listTitle(): string {
   if (nav.isSearchFilter()) {
      const q = nav.searchQuery()
      // A scoped query (RDR8) names its lane here too — the tab title is the one
      // readout that survives the tab being in the background.
      const scope = nav.searchScope()
      const lane = scope ? " in " + nav.filterLabel(scope) : ""
      return (q ? `drr · Search: ${q}` : "drr · Search") + lane
   }
   const key = nav.getCurrentFilterKey()
   if (key === "") return "drr"
   return "drr · " + nav.filterLabel(key)
}

// Show the list surface and (re)render it under the current filter. Shares the
// guard() busy flag so it can't overlap an in-flight article load; on error,
// the popup's Retry re-runs it.
async function renderListSurface() {
   const token = acquire()
   if (token === null) return
   const hold = beginRendering()
   // The list centers + highlights its anchor (the article you were reading /
   // the lane's landing) on every arrival. Returning FROM THE READER
   // (back button, browser-back) commits that scroll immediately — the seed's
   // pack is warm from the article on screen; a filter change / boot arrival
   // (focus was already on the list) takes the settle-then-land-once path
   // instead. Captured before showList() moves focus to the list.
   const anchorNow = layout().focus === "reader"
   showList()
   document.body.classList.add("srr-loading")
   // Release busy + the loading veil at FIRST PAINT (skeletons / first matches),
   // not when the whole list finishes streaming — so rows are tappable while the
   // rest fills in. The finally only resets busy if first paint never happened
   // (an error before onInteractive), so a reader-open that grabs busy during the
   // fill window is not stomped when show() finally resolves.
   let interactive = false
   const onInteractive = () => {
      if (interactive) return
      interactive = true
      try {
         endRendering(hold)
      } finally {
         if (token === busyToken) document.body.classList.remove("srr-loading")
         release(token)
      }
   }
   try {
      await list.show(anchorNow, onInteractive)
   } catch (e) {
      showError(e, () => void renderListSurface())
   } finally {
      // onInteractive is idempotent (its own `interactive` latch), so the
      // never-painted case is just "call it now" rather than a second copy of
      // the release path guarded by the same condition.
      onInteractive()
      searchUI.syncSearchBar()
   }
}

// The re-layout every pane geometry change ends with — the grip's settle, the
// pane controls' toggle button, the `L` key, and a window resize once it has
// settled (pane.ts re-clamps the width, D148). It is the TAIL of the
// breakpoint handler and nothing more: a pane resize or a hide crosses no
// breakpoint, so the scroller, the surface visibility and the cursor ownership
// are all already correct — only the list's measured row heights are stale,
// because rows re-wrap at a new width.
//
// ONE body, because a second copy of a re-layout tail drifts: its callers differ
// in what they have already established (the `L` key is gated on isSplit before
// it gets here, initPane's onSettle is not), and that difference is exactly what
// a hand-copied version quietly loses.
//
// It re-lays out only when the list's geometry actually moved: the breakpoint or
// the pane's width. A pure hide/show keeps both — a hidden pane stays laid out
// at its real width, which is the whole point of hiding it with visibility
// rather than display:none — so rebuilding there threw away the very scroll
// position that design exists to keep. The width counts only in split: off it
// the list spans the window and no pane width moves a row, so the re-clamp a
// phone's rotation makes (pane.ts's resize settle, D148) rebuilds
// nothing.
let laidOutFor = ""
const paneGeometry = (): string => (isSplit() ? `true:${appliedPaneW()}` : "false")
function relayoutPane(): void {
   const geometry = paneGeometry()
   if (geometry === laidOutFor) return
   const crossedIn = isSplit() && !laidOutFor.startsWith("true:")
   laidOutFor = geometry
   list.invalidate()
   if (layout().focus === "reader") {
      // followCursor rebuilds the PANE beside the article; off split there is no
      // pane to rebuild and the reader owns the whole window.
      if (isSplit()) followListCursor()
   } else {
      // A crossing INTO split with the list focused: the pane beside the list
      // rests (the restingPane effect paints the placeholder for an empty pane;
      // a pane holding an article of another lane is rested once the list is
      // built — restPaneOnLaneChange). Nothing lands, nothing is marked.
      const built = renderListSurface()
      if (crossedIn) void built.then(restPaneOnLaneChange)
   }
}

// A rebuild list.followCursor starts is a list build like the other two
// (renderListSurface, the listSurface effect): the search bar re-syncs after it,
// or a search pane built this way — a split deep link, a widened search reader
// — shows its hits with no bar above them.
function followListCursor(): void {
   const build = list.followCursor()
   if (build) void build.then(searchUI.syncSearchBar)
}

// Commit the LIST surface's hash (`#!tokens`, no position) into history AND the
// reload-restore key in ONE act — the two must always name the same thing, or a
// reload lands somewhere the URL never showed (the desync class openArticle's
// comment documents). Every list-hash writer routes through here; search-ui
// gets it as a dep. Under a Settings address it writes neither, as nav's
// writer does not (route.ts updateHash): the reader's position stays in the
// entry beneath Settings' (D206).
function commitListHash(push: boolean): void {
   if (holdsSettings()) return
   const h = "#" + nav.tokensSuffix()
   history[push ? "pushState" : "replaceState"](null, "", h)
   persistHash(h)
}

// Does this hash route to the READER surface? A numeric position does (a deep
// link or a restored reading position); anything else — empty, or `!tokens` —
// is the list at that filter.
function routesToReader(hash: string): boolean {
   const pos = nav.hashPos(hash)
   return pos !== "" && nav.isPosInt(pos)
}

// Does the URL hold a Settings address (D206)? Its entries are
// the Settings page's, never the reader's.
const holdsSettings = (): boolean => settingsOf(location.hash.substring(1)) !== null

// The hash the reader routes: the URL's, or, while the URL holds a Settings
// address, the stored position beneath it (D206).
function readerHash(): string {
   return holdsSettings() ? lsGet(HASH_KEY).substring(1) : location.hash.substring(1)
}

// The Settings address the boot found in the URL (bootHash), opened once the
// reader's first route is done, over the hash the reader booted on; null for
// any other hash.
let bootSettings: SettingsAddress | null = null
let bootReader = ""

// The hash the first route() takes. Foreign hashes (OAuth implicit-flow tokens
// an auth provider in front of the app injected — OIDC implicit-flow
// fragments and the like) are dropped so the page lands on the user's last
// position instead of the latest article; drr hashes are `[integer][!tokens]`
// or `!tokens`. An empty hash restores the stored one. A Settings address (a
// reload, a bookmark, D206) is kept, not dropped: the reader boots
// on its stored position and Settings opens at the address after the first
// route. A reload's entry is one the page wrote, left as it is, the reader's
// entry still beneath it; a bookmark's (or a typed address's) becomes the
// reader's entry, and Settings pushes the address above it, so Back returns to
// the reader.
function bootHash(): string {
   let hash = location.hash.substring(1)
   bootSettings = settingsOf(hash)
   if (bootSettings !== null) {
      const stored = lsGet(HASH_KEY)
      if (!settings.isSettingsEntry(history.state))
         history.replaceState(null, "", stored !== "" ? stored : location.pathname + location.search)
      bootReader = stored
      return stored.substring(1)
   }
   const posPart = nav.hashPos(hash)
   if (posPart && !nav.isPosInt(posPart)) {
      history.replaceState(null, "", location.pathname + location.search)
      hash = ""
   }
   if (!hash) hash = lsGet(HASH_KEY).substring(1)
   return hash
}

// The URL's hash moved (a link, the address bar, Back and Forward)
// (D206). A Settings address goes to the page with the hash the
// URL left, the reader's beneath it. A reader hash while Settings is open
// leaves it first, after its leave check: a check that keeps it routes
// nothing (the page pushes its address back). A step from a Settings address
// back onto the reader's own hash, the one the page remembered when it opened
// (Back past Settings' first entry, Back to reading), routes nothing either:
// the reader is still there, as it was, and srr-hash (every tab's) is not
// asked.
async function onHashChange(e: Event): Promise<void> {
   const hash = location.hash.substring(1)
   const old = oldHash(e)
   const at = settingsOf(hash)
   if (at !== null) return settings.showAddress(at, readerLeft(old))
   if (settings.isSettingsOpen() && !(await settings.leaveSettings())) return
   if (old !== null && settingsOf(old) !== null && settings.isReaderReturn(asHash(hash))) return
   return route(hash)
}

// The fragment this hashchange left (no `#`), or null for a synthetic event,
// which carries no URLs.
function oldHash(e: Event): string | null {
   if (!(e instanceof HashChangeEvent)) return null
   const i = e.oldURL.indexOf("#")
   return i < 0 ? "" : e.oldURL.substring(i + 1)
}

// A fragment as location.hash spells it: "" for none.
const asHash = (frag: string): string => (frag === "" ? "" : "#" + frag)

// The reader's hash beneath a Settings address a hashchange arrived at, from
// the fragment it left: that one, or, when it left another Settings address
// (or the event carries no URLs), the stored position.
function readerLeft(old: string | null): string {
   return old !== null && settingsOf(old) === null ? asHash(old) : lsGet(HASH_KEY)
}

// Hash → surface. A numeric position routes to the reader (deep-link or restored
// reading position); anything else (empty, or just `!tokens`) is the list at
// that filter. A Settings address is the Settings page's (D206):
// it opens there, or moves there when open, and the reader stays where it is.
async function route(hash: string) {
   const at = settingsOf(hash)
   if (at !== null) return settings.showAddress(at)
   // The lightbox is a modal over the reader, so nothing in the UI can navigate
   // while it is up — but the BROWSER's back/forward can, and an enlarged image
   // left hanging over a different article is a lie. Every routed change closes
   // it (a no-op when it isn't open), which also hands focus back before the
   // article it belongs to is replaced.
   lightbox.close()
   // A URL-driven filter change (hashchange / back-forward) also supersedes any
   // pending debounced query — see selectFilter.
   searchUI.clearSearchDebounce()
   if (routesToReader(hash)) {
      await guard(() => nav.fromHash(hash))
      // Split view: deliberately no list call here — model.cursor moved inside
      // guard(), and the listRows effect (effects.ts) calls followListCursor at
      // endRendering, whose not-yet-built fallback is show(true), so a deep
      // link/restore already builds the list pane beside the article.
      return
   }
   const tokens = nav.parseHashTokens(hash)
   const beforeLane = model.laneTokens()
   // Held across the lane write until renderListSurface takes its own hold — S16.
   await holdRendering(() => {
      nav.applyFilter(tokens)
      // Canonicalize the URL (boot may restore an empty location.hash from
      // localStorage) without growing history.
      commitListHash(false)
      return renderListSurface()
   })
   // A history step onto ANOTHER lane's list entry is that lane's pick made by
   // the browser: under split the pane rests the same way a pick rests it. Back
   // onto the lane already applied is Escape made by the browser, and keeps the
   // pane's article like Escape does (RDR-27). A pane showing nothing (a boot, a
   // reload) is the restingPane effect's: it paints the placeholder, nothing lands.
   if (!arrayEqual(beforeLane, model.laneTokens())) await restPaneOnLaneChange()
}

// Return to the list from the reader (back button / two-finger cycle / filter
// pick). pushState so browser-back from the reader still works; the list
// re-centers on the article you were reading (see renderListSurface).
async function goToList(push: boolean) {
   // Bail BEFORE mutating history/localStorage: renderListSurface also checks
   // the mutex, but the pushState/persistHash below would already have rewritten
   // the URL to a filter the dropped render never painted, desyncing URL from view.
   if (held()) return
   commitListHash(push)
   await renderListSurface()
}

// Apply an explicit token LIST and land on the list. The multi-token front door,
// which search-ui needs for a scoped query (RDR8: `q:<query>` + one lane token);
// selectFilter below is the single-token one every picker row and cycle uses.
// `enter`: a pick of the lane already shown, an explicit entry (design §7.2)
// that re-enters it; any other apply of the lane shown keeps its view (RDR-27,
// 5f-a).
async function selectTokens(tokens: string[], enter = false) {
   // Bail BEFORE applyFilter/goToList: goToList drops on a held mutex, but
   // applyFilter would already have mutated nav.filter (and goToList's pushState
   // the URL) for a render that never ran. Dropping the whole handler keeps
   // filter+URL+view consistent — same mutex discipline as guard() for reader actions.
   if (held()) return
   // Any explicit filter change cancels a still-pending debounced search query;
   // otherwise typing then leaving search (✕ / Escape / the magnifier, but also a
   // feed-menu pick or a two-finger/arrow cycle, which all land here) within
   // the debounce window lets the stale applySearchQuery fire ~200ms later and
   // bounce the list back into search. Typing itself never routes through here.
   searchUI.clearSearchDebounce()
   await holdRendering(() => {
      if (enter) nav.applyFilter(tokens, { enter: true })
      else nav.applyFilter(tokens)
      return goToList(true)
   })
   await restPaneOnLaneChange()
}

// Under split, the pane beside the list RESTS after a lane change made on the
// list (D79: a lane entry shows no article; the split pane's follow-up landing
// of D33 is gone). A pane showing nothing is the restingPane effect's: it paints
// the new lane's not-started placeholder (nav.restingState → reader.renderResting)
// and nothing lands. That effect never fires for a pane still showing an article
// of the lane just left — readerLive stays true, the list does not re-seed the
// cursor, and ←/→ would step from a non-member in id order — so the commands
// that create that condition rest it here: a pick (selectTokens), a list hash
// onto another lane (route) and a crossing into split (relayoutPane). An effect
// may not navigate or paint over a live reader (S17); this is a command, and it
// never navigates, never writes a hash and never moves focus.
//
// A pane whose article the new lane still holds keeps it (RDR-27's "back onto
// the lane keeps the pane's article"): membership is asked of the lane's view
// once the placeholder's request has opened it. Otherwise the pane is painted
// with the placeholder and the cursor seated on the lane's anchor — the seat
// the list's own rebuild declined while the live pane held the cursor
// (list.mayClaimCursor), so the rebuilt rows carry the highlight Next will open
// (enterReader → that cursor) — after which the effect owns the pane. A lane
// with no anchor clears it (nav.select(-1, -1)). On the phone none of this
// runs: the reader is hidden.
//
// SEARCH is exempt: a query is typed WHILE reading, and a pane that followed it
// would jump on every keystroke (§7.5 keeps the exemption). The pane stays
// where it is, member of the result or not. A non-match is no row of the
// result: from it ← has nothing and → is the newest match (nav.stepFrom;
// D196, amending D88).
//
// The placeholder is a request (the view's first page). When it fails the pane
// is left as it is: the list asked the same question and reports its own
// failure with its Retry, which a second popup here would replace — and a
// request that lost its premise (an instance change) is nobody's error. Nothing
// escapes: every caller runs this un-awaited or awaits it last.
async function restPaneOnLaneChange(): Promise<void> {
   if (!isSplit() || nav.isSearchFilter() || !reader.hasArticle()) return
   let o: IShowFeed
   try {
      o = await nav.restingState()
   } catch {
      return
   }
   const mounted = reader.mountedArticle()
   if (mounted && nav.isMember(mounted.chron)) return
   // The view is open (restingState opened it): listAnchor answers from it. A
   // lane replaced meanwhile whose open fails rejects here too; same answer.
   let anchor: number
   try {
      anchor = await nav.listAnchor()
   } catch {
      return
   }
   const feed = anchor >= 0 ? nav.cardFeed(anchor) : -1
   reader.renderResting(o)
   if (feed >= 0) nav.select(anchor, feed)
   else nav.select(-1, -1)
}

// `pick`: a picker row, an explicit entry (design §7.2) — the lane already
// shown is re-entered (5f-a). The W/S cycle and the two-finger swipe step to
// another lane, so they pass none.
async function selectFilter(token: string, pick = false) {
   if (held()) return
   const tokens = token === "" ? [] : [token]
   await selectTokens(tokens, pick && arrayEqual(tokens, model.laneTokens()))
}

// A picker pick's token list (D84). On a saved lane the picker is its saved
// face and a pick narrows the saved set: the title ("") picks the plain queue,
// a row that row's saved set — `[~saved, <token>]`. On every other lane a
// pick is the lane itself, as selectFilter spells it.
function pickTokens(token: string): string[] {
   if (nav.getCurrentFilterKey() === nav.SAVED_TOKEN) return token === "" ? [nav.SAVED_TOKEN] : [nav.SAVED_TOKEN, token]
   return token === "" ? [] : [token]
}

// The header ★'s target (D84, "★ is a modifier on the lane"): a saved lane
// goes back to its scope — the plain queue to All; a single feed or tag lane
// to its own saved set; All, a watch or category lane (no saved count a rule
// or a branch could show, D136), a search and every other spelling
// to the plain queue.
function savedToggleTokens(): string[] {
   if (nav.getCurrentFilterKey() === nav.SAVED_TOKEN) {
      const scope = nav.savedScope()
      return scope === "" ? [] : [scope]
   }
   const lane = model.laneTokens()
   if (lane.length === 1 && !nav.isWatchKey(lane[0]) && !nav.isCategoryKey(lane[0]) && !nav.isSearchFilter())
      return [nav.SAVED_TOKEN, lane[0]]
   return [nav.SAVED_TOKEN]
}

// The unread (catch-up) toggle — the lane sheet's "Show read" button, the
// mode's one door (D207). The flip is a write (model.unreadOnly,
// nav's); the list, the reader's chrome, the badge and the open picker follow
// it. A reader PLACEHOLDER is the one thing an effect cannot re-derive — it
// takes a lane switch, whose landing renders through showReader: made from
// the open sheet, it keeps the sheet up, as ★ does (keepingSheet).
function toggleUnseenOnly() {
   nav.setUnreadOnly(!nav.isUnreadOnly())
   void keepingSheet(rerunPlaceholder)
}

// The relevance threshold's step (D189), from the lane sheet's button and the
// `t` key alike: reconciled as a Show-read flip is: nav re-enters the lane,
// the effects follow the atom, and a reader placeholder is re-derived, the
// sheet staying open.
function cycleTier() {
   nav.cycleMinTier()
   void keepingSheet(rerunPlaceholder)
}

// The `1`–`4` keys' threshold, set outright rather than stepped
// (D219), and reconciled as cycleTier's step is. The threshold
// already in effect is no change: nav would not re-enter the lane, and the
// placeholder needs nothing re-derived.
function setTier(t: number) {
   if (nav.minTier() === t) return
   nav.setMinTier(t)
   void keepingSheet(rerunPlaceholder)
}

// A modal over the reader (the picker, the image lightbox, the player view, any
// <dialog>) owns input while up. A dialog's keys never reach app.ts
// (dialog.ts); this is for the touch input the document's gesture machine
// hears from its backdrop.
const overlayUp = () => picker.isOpen() || lightbox.isOpen() || player.isViewOpen() || topDialog() !== null

// Two-finger vertical swipe = step the filter. In the reader, cycle to the next
// lane's not-started placeholder (nav.cycleFilter, the same landing a picker
// pick makes from the reader); on the list, re-filter the list to the next entry.
function onCycle(dir: number) {
   // The two-finger cycle gesture must not re-filter the list that sits under
   // an open overlay (same input-leak class as the keyboard and
   // one-finger-swipe guards).
   if (overlayUp()) return
   if (nav.getFilterEntries().length <= 1) return
   // cycleToken steps relative to cycleOriginKey (a single tagged-feed filter
   // cycles by its tag) and skips ★ Saved / empty-of-unread lanes, so the list and
   // the reader share one rotation. Synchronous, as peekLane is (the unread badges
   // are idx-derived): the list re-filters in place to the token, selectFilter's
   // own busy guard serializing the apply; the reader's cycleFilter reads it inside.
   if (layout().focus === "list") void selectFilter(nav.cycleToken(dir))
   else void guard(() => nav.cycleFilter(dir))
}

// Each step/cycle key has an arrow + letter alias; define the action once and
// point both keys at it. step toward a dead edge rings the reader margin bell;
// cycle is a no-op when the filter rotation has a single entry.
// stepLeft/stepRight back the reader KEYMAP alone (ArrowLeft/a, ArrowRight/d) —
// touch prev/next is the pager's and commits through pagerCommit below, and the
// toolbar's prev/next buttons have their own listeners (they are `disabled` at a
// dead edge, so they never need the bell). They act only on the reader surface.
// The picker overlay can be open OVER the reader (the lane capsule's name opens
// it on both surfaces, focus stays on the reader), so a key pressed under it must
// be inert too — a bare focus check no longer covers it now that the picker isn't
// list-only.
// Gating on the record's readerSteppable additionally makes them a clean no-op on
// a list with no live pane beside it.
// The image lightbox is the same class of overlay: it covers the reader while a
// content image is enlarged, so it must not step the article behind. (Its key
// input is already swallowed at the capture phase — lightbox.ts onKey — so that
// flag is belt to this brace; pagerCommit mirrors both guards for the drag.)
// "The reader is steppable" is a LAYOUT question under split, where the pane is
// live beside the list and its prev/next buttons stay enabled on both surfaces:
// a key must reach the same article the button beside it does, or ← / → go dead
// on the list surface while the arrows a centimetre away still work.
const stepLeft = () => {
   if (!layout().readerSteppable || overlayUp()) return
   return el.prev.disabled ? reader.bumpReaderEdge("prev") : guard(() => nav.left())
}
const stepRight = () => {
   if (!layout().readerSteppable || overlayUp()) return
   return el.next.disabled ? reader.bumpReaderEdge("next") : startOrStepRight()
}
// Next / → / `d` STEP the cursor everywhere except a split-view pane holding NO
// article, where the same affordance is "start reading" — the placeholder's own
// copy ("Tap Next to start reading"). A placeholder is built for a cursor of -1,
// from which a →-step resolves the FIRST match itself — but under split it sits
// beside a list that has already seeded that shared cursor at the lane's anchor
// (a reader-side lane switch lands the placeholder with the reader focused and
// the list rebuilds beside it; the resting pane sits beside a list from the
// start), so nav.right() would land one PAST it: the panel offers the backlog,
// opens its SECOND article, and marks the first read behind you. enterReader
// resolves the same answer Escape and a row tap give: the row the list is
// highlighting as the panel says this. Off split the cursor is usually -1 and
// nav.right() would resolve the landing itself — but a split-to-narrow crossing
// keeps the seed the list left (relayoutPane resets nothing for a placeholder),
// so the gate is the physical one on EVERY layout: "the surface holds no
// article", and enterReader answers it (the seeded row, else the landing).
//
// Not which panel painted it: a lane entry's placeholder and the resting pane
// are the same panel, and routing on which of the two it was only moves the
// skip from one to the other.
function startOrStepRight(): Promise<unknown> | undefined {
   return reader.hasArticle() ? guard(() => nav.right()) : enterReader()
}
// The pager's committed drag: the SAME guarded step the keyboard uses. Success
// is "the cursor moved" — resolve() commits pos only on success, guard() owns
// its own error popup, and a busy mutex returns without stepping — so an
// unchanged chron covers busy AND failure with one signal, and the pane knows
// to snap back. The overlay guards mirror stepLeft/stepRight's: a drag that
// somehow ends under the picker/lightbox must not step the reader beneath.
// The finally is NOT redundant with reader.ts consuming the flag on read: the
// consume bounds a stale "slide" to one render, this clears it when the step
// produces NO render at all (guard() skipped it on a busy mutex, or it
// rejected). Neither covers the other's case — see reader.ts entryTransition.
// Not split-relaxed, deliberately: pagerStart stands the drag down entirely
// under split (gestures.ts — an unclipped slide would cross the list pane), so
// this is only ever reached from the single-surface layout, where "reader" is
// the only view a drag can start in.
async function pagerCommit(side: "prev" | "next"): Promise<boolean> {
   if (layout().focus !== "reader" || overlayUp()) return false
   const before = nav.currentChron()
   // A forward drag from a placeholder is a start, not a step (startOrStepRight):
   // it may open the very article the cursor is seeded on, so "the cursor moved"
   // is not its success signal — "an article is now on screen" is.
   const hadArticle = reader.hasArticle()
   reader.setEntryTransition("slide")
   try {
      await (side === "prev" ? guard(() => nav.left()) : startOrStepRight())
   } finally {
      reader.setEntryTransition(null)
   }
   return nav.currentChron() !== before || (!hadArticle && reader.hasArticle())
}

const KEY_ACTIONS: Record<string, () => void> = {
   ArrowLeft: stepLeft,
   a: stepLeft,
   ArrowRight: stepRight,
   d: stepRight,
   // The cycle keys reach this map only with the reader focused (the list
   // consumes them first, below), where onCycle IS the reader's lane change.
   ArrowUp: () => onCycle(-1),
   w: () => onCycle(-1),
   ArrowDown: () => onCycle(1),
   s: () => onCycle(1),
   q: () => guard(() => nav.first()),
   e: () => guard(() => nav.last()),
   b: () => !el.save.disabled && toggleSave(),
   // The playlist toggle's keyboard path (parity with b-for-save): the article's
   // first enclosure, via the chip's own click; no enclosure = quiet no-op.
   p: () => player.queueKey(),
   // Mark the article on screen unread (spec §5.2) — the mark menu's second
   // item, here without the pointer; nav no-ops without an article.
   u: () => nav.markCurrentUnread(),
   // Summary ⇄ Original on a summarized article (D156), the byline's
   // Summary toggle without the pointer (D168); a no-op on any other.
   r: () => reader.flipSummary(),
   // Text size, one step of the reading preferences' scale (reading.ts; the
   // pointer home is Settings › Reading). `=` rides with `+`
   // because it is the same key unshifted on most layouts.
   "+": () => stepSize(1),
   "=": () => stepSize(1),
   "-": () => stepSize(-1),
   f: () => {
      if (!el.openOriginal.getAttribute("href")) return
      el.openOriginal.dispatchEvent(
         new MouseEvent("click", { bubbles: true, cancelable: true, ctrlKey: true, metaKey: true }),
      )
   },
}

async function init() {
   if (refuseIfFramed(window, document.body)) return
   // The popup's own controls, before anything can fail: a boot the server
   // refuses and a session that expired before the boot both end in this
   // popup, and its button is the one way out (an installed app has no browser
   // reload). Escape and a press outside it are dialog.ts's (POPUP).
   el.popupClose.addEventListener("click", closePopup)
   el.popupRetry.addEventListener("click", () => {
      closePopup()
      if (retryFn) retryFn()
   })
   // The reading preferences write CSS properties the reader's first paint
   // depends on, so they land before anything renders (a device-local read;
   // it never throws).
   initReading()
   // Read once the stored shape is settled (the HASH_KEY restore is one of its
   // readers) and before the layout's first paint: a hash that routes to the
   // reader boots with the READER holding focus, so a phone restoring a reading
   // position never flashes the list's chrome while the article loads.
   const hash = bootHash()
   // The URL this read saw. The hashchange listener only exists once init is
   // done, so a hash that moves while the store loads is routed by the boot
   // itself (below) — never overwritten by it.
   const bootLocation = location.hash
   if (routesToReader(hash)) model.focus.set("reader")
   // Split view (two-pane desktop): learn the breakpoint, then register the
   // layout record's DOM writer at once — before data.init() — so the first
   // paint already carries body.srr-split. layout.ts is the only writer of the
   // layout's body classes and of both hosts' `hidden` from here on.
   initSplit()
   initLayout({ listView: el.listView, article: el.article })
   // The list's scroller follows the BREAKPOINT and nothing else — keyed on
   // model.split alone, never on the whole layout record, or every focus change
   // would swap the scroller and reset the controls' scroll baseline. The reset
   // names no surface: a crossing moves both, so both baselines and both
   // surfaces' controls start over.
   effect(() => {
      list.setScroller(model.split() ? elementScroller(el.listView) : windowScroller())
      gestures?.resetScroll()
   })
   // Crossing INTO split the PANE owns the cursor: it keeps its article across
   // the crossing, while below the breakpoint the list legitimately claimed the
   // cursor (a search rebuild seats it on the newest hit). Re-seat it on the
   // mounted article in the crossing's OWN flush — this effect is created before
   // the derived-paint table, and effects run in creation order — so the chrome
   // and the list rows see one cursor, once.
   onChange(
      () => model.split(),
      (on) => {
         if (!on) return
         const mounted = reader.mountedArticle()
         if (mounted && nav.currentChron() !== mounted.chron) nav.select(mounted.chron, mounted.feedId)
      },
   )
   // Who owns the shared cursor when the list rebuilds (list.mayClaimCursor).
   list.setCursorOwner(() => layout().readerLive)
   // The pane's width + visibility (pane.ts), including the floating toggle
   // button, which pane.ts wires and keeps labelled. Every committed change ends
   // in the shared re-layout tail above.
   initPane({ onSettle: relayoutPane })
   // The first route builds the list at the geometry initPane just restored.
   laidOutFor = paneGeometry()
   // A breakpoint crossing. The classes, both hosts, the scroller, the resting
   // pane and the cursor re-seat (above) have all re-derived by the time this
   // runs — split.ts writes the model before notifying. What is left is command
   // work: close an open picker (a crossing is a surface-changing gesture, like
   // Escape or a filter pick) and the shared re-layout tail, which rebuilds what
   // the new layout needs without re-routing (a re-route would re-render the
   // article).
   onSplitChange(() => {
      picker.close()
      relayoutPane()
   })
   // First run (no stored preference) defaults to unread-only — a new reader opens
   // on just what's unread. An explicit choice persists as "1"/"0" via
   // setUnreadOnly, so a user who turns it off stays off; only a never-set key
   // trips this default. Before data.init(): the landing list boot sends beside
   // the state carries `unread` (design §4.4).
   if (lsGet(UNREAD_ONLY_KEY) === "") nav.setUnreadOnly(true)
   // The mark queue (spec §5.4): load drr-outbox and start a flush if anything is
   // queued, before the landing list waits on it to drain (design §5.3).
   outbox.init()
   // Before the first request, so a boot that meets an expired session prompts.
   onChange(
      () => model.sessionExpired(),
      (expired) => {
         if (expired) showSessionExpired()
      },
   )
   // A later poll that meets a newer API version shows the boot's Reload prompt
   // (D88, D196); refresh.ts raises it once.
   onChange(
      () => model.readerOutdated(),
      (msg) => {
         if (msg !== "") showError(new Error(msg), () => location.reload(), "Reload")
      },
   )
   // The boot (design §4.4): GET /api/state — the request the shell's preload
   // warmed — and, when this device knows the instance, the landing list and
   // article beside it, memoized for the first route() below.
   try {
      await data.init(nav.bootLanding(hash))
   } catch (e) {
      // A reader older than the server says so (TooNewError's message); either
      // way the one fix is a reload.
      showError(e, () => location.reload(), "Reload")
      return
   }

   // Hand the extracted controllers what they need from the orchestrator (the
   // house DI pattern — see list.setup / picker.setup / setupGestures). None of
   // them imports app.ts, so these calls are the ONLY direction the coupling
   // runs. reader + menus here, search-ui down with the search bar it wires —
   // every one of them before route() paints the first surface.
   reader.setup({
      showReader,
      persistHash,
      setTitle,
      // Read lazily: gestures is wired further down, after list.setup. The
      // reader's own surface only: under split a landing must not reset the
      // list pane's compaction class.
      resetScroll: () => gestures?.resetScroll("reader"),
      clearSearchDebounce: searchUI.clearSearchDebounce,
   })
   // RDR16 — the mini-player. reader.ts drives the relocation seam directly
   // (it owns the render path); what the player needs from the orchestrator is
   // the ability to route back to an episode's article, and a way to hand a
   // position to FEB2's store without importing reader.ts.
   player.setup({
      // The player drops an entry of another instance before it asks (design
      // §4.3), so the id names an article of the live one.
      openArticle: (id) => {
         void (async () => {
            // The exact jump, not goTo: the bar names ONE article, and goTo's
            // filter snap showed a neighbor whenever the active lane could not
            // address it (another tag, ★ Saved, or its own lane under unread-only).
            await guard(() => nav.goToArticle(id))
            // The landing may have CHANGED the filter — the one player path
            // that can exit search mode. Under split nothing else re-derives
            // the pinned bar (the pane never closes), so it would stay up with
            // the dead query.
            searchUI.syncSearchBar()
         })()
      },
      rememberPosition: reader.rememberPosition,
      readPosition: reader.readPosition,
   })
   menus.setup({
      showError,
      showSnackbar,
      hideSnackbar,
   })
   // The full-page Settings view (D206): its header's readout, the menu
   // footer's (picker.renderStatus). It holds no reader setting the reader
   // must reconcile: the list filters are the lane sheet's (D207).
   settings.setup({
      status: () => {
         const box = document.createElement("div")
         picker.renderStatus(box)
         return box
      },
   })
   // A digest edition's action shares mark all read's Undo snackbar (D167).
   digestRead.setup({ showSnackbar, hideSnackbar })
   // The management dialogs' outcome notice is the snackbar (no action).
   setNotice((text) => showSnackbar(text))

   // The filter picker overlay: a pick closes it and routes per surface — from
   // the list, selectTokens re-filters the LIST in place (pushes the #!filter
   // history entry; you land back on the headlines under the new lane, and
   // under split the pane rests — restPaneOnLaneChange); from the reader,
   // switchTokens stays IN the reader on the picked lane's not-started
   // placeholder (cursor -1, Next armed with the backlog, nothing marked — D79;
   // the same landing as the W/S / two-finger filter cycle, see onCycle), with
   // no follow-up to make. The token list is pickTokens's: the lane itself, or
   // on the saved face that row's saved set (D84). ✕ / Escape just close it —
   // the surface underneath never moved. Its strip keeps the three list
   // filters (D207); every other setting lives in Settings (D206).
   picker.setup(el.picker, {
      onSelect: (token) => {
         picker.close()
         const tokens = pickTokens(token)
         if (layout().focus === "reader") void guard(() => nav.switchTokens(tokens))
         // A pick is an explicit entry (design §7.2): the lane already shown is
         // re-entered (5f-a), as selectFilter's `pick` spells it.
         else void selectTokens(tokens, arrayEqual(tokens, model.laneTokens()))
      },
      onClose: () => picker.close(),
      // The header "Show read" toggle: flip unread-only and reconcile the surface
      // under the overlay (the picker re-renders its own rows). The overlay stays
      // open so you keep browsing feeds in the new mode.
      onToggleShowRead: toggleUnseenOnly,
      // The strip's relevance threshold: one step, the overlay staying open.
      onCycleTier: cycleTier,
      // The header's ★ (D83, D84): move the lane to savedToggleTokens's target,
      // the overlay staying open — the same routing as a pick, minus the close.
      onToggleSaved: () =>
         keepingSheet(async () => {
            const tokens = savedToggleTokens()
            if (layout().focus === "reader") await guard(() => nav.switchTokens(tokens))
            else await selectTokens(tokens)
         }),
   })

   // The list opens an article in the reader through the same guard mutex as
   // every other navigation. The scroll pair resyncs the controls' compaction
   // baseline after the list's programmatic scrolls — the list's own (under
   // split, the reading column's compacted controls stay as they are while the
   // pane beside them pages): a jump restores the list's controls, a trim's or
   // a prepend's compensation keeps them as they are (list.ts ScrollSync).
   list.setup(
      el.listView,
      (chron) => void openArticle(chron),
      { reset: () => gestures?.resetScroll("list"), rebase: () => gestures?.rebaseScroll("list") },
      // A scroll-paging failure (a failed /api/list page: a network drop, a
      // timeout, a 5xx) surfaces here; the retry rebuilds the list at the
      // current anchor, same recovery as a failed initial render.
      (e) => showError(e, () => void renderListSurface()),
   )

   el.prev.addEventListener("click", () => guard(() => nav.left()))
   // Next shares startOrStepRight with the keyboard's → / `d` (stepRight): a
   // step, or from a split pane holding no article the "start reading" act that
   // opens the highlighted row.
   el.next.addEventListener("click", () => void startOrStepRight())
   // The mark menu rides the reader's next pill as a secondary gesture — its
   // only anchor; see menus.markMenuItems.
   menus.bindMarkMenu(el.next)
   // ··· (the phone list's left edge, the split pane's controls) opens the
   // anchored settings menu: search · mark all read · Settings…, with the
   // status readout as its footer.
   el.settings.addEventListener("click", () => menus.openSettingsMenu())
   // The lane capsule (D97, both surfaces): its name opens the picker overlay,
   // and the surface-aware onSelect above re-filters the list from the list
   // and keeps a reader pick in the reader. Its right-click / long-press stays
   // the browser's own menu (deliberately not a mark-menu anchor — see
   // menus.markMenuItems). The ‹ › edges (a fine pointer's) are W and S under
   // the mouse: onCycle, so the same routing and the same overlay gate.
   el.laneName.addEventListener("click", () => picker.open())
   el.lanePrev.addEventListener("click", () => onCycle(-1))
   el.laneNext.addEventListener("click", () => onCycle(1))
   // Dragging the capsule sideways steps the lane through the same onCycle, so
   // the overlay gate and the list/reader routing are the keys' own.
   bindLaneSwipe(el.lane, {
      peek(dir) {
         const token = nav.peekLane(dir)
         if (token === null) return null
         return { label: nav.filterLabel(token), count: nav.laneCount(token), feedId: nav.feedIdOf(token) }
      },
      step: (dir) => onCycle(dir),
      reducedMotion: prefersReducedMotion,
   })
   el.back.addEventListener("click", () => void goToList(true))
   // The list's Read pill (right edge) is the tap counterpart of Escape on the
   // list: enter the reader at the article you were reading (enterReader resolves
   // current → oldest-unseen → newest), mirroring the reader's back-to-list button.
   el.openReader.addEventListener("click", () => void enterReader())
   // capture: error events don't bubble (see collapseBrokenMedia)
   el.content.addEventListener("error", collapseBrokenMedia, true)
   // In-page fragment links (footnotes, ToC entries) scroll instead of
   // navigating — location.hash is the reader's router, not the article's.
   el.content.addEventListener("click", handleFragmentClick)
   // A digest's story links (the article route, `#<id>`) open that article in
   // place, through the hashchange below (D159).
   el.content.addEventListener("click", handleRouteClick)
   // Bare content images open in the lightbox (RDR7). Delegated, like the three
   // above: the content host's children are replaced on every navigation, so a
   // per-image handler would be re-bound on every render. Registered AFTER the
   // link handlers so a linked <img> is resolved as a link first — the
   // lightbox skips anything inside an <a href> anyway.
   el.content.addEventListener("click", lightbox.handleContentClick)
   el.snackbarAction.addEventListener("click", () => snackbarAction?.())
   // Search lives in the settings menu (the "Search articles…" row → enterSearch);
   // the `/` key still toggles it on the list. search-ui.setup wires the pinned
   // search bar's own input (debounced live query, Enter applies immediately,
   // Escape / ✕ leave search) and owns the debounce timer.
   searchUI.setup({
      selectTokens,
      commitListHash,
   })
   el.save.addEventListener("click", () => !el.save.disabled && toggleSave())
   el.keepUnread.addEventListener("click", () => !el.keepUnread.disabled && toggleKeepUnread())
   el.summaryToggle.addEventListener("click", () => reader.flipSummary())

   // (There was a "pins-purged" listener here. It reset the pin registry after
   // the SW's gen-change purge of the PINNED bucket — but `gen` was retired at
   // the manifest cutover, and with it that purge: every mutation of PINNED is
   // now an explicit pin/unpin this page asked for. The worker's only
   // outbound message is "pin-progress", so the branch had no sender at all.)

   window.addEventListener("hashchange", (e) => void onHashChange(e))
   document.addEventListener("keydown", (e) => {
      // A widget that owns a key (the seek slider, a playlist handle, the pane
      // grip, the search bar's Escape…) claims it with preventDefault; this
      // bubble-phase keymap stands down for it rather than also acting on it.
      if (e.defaultPrevented) return
      if (e.key === "Escape") {
         // Overlays close first (the picker here; every <dialog> — the error
         // popup, the cards, the management dialogs — keeps its keys through
         // dialog.ts, and the anchored menus and the lightbox self-handle Escape
         // via capture + stopPropagation, so this never fires while one is
         // open). Then Escape toggles the surfaces: reader → list, list →
         // reader (enterReader resolves the article).
         e.preventDefault()
         if (picker.isOpen()) picker.close()
         else if (player.isViewOpen()) player.closeView()
         else if (layout().focus === "reader") void goToList(true)
         else void enterReader()
         return
      }
      // An overlay stacks over the surfaces; without this guard the list keymap
      // below (`/`, A/D row stepping) — and the reader keymap after it — would
      // drive the surfaces stacked behind it. Escape is handled above; the
      // overlay keeps its own UI (the picker's rows are plain links, Tab walks them).
      if (overlayUp()) return
      // Typing beats every shortcut below: a bare-letter keymap over a focused
      // field would eat the text. isContentEditable joins the tag test because a
      // rich-text host is a text field that happens not to be an <input>.
      const target = e.target as HTMLElement
      const tag = target.tagName
      if (tag === "INPUT" || tag === "TEXTAREA" || tag === "SELECT" || target.isContentEditable) return
      // A focused media element's keys beat them too: native media controls are
      // shadow DOM, so a key pressed on them arrives with the <audio>/<video>
      // host as its target, and an arrow there is the browser's seek or volume step
      // (gestures.ts's onScrubber is the touch twin). The player's own chrome
      // needs no entry here: its view is an overlay (overlayUp, above), and
      // folded it is not focusable.
      if (target instanceof Element && target.closest("audio, video")) return
      // Ctrl/⌘/Alt combinations are the browser's, never the reader's keymap:
      // page zoom (+/-/=), reload, find, print, bookmark, the location bar
      // on every surface (D156).
      if (e.ctrlKey || e.metaKey || e.altKey) return
      // The two SURFACE-AGNOSTIC keys, ahead of the per-surface maps below.
      // `/` is search (RDR8): on the list it toggles the bar, and from the reader
      // it switches to the list in search mode — search is a list filter mode, so
      // reaching it from an article used to mean going back by hand first.
      // `?` is the shortcuts listing (RDR10), Settings' Shortcuts section since
      // D206 — the app's two keymaps had no in-UI listing at all,
      // and a key that only works on one surface is a poor place to document
      // keys that work on both.
      if (e.key === "/") {
         e.preventDefault()
         searchUI.toggleSearch()
         return
      }
      if (e.key === "?") {
         e.preventDefault()
         // Over the open settings menu, the menu goes first: a menu and a
         // dialog never stack.
         closeMenu()
         settings.openSettings("shortcuts")
         return
      }
      // `t` steps the relevance threshold (D189) as the lane sheet's
      // button does, on either surface: All → Must → Read+ → Maybe+ → All
      // (D194). With no profile there is no threshold to step (the button is
      // hidden then too), so the key does nothing.
      if (e.key === "t") {
         if (!data.db.rprof) return
         e.preventDefault()
         cycleTier()
         return
      }
      // `1`–`4` set the threshold outright, most relevant first
      // (D219): 1 Must read, 2 Worth reading and above, 3 Maybe and
      // above, 4 every article. Inert without a profile, as `t` is.
      if (/^[1-4]$/.test(e.key)) {
         if (!data.db.rprof) return
         e.preventDefault()
         setTier(TIER_MUST + 1 - Number(e.key))
         return
      }
      // `L` puts the desktop list pane away (and brings it back). Surface-
      // agnostic, so it belongs here rather than in KEY_ACTIONS: on the list
      // surface with no live pane the branch below returns whatever the key was,
      // and KEY_ACTIONS would never see it.
      //
      // Below the breakpoint this is a REFUSAL, not a no-op waiting to be
      // tidied: there is no pane, and the flag pane.ts would store is read back
      // at ANY viewport, so an accidental `l` on a phone would open the next
      // desktop session with no list and nothing on screen saying why.
      if (e.key === "l") {
         if (!isSplit()) return
         e.preventDefault()
         togglePane()
         relayoutPane()
         return
      }
      // On the list, the horizontal step keys move the selected (highlighted) row
      // through the feed — A/← to the older neighbor, D/→ to the newer — mirroring
      // the reader's prev/next so the same key reaches the same article on both
      // surfaces; the vertical cycle keys (W/S, ↑/↓) step the filter in place,
      // sharing onCycle with the two-finger swipe so every cycle input works on
      // both surfaces — except with a single lane to rotate, where they fall
      // through to native scrolling instead of going dead.
      // The rest of the reader keymap stays reader-only.
      //
      // …except under split with an article in the pane, where the row cursor IS
      // the reader's article (list.followCursor keeps them one) and the reader's
      // controls are on screen and enabled on BOTH surfaces. A/← there must step
      // the article the ‹ button beside it steps — a second, list-only cursor
      // would leave the pane highlighting one article while the reader shows
      // another, and the reader's arrows stepping from the highlight. So the
      // horizontal keys (and the rest of the reader keymap, whose actions all
      // target the same visible article) fall through; only the cycle keys stay
      // here, because onCycle's list path re-filters the LIST in place.
      if (layout().focus === "list") {
         const cycleKey = e.key === "w" || e.key === "ArrowUp" || e.key === "s" || e.key === "ArrowDown"
         if (cycleKey) {
            if (nav.getFilterEntries().length > 1) {
               e.preventDefault()
               onCycle(e.key === "w" || e.key === "ArrowUp" ? -1 : 1)
            }
            return
         }
         if (layout().listKeys) {
            if (e.key === "a" || e.key === "ArrowLeft") {
               e.preventDefault()
               void list.moveSelection("older")
            } else if (e.key === "d" || e.key === "ArrowRight") {
               e.preventDefault()
               void list.moveSelection("newer")
            }
            return
         }
      }
      const action = KEY_ACTIONS[e.key]
      if (action) {
         e.preventDefault()
         action()
      }
   })

   gestures = setupGestures({ onCycle })
   // The reader swipe pager: gestures owns the drag geometry, pager.ts the pane
   // and visuals, and this seam hands a committed drag to the nav mutex.
   // `abandon` is the pager giving up on a step that outran its watchdog while
   // pagerCommit's own finally is still blocked on it: the slide is over, so the
   // arrival that eventually lands should fade in like any other entry.
   pager.setup({ commit: pagerCommit, abandon: () => reader.setEntryTransition(null) })

   // The device-state atoms as stored, before anything derives from them.
   nav.publishSaved()
   pinUI.initSavedAssets()
   // Derived rendering (effects.ts): registered once, after every surface is
   // wired and before the first route() paints.
   // Rendering is held from the table's registration until the first route
   // takes its own hold, so every deferred paint — the resting pane, the list
   // title, the list's rows and membership — primes over the state the first
   // surface leaves, never over nav's pre-route lane. route() takes its hold
   // synchronously, before its first await, so the release below leaves no gap.
   await holdRendering(() => {
      registerEffects({
         unreadTotal: nav.allUnread,
         setListTitle: () => setTitle(listTitle()),
         applyUnreadTotal,
         // The menu footer's readout, and the Settings header's, the same one.
         refreshSettingsStatus: () => {
            menus.refreshSettingsStatus()
            settings.refreshStatus()
         },
         chromeOf: nav.chromeOf,
         applyChrome: reader.applyChrome,
         paintSaveButton: reader.paintSaveButton,
         isShownRead: nav.isShownRead,
         paintKeepUnread: reader.paintKeepUnread,
         paintLaneLabel: reader.paintLaneLabel,
         paintReadCount: reader.paintReadCount,
         restingState: nav.restingState,
         renderResting: reader.renderResting,
         reconcileList: list.reconcile,
         afterListBuild: searchUI.syncSearchBar,
         onListError: (e) => showError(e, () => void renderListSurface()),
         refreshListRows: list.refresh,
         followListCursor,
         listGrown: () => void list.onStoreGrown(),
         pickerOpen: picker.isOpen,
         renderPicker: picker.render,
         onPaintError: (e) => showError(e),
      })
      return route(location.hash === bootLocation ? hash : bootHash())
   })
   // The first route consumed what the boot memoized; whatever it did not is
   // stale now (design §4.4).
   data.bootDone()
   // A boot on a Settings address (D206): the reader has its
   // first surface beneath, and Settings opens over it at the address.
   if (bootSettings !== null) settings.showAddress(bootSettings, bootReader)
   // RDR16 — offer back an episode a reload interrupted. After route() so the
   // active store is settled and the first surface has painted; PAUSED, never
   // auto-resumed (browsers block it, and audio starting by itself on a cold
   // boot is what people disable autoplay to avoid).
   player.restorePersisted()
   // Live content sync: boot is already fresh (data.init just ran), so only the
   // ongoing triggers are wired — re-focus (throttled), reconnect, heartbeat, and
   // every refresh the core asks for. An adopted instance change re-routes the
   // current hash, which opens a fresh window (design §4.3); refresh calls it
   // once the mutex is free, because route() goes through guard(). Under
   // Settings that is the reader's own hash, re-routed beneath it.
   refresh.init(guardBg, () => void route(readerHash()))

   // A `let`, re-read after every takeover: a session long enough to see TWO
   // worker activations must be told about the second one too, and a value
   // captured once at boot would suppress every change after the first.
   let hadController = !!navigator.serviceWorker?.controller
   navigator.serviceWorker?.addEventListener("controllerchange", () => {
      const first = !hadController
      hadController = !!navigator.serviceWorker?.controller
      // PWA1 — a new worker takes over MID-SESSION with, until now, zero signal.
      // Harmless while only the cache changes; not harmless the day a pack-grammar
      // or contract change ships, because the page still running is the old build
      // reading through the new worker. Say so, and offer the one fix.
      //
      // Suppressed on FIRST INSTALL (there was no controller before): that
      // controllerchange is the worker arriving, not the reader changing under
      // you, and telling a first-time visitor to reload would be nonsense.
      if (first) return
      showSnackbar("Reader updated", { label: "Reload", run: () => location.reload() })
   })

   // Signal to the dev design harness (design.ts) that the real app has booted
   // and the first surface is rendered. Inert in production — nothing else
   // listens. Only fires on the success path (init returns early on a boot error).
   document.dispatchEvent(new CustomEvent("srr:ready"))
}

init().catch(showError)

// The light offline: a service worker (sw.ts) caching the shell, the state and
// list answers, the article bodies and the self-hosted assets (scope = the
// directory the reader is served from). Best-effort: any failure (unsupported,
// insecure context, registration error) leaves the app working straight off
// the network. The design harness (design.html sets data-srr-harness) skips
// the SW, so it always renders what the fixture's drr serve answers, never a
// copy cached from an earlier fixture.
//
// PRODUCTION ONLY. Under `parcel serve` (dev, NODE_ENV !== "production") the
// bundle keeps a stable filename across rebuilds, so the cache-first shell bucket
// would serve STALE JS after every code change — a phantom-bug generator that
// masks real fixes. So in dev we don't register, and actively unregister any SW a
// prior build left controlling this origin + drop its caches (self-healing, so a
// developer who already has a dev SW recovers on the next load without manually
// clearing site data). `parcel build` (e2e + real prod) sets NODE_ENV=production,
// so the offline/PWA behavior and its e2e coverage are unaffected.
// `serviceWorker` can be PRESENT-but-undefined (a locked-down browser profile, a
// test double), so every use below is optional-chained: "in navigator" answers
// whether the name exists, not whether there is an object behind it.
if ("serviceWorker" in navigator && !document.documentElement.hasAttribute("data-srr-harness")) {
   if (process.env.NODE_ENV === "production") {
      // sw.ts lives at src/ root (not src/js/) so Parcel emits it at the deployment
      // root — its default scope then covers the whole reader, /api/ and /assets/
      // included.
      // type:module lets sw.ts import the generated contract (format.gen.ts); the
      // SW already requires DecompressionStream, which is the newer feature, so
      // module-worker support is never the limiting factor.
      navigator.serviceWorker?.register(new URL("../sw.ts", import.meta.url), { type: "module" }).catch(() => {})
   } else {
      navigator.serviceWorker
         ?.getRegistrations()
         .then((regs) => regs.forEach((r) => r.unregister()))
         .catch(() => {})
      if (typeof caches !== "undefined")
         caches
            .keys()
            .then((keys) => keys.forEach((k) => caches.delete(k)))
            .catch(() => {})
   }
}
