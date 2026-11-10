// @vitest-environment node
// The ordered lane window (step-5 design §6.1–§6.3), over the fake server's
// typed entry points wired in as WindowDeps (5a's handoff): no HTTP, and a
// pass-through overlay unless a test needs another. The fake answers with a
// small page size so that a small store pages; the window itself never sends a
// limit. Every fixture's first article is id 0 (D5, D42).
import { describe, expect, it } from "vitest"
import type { Cursor, Page, PageReq, WindowDeps } from "../core-types"
import * as model from "../model"
import { FakeServer } from "../testkit/fake-server"
import { EDGE_MARGIN, openOrdered, type Dir, type LaneView } from "./window"

const ALL = { kind: "ordered", token: "all" } as const
const lane = (token: string): { kind: "ordered"; token: string } => ({ kind: "ordered", token })

function wire(fake: FakeServer, limit: number, over: Partial<WindowDeps> = {}) {
   const requests: PageReq[] = []
   const deps: WindowDeps = {
      listPage: async (r) => {
         requests.push(r)
         return fake.list({ ...r, limit: r.limit ?? limit })
      },
      listSaved: async () => fake.saved(),
      effectiveRead: (c) => c.read,
      ownMarksAbove: () => 0,
      clock: () => 0,
      feedTag: (f) => fake.feeds.get(f)?.tag,
      savedFeed: (id) => fake.articles.find((a) => a.id === id)?.f ?? -1,
      ...over,
   }
   return { deps, requests }
}

// n unread articles in feed 0: ids 0..n−1.
function store(n: number): FakeServer {
   const fake = new FakeServer().feed(0).feed(1, { tag: "news" })
   fake.commit(Array.from({ length: n }, () => ({ f: 0 })))
   return fake
}

const range = (from: number, to: number): number[] => Array.from({ length: to - from + 1 }, (_, k) => from + k)

// The ids of the range holding `id`, ascending.
function rangeHolding(v: LaneView, id: number): number[] {
   return [...v.rows(id, "down", Infinity).reverse(), id, ...v.rows(id, "up", Infinity)]
}

// PROPOSED 5b-b's race. store(10) opened at newest (6..9, more_newer false);
// then an after=9 page, answered at once but delivered only on release(): it
// is empty with more_newer false, because 20 more articles (10..29) commit
// after it was answered; then a #pos to 25 brings 24..27.
async function lateEmptyPage(): Promise<{ v: LaneView; late: Promise<number>; release: () => void }> {
   const fake = store(10)
   const held: Array<() => void> = []
   let park = false
   const { deps } = wire(fake, 4, {
      listPage: async (r) => {
         const page = fake.list({ ...r, limit: 4 }) // answered now …
         if (!park) return page
         return new Promise<Page>((resolve) => held.push(() => resolve(page))) // … delivered later
      },
   })
   const v = await openOrdered(deps, ALL, false, "newest")
   park = true
   const late = v.pageNewer()
   park = false
   fake.commit(Array.from({ length: 20 }, () => ({ f: 0 })))
   await v.jump(25)
   return { v, late, release: () => held[0]() }
}

// Walks forward with step() from `from` to the lane's end.
async function walk(v: LaneView, from: number): Promise<number[]> {
   const seen = [from]
   for (let x = await v.step(from, "forward"); x !== -1; x = await v.step(x, "forward")) {
      if (x <= seen[seen.length - 1]) throw new Error(`walk: ${x} after ${seen[seen.length - 1]}`)
      seen.push(x)
   }
   return seen
}

describe("absorbing a page (§6.2)", () => {
   it("opens on the anchor page: one range, newest first, its flags from the page", async () => {
      const fake = store(10)
      const { deps, requests } = wire(fake, 4)
      const v = await openOrdered(deps, ALL, false, "first_unread")
      expect(requests).toEqual([{ lane: "all", unread: false, cursor: { at: "first_unread" } }])
      expect(rangeHolding(v, 0)).toEqual([0, 1, 2, 3])
      expect(v.rows(3, "down", 2)).toEqual([2, 1])
      expect(v.rows(0, "up", 2)).toEqual([1, 2])
      expect([v.edge(1, "down"), v.edge(0, "down"), v.edge(3, "up")]).toEqual(["resident", "end", "more"])
      expect([v.back(0), v.back(1), v.forward(2), v.forward(3)]).toEqual([-1, 0, 3, null])
      expect(v.card(2)).toEqual({ id: 2, f: 0, w: fake.articles[2].w, t: "", read: false, tier: null, rgen: fake.rgen })
      expect([v.isMember(0), v.isMember(4), v.card(4)]).toEqual([true, false, undefined])
      expect([v.unread, v.dividers, v.note, v.compare(5, 3) > 0]).toEqual([false, true, "", true])
      expect(v.key).toBe(["", "all", "0", "0", "0", "", ""].join("\0")) // instance, token, unread, tier, epoch, q, scope
   })

   // D189: the view's threshold rides every page it asks for and its
   // key, and its lane test is the card's tier: a feed cannot say it.
   it("a threshold rides every page and the key, and the lane test reads the card's tier", async () => {
      const fake = store(10)
      for (const a of fake.articles) a.tier = a.id === 9 ? null : a.id % 4
      const { deps, requests } = wire(fake, 2)
      const v = await openOrdered(deps, ALL, false, "first_unread", undefined, 2)
      expect([v.tier, v.key, v.landing()]).toEqual([2, ["", "all", "0", "2", "0", "", ""].join("\0"), 2])
      expect(await walk(v, 2)).toEqual([2, 3, 6, 7])
      expect(requests.every((r) => r.tier === 2)).toBe(true)
      expect(requests.length).toBeGreaterThan(1)
      // 5 (tier 1), 9 (unscored) and 4 (skip) are never paged in: no card,
      // so not in the lane, whatever their feed.
      expect([3, 6, 5, 9, 4].map((id) => v.inLane(id, 0))).toEqual([true, true, false, false, false])
      const flat = await openOrdered(deps, ALL, false, "newest")
      expect([flat.tier, flat.inLane(5, 0), requests.at(-1)?.tier]).toEqual([0, true, undefined])
   })

   it("never replaces a resident card: an unread view stays frozen (Review Focus #1)", async () => {
      const fake = store(10)
      // The overlay as readstate keeps it: an acknowledged flag beats a page
      // whose rgen is below the acknowledgement's.
      const overlay = new Map<number, { read: boolean; rgen: number }>()
      const { deps } = wire(fake, 4, {
         effectiveRead: (c, rgen) => {
            const e = overlay.get(c.id)
            return e !== undefined && rgen < e.rgen ? e.read : c.read
         },
      })
      const v = await openOrdered(deps, ALL, true, "first_unread")
      const r0 = fake.rgen
      overlay.set(2, { read: true, rgen: fake.markRead([2], true).rgen }) // this reader marked 2 read
      fake.markRead([2], false) // another device marks it unread again, at a higher rgen
      await v.jump(8) // a second range, 6..9
      expect(await v.step(6, "back")).toBe(5) // before=6 re-delivers 5, 4, 3 and 2
      expect(rangeHolding(v, 0)).toEqual(range(0, 9))
      expect(v.card(2)).toMatchObject({ read: false, rgen: r0 }) // the entry page's card, not the re-delivered one
      expect(v.effectiveRead(2)).toBe(true)
   })

   it("keeps a card that left an unread view resident and navigable", async () => {
      const fake = store(6)
      const { deps } = wire(fake, 100)
      const v = await openOrdered(deps, ALL, true, "first_unread")
      fake.markRead([2, 3], true)
      expect(await v.pageNewer()).toBe(0)
      expect(rangeHolding(v, 0)).toEqual(range(0, 5))
      expect([v.forward(1), v.forward(2), v.back(4)]).toEqual([2, 3, 3])
   })

   it("bumps model.windowRev once per absorbed page", async () => {
      const fake = store(10)
      const { deps } = wire(fake, 4)
      const rev = model.windowRev()
      const v = await openOrdered(deps, ALL, false, "first_unread")
      expect(model.windowRev()).toBe(rev + 1)
      await v.step(3, "forward")
      expect(model.windowRev()).toBe(rev + 2)
   })

   it("refuses a set lane", async () => {
      const { deps } = wire(store(1), 4)
      await expect(openOrdered(deps, { kind: "saved", token: "saved" }, false, "newest")).rejects.toThrow(TypeError)
   })
})

describe("the at-card (spec §4.2)", () => {
   it("inserts a non-member anchor at its id position: a #pos to an article read since", async () => {
      const fake = store(10)
      fake.markRead([5], true)
      const { deps } = wire(fake, 4)
      const v = await openOrdered(deps, ALL, true, 5)
      expect(rangeHolding(v, 5)).toEqual([3, 4, 5, 6, 7])
      expect([v.isMember(5), v.card(5)?.read, v.back(5), v.forward(5)]).toEqual([true, true, 4, 6])
   })

   it("inserts an article of another feed into a feed lane, below every member too", async () => {
      const fake = new FakeServer().feed(0).feed(1)
      fake.commit([{ f: 1 }, { f: 0 }, { f: 0 }, { f: 1 }, { f: 0 }, { f: 0 }])
      const { deps } = wire(fake, 100)
      const mid = await openOrdered(deps, lane("f:0"), false, 3)
      expect(rangeHolding(mid, 1)).toEqual([1, 2, 3, 4, 5])
      expect([mid.card(3)?.f, mid.forward(2), mid.forward(5), mid.back(1)]).toEqual([1, 3, -1, -1])
      const low = await openOrdered(deps, lane("f:0"), false, 0) // no member at or below 0: more_older false
      expect(rangeHolding(low, 0)).toEqual([0, 1, 2, 4, 5])
      expect([low.back(0), low.forward(0), low.card(0)?.f]).toEqual([-1, 1, 1])
   })

   it("jump: a resident id asks nothing; an absent one asks at=<id>; no row answers false", async () => {
      const fake = store(5)
      const { deps, requests } = wire(fake, 100)
      const v = await openOrdered(deps, ALL, false, "newest")
      expect(await v.jump(0)).toBe(true)
      expect(requests).toHaveLength(1)
      expect(await v.jump(9)).toBe(false) // above last_id: no row, so at: null
      expect(requests[1]).toEqual({ lane: "all", unread: false, cursor: { at: 9 } })
      expect([v.isMember(9), v.card(9)]).toEqual([false, undefined])
   })

   it("a token naming nothing is an empty view (D56: at null)", async () => {
      const { deps } = wire(store(3), 100)
      const v = await openOrdered(deps, lane("f:99"), false, "first_unread")
      expect([v.isMember(0), v.edge(0, "down"), v.back(0), await v.pageNewer()]).toEqual([false, "end", null, 0])
   })
})

describe("merging ranges (§6.2, D66-rdr-28)", () => {
   it("merges only by the incoming page's coverage, never by a resident range's stale flag (Review Focus #2)", async () => {
      const fake = store(50) // 0..49
      const { deps, requests } = wire(fake, 100)
      const v = await openOrdered(deps, ALL, false, "newest")
      expect(v.forward(49)).toBe(-1) // 0..49 with more_newer false: true when it was answered
      fake.commit(Array.from({ length: 250 }, () => ({ f: 0 }))) // 50..299
      await v.jump(245) // a #pos: 196..295, more_older true
      expect(rangeHolding(v, 49)).toEqual(range(0, 49)) // not one range: → from 49 must not skip 50..195
      expect([v.forward(49), v.edge(49, "up"), rangeHolding(v, 245)[0]]).toEqual([null, "more", 196])
      expect(await walk(v, 0)).toEqual(range(0, 299))
      expect(requests.map((r) => r.cursor)).toEqual([
         { at: "newest" },
         { at: 245 },
         { after: 49 },
         { after: 149 },
         { after: 295 },
      ])
   })

   it("a page answered before a commit but absorbed after a newer one proves nothing above its time (PROPOSED 5b-b)", async () => {
      const { v, late, release } = await lateEmptyPage()
      release()
      expect(await late).toBe(0)
      expect([v.forward(9), v.edge(9, "up")]).toEqual([null, "more"]) // never 24: 10..23 are members
      expect(rangeHolding(v, 9)).toEqual([6, 7, 8, 9])
      expect(await v.step(9, "forward")).toBe(10)
   })

   it("a step that shares such a page asks again instead of failing (PROPOSED 5b-b)", async () => {
      const { v, late, release } = await lateEmptyPage()
      const s = v.step(9, "forward") // shares the after=9 page still in flight
      release()
      expect(await late).toBe(0)
      expect(await s).toBe(10) // the shared page changed nothing; the step's own page did
   })

   it("a late page whose coverage ties a newer range's top cannot close that range's open edge (PROPOSED 5b-b)", async () => {
      const fake = store(10)
      const held: Array<() => void> = []
      let park = false
      const { deps } = wire(fake, 4, {
         listPage: async (r) => {
            const page = fake.list({ ...r, limit: 4 }) // answered now …
            if (!park) return page
            return new Promise<Page>((resolve) => held.push(() => resolve(page))) // … delivered later
         },
      })
      const v = await openOrdered(deps, ALL, false, "first_unread") // 0..3
      park = true
      const late = v.jump(8) // 6..9 with more_newer false, at gen 2
      park = false
      fake.commit(Array.from({ length: 20 }, () => ({ f: 0 }))) // 10..29, at gen 3
      expect(await v.jump(7)).toBe(true) // 6..9 again, with more_newer true
      expect(v.forward(9)).toBeNull()
      held[0]()
      expect(await late).toBe(true)
      // The late page's coverage tops out at 9, the newer range's top: a tie
      // goes to the flag from the newer page, so this is no false end (Review
      // Focus #3).
      expect([v.forward(9), v.edge(9, "up")]).toEqual([null, "more"])
      expect(await v.step(9, "forward")).toBe(10)
   })

   it("a tie weighs the gen of the page each flag came from, not one a page at the other edge raised (PROPOSED 5b-b)", async () => {
      const fake = store(14) // 0..13
      const held: Array<() => void> = []
      let park = false
      const { deps } = wire(fake, 4, {
         listPage: async (r) => {
            const page = fake.list({ ...r, limit: 4 }) // answered now …
            if (!park) return page
            return new Promise<Page>((resolve) => held.push(() => resolve(page))) // … delivered later
         },
      })
      const v = await openOrdered(deps, ALL, false, 7) // 6..9, both edges open
      expect([v.edge(6, "down"), v.edge(9, "up")]).toEqual(["more", "more"])
      fake.delete(range(10, 13)) // nothing above 9 any more
      park = true
      const s = v.step(9, "forward") // its own after=9: empty, more_newer false
      park = false
      fake.delete(range(0, 5)) // nothing below 6 either
      expect(await v.page("down", 6)).toBe(0) // a newer before=6 closes the bottom and raises the range's gen
      expect([v.edge(6, "down"), v.edge(9, "up")]).toEqual(["end", "more"]) // the top still the entry page's
      held[0]()
      // The step's own page is newer than the entry page the top's flag came
      // from: it closes the top, so the step ends instead of failing (Review
      // Focus #3).
      expect(await s).toBe(-1)
      expect([v.forward(9), v.edge(9, "up")]).toEqual([-1, "end"])
   })

   it("an empty page beyond an edge closes it, or joins the range beyond", async () => {
      const fake = store(12)
      const { deps } = wire(fake, 4)
      const v = await openOrdered(deps, ALL, true, "newest") // 8..11
      await v.jump(1) // 0..3
      fake.markRead(range(4, 11), true) // nothing above 3 is unread any more
      expect(await v.step(3, "forward")).toBe(8) // after=3 is empty: it covers 4..11, the top of a range no newer
      expect(rangeHolding(v, 0)).toEqual([0, 1, 2, 3, 8, 9, 10, 11])
      expect([v.back(0), v.forward(11)]).toEqual([-1, -1])
   })

   it("a page that changes nothing is an error, not an endless loop", async () => {
      const at: Page = {
         gen: 1,
         rgen: 1,
         cards: [{ id: 0, f: 0, w: 1, t: "", read: false }],
         at: null,
         more_older: false,
         more_newer: true,
         newer_unread: 0,
      }
      const stuck: Page = { gen: 1, rgen: 1, cards: [], more_older: false, more_newer: true, newer_unread: 0 }
      const { deps } = wire(store(0), 4, { listPage: async (r) => ("at" in r.cursor ? at : stuck) })
      const v = await openOrdered(deps, ALL, false, "newest")
      await expect(v.step(0, "forward")).rejects.toThrow(/changed nothing/)
      await expect(v.step(7, "back")).rejects.toThrow(RangeError) // not resident
   })
})

describe("paging (§6.3)", () => {
   it("pages at most EDGE_MARGIN cards ahead of an open edge, one request per edge", async () => {
      expect(EDGE_MARGIN).toBe(5)
      const fake = store(40)
      const { deps, requests } = wire(fake, 10)
      const v = await openOrdered(deps, ALL, false, "first_unread") // 0..9, more_newer true
      v.ensureMargin(0, "forward")
      v.ensureMargin(4, "forward") // 5 cards above 4: still enough
      v.ensureMargin(0, "back") // a closed edge
      expect(requests).toHaveLength(1)
      v.ensureMargin(5, "forward") // 4 cards above 5
      v.ensureMargin(6, "forward") // shares the page in flight
      expect(requests.map((r) => r.cursor)).toEqual([{ at: "first_unread" }, { after: 9 }])
      expect(await v.step(9, "forward")).toBe(10) // the step that reaches the edge awaits the same page
      expect(requests).toHaveLength(2)
      expect(v.rows(9, "up", 100)).toEqual(range(10, 19))
   })

   it("page(): past the resident edge of a row's range; resolves to the cards added", async () => {
      const fake = store(30)
      const { deps, requests } = wire(fake, 10)
      const v = await openOrdered(deps, ALL, false, "newest") // 20..29
      const [a, b] = [v.page("down", 25), v.page("down", 22)]
      expect(await a).toBe(10)
      expect(await b).toBe(10) // the same request
      expect(requests.map((r) => r.cursor)).toEqual([{ at: "newest" }, { before: 20 }])
      expect([v.edge(10, "down"), await v.page("up", 29), await v.page("down", 99)]).toEqual(["more", 0, 0])
   })

   it("pageNewer: an after= page above the top range, never a reload (spec §5.2)", async () => {
      const fake = store(5)
      const { deps, requests } = wire(fake, 100)
      const v = await openOrdered(deps, ALL, false, "first_unread") // 0..4, more_newer false
      fake.commit([{ f: 0 }, { f: 0 }, { f: 0 }]) // 5..7
      expect(v.forward(4)).toBe(-1) // the window cannot know until a gen is adopted
      expect(await v.pageNewer()).toBe(3)
      expect([v.forward(4), v.forward(7)]).toEqual([5, -1])
      expect(rangeHolding(v, 0)).toEqual(range(0, 7))
      expect(requests.map((r) => r.cursor)).toEqual([{ at: "first_unread" }, { after: 4 }])
   })

   it("pageNewer pages from the top range when the window holds several", async () => {
      const fake = store(30)
      const { deps, requests } = wire(fake, 4)
      const v = await openOrdered(deps, ALL, false, "first_unread") // 0..3
      await v.jump(20) // 19..22
      await v.pageNewer()
      expect(requests.at(-1)?.cursor).toEqual({ after: 22 })
      expect(v.rows(22, "up", 10)).toEqual([23, 24, 25, 26])
   })

   it("passes the caller's deadline to the page a step or a jump needs; background pages carry none (D35)", async () => {
      const fake = store(20)
      const seen: Array<number | undefined> = []
      const { deps } = wire(fake, 4, {
         listPage: async (r, o) => {
            seen.push(o?.deadline)
            return fake.list({ ...r, limit: 4 })
         },
      })
      const v = await openOrdered(deps, ALL, false, "first_unread", { deadline: 111 }) // 0..3
      await v.step(3, "forward", { deadline: 222 })
      await v.jump(15, { deadline: 333 }) // 14..17
      v.ensureMargin(15, "forward")
      expect(seen).toEqual([111, 222, 333, undefined])
   })

   it("pageNewer on an empty window asks for the lane's oldest page", async () => {
      const fake = new FakeServer().feed(0)
      const { deps, requests } = wire(fake, 100)
      const v = await openOrdered(deps, lane("f:0"), false, "first_unread")
      fake.commit([{ f: 0 }, { f: 0 }])
      expect(await v.pageNewer()).toBe(2)
      expect(requests[1].cursor).toEqual({ at: "oldest" })
      expect(rangeHolding(v, 0)).toEqual([0, 1])
   })

   it("a commit while a page is in flight: the page answered after it holds the new cards", async () => {
      const fake = store(6)
      let gate: (() => void) | null = null
      const { deps } = wire(fake, 3, {
         listPage: async (r) => {
            if (gate === null && "after" in r.cursor) await new Promise<void>((g) => (gate = g))
            return fake.list({ ...r, limit: 3 })
         },
      })
      const v = await openOrdered(deps, ALL, false, "first_unread") // 0..2
      const next = v.step(2, "forward")
      fake.commit([{ f: 0 }, { f: 0 }]) // 6, 7
      gate!()
      expect(await next).toBe(3)
      expect(await walk(v, 0)).toEqual(range(0, 7))
   })
})

// ── Landing, the pills, prefetch targets, "the newest card shown" (§6.4–§6.7) ──

describe("the landing rule (§6.4)", () => {
   it("lands on the first effectively unread card of the entry range, else on the entry page's newest", async () => {
      const fake = store(10)
      fake.markRead([0, 1, 2], true)
      const queued = new Set<number>() // marks waiting in the outbox
      const { deps } = wire(fake, 4, { effectiveRead: (c) => queued.has(c.id) || c.read })
      const v = await openOrdered(deps, ALL, false, "first_unread") // 2..5: first_unread is 3
      expect(rangeHolding(v, 3)).toEqual([2, 3, 4, 5])
      expect(v.landing()).toBe(3)
      queued.add(3) // a queued mark the server has not seen: the client's knowledge on top
      expect(v.landing()).toBe(4)
      queued.add(4).add(5)
      expect(v.landing()).toBe(5) // nothing unread left: the entry page's newest card
   })

   it("an empty lane lands nowhere; a #pos entry's range is the one around the pos", async () => {
      const { deps } = wire(new FakeServer().feed(0), 4)
      expect((await openOrdered(deps, ALL, false, "first_unread")).landing()).toBe(-1)
      const fake = store(10)
      fake.markRead(range(0, 6), true)
      const v = await openOrdered(wire(fake, 4).deps, ALL, false, 5) // 4..7: the pos's range
      expect([v.landing(), v.seed(5), v.seed(9)]).toEqual([7, 5, 7])
   })

   it("a lane empty at entry lands in what a later page brought", async () => {
      const fake = new FakeServer().feed(0)
      const queued = new Set<number>()
      const { deps } = wire(fake, 100, { effectiveRead: (c) => queued.has(c.id) || c.read })
      const v = await openOrdered(deps, lane("f:0"), false, "first_unread")
      expect([v.landing(), v.seed(0)]).toEqual([-1, -1])
      fake.commit([{ f: 0, read: true }, { f: 0 }, { f: 0 }]) // 0..2
      await v.pageNewer()
      expect([v.landing(), v.seed(7)]).toEqual([1, 1])
      queued.add(1).add(2)
      expect(v.landing()).toBe(2) // nothing unread: that range's newest
   })
})

describe("the pills (§6.5)", () => {
   it("next pill: resident unread above the cursor in its range, plus newer_unread less own marks", async () => {
      const fake = store(20)
      const queued = new Set<number>()
      const calls: Array<[number, number]> = []
      let own = 0
      const { deps } = wire(fake, 4, {
         effectiveRead: (c) => queued.has(c.id) || c.read,
         clock: () => 7,
         ownMarksAbove: (id, since) => {
            calls.push([id, since])
            return own
         },
      })
      const v = await openOrdered(deps, ALL, false, "first_unread") // 0..3; 16 unread above 3
      expect([v.ahead(0), v.ahead(3), v.ahead(99)]).toEqual([19, 16, 0])
      expect(calls[0]).toEqual([3, 7]) // above the range's top, since the clock when it was fetched
      queued.add(2)
      own = 5
      expect(v.ahead(0)).toBe(2 + 11)
      own = 40 // never below the resident part
      expect(v.ahead(0)).toBe(2)
   })

   it("counts a disjoint range above once: it is inside the lower range's newer_unread", async () => {
      const fake = store(30)
      const { deps } = wire(fake, 4)
      const v = await openOrdered(deps, ALL, false, "first_unread") // 0..3
      await v.jump(20) // 19..22
      expect([v.ahead(0), v.ahead(19), v.arrivals(0), v.arrivals(19)]).toEqual([29, 10, 29, 10])
   })

   it("the subtraction's lane test: by feed for all, f: and t:; by membership for w: (§6.5)", async () => {
      const fake = new FakeServer().feed(0).feed(1, { tag: "news" }).rule("x")
      fake.commit([{ f: 0, hits: ["x"] }, { f: 1 }, { f: 1, hits: ["x"] }, { f: 0 }])
      const open = (token: string): Promise<LaneView> => openOrdered(wire(fake, 100).deps, lane(token), false, "newest")
      const [all, f1, news, w] = await Promise.all(["all", "f:1", "t:news", "w:x"].map(open))
      expect([all.inLane(9, 0), f1.inLane(9, 1), f1.inLane(9, 0), news.inLane(9, 1), news.inLane(9, 0)]).toEqual([
         true,
         true,
         false,
         true,
         false,
      ])
      // A watch hit cannot be told by its feed: only the window's members count.
      expect([w.inLane(0, 1), w.inLane(2, 0), w.inLane(1, 1), w.inLane(3, 0)]).toEqual([true, true, false, false])
   })

   it("passes the view's lane test to ownMarksAbove: a w: lane subtracts only marks on its members", async () => {
      const fake = new FakeServer().feed(0).rule("x")
      fake.commit([
         { f: 0, hits: ["x"] },
         { f: 0, hits: ["x"] },
      ]) // 0, 1
      const marks = [3, 4, 5] // this reader's own marks above the range, after it was fetched
      const { deps } = wire(fake, 2, {
         ownMarksAbove: (id, _since, inLane) => marks.filter((m) => m > id && inLane(m, 0)).length,
      })
      const v = await openOrdered(deps, lane("w:x"), false, "first_unread") // 0..1, nothing above yet
      fake.commit([{ f: 0, hits: ["x"] }, { f: 0 }, { f: 0, hits: ["x"] }, { f: 0, hits: ["x"] }]) // 2..5
      await v.pageNewer() // 2, 4 resident; 5 above, unread
      expect(rangeHolding(v, 0)).toEqual([0, 1, 2, 4])
      expect(v.ahead(4)).toBe(1) // 5 is a hit, but the window does not hold it: not subtracted
      await v.pageNewer()
      expect(v.ahead(4)).toBe(1) // 5 is resident now, and unread
   })
})

describe("the newest card shown, and prefetch targets (§6.1, §6.7)", () => {
   it("keeps the highest id reported shown, and ignores ids the view does not hold", async () => {
      const fake = store(20)
      const { deps } = wire(fake, 4)
      const v = await openOrdered(deps, ALL, false, "first_unread") // 0..3
      expect(v.newestShown()).toBe(-1)
      v.noteShown(2)
      v.noteShown(1)
      v.noteShown(99)
      expect(v.newestShown()).toBe(2)
      await v.page("up", 3) // 4..7 paged in, never painted
      expect(v.newestShown()).toBe(2)
   })

   it("lookahead: up to n resident ids in reading order, stopping where a page would be needed", async () => {
      const fake = store(20)
      const { deps, requests } = wire(fake, 4)
      const v = await openOrdered(deps, ALL, false, "first_unread") // 0..3
      expect(v.lookahead(0, "forward", 3)).toEqual([1, 2, 3])
      expect(v.lookahead(2, "forward", 3)).toEqual([3])
      expect(v.lookahead(3, "back", 10)).toEqual([2, 1, 0])
      expect(v.lookahead(99, "back", 3)).toEqual([])
      expect(requests).toHaveLength(1)
   })
})

// ── The randomized model check (§13.2) ───────────────────────────────────────
// Random jumps, steps, pages and background margins run concurrently, with
// commits, read flips and expiry between them, and every page is answered at
// one moment and delivered at another, so pages arrive out of answer order.
// After each burst, for every resident id x:
//   - → and ← never skip an id that no answered page excluded: every id they
//     pass over lies inside some answered page's proof, at or below the fake's
//     last_id when it answered, without being a member then;
//   - −1 (the end) is claimed only where no resident id lies beyond, and where
//     an answered page proved that the lane ended there.
// The oracle computes what each page proved from the fake's own last_id at the
// moment it answered, which the window cannot know. It is a necessary
// condition, not the whole contract: an earlier page can excuse an id that has
// become a member again since. The deterministic tests above pin those races.

// mulberry32: a seeded PRNG, so a failing seed replays.
function prng(seed: number): () => number {
   let a = seed >>> 0
   return () => {
      a = (a + 0x6d2b79f5) >>> 0
      let t = a
      t = Math.imul(t ^ (t >>> 15), t | 1)
      t ^= t + Math.imul(t ^ (t >>> 7), t | 61)
      return ((t ^ (t >>> 14)) >>> 0) / 4294967296
   }
}

// What one answered page proved: every member in [lo, hi] up to lastId was in it.
interface Proof {
   lo: number // −Infinity when more_older was false (at=, before=)
   hi: number // +Infinity when more_newer was false (at=, after=)
   lastId: number
   members: ReadonlySet<number> // the lane's members when it answered
   first: number // the lowest of them (+Infinity when none)
   last: number // the highest (−Infinity when none)
}

function proofOf(page: Page, cursor: Cursor, lastId: number, members: ReadonlySet<number>): Proof {
   const ids = page.cards.map((c) => c.id)
   const min = ids.length > 0 ? Math.min(...ids) : Infinity
   const max = ids.length > 0 ? Math.max(...ids) : -Infinity
   let lo: number
   let hi: number
   if ("before" in cursor) [lo, hi] = [page.more_older ? Math.min(min, cursor.before) : -Infinity, cursor.before - 1]
   else if ("after" in cursor) [lo, hi] = [cursor.after + 1, page.more_newer ? Math.max(max, cursor.after) : Infinity]
   else [lo, hi] = [page.more_older ? min : -Infinity, page.more_newer ? max : Infinity]
   const all = [...members]
   return { lo, hi, lastId, members, first: Math.min(...all), last: Math.max(...all) }
}

function membersOf(fake: FakeServer, token: string, unread: boolean): Set<number> {
   const inLane = (f: number, hits: string[]): boolean =>
      token === "all" ||
      (token.startsWith("f:") && f === Number(token.slice(2))) ||
      (token.startsWith("t:") && fake.feeds.get(f)?.tag === token.slice(2)) ||
      (token.startsWith("w:") && hits.includes(token.slice(2)))
   return new Set(fake.articles.filter((a) => inLane(a.f, a.hits) && (!unread || !a.read)).map((a) => a.id))
}

const OPS = ["commit", "commit", "flip", "expire", "jump", "jump", "newer", "newer", "page", "margin", "step", "step"]

async function modelCheck(seed: number): Promise<void> {
   const rand = prng(seed)
   const int = (n: number): number => Math.floor(rand() * n)
   const fake = new FakeServer().feed(0, { tag: "a" }).feed(1, { tag: "b" }).feed(2, { tag: "a" }).rule("x")
   const commit = (n: number): number[] =>
      fake.commit(Array.from({ length: n }, () => ({ f: int(3), read: rand() < 0.3, hits: rand() < 0.4 ? ["x"] : [] })))
   commit(5 + int(30))
   const token = ["all", "f:0", "f:1", "t:a", "w:x"][int(5)]
   const unread = rand() < 0.5
   const limit = 2 + int(5)
   const must = (ok: boolean, what: () => string): void => {
      if (!ok) throw new Error(`seed ${seed} (${token}, unread ${unread}, limit ${limit}): ${what()}`)
   }
   const proofs: Proof[] = []
   const pending = new Set<Promise<unknown>>()
   const hops = async (n: number): Promise<void> => {
      for (let k = 0; k < n; k++) await Promise.resolve()
   }
   const deps: WindowDeps = {
      listPage: (r) => {
         const p = (async () => {
            await hops(int(4)) // answered later than asked …
            const page = fake.list({ ...r, limit })
            proofs.push(proofOf(page, r.cursor, fake.lastId, membersOf(fake, token, unread)))
            await hops(rand() < 0.3 ? int(40) : int(6)) // … and delivered later still, sometimes much later
            return page
         })()
         pending.add(p)
         const done = (): void => void pending.delete(p)
         p.then(done, done)
         return p
      },
      listSaved: async () => fake.saved(),
      effectiveRead: (c) => c.read,
      ownMarksAbove: () => 0,
      clock: () => 0,
      feedTag: (f) => fake.feeds.get(f)?.tag,
      savedFeed: (id) => fake.articles.find((a) => a.id === id)?.f ?? -1,
   }
   const settle = async (): Promise<void> => {
      do {
         await Promise.all([...pending])
         await hops(10) // the window absorbs in a .then of the delivered page
      } while (pending.size > 0)
   }
   const resident = (): number[] => range(0, fake.lastId + 3).filter((id) => v.isMember(id))
   const pick = (): number | undefined => {
      const r = resident()
      return r.length > 0 ? r[int(r.length)] : undefined
   }
   const covered = (m: number): boolean =>
      proofs.some((p) => p.lo <= m && m <= p.hi && m <= p.lastId && !p.members.has(m))
   const check = (): void => {
      const held = resident()
      for (const x of held)
         for (const dir of ["back", "forward"] as Dir[]) {
            const y = dir === "back" ? v.back(x) : v.forward(x)
            if (y === null) continue
            if (y === -1) {
               must(
                  !held.some((m) => (dir === "forward" ? m > x : m < x)),
                  () => `${dir} of ${x}: the end, before a resident id`,
               )
               const proved = proofs.some((p) =>
                  dir === "forward"
                     ? p.hi === Infinity && p.lo <= x + 1 && p.last <= x
                     : p.lo === -Infinity && p.hi >= x - 1 && p.first >= x,
               )
               must(proved, () => `${dir} of ${x}: the end, and no answered page proved it`)
               continue
            }
            must(dir === "forward" ? y > x : y < x, () => `${dir} of ${x} is ${y}`)
            const [lo, hi] = dir === "forward" ? [x, y] : [y, x]
            for (let m = lo + 1; m < hi; m++) {
               must(!v.isMember(m), () => `${m} is resident between ${lo} and ${hi}`)
               must(covered(m), () => `${dir} of ${x} skips ${m}, and no answered page excluded it`)
            }
         }
   }

   const anchors = ["first_unread", "newest", "oldest", int(fake.lastId + 3)] as const
   const v = await openOrdered(deps, lane(token), unread, anchors[int(4)])
   for (let burst = 0; burst < 25; burst++) {
      const ops: Array<Promise<void>> = []
      for (let k = 1 + int(4); k > 0; k--) {
         const op = OPS[int(OPS.length)]
         ops.push(
            (async () => {
               await hops(int(6))
               const x = pick()
               if (op === "commit") commit(1 + int(12))
               else if (op === "flip" && fake.articles.length > 0) {
                  const a = fake.articles[int(fake.articles.length)]
                  fake.markRead([a.id], !a.read)
               } else if (op === "expire" && fake.articles.length > 0 && rand() < 0.3)
                  fake.delete([fake.articles[int(fake.articles.length)].id])
               else if (op === "jump") await v.jump(rand() < 0.7 ? fake.lastId - int(3) : int(fake.lastId + 4))
               else if (op === "newer") await v.pageNewer()
               else if (op === "page" && x !== undefined) await v.page(rand() < 0.5 ? "up" : "down", x)
               else if (op === "margin" && x !== undefined) v.ensureMargin(x, rand() < 0.5 ? "back" : "forward")
               else if (op === "step" && x !== undefined) {
                  const dir: Dir = rand() < 0.5 ? "back" : "forward"
                  const y = await v.step(x, dir)
                  must(
                     y === -1 || (v.isMember(y) && (dir === "forward" ? y > x : y < x)),
                     () => `step ${dir} from ${x}: ${y}`,
                  )
               }
            })(),
         )
      }
      await Promise.all(ops)
      await settle()
      check()
   }
   // Last, walk the whole lane forward from its lowest resident id.
   const first = resident()[0]
   if (first !== undefined) {
      await walk(v, first)
      await settle()
      check()
   }
}

describe("the randomized model check (§13.2)", () => {
   it("never skips a member: 1,000 seeds of concurrent paging, out-of-order pages, commits, read flips, expiry", async () => {
      for (let seed = 1; seed <= 1000; seed++) await modelCheck(seed)
   }, 60_000)
})
