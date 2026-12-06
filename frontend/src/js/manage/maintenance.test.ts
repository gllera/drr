// manage/maintenance.ts: the Fetch panel over the one runner (fetch.ts). A
// panel drawn while a cycle runs (the operator left Store & data and came back)
// says a fetch is running, can Cancel it, and goes idle when it ends.

import { afterEach, beforeEach, describe, expect, it, vi } from "vitest"

vi.mock("../refresh", () => ({ requestRefresh: vi.fn() }))
vi.mock("./overview", () => ({ invalidate: vi.fn(), loadOverview: vi.fn(), overview: vi.fn() }))
vi.mock("../api", async (importOriginal) => ({
   ...(await importOriginal<typeof import("../api")>()),
   apiStream: vi.fn(),
}))

import { ApiError, apiStream } from "../api"
import { fetchAllQueued, fetchAllRunning } from "./fetch"
import { fetchPanel } from "./maintenance"

const mockStream = vi.mocked(apiStream)

// A stream the test ends by hand, or that errors when the signal aborts.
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
   return { stream, end: () => ctl.close(), push: (t) => ctl.enqueue(new TextEncoder().encode(t)) }
}

const btn = (el: HTMLElement, text: string): HTMLButtonElement =>
   [...el.querySelectorAll("button")].find((b) => b.textContent === text)!
const placeholder = (el: HTMLElement): string | null => el.querySelector("pre.log")!.getAttribute("data-placeholder")

const IDLE = "Idle — press Fetch all to stream the fetch log."

beforeEach(() => {
   mockStream.mockReset()
})

afterEach(() => {
   expect(fetchAllRunning()).toBe(false)
})

// Starts a cycle in a first panel, then leaves it (stop) and draws a second.
async function revisit() {
   const ctl: { end?: () => void; push?: (t: string) => void } = {}
   mockStream.mockImplementationOnce(async (_p, _q, o) => {
      const s = openStream(o?.signal)
      ctl.end = s.end
      ctl.push = s.push
      return s.stream
   })
   const first = fetchPanel()
   const run = first.run()
   await vi.waitFor(() => expect(fetchAllRunning()).toBe(true))
   first.stop()
   return { first, run, second: fetchPanel(), end: () => ctl.end!(), push: (t: string) => ctl.push!(t) }
}

describe("fetchPanel", () => {
   it("a panel drawn while a cycle runs says so, and goes idle with Fetch all enabled when it ends", async () => {
      const { run, second, end } = await revisit()
      expect(placeholder(second.el)).toContain("A fetch is running")
      expect(placeholder(second.el)).not.toBe(IDLE)
      expect(btn(second.el, "Fetch all").disabled).toBe(true)
      expect(btn(second.el, "Cancel").hidden).toBe(false)
      end()
      await run
      await vi.waitFor(() => expect(btn(second.el, "Fetch all").disabled).toBe(false))
      expect(placeholder(second.el)).toBe(IDLE)
      expect(btn(second.el, "Cancel").hidden).toBe(true)
      expect(second.log.textContent).toBe("")
   })

   it("Cancel on a later panel stops watching the running stream and says so", async () => {
      const { run, second } = await revisit()
      btn(second.el, "Cancel").click()
      await run
      await vi.waitFor(() => expect(btn(second.el, "Fetch all").disabled).toBe(false))
      expect(second.log.textContent).toBe(
         "stopped watching: a cycle that had started runs on to its end on the server.\n",
      )
      expect(placeholder(second.el)).toBe(IDLE)
      expect(btn(second.el, "Cancel").hidden).toBe(true)
   })

   it("a panel that started the cycle still cancels it, and an idle panel hides Cancel", async () => {
      expect(btn(fetchPanel().el, "Cancel").hidden).toBe(true)
      mockStream.mockImplementationOnce(async (_p, _q, o) => openStream(o?.signal).stream)
      const p = fetchPanel()
      const run = p.run()
      await vi.waitFor(() => expect(btn(p.el, "Cancel").hidden).toBe(false))
      btn(p.el, "Cancel").click()
      await run
      expect(p.log.textContent).toBe("stopped watching: a cycle that had started runs on to its end on the server.\n")
      expect(btn(p.el, "Fetch all").disabled).toBe(false)
   })

   // Feeds' "Fetch all…" asks a panel to run while the cycle of a visit the
   // operator left still does: the panel watches it, with no refusal line left
   // behind when the cycle ends.
   it("run() while a cycle runs makes the panel a watcher that goes idle with no stale line", async () => {
      const { first, run, end } = await revisit()
      const again = fetchPanel()
      await again.run()
      expect(again.log.textContent).toBe("")
      expect(placeholder(again.el)).toContain("A fetch is running")
      expect(btn(again.el, "Cancel").hidden).toBe(false)
      expect(btn(again.el, "Fetch all").disabled).toBe(true)
      expect(mockStream).toHaveBeenCalledTimes(1)
      end()
      await run
      await vi.waitFor(() => expect(btn(again.el, "Fetch all").disabled).toBe(false))
      expect(placeholder(again.el)).toBe(IDLE)
      expect(again.log.textContent).toBe("")
      expect(first.log.textContent).toBe("")
   })

   it("a cancel while the request is queued behind another cycle says so, from either panel", async () => {
      const { run, second, push } = await revisit()
      push("event: waiting\ndata: {}\n\n")
      await vi.waitFor(() => expect(fetchAllQueued()).toBe(true))
      btn(second.el, "Cancel").click()
      await run
      await vi.waitFor(() => expect(btn(second.el, "Fetch all").disabled).toBe(false))
      expect(second.log.textContent).toContain("queued behind another cycle")
      expect(second.log.textContent).toContain("only if it had already started")

      mockStream.mockImplementationOnce(async (_p, _q, o) => {
         const s = openStream(o?.signal)
         s.push("event: waiting\ndata: {}\n\n")
         return s.stream
      })
      const p = fetchPanel()
      const r = p.run()
      await vi.waitFor(() => expect(fetchAllQueued()).toBe(true))
      btn(p.el, "Cancel").click()
      await r
      expect(p.log.textContent).toContain("queued behind another cycle")
   })

   it("a cancel before the stream opened says what holds either way", async () => {
      mockStream.mockImplementationOnce(
         (_p, _q, o) =>
            new Promise((_res, rej) => o?.signal?.addEventListener("abort", () => rej(new ApiError("abort", 0, "x")))),
      )
      const p = fetchPanel()
      const r = p.run()
      await vi.waitFor(() => expect(mockStream).toHaveBeenCalledTimes(1))
      btn(p.el, "Cancel").click()
      await r
      expect(p.log.textContent).toBe("stopped watching: a cycle that had started runs on to its end on the server.\n")
   })

   it("run() during the panel's own cycle keeps its live log and writes one stopped line", async () => {
      const ctl: { push?: (t: string) => void } = {}
      mockStream.mockImplementationOnce(async (_p, _q, o) => {
         const s = openStream(o?.signal)
         ctl.push = s.push
         return s.stream
      })
      const p = fetchPanel()
      const r = p.run()
      await vi.waitFor(() => expect(fetchAllRunning()).toBe(true))
      ctl.push!('event: feed\ndata: {"id":1,"title":"One","new":2}\n\n')
      await vi.waitFor(() => expect(p.log.textContent).toBe("#1 One: 2 new\n"))
      await p.run() // the section's show("fetch") again
      expect(p.log.textContent).toBe("#1 One: 2 new\n")
      expect(placeholder(p.el)).toBe(IDLE)
      btn(p.el, "Cancel").click()
      await r
      expect(p.log.textContent.match(/stopped watching/g)).toHaveLength(1)
   })

   it("a panel that watches twice has one Cancel listener and writes one stopped line", async () => {
      const first = await revisit()
      const w = first.second
      btn(w.el, "Cancel").click()
      await first.run
      await vi.waitFor(() => expect(btn(w.el, "Fetch all").disabled).toBe(false))
      expect(w.log.textContent.match(/stopped watching/g)).toHaveLength(1)
      // Second cycle, watched again by the same panel.
      mockStream.mockImplementationOnce(async (_p, _q, o) => openStream(o?.signal).stream)
      const other = fetchPanel()
      const run2 = other.run()
      await vi.waitFor(() => expect(fetchAllRunning()).toBe(true))
      w.log.textContent = ""
      await w.run()
      btn(w.el, "Cancel").click()
      await run2
      await vi.waitFor(() => expect(btn(w.el, "Fetch all").disabled).toBe(false))
      expect(w.log.textContent.match(/stopped watching/g)).toHaveLength(1)
   })
})
