// manage/overview.ts: the lazily read GET /api/overview snapshot every
// management surface renders from (design §4.2) — one in-flight read shared
// by concurrent callers, and `mutated` as the one path after a write: ask
// the reader for a refresh (how the picker learns of a renamed feed), then
// re-read the snapshot.

import { afterEach, beforeEach, describe, expect, it, vi } from "vitest"
import type { OverviewView } from "./types"

vi.mock("../refresh", () => ({ requestRefresh: vi.fn() }))

import * as refresh from "../refresh"
import { feedView, invalidate, loadOverview, mutated, overview, watch, type OverviewEvent } from "./overview"

const snap = (gen: number): OverviewView => ({
   feeds: [
      {
         id: 0,
         title: "Zero",
         url: "https://example.com/0.xml",
         fail_streak: 0,
         last_ok: 0,
         last_new: 0,
         total: 0,
         saved: 0,
      },
      {
         id: 7,
         title: "Seven",
         url: "https://example.com/7.xml",
         fail_streak: 0,
         last_ok: 0,
         last_new: 0,
         total: 0,
         saved: 0,
      },
   ],
   tags: [],
   recipes: { default: {} },
   gen,
   last_id: -1,
   fetched_at: 0,
   total: 0,
   dedup_days: 30,
   version: "test",
})

let gen = 1
let fetchSpy: ReturnType<typeof vi.fn>

beforeEach(() => {
   gen = 1
   invalidate()
   vi.mocked(refresh.requestRefresh).mockClear()
   fetchSpy = vi.fn(
      async () =>
         new Response(JSON.stringify(snap(gen++)), { status: 200, headers: { "Content-Type": "application/json" } }),
   )
   vi.stubGlobal("fetch", fetchSpy)
})

afterEach(() => {
   vi.unstubAllGlobals()
})

describe("overview", () => {
   it("is null until loaded, then the last snapshot read; invalidate clears it", async () => {
      expect(overview()).toBeNull()
      const v = await loadOverview()
      expect(v.gen).toBe(1)
      expect(overview()).toBe(v)
      invalidate()
      expect(overview()).toBeNull()
   })

   it("loadOverview shares one in-flight read between concurrent callers", async () => {
      const [a, b] = await Promise.all([loadOverview(), loadOverview()])
      expect(fetchSpy).toHaveBeenCalledTimes(1)
      expect(a).toBe(b)
      // A later call reads again: the snapshot is a fresh read, not a cache.
      await loadOverview()
      expect(fetchSpy).toHaveBeenCalledTimes(2)
      expect(fetchSpy.mock.calls[0][0]).toBe("/api/overview")
   })

   it("a failed read rejects every sharer and the next call reads again", async () => {
      fetchSpy.mockImplementationOnce(async () => new Response("nope", { status: 500 }))
      const a = loadOverview()
      const b = loadOverview()
      await expect(a).rejects.toMatchObject({ kind: "http", status: 500 })
      await expect(b).rejects.toMatchObject({ kind: "http", status: 500 })
      expect(overview()).toBeNull()
      await expect(loadOverview()).resolves.toMatchObject({ gen: 1 })
   })

   it("mutated asks the reader for a refresh, then re-reads", async () => {
      await loadOverview()
      const v = await mutated()
      expect(refresh.requestRefresh).toHaveBeenCalledTimes(1)
      expect(fetchSpy).toHaveBeenCalledTimes(2)
      expect(v.gen).toBe(2)
      expect(overview()).toBe(v)
   })

   it("mutated discards a read that began before the write and reads again", async () => {
      // The first read is in flight when the mutation lands: its answer is
      // the store before the write, so it is not adopted; mutated's own read is.
      let release!: (r: Response) => void
      fetchSpy.mockImplementationOnce(() => new Promise<Response>((r) => (release = r)))
      const stale = loadOverview()
      const fresh = mutated()
      release(new Response(JSON.stringify(snap(41)), { headers: { "Content-Type": "application/json" } }))
      const v = await fresh
      expect(v.gen).not.toBe(41)
      expect(overview()).toBe(v)
      await expect(stale).resolves.toBe(v)
      expect(fetchSpy).toHaveBeenCalledTimes(2)
   })

   // A watcher is an open dialog's redraw. One that throws is logged on its
   // own: the watchers after it still hear the event, and the read that
   // notified them resolves — a saver's re-read must not report a snapshot read
   // fine as one that could not be re-read.
   it("a watcher that throws is logged, and neither the other watchers nor the re-read hear it", async () => {
      const err = vi.spyOn(console, "error").mockImplementation(() => {})
      const boom = new Error("draw failed")
      const heard: OverviewEvent[] = []
      const stopA = watch(() => {
         throw boom
      })
      const stopB = watch((ev) => heard.push(ev))
      try {
         await loadOverview()
         const v = await mutated()
         expect(v.gen).toBe(2)
         expect(overview()).toBe(v)
         expect(heard).toEqual(["adopted", "invalidated", "adopted"])
         expect(err).toHaveBeenCalledTimes(3)
         expect(err).toHaveBeenCalledWith(boom)
      } finally {
         stopA()
         stopB()
         err.mockRestore()
      }
   })

   it("feedView finds feed 0 (D5) and answers null for an unknown id or before a load", async () => {
      expect(feedView(0)).toBeNull()
      await loadOverview()
      expect(feedView(0)?.title).toBe("Zero")
      expect(feedView(7)?.title).toBe("Seven")
      expect(feedView(99)).toBeNull()
   })
})
