import { afterEach, beforeEach, describe, expect, it, vi } from "vitest"
import { FakeServer, type NewArticle } from "./testkit/fake-server"
import { refreshVia } from "./testkit/refresh"

let s: FakeServer
let state: typeof import("./state")
let outbox: typeof import("./outbox")
let rs: typeof import("./readstate")
let model: typeof import("./model")
let stop: () => void = () => {}

// Feeds 0 (tag "news") and 1 (tag "news"), feed 2 untagged; ids 0..9, feed
// id % 2; 5 and 7 read; 2 and 3 hit "apple".
function fixture(): FakeServer {
   const f = new FakeServer().feed(0, { tag: "news" }).feed(1, { tag: "news" }).feed(2).rule("apple")
   const cards: NewArticle[] = []
   for (let id = 0; id < 10; id++)
      cards.push({ f: id % 2, read: id === 5 || id === 7, hits: id === 2 || id === 3 ? ["apple"] : [] })
   f.commit(cards)
   return f
}

const card = (id: number, read = s.articles.find((a) => a.id === id)?.read ?? false) => ({ id, f: id % 2, read })
const eff = (id: number, cardRead: boolean, pageRgen: number) => rs.effectiveRead({ id, read: cardRead }, pageRgen)

beforeEach(async () => {
   vi.resetModules()
   localStorage.clear()
   s = fixture()
   vi.stubGlobal("fetch", s.fetch)
   state = await import("./state")
   outbox = await import("./outbox")
   rs = await import("./readstate")
   model = await import("./model")
})

afterEach(() => {
   stop()
   stop = () => {}
   vi.useRealTimers()
   vi.restoreAllMocks()
   vi.unstubAllGlobals()
})

async function boot(): Promise<void> {
   stop = outbox.init()
   await state.init({})
   state.bootDone()
   s.requests.length = 0
}

describe("the effective flag (spec §4.4)", () => {
   it("a queued flag beats every page; an acknowledged one beats only pages older than its rgen", async () => {
      await boot()
      expect(eff(0, false, 1)).toBe(false)
      const rev = model.readRev()
      expect(rs.mark([card(0)], true)).toBe(1)
      expect(model.readRev()).toBe(rev + 1)
      expect(eff(0, false, 1_000_000)).toBe(true)
      await outbox.flush()
      const r = s.rgen
      expect(eff(0, false, r - 1)).toBe(true)
      expect(eff(0, false, r)).toBe(false)
   })

   it("records only cards whose effective flag differs", async () => {
      await boot()
      expect(rs.mark([card(5), card(7)], true)).toBe(0)
      expect(outbox.pendingRead().size).toBe(0)
      expect(rs.mark([card(5), card(6)], false)).toBe(1)
      expect([...outbox.pendingRead().keys()]).toEqual([5])
   })
})

describe("the four overlay transitions (§5.1)", () => {
   it("record keeps the finite entry it replaced as prev; a re-record carries that prev over; a drop restores it", async () => {
      await boot()
      rs.mark([card(0)], true)
      await outbox.flush()
      const acked = s.rgen
      rs.mark([card(0, true)], false)
      rs.mark([card(0, false)], true)
      rs.mark([card(0, true)], false)
      s.failNext(/^POST \/api\/read\?/, { status: 400 })
      await outbox.flush()
      expect(eff(0, false, acked - 1)).toBe(true) // back to the acknowledged read flag
      expect(eff(0, false, acked)).toBe(false)
   })

   it("a drop with nothing to restore deletes the entry", async () => {
      await boot()
      rs.mark([card(0)], true)
      s.failNext(/^POST \/api\/read\?/, { status: 404 })
      await outbox.flush()
      expect(eff(0, false, 0)).toBe(false)
   })

   it("an ack lowers only the ids the outbox cleared: an id re-recorded in flight stays queued", async () => {
      await boot()
      rs.mark([card(0), card(2)], true)
      const first = s.hold(/^POST \/api\/read\?/)
      const done = outbox.flush()
      await vi.waitFor(() => expect(s.requests).toHaveLength(1))
      rs.mark([card(0, true)], false)
      const seen: boolean[] = []
      outbox.onSettled(() => seen.push(eff(0, true, 1_000_000))) // runs after readstate's own listener
      const second = s.hold(/^POST \/api\/read\?/)
      first.release()
      await vi.waitFor(() => expect(s.requests).toHaveLength(2))
      const r = s.rgen
      expect(eff(2, false, r)).toBe(false) // acknowledged: a page at the ack's rgen is current
      expect(eff(2, false, r - 1)).toBe(true)
      expect(eff(0, true, r + 100)).toBe(false) // still queued: it beats every page
      expect(seen[0]).toBe(false) // ... from the ack's own step, never lowered and repaired
      second.release()
      await done
   })

   it("a lane ack's changed ids read as read on any page older than the ack, resident or not", async () => {
      await boot()
      rs.markLane("all", 4, [], () => true)
      await outbox.flush()
      const r = s.rgen
      for (const id of [0, 1, 2, 3, 4]) expect(eff(id, false, r - 1)).toBe(true)
      expect(eff(6, false, r - 1)).toBe(false)
      expect(eff(3, false, r)).toBe(false) // a page at the ack's rgen is the truth
   })
})

describe("boot seeding (§4.3)", () => {
   const queued = (i: string) => JSON.stringify({ i, read: { "1": [true, 1, false] }, saved: [], lane: [] })

   it("does not seed from a queue persisted under another instance", async () => {
      localStorage.setItem("drr-outbox", queued("old"))
      const want = vi.fn()
      state.onRefreshWanted(want)
      const held = s.hold(/^POST /)
      stop = outbox.init()
      await state.init({})
      expect(eff(1, false, 0)).toBe(false)
      expect(rs.feedUnread(1)).toBe(3)
      expect(want).not.toHaveBeenCalled() // nothing was followed before the install
      held.release()
   })

   it("seeds from a queue persisted under this instance", async () => {
      localStorage.setItem("drr-outbox", queued("inst-1"))
      const held = s.hold(/^POST /)
      stop = outbox.init()
      await state.init({})
      expect(eff(1, false, 1_000)).toBe(true)
      expect(rs.feedUnread(1)).toBe(2)
      held.release()
   })

   it("an instance change clears the overlay and the lane acks", async () => {
      await boot()
      rs.mark([card(0)], true)
      rs.markLane("all", 2, [], () => true)
      await outbox.flush()
      s.reimport()
      await refreshVia(state)
      expect(eff(0, false, 0)).toBe(false)
      expect(eff(1, false, 0)).toBe(false)
   })

   it("an undo after an instance change records nothing: the op's ids name other articles now", async () => {
      await boot()
      const h = rs.markLane("all", 4, [], () => true)
      await outbox.flush()
      s.reimport()
      await refreshVia(state)
      h.undo()
      expect(outbox.pendingRead().size).toBe(0)
      expect(localStorage.getItem("drr-outbox")).toBeNull()
   })
})

describe("badges (spec §4.4, §5.1)", () => {
   it("feed = applied count ± the queued entries; read-then-unread nets zero; unknown feeds count nothing", async () => {
      await boot()
      expect([rs.feedUnread(0), rs.feedUnread(1), rs.feedUnread(2)]).toEqual([5, 3, 0])
      rs.mark([card(0), card(2)], true)
      rs.mark([card(5)], false)
      expect([rs.feedUnread(0), rs.feedUnread(1)]).toEqual([3, 4])
      rs.mark([card(2, true)], false)
      expect(rs.feedUnread(0)).toBe(4)
      outbox.recordRead([{ id: 9, feed: -1, wasRead: false }], true)
      expect(rs.feedUnread(1)).toBe(4)
      expect([rs.tagUnread("news"), rs.tagUnread("none"), rs.allUnread()]).toEqual([8, 0, 8])
   })

   it("an ack moves a mark from the queue's share into the applied count: the badge holds", async () => {
      await boot()
      rs.mark([card(0)], true)
      expect(rs.feedUnread(0)).toBe(4)
      await outbox.flush()
      expect(rs.feedUnread(0)).toBe(4)
   })

   it("the watch badge is applied counts only: it moves with the mark response, not the queue", async () => {
      await boot()
      rs.mark([card(2)], true)
      expect(rs.watchUnread("apple")).toBe(2)
      await outbox.flush()
      expect(rs.watchUnread("apple")).toBe(1)
      expect(rs.watchUnread("nothing")).toBe(0)
   })

   // A card carries no article's branches, so the category badges (D136)
   // are applied counts, adopted from each mark response's `cat` as `watch` is.
   it("the category badge is applied counts only: it follows the mark responses' cat, No category (−1) included", async () => {
      s = fixture().category(0, "offers").category(1, "shoes", 0)
      s.sort([
         { id: 2, cats: [1] }, // shoes, so offers too
         { id: 4, cats: [0] },
         { id: 6, cats: [] }, // sorted into none: No category
      ])
      vi.stubGlobal("fetch", s.fetch)
      await boot()
      expect([rs.categoryUnread(0), rs.categoryUnread(1), rs.categoryUnread(-1)]).toEqual([2, 1, 1])
      rs.mark([card(2)], true)
      expect(rs.categoryUnread(0)).toBe(2) // the queue does not move it
      await outbox.flush()
      expect([rs.categoryUnread(0), rs.categoryUnread(1), rs.categoryUnread(-1)]).toEqual([1, 0, 1])
      rs.markLane("c:none", 9, [card(6)], (id) => id === 6)
      await outbox.flush()
      expect([rs.categoryUnread(0), rs.categoryUnread(-1)]).toEqual([1, 0])
      expect(rs.categoryUnread(9)).toBe(0) // no such branch
   })

   it("an unsettled lane op keeps the badge share of the entries it covered (no jump up), then its response rules", async () => {
      await boot()
      rs.mark([card(0)], true)
      expect(rs.feedUnread(0)).toBe(4)
      const held = s.hold(/^POST \/api\/read\/lane/)
      rs.markLane("f:0", 9, [card(0, true), card(2), card(4)], (_id, f) => f === 0)
      expect(outbox.pendingRead().size).toBe(0)
      expect(rs.feedUnread(0)).toBe(4)
      const done = outbox.flush()
      await vi.waitFor(() => expect(s.requests).toHaveLength(1))
      expect(rs.feedUnread(0)).toBe(4)
      held.release()
      await done
      expect(rs.feedUnread(0)).toBe(0)
   })
})

// The badges under the device's relevance threshold (D189): above
// 0 every badge counts the unread articles the threshold shows, the sum of
// the state's `ut` buckets at or above it ([unscored, skip, maybe, read,
// must]); 0, or no profile, is the plain unread.
describe("badges under a relevance threshold (D189)", () => {
   // Feed 0 (tag "news"): ids 0..5, unread, unscored twice then one of each
   // tier skip..must, all hitting "hot" and sorted into branch 0: its buckets
   // are [2, 1, 1, 1, 1]. Feed 1 (tag "news"): 6 (must) and 7 (unscored).
   function tiered(): FakeServer {
      const f = new FakeServer().feed(0, { tag: "news" }).feed(1, { tag: "news" }).rule("hot").category(0, "offers")
      f.setProfile("I follow example things")
      f.commit([null, null, 0, 1, 2, 3].map((tier): NewArticle => ({ f: 0, tier, hits: ["hot"] })))
      f.commit([{ f: 1, tier: 3 }, { f: 1 }])
      f.sort([0, 1, 2, 3, 4, 5].map((id) => ({ id, cats: [0] })))
      return f
   }
   const TIERS = [null, null, 0, 1, 2, 3, 3, null]
   const unread = (id: number) => ({ id, f: id < 6 ? 0 : 1, tier: TIERS[id], read: false })
   const laneBody = () => s.requests.find((r) => r.url.startsWith("/api/read/lane"))?.body

   beforeEach(() => {
      s = tiered()
      vi.stubGlobal("fetch", s.fetch)
   })

   it("feed, rule and branch badges sum the buckets at or above it; tags and All follow; 0 is the plain unread", async () => {
      await boot()
      expect(state.db.feeds[0].ut).toEqual([2, 1, 1, 1, 1])
      model.minTier.set(2)
      expect([rs.threshold(), rs.feedUnread(0), rs.watchUnread("hot"), rs.categoryUnread(0)]).toEqual([2, 2, 2, 2])
      expect([rs.feedUnread(1), rs.tagUnread("news"), rs.allUnread()]).toEqual([1, 3, 3])
      model.minTier.set(3)
      expect([rs.feedUnread(0), rs.allUnread()]).toEqual([1, 2])
      model.minTier.set(0)
      expect([rs.threshold(), rs.feedUnread(0), rs.watchUnread("hot"), rs.categoryUnread(0)]).toEqual([0, 6, 6, 6])
      expect(rs.allUnread()).toBe(8)
   })

   it("without a profile the threshold is 0 whatever is stored", async () => {
      s.setProfile("")
      await boot()
      model.minTier.set(3)
      expect([rs.threshold(), rs.feedUnread(0), rs.allUnread()]).toEqual([0, 6, 8])
   })

   it("a mark's answer replaces the buckets it names: the badges move with the ack", async () => {
      await boot()
      model.minTier.set(2)
      rs.mark([unread(5)], true) // must
      expect(rs.feedUnread(0)).toBe(1) // the queued mark counts at once…
      await outbox.flush()
      expect(state.db.feeds[0].ut).toEqual([2, 1, 1, 1, 0])
      expect([rs.feedUnread(0), rs.watchUnread("hot"), rs.categoryUnread(0)]).toEqual([1, 1, 1])
   })

   it("a queued mark moves the badges at once, online or offline, only when its tier shows", async () => {
      await boot()
      vi.spyOn(navigator, "onLine", "get").mockReturnValue(false)
      model.minTier.set(2)
      rs.mark([unread(5), unread(2)], true) // must, skip
      expect([rs.feedUnread(0), rs.tagUnread("news"), rs.allUnread()]).toEqual([1, 2, 2])
      expect([rs.watchUnread("hot"), rs.categoryUnread(0)]).toEqual([2, 2]) // applied counts only, as ever
      model.minTier.set(0)
      expect(rs.feedUnread(0)).toBe(4)
      model.minTier.set(2)
      rs.mark([{ ...unread(5), read: true }], false) // must, back to unread before any flush
      expect(rs.feedUnread(0)).toBe(2)
      expect(s.requests).toHaveLength(0)
   })

   it("a lane mark sends the threshold, and what it hides stays unread", async () => {
      await boot()
      model.minTier.set(2)
      const h = rs.markLane("f:0", 5, [unread(4), unread(5)], (id) => id >= 4, 2)
      expect(h.flipped).toBe(2)
      await outbox.flush()
      expect(laneBody()).toEqual({ lane: "f:0", upto: 5, tier: 2 })
      expect(state.db.feeds[0].ut).toEqual([2, 1, 1, 0, 0])
      expect([rs.feedUnread(0), rs.categoryUnread(0)]).toEqual([0, 0])
      model.minTier.set(0)
      expect([rs.feedUnread(0), rs.watchUnread("hot")]).toEqual([4, 4]) // 0..3 were hidden
   })

   it("a lane mark at 0 sends no tier, as before", async () => {
      await boot()
      rs.markLane("f:0", 5, [], () => true)
      await outbox.flush()
      expect(laneBody()).toEqual({ lane: "f:0", upto: 5 })
      expect(rs.feedUnread(0)).toBe(0)
   })
})

describe("mark all read and its undo (§5.3, D32)", () => {
   it("flips the resident cards ≤ upto at once and keeps them on screen as read", async () => {
      await boot()
      const h = rs.markLane("f:0", 6, [card(8), card(6), card(4), card(2)], (_id, f) => f === 0)
      expect(h.flipped).toBe(3)
      expect([2, 4, 6, 8].map((id) => eff(id, false, 0))).toEqual([true, true, true, false])
   })

   it("a mark made while the op is in flight survives its ack", async () => {
      await boot()
      const held = s.hold(/^POST \/api\/read\/lane/)
      rs.markLane("f:0", 9, [card(0), card(2)], (_id, f) => f === 0)
      const done = outbox.flush()
      await vi.waitFor(() => expect(s.requests).toHaveLength(1))
      rs.mark([card(2, true)], false)
      const seen: boolean[] = []
      outbox.onSettled(() => seen.push(eff(2, true, 1_000_000))) // runs after readstate's own listener
      held.release()
      await done
      expect(seen[0]).toBe(false)
   })

   it("1. not yet sent: undo cancels the op and restores the cards and the covered marks", async () => {
      await boot()
      rs.mark([card(5)], false)
      const h = rs.markLane("all", 9, [card(4), card(5, false)], () => true)
      expect(eff(5, false, 0)).toBe(true)
      h.undo()
      expect(eff(4, false, 0)).toBe(false)
      expect(eff(5, true, 0)).toBe(false) // the queued "mark unread" is back
      expect(outbox.pendingLaneRecords()).toHaveLength(0)
      expect([...outbox.pendingRead()]).toEqual([[5, { read: false, feed: 1, wasRead: true }]])
   })

   it("turns a covered queued mark read too, resident or not, and a 412 drop falls back past it", async () => {
      await boot()
      rs.mark([card(0)], true)
      await outbox.flush()
      const r1 = s.rgen
      rs.mark([card(0, true)], false) // queued unread over an acknowledged read
      rs.mark([card(5)], false) // X = 5, not resident below
      rs.markLane("all", 9, [], () => true)
      expect([eff(0, true, r1 + 5), eff(5, true, r1 + 5)]).toEqual([true, true])
      s.failNext(/^POST \/api\/read\/lane/, { status: 412 })
      const seen: boolean[] = []
      outbox.onDropped(() => seen.push(eff(0, true, r1 + 5))) // runs after readstate's own listener
      await outbox.flush()
      expect(seen).toEqual([true]) // the drop's own step lands on the acknowledged read
      expect(eff(0, true, r1 + 5)).toBe(true) // back to the acknowledged read, not the dead queued unread
      expect(eff(0, false, r1 - 1)).toBe(true)
   })

   it("2. settled: Y marked read before the op stays read after the undo", async () => {
      await boot()
      rs.mark([card(2)], true) // Y = 2, queued
      const h = rs.markLane("f:0", 9, [card(0), card(2, true), card(4)], (_id, f) => f === 0)
      await outbox.flush()
      expect(s.articles.filter((a) => a.f === 0).every((a) => a.read)).toBe(true)
      h.undo()
      const unread = [...outbox.pendingRead()].filter(([, e]) => !e.read).map(([id]) => id)
      expect(unread).toEqual([0, 4, 6, 8])
      await outbox.flush()
      expect(s.articles.find((a) => a.id === 2)?.read).toBe(true)
      expect(s.articles.find((a) => a.id === 4)?.read).toBe(false)
      expect(eff(2, true, 0)).toBe(true)
      expect(eff(4, true, 0)).toBe(false)
   })

   it("2. settled: X marked unread before the op is unread and re-queued after the undo", async () => {
      await boot()
      rs.mark([card(5)], false) // X = 5, read on the server, queued unread
      const h = rs.markLane("f:1", 9, [card(5, false)], (_id, f) => f === 1)
      await outbox.flush()
      expect(s.articles.find((a) => a.id === 5)?.read).toBe(true)
      h.undo()
      expect(outbox.pendingRead().get(5)).toEqual({ read: false, feed: 1, wasRead: true })
      await outbox.flush()
      expect(s.articles.find((a) => a.id === 5)?.read).toBe(false)
      expect(eff(5, true, 0)).toBe(false)
   })

   it("3. in flight: the undo applies once the response arrives; a dropped op needs none", async () => {
      await boot()
      const held = s.hold(/^POST \/api\/read\/lane/)
      const h = rs.markLane("all", 3, [card(3), card(2)], () => true)
      const done = outbox.flush()
      await vi.waitFor(() => expect(s.requests).toHaveLength(1))
      h.undo()
      expect(outbox.pendingRead().size).toBe(0)
      held.release()
      await done
      await vi.waitFor(() => expect(outbox.pendingRead().size).toBe(4))
      expect([...outbox.pendingRead().keys()]).toEqual([0, 1, 2, 3])

      s.failNext(/^POST \/api\/read\/lane/, { status: 400 })
      const h2 = rs.markLane("all", 9, [card(6)], () => true)
      outbox.recordRead([], true)
      await outbox.flush()
      expect(eff(6, false, 0)).toBe(false) // the drop restored the rendering
      h2.undo()
      expect(outbox.pendingLaneRecords()).toHaveLength(0)
   })

   it("each case's undo resolves true once applied: it restored all the op changed", async () => {
      await boot()
      await expect(rs.markLane("f:0", 4, [card(4)], (_id, f) => f === 0).undo()).resolves.toBe(true) // 1. cancelled
      const settled = rs.markLane("f:0", 4, [card(4)], (_id, f) => f === 0)
      await outbox.flush()
      await expect(settled.undo()).resolves.toBe(true) // 2. settled
      const held = s.hold(/^POST \/api\/read\/lane/)
      const flying = rs.markLane("f:1", 9, [card(9)], (_id, f) => f === 1)
      const done = outbox.flush()
      await vi.waitFor(() => expect(s.requests.some((r) => r.url.startsWith("/api/read/lane"))).toBe(true))
      const undone = flying.undo() // 3. in flight
      held.release()
      await done
      await expect(undone).resolves.toBe(true)
   })

   // D230: an attempt that timed out on the client may have
   // committed on the server; the op stays queued and is sent again, and the
   // second answer's `changed` names nothing the first attempt flipped. No
   // answer says what that was, so the undo restores what the answer names
   // and says it may not be all.
   it("an undo after an attempt whose answer was lost resolves false: the last answer may not name all the op changed (D230)", async () => {
      await boot()
      const held = s.hold(/^POST \/api\/read\/lane/)
      s.failNext(/^POST \/api\/read\/lane/, { network: true })
      const h = rs.markLane("f:0", 9, [card(0), card(2)], (_id, f) => f === 0)
      const first = outbox.flush()
      await vi.waitFor(() => expect(s.requests).toHaveLength(1))
      const undone = h.undo() // in flight: applied once the op settles
      s.markLane("f:0", 9) // the server applied the attempt whose answer is lost
      held.release()
      await first
      expect(outbox.pendingLaneRecords()).toHaveLength(1) // kept, and sent again
      await outbox.flush()
      expect(s.requests.at(-1)?.url).toMatch(/^\/api\/read\/lane/)
      await expect(undone).resolves.toBe(false)
      expect(outbox.pendingRead().size).toBe(0) // the retry flipped nothing, so nothing is marked unread
   })
})

// D167: a digest edition's window marked read in one action is an
// id-set op (outbox.recordIds): the known cards flip at once, and the undo is
// mark all read's (§5.3), so it restores exactly what the op flipped.
describe("marking a digest's window read and its undo (D167)", () => {
   it("flips the known unread cards at once, covers the queued marks of its ids and sends them alone", async () => {
      await boot()
      rs.mark([card(5)], false) // X = 5, read on the server, queued unread
      const h = rs.markIds([6, 2, 4, 5], [card(2), card(4), card(5, false)])
      expect(h.flipped).toBe(3)
      expect([eff(2, false, 0), eff(4, false, 0), eff(5, true, 0)]).toEqual([true, true, true])
      expect(eff(6, false, 0)).toBe(false) // no card known: it moves with the answer
      expect(outbox.pendingRead().size).toBe(0)
      const before = s.rgen
      await outbox.flush()
      expect(s.requests.map((r) => [`${r.method} ${r.url}`, r.body])).toEqual([
         ["POST /api/read?i=inst-1", { ids: [2, 4, 5, 6], read: true }],
      ])
      expect(eff(6, false, before)).toBe(true) // read on any page older than the answer
      expect(rs.feedUnread(0)).toBe(2) // the answer's counts: 0 and 8 left
      await expect(h.settled()).resolves.toBe(true)
   })

   it("1. not yet sent: undo cancels it and restores the cards and the covered marks", async () => {
      await boot()
      rs.mark([card(5)], false)
      const h = rs.markIds([4, 5], [card(4), card(5, false)])
      h.undo()
      expect([eff(4, false, 0), eff(5, true, 0)]).toEqual([false, false])
      expect(outbox.pendingLaneRecords()).toHaveLength(0)
      expect([...outbox.pendingRead()]).toEqual([[5, { read: false, feed: 1, wasRead: true }]])
      await expect(h.settled()).resolves.toBe(false)
      await outbox.flush()
      expect(s.requests.map((r) => r.body)).toEqual([{ ids: [5], read: false }])
   })

   it("2. settled: undo marks unread exactly what it flipped, never what was read before or marked read by the user", async () => {
      await boot()
      rs.mark([card(2)], true) // Y = 2, queued read before the op
      const h = rs.markIds([2, 4, 5, 6], [])
      await outbox.flush()
      expect([2, 4, 5, 6].map((id) => s.articles.find((a) => a.id === id)?.read)).toEqual([true, true, true, true])
      h.undo()
      expect([...outbox.pendingRead()].filter(([, e]) => !e.read).map(([id]) => id)).toEqual([4, 6])
      await outbox.flush()
      expect([2, 4, 5, 6].map((id) => s.articles.find((a) => a.id === id)?.read)).toEqual([true, false, true, false])
      expect([eff(4, true, 0), eff(6, true, 0)]).toEqual([false, false])
   })

   it("3. in flight: the undo applies once the answer arrives; a dropped op restores the rendering and needs none", async () => {
      await boot()
      const held = s.hold(/^POST \/api\/read\?/)
      const h = rs.markIds([0, 1], [card(0)])
      const done = outbox.flush()
      await vi.waitFor(() => expect(s.requests).toHaveLength(1))
      h.undo()
      expect(outbox.pendingRead().size).toBe(0)
      held.release()
      await done
      await vi.waitFor(() => expect(outbox.pendingRead().size).toBe(2))
      expect([...outbox.pendingRead().keys()]).toEqual([0, 1])

      await outbox.flush()
      s.failNext(/^POST \/api\/read\?/, { status: 400 })
      const h2 = rs.markIds([6], [card(6)])
      expect(eff(6, false, 0)).toBe(true)
      await outbox.flush()
      expect(eff(6, false, 0)).toBe(false)
      await expect(h2.settled()).resolves.toBe(false)
      h2.undo()
      expect(outbox.pendingLaneRecords()).toHaveLength(0)
      expect(outbox.pendingRead().size).toBe(0)
   })
})

describe("another tab's write (spec §5.4)", () => {
   const otherTab = (read: Record<string, [boolean, number, boolean]>): void => {
      localStorage.setItem("drr-outbox", JSON.stringify({ i: "inst-1", read, saved: [], lane: [] }))
      window.dispatchEvent(new StorageEvent("storage", { key: "drr-outbox" }))
   }

   it("moves the badges and readRev; the overlay follows the queue and asks for the counts", async () => {
      await boot()
      const want = vi.fn()
      state.onRefreshWanted(want)
      rs.mark([card(0), card(6)], true)
      expect(rs.feedUnread(0)).toBe(3)
      const rev = model.readRev()
      otherTab({ "2": [true, 0, false], "4": [true, 0, false], "6": [false, 0, false], "8": [true, 0, false] })
      expect(model.readRev()).toBeGreaterThan(rev)
      expect(rs.feedUnread(0)).toBe(2)
      expect([eff(2, false, 1_000), eff(4, false, 1_000)]).toEqual([true, true]) // its marks join
      expect(eff(6, true, 1_000)).toBe(false) // it re-marked 6 unread: the flag follows
      expect(eff(0, false, 0)).toBe(false) // ours left the queue unseen here: it falls back as a drop does
      expect(want).toHaveBeenCalledTimes(1) // and whoever sent it moved the counts: fetch them
   })

   it("a lane op whose record another tab's write removed lets its cards go, and its undo does nothing", async () => {
      await boot()
      const h = rs.markLane("f:0", 9, [card(0), card(2)], (_id, f) => f === 0)
      expect(eff(0, false, 0)).toBe(true)
      otherTab({})
      expect(outbox.pendingLaneRecords()).toHaveLength(0)
      expect(eff(0, false, 0)).toBe(false)
      h.undo()
      expect(outbox.pendingRead().size).toBe(0)
   })
})

// D122: every client-core transition is one flush. The probe is one
// effect over what effects.ts's listRows paints from; each run records what
// moved since the last: S = model.stateRev, R = model.readRev, V = model.saved.
describe("one flush per transition (D122)", () => {
   let saved: typeof import("./saved")
   let signals: typeof import("./signals")
   beforeEach(async () => {
      saved = await import("./saved") // its set follows the queue too
      signals = await import("./signals")
   })

   function probe(): string[] {
      const runs: string[] = []
      let last: readonly [number, number, readonly number[]] | null = null
      const halt = signals.effect(() => {
         const now = [model.stateRev(), model.readRev(), model.saved()] as const
         if (last !== null)
            runs.push(
               (now[0] !== last[0] ? "S" : "") + (now[1] !== last[1] ? "R" : "") + (now[2] !== last[2] ? "V" : ""),
            )
         last = now
      })
      const prev = stop
      stop = () => {
         halt()
         prev()
      }
      return runs
   }

   const otherTab = (v: unknown): void => {
      localStorage.setItem("drr-outbox", JSON.stringify(v))
      window.dispatchEvent(new StorageEvent("storage", { key: "drr-outbox" }))
   }

   it("a mark is one run", async () => {
      await boot()
      const runs = probe()
      rs.mark([card(0)], true)
      expect(runs).toEqual(["R"])
   })

   it("a read ack is one run, not three (counts, the overlay, the queue)", async () => {
      await boot()
      rs.mark([card(0)], true)
      const runs = probe()
      await outbox.flush()
      expect(runs).toEqual(["SR"])
   })

   it("a lane ack is one run", async () => {
      await boot()
      rs.markLane("all", 4, [card(4), card(2)], () => true)
      const runs = probe()
      await outbox.flush()
      expect(runs).toEqual(["SR"])
   })

   it("a saved ack is one run", async () => {
      await boot()
      saved.toggleSaved(0, { savedMode: false, pos: -1, feed: 0 })
      const runs = probe()
      await outbox.flush()
      expect(runs).toEqual(["SR"])
   })

   it("a drop is one run, not two", async () => {
      await boot()
      rs.mark([card(0)], true)
      const runs = probe()
      s.failNext(/^POST \/api\/read\?/, { status: 400 })
      await outbox.flush()
      expect(runs).toEqual(["R"])
   })

   it("a dropped lane op is one run", async () => {
      await boot()
      rs.markLane("all", 4, [card(4)], () => true)
      const runs = probe()
      s.failNext(/^POST \/api\/read\/lane/, { status: 404 })
      await outbox.flush()
      expect(runs).toEqual(["R"])
   })

   it("another tab's write is one run, not two (the overlay and the saved set)", async () => {
      await boot()
      const runs = probe()
      otherTab({ i: "inst-1", read: { "2": [true, 0, false] }, saved: [[4, true]], lane: [] })
      expect(runs).toEqual(["RV"])
      expect(model.saved()).toEqual([4])
   })

   it("an undo before the op was sent is one run", async () => {
      await boot()
      const h = rs.markLane("all", 4, [card(4)], () => true)
      const runs = probe()
      h.undo()
      expect(runs).toEqual(["R"])
   })

   it("an instance change is one run, whatever the queue held", async () => {
      await boot()
      rs.mark([card(0)], true)
      saved.toggleSaved(1, { savedMode: false, pos: -1, feed: 1 })
      const runs = probe()
      s.reimport()
      await refreshVia(state)
      expect(runs).toEqual(["SRV"])
      expect(outbox.pendingRead().size + outbox.pendingSaved().length).toBe(0)
   })
})

describe("the pills' own-mark subtraction (§6.5)", () => {
   it("counts read marks above an id recorded after `since`, filtered by the lane", async () => {
      await boot()
      const since = outbox.clock()
      rs.mark([card(6), card(8), card(3)], true)
      expect(rs.mark([card(7)], false)).toBe(1) // an unread mark above both pivots: never subtracted
      const feed0 = (_id: number, f: number) => f === 0
      expect(rs.ownMarksAbove(4, since, () => true)).toBe(2)
      expect(rs.ownMarksAbove(4, since, feed0)).toBe(2)
      expect(rs.ownMarksAbove(2, since, feed0)).toBe(2)
      expect(rs.ownMarksAbove(2, since, () => true)).toBe(3)
      expect(rs.ownMarksAbove(4, outbox.clock(), () => true)).toBe(0)
   })
})
