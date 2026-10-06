import { describe, it, expect, vi, beforeEach, afterEach } from "vitest"

// list.ts captures its container at setup() and holds module-scoped paging
// state, so each test gets a fresh instance via vi.resetModules() + dynamic
// import. ./data and ./nav are mocked (no real fetches / localStorage); ./fmt's
// timeAgo is stubbed to a deterministic string.

const data = vi.hoisted(() => {
   // The ACTIVE mount id. Per-store device state is namespaced by it (chronIdx
   // and feed ids are only unique within one store), and list.ts stamps the
   // row-swipe undo snapshot with it — so the mock is settable, and the swipe
   // block's beforeEach resets it to home.
   let mid = "0"
   const mock = {
      db: { total_art: 0, feeds: {} } as IDB,
      _arts: new Map<number, IArticle>(),
      // Largest chron <= from whose article exists and matches the active filter
      // (mirrors data.findLeft over filter.feeds); -1 when none.
      findLeft: vi.fn(async (from: number) => {
         for (let i = from; i >= 0; i--) {
            const a = mock._arts.get(i)
            if (!a) continue
            if (nav.filter.feeds.size > 0 && !nav.filter.feeds.has(a.f)) continue
            return i
         }
         return -1
      }),
      // Smallest chron >= from whose article exists and matches the active filter
      // (mirrors data.findRight over filter.feeds); -1 when none.
      findRight: vi.fn(async (from: number) => {
         for (let i = from; i < mock.db.total_art; i++) {
            const a = mock._arts.get(i)
            if (!a) continue
            if (nav.filter.feeds.size > 0 && !nav.filter.feeds.has(a.f)) continue
            return i
         }
         return -1
      }),
      loadArticle: vi.fn(async (chron: number) => mock._arts.get(chron)!),
      loadMeta: vi.fn(async (chron: number) => {
         const a = mock._arts.get(chron)!
         return { f: a.f, w: a.p || a.a, t: a.t }
      }),
      feedTitle: vi.fn((id: number) => "Feed" + id),
      // Resident after the anchor walk; the list reads it to sync nav.select's
      // feed arg when it makes the resolved anchor the current selection.
      getFeedId: vi.fn(async (chron: number) => mock._arts.get(chron)!.f),
      // Only `.mid` is read by list.ts (the row-swipe undo's mount stamp).
      activeStore: vi.fn(() => ({ mid })),
      _setMid: (m: string) => (mid = m),
   }
   return mock
})
vi.mock("./data", () => data)

const nav = vi.hoisted(() => {
   const filter = { feeds: new Map<number, number>(), active: false, saved: false, search: false, watch: false }
   let seen: Record<string, number> = {}
   let saved = new Set<number>()
   let searchTerm = ""
   let searchScopeTok = ""
   let unreadOnly = false
   // Reader position + list anchor (settable per test). Default -1 == "newest"
   // (no valid reader article), so render() lays a newest-first feed like before.
   let pos = -1
   let anchor = -1
   // list.ts's refresh() now reads model.seen/model.saved directly (they're what
   // seen.ts/saved.ts publish on every real write) instead of re-parsing
   // localStorage per row — so this mock's `seen`/`saved`
   // must mirror into whichever `./model` instance the test currently has
   // (rebound per test via `_setModel`, since vi.resetModules() gives every
   // test a fresh model registry). Every mutator below calls syncModel().
   let modelRef: typeof import("./model") | null = null
   function syncModel() {
      modelRef?.seen.set({ ...seen })
      modelRef?.saved.set([...saved])
   }
   return {
      filter,
      _setModel: (m: typeof import("./model")) => {
         modelRef = m
         syncModel()
      },
      _syncModel: syncModel,
      _setSeen: (s: Record<string, number>) => {
         seen = s
         syncModel()
      },
      _setSaved: (s: number[]) => {
         saved = new Set(s)
         syncModel()
      },
      _setSearch: (term: string) => {
         filter.search = true
         filter.active = true
         searchTerm = term
      },
      _setPos: (p: number) => (pos = p),
      // Set both the reader position and the list anchor (the common case: the
      // list anchors at the article the reader sits on).
      _setAnchor: (a: number) => {
         anchor = a
         pos = a
      },
      // Set ONLY the list anchor (leave pos), simulating listAnchor resolving a
      // resume / oldest position with no live reader article.
      _setListAnchor: (a: number) => (anchor = a),
      isSearchFilter: vi.fn(() => filter.search),
      // The other two filter-mode read accessors (ENG4), reading the same mock
      // `filter` object the cases below seed — list.ts now calls these instead of
      // reaching into nav.filter.saved / nav.filter.active.
      isSavedFilter: vi.fn(() => filter.saved),
      isFilterActive: vi.fn(() => filter.active),
      // The lane reads (nav lanes P2), answered from the same mock `filter` the
      // cases seed — exactly what the real lane answers for each mode.
      laneDividers: vi.fn(() => !filter.saved && !filter.search && !filter.watch),
      lanePeek: vi.fn(() => filter.saved || filter.search || filter.watch),
      laneChronOrdered: vi.fn(() => !filter.saved),
      // "" outside search, as the real accessor answers — the list's term
      // highlighting keys on it.
      searchQuery: vi.fn(() => (filter.search ? searchTerm : "")),
      // RDR8 — the lane an active query is scoped to; "" unless a test sets one.
      searchScope: vi.fn(() => searchScopeTok),
      _setSearchScope: (t: string) => (searchScopeTok = t),
      // Search snapshot cards (fe-opt#F1): default undefined so renderSearch takes
      // its defensive loadMeta fallback, matching the existing search-render tests.
      searchCard: vi.fn(() => undefined),
      isUnreadOnly: vi.fn(() => unreadOnly),
      _setUnreadOnly: (v: boolean) => (unreadOnly = v),
      filterKey: vi.fn(() => (filter.saved ? "S" : filter.search ? "q:" + searchTerm : filter.active ? "F" : "")),
      getCurrentFilterKey: vi.fn(() => ""),
      filterLabel: vi.fn((key: string) => (/^\d+$/.test(key) ? data.feedTitle(Number(key)) : key)),
      tokensSuffix: vi.fn(() => (filter.saved ? "!~saved" : filter.active ? "!F" : "")),
      currentChron: vi.fn(() => pos),
      // The list's keyboard cursor sets model.cursor to the selected row (the feed
      // arg is still recorded for assertions; the real setter also clears prefetch).
      select: vi.fn((chron: number) => (pos = chron)),
      anchorChron: vi.fn(() => anchor),
      // The real listAnchor resolves resume/oldest per filter; the list only
      // consumes the resolved chronIdx, so the mock hands back the test's anchor
      // (that resolution is exercised in nav.test.ts against the real nav). ★ Saved
      // has no chronIdx value order to seed from, so — matching real nav — with no
      // explicit anchor it resolves to the FRONT of the queue (save-index 0).
      listAnchor: vi.fn(async () => (filter.saved && anchor === -1 ? ([...saved][0] ?? -1) : anchor)),
      getSeenMap: vi.fn(() => seen),
      isRowUnread: vi.fn((chron: number, feed: number, s: Record<string, number>) => {
         const v = s["feed:" + feed]
         return v === undefined || chron > v
      }),
      // The S57 undo machinery nav re-exports from ./seen. The row-swipe read
      // toggle (RDR14) keeps the snapshot of its OWN raise so the inverse swipe
      // restores the frontier exactly; the ./seen mock below writes `_undo` the
      // way snapshotRaise does.
      _undo: null as null | { prev: Record<string, number | undefined>; to: number },
      pendingFrontierUndo: vi.fn(() => nav._undo),
      markFrontierUndoOffered: vi.fn(),
      undoFrontierMove: vi.fn((u: { prev: Record<string, number | undefined>; to: number }) => {
         for (const [k, prev] of Object.entries(u.prev)) seen[k] = prev ?? -1
         nav._undo = null
         syncModel()
         return true
      }),
      isSaved: vi.fn((chron: number) => saved.has(chron)),
      toggleSaved: vi.fn((chron: number) => {
         if (saved.has(chron)) {
            saved.delete(chron)
            syncModel()
            return false
         }
         saved.add(chron)
         syncModel()
         return true
      }),
      savedCount: vi.fn(() => saved.size),
      // The list's neighbor walk: feed mode delegates to data.findLeft/Right
      // (which read filter.feeds), saved mode walks the explicit set.
      feedLeft: vi.fn(async (from: number) => {
         if (!filter.saved) return data.findLeft(from)
         let res = -1
         for (const c of [...saved].sort((a, b) => a - b)) {
            if (c > from) break
            res = c
         }
         return res
      }),
      feedRight: vi.fn(async (from: number) => {
         if (!filter.saved) return data.findRight(from)
         for (const c of [...saved].sort((a, b) => a - b)) if (c >= from) return c
         return -1
      }),
      // Strict neighbor of MEMBER `chron`: feed mode = the value seam (member ∓ 1);
      // saved mode = save-index step over the insertion-ordered saved set.
      neighborOlder: vi.fn(async (chron: number) => {
         if (!filter.saved) return data.findLeft(chron - 1)
         const order = [...saved]
         const i = order.indexOf(chron)
         return i < 0 ? -1 : (order[i - 1] ?? -1)
      }),
      neighborNewer: vi.fn(async (chron: number) => {
         if (!filter.saved) return data.findRight(chron + 1)
         const order = [...saved]
         const i = order.indexOf(chron)
         return i < 0 ? -1 : (order[i + 1] ?? -1)
      }),
   }
})
vi.mock("./nav", () => nav)

// The two frontier-write primitives list.ts takes straight from ./seen for the
// row-swipe read toggle (RDR14) — a row gesture's scope is one feed and one
// chron, which nav's filter-scoped markAllRead/markUnreadFrom cannot express.
// The mocks apply the SAME writes to the nav mock's seen map (a raise to `pos`
// for the article's feed plus the scope's members; a rewind to chron−1 for each
// member) and record the snapshot recordSeen would have taken, so the tests
// exercise list's own logic rather than a reimplementation of ./seen's.
const seenMod = vi.hoisted(() => ({
   feedKey: (id: number) => "feed:" + id,
   recordSeen: vi.fn((feedId: number, pos: number, scope: { peek: boolean; members: Iterable<number> }) => {
      if (scope.peek) return
      const map = nav.getSeenMap()
      const prev: Record<string, number | undefined> = {}
      for (const id of [feedId, ...scope.members]) {
         const k = "feed:" + id
         if (map[k] !== undefined && map[k] >= pos) continue
         prev[k] = map[k]
         map[k] = pos
      }
      if (Object.keys(prev).length > 0) nav._undo = { prev, to: pos }
      nav._syncModel()
   }),
   markUnreadFrom: vi.fn((chron: number, scope: { peek: boolean; members: Iterable<number> }) => {
      if (scope.peek) return false
      const map = nav.getSeenMap()
      let moved = false
      for (const id of scope.members) {
         const k = "feed:" + id
         if (map[k] === undefined || map[k] <= chron - 1) continue
         map[k] = chron - 1
         moved = true
      }
      if (moved) nav._syncModel()
      return moved
   }),
}))
vi.mock("./seen", () => seenMod)

// list.setup registers the pull-to-refresh action (RDR11) with gestures.ts —
// the real gestures module is harmless here (it only stores the callback), but
// ./refresh would pull the real ./search + ./data graph in behind it.
vi.mock("./refresh", () => ({ refreshNow: vi.fn(async () => "") }))

vi.mock("./fmt", () => ({
   timeAgo: (n: number) => `${n}s`,
   srcColorIndex: (id: number) => id % 8,
   stampSrc: (n: HTMLElement, id: number) => (n.dataset.src = String(id % 8)),
   // Two chrons per "day" so a small fixture spans multiple strata. list.ts
   // relabels through the hoisted-ctx pair; the ctx itself is opaque to it.
   dayLabelCtx: () => ({ nowYear: 0, midnightNow: 0 }),
   dayLabelWith: (n: number) => "D" + Math.floor(n / 2),
   // The real cap-at-999 readout; the "N new" pill shares it with the reader's
   // pending count, so the mock mirrors it rather than inventing a format.
   countBadge: (n: number) => (n > 999 ? "999+" : String(n)),
   CHECK_SVG: "<svg></svg>",
}))

type List = typeof import("./list")
// The directed empty state moved to its own leaf (empty-state.ts) so the reader
// can show it without importing the list surface; it reads the same mocked
// ./data + ./nav + ./fmt this suite installs, so it re-imports alongside `list`.
let emptyStateEl: (typeof import("./empty-state"))["emptyStateEl"]

const art = (over: Partial<IArticle>): IArticle => ({ f: 1, a: 100, p: 0, t: "T", l: "", c: "", ...over }) as IArticle

// Seed the fake index with one article per chron (0..n-1). `feed(chron)` lets a
// test interleave feeds; default everything to feed 1.
function setIndex(n: number, feed: (chron: number) => number = () => 1) {
   data._arts.clear()
   for (let i = 0; i < n; i++) data._arts.set(i, art({ f: feed(i), t: "title " + i, a: i }))
   data.db.total_art = n
}

const $rows = () => Array.from(document.querySelector(".srr-list")!.querySelectorAll<HTMLElement>("a.srr-row"))
const $chrons = () => $rows().map((a) => Number(a.dataset.chron))

describe("list", () => {
   let list: List
   let model: typeof import("./model")
   let container: HTMLElement
   let opened: number[]

   beforeEach(async () => {
      document.body.innerHTML = '<div class="srr-list"></div>'
      container = document.querySelector(".srr-list")!
      opened = []
      // jsdom has no real scroll; keep scrollTo a no-op spy.
      window.scrollTo = vi.fn()
      nav.filter.feeds = new Map()
      nav.filter.active = false
      nav.filter.saved = false
      nav.filter.search = false
      nav.filter.watch = false
      nav._setUnreadOnly(false)
      nav._setSeen({})
      nav._setSaved([])
      nav._setPos(-1)
      nav._setAnchor(-1)
      nav._setSearchScope("")
      vi.resetModules()
      model = await import("./model") // the instance list.ts reads (same registry)
      nav._setModel(model) // rebind the nav mock's seen/saved mirror to this instance
      list = await import("./list")
      emptyStateEl = (await import("./empty-state")).emptyStateEl
      list.setup(container, (chron) => opened.push(chron))
   })

   it("renders rows newest-first with title + feed·age meta", async () => {
      setIndex(4)
      await list.render()
      expect($chrons()).toEqual([3, 2, 1, 0])
      const top = $rows()[0]
      expect(top.querySelector(".srr-row-title")!.textContent).toBe("title 3")
      // Source-first head: feed name leads, age right-aligned beside it.
      expect(top.querySelector(".srr-row-source")!.textContent).toBe("Feed1")
      // timeAgo is stubbed to `${when}s`; when = published || fetched_at (=chron here)
      expect(top.querySelector(".srr-row-age")!.textContent).toBe("3s")
      expect(top.getAttribute("href")).toBe("#3")
   })

   it("inserts a sticky day divider before the first row of each day stratum", async () => {
      // dayLabelWith stub buckets 2 chrons/day; rows 5..0 → D2,D2,D1,D1,D0,D0.
      setIndex(6)
      await list.render()
      const divs = Array.from(document.querySelectorAll(".srr-day-divider"))
      expect(divs.map((d) => d.textContent)).toEqual(["D2", "D1", "D0"])
      // Each divider sits immediately before the newest row of its day.
      expect((divs[0].nextElementSibling as HTMLElement).dataset.chron).toBe("5")
      expect((divs[1].nextElementSibling as HTMLElement).dataset.chron).toBe("3")
   })

   it("omits day dividers in search mode (title hits are cross-time)", async () => {
      setIndex(6)
      nav._setSearch("x")
      await list.render()
      expect(document.querySelectorAll(".srr-day-divider").length).toBe(0)
   })

   it("draws day strata when the LANE says so, not when a mode name is absent", async () => {
      setIndex(6)
      nav.laneDividers.mockReturnValue(false) // a lane with no date order that is neither saved nor search
      try {
         await list.render()
         expect(document.querySelectorAll(".srr-day-divider").length).toBe(0)
      } finally {
         nav.laneDividers.mockImplementation(() => !nav.filter.saved && !nav.filter.search && !nav.filter.watch)
      }
   })

   it("paints skeleton rows immediately, then fills them in place", async () => {
      setIndex(3) // chrons 0,1,2 → titles "title 0..2", newest-first 2,1,0
      // Gate loadMeta so we can inspect the skeleton phase before content lands.
      let release: (() => void) | null = null
      const gate = new Promise<void>((r) => (release = () => r()))
      data.loadMeta.mockImplementation(async (chron: number) => {
         await gate
         const a = data._arts.get(chron)!
         return { f: a.f, w: a.p || a.a, t: a.t }
      })

      const p = list.render()
      // Flush microtasks (the async feed walk) without resolving the gated fills.
      await new Promise((r) => setTimeout(r, 0))
      const skeletons = $rows()
      expect(skeletons.length).toBe(3)
      expect(skeletons.every((r) => r.classList.contains("srr-row-skeleton"))).toBe(true)
      expect(skeletons[0].querySelector(".srr-row-title")!.textContent).toBe("")

      release!()
      await p
      const filled = $rows()
      expect(filled.every((r) => !r.classList.contains("srr-row-skeleton"))).toBe(true)
      expect(filled[0].querySelector(".srr-row-title")!.textContent).toBe("title 2")

      // Restore the default (non-gated) loadMeta so later tests aren't affected.
      data.loadMeta.mockImplementation(async (chron: number) => {
         const a = data._arts.get(chron)!
         return { f: a.f, w: a.p || a.a, t: a.t }
      })
   })

   it("fills packs nearest the navigation anchor first, with bounded concurrency", async () => {
      setIndex(10) // chrons 0..9, all feed 1
      nav._setAnchor(5) // returning to chron 5 → list anchors (centers) there
      const calls: number[] = []
      let release: (() => void) | null = null
      const gate = new Promise<void>((r) => (release = () => r()))
      data.loadMeta.mockImplementation(async (chron: number) => {
         calls.push(chron)
         await gate
         const a = data._arts.get(chron)!
         return { f: a.f, w: a.p || a.a, t: a.t }
      })

      const p = list.render()
      await new Promise((r) => setTimeout(r, 0)) // skeletons placed + first wave dispatched
      // Bounded concurrency: only the pool's width is in flight before any resolve.
      expect(calls.length).toBe(6)
      // …and that first wave is the six rows nearest the anchor (chron 5), never
      // the far ends (0, 9, 1) — content you're looking at loads first.
      expect(calls.slice().sort((a, b) => a - b)).toEqual([3, 4, 5, 6, 7, 8])

      release!()
      await p
      expect($rows().every((r) => !r.classList.contains("srr-row-skeleton"))).toBe(true)

      data.loadMeta.mockImplementation(async (chron: number) => {
         const a = data._arts.get(chron)!
         return { f: a.f, w: a.p || a.a, t: a.t }
      })
   })

   // Default (non-gated) loadMeta, restored by tests that install a gated one.
   const defaultLoadMeta = () =>
      data.loadMeta.mockImplementation(async (chron: number) => {
         const a = data._arts.get(chron)!
         return { f: a.f, w: a.p || a.a, t: a.t }
      })

   it("fires onInteractive at first paint (before fills) and on an empty store", async () => {
      setIndex(3)
      let release: (() => void) | null = null
      const gate = new Promise<void>((r) => (release = () => r()))
      data.loadMeta.mockImplementation(async (chron: number) => {
         await gate
         const a = data._arts.get(chron)!
         return { f: a.f, w: a.p || a.a, t: a.t }
      })
      const cb = vi.fn()
      const p = list.render(false, cb)
      await new Promise((r) => setTimeout(r, 0))
      expect(cb).toHaveBeenCalledTimes(1) // fired at first paint, fills still gated
      release!()
      await p
      expect(cb).toHaveBeenCalledTimes(1) // not re-fired after fills
      defaultLoadMeta()

      // An empty store must STILL fire it — otherwise the surface stays 'busy'.
      data.db.total_art = 0
      const cb2 = vi.fn()
      await list.render(false, cb2)
      expect(cb2).toHaveBeenCalledTimes(1)
   })

   it("fires onInteractive on the show() reuse path (no rebuild)", async () => {
      setIndex(4)
      nav._setAnchor(2) // a rendered row, so show() takes the reuse path
      await list.render()
      const cb = vi.fn()
      await list.show(false, cb) // builtKey matches + row present → reuse
      expect(cb).toHaveBeenCalledTimes(1)
   })

   it("a superseding render aborts the gated one cleanly (no dup rows, bounded waste)", async () => {
      setIndex(20)
      let release: (() => void) | null = null
      const gate = new Promise<void>((r) => (release = () => r()))
      const calls: number[] = []
      data.loadMeta.mockImplementation(async (chron: number) => {
         calls.push(chron)
         await gate
         const a = data._arts.get(chron)!
         return { f: a.f, w: a.p || a.a, t: a.t }
      })
      const p1 = list.render()
      await new Promise((r) => setTimeout(r, 0))
      expect(calls.length).toBe(6) // p1's first pool wave only
      const p2 = list.render() // supersede before releasing
      await new Promise((r) => setTimeout(r, 0))
      expect(calls.length).toBe(12) // + p2's first wave
      release!()
      await Promise.all([p1, p2])
      // p1 dispatched only its first wave (6) then aborted on the token guard; p2
      // ran all 20. 6 + 20 = 26 (not 40), proving the superseded run stops fetching.
      expect(calls.length).toBe(26)
      // One clean set of 20 filled rows — no duplicates from the superseded run.
      expect($rows().length).toBe(20)
      expect($rows().every((r) => !r.classList.contains("srr-row-skeleton"))).toBe(true)
      defaultLoadMeta()
   })

   it("search stops the initial render at one batch (BATCH=30) and pages older via loadMore", async () => {
      // 31 consecutive hits: walk collects first 30 (BATCH), leaving chron 0 for loadMore.
      nav.filter.search = true
      data._arts.clear()
      for (let k = 0; k <= 30; k++) data._arts.set(k, art({ f: 1, a: k, t: "t" + k }))
      data.db.total_art = 31
      await list.render()
      expect($rows().length).toBe(30) // first BATCH of 30 hits
      await list.loadMore()
      expect($rows().length).toBe(31) // the 31st hit paged in
      expect($rows()[30].querySelector(".srr-row-title")!.textContent).toBe("t0")
   })

   it("fillRow falls back to '(untitled)' for an empty title", () => {
      const row = list.rowEl(1, null, {})
      list.fillRow(row, { f: 1, w: 100, t: "" }, {})
      expect(row.querySelector(".srr-row-title")!.textContent).toBe("(untitled)")
   })

   it("relabelDividers builds nothing while every row is still a skeleton", () => {
      const rows = document.createElement("div")
      rows.className = "srr-list-rows"
      rows.append(list.rowEl(2, null, {}), list.rowEl(1, null, {}), list.rowEl(0, null, {}))
      document.querySelector(".srr-list")!.replaceChildren(rows)
      list.__setRowsForTest(rows)
      list.__relabelDividersForTest()
      expect(rows.querySelectorAll(".srr-day-divider").length).toBe(0)
   })

   it("skips the post-fill anchor re-assert after a user scroll gesture", async () => {
      setIndex(10)
      nav._setAnchor(5) // anchoredMid → render positions and would re-assert on fill
      let release: (() => void) | null = null
      const gate = new Promise<void>((r) => (release = () => r()))
      data.loadMeta.mockImplementation(async (chron: number) => {
         await gate
         const a = data._arts.get(chron)!
         return { f: a.f, w: a.p || a.a, t: a.t }
      })
      const scrollSpy = window.scrollTo as unknown as ReturnType<typeof vi.fn>
      const p = list.render()
      await new Promise((r) => setTimeout(r, 0))
      const afterPaint = scrollSpy.mock.calls.length // initial positioning done
      document.dispatchEvent(new Event("wheel")) // user takes over scrolling
      release!()
      await p
      // No additional scrollTo from the per-fill / final re-assert — user wins.
      expect(scrollSpy.mock.calls.length).toBe(afterPaint)
      defaultLoadMeta()
   })

   it("suppresses the deferred land-once scroll once the reader is showing over the list", async () => {
      // A fresh mid-anchor render arms land-once: it holds at the top during load,
      // then commits a centered scroll after layout settles (a deferred rAF loop
      // gated on document.fonts.ready). The list and the reader SHARE the window
      // scroll, so if a row is opened (app.ts showReader → el.listView.hidden) before
      // that deferred commit fires, the commit would yank the now-showing article
      // view off its top — the reported "article view isn't scrolled up" bug. Take
      // deterministic control of the rAF queue so we can open the reader between the
      // arm and the commit (jsdom's real rAF is timer-based).
      setIndex(10)
      nav._setAnchor(5) // anchoredMid + default anchorNow=false → deferred land-once
      const rafCbs: FrameRequestCallback[] = []
      vi.stubGlobal("requestAnimationFrame", (cb: FrameRequestCallback) => rafCbs.push(cb))
      vi.stubGlobal("cancelAnimationFrame", () => {})
      // Run the armed convergence to its single commit: first flush the microtask
      // that fontsReady.then queues the initial tick, then drain the rAF queue (each
      // unsettled tick reschedules by pushing another).
      const drain = async (): Promise<void> => {
         for (let i = 0; i < 6; i++) await Promise.resolve()
         while (rafCbs.length) rafCbs.shift()!(0)
      }
      const scrollSpy = window.scrollTo as unknown as ReturnType<typeof vi.fn>
      try {
         // Control: with the list the visible surface, the land-once DOES scroll.
         await list.render()
         const beforeVisible = scrollSpy.mock.calls.length
         await drain()
         expect(scrollSpy.mock.calls.length).toBeGreaterThan(beforeVisible)

         // Regression: re-arm, then open the reader (hide the list) before the commit.
         await list.render()
         const beforeHidden = scrollSpy.mock.calls.length
         container.hidden = true // el.listView.hidden — the reader owns the window now
         await drain()
         expect(scrollSpy.mock.calls.length).toBe(beforeHidden)
      } finally {
         vi.unstubAllGlobals()
         container.hidden = false
      }
   })

   it("an immediate anchor follows its row as the rows above it settle to their real heights", async () => {
      // The immediate anchor (returning from the reader, and a split view's cold
      // build beside a deep-linked article) centres its row during the fill. With
      // content-visibility:auto, an off-screen row reports the size the browser
      // last REMEMBERED until the next frame, so that centring can be measured on
      // rows that turn out hundreds of pixels taller a frame later — the deep-linked
      // row then sat off the bottom of the split pane. The settle loop must follow
      // the row until its position holds. Rows here "grow" after the first frame:
      // the seed measures at 100px during the fill and at 1200px from then on.
      setIndex(10)
      nav._setAnchor(5) // anchoredMid + anchorNow → the immediate path
      const rafCbs: FrameRequestCallback[] = []
      vi.stubGlobal("requestAnimationFrame", (cb: FrameRequestCallback) => rafCbs.push(cb))
      vi.stubGlobal("cancelAnimationFrame", () => {})
      let frames = 0
      const drain = async (): Promise<void> => {
         for (let i = 0; i < 6; i++) await Promise.resolve()
         while (rafCbs.length) {
            frames++
            rafCbs.shift()!(0)
         }
      }
      const rect = (top: number, bottom: number) =>
         ({
            top,
            bottom,
            height: bottom - top,
            left: 0,
            right: 0,
            width: 0,
            x: 0,
            y: top,
            toJSON: () => ({}),
         }) as DOMRect
      const real = HTMLElement.prototype.getBoundingClientRect
      HTMLElement.prototype.getBoundingClientRect = function (this: HTMLElement) {
         if (this.dataset.chron !== "5") return real.call(this)
         return frames ? rect(1200, 1250) : rect(100, 150)
      }
      const scrollSpy = window.scrollTo as unknown as ReturnType<typeof vi.fn>
      try {
         await list.render(true)
         // During the fill it centred on the stale measurement (clamped to the top).
         expect(scrollSpy).toHaveBeenLastCalledWith(0, 0)
         await drain()
         // …and followed the row once it settled: 1200 + 50/2 − innerHeight/2.
         expect(scrollSpy).toHaveBeenLastCalledWith(0, 1225 - window.innerHeight / 2)
         // A user scroll during the settle wins over the follow.
         await list.render(true)
         frames = 0
         const n = scrollSpy.mock.calls.length
         document.dispatchEvent(new Event("wheel"))
         await drain()
         expect(scrollSpy.mock.calls.length).toBe(n)
      } finally {
         HTMLElement.prototype.getBoundingClientRect = real
         vi.unstubAllGlobals()
      }
   })

   it("a split pane's cold immediate build stays unpainted until its settle commits", async () => {
      // Reloading a `#pos` link at desktop width builds the pane cold on the
      // immediate path, which scrolls onto still-settling rows and follows the seed
      // frame by frame. Painted, each of those scrolls is a flicker (on the prod
      // store the highlighted row swept ~1700px out of the pane and back). The pane
      // is veiled until the settle commits, and only in split — the narrow reader
      // return keeps painting.
      setIndex(10)
      nav._setAnchor(5)
      const rafCbs: FrameRequestCallback[] = []
      vi.stubGlobal("requestAnimationFrame", (cb: FrameRequestCallback) => rafCbs.push(cb))
      vi.stubGlobal("cancelAnimationFrame", () => {})
      vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] })
      const drain = async (): Promise<void> => {
         for (let i = 0; i < 6; i++) await Promise.resolve()
         while (rafCbs.length) rafCbs.shift()!(0)
      }
      const veiled = (): boolean => container.classList.contains("srr-list-settling")
      try {
         await list.render(true) // narrow: never veiled
         expect(veiled()).toBe(false)
         await drain()

         model.split.set(true)
         await list.render(true)
         expect(veiled()).toBe(true) // mounted, positioned, not painted
         await drain()
         expect(veiled()).toBe(false) // settled → shown once, on its row

         // A settle that never commits (here: no frame ever runs) still lifts it.
         await list.render(true)
         expect(veiled()).toBe(true)
         vi.advanceTimersByTime(2000)
         expect(veiled()).toBe(false)
         rafCbs.length = 0
      } finally {
         model.split.set(false)
         vi.useRealTimers()
         vi.unstubAllGlobals()
      }
   })

   it("an anchored build is marked anchoring until its settle commits, and only an anchored one", async () => {
      // A filled list is not yet a LANDED one: land-once scrolls a single time
      // after fonts.ready and the settle frames, and the immediate anchor follows
      // its row over those same frames. Anything driving the page in between —
      // the browser e2e's waitList, then a menu that the landing's scroll
      // dismisses — needs a tell that the scroll is still to come, and the veil
      // is not it (split-immediate only, and lifted by a timeout).
      setIndex(10)
      const rafCbs: FrameRequestCallback[] = []
      vi.stubGlobal("requestAnimationFrame", (cb: FrameRequestCallback) => rafCbs.push(cb))
      vi.stubGlobal("cancelAnimationFrame", () => {})
      const drain = async (): Promise<void> => {
         for (let i = 0; i < 6; i++) await Promise.resolve()
         while (rafCbs.length) rafCbs.shift()!(0)
      }
      const anchoring = (): boolean => container.classList.contains("srr-list-anchoring")
      try {
         // The newest-default anchor has nothing to land: never marked.
         await list.render()
         expect(anchoring()).toBe(false)
         await drain()

         nav._setAnchor(5)
         await list.render() // land-once: filled, scroll still to come
         expect(container.querySelector(".srr-row-skeleton")).toBeNull()
         expect(anchoring()).toBe(true)
         await drain()
         expect(anchoring()).toBe(false) // committed: landed, observer live

         await list.render(true) // the immediate anchor's follow loop
         expect(anchoring()).toBe(true)
         await drain()
         expect(anchoring()).toBe(false)

         // A build superseded mid-settle never commits; the next build owns the mark.
         await list.render()
         expect(anchoring()).toBe(true)
         rafCbs.length = 0
         nav._setAnchor(-1)
         await list.render()
         expect(anchoring()).toBe(false)
      } finally {
         vi.unstubAllGlobals()
      }
   })

   it("propagates a fill failure so the app can surface it (no silent permanent skeleton)", async () => {
      setIndex(3)
      data.loadMeta.mockImplementation(async (chron: number) => {
         if (chron === 2) throw new Error("meta fetch failed")
         const a = data._arts.get(chron)!
         return { f: a.f, w: a.p || a.a, t: a.t }
      })
      await expect(list.render()).rejects.toThrow("meta fetch failed")
      defaultLoadMeta()
   })

   // ── Scroll-paging error sink (reportPageError → onError) ─────────────────────
   // setup()'s 4th arg surfaces paging failures from the fire-and-forget
   // IntersectionObserver paths (loadMore/loadNewer hand their promise back to the
   // caller instead). jsdom has no IO, so stub one, capture its callback, and fire a
   // top-sentinel intersection whose fetchNewer 404s.
   it("surfaces a paging fetch error through onError", async () => {
      let ioCb: ((entries: { isIntersecting: boolean; target: Element }[]) => void) | null = null
      class FakeIO {
         constructor(cb: (entries: { isIntersecting: boolean; target: Element }[]) => void) {
            ioCb = cb
         }
         observe(): void {}
         unobserve(): void {}
         disconnect(): void {}
      }
      vi.stubGlobal("IntersectionObserver", FakeIO)
      const onErr = vi.fn()
      try {
         list.setup(container, (c) => opened.push(c), undefined, onErr)
         setIndex(100)
         nav._setAnchor(50) // mid-anchored + anchorNow → observe() runs synchronously, top not exhausted
         await list.render(true)
         const topSentinel = container.querySelector(".srr-list-sentinel")!
         // The next newer-batch fill 404s.
         data.loadMeta.mockRejectedValueOnce(new Error("meta pack 404"))
         ioCb!([{ isIntersecting: true, target: topSentinel }])
         await new Promise((r) => setTimeout(r, 0)) // let fetchNewer reject and reach the sink
         expect(onErr).toHaveBeenCalledTimes(1)
         expect(onErr.mock.calls[0][0]).toBeInstanceOf(Error)
      } finally {
         vi.unstubAllGlobals()
         defaultLoadMeta()
      }
   })

   it("a superseded paging error stays silent", async () => {
      let ioCb: ((entries: { isIntersecting: boolean; target: Element }[]) => void) | null = null
      class FakeIO {
         constructor(cb: (entries: { isIntersecting: boolean; target: Element }[]) => void) {
            ioCb = cb
         }
         observe(): void {}
         unobserve(): void {}
         disconnect(): void {}
      }
      vi.stubGlobal("IntersectionObserver", FakeIO)
      const onErr = vi.fn()
      try {
         list.setup(container, (c) => opened.push(c), undefined, onErr)
         setIndex(100)
         nav._setAnchor(50)
         await list.render(true)
         const topSentinel = container.querySelector(".srr-list-sentinel")!
         // Gate the newer-batch loadMeta so fetchNewer stays in flight while a fresh
         // render bumps the freshness token out from under it.
         let release: (() => void) | null = null
         const gate = new Promise<void>((r) => (release = () => r()))
         data.loadMeta.mockImplementationOnce(async () => {
            await gate
            throw new Error("late 404")
         })
         ioCb!([{ isIntersecting: true, target: topSentinel }])
         await new Promise((r) => setTimeout(r, 0)) // fetchNewer dispatched, now awaiting the gate

         await list.render() // supersede: a fresh token retires the in-flight page
         release!() // the now-stale fetch finally rejects
         await new Promise((r) => setTimeout(r, 0))
         // reportPageError's my===tok guard drops the superseded failure — no popup.
         expect(onErr).not.toHaveBeenCalled()
      } finally {
         vi.unstubAllGlobals()
         defaultLoadMeta()
      }
   })

   it("search render: fills rows via loadMeta, selects newest, shows terminus", async () => {
      // renderSearch uses the skeleton→loadMeta fill pattern. After awaiting render()
      // all rows are filled (no skeletons). The newest hit becomes the current article.
      nav.filter.search = true
      data._arts.clear()
      data._arts.set(9, art({ f: 1, a: 1700000009, t: "alpha nine" }))
      data._arts.set(5, art({ f: 1, a: 1700000005, t: "alpha five" }))
      data._arts.set(1, art({ f: 1, a: 1700000001, t: "alpha one" }))
      data.db.total_art = 10

      await list.render()
      const rows = $rows()
      expect(rows.map((r) => r.querySelector(".srr-row-title")!.textContent)).toEqual([
         "alpha nine",
         "alpha five",
         "alpha one",
      ])
      // Rows are filled by loadMeta — no skeletons remain after await.
      expect(rows.some((r) => r.classList.contains("srr-row-skeleton"))).toBe(false)
      // Newest hit selected as the reader position.
      expect(rows.find((r) => r.classList.contains("srr-row-current"))?.dataset.chron).toBe("9")
      expect(nav.select).toHaveBeenCalledWith(9, 1)
      // Hit set exhausted → terminus shown.
      expect(container.querySelector(".srr-wire-end")).not.toBeNull()
   })

   it("relabelDividers skips skeleton rows (no data-ts)", () => {
      // Build a rows container by hand: one filled row, one skeleton.
      const rows = document.createElement("div")
      rows.className = "srr-list-rows"
      const filled = list.rowEl(5, { f: 1, w: 1700000000, t: "a" }, {})
      const skel = list.rowEl(4, null, {})
      rows.append(filled, skel)
      document.querySelector(".srr-list")!.replaceChildren(rows)
      list.__setRowsForTest(rows)
      list.__relabelDividersForTest()
      // Exactly one divider — for the filled row; the skeleton contributes none.
      expect(rows.querySelectorAll(".srr-day-divider").length).toBe(1)
   })

   it("builds a skeleton row when no card is given, then fills it", () => {
      const row = list.rowEl(3, null, {})
      expect(row.classList.contains("srr-row-skeleton")).toBe(true)
      expect(row.dataset.chron).toBe("3")
      expect(row.getAttribute("href")).toContain("#3")
      // No content yet, and no data-ts (dividers must skip it).
      expect(row.querySelector(".srr-row-title")!.textContent).toBe("")
      expect(row.dataset.ts).toBeUndefined()

      list.fillRow(row, { f: 1, w: 1700000003, t: "title 3" }, {})
      expect(row.classList.contains("srr-row-skeleton")).toBe(false)
      expect(row.dataset.ts).toBe("1700000003")
      expect(row.dataset.feed).toBe("1")
      expect(row.querySelector(".srr-row-title")!.textContent).toBe("title 3")
      expect(row.querySelector(".srr-row-source")!.textContent).toBe("Feed1")
   })

   it("steps the keyboard cursor across a day boundary, skipping the divider", async () => {
      setIndex(6)
      nav._setAnchor(3) // start on chron 3 (a D1 row); chron 4 is D2, across a divider
      await list.render()
      expect(await list.moveSelection("newer")).toBe(4)
   })

   it("marks rows unread strictly after the feed's seen high-water", async () => {
      setIndex(5)
      nav._setSeen({ "feed:1": 2 }) // 0,1,2 read · 3,4 unread
      await list.render()
      const unread = (chron: number) =>
         $rows()
            .find((a) => Number(a.dataset.chron) === chron)!
            .classList.contains("srr-row-unread")
      expect(unread(4)).toBe(true)
      expect(unread(3)).toBe(true)
      expect(unread(2)).toBe(false)
      expect(unread(0)).toBe(false)
   })

   it("a never-seen feed renders every row unread", async () => {
      setIndex(3)
      await list.render()
      expect($rows().every((a) => a.classList.contains("srr-row-unread"))).toBe(true)
   })

   it("opens an article (and intercepts the row click) on tap", async () => {
      setIndex(4)
      await list.render()
      const row = $rows().find((a) => Number(a.dataset.chron) === 2)!
      const ev = new MouseEvent("click", { bubbles: true, cancelable: true })
      row.dispatchEvent(ev)
      expect(opened).toEqual([2])
      expect(ev.defaultPrevented).toBe(true)
   })

   it("pages older batches on loadMore, then exhausts", async () => {
      setIndex(65) // BATCH=30 → 30, 60, 65
      await list.render()
      expect($rows().length).toBe(30)
      expect($chrons()[0]).toBe(64)
      await list.loadMore()
      expect($rows().length).toBe(60)
      await list.loadMore()
      expect($rows().length).toBe(65)
      expect($chrons()[64]).toBe(0)
      // Exhausted: further loads are no-ops.
      await list.loadMore()
      expect($rows().length).toBe(65)
   })

   const $end = () => container.querySelector(".srr-wire-end")

   it("caps the oldest end with the end-of-wire terminus once exhausted, not before", async () => {
      setIndex(65)
      await list.render()
      expect($end()).toBeNull() // first batch loaded, more below
      await list.loadMore()
      expect($end()).toBeNull()
      await list.loadMore() // reaches chron 0 → exhausted downward
      expect($end()).not.toBeNull()
      expect($end()!.querySelector(".srr-wire-end-rule")!.textContent).toBe("OLDEST")
      // Idempotent — a further no-op load doesn't add a second.
      await list.loadMore()
      expect(container.querySelectorAll(".srr-wire-end").length).toBe(1)
   })

   it("shows the terminus at render when the whole view fits one batch", async () => {
      setIndex(4)
      await list.render()
      expect($end()).not.toBeNull()
   })

   const $top = () => container.querySelector(".srr-wire-top")

   it("caps the newest end with the LATEST terminus once exhausted upward, not before", async () => {
      setIndex(65)
      nav._setAnchor(2) // open mid-feed: newer articles exist above
      await list.render()
      expect($top()).toBeNull() // the newer batch above isn't exhausted yet
      await list.loadNewer()
      expect($top()).toBeNull()
      await list.loadNewer() // pages up to chron 64 → exhausted upward
      expect($top()).not.toBeNull()
      expect($top()!.querySelector(".srr-wire-end-rule")!.textContent).toBe("LATEST")
      // Idempotent — a further no-op load doesn't add a second.
      await list.loadNewer()
      expect(container.querySelectorAll(".srr-wire-top").length).toBe(1)
   })

   it("shows the LATEST terminus at render when opened at the newest", async () => {
      setIndex(4) // default anchor -1 → opens at the newest end
      await list.render()
      expect($top()).not.toBeNull()
   })

   it("only includes feeds in the active filter", async () => {
      setIndex(6, (c) => (c % 2 === 0 ? 1 : 2)) // even=feed1, odd=feed2
      nav.filter.active = true
      nav.filter.feeds = new Map([[1, 0]])
      await list.render()
      expect($chrons()).toEqual([4, 2, 0])
   })

   it("shows an empty state for an empty store", async () => {
      setIndex(0)
      await list.render()
      expect(container.querySelector(".srr-list-empty")).not.toBeNull()
      expect($rows().length).toBe(0)
   })

   it("shows an empty state when the filter matches nothing", async () => {
      setIndex(4, () => 1)
      nav.filter.active = true
      nav.filter.feeds = new Map([[99, 0]]) // no articles in feed 99
      await list.render()
      expect(container.querySelector(".srr-list-empty")).not.toBeNull()
   })

   it("names the filtered feed (not its raw id) in the no-articles message", async () => {
      setIndex(4, () => 1)
      nav.filter.active = true
      nav.filter.feeds = new Map([[99, 0]]) // an empty single-feed filter
      nav.getCurrentFilterKey.mockReturnValueOnce("99") // single untagged-feed filter: key is the id
      await list.render()
      const empty = container.querySelector(".srr-list-empty")
      expect(empty!.querySelector(".srr-empty-em")!.textContent).toBe("Feed99")
      expect(empty!.querySelector(".srr-empty-msg")!.textContent).toBe("Nothing in Feed99 yet.")
   })

   // RDR8 — term highlighting. The match runs through search.ts's own fold (the
   // real module: a highlight computed on a different fold than the hit would
   // disagree with the row it is drawn on), and the marks are built as elements,
   // never from an HTML string — a title is untrusted feed content.
   describe("search term highlighting (<mark>)", () => {
      const titleEl = () => $rows()[0].querySelector(".srr-row-title")!
      const marks = () => [...titleEl().querySelectorAll("mark")].map((m) => m.textContent)

      async function renderTitle(title: string, query: string) {
         data._arts.clear()
         data._arts.set(0, art({ f: 1, a: 0, t: title }))
         data.db.total_art = 1
         nav._setSearch(query)
         await list.render()
      }

      it("marks each matched term, keeping the row's full text intact", async () => {
         await renderTitle("Climate talks open in Berlin", "climate berlin")
         expect(marks()).toEqual(["Climate", "Berlin"])
         expect(titleEl().textContent).toBe("Climate talks open in Berlin")
      })

      it("marks every whole-word or word-prefix occurrence, and merges overlapping ones into a single mark", async () => {
         await renderTitle("banana bandana urban banana", "banana ban")
         // "banana" matches as a whole word; "ban", the last word and 3 letters
         // long, matches as a word PREFIX. In each "banana" the two overlap and
         // chain into one mark (nested <mark>s would be the alternative),
         // "bandana" takes the prefix alone, and "urban" takes nothing: a match
         // never starts inside a word.
         expect(marks()).toEqual(["banana", "ban", "banana"])
      })

      it("maps a fold-only match back onto the RAW characters (accents, case)", async () => {
         // The hit matched on the folded title ("cafe cerrado"); the mark has to
         // land on the accented source text, not on folded offsets.
         await renderTitle("Café Cerrado", "cafe")
         expect(marks()).toEqual(["Café"])
         expect(titleEl().textContent).toBe("Café Cerrado")
      })

      it("does not mark anything outside search mode", async () => {
         data._arts.clear()
         data._arts.set(0, art({ f: 1, a: 0, t: "Climate talks" }))
         data.db.total_art = 1
         await list.render()
         expect(marks()).toEqual([])
         expect(titleEl().textContent).toBe("Climate talks")
      })

      it("never routes the title through innerHTML — markup in a title stays text", async () => {
         const evil = "<img src=x onerror=alert(1)> climate <b>bold</b>"
         await renderTitle(evil, "climate")
         expect(marks()).toEqual(["climate"])
         // The title is verbatim text; the ONLY elements under it are the marks.
         expect(titleEl().textContent).toBe(evil)
         expect(titleEl().querySelector("img")).toBeNull()
         expect([...titleEl().querySelectorAll("*")].map((e) => e.tagName)).toEqual(["MARK"])
      })

      it("marks nothing when the query matches no word of the title", async () => {
         await renderTitle("Climate talks", "zzz")
         expect(marks()).toEqual([])
         expect(titleEl().textContent).toBe("Climate talks")
      })
   })

   it("search mode shows a 'no matching articles' state when the query has no hits", async () => {
      setIndex(4, () => 1)
      nav._setSearch("zzz")
      // The first (and only) walk finds nothing → empty list. Once, so the
      // default findLeft impl is restored for the following tests.
      data.findLeft.mockResolvedValueOnce(-1)
      await list.render()
      const empty = container.querySelector(".srr-list-empty")
      expect(empty).not.toBeNull()
      // Names the query and offers recovery, instead of a vague "no matches".
      expect(empty!.textContent).toContain("No titles match")
      expect(empty!.querySelector(".srr-empty-em")!.textContent).toBe("“zzz”")
   })

   it("shows the search prompt when the query is empty", async () => {
      // An empty search term is the invitational prompt, distinct from the "No
      // titles match" state above (a non-empty query with no hits).
      setIndex(4, () => 1)
      nav._setSearch("") // search filter mode, empty term
      data.findLeft.mockResolvedValueOnce(-1) // the hit-set walk finds nothing → empty state
      await list.render()
      const empty = container.querySelector(".srr-list-empty")
      expect(empty).not.toBeNull()
      expect(empty!.querySelector(".srr-empty-eyebrow")!.textContent).toBe("Search")
      expect(empty!.querySelector(".srr-empty-msg")!.textContent).toBe("Find any article by its title.")
   })

   // RDR8 — a scoped query only ever looked inside one lane, so "no match" has to
   // say so; the pinned bar shows the words but never the scope.
   it("names the scope in both search empty states", async () => {
      setIndex(4, () => 1)
      nav._setSearch("zzz")
      nav._setSearchScope("tech")
      data.findLeft.mockResolvedValueOnce(-1)
      await list.render()
      let empty = container.querySelector(".srr-list-empty")!
      expect(empty.textContent).toContain("No titles match")
      expect([...empty.querySelectorAll(".srr-empty-em")].map((e) => e.textContent)).toEqual(["“zzz”", "tech"])

      nav._setSearch("") // the invitational prompt, still scoped
      data.findLeft.mockResolvedValueOnce(-1)
      await list.render()
      empty = container.querySelector(".srr-list-empty")!
      expect(empty.querySelector(".srr-empty-msg")!.textContent).toBe("Find an article in tech by its title.")
      nav._setSearchScope("")
   })

   it("shows an 'all caught up' state when unseen-only leaves nothing unread", async () => {
      setIndex(4, () => 1)
      nav.filter.active = true
      nav.filter.feeds = new Map([[99, 0]]) // nothing matches → empty feed
      nav._setUnreadOnly(true)
      await list.render()
      const empty = container.querySelector(".srr-list-empty")
      expect(empty).not.toBeNull()
      // The reward state gets the accent checkmark the cold/absent states don't,
      // plus the shared "All caught up" eyebrow.
      expect(empty!.querySelector(".srr-caughtup-check")).not.toBeNull()
      expect(empty!.querySelector(".srr-empty-eyebrow")!.textContent).toBe("All caught up")
   })

   it("names the filtered feed (not its raw id) in the caught-up message", async () => {
      setIndex(4, () => 1)
      nav.filter.active = true
      nav.filter.feeds = new Map([[99, 0]]) // nothing matches → caught-up empty
      nav._setUnreadOnly(true)
      nav.getCurrentFilterKey.mockReturnValueOnce("99") // a single untagged-feed filter: key is the id
      await list.render()
      const empty = container.querySelector(".srr-list-empty")
      // The emphasized name is the feed's title (filterLabel resolves the id), not "99".
      expect(empty!.querySelector(".srr-empty-em")!.textContent).toBe("Feed99")
      expect(empty!.querySelector(".srr-empty-msg")!.textContent).toBe("Nothing unread in Feed99.")
   })

   it("a watch lane with no hits names its rule instead of claiming all caught up", async () => {
      setIndex(4, () => 1)
      nav.filter.active = true
      nav.filter.watch = true
      nav.filter.feeds = new Map([[99, 0]]) // nothing matches
      nav._setUnreadOnly(true)
      nav.getCurrentFilterKey.mockReturnValueOnce("w:hot")
      await list.render()
      const empty = container.querySelector(".srr-list-empty")!
      expect(empty.querySelector(".srr-caughtup-check")).toBeNull()
      expect(empty.querySelector(".srr-empty-eyebrow")!.textContent).toBe("Watch")
      expect(empty.querySelector(".srr-empty-msg")!.textContent).toBe("No articles match w:hot yet.")
   })

   it("renders the 'not started' message for a never-opened feed (distinct from caught-up)", () => {
      // The reader's not-started placeholder (a feed with unread you've never
      // opened): its own directed line, NOT the "All caught up" reward — the feed
      // HAS unread. The directive points at the armed Next button (reading starts
      // in place — nav.switchFilter arms it), no detour through the list.
      // Reachable only via emptyStateEl({notStarted}) (the reader path);
      // the list surface itself shows the unread rows and never this state.
      // No startFeed here (the probe-blip fallback): the lane label names it.
      nav._setUnreadOnly(true)
      nav.getCurrentFilterKey.mockReturnValueOnce("99")
      const empty = emptyStateEl({ notStarted: true })
      expect(empty.querySelector(".srr-empty-eyebrow")!.textContent).toBe("Not started")
      expect(empty.querySelector(".srr-caughtup-check")).toBeNull() // not the reward state
      expect(empty.querySelector(".srr-empty-msg")!.textContent).toBe("Tap Next to start reading.")
      // The wire-head (dashed-rule flanked masthead-voice label) OPENS the
      // station — masthead-first like the article that replaces it.
      const head = empty.querySelector(".srr-empty-wirehead")!
      expect(empty.firstElementChild).toBe(head)
      expect(head.querySelector(".srr-empty-name")!.textContent).toBe("Feed99")
   })

   it("names the never-read feed itself (source-tinted) on the not-started placeholder", () => {
      // A tag lane's label alone can't say WHICH member feed is the new one —
      // startFeed (the feed of the oldest unread, threaded from nav.switchFilter)
      // names it, tinted with its source color like every other feed identity.
      nav._setUnreadOnly(true)
      nav.getCurrentFilterKey.mockReturnValueOnce("news") // a tag lane
      const empty = emptyStateEl({ notStarted: true, startFeed: 7 })
      expect(empty.querySelector(".srr-empty-eyebrow")!.textContent).toBe("Not started")
      expect(empty.querySelector(".srr-empty-msg")!.textContent).toBe("Tap Next to start reading.")
      // The wire-head names the member feed (not the tag), source-tinted, as the
      // station's opening line above the state + directive.
      const head = empty.querySelector(".srr-empty-wirehead")!
      expect(empty.firstElementChild).toBe(head)
      const name = head.querySelector(".srr-empty-name") as HTMLElement
      expect(name.textContent).toBe("Feed7") // the member feed, not the tag
      expect(name.dataset.src).toBe(String(7 % 8)) // srcColorIndex — the feed's ramp color
   })

   it("shows 'Nothing saved' (not the caught-up reward) for an empty Saved view with unread-only on", () => {
      // unread-only is a global flag orthogonal to the saved peek mode and
      // defaults ON, so the reward branch must not shadow the saved empty state.
      data.db.total_art = 4
      nav.filter.saved = true
      nav._setUnreadOnly(true)
      const empty = emptyStateEl({})
      expect(empty.querySelector(".srr-empty-eyebrow")!.textContent).toBe("Nothing saved")
      expect(empty.querySelector(".srr-caughtup-check")).toBeNull() // not the reward state
   })

   it("refresh re-derives read/unread dots from the live seen map", async () => {
      setIndex(4)
      await list.render()
      expect($rows().every((a) => a.classList.contains("srr-row-unread"))).toBe(true)
      nav._setSeen({ "feed:1": 3 }) // now all read
      list.refresh()
      expect($rows().some((a) => a.classList.contains("srr-row-unread"))).toBe(false)
   })

   it("rerender rebuilds even when the filter key is unchanged", async () => {
      setIndex(3)
      await list.render()
      expect($chrons()).toEqual([2, 1, 0])
      setIndex(5) // store grew (e.g. unseen-only flip changed membership)
      await list.rerender()
      expect($chrons()).toEqual([4, 3, 2, 1, 0])
   })

   it("show() re-anchors (no rebuild/walk) when the reader's article is a rendered row", async () => {
      setIndex(3)
      await list.render()
      data.findLeft.mockClear()
      data.findRight.mockClear()
      nav._setPos(1) // the reader sat on a row that's already in the window
      await list.show() // same filterKey + row present → reuse path, no walk
      expect(data.findLeft).not.toHaveBeenCalled()
      expect(data.findRight).not.toHaveBeenCalled()
   })

   describe("followCursor", () => {
      it("re-derives the highlight and scrolls the cursor row when it is rendered", async () => {
         setIndex(4)
         await list.render()
         const chron = Number(document.querySelector<HTMLElement>("a.srr-row")!.dataset.chron)
         nav._setPos(chron) // point the reader cursor at that rendered row
         list.followCursor()
         expect(document.querySelector(".srr-row-current")?.getAttribute("data-chron")).toBe(String(chron))
      })

      it("is inert with no current article", () => {
         // beforeEach leaves pos at -1: no current article, nothing to follow.
         expect(() => list.followCursor()).not.toThrow()
      })

      // …inert, but only while the window still fits the filter. A landing with
      // NO cursor is still a landing: nav.switchFilter answers an unstarted lane
      // with the armed "not started" placeholder at pos = -1, so a lane picked
      // (or cycled to) from the READER surface arrived here with nothing to
      // follow and returned — leaving the pane on the PREVIOUS lane's rows while
      // the toolbar readout and the hash both named the new one. Below the
      // breakpoint that staleness is invisible and self-correcting (display:none,
      // rebuilt on return); the split pane never closes.
      it("rebuilds for a new filter even with no cursor to follow", async () => {
         setIndex(4)
         await list.render()
         const before = $rows()[0]
         expect(before).toBeDefined()
         nav._setPos(-1) // the placeholder landing: no cursor
         list.invalidate() // …and the window no longer fits the filter
         list.followCursor()
         await Promise.resolve()
         await Promise.resolve()
         expect($rows()[0]).not.toBe(before)
      })

      // The FAST path has to be observably fast: the two cases above pass just
      // as happily if followCursor always rebuilt, which is what made them
      // mutation-blind. A rebuild replaces the row elements, so identity is the
      // discriminator.
      it("re-uses the built rows rather than rebuilding them", async () => {
         setIndex(4)
         await list.render()
         const before = $rows()[0]
         nav._setPos(Number(before.dataset.chron))
         list.followCursor()
         expect($rows()[0]).toBe(before)
      })

      // …and the freshness gate is load-bearing: an invalidate() (a breakpoint
      // crossing, a frontier move) means the window on screen was built for a
      // filter that no longer applies, so the cursor must REBUILD it — taking
      // the fast path there left the pane on a stale row set whose observer had
      // just been torn down, with infinite scroll dead for good.
      it("rebuilds instead of scrolling when the window was invalidated", async () => {
         setIndex(4)
         await list.render()
         const before = $rows()[0]
         nav._setPos(Number(before.dataset.chron))
         list.invalidate()
         list.followCursor()
         await Promise.resolve()
         await Promise.resolve()
         expect($rows()[0]).not.toBe(before)
      })

      it("joins a rebuild already in flight for the same cursor instead of starting a second", async () => {
         setIndex(4)
         await list.render()
         nav._setAnchor(2)
         nav.listAnchor.mockClear()
         const build = list.rerender() // the listSurface effect's rebuild…
         list.followCursor() // …and, in the same flush, listRows' follow
         expect(nav.listAnchor).toHaveBeenCalledTimes(1)
         await build
      })
   })

   // The listSurface effect's entry point (state-store P5). A built window is FOR
   // one membership — the store, the filter, and under unread-only the frontier
   // epoch its raised bounds came from.
   describe("reconcile", () => {
      it("does nothing before the first build", () => {
         expect(list.reconcile(true)).toBeNull()
      })

      it("does nothing while the built window still matches its membership", async () => {
         setIndex(3)
         await list.render()
         expect(list.reconcile(true)).toBeNull()
      })

      it("rebuilds a mounted list whose unread-only mode flipped", async () => {
         setIndex(3)
         await list.render()
         model.unreadOnly.set(true)
         const build = list.reconcile(true)
         expect(build).not.toBeNull()
         await build
         expect($chrons()).toEqual([2, 1, 0])
         expect(list.reconcile(true)).toBeNull() // current again
      })

      it("rebuilds under unread-only when the frontier epoch moved, but not under show-read", async () => {
         setIndex(3)
         await list.render()
         model.frontierEpoch.set(1) // show-read: membership does not depend on the frontier
         expect(list.reconcile(true)).toBeNull()
         model.unreadOnly.set(true)
         await list.reconcile(true)
         model.frontierEpoch.set(2)
         const again = list.reconcile(true)
         expect(again).not.toBeNull()
         await again // never leave a rebuild running into the next case
      })

      it("invalidates a hidden list instead of rebuilding it", async () => {
         setIndex(3)
         await list.render()
         model.activeMid.set("s7")
         expect(list.reconcile(false)).toBeNull()
         // Invalidated: nothing is built, so even a mounted reconcile waits for show().
         expect(list.reconcile(true)).toBeNull()
         model.activeMid.set("0")
      })
   })

   it("anchors at the current position: newer ('next') rows above, older below", async () => {
      setIndex(10)
      nav._setAnchor(5) // the reader's article
      await list.render()
      // Newest-first: newer (will-be-seen-next) above the anchor, older below.
      expect($chrons()).toEqual([9, 8, 7, 6, 5, 4, 3, 2, 1, 0])
   })

   it("highlights the reader's current article row, moving it as you read", async () => {
      const current = () =>
         $rows()
            .filter((a) => a.classList.contains("srr-row-current"))
            .map((a) => Number(a.dataset.chron))
      setIndex(10)
      nav._setAnchor(5) // the reader's article
      await list.render()
      expect(current()).toEqual([5]) // exactly the reader's row is highlighted
      // Reading another article moves the highlight on the next refresh (return path).
      nav._setPos(7)
      list.refresh()
      expect(current()).toEqual([7])
   })

   it("selects the filter's resolved article (the anchor) as the current row on a fresh filter", async () => {
      // No live reader article (pos -1); listAnchor resolved the filter to a
      // specific article — a feed/tag's oldest-unread position. Updating the filter
      // makes that article the selection, so the list highlights the same article
      // the reader would open under it.
      const current = () =>
         $rows()
            .filter((a) => a.classList.contains("srr-row-current"))
            .map((a) => Number(a.dataset.chron))
      setIndex(10, (c) => c) // feed id == chron, so getFeedId(3) === 3
      nav._setListAnchor(3)
      nav.select.mockClear()
      await list.render()
      expect(current()).toEqual([3]) // the resolved article is the highlighted row
      expect(nav.select).toHaveBeenCalledWith(3, 3) // pos + feed synced from the anchor
      expect(nav.currentChron()).toBe(3)
   })

   // …but under split that same seeding would STEAL the cursor: model.cursor is
   // one cursor for two surfaces, and the reader pane is on screen holding an
   // article of its own. A Show-read flip or a search keystroke rebuilds the
   // list underneath it, and re-seeding there left the pane highlighting one
   // article while the reader showed another — with the toolbar arrows stepping
   // from the highlight (measured: 20 → 25, skipping four).
   describe("split view: a rebuild must not claim the reader's cursor", () => {
      // Who holds the shared cursor is app.ts's readerLive, injected (setCursorOwner).
      // These cases drive it directly, because the distinction that matters —
      // "a LIVE READER holds it" vs "it is merely set" — is invisible in model.cursor:
      // the list's own anchor seed sets it too.
      let readerLive = false
      beforeEach(() => {
         document.body.classList.add("srr-split")
         model.split.set(true)
         readerLive = false
         list.setCursorOwner(() => readerLive)
      })
      afterEach(() => {
         document.body.classList.remove("srr-split")
         model.split.set(false)
         list.setCursorOwner(() => false)
      })

      it("leaves the cursor on the open article when the rebuild re-anchors", async () => {
         setIndex(10, (c) => c)
         readerLive = true // an article is mounted in the pane
         nav._setPos(7) // …and it is the one the cursor names
         nav._setListAnchor(3) // …while the rebuild would anchor somewhere else
         nav.select.mockClear()
         await list.render()
         expect(nav.select).not.toHaveBeenCalled()
         expect(nav.currentChron()).toBe(7)
      })

      it("still seeds when the pane is resting (nothing open)", async () => {
         setIndex(10, (c) => c)
         nav._setPos(-1) // no article in the pane — nothing holds the cursor
         nav._setListAnchor(3)
         nav.select.mockClear()
         await list.render()
         expect(nav.select).toHaveBeenCalledWith(3, 3)
      })

      it("re-seeds beside a RESTING pane even though the cursor is already set", async () => {
         // The list's own anchor seed sets pos at boot, so "pos >= 0" says nothing
         // about the reader. Reading it as ownership meant the list could never
         // re-seed ITSELF: a lane picked beside a resting pane rebuilt its rows
         // with no .srr-row-current at all, the cursor still naming the lane just
         // left. The owner — not the cursor's value — decides.
         setIndex(10, (c) => c)
         readerLive = false // the pane is resting; the LIST set pos, at boot
         nav._setPos(7)
         nav._setListAnchor(3)
         nav.select.mockClear()
         await list.render()
         expect(nav.select).toHaveBeenCalledWith(3, 3)
         expect($rows().filter((a) => a.classList.contains("srr-row-current")).length).toBe(1)
      })

      it("leaves the cursor alone on a search rebuild too (the query is typed while reading)", async () => {
         setIndex(10, (c) => c)
         readerLive = true
         nav._setPos(7)
         nav._setSearch("title")
         nav.select.mockClear()
         await list.render()
         expect(nav.select).not.toHaveBeenCalled()
         expect(nav.currentChron()).toBe(7)
      })
   })

   it("does not move the cursor when the anchor is already the current article (reader return)", async () => {
      setIndex(10)
      nav._setAnchor(5) // live reader article: anchor === pos === 5, so seed === pos
      nav.select.mockClear()
      await list.render()
      expect(nav.select).not.toHaveBeenCalled() // no redundant cursor move
   })

   it("leaves the newest-default view ([ALL]/search) unselected so the first arrow establishes the cursor", async () => {
      // listAnchor returns -1 (newest) for a caught-up [ALL] and search; there's no
      // specific resolved article, so the list stays cursor-less — a fresh [ALL] boot
      // shows nothing selected, and the first arrow drops the cursor on the visible row.
      const current = () =>
         $rows()
            .filter((a) => a.classList.contains("srr-row-current"))
            .map((a) => Number(a.dataset.chron))
      setIndex(10) // default anchor -1, pos -1
      nav.select.mockClear()
      await list.render()
      expect(current()).toEqual([]) // nothing pre-selected
      expect(nav.select).not.toHaveBeenCalled()
   })

   it("anchors at the oldest article (no nav info) with the newer rows above it", async () => {
      setIndex(10)
      nav._setListAnchor(0) // listAnchor resolved the filter's oldest article
      await list.render()
      // Oldest at the bottom; every newer article sits above it (scroll up to advance).
      expect($chrons()).toEqual([9, 8, 7, 6, 5, 4, 3, 2, 1, 0])
      expect($chrons()[$rows().length - 1]).toBe(0)
      // The oldest row is the anchor scrolled to the top (jsdom scroll is a spy).
      expect(window.scrollTo).toHaveBeenCalled()
   })

   it("pages newer batches above on loadNewer (prepend), then exhausts at the top", async () => {
      setIndex(100)
      nav._setAnchor(50)
      await list.render()
      // One batch each side of the anchor: newer [80..51] above, [50..21] below.
      expect($chrons()[0]).toBe(80)
      expect($chrons()[$rows().length - 1]).toBe(21)
      await list.loadNewer()
      expect($chrons()[0]).toBe(99) // paged up to the newest, prepended above
      await list.loadNewer() // exhausted upward: no-op
      expect($chrons()[0]).toBe(99)
      // Older paging downward still works from the same window.
      await list.loadMore()
      expect($chrons()[$rows().length - 1]).toBe(0)
   })

   it("pins every row's intrinsic size so scrolling up doesn't jump", async () => {
      // Rows are content-visibility:auto with a 4rem placeholder, so an unpinned row
      // above the viewport would render at the placeholder and correct to its real
      // height only as you scroll into it — and with overflow-anchor:none that resize
      // jumps the viewport. Every insertion path (render + prepend) renders the new
      // rows once to measure, pins the measured height as contain-intrinsic-size,
      // then hands them back to the virtualizer, so no row ever corrects.
      setIndex(100)
      nav._setAnchor(50)
      await list.render() // window top is chron 80, with a newer batch above
      await list.loadNewer() // prepends 99..81 above
      const pinned = (row: HTMLElement): void => {
         // The temporary render-for-measurement override is handed back to the
         // .srr-row class's content-visibility:auto (no inline override left)...
         expect(row.style.getPropertyValue("content-visibility")).toBe("")
         // ...with the measured height pinned as the intrinsic-size placeholder.
         expect(row.style.getPropertyValue("contain-intrinsic-size")).toMatch(/^auto \d+px$/)
      }
      const prepended = $rows().filter((a) => Number(a.dataset.chron) > 80)
      expect(prepended.length).toBeGreaterThan(0)
      for (const row of prepended) pinned(row)
      // Initial-render rows are pinned the same way — the invariant holds at every
      // insertion path, not just the prepend.
      pinned($rows().find((a) => Number(a.dataset.chron) === 80)!)
   })

   it("show() rebuilds when the reader's article is outside the loaded window", async () => {
      setIndex(100)
      nav._setAnchor(50)
      await list.render() // window [80..21]
      expect($chrons()).not.toContain(5)
      data.findLeft.mockClear()
      nav._setAnchor(5) // the reader jumped far below the window
      await list.show()
      expect(data.findLeft).toHaveBeenCalled() // rebuilt
      expect($chrons()).toContain(5)
   })

   const $star = (chron: number) =>
      $rows()
         .find((a) => Number(a.dataset.chron) === chron)!
         .querySelector<HTMLElement>(".srr-row-star")!
   const tapStar = (chron: number) =>
      $star(chron).dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true }))

   it("renders a save star per row; saved rows carry srr-row-saved", async () => {
      setIndex(3)
      nav._setSaved([1])
      await list.render()
      expect($rows().every((a) => a.querySelector(".srr-row-star") !== null)).toBe(true)
      const saved = (chron: number) =>
         $rows()
            .find((a) => Number(a.dataset.chron) === chron)!
            .classList.contains("srr-row-saved")
      expect(saved(1)).toBe(true)
      expect(saved(0)).toBe(false)
      expect(saved(2)).toBe(false)
      expect($star(1).getAttribute("aria-pressed")).toBe("true")
   })

   it("tapping a row's star toggles saved without opening the reader", async () => {
      setIndex(3)
      await list.render()
      tapStar(2)
      expect(nav.toggleSaved).toHaveBeenCalledWith(2)
      expect(opened).toEqual([]) // the reader did NOT open
      const row = $rows().find((a) => Number(a.dataset.chron) === 2)!
      expect(row.classList.contains("srr-row-saved")).toBe(true)
      expect($star(2).getAttribute("aria-pressed")).toBe("true")
   })

   it("the saved view renders only saved chrons, in save order (newest save on top)", async () => {
      setIndex(6)
      nav._setSaved([0, 2, 4]) // saved in that order → same as chronIdx order here
      nav.filter.saved = true
      await list.render()
      expect($chrons()).toEqual([4, 2, 0]) // newest save (4) at the top, front (0) at the bottom
   })

   it("the saved view is ordered by SAVE time, not chronIdx (appended, not sorted)", async () => {
      setIndex(6)
      nav._setSaved([4, 0, 2]) // saved 4 first, then 0, then 2
      nav.filter.saved = true
      await list.render()
      // Newest save (2) on top → front of the queue (4, saved first) at the bottom.
      // A chronIdx sort would be [4,2,0]; save order is not that.
      expect($chrons()).toEqual([2, 0, 4])
   })

   it("saved paging is not cut short by a mid-queue chron 0 (save-order exhaustion)", async () => {
      // A saved article with chronIdx 0 can sit MID-queue in save order. The
      // chronIdx==0 "global oldest" exhaustion shortcut must not fire there, or the
      // earlier-saved (front-ward) rows below it would never page in.
      setIndex(200)
      const order = Array.from({ length: 35 }, (_, i) => 100 + i) // 35 distinct nonzero chrons
      order[5] = 0 // chron 0 saved mid-queue (save-index 5, with 5 more saves in front)
      nav._setSaved(order)
      nav.filter.saved = true
      nav._setListAnchor(order[order.length - 1]) // anchor at the newest save
      await list.render() // older batch = save-indices 34..5; its bottom edge (oldest) is chron 0
      await list.loadMore() // must page the front-ward saves (indices 4..0) past the chron-0 boundary
      const chrons = $chrons()
      expect(chrons).toContain(order[0]) // front-ward rows reached
      expect(chrons[chrons.length - 1]).toBe(order[0]) // the very front (first save) sits at the bottom
   })

   it("the saved view drops a row when its star is un-saved", async () => {
      setIndex(6)
      nav._setSaved([0, 2, 4])
      nav.filter.saved = true
      await list.render()
      tapStar(2)
      expect(nav.toggleSaved).toHaveBeenCalledWith(2)
      expect($chrons()).toEqual([4, 0]) // 2 left the feed
   })

   it("the saved view shows an empty state once the last row is un-saved", async () => {
      setIndex(3)
      nav._setSaved([1])
      nav.filter.saved = true
      await list.render()
      expect($chrons()).toEqual([1])
      tapStar(1)
      expect($rows().length).toBe(0)
      expect(container.querySelector(".srr-list-empty")).not.toBeNull()
   })

   it("refresh drops rows un-saved elsewhere (e.g. from the reader) in the saved view", async () => {
      setIndex(6)
      nav._setSaved([0, 2, 4])
      nav.filter.saved = true
      await list.render()
      expect($chrons()).toEqual([4, 2, 0])
      nav._setSaved([0, 4]) // article 2 un-saved in the reader
      list.refresh()
      expect($chrons()).toEqual([4, 0])
   })

   // ── Keyboard selection cursor (moveSelection) ──────────────────────────────
   // A/← step to the older neighbor (row below), D/→ to the newer (row above) —
   // mirroring the reader's left()/right(). The highlight is .srr-row-current.
   const $current = () =>
      $rows()
         .filter((a) => a.classList.contains("srr-row-current"))
         .map((a) => Number(a.dataset.chron))

   it("moveSelection steps the highlight to the older (down) / newer (up) neighbor", async () => {
      setIndex(10)
      nav._setAnchor(5) // reader's article → row 5 starts highlighted
      await list.render()
      expect($current()).toEqual([5])

      expect(await list.moveSelection("older")).toBe(4) // A/← → older = the row below
      expect($current()).toEqual([4]) // exactly one row highlighted
      expect(nav.select).toHaveBeenLastCalledWith(4, 1) // pos + feed synced

      expect(await list.moveSelection("newer")).toBe(5) // D/→ → newer = the row above
      expect(await list.moveSelection("newer")).toBe(6)
      expect($current()).toEqual([6])
   })

   it("moveSelection pages the next batch when stepping past the loaded edge", async () => {
      setIndex(35)
      nav._setAnchor(34) // newest; one older batch below → window [34..5]
      await list.render()
      expect($rows().length).toBe(30)
      // Walk the cursor down to the oldest loaded row (5).
      for (let i = 0; i < 29; i++) await list.moveSelection("older")
      expect($current()).toEqual([5])
      // One more older step pages the next batch in and lands on 4.
      expect(await list.moveSelection("older")).toBe(4)
      expect($rows().length).toBe(35)
      expect($current()).toEqual([4])
   })

   const $rowFor = (chron: number) => $rows().find((a) => Number(a.dataset.chron) === chron)!

   // A stub DOMRect for the scroll-positioning tests (jsdom reports zero rects).
   const rect = (top: number, bottom: number) =>
      ({ top, bottom, height: bottom - top, left: 0, right: 0, width: 0, x: 0, y: top, toJSON: () => ({}) }) as DOMRect

   it("at the oldest article it bumps the row (down) instead of moving", async () => {
      setIndex(5)
      nav._setAnchor(0) // oldest = current, at the bottom of the window
      await list.render()
      expect($current()).toEqual([0])
      expect(await list.moveSelection("older")).toBe(-1)
      expect($current()).toEqual([0]) // unchanged
      expect($rowFor(0).classList.contains("srr-row-bump-down")).toBe(true) // boundary cue
   })

   it("at the newest article it bumps the row (up) instead of moving", async () => {
      setIndex(5)
      nav._setAnchor(4) // newest = current, at the top of the window
      await list.render()
      expect($current()).toEqual([4])
      expect(await list.moveSelection("newer")).toBe(-1)
      expect($current()).toEqual([4])
      expect($rowFor(4).classList.contains("srr-row-bump-up")).toBe(true)
   })

   it("with no cursor yet, the first step establishes the selection on a visible row", async () => {
      setIndex(4) // newest-default ([ALL]) → nothing pre-selected (pos -1)
      await list.render()
      expect($current()).toEqual([])
      const landed = await list.moveSelection("newer")
      // The first key drops the cursor (no step); jsdom's zero-rect geometry
      // falls back to the oldest visible row. Exactly one row is now current.
      expect(landed).toBeGreaterThanOrEqual(0)
      expect($current()).toEqual([landed])
      expect(nav.select).toHaveBeenCalledWith(landed, expect.anything())
   })

   it("the first arrow with no cursor selects the topmost visible row", async () => {
      // firstVisibleRow scans real geometry for the topmost row in the viewport; the
      // test above only reaches the jsdom zero-rect fallback (the oldest row). Stub
      // the newest row off-screen above so it's skipped and the first in-band row wins.
      setIndex(4) // newest-default: no cursor, rows [3,2,1,0]
      await list.render()
      expect($current()).toEqual([])
      $rowFor(3).getBoundingClientRect = () => rect(-100, -50) // scrolled off the top (bottom ≤ inset)
      $rowFor(2).getBoundingClientRect = () => rect(10, 60) // first row reaching into the viewport
      nav.select.mockClear()
      const landed = await list.moveSelection("newer")
      expect(landed).toBe(2) // row 3 skipped, row 2 is the topmost in-band row
      expect($current()).toEqual([2])
      expect(nav.select).toHaveBeenCalledWith(2, 1)
   })

   it("moveSelection returns -1 on an empty list (no rows rendered)", async () => {
      setIndex(0) // total_art 0 → emptyState, rowsEl never created
      await list.render()
      expect(await list.moveSelection("older")).toBe(-1)
      expect(await list.moveSelection("newer")).toBe(-1)
   })

   it("on a single-row list, the first press establishes the cursor and the next bumps the edge", async () => {
      setIndex(1)
      await list.render()
      expect($chrons()).toEqual([0])
      expect(await list.moveSelection("older")).toBe(0) // no cursor → establish on the only row
      expect($current()).toEqual([0])
      // Genuinely exhausted both ways → no neighbor → bump + no move.
      expect(await list.moveSelection("older")).toBe(-1)
      expect($rows()[0].classList.contains("srr-row-bump-down")).toBe(true)
   })

   it("stepping up to an off-screen row scrolls it clear of the sticky day divider", async () => {
      setIndex(10)
      nav._setAnchor(5) // reader's article → row 5 current; row 6 is its newer neighbor
      await list.render()
      expect($current()).toEqual([5])

      // Row 6 sits off-screen ABOVE the viewport. The day dividers are sticky at
      // top:0, so top-aligning to the viewport edge alone parks the row beneath the
      // divider — its top hidden. The scroll must reserve the divider's height too.
      const target = $rowFor(6)
      target.getBoundingClientRect = () => rect(-100, -50)
      document
         .querySelectorAll<HTMLElement>(".srr-day-divider")
         .forEach((d) => Object.defineProperty(d, "offsetHeight", { value: 30, configurable: true }))
      Object.defineProperty(window, "scrollY", { value: 200, configurable: true })

      const spy = window.scrollTo as unknown as ReturnType<typeof vi.fn>
      spy.mockClear()
      expect(await list.moveSelection("newer")).toBe(6)
      // scrollY 200 + rect.top -100 − (sticky 0 + divider 30) = 70: flush below the
      // divider, no top margin (a margin would expose the same-day row above as a
      // gap). Without reserving the divider it lands at 92, leaving the top hidden.
      expect(spy).toHaveBeenCalledWith(0, 70)

      Object.defineProperty(window, "scrollY", { value: 0, configurable: true })
   })

   it("snaps flush when the same-day row above is clipped by the pinned divider (no gap)", async () => {
      setIndex(10) // dayLabelWith = 2 chrons/day, so row 6 is the 2nd row of its day (row 7 above)
      nav._setAnchor(5)
      await list.render()

      // The target row 6 sits comfortably in-band (top 80, not behind the inset),
      // but its same-day neighbour row 7 above is clipped by the pinned divider
      // (top 20 < divider-bottom 30 < bottom 80) — its empty lower edge would show
      // as a gap. The fix snaps row 6 flush to the divider bottom instead.
      $rowFor(6).getBoundingClientRect = () => rect(80, 140)
      $rowFor(7).getBoundingClientRect = () => rect(20, 80) // straddles the divider bottom
      document
         .querySelectorAll<HTMLElement>(".srr-day-divider")
         .forEach((d) => Object.defineProperty(d, "offsetHeight", { value: 30, configurable: true }))
      Object.defineProperty(window, "scrollY", { value: 200, configurable: true })

      const spy = window.scrollTo as unknown as ReturnType<typeof vi.fn>
      spy.mockClear()
      expect(await list.moveSelection("newer")).toBe(6)
      // scrollY 200 + rect.top 80 − (sticky 0 + divider 30) = 250 → row top lands at
      // 30 (flush), hiding the clipped row above. Old behavior left it at 80 (gap).
      expect(spy).toHaveBeenCalledWith(0, 250)

      Object.defineProperty(window, "scrollY", { value: 0, configurable: true })
   })

   it("stepping down parks the row flush above the toolbar (no bottom gap)", async () => {
      setIndex(10)
      nav._setAnchor(5) // row 5 current; older neighbour (row 4) is the step-down target
      await list.render()

      // Row 4 is below the live band (bottom 900 > innerHeight 768). It must land
      // flush against the toolbar inset (no toolbar in jsdom → bottom = 768), not
      // 8px above it — symmetric with the flush top, so going down leaves no gap.
      $rowFor(4).getBoundingClientRect = () => rect(840, 900)
      Object.defineProperty(window, "scrollY", { value: 0, configurable: true })

      const spy = window.scrollTo as unknown as ReturnType<typeof vi.fn>
      spy.mockClear()
      expect(await list.moveSelection("older")).toBe(4)
      // scrollY 0 + rect.bottom 900 − bottom 768 = 132 → row bottom lands at 768
      // (flush). With the old +8 margin it parked at 140, leaving an 8px gap.
      expect(spy).toHaveBeenCalledWith(0, 132)
   })

   // ── Roving tabindex ────────────────────────────────────────────────────────
   // Tab lands on the cursor only, not every article: exactly one row sits in the
   // Tab order (tabindex 0) — the selected row, or the first row when none is.
   const $tabbable = () =>
      $rows()
         .filter((a) => a.tabIndex === 0)
         .map((a) => Number(a.dataset.chron))

   it("keeps only the selected row in the Tab order", async () => {
      setIndex(10)
      nav._setAnchor(5) // reader's article → row 5 is the selection
      await list.render()
      expect($tabbable()).toEqual([5]) // exactly one Tab stop, on the cursor
      expect($rows().every((a) => a.tabIndex === (Number(a.dataset.chron) === 5 ? 0 : -1))).toBe(true)
   })

   it("with no selection, the first row is the lone Tab stop", async () => {
      setIndex(4) // newest-default ([ALL]) → nothing pre-selected (pos -1)
      await list.render()
      expect($current()).toEqual([]) // no cursor…
      expect($tabbable()).toEqual([3]) // …so the first (newest) row is reachable by Tab
   })

   it("the Tab stop follows the cursor as moveSelection steps", async () => {
      setIndex(10)
      nav._setAnchor(5)
      await list.render()
      expect($tabbable()).toEqual([5])
      await list.moveSelection("older")
      expect($tabbable()).toEqual([4]) // moved with the highlight
      await list.moveSelection("newer")
      expect($tabbable()).toEqual([5])
   })

   it("re-establishes the Tab stop when un-saving removes the row that held it", async () => {
      setIndex(6)
      nav._setSaved([0, 2, 4])
      nav.filter.saved = true
      await list.render()
      // Opens at the FRONT of the queue (save-index 0 = chron 0), selected as the
      // current row and so the lone Tab stop.
      expect($tabbable()).toEqual([0])
      tapStar(0) // un-save the row holding the Tab stop
      expect($chrons()).toEqual([4, 2])
      expect($tabbable()).toEqual([4]) // a remaining row must re-take the Tab order
   })

   // ── Anchor re-seed + divider integrity ─────────────────────────────────────
   it("re-seeds to the newest match when the anchor lies below the filter's oldest article", async () => {
      // 0,1 = ch2 (excluded); 2,3 = ch1. Anchor at 0 (a ch2 row): feedLeft(0)
      // under the ch1 filter is -1, so render re-seeds to the newest ch1 (3) and
      // opens newest-first there instead of anchoring on the non-matching row.
      setIndex(4, (c) => (c < 2 ? 2 : 1))
      nav.filter.feeds = new Map([[1, 0]])
      nav.filter.active = true
      nav._setPos(-1)
      nav._setListAnchor(0)
      await list.render()
      expect($chrons()).toEqual([3, 2]) // ch1 only, newest-first; never anchored on ch2's 0/1
   })

   it("omits day dividers in the saved view (save order is cross-time)", async () => {
      // Save order isn't date-monotonic, so day strata would repeat chaotically —
      // suppressed like search mode.
      setIndex(6)
      nav._setSaved([0, 2, 4])
      nav.filter.saved = true
      await list.render()
      expect($chrons()).toEqual([4, 2, 0])
      expect(document.querySelectorAll(".srr-day-divider").length).toBe(0)
   })

   // ── Bug #1 — refresh() saved-view empty state despite non-row children ───────
   // saved=[0,2,4] → three rows; the view is fully exhausted both ways, so rowsEl
   // holds non-row children (the wire terminus blocks — dividers are suppressed in
   // saved mode). refresh() after un-saving all three must show the empty state
   // even though childElementCount > 0 (the skip bug), and leave no dividers.
   it("refresh() shows the empty state when all saved rows are removed", async () => {
      setIndex(6)
      nav._setSaved([0, 2, 4])
      nav.filter.saved = true
      await list.render()
      expect(document.querySelectorAll(".srr-day-divider").length).toBe(0)

      // Un-save all three articles (simulating reader action) then call refresh()
      nav._setSaved([])
      list.refresh()

      // #1: empty state must appear (previously skipped because childElementCount > 0)
      expect(container.querySelector(".srr-list-empty")).not.toBeNull()
      expect(document.querySelectorAll(".srr-day-divider").length).toBe(0)
   })

   // ── Bug #4 — fetchOlder TypeError when rowsEl nulled mid-fetch ───────────────
   // Saved view with >=BATCH+1 articles so a second page is needed.  While
   // loadMeta is in flight, un-save the last visible row → showEmptyState() sets
   // rowsEl=null.  The re-check after loadMeta must also guard rowsEl or
   // rowsEl.appendChild throws.
   it("fetchOlder does not throw when rowsEl is nulled mid-loadMeta (saved view)", async () => {
      // 35 saved articles triggers a second page load (BATCH=30)
      const n = 35
      setIndex(n)
      const chronList = Array.from({ length: n }, (_, i) => i)
      nav._setSaved(chronList)
      nav.filter.saved = true
      nav._setListAnchor(chronList[n - 1]) // anchor at the newest save so older-paging is exercised
      await list.render() // lays the first 30 rows

      // Gate the next loadMeta batch so we can null rowsEl in flight
      let releaseLoadMeta: (() => void) | null = null
      const gate = new Promise<void>((r) => (releaseLoadMeta = () => r()))
      data.loadMeta.mockImplementation(async (chron: number) => {
         await gate
         const a = data._arts.get(chron)!
         return { f: a.f, w: a.p || a.a, t: a.t }
      })

      // Start paging; don't await yet
      const paging = list.loadMore()

      // While loadMeta is gated: un-save every visible row → showEmptyState → rowsEl=null
      nav._setSaved([])
      list.refresh()
      expect(container.querySelector(".srr-list-empty")).not.toBeNull()

      // Release the gated batch and let fetchOlder finish — must NOT throw
      releaseLoadMeta!()
      await expect(paging).resolves.not.toThrow()

      // Restore default loadMeta
      data.loadMeta.mockImplementation(async (chron: number) => {
         const a = data._arts.get(chron)!
         return { f: a.f, w: a.p || a.a, t: a.t }
      })
   })

   // ── Bug #10 — NaN feedId from a skeleton row in selectRow ────────────────────
   // selectRow on a skeleton (no dataset.feed) must NOT call nav.select with NaN.
   // It selects once, with the (chron, feed) data.getFeedId resolves — without
   // waiting for the row's meta card.
   it("selectRow on a skeleton does not call nav.select with NaN; selects with the resolved feed", async () => {
      setIndex(3)
      // Gate loadMeta so skeletons remain when we call moveSelection
      let releaseLoadMeta: (() => void) | null = null
      const gate = new Promise<void>((r) => (releaseLoadMeta = () => r()))
      data.loadMeta.mockImplementation(async (chron: number) => {
         await gate
         const a = data._arts.get(chron)!
         return { f: a.f, w: a.p || a.a, t: a.t }
      })

      const p = list.render()
      // Flush microtasks so skeletons are in DOM but fills are gated
      await new Promise((r) => setTimeout(r, 0))
      expect($rows().every((r) => r.classList.contains("srr-row-skeleton"))).toBe(true)

      // Move selection while rows are still skeletons
      nav.select.mockClear()
      await list.moveSelection("older") // establishes cursor on first visible row (skeleton)
      await new Promise((r) => setTimeout(r, 0)) // let the feed id resolve

      // The highlighted row is still a skeleton, and it is selected exactly once
      // with its real feed — never NaN.
      const currentRow = $rows().find((r) => r.classList.contains("srr-row-current"))
      expect(currentRow).not.toBeUndefined()
      expect(currentRow!.classList.contains("srr-row-skeleton")).toBe(true)
      const chron = Number(currentRow!.dataset.chron)
      expect(nav.select.mock.calls).toEqual([[chron, data._arts.get(chron)!.f]])

      releaseLoadMeta!()
      await p
      data.loadMeta.mockImplementation(async (c: number) => {
         const a = data._arts.get(c)!
         return { f: a.f, w: a.p || a.a, t: a.t }
      })
   })

   // ── Bug #10 follow-up — stale skeleton select after cursor move ────────────
   // refresh() can run between selectRow (skeleton) and the feed id resolving,
   // moving .srr-row-current to a different row. The late answer must NOT call
   // nav.select with the stale skeleton's chron.
   it("a skeleton select whose row lost .srr-row-current before its feed resolved does not select", async () => {
      setIndex(3)
      // Gate loadMeta so skeletons remain after render()
      let releaseLoadMeta: (() => void) | null = null
      const gate = new Promise<void>((r) => (releaseLoadMeta = () => r()))
      data.loadMeta.mockImplementation(async (chron: number) => {
         await gate
         const a = data._arts.get(chron)!
         return { f: a.f, w: a.p || a.a, t: a.t }
      })

      const p = list.render()
      // Flush microtasks so skeletons are in DOM but fills are gated
      await new Promise((r) => setTimeout(r, 0))
      expect($rows().every((r) => r.classList.contains("srr-row-skeleton"))).toBe(true)

      // Hold the skeleton's feed-id lookup until the cursor has moved
      let releaseFeedId: (() => void) | null = null
      const feedGate = new Promise<void>((r) => (releaseFeedId = () => r()))
      data.getFeedId.mockImplementationOnce(async (chron: number) => {
         await feedGate
         return data._arts.get(chron)!.f
      })

      // Establish cursor on chron=2 (newest) skeleton
      nav.select.mockClear()
      await list.moveSelection("older")
      const skeletonRow = $rows().find((r) => r.classList.contains("srr-row-current"))
      expect(skeletonRow).not.toBeUndefined()
      const skeletonChron = Number(skeletonRow!.dataset.chron)
      expect(nav.select).not.toHaveBeenCalled()

      // Simulate refresh() moving the cursor to a DIFFERENT chron (e.g. the reader
      // navigated away while the feed id was pending) — pick a row that is NOT
      // the skeleton we just selected.
      const otherChron = $chrons().find((c) => c !== skeletonChron)!
      nav._setPos(otherChron)
      list.refresh()
      expect(skeletonRow!.classList.contains("srr-row-current")).toBe(false)

      // Now let the feed id answer, release fills and wait for render to settle
      releaseFeedId!()
      releaseLoadMeta!()
      await p
      await new Promise((r) => setTimeout(r, 0))

      // nav.select must NOT have been called with the stale skeleton's chron
      const staleCall = nav.select.mock.calls.find((args) => args[0] === skeletonChron)
      expect(staleCall).toBeUndefined()

      data.loadMeta.mockImplementation(async (c: number) => {
         const a = data._arts.get(c)!
         return { f: a.f, w: a.p || a.a, t: a.t }
      })
   })

   // ── Row swipe actions (RDR14) ────────────────────────────────────────────
   // Driven through the REAL gestures.ts state machine (the module list.setup
   // registered its spec with, imported fresh by the outer beforeEach's
   // resetModules), because the registration itself is what has broken before:
   // a wrong import in list.ts only shows up when the callback runs. setupGestures
   // has to be called here as well — it is what installs the touch listeners.
   describe("row swipe actions", () => {
      // Same synthesized-touch machinery as gestures.test.ts: the handlers read
      // only .length and [i].clientX/clientY off touches/changedTouches.
      const touch = (type: string, pts: { clientX: number; clientY: number }[], target: EventTarget) => {
         const e = new Event(type, { bubbles: true, cancelable: true })
         Object.defineProperty(e, "touches", { value: type === "touchend" ? [] : pts, configurable: true })
         Object.defineProperty(e, "changedTouches", { value: pts, configurable: true })
         target.dispatchEvent(e)
         return e
      }
      const pt = (x: number, y = 300) => [{ clientX: x, clientY: y }]
      // A committed horizontal swipe on `row`: engage, cross the 64px trigger,
      // release. `dx < 0` is a left swipe (read), `dx > 0` a right one (★).
      const swipe = (row: HTMLElement, dx: number) => {
         touch("touchstart", pt(200), row)
         touch("touchmove", pt(200 + Math.sign(dx) * 20), row)
         touch("touchmove", pt(200 + dx), row)
         touch("touchend", pt(200 + dx), row)
      }
      const READ = -90 // past ROW_SWIPE_TRIGGER (64)
      const SAVE = 90

      beforeEach(async () => {
         // The list's own touchstart listeners are already registered by setup();
         // this installs the gesture machine's, on the same fresh module instance
         // list.ts holds (resetModules ran in the outer beforeEach).
         const gestures = await import("./gestures")
         const bar = document.createElement("nav")
         document.body.appendChild(bar)
         gestures.setupGestures({ toolbar: bar, onCycle: vi.fn() })
         // The hoisted mocks live for the whole FILE (only modules are reset), and
         // every case here asserts on call counts — clear the frontier ones per
         // case rather than reading another test's history.
         seenMod.recordSeen.mockClear()
         seenMod.markUnreadFrom.mockClear()
         nav.pendingFrontierUndo.mockClear()
         nav.markFrontierUndoOffered.mockClear()
         nav.undoFrontierMove.mockClear()
         nav.toggleSaved.mockClear()
         nav._undo = null
         // Same reason: the mount id lives for the whole file, and the
         // cross-mount case below switches lanes mid-test.
         data._setMid("0")
      })

      it("a left swipe marks an unread row read — its own feed's frontier only", async () => {
         setIndex(4, (c) => (c < 2 ? 1 : 2)) // chrons 0,1 → feed 1; 2,3 → feed 2
         await list.render()
         const row = $rows().find((r) => Number(r.dataset.chron) === 1)!
         expect(row.classList.contains("srr-row-unread")).toBe(true)
         swipe(row, READ)
         // ./seen's raise primitive, with an EMPTY membership: opening the row
         // would raise the whole navigation list, a row gesture raises one feed.
         expect(seenMod.recordSeen).toHaveBeenCalledTimes(1)
         const [feedId, pos, scope] = seenMod.recordSeen.mock.calls[0]
         expect(feedId).toBe(1)
         expect(pos).toBe(1)
         expect([...scope.members]).toEqual([])
         expect(scope.peek).toBe(false)
         // The row (and the older one of the same feed) re-derive as read; the
         // other feed's rows are untouched.
         expect(row.classList.contains("srr-row-unread")).toBe(false)
         expect(
            $rows()
               .find((r) => r.dataset.chron === "0")!
               .classList.contains("srr-row-unread"),
         ).toBe(false)
         expect(
            $rows()
               .find((r) => r.dataset.chron === "2")!
               .classList.contains("srr-row-unread"),
         ).toBe(true)
      })

      it("a left swipe on a read row rewinds that feed alone (the explicit rewind)", async () => {
         setIndex(3)
         nav._setSeen({ "feed:1": 2 }) // everything read
         await list.render()
         const row = $rows().find((r) => r.dataset.chron === "1")!
         swipe(row, READ)
         expect(seenMod.recordSeen).not.toHaveBeenCalled()
         expect(seenMod.markUnreadFrom).toHaveBeenCalledWith(1, expect.objectContaining({ peek: false }))
         expect([...seenMod.markUnreadFrom.mock.calls[0][1].members]).toEqual([1])
         expect(row.classList.contains("srr-row-unread")).toBe(true)
      })

      it("the inverse swipe restores the frontier EXACTLY (S57's snapshot, not chron−1)", async () => {
         setIndex(6)
         nav._setSeen({ "feed:1": 1 }) // read up to chron 1, four unread above
         await list.render()
         const row = $rows().find((r) => r.dataset.chron === "5")!
         swipe(row, READ) // raises feed:1 from 1 to 5 — four articles consumed
         expect(nav.getSeenMap()["feed:1"]).toBe(5)
         // The offer slot is taken here: app.ts asks for it on a READER render,
         // which for a list swipe is another surface, minutes later.
         expect(nav.markFrontierUndoOffered).toHaveBeenCalledTimes(1)
         swipe(row, READ) // the same row again: undo, not "lower to chron−1"
         expect(nav.undoFrontierMove).toHaveBeenCalledTimes(1)
         expect(seenMod.markUnreadFrom).not.toHaveBeenCalled()
         expect(nav.getSeenMap()["feed:1"]).toBe(1) // exactly where it was
      })

      // A swipe far ahead of a feed's frontier reads everything behind it, which
      // is exactly the silent bulk move RDR1's snackbar exists to announce — so
      // the mark-read routes through the SAME offer the reader's gestures use
      // (app.ts injects menus.offerFrontierUndo), instead of merely consuming the
      // slot. The offer marks the slot itself and applies its own size bar, so an
      // ordinary one-row swipe still says nothing.
      it("routes the mark-read through the injected frontier-undo offer", async () => {
         const offer = vi.fn(async () => {})
         list.setup(container, (c) => opened.push(c), undefined, undefined, offer)
         setIndex(6)
         nav._setSeen({ "feed:1": 1 })
         await list.render()
         const row = $rows().find((r) => r.dataset.chron === "5")!
         swipe(row, READ)
         expect(offer).toHaveBeenCalledTimes(1)
         // The offer owns marking the slot; the swipe must not double-answer it.
         expect(nav.markFrontierUndoOffered).not.toHaveBeenCalled()
         // Re-wire the default (no offer) so later cases keep the fallback path.
         list.setup(container, (c) => opened.push(c))
      })

      it("falls back to the rewind when the frontier moved since the swipe", async () => {
         setIndex(6)
         nav._setSeen({ "feed:1": 1 })
         await list.render()
         const row = $rows().find((r) => r.dataset.chron === "5")!
         swipe(row, READ)
         expect(nav.getSeenMap()["feed:1"]).toBe(5)
         // A later raise moves the frontier past where the swipe left it (reading
         // in the reader, a Mark-all-read, a sync merge — all write a high-water
         // that may be a foreign chron). The snapshot no longer describes the live
         // frontier, so replaying it would un-read what has been read since.
         nav._setSeen({ ...nav.getSeenMap(), "feed:1": 7 })
         swipe(row, READ)
         expect(nav.undoFrontierMove).not.toHaveBeenCalled()
         expect(seenMod.markUnreadFrom).toHaveBeenCalledTimes(1)
      })

      // …and likewise when the frontier did NOT move but the LANE did. The reader
      // is multi-store: chrons and feed ids are only unique within one mount, and
      // nav's seen map is the ACTIVE mount's. So a snapshot taken on store A can
      // match every other term of the guard on store B — same row number, same
      // feed number, B's own frontier sitting at the same value — and replaying it
      // would write A's frontier into B. The mount stamp is what rules it out.
      it("never replays another mount's snapshot after a store switch", async () => {
         setIndex(6)
         nav._setSeen({ "feed:1": 1 })
         await list.render()
         const row = $rows().find((r) => r.dataset.chron === "5")!
         swipe(row, READ) // the snapshot is taken on the home mount
         expect(nav.getSeenMap()["feed:1"]).toBe(5)
         // Switch lanes. Everything else the guard checks still matches — this is
         // the whole point: only the mid distinguishes the two stores.
         data._setMid("7")
         swipe(row, READ)
         expect(nav.undoFrontierMove).not.toHaveBeenCalled()
         expect(seenMod.markUnreadFrom).toHaveBeenCalledTimes(1)
         expect([...seenMod.markUnreadFrom.mock.calls[0][1].members]).toEqual([1])
      })

      it("a right swipe toggles ★ Saved without opening the reader", async () => {
         setIndex(3)
         await list.render()
         const row = $rows().find((r) => r.dataset.chron === "2")!
         swipe(row, SAVE)
         expect(nav.toggleSaved).toHaveBeenCalledWith(2)
         expect(row.classList.contains("srr-row-saved")).toBe(true)
         expect(row.querySelector(".srr-row-star")!.getAttribute("aria-pressed")).toBe("true")
         expect(opened).toEqual([])
      })

      it("the finger-lift's click after a committed swipe does not open the reader", async () => {
         setIndex(3)
         await list.render()
         const row = $rows().find((r) => r.dataset.chron === "2")!
         swipe(row, SAVE)
         row.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true }))
         expect(opened).toEqual([])
         // …and the guard is spent: a real tap right after still opens.
         row.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true }))
         expect(opened).toEqual([2])
      })

      it("paints the outcome while the finger is down and clears it on release", async () => {
         setIndex(3)
         await list.render()
         const row = $rows().find((r) => r.dataset.chron === "2")!
         touch("touchstart", pt(200), row)
         touch("touchmove", pt(170), row) // 30px left: engaged, not yet armed
         expect(row.dataset.swipe).toBe("read")
         expect(row.dataset.swipeIcon).toBe("✓") // an unread row will be marked read
         expect(row.style.getPropertyValue("--swipe")).toBe("-30px")
         expect(row.classList.contains("srr-row-armed")).toBe(false)
         touch("touchmove", pt(110), row) // 90px: armed, and damped past the trigger
         expect(row.classList.contains("srr-row-armed")).toBe(true)
         expect(parseFloat(row.style.getPropertyValue("--swipe"))).toBeGreaterThan(-90)
         touch("touchend", pt(110), row)
         expect(row.dataset.swipe).toBeUndefined()
         expect(row.style.getPropertyValue("--swipe")).toBe("")
      })

      it("stays still for the read toggle in a peek mode (★ Saved / search)", async () => {
         setIndex(3)
         nav._setSearch("title")
         await list.render()
         const row = $rows().find((r) => r.dataset.chron === "2")!
         touch("touchstart", pt(200), row)
         touch("touchmove", pt(110), row)
         expect(row.dataset.swipe).toBeUndefined() // no affordance for an inert action
         touch("touchend", pt(110), row)
         expect(seenMod.recordSeen).not.toHaveBeenCalled()
         expect(seenMod.markUnreadFrom).not.toHaveBeenCalled()
      })

      it("is inert on a skeleton row (read state is per feed, and its feed is unknown)", async () => {
         setIndex(3)
         let release: (() => void) | null = null
         const gate = new Promise<void>((r) => (release = () => r()))
         data.loadMeta.mockImplementation(async (chron: number) => {
            await gate
            const a = data._arts.get(chron)!
            return { f: a.f, w: a.p || a.a, t: a.t }
         })
         const p = list.render()
         try {
            await new Promise((r) => setTimeout(r, 0))
            const row = $rows()[0]
            expect(row.classList.contains("srr-row-skeleton")).toBe(true)
            swipe(row, READ)
            expect(seenMod.recordSeen).not.toHaveBeenCalled()
            // The ★ direction still works: it is addressed by chron alone.
            swipe(row, SAVE)
            expect(nav.toggleSaved).toHaveBeenCalled()
         } finally {
            // Ungate in a finally: a failed assertion here would otherwise leave
            // loadMeta blocked for every later case in the file.
            release!()
            await p
            data.loadMeta.mockImplementation(async (chron: number) => {
               const a = data._arts.get(chron)!
               return { f: a.f, w: a.p || a.a, t: a.t }
            })
         }
      })

      it("a vertical drag on a row is a scroll, never a row action", async () => {
         setIndex(3)
         await list.render()
         const row = $rows().find((r) => r.dataset.chron === "2")!
         touch("touchstart", [{ clientX: 200, clientY: 300 }], row)
         touch("touchmove", [{ clientX: 210, clientY: 400 }], row) // dy dominates
         touch("touchmove", [{ clientX: 320, clientY: 410 }], row) // a late horizontal drift
         touch("touchend", [{ clientX: 320, clientY: 410 }], row)
         expect(row.dataset.swipe).toBeUndefined()
         expect(seenMod.recordSeen).not.toHaveBeenCalled()
         expect(nav.toggleSaved).not.toHaveBeenCalled()
      })
   })

   // ── onStoreGrown — silent top-reopen after a store refresh ───────────────
   // A grown store (data.refresh + nav.onStoreRefreshed, both merged) must NOT
   // rebuild or move the viewport: the top merely reopens (terminus off, sentinel
   // kicked live again) so newer rows arrive through the existing prepend +
   // scroll-compensation machinery — invisibly above the fold when parked at the
   // top, on the next upward scroll otherwise. Exception: an empty state
   // (nothing on screen to disturb) rebuilds instead.
   describe("onStoreGrown", () => {
      it("reopens an exhausted top and pages the arrivals in, without rebuilding", async () => {
         setIndex(3) // chrons 0..2, anchored at newest → exhaustedTop, LATEST terminus
         await list.render()
         expect($top()).not.toBeNull()
         const keptRow = $rows()[0] // the node that was on top before
         const rowsBefore = $rows().length

         // Grow the store: article 3 lands above the current window.
         data._arts.set(3, art({ f: 1, t: "title 3", a: 3 }))
         data.db.total_art = 4

         await list.onStoreGrown()
         // The reopen PAGES: the observer it also kicks only re-delivers an
         // intersection that is already true, i.e. only for a list parked at its
         // top — and an anchored list sits centered on the article being read.
         expect($chrons()[0]).toBe(3)
         expect($rows().length).toBe(rowsBefore + 1)
         // Prepended, not rebuilt: the surrounding rows are the same nodes.
         expect($rows()[1]).toBe(keptRow)
         // …and the top re-exhausted at the new newest end.
         expect($top()).not.toBeNull()
      })

      it("keeps the terminus when the refresh brought nothing for this filter", async () => {
         setIndex(3)
         await list.render()
         expect($top()).not.toBeNull()
         await list.onStoreGrown() // no growth: the probe finds nothing newer
         expect($top()).not.toBeNull() // terminus untouched, no flicker
      })

      it("rebuilds when the list shows an empty state", async () => {
         setIndex(0)
         await list.render()
         expect(container.querySelector(".srr-list-empty")).not.toBeNull()

         data._arts.set(0, art({ f: 1, t: "title 0", a: 0 }))
         data.db.total_art = 1

         await list.onStoreGrown()
         expect($rows().length).toBeGreaterThan(0)
         expect(container.querySelector(".srr-list-empty")).toBeNull()
      })

      it("a stale probe bails on the token guard when a rerender supersedes it mid-flight", async () => {
         // Same discipline as "a superseding render aborts the gated one": gate
         // the reopen probe, rebuild while it's pending, then release it — the
         // stale onStoreGrown must not reopen the NEW render's top.
         setIndex(3)
         await list.render()
         data._arts.set(3, art({ f: 1, t: "title 3", a: 3 }))
         data.db.total_art = 4

         let release: (() => void) | null = null
         const gate = new Promise<void>((r) => (release = () => r()))
         nav.neighborNewer.mockImplementationOnce(async (chron: number) => {
            await gate
            return data.findRight(chron + 1)
         })

         const p = list.onStoreGrown() // probe dispatched, gated
         await list.rerender() // supersede: fresh token, rows [3..0], terminus present
         expect($chrons()).toEqual([3, 2, 1, 0])
         expect($top()).not.toBeNull()
         release!()
         await p
         // The stale probe found a match but bailed on the token guard: the new
         // render's terminus stays, exactly once.
         expect(container.querySelectorAll(".srr-wire-top").length).toBe(1)
      })

      it("kicks the top-sentinel observer on reopen so a user parked at the top still pages", async () => {
         // IntersectionObserver only fires on intersection CHANGES, and the usual
         // exhaustedTop position is parked at scroll 0 with the top sentinel
         // ALREADY intersecting — removing the terminus alone would never resume
         // paging there. The reopen must unobserve+re-observe the top sentinel,
         // which re-delivers its CURRENT intersection state.
         const calls: { op: string; el: Element }[] = []
         class FakeIO {
            observe(el: Element): void {
               calls.push({ op: "observe", el })
            }
            unobserve(el: Element): void {
               calls.push({ op: "unobserve", el })
            }
            disconnect(): void {
               // teardownObserver calls this on rebuild; nothing to record
            }
         }
         vi.stubGlobal("IntersectionObserver", FakeIO)
         try {
            setIndex(3)
            await list.render()
            // render lays [topSentinel, rows, bottomSentinel] into the container.
            const sentinel = container.firstElementChild!
            expect(sentinel.className).toBe("srr-list-sentinel")
            calls.length = 0

            data._arts.set(3, art({ f: 1, t: "title 3", a: 3 }))
            data.db.total_art = 4
            await list.onStoreGrown()
            expect(calls).toEqual([
               { op: "unobserve", el: sentinel },
               { op: "observe", el: sentinel },
            ])
         } finally {
            vi.unstubAllGlobals()
         }
      })
   })

   // ── "N new" arrivals pill (RDR3) ─────────────────────────────────────────
   // The silent prepend keeps the viewport pinned, which also makes the new rows
   // invisible. The pill is the signal — an OVERLAY, so the list's layout (and
   // therefore the pinning contract) is untouched — counting only what the
   // prepend already handed it.
   describe("new-arrivals pill", () => {
      const $pill = () => container.querySelector<HTMLElement>(".srr-new-pill")

      // Reopen an exhausted top with one fresh article waiting above it.
      async function grow(from: number, added: number): Promise<void> {
         setIndex(from)
         await list.render()
         for (let i = from; i < from + added; i++) data._arts.set(i, art({ f: 1, t: "title " + i, a: i }))
         data.db.total_art = from + added
         await list.onStoreGrown()
      }

      it("raises the pill with the arrivals the reopened runway prepends", async () => {
         // The reopen prepends its first batch itself, so the announcement lands
         // with the rows rather than waiting for a scroll that may never come —
         // the pill exists precisely for arrivals the reader would not otherwise
         // notice, and one that only appears once you have scrolled to the top
         // announces rows already on screen.
         await grow(3, 1)
         expect($chrons()[0]).toBe(3)
         const pill = $pill()
         expect(pill).not.toBeNull()
         expect(pill!.textContent).toContain("1 new")
         expect(pill!.tagName).toBe("BUTTON") // a control, not decoration
         expect(pill!.getAttribute("aria-label")).toBe("1 new article — jump to the top of the list")
      })

      it("accumulates across the batches one reopened runway drains", async () => {
         // 40 arrivals > BATCH(30): the runway pages twice before re-exhausting.
         await grow(3, 40) // the reopen pages the first batch
         expect($pill()!.textContent).toContain("30 new")
         await list.loadNewer()
         expect($pill()!.textContent).toContain("40 new")
         // Runway drained (top exhausted again) — a further page-in is a no-op
         // and, crucially, nothing else counts as an arrival from here.
         await list.loadNewer()
         expect($pill()!.textContent).toContain("40 new")
      })

      it("stays away for ordinary upward paging (no store growth)", async () => {
         setIndex(100)
         nav._setAnchor(50)
         await list.render()
         await list.loadNewer() // the user scrolling toward rows they already know about
         expect($chrons()[0]).toBe(99)
         expect($pill()).toBeNull()
      })

      it("tapping it scrolls to the top and dismisses", async () => {
         await grow(3, 1)
         await list.loadNewer()
         const spy = window.scrollTo as unknown as ReturnType<typeof vi.fn>
         spy.mockClear()
         $pill()!.click()
         expect(spy).toHaveBeenCalledWith({ top: 0, behavior: "smooth" })
         expect($pill()).toBeNull()
      })

      it("dismisses itself when the top is reached organically", async () => {
         await grow(3, 1)
         await list.loadNewer()
         expect($pill()).not.toBeNull()
         // jsdom parks scrollY at 0 — a scroll event there IS "reached the top".
         window.dispatchEvent(new Event("scroll"))
         expect($pill()).toBeNull()
      })

      it("a rebuild drops it (and its scroll listener)", async () => {
         await grow(3, 1)
         await list.loadNewer()
         expect($pill()).not.toBeNull()
         await list.rerender()
         expect($pill()).toBeNull()
         // The listener went with it: a scroll after the rebuild must not throw
         // or resurrect anything.
         window.dispatchEvent(new Event("scroll"))
         expect($pill()).toBeNull()
      })

      it("stays out of search mode (explicit result set, and the search bar owns that strip)", async () => {
         setIndex(3)
         nav._setSearch("title")
         await list.render()
         data._arts.set(3, art({ f: 1, t: "title 3", a: 3 }))
         data.db.total_art = 4
         await list.onStoreGrown()
         await list.loadNewer()
         expect($pill()).toBeNull()
      })

      it("stays out of ★ Saved too — a lane you curate, not a feed you follow", async () => {
         // Saving an article from the reader can itself reopen an exhausted
         // Saved runway (the new save arrives newer than every row on screen);
         // an "N new" pill announcing an article the reader just saved
         // themself would be noise, not news — see nav.lanePeek() (D11).
         setIndex(6)
         nav._setSaved([0, 2, 4])
         nav.filter.saved = true
         await list.render()
         expect($chrons()).toEqual([4, 2, 0])
         data._arts.set(5, art({ f: 1, t: "title 5", a: 5 }))
         data.db.total_art = 6
         nav._setSaved([0, 2, 4, 5]) // the new save, appended (newest)
         await list.onStoreGrown()
         await list.loadNewer()
         expect($pill()).toBeNull()
      })
   })

   // followCursor hands back the rebuild it starts, so app.ts can chain the
   // search bar's sync after a pane built this way.
   it("followCursor returns the rebuild it starts, and null when it starts none", async () => {
      setIndex(4)
      await list.render()
      nav._setPos(Number($rows()[0].dataset.chron))
      expect(list.followCursor()).toBeNull() // fast path: a rendered row
      list.invalidate()
      const stale = list.followCursor()
      expect(stale).toBeInstanceOf(Promise)
      await stale
      nav._setPos(-1)
      expect(list.followCursor()).toBeNull() // no cursor, window still fits
      list.invalidate()
      const unanchored = list.followCursor()
      expect(unanchored).toBeInstanceOf(Promise)
      await unanchored
      nav._setAnchor(2)
      const build = list.rerender()
      expect(list.followCursor()).toBeNull() // joins the rebuild in flight
      await build
   })

   // A row, a page or a cursor claim applies the device state and the cursor as
   // they are when it lands, not as they were when its build or fetch started.
   describe("rows and cursor claims use the state current when they apply", () => {
      const tick = () => new Promise((r) => setTimeout(r, 0))
      const unread = () =>
         $rows()
            .filter((a) => a.classList.contains("srr-row-unread"))
            .map((a) => a.dataset.chron)
      // loadMeta held for the chrons `held` names; everything else answers at once.
      const gateMeta = (held: (chron: number) => boolean) => {
         let release!: () => void
         const gate = new Promise<void>((r) => (release = r))
         data.loadMeta.mockImplementation(async (chron: number) => {
            if (held(chron)) await gate
            const a = data._arts.get(chron)!
            return { f: a.f, w: a.p || a.a, t: a.t }
         })
         return () => {
            release()
            data.loadMeta.mockImplementation(async (chron: number) => {
               const a = data._arts.get(chron)!
               return { f: a.f, w: a.p || a.a, t: a.t }
            })
         }
      }

      // The fast path centres the anchor; in ★ Saved a row un-saved from the
      // reader must already be gone, or its removal (listRows' refresh, later)
      // shifts the centred row by its height.
      it("the show() fast path drops ★ Saved rows un-saved elsewhere before centring the anchor", async () => {
         setIndex(8)
         nav.filter.saved = true
         nav._setSaved([2, 3, 4, 5, 6])
         await list.render()
         expect($chrons()).toContain(5)
         nav._setPos(4)
         nav._setSaved([2, 3, 4, 6]) // 5 un-saved from the reader, above the anchor
         const fiveAtScroll: boolean[] = []
         vi.mocked(window.scrollTo).mockImplementation(() => void fiveAtScroll.push($chrons().includes(5)))
         await list.show()
         expect(fiveAtScroll).toEqual([false])
      })

      // A fill paints the read state as of the fill, not as of the build.
      it("a row filled after a mid-fill seen write paints the new read state", async () => {
         setIndex(4)
         const release = gateMeta((c) => c === 0)
         const p = list.render()
         await tick()
         nav._setSeen({ "feed:1": 3 }) // read everything while row 0's card is in flight
         list.refresh()
         release()
         await p
         expect(unread()).toEqual([])
      })

      it("a page appended after a mid-fetch seen write paints the new read state", async () => {
         setIndex(40)
         await list.render() // 39..10
         const release = gateMeta((c) => c < 10)
         const page = list.loadMore()
         await tick()
         nav._setSeen({ "feed:1": 39 })
         release()
         await page
         expect($chrons()).toContain(0)
         expect(unread().filter((c) => Number(c) < 10)).toEqual([]) // the page, not the rows already on screen
      })

      it("a page prepended after a mid-fetch seen write paints the new read state", async () => {
         setIndex(100)
         nav._setAnchor(50)
         await list.render() // a window around 50, newer rows still to page in
         const top = Math.max(...$chrons())
         const release = gateMeta((c) => c > top)
         const page = list.loadNewer()
         await tick()
         nav._setSeen({ "feed:1": 99 })
         release()
         await page
         expect(Math.max(...$chrons())).toBeGreaterThan(top)
         expect(unread().filter((c) => Number(c) > top)).toEqual([]) // the page, not the rows already on screen
      })

      it("a search row filled after a mid-fill seen write paints the new read state", async () => {
         setIndex(3)
         nav._setSearch("title")
         const release = gateMeta((c) => c === 0)
         const p = list.render()
         await tick()
         nav._setSeen({ "feed:1": 2 })
         list.refresh()
         release()
         await p
         expect(unread()).toEqual([])
      })

      // A rebuild that started before a landing must not claim the cursor
      // the landing just wrote — the reader would show one article while the
      // cursor, the star and the arrows describe the list's seed.
      it("a rebuild does not claim the cursor once a landing moved it mid-build", async () => {
         setIndex(8)
         nav._setListAnchor(2) // the lane's resume row: a claim candidate
         let release!: () => void
         const gate = new Promise<void>((r) => (release = r))
         const feedLeft = nav.feedLeft.getMockImplementation()!
         nav.feedLeft.mockImplementationOnce(async (from: number) => {
            await gate
            return feedLeft(from)
         })
         nav.select.mockClear()
         const p = list.render()
         await tick()
         nav._setPos(6) // a landing committed while the build was walking
         release()
         await p
         expect(nav.select).not.toHaveBeenCalled()
         expect(nav.currentChron()).toBe(6)
      })

      it("a search rebuild does not claim the cursor once a landing moved it mid-build", async () => {
         setIndex(8)
         nav._setSearch("title")
         let release!: () => void
         const gate = new Promise<void>((r) => (release = r))
         const feedLeft = nav.feedLeft.getMockImplementation()!
         nav.feedLeft.mockImplementationOnce(async (from: number) => {
            await gate
            return feedLeft(from)
         })
         nav.select.mockClear()
         const p = list.render()
         await tick()
         nav._setPos(3)
         release()
         await p
         expect(nav.select).not.toHaveBeenCalled()
      })

      it("a rebuild with no landing mid-build still claims its resume row", async () => {
         setIndex(8)
         nav._setListAnchor(2)
         nav.select.mockClear()
         await list.render()
         expect(nav.select).toHaveBeenCalledWith(2, 1)
      })
   })
})
