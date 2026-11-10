import { beforeEach, describe, expect, it, vi } from "vitest"

// effects.ts registers the REAL derived-paint table against injected surfaces,
// so this suite drives it with fakes and counts. A fresh module registry per
// case: the model, the layout record and the effects must share one instance
// (docs/superpowers/plans/2026-09-15-frontend-architecture-trio-index.md §2).
let model: typeof import("./model")
let signals: typeof import("./signals")
let effects: typeof import("./effects")

const tick = () => new Promise((r) => setTimeout(r))
// What readstate.ts does on every overlay change (a mark, an acknowledgement,
// another tab's write): the read-state revision moves.
const read = () => model.readRev.update((n) => n + 1)

const CHROME: IChrome = { has_left: true, has_right: true, right_count: 2 }
// The resting panel nav.restingState answers: the placeholder IShowFeed.
const PANEL: IShowFeed = { ...CHROME, article: { f: 1, a: 0, p: 0, t: "T", l: "", c: "" }, placeholder: true }

function fakes() {
   return {
      unreadTotal: vi.fn(() => 3),
      setListTitle: vi.fn(),
      applyUnreadTotal: vi.fn(),
      refreshSettingsStatus: vi.fn(),
      chromeOf: vi.fn((): IChrome | null => CHROME),
      applyChrome: vi.fn(),
      paintSaveButton: vi.fn(),
      isShownRead: vi.fn<(id: number) => boolean>(() => true),
      paintKeepUnread: vi.fn(),
      paintLaneLabel: vi.fn(),
      paintReadCount: vi.fn(),
      restingState: vi.fn(async (): Promise<IShowFeed | null> => null),
      renderResting: vi.fn(),
      reconcileList: vi.fn<(mounted: boolean) => Promise<void> | null>(() => null),
      afterListBuild: vi.fn(),
      onListError: vi.fn(),
      refreshListRows: vi.fn(),
      followListCursor: vi.fn(),
      listGrown: vi.fn(),
      pickerOpen: vi.fn(() => false),
      renderPicker: vi.fn(),
      onPaintError: vi.fn(),
   }
}

beforeEach(async () => {
   vi.resetModules()
   model = await import("./model")
   signals = await import("./signals")
   effects = await import("./effects")
})

describe("titleAndBadge", () => {
   it("tallies once on registration and applies the total", () => {
      const s = fakes()
      effects.registerEffects(s)
      expect(s.unreadTotal).toHaveBeenCalledTimes(1)
      expect(s.applyUnreadTotal).toHaveBeenCalledWith(3)
   })

   it("re-tallies when the read state, the counts or the instance moves — not on a cursor move or a snapshot", () => {
      const s = fakes()
      effects.registerEffects(s)
      model.cursor.set({ chron: 4, feedId: 1 })
      model.snapshot.update((n) => n + 1) // a gen adoption bumps stateRev too; the snapshot alone counts nothing
      expect(s.unreadTotal).toHaveBeenCalledTimes(1)
      read()
      expect(s.unreadTotal).toHaveBeenCalledTimes(2)
      model.stateRev.update((n) => n + 1)
      expect(s.unreadTotal).toHaveBeenCalledTimes(3)
      model.instance.set("inst-2")
      expect(s.unreadTotal).toHaveBeenCalledTimes(4)
      model.minTier.set(2) // the badge counts what the threshold shows (D189)
      expect(s.unreadTotal).toHaveBeenCalledTimes(5)
      expect(s.applyUnreadTotal).toHaveBeenLastCalledWith(3)
   })

   it("a tally that throws is reported, and the next change tallies again", () => {
      const s = fakes()
      s.unreadTotal.mockImplementationOnce(() => {
         throw new Error("blip")
      })
      effects.registerEffects(s)
      expect(s.onPaintError).toHaveBeenCalledWith(new Error("blip"))
      expect(s.applyUnreadTotal).not.toHaveBeenCalled()
      read()
      expect(s.applyUnreadTotal).toHaveBeenCalledWith(3)
   })

   it("sets the list's title while the list holds focus, and again when what it names moves", () => {
      const s = fakes()
      effects.registerEffects(s)
      expect(s.setListTitle).toHaveBeenCalledTimes(1)
      model.laneTokens.set(["news"])
      expect(s.setListTitle).toHaveBeenCalledTimes(2)
      model.focus.set("reader") // the reader names its own article on render
      model.laneTokens.set(["tech"])
      expect(s.setListTitle).toHaveBeenCalledTimes(2)
      model.focus.set("list")
      expect(s.setListTitle).toHaveBeenCalledTimes(3)
   })
})

describe("pickerStatus", () => {
   it("refills the settings footer when the refresh error, the snapshot or the state moves", () => {
      const s = fakes()
      effects.registerEffects(s)
      s.refreshSettingsStatus.mockClear()
      model.refreshError.set("boom")
      expect(s.refreshSettingsStatus).toHaveBeenCalledTimes(1)
      model.refreshError.set("boom") // equal value: nothing to refill
      expect(s.refreshSettingsStatus).toHaveBeenCalledTimes(1)
      model.snapshot.update((n) => n + 1)
      expect(s.refreshSettingsStatus).toHaveBeenCalledTimes(2)
      model.stateRev.update((n) => n + 1) // fetched_at adopted in place
      expect(s.refreshSettingsStatus).toHaveBeenCalledTimes(3)
      model.cursor.set({ chron: 1, feedId: 1 })
      read()
      expect(s.refreshSettingsStatus).toHaveBeenCalledTimes(3)
   })
})

describe("readerChrome (D126)", () => {
   const goLive = () =>
      signals.batch(() => {
         model.split.set(true)
         model.readerPainted.set(true)
         model.cursor.set({ chron: 5, feedId: 1 })
      })
   const live = () => {
      const s = fakes()
      effects.registerEffects(s)
      goLive()
      s.chromeOf.mockClear()
      s.applyChrome.mockClear()
      return s
   }

   it("projects once the reader turns live, and paints what it projects", () => {
      const s = fakes()
      effects.registerEffects(s)
      expect(s.chromeOf).not.toHaveBeenCalled()
      goLive()
      expect(s.chromeOf).toHaveBeenCalledTimes(1)
      expect(s.applyChrome).toHaveBeenCalledExactlyOnceWith(CHROME, false)
   })

   it("projects synchronously when an input moves without a render, and applies the result", () => {
      const s = live()
      read() // a row swipe, another tab's mark — no render
      expect(s.chromeOf).toHaveBeenCalledTimes(1)
      expect(s.applyChrome).toHaveBeenCalledExactlyOnceWith(CHROME, false)
   })

   // A landing's render paints the chrome its own IShowFeed carries; the
   // projection runs once after the command, over the state it left — a write
   // that landed while the landing awaited (another tab's mark) included.
   it("waits out a command, then projects once over the state it left", () => {
      const s = live()
      model.rendering.set(true) // guard() holds it across fn() + render
      signals.batch(() => {
         model.cursor.set({ chron: 6, feedId: 1 }) // resolve()'s commit…
         read() // …with its own mark
      })
      read() // another tab's mark while the landing awaits
      expect(s.chromeOf).not.toHaveBeenCalled()
      model.rendering.set(false)
      expect(s.chromeOf).toHaveBeenCalledTimes(1)
      expect(s.applyChrome).toHaveBeenCalledTimes(1)
   })

   it("a command that moved no chrome input projects nothing after it", () => {
      const s = live()
      model.rendering.set(true)
      model.rendering.set(false)
      expect(s.chromeOf).not.toHaveBeenCalled()
   })

   // What nav's chromeOf started settles by moving an atom: the view it opened
   // (model.viewOpened), the at=<id> page that placed the cursor (windowRev).
   it("re-projects on each read-API input: the counts, a page absorbed, the view opening, an explicit entry, an instance", () => {
      const s = live()
      for (const bump of [
         () => model.stateRev.update((n) => n + 1),
         () => model.windowRev.update((n) => n + 1),
         () => model.viewOpened.update((n) => n + 1),
         () => model.laneEpoch.update((n) => n + 1),
         () => model.instance.set("inst-2"),
      ])
         bump()
      expect(s.chromeOf).toHaveBeenCalledTimes(5)
   })

   it("projects nothing while the reader is not live", () => {
      const s = fakes()
      effects.registerEffects(s)
      read()
      model.snapshot.update((n) => n + 1)
      model.viewOpened.update((n) => n + 1)
      expect(s.chromeOf).not.toHaveBeenCalled()
   })

   it("a layout move that leaves the chrome inputs alone projects nothing", () => {
      const s = live()
      model.paneHidden.set(true) // moves layout()'s identity, not readerLive
      expect(s.chromeOf).not.toHaveBeenCalled()
   })

   it("a null projection paints nothing", () => {
      const s = live()
      s.chromeOf.mockReturnValue(null)
      read()
      expect(s.applyChrome).not.toHaveBeenCalled()
   })

   it("pulses only when articles arrived, never for a mark", () => {
      const s = live()
      signals.batch(() => {
         model.snapshot.update((n) => n + 1)
         model.storeGrown.update((n) => n + 1)
      })
      expect(s.applyChrome).toHaveBeenLastCalledWith(CHROME, true)
      read()
      expect(s.applyChrome).toHaveBeenLastCalledWith(CHROME, false)
   })
})

describe("saveButton", () => {
   it("paints enablement and the star from the cursor, the saved set and the paint", () => {
      const s = fakes()
      effects.registerEffects(s)
      expect(s.paintSaveButton).toHaveBeenLastCalledWith(false, false) // nothing painted
      signals.batch(() => {
         model.readerPainted.set(true)
         model.cursor.set({ chron: 3, feedId: 1 })
      })
      expect(s.paintSaveButton).toHaveBeenLastCalledWith(true, false)
      model.saved.set([3]) // the article on screen was saved
      expect(s.paintSaveButton).toHaveBeenLastCalledWith(true, true)
      model.saved.set([1]) // …and un-saved again
      model.readerPainted.set(false) // a placeholder replaced the article
      expect(s.paintSaveButton).toHaveBeenLastCalledWith(false, false)
   })
})

describe("keepUnread", () => {
   it("paints enablement and the pressed state from the cursor, the paint and the article's read flag", () => {
      const s = fakes()
      effects.registerEffects(s)
      expect(s.paintKeepUnread).toHaveBeenLastCalledWith(false, false) // nothing painted
      expect(s.isShownRead).not.toHaveBeenCalled() // no article: no flag to read
      signals.batch(() => {
         model.readerPainted.set(true)
         model.cursor.set({ chron: 3, feedId: 1 })
      })
      expect(s.isShownRead).toHaveBeenLastCalledWith(3)
      expect(s.paintKeepUnread).toHaveBeenLastCalledWith(true, false) // read: not kept unread
      s.isShownRead.mockReturnValue(false)
      read() // `u`, the toggle or the mark menu moved the overlay
      expect(s.paintKeepUnread).toHaveBeenLastCalledWith(true, true)
      s.isShownRead.mockReturnValue(true)
      read() // …and the toggle again: read
      expect(s.paintKeepUnread).toHaveBeenLastCalledWith(true, false)
      model.readerPainted.set(false) // a placeholder replaced the article
      expect(s.paintKeepUnread).toHaveBeenLastCalledWith(false, false)
   })

   it("re-reads the flag when the counts, an absorbed page or the instance moves — another device's write", () => {
      const s = fakes()
      effects.registerEffects(s)
      signals.batch(() => {
         model.readerPainted.set(true)
         model.cursor.set({ chron: 3, feedId: 1 })
      })
      s.paintKeepUnread.mockClear()
      s.isShownRead.mockReturnValue(false)
      model.stateRev.update((n) => n + 1)
      expect(s.paintKeepUnread).toHaveBeenLastCalledWith(true, true)
      s.isShownRead.mockReturnValue(true)
      model.windowRev.update((n) => n + 1)
      expect(s.paintKeepUnread).toHaveBeenLastCalledWith(true, false)
      model.instance.set("inst-2")
      expect(s.paintKeepUnread).toHaveBeenCalledTimes(3)
      model.saved.set([3]) // ★ is not its input
      model.laneTokens.set(["news"])
      model.unreadOnly.set(true)
      model.laneEpoch.update((n) => n + 1) // nor is a lane entry
      expect(s.paintKeepUnread).toHaveBeenCalledTimes(3)
   })

   // nav.isShownRead asks the active view for the card first, and the page an
   // open absorbed moved windowRev before nav held the view (D126): a Show-read
   // flip leaves the article on screen over no view (the card cache answers
   // meanwhile), so the flag is re-read once it opens, from the view's card.
   it("re-reads the flag when the entered lane's view opens (D126)", () => {
      const s = fakes()
      effects.registerEffects(s)
      signals.batch(() => {
         model.readerPainted.set(true)
         model.cursor.set({ chron: 3, feedId: 1 })
      })
      s.isShownRead.mockReturnValue(false) // the flag before the view opened
      model.windowRev.update((n) => n + 1)
      expect(s.paintKeepUnread).toHaveBeenLastCalledWith(true, true)
      s.isShownRead.mockReturnValue(true) // the view nav now holds has it, read
      model.viewOpened.update((n) => n + 1)
      expect(s.paintKeepUnread).toHaveBeenLastCalledWith(true, false)
   })
})

describe("laneLabel", () => {
   it("repaints the lane capsule when the lane, the instance or the snapshot moves", () => {
      const s = fakes()
      effects.registerEffects(s)
      expect(s.paintLaneLabel).toHaveBeenCalledTimes(1)
      model.laneTokens.set(["news"])
      model.instance.set("inst-2")
      model.snapshot.update((n) => n + 1) // a feed renamed by a refresh
      expect(s.paintLaneLabel).toHaveBeenCalledTimes(4)
      // The threshold's dots (D189): the stored threshold, and the
      // state, whose rprof makes it effective.
      model.minTier.set(2)
      model.stateRev.update((n) => n + 1)
      expect(s.paintLaneLabel).toHaveBeenCalledTimes(6)
      model.cursor.set({ chron: 9, feedId: 2 })
      read()
      expect(s.paintLaneLabel).toHaveBeenCalledTimes(6)
   })
})

describe("readCount", () => {
   it("repaints the Read pill's count when the lane, the counts, the read state or the instance moves", () => {
      const s = fakes()
      effects.registerEffects(s)
      expect(s.paintReadCount).toHaveBeenCalledTimes(1)
      model.laneTokens.set(["news"])
      model.stateRev.update((n) => n + 1)
      read()
      model.instance.set("inst-2")
      model.minTier.set(2) // the count is what the threshold shows (D189)
      expect(s.paintReadCount).toHaveBeenCalledTimes(6)
      model.cursor.set({ chron: 9, feedId: 2 }) // a row step counts nothing
      model.snapshot.update((n) => n + 1) // an adoption counts through stateRev, not the snapshot
      expect(s.paintReadCount).toHaveBeenCalledTimes(6)
   })
})

describe("restingPane (D4)", () => {
   const splitList = () =>
      signals.batch(() => {
         model.split.set(true)
         model.focus.set("list")
      })

   it("paints the panel wherever the reader is mounted with no live article, never for the list alone", async () => {
      const s = fakes()
      s.restingState.mockResolvedValue(PANEL)
      effects.registerEffects(s)
      await tick()
      expect(s.restingState).not.toHaveBeenCalled() // narrow, the list alone: no reader is mounted
      model.focus.set("reader") // narrow, the reader surface on a placeholder (a lane entry on the phone)
      await tick()
      expect(s.renderResting).toHaveBeenCalledExactlyOnceWith(PANEL)
      model.focus.set("list")
      await tick()
      expect(s.restingState).toHaveBeenCalledTimes(1) // the list alone again: nothing to paint
      splitList()
      await tick()
      expect(s.renderResting).toHaveBeenCalledTimes(2) // the split pane beside the list
   })

   it("never paints over a live reader, on either surface", async () => {
      const s = fakes()
      s.restingState.mockResolvedValue(PANEL)
      signals.batch(() => {
         model.readerPainted.set(true)
         model.cursor.set({ chron: 2, feedId: 1 })
      })
      effects.registerEffects(s)
      model.focus.set("reader")
      await tick()
      splitList()
      await tick()
      expect(s.restingState).not.toHaveBeenCalled()
   })

   it("repaints when what the panel counts moves — not on a cursor step, a pane toggle or an idle command", async () => {
      const s = fakes()
      s.restingState.mockResolvedValue(PANEL)
      effects.registerEffects(s)
      splitList()
      await tick()
      s.restingState.mockClear()
      model.cursor.set({ chron: 4, feedId: 1 }) // the list's row step
      model.paneHidden.set(true)
      model.rendering.set(true)
      model.rendering.set(false)
      await tick()
      expect(s.restingState).not.toHaveBeenCalled()
      model.laneTokens.set(["news"])
      await tick()
      expect(s.restingState).toHaveBeenCalledTimes(1)
   })

   it("repaints when the read state or the saved set moves — its pill and copy count them", async () => {
      const s = fakes()
      s.restingState.mockResolvedValue(PANEL)
      effects.registerEffects(s)
      splitList()
      await tick()
      s.restingState.mockClear()
      read() // a row swipe, another tab's mark
      await tick()
      expect(s.restingState).toHaveBeenCalledTimes(1)
      model.saved.set([3]) // a row ★
      await tick()
      expect(s.restingState).toHaveBeenCalledTimes(2)
      model.cursor.set({ chron: 4, feedId: 1 }) // still not on a row step
      await tick()
      expect(s.restingState).toHaveBeenCalledTimes(2)
   })

   it("a probe that lands while a command holds rendering is retried once the hold ends", async () => {
      const lands: Array<(o: IShowFeed) => void> = []
      const s = fakes()
      s.restingState.mockImplementation(() => new Promise<IShowFeed>((r) => lands.push(r)))
      effects.registerEffects(s)
      splitList() // the crossing's flush starts the probe…
      model.rendering.set(true) // …then relayoutPane's list rebuild takes its hold
      lands[0](PANEL)
      await tick()
      expect(s.renderResting).not.toHaveBeenCalled() // never over a command
      model.rendering.set(false) // the rebuild reached first paint; no input moved
      expect(s.restingState).toHaveBeenCalledTimes(2)
      lands[1](PANEL)
      await tick()
      expect(s.renderResting).toHaveBeenCalledExactlyOnceWith(PANEL)
   })

   it("drops a probe that lands after an article opened", async () => {
      const lands: Array<(o: IShowFeed) => void> = []
      const s = fakes()
      s.restingState.mockImplementation(() => new Promise<IShowFeed>((r) => lands.push(r)))
      effects.registerEffects(s)
      splitList()
      signals.batch(() => {
         model.readerPainted.set(true)
         model.cursor.set({ chron: 2, feedId: 1 })
      })
      lands[0](PANEL)
      await tick()
      expect(s.renderResting).not.toHaveBeenCalled()
   })

   it("waits out the boot hold and paints once over the state the first route left", async () => {
      const s = fakes()
      s.restingState.mockResolvedValue(PANEL)
      model.rendering.set(true) // app.ts's boot hold
      effects.registerEffects(s)
      splitList()
      model.laneTokens.set(["news"]) // route()'s lane write
      await tick()
      expect(s.restingState).not.toHaveBeenCalled()
      model.rendering.set(false)
      await tick()
      expect(s.restingState).toHaveBeenCalledTimes(1)
   })
})

describe("listSurface", () => {
   it("reconciles the list when its membership inputs move, with the mounted flag", () => {
      const s = fakes()
      effects.registerEffects(s)
      s.reconcileList.mockClear()
      model.unreadOnly.set(true)
      expect(s.reconcileList).toHaveBeenLastCalledWith(true) // focus list → mounted
      model.focus.set("reader") // single-surface reader: the list is not mounted
      model.laneEpoch.update((n) => n + 1)
      expect(s.reconcileList).toHaveBeenLastCalledWith(false)
   })

   it("an instance change rebuilds the list; a mark does not (the frozen view keeps its rows, D32)", () => {
      const s = fakes()
      effects.registerEffects(s)
      s.reconcileList.mockClear()
      read()
      model.stateRev.update((n) => n + 1)
      expect(s.reconcileList).not.toHaveBeenCalled()
      model.instance.set("inst-2")
      expect(s.reconcileList).toHaveBeenCalledTimes(1)
   })

   it("waits out a command, then runs once over the state it left (S16)", () => {
      const s = fakes()
      effects.registerEffects(s)
      s.reconcileList.mockClear()
      model.rendering.set(true)
      model.laneTokens.set(["news"])
      model.laneTokens.set(["tech"])
      expect(s.reconcileList).not.toHaveBeenCalled()
      model.rendering.set(false)
      expect(s.reconcileList).toHaveBeenCalledTimes(1)
   })

   it("chains the search bar's re-sync after a rebuild, and reports a failed one", async () => {
      const s = fakes()
      effects.registerEffects(s)
      s.reconcileList.mockReturnValueOnce(Promise.resolve())
      model.laneTokens.set(["q:x"])
      await tick()
      expect(s.afterListBuild).toHaveBeenCalledTimes(1)
      const boom = new Error("pack 404")
      s.reconcileList.mockReturnValueOnce(Promise.reject(boom))
      model.laneTokens.set(["q:xy"])
      await tick()
      expect(s.onListError).toHaveBeenCalledWith(boom)
   })
})

describe("listRows", () => {
   const splitLive = () =>
      signals.batch(() => {
         model.split.set(true)
         model.readerPainted.set(true)
         model.cursor.set({ chron: 1, feedId: 1 })
      })

   it("re-derives the rows of a mounted list when the read state, the counts, the saved set or a page moves", () => {
      const s = fakes()
      effects.registerEffects(s)
      s.refreshListRows.mockClear()
      read()
      model.stateRev.update((n) => n + 1)
      model.saved.set([4])
      model.windowRev.update((n) => n + 1)
      expect(s.refreshListRows).toHaveBeenCalledTimes(4)
      model.focus.set("reader") // hidden behind the single-surface reader
      read()
      expect(s.refreshListRows).toHaveBeenCalledTimes(4)
   })

   it("brings the split pane's cursor row along after a reader-side step, once", () => {
      const s = fakes()
      effects.registerEffects(s)
      splitLive()
      s.followListCursor.mockClear()
      s.refreshListRows.mockClear()
      model.rendering.set(true)
      model.cursor.set({ chron: 2, feedId: 1 })
      read()
      model.rendering.set(false)
      expect(s.followListCursor).toHaveBeenCalledTimes(1)
      expect(s.refreshListRows).not.toHaveBeenCalled()
   })

   // Discriminates deferred()'s rewrite (D4/task-9): registration itself now
   // happens under app.ts's boot hold, so this effect's very first run sees
   // model.rendering() already true and must freeze its PRE-hold baseline
   // (cursor -1, not live) rather than treat the held state as unprimed. A
   // diffed() whose hold bailed before ever touching `last` (the earlier skip
   // gate) would hand this body `prev: null` on release, read that as "nothing
   // moved", and call refreshListRows instead —
   // silently leaving the split pane unbuilt for a #pos deep link that lands
   // entirely inside a held boot (see split.e2e.test.ts's "builds the list pane
   // beside a #pos deep link", the regression this pins at the unit level).
   // model.split is set BEFORE the hold, mirroring app.ts's real order
   // (initSplit() resolves the breakpoint before registerEffects' boot hold
   // begins) — task 10's split-consistency check (prev[1] === split) means a
   // hold that also flips split reads as a crossing, not a #pos landing, and
   // takes the refreshListRows branch, which relayoutPane's own follow covers.
   it("keeps its PRE-hold baseline across a boot hold, so a landing that starts and ends held still reads as moved", () => {
      const s = fakes()
      model.split.set(true) // resolved before the boot hold, as app.ts's init() does
      model.rendering.set(true) // app.ts's boot hold, held before the table registers
      effects.registerEffects(s)
      signals.batch(() => {
         model.readerPainted.set(true)
         model.cursor.set({ chron: 1, feedId: 1 })
      }) // the #pos landing's own writes — still inside the same hold
      model.rendering.set(false) // the boot hold releases once the landing settles
      expect(s.followListCursor).toHaveBeenCalledTimes(1)
      expect(s.refreshListRows).not.toHaveBeenCalled()
   })

   it("under split with nothing under the cursor, a landing that moved nothing still lets the pane build", () => {
      const s = fakes()
      model.split.set(true)
      model.rendering.set(true) // app.ts's boot hold
      effects.registerEffects(s)
      // A reload onto a caught-up #pos: the guarded placeholder landing leaves the
      // cursor at -1 and paints nothing live, and no list command runs.
      model.focus.set("reader")
      model.rendering.set(false)
      expect(s.followListCursor).toHaveBeenCalledTimes(1)
   })

   it("a cursor the list itself moved repaints nothing (selectRow already did)", () => {
      const s = fakes()
      effects.registerEffects(s)
      s.refreshListRows.mockClear()
      model.cursor.set({ chron: 4, feedId: 1 }) // list focus, no live reader
      expect(s.refreshListRows).not.toHaveBeenCalled()
      expect(s.followListCursor).not.toHaveBeenCalled()
   })

   it("a crossing into split refreshes the rows and leaves the follow to the re-layout tail", () => {
      const s = fakes()
      effects.registerEffects(s)
      signals.batch(() => {
         model.readerPainted.set(true)
         model.cursor.set({ chron: 2, feedId: 1 })
      })
      s.refreshListRows.mockClear()
      model.split.set(true) // readerLive turns true on the crossing itself
      expect(s.followListCursor).not.toHaveBeenCalled()
      expect(s.refreshListRows).toHaveBeenCalledTimes(1)
   })
})

describe("listGrowth", () => {
   it("reopens a mounted list's top once per adopted snapshot", () => {
      const s = fakes()
      effects.registerEffects(s)
      expect(s.listGrown).not.toHaveBeenCalled() // registration is not a refresh
      model.snapshot.update((n) => n + 1)
      expect(s.listGrown).toHaveBeenCalledTimes(1)
      model.focus.set("reader") // a layout change is not a new snapshot
      model.focus.set("list")
      expect(s.listGrown).toHaveBeenCalledTimes(1)
   })
})

describe("pickerRows", () => {
   it("repaints an OPEN picker when anything its rows count moves", () => {
      const s = fakes()
      effects.registerEffects(s)
      read()
      expect(s.renderPicker).not.toHaveBeenCalled() // closed
      s.pickerOpen.mockReturnValue(true)
      model.unreadOnly.set(true)
      read()
      model.stateRev.update((n) => n + 1)
      model.instance.set("inst-2")
      model.categoryMode.set(true) // the face's row set changes with the mode
      model.minTier.set(2) // the counts and the threshold button follow it (D189)
      expect(s.renderPicker).toHaveBeenCalledTimes(6)
      model.cursor.set({ chron: 3, feedId: 1 })
      model.windowRev.update((n) => n + 1)
      expect(s.renderPicker).toHaveBeenCalledTimes(6)
   })
})

// The spec's regression guard: one batched navigation write costs each effect
// that depends on it exactly one run, and every other effect none. A future
// effect that reads a signal it should not shows up here as a count.
describe("one landing, one run each", () => {
   it("a guarded landing runs exactly the effects its writes feed, once each", async () => {
      const s = fakes()
      effects.registerEffects(s)
      s.pickerOpen.mockReturnValue(true)
      signals.batch(() => {
         model.split.set(true)
         model.focus.set("reader")
         model.readerPainted.set(true)
         model.cursor.set({ chron: 1, feedId: 1 })
         model.laneTokens.set(["news"])
      })
      await tick()
      for (const fake of Object.values(s)) fake.mockClear()

      // What nav.resolve + guard() do for one reading landing (D3): the cursor
      // and the landing's own mark, in one batch.
      model.rendering.set(true)
      signals.batch(() => {
         model.cursor.set({ chron: 2, feedId: 1 })
         read()
      })
      model.rendering.set(false)
      await tick()

      expect(s.unreadTotal).toHaveBeenCalledTimes(1) // the read state moved
      expect(s.paintReadCount).toHaveBeenCalledTimes(1) // …and with it the lane's count
      expect(s.paintSaveButton).toHaveBeenCalledTimes(1) // cursor moved
      expect(s.paintKeepUnread).toHaveBeenCalledTimes(1) // cursor and its mark, one batch
      expect(s.followListCursor).toHaveBeenCalledTimes(1) // split + live + moved
      expect(s.renderPicker).toHaveBeenCalledTimes(1) // the read state moved, picker open
      expect(s.chromeOf).toHaveBeenCalledTimes(1) // the cursor moved: one projection, after the command
      expect(s.applyChrome).toHaveBeenCalledTimes(1)
      expect(s.refreshListRows).not.toHaveBeenCalled()
      expect(s.reconcileList).not.toHaveBeenCalled()
      expect(s.listGrown).not.toHaveBeenCalled()
      expect(s.setListTitle).not.toHaveBeenCalled()
      expect(s.paintLaneLabel).not.toHaveBeenCalled()
      expect(s.restingState).not.toHaveBeenCalled()
      expect(s.refreshSettingsStatus).not.toHaveBeenCalled()
      expect(s.applyUnreadTotal).not.toHaveBeenCalled() // the tally came back equal
   })
})

describe("a surface that throws", () => {
   it("is reported, and neither the flush nor the writer sees the error", () => {
      const s = fakes()
      s.paintLaneLabel.mockImplementation(() => {
         throw new Error("paint broke")
      })
      effects.registerEffects(s) // the first run throws too
      s.onPaintError.mockClear()
      expect(() => model.laneTokens.set(["news"])).not.toThrow()
      expect(s.onPaintError).toHaveBeenCalledExactlyOnceWith(new Error("paint broke"))
      expect(s.reconcileList).toHaveBeenCalled() // later effects in the same flush still ran
   })

   // Every surface call goes through paint(), synchronous and async alike. Each
   // row makes ONE surface throw and drives the write (or the settle) that
   // reaches it: the error is reported and never reaches the writer.
   type Fakes = ReturnType<typeof fakes>
   const live = () =>
      signals.batch(() => {
         model.split.set(true)
         model.readerPainted.set(true)
         model.cursor.set({ chron: 5, feedId: 1 })
      })
   const cases: Array<{ surface: keyof Fakes; drive: (s: Fakes) => void }> = [
      { surface: "applyUnreadTotal", drive: read },
      { surface: "setListTitle", drive: () => model.laneTokens.set(["news"]) },
      { surface: "refreshSettingsStatus", drive: () => model.refreshError.set("boom") },
      { surface: "chromeOf", drive: live },
      { surface: "applyChrome", drive: live },
      { surface: "paintSaveButton", drive: () => model.saved.set([3]) },
      { surface: "paintKeepUnread", drive: read },
      { surface: "paintLaneLabel", drive: () => model.instance.set("inst-2") },
      { surface: "paintReadCount", drive: read },
      {
         surface: "renderResting",
         drive: (s) => {
            s.restingState.mockResolvedValue(PANEL)
            signals.batch(() => {
               model.split.set(true)
               model.focus.set("list")
            })
         },
      },
      { surface: "reconcileList", drive: () => model.unreadOnly.set(true) },
      {
         surface: "followListCursor",
         drive: () => {
            live()
            model.rendering.set(true)
            model.cursor.set({ chron: 6, feedId: 1 })
            model.rendering.set(false)
         },
      },
      { surface: "refreshListRows", drive: read },
      { surface: "listGrown", drive: () => model.snapshot.update((n) => n + 1) },
      {
         surface: "renderPicker",
         drive: (s) => {
            s.pickerOpen.mockReturnValue(true)
            model.unreadOnly.set(true)
         },
      },
   ]
   it.each(cases)("$surface is reported, never rethrown to the write that reached it", async ({ surface, drive }) => {
      const s = fakes()
      const boom = new Error(`${surface} broke`)
      s[surface].mockImplementation(() => {
         throw boom
      })
      effects.registerEffects(s)
      s.onPaintError.mockClear()
      expect(() => drive(s)).not.toThrow()
      await tick()
      expect(s.onPaintError).toHaveBeenCalledWith(boom)
   })
})
