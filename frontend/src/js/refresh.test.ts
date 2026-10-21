import { afterEach, beforeEach, describe, expect, it, vi } from "vitest"
import { API_VERSION } from "./format.gen"
import { FakeServer, type NewArticle } from "./testkit/fake-server"
import { API_TIMEOUT_MS, BUSY_STUCK_MS, DRAIN_WAIT_MS } from "./timing"

// refresh.ts over the REAL transport, state and outbox, behind the fake server
// (step-5 design §13.1). nav is the one module mocked: refresh.ts calls only
// onStoreRefreshed, whose contract (design §3.3, §7.8) is synchronous — it
// reconciles and STARTS the view's newer page without returning it. Cases that
// need that page give the mock a real state.listPage to start.
const nav = vi.hoisted(() => ({ onStoreRefreshed: vi.fn((): void => {}) }))
vi.mock("./nav", () => nav)

let s: FakeServer
let refresh: typeof import("./refresh")
let data: typeof import("./data")
let state: typeof import("./state")
let outbox: typeof import("./outbox")
let model: typeof import("./model")
let stopOutbox: () => void = () => {}

// Feeds 0 and 1, ids 0..5, all unread.
function fixture(): FakeServer {
   const f = new FakeServer().feed(0, { tag: "news" }).feed(1)
   const cards: NewArticle[] = []
   for (let id = 0; id < 6; id++) cards.push({ f: id % 2, t: `Story ${id}` })
   f.commit(cards)
   return f
}

// app's guardBg, reduced to what the poll relies on: one holder at a time, a
// busy mutex skips. `held` is what the budget cases watch.
let held = false
const exclusive = async (fn: () => Promise<void>): Promise<boolean> => {
   if (held) return false
   held = true
   try {
      await fn()
   } finally {
      held = false
   }
   return true
}

const polls = (): number => s.requests.filter((r) => r.method === "GET" && r.url === "/api/state").length

// init() wires listeners on the SHARED jsdom window/document with no teardown,
// so each test records what its module instance registers and removes it in
// afterEach; the heartbeat interval needs no cleanup (the fake-timer swap
// orphans it, and real-timer cases never reach 300 s).
type Recorded = { target: EventTarget; type: string; handler: EventListenerOrEventListenerObject }
let recorded: Recorded[] = []
const recordListeners = (target: EventTarget) => {
   const original = target.addEventListener.bind(target)
   vi.spyOn(target, "addEventListener").mockImplementation((type, handler, opts) => {
      if (handler) recorded.push({ target, type, handler })
      original(type, handler, opts)
   })
}

beforeEach(async () => {
   recorded = []
   recordListeners(document)
   recordListeners(window)
   vi.resetModules()
   localStorage.clear()
   nav.onStoreRefreshed.mockReset()
   held = false
   s = fixture()
   vi.stubGlobal("fetch", s.fetch)
   model = await import("./model")
   state = await import("./state")
   data = await import("./data")
   outbox = await import("./outbox")
   refresh = await import("./refresh")
   stopOutbox = outbox.init()
   await data.init({})
   data.bootDone()
   s.requests.length = 0
})

afterEach(() => {
   stopOutbox()
   vi.useRealTimers()
   vi.unstubAllGlobals()
   // Restores the addEventListener recorders and any per-test getter spy
   // (visibilityState, navigator.onLine); the hoisted vi.fn mock is unaffected.
   vi.restoreAllMocks()
   for (const { target, type, handler } of recorded) target.removeEventListener(type, handler)
})

describe("refreshNow — one conditional GET /api/state", () => {
   it("sends the resident ETag; a 304 changes nothing and returns ''", async () => {
      refresh.init(exclusive)
      const etag = s.etag()
      expect(await refresh.refreshNow()).toBe("")
      expect(s.requests).toEqual([{ method: "GET", url: "/api/state", ifNoneMatch: etag }])
      expect(nav.onStoreRefreshed).not.toHaveBeenCalled()
      expect(model.snapshot()).toBe(0)
   })

   it("a higher gen is a replacement: nav reconciles, then the snapshot publishes, grown by last_id (D36)", async () => {
      const order: string[] = []
      nav.onStoreRefreshed.mockImplementation(() => void order.push(`reconcile@${model.snapshot()}`))
      refresh.init(exclusive)
      s.commit([{ f: 0, t: "Story 6" }])
      expect(await refresh.refreshNow()).toBe("")
      expect(order).toEqual(["reconcile@0"]) // reconciled BEFORE the publish (D2)
      expect(model.snapshot()).toBe(1)
      expect(model.storeGrown()).toBe(1)
      expect(data.lastId()).toBe(6)
   })

   // D122: the adoption, nav's reconciliation and the publish are one batch,
   // so a paint over the adopted state runs once, after the window reconciled.
   it("a replacement's paints run once, after nav reconciled and the snapshot published", async () => {
      const { effect } = await import("./signals") // the same module instance as model's, after resetModules
      const order: string[] = []
      let primed = false
      const halt = effect(() => {
         const at = `paint@${model.stateRev()}/${model.snapshot()}/${model.storeGrown()}`
         if (primed) order.push(at)
         primed = true
      })
      const rev = model.stateRev()
      nav.onStoreRefreshed.mockImplementation(() => void order.push(`reconcile@${model.stateRev()}`))
      refresh.init(exclusive)
      s.commit([{ f: 0, t: "Story 6" }])
      expect(await refresh.refreshNow()).toBe("")
      halt()
      expect(order).toEqual([`reconcile@${rev + 1}`, `paint@${rev + 1}/1/1`])
   })

   it("a replacement whose reconciliation throws still paints once, after the publish", async () => {
      const { effect } = await import("./signals")
      let runs = 0
      const halt = effect(() => void (model.stateRev(), model.snapshot(), runs++))
      nav.onStoreRefreshed.mockImplementation(() => {
         throw new Error("reconcile failed")
      })
      refresh.init(exclusive)
      s.commit([{ f: 0 }])
      expect(await refresh.refreshNow()).toBe("reconcile failed")
      halt()
      expect([runs, model.snapshot()]).toEqual([2, 1]) // the priming run, then one
   })

   it("a replacement that grew nothing (an expiry) publishes without the growth bump", async () => {
      refresh.init(exclusive)
      s.delete([0])
      await refresh.refreshNow()
      expect(nav.onStoreRefreshed).toHaveBeenCalledTimes(1)
      expect(model.snapshot()).toBe(1)
      expect(model.storeGrown()).toBe(0)
   })

   it("still publishes when the reconciliation throws, and reports its error", async () => {
      nav.onStoreRefreshed.mockImplementation(() => {
         throw new Error("reconcile failed")
      })
      refresh.init(exclusive)
      s.commit([{ f: 0 }])
      expect(await refresh.refreshNow()).toBe("reconcile failed")
      expect(model.snapshot()).toBe(1)
   })

   it("an rgen- or fetched_at-only move is adopted in place: no reconciliation, no snapshot", async () => {
      refresh.init(exclusive)
      const rev = model.stateRev()
      s.markRead([1], true) // another device's mark: rgen moved
      await refresh.refreshNow()
      s.fetchedAt++ // a fetch cycle that changed nothing else
      await refresh.refreshNow()
      expect(model.stateRev()).toBe(rev + 2)
      expect(nav.onStoreRefreshed).not.toHaveBeenCalled()
      expect(model.snapshot()).toBe(0)
   })

   it("an instance change runs the re-route hook once, after the mutex is released", async () => {
      const heldAtHook: boolean[] = []
      refresh.init(exclusive, () => void heldAtHook.push(held))
      s.reimport()
      expect(await refresh.refreshNow()).toBe("")
      expect(heldAtHook).toEqual([false])
      expect(data.instance()).toBe("inst-2")
      expect(nav.onStoreRefreshed).not.toHaveBeenCalled()
      expect(model.snapshot()).toBe(0)
   })

   it("returns the error message and remembers it; the next good poll clears it", async () => {
      refresh.init(exclusive)
      s.failNext(/^GET \/api\/state/, { status: 500, body: '{"error":"boom"}' })
      const msg = await refresh.refreshNow()
      expect(msg).toContain("500")
      expect(refresh.lastRefreshError()).toBe(msg)
      expect(model.refreshError()).toBe(msg)
      await refresh.refreshNow()
      expect(model.refreshError()).toBe("")
   })

   it("a server newer than this reader is reported on the status line, and nothing is installed", async () => {
      refresh.init(exclusive)
      s.failNext(/^GET \/api\/state/, { status: 200, body: JSON.stringify({ ...s.state(), v: API_VERSION + 1 }) })
      expect(await refresh.refreshNow()).toContain("older than the server")
      expect(data.instance()).toBe("inst-1")
   })

   // Operator decision 2026-10-20 (D88): a poll that meets a newer API version
   // raises the boot's Reload prompt, once; app.ts shows it from model.readerOutdated.
   it("a poll that meets a newer API version raises the reload signal once", async () => {
      refresh.init(exclusive)
      const seen: string[] = []
      const { onChange } = await import("./signals") // the same module instance as model's, after resetModules
      const stop = onChange(
         () => model.readerOutdated(),
         (m) => seen.push(m),
      )
      const newer = { status: 200, body: JSON.stringify({ ...s.state(), v: API_VERSION + 1 }) }
      s.failNext(/^GET \/api\/state/, newer)
      await refresh.refreshNow()
      expect(seen).toHaveLength(1)
      expect(seen[0]).toContain("older than the server")
      // A second deploy mid-session answers a different version, hence a different
      // message: only the once-per-page-load guard in refresh.ts keeps it quiet.
      s.failNext(/^GET \/api\/state/, { status: 200, body: JSON.stringify({ ...s.state(), v: API_VERSION + 2 }) })
      await refresh.refreshNow()
      expect(seen).toHaveLength(1)
      stop()
   })

   it("other poll failures never raise the reload signal", async () => {
      refresh.init(exclusive)
      s.failNext(/^GET \/api\/state/, { status: 500, body: '{"error":"boom"}' })
      await refresh.refreshNow()
      vi.spyOn(navigator, "onLine", "get").mockReturnValue(false)
      s.failNext(/^GET \/api\/state/, { network: true })
      await refresh.refreshNow()
      expect(model.readerOutdated()).toBe("")
   })

   it("offline failures stay silent", async () => {
      vi.spyOn(navigator, "onLine", "get").mockReturnValue(false)
      refresh.init(exclusive)
      s.failNext(/^GET \/api\/state/, { network: true })
      expect(await refresh.refreshNow()).toBe("")
      expect(refresh.lastRefreshError()).toBe("")
   })

   it("a busy mutex skips the poll, and a trigger before init is a fail-closed no-op", async () => {
      expect(await refresh.refreshNow()).toBe("") // before init: acts busy
      refresh.init(async () => false)
      expect(await refresh.refreshNow()).toBe("")
      expect(polls()).toBe(0)
   })
})

describe("the outbox (spec §5.4)", () => {
   it("flushes the queue first and polls only once that flush answered", async () => {
      refresh.init(exclusive)
      outbox.recordRead([{ id: 2, feed: 0, wasRead: false }], true)
      const post = s.hold(/^POST \/api\/read/)
      const done = refresh.refreshNow()
      await vi.waitFor(() => expect(s.requests.map((r) => r.method + " " + r.url)).toContain("POST /api/read?i=inst-1"))
      expect(polls()).toBe(0) // the poll waits for the flush in flight
      post.release()
      await done
      expect(s.requests.map((r) => r.method)).toEqual(["POST", "GET"])
   })

   it("a busy-skipped tick still starts the flush", async () => {
      refresh.init(async () => false)
      outbox.recordRead([{ id: 2, feed: 0, wasRead: false }], true)
      await refresh.refreshNow()
      await vi.waitFor(() => expect(s.requests.map((r) => r.method + " " + r.url)).toEqual(["POST /api/read?i=inst-1"]))
   })
})

// D35 (design §3.3): under the mutex the poll awaits at most DRAIN_WAIT_MS for a
// flush in flight and then one state request. Nothing a new gen starts is
// awaited there.
describe("the mutex budget", () => {
   it("fits under the stale-mutex reclaim", () => {
      expect(DRAIN_WAIT_MS + API_TIMEOUT_MS).toBeLessThan(BUSY_STUCK_MS)
   })

   it("a poll whose flush never settles and whose state request hangs releases the mutex by DRAIN_WAIT_MS + API_TIMEOUT_MS", async () => {
      refresh.init(exclusive)
      outbox.recordRead([{ id: 2, feed: 0, wasRead: false }], true)
      s.hold(/^POST \/api\/read/) // never released: the flush in flight never settles on its own
      s.failNext(/^GET \/api\/state/, { hang: true }) // headers, then a body that never arrives
      vi.useFakeTimers()
      let result: string | undefined
      void refresh.refreshNow().then((r) => (result = r))
      await vi.advanceTimersByTimeAsync(DRAIN_WAIT_MS + API_TIMEOUT_MS - 1)
      expect(held).toBe(true)
      expect(polls()).toBe(1) // the state request went out once the flush wait ended
      await vi.advanceTimersByTimeAsync(1)
      expect(held).toBe(false)
      expect(result).toContain("timed out")
   })

   it("a poll that adopts a higher gen releases the mutex at once; the newer page it started settles later", async () => {
      let settled = false
      nav.onStoreRefreshed.mockImplementation(() => {
         // What nav does on a new gen (design §3.3): START the view's after= page.
         void state.listPage({ lane: "all", unread: false, cursor: { after: 5 } }).then(
            () => (settled = true),
            () => (settled = true),
         )
      })
      refresh.init(exclusive)
      s.commit([{ f: 0 }])
      s.failNext(/^GET \/api\/list/, { hang: true })
      vi.useFakeTimers()
      let result: string | undefined
      void refresh.refreshNow().then((r) => (result = r))
      await vi.advanceTimersByTimeAsync(0)
      expect(result).toBe("")
      expect(held).toBe(false)
      expect(settled).toBe(false) // the page is still out…
      await vi.advanceTimersByTimeAsync(API_TIMEOUT_MS)
      expect(settled).toBe(true) // …and settles on its own clock, outside the mutex
   })
})

describe("requestRefresh (data.onRefreshWanted)", () => {
   it("a page naming a newer gen polls at once when the mutex is free", async () => {
      refresh.init(exclusive)
      s.commit([{ f: 0 }])
      await state.listPage({ lane: "all", unread: false, cursor: { at: "newest" } })
      await vi.waitFor(() => expect(nav.onStoreRefreshed).toHaveBeenCalledTimes(1))
      expect(polls()).toBe(1)
   })

   it("waits out a busy mutex, retrying every second, and polls once it frees", async () => {
      refresh.init(exclusive)
      held = true // a navigation holds the mutex
      vi.useFakeTimers()
      s.commit([{ f: 0 }])
      void state.listPage({ lane: "all", unread: false, cursor: { at: "newest" } })
      await vi.advanceTimersByTimeAsync(2_500)
      expect(polls()).toBe(0)
      held = false
      await vi.advanceTimersByTimeAsync(1_000)
      expect(polls()).toBe(1)
      expect(nav.onStoreRefreshed).toHaveBeenCalledTimes(1)
      await vi.advanceTimersByTimeAsync(5_000)
      expect(polls()).toBe(1) // done: no retry left behind
   })

   it("a poll another trigger runs meanwhile satisfies the request: the retry does not poll again", async () => {
      refresh.init(exclusive)
      held = true
      vi.useFakeTimers()
      s.commit([{ f: 0 }])
      void state.listPage({ lane: "all", unread: false, cursor: { at: "newest" } })
      await vi.advanceTimersByTimeAsync(0)
      held = false
      await refresh.refreshNow() // e.g. the heartbeat, before the retry's second
      await vi.advanceTimersByTimeAsync(3_000)
      expect(polls()).toBe(1)
   })

   it("is not throttled by the re-focus interval", async () => {
      refresh.init(exclusive)
      await refresh.refreshNow()
      state.wantRefresh()
      await vi.waitFor(() => expect(polls()).toBe(2))
   })

   // The boot asks too: a landing page whose gen is above the state's (a fetch
   // commit landed between the boot's two requests), or a 412 during the first
   // route, both come before app.ts wires the mutex.
   it("a request made before init is kept, and init runs it", async () => {
      s.commit([{ f: 0 }])
      state.wantRefresh()
      await new Promise((r) => setTimeout(r))
      expect(polls()).toBe(0) // no mutex yet: nothing polls
      refresh.init(exclusive)
      await vi.waitFor(() => expect(nav.onStoreRefreshed).toHaveBeenCalledTimes(1))
      expect(polls()).toBe(1)
   })
})

describe("triggers", () => {
   it("visibilitychange → visible polls, throttled to one per minute", async () => {
      refresh.init(exclusive)
      vi.useFakeTimers()
      const fire = () => document.dispatchEvent(new Event("visibilitychange"))
      fire()
      await vi.advanceTimersByTimeAsync(0)
      expect(polls()).toBe(1)
      fire() // within the throttle window
      await vi.advanceTimersByTimeAsync(0)
      expect(polls()).toBe(1)
      await vi.advanceTimersByTimeAsync(61_000)
      fire()
      await vi.advanceTimersByTimeAsync(0)
      expect(polls()).toBeGreaterThanOrEqual(2)
   })

   it("the 5-minute heartbeat polls while visible", async () => {
      vi.useFakeTimers()
      refresh.init(exclusive)
      await vi.advanceTimersByTimeAsync(300_000)
      expect(polls()).toBeGreaterThanOrEqual(1)
   })

   it("online polls immediately", async () => {
      refresh.init(exclusive)
      window.dispatchEvent(new Event("online"))
      await vi.waitFor(() => expect(polls()).toBe(1))
   })

   it("visibilitychange while hidden does not poll", async () => {
      refresh.init(exclusive)
      vi.spyOn(document, "visibilityState", "get").mockReturnValue("hidden")
      document.dispatchEvent(new Event("visibilitychange"))
      await new Promise((r) => setTimeout(r))
      expect(polls()).toBe(0)
   })

   it("a busy-skipped tick does not consume the throttle window", async () => {
      let busy = true
      refresh.init(async (fn) => (busy ? false : (await fn(), true)))
      const fire = () => document.dispatchEvent(new Event("visibilitychange"))
      fire() // busy — skipped, must not disarm due()
      await new Promise((r) => setTimeout(r))
      expect(polls()).toBe(0)
      busy = false
      fire() // immediate retry, still inside the would-be window
      await vi.waitFor(() => expect(polls()).toBe(1))
   })
})
