// @vitest-environment node
// A search over the ordered window (D88): its matches are an ordered lane's
// members, paged by keyset on id, and it reads as its list shows it, newest
// first (spec §5.3; D31, D87). The deps are the real core's state.listPage over
// the fake server's HTTP (its fetch stubbed), so every assertion on a URL is
// the request the reader sends. Fresh modules per test: state, the window and
// lane-search all hold module state.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest"
import type { LaneSpec, WindowDeps } from "../core-types"
import { FakeServer } from "../testkit/fake-server"

let fake: FakeServer
let state: typeof import("../state")
let win: typeof import("./window")
let lanes: typeof import("./lane-search")
let model: typeof import("../model")

// 160 articles, ids 0..159 ascending, on feed id % 2 (feed 1 is tagged news):
// every 16th (15, 31, …, 159) is a banana, the other 150 apples. "app" matches
// none of the bananas, so a keystroke from "banana" to "apple" changes the set.
function store(): FakeServer {
   const f = new FakeServer().feed(0).feed(1, { tag: "news" })
   f.commit(Array.from({ length: 160 }, (_, id) => ({ f: id % 2, t: id % 16 === 15 ? `banana ${id}` : `apple ${id}` })))
   return f
}

const BANANAS = Array.from({ length: 10 }, (_, k) => 159 - 16 * k) // newest first
const APPLES = Array.from({ length: 160 }, (_, k) => 159 - k).filter((id) => id % 16 !== 15) // newest first
const search = (q: string, scope: string | null = null): LaneSpec => ({ kind: "search", token: "search", q, scope })
const lists = (): string[] =>
   fake.requests.map((r) => `${r.method} ${r.url}`).filter((u) => u.startsWith("GET /api/list"))
const LIST = (q: string): string => `GET /api/list?${q}&i=inst-1`
const signal = (): AbortSignal => new AbortController().signal

// The real wiring nav uses (nav.ts deps); `over` swaps one member.
function wire(over: Partial<WindowDeps> = {}): WindowDeps {
   return {
      listPage: (r, o) => state.listPage(r, o),
      listSaved: (o) => state.listSaved(o),
      effectiveRead: (c) => c.read,
      ownMarksAbove: () => 0,
      clock: () => 0,
      feedTag: (f) => fake.feeds.get(f)?.tag,
      savedFeed: () => -1,
      ...over,
   }
}

// A transport that never hears the abort: the boot's memoized request carries
// no signal, so its answer can outrun one (state.ts memoized).
const deaf = (): WindowDeps => wire({ listPage: (r, o) => state.listPage(r, { deadline: o?.deadline }) })

// Every resident id of `v`, newest first, from the top of its top range down.
const column = (v: import("./window").LaneView): number[] => {
   const top = v.resident().reduce((m, c) => Math.max(m, c.id), -1)
   return top < 0 ? [] : [top, ...v.rows(top, "down", Infinity)]
}

beforeEach(async () => {
   vi.resetModules()
   fake = store()
   vi.stubGlobal("fetch", fake.fetch)
   state = await import("../state")
   win = await import("./window")
   lanes = await import("./lane-search")
   model = await import("../model")
   await state.init({})
   fake.requests.length = 0
})

afterEach(() => {
   lanes.abortSearch()
   vi.unstubAllGlobals()
})

describe("search over the ordered window (D88)", () => {
   it("opens at the newest match: one at=newest page of 100, dividers on, the note empty", async () => {
      const v = await win.openSearch(wire(), search("apple"), signal())
      expect(lists()).toEqual([LIST("lane=search&q=apple&unread=0&at=newest")])
      expect([v.landing(), v.seed(-1), v.dividers, v.note, v.unread]).toEqual([158, 158, true, "", false])
      expect(column(v)).toEqual(APPLES.slice(0, 100))
      expect([v.edge(158, "up"), v.edge(APPLES[99], "down"), v.arrivals(APPLES[50])]).toEqual(["end", "more", 0])
      expect(v.key).toBe([model.instance(), "search", "0", "0", "0", "apple", ""].join("\0")) // tier 0 (D189)
      expect([v.inLane(158, 0), v.inLane(159, 1), v.inLane(APPLES[120], 0)]).toEqual([true, false, false]) // membership
   })

   it("reads down its list (spec §5.3, D31): → the next older match, ← from the newest the end", async () => {
      const v = await win.openSearch(wire(), search("apple"), signal())
      expect([v.forward(158), v.back(158), v.back(157), v.forward(144)]).toEqual([157, -1, 158, 142]) // 143 is a banana
      expect([await v.step(158, "forward"), await v.step(158, "back")]).toEqual([157, -1])
      expect([v.compare(157, 158) > 0, v.compare(158, 157) < 0, v.lookahead(158, "forward", 3)]).toEqual([
         true,
         true,
         [157, 156, 155],
      ])
      // The next pill counts down the list, read or not: the resident rows only.
      expect([v.ahead(158), v.ahead(APPLES[99]), v.ahead(157)]).toEqual([99, 0, 98])
      expect(lists()).toHaveLength(1)
   })

   it("pages older matches on step past the resident edge, with before=<lowest>", async () => {
      const seen: Array<AbortSignal | undefined> = []
      const ctrl = new AbortController()
      const v = await win.openSearch(
         wire({
            listPage: (r, o) => {
               seen.push(o?.signal)
               return state.listPage(r, o)
            },
         }),
         search("apple"),
         ctrl.signal,
      )
      const lowest = APPLES[99]
      expect(await v.step(lowest, "forward")).toBe(APPLES[100])
      expect(lists()).toEqual([
         LIST("lane=search&q=apple&unread=0&at=newest"),
         LIST(`lane=search&q=apple&unread=0&before=${lowest}`),
      ])
      expect(column(v)).toEqual(APPLES) // one range, newest first
      // The next pill grew with the page: it counts resident rows.
      expect([v.edge(APPLES[149], "down"), v.ahead(158), v.forward(APPLES[149])]).toEqual(["end", 149, -1])
      expect(seen).toEqual([ctrl.signal, ctrl.signal]) // every page carries the query's signal
   })

   it("pages ahead of the reader within EDGE_MARGIN of the bottom", async () => {
      const v = await win.openSearch(wire(), search("apple"), signal())
      v.ensureMargin(APPLES[90], "forward") // 9 left: nothing yet
      v.ensureMargin(APPLES[95], "back") // reading up, away from the edge
      expect(lists()).toHaveLength(1)
      v.ensureMargin(APPLES[96], "forward") // 3 left
      await vi.waitFor(() => expect(v.resident()).toHaveLength(150))
      expect(lists()[1]).toBe(LIST(`lane=search&q=apple&unread=0&before=${APPLES[99]}`))
   })

   it("a scoped query sends scope before unread and keeps only the scope's matches", async () => {
      const v = await win.openSearch(wire(), search("apple", "t:news"), signal())
      expect(lists()).toEqual([LIST("lane=search&q=apple&scope=t%3Anews&unread=0&at=newest")])
      const odd = APPLES.filter((id) => id % 2 === 1)
      expect(column(v)).toEqual(odd) // 70 matches in feed 1, every one resident
      expect([v.landing(), v.edge(odd[69], "down"), v.resident().every((c) => c.f === 1)]).toEqual([157, "end", true])
   })

   it("sends nothing below the 3-letter rule or over MAX_QUERY_BYTES: an empty view with its note", async () => {
      const d = wire()
      const short = await win.openSearch(d, search("ap pl"), signal())
      const long = await win.openSearch(d, search("é".repeat(win.MAX_QUERY_BYTES / 2 + 1)), signal()) // 1,026 bytes
      expect([short.note, long.note, short.landing(), long.forward(0), short.ahead(0)]).toEqual([
         "short",
         "long",
         -1,
         null,
         0,
      ])
      // A noted view never pages: a refresh, a jump or a scroll sends nothing.
      expect([await short.pageNewer(), await long.jump(3), await short.page("down", 0)]).toEqual([0, false, 0])
      expect(lists()).toEqual([])
      await win.openSearch(d, search("é".repeat(win.MAX_QUERY_BYTES / 2)), signal()) // exactly 1,024 bytes is sent
      expect(lists()).toHaveLength(1)
   })

   it("a 503 timeout is an empty view with the timeout note; any other failure, and an abort, reject", async () => {
      fake.failNext(/lane=search/, { status: 503, body: JSON.stringify({ error: "timeout" }) })
      const timeout = await win.openSearch(wire(), search("apple"), signal())
      expect([timeout.note, timeout.landing(), await timeout.pageNewer()]).toEqual(["timeout", -1, 0])
      expect(lists()).toHaveLength(1) // the refresh sent nothing
      fake.failNext(/lane=search/, { status: 503, body: JSON.stringify({ error: "busy" }) })
      await expect(win.openSearch(wire(), search("apple"), signal())).rejects.toMatchObject({
         status: 503,
         error: "busy",
      })
      fake.failNext(/lane=search/, { network: true })
      await expect(win.openSearch(wire(), search("apple"), signal())).rejects.toMatchObject({ kind: "network" })
      const ctrl = new AbortController()
      const held = fake.hold(/lane=search/)
      const p = win.openSearch(wire(), search("apple"), ctrl.signal)
      await vi.waitFor(() => expect(lists()).toHaveLength(4))
      ctrl.abort()
      await expect(p).rejects.toMatchObject({ kind: "abort" })
      held.release()
   })

   it("a later page's 503 is a page error like any lane's: the view is unchanged and a retry pages (F15)", async () => {
      const v = await win.openSearch(wire(), search("apple"), signal())
      fake.failNext(/before=/, { status: 503, body: JSON.stringify({ error: "timeout" }) })
      await expect(v.step(APPLES[99], "forward")).rejects.toMatchObject({ status: 503, error: "timeout" })
      expect([v.note, v.resident().length, v.edge(APPLES[99], "down")]).toEqual(["", 100, "more"])
      expect(await v.step(APPLES[99], "forward")).toBe(APPLES[100])
   })

   it("a superseded query's entry page rejects with the abort", async () => {
      const held = fake.hold(/q=banana&/)
      const first = lanes.openSearchLane(wire(), search("banana"))
      await vi.waitFor(() => expect(lists()).toHaveLength(1))
      const second = await lanes.openSearchLane(wire(), search("apple"))
      await expect(first).rejects.toMatchObject({ kind: "abort" })
      held.release()
      expect(column(second)).toEqual(APPLES.slice(0, 100))
   })

   it("a superseded query's late page changes nothing, in the old view or the new (Review Focus 3)", async () => {
      const d = deaf() // the old page's answer outruns the abort
      const old = await lanes.openSearchLane(d, search("apple"))
      const held = fake.hold(/before=/)
      const late = old.step(APPLES[99], "forward")
      await vi.waitFor(() => expect(lists()).toHaveLength(2))
      const next = await lanes.openSearchLane(d, search("banana")) // the keystroke: the old view's signal aborts
      const before = { ids: column(next), edge: next.edge(BANANAS[9], "down"), rev: model.windowRev() }
      held.release()
      await expect(late).rejects.toMatchObject({ name: "AbortError" })
      expect(column(next)).toEqual(BANANAS) // no apple id in a banana view
      expect([next.edge(BANANAS[9], "down"), model.windowRev()]).toEqual([before.edge, before.rev])
      expect(before.ids).toEqual(BANANAS)
      expect(old.resident()).toHaveLength(100) // the old view absorbed nothing either
      // The old view's entry page, too: answered after its abort, it is never a view.
      const held2 = fake.hold(/q=pear&/)
      fake.commit([{ f: 0, t: "pear" }])
      const ctrl = new AbortController()
      const p = win.openSearch(d, search("pear"), ctrl.signal)
      await vi.waitFor(() => expect(lists()).toHaveLength(4))
      ctrl.abort()
      held2.release()
      await expect(p).rejects.toMatchObject({ name: "AbortError" })
   })

   it("pageNewer after a refresh pages after=<highest> and keeps the resident rows' order", async () => {
      const v = await win.openSearch(wire(), search("apple"), signal())
      fake.commit([
         { f: 0, t: "apple 160" },
         { f: 1, t: "banana 161" },
         { f: 0, t: "apple 162" },
      ])
      expect(await v.pageNewer()).toBe(2)
      expect(lists()[1]).toBe(LIST("lane=search&q=apple&unread=0&after=158"))
      expect(column(v)).toEqual([162, 160, ...APPLES.slice(0, 100)])
      // The landing stays the entry page's newest card; back from it reads up to the new rows.
      expect([v.landing(), v.back(158), v.back(160), v.back(162)]).toEqual([158, 160, 162, -1])
   })

   // Operator decision 2026-10-20, amending D88: a search lists only its
   // matches. The at=<id> page of a non-match places the matches around it and
   // carries its own card (spec §4.2), which the view keeps for the reader's
   // pane — never a row, never counted, never a neighbour.
   it("an at=<id> page whose anchor is a non-match lists the matches around it and no row for it", async () => {
      const v = await win.openSearch(wire(), search("banana"), signal(), 100) // apple 100: no banana
      expect(lists()).toEqual([LIST("lane=search&q=banana&unread=0&at=100")])
      expect(column(v)).toEqual(BANANAS) // every banana fits the page; 100 is not among them
      expect(v.resident().map((c) => c.id)).toEqual(expect.arrayContaining(BANANAS))
      expect(v.resident()).toHaveLength(BANANAS.length)
      expect([v.isMember(100), v.seed(100), v.landing(), v.highestMember()]).toEqual([false, 159, 159, 159])
      // 111 and 95 are neighbours: nothing lies between them in the list.
      expect([v.forward(111), v.back(95), v.rows(111, "down", 1), v.rows(95, "up", 1)]).toEqual([95, 111, [95], [111]])
      expect([v.ahead(111), v.ahead(159)]).toEqual([6, 9]) // matches only
      // The card stays known, outside the rows: the pane's feed, flag and tombstone.
      expect([v.card(100)?.t, v.effectiveRead(100)]).toEqual(["apple 100", false])
      // A later jump to another non-match adds no row either.
      expect(await v.jump(50)).toBe(false)
      expect(lists()[1]).toBe(LIST("lane=search&q=banana&unread=0&at=50"))
      expect([column(v), v.isMember(50), v.card(50)?.t]).toEqual([BANANAS, false, "apple 50"])
   })

   it("a sent query with no match is an empty view: landing −1, both edges the end; a refresh sends at=oldest", async () => {
      const v = await win.openSearch(wire(), search("cherry"), signal())
      expect(lists()).toEqual([LIST("lane=search&q=cherry&unread=0&at=newest")])
      expect([v.note, v.landing(), v.seed(-1), v.resident().length, v.highestMember()]).toEqual(["", -1, -1, 0, -1])
      expect([v.edge(-1, "up"), v.edge(-1, "down"), v.forward(-1), v.back(-1), v.ahead(-1)]).toEqual([
         "end",
         "end",
         null,
         null,
         0,
      ])
      // Nothing resident to page after: an empty window asks for the lane's
      // oldest page (at=oldest, the after=−1 the grammar cannot spell, D57).
      const [id] = fake.commit([{ f: 0, t: "cherry 160" }])
      expect(await v.pageNewer()).toBe(1)
      expect(lists()[1]).toBe(LIST("lane=search&q=cherry&unread=0&at=oldest"))
      expect([column(v), v.landing(), v.edge(id, "up"), v.edge(id, "down")]).toEqual([[id], id, "end", "end"])
   })

   it("refuses a spec of the wrong kind", async () => {
      const saved = { kind: "saved", token: "saved" } as const
      await expect(win.openSearch(wire(), saved, signal())).rejects.toThrow(TypeError)
      await expect(win.openOrdered(wire(), saved, false, "newest")).rejects.toThrow(TypeError)
   })
})
