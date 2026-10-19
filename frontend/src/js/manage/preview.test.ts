// manage/preview.ts: the /api/preview probe must carry the feed's SECRET
// GRANT (SEC5 made the grant fail-closed: without `secrets` the server
// resolves the recipe's grant alone, so an external-ingest feed previews as
// an auth failure while its real fetch is fine). The wire shape: a POST whose
// JSON body carries `secrets` as an array, and nothing on the query string
// (the server answers a GET of the route with 405). The three cases of
// admin/preview.test.ts's "/api/preview probe", over mapi.

import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest"
import { shimDialog } from "../testkit/dialog"
import type { FeedListView } from "./types"

vi.mock("../refresh", () => ({ requestRefresh: vi.fn() }))

import { openPreviewDialog, previewState, renderPreviewInto } from "./preview"

const FEED: FeedListView = {
   id: 7,
   title: "Telegram wire",
   url: "https://t.me/s/example",
   recipe: "tg",
   ingest: "srr-telegram",
   pipe: ["#default"],
   secrets: ["tg", "alerts"],
   fail_streak: 0,
   last_ok: 0,
   last_new: 0,
   total: 0,
   saved: 0,
}

type FetchLike = (input: string, init?: RequestInit) => Promise<Response>

function stubFetch(body: unknown, status = 200) {
   const f = vi.fn<FetchLike>(
      async () => new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } }),
   )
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

function expectProbe(f: ReturnType<typeof stubFetch>, n: number, path: string): Record<string, unknown> {
   const s = sent(f, n)
   expect(s.path).toBe(path)
   expect(s.method).toBe("POST")
   expect(s.search).toBe("")
   expect(s.contentType).toBe("application/json")
   return s.body
}

beforeAll(shimDialog)

beforeEach(() => {
   document.body.replaceChildren()
})

afterEach(() => {
   vi.unstubAllGlobals()
})

describe("/api/preview probe", () => {
   it("POSTs the scopes as an array, beside the pipe and ingest overrides", async () => {
      const f = stubFetch([])
      await renderPreviewInto(document.createElement("div"), FEED.url, "tg", FEED.pipe, FEED.ingest, FEED.secrets)

      expect(f).toHaveBeenCalledTimes(1)
      expect(expectProbe(f, 0, "/api/preview")).toEqual({
         url: FEED.url,
         recipe: "tg",
         pipe: ["#default"],
         ingest: "srr-telegram",
         secrets: ["tg", "alerts"],
      })
   })

   it("sends no secrets at all when the feed grants none", async () => {
      const f = stubFetch([])
      await renderPreviewInto(document.createElement("div"), FEED.url, "default")

      expect(expectProbe(f, 0, "/api/preview").secrets ?? []).toEqual([])
   })

   it("is what the Preview dialog passes the feed's own grant through", async () => {
      const f = stubFetch([{ title: "One", link: "https://example.com/1", content: "<p>hi</p>" }])
      openPreviewDialog(FEED)
      const d = document.querySelector<HTMLDialogElement>("dialog")!
      expect(d.className).toBe("srr-mdlg preview-dialog srr-mdlg-xl")
      expect(d.open).toBe(true)
      expect(d.querySelector("h3")!.textContent).toContain("Preview — Telegram wire")
      expect(d.querySelector(".chip.recipe")!.textContent).toBe("tg")

      await vi.waitFor(() => expect(f).toHaveBeenCalledTimes(1))
      expect(expectProbe(f, 0, "/api/preview").secrets).toEqual(["tg", "alerts"])
      await vi.waitFor(() => expect(d.querySelectorAll("article.preview")).toHaveLength(1))
      const frame = d.querySelector<HTMLIFrameElement>("iframe.preview-frame")!
      expect(frame.getAttribute("sandbox")).toBe("")
      expect(frame.getAttribute("srcdoc")).toBe("<p>hi</p>")
      expect(d.querySelector(".muted")!.textContent).toBe("1 articles")
      ;([...d.querySelectorAll("button")].find((b) => b.textContent === "Close") as HTMLButtonElement).click()
      expect(d.isConnected).toBe(false)
   })

   it("renders a failed probe's errText in place", async () => {
      stubFetch({ error: "store busy" }, 409)
      const out = document.createElement("div")
      await renderPreviewInto(out, FEED.url, "default")
      expect(out.textContent).toBe("the fetch loop holds the store lock — retry (store busy)")
   })

   it("previewState starts on the default recipe with no URL", () => {
      expect(previewState).toEqual({ url: "", recipe: "default" })
   })
})
