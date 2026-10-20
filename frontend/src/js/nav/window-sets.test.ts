// @vitest-environment node
// The set windows (step-5 design §6.6): ★ Saved over model.saved, search over
// the response's order (newest first), and the module card cache between them. The deps
// are the fake server's typed entry points (5a's handoff). model.saved stands
// for what saved.ts publishes from 5f.3 on. Every test runs under an instance of
// its own: the card cache is module state, and an instance change is what
// clears it (§4.3), so no test sees another's cards.
import { afterEach, beforeEach, describe, expect, it } from "vitest"
import { ApiError } from "../api"
import type { Page, PageReq, WindowDeps } from "../core-types"
import { SEARCH_CAP, type ISetLaneWire } from "../format.gen"
import * as model from "../model"
import { FakeServer } from "../testkit/fake-server"
import {
   CARD_CACHE_SIZE,
   EDGE_MARGIN,
   MAX_QUERY_BYTES,
   openOrdered,
   openSaved,
   openSearch,
   resetCardCache,
} from "./window"

function wire(fake: FakeServer, over: Partial<WindowDeps> = {}) {
   const calls: string[] = []
   const lists: PageReq[] = []
   const deps: WindowDeps = {
      listPage: async (r) => {
         calls.push("list")
         lists.push(r)
         return fake.list(r)
      },
      listSaved: async () => {
         calls.push("saved")
         return fake.saved()
      },
      search: async (q, s) => {
         calls.push("search")
         return fake.search(q, s)
      },
      effectiveRead: (c) => c.read,
      ownMarksAbove: () => 0,
      clock: () => 0,
      feedTag: (f) => fake.feeds.get(f)?.tag,
      savedFeed: (id) => fake.articles.find((a) => a.id === id)?.f ?? -1,
      ...over,
   }
   return { deps, calls, lists }
}

// Six articles in feed 0 (ids 0..5); the server's saved set is 4, 1, 3 in that
// save order, and model.saved says the same.
function savedStore(): FakeServer {
   const fake = new FakeServer().feed(0)
   fake.commit(Array.from({ length: 6 }, () => ({ f: 0 })))
   for (const id of [4, 1, 3]) fake.setSaved(id, true)
   model.saved.set([4, 1, 3])
   return fake
}

const ALL = { kind: "ordered", token: "all" } as const
const SAVED = { kind: "saved", token: "saved", scope: null } as const
const savedIn = (scope: string) => ({ kind: "saved" as const, token: "saved", scope })
const search = (q: string, scope: string | null = null) => ({ kind: "search" as const, token: "search", q, scope })
// A saved list the server answers with no card: the view's cards can then
// come only from the card cache.
const noSaves = async (): Promise<ISetLaneWire> => ({ gen: 1, rgen: 1, cards: [], truncated: false })

let n = 0
beforeEach(() => model.instance.set(`test-${++n}`))
afterEach(() => model.saved.set([]))

describe("★ Saved (§6.6)", () => {
   it("walks the saves in save order and follows model.saved live", async () => {
      const fake = savedStore()
      const { deps, calls } = wire(fake)
      const v = await openSaved(deps, SAVED)
      expect(calls).toEqual(["saved"])
      expect([v.back(4), v.forward(4), v.back(3), v.forward(3)]).toEqual([-1, 1, 1, -1])
      expect([v.compare(3, 4) > 0, v.compare(4, 1) < 0, v.ahead(4), v.ahead(3)]).toEqual([true, true, 2, 0])
      expect(await v.step(1, "forward")).toBe(3)
      // The list shows the last save on top.
      expect([v.rows(1, "up", 5), v.rows(1, "down", 5), v.edge(3, "up"), v.edge(1, "down")]).toEqual([
         [3],
         [4],
         "end",
         "resident",
      ])
      expect([v.unread, v.dividers, v.note, v.newestShown(), v.arrivals(4), await v.page("down", 4)]).toEqual([
         false,
         false,
         "",
         -1,
         0,
         0,
      ])
      model.saved.set([4, 1, 3, 0]) // a save recorded since: the order is the atom's
      expect([v.forward(3), v.ahead(4), v.isMember(0)]).toEqual([0, 3, true])
      model.saved.set([1, 3]) // 4 unsaved elsewhere
      expect([v.isMember(4), v.back(1), v.card(4)?.id]).toEqual([false, -1, 4]) // its card stays resident
   })

   it("lands on the earliest unread save, else the earliest save", async () => {
      const fake = savedStore()
      const read = new Set([4])
      const v = await openSaved(wire(fake, { effectiveRead: (c) => read.has(c.id) || c.read }).deps, SAVED)
      expect(v.landing()).toBe(1)
      read.add(1).add(3)
      expect(v.landing()).toBe(4)
      model.saved.set([])
      expect(v.landing()).toBe(-1)
   })

   it("from a non-member: forward is the landing, back the end, and the whole set lies ahead (§6.1)", async () => {
      const v = await openSaved(wire(savedStore()).deps, SAVED)
      expect([v.forward(2), v.back(2), v.ahead(2), v.seed(2), v.seed(1), v.compare(2, 4)]).toEqual([4, -1, 3, 4, 1, 0])
      expect([v.rows(2, "down", 5), v.edge(2, "up"), v.lookahead(2, "forward", 2)]).toEqual([[], "end", [4, 1]])
   })

   it("keeps its cards, a copied one included, after the card cache evicts them (spec §5.2)", async () => {
      const fake = savedStore()
      const { deps, calls } = wire(fake)
      await openOrdered(deps, ALL, false, "newest") // the cache holds 0..5
      model.saved.set([4, 1, 3, 5]) // 5 saved here and not on the server yet: the cache is its only source
      const v = await openSaved(deps, SAVED)
      expect(v.card(5)?.id).toBe(5) // copied into the view
      // An ordered window absorbs more than CARD_CACHE_SIZE other cards.
      fake.feed(1).commit(Array.from({ length: CARD_CACHE_SIZE + 100 }, () => ({ f: 1 })))
      const other = await openOrdered(deps, { kind: "ordered", token: "f:1" }, false, "oldest")
      while ((await other.pageNewer()) > 0);
      expect(calls.length).toBeGreaterThan(CARD_CACHE_SIZE / 100)
      expect([v.card(4)?.id, v.card(5)?.id]).toEqual([4, 5]) // the view's own copies
      // A second view, which the server answers with nothing, finds neither in the cache any more.
      const empty = await openSaved(wire(fake, { listSaved: noSaves }).deps, SAVED)
      expect([empty.card(4), empty.card(5)]).toEqual([undefined, undefined])
   })

   it("copies a card from the module cache with no request, and refetches only when a first-SAVED_CAP save lacks one", async () => {
      const fake = savedStore()
      const { deps, calls } = wire(fake)
      await openOrdered(deps, ALL, false, "newest") // the cache holds 0..5
      model.saved.set([4, 1, 3, 5]) // 5 saved here; the server has not seen it yet
      const v = await openSaved(deps, SAVED)
      expect(v.card(5)).toMatchObject({ id: 5 })
      expect(await v.pageNewer()).toBe(0)
      expect(calls).toEqual(["list", "saved"])
      fake.commit([{ f: 0 }]) // 6, saved on another device: in the next state's saved, not in any cache
      fake.setSaved(6, true)
      model.saved.set([4, 1, 3, 5, 6])
      expect(await v.pageNewer()).toBe(1)
      expect(calls).toEqual(["list", "saved", "saved"])
      expect(v.card(6)).toMatchObject({ id: 6 })
   })

   it("fetches a missing card lazily with at=<id>&limit=1 on all, once per id (D66-rdr-14)", async () => {
      const fake = savedStore()
      model.saved.set([4, 1, 3, 0, 99]) // 0: saved from a window since closed; 99: no row
      const { deps, lists } = wire(fake)
      const v = await openSaved(deps, SAVED)
      const [a, b] = [v.fillCards([0, 4, 99]), v.fillCards([0])]
      expect([await a, await b]).toEqual([1, 1]) // one lookup for 0, shared
      expect(lists).toEqual([
         { lane: "all", unread: false, cursor: { at: 0 }, limit: 1 },
         { lane: "all", unread: false, cursor: { at: 99 }, limit: 1 },
      ])
      expect([v.card(0)?.id, await v.fillCards([0, 99]), lists.length]).toEqual([0, 0, 2]) // asked once each
      expect([await v.jump(3), await v.jump(2)]).toEqual([true, false])
   })

   it("ensureMargin fills the next EDGE_MARGIN cards in the direction of travel", async () => {
      expect(EDGE_MARGIN).toBe(5)
      const fake = new FakeServer().feed(0)
      fake.commit(Array.from({ length: 10 }, () => ({ f: 0 })))
      model.saved.set([0, 1, 2, 3, 4, 5, 6, 7]) // none on the server's list
      const { deps, lists } = wire(fake)
      const v = await openSaved(deps, SAVED)
      v.ensureMargin(1, "forward")
      expect(lists.map((r) => r.cursor)).toEqual([2, 3, 4, 5, 6].map((at) => ({ at })))
      await new Promise((r) => setTimeout(r, 0))
      expect([2, 3, 4, 5, 6, 7].map((id) => v.card(id) !== undefined)).toEqual([true, true, true, true, true, false])
   })

   it("clears the card cache on an instance change: ids are per instance (§4.3)", async () => {
      const fake = savedStore()
      const { deps, calls } = wire(fake)
      await openOrdered(deps, ALL, false, "newest") // the cache holds 0..5
      model.instance.set("another")
      model.saved.set([5])
      const v = await openSaved(wire(fake, { listSaved: noSaves }).deps, SAVED)
      expect(v.card(5)).toBeUndefined()
      expect(calls).toEqual(["list"])
   })

   it("a view keeps the card cache it opened with: a late page never fills the next instance's (§15 #21)", async () => {
      const fake = new FakeServer().feed(0)
      fake.commit(Array.from({ length: 10 }, () => ({ f: 0 })))
      let release = (): void => {}
      const { deps } = wire(fake, {
         listPage: async (r) => {
            const page = fake.list({ ...r, limit: 4 })
            return "at" in r.cursor ? page : new Promise<Page>((resolve) => (release = () => resolve(page)))
         },
      })
      model.saved.set([5, 8])
      const old = await openSaved(wire(fake, { listSaved: noSaves }).deps, SAVED) // holds no card yet
      const v = await openOrdered(deps, ALL, false, "first_unread") // 0..3
      v.ensureMargin(1, "forward") // after=3 (4..7) in flight
      model.instance.set("another")
      release()
      await new Promise((r) => setTimeout(r, 0))
      expect(v.card(5)?.id).toBe(5) // the old view absorbed its page …
      const fresh = await openSaved(wire(fake, { listSaved: noSaves }).deps, SAVED)
      expect(fresh.card(5)).toBeUndefined() // … into its own cache, not the new instance's
      await openOrdered(wire(fake).deps, ALL, false, "newest") // the new instance's cache gains 8
      expect([fresh.card(8)?.id, old.card(8), old.card(5)?.id]).toEqual([8, undefined, 5])
   })

   it("resetCardCache: the views opened after it start from an empty cache (a rollback, PROPOSED 5b-r)", async () => {
      const fake = savedStore()
      await openOrdered(wire(fake).deps, ALL, false, "newest") // the cache holds 0..5
      model.saved.set([5])
      const before = await openSaved(wire(fake, { listSaved: noSaves }).deps, SAVED)
      resetCardCache()
      const after = await openSaved(wire(fake, { listSaved: noSaves }).deps, SAVED)
      expect([before.card(5)?.id, after.card(5)]).toEqual([5, undefined])
   })

   it("refuses a spec of the wrong kind", async () => {
      await expect(openSaved(wire(savedStore()).deps, ALL)).rejects.toThrow(TypeError)
   })
})

// Feeds 0 and 1 (tag "news") and 2 (no tag); ids 0..5 on feed id % 3; the
// saved set is 4, 1, 3, 2, 0 in save order — feeds 1, 1, 0, 2, 0.
function scopedStore(): FakeServer {
   const fake = new FakeServer().feed(0, { tag: "news" }).feed(1, { tag: "news" }).feed(2)
   fake.commit(Array.from({ length: 6 }, (_, i) => ({ f: i % 3 })))
   for (const id of [4, 1, 3, 2, 0]) fake.setSaved(id, true)
   model.saved.set([4, 1, 3, 2, 0])
   return fake
}

describe("the scoped saved lane (D84)", () => {
   it("by feed: the set's saves in that feed, in save order, over the UNSCOPED saved list", async () => {
      const fake = scopedStore()
      const { deps, calls } = wire(fake)
      const v = await openSaved(deps, savedIn("f:0"))
      expect(calls).toEqual(["saved"]) // the request has no scope
      expect(v.key.endsWith("\0f:0")).toBe(true)
      expect([v.landing(), v.forward(3), v.back(0), v.back(3), v.forward(0)]).toEqual([3, 0, 3, -1, -1])
      expect([v.isMember(4), v.isMember(1), v.isMember(2), v.isMember(0)]).toEqual([false, false, false, true])
      expect([v.ahead(3), v.ahead(0), v.ahead(4), v.compare(0, 3) > 0, v.compare(4, 3)]).toEqual([1, 0, 2, true, 0])
      // The list shows the last save on top; the neighbours and the lookahead follow the filtered order.
      expect([v.rows(3, "up", 5), v.rows(0, "down", 5), v.lookahead(3, "forward", 3)]).toEqual([[0], [3], [0]])
      expect([v.card(4)?.id, v.card(3)?.id]).toEqual([4, 3]) // every card of the list is resident, in scope or not
      expect(await v.step(3, "forward")).toBe(0)
   })

   it("by tag: every feed under the tag, none outside it", async () => {
      const v = await openSaved(wire(scopedStore()).deps, savedIn("t:news"))
      expect([v.landing(), v.forward(4), v.forward(1), v.forward(3), v.forward(0)]).toEqual([4, 1, 3, 0, -1])
      expect([v.isMember(2), v.ahead(4), v.rows(0, "down", 5)]).toEqual([false, 3, [3, 1, 4]])
   })

   it("lands on the earliest unread save IN SCOPE, else the earliest save in scope", async () => {
      const read = new Set([3])
      const v = await openSaved(wire(scopedStore(), { effectiveRead: (c) => read.has(c.id) }).deps, savedIn("f:0"))
      expect(v.landing()).toBe(0)
      read.add(0)
      expect(v.landing()).toBe(3)
   })

   it("excludes an id whose feed is unknown (−1) until a published set it is known for", async () => {
      const fake = scopedStore()
      let known = false
      const asked: number[] = []
      const { deps } = wire(fake, {
         savedFeed: (id) => {
            asked.push(id)
            return id === 0 && !known ? -1 : (fake.articles.find((a) => a.id === id)?.f ?? -1)
         },
      })
      const v = await openSaved(deps, savedIn("f:0"))
      expect([v.landing(), v.isMember(0), v.ahead(3)]).toEqual([3, false, 0])
      // One filter per published array: a second read of the same set asks nothing again.
      const n = asked.length
      expect([v.forward(3), v.rows(3, "up", 5)]).toEqual([-1, []])
      expect(asked.length).toBe(n)
      known = true
      expect(v.isMember(0)).toBe(false) // the memo holds until a state is adopted …
      model.stateRev.update((r) => r + 1) // … which republishes the same ids (model.saved dedupes) and bumps this
      expect([v.isMember(0), v.forward(3)]).toEqual([true, 0])
   })

   it("follows the set live: a save in scope joins, one out of scope does not; the refetch rule asks only for a member", async () => {
      const fake = scopedStore()
      const { deps, calls } = wire(fake)
      const v = await openSaved(deps, savedIn("f:0"))
      expect(await v.pageNewer()).toBe(0)
      fake.commit([{ f: 2 }]) // 6, out of scope, saved on another device
      fake.setSaved(6, true)
      model.saved.set([4, 1, 3, 2, 0, 6])
      expect([v.isMember(6), await v.pageNewer()]).toEqual([false, 0])
      expect(calls).toEqual(["saved"]) // its missing card is nobody's business here
      fake.commit([{ f: 0 }]) // 7, in scope
      fake.setSaved(7, true)
      model.saved.set([4, 1, 3, 2, 0, 6, 7])
      expect([v.isMember(7), v.forward(0), v.card(7)]).toEqual([true, 7, undefined])
      expect(await v.pageNewer()).toBe(2) // the unscoped list again: 6 and 7 both arrive
      expect(calls).toEqual(["saved", "saved"])
      expect(v.card(7)?.id).toBe(7)
      model.saved.set([4, 1, 2, 6, 7]) // 3 and 0 unsaved elsewhere
      expect([v.landing(), v.isMember(3), v.card(3)?.id]).toEqual([7, false, 3])
   })

   it("the plain queue is the whole set, scope null or absent alike", async () => {
      const fake = scopedStore()
      const a = await openSaved(wire(fake).deps, SAVED)
      const b = await openSaved(wire(fake).deps, { kind: "saved", token: "saved" })
      expect([a.ahead(4), b.ahead(4), a.isMember(2), b.isMember(2)]).toEqual([4, 4, true, true])
   })
})

describe("search (§6.6, §9)", () => {
   function titled(): FakeServer {
      const fake = new FakeServer().feed(0)
      fake.commit([
         { f: 0, t: "apple pie" },
         { f: 0, t: "apple tart" },
         { f: 0, t: "banana" },
         { f: 0, t: "apple jam" },
      ])
      return fake
   }

   it("holds the response in its order; forward is the next match down the list (D31)", async () => {
      const { deps, calls } = wire(titled())
      const v = await openSearch(deps, search("apple"), new AbortController().signal)
      // The fake orders newest first, as the server (D87); the window keeps the server's order whatever it is.
      expect([v.landing(), v.forward(3), v.back(1), v.back(3), v.forward(0)]).toEqual([3, 1, 3, -1, -1])
      expect([v.compare(0, 3) > 0, v.ahead(3), v.ahead(0), v.rows(3, "down", 5), v.rows(0, "up", 5)]).toEqual([
         true,
         2,
         0,
         [1, 0],
         [1, 3],
      ])
      expect([v.note, v.dividers, v.card(1)?.t, await v.pageNewer(), await v.fillCards([2])]).toEqual([
         "",
         true, // newest first: day strata, as a lane's (D87)
         "apple tart",
         0,
         0,
      ])
      expect(v.key).toBe([model.instance(), "search", "0", "0", "apple", ""].join("\0"))
      expect(calls).toEqual(["search"])
   })

   it("from a non-member (the pane a search left in place): → the newest match, ← the end (§7.5)", async () => {
      const v = await openSearch(wire(titled()).deps, search("apple"), new AbortController().signal)
      expect([v.forward(2), v.back(2), v.ahead(2), v.seed(2), await v.step(2, "forward")]).toEqual([3, -1, 3, 3, 3])
   })

   it("sends nothing below the 3-letter rule or over MAX_QUERY_BYTES: an empty view with its note", async () => {
      const { deps, calls } = wire(titled())
      const sig = new AbortController().signal
      const short = await openSearch(deps, search("ap pl"), sig)
      const long = await openSearch(deps, search("é".repeat(MAX_QUERY_BYTES / 2 + 1)), sig) // 513 letters, 1,026 bytes
      expect([short.note, long.note, short.landing(), long.forward(0)]).toEqual(["short", "long", -1, -1])
      expect(calls).toEqual([])
      await openSearch(deps, search("é".repeat(MAX_QUERY_BYTES / 2)), sig) // exactly 1,024 bytes is sent
      expect(calls).toEqual(["search"])
   })

   it("a 503 timeout is an empty view with its note; any other failure, and an abort, reject", async () => {
      const failing = (e: unknown): WindowDeps =>
         wire(titled(), {
            search: async () => {
               throw e
            },
         }).deps
      const sig = new AbortController().signal
      const timeout = await openSearch(
         failing(new ApiError("http", 503, "GET: 503 timeout", "timeout")),
         search("apple"),
         sig,
      )
      expect([timeout.note, timeout.landing()]).toEqual(["timeout", -1])
      await expect(
         openSearch(failing(new ApiError("http", 503, "GET: 503", "busy")), search("apple"), sig),
      ).rejects.toThrow(ApiError)
      const ctrl = new AbortController()
      const { deps } = wire(titled(), {
         search: (_q, _s, o) =>
            new Promise((_, reject) =>
               o.signal.addEventListener("abort", () => reject(new ApiError("abort", 0, "aborted"))),
            ),
      })
      const p = openSearch(deps, search("apple"), ctrl.signal)
      ctrl.abort()
      await expect(p).rejects.toMatchObject({ kind: "abort" })
   })

   it("passes the scope; notes a truncated answer", async () => {
      const fake = new FakeServer().feed(0).feed(1)
      fake.commit(Array.from({ length: SEARCH_CAP + 1 }, () => ({ f: 1, t: "apple" })))
      const seen: Array<string | null> = []
      const { deps } = wire(fake, {
         search: async (q, s) => {
            seen.push(s)
            return fake.search(q, s)
         },
      })
      const v = await openSearch(deps, search("apple", "f:1"), new AbortController().signal)
      expect([seen, v.note, v.ahead(-5)]).toEqual([["f:1"], "truncated", SEARCH_CAP])
   })

   it("refuses a spec of the wrong kind", async () => {
      const { deps } = wire(titled())
      await expect(openSearch(deps, { kind: "saved", token: "saved" }, new AbortController().signal)).rejects.toThrow(
         TypeError,
      )
   })
})
