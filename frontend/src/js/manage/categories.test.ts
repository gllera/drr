// manage/categories.ts: the Categories view, Settings › Categories
// (D206), one list (D139): the sorter's status line, the
// relevance profile box, the Whole tree row, the branches depth first and
// indented in the overview's order, and a read-only No category row. Each row
// has Sources (n) and ＋; a branch's name opens Edit (name, description,
// Delete), ＋ opens Add (no parent field: the row is the parent), each in
// place of the tree at its sub-view. One Sources picker serves the tree and a
// branch: the chosen tags and feeds as chips, a search box whose suggestions
// grey out what another holder has, both full lists on Save. Every write ends
// in overview.mutated(); no model atom is written, and no write sends `pos`.
// The view runs in the real Settings page (../settings/sections is the
// Categories section alone, ../split a desktop).

import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest"
import { shimDialog } from "../testkit/dialog"
import type { CategoryView, FeedListView, OverviewView, SortingView, TagCount } from "./types"

vi.mock("../refresh", () => ({ requestRefresh: vi.fn() }))
vi.mock("../split", () => ({ isSplit: () => true, onSplitChange: () => {} }))
vi.mock("../settings/sections", async () => {
   const { mount } = await import("../settings/categories")
   return { SECTIONS: [{ id: "categories", label: "Categories", group: "server", subtitle: "", mount }] }
})

import { closeDialog } from "../dialog"
import * as refresh from "../refresh"
import { closeSettings, openSettings, setup } from "../settings/page"
import { sortingSummary } from "./categories"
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

const cat = (
   id: number,
   parent: number,
   name: string,
   pos: number,
   total: number,
   description = "",
   tags: string[] = [],
   feeds: number[] = [],
   closed = false,
   tier: string | null = null,
): CategoryView => ({ id, parent, name, description, pos, total, unread: 0, tags, feeds, closed, tier })

// Depth first, as the server orders it: ofertas (ropa), tech.
const TREE: CategoryView[] = [
   cat(1, -1, "ofertas", 0, 512, "deals and offers"),
   cat(2, 1, "ropa", 0, 96),
   cat(3, -1, "tech", 1, 310),
]
const held = (c: CategoryView, tags: string[], feeds: number[]): CategoryView => ({ ...c, tags, feeds })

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
const FEEDS: FeedListView[] = [
   feed(7, "Ofertas Daily", "ofertas"),
   feed(8, "Rebajas Diarias", "ofertas"),
   feed(9, "Gizmo Daily", "gadgets"),
   feed(10, "Loose"),
]
const TAGS: TagCount[] = [
   { tag: "", feeds: 1, articles: 0 },
   { tag: "gadgets", feeds: 1, articles: 0 },
   { tag: "ofertas", feeds: 2, articles: 0 },
]

const snap = (
   categories: CategoryView[],
   sorting: Partial<SortingView> = {},
   treeSources: { tags: string[]; feeds: number[] } = { tags: [], feeds: [] },
   relevance: OverviewView["relevance"] = { profile: "I follow example things", breakdown: [0, 0, 0, 0, 0] },
): OverviewView => ({
   feeds: FEEDS,
   tags: TAGS,
   recipes: {},
   categories,
   uncategorized: { total: 87, unread: 3 },
   sorting: { ...SORTING, ...sorting },
   tree_sources: treeSources,
   relevance,
   gen: 1,
   last_id: -1,
   fetched_at: 0,
   total: 118000,
   dedup_days: 30,
   version: "test",
})

interface Call {
   path: string
   method?: string
   body?: unknown
}

// `current.down` makes the overview read fail (a re-read that misses after a write landed).
// `current.after` is what a write changes: it is applied once the write is
// asked, so the reads before it (the Sources picker re-reads before its Save,
// D231) still see the store the form opened on.
interface Store {
   snap: OverviewView
   down?: boolean
   after?: { snap?: OverviewView; down?: boolean }
}
function stubFetch(
   current: Store,
   write: () => Response | Promise<Response> = () => json(200, { status: "ok" }),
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
         if (init?.method === "GET" && u.pathname === "/api/overview")
            return current.down ? json(500, { error: "overview down" }) : json(200, current.snap)
         Object.assign(current, current.after)
         current.after = undefined
         return write()
      }),
   )
   return calls
}

const dialogs = (): HTMLDialogElement[] => [...document.querySelectorAll<HTMLDialogElement>("dialog")]
const page = (): HTMLDialogElement => document.querySelector<HTMLDialogElement>("dialog.srr-settings")!
// The section's host, the tree's rows, and the editor or Sources picker drawn in its place.
const sec = (): HTMLElement =>
   page().querySelector<HTMLElement>('section.srr-settings-section[data-section="categories"]')!
const editor = (): HTMLElement => sec().querySelector<HTMLElement>(".category-editor")!
const picker = (): HTMLElement => sec().querySelector<HTMLElement>(".category-sources")!
const pageNotice = (): string | undefined => page().querySelector(":scope > .srr-mdlg-notice")?.textContent ?? undefined
const button = (root: ParentNode, text: string): HTMLButtonElement => {
   const b = [...root.querySelectorAll("button")].find((x) => x.textContent === text)
   if (!b) throw new Error(`no button "${text}"`)
   return b
}
const rows = (d: HTMLElement): HTMLTableRowElement[] => [
   ...d.querySelectorAll<HTMLTableRowElement>(".cat-tree tr[data-row]"),
]
const nameOf = (tr: Element): string => tr.querySelector("td.name")!.textContent!
const countOf = (tr: Element): string => tr.querySelector("td.total")!.textContent!
const row = (d: HTMLElement, name: string): HTMLTableRowElement => {
   const tr = rows(d).find((r) => nameOf(r) === name)
   if (!tr) throw new Error(`no row "${name}"`)
   return tr
}
const sourcesBtn = (tr: Element): HTMLButtonElement => tr.querySelector<HTMLButtonElement>("button.sources-btn")!
const addBtn = (tr: Element): HTMLButtonElement => tr.querySelector<HTMLButtonElement>("button.add-btn")!
const nameBtn = (tr: Element): HTMLButtonElement => tr.querySelector<HTMLButtonElement>("button.branch-name")!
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

// The Sources picker's parts.
const search = (pop: HTMLElement): HTMLInputElement => pop.querySelector<HTMLInputElement>("input.source-search")!
const options = (pop: HTMLElement): HTMLLIElement[] => [
   ...pop.querySelectorAll<HTMLLIElement>("ul.source-suggest li[role=option]"),
]
const option = (pop: HTMLElement, label: string): HTMLLIElement => {
   const li = options(pop).find((o) => o.querySelector(".label")!.textContent === label)
   if (!li) throw new Error(`no suggestion "${label}"`)
   return li
}
const chips = (pop: HTMLElement): string[] =>
   [...pop.querySelectorAll(".source-chips .chip.source")].map((c) => c.querySelector(".label")!.textContent!)
const chipX = (pop: HTMLElement, label: string): HTMLButtonElement =>
   [...pop.querySelectorAll(".source-chips .chip.source")]
      .find((c) => c.querySelector(".label")!.textContent === label)!
      .querySelector<HTMLButtonElement>("button.chip-x")!
const key = (el: HTMLElement, k: string): KeyboardEvent => {
   const e = new KeyboardEvent("keydown", { key: k, bubbles: true, cancelable: true })
   el.dispatchEvent(e)
   return e
}
const active = (pop: HTMLElement): string | undefined =>
   options(pop)
      .find((o) => o.getAttribute("aria-selected") === "true")
      ?.querySelector(".label")!.textContent ?? undefined

// Settings › Categories, once its snapshot has landed.
async function openCategories(): Promise<HTMLElement> {
   openSettings("categories")
   await settle()
   return sec()
}

// Settings closed, the snapshot dropped, `next` served, and Categories opened again.
async function reopen(cur: { snap: OverviewView }, next: OverviewView): Promise<HTMLElement> {
   await closeSettings()
   invalidate()
   cur.snap = next
   return openCategories()
}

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

let shown: string[]

beforeAll(shimDialog)

beforeEach(() => {
   document.body.replaceChildren()
   invalidate()
   shown = []
   setNotice((t) => shown.push(t))
   vi.mocked(refresh.requestRefresh).mockClear()
   setup({ status: () => document.createElement("div") })
})

afterEach(async () => {
   // A section left open still watches the overview: closing Settings ends
   // the watch, before the next test's invalidate().
   await closeSettings()
   for (const d of document.querySelectorAll("dialog")) closeDialog(d)
   vi.unstubAllGlobals()
   vi.useRealTimers()
})

describe("the list (D139)", () => {
   it("is Whole tree, the branches depth first and indented, then No category with its count", async () => {
      stubFetch({ snap: snap(TREE, {}, { tags: ["gadgets"], feeds: [] }) })
      const d = await openCategories()
      const r = rows(d)
      expect(r.map(nameOf)).toEqual(["Whole tree", "ofertas", "ropa", "tech", "No category"])
      expect(r.map((tr) => tr.dataset.row)).toEqual(["root", "branch", "branch", "branch", "none"])
      expect(r.map((tr) => tr.dataset.depth)).toEqual([undefined, "0", "1", "0", undefined])
      // Each level steps in from the Whole tree row (manage.css indents by --depth).
      const level = (tr: Element) => tr.querySelector<HTMLElement>("td.name")!.style.getPropertyValue("--depth")
      expect(r.map(level)).toEqual(["0", "1", "2", "1", "0"])
      // Branch counts and No category's; the root row shows no number (D139).
      expect(r.map(countOf)).toEqual(["", "512", "96", "310", "87"])
   })

   it("counts read in the reader's locale", async () => {
      stubFetch({ snap: { ...snap([cat(1, -1, "big", 0, 1204)]), uncategorized: { total: 12345, unread: 0 } } })
      const d = await openCategories()
      expect(countOf(row(d, "big"))).toBe((1204).toLocaleString())
      expect(countOf(row(d, "No category"))).toBe((12345).toLocaleString())
   })

   it("a branch's name reads as a control: an edit mark after it, named Edit <path>", async () => {
      stubFetch({ snap: snap(TREE) })
      const b = nameBtn(row(await openCategories(), "ropa"))
      expect(b.querySelector("svg.icon use")!.getAttribute("href")).toBe("#srr-i-edit")
      expect(b.getAttribute("aria-label")).toBe("Edit ofertas/ropa")
      expect(b.textContent).toBe("ropa")
   })

   it("renders the overview's order as it is: the server orders siblings, never the view", async () => {
      stubFetch({ snap: snap([cat(5, -1, "zeta", 0, 1), cat(6, -1, "alpha", 1, 2)]) })
      expect(rows(await openCategories()).map(nameOf)).toEqual(["Whole tree", "zeta", "alpha", "No category"])
   })

   it("has no toolbar, no ↑/↓, no sources text and no description column", async () => {
      stubFetch({ snap: snap([held(TREE[0], ["ofertas"], [9]), TREE[1], TREE[2]]) })
      const d = await openCategories()
      expect(d.querySelector(".toolbar")).toBeNull()
      expect(d.querySelector("thead")).toBeNull()
      expect([...d.querySelectorAll("button")].map((b) => b.textContent)).not.toContain("Add branch")
      expect(d.querySelector('[title="Move up"], [title="Move down"]')).toBeNull()
      expect(d.textContent).not.toMatch(/[↑↓]/)
      expect(d.textContent).not.toContain("tags:")
      expect(d.textContent).not.toContain("Gizmo Daily")
      expect(d.textContent).not.toContain("deals and offers")
   })

   it("each row has Sources (n) and ＋; n counts tags plus feeds, plain Sources for none", async () => {
      const tree = [held(TREE[0], ["ofertas"], [9]), TREE[1], held(TREE[2], [], [0])]
      stubFetch({ snap: snap(tree, {}, { tags: ["gadgets"], feeds: [] }) })
      const r = rows(await openCategories())
      expect(r.slice(0, 4).map((tr) => sourcesBtn(tr).textContent)).toEqual([
         "Sources (1)",
         "Sources (2)",
         "Sources",
         "Sources (1)",
      ])
      expect(r.slice(0, 4).map((tr) => addBtn(tr).textContent)).toEqual(["＋", "＋", "＋", "＋"])
      expect(addBtn(r[0]).getAttribute("aria-label")).toBe("Add a top-level branch")
      expect(addBtn(r[1]).getAttribute("aria-label")).toBe("Add a branch under ofertas")
      // The Whole tree row has no Edit and no Delete; No category has no button at all.
      expect(r[0].querySelectorAll("button")).toHaveLength(2)
      expect(nameBtn(r[0])).toBeNull()
      expect(r[0].querySelector('[title="Delete"], [title="Edit"]')).toBeNull()
      expect(r[4].querySelectorAll("button")).toHaveLength(0)
   })

   it("the Whole tree row says nothing is sorted only when nothing is claimed anywhere", async () => {
      const note = "no sources: nothing is sorted"
      const cur = { snap: snap(TREE) }
      stubFetch(cur)
      let d = await openCategories()
      // Its own full-width line right under the Whole tree row, whose count cell stays empty.
      const root = row(d, "Whole tree")
      expect(countOf(root)).toBe("")
      const line = root.nextElementSibling as HTMLTableRowElement
      expect(line.classList.contains("note-row")).toBe(true)
      expect(line.textContent).toBe(note)
      expect(line.querySelector("td")!.colSpan).toBe(3)

      d = await reopen(cur, snap(TREE, {}, { tags: ["gadgets"], feeds: [] }))
      expect(d.querySelector(".note-row")).toBeNull()
      expect(d.textContent).not.toContain(note)

      d = await reopen(cur, snap([TREE[0], held(TREE[1], [], [0]), TREE[2]]))
      expect(d.textContent).not.toContain(note)
   })

   it("with the snapshot dropped, a row's button reads it again and redraws the rows before its editor opens", async () => {
      const cur = { snap: snap(TREE) }
      stubFetch(cur)
      const d = await openCategories()
      // A Fetch all ended meanwhile: the store moved and the snapshot was
      // dropped. The open section hears it and reads again; the press shares
      // that read, then looks its branch up.
      cur.snap = snap([TREE[0], TREE[1], cat(3, -1, "tech", 1, 310, "gadgets and chips", ["gadgets"], [])])
      invalidate()
      sourcesBtn(row(d, "tech")).click()
      expect(picker()).toBeNull()
      await settle()
      expect(chips(picker())).toEqual(["gadgets"])
      button(picker(), "Cancel").click()
      expect(sourcesBtn(row(d, "tech")).textContent).toBe("Sources (1)")

      invalidate()
      nameBtn(row(d, "tech")).click()
      expect(editor()).toBeNull()
      await settle()
      expect(field(editor(), "description").value).toBe("gadgets and chips")
      button(editor(), "Cancel").click()

      invalidate()
      addBtn(row(d, "ofertas")).click()
      await settle()
      expect(editor().querySelector(".where")!.textContent).toBe("Under ofertas")
   })

   it("the open section hears the overview: a dropped snapshot is read again and drawn with no press, and a closed one stops hearing it", async () => {
      const cur = { snap: snap(TREE) }
      const calls = stubFetch(cur)
      const d = await openCategories()
      cur.snap = snap([TREE[0], TREE[1], cat(3, -1, "tech", 1, 310, "", ["gadgets"], [])])
      invalidate()
      await settle()
      expect(sourcesBtn(row(d, "tech")).textContent).toBe("Sources (1)")
      await closeSettings()
      const reads = calls.length
      invalidate()
      await settle()
      expect(calls.length).toBe(reads)
   })

   it("with the snapshot dropped, a failed read notices and opens no editor", async () => {
      const cur: Store = { snap: snap(TREE) }
      stubFetch(cur)
      const d = await openCategories()
      cur.down = true
      invalidate()
      sourcesBtn(row(d, "tech")).click()
      await settle()
      expect(picker()).toBeNull()
      expect(pageNotice()).toContain("overview down")
      nameBtn(row(d, "tech")).click()
      addBtn(row(d, "Whole tree")).click()
      await settle()
      expect(editor()).toBeNull()
      expect(dialogs()).toEqual([page()])
   })

   it("with the snapshot dropped, a branch deleted elsewhere opens nothing and leaves the list", async () => {
      const cur = { snap: snap(TREE) }
      stubFetch(cur)
      const d = await openCategories()
      cur.snap = snap([TREE[0], TREE[1]])
      invalidate()
      sourcesBtn(row(d, "tech")).click()
      await settle()
      expect(picker()).toBeNull()
      expect(rows(d).map(nameOf)).toEqual(["Whole tree", "ofertas", "ropa", "No category"])
      expect(pageNotice()).toBe('Branch "tech" is no longer in the tree')
   })

   it("an address naming a branch the store lacks shows the tree and says so", async () => {
      stubFetch({ snap: snap(TREE) })
      openSettings("categories", "9")
      await settle()
      expect(editor()).toBeNull()
      expect(rows(sec()).map(nameOf)).toEqual(["Whole tree", "ofertas", "ropa", "tech", "No category"])
      expect(pageNotice()).toBe("No branch with id 9")
      await closeSettings()
      openSettings("categories", "sources:9")
      await settle()
      expect(picker()).toBeNull()
      expect(pageNotice()).toBe("No branch with id 9")
      await closeSettings()
      // Not an address of this section at all: the tree.
      openSettings("categories", "bogus")
      await settle()
      expect(editor()).toBeNull()
      expect(rows(sec())).toHaveLength(5)
   })

   it("a failed overview read notices and draws nothing", async () => {
      vi.stubGlobal(
         "fetch",
         vi.fn(async () => json(500, { error: "overview down" })),
      )
      openSettings("categories")
      await settle()
      expect(sec().childElementCount).toBe(0)
      expect(pageNotice()).toContain("overview down")
   })
})

describe("the status line (D139)", () => {
   it("sits at the top, above the list: off, ok with the details, the error with the unsortable count", async () => {
      const now = Math.floor(Date.now() / 1000)
      const cur = { snap: snap(TREE, { enabled: false }) }
      stubFetch(cur)
      let d = await openCategories()
      const above = d.querySelector(".sorting-status")!.compareDocumentPosition(d.querySelector(".cat-tree")!)
      expect(above & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
      expect(d.querySelector(".sorting-status .status-line")!.textContent).toBe("Sorting: off")

      d = await reopen(
         cur,
         snap(
            TREE,
            { last_ok: now - 7200, model: "claude-test", calls: 3, input_tokens: 100, output_tokens: 20 },
            { tags: ["gadgets"], feeds: [] },
         ),
      )
      expect(d.querySelector(".sorting-status .status-line")!.textContent).toBe("Sorting: ok · last sorted 2h ago")
      const text = d.querySelector(".sorting-status")!.textContent!
      expect(text).toContain("claude-test")
      expect(text).toContain("3 calls")

      d = await reopen(
         cur,
         snap(
            TREE,
            { last_ok: now - 7200, last_failure: now - 60, failures: 2, last_error: "overloaded", unsortable: 4 },
            { tags: ["gadgets"], feeds: [] },
         ),
      )
      expect(d.querySelector(".sorting-status .status-line")!.textContent).toBe("Sorting: overloaded · 4 unsortable")
   })

   it("says no sources when enabled and nothing is claimed (D138)", async () => {
      stubFetch({ snap: snap(TREE) })
      const d = await openCategories()
      expect(d.querySelector(".sorting-status .status-line")!.textContent).toBe("Sorting: off · no sources")
   })
})

describe("adding and editing (D139)", () => {
   it("＋ on a branch opens Add in place with no parent field, and saving POSTs under that branch", async () => {
      const cur = { snap: snap(TREE) }
      const calls = stubFetch(cur, () => json(200, { id: 5 }))
      const d = await openCategories()
      addBtn(row(d, "ofertas")).click()
      const ed = editor()
      expect(d.querySelector(".cat-tree")).toBeNull()
      expect(dialogs()).toEqual([page()])
      expect(ed.querySelector("h3")!.textContent).toBe("New branch")
      expect(ed.querySelector(".where")!.textContent).toBe("Under ofertas")
      expect(ed.querySelector("select:not(#srr-cat-tier)")).toBeNull()
      expect(ed.querySelector('[name="parent"]')).toBeNull()
      expect([...ed.querySelectorAll("button")].map((b) => b.textContent)).not.toContain("Delete")
      set(field(ed, "name"), "  zapatos ")
      set(field(ed, "description"), "shoes")
      cur.snap = snap([TREE[0], TREE[1], cat(5, 1, "zapatos", 1, 0, "shoes"), TREE[2]])
      button(ed, "Save").click()
      await settle()
      expect(writes(calls)).toEqual([
         {
            path: "/api/categories",
            method: "POST",
            body: { parent: 1, name: "zapatos", description: "shoes", tags: [], feeds: [] },
         },
      ])
      expect(refresh.requestRefresh).toHaveBeenCalledTimes(1)
      expect(ed.isConnected).toBe(false)
      expect(rows(d).map(nameOf)).toEqual(["Whole tree", "ofertas", "ropa", "zapatos", "tech", "No category"])
      // Back on the tree, the focus is on the ＋ that opened the editor, in the new rows.
      expect(document.activeElement).toBe(addBtn(row(d, "ofertas")))
   })

   it("＋ on Whole tree POSTs a top-level branch (parent -1)", async () => {
      const calls = stubFetch({ snap: snap(TREE) }, () => json(200, { id: 5 }))
      addBtn(row(await openCategories(), "Whole tree")).click()
      const ed = editor()
      expect(ed.querySelector(".where")!.textContent).toBe("At the top level")
      set(field(ed, "name"), "cine")
      button(ed, "Save").click()
      await settle()
      expect(writes(calls)).toEqual([
         {
            path: "/api/categories",
            method: "POST",
            body: { parent: -1, name: "cine", description: "", tags: [], feeds: [] },
         },
      ])
   })

   it("＋ on branch id 0 POSTs parent 0", async () => {
      const calls = stubFetch({ snap: snap([cat(0, -1, "zero", 0, 1)]) }, () => json(200, { id: 1 }))
      addBtn(row(await openCategories(), "zero")).click()
      expect(editor().querySelector(".where")!.textContent).toBe("Under zero")
      set(field(editor(), "name"), "child")
      button(editor(), "Save").click()
      await settle()
      expect((writes(calls)[0].body as { parent: number }).parent).toBe(0)
   })

   it("Edit and Sources on branch id 0 PUT to /api/categories/0", async () => {
      const calls = stubFetch({ snap: snap([cat(0, -1, "zero", 0, 1)]) })
      const d = await openCategories()
      nameBtn(row(d, "zero")).click()
      button(editor(), "Save").click()
      await settle()
      sourcesBtn(row(d, "zero")).click()
      set(search(picker()), "ofer")
      key(search(picker()), "Enter")
      button(picker(), "Save").click()
      await settle()
      expect(writes(calls)).toEqual([
         { path: "/api/categories/0", method: "PUT", body: { name: "zero", description: "" } },
         { path: "/api/categories/0", method: "PUT", body: { tags: ["ofertas"], feeds: [], closed: false } },
      ])
   })

   it("clicking a branch's name opens Edit: name, description with its hint, Delete; Save PUTs both texts only", async () => {
      const calls = stubFetch({ snap: snap([held(TREE[0], ["ofertas"], [7]), TREE[1], TREE[2]]) })
      nameBtn(row(await openCategories(), "ofertas")).click()
      const ed = editor()
      expect(ed.querySelector("h3")!.textContent).toBe("Edit branch")
      expect(field(ed, "name").value).toBe("ofertas")
      const desc = ed.querySelector<HTMLTextAreaElement>("#srr-cat-desc")!
      expect(desc.tagName).toBe("TEXTAREA")
      expect(desc.value).toBe("deals and offers")
      expect(Number(desc.rows)).toBeGreaterThan(1)
      expect(ed.querySelector('label[for="srr-cat-desc"]')).not.toBeNull()
      expect(ed.querySelector(".desc-hint")!.textContent).toContain("Claude reads")
      expect(button(ed, "Delete")).toBeTruthy()
      expect(ed.querySelector("select:not(#srr-cat-tier)")).toBeNull()
      set(field(ed, "name"), "deals")
      set(field(ed, "description"), "bargains")
      button(ed, "Save").click()
      await settle()
      // The sources are the Sources picker's: Edit leaves them alone.
      expect(writes(calls)).toEqual([
         { path: "/api/categories/1", method: "PUT", body: { name: "deals", description: "bargains" } },
      ])
      expect(refresh.requestRefresh).toHaveBeenCalled()
   })

   // Edit sends both texts whole: a branch renamed, re-described, given
   // another tier or deleted since the form opened is not overwritten. The
   // typed texts stay until Reload draws the form from the store; Add has
   // nothing to compare and is not held (D231).
   it("Edit's Save over a branch changed or deleted since the form opened sends nothing; Reload draws it as stored", async () => {
      const cur: Store = { snap: snap(TREE) }
      const calls = stubFetch(cur)
      const d = await openCategories()
      nameBtn(row(d, "tech")).click()
      set(field(editor(), "name"), "mine")
      cur.snap = snap([TREE[0], TREE[1], cat(3, -1, "tech", 1, 310, "theirs")])
      button(editor(), "Save").click()
      await settle()
      const err = () => editor().querySelector(".formerr")!
      expect(err().textContent).toBe("This branch changed since you opened it. Reload")
      expect(writes(calls)).toEqual([])
      expect(field(editor(), "name").value).toBe("mine")

      err().querySelector<HTMLButtonElement>("button.stale-reload")!.click()
      await settle()
      expect(field(editor(), "name").value).toBe("tech")
      expect(field(editor(), "description").value).toBe("theirs")
      expect(err().textContent).toBe("")

      // Another tier counts too, and so does the branch's deletion.
      cur.snap = snap([TREE[0], TREE[1], cat(3, -1, "tech", 1, 310, "theirs", [], [], false, "must")])
      button(editor(), "Save").click()
      await settle()
      expect(err().textContent).toBe("This branch changed since you opened it. Reload")
      cur.snap = snap([TREE[0], TREE[1]])
      button(editor(), "Save").click()
      await settle()
      expect(err().textContent).toBe("This branch was deleted since you opened it. Reload")
      expect(writes(calls)).toEqual([])

      // Reload on a deleted branch shows the tree, which says so.
      err().querySelector<HTMLButtonElement>("button.stale-reload")!.click()
      await settle()
      expect(sec().querySelector(".category-editor")).toBeNull()
      expect(pageNotice()).toBe("No branch with id 3")

      // Its sources moving elsewhere does not hold a rename: Edit never sends
      // them. (Up first: the address still names the branch.)
      key(sec(), "Escape")
      cur.snap = snap([TREE[0], TREE[1], held(cat(3, -1, "tech", 1, 310, "theirs"), ["gadgets"], [])])
      invalidate()
      await settle()
      nameBtn(row(d, "tech")).click()
      cur.snap = snap([TREE[0], TREE[1], held(cat(3, -1, "tech", 1, 310, "theirs"), ["ofertas"], [9])])
      set(field(editor(), "name"), "gear")
      button(editor(), "Save").click()
      await settle()
      expect(writes(calls)).toEqual([
         { path: "/api/categories/3", method: "PUT", body: { name: "gear", description: "theirs" } },
      ])
   })

   it("Add carries the same description hint", async () => {
      stubFetch({ snap: snap(TREE) })
      addBtn(row(await openCategories(), "tech")).click()
      expect(editor().querySelector(".desc-hint")!.textContent).toContain("Claude reads")
   })

   it("Delete in Edit asks first, naming the branch and how many articles leave, then DELETEs", async () => {
      const calls = stubFetch({ snap: snap(TREE) }, () => json(200, { status: "deleted", hits: 512 }))
      const d = await openCategories()
      nameBtn(row(d, "ofertas")).click()
      const ed = editor()
      button(ed, "Delete").click()
      await settle()
      let ask = dialogs().at(-1)!
      expect(ask.className).toContain("confirm-dialog")
      expect(ask.querySelector(".confirm-msg")!.textContent).toContain("ofertas")
      expect(ask.querySelector(".confirm-msg")!.textContent).toContain("512 articles leave this lane")
      button(ask, "Cancel").click()
      await settle()
      expect(writes(calls)).toEqual([])
      expect(ed.isConnected).toBe(true)

      button(ed, "Delete").click()
      await settle()
      ask = dialogs().at(-1)!
      button(ask, "Delete").click()
      await settle()
      expect(writes(calls)).toEqual([{ path: "/api/categories/1", method: "DELETE", body: undefined }])
      expect(ed.isConnected).toBe(false)
      expect(d.querySelector(".cat-tree")).not.toBeNull()
      expect(dialogs()).toEqual([page()])
      expect(refresh.requestRefresh).toHaveBeenCalled()
      expect(pageNotice()).toContain("ofertas")
   })

   it("after a delete the focus goes to the parent's row, else the next row, else the previous, else Whole tree's ＋", async () => {
      const four = [
         cat(1, -1, "ofertas", 0, 1),
         cat(2, 1, "ropa", 0, 1),
         cat(3, -1, "tech", 1, 1),
         cat(4, -1, "zeta", 2, 1),
      ]
      const cur = { snap: snap(four) }
      stubFetch(cur, () => json(200, { status: "deleted", hits: 0 }))
      const d = await openCategories()
      const del = async (name: string, left: CategoryView[]) => {
         nameBtn(row(d, name)).click()
         button(editor(), "Delete").click()
         await settle()
         cur.snap = snap(left)
         button(dialogs().at(-1)!, "Delete").click()
         await settle()
         expect(dialogs()).toEqual([page()])
         expect(rows(d).map(nameOf)).toEqual(["Whole tree", ...left.map((c) => c.name), "No category"])
      }
      await del("ropa", [four[0], four[2], four[3]])
      expect(document.activeElement).toBe(nameBtn(row(d, "ofertas")))
      await del("ofertas", [four[2], four[3]])
      expect(document.activeElement).toBe(nameBtn(row(d, "tech")))
      await del("zeta", [four[2]])
      expect(document.activeElement).toBe(nameBtn(row(d, "tech")))
      await del("tech", [])
      expect(document.activeElement).toBe(addBtn(row(d, "Whole tree")))
   })

   it("a declined delete leaves the editor where it was, and its Cancel focuses the branch's own name", async () => {
      stubFetch({ snap: snap(TREE) })
      const d = await openCategories()
      nameBtn(row(d, "ropa")).click()
      button(editor(), "Delete").click()
      await settle()
      button(dialogs().at(-1)!, "Cancel").click()
      await settle()
      button(editor(), "Cancel").click()
      expect(document.activeElement).toBe(nameBtn(row(d, "ropa")))
   })

   it("a 400 shows the server's message in the editor and keeps it open", async () => {
      const calls = stubFetch({ snap: snap(TREE) }, () => json(400, { error: "name already used here" }))
      addBtn(row(await openCategories(), "Whole tree")).click()
      const ed = editor()
      set(field(ed, "name"), "tech")
      button(ed, "Save").click()
      await settle()
      expect(ed.isConnected).toBe(true)
      expect(ed.querySelector(".formerr")!.textContent).toContain("name already used here")
      expect(writes(calls)).toHaveLength(1)
   })

   it("pre-checks an empty name and a slash without a request", async () => {
      const calls = stubFetch({ snap: snap(TREE) })
      addBtn(row(await openCategories(), "Whole tree")).click()
      const ed = editor()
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
      addBtn(row(await openCategories(), "Whole tree")).click()
      const ed = editor()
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
      nameBtn(row(await openCategories(), "tech")).click()
      const ed = editor()
      set(field(ed, "description"), "🎉".repeat(601))
      button(ed, "Save").click()
      await settle()
      expect(ed.querySelector(".formerr")!.textContent).toContain("600")
      expect(writes(calls)).toEqual([])
   })
})

describe("ids", () => {
   it("every id the view creates or names is srr- prefixed: the top, Edit, Add and Sources", async () => {
      stubFetch({ snap: snap(TREE) })
      const d = await openCategories()
      const all: string[] = idsOf(d)
      nameBtn(row(d, "tech")).click()
      all.push(...idsOf(sec()))
      key(field(editor(), "name"), "Escape")
      addBtn(row(d, "tech")).click()
      all.push(...idsOf(sec()))
      key(field(editor(), "name"), "Escape")
      sourcesBtn(row(d, "tech")).click()
      set(search(picker()), "o")
      all.push(...idsOf(sec()))
      expect(all).toEqual(
         expect.arrayContaining(["srr-cat-profile", "srr-cat-name", "srr-cat-desc-hint", "srr-cat-closed-hint"]),
      )
      expect(all.filter((id) => !id.startsWith("srr-"))).toEqual([])
   })
})

describe("the Sources picker (D139)", () => {
   it("typing suggests a tag with its feed count; Enter adds it, ✕ removes it, Save PUTs both lists", async () => {
      const cur = { snap: snap(TREE) }
      const calls = stubFetch(cur)
      const d = await openCategories()
      sourcesBtn(row(d, "tech")).click()
      const pop = picker()
      expect(d.querySelector(".cat-tree")).toBeNull()
      expect(dialogs()).toEqual([page()])
      expect(pop.querySelector("h3")!.textContent).toBe("Sources of tech")
      expect(pop.querySelector(".sources-explain")!.textContent).toBe(
         "Articles of these tags and feeds are sorted only inside this branch. Anything no source claims is never sorted.",
      )
      const box = search(pop)
      expect(box.placeholder).toBe("Add a tag or feed…")
      expect(document.activeElement).toBe(box)
      expect(chips(pop)).toEqual([])
      // Nothing is suggested before a letter is typed.
      expect(options(pop)).toEqual([])

      set(box, "ofer")
      const tag = option(pop, "ofertas")
      expect(tag.querySelector(".meta")!.textContent).toBe("tag · 2 feeds")
      // A feed whose title matches comes with its tag.
      expect(option(pop, "Ofertas Daily").querySelector(".meta")!.textContent).toBe("feed · ofertas")
      expect(options(pop).map((o) => o.querySelector(".label")!.textContent)).toEqual(["ofertas", "Ofertas Daily"])
      expect(active(pop)).toBe("ofertas")
      const enter = key(box, "Enter")
      expect(enter.defaultPrevented).toBe(true)
      expect(chips(pop)).toEqual(["ofertas"])
      // The box empties, keeps the focus, and the chosen tag is no suggestion any more.
      expect(box.value).toBe("")
      expect(document.activeElement).toBe(box)
      set(box, "ofer")
      expect(options(pop).map((o) => o.querySelector(".label")!.textContent)).toEqual(["Ofertas Daily"])
      set(box, "")

      set(box, "giz")
      key(box, "Enter")
      expect(chips(pop)).toEqual(["ofertas", "Gizmo Daily"])
      chipX(pop, "Gizmo Daily").click()
      expect(chips(pop)).toEqual(["ofertas"])

      cur.after = { snap: snap([TREE[0], TREE[1], held(TREE[2], ["ofertas"], [])]) }
      button(pop, "Save").click()
      await settle()
      expect(writes(calls)).toEqual([
         { path: "/api/categories/3", method: "PUT", body: { tags: ["ofertas"], feeds: [], closed: false } },
      ])
      expect(pop.isConnected).toBe(false)
      expect(refresh.requestRefresh).toHaveBeenCalledTimes(1)
      expect(sourcesBtn(row(d, "tech")).textContent).toBe("Sources (1)")
      expect(document.activeElement).toBe(sourcesBtn(row(d, "tech")))
   })

   it("the Whole tree's picker says anywhere in the tree and saves to /api/category-sources", async () => {
      const calls = stubFetch({ snap: snap(TREE, {}, { tags: ["gadgets"], feeds: [] }) })
      sourcesBtn(row(await openCategories(), "Whole tree")).click()
      const pop = picker()
      expect(pop.querySelector("h3")!.textContent).toBe("Sources of the whole tree")
      expect(pop.querySelector(".sources-explain")!.textContent).toBe(
         "Articles of these tags and feeds are sorted anywhere in the tree. Anything no source claims is never sorted.",
      )
      expect(chips(pop)).toEqual(["gadgets"])
      set(search(pop), "loo")
      option(pop, "Loose").click()
      expect(chips(pop)).toEqual(["gadgets", "Loose"])
      button(pop, "Save").click()
      await settle()
      expect(writes(calls)).toEqual([
         { path: "/api/category-sources", method: "PUT", body: { tags: ["gadgets"], feeds: [10] } },
      ])
   })

   it("a source another branch holds shows in <path>, greyed, and cannot be picked by click or by keyboard", async () => {
      const tree = [TREE[0], held(TREE[1], ["gadgets"], [8]), TREE[2]]
      const calls = stubFetch({ snap: snap(tree) })
      sourcesBtn(row(await openCategories(), "tech")).click()
      const pop = picker()
      const box = search(pop)
      set(box, "gadg")
      const li = option(pop, "gadgets")
      expect(li.textContent).toContain("in ofertas/ropa")
      expect(li.getAttribute("aria-disabled")).toBe("true")
      expect(li.classList.contains("held")).toBe(true)
      li.click()
      expect(chips(pop)).toEqual([])
      // Every match is held: the note says where, to a screen reader too.
      const note = pop.querySelector(".suggest-note")!
      expect(note.getAttribute("aria-live")).toBe("polite")
      expect(note.textContent).toBe("gadgets is a source of ofertas/ropa")
      // The only match is held: no option is active, and Enter adds nothing.
      expect(active(pop)).toBeUndefined()
      key(box, "ArrowDown")
      expect(active(pop)).toBeUndefined()
      key(box, "Enter")
      expect(chips(pop)).toEqual([])

      // A held feed between free ones: the arrows step over it.
      set(box, "a")
      expect(options(pop).map((o) => o.querySelector(".label")!.textContent)).toEqual([
         "gadgets",
         "ofertas",
         "Ofertas Daily",
         "Rebajas Diarias",
         "Gizmo Daily",
      ])
      expect(option(pop, "Rebajas Diarias").textContent).toContain("in ofertas/ropa")
      expect(active(pop)).toBe("ofertas")
      key(box, "ArrowDown")
      expect(active(pop)).toBe("Ofertas Daily")
      key(box, "ArrowDown")
      expect(active(pop)).toBe("Gizmo Daily")
      key(box, "ArrowDown")
      expect(active(pop)).toBe("Gizmo Daily")
      key(box, "ArrowUp")
      expect(active(pop)).toBe("Ofertas Daily")
      key(box, "ArrowUp")
      key(box, "ArrowUp")
      expect(active(pop)).toBe("ofertas")
      key(box, "ArrowDown")
      key(box, "Enter")
      expect(chips(pop)).toEqual(["Ofertas Daily"])
      button(pop, "Save").click()
      await settle()
      expect(writes(calls)).toEqual([
         { path: "/api/categories/3", method: "PUT", body: { tags: [], feeds: [7], closed: false } },
      ])
   })

   it("when several matches are all held the note says so; a free match clears it", async () => {
      const tree = [TREE[0], held(TREE[1], [], [20, 21]), TREE[2]]
      stubFetch({ snap: { ...snap(tree), feeds: [...FEEDS, feed(20, "Held One"), feed(21, "Held Two")] } })
      sourcesBtn(row(await openCategories(), "tech")).click()
      const pop = picker()
      const note = pop.querySelector(".suggest-note")!
      expect(note.getAttribute("aria-live")).toBe("polite")
      expect(note.textContent).toBe("")
      set(search(pop), "held")
      expect(note.textContent).toBe("Every match is a source elsewhere")
      set(search(pop), "gizmo")
      expect(note.textContent).toBe("")
      set(search(pop), "nothing like it")
      expect(note.textContent).toBe("No tag or feed matches.")
   })

   it("in a branch's picker, a source of the tree shows in the whole tree; in the tree's, a branch's shows its path", async () => {
      const tree = [TREE[0], TREE[1], held(TREE[2], [], [9])]
      stubFetch({ snap: snap(tree, {}, { tags: ["ofertas"], feeds: [] }) })
      const d = await openCategories()
      sourcesBtn(row(d, "ropa")).click()
      let pop = picker()
      set(search(pop), "ofertas")
      expect(option(pop, "ofertas").textContent).toContain("in the whole tree")
      expect(option(pop, "ofertas").getAttribute("aria-disabled")).toBe("true")
      button(pop, "Cancel").click()

      sourcesBtn(row(d, "Whole tree")).click()
      pop = picker()
      set(search(pop), "gizmo")
      expect(option(pop, "Gizmo Daily").textContent).toContain("in tech")
      expect(option(pop, "Gizmo Daily").getAttribute("aria-disabled")).toBe("true")
   })

   it("the branch's own sources are its chips, and one the store no longer lists can still be removed", async () => {
      const tree = [held(TREE[0], ["gone", "ofertas"], [7]), TREE[1], TREE[2]]
      const calls = stubFetch({ snap: snap(tree) })
      sourcesBtn(row(await openCategories(), "ofertas")).click()
      const pop = picker()
      expect(chips(pop)).toEqual(["gone", "ofertas", "Ofertas Daily"])
      chipX(pop, "gone").click()
      button(pop, "Save").click()
      await settle()
      expect(writes(calls)).toEqual([
         { path: "/api/categories/1", method: "PUT", body: { tags: ["ofertas"], feeds: [7], closed: false } },
      ])
   })

   it("✕ hands the focus to the next chip's ✕, then the previous one's, then the search box", async () => {
      stubFetch({ snap: snap([held(TREE[0], ["gadgets", "ofertas"], [7]), TREE[1], TREE[2]]) })
      sourcesBtn(row(await openCategories(), "ofertas")).click()
      const pop = picker()
      chipX(pop, "gadgets").focus()
      chipX(pop, "gadgets").click()
      expect(document.activeElement).toBe(chipX(pop, "ofertas"))
      chipX(pop, "Ofertas Daily").click()
      expect(document.activeElement).toBe(chipX(pop, "ofertas"))
      chipX(pop, "ofertas").click()
      expect(chips(pop)).toEqual([])
      expect(document.activeElement).toBe(search(pop))
   })

   it("feed id 0 can be found by its title, added, saved and counted", async () => {
      const zero = (cats: CategoryView[]) => ({ ...snap(cats), feeds: [feed(0, "Zeroth"), ...FEEDS] })
      const cur = { snap: zero(TREE) }
      const calls = stubFetch(cur)
      const d = await openCategories()
      sourcesBtn(row(d, "tech")).click()
      const pop = picker()
      set(search(pop), "zero")
      expect(option(pop, "Zeroth").querySelector(".meta")!.textContent).toBe("feed")
      key(search(pop), "Enter")
      expect(chips(pop)).toEqual(["Zeroth"])
      cur.after = { snap: zero([TREE[0], TREE[1], held(TREE[2], [], [0])]) }
      button(pop, "Save").click()
      await settle()
      expect(writes(calls)).toEqual([
         { path: "/api/categories/3", method: "PUT", body: { tags: [], feeds: [0], closed: false } },
      ])
      expect(sourcesBtn(row(d, "tech")).textContent).toBe("Sources (1)")
      sourcesBtn(row(d, "tech")).click()
      expect(chips(picker())).toEqual(["Zeroth"])
   })

   it("Cancel discards what was picked", async () => {
      const calls = stubFetch({ snap: snap(TREE) })
      const d = await openCategories()
      sourcesBtn(row(d, "tech")).click()
      let pop = picker()
      set(search(pop), "ofer")
      key(search(pop), "Enter")
      expect(chips(pop)).toEqual(["ofertas"])
      button(pop, "Cancel").click()
      expect(pop.isConnected).toBe(false)
      expect(writes(calls)).toEqual([])
      sourcesBtn(row(d, "tech")).click()
      pop = picker()
      expect(chips(pop)).toEqual([])
   })

   it("Escape closes the open suggestions first, then goes back to the tree", async () => {
      stubFetch({ snap: snap(TREE) })
      const d = await openCategories()
      sourcesBtn(row(d, "tech")).click()
      const pop = picker()
      const box = search(pop)
      set(box, "ofer")
      expect(options(pop)).toHaveLength(2)
      expect(box.getAttribute("aria-expanded")).toBe("true")
      key(box, "Escape")
      expect(pop.isConnected).toBe(true)
      expect(options(pop)).toEqual([])
      expect(box.getAttribute("aria-expanded")).toBe("false")
      key(box, "Escape")
      expect(pop.isConnected).toBe(false)
      expect(page().open).toBe(true)
      expect(document.activeElement).toBe(sourcesBtn(row(d, "tech")))
   })

   it("ArrowDown on an empty box lists everything, capped, with what is left counted", async () => {
      const many = Array.from({ length: 30 }, (_, i) => feed(100 + i, `Feed ${String(i).padStart(2, "0")}`))
      stubFetch({ snap: { ...snap(TREE), feeds: many, tags: [{ tag: "", feeds: 30, articles: 0 }] } })
      sourcesBtn(row(await openCategories(), "tech")).click()
      const pop = picker()
      key(search(pop), "ArrowDown")
      expect(options(pop)).toHaveLength(12)
      expect(active(pop)).toBe("Feed 00")
      expect(pop.querySelector(".suggest-note")!.textContent).toBe("18 more: keep typing")
   })

   it("matches ignoring case and accents, and never offers the untagged bucket", async () => {
      stubFetch({ snap: { ...snap(TREE), feeds: [...FEEDS, feed(11, "Electrónica Hoy", "tecnología")] } })
      sourcesBtn(row(await openCategories(), "tech")).click()
      const pop = picker()
      set(search(pop), "ELECTRONICA")
      expect(options(pop).map((o) => o.querySelector(".label")!.textContent)).toEqual(["Electrónica Hoy"])
      expect(option(pop, "Electrónica Hoy").querySelector(".meta")!.textContent).toBe("feed · tecnología")
      // Everything, listed: the tags are the named ones only, never the untagged bucket.
      set(search(pop), "")
      key(search(pop), "ArrowDown")
      expect(
         options(pop)
            .filter((o) => o.dataset.kind === "tag")
            .map((o) => o.querySelector(".label")!.textContent),
      ).toEqual(["gadgets", "ofertas"])
   })

   it("a save whose re-read fails keeps the list it had, and the notice says the write landed", async () => {
      const cur: Store = { snap: snap(TREE) }
      stubFetch(cur)
      const d = await openCategories()
      sourcesBtn(row(d, "tech")).click()
      const pop = picker()
      set(search(pop), "ofer")
      key(search(pop), "Enter")
      cur.after = { down: true }
      button(pop, "Save").click()
      await settle()
      expect(pop.isConnected).toBe(false)
      // Not an empty tree that says nothing is sorted: the rows it showed.
      expect(rows(d).map(nameOf)).toEqual(["Whole tree", "ofertas", "ropa", "tech", "No category"])
      expect(pageNotice()).toContain("Updated the sources of tech")
      expect(pageNotice()).toContain("could not be re-read")
   })

   // The operator left the picker (Escape) while the PUT was out: its error
   // box went with it, so the refusal is noticed on the page, naming whose
   // sources were not saved. A branch's Edit goes the same way.
   it("a refused save after the picker or the editor was left is noticed, naming the item", async () => {
      // Each write waits for its answer; both forms re-read before they write.
      const answers: Array<(r: Response) => void> = []
      stubFetch({ snap: snap(TREE) }, () => new Promise<Response>((r) => answers.push(r)))
      const d = await openCategories()
      sourcesBtn(row(d, "tech")).click()
      set(search(picker()), "ofer")
      key(search(picker()), "Enter")
      button(picker(), "Save").click()
      key(search(picker()), "Escape")
      expect(sec().querySelector(".category-sources")).toBeNull()
      await vi.waitFor(() => expect(answers).toHaveLength(1))
      answers[0](json(400, { error: "tag ofertas is a source of ropa" }))
      await settle()
      expect(pageNotice()).toBe("Could not save the sources of tech: tag ofertas is a source of ropa")

      nameBtn(row(d, "tech")).click()
      set(field(editor(), "name"), "gear")
      button(editor(), "Save").click()
      key(field(editor(), "name"), "Escape")
      expect(sec().querySelector(".category-editor")).toBeNull()
      await vi.waitFor(() => expect(answers).toHaveLength(2))
      answers[1](json(400, { error: "a sibling is named gear" }))
      await settle()
      expect(pageNotice()).toBe("Could not save branch gear: a sibling is named gear")
   })

   // Save sends both lists whole: sources changed since the picker opened are
   // not overwritten. The picks stay until Reload draws the picker from the
   // store (D231).
   it("Save over sources changed since the picker opened sends nothing; Reload draws them as stored", async () => {
      const cur: Store = { snap: snap(TREE) }
      const calls = stubFetch(cur)
      const d = await openCategories()
      sourcesBtn(row(d, "tech")).click()
      set(search(picker()), "ofer")
      key(search(picker()), "Enter")
      cur.snap = snap([TREE[0], TREE[1], held(TREE[2], ["gadgets"], [])])
      button(picker(), "Save").click()
      await settle()
      const err = () => picker().querySelector(".formerr")!
      expect(err().textContent).toBe("These sources changed since you opened them. Reload")
      expect(writes(calls)).toEqual([])
      expect(chips(picker())).toEqual(["ofertas"])

      err().querySelector<HTMLButtonElement>("button.stale-reload")!.click()
      await settle()
      expect(chips(picker())).toEqual(["gadgets"])
      expect(err().textContent).toBe("")

      // A closed flag set elsewhere counts too, and so does the branch's deletion.
      cur.snap = snap([TREE[0], TREE[1], { ...held(TREE[2], ["gadgets"], []), closed: true }])
      button(picker(), "Save").click()
      await settle()
      expect(err().textContent).toBe("These sources changed since you opened them. Reload")
      cur.snap = snap([TREE[0], TREE[1]])
      button(picker(), "Save").click()
      await settle()
      expect(err().textContent).toBe("This branch was deleted since you opened its sources. Reload")
      expect(writes(calls)).toEqual([])

      // The tree's own sources.
      key(search(picker()), "Escape")
      cur.snap = snap(TREE)
      invalidate()
      await settle()
      sourcesBtn(row(d, "Whole tree")).click()
      cur.snap = snap(TREE, {}, { tags: ["gadgets"], feeds: [] })
      button(picker(), "Save").click()
      await settle()
      expect(err().textContent).toBe("These sources changed since you opened them. Reload")
      expect(writes(calls)).toEqual([])
   })

   it("a refused save shows the server's message in the picker and keeps it open", async () => {
      const calls = stubFetch({ snap: snap(TREE) }, () => json(400, { error: "tag ofertas is a source of ropa" }))
      sourcesBtn(row(await openCategories(), "tech")).click()
      const pop = picker()
      set(search(pop), "ofer")
      key(search(pop), "Enter")
      button(pop, "Save").click()
      await settle()
      expect(pop.isConnected).toBe(true)
      expect(pop.querySelector(".formerr")!.textContent).toContain("tag ofertas is a source of ropa")
      expect(chips(pop)).toEqual(["ofertas"])
      expect(writes(calls)).toHaveLength(1)
   })
})

describe("closed branches (D141)", () => {
   it("a branch's Sources picker has the checkbox with its hint; the Whole tree's has none", async () => {
      stubFetch({ snap: snap(TREE) })
      const d = await openCategories()
      sourcesBtn(row(d, "tech")).click()
      const pop = picker()
      const box = pop.querySelector<HTMLInputElement>("input.closed-box")!
      expect(box.type).toBe("checkbox")
      expect(box.checked).toBe(false)
      expect(pop.querySelector("label.closed-label")!.textContent).toContain("Only articles from these sources")
      expect(pop.querySelector(".closed-hint")!.textContent).toBe(
         "Claude won't file other articles in this branch, even when they fit its description.",
      )
      button(pop, "Cancel").click()
      sourcesBtn(row(d, "Whole tree")).click()
      expect(picker().querySelector("input.closed-box")).toBeNull()
   })

   it("ticking it and saving PUTs closed true with both lists in one request", async () => {
      const cur = { snap: snap(TREE) }
      const calls = stubFetch(cur)
      sourcesBtn(row(await openCategories(), "tech")).click()
      const pop = picker()
      set(search(pop), "giz")
      key(search(pop), "Enter")
      pop.querySelector<HTMLInputElement>("input.closed-box")!.click()
      cur.after = { snap: snap([TREE[0], TREE[1], cat(3, -1, "tech", 1, 310, "", [], [9], true)]) }
      button(pop, "Save").click()
      await settle()
      expect(writes(calls)).toEqual([
         { path: "/api/categories/3", method: "PUT", body: { tags: [], feeds: [9], closed: true } },
      ])
   })

   it("reopening a closed branch shows the box ticked, and the row shows closed only then", async () => {
      stubFetch({ snap: snap([TREE[0], TREE[1], cat(3, -1, "tech", 1, 310, "", ["gadgets"], [], true)]) })
      const d = await openCategories()
      expect(sourcesBtn(row(d, "tech")).textContent).toBe("Sources (1) · closed")
      expect(sourcesBtn(row(d, "ofertas")).textContent).toBe("Sources")
      sourcesBtn(row(d, "tech")).click()
      expect(picker().querySelector<HTMLInputElement>("input.closed-box")!.checked).toBe(true)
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
   it("with no sources: off, unless a config error or a failing round shows first (D138)", () => {
      expect(sortingSummary(SORTING, true)).toBe("off · no sources")
      expect(sortingSummary({ ...SORTING, enabled: false }, true)).toBe("off")
      expect(sortingSummary({ ...SORTING, config_error: "no key" }, true)).toBe("no key · no sources")
      expect(sortingSummary({ ...SORTING, failures: 1, last_error: "overloaded" }, true)).toBe(
         "overloaded · no sources",
      )
      expect(sortingSummary({ ...SORTING, failures: 1 }, true)).toBe("failing · no sources")
   })
})

describe("relevance in the Categories section (D189)", () => {
   const statusOf = (d: HTMLElement): string => d.querySelector(".sorting-status .status-line")!.textContent!

   it("the status line ends in the tier breakdown over the scored articles, with the unscored count", async () => {
      const relevance = { profile: "I follow example things", breakdown: [7, 18, 39, 31, 12] }
      stubFetch({ snap: snap(TREE, {}, { tags: ["gadgets"], feeds: [] }, relevance) })
      expect(statusOf(await openCategories())).toMatch(
         / · must 12 % · read 31 % · maybe 39 % · skip 18 % · 7 unscored$/,
      )
   })

   it("shows only the unscored count when nothing is scored, and nothing extra when all is zero", async () => {
      const cur = {
         snap: snap(TREE, {}, { tags: ["gadgets"], feeds: [] }, { profile: "p", breakdown: [5, 0, 0, 0, 0] }),
      }
      stubFetch(cur)
      expect(statusOf(await openCategories())).toMatch(/ok · not sorted yet · 5 unscored$/)
      const d = await reopen(
         cur,
         snap(TREE, {}, { tags: ["gadgets"], feeds: [] }, { profile: "p", breakdown: [0, 0, 0, 0, 0] }),
      )
      expect(statusOf(d)).toBe("Sorting: ok · not sorted yet")
   })

   it("says no profile when the profile is empty", async () => {
      stubFetch({ snap: snap(TREE, {}, { tags: ["gadgets"], feeds: [] }, { profile: "", breakdown: [3, 0, 0, 0, 0] }) })
      expect(statusOf(await openCategories())).toBe("Sorting: ok · not sorted yet · no profile")
   })

   it("the profile box sits between the status line and the list, with the current profile and the hint", async () => {
      stubFetch({ snap: snap(TREE) })
      const d = await openCategories()
      const box = d.querySelector<HTMLElement>(".profile-box")!
      expect(
         d.querySelector(".sorting-status")!.compareDocumentPosition(box) & Node.DOCUMENT_POSITION_FOLLOWING,
      ).toBeTruthy()
      expect(box.compareDocumentPosition(d.querySelector(".cat-tree")!) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
      expect(d.querySelector<HTMLTextAreaElement>("#srr-cat-profile")!.value).toBe("I follow example things")
      expect(box.textContent).toContain(
         "What you follow, and your situation, so the model can tell what affects you. Saving a new profile re-scores the last 7 days; clearing it keeps the scores.",
      )
   })

   it("Save PUTs the trimmed profile, re-reads the overview and asks the reader to refresh", async () => {
      const cur = { snap: snap(TREE) }
      const calls = stubFetch(cur, () => json(200, { profile: "I live in Example City", changed: true }))
      const d = await openCategories()
      const ta = d.querySelector<HTMLTextAreaElement>("#srr-cat-profile")!
      ta.value = "  I live in Example City \n"
      cur.snap = snap(
         TREE,
         {},
         { tags: [], feeds: [] },
         { profile: "I live in Example City", breakdown: [0, 0, 0, 0, 0] },
      )
      button(d.querySelector(".profile-box")!, "Save").click()
      await settle()
      expect(writes(calls)).toEqual([
         { path: "/api/relevance-profile", method: "PUT", body: { profile: "I live in Example City" } },
      ])
      expect(refresh.requestRefresh).toHaveBeenCalledTimes(1)
      expect(ta.value).toBe("I live in Example City")
      expect(dialogs()).toEqual([page()])
      expect(pageNotice()).toBe("Updated the relevance profile")
   })

   it("a Save whose re-read fails says the write landed, in the words every form uses", async () => {
      const cur: Store = { snap: snap(TREE) }
      stubFetch(cur, () => json(200, { profile: "p", changed: true }))
      const d = await openCategories()
      d.querySelector<HTMLTextAreaElement>("#srr-cat-profile")!.value = "p"
      cur.down = true
      button(d.querySelector(".profile-box")!, "Save").click()
      await settle()
      expect(pageNotice()).toBe("Updated the relevance profile — the feed list could not be re-read: overview down")
   })

   it("refuses over 2,000 code points without a request, counting an emoji once", async () => {
      const calls = stubFetch({ snap: snap(TREE) })
      const d = await openCategories()
      const ta = d.querySelector<HTMLTextAreaElement>("#srr-cat-profile")!
      ta.value = "😀".repeat(2000)
      button(d.querySelector(".profile-box")!, "Save").click()
      await settle()
      expect(writes(calls).length).toBe(1)
      calls.length = 0
      ta.value = "😀".repeat(2001)
      button(d.querySelector(".profile-box")!, "Save").click()
      await settle()
      expect(writes(calls)).toEqual([])
      expect(d.querySelector(".profile-box .formerr")!.textContent).toBe("profile is over 2000 characters")
   })

   it("shows a server refusal as the section shows its other errors", async () => {
      stubFetch({ snap: snap(TREE) }, () => json(400, { error: "profile is over 2000 characters" }))
      const d = await openCategories()
      d.querySelector<HTMLTextAreaElement>("#srr-cat-profile")!.value = "x"
      button(d.querySelector(".profile-box")!, "Save").click()
      await settle()
      expect(d.querySelector(".profile-box .formerr")!.textContent).toBe("profile is over 2000 characters")
   })

   it("the branch editor's Tier select defaults to the branch's tier and sends tier only when changed", async () => {
      const tree = [cat(1, -1, "ofertas", 0, 512, "deals", [], [], false, "read"), TREE[2]]
      const calls = stubFetch({ snap: snap(tree) })
      const d = await openCategories()
      nameBtn(row(d, "ofertas")).click()
      const sel = editor().querySelector<HTMLSelectElement>("select#srr-cat-tier")!
      expect([...sel.options].map((o) => [o.value, o.textContent])).toEqual([
         ["none", "None"],
         ["skip", "Skip"],
         ["maybe", "Maybe"],
         ["read", "Read"],
         ["must", "Must"],
      ])
      expect(sel.value).toBe("read")
      button(editor(), "Save").click()
      await settle()
      expect(writes(calls)[0].body).toEqual({ name: "ofertas", description: "deals" })

      calls.length = 0
      nameBtn(row(d, "ofertas")).click()
      const sel2 = editor().querySelector<HTMLSelectElement>("select#srr-cat-tier")!
      sel2.value = "must"
      sel2.dispatchEvent(new Event("change", { bubbles: true }))
      button(editor(), "Save").click()
      await settle()
      expect(writes(calls)).toEqual([
         { path: "/api/categories/1", method: "PUT", body: { name: "ofertas", description: "deals", tier: "must" } },
      ])
   })

   it("choosing None on a tiered branch sends tier none, which clears it", async () => {
      const tree = [cat(1, -1, "ofertas", 0, 512, "deals", [], [], false, "skip")]
      const calls = stubFetch({ snap: snap(tree) })
      nameBtn(row(await openCategories(), "ofertas")).click()
      const sel = editor().querySelector<HTMLSelectElement>("select#srr-cat-tier")!
      expect(sel.value).toBe("skip")
      sel.value = "none"
      button(editor(), "Save").click()
      await settle()
      expect((writes(calls)[0].body as { tier: string }).tier).toBe("none")
   })

   it("a new branch sends tier only when one is chosen", async () => {
      const calls = stubFetch({ snap: snap(TREE) }, () => json(200, { id: 5 }))
      addBtn(row(await openCategories(), "Whole tree")).click()
      expect(editor().querySelector<HTMLSelectElement>("select#srr-cat-tier")!.value).toBe("none")
      set(field(editor(), "name"), "cine")
      editor().querySelector<HTMLSelectElement>("select#srr-cat-tier")!.value = "maybe"
      button(editor(), "Save").click()
      await settle()
      expect((writes(calls)[0].body as { tier: string }).tier).toBe("maybe")
   })

   it("a branch with a fixed tier shows that many filled dots after its name; others show none", async () => {
      const tree = [
         cat(1, -1, "ofertas", 0, 512, "deals", [], [], false, "read"),
         cat(3, -1, "tech", 1, 310, "", [], [], false, "skip"),
         cat(4, -1, "misc", 2, 0),
      ]
      stubFetch({ snap: snap(tree) })
      const d = await openCategories()
      const dots = (name: string) => row(d, name).querySelectorAll(".srr-tier:not([hidden]) i.on").length
      expect(dots("ofertas")).toBe(2)
      expect(row(d, "ofertas").querySelectorAll(".srr-tier i").length).toBe(3)
      expect(dots("tech")).toBe(0)
      expect(row(d, "tech").querySelector(".srr-tier:not([hidden])")).not.toBeNull()
      expect(row(d, "misc").querySelector(".srr-tier")).toBeNull()
   })
})
