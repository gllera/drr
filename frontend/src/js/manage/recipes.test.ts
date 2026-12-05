// manage/recipes.ts: the Recipes dialog's thin wrappers (showRecipesDialog,
// openRecipeEditor), until the Settings page replaces the dialog. The table,
// the editor and the preview are tested through the section
// (settings/recipes.test.ts); here only that the old door still opens them.

import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest"
import { shimDialog } from "../testkit/dialog"
import type { OverviewView, Recipe } from "./types"

vi.mock("../refresh", () => ({ requestRefresh: vi.fn() }))

import * as refresh from "../refresh"
import { setNotice } from "./kit"
import { invalidate } from "./overview"
import { openRecipeEditor, showRecipesDialog } from "./recipes"

const json = (status: number, body: unknown): Response =>
   new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } })

const snap = (recipes: Record<string, Recipe>): OverviewView => ({
   feeds: [],
   tags: [],
   recipes,
   gen: 1,
   last_id: -1,
   fetched_at: 0,
   total: 0,
   dedup_days: 30,
   version: "test",
})

// Three recipes whose alphabetical order puts `default` in the middle.
const RECIPES: Record<string, Recipe> = {
   zeta: { pipe: ["#sanitize", "webify"] },
   default: { pipe: ["#sanitize"] },
   alpha: { ingest: "srr-telegram", secrets: ["tg", "alerts"] },
}

interface Call {
   path: string
   method?: string
   contentType?: string
   body?: unknown
}

// A fetch stub serving GET /api/overview from `current` (a mutable holder, so
// a test can move the snapshot under a mutation) and `{}` to every write.
function stubFetch(current: { snap: OverviewView }, writeStatus = 200, writeBody: unknown = {}): Call[] {
   const calls: Call[] = []
   vi.stubGlobal(
      "fetch",
      vi.fn(async (input: string, init?: RequestInit) => {
         const u = new URL(input, "http://localhost")
         calls.push({
            path: u.pathname + u.search,
            method: init?.method,
            contentType: (init?.headers as Record<string, string> | undefined)?.["Content-Type"],
            body: typeof init?.body === "string" ? JSON.parse(init.body) : undefined,
         })
         if (init?.method === "GET" && u.pathname === "/api/overview") return json(200, current.snap)
         return json(writeStatus, writeBody)
      }),
   )
   return calls
}

const dialogs = (): HTMLDialogElement[] => [...document.querySelectorAll<HTMLDialogElement>("dialog")]
const button = (root: ParentNode, text: string): HTMLButtonElement => {
   const b = [...root.querySelectorAll("button")].find((x) => x.textContent === text)
   if (!b) throw new Error(`no button "${text}"`)
   return b
}
const names = (d: HTMLDialogElement): string[] =>
   [...d.querySelectorAll("tbody tr")].map((tr) => tr.querySelector("td")!.textContent ?? "")
const inputs = (d: HTMLDialogElement): Record<string, HTMLInputElement> => {
   const out: Record<string, HTMLInputElement> = {}
   for (const i of d.querySelectorAll<HTMLInputElement>("input[name]")) out[i.name] = i
   return out
}
const type = (i: HTMLInputElement, value: string): void => {
   i.value = value
   i.dispatchEvent(new Event("input", { bubbles: true }))
}

let shown: string[]

beforeAll(shimDialog)

beforeEach(() => {
   document.body.replaceChildren()
   invalidate()
   shown = []
   setNotice((t) => shown.push(t))
   vi.mocked(refresh.requestRefresh).mockClear()
})

afterEach(() => {
   vi.unstubAllGlobals()
})

describe("the Recipes dialog wrappers", () => {
   it("the dialog lists default first, and a save from its editor redraws the table", async () => {
      const current = { snap: snap(RECIPES) }
      const calls = stubFetch(current)
      await showRecipesDialog()
      const d = dialogs()[0]
      expect(d.className).toBe("srr-mdlg recipes srr-mdlg-lg")
      expect(names(d)).toEqual(["default", "alpha", "zeta"])

      button(d, "+ New recipe").click()
      const ed = dialogs()[1]
      expect(ed.className).toBe("srr-mdlg recipe-editor")
      type(inputs(ed).name, "fresh")
      current.snap = snap({ ...RECIPES, fresh: {} })
      button(ed, "Save").click()
      await vi.waitFor(() => expect(ed.isConnected).toBe(false))
      expect(names(d)).toEqual(["default", "alpha", "fresh", "zeta"])
      expect(calls.map((c) => [c.path, c.method])).toEqual([
         ["/api/overview", "GET"],
         ["/api/recipes/fresh", "PUT"],
         ["/api/overview", "GET"],
      ])
      button(d, "Close").click()
      expect(d.isConnected).toBe(false)
   })

   it("openRecipeEditor opens the editor in its own dialog and Cancel closes it", () => {
      stubFetch({ snap: snap(RECIPES) })
      openRecipeEditor("alpha", RECIPES.alpha)
      const ed = dialogs()[0]
      expect(inputs(ed).name.disabled).toBe(true)
      expect(inputs(ed).secrets.value).toBe("tg, alerts")
      button(ed, "Cancel").click()
      expect(dialogs()).toEqual([])
   })
})
