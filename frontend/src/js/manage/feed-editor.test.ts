// manage/feed-editor.ts: the feed editor dialog (admin's openFeedModal over
// the kit), the one feed card since D82. The delete question states what
// goes with the feed (D26); the /api/resolve probe carries the feed's secret
// grant and re-probes when the grant is edited (admin/preview.test.ts's
// cases, over mapi); a 409 on Save stays in the dialog (Review Focus 2);
// editFeed(0) edits feed 0 like any other (D5, D42). In edit mode the Health
// and Content sections follow the Advanced fold, read from the resident
// state's feed, and the dialog's close aborts a "Fetch now" in flight.

import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest"
import type { Feed } from "../data"
import { shimDialog } from "../testkit/dialog"
import type { FeedListView, OverviewView } from "./types"

vi.mock("../refresh", () => ({ requestRefresh: vi.fn() }))
// The resident state the Health and Content sections read (feed-health.ts),
// and the read-state accessor behind the Content section's Unread row.
const data = vi.hoisted(() => ({ db: { feeds: {} as Record<number, Feed> } }))
vi.mock("../data", () => data)
const nav = vi.hoisted(() => ({ feedUnread: vi.fn<(feed: number) => number>(() => 0) }))
vi.mock("../nav", () => nav)

import { notice, setNotice } from "./kit"
import { addFeed, deleteConfirmQuestion, editFeed, openFeedEditor } from "./feed-editor"
import { loadOverview } from "./overview"

const feed = (over: Partial<FeedListView>): FeedListView => ({
   id: 1,
   title: "News",
   url: "https://news.example/feed",
   fail_streak: 0,
   last_ok: 0,
   last_new: 0,
   total: 0,
   saved: 0,
   ...over,
})

// An external-ingest feed carrying an override on every axis — the shape
// whose probe must carry its own grant.
const FEED: FeedListView = feed({
   id: 7,
   title: "Telegram wire",
   url: "https://t.me/s/example",
   recipe: "tg",
   ingest: "srr-telegram",
   pipe: ["#default"],
   secrets: ["tg", "alerts"],
})

// The same feed as /api/state lists it (the resident state's row): healthy,
// nothing fetched, nothing stored.
const stateFeed = (over: Partial<Feed> & { id: number }): Feed => ({
   title: "News",
   url: "https://news.example/feed",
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
   total: 0,
   unread: 0,
   ...over,
})

const snapshot = (feeds: FeedListView[]): OverviewView => ({
   feeds,
   tags: [{ tag: "news", feeds: 1, articles: 3 }],
   recipes: { default: {}, tg: {} },
   gen: 1,
   last_id: -1,
   fetched_at: 0,
   total: 0,
   dedup_days: 30,
   version: "test",
})

const json = (status: number, body: unknown): Response =>
   new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } })

type FetchLike = (input: string, init?: RequestInit) => Promise<Response>
type Route = (path: string, init?: RequestInit) => Response

// A fetch answering by path: the overview snapshot for GET /api/overview,
// `routes` for the rest (default 200 {}).
function stubFetch(ov: OverviewView, routes: Record<string, Route> = {}) {
   const f = vi.fn<FetchLike>(async (input, init) => {
      const path = new URL(input, "http://localhost").pathname
      if (path === "/api/overview") return json(200, ov)
      const r = routes[path]
      return r ? r(path, init) : json(200, {})
   })
   vi.stubGlobal("fetch", f)
   return f
}

interface Sent {
   path: string
   search: string
   method?: string
   contentType?: string
   body: Record<string, unknown>
}

function sent(f: ReturnType<typeof stubFetch>, n: number): Sent {
   const [input, init] = f.mock.calls[n]
   const u = new URL(input, "http://localhost")
   return {
      path: u.pathname,
      search: u.search,
      method: init?.method,
      contentType: (init?.headers as Record<string, string> | undefined)?.["Content-Type"],
      body: typeof init?.body === "string" ? (JSON.parse(init.body) as Record<string, unknown>) : {},
   }
}

// The probe's wire shape: a POST with a JSON body and nothing on the query
// string (the server answers a GET of the route with 405).
function expectProbe(f: ReturnType<typeof stubFetch>, n: number, path: string): Record<string, unknown> {
   const s = sent(f, n)
   expect(s.path).toBe(path)
   expect(s.method).toBe("POST")
   expect(s.search).toBe("")
   expect(s.contentType).toBe("application/json")
   return s.body
}

const $ = <T extends HTMLElement>(sel: string) => document.querySelector<T>(sel)
const editor = () => $<HTMLDialogElement>("dialog.srr-mdlg.feed-editor")
const input = (id: string) => document.getElementById(id) as HTMLInputElement
const resolveStatus = (): string => $(".resolve-status")?.textContent || ""
const buttonByText = (text: string): HTMLButtonElement =>
   [...document.querySelectorAll<HTMLButtonElement>("dialog button")].find((b) => b.textContent === text)!

beforeAll(shimDialog)

beforeEach(() => {
   vi.clearAllMocks()
   document.body.replaceChildren()
   setNotice(() => {})
   data.db.feeds = {}
   nav.feedUnread.mockReset().mockReturnValue(0)
})

afterEach(() => {
   vi.unstubAllGlobals()
})

describe("deleteConfirmQuestion", () => {
   it("states the stored count and the ★ Saved count", () => {
      expect(deleteConfirmQuestion(feed({ total: 12, saved: 3 }))).toBe(
         'Delete feed "News" and its 12 stored articles (3 ★ Saved)?',
      )
   })

   it("omits the ★ Saved clause when nothing is saved", () => {
      expect(deleteConfirmQuestion(feed({ total: 1, saved: 0 }))).toBe('Delete feed "News" and its 1 stored article?')
   })
})

describe("/api/resolve probe", () => {
   it("carries the dialog's scopes and RE-PROBES when the field is edited", async () => {
      const f = stubFetch(snapshot([FEED]), {
         "/api/resolve": () => json(200, { url: FEED.url, title: "Telegram wire", items: 3 }),
      })
      await loadOverview()
      openFeedEditor(FEED)
      expect(editor()?.open).toBe(true)
      expect($("dialog h3")?.textContent).toBe("Edit feed #7")

      const urlIn = input("f_url")
      const secretsIn = input("f_secrets")
      expect(secretsIn.value).toBe("tg, alerts")

      // Probe once (Enter forces it) so checkURL's `probed` memo is armed — it
      // is keyed on the URL ALONE, which is why the re-probe below must force.
      urlIn.dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", cancelable: true }))
      await vi.waitFor(() => expect(resolveStatus()).toContain("3 items"))
      expect(f).toHaveBeenCalledTimes(2) // the overview read, then the probe
      expect(expectProbe(f, 1, "/api/resolve")).toEqual({
         url: FEED.url,
         recipe: "tg",
         ingest: "srr-telegram",
         secrets: ["tg", "alerts"],
      })

      // Editing the grant changes what the probe can authenticate as, so it must
      // re-run even though the URL did not move.
      secretsIn.value = "tg"
      secretsIn.dispatchEvent(new Event("change"))
      await vi.waitFor(() => expect(f).toHaveBeenCalledTimes(3))
      expect(expectProbe(f, 2, "/api/resolve").secrets).toEqual(["tg"])
   })

   it("sends no secrets when the scopes field is empty", async () => {
      const f = stubFetch(snapshot([{ ...FEED, secrets: [] }]), {
         "/api/resolve": () => json(200, { url: FEED.url, title: "Telegram wire", items: 3 }),
      })
      await loadOverview()
      openFeedEditor({ ...FEED, secrets: [] })

      expect(input("f_secrets").value).toBe("")
      input("f_url").dispatchEvent(new KeyboardEvent("keydown", { key: "Enter", cancelable: true }))

      await vi.waitFor(() => expect(f).toHaveBeenCalledTimes(2))
      expect(expectProbe(f, 1, "/api/resolve").secrets ?? []).toEqual([])
   })
})

describe("save", () => {
   it("a 409 on save stays in the dialog", async () => {
      const f = stubFetch(snapshot([FEED]), {
         "/api/feeds/7": () => json(409, { error: "store busy" }),
      })
      await loadOverview()
      openFeedEditor(FEED)
      buttonByText("Save").click()
      await vi.waitFor(() => expect($(".formerr")?.textContent).toContain("holds the store lock"))
      expect($(".formerr")?.textContent).toContain("store busy")
      expect(editor()?.open).toBe(true)
      const s = sent(f, 1)
      expect(s.path).toBe("/api/feeds/7")
      expect(s.method).toBe("PUT")
      expect(s.contentType).toBe("application/json")
      // The body is full-replace: every override rides it.
      expect(s.body).toMatchObject({ title: "Telegram wire", url: FEED.url, recipe: "tg", secrets: ["tg", "alerts"] })
   })

   it("a saved edit PUTs, asks for a refresh, closes and notices", async () => {
      const shown: string[] = []
      setNotice((t) => shown.push(t))
      stubFetch(snapshot([FEED]), { "/api/feeds/7": () => json(200, { ok: true }) })
      await loadOverview()
      openFeedEditor(FEED)
      input("f_title").value = "Telegram prime"
      buttonByText("Save").click()
      await vi.waitFor(() => expect(editor()).toBeNull())
      const refresh = await import("../refresh")
      expect(refresh.requestRefresh).toHaveBeenCalled()
      expect(shown).toEqual(["Updated Telegram prime"])
   })

   it("add mode POSTs /api/feeds and requires a URL", async () => {
      const f = stubFetch(snapshot([]), { "/api/feeds": () => json(200, { id: 0 }) })
      await addFeed()
      expect($("dialog h3")?.textContent).toBe("Add feed")
      buttonByText("Add feed").click()
      expect($(".formerr")?.textContent).toBe("a URL is required")
      expect(f).toHaveBeenCalledTimes(1) // the overview read only
      input("f_url").value = "https://example.com/feed"
      buttonByText("Add feed").click()
      await vi.waitFor(() => expect(editor()).toBeNull())
      const s = sent(f, 1)
      expect(s.path).toBe("/api/feeds")
      expect(s.method).toBe("POST")
      expect(s.body).toMatchObject({ url: "https://example.com/feed", pipe: [], secrets: [] })
   })
})

describe("editFeed", () => {
   it("editFeed(0) opens feed 0's editor", async () => {
      stubFetch(snapshot([feed({ id: 0, title: "Zero", url: "https://zero.example/rss" })]))
      await editFeed(0)
      expect(editor()?.open).toBe(true)
      expect($("dialog h3")?.textContent).toBe("Edit feed #0")
      expect(input("f_url").value).toBe("https://zero.example/rss")
      expect(input("f_title").value).toBe("Zero")
   })

   it("editFeed(99) notices No feed with id 99", async () => {
      const shown: string[] = []
      setNotice((t) => shown.push(t))
      stubFetch(snapshot([feed({ id: 0 })]))
      await editFeed(99)
      expect(editor()).toBeNull()
      expect(shown).toEqual(["No feed with id 99"])
   })

   it("a failed overview read is noticed, no dialog opens", async () => {
      const shown: string[] = []
      setNotice((t) => shown.push(t))
      vi.stubGlobal(
         "fetch",
         vi.fn<FetchLike>(async () => json(500, { error: "db locked" })),
      )
      await editFeed(0)
      expect(editor()).toBeNull()
      expect(shown).toEqual(["db locked"])
      expect(notice.show).toBeDefined()
   })

   it("the editor offers Delete and Preview in edit mode, neither in add mode", async () => {
      stubFetch(snapshot([FEED]))
      await loadOverview()
      openFeedEditor(FEED)
      expect(buttonByText("Delete")).toBeDefined()
      expect(buttonByText("Preview")).toBeDefined()
      editor()!.close()
      openFeedEditor(null)
      expect(buttonByText("Delete")).toBeUndefined()
      expect(buttonByText("Preview")).toBeUndefined()
   })

   it("the tag chips come from the overview and fill the tag field", async () => {
      stubFetch(snapshot([FEED]))
      await loadOverview()
      openFeedEditor(null)
      const chip = $<HTMLButtonElement>(".tag-chips .chip.choice")!
      expect(chip.textContent).toBe("news")
      chip.click()
      expect(input("f_tag").value).toBe("news")
      // The chips are redrawn on every change, so the pressed one is re-queried.
      expect($(".tag-chips .chip.choice")?.getAttribute("aria-pressed")).toBe("true")
   })
})

// The feed card's other half (D82, spec §4.6): in edit mode the Health and
// Content sections follow the Advanced fold and precede the error box, built
// from the resident state's feed; add mode and a feed the state does not list
// have neither; the dialog's close aborts a "Fetch now" in flight (Review
// Focus 2).
describe("the Health and Content sections", () => {
   const sections = (): HTMLElement[] => [...editor()!.querySelectorAll<HTMLElement>(":scope > section.srr-info-sec")]
   const titles = (): string[] => sections().map((s) => s.querySelector(".srr-info-sec-title")!.textContent!)
   const rowsOf = (sec: HTMLElement) =>
      new Map(
         [...sec.querySelectorAll(".srr-info-grid dt")].map((dt) => [
            dt.textContent,
            dt.nextElementSibling!.textContent,
         ]),
      )
   const enc = new TextEncoder()
   const frame = (event: string, payload: unknown) => `event: ${event}\ndata: ${JSON.stringify(payload)}\n\n`
   // An SSE answer that stays open until the request's signal aborts it, the
   // way a real fetch's body does.
   const heldSSE = (frames: string[], signal?: AbortSignal | null): Response =>
      new Response(
         new ReadableStream<Uint8Array>({
            start(c) {
               for (const f of frames) c.enqueue(enc.encode(f))
               signal?.addEventListener("abort", () =>
                  c.error(signal.reason ?? new DOMException("aborted", "AbortError")),
               )
            },
         }),
         { status: 200, headers: { "Content-Type": "text/event-stream" } },
      )
   const tick = () => new Promise((r) => setTimeout(r, 0))
   const settle = async () => {
      for (let i = 0; i < 10; i++) await tick()
   }

   it("edit mode appends Health then Content after Advanced and before the error box (feed 0 included, D5)", async () => {
      const zero = feed({ id: 0, title: "Zero", url: "https://zero.example/rss", fail_streak: 2, total: 12 })
      data.db.feeds = { 0: stateFeed({ id: 0, title: "Zero", ferr: "boom", fail_streak: 2, total: 12, cb: 2048 }) }
      nav.feedUnread.mockImplementation((id) => (id === 0 ? 3 : 99))
      stubFetch(snapshot([zero]))
      await editFeed(0)
      expect($("dialog h3")?.textContent).toBe("Edit feed #0")
      expect(titles()).toEqual(["Health", "Content"])
      const [health, content] = sections()
      // Placement: Advanced, Health, Content, the error box, the footer row.
      expect(health.previousElementSibling).toBe($("dialog details.adv"))
      expect(content.previousElementSibling).toBe(health)
      expect(content.nextElementSibling).toBe($("dialog .formerr"))
      expect(editor()!.lastElementChild!.classList.contains("row")).toBe(true)
      // Health reads the state's vitals and carries Fetch now.
      const hr = rowsOf(health)
      expect(hr.get("Status")).toBe("Error")
      expect(hr.get("Failed attempts")).toBe("2")
      expect(health.querySelector(".srr-info-error")?.textContent).toBe("boom")
      expect(health.querySelector<HTMLButtonElement>(".srr-info-actions .srr-info-fetch")?.textContent).toBe(
         "Fetch now",
      )
      // Content: the live counts; Retention is the editor's own field.
      const cr = rowsOf(content)
      expect(cr.get("Articles")).toBe("12")
      expect(cr.get("Unread")).toBe("3")
      expect(cr.has("Stored content")).toBe(true)
      expect(cr.has("Retention")).toBe(false)
      expect(content.querySelectorAll(".srr-info-actions")).toHaveLength(0)
      // The editor's own fields are untouched by the sections.
      expect(input("f_url").value).toBe("https://zero.example/rss")
      expect(buttonByText("Save")).toBeDefined()
      expect(buttonByText("Delete")).toBeDefined()
   })

   it("add mode has neither section", async () => {
      data.db.feeds = { 7: stateFeed({ id: 7 }) }
      stubFetch(snapshot([]))
      await addFeed()
      expect($("dialog h3")?.textContent).toBe("Add feed")
      expect(sections()).toHaveLength(0)
      expect(document.querySelectorAll("dialog .srr-info-fetch")).toHaveLength(0)
   })

   it("a feed the resident state does not list opens with neither section", async () => {
      data.db.feeds = { 1: stateFeed({ id: 1 }) } // another feed; 7 is not there yet
      stubFetch(snapshot([FEED]))
      await loadOverview()
      openFeedEditor(FEED)
      expect(editor()?.open).toBe(true)
      expect($("dialog h3")?.textContent).toBe("Edit feed #7")
      expect(sections()).toHaveLength(0)
      expect(input("f_title").value).toBe("Telegram wire")
   })

   it("closing the dialog aborts a Fetch now in flight and nothing is painted after", async () => {
      data.db.feeds = { 7: stateFeed({ id: 7, title: "Telegram wire" }) }
      let signal: AbortSignal | null | undefined
      stubFetch(snapshot([FEED]), {
         "/api/fetch": (_p, init) => {
            signal = init?.signal
            return heldSSE([frame("feed", { id: 7, title: "Telegram wire", new: 1 })], signal)
         },
      })
      await loadOverview()
      openFeedEditor(FEED)
      const btn = $<HTMLButtonElement>("dialog .srr-info-fetch")!
      btn.click()
      await settle()
      expect(signal).toBeDefined()
      expect(signal!.aborted).toBe(false)
      expect($("dialog .srr-info-new")?.textContent).toBe("1 new article")
      expect(btn.disabled).toBe(true)
      const dlg = editor()!
      const before = dlg.innerHTML
      dlg.close()
      expect(signal!.aborted).toBe(true)
      expect(editor()).toBeNull() // the kit removed it
      await settle()
      expect(dlg.innerHTML).toBe(before) // the detached dialog was not written to
      expect(btn.disabled).toBe(true)
      const refresh = await import("../refresh")
      expect(refresh.requestRefresh).not.toHaveBeenCalled() // the stream never reached its end
   })

   it("Escape closes the editor and aborts the fetch the same way", async () => {
      data.db.feeds = { 7: stateFeed({ id: 7 }) }
      let signal: AbortSignal | null | undefined
      stubFetch(snapshot([FEED]), {
         "/api/fetch": (_p, init) => {
            signal = init?.signal
            return heldSSE([], signal)
         },
      })
      await loadOverview()
      openFeedEditor(FEED)
      $<HTMLButtonElement>("dialog .srr-info-fetch")!.click()
      await settle()
      expect(signal!.aborted).toBe(false)
      editor()!.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true }))
      expect(editor()).toBeNull()
      expect(signal!.aborted).toBe(true)
   })
})
