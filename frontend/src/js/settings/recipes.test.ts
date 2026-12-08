// settings/recipes.ts: the Recipes section (D206). The table
// (`default` first) and the preview panel at the top; a recipe's editor in
// place at sub <name> or `new`; Save, Cancel and a confirmed Delete back to
// the table through ctx.closer(). A tiny stand-in for the page's moves
// drives the section: go() shows the sub-view, closer() is bound to its visit.

import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest"
import { shimDialog } from "../testkit/dialog"
import type { OverviewView, Recipe } from "../manage/types"

vi.mock("../refresh", () => ({ requestRefresh: vi.fn() }))

import { setNotice } from "../manage/kit"
import { invalidate } from "../manage/overview"
import { previewState } from "../manage/preview"
import { mount } from "./recipes"
import type { SectionCtx, SectionView } from "./types"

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

// `default` in the middle alphabetically, so the pin shows.
const RECIPES: Record<string, Recipe> = {
   zeta: { pipe: ["#sanitize", "webify"] },
   default: { pipe: ["#sanitize"] },
   alpha: { ingest: "srr-telegram", secrets: ["tg", "alerts"] },
}

interface Call {
   path: string
   method?: string
   body?: unknown
}

// `current.after`, when set, is the snapshot a write leaves: it replaces
// `snap` once the write is asked, so the re-read before a Save
// (D231) still sees the store the form opened on.
function stubFetch(
   current: { snap: OverviewView; after?: OverviewView },
   writeStatus = 200,
   writeBody: unknown = {},
): Call[] {
   const calls: Call[] = []
   vi.stubGlobal(
      "fetch",
      vi.fn(async (input: string, init?: RequestInit) => {
         const u = new URL(input, "http://localhost")
         calls.push({
            path: u.pathname,
            method: init?.method,
            body: typeof init?.body === "string" ? JSON.parse(init.body) : undefined,
         })
         if (init?.method === "GET" && u.pathname === "/api/overview") return json(200, current.snap)
         if (current.after !== undefined) current.snap = current.after
         current.after = undefined
         return json(writeStatus, writeBody)
      }),
   )
   return calls
}

let host: HTMLElement
let view: SectionView
let place: string | null
let visit: number
let shown: string[]

// The page's moves in miniature.
function start(sub: string | null = null): void {
   host = document.createElement("section")
   document.body.append(host)
   place = null
   visit = 0
   const ctx: SectionCtx = {
      go: (sub) => {
         if (sub === place) return
         place = sub
         visit++
         view.show(sub)
      },
      open: vi.fn(),
      closer: () => {
         const mine = visit
         return () => {
            if (visit === mine) ctx.go(null)
         }
      },
      settle: vi.fn(),
   }
   view = mount(host, ctx)
   place = sub
   visit++
   view.show(sub)
}

const names = (): string[] =>
   [...host.querySelectorAll("tbody tr")].map((tr) => tr.querySelector("td")!.textContent ?? "")
const button = (text: string): HTMLButtonElement => {
   const b = [...host.querySelectorAll("button")].find((x) => x.textContent === text)
   if (!b) throw new Error(`no button "${text}"`)
   return b
}
const editBtn = (i: number): HTMLButtonElement => host.querySelectorAll<HTMLButtonElement>("td.actions button")[i]
const inputs = (): Record<string, HTMLInputElement> => {
   const out: Record<string, HTMLInputElement> = {}
   for (const i of host.querySelectorAll<HTMLInputElement>("input[name]")) out[i.name] = i
   return out
}
const type = (i: HTMLInputElement, value: string): void => {
   i.value = value
   i.dispatchEvent(new Event("input", { bubbles: true }))
}
const tableUp = () => vi.waitFor(() => expect(host.querySelector("table")).not.toBeNull())
const editorUp = (title: string) =>
   vi.waitFor(() => expect(host.querySelector(".recipe-editor h3")?.textContent).toBe(title))

// Every id the view creates, and every id a label or an aria reference of it
// names. Each must carry the reader's srr- prefix, which the sanitizer refuses
// to article content: an article's id comes earlier in the document, so an
// unprefixed one would take over a label's or a description's target.
const ID_REFS = ["for", "aria-describedby", "aria-controls", "aria-labelledby", "aria-activedescendant"]
const idsOf = (root: Element): string[] =>
   [...root.querySelectorAll("*")].flatMap((e) => [
      ...(e.id === "" ? [] : [e.id]),
      ...ID_REFS.flatMap((a) => (e.getAttribute(a) ?? "").split(/\s+/).filter((t) => t !== "")),
   ])

beforeAll(shimDialog)

beforeEach(() => {
   document.body.replaceChildren()
   invalidate()
   shown = []
   setNotice((t) => shown.push(t))
   previewState.url = ""
   previewState.recipe = "default"
})

afterEach(() => {
   view?.dispose()
   vi.unstubAllGlobals()
})

describe("the Recipes section", () => {
   it("the section shows the table (default first) and the preview panel", async () => {
      stubFetch({ snap: snap(RECIPES) })
      start()
      await tableUp()
      expect(host.classList.contains("recipes")).toBe(true)
      expect(host.querySelector("h3.section-head")!.textContent).toBe("Preview a recipe against a URL")
      expect(button("+ New recipe").className).toBe("btn primary")
      expect(names()).toEqual(["default", "alpha", "zeta"])
      const rows = [...host.querySelectorAll("tbody tr")]
      expect(rows[0].querySelectorAll("td")[1].textContent).toBe("#feed")
      expect([...rows[1].querySelectorAll("td")[3].querySelectorAll(".chip")].map((c) => c.textContent)).toEqual([
         "tg",
         "alerts",
      ])
      expect([...host.querySelectorAll(".preview-panel select option")].map((o) => o.textContent)).toEqual([
         "default",
         "alpha",
         "zeta",
      ])
   })

   it("Edit opens sub <name> in place; + New recipe opens sub new", async () => {
      stubFetch({ snap: snap(RECIPES) })
      start()
      await tableUp()
      editBtn(1).click()
      expect(place).toBe("alpha")
      await editorUp("Edit recipe")
      expect(host.querySelector("table")).toBeNull()
      expect(host.querySelector(".recipe-editor")).not.toBeNull()
      expect(inputs().name.value).toBe("alpha")
      expect(inputs().name.disabled).toBe(true)
      expect(inputs().secrets.value).toBe("tg, alerts")

      button("Cancel").click()
      expect(place).toBeNull()
      await tableUp()
      button("+ New recipe").click()
      expect(place).toBe("new")
      await editorUp("New recipe")
      expect(inputs().name.disabled).toBe(false)
      expect(inputs().name.value).toBe("")
   })

   it("every id the editor creates or names is srr- prefixed", async () => {
      stubFetch({ snap: snap(RECIPES) })
      start("alpha")
      await editorUp("Edit recipe")
      const ids = idsOf(host)
      expect(ids).toEqual(expect.arrayContaining(["srr-recipe-name", "srr-recipe-ingest", "srr-recipe-secrets"]))
      expect(ids.filter((id) => !id.startsWith("srr-"))).toEqual([])
   })

   it("a recipe name that needs encoding opens its editor by the decoded sub", async () => {
      stubFetch({ snap: snap({ default: {}, "a/b c": { ingest: "x" } }) })
      start("a/b c")
      await editorUp("Edit recipe")
      expect(inputs().name.value).toBe("a/b c")
   })

   it("an unknown name shows the table and a notice, as text", async () => {
      stubFetch({ snap: snap(RECIPES) })
      start("<b>nope</b>")
      await tableUp()
      expect(shown).toEqual(["No recipe named <b>nope</b>"])
      expect(host.querySelector("b")).toBeNull()
      expect(names()).toEqual(["default", "alpha", "zeta"])
   })

   it("Save returns to the table with the focus on that row's Edit button", async () => {
      const current = { snap: snap(RECIPES) }
      const calls = stubFetch(current)
      start()
      await tableUp()
      editBtn(1).click()
      await editorUp("Edit recipe")
      type(inputs().ingest, " srr-x ")
      button("Save").click()
      await tableUp()
      expect(calls.map((c) => [c.path, c.method])).toEqual([
         ["/api/overview", "GET"],
         ["/api/overview", "GET"],
         ["/api/recipes/alpha", "PUT"],
         ["/api/overview", "GET"],
      ])
      expect(calls[2].body).toEqual({ ingest: "srr-x", pipe: [], secrets: ["tg", "alerts"] })
      expect(place).toBeNull()
      expect(shown).toEqual(["Updated recipe alpha"])
      await vi.waitFor(() => expect(document.activeElement).toBe(editBtn(1)))
   })

   it("Save of a new recipe focuses its row's Edit button", async () => {
      const current = { snap: snap({ default: {} }) }
      stubFetch(current)
      start()
      await tableUp()
      button("+ New recipe").click()
      await editorUp("New recipe")
      type(inputs().name, "fresh")
      current.after = snap({ default: {}, fresh: {} })
      button("Save").click()
      await vi.waitFor(() => expect(names()).toEqual(["default", "fresh"]))
      await vi.waitFor(() => expect(document.activeElement).toBe(editBtn(1)))
   })

   it("Cancel of a new recipe focuses + New recipe", async () => {
      stubFetch({ snap: snap(RECIPES) })
      start()
      await tableUp()
      button("+ New recipe").click()
      await editorUp("New recipe")
      button("Cancel").click()
      await tableUp()
      await vi.waitFor(() => expect(document.activeElement).toBe(button("+ New recipe")))
   })

   it("a confirmed Delete returns to the redrawn table; default has no Delete", async () => {
      const current = { snap: snap({ default: {}, gone: { ingest: "srr-x" } }) }
      const calls = stubFetch(current)
      start()
      await tableUp()
      editBtn(0).click()
      await editorUp("Edit recipe")
      expect(inputs().name.value).toBe("default")
      expect(host.querySelector("button.delete-left")).toBeNull()
      button("Cancel").click()
      await tableUp()

      editBtn(1).click()
      await editorUp("Edit recipe")
      host.querySelector<HTMLButtonElement>("button.delete-left")!.click()
      const confirm = document.querySelector("dialog.confirm-dialog")!
      expect(confirm.querySelector(".confirm-msg")!.textContent).toBe('Delete recipe "gone"?')
      current.snap = snap({ default: {} })
      confirm.querySelector<HTMLButtonElement>("button.btn.danger")!.click()
      await vi.waitFor(() => expect(names()).toEqual(["default"]))
      expect(place).toBeNull()
      expect(calls.map((c) => [c.path, c.method]).filter((c) => c[1] === "DELETE")).toEqual([
         ["/api/recipes/gone", "DELETE"],
      ])
      expect(shown).toEqual(["Deleted recipe gone"])
   })

   it("a late Save does not pull the operator out of an editor opened meanwhile", async () => {
      stubFetch({ snap: snap(RECIPES) })
      start()
      await tableUp()
      editBtn(1).click()
      await editorUp("Edit recipe")
      button("Save").click()
      // Before the PUT comes back, the operator moves to another recipe.
      view.show("zeta")
      place = "zeta"
      visit++
      await editorUp("Edit recipe")
      await vi.waitFor(() => expect(shown).toEqual(["Updated recipe alpha"]))
      expect(place).toBe("zeta")
   })

   // The editor, and its error box with it, is gone once the operator moved
   // on: the refusal is noticed instead, naming the recipe.
   it("a failed Save after the operator moved on is noticed, naming the recipe", async () => {
      stubFetch({ snap: snap(RECIPES) }, 409, { error: "store busy" })
      start()
      await tableUp()
      editBtn(1).click()
      await editorUp("Edit recipe")
      button("Save").click()
      view.show("zeta")
      place = "zeta"
      visit++
      await vi.waitFor(() =>
         expect(shown).toEqual([
            "Could not save recipe alpha: the fetch loop holds the store lock — retry (store busy)",
         ]),
      )
      expect(place).toBe("zeta")
   })

   // The PUT replaces the whole recipe: one changed, deleted or (for New)
   // created since the form opened is not overwritten. The form keeps what
   // was typed; an edit's Reload draws it from the store (D231).
   it("Save over a recipe changed, deleted or created since the form opened sends nothing", async () => {
      const current = { snap: snap(RECIPES) }
      const calls = stubFetch(current)
      start("alpha")
      await editorUp("Edit recipe")
      type(inputs().ingest, "mine")
      current.snap = snap({ ...RECIPES, alpha: { ingest: "theirs", secrets: ["tg"] } })
      button("Save").click()
      const err = () => host.querySelector(".formerr")!
      await vi.waitFor(() => expect(err().textContent).toBe("This recipe changed since you opened it. Reload"))
      expect(calls.filter((c) => c.method === "PUT")).toEqual([])
      expect(inputs().ingest.value).toBe("mine")
      expect(place).toBe("alpha")

      err().querySelector<HTMLButtonElement>("button.stale-reload")!.click()
      await vi.waitFor(() => expect(inputs().ingest.value).toBe("theirs"))
      expect(inputs().secrets.value).toBe("tg")
      expect(err().textContent).toBe("")

      const rest = { default: RECIPES.default, zeta: RECIPES.zeta }
      current.snap = snap(rest)
      button("Save").click()
      await vi.waitFor(() => expect(err().textContent).toBe("This recipe was deleted since you opened it. Reload"))
      expect(calls.filter((c) => c.method === "PUT")).toEqual([])

      button("Cancel").click()
      await tableUp()
      button("+ New recipe").click()
      await editorUp("New recipe")
      type(inputs().name, "fresh")
      current.snap = snap({ ...rest, fresh: {} })
      button("Save").click()
      await vi.waitFor(() => expect(err().textContent).toBe("recipe fresh already exists: edit that recipe instead"))
      expect(err().querySelector("button")).toBeNull()
      expect(calls.filter((c) => c.method === "PUT")).toEqual([])
   })

   it("the table redraws on adopted without losing the preview inputs", async () => {
      const current = { snap: snap({ default: {} }) }
      stubFetch(current)
      start()
      await tableUp()
      const url = host.querySelector<HTMLInputElement>("input.preview-url")!
      type(url, "https://example.org/feed")
      expect(previewState.url).toBe("https://example.org/feed")

      current.snap = snap({ default: {}, fresh: {} })
      const { mutated } = await import("../manage/overview")
      await mutated()
      expect(names()).toEqual(["default", "fresh"])
      expect(host.querySelector("input.preview-url")).toBe(url)
      expect(url.value).toBe("https://example.org/feed")
      expect([...host.querySelectorAll(".preview-panel select option")].map((o) => o.textContent)).toEqual([
         "default",
         "fresh",
      ])
   })

   it("opening an editor focuses its first field: the name for new, the first editable one for an edit", async () => {
      stubFetch({ snap: snap(RECIPES) })
      start()
      await tableUp()
      button("+ New recipe").click()
      await editorUp("New recipe")
      expect(document.activeElement).toBe(inputs().name)
      button("Cancel").click()
      await tableUp()
      editBtn(1).click()
      await editorUp("Edit recipe")
      expect(document.activeElement).toBe(inputs().ingest)
   })

   it("a blank name is refused in place; a 409 stays in the editor and never calls the closer", async () => {
      const calls = stubFetch({ snap: snap(RECIPES) }, 409, { error: "store busy" })
      start()
      await tableUp()
      button("+ New recipe").click()
      await editorUp("New recipe")
      button("Save").click()
      expect(host.querySelector(".formerr")!.textContent).toBe("name required")
      expect(calls.filter((c) => c.method === "PUT")).toEqual([])

      type(inputs().name, "fresh")
      button("Save").click()
      await vi.waitFor(() =>
         expect(host.querySelector(".formerr")!.textContent).toBe(
            "the fetch loop holds the store lock — retry (store busy)",
         ),
      )
      expect(place).toBe("new")
      expect(host.querySelector(".recipe-editor")).not.toBeNull()
      expect(calls.filter((c) => c.method === "PUT").map((c) => [c.path, c.body])).toEqual([
         ["/api/recipes/fresh", { ingest: "", pipe: [], secrets: [] }],
      ])
      expect(shown).toEqual([])
   })

   // The PUT is a full replace that creates or overwrites alike: a New recipe
   // named after one the table lists would replace it for every feed on it.
   it("New recipe refuses a name the table already lists, sending nothing", async () => {
      const calls = stubFetch({ snap: snap(RECIPES) })
      start()
      await tableUp()
      button("+ New recipe").click()
      await editorUp("New recipe")
      for (const name of ["default", " alpha "]) {
         type(inputs().name, name)
         button("Save").click()
         expect(host.querySelector(".formerr")!.textContent).toBe(
            `recipe ${name.trim()} already exists: edit that recipe instead`,
         )
      }
      expect(calls.filter((c) => c.method === "PUT")).toEqual([])
      expect(place).toBe("new")
      expect(shown).toEqual([])

      // A name the table lacks is created as before.
      type(inputs().name, "fresh")
      button("Save").click()
      await tableUp()
      expect(calls.filter((c) => c.method === "PUT").map((c) => c.path)).toEqual(["/api/recipes/fresh"])
      expect(shown).toEqual(["Created recipe fresh"])
   })

   it("Save trims the ingest and the steps and splits the secrets into an array", async () => {
      const calls = stubFetch({ snap: snap(RECIPES) })
      start("alpha")
      await editorUp("Edit recipe")
      type(inputs().ingest, " srr-x ")
      button("+ step").click()
      type(host.querySelectorAll<HTMLInputElement>(".steps .step input")[0], " webify ")
      type(inputs().secrets, "tg, alerts  x")
      button("Save").click()
      await tableUp()
      expect(calls.find((c) => c.method === "PUT")!.body).toEqual({
         ingest: "srr-x",
         pipe: ["webify"],
         secrets: ["tg", "alerts", "x"],
      })
   })

   it("the empty-pipe note says what an empty pipe means", async () => {
      stubFetch({ snap: snap({ default: {}, other: {} }) })
      start("other")
      await editorUp("Edit recipe")
      expect(host.querySelector(".steps .muted")!.textContent).toBe("inherits the default recipe's pipe")
      start("default")
      await editorUp("Edit recipe")
      expect(host.querySelector(".steps .muted")!.textContent).toBe("no steps — articles pass through unchanged")
   })

   it("a failed overview read notices errText and leaves a line, not a table", async () => {
      vi.stubGlobal(
         "fetch",
         vi.fn(async () => json(409, { error: "store busy" })),
      )
      start()
      await vi.waitFor(() => expect(host.textContent).toBe("The recipes could not be read."))
      expect(shown).toEqual(["the fetch loop holds the store lock — retry (store busy)"])
      expect(host.querySelector("table")).toBeNull()
   })

   it("dispose stops the table following the snapshot", async () => {
      const current = { snap: snap({ default: {} }) }
      stubFetch(current)
      start()
      await tableUp()
      view.dispose()
      current.snap = snap({ default: {}, late: {} })
      const { mutated } = await import("../manage/overview")
      await mutated()
      expect(names()).toEqual(["default"])
   })

   it("a recipe named new or recipe:x is edited by its escaped sub, and the shell's sub opens it", async () => {
      stubFetch({ snap: snap({ default: {}, new: { ingest: "a" }, "recipe:x": { ingest: "b" }, plain: {} }) })
      start()
      await tableUp()
      expect(names()).toEqual(["default", "new", "plain", "recipe:x"])
      editBtn(1).click()
      expect(place).toBe("recipe:new")
      await editorUp("Edit recipe")
      expect(inputs().name.value).toBe("new")
      button("Cancel").click()
      await tableUp()
      editBtn(3).click()
      expect(place).toBe("recipe:recipe:x")
      await editorUp("Edit recipe")
      expect(inputs().name.value).toBe("recipe:x")
      button("Cancel").click()
      await tableUp()
      editBtn(2).click()
      expect(place).toBe("plain")
      await editorUp("Edit recipe")
      expect(inputs().name.value).toBe("plain")
      button("Cancel").click()
      await tableUp()
      button("+ New recipe").click()
      expect(place).toBe("new")
      await editorUp("New recipe")
      expect(inputs().name.value).toBe("")
   })
})
