// Categories end to end (D136, the categories design §5–§6): a real
// `drr serve` whose sorter talks to a Node fake of POST /v1/messages that files
// articles by a keyword in their title. Two branches and two feeds' articles
// are written by the CLI, a restart runs the startup sorting round, and the
// reader — with Settings › Reading's "List lanes by" on Categories (the lane
// sheet's list switch, D152, until D206) — shows the tree with unread
// badges, a branch lane that lists only its articles, an article that marks
// itself read (branch and feed counts both drop), "Mark all as read" on the
// lane, and a setting that survives a reload. Then `drr category sort` in a
// second process files an older article into the open branch, and the reader's
// state refresh shows it in the lane without a lane switch (the cgen reopen).
// The Settings › Categories suites (D139, D206) drive its one
// list against a real serve, its editors and Sources picker drawn in place:
// a branch added with a row's ＋ and its sources claimed through the Sources
// picker's search box (D137), the tree's own sources (D138), and a
// sub-branch's add, edit and delete, a branch edited in place, and a rename
// that moves a branch, in the section and in the lane sheet (D136).
import { rmSync, writeFileSync } from "node:fs"
import { createServer, type Server } from "node:http"
import type { AddressInfo } from "node:net"
import { join } from "node:path"

import type { Browser, ElementHandle, Page } from "puppeteer"
import { afterAll, beforeAll, describe, expect, it } from "vitest"

import { startDrr, type DrrServe } from "../drr-serve"
import { nItems, rssFeed, type FeedItem } from "../fixtures"
import { feedServer, makeDataDir, type FeedServer } from "../harness"
import { $rowTitles, clickRow, launchBrowser, waitList, waitReader } from "./helpers"
import {
   api,
   clickMenuItem,
   fetchInTurn,
   openLaneSheet,
   openPage,
   openSettings,
   sleep,
   waitSheetClosed,
   waitSnackbar,
   waitSettingsAt,
   waitState,
   type StateLike,
} from "./kit"

const titled = (prefix: string, titles: string[]): FeedItem[] =>
   nItems(titles.length, prefix, 0).map((it, i) => ({ ...it, title: titles[i] }))

// Feed 0 holds the late article, the oldest id: the fake files it nowhere
// until `fake.lateOpen`, and then under "tech".
const gizmo = titled("gizmo", ["late chip eta", "chip alpha", "chip beta", "misc gamma"])
const pantry = titled("pantry", ["soup delta", "chip epsilon"])
const TECH = ["chip alpha", "chip beta", "chip epsilon"]

interface Fake {
   url: string
   lateOpen: boolean
   close(): Promise<void>
}

// The Messages API as the sorter sees it: one user text block holding the JSON
// array of articles; the answer is a text block holding {"results": [...]}.
async function fakeMessages(): Promise<Fake> {
   const fake: Fake = { url: "", lateOpen: false, close: async () => {} }
   const srv: Server = createServer((req, res) => {
      const chunks: Buffer[] = []
      req.on("data", (c: Buffer) => chunks.push(c))
      req.on("end", () => {
         if (req.method !== "POST" || req.url !== "/v1/messages") {
            res.writeHead(404).end()
            return
         }
         let arts: Array<{ id: number; title: string }>
         try {
            const body = JSON.parse(Buffer.concat(chunks).toString()) as {
               messages: Array<{ content: Array<{ text: string }> }>
            }
            arts = JSON.parse(body.messages[0].content[0].text) as Array<{ id: number; title: string }>
         } catch {
            res.writeHead(400).end()
            return
         }
         const results = arts.map((a) => {
            let paths: string[] = []
            if (a.title.includes("late") && !fake.lateOpen) paths = []
            else if (a.title.includes("chip")) paths = ["tech"]
            else if (a.title.includes("soup")) paths = ["food"]
            return { id: a.id, paths }
         })
         res.writeHead(200, { "Content-Type": "application/json" })
         res.end(
            JSON.stringify({
               id: "msg_fake",
               type: "message",
               role: "assistant",
               model: "claude-haiku-5-5",
               content: [{ type: "text", text: JSON.stringify({ results }) }],
               stop_reason: "end_turn",
               stop_sequence: null,
               usage: { input_tokens: 10, output_tokens: 10 },
            }),
         )
      })
   })
   await new Promise<void>((rs) => srv.listen(0, "127.0.0.1", () => rs()))
   fake.url = `http://127.0.0.1:${(srv.address() as AddressInfo).port}`
   fake.close = () => new Promise<void>((rs) => srv.close(() => rs())).then(() => undefined)
   return fake
}

// The state with the branch counts this suite reads, and the part of it a
// waitState that times out reports.
type Categorized = StateLike & { categories: Record<string, { unread: number }> }
const branches = (s: Categorized) => s.categories

// The unread badge on the lane sheet's row for `token`, "" when it has none.
const $badge = (p: Page, token: string) =>
   p.evaluate((t) => document.querySelector(`.srr-picker [data-value="${t}"] .srr-unread`)?.textContent ?? "", token)

describe("browser: categories end to end", () => {
   let dir: string
   let d: DrrServe
   let browser: Browser
   let feeds: FeedServer
   let fake: Fake

   beforeAll(async () => {
      dir = makeDataDir()
      const key = join(dir, "categorize.key")
      writeFileSync(key, "sk-ant-test-key\n", { mode: 0o600 })
      fake = await fakeMessages()
      feeds = await feedServer({
         "/gizmo.xml": rssFeed("Gizmo Weekly", gizmo),
         "/pantry.xml": rssFeed("Pantry Notes", pantry),
      })
      d = await startDrr({
         dir,
         env: { DRR_CATEGORIZE_KEY_FILE: key, DRR_CATEGORIZE_BASE_URL: fake.url },
      })
      await d.drr("category", "add", "tech", "Gadgets, chips and hardware")
      await d.drr("category", "add", "food", "Cooking and recipes")
      await d.drr("feed", "add", "-t", "Gizmo Weekly", "-u", `${feeds.url}/gizmo.xml`)
      await d.drr("feed", "add", "-t", "Pantry Notes", "-u", `${feeds.url}/pantry.xml`)
      // Categorizing is opt-in (D138): the tree claims both feeds, so both are sorted.
      await d.drr("category", "sources", "--feeds=0,1")
      await fetchInTurn(d, 2)
      // The CLI's writes do not wake serve's sorter: a restart runs its startup round.
      await d.restart()
      await waitState<Categorized>(
         d,
         "filled",
         (s) => s.categories["0"]?.unread === 3 && s.categories["1"]?.unread === 1,
         branches,
      )
      browser = await launchBrowser()
   })

   afterAll(async () => {
      await browser?.close()
      await d?.stop()
      await feeds?.close()
      await fake?.close()
      if (dir) rmSync(dir, { recursive: true, force: true })
   })

   it("sorts at startup, lists a branch's lane, marks reads, and keeps the setting across a reload", async () => {
      const [p, close] = await openPage(browser, `${d.baseUrl}#`, { wait: waitList })
      try {
         // The setting is per device and off: the tree is not there until
         // Settings › Reading's "List lanes by" picks Categories
         // (D206).
         await openLaneSheet(p)
         expect(await p.$('.srr-picker [data-value="c:0"]')).toBeNull()
         await p.keyboard.press("Escape")
         await waitSheetClosed(p)
         await openSettings(p, "reading")
         const lanes = (v: string) => `dialog.srr-settings input[name="srr-set-lanes"][value="${v}"]`
         expect(await p.$eval(lanes("tags"), (e) => (e as HTMLInputElement).checked)).toBe(true)
         await p.click(lanes("tree"))
         await p.waitForFunction(() => localStorage.getItem("drr-category-mode") === "1", { timeout: 20_000 })
         await closeSettings(p)
         await openLaneSheet(p)
         await p.waitForSelector('.srr-picker [data-value="c:0"]')
         expect(await $badge(p, "c:0")).toBe("×3")
         expect(await $badge(p, "c:1")).toBe("×1")
         // "No category" closes the face (the state counts no badge for it).
         await p.waitForSelector('.srr-picker [data-value="c:none"]')

         await p.click('.srr-picker [data-value="c:0"]')
         await waitList(p)
         expect([...(await $rowTitles(p))].sort()).toEqual([...TECH].sort())

         // Opening an article marks it read: the branch and its feed both drop by one.
         const before = await api(d).state()
         const feed0 = before.feeds["0"].unread
         await clickRow(p, "chip alpha")
         await waitReader(p)
         await waitState<Categorized>(
            d,
            "dropped",
            (s) => s.categories["0"].unread === 2 && s.feeds["0"].unread === feed0 - 1 && s.feeds["1"].unread === 2,
            branches,
         )

         // Back on the list, the sheet's branch badge reads the drop too.
         await p.click(".srr-back")
         await waitList(p)
         await openLaneSheet(p)
         expect(await $badge(p, "c:0")).toBe("×2")
         await p.keyboard.press("Escape")
         await waitSheetClosed(p)

         // "Mark all as read" on the branch lane clears it.
         await p.click(".srr-settings")
         await p.waitForSelector(".srr-ctxmenu")
         expect(await clickMenuItem(p, "Mark all as read")).toBe(true)
         await waitSnackbar(p, "Marked as read")
         await waitState<Categorized>(
            d,
            "cleared",
            (s) => s.categories["0"].unread === 0 && s.categories["1"].unread === 1,
            branches,
         )
         await openLaneSheet(p)
         expect(await $badge(p, "c:0")).toBe("")
         expect(await $badge(p, "c:1")).toBe("×1")
         await p.keyboard.press("Escape")

         // The setting survives a reload: the tree is still the sheet's face.
         // The lane is empty and read, so there is no row to wait for: the booted
         // list's empty state is the signal (the capsule is static HTML, and its
         // tap does nothing until the boot's first state binds it).
         await p.reload({ waitUntil: "load" })
         await p.waitForSelector(".srr-list .srr-empty-msg")
         expect(await p.evaluate(() => localStorage.getItem("drr-category-mode"))).toBe("1")
         await openLaneSheet(p)
         await p.waitForSelector('.srr-picker [data-value="c:0"]')
         expect(await $badge(p, "c:1")).toBe("×1")
      } finally {
         await close()
      }
   })

   it("a second process's sort files an older article into the open lane, and a refresh shows it", async () => {
      const [p, close] = await openPage(browser, `${d.baseUrl}#`, {
         storage: { "drr-category-mode": "1", "srr-unread-only": "0" }, // read branches stay listed
         wait: waitList,
      })
      try {
         await openLaneSheet(p)
         await p.waitForSelector('.srr-picker [data-value="c:0"]')
         await p.click('.srr-picker [data-value="c:0"]')
         // The list itself has switched: exactly the branch's three articles, no late one.
         await p.waitForFunction(
            (want) => {
               const t = [...document.querySelectorAll(".srr-list a.srr-row .srr-row-title")].map((e) => e.textContent)
               return t.length === want.length && want.every((w) => t.includes(w))
            },
            { timeout: 20_000 },
            TECH,
         )
         const baseline = (await api(d).state()).categories["0"].unread

         // An article sorted under the current tree is not a candidate again: a
         // tree edit (here the description) makes the last day's articles ones.
         fake.lateOpen = true
         await d.drr("category", "set", "0", "--description", "Gadgets, chips, hardware and late news")
         const key = join(dir, "categorize.key")
         const out = await d.drr(
            "category",
            "sort",
            "--since",
            "1d",
            "--categorize-key-file",
            key,
            "--categorize-base-url",
            fake.url,
         )
         expect(out).toMatch(/sorted \d+ articles/)
         await waitState<Categorized>(d, "late filed", (s) => s.categories["0"].unread === baseline + 1, branches)

         await p.evaluate(() => window.dispatchEvent(new Event("online")))
         await p.waitForFunction(
            () =>
               [...document.querySelectorAll(".srr-list a.srr-row .srr-row-title")].some(
                  (e) => e.textContent === "late chip eta",
               ),
            { timeout: 20_000 },
         )
      } finally {
         await close()
      }
   })
})

// ── Settings › Categories (D139, D206) ─────────────────────
// One list: the status line, a Whole tree row, the branches depth first, a
// read-only No category row; each row's Sources (n) and ＋, a branch's name
// opening Edit, and one Sources picker with a search box, each drawn in place
// of the list. No sorter runs in these suites: a claim, a name and a place are
// data. The page is this suite's default 800-px viewport: a phone's Settings.

interface LsBranch {
   id: number
   parent: number
   name: string
   description: string
   tags: string[]
   feeds: number[]
}
const ls = async (d: DrrServe): Promise<LsBranch[]> => JSON.parse(await d.drr("category", "ls")) as LsBranch[]

// A reload, then the reader booted and its list landed. `.srr-settings` is
// static HTML, so it is no boot signal: app.ts binds its click only after the
// boot's first /api/state, and the list's anchored landing scrolls a few frames
// after the fill, which dismisses a menu opened before it. waitList covers both
// (the settings menu then opens, and stays, every time).
const reloadList = async (p: Page) => {
   await p.reload({ waitUntil: "load" })
   await waitList(p)
}
// A reload on Settings › Categories' address: the reader boots beneath, and
// Settings reopens at the section (D206).
const reloadCategories = async (p: Page) => {
   expect(await p.evaluate(() => location.hash)).toBe("#settings/categories")
   await reloadList(p)
   await waitSettingsAt(p, "categories")
}

// The section, the editor and the Sources picker drawn in its place, and the
// confirm a delete asks in, over the page.
const CATS = "dialog.srr-settings .categories"
const EDITOR = "dialog.srr-settings .category-editor"
const SOURCES = "dialog.srr-settings .category-sources"
const CONFIRM = "dialog.srr-mdlg.confirm-dialog[open]"
const openCategories = async (p: Page) => {
   await openSettings(p, "categories")
   await p.waitForSelector(`${CATS} .cat-tree tr.root`)
}
// Settings closed from the section: on a phone, Escape goes up to the section
// list, and again closes the page.
const closeSettings = async (p: Page) => {
   await p.keyboard.press("Escape")
   await p.waitForSelector("dialog.srr-settings .srr-settings-nav:not([hidden])")
   await p.keyboard.press("Escape")
   await p.waitForFunction(() => !document.querySelector("dialog.srr-settings"), { timeout: 20_000 })
}
// The list's rows: each name, its count cell and its Sources label ("" for none).
const $catRows = (p: Page) =>
   p.$$eval("dialog.srr-settings .categories .cat-tree tr[data-row]", (trs) =>
      trs.map((tr) => [
         tr.querySelector("td.name")?.textContent ?? "",
         tr.querySelector("td.total")?.textContent ?? "",
         tr.querySelector("button.sources-btn")?.textContent ?? "",
      ]),
   )
// The list's names, and the lane sheet's category tokens, in their order. A
// wait for an order that times out says which order the page last showed.
// The line under the Whole tree row when nothing is claimed anywhere, "" when none.
const $rootNote = (p: Page) =>
   p.evaluate(() => document.querySelector("dialog.srr-settings .categories .cat-tree tr.note-row")?.textContent ?? "")
const waitNames = async (p: Page, names: string[]) => {
   try {
      await p.waitForFunction(
         (want) =>
            JSON.stringify(
               [...document.querySelectorAll("dialog.srr-settings .categories .cat-tree td.name")].map(
                  (td) => td.textContent,
               ),
            ) === JSON.stringify(want),
         { timeout: 20_000 },
         names,
      )
   } catch (e) {
      const last = (await $catRows(p)).map((r) => r[0])
      throw new Error(`the list never read ${JSON.stringify(names)}: last ${JSON.stringify(last)}`, { cause: e })
   }
}
const $sheetTokens = (p: Page) =>
   p.$$eval('.srr-picker [data-value^="c:"]', (els) =>
      els.map((a) => (a as HTMLElement).dataset.value).filter((v) => v !== "c:none"),
   )
// Click (a real click) a control of the row named `name`: "sources-btn",
// "add-btn" or "branch-name".
const clickCatRow = async (p: Page, name: string, cls: string) => {
   const h = await p.evaluateHandle(
      (n, c) =>
         [...document.querySelectorAll("dialog.srr-settings .categories .cat-tree tr")]
            .find((tr) => tr.querySelector("td.name")?.textContent === n)
            ?.querySelector<HTMLElement>("button." + c) ?? null,
      name,
      cls,
   )
   const el = h.asElement() as ElementHandle<Element> | null
   if (!el) throw new Error(`no ${cls} on the row "${name}"`)
   await el.click()
}
// A form drawn in place of the list (EDITOR, SOURCES), or the confirm.
const waitOpen = (p: Page, sel: string) => p.waitForSelector(sel)
// The form gone and the list back in its place.
const waitTree = (p: Page) =>
   p.waitForFunction(
      (e, s, c) => !document.querySelector(e) && !document.querySelector(s) && !!document.querySelector(c),
      { timeout: 20_000 },
      EDITOR,
      SOURCES,
      `${CATS} .cat-tree`,
   )
// Click (a real click) the button labelled `label` inside `scope`.
const clickIn = async (p: Page, scope: string, label: string) => {
   const h = await p.evaluateHandle(
      (s, l) => [...document.querySelectorAll<HTMLElement>(`${s} button`)].find((b) => b.textContent === l) ?? null,
      scope,
      label,
   )
   const el = h.asElement() as ElementHandle<Element> | null
   if (!el) throw new Error(`no "${label}" in ${scope}`)
   await el.click()
}
const $chips = (p: Page) =>
   p.$$eval("dialog.srr-settings .category-sources .source-chips .chip.source .label", (els) =>
      els.map((e) => e.textContent),
   )
// Type `query` into the Sources picker's search box, wait for the suggestion
// `label` to be the active one, and press Enter to add it.
const addSource = async (p: Page, query: string, label: string) => {
   await p.type(`${SOURCES} input.source-search`, query)
   await p.waitForFunction(
      (l) =>
         document.querySelector('dialog.srr-settings .category-sources li[role=option][aria-selected="true"] .label')
            ?.textContent === l,
      { timeout: 20_000 },
      label,
   )
   await p.keyboard.press("Enter")
   await p.waitForFunction(
      (l) =>
         [...document.querySelectorAll("dialog.srr-settings .category-sources .source-chips .label")].some(
            (e) => e.textContent === l,
         ),
      { timeout: 20_000 },
      label,
   )
}

// D137: a branch added with the root's ＋ claims a tag through its Sources
// picker; the claim survives a reload, counts on the button, and the CLI lists it.
describe("browser: a branch's sources in Settings › Categories", () => {
   let dir: string
   let d: DrrServe
   let browser: Browser
   let feeds: FeedServer

   beforeAll(async () => {
      dir = makeDataDir()
      feeds = await feedServer({
         "/gizmo.xml": rssFeed("Gizmo Weekly", gizmo),
         "/pantry.xml": rssFeed("Pantry Notes", pantry),
      })
      d = await startDrr({ dir })
      await d.drr("feed", "add", "-t", "Gizmo Weekly", "-g", "ofertas", "-u", `${feeds.url}/gizmo.xml`)
      await d.drr("feed", "add", "-t", "Pantry Notes", "-u", `${feeds.url}/pantry.xml`)
      await fetchInTurn(d, 2)
      browser = await launchBrowser()
   })

   afterAll(async () => {
      await browser?.close()
      await d?.stop()
      await feeds?.close()
      if (dir) rmSync(dir, { recursive: true, force: true })
   })

   it("adds a branch with the root's ＋, claims a tag through the search box, and keeps it across a reload", async () => {
      const [p, close] = await openPage(browser, `${d.baseUrl}#`, { wait: waitList })
      try {
         await openCategories(p)
         expect(await $catRows(p)).toEqual([
            ["Whole tree", "", "Sources"],
            ["No category", "0", ""],
         ])
         expect(await $rootNote(p)).toBe("no sources: nothing is sorted")

         await clickCatRow(p, "Whole tree", "add-btn")
         await waitOpen(p, EDITOR)
         expect(await p.$(`${EDITOR} select:not(#c_tier)`)).toBeNull()
         await p.type(`${EDITOR} input[name=name]`, "ofertas")
         await p.type(`${EDITOR} textarea[name=description]`, "Offers and bargains")
         await clickIn(p, EDITOR, "Save")
         await waitTree(p)
         await waitNames(p, ["Whole tree", "ofertas", "No category"])

         await clickCatRow(p, "ofertas", "sources-btn")
         await waitOpen(p, SOURCES)
         expect(await $chips(p)).toEqual([])
         await addSource(p, "ofer", "ofertas")
         await clickIn(p, SOURCES, "Save")
         await waitTree(p)
         await p.waitForFunction(
            () =>
               [...document.querySelectorAll("dialog.srr-settings .categories .cat-tree tr")].some(
                  (tr) =>
                     tr.querySelector("td.name")?.textContent === "ofertas" &&
                     tr.querySelector("button.sources-btn")?.textContent === "Sources (1)",
               ),
            { timeout: 20_000 },
         )
         // Something is claimed now: no line says nothing is sorted.
         expect((await $catRows(p))[0]).toEqual(["Whole tree", "", "Sources"])
         expect(await $rootNote(p)).toBe("")

         await reloadCategories(p)
         await openCategories(p)
         expect((await $catRows(p)).map((r) => [r[0], r[2]])).toEqual([
            ["Whole tree", "Sources"],
            ["ofertas", "Sources (1)"],
            ["No category", ""],
         ])
         await clickCatRow(p, "ofertas", "sources-btn")
         await waitOpen(p, SOURCES)
         expect(await $chips(p)).toEqual(["ofertas"])
      } finally {
         await close()
      }
      const [b] = await ls(d)
      expect(b).toMatchObject({ name: "ofertas", parent: -1, description: "Offers and bargains", tags: ["ofertas"] })
      expect(b.feeds).toEqual([])
   })

   // D141
   it("closes the branch in its Sources picker: the row says closed after a reload and the CLI reports it", async () => {
      const [p, close] = await openPage(browser, `${d.baseUrl}#`, { wait: waitList })
      try {
         await openCategories(p)
         await clickCatRow(p, "ofertas", "sources-btn")
         await waitOpen(p, SOURCES)
         await p.click(`${SOURCES} input.closed-box`)
         await clickIn(p, SOURCES, "Save")
         await waitTree(p)
         await reloadCategories(p)
         await openCategories(p)
         expect((await $catRows(p)).map((r) => [r[0], r[2]])).toContainEqual(["ofertas", "Sources (1) · closed"])
         await clickCatRow(p, "ofertas", "sources-btn")
         await waitOpen(p, SOURCES)
         const ticked = await p.$eval(`${SOURCES} input.closed-box`, (e) => (e as HTMLInputElement).checked)
         expect(ticked).toBe(true)
      } finally {
         await close()
      }
      const [b] = await ls(d)
      expect(b).toMatchObject({ name: "ofertas", closed: true })
   })
})

// D138: the Whole tree row's Sources picker claims a tag for the tree, the
// claim survives a reload and `drr category sources` prints it.
const TREE_X = '{"tags":["x"],"feeds":[]}'

describe("browser: the whole tree's sources in Settings › Categories", () => {
   let dir: string
   let d: DrrServe
   let browser: Browser
   let feeds: FeedServer

   beforeAll(async () => {
      dir = makeDataDir()
      feeds = await feedServer({ "/gizmo.xml": rssFeed("Gizmo Weekly", gizmo) })
      d = await startDrr({ dir })
      await d.drr("feed", "add", "-t", "Gizmo Weekly", "-g", "x", "-u", `${feeds.url}/gizmo.xml`)
      await fetchInTurn(d, 1)
      browser = await launchBrowser()
   })

   afterAll(async () => {
      await browser?.close()
      await d?.stop()
      await feeds?.close()
      if (dir) rmSync(dir, { recursive: true, force: true })
   })

   it("claims a tag for the tree, keeps it across a reload, and the CLI prints it", async () => {
      const [p, close] = await openPage(browser, `${d.baseUrl}#`, { wait: waitList })
      try {
         await openCategories(p)
         expect((await $catRows(p))[0]).toEqual(["Whole tree", "", "Sources"])
         expect(await $rootNote(p)).toBe("no sources: nothing is sorted")
         await clickCatRow(p, "Whole tree", "sources-btn")
         await waitOpen(p, SOURCES)
         expect(await p.$eval(`${SOURCES} h3`, (e) => e.textContent)).toBe("Sources of the whole tree")
         await addSource(p, "x", "x")
         await clickIn(p, SOURCES, "Save")
         for (
            const end = Date.now() + 20_000;
            (await d.drr("category", "sources")).replace(/\s/g, "") !== TREE_X;
            await sleep(100)
         )
            if (Date.now() > end) throw new Error("the tree's sources never held x")
         await waitTree(p)
         await p.waitForFunction(
            () =>
               document.querySelector("dialog.srr-settings .categories .cat-tree tr.root button.sources-btn")
                  ?.textContent === "Sources (1)",
            { timeout: 20_000 },
         )
         expect(await $rootNote(p)).toBe("")

         await reloadCategories(p)
         await openCategories(p)
         expect((await $catRows(p))[0]).toEqual(["Whole tree", "", "Sources (1)"])
         await clickCatRow(p, "Whole tree", "sources-btn")
         await waitOpen(p, SOURCES)
         expect(await $chips(p)).toEqual(["x"])
      } finally {
         await close()
      }
      expect(JSON.parse(await d.drr("category", "sources"))).toEqual({ tags: ["x"], feeds: [] })
   })
})

// D136's tree edits in the one list: a sub-branch added with its parent row's
// ＋, its description edited and the branch deleted from Edit; then a rename
// that moves a branch, since the server orders siblings by name (D139),
// which the section and the lane sheet both show at its alphabetical place;
// then a branch edited in place, the list back with the edit in it.
describe("browser: the tree's branches in Settings › Categories", () => {
   let dir: string
   let d: DrrServe
   let browser: Browser
   let feeds: FeedServer
   const ids: Record<string, number> = {}

   beforeAll(async () => {
      dir = makeDataDir()
      feeds = await feedServer({ "/gizmo.xml": rssFeed("Gizmo Weekly", gizmo) })
      d = await startDrr({ dir })
      for (const name of ["alpha", "mid", "zeta"]) ids[name] = Number(await d.drr("category", "add", name))
      await d.drr("feed", "add", "-t", "Gizmo Weekly", "-u", `${feeds.url}/gizmo.xml`)
      await fetchInTurn(d, 1)
      browser = await launchBrowser()
   })

   afterAll(async () => {
      await browser?.close()
      await d?.stop()
      await feeds?.close()
      if (dir) rmSync(dir, { recursive: true, force: true })
   })

   it("adds a sub-branch with its parent's ＋, edits its description, and deletes it from Edit", async () => {
      const [p, close] = await openPage(browser, `${d.baseUrl}#`, { wait: waitList })
      try {
         await openCategories(p)
         await waitNames(p, ["Whole tree", "alpha", "mid", "zeta", "No category"])

         await clickCatRow(p, "alpha", "add-btn")
         await waitOpen(p, EDITOR)
         expect(await p.$eval(`${EDITOR} .where`, (e) => e.textContent)).toBe("Under alpha")
         await p.type(`${EDITOR} input[name=name]`, "child")
         await clickIn(p, EDITOR, "Save")
         await waitTree(p)
         await waitNames(p, ["Whole tree", "alpha", "child", "mid", "zeta", "No category"])
         const child = (await ls(d)).find((b) => b.name === "child")!
         expect(child.parent).toBe(ids.alpha)

         await clickCatRow(p, "child", "branch-name")
         await waitOpen(p, EDITOR)
         expect(await p.$eval(`${EDITOR} h3`, (e) => e.textContent)).toBe("Edit branch")
         await p.type(`${EDITOR} textarea[name=description]`, "Smaller things")
         await clickIn(p, EDITOR, "Save")
         await waitTree(p)
         for (const end = Date.now() + 20_000; ; await sleep(100)) {
            if ((await ls(d)).find((b) => b.name === "child")?.description === "Smaller things") break
            if (Date.now() > end) throw new Error("the description never landed")
         }

         await clickCatRow(p, "child", "branch-name")
         await waitOpen(p, EDITOR)
         await clickIn(p, EDITOR, "Delete")
         await waitOpen(p, CONFIRM)
         await clickIn(p, CONFIRM, "Delete")
         await waitTree(p)
         await waitNames(p, ["Whole tree", "alpha", "mid", "zeta", "No category"])
         // The focus lands on the parent's name, not on the page.
         const focused = () => p.evaluate(() => (document.activeElement as HTMLElement | null)?.dataset.sub ?? "")
         expect(await focused()).toBe(String(ids.alpha))
      } finally {
         await close()
      }
      expect((await ls(d)).map((b) => b.name)).toEqual(["alpha", "mid", "zeta"])
   })

   // `zeta` renamed `beta` moves between `alpha` and `mid` (D139).
   it("a rename moves the branch to its alphabetical place, in the section and in the lane sheet", async () => {
      const [p, close] = await openPage(browser, `${d.baseUrl}#`, {
         storage: { "drr-category-mode": "1", "srr-unread-only": "0" },
         wait: waitList,
      })
      try {
         await openCategories(p)
         await clickCatRow(p, "zeta", "branch-name")
         await waitOpen(p, EDITOR)
         await p.$eval(`${EDITOR} input[name=name]`, (e) => ((e as HTMLInputElement).value = ""))
         await p.type(`${EDITOR} input[name=name]`, "beta")
         await clickIn(p, EDITOR, "Save")
         await waitTree(p)
         await waitNames(p, ["Whole tree", "alpha", "beta", "mid", "No category"])
         await closeSettings(p)

         // The lane sheet orders siblings by the state's pos: the same place.
         const want = [ids.alpha, ids.zeta, ids.mid].map((id) => `c:${id}`)
         await openLaneSheet(p)
         try {
            await p.waitForFunction(
               (w) =>
                  JSON.stringify(
                     [...document.querySelectorAll<HTMLElement>('.srr-picker [data-value^="c:"]')]
                        .map((a) => a.dataset.value)
                        .filter((v) => v !== "c:none"),
                  ) === JSON.stringify(w),
               { timeout: 20_000 },
               want,
            )
         } catch (e) {
            const last = await $sheetTokens(p)
            throw new Error(`the lane sheet never read ${JSON.stringify(want)}: last ${JSON.stringify(last)}`, {
               cause: e,
            })
         }
      } finally {
         await close()
      }
   })

   // D206: the editor replaces the list in the section (no
   // dialog opens over the page), and Save brings the list back, the edit in
   // it and the focus on the branch's name.
   it("edit a branch in place and see the tree update", async () => {
      const [p, close] = await openPage(browser, `${d.baseUrl}#`, { wait: waitList })
      try {
         await openCategories(p)
         await waitNames(p, ["Whole tree", "alpha", "beta", "mid", "No category"])
         await clickCatRow(p, "mid", "branch-name")
         await waitOpen(p, EDITOR)
         expect(await p.$(`${CATS} .cat-tree`)).toBeNull()
         expect(await p.$$eval("dialog[open]", (ds) => ds.map((x) => x.className))).toEqual(["srr-mdlg srr-settings"])
         expect(await p.$eval(`${EDITOR} input[name=name]`, (e) => (e as HTMLInputElement).value)).toBe("mid")
         await p.$eval(`${EDITOR} input[name=name]`, (e) => ((e as HTMLInputElement).value = ""))
         await p.type(`${EDITOR} input[name=name]`, "midway")
         await p.type(`${EDITOR} textarea[name=description]`, "Halfway things")
         await clickIn(p, EDITOR, "Save")
         await waitTree(p)
         await waitNames(p, ["Whole tree", "alpha", "beta", "midway", "No category"])
         const focused = () => p.evaluate(() => (document.activeElement as HTMLElement | null)?.dataset.sub ?? "")
         expect(await focused()).toBe(String(ids.mid))
      } finally {
         await close()
      }
      expect((await ls(d)).find((b) => b.id === ids.mid)).toMatchObject({
         name: "midway",
         description: "Halfway things",
      })
   })
})

describe("browser: the relevance profile in Settings › Categories", () => {
   let dir: string
   let d: DrrServe
   let browser: Browser
   let feeds: FeedServer

   beforeAll(async () => {
      dir = makeDataDir()
      feeds = await feedServer({ "/gizmo.xml": rssFeed("Gizmo Weekly", gizmo) })
      d = await startDrr({ dir })
      await d.drr("feed", "add", "-t", "Gizmo Weekly", "-u", `${feeds.url}/gizmo.xml`)
      await fetchInTurn(d, 1)
      browser = await launchBrowser()
   })

   afterAll(async () => {
      await browser?.close()
      await d?.stop()
      await feeds?.close()
      if (dir) rmSync(dir, { recursive: true, force: true })
   })

   // D189: saving a profile from the section's box turns rprof on in
   // the server's state, and the reader, asked to refresh, turns on
   // Settings › Reading's Relevance threshold (the lane sheet's threshold
   // button until D206), its hint to set a profile gone. Reading
   // follows the state while it is open, so going there at once is enough,
   // however soon the reader adopts the refresh.
   it("saves a profile from the section: rprof turns true and Settings › Reading's threshold turns on", async () => {
      expect(((await api(d).state()) as { rprof?: boolean }).rprof).toBe(false)
      const [p, close] = await openPage(browser, `${d.baseUrl}#`, { wait: waitList })
      try {
         await openCategories(p)
         await p.type(`${CATS} #c_profile`, "I follow example things")
         await clickIn(p, `${CATS} .profile-box`, "Save")
         await waitState<StateLike & { rprof?: boolean }>(d, "profiled", (s) => s.rprof === true)
         await p.waitForFunction(
            () =>
               !document
                  .querySelector("dialog.srr-settings .categories .status-line")!
                  .textContent!.endsWith("no profile"),
            { timeout: 20_000 },
         )
         // Up to the section list (a phone's), then Reading, the page open
         // throughout.
         await p.click("dialog.srr-settings .srr-settings-back")
         await p.waitForSelector('dialog.srr-settings .srr-settings-row[data-section="reading"]', { visible: true })
         await openSettings(p, "reading")
         const tier = 'dialog.srr-settings input[name="srr-set-tier"]'
         await p.waitForFunction(
            (sel) => {
               const radios = [...document.querySelectorAll<HTMLInputElement>(sel)]
               return radios.length === 4 && radios.every((r) => !r.disabled)
            },
            { timeout: 20_000 },
            tier,
         )
         expect(await p.$("dialog.srr-settings .srr-set-hint")).toBeNull()
      } finally {
         await close()
      }
   })
})
