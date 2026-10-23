// manage/categories.ts: the Categories dialog (the settings menu's
// "Categories…"): the branch tree depth first and indented with each branch's
// article count, add / edit / reorder (↑/↓ among siblings) / delete (the
// confirmation inside the dialog), the server's 400 shown as is, and the
// sorting status. Every write ends in overview.mutated(); no model atom is
// written.

import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest"
import { shimDialog } from "../testkit/dialog"
import type { CategoryView, OverviewView, SortingView } from "./types"

vi.mock("../refresh", () => ({ requestRefresh: vi.fn() }))

import * as refresh from "../refresh"
import { showCategoriesDialog, sortingSummary } from "./categories"
import { setNotice } from "./kit"
import { invalidate } from "./overview"

const json = (status: number, body: unknown): Response =>
   new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } })

const SORTING: SortingView = {
   enabled: true,
   model: "claude-test",
   last_ok: 0,
   last_failure: 0,
   last_error: "",
   failures: 0,
   config_error: "",
   unsortable: 0,
   calls: 0,
   input_tokens: 0,
   output_tokens: 0,
}

const cat = (id: number, parent: number, name: string, pos: number, total: number, description = ""): CategoryView => ({
   id,
   parent,
   name,
   description,
   pos,
   total,
   unread: 0,
})

// Depth first: Science (Physics, Biology), Sport.
const TREE: CategoryView[] = [
   cat(1, -1, "Science", 0, 30, "natural science"),
   cat(2, 1, "Physics", 0, 12),
   cat(3, 1, "Biology", 1, 8),
   cat(4, -1, "Sport", 1, 5),
]

const snap = (categories: CategoryView[], sorting: Partial<SortingView> = {}): OverviewView => ({
   feeds: [],
   tags: [],
   recipes: {},
   categories,
   uncategorized: { total: 0, unread: 0 },
   sorting: { ...SORTING, ...sorting },
   gen: 1,
   last_id: -1,
   fetched_at: 0,
   total: 0,
   dedup_days: 30,
   version: "test",
})

interface Call {
   path: string
   method?: string
   body?: unknown
}

function stubFetch(current: { snap: OverviewView }, write: () => Response = () => json(200, { status: "ok" })): Call[] {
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
         return write()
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
const rows = (d: HTMLDialogElement): HTMLTableRowElement[] =>
   [...d.querySelectorAll("tbody tr")] as HTMLTableRowElement[]
const rowBtn = (tr: Element, title: string): HTMLButtonElement =>
   tr.querySelector<HTMLButtonElement>(`td.actions button[title="${title}"]`)!
const field = (d: HTMLElement, name: string): HTMLInputElement => d.querySelector<HTMLInputElement>(`[name="${name}"]`)!
const set = (i: HTMLInputElement, value: string): void => {
   i.value = value
   i.dispatchEvent(new Event("input", { bubbles: true }))
}
const writes = (calls: Call[]): Call[] => calls.filter((c) => c.method !== "GET")
const tick = () => new Promise((r) => setTimeout(r, 0))
const settle = async () => {
   for (let i = 0; i < 10; i++) await tick()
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
   vi.useRealTimers()
})

describe("showCategoriesDialog", () => {
   it("lists the tree depth first, indented by depth, each branch with its article count", async () => {
      stubFetch({ snap: snap(TREE) })
      await showCategoriesDialog()
      const d = dialogs()[0]
      expect(d.className).toBe("srr-mdlg categories srr-mdlg-lg")
      expect(d.querySelector("h3")!.textContent).toBe("Categories")
      expect([...d.querySelectorAll("thead th")].map((th) => th.textContent)).toEqual([
         "branch",
         "articles",
         "description",
         "",
      ])
      const r = rows(d)
      expect(r.map((tr) => tr.querySelector("td")!.textContent)).toEqual(["Science", "Physics", "Biology", "Sport"])
      expect(r.map((tr) => tr.querySelectorAll("td")[1].textContent)).toEqual(["30", "12", "8", "5"])
      expect(r.map((tr) => tr.dataset.depth)).toEqual(["0", "1", "1", "0"])
      expect(r[1].querySelector<HTMLElement>("td")!.style.paddingLeft).not.toBe("")
      expect(r[0].querySelectorAll("td")[2].textContent).toBe("natural science")
      button(d, "Close").click()
      expect(d.isConnected).toBe(false)
   })

   it("a failed overview read notices and opens nothing", async () => {
      vi.stubGlobal(
         "fetch",
         vi.fn(async () => json(409, { error: "store busy" })),
      )
      await showCategoriesDialog()
      expect(dialogs()).toEqual([])
      expect(shown).toHaveLength(1)
   })

   it("Add branch POSTs {parent, name, description}, then redraws from the re-read snapshot", async () => {
      const cur = { snap: snap(TREE) }
      const calls = stubFetch(cur, () => json(200, { id: 5 }))
      await showCategoriesDialog()
      const d = dialogs()[0]
      button(d, "Add branch").click()
      const ed = dialogs()[1]
      expect(ed.querySelector("h3")!.textContent).toBe("New branch")
      // The parent select: top level, then every branch, indented.
      const sel = ed.querySelector("select")!
      expect([...sel.options].map((o) => o.value)).toEqual(["-1", "1", "2", "3", "4"])
      sel.value = "1"
      set(field(ed, "name"), "  Chemistry ")
      set(field(ed, "description"), "molecules")
      cur.snap = snap([TREE[0], TREE[1], TREE[2], cat(5, 1, "Chemistry", 2, 0, "molecules"), TREE[3]])
      button(ed, "Save").click()
      await settle()
      expect(writes(calls)).toEqual([
         { path: "/api/categories", method: "POST", body: { parent: 1, name: "Chemistry", description: "molecules" } },
      ])
      expect(refresh.requestRefresh).toHaveBeenCalledTimes(1)
      expect(dialogs()).toEqual([d])
      expect(rows(d).map((tr) => tr.querySelector("td")!.textContent)).toEqual([
         "Science",
         "Physics",
         "Biology",
         "Chemistry",
         "Sport",
      ])
   })

   it("a 400 shows the server's message in the editor and keeps it open", async () => {
      const calls = stubFetch({ snap: snap(TREE) }, () => json(400, { error: "name already used here" }))
      await showCategoriesDialog()
      button(dialogs()[0], "Add branch").click()
      const ed = dialogs()[1]
      set(field(ed, "name"), "Sport")
      button(ed, "Save").click()
      await settle()
      expect(ed.isConnected).toBe(true)
      expect(ed.querySelector(".formerr")!.textContent).toContain("name already used here")
      expect(writes(calls)).toHaveLength(1)
   })

   it("pre-checks an empty name and a slash without a request", async () => {
      const calls = stubFetch({ snap: snap(TREE) })
      await showCategoriesDialog()
      button(dialogs()[0], "Add branch").click()
      const ed = dialogs()[1]
      button(ed, "Save").click()
      await settle()
      expect(ed.querySelector(".formerr")!.textContent).not.toBe("")
      set(field(ed, "name"), "a/b")
      button(ed, "Save").click()
      await settle()
      expect(ed.querySelector(".formerr")!.textContent).toContain("/")
      expect(writes(calls)).toEqual([])
   })

   it("counts the trimmed description in code points, as the server does", async () => {
      const calls = stubFetch({ snap: snap(TREE) })
      await showCategoriesDialog()
      button(dialogs()[0], "Add branch").click()
      const ed = dialogs()[1]
      set(field(ed, "name"), "Emoji")
      // 400 code points, 800 UTF-16 units, and spaces the save trims.
      const desc = "🎉".repeat(400)
      set(field(ed, "description"), `  ${desc}  `)
      button(ed, "Save").click()
      await settle()
      expect(ed.querySelector(".formerr")!.textContent).toBe("")
      expect(writes(calls)).toEqual([
         { path: "/api/categories", method: "POST", body: { parent: -1, name: "Emoji", description: desc } },
      ])
   })

   it("refuses a description over 600 code points without a request", async () => {
      const calls = stubFetch({ snap: snap(TREE) })
      await showCategoriesDialog()
      button(dialogs()[0], "Add branch").click()
      const ed = dialogs()[1]
      set(field(ed, "name"), "Emoji")
      set(field(ed, "description"), "🎉".repeat(601))
      button(ed, "Save").click()
      await settle()
      expect(ed.querySelector(".formerr")!.textContent).toContain("600")
      expect(writes(calls)).toEqual([])
   })

   it("editing a branch saves its name and description with a PUT", async () => {
      const calls = stubFetch({ snap: snap(TREE) })
      await showCategoriesDialog()
      const d = dialogs()[0]
      rowBtn(rows(d)[1], "Edit").click()
      const ed = dialogs()[1]
      expect(ed.querySelector("h3")!.textContent).toBe("Edit branch")
      expect(field(ed, "name").value).toBe("Physics")
      set(field(ed, "description"), "matter and energy")
      button(ed, "Save").click()
      await settle()
      expect(writes(calls)).toEqual([
         { path: "/api/categories/2", method: "PUT", body: { name: "Physics", description: "matter and energy" } },
      ])
      expect(refresh.requestRefresh).toHaveBeenCalled()
   })

   it("the description is a several-line textarea holding the branch's description", async () => {
      stubFetch({ snap: snap(TREE) })
      await showCategoriesDialog()
      rowBtn(rows(dialogs()[0])[0], "Edit").click()
      const ed = dialogs()[1]
      const desc = ed.querySelector<HTMLTextAreaElement>("#c_desc")!
      expect(desc.tagName).toBe("TEXTAREA")
      expect(desc.value).toBe("natural science")
      expect(Number(desc.rows)).toBeGreaterThan(1)
      expect(ed.querySelector('label[for="c_desc"]')).not.toBeNull()
   })

   it("↑ and ↓ move a branch among its siblings only, one PUT of its new place each", async () => {
      const calls = stubFetch({ snap: snap(TREE) })
      await showCategoriesDialog()
      const d = dialogs()[0]
      const r = rows(d)
      // First of its siblings: no ↑; last: no ↓. A parent never moves into a child's level.
      expect(rowBtn(r[1], "Move up").disabled).toBe(true)
      expect(rowBtn(r[2], "Move down").disabled).toBe(true)
      expect(rowBtn(r[0], "Move up").disabled).toBe(true)
      expect(rowBtn(r[3], "Move down").disabled).toBe(true)
      // pos is a place among the siblings, which the server renumbers around
      // the moved branch (D136): Biology, second, goes to 0.
      rowBtn(r[2], "Move up").click()
      await settle()
      expect(writes(calls)).toEqual([{ path: "/api/categories/3", method: "PUT", body: { pos: 0 } }])
      expect(refresh.requestRefresh).toHaveBeenCalled()

      calls.length = 0
      rowBtn(rows(d)[0], "Move down").click()
      await settle()
      expect(writes(calls)).toEqual([{ path: "/api/categories/1", method: "PUT", body: { pos: 1 } }])
   })

   it("a failed move shows the message and redraws from the re-read snapshot", async () => {
      const cur = { snap: snap(TREE) }
      const calls = stubFetch(cur, () => json(404, { error: "no such branch" }))
      await showCategoriesDialog()
      const d = dialogs()[0]
      // What the server holds meanwhile: another client put Biology first.
      cur.snap = snap([TREE[0], cat(3, 1, "Biology", 0, 8), cat(2, 1, "Physics", 1, 12), TREE[3]])
      rowBtn(rows(d)[2], "Move up").click()
      await settle()
      expect(writes(calls)).toHaveLength(1)
      expect(document.querySelector(".srr-mdlg-notice")?.textContent).toContain("no such branch")
      expect(refresh.requestRefresh).toHaveBeenCalledTimes(1)
      expect(rows(d).map((tr) => tr.querySelector("td")!.textContent)).toEqual([
         "Science",
         "Biology",
         "Physics",
         "Sport",
      ])
   })

   it("Delete asks inside the dialog, naming the branch and how many articles leave, then DELETEs", async () => {
      const calls = stubFetch({ snap: snap(TREE) }, () => json(200, { status: "deleted", hits: 30 }))
      await showCategoriesDialog()
      const d = dialogs()[0]
      rowBtn(rows(d)[0], "Delete").click()
      await settle()
      const ask = dialogs()[1]
      expect(ask.className).toContain("confirm-dialog")
      expect(ask.querySelector(".confirm-msg")!.textContent).toContain("Science")
      expect(ask.querySelector(".confirm-msg")!.textContent).toContain("30 articles leave this lane")
      expect(writes(calls)).toEqual([])
      button(ask, "Cancel").click()
      await settle()
      expect(writes(calls)).toEqual([])

      rowBtn(rows(d)[0], "Delete").click()
      await settle()
      button(dialogs()[1], "Delete").click()
      await settle()
      expect(writes(calls)).toEqual([{ path: "/api/categories/1", method: "DELETE", body: undefined }])
      expect(refresh.requestRefresh).toHaveBeenCalled()
      expect(document.querySelector(".srr-mdlg-notice")?.textContent).toContain("Science")
   })

   it("shows the sorting status: off, ok with last success, error with the unsortable count", async () => {
      const now = Math.floor(Date.now() / 1000)
      const cur = { snap: snap(TREE, { enabled: false }) }
      stubFetch(cur)
      await showCategoriesDialog()
      let d = dialogs()[0]
      expect(d.querySelector(".sorting-status")!.textContent).toContain("off")
      button(d, "Close").click()

      invalidate()
      cur.snap = snap(TREE, {
         last_ok: now - 7200,
         model: "claude-test",
         calls: 3,
         input_tokens: 100,
         output_tokens: 20,
      })
      await showCategoriesDialog()
      d = dialogs()[0]
      const text = d.querySelector(".sorting-status")!.textContent!
      expect(text).toContain("ok")
      expect(text).toContain("2h ago")
      expect(text).toContain("claude-test")
      expect(text).toContain("3 calls")
      button(d, "Close").click()

      invalidate()
      cur.snap = snap(TREE, {
         last_ok: now - 7200,
         last_failure: now - 60,
         failures: 2,
         last_error: "overloaded",
         unsortable: 4,
      })
      await showCategoriesDialog()
      d = dialogs()[0]
      const bad = d.querySelector(".sorting-status")!.textContent!
      expect(bad).toContain("overloaded")
      expect(bad).toContain("4 unsortable")
   })
})

describe("sortingSummary (the store card's Sorting line)", () => {
   const now = Math.floor(Date.now() / 1000)
   it("is off when the server has no sorter", () => {
      expect(sortingSummary({ ...SORTING, enabled: false })).toBe("off")
   })
   it("is ok with the time since the last success", () => {
      expect(sortingSummary({ ...SORTING, last_ok: now - 3 * 3600 })).toBe("ok · last sorted 3h ago")
   })
   it("is the last error with the unsortable count otherwise", () => {
      expect(sortingSummary({ ...SORTING, failures: 1, last_error: "overloaded", unsortable: 2 })).toBe(
         "overloaded · 2 unsortable",
      )
      expect(sortingSummary({ ...SORTING, config_error: "no key" })).toBe("no key")
   })
})
