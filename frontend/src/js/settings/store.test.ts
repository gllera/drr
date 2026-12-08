// settings/store.ts: the Store & data section (D206), ported from the Maintenance dialog tests —
// admin's Tools tab as one settings-menu dialog over the kit. admin/tools.test.ts's
// cases, rewritten over showStoreSection: the store check (D25) POSTs
// /api/store/check with no body and prints the report; the generation readout
// is the store's gen (D26); the OPML review sheet labels a duplicate entry as
// a duplicate, not as unresolved. Plus the two export downloads, which go
// through the `nav` wrapper so a test can spy on them, and the Fetch panel's
// per-feed log over the one fetch runner, its failure lines, and a run that
// outlives the visit that started it. The fetch is stubbed: the routes' own
// tests are Go's.

import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest"
import { shimDialog } from "../testkit/dialog"
import type { OverviewView } from "../manage/types"

vi.mock("../refresh", () => ({ requestRefresh: vi.fn() }))
vi.mock("../api", async (importOriginal) => ({
   ...(await importOriginal<typeof import("../api")>()),
   apiStream: vi.fn(),
}))

import { ApiError, apiStream } from "../api"
import { fetchAllEnded, fetchAllRunning } from "../manage/fetch"
import { setNotice } from "../manage/kit"
import { invalidate } from "../manage/overview"
import { nav } from "../manage/maintenance"
import { mount, openFetchAll } from "./store"
import type { SectionCtx, SectionView } from "./types"

const SNAPSHOT: OverviewView = {
   feeds: [],
   tags: [],
   recipes: { default: {} },
   gen: 7,
   last_id: -1,
   fetched_at: 0,
   total: 0,
   dedup_days: 30,
   version: "0.9-test",
}

const json = (status: number, body: unknown): Response =>
   new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } })

type FetchFn = (input: string, init?: RequestInit) => Promise<Response>

// The stubbed fetch: /api/overview answers the snapshot, anything else the
// given status and body.
function stubFetch(status = 200, body: unknown = {}) {
   const f = vi.fn<FetchFn>(async (url) =>
      json(url === "/api/overview" ? 200 : status, url === "/api/overview" ? SNAPSHOT : body),
   )
   vi.stubGlobal("fetch", f)
   return f
}

let view: SectionView | null = null
const open = vi.fn()
const ctx = {
   go: vi.fn(),
   open,
   closer: () => () => {},
   settle: vi.fn(),
} as SectionCtx

// Mounts the section into the page and waits for the overview-fed panels.
// `asked` arrives as Feeds' Fetch all… does (openFetchAll); otherwise as any
// address does, by show(sub) alone.
async function showStoreSection(sub: string | null = null, asked = false): Promise<void> {
   const host = document.createElement("section")
   host.dataset.section = "store"
   document.body.append(host)
   view = mount(host, ctx)
   if (asked) {
      open.mockImplementationOnce((_section: string, to: string) => view!.show(to))
      openFetchAll(ctx)
      expect(open).toHaveBeenLastCalledWith("store", "fetch")
   } else view.show(sub)
   await vi.waitFor(() => expect(panel("Duplicate window")).toBeDefined())
}
const dialog = (): HTMLElement => document.querySelector<HTMLElement>("section[data-section=store]")!
const panels = (): HTMLElement[] => [...dialog().querySelectorAll<HTMLElement>("section.panel")]
const panel = (heading: string): HTMLElement => panels().find((s) => s.querySelector("h3")?.textContent === heading)!
const buttons = (): HTMLButtonElement[] => [...dialog().querySelectorAll<HTMLButtonElement>("button")]
const button = (label: string): HTMLButtonElement => buttons().find((b) => b.textContent === label)!

// The report <pre> is the store-check panel's only log.
const report = (): string => panel("Store check").querySelector("pre")?.textContent ?? ""

// Clicking runs an async handler; wait for its fetch → json → render chain.
const settle = () => new Promise((r) => setTimeout(r, 0))

const enc = new TextEncoder()
const frame = (event: string, data: unknown): string => `event: ${event}\ndata: ${JSON.stringify(data)}\n\n`
const streamOf = (text: string): ReadableStream<Uint8Array> =>
   new ReadableStream<Uint8Array>({
      start(c) {
         c.enqueue(enc.encode(text))
         c.close()
      },
   })

// A stream the test feeds and ends by hand, erroring when its signal aborts
// (a Cancel), as apiStream's does. Every one is ended after the test, so no
// cycle outlives it.
interface Held {
   push(text: string): void
   end(): void
   aborted(): boolean
}
const held: Held[] = []
function holdStream(): Held {
   let ctl!: ReadableStreamDefaultController<Uint8Array>
   let aborted = false
   let ended = false
   const h: Held = {
      push: (text) => ctl.enqueue(enc.encode(text)),
      end: () => {
         if (ended || ctl === undefined) return
         ended = true
         ctl.close()
      },
      aborted: () => aborted,
   }
   vi.mocked(apiStream).mockImplementationOnce(
      async (_p, _q, o) =>
         new ReadableStream<Uint8Array>({
            start(c) {
               ctl = c
               o?.signal?.addEventListener("abort", () => {
                  aborted = ended = true
                  c.error(new DOMException("aborted", "AbortError"))
               })
            },
         }),
   )
   held.push(h)
   return h
}

beforeAll(shimDialog)

beforeEach(() => {
   document.body.replaceChildren()
   invalidate()
   setNotice(() => {})
   vi.mocked(apiStream).mockReset()
})

afterEach(async () => {
   view?.dispose()
   view = null
   for (const h of held.splice(0)) h.end()
   await fetchAllEnded()
   vi.unstubAllGlobals()
})

describe("the Store & data section", () => {
   it("shows the store rollup, Fetch all with its log, Duplicate window, OPML and config exports, the store check, the generation and the versions, in that order", async () => {
      const f = stubFetch()
      await showStoreSection()
      expect(f.mock.calls.map((c) => c[0])).toEqual(["/api/overview"])
      expect(dialog().classList.contains("maintenance")).toBe(true)
      const kids = [...dialog().children]
      expect(kids[0].classList.contains("srr-store-rollup")).toBe(true)
      expect(kids[0].classList.contains("panel")).toBe(true)
      expect(kids[0].classList.contains("srr-info-body")).toBe(true)
      // The card's own actions row is not drawn: Fetch all is the panel below.
      expect(dialog().querySelector(".srr-info-actions")).toBeNull()
      expect(panels().map((p) => p.querySelector("h3")?.textContent)).toEqual([
         "Fetch",
         "Duplicate window",
         "OPML",
         "Store check",
         "Generation",
         "About",
      ])
      expect(dialog().querySelector("h3")?.textContent).not.toBe("Maintenance")
   })

   it("has no from-hash lookup and no inspect panel", async () => {
      stubFetch()
      await showStoreSection()
      expect(dialog().querySelector("input.hash-in")).toBeNull()
      const labels = buttons().map((b) => b.textContent)
      expect(labels).not.toContain("From hash")
      expect(labels).not.toContain("Validate store")
      expect(labels).toEqual(
         expect.arrayContaining([
            "Fetch all",
            "Cancel",
            "Import OPML",
            "Export OPML",
            "Export config (JSON)",
            "Save",
            "Check store",
         ]),
      )
   })
})

describe("store check", () => {
   it("POSTs /api/store/check with no body and prints the report", async () => {
      const f = stubFetch(200, { ok: true, report: "store ok: 3 articles" })
      await showStoreSection()
      button("Check store").click()
      await settle()

      const call = f.mock.calls.find((c) => c[0] === "/api/store/check")!
      expect(call).toBeDefined()
      expect(call[1]?.method).toBe("POST")
      expect(call[1]?.body).toBeUndefined()
      expect(report()).toBe("store ok: 3 articles")
   })

   it("prefixes a failed check with FAILED and its error", async () => {
      stubFetch(200, { ok: false, error: "2 errors", report: "feed 1: cb drift" })
      await showStoreSection()
      button("Check store").click()
      await settle()
      expect(report()).toBe("FAILED: 2 errors\n\nfeed 1: cb drift")
   })

   it("prints the server's error when the route is missing", async () => {
      stubFetch(404, { error: "not found" })
      await showStoreSection()
      button("Check store").click()
      await settle()
      expect(report()).toBe("not found")
   })
})

describe("generation readout and About", () => {
   it("shows the store's gen (D26), not srr's manifest number", async () => {
      stubFetch()
      await showStoreSection()
      expect(panel("Generation").querySelector(".gen-readout")?.textContent).toBe("gen 7")
   })

   it("names the server's version from the overview and the reader's from the build", async () => {
      stubFetch()
      await showStoreSection()
      const lines = [...panel("About").querySelectorAll(".gen-readout")].map((e) => e.textContent)
      expect(lines).toEqual(["server 0.9-test", "reader test"])
   })
})

describe("exports", () => {
   it("Export OPML navigates to /api/export", async () => {
      stubFetch()
      const assign = vi.spyOn(nav, "assign").mockImplementation(() => {})
      await showStoreSection()
      button("Export OPML").click()
      expect(assign).toHaveBeenCalledWith("/api/export")
      button("Export config (JSON)").click()
      expect(assign).toHaveBeenCalledWith("/api/export?format=json")
      assign.mockRestore()
   })
})

describe("OPML review sheet", () => {
   // The dry run marks an entry that resolves to the feed an earlier entry
   // brings in (duplicate: true). It is an unchecked row like an unresolvable
   // one, but labelled "duplicate" and counted apart.
   it("labels a duplicate entry as a duplicate, not as unresolved", async () => {
      const f = stubFetch(200, {
         feeds: [{ title: "Blog feed", url: "https://blog.example.com/feed.xml" }],
         skipped: [
            {
               title: "Blog home",
               url: "https://blog.example.com/",
               error: 'duplicate of an entry earlier in this file ("Blog feed"): both resolve to https://blog.example.com/feed.xml',
               duplicate: true,
            },
            { title: "Gone", url: "https://gone.example.com/", error: "no feed found" },
         ],
      })
      await showStoreSection()
      const input = dialog().querySelector<HTMLInputElement>('input[type="file"]')!
      Object.defineProperty(input, "files", { value: [new File(["<opml/>"], "feeds.opml")], configurable: true })
      input.dispatchEvent(new Event("change"))
      await vi.waitFor(() => expect(document.querySelectorAll("dialog.import-dialog .import-row")).toHaveLength(3))

      const dry = f.mock.calls.find((c) => c[0] === "/api/import?dry_run=1")!
      expect(dry[1]?.method).toBe("POST")
      expect(dry[1]?.body).toBe("<opml/>")
      expect((dry[1]?.headers as Record<string, string>)["Content-Type"]).toBe("application/xml")

      const review = document.querySelector<HTMLDialogElement>("dialog.import-dialog")!
      expect(review.className).toBe("srr-mdlg import-dialog srr-mdlg-lg")
      expect(review.open).toBe(true)
      const badges = [...review.querySelectorAll(".import-row")].map((row) =>
         [...row.querySelectorAll(".import-url .dup, .import-url .unres")].map((b) => b.textContent).join(","),
      )
      expect(badges).toEqual(["", "duplicate", "unresolved"])
      expect(review.querySelector(".count")?.textContent).toBe("1 of 3 selected · 1 unresolved · 1 duplicate")
      // It opens over the page, which stays where it is.
      expect(dialog().isConnected).toBe(true)
   })
})

describe("Fetch all", () => {
   it("streams the per-feed log over the one runner and ends with done.", async () => {
      stubFetch()
      vi.mocked(apiStream).mockResolvedValueOnce(
         streamOf(
            frame("feed", { id: 0, title: "Zero", new: 2 }) +
               frame("feed", { id: 7, title: "Seven", error: "boom", new: 0 }) +
               frame("done", {}),
         ),
      )
      await showStoreSection()
      const log = panel("Fetch").querySelector<HTMLPreElement>("pre.log")!
      expect(log.textContent).toBe("")
      button("Fetch all").click()
      await vi.waitFor(() => expect(log.textContent).toContain("done."))
      expect(apiStream).toHaveBeenCalledTimes(1)
      expect(vi.mocked(apiStream).mock.calls[0][0]).toBe("/api/fetch")
      expect(log.textContent).toBe("#0 Zero: 2 new\n#7 Seven: ERROR boom\ndone.\n")
      expect(button("Fetch all").disabled).toBe(false)
      expect(button("Cancel").hidden).toBe(true)
   })

   // The cycle runs under the server's fetch loop, not the request (D104):
   // Cancel only stops this stream, and the log says so.
   it("Cancel stops watching the stream and says the cycle runs on", async () => {
      stubFetch()
      const s = holdStream()
      await showStoreSection()
      const log = panel("Fetch").querySelector<HTMLPreElement>("pre.log")!
      button("Fetch all").click()
      await vi.waitFor(() => expect(apiStream).toHaveBeenCalledTimes(1))
      s.push(frame("feed", { id: 0, title: "Zero", new: 1 }))
      await vi.waitFor(() => expect(log.textContent).toContain("#0 Zero: 1 new"))
      button("Cancel").click()
      await vi.waitFor(() => expect(button("Cancel").hidden).toBe(true))
      expect(s.aborted()).toBe(true)
      expect(log.textContent).toBe(
         "#0 Zero: 1 new\nstopped watching: a cycle that had started runs on to its end on the server.\n",
      )
   })

   // A pre-stream failure (the server's lock, a cycle another client runs)
   // is written in the log, in place, and Fetch all is offered again.
   it("a refused Fetch all shows the server's error in the log and stays usable", async () => {
      stubFetch()
      vi.mocked(apiStream).mockRejectedValueOnce(
         new ApiError("http", 409, "POST /api/fetch: 409", "a fetch is already running"),
      )
      await showStoreSection()
      const log = panel("Fetch").querySelector<HTMLPreElement>("pre.log")!
      button("Fetch all").click()
      await vi.waitFor(() =>
         expect(log.textContent).toBe("the fetch loop holds the store lock — retry (a fetch is already running)\n"),
      )
      expect(button("Fetch all").disabled).toBe(false)
      expect(button("Cancel").hidden).toBe(true)
      expect(fetchAllRunning()).toBe(false)
   })

   // The cycle's own `error` frame ends the log as a stream error, after the
   // feeds it did report.
   it("a cycle-level error ends the log with stream error and its message", async () => {
      stubFetch()
      vi.mocked(apiStream).mockResolvedValueOnce(
         streamOf(frame("feed", { id: 2, title: "Two", new: 1 }) + frame("error", { error: "the fetch failed" })),
      )
      await showStoreSection()
      const log = panel("Fetch").querySelector<HTMLPreElement>("pre.log")!
      button("Fetch all").click()
      await vi.waitFor(() => expect(log.textContent).toBe("#2 Two: 1 new\nstream error: the fetch failed\n"))
      expect(button("Fetch all").disabled).toBe(false)
   })
})

describe("Duplicate window", () => {
   it('PUTs /api/dedup {days}, 0 resets, and notices "Duplicate window set to N days"', async () => {
      const notices: string[] = []
      setNotice((m) => notices.push(m))
      const f = stubFetch(200, { dedup_days: 14 })
      await showStoreSection()
      const input = panel("Duplicate window").querySelector<HTMLInputElement>("input.dedup-in")!
      expect(input.value).toBe("30")
      input.value = "14"
      button("Save").click()
      await vi.waitFor(() => expect(notices).toEqual(["Duplicate window set to 14 days"]))
      const put = f.mock.calls.find((c) => c[0] === "/api/dedup")!
      expect(put[1]?.method).toBe("PUT")
      expect(JSON.parse(put[1]?.body as string)).toEqual({ days: 14 })

      // 0 is a value, never "empty": it resets, and the effective default shows.
      f.mockImplementation(async (url) => json(200, url === "/api/overview" ? SNAPSHOT : { dedup_days: 30 }))
      input.value = "0"
      button("Save").click()
      await vi.waitFor(() => expect(notices).toHaveLength(2))
      expect(JSON.parse(f.mock.calls.filter((c) => c[0] === "/api/dedup")[1][1]?.body as string)).toEqual({ days: 0 })
      expect(notices[1]).toBe("Duplicate window set to 30 days")
      expect(input.value).toBe("30")
   })
})

describe("sub fetch", () => {
   // D221: an address is no consent. Cold load, bookmark, a fragment
   // set from another window, Back, Forward and reload all reach show("fetch")
   // with no ask.
   it("reached by any other arrival shows the panel and its log and starts nothing", async () => {
      stubFetch()
      const scroll = vi.fn()
      Element.prototype.scrollIntoView = scroll
      vi.mocked(ctx.settle).mockClear()
      await showStoreSection("fetch")
      expect(panel("Fetch").querySelector("pre.log")).not.toBeNull()
      expect(scroll).toHaveBeenCalled()
      expect(apiStream).not.toHaveBeenCalled()
      expect(ctx.settle).not.toHaveBeenCalled()
      // Arriving again (Back, Forward) starts nothing either.
      view!.show(null)
      view!.show("fetch")
      expect(apiStream).not.toHaveBeenCalled()
   })

   it("the ask is the button's one move only: a later arrival finds it cleared", async () => {
      stubFetch()
      vi.mocked(apiStream).mockResolvedValueOnce(streamOf(frame("done", {})))
      await showStoreSection("fetch", true)
      expect(apiStream).toHaveBeenCalledTimes(1)
      await fetchAllEnded()
      view!.show(null)
      view!.show("fetch")
      expect(apiStream).toHaveBeenCalledTimes(1)
   })

   it("asked for by the Fetch all… button, starts a Fetch all on arrival and scrolls to its log", async () => {
      stubFetch()
      vi.mocked(apiStream).mockResolvedValueOnce(
         streamOf(frame("feed", { id: 3, title: "Three", new: 1 }) + frame("done", {})),
      )
      const scroll = vi.fn()
      Element.prototype.scrollIntoView = scroll
      await showStoreSection("fetch", true)
      const log = panel("Fetch").querySelector<HTMLPreElement>("pre.log")!
      await vi.waitFor(() => expect(log.textContent).toBe("#3 Three: 1 new\ndone.\n"))
      expect(apiStream).toHaveBeenCalledTimes(1)
      expect(scroll).toHaveBeenCalled()
      // Back to the top keeps the section and its log.
      view!.show(null)
      expect(log.textContent).toBe("#3 Three: 1 new\ndone.\n")
      expect(apiStream).toHaveBeenCalledTimes(1)
   })

   it("once the button's run starts, the entry is settled at the section's top (ctx.settle(null)), and the top settles nothing", async () => {
      stubFetch()
      vi.mocked(apiStream).mockResolvedValueOnce(streamOf(frame("done", {})))
      vi.mocked(ctx.settle).mockClear()
      await showStoreSection("fetch", true)
      expect(apiStream).toHaveBeenCalledTimes(1)
      expect(ctx.settle).toHaveBeenCalledExactlyOnceWith(null)
      view!.show(null)
      expect(ctx.settle).toHaveBeenCalledTimes(1)
      const log = panel("Fetch").querySelector<HTMLPreElement>("pre.log")!
      await vi.waitFor(() => expect(log.textContent).toBe("done.\n"))
   })

   it('with a cycle already running shows "a fetch is already running" and starts nothing', async () => {
      stubFetch()
      holdStream()
      await showStoreSection()
      button("Fetch all").click()
      await vi.waitFor(() => expect(apiStream).toHaveBeenCalledTimes(1))
      vi.mocked(ctx.settle).mockClear()
      open.mockImplementationOnce((_section: string, to: string) => view!.show(to))
      openFetchAll(ctx)
      const log = panel("Fetch").querySelector<HTMLPreElement>("pre.log")!
      // The panel's own cycle: nothing is written or erased, no stale line.
      expect(log.textContent).toBe("")
      expect(log.getAttribute("data-placeholder")).toContain("Idle")
      expect(button("Cancel").hidden).toBe(false)
      expect(apiStream).toHaveBeenCalledTimes(1)
      // Refused is acted on too: the address is the section's top now.
      expect(ctx.settle).toHaveBeenCalledExactlyOnceWith(null)
   })
})

describe("leaving", () => {
   // Leaving is not a Cancel (D206): the section writes nothing
   // more, but the stream is read on to its end, so the cycle still counts as
   // running for as long as the server's runs (D104).
   it("during a Fetch all writes nothing more and reads the stream on to its end", async () => {
      stubFetch()
      const s = holdStream()
      await showStoreSection()
      const log = panel("Fetch").querySelector<HTMLPreElement>("pre.log")!
      button("Fetch all").click()
      await vi.waitFor(() => expect(apiStream).toHaveBeenCalledTimes(1))
      s.push(frame("feed", { id: 0, title: "Zero", new: 1 }))
      await vi.waitFor(() => expect(log.textContent).toBe("#0 Zero: 1 new\n"))
      view!.dispose()
      view = null
      s.push(frame("feed", { id: 1, title: "One", new: 2 }))
      await settle()
      expect(s.aborted()).toBe(false)
      expect(fetchAllRunning()).toBe(true)
      s.end()
      await fetchAllEnded()
      expect(fetchAllRunning()).toBe(false)
      expect(log.textContent).toBe("#0 Zero: 1 new\n")
   })

   // Coming back at `fetch` while the run a left visit started is still going
   // starts no second cycle.
   it("then coming back at fetch says a fetch is already running and starts no second run", async () => {
      stubFetch()
      const s = holdStream()
      await showStoreSection()
      button("Fetch all").click()
      await vi.waitFor(() => expect(apiStream).toHaveBeenCalledTimes(1))
      view!.dispose()
      document.body.replaceChildren()

      await showStoreSection("fetch", true)
      const log = panel("Fetch").querySelector<HTMLPreElement>("pre.log")!
      expect(log.textContent).toBe("")
      expect(log.getAttribute("data-placeholder")).toContain("A fetch is running")
      expect(apiStream).toHaveBeenCalledTimes(1)
      expect(button("Fetch all").disabled).toBe(true)
      // The cycle ends: this visit offers Fetch all again, idle.
      s.end()
      await vi.waitFor(() => expect(button("Fetch all").disabled).toBe(false))
      expect(log.getAttribute("data-placeholder")).toContain("Idle")
      expect(log.textContent).toBe("")
      expect(apiStream).toHaveBeenCalledTimes(1)
   })

   it("during a store check abandons it and prints nothing", async () => {
      let signal: AbortSignal | undefined
      const f = vi.fn<FetchFn>((url, init) => {
         if (url === "/api/overview") return Promise.resolve(json(200, SNAPSHOT))
         signal = init?.signal ?? undefined
         return new Promise<Response>((_res, rej) =>
            init?.signal?.addEventListener("abort", () => rej(new DOMException("aborted", "AbortError"))),
         )
      })
      vi.stubGlobal("fetch", f)
      await showStoreSection()
      button("Check store").click()
      await vi.waitFor(() => expect(signal).toBeDefined())
      expect(report()).toBe("running…")
      view!.dispose()
      await settle()
      expect(signal!.aborted).toBe(true)
      expect(report()).toBe("running…")
      view = null
   })
})
