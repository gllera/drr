// manage/feed-health.ts: the feed card's status block, notes and Content line
// (D82), ported from the picker's feed-card cases once the info card retired.
// The grade a feed's vitals earn; the Content one-liner; the status block —
// the graded button with its streak and title, the age span, the detail panel
// it toggles and what closes it — as the resident state fills it; the notes
// block beside it (the error box, "N new articles") and the "Fetch now" button
// the editor seats in its footer; what a fetch's `feed` frame does to them
// (applyFeedResult); and "Fetch now" over a mocked apiStream — the stream's
// frames move the rows, a pre-stream failure fills the box, a session error is
// the model's, every OPENED stream asks for one refresh, and an abort (the
// host dialog closing) leaves the blocks alone (Review Focus 2).

import { afterEach, beforeEach, describe, expect, it, vi } from "vitest"
import type { Feed } from "../data"
import type { FeedProgress } from "./types"

vi.mock("../refresh", () => ({ requestRefresh: vi.fn() }))
vi.mock("../api", async (importOriginal) => ({
   ...(await importOriginal<typeof import("../api")>()),
   apiStream: vi.fn(),
}))
// The read-state accessor the Content section's Unread row reads.
const nav = vi.hoisted(() => ({ feedUnread: vi.fn<(feed: number) => number>(() => 0) }))
vi.mock("../nav", () => nav)
// The resident state: feed-health.ts reads the feed it is handed, so the
// facade is a stand-in only (the editor's tests seed it).
const data = vi.hoisted(() => ({ db: { feeds: {} as Record<number, Feed> } }))
vi.mock("../data", () => data)
// Deterministic time and size formatting; the element factory and the age
// arithmetic are the real ones (feedGrade's thresholds are what is asserted).
vi.mock("../fmt", async (importOriginal) => ({
   ...(await importOriginal<typeof import("../fmt")>()),
   formatDate: (t: number) => `D${t}`,
   timeAgoProse: (t: number) => `ago${t}`,
   formatBytes: (n: number) => `${n} B`,
}))

import { apiStream, ApiError } from "../api"
import { FAIL_STREAK_CRIT, STALE_AFTER_SEC, STALE_CRIT_SEC } from "../format.gen"
import * as refresh from "../refresh"
import {
   applyFeedResult,
   buildFeedContent,
   buildFeedHealth,
   feedGrade,
   fetchNow,
   fmtTime,
   healthChip,
   infoSection,
   addRow,
   removeRow,
} from "./feed-health"

const DAY = 86400
const now = () => Math.floor(Date.now() / 1000)

// A feed as /api/state lists it: healthy, one live article, nothing stored.
const feed = (over: Partial<Feed> = {}): Feed => ({
   id: 5,
   title: "Feed5",
   url: "https://example.com/rss",
   tag: "",
   nt: false,
   exp: 0,
   wm: 0,
   ferr: "",
   last_ok: 0,
   fail_streak: 0,
   last_new: 0,
   cb: 0,
   ab: 0,
   total: 1,
   unread: 0,
   ...over,
})

const $ = <T extends HTMLElement>(sel: string, root: ParentNode = document) => root.querySelector<T>(sel)!
const $$ = <T extends HTMLElement>(sel: string, root: ParentNode = document) => [...root.querySelectorAll<T>(sel)]
// A grid's rows, label → value.
const rowsOf = (sec: ParentNode) =>
   new Map($$(".srr-info-grid dt", sec).map((dt) => [dt.textContent, dt.nextElementSibling!.textContent]))
// The status section's rows live in its detail panel.
const detailRows = (sec: ParentNode) => rowsOf($(".srr-status-detail", sec))
const pointerDown = (target: EventTarget) => target.dispatchEvent(new Event("pointerdown", { bubbles: true }))

const enc = new TextEncoder()
const frame = (event: string, payload: unknown) => `event: ${event}\ndata: ${JSON.stringify(payload)}\n\n`
const streamOf = (text: string): ReadableStream<Uint8Array> =>
   new ReadableStream<Uint8Array>({
      start(c) {
         c.enqueue(enc.encode(text))
         c.close()
      },
   })
// A stream the test ends by hand, or that errors when the signal aborts the
// way a real fetch's body does.
function openStream(
   frames: string[] = [],
   signal?: AbortSignal,
): { stream: ReadableStream<Uint8Array>; end: () => void; fail: (e: unknown) => void } {
   let ctl!: ReadableStreamDefaultController<Uint8Array>
   const stream = new ReadableStream<Uint8Array>({
      start(c) {
         ctl = c
         for (const f of frames) c.enqueue(enc.encode(f))
         signal?.addEventListener("abort", () => c.error(signal.reason ?? new DOMException("aborted", "AbortError")))
      },
   })
   return { stream, end: () => ctl.close(), fail: (e) => ctl.error(e) }
}
const tick = () => new Promise((r) => setTimeout(r, 0))
// Let the click's awaits (the stream, the reads, the finally) all settle.
const settle = async () => {
   for (let i = 0; i < 10; i++) await tick()
}

const mockStream = vi.mocked(apiStream)

// A built status block mounted in the document the way the feed card seats
// its three parts (inside a dialog when asked): the status block, the notes
// block, then the Fetch now button — siblings, none nested in another.
// Returns them with the status button and the detail rows.
function mountHealth(over: Partial<Feed> = {}, inDialog = false) {
   const ch = feed(over)
   const health = buildFeedHealth(ch)
   const dialog = inDialog ? document.createElement("dialog") : null
   const host: HTMLElement = dialog ?? document.body
   host.append(health.sec, health.notes, health.fetchBtn)
   if (dialog) document.body.append(dialog)
   return {
      ch,
      health,
      dialog,
      btn: health.fetchBtn,
      status: $<HTMLButtonElement>("button.srr-info-health", health.sec),
      detail: $(".srr-status-detail", health.sec),
      rows: () => detailRows(health.sec),
   }
}
// Everything a fetch may paint: the status block and the notes block together.
const painted = (h: { sec: HTMLElement; notes: HTMLElement }) => h.sec.innerHTML + "\n" + h.notes.innerHTML

beforeEach(() => {
   document.body.replaceChildren()
   mockStream.mockReset()
   vi.mocked(refresh.requestRefresh).mockClear()
   nav.feedUnread.mockReset().mockReturnValue(0)
   data.db.feeds = {}
})

afterEach(() => {
   vi.unstubAllGlobals()
})

describe("feedGrade", () => {
   it("a feed with no vitals is healthy", () => {
      expect(feedGrade(feed())).toBe("")
   })

   it("a fetch error is crit, whatever the age", () => {
      expect(feedGrade(feed({ ferr: "boom", last_ok: now() }))).toBe("crit")
   })

   it("a fail streak of 3 is crit; 2 is not", () => {
      expect(feedGrade(feed({ fail_streak: 3 }))).toBe("crit")
      expect(feedGrade(feed({ fail_streak: 2 }))).toBe("")
   })

   it("3 days without a successful fetch is warn, 14 is crit", () => {
      expect(feedGrade(feed({ last_ok: now() - 2 * DAY }))).toBe("")
      expect(feedGrade(feed({ last_ok: now() - 3 * DAY - 5 }))).toBe("warn")
      expect(feedGrade(feed({ last_ok: now() - 13 * DAY }))).toBe("warn")
      expect(feedGrade(feed({ last_ok: now() - 14 * DAY - 5 }))).toBe("crit")
   })

   // D115: the thresholds are drr_feed_health's own, which gen-ts emits from
   // mcp_health.go, so the reader and the MCP tool grade a feed alike.
   it("grades at the backend's generated thresholds, to the second", () => {
      vi.useFakeTimers({ now: new Date("2026-01-15T12:00:00Z") })
      try {
         const t = now()
         expect(feedGrade(feed({ fail_streak: FAIL_STREAK_CRIT }))).toBe("crit")
         expect(feedGrade(feed({ fail_streak: FAIL_STREAK_CRIT - 1 }))).toBe("")
         expect(feedGrade(feed({ last_ok: t - STALE_AFTER_SEC + 1 }))).toBe("")
         expect(feedGrade(feed({ last_ok: t - STALE_AFTER_SEC }))).toBe("warn")
         expect(feedGrade(feed({ last_ok: t - STALE_CRIT_SEC + 1 }))).toBe("warn")
         expect(feedGrade(feed({ last_ok: t - STALE_CRIT_SEC }))).toBe("crit")
      } finally {
         vi.useRealTimers()
      }
   })

   it("absent vitals (an older state) degrade to healthy", () => {
      const ch = feed()
      delete (ch as Partial<Feed>).ferr
      delete (ch as Partial<Feed>).fail_streak
      delete (ch as Partial<Feed>).last_ok
      expect(feedGrade(ch)).toBe("")
   })
})

describe("the info grid primitives", () => {
   it("infoSection builds a titled grid; addRow returns the value cell; removeRow drops the pair", () => {
      const { sec, dl } = infoSection("Health")
      expect(sec.className).toBe("srr-info-sec")
      expect($("h3.srr-info-sec-title", sec).textContent).toBe("Health")
      expect(dl.className).toBe("srr-info-grid")
      const dd = addRow(dl, "Status", healthChip("warn"))
      addRow(dl, "Articles", "3")
      expect(dd.tagName).toBe("DD")
      expect(rowsOf(sec).get("Status")).toBe("Stale")
      expect($(".srr-info-health", dd).dataset.grade).toBe("warn")
      removeRow(dd)
      expect(rowsOf(sec).has("Status")).toBe(false)
      expect(rowsOf(sec).get("Articles")).toBe("3")
   })

   it("healthChip words the three grades, the healthy one without a data-grade", () => {
      expect(healthChip("").textContent).toBe("Healthy")
      expect(healthChip("").dataset.grade).toBeUndefined()
      expect(healthChip("warn").textContent).toBe("Stale")
      expect(healthChip("crit").textContent).toBe("Error")
      expect(healthChip("crit").dataset.grade).toBe("crit")
   })

   it("fmtTime is date + age, or the fallback at 0", () => {
      expect(fmtTime(1000, "Never")).toBe("D1000 (ago1000)")
      expect(fmtTime(0, "Never")).toBe("Never")
   })
})

describe("buildFeedContent", () => {
   // D169: size, articles, the past week's count, unread — one line.
   it("one muted line: the whole footprint, articles, the past week, live unread; no retention", () => {
      nav.feedUnread.mockImplementation((id) => (id === 5 ? 1290 : 0))
      const line = buildFeedContent(feed({ total: 1234, cb: 1_234_567, ab: 89_000_000, exp: 30 }), 18)
      expect(line.tagName).toBe("P")
      expect(line.className).toBe("srr-info-content")
      const [n, u] = [(1234).toLocaleString(), (1290).toLocaleString()]
      expect(line.textContent).toBe(`~90234567 B · ${n} articles · ~18 a week · ${u} unread`)
      expect(line.textContent).not.toContain("30") // the editor's own "Expire after" field
      expect(nav.feedUnread).toHaveBeenCalledWith(5)
   })

   it("the size's split is the line's title, only when the feed has assets", () => {
      expect(buildFeedContent(feed({ cb: 512, ab: 4096 }), 0).title).toBe("512 B text · 4096 B assets")
      expect(buildFeedContent(feed({ cb: 512 }), 0).hasAttribute("title")).toBe(false)
   })

   it("a quiet week reads ~0; with no count (a feed the snapshot lacks) the part is left out", () => {
      expect(buildFeedContent(feed({ total: 6 }), 0).textContent).toBe("~0 B · 6 articles · ~0 a week · 0 unread")
      expect(buildFeedContent(feed({ total: 6 })).textContent).toBe("~0 B · 6 articles · 0 unread")
   })

   it("one article reads singular; none reads plural", () => {
      expect(buildFeedContent(feed({ total: 1, cb: 99 }), 1).textContent).toBe(
         "~99 B · 1 article · ~1 a week · 0 unread",
      )
      expect(buildFeedContent(feed({ total: 0 }), 0).textContent).toBe("~0 B · 0 articles · ~0 a week · 0 unread")
   })

   it("feed 0 reads its own unread (D5)", () => {
      nav.feedUnread.mockImplementation((id) => (id === 0 ? 2 : 99))
      expect(buildFeedContent(feed({ id: 0 }), 3).textContent).toBe("~0 B · 1 article · ~3 a week · 2 unread")
   })
})

describe("buildFeedHealth", () => {
   it("a healthy, never-fetched feed: one status line, the three times in a hidden detail panel, empty notes, Fetch now apart", () => {
      const { health, btn, status, detail, rows } = mountHealth()
      // A plain block, no section and no title: the host lays it out in its head.
      expect(health.sec.tagName).toBe("DIV")
      expect(health.sec.className).toBe("srr-feed-status")
      expect($$("h3", health.sec)).toHaveLength(0)
      // The block: the status line, then the detail panel; nothing else.
      expect([...health.sec.children].map((c) => c.className)).toEqual(["srr-status-line", "srr-status-detail"])
      const line = $(".srr-status-line", health.sec)
      expect([...line.children].map((c) => c.className)).toEqual(["srr-info-health", "srr-status-age"])
      expect(status.tagName).toBe("BUTTON")
      expect(status.type).toBe("button")
      expect(status.textContent).toBe("Healthy")
      expect(status.dataset.grade).toBeUndefined()
      expect($$(".srr-status-streak", status)).toHaveLength(0)
      expect(status.getAttribute("aria-expanded")).toBe("false")
      expect(status.getAttribute("aria-controls")).toBe("f_health_detail")
      expect(detail.id).toBe("f_health_detail")
      expect(detail.hidden).toBe(true)
      expect($(".srr-status-age", health.sec).textContent).toBe("never fetched")
      expect([...rows().keys()]).toEqual(["Last fetched", "Last new article", "Latest published"])
      expect(rows().get("Last fetched")).toBe("Never")
      expect(rows().get("Last new article")).toBe("—")
      expect(rows().get("Latest published")).toBe("—")
      // The notes block stands empty: no error box, no "N new" line yet.
      expect(health.notes.tagName).toBe("DIV")
      expect(health.notes.className).toBe("srr-status-notes")
      expect(health.notes.childElementCount).toBe(0)
      expect($$(".srr-info-error", health.notes)).toHaveLength(0)
      // Fetch now is the host's to seat (the editor's footer): a footer .btn
      // outside both blocks, with no actions row of its own.
      expect(health.sec.contains(btn)).toBe(false)
      expect(health.notes.contains(btn)).toBe(false)
      expect($$(".srr-info-actions", health.sec)).toHaveLength(0)
      expect(btn.tagName).toBe("BUTTON")
      expect(btn.type).toBe("button")
      expect(btn.className).toBe("btn srr-info-fetch")
      expect(btn.textContent).toBe("Fetch now")
   })

   it("the times come from the state's vitals, and the title repeats them one per line", () => {
      const { status, rows } = mountHealth({ last_ok: 100, last_new: 90, wm: 80 })
      expect(rows().get("Last fetched")).toBe("D100 (ago100)")
      expect(rows().get("Last new article")).toBe("D90 (ago90)")
      expect(rows().get("Latest published")).toBe("D80 (ago80)")
      expect(status.title).toBe(
         "Last fetched: D100 (ago100)\nLast new article: D90 (ago90)\nLatest published: D80 (ago80)",
      )
      expect($(".srr-status-age", status.parentElement!).textContent).toBe("fetched ago100")
   })

   it("a never-fetched feed's title carries the fallbacks", () => {
      const { status } = mountHealth()
      expect(status.title).toBe("Last fetched: Never\nLast new article: —\nLatest published: —")
   })

   it("an unhealthy feed: Error with the streak, Failed attempts, the error box in the notes with the raw text", () => {
      const { health, status, rows } = mountHealth({ ferr: "boom", fail_streak: 4 })
      expect(status.firstChild!.textContent).toBe("Error")
      expect(status.dataset.grade).toBe("crit")
      expect($(".srr-status-streak", status).textContent).toBe("×4")
      expect(rows().get("Failed attempts")).toBe("4")
      // The box is the notes block's one child; the status block carries none.
      const box = $(".srr-info-error", health.notes)
      expect(box.textContent).toBe("boom")
      expect(health.notes.childElementCount).toBe(1)
      expect(box).toBe(health.notes.lastElementChild)
      expect($$(".srr-info-error", health.sec)).toHaveLength(0)
   })

   it("a stale feed wears the amber word", () => {
      const { status } = mountHealth({ last_ok: now() - 5 * DAY })
      expect(status.textContent).toBe("Stale")
      expect(status.dataset.grade).toBe("warn")
   })

   it("a failing feed under the crit streak shows the streak on a healthy word", () => {
      const { status } = mountHealth({ fail_streak: 2 })
      expect(status.firstChild!.textContent).toBe("Healthy")
      expect($(".srr-status-streak", status).textContent).toBe("×2")
      expect(status.dataset.grade).toBeUndefined()
   })

   describe("the detail panel", () => {
      it("the status button toggles it, aria-expanded following", () => {
         const { status, detail } = mountHealth()
         status.click()
         expect(detail.hidden).toBe(false)
         expect(status.getAttribute("aria-expanded")).toBe("true")
         status.click()
         expect(detail.hidden).toBe(true)
         expect(status.getAttribute("aria-expanded")).toBe("false")
      })

      it("a pointerdown outside the panel and the button closes it; one inside does not", () => {
         const { health, status, detail } = mountHealth()
         status.click()
         pointerDown($(".srr-info-grid dt", detail))
         expect(detail.hidden).toBe(false)
         pointerDown(status)
         expect(detail.hidden).toBe(false)
         pointerDown($(".srr-status-age", health.sec))
         expect(detail.hidden).toBe(true)
         expect(status.getAttribute("aria-expanded")).toBe("false")
      })

      it("the outside listener lives on the owning dialog, only while the panel is open", () => {
         const { dialog, status, detail } = mountHealth({}, true)
         const add = vi.spyOn(dialog!, "addEventListener")
         const remove = vi.spyOn(dialog!, "removeEventListener")
         // Closed: a pointerdown anywhere is nobody's business.
         pointerDown(document.body)
         expect(detail.hidden).toBe(true)
         status.click()
         expect(add).toHaveBeenCalledWith("pointerdown", expect.any(Function))
         // A pointerdown that never reaches the dialog (outside it) is not heard either.
         pointerDown(document.body)
         expect(detail.hidden).toBe(false)
         pointerDown(dialog!)
         expect(detail.hidden).toBe(true)
         expect(remove).toHaveBeenCalledWith("pointerdown", add.mock.calls[0][1])
         // Closed again: the listener is gone.
         status.click()
         status.click()
         expect(remove).toHaveBeenCalledTimes(2)
      })

      it("the host's abort closes an open panel", () => {
         const { health, status, detail } = mountHealth()
         status.click()
         health.abort()
         expect(detail.hidden).toBe(true)
         expect(status.getAttribute("aria-expanded")).toBe("false")
      })
   })
})

describe("applyFeedResult", () => {
   const ok = (n: number): FeedProgress => ({ id: 5, title: "Feed5", new: n })
   const bad = (msg: string): FeedProgress => ({ id: 5, title: "Feed5", error: msg, new: 0 })

   it("a success: Healthy, the age and Last fetched now, new articles move Last new and add the line", () => {
      const { health, status, rows } = mountHealth({ last_ok: 0, last_new: 0 })
      expect($(".srr-status-age", health.sec).textContent).toBe("never fetched")
      applyFeedResult(health.rows, ok(2))
      expect(status.textContent).toBe("Healthy")
      const t = Number(/^D(\d+)/.exec(rows().get("Last fetched")!)![1])
      expect(Math.abs(t - now())).toBeLessThanOrEqual(2)
      expect($(".srr-status-age", health.sec).textContent).toBe(`fetched ago${t}`)
      expect(status.title.startsWith(`Last fetched: D${t} (ago${t})\nLast new article: D`)).toBe(true)
      expect(rows().get("Last new article")!.startsWith("D")).toBe(true)
      const line = $(".srr-info-new", health.notes)
      expect(line.textContent).toBe("2 new articles")
      expect(line).toBe(health.notes.firstElementChild) // the notes block's first line
      expect(health.notes.childElementCount).toBe(1)
      expect($$(".srr-info-new", health.sec)).toHaveLength(0)
   })

   it("one new article reads singular; a quiet success adds no line and leaves Last new alone", () => {
      const { health, rows } = mountHealth()
      applyFeedResult(health.rows, ok(1))
      expect($(".srr-info-new", health.notes).textContent).toBe("1 new article")
      const { health: quiet, rows: quietRows } = mountHealth({ last_new: 0 })
      applyFeedResult(quiet.rows, ok(0))
      expect($$(".srr-info-new", quiet.notes)).toHaveLength(0)
      expect(quietRows().get("Last new article")).toBe("—")
      expect(rows().get("Last fetched")!.startsWith("D")).toBe(true)
   })

   it("a failure: Error ×N, the streak bumps (the row created on the first), the box carries the message, Last fetched stands", () => {
      const { health, status, rows } = mountHealth()
      expect(rows().has("Failed attempts")).toBe(false)
      applyFeedResult(health.rows, bad("boom: 503"))
      expect(status.firstChild!.textContent).toBe("Error")
      expect(status.dataset.grade).toBe("crit")
      expect($(".srr-status-streak", status).textContent).toBe("×1")
      expect(rows().get("Failed attempts")).toBe("1")
      expect($(".srr-info-error", health.notes).textContent).toBe("boom: 503")
      expect(rows().get("Last fetched")).toBe("Never") // a failure is not a fetch
      expect($(".srr-status-age", health.sec).textContent).toBe("never fetched")
      applyFeedResult(health.rows, bad("boom again"))
      expect(rows().get("Failed attempts")).toBe("2")
      expect($(".srr-status-streak", status).textContent).toBe("×2")
      expect($$(".srr-status-streak", status)).toHaveLength(1)
      expect($$(".srr-info-error", health.notes)).toHaveLength(1) // the box is reused
      expect($(".srr-info-error", health.notes).textContent).toBe("boom again")
   })

   it("a failure on a feed already failing continues its streak", () => {
      const { health, status, rows } = mountHealth({ fail_streak: 2 })
      applyFeedResult(health.rows, bad("boom"))
      expect(rows().get("Failed attempts")).toBe("3")
      expect($(".srr-status-streak", status).textContent).toBe("×3")
   })

   it("a success after failures clears the streak, its row and the box", () => {
      const { health, status, rows } = mountHealth({ ferr: "old", fail_streak: 4 })
      expect($(".srr-status-streak", status).textContent).toBe("×4")
      applyFeedResult(health.rows, ok(0))
      expect(rows().has("Failed attempts")).toBe(false)
      expect($$(".srr-info-error", health.notes)).toHaveLength(0)
      expect(status.textContent).toBe("Healthy")
      expect(status.dataset.grade).toBeUndefined()
      expect($$(".srr-status-streak", status)).toHaveLength(0)
      expect(health.rows.streak).toBe(0)
      expect(health.rows.error).toBeNull()
      expect(health.rows.failed).toBeNull()
   })

   it("a success leaves an open detail panel open", () => {
      const { health, status, detail } = mountHealth()
      status.click()
      applyFeedResult(health.rows, ok(1))
      expect(detail.hidden).toBe(false)
      expect(status.getAttribute("aria-expanded")).toBe("true")
   })
})

describe("Fetch now", () => {
   it("POSTs /api/fetch?id= through apiStream, streams the feed frame into the rows, refreshes once at the END", async () => {
      const held = openStream([frame("feed", { id: 5, title: "Feed5", new: 2 }), frame("done", { status: "ok" })])
      mockStream.mockResolvedValueOnce(held.stream)
      const { health, btn, rows } = mountHealth({ last_ok: 0, last_new: 0 })
      expect(rows().get("Last fetched")).toBe("Never")
      btn.click()
      expect(btn.disabled).toBe(true)
      expect(btn.textContent).toBe("Fetching…")
      await settle()
      expect(mockStream).toHaveBeenCalledTimes(1)
      expect(mockStream.mock.calls[0][0]).toBe("/api/fetch")
      expect(mockStream.mock.calls[0][1]).toEqual([["id", "5"]])
      expect(mockStream.mock.calls[0][2]?.signal).toBeInstanceOf(AbortSignal)
      // The frames are in: the rows moved while the stream is still open.
      expect($("button.srr-info-health", health.sec).textContent).toBe("Healthy")
      expect(rows().get("Last fetched")!.startsWith("D")).toBe(true)
      expect($(".srr-info-new", health.notes).textContent).toBe("2 new articles")
      // The refresh waits for the stream's end, not the done frame.
      expect(refresh.requestRefresh).not.toHaveBeenCalled()
      expect(btn.disabled).toBe(true)
      held.end()
      await settle()
      expect(btn.disabled).toBe(false)
      expect(btn.textContent).toBe("Fetch now")
      expect(refresh.requestRefresh).toHaveBeenCalledTimes(1)
   })

   it("feed 0 fetches id=0 (D5)", async () => {
      mockStream.mockResolvedValueOnce(streamOf(frame("done", { status: "ok" })))
      const { btn } = mountHealth({ id: 0 })
      btn.click()
      await settle()
      expect(mockStream.mock.calls[0][1]).toEqual([["id", "0"]])
   })

   it("a frame for another feed leaves the section alone; the opened stream still refreshes", async () => {
      mockStream.mockResolvedValueOnce(
         streamOf(frame("feed", { id: 7, title: "Other", new: 9 }) + frame("done", { status: "ok" })),
      )
      const { health, btn, rows } = mountHealth()
      btn.click()
      await settle()
      expect(rows().get("Last fetched")).toBe("Never")
      expect($$(".srr-info-new", health.notes)).toHaveLength(0)
      expect(refresh.requestRefresh).toHaveBeenCalledTimes(1)
   })

   it("a done frame naming the feed in skipped says it was not fetched; one naming another feed says nothing (D140)", async () => {
      const notFetched =
         "Not fetched: this feed uses #ai and the server's AI transforms are off (no ai-key-file, or a configuration error)."
      mockStream.mockResolvedValueOnce(streamOf(frame("done", { status: "ok", skipped: [5] })))
      const { health, btn, rows } = mountHealth()
      btn.click()
      await settle()
      expect($$(".srr-info-new", health.notes).map((n) => n.textContent)).toEqual([notFetched])
      // Not a fetch: the rows stay, and it is no error.
      expect(rows().get("Last fetched")).toBe("Never")
      expect($("button.srr-info-health", health.sec).textContent).toBe("Healthy")
      expect($$(".srr-info-error", health.notes)).toHaveLength(0)
      expect(refresh.requestRefresh).toHaveBeenCalledTimes(1)
      mockStream.mockResolvedValueOnce(streamOf(frame("done", { status: "ok", skipped: [7] })))
      btn.click()
      await settle()
      expect($$(".srr-info-new", health.notes)).toHaveLength(0)
   })

   it("feed 0 named in skipped is not fetched either (D5)", async () => {
      mockStream.mockResolvedValueOnce(streamOf(frame("done", { status: "ok", skipped: [0] })))
      const { health, btn } = mountHealth({ id: 0 })
      btn.click()
      await settle()
      expect($(".srr-info-new", health.notes).textContent).toBe(
         "Not fetched: this feed uses #ai and the server's AI transforms are off (no ai-key-file, or a configuration error).",
      )
   })

   it("an error frame lands in the box with its text and bumps Failed attempts; the button comes back", async () => {
      mockStream.mockResolvedValueOnce(
         streamOf(
            frame("feed", { id: 5, title: "Feed5", error: "boom: 503", new: 0 }) +
               frame("error", { error: "boom: 503" }),
         ),
      )
      const { health, btn, rows } = mountHealth({ fail_streak: 2 })
      expect($$(".srr-info-error", health.notes)).toHaveLength(0)
      btn.click()
      await settle()
      expect($(".srr-info-error", health.notes).textContent).toBe("boom: 503")
      expect($$(".srr-info-error", health.notes)).toHaveLength(1) // the error frame reuses the box
      expect($(".srr-info-error", health.notes)).toBe(health.notes.lastElementChild) // after any "N new" line
      expect(rows().get("Failed attempts")).toBe("3")
      expect($("button.srr-info-health", health.sec).firstChild!.textContent).toBe("Error")
      expect($(".srr-status-streak", health.sec).textContent).toBe("×3")
      expect(rows().get("Last fetched")).toBe("Never")
      expect(refresh.requestRefresh).toHaveBeenCalledTimes(1)
      expect(btn.disabled).toBe(false)
      expect(btn.textContent).toBe("Fetch now")
   })

   it("an error frame without a message says the fetch failed", async () => {
      mockStream.mockResolvedValueOnce(streamOf(frame("error", null)))
      const { health, btn } = mountHealth()
      btn.click()
      await settle()
      expect($(".srr-info-error", health.notes).textContent).toBe("The fetch failed")
   })

   it("a first failure creates Failed attempts; a later success clears it and the box", async () => {
      mockStream.mockResolvedValueOnce(
         streamOf(frame("feed", { id: 5, title: "Feed5", error: "boom", new: 0 }) + frame("error", { error: "boom" })),
      )
      const { health, btn, rows } = mountHealth()
      btn.click()
      await settle()
      expect(rows().get("Failed attempts")).toBe("1")
      mockStream.mockResolvedValueOnce(
         streamOf(frame("feed", { id: 5, title: "Feed5", new: 0 }) + frame("done", { status: "ok" })),
      )
      btn.click()
      await settle()
      expect(rows().has("Failed attempts")).toBe(false)
      expect($$(".srr-info-error", health.notes)).toHaveLength(0)
      expect($("button.srr-info-health", health.sec).textContent).toBe("Healthy")
      expect($$(".srr-status-streak", health.sec)).toHaveLength(0)
      expect(refresh.requestRefresh).toHaveBeenCalledTimes(2)
   })

   it("a pre-stream 409 shows its message, re-enables the button and asks for no refresh", async () => {
      mockStream.mockRejectedValueOnce(
         new ApiError(
            "http",
            409,
            "store busy: the fetch loop holds the lock",
            "store busy: the fetch loop holds the lock",
         ),
      )
      const { health, btn } = mountHealth()
      btn.click()
      expect(btn.textContent).toBe("Fetching…")
      await settle()
      expect($(".srr-info-error", health.notes).textContent).toBe("store busy: the fetch loop holds the lock")
      expect(btn.disabled).toBe(false)
      expect(btn.textContent).toBe("Fetch now")
      expect(refresh.requestRefresh).not.toHaveBeenCalled()
   })

   it("a session error before the stream writes nothing: the prompt is the model's", async () => {
      mockStream.mockRejectedValueOnce(new ApiError("session", 200, "POST /api/fetch: session expired"))
      const { health, btn } = mountHealth()
      btn.click()
      await settle()
      expect($$(".srr-info-error", health.notes)).toHaveLength(0)
      expect(btn.disabled).toBe(false)
      expect(btn.textContent).toBe("Fetch now")
      expect(refresh.requestRefresh).not.toHaveBeenCalled()
   })

   it("a transport failure mid-stream shows the error, re-enables the button and still refreshes once", async () => {
      const held = openStream()
      mockStream.mockResolvedValueOnce(held.stream)
      const { health, btn } = mountHealth()
      btn.click()
      await settle()
      held.fail(new TypeError("network error"))
      await settle()
      expect($(".srr-info-error", health.notes).textContent).toContain("network error")
      expect(btn.disabled).toBe(false)
      expect(btn.textContent).toBe("Fetch now")
      expect(refresh.requestRefresh).toHaveBeenCalledTimes(1)
   })

   it("a stream that ends without a done frame still asks for one refresh", async () => {
      mockStream.mockResolvedValueOnce(streamOf(frame("feed", { id: 5, title: "Feed5", new: 1 })))
      const { health, btn } = mountHealth()
      btn.click()
      await settle()
      expect($(".srr-info-new", health.notes).textContent).toBe("1 new article")
      expect(refresh.requestRefresh).toHaveBeenCalledTimes(1)
   })

   it("a second fetch on the same section clears the last run's new-articles line", async () => {
      mockStream.mockResolvedValueOnce(
         streamOf(frame("feed", { id: 5, title: "Feed5", new: 2 }) + frame("done", { status: "ok" })),
      )
      const { health, btn } = mountHealth()
      btn.click()
      await settle()
      expect($(".srr-info-new", health.notes).textContent).toBe("2 new articles")
      mockStream.mockResolvedValueOnce(
         streamOf(frame("feed", { id: 5, title: "Feed5", new: 0 }) + frame("done", { status: "ok" })),
      )
      btn.click()
      await settle()
      expect($$(".srr-info-new", health.notes)).toHaveLength(0)
      expect(refresh.requestRefresh).toHaveBeenCalledTimes(2)
   })

   it("abort mid-stream (the dialog closing) aborts the request and writes nothing after it", async () => {
      let held!: ReturnType<typeof openStream>
      mockStream.mockImplementationOnce(async (_p, _q, o) => {
         held = openStream([frame("feed", { id: 5, title: "Feed5", new: 1 })], o?.signal)
         return held.stream
      })
      const { health, btn } = mountHealth()
      btn.click()
      await settle()
      const signal = mockStream.mock.calls[0][2]!.signal!
      expect(signal.aborted).toBe(false)
      expect($(".srr-info-new", health.notes).textContent).toBe("1 new article")
      const before = painted(health)
      health.abort()
      expect(signal.aborted).toBe(true)
      await settle()
      expect(painted(health)).toBe(before) // the button stays as it was: nothing painted after the close
      expect(btn.disabled).toBe(true)
      expect(refresh.requestRefresh).not.toHaveBeenCalled() // the stream never reached its end
   })

   it("abort before the stream opens: the rejection is swallowed, nothing is written, no refresh", async () => {
      let reject!: (e: unknown) => void
      mockStream.mockImplementationOnce(
         (_p, _q, o) =>
            new Promise<ReadableStream<Uint8Array>>((_res, rej) => {
               reject = rej
               o?.signal?.addEventListener("abort", () => rej(new ApiError("abort", 0, "POST /api/fetch: aborted")))
            }),
      )
      const { health, btn } = mountHealth()
      btn.click()
      await tick()
      const before = painted(health)
      health.abort()
      await settle()
      expect(painted(health)).toBe(before)
      expect($$(".srr-info-error", health.notes)).toHaveLength(0)
      expect(refresh.requestRefresh).not.toHaveBeenCalled()
      expect(reject).toBeDefined()
   })

   it("abort with no fetch in flight is a no-op", () => {
      const { health } = mountHealth()
      expect(() => health.abort()).not.toThrow()
      expect(mockStream).not.toHaveBeenCalled()
   })

   it("fetchNow with an already-aborted controller touches nothing but the button it was handed", async () => {
      mockStream.mockRejectedValueOnce(new ApiError("abort", 0, "POST /api/fetch: aborted"))
      const { ch, health, btn } = mountHealth()
      const ctl = new AbortController()
      ctl.abort()
      await fetchNow(ch, health.rows, btn, ctl)
      expect(btn.disabled).toBe(true) // the finally stands down on an aborted controller
      expect(btn.textContent).toBe("Fetching…")
      expect($$(".srr-info-error", health.notes)).toHaveLength(0)
      expect(refresh.requestRefresh).not.toHaveBeenCalled()
   })
})
