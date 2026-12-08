import { afterEach, beforeEach, describe, expect, it, vi } from "vitest"
import type { LaneRecord } from "./outbox"
import { FakeServer, type NewArticle } from "./testkit/fake-server"
import { refreshVia } from "./testkit/refresh"

// Fresh modules per test (outbox.ts and state.ts hold module state), a fake
// server behind the real transport, and the outbox's listeners torn down after.
let s: FakeServer
let state: typeof import("./state")
let outbox: typeof import("./outbox")
let stop: () => void = () => {}

// Feeds 0 and 1; ids 0..9, feed id % 2, all unread; id 2 hits "apple".
function fixture(): FakeServer {
   const f = new FakeServer().feed(0).feed(1).rule("apple")
   const cards: NewArticle[] = []
   for (let id = 0; id < 10; id++) cards.push({ f: id % 2, t: `Story ${id}`, hits: id === 2 ? ["apple"] : [] })
   f.commit(cards)
   return f
}

const stored = (): unknown => JSON.parse(localStorage.getItem("drr-outbox") ?? "null")
const sent = (): Array<[string, unknown]> => s.requests.map((r) => [`${r.method} ${r.url}`, r.body])
const e = (id: number, feed = id % 2, wasRead = false) => ({ id, feed, wasRead })

// Another tab's write: the stored queue, then the storage event it raises here.
function otherTab(v: unknown): void {
   localStorage.setItem("drr-outbox", JSON.stringify(v))
   window.dispatchEvent(new StorageEvent("storage", { key: "drr-outbox" }))
}

beforeEach(async () => {
   vi.resetModules()
   localStorage.clear()
   s = fixture()
   vi.stubGlobal("fetch", s.fetch)
   state = await import("./state")
   outbox = await import("./outbox")
})

afterEach(() => {
   stop()
   stop = () => {}
   vi.useRealTimers()
   vi.restoreAllMocks()
   vi.unstubAllGlobals()
})

// app.ts's order: outbox.init, then data.init.
async function boot(): Promise<void> {
   stop = outbox.init()
   await state.init({})
   state.bootDone()
   s.requests.length = 0
}

describe("recording (spec §5.4)", () => {
   it("stores exactly the spec's shape; a re-record keeps the original wasRead; a saved re-record moves to the end", async () => {
      await boot()
      outbox.recordRead([e(3), e(4)], true)
      outbox.recordRead([e(3, 1, true)], false)
      outbox.recordSaved(5, true)
      outbox.recordSaved(6, true)
      outbox.recordSaved(5, false)
      expect(stored()).toEqual({
         i: "inst-1",
         read: { "3": [false, 1, false], "4": [true, 0, false] },
         saved: [
            [6, true],
            [5, false],
         ],
         lane: [],
      })
      expect(outbox.clock()).toBe(5)
   })

   // D189: a read entry keeps its card's tier, for the badges under
   // a threshold; stored as a fourth element only when there is one.
   it("a read entry's tier persists as a fourth element, survives a reload, and a re-record without one keeps it", async () => {
      await boot()
      outbox.recordRead([{ ...e(3), tier: 0 }, { ...e(4), tier: null }, e(5)], true)
      outbox.recordRead([{ ...e(3, 1, true), tier: undefined }], false)
      expect(stored()).toMatchObject({
         read: { "3": [false, 1, false, 0], "4": [true, 0, false], "5": [true, 1, false] },
      })
      otherTab({
         i: "inst-1",
         read: { "6": [true, 0, false, 3], "7": [true, 1, false, 4], "8": [true, 0, false, "2"] },
         saved: [],
         lane: [],
      })
      outbox.recordRead([], true) // a record re-reads storage
      expect([...outbox.pendingRead()]).toEqual([
         [6, { read: true, feed: 0, wasRead: false, tier: 3 }],
         [7, { read: true, feed: 1, wasRead: false }],
         [8, { read: true, feed: 0, wasRead: false }],
      ])
   })

   it("a lane op deletes the read AND unread entries it covers, only ids ≤ upto, and keeps them on its record", async () => {
      await boot()
      outbox.recordRead([e(1), e(2)], true)
      outbox.recordRead([e(4, 0, true), e(8, 0, true)], false)
      const rec = outbox.recordLane({ lane: "f:0", upto: 6 }, (_id, feed) => feed === 0)
      expect([...rec.covered]).toEqual([
         [2, { read: true, feed: 0, wasRead: false }],
         [4, { read: false, feed: 0, wasRead: true }],
      ])
      expect([...outbox.pendingRead().keys()]).toEqual([1, 8])
      expect(outbox.pendingLaneRecords()).toEqual([rec])
      expect(stored()).toMatchObject({ lane: [{ lane: "f:0", upto: 6 }] })
   })

   // D189: a lane op carries the threshold it was made under, kept
   // in storage, sent in its body, and part of its identity.
   it("a lane op's threshold persists, survives a reload, rides its body and tells it from the untiered op", async () => {
      await boot()
      const rec = outbox.recordLane({ lane: "f:0", upto: 6, tier: 2 }, () => false)
      outbox.recordLane({ lane: "f:0", upto: 6 }, () => false)
      outbox.recordLane({ lane: "f:0", upto: 7, tier: 0 }, () => false)
      expect(stored()).toMatchObject({
         lane: [
            { lane: "f:0", upto: 6, tier: 2 },
            { lane: "f:0", upto: 6 },
            { lane: "f:0", upto: 7 },
         ],
      })
      // Another tab's copy of the same queue keeps our records, the tier telling the two f:0 ops apart.
      otherTab(stored())
      expect(outbox.pendingLaneRecords()[0]).toBe(rec)
      expect(outbox.pendingLaneRecords().map((r) => r.op)).toEqual([
         { lane: "f:0", upto: 6, tier: 2 },
         { lane: "f:0", upto: 6 },
         { lane: "f:0", upto: 7 },
      ])
      await outbox.flush()
      expect(sent().map(([, b]) => b)).toEqual([
         { lane: "f:0", upto: 6, tier: 2 },
         { lane: "f:0", upto: 6 },
         { lane: "f:0", upto: 7 },
      ])
   })

   it("a stored lane op's tier that is no threshold is dropped on load", async () => {
      localStorage.setItem(
         "drr-outbox",
         JSON.stringify({
            i: "inst-1",
            read: {},
            saved: [],
            lane: [
               { lane: "all", upto: 1, tier: 3 },
               { lane: "all", upto: 2, tier: 7 },
               { lane: "all", upto: 3, tier: "2" },
            ],
         }),
      )
      vi.spyOn(navigator, "onLine", "get").mockReturnValue(false)
      stop = outbox.init()
      expect(outbox.pendingLaneRecords().map((r) => r.op)).toEqual([
         { lane: "all", upto: 1, tier: 3 },
         { lane: "all", upto: 2 },
         { lane: "all", upto: 3 },
      ])
   })

   it("the outbox enforces ≤ upto even when covers says yes", async () => {
      await boot()
      outbox.recordRead([e(9)], true)
      const rec = outbox.recordLane({ lane: "all", upto: 5 }, () => true)
      expect(rec.covered.size).toBe(0)
      expect(outbox.pendingRead().has(9)).toBe(true)
   })
})

describe("flushing", () => {
   it("sends lane ops, then read, then unread, then saved — one request at a time — and empties storage", async () => {
      await boot()
      outbox.recordSaved(7, true)
      outbox.recordRead([e(3)], false)
      outbox.recordRead([e(1)], true)
      outbox.recordLane({ lane: "all", upto: 0 }, () => true)
      const held = s.hold(/^POST /)
      const done = outbox.flush()
      await vi.waitFor(() => expect(s.requests).toHaveLength(1))
      expect(outbox.flush()).toBeInstanceOf(Promise)
      await new Promise((r) => setTimeout(r, 10))
      expect(s.requests).toHaveLength(1)
      held.release()
      await done
      expect(sent()).toEqual([
         ["POST /api/read/lane?i=inst-1", { lane: "all", upto: 0 }],
         ["POST /api/read?i=inst-1", { ids: [1], read: true }],
         ["POST /api/read?i=inst-1", { ids: [3], read: false }],
         ["POST /api/saved?i=inst-1", { id: 7, saved: true }],
      ])
      expect(stored()).toBeNull()
      expect(outbox.inFlight()).toBeNull()
   })

   it("chunks reads at MAX_IDS_PER_POST ids, in id order", async () => {
      await boot()
      outbox.recordRead(
         Array.from({ length: outbox.MAX_IDS_PER_POST + 1 }, (_, k) => e(outbox.MAX_IDS_PER_POST - k)),
         true,
      )
      await outbox.flush()
      const bodies = s.requests.map((r) => r.body as { ids: number[] })
      expect(bodies.map((b) => b.ids.length)).toEqual([outbox.MAX_IDS_PER_POST, 1])
      expect(bodies[0].ids.slice(0, 3)).toEqual([0, 1, 2])
      expect(bodies[1].ids).toEqual([outbox.MAX_IDS_PER_POST])
   })

   it("a keepalive flush sends ONE request whose body fits KEEPALIVE_BODY_MAX", async () => {
      await boot()
      outbox.recordRead(
         Array.from({ length: 20_000 }, (_, k) => e(100_000 + k)),
         true,
      )
      await outbox.flush({ keepalive: true })
      expect(s.requests).toHaveLength(1)
      expect(s.requests[0].keepalive).toBe(true)
      const body = JSON.stringify(s.requests[0].body)
      expect(body.length).toBeLessThanOrEqual(outbox.KEEPALIVE_BODY_MAX)
      expect(body.length).toBeGreaterThan(outbox.KEEPALIVE_BODY_MAX - 10)
      const n = (s.requests[0].body as { ids: number[] }).ids.length
      expect(outbox.pendingRead().size).toBe(20_000 - n)
   })

   it("a 2xx applies the mark counts and the saved op in the same step (no saved flicker)", async () => {
      await boot()
      outbox.recordRead([e(0), e(2)], true)
      outbox.recordSaved(4, true)
      await outbox.flush()
      expect(state.db.feeds[0].unread).toBe(3)
      expect(state.db.watch.apple.unread).toBe(0)
      expect(state.db.saved).toEqual([4])
      expect(state.countsRgen()).toBe(s.rgen)
   })
})

describe("keep or drop (spec §5.4, RDR-11)", () => {
   const table: Array<[string, Parameters<FakeServer["failNext"]>[1], boolean]> = [
      ["408", { status: 408 }, true],
      ["409", { status: 409, body: '{"error":"busy"}' }, true],
      ["429", { status: 429 }, true],
      ["500", { status: 500 }, true],
      ["503", { status: 503 }, true],
      ["401 (session expired)", { status: 401 }, true],
      ["a non-JSON 200 (the login page)", { status: 200, contentType: "text/html", body: "<html>" }, true],
      ["a redirected 200", { status: 200, redirected: true, body: "{}" }, true],
      ["a network error", { network: true }, true],
      ["400", { status: 400, body: '{"error":"bad"}' }, false],
      ["404", { status: 404 }, false],
      ["412", { status: 412, body: '{"error":"instance"}' }, false],
      ["413", { status: 413 }, false],
   ]
   it.each(table)("%s → kept: %s", async (_name, fault, keep) => {
      await boot()
      const dropped = vi.fn()
      outbox.onDropped(dropped)
      outbox.recordRead([e(1)], true)
      s.failNext(/^POST \/api\/read\?/, fault)
      await outbox.flush()
      expect(outbox.pendingRead().has(1)).toBe(keep)
      expect(s.requests).toHaveLength(1)
      if (keep) expect(dropped).not.toHaveBeenCalled()
      else expect(dropped).toHaveBeenCalledWith({ kind: "read", ids: [1], read: true }, fault.status, [1])
   })

   // D230: a kept lane op whose attempt the server may have
   // applied is `lost`, so its undo can say the answer it settles with may not
   // name all the op changed. A refusal, an expired session or a fetch that
   // failed offline never reached the server.
   const lostTable: Array<[string, Parameters<FakeServer["failNext"]>[1], boolean]> = [
      ["a network error online", { network: true }, true],
      ["a 2xx whose body does not parse", { status: 200, body: "{" }, true],
      ["502", { status: 502 }, true],
      ["503", { status: 503 }, true],
      ["408", { status: 408 }, false],
      ["409", { status: 409, body: '{"error":"busy"}' }, false],
      ["429", { status: 429 }, false],
      ["401 (session expired)", { status: 401 }, false],
      ["a redirected 200", { status: 200, redirected: true, body: "{}" }, false],
   ]
   it.each(lostTable)("a lane op kept after %s is lost: %s (D230)", async (_name, fault, lost) => {
      await boot()
      const rec = outbox.recordLane({ lane: "f:0", upto: 9 }, (_id, f) => f === 0)
      expect(rec.lost).toBe(false)
      s.failNext(/^POST \/api\/read\/lane/, fault)
      await outbox.flush()
      expect(outbox.pendingLaneRecords()).toEqual([rec])
      expect(rec.lost).toBe(lost)
   })

   it("a lane op kept after a fetch that failed offline is not lost (D230)", async () => {
      await boot()
      const rec = outbox.recordLane({ lane: "f:0", upto: 9 }, (_id, f) => f === 0)
      vi.spyOn(navigator, "onLine", "get").mockReturnValue(false)
      s.failNext(/^POST \/api\/read\/lane/, { network: true })
      await outbox.flush()
      expect(outbox.pendingLaneRecords()).toEqual([rec])
      expect(rec.lost).toBe(false)
   })

   it("a 412 also asks for a refresh", async () => {
      await boot()
      const want = vi.fn()
      state.onRefreshWanted(want)
      outbox.recordSaved(1, true)
      s.failNext(/^POST \/api\/saved/, { status: 412 })
      await outbox.flush()
      expect(want).toHaveBeenCalledTimes(1)
      expect(outbox.pendingSaved()).toEqual([])
   })

   it("a dropped lane op re-inserts the entries it covered, unless the drop was a 412", async () => {
      await boot()
      outbox.recordRead([e(4, 0, true)], false)
      const rec = outbox.recordLane({ lane: "f:0", upto: 9 }, (_id, f) => f === 0)
      s.failNext(/^POST \/api\/read\/lane/, { status: 400 })
      s.hold(/^POST \/api\/read\?/)
      void outbox.flush()
      await expect(rec.settled()).resolves.toBeNull()
      expect([...outbox.pendingRead()]).toEqual([[4, { read: false, feed: 0, wasRead: true }]])

      outbox.recordRead([e(6, 0, true)], false)
      const rec2 = outbox.recordLane({ lane: "f:0", upto: 9 }, (_id, f) => f === 0)
      expect(rec2.covered.size).toBe(2)
   })

   it("a lane op dropped with 412 does not re-insert what it covered", async () => {
      await boot()
      outbox.recordRead([e(4, 0, true)], false)
      const rec = outbox.recordLane({ lane: "f:0", upto: 9 }, (_id, f) => f === 0)
      s.failNext(/^POST \/api\/read\/lane/, { status: 412 })
      await outbox.flush()
      await expect(rec.settled()).resolves.toBeNull()
      expect(outbox.pendingRead().size).toBe(0)
      expect(s.requests).toHaveLength(1) // the covered "mark unread" was not re-sent
   })

   it("ignores a 2xx that arrives after the outbox took another instance", async () => {
      await boot()
      const settled = vi.fn()
      outbox.onSettled(settled)
      outbox.recordRead([e(1)], true)
      const held = s.hold(/^POST /)
      const done = outbox.flush()
      await vi.waitFor(() => expect(s.requests).toHaveLength(1))
      outbox.adoptInstance("inst-9")
      held.release()
      await done
      expect(settled).not.toHaveBeenCalled()
      expect(state.db.feeds[1].unread).toBe(5)
   })

   it("a 412 that answers after the outbox took another instance neither drops nor asks for a refresh", async () => {
      await boot()
      const want = vi.fn()
      state.onRefreshWanted(want)
      const dropped = vi.fn()
      outbox.onDropped(dropped)
      outbox.recordRead([e(1)], true)
      const held = s.hold(/^POST /)
      const done = outbox.flush()
      await vi.waitFor(() => expect(s.requests).toHaveLength(1))
      outbox.adoptInstance("inst-9")
      s.failNext(/^POST \/api\/read\?/, { status: 412, body: '{"error":"instance"}' })
      held.release()
      await done
      expect(dropped).not.toHaveBeenCalled()
      expect(want).not.toHaveBeenCalled()
   })

   it("onSettled's cleared excludes an id re-recorded while its request was in flight", async () => {
      await boot()
      const settled = vi.fn()
      outbox.onSettled(settled)
      outbox.recordRead([e(1), e(3)], true)
      const held = s.hold(/^POST \/api\/read\?/)
      const done = outbox.flush()
      await vi.waitFor(() => expect(s.requests).toHaveLength(1))
      outbox.recordRead([e(3, 1, true)], false)
      held.release()
      await done
      expect(settled.mock.calls[0][0]).toEqual({ kind: "read", ids: [1, 3], read: true })
      expect(settled.mock.calls[0][2]).toEqual([1])
      expect(sent().at(-1)).toEqual(["POST /api/read?i=inst-1", { ids: [3], read: false }])
   })

   it("a star re-toggled while its POST is in flight survives the 2xx and is sent next", async () => {
      await boot()
      const queued: unknown[] = []
      outbox.onSettled(() => queued.push([...outbox.pendingSaved()]))
      outbox.recordSaved(1, true)
      const held = s.hold(/^POST \/api\/saved/)
      const done = outbox.flush()
      await vi.waitFor(() => expect(s.requests).toHaveLength(1))
      outbox.recordSaved(1, false)
      held.release()
      await done
      expect(queued[0]).toEqual([[1, false]])
      expect(sent()).toEqual([
         ["POST /api/saved?i=inst-1", { id: 1, saved: true }],
         ["POST /api/saved?i=inst-1", { id: 1, saved: false }],
      ])
      expect(state.db.saved).toEqual([])
   })
})

describe("drained (§5.3)", () => {
   it("is true at once on an empty queue", async () => {
      await boot()
      await expect(outbox.drained(10_000)).resolves.toBe(true)
      expect(s.requests).toHaveLength(0)
   })

   it("starts a round and is true once the queue is empty", async () => {
      await boot()
      outbox.recordRead([e(1)], true)
      await expect(outbox.drained(10_000)).resolves.toBe(true)
      expect(s.requests).toHaveLength(1)
   })

   it("is false as soon as the round stops on a kept error, not at its timeout", async () => {
      await boot()
      outbox.recordRead([e(1)], true)
      s.failNext(/^POST /, { status: 409 })
      const t0 = Date.now()
      await expect(outbox.drained(10_000)).resolves.toBe(false)
      expect(Date.now() - t0).toBeLessThan(1_000)
   })

   it("is false at once offline, sending nothing", async () => {
      await boot()
      outbox.recordRead([e(1)], true)
      vi.spyOn(navigator, "onLine", "get").mockReturnValue(false)
      await expect(outbox.drained(10_000)).resolves.toBe(false)
      expect(s.requests).toHaveLength(0)
   })

   it("is false at its timeout while the request hangs", async () => {
      await boot()
      outbox.recordRead([e(1)], true)
      const held = s.hold(/^POST /)
      await expect(outbox.drained(30)).resolves.toBe(false)
      held.release()
   })

   it("called while a keepalive round runs, it waits for that round and then drains the rest", async () => {
      await boot()
      outbox.recordRead([e(1)], true)
      outbox.recordSaved(2, true)
      const held = s.hold(/^POST /)
      const keepalive = outbox.flush({ keepalive: true })
      await vi.waitFor(() => expect(s.requests).toHaveLength(1))
      const d = outbox.drained(10_000)
      held.release()
      await keepalive
      await expect(d).resolves.toBe(true)
      expect(s.requests.map((r) => [r.url, r.keepalive ?? false])).toEqual([
         ["/api/read?i=inst-1", true],
         ["/api/saved?i=inst-1", false],
      ])
   })
})

describe("instances (§4.3)", () => {
   const foreign = { i: "old", read: { "1": [true, 1, false] }, saved: [[2, true]], lane: [{ lane: "all", upto: 5 }] }

   it("adoptInstance empties a queue persisted under another instance, then takes the new one", async () => {
      localStorage.setItem("drr-outbox", JSON.stringify(foreign))
      vi.spyOn(navigator, "onLine", "get").mockReturnValue(false)
      const held = s.hold(/^POST /)
      stop = outbox.init()
      const rec = outbox.pendingLaneRecords()[0]
      outbox.adoptInstance("inst-1")
      outbox.adoptInstance("inst-1")
      expect(outbox.pendingRead().size + outbox.pendingSaved().length + outbox.pendingLaneRecords().length).toBe(0)
      expect(stored()).toBeNull()
      await expect(rec.settled()).resolves.toBeNull()
      held.release()
   })

   it("at boot, the state install drops a foreign queue even while its first request is in flight", async () => {
      localStorage.setItem("drr-outbox", JSON.stringify(foreign))
      const held = s.hold(/^POST /)
      stop = outbox.init()
      await vi.waitFor(() => expect(s.requests).toHaveLength(1))
      expect(s.requests[0].url).toBe("/api/read/lane?i=old")
      await state.init({})
      expect(outbox.pendingRead().size).toBe(0)
      held.release()
      await outbox.inFlight()
      expect(outbox.pendingRead().size).toBe(0)
      expect(stored()).toBeNull()
   })

   it("keeps a queue persisted under the instance the state names, and sends it under that i before the state arrives", async () => {
      localStorage.setItem("drr-outbox", JSON.stringify({ ...foreign, i: "inst-1" }))
      stop = outbox.init()
      await state.init({})
      await outbox.inFlight()
      expect(sent().map(([u]) => u)).toEqual([
         "POST /api/read/lane?i=inst-1",
         "GET /api/state",
         "POST /api/read?i=inst-1",
         "POST /api/saved?i=inst-1",
      ])
   })

   it("a later instance change empties the queue and settles its lane records with null", async () => {
      await boot()
      s.failNext(/^POST /, { status: 409 }, 10)
      outbox.recordRead([e(1)], true)
      const rec = outbox.recordLane({ lane: "all", upto: 0 }, () => true)
      await outbox.flush()
      s.reimport()
      await refreshVia(state)
      expect(outbox.pendingLaneRecords()).toHaveLength(0)
      await expect(rec.settled()).resolves.toBeNull()
      outbox.recordRead([e(1)], true)
      expect(stored()).toMatchObject({ i: "inst-2" })
   })

   it("an install takes a queue another tab already wrote under the new instance instead of erasing it", async () => {
      await boot()
      outbox.recordRead([e(1)], true)
      s.reimport()
      const theirs = { i: "inst-2", read: { "3": [true, 1, false] }, saved: [], lane: [] }
      localStorage.setItem("drr-outbox", JSON.stringify(theirs))
      await refreshVia(state)
      expect([...outbox.pendingRead().keys()]).toEqual([3])
      expect(stored()).toEqual(theirs)
   })

   it("after an instance change, another tab's write never re-queues the old instance's batch in flight", async () => {
      await boot()
      outbox.recordRead([e(1)], true)
      const held = s.hold(/^POST /)
      const done = outbox.flush()
      await vi.waitFor(() => expect(s.requests).toHaveLength(1))
      s.reimport()
      await refreshVia(state)
      otherTab({ i: "inst-2", read: { "5": [true, 1, false] }, saved: [], lane: [] })
      expect([...outbox.pendingRead().keys()]).toEqual([5])
      held.release()
      await done
      expect(sent().at(-1)).toEqual(["POST /api/read?i=inst-2", { ids: [5], read: true }])
   })
})

describe("storage and other tabs", () => {
   it("keeps flushing from memory when storage refuses the write (RDR-12)", async () => {
      await boot()
      vi.spyOn(Storage.prototype, "setItem").mockImplementation(() => {
         throw new DOMException("full", "QuotaExceededError")
      })
      outbox.recordRead([e(1)], true)
      outbox.recordRead([e(3)], true)
      expect([...outbox.pendingRead().keys()]).toEqual([1, 3])
      await outbox.flush()
      expect(sent()).toEqual([["POST /api/read?i=inst-1", { ids: [1, 3], read: true }]])
   })

   it("a refused write removes the stored queue, so a reload cannot resend what memory superseded", async () => {
      await boot()
      outbox.recordRead([e(1)], true)
      expect(stored()).toMatchObject({ read: { "1": [true, 1, false] } })
      vi.spyOn(Storage.prototype, "setItem").mockImplementation(() => {
         throw new DOMException("full", "QuotaExceededError")
      })
      outbox.recordRead([e(1)], false)
      expect(stored()).toBeNull()
      expect(outbox.pendingRead().get(1)).toEqual({ read: false, feed: 1, wasRead: false })
   })

   it("a storage event from another tab reloads the queue and is announced", async () => {
      await boot()
      outbox.recordRead([e(1)], true)
      const { onChange } = await import("./signals") // the same module instance as outbox's, after resetModules
      const changed = vi.fn()
      const halt = onChange(() => outbox.revision(), changed)
      const rev = outbox.revision()
      otherTab({ i: "inst-1", read: { "1": [true, 1, false], "9": [true, 1, false] }, saved: [], lane: [] })
      halt()
      expect([...outbox.pendingRead().keys()]).toEqual([1, 9])
      expect(changed).toHaveBeenCalledTimes(1)
      expect(outbox.revision()).toBe(rev + 1)
   })

   // D122: revision() is the queue's one change signal, and each transition
   // moves it once, its own listeners (onSettled, onDropped) included in the step.
   it("revision() is a signal that moves once per record, ack, drop, cancel and instance taken", async () => {
      await boot()
      const { onChange } = await import("./signals")
      const seen: Array<[number, number]> = [] // [revision, pending read entries] as each change is heard
      const halt = onChange(
         () => outbox.revision(),
         (rev) => void seen.push([rev, outbox.pendingRead().size]),
      )
      const settled: number[] = []
      outbox.onSettled(() => void settled.push(outbox.revision()))
      const r0 = outbox.revision()
      outbox.recordRead([e(1)], true)
      await outbox.flush()
      outbox.recordRead([e(3)], true)
      s.failNext(/^POST \/api\/read\?/, { status: 400 })
      await outbox.flush()
      outbox.cancelLane(outbox.recordLane({ lane: "all", upto: 0 }, () => true))
      outbox.adoptInstance("inst-9")
      halt()
      expect(settled).toEqual([r0 + 1]) // the ack's listener runs inside its step, before the move
      expect(seen).toEqual([
         [r0 + 1, 1], // record
         [r0 + 2, 0], // ack
         [r0 + 3, 1], // record
         [r0 + 4, 0], // drop
         [r0 + 5, 0], // record (lane)
         [r0 + 6, 0], // cancel
         [r0 + 7, 0], // instance
      ])
   })

   const records: Array<[string, () => unknown]> = [
      ["recordRead", () => outbox.recordRead([e(3)], true)],
      ["recordLane", () => outbox.recordLane({ lane: "all", upto: 0 }, () => false)],
      ["recordSaved", () => outbox.recordSaved(2, true)],
   ]
   it.each(records)("%s re-reads storage first, so another tab's record survives its write", async (_n, record) => {
      await boot()
      outbox.recordRead([e(1)], true)
      localStorage.setItem(
         "drr-outbox",
         JSON.stringify({ i: "inst-1", read: { "1": [true, 1, false], "7": [true, 1, false] }, saved: [], lane: [] }),
      )
      record()
      expect(stored()).toMatchObject({ read: { "7": [true, 1, false] } })
   })

   it("another tab's write while a read batch is in flight keeps that batch's ids queued until its 2xx", async () => {
      await boot()
      outbox.recordRead([e(1), e(3)], true)
      const held = s.hold(/^POST /)
      const done = outbox.flush()
      await vi.waitFor(() => expect(s.requests).toHaveLength(1))
      otherTab({ i: "inst-1", read: { "7": [true, 1, false] }, saved: [], lane: [] })
      expect([...outbox.pendingRead().keys()].sort((a, b) => a - b)).toEqual([1, 3, 7])
      held.release()
      await done
      expect(sent().map(([, b]) => b)).toEqual([
         { ids: [1, 3], read: true },
         { ids: [7], read: true },
      ])
      expect(outbox.pendingRead().size).toBe(0)
   })

   it("another tab's write while a lane op is in flight keeps that op until its 2xx", async () => {
      await boot()
      const rec = outbox.recordLane({ lane: "all", upto: 3 }, () => true)
      const held = s.hold(/^POST /)
      const done = outbox.flush()
      await vi.waitFor(() => expect(s.requests).toHaveLength(1))
      otherTab({ i: "inst-1", read: {}, saved: [], lane: [] })
      expect(outbox.pendingLaneRecords()).toEqual([rec])
      held.release()
      await done
      await expect(rec.settled()).resolves.toMatchObject({ changed: [0, 1, 2, 3] })
   })

   it("another tab's write while a saved op is in flight keeps that op queued until its 2xx", async () => {
      await boot()
      outbox.recordSaved(2, true)
      const held = s.hold(/^POST /)
      const done = outbox.flush()
      await vi.waitFor(() => expect(s.requests).toHaveLength(1))
      otherTab({ i: "inst-1", read: {}, saved: [[4, true]], lane: [] })
      expect(outbox.pendingSaved()).toEqual([
         [2, true],
         [4, true],
      ])
      held.release()
      await done
      expect(state.db.saved).toEqual([2, 4])
   })

   it("a queue another tab wrote under another instance is never taken: nothing of it is queued or sent here", async () => {
      await boot()
      const theirs = JSON.stringify({ i: "other", read: { "9": [true, 1, false] }, saved: [], lane: [] })
      localStorage.setItem("drr-outbox", theirs)
      window.dispatchEvent(new StorageEvent("storage", { key: "drr-outbox" }))
      expect(outbox.pendingRead().size).toBe(0)
      await outbox.flush()
      expect(s.requests).toHaveLength(0)
      expect(localStorage.getItem("drr-outbox")).toBe(theirs)
      outbox.recordRead([e(1)], true)
      expect(stored()).toEqual({ i: "inst-1", read: { "1": [true, 1, false] }, saved: [], lane: [] })
   })
})

// An op that covers a read entry already in flight takes it over: a later
// record's reload must not put the in-flight entry back in the queue, or a
// kept failure of that request would send it again after the op and undo the
// op's read on the server (D167 review; lane ops had the same edge).
describe("an op covering a read entry in flight (D167)", () => {
   async function coverInFlight(record: () => LaneRecord): Promise<LaneRecord> {
      await boot()
      outbox.recordRead([e(4, 0, true)], false) // Y = 4: unread, in flight below
      const held = s.hold(/^POST \/api\/read\?/)
      const done = outbox.flush()
      await vi.waitFor(() => expect(s.requests).toHaveLength(1))
      const rec = record()
      expect([...rec.covered.keys()]).toEqual([4])
      outbox.recordRead([e(1)], true) // a later record: its reload takes storage, which no longer holds Y
      expect([...outbox.pendingRead().keys()]).toEqual([1])
      s.failNext(/^POST \/api\/read\?/, { status: 409 }) // kept
      held.release()
      await done
      expect([...outbox.pendingRead().keys()]).toEqual([1])
      s.requests.length = 0
      await outbox.flush()
      return rec
   }

   it("an id-set op: the op's read is the last word on Y", async () => {
      await coverInFlight(() => outbox.recordIds([4, 6]))
      expect(sent()).toEqual([
         ["POST /api/read?i=inst-1", { ids: [4, 6], read: true }],
         ["POST /api/read?i=inst-1", { ids: [1], read: true }],
      ])
      expect(s.articles.find((a) => a.id === 4)?.read).toBe(true)
   })

   it("a lane op: the same", async () => {
      await coverInFlight(() => outbox.recordLane({ lane: "f:0", upto: 9 }, (_id, f) => f === 0))
      expect(sent()).toEqual([
         ["POST /api/read/lane?i=inst-1", { lane: "f:0", upto: 9 }],
         ["POST /api/read?i=inst-1", { ids: [1], read: true }],
      ])
      expect(s.articles.find((a) => a.id === 4)?.read).toBe(true)
   })
})

describe("triggers and cancel", () => {
   it("flushes 1 s after the last record", async () => {
      await boot()
      vi.useFakeTimers()
      outbox.recordRead([e(1)], true)
      await vi.advanceTimersByTimeAsync(999)
      expect(s.requests).toHaveLength(0)
      await vi.advanceTimersByTimeAsync(1)
      expect(s.requests).toHaveLength(1)
   })

   it("pagehide and a hidden page flush with keepalive; online flushes", async () => {
      await boot()
      s.failNext(/^POST /, { status: 409 }, 2)
      outbox.recordRead([e(1)], true)
      window.dispatchEvent(new Event("pagehide"))
      await outbox.inFlight()
      vi.spyOn(document, "visibilityState", "get").mockReturnValue("hidden")
      document.dispatchEvent(new Event("visibilitychange"))
      await outbox.inFlight()
      window.dispatchEvent(new Event("online"))
      await outbox.inFlight()
      expect(s.requests.map((r) => r.keepalive ?? false)).toEqual([true, true, false])
      expect(outbox.pendingRead().size).toBe(0)
   })

   it("cancelLane removes an unsent op and restores what it covered; an op in flight cannot be cancelled", async () => {
      await boot()
      outbox.recordRead([e(4, 0, true)], false)
      const rec = outbox.recordLane({ lane: "f:0", upto: 9 }, (_id, f) => f === 0)
      expect(outbox.cancelLane(rec)).toBe(true)
      await expect(rec.settled()).resolves.toBeNull()
      expect([...outbox.pendingRead().keys()]).toEqual([4])
      expect(stored()).toMatchObject({ lane: [] })

      const rec2 = outbox.recordLane({ lane: "all", upto: 9 }, () => true)
      const held = s.hold(/^POST /)
      const done = outbox.flush()
      await vi.waitFor(() => expect(s.requests).toHaveLength(1))
      expect(outbox.cancelLane(rec2)).toBe(false)
      held.release()
      await done
      await expect(rec2.settled()).resolves.toMatchObject({ changed: [0, 1, 2, 3, 4, 5, 6, 7, 8, 9] })
   })

   it("restoring what a lane op covered keeps a mark recorded since", async () => {
      await boot()
      outbox.recordRead([e(4, 0, true)], false)
      const rec = outbox.recordLane({ lane: "f:0", upto: 9 }, (_id, f) => f === 0)
      outbox.recordRead([e(4, 0, false)], true)
      expect(outbox.cancelLane(rec)).toBe(true)
      expect(outbox.pendingRead().get(4)).toEqual({ read: true, feed: 0, wasRead: false })
   })
})

// D167: a digest edition's "mark these read" is an id-set op, {ids}, in
// the lane queue: recorded, covered, persisted, flushed, cancelled and answered
// as a lane op is, its request POST /api/read {ids, read: true} sent alone, so
// its answer is its own.
describe("an id-set op (D167)", () => {
   it("covers the queued entries of exactly its ids, read and unread, keeps them on its record and persists as {ids}", async () => {
      await boot()
      outbox.recordRead([e(1), e(8)], true)
      outbox.recordRead([e(4, 0, true), e(9, 1, true)], false)
      const rec = outbox.recordIds([8, 4, 6, 4])
      expect(rec.op).toEqual({ ids: [4, 6, 8] })
      expect([...rec.covered]).toEqual([
         [4, { read: false, feed: 0, wasRead: true }],
         [8, { read: true, feed: 0, wasRead: false }],
      ])
      expect([...outbox.pendingRead().keys()]).toEqual([1, 9])
      expect(outbox.pendingLaneRecords()).toEqual([rec])
      expect(stored()).toMatchObject({ lane: [{ ids: [4, 6, 8] }] })
   })

   it("is sent alone, in the lane queue's order and before the read entries, as POST /api/read with read true", async () => {
      await boot()
      outbox.recordRead([e(3)], true)
      outbox.recordLane({ lane: "all", upto: 0 }, () => true)
      const rec = outbox.recordIds([7, 5])
      await outbox.flush()
      expect(sent()).toEqual([
         ["POST /api/read/lane?i=inst-1", { lane: "all", upto: 0 }],
         ["POST /api/read?i=inst-1", { ids: [5, 7], read: true }],
         ["POST /api/read?i=inst-1", { ids: [3], read: true }],
      ])
      await expect(rec.settled()).resolves.toMatchObject({ changed: [5, 7] })
      expect(stored()).toBeNull()
   })

   it("a keepalive round sends it whole", async () => {
      await boot()
      outbox.recordIds([2, 4])
      await outbox.flush({ keepalive: true })
      expect(s.requests.map((r) => [r.body, r.keepalive])).toEqual([[{ ids: [2, 4], read: true }, true]])
   })

   it("loads from storage beside the lane ops, skipping a malformed one, and sends it under the stored i", async () => {
      localStorage.setItem(
         "drr-outbox",
         JSON.stringify({
            i: "inst-1",
            read: {},
            saved: [],
            lane: [{ ids: [3, 1] }, { ids: [-1] }, { ids: "x" }, { ids: [] }, { lane: "all", upto: 0 }],
         }),
      )
      stop = outbox.init()
      expect(outbox.pendingLaneRecords().map((r) => r.op)).toEqual([{ ids: [1, 3] }, { lane: "all", upto: 0 }])
      await outbox.inFlight()
      expect(sent()).toEqual([
         ["POST /api/read?i=inst-1", { ids: [1, 3], read: true }],
         ["POST /api/read/lane?i=inst-1", { lane: "all", upto: 0 }],
      ])
   })

   it("another tab's write keeps our record (its covered entries and its waiters) while the op is queued", async () => {
      await boot()
      outbox.recordRead([e(2)], true)
      const rec = outbox.recordIds([2, 3])
      otherTab({ i: "inst-1", read: { "7": [true, 1, false] }, saved: [], lane: [{ ids: [2, 3] }] })
      expect(outbox.pendingLaneRecords()).toEqual([rec])
      expect([...rec.covered.keys()]).toEqual([2])
      await outbox.flush()
      await expect(rec.settled()).resolves.toMatchObject({ changed: [2, 3] })
   })

   it("cancelLane removes it unsent and restores what it covered; a dropped one re-inserts them", async () => {
      await boot()
      outbox.recordRead([e(4, 0, true)], false)
      const rec = outbox.recordIds([4, 6])
      expect(outbox.cancelLane(rec)).toBe(true)
      await expect(rec.settled()).resolves.toBeNull()
      expect([...outbox.pendingRead().keys()]).toEqual([4])
      expect(stored()).toMatchObject({ lane: [] })

      const rec2 = outbox.recordIds([4])
      s.failNext(/^POST \/api\/read\?/, { status: 400 })
      await outbox.flush()
      await expect(rec2.settled()).resolves.toBeNull()
      expect(sent().map(([, b]) => b)).toEqual([
         { ids: [4], read: true },
         { ids: [4], read: false },
      ])
   })
})
