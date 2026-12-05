// settings/categories.ts: the Categories section (D206) in the
// real Settings page: the sorter's status line, the relevance profile box and
// the tree, with the branch editor and the Sources picker drawn in place at
// their sub-views (`<id>`, `new:<parentId>`, `new:tree`, `sources:<id>`,
// `sources:tree`), the focus handed back to the row's control that opened
// them, and a branch's delete asked in a dialog over the page. ./sections is
// the real section alone, its ctx.go recorded; ../split is a desktop. The
// tree's own behaviour is manage/categories.test.ts's.

import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest"
import type { CategoryView, OverviewView, SortingView } from "../manage/types"
import { shimDialog } from "../testkit/dialog"
import type { SectionCtx } from "./types"

vi.mock("../refresh", () => ({ requestRefresh: vi.fn() }))
vi.mock("../split", () => ({ isSplit: () => true, onSplitChange: () => {} }))

// Every ctx.go the section makes, in order.
const gone = vi.hoisted(() => [] as Array<string | null>)
vi.mock("./sections", async () => {
   const { mount } = await import("./categories")
   return {
      SECTIONS: [
         {
            id: "categories",
            label: "Categories",
            group: "server",
            subtitle: "Topic tree and relevance profile",
            mount: (host: HTMLElement, ctx: SectionCtx) =>
               mount(host, {
                  ...ctx,
                  go: (sub) => {
                     gone.push(sub)
                     ctx.go(sub)
                  },
               }),
         },
      ],
   }
})

import { closeDialog } from "../dialog"
import { setNotice } from "../manage/kit"
import { invalidate } from "../manage/overview"
import { closeSettings, openSettings, setup } from "./page"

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

const cat = (
   id: number,
   parent: number,
   name: string,
   tier: string | null = null,
   tags: string[] = [],
): CategoryView => ({
   id,
   parent,
   name,
   description: "",
   pos: 0,
   total: 10,
   unread: 0,
   tags,
   feeds: [],
   closed: false,
   tier,
})
const TREE = [cat(1, -1, "ofertas"), cat(2, 1, "ropa"), cat(3, -1, "tech")]

const snap = (categories: CategoryView[], profile = "I follow example things"): OverviewView => ({
   feeds: [],
   tags: [{ tag: "gadgets", feeds: 1, articles: 0 }],
   recipes: {},
   categories,
   uncategorized: { total: 87, unread: 3 },
   sorting: SORTING,
   tree_sources: { tags: ["gadgets"], feeds: [] },
   relevance: { profile, breakdown: [0, 0, 0, 0, 0] },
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

const tick = () => new Promise((r) => setTimeout(r, 0))
const settle = async () => {
   for (let i = 0; i < 10; i++) await tick()
}
const writes = (calls: Call[]): Call[] => calls.filter((c) => c.method !== "GET")
const page = (): HTMLDialogElement => document.querySelector<HTMLDialogElement>("dialog.srr-settings")!
const section = (): HTMLElement =>
   page().querySelector<HTMLElement>('section.srr-settings-section[data-section="categories"]')!
const row = (name: string): HTMLTableRowElement => {
   const tr = [...section().querySelectorAll<HTMLTableRowElement>(".cat-tree tr[data-row]")].find(
      (r) => r.querySelector("td.name")!.textContent === name,
   )
   if (!tr) throw new Error(`no row "${name}"`)
   return tr
}
const nameBtn = (name: string) => row(name).querySelector<HTMLButtonElement>("button.branch-name")!
const addBtn = (name: string) => row(name).querySelector<HTMLButtonElement>("button.add-btn")!
const sourcesBtn = (name: string) => row(name).querySelector<HTMLButtonElement>("button.sources-btn")!
const button = (root: ParentNode, text: string): HTMLButtonElement => {
   const b = [...root.querySelectorAll("button")].find((x) => x.textContent === text)
   if (!b) throw new Error(`no button "${text}"`)
   return b
}
const set = (i: HTMLInputElement | HTMLTextAreaElement, value: string): void => {
   i.value = value
   i.dispatchEvent(new Event("input", { bubbles: true }))
}
const escape = () =>
   document.activeElement!.dispatchEvent(
      new KeyboardEvent("keydown", { key: "Escape", bubbles: true, cancelable: true }),
   )
// What the section shows: the tree, the editor or the Sources picker.
const view = (): string =>
   section().querySelector(".category-editor")
      ? "editor"
      : section().querySelector(".category-sources")
        ? "sources"
        : section().querySelector(".cat-tree")
          ? "tree"
          : "nothing"

async function openCategories(sub: string | null = null): Promise<HTMLElement> {
   openSettings("categories", sub)
   await settle()
   return section()
}

beforeAll(shimDialog)

beforeEach(() => {
   document.body.replaceChildren()
   invalidate()
   gone.length = 0
   setNotice(() => {})
   setup({
      hooks: { setShowRead: vi.fn(), setCategoryMode: vi.fn(), setMinTier: vi.fn() },
      status: () => document.createElement("div"),
   })
})

afterEach(async () => {
   await closeSettings()
   for (const d of document.querySelectorAll("dialog")) closeDialog(d)
   vi.unstubAllGlobals()
})

describe("Settings › Categories", () => {
   it("the section shows the status line, the relevance profile box and the tree", async () => {
      stubFetch({ snap: snap(TREE) })
      const s = await openCategories()
      expect(s.classList.contains("categories")).toBe(true)
      // The page's heading names it; the section draws no title of its own.
      expect(page().querySelector(".srr-settings-heading")!.textContent).toBe("Categories")
      expect(s.querySelector("h2, h3")).toBeNull()
      const parts = [".sorting-status", ".profile-box", ".cat-tree"].map((sel) => s.querySelector(sel)!)
      expect(parts.every((p) => p !== null)).toBe(true)
      expect(parts[0].compareDocumentPosition(parts[1]) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
      expect(parts[1].compareDocumentPosition(parts[2]) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
      expect(s.querySelector(".sorting-status .status-line")!.textContent).toBe("Sorting: ok · not sorted yet")
      expect(s.querySelector<HTMLTextAreaElement>("#c_profile")!.value).toBe("I follow example things")
      expect([...s.querySelectorAll(".cat-tree td.name")].map((td) => td.textContent)).toEqual([
         "Whole tree",
         "ofertas",
         "ropa",
         "tech",
         "No category",
      ])
      // No Close: the page has its own way out. And no dialog but the page.
      expect([...s.querySelectorAll("button")].map((b) => b.textContent)).not.toContain("Close")
      expect(document.querySelectorAll("dialog")).toHaveLength(1)
   })

   it("a branch name opens its editor at sub <id>; ＋ opens new:<parentId>; the Whole tree's ＋ opens new:tree", async () => {
      stubFetch({ snap: snap(TREE) })
      const s = await openCategories()
      nameBtn("tech").click()
      expect(gone).toEqual(["3"])
      // In place: the editor replaces the tree in the section, no dialog over it.
      expect(view()).toBe("editor")
      expect(document.querySelectorAll("dialog")).toHaveLength(1)
      const ed = s.querySelector<HTMLElement>(".category-editor")!
      expect(ed.querySelector("h3")!.textContent).toBe("Edit branch")
      expect(s.querySelector<HTMLInputElement>("#c_name")!.value).toBe("tech")
      expect(document.activeElement).toBe(s.querySelector("#c_name"))
      button(ed, "Cancel").click()
      expect(view()).toBe("tree")

      addBtn("ofertas").click()
      expect(gone.at(-1)).toBe("new:1")
      expect(view()).toBe("editor")
      expect(s.querySelector(".category-editor h3")!.textContent).toBe("New branch")
      expect(s.querySelector(".category-editor .where")!.textContent).toBe("Under ofertas")
      button(s, "Cancel").click()

      addBtn("Whole tree").click()
      expect(gone.at(-1)).toBe("new:tree")
      expect(s.querySelector(".category-editor .where")!.textContent).toBe("At the top level")
      button(s, "Cancel").click()

      // An address opens the same sub-view directly.
      await closeSettings()
      await openCategories("2")
      expect(view()).toBe("editor")
      expect(section().querySelector<HTMLInputElement>("#c_name")!.value).toBe("ropa")
      await closeSettings()
      await openCategories("new:3")
      expect(section().querySelector(".category-editor .where")!.textContent).toBe("Under tech")
   })

   it("Sources (n) opens sources:<id> / sources:tree in place, with the closed checkbox only for a branch", async () => {
      stubFetch({ snap: snap(TREE) })
      const s = await openCategories()
      sourcesBtn("tech").click()
      expect(gone).toEqual(["sources:3"])
      expect(view()).toBe("sources")
      expect(document.querySelectorAll("dialog")).toHaveLength(1)
      expect(s.querySelector(".category-sources h3")!.textContent).toBe("Sources of tech")
      expect(s.querySelector("input.closed-box")).not.toBeNull()
      expect(document.activeElement).toBe(s.querySelector("input.source-search"))
      button(s, "Cancel").click()

      sourcesBtn("Whole tree").click()
      expect(gone.at(-1)).toBe("sources:tree")
      expect(s.querySelector(".category-sources h3")!.textContent).toBe("Sources of the whole tree")
      expect(s.querySelector(".category-sources .source-chips .label")!.textContent).toBe("gadgets")
      expect(s.querySelector("input.closed-box")).toBeNull()
      button(s, "Cancel").click()

      await closeSettings()
      await openCategories("sources:1")
      expect(section().querySelector(".category-sources h3")!.textContent).toBe("Sources of ofertas")
   })

   it("Save and Cancel go back to the tree with focus on the row's button that opened the editor", async () => {
      const cur = { snap: snap(TREE) }
      const calls = stubFetch(cur, () => json(200, { id: 5 }))
      const s = await openCategories()

      nameBtn("tech").click()
      button(s, "Cancel").click()
      expect(view()).toBe("tree")
      expect(document.activeElement).toBe(nameBtn("tech"))

      sourcesBtn("ropa").click()
      button(s, "Cancel").click()
      expect(document.activeElement).toBe(sourcesBtn("ropa"))

      // Escape goes up the same way.
      addBtn("tech").click()
      escape()
      expect(view()).toBe("tree")
      expect(document.activeElement).toBe(addBtn("tech"))

      addBtn("ofertas").click()
      set(s.querySelector<HTMLInputElement>("#c_name")!, "zapatos")
      cur.snap = snap([TREE[0], TREE[1], cat(5, 1, "zapatos"), TREE[2]])
      button(s, "Save").click()
      await settle()
      expect(writes(calls)).toEqual([
         {
            path: "/api/categories",
            method: "POST",
            body: { parent: 1, name: "zapatos", description: "", tags: [], feeds: [] },
         },
      ])
      expect(view()).toBe("tree")
      expect(row("zapatos")).toBeTruthy()
      // The redraw from the re-read keeps the focus on the same control.
      expect(document.activeElement).toBe(addBtn("ofertas"))
      expect(page().querySelector(":scope > .srr-mdlg-notice")!.textContent).toBe("Added branch zapatos")

      sourcesBtn("Whole tree").click()
      button(s, "Save").click()
      await settle()
      expect(view()).toBe("tree")
      expect(document.activeElement).toBe(sourcesBtn("Whole tree"))
   })

   it("a branch delete asks in a dialog, then goes back to the tree", async () => {
      const cur = { snap: snap(TREE) }
      const calls = stubFetch(cur, () => json(200, { status: "deleted", hits: 10 }))
      const s = await openCategories()
      nameBtn("ropa").click()
      button(s, "Delete").click()
      await settle()
      const ask = document.querySelector<HTMLDialogElement>("dialog.confirm-dialog")!
      expect(ask.open).toBe(true)
      // Over the page, the editor still in place beneath it.
      expect([...document.querySelectorAll("dialog")]).toEqual([page(), ask])
      expect(view()).toBe("editor")
      expect(ask.querySelector(".confirm-msg")!.textContent).toContain('"ropa"')
      button(ask, "Cancel").click()
      await settle()
      expect(view()).toBe("editor")
      expect(writes(calls)).toEqual([])

      button(s, "Delete").click()
      await settle()
      cur.snap = snap([TREE[0], TREE[2]])
      button(document.querySelector("dialog.confirm-dialog")!, "Delete").click()
      await settle()
      expect(writes(calls)).toEqual([{ path: "/api/categories/2", method: "DELETE", body: undefined }])
      expect(view()).toBe("tree")
      expect(document.querySelectorAll("dialog")).toHaveLength(1)
      expect([...s.querySelectorAll(".cat-tree td.name")].map((td) => td.textContent)).toEqual([
         "Whole tree",
         "ofertas",
         "tech",
         "No category",
      ])
      // The focus goes to the parent's row, and the notice to the page.
      expect(document.activeElement).toBe(nameBtn("ofertas"))
      expect(page().querySelector(":scope > .srr-mdlg-notice")!.textContent).toBe("Deleted branch ropa")
   })

   it("a fixed tier of 0 (skip) is kept by an edit", async () => {
      const calls = stubFetch({ snap: snap([cat(0, -1, "zero", "skip"), cat(4, -1, "four")]) })
      const s = await openCategories()
      // Skip is three hollow dots, not none.
      expect(row("zero").querySelectorAll(".srr-tier i")).toHaveLength(3)
      expect(row("zero").querySelectorAll(".srr-tier i.on")).toHaveLength(0)
      nameBtn("zero").click()
      expect(gone).toEqual(["0"])
      const sel = s.querySelector<HTMLSelectElement>("select#c_tier")!
      expect(sel.value).toBe("skip")
      set(s.querySelector<HTMLTextAreaElement>("#c_desc")!, "nothing to read")
      button(s, "Save").click()
      await settle()
      // Unchanged, the tier is not sent: the server keeps skip.
      expect(writes(calls)).toEqual([
         { path: "/api/categories/0", method: "PUT", body: { name: "zero", description: "nothing to read" } },
      ])
      calls.length = 0
      // Skip chosen on a branch without a tier is sent as skip.
      nameBtn("four").click()
      s.querySelector<HTMLSelectElement>("select#c_tier")!.value = "skip"
      button(s, "Save").click()
      await settle()
      expect(writes(calls)).toEqual([
         { path: "/api/categories/4", method: "PUT", body: { name: "four", description: "", tier: "skip" } },
      ])
   })

   it("profile typing survives a redraw on adopted", async () => {
      const cur = { snap: snap(TREE) }
      stubFetch(cur)
      const s = await openCategories()
      const ta = s.querySelector<HTMLTextAreaElement>("#c_profile")!
      ta.focus()
      set(ta, "I follow example things and more")
      // The store moved (a Fetch all ended): the snapshot is dropped, read again
      // and drawn. The tree redraws; the box is the same, still holding the typing.
      cur.snap = snap([...TREE, cat(4, -1, "zeta")], "a profile another device saved")
      invalidate()
      await settle()
      expect(row("zeta")).toBeTruthy()
      expect(s.querySelector("#c_profile")).toBe(ta)
      expect(ta.value).toBe("I follow example things and more")
      expect(document.activeElement).toBe(ta)
      // And across a visit to an editor.
      nameBtn("tech").click()
      button(s, "Cancel").click()
      expect(s.querySelector<HTMLTextAreaElement>("#c_profile")!.value).toBe("I follow example things and more")
   })
})
