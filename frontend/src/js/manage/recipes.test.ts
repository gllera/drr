// manage/recipes.ts: the Recipes dialog (the settings menu's "Recipes…") and
// its recipe editor, admin's Recipes tab over the manage kit. The table lists
// the snapshot's recipes with `default` pinned first; the editor PUTs a
// full-replace body (ingest, pipe, secrets — the secret grant as an array, or
// a save wipes it); `default` cannot be deleted; and after a save or a delete
// the open Recipes dialog redraws from the re-read snapshot, so the row the
// editor just wrote shows without a reopen.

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

describe("showRecipesDialog", () => {
   it("lists the recipes sorted with default first", async () => {
      const calls = stubFetch({ snap: snap(RECIPES) })
      await showRecipesDialog()

      expect(calls.map((c) => [c.path, c.method])).toEqual([["/api/overview", "GET"]])
      const d = dialogs()[0]
      expect(d.className).toBe("srr-mdlg recipes srr-mdlg-lg")
      expect(d.open).toBe(true)
      expect(d.querySelector("h3")!.textContent).toBe("Recipes")
      expect(button(d, "+ New recipe").className).toBe("btn primary")
      expect([...d.querySelectorAll("thead th")].map((th) => th.textContent)).toEqual([
         "name",
         "ingest",
         "pipe",
         "secrets",
         "",
      ])
      expect(names(d)).toEqual(["default", "alpha", "zeta"])

      const rows = [...d.querySelectorAll("tbody tr")]
      // default: no ingest → the implicit "#feed", one pipe token.
      expect(rows[0].querySelectorAll("td")[1].textContent).toBe("#feed")
      expect(rows[0].querySelectorAll("td")[1].querySelector(".muted")).not.toBeNull()
      expect([...rows[0].querySelectorAll(".pipe .tok")].map((t) => t.textContent)).toEqual(["#sanitize"])
      // alpha: an ingest chip, no pipe, two secret chips.
      expect(rows[1].querySelectorAll("td")[1].querySelector(".chip")!.textContent).toBe("srr-telegram")
      expect(rows[1].querySelectorAll("td")[2].textContent).toBe("—")
      expect([...rows[1].querySelectorAll("td")[3].querySelectorAll(".chip")].map((c) => c.textContent)).toEqual([
         "tg",
         "alerts",
      ])
      // zeta: two tokens joined by an arrow, the built-in tinted.
      const toks = [...rows[2].querySelectorAll(".pipe .tok")]
      expect(toks.map((t) => t.textContent)).toEqual(["#sanitize", "webify"])
      expect(toks[0].classList.contains("builtin")).toBe(true)
      expect(rows[2].querySelector(".pipe .arrow")).not.toBeNull()
      // Every row has its Edit button.
      expect(rows.map((r) => r.querySelector<HTMLButtonElement>("td.actions button")!.title)).toEqual([
         "Edit",
         "Edit",
         "Edit",
      ])

      // The preview panel, with the recipe select over the snapshot's recipes.
      const panel = d.querySelector(".preview-panel")!
      expect(panel.querySelector(".section-head")!.textContent).toBe("Preview a recipe against a URL")
      expect(panel.querySelector("input.preview-url")).not.toBeNull()
      expect([...panel.querySelectorAll("select option")].map((o) => o.textContent)).toEqual([
         "default",
         "alpha",
         "zeta",
      ])
      expect(button(panel, "Preview")).toBeDefined()

      button(d, "Close").click()
      expect(d.isConnected).toBe(false)
   })

   it("a failed overview read notices errText and opens nothing", async () => {
      vi.stubGlobal(
         "fetch",
         vi.fn(async () => json(409, { error: "store busy" })),
      )
      await showRecipesDialog()
      expect(dialogs()).toEqual([])
      expect(shown).toEqual(["the fetch loop holds the store lock — retry (store busy)"])
   })

   it("+ New recipe opens the editor above the dialog, and Edit opens it on that recipe", async () => {
      stubFetch({ snap: snap(RECIPES) })
      await showRecipesDialog()
      const d = dialogs()[0]
      button(d, "+ New recipe").click()
      expect(dialogs()).toHaveLength(2)
      const ed = dialogs()[1]
      expect(ed.className).toBe("srr-mdlg recipe-editor")
      expect(ed.querySelector("h3")!.textContent).toBe("New recipe")
      expect(inputs(ed).name.disabled).toBe(false)
      expect(inputs(ed).name.value).toBe("")
      ed.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true }))
      expect(dialogs()).toEqual([d])
      expect(d.open).toBe(true)

      d.querySelectorAll<HTMLButtonElement>("td.actions button")[1].click()
      const ed2 = dialogs()[1]
      expect(ed2.querySelector("h3")!.textContent).toBe("Edit recipe")
      expect(inputs(ed2).name.value).toBe("alpha")
      expect(inputs(ed2).name.disabled).toBe(true)
      expect(inputs(ed2).ingest.value).toBe("srr-telegram")
      expect(inputs(ed2).secrets.value).toBe("tg, alerts")
   })
})

describe("openRecipeEditor", () => {
   it("the editor PUTs ingest, pipe and secrets as an array", async () => {
      const calls = stubFetch({ snap: snap(RECIPES) })
      openRecipeEditor("tg feed", { ingest: "srr-telegram", pipe: ["#sanitize"], secrets: ["tg"] })
      const ed = dialogs()[0]
      const steps = ed.querySelectorAll<HTMLInputElement>(".steps .step input")
      expect([...steps].map((s) => s.value)).toEqual(["#sanitize"])
      type(inputs(ed).ingest, " srr-x ")
      button(ed, "+ step").click()
      const steps2 = ed.querySelectorAll<HTMLInputElement>(".steps .step input")
      expect(steps2).toHaveLength(2)
      type(steps2[1], " webify ")
      type(inputs(ed).secrets, "tg, alerts  x")
      button(ed, "Save").click()

      await vi.waitFor(() => expect(ed.isConnected).toBe(false))
      expect(calls.map((c) => [c.path, c.method])).toEqual([
         ["/api/recipes/tg%20feed", "PUT"],
         ["/api/overview", "GET"],
      ])
      expect(calls[0].contentType).toBe("application/json")
      expect(calls[0].body).toEqual({ ingest: "srr-x", pipe: ["#sanitize", "webify"], secrets: ["tg", "alerts", "x"] })
      expect(refresh.requestRefresh).toHaveBeenCalledTimes(1)
      expect(shown).toEqual(["Updated recipe tg feed"])
   })

   it("a blank name is refused in place; a 409 stays in the dialog with the lock message", async () => {
      const calls = stubFetch({ snap: snap(RECIPES) }, 409, { error: "store busy" })
      openRecipeEditor(null, null)
      const ed = dialogs()[0]
      button(ed, "Save").click()
      expect(ed.querySelector(".formerr")!.textContent).toBe("name required")
      expect(calls).toEqual([])

      type(inputs(ed).name, "fresh")
      button(ed, "Save").click()
      await vi.waitFor(() =>
         expect(ed.querySelector(".formerr")!.textContent).toBe(
            "the fetch loop holds the store lock — retry (store busy)",
         ),
      )
      expect(ed.open).toBe(true)
      expect(calls.map((c) => [c.path, c.method])).toEqual([["/api/recipes/fresh", "PUT"]])
      expect(calls[0].body).toEqual({ ingest: "", pipe: [], secrets: [] })
   })

   it("default has no Delete button", () => {
      openRecipeEditor("default", { pipe: ["#sanitize"] })
      const dflt = dialogs()[0]
      expect(dflt.querySelector("button.delete-left")).toBeNull()
      expect(button(dflt, "Save")).toBeDefined()
      expect(dflt.querySelector(".steps .muted")).toBeNull() // it has a step, so no empty note
      dflt.close()

      openRecipeEditor("other", {})
      const other = dialogs()[0]
      expect(other.querySelector("button.delete-left")!.textContent).toBe("Delete")
      expect(other.querySelector(".steps .muted")!.textContent).toBe("inherits the default recipe's pipe")
      other.close()

      openRecipeEditor("default", {})
      expect(dialogs()[0].querySelector(".steps .muted")!.textContent).toBe(
         "no steps — articles pass through unchanged",
      )
      dialogs()[0].close()

      openRecipeEditor(null, null)
      expect(dialogs()[0].querySelector("button.delete-left")).toBeNull()
   })
})

describe("the open Recipes dialog follows a mutation", () => {
   it("a save redraws the table", async () => {
      const current = { snap: snap({ default: {} }) }
      const calls = stubFetch(current)
      await showRecipesDialog()
      const d = dialogs()[0]
      expect(names(d)).toEqual(["default"])

      button(d, "+ New recipe").click()
      const ed = dialogs()[1]
      type(inputs(ed).name, "fresh")
      type(inputs(ed).ingest, "srr-x")
      // The store now has the recipe: the re-read after the PUT sees it.
      current.snap = snap({ default: {}, fresh: { ingest: "srr-x" } })
      button(ed, "Save").click()

      await vi.waitFor(() => expect(ed.isConnected).toBe(false))
      expect(d.open).toBe(true)
      expect(d.isConnected).toBe(true)
      expect(names(d)).toEqual(["default", "fresh"])
      expect(calls.map((c) => [c.path, c.method])).toEqual([
         ["/api/overview", "GET"],
         ["/api/recipes/fresh", "PUT"],
         ["/api/overview", "GET"],
      ])
      // The Recipes dialog is still up, so the notice is its strip, not the app's.
      expect(shown).toEqual([])
      expect(d.querySelector(":scope > .srr-mdlg-notice")!.textContent).toBe("Created recipe fresh")
      // The preview panel's recipe select follows too.
      expect([...d.querySelectorAll(".preview-panel select option")].map((o) => o.textContent)).toEqual([
         "default",
         "fresh",
      ])
   })

   it("a delete redraws the table", async () => {
      const current = { snap: snap({ default: {}, gone: { ingest: "srr-x" } }) }
      const calls = stubFetch(current)
      await showRecipesDialog()
      const d = dialogs()[0]
      expect(names(d)).toEqual(["default", "gone"])

      d.querySelectorAll<HTMLButtonElement>("td.actions button")[1].click()
      const ed = dialogs()[1]
      expect(inputs(ed).name.value).toBe("gone")
      ed.querySelector<HTMLButtonElement>("button.delete-left")!.click()
      const confirm = dialogs()[2]
      expect(confirm.className).toBe("srr-mdlg confirm-dialog")
      expect(confirm.querySelector(".confirm-msg")!.textContent).toBe('Delete recipe "gone"?')
      current.snap = snap({ default: {} })
      confirm.querySelector<HTMLButtonElement>("button.btn.danger")!.click()

      await vi.waitFor(() => expect(ed.isConnected).toBe(false))
      expect(dialogs()).toEqual([d])
      expect(names(d)).toEqual(["default"])
      expect(calls.map((c) => [c.path, c.method])).toEqual([
         ["/api/overview", "GET"],
         ["/api/recipes/gone", "DELETE"],
         ["/api/overview", "GET"],
      ])
      expect(shown).toEqual([])
      expect(d.querySelector(":scope > .srr-mdlg-notice")!.textContent).toBe("Deleted recipe gone")
   })

   it("a closed Recipes dialog is not redrawn by a later save", async () => {
      const current = { snap: snap({ default: {} }) }
      stubFetch(current)
      await showRecipesDialog()
      const d = dialogs()[0]
      button(d, "Close").click()
      expect(dialogs()).toEqual([])

      openRecipeEditor(null, null)
      const ed = dialogs()[0]
      type(inputs(ed).name, "fresh")
      button(ed, "Save").click()
      await vi.waitFor(() => expect(ed.isConnected).toBe(false))
      expect(dialogs()).toEqual([])
      expect(shown).toEqual(["Created recipe fresh"])
   })
})
