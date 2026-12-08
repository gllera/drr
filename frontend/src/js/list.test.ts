import { describe, it, expect, vi, beforeEach, afterEach } from "vitest"
import { FakeServer, type NewArticle } from "./testkit/fake-server"
import { refreshVia } from "./testkit/refresh"

// list.ts captures its container at setup() and holds module-scoped paging
// state, so each test gets a fresh module graph via vi.resetModules() + dynamic
// import. Nothing the list reads is mocked: the REAL nav, lane window, resident
// state, read overlay and outbox run over the fake API server
// (testkit/fake-server.ts, pinned to the real handlers by the API vectors)
// through the real transport (step-5 design §8.1, §13.1). Two modules are
// stubbed: ./refresh (the pull-to-refresh action, which would pull the poll in
// behind it) and ./fmt's clock-dependent formatters.

vi.mock("./refresh", () => ({ refreshNow: vi.fn(async () => "") }))

vi.mock("./fmt", async (importOriginal) => ({
   ...(await importOriginal<typeof import("./fmt")>()),
   timeAgo: (n: number) => `${n}s`,
   // Two units of w per "day" (the fixtures set w = id), so a small store spans
   // several strata. list.ts relabels through the hoisted-ctx pair; the ctx
   // itself is opaque to it.
   dayLabelCtx: () => ({ nowYear: 0, midnightNow: 0 }),
   dayLabelWith: (n: number) => "D" + Math.floor(n / 2),
}))

type List = typeof import("./list")

const tick = () => new Promise((r) => setTimeout(r, 0))

// A stub DOMRect for the scroll-positioning tests (jsdom reports zero rects).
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

let seq = 0

describe("list", () => {
   let server: FakeServer
   let list: List
   let nav: typeof import("./nav")
   let data: typeof import("./data")
   let model: typeof import("./model")
   let container: HTMLElement
   let opened: number[]

   const $rows = () => Array.from(container.querySelectorAll<HTMLElement>("a.srr-row"))
   const $ids = () => $rows().map((a) => Number(a.dataset.chron))
   const $row = (id: number) => $rows().find((a) => Number(a.dataset.chron) === id)!
   const $current = () =>
      $rows()
         .filter((a) => a.classList.contains("srr-row-current"))
         .map((a) => Number(a.dataset.chron))
   const $unread = () =>
      $rows()
         .filter((a) => a.classList.contains("srr-row-unread"))
         .map((a) => Number(a.dataset.chron))
   const $end = () => container.querySelector(".srr-wire-end")
   const $top = () => container.querySelector(".srr-wire-top")
   // This case's own API requests, as "METHOD /path?query". Every API request
   // but GET /api/state names its instance (`i=`, last), and each case has its
   // own (beforeEach). That is what makes the filter exact: an earlier case's
   // module graph can still flush its outbox (the 1 s idle timer) through the
   // global fetch — this case's server by then — and the fake logs that request
   // before it answers the foreign instance 412. Compared whole, never as a
   // prefix: "inst-1" is a prefix of "inst-10". (The fake answers anything that
   // is not /api/ — the static layer's db.gz — with a 404 nothing reads.)
   const mine = (url: string) => new URLSearchParams(url.split("?")[1] ?? "").get("i") === server.instance
   const apiCalls = () =>
      server.requests.filter((r) => r.url.startsWith("/api/") && mine(r.url)).map((r) => `${r.method} ${r.url}`)

   // A store of `n` articles, ids 0..n-1 (a store's first id is 0, D42), in one
   // fetch commit: feed `feed(id)` (default 1), title "title <id>", w = id (the
   // day-label stub's clock). Every feed an article names is seeded first.
   function seed(
      n: number,
      o: {
         feed?: (id: number) => number
         read?: (id: number) => boolean
         saved?: (id: number) => number | null // the save sequence
         hits?: (id: number) => string[]
         title?: (id: number) => string
      } = {},
   ): void {
      const cards: NewArticle[] = []
      for (let id = 0; id < n; id++) {
         const f = o.feed?.(id) ?? 1
         if (!server.feeds.has(f)) server.feed(f)
         cards.push({
            f,
            t: o.title?.(id) ?? "title " + id,
            w: id,
            read: o.read?.(id) ?? false,
            saved: o.saved?.(id) ?? null,
            hits: o.hits?.(id) ?? [],
         })
      }
      server.commit(cards)
   }

   // Boot the reader's core over the server as it stands — the resident state,
   // then the lane — the way app.ts's list route does (data.init,
   // nav.applyFilter). The list's own render then opens the view through
   // nav.listAnchor(). `cursor` puts the reader's cursor on an article first.
   async function open(tokens: string[] = [], o: { unread?: boolean; cursor?: number } = {}): Promise<void> {
      await data.init({})
      nav.setUnreadOnly(o.unread ?? false)
      nav.applyFilter(tokens)
      if (o.cursor !== undefined) point(o.cursor)
   }

   // The reader's cursor on `id`: what a landing, or the list's own selection,
   // leaves behind.
   function point(id: number): void {
      nav.select(id, server.articles.find((a) => a.id === id)!.f)
   }

   // Animation frames run only when a case drains them: an anchored build's
   // settle loop (fonts.ready, then a frame per measurement) would otherwise
   // commit — and scroll — whenever jsdom's timer-driven frames happen to fire,
   // into whichever case is running by then.
   let frames: FrameRequestCallback[] = []
   // fonts.ready's microtask first (it queues the settle loop's first frame),
   // then every frame: an unsettled tick queues the next one.
   async function drainFrames(): Promise<void> {
      for (let i = 0; i < 6; i++) await Promise.resolve()
      while (frames.length) frames.shift()!(0)
   }

   beforeEach(async () => {
      document.body.innerHTML = '<div class="srr-list"></div>'
      container = document.querySelector(".srr-list")!
      // jsdom has no layout: pin the list's width so the row-swipe trigger (the
      // larger of its 64px floor and 35% of the surface) is the floor here.
      Object.defineProperty(container, "clientWidth", { value: 160, configurable: true })
      opened = []
      // jsdom has no real scroll; keep scrollTo a no-op spy.
      window.scrollTo = vi.fn()
      localStorage.clear()
      server = new FakeServer()
      // A fresh instance per case: an earlier case's module graph may still flush
      // its outbox (the 1 s idle timer) into this case's server. The foreign
      // instance keeps those marks from APPLYING here (a 412); it does not keep
      // the requests from arriving, so every request count reads this case's
      // instance alone (apiCalls, sentReads).
      server.instance = `inst-${++seq}`
      vi.stubGlobal("fetch", server.fetch)
      frames = []
      vi.stubGlobal("requestAnimationFrame", (cb: FrameRequestCallback) => frames.push(cb))
      vi.stubGlobal("cancelAnimationFrame", () => {})
      vi.resetModules()
      model = await import("./model")
      data = await import("./data")
      nav = await import("./nav")
      list = await import("./list")
      list.setup(container, (id) => opened.push(id))
   })

   afterEach(() => {
      vi.useRealTimers()
      vi.unstubAllGlobals()
   })

   it("renders rows from the window's cards, newest first, with title + feed·age meta", async () => {
      seed(4)
      await open()
      await list.render()
      expect($ids()).toEqual([3, 2, 1, 0])
      const top = $rows()[0]
      expect(top.querySelector(".srr-row-title")!.textContent).toBe("title 3")
      // Source-first head: feed name leads, age right-aligned beside it.
      expect(top.querySelector(".srr-row-source")!.textContent).toBe("Feed 1")
      // timeAgo is stubbed to `${w}s`, and the fixture's w is the id.
      expect(top.querySelector(".srr-row-age")!.textContent).toBe("3s")
      expect(top.getAttribute("href")).toBe("#3")
      // One request opened the view; the rows needed no other (no per-row fill).
      expect(apiCalls().filter((c) => c.startsWith("GET /api/list"))).toHaveLength(1)
   })

   it("inserts a sticky day divider before the first row of each day stratum", async () => {
      // dayLabelWith stub buckets 2 ids/day; rows 5..0 → D2,D2,D1,D1,D0,D0.
      seed(6)
      await open()
      await list.render()
      const divs = Array.from(container.querySelectorAll(".srr-day-divider"))
      expect(divs.map((d) => d.textContent)).toEqual(["D2", "D1", "D0"])
      // Each divider sits immediately before the newest row of its day.
      expect((divs[0].nextElementSibling as HTMLElement).dataset.chron).toBe("5")
      expect((divs[1].nextElementSibling as HTMLElement).dataset.chron).toBe("3")
   })

   it("draws day strata in a search — newest first, a walk down the days like a lane (D87)", async () => {
      seed(6)
      await open(["q:title"])
      await list.render()
      expect($rows().length).toBe(6)
      expect(Array.from(container.querySelectorAll(".srr-day-divider")).map((d) => d.textContent)).toEqual([
         "D2",
         "D1",
         "D0",
      ])
   })

   it("omits day dividers in ★ Saved (save order is cross-time)", async () => {
      seed(6, { saved: (id) => (id === 4 || id === 1 ? 6 - id : null) })
      await open(["~saved"])
      await list.render()
      expect($rows().length).toBe(2)
      expect(container.querySelectorAll(".srr-day-divider").length).toBe(0)
   })

   it("draws day strata in a w: lane — an ordered lane like any other (RDR-22)", async () => {
      server.rule("hot")
      seed(6, { hits: () => ["hot"] })
      await open(["w:hot"])
      await list.render()
      expect($ids()).toEqual([5, 4, 3, 2, 1, 0])
      expect(Array.from(container.querySelectorAll(".srr-day-divider")).map((d) => d.textContent)).toEqual([
         "D2",
         "D1",
         "D0",
      ])
   })

   it("fires onInteractive at first paint, before a ★ Saved card lookup answers", async () => {
      // Five saves, then a sixth made on this device after the view opened: its
      // card is in neither the view nor the card cache, so its row is born a
      // skeleton and looked up (at=<id>&limit=1, RDR-14).
      seed(8, { saved: (id) => (id < 5 ? id + 1 : null) })
      await open(["~saved"])
      await list.render()
      nav.toggleSaved(6)
      const held = server.hold(/limit=1/)
      const cb = vi.fn()
      const p = list.render(false, cb)
      await tick()
      await tick()
      expect(cb).toHaveBeenCalledTimes(1) // fired at first paint, the lookup still held
      expect($row(6).classList.contains("srr-row-skeleton")).toBe(true)
      held.release()
      await p
      expect(cb).toHaveBeenCalledTimes(1) // not re-fired after the fill
      expect($row(6).classList.contains("srr-row-skeleton")).toBe(false)
   })

   it("paints a ★ Saved seed that has no card at once: first paint never waits for a lookup (D35)", async () => {
      // The reader sits on a save made on this device after the view opened: the
      // seed is a member with no card anywhere. renderListSurface holds the list
      // mutex until first paint, and a card lookup has no deadline (step-5
      // design §15 #10), so the seed is painted as a skeleton and filled after.
      seed(8, { saved: (id) => (id < 5 ? id + 1 : null) })
      await open(["~saved"])
      await list.render()
      nav.toggleSaved(6)
      point(6)
      const held = server.hold(/limit=1/)
      const cb = vi.fn()
      const p = list.render(false, cb)
      await tick()
      await tick()
      expect(cb).toHaveBeenCalledTimes(1) // painted, the lookup still held
      expect($row(6).classList.contains("srr-row-skeleton")).toBe(true)
      expect($current()).toEqual([6]) // the reader's article, highlighted already
      held.release()
      await p
      expect($row(6).classList.contains("srr-row-skeleton")).toBe(false)
      expect(nav.currentChron()).toBe(6)
   })

   it("claims a seed once its card arrives after first paint, and lands on it", async () => {
      // 5b's ★ Saved window lands on a save it holds the card of, so today a
      // seed with no card is always the reader's own article, which needs no
      // claim. A view that landed on one — stood in for here by the real view
      // with its landing() overridden — still gets its claim, with the card's
      // feed, once the lookup answers; and land-once lands on it.
      seed(9, { saved: (id) => (id < 5 ? id + 1 : null) })
      await open(["~saved"])
      await list.render()
      nav.toggleSaved(6)
      nav.toggleSaved(7) // 7 sits above 6: the seed is mid-lane
      const v = nav.view()
      v.landing = () => 6
      nav.select(-1, -1) // no cursor: the build seeds on the landing
      const held = server.hold(/limit=1/)
      const scrollSpy = window.scrollTo as unknown as ReturnType<typeof vi.fn>
      const p = list.render()
      await tick()
      await tick()
      expect(nav.currentChron()).toBe(-1) // no feed to select it with yet
      held.release()
      await p
      expect(nav.currentChron()).toBe(6)
      expect(model.cursor().feedId).toBe(1)
      expect($current()).toEqual([6])
      const n = scrollSpy.mock.calls.length
      await drainFrames()
      expect(scrollSpy.mock.calls.length).toBeGreaterThan(n) // land-once re-armed on the claim, and landed
   })

   it("fires onInteractive on an empty store too, or the surface stays 'busy'", async () => {
      server.feed(1)
      await open()
      const cb = vi.fn()
      await list.render(false, cb)
      expect(cb).toHaveBeenCalledTimes(1)
      expect(container.querySelector(".srr-list-empty")).not.toBeNull()
   })

   it("fires onInteractive on the show() reuse path (no rebuild)", async () => {
      seed(4)
      await open([], { cursor: 2 }) // a rendered row, so show() takes the reuse path
      await list.render()
      const cb = vi.fn()
      await list.show(false, cb) // builtKey matches + row present → reuse
      expect(cb).toHaveBeenCalledTimes(1)
   })

   it("a superseding render retires the one waiting on the entry page (no duplicate rows)", async () => {
      seed(20)
      await open()
      const held = server.hold(/GET \/api\/list/)
      const p1 = list.render()
      await tick()
      const p2 = list.render() // supersede while the entry page is in flight
      await tick()
      held.release()
      await Promise.all([p1, p2])
      // One clean set of 20 rows — nothing from the superseded build.
      expect($ids()).toEqual([...Array(20).keys()].reverse())
      expect(new Set($ids()).size).toBe(20)
   })

   it("a lane change while the entry page is in flight paints the lane as it is now", async () => {
      // A search keystroke (or a pick) replaces the lane while the build waits on
      // the previous view's entry page: the answer it gets is that view's, and
      // the build asks again instead of painting the old lane under the new one.
      seed(6, { feed: (id) => (id % 2 === 0 ? 1 : 2) })
      await open(["1"])
      const held = server.hold(/lane=f%3A1&/)
      const p = list.render()
      await tick()
      nav.applyFilter(["2"])
      held.release()
      await p
      expect($ids()).toEqual([5, 3, 1])
      expect(list.reconcile(true)).toBeNull() // the build is the new lane's, not one to redo
   })

   // nav answers listAnchor() for the view it holds when the entry page lands,
   // and the build reads nav.view() a few microtasks later. An entry made in
   // between (an instance change, a Show-read flip) leaves the build a seed from
   // the replaced view. The entry is made here from inside nav's answer — the
   // real view's seed(), overridden once — which is exactly that gap.
   function enterDuringAnswer(tokens: string[]): void {
      const v = nav.view()
      const seedOf = v.seed.bind(v)
      v.seed = (cursor) => {
         v.seed = seedOf
         nav.applyFilter(tokens)
         return seedOf(cursor)
      }
   }

   it("an entry made between nav's answer and the build's read of the view builds the lane it made", async () => {
      seed(6, { feed: (id) => (id % 2 === 0 ? 1 : 2) })
      await open(["1"])
      await list.render() // feed 1's view is open: [4, 2, 0]
      enterDuringAnswer(["2"])
      await list.rerender()
      // Not feed 1's seed painted as a skeleton under feed 2's key.
      expect($ids()).toEqual([5, 3, 1])
      expect(container.querySelector(".srr-row-skeleton")).toBeNull()
      expect(list.reconcile(true)).toBeNull()
   })

   it("…and when the replaced view's answer was an empty lane", async () => {
      seed(4)
      server.feed(99) // a known feed with nothing in it
      await open(["99"])
      await list.render() // feed 99's view is open, and empty
      enterDuringAnswer(["1"])
      await list.rerender()
      expect($ids()).toEqual([3, 2, 1, 0]) // not feed 99's empty state under feed 1's key
      expect(list.reconcile(true)).toBeNull()
   })

   it("a search paints one batch (BATCH=30) from its first page and pages the server past 100 on loadMore", async () => {
      // 131 matches: the first page holds fewer than all of them (D88), so the
      // list paints 30 of it and asks the server for the older ones with
      // before= once the resident cards run out.
      seed(131, { title: (id) => "t" + id + " match" })
      await open(["q:match"])
      await list.render()
      expect($rows().length).toBe(30) // the first BATCH, newest match first
      expect(apiCalls().filter((u) => u.includes("/api/list")).length).toBe(1)
      // The window recycles the far end, so progress is the lowest id painted:
      // ids run 0..130 newest first, so 101 matches deep is id 30.
      const lowest = () => Math.min(...$rows().map((r) => Number(r.dataset.chron)))
      for (let i = 0; i < 40 && lowest() > 30; i++) await list.loadMore()
      expect(lowest()).toBeLessThanOrEqual(30)
      const lists = apiCalls().filter((u) => u.includes("/api/list"))
      expect(lists.length).toBeGreaterThanOrEqual(2)
      expect(lists.some((u) => u.includes("before="))).toBe(true)
      const ids = $rows().map((r) => Number(r.dataset.chron))
      expect(ids).toEqual([...ids].sort((x, y) => y - x)) // descending id order
   })

   it("fillRow falls back to '(untitled)' for an empty title", () => {
      const row = list.rowEl(1, undefined, false)
      list.fillRow(row, { id: 1, f: 1, w: 100, t: "", read: false }, false)
      expect(row.querySelector(".srr-row-title")!.textContent).toBe("(untitled)")
   })

   // The relevance dots sit after the source name, before the age (D189).
   describe("the row's tier dots", () => {
      const dots = (row: HTMLElement) => row.querySelector(".srr-row-head > .srr-row-tier") as HTMLElement
      it("paints one filled dot per tier between the source and the age", () => {
         const row = list.rowEl(1, { id: 1, f: 1, w: 100, t: "a", read: false, tier: 3 }, false)
         const head = row.querySelector(".srr-row-head")!
         expect([...head.children].map((c) => [...c.classList].find((k) => k.startsWith("srr-row-")))).toEqual([
            "srr-row-source",
            "srr-row-tier",
            "srr-row-age",
         ])
         expect(dots(row).hidden).toBe(false)
         expect(dots(row).querySelectorAll("i.on").length).toBe(3)
      })
      it("hides the dots of an unscored card, and tier 0 shows three hollow ones", () => {
         const row = list.rowEl(1, { id: 1, f: 1, w: 100, t: "a", read: false, tier: null }, false)
         expect(dots(row).hidden).toBe(true)
         list.fillRow(row, { id: 1, f: 1, w: 100, t: "a", read: false, tier: 0 }, false)
         expect(dots(row).hidden).toBe(false)
         expect(dots(row).querySelectorAll("i").length).toBe(3)
         expect(dots(row).querySelectorAll("i.on").length).toBe(0)
      })
      it("repaints a recycled row, and hides what a scored card left behind", () => {
         const row = list.rowEl(1, { id: 1, f: 1, w: 100, t: "a", read: false, tier: 2 }, false)
         list.fillRow(row, { id: 2, f: 1, w: 100, t: "b", read: false, tier: 1 }, false)
         expect(dots(row).querySelectorAll("i.on").length).toBe(1)
         list.fillRow(row, { id: 3, f: 1, w: 100, t: "c", read: false, tier: null }, false)
         expect(dots(row).hidden).toBe(true)
         expect(dots(row).querySelectorAll("i.on").length).toBe(0)
         // The source and the age stay on their own nodes.
         expect(row.querySelector(".srr-row-source")!.textContent).not.toBe("")
         expect(row.querySelector(".srr-row-age")!.textContent).not.toBe("")
      })
   })

   it("relabelDividers builds nothing while every row is still a skeleton", () => {
      const rows = document.createElement("div")
      rows.className = "srr-list-rows"
      rows.append(list.rowEl(2, undefined, false), list.rowEl(1, undefined, false), list.rowEl(0, undefined, false))
      container.replaceChildren(rows)
      list.__setRowsForTest(rows)
      list.__relabelDividersForTest()
      expect(rows.querySelectorAll(".srr-day-divider").length).toBe(0)
   })

   it("relabelDividers skips skeleton rows (no data-ts)", () => {
      // Build a rows container by hand: one filled row, one skeleton.
      const rows = document.createElement("div")
      rows.className = "srr-list-rows"
      const filled = list.rowEl(5, { id: 5, f: 1, w: 1700000000, t: "a", read: false }, false)
      const skel = list.rowEl(4, undefined, false)
      rows.append(filled, skel)
      container.replaceChildren(rows)
      list.__setRowsForTest(rows)
      list.__relabelDividersForTest()
      // Exactly one divider — for the filled row; the skeleton contributes none.
      expect(rows.querySelectorAll(".srr-day-divider").length).toBe(1)
   })

   it("builds a skeleton row when no card is given, then fills it", () => {
      server.feed(1) // data.feedTitle reads the state; before init it is "[DELETED]"
      const row = list.rowEl(3, undefined, false)
      expect(row.classList.contains("srr-row-skeleton")).toBe(true)
      expect(row.dataset.chron).toBe("3")
      expect(row.getAttribute("href")).toContain("#3")
      // No content yet, and no data-ts (dividers must skip it).
      expect(row.querySelector(".srr-row-title")!.textContent).toBe("")
      expect(row.dataset.ts).toBeUndefined()

      list.fillRow(row, { id: 3, f: 1, w: 1700000003, t: "title 3", read: false }, false)
      expect(row.classList.contains("srr-row-skeleton")).toBe(false)
      expect(row.classList.contains("srr-row-unread")).toBe(true)
      expect(row.dataset.ts).toBe("1700000003")
      expect(row.dataset.feed).toBe("1")
      expect(row.querySelector(".srr-row-title")!.textContent).toBe("title 3")
      // A feed the resident state does not list reads as deleted (data.feedTitle).
      expect(row.querySelector(".srr-row-source")!.textContent).toBe("[DELETED]")
   })

   it("a ★ Saved row with no card yet is a skeleton until its lookup answers, then takes the card's flag", async () => {
      seed(8, { saved: (id) => (id < 5 ? id + 1 : null), read: (id) => id === 6 })
      await open(["~saved"])
      await list.render()
      nav.toggleSaved(6) // saved on this device after the view opened: no card anywhere
      const held = server.hold(/GET \/api\/list\?lane=all&unread=0&at=6&limit=1&/)
      const p = list.rerender()
      await tick()
      await tick()
      const row = $row(6)
      expect(row.classList.contains("srr-row-skeleton")).toBe(true)
      expect(row.querySelector(".srr-row-title")!.textContent).toBe("")
      held.release()
      await p
      expect(row.classList.contains("srr-row-skeleton")).toBe(false)
      expect(row.querySelector(".srr-row-title")!.textContent).toBe("title 6")
      expect(row.dataset.feed).toBe("1")
      expect(row.classList.contains("srr-row-unread")).toBe(false) // the card's effective flag: read
   })

   it("a ★ Saved card lookup that failed is asked again on the next refresh", async () => {
      // srr never left a skeleton for good. The listRows effect runs refresh() on
      // every state, page and mark, so a lookup that failed is retried there.
      seed(8, { saved: (id) => (id < 5 ? id + 1 : null) })
      await open(["~saved"])
      await list.render()
      nav.toggleSaved(6) // saved on this device after the view opened: no card anywhere
      server.failNext(/limit=1/, { status: 500, body: '{"error":"internal"}' })
      await list.rerender()
      expect($row(6).classList.contains("srr-row-skeleton")).toBe(true) // its lookup failed
      list.refresh()
      await vi.waitFor(() => expect($row(6).classList.contains("srr-row-skeleton")).toBe(false))
      expect($row(6).querySelector(".srr-row-title")!.textContent).toBe("title 6")
   })

   it("a user scroll gesture before the land-once commit keeps the user's position", async () => {
      seed(10)
      await open([], { cursor: 5 }) // mid-lane + anchorNow=false → the deferred land-once
      const scrollSpy = window.scrollTo as unknown as ReturnType<typeof vi.fn>
      await list.render()
      const afterPaint = scrollSpy.mock.calls.length // the top-of-list hold during load
      document.dispatchEvent(new Event("wheel")) // the user takes over scrolling
      await drainFrames()
      // No centring scroll from the commit — the user wins.
      expect(scrollSpy.mock.calls.length).toBe(afterPaint)
      expect(container.classList.contains("srr-list-anchoring")).toBe(false) // it still committed
   })

   it.each([
      ["wheel", () => new WheelEvent("wheel", { bubbles: true, cancelable: true, deltaX: 40 })],
      ["touchstart", () => new Event("touchstart", { bubbles: true, cancelable: true })],
      ["keydown", () => new KeyboardEvent("keydown", { bubbles: true, cancelable: true, key: "ArrowDown" })],
   ])("a %s an owner already claimed is not the user's scroll (D146)", async (type, make) => {
      // An owner below the document — the lane capsule's horizontal wheel
      // burst, the lane sheet's page guard — claims an event
      // with preventDefault, and it scrolls nothing: the land-once commit
      // still lands. Unclaimed, the same event is the user's, and keeps the
      // user's position.
      seed(10)
      await open([], { cursor: 5 })
      const owner = document.body.appendChild(document.createElement("div"))
      let claim = true
      owner.addEventListener(type, (e) => {
         if (claim) e.preventDefault()
      })
      const scrollSpy = window.scrollTo as unknown as ReturnType<typeof vi.fn>
      await list.render()
      let afterPaint = scrollSpy.mock.calls.length
      expect(owner.dispatchEvent(make())).toBe(false) // claimed
      await drainFrames()
      expect(scrollSpy.mock.calls.length).toBeGreaterThan(afterPaint)

      claim = false
      await list.render()
      afterPaint = scrollSpy.mock.calls.length
      expect(owner.dispatchEvent(make())).toBe(true)
      await drainFrames()
      expect(scrollSpy.mock.calls.length).toBe(afterPaint)
   })

   it("suppresses the deferred land-once scroll once the reader is showing over the list", async () => {
      // A fresh mid-anchor render arms land-once: it holds at the top during load,
      // then commits a centered scroll after layout settles (a deferred rAF loop
      // gated on document.fonts.ready). The list and the reader SHARE the window
      // scroll, so if a row is opened (app.ts showReader → el.listView.hidden) before
      // that deferred commit fires, the commit would yank the now-showing article
      // view off its top. Take deterministic control of the rAF queue so we can
      // open the reader between the arm and the commit (jsdom's real rAF is
      // timer-based).
      seed(10)
      await open([], { cursor: 5 })
      const scrollSpy = window.scrollTo as unknown as ReturnType<typeof vi.fn>
      try {
         // Control: with the list the visible surface, the land-once DOES scroll.
         await list.render()
         const beforeVisible = scrollSpy.mock.calls.length
         await drainFrames()
         expect(scrollSpy.mock.calls.length).toBeGreaterThan(beforeVisible)

         // Regression: re-arm, then open the reader (hide the list) before the commit.
         await list.render()
         const beforeHidden = scrollSpy.mock.calls.length
         container.hidden = true // el.listView.hidden — the reader owns the window now
         await drainFrames()
         expect(scrollSpy.mock.calls.length).toBe(beforeHidden)
      } finally {
         container.hidden = false
      }
   })

   it("an immediate anchor follows its row as the rows above it settle to their real heights", async () => {
      // The immediate anchor (returning from the reader, and a split view's cold
      // build beside a deep-linked article) centres its row at mount. With
      // content-visibility:auto, an off-screen row reports the size the browser
      // last REMEMBERED until the next frame, so that centring can be measured on
      // rows that turn out hundreds of pixels taller a frame later — the deep-linked
      // row then sat off the bottom of the split pane. The settle loop must follow
      // the row until its position holds. Rows here "grow" after the first frame:
      // the seed measures at 100px at mount and at 1200px from then on.
      seed(10)
      await open([], { cursor: 5 }) // mid-lane + anchorNow → the immediate path
      let ran = 0 // frames run so far
      const drainCounted = async (): Promise<void> => {
         for (let i = 0; i < 6; i++) await Promise.resolve()
         while (frames.length) {
            ran++
            frames.shift()!(0)
         }
      }
      const real = HTMLElement.prototype.getBoundingClientRect
      HTMLElement.prototype.getBoundingClientRect = function (this: HTMLElement) {
         if (this.dataset.chron !== "5") return real.call(this)
         return ran ? rect(1200, 1250) : rect(100, 150)
      }
      const scrollSpy = window.scrollTo as unknown as ReturnType<typeof vi.fn>
      try {
         await list.render(true)
         // At mount it centred on the stale measurement (clamped to the top).
         expect(scrollSpy).toHaveBeenLastCalledWith(0, 0)
         await drainCounted()
         // …and followed the row once it settled: 1200 + 50/2 − innerHeight/2.
         expect(scrollSpy).toHaveBeenLastCalledWith(0, 1225 - window.innerHeight / 2)
         // A user scroll during the settle wins over the follow.
         await list.render(true)
         ran = 0
         const n = scrollSpy.mock.calls.length
         document.dispatchEvent(new Event("wheel"))
         await drainCounted()
         expect(scrollSpy.mock.calls.length).toBe(n)
      } finally {
         HTMLElement.prototype.getBoundingClientRect = real
      }
   })

   it("a split pane's cold immediate build stays unpainted until its settle commits", async () => {
      // Reloading a `#pos` link at desktop width builds the pane cold on the
      // immediate path, which scrolls onto still-settling rows and follows the seed
      // frame by frame. Painted, each of those scrolls is a flicker. The pane is
      // veiled until the settle commits, and only in split — the narrow reader
      // return keeps painting.
      seed(10)
      await open([], { cursor: 5 })
      vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] })
      const veiled = (): boolean => container.classList.contains("srr-list-settling")
      await list.render(true) // narrow: never veiled
      expect(veiled()).toBe(false)
      await drainFrames()

      model.split.set(true)
      await list.render(true)
      expect(veiled()).toBe(true) // mounted, positioned, not painted
      await drainFrames()
      expect(veiled()).toBe(false) // settled → shown once, on its row

      // A settle that never commits (here: no frame ever runs) still lifts it.
      await list.render(true)
      expect(veiled()).toBe(true)
      vi.advanceTimersByTime(2000)
      expect(veiled()).toBe(false)
      frames.length = 0
   })

   it("an anchored build is marked anchoring until its settle commits, and only an anchored one", async () => {
      // A filled list is not yet a LANDED one: land-once scrolls a single time
      // after fonts.ready and the settle frames, and the immediate anchor follows
      // its row over those same frames. Anything driving the page in between
      // needs a tell that the scroll is still to come, and the veil is not it
      // (split-immediate only, and lifted by a timeout).
      seed(10)
      await open()
      const anchoring = (): boolean => container.classList.contains("srr-list-anchoring")
      // A seed at the very top of its lane has nothing to land: never marked.
      point(9)
      await list.render()
      expect(anchoring()).toBe(false)
      await drainFrames()

      point(5)
      await list.render() // land-once: painted, scroll still to come
      expect(container.querySelector(".srr-row-skeleton")).toBeNull()
      expect(anchoring()).toBe(true)
      await drainFrames()
      expect(anchoring()).toBe(false) // committed: landed, observer live

      await list.render(true) // the immediate anchor's follow loop
      expect(anchoring()).toBe(true)
      await drainFrames()
      expect(anchoring()).toBe(false)

      // A build superseded mid-settle never commits; the next build owns the mark.
      await list.render()
      expect(anchoring()).toBe(true)
      frames.length = 0
      point(9)
      await list.render()
      expect(anchoring()).toBe(false)
   })

   it("propagates a failed entry page so the app can surface it", async () => {
      seed(3)
      await open()
      server.failNext(/GET \/api\/list/, {
         status: 500,
         body: '{"error":"internal"}',
      })
      await expect(list.render()).rejects.toMatchObject({ status: 500 }) // the transport's ApiError
   })

   // ── Scroll-paging error sink (reportPageError → onError) ─────────────────────
   // setup()'s 4th arg surfaces paging failures from the fire-and-forget
   // IntersectionObserver paths (loadMore/loadNewer hand their promise back to the
   // caller instead). jsdom has no IO, so stub one, capture its callback, and fire a
   // top-sentinel intersection whose page request fails.
   describe("paging errors", () => {
      let ioCb: ((entries: { isIntersecting: boolean; target: Element }[]) => void) | null
      beforeEach(() => {
         ioCb = null
         class FakeIO {
            constructor(cb: (entries: { isIntersecting: boolean; target: Element }[]) => void) {
               ioCb = cb
            }
            observe(): void {}
            unobserve(): void {}
            disconnect(): void {}
         }
         vi.stubGlobal("IntersectionObserver", FakeIO)
      })

      // 250 unread articles: the entry page (at=first_unread, the oldest) holds
      // ids 0..99, so painting up from 50 reaches the window's top edge at 99,
      // and the next batch above needs an after=99 page.
      async function toTheEdge(onErr: (e: unknown) => void): Promise<Element> {
         list.setup(container, (id) => opened.push(id), undefined, onErr)
         seed(250)
         await open([], { cursor: 50 })
         await list.render(true) // mid-lane + anchorNow → observe() runs at once
         await list.loadNewer() // paints 81..99, the last of what the window holds
         expect($ids()[0]).toBe(99)
         return container.querySelector(".srr-list-sentinel")!
      }

      it("surfaces a paging request's failure through onError", async () => {
         const onErr = vi.fn()
         const topSentinel = await toTheEdge(onErr)
         server.failNext(/after=99/, {
            status: 500,
            body: '{"error":"internal"}',
         })
         ioCb!([{ isIntersecting: true, target: topSentinel }])
         await tick()
         await tick()
         expect(onErr).toHaveBeenCalledTimes(1)
         expect(onErr.mock.calls[0][0]).toBeInstanceOf(Error)
      })

      it("a superseded paging error stays silent", async () => {
         const onErr = vi.fn()
         const topSentinel = await toTheEdge(onErr)
         // Hold the page, then fail it: it stays in flight while a fresh render
         // bumps the freshness token out from under it.
         server.failNext(/after=99/, {
            status: 500,
            body: '{"error":"internal"}',
         })
         const held = server.hold(/after=99/)
         ioCb!([{ isIntersecting: true, target: topSentinel }])
         await tick() // fetchNewer dispatched, now awaiting the page
         await list.render() // supersede: a fresh token retires the in-flight page
         held.release() // the now-stale page finally fails
         await tick()
         await tick()
         // reportPageError's my===tok guard drops the superseded failure — no popup.
         expect(onErr).not.toHaveBeenCalled()
      })

      // A search's list pages carry the query's signal (D88). A lane change that
      // rebuilds no list (it is unmounted behind the reader, say) aborts the page
      // in flight while the list's token is still current, so the abort reaches
      // onError; app's showError opens the popup for anything nav.isStaleLanding
      // does not drop, and an abort is the caller's own decision, never an error.
      it("a search page the lane change aborted reaches no popup (D88)", async () => {
         const shown: unknown[] = []
         const onErr = vi.fn((e: unknown) => {
            if (!nav.isStaleLanding(e)) shown.push(e) // app.ts showError's one filter
         })
         list.setup(container, (id) => opened.push(id), undefined, onErr)
         seed(150, { title: (id) => "match " + id })
         await open(["q:match"])
         await list.render() // the newest match on top: observe() runs at once
         const bottom = container.querySelectorAll<HTMLElement>(".srr-list-sentinel")[1]
         bottom.getClientRects = () => [rect(10, 20)] as unknown as DOMRectList // on screen: pump pages
         bottom.getBoundingClientRect = () => rect(10, 20)
         const held = server.hold(/lane=search.*before=/)
         ioCb!([{ isIntersecting: true, target: bottom }])
         await vi.waitFor(() =>
            expect(apiCalls().filter((c) => c.includes("lane=search") && c.includes("before=50"))).toHaveLength(1),
         )
         nav.applyFilter([]) // leaving search aborts the query's pages; the list is not rebuilt
         held.release()
         await vi.waitFor(() => expect(onErr).toHaveBeenCalledTimes(1))
         expect(shown).toEqual([])
      })
   })

   it("a search renders the response's matches newest first, selects the newest, and ends LATEST and OLDEST", async () => {
      // The fake orders matches newest first, as the server does (D87); the
      // display order is the server's order (D31).
      server.feed(1)
      server.commit([
         { f: 1, w: 1, t: "alpha one" },
         { f: 1, w: 2, t: "zzz" },
         { f: 1, w: 5, t: "alpha five" },
         { f: 1, w: 9, t: "alpha nine" },
      ])
      await open(["q:alpha"])
      await list.render()
      expect($rows().map((r) => r.querySelector(".srr-row-title")!.textContent)).toEqual([
         "alpha nine",
         "alpha five",
         "alpha one",
      ])
      expect($current()).toEqual([3]) // the newest match is the cursor (its id is 3)
      expect(nav.currentChron()).toBe(3)
      // A search pages like a lane (D88): the top is the newest match, the
      // bottom the oldest.
      expect($top()!.textContent).toBe("LATEST")
      expect($end()!.textContent).toBe("OLDEST")
   })

   it("steps the keyboard cursor across a day boundary, skipping the divider", async () => {
      seed(6)
      await open([], { cursor: 3 }) // start on 3 (a D1 row); 4 is D2, across a divider
      await list.render()
      expect(await list.moveSelection("newer")).toBe(4)
   })

   it("a row's read weight is its card's effective flag", async () => {
      seed(5, { read: (id) => id <= 2 }) // 0,1,2 read · 3,4 unread
      await open()
      await list.render()
      expect($unread()).toEqual([4, 3])
   })

   it("opens an article (and intercepts the row click) on tap", async () => {
      seed(4)
      await open()
      await list.render()
      const ev = new MouseEvent("click", { bubbles: true, cancelable: true })
      $row(2).dispatchEvent(ev)
      expect(opened).toEqual([2])
      expect(ev.defaultPrevented).toBe(true)
   })

   // Everything read and Show-read on: the view lands on its newest card (no
   // unread to start from), which is the top of the lane — the list opens there.
   it("pages older batches on loadMore from what the window holds, then exhausts", async () => {
      seed(65, { read: () => true }) // BATCH=30 → 30, 60, 65
      await open()
      await list.render()
      expect($rows().length).toBe(30)
      expect($ids()[0]).toBe(64)
      await list.loadMore()
      expect($rows().length).toBe(60)
      await list.loadMore()
      expect($rows().length).toBe(65)
      expect($ids()[64]).toBe(0)
      // Exhausted: further loads are no-ops.
      await list.loadMore()
      expect($rows().length).toBe(65)
      // All 65 were in the entry page: painting them cost no further request.
      expect(apiCalls().filter((c) => c.startsWith("GET /api/list"))).toHaveLength(1)
   })

   it("pages the window past what it holds with one before= page, then paints from it", async () => {
      // 250 read articles: the entry page (at=first_unread → newest) holds
      // 249..150 and says more lie below. Painting reaches 150 without a
      // request; the next batch needs before=150, which brings 149..50.
      seed(250, { read: () => true })
      await open()
      await list.render()
      for (let i = 0; i < 3; i++) await list.loadMore()
      expect($ids()[$ids().length - 1]).toBe(150)
      expect(apiCalls().filter((c) => c.includes("before="))).toEqual([])
      await list.loadMore()
      expect($ids()[$ids().length - 1]).toBe(120)
      expect(apiCalls().filter((c) => c.includes("before="))).toEqual([
         `GET /api/list?lane=all&unread=0&before=150&i=${server.instance}`,
      ])
      // The page brought 100 cards; the next three batches come from them alone.
      await list.loadMore()
      await list.loadMore()
      await list.loadMore()
      expect($ids()[$ids().length - 1]).toBe(50)
      expect(apiCalls().filter((c) => c.includes("before="))).toHaveLength(1)
   })

   it("a page that brings nothing past the edge is not the end: the next batch asks again", async () => {
      // A page answered before a newer one (design 5b-b) can prove nothing new;
      // the list must not take it for the lane's end and cap the rows.
      seed(250, { read: () => true })
      await open()
      await list.render()
      for (let i = 0; i < 3; i++) await list.loadMore() // painted down to 150, the window's edge
      server.failNext(/before=150/, {
         status: 200,
         body: JSON.stringify({ gen: server.gen, rgen: server.rgen, cards: [], more_older: true, more_newer: true }),
      })
      await list.loadMore()
      expect($ids()[$ids().length - 1]).toBe(150)
      expect($end()).toBeNull() // no OLDEST: the edge is still open
      await list.loadMore() // asks again, and this page brings 149..
      expect($ids()[$ids().length - 1]).toBe(120)
   })

   it("a row trimmed off the top comes back from the window, never from the server", async () => {
      seed(250, { read: () => true })
      await open()
      await list.render() // 249..220
      for (let i = 0; i < 4; i++) await list.loadMore() // 130 rows: past the 90-row jsdom budget
      const top = $ids()[0]
      expect(top).toBeLessThan(249) // the DOM window recycled its far end
      expect($top()).toBeNull() // and a trimmed edge is re-pageable, not an end
      const calls = apiCalls().length
      await list.loadNewer()
      expect($ids()[0]).toBeGreaterThan(top) // re-materialized above…
      expect(apiCalls().length).toBe(calls) // …from resident cards
   })

   // A trim's compensation and a prepend's keep the viewport still: no jump, so
   // the controls' baseline is rebased and never reset — a long list scrolled
   // down stays compact across its page-ins (D97 follow-up). Laid out: each of
   // the rows host's children 80px tall, the list scrolled to 5000.
   it("a trim's compensation, and a prepend's, rebase the controls' baseline and never reset it", async () => {
      const scroll = { reset: vi.fn(), rebase: vi.fn() }
      list.setup(container, (id) => opened.push(id), scroll)
      seed(250, { read: () => true })
      await open()
      await list.render() // 249..220
      await drainFrames()
      const host = $rows()[0].parentElement!
      let y = 5000
      list.setScroller({
         y: () => y,
         to: (v) => void (y = Math.max(0, v)),
         smoothTo: (v) => void (y = Math.max(0, v)),
         viewportH: () => 800,
         absTop: (t) => t + y,
         extent: () => host.children.length * 80,
         root: () => null,
      })
      const real = HTMLElement.prototype.getBoundingClientRect
      HTMLElement.prototype.getBoundingClientRect = function (this: HTMLElement) {
         if (this.parentElement !== host) return real.call(this)
         const top = [...host.children].indexOf(this) * 80 - y
         return rect(top, top + 80)
      }
      try {
         scroll.reset.mockClear()
         for (let i = 0; i < 4; i++) await list.loadMore() // 130 rows: past the 90-row jsdom budget
         const top = $ids()[0]
         expect(top).toBeLessThan(249) // trimmed off the top, compensated
         expect(scroll.rebase).toHaveBeenCalled()
         const rebased = scroll.rebase.mock.calls.length
         await list.loadNewer()
         expect($ids()[0]).toBeGreaterThan(top) // prepended above, compensated
         expect(scroll.rebase.mock.calls.length).toBeGreaterThan(rebased)
         expect(scroll.reset).not.toHaveBeenCalled()
      } finally {
         HTMLElement.prototype.getBoundingClientRect = real
      }
   })

   // D147: every scroll the list writes is followed at once by one
   // of the controls' two resyncs, a rebase or a jump's reset. A write with
   // neither is read by the gesture layer as the user scrolling down, and on a
   // phone it shrinks the controls with no user scroll at all. The log
   // interleaves the scroller's writes with the resyncs; a stray is a write the
   // next entry does not resync. The scroller's position stays at 0 (as
   // jsdom's window does), so a measured target holds still between frames.
   function logScrolls(): { writes: () => string[]; strays: () => string[] } {
      const log: string[] = []
      list.setup(container, (id) => opened.push(id), {
         reset: () => void log.push("reset"),
         rebase: () => void log.push("rebase"),
      })
      const to = (v: number): void => void log.push(`to ${v}`)
      list.setScroller({
         y: () => 0,
         to,
         smoothTo: to,
         viewportH: () => 800,
         absTop: (t) => t,
         extent: () => 100_000,
         root: () => null,
      })
      const isWrite = (e: string): boolean => e.startsWith("to ")
      return {
         writes: () => log.filter(isWrite),
         strays: () => log.filter((e, i) => isWrite(e) && log[i + 1] !== "rebase" && log[i + 1] !== "reset"),
      }
   }

   it("the settle loop's follow resyncs the controls (D147)", async () => {
      // The immediate anchor follows its row as the rows above it settle: here
      // the seed measures at 100px at mount and at 1200px from the first frame.
      seed(10)
      await open([], { cursor: 5 }) // mid-lane + anchorNow → the immediate path
      const { writes, strays } = logScrolls()
      let ran = 0
      const real = HTMLElement.prototype.getBoundingClientRect
      HTMLElement.prototype.getBoundingClientRect = function (this: HTMLElement) {
         if (this.dataset.chron !== "5") return real.call(this)
         return ran ? rect(1200, 1250) : rect(100, 150)
      }
      try {
         await list.render(true)
         for (let i = 0; i < 6; i++) await Promise.resolve()
         while (frames.length) {
            ran++
            frames.shift()!(0)
         }
         // The mount's centring (clamped to the top), then the follow: 1225 − 800/2.
         expect(writes()).toEqual(["to 0", "to 825"])
         expect(strays()).toEqual([])
      } finally {
         HTMLElement.prototype.getBoundingClientRect = real
      }
   })

   it("a skeleton fill's re-assert of the anchor resyncs the controls (D147)", async () => {
      // An immediate anchor over ★ Saved rows born skeletons: once their cards
      // arrive the heights change, and the anchor is re-asserted.
      seed(9, { saved: (id) => (id < 5 ? id + 1 : null) })
      await open(["~saved"])
      await list.render()
      nav.toggleSaved(6)
      nav.toggleSaved(7) // 7 sits above 6: the seed is mid-lane
      point(6) // the reader's article, with no card anywhere yet
      const { writes, strays } = logScrolls()
      await list.render(true) // the fill is awaited; no settle frame has run
      expect($row(6).classList.contains("srr-row-skeleton")).toBe(false)
      expect(writes()).toHaveLength(2) // the mount's centring, then the fill's re-assert
      expect(strays()).toEqual([])
   })

   it("without animation frames the settle's one re-assert resyncs the controls too (D147)", async () => {
      vi.stubGlobal("requestAnimationFrame", undefined)
      seed(10)
      await open([], { cursor: 5 })
      const { writes, strays } = logScrolls()
      await list.render(true)
      expect(writes()).toHaveLength(2) // the mount's centring, then the settle's re-assert
      expect(strays()).toEqual([])
   })

   it("caps the oldest end with the end-of-wire terminus once exhausted, not before", async () => {
      seed(65, { read: () => true })
      await open()
      await list.render()
      expect($end()).toBeNull() // first batch painted, more below
      await list.loadMore()
      expect($end()).toBeNull()
      await list.loadMore() // reaches id 0 → the window says the lane ends here
      expect($end()).not.toBeNull()
      expect($end()!.querySelector(".srr-wire-end-rule")!.textContent).toBe("OLDEST")
      // Idempotent — a further no-op load doesn't add a second.
      await list.loadMore()
      expect(container.querySelectorAll(".srr-wire-end").length).toBe(1)
   })

   it("shows the terminus at render when the whole view fits one batch", async () => {
      seed(4)
      await open()
      await list.render()
      expect($end()).not.toBeNull()
   })

   it("caps the newest end with the LATEST terminus once exhausted upward, not before", async () => {
      seed(65)
      await open([], { cursor: 2 }) // mid-lane: newer articles exist above
      await list.render()
      expect($top()).toBeNull() // the batch above isn't the lane's top yet
      await list.loadNewer()
      expect($top()).toBeNull()
      await list.loadNewer() // pages up to 64 → the top of the lane
      expect($top()).not.toBeNull()
      expect($top()!.querySelector(".srr-wire-end-rule")!.textContent).toBe("LATEST")
      // Idempotent — a further no-op load doesn't add a second.
      await list.loadNewer()
      expect(container.querySelectorAll(".srr-wire-top").length).toBe(1)
   })

   it("shows the LATEST terminus at render when opened at the newest", async () => {
      seed(4, { read: () => true }) // nothing unread → the view lands on its newest
      await open()
      await list.render()
      expect($top()).not.toBeNull()
   })

   it("only includes the lane's articles", async () => {
      seed(6, { feed: (id) => (id % 2 === 0 ? 1 : 2) }) // even=feed1, odd=feed2
      await open(["1"])
      await list.render()
      expect($ids()).toEqual([4, 2, 0])
   })

   it("shows an empty state for an empty store", async () => {
      server.feed(1)
      await open()
      await list.render()
      expect(container.querySelector(".srr-list-empty")).not.toBeNull()
      expect($rows().length).toBe(0)
   })

   it("names the lane's feed (not its raw id) when the lane holds nothing", async () => {
      seed(4)
      server.feed(99) // a known feed with no articles: its lane stays scoped to it
      await open(["99"])
      await list.render()
      const empty = container.querySelector(".srr-list-empty")!
      expect(empty.querySelector(".srr-empty-em")!.textContent).toBe("Feed 99")
      expect(empty.querySelector(".srr-empty-msg")!.textContent).toBe("Nothing in Feed 99 yet.")
   })

   // RDR8 — term highlighting. The match runs through search.ts's own fold (the
   // real module: a highlight computed on a different fold than the match would
   // disagree with the row it is drawn on), and the marks are built as elements,
   // never from an HTML string — a title is untrusted feed content.
   describe("search term highlighting (<mark>)", () => {
      const titleEl = () => $rows()[0].querySelector(".srr-row-title")!
      const marks = () => [...titleEl().querySelectorAll("mark")].map((m) => m.textContent)

      async function renderTitle(title: string, query: string) {
         server.feed(1)
         server.commit([{ f: 1, w: 0, t: title }])
         await open(["q:" + query])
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
         // The match was on the folded title ("cafe cerrado"); the mark has to
         // land on the accented source text, not on folded offsets.
         await renderTitle("Café Cerrado", "cafe")
         expect(marks()).toEqual(["Café"])
         expect(titleEl().textContent).toBe("Café Cerrado")
      })

      it("does not mark anything outside search mode", async () => {
         seed(1, { title: () => "Climate talks" })
         await open()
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

      it("marks a word start only: an occurrence inside a word takes no mark", async () => {
         await renderTitle("Unclimatic climate", "climat")
         expect(marks()).toEqual(["climat"])
         expect(titleEl().textContent).toBe("Unclimatic climate")
      })
   })

   it("search mode shows a 'no matching articles' state when the query has no matches", async () => {
      seed(4)
      await open(["q:zzz"])
      await list.render()
      const empty = container.querySelector(".srr-list-empty")
      expect(empty).not.toBeNull()
      // Names the query and offers recovery, instead of a vague "no matches".
      expect(empty!.textContent).toContain("No titles match")
      expect(empty!.querySelector(".srr-empty-em")!.textContent).toBe("“zzz”")
   })

   it("shows the search prompt when the query is empty", async () => {
      // An empty search term is the invitational prompt, distinct from the "No
      // titles match" state above (a non-empty query with no matches).
      seed(4)
      await open(["q:"])
      await list.render()
      const empty = container.querySelector(".srr-list-empty")
      expect(empty).not.toBeNull()
      expect(empty!.querySelector(".srr-empty-eyebrow")!.textContent).toBe("Search")
      expect(empty!.querySelector(".srr-empty-msg")!.textContent).toBe("Find any article by its title.")
      expect(apiCalls().filter((c) => c.includes("lane=search"))).toEqual([]) // nothing to ask
   })

   // RDR8 — a scoped query only ever looked inside one lane, so "no match" has to
   // say so; the pinned bar shows the words but never the scope.
   it("names the scope in both search empty states", async () => {
      seed(4)
      server.feed(1, { tag: "tech" })
      await open(["q:zzz", "tech"])
      await list.render()
      let empty = container.querySelector(".srr-list-empty")!
      expect(empty.textContent).toContain("No titles match")
      expect([...empty.querySelectorAll(".srr-empty-em")].map((e) => e.textContent)).toEqual(["“zzz”", "tech"])

      nav.applyFilter(["q:", "tech"]) // the invitational prompt, still scoped
      await list.render()
      empty = container.querySelector(".srr-list-empty")!
      expect(empty.querySelector(".srr-empty-msg")!.textContent).toBe("Find an article in tech by its title.")
   })

   it("shows an 'all caught up' state when an unread-only view comes back empty", async () => {
      seed(4)
      server.feed(99) // a known feed with nothing in it
      await open(["99"], { unread: true })
      await list.render()
      const empty = container.querySelector(".srr-list-empty")
      expect(empty).not.toBeNull()
      // The reward state gets the accent checkmark the cold/absent states don't,
      // plus the shared "All caught up" eyebrow.
      expect(empty!.querySelector(".srr-caughtup-check")).not.toBeNull()
      expect(empty!.querySelector(".srr-empty-eyebrow")!.textContent).toBe("All caught up")
   })

   it("names the lane's feed (not its raw id) in the caught-up message", async () => {
      seed(4, { read: () => true }) // feed 1 holds articles, every one read
      await open(["1"], { unread: true })
      await list.render()
      const empty = container.querySelector(".srr-list-empty")!
      // The emphasized name is the feed's title (filterLabel resolves the id), not "1".
      expect(empty.querySelector(".srr-empty-em")!.textContent).toBe("Feed 1")
      expect(empty.querySelector(".srr-empty-msg")!.textContent).toBe("Nothing unread in Feed 1.")
   })

   it("a w: lane with no unread hits reads caught up, like every ordered lane (RDR-22)", async () => {
      server.rule("hot")
      seed(4, { hits: () => ["hot"], read: () => true })
      await open(["w:hot"], { unread: true })
      await list.render()
      const empty = container.querySelector(".srr-list-empty")!
      expect(empty.querySelector(".srr-caughtup-check")).not.toBeNull()
      expect(empty.querySelector(".srr-empty-eyebrow")!.textContent).toBe("All caught up")
      expect(empty.querySelector(".srr-empty-msg")!.textContent).toBe("Nothing unread in hot.")
   })

   it("refresh greys a row read elsewhere and keeps it: the unread-only view is frozen (spec §5.2)", async () => {
      seed(4)
      await open([], { unread: true })
      await list.render()
      expect($unread()).toEqual([3, 2, 1, 0])
      nav.markRead(2, true) // e.g. read in the reader
      list.refresh()
      expect($ids()).toEqual([3, 2, 1, 0]) // still there…
      expect($unread()).toEqual([3, 1, 0]) // …and greyed
   })

   it("rerender repaints the rows even when the membership key is unchanged", async () => {
      seed(3)
      await open()
      await list.render()
      const before = $rows()[0]
      await list.rerender()
      expect($ids()).toEqual([2, 1, 0])
      expect($rows()[0]).not.toBe(before) // new nodes, from the same view's cards
   })

   it("show() re-anchors (no rebuild, no request) when the reader's article is a rendered row", async () => {
      seed(3)
      await open()
      await list.render()
      const before = $rows()[0]
      const calls = apiCalls().length
      point(1) // the reader sat on a row that's already in the window
      await list.show() // same membership + row present → reuse path
      expect($rows()[0]).toBe(before)
      expect(apiCalls().length).toBe(calls)
   })

   describe("followCursor", () => {
      it("re-derives the highlight and scrolls the cursor row when it is rendered", async () => {
         seed(4)
         await open()
         await list.render()
         point(3) // point the reader cursor at a rendered row
         list.followCursor()
         expect($current()).toEqual([3])
      })

      it("is inert with no current article", async () => {
         // A fresh module graph: no cursor, nothing built.
         expect(() => list.followCursor()).not.toThrow()
      })

      // …inert, but only while the window still fits the lane. A lane change
      // that leaves no cursor (an empty lane lands nowhere) is still a lane
      // change, and under split the pane is on screen.
      it("rebuilds for a new lane even with no cursor to follow", async () => {
         seed(4)
         await open()
         await list.render()
         const before = $rows()[0]
         nav.select(-1, -1) // no cursor
         list.invalidate() // …and the window no longer fits the lane
         await list.followCursor()
         expect($rows()[0]).not.toBe(before)
      })

      // The FAST path has to be observably fast: a rebuild replaces the row
      // elements, so identity is the discriminator.
      it("re-uses the built rows rather than rebuilding them", async () => {
         seed(4)
         await open()
         await list.render()
         const before = $rows()[0]
         point(Number(before.dataset.chron))
         list.followCursor()
         expect($rows()[0]).toBe(before)
      })

      // …and the freshness gate is load-bearing: an invalidate() (a breakpoint
      // crossing) means the window on screen was built for a layout that no
      // longer applies, so the cursor must REBUILD it.
      it("rebuilds instead of scrolling when the window was invalidated", async () => {
         seed(4)
         await open()
         await list.render()
         const before = $rows()[0]
         point(Number(before.dataset.chron))
         list.invalidate()
         await list.followCursor()
         expect($rows()[0]).not.toBe(before)
      })

      it("joins a rebuild already in flight for the same cursor instead of starting a second", async () => {
         seed(4)
         await open([], { cursor: 2 })
         await list.render()
         const build = list.rerender() // the listSurface effect's rebuild…
         expect(list.followCursor()).toBeNull() // …and, in the same flush, listRows' follow
         await build
      })
   })

   // The listSurface effect's entry point. A built window is FOR one view: the
   // instance, the lane tokens, Show-read and the lane-entry epoch (design §7.2).
   describe("reconcile", () => {
      it("does nothing before the first build", () => {
         expect(list.reconcile(true)).toBeNull()
      })

      it("does nothing while the built window still matches its membership", async () => {
         seed(3)
         await open()
         await list.render()
         expect(list.reconcile(true)).toBeNull()
      })

      it("rebuilds a mounted list whose unread-only mode flipped, under the new filter", async () => {
         seed(3, { read: (id) => id === 1 })
         await open()
         await list.render()
         expect($ids()).toEqual([2, 1, 0])
         nav.setUnreadOnly(true)
         const build = list.reconcile(true)
         expect(build).not.toBeNull()
         await build
         expect($ids()).toEqual([2, 0]) // the read article is not in the unread-only view
         expect(list.reconcile(true)).toBeNull() // current again
      })

      it("rebuilds when the instance changed (a restore: ids name other articles now)", async () => {
         seed(3)
         await open()
         await list.render()
         server.reimport()
         server.instance = `inst-${++seq}` // still this case's own (see beforeEach)
         await refreshVia(data)
         const build = list.reconcile(true)
         expect(build).not.toBeNull()
         await build
         expect($ids()).toEqual([2, 1, 0])
         expect(apiCalls().filter((c) => c.startsWith("GET /api/list"))).toHaveLength(1) // asked under the new instance
         expect(list.reconcile(true)).toBeNull()
      })

      it("rebuilds when the lane is entered again (a new lane epoch), but not for a mark", async () => {
         seed(3)
         await open()
         await list.render()
         nav.markRead(1, true) // marks never reload the view (spec §5.2)
         expect(list.reconcile(true)).toBeNull()
         model.laneEpoch.update((n) => n + 1) // explicit entry: nav's next view
         const again = list.reconcile(true)
         expect(again).not.toBeNull()
         await again // never leave a rebuild running into the next case
      })

      it("invalidates a hidden list instead of rebuilding it", async () => {
         seed(3)
         await open()
         await list.render()
         model.laneEpoch.update((n) => n + 1)
         expect(list.reconcile(false)).toBeNull()
         // Invalidated: nothing is built, so even a mounted reconcile waits for show().
         expect(list.reconcile(true)).toBeNull()
      })
   })

   it("anchors at the current position: later rows above, earlier below", async () => {
      seed(10)
      await open([], { cursor: 5 }) // the reader's article
      await list.render()
      expect($ids()).toEqual([9, 8, 7, 6, 5, 4, 3, 2, 1, 0])
   })

   it("highlights the reader's current article row, moving it as you read", async () => {
      seed(10)
      await open([], { cursor: 5 })
      await list.render()
      expect($current()).toEqual([5]) // exactly the reader's row is highlighted
      // Reading another article moves the highlight on the next refresh (return path).
      point(7)
      list.refresh()
      expect($current()).toEqual([7])
   })

   it("selects the view's landing — the lane's oldest unread — as the current row", async () => {
      // No live reader article; the view lands on its oldest unread card (3).
      // Building makes that article the selection, so the list highlights the
      // same article the reader would open.
      seed(10, { feed: (id) => id, read: (id) => id < 3 })
      await open()
      await list.render()
      expect($current()).toEqual([3])
      expect(nav.currentChron()).toBe(3)
      expect(model.cursor().feedId).toBe(3) // the feed came from the card
   })

   // …but under split that same seeding would STEAL the cursor: model.cursor is
   // one cursor for two surfaces, and the reader pane is on screen holding an
   // article of its own. A Show-read flip or a search keystroke rebuilds the
   // list underneath it, and re-seeding there left the pane highlighting one
   // article while the reader showed another.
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
      })

      it("leaves the cursor on the open article when the rebuild anchors elsewhere", async () => {
         seed(10, { feed: (id) => (id < 5 ? 1 : 2), read: (id) => id < 3 })
         readerLive = true // an article is mounted in the pane…
         await open(["1"], { cursor: 7 }) // …from another lane; this view lands on 3
         await list.render()
         expect(nav.currentChron()).toBe(7)
         expect($current()).toEqual([])
      })

      it("still seeds when the pane is resting (nothing open)", async () => {
         seed(10, { read: (id) => id < 3 })
         await open()
         await list.render()
         expect(nav.currentChron()).toBe(3)
      })

      it("re-seeds beside a RESTING pane even though the cursor is already set", async () => {
         // The list's own anchor seed sets the cursor at boot, so "cursor >= 0"
         // says nothing about the reader. The owner — not the cursor's value —
         // decides.
         seed(10, { feed: (id) => (id < 5 ? 1 : 2), read: (id) => id < 3 })
         readerLive = false // the pane is resting; the LIST set the cursor, at boot
         await open(["1"], { cursor: 7 })
         await list.render()
         expect(nav.currentChron()).toBe(3)
         expect($current()).toEqual([3])
      })

      it("leaves the cursor alone on a search rebuild too (the query is typed while reading)", async () => {
         seed(10)
         readerLive = true
         await open(["q:title"], { cursor: 7 })
         await list.render()
         expect(nav.currentChron()).toBe(7)
      })
   })

   it("does not move the cursor when the anchor is already the current article (reader return)", async () => {
      seed(10)
      await open([], { cursor: 5 })
      const writes: number[] = []
      const { onChange } = await import("./signals")
      onChange(
         () => model.cursor(),
         (c) => writes.push(c.chron),
      )
      await list.render()
      expect(writes).toEqual([]) // no redundant cursor move
   })

   it("claims the landing at the top of the lane too: every view lands on an article (design §6.4)", async () => {
      // srr left a newest-default view unselected; drr has no newest default —
      // a lane with nothing unread lands on its newest card, and that is the row
      // the reader would open.
      seed(10, { read: () => true })
      await open()
      await list.render()
      expect($current()).toEqual([9])
      expect(nav.currentChron()).toBe(9)
   })

   it("anchors at the oldest unread with the later rows above it", async () => {
      seed(10)
      await open()
      await list.render()
      // Oldest at the bottom; every later article sits above it (scroll up to advance).
      expect($ids()).toEqual([9, 8, 7, 6, 5, 4, 3, 2, 1, 0])
      expect($current()).toEqual([0])
      expect(window.scrollTo).toHaveBeenCalled()
   })

   it("pages later batches above on loadNewer (prepend), then exhausts at the top", async () => {
      seed(100)
      await open([], { cursor: 50 })
      await list.render()
      // One batch each side of the anchor: later [80..51] above, [50..21] below.
      expect($ids()[0]).toBe(80)
      expect($ids()[$rows().length - 1]).toBe(21)
      await list.loadNewer()
      expect($ids()[0]).toBe(99) // painted up to the newest, prepended above
      await list.loadNewer() // exhausted upward: no-op
      expect($ids()[0]).toBe(99)
      // Older paging downward still works from the same window.
      await list.loadMore()
      expect($ids()[$rows().length - 1]).toBe(0)
   })

   it("pins every row's intrinsic size so scrolling up doesn't jump", async () => {
      // Rows are content-visibility:auto with a placeholder height, so an unpinned
      // row above the viewport would render at the placeholder and correct to its
      // real height only as you scroll into it — and with overflow-anchor:none that
      // resize jumps the viewport. Every insertion path (render + prepend) renders
      // the new rows once to measure, pins the measured height as
      // contain-intrinsic-size, then hands them back to the virtualizer.
      seed(100)
      await open([], { cursor: 50 })
      await list.render() // window top is 80, with a later batch above
      await list.loadNewer() // prepends 99..81 above
      const pinned = (row: HTMLElement): void => {
         expect(row.style.getPropertyValue("content-visibility")).toBe("")
         expect(row.style.getPropertyValue("contain-intrinsic-size")).toMatch(/^auto \d+px$/)
      }
      const prepended = $rows().filter((a) => Number(a.dataset.chron) > 80)
      expect(prepended.length).toBeGreaterThan(0)
      for (const row of prepended) pinned(row)
      pinned($row(80)) // and the rows the render laid
   })

   it("show() rebuilds when the reader's article is outside the rendered rows", async () => {
      seed(100)
      await open([], { cursor: 50 })
      await list.render() // rows [80..21]
      expect($ids()).not.toContain(5)
      const before = $rows()[0]
      point(5) // the reader jumped far below the rendered rows
      await list.show()
      expect($ids()).toContain(5)
      expect($rows()[0]).not.toBe(before) // rebuilt
   })

   const $star = (id: number) => $row(id).querySelector<HTMLElement>(".srr-row-star")!
   const tapStar = (id: number) => $star(id).dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true }))

   it("renders a save star per row; saved rows carry srr-row-saved", async () => {
      seed(3, { saved: (id) => (id === 1 ? 1 : null) })
      await open()
      await list.render()
      expect($rows().every((a) => a.querySelector(".srr-row-star") !== null)).toBe(true)
      const saved = (id: number) => $row(id).classList.contains("srr-row-saved")
      expect(saved(1)).toBe(true)
      expect(saved(0)).toBe(false)
      expect(saved(2)).toBe(false)
      expect($star(1).getAttribute("aria-pressed")).toBe("true")
   })

   it("tapping a row's star toggles saved without opening the reader", async () => {
      seed(3)
      await open()
      await list.render()
      tapStar(2)
      expect(nav.isSaved(2)).toBe(true)
      expect(opened).toEqual([]) // the reader did NOT open
      expect($row(2).classList.contains("srr-row-saved")).toBe(true)
      expect($star(2).getAttribute("aria-pressed")).toBe("true")
   })

   // The per-row read toggle (beside the ★): the mouse's path to "mark unread"
   // on desktop, where the ← swipe is touch-only and `u` needs the keyboard.
   const $readToggle = (id: number) => $row(id).querySelector<HTMLElement>(".srr-row-read")!
   const tapReadToggle = (id: number) =>
      $readToggle(id).dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true }))
   const sentRowReads = () =>
      server.requests
         .filter((r) => r.method === "POST" && r.url === `/api/read?i=${server.instance}`)
         .map((r) => r.body)

   it("renders a read toggle per row, labelled by the act it offers", async () => {
      seed(3, { read: (id) => id === 1 })
      await open()
      await list.render()
      expect($rows().every((a) => a.querySelector(".srr-row-read") !== null)).toBe(true)
      expect($readToggle(1).getAttribute("aria-label")).toBe("Mark unread")
      expect($readToggle(0).getAttribute("aria-label")).toBe("Mark read")
      expect($readToggle(1).getAttribute("role")).toBe("button")
      // The row's edge is a column: the ★ on top, the toggle under it (refresh()
      // and fillRow() read the shape by position).
      const tools = $row(1).lastElementChild!
      expect(tools.classList.contains("srr-row-tools")).toBe(true)
      expect(tools.firstElementChild!.classList.contains("srr-row-star")).toBe(true)
      expect(tools.lastElementChild!.classList.contains("srr-row-read")).toBe(true)
   })

   it("tapping a read row's toggle marks it unread without opening the reader", async () => {
      seed(3, { read: () => true })
      await open()
      await list.render()
      expect($unread()).toEqual([])
      tapReadToggle(1)
      expect(nav.isRead(1)).toBe(false)
      expect(opened).toEqual([])
      expect($unread()).toEqual([1]) // painted at once
      expect($readToggle(1).getAttribute("aria-label")).toBe("Mark read")
      await (await import("./outbox")).flush()
      expect(sentRowReads()).toEqual([{ ids: [1], read: false }])
      expect(server.articles.find((a) => a.id === 1)!.read).toBe(false)
   })

   it("tapping an unread row's toggle marks it read — that article alone", async () => {
      seed(3)
      await open()
      await list.render()
      tapReadToggle(1)
      expect(nav.isRead(1)).toBe(true)
      expect($unread()).toEqual([2, 0])
      expect(opened).toEqual([])
      expect($readToggle(1).getAttribute("aria-label")).toBe("Mark unread")
   })

   it("a mark from elsewhere relabels the row's toggle on refresh", async () => {
      seed(3)
      await open()
      await list.render()
      nav.markRead(2, true) // e.g. read in the reader
      list.refresh()
      expect($readToggle(2).getAttribute("aria-label")).toBe("Mark unread")
   })

   // Right after a lane switch nav holds the new lane's view while the rows
   // are still the old one's (lv): the toggle reads the flag its row was
   // painted from, and repaints from it.
   it("the toggle reads the row's own view, not a lane nav entered since", async () => {
      seed(4, { feed: (id) => (id < 2 ? 1 : 2), read: (id) => id === 1 })
      await open(["1"])
      await list.render()
      expect($unread()).toEqual([0])
      nav.applyFilter(["2"]) // the list rebuilds later; its rows are still feed 1's
      tapReadToggle(1)
      expect($unread()).toEqual([1, 0])
      expect($readToggle(1).getAttribute("aria-label")).toBe("Mark read")
      await (await import("./outbox")).flush()
      expect(sentRowReads()).toEqual([{ ids: [1], read: false }])
   })

   it("the saved view renders only saved articles, in save order (last save on top)", async () => {
      seed(6, { saved: (id) => (id % 2 === 0 ? id + 1 : null) }) // saved 0, then 2, then 4
      await open(["~saved"])
      await list.render()
      expect($ids()).toEqual([4, 2, 0]) // last save (4) on top, the front (0) at the bottom
   })

   it("the saved view is ordered by SAVE time, not by id", async () => {
      seed(6, { saved: (id) => ({ 4: 1, 0: 2, 2: 3 })[id] ?? null }) // saved 4 first, then 0, then 2
      await open(["~saved"])
      await list.render()
      // Last save (2) on top → front of the queue (4, saved first) at the bottom.
      // An id sort would be [4,2,0]; save order is not that.
      expect($ids()).toEqual([2, 0, 4])
   })

   it("saved paging is not cut short by a mid-queue id 0 (save-order exhaustion)", async () => {
      // An article with id 0 can sit MID-queue in save order; the paging below it
      // must reach the earlier-saved (front-ward) rows.
      const order = Array.from({ length: 35 }, (_, i) => 100 + i)
      order[5] = 0 // id 0 saved mid-queue (save-index 5, with 5 saves in front)
      seed(200, {
         saved: (id) => (order.includes(id) ? order.indexOf(id) + 1 : null),
      })
      await open(["~saved"], { cursor: order[34] }) // the reader on the newest save
      await list.render() // the batch below = save-indices 34..5; its bottom is id 0
      expect($ids()[$ids().length - 1]).toBe(0)
      await list.loadMore() // must page the front-ward saves (indices 4..0) past it
      const ids = $ids()
      expect(ids).toContain(order[0])
      expect(ids[ids.length - 1]).toBe(order[0]) // the very front (first save) sits at the bottom
   })

   it("the saved view drops a row when its star is un-saved", async () => {
      seed(6, { saved: (id) => (id % 2 === 0 ? id + 1 : null) })
      await open(["~saved"])
      await list.render()
      tapStar(2)
      expect(nav.isSaved(2)).toBe(false)
      expect($ids()).toEqual([4, 0]) // 2 left the feed
   })

   it("un-saving the bottom row keeps the earlier saves below it pageable", async () => {
      // 40 saves, the cursor on the 36th: the rows below it run down to the
      // 7th save and the six earlier ones are still to page in. Un-saving the
      // bottom row must not leave paging stuck on an article that is no longer a
      // member.
      seed(40, { saved: (id) => id + 1 })
      await open(["~saved"], { cursor: 35 })
      await list.render()
      const bottom = $ids()[$ids().length - 1]
      expect(bottom).toBe(6)
      tapStar(bottom)
      await list.loadMore()
      expect($ids().slice(-6)).toEqual([5, 4, 3, 2, 1, 0])
   })

   it("…and so does un-saving it in the reader (refresh drops the row)", async () => {
      // The common phone path: un-save in the reader, then come back. The
      // listRows effect's refresh() drops the row; paging must continue from the
      // rows that remain.
      seed(40, { saved: (id) => id + 1 })
      await open(["~saved"], { cursor: 35 })
      await list.render()
      const bottom = $ids()[$ids().length - 1]
      expect(bottom).toBe(6)
      nav.toggleSaved(bottom)
      list.refresh()
      expect($ids()).not.toContain(bottom)
      await list.loadMore()
      expect($ids().slice(-6)).toEqual([5, 4, 3, 2, 1, 0])
   })

   it("a ★ Saved page-in is born filled: cards not resident are looked up before the rows are drawn", async () => {
      seed(45, { saved: (id) => (id < 40 ? id + 1 : null) })
      await open(["~saved"], { cursor: 5 }) // rows 35..0
      await list.render()
      for (const id of [40, 41, 42]) nav.toggleSaved(id) // saved here since: no card anywhere
      await list.loadNewer() // 36..42
      expect($ids().slice(0, 7)).toEqual([42, 41, 40, 39, 38, 37, 36])
      expect(container.querySelector(".srr-row-skeleton")).toBeNull()
      expect(apiCalls().filter((c) => c.includes("limit=1"))).toHaveLength(3)
   })

   it("the saved view shows an empty state once the last row is un-saved", async () => {
      seed(3, { saved: (id) => (id === 1 ? 1 : null) })
      await open(["~saved"])
      await list.render()
      expect($ids()).toEqual([1])
      tapStar(1)
      expect($rows().length).toBe(0)
      expect(container.querySelector(".srr-list-empty")).not.toBeNull()
   })

   it("refresh drops rows un-saved elsewhere (e.g. from the reader) in the saved view", async () => {
      seed(6, { saved: (id) => (id % 2 === 0 ? id + 1 : null) })
      await open(["~saved"])
      await list.render()
      expect($ids()).toEqual([4, 2, 0])
      nav.toggleSaved(2) // un-saved in the reader
      list.refresh()
      expect($ids()).toEqual([4, 0])
   })

   // ── Keyboard selection cursor (moveSelection) ──────────────────────────────
   // A/← step to the row below (older), D/→ to the row above (newer) — mirroring
   // the reader's left()/right(). The highlight is .srr-row-current.

   it("moveSelection steps the highlight to the older (down) / newer (up) neighbor", async () => {
      seed(10)
      await open([], { cursor: 5 })
      await list.render()
      expect($current()).toEqual([5])

      expect(await list.moveSelection("older")).toBe(4) // A/← → the row below
      expect($current()).toEqual([4]) // exactly one row highlighted
      expect(nav.currentChron()).toBe(4) // the cursor follows

      expect(await list.moveSelection("newer")).toBe(5) // D/→ → the row above
      expect(await list.moveSelection("newer")).toBe(6)
      expect($current()).toEqual([6])
   })

   it("moveSelection pages the next batch when stepping past the painted edge", async () => {
      seed(35, { read: () => true })
      await open() // the newest (34) and one batch below → rows [34..5]
      await list.render()
      expect($rows().length).toBe(30)
      for (let i = 0; i < 29; i++) await list.moveSelection("older")
      expect($current()).toEqual([5])
      // One more step paints the next batch in and lands on 4.
      expect(await list.moveSelection("older")).toBe(4)
      expect($rows().length).toBe(35)
      expect($current()).toEqual([4])
   })

   it("at the oldest article it bumps the row (down) instead of moving", async () => {
      seed(5)
      await open() // the oldest unread (0) is the landing, at the bottom
      await list.render()
      expect($current()).toEqual([0])
      expect(await list.moveSelection("older")).toBe(-1)
      expect($current()).toEqual([0]) // unchanged
      expect($row(0).classList.contains("srr-row-bump-down")).toBe(true) // boundary cue
   })

   it("at the newest article it bumps the row (up) instead of moving", async () => {
      seed(5)
      await open([], { cursor: 4 }) // newest = current, at the top
      await list.render()
      expect($current()).toEqual([4])
      expect(await list.moveSelection("newer")).toBe(-1)
      expect($current()).toEqual([4])
      expect($row(4).classList.contains("srr-row-bump-up")).toBe(true)
   })

   // No cursor on any row: a live reader under split holding an article of
   // another lane keeps the cursor, so the rebuild claims nothing.
   async function withoutCursor(n: number): Promise<void> {
      model.split.set(true)
      list.setCursorOwner(() => true)
      seed(n, { feed: (id) => (id === n - 1 ? 2 : 1) })
      await open(["1"], { cursor: n - 1 }) // the reader's article is feed 2's
      await list.render()
      expect($current()).toEqual([])
   }

   it("with no cursor yet, the first step establishes the selection on a visible row", async () => {
      await withoutCursor(5) // rows [3,2,1,0], none current
      const landed = await list.moveSelection("newer")
      // The first key drops the cursor (no step); jsdom's zero-rect geometry
      // falls back to the bottom row. Exactly one row is now current.
      expect(landed).toBe(0)
      expect($current()).toEqual([landed])
      expect(nav.currentChron()).toBe(landed)
   })

   it("the first arrow with no cursor selects the topmost visible row", async () => {
      // firstVisibleRow scans real geometry for the topmost row in the viewport; the
      // test above only reaches the jsdom zero-rect fallback (the bottom row). Stub
      // the top row off-screen above so it's skipped and the first in-band row wins.
      await withoutCursor(5)
      $row(3).getBoundingClientRect = () => rect(-100, -50) // scrolled off the top
      $row(2).getBoundingClientRect = () => rect(10, 60) // first row reaching into the viewport
      const landed = await list.moveSelection("newer")
      expect(landed).toBe(2) // row 3 skipped, row 2 is the topmost in-band row
      expect($current()).toEqual([2])
      expect(nav.currentChron()).toBe(2)
   })

   it("moveSelection returns -1 on an empty list (no rows rendered)", async () => {
      server.feed(1)
      await open()
      await list.render()
      expect(await list.moveSelection("older")).toBe(-1)
      expect(await list.moveSelection("newer")).toBe(-1)
   })

   it("on a single-row list both directions bump the edge", async () => {
      seed(1)
      await open()
      await list.render()
      expect($ids()).toEqual([0])
      expect($current()).toEqual([0]) // the landing is claimed
      expect(await list.moveSelection("older")).toBe(-1)
      expect($rows()[0].classList.contains("srr-row-bump-down")).toBe(true)
      expect(await list.moveSelection("newer")).toBe(-1)
      expect($rows()[0].classList.contains("srr-row-bump-up")).toBe(true)
   })

   it("stepping up to an off-screen row scrolls it clear of the sticky day divider", async () => {
      seed(10)
      await open([], { cursor: 5 }) // row 5 current; row 6 is its newer neighbor
      await list.render()
      expect($current()).toEqual([5])

      // Row 6 sits off-screen ABOVE the viewport. The day dividers are sticky at
      // top:0, so top-aligning to the viewport edge alone parks the row beneath the
      // divider — its top hidden. The scroll must reserve the divider's height too.
      $row(6).getBoundingClientRect = () => rect(-100, -50)
      container.querySelectorAll<HTMLElement>(".srr-day-divider").forEach((d) =>
         Object.defineProperty(d, "offsetHeight", {
            value: 30,
            configurable: true,
         }),
      )
      Object.defineProperty(window, "scrollY", {
         value: 200,
         configurable: true,
      })
      try {
         const spy = window.scrollTo as unknown as ReturnType<typeof vi.fn>
         spy.mockClear()
         expect(await list.moveSelection("newer")).toBe(6)
         // scrollY 200 + rect.top -100 − (sticky 0 + divider 30) = 70: flush below the
         // divider, no top margin.
         expect(spy).toHaveBeenCalledWith(0, 70)
      } finally {
         Object.defineProperty(window, "scrollY", {
            value: 0,
            configurable: true,
         })
      }
   })

   it("snaps flush when the same-day row above is clipped by the pinned divider (no gap)", async () => {
      seed(10) // dayLabelWith = 2 ids/day, so row 6 is the 2nd row of its day (row 7 above)
      await open([], { cursor: 5 })
      await list.render()

      // The target row 6 sits comfortably in-band (top 80, not behind the inset),
      // but its same-day neighbour row 7 above is clipped by the pinned divider
      // (top 20 < divider-bottom 30 < bottom 80) — its empty lower edge would show
      // as a gap. The fix snaps row 6 flush to the divider bottom instead.
      $row(6).getBoundingClientRect = () => rect(80, 140)
      $row(7).getBoundingClientRect = () => rect(20, 80) // straddles the divider bottom
      container.querySelectorAll<HTMLElement>(".srr-day-divider").forEach((d) =>
         Object.defineProperty(d, "offsetHeight", {
            value: 30,
            configurable: true,
         }),
      )
      Object.defineProperty(window, "scrollY", {
         value: 200,
         configurable: true,
      })
      try {
         const spy = window.scrollTo as unknown as ReturnType<typeof vi.fn>
         spy.mockClear()
         expect(await list.moveSelection("newer")).toBe(6)
         // scrollY 200 + rect.top 80 − (sticky 0 + divider 30) = 250 → row top lands at
         // 30 (flush), hiding the clipped row above.
         expect(spy).toHaveBeenCalledWith(0, 250)
      } finally {
         Object.defineProperty(window, "scrollY", {
            value: 0,
            configurable: true,
         })
      }
   })

   it("stepping down parks the row flush above the floating controls (no bottom gap)", async () => {
      seed(10)
      await open([], { cursor: 5 }) // row 5 current; row 4 is the step-down target
      await list.render()

      // Row 4 is below the live band (bottom 900 > innerHeight 768). It must land
      // flush against the controls' inset (no controls in jsdom → bottom = 768).
      $row(4).getBoundingClientRect = () => rect(840, 900)
      Object.defineProperty(window, "scrollY", { value: 0, configurable: true })

      const spy = window.scrollTo as unknown as ReturnType<typeof vi.fn>
      spy.mockClear()
      expect(await list.moveSelection("older")).toBe(4)
      // scrollY 0 + rect.bottom 900 − bottom 768 = 132 → row bottom lands at 768 (flush).
      expect(spy).toHaveBeenCalledWith(0, 132)
   })

   // controlsInset() measures the capsules' top edge: the list's own segment
   // where it has a box (split, .srr-tb-pane), else the floating layer (the
   // phone, where the segments are display: contents and box-less).
   it("reserves the capsules' height over the list: the segment's top edge, else the layer's", async () => {
      seed(10)
      await open([], { cursor: 5 })
      await list.render()
      const bar = document.createElement("nav")
      bar.className = "srr-toolbar"
      bar.innerHTML = '<span class="srr-tb-pane"></span>'
      document.body.appendChild(bar)
      const seg = bar.querySelector<HTMLElement>(".srr-tb-pane")!
      // The phone: the segment has no box, the layer's top is 768 − 54 = 714.
      seg.getBoundingClientRect = () => rect(0, 0)
      bar.getBoundingClientRect = () => rect(714, 768)
      $row(4).getBoundingClientRect = () => rect(840, 900)
      Object.defineProperty(window, "scrollY", { value: 0, configurable: true })
      const spy = window.scrollTo as unknown as ReturnType<typeof vi.fn>
      try {
         spy.mockClear()
         expect(await list.moveSelection("older")).toBe(4)
         // 0 + 900 − 714 = 186: the row's bottom lands on the capsules' top edge.
         expect(spy).toHaveBeenCalledWith(0, 186)

         // Split: the pane's own capsule row, 700 from the top.
         seg.getBoundingClientRect = () => rect(700, 744)
         $row(3).getBoundingClientRect = () => rect(840, 900)
         spy.mockClear()
         expect(await list.moveSelection("older")).toBe(3)
         expect(spy).toHaveBeenCalledWith(0, 200)
      } finally {
         bar.remove()
      }
   })

   // ── Roving tabindex ────────────────────────────────────────────────────────
   // Tab lands on the cursor only, not every article: exactly one row sits in the
   // Tab order (tabindex 0) — the selected row, or the first row when none is.
   const $tabbable = () =>
      $rows()
         .filter((a) => a.tabIndex === 0)
         .map((a) => Number(a.dataset.chron))

   it("keeps only the selected row in the Tab order", async () => {
      seed(10)
      await open([], { cursor: 5 })
      await list.render()
      expect($tabbable()).toEqual([5]) // exactly one Tab stop, on the cursor
      expect($rows().every((a) => a.tabIndex === (Number(a.dataset.chron) === 5 ? 0 : -1))).toBe(true)
   })

   it("with no selection, the first row is the lone Tab stop", async () => {
      await withoutCursor(5) // nothing selected
      expect($tabbable()).toEqual([3]) // the first (top) row is reachable by Tab
   })

   it("the Tab stop follows the cursor as moveSelection steps", async () => {
      seed(10)
      await open([], { cursor: 5 })
      await list.render()
      expect($tabbable()).toEqual([5])
      await list.moveSelection("older")
      expect($tabbable()).toEqual([4]) // moved with the highlight
      await list.moveSelection("newer")
      expect($tabbable()).toEqual([5])
   })

   it("re-establishes the Tab stop when un-saving removes the row that held it", async () => {
      seed(6, { saved: (id) => (id % 2 === 0 ? id + 1 : null) })
      await open(["~saved"])
      await list.render()
      // Opens at the FRONT of the queue (the first save, 0), selected as the
      // current row and so the lone Tab stop.
      expect($tabbable()).toEqual([0])
      tapStar(0) // un-save the row holding the Tab stop
      expect($ids()).toEqual([4, 2])
      expect($tabbable()).toEqual([4]) // a remaining row must re-take the Tab order
   })

   it("a cursor outside the lane seeds on the lane's landing", async () => {
      // The reader sits on an article of another feed: this lane does not hold
      // it, so the view's landing (its oldest unread, 2) seeds instead.
      seed(6, { feed: (id) => (id < 2 ? 2 : 1) })
      await open(["1"], { cursor: 0 })
      await list.render()
      expect($ids()).toEqual([5, 4, 3, 2])
      expect($current()).toEqual([2])
   })

   it("omits day dividers in the saved view (save order is cross-time)", async () => {
      seed(6, { saved: (id) => (id % 2 === 0 ? id + 1 : null) })
      await open(["~saved"])
      await list.render()
      expect($ids()).toEqual([4, 2, 0])
      expect(container.querySelectorAll(".srr-day-divider").length).toBe(0)
   })

   // ── Bug #1 — refresh() saved-view empty state despite non-row children ───────
   // The view is exhausted both ways, so rowsEl holds non-row children (the
   // termini). refresh() after un-saving all three must show the empty state
   // even though childElementCount > 0, and leave no dividers.
   it("refresh() shows the empty state when all saved rows are removed", async () => {
      seed(6, { saved: (id) => (id % 2 === 0 ? id + 1 : null) })
      await open(["~saved"])
      await list.render()
      for (const id of [0, 2, 4]) nav.toggleSaved(id) // un-saved from the reader
      list.refresh()
      expect(container.querySelector(".srr-list-empty")).not.toBeNull()
      expect(container.querySelectorAll(".srr-day-divider").length).toBe(0)
   })

   // ── Bug #4 — a page-in after the Saved view emptied under it ─────────────────
   // While a page-in waits on its card lookups, un-saving every visible row runs
   // showEmptyState() (rowsEl = null). The checks after the await must guard
   // rowsEl, or appending the page throws.
   it("loadNewer does not throw when the saved view empties while its card lookups are in flight", async () => {
      vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] }) // no outbox flush of the 40+ toggles below
      seed(45, { saved: (id) => (id < 40 ? id + 1 : null) })
      await open(["~saved"], { cursor: 5 }) // rows 35..0: the top is not the last save
      await list.render()
      expect($ids()[0]).toBe(35)
      for (const id of [40, 41, 42]) nav.toggleSaved(id) // saved here since: no card anywhere
      const held = server.hold(/limit=1/)
      const paging = list.loadNewer() // 36..42, three of them to look up
      await Promise.resolve()
      await Promise.resolve()
      for (const id of [...Array(43).keys()]) nav.toggleSaved(id) // un-save everything
      list.refresh()
      expect(container.querySelector(".srr-list-empty")).not.toBeNull()
      held.release()
      await expect(paging).resolves.toBeUndefined()
   })

   // ── Bug #10 — selecting a row whose card is still being looked up ───────────
   // A ★ Saved row whose card is not resident yet has no data-feed: selecting it
   // must not call nav.select with NaN. It selects once, with the card's feed,
   // when the lookup answers — and not at all if the highlight moved meanwhile.
   describe("selecting a ★ Saved row whose card is still being looked up", () => {
      // Saves 0..9, then 10 saved on this device after the view opened (no card
      // anywhere): a rebuild paints 10 as a skeleton on top while its lookup is
      // held; the cursor sits on 9, just below it.
      async function skeletonOnTop(): Promise<{
         release(): void
         build: Promise<void>
      }> {
         seed(12, { saved: (id) => (id < 10 ? id + 1 : null) })
         await open(["~saved"])
         await list.render()
         nav.toggleSaved(10)
         const held = server.hold(/limit=1/)
         const build = list.rerender()
         await tick()
         await tick()
         expect($row(10).classList.contains("srr-row-skeleton")).toBe(true)
         point(9)
         list.refresh()
         return { release: () => held.release(), build }
      }

      it("selects once with the resolved feed — never NaN", async () => {
         const { release, build } = await skeletonOnTop()
         expect(await list.moveSelection("newer")).toBe(10)
         expect($current()).toEqual([10])
         expect(nav.currentChron()).toBe(9) // no select until the card is resident
         release()
         await build
         await tick()
         expect(nav.currentChron()).toBe(10)
         expect(model.cursor().feedId).toBe(1)
      })

      it("does not select once the row lost the highlight before its card arrived", async () => {
         const { release, build } = await skeletonOnTop()
         await list.moveSelection("newer")
         point(3) // the reader navigated away while the lookup was pending
         list.refresh()
         expect($row(10).classList.contains("srr-row-current")).toBe(false)
         release()
         await build
         await tick()
         expect(nav.currentChron()).toBe(3)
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
         Object.defineProperty(e, "touches", {
            value: type === "touchend" ? [] : pts,
            configurable: true,
         })
         Object.defineProperty(e, "changedTouches", {
            value: pts,
            configurable: true,
         })
         target.dispatchEvent(e)
         return e
      }
      const pt = (x: number, y = 300) => [{ clientX: x, clientY: y }]
      // The machine measures a last-segment velocity (a flick commits), so a
      // move carries elapsed time: one frame by default, on the faked
      // performance clock alone (every other timer stays real).
      const move = (x: number, row: HTMLElement, ms = 16) => {
         vi.advanceTimersByTime(ms)
         return touch("touchmove", pt(x), row)
      }
      // A committed horizontal swipe on `row`: engage, cross the 64px trigger
      // with a slow last segment (distance decides, not a flick), release.
      // `dx < 0` is a left swipe (read), `dx > 0` a right one (★).
      const swipe = (row: HTMLElement, dx: number) => {
         touch("touchstart", pt(200), row)
         move(200 + Math.sign(dx) * 20, row)
         move(200 + dx, row, 300)
         touch("touchend", pt(200 + dx), row)
      }
      const READ = -90 // past ROW_SWIPE_TRIGGER (64)
      const SAVE = 90
      // The settle phases run on transitionend from the row's BODY (the star
      // transitions too, and is ignored). jsdom runs no transitions.
      const settled = (row: HTMLElement) => {
         const e = new Event("transitionend", { bubbles: true })
         Object.defineProperty(e, "propertyName", { value: "transform" })
         row.querySelector(".srr-row-body")!.dispatchEvent(e)
      }
      // The marks this case's outbox sent, once flushed: its own instance only
      // (an earlier case's late flush lands in this server's log too, see apiCalls).
      const sentReads = () =>
         server.requests
            .filter((r) => r.method === "POST" && r.url === `/api/read?i=${server.instance}`)
            .map((r) => r.body)

      beforeEach(async () => {
         // The list's own touchstart listeners are already registered by setup();
         // this installs the gesture machine's, on the same fresh module instance
         // list.ts holds (resetModules ran in the outer beforeEach).
         const gestures = await import("./gestures")
         gestures.setupGestures({ onCycle: vi.fn() })
         vi.useFakeTimers({ toFake: ["performance"] })
      })
      afterEach(() => {
         vi.useRealTimers()
      })

      it("a left swipe marks that row read — that article alone", async () => {
         seed(4, { feed: (id) => (id < 2 ? 1 : 2) }) // 0,1 → feed 1; 2,3 → feed 2
         await open()
         await list.render()
         expect($unread()).toEqual([3, 2, 1, 0])
         swipe($row(1), READ)
         // One article: srr's frontier read everything older in the feed with it.
         expect($unread()).toEqual([3, 2, 0])
         expect(nav.isRead(1)).toBe(true)
         await (await import("./outbox")).flush()
         expect(sentReads()).toEqual([{ ids: [1], read: true }])
         expect(server.articles.find((a) => a.id === 1)!.read).toBe(true)
      })

      it("a left swipe on a read row marks it unread", async () => {
         seed(3, { read: () => true })
         await open()
         await list.render()
         swipe($row(1), READ)
         expect($row(1).classList.contains("srr-row-unread")).toBe(true)
         await (await import("./outbox")).flush()
         expect(sentReads()).toEqual([{ ids: [1], read: false }])
      })

      it("a left swipe reads the row's own view, not a lane nav entered since", async () => {
         seed(4, { feed: (id) => (id < 2 ? 1 : 2), read: (id) => id === 1 })
         await open(["1"])
         await list.render()
         nav.applyFilter(["2"]) // the list rebuilds later; its rows are still feed 1's
         swipe($row(1), READ)
         expect($row(1).classList.contains("srr-row-unread")).toBe(true)
         await (await import("./outbox")).flush()
         expect(sentReads()).toEqual([{ ids: [1], read: false }])
      })

      it("swiping a row twice puts it back, and the outbox nets the two marks out", async () => {
         seed(3)
         await open()
         await list.render()
         swipe($row(1), READ)
         swipe($row(1), READ)
         expect($row(1).classList.contains("srr-row-unread")).toBe(true)
         await (await import("./outbox")).flush()
         // One entry, re-recorded: the server is told the id's final flag.
         expect(sentReads()).toEqual([{ ids: [1], read: false }])
         expect(server.articles.find((a) => a.id === 1)!.read).toBe(false)
      })

      it("a right swipe toggles ★ Saved without opening the reader", async () => {
         seed(3)
         await open()
         await list.render()
         const row = $row(2)
         swipe(row, SAVE)
         expect(nav.isSaved(2)).toBe(true)
         expect(row.classList.contains("srr-row-saved")).toBe(true)
         expect(row.querySelector(".srr-row-star")!.getAttribute("aria-pressed")).toBe("true")
         expect(opened).toEqual([])
      })

      it("the finger-lift's click after a committed swipe does not open the reader", async () => {
         seed(3)
         await open()
         await list.render()
         const row = $row(2)
         swipe(row, SAVE)
         row.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true }))
         expect(opened).toEqual([])
         // …and the guard is spent: a real tap right after still opens.
         row.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true }))
         expect(opened).toEqual([2])
      })

      it("paints the outcome while the finger is down, tracking it 1:1 past the trigger", async () => {
         seed(3)
         await open()
         await list.render()
         const row = $row(2)
         touch("touchstart", pt(200), row)
         move(170, row) // 30px left: engaged, not yet armed
         expect(row.dataset.swipe).toBe("read")
         expect(row.dataset.swipeIcon).toBe("✓") // an unread row will be marked read
         expect(row.style.getPropertyValue("--swipe")).toBe("-30px")
         expect(row.classList.contains("srr-row-armed")).toBe(false)
         move(110, row) // 90px: armed — and the row is still under the finger, no damping
         expect(row.classList.contains("srr-row-armed")).toBe(true)
         expect(row.style.getPropertyValue("--swipe")).toBe("-90px")
      })

      // Gmail's feel, in three motions: a release short of the trigger springs
      // the row back; a commit carries the row off the edge, the action lands,
      // and the row slides back in wearing its new state; and every settle is a
      // CSS transition the row waits out before its affordance comes off.
      it("a release short of the trigger springs back, then clears once settled", async () => {
         seed(3)
         await open()
         await list.render()
         const row = $row(2)
         touch("touchstart", pt(200), row)
         move(170, row, 300) // short of the trigger, and slow: no flick
         touch("touchend", pt(170), row)
         // Settling: still painted (the panel shows under the sliding content)
         expect(row.classList.contains("srr-row-settle")).toBe(true)
         expect(row.dataset.swipe).toBe("read")
         expect(row.style.getPropertyValue("--swipe")).toBe("0px")
         expect(nav.isRead(2)).toBe(false) // nothing committed
         settled(row)
         expect(row.classList.contains("srr-row-settle")).toBe(false)
         expect(row.dataset.swipe).toBeUndefined()
         expect(row.style.getPropertyValue("--swipe")).toBe("")
      })

      it("a commit exits off the edge, acts at once, then returns with the new state", async () => {
         seed(3)
         await open()
         await list.render()
         const row = $row(2)
         swipe(row, READ)
         // Exit: the content carries on to the edge (jsdom rows have no width;
         // the viewport stands in), and the action has ALREADY landed.
         expect(row.classList.contains("srr-row-settle")).toBe(true)
         expect(row.style.getPropertyValue("--swipe")).toBe(`-${window.innerWidth}px`)
         expect(nav.isRead(2)).toBe(true)
         expect(row.classList.contains("srr-row-unread")).toBe(false)
         settled(row)
         // Return: back from the same edge, wearing the new state.
         expect(row.classList.contains("srr-row-settle")).toBe(true)
         expect(row.style.getPropertyValue("--swipe")).toBe("0px")
         expect(row.dataset.swipe).toBe("read")
         settled(row)
         expect(row.classList.contains("srr-row-settle")).toBe(false)
         expect(row.dataset.swipe).toBeUndefined()
         expect(row.style.getPropertyValue("--swipe")).toBe("")
      })

      it("a new touch on a settling row takes it over live", async () => {
         seed(3)
         await open()
         await list.render()
         const row = $row(2)
         touch("touchstart", pt(200), row)
         move(170, row, 300)
         touch("touchend", pt(170), row)
         expect(row.classList.contains("srr-row-settle")).toBe(true)
         touch("touchstart", pt(200), row)
         move(160, row)
         expect(row.classList.contains("srr-row-settle")).toBe(false) // tracking, not easing
         expect(row.style.getPropertyValue("--swipe")).toBe("-40px")
         settled(row) // the old settle's late event must not clear a live swipe
         expect(row.dataset.swipe).toBe("read")
         expect(row.style.getPropertyValue("--swipe")).toBe("-40px")
      })

      it("ticks the haptic once as the swipe arms, not on every move after", async () => {
         const vibrate = vi.fn(() => true)
         Object.defineProperty(navigator, "vibrate", { value: vibrate, configurable: true })
         try {
            seed(3)
            await open()
            await list.render()
            const row = $row(2)
            touch("touchstart", pt(200), row)
            move(170, row)
            expect(vibrate).not.toHaveBeenCalled()
            move(120, row) // armed
            move(110, row) // still armed
            expect(vibrate).toHaveBeenCalledTimes(1)
            move(170, row) // back under the trigger...
            move(120, row) // ...and armed again
            expect(vibrate).toHaveBeenCalledTimes(2)
            touch("touchend", pt(120), row)
         } finally {
            delete (navigator as { vibrate?: unknown }).vibrate
         }
      })

      // Read flags are global, so the ← swipe reads and unreads in every lane —
      // srr's ★ Saved and search had no read state to toggle (spec §5.2).
      it.each([
         ["a search", ["q:title"]],
         ["★ Saved", ["~saved"]],
      ])("toggles read in %s too", async (_name, tokens) => {
         seed(3, { saved: (id) => id + 1 })
         await open(tokens)
         await list.render()
         const row = $row(2)
         expect(row.classList.contains("srr-row-unread")).toBe(true)
         swipe(row, READ)
         expect(row.classList.contains("srr-row-unread")).toBe(false)
         expect(nav.isRead(2)).toBe(true)
      })

      it("the read toggle is inert on a row whose card is still being looked up; ★ still works", async () => {
         seed(8, { saved: (id) => (id < 5 ? id + 1 : null) })
         await open(["~saved"])
         await list.render()
         nav.toggleSaved(6)
         const held = server.hold(/limit=1/)
         const build = list.rerender()
         await tick()
         await tick()
         try {
            const row = $row(6)
            expect(row.classList.contains("srr-row-skeleton")).toBe(true)
            touch("touchstart", pt(200), row)
            move(110, row, 300)
            expect(row.dataset.swipe).toBeUndefined() // no affordance for an inert action
            touch("touchend", pt(110), row)
            // The ★ direction still works: it is addressed by id alone.
            swipe(row, SAVE)
            expect(nav.isSaved(6)).toBe(false)
         } finally {
            held.release()
            await build
         }
      })

      it("a vertical drag on a row is a scroll, never a row action", async () => {
         seed(3)
         await open()
         await list.render()
         const row = $row(2)
         touch("touchstart", [{ clientX: 200, clientY: 300 }], row)
         touch("touchmove", [{ clientX: 210, clientY: 400 }], row) // dy dominates
         touch("touchmove", [{ clientX: 320, clientY: 410 }], row) // a late horizontal drift
         touch("touchend", [{ clientX: 320, clientY: 410 }], row)
         expect(row.dataset.swipe).toBeUndefined()
         expect(nav.isRead(2)).toBe(false)
         expect(nav.isSaved(2)).toBe(false)
      })
   })

   // ── onStoreGrown — silent top-reopen after a gen adoption ───────────────
   // An adopted state that brought new articles must NOT rebuild or move the
   // viewport: the view pages in newer cards (pageNewer, which nav already started
   // on the adoption) and the top merely reopens (terminus off, sentinel kicked
   // live again), so newer rows arrive through the existing prepend +
   // scroll-compensation machinery. Exception: an empty state (nothing on screen
   // to disturb) rebuilds instead.
   describe("onStoreGrown", () => {
      it("reopens an exhausted top and pages the arrivals in, without rebuilding", async () => {
         seed(3) // [2,1,0]; the top of the lane is painted → LATEST terminus
         await open()
         await list.render()
         expect($top()).not.toBeNull()
         const keptRow = $rows()[0] // the node that was on top before
         const rowsBefore = $rows().length

         server.commit([{ f: 1, t: "title 3", w: 3 }]) // id 3 lands above the window

         await list.onStoreGrown()
         expect($ids()[0]).toBe(3)
         expect($rows().length).toBe(rowsBefore + 1)
         // Prepended, not rebuilt: the surrounding rows are the same nodes.
         expect($rows()[1]).toBe(keptRow)
         // …and the top re-exhausted at the new newest end.
         expect($top()).not.toBeNull()
         // The view paged newer (after=2) instead of reloading (spec §5.2).
         expect(apiCalls().filter((c) => c.includes("after="))).toEqual([
            `GET /api/list?lane=all&unread=0&after=2&i=${server.instance}`,
         ])
      })

      // A laid-out list for the scroll-0 cases below: the rows host's children
      // stacked at fixed heights, under a scroller that clamps to [0, max] as a
      // browser does. Returns the host and the restore.
      function layOut(): { host: HTMLElement; restore: () => void } {
         const H = (e: Element): number =>
            e.matches("a.srr-row")
               ? 80
               : e.matches(".srr-wire-top")
                 ? 78
                 : e.matches(".srr-day-divider")
                   ? 33
                   : e.matches(".srr-wire-end")
                     ? 110
                     : 0
         const host = $rows()[0].parentElement!
         const extent = () => [...host.children].reduce((n, c) => n + H(c), 0)
         let y = 0
         list.setScroller({
            y: () => y,
            to: (v) => void (y = Math.max(0, Math.min(v, extent() - 200))),
            smoothTo: (v) => void (y = Math.max(0, Math.min(v, extent() - 200))),
            viewportH: () => 200,
            absTop: (t) => t + y,
            extent,
            root: () => null,
         })
         const real = HTMLElement.prototype.getBoundingClientRect
         HTMLElement.prototype.getBoundingClientRect = function (this: HTMLElement) {
            if (this.parentElement !== host) return real.call(this)
            let top = -y
            for (const c of host.children) {
               if (c === this) break
               top += H(c)
            }
            return rect(top, top + H(this))
         }
         return { host, restore: () => void (HTMLElement.prototype.getBoundingClientRect = real) }
      }

      // At scroll 0 nothing lies above the viewport to scroll into, so the
      // terminus could not come off on its own without moving every row up by its
      // height; the prepend then re-added it, compensated, and the rows on screen
      // stayed one terminus too high (found by the 5k triage: refresh.e2e's first
      // case, scrollY 0 → 158 for one 79-px row). The terminus comes off inside
      // the prepend's own bracket, which compensates only the net shift.
      it("holds the viewport at scroll 0: the terminus comes off inside the prepend's bracket", async () => {
         seed(2, { read: () => true }) // every article read, Show read on: the lane opens at its top
         await open()
         await list.render()
         await drainFrames()
         expect($top()).not.toBeNull()
         const { host, restore } = layOut()
         try {
            const before = $row(1).getBoundingClientRect().top
            server.commit([{ f: 1, t: "title 2", w: 2 }])
            await list.onStoreGrown()
            expect($ids()).toEqual([2, 1, 0])
            expect(host.firstElementChild).toBe($top()) // the terminus is back on top
            expect($row(1).getBoundingClientRect().top).toBe(before) // the row on screen did not move
         } finally {
            restore()
         }
      })

      // …and a reopen whose batch brings nothing (a shared page that moved
      // nothing past the top row, design 5b-b) leaves the terminus where it is:
      // only a bracket may take it off (the triage fix's review).
      it("holds the viewport at scroll 0 when the reopened top's batch comes back empty", async () => {
         seed(2, { read: () => true })
         await open()
         await list.render()
         await drainFrames()
         const { host, restore } = layOut()
         try {
            const before = $row(1).getBoundingClientRect().top
            // The view says more lies above, and every page past the top row brings nothing.
            let pages = 0
            Object.assign(nav.view(), { edge: () => "more", page: async () => (pages++, 0), rows: () => [] })
            await list.onStoreGrown()
            expect($ids()).toEqual([1, 0])
            expect(host.firstElementChild).toBe($top()) // the terminus stayed
            expect($row(1).getBoundingClientRect().top).toBe(before)
            // The empty batch asks once more, and only once: a retry that asked
            // again would send a page every turn while pages come back empty.
            for (let i = 0; i < 6; i++) await tick()
            expect(pages).toBe(2)
         } finally {
            restore()
         }
      })

      // …and asks once more by itself: at scroll 0 the top sentinel never
      // re-enters the viewport, and onStoreGrown returns early on an open top,
      // so without a retry the arrival waited for the user to scroll (the 5k
      // triage's review).
      it("asks once more after the reopened top's empty batch, and the arrival lands, the viewport held", async () => {
         seed(2, { read: () => true })
         await open()
         await list.render()
         await drainFrames()
         const { host, restore } = layOut()
         try {
            const before = $row(1).getBoundingClientRect().top
            server.commit([{ f: 1, t: "title 2", w: 2 }])
            // The first batch past the top row comes back empty (a shared page
            // answered before a newer one, design 5b-b); the view is real after it.
            const v = nav.view()
            const real = { edge: v.edge, page: v.page, rows: v.rows }
            Object.assign(v, { edge: () => "more", page: async () => 0, rows: () => [] })
            await list.onStoreGrown()
            expect($ids()).toEqual([1, 0])
            Object.assign(v, real)
            await vi.waitFor(() => expect($ids()).toEqual([2, 1, 0]))
            expect(host.firstElementChild).toBe($top())
            expect($row(1).getBoundingClientRect().top).toBe(before)
         } finally {
            restore()
         }
      })

      it("keeps the terminus when the adoption brought nothing for this lane", async () => {
         seed(3)
         server.feed(2)
         await open(["1"])
         await list.render()
         expect($top()).not.toBeNull()
         server.commit([{ f: 2, t: "elsewhere", w: 3 }]) // another feed's article
         await list.onStoreGrown()
         expect($ids()).toEqual([2, 1, 0])
         expect($top()).not.toBeNull() // terminus untouched, no flicker
      })

      it("rebuilds when the list shows an empty state", async () => {
         server.feed(1)
         await open()
         await list.render()
         expect(container.querySelector(".srr-list-empty")).not.toBeNull()

         server.commit([{ f: 1, t: "title 0", w: 0 }])
         await refreshVia(data) // the adoption that grew the store

         await list.onStoreGrown()
         expect($ids()).toEqual([0])
         expect(container.querySelector(".srr-list-empty")).toBeNull()
      })

      it("an empty view rebuilds from the first cards its pageNewer brought", async () => {
         seed(2, { read: () => true })
         await open([], { unread: true }) // caught up: the unread view opened empty
         await list.render()
         expect(container.querySelector(".srr-caughtup-check")).not.toBeNull()
         server.commit([{ f: 1, t: "fresh", w: 2 }])
         await refreshVia(data)
         await list.onStoreGrown()
         expect($ids()).toEqual([2])
      })

      it("a stale reopen bails on the token guard when a rerender supersedes it mid-flight", async () => {
         seed(3)
         await open()
         await list.render()
         server.commit([{ f: 1, t: "title 3", w: 3 }])
         const held = server.hold(/after=2/)
         const p = list.onStoreGrown() // the after= page dispatched, held
         await tick()
         await list.rerender() // supersede: a fresh token, rows [2..0], terminus present
         expect($ids()).toEqual([2, 1, 0])
         expect($top()).not.toBeNull()
         held.release()
         await p
         // The stale reopen bailed on the token guard: the new render's terminus
         // stays, exactly once.
         expect(container.querySelectorAll(".srr-wire-top").length).toBe(1)
         expect($ids()).toEqual([2, 1, 0])
      })

      it("kicks the top-sentinel observer on reopen so a user parked at the top still pages", async () => {
         // IntersectionObserver only fires on intersection CHANGES, and the usual
         // exhausted-top position is parked at scroll 0 with the top sentinel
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
            disconnect(): void {}
         }
         vi.stubGlobal("IntersectionObserver", FakeIO)
         seed(3)
         await open()
         await list.render()
         await drainFrames() // the land-once settle commits, and starts the observer
         // render lays [topSentinel, rows, bottomSentinel] into the container
         // (after the pill, when one is showing): the first sentinel is the top one.
         const sentinel = container.querySelector(".srr-list-sentinel")!
         expect(sentinel.nextElementSibling!.className).toBe("srr-list-rows")
         calls.length = 0

         server.commit([{ f: 1, t: "title 3", w: 3 }])
         await list.onStoreGrown()
         expect(calls).toEqual([
            { op: "unobserve", el: sentinel },
            { op: "observe", el: sentinel },
         ])
      })
   })

   // ── "N new" arrivals pill (RDR-07) and the newest card shown (RDR-32) ──────
   // The pill counts the unread lane members above the viewport: the unread
   // cards above the first visible row, plus its range's newer_unread, less this
   // reader's own marks since. The same scan reports that row to the view as
   // shown — mark-all-read's upto. Both read real geometry, which jsdom does not
   // have: scrolledTo lays the rows out by hand.
   describe("arrivals pill and the newest card shown", () => {
      const $pill = () => container.querySelector<HTMLElement>(".srr-new-pill")

      // Lay the rows out so `id`'s row is the first to reach into the viewport:
      // every row above it in the list sits above the fold. A row painted later
      // keeps jsdom's zero rect, which reads as above the fold too.
      function scrolledTo(id: number): void {
         const rows = $rows()
         const k = rows.findIndex((r) => Number(r.dataset.chron) === id)
         rows.forEach((r, i) => (r.getBoundingClientRect = () => (i < k ? rect(-100, -50) : rect(10, 60))))
      }
      // A scroll, then the frames it (and any settle in flight) schedules.
      async function scroll(): Promise<void> {
         window.dispatchEvent(new Event("scroll"))
         await drainFrames()
      }

      it("counts the unread lane members above the first visible row", async () => {
         seed(10, { read: (id) => id === 7 })
         await open()
         await list.render() // [9..0], landing on 0
         scrolledTo(5)
         await scroll()
         // 6, 8 and 9 are unread above 5; 7 was read.
         const pill = $pill()
         expect(pill!.textContent).toContain("3 new")
         expect(pill!.tagName).toBe("BUTTON") // a control, not decoration
         expect(pill!.getAttribute("aria-label")).toBe("3 new articles — jump to the top of the list")
      })

      it("adds the unread members the window does not hold yet (the range's newer_unread)", async () => {
         seed(250)
         await open([], { cursor: 50 }) // the entry page holds 0..99; 150 unread lie above it
         await list.render() // [80..21]
         scrolledTo(80)
         await scroll()
         expect($pill()!.textContent).toContain("169 new") // 81..99 resident, plus 150
      })

      it("subtracts this reader's own marks above the row since the count was fetched", async () => {
         seed(250)
         await open([], { cursor: 50 })
         await list.render()
         nav.markRead(90, true) // a resident card above the top visible row
         const readstate = await import("./readstate")
         readstate.mark([{ id: 200, f: 1, read: false }], true) // and one past the window's top
         scrolledTo(80)
         await scroll()
         expect($pill()!.textContent).toContain("167 new")
      })

      it("follows a mark made elsewhere on the next refresh (the listRows effect)", async () => {
         seed(10)
         await open()
         await list.render()
         scrolledTo(7)
         await scroll()
         expect($pill()!.textContent).toContain("2 new") // 8, 9
         nav.markRead(9, true) // e.g. read in the reader
         list.refresh()
         await drainFrames()
         expect($pill()!.textContent).toContain("1 new")
      })

      it("is hidden with nothing unread above, and comes back as the reader scrolls away from the top", async () => {
         seed(10)
         await open()
         await list.render()
         scrolledTo(9)
         await scroll()
         expect($pill()).toBeNull()
         scrolledTo(6)
         await scroll()
         expect($pill()!.textContent).toContain("3 new")
      })

      it("counts the arrivals a gen adoption paged in above the fold", async () => {
         seed(3)
         await open()
         await list.render() // [2,1,0]
         scrolledTo(2) // the top row in view: nothing above it
         await scroll()
         expect($pill()).toBeNull()
         server.commit([{ f: 1, t: "title 3", w: 3 }])
         await list.onStoreGrown() // 3 prepended above, compensated out of sight
         await drainFrames()
         expect($ids()[0]).toBe(3)
         expect($pill()!.textContent).toContain("1 new")
      })

      it("tapping it scrolls to the top and dismisses", async () => {
         seed(10)
         await open()
         await list.render()
         scrolledTo(5)
         await scroll()
         const spy = window.scrollTo as unknown as ReturnType<typeof vi.fn>
         spy.mockClear()
         $pill()!.click()
         expect(spy).toHaveBeenCalledWith({ top: 0, behavior: "smooth" })
         expect($pill()).toBeNull()
      })

      it("a rebuild drops it", async () => {
         seed(10)
         await open()
         await list.render()
         scrolledTo(5)
         await scroll()
         expect($pill()).not.toBeNull()
         await list.rerender()
         expect($pill()).toBeNull()
      })

      it("stays out of search and ★ Saved: the window counts 0 for a set lane", async () => {
         seed(10, { saved: (id) => id + 1 })
         await open(["q:title"])
         await list.render()
         scrolledTo(3)
         await scroll()
         expect($pill()).toBeNull()
         nav.applyFilter(["~saved"])
         await list.render()
         scrolledTo(3)
         await scroll()
         expect($pill()).toBeNull()
      })

      it("reports the first visible row as the newest card shown — never a row only paged in (RDR-32)", async () => {
         seed(250)
         await open([], { cursor: 50 })
         await list.render() // rows [80..21]; 81..99 are resident but not painted
         expect(nav.view().newestShown()).toBe(-1) // nothing on screen has been scanned yet
         scrolledTo(60)
         await scroll()
         expect(nav.view().newestShown()).toBe(60)
         await list.loadNewer() // 81..99 painted above, out of sight (compensated)
         await drainFrames()
         expect(nav.view().newestShown()).toBe(60) // still the top visible row
         scrolledTo(85)
         await scroll()
         expect(nav.view().newestShown()).toBe(85)
      })

      it("a hidden list (the reader over it) reports nothing and shows no pill", async () => {
         seed(10)
         await open()
         await list.render()
         container.hidden = true
         scrolledTo(5)
         await scroll()
         expect(nav.view().newestShown()).toBe(-1)
         expect($pill()).toBeNull()
      })

      it("a land-once build reports nothing until it has landed: upto never covers rows above the landing (RDR-32)", async () => {
         // Land-once holds at the top of the list until its settle commits, with
         // the rows above the landing on screen. A scan in that hold — a scroll,
         // or any refresh() — would note the top row, and mark-all-read would
         // then mark up to it: articles the reader never saw.
         seed(10)
         await open() // lands on 0, the oldest unread, under 9..1
         await list.render()
         expect(container.classList.contains("srr-list-anchoring")).toBe(true)
         scrolledTo(9) // the hold: the top of the list is what is on screen
         const k = frames.length // the settle's first frame is already queued
         window.dispatchEvent(new Event("scroll"))
         list.refresh()
         for (const f of frames.splice(k)) f(0) // the scan's frame alone
         expect(nav.view().newestShown()).toBe(-1)
         expect($pill()).toBeNull()
         scrolledTo(3) // landed: the rows around 0's are in view
         await drainFrames() // the settle commits, and its scan runs: no scroll needed
         expect(container.classList.contains("srr-list-anchoring")).toBe(false)
         expect(nav.view().newestShown()).toBe(3)
      })

      // A list opened and never scrolled still has a newest card shown — or
      // mark-all-read would never arm (canMarkLaneRead). Each build path scans
      // once it shows its rows, with no scroll event.
      it("a top seed reports its top visible row once painted, unscrolled", async () => {
         seed(10, { read: () => true }) // nothing unread: the view lands on its newest, the top
         await open()
         await list.render()
         expect(container.classList.contains("srr-list-anchoring")).toBe(false)
         scrolledTo(8)
         await drainFrames()
         expect(nav.view().newestShown()).toBe(8)
      })

      it("an immediate anchor reports its top visible row at its settle commit, unscrolled", async () => {
         seed(10)
         await open([], { cursor: 5 })
         await list.render(true) // returning from the reader
         scrolledTo(6)
         await drainFrames()
         expect(nav.view().newestShown()).toBe(6)
      })

      it("follows the pane's own scroll in split view (the window does not scroll there)", async () => {
         model.split.set(true)
         seed(10)
         await open([], { cursor: 5 })
         await list.render(true)
         scrolledTo(3)
         await drainFrames()
         expect(nav.view().newestShown()).toBe(3)
         scrolledTo(7)
         container.dispatchEvent(new Event("scroll")) // the pane scrolled; scroll does not bubble
         await drainFrames()
         expect(nav.view().newestShown()).toBe(7)
      })

      it("reports to the view its rows came from, never to a newer one nav has opened since (5g-i)", async () => {
         seed(6, { feed: (id) => (id % 2 === 0 ? 1 : 2) })
         await open(["1"])
         await list.render() // feed 1: [4, 2, 0]
         await drainFrames()
         const built = nav.view()
         nav.applyFilter([]) // the next lane, its view opened (by the reader) before the list rebuilds
         await nav.listAnchor()
         const next = nav.view()
         expect(next).not.toBe(built)
         scrolledTo(2)
         await scroll()
         expect(built.newestShown()).toBe(2)
         expect(next.newestShown()).toBe(-1) // [ALL] holds 2 as well, and was told nothing
      })

      it("rewrites the pill only when its count changes, and is no live region (5g-o)", async () => {
         seed(10)
         await open()
         await list.render()
         scrolledTo(5)
         await scroll()
         const pill = $pill()!
         expect(pill.textContent).toContain("4 new") // 6..9
         expect(pill.hasAttribute("aria-live")).toBe(false) // the count follows the scroll: a live region would talk on every frame
         const text = pill.querySelector(".srr-new-pill-label")!.firstChild
         await scroll() // the same rows in view: the same count
         expect(pill.querySelector(".srr-new-pill-label")!.firstChild).toBe(text)
         scrolledTo(6)
         await scroll()
         expect(pill.textContent).toContain("3 new")
      })
   })

   // followCursor hands back the rebuild it starts, so app.ts can chain the
   // search bar's sync after a pane built this way.
   it("followCursor returns the rebuild it starts, and null when it starts none", async () => {
      seed(4)
      await open()
      await list.render()
      point(Number($rows()[0].dataset.chron))
      expect(list.followCursor()).toBeNull() // fast path: a rendered row
      list.invalidate()
      const stale = list.followCursor()
      expect(stale).toBeInstanceOf(Promise)
      await stale
      nav.select(-1, -1)
      expect(list.followCursor()).toBeNull() // no cursor, window still fits
      list.invalidate()
      const unanchored = list.followCursor()
      expect(unanchored).toBeInstanceOf(Promise)
      await unanchored
      point(2)
      const build = list.rerender()
      expect(list.followCursor()).toBeNull() // joins the rebuild in flight
      await build
   })

   // A row, a page or a cursor claim applies the read state, the saved set and
   // the cursor as they are when it lands, not as they were when its build or
   // its page started.
   describe("rows and cursor claims use the state current when they apply", () => {
      // The fast path centres the anchor; in ★ Saved a row un-saved from the
      // reader must already be gone, or its removal (listRows' refresh, later)
      // shifts the centred row by its height.
      it("the show() fast path drops ★ Saved rows un-saved elsewhere before centring the anchor", async () => {
         seed(8, { saved: (id) => (id >= 2 && id <= 6 ? id : null) })
         await open(["~saved"])
         await list.render()
         expect($ids()).toContain(5)
         point(4)
         nav.toggleSaved(5) // 5 un-saved from the reader, above the anchor
         const fiveAtScroll: boolean[] = []
         vi.mocked(window.scrollTo).mockImplementation(() => void fiveAtScroll.push($ids().includes(5)))
         await list.show()
         expect(fiveAtScroll).toEqual([false])
      })

      it("a page appended after a mark recorded mid-flight paints the mark", async () => {
         seed(250, { read: () => true })
         await open()
         await list.render()
         for (let i = 0; i < 3; i++) await list.loadMore() // painted down to 150, the window's edge
         const held = server.hold(/before=150/)
         const page = list.loadMore()
         await tick()
         // Marked unread while the page is in flight (an id the window does not
         // hold yet): the overlay entry, not the page's card, decides its row.
         const readstate = await import("./readstate")
         readstate.mark([{ id: 149, f: 1, read: true }], false)
         held.release()
         await page
         expect($row(149).classList.contains("srr-row-unread")).toBe(true)
         expect($row(148).classList.contains("srr-row-unread")).toBe(false)
      })

      it("a page prepended after a mark recorded mid-flight paints the mark", async () => {
         seed(250)
         await open([], { cursor: 50 })
         await list.render()
         await list.loadNewer() // painted up to 99, the window's edge
         const held = server.hold(/after=99/)
         const page = list.loadNewer()
         await tick()
         const readstate = await import("./readstate")
         readstate.mark([{ id: 100, f: 1, read: false }], true)
         held.release()
         await page
         expect($row(100).classList.contains("srr-row-unread")).toBe(false)
         expect($row(101).classList.contains("srr-row-unread")).toBe(true)
      })

      // A rebuild that started before a landing must not claim the cursor the
      // landing just wrote — the reader would show one article while the
      // cursor, the star and the arrows describe the list's seed.
      it("a rebuild does not claim the cursor once a landing moved it mid-build", async () => {
         // The view (feed 1) lands on 2: a claim candidate. The landing made
         // meanwhile is on another feed's article, which the view does not hold,
         // so the seed stays 2 — and the claim must still stand down.
         seed(8, { feed: (id) => (id < 6 ? 1 : 2), read: (id) => id < 2 })
         await open(["1"])
         const held = server.hold(/GET \/api\/list/)
         const p = list.render()
         await tick()
         point(7) // a landing committed while the entry page was in flight
         held.release()
         await p
         expect(nav.currentChron()).toBe(7)
         expect($current()).toEqual([])
      })

      it("a search rebuild does not claim the cursor once a landing moved it mid-build", async () => {
         seed(8, { title: (id) => (id < 4 ? "title " + id : "other " + id) }) // 0..3 match
         await open(["q:title"])
         const held = server.hold(/lane=search/)
         const p = list.render()
         await tick()
         point(6) // not a match: the seed stays the newest match, 3
         held.release()
         await p
         expect(nav.currentChron()).toBe(6)
         expect($current()).toEqual([])
      })

      it("a rebuild with no landing mid-build still claims its landing", async () => {
         seed(8, { read: (id) => id < 2 })
         await open()
         await list.render()
         expect(nav.currentChron()).toBe(2)
      })
   })

   // A category lane changes below its top, and a moved cgen reopens its view
   // (D136): the list tells nav where it stands, and rebuilds over
   // the reopened view without moving what is on screen.
   describe("a category lane's reopen (D136)", () => {
      // The rows host's children stacked at fixed heights under a 200-px
      // scroller that clamps as a browser does; the host is looked up on every
      // call, since a rebuild mounts a new one.
      function layOut(): { scrollTo(y: number): void; restore(): void } {
         const H = (e: Element): number =>
            e.matches("a.srr-row")
               ? 80
               : e.matches(".srr-wire-top")
                 ? 78
                 : e.matches(".srr-day-divider")
                   ? 33
                   : e.matches(".srr-wire-end")
                     ? 110
                     : 0
         const host = (): Element | null => container.querySelector(".srr-list-rows")
         const extent = () => [...(host()?.children ?? [])].reduce((n, c) => n + H(c), 0)
         let y = 0
         const to = (v: number): void => void (y = Math.max(0, Math.min(v, extent() - 200)))
         list.setScroller({
            y: () => y,
            to,
            smoothTo: to,
            viewportH: () => 200,
            absTop: (t) => t + y,
            extent,
            root: () => null,
         })
         const real = HTMLElement.prototype.getBoundingClientRect
         HTMLElement.prototype.getBoundingClientRect = function (this: HTMLElement) {
            const h = host()
            if (h === null || this.parentElement !== h) return real.call(this)
            let top = -y
            for (const c of h.children) {
               if (c === this) break
               top += H(c)
            }
            return rect(top, top + H(this))
         }
         return { scrollTo: to, restore: () => void (HTMLElement.prototype.getBoundingClientRect = real) }
      }

      // 40 articles in branch 0 but 15, sorted into none; all unread, so the
      // lane lands on (and the build selects) its oldest, 0.
      async function categoryList(): Promise<void> {
         server.category(0, "offers")
         seed(40)
         server.sort([...Array(40).keys()].map((id) => ({ id, cats: id === 15 ? [] : [0] })))
         await open(["c:0"])
         await list.render()
         await drainFrames()
      }

      it("keeps a list scrolled away from its selected row as it was: its top visible row at its offset", async () => {
         await categoryList()
         expect(nav.currentChron()).toBe(0)
         const { scrollTo, restore } = layOut()
         try {
            scrollTo($row(20).getBoundingClientRect().top + 30) // row 20 on top, 30 px of it scrolled off
            const before = $row(20).getBoundingClientRect().top
            expect(before).toBe(-30)
            const v = nav.view()
            server.sort([{ id: 15, cats: [0] }]) // below the top: cgen moves
            await refreshVia(data)
            server.requests.length = 0
            nav.onStoreRefreshed()
            await vi.waitFor(() => expect(nav.reopenedFrom(v)).toBe(true))
            // nav anchored at the list's top visible row, not at the selection (0)
            expect(apiCalls()).toEqual([`GET /api/list?lane=c%3A0&unread=0&at=20&i=${server.instance}`])
            await list.reconcile(true) // the listSurface effect's call: laneEpoch moved
            await drainFrames()
            expect($ids()).toContain(15)
            expect($row(20).getBoundingClientRect().top).toBe(before) // what the user sees did not move
            expect(nav.currentChron()).toBe(0) // nor did the selection
         } finally {
            restore()
         }
      })

      it("while a live reader holds the cursor, nav anchors at the article on screen", async () => {
         await categoryList()
         list.setCursorOwner(() => true)
         point(25) // the article on screen
         const { scrollTo, restore } = layOut()
         try {
            scrollTo($row(20).getBoundingClientRect().top + 30)
            const v = nav.view()
            server.sort([{ id: 15, cats: [0] }])
            await refreshVia(data)
            server.requests.length = 0
            nav.onStoreRefreshed()
            await vi.waitFor(() => expect(nav.reopenedFrom(v)).toBe(true))
            expect(apiCalls()).toEqual([`GET /api/list?lane=c%3A0&unread=0&at=25&i=${server.instance}`])
            expect(nav.currentChron()).toBe(25)
         } finally {
            restore()
         }
      })

      // A lane of 19 (20 articles but 15) fits one build, its top painted: the
      // list's growth would page an adopted state's arrivals in above it.
      async function toppedCategoryList(): Promise<void> {
         server.category(0, "offers")
         seed(20)
         server.sort([...Array(20).keys()].map((id) => ({ id, cats: id === 15 ? [] : [0] })))
         await open(["c:0"])
         await list.render()
         await drainFrames()
         expect($top()).not.toBeNull()
      }
      const listCalls = (): string[] => apiCalls().filter((c) => c.startsWith("GET /api/list"))

      // The adoption's batch reconciles nav (onStoreRefreshed), then the
      // listGrowth effect runs the list's growth: the reopen's rebuild discards
      // the old view, so the growth neither pages it newer nor rebuilds it.
      it("a poll that reopens the lane sends one list request, the reopen's, not a newer page of the old view", async () => {
         await toppedCategoryList()
         const v = nav.view()
         server.sort([{ id: 15, cats: [0] }]) // below the top: cgen moves
         await refreshVia(data)
         server.requests.length = 0
         nav.onStoreRefreshed()
         const grown = list.onStoreGrown()
         await vi.waitFor(() => expect(nav.reopenedFrom(v)).toBe(true))
         await grown
         await list.reconcile(true) // the listSurface effect's call: laneEpoch moved
         await drainFrames()
         expect($ids()).toContain(15)
         expect(listCalls()).toEqual([`GET /api/list?lane=c%3A0&unread=0&at=0&i=${server.instance}`])
      })

      it("an empty list's growth does not rebuild the old view while the reopen is out", async () => {
         server.category(0, "offers")
         seed(5, { read: () => true })
         server.sort([...Array(5).keys()].map((id) => ({ id, cats: [0] })))
         await open(["c:0"], { unread: true }) // every member read: the lane is empty
         await list.render()
         expect(container.querySelector(".srr-list-empty")).not.toBeNull()
         const v = nav.view()
         server.sort([{ id: 2, cats: [] }]) // below the top: cgen moves
         await refreshVia(data)
         server.requests.length = 0
         nav.onStoreRefreshed()
         const grown = list.onStoreGrown()
         await vi.waitFor(() => expect(nav.reopenedFrom(v)).toBe(true))
         await grown
         await list.reconcile(true)
         expect(listCalls()).toEqual([`GET /api/list?lane=c%3A0&unread=1&at=first_unread&i=${server.instance}`])
      })

      // …and a reopen that fails keeps the old view: the growth goes on over it
      // exactly as it would have, its newer page asked for once.
      it("a reopen that fails leaves the list growing over the old view", async () => {
         await toppedCategoryList()
         const v = nav.view()
         server.commit([{ f: 1, t: "title 20", w: 20, cats: [0] }]) // 20, above the top
         server.sort([{ id: 15, cats: [0] }]) // below it: cgen moves
         await refreshVia(data)
         server.requests.length = 0
         server.failNext(/at=0/, { status: 500, body: '{"error":"boom"}' })
         nav.onStoreRefreshed()
         await list.onStoreGrown()
         expect(nav.view()).toBe(v)
         expect($ids()[0]).toBe(20) // paged in above the top, the terminus back over it
         expect($top()).not.toBeNull()
         expect(listCalls()).toEqual([
            `GET /api/list?lane=c%3A0&unread=0&at=0&i=${server.instance}`,
            `GET /api/list?lane=c%3A0&unread=0&after=19&i=${server.instance}`,
         ])
      })

      it("a hidden list, or one still settling, reports no row: nav falls back to the cursor", async () => {
         await categoryList()
         const { scrollTo, restore } = layOut()
         try {
            scrollTo($row(20).getBoundingClientRect().top + 30)
            container.hidden = true
            const v = nav.view()
            server.sort([{ id: 15, cats: [0] }])
            await refreshVia(data)
            server.requests.length = 0
            nav.onStoreRefreshed()
            await vi.waitFor(() => expect(nav.reopenedFrom(v)).toBe(true))
            expect(apiCalls()).toEqual([`GET /api/list?lane=c%3A0&unread=0&at=0&i=${server.instance}`])
         } finally {
            restore()
         }
      })
   })
})
