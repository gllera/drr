// Categories end to end (D136, the categories design §5–§6): a real
// `drr serve` whose sorter talks to a Node fake of POST /v1/messages that files
// articles by a keyword in their title. Two branches and two feeds' articles
// are written by the CLI, a restart runs the startup sorting round, and the
// reader — with "Categories instead of tags" on — shows the tree with unread
// badges, a branch lane that lists only its articles, an article that marks
// itself read (branch and feed counts both drop), "Mark all as read" on the
// lane, and a setting that survives a reload. Then `drr category sort` in a
// second process files an older article into the open branch, and the reader's
// state refresh shows it in the lane without a lane switch (the cgen reopen).
import { rmSync, writeFileSync } from "node:fs"
import { createServer, type Server } from "node:http"
import type { AddressInfo } from "node:net"
import { join } from "node:path"

import type { Browser, Page } from "puppeteer"
import { afterAll, beforeAll, describe, expect, it } from "vitest"

import { startDrr, type DrrServe } from "../drr-serve"
import { nItems, rssFeed, type FeedItem } from "../fixtures"
import { feedServer, makeDataDir, type FeedServer } from "../harness"
import { $rowTitles, clickRow, launchBrowser, waitList, waitReader } from "./helpers"
import { api, clickMenuItem, fetchInTurn, openLaneSheet, openPage, sleep, waitSheetClosed, waitSnackbar } from "./kit"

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

// Poll until `ok` holds on the server's state; throws with the last state.
async function waitState(
   d: DrrServe,
   what: string,
   ok: (s: Awaited<ReturnType<ReturnType<typeof api>["state"]>>) => boolean,
): Promise<void> {
   const end = Date.now() + 20_000
   for (;;) {
      const s = await api(d).state()
      if (ok(s)) return
      if (Date.now() > end) throw new Error(`state never ${what}: ${JSON.stringify(s.categories ?? null)}`)
      await sleep(100)
   }
}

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
      await waitState(d, "filled", (s) => s.categories["0"]?.unread === 3 && s.categories["1"]?.unread === 1)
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
         // The setting is per device and off: the tree is not there until it is on.
         await p.click(".srr-settings")
         await p.waitForSelector(".srr-ctxmenu")
         expect(await clickMenuItem(p, "Categories instead of tags")).toBe(true)
         await p.waitForFunction(() => localStorage.getItem("drr-category-mode") === "1", { timeout: 20_000 })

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
         await waitState(
            d,
            "dropped",
            (s) => s.categories["0"].unread === 2 && s.feeds["0"].unread === feed0 - 1 && s.feeds["1"].unread === 2,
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
         await waitState(d, "cleared", (s) => s.categories["0"].unread === 0 && s.categories["1"].unread === 1)
         await openLaneSheet(p)
         expect(await $badge(p, "c:0")).toBe("")
         expect(await $badge(p, "c:1")).toBe("×1")
         await p.keyboard.press("Escape")

         // The setting survives a reload: the tree is still the sheet's face.
         // (the lane is empty and read, so there is no row to wait for: the capsule is the boot signal)
         await p.reload({ waitUntil: "load" })
         await p.waitForSelector(".srr-lane-name")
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
         await waitState(d, "late filed", (s) => s.categories["0"].unread === baseline + 1)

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

// D137: the dialog claims a tag as a branch's source, the claim survives
// a reload and shows in `drr category ls`. No sorter here: the claim is data.
describe("browser: category sources in the Categories dialog", () => {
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
      await d.drr("category", "add", "deals", "Offers and bargains")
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

   const openEditor = async (p: Page) => {
      await p.click(".srr-settings")
      await p.waitForSelector(".srr-ctxmenu")
      expect(await clickMenuItem(p, "Categories…")).toBe(true)
      await p.waitForSelector(".categories tbody tr")
      await p.click('.categories td.actions button[title="Edit"]')
      await p.waitForSelector(".category-editor .sources-tags button.chip")
   }
   const chipOn = (p: Page) =>
      p.evaluate(() =>
         [...document.querySelectorAll<HTMLElement>(".category-editor .sources-tags button.chip")]
            .filter((b) => b.getAttribute("aria-pressed") === "true")
            .map((b) => b.textContent),
      )

   it("claims a tag, keeps it across a reload, and the CLI lists it", async () => {
      const [p, close] = await openPage(browser, `${d.baseUrl}#`, { wait: waitList })
      try {
         await openEditor(p)
         expect(await chipOn(p)).toEqual([])
         await p.evaluate(() => {
            const chip = [...document.querySelectorAll<HTMLElement>(".category-editor .sources-tags button.chip")].find(
               (b) => b.textContent === "ofertas",
            )
            chip?.click()
         })
         await p.evaluate(() => {
            const save = [...document.querySelectorAll<HTMLElement>(".category-editor button")].find(
               (b) => b.textContent === "Save",
            )
            save?.click()
         })
         await p.waitForFunction(() => document.querySelector(".category-editor") === null, { timeout: 20_000 })
         await p.waitForFunction(
            () => document.querySelector(".categories td.branch .sources")?.textContent === "tags: ofertas",
            { timeout: 20_000 },
         )

         await p.reload({ waitUntil: "load" })
         await p.waitForSelector(".srr-settings")
         await openEditor(p)
         expect(await chipOn(p)).toEqual(["ofertas"])
      } finally {
         await close()
      }
      expect(await d.drr("category", "ls")).toContain("ofertas")
   })
})

// D138: the dialog's "Sorted over the whole tree" section claims a tag for
// the tree, the claim survives a reload and `drr category sources` prints it.
const TREE_X = '{"tags":["x"],"feeds":[]}'

describe("browser: the whole tree's sources in the Categories dialog", () => {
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

   const openDialog = async (p: Page) => {
      await p.click(".srr-settings")
      await p.waitForSelector(".srr-ctxmenu")
      expect(await clickMenuItem(p, "Categories…")).toBe(true)
      await p.waitForSelector(".categories .tree-sources .sources-tags button.chip")
   }
   const pressed = (p: Page) =>
      p.evaluate(() =>
         [...document.querySelectorAll<HTMLElement>(".categories .tree-sources .sources-tags button.chip")]
            .filter((b) => b.getAttribute("aria-pressed") === "true")
            .map((b) => b.textContent),
      )

   it("claims a tag for the tree, keeps it across a reload, and the CLI prints it", async () => {
      const [p, close] = await openPage(browser, `${d.baseUrl}#`, { wait: waitList })
      try {
         await openDialog(p)
         expect(await pressed(p)).toEqual([])
         await p.evaluate(() => {
            const root = document.querySelector(".categories .tree-sources")!
            const chip = [...root.querySelectorAll<HTMLElement>(".sources-tags button.chip")].find(
               (b) => b.textContent === "x",
            )
            chip?.click()
            const save = [...root.querySelectorAll<HTMLElement>("button")].find((b) => b.textContent === "Save sources")
            save?.click()
         })
         for (
            const end = Date.now() + 20_000;
            (await d.drr("category", "sources")).replace(/\s/g, "") !== TREE_X;
            await sleep(100)
         )
            if (Date.now() > end) throw new Error("the tree's sources never held x")
         await p.reload({ waitUntil: "load" })
         await p.waitForSelector(".srr-settings")
         await openDialog(p)
         expect(await pressed(p)).toEqual(["x"])
      } finally {
         await close()
      }
      expect(JSON.parse(await d.drr("category", "sources"))).toEqual({ tags: ["x"], feeds: [] })
   })
})
