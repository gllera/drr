// reader.ts — the reader VIEW: everything that paints the <article> drill-down
// surface and the floating controls' chrome.
//
// One article at a time (render), the shared directed empty state
// (renderEmptyReader), the lane capsule's label (paintLaneLabel) and the Read
// pill's lane count (paintReadCount), the next pill's pending readout and its
// arrivals pulse (syncNextCount / pulseNextPill / applyChrome), the
// margin bell at a dead edge (bumpReaderEdge), the landing scroll, and the
// media position harvest/restore that makes prev/next non-destructive.
//
// It imports no sibling controller: the router (which surface is showing, the
// hash, the title) arrives through ReaderDeps, so the module graph stays
// acyclic with app.ts at the top.
import {
   buildContent,
   mediaList,
   paintMasthead,
   stampContentHost,
   summaryShown,
   toggleSummary,
   whenMetadata,
   type ArticleRefs,
} from "./article-view"
import { makeLRU } from "./cache"
import * as data from "./data"
import { el } from "./els"
import { countBadge, stampSrc } from "./fmt"
import { PACK_BASE } from "./base"
import * as digestRead from "./digest-read"
import { emptyStateEl } from "./empty-state"
import * as model from "./model"
import { restartAnimation } from "./motion"
import * as nav from "./nav"
import * as player from "./player"
import { onChange } from "./signals"
import { thresholdLabel, tierDots } from "./tier"
import { wireTTS } from "./tts"

// The real reader's nodes in article-view's shape. index.html declares these; the
// pager builds its own set with the same classes.
const readerRefs: ArticleRefs = {
   root: el.article,
   open: el.openOriginal,
   source: el.source,
   byline: el.byline,
   tier: el.bylineTier,
   date: el.date,
   title: el.title,
   content: el.content,
}

export interface ReaderDeps {
   // Give the reader surface the keyboard; layout.ts derives what that shows.
   showReader: () => void
   // Remember the hash so a reload resumes where you were.
   persistHash: (hash: string) => void
   // The single writer of document.title (it folds the unread count in).
   setTitle: (base: string) => void
   // Resync the reader's scroll baseline after a programmatic scroll and
   // restore its controls full size (gestures.resetScroll("reader") — wired
   // only once gestures are up, hence the closure).
   resetScroll: () => void
   // Showing the reader supersedes a pending debounced search query.
   clearSearchDebounce: () => void
}

let d: ReaderDeps

export function setup(deps: ReaderDeps): void {
   d = deps
}

function clearContentTransition() {
   el.content.style.transition = ""
   el.content.style.opacity = ""
   el.content.style.transform = ""
}

// The arrival transition the NEXT render should use: "slide" while a committed
// pager drag is driving the step (app.ts brackets the guarded nav call with
// it), null for every other entry — keyboard, buttons, deep links — which keep
// the fade. THREE things clear it, and each covers a hole the others cannot:
//   - render() CONSUMES it (reads, then immediately nulls), so a set can never
//     outlive the ONE render it was meant for. app.ts's finally alone could not
//     promise that: it only runs when its guarded step settles, and a pager
//     step can chain two 30s-bounded fetches — right at BUSY_STUCK_MS, past
//     which a different action reclaims the stale mutex and renders through a
//     flag still reading "slide" (and a step that never settles would strand it
//     for the life of the page).
//   - app.ts still clears it in a finally, for the case where NO render happens
//     at all — a guard() that skips on a busy mutex, or a step that rejects —
//     which consume-on-read cannot see.
//   - app.ts ALSO clears it from pager.ts's `abandon`, when the pager's watchdog
//     gives up on a step still in flight. Neither of the above reaches that: the
//     finally is still blocked on the step, and consume-on-read would fire on
//     the render that eventually lands — suppressing the fade for a slide the
//     pager has by then undone, so the article would swap with NO transition.
// None is redundant; dropping any one reopens its own hole.
let entryTransition: "slide" | null = null
export function setEntryTransition(t: "slide" | null): void {
   entryTransition = t
}

// The next pill's pending readout: how much is UNREAD AND AHEAD under the
// active filter — the picker badges' own count with each frontier floored at
// the cursor (nav.pendingRight), so it matches the picker on every recorded
// landing and ticks 3, 2, 1 — by exactly one per forward step, the first step
// included (an unrecorded entry reads one below the badge: the badge counts
// the not-yet-consumed article on screen, the pill counts what → still has).
// It reads an explicit "0" on the last article (greyed on the disabled pill:
// nothing left, said out loud) — and an honest "0" mid-history in show-read
// mode when only read articles remain ahead (Next stays armed off has_right).
// Digits show whenever the count is known (o present and ≥ 0); hidden only
// while the chrome cannot count yet (-1: the view still opening, the cursor
// not placed in it, nav.chromeOf) and on the dead-end no-article states (the
// null calls — the armed "not started" placeholder keeps its full-backlog
// digits) — never a spinner, never a ghost. The count rides the accessible
// name rather than a separate live region — it changes on navigation, when
// the button is re-announced anyway.
// The count syncNextCount last painted (-1 = unknown/hidden), so the silent
// post-refresh re-derive can tell a GROWN pending count — fresh arrivals — from
// the ordinary tick-down of reading. Remembering it is the whole trick: nothing
// here re-counts anything (nav.pendingRight/tallyWith owns that).
let lastNextCount = -1
function syncNextCount(o: IChrome | null) {
   const n = o ? o.right_count : -1
   lastNextCount = n
   el.nextCount.textContent = n >= 0 ? countBadge(n) : ""
   const base = "Next article"
   el.next.setAttribute("aria-label", n >= 0 ? `${base} — ${n} remaining` : base)
   el.next.title = n >= 0 ? `${base} — ${n} remaining (→/D)` : `${base} (→/D)`
}

// One-shot pulse on the reader's pending pill — the reader-side twin of the
// list's "N new" overlay. The reader has no list to prepend to, so the only
// place new arrivals can show up is this number changing under you; one quiet
// flare says it did. Re-added after a forced reflow so a second arrival
// restarts it mid-run, and the CSS drops the animation entirely under
// prefers-reduced-motion.
function pulseNextPill() {
   restartAnimation(el.next, "srr-next-pulse", 900) // > the 0.5s animation
}

// Paint prev/next and the pending pill from one chrome: a landing's (render)
// or the readerChrome effect's projection. `pulseOnGrowth` is true only when
// the store gained articles since the last paint (the effect's call, S21): a
// count that merely ticked down, came back from an unknown one (-1), or moved
// because the user flipped Show-read or rewound a frontier is not an arrival
// and stays silent.
export function applyChrome(o: IChrome, pulseOnGrowth: boolean): void {
   el.prev.disabled = !o.has_left
   el.next.disabled = !o.has_right
   const before = lastNextCount
   syncNextCount(o)
   if (pulseOnGrowth && before >= 0 && o.right_count > before) pulseNextPill()
}

// The save (★) toggle's whole visual contract — enablement, the active class and
// the accessible name — in one place. canSave is false on a placeholder, where
// there is nothing to save (keyed off the paint, NOT feed presence, so a saved
// article whose feed was deleted stays toggleable).
export function paintSaveButton(canSave: boolean, saved: boolean): void {
   el.save.disabled = !canSave
   el.save.classList.toggle("srr-saved", saved)
   el.save.setAttribute("aria-pressed", String(saved))
   el.save.setAttribute("aria-label", saved ? "Unsave article" : "Save article")
}

// The Keep unread toggle beside ★ on the kicker line (D97 addendum 2): pressed
// while the article's effective flag is unread, which a landing never leaves it
// (D79), so pressed means "kept unread" — by this button, `u`, the mark menu,
// or another device. Disabled with no article, as ★ is. Its name is fixed: the
// state is aria-pressed's to say.
export function paintKeepUnread(canKeep: boolean, unread: boolean): void {
   el.keepUnread.disabled = !canKeep
   el.keepUnread.setAttribute("aria-pressed", String(unread))
}

// Land a freshly rendered article at the top AND resync the controls' scroll
// baseline (restore them full size, re-zero the baseline — see
// gestures.resetScroll). The list does this after its own jumps (its
// compensations only rebase); the reader must too. Relying on the
// scrollTo(0,0) scroll event alone to restore the controls is unsound: that
// event doesn't fire when we're already at y=0, and on mobile it can be
// coalesced or read a stale downward delta
// (URL-bar dynamics) — leaving the previous article's compact controls
// on arrival, with no way to scroll up past the top to bring them back.
function scrollReaderTop() {
   window.scrollTo(0, 0)
   d.resetScroll()
}

// The byline's Summary toggle (D168, D225): pressed while the content
// shows its summary. The root's srr-reader-summarized (paintMasthead) is what
// shows it; this paints its state from the panes, the one place it lives
// (`shown`, when the caller has just read them).
function paintSummaryToggle(shown = summaryShown(el.content)): void {
   el.summaryToggle.setAttribute("aria-pressed", String(shown === true))
}

// `r` and the byline's Summary toggle (D156, D168): flip the
// article on screen between its summary and its original; nothing to flip on
// one without a summary. Pressed deep in one pane, the toggle has scrolled off
// the top, and the other pane would open wherever the old offset falls in it
// (past its end, in a short summary): the reader goes back to the top, where
// the toggle and the pane's start are. A tap needs none of this — the toggle is
// on screen to be tapped.
export function flipSummary(): void {
   const shown = toggleSummary(el.content, el.summaryToggle)
   if (shown === null) return
   paintSummaryToggle(shown)
   if (el.summaryToggle.getBoundingClientRect().top < 0) scrollReaderTop()
}

// FEB2 — playing media survives prev/next.
//
// Rendering an article REPLACES the content host's children, which destroys any
// <audio>/<video> in it: the backend's #enclosure injects podcast <audio
// controls>, so a single swipe used to kill a playing episode dead with no way
// back to where you were. Harvesting the outgoing elements' positions and
// restoring them on return makes stepping away non-destructive.
//
// It restores POSITION, not playback. Resuming automatically would mean audio
// starting on its own whenever navigation happens to land back on the article —
// including a restored deep link or a two-finger filter cycle — which is the
// behaviour people disable autoplay to avoid. Press play and you continue where
// you were.
//
// Media that keeps PLAYING across articles is the mini-player (RDR16,
// player.ts), which is layered on top of this rather than replacing it: the
// player relocates the one live element, and everything else on the page — every
// other <audio>/<video>, and the live one once you close the player — still
// relies on the position memory here.
export interface MediaState {
   time: number
   rate: number
}
// Keyed `<instance>:<id>`, bounded: a long session must not accumulate one entry
// per article ever opened, and the value is only interesting for the handful you
// might step back to.
//
// The instance is part of the key because article ids are only unique WITHIN
// one database (RDR-30): a restore reuses them for other articles, so a
// bare-id key would restore one article's playback position onto another.
const mediaStates = makeLRU<MediaState[], string>(20)
const stateKey = (instance: string, id: number): string => `${instance}:${id}`
// The article whose content is currently mounted — the identity the harvest
// keys its positions by, the pair mountedArticle() hands nav.select (the feed
// rides along because data.getFeedId(chron) would be a second source of truth
// for something render() already has in hand), and what the player is told is
// on screen. null = nothing to harvest (boot, or an empty state).
let mountedNow: player.MountedArticle | null = null

// An instance change (a restore, design §4.3) leaves this surface holding an
// article of the database that was replaced. Its id names another article now,
// so it is not painted for the new instance: a narrow reader hidden under the
// list would otherwise hand its id to a later crossing's cursor re-seat, and a
// split pane would count as live the moment the new list seeded the cursor. The
// DOM stays as it is — a resting paint or the next landing replaces it — and
// mountedNow still keys the media harvest to the instance the content came
// from.
onChange(
   () => model.instance(),
   (instance) => {
      if (mountedNow === null || instance !== mountedNow.mid) model.readerPainted.set(false)
   },
)
// State a restore has QUEUED but not yet applied (currentTime is only settable
// once duration is known). Without this a second render of the same article
// before the metadata lands — a re-route, say — would harvest the element's
// still-untouched values and throw the real ones away.
const pendingRestore = new WeakMap<HTMLMediaElement, MediaState>()

function harvestMediaState(): void {
   if (mountedNow === null) return
   const key = stateKey(mountedNow.mid, mountedNow.chron)
   mountedNow = null
   const media = mediaList(el.content)
   if (!media.length) return
   const out: MediaState[] = []
   let worthKeeping = false
   media.forEach((m, i) => {
      // A live element speaks for itself; one still waiting on its metadata
      // reports the state that restore queued for it.
      out[i] = m.currentTime
         ? { time: m.currentTime, rate: m.playbackRate }
         : (pendingRestore.get(m) ?? { time: 0, rate: m.playbackRate })
      // An untouched element sits at 0 and has nothing to restore; keeping it
      // would only pin a stale entry in the LRU.
      if (out[i].time > 0) worthKeeping = true
   })
   if (worthKeeping) mediaStates.put(key, out)
   else mediaStates.drop(key)
}

// player.ts's release path hands a live episode's position back here, so closing
// the mini-player leaves the article exactly as resumable as if the player had
// never been opened. Injected as a PlayerDeps callback rather than imported,
// because player.ts must not depend on reader.ts (reader imports player). The
// position is keyed by the live instance, which is the only one whose entries
// the player still holds (it drops another instance's, design §4.3).
export function rememberPosition(chron: number, index: number, s: MediaState): void {
   if (chron < 0 || s.time <= 0) return
   const key = stateKey(data.instance(), chron)
   const out = mediaStates.get(key)?.slice() ?? []
   out[index] = s
   mediaStates.put(key, out)
}

// The read half of the same seam: player.ts's detached playEntry path asks for
// the position the harvest (or a release) stored, so a half-listened queued
// episode resumes instead of restarting. Injected like rememberPosition.
export function readPosition(chron: number, index: number): MediaState | undefined {
   return mediaStates.get(stateKey(data.instance(), chron))?.[index]
}

function restoreMediaState(instance: string, chron: number): void {
   const saved = mediaStates.get(stateKey(instance, chron))
   if (!saved) return
   // Positional pairing: the same immutable article renders the same media in
   // the same order, so index IS the identity (src would break on a re-proxied
   // or re-resolved URL).
   mediaList(el.content).forEach((m, i) => {
      const s = saved[i]
      if (!s || s.time <= 0) return
      // Until the element knows its metadata the restore is only QUEUED, and
      // pendingRestore is what lets a harvest in between report it.
      if (m.readyState < HTMLMediaElement.HAVE_METADATA) pendingRestore.set(m, s)
      whenMetadata(m, () => {
         pendingRestore.delete(m)
         try {
            m.currentTime = s.time
            m.playbackRate = s.rate
         } catch {}
      })
   })
}

export function render(o: IShowFeed) {
   d.showReader()
   // Showing the reader supersedes any pending debounced search query. A row-tap
   // commit can land within the 200ms search debounce; without this the stale
   // timer fires applySearchQuery under the now-hidden list and rewrites the
   // reader's hash to the positionless #!q:<query>, losing the resume position.
   d.clearSearchDebounce()
   // A slide entry (a committed pager drag) already animated the transition;
   // dimming for the fade would double-transition the arrival. Reading the flag
   // CONSUMES it (see setEntryTransition above) — it names exactly one render,
   // and this is that render whatever it turns out to be, the placeholder branch
   // below included (the empty state clears the transition either way).
   const slide = entryTransition === "slide"
   entryTransition = null
   if (o.placeholder) return renderEmptyReader(o)
   model.readerPainted.set(true)
   el.article.classList.remove("srr-reader-empty")
   const feed = data.db.feeds[o.article.f]
   // Source tint, source name, title, permalink and dateline in one call —
   // shared with the pager's preview page, so the two surfaces cannot drift (the
   // per-field prose lives in article-view.ts paintMasthead).
   paintMasthead(readerRefs, o.article, feed, PACK_BASE, nav.cardTier(nav.currentChron()))
   // The slide's arrival is already animated (flag consumed above); every other
   // entry dims first and fades in over the two rAFs below.
   if (slide) clearContentTransition()
   else {
      el.content.style.transition = "none"
      el.content.style.opacity = "0"
      el.content.style.transform = "translateY(6px)"
   }
   // RDR16 — the five steps below run in a FIXED order, and the order is not
   // recoverable by reading any one of them alone:
   //
   //   1. harvest  — read every outgoing element's position, the playing one
   //                 included, while they are all still in the content host.
   //   2. adopt    — MOVE the playing element into the mini-player, so the
   //                 replaceChildren immediately after cannot destroy it.
   //   3. replace  — install the new article.
   //   4. restore  — apply saved positions to the fresh elements.
   //   5. rehome   — if this article owns the live element, swap it back in.
   //
   // harvest MUST precede adopt: both pair state to elements BY INDEX over
   // querySelectorAll("audio,video"), so moving the live element out first would
   // shift every index after it and misalign the whole article's saved positions.
   harvestMediaState()
   player.adoptFromContent()
   // The article's own language + direction, stamped on the host this surface
   // owns (article-view.ts stampContentHost documents why `lang=""` rather than
   // no attribute; renderEmptyReader REMOVES it instead, because reader chrome
   // IS ours to declare).
   stampContentHost(el.content, o.article)
   el.content.replaceChildren(buildContent(o.article, PACK_BASE, { inert: false }))
   paintSummaryToggle()
   const chron = nav.currentChron()
   mountedNow = chron >= 0 ? { mid: data.instance(), chron, title: o.article.t ?? "", feedId: o.article.f } : null
   // A digest edition's action after the body (D167): its state and
   // its press. A <button>, never audio/video, so no media index moves.
   digestRead.wire(el.content, chron, o.article.dw)
   if (mountedNow !== null) {
      restoreMediaState(mountedNow.mid, mountedNow.chron)
      // Tell the player what is on screen: a `play` in this article needs an
      // identity, and the bar needs a title/feed it can label itself with
      // without a fetch. The identity is the instance and the article id
      // (RDR-30): the player drops an episode of another instance.
      player.noteMounted(mountedNow)
      player.rehomeInto(mountedNow.mid, mountedNow.chron)
      // 6. chips — the playlist add-affordance beside each eligible media
      //    element. After rehome so the walk sees the final element set; a chip
      //    is a <button>, never audio/video, so the index pairing the steps
      //    above rely on is untouched.
      player.injectQueueChips()
   } else {
      player.noteMounted(null)
   }
   // 7. narration sync — last either way: after rehome so the scan sees the
   //    final element set (a relocated narration element included), or, with
   //    nothing mounted, to clear the binding for this surface.
   wireTTS({ title: el.title, content: el.content })
   applyChrome(o, false)

   d.setTitle("drr - " + (o.article.t ?? ""))
   scrollReaderTop()
   // A titleless feed hides the <h1>; focusing a display:none element is a no-op,
   // so move focus to the visible body instead to keep the reader region focused.
   // preventScroll: scrollReaderTop() owns the landing position — a bare focus()
   // on a taller-than-viewport body aligns its top with the viewport (CSSOM
   // "nearest"), scrolling the masthead off and compacting the controls.
   el.content.tabIndex = -1
   ;(feed?.nt ? el.content : el.title).focus({ preventScroll: true })

   // Double rAF: first ensures the browser has painted with opacity:0, second
   // re-enables transitions so the fade-in animates.
   if (!slide) requestAnimationFrame(() => requestAnimationFrame(clearContentTransition))

   d.persistHash(location.hash)
}

// The reader's no-match state. Instead of a bare "(no matching articles)" title
// over an empty body (with a stray "[DELETED]" source for the synthetic feed 0),
// show the SAME directed empty state the list uses (empty-state.ts) so both
// surfaces speak one wire voice — search / caught-up / saved / filtered wording,
// keyed off the same nav state. The article chrome (kicker · h1 · byline) is hidden
// via .srr-reader-empty; prev, ★ and Keep unread are disabled (the two through
// their effects, over readerPainted) — a placeholder has nothing to save or keep
// unread and no left neighbor. Next follows o.has_right: the dead-end placeholders
// (caught-up / no-match) disable it, but the "not started" one arrives ARMED
// (nav.switchFilter) — a →/D/swipe/click steps onto the first unread, so reading
// starts from the reader without a detour through the list; its pill carries the
// full-backlog count (== the picker badge).
// `resting` = the split view's idle pane (renderResting below), which is NOT a
// navigation: the LIST still owns the surface, so the three tail steps that
// belong to an arrival — the document title, the reader's scroll, and the focus
// grab — are skipped. Everything above them is the same panel either way.
function renderEmptyReader(o: IShowFeed, resting = false) {
   model.readerPainted.set(false)
   el.article.classList.add("srr-reader-empty")
   el.article.classList.remove("srr-reader-titleless", "srr-reader-summarized")
   delete el.article.dataset.src
   el.title.textContent = ""
   el.openOriginal.removeAttribute("href")
   el.openOriginal.hidden = true
   el.prev.disabled = true
   el.next.disabled = !o.has_right
   syncNextCount(o.has_right ? o : null)

   // Static panel: no fade-in (clear any inline opacity/transform a prior article
   // render left behind), and swap the body for the shared empty-state element.
   clearContentTransition()
   // Same fixed order as render()'s: harvest before adopt, both before the
   // replaceChildren below. An empty state mounts no article, so there is
   // nothing to rehome into and nothing for a `play` to claim.
   harvestMediaState()
   player.adoptFromContent()
   player.noteMounted(null)
   // Reader chrome, not article prose: the empty state is OUR copy, in the UI's
   // language, so the host goes back to INHERITING <html lang> rather than
   // keeping the last article's. Removing the attribute is what inherits;
   // `lang=""` would declare the language unknown, which is the right answer for
   // an article of uncertain origin (see article-view.ts stampContentHost) and
   // the wrong one for our own
   // words — it would leave assistive tech picking a fallback voice to read
   // "All caught up" in. `dir` goes with it for the same reason.
   el.content.removeAttribute("lang")
   el.content.removeAttribute("dir")
   el.content.replaceChildren(emptyStateEl())
   // Narration sync: the empty state has no narration; drop any binding so a
   // mini-player-adopted episode can't paint or ghost-seek this surface.
   wireTTS({ title: el.title, content: el.content })

   if (resting) return
   d.setTitle("drr")
   scrollReaderTop()
   // The empty state hides the whole title row; focus the (visible) content host,
   // which carries the directed empty-state element.
   el.content.tabIndex = -1
   // keep keyboard focus inside the reader region; preventScroll as in render()
   el.content.focus({ preventScroll: true })
   d.persistHash(location.hash)
}

// Has an article been PAINTED into this surface and not replaced since?
// model.readerPainted — set by render()'s article branch, cleared by every
// placeholder path and by a store switch — not model.cursor, which the LIST
// also moves.
// The flag makes the answer true only where a render actually happened:
// index.html ships `.srr-reader` empty, with neither an article in it nor
// `.srr-reader-empty` on it. Whether the host is MOUNTED is not this function's
// question any more: that is layout.ts's readerMounted, and every caller asking
// this is split-gated already. The class test stays beside the flag as the
// invariant a stray class toggle would otherwise break silently.
export function hasArticle(): boolean {
   return model.readerPainted() && !el.article.classList.contains("srr-reader-empty")
}

// What this surface has MOUNTED, or null when it holds no article. Not model.cursor:
// the list moves that cursor too, so under split the two come
// apart routinely. The question this answers is narrower and physical — "which
// exact article is on screen?" — which is what lets split's Escape treat
// re-entering the reader as a focus change rather than a navigation, and what
// lets a breakpoint crossing hand the cursor back to the pane. The FEED rides
// along because nav.select takes the pair: re-seating the cursor with a stale
// feed id would leave the save button describing an article nothing is
// showing.
export function mountedArticle(): { chron: number; feedId: number } | null {
   return model.readerPainted() && mountedNow !== null ? { chron: mountedNow.chron, feedId: mountedNow.feedId } : null
}

// There USED to be a `restingPane` flag here, telling the split view's resting
// panel apart from a navigational placeholder so app.ts could route their armed
// Next differently: the placeholder's premise was "pos is -1 (nav.switchFilter
// put it there), so a →-step resolves the first match itself". Under split that
// premise is false for BOTH panels — they paint the same panel, and the list
// beside either one has already seeded the shared cursor at the lane's anchor,
// so nav.right() steps one PAST it. Distinguishing them just moved the skip from
// one panel to the other. app.ts now asks the physical question instead
// (`!hasArticle()`, on every layout); see its startOrStepRight.

// The split view's RESTING pane. Both surfaces are on screen there, so "nothing
// open yet" is not an absence to hide — it is two thirds of the window, and a
// blank one reads as a broken app with dead arrows. Mount the reader's own empty
// panel instead: the same directed copy the reader shows at a dead end, with
// Next armed off o.has_right so "Tap Next to start reading" is a true sentence.
// Not a navigation — no surface flip, no title change, no focus grab (the list
// keeps the keyboard), no hash write.
export function renderResting(o: IShowFeed): void {
   // No unhide: this is only ever painted under split, where the layout record
   // mounts the reader host (layout.ts readerMounted).
   renderEmptyReader(o, true)
}

// The lane capsule's memo (the lane and its label), so an unchanged label is
// not repainted; see paintLaneLabel. The label is part of it: a refresh can
// rename a feed, and a restore can hand a feed id out again under another title.
let lastLaneLabel: { key: string; label: string; tier: number } | null = null

// The lane capsule (D97) names the lane on both surfaces: "All", a tag, a
// single feed, `★ <scope>`, a watch rule. It is the one place the lane is
// named now — the list's readout and the reader's back-button breadcrumb it
// replaces said it between them.
export function paintLaneLabel() {
   // An UNSCOPED query is orthogonal to the feed axis (the pinned search bar owns
   // the query), so the capsule stays neutral ("All", unflagged) rather than
   // showing the raw "q:<query>" token getCurrentFilterKey returns. A SCOPED one
   // (RDR8) reads as its LANE — that lane is what prev/next walk and what the
   // back button returns to, and getCurrentFilterKey collapses the two-token
   // filter to "" and would otherwise claim the query spans everything.
   const key = nav.isSearchFilter() ? nav.searchScope() : nav.getCurrentFilterKey() // "" (all/multi) | tag name | numeric feed id
   const label = nav.filterLabel(key)
   // The relevance threshold the lane is read under (D189): ★ Saved
   // ignores it, so its capsule shows none.
   const tier = key === nav.SAVED_TOKEN ? 0 : nav.minTier()
   if (lastLaneLabel?.key === key && lastLaneLabel.label === label && lastLaneLabel.tier === tier) return
   lastLaneLabel = { key, label, tier }

   el.laneLabel.textContent = label
   // Above All, the threshold's dots follow the name, inside the track so a
   // swipe carries them with it.
   const dots = el.laneLabel.nextElementSibling
   if (dots?.classList.contains("srr-tier")) dots.remove()
   if (tier > 0) el.laneLabel.after(tierDots(tier))
   // A single-feed lane tints the label with that feed's source color (the
   // wire-desk identity on the capsule); All/tag/saved/search stay neutral.
   stampSrc(el.lane, nav.feedIdOf(key))
   el.lane.classList.toggle("srr-filter-on", key !== "")
   // The name is the picker's opener: its accessible name and tooltip say the
   // lane AND what a tap does (the visible label ellipsizes when long, and an
   // aria-label would otherwise mask it from AT).
   const name = `Lane: ${label}${tier > 0 ? `, ${thresholdLabel(tier)}` : ""}. Tap for every feed and tag`
   el.laneName.setAttribute("aria-label", name)
   el.laneName.title = name
}

// The Read pill's count: the shown lane's unread — the number the picker badges
// it with — empty at zero and where the lane has no unread badge (★ Saved, a
// search). It rides the accessible name, like the next pill's.
export function paintReadCount() {
   const n = nav.isSearchFilter() ? null : nav.laneCount(nav.getCurrentFilterKey())
   const shown = n !== null && n > 0
   el.readCount.textContent = shown ? countBadge(n) : ""
   const name = shown ? `Start reading, ${n} unread` : "Start reading"
   el.openReader.setAttribute("aria-label", name)
   el.openReader.title = name
}

// Margin bell — a step toward an edge with no neighbor (prev/next disabled) kicks
// the reader toward that wall and springs it back, and pulses the dead control,
// so a swipe or arrow at the first/last article reads as a boundary instead of a
// dropped input — the reader's counterpart to the list's row bump (list.ts
// bumpEdge). Reduced motion drops the kick (styles.css); the greyed button stays
// as the static cue.
export function bumpReaderEdge(side: "prev" | "next") {
   // A rapid left-then-right must clear the OTHER side's bell before ringing
   // this one; restartAnimation only knows its own class.
   el.article.classList.remove(side === "prev" ? "srr-bell-right" : "srr-bell-left")
   restartAnimation(el.article, side === "prev" ? "srr-bell-left" : "srr-bell-right", 240) // > the 0.22s animations
   restartAnimation(side === "prev" ? el.prev : el.next, "srr-edge-pulse", 240)
}
