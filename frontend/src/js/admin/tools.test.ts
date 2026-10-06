// The Tools tab's store check (D25): one button that POSTs /api/store/check
// with no body and prints the report. The from-hash lookup went with
// `srr inspect`. The route answers 404 until `drr store check` lands (step 2d),
// so the fetch is stubbed here.

import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest"
import { renderers, state } from "./store"
import type { OverviewView } from "./types"
import "./tools" // side effect: registers renderers.tools

const SNAPSHOT: OverviewView = {
   feeds: [],
   tags: [],
   recipes: { default: {} },
   gen: 7,
   last_id: -1,
   fetched_at: 0,
   total: 0,
   dedup_days: 30,
   version: "test",
}

type FetchLike = (
   input: string,
   init?: RequestInit,
) => Promise<{
   ok: boolean
   status: number
   statusText: string
   text: () => Promise<string>
}>

function stubFetch(status: number, body: unknown) {
   const f = vi.fn<FetchLike>(async () => ({
      ok: status < 400,
      status,
      statusText: "",
      text: async () => JSON.stringify(body),
   }))
   vi.stubGlobal("fetch", f)
   return f
}

const checkButton = (): HTMLButtonElement | undefined =>
   [...document.querySelectorAll<HTMLButtonElement>("#tools button")].find((b) => b.textContent === "Check store")

// The report <pre> is the store-check panel's only log.
const report = (): string => {
   const panel = [...document.querySelectorAll("#tools section.panel")].find(
      (s) => s.querySelector("h3")?.textContent === "Store check",
   )
   return panel?.querySelector("pre")?.textContent ?? ""
}

// Clicking runs an async handler; wait for its fetch → text → render chain.
const settle = () => new Promise((r) => setTimeout(r, 0))

beforeAll(() => {
   const d = document.createElement("div")
   d.id = "tools"
   document.body.append(d)
})

beforeEach(() => {
   state.snapshot = { ...SNAPSHOT }
   renderers.tools()
})

afterEach(() => {
   vi.unstubAllGlobals()
})

describe("store check", () => {
   it("POSTs /api/store/check with no body and prints the report", async () => {
      const f = stubFetch(200, { ok: true, report: "store ok: 3 articles" })
      checkButton()!.click()
      await settle()

      expect(f).toHaveBeenCalledTimes(1)
      const [path, init] = f.mock.calls[0]
      expect(path).toBe("/api/store/check")
      expect(init?.method).toBe("POST")
      expect(init?.body).toBeUndefined()
      expect(report()).toBe("store ok: 3 articles")
   })

   it("prefixes a failed check with FAILED and its error", async () => {
      stubFetch(200, {
         ok: false,
         error: "2 errors",
         report: "feed 1: cb drift",
      })
      checkButton()!.click()
      await settle()
      expect(report()).toBe("FAILED: 2 errors\n\nfeed 1: cb drift")
   })

   it("prints the server's error when the route is missing", async () => {
      stubFetch(404, { error: "not found" })
      checkButton()!.click()
      await settle()
      expect(report()).toBe("not found")
   })

   it("has no from-hash lookup and no inspect panel", () => {
      expect(document.querySelector("#tools input.hash-in")).toBeNull()
      const labels = [...document.querySelectorAll("#tools button")].map((b) => b.textContent)
      expect(labels).not.toContain("From hash")
      expect(labels).not.toContain("Validate store")
      const headings = [...document.querySelectorAll("#tools h3")].map((h) => h.textContent)
      expect(headings).not.toContain("Inspect")
   })
})

describe("generation readout", () => {
   it("shows the store's gen (D26), not srr's manifest number", () => {
      expect(document.querySelector("#tools .gen-readout")?.textContent).toBe("gen 7")
   })
})
