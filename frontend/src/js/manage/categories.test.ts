// manage/categories.ts: the Categories dialog (the settings menu's
// "Categories…"): the branch tree depth first and indented with each branch's
// article count, add / edit / reorder (↑/↓ among siblings) / delete (the
// confirmation inside the dialog), the server's 400 shown as is, and the
// sorting status. Every write ends in overview.mutated(); no model atom is
// written.

import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest"
import { shimDialog } from "../testkit/dialog"
import type { CategoryView, FeedListView, OverviewView, SortingView, TagCount } from "./types"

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
   tags: [],
   feeds: [],
})

// Depth first: Science (Physics, Biology), Sport.
const TREE: CategoryView[] = [
   cat(1, -1, "Science", 0, 30, "natural science"),
   cat(2, 1, "Physics", 0, 12),
   cat(3, 1, "Biology", 1, 8),
   cat(4, -1, "Sport", 1, 5),
]

const feed = (id: number, title: string, tag = ""): FeedListView => ({
   id,
   title,
   url: `https://example.com/${id}.xml`,
   tag,
   fail_streak: 0,
   last_ok: 0,
   last_new: 0,
   total: 0,
   saved: 0,
})
const FEEDS: FeedListView[] = [feed(7, "Ofertitas", "ofertas"), feed(8, "Gizmo Weekly", "tech"), feed(9, "Loose")]
const TAGS: TagCount[] = [
   { tag: "", feeds: 1, articles: 0 },
   { tag: "ofertas", feeds: 1, articles: 0 },
   { tag: "tech", feeds: 1, articles: 0 },
]

const snap = (
   categories: CategoryView[],
   sorting: Partial<SortingView> = {},
   treeSources: { tags: string[]; feeds: number[] } = { tags: [], feeds: [] },
): OverviewView => ({
   feeds: FEEDS,
   tags: TAGS,
   recipes: {},
   categories,
   uncategorized: { total: 0, unread: 0 },
   sorting: { ...SORTING, ...sorting },
   tree_sources: treeSources,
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
         {
            path: "/api/categories",
            method: "POST",
            body: { parent: 1, name: "Chemistry", description: "molecules", tags: [], feeds: [] },
         },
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
         {
            path: "/api/categories",
            method: "POST",
            body: { parent: -1, name: "Emoji", description: desc, tags: [], feeds: [] },
         },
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
         {
            path: "/api/categories/2",
            method: "PUT",
            body: { name: "Physics", description: "matter and energy", tags: [], feeds: [] },
         },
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
      cur.snap.tree_sources = { tags: ["tech"], feeds: [] } // sources claimed: the sorter's own health shows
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
      cur.snap.tree_sources = { tags: ["tech"], feeds: [] }
      await showCategoriesDialog()
      d = dialogs()[0]
      const bad = d.querySelector(".sorting-status")!.textContent!
      expect(bad).toContain("overloaded")
      expect(bad).toContain("4 unsortable")
   })
})

describe("category sources (D137)", () => {
   const held = (c: CategoryView, tags: string[], feeds: number[]): CategoryView => ({ ...c, tags, feeds })
   const chips = (ed: HTMLElement) => [...ed.querySelectorAll<HTMLButtonElement>(".sources-tags button.chip")]
   const chip = (ed: HTMLElement, tag: string) => chips(ed).find((b) => b.textContent === tag)!
   const feedBox = (ed: HTMLElement, title: string) =>
      [...ed.querySelectorAll<HTMLLabelElement>(".sources-feeds label")]
         .find((l) => l.textContent === title)!
         .querySelector("input")!

   it("saving sends the chosen tags and feeds, both lists, on POST and on PUT", async () => {
      const calls = stubFetch({ snap: snap(TREE) })
      await showCategoriesDialog()
      button(dialogs()[0], "Add branch").click()
      let ed = dialogs()[1]
      // The untagged bucket is no chip.
      expect(chips(ed).map((b) => b.textContent)).toEqual(["ofertas", "tech"])
      set(field(ed, "name"), "Deals")
      chip(ed, "ofertas").click()
      feedBox(ed, "Loose").click()
      button(ed, "Save").click()
      await settle()
      expect(writes(calls)).toEqual([
         {
            path: "/api/categories",
            method: "POST",
            body: { parent: -1, name: "Deals", description: "", tags: ["ofertas"], feeds: [9] },
         },
      ])
      calls.length = 0
      rowBtn(rows(dialogs()[0])[3], "Edit").click()
      ed = dialogs()[1]
      button(ed, "Save").click()
      await settle()
      expect(writes(calls)).toEqual([
         { path: "/api/categories/4", method: "PUT", body: { name: "Sport", description: "", tags: [], feeds: [] } },
      ])
   })

   it("keeps keyboard focus on a tag chip it toggles, and the other chips untouched", async () => {
      stubFetch({ snap: snap(TREE) })
      await showCategoriesDialog()
      button(dialogs()[0], "Add branch").click()
      const ed = dialogs()[1]
      const [first, second] = chips(ed)
      first.focus()
      first.click()
      expect(document.activeElement).toBe(first)
      expect(chips(ed)[0]).toBe(first)
      expect(chips(ed)[1]).toBe(second)
      expect(first.classList.contains("active")).toBe(true)
      expect(first.getAttribute("aria-pressed")).toBe("true")
      expect(second.getAttribute("aria-pressed")).toBe("false")
      first.click()
      expect(first.classList.contains("active")).toBe(false)
      expect(first.getAttribute("aria-pressed")).toBe("false")
   })

   it("feed id 0 is a source like any other: sent, shown checked, named in the table", async () => {
      const zero = { ...snap(TREE), feeds: [feed(0, "Zeroth"), ...FEEDS] }
      const cur = { snap: zero }
      const calls = stubFetch(cur)
      await showCategoriesDialog()
      button(dialogs()[0], "Add branch").click()
      let ed = dialogs()[1]
      set(field(ed, "name"), "Deals")
      feedBox(ed, "Zeroth").click()
      button(ed, "Save").click()
      await settle()
      expect(writes(calls)[0].body).toEqual({ parent: -1, name: "Deals", description: "", tags: [], feeds: [0] })
      button(dialogs()[0], "Close").click()

      invalidate()
      cur.snap = { ...zero, categories: [held(TREE[0], [], [0]), ...TREE.slice(1)] }
      await showCategoriesDialog()
      const r = rows(dialogs()[0])
      expect(r[0].querySelector("td.branch .sources")!.textContent).toBe("feeds: Zeroth")
      rowBtn(r[0], "Edit").click()
      ed = dialogs()[1]
      expect(feedBox(ed, "Zeroth").checked).toBe(true)
      expect(feedBox(ed, "Loose").checked).toBe(false)
   })

   it("reopening shows the held sources selected, and they stay selectable", async () => {
      stubFetch({ snap: snap([held(TREE[0], ["ofertas"], [7]), ...TREE.slice(1)]) })
      await showCategoriesDialog()
      rowBtn(rows(dialogs()[0])[0], "Edit").click()
      const ed = dialogs()[1]
      expect(chip(ed, "ofertas").getAttribute("aria-pressed")).toBe("true")
      expect(chip(ed, "ofertas").disabled).toBe(false)
      expect(chip(ed, "tech").getAttribute("aria-pressed")).toBe("false")
      expect(feedBox(ed, "Ofertitas").checked).toBe(true)
      expect(feedBox(ed, "Ofertitas").disabled).toBe(false)
      expect(feedBox(ed, "Loose").checked).toBe(false)
   })

   it("a source another branch holds is disabled and titled with that branch's path", async () => {
      const tree = [TREE[0], held(TREE[1], ["tech"], [8]), TREE[2], TREE[3]]
      stubFetch({ snap: snap(tree) })
      await showCategoriesDialog()
      rowBtn(rows(dialogs()[0])[3], "Edit").click()
      const ed = dialogs()[1]
      expect(chip(ed, "tech").disabled).toBe(true)
      expect(chip(ed, "tech").title).toBe("source of Science/Physics")
      expect(chip(ed, "ofertas").disabled).toBe(false)
      expect(feedBox(ed, "Gizmo Weekly").disabled).toBe(true)
      expect(feedBox(ed, "Gizmo Weekly").title).toBe("source of Science/Physics")
      expect(feedBox(ed, "Loose").disabled).toBe(false)
   })

   it("the table shows a muted sources line only for a branch with sources", async () => {
      stubFetch({ snap: snap([held(TREE[0], ["ofertas"], [7]), ...TREE.slice(1)]) })
      await showCategoriesDialog()
      const r = rows(dialogs()[0])
      const line = r[0].querySelector<HTMLElement>("td.branch .sources")!
      expect(line.textContent).toBe("tags: ofertas · feeds: Ofertitas")
      expect(line.classList.contains("muted")).toBe(true)
      expect(r.slice(1).map((tr) => tr.querySelector(".sources"))).toEqual([null, null, null])
   })
})

describe("the whole tree's sources (D138)", () => {
   const held = (c: CategoryView, tags: string[], feeds: number[]): CategoryView => ({ ...c, tags, feeds })
   const section = (d: HTMLElement) => d.querySelector<HTMLElement>(".tree-sources")!
   const chip = (root: HTMLElement, tag: string) =>
      [...root.querySelectorAll<HTMLButtonElement>(".sources-tags button.chip")].find((b) => b.textContent === tag)!

   it("saving the section sends both lists to PUT /api/category-sources", async () => {
      const calls = stubFetch({ snap: snap(TREE, {}, { tags: ["tech"], feeds: [] }) })
      await showCategoriesDialog()
      const d = dialogs()[0]
      expect(section(d).querySelector("h4")!.textContent).toBe("Sorted over the whole tree")
      expect(chip(section(d), "tech").getAttribute("aria-pressed")).toBe("true")
      chip(section(d), "ofertas").click()
      const box = [...section(d).querySelectorAll<HTMLLabelElement>(".sources-feeds label")]
         .find((l) => l.textContent === "Loose")!
         .querySelector("input")!
      box.click()
      button(section(d), "Save sources").click()
      await settle()
      expect(writes(calls)).toEqual([
         { path: "/api/category-sources", method: "PUT", body: { tags: ["tech", "ofertas"], feeds: [9] } },
      ])
   })

   it("a tag a branch holds is disabled in the section, titled with the branch's path", async () => {
      const tree = [TREE[0], held(TREE[1], ["tech"], [8]), TREE[2], TREE[3]]
      stubFetch({ snap: snap(tree) })
      await showCategoriesDialog()
      const s = section(dialogs()[0])
      expect(chip(s, "tech").disabled).toBe(true)
      expect(chip(s, "tech").title).toBe("source of Science/Physics")
      expect(chip(s, "ofertas").disabled).toBe(false)
   })

   it("a tag the tree holds is disabled in a branch editor, titled the whole tree", async () => {
      stubFetch({ snap: snap(TREE, {}, { tags: ["tech"], feeds: [8] }) })
      await showCategoriesDialog()
      rowBtn(rows(dialogs()[0])[3], "Edit").click()
      const ed = dialogs()[1]
      expect(chip(ed, "tech").disabled).toBe(true)
      expect(chip(ed, "tech").title).toBe("source of the whole tree")
      const feed8 = [...ed.querySelectorAll<HTMLLabelElement>(".sources-feeds label")].find(
         (l) => l.textContent === "Gizmo Weekly",
      )!
      expect(feed8.querySelector("input")!.disabled).toBe(true)
      expect(feed8.title).toBe("source of the whole tree")
   })

   it("a tag ticked in the section survives a redraw (a branch move), until the section saves", async () => {
      const calls = stubFetch({ snap: snap(TREE) })
      await showCategoriesDialog()
      chip(section(dialogs()[0]), "tech").click()
      rowBtn(rows(dialogs()[0])[3], "Move up").click()
      await settle()
      const s = section(dialogs()[0])
      expect(chip(s, "tech").getAttribute("aria-pressed")).toBe("true")
      calls.length = 0
      button(s, "Save sources").click()
      await settle()
      expect(writes(calls)[0].body).toEqual({ tags: ["tech"], feeds: [] })
   })

   it("feed id 0 chosen in the section is sent and shown checked after reopening", async () => {
      const zero = { ...snap(TREE), feeds: [feed(0, "Zeroth"), ...FEEDS] }
      const cur = { snap: zero }
      const calls = stubFetch(cur)
      await showCategoriesDialog()
      const box = (d: HTMLElement) =>
         [...section(d).querySelectorAll<HTMLLabelElement>(".sources-feeds label")]
            .find((l) => l.textContent === "Zeroth")!
            .querySelector("input")!
      box(dialogs()[0]).click()
      button(section(dialogs()[0]), "Save sources").click()
      await settle()
      expect(writes(calls)[0].body).toEqual({ tags: [], feeds: [0] })
      button(dialogs()[0], "Close").click()
      invalidate()
      cur.snap = { ...zero, tree_sources: { tags: [], feeds: [0] } }
      await showCategoriesDialog()
      expect(box(dialogs()[0]).checked).toBe(true)
   })

   it("a config error stays visible with no sources; a stale last error does not", () => {
      expect(sortingSummary({ ...SORTING, config_error: "no key" }, true)).toBe("no key · no sources")
      expect(sortingSummary({ ...SORTING, failures: 1, last_error: "overloaded" }, true)).toBe(
         "overloaded · no sources",
      )
      expect(sortingSummary({ ...SORTING, failures: 1 }, true)).toBe("failing · no sources")
   })

   it("the empty note shows only when nothing is claimed anywhere", async () => {
      const note = "Nothing is sorted until you add a tag or feed here or to a branch."
      const cur = { snap: snap(TREE) }
      stubFetch(cur)
      await showCategoriesDialog()
      expect(dialogs()[0].textContent).toContain(note)
      button(dialogs()[0], "Close").click()
      invalidate()
      cur.snap = snap(TREE, {}, { tags: ["tech"], feeds: [] })
      await showCategoriesDialog()
      expect(dialogs()[0].textContent).not.toContain(note)
      button(dialogs()[0], "Close").click()
      invalidate()
      cur.snap = snap([held(TREE[0], [], [7]), ...TREE.slice(1)])
      await showCategoriesDialog()
      expect(dialogs()[0].textContent).not.toContain(note)
   })

   it("the status line says no sources when enabled and nothing is claimed", async () => {
      stubFetch({ snap: snap(TREE) })
      await showCategoriesDialog()
      expect(dialogs()[0].querySelector(".sorting-status .hint")!.textContent).toBe("off · no sources")
      expect(sortingSummary(SORTING, true)).toBe("off · no sources")
      expect(sortingSummary({ ...SORTING, enabled: false }, true)).toBe("off")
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
