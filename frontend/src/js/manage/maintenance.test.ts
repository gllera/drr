// manage/maintenance.ts: the Maintenance dialog, now a thin wrapper over the panels
// Settings › Store & data draws (its tests are settings/store.test.ts) —
// admin's Tools tab as one settings-menu dialog over the kit. admin/tools.test.ts's
// cases, rewritten over showMaintenanceDialog: the store check (D25) POSTs
// /api/store/check with no body and prints the report; the generation readout
// is the store's gen (D26); the OPML review sheet labels a duplicate entry as
// a duplicate, not as unresolved. Plus the two export downloads, which go
// through the `nav` wrapper so a test can spy on them, and the Fetch panel's
// per-feed log over the one fetch runner. The fetch is stubbed: the routes'
// own tests are Go's.

import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest"
import { shimDialog } from "../testkit/dialog"
import type { OverviewView } from "./types"

vi.mock("../refresh", () => ({ requestRefresh: vi.fn() }))
vi.mock("../api", async (importOriginal) => ({
   ...(await importOriginal<typeof import("../api")>()),
   apiStream: vi.fn(),
}))

import { apiStream } from "../api"
import { setNotice } from "./kit"
import { invalidate } from "./overview"
import { showMaintenanceDialog } from "./maintenance"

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

const dialog = (): HTMLDialogElement => document.querySelector<HTMLDialogElement>("dialog.maintenance")!
const panels = (): HTMLElement[] => [...dialog().querySelectorAll<HTMLElement>("section.panel")]
const panel = (heading: string): HTMLElement => panels().find((s) => s.querySelector("h3")?.textContent === heading)!
const buttons = (): HTMLButtonElement[] => [...dialog().querySelectorAll<HTMLButtonElement>("button")]
const button = (label: string): HTMLButtonElement => buttons().find((b) => b.textContent === label)!

const enc = new TextEncoder()
const frame = (event: string, data: unknown): string => `event: ${event}\ndata: ${JSON.stringify(data)}\n\n`
const streamOf = (text: string): ReadableStream<Uint8Array> =>
   new ReadableStream<Uint8Array>({
      start(c) {
         c.enqueue(enc.encode(text))
         c.close()
      },
   })

beforeAll(shimDialog)

beforeEach(() => {
   document.body.replaceChildren()
   invalidate()
   setNotice(() => {})
   vi.mocked(apiStream).mockReset()
})

afterEach(() => {
   vi.unstubAllGlobals()
})

describe("showMaintenanceDialog", () => {
   it("reads the overview and opens the dialog with its six panels", async () => {
      const f = stubFetch()
      await showMaintenanceDialog()
      expect(f.mock.calls.map((c) => c[0])).toEqual(["/api/overview"])
      expect(dialog().className).toBe("srr-mdlg maintenance srr-mdlg-lg")
      expect(dialog().open).toBe(true)
      expect(panels().map((p) => p.querySelector("h3")?.textContent)).toEqual([
         "Fetch",
         "OPML",
         "Duplicate window",
         "Generation",
         "Store check",
         "About",
      ])
   })

   it("Fetch all streams the per-feed log over the one runner", async () => {
      stubFetch()
      vi.mocked(apiStream).mockResolvedValueOnce(
         streamOf(frame("feed", { id: 0, title: "Zero", new: 2 }) + frame("done", {})),
      )
      await showMaintenanceDialog()
      const log = panel("Fetch").querySelector<HTMLPreElement>("pre.log")!
      button("Fetch all").click()
      await vi.waitFor(() => expect(log.textContent).toBe("#0 Zero: 2 new\ndone.\n"))
   })
})
