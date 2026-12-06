// manage/fetch.ts: the one "Fetch all" runner, Settings › Store & data's Fetch
// panel's (D206). One cycle at a time — a
// second call while one runs is refused, not queued — and every stream that
// OPENED ends by asking the reader for a refresh and dropping the overview
// snapshot, whatever the cycle's outcome.

import { afterEach, beforeEach, describe, expect, it, vi } from "vitest"
import type { FeedProgress } from "./types"

vi.mock("../refresh", () => ({ requestRefresh: vi.fn() }))
vi.mock("./overview", () => ({ invalidate: vi.fn() }))
vi.mock("../api", async (importOriginal) => ({
   ...(await importOriginal<typeof import("../api")>()),
   apiStream: vi.fn(),
}))

import { apiStream, ApiError } from "../api"
import * as refresh from "../refresh"
import { invalidate } from "./overview"
import { fetchAll, fetchAllCancel, fetchAllEnded, fetchAllQueued, fetchAllRunning } from "./fetch"

const enc = new TextEncoder()

function frame(event: string, data: unknown): string {
   return `event: ${event}\ndata: ${JSON.stringify(data)}\n\n`
}

function streamOf(text: string): ReadableStream<Uint8Array> {
   return new ReadableStream<Uint8Array>({
      start(c) {
         c.enqueue(enc.encode(text))
         c.close()
      },
   })
}

// A stream the test ends by hand (close) or that errors when the signal aborts.
function openStream(signal?: AbortSignal): {
   stream: ReadableStream<Uint8Array>
   end: () => void
   push: (t: string) => void
} {
   let ctl!: ReadableStreamDefaultController<Uint8Array>
   const stream = new ReadableStream<Uint8Array>({
      start(c) {
         ctl = c
         signal?.addEventListener("abort", () => c.error(signal.reason ?? new DOMException("aborted", "AbortError")))
      },
   })
   return { stream, end: () => ctl.close(), push: (t) => ctl.enqueue(enc.encode(t)) }
}

const mockStream = vi.mocked(apiStream)

beforeEach(() => {
   mockStream.mockReset()
   vi.mocked(refresh.requestRefresh).mockClear()
   vi.mocked(invalidate).mockClear()
})

afterEach(() => {
   expect(fetchAllRunning()).toBe(false)
})

describe("fetchAll", () => {
   it("the stream's frames reach onFeed and the result counts them", async () => {
      mockStream.mockResolvedValueOnce(
         streamOf(
            frame("feed", { id: 0, title: "Zero", new: 2 }) +
               frame("feed", { id: 7, title: "Seven", error: "boom", new: 0 }) +
               frame("feed", { id: 9, title: "Nine", new: 3 }) +
               frame("done", {}),
         ),
      )
      const seen: FeedProgress[] = []
      const onError = vi.fn()
      const r = await fetchAll({ onFeed: (p) => seen.push(p), onError })
      expect(mockStream).toHaveBeenCalledTimes(1)
      expect(mockStream.mock.calls[0][0]).toBe("/api/fetch")
      expect(seen.map((p) => p.id)).toEqual([0, 7, 9])
      expect(r).toEqual({ feeds: 3, failed: 1, fresh: 5, queued: false, error: "" })
      expect(onError).not.toHaveBeenCalled()
   })

   it("an opened stream asks for a refresh and drops the snapshot", async () => {
      mockStream.mockResolvedValueOnce(streamOf(frame("done", {})))
      await fetchAll({})
      expect(refresh.requestRefresh).toHaveBeenCalledTimes(1)
      expect(invalidate).toHaveBeenCalledTimes(1)
   })

   it("a second fetchAll while one runs rejects", async () => {
      const { stream, end } = openStream()
      mockStream.mockResolvedValueOnce(stream)
      const first = fetchAll({})
      expect(fetchAllRunning()).toBe(true)
      await expect(fetchAll({})).rejects.toThrow("a fetch is already running")
      expect(mockStream).toHaveBeenCalledTimes(1)
      end()
      await expect(first).resolves.toEqual({ feeds: 0, failed: 0, fresh: 0, queued: false, error: "" })
      expect(fetchAllRunning()).toBe(false)
      // The refusal asked for nothing: one refresh for the one cycle.
      expect(refresh.requestRefresh).toHaveBeenCalledTimes(1)
   })

   // A panel drawn while a cycle runs waits on fetchAllEnded to offer Fetch
   // all again (D206).
   it("fetchAllEnded resolves at once with no cycle, and when the running one ends", async () => {
      let none = false
      await fetchAllEnded().then(() => (none = true))
      expect(none).toBe(true)
      const s = openStream()
      mockStream.mockResolvedValueOnce(s.stream)
      const run = fetchAll({})
      let ended = false
      void fetchAllEnded().then(() => (ended = true))
      await new Promise((r) => setTimeout(r, 0))
      expect(ended).toBe(false)
      expect(fetchAllRunning()).toBe(true)
      s.end()
      await run
      await new Promise((r) => setTimeout(r, 0))
      expect(ended).toBe(true)
   })

   it("a pre-stream ApiError rejects, with no refresh asked and the runner free", async () => {
      mockStream.mockRejectedValueOnce(new ApiError("http", 409, "store locked", "store locked"))
      await expect(fetchAll({})).rejects.toMatchObject({ kind: "http", status: 409 })
      expect(refresh.requestRefresh).not.toHaveBeenCalled()
      expect(invalidate).not.toHaveBeenCalled()
      expect(fetchAllRunning()).toBe(false)
   })

   it("the server's error frame is the result's error and reaches onError", async () => {
      mockStream.mockResolvedValueOnce(
         streamOf(frame("feed", { id: 0, title: "Zero", new: 1 }) + frame("error", { error: "store locked" })),
      )
      const onError = vi.fn()
      const r = await fetchAll({ onError })
      expect(r).toEqual({ feeds: 1, failed: 0, fresh: 1, queued: false, error: "store locked" })
      expect(onError).toHaveBeenCalledWith("store locked")
      expect(refresh.requestRefresh).toHaveBeenCalledTimes(1)
   })

   it("an abort mid-stream resolves with error cancelled, and still asks for a refresh", async () => {
      const ctl = new AbortController()
      mockStream.mockImplementationOnce(async (_p, _q, o) => openStream(o?.signal).stream)
      const seen: FeedProgress[] = []
      const p = fetchAll({ onFeed: (f) => seen.push(f) }, ctl.signal)
      await vi.waitFor(() => expect(mockStream).toHaveBeenCalledTimes(1))
      ctl.abort()
      const r = await p
      expect(r.error).toBe("cancelled")
      expect(fetchAllRunning()).toBe(false)
      expect(refresh.requestRefresh).toHaveBeenCalledTimes(1)
      expect(invalidate).toHaveBeenCalledTimes(1)
   })

   it("fetchAllCancel stops the running stream with no signal from the caller, and is a no-op idle", async () => {
      fetchAllCancel() // nothing runs
      mockStream.mockImplementationOnce(async (_p, _q, o) => openStream(o?.signal).stream)
      const p = fetchAll({})
      await vi.waitFor(() => expect(mockStream).toHaveBeenCalledTimes(1))
      fetchAllCancel()
      const r = await p
      expect(r.error).toBe("cancelled")
      expect(fetchAllRunning()).toBe(false)
      expect(refresh.requestRefresh).toHaveBeenCalledTimes(1)
      fetchAllCancel() // the controller is gone with the stream
   })

   it("a cancel after a waiting frame and before any feed ends queued; a feed clears it", async () => {
      let first!: ReturnType<typeof openStream>
      mockStream.mockImplementationOnce(async (_p, _q, o) => (first = openStream(o?.signal)).stream)
      const p = fetchAll({})
      await vi.waitFor(() => expect(mockStream).toHaveBeenCalledTimes(1))
      first.push(frame("waiting", { status: "waiting" }))
      await vi.waitFor(() => expect(fetchAllQueued()).toBe(true))
      fetchAllCancel()
      expect((await p).queued).toBe(true)
      expect(fetchAllQueued()).toBe(false)

      let second!: ReturnType<typeof openStream>
      mockStream.mockImplementationOnce(async (_p, _q, o) => (second = openStream(o?.signal)).stream)
      const q = fetchAll({})
      await vi.waitFor(() => expect(mockStream).toHaveBeenCalledTimes(2))
      second.push(frame("waiting", { status: "waiting" }) + frame("feed", { id: 0, title: "Zero", new: 1 }))
      await vi.waitFor(() => expect(fetchAllQueued()).toBe(false))
      fetchAllCancel()
      expect((await q).queued).toBe(false)
   })
})
