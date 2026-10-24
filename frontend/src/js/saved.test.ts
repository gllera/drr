// ★ Saved over the real state.ts, outbox.ts and transport, against the fake
// server (step-5 design §5.4). Fresh modules per test: state, outbox and saved
// hold module state.
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest"
import { FakeServer, type NewArticle } from "./testkit/fake-server"
import { refreshVia } from "./testkit/refresh"

let s: FakeServer
let saved: typeof import("./saved")
let state: typeof import("./state")
let outbox: typeof import("./outbox")
let model: typeof import("./model")
let signals: typeof import("./signals")
let stop: () => void = () => {}

// Feed 0, ids 0..5; the server's saved list is 4, then 1, then 3 (save order,
// not id order).
function fixture(): FakeServer {
   const f = new FakeServer().feed(0)
   const cards: NewArticle[] = []
   for (let id = 0; id < 6; id++) cards.push({ f: 0, t: `Story ${id}` })
   f.commit(cards)
   for (const id of [4, 1, 3]) f.setSaved(id, true)
   f.requests.length = 0
   return f
}

beforeEach(async () => {
   vi.resetModules()
   localStorage.clear()
   s = fixture()
   vi.stubGlobal("fetch", s.fetch)
   saved = await import("./saved")
   state = await import("./state")
   outbox = await import("./outbox")
   model = await import("./model")
   signals = await import("./signals")
})

afterEach(() => {
   stop()
   stop = () => {}
   vi.useRealTimers()
   vi.unstubAllGlobals()
})

async function boot(): Promise<void> {
   stop = outbox.init()
   await state.init({})
   state.bootDone()
   s.requests.length = 0
}

const off = { savedMode: false, pos: -1, feed: -1 }

describe("replaySaved (spec §5.3)", () => {
   it("appends a save the list lacks, keeps a save already there in place, removes an unsave", () => {
      expect(saved.replaySaved([4, 1, 3], [])).toEqual([4, 1, 3])
      expect(saved.replaySaved([4, 1, 3], [[0, true]])).toEqual([4, 1, 3, 0])
      expect(saved.replaySaved([4, 1, 3], [[4, true]])).toEqual([4, 1, 3])
      expect(saved.replaySaved([4, 1, 3], [[1, false]])).toEqual([4, 3])
      expect(saved.replaySaved([4, 1, 3], [[9, false]])).toEqual([4, 1, 3])
      expect(
         saved.replaySaved(
            [4, 1, 3],
            [
               [4, false],
               [4, true],
            ],
         ),
      ).toEqual([1, 3, 4])
   })

   it("is pure: the base list is never written", () => {
      const base = [4, 1, 3]
      saved.replaySaved(base, [[1, false]])
      expect(base).toEqual([4, 1, 3])
   })
})

describe("the published set", () => {
   it("is the server's saved list once the state is installed, in save order", async () => {
      expect(model.saved()).toEqual([])
      await boot()
      expect(model.saved()).toEqual([4, 1, 3])
      expect(saved.savedOrder()).toEqual([4, 1, 3])
      expect(saved.savedCount()).toBe(3)
      expect([saved.isSaved(4), saved.isSaved(0), saved.isSaved(2)]).toEqual([true, false, false])
   })

   it("a toggle records the op, republishes the set and model.savedToggle in one flush, and sends nothing yet", async () => {
      await boot()
      const seen: Array<[readonly number[], { chron: number; on: boolean } | null]> = []
      const halt = signals.effect(() => void seen.push([model.saved(), model.savedToggle()]))
      expect(saved.toggleSaved(0, off)).toBe(true)
      halt()
      expect(seen.at(-1)).toEqual([[4, 1, 3, 0], { chron: 0, on: true }])
      expect(seen).toHaveLength(2) // one flush for both atoms
      expect(outbox.pendingSaved()).toEqual([[0, true]])
      expect(s.requests).toEqual([])
      expect(saved.toggleSaved(1, off)).toBe(false)
      expect(model.saved()).toEqual([4, 3, 0])
      expect(model.savedToggle()).toEqual({ chron: 1, on: false })
   })

   it("an acknowledged save never drops the star, even under an older state (no flicker, §15 #6)", async () => {
      await boot()
      saved.toggleSaved(0, off)
      const stale = state.db
      await outbox.flush()
      expect(outbox.pendingSaved()).toEqual([])
      expect(model.saved()).toEqual([4, 1, 3, 0]) // the ack landed on state.db.saved in the same step
      expect(state.db).toBe(stale) // an in-place apply, not a refetch
      await refreshVia(state)
      expect(model.saved()).toEqual([4, 1, 3, 0])
   })

   it("follows a state that carries another device's saves", async () => {
      await boot()
      s.setSaved(5, true)
      s.setSaved(4, false)
      await refreshVia(state)
      expect(model.saved()).toEqual([1, 3, 5])
   })

   it("follows another tab's queued op (the outbox's storage event)", async () => {
      await boot()
      localStorage.setItem("drr-outbox", JSON.stringify({ i: "inst-1", read: {}, saved: [[2, true]], lane: [] }))
      window.dispatchEvent(new StorageEvent("storage", { key: "drr-outbox" }))
      expect(model.saved()).toEqual([4, 1, 3, 2])
   })

   it("an instance change republishes the new instance's list, and the old queue's ops are gone", async () => {
      await boot()
      saved.toggleSaved(0, off)
      s.reimport()
      s.setSaved(1, false)
      await refreshVia(state)
      expect(model.saved()).toEqual([4, 3])
   })
})

describe("the queue arithmetic and the unsave-of-current ghost", () => {
   it("steps by save index and counts the saves still ahead", async () => {
      await boot()
      expect([saved.savedNeighbor(4, "older"), saved.savedNeighbor(4, "newer")]).toEqual([-1, 1])
      expect([saved.savedNeighbor(1, "older"), saved.savedNeighbor(1, "newer")]).toEqual([4, 3])
      expect([saved.savedNeighbor(3, "newer"), saved.savedNeighbor(2, "newer")]).toEqual([-1, -1])
      expect([saved.savedAhead(4), saved.savedAhead(1), saved.savedAhead(3), saved.savedAhead(2)]).toEqual([2, 1, 0, 0])
   })

   it("keeps answering for the article just unsaved on screen in ★ Saved, until a landing clears it", async () => {
      await boot()
      saved.toggleSaved(1, { savedMode: true, pos: 1, feed: 0 })
      expect(saved.isSaved(1)).toBe(false)
      expect([saved.savedNeighbor(1, "older"), saved.savedNeighbor(1, "newer"), saved.savedAhead(1)]).toEqual([4, 3, 1])
      saved.clearSavedGhost()
      expect([saved.savedNeighbor(1, "older"), saved.savedNeighbor(1, "newer"), saved.savedAhead(1)]).toEqual([
         -1, -1, 0,
      ])
   })

   it("leaves no ghost outside ★ Saved, for another article, or once the article is saved again", async () => {
      await boot()
      saved.toggleSaved(1, { savedMode: false, pos: 1, feed: 0 })
      expect(saved.savedNeighbor(1, "older")).toBe(-1)
      saved.toggleSaved(1, off)
      saved.toggleSaved(3, { savedMode: true, pos: 4, feed: 0 })
      expect(saved.savedNeighbor(3, "older")).toBe(-1)
      saved.toggleSaved(4, { savedMode: true, pos: 4, feed: 0 })
      expect(saved.savedNeighbor(4, "newer")).toBe(1)
      saved.toggleSaved(4, { savedMode: true, pos: 4, feed: 0 })
      // Saved again before the unsave was sent: a member at its old place, no ghost.
      expect(saved.isSaved(4)).toBe(true)
      expect(saved.savedOrder()).toEqual([4, 1])
      saved.toggleSaved(4, off) // unsaved again, not on screen: no slot survives from the first time
      expect(saved.savedNeighbor(4, "newer")).toBe(-1)
   })
})

describe("a save's feed (D84)", () => {
   // Feed 1, ids 6 and 7, beside the fixture's feed 0.
   async function twoFeeds(): Promise<void> {
      s.feed(1).commit([{ f: 1 }, { f: 1 }])
      await boot()
   }

   it("reads the state's saved/sf pair; a save made here counts for its feed at once, before any state", async () => {
      await twoFeeds()
      expect([saved.savedFeed(4), saved.savedFeed(1), saved.savedFeed(6), saved.savedFeed(99)]).toEqual([0, 0, -1, -1])
      expect([saved.savedCountOf(0), saved.savedCountOf(1), saved.savedCountOf(-1)]).toEqual([3, 0, 0])
      expect(saved.toggleSaved(6, { savedMode: false, pos: -1, feed: 1 })).toBe(true)
      expect([saved.savedFeed(6), saved.savedCountOf(1), saved.savedCountOf(0)]).toEqual([1, 1, 3])
      expect(s.requests).toEqual([]) // nothing asked: the toggle carried the feed
   })

   it("an unsave then a re-save keeps the feed, even when the re-save cannot name it", async () => {
      await twoFeeds()
      saved.toggleSaved(6, { savedMode: false, pos: -1, feed: 1 })
      expect(saved.toggleSaved(6, { savedMode: false, pos: -1, feed: -1 })).toBe(false)
      expect([saved.savedCountOf(1), saved.savedFeed(6)]).toEqual([0, 1])
      expect(saved.toggleSaved(6, { savedMode: false, pos: -1, feed: -1 })).toBe(true)
      expect([saved.savedCountOf(1), saved.savedFeed(6)]).toEqual([1, 1])
   })

   it("a save whose feed was unknown is counted under −1 until a state carries its sf", async () => {
      await twoFeeds()
      saved.toggleSaved(7, { savedMode: false, pos: -1, feed: -1 })
      expect([saved.savedFeed(7), saved.savedCountOf(1), saved.savedCountOf(-1)]).toEqual([-1, 0, 1])
      await outbox.flush() // the ack lands on the pair with −1 (state.applySavedOp)
      expect([saved.savedFeed(7), state.db.sf]).toEqual([-1, [0, 0, 0, -1]])
      await refreshVia(state)
      expect([saved.savedFeed(7), saved.savedCountOf(1), saved.savedCountOf(-1)]).toEqual([1, 1, 0])
   })

   it("an instance change forgets this session's feeds: the new instance's ids are other articles", async () => {
      await twoFeeds()
      saved.toggleSaved(6, { savedMode: false, pos: -1, feed: 1 })
      s.reimport()
      await refreshVia(state)
      expect([model.saved(), saved.savedFeed(6), saved.savedCountOf(1)]).toEqual([[4, 1, 3], -1, 0])
   })
})
