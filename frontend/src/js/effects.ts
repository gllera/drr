// effects.ts — derived rendering
// (docs/superpowers/specs/2026-09-15-frontend-state-store-design.md).
//
// Every paint that is a PROJECTION of the model is one named effect here,
// registered once by app.ts's init(). An effect reads model atoms and the
// layout record, and calls its surface under untracked(), so a surface that
// happens to read a signal can never widen the effect's dependency set.
// Surfaces arrive injected (EffectSurfaces): this module imports no controller,
// which is what lets effects.test.ts register the real table against fakes.
//
// Deliberately NOT here: the article render (guard() does it — it IS the
// navigation), the mark-all-read undo snackbar (a response to one write, not a
// projection of state), and anything that navigates.
//
// The read API's revisions (step-5 design §8.4): model.stateRev moves when the
// resident state or its counts change, model.readRev when the read-flag
// overlay does (this tab's marks, an acknowledgement, another tab's write),
// model.windowRev when a lane window absorbs a page, model.laneEpoch on every
// explicit lane entry and every category lane's reopen (D136),
// model.viewOpened when the entered lane's view has opened, model.instance
// when the server's database is replaced.
import { layout, type Layout } from "./layout"
import * as model from "./model"
import { arrayEqual, diffed, effect, signal, untracked } from "./signals"

// An effect whose body must not run inside a command (D3, S16): it tracks
// `inputs`, waits out model.rendering, and runs once per change of the input
// tuple — so a guarded landing that moved three of its inputs costs one run, at
// the end, over the state the command left. `prev` is the tuple of the last run
// (null on the very first), for bodies that care what moved. The hold semantics
// are diffed()'s: the baseline is primed on the first run even under a hold —
// app.ts registers this table under its boot hold, so nothing primes against
// nav's pre-route state — and frozen while held, so a "what moved" body reads
// the gap between the state before the command and the state it landed.
function deferred<T extends readonly unknown[]>(
   inputs: () => [...T],
   body: (now: T, prev: T | null) => void,
): () => void {
   return diffed(inputs, body, { equals: arrayEqual, fireOnFirst: true, hold: model.rendering })
}

export interface EffectSurfaces {
   // titleAndBadge: the [ALL] unread (nav.allUnread: applied counts ± queued
   // marks, design §5.1), the list's tab title, and the one writer of the badge
   // + the title's leading count.
   unreadTotal(): number
   setListTitle(): void
   applyUnreadTotal(total: number): void

   // pickerStatus: refill an OPEN settings menu's status footer (a no-op when closed).
   refreshSettingsStatus(): void

   // readerChrome: project the chrome of the article on screen (nav.chromeOf)
   // and paint its prev/next + pending pill (reader.applyChrome).
   chromeOf(): IChrome | null
   applyChrome(o: IChrome, pulseOnGrowth: boolean): void
   // saveButton: the ★ toggle (reader.paintSaveButton).
   paintSaveButton(canSave: boolean, saved: boolean): void
   // keepUnread: the kicker's Keep unread toggle (reader.paintKeepUnread) over
   // the effective read flag of the article on screen (nav.isShownRead: the
   // active view's card, else the card cache's).
   isShownRead(id: number): boolean
   paintKeepUnread(canKeep: boolean, unread: boolean): void
   // laneLabel: the lane capsule's label, tint and accessible name.
   paintLaneLabel(): void
   // readCount: the Read pill's lane count (reader.paintReadCount).
   paintReadCount(): void

   // restingPane: the not-started placeholder's chrome for a mounted reader
   // that shows no article — the split pane beside the list, and the reader
   // surface after a lane entry (nav.restingState → reader.renderResting).
   restingState(): Promise<IShowFeed | null>
   renderResting(o: IShowFeed): void

   // listSurface: rebuild a mounted list whose membership moved (list.reconcile),
   // re-sync the search bar after it, report a failed rebuild.
   reconcileList(mounted: boolean): Promise<void> | null
   afterListBuild(): void
   onListError(e: unknown): void
   // listRows: re-derive dots/stars/highlight in place; under split, bring the
   // cursor row along after a reader-side step.
   refreshListRows(): void
   followListCursor(): void
   // listGrowth: reopen the list's top after an adopted snapshot.
   listGrown(): void
   // pickerRows: repaint an OPEN picker.
   pickerOpen(): boolean
   renderPicker(): void

   // A surface threw: report it. The flush and the write that triggered it go on.
   onPaintError(e: unknown): void
}

export function registerEffects(s: EffectSurfaces): void {
   // A surface that throws is that surface's bug, not the writer's. Signals
   // semantic 7 would rethrow it from whichever model write triggered the flush
   // — an owner half-way through its bookkeeping, or guard() about to release
   // the mutex — so every surface call goes through here and is reported
   // instead.
   const paint = (fn: () => void): void => {
      try {
         untracked(fn)
      } catch (e) {
         s.onPaintError(e)
      }
   }

   // ── titleAndBadge (RDR12) ───────────────────────────────────────────────────
   // The tally is synchronous over the resident state and the overlay, so it is
   // a plain effect on what can change it: the counts (stateRev), the overlay
   // (readRev), the instance and the relevance threshold, which counts only the
   // tiers it shows (D189). An unchanged total writes nothing.
   let total: number | undefined
   effect(() => {
      model.stateRev()
      model.readRev()
      model.instance()
      model.minTier()
      paint(() => {
         const n = s.unreadTotal()
         if (n === total) return
         s.applyUnreadTotal(n)
         total = n // after the write: a write that threw is retried on the next change
      })
   })
   // The LIST's tab title, whenever the list holds focus and whenever what it
   // names moved under it (a lane, an instance, a feed renamed by a refresh). The
   // reader names its own article through ReaderDeps.setTitle on each render.
   deferred(
      () => [layout().focus, model.laneTokens(), model.instance(), model.snapshot()],
      ([focus]) => {
         if (focus === "list") paint(s.setListTitle)
      },
   )

   // ── pickerStatus ────────────────────────────────────────────────────────────
   // The settings menu's footer reads refresh.lastRefreshError() and the
   // state's freshness (fetched_at, adopted in place); each publishes an atom.
   effect(() => {
      model.refreshError()
      model.snapshot()
      model.stateRev()
      paint(s.refreshSettingsStatus)
   })

   // ── readerChrome (D126) ──────────────────────────────────────────────────
   // prev/next + the pending pill for the live article: a synchronous
   // projection over the lane window (nav.chromeOf), re-derived whenever
   // something it counts moved without a render — a mark, a Show-read flip, a
   // state refresh, a row swipe, a page the window absorbed, the view opening,
   // another tab's mark. Deferred: a landing's render paints the chrome its own
   // IShowFeed carries, and this runs once after the command, over the state
   // the command left, a write made while the landing awaited included. What
   // chromeOf cannot answer yet (no view open, a cursor the ordered view does
   // not list) it starts, and the atom that answer moves (model.viewOpened,
   // model.windowRev) brings this back.
   let paintedGrowth = untracked(() => model.storeGrown())
   deferred(
      () => {
         const c = model.cursor()
         return [
            layout().readerLive,
            c.chron,
            c.feedId,
            model.laneTokens(),
            model.unreadOnly(),
            model.laneEpoch(),
            model.viewOpened(),
            model.readRev(),
            model.stateRev(),
            model.saved(),
            model.windowRev(),
            model.snapshot(),
            model.instance(),
         ]
      },
      ([live]) => {
         if (!live) return
         paint(() => {
            const o = s.chromeOf()
            if (o === null) return
            const grown = model.storeGrown()
            s.applyChrome(o, grown !== paintedGrowth)
            paintedGrowth = grown // after the paint: one that threw still pulses on the next
         })
      },
   )

   // ── saveButton (S20) ────────────────────────────────────────────────────────
   // Synchronous: a star written anywhere — the reader's button, a row's star, a
   // row swipe, another device's save adopted with a state — repaints the button
   // describing that article.
   effect(() => {
      const c = model.cursor()
      const saved = model.saved()
      const painted = model.readerPainted()
      paint(() => {
         const canSave = painted && c.chron >= 0
         s.paintSaveButton(canSave, canSave && saved.includes(c.chron))
      })
   })

   // ── keepUnread (D97 addendum 2) ─────────────────────────────────────────────
   // Synchronous, like the ★ beside it: the article's effective flag moves with
   // the overlay (readRev: this tab's marks — the toggle itself, `u`, the mark
   // menu, a landing's mark — an acknowledgement, another tab's write), with the
   // counts and the pages the window absorbs (stateRev, windowRev: another
   // device's write, a card reloaded under a new rgen), with the view opening
   // (viewOpened: nav.isShownRead asks the active view for the card first, and
   // the page an open absorbed moved windowRev before nav held the view, D126;
   // until then the card cache answers, as it does for a search that does not
   // list the pane's article), and with the instance. Never the lane: an entry
   // leaves the article's flag as it was.
   effect(() => {
      const c = model.cursor()
      const painted = model.readerPainted()
      model.readRev()
      model.stateRev()
      model.windowRev()
      model.viewOpened()
      model.instance()
      paint(() => {
         const canKeep = painted && c.chron >= 0
         s.paintKeepUnread(canKeep, canKeep && !s.isShownRead(c.chron))
      })
   })

   // ── laneLabel (S20, D97) ────────────────────────────────────────────────────
   // The lane capsule names the lane (a feed renamed by a refresh included)
   // and its relevance threshold above All: the stored one and the state's
   // profile, which stateRev carries (D189). reader.paintLaneLabel
   // memoizes on them, so a no-change run is cheap.
   effect(() => {
      model.laneTokens()
      model.instance()
      model.snapshot()
      model.minTier()
      model.stateRev()
      paint(s.paintLaneLabel)
   })

   // ── readCount (D97) ─────────────────────────────────────────────────────────
   // The Read pill counts the shown lane's unread: the lane, the counts
   // (stateRev), the overlay (readRev), the instance and the threshold — the
   // titleAndBadge inputs plus the lane. Never the cursor: a row step counts
   // nothing.
   effect(() => {
      model.laneTokens()
      model.stateRev()
      model.readRev()
      model.instance()
      model.minTier()
      paint(s.paintReadCount)
   })

   // ── restingPane (D4, widened by D79) ────────────────────────────────────────
   // Any surface that mounts the reader with no live article shows the
   // not-started placeholder — derived, not remembered: the split pane beside
   // the list (after a list-side pick, a list hash, a boot, a crossing into
   // split) and the reader surface after a lane entry, the phone's normal
   // lane-entry state. Its count and Next arming re-derive from the same inputs
   // on every surface, through renderResting (no focus grab, no title, no
   // scroll), so "12 unread" is true when read. It repaints when that condition
   // turns true and when what the panel counts moved while it holds; never on
   // the cursor, which the list moves on every row step and the panel does not
   // follow. A probe that lands after the layout moved on — an article opened,
   // a newer run — drops. One that lands while a command holds rendering is
   // retried once the hold ends instead: the command may leave the pane resting
   // with none of these inputs moved (a crossing's list rebuild outlasts the
   // probe its own flush started), and a dropped paint nothing re-arms is a
   // blank pane. (The gate was split && focus === "list" && !readerLive until
   // 2026-10-19; D4's "never over a reader-surface placeholder" is inverted.)
   const resting = (l: Layout) => l.readerMounted && !l.readerLive
   const restingRetry = signal(0)
   let restingGen = 0
   deferred(
      () => [
         resting(layout()),
         model.laneTokens(),
         model.unreadOnly(),
         model.laneEpoch(),
         // The panel's pill and copy count the read state too: a row swipe or
         // another tab's mark moves them while the pane rests.
         model.readRev(),
         model.saved(),
         model.instance(),
         model.snapshot(),
         restingRetry(),
      ],
      ([now]) => {
         const my = ++restingGen
         if (!now) return
         void s
            .restingState()
            .catch(() => null)
            .then((o) => {
               if (!o || my !== restingGen || !resting(layout())) return
               if (model.rendering()) return restingRetry.update((n) => n + 1)
               paint(() => s.renderResting(o))
            })
      },
   )
   // (.then runs outside any effect, so those reads subscribe nothing.)

   // ── listSurface ─────────────────────────────────────────────────────────────
   // The list's WINDOW changed without a list command (a Show-read flip, a typed
   // query, an explicit lane entry, an instance change): let the list decide
   // between nothing, invalidate (hidden) and rebuild (on screen). A mark is not
   // here: the frozen view keeps its rows (spec §5.2, D32).
   deferred(
      () => [layout().listMounted, model.laneTokens(), model.unreadOnly(), model.laneEpoch(), model.instance()],
      ([listMounted]) => {
         paint(() => {
            const build = s.reconcileList(listMounted)
            if (build)
               build.then(
                  () => s.afterListBuild(),
                  (e: unknown) => s.onListError(e),
               )
         })
      },
   )

   // ── listRows ────────────────────────────────────────────────────────────────
   // Read/unread weight, stars and the current-row highlight follow the read
   // state (the overlay and the counts), the saved set, the pages the window
   // absorbed and the cursor. Under split with a live pane, a cursor
   // the READER moved brings its row along (followCursor refreshes too) — but
   // not on the crossing itself, whose re-layout tail (app.ts relayoutPane)
   // rebuilds or follows on its own. A cursor the LIST moved (its own row step,
   // with no live reader) needs nothing: selectRow already painted it. A list
   // hidden behind the single-surface reader re-derives on its way back.
   deferred(
      () => [
         layout().listMounted,
         layout().split,
         layout().readerLive,
         model.cursor(),
         model.readRev(),
         model.stateRev(),
         model.saved(),
         model.windowRev(),
      ],
      ([listMounted, split, readerLive, c, readRev, stateRev, saved, windowRev], prev) => {
         if (!listMounted) return
         // A split pane with nothing under the cursor has no row to follow, but it
         // may have no ROWS either: a guarded placeholder landing (a reload onto a
         // caught-up #pos) moves nothing tracked here and runs no list command.
         // followCursor rebuilds only a window built for another membership.
         if (split && c.chron < 0) paint(s.followListCursor)
         if (prev !== null && prev[0] === listMounted && prev[1] === split) {
            const moved = prev[3].chron !== c.chron
            const becameLive = !prev[2] && readerLive
            if (split && readerLive && (moved || becameLive)) return paint(s.followListCursor)
            const onlyCursor =
               prev[2] === readerLive &&
               prev[4] === readRev &&
               prev[5] === stateRev &&
               prev[6] === saved &&
               prev[7] === windowRev
            if (onlyCursor && !readerLive) return
         }
         paint(s.refreshListRows)
      },
   )

   // ── listGrowth ──────────────────────────────────────────────────────────────
   // Every adopted snapshot reopens the top of an on-screen list (the "N new"
   // pill, S21) — once per snapshot, never for a layout change.
   deferred(
      () => [layout().listMounted, model.snapshot()],
      ([listMounted, n], prev) => {
         if (prev === null || prev[1] === n) return
         if (listMounted) paint(s.listGrown)
      },
   )

   // ── pickerRows ──────────────────────────────────────────────────────────────
   // An open picker's rows, badges and counts follow the lane, the read
   // state, the saved set and the state itself.
   deferred(
      () => [
         model.laneTokens(),
         model.readRev(),
         model.stateRev(),
         model.saved(),
         model.snapshot(),
         model.unreadOnly(),
         model.categoryMode(),
         model.minTier(),
         model.instance(),
      ],
      () => {
         if (s.pickerOpen()) paint(s.renderPicker)
      },
   )
}
